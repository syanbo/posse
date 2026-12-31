package agent

import (
	"cmp"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"posse/internal/term"
)

// 状态取值。exited 指 agent 本身退出，终端里的 shell 仍在。
const (
	StatusStarting = "starting"
	StatusWorking  = "working"
	StatusWaiting  = "waiting"
	StatusIdle     = "idle"
	StatusExited   = "exited"
)

// hookPayload 是 Claude Code、Codex、Grok hooks 输入里 posse 用到的字段（兼容 Grok 同时附带的 camelCase 字段）。
type hookPayload struct {
	SessionID                 string          `json:"session_id"`
	SessionIDCamel            string          `json:"sessionId"`
	TranscriptPath            string          `json:"transcript_path"`
	TranscriptPathCamel       string          `json:"transcriptPath"`
	AgentID                   string          `json:"agent_id"`
	SubagentID                string          `json:"subagent_id"`
	SubagentIDCamel           string          `json:"subagentId"`
	SubagentType              string          `json:"subagent_type"`
	SubagentTypeCamel         string          `json:"subagentType"`
	IsInterrupt               bool            `json:"is_interrupt"` // 工具失败是因为用户中断了这一轮
	IsInterruptCamel          bool            `json:"isInterrupt"`
	Source                    string          `json:"source"`
	Reason                    string          `json:"reason"`
	Trigger                   string          `json:"trigger"`
	ToolName                  string          `json:"tool_name"`
	ToolNameCamel             string          `json:"toolName"`
	ToolInput                 json.RawMessage `json:"tool_input"`
	ToolInputCamel            json.RawMessage `json:"toolInput"`
	NotificationType          string          `json:"notification_type"`
	NotificationCamel         string          `json:"notificationType"`
	Message                   string          `json:"message"`
	LastMessage               string          `json:"last_assistant_message"`
	LastMessageCamel          string          `json:"lastAssistantMessage"`
	LastMessageTruncated      bool            `json:"last_assistant_message_truncated"`
	LastMessageTruncatedCamel bool            `json:"lastAssistantMessageTruncated"`
	Error                     string          `json:"error"`
	ErrorDetails              string          `json:"error_details"`
	ErrorDetailsCamel         string          `json:"errorDetails"`
	// BackgroundTasks 是 Claude/Grok 的 Stop 带的、这一轮结束时还在跑的后台任务
	BackgroundTasks      []BackgroundTask `json:"background_tasks"`
	BackgroundTasksCamel []BackgroundTask `json:"backgroundTasks"`
	// SessionCrons 是 Claude/Grok 的 Stop 带的当前会话活跃定时任务列表
	SessionCrons      []json.RawMessage `json:"session_crons"`
	SessionCronsCamel []json.RawMessage `json:"sessionCrons"`
}

func (p hookPayload) sessionID() string      { return cmp.Or(p.SessionID, p.SessionIDCamel) }
func (p hookPayload) transcriptPath() string { return cmp.Or(p.TranscriptPath, p.TranscriptPathCamel) }
func (p hookPayload) subagentID() string     { return cmp.Or(p.AgentID, p.SubagentID, p.SubagentIDCamel) }
func (p hookPayload) isSubagent() bool {
	return p.subagentID() != "" || p.SubagentType != "" || p.SubagentTypeCamel != ""
}
func (p hookPayload) isInterrupt() bool { return p.IsInterrupt || p.IsInterruptCamel }
func (p hookPayload) toolName() string  { return cmp.Or(p.ToolName, p.ToolNameCamel) }
func (p hookPayload) toolInput() json.RawMessage {
	if len(p.ToolInput) > 0 {
		return p.ToolInput
	}
	return p.ToolInputCamel
}
func (p hookPayload) notificationType() string {
	return cmp.Or(p.NotificationType, p.NotificationCamel)
}
func (p hookPayload) lastMessage() string { return cmp.Or(p.LastMessage, p.LastMessageCamel) }
func (p hookPayload) lastMessageTruncated() bool {
	return p.LastMessageTruncated || p.LastMessageTruncatedCamel
}
func (p hookPayload) errorMessage() string {
	return cmp.Or(p.ErrorDetails, p.ErrorDetailsCamel, p.Error)
}
func (p hookPayload) backgroundTasks() []BackgroundTask {
	if p.BackgroundTasks != nil {
		return p.BackgroundTasks
	}
	return p.BackgroundTasksCamel
}
func (p hookPayload) sessionCrons() []json.RawMessage {
	if p.SessionCrons != nil {
		return p.SessionCrons
	}
	return p.SessionCronsCamel
}

