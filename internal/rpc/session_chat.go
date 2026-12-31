package rpc

import "posse/internal/history"

// 会话增量流帧类型常量。
const (
	ChatFrameTick           = "tick"
	ChatFrameSnapshot       = "snapshot"
	ChatFrameReplace        = "replace"
	ChatFrameItems          = "items"
	ChatFrameLive           = "live"
	ChatFrameTodos          = "todos"
	ChatFramePermissions    = "permissions"
	ChatFrameMeta           = "meta"
	ChatFrameSessionChanged = "session_changed"
	ChatFrameUnavailable    = "unavailable"
	ChatFrameError          = "error"
)

// 会话不可用原因码常量。
const (
	ChatUnavailableTerminalNotFound   = "terminal_not_found"
	ChatUnavailableNoAgentSession     = "no_agent_session"
	ChatUnavailableTranscriptNotFound = "transcript_not_found"
	ChatUnavailableReadFailed         = "read_failed"
	ChatUnavailableUnsupportedAgent   = "unsupported_agent"
)

// SessionChatPageParams 请求一页会话历史：
// - Before > 0：向前翻更早的旧页；
// - Since > 0（且 Before <= 0）：尝试从偏移 Since 增量追平，不可追平时回退整页最新消息；
// - 都 <= 0：取最新一页（Units > 0 时按可见单元预算与轮次边界截取，否则按 Limit 原始条数截取）。
type SessionChatPageParams struct {
	Terminal  string `json:"terminal"`
	Before    int64  `json:"before,omitempty"`
	Since     int64  `json:"since,omitempty"`
	Limit     int    `json:"limit,omitempty"`
	Units     int    `json:"units,omitempty"`
	MaxRaw    int    `json:"maxRaw,omitempty"`
	AlignTurn bool   `json:"alignTurn,omitempty"`
}

// SessionChatUnavailable 描述会话暂时无法以结构化对话流展示的原因。
type SessionChatUnavailable struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

// SessionChatPageResult 仅返回分页数据，不携带实时流式状态。
type SessionChatPageResult struct {
	Terminal       string                  `json:"terminal"`
	Agent          string                  `json:"agent,omitempty"`
	SessionID      string                  `json:"sessionId,omitempty"`
	TranscriptPath string                  `json:"transcriptPath,omitempty"`
	Messages       []history.ChatMessage   `json:"messages,omitempty"`
	BeforeOffset   int64                   `json:"beforeOffset"`
	EndOffset      int64                   `json:"endOffset"`
	HasMore        bool                    `json:"hasMore"`
	Replaced       bool                    `json:"replaced,omitempty"`
	Unavailable    *SessionChatUnavailable `json:"unavailable,omitempty"`
}

// SessionChatSubscribeParams 建立单个终端的实时会话增量流。
type SessionChatSubscribeParams struct {
	Terminal  string           `json:"terminal"`
	From      int64            `json:"from,omitempty"`
	SessionID string           `json:"sessionId,omitempty"`
	Limit     int              `json:"limit,omitempty"`
	Units     int              `json:"units,omitempty"`
	MaxRaw    int              `json:"maxRaw,omitempty"`
	AlignTurn bool             `json:"alignTurn,omitempty"`
	Desktop   *DesktopIdentity `json:"desktop,omitempty"`
}

// SessionChatSubscribeInit 是 session.chat.subscribe 握手首行响应。
type SessionChatSubscribeInit struct {
	Subscribed bool   `json:"subscribed"`
	Terminal   string `json:"terminal"`
	Agent      string `json:"agent,omitempty"`
	SessionID  string `json:"sessionId,omitempty"`
	ReadOnly   bool   `json:"readOnly,omitempty"`
}

// SessionChatContext 描述会话最近一次汇报或解析到的上下文窗口占用。
type SessionChatContext struct {
	Known   bool `json:"known"`
	Used    int  `json:"used,omitempty"`
	Window  int  `json:"window,omitempty"`
	Percent *int `json:"percent,omitempty"`
}

