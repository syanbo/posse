package daemon

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"posse/internal/agent"
	"posse/internal/chatfeed"
	"posse/internal/history"
	"posse/internal/nativechat"
	"posse/internal/store"
)

const (
	nativeSyncFollowerLimit       = 400
	nativeSyncExpandedTailLimit   = 2000
	nativeSyncMaxKnownKeys        = 512
	nativeSyncIdleFallbackPeriod  = 15 * time.Second
	nativeSyncGrokMaxLineBytes    = 4 << 20
	nativeSyncTurnPrefixUser      = "u:"
	nativeSyncTurnPrefixAssistant = "a:"
	nativeSyncTurnPrefixPosse     = "p:"
	nativeSyncTurnPrefixBaseline  = "b:"
	nativeSyncTruncatedSuffix     = "\n\n…(truncated)"
)

// nativeSyncManager 管理每个存活原生机器人成员的反向同步状态；
// mu 仅保护 entries 与 coldStartWorkers 内存字典查找与删改，绝不在持锁期间执行任何磁盘 I/O、SQLite 调用或阻塞获取 entry.mu。
type nativeSyncManager struct {
	mu               sync.Mutex
	entries          map[string]*nativeSyncEntry
	coldStartWorkers map[string]string // memberID -> 冷启动待锚定的 workerID

	kickMu sync.Mutex
	kicked map[string]bool

	// 供单测验证空闲节流与 Grok 文件缓存命中率的只读计数，无锁零开销。
	targetResolveCalls   atomic.Uint64
	grokHistoryReadCalls atomic.Uint64
}

type nativeSyncEntry struct {
	mu              sync.Mutex
	workerID        string
	agent           string
	sessionID       string
	resolvedPath    string
	follower        *chatfeed.Follower
	initialized     bool
	lastFastSig     string
	lastPathStatSig string
	lastScannedAt   time.Time

	pendingMsgs []history.ChatMessage
	inPosseTurn bool
	knownKeys   map[string]struct{}
	knownOrder  []string
	// volatileOcc 记录无原生 UUID 行（如 Antigravity 秒级时间戳）在当前会话内同指纹的出现次数，
	// 保证跨增量 Tick 与重启全量快照对同秒同文消息产出一致的 #2/#3 消歧幂等键。
	volatileOcc map[string]int

	// Grok 专用游标、数据来源、文件 stat 缓存与 hook 快照序号，严禁读 agent-transcripts/*.jsonl。
	grokSource        string // "" | "hook" | "history"
	grokLastStopSeq   uint64
	grokLastPromptSeq uint64
	grokHistPath      string
	grokHistSize      int64
	grokHistMtime     int64
	grokHistBusy      bool
	grokHistValid     bool
}

func (e *nativeSyncEntry) addKnownKey(rawKey string) {
	rawKey = stripTurnKeyPrefix(rawKey)
	if rawKey == "" {
		return
	}
	if e.knownKeys == nil {
		e.knownKeys = make(map[string]struct{})
	}
	if _, exists := e.knownKeys[rawKey]; exists {
		return
	}
	e.knownKeys[rawKey] = struct{}{}
	e.knownOrder = append(e.knownOrder, rawKey)
	for len(e.knownOrder) > nativeSyncMaxKnownKeys {
		oldest := e.knownOrder[0]
		e.knownOrder = e.knownOrder[1:]
		delete(e.knownKeys, oldest)
	}
}

func (e *nativeSyncEntry) hasKnownKey(rawKey string) bool {
	if len(e.knownKeys) == 0 {
		return false
	}
	_, ok := e.knownKeys[stripTurnKeyPrefix(rawKey)]
	return ok
}

func (e *nativeSyncEntry) resetGrokHistCache() {
	e.grokHistPath = ""
	e.grokHistSize = 0
	e.grokHistMtime = 0
	e.grokHistBusy = false
	e.grokHistValid = false
}

// invalidateForReplay 在 commitNativeSyncTurns 失败时丢弃易失内存缓存，
// 让下一拍从 SQLite 权威持久化的游标重新定界并完整重放。
func (e *nativeSyncEntry) invalidateForReplay() {
	e.follower, e.sessionID, e.initialized = nil, "", false
	e.lastFastSig, e.lastPathStatSig = "", ""
	e.pendingMsgs, e.inPosseTurn, e.knownKeys, e.knownOrder, e.volatileOcc = nil, false, nil, nil, nil
	e.grokSource, e.grokLastStopSeq, e.grokLastPromptSeq = "", 0, 0
	e.resetGrokHistCache()
}

func (d *Daemon) getOrCreateNativeSyncEntry(memberID string) *nativeSyncEntry {
	d.disc.nativeSync.mu.Lock()
	defer d.disc.nativeSync.mu.Unlock()
	if d.disc.nativeSync.entries == nil {
		d.disc.nativeSync.entries = make(map[string]*nativeSyncEntry)
	}
	e, ok := d.disc.nativeSync.entries[memberID]
	if !ok {
		e = &nativeSyncEntry{}
		d.disc.nativeSync.entries[memberID] = e
	}
	return e
}

func (d *Daemon) markColdNativeSyncPending(memberID, workerID string) {
	if memberID == "" || workerID == "" {
		return
	}
	d.disc.nativeSync.mu.Lock()
	if d.disc.nativeSync.coldStartWorkers == nil {
		d.disc.nativeSync.coldStartWorkers = make(map[string]string)
	}
	d.disc.nativeSync.coldStartWorkers[memberID] = workerID
	d.disc.nativeSync.mu.Unlock()
}

func (d *Daemon) isColdNativeSyncPending(memberID, workerID string) bool {
	if memberID == "" || workerID == "" {
		return false
	}
	d.disc.nativeSync.mu.Lock()
	ok := d.disc.nativeSync.coldStartWorkers[memberID] == workerID
	d.disc.nativeSync.mu.Unlock()
	return ok
}

func (d *Daemon) clearColdNativeSyncPending(memberID, workerID string) {
	if memberID == "" {
		return
	}
	d.disc.nativeSync.mu.Lock()
	if workerID == "" || d.disc.nativeSync.coldStartWorkers[memberID] == workerID {
		delete(d.disc.nativeSync.coldStartWorkers, memberID)
	}
	d.disc.nativeSync.mu.Unlock()
}

func (d *Daemon) dropNativeBotSync(memberID string) {
	if memberID == "" {
		return
	}
	d.disc.nativeSync.mu.Lock()
	delete(d.disc.nativeSync.entries, memberID)
	delete(d.disc.nativeSync.coldStartWorkers, memberID)
	d.disc.nativeSync.mu.Unlock()
}

func (d *Daemon) dropNativeBotSyncForDiscussion(discKey string) {
	if discKey == "" || d.store == nil {
		return
	}
	ms, err := d.store.Members(discKey)
	if err != nil || len(ms) == 0 {
		return
	}
	d.disc.nativeSync.mu.Lock()
	for _, m := range ms {
		delete(d.disc.nativeSync.entries, m.ID)
		delete(d.disc.nativeSync.coldStartWorkers, m.ID)
	}
	d.disc.nativeSync.mu.Unlock()
}

func (d *Daemon) dropNativeBotSyncByWorker(workerID string) {
	if workerID == "" {
		return
	}
	d.disc.nativeSync.mu.Lock()
	for mid, e := range d.disc.nativeSync.entries {
		// 仅非阻塞比对上次扫描记录的 workerID；若恰在并发更新中也由下一轮 GC 兜底。
		if e.mu.TryLock() {
			match := e.workerID == workerID
			e.mu.Unlock()
			if match {
				delete(d.disc.nativeSync.entries, mid)
			}
		}
	}
	for mid, wid := range d.disc.nativeSync.coldStartWorkers {
		if wid == workerID {
			delete(d.disc.nativeSync.coldStartWorkers, mid)
		}
	}
	d.disc.nativeSync.mu.Unlock()
}

func (d *Daemon) pruneNativeBotSyncEntries(liveMembers map[string]string) {
	d.disc.nativeSync.mu.Lock()
	for mid, e := range d.disc.nativeSync.entries {
		wantWorker, alive := liveMembers[mid]
		if !alive {
			delete(d.disc.nativeSync.entries, mid)
			continue
		}
		if e.mu.TryLock() {
			stale := e.workerID != "" && e.workerID != wantWorker
			e.mu.Unlock()
			if stale {
				delete(d.disc.nativeSync.entries, mid)
			}
		}
	}
	for mid, wid := range d.disc.nativeSync.coldStartWorkers {
		if wantWorker, alive := liveMembers[mid]; !alive || wid != wantWorker {
			delete(d.disc.nativeSync.coldStartWorkers, mid)
		}
	}
	d.disc.nativeSync.mu.Unlock()
}

// recordNativeSyncUserDigest 记录 Posse 注入给原生机器人的用户提示或系统提醒摘要（同口径兼容贴图路径与 Grok 清洗）。
func (d *Daemon) recordNativeSyncUserDigest(memberID, agentName, primaryPrompt, altPrompt, execID string, at time.Time) {
	if d.store == nil || memberID == "" {
		return
	}
	dig, alt := store.NativeSyncUserDigestPair(agentName, primaryPrompt, altPrompt)
	if dig == "" && alt == "" {
		return
	}
	if err := d.store.RecordNativeSyncDigest(memberID, store.NativeSyncRoleUser, dig, alt, execID, at); err != nil {
		log.Printf("native sync: record user digest for %s: %v", memberID, err)
	}
}

// recordNativeSyncNudgeDigest 在原生机器人终端收到非 native_prompt 系统提醒（如 LocalOnly 子任务 taskAsk）时登记去重摘要，
// 防止反向同步将内部协调提醒与内部回复误写入聊天窗。
func (d *Daemon) recordNativeSyncNudgeDigest(terminalID, text, msgID string) string {
	if d.store == nil || terminalID == "" || strings.TrimSpace(text) == "" || msgID == "" {
		return ""
	}
	m, err := d.store.MemberByWorker(terminalID)
	if err != nil || m.RemovedAt != nil {
		return ""
	}
	disc, derr := d.store.Discussion(m.Discussion)
	if derr != nil || disc.Status != store.DiscussionActive || !d.isNativeBotSession(disc, m) {
		return ""
	}
	execKey := "nudge:" + msgID
	d.recordNativeSyncUserDigest(m.ID, cmp.Or(m.NativeAgent, m.Agent), text, "", execKey, time.Now())
	return execKey
}

