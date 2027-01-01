package store

// 讨论：用户和多个 agent 成员在一个讨论里交流，@ 一个成员就为它排一轮执行。
// 讨论消息是长期记录，任务只是执行载体：任务被清理、成员被移除后讨论历史照样可读。
// 队列、当前轮次、上下文快照、成员绑定、接收确认和变更序号全在这里，常驻进程内存里只负责唤醒。
// 轮次的条件校验和任务状态、任务消息、讨论回复在同一个事务里提交；事务里一律用 tx 查询：
// 连接只有一个，另走 s.db 会自己等自己。

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const discussionSchema = `
CREATE TABLE IF NOT EXISTS disc_meta (k TEXT PRIMARY KEY, v INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS discussions (
	key TEXT PRIMARY KEY,
	host TEXT NOT NULL,
	local_id TEXT NOT NULL UNIQUE,
	title TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	project_id TEXT NOT NULL,
	project_name TEXT NOT NULL DEFAULT '',
	project_path TEXT NOT NULL DEFAULT '',
	workspace_id TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	rev INTEGER NOT NULL DEFAULT 0,
	msg_seq INTEGER NOT NULL DEFAULT 0,
	changed INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	archived_at INTEGER,
	summary TEXT NOT NULL DEFAULT '',
	summary_seq INTEGER NOT NULL DEFAULT 0,
	summary_by TEXT NOT NULL DEFAULT '',
	summary_at INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS disc_members (
	id TEXT PRIMARY KEY,
	discussion TEXT NOT NULL REFERENCES discussions(key),
	name TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT '',
	agent TEXT NOT NULL,
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	workspace_id TEXT NOT NULL,
	workspace_label TEXT NOT NULL DEFAULT '',
	config_version INTEGER NOT NULL DEFAULT 1,
	task_id TEXT NOT NULL DEFAULT '',
	worker TEXT NOT NULL DEFAULT '',
	worker_config INTEGER NOT NULL DEFAULT 0,
	paused TEXT NOT NULL DEFAULT '',
	recv_seq INTEGER NOT NULL DEFAULT 0,
	removed_at INTEGER,
	rev INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	owner TEXT NOT NULL DEFAULT '',
	generation INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS disc_members_discussion ON disc_members(discussion);
CREATE TABLE IF NOT EXISTS disc_messages (
	id TEXT PRIMARY KEY,
	discussion TEXT NOT NULL REFERENCES discussions(key),
	seq INTEGER NOT NULL,
	kind TEXT NOT NULL,
	author_member TEXT NOT NULL DEFAULT '',
	author_name TEXT NOT NULL DEFAULT '',
	author_agent TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL,
	quote TEXT NOT NULL DEFAULT '',
	target TEXT NOT NULL DEFAULT '',
	target_name TEXT NOT NULL DEFAULT '',
	execution TEXT NOT NULL DEFAULT '',
	question TEXT NOT NULL DEFAULT '',
	report TEXT NOT NULL DEFAULT '',
	outcome TEXT NOT NULL DEFAULT '',
	attachments TEXT NOT NULL DEFAULT '',
	client_id TEXT NOT NULL DEFAULT '',
	source TEXT NOT NULL DEFAULT '',
	key_at INTEGER,
	rev INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	author_id TEXT NOT NULL DEFAULT '',
	key_by TEXT NOT NULL DEFAULT '',
	choices TEXT NOT NULL DEFAULT '',
	targets TEXT NOT NULL DEFAULT '',
	multi INTEGER NOT NULL DEFAULT 0,
	UNIQUE(discussion, seq)
);
CREATE UNIQUE INDEX IF NOT EXISTS disc_messages_client ON disc_messages(discussion, client_id) WHERE client_id != '';
CREATE UNIQUE INDEX IF NOT EXISTS disc_messages_source ON disc_messages(source) WHERE source != '';
CREATE UNIQUE INDEX IF NOT EXISTS disc_messages_answer2 ON disc_messages(discussion, question) WHERE kind = 'answer';
CREATE INDEX IF NOT EXISTS disc_messages_rev ON disc_messages(discussion, rev);
CREATE TABLE IF NOT EXISTS disc_executions (
	id TEXT PRIMARY KEY,
	discussion TEXT NOT NULL REFERENCES discussions(key),
	member TEXT NOT NULL REFERENCES disc_members(id),
	message TEXT NOT NULL,
	retry_of TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	task_id TEXT NOT NULL DEFAULT '',
	worker TEXT NOT NULL DEFAULT '',
	agent TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	effort TEXT NOT NULL DEFAULT '',
	role TEXT NOT NULL DEFAULT '',
	workspace_id TEXT NOT NULL DEFAULT '',
	workspace_label TEXT NOT NULL DEFAULT '',
	config_version INTEGER NOT NULL DEFAULT 0,
	confirmed INTEGER NOT NULL DEFAULT 0,
	context TEXT NOT NULL DEFAULT '',
	context_index TEXT NOT NULL DEFAULT '',
	context_from INTEGER NOT NULL DEFAULT 0,
	context_upto INTEGER NOT NULL DEFAULT 0,
	acked INTEGER NOT NULL DEFAULT 0,
	reply TEXT NOT NULL DEFAULT '',
	rev INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	started_at INTEGER,
	ended_at INTEGER,
	owner TEXT NOT NULL DEFAULT '',
	generation INTEGER NOT NULL DEFAULT 0,
	root TEXT NOT NULL DEFAULT '',
	depth INTEGER NOT NULL DEFAULT 0,
	caller_open_id TEXT NOT NULL DEFAULT '',
	caller_app_id TEXT NOT NULL DEFAULT '',
	trust TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS disc_executions_request2 ON disc_executions(message, member) WHERE retry_of = '';
CREATE UNIQUE INDEX IF NOT EXISTS disc_executions_retry ON disc_executions(retry_of) WHERE retry_of != '';
CREATE INDEX IF NOT EXISTS disc_executions_member ON disc_executions(member, state);
CREATE INDEX IF NOT EXISTS disc_executions_task ON disc_executions(task_id);
CREATE INDEX IF NOT EXISTS disc_executions_rev ON disc_executions(discussion, rev);
CREATE TABLE IF NOT EXISTS bot_session_refs (
	bot_id TEXT NOT NULL,
	session_id TEXT NOT NULL DEFAULT '',
	transcript_path TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	PRIMARY KEY (bot_id, session_id, transcript_path)
);
CREATE INDEX IF NOT EXISTS bot_session_refs_bot ON bot_session_refs(bot_id);
CREATE TABLE IF NOT EXISTS disc_queued_messages (
	id TEXT PRIMARY KEY,
	discussion TEXT NOT NULL REFERENCES discussions(key),
	client_id TEXT NOT NULL DEFAULT '',
	target TEXT NOT NULL DEFAULT '',
	body TEXT NOT NULL,
	quote TEXT NOT NULL DEFAULT '',
	attachments_json TEXT NOT NULL DEFAULT '[]',
	sync_to_lark INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT 'queued',
	recalled_token TEXT NOT NULL DEFAULT '',
	recalled_at INTEGER NOT NULL DEFAULT 0,
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS disc_queued_messages_client ON disc_queued_messages(discussion, client_id) WHERE client_id != '';
CREATE INDEX IF NOT EXISTS disc_queued_messages_order ON disc_queued_messages(discussion, state, sort_order, created_at);
CREATE INDEX IF NOT EXISTS disc_queued_messages_recall ON disc_queued_messages(discussion, recalled_token) WHERE recalled_token != '';
CREATE TABLE IF NOT EXISTS disc_native_sync_digests (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	member_id TEXT NOT NULL,
	role TEXT NOT NULL,
	digest TEXT NOT NULL,
	alt_digest TEXT NOT NULL DEFAULT '',
	exec_id TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS disc_native_sync_digests_lookup ON disc_native_sync_digests(member_id, role, digest, id);
CREATE INDEX IF NOT EXISTS disc_native_sync_digests_alt ON disc_native_sync_digests(member_id, role, alt_digest, id) WHERE alt_digest != '';
CREATE INDEX IF NOT EXISTS disc_native_sync_digests_exec ON disc_native_sync_digests(exec_id) WHERE exec_id != '';
CREATE INDEX IF NOT EXISTS disc_native_sync_digests_member_created ON disc_native_sync_digests(member_id, created_at);
`

// 讨论状态
const (
	DiscussionActive   = "active"
	DiscussionArchived = "archived"
)

// 讨论消息的种类
const (
	DiscUser     = "user"     // 用户发言（可以 @ 一个成员）
	DiscReply    = "reply"    // 成员这一轮的完整回复（task done 的正文）
	DiscQuestion = "question" // 成员在执行中提的问题，等用户回答
	DiscAnswer   = "answer"   // 用户对问题的回答
	// DiscDelegate 是成员在自己的一轮里 @ 另一个成员的请求（作者是成员，不是人），同样为对方排一轮执行
	DiscDelegate = "delegate"
)

// 执行信任级别：用于区分本机主人、系统与外部调用方；传播与重试严格遵守只降不升（external < system < owner）。
const (
	TrustOwner    = "owner"
	TrustSystem   = "system"
	TrustExternal = "external"
)

func trustRank(t string) int {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case TrustExternal:
		return 1
	case TrustSystem:
		return 2
	case TrustOwner:
		return 3
	default:
		return 0
	}
}

// MinTrust 返回两者中更低的信任级别；任一方为空时返回另一方，均为空返回空串。
func MinTrust(a, b string) string {
	ra, rb := trustRank(a), trustRank(b)
	switch {
	case ra == 0 && rb == 0:
		return ""
	case ra == 0:
		return strings.ToLower(strings.TrimSpace(b))
	case rb == 0:
		return strings.ToLower(strings.TrimSpace(a))
	case ra <= rb:
		return strings.ToLower(strings.TrimSpace(a))
	default:
		return strings.ToLower(strings.TrimSpace(b))
	}
}

// 执行状态。queued、held、blocked 是还没开始的；starting、running、waiting 是正在进行的轮次，一个成员同时只有一个。
const (
	ExecQueued      = "queued"      // 排队，等上一轮结束、worker 空闲
	ExecHeld        = "held"        // 派发前发现同一目录有别的讨论 worker 在执行，等用户确认
	ExecBlocked     = "blocked"     // 上一轮的 worker 已不在（终端关了、agent 退出），等用户「重新启动并继续」
	ExecStarting    = "starting"    // 已领取，正在拉起 worker；task ID 预先分配好
	ExecRunning     = "running"     // worker 在做这一轮
	ExecWaiting     = "waiting"     // worker 提了问题，等回答
	ExecDone        = "done"        // 成员汇报完成
	ExecFailed      = "failed"      // 成员汇报失败，或启动失败（reason 写原因）
	ExecInterrupted = "interrupted" // 这一轮进行中 worker 退出、常驻进程重启
	ExecStopped     = "stopped"     // 用户停止
	ExecCancelled   = "cancelled"   // 用户在开始前取消
	// ExecMerged：同一个人连着发给同一成员的请求，排在后面的并进前一条那一轮（reason 是那一轮的执行 ID），不单独执行
	ExecMerged = "merged"
)

// 讨论数据的错误：常驻进程按这些转成 RPC 错误码，英文原文交给界面经 errtext 翻译。
var (
	ErrArchived   = errors.New("discussion is archived")
	ErrConflict   = errors.New("conflict")
	ErrStaleRound = errors.New("stale execution")
	ErrNotAcked   = errors.New("context not fully read")
	// ErrAlreadyReported 是同一轮、同样内容的重复汇报（响应丢了重跑）：调用方当作成功
	ErrAlreadyReported = errors.New("already reported")
	ErrRetried         = errors.New("execution already retried")
	ErrMemberGone      = errors.New("member removed")
	ErrBusyMember      = errors.New("member has active or queued requests")
	ErrBusyDiscuss     = errors.New("discussion has active or queued requests")
	// 加 Agent 的请求 ID 重发时对不上（AddMemberOnce）：那个 Agent 已经移除或属于上一代资格
	ErrAddGone = errors.New("the agent this request added was removed since; add it again from a new form")
)

// pendingStates 和 activeStates 合起来就是挡住归档、移除成员的状态。
var pendingStates = []string{ExecQueued, ExecHeld, ExecBlocked}
var activeStates = []string{ExecStarting, ExecRunning, ExecWaiting}

// ExecActive 报告执行是不是正在进行的轮次。
func ExecActive(state string) bool {
	return state == ExecStarting || state == ExecRunning || state == ExecWaiting
}

// ExecPending 报告执行是不是还没开始。
func ExecPending(state string) bool {
	return state == ExecQueued || state == ExecHeld || state == ExecBlocked
}

func inList(states []string) string {
	return "('" + strings.Join(states, "','") + "')"
}

type Discussion struct {
	Key         string     `json:"key"` // roomKey：房主安装身份指纹/讨论 ID
	Host        string     `json:"host"`
	LocalID     string     `json:"localId"`
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	ProjectID   string     `json:"projectId"`
	ProjectName string     `json:"projectName"`
	ProjectPath string     `json:"projectPath"` // 快照：项目移除后还能看附件在哪
	WorkspaceID string     `json:"workspaceId,omitempty"`
	Status      string     `json:"status"`
	Rev         int64      `json:"rev"`
	MsgSeq      int64      `json:"msgSeq"`
	Changed     int64      `json:"changed"`
	CreatedAt   time.Time  `json:"createdAt"`
	ArchivedAt  *time.Time `json:"archivedAt,omitempty"`
	// Summary 是成员写的讨论摘要，覆盖到序号 SummarySeq 为止的消息：之后的轮次先读它，
	// 落后很多的成员不再逐条领取它之前的消息。SummaryBy 是写它的成员的名字。
	Summary    string     `json:"summary,omitempty"`
	SummarySeq int64      `json:"summarySeq,omitempty"`
	SummaryBy  string     `json:"summaryBy,omitempty"`
	SummaryAt  *time.Time `json:"summaryAt,omitempty"`
	// BotID 非空表示这是该全局机器人的 1:1 专属直聊（含已同步的飞书单聊）；同一机器人可拥有多条并行会话。
	BotID string `json:"botId,omitempty"`
	// WorkspacePinned 为 true 表示该会话的工作项目由用户显式指定，不随机器人默认工作区改动而覆盖。
	WorkspacePinned bool `json:"workspacePinned,omitempty"`
	// ParentKey 非空表示该会话派生自另一条会话（用于并行会话树分组）。
	ParentKey string `json:"parentKey,omitempty"`
	// QueuePaused / QueuePauseReason / QueuePauseError 记录该讨论预发送队列的持久化暂停状态。
	QueuePaused      bool   `json:"queuePaused,omitempty"`
	QueuePauseReason string `json:"queuePauseReason,omitempty"`
	QueuePauseError  string `json:"queuePauseError,omitempty"`
	// Lark、LarkBotID、LarkChatID、LarkChatType、LarkChatName 与 LarkSyncChatter 仅在读取视图/摘要时由活跃 lark_bindings 与飞书配置填充，不独立落盘 discussions 表。
	Lark            bool   `json:"lark,omitempty"`
	LarkBotID       string `json:"larkBotId,omitempty"`
	LarkChatID      string `json:"larkChatId,omitempty"`
	LarkChatType    string `json:"larkChatType,omitempty"`
	LarkChatName    string `json:"larkChatName,omitempty"`
	LarkSyncChatter bool   `json:"larkSyncChatter,omitempty"`
}

// MaxSummary 是讨论摘要的长度上限（UTF-8 字节）：每一轮的上下文都带着它。
const MaxSummary = 4000

// SummarySkip：成员没接收过、被摘要覆盖的消息多于这个数时，上下文里用摘要代替它们。
const SummarySkip = 20

// 冷启暖机上下文（RecentContext）预算上限：最多 8 条、累计最多 8 KiB。
const (
	RecentContextMaxMsgs  = 8
	RecentContextMaxBytes = 8 << 10
)

type Member struct {
	ID             string     `json:"id"`
	Discussion     string     `json:"discussion"`
	Name           string     `json:"name"`
	Agent          string     `json:"agent"`
	Model          string     `json:"model,omitempty"`
	Effort         string     `json:"effort,omitempty"`
	WorkspaceID    string     `json:"workspaceId"`
	WorkspaceLabel string     `json:"workspaceLabel,omitempty"`
	ConfigVersion  int64      `json:"configVersion"`
	TaskID         string     `json:"taskId,omitempty"` // 当前绑定的专用 worker 任务
	Worker         string     `json:"worker,omitempty"`
	WorkerConfig   int64      `json:"workerConfig,omitempty"` // 绑定的 worker 启动时的配置版本
	Paused         string     `json:"paused,omitempty"`       // 队列暂停的原因
	RecvSeq        int64      `json:"recvSeq"`
	RemovedAt      *time.Time `json:"removedAt,omitempty"`
	Rev            int64      `json:"rev"`
	CreatedAt      time.Time  `json:"createdAt"`
	// Owner 是 Agent 拥有者的安装身份指纹，空是讨论房主（第一阶段的成员）；只有拥有者能调用、配置它
	Owner      string `json:"owner,omitempty"`
	Generation int64  `json:"generation,omitempty"`
	BotID      string `json:"botId,omitempty"`
	Permission string `json:"permission,omitempty"` // "" 继承 | "ask" | "skip" | "readonly"
	Sandbox    string `json:"sandbox,omitempty"`    // "" 继承/派生 | "readonly" | "workspace" | "host"
	// Native* 记录该成员最近一次原生交互会话（Claude/Codex/Antigravity/Grok）的续接锚点；
	// 空闲 PTY 回收或重启后通过 --resume 懒恢复同一原生会话，不进局域网协议同步。
	NativeAgent          string `json:"nativeAgent,omitempty"`
	NativeSessionID      string `json:"nativeSessionId,omitempty"`
	NativeTranscriptPath string `json:"nativeTranscriptPath,omitempty"`
	NativeCWD            string `json:"nativeCwd,omitempty"`
	// NativeSync* 持久化原生机器人终端直输反向同步的三元游标（会话 ID、末条稳定幂等键、读取偏移），不进局域网协议同步。
	NativeSyncSessionID string `json:"nativeSyncSessionId,omitempty"`
	NativeSyncTurnKey   string `json:"nativeSyncTurnKey,omitempty"`
	NativeSyncOffset    int64  `json:"nativeSyncOffset,omitempty"`
	// ApplyPending 为 true 表示配置修改在成员忙时暂存，下一轮派发前自动轮换空闲 worker 使其真正生效。
	ApplyPending bool `json:"applyPending,omitempty"`
}

// MsgKindNativePrompt 表示原生机器人会话直接注入 PTY 的本轮用户提示（deliver 不包装 posse task check）。
const MsgKindNativePrompt = "native_prompt"

// Attachment 是消息附件的快照：文件复制在项目的 .posse/discussions/<讨论>/attachments/ 下，Path 相对项目目录。
type Attachment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	Type string `json:"type,omitempty"`
	SHA  string `json:"sha,omitempty"` // 内容的 SHA-256（跨机下载时校验）
}

// MaxTargets 是一条消息最多同时 @ 的成员数。
const MaxTargets = 8

// TargetRef 是消息同时 @ 的一位成员及其对应的初始执行。
type TargetRef struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Execution string `json:"execution,omitempty"`
}

// CardField 是第三方只读卡片里的结构化键值字段。
type CardField struct {
	Label string `json:"label,omitempty"`
	Value string `json:"value"`
}

// CardLink 是第三方只读卡片里经安全校验后的外链（仅允许 http/https）。
type CardLink struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// CardTable 表示飞书卡片 2.0 的结构化表格组件（只读快照）。
type CardTable struct {
	Columns []string   `json:"columns,omitempty"`
	Rows    [][]string `json:"rows,omitempty"`
}

// CardPanel 表示飞书卡片 2.0 的折叠面板组件（默认收起，避免长日志刷屏）。
type CardPanel struct {
	Title string `json:"title,omitempty"`
	Body  string `json:"body,omitempty"`
}

