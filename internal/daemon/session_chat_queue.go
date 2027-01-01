package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
)

const (
	maxChatQueueItems        = 20
	maxChatQueueAttachments  = 8
	chatQueueSendTimeout     = 20 * time.Second
	mobileChatQueueUploadDir = "chat-queue-uploads"
)

// chatQueueDequeueSettle 是终端进入 idle 后等待状态稳定的小延迟，避开 osc-stop 与 Stop hook 双触发竞态；测试可调短。
var chatQueueDequeueSettle = 150 * time.Millisecond

// chatQueueAwaitBusyGrace 是刚向 PTY 写入提交一条消息后等待 Agent 进入 working 的宽限期；
// 在看到新回合进入 busy 之前阻止迟到的旧 Stop hook 或新入队消息把下一条抢发进 PTY。
var chatQueueAwaitBusyGrace = 3 * time.Second

// chatQueueTransfer 用于热交接（handoff）与同会话重启切权限时无损迁移排队消息。
type chatQueueTransfer struct {
	home        string
	SessionID   string                     `json:"sessionId,omitempty"`
	Items       []rpc.SessionChatQueueItem `json:"items,omitempty"`
	Paused      bool                       `json:"paused,omitempty"`
	PauseReason string                     `json:"pauseReason,omitempty"`
	PauseError  string                     `json:"pauseError,omitempty"`
	Seq         uint64                     `json:"seq,omitempty"`
}

// sessionChatQueue 持有单个终端常驻的待发消息队列与广播通道。
// 队列使用独立互斥锁，绝不与 d.mu 或 s.mu 交叉持锁，避免死锁。
type sessionChatQueue struct {
	mu             sync.Mutex
	home           string
	onClear        func()
	closed         bool
	sessionID      string
	items          []rpc.SessionChatQueueItem
	paused         bool
	pauseReason    string
	pauseError     string
	inFlight       int
	inFlightPaths  []string
	awaitBusyAfter time.Time
	graceTimer     *time.Timer
	graceTimerFor  time.Time
	gen            uint64
	seq            uint64
	changeCh       chan struct{}
}

func (q *sessionChatQueue) stopGraceTimerLocked() {
	if q.graceTimer != nil {
		q.graceTimer.Stop()
		q.graceTimer = nil
	}
	q.graceTimerFor = time.Time{}
}

func collectItemAttachmentPaths(item rpc.SessionChatQueueItem) []string {
	if len(item.Attachments) == 0 {
		return nil
	}
	var out []string
	for _, att := range item.Attachments {
		if p := strings.TrimSpace(att.Path); p != "" {
			out = append(out, filepath.Clean(p))
		}
	}
	return out
}

func (q *sessionChatQueue) setOwner(home string, onClear func()) {
	q.mu.Lock()
	if home != "" {
		q.home = home
	}
	if onClear != nil {
		q.onClear = onClear
	}
	q.mu.Unlock()
}

func (q *sessionChatQueue) hasAttachmentPath(path string) bool {
	want := filepath.Clean(path)
	if want == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, it := range q.items {
		for _, att := range it.Attachments {
			if att.Path != "" && filepath.Clean(att.Path) == want {
				return true
			}
		}
	}
	for _, p := range q.inFlightPaths {
		if p != "" && filepath.Clean(p) == want {
			return true
		}
	}
	return false
}

func (q *sessionChatQueue) ownedUploadDirs(home string) map[string]struct{} {
	q.mu.Lock()
	if home == "" {
		home = q.home
	}
	var candidates []string
	for _, it := range q.items {
		for _, att := range it.Attachments {
			if att.Path != "" {
				candidates = append(candidates, att.Path)
			}
		}
	}
	if len(q.inFlightPaths) > 0 {
		candidates = append(candidates, q.inFlightPaths...)
	}
	q.mu.Unlock()

	var out map[string]struct{}
	for _, p := range candidates {
		if dir, ok := isSafeOwnedMobileQueueUpload(home, p); ok {
			if out == nil {
				out = map[string]struct{}{}
			}
			out[filepath.Base(dir)] = struct{}{}
		}
	}
	return out
}

func cloneQueueItem(it rpc.SessionChatQueueItem) rpc.SessionChatQueueItem {
	out := it
	if len(it.Cites) > 0 {
		out.Cites = slices.Clone(it.Cites)
	}
	if len(it.Attachments) > 0 {
		out.Attachments = slices.Clone(it.Attachments)
	}
	return out
}

func (q *sessionChatQueue) notifyLocked() {
	if q.changeCh != nil {
		close(q.changeCh)
		q.changeCh = nil
	}
}

func (q *sessionChatQueue) snapshotLocked() rpc.SessionChatQueueState {
	out := rpc.SessionChatQueueState{
		Paused:      q.paused,
		PauseReason: q.pauseReason,
		PauseError:  q.pauseError,
	}
	if len(q.items) > 0 {
		out.Items = make([]rpc.SessionChatQueueItem, len(q.items))
		for i, it := range q.items {
			out.Items[i] = cloneQueueItem(it)
		}
	}
	return out
}

func (q *sessionChatQueue) snapshot() rpc.SessionChatQueueState {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.snapshotLocked()
}

// snapshotAndWatch 在同一把锁内原子返回当前队列快照与下一次变更广播通道，彻底消除先读后订阅的漏唤醒窗口。
func (q *sessionChatQueue) snapshotAndWatch() (rpc.SessionChatQueueState, <-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.changeCh == nil {
		q.changeCh = make(chan struct{})
	}
	return q.snapshotLocked(), q.changeCh
}

func (q *sessionChatQueue) tryBeginInFlight() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.inFlight > 0 {
		return false
	}
	q.inFlight++
	q.gen++
	return true
}

func (q *sessionChatQueue) isInFlight() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.inFlight > 0
}

