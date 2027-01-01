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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"posse/internal/agent"
	"posse/internal/chatfeed"
	"posse/internal/history"
	"posse/internal/nativechat"
	"posse/internal/store"
)

const (
	nativeSyncFollowerLimit       = 400
	nativeSyncMaxKnownKeys        = 512
	nativeSyncIdleFallbackPeriod  = 15 * time.Second
	nativeSyncGrokMaxLineBytes    = 4 << 20
	nativeSyncTurnPrefixUser      = "u:"
	nativeSyncTurnPrefixAssistant = "a:"
	nativeSyncTurnPrefixPosse     = "p:"
	nativeSyncTurnPrefixBaseline  = "b:"
)

// nativeSyncManager 管理每个存活原生机器人成员的反向同步状态；
// mu 仅保护 entries 字典查找与删改，绝不在持锁期间执行任何磁盘 I/O 或 SQLite 调用。
type nativeSyncManager struct {
	mu      sync.Mutex
	entries map[string]*nativeSyncEntry

	kickMu sync.Mutex
	kicked map[string]bool
}

type nativeSyncEntry struct {
	mu              sync.Mutex
	workerID        string
	agent           string
	sessionID       string
	follower        *chatfeed.Follower
	initialized     bool
	lastActivitySig string
	lastScannedAt   time.Time

	pendingMsgs []history.ChatMessage
	inPosseTurn bool
	knownKeys   map[string]struct{}
	knownOrder  []string

	// Grok 专用游标与 hook 快照序号，严禁读 agent-transcripts/*.jsonl。
	grokLastStopSeq   uint64
	grokLastPromptSeq uint64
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

func (d *Daemon) dropNativeBotSync(memberID string) {
	if memberID == "" {
		return
	}
	d.disc.nativeSync.mu.Lock()
	delete(d.disc.nativeSync.entries, memberID)
	d.disc.nativeSync.mu.Unlock()
}

func (d *Daemon) dropNativeBotSyncByWorker(workerID string) {
	if workerID == "" {
		return
	}
	d.disc.nativeSync.mu.Lock()
	for mid, e := range d.disc.nativeSync.entries {
		// 仅比对创建/上次扫描记录的 workerID；若恰在并发更新中也由下一轮 GC 兜底。
		if e.mu.TryLock() {
			match := e.workerID == workerID
			e.mu.Unlock()
			if match {
				delete(d.disc.nativeSync.entries, mid)
			}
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
	d.disc.nativeSync.mu.Unlock()
}

// recordNativeSyncUserDigest 记录 Posse 通过 startRound/continueRound 注入给原生机器人的用户提示摘要，
// 覆盖后续走向 done / stopped / interrupted 全终态，确保反向同步命中摘要时不双写。
func (d *Daemon) recordNativeSyncUserDigest(memberID, primaryPrompt, altPrompt string, at time.Time) {
	if d.store == nil || memberID == "" {
		return
	}
	dig := store.NativeSyncDigest(primaryPrompt)
	alt := store.NativeSyncDigest(altPrompt)
	if dig == "" && alt == "" {
		return
	}
	if err := d.store.RecordNativeSyncDigest(memberID, store.NativeSyncRoleUser, dig, alt, at); err != nil {
		log.Printf("native sync: record user digest for %s: %v", memberID, err)
	}
}

// initColdNativeSyncBaselineIfEmpty 在原生机器人冷启动全新会话（且磁盘尚无旧 transcript）时立即锚定空基线游标，
// 避免冷启动首轮结束后、用户紧接着在终端直输前尚未经历首拍同步而被误当旧历史基线吞掉。
func (d *Daemon) initColdNativeSyncBaselineIfEmpty(memberID string, s *session) {
	if d.store == nil || memberID == "" || s == nil {
		return
	}
	st := s.Agent()
	sid := strings.TrimSpace(st.SessionID)
	if sid == "" {
		return
	}
	path := strings.TrimSpace(st.TranscriptPath)
	if path != "" {
		if fi, err := os.Stat(path); err == nil && !fi.IsDir() && fi.Size() > 0 {
			return
		}
	}
	_ = d.store.UpdateMemberNativeSyncCursor(memberID, sid, "", 0)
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
	disc, derr := d.store.Discussion(m.Discussion)
	if derr != nil || disc.Status != store.DiscussionActive || !d.isNativeBotSession(disc, m) {
		return
	}
	// 正在执行 Posse 注入轮次时跳过反向同步，待该轮次结算（done/stopped/interrupted）后再统一消费摘要并推进游标。
	if active, aerr := d.store.MemberHasActiveExecution(m.ID); aerr != nil || active {
		return
	}

	curAgent, curSID, curPath := d.resolveNativeSyncTarget(m, s)
	if curAgent == "" || curSID == "" {
		return
	}

	busy := isNativeSyncSessionBusy(s)
	sig := nativeSyncActivitySignature(s, m, curSID, curPath, busy)

	entry := d.getOrCreateNativeSyncEntry(m.ID)
	entry.mu.Lock()
	defer entry.mu.Unlock()

	// 空闲节流：终端状态、输出时间戳、游标均未变化且无未闭合挂起回合时跳过扫盘。
	if !force && entry.initialized && !busy && len(entry.pendingMsgs) == 0 &&
		entry.workerID == s.ID && entry.sessionID == curSID &&
		entry.lastActivitySig == sig && time.Since(entry.lastScannedAt) < nativeSyncIdleFallbackPeriod {
		return
	}
	entry.lastActivitySig = sig
	entry.lastScannedAt = time.Now()
	entry.workerID = s.ID

	if !d.canDispatch() {
		return
	}
	freshMember, ferr := d.store.Member(m.ID)
	if ferr != nil || freshMember.RemovedAt != nil || freshMember.Worker != s.ID {
		return
	}
	m = freshMember

	if curAgent == "grok" {
		d.syncGrokNativeMemberLocked(entry, disc, m, s, curSID, curPath, busy)
		return
	}
	d.syncFollowerNativeMemberLocked(entry, disc, m, s, curAgent, curSID, curPath, busy)
}

func (d *Daemon) resolveNativeSyncTarget(m store.Member, s *session) (agentName, sessionID, transcriptPath string) {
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

func nativeSyncActivitySignature(s *session, m store.Member, sid, path string, busy bool) string {
	st := s.Agent()
	_, _, stopSeq, _ := s.syncStopReplySnapshot()
	_, promptSeq, _ := s.grokPromptSnapshot()
	var b strings.Builder
	b.WriteString(s.ID)
	b.WriteByte('|')
	b.WriteString(sid)
	b.WriteByte('|')
	b.WriteString(path)
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(s.LastOutput().UnixNano(), 10))
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(s.LastInput().UnixNano(), 10))
	b.WriteByte('|')
	b.WriteString(st.Status)
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(st.At.UnixNano(), 10))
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
	b.WriteString(m.NativeSyncSessionID)
	b.WriteByte('|')
	b.WriteString(m.NativeSyncTurnKey)
	b.WriteByte('|')
	b.WriteString(strconv.FormatInt(m.NativeSyncOffset, 10))
	return b.String()
}

// --- Claude / Codex / OpenCode / Antigravity：基于 chatfeed.Follower 的增量反向同步 ---

func (d *Daemon) syncFollowerNativeMemberLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, s *session, curAgent, curSID, curPath string, busy bool) {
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
			if d.commitNativeSyncTurns(disc.Key, m.ID, curSID, "", 0, nil, nil) {
				entry.initialized = true
			}
		}
		return
	case chatfeed.KindNone:
		if needBaseline && entry.follower.Ready() {
			if d.commitNativeSyncTurns(disc.Key, m.ID, curSID, "", res.EndOffset, nil, nil) {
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
		turns := parseSyncTurns(res.Messages, m.ID, curSID)
		if needBaseline {
			d.baselineFollowerTurnsLocked(entry, disc, m, curSID, turns, res.EndOffset)
			return
		}
		entry.pendingMsgs = nil
		startIdx, skipFirstUser, found := d.locateFollowerBoundary(entry, disc.Key, m, turns)
		if !found {
			// 与历史游标及已入库消息均无重叠（文件被彻底替换成全新上下文）：安全重基线，不倒灌历史。
			d.baselineFollowerTurnsLocked(entry, disc, m, curSID, turns, res.EndOffset)
			return
		}
		for i := 0; i < startIdx; i++ {
			entry.addKnownKey(turns[i].userKey)
			entry.addKnownKey(turns[i].asstKey)
		}
		if skipFirstUser && startIdx < len(turns) {
			entry.addKnownKey(turns[startIdx].userKey)
		}
		if startIdx >= len(turns) {
			entry.initialized = true
			if res.EndOffset != m.NativeSyncOffset {
				d.commitNativeSyncTurns(disc.Key, m.ID, curSID, m.NativeSyncTurnKey, res.EndOffset, nil, nil)
			}
			return
		}
		d.processParsedTurnsLocked(entry, disc, m, curSID, turns[startIdx:], skipFirstUser, res.EndOffset, busy)
		entry.initialized = true
		return
	case chatfeed.KindAppended:
		if needBaseline {
			turns := parseSyncTurns(res.Messages, m.ID, curSID)
			d.baselineFollowerTurnsLocked(entry, disc, m, curSID, turns, res.EndOffset)
			return
		}
		d.processFollowerDeltaLocked(entry, disc, m, curSID, res.Messages, res.EndOffset, busy)
		entry.initialized = true
	}
}