// ExternalCard 是外部平台（如飞书第三方机器人/应用）发来的只读结构化卡片快照。
// 卡片内容严格作为不可信数据展示，不承载可伪造回调或可执行按钮。
type ExternalCard struct {
	Platform        string      `json:"platform,omitempty"`
	Source          string      `json:"source,omitempty"`
	Title           string      `json:"title,omitempty"`
	Subtitle        string      `json:"subtitle,omitempty"`
	HeaderColor     string      `json:"headerColor,omitempty"` // red | orange | yellow | green | blue | purple | grey
	HeaderTags      []string    `json:"headerTags,omitempty"`  // Card 2.0 header.text_tag_list
	Body            string      `json:"body,omitempty"`
	Fields          []CardField `json:"fields,omitempty"`
	Tables          []CardTable `json:"tables,omitempty"`
	Panels          []CardPanel `json:"panels,omitempty"`
	Links           []CardLink  `json:"links,omitempty"`
	DisabledActions []string    `json:"disabledActions,omitempty"` // 被剥离回调的只读按钮名称
	Persons         []string    `json:"persons,omitempty"`         // person / person_list 成员名
	SentAt          *time.Time  `json:"sentAt,omitempty"`
	MessageID       string      `json:"messageId,omitempty"`
	MessageURL      string      `json:"messageUrl,omitempty"`
	TemplateID      string      `json:"templateId,omitempty"`
	CardID          string      `json:"cardId,omitempty"`
	Degraded        bool        `json:"degraded,omitempty"`
	DegradeNote     string      `json:"degradeNote,omitempty"`
	Fallback        string      `json:"fallback,omitempty"`
	ReadOnly        bool        `json:"readOnly,omitempty"`
}

type DiscMessage struct {
	ID           string        `json:"id"`
	Discussion   string        `json:"discussion"`
	Seq          int64         `json:"seq"`
	Kind         string        `json:"kind"`
	AuthorMember string        `json:"authorMember,omitempty"`
	AuthorName   string        `json:"authorName,omitempty"`
	AuthorAgent  string        `json:"authorAgent,omitempty"`
	Body         string        `json:"body"`
	Quote        string        `json:"quote,omitempty"`
	Target       string        `json:"target,omitempty"`
	TargetName   string        `json:"targetName,omitempty"`
	Targets      []TargetRef   `json:"targets,omitempty"`
	Execution    string        `json:"execution,omitempty"`
	Question     string        `json:"question,omitempty"` // 问题和回答对应的任务消息 ID
	Report       string        `json:"report,omitempty"`
	Outcome      string        `json:"outcome,omitempty"`
	Attachments  []Attachment  `json:"attachments,omitempty"`
	Card         *ExternalCard `json:"card,omitempty"`
	ClientID     string        `json:"clientId,omitempty"`
	KeyAt        *time.Time    `json:"keyAt,omitempty"`
	Rev          int64         `json:"rev"`
	CreatedAt    time.Time     `json:"createdAt"`
	// AuthorID 是发言的人（安装身份指纹）；空是讨论房主本机的用户
	AuthorID string `json:"authorId,omitempty"`
	KeyBy    string `json:"keyBy,omitempty"` // 标关键的人
	// Choices 是问题附带的可选答案：界面画成按钮，点了就用这段文字回答；也可以不选、自己写
	Choices []string `json:"choices,omitempty"`
	// Multi 标记问题是否支持多选（有 Choices 时生效）
	Multi bool `json:"multi,omitempty"`
}

// TargetList 返回这条消息 @ 的全部成员（兼容只填了旧单值 Target 的历史消息）。
func (m DiscMessage) TargetList() []TargetRef {
	if len(m.Targets) > 0 {
		return m.Targets
	}
	if m.Target != "" {
		return []TargetRef{{ID: m.Target, Name: m.TargetName, Execution: m.Execution}}
	}
	return nil
}

// TargetIDs 返回这条消息 @ 的全部成员 ID（按先后顺序）。
func (m DiscMessage) TargetIDs() []string {
	ts := m.TargetList()
	if len(ts) == 0 {
		return nil
	}
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

type Execution struct {
	ID             string     `json:"id"`
	Discussion     string     `json:"discussion"`
	Member         string     `json:"member"`
	Message        string     `json:"message"`
	RetryOf        string     `json:"retryOf,omitempty"`
	State          string     `json:"state"`
	Reason         string     `json:"reason,omitempty"`
	TaskID         string     `json:"taskId,omitempty"`
	Worker         string     `json:"worker,omitempty"`
	Agent          string     `json:"agent"`
	Model          string     `json:"model,omitempty"`
	Effort         string     `json:"effort,omitempty"`
	WorkspaceID    string     `json:"workspaceId"`
	WorkspaceLabel string     `json:"workspaceLabel,omitempty"`
	ConfigVersion  int64      `json:"configVersion"`
	Confirmed      bool       `json:"confirmed,omitempty"`
	ContextLen     int        `json:"contextLen"`
	Acked          int        `json:"acked"`
	Reply          string     `json:"reply,omitempty"`
	Rev            int64      `json:"rev"`
	CreatedAt      time.Time  `json:"createdAt"`
	StartedAt      *time.Time `json:"startedAt,omitempty"`
	EndedAt        *time.Time `json:"endedAt,omitempty"`
	Owner          string     `json:"owner,omitempty"` // 执行设备（拥有者的安装身份），空是房主
	Generation     int64      `json:"generation,omitempty"`
	// Root 是这条链最初那一轮用户请求的执行（成员互相 @ 出来的轮次才有），Depth 是转了几层（用户的请求是 0）
	Root         string `json:"root,omitempty"`
	Depth        int    `json:"depth,omitempty"`
	QueueOrder   int64  `json:"queueOrder,omitempty"`   // 手动调整后的排队顺序键（0 表示按 created_at）
	CallerOpenID string `json:"callerOpenId,omitempty"` // 触发本轮的飞书用户 open_id（本地桌面发起为空）
	CallerAppID  string `json:"callerAppId,omitempty"`  // 触发本轮的外部机器人 app_id（仅外部 bot 触发时非空）
	Trust        string `json:"trust,omitempty"`        // 本轮不可变信任级别：owner | system | external
}

// --- 扫描

const discCols = `key,host,local_id,title,description,project_id,project_name,project_path,workspace_id,status,rev,msg_seq,changed,created_at,archived_at,summary,summary_seq,summary_by,summary_at,bot_id,workspace_pinned,parent_key,queue_paused,queue_pause_reason,queue_pause_error`

func scanDiscussion(row interface{ Scan(...any) error }) (Discussion, error) {
	var d Discussion
	var created, summaryAt int64
	var archived sql.NullInt64
	var workspacePinned, queuePaused int
	err := row.Scan(&d.Key, &d.Host, &d.LocalID, &d.Title, &d.Description, &d.ProjectID, &d.ProjectName, &d.ProjectPath, &d.WorkspaceID,
		&d.Status, &d.Rev, &d.MsgSeq, &d.Changed, &created, &archived, &d.Summary, &d.SummarySeq, &d.SummaryBy, &summaryAt,
		&d.BotID, &workspacePinned, &d.ParentKey, &queuePaused, &d.QueuePauseReason, &d.QueuePauseError)
	if errors.Is(err, sql.ErrNoRows) {
		return d, ErrNotFound
	}
	if summaryAt > 0 {
		at := fromMS(summaryAt)
		d.SummaryAt = &at
	}
	d.WorkspacePinned = workspacePinned != 0
	d.QueuePaused = queuePaused != 0
	d.CreatedAt = fromMS(created)
	d.ArchivedAt = optTime(archived)
	return d, err
}

const memberCols = `id,discussion,name,agent,model,effort,workspace_id,workspace_label,config_version,task_id,worker,worker_config,paused,recv_seq,removed_at,rev,created_at,owner,generation,bot_id,permission,sandbox,native_agent,native_session_id,native_transcript_path,native_cwd,native_sync_session_id,native_sync_turn_key,native_sync_offset,apply_pending`

func scanMember(row interface{ Scan(...any) error }) (Member, error) {
	var m Member
	var created int64
	var removed sql.NullInt64
	var applyPending int
	err := row.Scan(&m.ID, &m.Discussion, &m.Name, &m.Agent, &m.Model, &m.Effort, &m.WorkspaceID, &m.WorkspaceLabel, &m.ConfigVersion,
		&m.TaskID, &m.Worker, &m.WorkerConfig, &m.Paused, &m.RecvSeq, &removed, &m.Rev, &created, &m.Owner, &m.Generation, &m.BotID, &m.Permission, &m.Sandbox,
		&m.NativeAgent, &m.NativeSessionID, &m.NativeTranscriptPath, &m.NativeCWD, &m.NativeSyncSessionID, &m.NativeSyncTurnKey, &m.NativeSyncOffset, &applyPending)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	m.ApplyPending = applyPending != 0
	m.CreatedAt = fromMS(created)
	m.RemovedAt = optTime(removed)
	return m, err
}

const dmsgCols = `id,discussion,seq,kind,author_member,author_name,author_agent,body,quote,target,target_name,execution,question,report,outcome,attachments,client_id,key_at,rev,created_at,author_id,key_by,choices,targets,multi,card_json`

func scanDiscMessage(row interface{ Scan(...any) error }) (DiscMessage, error) {
	var m DiscMessage
	var created int64
	var key sql.NullInt64
	var atts, choices, targets, cardRaw string
	err := row.Scan(&m.ID, &m.Discussion, &m.Seq, &m.Kind, &m.AuthorMember, &m.AuthorName, &m.AuthorAgent, &m.Body, &m.Quote, &m.Target, &m.TargetName,
		&m.Execution, &m.Question, &m.Report, &m.Outcome, &atts, &m.ClientID, &key, &m.Rev, &created, &m.AuthorID, &m.KeyBy, &choices, &targets, &m.Multi, &cardRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return m, ErrNotFound
	}
	if atts != "" {
		json.Unmarshal([]byte(atts), &m.Attachments)
	}
	if choices != "" {
		json.Unmarshal([]byte(choices), &m.Choices)
	}
	if targets != "" {
		json.Unmarshal([]byte(targets), &m.Targets)
	}
	if cardRaw != "" {
		var card ExternalCard
		if json.Unmarshal([]byte(cardRaw), &card) == nil {
			NormalizeExternalCard(&card)
			m.Card = &card
		}
	}
	m.CreatedAt = fromMS(created)
	m.KeyAt = optTime(key)
	return m, err
}

const execCols = `id,discussion,member,message,retry_of,state,reason,task_id,worker,agent,model,effort,workspace_id,workspace_label,config_version,confirmed,length(CAST(context AS BLOB)),acked,reply,rev,created_at,started_at,ended_at,owner,generation,root,depth,queue_order,caller_open_id,caller_app_id,trust`

const execQueueOrderSQL = `CASE WHEN queue_order > 0 THEN queue_order ELSE created_at END, created_at, rowid`

func scanExecution(row interface{ Scan(...any) error }) (Execution, error) {
	var x Execution
	var created int64
	var started, ended sql.NullInt64
	err := row.Scan(&x.ID, &x.Discussion, &x.Member, &x.Message, &x.RetryOf, &x.State, &x.Reason, &x.TaskID, &x.Worker, &x.Agent, &x.Model, &x.Effort,
		&x.WorkspaceID, &x.WorkspaceLabel, &x.ConfigVersion, &x.Confirmed, &x.ContextLen, &x.Acked, &x.Reply, &x.Rev, &created, &started, &ended, &x.Owner, &x.Generation, &x.Root, &x.Depth, &x.QueueOrder, &x.CallerOpenID, &x.CallerAppID, &x.Trust)
	if errors.Is(err, sql.ErrNoRows) {
		return x, ErrNotFound
	}
	x.CreatedAt = fromMS(created)
	x.StartedAt, x.EndedAt = optTime(started), optTime(ended)
	return x, err
}

func optTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := fromMS(v.Int64)
	return &t
}

type querier interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func collect[T any](q querier, scan func(interface{ Scan(...any) error }) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func collectContext[T any](ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, scan func(interface{ Scan(...any) error }) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// withTx 在一个事务里跑 fn，fn 返回错误就回滚。
func (s *Store) withTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// bump 推进全局变更序号和这个讨论的版本，返回新版本；同一事务里改动的行都记这个版本。
func bump(tx querier, key string) (int64, error) {
	var seq, rev int64
	if err := tx.QueryRow(`INSERT INTO disc_meta(k,v) VALUES('seq',1) ON CONFLICT(k) DO UPDATE SET v=v+1 RETURNING v`).Scan(&seq); err != nil {
		return 0, err
	}
	err := tx.QueryRow(`UPDATE discussions SET rev=rev+1, changed=? WHERE key=? RETURNING rev`, seq, key).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	return rev, err
}

// DiscussionSeq 是全局变更序号：界面看它没变就不重取列表。
func (s *Store) DiscussionSeq() (int64, error) {
	return s.DiscussionSeqContext(context.Background())
}

func (s *Store) DiscussionSeqContext(ctx context.Context) (int64, error) {
	var v int64
	err := s.reader().QueryRowContext(ctx, `SELECT v FROM disc_meta WHERE k='seq'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return v, err
}

// --- 讨论

// DiscussionByClientID 按客户端幂等键查已创建的讨论，用于重试时跳过重复建 worktree。
func (s *Store) DiscussionByClientID(client string) (Discussion, error) {
	if client == "" {
		return Discussion{}, ErrNotFound
	}
	var key string
	err := s.reader().QueryRow(`SELECT key FROM discussions WHERE client_id=?`, client).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return Discussion{}, ErrNotFound
	}
	if err != nil {
		return Discussion{}, err
	}
	return s.Discussion(key)
}

// CreateDiscussion 新建讨论，返回它的 key。client 是客户端的请求 ID（手机应答丢了用同一个 ID 重试）：
// 这个 ID 已经建过讨论时不再建，返回那一条的 key。client_id 只在本机去重，不同步、不给客户端。
func (s *Store) CreateDiscussion(d Discussion, client string) (string, error) {
	key := d.Key
	err := s.withTx(func(tx *sql.Tx) error {
		if client != "" {
			err := tx.QueryRow(`SELECT key FROM discussions WHERE client_id=?`, client).Scan(&key)
			if err == nil {
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		var wsPinned int
		if d.WorkspacePinned {
			wsPinned = 1
		}
		if _, err := tx.Exec(`INSERT INTO discussions(key,host,local_id,title,description,project_id,project_name,project_path,workspace_id,status,created_at,client_id,bot_id,workspace_pinned,parent_key) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			d.Key, d.Host, d.LocalID, d.Title, d.Description, d.ProjectID, d.ProjectName, d.ProjectPath, d.WorkspaceID, DiscussionActive, ms(d.CreatedAt), client, d.BotID, wsPinned, d.ParentKey); err != nil {
			if isUnique(err) {
				return fmt.Errorf("%w: discussion id collision", ErrConflict)
			}
			return err
		}
		_, err := bump(tx, d.Key)
		return err
	})
	return key, err
}

// UpdateDiscussion 改标题、描述和默认工作区；归档的讨论只读。
func (s *Store) UpdateDiscussion(key, title, desc, workspaceID string) error {
	return s.withTx(func(tx *sql.Tx) error {
		if err := activeDiscussion(tx, key); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE discussions SET title=?, description=?, workspace_id=? WHERE key=?`, title, desc, workspaceID, key); err != nil {
			return err
		}
		_, err := bump(tx, key)
		return err
	})
}

// UpdateDiscussionWorkspace 跨项目切换活跃讨论的工作项目与工作区，并记录是否由用户手动指定。
func (s *Store) UpdateDiscussionWorkspace(key, projectID, projectName, projectPath, workspaceID string, pinned bool) error {
	return s.withTx(func(tx *sql.Tx) error {
		if err := activeDiscussion(tx, key); err != nil {
			return err
		}
		wsPinned := 0
		if pinned {
			wsPinned = 1
		}
		if _, err := tx.Exec(`UPDATE discussions SET project_id=?, project_name=?, project_path=?, workspace_id=?, workspace_pinned=? WHERE key=?`,
			projectID, projectName, projectPath, workspaceID, wsPinned, key); err != nil {
			return err
		}
		_, err := bump(tx, key)
		return err
	})
}

// ActiveBotChat 返回指定全局机器人最近活跃的一条本机 1:1 专属直聊。
func (s *Store) ActiveBotChat(botID string) (Discussion, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return Discussion{}, ErrNotFound
	}
	return scanDiscussion(s.reader().QueryRow(`SELECT `+discCols+` FROM discussions WHERE bot_id=? AND status=? ORDER BY changed DESC, created_at DESC LIMIT 1`, botID, DiscussionActive))
}

// ActiveBotChats 返回指定全局机器人名下全部活跃的本机并行 1:1 会话（按最近变更倒序）。
func (s *Store) ActiveBotChats(botID string) ([]Discussion, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return nil, nil
	}
	rows, err := s.reader().Query(`SELECT `+discCols+` FROM discussions WHERE bot_id=? AND status=? ORDER BY changed DESC, created_at DESC`, botID, DiscussionActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Discussion, 0)
	for rows.Next() {
		d, err := scanDiscussion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// EarliestBotChatKey 返回指定机器人名下最早创建的活跃 1:1 会话 key（同毫秒按插入顺序 rowid 决胜）。
func (s *Store) EarliestBotChatKey(botID string) (string, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return "", nil
	}
	var key string
	err := s.reader().QueryRow(`SELECT key FROM discussions WHERE bot_id=? AND status=? ORDER BY created_at ASC, rowid ASC LIMIT 1`, botID, DiscussionActive).Scan(&key)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return key, err
}

// recordBotSessionRef 将机器人与底层原生会话的关联持久化到只增表 bot_session_refs，
// 防止常驻进程重启执行 PruneTerminals / DeleteEndedTerminals 后丢失历史归属。
func (s *Store) recordBotSessionRef(botID, sessionID, transcriptPath string) {
	botID = strings.TrimSpace(botID)
	sessionID = strings.TrimSpace(sessionID)
	transcriptPath = strings.TrimSpace(transcriptPath)
	if botID == "" || (sessionID == "" && transcriptPath == "") {
		return
	}
	_, _ = s.db.Exec(
		`INSERT OR IGNORE INTO bot_session_refs(bot_id, session_id, transcript_path, created_at) VALUES(?,?,?,?)`,
		botID, sessionID, transcriptPath, ms(time.Now()),
	)
}

// recordBotSessionRefForTerminal 根据终端及其关联任务上的 bot_id 补记一条持久化机器人会话引用。
func (s *Store) recordBotSessionRefForTerminal(termID, sessionID string) {
	termID = strings.TrimSpace(termID)
	sessionID = strings.TrimSpace(sessionID)
	if termID == "" || sessionID == "" {
		return
	}
	var termBot string
	if err := s.reader().QueryRow(`SELECT bot_id FROM terminals WHERE id=?`, termID).Scan(&termBot); err == nil && termBot != "" {
		s.recordBotSessionRef(termBot, sessionID, "")
	}
	rows, err := s.reader().Query(`SELECT DISTINCT bot_id FROM tasks WHERE worker=? AND bot_id != ''`, termID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var bid string
			if rows.Scan(&bid) == nil && bid != "" {
				s.recordBotSessionRef(bid, sessionID, "")
			}
		}
	}
}

// BotSessionRefs 返回指定机器人（或 allBots=true 时全部机器人）在历史记录中关联的底层原生会话 ID 与 transcript 路径，
// 汇总持久化表 bot_session_refs、disc_members（含已归档会话）、terminals 与 tasks 四处来源，供 history.list / history.search 精准按机器人筛选。
func (s *Store) BotSessionRefs(ctx context.Context, botID string, allBots bool) (sessionIDs, paths []string, err error) {
	botID = strings.TrimSpace(botID)
	if botID == "" && !allBots {
		return nil, nil, nil
	}
	idSet := map[string]struct{}{}
	pathSet := map[string]struct{}{}
	addID := func(v string) {
		if v = strings.TrimSpace(v); v != "" {
			idSet[v] = struct{}{}
		}
	}
	addPath := func(v string) {
		if v = strings.TrimSpace(v); v != "" {
			pathSet[v] = struct{}{}
		}
	}
	rdb := s.reader()
	queryPair := func(q string, args ...any) error {
		rows, qerr := rdb.QueryContext(ctx, q, args...)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var a, b string
			if serr := rows.Scan(&a, &b); serr != nil {
				return serr
			}
			addID(a)
			addPath(b)
		}
		return rows.Err()
	}
	queryOne := func(q string, args ...any) error {
		rows, qerr := rdb.QueryContext(ctx, q, args...)
		if qerr != nil {
			return qerr
		}
		defer rows.Close()
		for rows.Next() {
			var a string
			if serr := rows.Scan(&a); serr != nil {
				return serr
			}
			addID(a)
		}
		return rows.Err()
	}

	if allBots {
		if err = queryPair(`SELECT session_id, transcript_path FROM bot_session_refs WHERE bot_id != ''`); err != nil {
			return nil, nil, err
		}
		if err = queryPair(`SELECT m.native_session_id, m.native_transcript_path FROM disc_members m
			LEFT JOIN discussions d ON d.key = m.discussion
			WHERE (m.bot_id != '' OR d.bot_id != '') AND (m.native_session_id != '' OR m.native_transcript_path != '')`); err != nil {
			return nil, nil, err
		}
		if err = queryOne(`SELECT session_id FROM terminals WHERE bot_id != '' AND session_id != ''`); err != nil {
			return nil, nil, err
		}
		if err = queryOne(`SELECT t.session_id FROM tasks tk JOIN terminals t ON t.id = tk.worker WHERE tk.bot_id != '' AND t.session_id != ''`); err != nil {
			return nil, nil, err
		}
	} else {
		if err = queryPair(`SELECT session_id, transcript_path FROM bot_session_refs WHERE bot_id = ?`, botID); err != nil {
			return nil, nil, err
		}
		if err = queryPair(`SELECT m.native_session_id, m.native_transcript_path FROM disc_members m
			LEFT JOIN discussions d ON d.key = m.discussion
			WHERE (m.bot_id = ? OR d.bot_id = ?) AND (m.native_session_id != '' OR m.native_transcript_path != '')`, botID, botID); err != nil {
			return nil, nil, err
		}
		if err = queryOne(`SELECT session_id FROM terminals WHERE bot_id = ? AND session_id != ''`, botID); err != nil {
			return nil, nil, err
		}
		if err = queryOne(`SELECT t.session_id FROM tasks tk JOIN terminals t ON t.id = tk.worker WHERE tk.bot_id = ? AND t.session_id != ''`, botID); err != nil {
			return nil, nil, err
		}
	}
	for id := range idSet {
		sessionIDs = append(sessionIDs, id)
	}
	for p := range pathSet {
		paths = append(paths, p)
	}
	slices.Sort(sessionIDs)
	slices.Sort(paths)
	return sessionIDs, paths, nil
}

// SetDiscussionBot 将已有活跃讨论标记为指定机器人的 1:1 专属直聊（供飞书单聊与桌面直聊合并）。
func (s *Store) SetDiscussionBot(key, botID string) error {
	return s.withTx(func(tx *sql.Tx) error {
		if err := activeDiscussion(tx, key); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE discussions SET bot_id=? WHERE key=?`, strings.TrimSpace(botID), key); err != nil {
			return err
		}
		_, err := bump(tx, key)
		return err
	})
}

