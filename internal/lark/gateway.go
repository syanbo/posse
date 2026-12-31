package lark

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"posse/internal/store"
)

// ExecSnap 是网关用来刷新飞书进度卡与结果卡的执行快照。
type ExecSnap struct {
	ID              string
	Discussion      string
	MemberID        string
	MemberName      string
	Agent           string
	Model           string
	Effort          string
	Workspace       string
	State           string
	StartedAt       *time.Time
	EndedAt         *time.Time
	Tool            string
	ToolInput       string
	Phase           string
	Draft           string
	Subagents       int
	TraceCount      int
	ContextPct      *int   // 会话上下文占用百分比（0-100）；nil 表示未知或不支持
	PendingApproval bool   // 当前轮次正挂起等待管理员审批
	IsExternal      bool   // 当前轮次由非主人外部发起（进度卡采用脱敏模板）
	Trust           string // 持久化执行信任级（owner | external | ""），用于肯定性主人证据校验
}

// execCardTitle 是执行相关卡片的标题：优先显示实际答题的成员/角色名，未配置成员名时回退到机器人应用名，
// 避免在群聊卡片上重复拼接当前群名称。
func execCardTitle(botName string, snap ExecSnap) string {
	if name := strings.TrimSpace(snap.MemberName); name != "" {
		return name
	}
	return strings.TrimSpace(botName)
}

// cardBotName 返回用于当前会话内卡片标题的机器人应用原名，避免 EffectiveForChat 覆写的群名称重复出现在该群卡片上。
func (g *Gateway) cardBotName(bot BotConfig) string {
	if raw, ok := g.botByID(bot.ID); ok && strings.TrimSpace(raw.Name) != "" {
		return strings.TrimSpace(raw.Name)
	}
	return strings.TrimSpace(bot.Name)
}

// QuestionSnap 是重启/交接后从存储恢复提问卡片所需的快照信息。
type QuestionSnap struct {
	Discussion string
	Execution  string
	Agent      string
	Body       string
	Choices    []string
	Multi      bool
	Answer     string
}

// Host 由 Daemon 实现，连接飞书网关与 Posse 讨论/权限/工作区能力。
type Host interface {
	EnabledAgents() []string
	Workspaces() []WorkspaceRef
	EnsureDiscussion(bot BotConfig, chatID, chatType, titleHint string, isOwner bool) (store.LarkBinding, error)
	ActiveBinding(botID, chatID string) (store.LarkBinding, error)
	BindingByDiscussion(discKey string) (store.LarkBinding, error)
	// SyncTarget 决定一轮执行的结果/提问回写到哪个飞书会话（不该回写时 ok=false），replyTo 是应引用回复的飞书消息，threadID 是原消息所在话题 ID（主聊天流为空）。
	SyncTarget(discKey, execID string, followRoot bool) (binding store.LarkBinding, replyTo, threadID string, ok bool)
	BindingByTerminal(termID string) (store.LarkBinding, bool)
	SwitchAgent(binding store.LarkBinding, agentName, model string) (store.LarkBinding, error)
	SwitchWorkspace(binding store.LarkBinding, query string) (store.LarkBinding, error)
	ResetBinding(botID, chatID string) (shared bool, err error)
	PostFromLark(binding store.LarkBinding, body, metaHeader string, attachments []string, isOwner bool) (execIDs []string, err error)
	PostResultAction(binding store.LarkBinding, sourceExecID, body, metaHeader string, isOwner bool) (execIDs []string, err error)
	MatchesBotOrMember(bot BotConfig, chatID, text string) bool
	AnswerQuestion(questionID, body string) error
	StopExecution(execID string) error
	RetryExecution(execID string) (newExecID string, err error)
	DecidePermission(permID, behavior, source string) bool
	ExecutionSnapshot(execID string) (ExecSnap, bool)
	ExecutionReply(execID string) (string, bool)
	ActiveExecutionFor(discKey string) (ExecSnap, bool)
	SaveCard(c store.LarkCard) error
	GetCard(kind, refID string) (store.LarkCard, error)
	CardByMessageID(cardMsgID string) (store.LarkCard, error)
	ClaimResultAction(execID, acted string) (bool, store.LarkCard, error)
	ResetResultAction(execID, acted string) error
	QuestionSnapshot(questionID string) (QuestionSnap, bool)
	MarkEvent(botID, eventKey string) (bool, error)
	MarkBindingContext(bindingID, msgID string) error
}

// PermNotice 描述一次挂起的权限请求，由 Daemon 经 PermWatcher 交给网关。
type PermNotice struct {
	ID                 string
	ExecID             string
	TerminalID         string
	CallerOpenID       string
	Trust              string
	Agent              string
	Model              string
	Effort             string
	Workspace          string
	Tool               string
	Summary            string
	FullCommand        string
	BlockedSegments    []string
	RuleLabel          string
	AllowRoundEligible bool
}

type activeCard struct {
	botID        string
	profile      string
	botName      string
	execID       string
	chatID       string
	topic        string
	rootID       string
	replyTo      string
	inThread     bool
	cardMsgID    string
	promptBrief  string
	lastJSON     string
	interleaved  bool
	doneSeenAt   time.Time
	deferred     bool // 尚未发出飞书进度卡，出现实质工作进展时再补发
	silentTriage bool // true 表示本轮允许 Agent 返回 NO_REPLY 静默跳过，且未发卡时非正常终态不弹红卡
	lightweight  bool // true 表示本轮采用“贴 Typing 表情 + 按需升卡 + 简短纯文本直发”模式
	binding      store.LarkBinding
	botCfg       BotConfig

	// patchMu 串行化同一张飞书卡片的进度刷新、延迟发卡与最终结果/收拢补丁，防止在途进度覆盖最终结果或并发双重发卡。
	patchMu sync.Mutex
	closed  bool
}

type threadMessageFetcher interface {
	ListRecentThreadMessages(ctx context.Context, profile, threadID string, limit int) ([]FetchedMessage, error)
}

// chatOverrideUpdater 由 Daemon 实现，在统一配置锁下按群增量更新覆写并同步活跃绑定。
type chatOverrideUpdater interface {
	MutateChatOverride(botID, chatID string, mutate func(*ChatOverride)) (BotConfig, error)
}

// botDirectory 由 Daemon 实现，供 `/bot` 按名字或 ID 查全局机器人。
type botDirectory interface {
	ResolveBot(sel string) (id, name string, err error)
	BotNames() []string
}

// botListProvider 提供带 ID 与名称的全局机器人列表，供 `/bot` 渲染一键切换卡片。
type botListProvider interface {
	BotRefs() []BotRef
}

// QueuedExecRef 描述排队/挂起中的执行项，供 `/queue` 展示。
type QueuedExecRef struct {
	ID        string
	State     string
	CreatedAt time.Time
	Snippet   string
}

// RunningTaskRef 描述当前讨论下在途的托管子任务，供 `/tasks` 展示。
type RunningTaskRef struct {
	ID        string
	Title     string
	Agent     string
	Model     string
	Status    string
	CreatedAt time.Time
}

// OriginTaskRef 描述由某轮讨论执行（origin_exec）派出的托管只读子任务状态，
// 供飞书派单受理卡展示「运行中 / 已停止 / 失败」状态及单任务「停止 / 重试」按钮。
type OriginTaskRef struct {
	ID            string
	Title         string
	Status        string
	DiscussionKey string
	MemberID      string
	OriginExec    string
	RetryOf       string
	StoppedBy     string
	StoppedByName string
	RetriedByName string
	Retried       bool
	Archived      bool
	CreatedAt     time.Time
}

// StatusExtras 携带 `/status` 卡片的附加实时指标。
type StatusExtras struct {
	ContextPct   *int
	QueuedCount  int
	RunningTasks int
}

// modelController 由 Daemon 实现，供 `/model` 列出可选模型并切换当前会话模型或思考档位。
type modelController interface {
	ListAgentModels(ctx context.Context, agentName string) []ModelRef
	SwitchModel(b store.LarkBinding, model, effort string, effortOnly bool) (newModel, newEffort string, err error)
}

// sessionCompactor 由 Daemon 实现，供 `/compact` 向空闲活跃会话发送压缩上下文指令。
type sessionCompactor interface {
	CompactSession(b store.LarkBinding, instructions string) error
}

// statusExtrasProvider 由 Daemon 实现，供 `/status` 补齐上下文占用、排队与子任务数。
type statusExtrasProvider interface {
	StatusExtras(b store.LarkBinding) StatusExtras
}

// runningTasksProvider 由 Daemon 实现，供 `/tasks` 列出当前讨论在途托管子任务。
type runningTasksProvider interface {
	RunningTasksForDiscussion(discKey string) []RunningTaskRef
}

// runningTaskStopper 由 Daemon 实现，供空闲态 `/stop` 终止当前绑定成员仍在后台运行的托管子任务。
type runningTaskStopper interface {
	StopRunningTasksForBinding(b store.LarkBinding, operatorID, operatorName string) (int, error)
}

// originTaskController 由 Daemon 实现，供飞书派单受理卡与 `/tasks` 卡片查询、单任务停止与单任务重试。
type originTaskController interface {
	OriginTasksForExec(discKey, originExec string) []OriginTaskRef
	OriginTaskByID(taskID string) (OriginTaskRef, bool)
	StopOriginTask(b store.LarkBinding, taskID, operatorID, operatorName string) (OriginTaskRef, bool, error)
	RetryOriginTask(b store.LarkBinding, taskID string, isOwner bool, operatorID, operatorName string) (OriginTaskRef, error)
}

// executionInterrupter 由 Daemon 实现，供飞书卡片「中断前一轮并放行」按钮强制硬停前序轮次。
type executionInterrupter interface {
	InterruptExecution(execID string) error
}

// actorAwareExecutionStopper 供飞书 /stop 与卡片停止按钮透传操作人身份，使级联取消的子任务同步记录审计信息。
type actorAwareExecutionStopper interface {
	StopExecutionBy(execID, operatorID, operatorName string) error
	InterruptExecutionBy(execID, operatorID, operatorName string) error
}

// bindingActiveExecFinder 按当前飞书绑定（含共享多成员边界）查找应被 /stop 停止的活跃轮次。
type bindingActiveExecFinder interface {
	ActiveExecutionForBinding(b store.LarkBinding) (ExecSnap, bool)
}

// queueController 由 Daemon 实现，供 `/queue` 查看与清空排队中的轮次。
type queueController interface {
	QueuedExecutions(b store.LarkBinding) []QueuedExecRef
	ClearQueuedExecutions(b store.LarkBinding) (int, error)
}

// latestExecutionFinder 由 Daemon 实现，供 `/retry` 查找当前成员最近一轮终态执行。
type latestExecutionFinder interface {
	LatestExecutionForMember(discKey, memberID string) (execID, state string, ok bool)
}

// terminalExecFinder 由 Daemon 实现，按 worker 终端找它正在执行的那一轮。
type terminalExecFinder interface {
	ExecutionForTerminal(termID string) (ExecSnap, bool)
}

// permissionStatusLookup 由 Daemon 实现，供飞书审批回调在已超时或被其他端抢先处理时查询终态并收口卡片。
type permissionStatusLookup interface {
	PermissionStatus(permID string) (behavior, source string, ok bool)
}

// cardPoster 由 Daemon 实现，把解析出的第三方只读卡片快照与正文一起写入讨论消息。
type cardPoster interface {
	PostFromLarkWithCard(binding store.LarkBinding, body, metaHeader string, attachments []string, card *store.ExternalCard, isOwner bool) (execIDs []string, err error)
}

// callerAwarePoster 由 Daemon 实现，在落库执行时一并写入不可变的发起人身份、显示名与信任级别。
type callerAwarePoster interface {
	PostFromLarkCaller(binding store.LarkBinding, body, metaHeader string, attachments []string, card *store.ExternalCard, isOwner bool, callerOpenID, callerAppID, senderName string) (execIDs []string, err error)
}

// callerAwareResultPoster 由 Daemon 实现，由结果卡快捷操作按钮发起跟进时落库操作人身份、显示名与信任级别。
type callerAwareResultPoster interface {
	PostResultActionCaller(binding store.LarkBinding, sourceExecID, body, metaHeader string, isOwner bool, callerOpenID, callerAppID, senderName string) (execIDs []string, err error)
}

type chatMemberLister interface {
	ListChatMembers(ctx context.Context, profile, chatID string) ([]ChatSender, error)
}

// callerAwareRetrier 由 Daemon 实现，在重试轮次时将信任级别按 min(原轮次, 操作人) 落库。
type callerAwareRetrier interface {
	RetryExecutionCaller(execID string, isOwner bool, callerOpenID, callerAppID string) (newExecID string, err error)
}

// styleGateRetrier 由 Daemon 实现，在个人飞书分身出站门禁拦截后原回合排入重写执行，避免插入伪造人类消息。
type styleGateRetrier interface {
	RetryForStyleGate(binding store.LarkBinding, sourceExecID, rewritePrompt string) (newExecID string, err error)
}

// chatterPoster 由 Daemon 实现，在群开启「旁听同步普通消息」时仅将消息/只读卡片落库，不触发机器人执行。
type chatterPoster interface {
	PostLarkChatter(binding store.LarkBinding, senderID, senderName, body, msgID string, card *store.ExternalCard) error
}

// watermarkStore 由 Daemon 实现，将各群最近成功收到事件或完成补拉的时间水位持久化到 SQLite，
// 以便宿主机休眠唤醒、TCP 半开重连或常驻进程重启后精准回溯漏收消息。
type watermarkStore interface {
	GetWatermark(botID, chatID string) (time.Time, bool)
	AdvanceWatermark(botID, chatID string, at time.Time) error
}

// permPatchRetryWaits 控制审批卡片终态 Patch 失败后的有界重试退避（单测可改短）。
var permPatchRetryWaits = []time.Duration{
	250 * time.Millisecond,
	750 * time.Millisecond,
}

// permStore 由 Daemon 实现，将审批来源与卡片投递持久化分表保存，保证跨会话投递与进程重启后仍可按 permID 准确收口。
type permStore interface {
	SavePermRequest(r store.LarkPermRequest) error
	GetPermRequest(permID string) (store.LarkPermRequest, error)
	UpdatePermRequestDecision(permID, state, decidedBy, decidedSource string) error
	SavePermDelivery(d store.LarkPermDelivery) error
	ListPermDeliveries(permID string) ([]store.LarkPermDelivery, error)
}

// externalQuotaChecker 由 Daemon 实现，在外部同事单聊派发前校验并发配额与持久化每小时频次上限。
type externalQuotaChecker interface {
	CheckAndRecordExternalQuota(botID, callerOpenID string, maxConcurrent, rateLimitPerHour int) error
}

type activePerm struct {
	botID           string
	execID          string
	profile         string
	botName         string
	originChatName  string
	trust           string
	agentName       string
	wsLabel         string
	workDir         string
	tool            string
	summary         string
	blockedSegments []string
	ruleLabel       string
	allowRound      bool
	cardMsgID       string
	decidedBy       string
}

type consumerKind int

const (
	consumerMsg consumerKind = iota
	consumerCard
	consumerTask
)

type botRunner struct {
	cfg                  BotConfig
	cancel               context.CancelFunc
	mu                   sync.Mutex
	running              bool
	msgReady             bool
	cardReady            bool
	taskReady            bool
	needsReauth          bool
	nextRetryAt          time.Time
	authFailStreak       int
	reauthWake           chan struct{}
	testCardSentAt       time.Time
	testCardVerified     bool
	testCardMsgID        string
	everMsgReady         bool
	lastMsgDisconnectAt  time.Time
	lastTaskDisconnectAt time.Time
	lastErr              string
	taskLastErr          string
	taskWriteErr         string
	taskErrKind          string
	ident                BotIdentity
	identTriedAt         time.Time
	identDone            chan struct{}
	pendingIdentRetries  int
}

const (
	pendingAttachTTL              = 15 * time.Minute
	maxStagedAttachments          = 20
	defaultInboundDebounce        = 1500 * time.Millisecond
	maxInboundDebounce            = 6 * time.Second
	defaultTriageDebounce         = 5 * time.Second
	maxTriageDebounce             = 20 * time.Second
	defaultBusyDebounce           = 15 * time.Second
	maxBusyDebounce               = 45 * time.Second
	botIdentityRetryAfter         = 30 * time.Second
	defaultIdentityRetryWait      = 3 * time.Second
	maxIdentityRetryAttempts      = 2
	maxPendingIdentityEvents      = 32
	defaultReconnectCatchupMinGap = 10 * time.Second
	defaultReconnectCatchupMaxWin = 2 * time.Hour
	defaultReconnectCatchupRetry  = 15 * time.Second
	reconnectCatchupOverlap       = 30 * time.Second
	reconnectCatchupFetchLimit    = 50
	actionGrantTTL                = 10 * time.Minute
	actionGrantPruneAge           = 20 * time.Minute
)

// stagedKey 是暂存附件与防抖的会话键：同一群里同一发送者跨话题连发也合并成一轮。
type stagedKey struct {
	botID    string
	chatID   string
	senderID string
}

type debounceItem struct {
	ev       MessageEvent
	body     string
	msgID    string
	senderID string
}

type debounceBatch struct {
	bot          BotConfig
	ev           MessageEvent
	topic        string
	inThread     bool
	items        []debounceItem
	firstAt      time.Time
	lastAt       time.Time
	seq          uint64
	timer        *time.Timer
	silentTriage bool
	botSender    bool
	groupTriage  bool // 免 @ 群非主人静默分流跨人聚合桶
	busyHeld     bool // 会话已有活跃执行时启用忙时攒批窗口，当前轮次结束会提前刷出
	prefetched   *FetchedMessage
}

type debounceSnapshot struct {
	bot          BotConfig
	ev           MessageEvent
	topic        string
	inThread     bool
	items        []debounceItem
	firstAt      time.Time
	silentTriage bool
	botSender    bool
	groupTriage  bool
	prefetched   *FetchedMessage
}

type dispatchBatchMeta struct {
	multiSender   bool
	messageCount  int
	senderCount   int
	senderSummary string
	startedAt     time.Time
}

func (b *debounceBatch) snapshot() debounceSnapshot {
	return debounceSnapshot{
		bot:          b.bot,
		ev:           b.ev,
		topic:        b.topic,
		inThread:     b.inThread,
		items:        append([]debounceItem(nil), b.items...),
		firstAt:      b.firstAt,
		silentTriage: b.silentTriage,
		botSender:    b.botSender,
		groupTriage:  b.groupTriage,
		prefetched:   b.prefetched,
	}
}

func (b *debounceBatch) bodies() []string {
	out := make([]string, 0, len(b.items))
	for _, it := range b.items {
		out = append(out, it.body)
	}
	return out
}

func (b *debounceBatch) msgIDs() []string {
	out := make([]string, 0, len(b.items))
	for _, it := range b.items {
		if it.msgID != "" {
			out = append(out, it.msgID)
		}
	}
	return out
}

func (b *debounceBatch) singleSenderID() (string, bool) {
	if len(b.items) == 0 {
		return "", false
	}
	first := b.items[0].senderID
	for _, it := range b.items[1:] {
		if it.senderID != first {
			return "", false
		}
	}
	return first, true
}

type stagedAttachment struct {
	msgID    string
	fileKey  string
	kind     string // "image" | "file"
	fileName string // 原始文件名（可选）
	rootID   string
}

func (a stagedAttachment) displayLabel() string {
	if a.fileName != "" {
		return a.fileName
	}
	if a.kind == "image" {
		return tr("Image")
	}
	return tr("File")
}

type stagedBatch struct {
	id        string
	botID     string
	profile   string
	botName   string
	chatID    string
	chatType  string
	topic     string
	inThread  bool
	senderID  string
	updatedAt time.Time
	items     []stagedAttachment

	// cardMu 串行化同一暂存批次的发卡、更新与收拢，防止并发事件刷出多张卡或留下孤儿卡。
	cardMu       sync.Mutex
	cardMsgID    string
	closedStatus string
}

// Gateway 管理全部已启用的飞书机器人长连接、事件路由、卡片节流更新和三端同步。
type Gateway struct {
	client                     Client
	host                       Host
	home                       string
	nowFn                      func() time.Time                                                // 单测可注入时钟
	styleCheckFn               func(ctx context.Context, text, prefix string) StyleCheckResult // 单测可注入门禁检查
	debounceWindow             time.Duration                                                   // 连续短文本入站防抖静默窗；Start 默认开启 1.5s，单测默认 0 保持同步
	debounceMax                time.Duration                                                   // 单次防抖最大等待上限
	triageDebounceWindow       time.Duration                                                   // 免 @ 群静默分流防抖静默窗；Start 默认 5s
	triageDebounceMax          time.Duration                                                   // 免 @ 群静默分流最大等待上限；Start 默认 20s
	busyDebounceWindow         time.Duration                                                   // 会话正忙时的入站攒批静默窗；Start 默认 15s
	busyDebounceMax            time.Duration                                                   // 会话正忙时的入站攒批上限；Start 默认 45s（轮次结束会提前刷出）
	identityRetryDelay         time.Duration                                                   // 机器人身份暂时不可用时不确定 @ 消息的重判间隔；默认 3s
	reconnectCatchupMinGap     time.Duration                                                   // 长连接断线/失联超过该时长后重连触发补偿拉取；默认 10s
	reconnectCatchupMaxWindow  time.Duration                                                   // 断线重连补偿拉取的最大回溯窗口；默认 2h
	reconnectCatchupRetryDelay time.Duration                                                   // 唤醒瞬间拉取失败时的单次重试间隔；默认 15s

	mu                  sync.Mutex
	parentCtx           context.Context
	stopCtx             context.Context
	stopCancel          context.CancelFunc
	cfg                 Config
	profileOwners       map[string]string // profile -> 按应用命名空间探测并缓存的主人 open_id
	runners             map[string]*botRunner
	chatWatermarks      map[string]time.Time                  // botID:chatID -> 内存水位兜底（无持久 Host 时使用）
	activeCards         map[string]*activeCard                // execID -> 正在轮询更新的进度卡
	promptBriefs        map[string]string                     // execID -> 原提问简短摘要，供重试后继续带出引用简介
	resultBodies        map[string]string                     // execID -> 带快捷按钮的结果卡正文缓存，作为 ExecutionReply 的兜底
	resultActionLocks   map[string]*resultActionLock          // execID -> 串行化单张结果卡的按钮点击、回滚与 PatchCard
	inlineActions       map[string]*inlineActionRef           // followUpExecID -> 原地单卡收口的快捷按钮上下文
	activePerms         map[string]*activePerm                // permID -> 正在等待审批的权限卡
	permNotifyFailed    map[string]bool                       // execID -> 最近一次飞书审批卡发送失败标记（用于原会话进度卡提示）
	qCards              map[string]questionMem                // questionID -> 提问卡片上下文
	patchingQ           map[string]bool                       // questionID -> 正在执行 PatchCard，防并发双重刷新；结束后释放
	staged              map[stagedKey]*stagedBatch            // 单聊纯附件暂存，等待后续指令一并提交
	debounced           map[stagedKey]*debounceBatch          // 连续短文本入站防抖缓存
	ctxIngested         map[string]*ctxWatermark              // bindingKey -> 最近已入库 Posse 的飞书群消息 ID（用于群聊上下文增量截断）
	chatNames           map[string]*chatNameCacheSlot         // profile -> 已加入飞书群名称缓存（用于动态群标题与侧栏展示）
	chatMembers         map[string]*chatNameCacheSlot         // profile\0chatID -> 飞书群成员/机器人显示名缓存
	senderNames         map[string]map[string]senderNameEntry // profile -> (senderID -> 带 TTL 的显示名缓存)
	senderMisses        map[string]time.Time                  // profile\0senderID -> 按消息兜底查名失败冷却
	userState           map[string]*userChatState             // botID:chatID -> 个人分身轮询游标与安全阀状态
	userDrafts          map[string]*UserDraft                 // draftID -> 个人分身待审/历史草稿
	userRetries         map[string]userRetryMeta              // execID -> 个人分身门禁重写上下文
	userPolledRecent    map[string]userRecentSlot             // botID:chatID -> 本轮轮询拉回的近期消息缓存（供 fetchGroupContext 复用）
	sendingDrafts       map[string]bool                       // draftID -> 正在执行 ApproveUserDraft 发送，防并发双发
	userInFlight        map[string]int                        // botID:chatID -> 正在途发送计数，辅助识别真人手打
	taskLocks           map[string]*sync.Mutex                // botID\0taskGUID -> 串行化单任务的事件入站与回写
	taskPrepCancels     map[string]taskPrepEntry              // botID\0taskGUID -> 正在进行的准备阶段可取消句柄
	activeTaskExecs     map[string]*activeTaskExec            // execID -> 正在节流上报飞书任务步骤的执行
	memTaskCmds         map[string]store.LarkTaskCommand      // 仅当 host 未实现 taskControlledStore 时的内存兜底
	lastTaskReconcileAt time.Time                             // 上次周期性检查飞书任务待补偿记录的时间
	loopCancel          context.CancelFunc
}

type userRecentSlot struct {
	fetchedAt time.Time
	msgs      []FetchedMessage
}

const (
	maxCtxWatermarkIDs     = 64
	chatNameCacheTTL       = 10 * time.Minute
	chatNameFailCooldown   = 30 * time.Second
	chatNameFetchLimit     = 3 * time.Second
	chatMemberCacheTTL     = 30 * time.Minute
	chatMemberFailCooldown = 1 * time.Minute
	chatMemberFetchLimit   = 3 * time.Second
	senderMissCooldown     = 1 * time.Minute
)

type chatNameCacheSlot struct {
	fetchedAt time.Time
	names     map[string]string
}

type senderNameEntry struct {
	name     string
	cachedAt time.Time
}

type ctxWatermark struct {
	bindingTag string
	order      []string
	seen       map[string]struct{}
}

type resultActionLock struct {
	mu   sync.Mutex
	refs int
}

type inlineActionRef struct {
	sourceExecID string
	cardMsgID    string
	actionLabel  string
	actorName    string
	botID        string
	chatID       string
	threadID     string
}

type questionMem struct {
	discKey   string
	botID     string
	chatID    string
	profile   string
	botName   string
	agentName string
	question  string
	choices   []string
	multi     bool
	cardMsgID string
}

func NewGateway(home string, client Client, host Host) *Gateway {
	stopCtx, stopCancel := context.WithCancel(context.Background())
	gw := &Gateway{
		client:            client,
		host:              host,
		home:              home,
		stopCtx:           stopCtx,
		stopCancel:        stopCancel,
		debounceMax:       maxInboundDebounce,
		runners:           map[string]*botRunner{},
		activeCards:       map[string]*activeCard{},
		resultBodies:      map[string]string{},
		resultActionLocks: map[string]*resultActionLock{},
		inlineActions:     map[string]*inlineActionRef{},
		activePerms:       map[string]*activePerm{},
		permNotifyFailed:  map[string]bool{},
		qCards:            map[string]questionMem{},
		patchingQ:         map[string]bool{},
		staged:            map[stagedKey]*stagedBatch{},
		debounced:         map[stagedKey]*debounceBatch{},
		ctxIngested:       map[string]*ctxWatermark{},
		chatNames:         map[string]*chatNameCacheSlot{},
		chatMembers:       map[string]*chatNameCacheSlot{},
		senderNames:       map[string]map[string]senderNameEntry{},
		senderMisses:      map[string]time.Time{},
		userState:         map[string]*userChatState{},
		userDrafts:        map[string]*UserDraft{},
		userRetries:       map[string]userRetryMeta{},
		userPolledRecent:  map[string]userRecentSlot{},
		sendingDrafts:     map[string]bool{},
		userInFlight:      map[string]int{},
	}
	gw.loadUserPersistence()
	return gw
}