func (q *sessionChatQueue) finishInFlight(submittedAt time.Time) {
	q.mu.Lock()
	if q.inFlight > 0 {
		q.inFlight--
	}
	if q.inFlight == 0 {
		q.inFlightPaths = nil
	}
	if !submittedAt.IsZero() && submittedAt.After(q.awaitBusyAfter) {
		q.awaitBusyAfter = submittedAt
		q.gen++
	}
	q.mu.Unlock()
}

// pauseIfNonEmpty 在队列非空时置为暂停态并广播（用于手动点击停止或跨端中断键，防止排队消息立刻误发）。
func (q *sessionChatQueue) pauseIfNonEmpty(reason, errMsg string) bool {
	q.mu.Lock()
	if q.closed || len(q.items) == 0 {
		q.gen++
		q.mu.Unlock()
		return false
	}
	changed := !q.paused || q.pauseReason != reason || q.pauseError != errMsg
	q.paused = true
	q.pauseReason = reason
	q.pauseError = errMsg
	q.gen++
	if changed {
		q.notifyLocked()
	}
	q.mu.Unlock()
	return changed
}

func collectOwnedTempPaths(items []rpc.SessionChatQueueItem) []string {
	var out []string
	for _, it := range items {
		for _, att := range it.Attachments {
			if att.OwnedLocal && att.Path != "" {
				out = append(out, att.Path)
			}
		}
	}
	return out
}

// filterUnreferencedQueuePaths 过滤掉仍被队列余项或 inFlight 投递在途引用的路径，避免同路径多条目共享时误删仍在使用的附件。
func filterUnreferencedQueuePaths(candidates []string, remaining []rpc.SessionChatQueueItem, extraInUse ...string) []string {
	if len(candidates) == 0 {
		return nil
	}
	if len(remaining) == 0 && len(extraInUse) == 0 {
		return candidates
	}
	inUse := make(map[string]struct{})
	for _, it := range remaining {
		for _, att := range it.Attachments {
			if att.Path != "" {
				inUse[filepath.Clean(att.Path)] = struct{}{}
			}
		}
	}
	for _, p := range extraInUse {
		if p != "" {
			inUse[filepath.Clean(p)] = struct{}{}
		}
	}
	out := make([]string, 0, len(candidates))
	for _, p := range candidates {
		if _, busy := inUse[filepath.Clean(p)]; !busy {
			out = append(out, p)
		}
	}
	return out
}

// clearAndCleanup 清空队列并回收所有安全的本机临时粘贴图与手机排队上传目录（会话仍存活可继续入队）。
func (q *sessionChatQueue) clearAndCleanup() {
	q.mu.Lock()
	home := q.home
	onClear := q.onClear
	if len(q.items) == 0 && !q.paused && q.pauseReason == "" && q.pauseError == "" && q.awaitBusyAfter.IsZero() {
		q.sessionID = ""
		q.gen++
		q.mu.Unlock()
		if onClear != nil {
			onClear()
		}
		return
	}
	toDelete := filterUnreferencedQueuePaths(collectOwnedTempPaths(q.items), nil, q.inFlightPaths...)
	q.items = nil
	q.sessionID = ""
	q.paused = false
	q.pauseReason = ""
	q.pauseError = ""
	q.awaitBusyAfter = time.Time{}
	q.stopGraceTimerLocked()
	q.gen++
	q.notifyLocked()
	q.mu.Unlock()

	cleanupOwnedQueueFiles(home, toDelete)
	if onClear != nil {
		onClear()
	}
}

// closeAndCleanup 永久关闭终端队列并清理临时图与手机排队上传目录，阻止 s.Close 宽限期内在途出队失败后重插僵尸条目。
func (q *sessionChatQueue) closeAndCleanup() {
	q.mu.Lock()
	home := q.home
	onClear := q.onClear
	q.closed = true
	toDelete := filterUnreferencedQueuePaths(collectOwnedTempPaths(q.items), nil, q.inFlightPaths...)
	hadData := len(q.items) > 0 || q.paused || q.pauseReason != "" || q.pauseError != ""
	q.items = nil
	q.sessionID = ""
	q.paused = false
	q.pauseReason = ""
	q.pauseError = ""
	q.awaitBusyAfter = time.Time{}
	q.stopGraceTimerLocked()
	q.gen++
	if hadData {
		q.notifyLocked()
	}
	q.mu.Unlock()

	cleanupOwnedQueueFiles(home, toDelete)
	if onClear != nil {
		onClear()
	}
}

func (q *sessionChatQueue) clearIfSessionChanged(newSID string) {
	if newSID == "" {
		return
	}
	q.mu.Lock()
	if q.closed || q.sessionID == "" || q.sessionID == newSID {
		q.mu.Unlock()
		return
	}
	home := q.home
	onClear := q.onClear
	toDelete := filterUnreferencedQueuePaths(collectOwnedTempPaths(q.items), nil, q.inFlightPaths...)
	q.items = nil
	q.sessionID = newSID
	q.paused = false
	q.pauseReason = ""
	q.pauseError = ""
	q.awaitBusyAfter = time.Time{}
	q.stopGraceTimerLocked()
	q.gen++
	q.notifyLocked()
	q.mu.Unlock()

	cleanupOwnedQueueFiles(home, toDelete)
	if onClear != nil {
		onClear()
	}
}

// exportHandoff 复制队列状态供热交接使用（不删除原进程上的临时图片）。
func (q *sessionChatQueue) exportHandoff() *chatQueueTransfer {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 && !q.paused && q.seq == 0 {
		return nil
	}
	out := &chatQueueTransfer{
		home:        q.home,
		SessionID:   q.sessionID,
		Paused:      q.paused,
		PauseReason: q.pauseReason,
		PauseError:  q.pauseError,
		Seq:         q.seq,
	}
	if len(q.items) > 0 {
		out.Items = make([]rpc.SessionChatQueueItem, len(q.items))
		for i, it := range q.items {
			out.Items[i] = cloneQueueItem(it)
		}
	}
	return out
}

