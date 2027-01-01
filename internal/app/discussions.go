package app

// 讨论页（docs/features/discussions.md）：左边是讨论列表，中间是消息和输入区，右边可收起的一栏是详情、成员和关键消息。
// 数据都在常驻进程；窗口只轮询列表的变更序号，打开的讨论按版本取增量，历史分页往前取，不一次读进全部消息。

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
	"unsafe"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/internal/store"
	"posse/locales"
)

// 一页消息；读进来的消息最多 discWindow 条，再往前（后）翻时从另一头丢掉，内存不随翻过的页数一直涨
const (
	discPage   = 50
	discWindow = 10 * discPage
)

// --- 数据

type discMemberBrief struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Agent  string `json:"agent,omitempty"`
	BotID  string `json:"botId,omitempty"`
	Color  int    `json:"color,omitempty"`
	Avatar string `json:"avatar,omitempty"`
}

type discSummary struct {
	Key, Host, LocalID, Title, Description, ProjectID, ProjectName, ProjectPath, WorkspaceID, Status string
	Rev, MsgSeq, Changed                                                                             int64
	CreatedAt                                                                                        time.Time
	ArchivedAt                                                                                       *time.Time
	Last                                                                                             *discMessage
	Questions, Active, Pending, Members                                                              int
	MemberList                                                                                       []discMemberBrief
	PendingPerms                                                                                     int    // 本机活跃 worker 挂起等待裁决的工具权限审批数
	LiveWaiting                                                                                      int    // 本机活跃 worker 处于终端等待态（非挂起审批）的数量
	Summary, SummaryBy                                                                               string // 成员写的讨论摘要和写它的成员
	Lark                                                                                             bool   // 是否绑定了活跃的飞书渠道（结构化标识）
	LarkBotID, LarkChatID, LarkChatType, LarkChatName                                                string
	LarkSyncChatter                                                                                  bool   // 飞书群是否开启入站旁听同步普通同事消息
	BotID                                                                                            string // 非空表示该会话是指定机器人的并行 1:1 会话
	WorkspacePinned                                                                                  bool   // 该会话的工作项目是否由用户显式指定
	ParentKey                                                                                        string // 父会话 key（预留多层会话树）
}

type discMember struct {
	ID, Discussion, Name, Agent, Model, Effort, WorkspaceID, WorkspaceLabel, TaskID, Worker, Paused, Path string
	ConfigVersion, WorkerConfig, RecvSeq, Rev                                                             int64
	RemovedAt                                                                                             *time.Time
	Terminal                                                                                              *terminalInfo
	Owner                                                                                                 string // 拥有者的安装身份，空表示本机
	BotID                                                                                                 string // 关联的全局角色 ID（若有）
	Permission                                                                                            string // 成员权限档位（"" | ask | skip | readonly）
	Sandbox                                                                                               string // 成员沙箱边界（"" | readonly | workspace | host）
	ApplyPending                                                                                          bool   // 忙时暂存的配置改动将在下一轮派发前自动轮换生效
}

type discAttachment struct {
	ID, Name, Path, Type string
	Size                 int64
}

type discMessage struct {
	ID, Discussion, Kind, AuthorMember, AuthorName, AuthorAgent, Body, Quote, Target, TargetName, Execution, Question, Report, Outcome string
	Seq, Rev                                                                                                                           int64
	Targets                                                                                                                            []discTargetRef
	Attachments                                                                                                                        []discAttachment
	Card                                                                                                                               *store.ExternalCard
	KeyAt                                                                                                                              *time.Time
	CreatedAt                                                                                                                          time.Time
	AuthorID, KeyBy                                                                                                                    string
	Choices                                                                                                                            []string
	Multi                                                                                                                              bool
}

func (m discMessage) targetList() []discTargetRef {
	if len(m.Targets) > 0 {
		return m.Targets
	}
	if m.Target != "" || m.TargetName != "" {
		return []discTargetRef{{ID: m.Target, Name: m.TargetName, Execution: m.Execution}}
	}
	return nil
}

type discExec struct {
	ID, Discussion, Member, Message, RetryOf, State, Reason, TaskID, Worker, Agent, Model, Effort, WorkspaceID, WorkspaceLabel, Reply string
	ConfigVersion, Rev, QueueOrder                                                                                                    int64
	Confirmed, Terminal                                                                                                               bool
	ContextLen, Acked, TraceCount                                                                                                     int
	CreatedAt                                                                                                                         time.Time
	StartedAt, EndedAt                                                                                                                *time.Time
	Owner                                                                                                                             string
	Deliverable                                                                                                                       *store.ExecTraceDeliverable
}

type discList struct {
	Seq   int64
	Items []discSummary
	Self  string // 本机安装身份：别人 @ 了你时发通知
}

type discPerm struct {
	ID                 string    `json:"id"`
	ExecID             string    `json:"execId"`
	Worker             string    `json:"worker"`
	Member             string    `json:"member"`
	Agent              string    `json:"agent"`
	Tool               string    `json:"tool"`
	Summary            string    `json:"summary"`
	FullCommand        string    `json:"fullCommand,omitempty"`
	Workspace          string    `json:"workspace,omitempty"`
	BlockedSegments    []string  `json:"blockedSegments,omitempty"`
	RuleLabel          string    `json:"ruleLabel,omitempty"`
	AllowRoundEligible bool      `json:"allowRoundEligible,omitempty"`
	CreatedAt          time.Time `json:"createdAt"`
}

type discResolvedPerm struct {
	ID         string    `json:"id"`
	Worker     string    `json:"worker"`
	Agent      string    `json:"agent"`
	Tool       string    `json:"tool"`
	Summary    string    `json:"summary"`
	Workspace  string    `json:"workspace,omitempty"`
	RuleLabel  string    `json:"ruleLabel,omitempty"`
	Behavior   string    `json:"behavior"`
	Source     string    `json:"source"`
	CreatedAt  time.Time `json:"createdAt"`
	ResolvedAt time.Time `json:"resolvedAt"`
}

type discView struct {
	Discussion          discSummary
	Members             []discMember
	Messages            []discMessage
	Executions          []discExec
	Key                 []discMessage
	More                bool
	MoreAfter           bool
	Delta               bool
	Live                map[string]string       // worker 终端 ID → agent 状态，"gone" 是终端不在了
	Progress            map[string]discProgress // 活跃执行的实时进度（仅本机拥有）
	Permissions         []discPerm              // 活跃 worker 上挂起等待审批的工具权限请求（仅本机拥有）
	ResolvedPermissions []discResolvedPerm      // 近期已裁决的工具权限回显（含决策来源）
	// 以下顶层实时字段仅在全量加载与 since > 0 增量轮询时刷新；历史翻页（before/after/around）绝不覆盖清空。
	QueuedDrafts     []store.DiscQueuedMessage              `json:"queuedDrafts,omitempty"`
	QueuePaused      bool                                   `json:"queuePaused,omitempty"`
	QueuePauseReason string                                 `json:"queuePauseReason,omitempty"`
	QueuePauseError  string                                 `json:"queuePauseError,omitempty"`
	MemberTasks      map[string]rpc.SessionChatTasksState   `json:"memberTasks,omitempty"`
	MemberTodos      map[string][]history.TodoItem          `json:"memberTodos,omitempty"`
	MemberContext    map[string]rpc.SessionChatContextBrief `json:"memberContext,omitempty"`
}

// discPoll 是一次轮询拿到的讨论数据：列表（序号没变时 Items 为空）和打开的讨论（全量或增量）。
type discPoll struct {
	list  *discList
	view  *discView
	key   string
	since int64
	gen   int64 // 发出时的意图代号（discGen）
}

type discStatEntry struct {
	missing bool
	at      time.Time
}

const discStatTTL = 5 * time.Second

// discListItem 是消息虚拟列表的单行数据（分页、旁听/静默折叠胶囊、带可选回合分隔线的正文消息、超长 Markdown 续块、归左 Agent 执行行）。
type discListItem struct {
	kind             string
	msg              discMessage
	turnIdx          int
	hasTurnHeader    bool
	turnHeader       *discTurnSummary
	execs            []discExec
	chatter          discChatterGroup
	silentGroup      discSilentGroup
	syntheticQuote   *feishuDisplayQuote
	supersededDrafts []discMessage
	mdChunkIdx       int
	mdChunkCount     int
	mdBlocks         []mdBlock
	mdTopGap         discMDGapKind
	mdChunkSig       uint64
}

func discListItemKey(it discListItem) string {
	switch it.kind {
	case "msg":
		return it.msg.ID
	case "msg_md":
		return "msg-md:" + it.msg.ID + ":" + strconv.Itoa(it.mdChunkIdx)
	case "exec_left":
		return "execleft-" + it.msg.ID
	case "chatter_group":
		return it.chatter.ID
	case "silent_group":
		return it.silentGroup.ID
	default:
		return it.kind
	}
}

// discListRow 是消息区虚拟列表的可比较行快照：仅保留行键与行级结构指纹，
// 使 MyGo ui.List 使用 O(1) 值相等判断复用未变动的已挂载行节点与测宽缓存。
type discListRow struct {
	key string
	sig uint64
}

func discListRowKey(r discListRow) string { return r.key }

// discDetail 是打开的讨论在窗口里的样子：只有读进来的那几页消息。
type discDetail struct {
	key     string
	info    discSummary
	members []discMember
	msgs    []discMessage // 按序号升序
	execs   map[string]discExec
	keyMsgs []discMessage
	more    bool // 前面还有没读进来的消息
	// moreAfter 是读进来的不是最新的一段（定位到远处、往前翻丢掉了后面）：新消息不接上来，给「跳到最新」
	moreAfter                bool
	rev                      int64
	md                       map[string][]mdBlock                   // 消息 ID → 解析好的 Markdown，配合 mdBody 按正文变化增量重解析
	mdBody                   map[string]string                      // 消息 ID → 已解析的原文，用于流式正文更新时精准失效缓存
	mdChunks                 map[string][]discMDChunk               // 消息 ID → 块级虚拟化切分结果缓存（nil 表示未超阈值无需拆分）
	cardTables               map[string]discCachedCardTable         // 消息 ID → 飞书卡片 2.0 表格转 mdTable 缓存（含列宽测算）
	disableMDChunk           bool                                   // 仅单测/基准开关：关闭块级虚拟化用于同场景对比基线
	live                     map[string]string                      // worker 终端的实时状态，每次轮询都换
	progress                 map[string]discProgress                // 本机活跃执行的实时进度，每次轮询都换
	perms                    []discPerm                             // 本机活跃 worker 上挂起等待裁决的权限请求，每次轮询都换
	resolvedPerms            []discResolvedPerm                     // 近期已裁决的权限审批回显（含决策来源）
	queuedDrafts             []store.DiscQueuedMessage              // 持久化预发送队列（不落 disc_messages，不提前发飞书）
	queuePaused              bool                                   // 预发送队列是否处于暂停态
	queuePauseReason         string                                 // 暂停原因（user_stop | send_failed）
	queuePauseError          string                                 // send_failed 时的失败明细
	memberTasks              map[string]rpc.SessionChatTasksState   // 成员多级后台任务树快照
	memberTodos              map[string][]history.TodoItem          // 成员实时 Todo 列表
	memberContext            map[string]rpc.SessionChatContextBrief // 成员上下文窗口占用摘要（含空闲回收离线回退）
	scroll                   *ui.ScrollState                        // 每个群聊独立的滚动状态，防止分屏双群聊共用 Handle 或切焦点跳顶
	listEl                   *ui.ListElement[discListRow, string]   // 当前挂载的消息区虚拟列表（按群聊独立保持）
	listEpoch                uint64                                 // 仅在 around 远距整页替换时递增，驱动重建干净滚动上下文
	listReady                bool                                   // 是否已完成首帧 FollowEnd 初始化
	pendingScrollEnd         bool                                   // 待下一帧列表挂载后立即滚到底部
	pendingHoldPlace         bool                                   // 待下一帧列表挂载后保持当前位置
	follow                   bool                                   // 停在底部：新消息来了跟着滚（按群聊独立保持）
	seen                     int64                                  // 该群聊看过的最新序号（按群聊独立计算未读气泡）
	loadingOlder             bool                                   // 该群聊正在拉取更早一页
	olderErr                 string                                 // 该群聊上次拉取更早一页失败文案
	olderRetryAt             time.Time                              // 该群聊更早页自动预加载失败退避截止时间
	loadingNewer             bool                                   // 该群聊正在拉取更新一页
	newerErr                 string                                 // 该群聊上次拉取更新一页失败文案
	newerRetryAt             time.Time                              // 该群聊更新页自动预加载失败退避截止时间
	loadingAround            bool                                   // 该群聊正在执行远距定位整页拉取
	pendingManualOlderReveal string                                 // 手动点顶部加载旧页后的一次性温和揭示锚点 ID
	// summaryMD 是解析好的摘要，summarySrc 是它对应的原文（摘要换了才重新解析）
	summaryMD  []mdBlock
	summarySrc string

	// 派生查询索引缓存（仅界面线程读写），避免每帧在渲染消息时 O(N) 扫描 msgs/execs 与同步 os.Stat
	indexGen          int64
	msgSig            [4]any
	msgIdx            map[string]int
	answeredBody      map[string]string
	execSig           [3]int64
	execByMsg         map[string][]string
	execByReply       map[string]string
	retriedExec       map[string]bool
	statCache         map[string]discStatEntry
	mentionSig        [5]any
	mentionKnownNames []string
	mentionSelfNames  []string
	mentionHash       uint64
}

func (d *discDetail) pagingBusy() bool {
	return d != nil && (d.loadingOlder || d.loadingNewer || d.loadingAround)
}

// alive 报告执行卡上的 worker 终端现在还在不在：按实时状态，没有时用执行记录带来的。
func (d *discDetail) alive(x discExec) bool {
	if st, ok := d.live[x.Worker]; ok {
		return st != "gone"
	}
	return x.Terminal
}

// trim 把读进来的消息限制在 discWindow 条：keepNewest 时丢最早的，否则丢最新的；
// 同时放掉丢掉的消息的 Markdown 缓存和不再用到的已结束执行。
func (d *discDetail) trim(keepNewest bool) {
	if extra := len(d.msgs) - discWindow; extra > 0 {
		if keepNewest {
			d.msgs, d.more = slices.Clone(d.msgs[extra:]), true
		} else {
			d.msgs, d.moreAfter = slices.Clone(d.msgs[:discWindow]), true
		}
	}
	shown := make(map[string]bool, len(d.msgs))
	for _, m := range d.msgs {
		shown[m.ID] = true
	}
	for id := range d.md {
		if !shown[id] {
			delete(d.md, id)
			delete(d.mdBody, id)
			delete(d.mdChunks, id)
		}
	}
	for id := range d.mdBody {
		if !shown[id] {
			delete(d.mdBody, id)
			delete(d.mdChunks, id)
		}
	}
	for id := range d.mdChunks {
		if !shown[id] {
			delete(d.mdChunks, id)
		}
	}
	for id := range d.cardTables {
		if !shown[id] {
			delete(d.cardTables, id)
		}
	}
	for id, x := range d.execs {
		switch x.State {
		case "queued", "held", "blocked", "starting", "running", "waiting":
			continue
		}
		if !shown[x.Message] && !shown[x.Reply] {
			delete(d.execs, id)
		}
	}
	if len(d.statCache) > 256 {
		clear(d.statCache)
	}
	d.invalidateIndex()
}

func (d *discDetail) invalidateIndex() {
	d.indexGen++
}

func (d *discDetail) ensureMsgIndex() {
	var firstID, lastID string
	if n := len(d.msgs); n > 0 {
		firstID, lastID = d.msgs[0].ID, d.msgs[n-1].ID
	}
	sig := [4]any{len(d.msgs), firstID, lastID, d.indexGen}
	if d.msgIdx != nil && d.msgSig == sig {
		return
	}
	d.msgSig = sig
	if d.msgIdx == nil {
		d.msgIdx = make(map[string]int, len(d.msgs))
	} else {
		clear(d.msgIdx)
	}
	if d.answeredBody == nil {
		d.answeredBody = make(map[string]string)
	} else {
		clear(d.answeredBody)
	}
	for i, m := range d.msgs {
		d.msgIdx[m.ID] = i
		if m.Kind == "answer" && m.Question != "" {
			d.answeredBody[m.Question] = m.Body
		}
	}
}

func (d *discDetail) ensureExecIndex() {
	sig := [3]int64{int64(len(d.execs)), d.rev, d.indexGen}
	if d.execByMsg != nil && d.execSig == sig {
		return
	}
	d.execSig = sig
	if d.execByMsg == nil {
		d.execByMsg = make(map[string][]string, len(d.execs))
	} else {
		clear(d.execByMsg)
	}
	if d.execByReply == nil {
		d.execByReply = make(map[string]string, len(d.execs))
	} else {
		clear(d.execByReply)
	}
	if d.retriedExec == nil {
		d.retriedExec = make(map[string]bool)
	} else {
		clear(d.retriedExec)
	}
	for id, x := range d.execs {
		if x.Message != "" {
			d.execByMsg[x.Message] = append(d.execByMsg[x.Message], id)
		}
		if x.Reply != "" {
			d.execByReply[x.Reply] = id
		}
		if x.RetryOf != "" {
			d.retriedExec[x.RetryOf] = true
		}
	}
}

func (d *discDetail) msgIndex(id string) int {
	if id == "" {
		return -1
	}
	d.ensureMsgIndex()
	if i, ok := d.msgIdx[id]; ok && i >= 0 && i < len(d.msgs) && d.msgs[i].ID == id {
		return i
	}
	// 兼容外部（如单测）原地修改 d.msgs 某项 ID 的情况：触发一次重建后再查
	d.indexGen++
	d.ensureMsgIndex()
	if i, ok := d.msgIdx[id]; ok && i >= 0 && i < len(d.msgs) && d.msgs[i].ID == id {
		return i
	}
	return -1
}

func (d *discDetail) msg(id string) *discMessage {
	if i := d.msgIndex(id); i >= 0 {
		return &d.msgs[i]
	}
	return nil
}

func (d *discDetail) member(id string) *discMember {
	for i := range d.members {
		if d.members[i].ID == id {
			return &d.members[i]
		}
	}
	return nil
}