// SessionChatMeta 描述终端当前会话的实时只读元信息。
type SessionChatMeta struct {
	Agent       string              `json:"agent,omitempty"`
	SessionID   string              `json:"sessionId,omitempty"`
	Model       string              `json:"model,omitempty"`
	ModelSource string              `json:"modelSource,omitempty"` // reported | launch | transcript
	Effort      string              `json:"effort,omitempty"`
	Status      string              `json:"status,omitempty"`
	Context     *SessionChatContext `json:"context,omitempty"`
	Bracketed   bool                `json:"bracketed"`
}

// SessionPermResolved 描述某条权限审批已被抢先裁决后的终态回显。
type SessionPermResolved struct {
	ID       string `json:"id"`
	Behavior string `json:"behavior"`
	Source   string `json:"source"`
}

// PermissionDecideResult 返回 permission.decide 的裁决结果与可选已裁决终态。
type PermissionDecideResult struct {
	Decided  bool                 `json:"decided"`
	Resolved *SessionPermResolved `json:"resolved,omitempty"`
}

// SessionChatPerm 描述该终端上正等待用户裁决的一条工具权限请求。
type SessionChatPerm struct {
	ID                 string   `json:"id"`
	TerminalID         string   `json:"terminalId"`
	Agent              string   `json:"agent"`
	Tool               string   `json:"tool"`
	Summary            string   `json:"summary"`
	FullCommand        string   `json:"fullCommand,omitempty"`
	Workspace          string   `json:"workspace,omitempty"`
	BlockedSegments    []string `json:"blockedSegments,omitempty"`
	RuleLabel          string   `json:"ruleLabel,omitempty"`
	AllowRoundEligible bool     `json:"allowRoundEligible,omitempty"`
	CreatedAtMs        int64    `json:"createdAtMs,omitempty"`
}

// SessionChatFrame 是 session.chat.subscribe 流上每行 NDJSON 的统一帧结构。
type SessionChatFrame struct {
	Type           string                  `json:"type"`
	SessionID      string                  `json:"sessionId,omitempty"`
	TranscriptPath string                  `json:"transcriptPath,omitempty"`
	Messages       []history.ChatMessage   `json:"messages,omitempty"`
	BeforeOffset   int64                   `json:"beforeOffset,omitempty"`
	EndOffset      int64                   `json:"endOffset,omitempty"`
	HasMore        bool                    `json:"hasMore,omitempty"`
	StatusLine     string                  `json:"statusLine,omitempty"`
	Draft          string                  `json:"draft,omitempty"`
	DraftMode      string                  `json:"draftMode,omitempty"` // clear | replace | append
	Todos          []history.TodoItem      `json:"todos,omitempty"`
	Permissions    []SessionChatPerm       `json:"permissions,omitempty"`
	Meta           *SessionChatMeta        `json:"meta,omitempty"`
	Unavailable    *SessionChatUnavailable `json:"unavailable,omitempty"`
	Error          string                  `json:"error,omitempty"`
}

// SessionChatSendParams 是桌面对话视图 Composer 发送用户消息或控制动作的专用请求。
type SessionChatSendParams struct {
	Terminal          string   `json:"terminal"`
	Text              string   `json:"text,omitempty"`
	Keys              []string `json:"keys,omitempty"`
	Enter             bool     `json:"enter,omitempty"`
	StopFirst         bool     `json:"stopFirst,omitempty"`
	ExpectedSessionID string   `json:"expectedSessionId,omitempty"`
	RequestID         string   `json:"requestId,omitempty"`
}

// SessionChatSendResult 返回 session.chat.send 的提交回执。
type SessionChatSendResult struct {
	Terminal     string `json:"terminal"`
	Sent         bool   `json:"sent"`
	Deduplicated bool   `json:"deduplicated,omitempty"`
	SessionID    string `json:"sessionId,omitempty"`
}

// SessionChatPendingParams 查询终端底部输入框是否仍滞留已注入但未提交的文本。
type SessionChatPendingParams struct {
	Terminal string `json:"terminal"`
	Text     string `json:"text"`
}

// SessionChatPendingResult 返回输入框滞留核验结果。
type SessionChatPendingResult struct {
	Pending bool `json:"pending"`
}
