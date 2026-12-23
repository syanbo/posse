package app

// 讨论页（docs/features/discussions.md）：左边是讨论列表，中间是消息和输入区，右边可收起的一栏是详情、成员和关键消息。
// 数据都在常驻进程；窗口只轮询列表的变更序号，打开的讨论按版本取增量，历史分页往前取，不一次读进全部消息。

import (
	"cmp"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
	"unsafe"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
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
	Mirror, Shared                                                                                   bool
	Joined                                                                                           string // 加入的讨论：pending、active、rejected、removed、left
	MentionSeq                                                                                       int64  // 最近一条 @ 你的消息的序号
	Requests                                                                                         int    // 房主：待批准的加入申请
	Summary, SummaryBy                                                                               string // 成员写的讨论摘要和写它的成员
	Lark                                                                                             bool   // 是否绑定了活跃的飞书渠道（结构化标识）
	LarkBotID, LarkChatID, LarkChatType, LarkChatName                                                string
	LarkSyncChatter                                                                                  bool   // 飞书群是否开启入站旁听同步普通同事消息
	BotID                                                                                            string // 非空表示该会话是指定机器人的并行 1:1 会话
	WorkspacePinned                                                                                  bool   // 该会话的工作项目是否由用户显式指定
	ParentKey                                                                                        string // 父会话 key（预留多层会话树）
	SquadMode                                                                                        string
	PipelineOrder                                                                                    []string
	LeadMemberID                                                                                     string
	AutoHandoff                                                                                      bool
}

type discMember struct {
	ID, Discussion, Name, Role, Agent, Model, Effort, WorkspaceID, WorkspaceLabel, TaskID, Worker, Paused, Path string
	ConfigVersion, WorkerConfig, RecvSeq, Rev                                                                   int64
	RemovedAt                                                                                                   *time.Time
	Terminal                                                                                                    *terminalInfo
	Owner                                                                                                       string // 拥有者的安装身份（局域网协作），空是房主自己的
	Access                                                                                                      string // 还有谁能 @ 它：空是只有拥有者，all 是所有人，否则是逗号分隔的指纹
	BotID                                                                                                       string // 关联的全局角色 ID（若有）
	Permission                                                                                                  string // 成员权限档位（"" | ask | skip | readonly）
	ApplyPending                                                                                                bool   // 忙时暂存的配置改动将在下一轮派发前自动轮换生效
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
	AuthorID, Mention, MentionName, KeyBy                                                                                              string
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
	ID, Discussion, Member, Message, RetryOf, State, Reason, TaskID, Worker, Agent, Model, Effort, Role, WorkspaceID, WorkspaceLabel, Reply string
	ConfigVersion, Rev, QueueOrder                                                                                                          int64
	Confirmed, Terminal                                                                                                                     bool
	ContextLen, Acked, TraceCount                                                                                                           int
	CreatedAt                                                                                                                               time.Time
	StartedAt, EndedAt                                                                                                                      *time.Time
	Owner                                                                                                                                   string
	Deliverable                                                                                                                             *store.ExecTraceDeliverable
}

type discList struct {
	Seq   int64
	Items []discSummary
	Self  string // 本机安装身份：别人 @ 了你时发通知
}