// execsFor 是这条消息上每个目标成员最近的一轮执行（重试过的取最后一轮），按目标先后顺序排好。
func (d *discDetail) execsFor(msgID string, targets []discTargetRef) []discExec {
	if len(d.execs) == 0 {
		return nil
	}
	d.ensureExecIndex()
	ids := d.execByMsg[msgID]
	if len(ids) == 0 {
		return nil
	}
	latest := make(map[string]discExec, len(ids))
	for _, id := range ids {
		x, ok := d.execs[id]
		if !ok || x.Message != msgID {
			continue
		}
		if cur, ok := latest[x.Member]; !ok || x.CreatedAt.After(cur.CreatedAt) {
			latest[x.Member] = x
		}
	}
	if len(latest) == 0 {
		return nil
	}
	out := make([]discExec, 0, len(latest))
	seen := make(map[string]bool, len(latest))
	for _, t := range targets {
		if x, ok := latest[t.ID]; ok {
			out = append(out, x)
			seen[t.ID] = true
		}
	}
	var extra []discExec
	for mem, x := range latest {
		if !seen[mem] {
			extra = append(extra, x)
		}
	}
	slices.SortFunc(extra, func(a, b discExec) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return append(out, extra...)
}

// attachmentMissing 报告附件路径在磁盘上是否缺失，短时缓存结果避免每帧重绘同步执行 os.Stat。
func (d *discDetail) attachmentMissing(abs string) bool {
	now := time.Now()
	if e, ok := d.statCache[abs]; ok && now.Sub(e.at) < discStatTTL {
		return e.missing
	}
	_, err := os.Stat(abs)
	if d.statCache == nil {
		d.statCache = make(map[string]discStatEntry)
	}
	d.statCache[abs] = discStatEntry{missing: err != nil, at: now}
	return err != nil
}

func (d *discDetail) permsForExec(execID string) []discPerm {
	if execID == "" || len(d.perms) == 0 {
		return nil
	}
	var out []discPerm
	for _, perm := range d.perms {
		if perm.ExecID == execID {
			out = append(out, perm)
		}
	}
	return out
}

func (d *discDetail) activeExecForMember(memberID, excludeExecID string) *discExec {
	for _, x := range d.execs {
		if x.Member == memberID && x.ID != excludeExecID && (x.State == "starting" || x.State == "running" || x.State == "waiting") {
			xc := x
			return &xc
		}
	}
	return nil
}

// isFirstPendingForMember 报告 execID 是否是该成员待执行队列里的最前一条（排除同成员更早的 queued/held/blocked）。
// 排序键与 discSortedPendingExecs 及服务端调度一致（QueueOrder 优先，回退 CreatedAt 毫秒）。
func (d *discDetail) isFirstPendingForMember(memberID, execID string) bool {
	cur, ok := d.execs[execID]
	if !ok {
		return false
	}
	curKey := discExecOrderKey(cur)
	for _, x := range d.execs {
		if x.Member != memberID || x.ID == execID {
			continue
		}
		if x.State != "queued" && x.State != "held" && x.State != "blocked" {
			continue
		}
		xKey := discExecOrderKey(x)
		if xKey < curKey || (xKey == curKey && (x.CreatedAt.Before(cur.CreatedAt) || (x.CreatedAt.Equal(cur.CreatedAt) && x.ID < cur.ID))) {
			return false
		}
	}
	return true
}

// writable 报告会话是否处于可写（活跃）状态。
func (d *discDetail) writable() bool { return d != nil && d.info.Status == "active" }

func (d *discDetail) answerBody(questionID string) (string, bool) {
	if questionID == "" {
		return "", false
	}
	d.ensureMsgIndex()
	body, ok := d.answeredBody[questionID]
	return body, ok
}

// hasVisibleReply 报告某轮执行对应的回复消息是否已在当前消息窗口中可见，供请求行去重过程入口。
func (d *discDetail) hasVisibleReply(execID string) bool {
	if execID == "" {
		return false
	}
	for _, m := range d.msgs {
		if m.Kind == "reply" && m.Execution == execID {
			return true
		}
	}
	return false
}

// merge 把增量并进来：消息按 ID 替换或按序号插入，执行、成员按 ID 替换，关键消息跟着消息的标记增减。
func (d *discDetail) merge(v discView) {
	wasFollow := d.follow && !d.moreAfter
	prevLen := len(d.msgs)
	prevSeq := d.info.MsgSeq
	d.info = v.Discussion
	for _, m := range v.Messages {
		if i := slices.IndexFunc(d.msgs, func(x discMessage) bool { return x.ID == m.ID }); i >= 0 {
			d.msgs[i] = m
		} else if !d.moreAfter && (len(d.msgs) == 0 || m.Seq > d.msgs[len(d.msgs)-1].Seq) {
			// 停在最新的一段时新消息接上来；看着更早的一段时不接，由「跳到最新」重新取
			d.msgs = append(d.msgs, m)
		}
		k := slices.IndexFunc(d.keyMsgs, func(x discMessage) bool { return x.ID == m.ID })
		switch {
		case m.KeyAt != nil && k < 0:
			d.keyMsgs = append(d.keyMsgs, m)
		case m.KeyAt != nil:
			d.keyMsgs[k] = m
		case k >= 0:
			d.keyMsgs = slices.Delete(d.keyMsgs, k, k+1)
		}
	}
	slices.SortFunc(d.msgs, func(a, b discMessage) int { return cmp.Compare(a.Seq, b.Seq) })
	slices.SortFunc(d.keyMsgs, func(a, b discMessage) int { return cmp.Compare(a.Seq, b.Seq) })
	for _, x := range v.Executions {
		d.execs[x.ID] = x
	}
	for _, m := range v.Members {
		if i := slices.IndexFunc(d.members, func(x discMember) bool { return x.ID == m.ID }); i >= 0 {
			d.members[i] = m
		} else {
			d.members = append(d.members, m)
		}
	}
	d.rev = v.Discussion.Rev
	d.trim(true)
	// 处于底部跟随态并合入新消息时保持 pendingScrollEnd，避免长消息跨帧测高尚未落底前把 d.follow 误杀为 false。
	if wasFollow && !d.moreAfter && (len(d.msgs) > prevLen || d.info.MsgSeq > prevSeq) {
		d.pendingScrollEnd = true
	}
}

func newDiscDetail(v discView) *discDetail {
	d := &discDetail{
		key:              v.Discussion.Key,
		info:             v.Discussion,
		msgs:             v.Messages,
		members:          v.Members,
		keyMsgs:          v.Key,
		more:             v.More,
		moreAfter:        v.MoreAfter,
		rev:              v.Discussion.Rev,
		execs:            map[string]discExec{},
		md:               map[string][]mdBlock{},
		live:             v.Live,
		progress:         v.Progress,
		perms:            v.Permissions,
		resolvedPerms:    v.ResolvedPermissions,
		queuedDrafts:     v.QueuedDrafts,
		queuePaused:      v.QueuePaused,
		queuePauseReason: v.QueuePauseReason,
		queuePauseError:  v.QueuePauseError,
		memberTasks:      v.MemberTasks,
		memberTodos:      v.MemberTodos,
		memberContext:    v.MemberContext,
		follow:           true,
	}
	for _, x := range v.Executions {
		d.execs[x.ID] = x
	}
	return d
}

func (d *discDetail) scrollState() *ui.ScrollState {
	if d.scroll == nil {
		d.scroll = ui.NewScrollState()
	}
	return d.scroll
}

func (d *discDetail) holdPlace() {
	if d == nil {
		return
	}
	d.follow = false
	d.pendingHoldPlace = true
	if d.listEl != nil && d.listEl.Valid() {
		d.listEl.HoldPlace()
	}
}

// stickBottom 回到底部并跟随新消息（整页换上、发出消息、回答之后、跳到最新）：位置和跟随一起设，
// 不然往上翻着时会被当成用户离开了底部。
func (b *discBoard) stickBottom() {
	if b.d != nil {
		b.d.follow = true
		b.d.pendingScrollEnd = true
		b.d.scrollState().ScrollTo(0, math.MaxFloat32)
		if b.d.listEl != nil && b.d.listEl.Valid() {
			b.d.listEl.ScrollToEnd()
		}
	}
}

// discBoard 是讨论页在窗口里的状态。
type discBoard struct {
	list    []discSummary
	sel     string
	d       *discDetail
	details map[string]*discDetail // 已打开群聊 Tab 的详情缓存，支撑分屏多群聊同屏查看
	// reveal 是下一帧要滚进视野的消息（滚过就清掉，revealed 记下最后滚到的那条）；
	// flash 是跳过去后高亮两秒的消息（搜索结果、关键消息、引用）
	reveal    string
	revealed  string
	revealSeq uint64
	flash     string
	flashAt   time.Time
	older     bool // 当前焦点讨论是否正在分页（按房间状态归属于 discDetail，此字段同步给单测与焦点视图查询）

	// 输入区：当前草稿内嵌，切换后留在 drafts 中。
	discDraft
	drafts          map[string]discDraft
	focusInput      string // 切回群聊标签时一次性把键盘焦点交给对应群聊输入框
	inputFocusedKey string // 保留式重建期间维持当前讨论输入框的键盘焦点
	enterSendKey    string // 纯回车拦截后在下一帧触发对应群聊发送（避免与 Shift+Enter 换行和 @ 选人冲突）
	enterSendText   string // 纯回车瞬间从 k.Text() 捕获的正文快照，防止同帧后续输入混入

	panel         bool // 右边一栏开着
	panelDrag     rightPanelDrag
	bodyW         float32 // 缓存当前群聊主区域宽度，避免 markDirty 重建时首帧退化为 0 闪空
	bodyKey       string
	panelAnimInit bool
	panelAnimVal  float32
	panelAnimVel  float32
	panelAnimKey  string
	search        string
	hits          []discMessage
	searchQ       string // 已提交的搜索词
	searchSeq     uint64
	uiRev         uint64          // 讨论页本地交互代号（多选草稿、搜索等），后台轮询不推进
	restarting    map[string]bool // 正在原地重启会话的讨论键，防止连点重入

	edit discEditForm
	self string // 本机安装身份（列表带回来）

	view ui.Rect // 消息区上一帧的位置：图片只解码看得见的

	// 执行过程折叠状态和按需拉取的缓存（只在内存，不写 ui.json）
	traceOpen         map[string]bool
	traceData         map[string]discExecTrace
	traceBusy         map[string]bool
	traceAt           map[string]time.Time
	permBusy          map[string]bool
	permExpanded      map[string]bool
	permErr           map[string]string
	extCardFallback   map[string]bool
	cardPanelOpen     map[string]bool
	inspectorExpanded map[string]bool
	choiceNotes       map[string]string
	pendingWorker     map[string]discBotPendingInfo
	filter            map[string]string
	chatterExpanded   map[string]bool
	showSilentTurns   map[string]bool
	draftOpen         map[string]bool
	subtaskOpen       map[string]bool
	insTab            map[string]string
	memCache          map[string]discBotMemCache

	// 会话内 Tab 栏（终端 / 文件 / Diff）、底部停靠栈状态、内嵌终端连接与右侧复用侧边栏当前页签
	tabStates      map[string]*discTabState
	dockStates     map[string]*discDockState
	termViews      map[string]*termView
	rightTab       string // ""=会话 | "files"=文件 | "history"=历史 | "skills"=技能
	returnKey      string // 只读查看已归档会话时记住来源活跃会话，支持不恢复归档直接一键返回
	hist           discHistoryState
	focusTermID    string
	botMenuOpen    map[string]bool  // 跨保留式重建保活侧栏机器人分组头已展开的悬停菜单
	onDiscRowBuild func(key string) // 仅单测/基准挂载，用于统计虚拟列表实际构建的行次
}

// discHistoryState 保存机器人页右侧「历史」页签的二级切页与筛选状态。
type discHistoryState struct {
	tab          string             // ""=对话记录 | "sessions"=底层会话
	chatQuery    string             // 对话记录搜索词
	chatQuerySig *ui.Signal[string] // 持久化输入信号，避免重建破坏 textEdit.carry 与中文 IME 预编辑
	chatScope    string             // ""=当前机器人 | "all_bots"=全部机器人
	chatStatus   string             // ""=仅已归档 | "all"=全部对话（含活跃）
	sessScope    string             // ""=当前机器人 | "all_bots"=全部机器人 | "project"=当前项目全部
}

func (h *discHistoryState) ensureChatQuerySig() *ui.Signal[string] {
	if h.chatQuerySig == nil {
		h.chatQuerySig = ui.NewSignal(h.chatQuery)
	}
	return h.chatQuerySig
}

func (h *discHistoryState) setChatQuery(v string) {
	h.chatQuery = v
	if h.chatQuerySig != nil && h.chatQuerySig.Peek() != v {
		h.chatQuerySig.Set(v)
	}
}

type discEditForm struct {
	open        bool
	title, desc string
	ws          string
}

// --- 轮询

// wantedDisc 是轮询要取详情的讨论和它已有的版本（0 表示要全量）。
func (a *app) wantedDisc() (string, int64) {
	a.discMu.Lock()
	defer a.discMu.Unlock()
	return a.discWant, a.discWantRev
}

// discGen 是「要取什么」这个意图的代号：每次换讨论、跳到最新、离开页面都加一。
// 轮询结果带着发出时的代号回来，代号变了就是过期的，不应用、也不把版本写回去。
func (a *app) discGen() int64 {
	a.discMu.Lock()
	defer a.discMu.Unlock()
	return a.discWantGen
}

// setWantedDisc 换一个新的意图（换讨论、跳到最新、离开页面）：之前发出的轮询结果都作废。
func (a *app) setWantedDisc(key string, rev int64) {
	a.discMu.Lock()
	a.discWant, a.discWantRev = key, rev
	a.discWantGen++
	a.discMu.Unlock()
}

// advanceWantedDisc 是应用了一次轮询结果之后往前推版本：只在意图没换过时才推。
func (a *app) advanceWantedDisc(key string, rev, gen int64) {
	a.discMu.Lock()
	if a.discWant == key && a.discWantGen == gen {
		a.discWantRev = rev
	}
	a.discMu.Unlock()
}

// pollDiscussions 只读取本机讨论：列表只在变更序号变了时才取全；打开的讨论按版本取增量。
func (a *app) pollDiscussions(call func(method string, params, out any) error) *discPoll {
	var l discList
	if call("discussion.list", map[string]any{"since": a.discSeq.Load()}, &l) != nil {
		return nil
	}
	p := discPoll{}
	if l.Items != nil {
		p.list = &l
	}
	a.discMu.Lock()
	key, since, gen := a.discWant, a.discWantRev, a.discWantGen
	a.discMu.Unlock()
	if key != "" {
		var v discView
		if call("discussion.show", map[string]any{"discussion": key, "since": since, "limit": discPage}, &v) == nil {
			p.view, p.key, p.since, p.gen = &v, key, since, gen
		}
	}
	// 增量是空的也交上去：里面带着 worker 终端的实时状态；和上次一样时 refreshDiscussions 会跳过重建
	if p.list != nil || p.view != nil {
		return &p
	}
	return nil
}

// applyDiscussions 在主线程里把轮询结果交给界面，并为没在看的讨论里的问题和回复发通知。
func (a *app) applyDiscussions(p *discPoll) {
	if p == nil {
		return
	}
	b := &a.disc
	listChanged := false
	if p.list != nil {
		a.discSeq.Store(p.list.Seq)
		prevLoaded := a.discLoaded
		prevSelf := b.self
		prevList := b.list
		prevSel := b.sel
		prevSelected := a.selected
		b.self = p.list.Self
		old := map[string]discSummary{}
		for _, s := range b.list {
			old[s.Key] = s
		}
		b.list = sortDiscussions(p.list.Items)
		if a.discLoaded {
			for _, s := range b.list {
				a.discNotice(old[s.Key], s)
			}
		}
		a.discLoaded = true
		live := make(map[string]bool, len(b.list))
		for _, s := range b.list {
			live[s.Key] = true
		}
		if len(b.details) > 0 {
			for k, detail := range b.details {
				if !live[k] {
					b.pruneRemovedDetailState(detail)
					delete(b.details, k)
				}
			}
		}
		if b.d != nil && !live[b.d.key] {
			b.pruneRemovedDetailState(b.d)
		}
		for k, ds := range b.dockStates {
			if !live[k] {
				ds.cancelTimers()
				delete(b.dockStates, k)
			}
		}
		for _, s := range b.list {
			if s.Status == "archived" {
				if ds := b.dockStates[s.Key]; ds != nil {
					ds.cancelTimers()
				}
			}
		}
		for k := range b.pendingWorker {
			if !live[k] {
				delete(b.pendingWorker, k)
			}
		}
		for k := range b.inspectorExpanded {
			if idx := strings.LastIndex(k, ":"); idx < 0 || !live[k[:idx]] {
				delete(b.inspectorExpanded, k)
			}
		}
		if b.sel != "" && a.discussion(b.sel) == nil {
			b.sel, b.d = "", nil
			a.setWantedDisc("", 0)
		}
		if isDiscKey(a.selected) && a.discussion(discRoomKey(a.selected)) == nil {
			a.closeBoard()
		}
		if !prevLoaded || prevSelf != b.self || prevSel != b.sel || prevSelected != a.selected || !reflect.DeepEqual(prevList, b.list) {
			listChanged = true
		}
	}
	viewApplied := false
	// 发出之后意图换过了（跳到最新、换了讨论）：这份结果过期，丢掉，等下一次按新意图取
	if v := p.view; v != nil && p.key == b.sel && p.gen == a.discGen() {
		viewApplied = true
		switch {
		case !v.Delta:
			b.d = newDiscDetail(*v)
			b.stickBottom()
		case b.d != nil && b.d.key == p.key && b.d.rev == p.since:
			b.d.merge(*v)
		}
		if b.d != nil && b.d.key == p.key {
			if v.Live != nil {
				b.d.live = v.Live
				b.d.progress = v.Progress
				b.d.perms = v.Permissions
				b.d.resolvedPerms = v.ResolvedPermissions
			}
			// 非历史翻页（全量首屏与 since > 0 增量轮询）统一同步顶层实时队列、多级任务树、Todo 与上下文读数。
			b.d.queuedDrafts = v.QueuedDrafts
			b.d.queuePaused = v.QueuePaused
			b.d.queuePauseReason = v.QueuePauseReason
			b.d.queuePauseError = v.QueuePauseError
			b.d.memberTasks = v.MemberTasks
			b.d.memberTodos = v.MemberTodos
			b.d.memberContext = v.MemberContext
			if b.d.info.Status == "archived" {
				if ds := b.dockStates[b.d.key]; ds != nil {
					ds.cancelTimers()
				}
			}
		}
		if b.d != nil {
			if b.details == nil {
				b.details = map[string]*discDetail{}
			}
			b.details[b.d.key] = b.d
			if len(b.multiAnswers) > 0 || len(b.choiceNotes) > 0 {
				for _, msg := range b.d.msgs {
					if msg.Kind == "answer" && msg.Question != "" {
						delete(b.multiAnswers, msg.Question)
						delete(b.choiceNotes, msg.Question)
					}
				}
			}
			if len(b.permExpanded) > 0 || len(b.permErr) > 0 {
				for _, rp := range b.d.resolvedPerms {
					delete(b.permExpanded, rp.ID)
					delete(b.permErr, rp.ID)
				}
			}
			a.advanceWantedDisc(b.sel, b.d.rev, p.gen)
		}
	}
	// 仅在侧栏可见列表/选中态实际变化时触发全量 markDirty；
	// 仅当前讨论室消息流或实时状态更新时走 markDiscDirty，保持侧栏与独立窗零重建隔离。
	if listChanged {
		a.updateBadge()
		a.markDirty()
		if owner := a.windowOwner(); owner != nil && owner.rolesWin.win != nil {
			owner.rolesWin.win.Invalidate()
		}
		return
	}
	if viewApplied {
		a.markDiscDirty()
	}
}

func (b *discBoard) pruneRemovedDetailState(detail *discDetail) {
	if detail == nil {
		return
	}
	delete(b.filter, detail.key)
	delete(b.insTab, detail.key)
	if ds := b.dockStates[detail.key]; ds != nil {
		ds.cancelTimers()
		delete(b.dockStates, detail.key)
	}
	for _, msg := range detail.msgs {
		delete(b.extCardFallback, msg.ID)
		delete(b.chatterExpanded, "chatter-"+msg.ID)
		if msg.Card != nil {
			for i := range msg.Card.Panels {
				delete(b.cardPanelOpen, fmt.Sprint(msg.ID, ":", i))
			}
		}
		if msg.Question != "" {
			delete(b.choiceNotes, msg.Question)
		}
	}
	for _, perm := range detail.perms {
		delete(b.permExpanded, perm.ID)
		delete(b.permErr, perm.ID)
	}
	for _, rp := range detail.resolvedPerms {
		delete(b.permExpanded, rp.ID)
		delete(b.permErr, rp.ID)
	}
}

// discNotice 发系统通知：成员提了问题、回复了，你没在看这个讨论时。同一次汇报不再经任务发第二次。
func (a *app) discNotice(prev, cur discSummary) {
	if prev.Key == "" || a.state.NotifyOff {
		return
	}
	if a.displayed() == a && a.win != nil && a.win.IsFocused() && a.activeDiscKey() == cur.Key {
		return
	}
	m := appL()
	if cur.Last == nil || prev.MsgSeq == cur.MsgSeq {
		return
	}
	var title string
	switch {
	case cur.Last.Kind == "question" && cur.Questions > prev.Questions:
		title = m.DiscNoticeQuestion(cur.Last.AuthorName)
	case cur.Last.Kind == "reply" && cur.Last.Outcome == "failed":
		title = m.DiscNoticeFailed(cur.Last.AuthorName)
	case cur.Last.Kind == "reply":
		title = m.DiscNoticeReply(cur.Last.AuthorName)
	default:
		return
	}
	a.showDiscNotice(cur, title)
}

func (a *app) showDiscNotice(cur discSummary, title string) {
	if a.screenSaverActive() {
		return
	}
	n := mygo.NewNotification(mygo.NotificationOptions{ID: "posse-disc:" + cur.Key, Title: title, Body: a.discDisplayTitle(cur), Group: "discussions"})
	go func() {
		if err := n.Show(); err != nil {
			log.Printf("notification: %v", err)
		}
	}()
}

// sortDiscussions：进行中的在前、按最近消息排，归档的放最后。
func sortDiscussions(in []discSummary) []discSummary {
	out := slices.Clone(in)
	last := func(s discSummary) time.Time {
		if s.Last != nil {
			return s.Last.CreatedAt
		}
		return s.CreatedAt
	}
	slices.SortStableFunc(out, func(x, y discSummary) int {
		if ax, ay := x.Status == "archived", y.Status == "archived"; ax != ay {
			if ax {
				return 1
			}
			return -1
		}
		return last(y).Compare(last(x))
	})
	return out
}

func (a *app) discussion(key string) *discSummary {
	for i := range a.disc.list {
		if a.disc.list[i].Key == key {
			return &a.disc.list[i]
		}
	}
	return nil
}

// discUnread 是讨论里你还没看过的消息数（阅读位置记在 ui.json，和 agent 接收无关）。
func (a *app) discUnread(s discSummary) int {
	read, ok := a.state.DiscRead[s.Key]
	if !ok {
		// 没打开过的讨论：自己建的、只有自己发言的不算未读
		if s.Last == nil || s.Last.Kind == "user" || s.Last.Kind == "answer" {
			return 0
		}
	}
	return int(max(0, s.MsgSeq-read))
}

func discLastMsgSeq(d *discDetail) int64 {
	if d == nil || len(d.msgs) == 0 {
		return 0
	}
	return d.msgs[len(d.msgs)-1].Seq
}

func discLatestSeq(d *discDetail) int64 {
	if d == nil {
		return 0
	}
	return max(discLastMsgSeq(d), d.info.MsgSeq)
}

func (a *app) discWindowFocused() bool {
	if a.win != nil {
		return a.win.IsFocused()
	}
	return a.focused.Load()
}

func (a *app) markDiscRead(key string, seq int64) {
	if key == "" || seq <= 0 {
		return
	}
	if a.state.DiscRead == nil {
		a.state.DiscRead = map[string]int64{}
	}
	if a.state.DiscRead[key] >= seq {
		return
	}
	a.state.DiscRead[key] = seq
	a.saveState()
	// 讨论详情刷新常走局部 markDiscDirty，不会重建侧栏；推进已读后通过 c.Post 排到当前帧/flush 后再 markDirty，
	// 既避免构建期（inBuild > 0）被吞，也避免在 ui.Watch/Effect 作用域内写 Signal 产生 WriteInOwnedScope 违规。
	if c := a.uiContext(); c != nil {
		c.Post(a.markDirty)
		return
	}
	a.markDirty()
}

func (a *app) openDiscussion(key string) {
	// 资源 ID 只属于它的来源主机，远端任务里的讨论不能按同名 ID 打开本机讨论。
	if a != a.windowOwner() {
		return
	}
	a.openDiscTab(key)
}

func (a *app) selectDiscussion(key string) {
	b := &a.disc
	if b.sel == key && b.d != nil {
		return
	}
	if b.d != nil {
		if b.details == nil {
			b.details = map[string]*discDetail{}
		}
		b.details[b.d.key] = b.d
	}
	b.saveDraft()
	if prevSel := b.sel; prevSel != "" && prevSel != key {
		if prevDS := b.dockStates[prevSel]; prevDS != nil {
			prevDS.closeTransientOverlays()
		}
	}
	cached := b.details[key]
	isArchivedKey := func(k string) bool {
		if k == "" {
			return false
		}
		if det := b.details[k]; det != nil {
			return det.info.Status == "archived"
		}
		if b.d != nil && b.d.key == k {
			return b.d.info.Status == "archived"
		}
		if s := a.discussion(k); s != nil {
			return s.Status == "archived"
		}
		return false
	}
	nextReturn := ""
	if isArchivedKey(key) {
		if b.returnKey != "" && b.returnKey != key && !isArchivedKey(b.returnKey) {
			nextReturn = b.returnKey
		} else if b.sel != "" && b.sel != key && !isArchivedKey(b.sel) {
			nextReturn = b.sel
		}
	}
	*b = discBoard{list: b.list, d: cached, details: b.details, panel: b.panel, self: b.self,
		discDraft: b.drafts[key], drafts: b.drafts, searchSeq: b.searchSeq,
		tabStates: b.tabStates, dockStates: b.dockStates, termViews: b.termViews, rightTab: b.rightTab, returnKey: nextReturn, hist: b.hist, botMenuOpen: b.botMenuOpen}
	b.sel = key
	if ds := b.dockStates[key]; ds != nil && ds.textSig != nil && ds.textSig.Peek() != b.text {
		ds.textSig.Set(b.text)
	}
	a.releaseInactiveDiscTermViews()
	var rev int64
	if cached != nil {
		rev = cached.rev
	}
	a.setWantedDisc(key, rev)
	a.pollForce.Store(true)
	if !a.refreshQueued.Swap(true) {
		go a.discussionRequest().refresh()
	}
}

// isExecLiveWaiting 报告本机活跃执行是否正卡在终端等待交互（非挂起权限审批，且排除 posse discussion ask 的 waiting 态）。
func (d *discDetail) isExecLiveWaiting(x discExec) bool {
	if x.State != "starting" && x.State != "running" {
		return false
	}
	if len(d.permsForExec(x.ID)) > 0 {
		return false
	}
	if pr, ok := d.progress[x.ID]; ok && pr.Waiting {
		return true
	}
	return x.Worker != "" && d.live[x.Worker] == agent.StatusWaiting
}

// hasLiveWaiting 报告当前讨论是否存在未进入 permissionHub 的终端等待态执行。
func (d *discDetail) hasLiveWaiting() bool {
	if d == nil {
		return false
	}
	for _, x := range d.execs {
		if d.isExecLiveWaiting(x) {
			return true
		}
	}
	return false
}

// discWaitingCount 返回讨论当前等待人工处理的条目数（未答提问 + 挂起工具权限审批 + 终端等待态）。
func discWaitingCount(s discSummary) int {
	return s.Questions + s.PendingPerms + s.LiveWaiting
}

// discCounts 是侧栏磁贴的标记：等你处理的问题/审批数和未读的讨论数。
// 与 groupChatsSidebar 实际可见集合对齐：全局机器人列表加载完毕后，跳过已删除机器人的不可见非飞书直聊。
func (a *app) discCounts() (questions, unread int) {
	owner := a.rolesOwner()
	rolesLoaded := owner != nil && owner.roles.loaded
	for _, s := range a.disc.list {
		if s.Status == "archived" || !isBotSidebarSummary(s) {
			continue
		}
		if rolesLoaded && !s.Lark && s.BotID != "" && a.findGlobalRole(s.BotID) == nil {
			continue
		}
		questions += discWaitingCount(s)
		if a.discUnread(s) > 0 {
			unread++
		}
	}
	for _, items := range a.botTaskItemsByRole() {
		for _, bt := range items {
			switch a.sessionStatus(bt.term) {
			case agent.StatusWaiting:
				questions++
			case statusUnread:
				unread++
			}
		}
	}
	return
}

// --- 群聊正文与详情栏

func accentBar(w float32, col style.Color) {
	ui.Box().Style(style.Width(w), style.AlignSelf(style.Stretch), style.Radius(full(w)), style.Background(col), style.NoShrink(true))
}

func discTag(text string, bg, fg style.Color, extra ...style.Attr) ui.Element {
	e := smallText(text, fg, style.Padding(2, 6), style.Radius(rSmall), style.Background(bg), style.NoShrink(true))
	if len(extra) > 0 {
		e.Style(extra...)
	}
	return e
}

func discQuoteAuthor(m locales.Messages, d *discDetail, q *discMessage) string {
	switch {
	case q.Kind == "reply" || q.Kind == "question" || q.Kind == "delegate":
		return q.AuthorName
	case q.AuthorName != "" && q.AuthorID != "":
		return q.AuthorName
	default:
		if q.Card != nil {
			if src := cmp.Or(strings.TrimSpace(q.AuthorName), strings.TrimSpace(q.Card.Source)); src != "" {
				return src
			}
		}
		if sender := parseFeishuDisplayBody(q.Body).Sender; sender != "" {
			return sender
		}
		return m.DiscYou()
	}
}

func discLoadPageRowLive(key, label string, loading func() bool, errFn func() string, onClick func()) {
	type state struct {
		busy   bool
		errMsg string
	}
	ui.Row().Key(key).Style(style.Justify(style.Center)).Children(func() {
		ui.DynamicOn(func() state {
			errMsg := ""
			if errFn != nil {
				errMsg = errFn()
			}
			return state{busy: loading(), errMsg: errMsg}
		}, func(st state) {
			switch {
			case st.busy:
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Padding(4, 8)).Children(func() {
					hexSpinner(fsSmall, style.Palette.Accent, L().CommonLoading())
					smallText(L().CommonLoading(), style.Palette.TextMuted, style.SingleLine(true))
				})
			case st.errMsg != "":
				btn := textButton(L().CommonRetry())
				btn.Tooltip(st.errMsg)
				pressable(btn).OnClick(onClick)
			default:
				pressable(textButton(label)).OnClick(onClick)
			}
		})
	})
}

func discFloatingPill(key, label string, tnum bool, onClick func()) {
	discFloatingPillLive(key, func() string { return label }, tnum, onClick)
}

func discFloatingPillLive(key string, label func() string, tnum bool, onClick func()) {
	ui.Row().Style(style.Position(style.Absolute), style.Bottom(12), style.Left(0), style.Right(0), style.Justify(style.Center)).Children(func() {
		pill := ui.Row().Key(key).Style(
			style.Gap(6), style.Padding(6, 12), style.Radius(full(28)), style.Align(style.Center),
			style.Background(style.Palette.Accent), style.Hover(style.Background(style.Palette.AccentHover)),
			style.Pressed(style.Background(style.Palette.AccentPressed)), hoverColorTransition,
		).Role(ui.RoleButton)
		pressable(pill)
		pill.Children(func() {
			styledIcon(iconArrowDown, fsSmall, style.Palette.AccentText)
			tx := ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.AccentText), style.FontWeight(style.Weight(fwMedium)))
			if tnum {
				tx.Style(style.FontFeatures("tnum"))
			}
		})
		elevFloat(pill)
		pill.OnClick(onClick)
	})
}