// BackgroundTask 描述 Claude/Grok hook 载荷中附带的单条后台任务或会话定时任务快照。
type BackgroundTask struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Status      string `json:"status"`
	Command     string `json:"command,omitempty"`
	Description string `json:"description,omitempty"`
}

// ExtractBackgroundTasks 从 Claude/Grok 的 Stop/StopFailure/StopCancelled 载荷中提取后台任务与会话定时任务快照。
// 仅在载荷明确携带任务快照时返回 hasSnapshot=true；缺少任务字段的 StopFailure/StopCancelled 返回 false，调用方应保留既有快照。
func ExtractBackgroundTasks(agentName, event string, payload json.RawMessage) ([]BackgroundTask, bool) {
	if (agentName != "claude" && agentName != "grok") || (event != "Stop" && event != "StopFailure" && event != "StopCancelled") || len(payload) == 0 {
		return nil, false
	}
	var p hookPayload
	if json.Unmarshal(payload, &p) != nil || p.isSubagent() || (event == "Stop" && isTeardownStop(p)) {
		return nil, false
	}
	if (event == "StopFailure" || event == "StopCancelled") && p.backgroundTasks() == nil && p.sessionCrons() == nil {
		return nil, false
	}
	out := make([]BackgroundTask, 0, len(p.backgroundTasks())+len(p.sessionCrons()))
	for _, t := range p.backgroundTasks() {
		id := strings.TrimSpace(t.ID)
		if id == "" {
			continue
		}
		typ := strings.ToLower(strings.TrimSpace(t.Type))
		if typ == "" {
			typ = "shell"
		}
		st := strings.ToLower(strings.TrimSpace(t.Status))
		if st == "" {
			st = "running"
		}
		out = append(out, BackgroundTask{
			ID:          id,
			Type:        typ,
			Status:      st,
			Command:     strings.TrimSpace(t.Command),
			Description: strings.TrimSpace(t.Description),
		})
	}
	for _, raw := range p.sessionCrons() {
		var c struct {
			ID          string `json:"id"`
			Cron        string `json:"cron"`
			Schedule    string `json:"schedule"`
			Expression  string `json:"expression"`
			Prompt      string `json:"prompt"`
			Description string `json:"description"`
			Command     string `json:"command"`
		}
		if json.Unmarshal(raw, &c) != nil {
			continue
		}
		id := strings.TrimSpace(c.ID)
		if id == "" {
			continue
		}
		expr := cmp.Or(strings.TrimSpace(c.Cron), strings.TrimSpace(c.Schedule), strings.TrimSpace(c.Expression))
		prompt := cmp.Or(strings.TrimSpace(c.Prompt), strings.TrimSpace(c.Description), strings.TrimSpace(c.Command))
		cmd := prompt
		if expr != "" {
			if cmd != "" {
				cmd = expr + " · " + cmd
			} else {
				cmd = expr
			}
		}
		out = append(out, BackgroundTask{
			ID:          "cron:" + id,
			Type:        "cron",
			Status:      "running",
			Command:     cmd,
			Description: prompt,
		})
	}
	return out, true
}

// agentTasks 是算作"子 agent 还在干活"的后台任务类型。后台 shell、monitor 不算：
// dev server 这类会一直挂着，算进去主线程就永远停不下来
var agentTasks = map[string]bool{"subagent": true, "teammate": true, "workflow": true}

// runningSubagents 取出还在跑的子 agent；没有时返回空切片（不是 nil），让状态换掉之前记的那份。
func runningSubagents(p hookPayload) []string {
	ids := []string{}
	for _, t := range p.backgroundTasks() {
		if agentTasks[t.Type] && t.Status == "running" && t.ID != "" {
			ids = append(ids, t.ID)
		}
	}
	return ids
}

// hasClaudeBackgroundWait 报告 Claude/Grok 本轮结束时是否仍有非子 agent 后台任务（shell、monitor）或活跃定时任务。
func hasClaudeBackgroundWait(p hookPayload) bool {
	if len(p.sessionCrons()) > 0 {
		return true
	}
	for _, t := range p.backgroundTasks() {
		if !agentTasks[t.Type] && t.Status == "running" {
			return true
		}
	}
	return false
}