// cleanupAbortedDeliverDigests 在 deliver 尚未提交 \r 就中止时清理预写摘要，避免未送达的 Posse 提示或系统提醒污染后续同文直输。
func (d *Daemon) cleanupAbortedDeliverDigests(s *session, prevRoundAt time.Time, batch nudgeBatch) {
	if d.store == nil {
		return
	}
	if s != nil && !prevRoundAt.IsZero() && s.lastBusy().After(prevRoundAt) {
		return
	}
	if batch.nudgeDigestKey != "" {
		_ = d.store.DeleteNativeSyncDigestsByExec(batch.nudgeDigestKey)
	}
	for _, execID := range batch.workerExecIDs {
		if execID == "" {
			continue
		}
		ex, err := d.store.Execution(execID)
		if err != nil || !store.ExecActive(ex.State) {
			_ = d.store.DeleteNativeSyncDigestsByExec(execID)
		}
	}
}

// cleanupUndeliveredNativeSyncDigests 在轮次被停止时核对本轮 native_prompt 是否从未送进 PTY；
// 若仍未提醒且终端未进入工作态，则按 exec_id 删除预写摘要防止后续同文直输被误吞。
func (d *Daemon) cleanupUndeliveredNativeSyncDigests(x store.Execution, s *session) {
	if d.store == nil || x.ID == "" || x.TaskID == "" {
		return
	}
	if s != nil {
		if rs := roundStartFor(s, x); !rs.IsZero() && s.lastBusy().After(rs) {
			return
		}
	}
	msgs, err := d.store.Inbox(store.Inbox{TaskID: x.TaskID, Unread: true, Unnudged: true})
	if err != nil || len(msgs) == 0 {
		return
	}
	for _, msg := range msgs {
		if msg.Kind == store.MsgKindNativePrompt {
			_ = d.store.DeleteNativeSyncDigestsByExec(x.ID)
			return
		}
	}
}

// cleanupGrokHookOnlyUserDigest 在 Grok 2.x 无 chat_history.jsonl 的纯 hook 模式下，
// 轮次结算并按时间窗裁剪本轮 hook 队列后，清理不会再被消费的 user 摘要（保留 assistant 摘要供迟到 Stop 快照去重）。
func (d *Daemon) cleanupGrokHookOnlyUserDigest(memberID, execID string, s *session) {
	if d.store == nil || memberID == "" || execID == "" {
		return
	}
	m, err := d.store.Member(memberID)
	if err != nil {
		return
	}
	ag := agent.NormalizeName(cmp.Or(m.NativeAgent, m.Agent))
	if ag == "" && s != nil {
		ag = agent.NormalizeName(s.agentName())
	}
	if ag != "grok" {
		return
	}
	var reported, sid string
	if s != nil {
		st := s.Agent()
		sid = strings.TrimSpace(cmp.Or(st.SessionID, m.NativeSessionID))
		reported = st.TranscriptPath
	} else {
		sid = strings.TrimSpace(m.NativeSessionID)
	}
	if resolveGrokChatHistoryPath(d.agentDataHome(), sid, reported, m.NativeTranscriptPath) != "" {
		return
	}
	_ = d.store.DeleteNativeSyncUserDigestsByExec(execID)
}

// anchorColdNativeSyncCursor 经 canDispatch 与 beginWorkspaceOperation 交接门禁锚定冷启动新会话的空同步游标。
func (d *Daemon) anchorColdNativeSyncCursor(memberID, sessionID string) bool {
	if d.store == nil || memberID == "" || sessionID == "" || !d.canDispatch() {
		return false
	}
	_, finish, err := d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return false
	}
	defer finish()
	if !d.canDispatch() {
		return false
	}
	_, err = d.store.AnchorColdNativeSyncCursor(memberID, sessionID)
	return err == nil
}

// kickNativeBotSync 按 workerID 合并触发一次异步反向同步，避免短时间密集 hook 产生 goroutine 风暴。
func (d *Daemon) kickNativeBotSync(workerID string) {
	if workerID == "" || d.store == nil || !d.canDispatch() {
		return
	}
	d.disc.nativeSync.kickMu.Lock()
	if d.disc.nativeSync.kicked == nil {
		d.disc.nativeSync.kicked = make(map[string]bool)
	}
	if d.disc.nativeSync.kicked[workerID] {
		d.disc.nativeSync.kickMu.Unlock()
		return
	}
	d.disc.nativeSync.kicked[workerID] = true
	d.disc.nativeSync.kickMu.Unlock()

	go func() {
		defer func() {
			d.disc.nativeSync.kickMu.Lock()
			delete(d.disc.nativeSync.kicked, workerID)
			d.disc.nativeSync.kickMu.Unlock()
		}()
		if !d.canDispatch() {
			return
		}
		d.syncNativeBotWorker(workerID, true)
	}()
}

// syncNativeBotWorker 针对单个活跃原生机器人 worker 执行一次反向同步。
func (d *Daemon) syncNativeBotWorker(workerID string, force bool) {
	if workerID == "" || d.store == nil || !d.canDispatch() {
		return
	}
	s := d.liveSession(workerID)
	if s == nil || !s.Running() {
		d.dropNativeBotSyncByWorker(workerID)
		return
	}
	m, err := d.store.MemberByWorker(workerID)
	if err != nil || m.RemovedAt != nil {
		return
	}
	d.syncNativeBotSessionFor(m, s, force)
}

// syncNativeBotSessions 巡检全部仍绑定着存活 worker 的原生机器人成员并回收失活 Follower；
// 全程在 d.disc.mu、s.mu、store.withTx 之外执行，严格遵守 canDispatch 交接门禁。
func (d *Daemon) syncNativeBotSessions() {
	if d.store == nil || !d.canDispatch() {
		return
	}
	members, err := d.store.MembersWithWorkers()
	if err != nil {
		return
	}
	liveMembers := make(map[string]string, len(members))
	for _, m := range members {
		if !d.canDispatch() {
			return
		}
		if m.Worker == "" || m.RemovedAt != nil {
			continue
		}
		s := d.liveSession(m.Worker)
		if s == nil || !s.Running() {
			continue
		}
		liveMembers[m.ID] = m.Worker
		d.syncNativeBotSessionFor(m, s, false)
	}
	d.pruneNativeBotSyncEntries(liveMembers)
}

func (d *Daemon) syncNativeBotSessionFor(m store.Member, s *session, force bool) {
	if d.store == nil || s == nil || !s.Running() || !d.canDispatch() {
		return
	}

	// 先用纯内存轻量信号与已缓存单路径 stat 做空闲节流短路，
	// 避免静止空闲成员每 3s 扫进程 FD、Glob 目录或查多次 SQLite；
	// 同时当 CLI 在 PTY 静默后异步刷盘 transcript 时仍可凭 O(1) stat 变化即时感知。
	busy := isNativeSyncSessionBusy(s)
	fastSig := nativeSyncFastSignature(s, m, busy)
	coldPending := d.isColdNativeSyncPending(m.ID, s.ID)

	entry := d.getOrCreateNativeSyncEntry(m.ID)
	entry.mu.Lock()
	fastUnchanged := entry.initialized && !busy && len(entry.pendingMsgs) == 0 && !coldPending &&
		entry.workerID == s.ID && entry.lastFastSig == fastSig &&
		time.Since(entry.lastScannedAt) < nativeSyncIdleFallbackPeriod
	curPathStat := ""
	if entry.resolvedPath != "" {
		curPathStat = cachedPathStatSig(entry.resolvedPath)
	}
	if !force && fastUnchanged && curPathStat == entry.lastPathStatSig {
		entry.mu.Unlock()
		return
	}

	disc, derr := d.store.Discussion(m.Discussion)
	if derr != nil || disc.Status != store.DiscussionActive || !d.isNativeBotSession(disc, m) {
		entry.mu.Unlock()
		return
	}
	// 正在执行 Posse 注入轮次时跳过反向同步，待该轮次结算（done/stopped/interrupted）后再统一消费摘要并推进游标。
	if active, aerr := d.store.MemberHasActiveExecution(m.ID); aerr != nil || active {
		entry.mu.Unlock()
		return
	}
	if !d.canDispatch() {
		entry.mu.Unlock()
		return
	}
	freshMember, ferr := d.store.Member(m.ID)
	if ferr != nil || freshMember.RemovedAt != nil || freshMember.Worker != s.ID {
		entry.mu.Unlock()
		return
	}
	m = freshMember

	var curAgent, curSID, curPath string
	if !force && fastUnchanged && entry.agent != "" && entry.sessionID != "" && entry.resolvedPath != "" {
		// 仅已知 transcript 文件本身追加刷盘，直接复用已解析目标，免去重复 FD 枚举与 Glob 扫盘。
		curAgent, curSID, curPath = entry.agent, entry.sessionID, entry.resolvedPath
	} else {
		curAgent, curSID, curPath = d.resolveNativeSyncTarget(m, s)
	}
	if curAgent == "" || curSID == "" {
		entry.mu.Unlock()
		return
	}

	entry.workerID = s.ID
	entry.resolvedPath = curPath
	entry.lastScannedAt = time.Now()
	if curAgent == "grok" {
		d.syncGrokNativeMemberLocked(entry, disc, m, s, curSID, curPath, busy, coldPending)
	} else {
		d.syncFollowerNativeMemberLocked(entry, disc, m, s, curAgent, curSID, curPath, busy, coldPending)
		if entry.follower != nil && entry.follower.Path() != "" {
			entry.resolvedPath = entry.follower.Path()
		}
	}
	// 用落库后的最新游标与最新文件 stat 刷新缓存签名，保证同步完成后的空闲周期立刻命中节流短路。
	if afterM, aerr := d.store.Member(m.ID); aerr == nil {
		entry.lastFastSig = nativeSyncFastSignature(s, afterM, busy)
	} else {
		entry.lastFastSig = nativeSyncFastSignature(s, m, busy)
	}
	if entry.resolvedPath != "" {
		entry.lastPathStatSig = cachedPathStatSig(entry.resolvedPath)
	} else {
		entry.lastPathStatSig = ""
	}
	initialized := entry.initialized
	entry.mu.Unlock()

	if coldPending && initialized {
		d.clearColdNativeSyncPending(m.ID, s.ID)
	}
}