// takeForTransfer 在同会话原地重启（如切权限档位）前摘出队列并封口，不回收临时图片以便新会话承接。
func (q *sessionChatQueue) takeForTransfer() *chatQueueTransfer {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	if len(q.items) == 0 && !q.paused && q.seq == 0 {
		q.gen++
		return nil
	}
	out := &chatQueueTransfer{
		home:        q.home,
		SessionID:   q.sessionID,
		Paused:      q.paused,
		PauseReason: q.pauseReason,
		PauseError:  q.pauseError,
		Seq:         q.seq,
	}
	if len(q.items) > 0 {
		out.Items = make([]rpc.SessionChatQueueItem, len(q.items))
		for i, it := range q.items {
			out.Items[i] = cloneQueueItem(it)
		}
	}
	q.items = nil
	q.paused = false
	q.pauseReason = ""
	q.pauseError = ""
	q.awaitBusyAfter = time.Time{}
	q.stopGraceTimerLocked()
	q.gen++
	q.notifyLocked()
	return out
}

func (q *sessionChatQueue) importHandoff(tr *chatQueueTransfer) {
	if tr == nil {
		return
	}
	q.mu.Lock()
	q.sessionID = tr.SessionID
	q.paused = tr.Paused
	q.pauseReason = tr.PauseReason
	q.pauseError = tr.PauseError
	q.seq = tr.Seq
	if len(tr.Items) > 0 {
		q.items = make([]rpc.SessionChatQueueItem, len(tr.Items))
		for i, it := range tr.Items {
			cp := cloneQueueItem(it)
			for j := range cp.Attachments {
				cp.Attachments[j].OwnedLocal = isSafeOwnedQueueFile(q.home, cp.Attachments[j].Path)
			}
			q.items[i] = cp
		}
	}
	q.gen++
	q.notifyLocked()
	q.mu.Unlock()
}

func cleanupChatQueueTransfer(tr *chatQueueTransfer) {
	if tr == nil {
		return
	}
	cleanupOwnedQueueFiles(tr.home, collectOwnedTempPaths(tr.Items))
}

func rpcErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	var re *rpc.Error
	if errors.As(err, &re) && strings.TrimSpace(re.Message) != "" {
		return re.Message
	}
	return err.Error()
}

func isValidMobileQueueSubdir(name string) bool {
	if len(name) != 18 || !strings.HasPrefix(name, "q_") {
		return false
	}
	for i := 2; i < len(name); i++ {
		ch := name[i]
		if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
			return false
		}
	}
	return true
}

// isSafeOwnedMobileQueueUpload 严格核对文件位于 $POSSE_HOME/chat-queue-uploads/q_<16hex>/ 下且目录与文件均非符号链接。
func isSafeOwnedMobileQueueUpload(home, path string) (string, bool) {
	if strings.TrimSpace(home) == "" || path == "" || !filepath.IsAbs(path) {
		return "", false
	}
	clean := filepath.Clean(path)
	subDir := filepath.Dir(clean)
	if !isValidMobileQueueSubdir(filepath.Base(subDir)) {
		return "", false
	}
	baseRoot := filepath.Clean(filepath.Join(home, mobileChatQueueUploadDir))
	parentRoot := filepath.Clean(filepath.Dir(subDir))
	rootOK := parentRoot == baseRoot
	if !rootOK {
		if rParent, e1 := filepath.EvalSymlinks(parentRoot); e1 == nil {
			if rBase, e2 := filepath.EvalSymlinks(baseRoot); e2 == nil && rParent == rBase {
				rootOK = true
			}
		}
	}
	if !rootOK {
		return "", false
	}
	dirFI, err := os.Lstat(subDir)
	if err != nil || dirFI.Mode()&os.ModeSymlink != 0 || !dirFI.IsDir() {
		return "", false
	}
	fileFI, err := os.Lstat(clean)
	if err != nil || fileFI.Mode()&os.ModeSymlink != 0 || !fileFI.Mode().IsRegular() {
		return "", false
	}
	return subDir, true
}

func isSafeOwnedQueueFile(home, path string) bool {
	if isSafeOwnedPasteTemp(path) {
		return true
	}
	_, ok := isSafeOwnedMobileQueueUpload(home, path)
	return ok
}

func cleanupOwnedQueueFiles(home string, paths []string) {
	for _, p := range paths {
		if isSafeOwnedPasteTemp(p) {
			_ = os.Remove(p)
			continue
		}
		if subDir, ok := isSafeOwnedMobileQueueUpload(home, p); ok {
			_ = os.RemoveAll(subDir)
		}
	}
}

// touchOwnedMobileQueueUploadDirs 在排队消息成功投递到 PTY 后刷新其专有上传目录 ModTime，
// 保证已投递附件从投递时刻起保留 24 小时，供长回合工具读取与手机聊天页回看图片。
func touchOwnedMobileQueueUploadDirs(home string, atts []rpc.SessionChatQueueAttachment, now time.Time) {
	if strings.TrimSpace(home) == "" || len(atts) == 0 {
		return
	}
	seen := map[string]bool{}
	for _, att := range atts {
		subDir, ok := isSafeOwnedMobileQueueUpload(home, att.Path)
		if !ok || seen[subDir] {
			continue
		}
		seen[subDir] = true
		_ = os.Chtimes(subDir, now, now)
	}
}

func (q *sessionChatQueue) autoDequeueCandidate(lastBusy, now time.Time) (gen uint64, retryAfter time.Duration, ok bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.paused || q.inFlight > 0 || len(q.items) == 0 {
		return 0, 0, false
	}
	if !q.awaitBusyAfter.IsZero() {
		if !lastBusy.After(q.awaitBusyAfter) {
			if rem := chatQueueAwaitBusyGrace - now.Sub(q.awaitBusyAfter); rem > 0 {
				return q.gen, rem, false
			}
		}
		q.awaitBusyAfter = time.Time{}
		q.stopGraceTimerLocked()
	}
	return q.gen, 0, true
}