func (s *Store) Discussion(key string) (Discussion, error) {
	return scanDiscussion(s.reader().QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, key))
}

// FindDiscussion 按 roomKey 或讨论 ID 找。
func (s *Store) FindDiscussion(sel string) (Discussion, error) {
	return scanDiscussion(s.reader().QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=? OR local_id=? LIMIT 1`, sel, sel))
}

func (s *Store) Discussions() ([]Discussion, error) {
	return s.DiscussionsContext(context.Background())
}

func (s *Store) DiscussionsContext(ctx context.Context) ([]Discussion, error) {
	return collectContext(ctx, s.reader(), scanDiscussion, `SELECT `+discCols+` FROM discussions ORDER BY created_at`)
}

func activeDiscussion(tx querier, key string) error {
	var status string
	err := tx.QueryRow(`SELECT status FROM discussions WHERE key=?`, key).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status != DiscussionActive {
		return ErrArchived
	}
	return nil
}

// MemberBrief 是列表卡片上用来叠放头像的活跃成员摘要。
type MemberBrief struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Agent  string `json:"agent,omitempty"`
	BotID  string `json:"botId,omitempty"`
	Color  int    `json:"color,omitempty"`
	Avatar string `json:"avatar,omitempty"`
}

// DiscussionSummary 是列表里的一行：最近一条消息、待回答的问题、进行中和排队的请求。
type DiscussionSummary struct {
	Discussion
	Last       *DiscMessage  `json:"last,omitempty"`
	Questions  int           `json:"questions"`
	Active     int           `json:"active"`
	Pending    int           `json:"pending"`
	Members    int           `json:"members"`
	MemberList []MemberBrief `json:"memberList,omitempty"`
	// PendingPerms 是该讨论本机活跃 worker 上挂起等待裁决的工具权限审批数（由常驻进程实时汇总填充）。
	PendingPerms int `json:"pendingPerms,omitempty"`
	// LiveWaiting 是该讨论本机活跃 worker 处于终端等待态（非挂起权限审批，如原生提问/确认）的数量（由常驻进程实时汇总填充）。
	LiveWaiting int `json:"liveWaiting,omitempty"`
}

func (s *Store) DiscussionSummaries() ([]DiscussionSummary, error) {
	return s.DiscussionSummariesContext(context.Background())
}

func (s *Store) DiscussionSummariesContext(ctx context.Context) ([]DiscussionSummary, error) {
	ds, err := s.DiscussionsContext(ctx)
	if err != nil {
		return nil, err
	}
	rdb := s.reader()
	out := make([]DiscussionSummary, 0, len(ds))
	for _, d := range ds {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		x := DiscussionSummary{Discussion: d}
		if m, err := scanDiscMessage(rdb.QueryRowContext(ctx, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? ORDER BY seq DESC LIMIT 1`, d.Key)); err == nil {
			x.Last = &m
		}
		rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM disc_messages q WHERE q.discussion=? AND q.kind='question'
			AND NOT EXISTS (SELECT 1 FROM disc_messages a WHERE a.discussion=q.discussion AND a.question=q.question AND a.kind='answer')
			AND EXISTS (SELECT 1 FROM disc_executions x WHERE x.id=q.execution AND x.state='waiting' AND x.owner IN ('', ?))`, d.Key, s.Self()).Scan(&x.Questions)
		rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM disc_executions WHERE discussion=? AND state IN `+inList(activeStates), d.Key).Scan(&x.Active)
		rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM disc_executions WHERE discussion=? AND state IN `+inList(pendingStates), d.Key).Scan(&x.Pending)
		rows, err := rdb.QueryContext(ctx, `SELECT m.id, m.name, m.agent, m.bot_id, COALESCE(b.color, 0), COALESCE(b.avatar, '')
			FROM disc_members m LEFT JOIN bots b ON b.id = m.bot_id
			WHERE m.discussion=? AND m.removed_at IS NULL
			ORDER BY m.created_at ASC, m.rowid ASC`, d.Key)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var mb MemberBrief
			if err := rows.Scan(&mb.ID, &mb.Name, &mb.Agent, &mb.BotID, &mb.Color, &mb.Avatar); err != nil {
				rows.Close()
				return nil, err
			}
			x.MemberList = append(x.MemberList, mb)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
		x.Members = len(x.MemberList)
		var lbBotID, lbChatID, lbChatType string
		if rdb.QueryRowContext(ctx, `SELECT bot_id, chat_id, chat_type FROM lark_bindings WHERE discussion_key=? AND active=1 ORDER BY updated_at DESC LIMIT 1`, d.Key).Scan(&lbBotID, &lbChatID, &lbChatType) == nil {
			x.Lark = true
			x.LarkBotID = lbBotID
			x.LarkChatID = lbChatID
			x.LarkChatType = lbChatType
		}
		out = append(out, x)
	}
	return out, nil
}

// SetArchived 归档或恢复。归档要求没有进行中、排队、等确认、受阻的请求，检查和改状态在同一事务里，
// 和发送、入队互斥（单连接上的事务天然串行）。恢复不重跑旧请求。
func (s *Store) SetArchived(key string, archived bool, at time.Time) error {
	return s.withTx(func(tx *sql.Tx) error {
		d, err := scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, key))
		if err != nil {
			return err
		}
		if archived {
			if d.Status == DiscussionArchived {
				return nil
			}
			var n int
			if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_executions WHERE discussion=? AND state IN `+inList(append(append([]string{}, pendingStates...), activeStates...)), key).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_queued_messages WHERE discussion=? AND state IN ('queued','promoting')`, key).Scan(&n); err != nil {
					return err
				}
			}
			if n > 0 {
				return ErrBusyDiscuss
			}
			_, err = tx.Exec(`UPDATE discussions SET status=?, archived_at=? WHERE key=?`, DiscussionArchived, ms(at), key)
			if err != nil {
				return err
			}
			_, err = tx.Exec(`DELETE FROM disc_native_sync_digests WHERE member_id IN (SELECT id FROM disc_members WHERE discussion=?)`, key)
		} else {
			if d.Status == DiscussionActive {
				return nil
			}
			_, err = tx.Exec(`UPDATE discussions SET status=?, archived_at=NULL WHERE key=?`, DiscussionActive, key)
		}
		if err != nil {
			return err
		}
		_, err = bump(tx, key)
		return err
	})
}

// --- 成员

// AddMemberOnce 向讨论添加成员（client 非空时做幂等防重）。
func (s *Store) AddMemberOnce(m Member, client string) (id string, dup bool, err error) {
	err = s.withTx(func(tx *sql.Tx) error {
		if client != "" {
			old, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE discussion=? AND owner=? AND client_id=?`, m.Discussion, m.Owner, client))
			switch {
			case err == nil:
				if old.RemovedAt != nil || old.Generation != m.Generation {
					return ErrAddGone
				}
				id, dup = old.ID, true
				return nil
			case !errors.Is(err, ErrNotFound):
				return err
			}
		}
		id = m.ID
		return addMember(tx, m, client)
	})
	return id, dup, err
}

func addMember(tx *sql.Tx, m Member, client string) error {
	if err := activeDiscussion(tx, m.Discussion); err != nil {
		return err
	}
	if _, err := scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, m.Discussion)); err != nil {
		return err
	}
	rev, err := bump(tx, m.Discussion)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO disc_members(id,discussion,name,agent,model,effort,workspace_id,workspace_label,config_version,rev,created_at,owner,generation,client_id,bot_id,permission,sandbox) VALUES(?,?,?,?,?,?,?,?,1,?,?,?,?,?,?,?,?)`,
		m.ID, m.Discussion, m.Name, m.Agent, m.Model, m.Effort, m.WorkspaceID, m.WorkspaceLabel, rev, ms(m.CreatedAt), m.Owner, m.Generation, client, m.BotID, m.Permission, m.Sandbox)
	return err
}

func (s *Store) Member(id string) (Member, error) {
	return scanMember(s.reader().QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, id))
}

func (s *Store) Members(key string) ([]Member, error) {
	return collect(s.reader(), scanMember, `SELECT `+memberCols+` FROM disc_members WHERE discussion=? ORDER BY created_at, rowid`, key)
}

// MemberByTask 是绑定着这个任务的成员。
func (s *Store) MemberByTask(taskID string) (Member, error) {
	return scanMember(s.reader().QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE task_id=? AND task_id!=''`, taskID))
}

// MemberByWorker 是当前绑定着这个 worker 终端的活跃成员。
func (s *Store) MemberByWorker(workerID string) (Member, error) {
	if workerID == "" {
		return Member{}, ErrNotFound
	}
	return scanMember(s.reader().QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE worker=? AND worker!='' AND removed_at IS NULL LIMIT 1`, workerID))
}

// ActiveMembers 是所有没移除的成员（调度器逐个看队列）。
func (s *Store) ActiveMembers() ([]Member, error) {
	return collect(s.reader(), scanMember, `SELECT `+memberCols+` FROM disc_members WHERE removed_at IS NULL AND owner IN ('', ?) ORDER BY created_at`, s.Self())
}

// UpdateMember 改成员配置。名字、职责只影响之后的显示和新 worker 的提示；agent、模型、思考深度、工作区、职责
// 变了就把配置版本加一，已有 worker 继续用旧配置，下一个新 worker 才用新的。
func (s *Store) UpdateMember(m Member) (Member, error) {
	return s.updateMember(m, false)
}

// UpdateMemberWithPending 改成员配置；当 applyPending 为 true 且实际运行配置变化时，
// 记下 apply_pending=1，供调度器在当前轮次结束、下轮开始前自动轮换空闲 worker 使其生效。
func (s *Store) UpdateMemberWithPending(m Member, applyPending bool) (Member, error) {
	return s.updateMember(m, applyPending)
}

func (s *Store) updateMember(m Member, applyPending bool) (Member, error) {
	var out Member
	err := s.withTx(func(tx *sql.Tx) error {
		old, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, m.ID))
		if err != nil {
			return err
		}
		if old.RemovedAt != nil {
			return ErrMemberGone
		}
		if err := activeDiscussion(tx, old.Discussion); err != nil {
			return err
		}
		version := old.ConfigVersion
		configChanged := old.Agent != m.Agent || old.Model != m.Model || old.Effort != m.Effort || old.WorkspaceID != m.WorkspaceID || old.BotID != m.BotID || old.Permission != m.Permission || old.Sandbox != m.Sandbox
		// 显式 applyPending（如飞书群/任务权限收紧）同样推进 config_version，确保 ExecStarting 窗口结束后 BindWorker 保留 apply_pending=1。
		if configChanged || (applyPending && m.ApplyPending) {
			version++
		}
		pending := old.ApplyPending
		if applyPending && (m.ApplyPending || configChanged || (old.Worker != "" && version != old.WorkerConfig)) {
			pending = true
		}
		rev, err := bump(tx, old.Discussion)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE disc_members SET name=?, agent=?, model=?, effort=?, workspace_id=?, workspace_label=?, config_version=?, bot_id=?, permission=?, sandbox=?, apply_pending=?,
			native_agent=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_agent END,
			native_session_id=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_session_id END,
			native_transcript_path=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_transcript_path END,
			native_cwd=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_cwd END,
			native_sync_session_id=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_sync_session_id END,
			native_sync_turn_key=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_sync_turn_key END,
			native_sync_offset=CASE WHEN agent!=? OR workspace_id!=? THEN 0 ELSE native_sync_offset END,
			rev=? WHERE id=?`,
			m.Name, m.Agent, m.Model, m.Effort, m.WorkspaceID, m.WorkspaceLabel, version, m.BotID, m.Permission, m.Sandbox, boolInt(pending),
			m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID,
			m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID,
			rev, m.ID); err != nil {
			return err
		}
		if old.Agent != m.Agent || old.WorkspaceID != m.WorkspaceID {
			if _, err := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE member_id=?`, m.ID); err != nil {
				return err
			}
		}
		out, err = scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, m.ID))
		return err
	})
	return out, err
}

func memberBusy(tx querier, memberID string) (bool, error) {
	var n int
	err := tx.QueryRow(`SELECT COUNT(*) FROM disc_executions WHERE member=? AND state IN `+inList(append(append([]string{}, pendingStates...), activeStates...)), memberID).Scan(&n)
	return n > 0, err
}

// RemoveMember 移除成员：有进行中、排队请求或未发预发送草稿时拒绝。保留历史署名，解开 worker 绑定，返回原来绑定的任务和终端，由调用方关掉。
func (s *Store) RemoveMember(id string, at time.Time) (Member, error) {
	old, _, err := s.RemoveMemberWithCleanup(id, false, at)
	return old, err
}

// RemoveMemberWithCleanup 移除成员并返回可从磁盘安全删除的未引用附件 ID 集合：
// force=false 时若成员存在未发预发送草稿返回 ErrBusyMember；force=true 时同步清理该成员的预发送队列项并在队列变空时复位 queue_paused=0。
func (s *Store) RemoveMemberWithCleanup(id string, force bool, at time.Time) (old Member, cleanupAttIDs []string, err error) {
	err = s.withTx(func(tx *sql.Tx) error {
		var err error
		if old, err = scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, id)); err != nil {
			return err
		}
		if old.RemovedAt != nil {
			return nil
		}
		if err := activeDiscussion(tx, old.Discussion); err != nil {
			return err
		}
		if busy, err := memberBusy(tx, id); err != nil {
			return err
		} else if busy {
			return ErrBusyMember
		}
		if !force {
			hasQueued, qerr := hasQueuedMessagesForMembersTx(tx, old.Discussion, []Member{old})
			if qerr != nil {
				return qerr
			}
			if hasQueued {
				return ErrBusyMember
			}
		}
		if cleanupAttIDs, err = deleteMemberQueuedMessagesTx(tx, old.Discussion, old); err != nil {
			return err
		}
		rev, err := bump(tx, old.Discussion)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE disc_members SET removed_at=?, task_id='', worker='', paused='', rev=? WHERE id=?`, ms(at), rev, id)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM disc_native_sync_digests WHERE member_id=?`, id)
		return err
	})
	return old, cleanupAttIDs, err
}

// UpdateMemberApplyNow 在一个事务里：确认成员没有进行中、排队的请求，改配置，解开 worker 绑定。
// 返回改之前的成员（调用方关掉它绑定的终端）和改之后的成员。有请求时什么都不改。
func (s *Store) UpdateMemberApplyNow(m Member) (old, out Member, err error) {
	err = s.withTx(func(tx *sql.Tx) error {
		if old, err = scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, m.ID)); err != nil {
			return err
		}
		if old.RemovedAt != nil {
			return ErrMemberGone
		}
		if err := activeDiscussion(tx, old.Discussion); err != nil {
			return err
		}
		if busy, err := memberBusy(tx, m.ID); err != nil {
			return err
		} else if busy {
			return ErrBusyMember
		}
		version := old.ConfigVersion
		if old.Agent != m.Agent || old.Model != m.Model || old.Effort != m.Effort || old.WorkspaceID != m.WorkspaceID || old.BotID != m.BotID || old.Permission != m.Permission || old.Sandbox != m.Sandbox {
			version++
		}
		rev, err := bump(tx, old.Discussion)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE disc_members SET name=?, agent=?, model=?, effort=?, workspace_id=?, workspace_label=?, config_version=?, bot_id=?, permission=?, sandbox=?, apply_pending=0,
			native_agent=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_agent END,
			native_session_id=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_session_id END,
			native_transcript_path=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_transcript_path END,
			native_cwd=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_cwd END,
			native_sync_session_id=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_sync_session_id END,
			native_sync_turn_key=CASE WHEN agent!=? OR workspace_id!=? THEN '' ELSE native_sync_turn_key END,
			native_sync_offset=CASE WHEN agent!=? OR workspace_id!=? THEN 0 ELSE native_sync_offset END,
			task_id='', worker='', worker_config=0, paused='', rev=? WHERE id=?`,
			m.Name, m.Agent, m.Model, m.Effort, m.WorkspaceID, m.WorkspaceLabel, version, m.BotID, m.Permission, m.Sandbox,
			m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID,
			m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID, m.Agent, m.WorkspaceID,
			rev, m.ID); err != nil {
			return err
		}
		if old.Agent != m.Agent || old.WorkspaceID != m.WorkspaceID {
			if _, err := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE member_id=?`, m.ID); err != nil {
				return err
			}
		}
		out, err = scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, m.ID))
		return err
	})
	return
}

// ReleaseWorker 解开成员和 worker 的绑定（立即应用新配置、重新启动前），要求没有进行中、排队的请求，
// 除非 force（重新启动并继续：队列留着，接着由新 worker 做）。返回原来绑定的成员。
func (s *Store) ReleaseWorker(id string, force bool) (Member, error) {
	var old Member
	err := s.withTx(func(tx *sql.Tx) error {
		var err error
		if old, err = scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, id)); err != nil {
			return err
		}
		if old.RemovedAt != nil {
			return ErrMemberGone
		}
		if err := activeDiscussion(tx, old.Discussion); err != nil {
			return err
		}
		var n int
		states := activeStates
		if !force {
			states = append(append([]string{}, pendingStates...), activeStates...)
		}
		if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_executions WHERE member=? AND state IN `+inList(states), id).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return ErrBusyMember
		}
		rev, err := bump(tx, old.Discussion)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE disc_members SET task_id='', worker='', worker_config=0, apply_pending=0, paused='', rev=? WHERE id=?`, rev, id); err != nil {
			return err
		}
		// 受阻的请求回到队列，由新 worker 接着做
		_, err = tx.Exec(`UPDATE disc_executions SET state='queued', reason='', rev=? WHERE member=? AND state='blocked'`, rev, id)
		return err
	})
	return old, err
}

// ReclaimIdleMemberWorker 在单事务内二次确认成员无进行中/排队轮次且 worker 与预期一致后，
// 原子解绑空闲 worker（不限讨论是否已归档、不置 paused、不触发 ExecBlocked）。
func (s *Store) ReclaimIdleMemberWorker(memberID, expectedWorker string) (Member, bool, error) {
	var old Member
	reclaimed := false
	err := s.withTx(func(tx *sql.Tx) error {
		var err error
		if old, err = scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, memberID)); err != nil {
			if errors.Is(err, ErrNotFound) {
				return nil
			}
			return err
		}
		if old.RemovedAt != nil || old.Worker == "" || old.Worker != expectedWorker {
			return nil
		}
		var busy int
		states := append(append([]string{}, pendingStates...), activeStates...)
		if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_executions WHERE member=? AND state IN `+inList(states), memberID).Scan(&busy); err != nil {
			return err
		}
		if busy > 0 {
			return nil
		}
		if old.TaskID != "" {
			var taskStatus string
			if err := tx.QueryRow(`SELECT status FROM tasks WHERE id=?`, old.TaskID).Scan(&taskStatus); err == nil && taskStatus == TaskRunning {
				return nil
			}
		}
		rev, err := bump(tx, old.Discussion)
		if err != nil {
			return err
		}
		res, err := tx.Exec(`UPDATE disc_members SET task_id='', worker='', worker_config=0, apply_pending=0, rev=? WHERE id=? AND worker=?`, rev, memberID, expectedWorker)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			reclaimed = true
		}
		return nil
	})
	return old, reclaimed, err
}