type parsedSyncTurn struct {
	userMsg     *history.ChatMessage
	userText    string
	userKey     string
	userTime    time.Time
	userClient  string
	asstMsgs    []history.ChatMessage
	asstReply   string
	asstLastMsg *history.ChatMessage
	asstKey     string
	asstTime    time.Time
	asstClient  string
	terminal    bool
	pendingBG   bool
}

func parseSyncTurns(msgs []history.ChatMessage, memberID, sessionID string) []parsedSyncTurn {
	var turns []parsedSyncTurn
	var cur *parsedSyncTurn
	flush := func() {
		if cur == nil {
			return
		}
		finalizeParsedTurn(cur, memberID, sessionID)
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
			uKey := stableNativeTurnKey(msg.ID, store.NativeSyncRoleUser, msgTimestampMs(msg), text)
			cur = &parsedSyncTurn{
				userMsg:    &mCopy,
				userText:   text,
				userKey:    uKey,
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

func finalizeParsedTurn(t *parsedSyncTurn, memberID, sessionID string) {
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
		t.asstKey = stableNativeTurnKey(last.ID, store.NativeSyncRoleAssistant, msgTimestampMs(*last), t.asstReply)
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

func (d *Daemon) baselineFollowerTurnsLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, curSID string, turns []parsedSyncTurn, endOffset int64) {
	now := time.Now()
	matcher := d.newDigestMatcher(m.ID, now)
	lastKey := ""
	inPosse := false
	for _, t := range turns {
		if t.userKey != "" {
			entry.addKnownKey(t.userKey)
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
			if matcher.match(store.NativeSyncRoleAssistant, t.asstReply) || inPosse {
				lastKey = nativeSyncTurnPrefixPosse + t.asstKey
			} else {
				lastKey = nativeSyncTurnPrefixBaseline + t.asstKey
			}
		}
	}
	entry.pendingMsgs = nil
	entry.inPosseTurn = inPosse && len(turns) > 0 && turns[len(turns)-1].asstKey == ""
	if d.commitNativeSyncTurns(disc.Key, m.ID, curSID, lastKey, endOffset, nil, matcher.consumed) {
		entry.initialized = true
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
			entry.inPosseTurn = false
			return i, true, true
		}
	}
	return 0, false, false
}

func (d *Daemon) processFollowerDeltaLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, curSID string, delta []history.ChatMessage, endOffset int64, busy bool) {
	// 将本拍增量接在未闭合的 pendingMsgs 之后统一按回合拆解，确保跨 Tick 的工具调用前导语与最终答复合为单条回复。
	combined := make([]history.ChatMessage, 0, len(entry.pendingMsgs)+len(delta))
	combined = append(combined, entry.pendingMsgs...)
	combined = append(combined, delta...)
	if len(combined) == 0 {
		return
	}
	entry.pendingMsgs = nil
	turns := parseSyncTurns(combined, m.ID, curSID)
	skipFirstUser := len(turns) > 0 && turns[0].userMsg == nil
	d.processParsedTurnsLocked(entry, disc, m, curSID, turns, skipFirstUser, endOffset, busy)
}

func (d *Daemon) processParsedTurnsLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, curSID string, turns []parsedSyncTurn, skipFirstUser bool, endOffset int64, busy bool) {
	if len(turns) == 0 {
		return
	}
	now := time.Now()
	matcher := d.newDigestMatcher(m.ID, now)

	var toInsert []store.LocalSyncedTurn
	lastKey := m.NativeSyncTurnKey
	lastOff := m.NativeSyncOffset
	cursorChanged := false

	for i, turn := range turns {
		isLast := i == len(turns)-1

		// 1. 处理本回合的 user 消息
		if !(i == 0 && skipFirstUser) && turn.userKey != "" {
			entry.addKnownKey(turn.userKey)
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
		d.commitNativeSyncTurns(disc.Key, m.ID, curSID, lastKey, lastOff, toInsert, matcher.consumed)
	}
}

// --- Grok 专用同步器：消费 chat_history.jsonl 轮次序号与 Stop/UserPromptSubmit hook 快照，严禁读 agent-transcripts/*.jsonl ---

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
}