// armGraceRecheck 在 awaitBusyAfter 宽限期内预约单次到期唤醒，防止未观察到 StatusWorking 转换时队列永久停摆。
func (q *sessionChatQueue) armGraceRecheck(delay time.Duration, fn func()) {
	if delay <= 0 {
		delay = time.Millisecond
	}
	q.mu.Lock()
	if q.closed || q.paused || len(q.items) == 0 || q.awaitBusyAfter.IsZero() {
		q.mu.Unlock()
		return
	}
	target := q.awaitBusyAfter
	if q.graceTimer != nil && q.graceTimerFor.Equal(target) {
		q.mu.Unlock()
		return
	}
	q.stopGraceTimerLocked()
	q.graceTimerFor = target
	q.graceTimer = time.AfterFunc(delay, func() {
		q.mu.Lock()
		if q.graceTimerFor.Equal(target) {
			q.graceTimer = nil
			q.graceTimerFor = time.Time{}
		}
		q.mu.Unlock()
		fn()
	})
	q.mu.Unlock()
}

// isSafeOwnedPasteTemp 严格核对本机临时目录下的普通 posse-paste-*.png 文件，拒绝符号链接、目录与外部用户文件。
func isSafeOwnedPasteTemp(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	base := filepath.Base(path)
	if !strings.HasPrefix(base, "posse-paste-") || strings.ToLower(filepath.Ext(base)) != ".png" {
		return false
	}
	dir := filepath.Clean(filepath.Dir(path))
	tmp := filepath.Clean(os.TempDir())
	dirOK := dir == tmp
	if !dirOK {
		if rDir, err1 := filepath.EvalSymlinks(dir); err1 == nil {
			if rTmp, err2 := filepath.EvalSymlinks(tmp); err2 == nil && rDir == rTmp {
				dirOK = true
			}
		}
	}
	if !dirOK {
		return false
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return false
	}
	return fi.Mode().IsRegular()
}

func cleanupOwnedPasteTemps(paths []string) {
	for _, p := range paths {
		if isSafeOwnedPasteTemp(p) {
			_ = os.Remove(p)
		}
	}
}

var queueShellSafeRe = regexp.MustCompile(`^[a-zA-Z0-9_./@:%+=,-]+$`)

func queueShellSafe(p string) bool { return queueShellSafeRe.MatchString(p) }