// CachedChatName 返回指定飞书 profile 已缓存的群名称（无网络阻塞），供常驻进程回填动态群标题。
func (g *Gateway) CachedChatName(profile, chatID string) string {
	profile = strings.TrimSpace(profile)
	chatID = strings.TrimSpace(chatID)
	if profile == "" || chatID == "" {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if slot := g.chatNames[profile]; slot != nil {
		return slot.names[chatID]
	}
	return ""
}

// normalizeSenderName 清洗飞书发送者显示名：去除会破坏信封头或注入键值的字符（换行/制表/方括号/等号）并折叠空白，过滤回退成裸 open_id/app_id 的无效值。
func normalizeSenderName(name, senderID string) string {
	cleaned := strings.NewReplacer("\r", " ", "\n", " ", "\t", " ", "]", "", "=", " ").Replace(name)
	name = strings.Join(strings.Fields(cleaned), " ")
	if name == "" {
		return ""
	}
	if senderID != "" && name == strings.TrimSpace(senderID) {
		return ""
	}
	if (strings.HasPrefix(name, "ou_") || strings.HasPrefix(name, "on_") || strings.HasPrefix(name, "cli_")) &&
		!strings.ContainsAny(name, " \t") && len(name) >= 12 {
		return ""
	}
	return name
}

func (g *Gateway) recordSenderName(profile, senderID, name string) {
	profile = strings.TrimSpace(profile)
	senderID = strings.TrimSpace(senderID)
	name = normalizeSenderName(name, senderID)
	if profile == "" || senderID == "" || name == "" {
		return
	}
	now := g.now()
	g.mu.Lock()
	if g.senderNames == nil {
		g.senderNames = map[string]map[string]senderNameEntry{}
	}
	if g.senderNames[profile] == nil {
		g.senderNames[profile] = map[string]senderNameEntry{}
	}
	g.senderNames[profile][senderID] = senderNameEntry{name: name, cachedAt: now}
	if g.senderMisses != nil {
		delete(g.senderMisses, profile+"\x00"+senderID)
	}
	g.mu.Unlock()
}

func (g *Gateway) cachedSenderName(profile, chatID, senderID string) string {
	profile = strings.TrimSpace(profile)
	senderID = strings.TrimSpace(senderID)
	if profile == "" || senderID == "" {
		return ""
	}
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	if chatID != "" {
		if slot := g.chatMembers[profile+"\x00"+chatID]; slot != nil && now.Sub(slot.fetchedAt) < chatMemberCacheTTL {
			if name := slot.names[senderID]; name != "" {
				return name
			}
		}
	}
	if byProf := g.senderNames[profile]; byProf != nil {
		if entry, ok := byProf[senderID]; ok && entry.name != "" && now.Sub(entry.cachedAt) < chatMemberCacheTTL {
			return entry.name
		}
	}
	return ""
}

// resolveSenderName 按 prefetched -> 内存缓存 -> 群成员列表缓存 -> 非主人按需 GetMessage 兜底的顺序解析飞书发送者真实姓名。
func (g *Gateway) resolveSenderName(ctx context.Context, bot BotConfig, chatID, chatType, msgID, senderID string, isOwner bool, prefetched *FetchedMessage) string {
	profile := strings.TrimSpace(bot.Profile)
	chatID = strings.TrimSpace(chatID)
	senderID = strings.TrimSpace(senderID)
	if prefetched != nil {
		pid := strings.TrimSpace(prefetched.Sender.ID)
		if pid == "" {
			pid = senderID
		}
		if name := normalizeSenderName(prefetched.Sender.Name, pid); name != "" {
			g.recordSenderName(profile, pid, name)
			if senderID != "" && senderID != pid {
				g.recordSenderName(profile, senderID, name)
			}
			return name
		}
	}
	if name := g.cachedSenderName(profile, chatID, senderID); name != "" {
		return name
	}

	// 群聊按需拉取一次整群成员与外部机器人并缓存，后续同群全部成员 O(1) 命中
	if chatType == "group" && profile != "" && chatID != "" && senderID != "" {
		cacheKey := profile + "\x00" + chatID
		now := g.now()
		needFetch := true
		g.mu.Lock()
		if slot := g.chatMembers[cacheKey]; slot != nil && now.Sub(slot.fetchedAt) < chatMemberCacheTTL {
			needFetch = false
		}
		g.mu.Unlock()

		if needFetch {
			var members []ChatSender
			var err error
			fetched := false
			cctx, cancel := context.WithTimeout(ctx, chatMemberFetchLimit)
			if bot.IsUserMode() {
				if uc, ok := g.client.(UserClient); ok {
					members, err = uc.ListChatMembersAsUser(cctx, profile, chatID)
					fetched = true
				}
			} else if ml, ok := g.client.(chatMemberLister); ok {
				members, err = ml.ListChatMembers(cctx, profile, chatID)
				fetched = true
			}
			cancel()

			if fetched {
				if err != nil {
					g.mu.Lock()
					if g.chatMembers == nil {
						g.chatMembers = map[string]*chatNameCacheSlot{}
					}
					var prev map[string]string
					if cur := g.chatMembers[cacheKey]; cur != nil {
						prev = cur.names
					}
					g.chatMembers[cacheKey] = &chatNameCacheSlot{
						fetchedAt: g.now().Add(-chatMemberCacheTTL + chatMemberFailCooldown),
						names:     prev,
					}
					g.mu.Unlock()
				} else {
					names := make(map[string]string, len(members))
					for _, m := range members {
						id := strings.TrimSpace(m.ID)
						alt := strings.TrimSpace(m.AltID)
						name := normalizeSenderName(m.Name, id)
						if name == "" {
							continue
						}
						if id != "" {
							names[id] = name
						}
						if alt != "" && alt != name {
							names[alt] = name
						}
					}
					nowFetched := g.now()
					g.mu.Lock()
					if g.chatMembers == nil {
						g.chatMembers = map[string]*chatNameCacheSlot{}
					}
					g.chatMembers[cacheKey] = &chatNameCacheSlot{fetchedAt: nowFetched, names: names}
					if g.senderNames == nil {
						g.senderNames = map[string]map[string]senderNameEntry{}
					}
					if g.senderNames[profile] == nil {
						g.senderNames[profile] = map[string]senderNameEntry{}
					}
					for id, name := range names {
						g.senderNames[profile][id] = senderNameEntry{name: name, cachedAt: nowFetched}
						if g.senderMisses != nil {
							delete(g.senderMisses, profile+"\x00"+id)
						}
					}
					g.mu.Unlock()
					if name := names[senderID]; name != "" {
						return name
					}
				}
			}
		}
	}

	// 兜底：群成员未命中（如超大群/新成员/外部单聊）时，仅对非主人按需查一次 GetMessage 并带短期失败冷却
	if !isOwner && profile != "" && msgID != "" {
		missKey := ""
		if senderID != "" {
			missKey = profile + "\x00" + senderID
			g.mu.Lock()
			if until, ok := g.senderMisses[missKey]; ok && g.now().Before(until) {
				g.mu.Unlock()
				return ""
			}
			g.mu.Unlock()
		}
		var fetched FetchedMessage
		var err error
		didFetch := false
		fctx, cancel := context.WithTimeout(ctx, chatMemberFetchLimit)
		if bot.IsUserMode() {
			if uc, ok := g.client.(UserClient); ok {
				fetched, err = uc.GetMessageAsUser(fctx, profile, msgID, "")
				didFetch = true
			}
		} else if fetcher, ok := g.client.(messageContextFetcher); ok {
			fetched, err = fetcher.GetMessage(fctx, profile, msgID, "")
			didFetch = true
		}
		cancel()
		if didFetch {
			if err == nil {
				pid := strings.TrimSpace(fetched.Sender.ID)
				if pid == "" {
					pid = senderID
				}
				if name := normalizeSenderName(fetched.Sender.Name, pid); name != "" {
					g.recordSenderName(profile, pid, name)
					if senderID != "" && senderID != pid {
						g.recordSenderName(profile, senderID, name)
					}
					return name
				}
			}
			if missKey != "" {
				g.mu.Lock()
				if g.senderMisses == nil {
					g.senderMisses = map[string]time.Time{}
				}
				g.senderMisses[missKey] = g.now().Add(senderMissCooldown)
				g.mu.Unlock()
			}
		}
	}
	return ""
}

// resolveGroupChatName 按配置优先、缓存其次、按需拉取飞书群列表兜底的顺序解析飞书群名称。
func (g *Gateway) resolveGroupChatName(ctx context.Context, bot BotConfig, chatID string) string {
	chatID = strings.TrimSpace(chatID)
	if chatID == "" {
		return ""
	}
	if ov, ok := bot.ChatOverrideOf(chatID); ok {
		if name := strings.TrimSpace(ov.Name); name != "" && name != chatID {
			return name
		}
	}
	profile := strings.TrimSpace(bot.Profile)
	if profile == "" {
		return ""
	}
	now := g.now()
	g.mu.Lock()
	slot := g.chatNames[profile]
	if slot != nil {
		if name := slot.names[chatID]; name != "" {
			g.mu.Unlock()
			return name
		}
		if now.Sub(slot.fetchedAt) < chatNameCacheTTL {
			g.mu.Unlock()
			return ""
		}
	}
	g.mu.Unlock()

	var res ChatListResult
	var err error
	cctx, cancel := context.WithTimeout(ctx, chatNameFetchLimit)
	defer cancel()
	if bot.IsUserMode() {
		uc, ok := g.client.(UserClient)
		if !ok {
			return ""
		}
		res, err = uc.ListUserChats(cctx, profile)
	} else {
		lister, ok := g.client.(interface {
			ListBotChats(ctx context.Context, profile string) (ChatListResult, error)
		})
		if !ok {
			return ""
		}
		res, err = lister.ListBotChats(cctx, profile)
	}
	if err != nil {
		// 拉取失败时写入短暂冷却，保留已有缓存，避免动态群每条消息都阻塞重试 3 秒
		g.mu.Lock()
		if g.chatNames == nil {
			g.chatNames = map[string]*chatNameCacheSlot{}
		}
		var prev map[string]string
		if cur := g.chatNames[profile]; cur != nil {
			prev = cur.names
		}
		g.chatNames[profile] = &chatNameCacheSlot{
			fetchedAt: g.now().Add(-chatNameCacheTTL + chatNameFailCooldown),
			names:     prev,
		}
		g.mu.Unlock()
		return ""
	}
	names := make(map[string]string, len(res.Chats))
	for _, ch := range res.Chats {
		id := strings.TrimSpace(ch.ChatID)
		name := strings.TrimSpace(ch.Name)
		if id != "" && name != "" && name != id {
			names[id] = name
		}
	}
	g.mu.Lock()
	if g.chatNames == nil {
		g.chatNames = map[string]*chatNameCacheSlot{}
	}
	g.chatNames[profile] = &chatNameCacheSlot{fetchedAt: g.now(), names: names}
	g.mu.Unlock()
	return names[chatID]
}

// resolveDiscussionTitleHint 为新建飞书讨论选择标题提示：群聊优先使用飞书群名称，避免被首条图片或闲聊消息占位。
func (g *Gateway) resolveDiscussionTitleHint(ctx context.Context, bot BotConfig, chatID, chatType, fallbackBody string) string {
	if chatType == "group" || bot.IsUserMode() {
		if name := g.resolveGroupChatName(ctx, bot, chatID); name != "" {
			return name
		}
	}
	titleHint := oneLine(fallbackBody, 36)
	if titleHint == "" {
		titleHint = bot.Name
	}
	return titleHint
}

func (g *Gateway) backgroundCtx() context.Context {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopCtx != nil {
		return g.stopCtx
	}
	if g.parentCtx != nil {
		return g.parentCtx
	}
	return context.Background()
}

func (g *Gateway) now() time.Time {
	if g.nowFn != nil {
		return g.nowFn()
	}
	return time.Now()
}

// Start 启动配置中的已启用机器人并开启 2.5 秒进度卡节流刷新循环。
func (g *Gateway) Start(ctx context.Context, cfg Config) {
	g.mu.Lock()
	g.parentCtx = ctx
	if g.stopCancel != nil {
		g.stopCancel()
	}
	g.stopCtx, g.stopCancel = context.WithCancel(ctx)
	if g.debounceWindow == 0 {
		g.debounceWindow = defaultInboundDebounce
	}
	if g.triageDebounceWindow == 0 {
		g.triageDebounceWindow = defaultTriageDebounce
	}
	if g.triageDebounceMax == 0 {
		g.triageDebounceMax = maxTriageDebounce
	}
	if g.busyDebounceWindow == 0 {
		g.busyDebounceWindow = defaultBusyDebounce
	}
	if g.busyDebounceMax == 0 {
		g.busyDebounceMax = maxBusyDebounce
	}
	g.mu.Unlock()
	g.Reload(cfg)
	loopCtx, cancel := context.WithCancel(ctx)
	g.mu.Lock()
	if g.loopCancel != nil {
		g.loopCancel()
	}
	g.loopCancel = cancel
	g.mu.Unlock()
	go g.progressLoop(loopCtx)
}

// Reload 热加载机器人配置：停掉已删除/禁用的机器人，启动新增或变更的机器人。
func (g *Gateway) Reload(cfg Config) {
	probed := map[string]string{}
	activeProfiles := map[string]bool{}
	for _, b := range cfg.Bots {
		if prof := strings.TrimSpace(b.Profile); prof != "" {
			activeProfiles[prof] = true
		}
	}
	if g.client != nil {
		// 仅对尚未持久化 OwnerOpenID 的连接按 profile 探测，避免多应用常规保存时重复拉起 CLI；
		// 且绝不把 IdentityUser 共享应用的 open_id 写入全局 cfg.OwnerOpenID 污染独立 Bot。
		probeProfiles := make([]string, 0, len(cfg.Bots))
		profileIsBot := map[string]bool{}
		seenProf := map[string]bool{}
		for _, b := range cfg.Bots {
			prof := strings.TrimSpace(b.Profile)
			if prof == "" {
				continue
			}
			if !b.IsUserMode() {
				profileIsBot[prof] = true
			}
			if strings.TrimSpace(b.OwnerOpenID) != "" {
				continue
			}
			if !seenProf[prof] {
				seenProf[prof] = true
				probeProfiles = append(probeProfiles, prof)
			}
		}
		if len(probeProfiles) > 0 || (len(cfg.Bots) == 0 && cfg.OwnerOpenID == "") {
			pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if len(cfg.Bots) == 0 && cfg.OwnerOpenID == "" {
				if id, err := g.client.OwnerOpenID(pctx, ""); err == nil && strings.TrimSpace(id) != "" {
					cfg.OwnerOpenID = strings.TrimSpace(id)
				}
			} else {
				for _, prof := range probeProfiles {
					if id, err := g.client.OwnerOpenID(pctx, prof); err == nil && strings.TrimSpace(id) != "" {
						id = strings.TrimSpace(id)
						probed[prof] = id
						if cfg.OwnerOpenID == "" && profileIsBot[prof] {
							cfg.OwnerOpenID = id
						}
					}
				}
			}
			cancel()
		}
	}

	g.mu.Lock()
	defer g.mu.Unlock()
	g.cfg = cfg
	if g.profileOwners != nil {
		for prof := range g.profileOwners {
			if !activeProfiles[prof] {
				delete(g.profileOwners, prof)
			}
		}
	}
	if len(probed) > 0 {
		if g.profileOwners == nil {
			g.profileOwners = map[string]string{}
		}
		for k, v := range probed {
			g.profileOwners[k] = v
		}
	}
	want := map[string]BotConfig{}
	for _, b := range cfg.Bots {
		b = NormalizeBot(b)
		if b.Enabled && b.ID != "" && b.Profile != "" {
			want[b.ID] = b
		}
	}
	for id, r := range g.runners {
		nb, ok := want[id]
		r.mu.Lock()
		oldProfile := r.cfg.Profile
		oldUserMode := r.cfg.IsUserMode()
		oldTaskEnabled := r.cfg.TaskAgentEnabled()
		r.mu.Unlock()
		if !ok || oldProfile != nb.Profile || oldUserMode != nb.IsUserMode() || oldTaskEnabled != nb.TaskAgentEnabled() {
			r.cancel()
			delete(g.runners, id)
		} else {
			r.mu.Lock()
			r.cfg = nb
			r.mu.Unlock()
		}
	}
	if g.parentCtx == nil {
		return
	}
	for id, b := range want {
		if _, exists := g.runners[id]; exists {
			continue
		}
		bctx, cancel := context.WithCancel(g.parentCtx)
		r := &botRunner{cfg: b, cancel: cancel, running: true, reauthWake: make(chan struct{}, 1)}
		g.runners[id] = r
		go g.runBot(bctx, r)
	}
}

func (g *Gateway) Stop() {
	g.mu.Lock()
	if g.loopCancel != nil {
		g.loopCancel()
		g.loopCancel = nil
	}
	if g.stopCancel != nil {
		g.stopCancel()
		g.stopCancel = nil
	}
	runners := g.runners
	g.runners = map[string]*botRunner{}
	debounced := g.debounced
	g.debounced = map[stagedKey]*debounceBatch{}
	g.mu.Unlock()
	pending := make([]*debounceBatch, 0, len(debounced))
	for _, b := range debounced {
		if b.timer != nil {
			b.timer.Stop()
		}
		pending = append(pending, b)
	}
	sort.Slice(pending, func(i, j int) bool {
		return pending[i].firstAt.Before(pending[j].firstAt)
	})
	for _, b := range pending {
		// 优雅退出或重载时同步刷出已入防抖池但尚未触发的批次，避免已推进水位/已 MarkEvent 的消息永久丢失。
		flushCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		g.dispatchDebouncedBatch(flushCtx, b.snapshot())
		cancel()
	}
	for _, r := range runners {
		r.cancel()
	}
}

func (g *Gateway) Config() Config {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cfg
}

func (g *Gateway) botByID(id string) (BotConfig, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, b := range g.cfg.Bots {
		if b.ID == id {
			return NormalizeBot(b), true
		}
	}
	return BotConfig{}, false
}

func (g *Gateway) Status() []BotStatus {
	g.mu.Lock()
	bots := append([]BotConfig(nil), g.cfg.Bots...)
	runners := map[string]*botRunner{}
	for k, v := range g.runners {
		runners[k] = v
	}
	pendingByBot := map[string]int{}
	loopsByBot := map[string][]UserLoopStatus{}
	nowMs := g.now().UnixMilli()
	for _, b := range bots {
		if b.IsUserMode() {
			pendingByBot[b.ID] = g.pendingDraftCountLocked(b.ID)
			loopsByBot[b.ID] = g.userLoopStatusesLocked(b, nowMs)
		}
	}
	g.mu.Unlock()
	out := make([]BotStatus, 0, len(bots))
	for _, b := range bots {
		st := BotStatus{
			ID:            b.ID,
			Name:          b.Name,
			Profile:       b.Profile,
			IdentityMode:  b.IdentityMode,
			Enabled:       b.Enabled,
			PendingDrafts: pendingByBot[b.ID],
			LoopStatuses:  loopsByBot[b.ID],
		}
		if r := runners[b.ID]; r != nil {
			r.mu.Lock()
			st.Running = r.running
			st.MsgReady = r.msgReady
			st.CardReady = r.cardReady
			st.TaskReady = r.taskReady
			st.NeedsReauth = r.needsReauth
			if !r.nextRetryAt.IsZero() {
				st.NextRetryAt = r.nextRetryAt.UnixMilli()
			}
			if !r.testCardSentAt.IsZero() {
				st.TestCardSentAt = r.testCardSentAt.UnixMilli()
			}
			st.TestCardVerified = r.testCardVerified
			st.LastError = r.lastErr
			st.TaskLastError = firstNonEmpty(r.taskLastErr, r.taskWriteErr)
			taskErrKind := r.taskErrKind
			r.mu.Unlock()
			switch {
			case !b.TaskAgentEnabled():
				st.TaskAgentState = TaskAgentStateDisabled
			case st.TaskReady:
				st.TaskAgentState = TaskAgentStateReady
			case taskErrKind != "":
				st.TaskAgentState = taskErrKind
			case b.TaskAgent != nil && !b.TaskAgent.Registered:
				st.TaskAgentState = TaskAgentStateNotRegistered
			case st.Running:
				st.TaskAgentState = TaskAgentStateConnecting
			default:
				st.TaskAgentState = TaskAgentStateDisabled
			}
		} else if b.TaskAgentEnabled() {
			if b.TaskAgent != nil && !b.TaskAgent.Registered {
				st.TaskAgentState = TaskAgentStateNotRegistered
			} else {
				st.TaskAgentState = TaskAgentStateDisabled
			}
		} else {
			st.TaskAgentState = TaskAgentStateDisabled
		}
		out = append(out, st)
	}
	return out
}

func (g *Gateway) runBot(ctx context.Context, r *botRunner) {
	r.mu.Lock()
	isUser := r.cfg.IsUserMode()
	taskEnabled := r.cfg.TaskAgentEnabled()
	r.mu.Unlock()
	if isUser {
		g.runUserPoller(ctx, r)
		return
	}
	// 异步预热机器人真实身份，不阻塞消息与卡片长连接订阅；
	// 若首条群消息早于预热完成到达，refreshBotIdentity 的 singleflight 会无缝等待本次预热结束。
	go g.refreshBotIdentity(ctx, r, true)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		g.consumeLoop(ctx, r, "im.message.receive_v1", consumerMsg, func(cfg BotConfig, line []byte) {
			g.handleMessageRaw(ctx, cfg, line)
		})
	}()
	go func() {
		defer wg.Done()
		g.consumeLoop(ctx, r, "card.action.trigger", consumerCard, g.handleCardActionRaw)
	}()
	if taskEnabled {
		wg.Add(1)
		go func() {
			defer wg.Done()
			g.consumeLoop(ctx, r, "task.task.update_user_access_v2", consumerTask, func(cfg BotConfig, line []byte) {
				g.handleTaskEventRaw(ctx, cfg, line)
			})
		}()
	}
	wg.Wait()
	r.mu.Lock()
	r.running, r.msgReady, r.cardReady, r.taskReady = false, false, false, false
	r.mu.Unlock()
}

func (g *Gateway) consumeLoop(ctx context.Context, r *botRunner, key string, kind consumerKind, handler func(BotConfig, []byte)) {
	backoff := 2 * time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		r.mu.Lock()
		cfg := r.cfg
		r.mu.Unlock()
		err := g.client.Consume(ctx, cfg.Profile, key, func() {
			now := g.now()
			var catchupCfg BotConfig
			runCatchup := false
			runTaskReconcile := false
			r.mu.Lock()
			switch kind {
			case consumerMsg:
				r.msgReady = true
				catchupCfg = r.cfg
				runCatchup = true
				r.lastMsgDisconnectAt = time.Time{}
				r.everMsgReady = true
				r.lastErr = ""
			case consumerCard:
				r.cardReady = true
				r.lastErr = ""
			case consumerTask:
				r.taskReady = true
				r.taskLastErr = ""
				r.taskErrKind = ""
				r.lastTaskDisconnectAt = time.Time{}
				catchupCfg = r.cfg
				runTaskReconcile = true
			}
			r.mu.Unlock()
			backoff = 2 * time.Second
			if runCatchup {
				go g.catchupMissedGroupMessages(ctx, catchupCfg, now, true)
			}
			if runTaskReconcile {
				go g.reconcileTaskRunsOnReady(ctx, catchupCfg)
			}
		}, func(line []byte) {
			r.mu.Lock()
			cur := r.cfg
			r.mu.Unlock()
			go handler(cur, line)
		})
		r.mu.Lock()
		switch kind {
		case consumerMsg:
			r.msgReady = false
			if r.everMsgReady && r.lastMsgDisconnectAt.IsZero() {
				r.lastMsgDisconnectAt = g.now()
			}
			if err != nil && ctx.Err() == nil {
				r.lastErr = err.Error()
				log.Printf("lark bot %s (%s): %v", cfg.Name, key, err)
			}
		case consumerCard:
			r.cardReady = false
			if err != nil && ctx.Err() == nil {
				r.lastErr = err.Error()
				log.Printf("lark bot %s (%s): %v", cfg.Name, key, err)
			}
		case consumerTask:
			r.taskReady = false
			if r.lastTaskDisconnectAt.IsZero() {
				r.lastTaskDisconnectAt = g.now()
			}
			if err != nil && ctx.Err() == nil {
				r.taskLastErr = err.Error()
				r.taskErrKind = classifyTaskConsumerError(err)
				log.Printf("lark bot %s (%s): %v", cfg.Name, key, err)
			}
		}
		r.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func (g *Gateway) handleMessageRaw(ctx context.Context, bot BotConfig, raw []byte) {
	var ev MessageEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return
	}
	g.HandleMessage(ctx, bot, ev)
}

func (g *Gateway) getChatWatermark(botID, chatID string) (time.Time, bool) {
	if botID == "" || chatID == "" {
		return time.Time{}, false
	}
	if ws, ok := g.host.(watermarkStore); ok {
		if t, ok := ws.GetWatermark(botID, chatID); ok {
			return t, true
		}
	}
	g.mu.Lock()
	t, ok := g.chatWatermarks[botID+":"+chatID]
	g.mu.Unlock()
	return t, ok && !t.IsZero()
}

func (g *Gateway) advanceChatWatermark(botID, chatID string, at time.Time) {
	if botID == "" || chatID == "" || at.IsZero() {
		return
	}
	if ws, ok := g.host.(watermarkStore); ok {
		_ = ws.AdvanceWatermark(botID, chatID, at)
	}
	key := botID + ":" + chatID
	g.mu.Lock()
	if g.chatWatermarks == nil {
		g.chatWatermarks = map[string]time.Time{}
	}
	if cur := g.chatWatermarks[key]; at.After(cur) {
		g.chatWatermarks[key] = at
	}
	g.mu.Unlock()
}

// catchupMissedGroupMessages 在 Bot 模式长连接就绪/重连后，按各群持久活跃水位（lastSeenAt）补偿拉取
// 已配置自动触发（免 @）群聊的漏收消息；仅在 ListRecentMessages 成功后推进水位，失败时安排单次延迟重试，
// 覆盖宿主机休眠唤醒、TCP 半开重连与常驻进程重启场景。
func (g *Gateway) catchupMissedGroupMessages(ctx context.Context, bot BotConfig, readyAt time.Time, allowRetry bool) {
	fetcher, ok := g.client.(messageContextFetcher)
	if !ok || ctx.Err() != nil {
		return
	}
	bot = NormalizeBot(bot)
	minGap := g.reconnectCatchupMinGap
	if minGap <= 0 {
		minGap = defaultReconnectCatchupMinGap
	}
	maxWin := g.reconnectCatchupMaxWindow
	if maxWin <= 0 {
		maxWin = defaultReconnectCatchupMaxWin
	}
	retryNeeded := false
	for _, ch := range bot.Chats {
		if ctx.Err() != nil {
			return
		}
		chatID := strings.TrimSpace(ch.ChatID)
		if chatID == "" || ch.EffectiveChatType() == "p2p" {
			continue
		}
		effBot, noMention := bot.EffectiveForChat(chatID)
		if !noMention || !effBot.AllowsChat(chatID) {
			continue
		}
		lastSeen, hasWM := g.getChatWatermark(bot.ID, chatID)
		if !hasWM {
			// 首次接入该免 @ 群：记录当前水位，不回溯历史旧消息
			g.advanceChatWatermark(bot.ID, chatID, readyAt)
			continue
		}
		if readyAt.Sub(lastSeen) < minGap {
			continue
		}
		since := lastSeen.Add(-reconnectCatchupOverlap)
		if floor := readyAt.Add(-maxWin); since.Before(floor) {
			since = floor
		}
		sinceMs := since.UnixMilli()
		fetchStart := g.now()
		fctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		msgs, err := fetcher.ListRecentMessages(fctx, effBot.Profile, chatID, reconnectCatchupFetchLimit)
		cancel()
		if err != nil {
			log.Printf("lark bot %s: reconnect catchup list %s: %v", bot.Name, chatID, err)
			retryNeeded = true
			continue
		}
		type timedMsg struct {
			tsMs int64
			msg  FetchedMessage
		}
		var due []timedMsg
		maxTs := fetchStart
		for _, m := range msgs {
			if m.Deleted || strings.TrimSpace(m.MessageID) == "" {
				continue
			}
			tsMs, ok := parseLarkCreateTimeMs(m.CreateTime)
			if !ok {
				continue
			}
			if mt := time.UnixMilli(tsMs); mt.After(maxTs) {
				maxTs = mt
			}
			if tsMs < sinceMs {
				continue
			}
			due = append(due, timedMsg{tsMs: tsMs, msg: m})
		}
		// ListRecentMessages 按降序返回，补拉时按时间正序重放以保持群消息先后关系
		slices.SortStableFunc(due, func(a, b timedMsg) int {
			if a.tsMs < b.tsMs {
				return -1
			}
			if a.tsMs > b.tsMs {
				return 1
			}
			return 0
		})
		for _, item := range due {
			if ctx.Err() != nil {
				return
			}
			g.HandleMessage(ctx, bot, fetchedToMessageEvent(chatID, "group", item.msg))
		}
		// 仅在该群成功拉取并重放后才推进水位，避免唤醒瞬间断网把漏收窗口吞掉
		g.advanceChatWatermark(bot.ID, chatID, maxTs)
	}
	if retryNeeded && allowRetry && ctx.Err() == nil {
		delay := g.reconnectCatchupRetryDelay
		if delay <= 0 {
			delay = defaultReconnectCatchupRetry
		}
		time.AfterFunc(delay, func() {
			if ctx.Err() != nil {
				return
			}
			g.catchupMissedGroupMessages(ctx, bot, g.now(), false)
		})
	}
}

func fetchedToMessageEvent(chatID, chatType string, m FetchedMessage) MessageEvent {
	senderID := strings.TrimSpace(m.Sender.ID)
	if senderID == "" {
		senderID = strings.TrimSpace(m.Sender.OpenBotID)
	}
	senderType := strings.TrimSpace(m.Sender.SenderType)
	if senderType == "" {
		if strings.TrimSpace(m.Sender.OpenBotID) != "" || strings.HasPrefix(senderID, "cli_") {
			senderType = "app"
		} else {
			senderType = "user"
		}
	}
	parentID := strings.TrimSpace(m.ParentID)
	if parentID == "" {
		parentID = strings.TrimSpace(m.ReplyTo)
	}
	return MessageEvent{
		EventID:     "catchup:" + m.MessageID,
		MessageID:   m.MessageID,
		ChatID:      chatID,
		ChatType:    chatType,
		RootID:      m.RootID,
		ParentID:    parentID,
		ReplyTo:     m.ReplyTo,
		ThreadID:    m.ThreadID,
		SenderID:    senderID,
		SenderType:  senderType,
		MessageType: m.MsgType,
		Content:     m.Content,
		CreateTime:  m.CreateTime,
		Mentions:    m.Mentions,
	}
}

// HandleMessage 处理一条飞书 IM 消息（单测可直接调用）。
func (g *Gateway) HandleMessage(ctx context.Context, bot BotConfig, ev MessageEvent) {
	g.handleMessage(ctx, bot, ev, true)
}

func isBotSender(ev MessageEvent) bool {
	return ev.SenderType == "app" || ev.SenderType == "bot"
}

func isSelfSenderID(ident BotIdentity, senderID string) bool {
	sid := strings.TrimSpace(senderID)
	if sid == "" {
		return false
	}
	return (ident.BotOpenID != "" && sid == ident.BotOpenID) || (ident.BotAppID != "" && sid == ident.BotAppID)
}

func (g *Gateway) handleMessage(ctx context.Context, bot BotConfig, ev MessageEvent, allowIdentityRetry bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	bot = NormalizeBot(bot)
	msgID := ev.MsgID()
	if msgID == "" || ev.ChatID == "" {
		return
	}
	botSender := isBotSender(ev)
	// 防自循环第 1 道：本网关发出的卡片消息（已登记在 lark_cards）直接忽略，也不记为群聊插队。
	if botSender {
		if _, err := g.host.CardByMessageID(msgID); err == nil {
			return
		}
	}
	latest, hadConfig := g.botByID(bot.ID)
	if hadConfig {
		if !latest.Enabled || latest.Profile != bot.Profile {
			return
		}
		bot = latest
	}
	// 专属审批群硬禁止触发 Agent，防止用户在审批卡下回复文字被注入到高权会话中执行。
	if bot.IsApprovalChat(ev.ChatID) {
		return
	}
	if ev.ParentID == "" && ev.ReplyTo != "" {
		ev.ParentID = ev.ReplyTo
	}
	if ev.ChatType == "group" && ev.ChatID != "" {
		wmAt := g.now()
		if tsMs, ok := parseLarkCreateTimeMs(ev.CreateTime); ok {
			wmAt = time.UnixMilli(tsMs)
		}
		g.advanceChatWatermark(bot.ID, ev.ChatID, wmAt)
	}
	// 同会话/话题在执行期间收到任何外部用户新消息（含未 @ 机器人或无权触发的群聊发言），都视为已有插队消息；
	// 机器人消息延后至确认非本机器人自身后再记插队，避免自循环回声误判。
	if !botSender {
		g.markChatInterleaved(ev.ChatID, ev.ThreadID, ev.RootID, "")
	}
	owner := g.ownerOpenIDForBot(bot)
	var effBot BotConfig
	var noMention bool
	chCfg, _ := bot.ChatOverrideOf(ev.ChatID)
	syncChatter := ev.ChatType == "group" && chCfg.SyncGroupChatter
	// 非免 @ 群与单聊保持严格过滤其他机器人消息；外部机器人的白名单明细延后到获取真实身份（及按需 GetMessage）后校验。
	if botSender {
		effBot, noMention = bot.EffectiveForChat(ev.ChatID)
		if ev.ChatType != "group" || !noMention || effBot.TriggerPolicy == TriggerSelf || !effBot.AllowsChat(ev.ChatID) {
			if syncChatter {
				ident := g.botIdentity(ctx, bot.ID, bot.Profile)
				if !isSelfSenderID(ident, ev.SenderID) {
					g.recordGroupChatter(ctx, effBot, ident, ev, true)
				}
			}
			return
		}
	} else if ev.ChatType == "p2p" {
		var p2pAllowed bool
		effBot, p2pAllowed, _ = bot.EffectiveForP2P(ev.SenderID, owner)
		if !p2pAllowed {
			return
		}
	} else {
		effBot, noMention = bot.EffectiveForChat(ev.ChatID)
		if !effBot.AllowsTrigger(ev.SenderID, owner, ev.ChatID) {
			if syncChatter {
				ident := g.botIdentity(ctx, bot.ID, bot.Profile)
				g.recordGroupChatter(ctx, effBot, ident, ev, false)
			}
			return
		}
	}
	// 群聊 @ 判定与防自循环始终按机器人真实身份（不以分身别名匹配，避免与同名同事冲突）。
	ident := g.botIdentity(ctx, bot.ID, bot.Profile)
	if ctx.Err() != nil {
		return
	}
	owner = g.ownerOpenIDForBot(bot)
	if hadConfig {
		latest, ok := g.botByID(bot.ID)
		if !ok || !latest.Enabled || latest.Profile != bot.Profile {
			return
		}
		owner = g.ownerOpenIDForBot(latest)
		bot = latest
		if botSender {
			effBot, noMention = bot.EffectiveForChat(ev.ChatID)
			if ev.ChatType != "group" || !noMention || effBot.TriggerPolicy == TriggerSelf || !effBot.AllowsChat(ev.ChatID) {
				return
			}
		} else if ev.ChatType == "p2p" {
			var p2pAllowed bool
			effBot, p2pAllowed, _ = bot.EffectiveForP2P(ev.SenderID, owner)
			if !p2pAllowed {
				return
			}
		} else {
			effBot, noMention = bot.EffectiveForChat(ev.ChatID)
			if !effBot.AllowsTrigger(ev.SenderID, owner, ev.ChatID) {
				return
			}
		}
	}
	// 防自循环第 2 道：外部机器人消息必须先确认本机真实身份已知，且发送者不是本机器人自身。
	var prefetched *FetchedMessage
	senderNoMention := false
	if botSender {
		if ident.BotOpenID == "" && ident.BotAppID == "" {
			return
		}
		if isSelfSenderID(ident, ev.SenderID) {
			return
		}
		g.markChatInterleaved(ev.ChatID, ev.ThreadID, ev.RootID, "")
		botIDs := []string{ev.SenderID}
		canTrig := effBot.AllowsAnyBotTrigger(ev.ChatID, botIDs...)
		canNM := effBot.AllowsAnyNoMention(owner, true, botIDs...)
		// 外部机器人事件可能缺少 sender_id 或仅携带 open_id（而白名单配的是 cli_xxx）：
		// 未直接命中时先拉一次 GetMessage 获取真实 sender.id 再复核白名单（结果复用给 dispatchMessage）。
		if (!canTrig || !canNM) && (ev.SenderID == "" || effBot.TriggerPolicy == TriggerAllowlist || effBot.EffectiveNoMentionPolicy() == NoMentionAllowlist) {
			if fetcher, ok := g.client.(messageContextFetcher); ok {
				fctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				fetched, ferr := fetcher.GetMessage(fctx, effBot.Profile, msgID, "")
				cancel()
				if ferr == nil {
					if fetched.Deleted || isSelfSenderID(ident, fetched.Sender.ID) || isSelfSenderID(ident, fetched.Sender.OpenBotID) {
						return
					}
					fc := fetched
					prefetched = &fc
					if sid := strings.TrimSpace(fetched.Sender.ID); sid != "" {
						botIDs = append(botIDs, sid)
					}
					if oid := strings.TrimSpace(fetched.Sender.OpenBotID); oid != "" {
						botIDs = append(botIDs, oid)
					}
					canTrig = effBot.AllowsAnyBotTrigger(ev.ChatID, botIDs...)
					canNM = effBot.AllowsAnyNoMention(owner, true, botIDs...)
				}
			}
		}
		if !canTrig {
			if syncChatter {
				g.recordGroupChatter(ctx, effBot, ident, ev, true)
			}
			return
		}
		senderNoMention = canNM
	} else {
		senderNoMention = noMention && effBot.AllowsNoMention(ev.SenderID, owner, false)
	}
	topic := topicOf(ev)
	matched := false
	matchedTextBot := false
	if ev.ChatType == "group" {
		var uncertain bool
		matched, uncertain = evaluateGroupMention(bot, ident, ev)
		if !senderNoMention && !matched {
			if uncertain && allowIdentityRetry {
				g.scheduleIdentityRetry(ctx, bot, ev)
			} else if syncChatter {
				g.recordGroupChatter(ctx, effBot, ident, ev, botSender)
			}
			return
		}
		if senderNoMention && !matched {
			if len(ev.Mentions) == 0 && !botSender && g.host.MatchesBotOrMember(effBot, ev.ChatID, ev.Content) {
				matchedTextBot = true
			} else if effBot.TriggerPolicy == TriggerSelf && isMentioningOthersOnly(bot, ident, ev) {
				// 单人免 @ 群仍忽略显式 @ 其他同事的发言，防止群内有第三人时误抢话；
				// 多人免 @ 群（TriggerGroup / TriggerAllowlist）不再硬拦，交给 Agent 自主判断是否回复。
				if uncertain && allowIdentityRetry {
					g.scheduleIdentityRetry(ctx, bot, ev)
				} else if syncChatter {
					g.recordGroupChatter(ctx, effBot, ident, ev, botSender)
				}
				return
			}
		}
	}
	if ok, err := g.host.MarkEvent(bot.ID, "msg:"+msgID); err != nil || !ok {
		return
	}

	// 多人免 @ 群中未显式 @ 本机器人（且非纯文本 @机器人名 路由）的消息进入静默自主判断模式：
	// 不预先发进度卡，由 Agent 自主决定直接回复 NO_REPLY 静默跳过还是开始干活/回复；
	// 管理员在免 @ 白名单（NoMentionAllowlist）中显式放行的外部机器人（如多维表格助手）属于定向自动触发源，直接发进度卡。
	allowlistedBot := botSender && effBot.EffectiveNoMentionPolicy() == NoMentionAllowlist
	silentTriage := ev.ChatType == "group" && senderNoMention && effBot.TriggerPolicy != TriggerSelf && !matched && !matchedTextBot && !allowlistedBot

	// 默认直接引用回复在主聊天流；仅用户自己在飞书话题内发言时才回复在原话题里
	inThread := topic != ""
	body := ev.Content
	if ev.MessageType != "interactive" {
		body = stripBotMentions(ev.Content, ev.Mentions, bot, ident)
	}
	isOwner := !botSender && owner != "" && ev.SenderID == owner

	// 快捷命令仅限人类用户触发：/help、/status、/stop、/retry、/tasks、/queue、/compact、/model、/agent、/ws、/new、/mention、/bot
	if !botSender && strings.HasPrefix(body, "/") {
		if g.handleCommand(ctx, bot, effBot, noMention, ev, topic, inThread, body, isOwner) {
			return
		}
	}

	// 单聊或对该发送者生效的免 @ 群收到纯文件/图片消息时，不立即触发无指令执行，先暂存等待补充指令或点击「立即发送」
	if !botSender && (ev.ChatType != "group" || senderNoMention) && ev.ParentID == "" {
		if meta, ok := parseAttachmentMeta(ev); ok {
			g.stageAttachment(ctx, effBot, ev, topic, inThread, meta)
			return
		}
	}

	// 免 @ 群中纯表情/纯 emoji 反应（未 @ 本机器人、未引用任何消息）不唤醒 Agent、不占用排队轮次；
	// 开启旁听同步时仍落库为 chatter，保留群聊氛围上下文。
	if silentTriage && !botSender && ev.ParentID == "" && isDebounceableTextEvent(ev, body) && isPureEmojiReaction(body) {
		if syncChatter {
			g.recordGroupChatter(ctx, effBot, ident, ev, false)
		}
		return
	}

	// 连续短文本入站防抖：将静默窗内同一人类发送者（以及免 @ 群非主人静默分流）的多条纯文本合并为一次 Agent 回合
	// （外部机器人消息直接派发，避免无 sender_id 时跨机器人合并）
	if !botSender && g.getDebounceWindow() > 0 && isDebounceableTextEvent(ev, body) {
		g.enqueueTextDebounce(effBot, ev, topic, inThread, body, silentTriage, botSender)
		return
	}

	// 若同发送者（或免 @ 群同话题静默分流桶）有尚未触发的防抖文本，按时间顺序前置合并或先行刷出
	var extraMsgIDs []string
	if !botSender && ev.ChatType == "group" {
		if gprev := g.takeOrFlushGroupTriageBefore(ctx, effBot.ID, ev.ChatID, topic, ev.SenderID, ev.ParentID); gprev != nil {
			if prevBody := strings.Join(gprev.bodies(), "\n"); prevBody != "" {
				if body != "" {
					body = prevBody + "\n" + body
				} else {
					body = prevBody
				}
			}
			if ev.ParentID == "" && gprev.ev.ParentID != "" {
				ev.ParentID = gprev.ev.ParentID
			}
			extraMsgIDs = append(extraMsgIDs, gprev.msgIDs()...)
		}
	}
	if prev := g.takeDebounced(stagedKey{
		botID:    effBot.ID,
		chatID:   ev.ChatID,
		senderID: ev.SenderID,
	}); prev != nil {
		prevBody := strings.Join(prev.bodies(), "\n")
		if prevBody != "" {
			if body != "" {
				body = prevBody + "\n" + body
			} else {
				body = prevBody
			}
		}
		if ev.ParentID == "" && prev.ev.ParentID != "" {
			ev.ParentID = prev.ev.ParentID
		}
		if !prev.silentTriage {
			silentTriage = false
		}
		extraMsgIDs = append(extraMsgIDs, prev.msgIDs()...)
	}

	g.dispatchMessageWithBatch(ctx, effBot, ident, ev, topic, inThread, body, silentTriage, botSender, matched, extraMsgIDs, prefetched, nil)
}

func (g *Gateway) dispatchMessage(ctx context.Context, bot BotConfig, ident BotIdentity, ev MessageEvent, topic string, inThread bool, body string, silentTriage, botSender bool, extraMsgIDs []string, prefetched *FetchedMessage) {
	g.dispatchMessageWithBatch(ctx, bot, ident, ev, topic, inThread, body, silentTriage, botSender, false, extraMsgIDs, prefetched, nil)
}