var (
	grokSyncUserQueryRe  = regexp.MustCompile(`(?s)<user_query>(.*?)</user_query>`)
	grokSyncImageFilesRe = regexp.MustCompile(`(?s)<image_files>.*?</image_files>`)
	grokSyncTimestampRe  = regexp.MustCompile(`^\s*\[?\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}[^\]]*\]?\s*`)
)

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
			return turns, rerr
		}
	}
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
		text := grokSyncCleanUserText(extractGrokJSONContent(rec.Content))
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

func grokSyncCleanUserText(raw string) string {
	if m := grokSyncUserQueryRe.FindStringSubmatch(raw); len(m) == 2 {
		return strings.TrimSpace(m[1])
	}
	cleaned := grokSyncImageFilesRe.ReplaceAllString(raw, "")
	if strings.Contains(cleaned, "<user_info>") || strings.Contains(cleaned, "<rules>") || strings.Contains(cleaned, "<agents_md>") {
		return ""
	}
	cleaned = grokSyncTimestampRe.ReplaceAllString(cleaned, "")
	return strings.TrimSpace(cleaned)
}

func grokStableTurnKey(role string, turn grokHistoryTurn, text string) string {
	norm := store.NormalizeNativeSyncText(text)
	// 若 chat_history.jsonl 携带 prompt_index，以 prompt_index 锚定轮次键，免疫压缩裁剪旧行导致的 ordinal 漂移。
	idxTag := "o:" + strconv.Itoa(turn.Ordinal)
	if turn.HasPromptIndex {
		idxTag = "p:" + strconv.Itoa(turn.PromptIndex)
	}
	sum := sha256.Sum256([]byte("grok\x00" + role + "\x00" + idxTag + "\x00" + norm))
	return "g:" + hex.EncodeToString(sum[:])
}