// isTeardownStop 报告 Stop 是否由会话关闭/通道断开并发触发（非正常回合结束）。
func isTeardownStop(p hookPayload) bool {
	return p.Reason == "shutdown" || p.Reason == "channel_closed"
}

// HasBackgroundWork 报告本轮 Stop/StopFailure/StopCancelled 载荷中是否带有非子 agent 后台任务（shell/monitor）或活跃定时任务。
// 即使同时存在运行中子 agent，也返回 true，供常驻进程在最后一个子 agent 结束后转为后台等待。
func HasBackgroundWork(agentName, event string, payload json.RawMessage) bool {
	if (agentName != "claude" && agentName != "grok") || (event != "Stop" && event != "StopFailure" && event != "StopCancelled") || len(payload) == 0 {
		return false
	}
	var p hookPayload
	if json.Unmarshal(payload, &p) != nil || p.isSubagent() || (event == "Stop" && isTeardownStop(p)) {
		return false
	}
	return hasClaudeBackgroundWait(p)
}

// LastAssistantMessageInfo 提取 Stop hook 载荷中未按状态摘要二次截断的最后一条助手回复正文与截断标记；
// 关闭会话时的 shutdown/channel_closed Stop 或子 agent 事件返回空，避免污染正常回合回复。
func LastAssistantMessageInfo(payload json.RawMessage) (string, bool) {
	if len(payload) == 0 {
		return "", false
	}
	var p hookPayload
	if json.Unmarshal(payload, &p) != nil || p.isSubagent() || isTeardownStop(p) {
		return "", false
	}
	return strings.TrimSpace(p.lastMessage()), p.lastMessageTruncated()
}

// LastAssistantMessage 提取 Stop hook 载荷中未按状态摘要二次截断的最后一条助手回复正文（受 Grok 32KB 载荷上限约束）；
// 关闭会话时的 shutdown/channel_closed Stop 或子 agent 事件返回空，避免污染正常回合回复兜底。
func LastAssistantMessage(payload json.RawMessage) string {
	msg, _ := LastAssistantMessageInfo(payload)
	return msg
}

// SessionOf 取 hook 事件里的会话 ID，没带时为空。
func SessionOf(payload json.RawMessage) string {
	var p hookPayload
	json.Unmarshal(payload, &p)
	return p.sessionID()
}

// IsSubagentEvent 报告 hook 负载是否来自子 agent（不代表终端主会话）。
func IsSubagentEvent(payload json.RawMessage) bool {
	if len(payload) == 0 {
		return false
	}
	var p hookPayload
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	return p.isSubagent()
}

// IsExitEvent 报告原生的 hook 事件名是否为会话退出事件。
func IsExitEvent(agentName, event string) bool {
	switch agentName {
	case "claude", "codex", "grok", "opencode":
		return event == "SessionEnd"
	}
	return false
}