func (g *Gateway) dispatchMessageWithBatch(ctx context.Context, bot BotConfig, ident BotIdentity, ev MessageEvent, topic string, inThread bool, body string, silentTriage, botSender, explicitMention bool, extraMsgIDs []string, prefetched *FetchedMessage, batchMeta *dispatchBatchMeta) {
	msgID := ev.MsgID()
	multiSenderBatch := batchMeta != nil && batchMeta.multiSender

	// 群聊显式 @ 本机器人且剥离 @ 后无附加文字（如先发素材再单发 "@Keke"，或引用回复只发 "@Keke"）：
	// 复用 handleMessage 按原始机器人身份判定的 explicitMention，避免群覆写名覆盖 effBot.Name 导致误判；
	// 不静默丢弃，并在事件未携带 parent_id 时按 msgID 补查一次 reply_to/parent_id。
	explicitBareMention := explicitMention && ev.ChatType == "group" && !silentTriage && !botSender && !bot.IsUserMode() && body == ""

	// 卡片消息（im.message.receive_v1 下 content 为原始 JSON）、缺少 sender_id 的机器人消息、
	// 或群聊裸 @ 提及（补查事件流可能遗漏的 reply_to/parent_id）：
	// 优先用 GetMessage 拉取可读渲染文本与真实发送者信息，并做防自循环第 3 道校验。
	senderName := ""
	var extCard *store.ExternalCard
	var fetchedMsg *FetchedMessage
	didFetchMsg := false
	if ev.MessageType == "interactive" || (botSender && ev.SenderID == "") || prefetched != nil || (explicitBareMention && ev.ParentID == "") {
		var fetched FetchedMessage
		var ferr error
		hasFetched := false
		if prefetched != nil {
			fetched = *prefetched
			hasFetched = true
			didFetchMsg = true
		} else if fetcher, ok := g.client.(messageContextFetcher); ok {
			fctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			fetched, ferr = fetcher.GetMessage(fctx, bot.Profile, msgID, "")
			cancel()
			hasFetched = ferr == nil
			didFetchMsg = true
		}
		if hasFetched {
			if fetched.Deleted {
				return
			}
			if botSender && (isSelfSenderID(ident, fetched.Sender.ID) || isSelfSenderID(ident, fetched.Sender.OpenBotID)) {
				return
			}
			if ev.ParentID == "" {
				ev.ParentID = cmp.Or(strings.TrimSpace(fetched.ParentID), strings.TrimSpace(fetched.ReplyTo))
			}
			if ev.RootID == "" && strings.TrimSpace(fetched.RootID) != "" {
				ev.RootID = strings.TrimSpace(fetched.RootID)
			}
			fCopy := fetched
			fetchedMsg = &fCopy
			senderName = normalizeSenderName(fetched.Sender.Name, fetched.Sender.ID)
			if senderName != "" {
				g.recordSenderName(bot.Profile, fetched.Sender.ID, senderName)
				if fetched.Sender.OpenBotID != "" && fetched.Sender.OpenBotID != fetched.Sender.ID {
					g.recordSenderName(bot.Profile, fetched.Sender.OpenBotID, senderName)
				}
			}
			cardSourceName := senderName
			if cardSourceName == "" {
				cardSourceName = strings.TrimSpace(fetched.Sender.ID)
			}
			if ev.MessageType == "interactive" {
				if fc := strings.TrimSpace(fetched.Content); fc != "" {
					if strings.HasPrefix(fc, "{") {
						if parsed := extractInteractiveCardText(fc); parsed != "" {
							body = parsed
						} else {
							body = fc
						}
					} else {
						body = fc
					}
				}
				if parsedCard, plain := ParseExternalCard(ev, fetchedMsg, cardSourceName); parsedCard != nil {
					extCard = parsedCard
					if plain != "" {
						body = plain
					}
				}
			}
		} else if ev.MessageType == "interactive" {
			if parsedCard, plain := ParseExternalCard(ev, nil, senderName); parsedCard != nil {
				extCard = parsedCard
				if plain != "" {
					body = plain
				}
			}
		}
	}

	// 下载消息携带的图片/文件附件（若有），并合并此前暂存的同会话附件
	var cleanupDirs []string
	defer func() {
		for _, dir := range cleanupDirs {
			_ = os.RemoveAll(dir)
		}
	}()
	atts, attDir := g.downloadEventAttachments(ctx, bot, ev)
	if attDir != "" {
		cleanupDirs = append(cleanupDirs, attDir)
	}
	var stagedBatch *stagedBatch
	if !botSender && !multiSenderBatch {
		stagedBatch = g.takeStaged(ctx, stagedKey{
			botID:    bot.ID,
			chatID:   ev.ChatID,
			senderID: ev.SenderID,
		})
	}
	parentCoveredByStaged := false
	if stagedBatch != nil {
		stagedAtts, stagedDir, downloadedMsgIDs := g.downloadAttachmentsList(ctx, bot, stagedBatch.items)
		if stagedDir != "" {
			cleanupDirs = append(cleanupDirs, stagedDir)
		}
		atts = append(stagedAtts, atts...)
		if ev.ParentID != "" && downloadedMsgIDs[ev.ParentID] {
			parentCoveredByStaged = true
		}
	}
	if body == "" && len(atts) == 0 && ev.ParentID == "" && !explicitBareMention {
		return
	}

	// 先展开被引用父消息的正文与附件（已由暂存覆盖的纯附件父消息不再重复拉取）
	var quotedBlock string
	if ev.ParentID != "" && !parentCoveredByStaged {
		var parentAtts []string
		var parentDir string
		quotedBlock, parentAtts, parentDir = g.fetchParentContext(ctx, bot, ev.ParentID)
		if parentDir != "" {
			cleanupDirs = append(cleanupDirs, parentDir)
		}
		atts = append(atts, parentAtts...)
	}
	if body == "" && len(atts) == 0 && quotedBlock == "" && !explicitBareMention {
		return
	}

	titleHint := g.resolveDiscussionTitleHint(ctx, bot, ev.ChatID, ev.ChatType, body)
	owner := g.ownerOpenIDForBot(bot)
	if bot.IsUserMode() {
		// 个人分身优先按该会话已核验的 SelfUserID 判定主人身份，避免多应用间 open_id 隔离导致错配。
		if selfID, _ := g.userSelfFilterIDs(bot.ID, ev.ChatID); selfID != "" {
			owner = selfID
		}
	}
	isOwner := !multiSenderBatch && !botSender && owner != "" && ev.SenderID == owner
	// 外部同事单聊并发与持久化每小时频次上限校验
	if ev.ChatType == "p2p" && !isOwner && !botSender && !bot.IsUserMode() && bot.ExternalDM != nil {
		if qc, ok := g.host.(externalQuotaChecker); ok {
			if qerr := qc.CheckAndRecordExternalQuota(bot.ID, strings.TrimSpace(ev.SenderID), bot.ExternalDM.MaxConcurrent, bot.ExternalDM.RateLimitPerHour); qerr != nil {
				if stagedBatch != nil {
					g.closeStagedCard(ctx, stagedBatch, "cancelled")
				}
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", qerr.Error())
				return
			}
		}
	}
	// 个人分身会话绑定始终保持非主人级（EnsureDiscussion 内部亦纵深兜底），避免群绑定被误提权为 1:1 双向直聊。
	binding, err := g.host.EnsureDiscussion(bot, ev.ChatID, ev.ChatType, titleHint, isOwner && !bot.IsUserMode())
	if err != nil {
		if stagedBatch != nil {
			g.closeStagedCard(ctx, stagedBatch, "cancelled")
		}
		if !silentTriage && !bot.IsUserMode() {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
		}
		return
	}

	// 按当前讨论水位增量补齐群聊近期上下文（只拉上次进 Posse 之后未入库的群消息）
	var contextBlocks []string
	if (ev.ChatType == "group" || bot.IsUserMode()) && bot.GroupContextCount > 0 {
		if block := g.fetchGroupContext(ctx, bot, ident, binding, msgID, ev.ParentID, extraMsgIDs, bot.GroupContextCount); block != "" {
			contextBlocks = append(contextBlocks, block)
		}
	}
	if quotedBlock != "" {
		contextBlocks = append(contextBlocks, quotedBlock)
	}

	callerOpenID, callerAppID := "", ""
	if multiSenderBatch {
		senderName = batchMeta.senderSummary
	} else if botSender {
		fetchedSID := ""
		fetchedBotOpenID := ""
		if fetchedMsg != nil {
			fetchedSID = strings.TrimSpace(fetchedMsg.Sender.ID)
			fetchedBotOpenID = strings.TrimSpace(fetchedMsg.Sender.OpenBotID)
		}
		switch {
		case strings.HasPrefix(fetchedSID, "cli_"):
			callerAppID = fetchedSID
		case strings.HasPrefix(strings.TrimSpace(ev.SenderID), "cli_"):
			callerAppID = strings.TrimSpace(ev.SenderID)
		case fetchedSID != "":
			callerOpenID = fetchedSID
		case fetchedBotOpenID != "":
			callerOpenID = fetchedBotOpenID
		default:
			callerOpenID = strings.TrimSpace(ev.SenderID)
		}
	} else {
		callerOpenID = strings.TrimSpace(ev.SenderID)
		if callerOpenID == "" && fetchedMsg != nil {
			callerOpenID = strings.TrimSpace(fetchedMsg.Sender.ID)
		}
	}
	if !multiSenderBatch && senderName == "" {
		lookupID := callerOpenID
		if lookupID == "" {
			lookupID = callerAppID
		}
		fallbackMsgID := msgID
		if didFetchMsg {
			fallbackMsgID = ""
		}
		senderName = g.resolveSenderName(ctx, bot, ev.ChatID, ev.ChatType, fallbackMsgID, lookupID, isOwner, fetchedMsg)
	}
	if extCard != nil && senderName != "" && normalizeSenderName(extCard.Source, "") == "" {
		extCard.Source = senderName
	}

	// 在消息头部附上飞书坐标，方便技能（如报障排查）按 chat_id / parent_id 反查多维表格记录
	var metaParts []string
	metaParts = append(metaParts, "chat_id="+ev.ChatID)
	if ev.ChatType != "" {
		metaParts = append(metaParts, "chat_type="+ev.ChatType)
	}
	if ev.ParentID != "" {
		metaParts = append(metaParts, "parent_id="+ev.ParentID)
	}
	if ev.RootID != "" {
		metaParts = append(metaParts, "root_id="+ev.RootID)
	}
	metaParts = append(metaParts, "message_id="+msgID)
	if ev.MessageType != "" && ev.MessageType != "text" {
		metaParts = append(metaParts, "message_type="+ev.MessageType)
	}
	if botSender {
		metaParts = append(metaParts, "sender_type=bot")
	}
	if senderName != "" {
		metaParts = append(metaParts, "sender="+senderName)
	}
	metaHeader := "[Feishu " + strings.Join(metaParts, " ") + "]"
	if bot.IsUserMode() {
		_, styleContent, _ := LoadStyleProfile(bot.EffectiveStylePath)
		metaHeader += "\n" + BuildUserPersonaHeader(styleContent, ev.ChatType, silentTriage, isOwner)
	} else if silentTriage {
		if multiSenderBatch {
			metaHeader += fmt.Sprintf("\n[Batched group messages: %d consecutive messages from %d participants merged before dispatch]", batchMeta.messageCount, batchMeta.senderCount)
		}
		metaHeader += "\n[Auto-triage] This group message did not directly @mention you. Decide based on your role whether you should respond or act on it. If no reply is needed (for example, colleagues chatting with each other, messages directed at someone else, or notices outside your scope), respond ONLY with `NO_REPLY` (or if reporting via `posse task done`, pass `--body \"NO_REPLY\"`) so Posse stays silent in Feishu."
	}
	// 将群上下文与引用父消息并入 metaHeader，保持 body 为纯净用户正文，避免前置 "[" 遮挡开头的 @角色名 路由。
	if len(contextBlocks) > 0 {
		metaHeader = metaHeader + "\n\n" + strings.Join(contextBlocks, "\n\n")
	}
	var execIDs []string
	if cp, ok := g.host.(callerAwarePoster); ok {
		execIDs, err = cp.PostFromLarkCaller(binding, body, metaHeader, atts, extCard, isOwner, callerOpenID, callerAppID, senderName)
	} else if extCard != nil {
		if cp, ok := g.host.(cardPoster); ok {
			execIDs, err = cp.PostFromLarkWithCard(binding, body, metaHeader, atts, extCard, isOwner)
		} else {
			execIDs, err = g.host.PostFromLark(binding, body, metaHeader, atts, isOwner)
		}
	} else {
		execIDs, err = g.host.PostFromLark(binding, body, metaHeader, atts, isOwner)
	}
	if err != nil {
		if stagedBatch != nil {
			g.closeStagedCard(ctx, stagedBatch, "cancelled")
		}
		if !silentTriage && !bot.IsUserMode() {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
		}
		return
	}
	if ev.ChatType == "group" || bot.IsUserMode() {
		g.recordGroupContextWatermark(binding, msgID, extraMsgIDs)
	}
	if stagedBatch != nil {
		g.closeStagedCard(ctx, stagedBatch, "submitted")
	}
	brief := summarizePromptBrief(body, 28)
	if bot.IsUserMode() {
		startedAt := g.now()
		if batchMeta != nil && !batchMeta.startedAt.IsZero() {
			startedAt = batchMeta.startedAt
		}
		for _, execID := range execIDs {
			g.recordUserExecMeta(execID, userRetryMeta{
				BotID:      bot.ID,
				ChatID:     ev.ChatID,
				ChatName:   titleHint,
				ReplyTo:    msgID,
				InThread:   inThread,
				Topic:      topic,
				SenderName: senderName,
				SourceText: oneLine(body, 140),
				StartedAt:  startedAt,
			})
			// 写入空 CardMsgID 的 exec 关联记录，确保真实 larkHost.SyncTarget 能定位飞书群与原消息（绝不发飞书卡）。
			_ = g.host.SaveCard(store.LarkCard{
				Kind: "exec", RefID: execID, BotID: bot.ID, ChatID: ev.ChatID,
				ReplyTo: msgID, ThreadID: topic, DiscussionKey: binding.DiscussionKey, Status: "user_pending",
			})
		}
		return
	}
	tryLightweight := !silentTriage && stagedBatch == nil && len(execIDs) == 1 && bot.UseLightweightReply() && g.canAddWorkingReaction(msgID)
	if tryLightweight {
		// 先同步落库 lightweight 记录并注册 activeCards，再调外部 CLI 贴表情，
		// 彻底消除 PostFromLark 异步启动执行与 SaveCard 之间的竞态窗口（避免快完成轮次丢回复）。
		target := execCardTarget{
			execID: execIDs[0], chatID: ev.ChatID, topic: topic, rootID: ev.RootID,
			replyTo: msgID, inThread: inThread, brief: brief,
		}
		ac := g.registerDeferredExecCard(bot, binding, target, true)
		if !g.tryAddWorkingReaction(ctx, bot, msgID) {
			g.fallbackLightweightToProgressCard(ctx, bot, binding, target, ac)
		}
		return
	}
	for _, execID := range execIDs {
		target := execCardTarget{
			execID: execID, chatID: ev.ChatID, topic: topic, rootID: ev.RootID,
			replyTo: msgID, inThread: inThread, brief: brief,
		}
		if silentTriage {
			g.registerDeferredExecCard(bot, binding, target, false)
		} else {
			g.startExecCard(ctx, bot, binding, target)
		}
	}
}

func (g *Gateway) canAddWorkingReaction(msgID string) bool {
	if strings.TrimSpace(msgID) == "" {
		return false
	}
	_, ok := g.client.(botReactionClient)
	return ok
}

// tryAddWorkingReaction 以机器人身份在触发消息上贴工作表情（Typing）；未实现该接口或飞书报错时返回 false，由调用方降级发进度卡。
func (g *Gateway) tryAddWorkingReaction(ctx context.Context, bot BotConfig, msgID string) bool {
	if strings.TrimSpace(msgID) == "" {
		return false
	}
	rc, ok := g.client.(botReactionClient)
	if !ok {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := rc.AddReaction(rctx, bot.Profile, msgID, DefaultWorkingEmoji); err != nil {
		log.Printf("lark bot %s: add working reaction %s on %s (fallback to progress card): %v", bot.Name, DefaultWorkingEmoji, msgID, err)
		return false
	}
	return true
}

// fallbackLightweightToProgressCard 在贴工作表情失败时，把尚未结束且尚未升卡的轻量轮次降级为标准进度卡。
func (g *Gateway) fallbackLightweightToProgressCard(ctx context.Context, bot BotConfig, binding store.LarkBinding, t execCardTarget, ac *activeCard) {
	if ac == nil {
		return
	}
	ac.patchMu.Lock()
	defer ac.patchMu.Unlock()
	if ac.closed || ac.cardMsgID != "" {
		return
	}
	wsLabel := g.workspaceLabel(binding.WorkspaceID)
	cardName := ac.botName
	if snap, ok := g.host.ExecutionSnapshot(t.execID); ok {
		if snap.Workspace != "" {
			wsLabel = snap.Workspace
		}
		cardName = execCardTitle(g.cardBotName(bot), snap)
	}
	prevExecID := g.queuedBehindExecID(binding.DiscussionKey, t.execID)
	agentLabel := g.execAgentLabel(t.execID, binding.Agent, bot.Model, bot.Effort)
	cardJSON := BuildProgressCard(bot.ID, cardName, agentLabel, wsLabel, t.execID, tr("Queued"), "0s", "", "", "", 0, prevExecID)
	sentInThread := t.inThread
	sentID, serr := g.client.ReplyCard(ctx, bot.Profile, t.replyTo, sentInThread, cardJSON)
	if serr != nil || sentID == "" {
		sentID, serr = g.client.SendCard(ctx, bot.Profile, t.chatID, cardJSON)
		if serr == nil && sentID != "" {
			sentInThread = false
		}
	}
	if serr != nil || sentID == "" {
		log.Printf("lark bot %s: fallback progress card after reaction failure: %v", bot.Name, serr)
		return
	}
	sentTopic, sentRoot := ac.topic, ac.rootID
	if !sentInThread {
		sentTopic = ""
		sentRoot = ""
	}
	ac.cardMsgID = sentID
	ac.deferred = false
	ac.lightweight = false
	ac.lastJSON = cardJSON
	_ = g.host.SaveCard(store.LarkCard{
		Kind:          "exec",
		RefID:         t.execID,
		BotID:         bot.ID,
		ChatID:        t.chatID,
		ReplyTo:       t.replyTo,
		ThreadID:      sentTopic,
		CardMsgID:     sentID,
		DiscussionKey: binding.DiscussionKey,
		Status:        "active",
	})
	g.mu.Lock()
	ac.inThread = sentInThread
	ac.topic = sentTopic
	ac.rootID = sentRoot
	ac.interleaved = false
	g.markChatInterleavedLocked(t.chatID, sentTopic, sentRoot, t.execID)
	g.mu.Unlock()
}

// execCardTarget 描述一张进度卡发到哪里；reuseCardID 非空时先尝试把已有卡片（如附件暂存卡）原地改成进度卡。
type execCardTarget struct {
	execID      string
	chatID      string
	topic       string
	rootID      string
	replyTo     string
	inThread    bool
	brief       string
	reuseCardID string
}

// registerDeferredExecCard 登记暂不发进度卡的执行记录（silentTriage 静默分流或 lightweight 表情占位模式），
// 保留 SyncTarget 关联，待 tickProgress 观测到升卡信号时再补发进度卡。
func (g *Gateway) registerDeferredExecCard(bot BotConfig, binding store.LarkBinding, t execCardTarget, lightweight bool) *activeCard {
	baseName := g.cardBotName(bot)
	cardName := baseName
	if snap, ok := g.host.ExecutionSnapshot(t.execID); ok {
		cardName = execCardTitle(baseName, snap)
	}
	return g.recordExecCard(bot, binding, t, cardName, "", "", t.inThread, true, lightweight)
}

// startExecCard 为飞书发起的一轮执行发进度卡并登记，后续进度刷新与结果回写都靠这条记录找回发起的会话。
func (g *Gateway) startExecCard(ctx context.Context, bot BotConfig, binding store.LarkBinding, t execCardTarget) {
	wsLabel := g.workspaceLabel(binding.WorkspaceID)
	baseName := g.cardBotName(bot)
	cardName := baseName
	if snap, ok := g.host.ExecutionSnapshot(t.execID); ok {
		if snap.Workspace != "" {
			wsLabel = snap.Workspace
		}
		cardName = execCardTitle(baseName, snap)
	}
	prevExecID := g.queuedBehindExecID(binding.DiscussionKey, t.execID)
	agentLabel := g.execAgentLabel(t.execID, binding.Agent, bot.Model, bot.Effort)
	cardJSON := BuildProgressCard(bot.ID, cardName, agentLabel, wsLabel, t.execID, tr("Queued"), "0s", "", "", "", 0, prevExecID)
	cardMsgID := t.reuseCardID
	sentInThread := t.inThread
	if cardMsgID == "" || g.client.PatchCard(ctx, bot.Profile, cardMsgID, cardJSON) != nil {
		sentID, serr := g.client.ReplyCard(ctx, bot.Profile, t.replyTo, t.inThread, cardJSON)
		if serr != nil || sentID == "" {
			sentID, serr = g.client.SendCard(ctx, bot.Profile, t.chatID, cardJSON)
			if serr == nil && sentID != "" {
				sentInThread = false
			}
		}
		if serr != nil || sentID == "" {
			log.Printf("lark bot %s: reply progress card: %v", bot.Name, serr)
			return
		}
		cardMsgID = sentID
	}
	g.recordExecCard(bot, binding, t, cardName, cardMsgID, cardJSON, sentInThread, false, false)
}

func (g *Gateway) recordExecCard(bot BotConfig, binding store.LarkBinding, t execCardTarget, cardName, cardMsgID, cardJSON string, inThread, deferred, lightweight bool) *activeCard {
	cardTopic, rootID := t.topic, t.rootID
	if inThread {
		if rootID == "" {
			rootID = t.replyTo
		}
	} else {
		cardTopic = ""
		rootID = ""
	}
	status := "active"
	if deferred {
		if lightweight {
			status = "lightweight"
		} else {
			status = "deferred"
		}
	}
	_ = g.host.SaveCard(store.LarkCard{
		Kind:          "exec",
		RefID:         t.execID,
		BotID:         bot.ID,
		ChatID:        t.chatID,
		ReplyTo:       t.replyTo,
		ThreadID:      cardTopic,
		CardMsgID:     cardMsgID,
		DiscussionKey: binding.DiscussionKey,
		Status:        status,
	})
	ac := &activeCard{
		botID:       bot.ID,
		profile:     bot.Profile,
		botName:     cardName,
		execID:      t.execID,
		chatID:      t.chatID,
		topic:       cardTopic,
		rootID:      rootID,
		replyTo:     t.replyTo,
		inThread:    inThread,
		cardMsgID:   cardMsgID,
		promptBrief: t.brief,
		lastJSON:    cardJSON,
	}
	if deferred {
		ac.deferred = true
		ac.silentTriage = !lightweight
		ac.lightweight = lightweight
		ac.binding = binding
		ac.botCfg = bot
	}
	g.mu.Lock()
	if !deferred {
		g.markChatInterleavedLocked(t.chatID, cardTopic, rootID, t.execID)
	}
	g.setPromptBriefLocked(t.execID, t.brief)
	g.activeCards[t.execID] = ac
	g.mu.Unlock()
	return ac
}

func (g *Gateway) setPromptBriefLocked(execID, brief string) {
	if brief == "" {
		return
	}
	if g.promptBriefs == nil || len(g.promptBriefs) >= 256 {
		g.promptBriefs = map[string]string{}
	}
	g.promptBriefs[execID] = brief
}

// topicOf 返回群聊消息所在的飞书话题 ID（omt_...）；主聊天流发言（含普通引用回复）和单聊均返回空。
// 话题只决定回复落在哪里和插队判断，不划分会话。
func topicOf(ev MessageEvent) string {
	if ev.ChatType != "group" {
		return ""
	}
	return strings.TrimSpace(ev.ThreadID)
}

func (g *Gateway) refreshBotIdentity(ctx context.Context, r *botRunner, force bool) BotIdentity {
	if r == nil {
		return BotIdentity{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	r.mu.Lock()
	cur := r.ident
	// 已有完整真实身份（OpenID、AppID 与应用显示名）则无需重复请求。
	complete := cur.BotOpenID != "" && cur.BotAppID != "" && cur.BotAppName != ""
	if complete {
		r.mu.Unlock()
		return cur
	}
	if done := r.identDone; done != nil {
		r.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return cur
		}
		r.mu.Lock()
		cur = r.ident
		r.mu.Unlock()
		return cur
	}
	if !force && !r.identTriedAt.IsZero() && time.Since(r.identTriedAt) < botIdentityRetryAfter {
		r.mu.Unlock()
		return cur
	}
	bip, ok := g.client.(botIdentityProvider)
	if !ok {
		r.mu.Unlock()
		return cur
	}
	prof := r.cfg.Profile
	botName := r.cfg.Name
	done := make(chan struct{})
	r.identDone = done
	r.mu.Unlock()

	ictx, cancel := context.WithTimeout(ctx, 5*time.Second)
	id, err := bip.BotIdentity(ictx, prof)
	cancel()

	r.mu.Lock()
	if err == nil {
		if id.BotOpenID != "" {
			r.ident.BotOpenID = id.BotOpenID
		}
		if id.BotAppID != "" {
			r.ident.BotAppID = id.BotAppID
		}
		if id.BotAppName != "" {
			r.ident.BotAppName = id.BotAppName
		}
		r.identTriedAt = time.Now()
	} else if ctx.Err() == nil {
		r.identTriedAt = time.Now()
		log.Printf("lark bot %s (%s): fetch bot identity: %v", botName, prof, err)
	}
	r.identDone = nil
	close(done)
	cur = r.ident
	r.mu.Unlock()
	return cur
}

func (g *Gateway) botIdentity(ctx context.Context, botID, profile string) BotIdentity {
	g.mu.Lock()
	r := g.runners[botID]
	g.mu.Unlock()
	if r == nil {
		return BotIdentity{}
	}
	r.mu.Lock()
	sameProfile := profile == "" || r.cfg.Profile == profile
	r.mu.Unlock()
	if !sameProfile {
		return BotIdentity{}
	}
	return g.refreshBotIdentity(ctx, r, false)
}

func (g *Gateway) identityRetryWait() time.Duration {
	if g.identityRetryDelay > 0 {
		return g.identityRetryDelay
	}
	return defaultIdentityRetryWait
}

// scheduleIdentityRetry 在机器人真实身份暂时不可用且无法确定群消息是否 @ 本机器人时，
// 对该条一次性入站事件做有界延迟重判，避免因瞬时 CLI 抖动永久丢失合法 @。
func (g *Gateway) scheduleIdentityRetry(ctx context.Context, bot BotConfig, ev MessageEvent) {
	if _, ok := g.client.(botIdentityProvider); !ok {
		return
	}
	g.mu.Lock()
	r := g.runners[bot.ID]
	g.mu.Unlock()
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.cfg.Profile != bot.Profile || r.pendingIdentRetries >= maxPendingIdentityEvents {
		r.mu.Unlock()
		return
	}
	r.pendingIdentRetries++
	r.mu.Unlock()

	wait := g.identityRetryWait()
	go func() {
		defer func() {
			r.mu.Lock()
			r.pendingIdentRetries--
			r.mu.Unlock()
		}()
		for attempt := 0; attempt < maxIdentityRetryAttempts; attempt++ {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			if latest, ok := g.botByID(bot.ID); ok && (!latest.Enabled || latest.Profile != bot.Profile) {
				return
			}
			ident := g.refreshBotIdentity(ctx, r, true)
			if ctx.Err() != nil {
				return
			}
			matched, uncertain := evaluateGroupMention(bot, ident, ev)
			if matched || !uncertain {
				g.handleMessage(ctx, bot, ev, false)
				return
			}
		}
	}()
}

// evaluateGroupMention 区分「命中」「明确未命中」与「因本机身份字段缺失而暂时不确定」。
func evaluateGroupMention(bot BotConfig, ident BotIdentity, ev MessageEvent) (matched bool, uncertain bool) {
	if isMentioningBot(bot, ident, ev) {
		return true, false
	}
	if len(ev.Mentions) > 0 {
		for _, m := range ev.Mentions {
			hasID := false
			for _, mid := range []string{strings.TrimSpace(m.ID), strings.TrimSpace(m.OpenID)} {
				if mid == "" {
					continue
				}
				hasID = true
				if strings.HasPrefix(mid, "cli_") {
					if ident.BotAppID == "" {
						return false, true
					}
				} else if ident.BotOpenID == "" {
					return false, true
				}
			}
			if !hasID && ident.BotAppName == "" {
				return false, true
			}
		}
		return false, false
	}
	if hasAnyTextMention(ev.Content) && ident.BotAppName == "" {
		return false, true
	}
	return false, false
}

func isMentioningBot(bot BotConfig, ident BotIdentity, ev MessageEvent) bool {
	if len(ev.Mentions) > 0 {
		for _, m := range ev.Mentions {
			if isBotMention(bot, ident, m) {
				return true
			}
		}
		return false
	}
	// lark-cli 可能把 @ 预先渲染进 Content 而不带 Mentions 数组
	content := ev.Content
	for _, name := range []string{ident.BotAppName, bot.Name} {
		if name == "" {
			continue
		}
		if containsMentionToken(content, name) {
			return true
		}
	}
	return false
}

// isMentioningOthersOnly 判断消息是否显式 @ 了其他同事而没有 @ 本机器人（用于免 @ 群避免误抢同事对话）。
func isMentioningOthersOnly(bot BotConfig, ident BotIdentity, ev MessageEvent) bool {
	if len(ev.Mentions) > 0 {
		return !isMentioningBot(bot, ident, ev)
	}
	if hasAnyTextMention(ev.Content) && !isMentioningBot(bot, ident, ev) {
		return true
	}
	return false
}

func isMentionWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

// containsMentionToken 匹配独立的 @name / ＠name（避免 @Ops 误命中 @OpsSupport，也排除邮箱前缀）。
func containsMentionToken(content, name string) bool {
	if name == "" || content == "" {
		return false
	}
	for _, prefix := range []string{"@", "\uff20"} {
		needle := prefix + name
		off := 0
		for {
			idx := strings.Index(content[off:], needle)
			if idx < 0 {
				break
			}
			pos := off + idx
			end := pos + len(needle)
			prevOK := pos == 0 || !isMentionWordByte(content[pos-1])
			nextOK := end == len(content) || !isMentionWordByte(content[end])
			if prevOK && nextOK {
				return true
			}
			off = pos + len(prefix)
		}
	}
	return false
}

// hasAnyTextMention 判断纯文本中是否包含任意位置的 @某人 / ＠某人（排除 a@b.com 邮箱）。
func hasAnyTextMention(content string) bool {
	for i := 0; i < len(content); i++ {
		prefixLen := 0
		if content[i] == '@' {
			prefixLen = 1
		} else if strings.HasPrefix(content[i:], "\uff20") {
			prefixLen = len("\uff20")
		}
		if prefixLen == 0 {
			continue
		}
		if i > 0 && isMentionWordByte(content[i-1]) {
			continue
		}
		after := i + prefixLen
		if after < len(content) && content[after] != ' ' && content[after] != '\t' && content[after] != '\n' && content[after] != '\r' {
			return true
		}
	}
	return false
}

func isBotMention(bot BotConfig, ident BotIdentity, m MessageMention) bool {
	ids := make([]string, 0, 2)
	if id := strings.TrimSpace(m.ID); id != "" {
		ids = append(ids, id)
	}
	if oid := strings.TrimSpace(m.OpenID); oid != "" && (len(ids) == 0 || oid != ids[0]) {
		ids = append(ids, oid)
	}
	if len(ids) > 0 {
		allNamespacesKnown := true
		for _, mid := range ids {
			if (ident.BotOpenID != "" && mid == ident.BotOpenID) || (ident.BotAppID != "" && mid == ident.BotAppID) {
				return true
			}
			if strings.HasPrefix(mid, "cli_") {
				if ident.BotAppID == "" {
					allNamespacesKnown = false
				}
			} else if ident.BotOpenID == "" {
				allNamespacesKnown = false
			}
		}
		if allNamespacesKnown {
			return false
		}
	}
	if ident.BotAppName != "" && strings.EqualFold(strings.TrimSpace(m.Name), ident.BotAppName) {
		return true
	}
	if bot.Name != "" && strings.EqualFold(strings.TrimSpace(m.Name), bot.Name) {
		return true
	}
	return false
}

// stripBotMentions 仅剥离指向本机器人自身的 @mention，保留报障人或其他同事的 @ 信息及后续的 @角色名 路由。
func stripBotMentions(content string, mentions []MessageMention, bot BotConfig, ident BotIdentity) string {
	s := strings.TrimSpace(content)
	for _, m := range mentions {
		if !isBotMention(bot, ident, m) {
			continue
		}
		if m.Key != "" {
			s = strings.ReplaceAll(s, m.Key, " ")
		}
		if m.Name != "" {
			s = strings.ReplaceAll(s, "@"+m.Name, " ")
			s = strings.ReplaceAll(s, "\uff20"+m.Name, " ")
		}
	}
	for _, name := range []string{bot.Name, ident.BotAppName} {
		if name != "" {
			s = strings.ReplaceAll(s, "@"+name, " ")
			s = strings.ReplaceAll(s, "\uff20"+name, " ")
		}
	}
	return strings.TrimSpace(s)
}

func (g *Gateway) handleCommand(ctx context.Context, rawBot, bot BotConfig, noMention bool, ev MessageEvent, topic string, inThread bool, body string, isOwner bool) bool {
	fields := strings.Fields(body)
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])
	rest := strings.TrimSpace(strings.TrimPrefix(body, fields[0]))
	msgID := ev.MsgID()

	switch cmd {
	case "/help":
		canTrigger := isOwner || bot.AllowsTrigger(ev.SenderID, g.ownerOpenIDForBot(bot), ev.ChatID)
		var common []string
		common = append(common, "`/status` — "+tr("Show current binding and active round"))
		if canTrigger {
			common = append(common,
				"`/stop` — "+tr("Stop the active round"),
				"`/retry` — "+tr("Retry the last failed or stopped round"),
				"`/tasks` — "+tr("Show running background subtasks"),
				"`/queue` — "+tr("Show queued rounds"),
			)
		}
		var sections []string
		sections = append(sections, "**"+tr("Common commands")+"**\n"+strings.Join(common, "\n"))
		if isOwner {
			var admin []string
			admin = append(admin,
				"`/compact [instructions]` — "+tr("Compact the current session context"),
				"`/model [name] [effort]` — "+tr("Switch or pick the active model and effort"),
			)
			if bot.TargetBotID == "" {
				admin = append(admin, "`/agent [name]` — "+tr("Switch or pick the active Agent"))
			}
			admin = append(admin,
				"`/ws [name]` — "+tr("Switch or pick the active Workspace"),
				"`/bot [name|inherit]` — "+tr("Switch this chat to a global bot, or back to the app default"),
				"`/new` — "+tr("Start a fresh conversation"),
				"`/queue clear` — "+tr("Clear queued rounds"),
			)
			if ev.ChatType == "group" {
				admin = append(admin, "`/mention on|off|allowlist` — "+tr("Require @mention or allow direct messages in this group"))
			}
			sections = append(sections, "**"+tr("Admin commands (owner only)")+"**\n"+strings.Join(admin, "\n"))
		}
		g.replyNotice(ctx, bot, msgID, inThread, bot.Name+" — "+tr("Commands"), "blue", strings.Join(sections, "\n\n"))
		return true

	case "/compact":
		if !isOwner {
			return true
		}
		compactor, ok := g.host.(sessionCompactor)
		if !ok {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("Compact is not supported in this environment."))
			return true
		}
		binding, err := g.host.ActiveBinding(bot.ID, ev.ChatID)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No active session to compact."))
			return true
		}
		if _, active := g.host.ActiveExecutionFor(binding.DiscussionKey); active {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("Wait for the active round to finish or run `/stop` before compacting."))
			return true
		}
		if err := compactor.CompactSession(binding, rest); err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr(err.Error()))
			return true
		}
		g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", tr("Sent `/compact` to the active session."))
		return true

	case "/model":
		if !isOwner {
			return true
		}
		mc, ok := g.host.(modelController)
		if !ok {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("Model switching is not supported in this environment."))
			return true
		}
		binding, err := g.host.EnsureDiscussion(bot, ev.ChatID, ev.ChatType, bot.Name, isOwner)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
			return true
		}
		models := mc.ListAgentModels(ctx, binding.Agent)
		if rest == "" {
			var curModel, curEffort string
			if mm, mok := g.host.(interface {
				MemberModel(memberID string) (string, string, bool)
			}); mok {
				curModel, curEffort, _ = mm.MemberModel(binding.MemberID)
			}
			card := BuildModelPickerCard(bot.ID, bot.Name, ev.ChatID, binding.Agent, curModel, curEffort, models)
			_, _ = g.client.ReplyCard(ctx, bot.Profile, msgID, inThread, card)
			return true
		}
		parts := strings.Fields(rest)
		if len(parts) > 2 {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("Usage: `/model [name] [effort]` or `/model default`"))
			return true
		}
		targetModel, targetEffort, effortOnly := "", "", false
		if len(parts) == 1 {
			arg := parts[0]
			if strings.EqualFold(arg, "default") || strings.EqualFold(arg, "reset") {
				targetModel, targetEffort = "", ""
			} else if isKnownEffortToken(arg) && !matchesModelID(models, arg) {
				targetEffort = strings.ToLower(arg)
				effortOnly = true
			} else {
				targetModel = arg
			}
		} else {
			if !strings.EqualFold(parts[0], "default") && !strings.EqualFold(parts[0], "reset") {
				targetModel = parts[0]
			}
			if !strings.EqualFold(parts[1], "default") && !strings.EqualFold(parts[1], "reset") {
				targetEffort = strings.ToLower(parts[1])
			}
		}
		newModel, newEffort, serr := mc.SwitchModel(binding, targetModel, targetEffort, effortOnly)
		if serr != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", serr.Error())
			return true
		}
		disp := formatStatusModelDisplay(newModel, newEffort)
		g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", fmt.Sprintf("%s: `%s`", tr("Switched model to"), disp))
		return true

	case "/tasks":
		if !isOwner {
			if _, _, allowed := rawBot.EffectiveForSession(ev.ChatType, ev.ChatID, ev.SenderID, g.ownerOpenIDForBot(rawBot)); !allowed {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("You do not have permission to view this group's tasks."))
				return true
			}
		}
		binding, err := g.host.ActiveBinding(bot.ID, ev.ChatID)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No running background subtasks."))
			return true
		}
		tp, ok := g.host.(runningTasksProvider)
		if !ok {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No running background subtasks."))
			return true
		}
		tasks := tp.RunningTasksForDiscussion(binding.DiscussionKey)
		if len(tasks) == 0 {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No running background subtasks."))
			return true
		}
		card := BuildRunningTasksCard(bot.ID, g.cardBotName(bot), ev.ChatID, tasks)
		_, _ = g.client.ReplyCard(ctx, bot.Profile, msgID, inThread, card)
		return true

	case "/retry":
		if !isOwner {
			if _, _, allowed := rawBot.EffectiveForSession(ev.ChatType, ev.ChatID, ev.SenderID, g.ownerOpenIDForBot(rawBot)); !allowed {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("You do not have permission to retry this round."))
				return true
			}
		}
		binding, err := g.host.ActiveBinding(bot.ID, ev.ChatID)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No previous round to retry."))
			return true
		}
		if _, active := g.host.ActiveExecutionFor(binding.DiscussionKey); active {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("An active round is running; wait for it to finish or run `/stop` first."))
			return true
		}
		finder, ok := g.host.(latestExecutionFinder)
		if !ok {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No previous round to retry."))
			return true
		}
		lastID, lastState, found := finder.LatestExecutionForMember(binding.DiscussionKey, binding.MemberID)
		if !found || lastID == "" {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No previous round to retry."))
			return true
		}
		switch lastState {
		case store.ExecFailed, store.ExecInterrupted, store.ExecStopped, store.ExecCancelled:
		case store.ExecQueued, store.ExecHeld, store.ExecBlocked, store.ExecStarting, store.ExecRunning, store.ExecWaiting:
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("An active round is running; wait for it to finish or run `/stop` first."))
			return true
		default:
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("The last round already succeeded; nothing to retry."))
			return true
		}
		if qerr := g.checkExternalDMQuota(rawBot, binding.ChatType, isOwner, ev.SenderID); qerr != nil {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", qerr.Error())
			return true
		}
		var newID string
		var rerr error
		if cr, ok := g.host.(callerAwareRetrier); ok {
			newID, rerr = cr.RetryExecutionCaller(lastID, isOwner, strings.TrimSpace(ev.SenderID), "")
		} else {
			newID, rerr = g.host.RetryExecution(lastID)
		}
		if rerr != nil {
			if errors.Is(rerr, store.ErrArchived) || strings.Contains(strings.ToLower(rerr.Error()), "archived") {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("This conversation was archived by /new; send a new message instead."))
			} else if errors.Is(rerr, store.ErrRetried) {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("This execution has already been retried."))
			} else {
				g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", rerr.Error())
			}
			return true
		}
		if newID != "" {
			g.attachRetryProgressCard(ctx, rawBot, ev.ChatID, lastID, newID, msgID, msgID, topic)
		}
		return true

	case "/queue":
		sub := strings.ToLower(strings.TrimSpace(rest))
		if sub == "clear" {
			if !isOwner {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("Only the Posse owner can clear the queue."))
				return true
			}
			binding, err := g.host.ActiveBinding(bot.ID, ev.ChatID)
			if err != nil {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No queued rounds."))
				return true
			}
			qc, ok := g.host.(queueController)
			if !ok {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No queued rounds."))
				return true
			}
			n, cerr := qc.ClearQueuedExecutions(binding)
			if cerr != nil {
				g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", cerr.Error())
				return true
			}
			if n == 0 {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No queued rounds."))
				return true
			}
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", fmt.Sprintf("%s: %d", tr("Cleared queued rounds"), n))
			return true
		}
		if !isOwner {
			if _, _, allowed := rawBot.EffectiveForSession(ev.ChatType, ev.ChatID, ev.SenderID, g.ownerOpenIDForBot(rawBot)); !allowed {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("You do not have permission to view this group's queue."))
				return true
			}
		}
		binding, err := g.host.ActiveBinding(bot.ID, ev.ChatID)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No queued rounds."))
			return true
		}
		qc, ok := g.host.(queueController)
		if !ok {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No queued rounds."))
			return true
		}
		items := qc.QueuedExecutions(binding)
		if len(items) == 0 {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No queued rounds."))
			return true
		}
		const maxShown = 10
		shown := items
		if len(shown) > maxShown {
			shown = shown[:maxShown]
		}
		lines := make([]string, 0, len(shown)+1)
		g.mu.Lock()
		briefs := g.promptBriefs
		for i, q := range shown {
			wait := ""
			if !q.CreatedAt.IsZero() {
				wait = FormatDuration(time.Since(q.CreatedAt))
			}
			rawSnip := ""
			if briefs != nil {
				rawSnip = briefs[q.ID]
			}
			if rawSnip == "" {
				rawSnip = q.Snippet
			}
			snip := strings.ReplaceAll(oneLine(rawSnip, 60), "`", "'")
			parts := []string{fmt.Sprintf("%d. `%s`", i+1, q.ID)}
			if snip != "" {
				parts = append(parts, snip)
			}
			if wait != "" {
				parts = append(parts, wait)
			}
			lines = append(lines, strings.Join(parts, " · "))
		}
		g.mu.Unlock()
		if len(items) > maxShown {
			lines = append(lines, fmt.Sprintf("… (+%d)", len(items)-maxShown))
		}
		g.replyNotice(ctx, bot, msgID, inThread, bot.Name+" — "+tr("Queued rounds"), "blue", strings.Join(lines, "\n"))
		return true

	case "/agent":
		if !isOwner {
			return true
		}
		if bot.TargetBotID != "" {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "blue", tr("This chat is managed by a global bot; use `/bot <name>` to switch bots."))
			return true
		}
		binding, err := g.host.EnsureDiscussion(bot, ev.ChatID, ev.ChatType, bot.Name, isOwner)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
			return true
		}
		if rest == "" {
			card := BuildAgentPickerCard(bot.ID, bot.Name, ev.ChatID, binding.Agent, g.host.EnabledAgents())
			_, _ = g.client.ReplyCard(ctx, bot.Profile, msgID, inThread, card)
			return true
		}
		parts := strings.Fields(rest)
		model := ""
		if len(parts) > 1 {
			model = parts[1]
		}
		updated, err := g.host.SwitchAgent(binding, parts[0], model)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
			return true
		}
		g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", fmt.Sprintf("%s: `%s`", tr("Switched agent to"), updated.Agent))
		return true

	case "/ws", "/workspace":
		if !isOwner {
			return true
		}
		binding, err := g.host.EnsureDiscussion(bot, ev.ChatID, ev.ChatType, bot.Name, isOwner)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
			return true
		}
		if rest == "" {
			card := BuildWorkspacePickerCard(bot.ID, bot.Name, ev.ChatID, binding.WorkspaceID, g.host.Workspaces())
			_, _ = g.client.ReplyCard(ctx, bot.Profile, msgID, inThread, card)
			return true
		}
		updated, err := g.host.SwitchWorkspace(binding, rest)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
			return true
		}
		g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", fmt.Sprintf("%s: `%s`", tr("Switched workspace to"), g.workspaceLabel(updated.WorkspaceID)))
		return true

	case "/new":
		if !isOwner {
			return true
		}
		skey := stagedKey{
			botID:    bot.ID,
			chatID:   ev.ChatID,
			senderID: ev.SenderID,
		}
		g.cancelDebouncedForChat(bot.ID, ev.ChatID)
		if batch := g.takeStaged(ctx, skey); batch != nil {
			g.closeStagedCard(ctx, batch, "cancelled")
		}
		shared, err := g.host.ResetBinding(bot.ID, ev.ChatID)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
			return true
		}
		if shared {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", tr("This chat is bound to a shared group chat; restarted the receiving member's session (shared history kept)."))
		} else {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", tr("Started a fresh conversation; the previous discussion has been archived."))
		}
		return true

	case "/stop":
		if !isOwner {
			if _, _, allowed := rawBot.EffectiveForSession(ev.ChatType, ev.ChatID, ev.SenderID, g.ownerOpenIDForBot(rawBot)); !allowed {
				g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("You do not have permission to stop this round."))
				return true
			}
		}
		binding, err := g.host.ActiveBinding(bot.ID, ev.ChatID)
		if err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No active round to stop."))
			return true
		}
		operatorID := strings.TrimSpace(ev.SenderID)
		operatorName := g.resolveSenderName(ctx, bot, ev.ChatID, ev.ChatType, msgID, operatorID, isOwner, nil)
		var snap ExecSnap
		var ok bool
		if finder, has := g.host.(bindingActiveExecFinder); has {
			snap, ok = finder.ActiveExecutionForBinding(binding)
		} else {
			snap, ok = g.host.ActiveExecutionFor(binding.DiscussionKey)
		}
		if !ok {
			if st, canStop := g.host.(runningTaskStopper); canStop {
				n, serr := st.StopRunningTasksForBinding(binding, operatorID, operatorName)
				if serr != nil {
					g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", serr.Error())
					return true
				}
				if n > 0 {
					log.Printf("lark bot %s: /stop cancelled %d background subtask(s) by operator=%s name=%q chat=%s", bot.Name, n, operatorID, operatorName, ev.ChatID)
					g.replyNotice(ctx, bot, msgID, inThread, g.cardBotName(bot), "grey", fmt.Sprintf("%s (%d).", tr("Stopped running background subtasks"), n))
					return true
				}
			}
			g.replyNotice(ctx, bot, msgID, inThread, g.cardBotName(bot), "grey", tr("No active round to stop."))
			return true
		}
		var stopErr error
		if as, has := g.host.(actorAwareExecutionStopper); has {
			stopErr = as.StopExecutionBy(snap.ID, operatorID, operatorName)
		} else {
			stopErr = g.host.StopExecution(snap.ID)
		}
		if stopErr != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", stopErr.Error())
			return true
		}
		log.Printf("lark bot %s: /stop stopped execution %s by operator=%s name=%q chat=%s", bot.Name, snap.ID, operatorID, operatorName, ev.ChatID)
		g.replyNotice(ctx, bot, msgID, inThread, g.cardBotName(bot), "grey", tr("Stopped."))
		return true

	case "/mention":
		if !isOwner {
			return true
		}
		if ev.ChatType != "group" {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("This command only applies to group chats."))
			return true
		}
		curMentionLabel := formatMentionMode(ev.ChatType, bot.EffectiveNoMentionPolicy())
		arg := strings.ToLower(strings.TrimSpace(rest))
		if arg == "" {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey",
				fmt.Sprintf("**%s**: `%s`\n%s", tr("Current mode"), curMentionLabel, tr("Usage: `/mention on`, `/mention off`, or `/mention allowlist`")))
			return true
		}
		if arg != "on" && arg != "off" && arg != "allowlist" {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("Usage: `/mention on`, `/mention off`, or `/mention allowlist`"))
			return true
		}
		updater, ok := g.host.(chatOverrideUpdater)
		if !ok {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", tr("Group overrides are not supported."))
			return true
		}
		hasAllowlist := len(bot.NoMentionAllowlist) > 0
		if ov, ok := rawBot.ChatOverrideOf(ev.ChatID); ok && len(ov.NoMentionAllowlist) > 0 {
			hasAllowlist = true
		}
		if arg == "allowlist" && !hasAllowlist {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("No no-mention allowlist configured for this group; add entries in Posse first."))
			return true
		}
		if _, err := updater.MutateChatOverride(rawBot.ID, ev.ChatID, func(c *ChatOverride) {
			switch arg {
			case "off":
				c.NoMention = true
				c.NoMentionPolicy = NoMentionAll
			case "allowlist":
				c.NoMention = true
				c.NoMentionPolicy = NoMentionAllowlist
			default:
				c.NoMention = false
				c.NoMentionPolicy = NoMentionOff
			}
		}); err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
			return true
		}
		switch arg {
		case "off":
			msg := tr("Direct mode enabled for this group (no @mention needed).")
			if hasAllowlist {
				msg += "\n" + tr("Tip: this group has a no-mention allowlist; run `/mention allowlist` to switch back.")
			}
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", msg)
		case "allowlist":
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", tr("Allowlist mode enabled (only owner and allowlisted senders skip @mention)."))
		default:
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", tr("This group now requires @mention to trigger."))
		}
		return true

	case "/bot":
		if !isOwner {
			return true
		}
		updater, ok := g.host.(chatOverrideUpdater)
		bots, bok := g.host.(botDirectory)
		if !ok || !bok {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", tr("Group overrides are not supported."))
			return true
		}
		if rest == "" {
			if lp, lok := g.host.(botListProvider); lok {
				refs := lp.BotRefs()
				if len(refs) > 0 {
					curBotID := ""
					if ov, ovOK := rawBot.ChatOverrideOf(ev.ChatID); ovOK {
						curBotID = ov.TargetBotID
					}
					card := BuildBotPickerCard(rawBot.ID, bot.Name, ev.ChatID, curBotID, rawBot.TargetBotID, refs)
					_, _ = g.client.ReplyCard(ctx, bot.Profile, msgID, inThread, card)
					return true
				}
			}
			names := bots.BotNames()
			list := tr("No global bots yet; create one in Posse first.")
			if len(names) > 0 {
				list = "`" + strings.Join(names, "`, `") + "`"
			}
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "grey", tr("Usage: `/bot <bot name>` or `/bot inherit`")+"\n\n"+list)
			return true
		}
		botID, botName := "", ""
		if !strings.EqualFold(rest, "inherit") {
			id, name, err := bots.ResolveBot(rest)
			if err != nil {
				g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
				return true
			}
			botID, botName = id, name
		}
		if _, err := updater.MutateChatOverride(rawBot.ID, ev.ChatID, func(c *ChatOverride) {
			c.TargetBotID = botID
		}); err != nil {
			g.replyNotice(ctx, bot, msgID, inThread, tr("Error"), "red", err.Error())
			return true
		}
		if botID == "" {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", tr("This chat now uses the app's default bot; takes effect on next message."))
		} else {
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name, "green", fmt.Sprintf("%s: `%s`", tr("Switched bot to"), botName))
		}
		return true

	case "/status":
		mentionPolicy := bot.EffectiveNoMentionPolicy()
		if ev.ChatType == "group" && mentionPolicy == NoMentionOff && noMention {
			mentionPolicy = NoMentionAll
		}
		mentionMode := formatMentionMode(ev.ChatType, mentionPolicy)
		botState := tr("Inherited")
		if bot.TargetBotID != "" {
			botState = bot.TargetBotID
			if bots, ok := g.host.(botDirectory); ok {
				if _, bname, berr := bots.ResolveBot(bot.TargetBotID); berr == nil && bname != "" {
					botState = bname
				}
			}
		}
		binding, err := g.host.ActiveBinding(bot.ID, ev.ChatID)
		if err != nil {
			modelDisplay := formatStatusModelDisplay(bot.Model, bot.Effort)
			lines := []string{
				fmt.Sprintf("**%s**: `%s`", tr("Chat ID"), ev.ChatID),
				fmt.Sprintf("**%s**: `%s`", tr("Agent"), bot.Agent),
				fmt.Sprintf("**%s**: `%s`", tr("Model"), modelDisplay),
			}
			if isOwner {
				lines = append(lines, fmt.Sprintf("**%s**: `%s`", tr("Workspace"), g.workspaceLabel(bot.WorkspaceID)))
			}
			lines = append(lines, fmt.Sprintf("**%s**: `%s`", tr("Permission"), bot.PermissionMode))
			if ev.ChatType == "group" {
				lines = append(lines,
					fmt.Sprintf("**%s**: `%s`", tr("Mention"), mentionMode),
					fmt.Sprintf("**%s**: `%s`", tr("Bot"), botState),
				)
			}
			g.replyNotice(ctx, bot, msgID, inThread, bot.Name+" — "+tr("Status"), "blue", strings.Join(lines, "\n"))
			return true
		}
		var mModel, mEffort string
		memberFound := false
		if mm, ok := g.host.(interface {
			MemberModel(memberID string) (string, string, bool)
		}); ok {
			mModel, mEffort, memberFound = mm.MemberModel(binding.MemberID)
		}
		if !memberFound && binding.Agent == bot.Agent {
			mModel, mEffort = bot.Model, bot.Effort
		}
		modelDisplay := formatStatusModelDisplay(mModel, mEffort)
		lines := []string{
			fmt.Sprintf("**%s**: `%s`", tr("Chat ID"), ev.ChatID),
			fmt.Sprintf("**%s**: `%s`", tr("Agent"), binding.Agent),
			fmt.Sprintf("**%s**: `%s`", tr("Model"), modelDisplay),
		}
		if isOwner {
			lines = append(lines, fmt.Sprintf("**%s**: `%s`", tr("Workspace"), g.workspaceLabel(binding.WorkspaceID)))
		}
		lines = append(lines, fmt.Sprintf("**%s**: `%s`", tr("Permission"), binding.PermissionMode))
		if isOwner {
			lines = append(lines, fmt.Sprintf("**%s**: `%s`", tr("Discussion"), binding.DiscussionKey))
		}
		if ev.ChatType == "group" {
			lines = append(lines,
				fmt.Sprintf("**%s**: `%s`", tr("Mention"), mentionMode),
				fmt.Sprintf("**%s**: `%s`", tr("Bot"), botState),
			)
		}
		if snap, ok := g.host.ActiveExecutionFor(binding.DiscussionKey); ok {
			lines = append(lines, fmt.Sprintf("**%s**: `%s`", tr("Active round"), snap.State))
		}
		if ep, ok := g.host.(statusExtrasProvider); ok {
			extras := ep.StatusExtras(binding)
			if extras.ContextPct != nil {
				pct := *extras.ContextPct
				if pct < 0 {
					pct = 0
				} else if pct > 100 {
					pct = 100
				}
				lines = append(lines, fmt.Sprintf("**%s**: `%d%%`", tr("Context"), pct))
			}
			if extras.QueuedCount > 0 {
				lines = append(lines, fmt.Sprintf("**%s**: `%d %s`", tr("Queue"), extras.QueuedCount, tr("queued")))
			}
			if extras.RunningTasks > 0 {
				lines = append(lines, fmt.Sprintf("**%s**: `%d %s`", tr("Subtasks"), extras.RunningTasks, tr("running")))
			}
		}
		g.replyNotice(ctx, bot, msgID, inThread, bot.Name+" — "+tr("Status"), "blue", strings.Join(lines, "\n"))
		return true
	}
	return false
}

