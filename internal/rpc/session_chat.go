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
	ChatFrameTasks          = "tasks"
	ChatFramePermissions    = "permissions"
	ChatFrameQueue          = "queue"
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

// SessionChatContextBrief 描述成员会话的轻量上下文窗口占用摘要，供讨论详情顶层实时字段展示上下文表盘。
type SessionChatContextBrief struct {
	Known     bool   `json:"known"`
	Used      int    `json:"used,omitempty"`
	Window    int    `json:"window,omitempty"`
	Percent   *int   `json:"percent,omitempty"`
	Model     string `json:"model,omitempty"`
	Agent     string `json:"agent,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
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
	Agent                string              `json:"agent,omitempty"`
	SessionID            string              `json:"sessionId,omitempty"`
	Model                string              `json:"model,omitempty"`
	ModelSource          string              `json:"modelSource,omitempty"` // reported | launch | transcript
	Effort               string              `json:"effort,omitempty"`
	Status               string              `json:"status,omitempty"`
	Context              *SessionChatContext `json:"context,omitempty"`
	Bracketed            bool                `json:"bracketed"`
	Permission           string              `json:"permission,omitempty"`           // ask | skip | readonly
	PermissionLocked     bool                `json:"permissionLocked,omitempty"`     // 受机器人/定时任务/任务/只读策略托管，禁止在对话底栏提权
	PermissionLockReason string              `json:"permissionLockReason,omitempty"` // bot | schedule | task | discussion | readonly
	CanDetachToWritable  bool                `json:"canDetachToWritable,omitempty"`  // 是否允许人类显式脱离只读/托管身份并原地热重启为可写个人会话
	ObservedPermission   string              `json:"observedPermission,omitempty"`   // 会话记录里观察到的子模式（如 Claude auto / plan / acceptEdits）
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

// SessionChatTask 描述当前会话内运行中或近期结束的单个后台任务（/tasks 后台命令、守护进程、定时器、子代理，或本会话多级派发的 posse task worker）。
type SessionChatTask struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`   // shell | daemon | cron | subagent | monitor | worker | unknown
	Status      string `json:"status"` // running | completed | failed | stopped
	Command     string `json:"command,omitempty"`
	Description string `json:"description,omitempty"`
	TerminalID  string `json:"terminalId,omitempty"`
	ParentID    string `json:"parentId,omitempty"`
	Depth       int    `json:"depth,omitempty"`
	Agent       string `json:"agent,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Report      string `json:"report,omitempty"`
	StartedAtMs int64  `json:"startedAtMs,omitempty"`
	EndedAtMs   int64  `json:"endedAtMs,omitempty"`
	ExitCode    *int   `json:"exitCode,omitempty"`
}

// SessionChatTasksState 描述会话当前后台任务集合与运行中总数。
type SessionChatTasksState struct {
	RunningCount int               `json:"runningCount"`
	Items        []SessionChatTask `json:"items,omitempty"`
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
	Tasks          *SessionChatTasksState  `json:"tasks,omitempty"`
	Permissions    []SessionChatPerm       `json:"permissions,omitempty"`
	Queue          *SessionChatQueueState  `json:"queue,omitempty"`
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

// SessionChatContextParams 请求当前会话的上下文构成明细；当机器人空闲回收无存活终端时，可传 Discussion 与 Member 回退解析原生日志。
type SessionChatContextParams struct {
	Terminal   string `json:"terminal,omitempty"`
	Discussion string `json:"discussion,omitempty"`
	Member     string `json:"member,omitempty"`
	Refresh    bool   `json:"refresh,omitempty"`
}

// SessionChatImageParams 请求按 daemon 签发句柄按需读取并缩放会话图片。
type SessionChatImageParams struct {
	Ref   string `json:"ref"`
	MaxPx int    `json:"maxPx,omitempty"`
}

// SessionChatImageResult 返回按需缩放后的会话预览图片字节及原始尺寸。
type SessionChatImageResult struct {
	Data   []byte `json:"data"`
	Mime   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// SessionChatContextCategory 描述上下文窗口中的单个构成项（已用项、自动压缩预留、空闲空间或延迟加载项）。
type SessionChatContextCategory struct {
	ID      string   `json:"id"`                // messages | system_tools | system_prompt | mcp_tools | skills | mcp_instructions | memory_files | autocompact_buffer | free_space | mcp_tools_deferred | system_tools_deferred
	Name    string   `json:"name"`              // 兜底展示名
	Tokens  int      `json:"tokens"`            // 该项占用的 token 数
	Percent *float64 `json:"percent,omitempty"` // 占总窗口的百分比；延迟加载项为 nil（界面显示 —）
	Kind    string   `json:"kind"`              // used | buffer | free | deferred
}

// SessionChatContextItem 描述折叠清单内的单个资源条目（如一个 MCP 工具、一条记忆文件或一个技能）。
type SessionChatContextItem struct {
	Name   string `json:"name"`
	Detail string `json:"detail,omitempty"`
	Tokens int    `json:"tokens,omitempty"` // 0 表示该引擎未报告单条目 token 数
	Source string `json:"source,omitempty"`
}

// SessionChatContextSection 描述上下文明细底部的可展开清单分组（MCP tools / Memory files / Skills 等）。
type SessionChatContextSection struct {
	ID     string                   `json:"id"`
	Name   string                   `json:"name"`
	Count  int                      `json:"count"`
	Tokens int                      `json:"tokens,omitempty"`
	Items  []SessionChatContextItem `json:"items,omitempty"`
}

// SessionChatContextResult 返回活跃会话的上下文窗口构成明细与自动压缩阈值。
type SessionChatContextResult struct {
	Terminal             string                       `json:"terminal"`
	Agent                string                       `json:"agent,omitempty"`
	SessionID            string                       `json:"sessionId,omitempty"`
	Model                string                       `json:"model,omitempty"`
	Known                bool                         `json:"known"`
	Detailed             bool                         `json:"detailed,omitempty"` // true 表示来自引擎原生细项统计（如 Claude get_context_usage）
	TotalTokens          int                          `json:"totalTokens,omitempty"`
	MaxTokens            int                          `json:"maxTokens,omitempty"`
	Percent              *int                         `json:"percent,omitempty"`
	AutoCompactEnabled   bool                         `json:"autoCompactEnabled,omitempty"`
	AutoCompactThreshold int                          `json:"autoCompactThreshold,omitempty"`
	AutoCompactRemaining int                          `json:"autoCompactRemaining,omitempty"`
	Categories           []SessionChatContextCategory `json:"categories,omitempty"`
	Sections             []SessionChatContextSection  `json:"sections,omitempty"`
	Error                string                       `json:"error,omitempty"`
}

// SessionChatPermissionParams 请求切换普通活跃终端的权限档位并原地续接原会话。
type SessionChatPermissionParams struct {
	Terminal   string `json:"terminal"`
	Permission string `json:"permission"`       // ask | skip
	Detach     bool   `json:"detach,omitempty"` // 人类显式确认脱离只读/定时任务/只读机器人边界并原地重启为可写个人会话
	Cols       int    `json:"cols,omitempty"`
	Rows       int    `json:"rows,omitempty"`
}

// SessionChatPermissionResult 返回权限档位切换结果。
type SessionChatPermissionResult struct {
	Terminal   string `json:"terminal"`
	Permission string `json:"permission"`
	Restarted  bool   `json:"restarted"`
	Detached   bool   `json:"detached,omitempty"`
}

// SessionChatQueueAttachment 描述排队消息附带的图片或文件。
type SessionChatQueueAttachment struct {
	Path       string `json:"path"`
	Name       string `json:"name,omitempty"`
	IsImage    bool   `json:"isImage,omitempty"`
	OwnedLocal bool   `json:"ownedLocal,omitempty"`
	OnTarget   bool   `json:"onTarget,omitempty"`
}

// SessionChatQueueItem 描述单条挂起等待自动发送的排队消息。
type SessionChatQueueItem struct {
	ID          string                       `json:"id"`
	Text        string                       `json:"text"`
	Caption     string                       `json:"caption,omitempty"`
	RawText     string                       `json:"rawText,omitempty"`
	Cites       []string                     `json:"cites,omitempty"`
	Attachments []SessionChatQueueAttachment `json:"attachments,omitempty"`
	CreatedAtMs int64                        `json:"createdAtMs,omitempty"`
}

// SessionChatQueueState 描述终端当前排队消息列表与暂停状态。
type SessionChatQueueState struct {
	Paused      bool                   `json:"paused,omitempty"`
	PauseReason string                 `json:"pauseReason,omitempty"` // stopped | send_failed
	PauseError  string                 `json:"pauseError,omitempty"`
	Items       []SessionChatQueueItem `json:"items,omitempty"`
}

// SessionChatQueueEnqueueParams 将一条待发消息加入终端的常驻发送队列。
type SessionChatQueueEnqueueParams struct {
	Terminal          string                       `json:"terminal"`
	Text              string                       `json:"text,omitempty"`
	Caption           string                       `json:"caption,omitempty"`
	RawText           string                       `json:"rawText,omitempty"`
	Cites             []string                     `json:"cites,omitempty"`
	Attachments       []SessionChatQueueAttachment `json:"attachments,omitempty"`
	ExpectedSessionID string                       `json:"expectedSessionId,omitempty"`
	RequestID         string                       `json:"requestId,omitempty"`
}

// SessionChatQueueRemoveParams 移除整条排队消息，或仅移出该条里的某一张附件。
type SessionChatQueueRemoveParams struct {
	Terminal          string `json:"terminal"`
	ItemID            string `json:"itemId"`
	AttachmentIndex   *int   `json:"attachmentIndex,omitempty"`
	SkipCleanup       bool   `json:"skipCleanup,omitempty"` // 召回编辑时置 true，保留 OwnedLocal 临时图片给输入框复用
	ExpectedSessionID string `json:"expectedSessionId,omitempty"`
}

// SessionChatQueueSendNowParams 立即发送指定排队消息（运行中时先中断再发送）。
type SessionChatQueueSendNowParams struct {
	Terminal          string `json:"terminal"`
	ItemID            string `json:"itemId"`
	ExpectedSessionID string `json:"expectedSessionId,omitempty"`
}

// SessionChatQueueResumeParams 解除暂停状态并在终端空闲时继续顺序出队。
type SessionChatQueueResumeParams struct {
	Terminal          string `json:"terminal"`
	ExpectedSessionID string `json:"expectedSessionId,omitempty"`
}

// SessionChatQueueResult 返回队列变更后的最新快照与可选明细。
type SessionChatQueueResult struct {
	Terminal     string                `json:"terminal"`
	ItemID       string                `json:"itemId,omitempty"`
	Removed      *SessionChatQueueItem `json:"removed,omitempty"`
	Deduplicated bool                  `json:"deduplicated,omitempty"`
	Queue        SessionChatQueueState `json:"queue"`
}