// MapEvent 把 hooks 事件映射成 agent 状态；不影响状态的事件返回 false。
func MapEvent(agentName, event string, payload json.RawMessage) (term.AgentState, bool) {
	var p hookPayload
	if len(payload) > 0 {
		json.Unmarshal(payload, &p)
	}
	st := term.AgentState{Event: event, SessionID: p.sessionID(), TranscriptPath: p.transcriptPath()}
	// 子 agent 的事件不代表主 agent 的状态
	if p.isSubagent() {
		return st, false
	}
	switch agentName {
	case "claude", "grok":
		if agentName == "grok" {
			st.Status = grokStatus(event, p)
		} else {
			st.Status = claudeStatus(event, p)
		}
		switch event {
		case "Stop", "StopFailure", "StopCancelled":
			if st.Status == "" {
				return st, false
			}
			st.Subagents = runningSubagents(p)
			if (event == "StopFailure" || event == "StopCancelled") && p.backgroundTasks() == nil && p.sessionCrons() == nil {
				// StopFailure/StopCancelled 载荷不保证附带任务列表；两个字段都缺失时保留同会话既有后台等待标记。
				st.KeepBackgroundWait = true
			} else if len(st.Subagents) == 0 && hasClaudeBackgroundWait(p) {
				st.BackgroundWait = true
			}
		case "Notification":
			// 60s idle_prompt 不携带 background_tasks / session_crons，不能清掉已有的后台等待标记。
			if st.Status == StatusIdle {
				st.KeepBackgroundWait = true
			}
		case "PostCompact":
			if st.Status == StatusIdle {
				st.KeepBackgroundWait = true
			}
		case "SessionStart":
			// 重新打开的会话里没有还在跑的后台任务
			st.Subagents = []string{}
		}
	case "codex":
		st.Status = codexStatus(event, p)
	case "opencode":
		st.Status = opencodeStatus(event, p)
	}
	if st.Status == "" {
		return st, false
	}
	toolName := p.toolName()
	toolInput := p.toolInput()
	switch {
	case st.Status == StatusWaiting && p.Message != "":
		st.Message = p.Message
	case st.Status == StatusWaiting && toolName != "":
		st.Message = toolName
	case event == "Stop":
		st.Message = Truncate(p.lastMessage(), 300)
	case event == "StopFailure":
		st.Message = p.errorMessage()
	}
	if st.Status == StatusWaiting {
		st.ToolName = toolName
		switch {
		case event == "PreToolUse" && (toolName == claudeAskTool || toolName == grokCursorAskTool || toolName == grokNativeAskTool || toolName == codexAskTool):
			// 答题卡要原样的 tool_input，手机按 questions 画选项
			st.Prompt = string(toolInput)
		case event == "PermissionRequest" && toolName != "":
			summary := approvalSummary(toolInput)
			st.ToolInput = summary
			b, _ := json.Marshal(approvalPrompt{Approval: approvalBody{Tool: toolName, Summary: summary}})
			st.Prompt = string(b)
		}
	}
	return st, true
}

// SubagentStopped 认出 Claude/Grok 的 SubagentStop，返回结束的子 agent 的 ID。
// 不认 SubagentStart：后台子 agent 不发它（2.1.306 实测），还在跑的以主线程 Stop 的 background_tasks 为准。
func SubagentStopped(agentName, event string, payload json.RawMessage) (id string, ok bool) {
	if (agentName != "claude" && agentName != "grok") || event != "SubagentStop" {
		return "", false
	}
	var p hookPayload
	json.Unmarshal(payload, &p)
	id = p.subagentID()
	return id, id != ""
}

// Parked 是主线程已经停下（回到输入框），只是还有子 agent 在跑：状态算工作中，但可以往终端里打提醒。
func Parked(st term.AgentState) bool {
	if st.Status != StatusWorking || len(st.Subagents) == 0 {
		return false
	}
	switch st.Event {
	case "Stop", "StopFailure", "StopCancelled", "title", "osc-stop":
		return true
	}
	return false
}

type approvalBody struct {
	Tool    string `json:"tool"`
	Summary string `json:"summary"`
}

type approvalPrompt struct {
	Approval approvalBody `json:"approval"`
}

// approvalSummary 从权限请求的 tool_input 里取一行摘要：命令、路径、URL 或匹配式，最长 200 个字符。
func approvalSummary(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "path", "url", "pattern"} {
		v := m[k]
		if len(v) == 0 {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) == nil && s != "" {
			return cutRunes(s, 200)
		}
		var list []string
		if json.Unmarshal(v, &list) == nil && len(list) > 0 {
			s = strings.Join(list, " ")
			if len(list) >= 3 && (list[1] == "-lc" || list[1] == "-c") {
				s = list[len(list)-1]
			}
			if s != "" {
				return cutRunes(s, 200)
			}
		}
	}
	return ""
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// 向用户提问的工具：PreToolUse 识别它们以记等待用户、透传答题卡。
const (
	claudeAskTool     = "AskUserQuestion"
	grokCursorAskTool = "AskQuestion"       // Grok 2.x Cursor 预设下的提问工具名
	grokNativeAskTool = "ask_user_question" // Grok 2.x 原生工具集下的提问工具名
	codexAskTool      = "request_user_input"
)