func queueShellEscape(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r < 0x80 && !queueShellSafe(string(r)) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func queueShellQuote(p string) string {
	if queueShellSafe(p) {
		return p
	}
	return "'" + strings.ReplaceAll(p, "'", `'\''`) + "'"
}

func formatQueueQuotedText(cites []string, text string) string {
	if len(cites) == 0 {
		return text
	}
	var b strings.Builder
	for i, c := range cites {
		if i > 0 {
			b.WriteString("\n\n")
		}
		for li, line := range strings.Split(strings.TrimSpace(c), "\n") {
			if li > 0 {
				b.WriteByte('\n')
			}
			b.WriteString("> ")
			b.WriteString(line)
		}
	}
	trimmed := strings.TrimSpace(text)
	if trimmed != "" {
		b.WriteString("\n\n")
		b.WriteString(trimmed)
	}
	return b.String()
}

func buildChatQueuePayload(rawText string, cites []string, atts []rpc.SessionChatQueueAttachment, bracketed bool) string {
	sendText := formatQueueQuotedText(cites, rawText)
	var attTokens []string
	for _, att := range atts {
		p := strings.TrimSpace(att.Path)
		if p == "" {
			continue
		}
		if att.IsImage {
			attTokens = append(attTokens, queueShellEscape(p))
		} else {
			attTokens = append(attTokens, queueShellQuote(p))
		}
	}
	attStr := strings.Join(attTokens, " ")
	trimmed := strings.TrimSpace(sendText)
	switch {
	case attStr == "":
		return trimmed
	case trimmed == "":
		return attStr
	case !bracketed && !strings.Contains(trimmed, "\n"):
		return attStr + " " + trimmed
	default:
		return attStr + "\n" + trimmed
	}
}

func queueItemPayload(item rpc.SessionChatQueueItem, bracketed bool) string {
	if strings.TrimSpace(item.RawText) != "" || len(item.Cites) > 0 || len(item.Attachments) > 0 {
		return buildChatQueuePayload(item.RawText, item.Cites, item.Attachments, bracketed)
	}
	return strings.TrimSpace(item.Text)
}

func (d *Daemon) canAutoDequeueNow(s *session) bool {
	if s == nil || !s.Running() || d.liveSession(s.ID) != s {
		return false
	}
	if d.liveTerminalAgent(s) == "" {
		return false
	}
	st := s.Agent()
	if st.Status != agent.StatusIdle || st.BackgroundWait || len(st.Subagents) > 0 {
		return false
	}
	if len(d.perms.AllPending(s.ID)) > 0 {
		return false
	}
	return true
}

// maybeScheduleChatQueueDequeue 在终端空闲且队列未暂停时安排一次延迟自动出队。
func (d *Daemon) maybeScheduleChatQueueDequeue(s *session) {
	if !d.canAutoDequeueNow(s) {
		return
	}
	gen, retryAfter, ok := s.chatQueue.autoDequeueCandidate(s.lastBusy(), time.Now())
	if !ok {
		if retryAfter > 0 {
			s.chatQueue.armGraceRecheck(retryAfter+5*time.Millisecond, func() {
				d.maybeScheduleChatQueueDequeue(s)
			})
		}
		return
	}
	delay := chatQueueDequeueSettle
	if delay <= 0 {
		go d.tryAutoDequeue(s, gen)
		return
	}
	time.AfterFunc(delay, func() {
		d.tryAutoDequeue(s, gen)
	})
}

func (d *Daemon) tryAutoDequeue(s *session, expectedGen uint64) {
	if !d.canAutoDequeueNow(s) {
		return
	}
	lastBusy := s.lastBusy()
	now := time.Now()
	curSID := d.terminalQueueSessionID(s)
	var item rpc.SessionChatQueueItem
	var expectedSID string
	var staleDelete []string

	s.chatQueue.mu.Lock()
	if s.chatQueue.closed || s.chatQueue.gen != expectedGen || s.chatQueue.paused || s.chatQueue.inFlight > 0 || len(s.chatQueue.items) == 0 {
		s.chatQueue.mu.Unlock()
		return
	}
	if !s.chatQueue.awaitBusyAfter.IsZero() {
		if !lastBusy.After(s.chatQueue.awaitBusyAfter) {
			if rem := chatQueueAwaitBusyGrace - now.Sub(s.chatQueue.awaitBusyAfter); rem > 0 {
				s.chatQueue.mu.Unlock()
				s.chatQueue.armGraceRecheck(rem+5*time.Millisecond, func() {
					d.maybeScheduleChatQueueDequeue(s)
				})
				return
			}
		}
		s.chatQueue.awaitBusyAfter = time.Time{}
		s.chatQueue.stopGraceTimerLocked()
	}
	if curSID != "" && s.chatQueue.sessionID != "" && s.chatQueue.sessionID != curSID {
		staleDelete = collectOwnedTempPaths(s.chatQueue.items)
		s.chatQueue.items = nil
		s.chatQueue.sessionID = curSID
		s.chatQueue.paused = false
		s.chatQueue.pauseReason = ""
		s.chatQueue.pauseError = ""
		s.chatQueue.gen++
		s.chatQueue.notifyLocked()
		s.chatQueue.mu.Unlock()
		cleanupOwnedQueueFiles(d.cfg.Home, staleDelete)
		d.revokeMobileQueueRecallLeases(s.ID)
		return
	}
	item = cloneQueueItem(s.chatQueue.items[0])
	s.chatQueue.items = s.chatQueue.items[1:]
	expectedSID = s.chatQueue.sessionID
	if expectedSID == "" {
		expectedSID = curSID
	}
	s.chatQueue.inFlight++
	s.chatQueue.inFlightPaths = collectItemAttachmentPaths(item)
	s.chatQueue.gen++
	s.chatQueue.notifyLocked()
	s.chatQueue.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), chatQueueSendTimeout)
	defer cancel()
	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-s.closedDone():
			cancel()
		case <-d.exitDone():
			cancel()
		case <-stopWatch:
		}
	}()

	submittedAt, err := d.deliverChatQueueItem(ctx, s, item, false, expectedSID)
	close(stopWatch)

	if err != nil {
		// 先在锁外采样存活状态与会话 ID，绝不在持有 chatQueue.mu 时跨锁调 d.mu / s.mu。
		stillAlive := d.liveSession(s.ID) == s && s.Running() && d.liveTerminalAgent(s) != ""
		liveSID := d.terminalQueueSessionID(s)
		var dropFiles []string
		s.chatQueue.mu.Lock()
		if s.chatQueue.inFlight > 0 {
			s.chatQueue.inFlight--
		}
		if s.chatQueue.inFlight == 0 {
			s.chatQueue.inFlightPaths = nil
		}
		if !s.chatQueue.closed && stillAlive && (expectedSID == "" || liveSID == "" || liveSID == expectedSID) {
			s.chatQueue.items = append([]rpc.SessionChatQueueItem{item}, s.chatQueue.items...)
			s.chatQueue.paused = true
			s.chatQueue.pauseReason = "send_failed"
			s.chatQueue.pauseError = rpcErrorMessage(err)
			s.chatQueue.gen++
			s.chatQueue.notifyLocked()
		} else {
			dropFiles = filterUnreferencedQueuePaths(collectOwnedTempPaths([]rpc.SessionChatQueueItem{item}), s.chatQueue.items, s.chatQueue.inFlightPaths...)
		}
		s.chatQueue.mu.Unlock()
		cleanupOwnedQueueFiles(d.cfg.Home, dropFiles)
		return
	}

	s.chatQueue.finishInFlight(submittedAt)
	d.maybeScheduleChatQueueDequeue(s)
}

// deliverChatQueueItem 执行排队消息的真实 PTY 注入（复用 stopForChatSend + EncodeChatMessage 清洗路径），
// 在写 PTY 前记录派发时间戳，避免 PTY 写入与磁盘 touch 期间提前到达的 StatusWorking 落到 awaitBusyAfter 之前。
func (d *Daemon) deliverChatQueueItem(ctx context.Context, s *session, item rpc.SessionChatQueueItem, stopFirst bool, expectedSID string) (time.Time, error) {
	if s == nil || !s.Running() {
		return time.Time{}, rpc.Errorf(rpc.CodeConflict, "terminal is not running")
	}
	if d.liveTerminalAgent(s) == "" {
		return time.Time{}, rpc.Errorf(rpc.CodeConflict, "terminal has no active agent")
	}
	checkSession := func() error {
		if d.liveTerminalAgent(s) == "" {
			return rpc.Errorf(rpc.CodeConflict, "terminal has no active agent")
		}
		if expectedSID != "" && d.terminalChatSessionID(s) != expectedSID {
			return rpc.Errorf(rpc.CodeConflict, "terminal session changed while sending")
		}
		return nil
	}
	if stopFirst && (s.Agent().Status == agent.StatusWorking || s.Agent().Status == agent.StatusWaiting) {
		// stopFirst 等待前台子命令退出期间用队列归属会话 ID 校验，待退出 working 后再走严格 PTY 校验。
		stopCheck := func() error {
			if d.liveTerminalAgent(s) == "" {
				return rpc.Errorf(rpc.CodeConflict, "terminal has no active agent")
			}
			if expectedSID != "" {
				if cur := d.terminalQueueSessionID(s); cur != "" && cur != expectedSID {
					return rpc.Errorf(rpc.CodeConflict, "terminal session changed while sending")
				}
			}
			return nil
		}
		if err := d.stopForChatSend(ctx, s, stopCheck); err != nil {
			return time.Time{}, err
		}
	}
	if err := checkSession(); err != nil {
		return time.Time{}, err
	}
	text := queueItemPayload(item, s.BracketedPaste())
	if text == "" {
		return time.Time{}, rpc.Errorf(rpc.CodeBadRequest, "queued message is empty")
	}
	submittedAt := time.Now()
	if err := d.deliverChatPayload(ctx, s, text, nil, true, checkSession); err != nil {
		return time.Time{}, err
	}
	touchOwnedMobileQueueUploadDirs(d.cfg.Home, item.Attachments, mobileChatQueueNow())
	return submittedAt, nil
}

