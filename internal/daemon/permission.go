package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

// execPermContext 描述某终端当前活跃执行的不可变身份上下文，用于绑定四元组 allow_round 与按信任域隔离 sessionRules。
type execPermContext struct {
	ExecID       string
	RunGen       int64
	CallerOpenID string
	Trust        string // owner | system | external（空值按 owner 处理）
	OwnerBypass  bool   // 当前所属群是否允许主人触发 ask 角色时免审（开放群默认关闭）
}

type roundRuleKey struct {
	execID       string
	terminalID   string
	runGen       int64
	callerOpenID string
}

type sessionRuleScope struct {
	terminalID string
	trust      string
}

func normalizePermTrust(trust string) string {
	switch strings.ToLower(strings.TrimSpace(trust)) {
	case store.TrustExternal:
		return store.TrustExternal
	case store.TrustSystem:
		return store.TrustSystem
	default:
		return store.TrustOwner
	}
}

// PermRequest 是一条挂起等待用户决策的工具权限请求（兼容 Antigravity PreToolUse 与 Claude PermissionRequest）。
type PermRequest struct {
	ID                 string          `json:"id"`
	TerminalID         string          `json:"terminalId"`
	ExecID             string          `json:"execId,omitempty"`
	RunGen             int64           `json:"-"`
	CallerOpenID       string          `json:"callerOpenId,omitempty"`
	Trust              string          `json:"trust,omitempty"`
	Agent              string          `json:"agent"`
	Tool               string          `json:"tool"`
	Summary            string          `json:"summary"`
	FullCommand        string          `json:"fullCommand,omitempty"`
	Workspace          string          `json:"workspace,omitempty"`
	BlockedSegments    []string        `json:"blockedSegments,omitempty"` // 复合命令中未通过只读白名单的具体命令段
	RuleKeys           []string        `json:"-"`                         // 用于「本会话允许同类」精确匹配（复合命令需每段均命中）
	RuleLabel          string          `json:"ruleLabel,omitempty"`
	AllowRoundEligible bool            `json:"allowRoundEligible,omitempty"` // 仅主人轮次且非高危写命令时允许展示/授予「本轮允许」
	RoundDangerous     bool            `json:"-"`                            // true 表示高危写命令，即便本轮已授权 allow_round 仍须单独审批
	Payload            json.RawMessage `json:"-"`
	CreatedAt          time.Time       `json:"createdAt"`
}

// ResolvedPerm 记录近期已裁决（含超时/取消）的审批回显，供跨端状态同步与前端展示决策来源。
type ResolvedPerm struct {
	ID           string    `json:"id"`
	TerminalID   string    `json:"terminalId"`
	Agent        string    `json:"agent"`
	Tool         string    `json:"tool"`
	Summary      string    `json:"summary"`
	FullCommand  string    `json:"fullCommand,omitempty"`
	Workspace    string    `json:"workspace,omitempty"`
	RuleLabel    string    `json:"ruleLabel,omitempty"`
	Behavior     string    `json:"behavior"` // allow | deny | ""
	Source       string    `json:"source"`   // desktop | desktop:session | mobile | mobile:session | feishu | feishu:session | timeout | cancelled
	CreatedAt    time.Time `json:"createdAt"`
	ResolvedAt   time.Time `json:"resolvedAt"`
	isDiscussion bool      // 记录挂起时是否属于讨论 worker，避免任务结束后丢失讨论域隔离判定
}

// PermWatcher 由飞书网关等外部审批端实现，监听权限挂起与解除。
type PermWatcher interface {
	WatchPermission(req PermRequest) bool
	PermissionResolved(reqID, behavior, source string)
}

type permWaiter struct {
	req          PermRequest
	ch           chan permOutcome
	decided      bool
	isDiscussion bool
	chatOnly     bool
	outcome      permOutcome
}

type permListener struct {
	terminalID string
	ch         chan struct{}
}

type permOutcome struct {
	behavior string
	source   string
}

const maxResolvedPerms = 200

// permissionHub 在常驻进程内统一协调手机、桌面群聊与飞书的权限审批：任意一端先决定即放行，并通知其余端刷新卡片。
type permissionHub struct {
	mu             sync.Mutex
	epoch          int64 // 进程级随机 24 位非零代际号（首次审批变更时生成），防止重启后 rev 归零与旧客户端 since 碰撞
	rev            int64 // 挂起审批集合变更版本号（增删 waiters 时单调递增），用于驱动 discussion.list 增量刷新
	waits          map[string]*permWaiter
	resolved       map[string]ResolvedPerm // reqID -> 最近已裁决记录（有界缓存）
	resolvedOrder  []string
	sessionRules   map[sessionRuleScope]map[string]bool // (terminalID, trust) -> 已在本会话放行的同类规则键集合
	roundRules     map[roundRuleKey]bool                // (execID, terminalID, runGen, callerOpenID) -> 主人本轮放行标记
	chatApprovers  map[string]int                       // terminalID -> 活跃 controlled 桌面对话审批订阅数
	listeners      map[uint64]permListener              // 多订阅者变更广播（不占用飞书 SetWatcher 槽位）
	nextListenerID uint64
	watcher        PermWatcher
	discWorker     func(terminalID string) bool
	onChange       func()
	onHoldState    func(terminalID string, waiting bool, summary string) bool // 挂起/退出挂起时同步终端等待态，返回本次是否实际切换了等待态
	rootsFor       func(terminalID string) agent.ScratchRoots                 // 按终端读取对应飞书机器人的只读白名单配置
	workspaceFor   func(terminalID string) string                             // 按终端读取工作目录，供审批卡展示作用域
	execCtxFor     func(terminalID string) execPermContext                    // 按终端查询当前活跃执行的不可变信任上下文
	timeout        time.Duration                                              // 审批挂起时长，默认 3 分钟（测试可覆写）
}

func (h *permissionHub) notifyLocked(terminalID string) {
	for _, l := range h.listeners {
		if l.terminalID == "" || terminalID == "" || l.terminalID == terminalID {
			select {
			case l.ch <- struct{}{}:
			default:
			}
		}
	}
}

// SubscribeTerminal 订阅指定终端（空串表示全部）的权限挂起/裁决变更通知；
// 返回只读信号通道与幂等注销函数。通知非阻塞触发，不持有锁执行回调。
func (h *permissionHub) SubscribeTerminal(terminalID string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	if h.listeners == nil {
		h.listeners = map[uint64]permListener{}
	}
	h.nextListenerID++
	id := h.nextListenerID
	h.listeners[id] = permListener{terminalID: terminalID, ch: ch}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.listeners, id)
			h.mu.Unlock()
		})
	}
}