// UpdateMemberNativeSession 持久化成员最近一次原生会话锚点（用于空闲 PTY 回收/重启后 --resume 懒恢复）。
// 该字段仅本机调度使用，不推进讨论 rev。
func (s *Store) UpdateMemberNativeSession(memberID, agentName, sessionID, transcriptPath, cwd string) error {
	if memberID == "" || sessionID == "" {
		return nil
	}
	_, err := s.db.Exec(`UPDATE disc_members
		SET native_agent=?, native_session_id=?,
		    native_transcript_path=CASE WHEN ? != '' THEN ? ELSE native_transcript_path END,
		    native_cwd=CASE WHEN ? != '' THEN ? ELSE native_cwd END
		WHERE id=? AND removed_at IS NULL
		  AND (native_agent!=? OR native_session_id!=? OR (? != '' AND native_transcript_path!=?) OR (? != '' AND native_cwd!=?))`,
		agentName, sessionID, transcriptPath, transcriptPath, cwd, cwd,
		memberID, agentName, sessionID, transcriptPath, transcriptPath, cwd, cwd)
	if err == nil {
		var mBot, dBot string
		if qerr := s.reader().QueryRow(`SELECT m.bot_id, COALESCE(d.bot_id, '') FROM disc_members m LEFT JOIN discussions d ON d.key = m.discussion WHERE m.id=?`, memberID).Scan(&mBot, &dBot); qerr == nil {
			if bid := mBot; bid != "" {
				s.recordBotSessionRef(bid, sessionID, transcriptPath)
			} else if dBot != "" {
				s.recordBotSessionRef(dBot, sessionID, transcriptPath)
			}
		}
	}
	return err
}

// ReleaseDeadNativeWorker 在原生机器人会话的旧 PTY 已退出但队列仍有待发消息时，
// 仅清空失活的 task_id/worker 绑定并保留 native_* 锚点与 queued 轮次，让下一拍 startRound 自动 --resume。
func (s *Store) ReleaseDeadNativeWorker(memberID, expectedTaskID string) (bool, error) {
	released := false
	err := s.withTx(func(tx *sql.Tx) error {
		var active int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_executions WHERE member=? AND state IN `+inList(activeStates), memberID).Scan(&active); err != nil {
			return err
		}
		if active > 0 {
			return nil
		}
		res, err := tx.Exec(`UPDATE disc_members SET task_id='', worker='', worker_config=0, apply_pending=0 WHERE id=? AND task_id=? AND removed_at IS NULL`, memberID, expectedTaskID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			released = true
		}
		return nil
	})
	return released, err
}

// MembersWithWorkers 返回全部仍绑定着 worker 终端的成员（含已归档讨论），供空闲回收巡检使用。
func (s *Store) MembersWithWorkers() ([]Member, error) {
	return collect(s.reader(), scanMember, `SELECT `+memberCols+` FROM disc_members WHERE removed_at IS NULL AND worker!='' ORDER BY created_at, rowid`)
}

// LastExecEndedAt 返回该成员最近一轮已结束执行的结束时间（无记录返回零值）。
func (s *Store) LastExecEndedAt(memberID string) (time.Time, error) {
	var ended sql.NullInt64
	err := s.reader().QueryRow(`SELECT MAX(ended_at) FROM disc_executions WHERE member=? AND ended_at IS NOT NULL`, memberID).Scan(&ended)
	if err != nil || !ended.Valid {
		return time.Time{}, err
	}
	return fromMS(ended.Int64), nil
}

// SetMemberPaused 暂停或恢复成员的队列（reason 为空是恢复）。
func (s *Store) SetMemberPaused(id, reason string) error {
	return s.withTx(func(tx *sql.Tx) error {
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, id))
		if err != nil {
			return err
		}
		if m.Paused == reason {
			return nil
		}
		rev, err := bump(tx, m.Discussion)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE disc_members SET paused=?, rev=? WHERE id=?`, reason, rev, id)
		return err
	})
}

// HasCollabPeople 局域网协作已下线，恒返回 false。
func (s *Store) HasCollabPeople(key string) (bool, error) {
	return false, nil
}

// ArchiveAndDrainDiscussion 在单个写事务内原子终止讨论的全部排队与在途轮次（含尚未绑定 TaskID 的 starting）、
// 结束关联任务、清空全部预发送队列与召回记录、解绑全部活跃成员 worker 并归档讨论，防止分步执行期间新消息插队触发 ErrBusyDiscuss。
// 返回的 cleanupAttIDs 是可由调用方在事务外安全清理的未引用附件 ID 列表。
func (s *Store) ArchiveAndDrainDiscussion(key, reason string, at time.Time) (stoppedExecs []Execution, workers []string, cleanupAttIDs []string, err error) {
	err = s.withTx(func(tx *sql.Tx) error {
		d, derr := scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, key))
		if derr != nil {
			return derr
		}
		if d.Status == DiscussionArchived {
			return nil
		}
		workerSet := map[string]bool{}
		addWorker := func(w string) {
			if w != "" && !workerSet[w] {
				workerSet[w] = true
				workers = append(workers, w)
			}
		}
		allStates := append(append([]string{}, pendingStates...), activeStates...)
		xs, qerr := collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE discussion=? AND state IN `+inList(allStates)+` ORDER BY created_at, rowid`, key)
		if qerr != nil {
			return qerr
		}
		rev, berr := bump(tx, key)
		if berr != nil {
			return berr
		}
		for _, x := range xs {
			nextState := ExecStopped
			if ExecPending(x.State) {
				nextState = ExecCancelled
			}
			if _, uerr := tx.Exec(`UPDATE disc_executions SET state=?, reason=?, ended_at=?, rev=? WHERE id=?`, nextState, reason, ms(at), rev, x.ID); uerr != nil {
				return uerr
			}
			if x.TaskID != "" {
				if _, terr := tx.Exec(`UPDATE tasks SET status=?, summary='', report='', ended_at=? WHERE id=? AND status='running'`, TaskStopped, ms(at), x.TaskID); terr != nil {
					return terr
				}
			}
			addWorker(x.Worker)
			x.State = nextState
			x.Reason = reason
			t := at
			x.EndedAt = &t
			x.Rev = rev
			stoppedExecs = append(stoppedExecs, x)
		}
		msList, merr := collect(tx, scanMember, `SELECT `+memberCols+` FROM disc_members WHERE discussion=? AND removed_at IS NULL`, key)
		if merr != nil {
			return merr
		}
		for _, m := range msList {
			addWorker(m.Worker)
			if m.TaskID != "" {
				if _, terr := tx.Exec(`UPDATE tasks SET status=?, summary='', report='', ended_at=? WHERE id=? AND status='running'`, TaskStopped, ms(at), m.TaskID); terr != nil {
					return terr
				}
			}
		}
		if _, uerr := tx.Exec(`UPDATE disc_members SET task_id='', worker='', worker_config=0, apply_pending=0, paused='', rev=? WHERE discussion=? AND removed_at IS NULL`, rev, key); uerr != nil {
			return uerr
		}
		if _, uerr := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE member_id IN (SELECT id FROM disc_members WHERE discussion=?)`, key); uerr != nil {
			return uerr
		}
		if cleanupAttIDs, derr = deleteAllDiscQueuedMessagesTx(tx, key); derr != nil {
			return derr
		}
		_, uerr := tx.Exec(`UPDATE discussions SET status=?, archived_at=?, queue_paused=0, queue_pause_reason='', queue_pause_error='' WHERE key=?`, DiscussionArchived, ms(at), key)
		return uerr
	})
	return stoppedExecs, workers, cleanupAttIDs, err
}

// DrainMemberForReset 在单个写事务内仅终止单个成员的排队与在途轮次（含无 TaskID 的 starting）、
// 清理归属该成员的预发送队列项、结束其关联任务并释放 worker（不标记 paused，不归档讨论、不触碰同群其他成员），供共享群聊 /new 使用。
func (s *Store) DrainMemberForReset(memberID, reason string, at time.Time) (stoppedExecs []Execution, workers []string, cleanupAttIDs []string, err error) {
	err = s.withTx(func(tx *sql.Tx) error {
		m, merr := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, memberID))
		if merr != nil {
			return merr
		}
		if m.RemovedAt != nil {
			return ErrMemberGone
		}
		if aerr := activeDiscussion(tx, m.Discussion); aerr != nil {
			return aerr
		}
		workerSet := map[string]bool{}
		addWorker := func(w string) {
			if w != "" && !workerSet[w] {
				workerSet[w] = true
				workers = append(workers, w)
			}
		}
		allStates := append(append([]string{}, pendingStates...), activeStates...)
		xs, qerr := collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE member=? AND state IN `+inList(allStates)+` ORDER BY created_at, rowid`, memberID)
		if qerr != nil {
			return qerr
		}
		rev, berr := bump(tx, m.Discussion)
		if berr != nil {
			return berr
		}
		for _, x := range xs {
			nextState := ExecStopped
			if ExecPending(x.State) {
				nextState = ExecCancelled
			}
			if _, uerr := tx.Exec(`UPDATE disc_executions SET state=?, reason=?, ended_at=?, rev=? WHERE id=?`, nextState, reason, ms(at), rev, x.ID); uerr != nil {
				return uerr
			}
			if x.TaskID != "" {
				if _, terr := tx.Exec(`UPDATE tasks SET status=?, summary='', report='', ended_at=? WHERE id=? AND status='running'`, TaskStopped, ms(at), x.TaskID); terr != nil {
					return terr
				}
			}
			addWorker(x.Worker)
			x.State = nextState
			x.Reason = reason
			t := at
			x.EndedAt = &t
			x.Rev = rev
			stoppedExecs = append(stoppedExecs, x)
		}
		addWorker(m.Worker)
		if m.TaskID != "" {
			if _, terr := tx.Exec(`UPDATE tasks SET status=?, summary='', report='', ended_at=? WHERE id=? AND status='running'`, TaskStopped, ms(at), m.TaskID); terr != nil {
				return terr
			}
		}
		if cleanupAttIDs, merr = deleteMemberQueuedMessagesTx(tx, m.Discussion, m); merr != nil {
			return merr
		}
		_, uerr := tx.Exec(`UPDATE disc_members SET task_id='', worker='', worker_config=0, apply_pending=0, paused='', rev=? WHERE id=?`, rev, memberID)
		if uerr != nil {
			return uerr
		}
		_, uerr = tx.Exec(`DELETE FROM disc_native_sync_digests WHERE member_id=?`, memberID)
		return uerr
	})
	return stoppedExecs, workers, cleanupAttIDs, err
}

// RestartDiscussionSessions 在单写事务内原地重启讨论中指定成员的会话：解绑旧 worker 并清空原生会话锚点，
// 保留讨论活跃状态、历史消息、recv_seq 与飞书绑定。force=false 时若有在途或排队请求返回 ErrBusyMember，
// 若存在未发预发送队列项返回 ErrBusyDiscuss；force=true 时同步中止对应在途/排队请求并清理预发送队列项。
func (s *Store) RestartDiscussionSessions(discKey string, memberIDs []string, force bool, reason string, at time.Time) (stoppedExecs []Execution, workers []string, cleared []Member, cleanupAttIDs []string, err error) {
	if len(memberIDs) == 0 {
		return nil, nil, nil, nil, nil
	}
	err = s.withTx(func(tx *sql.Tx) error {
		if aerr := activeDiscussion(tx, discKey); aerr != nil {
			return aerr
		}
		seen := map[string]bool{}
		targets := make([]Member, 0, len(memberIDs))
		for _, id := range memberIDs {
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			m, merr := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, id))
			if merr != nil {
				return merr
			}
			if m.RemovedAt != nil {
				return ErrMemberGone
			}
			if m.Discussion != discKey {
				return fmt.Errorf("member %s not in discussion", id)
			}
			targets = append(targets, m)
		}
		if len(targets) == 0 {
			return nil
		}
		allStates := append(append([]string{}, pendingStates...), activeStates...)
		if !force {
			for _, m := range targets {
				var n int
				if qerr := tx.QueryRow(`SELECT COUNT(*) FROM disc_executions WHERE member=? AND state IN `+inList(allStates), m.ID).Scan(&n); qerr != nil {
					return qerr
				}
				if n > 0 {
					return ErrBusyMember
				}
			}
			hasQueued, qerr := hasQueuedMessagesForMembersTx(tx, discKey, targets)
			if qerr != nil {
				return qerr
			}
			if hasQueued {
				return ErrBusyDiscuss
			}
		}
		rev, berr := bump(tx, discKey)
		if berr != nil {
			return berr
		}
		workerSet := map[string]bool{}
		addWorker := func(w string) {
			if w != "" && !workerSet[w] {
				workerSet[w] = true
				workers = append(workers, w)
			}
		}
		for _, m := range targets {
			if force {
				xs, qerr := collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE member=? AND state IN `+inList(allStates)+` ORDER BY created_at, rowid`, m.ID)
				if qerr != nil {
					return qerr
				}
				for _, x := range xs {
					nextState := ExecStopped
					if ExecPending(x.State) {
						nextState = ExecCancelled
					}
					if _, uerr := tx.Exec(`UPDATE disc_executions SET state=?, reason=?, ended_at=?, rev=? WHERE id=?`, nextState, reason, ms(at), rev, x.ID); uerr != nil {
						return uerr
					}
					if x.TaskID != "" {
						if _, terr := tx.Exec(`UPDATE tasks SET status=?, summary='', report='', ended_at=? WHERE id=? AND status='running'`, TaskStopped, ms(at), x.TaskID); terr != nil {
							return terr
						}
					}
					addWorker(x.Worker)
					x.State = nextState
					x.Reason = reason
					t := at
					x.EndedAt = &t
					x.Rev = rev
					stoppedExecs = append(stoppedExecs, x)
				}
			}
			addWorker(m.Worker)
			if m.TaskID != "" {
				if _, terr := tx.Exec(`UPDATE tasks SET status=?, summary='', report='', ended_at=? WHERE id=? AND status='running'`, TaskStopped, ms(at), m.TaskID); terr != nil {
					return terr
				}
			}
			if _, uerr := tx.Exec(`UPDATE disc_members SET task_id='', worker='', worker_config=0, apply_pending=0, paused='',
				native_agent='', native_session_id='', native_transcript_path='', native_cwd='',
				native_sync_session_id='', native_sync_turn_key='', native_sync_offset=0,
				rev=? WHERE id=?`, rev, m.ID); uerr != nil {
				return uerr
			}
			if _, uerr := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE member_id=?`, m.ID); uerr != nil {
				return uerr
			}
			updated, uerr := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, m.ID))
			if uerr != nil {
				return uerr
			}
			cleared = append(cleared, updated)
		}
		if force {
			var cerr error
			if cleanupAttIDs, cerr = deleteMembersQueuedMessagesTx(tx, discKey, targets); cerr != nil {
				return cerr
			}
		}
		return nil
	})
	return stoppedExecs, workers, cleared, cleanupAttIDs, err
}

// --- 消息

// PostInput 是用户发一条消息。Target 或 Targets 不为空时同一事务里为每个目标各排一轮执行。
type PostInput struct {
	Discussion          string
	ClientID            string // 客户端请求 ID：重复发送返回第一次的结果
	Body                string
	Quote               string
	Target              string
	Targets             []string
	Attachments         []Attachment
	RecalledAttachments []RecalledAttachmentRef // 可选：事务内原子复核召回租约仍存活且未过期，杜绝跨事务 TOCTOU
	Card                *ExternalCard           // 外部平台只读结构化卡片快照
	At                  time.Time
	ExecID              string
	// 局域网协作：发言的人（指纹，空是房主本机的用户）、他的名字和成员代际，@ 的人（只提醒）
	Author     string
	AuthorName string
	// ExternalAuthorID 仅由可信平台网关（如飞书）在通过独立权限校验后写入消息的外部作者标识（如 "lark:ou_xxx"）；
	// 为空时回退使用 Author。成员访问门禁仍按 Author（本机代理投递时为 d.Host）执行，不放开局域网越权。
	ExternalAuthorID string
	Generation       int64
	// CallerOpenID / CallerAppID / Trust 记录本轮执行的不可变发起人与信任级别（为空时本地房主默认 TrustOwner）。
	CallerOpenID string
	CallerAppID  string
	Trust        string
	// FrontOfQueue 为 true 时把新排入执行的 QueueOrder 设为该成员当前 queued 最小值减 1，防止外部排队项抢跑。
	FrontOfQueue bool
}

// NormalizeTargets 把 Target / Targets 合并成去重保序的成员 ID 列表，超过 MaxTargets 时报错。
func NormalizeTargets(single string, many []string) ([]string, error) {
	var out []string
	add := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	for _, id := range many {
		add(id)
	}
	if len(out) == 0 {
		add(single)
	}
	if len(out) > MaxTargets {
		return nil, fmt.Errorf("%w: at most %d agents per message", ErrConflict, MaxTargets)
	}
	return out, nil
}

// PostMessage 保存消息，单个 Target 时同时建一轮排队的执行（兼容旧调用方）。
func (s *Store) PostMessage(in PostInput) (msg DiscMessage, exec *Execution, dup bool, err error) {
	var execs []Execution
	msg, execs, dup, err = s.PostMessageMulti(in)
	if len(execs) > 0 {
		x := execs[0]
		exec = &x
	}
	return
}

// PostMessageMulti 保存消息，并为所有目标成员在同一事务里各建一轮排队的执行。
// ClientID 重复时返回已有的消息和所有初始执行，dup 为 true。
func (s *Store) PostMessageMulti(in PostInput) (msg DiscMessage, execs []Execution, dup bool, err error) {
	err = s.withTx(func(tx *sql.Tx) error {
		msg, execs, dup, err = postMessageMultiTx(tx, in)
		return err
	})
	return
}

func postMessageMultiTx(tx *sql.Tx, in PostInput) (msg DiscMessage, execs []Execution, dup bool, err error) {
	if in.Author != "" && in.ClientID != "" && !strings.HasPrefix(in.ClientID, in.Author+":") {
		// 别人的客户端请求 ID 按人分开：两个人用了同一个 ID 也不会拿到对方的消息
		in.ClientID = in.Author + ":" + in.ClientID
	}
	if in.ClientID != "" {
		old, err := scanDiscMessage(tx.QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND client_id=?`, in.Discussion, in.ClientID))
		if err == nil {
			msg, dup = old, true
			if xs, err := collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE message=? AND retry_of='' ORDER BY created_at, rowid`, old.ID); err == nil {
				execs = xs
			}
			return msg, execs, dup, nil
		} else if !errors.Is(err, ErrNotFound) {
			return msg, execs, dup, err
		}
	}
	if err := activeDiscussion(tx, in.Discussion); err != nil {
		return msg, execs, dup, err
	}
	if len(in.RecalledAttachments) > 0 {
		at := in.At
		if at.IsZero() {
			at = time.Now()
		}
		if err := verifyRecalledAttachmentsTx(tx, in.Discussion, in.RecalledAttachments, at); err != nil {
			return msg, execs, dup, err
		}
	}
	d, err := scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, in.Discussion))
	if err != nil {
		return msg, execs, dup, err
	}
	author := in.Author
	if author == "" {
		author = d.Host
	}
	targetIDs, err := NormalizeTargets(in.Target, in.Targets)
	if err != nil {
		return msg, execs, dup, err
	}
	if in.Quote != "" {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_messages WHERE id=? AND discussion=?`, in.Quote, in.Discussion).Scan(&n); err != nil {
			return msg, execs, dup, err
		}
		if n == 0 {
			return msg, execs, dup, fmt.Errorf("%w: quoted message", ErrNotFound)
		}
	}
	targets := make([]Member, 0, len(targetIDs))
	for _, tid := range targetIDs {
		target, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=? AND discussion=?`, tid, in.Discussion))
		if err != nil {
			return msg, execs, dup, err
		}
		if target.RemovedAt != nil {
			return msg, execs, dup, ErrMemberGone
		}
		targets = append(targets, target)
	}
	rev, err := bump(tx, in.Discussion)
	if err != nil {
		return msg, execs, dup, err
	}
	msgAuthorID := author
	if ext := strings.TrimSpace(in.ExternalAuthorID); ext != "" {
		msgAuthorID = ext
	}
	msg = DiscMessage{ID: NewID("dm_") + NewID(""), Discussion: in.Discussion, Kind: DiscUser, Body: in.Body, Quote: in.Quote,
		Attachments: in.Attachments, Card: in.Card, ClientID: in.ClientID, Rev: rev, CreatedAt: in.At,
		AuthorID: msgAuthorID, AuthorName: in.AuthorName}
	if len(targets) > 0 {
		refs := make([]TargetRef, 0, len(targets))
		execTrust := strings.ToLower(strings.TrimSpace(in.Trust))
		callerOpenID := strings.TrimSpace(in.CallerOpenID)
		callerAppID := strings.TrimSpace(in.CallerAppID)
		if execTrust == "" {
			if author == d.Host && msgAuthorID == d.Host {
				execTrust = TrustOwner
			} else {
				execTrust = TrustExternal
			}
		}
		for i, target := range targets {
			var qOrder int64
			if in.FrontOfQueue {
				qOrder, err = frontMemberQueueOrderTx(tx, in.Discussion, target.ID, ms(in.At))
				if err != nil {
					return msg, execs, dup, err
				}
			} else {
				qOrder = nextMemberQueueOrder(tx, target.ID, ms(in.At))
			}
			x := Execution{Discussion: in.Discussion, Member: target.ID, Message: msg.ID, State: ExecQueued,
				Agent: target.Agent, Model: target.Model, Effort: target.Effort, WorkspaceID: target.WorkspaceID,
				WorkspaceLabel: target.WorkspaceLabel, ConfigVersion: target.ConfigVersion, Rev: rev, CreatedAt: in.At,
				Owner: target.Owner, Generation: target.Generation, QueueOrder: qOrder,
				CallerOpenID: callerOpenID, CallerAppID: callerAppID, Trust: execTrust}
			if i == 0 && in.ExecID != "" {
				x.ID = in.ExecID
			}
			if x.ID == "" {
				x.ID = NewID("x_") + NewID("")
			}
			if err := insertExecution(tx, x); err != nil {
				return msg, execs, dup, err
			}
			execs = append(execs, x)
			refs = append(refs, TargetRef{ID: target.ID, Name: target.Name, Execution: x.ID})
		}
		msg.Target, msg.TargetName, msg.Execution = refs[0].ID, refs[0].Name, refs[0].Execution
		if len(refs) > 1 {
			msg.Targets = refs
		}
	}
	if err := insertDiscMessage(tx, &msg); err != nil {
		return msg, execs, dup, err
	}
	return msg, execs, dup, nil
}

func nextMemberQueueOrder(tx querier, memberID string, createdMS int64) int64 {
	var maxOrder int64
	_ = tx.QueryRow(`SELECT COALESCE(MAX(CASE WHEN queue_order > 0 THEN queue_order ELSE created_at END), 0) FROM disc_executions WHERE member=? AND state IN `+inList(pendingStates), memberID).Scan(&maxOrder)
	if maxOrder >= createdMS {
		return maxOrder + 1
	}
	return 0
}

func insertExecution(tx querier, x Execution) error {
	_, err := tx.Exec(`INSERT INTO disc_executions(id,discussion,member,message,retry_of,state,reason,agent,model,effort,workspace_id,workspace_label,config_version,rev,created_at,owner,generation,root,depth,queue_order,caller_open_id,caller_app_id,trust)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		x.ID, x.Discussion, x.Member, x.Message, x.RetryOf, x.State, x.Reason, x.Agent, x.Model, x.Effort, x.WorkspaceID, x.WorkspaceLabel, x.ConfigVersion, x.Rev, ms(x.CreatedAt), x.Owner, x.Generation, x.Root, x.Depth, x.QueueOrder, x.CallerOpenID, x.CallerAppID, x.Trust)
	if isUnique(err) {
		return fmt.Errorf("%w: execution for this message exists", ErrConflict)
	}
	return err
}