func (d *Daemon) sessionChatQueueEnqueue(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "session.chat.queue.enqueue"); err != nil {
		return nil, err
	}
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p rpc.SessionChatQueueEnqueueParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(p.Terminal)
	if tid == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal is required")
	}
	reqID := strings.TrimSpace(p.RequestID)
	if len(reqID) > agent.MaxSendRequestIDLen {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "requestId too long")
	}
	s := d.liveSession(tid)
	if s == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
	}
	if err := d.mustRunning(s); err != nil {
		return nil, err
	}
	ag := d.liveTerminalAgent(s)
	if ag == "" {
		return nil, rpc.Errorf(rpc.CodeConflict, "terminal has no active agent")
	}
	expectedSID := strings.TrimSpace(p.ExpectedSessionID)
	curSID := d.terminalQueueSessionID(s)
	if expectedSID != "" && curSID != expectedSID {
		return nil, rpc.Errorf(rpc.CodeConflict, "terminal session changed; refresh chat before queuing")
	}
	if len(p.Attachments) > maxChatQueueAttachments {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "too many attachments (max %d)", maxChatQueueAttachments)
	}

	atts := make([]rpc.SessionChatQueueAttachment, 0, len(p.Attachments))
	for _, att := range p.Attachments {
		path := strings.TrimSpace(att.Path)
		if path == "" {
			continue
		}
		name := strings.TrimSpace(att.Name)
		if name == "" {
			name = filepath.Base(path)
		}
		// 由服务端按本机临时粘贴图或手机排队专有目录边界重新判定 OwnedLocal，绝不信任客户端传值。
		atts = append(atts, rpc.SessionChatQueueAttachment{
			Path:       path,
			Name:       name,
			IsImage:    att.IsImage,
			OwnedLocal: isSafeOwnedQueueFile(d.cfg.Home, path),
			OnTarget:   att.OnTarget,
		})
	}
	var cites []string
	for _, c := range p.Cites {
		if t := strings.TrimSpace(c); t != "" {
			cites = append(cites, t)
		}
	}
	rawText := p.RawText
	if strings.TrimSpace(rawText) == "" && strings.TrimSpace(p.Text) != "" {
		// 仅当 Text 不是桌面端对纯附件/纯引用预先生成的路径串时回退保留，避免带附件入队静默丢弃用户文字。
		trimmedText := strings.TrimSpace(p.Text)
		if (len(atts) == 0 && len(cites) == 0) ||
			(trimmedText != buildChatQueuePayload("", cites, atts, true) &&
				trimmedText != buildChatQueuePayload("", cites, atts, false)) {
			rawText = p.Text
		}
	}
	caption := strings.TrimSpace(p.Caption)
	if caption == "" {
		caption = strings.TrimSpace(rawText)
	}
	if strings.TrimSpace(rawText) == "" && len(atts) == 0 && len(cites) == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "message content is required")
	}

	bracketed := s.BracketedPaste()
	payload := buildChatQueuePayload(rawText, cites, atts, bracketed)
	policy := agent.SendPolicyFor(ag)
	encoded, err := policy.EncodeChatMessage(payload, bracketed)
	if err != nil {
		if errors.Is(err, agent.ErrMultilineNoBracketedPaste) {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal does not support multiline paste in chat view; switch to terminal view or send a single line")
		}
		return nil, err
	}
	if len(encoded) == 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "message contains only stripped control characters")
	}

	var claim *agent.SendDedupClaim
	if reqID != "" {
		dedupKey := "queue:" + reqID
		if expectedSID != "" {
			dedupKey = "queue:" + expectedSID + "\x00" + reqID
		}
		// 去重摘要基于规范化语义字段而非实时 BracketedPaste 编码，避免重试期间模式翻转误报冲突。
		digest := agent.SendPayloadDigest(struct {
			Terminal          string
			RawText           string
			Cites             []string
			Attachments       []rpc.SessionChatQueueAttachment
			ExpectedSessionID string
		}{s.ID, rawText, cites, atts, expectedSID})
		var cached any
		var hit bool
		claim, cached, hit, err = d.sendDedup.Begin(ctx, s.ID, dedupKey, digest)
		if err != nil {
			if errors.Is(err, agent.ErrSendRequestConflict) {
				return nil, rpc.Errorf(rpc.CodeConflict, "%v", err)
			}
			return nil, err
		}
		if hit {
			itemID, _ := cached.(string)
			return rpc.SessionChatQueueResult{
				Terminal:     s.ID,
				ItemID:       itemID,
				Deduplicated: true,
				Queue:        s.chatQueue.snapshot(),
			}, nil
		}
		defer claim.Abort()
	}

	s.chatQueue.setOwner(d.cfg.Home, func() { d.revokeMobileQueueRecallLeases(s.ID) })
	var staleDelete []string
	var sessionChanged bool
	s.chatQueue.mu.Lock()
	if s.chatQueue.closed {
		s.chatQueue.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeConflict, "terminal is closing")
	}
	if curSID != "" && s.chatQueue.sessionID != "" && s.chatQueue.sessionID != curSID {
		staleDelete = collectOwnedTempPaths(s.chatQueue.items)
		sessionChanged = true
		s.chatQueue.items = nil
		s.chatQueue.paused = false
		s.chatQueue.pauseReason = ""
		s.chatQueue.pauseError = ""
		s.chatQueue.awaitBusyAfter = time.Time{}
	}
	if len(s.chatQueue.items) >= maxChatQueueItems {
		s.chatQueue.mu.Unlock()
		cleanupOwnedQueueFiles(d.cfg.Home, staleDelete)
		if sessionChanged {
			d.revokeMobileQueueRecallLeases(s.ID)
		}
		return nil, rpc.Errorf(rpc.CodeBadRequest, "queue is full (max %d messages)", maxChatQueueItems)
	}
	if curSID != "" {
		s.chatQueue.sessionID = curSID
	}
	s.chatQueue.seq++
	item := rpc.SessionChatQueueItem{
		ID:          fmt.Sprintf("q-%d", s.chatQueue.seq),
		Text:        payload,
		Caption:     caption,
		RawText:     rawText,
		Cites:       cites,
		Attachments: atts,
		CreatedAtMs: time.Now().UnixMilli(),
	}
	s.chatQueue.items = append(s.chatQueue.items, item)
	s.chatQueue.gen++
	s.chatQueue.notifyLocked()
	snap := s.chatQueue.snapshotLocked()
	s.chatQueue.mu.Unlock()

	cleanupOwnedQueueFiles(d.cfg.Home, staleDelete)
	if sessionChanged {
		d.revokeMobileQueueRecallLeases(s.ID)
	}
	if claim != nil {
		claim.Commit(item.ID)
	}

	// 入队期间若终端刚好已完成回合回到 idle 且队列未暂停，补排一次自动出队防止悬空卡死。
	d.maybeScheduleChatQueueDequeue(s)

	return rpc.SessionChatQueueResult{
		Terminal: s.ID,
		ItemID:   item.ID,
		Queue:    snap,
	}, nil
}