// RegisterChatApprover 为 controlled 桌面对话流登记审批端身份；注销时若该终端不再有活跃桌面审批端，
// 立刻释放仅由桌面挂起的审批等待项（交回 TUI 自己弹框），不卡死终端。
func (h *permissionHub) RegisterChatApprover(terminalID string) func() {
	if terminalID == "" {
		return func() {}
	}
	h.mu.Lock()
	if h.chatApprovers == nil {
		h.chatApprovers = map[string]int{}
	}
	h.chatApprovers[terminalID]++
	h.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			h.mu.Lock()
			if n := h.chatApprovers[terminalID]; n > 1 {
				h.chatApprovers[terminalID] = n - 1
				h.mu.Unlock()
				return
			}
			delete(h.chatApprovers, terminalID)
			for _, w := range h.waits {
				if w != nil && w.chatOnly && w.req.TerminalID == terminalID {
					h.resolveLocked(w, "", "desktop_detached", false)
				}
			}
			h.notifyLocked(terminalID)
			h.mu.Unlock()
		})
	}
}

func (h *permissionHub) hasChatApprover(terminalID string) bool {
	if terminalID == "" {
		return false
	}
	h.mu.Lock()
	n := h.chatApprovers[terminalID]
	h.mu.Unlock()
	return n > 0
}

func (h *permissionHub) clearTerminalRulesLocked(terminalID string) {
	for sc := range h.sessionRules {
		if sc.terminalID == terminalID {
			delete(h.sessionRules, sc)
		}
	}
	for rk := range h.roundRules {
		if rk.terminalID == terminalID {
			delete(h.roundRules, rk)
		}
	}
}

func (h *permissionHub) ClearTerminal(terminalID string) {
	if terminalID == "" {
		return
	}
	h.mu.Lock()
	h.clearTerminalRulesLocked(terminalID)
	h.mu.Unlock()
}

// CancelTerminal 清理该终端已缓存的同类与本轮放行规则，并立即拒绝并唤醒所有挂起中的审批等待（同步关闭飞书审批卡）。
func (h *permissionHub) CancelTerminal(terminalID string) {
	if terminalID == "" {
		return
	}
	h.mu.Lock()
	h.clearTerminalRulesLocked(terminalID)
	for _, w := range h.waits {
		if w != nil && w.req.TerminalID == terminalID {
			h.resolveLocked(w, "deny", "cancelled", false)
		}
	}
	h.mu.Unlock()
}

// HasPending 报告该终端当前是否存在尚未裁决的权限审批挂起请求。
func (h *permissionHub) HasPending(terminalID string) bool {
	if terminalID == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, w := range h.waits {
		if w != nil && w.req.TerminalID == terminalID {
			return true
		}
	}
	return false
}

func (h *permissionHub) isSessionAllowed(terminalID, trust string, keys []string) bool {
	if terminalID == "" || len(keys) == 0 {
		return false
	}
	sc := sessionRuleScope{terminalID: terminalID, trust: normalizePermTrust(trust)}
	h.mu.Lock()
	defer h.mu.Unlock()
	rules := h.sessionRules[sc]
	if len(rules) == 0 {
		return false
	}
	for _, k := range keys {
		if !rules[k] {
			return false
		}
	}
	return true
}

func (h *permissionHub) isRoundAllowed(rk roundRuleKey) bool {
	if rk.execID == "" || rk.terminalID == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.roundRules[rk]
}

// TerminalFor 返回挂起审批请求所属的终端 ID（不存在时返回空串）。
func (h *permissionHub) TerminalFor(reqID string) string {
	if reqID == "" {
		return ""
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if w := h.waits[reqID]; w != nil {
		return w.req.TerminalID
	}
	return ""
}

// PendingFor 返回指定终端集合上当前挂起等待裁决的权限请求（按创建时间升序）。
func (h *permissionHub) PendingFor(terminals map[string]bool) []PermRequest {
	if len(terminals) == 0 {
		return nil
	}
	h.mu.Lock()
	var out []PermRequest
	for _, w := range h.waits {
		if w != nil && terminals[w.req.TerminalID] {
			out = append(out, w.req)
		}
	}
	h.mu.Unlock()
	slices.SortFunc(out, func(a, b PermRequest) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}

func (h *permissionHub) bumpRevLocked() {
	if h.epoch == 0 {
		var b [3]byte
		_, _ = rand.Read(b[:])
		e := int64(b[0])<<16 | int64(b[1])<<8 | int64(b[2])
		if e == 0 {
			e = 1
		}
		h.epoch = e
	}
	h.rev++
}

// Rev 返回挂起审批集合的变更版本号，每次审批挂起或退出挂起队列时单调递增。
func (h *permissionHub) Rev() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rev
}

// BumpListRev 推进列表增量游标版本号（供讨论 worker 进入/退出终端等待态时触发 discussion.list 刷新）。
func (h *permissionHub) BumpListRev() {
	h.mu.Lock()
	h.bumpRevLocked()
	h.mu.Unlock()
}

// ListSeq 将持久化讨论序号与进程内审批版本号合成为列表游标：
// 未发生过审批变化（rev==0）时原样返回 dbSeq；发生过审批变化后将进程随机 24 位 epoch 置入高位，
// 既保证同进程内严格单调递增，又避免常驻进程重启/热交接后与旧客户端缓存的 since 碰撞漏刷。
func (h *permissionHub) ListSeq(dbSeq int64) int64 {
	h.mu.Lock()
	rev, epoch := h.rev, h.epoch
	h.mu.Unlock()
	if rev == 0 {
		return dbSeq
	}
	const lowMask = (int64(1) << 28) - 1
	return (epoch << 28) | ((dbSeq + rev) & lowMask)
}

// PendingByTerminal 返回当前各终端挂起等待裁决的审批请求数；无挂起时返回 nil。
func (h *permissionHub) PendingByTerminal() map[string]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.waits) == 0 {
		return nil
	}
	var out map[string]int
	for _, w := range h.waits {
		if w == nil || w.req.TerminalID == "" {
			continue
		}
		if out == nil {
			out = map[string]int{}
		}
		out[w.req.TerminalID]++
	}
	return out
}

// AllPending 返回全部挂起审批请求（可选按 terminalID 过滤，按创建时间升序）。
func (h *permissionHub) AllPending(terminalID string) []PermRequest {
	h.mu.Lock()
	var out []PermRequest
	for _, w := range h.waits {
		if w != nil && (terminalID == "" || w.req.TerminalID == terminalID) {
			out = append(out, w.req)
		}
	}
	h.mu.Unlock()
	slices.SortFunc(out, func(a, b PermRequest) int { return a.CreatedAt.Compare(b.CreatedAt) })
	if out == nil {
		return []PermRequest{}
	}
	return out
}

// AllResolved 返回近期已裁决审批记录（可选按 terminalID 过滤，按裁决时间升序，最多 50 条）。
func (h *permissionHub) AllResolved(terminalID string) []ResolvedPerm {
	h.mu.Lock()
	var out []ResolvedPerm
	for _, r := range h.resolved {
		if terminalID == "" || r.TerminalID == terminalID {
			out = append(out, r)
		}
	}
	h.mu.Unlock()
	slices.SortFunc(out, func(a, b ResolvedPerm) int { return a.ResolvedAt.Compare(b.ResolvedAt) })
	if len(out) > 50 {
		out = out[len(out)-50:]
	}
	if out == nil {
		return []ResolvedPerm{}
	}
	return out
}