func claudeStatus(event string, p hookPayload) string {
	switch event {
	case "UserPromptSubmit", "PostToolUse", "PostToolUseFailure":
		return StatusWorking
	// 只订阅了提问工具的 PreToolUse；其余工具记工作中是给交接前启动、还订阅全部工具的会话
	case "PreToolUse":
		if p.ToolName == claudeAskTool {
			return StatusWaiting
		}
		return StatusWorking
	case "PermissionRequest":
		return StatusWaiting
	case "Notification":
		switch p.NotificationType {
		case "permission_prompt":
			return StatusWaiting
		case "idle_prompt":
			return StatusIdle
		}
	case "Stop", "StopFailure":
		return StatusIdle
	case "SessionStart":
		// compact 只是压缩上下文，不是新会话的边界
		if p.Source != "compact" {
			return StatusIdle
		}
	case "PostCompact":
		if p.Trigger == "manual" {
			return StatusIdle
		}
	case "SessionEnd":
		switch p.Reason {
		case "prompt_input_exit", "logout", "other":
			return StatusExited
		}
	}
	return ""
}

func grokStatus(event string, p hookPayload) string {
	switch event {
	case "UserPromptSubmit", "PostToolUse", "PostToolUseFailure":
		return StatusWorking
	case "PreToolUse":
		if p.toolName() == claudeAskTool || p.toolName() == grokCursorAskTool || p.toolName() == grokNativeAskTool {
			return StatusWaiting
		}
		return StatusWorking
	case "Notification":
		switch p.notificationType() {
		case "permission_prompt", "elicitation_dialog":
			return StatusWaiting
		case "idle_prompt":
			return StatusIdle
		}
	case "Stop":
		// 会话结束时会与 SessionEnd 并发发一次 reason="shutdown"/"channel_closed" 的 Stop，不能当正常回合结束。
		if isTeardownStop(p) {
			return ""
		}
		return StatusIdle
	case "StopFailure", "StopCancelled":
		return StatusIdle
	case "SessionStart":
		if p.Source != "compact" {
			return StatusIdle
		}
	case "PostCompact":
		if p.Trigger == "manual" {
			return StatusIdle
		}
	case "SessionEnd":
		return StatusExited
	}
	return ""
}

func codexStatus(event string, p hookPayload) string {
	switch event {
	// Codex 的 SessionStart 在第一轮首次请求模型前触发，此时已经在工作
	case "SessionStart", "UserPromptSubmit", "PostToolUse":
		return StatusWorking
	// 同 Claude。默认模式下 request_user_input 调用失败、不发 PostToolUse，等待要到下一个工具做完或 Stop 才清掉
	case "PreToolUse":
		if p.ToolName == codexAskTool {
			return StatusWaiting
		}
		return StatusWorking
	case "PermissionRequest":
		return StatusWaiting
	case "Stop", "Interrupt":
		return StatusIdle
	case "SessionEnd":
		return StatusExited
	}
	return ""
}

func opencodeStatus(event string, p hookPayload) string {
	switch event {
	case "SessionStart":
		return StatusIdle
	case "UserPromptSubmit", "SessionBusy":
		return StatusWorking
	case "PreToolUse":
		if p.toolName() == claudeAskTool {
			return StatusWaiting
		}
		return StatusWorking
	case "PermissionRequest":
		return StatusWaiting
	case "Stop":
		if isTeardownStop(p) {
			return ""
		}
		return StatusIdle
	case "StopFailure":
		return StatusIdle
	case "SessionEnd":
		return StatusExited
	}
	return ""
}

// GrokName 从 grok 的终端标题里取会话名（去掉末尾的 " - grok"）。工作中、待处理时标题是状态
// （"⠹ - Waiting for response… - grok"），不是名字，返回 false。
func GrokName(title string) (string, bool) {
	t := strings.TrimSpace(title)
	if r, _ := utf8.DecodeRuneInString(t); r >= 0x2800 && r <= 0x28FF || strings.Contains(strings.ToLower(t), "action required") {
		return "", false
	}
	t = strings.TrimSpace(strings.TrimSuffix(t, "grok"))
	return strings.TrimSpace(strings.TrimSuffix(t, " -")), true
}

// BareTitle 是去掉 agent 状态前缀（✳、转圈符）的终端标题。
func BareTitle(title string) string {
	return strings.TrimSpace(strings.TrimLeft(title, "✳⠀⠁⠂⠃⠄⠅⠆⠇⠈⠉⠊⠋⠌⠍⠎⠏◐◓◑◒ "))
}