func (d *Daemon) sessionChatQueueRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "session.chat.queue.remove"); err != nil {
		return nil, err
	}
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p rpc.SessionChatQueueRemoveParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(p.Terminal)
	itemID := strings.TrimSpace(p.ItemID)
	if tid == "" || itemID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal and itemId are required")
	}
	s := d.liveSession(tid)
	if s == nil {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal %s not found", tid)
	}
	expectedSID := strings.TrimSpace(p.ExpectedSessionID)
	curSID := d.terminalQueueSessionID(s)
	if expectedSID != "" && curSID != expectedSID {
		return nil, rpc.Errorf(rpc.CodeConflict, "terminal session changed; refresh chat")
	}

	bracketed := s.BracketedPaste()
	var toDelete []string
	var recallPaths []string
	var removedItem *rpc.SessionChatQueueItem

	s.chatQueue.mu.Lock()
	idx := slices.IndexFunc(s.chatQueue.items, func(it rpc.SessionChatQueueItem) bool {
		return it.ID == itemID
	})
	if idx < 0 {
		s.chatQueue.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeNotFound, "queue item %s not found", itemID)
	}
	if p.AttachmentIndex == nil {
		rm := cloneQueueItem(s.chatQueue.items[idx])
		removedItem = &rm
		s.chatQueue.items = slices.Delete(s.chatQueue.items, idx, idx+1)
		if !p.SkipCleanup {
			toDelete = filterUnreferencedQueuePaths(collectOwnedTempPaths([]rpc.SessionChatQueueItem{rm}), s.chatQueue.items, s.chatQueue.inFlightPaths...)
		} else {
			for _, att := range rm.Attachments {
				if att.Path != "" {
					recallPaths = append(recallPaths, att.Path)
				}
			}
		}
	} else {
		attIdx := *p.AttachmentIndex
		it := &s.chatQueue.items[idx]
		if attIdx < 0 || attIdx >= len(it.Attachments) {
			s.chatQueue.mu.Unlock()
			return nil, rpc.Errorf(rpc.CodeBadRequest, "attachmentIndex out of range")
		}
		rmAtt := it.Attachments[attIdx]
		it.Attachments = slices.Delete(it.Attachments, attIdx, attIdx+1)
		// 载荷仅由 RawText / Cites / Attachments 决定；三者全空即自动移除整条，避免残留空载荷僵尸条目。
		if strings.TrimSpace(it.RawText) == "" && len(it.Cites) == 0 && len(it.Attachments) == 0 {
			rm := cloneQueueItem(*it)
			removedItem = &rm
			s.chatQueue.items = slices.Delete(s.chatQueue.items, idx, idx+1)
		} else {
			it.Text = buildChatQueuePayload(it.RawText, it.Cites, it.Attachments, bracketed)
		}
		if !p.SkipCleanup && rmAtt.OwnedLocal && rmAtt.Path != "" {
			toDelete = filterUnreferencedQueuePaths([]string{rmAtt.Path}, s.chatQueue.items, s.chatQueue.inFlightPaths...)
		} else if p.SkipCleanup && rmAtt.Path != "" {
			recallPaths = append(recallPaths, rmAtt.Path)
		}
	}
	if len(s.chatQueue.items) == 0 {
		s.chatQueue.paused = false
		s.chatQueue.pauseReason = ""
		s.chatQueue.pauseError = ""
	}
	s.chatQueue.gen++
	s.chatQueue.notifyLocked()
	snap := s.chatQueue.snapshotLocked()
	s.chatQueue.mu.Unlock()

	cleanupOwnedQueueFiles(d.cfg.Home, toDelete)
	if len(toDelete) > 0 {
		d.revokeMobileQueueRecallPaths(toDelete)
	}
	if len(recallPaths) > 0 {
		d.registerMobileQueueRecallLeases(s.ID, curSID, recallPaths)
	}

	return rpc.SessionChatQueueResult{
		Terminal: s.ID,
		ItemID:   itemID,
		Removed:  removedItem,
		Queue:    snap,
	}, nil
}