func (h *permissionHub) SetDiscussionWatcher(isDisc func(terminalID string) bool, onChange func()) {
	h.mu.Lock()
	h.discWorker = isDisc
	h.onChange = onChange
	h.mu.Unlock()
}

// SetHoldStateWatcher 注册权限挂起/退出挂起时的终端状态同步回调（供 Antigravity 等不自带等待态 hook 的 Agent 驱动通知与推送）。
// waiting=true 返回本次是否由该回调实际切入等待态，仅返回 true 时才在退出挂起时恢复 working，避免误清其他原因的等待态。
func (h *permissionHub) SetHoldStateWatcher(fn func(terminalID string, waiting bool, summary string) bool) {
	h.mu.Lock()
	h.onHoldState = fn
	h.mu.Unlock()
}

func (h *permissionHub) SetWatcher(w PermWatcher) {
	h.mu.Lock()
	h.watcher = w
	h.mu.Unlock()
}

func (h *permissionHub) SetRootsResolver(fn func(terminalID string) agent.ScratchRoots) {
	h.mu.Lock()
	h.rootsFor = fn
	h.mu.Unlock()
}

func (h *permissionHub) SetWorkspaceResolver(fn func(terminalID string) string) {
	h.mu.Lock()
	h.workspaceFor = fn
	h.mu.Unlock()
}

func (h *permissionHub) SetExecContextResolver(fn func(terminalID string) execPermContext) {
	h.mu.Lock()
	h.execCtxFor = fn
	h.mu.Unlock()
}

func (h *permissionHub) execContextForTerminal(terminalID string) execPermContext {
	h.mu.Lock()
	fn := h.execCtxFor
	h.mu.Unlock()
	if fn != nil && terminalID != "" {
		return fn(terminalID)
	}
	return execPermContext{Trust: store.TrustOwner}
}

func (h *permissionHub) workspaceForTerminal(terminalID string) string {
	h.mu.Lock()
	fn := h.workspaceFor
	h.mu.Unlock()
	if fn != nil && terminalID != "" {
		return fn(terminalID)
	}
	return ""
}

func (h *permissionHub) recordResolvedLocked(req PermRequest, behavior, source string, isDiscussion bool) {
	if h.resolved == nil {
		h.resolved = map[string]ResolvedPerm{}
	}
	if _, exists := h.resolved[req.ID]; !exists {
		h.resolvedOrder = append(h.resolvedOrder, req.ID)
	}
	h.resolved[req.ID] = ResolvedPerm{
		ID:           req.ID,
		TerminalID:   req.TerminalID,
		Agent:        req.Agent,
		Tool:         req.Tool,
		Summary:      req.Summary,
		FullCommand:  req.FullCommand,
		Workspace:    req.Workspace,
		RuleLabel:    req.RuleLabel,
		Behavior:     behavior,
		Source:       source,
		CreatedAt:    req.CreatedAt,
		ResolvedAt:   time.Now(),
		isDiscussion: isDiscussion,
	}
	for len(h.resolvedOrder) > maxResolvedPerms {
		evict := h.resolvedOrder[0]
		h.resolvedOrder = h.resolvedOrder[1:]
		delete(h.resolved, evict)
	}
}

// resolveLocked 在持有 h.mu 时对单条审批完成唯一胜出裁决：只有将 decided 从 false 翻为 true 的调用方
// 才能移除挂起记录、按需写入本会话白名单、同步记录终态并唤醒等待者，防止并发落败者污染白名单或丢失回显。
func (h *permissionHub) resolveLocked(w *permWaiter, behavior, source string, allowSession bool) (bool, permOutcome) {
	if w == nil {
		return false, permOutcome{}
	}
	if w.decided {
		return false, w.outcome
	}
	w.decided = true
	w.outcome = permOutcome{behavior: behavior, source: source}
	if h.waits[w.req.ID] == w {
		delete(h.waits, w.req.ID)
		h.bumpRevLocked()
	}
	if allowSession && w.req.TerminalID != "" && len(w.req.RuleKeys) > 0 {
		sc := sessionRuleScope{terminalID: w.req.TerminalID, trust: normalizePermTrust(w.req.Trust)}
		if h.sessionRules == nil {
			h.sessionRules = map[sessionRuleScope]map[string]bool{}
		}
		if h.sessionRules[sc] == nil {
			h.sessionRules[sc] = map[string]bool{}
		}
		for _, k := range w.req.RuleKeys {
			h.sessionRules[sc][k] = true
		}
	}
	h.recordResolvedLocked(w.req, behavior, source, w.isDiscussion)
	h.notifyLocked(w.req.TerminalID)
	select {
	case w.ch <- w.outcome:
	default:
	}
	return true, w.outcome
}