func formatStatusModelDisplay(model, effort string) string {
	model = strings.TrimSpace(model)
	effort = strings.TrimSpace(effort)
	if model == "" && effort == "" {
		return tr("Agent default")
	}
	if model == "" {
		return fmt.Sprintf("%s (%s)", tr("Agent default"), effort)
	}
	return FormatModelLabel("", model, effort)
}

func formatMentionMode(chatType, policy string) string {
	if chatType != "group" {
		return tr("Direct (no @)")
	}
	switch policy {
	case NoMentionAll:
		return tr("Direct (no @)")
	case NoMentionAllowlist:
		return tr("Allowlist (no @)")
	default:
		return tr("Required")
	}
}

func isKnownEffortToken(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra":
		return true
	}
	return false
}

func matchesModelID(models []ModelRef, token string) bool {
	for _, m := range models {
		if strings.EqualFold(m.ID, token) || strings.EqualFold(m.Label, token) {
			return true
		}
	}
	return false
}

func (g *Gateway) handleCardActionRaw(bot BotConfig, raw []byte) {
	var ev CardActionEvent
	if err := json.Unmarshal(raw, &ev); err != nil {
		return
	}
	g.HandleCardAction(context.Background(), bot, ev)
}

// HandleCardAction 处理飞书卡片按钮与表单回调（单测可直接调用）。
func (g *Gateway) HandleCardAction(ctx context.Context, bot BotConfig, ev CardActionEvent) {
	bot = NormalizeBot(bot)
	if ev.EventID != "" {
		if ok, err := g.host.MarkEvent(bot.ID, "card:"+ev.EventID); err != nil || !ok {
			return
		}
	}
	var val map[string]string
	if ev.ActionValue != "" {
		_ = json.Unmarshal([]byte(ev.ActionValue), &val)
	}
	action := val["action"]
	// 表单提交：从 form_value 里读勾选项（choice_i）与附言（answer_text），通过 card_msg_id 反查对应的 questionId
	if action == "" && ev.FormValue != "" {
		if card, err := g.host.CardByMessageID(ev.MessageID); err == nil && card.Kind == "question" {
			if ans, ok := g.buildFormAnswer(card.RefID, ev.FormValue); ok {
				action = "answer_form"
				val = map[string]string{
					"questionId": card.RefID,
					"choice":     ans,
				}
			}
		}
	}
	owner := g.ownerOpenIDForBot(bot)
	isOwner := owner != "" && ev.OperatorID == owner

	switch action {
	case "perm_allow", "perm_allow_session", "perm_allow_round", "perm_deny":
		// 硬安全边界：审批按钮强制仅限本机主人点击
		if !isOwner {
			return
		}
		behavior := "allow"
		switch action {
		case "perm_allow_session":
			behavior = "allow_session"
		case "perm_allow_round":
			behavior = "allow_round"
		case "perm_deny":
			behavior = "deny"
		}
		permID := strings.TrimSpace(val["permId"])
		if permID == "" {
			return
		}
		g.mu.Lock()
		if ap, exists := g.activePerms[permID]; exists {
			ap.decidedBy = strings.TrimSpace(ev.OperatorID)
		}
		g.mu.Unlock()
		if !g.host.DecidePermission(permID, behavior, "feishu") {
			// 审批已过期、已取消或在桌面/手机端抢先处理：查询权威终态并原地收拢卡片，杜绝残留死按钮。
			resBehavior, resSource := "deny", "timeout"
			found := false
			if lookup, ok := g.host.(permissionStatusLookup); ok {
				if b, s, ok := lookup.PermissionStatus(permID); ok {
					resBehavior, resSource, found = b, s, true
				}
			}
			// 内存缓存未命中（重启或环形缓冲淘汰）时回退读取持久化的卡片终态。
			if !found {
				if stored, serr := g.host.GetCard("perm", permID); serr == nil && stored.Status != "" && stored.Status != "waiting" {
					resBehavior = stored.Status
					resSource = stored.ActedAction
				}
			}
			g.closeStalePermissionCard(ctx, bot, ev.ChatID, ev.MessageID, permID, resBehavior, resSource, strings.TrimSpace(ev.OperatorID))
		}

	case "exec_stop":
		if !g.canControlExec(bot, val["execId"], ev.ChatID, ev.OperatorID, owner, isOwner) {
			if ev.MessageID != "" {
				g.replyNotice(ctx, bot, ev.MessageID, false, g.cardBotName(bot), "grey", tr("You do not have permission to stop this round."))
			}
			return
		}
		opID := strings.TrimSpace(ev.OperatorID)
		opName := g.resolveSenderName(ctx, bot, ev.ChatID, g.chatTypeFor(bot.ID, ev.ChatID, ""), "", opID, isOwner, nil)
		if as, has := g.host.(actorAwareExecutionStopper); has {
			_ = as.StopExecutionBy(val["execId"], opID, opName)
		} else {
			_ = g.host.StopExecution(val["execId"])
		}
		log.Printf("lark bot %s: exec %s stopped by operator=%s name=%q chat=%s", bot.Name, val["execId"], opID, opName, ev.ChatID)

	case "exec_interrupt_prev":
		if !g.canControlExec(bot, val["execId"], ev.ChatID, ev.OperatorID, owner, isOwner) {
			if ev.MessageID != "" {
				g.replyNotice(ctx, bot, ev.MessageID, false, g.cardBotName(bot), "grey", tr("You do not have permission to stop this round."))
			}
			return
		}
		snap, ok := g.host.ExecutionSnapshot(val["execId"])
		if !ok || snap.State != "queued" || snap.Discussion == "" {
			return
		}
		wantPrev := strings.TrimSpace(val["prevExecId"])
		if prev, ok := g.host.ActiveExecutionFor(snap.Discussion); ok && prev.ID != "" && prev.ID != snap.ID {
			if wantPrev != "" && prev.ID != wantPrev {
				return
			}
			opID := strings.TrimSpace(ev.OperatorID)
			opName := g.resolveSenderName(ctx, bot, ev.ChatID, g.chatTypeFor(bot.ID, ev.ChatID, ""), "", opID, isOwner, nil)
			if as, has := g.host.(actorAwareExecutionStopper); has {
				_ = as.InterruptExecutionBy(prev.ID, opID, opName)
			} else if intr, ok := g.host.(executionInterrupter); ok {
				_ = intr.InterruptExecution(prev.ID)
			} else {
				_ = g.host.StopExecution(prev.ID)
			}
			log.Printf("lark bot %s: exec %s interrupted by operator=%s name=%q chat=%s", bot.Name, prev.ID, opID, opName, ev.ChatID)
		}

	case "exec_retry":
		if !g.canControlExec(bot, val["execId"], ev.ChatID, ev.OperatorID, owner, isOwner) {
			if ev.MessageID != "" {
				g.replyNotice(ctx, bot, ev.MessageID, false, bot.Name, "grey", tr("You do not have permission to retry this round."))
			}
			return
		}
		if snap, ok := g.host.ExecutionSnapshot(val["execId"]); ok && snap.Discussion != "" {
			if b, berr := g.host.BindingByDiscussion(snap.Discussion); berr == nil {
				if qerr := g.checkExternalDMQuota(bot, b.ChatType, isOwner, ev.OperatorID); qerr != nil {
					if ev.MessageID != "" {
						g.replyNotice(ctx, bot, ev.MessageID, false, bot.Name, "grey", qerr.Error())
					}
					return
				}
			}
		}
		origReplyTo, topic := "", ""
		if prevCard, err := g.host.GetCard("exec", val["execId"]); err == nil {
			origReplyTo = prevCard.ReplyTo
			topic = prevCard.ThreadID
		}
		if origReplyTo == "" || topic == "" {
			if prevCard, err := g.host.GetCard("result", val["execId"]); err == nil {
				if origReplyTo == "" {
					origReplyTo = prevCard.ReplyTo
				}
				if topic == "" {
					topic = prevCard.ThreadID
				}
			}
		}
		var newID string
		var rerr error
		if cr, ok := g.host.(callerAwareRetrier); ok {
			newID, rerr = cr.RetryExecutionCaller(val["execId"], isOwner, strings.TrimSpace(ev.OperatorID), "")
		} else {
			newID, rerr = g.host.RetryExecution(val["execId"])
		}
		if rerr != nil {
			if errors.Is(rerr, store.ErrArchived) || strings.Contains(strings.ToLower(rerr.Error()), "archived") {
				if ev.MessageID != "" {
					g.replyNotice(ctx, bot, ev.MessageID, false, bot.Name, "grey", tr("This conversation was archived by /new; send a new message instead."))
				}
			} else if errors.Is(rerr, store.ErrRetried) && ev.MessageID != "" {
				g.replyNotice(ctx, bot, ev.MessageID, false, bot.Name, "grey", tr("This execution has already been retried."))
			}
		} else if newID != "" && ev.MessageID != "" {
			g.attachRetryProgressCard(ctx, bot, ev.ChatID, val["execId"], newID, ev.MessageID, origReplyTo, topic)
		}

	case "result_action":
		g.handleResultAction(ctx, bot, ev, val, owner, isOwner)

	case "task_stop":
		g.handleOriginTaskStop(ctx, bot, ev, val, owner, isOwner)

	case "task_retry":
		g.handleOriginTaskRetry(ctx, bot, ev, val, owner, isOwner)

	case "answer_choice", "answer_form":
		qid := val["questionId"]
		ans := strings.TrimSpace(val["choice"])
		if qid == "" || ans == "" {
			return
		}
		chatID := ev.ChatID
		g.mu.Lock()
		if qm, ok := g.qCards[qid]; ok && qm.chatID != "" {
			chatID = qm.chatID
		}
		g.mu.Unlock()
		if chatID == "" {
			if card, err := g.host.GetCard("question", qid); err == nil && card.ChatID != "" {
				chatID = card.ChatID
			}
		}
		if _, _, allowed := bot.EffectiveForSession(g.chatTypeFor(bot.ID, chatID, ""), chatID, ev.OperatorID, owner); !allowed {
			return
		}
		if err := g.host.AnswerQuestion(qid, ans); err == nil {
			g.OnQuestionAnswered(qid, ans)
		} else if snap, ok := g.host.QuestionSnapshot(qid); ok && strings.TrimSpace(snap.Answer) != "" {
			// 问题已在其他端回答或早先答过但卡片未收拢时，补刷为已答态
			g.OnQuestionAnswered(qid, snap.Answer)
		}

	case "switch_agent":
		if !isOwner {
			return
		}
		chatID := val["chatId"]
		effBot, _ := bot.EffectiveForChat(chatID)
		binding, err := g.host.ActiveBinding(bot.ID, chatID)
		if err != nil {
			if ev.MessageID != "" {
				card := BuildNoticeCard(effBot.Name, "grey", tr("This picker has expired; run the command again."))
				_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
			}
			return
		}
		if updated, err := g.host.SwitchAgent(binding, val["agent"], ""); err == nil && ev.MessageID != "" {
			card := BuildNoticeCard(effBot.Name, "green", fmt.Sprintf("%s: `%s`", tr("Switched agent to"), updated.Agent))
			_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
		}

	case "switch_ws":
		if !isOwner {
			return
		}
		chatID := val["chatId"]
		effBot, _ := bot.EffectiveForChat(chatID)
		binding, err := g.host.ActiveBinding(bot.ID, chatID)
		if err != nil {
			if ev.MessageID != "" {
				card := BuildNoticeCard(effBot.Name, "grey", tr("This picker has expired; run the command again."))
				_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
			}
			return
		}
		if updated, err := g.host.SwitchWorkspace(binding, val["workspaceId"]); err == nil && ev.MessageID != "" {
			card := BuildNoticeCard(effBot.Name, "green", fmt.Sprintf("%s: `%s`", tr("Switched workspace to"), g.workspaceLabel(updated.WorkspaceID)))
			_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
		}

	case "switch_bot":
		if !isOwner {
			return
		}
		chatID := val["chatId"]
		effBot, _ := bot.EffectiveForChat(chatID)
		updater, ok := g.host.(chatOverrideUpdater)
		if !ok {
			if ev.MessageID != "" {
				card := BuildNoticeCard(tr("Error"), "red", tr("Group overrides are not supported."))
				_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
			}
			return
		}
		targetBotID := strings.TrimSpace(val["targetBotId"])
		targetName := ""
		if targetBotID != "" {
			if bots, bok := g.host.(botDirectory); bok {
				id, name, rerr := bots.ResolveBot(targetBotID)
				if rerr != nil {
					if ev.MessageID != "" {
						card := BuildNoticeCard(tr("Error"), "red", rerr.Error())
						_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
					}
					return
				}
				targetBotID, targetName = id, name
			}
		}
		if _, err := updater.MutateChatOverride(bot.ID, chatID, func(c *ChatOverride) {
			c.TargetBotID = targetBotID
		}); err != nil {
			if ev.MessageID != "" {
				card := BuildNoticeCard(tr("Error"), "red", err.Error())
				_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
			}
			return
		}
		if ev.MessageID != "" {
			msg := tr("This chat now uses the app's default bot; takes effect on next message.")
			if targetBotID != "" {
				if targetName == "" {
					targetName = targetBotID
				}
				msg = fmt.Sprintf("%s: `%s`", tr("Switched bot to"), targetName)
			}
			card := BuildNoticeCard(effBot.Name, "green", msg)
			_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
		}

	case "switch_model", "switch_effort":
		if !isOwner {
			return
		}
		chatID := val["chatId"]
		effBot, _ := bot.EffectiveForChat(chatID)
		mc, ok := g.host.(modelController)
		if !ok {
			return
		}
		binding, err := g.host.ActiveBinding(bot.ID, chatID)
		if err != nil {
			if ev.MessageID != "" {
				card := BuildNoticeCard(effBot.Name, "grey", tr("This picker has expired; run the command again."))
				_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
			}
			return
		}
		effortOnly := action == "switch_effort"
		newModel, newEffort, serr := mc.SwitchModel(binding, val["model"], val["effort"], effortOnly)
		if ev.MessageID != "" {
			if serr != nil {
				card := BuildNoticeCard(tr("Error"), "red", serr.Error())
				_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
			} else {
				card := BuildNoticeCard(effBot.Name, "green", fmt.Sprintf("%s: `%s`", tr("Switched model to"), formatStatusModelDisplay(newModel, newEffort)))
				_ = g.client.PatchCard(ctx, effBot.Profile, ev.MessageID, card)
			}
		}

	case "staged_send":
		batch, denied := g.findAndRemoveStaged(bot.ID, val["batchId"], ev.OperatorID, isOwner)
		if denied {
			return
		}
		if batch == nil {
			if ev.MessageID != "" {
				card := BuildStagedAttachmentsClosedCard(bot.Name, "expired", 0)
				_ = g.client.PatchCard(ctx, bot.Profile, ev.MessageID, card)
			}
			return
		}
		// 消费前按服务端最新机器人与会话配置严格复查：p2p 走 EffectiveForP2P，群聊走 EffectiveForChat
		latestBot, ok := g.botByID(bot.ID)
		if !ok || !latestBot.Enabled {
			g.closeStagedCardWithFallback(ctx, batch, "cancelled", ev.MessageID)
			return
		}
		effBot, noMention, opAllowed := latestBot.EffectiveForSession(batch.chatType, batch.chatID, ev.OperatorID, owner)
		senderAllowed := true
		if batch.senderID != "" {
			var senderEff BotConfig
			senderEff, _, senderAllowed = latestBot.EffectiveForSession(batch.chatType, batch.chatID, batch.senderID, owner)
			if strings.EqualFold(batch.chatType, "p2p") {
				effBot = senderEff
			}
		}
		if !opAllowed || !senderAllowed || (batch.chatType == "group" && !noMention) {
			g.closeStagedCardWithFallback(ctx, batch, "cancelled", ev.MessageID)
			return
		}
		g.submitStagedBatch(ctx, effBot, batch, ev.MessageID)

	case "setup_test_verify":
		if !isOwner {
			return
		}
		g.markTestCardVerified(bot.ID)
		if ev.MessageID != "" {
			_ = g.client.PatchCard(ctx, bot.Profile, ev.MessageID, BuildTestVerifyCard(bot.ID, bot.Name, true))
		}
		return

	case "staged_cancel":
		batch, denied := g.findAndRemoveStaged(bot.ID, val["batchId"], ev.OperatorID, isOwner)
		if denied {
			return
		}
		if batch == nil {
			if ev.MessageID != "" {
				card := BuildStagedAttachmentsClosedCard(bot.Name, "cancelled", 0)
				_ = g.client.PatchCard(ctx, bot.Profile, ev.MessageID, card)
			}
			return
		}
		if _, _, allowed := bot.EffectiveForSession(batch.chatType, batch.chatID, ev.OperatorID, owner); !allowed {
			return
		}
		g.closeStagedCardWithFallback(ctx, batch, "cancelled", ev.MessageID)
	}
}

// attachRetryProgressCard 为重试产生的新轮次挂上独立进度卡（保留原失败结果卡不覆盖），供 `exec_retry` 按钮与 `/retry` 共用。
func (g *Gateway) attachRetryProgressCard(ctx context.Context, bot BotConfig, chatID, origExecID, newID, fallbackReplyTo, origReplyTo, topic string) {
	snap, ok := g.host.ExecutionSnapshot(newID)
	if !ok {
		return
	}
	effBot, _ := bot.EffectiveForChat(chatID)
	isGroup := true
	if binding, berr := g.host.BindingByDiscussion(snap.Discussion); berr == nil {
		isGroup = binding.ChatType == "group"
		effBot, _ = bot.EffectiveForChat(binding.ChatID)
	}
	inThread := isGroup && topic != ""
	if !inThread {
		topic = ""
	}
	prevExecID := g.queuedBehindExecID(snap.Discussion, newID)
	agentLabel := FormatModelLabel(snap.Agent, snap.Model, snap.Effort)
	retryName := execCardTitle(g.cardBotName(effBot), snap)
	wsLabel := snap.Workspace
	if snap.IsExternal {
		wsLabel = ""
	}
	cardJSON := BuildProgressCardWithOptions(effBot.ID, retryName, agentLabel, wsLabel, newID, tr("Queued"), "0s", "", "", "", "", 0, prevExecID, ProgressCardOptions{MaskSensitive: snap.IsExternal})
	var cardMsgID string
	var sendErr error
	replyTarget := origReplyTo
	if replyTarget == "" {
		replyTarget = fallbackReplyTo
	}
	if replyTarget != "" {
		cardMsgID, sendErr = g.client.ReplyCard(ctx, effBot.Profile, replyTarget, inThread, cardJSON)
	}
	if sendErr != nil || cardMsgID == "" {
		cardMsgID, sendErr = g.client.SendCard(ctx, effBot.Profile, chatID, cardJSON)
		if sendErr == nil && cardMsgID != "" {
			inThread = false
			topic = ""
		}
	}
	if sendErr != nil || cardMsgID == "" {
		log.Printf("lark bot %s: send retry progress card: %v", effBot.Name, sendErr)
		return
	}
	rootID := ""
	if inThread {
		rootID = replyTarget
	}
	g.markChatInterleaved(chatID, topic, rootID, newID)
	_ = g.host.SaveCard(store.LarkCard{
		Kind: "exec", RefID: newID, BotID: bot.ID, ChatID: chatID,
		ReplyTo: origReplyTo, ThreadID: topic, CardMsgID: cardMsgID, DiscussionKey: snap.Discussion, Status: "active",
	})
	g.mu.Lock()
	retryBrief := ""
	if g.promptBriefs != nil {
		retryBrief = g.promptBriefs[origExecID]
		if retryBrief != "" {
			g.promptBriefs[newID] = retryBrief
		}
	}
	g.activeCards[newID] = &activeCard{
		botID: bot.ID, profile: effBot.Profile, botName: retryName,
		execID: newID, chatID: chatID, topic: topic, rootID: rootID,
		replyTo: origReplyTo, inThread: inThread, cardMsgID: cardMsgID,
		promptBrief: retryBrief, lastJSON: cardJSON,
	}
	g.mu.Unlock()
}

const maxCachedResultBodies = 256

func (g *Gateway) cacheResultBody(execID, body string) {
	if execID == "" || body == "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.resultBodies == nil {
		g.resultBodies = map[string]string{}
	}
	if len(g.resultBodies) >= maxCachedResultBodies {
		clear(g.resultBodies)
	}
	g.resultBodies[execID] = body
}

func (g *Gateway) lockResultAction(execID string) func() {
	g.mu.Lock()
	if g.resultActionLocks == nil {
		g.resultActionLocks = map[string]*resultActionLock{}
	}
	lk := g.resultActionLocks[execID]
	if lk == nil {
		lk = &resultActionLock{}
		g.resultActionLocks[execID] = lk
	}
	lk.refs++
	g.mu.Unlock()
	lk.mu.Lock()
	return func() {
		lk.mu.Unlock()
		g.mu.Lock()
		lk.refs--
		if lk.refs == 0 && g.resultActionLocks[execID] == lk {
			delete(g.resultActionLocks, execID)
		}
		g.mu.Unlock()
	}
}