func (d *Daemon) sessionChatQueueSendNow(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "session.chat.queue.sendNow"); err != nil {
		return nil, err
	}
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p rpc.SessionChatQueueSendNowParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(p.Terminal)
	itemID := strings.TrimSpace(p.ItemID)
	if tid == "" || itemID == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal and itemId are required")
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
	expectedSID := strings.TrimSpace(p.ExpectedSessionID)
	curSID := d.terminalQueueSessionID(s)
	if expectedSID != "" && curSID != expectedSID {
		return nil, rpc.Errorf(rpc.CodeConflict, "terminal session changed; refresh chat before sending")
	}

	s.chatQueue.mu.Lock()
	if s.chatQueue.closed {
		s.chatQueue.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeConflict, "terminal is closing")
	}
	if s.chatQueue.inFlight > 0 {
		s.chatQueue.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeBusy, "another queued message is currently sending")
	}
	idx := slices.IndexFunc(s.chatQueue.items, func(it rpc.SessionChatQueueItem) bool {
		return it.ID == itemID
	})
	if idx < 0 {
		s.chatQueue.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeNotFound, "queue item %s not found", itemID)
	}
	item := cloneQueueItem(s.chatQueue.items[idx])
	s.chatQueue.items = slices.Delete(s.chatQueue.items, idx, idx+1)
	if expectedSID == "" {
		expectedSID = s.chatQueue.sessionID
	}
	// 清空队列时同步复位暂停态；若仍有余项，保持用户原本的 paused 状态。
	if len(s.chatQueue.items) == 0 {
		s.chatQueue.paused = false
		s.chatQueue.pauseReason = ""
		s.chatQueue.pauseError = ""
	}
	s.chatQueue.inFlight++
	s.chatQueue.inFlightPaths = collectItemAttachmentPaths(item)
	s.chatQueue.gen++
	s.chatQueue.notifyLocked()
	s.chatQueue.mu.Unlock()

	st := s.Agent().Status
	stopFirst := st == agent.StatusWorking || st == agent.StatusWaiting
	submittedAt, err := d.deliverChatQueueItem(ctx, s, item, stopFirst, expectedSID)
	if err != nil {
		stillAlive := d.liveSession(s.ID) == s && s.Running() && d.liveTerminalAgent(s) != ""
		liveSID := d.terminalQueueSessionID(s)
		var dropFiles []string
		s.chatQueue.mu.Lock()
		if s.chatQueue.inFlight > 0 {
			s.chatQueue.inFlight--
		}
		if s.chatQueue.inFlight == 0 {
			s.chatQueue.inFlightPaths = nil
		}
		if !s.chatQueue.closed && stillAlive && (expectedSID == "" || liveSID == "" || liveSID == expectedSID) {
			pos := min(idx, len(s.chatQueue.items))
			s.chatQueue.items = slices.Insert(s.chatQueue.items, pos, item)
			s.chatQueue.paused = true
			s.chatQueue.pauseReason = "send_failed"
			s.chatQueue.pauseError = rpcErrorMessage(err)
			s.chatQueue.gen++
			s.chatQueue.notifyLocked()
		} else {
			dropFiles = filterUnreferencedQueuePaths(collectOwnedTempPaths([]rpc.SessionChatQueueItem{item}), s.chatQueue.items, s.chatQueue.inFlightPaths...)
		}
		s.chatQueue.mu.Unlock()
		cleanupOwnedQueueFiles(d.cfg.Home, dropFiles)
		return nil, err
	}

	s.chatQueue.finishInFlight(submittedAt)
	d.maybeScheduleChatQueueDequeue(s)
	return rpc.SessionChatQueueResult{
		Terminal: s.ID,
		ItemID:   item.ID,
		Queue:    s.chatQueue.snapshot(),
	}, nil
}

func (d *Daemon) sessionChatQueueResume(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "session.chat.queue.resume"); err != nil {
		return nil, err
	}
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p rpc.SessionChatQueueResumeParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	tid := strings.TrimSpace(p.Terminal)
	if tid == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal is required")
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
	expectedSID := strings.TrimSpace(p.ExpectedSessionID)
	curSID := d.terminalQueueSessionID(s)
	if expectedSID != "" && curSID != expectedSID {
		return nil, rpc.Errorf(rpc.CodeConflict, "terminal session changed; refresh chat")
	}

	s.chatQueue.mu.Lock()
	if s.chatQueue.closed {
		s.chatQueue.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeConflict, "terminal is closing")
	}
	changed := s.chatQueue.paused || s.chatQueue.pauseReason != "" || s.chatQueue.pauseError != ""
	s.chatQueue.paused = false
	s.chatQueue.pauseReason = ""
	s.chatQueue.pauseError = ""
	s.chatQueue.awaitBusyAfter = time.Time{}
	s.chatQueue.stopGraceTimerLocked()
	s.chatQueue.gen++
	if changed {
		s.chatQueue.notifyLocked()
	}
	snap := s.chatQueue.snapshotLocked()
	s.chatQueue.mu.Unlock()

	d.maybeScheduleChatQueueDequeue(s)

	return rpc.SessionChatQueueResult{
		Terminal: s.ID,
		Queue:    snap,
	}, nil
}