// cachedPathStatSig 对已解析的单一 transcript 路径（含 OpenCode 的 dbPath#sid 及其 WAL）做 O(1) stat 签名，
// 不做目录遍历、不打开文件、不扫描进程 FD。
func cachedPathStatSig(path string) string {
	if path == "" {
		return ""
	}
	basePath := path
	isSQLite := false
	if idx := strings.IndexByte(path, '#'); idx > 0 {
		basePath = path[:idx]
		isSQLite = true
	}
	var b strings.Builder
	appendStat := func(p string) {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			b.WriteString(strconv.FormatInt(fi.Size(), 10))
			b.WriteByte(':')
			b.WriteString(strconv.FormatInt(fi.ModTime().UnixNano(), 10))
		}
	}
	appendStat(basePath)
	if isSQLite {
		b.WriteByte('|')
		appendStat(basePath + "-wal")
	}
	return b.String()
}

func (d *Daemon) resolveNativeSyncTarget(m store.Member, s *session) (agentName, sessionID, transcriptPath string) {
	d.disc.nativeSync.targetResolveCalls.Add(1)
	agentName = agent.NormalizeName(cmp.Or(s.agentName(), m.NativeAgent, m.Agent))
	if !slices.Contains(agent.Known, agentName) {
		return "", "", ""
	}
	st := s.Agent()
	if agentName == "antigravity" {
		// 兼容 Antigravity 执行前台子工具命令期间 presence/<UUID>.lock 短暂消失的抖动：
		// 依次查 Foreground、agentPg、AgentState.SessionID 与持久化 NativeSessionID，不误判会话切换。
		sessionID = d.antigravityPresenceSessionID(s.Foreground())
		if sessionID == "" {
			if pg := s.agentProcessGroup(); pg > 0 {
				sessionID = d.antigravityPresenceSessionID(pg)
			}
		}
		if sessionID == "" {
			sessionID = strings.TrimSpace(st.SessionID)
		}
		if sessionID == "" {
			sessionID = strings.TrimSpace(m.NativeSessionID)
		}
		if sessionID == "" {
			return agentName, "", ""
		}
		switch {
		case st.TranscriptPath != "" && st.SessionID == sessionID:
			transcriptPath = st.TranscriptPath
		case m.NativeTranscriptPath != "" && m.NativeSessionID == sessionID:
			transcriptPath = m.NativeTranscriptPath
		default:
			transcriptPath = history.AntigravityTranscriptPath(d.agentDataHome(), sessionID)
		}
		return agentName, sessionID, transcriptPath
	}

	sessionID = strings.TrimSpace(cmp.Or(st.SessionID, m.NativeSessionID))
	if sessionID == "" {
		return agentName, "", ""
	}
	if agentName == "grok" {
		// Grok 严禁使用 agent-transcripts/*.jsonl（混有英文推理且会整文件重写），仅定位 chat_history.jsonl。
		transcriptPath = resolveGrokChatHistoryPath(d.agentDataHome(), sessionID, st.TranscriptPath, m.NativeTranscriptPath)
		return agentName, sessionID, transcriptPath
	}
	switch {
	case st.TranscriptPath != "" && (st.SessionID == "" || st.SessionID == sessionID):
		transcriptPath = st.TranscriptPath
	case m.NativeTranscriptPath != "" && m.NativeSessionID == sessionID:
		transcriptPath = m.NativeTranscriptPath
	default:
		transcriptPath = history.TranscriptPathIn(d.agentDataHome(), agentName, sessionID, "")
	}
	return agentName, sessionID, transcriptPath
}

func isNativeSyncSessionBusy(s *session) bool {
	if s == nil {
		return false
	}
	st := s.Agent()
	_, codexStopped := s.codexTurnStopped()
	if st.Status == agent.StatusWorking && !codexStopped {
		return true
	}
	if st.Status == agent.StatusWaiting {
		return true
	}
	if s.antigravityBusy() || len(st.Subagents) > 0 {
		return true
	}
	return false
}

func nativeSyncFastSignature(s *session, m store.Member, busy bool) string {
	st := s.Agent()
	stopSeq, promptSeq := s.latestSyncHookSeqs()
	var b strings.Builder
	b.WriteString(s.ID)
	b.WriteByte('|')
	b.WriteString(st.SessionID)
	b.WriteByte('|')
	b.WriteString(st.TranscriptPath)
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(s.LastOutput().UnixNano(), 10))
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(s.LastInput().UnixNano(), 10))
	b.WriteByte('|')
	b.WriteString(st.Status)
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(st.At.UnixNano(), 10))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(len(st.Subagents)))
	b.WriteByte('|')
	b.WriteString(strconv.FormatUint(stopSeq, 10))
	b.WriteByte('|')
	b.WriteString(strconv.FormatUint(promptSeq, 10))
	b.WriteByte('|')
	if busy {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteByte('|')
	b.WriteString(m.Agent)
	b.WriteByte('|')
	b.WriteString(m.NativeAgent)
	b.WriteByte('|')
	b.WriteString(m.NativeSessionID)
	b.WriteByte('|')
	b.WriteString(m.NativeTranscriptPath)
	b.WriteByte('|')
	b.WriteString(m.NativeSyncSessionID)
	b.WriteByte('|')
	b.WriteString(m.NativeSyncTurnKey)
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(m.NativeSyncOffset, 10))
	return b.String()
}

// --- Claude / Codex / OpenCode / Antigravity：基于 chatfeed.Follower 的增量反向同步 ---

func (d *Daemon) syncFollowerNativeMemberLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, s *session, curAgent, curSID, curPath string, busy, coldPending bool) {
	needBaseline := m.NativeSyncSessionID != curSID

	// 首次挂载或会话 ID/Agent 变更时重建 Follower；不做无指纹的裸偏移跳过，首次尾读即建立 FileMark 与 Antigravity/OpenCode 游标。
	if entry.follower == nil || entry.sessionID != curSID || entry.agent != curAgent {
		entry.follower = chatfeed.New(chatfeed.Config{
			Agent:          curAgent,
			SessionID:      curSID,
			TranscriptPath: curPath,
			Limit:          nativeSyncFollowerLimit,
		})
		entry.agent = curAgent
		entry.sessionID = curSID
		entry.initialized = false
		entry.pendingMsgs = nil
		entry.knownKeys = make(map[string]struct{})
		entry.knownOrder = nil
		entry.volatileOcc = nil
		entry.grokSource = ""
		entry.resetGrokHistCache()
		if !needBaseline {
			entry.inPosseTurn = strings.HasPrefix(m.NativeSyncTurnKey, nativeSyncTurnPrefixPosse)
			entry.addKnownKey(m.NativeSyncTurnKey)
		} else {
			entry.inPosseTurn = false
		}
	} else if curPath != "" {
		entry.follower.UpdateHint(curPath)
	}

	// 纯读盘与解析，在 s.mu / d.disc.mu / store.withTx 全部锁外执行。
	res := entry.follower.Tick()
	switch res.Kind {
	case chatfeed.KindError:
		return
	case chatfeed.KindPending:
		// 全新空会话（例如刚执行 /clear 或 OpenCode 尚无消息）：先落盘空基线游标，保证此后第一条终端直输被同步。
		if needBaseline && (curPath != "" || curAgent == "opencode") {
			if d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, "", 0, nil, nil) {
				entry.initialized = true
			}
		}
		return
	case chatfeed.KindNone:
		if needBaseline && entry.follower.Ready() {
			if d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, "", res.EndOffset, nil, nil) {
				entry.initialized = true
			}
			return
		}
		// 若上一拍在 agent working 期间缓存了待定稿助手回复、本拍已转空闲，趁 KindNone 补定稿落库。
		if len(entry.pendingMsgs) > 0 && !busy {
			d.processFollowerDeltaLocked(entry, disc, m, curSID, nil, entry.follower.Offset(), false)
		}
		return
	case chatfeed.KindSnapshot, chatfeed.KindReplacement:
		occMap := make(map[string]int)
		turns := parseSyncTurnsWithOcc(res.Messages, m.ID, curSID, occMap)
		if needBaseline {
			d.baselineFollowerTurnsLocked(entry, disc, m, curSID, turns, occMap, res.EndOffset, busy, coldPending)
			return
		}
		entry.pendingMsgs = nil
		startIdx, skipFirstUser, found := d.locateFollowerBoundary(entry, disc.Key, m, turns)
		// 若 400 条常规尾窗因单轮大量工具步被顶出而失配，扩大尾窗重读再定界，避免误判整文件替换吞消息。
		if !found && m.NativeSyncTurnKey != "" && shouldExpandNativeSyncTail(res.HasMore, entry.follower.Path(), m.NativeSyncOffset) {
			if wider, werr := history.ReadChatTail(curAgent, curSID, entry.follower.Path(), nativeSyncExpandedTailLimit, 0); werr == nil && len(wider.Messages) > len(res.Messages) {
				widerOcc := make(map[string]int)
				widerTurns := parseSyncTurnsWithOcc(wider.Messages, m.ID, curSID, widerOcc)
				if wi, wskip, wfound := d.locateFollowerBoundary(entry, disc.Key, m, widerTurns); wfound {
					turns, occMap, startIdx, skipFirstUser, found = widerTurns, widerOcc, wi, wskip, true
				}
			}
		}
		if !found {
			// 与历史游标及已入库消息均无重叠（文件被彻底替换成全新上下文）：安全重基线，不倒灌历史。
			d.baselineFollowerTurnsLocked(entry, disc, m, curSID, turns, occMap, res.EndOffset, busy, false)
			return
		}
		entry.volatileOcc = occMap
		for i := 0; i < startIdx; i++ {
			entry.addKnownKey(turns[i].userKey)
			entry.addKnownKey(turns[i].asstKey)
		}
		if skipFirstUser && startIdx < len(turns) {
			entry.addKnownKey(turns[startIdx].userKey)
		}
		if startIdx >= len(turns) {
			if res.EndOffset != m.NativeSyncOffset && !d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, m.NativeSyncTurnKey, res.EndOffset, nil, nil) {
				return
			}
			entry.initialized = true
			return
		}
		if d.processParsedTurnsLocked(entry, disc, m, curSID, turns[startIdx:], skipFirstUser, res.EndOffset, busy) {
			entry.initialized = true
		}
		return
	case chatfeed.KindAppended:
		if needBaseline {
			occMap := make(map[string]int)
			turns := parseSyncTurnsWithOcc(res.Messages, m.ID, curSID, occMap)
			d.baselineFollowerTurnsLocked(entry, disc, m, curSID, turns, occMap, res.EndOffset, busy, coldPending)
			return
		}
		if d.processFollowerDeltaLocked(entry, disc, m, curSID, res.Messages, res.EndOffset, busy) {
			entry.initialized = true
		}
	}
}