type discPerm struct {
	ID          string    `json:"id"`
	ExecID      string    `json:"execId"`
	Worker      string    `json:"worker"`
	Member      string    `json:"member"`
	Agent       string    `json:"agent"`
	Tool        string    `json:"tool"`
	Summary     string    `json:"summary"`
	FullCommand string    `json:"fullCommand,omitempty"`
	Workspace   string    `json:"workspace,omitempty"`
	RuleLabel   string    `json:"ruleLabel,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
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
	Collab              *discCollab             // 局域网协作的状态：分享的、加入的讨论才有，每次都带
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

// discListItem 是消息虚拟列表的单行数据（分页、旁听折叠胶囊、带可选回合分隔线的正文消息、归左 Agent 执行行）。
type discListItem struct {
	kind          string
	msg           discMessage
	turnIdx       int
	hasTurnHeader bool
	turnHeader    *discTurnSummary
	execs         []discExec
	chatter       discChatterGroup
}

func discListItemKey(it discListItem) string {
	switch it.kind {
	case "msg":
		return it.msg.ID
	case "exec_left":
		return "execleft-" + it.msg.ID
	case "chatter_group":
		return it.chatter.ID
	default:
		return it.kind
	}
}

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
	moreAfter        bool
	rev              int64
	md               map[string][]mdBlock                  // 消息 ID → 解析好的 Markdown，配合 mdBody 按正文变化增量重解析
	mdBody           map[string]string                     // 消息 ID → 已解析的原文，用于流式正文更新时精准失效缓存
	live             map[string]string                     // worker 终端的实时状态，每次轮询都换
	progress         map[string]discProgress               // 本机活跃执行的实时进度，每次轮询都换
	perms            []discPerm                            // 本机活跃 worker 上挂起等待裁决的权限请求，每次轮询都换
	resolvedPerms    []discResolvedPerm                    // 近期已裁决的权限审批回显（含决策来源）
	collab           *discCollab                           // 局域网协作的状态：分享的、加入的讨论才有，每次都带
	scroll           *ui.ScrollState                       // 每个群聊独立的滚动状态，防止分屏双群聊共用 Handle 或切焦点跳顶
	listEl           *ui.ListElement[discListItem, string] // 当前挂载的消息区虚拟列表（按群聊独立保持）
	listReady        bool                                  // 是否已完成首帧 FollowEnd 初始化
	pendingScrollEnd bool                                  // 待下一帧列表挂载后立即滚到底部
	pendingHoldPlace bool                                  // 待下一帧列表挂载后保持当前位置
	follow           bool                                  // 停在底部：新消息来了跟着滚（按群聊独立保持）
	seen             int64                                 // 该群聊看过的最新序号（按群聊独立计算未读气泡）
	// summaryMD 是解析好的摘要，summarySrc 是它对应的原文（摘要换了才重新解析）
	summaryMD  []mdBlock
	summarySrc string

	// 派生查询索引缓存（仅界面线程读写），避免每帧在渲染消息时 O(N) 扫描 msgs/execs 与同步 os.Stat
	indexGen     int64
	msgSig       [4]any
	msgIdx       map[string]int
	answeredBody map[string]string
	execSig      [3]int64
	execByMsg    map[string][]string
	retriedExec  map[string]bool
	statCache    map[string]discStatEntry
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
	if d.retriedExec == nil {
		d.retriedExec = make(map[string]bool)
	} else {
		clear(d.retriedExec)
	}
	for id, x := range d.execs {
		if x.Message != "" {
			d.execByMsg[x.Message] = append(d.execByMsg[x.Message], id)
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
func (d *discDetail) isFirstPendingForMember(memberID, execID string) bool {
	cur, ok := d.execs[execID]
	if !ok {
		return false
	}
	for _, x := range d.execs {
		if x.Member != memberID || x.ID == execID {
			continue
		}
		if x.State != "queued" && x.State != "held" && x.State != "blocked" {
			continue
		}
		if d.info.Mirror && (d.collab == nil || d.collab.Accepts[x.ID] != "accepted") {
			continue
		}
		if x.CreatedAt.Before(cur.CreatedAt) || (x.CreatedAt.Equal(cur.CreatedAt) && x.ID < cur.ID) {
			return false
		}
	}
	return true
}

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
	d := &discDetail{key: v.Discussion.Key, info: v.Discussion, msgs: v.Messages, members: v.Members, keyMsgs: v.Key, more: v.More,
		moreAfter: v.MoreAfter, rev: v.Discussion.Rev, execs: map[string]discExec{}, md: map[string][]mdBlock{}, live: v.Live, progress: v.Progress, perms: v.Permissions, resolvedPerms: v.ResolvedPermissions, collab: v.Collab,
		follow: true}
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
	if d.listEl != nil && d.listEl.Valid() {
		d.listEl.HoldPlace()
	} else {
		d.pendingHoldPlace = true
	}
}

// stickBottom 回到底部并跟随新消息（整页换上、发出消息、回答之后、跳到最新）：位置和跟随一起设，
// 不然往上翻着时会被当成用户离开了底部。
func (b *discBoard) stickBottom() {
	if b.d != nil {
		b.d.follow = true
		b.d.scrollState().ScrollTo(0, math.MaxFloat32)
		if b.d.listEl != nil && b.d.listEl.Valid() {
			b.d.listEl.ScrollToEnd()
		} else {
			b.d.pendingScrollEnd = true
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
	reveal   string
	revealed string
	flash    string
	flashAt  time.Time
	older    bool // 正在取更早的一页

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
	uiRev         uint64 // 讨论页本地交互代号（多选草稿、搜索等），后台轮询不推进

	newOpen     bool
	newTitle    string
	newDesc     string
	newProj     string
	newWS       string
	newMode     int // 0 用已有工作区，1 新建 worktree
	newWorktree string
	newClient   string
	newBusy     bool

	form   memberForm
	edit   discEditForm
	join   joinForm
	invite inviteView
	self   string // 本机安装身份（列表带回来）

	at   atState // 输入框里打 @ 的候选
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
	insTab            map[string]string
	memCache          map[string]discBotMemCache

	// 会话内 Tab 栏（终端 / 文件 / Diff）、内嵌终端连接与右侧复用侧边栏当前页签
	tabStates   map[string]*discTabState
	termViews   map[string]*termView
	rightTab    string // ""=会话 | "files"=文件 | "history"=历史 | "skills"=技能
	focusTermID string
	botMenuOpen map[string]bool // 跨保留式重建保活侧栏机器人分组头已展开的悬停菜单
}

type memberForm struct {
	open       bool
	id         string // 编辑的成员，空是新加
	name       string
	role       string
	roleID     string // 可选：从全局角色模板填充时带入的角色 ID
	permission string // 可选：成员权限档位（"" | ask | skip | readonly）
	agent      string // 选中的 agent（名字，不记位置：可选列表会变）
	model      string
	modelLabel string
	effort     string
	ws         string
	mode       int // 0 用已有工作区，1 新建 worktree
	worktree   string
	applyNow   bool
	access     int             // 谁能 @ 它（局域网协作）：0 只有我，1 所有人，2 指定的人
	people     map[string]bool // access 为 2 时选中的人（指纹）
	// client 是这张表单的请求 ID：加入的讨论里添加时，房主没回应就留着表单，用同一个 ID 重试不会加出两个；
	// 新开一张表单换一个。busy 是提交了、还没有结果
	client string
	busy   bool
	sent   string // 提交时的内容（content）：成功后表单还是这份才关
}

// content 是表单里会发出去的内容。
func (f *memberForm) content() string {
	return fmt.Sprint(f.name, "\x00", f.role, "\x00", f.roleID, "\x00", f.permission, "\x00", f.agent, "\x00", f.model, "\x00", f.effort, "\x00", f.ws, "\x00", f.mode, "\x00", f.worktree, "\x00", f.applyNow, "\x00", f.accessValue())
}

// accessValue 是发给常驻进程的访问设置。
func (f *memberForm) accessValue() string {
	switch f.access {
	case 1:
		return "all"
	case 2:
		var fps []string
		for fp, on := range f.people {
			if on {
				fps = append(fps, fp)
			}
		}
		slices.Sort(fps)
		return strings.Join(fps, ",")
	}
	return ""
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
		if b.d != nil && b.d.key == p.key && v.Live != nil {
			b.d.live = v.Live
			b.d.progress = v.Progress
			b.d.perms = v.Permissions
			b.d.resolvedPerms = v.ResolvedPermissions
			b.d.collab = v.Collab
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
	if cur.Requests > prev.Requests {
		a.showDiscNotice(cur, m.CollabNoticeRequestAny())
		return
	}
	if cur.Last == nil || prev.MsgSeq == cur.MsgSeq {
		return
	}
	// 有人 @ 你：按 @ 的序号判断，同一次轮询里后面又来了别的消息也不漏；没在看窗口时 Dock 图标跳一下
	if cur.MentionSeq > prev.MentionSeq && cur.MentionSeq > a.state.DiscRead[cur.Key] {
		name := m.DiscSomeone()
		if cur.Last.Mention == a.disc.self && cur.Last.Seq == cur.MentionSeq {
			name = cur.Last.AuthorName
		}
		a.showDiscNotice(cur, m.CollabNoticeMention(name))
		if a.win != nil && !a.win.IsFocused() {
			go mygo.App.Dock.Bounce(false)
		}
		return
	}
	var title string
	switch {
	case cur.Last.Mention != "" && cur.Last.Mention == a.disc.self:
		title = m.CollabNoticeMention(cur.Last.AuthorName)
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

// discMentioned 是讨论里有你还没看过的 @ 你的消息。
func (a *app) discMentioned(s discSummary) bool {
	return s.MentionSeq > 0 && s.MentionSeq > a.state.DiscRead[s.Key]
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
	cached := b.details[key]
	*b = discBoard{list: b.list, d: cached, details: b.details, panel: b.panel, newOpen: b.newOpen, self: b.self, join: b.join, invite: b.invite,
		discDraft: b.drafts[key], drafts: b.drafts, searchSeq: b.searchSeq,
		tabStates: b.tabStates, termViews: b.termViews, rightTab: b.rightTab, botMenuOpen: b.botMenuOpen}
	b.sel = key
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

// discCounts 是侧栏磁贴的标记：等你回答的问题数和未读的讨论数。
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
		questions += s.Questions + s.Requests
		if a.discUnread(s) > 0 {
			unread++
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
	case q.Kind == "reply" || q.Kind == "question":
		return q.AuthorName
	case q.AuthorName != "" && q.AuthorID != "" && (d.collab == nil || q.AuthorID != d.collab.Self):
		return d.personName(q.AuthorID, q.AuthorName)
	default:
		return m.DiscYou()
	}
}

func discLoadPageRow(key, label string, loading bool, onClick func()) {
	ui.Row().Key(key).Style(style.Justify(style.Center)).Children(func() {
		if loading {
			label = L().CommonLoading()
		}
		pressable(textButton(label)).OnClick(func() {
			if !loading {
				onClick()
			}
		})
	})
}

func discFloatingPill(key, label string, tnum bool, onClick func()) {
	ui.Row().Style(style.Position(style.Absolute), style.Bottom(12), style.Left(0), style.Right(0), style.Justify(style.Center)).Children(func() {
		pill := ui.Row().Key(key).Style(
			style.Gap(6), style.Padding(6, 12), style.Radius(full(28)), style.Align(style.Center),
			style.Background(style.Palette.Accent), style.Hover(style.Background(style.Palette.AccentHover)),
			style.Pressed(style.Background(style.Palette.AccentPressed)), hoverColorTransition,
		).Role(ui.RoleButton)
		pressable(pill)
		pill.Children(func() {
			styledIcon(iconArrowDown, fsSmall, style.Palette.AccentText)
			tx := smallText(label, style.Palette.AccentText, style.FontWeight(style.Weight(fwMedium)))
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
		mode      string // "loading" | "term" | "doc" | "chat"
		subKey    string
		wsID      string
		runGen    int64
		running   bool
		hasTV     bool
		density   string
		archived  bool
		collabBlk bool
		theme     *ui.Theme
		locale    string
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
								mode:      "chat",
								archived:  d.info.Status == "archived",
								collabBlk: discCollabHidden(d),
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
									a.discChatPaneView(roomKey, k.archived, k.collabBlk, discHold, discHoldSig, func() bool {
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
						if b.rightTab != discRightInfo {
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
	var hovered bool
	grip.OnPointer(func(ev ui.PointerEvent) {
		if ev.Button != 0 {
			return
		}
		width, maxWidth := bounds()
		switch ev.Kind {
		case ui.PointerPress:
			*drag = rightPanelDrag{start: width, width: width, grabX: ev.X}
			dragRev.Update(func(n uint64) uint64 { return n + 1 })
			grip.Repaint()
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
				grip.Repaint()
				a.markDiscDirty()
				return
			}
			dragRev.Update(func(n uint64) uint64 { return n + 1 })
			grip.Repaint()
		}
	})
	grip.OnHover(func(in bool) {
		hovered = in
		grip.Repaint()
	})
	grip.Draw(func(pt *ui.Painter, r ui.Rect) {
		if hovered || drag.start != 0 {
			pt.Fill(ui.Rect{X: r.X + r.W/2 - focusRing, Y: r.Y, W: 2 * focusRing, H: r.H}, style.Palette.Accent, 0)
		}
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

func (a *app) discHeaderInfo(d *discDetail) {
	_, p := curPalette()
	m := L()
	archived := d.info.Status == "archived"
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
			ui.Row().Style(style.MinWidth(0), style.Shrink(1), style.Gap(8)).Children(func() {
				dispTitle := a.discDetailTitle(d)
				titleText(dispTitle, titleSize).Style(style.LineHeight(1), style.MaxLines(1), style.Shrink(1), style.MinWidth(0)).Selectable().Tooltip(dispTitle)
				if archived && stacked {
					styledIcon(iconArchive, fsSmall, style.Palette.TextMuted).Label(m.DiscArchivedBadge()).Tooltip(m.DiscArchivedBadge())
				} else if archived {
					discTag(m.DiscArchivedBadge(), p.fill, style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)))
				}
			})
			count := m.DiscMemberCount(len(activeMembers(d)))
			projectName := a.projectTitle(m, project{ID: d.info.ProjectID, Name: d.info.ProjectName})
			if mode == 2 {
				tip := []string{count}
				if d.hostRole() {
					tip = append(tip, cmp.Or(d.info.ProjectPath, projectName))
				}
				if cb := d.collab; cb != nil {
					if d.info.Mirror {
						status := m.CollabOffline()
						if cb.Connected {
							status = m.CollabOnline()
						}
						tip = append(tip, m.CollabHostedBy(cb.HostName), status)
					} else {
						tip = append(tip, m.CollabSharedBadge())
					}
				}
				mutedText(count, style.FontFeatures("tnum"), style.LineHeight(1), style.MaxLines(1)).Tooltip(strings.Join(tip, "\n"))
				return
			}
			details := ui.Row().Style(style.MinWidth(0), style.Gap(12), style.NoShrink(true), style.Overflow(style.ClipX))
			if !stacked {
				details.Style(style.MaxWidth(style.Percent(50)))
			}
			details.Children(func() {
				if d.hostRole() {
					wsLabel := projectName
					if d.info.BotID != "" {
						wsLabel = cmp.Or(a.botChatWorkspaceDisplay(m, d.info), projectName)
					}
					ui.Row().Style(style.MinWidth(0), style.Shrink(1), style.Gap(4), style.Align(style.Center), style.Overflow(style.ClipX)).Children(func() {
						styledIcon(iconFolder, fsSmall, style.Palette.TextMuted)
						mutedText(wsLabel, style.Font(monoFont), style.LineHeight(1), style.MaxLines(1), style.MinWidth(0), style.Shrink(1)).Tooltip(cmp.Or(d.info.ProjectPath, wsLabel))
					})
				}
				ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					styledIcon(iconPeople, fsSmall, style.Palette.TextMuted)
					mutedText(count, style.FontFeatures("tnum"), style.LineHeight(1), style.MaxLines(1), style.NoShrink(true))
				})
				a.collabMeta(d)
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
	m := L()
	b := &a.disc
	host, archived := d.hostRole(), d.info.Status == "archived"
	resetBotID := d.info.BotID
	manageBotID := d.info.BotID
	if manageBotID == "" {
		if ms := activeMembers(d); len(ms) == 1 && ms[0].BotID != "" {
			manageBotID = ms[0].BotID
		}
	}
	if host && !archived && d.info.BotID == "" && d.info.Lark {
		pressable(textButton(m.BotsNewChat())).OnClick(func() {
			a.resetBotDirectChat(resetBotID, d.key)
		})
	}
	// 「更多」在左、右侧详情栏开关靠最右（与文件栏开关及 macOS Inspector 习惯一致）
	more := pressable(iconButton(iconMore, m.DiscMore()))
	menuButton(more, func(pm *popMenu) {
		if manageBotID != "" && pm.Item(m.BotsManageMenu()).Icon(iconRole).Chosen() {
			a.openRolesWindowToRole(manageBotID)
		}
		if host && !archived && d.info.BotID != "" {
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
			if pm.Item(m.BotsResetThisChat()).Icon(iconRefresh).Chosen() {
				a.resetBotDirectChat(resetBotID, d.key)
			}
		}
		if host && !archived && !d.info.Lark && pm.Item(m.DiscEditEllipsis()).Icon(iconPencil).Chosen() {
			b.edit = discEditForm{open: true, title: d.info.Title, desc: d.info.Description, ws: a.wsLabel(d.info.WorkspaceID)}
			a.markDirty()
		}
		if d.writable() {
			// 摘要由成员写：挑一个自己能用的 Agent 发一条请求，它存好摘要再回复
			for _, mem := range activeMembers(d) {
				if d.canUse(mem) && pm.Item(m.DiscSummarizeBy(mem.Name)).Icon(iconFileText).Chosen() {
					go a.discussionRequest().discCall("discussion.post", map[string]any{"discussion": d.key, "target": mem.ID,
						"body": m.DiscSummarizeRequest(), "clientId": fmt.Sprintf("c_%x", time.Now().UnixNano())})
				}
			}
			if host && d.info.Summary != "" && pm.Item(m.DiscSummaryClear()).Icon(iconClose).Chosen() {
				go a.discussionRequest().discCall("discussion.summary.clear", map[string]any{"discussion": d.key})
			}
		}
		pm.Separator()
		if !host {
			if (d.writable() || d.guest() && !archived) && pm.Item(m.CollabLeaveEllipsis()).Icon(iconLeave).Danger().Chosen() {
				a.askLeave(m, d)
			}
			return
		}
		if archived {
			if pm.Item(m.CommonRestore()).Icon(iconRollback).Chosen() {
				a.discArchive(d.key, false)
			}
			if pm.Item(m.DiscCleanAttachmentsEllipsis()).Icon(iconTrash).Chosen() {
				go a.discussionRequest().askCleanAttachments(m, d.key)
			}
		} else if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
			a.askArchive(m, d)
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

func (a *app) discDetailUpper(d *discDetail, isVisible func() bool, col ui.Element) (hideComposer bool) {
	m := L()
	consumeReadOnlyFocus := func() {
		if a.disc.sel == d.key && a.disc.focusInput == d.key {
			a.disc.focusInput = ""
			col.Focus()
		}
	}
	ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() { a.discMessages(d, isVisible) })
	if d.info.Status == "archived" {
		consumeReadOnlyFocus()
		hline()
		ui.Row().Style(style.Padding(cardPad), style.Gap(8)).Children(func() {
			bodyText(m.DiscArchivedNote(), style.TextColor(style.Palette.TextMuted), style.Grow(1))
			pressable(textButton(m.CommonRestore())).OnClick(func() { a.discArchive(d.key, false) })
		})
		return true
	}
	if a.collabBanner(d) {
		consumeReadOnlyFocus()
		return true
	}
	a.discPausedBanner(d)
	a.discPipelineHandoffBar(d)
	a.discTaskBar(d)
	a.discQueueStrip(d)
	return false
}

// discChatPaneView 将对话主区拆成「消息流/状态条」与「底部输入区」两个独立响应槽：
// 后台进度、trace、消息流和无关 markDirty 只刷新上半区，底部输入框零重建、零焦点抖动。
func (a *app) discChatPaneView(roomKey string, archived, collabBlk bool, discHold *dragHoldState, discHoldSig *ui.Signal[uint64], isCovered func() bool) {
	c := ui.Current()
	col := ui.Column().Style(style.Grow(1), style.MinHeight(0)).Focusable()
	col.Children(func() {
		type threadKey struct {
			mainRev      uint64
			structHash   uint64
			theme        *ui.Theme
			reduceMotion bool
			locale       string
		}
		var lastThread threadKey
		var hasThread bool
		ui.DynamicOn(func() threadKey {
			a.sigs.discSig().Get()
			mainRev := a.sigs.ensure().Peek()
			discHoldSig.Get()
			th := curTheme()
			rm := reduceMotion(ui.Current())
			if hasThread && discHold.active() && lastThread.theme == th {
				return lastThread
			}
			lastThread = threadKey{
				mainRev:      mainRev,
				structHash:   a.discStructHash(roomKey),
				theme:        th,
				reduceMotion: rm,
				locale:       c.Locale(),
			}
			hasThread = true
			return lastThread
		}, func(threadKey) {
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			d := a.discDetailFor(roomKey)
			if d == nil {
				return
			}
			withMenuHold(discHold, func() {
				a.discDetailUpper(d, func() bool { return !isCovered() }, col)
			})
		})

		if !archived && !collabBlk {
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
				if d == nil || d.info.Status == "archived" || discCollabHidden(d) {
					return
				}
				withMenuHold(discHold, func() {
					a.discComposer(d)
				})
			})
		}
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
// 使用 ui.List 虚拟列表只构建视口内（及相邻预取）的消息，避免长对话每次重绘全量搭建与排版。
func (a *app) discMessages(d *discDetail, isVisible func() bool) {
	m := L()
	b := &a.disc
	isCurrent := b.d != nil && b.d.key == d.key
	s := d.scrollState()
	// 初始读取不订阅滚动信号，避免外层保留式子树在每次滚动时销毁重建 ui.List。
	scroll0 := ui.Untrack(func() [2]bool {
		my, y := s.MaxY(), s.Y()
		return [2]bool{my <= 0 || y >= my-4, my <= 0 || y >= my-0.5}
	})
	atBottom0, atEnd0 := scroll0[0], scroll0[1]
	last := discLastMsgSeq(d)
	targetSeq := discLatestSeq(d)
	followEnd := false
	if d.listReady {
		if d.pendingScrollEnd && !d.moreAfter {
			d.follow = true
		} else if !atEnd0 {
			d.follow = false
		} else if !d.moreAfter {
			d.follow = true
		}
		followEnd = !d.moreAfter && d.follow
	} else {
		followEnd = d.follow && !d.moreAfter
		if !atEnd0 {
			d.follow = false
			followEnd = false
		}
	}
	visible0 := isVisible == nil || ui.Untrack(isVisible)
	if visible0 && (atBottom0 || followEnd) && targetSeq > 0 && !d.moreAfter {
		if last > 0 {
			d.seen = max(d.seen, last)
		}
		if isCurrent && a.discWindowFocused() {
			a.markDiscRead(d.key, targetSeq)
		}
	}
	a.discThumbs.wanted = 0
	const inset = discContentInset - discMessagePadX
	items, turns := buildDiscFeedItems(d, b.filter[d.key], b.chatterExpanded)
	rowCount := len(items)
	ui.Column().Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		a.discTurnFilterBar(d, turns)
		box := ui.Box().Style(style.Grow(1), style.MinHeight(0))
		if isCurrent {
			b.view = box.Bounds()
			boxSize := box.Size()
			ui.Watch(boxSize.Get, func(_, _ ui.Size) {
				if b.d != nil && b.d.key == d.key {
					b.view = box.Bounds()
				}
			})
		}
		box.Children(func() {
			if rowCount == 0 {
				d.listEl = nil
				emptyText := m.DiscNoMessagesHint()
				if b.filter[d.key] != "" && len(d.msgs) > 0 {
					emptyText = m.DiscFilterEmpty()
				}
				ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(s).Children(func() {
					ui.Column().Style(style.Padding(12, inset, 16, inset), style.Gap(16)).Children(func() {
						bodyText(emptyText, style.Padding(0, discMessagePadX), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
					})
				})
			} else {
				menuHold := activeMenuHold()
				listEl := ui.List(items, discListItemKey, func(it discListItem, _ ui.ListRow) {
					withMenuHold(menuHold, func() {
						switch it.kind {
						case "older":
							discLoadPageRow("older", m.DiscLoadOlder(), b.older, func() { a.loadOlder(d.key); a.markDiscDirty() })
						case "newer":
							discLoadPageRow("newer", m.DiscLoadNewer(), b.older, func() { a.loadNewer(d.key); a.markDiscDirty() })
						case "chatter_group":
							a.discChatterGroupRow(it.chatter)
						case "exec_left":
							a.discAgentExecRow(d, it.msg, it.execs)
						default:
							a.discMessageRowWithTurn(d, it.msg, it.turnHeader)
						}
					})
				})
				listEl.Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(12, inset, 24, inset), style.Gap(12))
				wantScrollEnd := followEnd || d.pendingScrollEnd
				revealRow, revealAlign := -1, style.Start
				if isCurrent && b.reveal != "" {
					for idx, it := range items {
						if it.kind == "msg" && it.msg.ID == b.reveal {
							revealRow = idx
							break
						}
					}
					if revealRow >= 0 {
						if b.flash == b.reveal {
							revealAlign = style.Center
						}
						b.reveal, b.revealed = "", b.reveal
						wantScrollEnd = false
					}
				}
				if wantScrollEnd {
					// 先把 ScrollState 的恢复意图指到底部，防止 TrackScroll 按旧行锚点拉回旧位置。
					s.ScrollTo(0, math.MaxFloat32)
					listEl.FollowEnd()
				}
				listEl.TrackScroll(s)
				d.listEl = listEl
				d.listReady = true
				if d.pendingHoldPlace {
					d.pendingHoldPlace = false
					listEl.HoldPlace()
				}
				if d.pendingScrollEnd {
					d.pendingScrollEnd = false
					listEl.ScrollToEnd()
				}
				if revealRow >= 0 {
					listEl.ScrollTo(revealRow, revealAlign)
				}
				applied := !(wantScrollEnd || revealRow >= 0)
				if wantScrollEnd || revealRow >= 0 {
					// 首帧呈现后 ScrollState.want 已清零；补做一次精确行锚点对齐，确保未测高长回复或远距离跳转一次到位。
					listSz := listEl.Size()
					ui.Watch(listSz.Get, func(sz, _ ui.Size) {
						if applied || sz.Height <= 0 || !listEl.Valid() {
							return
						}
						applied = true
						if revealRow >= 0 {
							listEl.ScrollTo(revealRow, revealAlign)
						} else if wantScrollEnd && d.follow && !d.moreAfter {
							listEl.ScrollToEnd()
						}
					})
				}
				// 独立的滚动状态监听：用 ui.Watch 在非 owned 作用域同步 d.follow 与已读序号，
				// 既不触发列表重建，也避免在 Effect 内调用 markDirty 产生 WriteInOwnedScope 违规。
				type scrollSnap struct {
					y, my     float32
					listAtEnd bool
					visible   bool
				}
				ui.Watch(func() scrollSnap {
					vis := isVisible == nil || isVisible()
					return scrollSnap{y: s.Y(), my: s.MaxY(), listAtEnd: listEl.AtEnd(), visible: vis}
				}, func(cur, _ scrollSnap) {
					atBottom := cur.my <= 0 || cur.y >= cur.my-4
					atEnd := cur.my <= 0 || cur.y >= cur.my-0.5
					if (d.pendingScrollEnd || (wantScrollEnd && !applied)) && !d.moreAfter {
						d.follow = true
					} else if !atEnd || !cur.listAtEnd {
						d.follow = false
					} else if !d.moreAfter {
						d.follow = true
					}
					curTarget := discLatestSeq(d)
					if cur.visible && atBottom && curTarget > 0 && !d.moreAfter {
						if curLast := discLastMsgSeq(d); curLast > 0 {
							d.seen = max(d.seen, curLast)
						}
						if b.d != nil && b.d.key == d.key && a.discWindowFocused() {
							a.markDiscRead(d.key, curTarget)
						}
					}
				})
			}
			if d.moreAfter {
				// 看着更早的一段：新消息没接上来，给回到最新的入口
				discFloatingPill("latest-pill", m.DiscJumpLatest(), false, func() { a.jumpLatest() })
			} else {
				ui.Show(func() bool {
					y, my := s.Y(), s.MaxY()
					return countAfter(d.msgs, d.seen) > 0 && !(my <= 0 || y >= my-4)
				}, func() {
					discFloatingPill("new-pill", m.DiscNewMessages(countAfter(d.msgs, d.seen)), true, func() {
						// 虚拟列表底部可能存在未测高的长消息，直接通过 list.ScrollToEnd 按末尾行锚点精确落底并恢复跟随。
						d.follow = true
						s.ScrollTo(0, math.MaxFloat32)
						if d.listEl != nil && d.listEl.Valid() {
							d.listEl.ScrollToEnd()
						} else {
							d.pendingScrollEnd = true
						}
						if curLast := discLastMsgSeq(d); curLast > 0 {
							d.seen = max(d.seen, curLast)
						}
						if b.d != nil && b.d.key == d.key && !d.moreAfter && a.discWindowFocused() {
							a.markDiscRead(d.key, discLatestSeq(d))
						}
						a.markDiscDirty()
					})
				})
			}
		})
	})
	if b.flash != "" && time.Since(b.flashAt) > 2*time.Second {
		b.flash = ""
	} else if b.flash != "" {
		ui.OnCleanup(afterUI(time.Second, a.markDiscDirty))
	}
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

func (a *app) discMessageRowWithTurn(d *discDetail, msg discMessage, turnHeader *discTurnSummary) {
	if turnHeader != nil {
		ui.Column().Key("turnrow-"+msg.ID).Style(style.Gap(6), style.MinWidth(0)).Children(func() {
			a.discTurnDividerRow(*turnHeader)
			a.discMessageRow(d, msg)
		})
		return
	}
	a.discMessageRow(d, msg)
}

func (a *app) discMessageRow(d *discDetail, msg discMessage) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	archived := !d.writable()
	// 新布局规范（方案 C v4）：Agent 与第三方系统卡片全靠左（92% 宽幅），所有人类消息（自己、飞书同事、协作同事）全部靠右！
	agentSide := isDiscAgentSide(msg)
	rowHovered := ui.NewSignal(false)
	row := ui.Row().Key(msg.ID).Style(style.Gap(12), style.Align(style.Start), style.Padding(4, discMessagePadX), style.Radius(rControl))
	row.OnHover(func(in bool) { rowHovered.Set(in) })
	// 消息不铺底色，只有跳过去时高亮一下
	if b.flash == msg.ID {
		row.Style(style.Background(p.mark))
	}
	row.Children(func() {
		if !agentSide {
			a.discOwnMessage(row, rowHovered, d, msg, archived)
			return
		}
		// 左侧泳道：Agent 回复/提问/委派 或 第三方飞书卡片 2.0；
		// 严格限制最大宽度（<=82% 且 <=discLeftCardMaxW），绝不拉满整屏，并与右侧人类泳道拉开清晰视觉层次。
		author, avatar := msg.AuthorName, ""
		switch msg.Kind {
		case "reply", "question", "delegate":
			a.ensureRolesLoaded()
			roleID := ""
			if mem := d.member(msg.AuthorMember); mem != nil {
				roleID = mem.BotID
			}
			a.memberRoleAvatar(roleID, msg.AuthorAgent, tileMedium())
		default:
			if per := d.person(msg.AuthorID); per != nil {
				author, avatar = cmp.Or(per.Name, author), per.Avatar
			}
			a.personAvatar(avatar, msg.AuthorID, cmp.Or(author, m.DiscExtCardBadge()), tileMedium())
		}
		ui.Box().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MaxWidth(style.Percent(82)), style.MinWidth(0)).Children(func() {
			ui.Column().Style(style.MaxWidth(discLeftCardMaxW()), style.MinWidth(0), style.Gap(6)).Children(func() {
				// 行高固定为 compactBox()；操作按钮贴齐卡片右缘，不飘到整屏最右端。
				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.MinHeight(compactBox())).Children(func() {
					bodyText(author, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
					a.discMessageTags(d, msg, p.tint)
					ui.Spacer()
					a.discHoverActionBar(row, rowHovered, d, msg, archived, msg.Kind == "reply")
				})
				if msg.Card != nil {
					a.discMessageBody(d, msg, false)
				} else {
					// Agent 消息装进轻表面卡片容器，形成清晰的阅读边界与纸面层次感（对齐飞书卡片阅读体验）。
					ui.Column().Style(
						style.Gap(8), style.Padding(12, 16), style.Radius(rCard),
						style.Background(p.card), style.BorderWidth(hairline), style.BorderColor(p.line),
						style.MinWidth(0),
					).Children(func() {
						a.discMessageBody(d, msg, false)
						if msg.Kind == "reply" {
							a.discReplyFooter(d, msg)
						}
					})
				}
				if msg.Kind == "question" {
					if ans, ok := d.answerBody(msg.Question); ok {
						// 已回答的问题原地轻态回显，保留原回答首字符（如 -O2 / #123 / *ptr），不剥除 Markdown 前缀符号。
						if ansText := firstNonEmptyLine(ans); ansText != "" {
							ui.Row().Key("answered-"+msg.ID).Style(style.Gap(8), style.Padding(6, 12), style.Radius(rRow), style.Background(p.wash), style.Align(style.Stretch)).Children(func() {
								accentBar(2, p.sage)
								mutedText(m.DiscAnsweredInline(ansText), style.MaxLines(2), style.LineHeight(1.4), style.Grow(1), style.Shrink(1), style.MinWidth(0))
							})
						}
					} else if !archived && d.execs[msg.Execution].State == "waiting" && d.mine(d.execs[msg.Execution].Owner) {
						if msg.Multi && len(msg.Choices) > 0 {
							// 多选题自带可选附言框，清掉可能残留的底部回答态，避免双入口冲突
							if b.answerQ == msg.Question {
								b.answerQ = ""
							}
							draft := b.multiDraft(msg.Question, len(msg.Choices))
							noteSig := ui.NewSignal(draft.note)
							ui.Row().Style(style.Gap(8), style.Padding(12), style.Radius(rCard), style.Background(p.wash), style.Align(style.Stretch)).Children(func() {
								accentBar(3, p.honey)
								ui.Column().Style(style.Gap(8), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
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
							})
						} else {
							// 复刻飞书卡片 2.0 单选自适应：超过 3 项或较长时纵向全宽排布，短选项横向折行；支持可选附言与防重复提交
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
									b.clearRecipients()
									a.markDiscDirty()
								})
							}
							ui.Row().Style(style.Gap(8), style.Padding(8, 12), style.Radius(rCard), style.Background(p.wash), style.Align(style.Stretch)).Children(func() {
								accentBar(3, p.honey)
								ui.Column().Style(style.Gap(6), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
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
							})
						}
					}
				}
				// 成员委派成员的请求仍附在左侧委派行下方；用户发出的执行已独立归位到 exec_left 行，不在此重复。
				if msg.Kind == "delegate" {
					if xs := d.execsFor(msg.ID, msg.targetList()); len(xs) > 0 {
						ui.Column().Style(style.Gap(6)).Children(func() {
							for _, x := range xs {
								a.execCard(d, x, len(xs) > 1)
							}
						})
					}
				}
			})
		})
	})
	a.discMessageContextMenu(row, d, msg, archived)
}

// discMessageContextMenu 为消息行及可选正文挂统一右键菜单（有选区时复制选区，否则复制整条正文），
// 覆盖 Selectable() 的内置编辑菜单，避免正文右键找不到「引用 / 标为关键」。
func (a *app) discMessageContextMenu(target ui.Element, d *discDetail, msg discMessage, archived bool) {
	contextMenu(target, func(pm *popMenu) {
		a.populateDiscMessageMenu(pm, target, d, msg, archived)
	})
}

// discOwnMessage 渲染右侧人类消息泳道（本机自己暖底气泡，飞书同事/协作同事浅蓝灰底 + 显式姓名与来源标签）；
// 触发的 Agent 执行卡不再挤压在右侧气泡下方，由紧邻的左侧 exec_left 行承接。
func (a *app) discOwnMessage(rowEl ui.Element, rowHovered *ui.Signal[bool], d *discDetail, msg discMessage, archived bool) {
	t, p := curPalette()
	m := L()
	other := msg.AuthorName != "" && msg.AuthorID != "" && (d.collab == nil || msg.AuthorID != d.collab.Self)
	parsedMeta := parseFeishuDisplayBody(msg.Body)
	larkPeer := isDiscLarkPeerMessage(msg) || parsedMeta.FromFeishu
	bubbleBg := p.tint
	bubbleBorder := softBorder(t, style.Palette.Accent)
	if other {
		bubbleBg = soft(t, p.sky)
		bubbleBorder = softBorder(t, p.sky)
	}
	author := cmp.Or(a.selfName(d), m.DiscYou())
	avatar := a.selfAvatar()
	authorID := a.selfID(d)
	if other {
		author = msg.AuthorName
		authorID = msg.AuthorID
		avatar = ""
		if per := d.person(msg.AuthorID); per != nil {
			author, avatar = cmp.Or(per.Name, author), per.Avatar
		}
	}
	ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(4)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Start), style.Justify(style.End)).Children(func() {
			ui.Column().Key("own-col-"+msg.ID).Style(style.Gap(4), style.Align(style.End), style.MaxWidth(style.Percent(76)), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true), style.Justify(style.End), style.MinHeight(compactBox())).Children(func() {
					a.discHoverActionBar(rowEl, rowHovered, d, msg, archived, false)
					if larkPeer {
						discTag(m.DiscLarkSource(), soft(t, p.sky), p.sky, style.NoShrink(true))
					}
					a.discMessageTags(d, msg, p.fill)
					if other {
						smallText(author, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
					}
				})
				ui.Column().Style(
					style.Gap(6), style.Padding(8, 12), style.Radius(rCard),
					style.Background(bubbleBg), style.BorderWidth(hairline), style.BorderColor(bubbleBorder),
					style.Align(style.Stretch), style.MinWidth(0),
				).Children(func() {
					a.discMessageBody(d, msg, true)
				})
			})
			a.personAvatar(avatar, authorID, author, tileMedium())
		})
	})
}

// discMessageTags 是名字后面的一串小标：问题、失败、回答的说明，@ 的成员和人，关键标记，时间。
// chip 是 @ 标签的底色：自己那条的淡底块上换一种，不然看不出来。
func (a *app) discMessageTags(d *discDetail, msg discMessage, chip style.Color) {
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
	case msg.Kind == "answer":
		mutedText(m.DiscAnswerLabel())
	}
	targets := msg.targetList()
	if !(d.info.BotID != "" && msg.Kind == "user" && len(targets) == 1) {
		for _, tgt := range targets {
			if tgt.Name != "" {
				discTag("@"+tgt.Name, chip, style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)))
			}
		}
	}
	if msg.MentionName != "" {
		if d.collab != nil && msg.Mention == d.collab.Self {
			discTag(m.DiscAtYou(), style.Palette.Accent, style.Palette.AccentText, style.FontWeight(style.Weight(fwMedium)))
		} else {
			discTag("@"+msg.MentionName, p.fill, style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium))).Tooltip(m.CollabMentionNote())
		}
	}
	if msg.KeyAt != nil {
		styledIcon(iconStar, fsSmall, p.honey).Tooltip(m.DiscKeyMessage())
	}
	mutedText(m.AppTime(msg.CreatedAt.Local()), style.FontFeatures("tnum"), style.NoShrink(true))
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
	mixBool(b.older)
	mixStr(b.reveal)
	mixStr(b.flash)
	mixBool(b.flash != "" && time.Since(b.flashAt) <= 2*time.Second)
	mixStr(b.quote)
	mixStr(b.answerQ)
	mixU64(a.discThumbs.ver)
	mixU64(uint64(len(b.targets)))
	for _, tgt := range b.targets {
		mixStr(tgt)
	}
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
	mixStr(d.info.Title)
	mixStr(d.info.Status)
	mixStr(d.info.Description)
	mixStr(d.info.Summary)
	mixStr(d.info.SummaryBy)
	mixStr(d.info.WorkspaceID)
	mixStr(d.info.BotID)
	mixStr(d.info.SquadMode)
	mixStr(d.info.Joined)
	mixBool(d.info.AutoHandoff)
	mixBool(d.info.Lark)
	mixU64(uint64(d.info.Requests))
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
		mixStr(m.AuthorName)
		mixStr(m.Outcome)
		mixStr(m.Execution)
		mixStr(m.Question)
		mixStr(m.Quote)
		mixStr(m.Report)
		mixStr(m.Mention)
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
		mixStr(mem.Role)
		mixStr(mem.Agent)
		mixStr(mem.Model)
		mixStr(mem.Effort)
		mixStr(mem.WorkspaceLabel)
		mixStr(mem.TaskID)
		mixStr(mem.Worker)
		mixStr(mem.Paused)
		mixStr(mem.Permission)
		mixStr(mem.Access)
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
		ph = (ph ^ uint64(pr.Subagents)) * prime64
		ph = (ph ^ uint64(pr.Events)) * prime64
		progXor ^= ph
	}
	mixU64(progXor)
	mixU64(uint64(len(d.perms)))
	for i := range d.perms {
		mixStr(d.perms[i].ID)
		mixStr(d.perms[i].ExecID)
		mixStr(d.perms[i].Tool)
		mixStr(d.perms[i].Summary)
	}
	mixU64(uint64(len(d.resolvedPerms)))
	for i := range d.resolvedPerms {
		mixStr(d.resolvedPerms[i].ID)
		mixStr(d.resolvedPerms[i].Behavior)
		mixStr(d.resolvedPerms[i].Source)
	}
	mixBool(d.collab != nil)
	if cl := d.collab; cl != nil {
		mixStr(cl.State)
		mixStr(cl.Error)
		mixStr(cl.ListenError)
		mixBool(cl.Host)
		mixBool(cl.Shared)
		mixBool(cl.Listening)
		mixBool(cl.Connected)
		mixU64(uint64(cl.Outbox))
		mixU64(uint64(cl.Rejected))
		mixU64(uint64(len(cl.Requests)))
		mixU64(uint64(len(cl.Accepts)))
		mixU64(uint64(len(cl.People)))
		for i := range cl.People {
			mixStr(cl.People[i].FP)
			mixStr(cl.People[i].Name)
			mixStr(cl.People[i].State)
			mixStr(cl.People[i].Role)
			mixBool(cl.People[i].Online)
		}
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
	mixU64(uint64(len(b.chatterExpanded)))
	mixU64(uint64(len(b.cardPanelOpen)))
	return h
}

// discComposerHash 计算底部输入区自身依赖的结构指纹（零堆分配），
// 与消息流、执行进度/trace、缩略图及全局 mainRev 隔离，防止后台刷新或无关 markDirty 重建输入框造成焦点与光标抖动。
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
	focusedRoom := b.sel == d.key
	members := activeMembers(d)
	roles := a.availableGlobalRoles()
	if focusedRoom {
		// 先于指纹计算清洗失效的接收者/提及/问题引用，避免构建期原地改写草稿导致下一拍哈希跳变多重建一次输入框。
		a.sanitizeDiscComposerDraft(d, members, roles)
	}
	mixBool(focusedRoom)
	mixBool(b.sending)
	mixStr(d.info.Status)
	mixStr(d.info.BotID)
	mixStr(d.info.ProjectID)
	mixStr(d.info.ProjectName)
	mixStr(d.info.WorkspaceID)
	mixBool(d.info.Lark)
	mixStr(d.info.LarkChatType)
	mixBool(d.writable())
	mixBool(d.hostRole())
	mixBool(d.collab != nil)
	if !focusedRoom {
		dr := b.drafts[d.key]
		mixStr(dr.text)
		mixStr(dr.quote)
		mixStr(dr.answerQ)
		mixStr(dr.mention)
		mixBool(dr.syncToLark)
		mixU64(uint64(len(dr.targets)))
		for _, tgt := range dr.targets {
			mixStr(tgt)
		}
		mixU64(uint64(len(dr.atts)))
		for _, att := range dr.atts {
			mixStr(att)
		}
	} else {
		mixStr(b.quote)
		mixBool(b.syncToLark)
		if b.quote != "" {
			if q := d.msg(b.quote); q != nil {
				mixBool(true)
				mixStr(q.AuthorName)
				mixStr(q.Body)
			} else {
				mixBool(false)
			}
		}
		mixStr(b.answerQ)
		if b.answerQ != "" {
			var q *discMessage
			for i := range d.msgs {
				if d.msgs[i].Kind == "question" && d.msgs[i].Question == b.answerQ {
					q = &d.msgs[i]
				}
			}
			if q != nil && !answered(d, *q) {
				mixBool(true)
				mixStr(q.ID)
				mixStr(q.AuthorName)
			} else {
				mixBool(false)
			}
		}
		mixStr(b.mention)
		mixU64(uint64(len(b.targets)))
		for _, tgt := range b.targets {
			mixStr(tgt)
		}
		mixU64(uint64(len(b.atts)))
		for _, att := range b.atts {
			mixStr(att)
		}
	}

	mixU64(uint64(len(members)))
	for i := range members {
		mem := &members[i]
		mixStr(mem.ID)
		mixStr(mem.Name)
		mixStr(mem.BotID)
		mixStr(mem.Agent)
		mixStr(mem.Owner)
		mixStr(mem.Access)
		mixStr(mem.WorkspaceID)
		mixStr(mem.WorkspaceLabel)
		mixStr(mem.Permission)
		mixStr(mem.Model)
		mixStr(mem.Effort)
		mixStr(mem.Worker)
		mixStr(mem.TaskID)
		mixBool(mem.ApplyPending)
		mixU64(uint64(mem.ConfigVersion))
		mixU64(uint64(mem.WorkerConfig))
	}
	if directBot := singleDirectBotMember(d, members); directBot != nil {
		mixBool(true)
		busyExec := d.activeExecForMember(directBot.ID, "")
		mixBool(busyExec != nil)
		if busyExec != nil {
			mixStr(busyExec.WorkspaceID)
			mixStr(busyExec.WorkspaceLabel)
			mixStr(busyExec.Model)
			mixStr(busyExec.Effort)
		}
		if aw, ok := b.pendingWorker[d.key]; ok {
			mixBool(true)
			mixStr(aw.Worker)
			mixStr(aw.WorkspaceID)
			mixStr(aw.WorkspaceLabel)
			mixStr(aw.Model)
			mixStr(aw.Effort)
		} else {
			mixBool(false)
		}
		if d.info.BotID != "" {
			mixU64(uint64(len(a.projects)))
			for i := range a.projects {
				mixStr(a.projects[i].ID)
				mixStr(a.projects[i].Name)
			}
			mixU64(uint64(len(a.workspaces)))
			for i := range a.workspaces {
				w := &a.workspaces[i]
				mixStr(w.ID)
				mixStr(w.ProjectID)
				mixStr(w.Label)
				mixStr(w.Branch)
				mixBool(w.Missing)
			}
			mixU64(uint64(a.modelCatalogRev))
			agName := agent.NormalizeName(directBot.Agent)
			if list, ok := a.modelCatalogs[agName]; ok {
				mixBool(true)
				mixStr(list.DefaultModel)
				mixStr(list.DefaultEffort)
				mixBool(list.DefaultFast)
				mixBool(list.SupportsFast)
				mixU64(uint64(len(list.Efforts)))
				for _, ef := range list.Efforts {
					mixStr(ef)
				}
				mixU64(uint64(len(list.Models)))
				for i := range list.Models {
					mod := &list.Models[i]
					mixStr(mod.ID)
					mixStr(mod.Label)
					mixStr(mod.DefaultEffort)
					mixBool(mod.Default)
					mixBool(mod.SupportsFast)
					mixBool(mod.FastUnknown)
					mixU64(uint64(len(mod.Efforts)))
					for _, ef := range mod.Efforts {
						mixStr(ef)
					}
				}
			} else {
				mixBool(false)
			}
		}
	} else {
		mixBool(false)
	}
	mixBool(a.roles.loaded)
	mixU64(uint64(len(roles)))
	for i := range roles {
		r := &roles[i]
		mixStr(r.ID)
		mixStr(r.Name)
		mixStr(r.Agent)
		mixStr(r.Avatar)
		mixU64(uint64(r.Color))
		mixStr(r.DefaultWorkspaceID)
		mixStr(r.Permission)
	}
	if cl := d.collab; cl != nil {
		mixStr(cl.Self)
		mixU64(uint64(len(cl.People)))
		for i := range cl.People {
			mixStr(cl.People[i].FP)
			mixStr(cl.People[i].Name)
			mixStr(cl.People[i].State)
		}
	}
	return h
}

func (a *app) sanitizeDiscComposerDraft(d *discDetail, members []discMember, globalRoles []store.Bot) *discMessage {
	b := &a.disc
	roleExists := func(id string) bool {
		for i := range globalRoles {
			if globalRoles[i].ID == id {
				return true
			}
		}
		return false
	}
	if len(b.targets) > 0 {
		var keep []string
		for _, tid := range b.targets {
			if slices.ContainsFunc(members, func(x discMember) bool { return x.ID == tid && d.canUse(x) }) || (d.writable() && roleExists(tid)) {
				keep = append(keep, tid)
			}
		}
		b.targets = keep
		if b.autoTarget != "" && !b.hasTarget(b.autoTarget) {
			b.autoTarget = ""
		}
	}
	if b.mention != "" && d.person(b.mention) == nil {
		b.mention = ""
	}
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

// discMessageBody 是一条消息的内容：引用、正文（回复按 Markdown）、报告文件、附件。
// 正文通过 discSig 响应式读取，流式输出只更新当前消息文本或局部 Markdown，不重建整页。
func (a *app) discMessageBody(d *discDetail, msg discMessage, inBubble bool) {
	_, p := curPalette()
	parsedFeishu := parseFeishuDisplayBody(msg.Body)
	if msg.Quote != "" || parsedFeishu.Quote != nil {
		a.discInlineQuoteRow(d, msg, parsedFeishu.Quote)
	}
	if msg.Card != nil {
		a.discExternalCard(d, msg, msg.Card)
	} else if strings.TrimSpace(msg.Body) != "" {
		archived := !d.writable()
		msgID := msg.ID
		fallbackBody := msg.Body
		liveBody := func() string {
			a.sigs.discSig().Get()
			if cur := d.msg(msgID); cur != nil {
				return cur.Body
			}
			return fallbackBody
		}
		if msg.Kind == "reply" || msg.Kind == "delegate" {
			bodyEl := ui.Column().Key("body-md-" + msgID).Selectable()
			bodyEl.Children(func() {
				ui.DynamicOn(liveBody, func(raw string) {
					trimmed := strings.TrimSpace(raw)
					if d.md == nil {
						d.md = map[string][]mdBlock{}
					}
					if d.mdBody == nil {
						d.mdBody = map[string]string{}
					}
					blocks, ok := d.md[msgID]
					if !ok || d.mdBody[msgID] != trimmed {
						blocks = parseMarkdown(trimmed)
						d.md[msgID] = blocks
						d.mdBody[msgID] = trimmed
					}
					mdView{size: a.mdSize(), thinRule: true}.page(blocks)
				})
			})
			a.discMessageContextMenu(bodyEl, d, msg, archived)
		} else {
			displayBody := func() string {
				raw := liveBody()
				p := parseFeishuDisplayBody(raw)
				if p.Body != "" {
					return p.Body
				}
				return raw
			}
			bodyEl := ui.Text(displayBody).Style(style.FontSize(fsBody), style.LineHeight(1.55)).Key("body-txt-" + msgID).Selectable()
			a.discMessageContextMenu(bodyEl, d, msg, archived)
		}
	}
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

// discInlineQuoteRow 以极简飞书回复样式渲染单行引用（「回复 作者：摘要」），去掉重竖杠与嵌套暗框，点击可跳回原消息。
func (a *app) discInlineQuoteRow(d *discDetail, msg discMessage, fq *feishuDisplayQuote) {
	_, p := curPalette()
	m := L()
	targetID := msg.Quote
	if targetID == "" && fq != nil {
		targetID = resolveFeishuQuoteTarget(d, msg, fq)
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
			summary = firstLineText(q.Body)
		}
	}
	if summary == "" {
		summary = m.DiscQuotedEarlier()
	}
	text := m.DiscReplyPrefix(summary)
	if author != "" {
		text = m.DiscReplyTo(author, summary)
	}
	key := "q-" + msg.ID
	if targetID != "" {
		key = "q-" + targetID + "-" + msg.ID
	}
	row := ui.Row().Key(key).Style(
		style.Padding(2, 6), style.Radius(rSmall),
		style.Background(style.Transparent), style.Align(style.Center), style.MinWidth(0),
	)
	if targetID != "" {
		row.Style(style.Hover(style.Background(p.wash)), hoverColorTransition).Role(ui.RoleButton).Label(text)
		pressable(row)
		row.OnClick(func() { a.discJump(d, targetID, 0) })
	}
	row.Children(func() {
		mutedText(text, style.MaxLines(1), style.LineHeight(1.35), style.Shrink(1), style.MinWidth(0))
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

// quoteBlock 保留供旧调用处或输入区外部引用复用。
func (a *app) quoteBlock(d *discDetail, id string, nested bool) {
	_, p := curPalette()
	m := L()
	q := d.msg(id)
	text := m.DiscReplyPrefix(m.DiscQuotedEarlier())
	if q != nil {
		author := discQuoteAuthor(m, d, q)
		summary := cmp.Or(firstLineText(q.Body), m.DiscQuotedEarlier())
		if author != "" {
			text = m.DiscReplyTo(author, summary)
		} else {
			text = m.DiscReplyPrefix(summary)
		}
	}
	box := ui.Row().Key("q-"+id).Style(
		style.Padding(2, 6), style.Radius(rSmall),
		style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
		style.Align(style.Center), style.MinWidth(0),
	).Role(ui.RoleButton).Label(text)
	pressable(box)
	box.Children(func() {
		mutedText(text, style.MaxLines(1), style.LineHeight(1.35), style.Shrink(1), style.MinWidth(0))
	})
	box.OnClick(func() { a.discJump(d, id, 0) })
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

// firstLineText 是正文第一行有字的内容，自动剥离飞书入站信封与 Markdown 前缀记号。
func firstLineText(s string) string {
	if p := parseFeishuDisplayBody(s); p.Body != "" {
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
	case "claimed":
		return m.DiscExecClaimed(), "ended"
	case "revoked":
		return m.DiscExecRevoked(), "failed"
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
	mine := d.mine(x.Owner)
	accept := ""
	if d.info.Mirror && mine && d.collab != nil {
		accept = d.collab.Accepts[x.ID]
		switch {
		case accept == "" && x.State == "queued":
			text = m.CollabAwaitingHere()
		case accept == "refused":
			text = m.CollabRefusedHere()
		}
	}
	lost := !mine && x.Owner != "" && !d.online(x.Owner) && (x.State == "claimed" || x.State == "starting" || x.State == "running" || x.State == "waiting")
	// 不用你处理的（已完成、已合并，或不可重试的已停止/已取消）收成一行小字；
	// 仍可重试的 stopped/cancelled 保留在 execCard 中提供符合状态的恢复入口，避免提前 return 隐藏重试按钮。
	canRetryStopped := mine && d.writable() && member != nil && member.RemovedAt == nil && !retried(d, x)
	settled := x.State == "done" || x.State == "merged" || ((x.State == "cancelled" || x.State == "stopped") && !canRetryStopped)
	if !lost && (accept == "" || accept == "accepted") && (settled || !mine && (x.State == "queued" || x.State == "claimed" || x.State == "starting" || x.State == "running")) {
		a.execLine(d, x, name, text, glyph, mine, showMember)
		return
	}
	var cached *discExecTrace
	if tr, ok := b.traceData[x.ID]; ok {
		cached = &tr
	}
	// 已完成且回复消息已在窗口可见时，过程入口统一由回复底部的 discReplyFooter 承接，避免同一轮次重复出现两个过程开关。
	traceable := canShowTrace(x, mine, cached) && !(x.State == "done" && d.hasVisibleReply(x.ID))
	traceOpen := traceable && b.traceOpen[x.ID]
	dur := execDurationText(x)
	var pendingPerms []discPerm
	if mine && d.writable() && (x.State == "starting" || x.State == "running" || x.State == "waiting") {
		pendingPerms = d.permsForExec(x.ID)
	}
	cardBg, railColor := p.wash, p.line
	switch {
	case len(pendingPerms) > 0 || x.State == "waiting" || x.State == "held" || x.State == "blocked" || lost:
		railColor = p.honey
		if x.State == "held" || x.State == "blocked" {
			cardBg = soft(t, p.honey)
		}
	case x.State == "starting" || x.State == "running":
		railColor = p.sky
	case x.State == "failed" || x.State == "interrupted" || x.State == "revoked":
		railColor = style.Palette.Danger
	}
	modelLabel := discExecModelLabel(x)
	ui.Row().Key("exec-"+x.ID).Style(style.Gap(8), style.Padding(8, 12), style.Radius(rCard), style.Background(cardBg), style.Align(style.Stretch)).Children(func() {
		accentBar(3, railColor)
		ui.Column().Style(style.Gap(8), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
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
				switch x.State {
				case "starting", "running":
					color = p.sky
				case "waiting", "held", "blocked":
					color = p.honey
				case "failed", "interrupted", "revoked":
					color = style.Palette.Danger
				}
				smallText(text, color, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
				if dur != "" {
					execDurationView(x, style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.FontFeatures("tnum"), style.NoShrink(true))
				}
				if modelLabel != "" {
					discTag(modelLabel, p.fill, style.Palette.TextMuted, style.Font(monoFont), style.SingleLine(true))
				}
				if mine && x.WorkspaceLabel != "" {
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
			if mine && (x.State == "starting" || x.State == "running" || x.State == "waiting") {
				if pr, ok := d.progress[x.ID]; ok {
					a.discProgressLine(pr)
					if strings.TrimSpace(pr.Draft) != "" {
						a.discLiveDraftBlock(x.ID, pr.Draft)
					}
				}
			}
			for _, perm := range pendingPerms {
				a.discPermCard(perm)
			}
			a.discResolvedPermStrip(d, x)
			if traceOpen {
				a.discTracePanel(d, x)
			}
			if x.Reason != "" && x.State != "done" {
				mutedText(execReason(m, x), style.LineHeight(1.45)).Selectable()
			}
			// 别人电脑上的执行：拥有者没连着时照实写，不判成完成或失败
			if lost {
				smallText(m.CollabExecLost(), p.honey, style.LineHeight(1.45))
			}
			if !d.writable() || !mine {
				return
			}
			if d.info.Mirror && accept == "" && (x.State == "claimed" || x.State == "starting" || x.State == "running" || x.State == "waiting") {
				// 房主那边记着已领取，本机账本里却没有：核实副作用后放弃这一轮、重新发起
				ui.Row().Style(style.Gap(6)).Children(func() {
					pressable(compactButton(m.CollabAbandonRetry())).OnClick(func() {
						q := a.discussionRequest()
						a.confirm(m.CollabAbandonTitle(), m.CollabAbandonBody(), m.CommonRetry(), func() {
							q.discCall("discussion.retry", map[string]any{"execution": x.ID, "abandon": true})
						})
					})
				})
				return
			}
			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				if d.alive(x) {
					pressable(compactButton(m.DiscOpenTerminal())).OnClick(func() {
						a.openDiscWorkerTerminal(x.WorkspaceID, x.Worker)
						a.markDirty()
					})
				}
				switch x.State {
				case "queued", "blocked":
					if x.State == "queued" && (!d.info.Mirror || accept == "accepted") && d.isFirstPendingForMember(x.Member, x.ID) {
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
						q := a.discussionRequest()
						a.confirm(m.DiscStopConfirm(name), m.DiscStopBody(), m.DiscStop(), func() {
							q.discCall("discussion.stop", map[string]any{"execution": x.ID})
						})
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
	})
}

// execLine 是收成一行的执行状态：状态、耗时，后面跟着能点的过程与打开终端（文字链接，不是按钮）。
func (a *app) execLine(d *discDetail, x discExec, name, text, glyph string, mine, showMember bool) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	var cached *discExecTrace
	if tr, ok := b.traceData[x.ID]; ok {
		cached = &tr
	}
	// 已完成且回复消息已在窗口可见时，过程入口统一由回复底部的 discReplyFooter 承接，避免同一轮次重复出现两个过程开关。
	traceable := canShowTrace(x, mine, cached) && !(x.State == "done" && d.hasVisibleReply(x.ID))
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
			if !mine {
				return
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
		elevSheet(ui.Row().Key("paused-"+memID)).Style(style.Gap(8), style.Padding(8, cardPad), style.Background(soft(t, p.honey)), style.Align(style.Center)).Children(func() {
			styledIcon(ic, fsBody, p.honey)
			ui.Text(text).Style(style.FontSize(fsSmall), style.LineHeight(1.45), style.Grow(1), style.Shrink(1))
			pressable(accentButton(verb)).OnClick(onClick)
		})
	}
	for _, mem := range activeMembers(d) {
		if mem.Paused == "" || !d.mine(mem.Owner) {
			continue
		}
		memID := mem.ID
		if mem.Paused == configConflict || mem.Paused == needsConfirm {
			text := m.CollabConfigConflict(mem.Name)
			if mem.Paused == needsConfirm {
				text = m.CollabConfigConfirm(mem.Name)
			}
			pausedRow(memID, iconHexAlert, text, m.CollabReviewSettings(), func() { a.openMemberForm(d, memID); a.markDirty() })
			continue
		}
		queued := 0
		for _, x := range d.execs {
			if x.Member == memID && (x.State == "queued" || x.State == "blocked") {
				queued++
			}
		}
		if queued == 0 {
			continue
		}
		switch mem.Paused {
		case needsWorkspace:
			pausedRow(memID, iconPause, m.CollabChooseWorkspace(mem.Name), m.CollabChooseWorkspaceVerb(), func() { a.openMemberForm(d, memID); a.markDirty() })
		case collabLostReason:
			pausedRow(memID, iconPause, m.CollabPausedLost(mem.Name, queued), m.CollabResume(), func() {
				go a.discussionRequest().discCall("discussion.member.resume", map[string]any{"member": memID})
			})
		default:
			pausedRow(memID, iconPause, m.DiscPaused(mem.Name, queued), m.DiscRestartContinue(), func() {
				go a.discussionRequest().discCall("discussion.member.restart", map[string]any{"member": memID})
			})
		}
	}
}

// discPipelineHandoffBar 在流水线小队讨论的第 k 棒完成后展示一键交棒给下一棒成员的快捷条（人类点击按 DiscUser 发起，Depth=0）。
func (a *app) discPipelineHandoffBar(d *discDetail) {
	if d.info.SquadMode != store.SquadModePipeline || len(d.info.PipelineOrder) < 2 || d.info.Mirror || !d.writable() {
		return
	}
	// 有进行中或排队轮次时不展示，避免误触发并发交棒
	var lastDone *discExec
	for _, cur := range d.execs {
		x := cur
		switch x.State {
		case store.ExecQueued, store.ExecHeld, store.ExecStarting, store.ExecRunning, store.ExecWaiting:
			return
		case store.ExecDone:
			if lastDone == nil || x.Rev > lastDone.Rev {
				lastDone = &x
			}
		}
	}
	if lastDone == nil {
		return
	}
	idx := slices.Index(d.info.PipelineOrder, lastDone.Member)
	if idx < 0 || idx+1 >= len(d.info.PipelineOrder) {
		return
	}
	nextID := d.info.PipelineOrder[idx+1]
	var nextMem *discMember
	for i := range d.members {
		if d.members[i].ID == nextID && d.members[i].RemovedAt == nil && d.canUse(d.members[i]) {
			nextMem = &d.members[i]
			break
		}
	}
	if nextMem == nil {
		return
	}
	prevName := lastDone.Member
	if pm := d.member(lastDone.Member); pm != nil {
		prevName = pm.Name
	}
	t, p := curPalette()
	m := L()
	ui.Box().Style(style.Padding(4, discContentInset, 0, discContentInset)).Children(func() {
		ui.Row().Key("disc-pipeline-handoff-"+lastDone.ID).Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(soft(t, p.sky)), style.Align(style.Center)).Children(func() {
			styledIcon(iconArrowRight, fsSmall, p.sky)
			smallText(m.DiscPipelineHandoffStatus(idx+1, len(d.info.PipelineOrder), nextMem.Name), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			targetID := nextMem.ID
			body := fmt.Sprintf("Continue pipeline step %d/%d based on %s's reply above.", idx+2, len(d.info.PipelineOrder), prevName)
			clientID := "ui-handoff:" + lastDone.ID + ":" + targetID
			pressable(compactButton(m.DiscPipelineHandoffAction(nextMem.Name))).OnClick(func() {
				go a.discussionRequest().discCall("discussion.post", map[string]any{
					"discussion": d.key, "target": targetID, "body": body, "clientId": clientID,
				})
			})
		})
	})
}

func (a *app) discTargetChip(key, name string, avatar func(), onRemove func()) {
	_, p := curPalette()
	pad := style.Padding(2, 8)
	if onRemove != nil {
		pad = style.Padding(2, 4, 2, 8)
	}
	ui.Row().Key(key).Style(style.Gap(4), style.MinHeight(compactBox()), pad, style.Shrink(1), style.MinWidth(0), style.Radius(rRow), style.Background(p.tint), style.Align(style.Center)).Children(func() {
		avatar()
		tx := smallText("@"+name, style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
		if onRemove != nil {
			tx.Style(style.Shrink(1), style.MinWidth(0)).Tooltip(name)
			pressable(iconButtonSized(iconClose, L().CommonRemove(), miniBox(), fsSmall)).OnClick(onRemove)
		}
	})
}

func (a *app) discRenderTargetChips(d *discDetail, targets []string, globalRoles []store.Bot, keyPrefix string, onRemove func(string)) {
	roleByID := func(id string) *store.Bot {
		for i := range globalRoles {
			if globalRoles[i].ID == id {
				return &globalRoles[i]
			}
		}
		return nil
	}
	for _, tid := range targets {
		targetID := tid
		var rm func()
		if onRemove != nil {
			rm = func() { onRemove(targetID) }
		}
		if mem := d.member(targetID); mem != nil {
			a.discTargetChip(keyPrefix+targetID, mem.Name, func() { a.memberRoleAvatar(mem.BotID, mem.Agent, fsSmall) }, rm)
		} else if r := roleByID(targetID); r != nil {
			a.discTargetChip(keyPrefix+targetID, r.Name, func() { a.roleAvatar(*r, fsSmall) }, rm)
		}
	}
}

// discComposer 是输入区：接收者、引用、附件、正文，↩ 发送、⇧↩ 换行（兼容 ⌘↩）。回答问题时换成回答模式。
func (a *app) discComposer(d *discDetail) {
	t, p := curPalette()
	m := L()
	b := &a.disc
	// 分屏并排展示多个群聊时，非焦点格只从各自独立的 b.drafts[d.key] 只读渲染，
	// 严禁改写或绑定焦点格的 b.discDraft，点击后先切为活动群聊再进入编辑。
	if b.sel != d.key {
		a.discComposerInactive(d)
		return
	}
	// 打开群聊输入框时若尚未加载全局角色库，静默拉取一次供 @ 候选与接收者菜单使用
	a.ensureRolesLoaded()
	globalRoles := a.availableGlobalRoles()
	roleByID := func(id string) *store.Bot {
		for i := range globalRoles {
			if globalRoles[i].ID == id {
				return &globalRoles[i]
			}
		}
		return nil
	}
	members := activeMembers(d)
	question := a.sanitizeDiscComposerDraft(d, members, globalRoles)
	box := ui.Column().Style(style.Padding(8, discContentInset, discContentInset, discContentInset))
	doSend := func() {
		if b.sending || strings.TrimSpace(b.text) == "" && (len(b.atts) == 0 || question != nil) {
			return
		}
		if question != nil {
			b.sending = true
			a.sendDiscAnswer(question.Question, strings.TrimSpace(b.text), true)
			a.markDiscDirty()
			return
		}
		if b.clientID == "" {
			b.clientID = fmt.Sprintf("c_%x", time.Now().UnixNano())
		}
		b.sending = true
		firstTarget := ""
		if len(b.targets) > 0 {
			firstTarget = b.targets[0]
		}
		params := map[string]any{"discussion": d.key, "body": strings.TrimSpace(b.text), "target": firstTarget, "mention": b.mention, "quote": b.quote, "clientId": b.clientID}
		if d.info.Lark && d.info.LarkChatType == "group" && b.syncToLark {
			params["syncToLark"] = true
		}
		if len(b.targets) > 1 {
			params["targets"] = slices.Clone(b.targets)
		}
		var atts []map[string]string
		for _, path := range b.atts {
			atts = append(atts, map[string]string{"path": path})
		}
		params["attachments"] = atts
		a.sendDiscMessage(d.key, params)
		a.markDiscDirty()
	}
	if b.enterSendKey != "" {
		if b.enterSendKey == d.key {
			b.text = b.enterSendText
			b.enterSendKey, b.enterSendText = "", ""
			doSend()
		} else {
			b.enterSendKey, b.enterSendText = "", ""
		}
	}
	textSig := ptrSignal(&b.text, nil)
	box.Children(func() {
		card := ui.Column().Key("disc-composer-card").Style(style.Padding(8, 12), style.Gap(8))
		// 先挂焦点样式再构子元素，确保子 TextArea 在挂载瞬间 Focus() 时外框首帧就带 FocusWithin 焦点环。
		discComposerSurface(card, false)
		var in *ui.TextAreaElement
		atRev := ui.NewSignal(uint64(0))
		card.Children(func() {
			if question != nil {
				ui.Row().Style(style.Gap(8), style.Padding(6, 8), style.Radius(rControl), style.Background(soft(t, p.honey)), style.Align(style.Center)).Children(func() {
					styledIcon(iconReply, fsSmall, p.honey)
					smallText(m.DiscAnsweringTo(question.AuthorName), p.honey, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					pressable(iconButtonSized(iconClose, m.CommonCancel(), miniBox(), fsSmall)).OnClick(func() { b.answerQ = ""; a.markDiscDirty() })
				})
			} else if b.quote != "" {
				// 引用预览嵌入输入卡内，关闭按钮收在引用条内部右侧，避免悬空脱节
				ui.Row().Style(style.Gap(8), style.Padding(6, 6, 6, 12), style.Radius(rControl), style.Background(p.card), style.Align(style.Center)).Children(func() {
					accentBar(2, style.Palette.Accent)
					ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						if q := d.msg(b.quote); q == nil {
							mutedText(m.DiscQuotedEarlier())
						} else {
							mutedText(discQuoteAuthor(m, d, q), style.FontWeight(style.Weight(fwMedium)))
							mutedText(firstLineText(q.Body), style.MaxLines(2), style.LineHeight(1.35))
						}
					})
					pressable(iconButtonSized(iconClose, m.CommonCancel(), miniBox(), fsSmall)).OnClick(func() { a.clearDiscQuote(); a.markDiscDirty() })
				})
			}
			if question == nil && len(b.atts) > 0 {
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for i, attPath := range b.atts {
						idx := i
						ui.Row().Key(fmt.Sprint("draft-att-", idx)).Style(style.Gap(4), style.Padding(2, 4, 2, 8), style.Radius(rRow), style.Background(p.card), style.Align(style.Center)).Children(func() {
							fileGlyph(attPath, fsSmall)
							ui.Text(filepath.Base(attPath)).Style(style.FontSize(fsSmall), style.MaxLines(1))
							pressable(iconButtonSized(iconClose, m.CommonRemove(), miniBox(), fsSmall)).OnClick(func() {
								if idx >= 0 && idx < len(b.atts) {
									removePasted(b.atts[idx : idx+1])
									b.atts = slices.Delete(slices.Clone(b.atts), idx, idx+1)
									a.markDiscDirty()
								}
							})
						})
					}
				})
			}
			targetName := func(id string) string {
				if mem := d.member(id); mem != nil {
					return mem.Name
				}
				if r := roleByID(id); r != nil {
					return r.Name
				}
				return ""
			}
			directBot := singleDirectBotMember(d, members)
			var directBotRole *store.Bot
			if directBot != nil && d.info.BotID != "" {
				directBotRole = roleByID(d.info.BotID)
			}
			if question == nil && directBot != nil && d.info.BotID != "" {
				a.discBotPendingBanner(d, directBot)
			}
			botBusy := directBot != nil && d.activeExecForMember(directBot.ID, "") != nil
			placeholder := m.DiscPlaceholder()
			if question != nil {
				placeholder = m.DiscAnswerPlaceholder()
			} else if len(b.targets) == 1 {
				if nm := targetName(b.targets[0]); nm != "" {
					placeholder = m.DiscPlaceholderTo(nm)
				}
			} else if len(b.targets) > 1 {
				if nm := targetName(b.targets[0]); nm != "" {
					placeholder = m.DiscPlaceholderToMany(nm, len(b.targets)-1)
				}
			} else if directBot != nil {
				if botBusy {
					placeholder = m.DiscQueuePlaceholder(directBot.Name)
				} else {
					placeholder = m.DiscPlaceholderTo(directBot.Name)
				}
			}
			in = ui.TextAreaBase(textSig).Placeholder(placeholder)
			// 右侧扩到卡片内边距让滚动条贴边，再由自身右内边距把文字缩回，避免滚动条悬在中间且压字
			in.Key("disc-input").Label(placeholder).Style(style.Height(sz(56)), style.FontSize(fsBody), style.Margin(0, -12, 0, 0), style.Padding(0, 12, 0, 0))
			in.OnFocus(func(focused bool) {
				if focused {
					b.inputFocusedKey = d.key
				} else if a.sigs.inBuild == 0 && b.inputFocusedKey == d.key {
					b.inputFocusedKey = ""
				}
			})
			if b.focusInput == d.key {
				b.focusInput = ""
				b.inputFocusedKey = d.key
				in.Focus()
			} else if b.inputFocusedKey == d.key && !ui.Current().ModalOpen() {
				in.Focus()
			}
			a.bindShortcutIn(in.Element, "sendMessage", func() {
				if !in.Composing() {
					doSend()
				}
			})
			// 打 @ 弹出候选（回答问题时不弹）：光标前是 @ 加没打完的名字，没按 Esc 关掉过
			if b.at.caretTo >= 0 && b.at.focus {
				in.SetTextSelection(b.at.caretTo, b.at.caretTo)
				b.inputFocusedKey = d.key
				in.Focus()
				b.at.caretTo, b.at.focus = -1, false
			}
			in.OnChange(func() { atRev.Update(func(n uint64) uint64 { return n + 1 }) })
			hasSendPayload := question == nil && len(b.atts) > 0
			roomKey := d.key
			in.OnTextKey(func(k ui.TextKey) bool {
				txt := k.Text()
				if question == nil {
					// 基于当前实时文本与光标重算 @ 候选，避免同帧快速输入 "@名字 + Enter" 读到上一帧过期快照误发原文
					_, liveCaret := k.Selection()
					liveAtPos, liveAtQuery := atToken(txt, liveCaret)
					if b.at.skip == liveAtPos+1 {
						liveAtPos = -1
					}
					if liveAtPos >= 0 {
						liveCands := atCandidatesWithRoles(d, members, globalRoles, liveAtQuery)
						if len(liveCands) > 0 {
							b.at.hot = min(b.at.hot, len(liveCands)-1)
							if a.atKeys(k, liveCands, liveAtPos, liveAtQuery) {
								atRev.Update(func(n uint64) uint64 { return n + 1 })
								return true
							}
						}
					}
				}
				if k.Key == ui.KeyEnter && k.Mods == 0 {
					// OnTextKey 在 IME 组合输入时不会触发，中文选词按回车不会误发；Shift+Enter 放行换行；发送中不重复排队
					if !b.sending && (strings.TrimSpace(txt) != "" || hasSendPayload) {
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
			// 粘贴剪贴板里的图片（没有文字）：存成临时文件当附件
			if question == nil {
				in.OnPaste(func(text string) bool {
					if text != "" {
						return false
					}
					png := mygo.Clipboard.ReadImage()
					if len(png) == 0 {
						return false
					}
					a.pasteDiscImage(png)
					return true
				})
			}
			// 底部统一工具栏：左侧附件与接收者芯片，右侧发送按钮
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					if question != nil {
						return
					}
					pressable(iconButtonSized(iconPaperclip, m.DiscAttach(), compactBox(), smallIcon())).OnClick(func() {
						a.pickAttachments(m)
					})
					if directBot != nil && d.info.BotID != "" {
						a.discBotEnvBar(d, directBot, directBotRole)
					}
					a.discRenderTargetChips(d, b.targets, globalRoles, "target-chip-", func(id string) { b.removeTarget(id); a.markDiscDirty() })
					// 1:1 机器人直聊与单机器人飞书会话默认直达该机器人，隐藏多余的「所有人」切换菜单
					if !(directBot != nil && d.collab == nil && len(b.targets) == 0 && b.mention == "") {
						var btn ui.Element
						if len(b.targets) == 0 {
							label := m.DiscEveryone()
							if per := d.person(b.mention); per != nil {
								label = m.CollabMentionLabel(per.Name)
							}
							// 图标侧右内边距比左内边距少 2px，保持光学居中
							btn = ui.Row().Key("target").Style(
								style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 6, 2, 8), style.Shrink(1), style.MinWidth(0), style.Radius(rRow), style.Align(style.Center),
								style.Background(p.card), style.Hover(style.Background(p.fillHi)), hoverColorTransition,
							).Role(ui.RoleButton)
							pressable(btn)
							btn.Children(func() {
								ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
								styledIcon(iconDown, fsSmall, style.Palette.TextMuted)
							})
						} else {
							btn = ui.Box().Key("target").Style(
								style.Width(compactBox()), style.Height(compactBox()), style.Radius(rRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
								style.Background(p.card), style.Hover(style.Background(p.fillHi)), hoverColorTransition,
							).Role(ui.RoleButton).Label(m.DiscAddTarget()).Tooltip(m.DiscAddTarget())
							pressable(btn)
							btn.Children(func() { styledIcon(iconPlus, smallIcon(), style.Palette.TextMuted) })
						}
						menuButton(btn, func(pm *popMenu) {
							if pm.Item(m.DiscEveryoneHint()).Checked(len(b.targets) == 0 && b.mention == "").Chosen() {
								b.clearRecipients()
								a.markDiscDirty()
							}
							if len(members) > 0 {
								pm.Separator()
							}
							// 能 @ 自己的 Agent 和拥有者放开给自己的；别的列出来但点不了，要请它的拥有者安排
							for _, mem := range members {
								mc := mem
								label := "@" + mc.Name
								if !d.mine(mc.Owner) {
									label = m.CollabOthersAgent(mc.Name, d.ownerName(mc.Owner))
								}
								if pm.Item(label).Checked(b.hasTarget(mc.ID)).Lead(func() { a.memberRoleAvatar(mc.BotID, mc.Agent, smallIcon()) }).Disabled(!d.canUse(mc)).Chosen() {
									b.toggleTarget(mc.ID, discMaxTargets)
									a.markDiscDirty()
								}
							}
							// 尚未入群的全局角色：仅在普通多人群聊中允许按需拉入；1:1 机器人直聊与飞书会话不提供拉人入口
							botOrLark := d.info.BotID != "" || d.info.Lark
							if d.writable() && !botOrLark {
								var unjoined []store.Bot
								for _, r := range globalRoles {
									already := slices.ContainsFunc(members, func(mem discMember) bool {
										return (mem.BotID != "" && mem.BotID == r.ID) || strings.EqualFold(mem.Name, r.Name)
									})
									if !already {
										unjoined = append(unjoined, r)
									}
								}
								if len(unjoined) > 0 {
									pm.Separator()
									for _, r := range unjoined {
										rc := r
										if pm.Item("@" + rc.Name).Checked(b.hasTarget(rc.ID)).Lead(func() { a.roleAvatar(rc, smallIcon()) }).Chosen() {
											b.toggleTarget(rc.ID, discMaxTargets)
											a.markDiscDirty()
										}
									}
								}
								pm.Separator()
								if pm.Item(m.BotsModalBrowseOrNew()).Icon(iconRole).Chosen() {
									cur := cmp.Or(a.discDetailFor(roomKey), d)
									a.openDiscRoleRecipientsModal(cur, activeMembers(cur), m)
									a.markDirty()
								}
							}
							if d.collab != nil {
								var people []discPerson
								for _, per := range d.collab.People {
									if per.State == "active" && per.FP != d.collab.Self {
										people = append(people, per)
									}
								}
								if len(people) > 0 {
									pm.Separator()
								}
								for _, per := range people {
									if pm.Item(m.CollabMentionPerson(per.Name)).Icon(iconAt).Checked(b.mention == per.FP).Chosen() {
										b.setMention(per.FP)
										a.markDiscDirty()
									}
								}
							}
							if !botOrLark {
								pm.Separator()
								if pm.Item(m.DiscAddMemberEllipsis()).Icon(iconPlus).Chosen() {
									cur := cmp.Or(a.discDetailFor(roomKey), d)
									a.openMemberForm(cur, "")
									a.markDirty()
								}
							}
						})
					}
				})
				if question == nil && d.info.Lark && d.info.LarkChatType == "group" {
					syncOn := b.syncToLark
					syncLbl := m.DiscLarkSendLocal()
					syncTip := m.DiscLarkSendLocalTip()
					syncBg, syncFg := p.card, style.Palette.TextMuted
					if syncOn {
						syncLbl = m.DiscLarkSendGroup()
						syncTip = m.DiscLarkSendGroupTip()
						syncBg, syncFg = soft(t, p.sky), p.sky
					}
					syncBtn := ui.Row().Key("lark-sync-out-"+d.key).Style(
						style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 8), style.Radius(rRow),
						style.Align(style.Center), style.Background(syncBg),
						style.Hover(style.Background(p.fillHi)), hoverColorTransition, style.NoShrink(true),
					).Role(ui.RoleButton).Label(syncLbl).Tooltip(syncTip)
					pressable(syncBtn)
					syncBtn.Children(func() {
						if syncOn {
							larkIcon(smallIcon()-2, syncLbl)
						} else {
							styledIcon(iconLock, fsSmall, syncFg)
						}
						smallText(syncLbl, syncFg, style.SingleLine(true))
					})
					syncBtn.OnClick(func() {
						b.syncToLark = !b.syncToLark
						a.markDiscDirty()
					})
				}
				verb := m.DiscSend()
				if question != nil {
					verb = m.TasksReplyButton()
				} else if botBusy && len(b.targets) == 0 && b.mention == "" {
					verb = m.DiscQueueSend()
				}
				discSendButton(verb, a.withKey(verb, "sendMessage"), false).Disabled(func() bool {
					a.sigs.discSig().Get()
					return (strings.TrimSpace(textSig.Get()) == "" && (len(b.atts) == 0 || question != nil)) || b.sending
				}).OnClick(doSend)
			})
		})
		// 原地同步外部文本清空/@选词光标/聚焦请求，避免为了一次聚焦或文本更新销毁重建 TextArea。
		roomKey := d.key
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
			if textSig.Peek() != b.text {
				textSig.Set(b.text)
			}
			if b.at.caretTo >= 0 && b.at.focus {
				in.SetTextSelection(b.at.caretTo, b.at.caretTo)
				b.inputFocusedKey = roomKey
				in.Focus()
				b.at.caretTo, b.at.focus = -1, false
			} else if b.focusInput == roomKey {
				b.focusInput = ""
				b.inputFocusedKey = roomKey
				in.Focus()
			}
		})
		ui.Dynamic(func() {
			atRev.Get()
			if question != nil || !in.Focused() || in.Composing() {
				return
			}
			_, caret := in.TextSelection()
			atPos, atQuery := atToken(b.text, caret)
			if b.at.skip != atPos+1 {
				b.at.skip = 0
			} else {
				atPos = -1
			}
			if atPos < 0 {
				b.at.hot, b.at.animated = 0, false
				return
			}
			cands := atCandidatesWithRoles(d, members, globalRoles, atQuery)
			if len(cands) == 0 {
				b.at.hot, b.at.animated = 0, false
				return
			}
			b.at.hot = min(b.at.hot, len(cands)-1)
			a.atPopup(d, box, cands, atPos, atQuery)
		})
	})
}

// discComposerInactive 渲染分屏中非焦点群聊格的只读输入区：仅展示该群聊自己保存在 drafts[d.key] 中的草稿与接收者，
// 点击任意区域将焦点切到该群聊，彻底隔离双群聊输入态与接收者芯片。
// openDiscRoleRecipientsModal 打开统一角色弹框（多选模式）选择当前群聊的接收角色；
// 已绑定全局角色的群内成员与未入群全局角色共用角色 ID 勾选，普通自定义成员保持原样保留。
func (a *app) openDiscRoleRecipientsModal(d *discDetail, members []discMember, m locales.Messages) {
	b := &a.disc
	var initRoles []string
	var customTargets []string
	for _, tid := range b.targets {
		if mem := d.member(tid); mem != nil {
			if mem.BotID != "" {
				if !slices.Contains(initRoles, mem.BotID) {
					initRoles = append(initRoles, mem.BotID)
				}
				continue
			}
			customTargets = append(customTargets, tid)
			continue
		}
		if a.findGlobalRole(tid) != nil && !slices.Contains(initRoles, tid) {
			initRoles = append(initRoles, tid)
		}
	}
	maxRoles := max(discMaxTargets-len(customTargets), 1)
	a.openRoleMultiPicker(m.BotsModalPickRecipients(), initRoles, maxRoles, func(roleIDs []string) {
		next := slices.Clone(customTargets)
		curMembers := activeMembers(d)
		for _, rid := range roleIDs {
			r := a.findGlobalRole(rid)
			targetID := rid
			for _, mem := range curMembers {
				if !d.canUse(mem) {
					continue
				}
				if (mem.BotID != "" && mem.BotID == rid) || (r != nil && strings.EqualFold(mem.Name, r.Name)) {
					targetID = mem.ID
					break
				}
			}
			if !slices.Contains(next, targetID) && len(next) < discMaxTargets {
				next = append(next, targetID)
			}
		}
		b.targets = next
		if len(next) > 0 {
			b.mention = ""
		}
	})
}

func (a *app) discComposerInactive(d *discDetail) {
	_, p := curPalette()
	m := L()
	dr := a.disc.drafts[d.key]
	a.ensureRolesLoaded()
	globalRoles := a.availableGlobalRoles()
	directBot := singleDirectBotMember(d, activeMembers(d))
	box := ui.Column().Key("disc-composer-inactive-" + d.key).Style(style.Padding(8, discContentInset, discContentInset, discContentInset)).Role(ui.RoleButton)
	box.Children(func() {
		card := ui.Column().Style(style.Padding(8, 12), style.Gap(8))
		card.Children(func() {
			preview, fg := dr.text, style.Palette.Text
			if strings.TrimSpace(preview) == "" {
				if directBot != nil {
					preview = m.DiscPlaceholderTo(directBot.Name)
				} else {
					preview = m.DiscPlaceholder()
				}
				fg = style.Palette.TextMuted
			}
			ui.Box().Style(style.Height(sz(56))).Children(func() {
				bodyText(preview, style.TextColor(fg), style.MaxLines(3))
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					a.discRenderTargetChips(d, dr.targets, globalRoles, "inactive-target-", nil)
					if len(dr.targets) == 0 && !(directBot != nil && d.collab == nil && dr.mention == "") {
						label := m.DiscEveryone()
						if per := d.person(dr.mention); per != nil {
							label = m.CollabMentionLabel(per.Name)
						}
						ui.Row().Style(style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 8), style.Radius(rRow), style.Background(p.card), style.Align(style.Center)).Children(func() {
							mutedText(label, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
						})
					}
				})
				discSendButton(m.DiscSend(), a.withKey(m.DiscSend(), "sendMessage"), true)
			})
		})
		discComposerSurface(card, false)
	})
	box.OnClick(func() { a.openDiscTab(d.key); a.markDirty() })
}

// singleDirectBotMember 返回 1:1 机器人直聊或单机器人飞书会话中默认直达的活跃机器人成员；普通多人群聊返回 nil。
func singleDirectBotMember(d *discDetail, members []discMember) *discMember {
	if d == nil || (d.info.BotID == "" && !d.info.Lark) {
		return nil
	}
	if d.info.BotID != "" {
		for i := range members {
			if members[i].BotID == d.info.BotID {
				return &members[i]
			}
		}
	}
	if len(members) == 1 {
		return &members[0]
	}
	return nil
}

func (a *app) sendDiscMessage(key string, params map[string]any) {
	a = a.windowOwner()
	q := a.discussionRequest()
	request := a.disc.beginSend("", params["body"].(string), false)
	params["clientId"] = request.clientID
	go func() {
		var r struct{ Message discMessage }
		err := q.call("discussion.post", params, &r, 30*time.Second)
		a.update(func() {
			b := &a.disc
			b.finishSend(key, request, err == nil && q.current())
			if err == nil && q.current() && a.activeDiscKey() == key {
				b.stickBottom()
				a.markDiscRead(key, r.Message.Seq)
			}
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
		a.disc.editDraft(key, func(d *discDraft) {
			for _, p := range paths {
				if !slices.Contains(d.atts, p) {
					d.atts = append(d.atts, p)
				}
			}
			if len(d.atts) > 10 {
				d.atts = d.atts[:10]
				a.err = m.DiscTooManyAttachments(10)
			}
		})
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
			a.update(func() { a.err = appL().AppPasteImageError(errtext.Text(err)) })
			return
		}
		a.update(func() {
			a.disc.editDraft(key, func(d *discDraft) { d.atts = append(d.atts, path) })
		})
	}()
}

// loadPage 取一页消息并按 mode 放进窗口：older 插到前面（停在原来最上面那条），newer 接到后面，
// around 整段换成以目标为中心的一页（定位远处的搜索结果、引用、关键消息）。读进来的总数受 discWindow 限制。
func (a *app) loadPage(key, mode string, params map[string]any, jump string) {
	a = a.windowOwner()
	q := a.discussionRequest()
	b := &a.disc
	if b.d == nil || b.d.key != key || b.older {
		return
	}
	b.older = true
	params["discussion"], params["limit"] = key, discPage
	d0 := b.d
	go func() {
		var v discView
		err := q.call("discussion.show", params, &v, 10*time.Second)
		a.update(func() {
			b.older = false
			d := b.d
			// 这期间整页换过了（跳到最新、换了讨论、重新打开）：这一页是按旧窗口取的，丢掉
			if err != nil || !q.current() || q.gen != a.discGen() || d == nil || d != d0 {
				return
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
				// 留在原来看的地方：原来最上面那条滚回视野，不高亮
				if jump == "" && len(add) > 0 {
					b.reveal = top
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
				d.listEl, d.listReady = nil, false
				d.trim(true)
			}
			if jump != "" {
				if d.msg(jump) != nil {
					b.reveal, b.flash, b.flashAt = jump, jump, time.Now()
				} else {
					a.err = appL().DiscMessageGone()
				}
			}
		})
	}()
}

// loadOlder 往前取一页。
func (a *app) loadOlder(key string) {
	if d := a.disc.d; d != nil && d.key == key && len(d.msgs) > 0 {
		a.loadPage(key, "older", map[string]any{"before": d.msgs[0].Seq}, "")
	}
}

// loadNewer 往后取一页（看着更早的一段时）。
func (a *app) loadNewer(key string) {
	if d := a.disc.d; d != nil && d.key == key && len(d.msgs) > 0 {
		a.loadPage(key, "newer", map[string]any{"after": d.msgs[len(d.msgs)-1].Seq}, "")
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
	_, p := curPalette()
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
			// 1:1 机器人直聊与飞书机器人会话采用 4-Tab 详情栏（环境 / 记忆 / 回合 / 飞书），
			// 普通多人群聊与协作群完整保留既有详情面板不丢任何功能。
			if d.info.BotID != "" || d.info.Lark {
				a.discBotInspector(d, members, archived, compact)
				return
			}
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					cardTitle(m.DiscDetails()).Style(style.Grow(1))
					if !archived && d.hostRole() {
						pressable(iconButtonSized(iconPencil, m.DiscEditEllipsis(), compactBox(), smallIcon())).OnClick(func() {
							b.edit = discEditForm{open: true, title: d.info.Title, desc: d.info.Description, ws: a.wsLabel(d.info.WorkspaceID)}
							a.markDirty()
						})
					}
				})
				if d.info.Description != "" {
					mutedText(d.info.Description, style.LineHeight(1.5)).Selectable()
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					mutedText(m.DiscCreatedAt(d.info.CreatedAt.Local()), style.FontFeatures("tnum"), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					if d.info.MsgSeq > 0 {
						ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Tooltip(m.HistoryMessageCount(int(d.info.MsgSeq))).Children(func() {
							styledIcon(iconDiscussion, fsSmall, p.faint)
							mutedText(fmt.Sprint(d.info.MsgSeq), style.FontFeatures("tnum"), style.SingleLine(true))
						})
					}
				})
			})
			if d.info.Summary != "" {
				hline()
				if d.summarySrc != d.info.Summary {
					d.summaryMD, d.summarySrc = parseMarkdown(d.info.Summary), d.info.Summary
				}
				ui.Column().Style(style.Gap(8)).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						cardTitle(m.DiscSummary()).Style(style.Grow(1))
						if d.info.SummaryBy != "" {
							smallText(d.info.SummaryBy, p.faint, style.SingleLine(true), style.NoShrink(true))
						}
					})
					ui.Column().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(p.wash)).Selectable().Children(func() {
						mdView{size: fsSmall}.page(d.summaryMD)
					})
				})
			}
			hline()
			botOrLark := d.info.BotID != "" || d.info.Lark
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					cardTitle(m.DiscMembers())
					if len(members) > 0 {
						smallText(fmt.Sprint(len(members)), p.faint, style.FontFeatures("tnum"))
					}
					ui.Spacer()
					if !archived && !botOrLark {
						pressable(iconButtonSized(iconPlus, m.DiscAddMemberEllipsis(), compactBox(), smallIcon())).OnClick(func() {
							a.openMemberForm(d, "")
							a.markDirty()
						})
					}
				})
				for _, mem := range members {
					a.memberRow(d, mem)
				}
			})
			a.discBasicInfoSection(d, members, archived)
			if (!botOrLark && d.hostRole()) || d.collab != nil {
				hline()
				a.collabSection(d)
			}
			if len(d.keyMsgs) == 0 {
				return
			}
			hline()
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					cardTitle(m.DiscKeyMessages())
					smallText(fmt.Sprint(len(d.keyMsgs)), p.faint, style.FontFeatures("tnum"))
				})
				for _, km := range d.keyMsgs {
					km := km
					row := ui.Row().Key("key-"+km.ID).Style(
						style.Gap(8), style.Padding(6, 8), style.Radius(rRow), style.Align(style.Start),
						style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
					).Role(ui.RoleButton)
					row.Children(func() {
						styledIcon(iconStar, fsSmall, p.honey, style.Margin(2, 0, 0, 0))
						ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
							who := m.DiscYou()
							if km.AuthorName != "" && (d.collab == nil || km.AuthorID != d.collab.Self) {
								who = d.personName(km.AuthorID, km.AuthorName)
							}
							ui.Text(who).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)))
							mutedText(firstLineText(km.Body), style.MaxLines(2), style.LineHeight(1.35))
						})
						canUnmark := d.collab == nil || d.hostRole() || km.KeyBy == "" || km.KeyBy == d.collab.Self
						if !archived && canUnmark {
							pressable(iconButtonSized(iconClose, m.DiscUnmarkKey(), miniBox(), fsSmall)).OnClick(func() {
								go a.discussionRequest().discCall("discussion.key", map[string]any{"message": km.ID, "on": false})
							})
						}
					})
					row.OnClick(func() {
						if compact {
							b.panel = false
						}
						a.discJump(d, km.ID, km.Seq)
					})
				}
			})
		})
	})
}

func (a *app) memberRow(d *discDetail, mem discMember) {
	_, p := curPalette()
	m := L()
	rowHovered := ui.NewSignal(false)
	memMenuOpen := ui.NewSignal(false)
	showRowBg := func() bool { return rowHovered.Get() || memMenuOpen.Get() }
	row := ui.Row().Key("mem-"+mem.ID).Style(
		style.Gap(8), style.Padding(8), style.Radius(rControl), style.Align(style.Start),
		style.Background(func() style.Color {
			if showRowBg() {
				return p.wash
			}
			return style.Transparent
		}),
		hoverColorTransition,
	)
	row.OnHover(func(in bool) { rowHovered.Set(in) })
	memberMenu := func(pm *popMenu) {
		if !d.mine(mem.Owner) {
			// 别人的 Agent：拥有者放开给你的可以 @ 它，否则只能 @ 它的拥有者请他安排
			if d.canUse(mem) && pm.Item(m.DiscMention()).Icon(iconAt).Chosen() {
				a.disc.addTarget(mem.ID, discMaxTargets)
				a.disc.answerQ = ""
				a.markDirty()
			}
			if per := d.person(mem.Owner); per != nil && per.State == "active" && pm.Item(m.CollabMentionPerson(per.Name)).Icon(iconAt).Chosen() {
				a.disc.setMention(per.FP)
				a.disc.answerQ = ""
				a.markDirty()
			}
			return
		}
		if pm.Item(m.DiscMention()).Icon(iconAt).Chosen() {
			a.disc.addTarget(mem.ID, discMaxTargets)
			a.disc.answerQ = ""
			a.markDirty()
		}
		if mem.Terminal != nil && d.live[mem.Worker] != "gone" && pm.Item(m.DiscOpenTerminal()).Icon(iconTerminal).Chosen() {
			a.openDiscWorkerTerminal(mem.Terminal.WorkspaceID, mem.Worker)
			a.markDirty()
		}
		if pm.Item(m.DiscEditMemberEllipsis()).Icon(iconPencil).Chosen() {
			a.openMemberForm(d, mem.ID)
			a.markDirty()
		}
		if mem.Paused != "" && pm.Item(m.DiscRestartContinue()).Icon(iconRefresh).Chosen() {
			go a.discussionRequest().discCall("discussion.member.restart", map[string]any{"member": mem.ID})
		}
		if d.info.BotID == "" && !d.info.Lark {
			pm.Separator()
			if pm.Item(m.DiscRemoveMemberEllipsis()).Icon(iconTrash).Danger().Chosen() {
				q := a.discussionRequest()
				a.confirm(m.DiscRemoveMemberConfirm(mem.Name), m.DiscRemoveMemberBody(), m.CommonRemove(), func() {
					q.discCall("discussion.member.remove", map[string]any{"member": mem.ID})
				})
			}
		}
	}
	row.Children(func() {
		// 与首行 MinHeight(miniBox()) 光学居中对齐
		a.ensureRolesLoaded()
		a.memberRoleAvatar(mem.BotID, mem.Agent, iconSize).Style(style.Margin(2, 0, 0, 0))
		ui.Column().Style(style.Gap(4), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.MinHeight(miniBox())).Children(func() {
				bodyText(mem.Name, style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
				status, statusColor, glyph := "", style.Palette.TextMuted, ""
				live, hasLive := d.live[mem.Worker]
				switch {
				case !d.mine(mem.Owner):
					status = m.CollabOffline()
					if d.online(mem.Owner) {
						status, statusColor = m.CollabOnline(), p.sage
					}
				case mem.Paused != "":
					status, statusColor = m.DiscMemberPaused(), p.honey
				case mem.TaskID == "":
					// 懒启动或空闲回收后静默待命，不展示「未启动」干扰词
				case hasLive && live == "gone":
					status, statusColor = m.DiscExecBlocked(), p.honey
				case hasLive:
					status, glyph = sessionStatusText(m, live), live
				case mem.Terminal != nil && mem.Terminal.AgentState != nil:
					status, glyph = sessionStatusText(m, mem.Terminal.AgentState.Status), mem.Terminal.AgentState.Status
				}
				if glyph == agent.StatusWaiting {
					statusColor = p.honey
				}
				if glyph == agent.StatusWorking || glyph == agent.StatusWaiting || glyph == agent.StatusStarting {
					statusGlyph(glyph, fsSmall)
				}
				if status != "" {
					smallText(status, statusColor, style.NoShrink(true))
				}
				ui.Spacer()
				// 悬停或更多菜单展开期间保持快捷 @ 与菜单锚点挂载，防止指针移入弹出菜单时菜单卸载
				ui.Show(func() bool { return showRowBg() && d.writable() }, func() {
					if d.canUse(mem) {
						pressable(iconButtonSized(iconAt, m.DiscMention(), miniBox(), fsSmall)).OnClick(func() {
							a.disc.addTarget(mem.ID, discMaxTargets)
							a.disc.answerQ = ""
							a.markDirty()
						})
					}
					more := pressable(iconButtonSized(iconMore, m.DiscMore(), miniBox(), fsSmall))
					menuButton(more, memberMenu)
					moreSt := menuStateOf(more)
					ui.Watch(func() bool { return moreSt.openGenSig.Get() != 0 }, func(v, _ bool) { memMenuOpen.Set(v) })
					ui.OnCleanup(func() { memMenuOpen.Set(false) })
				})
			})
			if mem.Role != "" && !(d.info.BotID != "" && strings.TrimSpace(mem.Role) == strings.TrimSpace(d.info.Description)) {
				mutedText(mem.Role, style.MaxLines(2), style.LineHeight(1.4))
			}
			// 1:1 机器人会话的工作区已在下方「基础」区提供可切换入口，成员行不再重复展示
			model := strings.Join(slices.DeleteFunc([]string{mem.Model, mem.Effort}, func(s string) bool { return s == "" }), " · ")
			showWS := d.info.BotID == ""
			if model != "" || !d.mine(mem.Owner) || (showWS && a.workspaceRecordLabel(m, mem.WorkspaceID, mem.WorkspaceLabel) != "") {
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					if model != "" {
						discTag(model, p.fill, style.Palette.TextMuted, style.Font(monoFont), style.MaxLines(1))
					}
					if !d.mine(mem.Owner) {
						mutedText(m.CollabOwnedBy(d.ownerName(mem.Owner)), style.MaxLines(1), style.Shrink(1))
					} else if showWS {
						if ws := a.workspaceRecordLabel(m, mem.WorkspaceID, mem.WorkspaceLabel); ws != "" {
							ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() {
								styledIcon(iconBranch, fsSmall, p.faint)
								mutedText(ws, style.Font(monoFont), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
							})
						}
					}
				})
			}
			if s := accessSummary(m, d, mem); s != "" {
				mutedText(s, style.MaxLines(2), style.LineHeight(1.4))
			}
			if d.mine(mem.Owner) && mem.TaskID != "" && mem.WorkerConfig != 0 && mem.WorkerConfig != mem.ConfigVersion {
				smallText(m.DiscConfigPending(), p.honey, style.LineHeight(1.45))
			}
		})
	})
	if !d.writable() {
		return
	}
	contextMenu(row, memberMenu)
}

// sessionStatusText 是成员 worker 的 agent 状态写成文字。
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

// discBasicInfoSection 在右侧「会话」详情栏底部补齐当前会话与机器人的结构化基础信息：
// 引擎/模型、权限档位、关联工作项目（机器人会话支持原地点击切换）、飞书渠道、挂载技能与安全边界。
func (a *app) discBasicInfoSection(d *discDetail, members []discMember, archived bool) {
	if d.info.BotID == "" && !d.info.Lark {
		return
	}
	_, p := curPalette()
	m := L()
	botID := d.info.BotID
	var primary *discMember
	for i := range members {
		if botID != "" && members[i].BotID == botID {
			primary = &members[i]
			break
		}
	}
	if primary == nil && len(members) == 1 {
		primary = &members[0]
		if botID == "" && primary.BotID != "" {
			botID = primary.BotID
		}
	}
	var role *store.Bot
	if botID != "" && d.hostRole() {
		a.ensureRolesLoaded()
		role = a.findGlobalRole(botID)
	}
	if a.loaded {
		a.ensureLarkLoaded()
	}

	// 汇总引擎、模型、思考深度与权限档位
	agentName, modelName, effortName, perm := "", "", "", ""
	if primary != nil {
		agentName, modelName, effortName, perm = primary.Agent, primary.Model, primary.Effort, primary.Permission
	}
	if role != nil {
		if agentName == "" {
			agentName = role.Agent
		}
		if modelName == "" {
			modelName = role.Model
		}
		if effortName == "" {
			effortName = role.Effort
		}
		if perm == "" {
			perm = role.Permission
		}
	}
	wsLabel := ""
	if primary != nil {
		wsLabel = a.workspaceRecordLabel(m, primary.WorkspaceID, primary.WorkspaceLabel)
	}
	if wsLabel == "" {
		wsLabel = a.botChatWorkspaceDisplay(m, d.info)
	}
	larkLabel := ""
	if d.info.Lark {
		for _, lb := range a.lark.bots {
			if lb.ID == d.info.LarkBotID {
				larkLabel = cmp.Or(lb.Name, lb.Profile)
				break
			}
		}
		if larkLabel == "" {
			if d.info.LarkChatType == "group" {
				larkLabel = m.BotsLarkGroupBadge()
			} else {
				larkLabel = m.BotsLarkDmBadge()
			}
		}
	} else if botID != "" {
		for _, lb := range a.lark.bots {
			if !lb.IsUserMode() && lb.TargetBotID == botID && lb.Enabled {
				larkLabel = cmp.Or(lb.Name, lb.Profile)
				break
			}
		}
	}
	canSwitchWS := !archived && d.hostRole() && d.info.BotID != "" && len(a.workspaces) > 0
	hasWritePaths := role != nil && len(role.WritePaths) > 0 && perm != store.BotPermReadOnly
	hasHosts := role != nil && len(role.ReadOnlyHosts) > 0
	hasScripts := role != nil && len(role.TrustedScripts) > 0

	if agentName == "" && perm == "" && wsLabel == "" && larkLabel == "" && !hasWritePaths && !hasHosts && !hasScripts {
		return
	}

	hline()
	ui.Column().Key("disc-basic-info").Style(style.Gap(12)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			cardTitle(m.BotsEditTabBase()).Style(style.Grow(1))
			if botID != "" && d.hostRole() {
				pressable(iconButtonSized(iconSettings, m.BotsManageMenu(), compactBox(), smallIcon())).OnClick(func() {
					a.openRolesWindowToRole(botID)
				})
			}
		})

		infoRow := func(label string, val func()) {
			ui.Row().Style(style.MinHeight(sz(24)), style.Gap(12), style.Align(style.Center)).Children(func() {
				mutedText(label, style.SingleLine(true), style.NoShrink(true))
				ui.Spacer()
				val()
			})
		}

		tagBlock := func(label string, items []string, mono bool) {
			ui.Column().Style(style.Gap(6)).Children(func() {
				mutedText(label, style.SingleLine(true))
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					const maxShown = 6
					for i := range min(len(items), maxShown) {
						tx := smallText(items[i], style.Palette.Text, style.Padding(2, 6), style.Radius(rSmall), style.Background(p.wash), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(items[i])
						if mono {
							tx.Style(style.Font(monoFont))
						}
					}
					if len(items) > maxShown {
						discTag(fmt.Sprintf("+%d", len(items)-maxShown), p.wash, style.Palette.TextMuted, style.FontFeatures("tnum"), style.SingleLine(true))
					}
				})
			})
		}

		// 与上方「详情」「成员」保持同一平铺 Inspector 节奏，不再额外套深灰底框
		ui.Column().Style(style.Gap(8)).Children(func() {
			if agentName != "" || modelName != "" {
				infoRow(m.BotsAgentLabel(), func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() {
						if agentName != "" {
							agentTile(agentName, smallIcon())
						}
						parts := slices.DeleteFunc([]string{agentTitle(agentName), modelName, effortName}, func(s string) bool { return s == "" })
						smallText(strings.Join(parts, " · "), style.Palette.Text, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					})
				})
			}
			if perm != "" {
				infoRow(m.BotsPermLabel(), func() { rolePermBadge(m, perm) })
			}
			if wsLabel != "" || canSwitchWS {
				label := cmp.Or(wsLabel, m.BotsWorkspaceAutoOption())
				drawWS := func(withCaret bool) {
					styledIcon(iconBranch, fsSmall, p.faint)
					smallText(label, style.Palette.Text, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					if withCaret {
						styledIcon(iconDown, fsSmall, p.faint)
					}
				}
				infoRow(m.DiscProject(), func() {
					if canSwitchWS {
						btn := ui.Row().Key("disc-info-ws").Style(
							style.Padding(2, 6), style.Gap(4), style.Radius(rSmall), style.Align(style.Center), style.Shrink(1), style.MinWidth(0),
							style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
						).Role(ui.RoleButton).Label(label).Tooltip(m.BotsSwitchWorkspace()).Focusable()
						btn.Children(func() { drawWS(true) })
						defWS := ""
						if role != nil {
							defWS = role.DefaultWorkspaceID
						}
						menuButton(btn, func(pm *popMenu) {
							a.populateBotWorkspaceMenu(pm, m, d.info.WorkspaceID, defWS, false, func(wsID string) {
								a.switchBotChatWorkspace(d.key, wsID)
							})
						})
					} else {
						ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() { drawWS(false) })
					}
				})
			}
			if larkLabel != "" {
				infoRow(m.LarkTitle(), func() {
					ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() {
						larkIcon(smallIcon()-2, larkLabel)
						smallText(larkLabel, style.Palette.Text, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					})
				})
			}
			if hasWritePaths {
				tagBlock(m.BotsWritePathsLabel(), role.WritePaths, true)
			}
			if hasHosts {
				tagBlock(m.BotsReadOnlyHostsLabel(), role.ReadOnlyHosts, true)
			}
			if hasScripts {
				tagBlock(m.BotsTrustedScriptsLabel(), role.TrustedScripts, true)
			}
		})
	})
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
		ui.Column().Style(style.Padding(8), style.Gap(2)).Children(func() {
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
						who = d.personName(hit.AuthorID, hit.AuthorName)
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

func (a *app) openNewDiscussion() {
	if owner := a.windowOwner(); owner != nil {
		if owner.views != nil && a != owner {
			if owner.host != nil {
				owner.host.prepareLocalReturn()
			}
			owner.views.show(owner.viewID)
		}
		a = owner
	}
	b := &a.disc
	b.newOpen, b.newTitle, b.newDesc = true, "", ""
	b.newMode, b.newWorktree = 0, "discuss-"+randomSuffix()
	b.newClient, b.newBusy = fmt.Sprintf("c_%x", time.Now().UnixNano()), false
	if w := a.workspace(a.lastWS); w != nil {
		if p := a.projectOf(w); p != nil {
			b.newProj, b.newWS = p.Name, w.Label
		}
	}
	if b.newProj == "" && len(a.projects) > 0 {
		b.newProj = a.projects[0].Name
	}
	a.markDirty()
	if a.win == nil {
		// 无窗口测试可能在 openNewDiscussion 返回后继续改写弹窗字段，补排一次帧前刷新以便下一帧同步可见。
		a.update(func() {})
	}
}

func (a *app) projectByName(name string) *project {
	for i := range a.projects {
		if a.projects[i].Name == name {
			return &a.projects[i]
		}
	}
	return nil
}

func discLabeledField(label string, body func()) {
	ui.Column().Style(style.Gap(6)).Children(func() {
		if label != "" {
			mutedText(label)
		}
		body()
	})
}

func (a *app) discWorkspacePicker(m locales.Messages, isGit bool, mode *int, worktreeSig *ui.Signal[string], ws *string, wsList []workspace, label, segLabel, existingNote string) {
	discLabeledField(label, func() {
		if isGit {
			segmented(mode, segLabel, m.DiscExistingWorkspace(), m.DiscNewWorktree()).OnChange(a.markDirty)
		}
		if isGit && *mode == 1 {
			fieldInputSig(worktreeSig, m.TasksBranchPlaceholder())
		} else {
			chooseWorkspaceTitle(ws, a.workspaceChoices(m, wsList), a.markDirty)
			if existingNote != "" {
				mutedText(existingNote, style.LineHeight(1.45))
			}
		}
	})
}

func (a *app) newDiscussionDialog() {
	b := &a.disc
	openSig := a.dialogOpenSig(&b.newOpen)
	anchoredDialog(openSig, 0.09, func(panel ui.Element) {
		panel.Key("new-discussion-dialog")
		needFocus := true
		a.reactive(func() {
			if !b.newOpen {
				return
			}
			m := L()
			titleSig := ptrSignal(&b.newTitle, nil)
			worktreeSig := ptrSignal(&b.newWorktree, nil)
			ui.Column().Style(style.Width(460), style.MaxWidth(style.Percent(100)), style.Gap(12), style.Shrink(1), style.MinHeight(0)).Children(func() {
				titleText(m.DiscNewTitle(), fsTitle).Style(style.NoShrink(true))
				p := a.projectByName(b.newProj)
				isGit := p != nil && p.Kind == "git"
				if !isGit {
					b.newMode = 0
				}
				ui.ScrollView().Style(style.Shrink(1), style.MinHeight(0)).Children(func() {
					ui.Column().Style(style.Gap(12), style.Padding(2, 0)).Children(func() {
						titleIn := fieldInputSig(titleSig, m.DiscTitlePlaceholder()).Key("disc-new-title")
						if needFocus {
							needFocus = false
							titleIn.AutoFocus()
						}
						fieldArea(&b.newDesc, m.DiscDescPlaceholder(), 72).Key("disc-new-desc")
						discLabeledField(m.DiscProject(), func() {
							a.projectSelect(&b.newProj, func() { b.newWS, b.newMode = "", 0; a.markDirty() })
						})
						if p != nil {
							workspaces := a.byProject[p.ID]
							if len(workspaces) > 0 && !slices.ContainsFunc(workspaces, func(w workspace) bool { return w.Label == b.newWS }) {
								b.newWS = workspaces[0].Label
							}
							a.discWorkspacePicker(m, isGit, &b.newMode, worktreeSig, &b.newWS, workspaces, m.DiscDefaultWorkspace(), m.DiscDefaultWorkspace(), "")
						}
					})
				})
				ready := func() bool {
					return strings.TrimSpace(titleSig.Get()) != "" && p != nil && (b.newMode == 0 || strings.TrimSpace(worktreeSig.Get()) != "")
				}
				dialogFooter(m.CommonCancel(), func() {
					b.newOpen, b.newBusy = false, false
					openSig.Set(false)
					a.markDirty()
				}, func() {
					pressable(accentButton(m.DiscCreate()).Disabled(func() bool { return !ready() || b.newBusy })).OnClick(func() {
						if !ready() || b.newBusy {
							return
						}
						b.newBusy = true
						clientID := b.newClient
						params := map[string]any{"title": strings.TrimSpace(b.newTitle), "description": strings.TrimSpace(b.newDesc), "project": p.ID, "clientId": clientID}
						if isGit && b.newMode == 1 {
							params["worktree"] = strings.TrimSpace(b.newWorktree)
						} else if w := a.workspaceByLabel(b.newWS); w != nil {
							params["workspace"] = w.ID
						}
						q := a.discussionRequest()
						go func() {
							var d discSummary
							err := q.call("discussion.create", params, &d, 30*time.Second)
							if err != nil {
								q.update(func() {
									if q.app.disc.newClient == clientID {
										q.app.disc.newBusy = false
									}
								})
								return
							}
							q.refresh()
							q.update(func() {
								if q.app.disc.newClient == clientID {
									q.app.disc.newOpen, q.app.disc.newBusy = false, false
								}
								q.app.openDiscussion(d.Key)
							})
						}()
						a.markDirty()
					})
				})
			})
		})
	})
}

func (a *app) editDiscussionDialog() {
	b := &a.disc
	f := &b.edit
	openSig := a.dialogOpenCondSig(func() bool { return f.open && b.d != nil }, func() {
		f.open = false
	})
	ui.Dialog(openSig, func(_ ui.Element) {
		needFocus := true
		a.reactive(func() {
			if !f.open || b.d == nil {
				return
			}
			m := L()
			d := b.d
			isBotOrLark := d.info.BotID != "" || d.info.Lark
			titleSig := ptrSignal(&f.title, nil)
			ui.Column().Style(style.Width(460), style.Gap(12)).Children(func() {
				titleText(m.DiscEditTitle(), fsTitle)
				titleIn := fieldInputSig(titleSig, m.DiscTitlePlaceholder()).Key("disc-edit-title")
				if needFocus {
					needFocus = false
					titleIn.AutoFocus()
				}
				if !isBotOrLark {
					fieldArea(&f.desc, m.DiscDescPlaceholder(), 72).Key("disc-edit-desc")
					discLabeledField(m.DiscDefaultWorkspace(), func() {
						wsList := a.byProject[d.info.ProjectID]
						chooseWorkspaceTitle(&f.ws, a.workspaceChoices(m, wsList), a.markDirty)
					})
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
						params := map[string]any{"discussion": d.key, "title": strings.TrimSpace(f.title)}
						if isBotOrLark {
							params["description"] = d.info.Description
							if d.info.WorkspaceID != "" {
								params["workspace"] = d.info.WorkspaceID
							}
						} else {
							params["description"] = strings.TrimSpace(f.desc)
							if w := a.workspaceByLabel(f.ws); w != nil {
								params["workspace"] = w.ID
							}
						}
						go a.discussionRequest().discCall("discussion.update", params)
						a.markDirty()
					})
				})
			})
		})
	})
}

func (a *app) openMemberForm(d *discDetail, id string) {
	f := memberForm{open: true, id: id, ws: a.wsLabel(cmp.Or(d.info.WorkspaceID, a.projectMain(d.info.ProjectID))), client: fmt.Sprintf("c_%x", time.Now().UnixNano())}
	choices := a.discussionAgentChoices()
	if mem := d.member(id); mem != nil {
		f.name, f.role, f.roleID, f.permission, f.model, f.effort, f.ws = mem.Name, mem.Role, mem.BotID, mem.Permission, mem.Model, mem.Effort, mem.WorkspaceLabel
		f.agent = mem.Agent
		switch mem.Access {
		case "":
		case "all":
			f.access = 1
		default:
			f.access, f.people = 2, map[string]bool{}
			for _, fp := range strings.Split(mem.Access, ",") {
				f.people[fp] = true
			}
		}
	} else {
		// 默认名字是 agent 名加序号，同一家可以有多个成员
		f.name = memberDefaultName(d, choices, 0)
		if len(choices) > 0 {
			f.agent = choices[0]
		}
	}
	f.worktree = "discuss-" + randomSuffix()
	a.disc.form = f
	if agentCanConfigureModel(f.agent) && a.modelsSupported() {
		a.ensureAgentModels(f.agent, false)
	}
	a.markDirty()
}

// submitMemberForm 提交成员表单：成功才关掉；失败留着表单和请求 ID，报错在错误条上，用户可以原样重试。
func (q discussionRequest) submitMemberForm(method string, params map[string]any, client string) {
	a := q.app
	err := q.call(method, params, nil, 30*time.Second)
	q.update(func() {
		if f := &a.disc.form; f.client == client {
			f.busy = false
			if err == nil && f.content() == f.sent {
				f.open = false
			}
		}
	})
	q.refresh()
}

func memberDefaultName(d *discDetail, choices []string, i int) string {
	if i >= len(choices) {
		return ""
	}
	base := agentTitle(choices[i])
	n := 1
	for _, m := range d.members {
		if m.Agent == choices[i] {
			n++
		}
	}
	if n == 1 {
		return base
	}
	return fmt.Sprintf("%s %d", base, n)
}

func (a *app) memberDialog() {
	b := &a.disc
	f := &b.form
	openSig := a.dialogOpenCondSig(func() bool { return f.open && b.d != nil }, func() {
		f.open = false
	})
	anchoredDialog(openSig, 0.06, func(panel ui.Element) {
		panel.Key("disc-member-dialog")
		needFocus := true
		a.reactive(func() {
			if !f.open || b.d == nil {
				return
			}
			m := L()
			d := b.d
			editing := d.member(f.id)
			nameSig := ptrSignal(&f.name, nil)
			worktreeSig := ptrSignal(&f.worktree, nil)
			ui.Column().Style(style.Width(480), style.MaxWidth(style.Percent(100)), style.Gap(12), style.Shrink(1), style.MinHeight(0)).Children(func() {
				title := m.DiscAddMemberTitle()
				if editing != nil {
					title = m.DiscEditMemberTitle()
				}
				titleText(title, fsTitle).Style(style.NoShrink(true))
				choices := a.discussionAgentChoices()
				// 成员现在用的 agent 停用了或没检测到时也列出来：只改职责、名字时不悄悄换掉它
				if editing != nil && editing.Agent != "" && !slices.Contains(choices, editing.Agent) {
					choices = append(choices, editing.Agent)
				}
				// 可选列表变了（检测完、停用了一家）时选中的那家不见了：退到第一个，并显示出来
				if len(choices) > 0 && !slices.Contains(choices, f.agent) {
					f.agent = choices[0]
				}
				isGit := false
				for _, p := range a.projects {
					if p.ID == d.info.ProjectID && p.Kind == "git" {
						isGit = true
					}
				}
				// 提交了还没结果时不能改：成功只关掉发出去的那份，不会关掉没发出去的修改
				wsChoices := a.byProject[d.info.ProjectID]
				if d.info.Mirror {
					// 加入的讨论：工作区在这台电脑上任选，只存本机
					wsChoices = nil
					for _, p := range a.projects {
						wsChoices = append(wsChoices, a.byProject[p.ID]...)
					}
					if f.ws == "" && len(wsChoices) > 0 {
						f.ws = wsChoices[0].Label
					}
				}
				ui.ScrollView().Style(style.Shrink(1), style.MinHeight(0)).Children(func() {
					ui.Column().Style(style.Gap(12), style.Padding(2, 0)).Disabled(f.busy).Children(func() {
						if editing == nil && a == a.windowOwner() {
							a.ensureRolesLoaded()
							choicesCopy := slices.Clone(choices)
							wsChoicesCopy := slices.Clone(wsChoices)
							discLabeledField(m.GroupChatRoleFromLibrary(), func() {
								roleEscaped := a.roleSelectButton(roleSelectOpts{
									key:       "member-role-tpl-picker",
									curBotID:  f.roleID,
									allowNone: true,
									noneLabel: m.BotsModalTemplateNone(),
									fullWidth: true,
									bordered:  true,
									showPerm:  true,
									disabled:  f.busy,
									onSelect: func(roleID string) {
										if roleID == "" {
											f.roleID, f.permission = "", ""
											a.markDirty()
											return
										}
										rc := a.findGlobalRole(roleID)
										if rc == nil {
											return
										}
										f.roleID, f.name, f.role, f.permission = rc.ID, rc.Name, rc.Description, rc.Permission
										if rc.Agent != "" && slices.Contains(choicesCopy, rc.Agent) {
											f.agent, f.model, f.effort, f.modelLabel = rc.Agent, rc.Model, rc.Effort, ""
											if agentCanConfigureModel(f.agent) && a.modelsSupported() {
												a.ensureAgentModels(f.agent, false)
											}
										} else if rc.Agent == "" {
											f.model, f.effort, f.modelLabel = "", "", ""
										}
										if rc.DefaultWorkspaceID != "" {
											for _, wc := range wsChoicesCopy {
												if wc.ID == rc.DefaultWorkspaceID {
													f.ws, f.mode = wc.Label, 0
													break
												}
											}
										}
										a.markDirty()
									},
								})
								if roleEscaped {
									f.open = true
									ui.Current().Post(func() { openSig.Set(true) })
								}
							})
						}
						if len(choices) == 0 {
							bodyText(m.TasksNoAgents(), style.TextColor(style.Palette.TextMuted))
						} else {
							pickerEscaped := a.agentModelPicker(agentModelPickerOpts{
								key:       "disc-agent-model",
								label:     m.DiscAgent(),
								choices:   choices,
								curAgent:  f.agent,
								curPref:   agentLaunchPref{Model: f.model, ModelLabel: f.modelLabel, Effort: f.effort},
								fullWidth: true,
								hideFast:  true,
								disabled:  f.busy,
								onSelect: func(ag string, pref agentLaunchPref, _, _, _, _ bool) {
									changedAgent := ag != f.agent
									f.agent = ag
									f.model, f.modelLabel, f.effort = pref.Model, pref.ModelLabel, pref.Effort
									if changedAgent && editing == nil {
										if idx := slices.Index(choices, ag); idx >= 0 {
											f.name = memberDefaultName(d, choices, idx)
										}
									}
									a.markDirty()
								},
							})
							if pickerEscaped {
								f.open = true
								ui.Current().Post(func() { openSig.Set(true) })
							}
						}
						nameIn := fieldInputSig(nameSig, m.DiscMemberNamePlaceholder()).Key("disc-member-name")
						if needFocus {
							needFocus = false
							nameIn.AutoFocus()
						}
						fieldArea(&f.role, m.DiscRolePlaceholder(), 56).Key("disc-member-role")
						if agentCanConfigureModel(f.agent) && !a.modelsSupported() {
							ui.Row().Style(style.Gap(8)).Children(func() {
								ui.Box().Style(style.Grow(1), style.Basis(0)).Children(func() { fieldInput(&f.model, m.DiscModelPlaceholder()) })
								ui.Box().Style(style.Grow(1), style.Basis(0)).Children(func() { fieldInput(&f.effort, m.DiscEffortPlaceholder()) })
							})
						}
						note := ""
						switch {
						case d.info.Mirror:
							note = m.CollabLocalWorkspaceNote()
						case !isGit:
							note = m.DiscNoGitNote()
						}
						a.discWorkspacePicker(m, isGit, &f.mode, worktreeSig, &f.ws, wsChoices, "", m.DiscWorkDir(), note)
						if d.collab != nil {
							a.memberAccessField(d, f)
						}
						if editing != nil && editing.TaskID != "" {
							ui.Column().Style(style.Gap(6)).Children(func() {
								ui.Checkbox(ptrSignal(&f.applyNow, a.markDirty), m.DiscApplyNow()).Key("apply-now")
								mutedText(m.DiscApplyNowNote(), style.LineHeight(1.45))
							})
						}
					})
				})
				ready := func() bool {
					return len(choices) > 0 && strings.TrimSpace(nameSig.Get()) != "" && (f.mode == 0 || strings.TrimSpace(worktreeSig.Get()) != "") &&
						(f.access != 2 || f.accessValue() != "")
				}
				dialogFooter(m.CommonCancel(), func() { f.open = false; openSig.Set(false); a.markDirty() }, func() {
					verb := m.DiscAddMember()
					if editing != nil {
						verb = m.CommonSave()
					}
					pressable(accentButton(verb).Disabled(func() bool { return !ready() || f.busy })).OnClick(func() {
						if !ready() || f.busy {
							return
						}
						f.busy, f.sent = true, f.content()
						modelName, effortName := strings.TrimSpace(f.model), strings.TrimSpace(f.effort)
						if agentCanConfigureModel(f.agent) && a.modelsSupported() {
							lm := a.resolvedPrefModel(f.agent, agentLaunchPref{Model: f.model, Effort: f.effort})
							modelName, effortName = lm.Name, lm.Effort
						}
						params := map[string]any{"discussion": d.key, "name": strings.TrimSpace(f.name), "role": strings.TrimSpace(f.role),
							"agent": f.agent, "model": modelName, "effort": effortName}
						if f.roleID != "" {
							params["botId"] = f.roleID
						}
						if f.permission != "" {
							params["permission"] = f.permission
						}
						if d.collab != nil {
							params["access"] = f.accessValue()
						}
						if f.mode == 1 && isGit {
							params["worktree"] = strings.TrimSpace(f.worktree)
						} else if w := a.workspaceByLabel(f.ws); w != nil {
							params["workspace"] = w.ID
						}
						method := "discussion.member.add"
						if editing != nil {
							method = "discussion.member.update"
							params["member"] = editing.ID
							params["applyNow"] = f.applyNow
						} else {
							params["clientId"] = f.client
						}
						go a.discussionRequest().submitMemberForm(method, params, f.client)
						a.markDirty()
					})
				})
			})
		})
	})
}