// insertDiscMessage 分配讨论内的序号并写入；source 不为空时按它去重（重复投影返回 ErrConflict）。
func insertDiscMessage(tx querier, m *DiscMessage) error {
	return insertDiscMessageSrc(tx, m, "")
}

func insertDiscMessageSrc(tx querier, m *DiscMessage, source string) error {
	if err := tx.QueryRow(`UPDATE discussions SET msg_seq=msg_seq+1 WHERE key=? RETURNING msg_seq`, m.Discussion).Scan(&m.Seq); err != nil {
		return err
	}
	return insertDiscMessageAt(tx, m, source)
}

// insertDiscMessageAt 按 m.Seq 写入（加入者缓存房主的消息时用房主分配的序号）。
func insertDiscMessageAt(tx querier, m *DiscMessage, source string) error {
	var atts string
	if len(m.Attachments) > 0 {
		b, _ := json.Marshal(m.Attachments)
		atts = string(b)
	}
	var key any
	if m.KeyAt != nil {
		key = ms(*m.KeyAt)
	}
	var choices string
	if len(m.Choices) > 0 {
		b, _ := json.Marshal(m.Choices)
		choices = string(b)
	}
	var targets string
	if len(m.Targets) > 0 {
		b, _ := json.Marshal(m.Targets)
		targets = string(b)
	}
	var cardRaw string
	if m.Card != nil {
		b, _ := json.Marshal(m.Card)
		cardRaw = string(b)
	}
	multi := m.Multi && len(m.Choices) > 0
	_, err := tx.Exec(`INSERT INTO disc_messages(id,discussion,seq,kind,author_member,author_name,author_agent,body,quote,target,target_name,execution,question,report,outcome,attachments,client_id,source,rev,created_at,author_id,key_at,key_by,choices,targets,multi,card_json)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		m.ID, m.Discussion, m.Seq, m.Kind, m.AuthorMember, m.AuthorName, m.AuthorAgent, m.Body, m.Quote, m.Target, m.TargetName, m.Execution, m.Question,
		m.Report, m.Outcome, atts, m.ClientID, source, m.Rev, ms(m.CreatedAt), m.AuthorID, key, m.KeyBy, choices, targets, multi, cardRaw)
	if isUnique(err) {
		return fmt.Errorf("%w: duplicate message", ErrConflict)
	}
	return err
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// MessageByClientID 找这个客户端请求 ID 已经写下的消息和它的首个执行。
func (s *Store) MessageByClientID(key, clientID string) (DiscMessage, *Execution, error) {
	m, xs, err := s.MessageByClientIDMulti(key, clientID)
	if err != nil {
		return m, nil, err
	}
	if len(xs) == 0 {
		return m, nil, nil
	}
	x := xs[0]
	return m, &x, nil
}

// MessageByClientIDMulti 找这个客户端请求 ID 已经写下的消息和它的全部初始执行。
func (s *Store) MessageByClientIDMulti(key, clientID string) (DiscMessage, []Execution, error) {
	m, err := scanDiscMessage(s.reader().QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND client_id=?`, key, clientID))
	if err != nil {
		return m, nil, err
	}
	xs, err := s.ExecutionsForMessage(m.ID)
	if err != nil {
		return m, nil, nil
	}
	return m, xs, nil
}

// ExecutionsForMessage 是某条消息的全部初始执行（按创建顺序）。
func (s *Store) ExecutionsForMessage(msgID string) ([]Execution, error) {
	return collect(s.reader(), scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE message=? AND retry_of='' ORDER BY created_at, rowid`, msgID)
}

func (s *Store) DiscMessage(id string) (DiscMessage, error) {
	return scanDiscMessage(s.reader().QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE id=?`, id))
}

// DiscMessages 按序号分页：before > 0 时取它之前的 limit 条，否则取最新的 limit 条；结果按序号升序。
func (s *Store) DiscMessages(key string, before int64, limit int) ([]DiscMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	q := `SELECT ` + dmsgCols + ` FROM disc_messages WHERE discussion=?`
	args := []any{key}
	if before > 0 {
		q += ` AND seq<?`
		args = append(args, before)
	}
	out, err := collect(s.reader(), scanDiscMessage, q+` ORDER BY seq DESC LIMIT ?`, append(args, limit)...)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

// DiscMessagesAround 取以 seq 为中心的一页（定位到远处的搜索结果、引用、关键消息），按序号升序。
func (s *Store) DiscMessagesAround(key string, seq int64, limit int) ([]DiscMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	lo := max(1, seq-int64(limit/2))
	return collect(s.reader(), scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND seq>=? ORDER BY seq LIMIT ?`, key, lo, limit)
}

// DiscMessagesAfter 取序号大于 after 的一页（往后翻），按序号升序。
func (s *Store) DiscMessagesAfter(key string, after int64, limit int) ([]DiscMessage, error) {
	if limit <= 0 {
		limit = 50
	}
	return collect(s.reader(), scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND seq>? ORDER BY seq LIMIT ?`, key, after, limit)
}

// DiscMessageRange 取序号在 [from, to] 的消息，最多 limit 条。
func (s *Store) DiscMessageRange(key string, from, to int64, limit int) ([]DiscMessage, error) {
	return collect(s.reader(), scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND seq>=? AND seq<=? ORDER BY seq LIMIT ?`, key, from, to, limit)
}

// DiscChanges 是版本 since 之后改过的消息、执行和成员：增量接口不能只按最新消息 ID，状态和关键标记也会变。
func (s *Store) DiscChanges(key string, since int64) ([]DiscMessage, []Execution, []Member, error) {
	msgs, err := collect(s.reader(), scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND rev>? ORDER BY seq`, key, since)
	if err != nil {
		return nil, nil, nil, err
	}
	xs, err := collect(s.reader(), scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE discussion=? AND rev>? ORDER BY created_at, rowid`, key, since)
	if err != nil {
		return nil, nil, nil, err
	}
	members, err := collect(s.reader(), scanMember, `SELECT `+memberCols+` FROM disc_members WHERE discussion=? AND rev>? ORDER BY created_at, rowid`, key, since)
	return msgs, xs, members, err
}

// KeyMessages 是讨论里标成关键的消息。
func (s *Store) KeyMessages(key string) ([]DiscMessage, error) {
	return collect(s.reader(), scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND key_at IS NOT NULL ORDER BY seq`, key)
}

// SetKeyMessage 是房主本机的用户标记或取消关键消息；归档后只读。
func (s *Store) SetKeyMessage(id string, on bool, at time.Time) error {
	return s.SetKeyMessageBy(id, on, "", 0, at)
}

// SetKeyMessageBy 标记或取消关键消息并记下操作的人（by 为空是房主本机的用户）。群成员都能标记；
// 取消只由标记的人或房主做。别人的请求在同一事务里复核成员资格。
func (s *Store) SetKeyMessageBy(id string, on bool, by string, gen int64, at time.Time) error {
	return s.withTx(func(tx *sql.Tx) error {
		m, err := scanDiscMessage(tx.QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE id=?`, id))
		if err != nil {
			return err
		}
		if err := activeDiscussion(tx, m.Discussion); err != nil {
			return err
		}
		d, err := scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, m.Discussion))
		if err != nil {
			return err
		}
		if by == "" {
			by = d.Host
		}
		if (m.KeyAt != nil) == on {
			return nil
		}
		rev, err := bump(tx, m.Discussion)
		if err != nil {
			return err
		}
		var v any
		keyBy := ""
		if on {
			v, keyBy = ms(at), by
		}
		_, err = tx.Exec(`UPDATE disc_messages SET key_at=?, key_by=?, rev=? WHERE id=?`, v, keyBy, rev, id)
		return err
	})
}

// SearchDiscussion 在一个讨论的消息正文和附件名里找，新的在前，最多 limit 条。
func (s *Store) SearchDiscussion(key, query string, limit int) ([]DiscMessage, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}
	pat := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(query) + "%"
	return collect(s.reader(), scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND (body LIKE ? ESCAPE '\' OR attachments LIKE ? ESCAPE '\' OR author_name LIKE ? ESCAPE '\' OR card_json LIKE ? ESCAPE '\')
		ORDER BY seq DESC LIMIT ?`, key, pat, pat, pat, pat, limit)
}

// --- 执行

func (s *Store) Execution(id string) (Execution, error) {
	return scanExecution(s.reader().QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, id))
}

// ExecutionsFor 是这些消息上的执行，加上讨论里还没结束的（进行中、排队、等确认、受阻）：
// 打开讨论只取读进来的那几页消息涉及的执行，不全量加载。
func (s *Store) ExecutionsFor(key string, msgIDs []string) ([]Execution, error) {
	q := `SELECT ` + execCols + ` FROM disc_executions WHERE discussion=? AND (state IN ` + inList(append(append([]string{}, activeStates...), pendingStates...))
	args := []any{key}
	if len(msgIDs) > 0 {
		holders := "(?" + strings.Repeat(",?", len(msgIDs)-1) + ")"
		q += ` OR message IN ` + holders + ` OR reply IN ` + holders
		for _, id := range msgIDs {
			args = append(args, id)
		}
		for _, id := range msgIDs {
			args = append(args, id)
		}
	}
	return collect(s.reader(), scanExecution, q+`) ORDER BY created_at, rowid`, args...)
}

// DiscWorkers 是讨论里出现过的 worker 终端：成员绑定的和执行记过的。
func (s *Store) DiscWorkers(key string) ([]string, error) {
	rows, err := s.reader().Query(`SELECT worker FROM disc_members WHERE discussion=? AND worker!='' UNION SELECT worker FROM disc_executions WHERE discussion=? AND worker!=''`, key, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var w string
		if err := rows.Scan(&w); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// Executions 是讨论里的全部执行。
func (s *Store) Executions(key string) ([]Execution, error) {
	return collect(s.reader(), scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE discussion=? ORDER BY created_at, rowid`, key)
}

// MemberQueue 是成员还没结束的执行（进行中的和排队的），按队列顺序。
func (s *Store) MemberQueue(memberID string) ([]Execution, error) {
	return collect(s.reader(), scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE member=? AND state IN `+
		inList(append(append([]string{}, activeStates...), pendingStates...))+` ORDER BY `+execQueueOrderSQL, memberID)
}

// ReorderMemberQueue 在单事务内重排某个成员尚未开始（state=queued）的排队顺序。
// 非 queued 项（held/blocked/claimed）充当栅栏：每个连续 queued 区间仅在区间内部按 execIDs 重排，
// 未列出的 queued 项保持原相对顺序附在对应区间末尾，任何 queued 项都不能跨越前后栅栏。
func (s *Store) ReorderMemberQueue(discussionKey, memberID string, execIDs []string) ([]Execution, error) {
	var out []Execution
	err := s.withTx(func(tx *sql.Tx) error {
		if err := activeDiscussion(tx, discussionKey); err != nil {
			return err
		}
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=? AND discussion=?`, memberID, discussionKey))
		if err != nil {
			return err
		}
		if m.RemovedAt != nil {
			return ErrMemberGone
		}
		pending, err := collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE discussion=? AND member=? AND state IN `+
			inList(pendingStates)+` ORDER BY `+execQueueOrderSQL, discussionKey, memberID)
		if err != nil {
			return err
		}
		sortKey := func(x Execution) int64 {
			if x.QueueOrder > 0 {
				return x.QueueOrder
			}
			return ms(x.CreatedAt)
		}
		// 按非 queued 栅栏把 pending 切分为若干连续 queued 区间，各区间只在内部重排。
		reordered := make([]Execution, 0, len(pending))
		hasReorderableRun := false
		for i := 0; i < len(pending); {
			if pending[i].State != ExecQueued {
				reordered = append(reordered, pending[i])
				i++
				continue
			}
			j := i
			for j < len(pending) && pending[j].State == ExecQueued {
				j++
			}
			run := pending[i:j]
			if len(run) > 1 {
				hasReorderableRun = true
				runSet := make(map[string]Execution, len(run))
				for _, x := range run {
					runSet[x.ID] = x
				}
				added := make(map[string]bool, len(run))
				for _, id := range execIDs {
					if x, ok := runSet[id]; ok && !added[id] {
						added[id] = true
						reordered = append(reordered, x)
					}
				}
				for _, x := range run {
					if !added[x.ID] {
						reordered = append(reordered, x)
					}
				}
			} else {
				reordered = append(reordered, run...)
			}
			i = j
		}
		if !hasReorderableRun {
			out, err = collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE member=? AND state IN `+
				inList(append(append([]string{}, activeStates...), pendingStates...))+` ORDER BY `+execQueueOrderSQL, memberID)
			return err
		}
		rev, err := bump(tx, discussionKey)
		if err != nil {
			return err
		}
		// 沿最终顺序分配严格递增的 queue_order：若前面同毫秒重排推高了序号，同步顺延后续栅栏的 queue_order，防止越位。
		var prevOrd int64
		for i, x := range reordered {
			k := sortKey(x)
			if i == 0 {
				if x.State != ExecQueued {
					prevOrd = k
					continue
				}
				ord := max(int64(1), k)
				if _, err := tx.Exec(`UPDATE disc_executions SET queue_order=?, rev=? WHERE id=? AND state='queued'`, ord, rev, x.ID); err != nil {
					return err
				}
				prevOrd = ord
				continue
			}
			if x.State != ExecQueued {
				if k > prevOrd {
					prevOrd = k
					continue
				}
				ord := prevOrd + 1
				if _, err := tx.Exec(`UPDATE disc_executions SET queue_order=?, rev=? WHERE id=? AND state IN `+inList(pendingStates), ord, rev, x.ID); err != nil {
					return err
				}
				prevOrd = ord
				continue
			}
			ord := prevOrd + 1
			if _, err := tx.Exec(`UPDATE disc_executions SET queue_order=?, rev=? WHERE id=? AND state='queued'`, ord, rev, x.ID); err != nil {
				return err
			}
			prevOrd = ord
		}
		out, err = collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE member=? AND state IN `+
			inList(append(append([]string{}, activeStates...), pendingStates...))+` ORDER BY `+execQueueOrderSQL, memberID)
		return err
	})
	return out, err
}

// ActiveExecutions 是所有正在进行的轮次（同目录并发检查、启动对账）。
func (s *Store) ActiveExecutions() ([]Execution, error) {
	return collect(s.reader(), scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE state IN `+inList(activeStates)+` ORDER BY created_at`)
}

// ActiveExecutionForTask 是这个任务正在进行的轮次。
func (s *Store) ActiveExecutionForTask(taskID string) (Execution, error) {
	return scanExecution(s.reader().QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE task_id=? AND state IN `+inList(activeStates)+` LIMIT 1`, taskID))
}

func setExec(tx querier, key, id, from string, sets string, args ...any) (bool, error) {
	rev, err := bump(tx, key)
	if err != nil {
		return false, err
	}
	q := `UPDATE disc_executions SET ` + sets + `, rev=? WHERE id=?`
	args = append(args, rev, id)
	if from != "" {
		q += ` AND state IN ` + from
	}
	res, err := tx.Exec(q, args...)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	return true, nil
}

// changeExec 在讨论没归档时把执行从 from 中的状态改成 to；返回是否改了。
func (s *Store) changeExec(id string, from []string, to, reason string, requireActive bool) (bool, error) {
	changed := false
	err := s.withTx(func(tx *sql.Tx) error {
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, id))
		if err != nil {
			return err
		}
		if requireActive {
			if err := activeDiscussion(tx, x.Discussion); err != nil {
				return err
			}
		}
		end := ""
		var args []any
		if !ExecActive(to) && !ExecPending(to) {
			end = ", ended_at=?"
			args = append(args, ms(time.Now()))
		}
		changed, err = setExec(tx, x.Discussion, id, inList(from), "state=?, reason=?"+end, append([]any{to, reason}, args...)...)
		if err != nil {
			return err
		}
		if !changed {
			return ErrConflict // 回滚 bump
		}
		return nil
	})
	if errors.Is(err, ErrConflict) && !changed {
		return false, nil
	}
	return changed, err
}