// canControlExec 校验当前飞书操作者是否有权对指定执行轮次执行停止或重试：
// 主人始终放行；非主人需确认该卡片属于目标群聊且操作者具备该群的触发权限（防止跨群转发卡片越权）。
func (g *Gateway) canControlExec(bot BotConfig, execID, evChatID, operatorID, owner string, isOwner bool) bool {
	if isOwner {
		return true
	}
	execID = strings.TrimSpace(execID)
	if execID == "" || strings.TrimSpace(operatorID) == "" {
		return false
	}
	if latest, ok := g.botByID(bot.ID); ok {
		if !latest.Enabled || latest.Profile != bot.Profile {
			return false
		}
		bot = latest
	}
	chatID := ""
	if card, err := g.host.GetCard("exec", execID); err == nil {
		if card.BotID != "" && card.BotID != bot.ID {
			return false
		}
		if evChatID != "" && card.ChatID != "" && evChatID != card.ChatID {
			return false
		}
		chatID = card.ChatID
	} else if card, err := g.host.GetCard("result", execID); err == nil {
		if card.BotID != "" && card.BotID != bot.ID {
			return false
		}
		if evChatID != "" && card.ChatID != "" && evChatID != card.ChatID {
			return false
		}
		chatID = card.ChatID
	}
	if chatID == "" {
		if snap, ok := g.host.ExecutionSnapshot(execID); ok && snap.Discussion != "" {
			if b, berr := g.host.BindingByDiscussion(snap.Discussion); berr == nil {
				if evChatID != "" && b.ChatID != "" && evChatID != b.ChatID {
					return false
				}
				chatID = b.ChatID
			}
		}
	}
	if chatID == "" {
		chatID = strings.TrimSpace(evChatID)
	}
	if chatID == "" {
		return false
	}
	chatType := g.chatTypeFor(bot.ID, chatID, "")
	if chatType == "task" {
		allowed, _ := bot.AllowsTaskUser(operatorID, owner)
		if !allowed {
			return false
		}
		if guid, ok := ParseTaskChatID(chatID); ok {
			if ts, has := g.taskRunStore(); has {
				if run, rerr := ts.GetTaskRun(bot.ID, guid); rerr == nil && run.CreatorOpenID != "" {
					return run.CreatorOpenID == strings.TrimSpace(operatorID)
				}
			}
		}
		return false
	}
	_, _, allowed := bot.EffectiveForSession(chatType, chatID, operatorID, owner)
	return allowed
}

// canControlTask 校验当前飞书操作者是否有权对指定托管子任务执行停止或重试：
// 主人放行（仍需 botId 一致）；非主人必须具备原始回调 evChatID，且强制校验卡片消息坐标与归属会话一致，防止转发卡片跨群越权。
func (g *Gateway) canControlTask(bot BotConfig, taskID, execID, evChatID, evMsgID string, fromTasks bool, operatorID, owner string, isOwner bool) bool {
	taskID = strings.TrimSpace(taskID)
	execID = strings.TrimSpace(execID)
	evChatID = strings.TrimSpace(evChatID)
	evMsgID = strings.TrimSpace(evMsgID)
	if taskID == "" {
		return false
	}
	if isOwner {
		return true
	}
	if strings.TrimSpace(operatorID) == "" || evChatID == "" {
		return false
	}
	if latest, ok := g.botByID(bot.ID); ok {
		if !latest.Enabled || latest.Profile != bot.Profile {
			return false
		}
		bot = latest
	}
	chatID := ""
	if execID != "" && !fromTasks {
		card, err := g.host.GetCard("result", execID)
		if err != nil {
			card, err = g.host.GetCard("exec", execID)
		}
		if err != nil {
			return false
		}
		if card.BotID != "" && card.BotID != bot.ID {
			return false
		}
		if card.ChatID != "" && evChatID != card.ChatID {
			return false
		}
		// 受理卡按钮必须由原卡片消息触发，拦截合并转发副本的跨会话回调
		if card.CardMsgID != "" && (evMsgID == "" || evMsgID != card.CardMsgID) {
			return false
		}
		chatID = card.ChatID
	}
	if tc, ok := g.host.(originTaskController); ok {
		if ref, found := tc.OriginTaskByID(taskID); found && ref.DiscussionKey != "" {
			// 优先按当前会话 (bot.ID, evChatID) 核验活跃绑定是否指向同一讨论，兼容单聊/群聊共享讨论
			if b, berr := g.host.ActiveBinding(bot.ID, evChatID); berr == nil && b.DiscussionKey == ref.DiscussionKey {
				if chatID == "" {
					chatID = b.ChatID
				}
			} else if b, berr := g.host.BindingByDiscussion(ref.DiscussionKey); berr == nil {
				if b.BotID != "" && b.BotID != bot.ID {
					return false
				}
				if b.ChatID != "" && evChatID != b.ChatID {
					return false
				}
				if chatID == "" {
					chatID = b.ChatID
				}
			} else {
				return false
			}
		}
	}
	if chatID == "" {
		chatID = evChatID
	}
	_, _, allowed := bot.EffectiveForSession(g.chatTypeFor(bot.ID, chatID, ""), chatID, operatorID, owner)
	return allowed
}

func (g *Gateway) resolveOriginTaskBinding(botID, chatID, execID, taskID string) (store.LarkBinding, OriginTaskRef, bool) {
	var ref OriginTaskRef
	if tc, ok := g.host.(originTaskController); ok && taskID != "" {
		if r, found := tc.OriginTaskByID(taskID); found {
			ref = r
		}
	}
	// 优先采用当前触发会话的活跃绑定，避免共享讨论场景下 BindingByDiscussion 拿到单聊绑定覆盖群聊 /tasks 卡片
	if chatID != "" {
		if b, err := g.host.ActiveBinding(botID, chatID); err == nil {
			if ref.DiscussionKey == "" || b.DiscussionKey == ref.DiscussionKey {
				return b, ref, true
			}
		}
	}
	if ref.DiscussionKey != "" {
		if b, err := g.host.BindingByDiscussion(ref.DiscussionKey); err == nil {
			return b, ref, true
		}
	}
	if execID != "" {
		if card, err := g.host.GetCard("result", execID); err == nil && card.DiscussionKey != "" {
			if b, berr := g.host.BindingByDiscussion(card.DiscussionKey); berr == nil {
				return b, ref, true
			}
		}
	}
	return store.LarkBinding{}, ref, false
}

func originTasksSnapshotKey(tasks []OriginTaskRef) string {
	if len(tasks) == 0 {
		return ""
	}
	var b strings.Builder
	for _, tk := range tasks {
		fmt.Fprintf(&b, "%s:%s:%s:%t:%t:%s:%s;", tk.ID, tk.Status, tk.RetryOf, tk.Retried, tk.Archived, tk.StoppedByName, tk.RetriedByName)
	}
	return b.String()
}

// OnOriginTaskUpdated 在托管子任务状态变更（停止/完成/失败/退出/重试）后原地刷新其来源派单受理卡。
func (g *Gateway) OnOriginTaskUpdated(discKey, originExec string) {
	originExec = strings.TrimSpace(originExec)
	if originExec == "" {
		return
	}
	unlock := g.lockResultAction(originExec)
	defer unlock()

	card, err := g.host.GetCard("result", originExec)
	if err != nil || card.CardMsgID == "" {
		return
	}
	if discKey != "" && card.DiscussionKey != "" && card.DiscussionKey != discKey {
		return
	}
	bot, ok := g.botByID(card.BotID)
	if !ok || !bot.Enabled {
		return
	}
	effBot, _ := bot.EffectiveForChat(card.ChatID)
	g.patchResultCardClosed(context.Background(), effBot, card, card.CardMsgID, card.ActedAction)
}

func (g *Gateway) handleOriginTaskStop(ctx context.Context, bot BotConfig, ev CardActionEvent, val map[string]string, owner string, isOwner bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if valBotID := strings.TrimSpace(val["botId"]); valBotID != "" && valBotID != bot.ID {
		return
	}
	taskID := strings.TrimSpace(val["taskId"])
	execID := strings.TrimSpace(val["execId"])
	fromTasks := val["fromTasks"] == "1"
	if !g.canControlTask(bot, taskID, execID, ev.ChatID, ev.MessageID, fromTasks, ev.OperatorID, owner, isOwner) {
		if ev.MessageID != "" {
			g.replyNotice(ctx, bot, ev.MessageID, false, bot.Name, "grey", tr("You do not have permission to stop this task."))
		}
		return
	}
	tc, ok := g.host.(originTaskController)
	if !ok || taskID == "" {
		return
	}
	lookupChatID := strings.TrimSpace(cmp.Or(ev.ChatID, val["chatId"]))
	binding, ref, found := g.resolveOriginTaskBinding(bot.ID, lookupChatID, execID, taskID)
	if !found {
		return
	}
	effBot, _ := bot.EffectiveForChat(binding.ChatID)
	operatorID := strings.TrimSpace(ev.OperatorID)
	operatorName := g.resolveSenderName(ctx, effBot, binding.ChatID, binding.ChatType, "", operatorID, isOwner, nil)
	stoppedRef, stopped, err := tc.StopOriginTask(binding, taskID, operatorID, operatorName)
	if err != nil {
		if ev.MessageID != "" {
			g.replyNotice(ctx, effBot, ev.MessageID, false, effBot.Name, "red", trErr(err))
		}
		return
	}
	originExec := cmp.Or(stoppedRef.OriginExec, ref.OriginExec, execID)
	discKey := cmp.Or(stoppedRef.DiscussionKey, ref.DiscussionKey, binding.DiscussionKey)
	if stopped {
		log.Printf("lark bot %s: origin task %s stopped by operator=%s name=%q chat=%s exec=%s", effBot.Name, taskID, operatorID, operatorName, binding.ChatID, originExec)
	}
	if originExec != "" {
		g.OnOriginTaskUpdated(discKey, originExec)
	}
	if fromTasks && ev.MessageID != "" {
		unlockTasks := g.lockResultAction("tasks:" + ev.MessageID)
		defer unlockTasks()
		var remaining []RunningTaskRef
		if tp, ok := g.host.(runningTasksProvider); ok {
			remaining = tp.RunningTasksForDiscussion(binding.DiscussionKey)
		}
		updated := BuildRunningTasksCard(effBot.ID, g.cardBotName(effBot), binding.ChatID, remaining)
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		_ = g.client.PatchCard(pctx, effBot.Profile, ev.MessageID, updated)
		cancel()
	}
}

func (g *Gateway) handleOriginTaskRetry(ctx context.Context, bot BotConfig, ev CardActionEvent, val map[string]string, owner string, isOwner bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	if valBotID := strings.TrimSpace(val["botId"]); valBotID != "" && valBotID != bot.ID {
		return
	}
	taskID := strings.TrimSpace(val["taskId"])
	execID := strings.TrimSpace(val["execId"])
	if !g.canControlTask(bot, taskID, execID, ev.ChatID, ev.MessageID, false, ev.OperatorID, owner, isOwner) {
		if ev.MessageID != "" {
			g.replyNotice(ctx, bot, ev.MessageID, false, bot.Name, "grey", tr("You do not have permission to retry this task."))
		}
		return
	}
	tc, ok := g.host.(originTaskController)
	if !ok || taskID == "" {
		return
	}
	lookupChatID := strings.TrimSpace(cmp.Or(ev.ChatID, val["chatId"]))
	binding, ref, found := g.resolveOriginTaskBinding(bot.ID, lookupChatID, execID, taskID)
	if !found {
		return
	}
	effBot, _ := bot.EffectiveForChat(binding.ChatID)
	if qerr := g.checkExternalDMQuota(bot, binding.ChatType, isOwner, ev.OperatorID); qerr != nil {
		if ev.MessageID != "" {
			g.replyNotice(ctx, effBot, ev.MessageID, false, effBot.Name, "grey", trErr(qerr))
		}
		return
	}
	operatorID := strings.TrimSpace(ev.OperatorID)
	operatorName := g.resolveSenderName(ctx, effBot, binding.ChatID, binding.ChatType, "", operatorID, isOwner, nil)
	newRef, err := tc.RetryOriginTask(binding, taskID, isOwner, operatorID, operatorName)
	originExec := cmp.Or(newRef.OriginExec, ref.OriginExec, execID)
	discKey := cmp.Or(newRef.DiscussionKey, ref.DiscussionKey, binding.DiscussionKey)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrArchived) || strings.Contains(strings.ToLower(err.Error()), "archived"):
			if originExec != "" {
				g.OnOriginTaskUpdated(discKey, originExec)
			}
			if ev.MessageID != "" {
				g.replyNotice(ctx, effBot, ev.MessageID, false, effBot.Name, "grey", tr("This conversation was archived by /new; send a new message instead."))
			}
		case errors.Is(err, store.ErrRetried):
			if originExec != "" {
				g.OnOriginTaskUpdated(discKey, originExec)
			}
			if ev.MessageID != "" {
				g.replyNotice(ctx, effBot, ev.MessageID, false, effBot.Name, "grey", tr("This task has already been retried."))
			}
		default:
			if ev.MessageID != "" {
				g.replyNotice(ctx, effBot, ev.MessageID, false, effBot.Name, "grey", trErr(err))
			}
		}
		return
	}
	log.Printf("lark bot %s: origin task %s retried as %s by operator=%s name=%q chat=%s exec=%s", effBot.Name, taskID, newRef.ID, operatorID, operatorName, binding.ChatID, originExec)
	if originExec != "" {
		g.OnOriginTaskUpdated(discKey, originExec)
	}
}

func (g *Gateway) chatTypeFor(botID, chatID, hint string) string {
	if hint != "" {
		return hint
	}
	if _, isTask := ParseTaskChatID(chatID); isTask {
		return "task"
	}
	if chatID != "" {
		if b, err := g.host.ActiveBinding(botID, chatID); err == nil && b.ChatType != "" {
			return b.ChatType
		}
	}
	return "group"
}

func (g *Gateway) checkExternalDMQuota(bot BotConfig, chatType string, isOwner bool, senderID string) error {
	if !strings.EqualFold(chatType, "p2p") || isOwner || bot.IsUserMode() || bot.ExternalDM == nil {
		return nil
	}
	qc, ok := g.host.(externalQuotaChecker)
	if !ok {
		return nil
	}
	return qc.CheckAndRecordExternalQuota(bot.ID, strings.TrimSpace(senderID), bot.ExternalDM.MaxConcurrent, bot.ExternalDM.RateLimitPerHour)
}

// handleResultAction 处理结果卡底部快捷后续按钮点击：按该会话触发白名单鉴权、单卡串行 + 原子占领防并发竞态，
// 收拢原结果卡按钮并定向发起新一轮跟进执行。
func (g *Gateway) handleResultAction(ctx context.Context, bot BotConfig, ev CardActionEvent, val map[string]string, owner string, isOwner bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	execID := strings.TrimSpace(val["execId"])
	idx, err := strconv.Atoi(strings.TrimSpace(val["idx"]))
	if execID == "" || err != nil || idx < 0 {
		return
	}
	if valBotID := strings.TrimSpace(val["botId"]); valBotID != "" && valBotID != bot.ID {
		return
	}
	unlock := g.lockResultAction(execID)
	defer unlock()

	card, err := g.host.GetCard("result", execID)
	if err != nil || len(card.Actions) == 0 || idx >= len(card.Actions) {
		return
	}
	if card.BotID != "" && card.BotID != bot.ID {
		return
	}
	// 防转发卡片跨会话触发：回调携带的会话与消息坐标非空时必须与原结果卡一致
	if ev.ChatID != "" && card.ChatID != "" && ev.ChatID != card.ChatID {
		return
	}
	if ev.MessageID != "" && card.CardMsgID != "" && ev.MessageID != card.CardMsgID {
		return
	}
	chatID := card.ChatID
	if chatID == "" {
		chatID = ev.ChatID
	}
	if latestBot, ok := g.botByID(bot.ID); ok {
		if !latestBot.Enabled || latestBot.Profile != bot.Profile {
			return
		}
		bot = latestBot
	} else if len(g.Config().Bots) > 0 {
		return
	}
	chatType := g.chatTypeFor(bot.ID, chatID, "")
	effBot, _, allowed := bot.EffectiveForSession(chatType, chatID, ev.OperatorID, owner)
	if !allowed {
		return
	}
	if qerr := g.checkExternalDMQuota(bot, chatType, isOwner, ev.OperatorID); qerr != nil {
		if cardMsgID := cmp.Or(card.CardMsgID, ev.MessageID); cardMsgID != "" {
			g.replyNotice(ctx, effBot, cardMsgID, chatType == "group" && card.ThreadID != "", effBot.Name, "grey", qerr.Error())
		}
		return
	}
	actionLabel := card.Actions[idx]
	cardMsgID := card.CardMsgID
	if cardMsgID == "" {
		cardMsgID = ev.MessageID
	}
	if card.ActedAction != "" {
		g.patchResultCardWithAction(ctx, effBot, card, cardMsgID, card.ActedAction, resultActionStateFromCardStatus(card.Status), "")
		return
	}
	binding, berr := g.host.ActiveBinding(bot.ID, chatID)
	if berr != nil || (card.DiscussionKey != "" && binding.DiscussionKey != card.DiscussionKey) {
		claimed, latest, _ := g.host.ClaimResultAction(execID, archivedActionSentinel)
		acted := archivedActionSentinel
		if claimed {
			card.ActedAction = archivedActionSentinel
			card.Status = "archived"
			_ = g.host.SaveCard(card)
		} else if latest.ActedAction != "" {
			acted = latest.ActedAction
		}
		g.patchResultCardClosed(ctx, effBot, card, cardMsgID, acted)
		if claimed && cardMsgID != "" {
			g.replyNotice(ctx, effBot, cardMsgID, card.ThreadID != "", effBot.Name, "grey", tr("This conversation was archived by /new; send a new message instead."))
		}
		return
	}
	claimed, latest, cerr := g.host.ClaimResultAction(execID, actionLabel)
	if cerr != nil {
		return
	}
	if !claimed {
		if latest.ActedAction != "" {
			g.patchResultCardWithAction(ctx, effBot, latest, cardMsgID, latest.ActedAction, resultActionStateFromCardStatus(latest.Status), "")
		}
		return
	}
	inThread := binding.ChatType == "group" && card.ThreadID != ""
	topic := ""
	rootID := ""
	if inThread {
		topic = card.ThreadID
		rootID = card.ReplyTo
		if rootID == "" {
			rootID = cardMsgID
		}
	}
	var metaParts []string
	metaParts = append(metaParts, "chat_id="+chatID)
	if binding.ChatType != "" {
		metaParts = append(metaParts, "chat_type="+binding.ChatType)
	}
	if cardMsgID != "" {
		metaParts = append(metaParts, "parent_id="+cardMsgID)
	}
	if rootID != "" {
		metaParts = append(metaParts, "root_id="+rootID)
	}
	grantID, grantPath := g.issueResultActionGrant(bot.ID, chatID, binding.DiscussionKey, execID, cardMsgID, ev.OperatorID, actionLabel)
	if grantID != "" {
		metaParts = append(metaParts, "action_grant="+grantID)
	}
	opID := strings.TrimSpace(ev.OperatorID)
	senderName := g.resolveSenderName(ctx, effBot, chatID, binding.ChatType, "", opID, isOwner, nil)
	if senderName != "" {
		metaParts = append(metaParts, "sender="+senderName)
	}
	metaHeader := "[Feishu " + strings.Join(metaParts, " ") + "]"
	var execIDs []string
	var perr error
	if crp, ok := g.host.(callerAwareResultPoster); ok {
		execIDs, perr = crp.PostResultActionCaller(binding, execID, actionLabel, metaHeader, isOwner, opID, "", senderName)
	} else {
		execIDs, perr = g.host.PostResultAction(binding, execID, actionLabel, metaHeader, isOwner)
	}
	if perr != nil {
		if grantPath != "" {
			_ = os.Remove(grantPath)
		}
		if errors.Is(perr, store.ErrArchived) || strings.Contains(strings.ToLower(perr.Error()), "archived") {
			card.ActedAction = archivedActionSentinel
			card.Status = "archived"
			_ = g.host.SaveCard(card)
			g.patchResultCardClosed(ctx, effBot, card, cardMsgID, archivedActionSentinel)
			if cardMsgID != "" {
				g.replyNotice(ctx, effBot, cardMsgID, inThread, effBot.Name, "grey", tr("This conversation was archived by /new; send a new message instead."))
			}
			return
		}
		_ = g.host.ResetResultAction(execID, actionLabel)
		return
	}
	// 单成员快捷跟进（如「确认回填」）：不发新进度卡，原地将原卡片按钮切换为禁用态「正在处理…」，
	// 执行结束后再原地收口为「已完成」（或失败时恢复可重试按钮），避免群内重复弹卡。
	if len(execIDs) == 1 && cardMsgID != "" {
		followID := execIDs[0]
		card.ActedAction = actionLabel
		card.Status = "acting"
		_ = g.host.SaveCard(card)
		_ = g.host.SaveCard(store.LarkCard{
			Kind: "exec", RefID: followID, BotID: bot.ID, ChatID: chatID,
			ReplyTo: cardMsgID, ThreadID: topic, CardMsgID: cardMsgID,
			DiscussionKey: binding.DiscussionKey, Status: "inline_action", ActedAction: execID,
		})
		g.mu.Lock()
		if g.inlineActions == nil {
			g.inlineActions = map[string]*inlineActionRef{}
		}
		g.inlineActions[followID] = &inlineActionRef{
			sourceExecID: execID,
			cardMsgID:    cardMsgID,
			actionLabel:  actionLabel,
			actorName:    senderName,
			botID:        bot.ID,
			chatID:       chatID,
			threadID:     topic,
		}
		g.mu.Unlock()
		g.patchResultCardWithAction(ctx, effBot, card, cardMsgID, actionLabel, ResultActionStateWorking, senderName)
		return
	}
	g.patchResultCardClosed(ctx, effBot, card, cardMsgID, actionLabel)
	brief := summarizePromptBrief(actionLabel, 28)
	replyTarget := cardMsgID
	if replyTarget == "" {
		replyTarget = card.ReplyTo
	}
	for _, newExecID := range execIDs {
		g.startExecCard(ctx, effBot, binding, execCardTarget{
			execID: newExecID, chatID: chatID, topic: topic, rootID: rootID,
			replyTo: replyTarget, inThread: inThread, brief: brief,
		})
	}
}

// issueResultActionGrant 在真人真实点击飞书结果卡按钮时，向 <POSSE_HOME>/lark-action-grants/ 落盘一份 0600 一次性授权凭证，
// 供受信任业务脚本做强门禁核验（任何群聊普通文本或提示词注入均无法伪造此凭证）。
func (g *Gateway) issueResultActionGrant(botID, chatID, discKey, execID, cardMsgID, operatorID, actionLabel string) (string, string) {
	if strings.TrimSpace(g.home) == "" {
		return "", ""
	}
	dir := filepath.Join(g.home, "lark-action-grants")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", ""
	}
	_ = os.Chmod(dir, 0o700)
	now := g.now()
	// 顺手清理过期凭证，避免目录堆积
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			if info, ierr := e.Info(); ierr == nil && now.Sub(info.ModTime()) > actionGrantPruneAge {
				_ = os.Remove(filepath.Join(dir, e.Name()))
			}
		}
	}
	var rb [16]byte
	if _, err := rand.Read(rb[:]); err != nil {
		return "", ""
	}
	grantID := "ag_" + hex.EncodeToString(rb[:])
	payload := struct {
		GrantID       string `json:"grant_id"`
		BotID         string `json:"bot_id"`
		ChatID        string `json:"chat_id"`
		DiscussionKey string `json:"discussion_key"`
		ExecID        string `json:"exec_id"`
		CardMsgID     string `json:"card_msg_id"`
		OperatorID    string `json:"operator_id"`
		Action        string `json:"action"`
		CreatedAt     int64  `json:"created_at"`
		ExpiresAt     int64  `json:"expires_at"`
	}{
		GrantID:       grantID,
		BotID:         botID,
		ChatID:        chatID,
		DiscussionKey: discKey,
		ExecID:        execID,
		CardMsgID:     cardMsgID,
		OperatorID:    operatorID,
		Action:        actionLabel,
		CreatedAt:     now.Unix(),
		ExpiresAt:     now.Add(actionGrantTTL).Unix(),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", ""
	}
	grantPath := filepath.Join(dir, grantID+".json")
	if err := os.WriteFile(grantPath, data, 0o600); err != nil {
		return "", ""
	}
	return grantID, grantPath
}

func resultActionStateFromCardStatus(status string) string {
	switch status {
	case "acting":
		return ResultActionStateWorking
	case "acted_done":
		return ResultActionStateDone
	default:
		return ""
	}
}

// patchResultCardClosed 原地更新结果卡，移除快捷操作按钮并保留原正文、耗时与已触发/已归档状态。
func (g *Gateway) patchResultCardClosed(ctx context.Context, effBot BotConfig, card store.LarkCard, cardMsgID, actedAction string) {
	_ = g.patchResultCardWithAction(ctx, effBot, card, cardMsgID, actedAction, "", "")
}

// patchResultCardWithAction 原地更新结果卡，支持将按钮切换为「正在处理…」「已完成」或失败后恢复可重试按钮。
func (g *Gateway) patchResultCardWithAction(ctx context.Context, effBot BotConfig, card store.LarkCard, cardMsgID, actedAction, actionState, actionActor string) error {
	if cardMsgID == "" || card.RefID == "" {
		return errors.New("missing card message id or exec id")
	}
	body, ok := g.host.ExecutionReply(card.RefID)
	if !ok {
		g.mu.Lock()
		body, ok = g.resultBodies[card.RefID]
		g.mu.Unlock()
	}
	if !ok && card.CardSpec == "" {
		return errors.New("missing original result card body")
	}
	snap, _ := g.host.ExecutionSnapshot(card.RefID)
	elapsed := ""
	if snap.StartedAt != nil && snap.EndedAt != nil {
		elapsed = FormatDuration(snap.EndedAt.Sub(*snap.StartedAt))
	}
	wsLabel := snap.Workspace
	agentName := snap.Agent
	if binding, err := g.host.BindingByDiscussion(card.DiscussionKey); err == nil {
		if wsLabel == "" {
			wsLabel = g.workspaceLabel(binding.WorkspaceID)
		}
		if agentName == "" {
			agentName = binding.Agent
		}
	}
	if snap.IsExternal {
		wsLabel = ""
	}
	model, effort := snap.Model, snap.Effort
	if model == "" && (agentName == "" || effBot.Agent == "" || agentName == effBot.Agent) {
		model = effBot.Model
		if effort == "" {
			effort = effBot.Effort
		}
	}
	agentLabel := FormatModelLabel(agentName, model, effort)
	cardName := execCardTitle(g.cardBotName(effBot), snap)
	opts := ResultCardOptions{
		ContextPct:  snap.ContextPct,
		ActionState: actionState,
		ActionActor: actionActor,
	}
	keepCachedBody := actionState == ResultActionStateWorking || actionState == ResultActionStateFailed || actionState == ResultActionStateStopped
	var renderActions []string
	if actedAction == "" && (actionState == ResultActionStateFailed || actionState == ResultActionStateStopped) {
		renderActions = card.Actions
	}
	if actedAction == "" && len(card.Actions) == 0 {
		if tc, ok := g.host.(originTaskController); ok && card.DiscussionKey != "" {
			opts.DispatchedTasks = tc.OriginTasksForExec(card.DiscussionKey, card.RefID)
			if _, _, _, dtElems, active := resolveDispatchedTaskControls(effBot.ID, card.RefID, opts.DispatchedTasks); active && len(dtElems) > 0 {
				// 卡片仍处于可停止/可重试态时保留正文缓存，确保后续多次状态刷新不丢失正文兜底
				keepCachedBody = true
			}
		}
	}
	cardJSON, _, usedCustom := BuildResultCardWithOptions(effBot.ID, cardName, agentLabel, wsLabel, card.RefID, "done", elapsed, snap.TraceCount, body, card.CardSpec, renderActions, actedAction, opts)
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := g.client.PatchCard(pctx, effBot.Profile, cardMsgID, cardJSON)
	if err != nil && usedCustom {
		// 若飞书拒绝自定义卡片收拢补丁，自动降级为标准 Markdown 卡片重试，确保按钮一定被收拢。
		fallbackJSON, _, _ := BuildResultCardWithOptions(effBot.ID, cardName, agentLabel, wsLabel, card.RefID, "done", elapsed, snap.TraceCount, body, "", renderActions, actedAction, opts)
		fctx, fcancel := context.WithTimeout(ctx, 10*time.Second)
		err = g.client.PatchCard(fctx, effBot.Profile, cardMsgID, fallbackJSON)
		fcancel()
	}
	if err == nil && !keepCachedBody {
		g.mu.Lock()
		delete(g.resultBodies, card.RefID)
		g.mu.Unlock()
	}
	return err
}

// lookupInlineAction 查询跟进轮次是否由结果卡快捷按钮原地触发（先查内存再回退持久化的 lark_cards，兼容重启恢复）。
func (g *Gateway) lookupInlineAction(execID string) *inlineActionRef {
	g.mu.Lock()
	ref := g.inlineActions[execID]
	if ref != nil {
		cp := *ref
		delete(g.inlineActions, execID)
		g.mu.Unlock()
		return &cp
	}
	g.mu.Unlock()
	if stored, err := g.host.GetCard("exec", execID); err == nil && stored.Status == "inline_action" && stored.ActedAction != "" {
		return &inlineActionRef{
			sourceExecID: stored.ActedAction,
			cardMsgID:    stored.CardMsgID,
			botID:        stored.BotID,
			chatID:       stored.ChatID,
			threadID:     stored.ThreadID,
		}
	}
	return nil
}

// finishInlineResultAction 将快捷按钮触发的跟进轮次终态直接回写到原结果卡底部按钮区，不再新增第二张卡片；
// 若模型明确要求新一轮按钮交互或原地 Patch 失败（例如超过飞书 14 天可编辑窗口），返回 false 交由常规发卡链路兜底。
func (g *Gateway) finishInlineResultAction(discKey, followExecID, outcome string, normActions []string, effBot BotConfig, binding store.LarkBinding, ref *inlineActionRef) bool {
	if ref == nil || ref.sourceExecID == "" {
		return false
	}
	unlock := g.lockResultAction(ref.sourceExecID)
	defer unlock()

	srcCard, err := g.host.GetCard("result", ref.sourceExecID)
	if err != nil {
		return false
	}
	cardMsgID := cmp.Or(srcCard.CardMsgID, ref.cardMsgID)
	if cardMsgID == "" {
		return false
	}
	actionLabel := cmp.Or(ref.actionLabel, srcCard.ActedAction)

	// 模型回复了新的交互按钮（如凭证过期需重新确认），先将原卡标为已触发再走常规发新卡展示新按钮。
	if outcome == "done" && len(normActions) > 0 {
		_ = g.patchResultCardWithAction(context.Background(), effBot, srcCard, cardMsgID, actionLabel, "", "")
		srcCard.Status = "done"
		_ = g.host.SaveCard(srcCard)
		_ = g.host.SaveCard(store.LarkCard{
			Kind: "exec", RefID: followExecID, BotID: effBot.ID, ChatID: binding.ChatID,
			ReplyTo: cardMsgID, ThreadID: ref.threadID, CardMsgID: "",
			DiscussionKey: discKey, Status: "inline_fallback", ActedAction: ref.sourceExecID,
		})
		return false
	}

	if outcome == "done" {
		if perr := g.patchResultCardWithAction(context.Background(), effBot, srcCard, cardMsgID, actionLabel, ResultActionStateDone, ref.actorName); perr != nil {
			log.Printf("lark bot %s: patch inline result action done (fallback to new card): %v", effBot.Name, perr)
			return false
		}
		srcCard.Status = "acted_done"
		_ = g.host.SaveCard(srcCard)
		_ = g.host.SaveCard(store.LarkCard{
			Kind: "exec", RefID: followExecID, BotID: effBot.ID, ChatID: binding.ChatID,
			ReplyTo: cardMsgID, ThreadID: ref.threadID, CardMsgID: cardMsgID,
			DiscussionKey: discKey, Status: "inline_done", ActedAction: ref.sourceExecID,
		})
		return true
	}

	// 失败、中断或停止：释放占领并在原卡恢复可点击按钮 + 轻提示，允许用户直接原地重试。
	state := ResultActionStateFailed
	if outcome == "stopped" || outcome == "cancelled" {
		state = ResultActionStateStopped
	}
	_ = g.host.ResetResultAction(ref.sourceExecID, actionLabel)
	srcCard.ActedAction = ""
	srcCard.Status = "done"
	_ = g.host.SaveCard(srcCard)
	if perr := g.patchResultCardWithAction(context.Background(), effBot, srcCard, cardMsgID, "", state, ""); perr != nil {
		log.Printf("lark bot %s: patch inline result action retryable (fallback to new card): %v", effBot.Name, perr)
		return false
	}
	_ = g.host.SaveCard(store.LarkCard{
		Kind: "exec", RefID: followExecID, BotID: effBot.ID, ChatID: binding.ChatID,
		ReplyTo: cardMsgID, ThreadID: ref.threadID, CardMsgID: cardMsgID,
		DiscussionKey: discKey, Status: "inline_" + state, ActedAction: ref.sourceExecID,
	})
	return true
}

// --- 出站通知（由 Daemon 在讨论/权限状态变化时触发）---

func (g *Gateway) progressLoop(ctx context.Context) {
	ticker := time.NewTicker(2500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			g.tickProgress(ctx)
		}
	}
}

