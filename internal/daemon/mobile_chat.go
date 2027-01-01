package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/mobile"
	"posse/internal/rpc"
	"posse/internal/store"
)

const (
	mobileTaskReportMaxBytes          = 2 << 20 // 手机端任务报告 UTF-8 正文体积上限（2 MiB）
	mobileChatQueueRecallTTL          = 24 * time.Hour
	mobileChatQueueDeliveredRetention = 24 * time.Hour // 已投递排队附件保留期（对齐即时上传 ~/.posse/t）
	mobileChatQueueMaxDirs            = 64
	mobileChatQueueMaxTotalBytes      = 256 << 20 // 手机排队附件专用目录总占用上限（256 MiB）
)

// mobileChatQueueNow 供单测稳定推进时间，验证召回租约 24h 过期与已投递附件保留/清理。
var mobileChatQueueNow = time.Now

type mobileQueueRecallLease struct {
	terminalID string
	sessionID  string
	expiresAt  time.Time
}

// mobileQueueRecallState 追踪手机端 remove(skipCleanup: true) 召回后的短期复用租约，
// 以及正在落盘尚未写入队列的临时目录，配合引用计数与配额驱逐阻断并发误删。
type mobileQueueRecallState struct {
	mu          sync.Mutex
	leases      map[string]mobileQueueRecallLease // filepath.Clean(path) -> lease
	pendingDirs map[string]int                    // subDir base name -> in-progress enqueue refcount
}

func (d *Daemon) retainPendingMobileQueueDir(dirName string) {
	if dirName == "" {
		return
	}
	d.mobileQueueRecalls.mu.Lock()
	if d.mobileQueueRecalls.pendingDirs == nil {
		d.mobileQueueRecalls.pendingDirs = map[string]int{}
	}
	d.mobileQueueRecalls.pendingDirs[dirName]++
	d.mobileQueueRecalls.mu.Unlock()
}

func (d *Daemon) releasePendingMobileQueueDirs(dirs []string) {
	if len(dirs) == 0 {
		return
	}
	d.mobileQueueRecalls.mu.Lock()
	for _, dir := range dirs {
		name := filepath.Base(dir)
		if n := d.mobileQueueRecalls.pendingDirs[name]; n <= 1 {
			delete(d.mobileQueueRecalls.pendingDirs, name)
		} else {
			d.mobileQueueRecalls.pendingDirs[name] = n - 1
		}
	}
	d.mobileQueueRecalls.mu.Unlock()
}

// 编译期断言 mobileHost 完整实现手机端活跃会话队列、扩展与权威转录路径校验接口。
var (
	_ mobile.SessionChatQueueProvider      = mobileHost{}
	_ mobile.SessionChatExtrasProvider     = mobileHost{}
	_ mobile.SessionChatTranscriptResolver = mobileHost{}
)

func (d *Daemon) registerMobileQueueRecallLeases(terminalID, sessionID string, paths []string) {
	if len(paths) == 0 {
		return
	}
	exp := mobileChatQueueNow().Add(mobileChatQueueRecallTTL)
	d.mobileQueueRecalls.mu.Lock()
	if d.mobileQueueRecalls.leases == nil {
		d.mobileQueueRecalls.leases = map[string]mobileQueueRecallLease{}
	}
	for _, p := range paths {
		if clean := filepath.Clean(strings.TrimSpace(p)); clean != "" && filepath.IsAbs(clean) {
			d.mobileQueueRecalls.leases[clean] = mobileQueueRecallLease{
				terminalID: terminalID,
				sessionID:  sessionID,
				expiresAt:  exp,
			}
		}
	}
	d.mobileQueueRecalls.mu.Unlock()
}

func (d *Daemon) hasValidMobileQueueRecallLease(terminalID, sessionID, path string) bool {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" {
		return false
	}
	now := mobileChatQueueNow()
	d.mobileQueueRecalls.mu.Lock()
	defer d.mobileQueueRecalls.mu.Unlock()
	lease, ok := d.mobileQueueRecalls.leases[clean]
	if !ok {
		return false
	}
	if !now.Before(lease.expiresAt) {
		delete(d.mobileQueueRecalls.leases, clean)
		return false
	}
	return lease.terminalID == terminalID && lease.sessionID == sessionID
}

func (d *Daemon) consumeMobileQueueRecallLeases(paths []string) {
	if len(paths) == 0 {
		return
	}
	d.mobileQueueRecalls.mu.Lock()
	for _, p := range paths {
		delete(d.mobileQueueRecalls.leases, filepath.Clean(p))
	}
	d.mobileQueueRecalls.mu.Unlock()
}

func (d *Daemon) revokeMobileQueueRecallPaths(paths []string) {
	d.consumeMobileQueueRecallLeases(paths)
}

// revokeMobileQueueRecallLeases 在终端关闭、清空或切会话时吊销其全部召回租约，并清理无人引用的专有上传目录。
func (d *Daemon) revokeMobileQueueRecallLeases(terminalID string) {
	if terminalID == "" {
		return
	}
	var dropped []string
	d.mobileQueueRecalls.mu.Lock()
	for p, lease := range d.mobileQueueRecalls.leases {
		if lease.terminalID == terminalID {
			dropped = append(dropped, p)
			delete(d.mobileQueueRecalls.leases, p)
		}
	}
	d.mobileQueueRecalls.mu.Unlock()
	if len(dropped) == 0 {
		return
	}
	activeDirs := d.collectActiveMobileQueueUploadDirs()
	for _, p := range dropped {
		if subDir, ok := isSafeOwnedMobileQueueUpload(d.cfg.Home, p); ok {
			if _, busy := activeDirs[filepath.Base(subDir)]; !busy {
				_ = os.RemoveAll(subDir)
			}
		}
	}
}

func (d *Daemon) collectActiveMobileQueueUploadDirs() map[string]struct{} {
	active := map[string]struct{}{}
	d.mu.Lock()
	sessions := make([]*session, 0, len(d.terms))
	for _, s := range d.terms {
		sessions = append(sessions, s)
	}
	d.mu.Unlock()
	for _, s := range sessions {
		for dir := range s.chatQueue.ownedUploadDirs(d.cfg.Home) {
			active[dir] = struct{}{}
		}
	}
	return active
}

// collectActiveAndLeasedMobileQueueUploadDirs 返回所有受保护目录名集合（在队 + inFlight + 有效召回租约 + 落盘中），
// 并顺带剔除已过期召回租约返回待清理路径；锁序与 d.mu / s.chatQueue.mu 互不嵌套。
func (d *Daemon) collectActiveAndLeasedMobileQueueUploadDirs(now time.Time) (map[string]struct{}, []string) {
	activeDirs := d.collectActiveMobileQueueUploadDirs()
	var expiredPaths []string
	var activeLeasePaths []string
	d.mobileQueueRecalls.mu.Lock()
	for p, lease := range d.mobileQueueRecalls.leases {
		if !now.Before(lease.expiresAt) {
			expiredPaths = append(expiredPaths, p)
			delete(d.mobileQueueRecalls.leases, p)
			continue
		}
		activeLeasePaths = append(activeLeasePaths, p)
	}
	for dirName := range d.mobileQueueRecalls.pendingDirs {
		activeDirs[dirName] = struct{}{}
	}
	d.mobileQueueRecalls.mu.Unlock()

	for _, p := range activeLeasePaths {
		if subDir, ok := isSafeOwnedMobileQueueUpload(d.cfg.Home, p); ok {
			activeDirs[filepath.Base(subDir)] = struct{}{}
		}
	}
	return activeDirs, expiredPaths
}

// cleanMobileChatQueueUploads 回收已过期召回租约与超过 24h 保留期的已投递/孤儿排队上传目录，
// 绝不删除仍在任意终端队列、inFlight 投递在途或有效召回租约内的文件。
func (d *Daemon) cleanMobileChatQueueUploads() {
	if strings.TrimSpace(d.cfg.Home) == "" {
		return
	}
	now := mobileChatQueueNow()
	activeDirs, expiredPaths := d.collectActiveAndLeasedMobileQueueUploadDirs(now)

	for _, p := range expiredPaths {
		if subDir, ok := isSafeOwnedMobileQueueUpload(d.cfg.Home, p); ok {
			if _, busy := activeDirs[filepath.Base(subDir)]; !busy {
				_ = os.RemoveAll(subDir)
			}
		}
	}

	root := filepath.Join(d.cfg.Home, mobileChatQueueUploadDir)
	fi, err := os.Lstat(root)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if ent.Type()&os.ModeSymlink != 0 {
			continue
		}
		if _, busy := activeDirs[ent.Name()]; busy {
			continue
		}
		info, ierr := ent.Info()
		if ierr != nil {
			continue
		}
		if now.Sub(info.ModTime()) <= mobileChatQueueDeliveredRetention {
			continue
		}
		_ = os.RemoveAll(filepath.Join(root, ent.Name()))
	}
}