// CancelExecution 取消还没开始的请求，源消息不删。
func (s *Store) CancelExecution(id string) (bool, error) {
	ok, err := s.changeExec(id, pendingStates, ExecCancelled, "", false)
	if err != nil || !ok {
		return ok, err
	}
	// 并进这一轮的后续请求（领取后又回到队列时留下的）跟着取消，不留成没人做的「已合并」
	return ok, s.withTx(func(tx *sql.Tx) error {
		var key string
		var n int
		if err := tx.QueryRow(`SELECT discussion, (SELECT COUNT(*) FROM disc_executions f WHERE f.state=? AND f.reason=x.id) FROM disc_executions x WHERE id=?`, ExecMerged, id).Scan(&key, &n); err != nil || n == 0 {
			return err
		}
		rev, err := bump(tx, key)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE disc_executions SET state=?, reason='', rev=? WHERE discussion=? AND state=? AND reason=?`, ExecCancelled, rev, key, ExecMerged, id)
		return err
	})
}

// HoldExecution 派发前发现同一目录有别的讨论 worker 在执行，先停下等用户确认。
func (s *Store) HoldExecution(id, reason string) (bool, error) {
	return s.changeExec(id, []string{ExecQueued}, ExecHeld, reason, false)
}

// ConfirmExecution 用户明确继续：回到队列，记下已确认（这一轮不再检查同目录并发）。
func (s *Store) ConfirmExecution(id string) (bool, error) {
	changed := false
	err := s.withTx(func(tx *sql.Tx) error {
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, id))
		if err != nil {
			return err
		}
		if err := activeDiscussion(tx, x.Discussion); err != nil {
			return err
		}
		changed, err = setExec(tx, x.Discussion, id, "('held')", "state='queued', reason='', confirmed=1")
		if err == nil && !changed {
			return ErrConflict
		}
		return err
	})
	if errors.Is(err, ErrConflict) {
		return false, nil
	}
	return changed, err
}

// ReleaseHold 让等确认的请求回到队列（冲突已经没有了），不记成用户确认过。
func (s *Store) ReleaseHold(id string) (bool, error) {
	return s.changeExec(id, []string{ExecHeld}, ExecQueued, "", true)
}

// BlockExecution 上一轮的 worker 已不在：标成受阻，暂停成员队列，等用户「重新启动并继续」。
// 写事务内通过 expectedTaskID 做 CAS，防止并发硬停或解绑已清空/更换 disc_members.task_id 时误把排队轮次标成 blocked。
func (s *Store) BlockExecution(id, memberID, expectedTaskID, reason string) (bool, error) {
	changed := false
	err := s.withTx(func(tx *sql.Tx) error {
		var curTaskID string
		if err := tx.QueryRow(`SELECT task_id FROM disc_members WHERE id=?`, memberID).Scan(&curTaskID); err != nil {
			return err
		}
		if curTaskID != expectedTaskID {
			return ErrConflict
		}
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, id))
		if err != nil {
			return err
		}
		if changed, err = setExec(tx, x.Discussion, id, "('queued')", "state='blocked', reason=?", reason); err != nil || !changed {
			if err == nil {
				err = ErrConflict
			}
			return err
		}
		_, err = tx.Exec(`UPDATE disc_members SET paused=?, rev=(SELECT rev FROM discussions WHERE key=?) WHERE id=?`, reason, x.Discussion, memberID)
		return err
	})
	if errors.Is(err, ErrConflict) && !changed {
		return false, nil
	}
	return changed, err
}

// RetryExecution 为失败、中断、停止、取消的执行另排一轮（同一源消息，记下 retry_of），不自动重试。
func (s *Store) RetryExecution(id, newID string, at time.Time) (Execution, error) {
	return s.RetryExecutionWithCaller(id, newID, "", "", "", at)
}

// RetryExecutionWithCaller 为失败、中断、停止、取消的执行另排一轮，并将信任级别按 min(原轮次, 操作人) 只降不升落库。
func (s *Store) RetryExecutionWithCaller(id, newID, callerOpenID, callerAppID, trust string, at time.Time) (Execution, error) {
	var nx Execution
	err := s.withTx(func(tx *sql.Tx) error {
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, id))
		if err != nil {
			return err
		}
		if err := activeDiscussion(tx, x.Discussion); err != nil {
			return err
		}
		switch x.State {
		case ExecFailed, ExecInterrupted, ExecStopped, ExecCancelled:
		default:
			return fmt.Errorf("%w: execution is %s", ErrConflict, x.State)
		}
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, x.Member))
		if err != nil {
			return err
		}
		if m.RemovedAt != nil {
			return ErrMemberGone
		}
		rev, err := bump(tx, x.Discussion)
		if err != nil {
			return err
		}
		effTrust := MinTrust(x.Trust, trust)
		effOpenID := x.CallerOpenID
		effAppID := x.CallerAppID
		if strings.TrimSpace(callerOpenID) != "" {
			if effOpenID == "" || (trustRank(trust) > 0 && trustRank(trust) <= trustRank(x.Trust)) {
				effOpenID = strings.TrimSpace(callerOpenID)
			}
		}
		if strings.TrimSpace(callerAppID) != "" {
			if effAppID == "" || (trustRank(trust) > 0 && trustRank(trust) <= trustRank(x.Trust)) {
				effAppID = strings.TrimSpace(callerAppID)
			}
		}
		nx = Execution{ID: newID, Discussion: x.Discussion, Member: m.ID, Message: x.Message, RetryOf: x.ID, State: ExecQueued,
			Agent: m.Agent, Model: m.Model, Effort: m.Effort, WorkspaceID: m.WorkspaceID, WorkspaceLabel: m.WorkspaceLabel,
			ConfigVersion: m.ConfigVersion, Rev: rev, CreatedAt: at, Owner: m.Owner, Generation: m.Generation, Root: x.Root, Depth: x.Depth,
			QueueOrder: nextMemberQueueOrder(tx, m.ID, ms(at)), CallerOpenID: effOpenID, CallerAppID: effAppID, Trust: effTrust}
		// 一轮只能重试一次（retry_of 唯一）：重复点、CLI 重跑都不会多排
		if err := insertExecution(tx, nx); errors.Is(err, ErrConflict) {
			return ErrRetried
		} else if err != nil {
			return err
		}
		// 并进旧一轮的后续请求跟到新的一轮上
		_, err = tx.Exec(`UPDATE disc_executions SET reason=?, rev=? WHERE discussion=? AND state=? AND reason=?`, nx.ID, rev, x.Discussion, ExecMerged, x.ID)
		return err
	})
	return nx, err
}

// RetryExecutionForGate 为已完成但被出站风格门禁拦截的轮次排入定向重写轮次（同一源消息、retry_of 链式唯一、严格继承原信任与调用方），
// 将纯净重写指令持久化在 disc_executions.context 中，不向 disc_messages 插入伪造的人类消息。
func (s *Store) RetryExecutionForGate(id, newID, rewritePrompt string, at time.Time) (Execution, error) {
	rewritePrompt = strings.TrimSpace(rewritePrompt)
	if rewritePrompt == "" {
		return Execution{}, fmt.Errorf("%w: empty rewrite prompt", ErrConflict)
	}
	var nx Execution
	err := s.withTx(func(tx *sql.Tx) error {
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, id))
		if err != nil {
			return err
		}
		if err := activeDiscussion(tx, x.Discussion); err != nil {
			return err
		}
		if x.State != ExecDone {
			return fmt.Errorf("%w: execution is %s", ErrConflict, x.State)
		}
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, x.Member))
		if err != nil {
			return err
		}
		if m.RemovedAt != nil {
			return ErrMemberGone
		}
		rev, err := bump(tx, x.Discussion)
		if err != nil {
			return err
		}
		nx = Execution{ID: newID, Discussion: x.Discussion, Member: m.ID, Message: x.Message, RetryOf: x.ID, State: ExecQueued,
			Agent: m.Agent, Model: m.Model, Effort: m.Effort, WorkspaceID: m.WorkspaceID, WorkspaceLabel: m.WorkspaceLabel,
			ConfigVersion: m.ConfigVersion, ContextLen: len(rewritePrompt), Rev: rev, CreatedAt: at, Owner: m.Owner, Generation: m.Generation,
			Root: x.Root, Depth: x.Depth, QueueOrder: nextMemberQueueOrder(tx, m.ID, ms(at)),
			CallerOpenID: x.CallerOpenID, CallerAppID: x.CallerAppID, Trust: x.Trust}
		if err := insertExecution(tx, nx); errors.Is(err, ErrConflict) {
			return ErrRetried
		} else if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE disc_executions SET context=? WHERE id=?`, rewritePrompt, nx.ID)
		return err
	})
	return nx, err
}

// ExecutionContext 返回指定轮次持久化在 disc_executions.context 的完整文本。
func (s *Store) ExecutionContext(execID string) string {
	if execID == "" {
		return ""
	}
	var ctxText string
	_ = s.reader().QueryRow(`SELECT context FROM disc_executions WHERE id=?`, execID).Scan(&ctxText)
	return ctxText
}

// --- 派发

// ContextSource 是生成上下文快照要的讨论内容，由 store 在事务里取。
type ContextSource struct {
	Discussion         Discussion
	ProjectPath        string // 项目现在的目录（项目移除了就用快照）
	Member             Member
	Members            []Member
	Bots               []Bot           // 本机全局机器人快照（在事务内用 tx 一次性读取，避免 renderContext 回调内再查 s.db 死锁）
	BotSoul            string          // 机器人静态人设与原则（SOUL.md，调用方在事务外预读传入，禁止在事务内读磁盘）
	BotMemory          string          // 机器人长期记忆片段（调用方在事务外预读传入，禁止在事务内读磁盘）
	MissingAttachments map[string]bool // 事务外预检缺失的附件绝对路径集合
	Request            DiscMessage
	Quote              *DiscMessage
	// More 是并进这一轮的后续请求（同一个人连着发的），MoreQuotes 是它们引用的消息
	More          []DiscMessage
	MoreQuotes    []DiscMessage
	Key           []DiscMessage
	RecentContext []DiscMessage      // 冷启新 worker 时的只读暖机背景（不计入 ContextEnd，不改 RecvSeq）
	Unreceived    []DiscMessage      // 成员还没接收过的、在请求之前的消息
	OriginUpdates []OriginTaskUpdate // 上次以来尚未同步给协调者的托管子任务停止/重试变更
	Exec          Execution
	// Skipped 不为 0 时，成员没接收过的消息里序号到 SkippedTo 为止的 Skipped 条由讨论摘要代替，不在 Unreceived 里
	Skipped   int
	SkippedTo int64
}

// RenderContext 把 ContextSource 写成固定的上下文正文，并记下每条消息在正文里结束的位置（推进接收位置用）。
type RenderContext func(ContextSource) (text string, ends []ContextEnd)

// ContextEnd 是快照里一条消息在正文里结束的字节位置。
type ContextEnd struct {
	Seq int64 `json:"s"`
	End int   `json:"e"`
}

// ClaimInput 是领取一轮：queued → starting（要新 worker）或 running（沿用已有 worker）。
type ClaimInput struct {
	Exec               string
	TaskID             string // 预分配的任务 ID（新 worker）或已绑定的任务
	Reuse              bool   // 沿用成员已绑定的 worker：同一事务里重新打开任务、追加提醒
	Note               Message
	BotSoul            string
	BotMemory          string
	MissingAttachments map[string]bool
	Render             RenderContext
	// RecordNativeUserDigest 为 true 时在同一写事务内持久化本轮原生注入用户提示的规范化摘要（绑定 exec_id），避免交接窗口漏写。
	RecordNativeUserDigest bool
	At                     time.Time
}

// ClaimPrefetch 是 ClaimExecution 进事务前预取的最小元数据，供调用方在锁外完成机器人记忆与附件存在性检查。
type ClaimPrefetch struct {
	BotID           string
	ProjectPath     string
	AttachmentPaths []string
}

// ClaimPrefetch 读取轮次所属成员的机器人 ID、项目当前目录与讨论消息中的附件相对路径。
func (s *Store) ClaimPrefetch(execID string) (ClaimPrefetch, error) {
	var out ClaimPrefetch
	rdb := s.reader()
	var discKey, memberID string
	if err := rdb.QueryRow(`SELECT discussion, member FROM disc_executions WHERE id=?`, execID).Scan(&discKey, &memberID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, ErrNotFound
		}
		return out, err
	}
	_ = rdb.QueryRow(`SELECT bot_id FROM disc_members WHERE id=?`, memberID).Scan(&out.BotID)
	var projectID string
	if err := rdb.QueryRow(`SELECT project_id, project_path FROM discussions WHERE key=?`, discKey).Scan(&projectID, &out.ProjectPath); err == nil && projectID != "" {
		var p string
		if rdb.QueryRow(`SELECT path FROM projects WHERE id=?`, projectID).Scan(&p) == nil {
			out.ProjectPath = p
		}
	}
	rows, err := rdb.Query(`SELECT attachments FROM disc_messages WHERE discussion=? AND attachments!='' ORDER BY seq`, discKey)
	if err != nil {
		return out, nil
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil || raw == "" {
			continue
		}
		var atts []Attachment
		if json.Unmarshal([]byte(raw), &atts) != nil {
			continue
		}
		for _, a := range atts {
			if a.Path != "" && !seen[a.Path] {
				seen[a.Path] = true
				out.AttachmentPaths = append(out.AttachmentPaths, a.Path)
			}
		}
	}
	return out, nil
}

// ClaimExecution 条件领取：只有 state=queued、讨论没归档、成员没有别的进行中轮次、没暂停时才成功。
// 同一时刻两代常驻进程都来领，只有一个改得动这一行。成功时冻结上下文快照。
func (s *Store) ClaimExecution(in ClaimInput) (Execution, bool, error) {
	var out Execution
	claimed := false
	err := s.withTx(func(tx *sql.Tx) error {
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, in.Exec))
		if err != nil {
			return err
		}
		if x.State != ExecQueued {
			return nil
		}
		if err := activeDiscussion(tx, x.Discussion); err != nil {
			return err
		}
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, x.Member))
		if err != nil {
			return err
		}
		if m.RemovedAt != nil || m.Paused != "" {
			return nil
		}
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_executions WHERE member=? AND state IN `+inList(activeStates), m.ID).Scan(&n); err != nil || n > 0 {
			return err
		}
		cfg, worker := m, ""
		state := ExecStarting
		if in.Reuse {
			if m.TaskID != in.TaskID {
				return nil
			}
			state, worker = ExecRunning, m.Worker
			// 沿用的 worker 用的是它启动时的配置：快照照实记上一轮那一份
			if prev, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE task_id=? ORDER BY started_at DESC LIMIT 1`, in.TaskID)); err == nil {
				cfg.Agent, cfg.Model, cfg.Effort, cfg.WorkspaceID, cfg.WorkspaceLabel, cfg.ConfigVersion =
					prev.Agent, prev.Model, prev.Effort, prev.WorkspaceID, prev.WorkspaceLabel, prev.ConfigVersion
			}
			// 上一轮完成、失败或终端内中断后（worker 仍存活绑定）才能接着用：任务回到运行中，提醒和轮次在同一事务里
			res, err := tx.Exec(`UPDATE tasks SET status='running', ended_at=NULL WHERE id=? AND status IN ('done','failed','stopped')`, in.TaskID)
			if err != nil {
				return err
			}
			if k, _ := res.RowsAffected(); k == 0 {
				return nil
			}
		}
		// 门禁定向重写轮次（RetryOf 非空且预置了 context）：不合并其他排队请求，直接使用预置的纯净重写指令。
		var presetCtx string
		if x.RetryOf != "" && x.ContextLen > 0 {
			_ = tx.QueryRow(`SELECT context FROM disc_executions WHERE id=?`, x.ID).Scan(&presetCtx)
			presetCtx = strings.TrimSpace(presetCtx)
		}
		presetRewrite := presetCtx != ""
		if !presetRewrite {
			// 到这里这一轮确定能领：把紧跟着的同一个人的请求并进来，再冻结上下文。后面改不动这一行时整个回滚，并进来的不算
			if err := mergeFollowers(tx, x, in.At); err != nil {
				return err
			}
		}
		src, err := contextSource(tx, x, m, in.Reuse)
		if err != nil {
			return err
		}
		var consumeOriginIDs []string
		if !presetRewrite {
			skipTaskID := originResultTaskID(src.Request.ClientID)
			src.OriginUpdates, consumeOriginIDs, err = pendingOriginTaskUpdates(tx, x.Discussion, m.ID, skipTaskID)
			if err != nil {
				return err
			}
		}
		if src.Member.BotID != "" {
			src.BotSoul = in.BotSoul
			src.BotMemory = in.BotMemory
		}
		src.MissingAttachments = in.MissingAttachments
		var text string
		var ends []ContextEnd
		if presetRewrite {
			text = presetCtx
		} else {
			text, ends = in.Render(src)
		}
		if in.Reuse {
			note := in.Note
			if note.Kind == MsgKindNativePrompt && note.Body == "" {
				note.Body = text
			}
			if err := addMessage(tx, note); err != nil {
				return err
			}
		}
		idx, _ := json.Marshal(ends)
		ok, err := setExec(tx, x.Discussion, x.ID, "('queued')",
			"state=?, task_id=?, worker=?, agent=?, model=?, effort=?, workspace_id=?, workspace_label=?, config_version=?, context=?, context_index=?, context_from=?, context_upto=?, acked=0, started_at=?",
			state, in.TaskID, worker, cfg.Agent, cfg.Model, cfg.Effort, cfg.WorkspaceID, cfg.WorkspaceLabel, cfg.ConfigVersion,
			text, string(idx), m.RecvSeq, src.lastRequest(), ms(in.At))
		if err != nil {
			return err
		}
		if !ok {
			return errNoChange
		}
		if !presetRewrite {
			if err := markOriginTaskUpdatesNotified(tx, consumeOriginIDs, x.ID, in.At); err != nil {
				return err
			}
		}
		if in.RecordNativeUserDigest && strings.TrimSpace(text) != "" {
			dig, altDig := NativeSyncUserDigestPair(cfg.Agent, text, "")
			if err := recordNativeSyncDigestTx(tx, m.ID, NativeSyncRoleUser, dig, altDig, x.ID, in.At); err != nil {
				return err
			}
		}
		claimed = true
		out, err = scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, x.ID))
		return err
	})
	if errors.Is(err, errNoChange) {
		err = nil
	}
	return out, claimed, err
}

// lastRequest 是这一轮最后一条请求的序号（并进来的排在后面）。
func (src ContextSource) lastRequest() int64 {
	if n := len(src.More); n > 0 {
		return src.More[n-1].Seq
	}
	return src.Request.Seq
}

// IsUnmergeableClientID 判断该讨论消息是否对应独立执行单元（飞书入站消息、托管子任务回传结果或预发送队列提升项），
// 禁止被 mergeFollowers 合并成同一轮，也跳过 dispatchMember 的合并防抖窗口。
func IsUnmergeableClientID(clientID string) bool {
	return strings.HasPrefix(clientID, "lark-") ||
		strings.HasPrefix(clientID, "origin-result-") ||
		strings.HasPrefix(clientID, "origin-local-") ||
		strings.HasPrefix(clientID, "discq-")
}

// IsLocalOriginClientID 判断该讨论消息是否由原生机器人纯本地托管子任务回传生成，严禁触发飞书外发。
func IsLocalOriginClientID(clientID string) bool {
	return strings.HasPrefix(strings.TrimSpace(clientID), "origin-local-")
}

// DiscMessageClientID 返回指定讨论消息的 client_id；查不到时返回空字符串。
func (s *Store) DiscMessageClientID(msgID string) string {
	if msgID == "" {
		return ""
	}
	var cid string
	_ = s.reader().QueryRow(`SELECT client_id FROM disc_messages WHERE id=?`, msgID).Scan(&cid)
	return cid
}