// discContentBody 是机器人/讨论会话的全高双栏布局（与工作区 mainWorkspaceShell 同构）：
// 作为单房间的持久壳，仅在切换讨论房间时重建外框；顶栏、主区（会话终端/文档/聊天消息流与底部输入区）、
// 右侧栏与开关按钮各自按最小结构键独立响应，避免后台轮询或普通 markDirty 销毁重建终端与输入框。
func (a *app) discContentBody(roomKey string) {
	c := ui.Current()
	b := &a.disc
	if b.bodyKey != roomKey {
		b.bodyKey, b.bodyW = roomKey, 0
	}
	syncRoom := func() (*discDetail, *workspace) {
		if b.sel != roomKey {
			a.selectDiscussion(roomKey)
		}
		d := a.discDetailFor(roomKey)
		if key, _ := a.wantedDisc(); key != roomKey {
			var rev int64
			if d != nil {
				rev = d.rev
			}
			a.setWantedDisc(roomKey, rev)
		}
		discWS := a.discWorkspaceObj(d)
		if discWS != nil && !discWS.Missing {
			if a.discFilesShown(d, discWS) {
				a.filesTick(discWS)
			} else {
				a.pollReposBackground(discWS)
			}
		}
		if d != nil {
			st := a.discTabsFor(d.key)
			a.syncDiscLiveWorkerTabs(d, st)
			a.pruneDiscSubTabs(d.key, st)
		}
		a.markRead(a.activeViewedTerminal())
		return d, discWS
	}
	initD, _ := syncRoom()
	// 纯只读互斥兜底：工作区文件栏开着时不展开群聊详情栏，杜绝渲染期写盘与同屏双右栏
	initPanelOpen := b.panel && initD != nil && !a.filesPanelOpen()
	slideTarget := float32(0)
	if initPanelOpen {
		slideTarget = 1
	}
	if !b.panelAnimInit || b.panelAnimKey != roomKey {
		b.panelAnimInit, b.panelAnimKey = true, roomKey
		b.panelAnimVal, b.panelAnimVel = slideTarget, 0
	}
	slide := ui.NewAnimated(b.panelAnimVal, panelSlideAnim)
	if b.panelAnimVal != slideTarget || b.panelAnimVel != 0 {
		anim := panelSlideAnim
		anim.Spring.Velocity = b.panelAnimVel
		slide.Animate(slideTarget, anim)
	}
	syncPanelAnim := func() {
		d := a.discDetailFor(roomKey)
		panelOpen := b.panel && d != nil && !a.filesPanelOpen()
		target := float32(0)
		if panelOpen {
			target = 1
		}
		if slideTarget != target {
			slideTarget = target
			slide.Animate(target, panelSlideAnim)
		}
	}
	ui.Watch(a.sigs.discSig().Get, func(_, _ uint64) {
		syncRoom()
		syncPanelAnim()
	})
	ui.Watch(slide.Get, func(v, _ float32) { b.panelAnimVal, b.panelAnimVel = v, slide.Velocity() })
	ui.OnCleanup(func() { b.panelAnimVal, b.panelAnimVel = slide.Peek(), slide.Velocity() })

	discHoldSig := ui.NewSignal(uint64(0))
	discHold := &dragHoldState{bump: func() {
		discHoldSig.Update(func(n uint64) uint64 { return n + 1 })
	}}

	body := ui.Row().Key("disc-body-"+roomKey).Style(
		style.Grow(1), style.MinHeight(0), style.Align(style.Stretch),
		style.Background(func() style.Color { return colors(curTheme()).card }),
		style.Overflow(style.Clip),
	)
	bodySize := body.Size()
	ui.Watch(bodySize.Get, func(sz, _ ui.Size) {
		if sz.Width > 0 && b.bodyKey == roomKey {
			b.bodyW = sz.Width
		}
	})
	drag := &b.panelDrag
	dragRev := ui.NewSignal(uint64(0))
	type panelMetrics struct {
		w, maxWidth, width, slotW, shown                 float32
		compact, hasDetail, panelOpen, hasPanel, covered bool
		resizable                                        bool
	}
	metrics := func() (pm panelMetrics) {
		a.sigs.discSig().Get()
		dragRev.Get()
		d := a.discDetailFor(roomKey)
		pm.hasDetail = d != nil
		pm.panelOpen = b.panel && pm.hasDetail && !a.filesPanelOpen()
		pm.w = cmp.Or(bodySize.Get().Width, b.bodyW)
		if pm.w <= 0 {
			return
		}
		pm.maxWidth = min(float32(filesPanelMax), pm.w-discMinMessages())
		pm.compact = pm.maxWidth < filesPanelMin
		pm.shown = panelSlideProgress(slide.Get())
		pm.resizable = pm.panelOpen && pm.shown >= 0.99 && !pm.compact
		if !pm.resizable {
			*drag = rightPanelDrag{}
		}
		pm.width = pm.w
		if !pm.compact {
			preferred := cmp.Or(drag.width, a.state.DiscPanelWidth, float32(discPanelDefault))
			pm.width = min(max(preferred, filesPanelMin), pm.maxWidth)
		}
		pm.slotW = panelSlotWidth(pm.width, pm.shown)
		pm.hasPanel = pm.hasDetail && (pm.panelOpen || pm.slotW > 0)
		pm.covered = pm.compact && pm.hasPanel
		return
	}
	rightReserve := func() float32 {
		pm := metrics()
		if !pm.hasDetail {
			return 0
		}
		if pm.w <= 0 || pm.compact {
			return buttonBox()
		}
		return max(0, buttonBox()-pm.slotW)
	}

	type discSlotKey struct {
		mainRev      uint64
		filesRev     uint64
		structHash   uint64
		theme        *ui.Theme
		reduceMotion bool
		locale       string
	}
	type discMainPaneKey struct {
		mode     string // "loading" | "term" | "doc" | "chat"
		subKey   string
		wsID     string
		runGen   int64
		running  bool
		hasTV    bool
		density  string
		archived bool
		theme    *ui.Theme
		locale   string
	}
	type discPanelBtnKey struct {
		open   bool
		theme  *ui.Theme
		locale string
	}

	body.Children(func() {
		ui.Show(func() bool { return metrics().w > 0 }, func() {
			// 左列：顶栏 + 正文（加载中或消息流/子 Tab）；不随 compact 阈值切换重建，保留顶栏尺寸、滚动位置与输入焦点。
			ui.Column().Key("disc-main-col").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Overflow(style.Clip)).IgnoreInput(func() bool {
				pm := metrics()
				return pm.covered && pm.panelOpen
			}).Children(func() {
				var lastTopKey discSlotKey
				var hasTopKey bool
				ui.DynamicOn(func() discSlotKey {
					a.sigs.discSig().Get()
					mainRev := a.sigs.ensure().Peek()
					discHoldSig.Get()
					th := curTheme()
					rm := reduceMotion(ui.Current())
					if hasTopKey && discHold.active() && lastTopKey.theme == th {
						return lastTopKey
					}
					lastTopKey = discSlotKey{
						mainRev:      mainRev,
						structHash:   a.discStructHash(roomKey),
						theme:        th,
						reduceMotion: rm,
						locale:       c.Locale(),
					}
					hasTopKey = true
					return lastTopKey
				}, func(discSlotKey) {
					a.sigs.inBuild++
					defer func() { a.sigs.inBuild-- }()
					d := a.discDetailFor(roomKey)
					discWS := a.discWorkspaceObj(d)
					withMenuHold(discHold, func() {
						a.discTopBar(d, discWS, roomKey, rightReserve)
					})
				})

				ui.Show(func() bool {
					pm := metrics()
					return !(pm.covered && pm.shown >= 1 && pm.panelOpen)
				}, func() {
					ui.Row().Key("disc-main-area").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Align(style.Stretch)).IgnoreInput(func() bool {
						pm := metrics()
						return pm.covered && pm.panelOpen
					}).Children(func() {
						ui.DynamicOn(func() discMainPaneKey {
							a.sigs.discSig().Get()
							d := a.discDetailFor(roomKey)
							if d == nil {
								return discMainPaneKey{mode: "loading", theme: curTheme(), locale: c.Locale()}
							}
							st := a.discTabsFor(d.key)
							a.syncDiscLiveWorkerTabs(d, st)
							a.pruneDiscSubTabs(d.key, st)
							if subTab, hasSub := a.activeDiscSubTab(st); hasSub {
								if subTab.termID != "" {
									_, ti := a.findTerminal(subTab.termID)
									running := ti != nil && ti.Running
									var runGen int64
									if ti != nil {
										runGen = ti.RunGen
									}
									var tv *termView
									if running {
										tv = a.discTermView(subTab.termID)
									}
									hasTV := running && tv != nil && tv.term != nil
									k := discMainPaneKey{
										mode:    "term",
										subKey:  subTab.termID,
										runGen:  runGen,
										running: running,
										hasTV:   hasTV,
										density: normalizePaneDensity(a.windowOwner().state.PaneDensity),
									}
									if !running || !hasTV {
										k.theme = curTheme()
										k.locale = c.Locale()
									}
									return k
								}
								return discMainPaneKey{
									mode:   "doc",
									subKey: subTab.key,
									wsID:   subTab.wsID,
								}
							}
							return discMainPaneKey{
								mode:     "chat",
								archived: d.info.Status == "archived",
							}
						}, func(k discMainPaneKey) {
							a.sigs.inBuild++
							defer func() { a.sigs.inBuild-- }()
							switch k.mode {
							case "loading":
								ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
									bodyText(L().CommonLoading(), style.TextColor(style.Palette.TextMuted))
								})
							case "term":
								// 切到终端子 Tab 时立即作废未消费的回车发送标记，防止回到对话时延后误发
								a.disc.enterSendKey, a.disc.enterSendText = "", ""
								sub := discSubTab{key: discTermTabKey(k.subKey), termID: k.subKey}
								ui.Column().Key("disc-sub-pane").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
									a.discSubTabBody(roomKey, sub)
								})
							case "doc":
								a.disc.enterSendKey, a.disc.enterSendText = "", ""
								sub := discSubTab{key: k.subKey, wsID: k.wsID}
								ui.Column().Key("disc-sub-pane").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
									a.discSubTabBody(roomKey, sub)
								})
							default:
								ui.Column().Key("disc-thread").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
									a.discChatPaneView(roomKey, k.archived, discHold, discHoldSig, func() bool {
										return metrics().covered
									})
								})
							}
						})
					})
				})
			})

			// 右侧栏：与工作区文件栏一致的全高停靠抽屉（顶栏同高 + 统一图标页签）
			ui.Show(func() bool { return metrics().hasPanel }, func() {
				panelWidth := func() float32 { return metrics().width }
				panelOpacity := func() float32 { return metrics().shown }
				mountSidebar := func(compact bool) {
					var lastRightKey discSlotKey
					var hasRightKey bool
					ui.DynamicOn(func() discSlotKey {
						a.sigs.discSig().Get()
						filesRev := uint64(0)
						if b.rightTab == discRightFiles || b.rightTab == discRightSkills {
							filesRev = a.sigs.filesSig().Get()
						}
						mainRev := a.sigs.ensure().Peek()
						discHoldSig.Get()
						th := curTheme()
						rm := reduceMotion(ui.Current())
						if hasRightKey && discHold.active() && lastRightKey.theme == th {
							return lastRightKey
						}
						lastRightKey = discSlotKey{
							mainRev:      mainRev,
							filesRev:     filesRev,
							structHash:   a.discStructHash(roomKey),
							theme:        th,
							reduceMotion: rm,
							locale:       c.Locale(),
						}
						hasRightKey = true
						return lastRightKey
					}, func(discSlotKey) {
						a.sigs.inBuild++
						defer func() { a.sigs.inBuild-- }()
						d := a.discDetailFor(roomKey)
						if d == nil {
							return
						}
						discWS := a.discWorkspaceObj(d)
						withMenuHold(discHold, func() {
							a.discRightSidebar(d, discWS, panelWidth, panelOpacity, compact)
						})
					})
				}
				ui.DynamicOn(func() bool { return metrics().compact }, func(compact bool) {
					if compact {
						ui.Box().Key("disc-details-pane").Style(
							style.Position(style.Absolute), style.Top(0), style.Bottom(0),
							style.Right(func() float32 { pm := metrics(); return -(1 - pm.shown) * pm.width }),
							style.Width(panelWidth), style.Overflow(style.Clip),
							style.Dynamic(func() style.Attr {
								if metrics().shown < 1 {
									return style.Of(style.BorderWidth(0, 0, 0, hairline), style.BorderColor(colors(curTheme()).line))
								}
								return style.Attr{}
							}),
						).IgnoreInput(func() bool { return !metrics().panelOpen }).Children(func() {
							mountSidebar(true)
						})
					} else {
						ui.Box().Key("disc-details-pane").Style(
							style.Width(func() float32 { return metrics().slotW }),
							style.NoShrink(true), style.Overflow(style.Clip),
						).IgnoreInput(func() bool { return !metrics().panelOpen }).Children(func() {
							ui.Box().Style(
								style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Left(0),
								style.Width(panelWidth),
								style.BorderColor(func() style.Color { return colors(curTheme()).line }),
								style.BorderWidth(0, 0, 0, hairline),
							).Children(func() {
								mountSidebar(false)
							})
						})
						ui.Show(func() bool { return metrics().resizable }, func() {
							a.discPanelGrip(drag, dragRev, func() (float32, float32) {
								pm := metrics()
								return pm.width, pm.maxWidth
							}, &a.state.DiscPanelWidth)
						})
					}
				})
			})

			// 右侧栏开关始终固定在右上角（样式、高度与位置和工作区 filesPanelButton 严格一致）
			ui.Show(func() bool { return metrics().hasDetail }, func() {
				ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Right(iconBarPad()), style.Height(titleHeight()), style.Padding(0, 0, hairline, 0), style.Align(style.Center)).Children(func() {
					ui.DynamicOn(func() discPanelBtnKey {
						a.sigs.discSig().Get()
						return discPanelBtnKey{
							open:   b.panel && !a.filesPanelOpen(),
							theme:  curTheme(),
							locale: c.Locale(),
						}
					}, func(discPanelBtnKey) {
						a.discPanelButton()
					})
				})
			})
		})
	})
}

// discPanelGrip 是群聊右侧详情栏的分隔拖动把手：拖动期间仅推进局部 dragRev 信号而不触发整页 markDirty，
// 避免重建把手丢失指针捕获，松手后再持久化宽度。
func (a *app) discPanelGrip(drag *rightPanelDrag, dragRev *ui.Signal[uint64], bounds func() (width, maxWidth float32), preferred *float32) {
	grip := ui.Box().Style(
		style.Position(style.Absolute),
		style.Top(0),
		style.Bottom(0),
		style.Right(func() float32 {
			w, _ := bounds()
			return w - splitGripWidth/2
		}),
		style.Width(splitGripWidth),
		style.Cursor(style.CursorResizeEW),
	).KeepFocus()
	hl := newGripHighlight(grip, drag.start != 0)
	grip.OnPointer(func(ev ui.PointerEvent) {
		if ev.Button != 0 {
			return
		}
		width, maxWidth := bounds()
		switch ev.Kind {
		case ui.PointerPress:
			*drag = rightPanelDrag{start: width, width: width, grabX: ev.X}
			dragRev.Update(func(n uint64) uint64 { return n + 1 })
			hl.setDragging(true)
		case ui.PointerMove, ui.PointerRelease, ui.PointerCancel:
			if drag.start == 0 {
				return
			}
			// 把手会跟着栏移动；用当前画出的宽度和最初抓住的位置算，松手前的最后一段也算进去。
			drag.width = min(max(width+drag.grabX-ev.X, filesPanelMin), maxWidth)
			if ev.Kind == ui.PointerRelease || ev.Kind == ui.PointerCancel {
				if drag.width != drag.start {
					*preferred = drag.width
					a.saveState()
				}
				*drag = rightPanelDrag{}
				dragRev.Update(func(n uint64) uint64 { return n + 1 })
				hl.setDragging(false)
				a.markDiscDirty()
				return
			}
			dragRev.Update(func(n uint64) uint64 { return n + 1 })
			grip.Repaint()
		}
	})
	grip.OnHover(hl.setHovered)
	grip.Draw(func(pt *ui.Painter, r ui.Rect) {
		hl.paint(pt, r, true, 0)
	})
}

const discPanelDefault = 260

// discMinMessages 是消息区至少要留的宽度，跟着字号。
func discMinMessages() float32 { return sz(420) }

func discPreviewBody(msg discMessage) string {
	// 侧栏单/双行预览有界折叠空白，避免每次重绘扫描整条数百 KB 的长回复。
	const maxRunes = 160
	var b strings.Builder
	b.Grow(min(len(msg.Body), maxRunes*3))
	runes, space := 0, false
	for _, r := range msg.Body {
		if unicode.IsSpace(r) {
			space = runes > 0
			continue
		}
		if space {
			if runes >= maxRunes {
				break
			}
			b.WriteByte(' ')
			runes++
			space = false
		}
		if runes >= maxRunes {
			break
		}
		b.WriteRune(r)
		runes++
	}
	body := b.String()
	if body == "" && len(msg.Attachments) > 0 {
		body = msg.Attachments[0].Name
	}
	return body
}

func discPreview(m locales.Messages, msg discMessage, self string) string {
	body := discPreviewBody(msg)
	switch {
	case msg.Kind == "reply" || msg.Kind == "question" || msg.Kind == "delegate":
		return msg.AuthorName + m.DiscColon() + body
	case msg.AuthorName != "" && msg.AuthorID != "" && msg.AuthorID != self:
		return msg.AuthorName + m.DiscColon() + body
	}
	return m.DiscYou() + m.DiscColon() + body
}

// --- 详情

// archivedReturnTarget 返回查看已归档会话时「返回对话」应跳回的活跃会话 key：
// 优先返回进入归档前的来源活跃会话，否则回落到该机器人的当前主聊天。
func (a *app) archivedReturnTarget(d *discDetail) string {
	if d == nil || d.info.Status != "archived" {
		return ""
	}
	if rk := a.disc.returnKey; rk != "" && rk != d.key {
		if s := a.discussion(rk); s != nil && s.Status != "archived" {
			return rk
		}
	}
	if botID := d.effectiveBotID(); botID != "" {
		if r := a.findGlobalRole(botID); r != nil {
			if active := a.matchRoleDirectSummaries(*r); len(active) > 0 {
				ordered := orderBotChatsPrimaryFirst(active, botPrimaryChatKey(active, r.Name))
				if ordered[0].Key != d.key {
					return ordered[0].Key
				}
			}
		}
	}
	return ""
}

func (a *app) discHeaderInfo(d *discDetail) {
	_, p := curPalette()
	m := L()
	archived := d.info.Status == "archived"
	retKey := a.archivedReturnTarget(d)
	info := ui.Row().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(pageGap))
	// 操作按钮先占位，剩下的宽度不够时，把次要信息排到标题下方。
	infoSize := info.Size()
	info.Style(style.Dynamic(func() style.Attr {
		w := infoSize.Get().Width
		if w > 0 && w < discMinMessages() {
			return style.Of(style.Direction(style.Vertical), style.AlignSelf(style.Stretch), style.Align(style.Stretch), style.Justify(style.Center), style.Gap(2))
		}
		return style.Attr{}
	}))
	info.Children(func() {
		headerMode := func() int {
			w := infoSize.Get().Width
			if w <= 0 || w >= discMinMessages() {
				return 0
			}
			if w < discHeaderMetaMin() {
				return 2
			}
			return 1
		}
		ui.DynamicOn(headerMode, func(mode int) {
			stacked := mode > 0
			titleSize := fsTitle
			if stacked {
				titleSize = fsBody
			}
			ui.Row().Style(style.MinWidth(0), style.Shrink(1), style.Gap(8), style.Align(style.Center)).Children(func() {
				if retKey != "" {
					pressable(iconButtonSized(iconBack, m.DiscBackToChat(), compactBox(), smallIcon()).Key("disc-archived-back")).OnClick(func() {
						a.openDiscTab(retKey)
						a.markDirty()
					})
				}
				dispTitle := a.discDetailTitle(d)
				titleText(dispTitle, titleSize).Style(style.LineHeight(1), style.MaxLines(1), style.Shrink(1), style.MinWidth(0)).Selectable().Tooltip(dispTitle)
				if archived && stacked {
					styledIcon(iconArchive, fsSmall, style.Palette.TextMuted).Label(m.DiscArchivedBadge()).Tooltip(m.DiscArchivedBadge())
				} else if archived {
					discTag(m.DiscArchivedBadge(), p.fill, style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)))
				}
			})
			memberCount := len(activeMembers(d))
			directBotChat := d.effectiveBotID() != "" && memberCount <= 1
			count := m.DiscMemberCount(memberCount)
			projectName := a.projectTitle(m, project{ID: d.info.ProjectID, Name: d.info.ProjectName})
			wsLabel := projectName
			if d.effectiveBotID() != "" {
				wsLabel = cmp.Or(a.botChatWorkspaceDisplay(m, d.info), projectName)
			}
			if mode == 2 {
				if directBotChat {
					mutedText(wsLabel, style.Font(monoFont), style.LineHeight(1), style.MaxLines(1)).Tooltip(cmp.Or(d.info.ProjectPath, wsLabel))
					return
				}
				tip := []string{count, cmp.Or(d.info.ProjectPath, projectName)}
				mutedText(count, style.FontFeatures("tnum"), style.LineHeight(1), style.MaxLines(1)).Tooltip(strings.Join(tip, "\n"))
				return
			}
			details := ui.Row().Style(style.MinWidth(0), style.Gap(12), style.NoShrink(true), style.Overflow(style.ClipX))
			if !stacked {
				details.Style(style.MaxWidth(style.Percent(50)))
			}
			details.Children(func() {
				ui.Row().Style(style.MinWidth(0), style.Shrink(1), style.Gap(4), style.Align(style.Center), style.Overflow(style.ClipX)).Children(func() {
					styledIcon(iconFolder, fsSmall, style.Palette.TextMuted)
					mutedText(wsLabel, style.Font(monoFont), style.LineHeight(1), style.MaxLines(1), style.MinWidth(0), style.Shrink(1)).Tooltip(cmp.Or(d.info.ProjectPath, wsLabel))
				})
				if !directBotChat {
					ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
						styledIcon(iconPeople, fsSmall, style.Palette.TextMuted)
						mutedText(count, style.FontFeatures("tnum"), style.LineHeight(1), style.MaxLines(1), style.NoShrink(true))
					})
				}
			})
		})
	})
}

func (a *app) discPanelButton() {
	_, p := curPalette()
	m := L()
	b := &a.disc
	panelOpen := b.panel && !a.filesPanelOpen()
	panelTip := m.DiscShowPanel()
	if panelOpen {
		panelTip = m.DiscHidePanel()
	}
	btn := iconButton(iconPanelRight, panelTip)
	if panelOpen {
		btn.Style(style.Background(p.tint))
	}
	btn.OnClick(func() {
		a.closeSnippets()
		a.setDiscPanel(!b.panel)
	})
}

func (a *app) discHeaderActions(d *discDetail, rightReserve func() float32) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	archived := d.info.Status == "archived"
	resetBotID := d.info.BotID
	manageBotID := d.info.BotID
	if manageBotID == "" {
		if ms := activeMembers(d); len(ms) == 1 && ms[0].BotID != "" {
			manageBotID = ms[0].BotID
		}
	}
	st := a.discTabsFor(d.key)
	viewingTerm := strings.HasPrefix(st.active, discTermTabPrefix)
	liveWorkers := a.discLiveWorkers(d)
	var liveWorker *discSubTab
	if len(liveWorkers) > 0 {
		liveWorker = &liveWorkers[0]
	}
	if viewingTerm || liveWorker != nil {
		label := m.DiscSwitchToTerminal()
		if viewingTerm {
			label = m.DiscBackToChat()
		}
		var dotColor style.Color
		if !viewingTerm && liveWorker != nil {
			hasPendingPerm := false
			for _, perm := range d.perms {
				if perm.Worker == liveWorker.termID {
					hasPendingPerm = true
					break
				}
			}
			if hasPendingPerm {
				dotColor = p.honey
			} else if _, ti := a.findTerminal(liveWorker.termID); ti != nil {
				switch a.sessionStatus(*ti) {
				case agent.StatusWaiting:
					dotColor = p.honey
				case agent.StatusWorking:
					dotColor = style.Palette.Accent
				}
			}
		}
		ui.Box().Key("disc-toggle-terminal-wrap").Style(style.NoShrink(true)).Children(func() {
			btn := pressable(toggleIconButtonSized("disc-toggle-terminal", iconTerminal, label, viewingTerm, buttonBox(), iconSize, rControl))
			btn.OnClick(func() {
				if viewingTerm {
					a.setDiscActiveTab(st, "")
					a.disc.focusInput = d.key
					a.markDirty()
					return
				}
				if liveWorker != nil {
					a.openDiscTabTerm(d.key, liveWorker.wsID, liveWorker.termID)
					a.markDirty()
				}
			})
			if dotColor != (style.Color{}) {
				ui.Box().Key("disc-toggle-terminal-dot").Style(
					style.Position(style.Absolute),
					style.Top(2),
					style.Right(2),
					style.Width(sz(6)),
					style.Height(sz(6)),
					style.Radius(full(sz(6))),
					style.Background(dotColor),
				).PassThrough(true)
			}
		})
	}
	// 「更多」在左、右侧详情栏开关靠最右（与文件栏开关及 macOS Inspector 习惯一致）
	more := pressable(iconButton(iconMore, m.DiscMore()))
	menuButton(more, func(pm *popMenu) {
		if manageBotID != "" && pm.Item(m.BotsManageMenu()).Icon(iconRole).Chosen() {
			a.openRolesWindowToRole(manageBotID)
		}
		if !archived && d.info.BotID != "" {
			defWS := ""
			if r := a.findGlobalRole(d.info.BotID); r != nil {
				defWS = r.DefaultWorkspaceID
			}
			if len(a.workspaces) > 0 {
				pm.Submenu(m.BotsNewParallelChat(), func(sub *popMenu) {
					a.populateBotWorkspaceMenu(sub, m, "", defWS, true, func(wsID string) {
						a.createBotChat(d.info.BotID, wsID)
					})
				}).Icon(iconPlus)
				pm.Submenu(m.BotsSwitchWorkspace(), func(sub *popMenu) {
					a.populateBotWorkspaceMenu(sub, m, d.info.WorkspaceID, defWS, false, func(wsID string) {
						a.switchBotChatWorkspace(d.key, wsID)
					})
				}).Icon(iconFolder)
			} else if pm.Item(m.BotsNewParallelChat()).Icon(iconPlus).Chosen() {
				a.createBotChat(d.info.BotID, "")
			}
		}
		if !archived && len(activeMembers(d)) > 0 {
			if pm.Item(m.DiscRestartSession()).Icon(iconRefresh).Disabled(a.disc.restarting[d.key]).Chosen() {
				a.askRestartDiscSession(m, d.key, false)
			}
		}
		if !archived && (d.info.BotID != "" || d.info.Lark) {
			if pm.Item(m.BotsResetThisChat()).Icon(iconRefresh).Chosen() {
				a.resetBotDirectChat(resetBotID, d.key)
			}
		}
		isPrimaryBotChat := a.isBotPrimaryChat(d.info.BotID, d.key)
		if !archived && !d.info.Lark && !isPrimaryBotChat && pm.Item(m.DiscEditEllipsis()).Icon(iconPencil).Chosen() {
			b.edit = discEditForm{open: true, title: d.info.Title, desc: d.info.Description, ws: a.wsLabel(d.info.WorkspaceID)}
			a.markDirty()
		}
		if d.writable() {
			// 摘要由成员写：给活跃 Agent 发一条请求，它存好摘要再回复
			for _, mem := range activeMembers(d) {
				if pm.Item(m.DiscSummarizeBy(mem.Name)).Icon(iconFileText).Chosen() {
					go a.discussionRequest().discCall("discussion.post", map[string]any{"discussion": d.key, "target": mem.ID,
						"body": m.DiscSummarizeRequest(), "clientId": fmt.Sprintf("c_%x", time.Now().UnixNano())})
				}
			}
			if d.info.Summary != "" && pm.Item(m.DiscSummaryClear()).Icon(iconClose).Chosen() {
				go a.discussionRequest().discCall("discussion.summary.clear", map[string]any{"discussion": d.key})
			}
		}
		if archived {
			pm.Separator()
			if pm.Item(m.CommonRestore()).Icon(iconRollback).Chosen() {
				a.discArchive(d.key, false)
			}
			if pm.Item(m.DiscCleanAttachmentsEllipsis()).Icon(iconTrash).Chosen() {
				go a.discussionRequest().askCleanAttachments(m, d.key)
			}
		} else if !isPrimaryBotChat {
			pm.Separator()
			if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
				a.askArchive(m, d)
			}
		}
	})
	if rightReserve != nil {
		ui.Show(func() bool { return rightReserve() > 0 }, func() {
			ui.Box().Style(style.Width(rightReserve), style.NoShrink(true))
		})
	}
}

func (a *app) setDiscPanel(open bool) {
	a.disc.panel = open
	a.state.DiscPanelHidden = !open
	a.saveState()
	if open && a.filesPanelOpen() {
		a.closeFilesPanel()
		a.markDirty()
		return
	}
	a.markDiscDirty()
}

func (a *app) discDetailBanners(d *discDetail, col ui.Element) (hideComposer bool) {
	m := L()
	if d.info.Status == "archived" {
		if a.disc.sel == d.key && a.disc.focusInput == d.key {
			a.disc.focusInput = ""
			col.Focus()
		}
		hline()
		retKey := a.archivedReturnTarget(d)
		ui.Row().Style(style.Padding(cardPad), style.Gap(8), style.Align(style.Center)).Children(func() {
			bodyText(m.DiscArchivedNote(), style.TextColor(style.Palette.TextMuted), style.Grow(1))
			if retKey != "" {
				pressable(textButton(m.DiscBackToChat()).Key("disc-archived-return")).OnClick(func() {
					a.openDiscTab(retKey)
					a.markDirty()
				})
			}
			pressable(textButton(m.CommonRestore())).OnClick(func() { a.discArchive(d.key, false) })
		})
		return true
	}
	a.discPausedBanner(d)
	return false
}

func (a *app) discDetailUpper(d *discDetail, isVisible func() bool, col ui.Element) (hideComposer bool) {
	ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() { a.discMessages(d, isVisible) })
	return a.discDetailBanners(d, col)
}