func (d *Daemon) locateGrokHistoryStart(entry *nativeSyncEntry, discKey string, m store.Member, curSID string, turns []grokHistoryTurn) (startIdx int, skipFirstUser bool, found bool) {
	wantKey := stripTurnKeyPrefix(m.NativeSyncTurnKey)
	if wantKey == "" {
		return 0, false, true
	}
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		if t.AssistantText != "" {
			if aKey := grokStableTurnKey(store.NativeSyncRoleAssistant, t, t.AssistantText); aKey == wantKey {
				return i + 1, false, true
			}
		}
		if uKey := grokStableTurnKey(store.NativeSyncRoleUser, t, t.UserText); uKey == wantKey {
			entry.inPosseTurn = strings.HasPrefix(m.NativeSyncTurnKey, nativeSyncTurnPrefixPosse)
			return i, true, true
		}
	}
	cands := make([]string, 0, len(turns)*2)
	for _, t := range turns {
		uKey := grokStableTurnKey(store.NativeSyncRoleUser, t, t.UserText)
		cands = append(cands, nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleUser, uKey))
		if t.AssistantText != "" {
			aKey := grokStableTurnKey(store.NativeSyncRoleAssistant, t, t.AssistantText)
			cands = append(cands, nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleAssistant, aKey))
		}
	}
	existing, err := d.store.ExistingDiscMessageClientIDs(discKey, cands)
	if err != nil {
		return 0, false, false
	}
	for i := len(turns) - 1; i >= 0; i-- {
		t := turns[i]
		if t.AssistantText != "" {
			aKey := grokStableTurnKey(store.NativeSyncRoleAssistant, t, t.AssistantText)
			if entry.hasKnownKey(aKey) || existing[nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleAssistant, aKey)] {
				return i + 1, false, true
			}
		}
		uKey := grokStableTurnKey(store.NativeSyncRoleUser, t, t.UserText)
		if entry.hasKnownKey(uKey) || existing[nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleUser, uKey)] {
			entry.inPosseTurn = false
			return i, true, true
		}
	}
	return 0, false, false
}