// DiscussionHasLarkMessage 校验指定飞书 message_id（om_xxx）是否归属该讨论（见于 lark_cards 或讨论入站消息元信息），
// 防止托管派单 --reply-to 被提示词注入篡改为其他群/私聊的 message_id 造成跨群泄密。
func (s *Store) DiscussionHasLarkMessage(discKey, msgID string) bool {
	if discKey == "" || msgID == "" {
		return false
	}
	var one int
	if err := s.reader().QueryRow(
		`SELECT 1 FROM lark_cards WHERE discussion_key=? AND (reply_to=? OR card_msg_id=?) LIMIT 1`,
		discKey, msgID, msgID,
	).Scan(&one); err == nil {
		return true
	}
	rows, err := s.reader().Query(
		`SELECT body FROM disc_messages WHERE discussion=? AND body LIKE ? ORDER BY seq DESC LIMIT 50`,
		discKey, "%"+msgID+"%",
	)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var body string
		if rows.Scan(&body) == nil && bodyMentionsLarkMessageID(body, msgID) {
			return true
		}
	}
	return false
}

func bodyMentionsLarkMessageID(body, msgID string) bool {
	for _, key := range []string{"message_id=" + msgID, "parent_id=" + msgID, "root_id=" + msgID} {
		idx := 0
		for {
			pos := strings.Index(body[idx:], key)
			if pos < 0 {
				break
			}
			end := idx + pos + len(key)
			if end >= len(body) {
				return true
			}
			c := body[end]
			if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
				return true
			}
			idx = end
		}
	}
	return false
}

// mergeFollowers 在领取 x 时把紧跟在它后面、同一个发言人发给同一成员、还在排队的请求并进这一轮：
// 它们转 merged（reason 记 x），正文作为这一轮的后续请求一起交给成员，由这一轮的一条回复一并回答。
// 只并用户直接发的（不并重试、成员 @ 成员的）；加入的讨论不并：那些轮次的状态由房主记，房主不认这个状态。
func mergeFollowers(tx querier, x Execution, at time.Time) error {
	if x.RetryOf != "" || x.Root != "" {
		return nil
	}
	head, err := scanDiscMessage(tx.QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE id=?`, x.Message))
	if err != nil || head.Kind != DiscUser {
		return err
	}
	// 飞书网关入站消息与托管子任务回传结果每条都对应独立的结果卡与回填链路，
	// 不在这里按 AuthorID 二次排队合并，确保多条报障或多子单并发回传一一对应。
	if IsUnmergeableClientID(head.ClientID) {
		return nil
	}
	queue, err := collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE member=? AND state IN `+inList(pendingStates)+` AND id!=? ORDER BY `+execQueueOrderSQL, x.Member, x.ID)
	if err != nil {
		return err
	}
	var ids []string
	for _, f := range queue {
		// 只并紧跟着的：中间隔着别人的请求、等确认的请求就停，不打乱顺序
		if f.State != ExecQueued || f.RetryOf != "" || f.Root != "" || f.Owner != x.Owner {
			break
		}
		fm, err := scanDiscMessage(tx.QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE id=?`, f.Message))
		if err != nil {
			return err
		}
		if fm.Kind != DiscUser || fm.AuthorID != head.AuthorID || fm.Seq < head.Seq || IsUnmergeableClientID(fm.ClientID) {
			break
		}
		ids = append(ids, f.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	rev, err := bump(tx, x.Discussion)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.Exec(`UPDATE disc_executions SET state=?, reason=?, ended_at=?, rev=? WHERE id=? AND state='queued'`, ExecMerged, x.ID, ms(at), rev, id); err != nil {
			return err
		}
	}
	return nil
}

func contextSource(tx querier, x Execution, m Member, reuse bool) (ContextSource, error) {
	src := ContextSource{Member: m, Exec: x}
	var err error
	if src.Discussion, err = scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, x.Discussion)); err != nil {
		return src, err
	}
	src.ProjectPath = src.Discussion.ProjectPath
	var p string
	if tx.QueryRow(`SELECT path FROM projects WHERE id=?`, src.Discussion.ProjectID).Scan(&p) == nil {
		src.ProjectPath = p
	}
	if src.Members, err = collect(tx, scanMember, `SELECT `+memberCols+` FROM disc_members WHERE discussion=? AND removed_at IS NULL ORDER BY created_at, rowid`, x.Discussion); err != nil {
		return src, err
	}
	if src.Bots, err = collect(tx, scanBot, `SELECT `+botCols+` FROM bots ORDER BY CASE WHEN sort_order > 0 THEN 0 ELSE 1 END, sort_order, created_at, LOWER(name)`); err != nil {
		return src, err
	}
	if src.Request, err = scanDiscMessage(tx.QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE id=?`, x.Message)); err != nil {
		return src, err
	}
	if src.Request.Quote != "" {
		if q, err := scanDiscMessage(tx.QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE id=?`, src.Request.Quote)); err == nil {
			src.Quote = &q
		}
	}
	if src.More, err = collect(tx, scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE id IN
		(SELECT message FROM disc_executions WHERE discussion=? AND state=? AND reason=?) ORDER BY seq`, x.Discussion, ExecMerged, x.ID); err != nil {
		return src, err
	}
	for _, r := range src.More {
		if r.Quote == "" {
			continue
		}
		if q, err := scanDiscMessage(tx.QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE id=?`, r.Quote)); err == nil {
			src.MoreQuotes = append(src.MoreQuotes, q)
		}
	}
	last := src.lastRequest()
	if src.Key, err = collect(tx, scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND key_at IS NOT NULL AND seq<? ORDER BY seq`, x.Discussion, last); err != nil {
		return src, err
	}
	// 冷启动新 worker 时，为「最近已读但晚于摘要」的近期对话提供只读暖机窗口（最多 8 条、累计 <= 8 KiB，去重 Key，不进 ContextEnd）
	if !reuse {
		hi := min(m.RecvSeq, last-1)
		lo := src.Discussion.SummarySeq
		if hi > lo {
			keySeq := make(map[int64]bool, len(src.Key))
			for _, km := range src.Key {
				keySeq[km.Seq] = true
			}
			tail, rerr := collect(tx, scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND seq>? AND seq<=? ORDER BY seq DESC LIMIT 32`, x.Discussion, lo, hi)
			if rerr != nil {
				return src, rerr
			}
			const perMsgCap = 2 << 10
			var picked []DiscMessage
			used := 0
			for _, rm := range tail {
				if keySeq[rm.Seq] {
					continue
				}
				body := rm.Body
				if len(body) > perMsgCap {
					body = truncateUTF8(body, perMsgCap) + "\n...(truncated; read full message by seq or id)"
				}
				if len(picked) > 0 && used+len(body) > RecentContextMaxBytes {
					break
				}
				rm.Body = body
				picked = append(picked, rm)
				used += len(body)
				if len(picked) >= RecentContextMaxMsgs {
					break
				}
			}
			for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
				picked[i], picked[j] = picked[j], picked[i]
			}
			src.RecentContext = picked
		}
	}
	from := m.RecvSeq
	if d := src.Discussion; d.Summary != "" && d.SummarySeq > from {
		// 摘要覆盖的那一段落后太多：用摘要代替，成员要细节时按序号补读
		upto := min(d.SummarySeq, src.Request.Seq-1)
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_messages WHERE discussion=? AND seq>? AND seq<=?`, x.Discussion, from, upto).Scan(&n); err != nil {
			return src, err
		}
		if n > SummarySkip {
			src.Skipped, src.SkippedTo, from = n, upto, upto
		}
	}
	// 并进来的请求之间别人说的话照常给（摘要只代替第一条请求之前的）
	src.Unreceived, err = collect(tx, scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND seq>? AND seq<? ORDER BY seq`, x.Discussion, from, last)
	return src, err
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	b := s[:maxBytes]
	for len(b) > 0 && !utf8.ValidString(b) {
		b = b[:len(b)-1]
	}
	return b
}

// --- 摘要

// SummaryInput 是成员在自己的一轮里写讨论摘要。
type SummaryInput struct {
	RoundCheck
	Body string
	At   time.Time
}

// SetSummary 保存成员写的摘要：核对轮次，摘要覆盖到这一轮的请求为止。加入的讨论交给房主（事件）。
func (s *Store) SetSummary(in SummaryInput) (Discussion, error) {
	var d Discussion
	err := s.withTx(func(tx *sql.Tx) error {
		x, err := checkRound(tx, in.RoundCheck, ExecRunning, ExecWaiting)
		if err != nil {
			return err
		}
		if x.Acked < x.ContextLen {
			return fmt.Errorf("%w: read %d of %d bytes", ErrNotAcked, x.Acked, x.ContextLen)
		}
		if err := writeSummary(tx, x, in.Body, in.At); err != nil {
			return err
		}
		d, err = scanDiscussion(tx.QueryRow(`SELECT `+discCols+` FROM discussions WHERE key=?`, x.Discussion))
		return err
	})
	return d, err
}

// writeSummary 把摘要写到讨论上（房主一侧）：覆盖到执行 x 的请求消息为止，不往回退。
func writeSummary(tx querier, x Execution, body string, at time.Time) error {
	var seq int64
	if err := tx.QueryRow(`SELECT seq FROM disc_messages WHERE id=?`, x.Message).Scan(&seq); err != nil {
		return err
	}
	var name string
	if err := tx.QueryRow(`SELECT name FROM disc_members WHERE id=?`, x.Member).Scan(&name); err != nil {
		return err
	}
	rev, err := bump(tx, x.Discussion)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE discussions SET summary=?, summary_seq=MAX(summary_seq, ?), summary_by=?, summary_at=?, rev=? WHERE key=?`,
		body, seq, name, ms(at), rev, x.Discussion)
	return err
}

// ClearSummary 去掉讨论的摘要（用户的操作，只在房主一侧）。
func (s *Store) ClearSummary(key string) error {
	return s.withTx(func(tx *sql.Tx) error {
		if err := activeDiscussion(tx, key); err != nil {
			return err
		}
		rev, err := bump(tx, key)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE discussions SET summary='', summary_seq=0, summary_by='', summary_at=0, rev=? WHERE key=?`, rev, key)
		return err
	})
}

// BindWorker 把新拉起的 worker 绑到 starting 的轮次上：同一事务里登记任务、轮次转 running、成员绑定 worker。
// 轮次已经不是 starting（被对账标成失败）时返回 ErrStaleRound，调用方关掉刚拉起的终端。
func (s *Store) BindWorker(execID string, t Task) error {
	return s.BindWorkerWithSync(execID, t, "", "", time.Time{})
}

// BindWorkerWithSync 与 BindWorker 相同，并在同一写事务内原子登记原生冷启动/续接轮次的 user 去重摘要（绑定 exec_id）。
func (s *Store) BindWorkerWithSync(execID string, t Task, userDigest, userAltDigest string, at time.Time) error {
	return s.withTx(func(tx *sql.Tx) error {
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, execID))
		if err != nil {
			return err
		}
		if x.State != ExecStarting || x.TaskID != t.ID {
			return ErrStaleRound
		}
		if err := addTask(tx, t); err != nil {
			return err
		}
		ok, err := setExec(tx, x.Discussion, x.ID, "('starting')", "state='running', worker=?", t.Worker)
		if err != nil {
			return err
		}
		if !ok {
			return ErrStaleRound
		}
		// 若 starting 期间用户改了配置导致 config_version 前进，必须保留 apply_pending=1，等本轮结束后换新 worker。
		if _, err := tx.Exec(`UPDATE disc_members SET task_id=?, worker=?, worker_config=?, apply_pending=CASE WHEN config_version != ? THEN 1 ELSE 0 END, rev=(SELECT rev FROM discussions WHERE key=?) WHERE id=?`,
			t.ID, t.Worker, x.ConfigVersion, x.ConfigVersion, x.Discussion, x.Member); err != nil {
			return err
		}
		if userDigest != "" || userAltDigest != "" {
			if at.IsZero() {
				at = time.Now()
			}
			if err := recordNativeSyncDigestTx(tx, x.Member, NativeSyncRoleUser, userDigest, userAltDigest, x.ID, at); err != nil {
				return err
			}
		}
		return nil
	})
}

// StartFailed 拉起 worker 失败：starting → failed，写明原因，暂停成员队列（不自动循环重试）。
// 拉起前就知道没启动（交接中、讨论暂停派发）时 requeue 为 true，回到队列。
func (s *Store) StartFailed(execID, reason string, requeue bool) error {
	return s.withTx(func(tx *sql.Tx) error {
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, execID))
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE exec_id=? AND exec_id != ''`, x.ID); err != nil {
			return err
		}
		if requeue {
			if err := rollbackOriginTaskUpdates(tx, x.ID); err != nil {
				return err
			}
			_, err = setExec(tx, x.Discussion, x.ID, "('starting','running')", "state='queued', task_id='', worker='', context='', context_index='', acked=0, started_at=NULL")
			return err
		}
		ok, err := setExec(tx, x.Discussion, x.ID, "('starting','running')", "state='failed', reason=?, ended_at=?", reason, ms(time.Now()))
		if err != nil || !ok {
			return err
		}
		if err := rollbackOriginTaskUpdates(tx, x.ID); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE disc_members SET paused=?, rev=(SELECT rev FROM discussions WHERE key=?) WHERE id=?`, "start failed", x.Discussion, x.Member)
		return err
	})
}

// --- 读取上下文

// ContextPage 是一页上下文正文。
type ContextPage struct {
	Execution string `json:"execution"`
	Text      string `json:"text"`
	From      int    `json:"from"`
	To        int    `json:"to"`
	Total     int    `json:"total"`
	Complete  bool   `json:"complete"` // 读到这一页就读完了
	Acked     int    `json:"acked"`
}

// ReadContext 从 from 字节处读最多 limit 字节（落在 UTF-8 字符边界上）。
func (s *Store) ReadContext(execID string, from, limit int) (ContextPage, Execution, error) {
	var text string
	x, err := scanExecution(s.reader().QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, execID))
	if err != nil {
		return ContextPage{}, x, err
	}
	if err := s.reader().QueryRow(`SELECT context FROM disc_executions WHERE id=?`, execID).Scan(&text); err != nil {
		return ContextPage{}, x, err
	}
	from = max(0, min(from, len(text)))
	for from > 0 && from < len(text) && !utf8.RuneStart(text[from]) {
		from--
	}
	to := min(len(text), from+limit)
	if to < len(text) {
		for to > from && !utf8.RuneStart(text[to]) {
			to--
		}
		if to == from {
			// 一个字符都放不下的极小 limit：至少给一个完整字符
			_, n := utf8.DecodeRuneInString(text[from:])
			to = from + n
		}
	}
	return ContextPage{Execution: x.ID, Text: text[from:to], From: from, To: to, Total: len(text), Complete: to == len(text), Acked: x.Acked}, x, nil
}

// AckContext 确认 CLI 已取得 [from, to)：只有和已确认部分相连时才推进；全部连续覆盖的消息推进成员的接收位置。
// 重复确认是幂等的。确认只说明 CLI 拿到了内容，不说明模型理解了。
func (s *Store) AckContext(execID string, from, to int) (int, error) {
	acked := 0
	err := s.withTx(func(tx *sql.Tx) error {
		var key, member, idx string
		var cfrom, total int64
		if err := tx.QueryRow(`SELECT discussion, member, acked, context_index, context_from, length(CAST(context AS BLOB)) FROM disc_executions WHERE id=?`, execID).
			Scan(&key, &member, &acked, &idx, &cfrom, &total); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if from > acked || to <= acked {
			return nil
		}
		acked = min(to, int(total))
		rev, err := bump(tx, key)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE disc_executions SET acked=?, rev=? WHERE id=?`, acked, rev, execID); err != nil {
			return err
		}
		var ends []ContextEnd
		json.Unmarshal([]byte(idx), &ends)
		// 快照里的消息按序号排好的前缀都确认了，接收位置才推到那里；读到较新的关键消息不跨过未读区间
		recv := int64(-1)
		bySeq := map[int64]int{}
		var seqs []int64
		for _, e := range ends {
			if old, ok := bySeq[e.Seq]; !ok || e.End > old {
				if !ok {
					seqs = append(seqs, e.Seq)
				}
				bySeq[e.Seq] = e.End
			}
		}
		sortInt64(seqs)
		for _, sq := range seqs {
			if bySeq[sq] > acked {
				break
			}
			recv = sq
		}
		if recv > cfrom {
			_, err = tx.Exec(`UPDATE disc_members SET recv_seq=MAX(recv_seq, ?), rev=? WHERE id=?`, recv, rev, member)
		}
		return err
	})
	return acked, err
}

func sortInt64(v []int64) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

// --- worker 汇报

// RoundCheck 是汇报时要对上的：任务、worker 和当前轮次。
type RoundCheck struct {
	Exec   string
	TaskID string
	Worker string // 为空不检查（用户在终端之外手动汇报）
}

func checkRound(tx querier, rc RoundCheck, states ...string) (Execution, error) {
	x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, rc.Exec))
	if errors.Is(err, ErrNotFound) {
		return x, ErrStaleRound
	}
	if err != nil {
		return x, err
	}
	if x.TaskID != rc.TaskID || rc.Worker != "" && x.Worker != rc.Worker {
		return x, ErrStaleRound
	}
	for _, st := range states {
		if x.State == st {
			return x, nil
		}
	}
	return x, ErrStaleRound
}

// FinishInput 是成员汇报这一轮。
type FinishInput struct {
	RoundCheck
	Failed  bool
	Body    string // 完整回复，显示在讨论里
	Summary string
	Report  string
	TaskMsg Message // 任务的 done 消息
	At      time.Time
	// SkipAck 为 true 时跳过 posse discussion read 确认校验并同步推进 recv_seq（供原生机器人会话定稿使用）。
	SkipAck bool
	// SyncDigest / SyncAltDigest 非空时在同一事务内持久化已定稿助手回复的去重摘要，消除定稿与反向同步之间的竞态窗口。
	SyncDigest    string
	SyncAltDigest string
}

// FinishExecution 在同一事务里：核对轮次（任务、worker、running）、确认上下文已读完、结束任务、写任务 done 消息、
// 写讨论回复、轮次转 done/failed。迟到或重复的汇报对不上当前轮次，返回 ErrStaleRound，不会结束下一轮。
func (s *Store) FinishExecution(in FinishInput) (DiscMessage, error) {
	var reply DiscMessage
	err := s.withTx(func(tx *sql.Tx) error {
		x, err := checkRound(tx, in.RoundCheck, ExecRunning, ExecWaiting)
		outcome := TaskDone
		if in.Failed {
			outcome = TaskFailed
		}
		if errors.Is(err, ErrStaleRound) && (x.State == ExecDone || x.State == ExecFailed) && x.TaskID == in.TaskID &&
			(in.Worker == "" || x.Worker == in.Worker) && x.Reply != "" {
			// 这一轮已经汇报过：内容一样是重跑（响应丢了），当作成功；不一样拒绝，不动任务（可能已在做下一轮）
			old, err := scanDiscMessage(tx.QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE id=?`, x.Reply))
			if err != nil {
				return err
			}
			if old.Body == in.Body && old.Outcome == outcome && old.Report == in.Report {
				reply = old
				return ErrAlreadyReported
			}
			return fmt.Errorf("%w: different reply for a reported execution", ErrConflict)
		}
		if err != nil {
			return err
		}
		if !in.SkipAck && x.Acked < x.ContextLen {
			return fmt.Errorf("%w: read %d of %d bytes", ErrNotAcked, x.Acked, x.ContextLen)
		}
		if in.SkipAck {
			if _, err := tx.Exec(`UPDATE disc_members SET recv_seq = MAX(recv_seq, (SELECT context_upto FROM disc_executions WHERE id=?)) WHERE id=?`, x.ID, x.Member); err != nil {
				return err
			}
		}
		status := TaskDone
		if in.Failed {
			status = TaskFailed
		}
		res, err := tx.Exec(`UPDATE tasks SET status=?, summary=?, report=?, ended_at=? WHERE id=? AND status='running'`, status, in.Summary, in.Report, ms(in.At), in.TaskID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrStaleRound
		}
		if err := addMessage(tx, in.TaskMsg); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE messages SET read_at=?, nudged_at=COALESCE(nudged_at, ?) WHERE task_id=? AND kind IN ('note','native_prompt') AND read_at IS NULL`, ms(in.At), ms(in.At), in.TaskID); err != nil {
			return err
		}
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, x.Member))
		if err != nil {
			return err
		}
		rev, err := bump(tx, x.Discussion)
		if err != nil {
			return err
		}
		quoteID := interleavedQuoteForExec(tx, x)
		reply = DiscMessage{ID: NewID("dm_") + NewID(""), Discussion: x.Discussion, Kind: DiscReply, AuthorMember: m.ID, AuthorName: m.Name, AuthorAgent: m.Agent,
			Body: in.Body, Quote: quoteID, Execution: x.ID, Report: in.Report, Outcome: status, Rev: rev, CreatedAt: in.At}
		if err := insertDiscMessageSrc(tx, &reply, in.TaskMsg.ID); err != nil {
			return err
		}
		state := ExecDone
		if in.Failed {
			state = ExecFailed
		}
		_, err = tx.Exec(`UPDATE disc_executions SET state=?, reply=?, ended_at=?, rev=? WHERE id=?`, state, reply.ID, ms(in.At), rev, x.ID)
		if err != nil {
			return err
		}
		if in.SyncDigest != "" || in.SyncAltDigest != "" {
			if err := recordNativeSyncDigestTx(tx, x.Member, NativeSyncRoleAssistant, in.SyncDigest, in.SyncAltDigest, x.ID, in.At); err != nil {
				return err
			}
		}
		return nil
	})
	return reply, err
}