func shouldExpandNativeSyncTail(hasMore bool, path string, prevOffset int64) bool {
	if hasMore {
		return true
	}
	if path == "" || strings.Contains(path, "#") {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir() && fi.Size() >= prevOffset
}

type parsedSyncTurn struct {
	userMsg     *history.ChatMessage
	userText    string
	userKey     string
	userFP      string
	userTime    time.Time
	userClient  string
	asstMsgs    []history.ChatMessage
	asstReply   string
	asstLastMsg *history.ChatMessage
	asstKey     string
	asstFP      string
	asstTime    time.Time
	asstClient  string
	terminal    bool
	pendingBG   bool
}

func parseSyncTurns(msgs []history.ChatMessage, memberID, sessionID string) []parsedSyncTurn {
	return parseSyncTurnsWithOcc(msgs, memberID, sessionID, make(map[string]int))
}

func parseSyncTurnsWithOcc(msgs []history.ChatMessage, memberID, sessionID string, volatileOcc map[string]int) []parsedSyncTurn {
	if volatileOcc == nil {
		volatileOcc = make(map[string]int)
	}
	var turns []parsedSyncTurn
	var cur *parsedSyncTurn
	flush := func() {
		if cur == nil {
			return
		}
		finalizeParsedTurn(cur, memberID, sessionID, volatileOcc)
		turns = append(turns, *cur)
		cur = nil
	}
	for i := range msgs {
		msg := msgs[i]
		if msg.Role == "user" {
			text := strings.TrimSpace(nativechat.MessageText(msg))
			if text == "" {
				continue
			}
			flush()
			mCopy := msg
			tsMs := msgTimestampMs(msg)
			var occ int
			var fp string
			if isVolatileNativeMsgID(msg.ID) {
				fp = volatileTurnFingerprint(store.NativeSyncRoleUser, tsMs, text)
				volatileOcc[fp]++
				occ = volatileOcc[fp]
			}
			uKey := stableNativeTurnKeyOcc(msg.ID, store.NativeSyncRoleUser, tsMs, text, occ)
			cur = &parsedSyncTurn{
				userMsg:    &mCopy,
				userText:   text,
				userKey:    uKey,
				userFP:     fp,
				userTime:   msgTime(msg),
				userClient: nativeSyncClientID(memberID, sessionID, store.NativeSyncRoleUser, uKey),
			}
			continue
		}
		if msg.Role == "assistant" || msg.Role == "tool" || msg.Role == "reasoning" {
			if cur == nil {
				cur = &parsedSyncTurn{}
			}
			cur.asstMsgs = append(cur.asstMsgs, msg)
		}
	}
	flush()
	return turns
}

func finalizeParsedTurn(t *parsedSyncTurn, memberID, sessionID string, volatileOcc map[string]int) {
	if len(t.asstMsgs) == 0 {
		return
	}
	t.pendingBG = nativechat.HasPendingBackgroundTask(t.asstMsgs)
	if reply, ok := nativechat.TerminalRoundReply(t.asstMsgs, false); ok {
		t.terminal = true
		t.asstReply = reply
	} else {
		t.asstReply = strings.TrimSpace(nativechat.ExtractAssistantText(t.asstMsgs))
	}
	if t.asstReply == "" {
		return
	}
	if last := lastAssistantTextMsg(t.asstMsgs); last != nil {
		mCopy := *last
		t.asstLastMsg = &mCopy
		tsMs := msgTimestampMs(*last)
		var occ int
		var fp string
		if isVolatileNativeMsgID(last.ID) {
			fp = volatileTurnFingerprint(store.NativeSyncRoleAssistant, tsMs, t.asstReply)
			volatileOcc[fp]++
			occ = volatileOcc[fp]
		}
		t.asstKey = stableNativeTurnKeyOcc(last.ID, store.NativeSyncRoleAssistant, tsMs, t.asstReply, occ)
		t.asstFP = fp
		t.asstTime = msgTime(*last)
		t.asstClient = nativeSyncClientID(memberID, sessionID, store.NativeSyncRoleAssistant, t.asstKey)
	}
}

func lastAssistantTextMsg(msgs []history.ChatMessage) *history.ChatMessage {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && strings.TrimSpace(nativechat.MessageText(msgs[i])) != "" {
			return &msgs[i]
		}
	}
	return nil
}

func (d *Daemon) baselineFollowerTurnsLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, curSID string, turns []parsedSyncTurn, occMap map[string]int, endOffset int64, busy, coldPending bool) {
	now := time.Now()
	matcher := d.newDigestMatcher(m.ID, now)

	// 冷启动或首次启用同步时，若前序回合命中待消费 Posse 摘要（如 Codex/Antigravity 首轮后 2s 窗口内用户紧接终端直输），
	// 仅基线对齐到最后一条 Posse 回合，后续紧跟的终端直输回合正常同步入库而非整文件吞入基线。
	baselineEnd := len(turns)
	if (m.NativeSyncSessionID == "" || coldPending) && len(turns) > 0 {
		lastPosseIdx := matcher.lastMatchedUserTurnIndex(len(turns), func(i int) string { return turns[i].userText })
		if lastPosseIdx >= 0 && lastPosseIdx+1 < len(turns) {
			baselineEnd = lastPosseIdx + 1
		}
	}

	lastKey := ""
	inPosse := false
	committedOcc := make(map[string]int)
	for i := 0; i < baselineEnd; i++ {
		t := turns[i]
		if t.userKey != "" {
			entry.addKnownKey(t.userKey)
			if t.userFP != "" {
				committedOcc[t.userFP]++
			}
			if matcher.match(store.NativeSyncRoleUser, t.userText) {
				inPosse = true
				lastKey = nativeSyncTurnPrefixPosse + t.userKey
			} else {
				inPosse = false
				lastKey = nativeSyncTurnPrefixBaseline + t.userKey
			}
		}
		if t.asstKey != "" {
			entry.addKnownKey(t.asstKey)
			if t.asstFP != "" {
				committedOcc[t.asstFP]++
			}
			if matcher.match(store.NativeSyncRoleAssistant, t.asstReply) || inPosse {
				lastKey = nativeSyncTurnPrefixPosse + t.asstKey
			} else {
				lastKey = nativeSyncTurnPrefixBaseline + t.asstKey
			}
		}
	}
	entry.pendingMsgs = nil
	entry.volatileOcc = committedOcc
	entry.inPosseTurn = inPosse && baselineEnd > 0 && turns[baselineEnd-1].asstKey == ""

	baseOffset := endOffset
	if baselineEnd < len(turns) {
		baseOffset = 0
	}
	if !d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, lastKey, baseOffset, nil, matcher.consumed) {
		return
	}
	entry.initialized = true
	if baselineEnd < len(turns) {
		m.NativeSyncSessionID = curSID
		m.NativeSyncTurnKey = lastKey
		m.NativeSyncOffset = baseOffset
		entry.volatileOcc = occMap
		d.processParsedTurnsLocked(entry, disc, m, curSID, turns[baselineEnd:], false, endOffset, busy)
	}
}

func (d *Daemon) locateFollowerBoundary(entry *nativeSyncEntry, discKey string, m store.Member, turns []parsedSyncTurn) (startIdx int, skipFirstUser bool, found bool) {
	wantKey := stripTurnKeyPrefix(m.NativeSyncTurnKey)
	if wantKey == "" {
		return 0, false, true
	}
	// 1. 优先精确命中持久化三元游标中的 native_sync_turn_key。
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].asstKey != "" && turns[i].asstKey == wantKey {
			return i + 1, false, true
		}
		if turns[i].userKey != "" && turns[i].userKey == wantKey {
			entry.inPosseTurn = strings.HasPrefix(m.NativeSyncTurnKey, nativeSyncTurnPrefixPosse)
			return i, true, true
		}
	}
	// 2. 回退核对内存已知键与 disc_messages 已落盘 nsync- 幂等键（覆盖 Antigravity step_index 回退或尾部压缩）。
	candidates := make([]string, 0, len(turns)*2)
	for _, t := range turns {
		if t.userClient != "" {
			candidates = append(candidates, t.userClient)
		}
		if t.asstClient != "" {
			candidates = append(candidates, t.asstClient)
		}
	}
	existing, err := d.store.ExistingDiscMessageClientIDs(discKey, candidates)
	if err != nil {
		return 0, false, false
	}
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].asstKey != "" && (entry.hasKnownKey(turns[i].asstKey) || existing[turns[i].asstClient]) {
			return i + 1, false, true
		}
		if turns[i].userKey != "" && (entry.hasKnownKey(turns[i].userKey) || existing[turns[i].userClient]) {
			entry.inPosseTurn = strings.HasPrefix(m.NativeSyncTurnKey, nativeSyncTurnPrefixPosse) && !existing[turns[i].userClient]
			return i, true, true
		}
	}
	return 0, false, false
}

func (d *Daemon) processFollowerDeltaLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, curSID string, delta []history.ChatMessage, endOffset int64, busy bool) bool {
	// 将本拍增量接在未闭合的 pendingMsgs 之后统一按回合拆解，确保跨 Tick 的工具调用前导语与最终答复合为单条回复。
	combined := make([]history.ChatMessage, 0, len(entry.pendingMsgs)+len(delta))
	combined = append(combined, entry.pendingMsgs...)
	combined = append(combined, delta...)
	if len(combined) == 0 {
		return true
	}
	entry.pendingMsgs = nil
	occCopy := make(map[string]int, len(entry.volatileOcc))
	for k, v := range entry.volatileOcc {
		occCopy[k] = v
	}
	turns := parseSyncTurnsWithOcc(combined, m.ID, curSID, occCopy)
	skipFirstUser := len(turns) > 0 && turns[0].userMsg == nil
	return d.processParsedTurnsLocked(entry, disc, m, curSID, turns, skipFirstUser, endOffset, busy)
}