func (g *Gateway) tickProgress(ctx context.Context) {
	g.tickTaskProgress(ctx)
	g.mu.Lock()
	cards := make([]*activeCard, 0, len(g.activeCards))
	for _, c := range g.activeCards {
		cards = append(cards, c)
	}
	g.mu.Unlock()
	for _, c := range cards {
		snap, ok := g.host.ExecutionSnapshot(c.execID)
		if !ok {
			continue
		}
		if !isActiveExecState(snap.State) {
			if snap.State == store.ExecMerged {
				agentLabel := FormatModelLabel(snap.Agent, snap.Model, snap.Effort)
				wsLabel := snap.Workspace
				if snap.IsExternal {
					wsLabel = ""
				}
				cardJSON := BuildProgressClosedCard(c.botName, agentLabel, wsLabel, store.ExecMerged, "", 0)
				c.patchMu.Lock()
				if !c.closed {
					if c.cardMsgID == "" {
						// 未发过进度卡的延迟静默轮次被合并：直接静默收尾，不向群内补发合并卡
						c.closed = true
						c.deferred = false
						c.lightweight = false
						_ = g.host.SaveCard(store.LarkCard{
							Kind:          "exec",
							RefID:         c.execID,
							BotID:         c.botID,
							ChatID:        c.chatID,
							ReplyTo:       c.replyTo,
							ThreadID:      c.topic,
							CardMsgID:     "",
							DiscussionKey: snap.Discussion,
							Status:        store.ExecMerged,
						})
					} else {
						pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
						err := g.client.PatchCard(pctx, c.profile, c.cardMsgID, cardJSON)
						cancel()
						if err == nil {
							c.closed = true
							c.lastJSON = cardJSON
							_ = g.host.SaveCard(store.LarkCard{
								Kind:          "exec",
								RefID:         c.execID,
								BotID:         c.botID,
								ChatID:        c.chatID,
								ReplyTo:       c.replyTo,
								ThreadID:      c.topic,
								CardMsgID:     c.cardMsgID,
								DiscussionKey: snap.Discussion,
								Status:        store.ExecMerged,
							})
						}
					}
				}
				closed := c.closed
				c.patchMu.Unlock()
				if closed {
					g.mu.Lock()
					if g.activeCards[c.execID] == c {
						delete(g.activeCards, c.execID)
					}
					g.mu.Unlock()
					continue
				}
			}
			// 不立即删除 activeCards，保留本地 interleaved 状态供 OnExecFinished 决策；
			// 仅对超过 2 分钟仍未触发 OnExecFinished 的孤儿项做兜底清理。
			g.mu.Lock()
			if c.doneSeenAt.IsZero() {
				c.doneSeenAt = time.Now()
			} else if time.Since(c.doneSeenAt) > 2*time.Minute {
				delete(g.activeCards, c.execID)
			}
			g.mu.Unlock()
			continue
		}
		elapsed := ""
		if snap.StartedAt != nil {
			elapsed = FormatDuration(time.Since(*snap.StartedAt))
		}
		prevExecID := ""
		if snap.State == "queued" {
			prevExecID = g.queuedBehindExecID(snap.Discussion, c.execID)
		}
		wsLabel := snap.Workspace
		if wsLabel == "" {
			wsLabel = g.workspaceLabel(c.binding.WorkspaceID)
		}
		agentLabel := FormatModelLabel(snap.Agent, snap.Model, snap.Effort)
		if c.botCfg.ID != "" && snap.Agent == "" {
			agentLabel = g.execAgentLabel(c.execID, c.binding.Agent, c.botCfg.Model, c.botCfg.Effort)
		}
		cardJSON := BuildProgressCardWithOptions(c.botID, c.botName, agentLabel, wsLabel, c.execID, snap.State, elapsed, snap.Tool, snap.ToolInput, snap.Phase, snap.Draft, snap.Subagents, prevExecID, ProgressCardOptions{
			PendingApproval:      snap.PendingApproval,
			ApprovalNotifyFailed: g.isPermNotifyFailed(c.execID),
			MaskSensitive:        snap.IsExternal,
		})
		c.patchMu.Lock()
		if c.closed {
			c.patchMu.Unlock()
			continue
		}
		if c.deferred && c.cardMsgID == "" {
			if c.lightweight {
				// 轻量表情占位轮次：纯思考耗时与普通流式出字不升卡，仅在实质干活信号出现时补发进度卡
				if !shouldPromoteLightweight(snap, prevExecID) {
					c.patchMu.Unlock()
					continue
				}
			} else if c.silentTriage {
				// 免 @ 群自主判断轮次：仅当观测到实质工作进展（非 posse discussion read/task done）时再补发进度卡，避免闲聊刷屏
				if !hasSubstantiveProgress(snap) {
					c.patchMu.Unlock()
					continue
				}
			} else {
				c.patchMu.Unlock()
				continue
			}
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			sentInThread := c.inThread
			sentID, serr := g.client.ReplyCard(pctx, c.profile, c.replyTo, sentInThread, cardJSON)
			if serr != nil || sentID == "" {
				sentID, serr = g.client.SendCard(pctx, c.profile, c.chatID, cardJSON)
				if serr == nil && sentID != "" {
					sentInThread = false
				}
			}
			cancel()
			if serr != nil || sentID == "" {
				c.patchMu.Unlock()
				continue
			}
			cardStatus := "active"
			if c.silentTriage {
				cardStatus = "active_triage"
			}
			sentTopic, sentRoot := c.topic, c.rootID
			if !sentInThread {
				sentTopic = ""
				sentRoot = ""
			}
			c.cardMsgID = sentID
			c.deferred = false
			c.lightweight = false
			c.lastJSON = cardJSON
			discKey := snap.Discussion
			if discKey == "" {
				discKey = c.binding.DiscussionKey
			}
			_ = g.host.SaveCard(store.LarkCard{
				Kind:          "exec",
				RefID:         c.execID,
				BotID:         c.botID,
				ChatID:        c.chatID,
				ReplyTo:       c.replyTo,
				ThreadID:      sentTopic,
				CardMsgID:     sentID,
				DiscussionKey: discKey,
				Status:        cardStatus,
			})
			// 严格遵守单一锁序 c.patchMu -> g.mu 更新跨协程共享的话题与插队状态，消除数据竞争。
			g.mu.Lock()
			c.inThread = sentInThread
			c.topic = sentTopic
			c.rootID = sentRoot
			c.interleaved = false
			g.markChatInterleavedLocked(c.chatID, sentTopic, sentRoot, c.execID)
			g.mu.Unlock()
			c.patchMu.Unlock()
			continue
		}
		if cardJSON == c.lastJSON {
			c.patchMu.Unlock()
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := g.client.PatchCard(pctx, c.profile, c.cardMsgID, cardJSON)
		cancel()
		if err == nil {
			c.lastJSON = cardJSON
		}
		c.patchMu.Unlock()
	}
}

func isActiveExecState(st string) bool {
	switch st {
	case "queued", "held", "blocked", "starting", "running", "waiting":
		return true
	}
	return false
}

// OnExecFinished 在讨论执行结束时刷新对应飞书卡片（或发送新卡片以实现桌面/手机→飞书反向同步）。
func (g *Gateway) OnExecFinished(discKey, execID, outcome, body string, actions ...string) {
	g.OnExecFinishedWithCard(discKey, execID, outcome, body, "", actions...)
}

// OnExecFinishedWithCard 在 OnExecFinished 基础上支持透传 Agent 声明的富组件 Card 2.0 骨架（cardSpec）。
func (g *Gateway) OnExecFinishedWithCard(discKey, execID, outcome, body, cardSpec string, actions ...string) {
	defer g.onDiscussionRoundFinished(discKey, execID)
	binding, syncReplyTo, syncThreadID, ok := g.host.SyncTarget(discKey, execID, false)
	if !ok {
		return
	}
	bot, ok := g.botByID(binding.BotID)
	if !ok || !bot.Enabled {
		return
	}
	if strings.EqualFold(binding.ChatType, "task") {
		if !bot.TaskAgentEnabled() {
			return
		}
		g.onTaskExecFinished(discKey, execID, outcome, body, binding, bot)
		return
	}
	// 兜底解析正文末尾携带的 ```posse-lark 块（调用方若已预先剥离则此步为幂等空操作）。
	if outcome == "done" && strings.TrimSpace(cardSpec) == "" {
		cleanBody, parsedSpec, parsedActions := ParseResultDirective(body)
		if parsedSpec != "" || len(parsedActions) > 0 {
			body = cleanBody
			cardSpec = parsedSpec
			if len(actions) == 0 {
				actions = parsedActions
			}
		}
	}
	var normActions []string
	if outcome == "done" && len(actions) > 0 {
		if normalized, err := store.NormalizeResultActions(actions); err == nil {
			normActions = normalized
		}
	}
	effBot, _ := bot.EffectiveForChat(binding.ChatID)
	if bot.IsUserMode() {
		topic := syncThreadID
		inThread := binding.ChatType == "group" && topic != ""
		g.handleUserModeExecFinished(discKey, execID, outcome, body, binding, bot, effBot, syncReplyTo, topic, inThread)
		return
	}
	if inlineRef := g.lookupInlineAction(execID); inlineRef != nil {
		if g.finishInlineResultAction(discKey, execID, outcome, normActions, effBot, binding, inlineRef) {
			return
		}
	}
	snap, _ := g.host.ExecutionSnapshot(execID)
	elapsed := ""
	if snap.StartedAt != nil && snap.EndedAt != nil {
		elapsed = FormatDuration(snap.EndedAt.Sub(*snap.StartedAt))
	} else if snap.StartedAt != nil {
		elapsed = FormatDuration(time.Since(*snap.StartedAt))
	}
	wsLabel := snap.Workspace
	if wsLabel == "" {
		wsLabel = g.workspaceLabel(binding.WorkspaceID)
	}
	if snap.IsExternal {
		wsLabel = ""
	}
	agentName := snap.Agent
	if agentName == "" {
		agentName = binding.Agent
	}
	model, effort := snap.Model, snap.Effort
	if model == "" {
		model = effBot.Model
		if effort == "" {
			effort = effBot.Effort
		}
	}
	agentLabel := FormatModelLabel(agentName, model, effort)
	cardName := execCardTitle(g.cardBotName(effBot), snap)

	sanitizedSpec := ""
	if outcome == "done" && strings.TrimSpace(cardSpec) != "" {
		if s, ok := SanitizeResultCardSpec([]byte(cardSpec)); ok {
			sanitizedSpec = s
		}
	}
	opts := ResultCardOptions{ContextPct: snap.ContextPct}
	if outcome == "done" && len(normActions) == 0 {
		if tc, ok := g.host.(originTaskController); ok {
			opts.DispatchedTasks = tc.OriginTasksForExec(discKey, execID)
		}
	}
	initialTasksSnap := originTasksSnapshotKey(opts.DispatchedTasks)
	// 若发卡网络 I/O 窗口内子任务已发生变化（如提前完成/停止/失败），SaveCard 后在单卡锁下补刷一次，防止丢失终态刷新。
	reconcileDispatchedCard := func() {
		if outcome != "done" || len(normActions) > 0 {
			return
		}
		tc, ok := g.host.(originTaskController)
		if !ok {
			return
		}
		if originTasksSnapshotKey(tc.OriginTasksForExec(discKey, execID)) != initialTasksSnap {
			g.OnOriginTaskUpdated(discKey, execID)
		}
	}
	cardJSON, truncated, usedCustom := BuildResultCardWithOptions(effBot.ID, cardName, agentLabel, wsLabel, execID, outcome, elapsed, snap.TraceCount, body, sanitizedSpec, normActions, "", opts)
	savedCardSpec := ""
	if usedCustom {
		savedCardSpec = sanitizedSpec
	}
	buildFallbackCard := func() (string, bool) {
		c, tr, _ := BuildResultCardWithOptions(effBot.ID, cardName, agentLabel, wsLabel, execID, outcome, elapsed, snap.TraceCount, body, "", normActions, "", opts)
		return c, tr
	}
	if len(normActions) > 0 || len(opts.DispatchedTasks) > 0 {
		g.cacheResultBody(execID, body)
	}

	g.mu.Lock()
	ac := g.activeCards[execID]
	g.mu.Unlock()
	// 决策结束前保留 activeCards 以便并发收到的插队消息仍能写到 ac.interleaved；函数返回前统一清理。
	defer func() {
		g.mu.Lock()
		if g.activeCards[execID] == ac {
			delete(g.activeCards, execID)
		}
		g.mu.Unlock()
	}()

	var progressMsgID, replyTo, topic, rootID string
	inThread := false
	isTriage := false
	isLightweight := false
	if ac != nil {
		// 在单卡锁下先原子认领终态并等待任何在途延迟发卡或进度补丁完成，彻底消除并发发卡竞态。
		ac.patchMu.Lock()
		ac.closed = true
		progressMsgID = ac.cardMsgID
		replyTo = ac.replyTo
		inThread = ac.inThread
		topic = ac.topic
		rootID = ac.rootID
		isTriage = ac.silentTriage
		isLightweight = ac.lightweight
		ac.patchMu.Unlock()
	} else if stored, err := g.host.GetCard("exec", execID); err == nil {
		progressMsgID = stored.CardMsgID
		replyTo = stored.ReplyTo
		topic = stored.ThreadID
		inThread = binding.ChatType == "group" && topic != ""
		isTriage = stored.Status == "deferred" || stored.Status == "active_triage"
		isLightweight = stored.Status == "lightweight"
	} else if binding.ChatType == "group" && syncThreadID != "" {
		topic = syncThreadID
		inThread = true
	}
	if replyTo == "" {
		// 同一条飞书消息 @ 了多位成员、或重试出来的轮次没有自己的进度卡时，引用回复发起的那条飞书消息
		replyTo = syncReplyTo
	}
	if !inThread {
		topic = ""
		rootID = ""
	}

	// patchProgress 在单卡锁下执行最终 PatchCard（前面已置 ac.closed = true，不再有新的并发进度补丁）。
	patchProgress := func(payload string, timeout time.Duration) error {
		if ac != nil {
			ac.patchMu.Lock()
			defer ac.patchMu.Unlock()
		}
		pctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		return g.client.PatchCard(pctx, bot.Profile, progressMsgID, payload)
	}

	// 免 @ 群自主判断轮次：
	// 1. Agent 判定无需回复（NO_REPLY）时，未发过进度卡则全程静默，已发过进度卡则原地收拢为灰卡（移除停止按钮）；
	// 2. 从未发过进度卡且异常结束（failed/interrupted/stopped/merged 等），安静收尾不往群里弹打扰红卡。
	if isTriage {
		if outcome == "done" && isNoReplyBody(body) {
			if progressMsgID != "" {
				closedCard := BuildProgressClosedCard(cardName, agentLabel, wsLabel, "skipped", elapsed, snap.TraceCount)
				if err := patchProgress(closedCard, 10*time.Second); err != nil {
					log.Printf("lark bot %s: patch silent-triage closed card: %v", bot.Name, err)
				}
			}
			_ = g.host.SaveCard(store.LarkCard{
				Kind: "exec", RefID: execID, BotID: bot.ID, ChatID: binding.ChatID,
				ReplyTo: replyTo, ThreadID: topic, CardMsgID: progressMsgID, DiscussionKey: discKey, Status: "skipped",
			})
			return
		}
		if progressMsgID == "" && outcome != "done" {
			_ = g.host.SaveCard(store.LarkCard{
				Kind: "exec", RefID: execID, BotID: bot.ID, ChatID: binding.ChatID,
				ReplyTo: replyTo, ThreadID: topic, CardMsgID: "", DiscussionKey: discKey, Status: outcome,
			})
			return
		}
	}

	// 轻量模式未升卡轮次：执行成功且回复内容适合飞书纯文本时，直接引用原消息发送纯文本；
	// 若纯文本发送失败则兜底继续走下方结果卡流程，避免丢消息。
	if isLightweight && progressMsgID == "" && outcome == "done" && canSendPlainTextReply(body, sanitizedSpec, normActions, opts.DispatchedTasks) {
		msgID, sentTopic, sentRoot, perr := g.sendPlainTextReply(bot, binding.ChatID, replyTo, inThread, topic, rootID, strings.TrimSpace(body))
		if perr == nil {
			if msgID != "" {
				if err := g.host.SaveCard(store.LarkCard{
					Kind: "result", RefID: execID, BotID: bot.ID, ChatID: binding.ChatID,
					ReplyTo: replyTo, ThreadID: sentTopic, CardMsgID: msgID, DiscussionKey: discKey, Status: outcome,
				}); err != nil {
					log.Printf("lark bot %s: save lightweight text result: %v", bot.Name, err)
				}
			} else {
				log.Printf("lark bot %s: lightweight plain text reply succeeded with empty message_id", bot.Name)
			}
			g.markChatInterleaved(binding.ChatID, sentTopic, sentRoot, execID)
			return
		}
		log.Printf("lark bot %s: lightweight plain text reply failed (fallback to card): %v", bot.Name, perr)
	}

	// 手动停止且没有正文结论时，原地把进度卡改成「已停止」后安静返回；若补丁失败则继续走下方降级发新卡，不留僵尸停止按钮。
	trimmedBody := strings.TrimSpace(body)
	inPlaceFailed := false
	if progressMsgID != "" && (outcome == "stopped" || outcome == "cancelled") && (trimmedBody == "" || trimmedBody == "stopped by the user") {
		if err := patchProgress(cardJSON, 10*time.Second); err == nil {
			if err := g.host.SaveCard(store.LarkCard{
				Kind: "result", RefID: execID, BotID: bot.ID, ChatID: binding.ChatID,
				ReplyTo: replyTo, ThreadID: topic, CardMsgID: progressMsgID, DiscussionKey: discKey, Status: outcome,
			}); err != nil {
				log.Printf("lark bot %s: save stopped result card: %v", bot.Name, err)
			}
			return
		} else {
			inPlaceFailed = true
			log.Printf("lark bot %s: patch stopped card (fallback to new card): %v", bot.Name, err)
		}
	}

	// 有原进度卡时，始终优先把完整结果原地更新到原进度卡，避免聊天记录留下灰卡占位和重复大卡片；
	// 若期间插入了其他消息（或群聊因无历史权限/超时无法确认未插队），则在底部补发一条轻量纯文本引用原卡片，触发未读提醒并支持一键跳转。
	// 原地更新失败时再降级走底部的「收拢旧卡 + 发新结果卡」。
	if progressMsgID != "" && !inPlaceFailed {
		err := patchProgress(cardJSON, 10*time.Second)
		if err != nil && usedCustom {
			// 自定义富卡片被飞书接口拒绝时，原地降级为标准 Markdown 卡片（保留快捷按钮），避免丢消息或发双卡。
			log.Printf("lark bot %s: custom result card rejected in place, degrading to markdown: %v", bot.Name, err)
			fbJSON, fbTrunc := buildFallbackCard()
			if fbErr := patchProgress(fbJSON, 10*time.Second); fbErr == nil {
				err = nil
				cardJSON = fbJSON
				truncated = fbTrunc
				usedCustom = false
				savedCardSpec = ""
			} else {
				err = fbErr
			}
		}
		if err == nil {
			if err := g.host.SaveCard(store.LarkCard{
				Kind: "result", RefID: execID, BotID: bot.ID, ChatID: binding.ChatID,
				ReplyTo: replyTo, ThreadID: topic, CardMsgID: progressMsgID, DiscussionKey: discKey, Status: outcome, Actions: normActions, CardSpec: savedCardSpec,
			}); err != nil {
				log.Printf("lark bot %s: save in-place result card: %v", bot.Name, err)
			}
			reconcileDispatchedCard()
			if truncated && strings.TrimSpace(body) != "" {
				fctx, fcancel := context.WithTimeout(context.Background(), 15*time.Second)
				g.sendLongMarkdownFile(fctx, bot, binding.ChatID, execID, body)
				fcancel()
			}
			if !g.canUpdateProgressInPlace(bot, binding, ac, progressMsgID, inThread, topic) {
				brief := ""
				if ac != nil {
					brief = ac.promptBrief
				}
				nctx, ncancel := context.WithTimeout(context.Background(), 10*time.Second)
				noticeID, nerr := g.client.ReplyText(nctx, bot.Profile, progressMsgID, inThread, interleavedReplyNotice(outcome, brief))
				ncancel()
				if nerr != nil {
					log.Printf("lark bot %s: send interleaved reply notice: %v", bot.Name, nerr)
				} else if noticeID == "" {
					log.Printf("lark bot %s: send interleaved reply notice returned empty message_id", bot.Name)
				} else {
					sentTopic, sentRoot := "", ""
					if inThread {
						sentTopic = topic
						sentRoot = rootID
					}
					g.markChatInterleaved(binding.ChatID, sentTopic, sentRoot, execID)
				}
			}
			return
		} else {
			inPlaceFailed = true
			log.Printf("lark bot %s: patch result card in place (fallback to new card): %v", bot.Name, err)
		}
	}

	// 无原进度卡或原地更新失败时：
	// 先尽力收拢最初的进度卡（移除停止按钮），再使用独立超时把结果作为新卡片发到对话底部。
	if progressMsgID != "" {
		closedTimeout := 10 * time.Second
		if inPlaceFailed {
			closedTimeout = 5 * time.Second
		}
		closedCard := BuildProgressClosedCard(cardName, agentLabel, wsLabel, outcome, elapsed, snap.TraceCount)
		if err := patchProgress(closedCard, closedTimeout); err != nil {
			log.Printf("lark bot %s: patch progress closed card: %v", bot.Name, err)
		}
	}

	var resultMsgID string
	var sendErr error
	sentTopic, sentRoot := "", ""
	sendCardPayload := func(payload string) (string, string, string, error) {
		if replyTo != "" {
			rctx, rcancel := context.WithTimeout(context.Background(), 15*time.Second)
			msgID, err := g.client.ReplyCard(rctx, bot.Profile, replyTo, inThread, payload)
			rcancel()
			if err == nil {
				if inThread {
					return msgID, topic, rootID, nil
				}
				return msgID, "", "", nil
			}
			sctx, scancel := context.WithTimeout(context.Background(), 15*time.Second)
			msgID, err = g.client.SendCard(sctx, bot.Profile, binding.ChatID, payload)
			scancel()
			return msgID, "", "", err
		}
		sctx, scancel := context.WithTimeout(context.Background(), 15*time.Second)
		msgID, err := g.client.SendCard(sctx, bot.Profile, binding.ChatID, payload)
		scancel()
		return msgID, "", "", err
	}
	resultMsgID, sentTopic, sentRoot, sendErr = sendCardPayload(cardJSON)
	if sendErr != nil && usedCustom {
		log.Printf("lark bot %s: custom result card rejected on send, degrading to markdown: %v", bot.Name, sendErr)
		fbJSON, fbTrunc := buildFallbackCard()
		if fbID, fbTopic, fbRoot, fbErr := sendCardPayload(fbJSON); fbErr == nil {
			resultMsgID, sentTopic, sentRoot, sendErr = fbID, fbTopic, fbRoot, nil
			truncated = fbTrunc
			usedCustom = false
			savedCardSpec = ""
		} else {
			sendErr = fbErr
		}
	}
	if sendErr != nil {
		log.Printf("lark bot %s: send result card: %v", bot.Name, sendErr)
	} else if resultMsgID != "" {
		g.markChatInterleaved(binding.ChatID, sentTopic, sentRoot, execID)
		if err := g.host.SaveCard(store.LarkCard{
			Kind: "result", RefID: execID, BotID: bot.ID, ChatID: binding.ChatID,
			ReplyTo: replyTo, ThreadID: sentTopic, CardMsgID: resultMsgID, DiscussionKey: discKey, Status: outcome, Actions: normActions, CardSpec: savedCardSpec,
		}); err != nil {
			log.Printf("lark bot %s: save result card: %v", bot.Name, err)
		}
		reconcileDispatchedCard()
	}

	if truncated && strings.TrimSpace(body) != "" {
		fctx, fcancel := context.WithTimeout(context.Background(), 15*time.Second)
		g.sendLongMarkdownFile(fctx, bot, binding.ChatID, execID, body)
		fcancel()
	}
}

// recordGroupChatter 在群显式开启 SyncGroupChatter 时，将未触发机器人的普通同事聊天或第三方卡片仅落库不触发执行。
func (g *Gateway) recordGroupChatter(ctx context.Context, bot BotConfig, ident BotIdentity, ev MessageEvent, botSender bool) {
	cp, ok := g.host.(chatterPoster)
	if !ok {
		return
	}
	msgID := ev.MsgID()
	if msgID == "" {
		return
	}
	binding, err := g.host.ActiveBinding(bot.ID, ev.ChatID)
	if err != nil || !binding.Active || binding.DiscussionKey == "" {
		return
	}
	if ok, err := g.host.MarkEvent(bot.ID, "chatter:"+msgID); err != nil || !ok {
		return
	}
	senderID := strings.TrimSpace(ev.SenderID)
	senderName := ""
	var fetchedPtr *FetchedMessage
	didFetch := false
	if ev.MessageType == "interactive" || (botSender && senderID == "") {
		if fetcher, ok := g.client.(messageContextFetcher); ok {
			fctx, cancel := context.WithTimeout(ctx, 6*time.Second)
			fetched, ferr := fetcher.GetMessage(fctx, bot.Profile, msgID, "")
			cancel()
			didFetch = true
			if ferr == nil {
				if fetched.Deleted {
					return
				}
				if botSender && (isSelfSenderID(ident, fetched.Sender.ID) || isSelfSenderID(ident, fetched.Sender.OpenBotID)) {
					return
				}
				fc := fetched
				fetchedPtr = &fc
				if senderID == "" {
					senderID = cmp.Or(strings.TrimSpace(fetched.Sender.ID), strings.TrimSpace(fetched.Sender.OpenBotID))
				}
				senderName = normalizeSenderName(fetched.Sender.Name, senderID)
				if senderName != "" {
					g.recordSenderName(bot.Profile, senderID, senderName)
				}
			}
		}
	}
	if senderName == "" {
		fallbackMsgID := msgID
		if didFetch {
			fallbackMsgID = ""
		}
		senderName = g.resolveSenderName(ctx, bot, ev.ChatID, ev.ChatType, fallbackMsgID, senderID, false, fetchedPtr)
	}
	if senderName == "" {
		if botSender {
			senderName = "Feishu Bot"
		} else {
			senderName = "Feishu Member"
		}
	}
	body := strings.TrimSpace(ev.Content)
	var extCard *store.ExternalCard
	if ev.MessageType == "interactive" {
		if parsedCard, plain := ParseExternalCard(ev, fetchedPtr, senderName); parsedCard != nil {
			extCard = parsedCard
			body = plain
		}
	}
	if body == "" && extCard == nil {
		return
	}
	_ = cp.PostLarkChatter(binding, senderID, senderName, body, msgID, extCard)
}

// OnDesktopUserMessage 处理在桌面或手机 Posse 里发给绑定讨论的用户消息：
// 默认单聊（p2p）双向全同步，群聊（group）不把桌面内部追问刷到同事群。
func (g *Gateway) OnDesktopUserMessage(discKey, body string) {
	g.OnDesktopUserMessageWithOptions(discKey, body, false)
}

// OnDesktopUserMessageWithOptions 允许调用方在群聊中显式指定 syncGroup=true，把该条桌面/手机消息同步发往飞书群。
func (g *Gateway) OnDesktopUserMessageWithOptions(discKey, body string, syncGroup bool) {
	binding, err := g.host.BindingByDiscussion(discKey)
	if err != nil {
		return
	}
	if binding.ChatType != "p2p" && !(binding.ChatType == "group" && syncGroup) {
		return
	}
	bot, ok := g.botByID(binding.BotID)
	if !ok || !bot.Enabled || bot.IsUserMode() {
		return
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	card := BuildNoticeCard(bot.Name+" — "+tr("Sent from Posse"), "grey", body)
	if msgID, err := g.client.SendCard(ctx, bot.Profile, binding.ChatID, card); err == nil && msgID != "" {
		g.markChatInterleaved(binding.ChatID, "", "", "")
	}
}

// OnQuestion 当讨论里的 worker 发起 `posse task ask` 提问时，在飞书发送选项/表单卡片（任务智能体会话则写入任务评论并置待确认）。
func (g *Gateway) OnQuestion(discKey, execID, questionID, agentName, question string, choices []string, multi bool) {
	binding, syncReplyTo, syncThreadID, ok := g.host.SyncTarget(discKey, execID, true)
	if !ok {
		return
	}
	bot, ok := g.botByID(binding.BotID)
	if !ok || !bot.Enabled || bot.IsUserMode() {
		return
	}
	if strings.EqualFold(binding.ChatType, "task") {
		if !bot.TaskAgentEnabled() {
			return
		}
		g.onTaskQuestion(discKey, execID, questionID, agentName, question, choices, multi, binding, bot)
		return
	}
	effBot, _ := bot.EffectiveForChat(binding.ChatID)
	agentLabel := g.execAgentLabel(execID, agentName, effBot.Model, effBot.Effort)
	snap, _ := g.host.ExecutionSnapshot(execID)
	qTitle := execCardTitle(g.cardBotName(effBot), snap)
	cardJSON := BuildQuestionCard(effBot.ID, qTitle, agentLabel, questionID, question, choices, multi, "")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var cardMsgID string
	sentTopic, sentRoot := "", ""
	replyTo := syncReplyTo
	topic := syncThreadID
	rootID := ""
	haveActive := false
	inThread := false
	g.mu.Lock()
	var questionAC *activeCard
	if ac := g.activeCards[execID]; ac != nil {
		haveActive = true
		questionAC = ac
		if ac.replyTo != "" {
			replyTo = ac.replyTo
		}
		inThread = ac.inThread
		topic = ac.topic
		rootID = ac.rootID
	}
	g.mu.Unlock()
	if questionAC != nil {
		// 一旦进入交互提问卡片流程，退出轻量延迟态（同时关闭 deferred 防止误入静默分流），终态回复统一走结果卡。
		questionAC.patchMu.Lock()
		if questionAC.lightweight {
			questionAC.lightweight = false
			questionAC.deferred = false
		}
		questionAC.patchMu.Unlock()
	}
	if ec, err := g.host.GetCard("exec", execID); err == nil && ec.Status == "lightweight" {
		ec.Status = "active"
		_ = g.host.SaveCard(ec)
	}
	if !haveActive {
		if ec, err := g.host.GetCard("exec", execID); err == nil {
			if ec.ReplyTo != "" {
				replyTo = ec.ReplyTo
			}
			if ec.ThreadID != "" {
				topic = ec.ThreadID
			}
		}
		inThread = binding.ChatType == "group" && topic != ""
	}
	if replyTo != "" {
		var err error
		cardMsgID, err = g.client.ReplyCard(ctx, effBot.Profile, replyTo, inThread, cardJSON)
		if err == nil && inThread {
			sentTopic = topic
			sentRoot = rootID
			if sentRoot == "" {
				sentRoot = replyTo
			}
		}
		if err != nil {
			cardMsgID, _ = g.client.SendCard(ctx, effBot.Profile, binding.ChatID, cardJSON)
		}
	} else {
		cardMsgID, _ = g.client.SendCard(ctx, effBot.Profile, binding.ChatID, cardJSON)
	}
	if cardMsgID == "" {
		return
	}
	g.markChatInterleaved(binding.ChatID, sentTopic, sentRoot, "")
	_ = g.host.SaveCard(store.LarkCard{
		Kind: "question", RefID: questionID, BotID: effBot.ID, ChatID: binding.ChatID,
		ReplyTo: replyTo, ThreadID: sentTopic, CardMsgID: cardMsgID, DiscussionKey: discKey, Status: "waiting",
	})
	g.mu.Lock()
	g.qCards[questionID] = questionMem{
		discKey: discKey, botID: effBot.ID, chatID: binding.ChatID, profile: effBot.Profile, botName: qTitle,
		agentName: agentLabel, question: question, choices: choices, multi: multi, cardMsgID: cardMsgID,
	}
	g.mu.Unlock()
	// 发卡与回答并发（先答后发）：落库后再核对一次答案，若已答立即补刷收拢
	if snap, ok := g.host.QuestionSnapshot(questionID); ok && strings.TrimSpace(snap.Answer) != "" {
		g.OnQuestionAnswered(questionID, snap.Answer)
	}
}

// buildFormAnswer 解析飞书表单回调的 form_value，支持多选 checker（choice_i）与可选附言（answer_text）。
func (g *Gateway) buildFormAnswer(questionID, raw string) (string, bool) {
	formName := "answer_form_" + safeFormName(questionID)
	checked, hasChoiceField, note, ok := parseQuestionFormValue(raw, formName)
	if !ok {
		return "", false
	}
	choices, multi, known := g.questionMeta(questionID)
	if hasChoiceField {
		if !known || !multi || len(choices) == 0 {
			log.Printf("lark question %s: rejecting choice form fields (known=%v multi=%v choices=%d)", questionID, known, multi, len(choices))
			return "", false
		}
		selected := make([]bool, len(choices))
		for idx := range checked {
			if idx < 0 || idx >= len(choices) {
				log.Printf("lark question %s: checked choice index %d out of range (%d)", questionID, idx, len(choices))
				return "", false
			}
			selected[idx] = true
		}
		ans := store.FormatMultiAnswer(choices, selected, note)
		if ans == "" {
			return "", false
		}
		return ans, true
	}
	if note == "" {
		return "", false
	}
	return note, true
}

func (g *Gateway) questionMeta(questionID string) (choices []string, multi bool, ok bool) {
	g.mu.Lock()
	qm, hit := g.qCards[questionID]
	g.mu.Unlock()
	if hit {
		return qm.choices, qm.multi, true
	}
	if snap, hit := g.host.QuestionSnapshot(questionID); hit {
		return snap.Choices, snap.Multi, true
	}
	return nil, false, false
}

// parseQuestionFormValue 兼容扁平与按精确 form 名嵌套的 form_value，校验 choice_i 索引与布尔值合法性。
func parseQuestionFormValue(raw, expectedFormName string) (checked map[int]bool, hasChoiceField bool, note string, ok bool) {
	var top map[string]any
	if err := json.Unmarshal([]byte(raw), &top); err != nil || len(top) == 0 {
		return nil, false, "", false
	}
	fields := top
	if !hasQuestionFormKeys(fields) {
		sub, isMap := top[expectedFormName].(map[string]any)
		if !isMap || !hasQuestionFormKeys(sub) {
			return nil, false, "", false
		}
		fields = sub
	}
	checked = map[int]bool{}
	for k, v := range fields {
		if k == "answer_text" {
			if v == nil {
				continue
			}
			s, isStr := v.(string)
			if !isStr {
				return nil, false, "", false
			}
			note = strings.TrimSpace(strings.Trim(s, "\uFEFF"))
			continue
		}
		if idxStr, found := strings.CutPrefix(k, "choice_"); found {
			hasChoiceField = true
			idx, err := strconv.Atoi(idxStr)
			if err != nil || idx < 0 {
				return nil, false, "", false
			}
			val, valid := parseFormBool(v)
			if !valid {
				return nil, false, "", false
			}
			if val {
				checked[idx] = true
			}
		}
	}
	return checked, hasChoiceField, note, true
}

func hasQuestionFormKeys(m map[string]any) bool {
	for k := range m {
		if k == "answer_text" || strings.HasPrefix(k, "choice_") {
			return true
		}
	}
	return false
}

func parseFormBool(v any) (val bool, ok bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		s := strings.TrimSpace(x)
		if strings.EqualFold(s, "true") {
			return true, true
		}
		if strings.EqualFold(s, "false") {
			return false, true
		}
	}
	return false, false
}

// OnQuestionAnswered 在问题被飞书、桌面或手机任意一端回答后，刷新飞书问答卡片为「已回答」或将飞书任务状态恢复为执行中。
func (g *Gateway) OnQuestionAnswered(questionID, answer string) {
	if g.onTaskQuestionAnswered(questionID) {
		return
	}
	g.mu.Lock()
	if g.patchingQ[questionID] {
		g.mu.Unlock()
		return
	}
	g.patchingQ[questionID] = true
	qm, ok := g.qCards[questionID]
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		delete(g.patchingQ, questionID)
		g.mu.Unlock()
	}()

	var storedCard store.LarkCard
	hasCard := false
	if c, err := g.host.GetCard("question", questionID); err == nil {
		storedCard, hasCard = c, true
	}
	if hasCard && storedCard.Status == "answered" {
		g.mu.Lock()
		delete(g.qCards, questionID)
		g.mu.Unlock()
		return
	}
	if !ok {
		// 热交接/重启后内存 qCards 为空：从持久化卡片表和问题记录兜底恢复，确保卡片能收拢
		if !hasCard || storedCard.CardMsgID == "" {
			return
		}
		bot, found := g.botByID(storedCard.BotID)
		if !found {
			return
		}
		effBot, _ := bot.EffectiveForChat(storedCard.ChatID)
		snap, _ := g.host.QuestionSnapshot(questionID)
		qm = questionMem{
			botID:     effBot.ID,
			chatID:    storedCard.ChatID,
			profile:   effBot.Profile,
			botName:   effBot.Name,
			agentName: g.execAgentLabel(snap.Execution, snap.Agent, effBot.Model, effBot.Effort),
			question:  snap.Body,
			choices:   snap.Choices,
			multi:     snap.Multi,
			cardMsgID: storedCard.CardMsgID,
		}
	}
	if qm.cardMsgID == "" {
		return
	}
	cardJSON := BuildQuestionCard(qm.botID, qm.botName, qm.agentName, questionID, qm.question, qm.choices, qm.multi, answer)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := g.client.PatchCard(ctx, qm.profile, qm.cardMsgID, cardJSON); err != nil {
		// Patch 失败保留 qCards 与 waiting 状态，允许后续重试或再次补刷
		return
	}
	g.mu.Lock()
	delete(g.qCards, questionID)
	g.mu.Unlock()
	if hasCard && storedCard.Status != "answered" {
		storedCard.Status = "answered"
		_ = g.host.SaveCard(storedCard)
	}
}

// CloseQuestionCardsForDiscussion 在飞书 /new 归档讨论前同步收拢该讨论所有挂起的问答卡片，避免残留可点击旧按钮。
func (g *Gateway) CloseQuestionCardsForDiscussion(discKey string) {
	g.CloseQuestionCardsForDiscussionWithLabel(discKey, "Reset by /new")
}

// CloseQuestionCardsForDiscussionWithLabel 同步收拢指定讨论所有挂起的问答卡片并回显本地化后的标签。
func (g *Gateway) CloseQuestionCardsForDiscussionWithLabel(discKey, label string) {
	if discKey == "" {
		return
	}
	g.mu.Lock()
	var qids []string
	for qid, qm := range g.qCards {
		if qm.discKey == discKey {
			qids = append(qids, qid)
		}
	}
	g.mu.Unlock()
	text := tr(label)
	for _, qid := range qids {
		g.OnQuestionAnswered(qid, text)
	}
}

func (g *Gateway) isPermNotifyFailed(execID string) bool {
	if execID == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.permNotifyFailed[execID]
}

func (g *Gateway) setPermNotifyFailed(execID string, failed bool) {
	if execID == "" {
		return
	}
	g.mu.Lock()
	if failed {
		if g.permNotifyFailed == nil {
			g.permNotifyFailed = map[string]bool{}
		}
		g.permNotifyFailed[execID] = true
	} else {
		delete(g.permNotifyFailed, execID)
	}
	g.mu.Unlock()
}

// WatchPermission 供 Daemon 的 permissionHub 调用：判断终端是否属于启用了审批的飞书绑定，若是则推送审批卡并返回 true。
// 若配置了专属审批群（bot.ApprovalChatID），审批卡统一发往专属审批群且不打扰原会话；原会话通过进度卡显示等待状态。
func (g *Gateway) WatchPermission(req PermNotice) bool {
	binding, ok := g.host.BindingByTerminal(req.TerminalID)
	if !ok || binding.PermissionMode == PermSkip {
		return false
	}
	bot, ok := g.botByID(binding.BotID)
	if !ok || !bot.Enabled || bot.IsUserMode() {
		return false
	}
	effBot, _ := bot.EffectiveForChat(binding.ChatID)
	wsLabel := g.workspaceLabel(binding.WorkspaceID)
	model, effort := req.Model, req.Effort
	if model == "" {
		model = effBot.Model
		if effort == "" {
			effort = effBot.Effort
		}
	}
	agentLabel := FormatModelLabel(req.Agent, model, effort)
	approvalChatID := bot.EffectiveApprovalChatID()
	toInbox := approvalChatID != ""
	if strings.EqualFold(binding.ChatType, "task") && !toInbox {
		// 飞书任务会话没有 IM chat_id，未配置专属审批群时绝不可拿 task:<guid> 调 IM SendCard。
		return false
	}
	deliveryChatID := binding.ChatID
	if toInbox {
		deliveryChatID = approvalChatID
	}
	originChatName := effBot.Name
	if strings.EqualFold(binding.ChatType, "task") {
		guid, _ := ParseTaskChatID(binding.ChatID)
		originChatName = fmt.Sprintf("Feishu Task (%s)", shortTaskGUID(guid))
	} else if binding.ChatType == "group" {
		if cached := g.CachedChatName(bot.Profile, binding.ChatID); cached != "" {
			originChatName = cached
		}
	} else if strings.EqualFold(binding.ChatType, "p2p") && !binding.IsOwner {
		if caller := strings.TrimSpace(req.CallerOpenID); caller != "" {
			originChatName = fmt.Sprintf("%s (%s)", tr("External DM"), caller)
		} else {
			originChatName = tr("External DM")
		}
	}
	cardInput := PermissionCardInput{
		BotID:           effBot.ID,
		BotName:         effBot.Name,
		AgentName:       agentLabel,
		WSLabel:         wsLabel,
		WorkDir:         req.Workspace,
		OriginChatName:  originChatName,
		Trust:           req.Trust,
		PermID:          req.ID,
		Tool:            req.Tool,
		Summary:         req.Summary,
		BlockedSegments: req.BlockedSegments,
		RuleLabel:       req.RuleLabel,
		AllowRound:      req.AllowRoundEligible,
	}
	cardJSON := BuildPermissionCardV2(cardInput)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var cardMsgID string
	sentTopic, sentRoot := "", ""
	if !toInbox && binding.ChatType == "group" {
		// 按发起审批的 worker 找它自己这一轮，多角色并行时审批卡才能准确跟随原触发消息（主聊天流或原话题）
		snap, ok := ExecSnap{}, false
		if tf, has := g.host.(terminalExecFinder); has {
			snap, ok = tf.ExecutionForTerminal(req.TerminalID)
		} else {
			snap, ok = g.host.ActiveExecutionFor(binding.DiscussionKey)
		}
		if ok && snap.ID != "" {
			var replyTo string
			var inThread bool
			haveActive := false
			g.mu.Lock()
			if ac := g.activeCards[snap.ID]; ac != nil {
				haveActive = true
				replyTo, sentTopic, sentRoot, inThread = ac.replyTo, ac.topic, ac.rootID, ac.inThread
			}
			g.mu.Unlock()
			if !haveActive {
				if ec, err := g.host.GetCard("exec", snap.ID); err == nil {
					if ec.ReplyTo != "" {
						replyTo = ec.ReplyTo
					}
					if ec.ThreadID != "" {
						sentTopic = ec.ThreadID
						inThread = true
					}
				}
			}
			if replyTo != "" {
				if sentID, rerr := g.client.ReplyCard(ctx, effBot.Profile, replyTo, inThread, cardJSON); rerr == nil && sentID != "" {
					cardMsgID = sentID
					if !inThread {
						sentTopic, sentRoot = "", ""
					} else if sentRoot == "" {
						sentRoot = replyTo
					}
				}
			}
		}
	}
	if cardMsgID == "" {
		sentTopic, sentRoot = "", ""
		var err error
		cardMsgID, err = g.client.SendCard(ctx, effBot.Profile, deliveryChatID, cardJSON)
		if err != nil || cardMsgID == "" {
			log.Printf("lark bot %s: send permission card to %s: %v", effBot.Name, deliveryChatID, err)
			g.setPermNotifyFailed(req.ExecID, true)
			return false
		}
	}
	g.setPermNotifyFailed(req.ExecID, false)
	if !toInbox {
		g.markChatInterleaved(binding.ChatID, sentTopic, sentRoot, "")
	}
	_ = g.host.SaveCard(store.LarkCard{
		Kind: "perm", RefID: req.ID, BotID: effBot.ID, ChatID: deliveryChatID,
		CardMsgID: cardMsgID, DiscussionKey: binding.DiscussionKey, Status: "waiting",
	})
	if ps, ok := g.host.(permStore); ok {
		_ = ps.SavePermRequest(store.LarkPermRequest{
			PermID:          req.ID,
			ExecID:          req.ExecID,
			BotID:           effBot.ID,
			OriginChatID:    binding.ChatID,
			OriginChatName:  originChatName,
			CallerOpenID:    req.CallerOpenID,
			Trust:           req.Trust,
			AgentName:       agentLabel,
			WSLabel:         wsLabel,
			WorkDir:         req.Workspace,
			Tool:            req.Tool,
			Summary:         req.Summary,
			BlockedSegments: req.BlockedSegments,
			RuleLabel:       req.RuleLabel,
			AllowRound:      req.AllowRoundEligible,
			State:           "waiting",
		})
		_ = ps.SavePermDelivery(store.LarkPermDelivery{
			PermID:         req.ID,
			DeliveryChatID: deliveryChatID,
			CardMsgID:      cardMsgID,
			ApproverOpenID: g.ownerOpenIDForBot(effBot),
			PatchState:     "sent",
		})
	}
	g.mu.Lock()
	g.activePerms[req.ID] = &activePerm{
		botID:           effBot.ID,
		execID:          req.ExecID,
		profile:         effBot.Profile,
		botName:         effBot.Name,
		originChatName:  originChatName,
		trust:           req.Trust,
		agentName:       agentLabel,
		wsLabel:         wsLabel,
		workDir:         req.Workspace,
		tool:            req.Tool,
		summary:         req.Summary,
		blockedSegments: append([]string(nil), req.BlockedSegments...),
		ruleLabel:       req.RuleLabel,
		allowRound:      req.AllowRoundEligible,
		cardMsgID:       cardMsgID,
	}
	g.mu.Unlock()
	return true
}

