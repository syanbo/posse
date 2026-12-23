package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
)

// PermRequest 是一条挂起等待用户决策的工具权限请求（兼容 Antigravity PreToolUse 与 Claude PermissionRequest）。
type PermRequest struct {
	ID          string          `json:"id"`
	TerminalID  string          `json:"terminalId"`
	Agent       string          `json:"agent"`
	Tool        string          `json:"tool"`
	Summary     string          `json:"summary"`
	FullCommand string          `json:"fullCommand,omitempty"`
	Workspace   string          `json:"workspace,omitempty"`
	RuleKeys    []string        `json:"-"` // 用于「本会话允许同类」精确匹配（复合命令需每段均命中）
	RuleLabel   string          `json:"ruleLabel,omitempty"`
	Payload     json.RawMessage `json:"-"`
	CreatedAt   time.Time       `json:"createdAt"`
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
	outcome      permOutcome
}

type permOutcome struct {
	behavior string
	source   string
}

const maxResolvedPerms = 200

// permissionHub 在常驻进程内统一协调手机、桌面群聊与飞书的权限审批：任意一端先决定即放行，并通知其余端刷新卡片。
type permissionHub struct {
	mu            sync.Mutex
	waits         map[string]*permWaiter
	resolved      map[string]ResolvedPerm // reqID -> 最近已裁决记录（有界缓存）
	resolvedOrder []string
	sessionRules  map[string]map[string]bool // terminalID -> 已在本会话放行的同类规则键集合
	watcher       PermWatcher
	discWorker    func(terminalID string) bool
	onChange      func()
	rootsFor      func(terminalID string) agent.ScratchRoots // 按终端读取对应飞书机器人的只读白名单配置
	workspaceFor  func(terminalID string) string             // 按终端读取工作目录，供审批卡展示作用域
	timeout       time.Duration                              // 审批挂起时长，默认 3 分钟（测试可覆写）
}

func (h *permissionHub) ClearTerminal(terminalID string) {
	if terminalID == "" {
		return
	}
	h.mu.Lock()
	delete(h.sessionRules, terminalID)
	h.mu.Unlock()
}