func (d *Daemon) processParsedTurnsLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, curSID string, turns []parsedSyncTurn, skipFirstUser bool, endOffset int64, busy bool) bool {
	if len(turns) == 0 {
		return true
	}
	now := time.Now()
	matcher := d.newDigestMatcher(m.ID, now)

	var toInsert []store.LocalSyncedTurn
	lastKey := m.NativeSyncTurnKey
	lastOff := m.NativeSyncOffset
	cursorChanged := false
	if entry.volatileOcc == nil {
		entry.volatileOcc = make(map[string]int)
	}

	for i, turn := range turns {
		isLast := i == len(turns)-1

		// 1. 处理本回合的 user 消息
		if !(i == 0 && skipFirstUser) && turn.userKey != "" {
			entry.addKnownKey(turn.userKey)
			if turn.userFP != "" {
				entry.volatileOcc[turn.userFP]++
			}
			if matcher.match(store.NativeSyncRoleUser, turn.userText) {
				entry.inPosseTurn = true
				lastKey = nativeSyncTurnPrefixPosse + turn.userKey
				cursorChanged = true
			} else {
				entry.inPosseTurn = false
				toInsert = append(toInsert, store.LocalSyncedTurn{
					Role:      store.NativeSyncRoleUser,
					Body:      turn.userText,
					ClientID:  turn.userClient,
					CreatedAt: turn.userTime,
				})
				lastKey = nativeSyncTurnPrefixUser + turn.userKey
				cursorChanged = true
			}
		}

		// 2. 处理本回合的 assistant/tool/reasoning 片段
		if len(turn.asstMsgs) == 0 {
			continue
		}

		// 后续已出现新 user 回合（!isLast）说明本回合已彻底闭合；最后一条回合仅在非忙碌且无待完结后台任务时闭合。
		if entry.inPosseTurn {
			if isLast && busy {
				entry.pendingMsgs = append([]history.ChatMessage(nil), turn.asstMsgs...)
				if firstOff := turn.asstMsgs[0].Offset; firstOff > lastOff {
					lastOff = firstOff
				}
				break
			}
			// 无论本轮 Posse 注入走向 done、stopped 还是 interrupted，一律只消费可能存在的助手摘要并推进游标，绝不双写。
			if turn.asstReply != "" {
				matcher.match(store.NativeSyncRoleAssistant, turn.asstReply)
			}
			if turn.asstKey != "" {
				entry.addKnownKey(turn.asstKey)
				if turn.asstFP != "" {
					entry.volatileOcc[turn.asstFP]++
				}
				lastKey = nativeSyncTurnPrefixPosse + turn.asstKey
				cursorChanged = true
			}
			continue
		}

		// 非 Posse 回合（用户终端直输）
		readyToClose := !isLast || (!busy && !turn.pendingBG && turn.terminal && turn.asstReply != "")
		if !readyToClose {
			entry.pendingMsgs = append([]history.ChatMessage(nil), turn.asstMsgs...)
			if firstOff := turn.asstMsgs[0].Offset; firstOff > lastOff {
				lastOff = firstOff
			}
			break
		}
		if turn.asstReply == "" || turn.asstKey == "" {
			continue
		}
		entry.addKnownKey(turn.asstKey)
		if turn.asstFP != "" {
			entry.volatileOcc[turn.asstFP]++
		}
		// 兜底核对持久化 assistant 摘要（覆盖重启后 user 已消费但 assistant 延迟刷盘的竞态）。
		if matcher.match(store.NativeSyncRoleAssistant, turn.asstReply) {
			lastKey = nativeSyncTurnPrefixPosse + turn.asstKey
			cursorChanged = true
			continue
		}
		toInsert = append(toInsert, store.LocalSyncedTurn{
			Role:      store.NativeSyncRoleAssistant,
			Body:      turn.asstReply,
			ClientID:  turn.asstClient,
			CreatedAt: turn.asstTime,
		})
		lastKey = nativeSyncTurnPrefixAssistant + turn.asstKey
		cursorChanged = true
	}

	if len(entry.pendingMsgs) == 0 && endOffset >= 0 {
		if endOffset != lastOff {
			lastOff = endOffset
			cursorChanged = true
		}
	}

	if len(toInsert) > 0 || len(matcher.consumed) > 0 || cursorChanged {
		return d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, lastKey, lastOff, toInsert, matcher.consumed)
	}
	return true
}

// --- Grok 专用同步器：消费 chat_history.jsonl 轮次槽位与 Stop/UserPromptSubmit hook 有界队列，严禁读 agent-transcripts/*.jsonl ---

func isGrokAgentTranscriptPath(path string) bool {
	if path == "" {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(path))
	return strings.Contains(clean, "/agent-transcripts/") || strings.HasPrefix(clean, "agent-transcripts/")
}

func resolveGrokChatHistoryPath(agentHome, sessionID, reported, memberPath string) string {
	for _, cand := range []string{reported, memberPath} {
		cand = strings.TrimSpace(cand)
		if cand == "" || isGrokAgentTranscriptPath(cand) {
			continue
		}
		if filepath.Base(cand) == "chat_history.jsonl" {
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				return cand
			}
			continue
		}
		if filepath.Base(cand) == "updates.jsonl" {
			ch := filepath.Join(filepath.Dir(cand), "chat_history.jsonl")
			if fi, err := os.Stat(ch); err == nil && !fi.IsDir() {
				return ch
			}
		}
	}
	if sessionID == "" || strings.ContainsAny(sessionID, `/\*?[`) || agentHome == "" {
		return ""
	}
	pattern := filepath.Join(agentHome, ".grok", "sessions", "*", sessionID, "chat_history.jsonl")
	matches, _ := filepath.Glob(pattern)
	var best string
	var bestM int64
	for _, p := range matches {
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() {
			continue
		}
		if mt := fi.ModTime().UnixNano(); best == "" || mt > bestM {
			best, bestM = p, mt
		}
	}
	return best
}

type grokHistoryTurn struct {
	Ordinal        int
	PromptIndex    int
	HasPromptIndex bool
	UserText       string
	AssistantText  string
	Terminal       bool
	UserKey        string
	AsstKey        string
}

func readGrokChatHistoryTurns(path string) ([]grokHistoryTurn, error) {
	if path == "" || isGrokAgentTranscriptPath(path) || filepath.Base(path) != "chat_history.jsonl" {
		return nil, os.ErrNotExist
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var turns []grokHistoryTurn
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		line, rerr := br.ReadBytes('\n')
		if len(line) > 0 {
			// 仅处理以换行符收尾的完整行，避免读到写入中的半行 JSON。
			if rerr == nil || bytes.HasSuffix(line, []byte{'\n'}) {
				if len(line) <= nativeSyncGrokMaxLineBytes {
					applyGrokHistoryLine(bytes.TrimSpace(line), &turns)
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			assignGrokTurnKeys(turns)
			return turns, rerr
		}
	}
	assignGrokTurnKeys(turns)
	return turns, nil
}

func applyGrokHistoryLine(raw []byte, turns *[]grokHistoryTurn) {
	if len(raw) == 0 || raw[0] != '{' {
		return
	}
	var rec struct {
		Type            string            `json:"type"`
		Content         json.RawMessage   `json:"content"`
		PromptIndex     *int              `json:"prompt_index"`
		SyntheticReason string            `json:"synthetic_reason"`
		ToolCalls       []json.RawMessage `json:"tool_calls"`
	}
	if json.Unmarshal(raw, &rec) != nil {
		return
	}
	switch rec.Type {
	case "user":
		if rec.SyntheticReason != "" {
			return
		}
		text := store.CleanGrokSyncUserText(extractGrokJSONContent(rec.Content))
		if text == "" {
			return
		}
		ord := len(*turns) + 1
		pidx := ord
		hasPidx := false
		if rec.PromptIndex != nil {
			pidx = *rec.PromptIndex
			hasPidx = true
		}
		*turns = append(*turns, grokHistoryTurn{
			Ordinal:        ord,
			PromptIndex:    pidx,
			HasPromptIndex: hasPidx,
			UserText:       text,
		})
	case "assistant":
		if len(*turns) == 0 {
			return
		}
		cur := &(*turns)[len(*turns)-1]
		if len(rec.ToolCalls) > 0 {
			// 工具调用前的过程播报不作为最终答复
			cur.AssistantText = ""
			cur.Terminal = false
			return
		}
		text := strings.TrimSpace(extractGrokJSONContent(rec.Content))
		if text == "" {
			return
		}
		if cur.AssistantText != "" {
			cur.AssistantText += "\n\n" + text
		} else {
			cur.AssistantText = text
		}
		cur.Terminal = true
	case "tool_result", "backend_tool_call":
		if len(*turns) == 0 {
			return
		}
		cur := &(*turns)[len(*turns)-1]
		cur.AssistantText = ""
		cur.Terminal = false
	case "reasoning":
		// 显式忽略思考内容，绝不混入讨论正文。
	}
}

func extractGrokJSONContent(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	if raw[0] == '[' {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &parts) != nil {
			return ""
		}
		var out []string
		for _, p := range parts {
			if (p.Type == "" || p.Type == "text") && strings.TrimSpace(p.Text) != "" {
				out = append(out, p.Text)
			}
		}
		return strings.Join(out, "\n")
	}
	return ""
}

// assignGrokTurnKeys 为每轮 chat_history.jsonl 分配槽位级幂等键：
// 1. 携带 prompt_index 时直接锚定 p:<prompt_index>，同时免疫历史头部裁剪与 Stop/晚刷盘多段拼接差异；
// 2. 不携带 prompt_index 时按规范化 UserText（及重复序号）锚定槽位，不依赖易漂移的 Ordinal 或助手正文。
func assignGrokTurnKeys(turns []grokHistoryTurn) {
	userOcc := make(map[string]int, len(turns))
	for i := range turns {
		var slotSeed string
		if turns[i].HasPromptIndex {
			slotSeed = "p:" + strconv.Itoa(turns[i].PromptIndex)
		} else {
			normUser := store.NormalizeNativeSyncText(turns[i].UserText)
			userOcc[normUser]++
			occ := userOcc[normUser]
			slotSeed = "u:" + normUser
			if occ >= 2 {
				slotSeed += "\x00#" + strconv.Itoa(occ)
			}
		}
		turns[i].UserKey = grokSlotKey(store.NativeSyncRoleUser, slotSeed)
		turns[i].AsstKey = grokSlotKey(store.NativeSyncRoleAssistant, slotSeed)
	}
}

func grokSlotKey(role, slotSeed string) string {
	sum := sha256.Sum256([]byte("grok\x00" + role + "\x00" + slotSeed))
	return "g:" + hex.EncodeToString(sum[:])
}

func (d *Daemon) locateGrokHistoryStart(entry *nativeSyncEntry, discKey string, m store.Member, curSID string, turns []grokHistoryTurn) (startIdx int, skipFirstUser bool, found bool) {
	wantKey := stripTurnKeyPrefix(m.NativeSyncTurnKey)
	if wantKey == "" {
		return 0, false, true
	}
	// 1. 优先精确匹配持久化槽位游标（含已由 Stop 快照闭合但文件尚未刷完的助手槽位）。
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].AsstKey != "" && turns[i].AsstKey == wantKey {
			return i + 1, false, true
		}
		if turns[i].UserKey != "" && turns[i].UserKey == wantKey {
			entry.inPosseTurn = strings.HasPrefix(m.NativeSyncTurnKey, nativeSyncTurnPrefixPosse)
			return i, true, true
		}
	}
	// 2. 回退核对内存已知键与 disc_messages 已落盘 nsync- 幂等键。
	cands := make([]string, 0, len(turns)*2)
	for _, t := range turns {
		cands = append(cands,
			nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleUser, t.UserKey),
			nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleAssistant, t.AsstKey),
		)
	}
	existing, err := d.store.ExistingDiscMessageClientIDs(discKey, cands)
	if err != nil {
		return 0, false, false
	}
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		asstCID := nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleAssistant, t.AsstKey)
		if entry.hasKnownKey(t.AsstKey) || existing[asstCID] {
			return i + 1, false, true
		}
		userCID := nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleUser, t.UserKey)
		if entry.hasKnownKey(t.UserKey) || existing[userCID] {
			entry.inPosseTurn = strings.HasPrefix(m.NativeSyncTurnKey, nativeSyncTurnPrefixPosse) && !existing[userCID]
			return i, true, true
		}
	}
	return 0, false, false
}