// interleavedQuoteForExec 仅在本轮执行期间同讨论出现了其他插队消息（seq > req.Seq 且非本轮或被替代前轮产物）时，
// 返回源触发消息 ID 写入 reply/question 的 Quote 字段，保证跨页交错回复可精准回跳且不污染正常紧邻对话。
func interleavedQuoteForExec(tx *sql.Tx, x Execution) string {
	if x.Message == "" {
		return ""
	}
	var reqSeq int64
	if err := tx.QueryRow(`SELECT seq FROM disc_messages WHERE id=?`, x.Message).Scan(&reqSeq); err != nil || reqSeq <= 0 {
		return ""
	}
	var one int
	if err := tx.QueryRow(
		`SELECT 1 FROM disc_messages WHERE discussion=? AND seq>? AND (kind='user' OR (execution!=? AND execution!=?)) LIMIT 1`,
		x.Discussion, reqSeq, x.ID, x.RetryOf,
	).Scan(&one); err == nil && one == 1 {
		return x.Message
	}
	return ""
}

// AskInput 是成员在这一轮里提问。
type AskInput struct {
	RoundCheck
	TaskMsg Message  // 任务的 question 消息
	Choices []string // 可选答案（已规整）
	Multi   bool     // 是否允许同时选多项
	At      time.Time
}

// AskExecution 记下问题：任务 question 消息和讨论问题在同一事务里，轮次转 waiting。
func (s *Store) AskExecution(in AskInput) (DiscMessage, error) {
	var q DiscMessage
	err := s.withTx(func(tx *sql.Tx) error {
		x, err := checkRound(tx, in.RoundCheck, ExecRunning, ExecWaiting)
		if err != nil {
			return err
		}
		var status string
		if err := tx.QueryRow(`SELECT status FROM tasks WHERE id=?`, in.TaskID).Scan(&status); err != nil || status != TaskRunning {
			return ErrStaleRound
		}
		if err := addMessage(tx, in.TaskMsg); err != nil {
			return err
		}
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE id=?`, x.Member))
		if err != nil {
			return err
		}
		rev, err := bump(tx, x.Discussion)
		if err != nil {
			return err
		}
		quoteID := interleavedQuoteForExec(tx, x)
		q = DiscMessage{ID: NewID("dm_") + NewID(""), Discussion: x.Discussion, Kind: DiscQuestion, AuthorMember: m.ID, AuthorName: m.Name, AuthorAgent: m.Agent,
			Body: in.TaskMsg.Body, Quote: quoteID, Execution: x.ID, Question: in.TaskMsg.ID, Choices: in.Choices, Multi: in.Multi && len(in.Choices) > 0, Rev: rev, CreatedAt: in.At}
		if err := insertDiscMessageSrc(tx, &q, in.TaskMsg.ID); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE disc_executions SET state='waiting', rev=? WHERE id=?`, rev, x.ID)
		return err
	})
	return q, err
}

// QuestionByTaskMessage 是任务问题投影到讨论里的那条消息。
func (s *Store) QuestionByTaskMessage(taskMsgID string) (DiscMessage, error) {
	return scanDiscMessage(s.reader().QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE question=? AND kind='question'`, taskMsgID))
}

// AnswerInput 是用户回答一个讨论问题（群里或任务页）。
type AnswerInput struct {
	Question string // 任务的 question 消息 ID
	Body     string
	ClientID string
	TaskMsg  Message // 任务的 answer 消息
	At       time.Time
}

// AnswerQuestion 回答问题：任务 answer 消息和讨论回答在同一事务里，唯一约束保证一个问题只接受一次回答，
// 群里和任务页同时回答只有一边成功（另一边 ErrConflict）。普通群消息不会被当作答案。
func (s *Store) AnswerQuestion(in AnswerInput) (DiscMessage, error) {
	var a DiscMessage
	err := s.withTx(func(tx *sql.Tx) error {
		q, err := scanDiscMessage(tx.QueryRow(`SELECT `+dmsgCols+` FROM disc_messages WHERE question=? AND kind='question'`, in.Question))
		if err != nil {
			return err
		}
		if err := activeDiscussion(tx, q.Discussion); err != nil {
			return err
		}
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, q.Execution))
		if err != nil {
			return err
		}
		if x.State != ExecWaiting && x.State != ExecRunning {
			return fmt.Errorf("%w: execution is %s", ErrStaleRound, x.State)
		}
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE reply_to=? AND kind='answer'`, in.Question).Scan(&n); err != nil {
			return err
		}
		if n > 0 {
			return fmt.Errorf("%w: question already answered", ErrConflict)
		}
		rev, err := bump(tx, q.Discussion)
		if err != nil {
			return err
		}
		a = DiscMessage{ID: NewID("dm_") + NewID(""), Discussion: q.Discussion, Kind: DiscAnswer, Body: in.Body, Quote: q.ID, Execution: x.ID,
			Question: in.Question, ClientID: in.ClientID, Rev: rev, CreatedAt: in.At}
		if err := insertDiscMessage(tx, &a); err != nil {
			return fmt.Errorf("%w: question already answered", ErrConflict)
		}
		if err := addMessage(tx, in.TaskMsg); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE messages SET read_at=? WHERE id=? AND read_at IS NULL`, ms(in.At), in.Question); err != nil {
			return err
		}
		// 还有别的没回答的问题时仍是 waiting
		var open int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM disc_messages q WHERE q.execution=? AND q.kind='question'
			AND NOT EXISTS (SELECT 1 FROM disc_messages a WHERE a.discussion=q.discussion AND a.question=q.question AND a.kind='answer')`, x.ID).Scan(&open); err != nil {
			return err
		}
		if open == 0 {
			_, err = tx.Exec(`UPDATE disc_executions SET state='running', rev=? WHERE id=? AND state='waiting'`, rev, x.ID)
		}
		return err
	})
	return a, err
}

// --- 终结

// InterruptRunningExecution 在 worker 终端仍存活但本轮在终端内被中断/未汇报即回到空闲时，
// 仅把处于 running/waiting 的这一轮结算为 interrupted、将任务置为 stopped 并清空未投递提示，
// 保留成员对活 worker 的绑定，供用户点「重试」或继续 @ 时直接复用原终端上下文。
func (s *Store) InterruptRunningExecution(taskID, execID, reason string, at time.Time) (Execution, bool, error) {
	return s.settleRunningExecutionKeepWorker(taskID, execID, ExecInterrupted, reason, false, at)
}

// StopRunningExecutionKeepWorker 在用户主动停止本轮且保留热 worker 时，
// 把当前处于 running/waiting 的这一轮结算为 stopped，并清空未投递提示；
// pauseLocalQueue 为 true 时在同一事务内检查讨论是否存在未发预发送队列项，存在则原子置 queue_paused=1。
func (s *Store) StopRunningExecutionKeepWorker(taskID, execID, reason string, pauseLocalQueue bool, at time.Time) (Execution, bool, error) {
	return s.settleRunningExecutionKeepWorker(taskID, execID, ExecStopped, reason, pauseLocalQueue, at)
}

func (s *Store) settleRunningExecutionKeepWorker(taskID, execID, execState, reason string, pauseLocalQueue bool, at time.Time) (Execution, bool, error) {
	if taskID == "" || execID == "" {
		return Execution{}, false, nil
	}
	var out Execution
	changed := false
	err := s.withTx(func(tx *sql.Tx) error {
		x, err := scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=? AND task_id=?`, execID, taskID))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if x.State != ExecRunning && x.State != ExecWaiting {
			return nil
		}
		ok, err := setExec(tx, x.Discussion, x.ID, "('running','waiting')", "state=?, reason=?, ended_at=?", execState, reason, ms(at))
		if err != nil || !ok {
			return err
		}
		if _, err := tx.Exec(`UPDATE tasks SET status=?, summary='', report='', ended_at=? WHERE id=? AND status='running'`, TaskStopped, ms(at), taskID); err != nil {
			return err
		}
		// 若本轮在消息尚未投递到终端（nudged_at IS NULL）或明确未接单中止时就结算，
		// 在同一事务内回滚其消费的托管子任务通知并清除预写去重摘要，防止孤立摘要误吞后续同文终端直输。
		var undelivered int
		_ = tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE task_id=? AND kind IN ('note','native_prompt') AND read_at IS NULL AND nudged_at IS NULL`, taskID).Scan(&undelivered)
		if undelivered > 0 || reason == "prompt was not accepted by agent terminal" {
			if err := rollbackOriginTaskUpdates(tx, x.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE exec_id=? AND exec_id != ''`, x.ID); err != nil {
				return err
			}
		}
		// 同步把该任务尚未投递/未读的 native_prompt 与 note 标为已读，防止下一轮复用终端时把已停止轮次的提示串入
		if _, err := tx.Exec(`UPDATE messages SET read_at=?, nudged_at=COALESCE(nudged_at, ?) WHERE task_id=? AND read_at IS NULL`, ms(at), ms(at), taskID); err != nil {
			return err
		}
		if pauseLocalQueue {
			if _, err := pauseDiscQueueIfNonEmptyTx(tx, x.Discussion, DiscQueuePauseUserStop); err != nil {
				return err
			}
		}
		changed = true
		out, err = scanExecution(tx.QueryRow(`SELECT `+execCols+` FROM disc_executions WHERE id=?`, x.ID))
		return err
	})
	return out, changed, err
}

// EndTask 结束一个还在运行的任务（worker 退出、用户关闭、常驻进程重启后找不到 worker）：
// 同一事务里改任务状态、写任务消息（exit 等，msg 为 nil 不写），并把这个任务上进行中的轮次标成 execState。
// interrupt 为 true 时暂停成员队列（后续请求等用户「重新启动并继续」），否则（用户停止）解开绑定，下一轮新开 worker。
// 返回任务是否真的从 running 改了。
func (s *Store) EndTask(taskID, status string, msg *Message, execState, reason string, interrupt bool, at time.Time) (bool, error) {
	return s.EndTaskWithQueuePause(taskID, status, msg, execState, reason, interrupt, false, at)
}

// EndTaskWithQueuePause 同 EndTask；当 pauseLocalQueue 为 true 时，在同一 SQLite 事务内检查受影响讨论是否存在未发预发送项，
// 若存在则原子置 discussions.queue_paused=1, queue_pause_reason='user_stop'，杜绝软/硬停与后台调度器竞态抢跑。
func (s *Store) EndTaskWithQueuePause(taskID, status string, msg *Message, execState, reason string, interrupt, pauseLocalQueue bool, at time.Time) (bool, error) {
	changed := false
	err := s.withTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE tasks SET status=?, summary='', report='', ended_at=? WHERE id=? AND status='running'`, status, ms(at), taskID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		changed = n > 0
		if changed && msg != nil {
			if err := addMessage(tx, *msg); err != nil {
				return err
			}
		}
		return endRounds(tx, taskID, execState, reason, interrupt, pauseLocalQueue, at)
	})
	return changed, err
}

// endRounds 把任务上进行中的轮次结束掉，并按 interrupt 暂停或解绑成员。
func endRounds(tx querier, taskID, execState, reason string, interrupt, pauseLocalQueue bool, at time.Time) error {
	// 别人电脑上的执行、还没拉起 worker 的执行在本机没有任务：空任务 ID 不能拿来批量匹配
	if taskID == "" {
		return nil
	}
	xs, err := collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE task_id=? AND state IN `+inList(activeStates), taskID)
	if err != nil {
		return err
	}
	for _, x := range xs {
		if _, err := setExec(tx, x.Discussion, x.ID, inList(activeStates), "state=?, reason=?, ended_at=?", execState, reason, ms(at)); err != nil {
			return err
		}
		if x.State == ExecStarting {
			if err := rollbackOriginTaskUpdates(tx, x.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE exec_id=? AND exec_id != ''`, x.ID); err != nil {
				return err
			}
		} else if x.Acked == 0 {
			var undelivered int
			_ = tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE task_id=? AND kind IN ('note','native_prompt') AND read_at IS NULL AND nudged_at IS NULL`, taskID).Scan(&undelivered)
			if undelivered > 0 || reason == "prompt was not accepted by agent terminal" {
				if err := rollbackOriginTaskUpdates(tx, x.ID); err != nil {
					return err
				}
				if _, err := tx.Exec(`DELETE FROM disc_native_sync_digests WHERE exec_id=? AND exec_id != ''`, x.ID); err != nil {
					return err
				}
			}
		}
		if interrupt {
			_, err = tx.Exec(`UPDATE disc_members SET paused=?, rev=(SELECT rev FROM discussions WHERE key=?) WHERE id=?`, reason, x.Discussion, x.Member)
		} else {
			_, err = tx.Exec(`UPDATE disc_members SET task_id='', worker='', worker_config=0, rev=(SELECT rev FROM discussions WHERE key=?) WHERE id=? AND task_id=?`, x.Discussion, x.Member, taskID)
		}
		if err != nil {
			return err
		}
		if pauseLocalQueue {
			if _, err := pauseDiscQueueIfNonEmptyTx(tx, x.Discussion, DiscQueuePauseUserStop); err != nil {
				return err
			}
		}
	}
	return nil
}

// UnbindTask 解开绑定着这个任务的成员（用户关了 worker）：下一轮新开 worker，不算受阻。
func (s *Store) UnbindTask(taskID string) error {
	return s.withTx(func(tx *sql.Tx) error {
		m, err := scanMember(tx.QueryRow(`SELECT `+memberCols+` FROM disc_members WHERE task_id=? AND task_id!=''`, taskID))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		rev, err := bump(tx, m.Discussion)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE disc_members SET task_id='', worker='', worker_config=0, rev=? WHERE id=?`, rev, m.ID)
		return err
	})
}

// ReconcileResult 是启动对账的结果。
type ReconcileResult struct {
	Interrupted int
	Failed      int
	Paused      int
}

// ReconcileExecutions 在常驻进程启动（交接过来的在拿到锁之后）时对账：
//   - starting 而任务没登记或 worker 不在：启动失败，不自动重试；任务已登记、worker 交接过来了：转 running
//   - running、waiting 而任务不在运行（重启时已记成 lost）：中断
//   - restarted 为 true（普通重启，不是交接）时暂停还有排队请求的成员，等用户确认
//
// liveWorkers 是当前常驻进程内仍存活运行的 worker 终端 ID 快照（由调用方在事务外采集）。
func (s *Store) ReconcileExecutions(liveWorkers map[string]bool, restarted bool, at time.Time) (ReconcileResult, error) {
	var r ReconcileResult
	self := s.Self()
	err := s.withTx(func(tx *sql.Tx) error {
		// 只对本机的执行对账：别人电脑上的轮次（房主那边的成员执行、成员缓存里房主的执行）由它的拥有者负责
		xs, err := collect(tx, scanExecution, `SELECT `+execCols+` FROM disc_executions WHERE state IN `+inList(activeStates)+` AND owner IN ('', ?)`, self)
		if err != nil {
			return err
		}
		for _, x := range xs {
			var status, worker string
			terr := tx.QueryRow(`SELECT status, worker FROM tasks WHERE id=?`, x.TaskID).Scan(&status, &worker)
			switch {
			case x.State == ExecStarting && terr == nil && status == TaskRunning && liveWorkers[worker]:
				if _, err := setExec(tx, x.Discussion, x.ID, "('starting')", "state='running', worker=?", worker); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE disc_members SET task_id=?, worker=?, worker_config=?, rev=(SELECT rev FROM discussions WHERE key=?) WHERE id=?`, x.TaskID, worker, x.ConfigVersion, x.Discussion, x.Member); err != nil {
					return err
				}
			case x.State == ExecStarting:
				if _, err := setExec(tx, x.Discussion, x.ID, "('starting')", "state='failed', reason=?, ended_at=?", "worker start was interrupted", ms(at)); err != nil {
					return err
				}
				if err := rollbackOriginTaskUpdates(tx, x.ID); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE disc_members SET paused=?, rev=(SELECT rev FROM discussions WHERE key=?) WHERE id=?`, "worker start was interrupted", x.Discussion, x.Member); err != nil {
					return err
				}
				// 拉起了一半的专用终端没人认领：任务记 lost，留给用户清理
				if terr == nil && status == TaskRunning {
					tx.Exec(`UPDATE tasks SET status='lost', ended_at=? WHERE id=?`, ms(at), x.TaskID)
				}
				r.Failed++
			case terr == nil && status == TaskRunning && liveWorkers[worker]:
			default:
				if terr == nil && status == TaskRunning {
					if _, err := tx.Exec(`UPDATE tasks SET status='lost', ended_at=? WHERE id=?`, ms(at), x.TaskID); err != nil {
						return err
					}
				}
				if err := endRounds(tx, x.TaskID, ExecInterrupted, "daemon restarted", true, false, at); err != nil {
					return err
				}
				r.Interrupted++
			}
		}
		if !restarted {
			return nil
		}
		members, err := collect(tx, scanMember, `SELECT `+memberCols+` FROM disc_members m WHERE removed_at IS NULL AND paused='' AND owner IN ('', ?)
			AND EXISTS (SELECT 1 FROM disc_executions x WHERE x.member=m.id AND x.state='queued')`, self)
		if err != nil {
			return err
		}
		for _, m := range members {
			rev, err := bump(tx, m.Discussion)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE disc_members SET paused='daemon restarted', rev=? WHERE id=?`, rev, m.ID); err != nil {
				return err
			}
			r.Paused++
		}
		return nil
	})
	return r, err
}

// --- 附件清理

// ArchivedAttachments 是已归档讨论的附件（相对项目目录的路径），清理前列给用户看。
func (s *Store) ArchivedAttachments(key string) ([]Attachment, error) {
	d, err := s.Discussion(key)
	if err != nil {
		return nil, err
	}
	if d.Status != DiscussionArchived {
		return nil, fmt.Errorf("%w: only archived discussions", ErrConflict)
	}
	msgs, err := collect(s.reader(), scanDiscMessage, `SELECT `+dmsgCols+` FROM disc_messages WHERE discussion=? AND attachments!='' ORDER BY seq`, key)
	if err != nil {
		return nil, err
	}
	var out []Attachment
	for _, m := range msgs {
		out = append(out, m.Attachments...)
	}
	return out, nil
}

// AttachmentDir 是讨论附件在项目里的目录（相对项目目录）。
func AttachmentDir(localID string) string {
	return filepath.Join(".posse", "discussions", localID, "attachments")
}

// BotDiscussionUsage 描述一个全局机器人在某个讨论中的引用情况。
type BotDiscussionUsage struct {
	Key         string `json:"key"`
	Title       string `json:"title"`
	Status      string `json:"status"`
	ProjectName string `json:"projectName,omitempty"`
}

// DiscussionsReferencingBot 列出包含指定全局机器人活跃成员的所有讨论（活跃优先，其次按创建时间倒序）。
func (s *Store) DiscussionsReferencingBot(botID string) ([]BotDiscussionUsage, error) {
	botID = strings.TrimSpace(botID)
	if botID == "" {
		return nil, nil
	}
	rows, err := s.reader().Query(`SELECT DISTINCT d.key, d.title, d.status, d.project_name, d.created_at
		FROM disc_members m
		JOIN discussions d ON d.key = m.discussion
		WHERE m.bot_id = ? AND m.removed_at IS NULL
		ORDER BY CASE WHEN d.status = 'archived' THEN 1 ELSE 0 END, d.created_at DESC`, botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []BotDiscussionUsage
	for rows.Next() {
		var u BotDiscussionUsage
		var createdAt int64
		if err := rows.Scan(&u.Key, &u.Title, &u.Status, &u.ProjectName, &createdAt); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}