// CancelTerminal 清理该终端已缓存的同类放行规则，并立即拒绝并唤醒所有挂起中的审批等待（同步关闭飞书审批卡）。
func (h *permissionHub) CancelTerminal(terminalID string) {
	if terminalID == "" {
		return
	}
	h.mu.Lock()
	delete(h.sessionRules, terminalID)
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

func (h *permissionHub) isSessionAllowed(terminalID string, keys []string) bool {
	if terminalID == "" || len(keys) == 0 {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	rules := h.sessionRules[terminalID]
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
	}
	if allowSession && w.req.TerminalID != "" && len(w.req.RuleKeys) > 0 {
		if h.sessionRules == nil {
			h.sessionRules = map[string]map[string]bool{}
		}
		if h.sessionRules[w.req.TerminalID] == nil {
			h.sessionRules[w.req.TerminalID] = map[string]bool{}
		}
		for _, k := range w.req.RuleKeys {
			h.sessionRules[w.req.TerminalID][k] = true
		}
	}
	h.recordResolvedLocked(w.req, behavior, source, w.isDiscussion)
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

// Decide 由飞书卡片回调或测试提交审批决策（allow | allow_session | deny）。
func (h *permissionHub) Decide(reqID, behavior, source string) bool {
	if behavior != "allow" && behavior != "allow_session" && behavior != "deny" {
		return false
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
	tool, summary, fullCmd, ruleKeys, ruleLabel := parsePermPayloadDetailed(agentName, payload, roots)
	if h.isSessionAllowed(terminalID, ruleKeys) {
		return "allow"
	}
	var buf [12]byte
	_, _ = rand.Read(buf[:])
	req := PermRequest{
		ID:          "perm_" + hex.EncodeToString(buf[:]),
		TerminalID:  terminalID,
		Agent:       agentName,
		Tool:        tool,
		Summary:     summary,
		FullCommand: fullCmd,
		Workspace:   h.workspaceForTerminal(terminalID),
		RuleKeys:    ruleKeys,
		RuleLabel:   ruleLabel,
		Payload:     payload,
		CreatedAt:   time.Now(),
	}

	h.mu.Lock()
	watcher := h.watcher
	isDisc := h.discWorker
	onChange := h.onChange
	h.mu.Unlock()

	isDiscussion := isDisc != nil && isDisc(terminalID)
	watchedByLark := watcher != nil && watcher.WatchPermission(req)
	if !watchedByLark && !isDiscussion {
		if mobileHold != nil {
			return mobileHold(ctx)
		}
		return ""
	}

	base := time.Time{}
	if lastInput != nil {
		base = lastInput()
	}

	ch := make(chan permOutcome, 1)
	w := &permWaiter{req: req, ch: ch, isDiscussion: isDiscussion}
	h.mu.Lock()
	if h.waits == nil {
		h.waits = map[string]*permWaiter{}
	}
	h.waits[req.ID] = w
	h.mu.Unlock()
	if onChange != nil {
		onChange()
	}
	defer func() {
		h.mu.Lock()
		if h.waits[req.ID] == w {
			delete(h.waits, req.ID)
		}
		h.mu.Unlock()
		if onChange != nil {
			onChange()
		}
	}()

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

// parsePermPayloadWithRoots 从 Claude PermissionRequest 或 Antigravity PreToolUse 负载中提取工具名、摘要与本会话同类规则键。
func parsePermPayloadWithRoots(agentName string, payload json.RawMessage, roots agent.ScratchRoots) (tool, summary string, ruleKeys []string, ruleLabel string) {
	tool, summary, _, ruleKeys, ruleLabel = parsePermPayloadDetailed(agentName, payload, roots)
	return
}

func parsePermPayloadDetailed(agentName string, payload json.RawMessage, roots agent.ScratchRoots) (tool, summary, fullCmd string, ruleKeys []string, ruleLabel string) {
	if len(payload) == 0 {
		return "", "", "", nil, ""
	}
	var args map[string]any
	if agentName == "antigravity" {
		var p struct {
			ToolCall struct {
				Name string         `json:"name"`
				Args map[string]any `json:"args"`
			} `json:"toolCall"`
		}
		if json.Unmarshal(payload, &p) == nil && p.ToolCall.Name != "" {
			tool, args = p.ToolCall.Name, p.ToolCall.Args
		}
	}
	if tool == "" {
		var p struct {
			ToolName  string         `json:"tool_name"`
			ToolInput map[string]any `json:"tool_input"`
		}
		if json.Unmarshal(payload, &p) == nil && p.ToolName != "" {
			tool, args = p.ToolName, p.ToolInput
		}
	}
	if tool == "" {
		return "", "", "", nil, ""
	}
	summary = permArgsSummary(args)
	fullCmd = permArgsFull(args)
	ruleKeys, ruleLabel = derivePermRuleWithRoots(tool, args, roots)
	return tool, summary, fullCmd, ruleKeys, ruleLabel
}

func derivePermRuleWithRoots(tool string, args map[string]any, roots agent.ScratchRoots) ([]string, string) {
	switch tool {
	case "run_command", "Bash", "bash":
		cmdLine := ""
		for _, k := range []string{"CommandLine", "command", "cmd"} {
			if v, ok := args[k].(string); ok && strings.TrimSpace(v) != "" {
				cmdLine = strings.TrimSpace(v)
				break
			}
		}
		return deriveCommandRuleKeysWithRoots(cmdLine, roots)
	case "call_mcp_tool":
		srv, _ := args["ServerName"].(string)
		tn, _ := args["ToolName"].(string)
		if srv != "" && tn != "" {
			lbl := srv + "/" + tn
			return []string{"mcp:" + lbl}, lbl
		}
		if tn != "" {
			return []string{"mcp:" + tn}, tn
		}
		return []string{"tool:call_mcp_tool"}, "call_mcp_tool"
	case "write_file", "write_to_file", "Write":
		return []string{"tool:write"}, "write_file"
	case "edit_file", "replace_file_content", "multi_replace_file_content", "Edit":
		return []string{"tool:edit"}, "edit_file"
	default:
		return []string{"tool:" + tool}, tool
	}
}

// noSessionRuleCommands 列出通用解释器/包装命令与高风险排查工具：未通过只读白名单时绝不生成「本会话允许同类」规则键。
var noSessionRuleCommands = map[string]bool{
	"bash": true, "sh": true, "zsh": true, "fish": true,
	"python": true, "python3": true,
	"node": true, "deno": true, "bun": true,
	"ruby": true, "perl": true, "php": true,
	"osascript": true, "eval": true, "sudo": true, "xargs": true,
	"npx": true, "uvx": true, "pipx": true, "env": true, "printenv": true,
	"curl": true, "glab": true, "aliyun": true, "ossutil": true, "tccli": true,
}

func deriveCommandRuleKeysWithRoots(cmdLine string, roots agent.ScratchRoots) ([]string, string) {
	// 与 CLI 共用前序 `cd <安全目录> &&` 上下文过滤已证明安全的只读段，仅对需审批段生成规则键
	segs, ok := agent.NonReadOnlySegmentsWithRoots(cmdLine, roots)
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
		if strings.Contains(fields[0], "=") || strings.Contains(fields[0], "/") {
			return nil, ""
		}
		if noSessionRuleCommands[strings.ToLower(fields[0])] {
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
		var parts []string
		for j := 0; j < len(rest) && len(parts) < 2; j++ {
			a := rest[j]
			if a == "--" {
				break
			}
			if a == "--profile" || a == "--as" || a == "--format" || a == "--jq" || a == "-q" || a == "--output" || a == "--output-dir" || a == "-o" {
				j++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			parts = append(parts, a)
		}
		if len(parts) > 0 {
			return cmd + " " + strings.Join(parts, " ")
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
			return cmd + " " + strings.Join(parts, " ")
		}
		return cmd
	case "git", "go", "npm", "pnpm", "yarn", "docker", "kubectl", "adb":
		for j := 0; j < len(rest); j++ {
			a := rest[j]
			if a == "--" {
				break
			}
			if a == "-C" || a == "--git-dir" || a == "--work-tree" || a == "-c" {
				j++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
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
	for _, key := range []string{"CommandLine", "command", "cmd", "Path", "TargetFile", "file_path", "path", "ToolName", "ServerName", "url", "query"} {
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
	for _, key := range []string{"CommandLine", "command", "cmd", "Path", "TargetFile", "file_path", "path", "url", "query"} {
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
		Behavior string `json:"behavior"` // allow | allow_session | deny
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if p.PermID == "" || (p.Behavior != "allow" && p.Behavior != "allow_session" && p.Behavior != "deny") {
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