// locateGrokHookBridgeStart 处理 Grok 从纯 hook 模式（"h:..." 键空间）首次切入 chat_history.jsonl（"g:..." 键空间）的边界对齐：
// 按最近已落盘的讨论消息正文摘要匹配已同步的最后一轮，既不双写旧轮次，也不把伴随文件出现的新回合吞进基线。
func (d *Daemon) locateGrokHookBridgeStart(discKey, memberID string, turns []grokHistoryTurn) (startIdx int, skipFirstUser bool, found bool) {
	recent, err := d.store.RecentLocalSyncedMessages(discKey, memberID, 40)
	if err != nil || len(recent) == 0 {
		return 0, false, false
	}
	userDigests := make(map[string]bool, len(recent))
	asstDigests := make(map[string]bool, len(recent))
	var truncatedAsstPrefixes []string
	for _, msg := range recent {
		switch msg.Kind {
		case store.DiscUser:
			if dig := store.NativeSyncDigest(msg.Body); dig != "" {
				userDigests[dig] = true
			}
			if cleanDig := store.NativeSyncDigest(store.NativeSyncCleanUserText("grok", msg.Body)); cleanDig != "" {
				userDigests[cleanDig] = true
			}
		case store.DiscReply:
			if dig := store.NativeSyncDigest(msg.Body); dig != "" {
				asstDigests[dig] = true
			}
			if strings.HasSuffix(msg.Body, nativeSyncTruncatedSuffix) {
				if p := store.NormalizeNativeSyncText(strings.TrimSuffix(msg.Body, nativeSyncTruncatedSuffix)); p != "" {
					truncatedAsstPrefixes = append(truncatedAsstPrefixes, p)
				}
			}
		}
	}
	matchAsst := func(text string) bool {
		if text == "" {
			return false
		}
		if asstDigests[store.NativeSyncDigest(text)] {
			return true
		}
		if len(truncatedAsstPrefixes) > 0 {
			norm := store.NormalizeNativeSyncText(text)
			for _, p := range truncatedAsstPrefixes {
				if strings.HasPrefix(norm, p) {
					return true
				}
			}
		}
		return false
	}
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		if matchAsst(t.AssistantText) {
			return i + 1, false, true
		}
		if userDigests[store.NativeSyncDigest(t.UserText)] {
			if t.AssistantText != "" && i == len(turns)-1 {
				return i, true, true
			}
			return i + 1, false, true
		}
	}
	return 0, false, false
}

func (d *Daemon) syncGrokNativeMemberLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, s *session, curSID, chatHistoryPath string, busy, coldPending bool) {
	needBaseline := m.NativeSyncSessionID != curSID
	if entry.sessionID != curSID || entry.agent != "grok" {
		entry.agent = "grok"
		entry.sessionID = curSID
		entry.follower = nil
		entry.pendingMsgs = nil
		entry.knownKeys = make(map[string]struct{})
		entry.knownOrder = nil
		entry.volatileOcc = nil
		entry.initialized = false
		entry.grokSource = ""
		entry.grokLastStopSeq = 0
		entry.grokLastPromptSeq = 0
		entry.resetGrokHistCache()
		if !needBaseline {
			entry.inPosseTurn = strings.HasPrefix(m.NativeSyncTurnKey, nativeSyncTurnPrefixPosse)
			entry.addKnownKey(m.NativeSyncTurnKey)
			if strings.HasPrefix(stripTurnKeyPrefix(m.NativeSyncTurnKey), "h:") {
				entry.grokSource = "hook"
			} else if strings.HasPrefix(stripTurnKeyPrefix(m.NativeSyncTurnKey), "g:") {
				entry.grokSource = "history"
			}
		} else {
			entry.inPosseTurn = false
		}
	}

	latestStopSeq, latestPromptSeq := s.latestSyncHookSeqs()

	// Grok 文件 stat 缓存：chat_history.jsonl 大小、修改时间、忙碌态与 hook 序号均未变时直接跳过全文件重读解析。
	var histSize, histMtime int64
	hasHistStat := false
	if chatHistoryPath != "" && !isGrokAgentTranscriptPath(chatHistoryPath) && filepath.Base(chatHistoryPath) == "chat_history.jsonl" {
		if fi, err := os.Stat(chatHistoryPath); err == nil && !fi.IsDir() {
			histSize = fi.Size()
			histMtime = fi.ModTime().UnixNano()
			hasHistStat = true
			if !needBaseline && entry.initialized && entry.grokSource == "history" && entry.grokHistValid &&
				entry.grokHistPath == chatHistoryPath && entry.grokHistSize == histSize && entry.grokHistMtime == histMtime &&
				entry.grokHistBusy == busy && latestStopSeq == entry.grokLastStopSeq && latestPromptSeq == entry.grokLastPromptSeq {
				return
			}
		}
	}

	var turns []grokHistoryTurn
	hasChatHistory := false
	if hasHistStat {
		d.disc.nativeSync.grokHistoryReadCalls.Add(1)
		if parsed, herr := readGrokChatHistoryTurns(chatHistoryPath); herr == nil {
			turns = parsed
			hasChatHistory = true
			entry.grokHistPath = chatHistoryPath
			entry.grokHistSize = histSize
			entry.grokHistMtime = histMtime
			entry.grokHistBusy = busy
			entry.grokHistValid = true
		}
	} else {
		entry.resetGrokHistCache()
	}

	if needBaseline {
		d.baselineGrokTurnsLocked(entry, disc, m, s, curSID, turns, hasChatHistory, busy, coldPending)
		return
	}

	now := time.Now()
	matcher := d.newDigestMatcher(m.ID, now)
	var toInsert []store.LocalSyncedTurn
	lastKey := m.NativeSyncTurnKey
	lastOff := m.NativeSyncOffset
	cursorChanged := false

	if hasChatHistory {
		wantKey := stripTurnKeyPrefix(m.NativeSyncTurnKey)
		fromHook := entry.grokSource == "hook" || strings.HasPrefix(wantKey, "h:")
		startIdx, skipFirstUser, found := d.locateGrokHistoryStart(entry, disc.Key, m, curSID, turns)
		if !found && fromHook {
			startIdx, skipFirstUser, found = d.locateGrokHookBridgeStart(disc.Key, m.ID, turns)
			if found && startIdx >= len(turns) && len(turns) > 0 {
				// 已同步轮次与文件尾部完全对齐：将游标键空间平滑迁转到 "g:..."，不重复插入。
				lastT := turns[len(turns)-1]
				for _, t := range turns {
					entry.addKnownKey(t.UserKey)
					entry.addKnownKey(t.AsstKey)
				}
				bridgeKey := nativeSyncTurnPrefixAssistant + lastT.AsstKey
				if lastT.AssistantText == "" {
					bridgeKey = nativeSyncTurnPrefixUser + lastT.UserKey
				}
				entry.grokSource = "history"
				entry.grokLastStopSeq = latestStopSeq
				entry.grokLastPromptSeq = latestPromptSeq
				if d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, bridgeKey, int64(lastT.Ordinal)*2, nil, nil) {
					entry.initialized = true
				}
				return
			}
		}
		if !found {
			// 与已知历史无任何重叠（文件被彻底替换）：重基线不倒灌
			var bKey string
			var bOff int64
			for _, t := range turns {
				entry.addKnownKey(t.UserKey)
				bKey = nativeSyncTurnPrefixBaseline + t.UserKey
				bOff = int64(t.Ordinal)*2 - 1
				if t.Terminal && t.AssistantText != "" {
					entry.addKnownKey(t.AsstKey)
					bKey = nativeSyncTurnPrefixBaseline + t.AsstKey
					bOff = int64(t.Ordinal) * 2
				}
			}
			entry.grokSource = "history"
			entry.grokLastStopSeq = latestStopSeq
			entry.grokLastPromptSeq = latestPromptSeq
			if d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, bKey, bOff, nil, nil) {
				entry.initialized = true
			}
			return
		}
		entry.grokSource = "history"
		for i := 0; i < startIdx; i++ {
			entry.addKnownKey(turns[i].UserKey)
			entry.addKnownKey(turns[i].AsstKey)
		}
		if skipFirstUser && startIdx < len(turns) {
			entry.addKnownKey(turns[startIdx].UserKey)
		}

		stopReply, stopTrunc, stopSeq, _ := s.syncStopReplySnapshot()
		d.processGrokHistorySliceLocked(entry, m, curSID, turns, startIdx, skipFirstUser, busy, stopReply, stopTrunc, stopSeq, now, matcher, &toInsert, &lastKey, &lastOff, &cursorChanged)

		if latestStopSeq > entry.grokLastStopSeq {
			entry.grokLastStopSeq = latestStopSeq
		}
		if latestPromptSeq > entry.grokLastPromptSeq {
			entry.grokLastPromptSeq = latestPromptSeq
		}
	} else {
		// 纯 Grok 2.x 无 chat_history.jsonl 场景：按序消费有界 UserPromptSubmit / Stop hook 队列，严禁碰 agent-transcripts/*.jsonl。
		entry.grokSource = "hook"
		d.processGrokHookQueueLocked(entry, m, s, curSID, busy, matcher, &toInsert, &lastKey, &lastOff, &cursorChanged)
	}

	if len(toInsert) > 0 || len(matcher.consumed) > 0 || cursorChanged {
		if !d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, lastKey, lastOff, toInsert, matcher.consumed) {
			return
		}
	}
	entry.initialized = true
}