// PermissionResolved 在审批被飞书、手机、桌面键入或超时解决后刷新飞书审批卡片，并持久化终态与执行有界重试。
func (g *Gateway) PermissionResolved(permID, behavior, source string) {
	g.mu.Lock()
	ap, ok := g.activePerms[permID]
	delete(g.activePerms, permID)
	g.mu.Unlock()
	if ok && ap.execID != "" {
		g.setPermNotifyFailed(ap.execID, false)
	}

	var profile, cardJSON string
	var cardMsgIDs []string
	addCardID := func(id string) {
		id = strings.TrimSpace(id)
		if id != "" && !slices.Contains(cardMsgIDs, id) {
			cardMsgIDs = append(cardMsgIDs, id)
		}
	}
	if ok && ap.cardMsgID != "" {
		addCardID(ap.cardMsgID)
		profile = ap.profile
		cardJSON = BuildPermissionCardV2(PermissionCardInput{
			BotID:            ap.botID,
			BotName:          ap.botName,
			AgentName:        ap.agentName,
			WSLabel:          ap.wsLabel,
			WorkDir:          ap.workDir,
			OriginChatName:   ap.originChatName,
			Trust:            ap.trust,
			PermID:           permID,
			Tool:             ap.tool,
			Summary:          ap.summary,
			BlockedSegments:  ap.blockedSegments,
			RuleLabel:        ap.ruleLabel,
			AllowRound:       ap.allowRound,
			ResolvedBehavior: behavior,
			ResolvedSource:   source,
		})
	}

	status := behavior
	if status == "" {
		status = source
	}
	if status == "" {
		status = "resolved"
	}

	if ps, hasPS := g.host.(permStore); hasPS {
		decidedBy := ""
		if ok {
			decidedBy = ap.decidedBy
		}
		if pr, err := ps.GetPermRequest(permID); err == nil {
			if pr.ExecID != "" {
				g.setPermNotifyFailed(pr.ExecID, false)
			}
			if cardJSON == "" {
				if bot, found := g.botByID(pr.BotID); found {
					effBot, _ := bot.EffectiveForChat(pr.OriginChatID)
					profile = effBot.Profile
					cardJSON = BuildPermissionCardV2(PermissionCardInput{
						BotID:            effBot.ID,
						BotName:          effBot.Name,
						AgentName:        pr.AgentName,
						WSLabel:          pr.WSLabel,
						WorkDir:          pr.WorkDir,
						OriginChatName:   pr.OriginChatName,
						Trust:            pr.Trust,
						PermID:           permID,
						Tool:             pr.Tool,
						Summary:          pr.Summary,
						BlockedSegments:  pr.BlockedSegments,
						RuleLabel:        pr.RuleLabel,
						AllowRound:       pr.AllowRound,
						ResolvedBehavior: behavior,
						ResolvedSource:   source,
					})
				}
			}
			_ = ps.UpdatePermRequestDecision(permID, status, decidedBy, source)
		}
		if deliveries, err := ps.ListPermDeliveries(permID); err == nil {
			for _, d := range deliveries {
				addCardID(d.CardMsgID)
			}
		}
	}

	stored, hasStored := store.LarkCard{}, false
	if sc, err := g.host.GetCard("perm", permID); err == nil {
		stored, hasStored = sc, true
		addCardID(sc.CardMsgID)
		if cardJSON == "" && sc.CardMsgID != "" {
			if bot, found := g.botByID(sc.BotID); found {
				effBot, _ := bot.EffectiveForChat(sc.ChatID)
				profile = effBot.Profile
				cardJSON = BuildPermissionCardWithContext(effBot.ID, effBot.Name, "", "", "", permID, "", "", "", behavior, source)
			}
		}
	}
	if hasStored {
		stored.Status = status
		stored.ActedAction = source
		_ = g.host.SaveCard(stored)
	}
	// 异步执行卡片 Patch 与有界重试，避免阻塞 agent 工具审批钩子返回；
	// 在启动协程前快照退避表，避免与并发修改退避配置的单测产生数据竞争。
	if profile != "" && cardJSON != "" && len(cardMsgIDs) > 0 {
		baseCtx := g.backgroundCtx()
		waits := permPatchRetryWaits
		for _, mid := range cardMsgIDs {
			go g.patchPermissionCardWithRetry(baseCtx, waits, profile, mid, cardJSON)
		}
	}
}

func (g *Gateway) patchPermissionCardWithRetry(baseCtx context.Context, waits []time.Duration, profile, cardMsgID, cardJSON string) error {
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	var lastErr error
	for attempt := 0; attempt <= len(waits); attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(waits[attempt-1])
			select {
			case <-baseCtx.Done():
				timer.Stop()
				return baseCtx.Err()
			case <-timer.C:
			}
		}
		if err := baseCtx.Err(); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(baseCtx, 10*time.Second)
		err := g.client.PatchCard(ctx, profile, cardMsgID, cardJSON)
		cancel()
		if err == nil {
			return nil
		}
		lastErr = err
	}
	return lastErr
}

// closeStalePermissionCard 在重复/过期/跨端并发的飞书审批回调到达时，把残留卡片原地刷新为终态。
// 优先按 permID 从持久化 permStore 读取来源与完整命令上下文，不依赖点击回调所在的 chatID。
func (g *Gateway) closeStalePermissionCard(ctx context.Context, bot BotConfig, chatID, evMsgID, permID, behavior, source, decidedBy string) {
	g.mu.Lock()
	ap, hasActive := g.activePerms[permID]
	delete(g.activePerms, permID)
	g.mu.Unlock()

	stored, hasStored := store.LarkCard{}, false
	if sc, err := g.host.GetCard("perm", permID); err == nil {
		stored, hasStored = sc, true
	}

	var storedReq store.LarkPermRequest
	hasPermReq := false
	if ps, hasPS := g.host.(permStore); hasPS {
		if pr, err := ps.GetPermRequest(permID); err == nil {
			storedReq, hasPermReq = pr, true
		}
	}

	// 若内存活跃态已移除且持久化记录已处于终态，说明 PermissionResolved 已用完整上下文收口，
	// 直接跳过空字段二次 Patch，避免把工具名、目录与命令摘要清空。
	if !hasActive && ((hasPermReq && storedReq.State != "" && storedReq.State != "waiting") || (hasStored && stored.Status != "" && stored.Status != "waiting")) {
		return
	}

	originChatID := chatID
	if hasPermReq && storedReq.OriginChatID != "" {
		originChatID = storedReq.OriginChatID
	}
	effBot, _ := bot.EffectiveForChat(originChatID)
	cardMsgID := ""
	var cardJSON string
	profile := effBot.Profile
	if hasActive && ap.cardMsgID != "" {
		cardMsgID = ap.cardMsgID
		profile = ap.profile
		cardJSON = BuildPermissionCardV2(PermissionCardInput{
			BotID:            ap.botID,
			BotName:          ap.botName,
			AgentName:        ap.agentName,
			WSLabel:          ap.wsLabel,
			WorkDir:          ap.workDir,
			OriginChatName:   ap.originChatName,
			Trust:            ap.trust,
			PermID:           permID,
			Tool:             ap.tool,
			Summary:          ap.summary,
			BlockedSegments:  ap.blockedSegments,
			RuleLabel:        ap.ruleLabel,
			AllowRound:       ap.allowRound,
			ResolvedBehavior: behavior,
			ResolvedSource:   source,
		})
	} else if hasPermReq {
		if hasStored && stored.CardMsgID != "" {
			cardMsgID = stored.CardMsgID
		} else {
			cardMsgID = evMsgID
		}
		if cardMsgID != "" {
			cardJSON = BuildPermissionCardV2(PermissionCardInput{
				BotID:            effBot.ID,
				BotName:          effBot.Name,
				AgentName:        storedReq.AgentName,
				WSLabel:          storedReq.WSLabel,
				WorkDir:          storedReq.WorkDir,
				OriginChatName:   storedReq.OriginChatName,
				Trust:            storedReq.Trust,
				PermID:           permID,
				Tool:             storedReq.Tool,
				Summary:          storedReq.Summary,
				BlockedSegments:  storedReq.BlockedSegments,
				RuleLabel:        storedReq.RuleLabel,
				AllowRound:       storedReq.AllowRound,
				ResolvedBehavior: behavior,
				ResolvedSource:   source,
			})
		}
	} else {
		if hasStored && stored.CardMsgID != "" {
			cardMsgID = stored.CardMsgID
		} else {
			cardMsgID = evMsgID
		}
		if cardMsgID != "" {
			cardJSON = BuildPermissionCardWithContext(effBot.ID, effBot.Name, "", "", "", permID, "", "", "", behavior, source)
		}
	}
	if cardMsgID != "" && cardJSON != "" {
		_ = g.client.PatchCard(ctx, profile, cardMsgID, cardJSON)
	}
	status := behavior
	if status == "" {
		status = source
	}
	if status == "" {
		status = "resolved"
	}
	if hasPermReq {
		if ps, hasPS := g.host.(permStore); hasPS {
			if decidedBy == "" && hasActive {
				decidedBy = ap.decidedBy
			}
			_ = ps.UpdatePermRequestDecision(permID, status, decidedBy, source)
		}
	}
	if hasStored {
		stored.Status = status
		stored.ActedAction = source
		_ = g.host.SaveCard(stored)
	}
}

func (g *Gateway) replyNotice(ctx context.Context, bot BotConfig, msgID string, inThread bool, title, template, body string) {
	card := BuildNoticeCard(title, template, body)
	_, _ = g.client.ReplyCard(ctx, bot.Profile, msgID, inThread, card)
}

func (g *Gateway) markChatInterleaved(chatID, topic, rootID, excludeExecID string) {
	if chatID == "" {
		return
	}
	g.mu.Lock()
	g.markChatInterleavedLocked(chatID, topic, rootID, excludeExecID)
	g.mu.Unlock()
}

func (g *Gateway) markChatInterleavedLocked(chatID, topic, rootID, excludeExecID string) {
	for id, ac := range g.activeCards {
		if id == excludeExecID || ac.chatID != chatID {
			continue
		}
		if ac.inThread {
			if topic == "" {
				continue
			}
			matchID := func(v string) bool {
				return v != "" && (v == ac.topic || v == ac.rootID || v == ac.replyTo)
			}
			if matchID(topic) || matchID(rootID) {
				ac.interleaved = true
			}
			continue
		}
		if topic == "" {
			ac.interleaved = true
		}
	}
}

func interleavedReplyNotice(outcome, promptBrief string) string {
	var base string
	switch outcome {
	case "failed", "error", "interrupted":
		base = tr("Execution failed — tap the quote above for details")
	case "stopped", "cancelled":
		base = tr("Execution stopped — tap the quote above for details")
	default:
		base = tr("Replied above — tap the quote to view the full result")
	}
	if promptBrief == "" {
		return base
	}
	return base + " — " + promptBrief
}

// summarizePromptBrief 从用户提问正文提取一行简短摘要，去掉图片占位与多余空白，供底部引用提醒区分多条并行/历史问题。
func summarizePromptBrief(body string, maxRunes int) string {
	s := strings.TrimSpace(body)
	if s == "" || maxRunes <= 0 {
		return ""
	}
	// 只去掉飞书图片占位（如 ![Image](img_v3_...)），不误伤用户讨论的普通 Markdown 语法
	for {
		start := strings.Index(s, "![Image](img_")
		if start < 0 {
			break
		}
		end := strings.IndexByte(s[start+len("![Image](img_"):], ')')
		if end < 0 {
			break
		}
		s = s[:start] + " " + s[start+len("![Image](img_")+end+1:]
	}
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes-1]) + "…"
}

func (g *Gateway) canUpdateProgressInPlace(bot BotConfig, binding store.LarkBinding, ac *activeCard, progressMsgID string, inThread bool, topic string) bool {
	if progressMsgID == "" {
		return false
	}
	g.mu.Lock()
	interleaved := ac != nil && ac.interleaved
	g.mu.Unlock()
	if interleaved {
		return false
	}
	// 兜底向飞书查最新未撤回消息，覆盖未开全群消息权限的群聊普通发言及 daemon 重启场景
	qctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var msgs []FetchedMessage
	var err error
	checked := false
	if inThread {
		if tf, ok := g.client.(threadMessageFetcher); ok && topic != "" {
			msgs, err = tf.ListRecentThreadMessages(qctx, bot.Profile, topic, 5)
			checked = err == nil
		}
	} else if mf, ok := g.client.(messageContextFetcher); ok && binding.ChatID != "" {
		msgs, err = mf.ListRecentMessages(qctx, bot.Profile, binding.ChatID, 5)
		checked = err == nil
	}
	// 远端查询期间可能并发收到了本地插队消息，再次在锁内复核
	g.mu.Lock()
	interleaved = ac != nil && ac.interleaved
	g.mu.Unlock()
	if interleaved {
		return false
	}
	if checked {
		for _, m := range msgs {
			if m.Deleted || m.MessageID == "" || m.MsgType == "system" {
				continue
			}
			return m.MessageID == progressMsgID
		}
	}
	// 群聊若远端查询明确报错（如无历史消息权限），可能漏看同事未 @ 的发言，保守发新卡；
	// 单聊机器人必收全部消息，本地未插队即可原地更新。
	if err != nil && binding.ChatType == "group" {
		return false
	}
	return ac != nil
}

func (g *Gateway) execAgentLabel(execID, fallbackAgent, fallbackModel, fallbackEffort string) string {
	agentName, model, effort := fallbackAgent, fallbackModel, fallbackEffort
	if execID != "" && g.host != nil {
		if snap, ok := g.host.ExecutionSnapshot(execID); ok {
			if snap.Agent != "" {
				if snap.Agent != agentName {
					// 路由到了与默认绑定不同引擎的角色，不再回退默认机器人的 model/effort
					model, effort = "", ""
				}
				agentName = snap.Agent
			}
			if snap.Model != "" {
				model = snap.Model
				effort = snap.Effort
			} else if snap.Effort != "" {
				effort = snap.Effort
			}
		}
	}
	return FormatModelLabel(agentName, model, effort)
}

func (g *Gateway) workspaceLabel(wsID string) string {
	for _, w := range g.host.Workspaces() {
		if w.ID == wsID {
			return w.Label
		}
	}
	return wsID
}

func (g *Gateway) sendLongMarkdownFile(ctx context.Context, bot BotConfig, chatID, execID, body string) {
	dir, err := os.MkdirTemp("", "posse-lark-md-*")
	if err != nil {
		return
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "reply-"+execID+".md")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		return
	}
	_ = g.client.SendFile(ctx, bot.Profile, chatID, p)
}

func (g *Gateway) queuedBehindExecID(discKey, execID string) string {
	if discKey == "" || execID == "" {
		return ""
	}
	active, ok := g.host.ActiveExecutionFor(discKey)
	if !ok || active.ID == "" || active.ID == execID {
		return ""
	}
	return active.ID
}

func (g *Gateway) getDebounceWindow() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.debounceWindow
}

func isDebounceableTextEvent(ev MessageEvent, body string) bool {
	if body == "" {
		return false
	}
	return ev.MessageType == "" || ev.MessageType == "text"
}

// isPureEmojiReaction 判断免 @ 群纯文本是否仅由飞书内置表情标记（如 [泣不成声]、[赞]）或纯 Unicode emoji 组成。
func isPureEmojiReaction(body string) bool {
	rs := []rune(strings.TrimSpace(body))
	if len(rs) == 0 {
		return false
	}
	tokens := 0
	for i := 0; i < len(rs); {
		r := rs[i]
		if unicode.IsSpace(r) {
			i++
			continue
		}
		if r == '[' {
			end := -1
			for j := i + 1; j < len(rs); j++ {
				if rs[j] == ']' {
					end = j
					break
				}
				if rs[j] == '[' || unicode.IsSpace(rs[j]) || (!unicode.IsLetter(rs[j]) && !unicode.IsDigit(rs[j])) {
					return false
				}
			}
			if end < 0 {
				return false
			}
			innerLen := end - i - 1
			if innerLen == 0 || innerLen > 12 {
				return false
			}
			tokens++
			i = end + 1
			continue
		}
		if isReactionSymbolRune(r) {
			tokens++
			i++
			continue
		}
		return false
	}
	return tokens > 0
}

func isReactionSymbolRune(r rune) bool {
	if unicode.Is(unicode.So, r) {
		return true
	}
	switch {
	case r == 0xFE0E || r == 0xFE0F || r == 0x200D || r == 0x20E3:
		return true
	case r >= 0x1F3FB && r <= 0x1F3FF: // Emoji 肤色修饰符
		return true
	case r >= 0x1F1E6 && r <= 0x1F1FF: // 国旗区域指示符
		return true
	}
	return false
}

const groupTriageSenderPrefix = "\x00triage:"

func groupTriageDebounceKey(botID, chatID, topic string) stagedKey {
	return stagedKey{
		botID:    botID,
		chatID:   chatID,
		senderID: groupTriageSenderPrefix + topic,
	}
}

func (g *Gateway) isChatBusy(botID, chatID string) bool {
	if g.host == nil || botID == "" || chatID == "" {
		return false
	}
	binding, err := g.host.ActiveBinding(botID, chatID)
	if err != nil || !binding.Active || binding.DiscussionKey == "" {
		return false
	}
	_, busy := g.host.ActiveExecutionFor(binding.DiscussionKey)
	return busy
}

func (g *Gateway) debounceDelaysLocked(silentTriage, busy bool) (window, maxWait time.Duration) {
	window = g.debounceWindow
	maxWait = g.debounceMax
	if maxWait <= 0 {
		maxWait = maxInboundDebounce
	}
	if silentTriage && g.triageDebounceWindow > 0 {
		if g.triageDebounceWindow > window {
			window = g.triageDebounceWindow
		}
		tMax := g.triageDebounceMax
		if tMax <= 0 {
			tMax = maxTriageDebounce
		}
		if tMax > maxWait {
			maxWait = tMax
		}
	}
	if busy && g.busyDebounceWindow > 0 {
		if g.busyDebounceWindow > window {
			window = g.busyDebounceWindow
		}
		bMax := g.busyDebounceMax
		if bMax <= 0 {
			bMax = maxBusyDebounce
		}
		if bMax > maxWait {
			maxWait = bMax
		}
	}
	if maxWait < window {
		maxWait = window
	}
	return window, maxWait
}

func (g *Gateway) enqueueTextDebounce(bot BotConfig, ev MessageEvent, topic string, inThread bool, body string, silentTriage, botSender bool) {
	g.enqueueTextDebounceWithPrefetched(bot, ev, topic, inThread, body, silentTriage, botSender, nil)
}

func (g *Gateway) enqueueTextDebounceWithPrefetched(bot BotConfig, ev MessageEvent, topic string, inThread bool, body string, silentTriage, botSender bool, prefetched *FetchedMessage) {
	owner := g.ownerOpenIDForBot(bot)
	isOwner := !botSender && !bot.IsUserMode() && owner != "" && ev.SenderID == owner
	// 在加 g.mu 前探测会话是否正忙，避免持锁调用 Host 引发锁反转。
	busy := g.isChatBusy(bot.ID, ev.ChatID)
	now := g.now()

	personalKey := stagedKey{
		botID:    bot.ID,
		chatID:   ev.ChatID,
		senderID: ev.SenderID,
	}
	groupKey := groupTriageDebounceKey(bot.ID, ev.ChatID, topic)
	wantGroupTriage := silentTriage && ev.ChatType == "group" && !bot.IsUserMode() && !botSender && !isOwner

	// 显式 @ 机器人的消息入桶前：若同群同话题的群体静默分流桶中仅有自己且无冲突引用，则合入个人桶；
	// 否则先同步刷出群体桶以严格保持发言先后顺序。
	// 主人发出的普通免 @ 群聊（silentTriage=true）走自己的个人防抖桶，不提前打断同事的群体静默分流攒批。
	var carryItems []debounceItem
	var carryParent string
	var carryFirstAt time.Time
	if !silentTriage && ev.ChatType == "group" && !bot.IsUserMode() && !botSender {
		if gprev := g.takeOrFlushGroupTriageBefore(context.Background(), bot.ID, ev.ChatID, topic, ev.SenderID, ev.ParentID); gprev != nil {
			carryItems = append(carryItems, gprev.items...)
			carryParent = gprev.ev.ParentID
			carryFirstAt = gprev.firstAt
		}
	}

	g.mu.Lock()
	key := personalKey
	isGroupBucket := false
	if wantGroupTriage {
		// 若该发送者刚刚发过显式 @（个人桶仍在防抖等待中）且无冲突引用，后续无 @ 补充直接并入个人桶。
		if pb := g.debounced[personalKey]; pb != nil && (ev.ParentID == "" || pb.ev.ParentID == "" || pb.ev.ParentID == ev.ParentID) {
			key = personalKey
		} else {
			key = groupKey
			isGroupBucket = true
		}
	}

	effectiveParent := cmp.Or(ev.ParentID, carryParent)
	b := g.debounced[key]
	// 短时间内显式引用回复两条不同消息（如连续引用两条报障单）：先同步派发完前一批次，再单独缓冲新消息，确保严格有序且不合并；
	// 若前一条未带 ParentID 而后续补发带 ParentID，允许对称合并并保留该 ParentID。
	for b != nil && effectiveParent != "" && b.ev.ParentID != "" && b.ev.ParentID != effectiveParent {
		if b.timer != nil {
			b.timer.Stop()
		}
		delete(g.debounced, key)
		prevCtx := g.parentCtx
		prevSnap := b.snapshot()
		g.mu.Unlock()
		g.dispatchDebouncedBatch(prevCtx, prevSnap)
		g.mu.Lock()
		b = g.debounced[key]
	}

	item := debounceItem{
		ev:       ev,
		body:     body,
		msgID:    ev.MsgID(),
		senderID: ev.SenderID,
	}
	if b == nil {
		items := make([]debounceItem, 0, len(carryItems)+1)
		items = append(items, carryItems...)
		items = append(items, item)
		firstAt := now
		if !carryFirstAt.IsZero() && carryFirstAt.Before(firstAt) {
			firstAt = carryFirstAt
		}
		evCopy := ev
		if evCopy.ParentID == "" && carryParent != "" {
			evCopy.ParentID = carryParent
		}
		b = &debounceBatch{
			bot:          bot,
			ev:           evCopy,
			topic:        topic,
			inThread:     inThread,
			items:        items,
			firstAt:      firstAt,
			lastAt:       now,
			silentTriage: silentTriage,
			botSender:    botSender,
			groupTriage:  isGroupBucket,
			busyHeld:     busy && g.busyDebounceWindow > 0,
			prefetched:   prefetched,
		}
		g.debounced[key] = b
	} else {
		if b.timer != nil {
			b.timer.Stop()
		}
		firstParent := b.ev.ParentID
		if firstParent == "" {
			firstParent = carryParent
		}
		b.bot = bot
		b.ev = ev
		if b.ev.ParentID == "" && firstParent != "" {
			b.ev.ParentID = firstParent
		}
		b.topic = topic
		b.inThread = inThread
		if len(carryItems) > 0 {
			b.items = append(b.items, carryItems...)
		}
		b.items = append(b.items, item)
		b.lastAt = now
		b.silentTriage = b.silentTriage && silentTriage
		b.botSender = b.botSender || botSender
		if busy && g.busyDebounceWindow > 0 {
			b.busyHeld = true
		}
		if prefetched != nil {
			b.prefetched = prefetched
		}
	}

	window, maxWait := g.debounceDelaysLocked(b.silentTriage, busy)
	b.seq++
	seq := b.seq
	wait := window
	if elapsed := now.Sub(b.firstAt); elapsed+wait > maxWait {
		wait = maxWait - elapsed
		if wait < 0 {
			wait = 0
		}
	}
	target := b
	k := key
	b.timer = time.AfterFunc(wait, func() {
		g.flushDebounced(k, target, seq)
	})
	g.mu.Unlock()
}

// takeOrFlushGroupTriageBefore 在显式 @ 或非防抖消息到来前处理同群同话题的群体静默分流桶：
// 若桶内全部是同一发送者且无冲突 ParentID，直接摘出合并前置；否则先同步刷出群体桶保证发言顺序。
func (g *Gateway) takeOrFlushGroupTriageBefore(ctx context.Context, botID, chatID, topic, senderID, parentID string) *debounceBatch {
	gkey := groupTriageDebounceKey(botID, chatID, topic)
	g.mu.Lock()
	gb := g.debounced[gkey]
	if gb == nil {
		g.mu.Unlock()
		return nil
	}
	delete(g.debounced, gkey)
	if gb.timer != nil {
		gb.timer.Stop()
	}
	singleSender, ok := gb.singleSenderID()
	canAbsorb := ok && singleSender != "" && singleSender == senderID &&
		(parentID == "" || gb.ev.ParentID == "" || gb.ev.ParentID == parentID)
	if canAbsorb {
		g.mu.Unlock()
		return gb
	}
	flushCtx := g.parentCtx
	if flushCtx == nil {
		flushCtx = ctx
	}
	snap := gb.snapshot()
	g.mu.Unlock()
	g.dispatchDebouncedBatch(flushCtx, snap)
	return nil
}

func (g *Gateway) flushDebounced(key stagedKey, target *debounceBatch, seq uint64) {
	g.mu.Lock()
	if g.debounced[key] != target || target.seq != seq {
		g.mu.Unlock()
		return
	}
	delete(g.debounced, key)
	ctx := g.parentCtx
	snap := target.snapshot()
	g.mu.Unlock()

	g.dispatchDebouncedBatch(ctx, snap)
}

// onDiscussionRoundFinished 在某轮讨论执行结束后触发：
// 若对应飞书会话仍有因“忙时攒批”而延后等待的防抖批次，则立即按闲时窗口收口（已静默够久则立刻刷出）。
func (g *Gateway) onDiscussionRoundFinished(discKey, finishedExecID string) {
	if g.host == nil || discKey == "" {
		return
	}
	binding, err := g.host.BindingByDiscussion(discKey)
	if err != nil || !binding.Active || binding.BotID == "" || binding.ChatID == "" {
		return
	}
	if active, ok := g.host.ActiveExecutionFor(discKey); ok && active.ID != "" && active.ID != finishedExecID {
		return
	}

	type readyEntry struct {
		firstAt time.Time
		snap    debounceSnapshot
	}
	now := g.now()
	var ready []readyEntry

	g.mu.Lock()
	ctx := g.parentCtx
	if ctx == nil {
		ctx = g.stopCtx
	}
	for k, b := range g.debounced {
		if k.botID != binding.BotID || k.chatID != binding.ChatID || !b.busyHeld {
			continue
		}
		b.busyHeld = false
		idleWin, idleMax := g.debounceDelaysLocked(b.silentTriage, false)
		remIdle := idleWin - now.Sub(b.lastAt)
		remMax := idleMax - now.Sub(b.firstAt)
		rem := remIdle
		if remMax < rem {
			rem = remMax
		}
		if b.timer != nil {
			b.timer.Stop()
		}
		if rem <= 0 {
			delete(g.debounced, k)
			ready = append(ready, readyEntry{firstAt: b.firstAt, snap: b.snapshot()})
			continue
		}
		b.seq++
		seq := b.seq
		keyCopy := k
		target := b
		b.timer = time.AfterFunc(rem, func() {
			g.flushDebounced(keyCopy, target, seq)
		})
	}
	g.mu.Unlock()

	if len(ready) == 0 {
		return
	}
	sort.Slice(ready, func(i, j int) bool {
		return ready[i].firstAt.Before(ready[j].firstAt)
	})
	go func() {
		for _, r := range ready {
			g.dispatchDebouncedBatch(ctx, r.snap)
		}
	}()
}

func anyItemMentionsBot(bot BotConfig, ident BotIdentity, items []debounceItem) bool {
	for _, it := range items {
		if isMentioningBot(bot, ident, it.ev) {
			return true
		}
	}
	return false
}

func (g *Gateway) dispatchDebouncedBatch(ctx context.Context, snap debounceSnapshot) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil || len(snap.items) == 0 {
		return
	}
	bot := snap.bot
	ev := snap.ev
	topic := snap.topic
	inThread := snap.inThread
	silentTriage := snap.silentTriage
	botSender := snap.botSender
	prefetched := snap.prefetched

	// 派发前严格复查最新机器人与群策略：机器人被删除、禁用、换 profile、关闭免 @ 或收紧白名单时，丢弃旧批次
	latest, ok := g.botByID(bot.ID)
	if !ok || !latest.Enabled || latest.Profile != bot.Profile {
		return
	}
	if latest.IsUserMode() {
		if _, bound := latest.ChatOverrideOf(ev.ChatID); !bound {
			return
		}
		// 若同事消息在防抖或忙时攒批期间本人已手打接管群聊，直接跳过不再派发。
		selfID, _ := g.userSelfFilterIDs(latest.ID, ev.ChatID)
		if (selfID == "" || ev.SenderID != selfID) && !snap.firstAt.IsZero() && g.humanSpokeSince(latest.ID, ev.ChatID, snap.firstAt) {
			return
		}
		effBot, _ := latest.EffectiveForChat(ev.ChatID)
		body, msgIDs := joinSingleSenderItems(snap.items)
		var bm *dispatchBatchMeta
		if !snap.firstAt.IsZero() {
			bm = &dispatchBatchMeta{startedAt: snap.firstAt}
		}
		g.dispatchMessageWithBatch(ctx, effBot, BotIdentity{}, ev, topic, inThread, body, silentTriage, false, false, msgIDs, prefetched, bm)
		return
	}

	owner := g.ownerOpenIDForBot(latest)
	if snap.groupTriage {
		g.dispatchGroupTriageBatch(ctx, latest, owner, snap)
		return
	}

	var effBot BotConfig
	var noMention bool
	senderNoMention := false
	if strings.EqualFold(ev.ChatType, "p2p") {
		if botSender {
			return
		}
		var allowed bool
		effBot, allowed, _ = latest.EffectiveForP2P(ev.SenderID, owner)
		if !allowed {
			return
		}
	} else {
		effBot, noMention = latest.EffectiveForChat(ev.ChatID)
		if botSender {
			if ev.ChatType != "group" || !noMention || !effBot.AllowsBotTrigger(ev.SenderID, ev.ChatID) {
				return
			}
			senderNoMention = effBot.AllowsNoMention(ev.SenderID, owner, true)
		} else {
			if !effBot.AllowsTrigger(ev.SenderID, owner, ev.ChatID) {
				return
			}
			senderNoMention = noMention && effBot.AllowsNoMention(ev.SenderID, owner, false)
		}
	}
	var ident BotIdentity
	if ev.ChatType == "group" && (!senderNoMention || botSender) {
		ident = g.botIdentity(ctx, latest.ID, latest.Profile)
		if ctx.Err() != nil {
			return
		}
		// 身份刷新可能等待外部 CLI，返回后再次复查最新配置、owner 与群策略，防止等待期间被禁用/换 profile/收紧白名单
		latest, ok = g.botByID(bot.ID)
		if !ok || !latest.Enabled || latest.Profile != bot.Profile {
			return
		}
		effBot, noMention = latest.EffectiveForChat(ev.ChatID)
		owner = g.ownerOpenIDForBot(latest)
		if botSender {
			if !noMention || !effBot.AllowsBotTrigger(ev.SenderID, ev.ChatID) || !effBot.AllowsNoMention(ev.SenderID, owner, true) || (ident.BotOpenID == "" && ident.BotAppID == "") || isSelfSenderID(ident, ev.SenderID) {
				return
			}
		} else {
			if !effBot.AllowsTrigger(ev.SenderID, owner, ev.ChatID) {
				return
			}
			senderNoMention = noMention && effBot.AllowsNoMention(ev.SenderID, owner, false)
			if !senderNoMention && !anyItemMentionsBot(latest, ident, snap.items) {
				return
			}
		}
	}
	if effBot.TriggerPolicy == TriggerSelf || (botSender && effBot.EffectiveNoMentionPolicy() == NoMentionAllowlist) {
		silentTriage = false
	}
	body, msgIDs := joinSingleSenderItems(snap.items)
	g.dispatchMessage(ctx, effBot, ident, ev, topic, inThread, body, silentTriage, botSender, msgIDs, nil)
}

func joinSingleSenderItems(items []debounceItem) (body string, msgIDs []string) {
	bodies := make([]string, 0, len(items))
	msgIDs = make([]string, 0, len(items))
	for _, it := range items {
		bodies = append(bodies, it.body)
		if it.msgID != "" {
			msgIDs = append(msgIDs, it.msgID)
		}
	}
	return strings.Join(bodies, "\n"), msgIDs
}

func (g *Gateway) dispatchGroupTriageBatch(ctx context.Context, latest BotConfig, owner string, snap debounceSnapshot) {
	effBot, noMention := latest.EffectiveForChat(snap.ev.ChatID)
	if snap.ev.ChatType != "group" || !noMention || effBot.TriggerPolicy == TriggerSelf {
		return
	}
	// 逐条复查发送者权限，并确保不跨主人/非主人信任边界混合。
	kept := make([]debounceItem, 0, len(snap.items))
	for _, it := range snap.items {
		if it.senderID == "" || (owner != "" && it.senderID == owner) {
			continue
		}
		if !effBot.AllowsTrigger(it.senderID, owner, snap.ev.ChatID) {
			continue
		}
		if !effBot.AllowsNoMention(it.senderID, owner, false) {
			continue
		}
		kept = append(kept, it)
	}
	if len(kept) == 0 {
		return
	}
	ev := kept[len(kept)-1].ev
	if ev.ParentID == "" {
		for _, it := range kept {
			if it.ev.ParentID != "" {
				ev.ParentID = it.ev.ParentID
				break
			}
		}
	}

	// 若过滤后只剩同一位发送者，退化为普通单人静默分流格式，保持原样正文与发送者身份。
	uniqueSenders := make([]string, 0, len(kept))
	seenSender := make(map[string]bool, len(kept))
	for _, it := range kept {
		if !seenSender[it.senderID] {
			seenSender[it.senderID] = true
			uniqueSenders = append(uniqueSenders, it.senderID)
		}
	}
	if len(uniqueSenders) == 1 {
		body, msgIDs := joinSingleSenderItems(kept)
		g.dispatchMessage(ctx, effBot, BotIdentity{}, ev, snap.topic, snap.inThread, body, true, false, msgIDs, nil)
		return
	}

	// 多人免 @ 群聊合并批次：逐人解析显示名并格式化为带发言人前缀的多行对话，强制以非主人外部信任级派发。
	senderNames := make(map[string]string, len(uniqueSenders))
	orderedNames := make([]string, 0, len(uniqueSenders))
	firstMsgBySender := make(map[string]string, len(uniqueSenders))
	for _, it := range kept {
		if firstMsgBySender[it.senderID] == "" {
			firstMsgBySender[it.senderID] = it.msgID
		}
	}
	for _, sid := range uniqueSenders {
		name := g.resolveSenderName(ctx, effBot, ev.ChatID, ev.ChatType, firstMsgBySender[sid], sid, false, nil)
		if name == "" {
			name = "Feishu Member"
		}
		senderNames[sid] = name
		orderedNames = append(orderedNames, name)
	}
	lines := make([]string, 0, len(kept))
	msgIDs := make([]string, 0, len(kept))
	for _, it := range kept {
		lines = append(lines, fmt.Sprintf("[%s] %s", senderNames[it.senderID], it.body))
		if it.msgID != "" {
			msgIDs = append(msgIDs, it.msgID)
		}
	}
	summary := strings.Join(orderedNames, ", ")
	if len(orderedNames) > 3 {
		summary = strings.Join(orderedNames[:3], ", ") + "..."
	}
	ev.SenderID = ""
	batchMeta := &dispatchBatchMeta{
		multiSender:   true,
		messageCount:  len(kept),
		senderCount:   len(uniqueSenders),
		senderSummary: summary,
	}
	g.dispatchMessageWithBatch(ctx, effBot, BotIdentity{}, ev, snap.topic, snap.inThread, strings.Join(lines, "\n"), true, false, false, msgIDs, nil, batchMeta)
}