// discChatPaneView 将对话主区拆成「持久消息虚拟列表」与「对齐活跃会话的底部停靠栈（限高滚动横幅区 → 独立排队托盘 → NoShrink 零抖动输入卡）」：
// 消息流与输入卡各自持久化挂载，后台轮询、状态切变、增删附件与引用切换均绝不销毁重建 TextArea。
func (a *app) discChatPaneView(roomKey string, archived bool, discHold *dragHoldState, discHoldSig *ui.Signal[uint64], isCovered func() bool) {
	c := ui.Current()
	ds := a.discDockFor(roomKey)
	col := ui.Column().Style(style.Grow(1), style.MinHeight(0)).Focusable()
	col.OnFileDrop(func(dropped []string) {
		if archived || len(dropped) == 0 {
			return
		}
		a.attachDiscDraftPaths(roomKey, ds, dropped)
	})
	col.OnKey(func(ev ui.KeyEvent) bool {
		if archived {
			return false
		}
		// 对齐 session_card.go:1208：仅当面板自身或输入区 TextArea 获焦时才转发权限快选，
		// 避免打开 Lightbox / 浮卡或 Tab 聚焦其他按钮时按 ←/→/Enter/1–4 抢键误批权限。
		permFocusAllowed := col.Focused() || (ds.inputEl != nil && ds.inputEl.Valid() && ds.inputEl.Focused())
		if !permFocusAllowed {
			return false
		}
		d := a.discDetailFor(roomKey)
		return a.handleDiscPermKey(roomKey, d, ds, ev.Key, ev.Mods)
	})
	col.Children(func() {
		ui.Box().Key("disc-chat-stage:"+roomKey).Style(
			style.Grow(1),
			style.MinHeight(0),
			style.Width(style.Fill),
			style.Overflow(style.Clip),
		).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() {
				type msgMountKey struct {
					detail       *discDetail
					listEpoch    uint64
					theme        *ui.Theme
					reduceMotion bool
					locale       string
					mdSize       float32
				}
				var lastMount msgMountKey
				var hasMount bool
				ui.DynamicOn(func() msgMountKey {
					a.sigs.discSig().Get()
					discHoldSig.Get()
					th := curTheme()
					rm := reduceMotion(ui.Current())
					if hasMount && discHold.active() && lastMount.theme == th {
						return lastMount
					}
					d := a.discDetailFor(roomKey)
					var epoch uint64
					if d != nil {
						epoch = d.listEpoch
					}
					lastMount = msgMountKey{
						detail:       d,
						listEpoch:    epoch,
						theme:        th,
						reduceMotion: rm,
						locale:       c.Locale(),
						mdSize:       a.mdSize(),
					}
					hasMount = true
					return lastMount
				}, func(k msgMountKey) {
					a.sigs.inBuild++
					defer func() { a.sigs.inBuild-- }()
					if k.detail == nil {
						return
					}
					a.discMessagesPersistent(k.detail, func() bool { return !isCovered() }, discHold, discHoldSig)
				})
			})
			if !archived {
				a.discTermPeekOverlay(c, roomKey, ds)
				a.discDraftAndQueueLightbox(c, roomKey, ds)
			}
		})

		if archived {
			// 归档态立即停掉所有挂起定时器并清理缓存位图；浮层信号收起延后至本帧提交后，避免在构建作用域触发 WriteInOwnedScope。
			ds.stopTimersOnly()
			if ds.hasTransientOverlaysOpen() {
				if c != nil {
					c.Post(ds.cancelTimers)
				} else {
					ds.cancelTimers()
				}
			}
			type bannerKey struct {
				hash         uint64
				theme        *ui.Theme
				reduceMotion bool
				locale       string
			}
			var lastBanner bannerKey
			var hasBanner bool
			ui.DynamicOn(func() bannerKey {
				a.sigs.discSig().Get()
				discHoldSig.Get()
				th := curTheme()
				rm := reduceMotion(ui.Current())
				if hasBanner && discHold.active() && lastBanner.theme == th {
					return lastBanner
				}
				lastBanner = bannerKey{
					hash:         a.discBannerHash(roomKey),
					theme:        th,
					reduceMotion: rm,
					locale:       c.Locale(),
				}
				hasBanner = true
				return lastBanner
			}, func(bannerKey) {
				a.sigs.inBuild++
				defer func() { a.sigs.inBuild-- }()
				d := a.discDetailFor(roomKey)
				if d == nil {
					return
				}
				withMenuHold(discHold, func() {
					a.discDetailBanners(d, col)
				})
			})
			return
		}

		// 底部停靠栈严格对齐活跃会话顺序（session_card.go:1052-1070）：
		// 限高 440pt 滚动横幅区（Todo → 多级后台任务条 → 垂直编号权限审批卡 → 暂停恢复横幅）→ 独立圆角排队消息托盘 → NoShrink 零抖动输入卡
		ui.Column().Key("disc-dock:"+roomKey).Style(
			style.Width(style.Fill),
			style.Padding(0, 0, 12, 0),
			style.Gap(8),
			style.Shrink(1),
			style.MinHeight(0),
		).Children(func() {
			ui.ScrollView().Key("disc-dock-banners:"+roomKey).Style(
				style.Width(style.Fill),
				style.Shrink(1),
				style.MinHeight(0),
				style.MaxHeight(sz(440)),
			).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					a.discTodoBar(c, roomKey, ds)
					a.discTasksBar(c, roomKey, ds)
					a.discPermissionDockView(c, roomKey, ds)

					type bannerKey struct {
						hash         uint64
						theme        *ui.Theme
						reduceMotion bool
						locale       string
					}
					var lastBanner bannerKey
					var hasBanner bool
					ui.DynamicOn(func() bannerKey {
						a.sigs.discSig().Get()
						discHoldSig.Get()
						th := curTheme()
						rm := reduceMotion(ui.Current())
						if hasBanner && discHold.active() && lastBanner.theme == th {
							return lastBanner
						}
						lastBanner = bannerKey{
							hash:         a.discBannerHash(roomKey),
							theme:        th,
							reduceMotion: rm,
							locale:       c.Locale(),
						}
						hasBanner = true
						return lastBanner
					}, func(bannerKey) {
						a.sigs.inBuild++
						defer func() { a.sigs.inBuild-- }()
						d := a.discDetailFor(roomKey)
						if d == nil {
							return
						}
						withMenuHold(discHold, func() {
							a.discPausedBanner(d)
						})
					})
				})
			})

			a.discQueueTray(c, roomKey, ds)

			// 输入卡显式 NoShrink，确保矮窗压缩时仅折叠上方 banners 滚动区，底栏输入卡绝不被裁切。
			ui.Box().Key("disc-dock-composer:"+roomKey).Style(
				style.Width(style.Fill),
				style.NoShrink(true),
			).Children(func() {
				type composerKey struct {
					hash         uint64
					theme        *ui.Theme
					reduceMotion bool
					locale       string
				}
				var lastComposer composerKey
				var hasComposer bool
				ui.DynamicOn(func() composerKey {
					a.sigs.discSig().Get()
					discHoldSig.Get()
					th := curTheme()
					rm := reduceMotion(ui.Current())
					if hasComposer && discHold.active() && lastComposer.theme == th {
						return lastComposer
					}
					lastComposer = composerKey{
						hash:         a.discComposerHash(roomKey),
						theme:        th,
						reduceMotion: rm,
						locale:       c.Locale(),
					}
					hasComposer = true
					return lastComposer
				}, func(composerKey) {
					a.sigs.inBuild++
					defer func() { a.sigs.inBuild-- }()
					d := a.discDetailFor(roomKey)
					if d == nil || d.info.Status == "archived" {
						return
					}
					withMenuHold(discHold, func() {
						a.discComposerWithHold(d, discHold, discHoldSig)
					})
				})
			})
		})
	})
}

func (a *app) discDetailView(d *discDetail, visible bool) {
	col := ui.Column().Style(style.Grow(1), style.MinHeight(0)).Focusable()
	col.Children(func() {
		if !a.discDetailUpper(d, func() bool { return visible }, col) {
			a.discComposer(d)
		}
	})
}

func activeMembers(d *discDetail) []discMember {
	var out []discMember
	for _, m := range d.members {
		if m.RemovedAt == nil {
			out = append(out, m)
		}
	}
	return out
}

func (a *app) wsLabel(id string) string {
	if w := a.workspace(id); w != nil {
		return w.Label
	}
	return ""
}

// discMessages 画消息列表：停在底部时跟着新消息走；往上翻着时不动，底部给一个新消息提示。
// 内部委托给 discMessagesPersistent，由响应式信号增量驱动持久化 ui.List。
func (a *app) discMessages(d *discDetail, isVisible func() bool) {
	a.discMessagesPersistent(d, isVisible, nil, nil)
}

func countAfter(msgs []discMessage, seq int64) int {
	n := 0
	for _, m := range msgs {
		if m.Seq > seq {
			n++
		}
	}
	return n
}

// discMatchesConfirmedOwnerLarkName 判断空 AuthorName 的旧飞书消息 sender 是否与同讨论内已确认的主人飞书实名一致。
func discMatchesConfirmedOwnerLarkName(d *discDetail, selfID, sender string) bool {
	if d == nil || sender == "" {
		return false
	}
	for i := range d.msgs {
		m := d.msgs[i]
		if m.Kind != "user" || m.Card != nil {
			continue
		}
		name := strings.TrimSpace(m.AuthorName)
		if name == "" || !strings.EqualFold(name, sender) {
			continue
		}
		if isDiscLarkPeerMessage(m) || (m.AuthorID != "" && selfID != "" && m.AuthorID != selfID) {
			continue
		}
		pf := parseFeishuDisplayBody(m.Body)
		if pf.FromFeishu && !pf.HasPersona {
			return true
		}
	}
	return false
}

// isDiscPeerHumanMessage 判断一条人类消息是否来自外部同事（区别于本机房主自己）。
func (a *app) isDiscPeerHumanMessage(d *discDetail, msg discMessage) bool {
	parsedMeta := parseFeishuDisplayBody(msg.Body)
	authorName := strings.TrimSpace(msg.AuthorName)
	resolvedName := cmp.Or(authorName, parsedMeta.Sender)
	selfID := cmp.Or(a.selfID(d), d.info.Host)
	otherID := isDiscLarkPeerMessage(msg) || (msg.AuthorID != "" && selfID != "" && msg.AuthorID != selfID)
	if otherID {
		return resolvedName != "" || isDiscLarkPeerMessage(msg)
	}
	if !parsedMeta.FromFeishu || parsedMeta.IsGateRetry || parsedMeta.IsOwnerPersona {
		return false
	}
	// 带同事 Persona 头的个人分身入站 100% 来自外部同事。
	if parsedMeta.HasPersona {
		return true
	}
	// 现行飞书链路中非主人入站恒写 AuthorID="lark:..."（otherID==true），主人入站恒写 AuthorID=selfID 且带飞书实名 AuthorName；
	// 绝不能拿本机 profile.Name（默认 macOS 主机名）直接与飞书实名判等，避免把主人单聊/群聊发言误判为外部同事。
	if authorName != "" {
		return false
	}
	// 仅对早期未落库 AuthorName 列的旧飞书消息兜底识别：优先比对本机用户名与同讨论已确认的主人飞书实名。
	if parsedMeta.Sender == "" {
		return false
	}
	selfName := strings.TrimSpace(a.selfName(d))
	if selfName != "" && strings.EqualFold(parsedMeta.Sender, selfName) {
		return false
	}
	if discMatchesConfirmedOwnerLarkName(d, selfID, parsedMeta.Sender) {
		return false
	}
	return true
}

// discIsDirect1on1 报告当前会话是否为模式一「1:1 机器人直聊」：
// 单成员非飞书群会话（!d.info.Lark 或无外部同事的纯房主 1:1 飞书单聊）与最新活跃会话 100% 同构；
// 飞书群聊、个人飞书分身、绑定机器人的外部同事单聊与多成员讨论走模式二（方案 A 群容器语言）。
func (a *app) discIsDirect1on1(d *discDetail) bool {
	if d == nil {
		return false
	}
	if len(activeMembers(d)) > 1 {
		return false
	}
	if d.info.Lark {
		if d.info.LarkChatType != "" && d.info.LarkChatType != "p2p" {
			return false
		}
		owner := a.windowOwner()
		if owner == nil {
			owner = a
		}
		owner.ensureLarkLoaded()
		if d.info.LarkBotID != "" {
			for i := range owner.lark.bots {
				lb := &owner.lark.bots[i]
				if lb.ID != d.info.LarkBotID {
					continue
				}
				// 个人飞书分身始终面向外部联系人，即使空态或 p2p 也走方案 A；
				// 绑定了全局机器人的应用机器人仅在主人单聊写 d.info.BotID，外部白名单单聊 d.info.BotID 为空，同样走方案 A。
				if lb.IsUserMode() {
					return false
				}
				if lb.TargetBotID != "" && d.info.LarkChatType == "p2p" && d.info.BotID == "" {
					return false
				}
				break
			}
		}
	}
	for i := range d.msgs {
		msg := d.msgs[i]
		if msg.Kind != "user" {
			continue
		}
		if msg.Card != nil {
			if d.info.LarkChatType == "p2p" && isDiscLarkPeerMessage(msg) {
				return false
			}
			continue
		}
		if _, isSub := isManagedSubtaskMessage(msg); isSub {
			continue
		}
		if a.isDiscPeerHumanMessage(d, msg) {
			return false
		}
	}
	return true
}

func (a *app) discMessageRowItemLive(d *discDetail, it discListItem, feed *discFeedState) {
	var chunkBlocks []mdBlock
	if it.mdChunkCount > 1 {
		chunkBlocks = it.mdBlocks
	}
	var turnIndexOf func(string) int
	if feed != nil {
		turnIndexOf = feed.turnIndexOf
	}
	if it.turnHeader != nil && discTurnShouldShowDivider(*it.turnHeader) {
		ui.Column().Key("turnrow-"+it.msg.ID).Style(style.Width(style.Fill), style.Gap(6), style.MinWidth(0)).Children(func() {
			a.transcriptColumn(func() {
				a.discTurnDividerRowLive(d, *it.turnHeader, turnIndexOf)
			})
			a.discMessageRowChunkLive(d, it.msg, it.syntheticQuote, it.supersededDrafts, feed, chunkBlocks)
		})
		return
	}
	a.discMessageRowChunkLive(d, it.msg, it.syntheticQuote, it.supersededDrafts, feed, chunkBlocks)
}

func (a *app) discMessageRow(d *discDetail, msg discMessage) {
	a.discMessageRowEx(d, msg, nil, nil)
}

func (a *app) discMessageRowEx(d *discDetail, msg discMessage, syntheticQuote *feishuDisplayQuote, supersededDrafts []discMessage) {
	a.discMessageRowLive(d, msg, syntheticQuote, supersededDrafts, nil)
}

func (a *app) discMessageRowLive(d *discDetail, msg discMessage, syntheticQuote *feishuDisplayQuote, supersededDrafts []discMessage, feed *discFeedState) {
	a.discMessageRowChunkLive(d, msg, syntheticQuote, supersededDrafts, feed, nil)
}

// discMessageHoverActions 渲染固定高度（compactBox）的悬停轻图标操作栏：
// 悬停（支持跨分块 hoverMsgSel）、刚复制完成（1.5s 对勾反馈）或「更多」菜单展开时原位显示，
// 零高度跳动，且常态不挂载不可见按钮以免遮挡右键菜单或产生误点。
func (a *app) discMessageHoverActions(rowEl ui.Element, d *discDetail, msg discMessage, archived, rightAlign, showTime, isBot bool, hovered func() bool) {
	_, p := curPalette()
	m := L()
	ds := a.discDockFor(d.key)
	copyKey := "disc-msg:" + msg.ID
	menuOpen := ui.NewSignal(false)

	var saveBotID string
	var openTermExec *discExec
	if isBot && msg.Kind == "reply" {
		saveBotID = d.effectiveBotID()
		if msg.AuthorMember != "" {
			if mem := d.member(msg.AuthorMember); mem != nil && mem.BotID != "" {
				saveBotID = mem.BotID
			}
		}
		if msg.Execution != "" {
			if x, ok := d.execs[msg.Execution]; ok && d.alive(x) {
				xc := x
				openTermExec = &xc
			}
		}
	}

	bar := ui.Row().Key("hover-acts-"+msg.ID).Style(
		style.Width(style.Fill),
		style.Height(compactBox()),
		style.Gap(2),
		style.Align(style.Center),
	)
	if rightAlign {
		bar.Style(style.Justify(style.End))
	}
	bar.Children(func() {
		ui.Show(func() bool {
			if hovered != nil && hovered() {
				return true
			}
			if ds != nil && ds.copiedSig != nil && ds.copiedSig.Get() == copyKey {
				return true
			}
			return menuOpen.Get()
		}, func() {
			row := ui.Row().Style(style.Gap(2), style.Align(style.Center))
			if rightAlign && showTime && !msg.CreatedAt.IsZero() {
				row.Children(func() {
					smallText(m.AppTime(msg.CreatedAt.Local()), p.faint, style.FontFeatures("tnum"), style.Margin(0, 4, 0, 0)).
						Tooltip(m.AppDateTime(msg.CreatedAt.Local()))
				})
			}
			row.Children(func() {
				if !archived {
					chatActionIconButton(iconReply, m.ChatActionQuote(), p.faint).Key("msg-quote-" + msg.ID).OnClick(func() {
						a.quoteDiscMessage(d, msg)
					})
				}
				ui.DynamicOn(func() bool {
					return ds != nil && ds.copiedSig != nil && ds.copiedSig.Get() == copyKey
				}, func(copied bool) {
					cpIcon, cpCol, cpTip := iconCopy, p.faint, m.ChatActionCopy()
					if copied {
						cpIcon, cpCol, cpTip = iconCheck, p.sage, m.ChatActionCopied()
					}
					chatActionIconButton(cpIcon, cpTip, cpCol).Key("msg-copy-" + msg.ID).OnClick(func() {
						body := msg.Body
						if cur := d.msg(msg.ID); cur != nil {
							body = cur.Body
						}
						if !isBot {
							if pf := parseFeishuDisplayBody(body); pf.FromFeishu && pf.Body != "" {
								body = pf.Body
							}
						}
						a.copyDiscPermText(ds, copyKey, body)
					})
				})
				if !archived && saveBotID != "" && strings.TrimSpace(msg.Body) != "" {
					botID := saveBotID
					chatActionIconButton(iconBookmark, m.DiscMemorySaveToBot(), p.faint).Key("msg-mem-" + msg.ID).OnClick(func() {
						body := msg.Body
						if cur := d.msg(msg.ID); cur != nil {
							body = cur.Body
						}
						a.appendDiscBotMemory(botID, firstLineText(body))
						a.setDiscInspectorTab(d.key, "memory")
					})
				}
				if openTermExec != nil {
					wsID, workerID := openTermExec.WorkspaceID, openTermExec.Worker
					chatActionIconButton(iconTerminal, m.DiscOpenTerminal(), p.faint).Key("msg-term-" + msg.ID).OnClick(func() {
						a.openDiscWorkerTerminal(wsID, workerID)
						a.markDirty()
					})
				}
				moreBtn := chatActionIconButton(iconMore, m.DiscMore(), p.faint).Key("msg-more-" + msg.ID)
				menuButton(moreBtn, func(pm *popMenu) {
					a.populateDiscMessageMenu(pm, rowEl, d, msg, archived)
				})
				st := menuStateOf(moreBtn)
				ui.Watch(func() bool { return st.openGenSig.Get() != 0 }, func(v, _ bool) { menuOpen.Set(v) })
				if !rightAlign && showTime && !msg.CreatedAt.IsZero() {
					smallText(m.AppTime(msg.CreatedAt.Local()), p.faint, style.FontFeatures("tnum"), style.Margin(0, 0, 0, 4)).
						Tooltip(m.AppDateTime(msg.CreatedAt.Local()))
				}
			})
		})
	})
}

// discBotTailOutsideCard 渲染机器人回复卡片（或 1:1 正文）外下方的悬停操作栏与耗时分割线。
func (a *app) discBotTailOutsideCard(rowEl ui.Element, d *discDetail, msg discMessage, isDirect1on1, archived bool, feed *discFeedState) {
	msgID := msg.ID
	var hovered func() bool
	if feed != nil && feed.hoverMsgSel != nil {
		hovered = func() bool { return feed.hoverMsgSel.Is(msgID) }
	}
	ui.Column().Style(style.Width(style.Fill), style.Gap(2), style.Padding(4, 0, 0, 0), style.MinWidth(0)).Children(func() {
		// 1:1 直聊无顶行时间，在悬停栏内展示时间（对齐 session_chat_steps.go）；飞书群方案 A 顶行已有时间。
		a.discMessageHoverActions(rowEl, d, msg, archived, false, isDirect1on1, true, hovered)
		a.discWorkedDivider(d, msg)
	})
}

func (a *app) discMessageRowChunkLive(d *discDetail, msg discMessage, syntheticQuote *feishuDisplayQuote, supersededDrafts []discMessage, feed *discFeedState, splitFirstBlocks []mdBlock) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	archived := !d.writable()
	splitFirst := len(splitFirstBlocks) > 0
	isDirect1on1 := a.discIsDirect1on1(d)
	var turnIndexOf func(string) int
	if feed != nil {
		turnIndexOf = feed.turnIndexOf
	}

	applyFlash := func(el ui.Element) {
		if feed != nil && feed.flashSel != nil {
			msgID := msg.ID
			markColor := p.mark
			el.Style(style.Background(func() style.Color {
				if feed.flashSel.Is(msgID) {
					return markColor
				}
				return style.Transparent
			}))
		} else if b.flash == msg.ID {
			el.Style(style.Background(p.mark))
		}
	}

	a.transcriptColumn(func() {
		// 1. 托管子任务系统回传卡
		if notice, ok := isManagedSubtaskMessage(msg); ok {
			row := ui.Column().Key(msg.ID).Style(style.Width(style.Fill), style.Padding(4, 0), style.Radius(rControl), style.MinWidth(0))
			applyFlash(row)
			a.discManagedSubtaskRow(row, d, msg, notice, archived, feed)
			return
		}

		// 2. 第三方飞书卡片 2.0：头像与作者/时间行置于卡片上方，卡片本身铺满 760pt 版心
		if msg.Card != nil {
			row := ui.Column().Key(msg.ID).Style(style.Width(style.Fill), style.Gap(6), style.Padding(4, 0), style.Radius(rControl), style.MinWidth(0))
			applyFlash(row)
			row.Children(func() {
				senderName := cmp.Or(strings.TrimSpace(msg.AuthorName), strings.TrimSpace(msg.Card.Source), m.DiscExtCardBadge())
				sentAt := msg.CreatedAt
				if msg.Card.SentAt != nil {
					sentAt = *msg.Card.SentAt
				}
				ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
					a.personAvatar("", msg.AuthorID, senderName, discMsgAvatarSize())
					smallText(senderName, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
					if !sentAt.IsZero() {
						smallText("·", p.faint, style.NoShrink(true))
						smallText(m.AppTime(sentAt.Local()), p.faint, style.FontFeatures("tnum"), style.NoShrink(true)).Tooltip(m.AppDateTime(sentAt.Local()))
					}
					if msg.KeyAt != nil {
						styledIcon(iconStarFilled, fsSmall, p.honey).Tooltip(m.DiscKeyMessage())
					}
					ui.Spacer()
				})
				if msg.Quote != "" {
					a.discInlineQuoteRowLive(d, msg, nil, turnIndexOf)
				}
				a.discExternalCard(d, msg, msg.Card)
				if len(msg.Attachments) > 0 || msg.Report != "" {
					a.discMessageTailChips(d, msg)
				}
			})
			a.discMessageContextMenu(row, d, msg, archived)
			return
		}

		// 3. 人类消息（房主自己 vs 飞书同事）
		if !isDiscAgentSide(msg) {
			row := ui.Column().Key(msg.ID).Style(style.Width(style.Fill), style.Padding(4, 0), style.Radius(rControl), style.MinWidth(0))
			applyFlash(row)
			a.discHumanMessage(row, d, msg, archived, turnIndexOf)
			a.discMessageContextMenu(row, d, msg, archived)
			return
		}

		// 4. 机器人回复 / 提问 / 委派（双模式：1:1 无边框 760pt vs 飞书群方案 A 极轻中性表面卡片）
		pos := chunkSingle
		if splitFirst {
			pos = chunkFirst
		}
		chrome := discBotChunkChrome(isDirect1on1, pos)
		availW := max(a.transcriptWidth()-2*chrome.cardPadX, 0)

		row := ui.Column().Key(msg.ID).Style(
			style.Width(style.Fill),
			style.Padding(chrome.rowPadTop, 0, chrome.rowPadBottom, 0),
			chrome.rowRadius,
			style.MinWidth(0),
		)
		applyFlash(row)
		localHov := ui.NewSignal(false)
		if feed != nil && feed.hoverMsgSig != nil {
			feed.bindHover(row, msg.ID)
		} else {
			row.OnHover(func(in bool) { localHov.Set(in) })
		}

		row.Children(func() {
			card := ui.Column().Style(
				style.Width(style.Fill),
				style.Gap(8),
				style.Padding(chrome.cardPadTop, chrome.cardPadX, chrome.cardPadBot, chrome.cardPadX),
				chrome.cardRadius,
				style.Background(chrome.cardBg),
				chrome.cardBorder,
				style.BorderColor(chrome.cardBorderC),
				style.MinWidth(0),
			)
			card.Children(func() {
				// 模式二（方案 A 群聊/多成员）：卡片顶行展示 [20px 机器人头像] 机器人名 + 状态标 + 右对齐时间；
				// 模式一（1:1 机器人直聊）：完全省略头像与名称头行，与最新活跃会话 100% 同构。
				if !isDirect1on1 {
					a.ensureRolesLoaded()
					roleID := ""
					if mem := d.member(msg.AuthorMember); mem != nil {
						roleID = mem.BotID
					}
					ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
						a.memberRoleAvatar(roleID, msg.AuthorAgent, discMsgAvatarSize())
						smallText(msg.AuthorName, style.Palette.Text, style.FontWeight(style.Weight(fwBold)), style.SingleLine(true), style.NoShrink(true))
						a.discMessageStatusTags(d, msg, p.tint)
						ui.Spacer()
						if !msg.CreatedAt.IsZero() {
							smallText(m.AppTime(msg.CreatedAt.Local()), p.faint, style.FontFeatures("tnum"), style.NoShrink(true)).Tooltip(m.AppDateTime(msg.CreatedAt.Local()))
						}
					})
				} else if msg.Kind == "question" || (msg.Kind == "reply" && msg.Outcome == "failed") || msg.KeyAt != nil {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						a.discMessageStatusTags(d, msg, p.tint)
					})
				}

				if msg.Kind == "reply" {
					a.discReplyTraceSection(d, msg)
				}
				a.discMessageBodyChunkLiveWithWidth(d, msg, false, syntheticQuote, supersededDrafts, turnIndexOf, splitFirstBlocks, availW)
			})

			if msg.Kind == "question" {
				a.discQuestionControls(d, msg, archived)
			}

			if !splitFirst {
				if feed != nil && feed.hoverMsgSel != nil {
					a.discBotTailOutsideCard(row, d, msg, isDirect1on1, archived, feed)
				} else {
					ui.Column().Style(style.Width(style.Fill), style.Gap(2), style.Padding(4, 0, 0, 0), style.MinWidth(0)).Children(func() {
						a.discMessageHoverActions(row, d, msg, archived, false, isDirect1on1, true, localHov.Get)
						a.discWorkedDivider(d, msg)
					})
				}
			}

			// 成员委派成员的请求仍附在委派行下方；分块消息的执行卡挂在末块下方。
			if msg.Kind == "delegate" && !splitFirst {
				if xs := d.execsFor(msg.ID, msg.targetList()); len(xs) > 0 {
					ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.Margin(6, 0, 0, 0)).Children(func() {
						for _, x := range xs {
							a.execCard(d, x, len(xs) > 1)
						}
					})
				}
			}
		})
		a.discMessageContextMenu(row, d, msg, archived)
	})
}