func (d *Daemon) baselineGrokTurnsLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, s *session, curSID string, turns []grokHistoryTurn, hasChatHistory, busy, coldPending bool) {
	now := time.Now()
	matcher := d.newDigestMatcher(m.ID, now)
	stopReply, stopTrunc, stopSeq, stopAt := s.syncStopReplySnapshot()
	_, promptSeq := s.latestSyncHookSeqs()

	lastKey := ""
	var lastOff int64
	inPosse := false
	baselineEnd := len(turns)

	if hasChatHistory {
		entry.grokSource = "history"
		if (m.NativeSyncSessionID == "" || coldPending) && len(turns) > 0 {
			lastPosseIdx := matcher.lastMatchedUserTurnIndex(len(turns), func(i int) string { return turns[i].UserText })
			if lastPosseIdx >= 0 && lastPosseIdx+1 < len(turns) {
				baselineEnd = lastPosseIdx + 1
			}
		}
		for i := 0; i < baselineEnd; i++ {
			t := turns[i]
			entry.addKnownKey(t.UserKey)
			lastOff = int64(t.Ordinal)*2 - 1
			if matcher.match(store.NativeSyncRoleUser, t.UserText) {
				inPosse = true
				lastKey = nativeSyncTurnPrefixPosse + t.UserKey
			} else {
				inPosse = false
				lastKey = nativeSyncTurnPrefixBaseline + t.UserKey
			}
			if t.Terminal && t.AssistantText != "" {
				entry.addKnownKey(t.AsstKey)
				lastOff = int64(t.Ordinal) * 2
				if matcher.match(store.NativeSyncRoleAssistant, t.AssistantText) || inPosse {
					lastKey = nativeSyncTurnPrefixPosse + t.AsstKey
				} else {
					lastKey = nativeSyncTurnPrefixBaseline + t.AsstKey
				}
			}
		}
	} else {
		entry.grokSource = "hook"
		if stopReply != "" && !stopTrunc {
			// 首次绑定若刚完成冷启动 Posse 轮次，顺手消费其 Stop 快照并记入基线序号防重放。
			if matcher.match(store.NativeSyncRoleAssistant, stopReply) {
				lastKey = nativeSyncTurnPrefixPosse + stableNativeTurnKey("", store.NativeSyncRoleAssistant, stopAt.UnixMilli(), stopReply)
			}
		}
	}
	entry.grokLastStopSeq = stopSeq
	entry.grokLastPromptSeq = promptSeq
	entry.inPosseTurn = inPosse && (!hasChatHistory || (baselineEnd > 0 && !turns[baselineEnd-1].Terminal))
	if !d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, lastKey, lastOff, nil, matcher.consumed) {
		return
	}
	entry.initialized = true
	if hasChatHistory && baselineEnd < len(turns) {
		m.NativeSyncSessionID = curSID
		m.NativeSyncTurnKey = lastKey
		m.NativeSyncOffset = lastOff
		tailMatcher := d.newDigestMatcher(m.ID, now)
		var toInsert []store.LocalSyncedTurn
		cursorChanged := false
		d.processGrokHistorySliceLocked(entry, m, curSID, turns, baselineEnd, false, busy, stopReply, stopTrunc, stopSeq, now, tailMatcher, &toInsert, &lastKey, &lastOff, &cursorChanged)
		if len(toInsert) > 0 || len(tailMatcher.consumed) > 0 || cursorChanged {
			d.commitNativeSyncTurns(entry, disc.Key, m.ID, curSID, lastKey, lastOff, toInsert, tailMatcher.consumed)
		}
	}
}

func (d *Daemon) processGrokHistorySliceLocked(
	entry *nativeSyncEntry,
	m store.Member,
	curSID string,
	turns []grokHistoryTurn,
	startIdx int,
	skipFirstUser bool,
	busy bool,
	stopReply string,
	stopTrunc bool,
	stopSeq uint64,
	now time.Time,
	matcher *digestMatcher,
	toInsert *[]store.LocalSyncedTurn,
	lastKey *string,
	lastOff *int64,
	cursorChanged *bool,
) {
	for i := startIdx; i < len(turns); i++ {
		t := turns[i]
		isLast := i == len(turns)-1
		userSlot := int64(t.Ordinal)*2 - 1
		asstSlot := int64(t.Ordinal) * 2

		if !(i == startIdx && skipFirstUser) {
			entry.addKnownKey(t.UserKey)
			if matcher.match(store.NativeSyncRoleUser, t.UserText) {
				entry.inPosseTurn = true
				*lastKey = nativeSyncTurnPrefixPosse + t.UserKey
			} else {
				entry.inPosseTurn = false
				*toInsert = append(*toInsert, store.LocalSyncedTurn{
					Role:      store.NativeSyncRoleUser,
					Body:      t.UserText,
					ClientID:  nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleUser, t.UserKey),
					CreatedAt: now,
				})
				*lastKey = nativeSyncTurnPrefixUser + t.UserKey
			}
			*lastOff = userSlot
			*cursorChanged = true
		}

		asstText := ""
		asstClosed := false
		switch {
		case !isLast:
			asstText = t.AssistantText
			asstClosed = true
		case !busy && t.Terminal && t.AssistantText != "":
			asstText = t.AssistantText
			asstClosed = true
		case !busy && stopSeq > entry.grokLastStopSeq && stopReply != "" && !stopTrunc:
			// chat_history.jsonl 尚未刷出末条助手回复但 Stop hook 已携带完整干净正文，
			// 以槽位级 t.AsstKey 落盘闭合该轮次，后续文件补刷多段回复时命中同一槽位键绝不双写。
			asstText = stopReply
			asstClosed = true
			entry.grokLastStopSeq = stopSeq
		case entry.inPosseTurn && !busy:
			// Posse 注入轮次因 stopped/interrupted 未写助手正文时仍闭合游标。
			asstClosed = true
		}
		if !asstClosed {
			continue
		}
		if entry.inPosseTurn {
			if asstText != "" {
				matcher.match(store.NativeSyncRoleAssistant, asstText)
			}
			entry.addKnownKey(t.AsstKey)
			*lastKey = nativeSyncTurnPrefixPosse + t.AsstKey
			*lastOff = asstSlot
			*cursorChanged = true
			continue
		}
		if asstText == "" {
			continue
		}
		entry.addKnownKey(t.AsstKey)
		if matcher.match(store.NativeSyncRoleAssistant, asstText) {
			*lastKey = nativeSyncTurnPrefixPosse + t.AsstKey
			*lastOff = asstSlot
			*cursorChanged = true
			continue
		}
		*toInsert = append(*toInsert, store.LocalSyncedTurn{
			Role:      store.NativeSyncRoleAssistant,
			Body:      asstText,
			ClientID:  nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleAssistant, t.AsstKey),
			CreatedAt: now,
		})
		*lastKey = nativeSyncTurnPrefixAssistant + t.AsstKey
		*lastOff = asstSlot
		*cursorChanged = true
	}
}