func (g *Gateway) takeDebounced(key stagedKey) *debounceBatch {
	g.mu.Lock()
	b := g.debounced[key]
	if b != nil {
		delete(g.debounced, key)
	}
	g.mu.Unlock()
	if b != nil && b.timer != nil {
		b.timer.Stop()
	}
	return b
}

func (g *Gateway) cancelDebounced(key stagedKey) {
	_ = g.takeDebounced(key)
}

func (g *Gateway) cancelDebouncedForChat(botID, chatID string) {
	g.mu.Lock()
	var stopped []*debounceBatch
	for k, b := range g.debounced {
		if k.botID == botID && k.chatID == chatID {
			delete(g.debounced, k)
			stopped = append(stopped, b)
		}
	}
	g.mu.Unlock()
	for _, b := range stopped {
		if b.timer != nil {
			b.timer.Stop()
		}
	}
}

func sanitizeAttachmentName(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	s = filepath.Base(s)
	if s == "" || s == "." || s == ".." || s == "/" {
		return ""
	}
	return s
}

func parseRawJSONMap(raw json.RawMessage, content string) map[string]any {
	tryParse := func(s string) map[string]any {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil
		}
		var m map[string]any
		if json.Unmarshal([]byte(s), &m) == nil && m != nil {
			return m
		}
		// 兼容双重 JSON 编码字符串（飞书事件 content 本身常为 JSON 字符串）
		var inner string
		if json.Unmarshal([]byte(s), &inner) == nil {
			inner = strings.TrimSpace(inner)
			if json.Unmarshal([]byte(inner), &m) == nil && m != nil {
				return m
			}
		}
		return nil
	}
	if m := tryParse(string(raw)); m != nil {
		return m
	}
	return tryParse(content)
}

func parseAttachmentMeta(ev MessageEvent) (stagedAttachment, bool) {
	if ev.MessageType != "image" && ev.MessageType != "file" {
		return stagedAttachment{}, false
	}
	raw := parseRawJSONMap(ev.RawContent, ev.Content)
	key := ""
	kind := ev.MessageType
	fileName := ""
	if raw != nil {
		if k, _ := raw["image_key"].(string); k != "" {
			key = k
			kind = "image"
		} else if k, _ := raw["file_key"].(string); k != "" {
			key = k
			kind = "file"
		}
		fileName, _ = raw["file_name"].(string)
	}
	if key == "" && ev.MsgID() == "" {
		return stagedAttachment{}, false
	}
	return stagedAttachment{
		msgID:    ev.MsgID(),
		fileKey:  key,
		kind:     kind,
		fileName: sanitizeAttachmentName(fileName),
		rootID:   ev.RootID,
	}, true
}

func stagedLabels(items []stagedAttachment) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.displayLabel())
	}
	return out
}

func (g *Gateway) stageAttachment(ctx context.Context, bot BotConfig, ev MessageEvent, topic string, inThread bool, item stagedAttachment) {
	key := stagedKey{
		botID:    bot.ID,
		chatID:   ev.ChatID,
		senderID: ev.SenderID,
	}
	now := g.now()

	var expiredOld *stagedBatch
	var b *stagedBatch
	var batchID string

	g.mu.Lock()
	b = g.staged[key]
	if b != nil && now.Sub(b.updatedAt) > pendingAttachTTL {
		expiredOld = b
		delete(g.staged, key)
		b = nil
	}
	if b == nil {
		b = &stagedBatch{
			id:        fmt.Sprintf("sb_%d", now.UnixNano()),
			botID:     bot.ID,
			profile:   bot.Profile,
			botName:   bot.Name,
			chatID:    ev.ChatID,
			chatType:  ev.ChatType,
			topic:     topic,
			inThread:  inThread,
			senderID:  ev.SenderID,
			updatedAt: now,
			items:     []stagedAttachment{item},
		}
		g.staged[key] = b
	} else {
		if len(b.items) < maxStagedAttachments {
			b.items = append(b.items, item)
		}
		b.updatedAt = now
	}
	batchID = b.id
	g.mu.Unlock()

	if expiredOld != nil {
		g.closeStagedCard(ctx, expiredOld, "expired")
	}

	b.cardMu.Lock()
	defer b.cardMu.Unlock()
	if b.closedStatus != "" {
		return
	}
	g.mu.Lock()
	labels := stagedLabels(b.items)
	g.mu.Unlock()

	cardJSON := BuildStagedAttachmentsCard(bot.ID, bot.Name, batchID, labels)
	if b.cardMsgID != "" {
		if err := g.client.PatchCard(ctx, bot.Profile, b.cardMsgID, cardJSON); err == nil {
			return
		}
	}
	cardMsgID, err := g.client.ReplyCard(ctx, bot.Profile, ev.MsgID(), inThread, cardJSON)
	if err != nil || cardMsgID == "" {
		return
	}
	b.cardMsgID = cardMsgID
}

func (g *Gateway) takeStaged(ctx context.Context, key stagedKey) *stagedBatch {
	now := g.now()
	g.mu.Lock()
	b := g.staged[key]
	if b != nil {
		delete(g.staged, key)
	}
	g.mu.Unlock()
	if b == nil {
		return nil
	}
	if now.Sub(b.updatedAt) > pendingAttachTTL {
		g.closeStagedCard(ctx, b, "expired")
		return nil
	}
	return b
}

func (g *Gateway) findAndRemoveStaged(botID, batchID, operatorID string, isOwner bool) (batch *stagedBatch, denied bool) {
	if batchID == "" {
		return nil, false
	}
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, b := range g.staged {
		if b.botID != botID || b.id != batchID {
			continue
		}
		if !isOwner && operatorID != "" && b.senderID != "" && b.senderID != operatorID {
			return nil, true
		}
		delete(g.staged, k)
		if now.Sub(b.updatedAt) > pendingAttachTTL {
			return nil, false
		}
		return b, false
	}
	return nil, false
}

func (g *Gateway) closeStagedCard(ctx context.Context, b *stagedBatch, status string) {
	g.closeStagedCardWithFallback(ctx, b, status, "")
}

func (g *Gateway) closeStagedCardWithFallback(ctx context.Context, b *stagedBatch, status, fallbackCardID string) {
	if b == nil {
		return
	}
	b.cardMu.Lock()
	defer b.cardMu.Unlock()
	b.closedStatus = status
	cardID := b.cardMsgID
	if cardID == "" {
		cardID = fallbackCardID
	}
	if cardID == "" {
		return
	}
	g.mu.Lock()
	count := len(b.items)
	g.mu.Unlock()
	card := BuildStagedAttachmentsClosedCard(b.botName, status, count)
	_ = g.client.PatchCard(ctx, b.profile, cardID, card)
}

func (g *Gateway) submitStagedBatch(ctx context.Context, bot BotConfig, b *stagedBatch, actionMsgID string) {
	if b == nil {
		return
	}
	b.cardMu.Lock()
	b.closedStatus = "submitted"
	cardID := b.cardMsgID
	b.cardMu.Unlock()
	if cardID == "" {
		cardID = actionMsgID
	}

	g.mu.Lock()
	items := append([]stagedAttachment(nil), b.items...)
	g.mu.Unlock()
	if len(items) == 0 {
		return
	}
	atts, attDir, _ := g.downloadAttachmentsList(ctx, bot, items)
	if attDir != "" {
		defer os.RemoveAll(attDir)
	}
	if len(atts) == 0 {
		g.closeStagedCardWithFallback(ctx, b, "cancelled", cardID)
		return
	}
	lastItem := items[len(items)-1]
	titleHint := g.resolveDiscussionTitleHint(ctx, bot, b.chatID, b.chatType, lastItem.displayLabel())
	owner := g.ownerOpenIDForBot(bot)
	isOwner := owner != "" && b.senderID == owner
	if qerr := g.checkExternalDMQuota(bot, b.chatType, isOwner, b.senderID); qerr != nil {
		if cardID != "" {
			_ = g.client.PatchCard(ctx, bot.Profile, cardID, BuildNoticeCard(bot.Name, "grey", qerr.Error()))
		}
		return
	}
	binding, err := g.host.EnsureDiscussion(bot, b.chatID, b.chatType, titleHint, isOwner)
	if err != nil {
		if cardID != "" {
			_ = g.client.PatchCard(ctx, bot.Profile, cardID, BuildNoticeCard(tr("Error"), "red", err.Error()))
		}
		return
	}
	var metaParts []string
	metaParts = append(metaParts, "chat_id="+b.chatID)
	if b.chatType != "" {
		metaParts = append(metaParts, "chat_type="+b.chatType)
	}
	if lastItem.rootID != "" {
		metaParts = append(metaParts, "root_id="+lastItem.rootID)
	}
	if lastItem.msgID != "" {
		metaParts = append(metaParts, "message_id="+lastItem.msgID)
	}
	stagedSenderID := strings.TrimSpace(b.senderID)
	stagedSenderName := g.resolveSenderName(ctx, bot, b.chatID, b.chatType, lastItem.msgID, stagedSenderID, isOwner, nil)
	if stagedSenderName != "" {
		metaParts = append(metaParts, "sender="+stagedSenderName)
	}
	metaHeader := "[Feishu " + strings.Join(metaParts, " ") + "]"

	var execIDs []string
	if cp, ok := g.host.(callerAwarePoster); ok {
		execIDs, err = cp.PostFromLarkCaller(binding, "", metaHeader, atts, nil, isOwner, stagedSenderID, "", stagedSenderName)
	} else {
		execIDs, err = g.host.PostFromLark(binding, "", metaHeader, atts, isOwner)
	}
	if err != nil {
		if cardID != "" {
			_ = g.client.PatchCard(ctx, bot.Profile, cardID, BuildNoticeCard(tr("Error"), "red", err.Error()))
		}
		return
	}
	if b.chatType == "group" {
		itemMsgIDs := make([]string, 0, len(items))
		for _, it := range items {
			if it.msgID != "" {
				itemMsgIDs = append(itemMsgIDs, it.msgID)
			}
		}
		g.recordGroupContextWatermark(binding, lastItem.msgID, itemMsgIDs)
	}
	for i, execID := range execIDs {
		t := execCardTarget{
			execID: execID, chatID: b.chatID, topic: b.topic, rootID: lastItem.rootID,
			replyTo: lastItem.msgID, inThread: b.inThread,
		}
		if i == 0 {
			t.reuseCardID = cardID
		}
		g.startExecCard(ctx, bot, binding, t)
	}
}

func (g *Gateway) downloadAttachmentsList(ctx context.Context, bot BotConfig, items []stagedAttachment) ([]string, string, map[string]bool) {
	if len(items) == 0 {
		return nil, "", nil
	}
	dir, err := os.MkdirTemp("", "posse-lark-att-*")
	if err != nil {
		return nil, "", nil
	}
	var out []string
	downloadedMsgIDs := map[string]bool{}
	for i, it := range items {
		subDir := filepath.Join(dir, fmt.Sprintf("%d", i))
		dctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		if it.fileKey != "" {
			var p string
			var err error
			if bot.IsUserMode() {
				if uc, ok := g.client.(UserClient); ok {
					p, err = uc.DownloadResourceAsUser(dctx, bot.Profile, it.msgID, it.fileKey, it.kind, subDir)
				} else {
					err = errors.New("user client unavailable")
				}
			} else {
				p, err = g.client.DownloadResource(dctx, bot.Profile, it.msgID, it.fileKey, it.kind, subDir)
			}
			cancel()
			if err != nil || p == "" {
				continue
			}
			if it.fileName != "" && filepath.Base(p) != it.fileName {
				target := filepath.Join(filepath.Dir(p), it.fileName)
				if err := os.Rename(p, target); err == nil {
					p = target
				}
			}
			out = append(out, p)
			if it.msgID != "" {
				downloadedMsgIDs[it.msgID] = true
			}
			continue
		}
		// 无 file_key 时回退通过 messages-mget 拉取附件，兼容仅含渲染文本的事件格式
		if it.msgID == "" {
			cancel()
			continue
		}
		var msg FetchedMessage
		var err error
		if bot.IsUserMode() {
			uc, ok := g.client.(UserClient)
			if !ok {
				cancel()
				continue
			}
			msg, err = uc.GetMessageAsUser(dctx, bot.Profile, it.msgID, subDir)
		} else {
			fetcher, ok := g.client.(messageContextFetcher)
			if !ok {
				cancel()
				continue
			}
			msg, err = fetcher.GetMessage(dctx, bot.Profile, it.msgID, subDir)
		}
		cancel()
		if err != nil || msg.Deleted {
			continue
		}
		got := false
		for _, r := range msg.Resources {
			if r.Error || r.LocalPath == "" {
				continue
			}
			if st, err := os.Stat(r.LocalPath); err == nil && !st.IsDir() {
				out = append(out, r.LocalPath)
				got = true
			}
		}
		if got {
			downloadedMsgIDs[it.msgID] = true
		}
	}
	if len(out) == 0 {
		_ = os.RemoveAll(dir)
		return nil, "", nil
	}
	return out, dir, downloadedMsgIDs
}

func (g *Gateway) downloadEventAttachments(ctx context.Context, bot BotConfig, ev MessageEvent) ([]string, string) {
	if meta, ok := parseAttachmentMeta(ev); ok {
		atts, dir, _ := g.downloadAttachmentsList(ctx, bot, []stagedAttachment{meta})
		return atts, dir
	}
	// post 图文混排消息不进 parseAttachmentMeta（避免干扰 Bot 模式纯文字/富文本直通与暂存门禁），
	// 仅在检测到内嵌图片/文件时按需拉取附件。
	if ev.MessageType == "post" && postHasEmbeddedMedia(ev) {
		msgID := ev.MsgID()
		if msgID == "" {
			return nil, ""
		}
		atts, dir, _ := g.downloadAttachmentsList(ctx, bot, []stagedAttachment{{msgID: msgID, kind: "image"}})
		if len(atts) > 0 {
			return atts, dir
		}
		keys := extractPostImageKeys(ev)
		if len(keys) == 0 {
			return nil, ""
		}
		items := make([]stagedAttachment, 0, len(keys))
		for _, k := range keys {
			items = append(items, stagedAttachment{msgID: msgID, fileKey: k, kind: "image"})
		}
		atts, dir, _ = g.downloadAttachmentsList(ctx, bot, items)
		return atts, dir
	}
	return nil, ""
}

// postHasEmbeddedMedia 判断飞书 post 富文本消息是否内嵌图片或文件资源，纯文本 post 返回 false 避免额外网络请求。
func postHasEmbeddedMedia(ev MessageEvent) bool {
	for _, s := range []string{ev.Content, string(ev.RawContent)} {
		if s == "" {
			continue
		}
		if strings.Contains(s, "img_") ||
			strings.Contains(s, `"image_key"`) ||
			strings.Contains(s, `"file_key"`) ||
			strings.Contains(s, "<image ") ||
			strings.Contains(s, "<file ") {
			return true
		}
	}
	return false
}

// extractPostImageKeys 从 post 文本或 JSON 中提取去重后的飞书 img_... 资源键，用作 messages-mget 未返回 Resources 时的下载兜底。
func extractPostImageKeys(ev MessageEvent) []string {
	seen := map[string]bool{}
	var out []string
	for _, src := range []string{ev.Content, string(ev.RawContent)} {
		for off := 0; off < len(src); {
			idx := strings.Index(src[off:], "img_")
			if idx < 0 {
				break
			}
			start := off + idx
			end := start + 4
			for end < len(src) {
				ch := src[end]
				if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' {
					end++
				} else {
					break
				}
			}
			key := src[start:end]
			if len(key) >= 12 && !seen[key] {
				seen[key] = true
				out = append(out, key)
			}
			off = end
		}
	}
	return out
}

func (g *Gateway) fetchParentContext(ctx context.Context, bot BotConfig, parentID string) (block string, atts []string, tempDir string) {
	if parentID == "" {
		return "", nil, ""
	}
	dir, err := os.MkdirTemp("", "posse-lark-parent-*")
	if err != nil {
		dir = ""
	}
	fctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	var msg FetchedMessage
	if bot.IsUserMode() {
		uc, ok := g.client.(UserClient)
		if !ok {
			cancel()
			if dir != "" {
				_ = os.RemoveAll(dir)
			}
			return "", nil, ""
		}
		msg, err = uc.GetMessageAsUser(fctx, bot.Profile, parentID, dir)
	} else {
		fetcher, ok := g.client.(messageContextFetcher)
		if !ok {
			cancel()
			if dir != "" {
				_ = os.RemoveAll(dir)
			}
			return "", nil, ""
		}
		msg, err = fetcher.GetMessage(fctx, bot.Profile, parentID, dir)
	}
	cancel()
	if err != nil || msg.Deleted {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
		return "", nil, ""
	}
	for _, r := range msg.Resources {
		if r.Error || r.LocalPath == "" {
			continue
		}
		if st, err := os.Stat(r.LocalPath); err == nil && !st.IsDir() {
			atts = append(atts, r.LocalPath)
		}
	}
	content := strings.TrimSpace(msg.Content)
	if len(content) > 6000 {
		content = truncateUTF8(content, 6000) + "\n…"
	}
	if content == "" && len(atts) == 0 {
		if dir != "" {
			_ = os.RemoveAll(dir)
		}
		return "", nil, ""
	}
	sender := normalizeSenderName(msg.Sender.Name, msg.Sender.ID)
	if sender != "" {
		g.recordSenderName(bot.Profile, msg.Sender.ID, sender)
	} else if cached := g.cachedSenderName(bot.Profile, "", msg.Sender.ID); cached != "" {
		sender = cached
	} else {
		sender = cmp.Or(strings.TrimSpace(msg.Sender.Name), strings.TrimSpace(msg.Sender.ID))
	}
	head := "[Quoted message " + parentID
	if sender != "" {
		head += " · " + sender
	}
	if msg.CreateTime != "" {
		head += " · " + msg.CreateTime
	}
	head += "]"
	if content == "" {
		content = "(attachment)"
	}
	return head + "\n" + content, atts, dir
}

func bindingChatSlot(b store.LarkBinding) string {
	return b.BotID + "|" + b.ChatID
}

func bindingIdentityTag(b store.LarkBinding) string {
	if b.ID != "" {
		return b.ID
	}
	return b.DiscussionKey
}

func (g *Gateway) recordGroupContextWatermark(binding store.LarkBinding, msgID string, extraMsgIDs []string) {
	if msgID == "" || binding.ChatID == "" {
		return
	}
	slot := bindingChatSlot(binding)
	tag := bindingIdentityTag(binding)
	g.mu.Lock()
	if g.ctxIngested == nil {
		g.ctxIngested = map[string]*ctxWatermark{}
	}
	wm := g.ctxIngested[slot]
	if wm == nil || wm.bindingTag != tag {
		wm = &ctxWatermark{bindingTag: tag, seen: map[string]struct{}{}}
		g.ctxIngested[slot] = wm
	}
	add := func(id string) {
		if id == "" {
			return
		}
		if _, exists := wm.seen[id]; exists {
			return
		}
		wm.seen[id] = struct{}{}
		wm.order = append(wm.order, id)
		for len(wm.order) > maxCtxWatermarkIDs {
			evict := wm.order[0]
			wm.order = wm.order[1:]
			delete(wm.seen, evict)
		}
	}
	for _, id := range extraMsgIDs {
		add(id)
	}
	add(msgID)
	g.mu.Unlock()
	if binding.ID != "" {
		_ = g.host.MarkBindingContext(binding.ID, msgID)
	}
}

func (g *Gateway) groupContextStopIDs(binding store.LarkBinding) (string, map[string]struct{}) {
	slot := bindingChatSlot(binding)
	tag := bindingIdentityTag(binding)
	g.mu.Lock()
	defer g.mu.Unlock()
	var copied map[string]struct{}
	if wm := g.ctxIngested[slot]; wm != nil && wm.bindingTag == tag && len(wm.seen) > 0 {
		copied = make(map[string]struct{}, len(wm.seen))
		for id := range wm.seen {
			copied[id] = struct{}{}
		}
	}
	return binding.LastCtxMsgID, copied
}

func (g *Gateway) fetchGroupContext(ctx context.Context, bot BotConfig, ident BotIdentity, binding store.LarkBinding, currentMsgID, parentID string, extraSkipIDs []string, count int) string {
	if binding.ChatID == "" || count <= 0 {
		return ""
	}
	reqLimit := count + 8
	if reqLimit > 50 {
		reqLimit = 50
	}
	var msgs []FetchedMessage
	var err error
	if bot.IsUserMode() {
		if cached, ok := g.getUserPolledRecent(bot.ID, binding.ChatID); ok {
			msgs = cached
		} else {
			fctx, cancel := context.WithTimeout(ctx, 8*time.Second)
			uc, ok := g.client.(UserClient)
			if !ok {
				cancel()
				return ""
			}
			msgs, err = uc.ListRecentMessagesAsUser(fctx, bot.Profile, binding.ChatID, reqLimit)
			cancel()
		}
	} else {
		fctx, cancel := context.WithTimeout(ctx, 8*time.Second)
		fetcher, ok := g.client.(messageContextFetcher)
		if !ok {
			cancel()
			return ""
		}
		msgs, err = fetcher.ListRecentMessages(fctx, bot.Profile, binding.ChatID, reqLimit)
		cancel()
	}
	if err != nil || len(msgs) == 0 {
		return ""
	}
	skipIDs := make(map[string]struct{}, len(extraSkipIDs)+2)
	if currentMsgID != "" {
		skipIDs[currentMsgID] = struct{}{}
	}
	if parentID != "" {
		skipIDs[parentID] = struct{}{}
	}
	for _, id := range extraSkipIDs {
		if id != "" {
			skipIDs[id] = struct{}{}
		}
	}
	lastCtxID, ingested := g.groupContextStopIDs(binding)
	var userSelfID string
	var userSentIDs map[string]struct{}
	if bot.IsUserMode() {
		userSelfID, userSentIDs = g.userSelfFilterIDs(bot.ID, binding.ChatID)
	} else if ident.BotOpenID == "" && ident.BotAppID == "" {
		ident = g.botIdentity(ctx, bot.ID, bot.Profile)
	}

	// 顺手把最近消息里的发送者显示名写入内存缓存，免去额外查群成员/GetMessage 请求
	for _, m := range msgs {
		g.recordSenderName(bot.Profile, m.Sender.ID, m.Sender.Name)
	}

	// API 返回按时间倒序（最新在前）：遇到上次已入库 Posse 的水位消息立即截断，再反转为时间正序
	var kept []FetchedMessage
	for _, m := range msgs {
		if m.MessageID != "" {
			if lastCtxID != "" && m.MessageID == lastCtxID {
				break
			}
			if _, seen := ingested[m.MessageID]; seen {
				break
			}
			if _, skip := skipIDs[m.MessageID]; skip {
				continue
			}
		}
		if m.Deleted || strings.TrimSpace(m.Content) == "" {
			continue
		}
		// 跳过本端已发出的回复/卡片消息，其内容已在 Posse 讨论历史里
		if bot.IsUserMode() {
			if _, isSent := userSentIDs[m.MessageID]; isSent {
				continue
			}
			if userSelfID != "" && m.Sender.ID == userSelfID && HasReplyPrefix(m.Content, bot.EffectiveReplyPrefix) {
				continue
			}
		} else if isSelfSenderID(ident, m.Sender.ID) || isSelfSenderID(ident, m.Sender.OpenBotID) {
			continue
		}
		if m.MessageID != "" {
			if _, err := g.host.CardByMessageID(m.MessageID); err == nil {
				continue
			}
		}
		kept = append(kept, m)
		if len(kept) >= count {
			break
		}
	}
	if len(kept) == 0 {
		return ""
	}
	for i, j := 0, len(kept)-1; i < j; i, j = i+1, j-1 {
		kept[i], kept[j] = kept[j], kept[i]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[Recent group messages (%d)]", len(kept))
	total := 0
	for _, m := range kept {
		sender := normalizeSenderName(m.Sender.Name, m.Sender.ID)
		if sender == "" {
			sender = g.cachedSenderName(bot.Profile, binding.ChatID, m.Sender.ID)
		}
		if sender == "" {
			sender = cmp.Or(strings.TrimSpace(m.Sender.Name), strings.TrimSpace(m.Sender.ID), strings.TrimSpace(m.Sender.SenderType))
		}
		text := strings.TrimSpace(m.Content)
		if m.MsgType == "interactive" && strings.HasPrefix(text, "{") {
			text = summarizeInteractiveJSON(text)
			if text == "" {
				continue
			}
		}
		if len(text) > 800 {
			text = truncateUTF8(text, 800) + "…"
		}
		line := "\n- "
		if m.CreateTime != "" {
			line += "[" + m.CreateTime + "] "
		}
		if sender != "" {
			line += sender + ": "
		}
		line += text
		if total+len(line) > 12000 {
			break
		}
		b.WriteString(line)
		total += len(line)
	}
	return b.String()
}

func summarizeInteractiveJSON(raw string) string {
	var card struct {
		Header struct {
			Title struct {
				Content string `json:"content"`
			} `json:"title"`
		} `json:"header"`
		Title string `json:"title"`
	}
	if json.Unmarshal([]byte(raw), &card) != nil {
		return ""
	}
	title := strings.TrimSpace(card.Header.Title.Content)
	if title == "" {
		title = strings.TrimSpace(card.Title)
	}
	if title == "" {
		return ""
	}
	return "[Card] " + title
}

// isNoReplyBody 识别免 @ 群自主判断轮次中 Agent 返回的静默标记（NO_REPLY / NO_REPLY: 原因）。
func isNoReplyBody(body string) bool {
	s := strings.TrimSpace(body)
	if s == "" {
		return false
	}
	s = strings.Trim(s, "`\"'“”‘’")
	s = strings.TrimSpace(s)
	u := strings.ToUpper(s)
	if u == "NO_REPLY" || u == "NO_REPLY." || u == "NO_REPLY。" {
		return true
	}
	for _, sep := range []string{":", "：", " ", "\t", "\n", "\r", "-", "—"} {
		if strings.HasPrefix(u, "NO_REPLY"+sep) {
			return true
		}
	}
	return false
}

const maxLightweightPlainRunes = 400

var (
	reMDFence       = regexp.MustCompile("(?m)^\\s*(?:`{3,}|~{3,})")
	reMDQuote       = regexp.MustCompile(`(?m)^\s*>\s+\S`)
	reMDPlusBullet  = regexp.MustCompile(`(?m)^\s*[-*+]\s+\S`)
	reMDOrderedList = regexp.MustCompile(`(?m)^\s*\d+[.)]\s+\S`)
	reMDTableSep    = regexp.MustCompile(`(?m)^\s*\|?(?:\s*:?-+:?\s*\|)+\s*:?-+:?\s*\|?\s*$`)
	reMDBold        = regexp.MustCompile(`(?m)(?:^|[^0-9A-Za-z])\*\*[^\s*\n](?:[^*\n]|\*[^\s*\n])*\*\*`)
	reMDLink        = regexp.MustCompile(`\[[^\]\n]+\]\([a-zA-Z][a-zA-Z0-9+.-]*:[^\s)\n]+\)`)
)

// shouldPromoteLightweight 判断轻量表情占位轮次是否进入重任务阶段（需要补发进度卡与停止按钮）。
// 纯思考耗时与普通流式出字不触发升卡；仅在实质工具调用、挂起/阻塞、排队等待、审批挂起或派发子任务时升卡。
func shouldPromoteLightweight(snap ExecSnap, queuedBehind string) bool {
	if snap.PendingApproval || snap.Subagents > 0 || snap.TraceCount > 0 {
		return true
	}
	if snap.State == store.ExecHeld || snap.State == store.ExecBlocked {
		return true
	}
	if snap.State == "queued" && queuedBehind != "" {
		return true
	}
	if tool := strings.TrimSpace(snap.Tool); tool != "" && !IsPosseControlTool(tool, snap.ToolInput) {
		return true
	}
	return false
}

// canSendPlainTextReply 判断轻量模式未升卡的完成回复是否适合直接发飞书纯文本。
// 飞书 text 消息不渲染 Markdown；正文超长或含标题、代码块、引用块、表格、加粗、链接、多条列表、富卡片、按钮或子任务时改发结果卡。
func canSendPlainTextReply(body, cardSpec string, actions []string, tasks []OriginTaskRef) bool {
	if strings.TrimSpace(cardSpec) != "" || len(actions) > 0 || len(tasks) > 0 {
		return false
	}
	clean := strings.TrimSpace(body)
	if clean == "" {
		return false
	}
	if utf8.RuneCountInString(clean) > maxLightweightPlainRunes {
		return false
	}
	return !hasRichMarkdownForCard(clean)
}

func hasRichMarkdownForCard(text string) bool {
	if strings.Contains(text, "```") || reMDFence.MatchString(text) || reMDQuote.MatchString(text) {
		return true
	}
	if reMDHeading.MatchString(text) || reMDTableSep.MatchString(text) || reMDBold.MatchString(text) || reMDLink.MatchString(text) {
		return true
	}
	if len(reMDPlusBullet.FindAllString(text, 3))+len(reMDOrderedList.FindAllString(text, 3)) >= 3 {
		return true
	}
	return false
}

// sendPlainTextReply 以机器人身份发送轻量纯文本回复：优先引用原消息，失败时兜底直发会话。
func (g *Gateway) sendPlainTextReply(bot BotConfig, chatID, replyTo string, inThread bool, topic, rootID, text string) (msgID, sentTopic, sentRoot string, err error) {
	if replyTo != "" {
		rctx, rcancel := context.WithTimeout(context.Background(), 15*time.Second)
		msgID, err = g.client.ReplyText(rctx, bot.Profile, replyTo, inThread, text)
		rcancel()
		if err == nil {
			if inThread {
				if rootID == "" {
					rootID = replyTo
				}
				return msgID, topic, rootID, nil
			}
			return msgID, "", "", nil
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "", "", "", err
		}
	}
	if ts, ok := g.client.(botTextSender); ok {
		sctx, scancel := context.WithTimeout(context.Background(), 15*time.Second)
		msgID, err = ts.SendText(sctx, bot.Profile, chatID, text)
		scancel()
		return msgID, "", "", err
	}
	if err == nil {
		err = errors.New("bot text sender unavailable")
	}
	return "", "", "", err
}

// hasSubstantiveProgress 判断免 @ 群自主判断轮次是否已经开始实质干活（而不只是在读取讨论消息或准备回报 NO_REPLY）。
func hasSubstantiveProgress(snap ExecSnap) bool {
	if snap.PendingApproval || snap.Subagents > 0 || snap.TraceCount > 0 {
		return true
	}
	if tool := strings.TrimSpace(snap.Tool); tool != "" && !IsPosseControlTool(tool, snap.ToolInput) {
		return true
	}
	return hasSubstantiveDraft(snap.Draft)
}

// hasSubstantiveDraft 判断流式草稿是否已经产出不可能再收敛为 NO_REPLY 的实质正文。
func hasSubstantiveDraft(draft string) bool {
	s := strings.TrimSpace(StripPartialResultDirective(draft))
	s = strings.Trim(s, "`\"'“”‘’")
	s = strings.TrimSpace(s)
	if s == "" || isNoReplyBody(s) {
		return false
	}
	u := strings.ToUpper(s)
	if len(u) < len("NO_REPLY") && strings.HasPrefix("NO_REPLY", u) {
		return false
	}
	return true
}

// IsPosseControlTool 判断一次工具调用是否仅属于 Posse 讨论控制命令（读取本轮消息或汇报完成）。
func IsPosseControlTool(tool, input string) bool {
	lowTool := strings.ToLower(strings.TrimSpace(tool))
	switch lowTool {
	case "bash", "shell", "run_command", "run_shell_command", "execute_command", "terminal", "exec_command":
	default:
		return false
	}
	cmd := strings.TrimSpace(input)
	if cmd == "" || strings.ContainsAny(cmd, "&|;\n") {
		return false
	}
	fields := strings.Fields(cmd)
	if len(fields) < 3 {
		return false
	}
	if strings.ToLower(filepath.Base(fields[0])) != "posse" {
		return false
	}
	sub1 := strings.ToLower(fields[1])
	sub2 := strings.ToLower(fields[2])
	return (sub1 == "discussion" && (sub2 == "read" || sub2 == "pending" || sub2 == "show")) ||
		(sub1 == "task" && (sub2 == "done" || sub2 == "check"))
}

// extractInteractiveCardText 在无法通过 GetMessage 拉取渲染文本时，兜底从飞书 Card 1.0/2.0 JSON 提取标题、正文与链接。
func extractInteractiveCardText(raw string) string {
	var root map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), &root); err != nil || root == nil {
		return ""
	}
	title := ""
	if hdr, ok := root["header"].(map[string]any); ok {
		if t, ok := hdr["title"].(map[string]any); ok {
			title, _ = t["content"].(string)
		}
	}
	if title == "" {
		title, _ = root["title"].(string)
	}
	title = strings.TrimSpace(title)

	var lines []string
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 16 || v == nil {
			return
		}
		switch node := v.(type) {
		case []any:
			var inline []string
			allInline := true
			for _, item := range node {
				if m, ok := item.(map[string]any); ok {
					tag, _ := m["tag"].(string)
					switch tag {
					case "text":
						if txt, _ := m["text"].(string); txt != "" {
							inline = append(inline, txt)
							continue
						}
					case "a":
						txt, _ := m["text"].(string)
						href, _ := m["href"].(string)
						if txt != "" && href != "" {
							inline = append(inline, fmt.Sprintf("[%s](%s)", txt, href))
						} else if txt != "" {
							inline = append(inline, txt)
						} else if href != "" {
							inline = append(inline, href)
						}
						continue
					case "at":
						name, _ := m["user_name"].(string)
						if name == "" {
							name, _ = m["user_id"].(string)
						}
						if name != "" {
							inline = append(inline, "@"+name)
						}
						continue
					}
				}
				allInline = false
				break
			}
			if allInline && len(inline) > 0 {
				if joined := strings.TrimSpace(strings.Join(inline, "")); joined != "" {
					lines = append(lines, joined)
				}
				return
			}
			for _, item := range node {
				walk(item, depth+1)
			}
		case map[string]any:
			tag, _ := node["tag"].(string)
			switch tag {
			case "markdown", "lark_md", "plain_text":
				if c, _ := node["content"].(string); strings.TrimSpace(c) != "" {
					lines = append(lines, strings.TrimSpace(c))
				}
				return
			case "text":
				if txt, _ := node["text"].(string); strings.TrimSpace(txt) != "" {
					lines = append(lines, strings.TrimSpace(txt))
				}
				return
			case "button":
				label := ""
				if tm, ok := node["text"].(map[string]any); ok {
					label, _ = tm["content"].(string)
				}
				url, _ := node["url"].(string)
				if url == "" {
					if mu, ok := node["multi_url"].(map[string]any); ok {
						url, _ = mu["url"].(string)
					}
				}
				label = strings.TrimSpace(label)
				url = strings.TrimSpace(url)
				if label != "" && url != "" {
					lines = append(lines, fmt.Sprintf("[%s](%s)", label, url))
				} else if label != "" {
					lines = append(lines, label)
				}
				return
			case "a":
				txt, _ := node["text"].(string)
				href, _ := node["href"].(string)
				if txt != "" && href != "" {
					lines = append(lines, fmt.Sprintf("[%s](%s)", strings.TrimSpace(txt), strings.TrimSpace(href)))
				} else if strings.TrimSpace(txt) != "" {
					lines = append(lines, strings.TrimSpace(txt))
				}
				return
			case "at":
				name, _ := node["user_name"].(string)
				if name == "" {
					name, _ = node["user_id"].(string)
				}
				if strings.TrimSpace(name) != "" {
					lines = append(lines, "@"+strings.TrimSpace(name))
				}
				return
			}
			if tm, ok := node["text"].(map[string]any); ok {
				walk(tm, depth+1)
			}
			for _, key := range []string{"body", "elements", "fields", "actions", "columns"} {
				if child, exists := node[key]; exists {
					walk(child, depth+1)
				}
			}
		}
	}

	if bodyNode, ok := root["body"]; ok {
		walk(bodyNode, 0)
	}
	if els, ok := root["elements"]; ok {
		walk(els, 0)
	}
	bodyText := strings.TrimSpace(strings.Join(lines, "\n"))
	if title == "" && bodyText == "" {
		return ""
	}
	if title != "" && bodyText != "" {
		return fmt.Sprintf("<card title=%q>\n%s\n</card>", title, bodyText)
	}
	if title != "" {
		return fmt.Sprintf("<card title=%q></card>", title)
	}
	return bodyText
}