// discQuestionControls 渲染机器人提问消息下方的已回答回显或单选/多选作答区。
func (a *app) discQuestionControls(d *discDetail, msg discMessage, archived bool) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	if ans, ok := d.answerBody(msg.Question); ok {
		if ansText := firstNonEmptyLine(ans); ansText != "" {
			ui.Row().Key("answered-"+msg.ID).Style(style.Margin(6, 0, 0, 0), style.Gap(8), style.Padding(6, 12), style.Radius(rRow), style.Background(p.wash), style.Align(style.Center)).Children(func() {
				mutedText(m.DiscAnsweredInline(ansText), style.MaxLines(2), style.LineHeight(1.4), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			})
		}
		return
	}
	if archived || d.execs[msg.Execution].State != "waiting" {
		return
	}
	if msg.Multi && len(msg.Choices) > 0 {
		if b.answerQ == msg.Question {
			b.answerQ = ""
		}
		draft := b.multiDraft(msg.Question, len(msg.Choices))
		noteSig := ui.NewSignal(draft.note)
		ui.Column().Style(style.Margin(6, 0, 0, 0), style.Gap(8), style.Padding(12), style.Radius(rCard), style.Background(p.wash), style.MinWidth(0)).Children(func() {
			ui.Column().Style(style.Gap(6)).Children(func() {
				for i, choice := range msg.Choices {
					idx := i
					onSig := ui.NewSignal(draft.selected[idx])
					ui.Checkbox(onSig, choice).Key(fmt.Sprint("mchoice-", msg.ID, "-", idx)).Disabled(b.sending).OnChange(func() {
						cur := b.multiDraft(msg.Question, len(msg.Choices))
						cur.selected[idx] = onSig.Peek()
						b.setMultiDraft(msg.Question, cur)
						b.uiRev++
						a.markDiscDirty()
					})
				}
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					fieldInputSig(noteSig, m.DiscMultiNotePlaceholder()).OnChange(func() {
						cur := b.multiDraft(msg.Question, len(msg.Choices))
						cur.note = noteSig.Peek()
						b.setMultiDraft(msg.Question, cur)
					})
				})
				ready := func() bool {
					cur := b.multiDraft(msg.Question, len(msg.Choices))
					return store.FormatMultiAnswer(msg.Choices, cur.selected, noteSig.Get()) != "" && !b.sending
				}
				pressable(accentButton(m.DiscSubmitAnswer()).Disabled(func() bool { return !ready() })).OnClick(func() {
					if !ready() {
						return
					}
					cur := b.multiDraft(msg.Question, len(msg.Choices))
					cur.note = noteSig.Peek()
					ans := store.FormatMultiAnswer(msg.Choices, cur.selected, cur.note)
					b.setMultiDraft(msg.Question, cur)
					a.sendDiscAnswer(msg.Question, ans, false)
					b.uiRev++
					a.markDiscDirty()
				})
			})
		})
		return
	}
	stacked := len(msg.Choices) > 0 && discShouldStackChoices(msg.Choices)
	if b.choiceNotes == nil {
		b.choiceNotes = map[string]string{}
	}
	choiceNoteSig := ui.NewSignal(b.choiceNotes[msg.Question])
	sendChoice := func(ch string) {
		if b.sending {
			return
		}
		ans := ch
		if note := strings.TrimSpace(choiceNoteSig.Peek()); note != "" {
			ans = ch + "\n\n" + note
		}
		a.sendDiscAnswer(msg.Question, ans, false)
		a.markDiscDirty()
	}
	renderCustom := func() {
		custom := ui.ButtonBase().Key("answer-"+msg.ID).Style(
			style.Height(sz(24)), style.Padding(0, 8, 0, 6), style.Gap(4), style.Radius(rRow), style.Align(style.Center),
			style.Background(style.Transparent), style.Hover(style.Background(p.fill)), hoverColorTransition,
		).Label(m.DiscAnswerEllipsis()).Disabled(b.sending)
		pressable(custom)
		custom.Children(func() {
			styledIcon(iconPencil, fsSmall, style.Palette.Accent)
			smallText(m.DiscAnswerEllipsis(), style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.Margin(0, 0, 2*cjkLift, 0), style.SingleLine(true))
		})
		custom.OnClick(func() {
			if b.sending {
				return
			}
			b.answerQ, b.quote = msg.Question, ""
			a.markDiscDirty()
		})
	}
	ui.Column().Style(style.Margin(6, 0, 0, 0), style.Gap(6), style.Padding(8, 12), style.Radius(rCard), style.Background(p.wash), style.MinWidth(0)).Children(func() {
		if stacked {
			ui.Column().Style(style.Gap(6), style.MinWidth(0)).Children(func() {
				for i, choice := range msg.Choices {
					ch := choice
					btn := ui.ButtonBase().Key(fmt.Sprint("choice-", msg.ID, "-", i)).Style(
						style.MinHeight(sz(28)), style.Padding(4, 12), style.Radius(rRow), style.Align(style.Center),
						style.Background(p.fill), style.Hover(style.Background(p.fillHi)), hoverColorTransition,
					).Label(ch).Disabled(b.sending)
					pressable(btn)
					btn.Children(func() {
						ui.Text(ch).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.LineHeight(1.4), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					})
					btn.OnClick(func() { sendChoice(ch) })
				}
				ui.Row().Style(style.Align(style.Center)).Children(renderCustom)
			})
		} else {
			ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center), style.MinWidth(0)).Children(func() {
				for i, choice := range msg.Choices {
					ch := choice
					pressable(compactButton(ch).Disabled(b.sending)).Key(fmt.Sprint("choice-", msg.ID, "-", i)).OnClick(func() { sendChoice(ch) })
				}
				renderCustom()
			})
		}
		if len(msg.Choices) > 0 {
			fieldInputSig(choiceNoteSig, m.DiscChoiceNotePlaceholder()).Key("cnote-" + msg.ID).OnChange(func() {
				if b.choiceNotes == nil {
					b.choiceNotes = map[string]string{}
				}
				b.choiceNotes[msg.Question] = choiceNoteSig.Peek()
			})
		}
	})
}

// discManagedSubtaskRow 将托管子任务回传消息渲染为全宽 760pt 中性系统回传卡片（不冒充人类气泡、隐藏英文 system 指令）。
func (a *app) discManagedSubtaskRow(rowEl ui.Element, d *discDetail, msg discMessage, notice managedSubtaskNotice, archived bool, feed *discFeedState) {
	t, p := curPalette()
	m := L()
	statusBg, statusFg := soft(t, p.sage), p.sage
	statusLabel := m.DiscSubtaskDone()
	switch notice.Status {
	case "failed":
		statusBg, statusFg = soft(t, style.Palette.Danger), style.Palette.Danger
		statusLabel = m.DiscSubtaskFailed()
	case "exited":
		statusBg, statusFg = soft(t, style.Palette.Danger), style.Palette.Danger
		statusLabel = m.DiscSubtaskExited()
	case "stopped":
		statusBg, statusFg = p.wash, style.Palette.TextMuted
		statusLabel = m.TasksStatusStopped()
	}
	longSummary := notice.Summary != "" && (len([]rune(notice.Summary)) > 140 || strings.Count(notice.Summary, "\n") >= 2)
	expanded := a.disc.subtaskOpen[msg.ID]
	taskLink := a.discMarkdownTaskLink()

	localHov := ui.NewSignal(false)
	rowEl.OnHover(func(in bool) { localHov.Set(in) })
	rowEl.Children(func() {
		ui.Column().Key("subtask-card-"+msg.ID).Style(
			style.Width(style.Fill), style.Gap(6), style.Padding(8, 12), style.Radius(rCard),
			style.Background(p.botCard), style.BorderWidth(hairline), style.BorderColor(p.line),
			style.MinWidth(0),
		).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				discTag(statusLabel, statusBg, statusFg, style.NoShrink(true))
				if notice.Title != "" {
					smallText(notice.Title, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
				}
				if notice.TaskID != "" {
					if openFn := func() func() {
						if taskLink != nil {
							return taskLink(notice.TaskID)
						}
						return nil
					}(); openFn != nil {
						btn := discTag(notice.TaskID, p.inlineFileBg, p.sky, style.Font(monoFont), style.NoShrink(true)).Role(ui.RoleButton)
						pressable(btn).OnClick(openFn)
					} else {
						discTag(notice.TaskID, p.wash, style.Palette.TextMuted, style.Font(monoFont), style.NoShrink(true))
					}
				}
				ui.Spacer()
				mutedText(m.AppTime(msg.CreatedAt.Local()), style.FontFeatures("tnum"), style.NoShrink(true))
			})
			if msg.Quote != "" {
				a.discInlineQuoteRow(d, msg, nil)
			}
			if notice.Summary != "" {
				attrs := []style.Attr{style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5)}
				if longSummary && !expanded {
					attrs = append(attrs, style.MaxLines(2))
				}
				sumEl := ui.Text(notice.Summary).Key("subtask-sum-" + msg.ID).Style(attrs...).Selectable()
				a.discMessageContextMenu(sumEl, d, msg, archived)
			}
			if notice.Report != "" || longSummary {
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
					if notice.Report != "" {
						chip := ui.Row().Key("subtask-report-"+msg.ID).Style(
							style.Gap(6), style.Padding(4, 8), style.Radius(rRow), style.Align(style.Center),
							style.Background(p.wash), style.Hover(style.Background(p.fill)), hoverColorTransition,
						).Role(ui.RoleButton).Tooltip(notice.Report)
						pressable(chip)
						chip.Children(func() {
							fileGlyph(notice.Report, fsSmall)
							smallText(shortPath(notice.Report), style.Palette.Accent, style.Font(monoFont), style.MaxLines(1), style.Shrink(1))
						})
						chip.OnClick(func() { a.openDiscFile(notice.Report) })
					}
					if longSummary {
						lbl := m.DiscSubtaskExpand()
						if expanded {
							lbl = m.DiscSubtaskCollapse()
						}
						pressable(compactButton(lbl).Key("subtask-toggle-" + msg.ID)).OnClick(func() {
							if expanded {
								delete(a.disc.subtaskOpen, msg.ID)
							} else {
								if a.disc.subtaskOpen == nil {
									a.disc.subtaskOpen = map[string]bool{}
								}
								a.disc.subtaskOpen[msg.ID] = true
							}
							a.disc.uiRev++
							a.markDiscDirty()
						})
					}
				})
			}
		})
		a.discMessageHoverActions(rowEl, d, msg, archived, false, false, false, localHov.Get)
	})
	a.discMessageContextMenu(rowEl, d, msg, archived)
}

// discMessageContextMenu 为消息行及可选正文挂统一右键菜单（有选区时复制选区，否则复制整条正文），
// 覆盖 Selectable() 的内置编辑菜单，避免正文右键找不到「引用 / 标为关键」。
func (a *app) discMessageContextMenu(target ui.Element, d *discDetail, msg discMessage, archived bool) {
	contextMenu(target, func(pm *popMenu) {
		a.populateDiscMessageMenu(pm, target, d, msg, archived)
	})
}

// discHumanMessage 按方案 A 渲染人类消息：
//   - 外部同事：左对齐柔蓝气泡（MaxWidth 86%），顶行 [20px 头像] 姓名 · 时间，去掉重复「飞书群」标签；
//   - 自己（房主）：右对齐中性无描边气泡（MaxWidth 82%），无头像头行，与活跃会话 100% 同构。
func (a *app) discHumanMessage(rowEl ui.Element, d *discDetail, msg discMessage, archived bool, turnIndexOf func(string) int) {
	t, p := curPalette()
	m := L()
	parsedMeta := parseFeishuDisplayBody(msg.Body)
	resolvedName := strings.TrimSpace(msg.AuthorName)
	if resolvedName == "" {
		resolvedName = parsedMeta.Sender
	}
	other := a.isDiscPeerHumanMessage(d, msg)
	targets := msg.targetList()
	showTargets := !discHideSingleTargetTag(d, msg, targets)

	hovSig := ui.NewSignal(false)
	rowEl.OnHover(func(in bool) { hovSig.Set(in) })

	if other {
		displayAuthor := cmp.Or(resolvedName, m.DiscLarkSource())
		authorID := msg.AuthorID
		if authorID == "" || authorID == a.selfID(d) {
			authorID = "lark:" + displayAuthor
		}
		rowEl.Style(style.Align(style.Start), style.Gap(4)).Children(func() {
			// 同事顶行：[20px 头像] 姓名 · 时间（去掉冗余「飞书群」标签）
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				a.personAvatar("", authorID, displayAuthor, discMsgAvatarSize())
				smallText(displayAuthor, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
				if !msg.CreatedAt.IsZero() {
					smallText("·", p.faint, style.NoShrink(true))
					smallText(m.AppTime(msg.CreatedAt.Local()), p.faint, style.FontFeatures("tnum"), style.NoShrink(true)).Tooltip(m.AppDateTime(msg.CreatedAt.Local()))
				}
				if showTargets {
					for _, tgt := range targets {
						if tgt.Name != "" {
							discTag("@"+tgt.Name, p.fill, style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)))
						}
					}
				}
				if msg.KeyAt != nil {
					styledIcon(iconStarFilled, fsSmall, p.honey).Tooltip(m.DiscKeyMessage())
				}
			})
			ui.Column().Key("peer-col-"+msg.ID).Style(
				style.AlignSelf(style.Start),
				style.MaxWidth(style.Percent(86)),
				style.Gap(6),
				style.Padding(8, 12),
				style.Radius(rCard),
				style.Background(softBubble(t, p.sky)),
				style.BorderWidth(hairline),
				style.BorderColor(softBubbleBorder(t, p.sky)),
				style.MinWidth(0),
			).Children(func() {
				a.discMessageBodyLive(d, msg, true, nil, nil, turnIndexOf)
			})
			a.discMessageHoverActions(rowEl, d, msg, archived, false, false, false, hovSig.Get)
		})
		return
	}

	// 房主自己消息：与 session_card.go 100% 同构——右对齐中性无描边气泡（MaxWidth 82%），无头像头行
	ownerBg := p.band
	if t.Dark {
		ownerBg = p.raised
	}
	rowEl.Style(style.Align(style.End), style.Gap(4)).Children(func() {
		if showTargets || msg.Kind == "answer" || msg.KeyAt != nil {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Justify(style.End), style.Wrap(true)).Children(func() {
				if msg.Kind == "answer" {
					mutedText(m.DiscAnswerLabel())
				}
				if showTargets {
					for _, tgt := range targets {
						if tgt.Name != "" {
							discTag("@"+tgt.Name, p.fill, style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)))
						}
					}
				}
				if msg.KeyAt != nil {
					styledIcon(iconStarFilled, fsSmall, p.honey).Tooltip(m.DiscKeyMessage())
				}
			})
		}
		bubble := ui.Column().Key("own-col-"+msg.ID).Style(
			style.AlignSelf(style.End),
			style.MaxWidth(style.Percent(82)),
			style.Gap(6),
			style.Padding(8, 12),
			style.Radius(rCard),
			style.Background(ownerBg),
			style.MinWidth(0),
		)
		if !msg.CreatedAt.IsZero() {
			bubble.Tooltip(m.AppDateTime(msg.CreatedAt.Local()))
		}
		bubble.Children(func() {
			a.discMessageBodyLive(d, msg, true, nil, nil, turnIndexOf)
		})
		a.discMessageHoverActions(rowEl, d, msg, archived, true, true, false, hovSig.Get)
	})
}

// discMessageStatusTags 渲染机器人消息的状态标签（提问、失败、多成员 @ 目标、星标），不含时间。
func (a *app) discMessageStatusTags(d *discDetail, msg discMessage, chip style.Color) {
	_, p := curPalette()
	m := L()
	switch {
	case msg.Kind == "question":
		if d.execs[msg.Execution].State == "waiting" && !answered(d, msg) {
			pendingLabel()
		} else {
			mutedText(m.DiscQuestionLabel())
		}
	case msg.Kind == "reply" && msg.Outcome == "failed":
		smallText(m.DiscReportedFailed(), style.Palette.Danger, style.FontWeight(style.Weight(fwMedium)))
	}
	targets := msg.targetList()
	if !discHideSingleTargetTag(d, msg, targets) {
		for _, tgt := range targets {
			if tgt.Name != "" {
				discTag("@"+tgt.Name, chip, style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)))
			}
		}
	}
	if msg.KeyAt != nil {
		styledIcon(iconStarFilled, fsSmall, p.honey).Tooltip(m.DiscKeyMessage())
	}
}

// discStructHash 计算当前讨论页的结构签名（零堆分配），涵盖除流式消息正文之外的全部可见结构状态；
// 仅流式正文更新时哈希不变，由 discMessageBody 内部响应式文本/局部 Markdown 原地刷新，避免整页重建。
func (a *app) discStructHash(roomKey string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	mixU64 := func(v uint64) {
		h ^= v
		h *= prime64
	}
	mixStr := func(s string) {
		mixU64(uint64(len(s)))
		for i := 0; i < len(s); i++ {
			h ^= uint64(s[i])
			h *= prime64
		}
	}
	mixBool := func(b bool) {
		if b {
			mixU64(1)
		} else {
			mixU64(0)
		}
	}

	b := &a.disc
	d := a.discDetailFor(roomKey)
	mixStr(roomKey)
	mixBool(d != nil)
	mixBool(b.panel)
	mixStr(b.rightTab)
	mixU64(b.uiRev)
	mixStr(b.searchQ)
	mixBool(b.hits != nil)
	mixU64(uint64(len(b.hits)))
	mixBool(b.sending)
	mixBool(d != nil && d.pagingBusy())
	// 消费 b.reveal 后值转入 b.revealed；哈希取两者非空值配合 revealSeq，
	// 避免消费后下一帧 structHash 抖动重建 ui.List 冲掉刚下发的 ScrollTo。
	revealKey := b.reveal
	if revealKey == "" {
		revealKey = b.revealed
	}
	mixStr(revealKey)
	mixU64(b.revealSeq)
	mixStr(b.flash)
	mixBool(b.flash != "" && time.Since(b.flashAt) <= 2*time.Second)
	mixStr(b.quote)
	mixStr(b.answerQ)
	mixU64(a.discThumbs.ver)
	mixU64(uint64(len(b.traceOpen)))
	var traceOpenXor uint64
	for k, open := range b.traceOpen {
		if !open {
			continue
		}
		th := uint64(offset64)
		for i := 0; i < len(k); i++ {
			th = (th ^ uint64(k[i])) * prime64
		}
		traceOpenXor ^= th
	}
	mixU64(traceOpenXor)
	mixU64(uint64(len(b.traceData)))
	var traceDataXor uint64
	for k, td := range b.traceData {
		th := uint64(offset64)
		for i := 0; i < len(k); i++ {
			th = (th ^ uint64(k[i])) * prime64
		}
		th = (th ^ uint64(td.EventCount)) * prime64
		th = (th ^ uint64(td.UpdatedAt.UnixNano())) * prime64
		if td.Finalized {
			th = (th ^ 1) * prime64
		}
		th = (th ^ uint64(td.Summary.Tools)) * prime64
		th = (th ^ uint64(td.Summary.Commands)) * prime64
		th = (th ^ uint64(td.Summary.Skills)) * prime64
		th = (th ^ uint64(td.Summary.MCP)) * prime64
		th = (th ^ uint64(td.Summary.Web)) * prime64
		th = (th ^ uint64(td.Summary.Failed)) * prime64
		th = (th ^ uint64(len(td.Summary.Events))) * prime64
		th = (th ^ uint64(len(td.Summary.Files))) * prime64
		th = (th ^ uint64(len(td.Summary.Tests))) * prime64
		traceDataXor ^= th
	}
	mixU64(traceDataXor)
	if st := a.disc.tabStates[roomKey]; st != nil {
		mixStr(st.active)
		mixU64(uint64(len(st.tabs)))
		for _, tab := range st.tabs {
			mixStr(tab.key)
			mixStr(tab.termID)
			mixStr(tab.wsID)
		}
	} else {
		mixStr("")
		mixU64(0)
	}
	if d == nil {
		return h
	}
	liveWorkers := a.discLiveWorkers(d)
	mixU64(uint64(len(liveWorkers)))
	for _, lw := range liveWorkers {
		mixStr(lw.termID)
		if _, ti := a.findTerminal(lw.termID); ti != nil {
			mixStr(a.sessionStatus(*ti))
		}
	}
	mixStr(d.info.Title)
	mixStr(d.info.Status)
	mixStr(d.info.Description)
	mixStr(d.info.Summary)
	mixStr(d.info.SummaryBy)
	mixStr(d.info.WorkspaceID)
	mixStr(d.info.BotID)
	mixBool(d.info.Lark)
	mixStr(d.info.LarkChatType)
	if s := a.discussion(roomKey); s != nil {
		mixU64(uint64(s.Questions))
		mixU64(uint64(s.PendingPerms))
		mixU64(uint64(s.LiveWaiting))
		mixU64(uint64(s.Active))
	} else {
		mixU64(uint64(d.info.PendingPerms))
		mixU64(uint64(d.info.LiveWaiting))
	}
	mixBool(d.more)
	mixBool(d.moreAfter)
	mixBool(d.follow)
	mixBool(d.pendingScrollEnd)
	mixBool(d.pendingHoldPlace)
	mixU64(uint64(len(d.msgs)))
	for i := range d.msgs {
		m := &d.msgs[i]
		mixStr(m.ID)
		mixU64(uint64(m.Seq))
		mixStr(m.Kind)
		mixStr(m.AuthorID)
		mixStr(m.AuthorName)
		mixStr(m.Outcome)
		mixStr(m.Execution)
		mixStr(m.Question)
		mixStr(m.Quote)
		mixStr(m.Report)
		mixStr(m.KeyBy)
		mixBool(strings.TrimSpace(m.Body) != "")
		mixBool(m.KeyAt != nil)
		mixU64(uint64(uintptr(unsafe.Pointer(m.Card))))
		mixU64(uint64(len(m.Targets)))
		mixU64(uint64(len(m.Attachments)))
		mixU64(uint64(len(m.Choices)))
	}
	mixU64(uint64(len(d.keyMsgs)))
	mixU64(uint64(len(d.members)))
	for i := range d.members {
		mem := &d.members[i]
		mixStr(mem.ID)
		mixStr(mem.Name)
		mixStr(mem.Agent)
		mixStr(mem.Model)
		mixStr(mem.Effort)
		mixStr(mem.WorkspaceLabel)
		mixStr(mem.TaskID)
		mixStr(mem.Worker)
		mixStr(mem.Paused)
		mixStr(mem.Permission)
		mixBool(mem.ApplyPending)
		mixU64(uint64(mem.ConfigVersion))
		mixU64(uint64(mem.WorkerConfig))
		mixBool(mem.RemovedAt != nil)
		mixBool(mem.Terminal != nil)
		if mem.Terminal != nil {
			mixBool(mem.Terminal.Running)
			if mem.Terminal.AgentState != nil {
				mixStr(mem.Terminal.AgentState.Status)
			}
		}
	}
	// map 遍历顺序随机，用与顺序无关的异或混合执行项、实时状态与进度。
	mixU64(uint64(len(d.execs)))
	var execXor uint64
	for id, x := range d.execs {
		eh := uint64(offset64)
		for i := 0; i < len(id); i++ {
			eh = (eh ^ uint64(id[i])) * prime64
		}
		for i := 0; i < len(x.State); i++ {
			eh = (eh ^ uint64(x.State[i])) * prime64
		}
		for i := 0; i < len(x.Reason); i++ {
			eh = (eh ^ uint64(x.Reason[i])) * prime64
		}
		for i := 0; i < len(x.Reply); i++ {
			eh = (eh ^ uint64(x.Reply[i])) * prime64
		}
		for i := 0; i < len(x.Worker); i++ {
			eh = (eh ^ uint64(x.Worker[i])) * prime64
		}
		for i := 0; i < len(x.Model); i++ {
			eh = (eh ^ uint64(x.Model[i])) * prime64
		}
		for i := 0; i < len(x.Effort); i++ {
			eh = (eh ^ uint64(x.Effort[i])) * prime64
		}
		for i := 0; i < len(x.WorkspaceLabel); i++ {
			eh = (eh ^ uint64(x.WorkspaceLabel[i])) * prime64
		}
		eh = (eh ^ uint64(x.TraceCount)) * prime64
		eh = (eh ^ uint64(x.QueueOrder)) * prime64
		eh = (eh ^ uint64(x.Acked)) * prime64
		var flags uint64
		if x.StartedAt != nil {
			flags |= 1
		}
		if x.EndedAt != nil {
			flags |= 2
		}
		if x.Deliverable != nil {
			flags |= 4
		}
		if x.Confirmed {
			flags |= 8
		}
		if x.Terminal {
			flags |= 16
		}
		eh = (eh ^ flags) * prime64
		execXor ^= eh
	}
	mixU64(execXor)
	mixU64(uint64(len(d.progress)))
	var progXor uint64
	for id, pr := range d.progress {
		ph := uint64(offset64)
		for i := 0; i < len(id); i++ {
			ph = (ph ^ uint64(id[i])) * prime64
		}
		for i := 0; i < len(pr.Tool); i++ {
			ph = (ph ^ uint64(pr.Tool[i])) * prime64
		}
		for i := 0; i < len(pr.Phase); i++ {
			ph = (ph ^ uint64(pr.Phase[i])) * prime64
		}
		for i := 0; i < len(pr.ToolInput); i++ {
			ph = (ph ^ uint64(pr.ToolInput[i])) * prime64
		}
		for i := 0; i < len(pr.Draft); i++ {
			ph = (ph ^ uint64(pr.Draft[i])) * prime64
		}
		if pr.Waiting {
			ph = (ph ^ 1) * prime64
		}
		for i := 0; i < len(pr.WaitingMessage); i++ {
			ph = (ph ^ uint64(pr.WaitingMessage[i])) * prime64
		}
		ph = (ph ^ uint64(pr.Subagents)) * prime64
		ph = (ph ^ uint64(pr.Events)) * prime64
		progXor ^= ph
	}
	mixU64(progXor)
	mixU64(uint64(len(d.perms)))
	for i := range d.perms {
		mixStr(d.perms[i].ID)
		mixStr(d.perms[i].ExecID)
		mixStr(d.perms[i].Worker)
		mixStr(d.perms[i].Tool)
		mixStr(d.perms[i].Summary)
	}
	mixU64(uint64(len(d.resolvedPerms)))
	for i := range d.resolvedPerms {
		mixStr(d.resolvedPerms[i].ID)
		mixStr(d.resolvedPerms[i].Behavior)
		mixStr(d.resolvedPerms[i].Source)
	}
	mixU64(uint64(len(d.live)))
	var liveXor uint64
	for k, v := range d.live {
		lh := uint64(offset64)
		for i := 0; i < len(k); i++ {
			lh = (lh ^ uint64(k[i])) * prime64
		}
		for i := 0; i < len(v); i++ {
			lh = (lh ^ uint64(v[i])) * prime64
		}
		liveXor ^= lh
	}
	mixU64(liveXor)
	mixStr(b.filter[roomKey])
	mixStr(b.insTab[roomKey])
	mixBool(b.showSilentTurns[roomKey])
	mixU64(uint64(len(b.chatterExpanded)))
	var chatterXor uint64
	for k, open := range b.chatterExpanded {
		if !open {
			continue
		}
		ch := uint64(offset64)
		for i := 0; i < len(k); i++ {
			ch = (ch ^ uint64(k[i])) * prime64
		}
		chatterXor ^= ch
	}
	mixU64(chatterXor)
	mixU64(uint64(len(b.draftOpen)))
	var draftXor uint64
	for k, open := range b.draftOpen {
		if !open {
			continue
		}
		dh := uint64(offset64)
		for i := 0; i < len(k); i++ {
			dh = (dh ^ uint64(k[i])) * prime64
		}
		draftXor ^= dh
	}
	mixU64(draftXor)
	mixU64(uint64(len(b.subtaskOpen)))
	var subtaskXor uint64
	for k, open := range b.subtaskOpen {
		if !open {
			continue
		}
		sh := uint64(offset64)
		for i := 0; i < len(k); i++ {
			sh = (sh ^ uint64(k[i])) * prime64
		}
		subtaskXor ^= sh
	}
	mixU64(subtaskXor)
	mixU64(uint64(len(b.cardPanelOpen)))
	return h
}

// discComposerHash 计算底部输入区自身依赖的最小稳定结构指纹（零堆分配），
// 彻底剔除运行态/草稿态字段（busyExec、Worker、TaskID、sending、quote、answerQ、atts、syncToLark、ApplyPending、projects/workspaces/modelCatalogs 等），
// 确保同一房间内 disc-input TextArea 全生命周期仅挂载一次，绝不因轮询、状态切变、增删附件或引用切换重建而打断中文 IME 预编辑。
func (a *app) discComposerHash(roomKey string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	mixU64 := func(v uint64) {
		h ^= v
		h *= prime64
	}
	mixStr := func(s string) {
		mixU64(uint64(len(s)))
		for i := 0; i < len(s); i++ {
			h ^= uint64(s[i])
			h *= prime64
		}
	}
	mixBool := func(v bool) {
		if v {
			mixU64(1)
		} else {
			mixU64(0)
		}
	}

	b := &a.disc
	d := a.discDetailFor(roomKey)
	mixStr(roomKey)
	mixBool(d != nil)
	if d == nil {
		return h
	}
	mixBool(b.sel == d.key)
	mixStr(d.info.Status)
	mixBool(d.writable())
	return h
}

func (a *app) sanitizeDiscComposerDraft(d *discDetail) *discMessage {
	b := &a.disc
	var question *discMessage
	if b.answerQ != "" {
		for i := range d.msgs {
			if d.msgs[i].Kind == "question" && d.msgs[i].Question == b.answerQ {
				question = &d.msgs[i]
			}
		}
		if question == nil || answered(d, *question) {
			b.answerQ, question = "", nil
		}
	}
	return question
}

// cachedMarkdown 按消息 ID 与裁剪后原文复用解析好的 Markdown（含表格列宽缓存），避免滚动复用或卡片重挂载重复解析。
func (d *discDetail) cachedMarkdown(id, raw string) []mdBlock {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if d == nil || id == "" {
		return parseMarkdown(trimmed)
	}
	if d.md == nil {
		d.md = map[string][]mdBlock{}
	}
	if d.mdBody == nil {
		d.mdBody = map[string]string{}
	}
	blocks, ok := d.md[id]
	if !ok || d.mdBody[id] != trimmed {
		blocks = parseMarkdown(trimmed)
		d.md[id] = blocks
		d.mdBody[id] = trimmed
		if d.mdChunks != nil {
			delete(d.mdChunks, id)
		}
	}
	return blocks
}