func (d *Daemon) syncGrokNativeMemberLocked(entry *nativeSyncEntry, disc store.Discussion, m store.Member, s *session, curSID, chatHistoryPath string, busy bool) {
	needBaseline := m.NativeSyncSessionID != curSID
	if entry.sessionID != curSID || entry.agent != "grok" {
		entry.agent = "grok"
		entry.sessionID = curSID
		entry.follower = nil
		entry.pendingMsgs = nil
		entry.knownKeys = make(map[string]struct{})
		entry.knownOrder = nil
		entry.initialized = false
		entry.grokLastStopSeq = 0
		entry.grokLastPromptSeq = 0
		if !needBaseline {
			entry.inPosseTurn = strings.HasPrefix(m.NativeSyncTurnKey, nativeSyncTurnPrefixPosse)
			entry.addKnownKey(m.NativeSyncTurnKey)
		} else {
			entry.inPosseTurn = false
		}
	}

	stopReply, stopTrunc, stopSeq, stopAt := s.syncStopReplySnapshot()
	hookPrompt, promptSeq, promptAt := s.grokPromptSnapshot()

	turns, histErr := readGrokChatHistoryTurns(chatHistoryPath)
	hasChatHistory := histErr == nil

	if needBaseline {
		now := time.Now()
		matcher := d.newDigestMatcher(m.ID, now)
		lastKey := ""
		var lastOff int64
		inPosse := false
		if hasChatHistory {
			for _, t := range turns {
				uKey := grokStableTurnKey(store.NativeSyncRoleUser, t, t.UserText)
				entry.addKnownKey(uKey)
				lastOff = int64(t.Ordinal)*2 - 1
				if matcher.match(store.NativeSyncRoleUser, t.UserText) {
					inPosse = true
					lastKey = nativeSyncTurnPrefixPosse + uKey
				} else {
					inPosse = false
					lastKey = nativeSyncTurnPrefixBaseline + uKey
				}
				if t.Terminal && t.AssistantText != "" {
					aKey := grokStableTurnKey(store.NativeSyncRoleAssistant, t, t.AssistantText)
					entry.addKnownKey(aKey)
					lastOff = int64(t.Ordinal) * 2
					if matcher.match(store.NativeSyncRoleAssistant, t.AssistantText) || inPosse {
						lastKey = nativeSyncTurnPrefixPosse + aKey
					} else {
						lastKey = nativeSyncTurnPrefixBaseline + aKey
					}
				}
			}
		} else if stopReply != "" && !stopTrunc {
			// 首次绑定若刚完成冷启动 Posse 轮次，顺手消费其 Stop 快照并记入基线序号防重放。
			if matcher.match(store.NativeSyncRoleAssistant, stopReply) {
				lastKey = nativeSyncTurnPrefixPosse + stableNativeTurnKey("", store.NativeSyncRoleAssistant, stopAt.UnixMilli(), stopReply)
			}
		}
		entry.grokLastStopSeq = stopSeq
		entry.grokLastPromptSeq = promptSeq
		entry.inPosseTurn = inPosse && (!hasChatHistory || (len(turns) > 0 && !turns[len(turns)-1].Terminal))
		if d.commitNativeSyncTurns(disc.Key, m.ID, curSID, lastKey, lastOff, nil, matcher.consumed) {
			entry.initialized = true
		}
		return
	}

	now := time.Now()
	matcher := d.newDigestMatcher(m.ID, now)
	var toInsert []store.LocalSyncedTurn
	lastKey := m.NativeSyncTurnKey
	lastOff := m.NativeSyncOffset
	cursorChanged := false

	if hasChatHistory {
		// 统一按持久化 turnKey 与已入库 client_id 定位续跟边界，天然兼容文件原地重写与压缩裁剪（无论总轮次增减或不变）。
		startIdx, skipFirstUser, found := d.locateGrokHistoryStart(entry, disc.Key, m, curSID, turns)
		if !found {
			// 与已知历史无任何重叠（文件被彻底替换）：重基线不倒灌
			var bKey string
			var bOff int64
			for _, t := range turns {
				uKey := grokStableTurnKey(store.NativeSyncRoleUser, t, t.UserText)
				entry.addKnownKey(uKey)
				bKey = nativeSyncTurnPrefixBaseline + uKey
				bOff = int64(t.Ordinal)*2 - 1
				if t.Terminal && t.AssistantText != "" {
					aKey := grokStableTurnKey(store.NativeSyncRoleAssistant, t, t.AssistantText)
					entry.addKnownKey(aKey)
					bKey = nativeSyncTurnPrefixBaseline + aKey
					bOff = int64(t.Ordinal) * 2
				}
			}
			d.commitNativeSyncTurns(disc.Key, m.ID, curSID, bKey, bOff, nil, nil)
			entry.initialized = true
			return
		}
		for i := 0; i < startIdx; i++ {
			entry.addKnownKey(grokStableTurnKey(store.NativeSyncRoleUser, turns[i], turns[i].UserText))
			if turns[i].AssistantText != "" {
				entry.addKnownKey(grokStableTurnKey(store.NativeSyncRoleAssistant, turns[i], turns[i].AssistantText))
			}
		}
		if skipFirstUser && startIdx < len(turns) {
			entry.addKnownKey(grokStableTurnKey(store.NativeSyncRoleUser, turns[startIdx], turns[startIdx].UserText))
		}
		for i := startIdx; i < len(turns); i++ {
			t := turns[i]
			isLast := i == len(turns)-1
			userSlot := int64(t.Ordinal)*2 - 1
			asstSlot := int64(t.Ordinal) * 2

			if !(i == startIdx && skipFirstUser) {
				uKey := grokStableTurnKey(store.NativeSyncRoleUser, t, t.UserText)
				entry.addKnownKey(uKey)
				if matcher.match(store.NativeSyncRoleUser, t.UserText) {
					entry.inPosseTurn = true
					lastKey = nativeSyncTurnPrefixPosse + uKey
				} else {
					entry.inPosseTurn = false
					toInsert = append(toInsert, store.LocalSyncedTurn{
						Role:      store.NativeSyncRoleUser,
						Body:      t.UserText,
						ClientID:  nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleUser, uKey),
						CreatedAt: now,
					})
					lastKey = nativeSyncTurnPrefixUser + uKey
				}
				lastOff = userSlot
				cursorChanged = true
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
				// chat_history.jsonl 尚未刷出末条助手回复但 Stop hook 已携带完整干净正文，直接消费 Stop 快照并锁定该轮次序号。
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
					aKey := grokStableTurnKey(store.NativeSyncRoleAssistant, t, asstText)
					entry.addKnownKey(aKey)
					lastKey = nativeSyncTurnPrefixPosse + aKey
				}
				lastOff = asstSlot
				cursorChanged = true
				continue
			}
			if asstText == "" {
				continue
			}
			aKey := grokStableTurnKey(store.NativeSyncRoleAssistant, t, asstText)
			entry.addKnownKey(aKey)
			if matcher.match(store.NativeSyncRoleAssistant, asstText) {
				lastKey = nativeSyncTurnPrefixPosse + aKey
				lastOff = asstSlot
				cursorChanged = true
				continue
			}
			toInsert = append(toInsert, store.LocalSyncedTurn{
				Role:      store.NativeSyncRoleAssistant,
				Body:      asstText,
				ClientID:  nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleAssistant, aKey),
				CreatedAt: now,
			})
			lastKey = nativeSyncTurnPrefixAssistant + aKey
			lastOff = asstSlot
			cursorChanged = true
		}
		if stopSeq > entry.grokLastStopSeq {
			entry.grokLastStopSeq = stopSeq
		}
		if promptSeq > entry.grokLastPromptSeq {
			entry.grokLastPromptSeq = promptSeq
		}
	} else {
		// 纯 Grok 2.x 无 chat_history.jsonl 场景：仅消费干净的 UserPromptSubmit / Stop hook 快照，严禁碰 agent-transcripts/*.jsonl。
		if promptSeq > entry.grokLastPromptSeq && hookPrompt != "" {
			entry.grokLastPromptSeq = promptSeq
			uKey := stableNativeTurnKey("", store.NativeSyncRoleUser, promptAt.UnixMilli(), hookPrompt)
			entry.addKnownKey(uKey)
			if matcher.match(store.NativeSyncRoleUser, hookPrompt) {
				entry.inPosseTurn = true
				lastKey = nativeSyncTurnPrefixPosse + uKey
			} else {
				entry.inPosseTurn = false
				toInsert = append(toInsert, store.LocalSyncedTurn{
					Role:      store.NativeSyncRoleUser,
					Body:      hookPrompt,
					ClientID:  nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleUser, uKey),
					CreatedAt: promptAt,
				})
				lastKey = nativeSyncTurnPrefixUser + uKey
			}
			lastOff++
			cursorChanged = true
		}
		if !busy && stopSeq > entry.grokLastStopSeq && stopReply != "" && !stopTrunc {
			entry.grokLastStopSeq = stopSeq
			aKey := stableNativeTurnKey("", store.NativeSyncRoleAssistant, stopAt.UnixMilli(), stopReply)
			entry.addKnownKey(aKey)
			matchedAsst := matcher.match(store.NativeSyncRoleAssistant, stopReply)
			if entry.inPosseTurn || matchedAsst {
				lastKey = nativeSyncTurnPrefixPosse + aKey
				entry.inPosseTurn = false
			} else {
				toInsert = append(toInsert, store.LocalSyncedTurn{
					Role:      store.NativeSyncRoleAssistant,
					Body:      stopReply,
					ClientID:  nativeSyncClientID(m.ID, curSID, store.NativeSyncRoleAssistant, aKey),
					CreatedAt: stopAt,
				})
				lastKey = nativeSyncTurnPrefixAssistant + aKey
			}
			lastOff++
			cursorChanged = true
		}
	}

	if len(toInsert) > 0 || len(matcher.consumed) > 0 || cursorChanged {
		d.commitNativeSyncTurns(disc.Key, m.ID, curSID, lastKey, lastOff, toInsert, matcher.consumed)
	}
	entry.initialized = true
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

// commitNativeSyncTurns 走 withWorkspaceOp 交接边界与 canDispatch 双重守卫，
// 仅调用纯 SQL 的 InsertLocalSyncedTurns（绝不创建 disc_executions、绝不触碰任何飞书外发入口）。
func (d *Daemon) commitNativeSyncTurns(discKey, memberID, sessionID, turnKey string, offset int64, turns []store.LocalSyncedTurn, consume []store.NativeSyncDigestMatch) bool {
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

// stableNativeTurnKey 生成稳定幂等键：具备原生 UUID 的行直接使用；
// 无 UUID 行（如 line-<offset> 或可回退的 antigravity-<step>）按 sha256(role+"\x00"+createdAtMs+"\x00"+normalizedText) 计算，免疫日志重写/压缩。
func stableNativeTurnKey(msgID, role string, createdAtMs int64, text string) string {
	role = strings.ToLower(strings.TrimSpace(role))
	if !isVolatileNativeMsgID(msgID) {
		return "id:" + strings.TrimSpace(msgID)
	}
	norm := store.NormalizeNativeSyncText(text)
	sum := sha256.Sum256([]byte(role + "\x00" + strconv.FormatInt(createdAtMs, 10) + "\x00" + norm))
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