func (d *Daemon) processGrokHookQueueLocked(
	entry *nativeSyncEntry,
	m store.Member,
	s *session,
	curSID string,
	busy bool,
	matcher *digestMatcher,
	toInsert *[]store.LocalSyncedTurn,
	lastKey *string,
	lastOff *int64,
	cursorChanged *bool,
) {
	promptEvents, _ := s.grokPromptEventsSince(entry.grokLastPromptSeq)
	stopEvents, _ := s.syncStopEventsSince(entry.grokLastStopSeq)

	type hookItem struct {
		isStop    bool
		at        time.Time
		seq       uint64
		text      string
		truncated bool
	}
	var items []hookItem
	var latestPromptAt time.Time
	for _, ev := range promptEvents {
		if ev.at.After(latestPromptAt) {
			latestPromptAt = ev.at
		}
		items = append(items, hookItem{
			isStop: false,
			at:     ev.at,
			seq:    ev.seq,
			text:   ev.prompt,
		})
	}
	for _, ev := range stopEvents {
		// 仍在忙碌时仅放行早于最新 prompt 的已完结旧轮 Stop 快照，当前活跃轮待空闲后再定稿。
		if busy && (latestPromptAt.IsZero() || !ev.at.Before(latestPromptAt)) {
			continue
		}
		items = append(items, hookItem{
			isStop:    true,
			at:        ev.at,
			seq:       ev.seq,
			text:      ev.reply,
			truncated: ev.truncated,
		})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if !items[i].at.Equal(items[j].at) {
			return items[i].at.Before(items[j].at)
		}
		if items[i].isStop != items[j].isStop {
			return !items[i].isStop
		}
		return items[i].seq < items[j].seq
	})

	// 内存缓存被清空重放（hook 序号归零）时，按 SQLite 持久化游标跳过已落盘/已消费的旧 hook 事件。
	if wantKey := stripTurnKeyPrefix(m.NativeSyncTurnKey); wantKey != "" && entry.grokLastPromptSeq == 0 && entry.grokLastStopSeq == 0 {
		for i := len(items) - 1; i >= 0; i-- {
			role := store.NativeSyncRoleUser
			if items[i].isStop {
				role = store.NativeSyncRoleAssistant
			}
			if stableNativeTurnKey("", role, items[i].at.UnixMilli(), items[i].text) == wantKey {
				for _, prev := range items[:i+1] {
					if prev.isStop {
						entry.grokLastStopSeq = prev.seq
					} else {
						entry.grokLastPromptSeq = prev.seq
					}
				}
				items = items[i+1:]
				break
			}
		}
	}

	for _, it := range items {
		if !it.isStop {
			entry.grokLastPromptSeq = it.seq
			uKey := stableNativeTurnKey("", store.NativeSyncRoleUser, it.at.UnixMilli(), it.text)
			entry.addKnownKey(uKey)
			if matcher.match(store.NativeSyncRoleUser, it.text) {
				entry.inPosseTurn = true
				*lastKey = nativeSyncTurnPrefixPosse + uKey
			} else {
				entry.inPosseTurn = false
				*toInsert = append(*toInsert, store.LocalSyncedTurn{
					Role:      store.NativeSyncRoleUser,
					Body:      it.text,
					ClientID:  nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleUser, uKey),
					CreatedAt: it.at,
				})
				*lastKey = nativeSyncTurnPrefixUser + uKey
			}
			*lastOff++
			*cursorChanged = true
			continue
		}

		entry.grokLastStopSeq = it.seq
		aKey := stableNativeTurnKey("", store.NativeSyncRoleAssistant, it.at.UnixMilli(), it.text)
		entry.addKnownKey(aKey)
		matchedAsst := matcher.match(store.NativeSyncRoleAssistant, it.text)
		if entry.inPosseTurn || matchedAsst {
			*lastKey = nativeSyncTurnPrefixPosse + aKey
			entry.inPosseTurn = false
		} else {
			body := it.text
			if it.truncated {
				// 确无 chat_history.jsonl 可读时保留 >32KB 被截断正文并附截断提示，不静默丢整条回复。
				body += nativeSyncTruncatedSuffix
			}
			*toInsert = append(*toInsert, store.LocalSyncedTurn{
				Role:      store.NativeSyncRoleAssistant,
				Body:      body,
				ClientID:  nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleAssistant, aKey),
				CreatedAt: it.at,
			})
			*lastKey = nativeSyncTurnPrefixAssistant + aKey
		}
		*lastOff++
		*cursorChanged = true
	}
}

// --- 共用摘要匹配、幂等键与交接门禁写库 ---

type digestMatcher struct {
	pending  []store.NativeSyncDigestRecord
	consumed []store.NativeSyncDigestMatch
}

func (d *Daemon) newDigestMatcher(memberID string, now time.Time) *digestMatcher {
	recs, _ := d.store.ListNativeSyncDigests(memberID, now)
	return &digestMatcher{pending: recs}
}

func (m *digestMatcher) match(role, text string) bool {
	dig := store.NativeSyncDigest(text)
	if dig == "" {
		return false
	}
	for i, rec := range m.pending {
		if rec.Role != role {
			continue
		}
		if rec.Digest == dig || (rec.AltDigest != "" && rec.AltDigest == dig) {
			m.pending = append(m.pending[:i], m.pending[i+1:]...)
			m.consumed = append(m.consumed, store.NativeSyncDigestMatch{Role: role, Digest: dig})
			return true
		}
	}
	return false
}

// lastMatchedUserTurnIndex 只读预检给定回合切片中最后一个匹配当前待消费 user 摘要的下标；无匹配返回 -1。
func (m *digestMatcher) lastMatchedUserTurnIndex(n int, userTextAt func(int) string) int {
	if len(m.pending) == 0 || n <= 0 {
		return -1
	}
	avail := make([]store.NativeSyncDigestRecord, 0, len(m.pending))
	for _, rec := range m.pending {
		if rec.Role == store.NativeSyncRoleUser {
			avail = append(avail, rec)
		}
	}
	if len(avail) == 0 {
		return -1
	}
	lastIdx := -1
	for i := 0; i < n; i++ {
		dig := store.NativeSyncDigest(userTextAt(i))
		if dig == "" {
			continue
		}
		for j, rec := range avail {
			if rec.Digest == dig || (rec.AltDigest != "" && rec.AltDigest == dig) {
				avail = append(avail[:j], avail[j+1:]...)
				lastIdx = i
				break
			}
		}
	}
	return lastIdx
}

// commitNativeSyncTurns 走 withWorkspaceOp 交接边界与 canDispatch 双重守卫，
// 仅调用纯 SQL 的 InsertLocalSyncedTurns（绝不创建 disc_executions、绝不触碰任何飞书外发入口）。
// 提交失败时自动清空 entry 的易失内存缓存，确保下一拍基于 SQLite 持久化游标完整重放。
func (d *Daemon) commitNativeSyncTurns(entry *nativeSyncEntry, discKey, memberID, sessionID, turnKey string, offset int64, turns []store.LocalSyncedTurn, consume []store.NativeSyncDigestMatch) (committed bool) {
	defer func() {
		if !committed && entry != nil {
			entry.invalidateForReplay()
		}
	}()
	if d.store == nil || !d.canDispatch() {
		return false
	}
	_, finish, err := d.beginWorkspaceOperation(context.Background())
	if err != nil {
		return false
	}
	defer finish()
	if !d.canDispatch() {
		return false
	}
	if active, aerr := d.store.MemberHasActiveExecution(memberID); aerr != nil || active {
		return false
	}
	res, err := d.store.InsertLocalSyncedTurns(store.InsertLocalSyncedTurnsInput{
		Discussion:     discKey,
		MemberID:       memberID,
		SessionID:      sessionID,
		TurnKey:        turnKey,
		Offset:         offset,
		Turns:          turns,
		ConsumeDigests: consume,
		At:             time.Now(),
	})
	if err != nil {
		log.Printf("native sync: insert synced turns for %s/%s: %v", discKey, memberID, err)
		return false
	}
	if len(res.Inserted) > 0 {
		d.taskNotify()
	}
	return true
}

func isVolatileNativeMsgID(id string) bool {
	id = strings.TrimSpace(id)
	return id == "" || strings.HasPrefix(id, "line-") || strings.HasPrefix(id, "antigravity-")
}

func volatileTurnFingerprint(role string, createdAtMs int64, text string) string {
	return strings.ToLower(strings.TrimSpace(role)) + "\x00" + strconv.FormatInt(createdAtMs, 10) + "\x00" + store.NormalizeNativeSyncText(text)
}

// stableNativeTurnKey 生成稳定幂等键：具备原生 UUID 的行直接使用；
// 无 UUID 行（如 line-<offset> 或可回退的 antigravity-<step>）按 sha256(role+"\x00"+createdAtMs+"\x00"+normalizedText) 计算，免疫日志重写/压缩。
func stableNativeTurnKey(msgID, role string, createdAtMs int64, text string) string {
	return stableNativeTurnKeyOcc(msgID, role, createdAtMs, text, 1)
}

// stableNativeTurnKeyOcc 在 stableNativeTurnKey 基础上对同毫秒同文重复无 UUID 行附加 #2/#3 消歧。
func stableNativeTurnKeyOcc(msgID, role string, createdAtMs int64, text string, occ int) string {
	role = strings.ToLower(strings.TrimSpace(role))
	if !isVolatileNativeMsgID(msgID) {
		return "id:" + strings.TrimSpace(msgID)
	}
	seed := volatileTurnFingerprint(role, createdAtMs, text)
	if occ >= 2 {
		seed += "\x00#" + strconv.Itoa(occ)
	}
	sum := sha256.Sum256([]byte(seed))
	return "h:" + hex.EncodeToString(sum[:])
}

func nativeSyncClientID(memberID, sessionID, role, turnKey string) string {
	sidSum := sha256.Sum256([]byte(sessionID))
	sidShort := hex.EncodeToString(sidSum[:6])
	keyPart := stripTurnKeyPrefix(turnKey)
	if len(keyPart) > 64 {
		sum := sha256.Sum256([]byte(keyPart))
		keyPart = hex.EncodeToString(sum[:])
	}
	roleTag := "u"
	if role == store.NativeSyncRoleAssistant {
		roleTag = "a"
	}
	return store.NativeSyncClientPrefix + memberID + "-" + sidShort + "-" + roleTag + "-" + keyPart
}

func stripTurnKeyPrefix(k string) string {
	for _, p := range []string{
		nativeSyncTurnPrefixUser,
		nativeSyncTurnPrefixAssistant,
		nativeSyncTurnPrefixPosse,
		nativeSyncTurnPrefixBaseline,
	} {
		if rest, ok := strings.CutPrefix(k, p); ok {
			return rest
		}
	}
	return k
}

func msgTimestampMs(m history.ChatMessage) int64 {
	if m.Timestamp != nil {
		return *m.Timestamp
	}
	return 0
}

func msgTime(m history.ChatMessage) time.Time {
	if m.Timestamp != nil && *m.Timestamp > 0 {
		return time.UnixMilli(*m.Timestamp)
	}
	return time.Now()
}

// extractHookUserPrompt 从 Grok UserPromptSubmit hook 载荷提取用户提示文本（若载荷未带则返回空串）。
func extractHookUserPrompt(payload json.RawMessage) string {
	if len(payload) == 0 {
		return ""
	}
	var p struct {
		Prompt     string `json:"prompt"`
		UserPrompt string `json:"user_prompt"`
		UserCamel  string `json:"userPrompt"`
		Message    string `json:"message"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return ""
	}
	return strings.TrimSpace(cmp.Or(p.Prompt, p.UserPrompt, p.UserCamel, p.Message))
}