// discMessageBody 是一条消息的内容：引用、正文（回复按 Markdown）、报告文件、附件。
// 正文通过 discSig 响应式读取，流式输出只更新当前消息文本或局部 Markdown，不重建整页。
func (a *app) discMessageBody(d *discDetail, msg discMessage, inBubble bool) {
	a.discMessageBodyEx(d, msg, inBubble, nil, nil)
}

func (a *app) discMessageBodyEx(d *discDetail, msg discMessage, inBubble bool, syntheticQuote *feishuDisplayQuote, supersededDrafts []discMessage) {
	a.discMessageBodyLive(d, msg, inBubble, syntheticQuote, supersededDrafts, nil)
}

func (a *app) discMessageBodyLive(d *discDetail, msg discMessage, inBubble bool, syntheticQuote *feishuDisplayQuote, supersededDrafts []discMessage, turnIndexOf func(string) int) {
	a.discMessageBodyChunkLive(d, msg, inBubble, syntheticQuote, supersededDrafts, turnIndexOf, nil)
}

func (a *app) discMessageBodyChunkLive(d *discDetail, msg discMessage, inBubble bool, syntheticQuote *feishuDisplayQuote, supersededDrafts []discMessage, turnIndexOf func(string) int, splitFirstBlocks []mdBlock) {
	a.discMessageBodyChunkLiveWithWidth(d, msg, inBubble, syntheticQuote, supersededDrafts, turnIndexOf, splitFirstBlocks, a.transcriptWidth())
}

func (a *app) discMessageBodyChunkLiveWithWidth(d *discDetail, msg discMessage, inBubble bool, syntheticQuote *feishuDisplayQuote, supersededDrafts []discMessage, turnIndexOf func(string) int, splitFirstBlocks []mdBlock, availW float32) {
	t, p := curPalette()
	m := L()
	parsedFeishu := parseFeishuDisplayBody(msg.Body)
	activeQuote := parsedFeishu.Quote
	if activeQuote == nil && msg.Quote == "" {
		activeQuote = syntheticQuote
	}
	if msg.Quote != "" || activeQuote != nil {
		a.discInlineQuoteRowLive(d, msg, activeQuote, turnIndexOf)
	}
	if len(supersededDrafts) > 0 {
		open := a.disc.draftOpen[msg.ID]
		lbl := m.DiscGateRetryDraft()
		if open {
			lbl = m.DiscGateRetryDraftHide()
		}
		ui.Column().Key("drafts-"+msg.ID).Style(style.Gap(4), style.MinWidth(0)).Children(func() {
			toggle := ui.Row().Key("draft-toggle-"+msg.ID).Style(
				style.Padding(2, 6), style.Radius(rSmall), style.Gap(4),
				style.Background(style.Transparent), style.Hover(style.Background(p.wash)),
				hoverColorTransition, style.Align(style.Center),
			).Role(ui.RoleButton).Label(lbl)
			pressable(toggle)
			toggle.Children(func() {
				mutedText(lbl, style.SingleLine(true))
				ic := iconChevron
				if open {
					ic = iconDown
				}
				styledIcon(ic, fsSmall, style.Palette.TextMuted)
			})
			toggle.OnClick(func() {
				if open {
					delete(a.disc.draftOpen, msg.ID)
				} else {
					if a.disc.draftOpen == nil {
						a.disc.draftOpen = map[string]bool{}
					}
					a.disc.draftOpen[msg.ID] = true
				}
				a.disc.uiRev++
				a.markDiscDirty()
			})
			if open {
				for _, dr := range supersededDrafts {
					ui.Column().Key("draft-body-"+dr.ID).Style(
						style.Padding(6, 12), style.Radius(rRow), style.Background(p.wash),
					).Selectable().Children(func() {
						smallText(strings.TrimSpace(dr.Body), style.Palette.TextMuted, style.LineHeight(1.45))
					})
				}
			}
		})
	}
	hasAtts := len(msg.Attachments) > 0
	formatPlainBody := func(raw string) string {
		pf := parseFeishuDisplayBody(raw)
		out := raw
		if pf.FromFeishu {
			out = pf.Body
		}
		if hasAtts {
			out = stripFeishuImagePlaceholders(out)
		}
		return strings.TrimSpace(out)
	}
	if msg.Card != nil {
		a.discExternalCard(d, msg, msg.Card)
	} else if len(splitFirstBlocks) > 0 {
		// 分块首行：直接渲染预切分的首块 Markdown，补齐完整链接芯片与预览钩子，不挂 DynamicOn(liveBody) 避免其他消息流式更新时误唤醒。
		archived := !d.writable()
		mentions := a.discMentionHighlight(d, t, p, true)
		bodyEl := ui.Column().Key("body-md-"+msg.ID).Style(style.Width(style.Fill), style.MinWidth(0)).Selectable()
		bodyEl.Children(func() {
			a.discMarkdownView(d, msg, a.mdSize(), availW, mentions).page(splitFirstBlocks)
		})
		a.discMessageContextMenu(bodyEl, d, msg, archived)
	} else if msg.Kind == "reply" || msg.Kind == "delegate" {
		if strings.TrimSpace(msg.Body) != "" {
			archived := !d.writable()
			msgID := msg.ID
			fallbackBody := msg.Body
			mentions := a.discMentionHighlight(d, t, p, true)
			liveBody := func() string {
				a.sigs.discSig().Get()
				if cur := d.msg(msgID); cur != nil {
					return cur.Body
				}
				return fallbackBody
			}
			bodyEl := ui.Column().Key("body-md-"+msgID).Style(style.Width(style.Fill), style.MinWidth(0)).Selectable()
			bodyEl.Children(func() {
				ui.DynamicOn(liveBody, func(raw string) {
					blocks := d.cachedMarkdown(msgID, raw)
					a.discMarkdownView(d, msg, a.mdSize(), availW, mentions).page(blocks)
				})
			})
			a.discMessageContextMenu(bodyEl, d, msg, archived)
		}
	} else if initialText := formatPlainBody(msg.Body); initialText != "" {
		archived := !d.writable()
		msgID := msg.ID
		fallbackBody := msg.Body
		mentions := a.discMentionHighlight(d, t, p, false)
		if parsedFeishu.Quote != nil && parsedFeishu.Quote.Author != "" {
			mentions = mentions.withExtraName(parsedFeishu.Quote.Author)
		}
		liveBody := func() string {
			a.sigs.discSig().Get()
			if cur := d.msg(msgID); cur != nil {
				return cur.Body
			}
			return fallbackBody
		}
		displaySpans := func() []ui.Span {
			return discMentionSpans(formatPlainBody(liveBody()), ui.Span{}, mentions)
		}
		bodyEl := ui.Spans(displaySpans).Style(style.FontSize(a.mdSize()), style.LineHeight(1.55)).Key("body-txt-" + msgID).Selectable()
		a.discMessageContextMenu(bodyEl, d, msg, archived)
	}
	if len(splitFirstBlocks) == 0 {
		// 统一单块与分块末块的尾部元素顺序：正文 → 交付物条 → 报告/附件芯片。
		a.discReplyDeliverables(d, msg)
		a.discMessageTailChips(d, msg)
	}
}

// discMessageTailChips 渲染消息尾部的报告文件芯片与附件列表（单行消息与分块末行共用）。
func (a *app) discMessageTailChips(d *discDetail, msg discMessage) {
	_, p := curPalette()
	if msg.Report != "" {
		ui.Row().Children(func() {
			chip := ui.Row().Key("report-"+msg.ID).Style(
				style.Gap(6), style.Padding(4, 8), style.Radius(rRow), style.Align(style.Center),
				style.Background(p.wash), style.Hover(style.Background(p.fill)), hoverColorTransition,
			).Role(ui.RoleButton).Tooltip(msg.Report)
			pressable(chip)
			chip.Children(func() {
				fileGlyph(msg.Report, fsSmall)
				smallText(shortPath(msg.Report), style.Palette.Accent, style.Font(monoFont), style.MaxLines(1), style.Shrink(1))
			})
			chip.OnClick(func() { a.openDiscFile(msg.Report) })
		})
	}
	if len(msg.Attachments) > 0 {
		a.attachmentChips(d, msg)
	}
}

func answered(d *discDetail, q discMessage) bool {
	_, ok := d.answerBody(q.Question)
	return ok
}

// discInlineQuoteRow 渲染单行无竖杠「↩ 作者 摘要」轻底胶囊，点击可跳回原消息。
func (a *app) discInlineQuoteRow(d *discDetail, msg discMessage, fq *feishuDisplayQuote) {
	a.discInlineQuoteRowLive(d, msg, fq, nil)
}

func (a *app) discInlineQuoteRowLive(d *discDetail, msg discMessage, fq *feishuDisplayQuote, turnIndexOf func(string) int) {
	_, p := curPalette()
	m := L()
	targetID := msg.Quote
	if targetID == "" && fq != nil {
		if fq.TargetID != "" {
			targetID = fq.TargetID
		} else {
			targetID = resolveFeishuQuoteTarget(d, msg, fq)
		}
	}
	var q *discMessage
	if targetID != "" {
		q = d.msg(targetID)
	}
	author := ""
	summary := ""
	if fq != nil {
		author = fq.Author
		summary = cmp.Or(fq.Title, fq.Text)
	}
	if q != nil {
		if author == "" {
			author = discQuoteAuthor(m, d, q)
		}
		if summary == "" {
			summary = discQuoteSummary(q)
		}
	}
	if summary == "" {
		summary = m.DiscQuotedEarlier()
	}
	liveTurnQuote := fq != nil && fq.TurnKey != "" && turnIndexOf != nil
	var liveAuthor func() string
	var liveLabel func() string
	if liveTurnQuote {
		turnKey, sender := fq.TurnKey, fq.TurnSender
		fallbackAuthor := author
		liveAuthor = func() string {
			if idx := turnIndexOf(turnKey); idx > 0 {
				aStr := m.DiscTurnIndex(idx)
				if sender != "" {
					aStr += " · " + sender
				}
				return aStr
			}
			return fallbackAuthor
		}
		liveLabel = func() string {
			if aStr := liveAuthor(); aStr != "" {
				return aStr + " " + summary
			}
			return summary
		}
	}
	key := "q-" + msg.ID
	if targetID != "" {
		key = "q-" + targetID + "-" + msg.ID
	}
	row := ui.Row().Key(key).Style(
		style.AlignSelf(style.Start),
		style.MaxWidth(style.Percent(100)),
		style.Padding(4, 8),
		style.Gap(6),
		style.Radius(rRow),
		style.Background(p.wash),
		style.Align(style.Center),
		style.MinWidth(0),
	)
	if targetID != "" {
		row.Style(style.Hover(style.Background(p.fill)), hoverColorTransition).Role(ui.RoleButton)
		if liveLabel != nil {
			row.Label(liveLabel)
		} else if author != "" {
			row.Label(author + " " + summary)
		} else {
			row.Label(summary)
		}
		pressable(row)
		row.OnClick(func() { a.discJump(d, targetID, 0) })
	}
	row.Children(func() {
		styledIcon(iconReply, fsSmall, p.faint)
		if liveAuthor != nil {
			ui.Text(liveAuthor).Style(
				style.FontSize(fsSmall),
				style.FontWeight(style.Weight(fwMedium)),
				style.TextColor(style.Palette.Text),
				style.SingleLine(true),
				style.NoShrink(true),
			)
		} else if author != "" {
			smallText(author, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
		}
		smallText(summary, style.Palette.TextMuted, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
	})
}

// resolveFeishuQuoteTarget 在后端未提供 msg.Quote 时，按飞书 message_id 或文本前序兜底定位同讨论中的原消息 ID。
func resolveFeishuQuoteTarget(d *discDetail, msg discMessage, fq *feishuDisplayQuote) string {
	if d == nil || fq == nil {
		return ""
	}
	if fq.MsgID != "" {
		needle := "message_id=" + fq.MsgID
		for i := len(d.msgs) - 1; i >= 0; i-- {
			cand := d.msgs[i]
			if cand.ID == msg.ID || (msg.Seq > 0 && cand.Seq >= msg.Seq) {
				continue
			}
			if strings.Contains(cand.Body, needle) {
				return cand.ID
			}
		}
	}
	return ""
}

// firstNonEmptyLine 返回首个非空行的去首尾空白文本，保留原字面符号（供已回答回显）。
func firstNonEmptyLine(s string) string {
	for s != "" {
		line, rest, _ := strings.Cut(s, "\n")
		s = rest
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// discQuoteSummary 提取被引用消息的干净首行摘要：第三方飞书卡片依次取标题、副标题与正文首行，其余走首行文本清洗。
func discQuoteSummary(q *discMessage) string {
	if q == nil {
		return ""
	}
	if q.Card != nil {
		if summary := cmp.Or(strings.TrimSpace(q.Card.Title), strings.TrimSpace(q.Card.Subtitle), firstLineText(q.Card.Body)); summary != "" {
			return summary
		}
	}
	return firstLineText(q.Body)
}

// firstLineText 是正文第一行有字的内容，自动剥离飞书入站信封与 Markdown 前缀记号。
func firstLineText(s string) string {
	if p := parseFeishuDisplayBody(s); p.FromFeishu {
		s = p.Body
	}
	for s != "" {
		line, rest, _ := strings.Cut(s, "\n")
		s = rest
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#>-*` "))
		if line != "" {
			return line
		}
	}
	return ""
}

// attachmentChips 画附件：点了用系统默认程序打开；文件不在了写明不可用。
func (a *app) attachmentChips(d *discDetail, msg discMessage) {
	_, pal := curPalette()
	m := L()
	root := d.info.ProjectPath
	for _, p := range a.projects {
		if p.ID == d.info.ProjectID {
			root = p.Path
		}
	}
	// 图片直接显示（相邻的排成一行、放不下换行），其余和解不开、不在了的图片照旧是文件标签
	type shown struct {
		att     discAttachment
		abs     string
		missing bool
	}
	var pics, files []shown
	for _, att := range msg.Attachments {
		abs := filepath.Join(root, att.Path)
		it := shown{att: att, abs: abs, missing: d.attachmentMissing(abs)}
		if !it.missing && isImagePath(att.Name) && !a.discThumbs.failed(abs) {
			pics = append(pics, it)
			continue
		}
		files = append(files, it)
	}
	if len(pics) > 0 {
		ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Start)).Children(func() {
			for _, p := range pics {
				a.discImage("img-"+msg.ID+"-"+p.att.ID, p.abs)
			}
		})
	}
	if len(files) == 0 {
		return
	}
	ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
		for _, f := range files {
			att, abs, missing := f.att, f.abs, f.missing
			chip := ui.Row().Key("att-"+att.ID).Style(style.Gap(6), style.Padding(4, 8), style.Radius(rRow), style.Align(style.Center), style.Background(pal.fill)).Role(ui.RoleButton)
			if !missing {
				chip.Style(style.Hover(style.Background(pal.fillHi)), hoverColorTransition)
				pressable(chip)
			}
			chip.Children(func() {
				fileGlyph(att.Name, fsSmall)
				col := style.Palette.Text
				label := humanSize(att.Size)
				if missing {
					col, label = style.Palette.TextMuted, m.DiscAttachmentMissing()
				}
				smallText(att.Name, col, style.MaxLines(1))
				mutedText(label, style.FontFeatures("tnum"))
			})
			if !missing {
				chip.OnClick(func() { mygo.Shell.OpenPath(abs) })
			}
			contextMenu(chip, func(pm *popMenu) {
				if !missing {
					menuRevealItem(pm, abs)
				}
				menuCopyItem(pm, m.CommonCopyPath(), abs)
			})
		}
	})
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func (a *app) openDiscFile(path string) {
	a = a.windowOwner()
	if _, err := os.Stat(path); err != nil {
		a.err = errtext.Text(err)
		return
	}
	mygo.Shell.OpenPath(path)
}

// execStatus 是执行卡上的状态文字和形状。
func execStatus(m locales.Messages, x discExec) (string, string) {
	switch x.State {
	case "queued":
		return m.DiscExecQueued(), "ended"
	case "held":
		return m.DiscExecHeld(), agent.StatusWaiting
	case "blocked":
		return m.DiscExecBlocked(), agent.StatusWaiting
	case "starting":
		return m.DiscExecStarting(), agent.StatusStarting
	case "running":
		return m.CommonInProgress(), agent.StatusWorking
	case "waiting":
		return m.DiscExecWaiting(), agent.StatusWaiting
	case "done":
		return m.CommonDone(), agent.StatusIdle
	case "failed":
		return m.CommonFailed(), "failed"
	case "interrupted":
		return m.DiscExecInterrupted(), "failed"
	case "stopped":
		return m.TasksStatusStopped(), "ended"
	case "cancelled":
		return m.DiscExecCancelled(), "ended"
	case "merged":
		return m.DiscExecMerged(), "ended"
	}
	return x.State, "ended"
}

// execReason 把常驻进程写的原因换成界面语言：同目录并发带着另一位成员的名字。
func execReason(m locales.Messages, x discExec) string {
	if name, ok := strings.CutPrefix(x.Reason, "concurrent:"); ok {
		return m.DiscConcurrent(name)
	}
	return errtext.Text(fmt.Errorf("%s", x.Reason))
}

func (a *app) execCard(d *discDetail, x discExec, showMember bool) {
	t, p := curPalette()
	m := L()
	b := &a.disc
	text, glyph := execStatus(m, x)
	member := d.member(x.Member)
	name := x.Member
	if member != nil {
		name = member.Name
	}
	// 不用你处理的（已完成、已合并，或不可重试的已停止/已取消）收成一行小字；
	// 仍可重试的 stopped/cancelled 保留在 execCard 中提供符合状态的恢复入口，避免提前 return 隐藏重试按钮。
	canRetryStopped := d.writable() && member != nil && member.RemovedAt == nil && !retried(d, x)
	settled := x.State == "done" || x.State == "merged" || ((x.State == "cancelled" || x.State == "stopped") && !canRetryStopped)
	if settled {
		a.execLine(d, x, name, text, glyph, showMember)
		return
	}
	var cached *discExecTrace
	if tr, ok := b.traceData[x.ID]; ok {
		cached = &tr
	}
	// 已完成且回复消息已在窗口可见时，过程入口统一由回复顶部的 discReplyTraceSection 承接，避免同一轮次重复出现两个过程开关。
	traceable := canShowTrace(x, cached) && !(x.State == "done" && d.hasVisibleReply(x.ID))
	traceOpen := traceable && b.traceOpen[x.ID]
	dur := execDurationText(x)
	var pendingPerms []discPerm
	if d.writable() && (x.State == "starting" || x.State == "running" || x.State == "waiting") {
		pendingPerms = d.permsForExec(x.ID)
	}
	liveWaiting := d.writable() && len(pendingPerms) == 0 && d.isExecLiveWaiting(x)
	if len(pendingPerms) > 0 {
		// 挂起工具审批时，卡片头与上方回合分割线保持一致，统一呈现黄色「需要审批」。
		text, glyph = m.DiscPermRequired(), agent.StatusWaiting
	} else if liveWaiting {
		text, glyph = m.TermPending(), agent.StatusWaiting
	}
	cardBg := p.botCard
	if x.State == "held" || x.State == "blocked" || liveWaiting {
		cardBg = soft(t, p.honey)
	}
	modelLabel := discExecModelLabel(x)
	ui.Column().Key("exec-"+x.ID).Style(
		style.Gap(8), style.Padding(8, 12), style.Radius(rCard),
		style.Background(cardBg), style.BorderWidth(hairline), style.BorderColor(p.line),
		style.MinWidth(0),
	).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			if showMember {
				roleID := ""
				if member != nil {
					roleID = member.BotID
				}
				a.memberRoleAvatar(roleID, x.Agent, fsSmall)
				smallText(name, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
			}
			switch glyph {
			case "ended":
				styledIcon(iconHexOutline, fsSmall, style.Palette.TextMuted)
			case "failed":
				styledIcon(iconHexOutline, fsSmall, style.Palette.Danger)
			default:
				statusGlyph(glyph, fsSmall)
			}
			color := style.Palette.TextMuted
			switch {
			case len(pendingPerms) > 0 || liveWaiting:
				color = p.honey
			case x.State == "starting" || x.State == "running":
				color = p.sky
			case x.State == "waiting" || x.State == "held" || x.State == "blocked":
				color = p.honey
			case x.State == "failed" || x.State == "interrupted":
				color = style.Palette.Danger
			}
			smallText(text, color, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
			if dur != "" {
				execDurationView(x, style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.FontFeatures("tnum"), style.NoShrink(true))
			}
			if modelLabel != "" {
				discTag(modelLabel, p.fill, style.Palette.TextMuted, style.Font(monoFont), style.SingleLine(true))
			}
			if x.WorkspaceLabel != "" {
				styledIcon(iconBranch, fsSmall, style.Palette.TextMuted)
				mutedText(a.workspaceRecordLabel(m, x.WorkspaceID, x.WorkspaceLabel), style.Font(monoFont), style.MaxLines(1), style.Shrink(1))
			}
			if x.RetryOf != "" {
				mutedText(m.DiscRetried(), style.NoShrink(true))
			}
			if traceable {
				a.discTraceToggle(x, traceOpen)
			}
		})
		if x.State == "starting" || x.State == "running" || x.State == "waiting" {
			if pr, ok := d.progress[x.ID]; ok {
				a.discProgressLine(pr)
				if strings.TrimSpace(pr.Draft) != "" {
					a.discLiveDraftBlock(d, x.ID, pr.Draft)
				}
			}
		}
		if liveWaiting {
			a.discLiveWaitingCard(d, x, d.progress[x.ID].WaitingMessage)
		}
		a.discResolvedPermStrip(d, x)
		if traceOpen {
			a.discTracePanel(d, x)
		}
		if x.Reason != "" && x.State != "done" {
			mutedText(execReason(m, x), style.LineHeight(1.45)).Selectable()
		}
		if !d.writable() {
			return
		}
		ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
			if d.alive(x) && !liveWaiting {
				pressable(compactButton(m.DiscOpenTerminal())).OnClick(func() {
					a.openDiscWorkerTerminal(x.WorkspaceID, x.Worker)
					a.markDirty()
				})
			}
			switch x.State {
			case "queued", "blocked":
				if x.State == "queued" && d.isFirstPendingForMember(x.Member, x.ID) {
					if prev := d.activeExecForMember(x.Member, x.ID); prev != nil && prev.State != "starting" {
						pressable(compactAccentButton(m.DiscInterruptPrev())).OnClick(func() {
							go a.discussionRequest().discCall("discussion.interrupt_prev", map[string]any{"execution": x.ID, "prevExec": prev.ID})
						})
					}
				}
				if x.State == "blocked" {
					pressable(compactAccentButton(m.DiscRestartContinue())).OnClick(func() {
						go a.discussionRequest().discCall("discussion.member.restart", map[string]any{"member": x.Member})
					})
				}
				pressable(compactButton(m.CommonCancel())).OnClick(func() {
					go a.discussionRequest().discCall("discussion.cancel", map[string]any{"execution": x.ID})
				})
			case "held":
				// 同目录冲突默认优先引导新建独立 worktree；共用目录继续为次级按钮并明确提示冲突风险。
				pressable(compactAccentButton(m.DiscIsolate()).Key("held-iso-" + x.ID)).OnClick(func() {
					go a.discussionRequest().discCall("discussion.isolate", map[string]any{"execution": x.ID})
				})
				pressable(compactButton(m.DiscContinueAnyway()).Key("held-cont-" + x.ID)).OnClick(func() {
					go a.discussionRequest().discCall("discussion.confirm", map[string]any{"execution": x.ID})
				})
				pressable(compactButton(m.CommonCancel()).Key("held-cancel-" + x.ID)).OnClick(func() {
					go a.discussionRequest().discCall("discussion.cancel", map[string]any{"execution": x.ID})
				})
			case "running", "waiting":
				pressable(compactButton(m.DiscStop())).OnClick(func() {
					// 机器人软停无弹窗直达，原子暂停预发送队列由常驻进程保证。
					go a.discussionRequest().discCall("discussion.stop", map[string]any{"execution": x.ID})
				})
			case "failed", "interrupted", "stopped", "cancelled":
				if member != nil && member.RemovedAt == nil && !retried(d, x) {
					pressable(compactButton(m.CommonRetry()).Key("retry-" + x.ID)).OnClick(func() {
						q := a.discussionRequest()
						if x.State == "interrupted" || x.State == "stopped" {
							a.confirm(m.DiscRetrySideEffectTitle(), m.DiscRetrySideEffectBody(), m.CommonRetry(), func() {
								q.discCall("discussion.retry", map[string]any{"execution": x.ID})
							})
							return
						}
						go q.discCall("discussion.retry", map[string]any{"execution": x.ID})
					})
				}
			}
		})
	})
}

// execLine 是收成一行的执行状态：状态、耗时，后面跟着能点的过程与打开终端（文字链接，不是按钮）。
func (a *app) execLine(d *discDetail, x discExec, name, text, glyph string, showMember bool) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	var cached *discExecTrace
	if tr, ok := b.traceData[x.ID]; ok {
		cached = &tr
	}
	// 已完成且回复消息已在窗口可见时，过程入口统一由回复顶部的 discReplyTraceSection 承接，避免同一轮次重复出现两个过程开关。
	traceable := canShowTrace(x, cached) && !(x.State == "done" && d.hasVisibleReply(x.ID))
	traceOpen := traceable && b.traceOpen[x.ID]
	dur := execDurationText(x)
	ui.Column().Key("exec-"+x.ID).Style(style.Gap(4), style.MinWidth(0)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
			if showMember {
				roleID := ""
				if mem := d.member(x.Member); mem != nil {
					roleID = mem.BotID
				}
				a.memberRoleAvatar(roleID, x.Agent, fsSmall)
				mutedText(name, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
			}
			if glyph == "ended" {
				styledIcon(iconHexOutline, fsSmall, style.Palette.TextMuted)
			} else {
				statusGlyph(glyph, fsSmall)
			}
			mutedText(text, style.NoShrink(true))
			if dur != "" {
				execDurationView(x, style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.FontFeatures("tnum"), style.NoShrink(true))
			}
			if traceable {
				a.discTraceToggle(x, traceOpen)
			}
			if d.alive(x) {
				label := m.DiscOpenTerminal()
				l := ui.Row().Key("open-"+x.ID).Style(
					style.Padding(2, 6), style.Radius(rSmall), style.Align(style.Center), style.NoShrink(true),
					style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
				).Role(ui.RoleButton).Label(label)
				pressable(l)
				l.Children(func() { smallText(label, style.Palette.Accent, style.SingleLine(true)) })
				l.OnClick(func() { a.openDiscWorkerTerminal(x.WorkspaceID, x.Worker); a.markDirty() })
			}
		})
		if traceOpen {
			a.discTracePanel(d, x)
		}
	})
}

// retried 是这一轮已经重试过（有更新的一轮）。
func retried(d *discDetail, x discExec) bool {
	d.ensureExecIndex()
	return d.retriedExec[x.ID]
}

// discPausedBanner：成员的队列暂停了（worker 中断、启动失败、常驻进程重启）且还有排队的请求时，给「重新启动并继续」。
func (a *app) discPausedBanner(d *discDetail) {
	t, p := curPalette()
	m := L()
	pausedRow := func(memID string, ic *ui.SVG, text, verb string, onClick func()) {
		chatCenteredColumn(a.transcriptWidth(), func() {
			elevSheet(ui.Row().Key("paused-"+memID)).Style(style.Width(style.Fill), style.Gap(8), style.Padding(8, cardPad), style.Radius(rCard), style.Background(soft(t, p.honey)), style.Align(style.Center)).Children(func() {
				styledIcon(ic, fsBody, p.honey)
				ui.Text(text).Style(style.FontSize(fsSmall), style.LineHeight(1.45), style.Grow(1), style.Shrink(1))
				pressable(accentButton(verb)).OnClick(onClick)
			})
		})
	}
	for _, mem := range activeMembers(d) {
		if mem.Paused == "" {
			continue
		}
		memID := mem.ID
		queued := 0
		for _, x := range d.execs {
			if x.Member == memID && (x.State == "queued" || x.State == "blocked") {
				queued++
			}
		}
		if queued == 0 {
			continue
		}
		pausedRow(memID, iconPause, m.DiscPaused(mem.Name, queued), m.DiscRestartContinue(), func() {
			go a.discussionRequest().discCall("discussion.member.restart", map[string]any{"member": memID})
		})
	}
}