// sanitizeMobileFSError 统一脱敏手机端文件系统与 RPC 错误，确保任何失败分支均不在 error.message 中泄露宿主机绝对路径。
func sanitizeMobileFSError(err error, notFoundMsg, permMsg, fallbackMsg string) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	hasPathSep := func(s string) bool {
		return strings.ContainsAny(s, `/\`)
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		if !hasPathSep(re.Message) {
			return err
		}
		switch re.Code {
		case rpc.CodeNotFound:
			return rpc.Errorf(rpc.CodeNotFound, "%s", notFoundMsg)
		case rpc.CodePermissionDenied:
			return rpc.Errorf(rpc.CodePermissionDenied, "%s", permMsg)
		case rpc.CodeBadRequest:
			return rpc.Errorf(rpc.CodeBadRequest, "%s", fallbackMsg)
		case rpc.CodeConflict:
			return rpc.Errorf(rpc.CodeConflict, "%s", fallbackMsg)
		default:
			return rpc.Errorf(re.Code, "%s", fallbackMsg)
		}
	}
	if errors.Is(err, fs.ErrNotExist) || os.IsNotExist(err) {
		return rpc.Errorf(rpc.CodeNotFound, "%s", notFoundMsg)
	}
	if errors.Is(err, fs.ErrPermission) || os.IsPermission(err) {
		return rpc.Errorf(rpc.CodePermissionDenied, "%s", permMsg)
	}
	var pe *fs.PathError
	var le *os.LinkError
	var se *os.SyscallError
	if errors.As(err, &pe) || errors.As(err, &le) || errors.As(err, &se) || hasPathSep(err.Error()) {
		return rpc.Errorf(rpc.CodeInternal, "%s", fallbackMsg)
	}
	return err
}

// SessionChatQueueWatch 原子返回指定终端的脱敏队列快照与下一次队列变更广播通道。
func (h mobileHost) SessionChatQueueWatch(terminalID string) (mobile.ChatQueueState, <-chan struct{}, bool) {
	s := h.d.liveSession(terminalID)
	if s == nil || !s.Running() {
		return mobile.ChatQueueState{Items: []mobile.ChatQueueItem{}}, nil, false
	}
	// 先在 chatQueue.mu 外采样归属会话 ID，严格遵守锁序。
	curSID := h.d.terminalQueueSessionID(s)
	rawQ, ch := s.chatQueue.snapshotAndWatch()
	return h.d.sanitizeMobileChatQueueState(s.ID, curSID, rawQ), ch, true
}

// SessionChatQueueRPC 处理手机端活跃会话队列操作与设备隔离附件暂存上传。
func (h mobileHost) SessionChatQueueRPC(ctx context.Context, device, method string, raw json.RawMessage) (any, error) {
	if suffix, ok := strings.CutPrefix(method, "session.chat.upload."); ok {
		var allowed map[string]bool
		switch suffix {
		case "begin":
			allowed = map[string]bool{"name": true, "size": true}
		case "status", "commit", "abort":
			allowed = map[string]bool{"staged": true}
		case "chunk":
			allowed = map[string]bool{"staged": true, "offset": true, "content": true}
		default:
			return nil, rpc.Errorf("method_not_found", "unknown method %s", method)
		}
		if _, err := decodeMobileStrictObject(raw, allowed); err != nil {
			return nil, err
		}
		res, err := h.d.mobileDiscUpload(ctx, device, "discussion.upload."+suffix, raw)
		return res, sanitizeMobileFSError(err, "chat upload not found", "chat upload permission denied", "chat upload failed")
	}
	var (
		res any
		err error
	)
	switch method {
	case "session.chat.queue.enqueue":
		res, err = h.d.mobileSessionChatQueueEnqueue(ctx, device, raw)
	case "session.chat.queue.remove":
		res, err = h.d.mobileSessionChatQueueRemove(ctx, raw)
	case "session.chat.queue.sendNow":
		res, err = h.d.mobileSessionChatQueueSendNow(ctx, raw)
	case "session.chat.queue.resume":
		res, err = h.d.mobileSessionChatQueueResume(ctx, raw)
	default:
		return nil, rpc.Errorf("method_not_found", "unknown method %s", method)
	}
	return res, sanitizeMobileFSError(err, "chat queue attachment not found", "chat queue operation denied", "chat queue operation failed")
}

// SessionChatTasksWatch 返回指定终端的多级 BFS 任务树脱敏快照与任务变更唤醒通道。
func (h mobileHost) SessionChatTasksWatch(ctx context.Context, terminalID, agentName, sessionID, transcriptPath string) (mobile.ChatTasksState, <-chan struct{}, bool) {
	s := h.d.liveSession(terminalID)
	if s == nil || !s.Running() {
		return mobile.ChatTasksState{Items: []mobile.ChatTaskItem{}}, nil, false
	}
	// 先订阅任务变更通道再查库，消除读库与订阅之间的漏唤醒窗口。
	ch := h.d.taskChanged()
	raw := h.d.sessionChatTasksWithHint(ctx, s, agentName, sessionID, transcriptPath, nil)
	return sanitizeMobileChatTasksState(raw), ch, true
}

func sameDir(a, b string) bool {
	a, b = filepath.Clean(strings.TrimSpace(a)), filepath.Clean(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	if filepath.IsAbs(a) && filepath.IsAbs(b) {
		ra, e1 := filepath.EvalSymlinks(a)
		rb, e2 := filepath.EvalSymlinks(b)
		if e1 == nil && e2 == nil && ra == rb {
			return true
		}
	}
	return false
}

func sameTranscriptPath(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	if a == b || filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	if filepath.IsAbs(a) && filepath.IsAbs(b) {
		ra, e1 := filepath.EvalSymlinks(a)
		rb, e2 := filepath.EvalSymlinks(b)
		if e1 == nil && e2 == nil && ra == rb {
			return true
		}
	}
	return false
}

func relUnderDataHome(home, candidate string) (string, bool) {
	home = strings.TrimSpace(home)
	candidate = strings.TrimSpace(candidate)
	if home == "" || candidate == "" || !filepath.IsAbs(candidate) {
		return "", false
	}
	cleanCand := filepath.Clean(candidate)
	homes := []string{filepath.Clean(home)}
	if realHome, err := filepath.EvalSymlinks(home); err == nil && realHome != "" {
		if cleanRH := filepath.Clean(realHome); cleanRH != homes[0] {
			homes = append(homes, cleanRH)
		}
	}
	extractRel := func(target string) (string, bool) {
		for _, h := range homes {
			rel, err := filepath.Rel(h, target)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			return filepath.ToSlash(rel), true
		}
		return "", false
	}
	rel, ok := extractRel(cleanCand)
	if !ok {
		return "", false
	}
	// 若路径链中已存在的目录或文件本身包含符号链接，必须保证解析后的真实目标仍严格位于 home 内。
	probe := cleanCand
	var tail []string
	for {
		if realProbe, err := filepath.EvalSymlinks(probe); err == nil {
			check := realProbe
			for i := len(tail) - 1; i >= 0; i-- {
				check = filepath.Join(check, tail[i])
			}
			realRel, rok := extractRel(filepath.Clean(check))
			if !rok {
				return "", false
			}
			return realRel, true
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		tail = append(tail, filepath.Base(probe))
		probe = parent
	}
	return rel, true
}

func canonicalOpenCodeDB(home string) string {
	if p := strings.TrimSpace(os.Getenv("OPENCODE_DB")); p != "" {
		return filepath.Clean(p)
	}
	userHome, _ := os.UserHomeDir()
	if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" && (home == "" || sameDir(home, userHome)) {
		return filepath.Join(xdg, "opencode", "opencode.db")
	}
	return filepath.Join(home, ".local", "share", "opencode", "opencode.db")
}

// canonicalTranscriptPathForSession 校验 candidate 是否严格匹配 (ag, sid) 在 agentDataHome 下的本人规范路径模式。
func canonicalTranscriptPathForSession(home, ag, sid, candidate string) bool {
	sid = strings.TrimSpace(sid)
	candidate = strings.TrimSpace(candidate)
	if sid == "" || candidate == "" || sid == "." || sid == ".." || strings.ContainsAny(sid, `/\*?[`) {
		return false
	}
	if ag == "opencode" {
		db, id, ok := history.OpenCodeSource(candidate)
		if !ok || id != sid {
			return false
		}
		wantDB := canonicalOpenCodeDB(home)
		return filepath.Base(db) == filepath.Base(wantDB) && sameDir(filepath.Dir(db), filepath.Dir(wantDB))
	}
	rel, ok := relUnderDataHome(home, candidate)
	if !ok {
		return false
	}
	segs := strings.Split(rel, "/")
	isSafeSeg := func(s string) bool {
		return s != "" && s != "." && s != ".."
	}
	switch ag {
	case "claude":
		return len(segs) == 4 && segs[0] == ".claude" && segs[1] == "projects" && isSafeSeg(segs[2]) && segs[3] == sid+".jsonl"
	case "codex":
		if len(segs) != 6 || segs[0] != ".codex" || segs[1] != "sessions" ||
			!isSafeSeg(segs[2]) || !isSafeSeg(segs[3]) || !isSafeSeg(segs[4]) {
			return false
		}
		base := segs[5]
		return strings.HasPrefix(base, "rollout-") &&
			(strings.HasSuffix(base, "-"+sid+".jsonl") || strings.HasSuffix(base, "-"+sid+".jsonl.zst"))
	case "grok":
		if len(segs) == 5 && segs[0] == ".grok" && segs[1] == "sessions" && isSafeSeg(segs[2]) && segs[3] == sid {
			return segs[4] == "updates.jsonl" || segs[4] == "chat_history.jsonl"
		}
		if len(segs) == 7 && segs[0] == ".grok" && segs[1] == "agent-host" && segs[2] == "projects" &&
			isSafeSeg(segs[3]) && segs[4] == "agent-transcripts" && segs[5] == sid && segs[6] == sid+".jsonl" {
			return true
		}
		if len(segs) == 6 && segs[0] == ".cursor" && segs[1] == "projects" &&
			isSafeSeg(segs[2]) && segs[3] == "agent-transcripts" && segs[4] == sid && segs[5] == sid+".jsonl" {
			return true
		}
		return false
	case "antigravity":
		return len(segs) == 7 && segs[0] == ".gemini" && segs[1] == "antigravity-cli" &&
			segs[2] == "brain" && segs[3] == sid && segs[4] == ".system_generated" && segs[5] == "logs" &&
			(segs[6] == "transcript.jsonl" || segs[6] == "transcript_full.jsonl")
	default:
		return false
	}
}

func codexTranscriptStem(p string) (dir, stem string, ok bool) {
	clean := filepath.Clean(strings.TrimSpace(p))
	base := filepath.Base(clean)
	switch {
	case strings.HasSuffix(base, ".jsonl.zst"):
		return filepath.Dir(clean), strings.TrimSuffix(base, ".zst"), true
	case strings.HasSuffix(base, ".jsonl"):
		return filepath.Dir(clean), base, true
	default:
		return "", "", false
	}
}

// sameSessionTranscriptPath 判定客户端传入的 hint 与宿主机权威路径 auth 是否属于同一 (ag, sid) 会话，
// 兼容 Codex .jsonl/.jsonl.zst 压缩切换与 Grok 同目录双文件及 agent-transcripts/sessions 跨布局互认。
func sameSessionTranscriptPath(home, ag, sid, hint, auth string) bool {
	if sameTranscriptPath(hint, auth) {
		return true
	}
	hint, auth = strings.TrimSpace(hint), strings.TrimSpace(auth)
	if hint == "" || auth == "" {
		return false
	}
	switch ag {
	case "codex":
		d1, s1, ok1 := codexTranscriptStem(hint)
		d2, s2, ok2 := codexTranscriptStem(auth)
		return ok1 && ok2 && s1 == s2 && sameDir(d1, d2)
	case "grok":
		b1, b2 := filepath.Base(filepath.Clean(hint)), filepath.Base(filepath.Clean(auth))
		isTwin := func(b string) bool { return b == "updates.jsonl" || b == "chat_history.jsonl" }
		if isTwin(b1) && isTwin(b2) && sameDir(filepath.Dir(hint), filepath.Dir(auth)) {
			return true
		}
		return canonicalTranscriptPathForSession(home, "grok", sid, hint) &&
			canonicalTranscriptPathForSession(home, "grok", sid, auth)
	default:
		return false
	}
}

func (h mobileHost) authoritativeTranscriptPath(ctx context.Context, ag, sid string) string {
	d := h.d
	if live := h.SessionTerminal(ag, sid); live != nil {
		if s := d.liveSession(live.Info().ID); s != nil {
			_, _, tpath := d.terminalChatTarget(ctx, s, false)
			if tpath != "" {
				return tpath
			}
			if stPath := strings.TrimSpace(s.Agent().TranscriptPath); stPath != "" {
				return stPath
			}
		}
	}
	home := d.agentDataHome()
	if p := history.TranscriptPathIn(home, ag, sid, ""); p != "" {
		return p
	}
	if ag == "grok" && sid != "" && !strings.ContainsAny(sid, `/\*?[`) && home != "" {
		if matches, _ := filepath.Glob(filepath.Join(home, ".grok", "sessions", "*", sid, "updates.jsonl")); len(matches) > 0 {
			best := matches[0]
			var bestMod time.Time
			for _, m := range matches {
				if fi, err := os.Stat(m); err == nil && !fi.IsDir() && fi.ModTime().After(bestMod) {
					best, bestMod = m, fi.ModTime()
				}
			}
			return best
		}
	}
	if idx, err := d.historyIndex(); err == nil && idx != nil {
		qctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		hs, ferr := idx.FindAgentSession(qctx, ag, sid)
		cancel()
		if ferr == nil && hs.Path != "" {
			return hs.Path
		}
	}
	return ""
}

// ResolveChatTranscriptPath 校验并反查 (agent, sessionId) 对应的权威会话文件路径，
// 防止客户端跨会话指定他人 transcriptPath 或利用非白名单 agent 冒签图片句柄，
// 同时兼容 Grok 同会话双文件、Codex .jsonl.zst 与未落盘本人规范路径。
func (h mobileHost) ResolveChatTranscriptPath(ctx context.Context, agentName, sessionID, hintPath string) (string, bool) {
	ag := agent.NormalizeName(agentName)
	sid := strings.TrimSpace(sessionID)
	hint := strings.TrimSpace(hintPath)
	if ag == "" || !slices.Contains(history.Agents, ag) {
		return "", false
	}
	if sid == "" {
		if hint != "" {
			return "", false
		}
		return "", true
	}
	home := h.d.agentDataHome()
	authPath := h.authoritativeTranscriptPath(ctx, ag, sid)
	if authPath != "" {
		if hint == "" {
			return authPath, true
		}
		if !sameSessionTranscriptPath(home, ag, sid, hint, authPath) {
			return "", false
		}
		// Grok 同会话可能同时存在 updates.jsonl / chat_history.jsonl / agent-transcripts，
		// 若客户端指向的本人文件实际存在且非符号链接，保留该精确文件路径以保持翻页偏移一致。
		if ag == "grok" && filepath.IsAbs(hint) {
			cleanHint := filepath.Clean(hint)
			if lst, err := os.Lstat(cleanHint); err == nil && lst.Mode()&os.ModeSymlink == 0 && lst.Mode().IsRegular() {
				return cleanHint, true
			}
		}
		return authPath, true
	}
	if hint != "" {
		// 文件尚未落盘或已被清理：仅当 hint 严格命中本人规范路径模式时放行返回空路径，
		// 交由下游返回 not_found 或进入 transcriptPending；跨会话或越界路径直接拒绝。
		if canonicalTranscriptPathForSession(home, ag, sid, hint) {
			return "", true
		}
		return "", false
	}
	return "", true
}

// SignChatMessages 为手机端消息中的 image-ref 签发安全句柄，并剥离宿主机目录路径。
// 强制归一化并校验 agent 白名单、非空 sessionId 以及 transcriptPath 归属，杜绝伪造与大小写别名失配。
func (h mobileHost) SignChatMessages(agentName, sessionID, transcriptPath string, msgs []history.ChatMessage) {
	if len(msgs) == 0 {
		return
	}
	ag := agent.NormalizeName(agentName)
	sid := strings.TrimSpace(sessionID)
	tpath := strings.TrimSpace(transcriptPath)
	canSign := ag != "" && sid != "" && slices.Contains(history.Agents, ag)
	if canSign && tpath != "" {
		resolved, ok := h.ResolveChatTranscriptPath(context.Background(), ag, sid, tpath)
		if !ok {
			canSign = false
		} else {
			tpath = resolved
		}
	}
	if canSign {
		h.d.signChatMessages(ag, sid, tpath, msgs)
	}
	for mi := range msgs {
		for bi := range msgs[mi].Blocks {
			b := &msgs[mi].Blocks[bi]
			if b.Type != "image-ref" {
				continue
			}
			b.Embedded = nil
			if p := strings.TrimSpace(b.Path); p != "" && filepath.IsAbs(p) {
				b.Path = filepath.Base(p)
			}
		}
	}
}

// SessionChatImage 按已签发安全句柄读取会话或排队图片预览，严格校验会话/终端权限绑定。
func (h mobileHost) SessionChatImage(ctx context.Context, raw json.RawMessage) (rpc.SessionChatImageResult, error) {
	res, err := h.d.mobileSessionChatImage(ctx, h, raw)
	return res, sanitizeMobileFSError(err, "chat image not found", "chat image access denied", "failed to load chat image")
}

// SessionChatContext 获取活跃终端 / (agent, sessionId) / 离线机器人成员的真实上下文明细并剥离宿主机路径。
func (h mobileHost) SessionChatContext(ctx context.Context, raw json.RawMessage) (rpc.SessionChatContextResult, error) {
	res, err := h.d.mobileSessionChatContext(ctx, h, raw)
	return res, sanitizeMobileFSError(err, "session context not found", "session context access denied", "failed to load session context")
}

// TaskShow 按 k_[0-9a-f]{8} 安全查询任务跳转元数据（绝不暴露 transcriptPath 或 report 宿主机路径）。
func (h mobileHost) TaskShow(ctx context.Context, taskID string) (mobile.TaskLookupResult, error) {
	res, err := h.d.mobileTaskShow(ctx, taskID)
	return res, sanitizeMobileFSError(err, "task not found", "task access denied", "failed to load task")
}

// TaskReportRead 按 k_[0-9a-f]{8} 安全读取任务 UTF-8 报告内容（拒绝符号链接、敏感凭据、越界路径与超大文件）。
func (h mobileHost) TaskReportRead(ctx context.Context, taskID string) (mobile.TaskReportResult, error) {
	res, err := h.d.mobileTaskReportRead(ctx, taskID)
	return res, sanitizeMobileFSError(err, "task report not found", "task report access denied", "failed to read task report")
}

func (d *Daemon) sanitizeMobileChatQueueItem(terminalID, sessionID string, it rpc.SessionChatQueueItem) mobile.ChatQueueItem {
	// 严禁回退 it.Text：it.Text 可能包含转义后的宿主机附件路径或 "> cite" 拼接串。
	rawText := it.RawText
	caption := strings.TrimSpace(it.Caption)
	if caption == "" {
		caption = strings.TrimSpace(rawText)
	}
	out := mobile.ChatQueueItem{
		ID:          it.ID,
		Caption:     caption,
		RawText:     rawText,
		Cites:       slices.Clone(it.Cites),
		CreatedAtMs: it.CreatedAtMs,
	}
	if len(it.Attachments) > 0 {
		out.Attachments = make([]mobile.ChatQueueAttachment, 0, len(it.Attachments))
		for _, att := range it.Attachments {
			name := strings.TrimSpace(att.Name)
			if name == "" && att.Path != "" {
				name = filepath.Base(att.Path)
			}
			var handle, imgRef string
			if filepath.IsAbs(att.Path) {
				handle = d.signChatQueueHandle(terminalID, sessionID, att.Path)
				if att.IsImage {
					imgRef = handle
				}
			}
			out.Attachments = append(out.Attachments, mobile.ChatQueueAttachment{
				Name:     name,
				IsImage:  att.IsImage,
				Handle:   handle,
				ImageRef: imgRef,
			})
		}
	}
	return out
}

func (d *Daemon) sanitizeMobileChatQueueState(terminalID, sessionID string, q rpc.SessionChatQueueState) mobile.ChatQueueState {
	items := make([]mobile.ChatQueueItem, 0, len(q.Items))
	for _, it := range q.Items {
		items = append(items, d.sanitizeMobileChatQueueItem(terminalID, sessionID, it))
	}
	return mobile.ChatQueueState{
		Paused:      q.Paused,
		PauseReason: q.PauseReason,
		PauseError:  q.PauseError,
		Items:       items,
	}
}

func (d *Daemon) sanitizeMobileChatQueueResult(terminalID, sessionID string, res rpc.SessionChatQueueResult) mobile.ChatQueueResult {
	out := mobile.ChatQueueResult{
		Terminal:     res.Terminal,
		ItemID:       res.ItemID,
		Deduplicated: res.Deduplicated,
		Queue:        d.sanitizeMobileChatQueueState(terminalID, sessionID, res.Queue),
	}
	if res.Removed != nil {
		rm := d.sanitizeMobileChatQueueItem(terminalID, sessionID, *res.Removed)
		out.Removed = &rm
	}
	return out
}

func sanitizeMobileChatTasksState(raw rpc.SessionChatTasksState) mobile.ChatTasksState {
	items := make([]mobile.ChatTaskItem, 0, len(raw.Items))
	for _, it := range raw.Items {
		item := mobile.ChatTaskItem{
			ID:          it.ID,
			Kind:        it.Kind,
			Status:      it.Status,
			Command:     it.Command,
			Description: it.Description,
			TerminalID:  it.TerminalID,
			ParentID:    it.ParentID,
			Depth:       it.Depth,
			Agent:       it.Agent,
			Summary:     it.Summary,
			HasReport:   strings.TrimSpace(it.Report) != "",
			StartedAtMs: it.StartedAtMs,
			EndedAtMs:   it.EndedAtMs,
		}
		if it.ExitCode != nil {
			code := *it.ExitCode
			item.ExitCode = &code
		}
		items = append(items, item)
	}
	return mobile.ChatTasksState{
		RunningCount: raw.RunningCount,
		Items:        items,
	}
}

type mobileChatQueueAttachIn struct {
	Staged   string  `json:"staged"`
	ImageRef string  `json:"imageRef"`
	Handle   string  `json:"handle"`
	Name     string  `json:"name"`
	IsImage  *bool   `json:"isImage"`
	Path     *string `json:"path"`
}

type mobileChatQueueEnqueueIn struct {
	Terminal          string                    `json:"terminal"`
	Text              string                    `json:"text"`
	Caption           string                    `json:"caption"`
	RawText           string                    `json:"rawText"`
	Cites             []string                  `json:"cites"`
	Attachments       []mobileChatQueueAttachIn `json:"attachments"`
	ExpectedSessionID string                    `json:"expectedSessionId"`
	RequestID         string                    `json:"requestId"`
}

func decodeMobileStrictObject(raw json.RawMessage, allowed map[string]bool) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "parameters must be a JSON object")
	}
	fields := map[string]json.RawMessage{}
	for dec.More() {
		ktok, err := dec.Token()
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
		}
		key, ok := ktok.(string)
		if !ok {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
		}
		if key == "path" || key == "transcriptPath" || key == "report" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "host file paths are not allowed")
		}
		if !allowed[key] {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "unknown parameter %q", key)
		}
		if _, dup := fields[key]; dup {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "duplicate parameter %q", key)
		}
		var val json.RawMessage
		if err := dec.Decode(&val); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameter %q", key)
		}
		fields[key] = val
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
	}
	if delim, ok := endTok.(json.Delim); !ok || delim != '}' {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid parameters")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "unexpected trailing data")
	}
	return fields, nil
}

func (d *Daemon) mobileSessionChatQueueEnqueue(ctx context.Context, device string, raw json.RawMessage) (any, error) {
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		topFields, err := decodeMobileStrictObject(raw, map[string]bool{
			"terminal":          true,
			"text":              true,
			"caption":           true,
			"rawText":           true,
			"cites":             true,
			"attachments":       true,
			"expectedSessionId": true,
			"requestId":         true,
		})
		if err != nil {
			return nil, err
		}
		// 对 attachments[] 逐元素执行严格键校验，拦截 "path": null、未知字段与重复键。
		if rawAtts, has := topFields["attachments"]; has && len(bytes.TrimSpace(rawAtts)) > 0 && string(bytes.TrimSpace(rawAtts)) != "null" {
			var elems []json.RawMessage
			if err := json.Unmarshal(rawAtts, &elems); err != nil {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid attachments parameter")
			}
			attAllowed := map[string]bool{
				"staged":   true,
				"imageRef": true,
				"handle":   true,
				"name":     true,
				"isImage":  true,
			}
			for _, elem := range elems {
				if _, aerr := decodeMobileStrictObject(elem, attAllowed); aerr != nil {
					return nil, aerr
				}
			}
		}

		var in mobileChatQueueEnqueueIn
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.queue.enqueue parameters")
		}
		tid := strings.TrimSpace(in.Terminal)
		if tid == "" {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal is required")
		}
		reqID := strings.TrimSpace(in.RequestID)
		if len(reqID) > agent.MaxSendRequestIDLen {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "requestId too long")
		}
		if len(in.Attachments) > maxChatQueueAttachments {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "too many attachments (max %d)", maxChatQueueAttachments)
		}
		var stagedIDs []string
		for _, att := range in.Attachments {
			if att.Path != nil {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "chat queue attachments cannot specify host path")
			}
			staged := strings.TrimSpace(att.Staged)
			ref := cmp.Or(strings.TrimSpace(att.Handle), strings.TrimSpace(att.ImageRef))
			if (staged == "" && ref == "") || (staged != "" && ref != "") {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "chat queue attachment must specify staged upload or handle")
			}
			if staged != "" {
				stagedIDs = append(stagedIDs, staged)
			}
		}

		s := d.liveSession(tid)
		if s == nil {
			return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
		}
		if err := d.mustRunning(s); err != nil {
			return nil, err
		}
		if d.liveTerminalAgent(s) == "" {
			return nil, rpc.Errorf(rpc.CodeConflict, "terminal has no active agent")
		}
		expectedSID := strings.TrimSpace(in.ExpectedSessionID)
		curSID := d.terminalQueueSessionID(s)
		if expectedSID != "" && curSID != expectedSID {
			return nil, rpc.Errorf(rpc.CodeConflict, "terminal session changed; refresh chat before queuing")
		}

		// 带 staged 附件的重试必须在 withMobileStages 前去重，避免首次成功清理暂存后重试误报 upload_expired。
		var mobileClaim *agent.SendDedupClaim
		forwardReqID := reqID
		if reqID != "" && len(stagedIDs) > 0 {
			forwardReqID = ""
			dedupKey := "mqueue:" + device + "\x00" + expectedSID + "\x00" + reqID
			digest := agent.SendPayloadDigest(struct {
				Terminal          string
				Text              string
				Caption           string
				RawText           string
				Cites             []string
				Attachments       []mobileChatQueueAttachIn
				ExpectedSessionID string
			}{s.ID, in.Text, in.Caption, in.RawText, in.Cites, in.Attachments, expectedSID})
			var cached any
			var hit bool
			var derr error
			mobileClaim, cached, hit, derr = d.sendDedup.Begin(opCtx, s.ID, dedupKey, digest)
			if derr != nil {
				if errors.Is(derr, agent.ErrSendRequestConflict) {
					return nil, rpc.Errorf(rpc.CodeConflict, "%v", derr)
				}
				return nil, derr
			}
			if hit {
				itemID, _ := cached.(string)
				return mobile.ChatQueueResult{
					Terminal:     s.ID,
					ItemID:       itemID,
					Deduplicated: true,
					Queue:        d.sanitizeMobileChatQueueState(s.ID, curSID, s.chatQueue.snapshot()),
				}, nil
			}
			defer mobileClaim.Abort()
		}

		runEnqueue := func(stagedFiles []discAttachIn) (any, error) {
			var createdDirs []string
			defer func() {
				d.releasePendingMobileQueueDirs(createdDirs)
			}()
			var consumedLeases []string
			usedPaths := map[string]bool{}
			cleanupCreated := func() {
				for _, dir := range createdDirs {
					_ = os.RemoveAll(dir)
				}
			}
			atts := make([]rpc.SessionChatQueueAttachment, 0, len(in.Attachments))
			stageIdx := 0
			for _, att := range in.Attachments {
				if strings.TrimSpace(att.Staged) != "" {
					sf := stagedFiles[stageIdx]
					stageIdx++
					displayName := cmp.Or(safeFileName(att.Name), sf.Name)
					dstPath, subDir, isImg, err := d.materializeMobileChatAttachment(sf.Path, displayName, att.IsImage)
					if err != nil {
						cleanupCreated()
						return nil, err
					}
					createdDirs = append(createdDirs, subDir)
					atts = append(atts, rpc.SessionChatQueueAttachment{
						Path:    dstPath,
						Name:    cmp.Or(displayName, filepath.Base(dstPath)),
						IsImage: isImg,
					})
					continue
				}

				refStr := cmp.Or(strings.TrimSpace(att.Handle), strings.TrimSpace(att.ImageRef))
				ref, err := d.verifyChatQueueHandle(refStr)
				if err != nil {
					cleanupCreated()
					return nil, err
				}
				// 严格核对终端与会话绑定（任一方为空而另一方非空也视为失配），阻断跨 /clear 串用。
				if ref.T != s.ID || ref.S != curSID {
					cleanupCreated()
					return nil, rpc.Errorf(rpc.CodePermissionDenied, "attachment handle does not belong to this session")
				}
				cleanP := filepath.Clean(ref.P)
				inQueue := s.chatQueue.hasAttachmentPath(cleanP)
				hasLease := d.hasValidMobileQueueRecallLease(s.ID, curSID, cleanP)
				if !inQueue && !hasLease {
					cleanupCreated()
					return nil, rpc.Errorf(rpc.CodeNotFound, "chat queue attachment handle expired or removed")
				}
				if err := verifyRegularNonSymlinkAttachment(cleanP, d.cfg.Home); err != nil {
					cleanupCreated()
					return nil, err
				}
				displayName := cmp.Or(safeFileName(att.Name), filepath.Base(cleanP))
				// 若该路径已在队列中被其他条目占用，或同批请求重复传入同一句柄，则安全拷贝到新专有目录以实现隔离删除。
				if inQueue || usedPaths[cleanP] {
					dstPath, subDir, isImg, merr := d.materializeMobileChatAttachment(cleanP, displayName, att.IsImage)
					if merr != nil {
						cleanupCreated()
						return nil, merr
					}
					createdDirs = append(createdDirs, subDir)
					atts = append(atts, rpc.SessionChatQueueAttachment{
						Path:    dstPath,
						Name:    cmp.Or(displayName, filepath.Base(dstPath)),
						IsImage: isImg,
					})
					continue
				}
				usedPaths[cleanP] = true
				if hasLease {
					consumedLeases = append(consumedLeases, cleanP)
				}
				isImg := false
				if att.IsImage != nil {
					isImg = *att.IsImage
				} else if head, rerr := readFileHead(cleanP, 16); rerr == nil {
					_, isImg = sniffMobileImageExt(head)
				}
				atts = append(atts, rpc.SessionChatQueueAttachment{
					Path:    cleanP,
					Name:    displayName,
					IsImage: isImg,
				})
			}

			params := rpc.SessionChatQueueEnqueueParams{
				Terminal:          s.ID,
				Text:              in.Text,
				Caption:           in.Caption,
				RawText:           in.RawText,
				Cites:             in.Cites,
				Attachments:       atts,
				ExpectedSessionID: expectedSID,
				RequestID:         forwardReqID,
			}
			b, err := json.Marshal(params)
			if err != nil {
				cleanupCreated()
				return nil, err
			}
			resAny, err := d.sessionChatQueueEnqueue(opCtx, b)
			if err != nil {
				cleanupCreated()
				return nil, err
			}
			res := resAny.(rpc.SessionChatQueueResult)
			if res.Deduplicated {
				cleanupCreated()
			} else {
				d.consumeMobileQueueRecallLeases(consumedLeases)
			}
			if mobileClaim != nil {
				mobileClaim.Commit(res.ItemID)
			}
			return d.sanitizeMobileChatQueueResult(s.ID, d.terminalQueueSessionID(s), res), nil
		}

		if len(stagedIDs) > 0 {
			return d.withMobileStages(device, stagedIDs, runEnqueue)
		}
		return runEnqueue(nil)
	})
}

func readFileHead(path string, n int) ([]byte, error) {
	lst, err := os.Lstat(path)
	if err != nil || lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	f, _, err := openVerifiedRegularFile(path, lst)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, n)
	got, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:got], nil
}

func verifyRegularNonSymlinkAttachment(path, posseHome string) error {
	if !filepath.IsAbs(path) {
		return rpc.Errorf(rpc.CodeBadRequest, "invalid attachment path")
	}
	if chatImageSensitivePath(path, posseHome) {
		return rpc.Errorf(rpc.CodePermissionDenied, "attachment path is not allowed")
	}
	lst, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return rpc.Errorf(rpc.CodeNotFound, "attachment file not found")
		}
		return err
	}
	if lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
		return rpc.Errorf(rpc.CodePermissionDenied, "attachment must be a regular file")
	}
	if lst.Size() > discMaxAttachSize {
		return rpc.Errorf(rpc.CodeBadRequest, "attachment exceeds maximum size")
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return rpc.Errorf(rpc.CodeNotFound, "attachment file not found")
	}
	if chatImageSensitivePath(realPath, posseHome) {
		return rpc.Errorf(rpc.CodePermissionDenied, "attachment path is not allowed")
	}
	return nil
}

func (d *Daemon) mobileChatQueueUploadRoot() (string, error) {
	if strings.TrimSpace(d.cfg.Home) == "" {
		return "", rpc.Errorf(rpc.CodeInternal, "daemon home is not configured")
	}
	root := filepath.Join(d.cfg.Home, mobileChatQueueUploadDir)
	if fi, err := os.Lstat(root); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return "", rpc.Errorf(rpc.CodeInternal, "chat queue upload directory is not a regular directory")
		}
		return root, nil
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	return root, nil
}

// checkMobileChatQueueUploadQuota 仅对 activeDirs（在队 + inFlight + 有效召回租约 + 落盘中）硬性限制配额；
// 当磁盘总目录数或总字节触及上限时，按 ModTime 从旧到新优先驱逐非 activeDirs 的已投递目录，避免空队列误报配额已满。
func (d *Daemon) checkMobileChatQueueUploadQuota(root string, incomingBytes int64) error {
	type dirStat struct {
		name    string
		path    string
		modTime time.Time
		size    int64
	}
	scan := func() (activeCount int, activeBytes int64, totalCount int, totalBytes int64, evictable []dirStat) {
		now := mobileChatQueueNow()
		activeDirs, expiredPaths := d.collectActiveAndLeasedMobileQueueUploadDirs(now)
		for _, p := range expiredPaths {
			if subDir, ok := isSafeOwnedMobileQueueUpload(d.cfg.Home, p); ok {
				if _, busy := activeDirs[filepath.Base(subDir)]; !busy {
					_ = os.RemoveAll(subDir)
				}
			}
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			return 0, 0, 0, 0, nil
		}
		for _, ent := range entries {
			if !ent.IsDir() || ent.Type()&os.ModeSymlink != 0 {
				continue
			}
			sub := filepath.Join(root, ent.Name())
			var sz int64
			subEnts, _ := os.ReadDir(sub)
			for _, f := range subEnts {
				if info, ierr := f.Info(); ierr == nil && info.Mode().IsRegular() {
					sz += info.Size()
				}
			}
			totalCount++
			totalBytes += sz
			if _, busy := activeDirs[ent.Name()]; busy {
				activeCount++
				activeBytes += sz
				continue
			}
			var modTime time.Time
			if info, ierr := ent.Info(); ierr == nil {
				modTime = info.ModTime()
			}
			evictable = append(evictable, dirStat{
				name:    ent.Name(),
				path:    sub,
				modTime: modTime,
				size:    sz,
			})
		}
		return activeCount, activeBytes, totalCount, totalBytes, evictable
	}

	activeCount, activeBytes, totalCount, totalBytes, evictable := scan()
	if activeCount >= mobileChatQueueMaxDirs || activeBytes+incomingBytes > mobileChatQueueMaxTotalBytes {
		return rpc.Errorf(rpc.CodeConflict, "too many queued attachments; remove unused items first")
	}
	if totalCount >= mobileChatQueueMaxDirs || totalBytes+incomingBytes > mobileChatQueueMaxTotalBytes {
		slices.SortFunc(evictable, func(a, b dirStat) int {
			if !a.modTime.Equal(b.modTime) {
				if a.modTime.Before(b.modTime) {
					return -1
				}
				return 1
			}
			return strings.Compare(a.name, b.name)
		})
		for _, ev := range evictable {
			if totalCount < mobileChatQueueMaxDirs && totalBytes+incomingBytes <= mobileChatQueueMaxTotalBytes {
				break
			}
			_ = os.RemoveAll(ev.path)
			totalCount--
			totalBytes -= ev.size
		}
		if totalCount >= mobileChatQueueMaxDirs || totalBytes+incomingBytes > mobileChatQueueMaxTotalBytes {
			return rpc.Errorf(rpc.CodeConflict, "too many queued attachments; remove unused items first")
		}
	}
	return nil
}

func randomShortHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sniffMobileImageExt(head []byte) (ext string, isImage bool) {
	switch {
	case bytes.HasPrefix(head, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return ".png", true
	case bytes.HasPrefix(head, []byte{0xff, 0xd8, 0xff}):
		return ".jpg", true
	case bytes.HasPrefix(head, []byte("GIF8")):
		return ".gif", true
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return ".webp", true
	default:
		return "", false
	}
}

// materializeMobileChatAttachment 校验暂存或复用文件非符号链接且未超限，
// 安全拷贝至独立的 $POSSE_HOME/chat-queue-uploads/q_<16hex>/ 目录供排队发送，与 $POSSE_HOME/t 24h 清理物理隔离。
func (d *Daemon) materializeMobileChatAttachment(srcPath, displayName string, isImageHint *bool) (dstPath, subDir string, isImage bool, err error) {
	lst, err := os.Lstat(srcPath)
	if err != nil {
		if os.IsNotExist(err) {
			return "", "", false, rpc.Errorf("upload_expired", "chat upload expired; upload the file again")
		}
		return "", "", false, err
	}
	if lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
		return "", "", false, rpc.Errorf(rpc.CodePermissionDenied, "staged attachment must be a regular file")
	}
	if lst.Size() > discMaxAttachSize {
		return "", "", false, rpc.Errorf(rpc.CodeBadRequest, "attachment exceeds maximum size")
	}
	f, _, err := openVerifiedRegularFile(srcPath, lst)
	if err != nil {
		return "", "", false, err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, discMaxAttachSize+1))
	if err != nil {
		return "", "", false, err
	}
	if int64(len(data)) > discMaxAttachSize {
		return "", "", false, rpc.Errorf(rpc.CodeBadRequest, "attachment exceeds maximum size")
	}

	sniffExt, sniffImg := sniffMobileImageExt(data)
	if isImageHint != nil {
		isImage = *isImageHint
	} else {
		isImage = sniffImg
	}

	root, err := d.mobileChatQueueUploadRoot()
	if err != nil {
		return "", "", false, err
	}
	if err := d.checkMobileChatQueueUploadQuota(root, int64(len(data))); err != nil {
		return "", "", false, err
	}
	for range 8 {
		dirName := "q_" + randomShortHex(8)
		cand := filepath.Join(root, dirName)
		d.retainPendingMobileQueueDir(dirName)
		if mkErr := os.Mkdir(cand, 0o700); mkErr == nil {
			subDir = cand
			break
		} else {
			d.releasePendingMobileQueueDirs([]string{dirName})
			if !errors.Is(mkErr, os.ErrExist) {
				return "", "", false, mkErr
			}
		}
	}
	if subDir == "" {
		return "", "", false, rpc.Errorf(rpc.CodeInternal, "failed to allocate upload directory")
	}
	fname := safeFileName(displayName)
	if fname == "" {
		if sniffExt != "" {
			fname = "image" + sniffExt
		} else {
			fname = "attachment.bin"
		}
	}
	candPath := filepath.Join(subDir, fname)
	if chatImageSensitivePath(candPath, d.cfg.Home) {
		fname = "m_" + fname
		candPath = filepath.Join(subDir, fname)
	}
	outFile, err := os.OpenFile(candPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		d.releasePendingMobileQueueDirs([]string{subDir})
		_ = os.RemoveAll(subDir)
		return "", "", false, err
	}
	if _, err := outFile.Write(data); err != nil {
		outFile.Close()
		d.releasePendingMobileQueueDirs([]string{subDir})
		_ = os.RemoveAll(subDir)
		return "", "", false, err
	}
	if err := outFile.Close(); err != nil {
		d.releasePendingMobileQueueDirs([]string{subDir})
		_ = os.RemoveAll(subDir)
		return "", "", false, err
	}
	return filepath.Clean(candPath), subDir, isImage, nil
}

func (d *Daemon) mobileSessionChatQueueRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		if _, err := decodeMobileStrictObject(raw, map[string]bool{
			"terminal":          true,
			"itemId":            true,
			"attachmentIndex":   true,
			"skipCleanup":       true,
			"expectedSessionId": true,
		}); err != nil {
			return nil, err
		}
		var p rpc.SessionChatQueueRemoveParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.queue.remove parameters")
		}
		b, _ := json.Marshal(p)
		resAny, err := d.sessionChatQueueRemove(opCtx, b)
		if err != nil {
			return nil, err
		}
		res := resAny.(rpc.SessionChatQueueResult)
		curSID := d.terminalQueueSessionID(d.liveSession(res.Terminal))
		return d.sanitizeMobileChatQueueResult(res.Terminal, curSID, res), nil
	})
}

func (d *Daemon) mobileSessionChatQueueSendNow(ctx context.Context, raw json.RawMessage) (any, error) {
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		if _, err := decodeMobileStrictObject(raw, map[string]bool{
			"terminal":          true,
			"itemId":            true,
			"expectedSessionId": true,
		}); err != nil {
			return nil, err
		}
		var p rpc.SessionChatQueueSendNowParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.queue.sendNow parameters")
		}
		b, _ := json.Marshal(p)
		resAny, err := d.sessionChatQueueSendNow(opCtx, b)
		if err != nil {
			return nil, err
		}
		res := resAny.(rpc.SessionChatQueueResult)
		curSID := d.terminalQueueSessionID(d.liveSession(res.Terminal))
		return d.sanitizeMobileChatQueueResult(res.Terminal, curSID, res), nil
	})
}

func (d *Daemon) mobileSessionChatQueueResume(ctx context.Context, raw json.RawMessage) (any, error) {
	return withWorkspaceOp(d, ctx, func(opCtx context.Context) (any, error) {
		if !d.canDispatch() {
			return nil, rpc.Errorf(rpc.CodeBusy, "workspace writes are blocked during handoff")
		}
		if _, err := decodeMobileStrictObject(raw, map[string]bool{
			"terminal":          true,
			"expectedSessionId": true,
		}); err != nil {
			return nil, err
		}
		var p rpc.SessionChatQueueResumeParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.queue.resume parameters")
		}
		b, _ := json.Marshal(p)
		resAny, err := d.sessionChatQueueResume(opCtx, b)
		if err != nil {
			return nil, err
		}
		res := resAny.(rpc.SessionChatQueueResult)
		curSID := d.terminalQueueSessionID(d.liveSession(res.Terminal))
		return d.sanitizeMobileChatQueueResult(res.Terminal, curSID, res), nil
	})
}

func (d *Daemon) mobileSessionChatImage(ctx context.Context, h mobileHost, raw json.RawMessage) (rpc.SessionChatImageResult, error) {
	if _, err := decodeMobileStrictObject(raw, map[string]bool{
		"handle":    true,
		"ref":       true,
		"terminal":  true,
		"agent":     true,
		"sessionId": true,
		"maxPx":     true,
	}); err != nil {
		return rpc.SessionChatImageResult{}, err
	}
	var p struct {
		Handle    string `json:"handle"`
		Ref       string `json:"ref"`
		Terminal  string `json:"terminal"`
		Agent     string `json:"agent"`
		SessionID string `json:"sessionId"`
		MaxPx     int    `json:"maxPx"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.image parameters")
	}
	refStr := cmp.Or(strings.TrimSpace(p.Handle), strings.TrimSpace(p.Ref))
	if refStr == "" {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "image handle is required")
	}

	tid := strings.TrimSpace(p.Terminal)
	ag := agent.NormalizeName(p.Agent)
	sid := strings.TrimSpace(p.SessionID)
	if tid == "" && (ag == "" || sid == "") {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "terminal or agent and sessionId are required")
	}

	// 1. 优先尝试按独立密码学域校验排队附件句柄。
	if qref, qerr := d.verifyChatQueueHandle(refStr); qerr == nil {
		var s *session
		var curSID string
		if tid != "" {
			if tid != qref.T {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not belong to terminal %s", tid)
			}
			s = d.liveSession(tid)
			if s == nil || !s.Running() {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
			}
			curSID = d.terminalQueueSessionID(s)
			if curSID != qref.S {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeConflict, "terminal session changed; reload chat")
			}
			if sid != "" && sid != qref.S {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not belong to session %s", sid)
			}
		} else {
			t := h.SessionTerminal(ag, sid)
			if t == nil || t.Info().ID != qref.T || sid != qref.S {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not match active session")
			}
			s = d.liveSession(t.Info().ID)
			if s == nil || !s.Running() {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "terminal not found")
			}
			curSID = d.terminalQueueSessionID(s)
			if curSID != qref.S {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeConflict, "terminal session changed; reload chat")
			}
		}
		// 仅允许读取仍在队列内或仍在有效召回租约内的附件，彻底阻断已显式删除句柄的重放。
		if !s.chatQueue.hasAttachmentPath(qref.P) && !d.hasValidMobileQueueRecallLease(s.ID, curSID, qref.P) {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "chat image handle expired or removed")
		}
		lst, lerr := os.Lstat(qref.P)
		if lerr != nil {
			if os.IsNotExist(lerr) {
				return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "chat image not found")
			}
			return rpc.SessionChatImageResult{}, lerr
		}
		if lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "chat image target must be a regular file")
		}
		return d.readChatImageByRef(ctx, chatImageRefPayload{V: 1, K: "disk", S: qref.T + ":" + qref.S, P: qref.P}, p.MaxPx)
	}

	// 2. 否则按会话消息图片句柄（posse.chat-image.v1）验签并核对会话绑定。
	ref, err := d.verifyChatImageRef(refStr)
	if err != nil {
		return rpc.SessionChatImageResult{}, err
	}
	refAg, refSID, ok := strings.Cut(ref.S, ":")
	refAg = agent.NormalizeName(refAg)
	if !ok || refAg == "" || refSID == "" || !slices.Contains(history.Agents, refAg) {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "invalid image handle scope")
	}
	if tid != "" {
		s := d.liveSession(tid)
		if s == nil || !s.Running() {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
		}
		curAg, curSID, _ := d.terminalChatTarget(ctx, s, true)
		if curAg != refAg || curSID != refSID {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not belong to terminal %s", tid)
		}
		if (ag != "" && ag != refAg) || (sid != "" && sid != refSID) {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not match session")
		}
	} else {
		if ag != refAg || sid != refSID {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "image handle does not belong to session %s", sid)
		}
	}
	return d.readChatImageByRef(ctx, ref, p.MaxPx)
}