// TitleStatus 用终端标题补 hooks 的盲区：Claude 被 Esc 中断时不发 hook，
// Codex 本轮出错时不发 hook，grok 没有注入 hooks。只在标题给出明确信号时返回。
func TitleStatus(agentName, title, current string) (string, bool) {
	switch agentName {
	case "claude":
		// 空闲时标题以 ✳ 开头，工作中是转动的圆形符号
		if current == StatusWorking && strings.HasPrefix(title, "✳") {
			return StatusIdle, true
		}
	case "codex":
		if strings.Contains(title, "Action Required") && current != StatusWaiting {
			return StatusWaiting, true
		}
	case "grok":
		// 工作中形如 "⠹ - Waiting for response… - grok"，空闲是 "grok" 或 "会话名 - grok"
		st := StatusIdle
		if strings.Contains(strings.ToLower(title), "action required") {
			st = StatusWaiting
		} else if r, _ := utf8.DecodeRuneInString(title); r >= 0x2800 && r <= 0x28FF {
			st = StatusWorking
		}
		if st != current {
			return st, true
		}
	}
	return "", false
}

// HasHooks 报告这家 agent 是否要求先经 hook/键入开启回合才采信 OSC 7501 working。
// Grok 1.x 与无 --plugin-dir 场景没有 hooks 且不会在冷启动误报 OSC working，保持 false 避免吞掉首轮 working。
func HasHooks(agentName string) bool {
	switch agentName {
	case "claude", "codex", "antigravity", "opencode":
		return true
	}
	return false
}

// TitleWaiting 报告标题说 agent 在等批准：Codex、Grok 写 Action Required，Claude 的标题不说。
func TitleWaiting(agentName, title string) bool {
	switch agentName {
	case "codex":
		return strings.Contains(title, "Action Required")
	case "grok":
		return strings.Contains(strings.ToLower(title), "action required")
	}
	return false
}

// TitleOnlyStatus 给没有注入 hooks 的 agent（用户在终端里自己启动的）判断状态：
// Claude 只能靠标题，开头是转动的圆形符号就是工作中。其余和 TitleStatus 一样。
func TitleOnlyStatus(agentName, title, current string) (string, bool) {
	if agentName == "claude" {
		st := ""
		switch r, _ := utf8.DecodeRuneInString(title); {
		case r == '✳':
			st = StatusIdle
		case r >= '◐' && r <= '◓', r >= 0x2800 && r <= 0x28FF:
			st = StatusWorking
		}
		if st != "" && st != current {
			return st, true
		}
		return "", false
	}
	return TitleStatus(agentName, title, current)
}

// Truncate 去掉首尾空白后截到 n 个字符，截断时补省略号。
func Truncate(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// DeliversOn 是这个 hook 能不能把任务提醒交给 agent，代替往终端里打字：工具做完时随结果进上下文，
// agent 忙着也能在两次工具调用之间读到；本轮结束时让它接着处理。调用方先经 MapEvent 排除了子 agent 的事件。
func DeliversOn(agentName, event string, payload json.RawMessage) bool {
	var p hookPayload
	json.Unmarshal(payload, &p)
	switch agentName + " " + event {
	case "claude PostToolUse", "claude Stop", "codex PostToolUse", "codex Stop", "grok PostToolUse":
		return true
	case "grok Stop":
		return !isTeardownStop(p)
	// 用户中断这一轮时工具也报失败，这时交的上下文随这一轮丢掉：留给空闲后往终端里输入
	case "claude PostToolUseFailure", "grok PostToolUseFailure":
		return !p.isInterrupt()
	}
	return false
}

// EndsTurn 是本轮结束的事件：在这里交了提醒，agent 不会停下，接着处理它。
func EndsTurn(event string) bool { return event == "Stop" }

// DeliveryOutput 是 posse hook 写到 stdout、把提醒交给 agent 的回应。
func DeliveryOutput(agentName, event, text string) string {
	var v any
	switch {
	case (agentName == "codex" || agentName == "grok") && event == "Stop":
		v = map[string]string{"decision": "block", "reason": text}
	case agentName == "antigravity" && event == "SessionStart":
		v = map[string]any{"injectSteps": []map[string]map[string]string{
			{"systemMessage": {"systemMessage": text}},
		}}
	case agentName == "antigravity" && event == "Stop":
		v = map[string]string{"decision": "continue", "reason": text}
	// Claude 的 Stop 也用 additionalContext：decision: block 会显示成 "Stop hook error"
	default:
		v = map[string]any{"hookSpecificOutput": map[string]string{"hookEventName": event, "additionalContext": text}}
	}
	b, _ := json.Marshal(v)
	return string(b)
}