// discComposer 是零抖动独立圆角输入卡：引用、待发附件、环境栏、上下文表盘与发送/停止按钮全拆局部 DynamicOn 槽位，
// 保证 disc-input TextArea 在同一房间全周期只挂载一次，状态切变、增删附件与引用切换绝不打断中文 IME 预编辑。
func (a *app) discComposer(d0 *discDetail) {
	a.discComposerWithHold(d0, nil, nil)
}

func (a *app) discComposerWithHold(d0 *discDetail, discHold *dragHoldState, discHoldSig *ui.Signal[uint64]) {
	c := ui.Current()
	b := &a.disc
	if d0 == nil {
		return
	}
	// 分屏并排展示多个会话时，非焦点格只从各自独立的 b.drafts[d.key] 只读渲染，
	// 严禁改写或绑定焦点格的 b.discDraft，点击后先切为活动会话再进入编辑。
	if b.sel != d0.key {
		a.discComposerInactive(d0)
		return
	}
	roomKey := d0.key
	ds := a.discDockFor(roomKey)
	curDisc := func() *discDetail {
		if d := a.discDetailFor(roomKey); d != nil {
			return d
		}
		return d0
	}
	a.ensureRolesLoaded()
	a.ensureDiscSlashSkills(roomKey, d0, ds)

	doSend := func() {
		d := curDisc()
		if d == nil || !d.writable() {
			return
		}
		txt := b.text
		if ds.textSig != nil {
			txt = ds.textSig.Peek()
			b.text = txt
		}
		question := a.sanitizeDiscComposerDraft(d)
		hasAttachments := len(b.atts) > 0 || len(b.recalledAtts) > 0
		if b.sending || (strings.TrimSpace(txt) == "" && (!hasAttachments || question != nil)) {
			return
		}
		if question != nil {
			b.sending = true
			a.sendDiscAnswer(question.Question, strings.TrimSpace(txt), true)
			ds.bumpComp()
			a.markDiscDirty()
			return
		}
		trimmed := strings.TrimSpace(txt)
		if trimmed == "/new" && !hasAttachments && d.info.Status != "archived" && (d.info.BotID != "" || d.info.Lark) {
			b.text = ""
			b.quote = ""
			b.clientID = ""
			ds.slashSkipText = ""
			setTextAreaTextAtEnd(ds.inputEl, ds.textSig, "", true)
			b.saveDraft()
			ds.bumpComp()
			a.resetBotDirectChat(d.info.BotID, d.key)
			a.markDiscDirty()
			return
		}
		members := activeMembers(d)
		directBot := singleDirectBotMember(d, members)
		targetID := ""
		if directBot != nil {
			targetID = directBot.ID
		}
		params := map[string]any{
			"discussion": d.key,
			"body":       trimmed,
			"target":     targetID,
			"quote":      b.quote,
		}
		if d.info.Lark && d.info.LarkChatType == "group" && b.syncToLark {
			params["syncToLark"] = true
		}
		if len(b.atts) > 0 {
			atts := make([]map[string]string, 0, len(b.atts))
			for _, path := range b.atts {
				atts = append(atts, map[string]string{"path": path})
			}
			params["attachments"] = atts
		}
		if len(b.recalledAtts) > 0 {
			recs := make([]store.RecalledAttachmentRef, 0, len(b.recalledAtts))
			for _, ra := range b.recalledAtts {
				recs = append(recs, store.RecalledAttachmentRef{
					Token:        ra.Token,
					AttachmentID: ra.AttachmentID,
				})
			}
			params["recalledAttachments"] = recs
		}
		if a.discShouldEnqueue(d, directBot) {
			a.enqueueDiscMessage(d.key, params, len(b.recalledAtts) == 0)
			a.markDiscDirty()
			return
		}
		a.sendDiscMessage(d.key, params)
		a.markDiscDirty()
	}

	if b.enterSendKey != "" {
		if b.enterSendKey == roomKey {
			b.text = b.enterSendText
			b.enterSendKey, b.enterSendText = "", ""
			doSend()
		} else {
			b.enterSendKey, b.enterSendText = "", ""
		}
	}
	textSig := ds.ensureTextSig(b.text)

	chatCenteredColumn(a.transcriptWidth(), func() {
		card := ui.Column().Key("disc-composer-card").Style(style.Width(style.Fill), style.Padding(8, 12, 6, 12), style.Gap(6), style.MinWidth(0))
		chatComposerCardSurface(card)
		card.OnFileDrop(func(dropped []string) {
			if len(dropped) == 0 {
				return
			}
			a.attachDiscDraftPaths(roomKey, ds, dropped)
		})
		var in *ui.TextAreaElement
		card.Children(func() {
			// 1. 局部动态槽：回答提示条 / 无竖杠单行引用条
			a.discComposerQuoteAndAnswerSlot(c, roomKey, d0, ds)

			// 2. 局部动态槽：48×48 图片缩略图 + 文件胶囊（支持本机新附件与召回附件）
			a.discComposerAttachmentsSlot(c, roomKey, d0, ds)

			// 3. 局部动态槽：发送/队列错误提示条
			a.discComposerNoticeSlot(c, ds)

			// 4. 持久化多行输入框（动态占位文案，不随运行态或草稿态重建）
			placeholder := func() string {
				a.sigs.discSig().Get()
				ds.compSig.Get()
				m := locales.In(c.Locale())
				d := curDisc()
				if d == nil {
					return m.DiscPlaceholder()
				}
				if a.sanitizeDiscComposerDraft(d) != nil {
					return m.DiscAnswerPlaceholder()
				}
				if directBot := singleDirectBotMember(d, activeMembers(d)); directBot != nil {
					if d.activeExecForMember(directBot.ID, "") != nil || d.queuePaused || len(d.queuedDrafts) > 0 {
						return m.DiscQueuePlaceholder(directBot.Name)
					}
					return m.DiscPlaceholderTo(directBot.Name)
				}
				return m.DiscPlaceholder()
			}
			in = ui.TextAreaBase(textSig).Placeholder(placeholder).Lines(1, 9)
			in.Key("disc-input").Label(placeholder).Style(
				style.MinHeight(sz(28)),
				style.FontSize(fsBody),
				style.Margin(0, -12, 0, 0),
				style.Padding(2, 12, 2, 0),
			)
			in.TextRanges(func() []ui.TextRange {
				a.sigs.discSig().Get()
				ds.compSig.Get()
				return a.discSlashInputRanges(c, curDisc(), ds, textSig.Get())
			})
			ds.inputEl = in
			ui.OnCleanup(func() {
				if ds.inputEl == in {
					ds.inputEl = nil
					ds.inputFocused = false
				}
			})
			in.OnFocus(func(focused bool) {
				if ds.inputFocused != focused {
					ds.inputFocused = focused
					// 组件挂载自动聚焦或卸载失焦时 OnFocus 会在构建作用域内同步触发，延后到帧尾避免 WriteInOwnedScope。
					if a.sigs.inBuild > 0 {
						if ctx := a.uiContext(); ctx != nil {
							ctx.Post(ds.bumpComp)
						}
					} else {
						ds.bumpComp()
					}
				}
				if focused {
					b.inputFocusedKey = roomKey
				} else if a.sigs.inBuild == 0 && b.inputFocusedKey == roomKey {
					b.inputFocusedKey = ""
				}
			})
			in.OnChange(func() {
				txt := textSig.Peek()
				b.text = txt
				if ds.slashSkipText != "" && txt != ds.slashSkipText {
					ds.slashSkipText = ""
				}
				if ds.composerErr != "" {
					ds.composerErr = ""
				}
				ds.bumpComp()
			})
			if b.focusInput == roomKey {
				b.focusInput = ""
				b.inputFocusedKey = roomKey
				setTextAreaTextAtEnd(in, textSig, b.text, true)
				// 新挂载的 TextArea 在首帧提交后才把 textSig 同步进编辑缓冲；通过 Post 补置尾光标避免落在开头。
				if targetText := b.text; targetText != "" && c != nil {
					targetIn := in
					c.Post(func() {
						if targetIn != nil && targetIn.Valid() && b.sel == roomKey && !targetIn.Composing() && textSig.Peek() == targetText {
							end := utf8.RuneCountInString(targetText)
							targetIn.SetTextSelection(end, end)
							targetIn.Focus()
						}
					})
				}
			} else if b.inputFocusedKey == roomKey && !ui.Current().ModalOpen() {
				in.Focus()
			}
			a.bindShortcutIn(in.Element, "sendMessage", func() {
				if !in.Composing() {
					doSend()
				}
			})
			in.OnTextKey(func(k ui.TextKey) bool {
				txt := k.Text()
				d := curDisc()
				if k.Key == ui.KeyEscape && k.Mods == 0 {
					if ds.termPeekOpen {
						a.closeDiscTermPeek(ds)
						return true
					}
					if ds.ctxOpen {
						ds.closeContextPop()
						return true
					}
					if ds.lightbox.open {
						ds.closeLightbox()
						return true
					}
				}
				if !ds.ctxOpen && !ds.termPeekOpen && !ds.lightbox.open && k.Mods == 0 {
					if items := a.discSlashItems(c, d, ds, txt); len(items) > 0 {
						switch k.Key {
						case ui.KeyUp:
							if ds.slashHot > 0 {
								ds.slashHot--
							} else {
								ds.slashHot = len(items) - 1
							}
							ds.setSlashHot(ds.slashHot)
							return true
						case ui.KeyDown:
							ds.slashHot = (ds.slashHot + 1) % len(items)
							ds.setSlashHot(ds.slashHot)
							return true
						case ui.KeyTab, ui.KeyEnter:
							idx := min(max(ds.slashHot, 0), len(items)-1)
							item := items[idx]
							k.Replace(0, utf8.RuneCountInString(txt), item.Insert)
							b.text = item.Insert
							ds.setSlashHot(0)
							ds.slashSkipText = item.Insert
							b.saveDraft()
							ds.bumpComp()
							return true
						case ui.KeyEscape:
							ds.slashSkipText = txt
							ds.bumpComp()
							return true
						}
					}
				}
				if strings.TrimSpace(txt) == "" && len(b.atts) == 0 && len(b.recalledAtts) == 0 && b.answerQ == "" && d != nil && len(d.perms) > 0 {
					if a.handleDiscPermKey(roomKey, d, ds, k.Key, k.Mods) {
						return true
					}
				}
				if k.Key == ui.KeyEscape && k.Mods == 0 {
					if strings.TrimSpace(txt) == "" {
						// 仅中断正在运行中的执行，避免 waiting 态等待用户回复或审批时误杀机器人。
						if exec := a.discActiveExec(d); exec != nil && exec.State == "running" {
							a.stopDiscActiveExec(roomKey, d, ds)
							return true
						}
					}
					return false
				}
				if k.Key == ui.KeyEnter && k.Mods == 0 {
					if ds.termPeekOpen || ds.ctxOpen || ds.lightbox.open {
						return false
					}
					question := a.sanitizeDiscComposerDraft(d)
					hasPayload := question == nil && (len(b.atts) > 0 || len(b.recalledAtts) > 0)
					// OnTextKey 在 IME 组合选词时不触发，中文选词按回车不会误发；Shift+Enter 放行换行。
					if !b.sending && (strings.TrimSpace(txt) != "" || hasPayload) {
						b.text = txt
						textSig.Set(txt)
						b.enterSendKey, b.enterSendText = roomKey, txt
						doSend()
						b.enterSendKey, b.enterSendText = "", ""
					}
					return true
				}
				return false
			})
			in.OnPaste(func(text string) bool {
				d := curDisc()
				if d == nil || a.sanitizeDiscComposerDraft(d) != nil {
					return false
				}
				if paths := matchCopiedClipboardFiles(text); len(paths) > 0 {
					if a.attachDiscDraftPaths(roomKey, ds, paths) {
						return true
					}
				}
				if text != "" {
					return false
				}
				png := chatClipboardReadImage()
				if len(png) == 0 {
					return false
				}
				a.pasteDiscImage(png)
				return true
			})

			// 5. 底部工具栏：左半无底色环境栏 + 228.5° 上下文表盘，右半飞书同步开关 + 圆形发送/停止按钮
			ui.Row().Key("disc-composer-footer").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				// 左半：附件 + 无底色 discBotEnvBar + 下轮生效提示 + 228.5° 上下文表盘
				ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4), style.Align(style.Center), style.Wrap(true)).Children(func() {
					type leftEnvKey struct {
						answering bool
						envHash   uint64
						theme     *ui.Theme
						locale    string
					}
					var lastLeftEnv leftEnvKey
					var hasLeftEnv bool
					ui.DynamicOn(func() leftEnvKey {
						a.sigs.track()
						a.sigs.discSig().Get()
						ds.compSig.Get()
						if discHoldSig != nil {
							discHoldSig.Get()
						}
						th := currentTheme(c)
						if hasLeftEnv && discHold != nil && discHold.active() && lastLeftEnv.theme == th {
							return lastLeftEnv
						}
						d := curDisc()
						if d == nil {
							lastLeftEnv = leftEnvKey{theme: th, locale: c.Locale()}
							hasLeftEnv = true
							return lastLeftEnv
						}
						if a.sanitizeDiscComposerDraft(d) != nil {
							lastLeftEnv = leftEnvKey{answering: true, theme: th, locale: c.Locale()}
							hasLeftEnv = true
							return lastLeftEnv
						}
						directBot := singleDirectBotMember(d, activeMembers(d))
						var role *store.Bot
						if directBot != nil && d.info.BotID != "" {
							role = a.findGlobalRole(d.info.BotID)
						}
						lastLeftEnv = leftEnvKey{
							envHash: a.discEnvBarHash(d, directBot, role),
							theme:   th,
							locale:  c.Locale(),
						}
						hasLeftEnv = true
						return lastLeftEnv
					}, func(k leftEnvKey) {
						if k.answering {
							return
						}
						d := curDisc()
						if d == nil {
							return
						}
						m := locales.In(k.locale)
						withMenuHold(discHold, func() {
							pressable(iconButtonSized(iconPaperclip, m.DiscAttach(), compactBox(), smallIcon())).Key("disc-attach-btn").KeepFocus().OnClick(func() {
								a.pickAttachments(m)
							})
							directBot := singleDirectBotMember(d, activeMembers(d))
							if directBot != nil && d.info.BotID != "" {
								role := a.findGlobalRole(d.info.BotID)
								a.discBotEnvBar(d, directBot, role)
								a.discBotPendingHint(d, directBot)
							}
						})
					})
					a.discContextControl(c, roomKey, d0, ds)
				})

				// 右半：飞书群聊同步开关 / 飞书任务提示 + 圆形 ↑ 发送与红方块 ■ 停止按钮
				ui.Row().Key("disc-composer-actions").Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					type larkCtrlKey struct {
						answering bool
						lark      bool
						chatType  string
						syncOn    bool
						theme     *ui.Theme
						locale    string
					}
					ui.DynamicOn(func() larkCtrlKey {
						a.sigs.discSig().Get()
						ds.compSig.Get()
						d := curDisc()
						k := larkCtrlKey{
							theme:  currentTheme(c),
							locale: c.Locale(),
						}
						if d == nil {
							return k
						}
						k.answering = a.sanitizeDiscComposerDraft(d) != nil
						k.lark = d.info.Lark
						k.chatType = d.info.LarkChatType
						k.syncOn = b.syncToLark
						return k
					}, func(k larkCtrlKey) {
						if k.answering || !k.lark {
							return
						}
						p := colors(k.theme)
						m := locales.In(k.locale)
						if k.chatType == "group" {
							syncLbl := m.DiscLarkSendLocal()
							syncTip := m.DiscLarkSendLocalTip()
							syncBg, syncFg := style.Transparent, style.Palette.TextMuted
							if k.syncOn {
								syncLbl = m.DiscLarkSendGroup()
								syncTip = m.DiscLarkSendGroupTip()
								syncBg, syncFg = soft(k.theme, p.sky), p.sky
							}
							syncBtn := ui.Row().Key("lark-sync-out-"+roomKey).Style(
								style.Gap(4), style.Height(compactBox()), style.Padding(0, 8), style.Radius(rRow),
								style.Align(style.Center), style.Background(syncBg),
								style.Hover(style.Background(p.wash)), hoverColorTransition, style.NoShrink(true),
							).Role(ui.RoleButton).Label(syncLbl).Tooltip(syncTip).KeepFocus()
							pressable(syncBtn)
							syncBtn.Children(func() {
								if k.syncOn {
									larkIcon(smallIcon()-2, syncLbl)
								} else {
									styledIcon(iconLock, fsSmall, syncFg)
								}
								smallText(syncLbl, syncFg, style.SingleLine(true))
							})
							syncBtn.OnClick(func() {
								b.syncToLark = !b.syncToLark
								b.saveDraft()
								ds.bumpComp()
								a.markDiscDirty()
							})
						}
						if k.chatType == "task" {
							ui.Row().Key("lark-task-hint-"+roomKey).Style(
								style.Gap(4), style.Height(compactBox()), style.Padding(0, 8), style.Radius(rRow),
								style.Align(style.Center), style.Background(p.wash), style.Shrink(1), style.MinWidth(0),
							).Tooltip(m.DiscLarkTaskLocalHint()).Children(func() {
								larkIcon(smallIcon()-2, m.BotsLarkTaskBadge())
								smallText(m.DiscLarkTaskLocalHint(), style.Palette.TextMuted, style.SingleLine(true), style.Shrink(1))
							})
						}
					})

					type actionBtnKey struct {
						answering    bool
						sending      bool
						stopping     bool
						working      bool
						shouldQueue  bool
						canWrite     bool
						hasInput     bool
						theme        *ui.Theme
						reduceMotion bool
						locale       string
					}
					ui.DynamicOn(func() actionBtnKey {
						a.sigs.discSig().Get()
						ds.compSig.Get()
						txt := textSig.Get()
						d := curDisc()
						question := a.sanitizeDiscComposerDraft(d)
						var directBot *discMember
						if d != nil {
							directBot = singleDirectBotMember(d, activeMembers(d))
						}
						activeExec := a.discActiveExec(d)
						working := question == nil && activeExec != nil
						hasInput := strings.TrimSpace(txt) != "" || (question == nil && (len(b.atts) > 0 || len(b.recalledAtts) > 0))
						return actionBtnKey{
							answering:    question != nil,
							sending:      b.sending,
							stopping:     ds.stopping,
							working:      working,
							shouldQueue:  question == nil && a.discShouldEnqueue(d, directBot),
							canWrite:     d != nil && d.writable(),
							hasInput:     hasInput,
							theme:        currentTheme(c),
							reduceMotion: reduceMotion(c),
							locale:       clockLocale(c.Locale(), c.Region().Get().HourCycle),
						}
					}, func(k actionBtnKey) {
						m := locales.In(k.locale)
						submitLabel := m.ChatComposerSend()
						switch {
						case k.answering:
							submitLabel = m.TasksReplyButton()
						case k.shouldQueue:
							submitLabel = m.ChatComposerEnqueue()
						}
						stopTip := m.ChatComposerStop()
						if k.stopping {
							stopTip = m.ChatStopping()
						}
						chatCircleActionButtons(chatCircleActionButtonsConfig{
							KeyPrefix:    "disc",
							Working:      k.working,
							Stopping:     k.stopping,
							Sending:      k.sending,
							CanWrite:     k.canWrite,
							HasInput:     k.hasInput,
							SubmitLabel:  submitLabel,
							StopLabel:    m.ChatComposerStop(),
							StopTip:      stopTip,
							Theme:        k.theme,
							ReduceMotion: k.reduceMotion,
							Msg:          &m,
							OnStop: func() {
								a.stopDiscActiveExec(roomKey, curDisc(), ds)
							},
							OnSubmit: doSend,
						})
					})
				})
			})
		})

		// 斜杠命令浮层：ui.AttachTo 直接锚定在输入卡正上方
		a.discSlashFloatingOverlay(c, card, roomKey, d0, ds)

		// 原地同步外部文本清空、切换草稿与聚焦请求，避免为了一次聚焦或文本更新销毁重建 TextArea。
		ui.Watch(a.sigs.discSig().Get, func(_, _ uint64) {
			if b.sel != roomKey || in == nil {
				return
			}
			if b.enterSendKey != "" {
				if b.enterSendKey == roomKey {
					b.text = b.enterSendText
					b.enterSendKey, b.enterSendText = "", ""
					doSend()
				} else {
					b.enterSendKey, b.enterSendText = "", ""
				}
			}
			if b.focusInput == roomKey {
				b.focusInput = ""
				b.inputFocusedKey = roomKey
				setTextAreaTextAtEnd(in, textSig, b.text, true)
			} else if textSig.Peek() != b.text && !in.Composing() {
				textSig.Set(b.text)
			}
		})
	})
}

// discComposerInactive 渲染分屏中非焦点会话格的只读输入区：仅展示该会话自己保存在 drafts[d.key] 中的草稿，
// 点击任意区域将焦点切到该会话，彻底隔离双会话输入态；内部通过局部 DynamicOn 实时刷新后台发送清理与召回变化。
func (a *app) discComposerInactive(d0 *discDetail) {
	if d0 == nil {
		return
	}
	c := ui.Current()
	roomKey := d0.key
	ds := a.discDockFor(roomKey)
	type inactiveKey struct {
		text     string
		attCount int
		botName  string
		theme    *ui.Theme
		locale   string
	}
	chatCenteredColumn(a.transcriptWidth(), func() {
		card := ui.Column().Key("disc-composer-inactive-"+roomKey).Style(style.Width(style.Fill), style.Padding(8, 12, 6, 12), style.Gap(6)).Role(ui.RoleButton)
		chatComposerCardSurface(card)
		card.Children(func() {
			ui.DynamicOn(func() inactiveKey {
				a.sigs.discSig().Get()
				ds.compSig.Get()
				d := a.discDetailFor(roomKey)
				if d == nil {
					d = d0
				}
				dr := a.disc.drafts[roomKey]
				botName := ""
				if directBot := singleDirectBotMember(d, activeMembers(d)); directBot != nil {
					botName = directBot.Name
				}
				return inactiveKey{
					text:     dr.text,
					attCount: len(dr.atts) + len(dr.recalledAtts),
					botName:  botName,
					theme:    currentTheme(c),
					locale:   c.Locale(),
				}
			}, func(k inactiveKey) {
				m := locales.In(k.locale)
				preview, fg := k.text, style.Palette.Text
				if strings.TrimSpace(preview) == "" {
					if k.attCount > 0 {
						preview = m.ChatQueueAttachmentsCount(k.attCount)
					} else if k.botName != "" {
						preview = m.DiscPlaceholderTo(k.botName)
					} else {
						preview = m.DiscPlaceholder()
					}
					fg = style.Palette.TextMuted
				}
				ui.Box().Style(style.MinHeight(sz(28))).Children(func() {
					bodyText(preview, style.TextColor(fg), style.MaxLines(3))
				})
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					if strings.TrimSpace(k.text) != "" && k.attCount > 0 {
						mutedText(m.ChatQueueAttachmentsCount(k.attCount), style.SingleLine(true))
					}
					ui.Spacer()
					chatCircleActionButtons(chatCircleActionButtonsConfig{
						KeyPrefix: "disc-inactive",
						CanWrite:  false,
						HasInput:  false,
						Theme:     k.theme,
						Msg:       &m,
					})
				})
			})
		})
		card.OnClick(func() { a.openDiscTab(roomKey); a.markDirty() })
	})
}

// singleDirectBotMember 返回 1:1 机器人直聊、飞书会话或单成员会话中默认直达的活跃机器人成员。
func singleDirectBotMember(d *discDetail, members []discMember) *discMember {
	if d == nil || len(members) == 0 {
		return nil
	}
	if d.info.BotID != "" {
		for i := range members {
			if members[i].BotID == d.info.BotID {
				return &members[i]
			}
		}
		return &members[0]
	}
	if len(members) == 1 || d.info.Lark {
		return &members[0]
	}
	return nil
}

func (a *app) sendDiscMessage(key string, params map[string]any) {
	a = a.windowOwner()
	q := a.discussionRequest()
	ds := a.disc.dockStates[key]
	if ds != nil {
		ds.dismissCompletedTodo(a)
		ds.dismissEndedBGTasks(a)
		ds.composerErr = ""
		ds.bumpComp()
	}
	request := a.disc.beginSend("", params["body"].(string), false)
	params["clientId"] = request.clientID
	go func() {
		var r struct{ Message discMessage }
		err := q.call("discussion.post", params, &r, 30*time.Second)
		a.update(func() {
			b := &a.disc
			b.finishSend(key, request, err == nil && q.current())
			if err != nil && ds != nil {
				ds.composerErr = errtext.Text(err)
			}
			if err == nil && q.current() && a.activeDiscKey() == key {
				b.stickBottom()
				a.markDiscRead(key, r.Message.Seq)
			}
			if ds != nil {
				ds.bumpComp()
			}
		})
		q.refresh()
	}()
}

// insertDiscSnippet 将提示词片段填入当前机器人对话输入框并聚焦，清空旧失败 clientId 防去重吞消息。
func (a *app) insertDiscSnippet(key, text string) {
	a = a.windowOwner()
	b := &a.disc
	if b.sel != key {
		return
	}
	if strings.TrimSpace(b.text) == "" {
		b.text = text
	} else {
		b.text = strings.TrimRight(b.text, "\n") + "\n" + text
	}
	b.clientID = ""
	b.focusInput = key
	if ds := b.dockStates[key]; ds != nil {
		setTextAreaTextAtEnd(ds.inputEl, ds.textSig, b.text, true)
		ds.bumpComp()
	}
	b.saveDraft()
	a.markDiscDirty()
}

// sendDiscSnippetDirect 向机器人对话直发纯文本片段：不走 beginSend/finishSend，绝不清空用户未发草稿或删除草稿附件。
func (a *app) sendDiscSnippetDirect(d *discDetail, text string) {
	a = a.windowOwner()
	b := &a.disc
	if d == nil || !d.writable() || b.sel != d.key || b.sending {
		return
	}
	clean := strings.TrimSpace(text)
	if clean == "" {
		return
	}
	members := activeMembers(d)
	question := a.sanitizeDiscComposerDraft(d)
	if question != nil {
		b.sending = true
		// typed=false 确保回答问题时不动用户输入框里未发出的草稿
		a.sendDiscAnswer(question.Question, clean, false)
		a.markDiscDirty()
		return
	}
	// /new 为机器人直聊重置指令，避免片段直发误重置会话，降级为填入输入框供用户确认
	if clean == "/new" && (d.info.BotID != "" || d.info.Lark) {
		a.insertDiscSnippet(d.key, clean)
		return
	}
	directBot := singleDirectBotMember(d, members)
	targetID := ""
	if directBot != nil {
		targetID = directBot.ID
	}
	clientID := fmt.Sprintf("sn_%x", time.Now().UnixNano())
	params := map[string]any{
		"discussion": d.key,
		"body":       clean,
		"target":     targetID,
		"clientId":   clientID,
	}
	if d.info.Lark && d.info.LarkChatType == "group" && b.syncToLark {
		params["syncToLark"] = true
	}
	key := d.key
	q := a.discussionRequest()
	ds := b.dockStates[key]
	if ds != nil {
		ds.dismissCompletedTodo(a)
		ds.dismissEndedBGTasks(a)
	}
	useQueue := a.discShouldEnqueue(d, directBot)
	b.sending = true
	if ds != nil {
		ds.bumpComp()
	}
	a.markDiscDirty()
	go func() {
		if useQueue {
			var qres discQueueSnapshotResp
			ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
			err := q.invoke(ctx, "discussion.queue.enqueue", params, &qres)
			cancel()
			if err == nil {
				a.update(func() {
					b.sending = false
					if q.current() {
						a.applyDiscQueueSnapshot(key, qres.QueuedDrafts, qres.QueuePaused, qres.QueuePauseReason, qres.QueuePauseError)
					}
					if ds != nil {
						ds.bumpComp()
					}
					a.markDiscDirty()
				})
				q.refresh()
				return
			}
			if !isRPCMethodNotFound(err) {
				a.update(func() {
					b.sending = false
					a.err = errtext.Text(err)
					if ds != nil {
						ds.composerErr = errtext.Text(err)
						ds.bumpComp()
					}
					a.markDiscDirty()
				})
				return
			}
		}
		var r struct{ Message discMessage }
		err := q.call("discussion.post", params, &r, 30*time.Second)
		a.update(func() {
			b.sending = false
			if err == nil && q.current() && a.activeDiscKey() == key {
				b.stickBottom()
				a.markDiscRead(key, r.Message.Seq)
			}
			if ds != nil {
				ds.bumpComp()
			}
			a.markDiscDirty()
		})
		q.refresh()
	}()
}