func (d *Daemon) mobileSessionChatContext(ctx context.Context, h mobileHost, raw json.RawMessage) (rpc.SessionChatContextResult, error) {
	if _, err := decodeMobileStrictObject(raw, map[string]bool{
		"terminal":   true,
		"agent":      true,
		"sessionId":  true,
		"discussion": true,
		"member":     true,
		"refresh":    true,
	}); err != nil {
		return rpc.SessionChatContextResult{}, err
	}
	var p struct {
		Terminal   string `json:"terminal"`
		Agent      string `json:"agent"`
		SessionID  string `json:"sessionId"`
		Discussion string `json:"discussion"`
		Member     string `json:"member"`
		Refresh    bool   `json:"refresh"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return rpc.SessionChatContextResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid session.chat.context parameters")
	}
	tid := strings.TrimSpace(p.Terminal)
	ag := agent.NormalizeName(p.Agent)
	sid := strings.TrimSpace(p.SessionID)
	discSel := strings.TrimSpace(p.Discussion)
	memSel := strings.TrimSpace(p.Member)

	var res rpc.SessionChatContextResult
	switch {
	case tid != "" || discSel != "" || memSel != "":
		b, _ := json.Marshal(rpc.SessionChatContextParams{
			Terminal:   tid,
			Discussion: discSel,
			Member:     memSel,
			Refresh:    p.Refresh,
		})
		v, err := d.sessionChatContext(ctx, b)
		if err != nil {
			return rpc.SessionChatContextResult{}, err
		}
		res = v.(rpc.SessionChatContextResult)
	case ag != "" && sid != "":
		if live := h.SessionTerminal(ag, sid); live != nil {
			b, _ := json.Marshal(rpc.SessionChatContextParams{
				Terminal: live.Info().ID,
				Refresh:  p.Refresh,
			})
			v, err := d.sessionChatContext(ctx, b)
			if err != nil {
				return rpc.SessionChatContextResult{}, err
			}
			res = v.(rpc.SessionChatContextResult)
		} else {
			// 离线会话严格走 live=false 纯磁盘只读路径，并复用 d.chatCtx 缓存与 singleflight 合并。
			resolvedPath := history.TranscriptPathIn(d.agentDataHome(), ag, sid, "")
			if resolvedPath == "" {
				if idx, ierr := d.historyIndex(); ierr == nil && idx != nil {
					qctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
					hs, ferr := idx.FindAgentSession(qctx, ag, sid)
					cancel()
					if ferr == nil && hs.Path != "" {
						resolvedPath = hs.Path
					}
				}
			}
			if resolvedPath == "" {
				res = rpc.SessionChatContextResult{Agent: ag, SessionID: sid}
			} else {
				stamp := chatContextStamp(resolvedPath)
				if ag == "grok" {
					if gStamp := history.GrokSessionDBStamp(d.agentDataHome(), sid, resolvedPath); gStamp != "" {
						stamp = stamp + "|grok:" + gStamp
					}
				}
				cacheSlot := "session:" + ag + ":" + sid
				cacheKey := fmt.Sprintf("%s|false|%s|%s|%s", cacheSlot, ag, sid, stamp)
				var err error
				res, err = d.getOrComputeChatContext(ctx, cacheSlot, cacheKey, p.Refresh, func(fetchCtx context.Context) rpc.SessionChatContextResult {
					model := ""
					if liveMeta := history.ReadSessionLiveMeta(ag, resolvedPath); liveMeta.Model != "" {
						model = liveMeta.Model
					}
					return d.computeSessionChatContext(fetchCtx, "", false, ag, sid, "", resolvedPath, model, "", nil, history.ContextBreakdown{}, false)
				})
				if err != nil {
					return rpc.SessionChatContextResult{}, err
				}
			}
		}
	default:
		return rpc.SessionChatContextResult{}, rpc.Errorf(rpc.CodeBadRequest, "terminal, discussion/member, or agent and sessionId are required")
	}

	return sanitizeMobileChatContext(res), nil
}

func looksLikeHostPath(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if filepath.IsAbs(s) {
		return true
	}
	if strings.HasPrefix(s, "~/") || strings.HasPrefix(s, "~\\") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") {
		return true
	}
	// Windows 盘符绝对路径（如 C:\... 或 C:/...）在 macOS 上 filepath.IsAbs 返回 false，显式兜底拦截。
	if len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return true
	}
	return false
}

// sanitizeMobileChatContext 深拷贝并剥离上下文明细中的所有宿主机路径，绝不原地修改 d.chatCtx 缓存。
func sanitizeMobileChatContext(in rpc.SessionChatContextResult) rpc.SessionChatContextResult {
	out := in
	if in.Percent != nil {
		v := *in.Percent
		out.Percent = &v
	}
	if len(in.Categories) > 0 {
		out.Categories = make([]rpc.SessionChatContextCategory, len(in.Categories))
		for i, cat := range in.Categories {
			cp := cat
			if cat.Percent != nil {
				v := *cat.Percent
				cp.Percent = &v
			}
			out.Categories[i] = cp
		}
	}
	if len(in.Sections) > 0 {
		out.Sections = make([]rpc.SessionChatContextSection, len(in.Sections))
		for i, sec := range in.Sections {
			cpSec := sec
			if len(sec.Items) > 0 {
				cpSec.Items = make([]rpc.SessionChatContextItem, len(sec.Items))
				for j, item := range sec.Items {
					cpItem := item
					if sec.ID == "memory_files" {
						if cpItem.Name != "" {
							cpItem.Name = filepath.Base(cpItem.Name)
						}
						cpItem.Detail = ""
					} else {
						if looksLikeHostPath(cpItem.Name) {
							cpItem.Name = filepath.Base(cpItem.Name)
						}
						if looksLikeHostPath(cpItem.Detail) {
							cpItem.Detail = ""
						}
					}
					if looksLikeHostPath(cpItem.Source) {
						cpItem.Source = ""
					}
					cpSec.Items[j] = cpItem
				}
			}
			out.Sections[i] = cpSec
		}
	}
	return out
}

func isValidDaemonTaskID(id string) bool {
	if len(id) != 10 || !strings.HasPrefix(id, "k_") {
		return false
	}
	for i := 2; i < len(id); i++ {
		ch := id[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

func (d *Daemon) mobileTaskShow(ctx context.Context, taskID string) (mobile.TaskLookupResult, error) {
	taskID = strings.TrimSpace(taskID)
	if !isValidDaemonTaskID(taskID) {
		return mobile.TaskLookupResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid taskId")
	}
	if d.store == nil {
		return mobile.TaskLookupResult{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found", taskID)
	}
	t, err := d.store.Task(taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return mobile.TaskLookupResult{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found", taskID)
		}
		return mobile.TaskLookupResult{}, err
	}
	s := d.liveSession(t.Worker)
	workerRunning := s != nil && s.Running()

	worktreeID := ""
	if t.WorkspaceID != "" {
		if w, werr := d.store.Workspace(t.WorkspaceID); werr == nil && w.ProjectID != "" {
			worktreeID = w.ProjectID + "::" + w.ID
		}
	}
	nativeSID, _ := d.resolveTaskNativeSession(ctx, t)

	discKey := strings.TrimSpace(t.DiscussionID)
	if discKey == "" {
		if origin, oerr := d.store.TaskOrigin(t.ID); oerr == nil {
			discKey = strings.TrimSpace(origin.DiscussionKey)
		}
	}
	ag := agent.NormalizeName(t.Agent)
	if ag == "" && s != nil {
		ag = agent.NormalizeName(s.agentName())
	}

	var startedAtMs, endedAtMs int64
	if !t.CreatedAt.IsZero() {
		startedAtMs = t.CreatedAt.UnixMilli()
	}
	if t.EndedAt != nil && !t.EndedAt.IsZero() {
		endedAtMs = t.EndedAt.UnixMilli()
	}
	return mobile.TaskLookupResult{
		ID:              t.ID,
		Title:           t.Title,
		Status:          t.Status,
		Agent:           ag,
		Summary:         t.Summary,
		TerminalID:      t.Worker,
		WorktreeID:      worktreeID,
		WorkerRunning:   workerRunning,
		NativeSessionID: nativeSID,
		HasReport:       strings.TrimSpace(t.Report) != "",
		DiscussionKey:   discKey,
		StartedAtMs:     startedAtMs,
		EndedAtMs:       endedAtMs,
	}, nil
}

// isMobileTaskReportSensitivePath 严格拦截工作区、用户家目录与 $POSSE_HOME 中的文本凭据与守护进程配置，
// 对齐 isSensitiveDeliveryPath，仅在 $POSSE_HOME 下放行合法草稿工作区 .posse/tasks/ 目录。
func isMobileTaskReportSensitivePath(candidate, posseHome string) bool {
	clean := filepath.Clean(candidate)
	if chatImageSensitivePath(clean, posseHome) {
		return true
	}
	slash := strings.ToLower(filepath.ToSlash(clean))
	for _, seg := range strings.Split(slash, "/") {
		switch seg {
		case ".git", ".ssh", ".aws", ".gnupg", ".kube", ".docker", ".azure":
			return true
		}
	}
	base := strings.ToLower(filepath.Base(clean))
	if base == ".env" || strings.HasPrefix(base, ".env.") ||
		strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") ||
		strings.HasSuffix(base, ".p12") || strings.HasSuffix(base, ".pfx") ||
		strings.HasSuffix(base, ".jks") || strings.HasSuffix(base, ".keystore") ||
		strings.HasPrefix(base, "id_rsa") || strings.HasPrefix(base, "id_ed25519") ||
		strings.HasPrefix(base, "id_ecdsa") || strings.HasPrefix(base, "id_dsa") {
		return true
	}
	switch base {
	case "credentials.json", "lark-bots.json", "mobile.json", "tailscale.json",
		"desk.json", "desktop-peers.json", "relay.json", "settings.json",
		".git-credentials", ".netrc", ".npmrc", ".pypirc":
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		homes := []string{filepath.Clean(home)}
		if realHome, rerr := filepath.EvalSymlinks(home); rerr == nil && realHome != "" && realHome != homes[0] {
			homes = append(homes, filepath.Clean(realHome))
		}
		for _, hdir := range homes {
			for _, sub := range []string{
				".claude", ".codex", ".gemini", ".grok", ".config",
				filepath.Join("Library", "Keychains"),
			} {
				if pathWithinDir(clean, filepath.Join(hdir, sub)) {
					return true
				}
			}
		}
	}
	if posseHome != "" {
		pHomes := []string{filepath.Clean(posseHome)}
		if realPH, rerr := filepath.EvalSymlinks(posseHome); rerr == nil && realPH != "" && realPH != pHomes[0] {
			pHomes = append(pHomes, filepath.Clean(realPH))
		}
		for _, ph := range pHomes {
			if !pathWithinDir(clean, ph) {
				continue
			}
			allowedDraftTasks := ""
			if chatDir := agent.ChatDir(ph); chatDir != "" {
				allowedDraftTasks = filepath.Join(chatDir, notesDirName, "tasks")
			}
			if allowedDraftTasks == "" || !pathWithinDir(clean, allowedDraftTasks) {
				return true
			}
		}
	}
	return false
}

func (d *Daemon) mobileTaskReportRead(_ context.Context, taskID string) (mobile.TaskReportResult, error) {
	taskID = strings.TrimSpace(taskID)
	if !isValidDaemonTaskID(taskID) {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid taskId")
	}
	if d.store == nil {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found", taskID)
	}
	t, err := d.store.Task(taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeNotFound, "task %s not found", taskID)
		}
		return mobile.TaskReportResult{}, err
	}
	rawReport := strings.TrimSpace(t.Report)
	if rawReport == "" {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeNotFound, "task report not found")
	}

	var allowedRoots []string
	var wsPath string
	if w, werr := d.store.Workspace(t.WorkspaceID); werr == nil {
		if strings.TrimSpace(w.Path) != "" {
			wsPath = filepath.Clean(w.Path)
			allowedRoots = append(allowedRoots, wsPath)
		}
		if p, perr := d.store.FindProject(w.ProjectID); perr == nil && strings.TrimSpace(p.Path) != "" {
			allowedRoots = append(allowedRoots, filepath.Clean(p.Path))
		}
	} else if ps, perr := d.store.Projects(); perr == nil {
		// worktree 被删除后，允许读取登记项目根下 $POSSE_NOTES/tasks/<taskID>/ 的持久报告。
		for _, p := range ps {
			if strings.TrimSpace(p.Path) != "" {
				allowedRoots = append(allowedRoots, filepath.Join(notesDir(p), "tasks", t.ID))
			}
		}
	}
	discKey := strings.TrimSpace(t.DiscussionID)
	if discKey == "" {
		if origin, oerr := d.store.TaskOrigin(t.ID); oerr == nil {
			discKey = strings.TrimSpace(origin.DiscussionKey)
		}
	}
	if discKey != "" {
		if disc, derr := d.store.Discussion(discKey); derr == nil {
			if root := d.discProjectRoot(disc); strings.TrimSpace(root) != "" {
				allowedRoots = append(allowedRoots, filepath.Clean(root))
			}
		}
	}

	var reportPath string
	if filepath.IsAbs(rawReport) {
		reportPath = filepath.Clean(rawReport)
	} else if wsPath != "" {
		reportPath = filepath.Clean(filepath.Join(wsPath, rawReport))
	} else {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeNotFound, "task report not found")
	}

	if isMobileTaskReportSensitivePath(reportPath, d.cfg.Home) {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodePermissionDenied, "task report path is not allowed")
	}

	f, openedFI, err := openTaskReportWithinRoots(reportPath, allowedRoots, d.cfg.Home)
	if err != nil {
		return mobile.TaskReportResult{}, err
	}
	defer f.Close()
	if openedFI.Size() > mobileTaskReportMaxBytes {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeBadRequest, "task report exceeds size limit")
	}
	data, err := io.ReadAll(io.LimitReader(f, mobileTaskReportMaxBytes+1))
	if err != nil {
		return mobile.TaskReportResult{}, err
	}
	if int64(len(data)) > mobileTaskReportMaxBytes {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeBadRequest, "task report exceeds size limit")
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return mobile.TaskReportResult{}, rpc.Errorf(rpc.CodeBadRequest, "task report is not valid UTF-8 text")
	}
	return mobile.TaskReportResult{
		TaskID:  t.ID,
		Name:    filepath.Base(reportPath),
		Content: string(data),
		Size:    int64(len(data)),
	}, nil
}

// openTaskReportWithinRoots 使用 os.OpenRoot 限域句柄逐段校验无符号链接并直接 root.OpenFile 打开报告，
// 从内核句柄层彻底封闭中间目录软链 ABA TOCTOU 与越界逃逸窗口。
func openTaskReportWithinRoots(reportPath string, roots []string, posseHome string) (*os.File, os.FileInfo, error) {
	isStrictlyInside := func(base, target string) (string, bool) {
		rel, rerr := filepath.Rel(base, target)
		if rerr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", false
		}
		return rel, true
	}
	var sawNotFound bool
rootLoop:
	for _, rootDir := range roots {
		cleanRoot := filepath.Clean(rootDir)
		realRoot, rerr := filepath.EvalSymlinks(cleanRoot)
		if rerr != nil {
			continue
		}
		rel, ok := isStrictlyInside(cleanRoot, reportPath)
		if !ok {
			rel, ok = isStrictlyInside(realRoot, reportPath)
			if !ok {
				continue
			}
		}
		// 复核规范化后的实际落盘路径同样不命中敏感凭据黑名单。
		if isMobileTaskReportSensitivePath(filepath.Join(realRoot, rel), posseHome) {
			return nil, nil, rpc.Errorf(rpc.CodePermissionDenied, "task report path is not allowed")
		}
		root, err := os.OpenRoot(realRoot)
		if err != nil {
			continue
		}
		segs := strings.Split(filepath.ToSlash(rel), "/")
		var cur string
		for i, seg := range segs {
			if seg == "" || seg == "." {
				continue
			}
			if cur == "" {
				cur = seg
			} else {
				cur = cur + "/" + seg
			}
			fi, lerr := root.Lstat(cur)
			if lerr != nil {
				root.Close()
				if errors.Is(lerr, fs.ErrNotExist) {
					sawNotFound = true
					continue rootLoop
				}
				return nil, nil, rpc.Errorf(rpc.CodePermissionDenied, "task report access denied")
			}
			if fi.Mode()&os.ModeSymlink != 0 {
				root.Close()
				return nil, nil, rpc.Errorf(rpc.CodePermissionDenied, "task report path contains symlink")
			}
			isLast := i == len(segs)-1
			if !isLast {
				if !fi.IsDir() {
					root.Close()
					return nil, nil, rpc.Errorf(rpc.CodePermissionDenied, "task report path is invalid")
				}
				continue
			}
			if !fi.Mode().IsRegular() {
				root.Close()
				return nil, nil, rpc.Errorf(rpc.CodePermissionDenied, "task report must be a regular file")
			}
			if fi.Size() > mobileTaskReportMaxBytes {
				root.Close()
				return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "task report exceeds size limit")
			}
		}
		f, oerr := root.OpenFile(filepath.ToSlash(rel), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		root.Close()
		if oerr != nil {
			if errors.Is(oerr, fs.ErrNotExist) {
				sawNotFound = true
				continue
			}
			return nil, nil, rpc.Errorf(rpc.CodePermissionDenied, "task report access denied")
		}
		st, serr := f.Stat()
		if serr != nil || !st.Mode().IsRegular() {
			f.Close()
			return nil, nil, rpc.Errorf(rpc.CodePermissionDenied, "task report must be a regular file")
		}
		return f, st, nil
	}
	if sawNotFound {
		return nil, nil, rpc.Errorf(rpc.CodeNotFound, "task report not found")
	}
	return nil, nil, rpc.Errorf(rpc.CodePermissionDenied, "task report is outside allowed workspace")
}