// ResolvedStatus 查询某条审批请求的近期已裁决状态，供跨端重复/过期回调收口终态。
func (h *permissionHub) ResolvedStatus(reqID string) (ResolvedPerm, bool) {
	if reqID == "" {
		return ResolvedPerm{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.resolved[reqID]
	return r, ok
}

// ResolvedFor 返回指定终端集合上的近期已裁决审批（按裁决时间升序，最多保留最近 12 条）。
func (h *permissionHub) ResolvedFor(terminals map[string]bool) []ResolvedPerm {
	if len(terminals) == 0 {
		return nil
	}
	h.mu.Lock()
	var out []ResolvedPerm
	for _, r := range h.resolved {
		if terminals[r.TerminalID] {
			out = append(out, r)
		}
	}
	h.mu.Unlock()
	slices.SortFunc(out, func(a, b ResolvedPerm) int { return a.ResolvedAt.Compare(b.ResolvedAt) })
	if len(out) > 12 {
		out = out[len(out)-12:]
	}
	return out
}

func (h *permissionHub) rootsForTerminal(terminalID string) agent.ScratchRoots {
	h.mu.Lock()
	fn := h.rootsFor
	h.mu.Unlock()
	if fn != nil && terminalID != "" {
		return fn(terminalID)
	}
	return agent.DefaultScratchRoots()
}

func (h *permissionHub) larkTimeout() time.Duration {
	h.mu.Lock()
	t := h.timeout
	h.mu.Unlock()
	if t > 0 {
		return t
	}
	return 3 * time.Minute
}

// Decide 由飞书卡片回调、桌面/手机端或测试提交审批决策（allow | allow_session | allow_round | deny）。
func (h *permissionHub) Decide(reqID, behavior, source string) bool {
	if behavior != "allow" && behavior != "allow_session" && behavior != "allow_round" && behavior != "deny" {
		return false
	}
	if behavior == "allow_round" {
		return h.decideAllowRound(reqID, source)
	}
	outBehavior := behavior
	outSource := source
	allowSession := behavior == "allow_session"
	if allowSession {
		outBehavior = "allow"
		if outSource != "" {
			outSource += ":session"
		} else {
			outSource = "session"
		}
	}
	h.mu.Lock()
	won, _ := h.resolveLocked(h.waits[reqID], outBehavior, outSource, allowSession)
	h.mu.Unlock()
	return won
}

// decideAllowRound 处理「本轮允许」：仅主人轮次、当前执行未切换且非高危请求才写入四元组白名单，
// 并顺带放行同一轮次下已挂起的其他非高危并行审批请求；否则安全降级为单次 allow。
func (h *permissionHub) decideAllowRound(reqID, source string) bool {
	h.mu.Lock()
	w := h.waits[reqID]
	if w == nil {
		h.mu.Unlock()
		return false
	}
	reqSnap := w.req
	watcher := h.watcher
	h.mu.Unlock()

	grantRound := reqSnap.AllowRoundEligible &&
		normalizePermTrust(reqSnap.Trust) == store.TrustOwner &&
		reqSnap.ExecID != "" &&
		reqSnap.TerminalID != "" &&
		!reqSnap.RoundDangerous
	if grantRound {
		// 再次复核终端当前活跃执行是否仍为同一轮次，防止轮次切换后误授下一轮
		cur := h.execContextForTerminal(reqSnap.TerminalID)
		if cur.ExecID != reqSnap.ExecID || cur.RunGen != reqSnap.RunGen || normalizePermTrust(cur.Trust) != store.TrustOwner {
			grantRound = false
		}
	}

	outSource := source
	if grantRound {
		if outSource != "" {
			outSource += ":round"
		} else {
			outSource = "round"
		}
	}

	var siblingResolved []string
	h.mu.Lock()
	curW := h.waits[reqID]
	if curW != w {
		h.mu.Unlock()
		return false
	}
	won, _ := h.resolveLocked(curW, "allow", outSource, false)
	if won && grantRound {
		rk := roundRuleKey{
			execID:       reqSnap.ExecID,
			terminalID:   reqSnap.TerminalID,
			runGen:       reqSnap.RunGen,
			callerOpenID: reqSnap.CallerOpenID,
		}
		if h.roundRules == nil {
			h.roundRules = map[roundRuleKey]bool{}
		}
		// 顺手清理同一终端历史旧轮次的 roundRules，避免长期复用终端 map 无限增长
		for old := range h.roundRules {
			if old.terminalID == rk.terminalID && old.execID != rk.execID {
				delete(h.roundRules, old)
			}
		}
		h.roundRules[rk] = true
		for _, other := range h.waits {
			if other == nil || other.decided || other.req.RoundDangerous {
				continue
			}
			if other.req.ExecID == rk.execID &&
				other.req.TerminalID == rk.terminalID &&
				other.req.RunGen == rk.runGen &&
				other.req.CallerOpenID == rk.callerOpenID &&
				normalizePermTrust(other.req.Trust) == store.TrustOwner {
				if swon, _ := h.resolveLocked(other, "allow", outSource, false); swon {
					siblingResolved = append(siblingResolved, other.req.ID)
				}
			}
		}
	}
	h.mu.Unlock()

	if watcher != nil {
		for _, sid := range siblingResolved {
			watcher.PermissionResolved(sid, "allow", outSource)
		}
	}
	return won
}

// Hold 同时协调飞书审批与手机审批。
// - 若当前终端已经通过「本会话允许同类」记住了该请求的全部规则键，立即返回 allow，不再弹飞书卡片；
// - 当飞书网关认领该终端时，挂起最多 3 分钟，期间手机、飞书卡片按钮或桌面键入任一触发即结束；
// - 飞书未认领时，Claude 回退到原有手机 30 秒挂起逻辑；Antigravity 不挂起直接返回空串。
func (h *permissionHub) Hold(
	ctx context.Context,
	terminalID, agentName string,
	payload json.RawMessage,
	mobileHold func(context.Context) string,
	lastInput func() time.Time,
) string {
	roots := h.rootsForTerminal(terminalID)
	workspace := h.workspaceForTerminal(terminalID)
	tool, summary, fullCmd, blockedSegs, ruleKeys, ruleLabel, toolArgs, baseDir := parsePermPayloadDetailed(agentName, payload, workspace, roots)
	ectx := h.execContextForTerminal(terminalID)
	trust := normalizePermTrust(ectx.Trust)
	if ectx.ExecID != "" {
		// 轮次已切换时顺手清理本终端历史轮次遗留的 roundRules
		h.pruneStaleRoundRules(terminalID, ectx.ExecID)
	}
	roundDangerous := isDangerousForRoundAllow(tool, fullCmd, toolArgs, baseDir, roots)
	// 自用群或显式开启 ownerBypass 的群：主人触发的非高危工具调用免审直通。
	if !roundDangerous && trust == store.TrustOwner && ectx.OwnerBypass {
		return "allow"
	}
	if !roundDangerous && trust == store.TrustOwner && ectx.ExecID != "" {
		rk := roundRuleKey{
			execID:       ectx.ExecID,
			terminalID:   terminalID,
			runGen:       ectx.RunGen,
			callerOpenID: ectx.CallerOpenID,
		}
		if h.isRoundAllowed(rk) {
			return "allow"
		}
	}
	if h.isSessionAllowed(terminalID, trust, ruleKeys) {
		return "allow"
	}
	var buf [12]byte
	_, _ = rand.Read(buf[:])
	req := PermRequest{
		ID:                 "perm_" + hex.EncodeToString(buf[:]),
		TerminalID:         terminalID,
		ExecID:             ectx.ExecID,
		RunGen:             ectx.RunGen,
		CallerOpenID:       ectx.CallerOpenID,
		Trust:              trust,
		Agent:              agentName,
		Tool:               tool,
		Summary:            summary,
		FullCommand:        fullCmd,
		Workspace:          workspace,
		BlockedSegments:    blockedSegs,
		RuleKeys:           ruleKeys,
		RuleLabel:          ruleLabel,
		AllowRoundEligible: trust == store.TrustOwner && ectx.ExecID != "" && !roundDangerous,
		RoundDangerous:     roundDangerous,
		Payload:            payload,
		CreatedAt:          time.Now(),
	}

	h.mu.Lock()
	watcher := h.watcher
	isDisc := h.discWorker
	onChange := h.onChange
	hasChat := h.chatApprovers[terminalID] > 0
	h.mu.Unlock()

	isDiscussion := isDisc != nil && isDisc(terminalID)
	if watcher == nil && !isDiscussion && !hasChat {
		if mobileHold != nil {
			return mobileHold(ctx)
		}
		return ""
	}

	base := time.Time{}
	if lastInput != nil {
		base = lastInput()
	}

	// 先登记等待项，再通知外部审批端（如飞书发卡），防止卡片送达后、发卡命令尚未返回前用户抢先点击被误判超时。
	ch := make(chan permOutcome, 1)
	w := &permWaiter{req: req, ch: ch, isDiscussion: isDiscussion}
	h.mu.Lock()
	if h.waits == nil {
		h.waits = map[string]*permWaiter{}
	}
	h.waits[req.ID] = w
	h.bumpRevLocked()
	onHoldState := h.onHoldState
	h.mu.Unlock()
	registered := true
	notifiedWaiting := false
	defer func() {
		if !registered {
			return
		}
		h.mu.Lock()
		if h.waits[req.ID] == w {
			delete(h.waits, req.ID)
			h.bumpRevLocked()
		}
		h.notifyLocked(terminalID)
		h.mu.Unlock()
		if notifiedWaiting && onHoldState != nil && !h.HasPending(req.TerminalID) {
			onHoldState(req.TerminalID, false, "")
		}
		if onChange != nil {
			onChange()
		}
	}()

	watchedByLark := watcher != nil && watcher.WatchPermission(req)
	h.mu.Lock()
	hasChatNow := h.chatApprovers[terminalID] > 0
	if !watchedByLark && !isDiscussion {
		if hasChatNow {
			w.chatOnly = true
		} else {
			decided := w.decided
			out := w.outcome
			if h.waits[req.ID] == w {
				delete(h.waits, req.ID)
				h.bumpRevLocked()
			}
			h.mu.Unlock()
			registered = false
			if decided {
				return out.behavior
			}
			if mobileHold != nil {
				return mobileHold(ctx)
			}
			return ""
		}
	}
	h.notifyLocked(terminalID)
	h.mu.Unlock()
	if onHoldState != nil {
		notifiedWaiting = onHoldState(req.TerminalID, true, req.Summary)
	}
	if onChange != nil {
		onChange()
	}

	holdCtx, cancel := context.WithTimeout(ctx, h.larkTimeout())
	defer cancel()

	// 若手机也连着同一终端，并行竞态等待，任意一端先批即生效
	if mobileHold != nil {
		go func() {
			if b := mobileHold(holdCtx); b == "allow" || b == "deny" {
				h.Decide(req.ID, b, "mobile")
			}
		}()
	}

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()

	var out permOutcome
	for {
		select {
		case res := <-ch:
			out = res
			goto done
		case <-holdCtx.Done():
			behavior, source := "deny", "timeout"
			if ctx.Err() != nil {
				behavior, source = "", "cancelled"
			} else if w.chatOnly {
				// 仅由桌面对话流监听的普通终端超时未决时交回 TUI 自己弹框，不做静默 deny。
				behavior, source = "", "timeout"
			}
			// 群聊 / 飞书外部审批 3 分钟超时未决时按 fail-closed 返回 deny，避免后台不可见 PTY 回退交互确认框挂死；
			// 若并发已有其他端胜出，则以胜出结果为准，不覆盖已记录终态。
			h.mu.Lock()
			_, out = h.resolveLocked(w, behavior, source, false)
			h.mu.Unlock()
			goto done
		case <-tick.C:
			if lastInput != nil && !lastInput().Equal(base) {
				h.mu.Lock()
				_, out = h.resolveLocked(w, "", "desktop", false)
				h.mu.Unlock()
				goto done
			}
		}
	}
done:
	if watchedByLark {
		watcher.PermissionResolved(req.ID, out.behavior, out.source)
	}
	return out.behavior
}

func parsePermPayloadDetailed(agentName string, payload json.RawMessage, workspace string, roots agent.ScratchRoots) (tool, summary, fullCmd string, blockedSegs []string, ruleKeys []string, ruleLabel string, args map[string]any, baseDir string) {
	if len(payload) == 0 {
		return "", "", "", nil, nil, "", nil, strings.TrimSpace(workspace)
	}
	payloadCwd := ""
	if agentName == "antigravity" {
		var p struct {
			Cwd      string `json:"cwd"`
			ToolCall struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"toolCall"`
		}
		if json.Unmarshal(payload, &p) == nil && p.ToolCall.Name != "" {
			tool, args, payloadCwd = p.ToolCall.Name, p.ToolCall.Args, p.Cwd
		}
	}
	if tool == "" {
		var p struct {
			Cwd               string         `json:"cwd"`
			ToolName          string         `json:"tool_name"`
			ToolNameCamel     string         `json:"toolName"`
			ToolInput         map[string]any `json:"tool_input"`
			ToolInputCamel    map[string]any `json:"toolInput"`
			ResolvedPath      string         `json:"resolvedPath"`
			ResolvedPathSnake string         `json:"resolved_path"`
		}
		if json.Unmarshal(payload, &p) == nil {
			tool = p.ToolName
			if tool == "" {
				tool = p.ToolNameCamel
			}
			args = p.ToolInput
			if len(args) == 0 {
				args = p.ToolInputCamel
			}
			payloadCwd = p.Cwd
			if rp := strings.TrimSpace(p.ResolvedPath); rp != "" {
				args = cloneArgsWithResolvedPath(args, rp)
			} else if rp := strings.TrimSpace(p.ResolvedPathSnake); rp != "" {
				args = cloneArgsWithResolvedPath(args, rp)
			}
		}
	}
	if tool == "" {
		return "", "", "", nil, nil, "", nil, strings.TrimSpace(workspace)
	}
	summary = permArgsSummary(args)
	fullCmd = permArgsFull(args)
	baseDir = permBaseDir(args, payloadCwd, workspace)
	if isShellPermTool(tool) {
		if segs, ok := agent.NonReadOnlySegmentsWithBaseDir(fullCmd, baseDir, roots); ok && len(segs) > 0 {
			for _, seg := range segs {
				if s := strings.TrimSpace(seg); s != "" {
					blockedSegs = append(blockedSegs, s)
				}
			}
		}
	}
	ruleKeys, ruleLabel = derivePermRuleWithRoots(tool, args, baseDir, roots)
	return tool, summary, fullCmd, blockedSegs, ruleKeys, ruleLabel, args, baseDir
}

func cloneArgsWithResolvedPath(args map[string]any, resolvedPath string) map[string]any {
	out := make(map[string]any, len(args)+1)
	for k, v := range args {
		out[k] = v
	}
	out["resolvedPath"] = resolvedPath
	return out
}

func isShellPermTool(tool string) bool {
	switch tool {
	case "run_command", "run_terminal_command", "Shell", "Bash", "bash", "Monitor", "monitor":
		return true
	}
	return false
}

// permBaseDir 解析工具调用的实际工作目录，避免常驻进程自身 cwd（~/.posse）污染只读段与敏感路径判定。
func permBaseDir(args map[string]any, payloadCwd, workspace string) string {
	ws := strings.TrimSpace(payloadCwd)
	if ws == "" {
		ws = strings.TrimSpace(workspace)
	}
	if norm, ok := agent.NormalizeLocalPath(ws); ok {
		ws = norm
	}
	for _, key := range []string{"cwd", "Cwd", "working_directory", "workingDirectory", "workdir"} {
		if v, ok := args[key].(string); ok {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if norm, nok := agent.NormalizeLocalPath(v); nok {
				v = norm
			}
			if filepath.IsAbs(v) || ws == "" {
				return v
			}
			return filepath.Clean(filepath.Join(ws, v))
		}
	}
	return ws
}

func (h *permissionHub) pruneStaleRoundRules(terminalID, activeExecID string) {
	if terminalID == "" || activeExecID == "" {
		return
	}
	h.mu.Lock()
	for rk := range h.roundRules {
		if rk.terminalID == terminalID && rk.execID != activeExecID {
			delete(h.roundRules, rk)
		}
	}
	h.mu.Unlock()
}

// roundDangerousCommands 列出即便授予「本轮允许（allow_round）」或开启 ownerBypass 也绝不豁免的
// 破坏性/提权/远程命令及通用解释器/包装命令（与 noSessionRuleCommands 对齐，防通过 env/command/bash/python 绕过）。
var roundDangerousCommands = map[string]bool{
	"rm": true, "mv": true, "cp": true,
	"ssh": true, "scp": true, "rsync": true,
	"chmod": true, "chown": true, "dd": true,
	"kill": true, "killall": true, "pkill": true, "launchctl": true,
	"sudo": true, "eval": true, "osascript": true,
	"sh": true, "bash": true, "zsh": true, "fish": true,
	"python": true, "python3": true,
	"node": true, "deno": true, "bun": true,
	"ruby": true, "perl": true, "php": true,
	"env": true, "xargs": true, "curl": true,
	"command": true, "builtin": true, "exec": true, "nohup": true, "timeout": true, "nice": true,
	"npx": true, "uvx": true, "pipx": true,
}

func isDangerousGitSubcommand(fields []string) bool {
	sub := firstSubcommandSkippingFlags(fields[1:], true)
	switch strings.ToLower(sub) {
	case "push", "reset", "clean", "remote", "config":
		return true
	}
	return false
}

func isDangerousFindCommand(fields []string) bool {
	for _, a := range fields[1:] {
		switch strings.ToLower(a) {
		case "-delete", "-exec", "-execdir", "-ok", "-okdir":
			return true
		}
	}
	return false
}

func firstSubcommandSkippingFlags(rest []string, skipGitValueFlags bool) string {
	for j := 0; j < len(rest); j++ {
		a := rest[j]
		if a == "--" {
			break
		}
		if skipGitValueFlags && (a == "-C" || a == "--git-dir" || a == "--work-tree" || a == "-c" || a == "--namespace" || a == "--super-prefix") {
			j++
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a
	}
	return ""
}

func isWriteOrEditTool(tool string) bool {
	switch tool {
	case "write_file", "write_to_file", "Write", "write",
		"edit_file", "replace_file_content", "multi_replace_file_content",
		"Edit", "MultiEdit", "NotebookEdit",
		"search_replace", "hashline_edit", "apply_patch", "ApplyPatch", "StrReplace", "EditNotebook",
		"Delete", "delete_file",
		"FetchMcpResource", "GenerateImage", "ImageEdit", "ImageToVideo":
		return true
	}
	return false
}

func isSensitiveWriteTarget(raw, workspace string, roots agent.ScratchRoots) bool {
	norm, ok := agent.NormalizeLocalPath(raw)
	if !ok {
		return true
	}
	s := strings.TrimSpace(norm)
	if s == "" {
		return false
	}
	if agent.IsSensitiveReadPathInDir(s, workspace, roots) {
		return true
	}
	home, _ := os.UserHomeDir()
	p := s
	if strings.HasPrefix(p, "~/") && home != "" {
		p = filepath.Join(home, strings.TrimPrefix(p, "~/"))
	} else if !filepath.IsAbs(p) && workspace != "" {
		p = filepath.Join(workspace, p)
	}
	clean := filepath.ToSlash(filepath.Clean(p))
	lower := strings.ToLower(clean)
	// 拦截 .git/hooks 与 .git/config 写入，防止通过写入 git hook 提权执行任意命令
	if strings.Contains(lower, "/.git/hooks/") || strings.HasSuffix(lower, "/.git/hooks") ||
		strings.HasSuffix(lower, "/.git/config") || lower == ".git/config" || strings.HasPrefix(lower, ".git/hooks/") {
		return true
	}
	// 拦截用户主目录下任意点文件/点目录写入（如 ~/.zshrc、~/.bashrc、~/.gitconfig、~/.posse/{bots,schedules}/ 等，显式讨论笔记目录除外）
	if home != "" {
		homeSlash := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(home)), "/")
		if strings.HasPrefix(lower, strings.ToLower(homeSlash)+"/") {
			rel := clean[len(homeSlash)+1:]
			if strings.HasPrefix(rel, ".") && !agent.IsSafeDiscussionWritePath(p, roots) {
				return true
			}
		}
	}
	// 同步拦截自定义 POSSE_HOME（非 $HOME/.posse）下的 bots/schedules 随包资产与档案目录写入
	if posseHome := strings.TrimSpace(os.Getenv("POSSE_HOME")); posseHome != "" {
		phSlash := strings.TrimSuffix(filepath.ToSlash(filepath.Clean(posseHome)), "/")
		phLower := strings.ToLower(phSlash)
		if strings.HasPrefix(lower, phLower+"/bots/") || lower == phLower+"/bots" ||
			strings.HasPrefix(lower, phLower+"/schedules/") || lower == phLower+"/schedules" {
			return true
		}
	}
	return false
}

func hasDangerousWriteArgs(tool string, args map[string]any, workspace string, roots agent.ScratchRoots) bool {
	if !isWriteOrEditTool(tool) || len(args) == 0 {
		return false
	}
	if tool == "apply_patch" || tool == "ApplyPatch" {
		var targets []string
		for _, k := range []string{"patch", "input", "content", "diff"} {
			if raw, ok := args[k].(string); ok && strings.TrimSpace(raw) != "" {
				targets = append(targets, agent.ExtractApplyPatchTargets(raw)...)
			}
		}
		if len(targets) == 0 {
			return true
		}
		for _, tgt := range targets {
			if isSensitiveWriteTarget(tgt, workspace, roots) {
				return true
			}
		}
		return false
	}
	for _, k := range []string{
		"resolvedPath", "Path", "TargetFile", "AbsolutePath", "file_path", "path",
		"target_file", "target_notebook", "notebook_path", "File", "file",
		"downloadPath", "download_path", "output_path", "outputPath", "save_path", "savePath", "destination",
	} {
		if v, ok := args[k].(string); ok && isSensitiveWriteTarget(v, workspace, roots) {
			return true
		}
	}
	return false
}

func hasDangerousReadArgs(tool string, args map[string]any, baseDir string, roots agent.ScratchRoots) bool {
	if isShellPermTool(tool) || isWriteOrEditTool(tool) || len(args) == 0 {
		return false
	}
	for _, k := range []string{
		"resolvedPath", "Path", "AbsolutePath", "file_path", "path",
		"File", "file", "DirectoryPath", "SearchPath", "dir", "directory", "target",
	} {
		if v, ok := args[k].(string); ok && agent.IsSensitiveRoundPathInDir(v, baseDir, roots) {
			return true
		}
	}
	return false
}

func isDangerousForRoundAllow(tool, fullCmd string, args map[string]any, workspace string, roots agent.ScratchRoots) bool {
	if tool == "Delete" || tool == "delete_file" || tool == "apply_patch" || tool == "ApplyPatch" {
		return true
	}
	baseDir := permBaseDir(args, "", workspace)
	if hasDangerousWriteArgs(tool, args, workspace, roots) || hasDangerousReadArgs(tool, args, baseDir, roots) {
		return true
	}
	if !isShellPermTool(tool) {
		return false
	}
	segs, ok := agent.NonReadOnlySegmentsWithBaseDir(fullCmd, baseDir, roots)
	if !ok || agent.CommandTouchesSensitiveRoundPath(fullCmd, baseDir, roots) {
		return true
	}
	for _, seg := range segs {
		fields, hasRedir, pok := agent.ParseSegmentForRuleKey(seg)
		if !pok || len(fields) == 0 || hasRedir {
			return true
		}
		if len(fields) >= 2 && fields[0] == "LARK_CLI_NO_PROXY_WARN=1" && fields[1] == "lark-cli" {
			fields = fields[1:]
		}
		// 任意其他前置环境变量赋值可能改变命令执行语义（如 HTTP_PROXY/LD_PRELOAD/FOO=1 rm），一律按高危拒绝免审。
		if strings.Contains(fields[0], "=") {
			return true
		}
		if agent.HasUnsafeRuleOutputFlag(fields) {
			return true
		}
		cmd := strings.ToLower(fields[0])
		if idx := strings.LastIndex(cmd, "/"); idx >= 0 {
			cmd = cmd[idx+1:]
		}
		if roundDangerousCommands[cmd] {
			return true
		}
		switch cmd {
		case "git":
			if isDangerousGitSubcommand(fields) {
				return true
			}
		case "find":
			if isDangerousFindCommand(fields) {
				return true
			}
		case "posse":
			// 规范形态的 posse sandbox exec 已由只读白名单提前过滤；落到此处的非规范 posse sandbox 调用视为高危，禁止 allow_round/ownerBypass 放行。
			if strings.EqualFold(firstSubcommandSkippingFlags(fields[1:], false), "sandbox") {
				return true
			}
		case "lark-cli":
			if slices.Contains(fields[1:], "--") {
				// pflag 允许带值旗标吞噬 "--"，保守按高危拒绝本轮放行。
				return true
			}
			var pos []string
			for j := 1; j < len(fields) && len(pos) < 2; j++ {
				a := fields[j]
				if a == "--profile" || a == "--as" || a == "--format" || a == "--jq" || a == "-q" || a == "--output" || a == "--output-dir" || a == "-o" {
					j++
					continue
				}
				if strings.HasPrefix(a, "-") {
					continue
				}
				pos = append(pos, a)
			}
			if len(pos) >= 2 {
				sub := strings.ToLower(pos[1])
				for _, bad := range []string{"send", "reply", "delete", "remove"} {
					if strings.Contains(sub, bad) {
						return true
					}
				}
			}
		}
	}
	return false
}

func derivePermRuleWithRoots(tool string, args map[string]any, workspace string, roots agent.ScratchRoots) ([]string, string) {
	if hasDangerousWriteArgs(tool, args, workspace, roots) {
		return nil, ""
	}
	switch tool {
	case "run_command", "run_terminal_command", "Shell", "Bash", "bash", "Monitor", "monitor":
		cmdLine := ""
		for _, k := range []string{"CommandLine", "command", "cmd"} {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				cmdLine = strings.TrimSpace(v)
				break
			}
		}
		return deriveCommandRuleKeysWithBaseDir(cmdLine, permBaseDir(args, "", workspace), roots)
	case "call_mcp_tool", "MCPTool", "CallMcpTool":
		srv, _ := args["ServerName"].(string)
		if srv == "" {
			srv, _ = args["serverName"].(string)
		}
		if srv == "" {
			srv, _ = args["server_name"].(string)
		}
		if srv == "" {
			srv, _ = args["server"].(string)
		}
		tn, _ := args["ToolName"].(string)
		if tn == "" {
			tn, _ = args["toolName"].(string)
		}
		if tn == "" {
			tn, _ = args["tool_name"].(string)
		}
		if tn == "" {
			tn, _ = args["tool"].(string)
		}
		if srv != "" && tn != "" {
			lbl := srv + "/" + tn
			return []string{"mcp:" + lbl}, lbl
		}
		if tn != "" {
			return []string{"mcp:" + tn}, tn
		}
		return []string{"tool:" + tool}, tool
	case "write_file", "write_to_file", "Write", "write":
		return []string{"tool:write"}, "write_file"
	case "edit_file", "replace_file_content", "multi_replace_file_content", "Edit", "MultiEdit", "NotebookEdit",
		"search_replace", "hashline_edit", "StrReplace", "EditNotebook":
		return []string{"tool:edit"}, "edit_file"
	case "Delete", "delete_file", "apply_patch", "ApplyPatch":
		// 删除与整段补丁工具（可能含 Delete/Move）不生成「本会话允许同类」规则，强制单次审批。
		return nil, ""
	default:
		return []string{"tool:" + tool}, tool
	}
}

// noSessionRuleCommands 列出通用解释器/包装命令、高风险排查工具与破坏性系统/远程命令：
// 未通过只读白名单时绝不生成「本会话允许同类」规则键，强制单次审批。
var noSessionRuleCommands = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "fish": true,
	"python": true, "python3": true,
	"node": true, "deno": true, "bun": true,
	"ruby": true, "perl": true, "php": true,
	"osascript": true, "eval": true, "sudo": true, "xargs": true,
	"npx": true, "uvx": true, "pipx": true, "env": true, "printenv": true,
	"curl": true, "glab": true, "aliyun": true, "ossutil": true, "tccli": true,
	"rm": true, "mv": true, "cp": true,
	"ssh": true, "scp": true, "rsync": true,
	"chmod": true, "chown": true, "dd": true,
	"kill": true, "killall": true, "pkill": true, "launchctl": true,
	"command": true, "builtin": true, "exec": true, "nohup": true, "timeout": true, "nice": true,
}

func deriveCommandRuleKeysWithRoots(cmdLine string, roots agent.ScratchRoots) ([]string, string) {
	return deriveCommandRuleKeysWithBaseDir(cmdLine, "", roots)
}

func deriveCommandRuleKeysWithBaseDir(cmdLine, baseDir string, roots agent.ScratchRoots) ([]string, string) {
	// 与 CLI 共用前序 `cd <安全目录> &&` 上下文过滤已证明安全的只读段，仅对需审批段生成规则键
	segs, ok := agent.NonReadOnlySegmentsWithBaseDir(cmdLine, baseDir, roots)
	if !ok || len(segs) == 0 {
		return nil, ""
	}
	var keys []string
	var labels []string
	seen := map[string]bool{}
	for _, seg := range segs {
		// 需审批的段若无法可靠解析、带有任意重定向、包含前置环境变量赋值、程序以带 / 的路径给出、
		// 属于通用解释器/包装命令，或指向非临时输出目的地，整条命令不生成同类规则键，只能单次审批。
		fields, hasRedir, ok := agent.ParseSegmentForRuleKey(seg)
		if !ok || len(fields) == 0 || hasRedir {
			return nil, ""
		}
		// 仅剥离 lark-cli 无害代理告警抑制前缀，避免本会话允许同类失效
		if len(fields) >= 2 && fields[0] == "LARK_CLI_NO_PROXY_WARN=1" && fields[1] == "lark-cli" {
			fields = fields[1:]
		}
		if strings.Contains(fields[0], "=") || strings.Contains(fields[0], "/") {
			return nil, ""
		}
		if noSessionRuleCommands[strings.ToLower(fields[0])] {
			return nil, ""
		}
		if strings.EqualFold(fields[0], "find") && isDangerousFindCommand(fields) {
			return nil, ""
		}
		if agent.HasUnsafeRuleOutputFlag(fields) {
			return nil, ""
		}
		lbl := commandSegmentLabelArgs(fields)
		if lbl == "" {
			return nil, ""
		}
		k := "cmd:" + lbl
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
			labels = append(labels, lbl)
		}
	}
	if len(keys) == 0 {
		return nil, ""
	}
	return keys, strings.Join(labels, " + ")
}

func commandSegmentLabelArgs(fields []string) string {
	if len(fields) == 0 || strings.Contains(fields[0], "/") {
		return ""
	}
	cmd := fields[0]
	rest := fields[1:]
	switch cmd {
	case "lark-cli":
		if slices.Contains(rest, "--") {
			return ""
		}
		var parts []string
		for j := 0; j < len(rest) && len(parts) < 2; j++ {
			a := rest[j]
			if a == "--profile" || a == "--as" || a == "--format" || a == "--jq" || a == "-q" || a == "--output" || a == "--output-dir" || a == "-o" {
				j++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			parts = append(parts, a)
		}
		// 外发消息或删除类 lark-cli 命令禁止生成会话级同类放行规则
		if len(parts) >= 2 {
			sub := strings.ToLower(parts[1])
			for _, bad := range []string{"send", "reply", "delete", "remove"} {
				if strings.Contains(sub, bad) {
					return ""
				}
			}
			return cmd + " " + strings.Join(parts, " ")
		}
		if len(parts) > 0 {
			return cmd + " " + parts[0]
		}
		return cmd
	case "posse":
		var parts []string
		for j := 0; j < len(rest) && len(parts) < 2; j++ {
			a := rest[j]
			if a == "--" {
				break
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			parts = append(parts, a)
		}
		if len(parts) > 0 {
			// 禁止为 posse sandbox 生成会话级同类规则键，防止将来扩展沙箱档位时被粗放行
			if strings.EqualFold(parts[0], "sandbox") {
				return ""
			}
			return cmd + " " + strings.Join(parts, " ")
		}
		return cmd
	case "git", "go", "npm", "pnpm", "yarn", "docker", "kubectl", "adb":
		for j := 0; j < len(rest); j++ {
			a := rest[j]
			if a == "--" {
				break
			}
			if a == "-C" || a == "--git-dir" || a == "--work-tree" || a == "-c" || a == "--namespace" || a == "--super-prefix" {
				j++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			if cmd == "git" {
				switch strings.ToLower(a) {
				case "push", "reset", "clean", "checkout", "rebase", "remote", "config":
					return ""
				}
			}
			return cmd + " " + a
		}
		return cmd
	default:
		return cmd
	}
}

func permArgsSummary(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	for _, key := range []string{"CommandLine", "command", "cmd", "resolvedPath", "Path", "TargetFile", "file_path", "path", "target_file", "target_notebook", "file", "downloadPath", "download_path", "output_path", "outputPath", "patch", "input", "ToolName", "ServerName", "url", "query"} {
		if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
			s := strings.Join(strings.Fields(strings.TrimSpace(v)), " ")
			if key == "ToolName" {
				if srv, ok := args["ServerName"].(string); ok && srv != "" {
					s = srv + " / " + s
				}
			}
			r := []rune(s)
			if len(r) > 600 {
				return string(r[:599]) + "…"
			}
			return s
		}
	}
	b, _ := json.Marshal(args)
	s := strings.TrimSpace(string(b))
	r := []rune(s)
	if len(r) > 600 {
		return string(r[:599]) + "…"
	}
	return s
}

// permArgsFull 提取未压扁的完整命令或工具参数，供审批卡展开审查（上限 8192 字符）。
func permArgsFull(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	const maxFull = 8192
	for _, key := range []string{"CommandLine", "command", "cmd", "resolvedPath", "Path", "TargetFile", "file_path", "path", "target_file", "target_notebook", "file", "downloadPath", "download_path", "output_path", "outputPath", "patch", "input", "url", "query"} {
		if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
			s := strings.TrimSpace(v)
			r := []rune(s)
			if len(r) > maxFull {
				return string(r[:maxFull-1]) + "…"
			}
			return s
		}
	}
	b, _ := json.MarshalIndent(args, "", "  ")
	s := strings.TrimSpace(string(b))
	r := []rune(s)
	if len(r) > maxFull {
		return string(r[:maxFull-1]) + "…"
	}
	return s
}

func (d *Daemon) permissionList(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Terminal string `json:"terminal,omitempty"`
		Resolved bool   `json:"resolved,omitempty"`
	}
	if len(raw) > 0 {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	tid := strings.TrimSpace(p.Terminal)
	res := map[string]any{
		"pending": d.perms.AllPending(tid),
	}
	if p.Resolved {
		res["resolved"] = d.perms.AllResolved(tid)
	}
	return res, nil
}

// permissionDecide 供本机人工裁决任意挂起工具权限请求；严格拒绝托管终端子进程与 task worker。
func (d *Daemon) permissionDecide(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "permission.decide"); err != nil {
		return nil, err
	}
	if err := d.userOnly(raw); err != nil {
		return nil, err
	}
	var p struct {
		PermID   string `json:"permId"`
		Behavior string `json:"behavior"` // allow | allow_session | allow_round | deny
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.PermID == "" || (p.Behavior != "allow" && p.Behavior != "allow_session" && p.Behavior != "allow_round" && p.Behavior != "deny") {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid permission decision")
	}
	ok := d.perms.Decide(p.PermID, p.Behavior, "desktop")
	if ok {
		d.taskNotify()
		d.emitEvent("permission", "updated", p.PermID, 0)
	}
	res := map[string]any{"decided": ok}
	if !ok {
		if prev, exists := d.perms.ResolvedStatus(p.PermID); exists {
			res["resolved"] = prev
		}
	}
	return res, nil
}