// sendDiscAnswer 在界面线程捕获来源草稿；点选项回答不动输入框里的正文。
func (a *app) sendDiscAnswer(question, text string, typed bool) {
	a = a.windowOwner()
	q := a.discussionRequest()
	key := a.disc.sel
	request := a.disc.beginSend(question, text, typed)
	go func() {
		var r discMessage
		err := q.call("discussion.answer", map[string]any{"question": question, "body": text, "clientId": request.clientID}, &r, 10*time.Second)
		a.update(func() {
			b := &a.disc
			b.finishSend(key, request, err == nil && q.current())
			if err == nil && q.current() && a.activeDiscKey() == key {
				b.stickBottom()
				if r.Seq > 0 {
					a.markDiscRead(key, r.Seq)
				}
			}
		})
		q.refresh()
	}()
}

// pickAttachments 选本机文件当附件；常驻进程发送时复制一份快照。
func (a *app) pickAttachments(m locales.Messages) {
	a = a.windowOwner()
	key := a.disc.sel
	a.inDialog(func() []string {
		paths, err := openDialog(mygo.OpenDialogOptions{Parent: a.win, Title: m.DiscAttachTitle(), ButtonLabel: m.DiscAttach(), Multiple: true})
		if err != nil {
			return nil
		}
		return paths
	}, func(paths []string) {
		var addedImgs []string
		a.disc.editDraft(key, func(d *discDraft) {
			for _, p := range paths {
				if slices.Contains(d.atts, p) {
					continue
				}
				if len(d.atts)+len(d.recalledAtts) >= discMaxDraftAttachments {
					a.err = m.DiscTooManyAttachments(discMaxDraftAttachments)
					if ds := a.disc.dockStates[key]; ds != nil {
						ds.composerErr = a.err
					}
					break
				}
				d.atts = append(d.atts, p)
				if isImagePath(p) {
					addedImgs = append(addedImgs, p)
				}
			}
		})
		if ds := a.disc.dockStates[key]; ds != nil {
			for _, p := range addedImgs {
				a.ensureDiscDraftThumb(key, ds, p)
			}
			ds.bumpComp()
		}
	})
}

// openDialog、saveDialog 是系统的文件对话框（测试里换掉）。
var (
	openDialog = mygo.Dialog.Open
	saveDialog = mygo.Dialog.Save
)

// inDialog 在协程里开系统文件对话框，选完由 done 在界面线程里处理：在 build 里同步调的话，等对话框时
// 主线程转着嵌套的事件循环，和添加项目、重新指定目录一样放到协程里。已经开着一个时不再开。
func (a *app) inDialog(show func() []string, done func([]string)) {
	if a.dialogOpen {
		return
	}
	a.dialogOpen = true
	go func() {
		got := show()
		a.update(func() {
			a.dialogOpen = false
			done(got)
		})
	}()
}

// pastePrefix 是粘贴图片写的临时文件名开头：发出去、从草稿里去掉时删掉。
const pastePrefix = "posse-disc-paste-"

func removePasted(paths []string) {
	for _, p := range paths {
		if filepath.Dir(p) == filepath.Clean(os.TempDir()) && strings.HasPrefix(filepath.Base(p), pastePrefix) {
			os.Remove(p)
		}
	}
}

func (a *app) pasteDiscImage(png []byte) {
	a = a.windowOwner()
	key := a.disc.sel
	go func() {
		path := filepath.Join(os.TempDir(), fmt.Sprintf("%s%d.png", pastePrefix, time.Now().UnixNano()))
		if err := os.WriteFile(path, png, 0o600); err != nil {
			a.updateScoped(nil, func() {
				msg := appL().AppPasteImageError(errtext.Text(err))
				a.err = msg
				if ds := a.disc.dockStates[key]; ds != nil {
					ds.composerErr = msg
					ds.bumpComp()
				}
			})
			return
		}
		chatThumbSem <- struct{}{}
		bm := decodeChatAttachmentThumbBytes(png)
		<-chatThumbSem
		a.updateScoped(nil, func() {
			dropped := false
			a.disc.editDraft(key, func(d *discDraft) {
				if len(d.atts)+len(d.recalledAtts) >= discMaxDraftAttachments {
					dropped = true
					return
				}
				d.atts = append(d.atts, path)
			})
			if dropped {
				os.Remove(path)
				msg := appL().DiscTooManyAttachments(discMaxDraftAttachments)
				a.err = msg
				if ds := a.disc.dockStates[key]; ds != nil {
					ds.composerErr = msg
					ds.bumpComp()
				}
				return
			}
			if a.disc.sel == key {
				a.disc.saveDraft()
			}
			if ds := a.disc.dockStates[key]; ds != nil {
				if bm != nil {
					if ds.draftThumbs == nil {
						ds.draftThumbs = map[string]*ui.Bitmap{}
					}
					ds.draftThumbs[path] = bm
				}
				ds.bumpComp()
			}
		})
	}()
}

// loadPage 取一页消息并按 mode 放进窗口：older 插到前面，newer 接到后面，
// around 整段换成以目标为中心的一页（定位远处的搜索结果、引用、关键消息）。读进来的总数受 discWindow 限制。
func (a *app) loadPage(key, mode string, params map[string]any, jump string) {
	a.loadPageWithMode(key, mode, params, jump, true)
}

func (a *app) syncDiscOlderFlag() {
	b := &a.disc
	b.older = b.d != nil && b.d.pagingBusy()
}

func (a *app) loadPageWithMode(key, mode string, params map[string]any, jump string, manual bool) {
	a = a.windowOwner()
	q := a.discussionRequest()
	b := &a.disc
	d0 := a.discDetailFor(key)
	if d0 == nil || d0.pagingBusy() {
		return
	}
	switch mode {
	case "older":
		if !manual && !d0.olderRetryAt.IsZero() && time.Now().Before(d0.olderRetryAt) {
			return
		}
		if manual {
			d0.olderRetryAt = time.Time{}
		}
		d0.loadingOlder = true
		d0.olderErr = ""
	case "newer":
		if !manual && !d0.newerRetryAt.IsZero() && time.Now().Before(d0.newerRetryAt) {
			return
		}
		if manual {
			d0.newerRetryAt = time.Time{}
		}
		d0.loadingNewer = true
		d0.newerErr = ""
	default:
		d0.loadingAround = true
	}
	a.syncDiscOlderFlag()
	params["discussion"], params["limit"] = key, discPage
	go func() {
		var v discView
		err := q.call("discussion.show", params, &v, 10*time.Second)
		// 在后台 goroutine 预解析新页 Markdown（goldmark 与词法器均无共享可变状态），
		// 仅通过主线程回调写入 d.md/d.mdBody，消除翻页行首入视口时的同步解析尖刺。
		type preParsedMD struct {
			body      string
			blocks    []mdBlock
			hasChunks bool
			chunks    []discMDChunk
		}
		var preMD map[string]preParsedMD
		if err == nil && len(v.Messages) > 0 {
			preMD = make(map[string]preParsedMD, len(v.Messages))
			for _, msg := range v.Messages {
				raw := ""
				canChunk := false
				if msg.Card != nil {
					raw = strings.TrimSpace(msg.Card.Body)
				} else if msg.Kind == "reply" || msg.Kind == "delegate" {
					raw = strings.TrimSpace(msg.Body)
					canChunk = true
				}
				if raw != "" {
					blocks := parseMarkdown(raw)
					pm := preParsedMD{body: raw, blocks: blocks}
					if canChunk {
						pm.hasChunks = true
						pm.chunks = splitMDBlocks(blocks)
					}
					preMD[msg.ID] = pm
				}
			}
		}
		a.update(func() {
			switch mode {
			case "older":
				d0.loadingOlder = false
			case "newer":
				d0.loadingNewer = false
			default:
				d0.loadingAround = false
			}
			a.syncDiscOlderFlag()
			d := a.discDetailFor(key)
			// 这期间整页换过了（跳到最新、换了讨论、重新打开）：这一页是按旧窗口取的，丢掉
			if !q.current() || q.gen != a.discGen() || d == nil || d != d0 {
				return
			}
			if err != nil {
				switch mode {
				case "older":
					d.olderErr = errtext.Text(err)
					d.olderRetryAt = time.Now().Add(chatOlderFailBackoff)
				case "newer":
					d.newerErr = errtext.Text(err)
					d.newerRetryAt = time.Now().Add(chatOlderFailBackoff)
				default:
					a.err = errtext.Text(err)
				}
				return
			}
			switch mode {
			case "older":
				d.olderErr = ""
				d.olderRetryAt = time.Time{}
			case "newer":
				d.newerErr = ""
				d.newerRetryAt = time.Time{}
			default:
				d.olderErr, d.newerErr = "", ""
				d.olderRetryAt, d.newerRetryAt = time.Time{}, time.Time{}
			}
			for _, x := range v.Executions {
				d.execs[x.ID] = x
			}
			if v.Live != nil {
				d.live = v.Live
				d.progress = v.Progress
				d.perms = v.Permissions
				d.resolvedPerms = v.ResolvedPermissions
			}
			if len(preMD) > 0 {
				if d.md == nil {
					d.md = map[string][]mdBlock{}
				}
				if d.mdBody == nil {
					d.mdBody = map[string]string{}
				}
				if d.mdChunks == nil {
					d.mdChunks = map[string][]discMDChunk{}
				}
				for id, pm := range preMD {
					// older/newer 边界消息若已在当前窗口内（可能刚收到更新的流式正文），跳过写回以免旧快照倒退覆盖。
					if (mode == "older" || mode == "newer") && d.msg(id) != nil {
						continue
					}
					if d.mdBody[id] != pm.body {
						d.md[id] = pm.blocks
						d.mdBody[id] = pm.body
						if pm.hasChunks {
							d.mdChunks[id] = pm.chunks
						} else {
							delete(d.mdChunks, id)
						}
					}
				}
			}
			d.holdPlace()
			switch mode {
			case "older":
				var add []discMessage
				for _, m := range v.Messages {
					if d.msg(m.ID) == nil {
						add = append(add, m)
					}
				}
				top := ""
				if len(d.msgs) > 0 {
					top = d.msgs[0].ID
				}
				d.msgs, d.more = append(add, d.msgs...), v.More
				d.trim(false)
				// 自动滚动预加载完全依赖 ui.List 原生 v.sync() 按真实首行 anchorKey 零跳动平移；
				// 手动点击顶部「加载更早的消息」时通过房间私有的 pendingManualOlderReveal 温和揭示上一行，
				// 不写全局 b.reveal，防止筛选态滞留脏跳转或误展开折叠旁听/静默组。
				if manual && jump == "" && len(add) > 0 && top != "" {
					if b.d == d {
						b.revealed = top
					}
					d.pendingManualOlderReveal = top
				}
			case "newer":
				if v.Discussion.Key != "" {
					d.info = v.Discussion
				}
				for _, m := range v.Messages {
					if d.msg(m.ID) == nil {
						d.msgs = append(d.msgs, m)
					}
				}
				d.moreAfter = v.MoreAfter
				d.trim(true)
			case "around":
				if v.Discussion.Key != "" {
					d.info = v.Discussion
				}
				d.msgs, d.more, d.moreAfter = v.Messages, v.More, v.MoreAfter
				d.listEl, d.listReady, d.scroll = nil, false, nil
				d.listEpoch++
				d.trim(true)
			}
			if jump != "" {
				if d.msg(jump) != nil {
					b.reveal, b.flash, b.flashAt = jump, jump, time.Now()
					b.revealSeq++
				} else {
					a.err = appL().DiscMessageGone()
				}
			}
		})
	}()
}

// loadOlder 手动点击往前取一页（支持分屏非焦点讨论室独立翻页）。
func (a *app) loadOlder(key string) {
	if d := a.discDetailFor(key); d != nil && len(d.msgs) > 0 {
		a.loadPageWithMode(key, "older", map[string]any{"before": d.msgs[0].Seq}, "", true)
	}
}

// loadOlderAuto 向上滚动逼近顶部时自动预加载前一页（受失败退避保护、不调 ScrollTo 掐断惯性）。
func (a *app) loadOlderAuto(key string) {
	if d := a.discDetailFor(key); d != nil && len(d.msgs) > 0 {
		a.loadPageWithMode(key, "older", map[string]any{"before": d.msgs[0].Seq}, "", false)
	}
}

// loadNewer 手动点击往后取一页（看着更早的一段时）。
func (a *app) loadNewer(key string) {
	if d := a.discDetailFor(key); d != nil && len(d.msgs) > 0 {
		a.loadPageWithMode(key, "newer", map[string]any{"after": d.msgs[len(d.msgs)-1].Seq}, "", true)
	}
}

// loadNewerAuto 向下滚动逼近历史窗口末尾时自动接续更新的一页。
func (a *app) loadNewerAuto(key string) {
	if d := a.discDetailFor(key); d != nil && len(d.msgs) > 0 {
		a.loadPageWithMode(key, "newer", map[string]any{"after": d.msgs[len(d.msgs)-1].Seq}, "", false)
	}
}

// jumpLatest 回到最新的一段：下一次轮询取全量。
func (a *app) jumpLatest() {
	b := &a.disc
	if b.d == nil {
		return
	}
	a.setWantedDisc(b.d.key, 0)
	b.stickBottom()
	a.pollForce.Store(true)
	if !a.refreshQueued.Swap(true) {
		go a.discussionRequest().refresh()
	}
	a.markDiscDirty()
}

// discJump 定位到一条消息：读进来的窗口里有就滚过去；没有时取以它为中心的一页（不管多远）。
// seq 为 0（引用里还没读进来的原文）时按消息 ID 定位。
func (a *app) discJump(d *discDetail, id string, seq int64) {
	b := &a.disc
	d.holdPlace()
	if d.msg(id) != nil {
		b.reveal, b.flash, b.flashAt = id, id, time.Now()
		b.revealSeq++
		a.markDiscDirty()
		return
	}
	params := map[string]any{"message": id}
	if seq > 0 {
		params = map[string]any{"around": seq}
	}
	a.loadPage(d.key, "around", params, id)
	a.markDiscDirty()
}

func (a *app) discArchive(key string, archived bool) {
	go a.discussionRequest().discCall("discussion.archive", map[string]any{"discussion": key, "archived": archived})
}

// askArchive 先列出挡着归档的请求；没有就确认后归档。
func (a *app) askArchive(m locales.Messages, d *discDetail) {
	var busy []string
	for _, x := range d.execs {
		switch x.State {
		case "queued", "held", "blocked", "starting", "running", "waiting":
			name := x.Member
			if mem := d.member(x.Member); mem != nil {
				name = mem.Name
			}
			text, _ := execStatus(m, x)
			busy = append(busy, name+" · "+text)
		}
	}
	if len(busy) > 0 {
		slices.Sort(busy)
		a.confirm(m.DiscArchiveBlocked(), m.DiscArchiveBlockedBody(strings.Join(busy, "\n")), m.CommonOk(), func() {})
		a.markDirty()
		return
	}
	q := a.discussionRequest()
	a.confirm(m.DiscArchiveConfirm(d.info.Title), m.DiscArchiveBody(), m.DiscArchive(), func() {
		q.discCall("discussion.archive", map[string]any{"discussion": d.key, "archived": true})
	})
	a.markDirty()
}

// askArchiveSummary 是列表右键归档入口：有详情缓存时走带阻塞明细的 askArchive，否则确认后归档（服务端仍做事务校验）。
func (a *app) askArchiveSummary(m locales.Messages, s discSummary) {
	if d := a.discDetailFor(s.Key); d != nil {
		a.askArchive(m, d)
		return
	}
	q := a.discussionRequest()
	a.confirm(m.DiscArchiveConfirm(s.Title), m.DiscArchiveBody(), m.DiscArchive(), func() {
		q.discCall("discussion.archive", map[string]any{"discussion": s.Key, "archived": true})
	})
	a.markDirty()
}

// askRestartDiscSession 原地重启讨论的本机会话（清空原生上下文、不归档讨论）。
// 空闲时直接执行，有在途或排队请求时二次确认后强制中止并重启。
func (a *app) askRestartDiscSession(m locales.Messages, key string, hasActive bool) {
	if a.disc.restarting[key] {
		return
	}
	if d := a.discDetailFor(key); d != nil {
		for _, x := range d.execs {
			switch x.State {
			case "queued", "held", "blocked", "starting", "running", "waiting":
				hasActive = true
			}
		}
	}
	q := a.discussionRequest()
	if hasActive {
		a.confirm(m.DiscRestartSessionActiveConfirmTitle(), m.DiscRestartSessionActiveConfirmBody(), m.DiscRestartSession(), func() {
			q.startRestartDiscSession(key, true)
		})
		a.markDirty()
		return
	}
	if a.disc.restarting == nil {
		a.disc.restarting = map[string]bool{}
	}
	a.disc.restarting[key] = true
	go q.restartDiscSession(key, false)
}

func (q discussionRequest) startRestartDiscSession(key string, force bool) {
	// a.confirm 回调运行在后台协程，回到 UI 线程原子检查并标记去重后再发起 RPC。
	q.app.update(func() {
		if q.app.disc.restarting[key] {
			return
		}
		if q.app.disc.restarting == nil {
			q.app.disc.restarting = map[string]bool{}
		}
		q.app.disc.restarting[key] = true
		go q.restartDiscSession(key, force)
	})
}

func (q discussionRequest) restartDiscSession(key string, force bool) {
	ctx, cancel := context.WithTimeout(q.app.windowContext(), 10*time.Second)
	defer cancel()
	err := q.invoke(ctx, "discussion.restart_session", map[string]any{
		"discussion": key,
		"force":      force,
	}, nil)
	if err != nil {
		if !force && strings.Contains(err.Error(), store.ErrBusyMember.Error()) {
			q.app.update(func() {
				delete(q.app.disc.restarting, key)
				m := appL()
				q.app.confirm(m.DiscRestartSessionActiveConfirmTitle(), m.DiscRestartSessionActiveConfirmBody(), m.DiscRestartSession(), func() {
					q.startRestartDiscSession(key, true)
				})
			})
			return
		}
		q.app.update(func() {
			delete(q.app.disc.restarting, key)
			q.app.err = errtext.Text(err)
		})
		return
	}
	q.app.update(func() {
		delete(q.app.disc.restarting, key)
		q.app.err = ""
		q.app.toasts = append(q.app.toasts, ui.Toast{Title: appL().DiscRestartSessionDone(), Type: "success"})
		q.app.wakePoll()
	})
	q.refresh()
}

// askCleanAttachments 列出已归档讨论的附件和占的空间，确认后移到废纸篓；消息和附件信息留着。
func (q discussionRequest) askCleanAttachments(m locales.Messages, key string) {
	a := q.app
	var r struct {
		Dir   string
		Items []struct {
			discAttachment
			Abs    string
			Exists bool
		}
	}
	if q.call("discussion.attachments", map[string]any{"discussion": key}, &r, 10*time.Second) != nil {
		return
	}
	// 每个附件在自己的 <附件 ID>/ 目录里：整个目录移走，不留空目录；目录名对不上时只移文件
	var files, targets []string
	var total int64
	for _, it := range r.Items {
		if it.Exists {
			files = append(files, it.Abs)
			total += it.Size
			target := it.Abs
			if dir := filepath.Dir(it.Abs); filepath.Base(dir) == it.ID && it.ID != "" {
				target = dir
			}
			targets = append(targets, target)
		}
	}
	q.update(func() {
		if len(files) == 0 {
			a.confirm(m.DiscCleanNothing(), "", m.CommonOk(), func() {})
			return
		}
		var names []string
		for _, f := range files[:min(len(files), 8)] {
			names = append(names, filepath.Base(f))
		}
		if len(files) > 8 {
			names = append(names, m.DiscAndMore(len(files)-8))
		}
		a.confirm(m.DiscCleanConfirm(len(files), humanSize(total)), m.DiscCleanBody(strings.Join(names, "\n")), m.CommonMoveToTrash(), func() {
			if !q.current() {
				return
			}
			var failed error
			trash := a.trashItem
			if trash == nil {
				trash = mygo.Shell.TrashItem
			}
			for _, f := range targets {
				if err := trash(f); err != nil {
					failed = err
				}
			}
			// attachments/ 空了也移走（只在里面什么都不剩时）
			if failed == nil && len(targets) > 0 && targets[0] != files[0] {
				dir := filepath.Dir(targets[0])
				if ents, err := os.ReadDir(dir); err == nil && len(ents) == 0 && filepath.Base(dir) == "attachments" {
					if err := trash(dir); err != nil {
						failed = err
					}
				}
			}
			if failed != nil {
				q.update(func() { a.err = m.TrashMoveError(errtext.Text(failed)) })
			}
			q.update(func() {
				if det := a.discDetailFor(key); det != nil {
					clear(det.statCache)
				}
			})
			q.refresh()
		})
	})
}

// --- 右边一栏：详情、成员、关键消息，或搜索结果

func (a *app) discPanel(d *discDetail, compact bool) {
	m := L()
	b := &a.disc
	ui.Row().Style(style.Padding(8, 12, 4, 12), style.Gap(8), style.NoShrink(true)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() { a.discSearchField(d.key) })
		if compact {
			iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).OnClick(func() { a.setDiscPanel(false) })
		}
	})
	if b.hits != nil {
		a.discSearchResults(d, compact)
		return
	}
	archived := !d.writable()
	members := activeMembers(d)
	ui.ScrollView().TrackScroll(a.scrollSlot("disc-panel", d.key)).Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Padding(12, 12, cardPad, 12), style.Gap(16)).Children(func() {
			a.discBotInspector(d, members, archived, compact)
		})
	})
}

func sessionStatusText(m locales.Messages, status string) string {
	switch status {
	case agent.StatusWorking:
		return m.CommonInProgress()
	case agent.StatusWaiting:
		return m.TermPending()
	case agent.StatusStarting:
		return m.DiscExecStarting()
	}
	return ""
}

func (a *app) discSearchField(key string) {
	b, m := &a.disc, L()
	runSearch := func() {
		q := strings.TrimSpace(b.search)
		if q != b.searchQ {
			b.searchQ, b.hits = "", nil
		}
		if q == "" {
			b.uiRev++
			a.markDiscDirty()
			return
		}
		b.searchQ = q
		b.searchSeq++
		seq := b.searchSeq
		r := a.discussionRequest()
		go func() {
			var hits []discMessage
			if r.call("discussion.search", map[string]any{"discussion": key, "query": q}, &hits, 10*time.Second) == nil {
				r.update(func() {
					if b.sel == key && b.searchSeq == seq && b.searchQ == q {
						b.hits = hits
					}
				})
			}
		}()
		b.uiRev++
		a.markDiscDirty()
	}
	in := searchField(&b.search, m.DiscSearchPlaceholder(), func() {
		iconButtonSized(iconSearch, m.DiscSearch(), compactBox(), smallIcon()).OnClick(runSearch)
	}, func() {
		b.searchQ, b.hits = "", nil
		b.uiRev++
		a.markDiscDirty()
	})
	in.OnChange(func() {
		if strings.TrimSpace(b.search) != b.searchQ && b.hits != nil {
			b.searchQ, b.hits = "", nil
			b.uiRev++
			a.markDiscDirty()
		}
	})
	in.OnSubmit(runSearch)
	in.Element.OnShortcut(0, ui.KeyEscape, func() {
		if b.search != "" {
			b.search = ""
			b.searchQ, b.hits = "", nil
			b.uiRev++
			a.markDiscDirty()
		}
	})
}

func (a *app) discSearchResults(d *discDetail, compact bool) {
	_, p := curPalette()
	b, m := &a.disc, L()
	ui.ScrollView().TrackScroll(a.scrollSlot("disc-search", d.key+":"+b.searchQ)).Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Padding(8, 12), style.Gap(2)).Children(func() {
			if len(b.hits) == 0 {
				mutedText(m.DiscNoMatches(), style.Padding(8, 8))
			}
			for _, hit := range b.hits {
				hit := hit
				row := ui.Column().Key("hit-"+hit.ID).Style(
					style.Gap(2), style.Padding(6, 8), style.Radius(rRow),
					style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
				).Role(ui.RoleButton)
				row.Children(func() {
					who := m.DiscYou()
					if hit.AuthorName != "" {
						who = hit.AuthorName
					}
					ui.Row().Style(style.Gap(6)).Children(func() {
						ui.Text(who).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)))
						mutedText(m.AppDateTime(hit.CreatedAt.Local()), style.FontFeatures("tnum"))
					})
					mutedText(snippet(hit.Body, b.searchQ), style.MaxLines(3), style.LineHeight(1.4))
				})
				row.OnClick(func() {
					if compact {
						b.panel = false
					}
					a.discJump(d, hit.ID, hit.Seq)
				})
			}
		})
	})
}

// snippet 取命中处前后的一段，长消息里也看得到匹配的位置。
func snippet(body, q string) string {
	flat := strings.Join(strings.Fields(body), " ")
	i := strings.Index(strings.ToLower(flat), strings.ToLower(strings.TrimSpace(q)))
	if i < 0 {
		return flat
	}
	start := max(0, i-40)
	for start > 0 && !utf8RuneStart(flat[start]) {
		start--
	}
	prefix := ""
	if start > 0 {
		prefix = "…"
	}
	return prefix + flat[start:]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// --- 对话框

func (a *app) editDiscussionDialog() {
	b := &a.disc
	f := &b.edit
	openSig := a.dialogOpenSig(&f.open)
	ui.Dialog(openSig, func(_ ui.Element) {
		needFocus := true
		a.reactive(func() {
			if !f.open || b.d == nil {
				return
			}
			m := L()
			d := b.d
			titleSig := ptrSignal(&f.title, nil)
			ui.Column().Style(style.Width(460), style.Gap(12)).Children(func() {
				titleText(m.DiscEditTitle(), fsTitle)
				titleIn := fieldInputSig(titleSig, m.DiscTitlePlaceholder()).Key("disc-edit-title")
				if needFocus {
					needFocus = false
					titleIn.AutoFocus()
				}
				ready := func() bool { return strings.TrimSpace(titleSig.Get()) != "" }
				closeDialog := func() { f.open = false; openSig.Set(false); a.markDirty() }
				dialogFooter(m.CommonCancel(), closeDialog, func() {
					pressable(accentButton(m.CommonSave()).Disabled(func() bool { return !ready() })).OnClick(func() {
						if !ready() {
							return
						}
						f.open = false
						openSig.Set(false)
						params := map[string]any{
							"discussion":  d.key,
							"title":       strings.TrimSpace(f.title),
							"description": d.info.Description,
						}
						if d.info.WorkspaceID != "" {
							params["workspace"] = d.info.WorkspaceID
						}
						go a.discussionRequest().discCall("discussion.update", params)
						a.markDirty()
					})
				})
			})
		})
	})
}
