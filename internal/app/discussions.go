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
	"slices"
	"strings"
	"time"
	"unicode"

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
	LarkBotID, LarkChatID, LarkChatType                                                              string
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
	ConfigVersion, Rev                                                                                                                      int64
	Confirmed, Terminal                                                                                                                     bool
	ContextLen, Acked, TraceCount                                                                                                           int
	CreatedAt                                                                                                                               time.Time
	StartedAt, EndedAt                                                                                                                      *time.Time
	Owner                                                                                                                                   string
}

type discList struct {
	Seq   int64
	Items []discSummary
	Self  string // 本机安装身份：别人 @ 了你时发通知
}

type discPerm struct {
	ID        string    `json:"id"`
	ExecID    string    `json:"execId"`
	Worker    string    `json:"worker"`
	Member    string    `json:"member"`
	Agent     string    `json:"agent"`
	Tool      string    `json:"tool"`
	Summary   string    `json:"summary"`
	RuleLabel string    `json:"ruleLabel,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

type discView struct {
	Discussion  discSummary
	Members     []discMember
	Messages    []discMessage
	Executions  []discExec
	Key         []discMessage
	More        bool
	MoreAfter   bool
	Delta       bool
	Live        map[string]string       // worker 终端 ID → agent 状态，"gone" 是终端不在了
	Progress    map[string]discProgress // 活跃执行的实时进度（仅本机拥有）
	Permissions []discPerm              // 活跃 worker 上挂起等待审批的工具权限请求（仅本机拥有）
	Collab      *discCollab             // 局域网协作的状态：分享的、加入的讨论才有，每次都带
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

// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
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
	moreAfter bool
	rev       int64
	md        map[string][]mdBlock    // 消息 ID → 解析好的 Markdown（正文不会改，解析一次），跟着窗口回收
	live      map[string]string       // worker 终端的实时状态，每次轮询都换
	progress  map[string]discProgress // 本机活跃执行的实时进度，每次轮询都换
	perms     []discPerm              // 本机活跃 worker 上挂起等待裁决的权限请求，每次轮询都换
	collab    *discCollab             // 局域网协作的状态：分享的、加入的讨论才有，每次都带
	scroll    ui.ScrollState          // 每个群聊独立的滚动状态，防止分屏双群聊共用 Handle 或切焦点跳顶
	list      ui.ListState            // 消息区虚拟列表状态（按群聊独立保持，仅构建可见区消息）
	listReady bool                    // 是否已完成首帧 FollowEnd 初始化
	follow    bool                    // 停在底部：新消息来了跟着滚（按群聊独立保持）
	seen      int64                   // 该群聊看过的最新序号（按群聊独立计算未读气泡）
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

// merge 把增量并进来：消息按 ID 替换或按序号插入，执行、成员按 ID 替换，关键消息跟着消息的标记增减。
func (d *discDetail) merge(v discView) {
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
}

func newDiscDetail(v discView) *discDetail {
	d := &discDetail{key: v.Discussion.Key, info: v.Discussion, msgs: v.Messages, members: v.Members, keyMsgs: v.Key, more: v.More,
		moreAfter: v.MoreAfter, rev: v.Discussion.Rev, execs: map[string]discExec{}, md: map[string][]mdBlock{}, live: v.Live, progress: v.Progress, perms: v.Permissions, collab: v.Collab,
		follow: true}
	for _, x := range v.Executions {
		d.execs[x.ID] = x
	}
	return d
}

// stickBottom 回到底部并跟随新消息（整页换上、发出消息、回答之后、跳到最新）：位置和跟随一起设，
// 不然往上翻着时会被当成用户离开了底部。
func (b *discBoard) stickBottom() {
	if b.d != nil {
		b.d.follow, b.d.scroll.Y = true, math.MaxFloat32
		b.d.list.ScrollToEnd()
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
	drafts        map[string]discDraft
	focusInput    string // 切回群聊标签时一次性把键盘焦点交给对应群聊输入框
	enterSendKey  string // 纯回车拦截后在下一帧触发对应群聊发送（避免与 Shift+Enter 换行和 @ 选人冲突）
	enterSendText string // 纯回车瞬间从 k.Text() 捕获的正文快照，防止同帧后续输入混入

	panel     bool // 右边一栏开着
	search    string
	hits      []discMessage
	searchQ   string // 已提交的搜索词
	searchSeq uint64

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
	traceOpen map[string]bool
	traceData map[string]discExecTrace
	traceBusy map[string]bool
	traceAt   map[string]time.Time
	permBusy  map[string]bool

	// 会话内 Tab 栏（终端 / 文件 / Diff）、内嵌终端连接与右侧复用侧边栏当前页签
	tabStates   map[string]*discTabState
	termViews   map[string]*termView
	rightTab    string // ""=会话 | "files"=文件 | "history"=历史 | "skills"=技能
	focusTermID string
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
	if p.list != nil {
		a.discSeq.Store(p.list.Seq)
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
		if len(b.details) > 0 {
			live := make(map[string]bool, len(b.list))
			for _, s := range b.list {
				live[s.Key] = true
			}
			for k := range b.details {
				if !live[k] {
					delete(b.details, k)
				}
			}
		}
		if b.sel != "" && a.discussion(b.sel) == nil {
			b.sel, b.d = "", nil
			a.setWantedDisc("", 0)
		}
		if isDiscKey(a.selected) && a.discussion(discRoomKey(a.selected)) == nil {
			a.closeBoard()
		}
	}
	// 发出之后意图换过了（跳到最新、换了讨论）：这份结果过期，丢掉，等下一次按新意图取
	if v := p.view; v != nil && p.key == b.sel && p.gen == a.discGen() {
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
			b.d.collab = v.Collab
		}
		if b.d != nil {
			if b.details == nil {
				b.details = map[string]*discDetail{}
			}
			b.details[b.d.key] = b.d
			if len(b.multiAnswers) > 0 {
				for _, msg := range b.d.msgs {
					if msg.Kind == "answer" && msg.Question != "" {
						delete(b.multiAnswers, msg.Question)
					}
				}
			}
			a.advanceWantedDisc(b.sel, b.d.rev, p.gen)
		}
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
	n := mygo.NewNotification(mygo.NotificationOptions{ID: "posse-disc:" + cur.Key, Title: title, Body: cur.Title, Group: "discussions"})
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

func (a *app) markDiscRead(key string, seq int64) {
	if a.state.DiscRead == nil {
		a.state.DiscRead = map[string]int64{}
	}
	if a.state.DiscRead[key] >= seq {
		return
	}
	a.state.DiscRead[key] = seq
	a.saveState()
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
		tabStates: b.tabStates, termViews: b.termViews, rightTab: b.rightTab}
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
func (a *app) discCounts() (questions, unread int) {
	for _, s := range a.disc.list {
		if s.Status == "archived" || !isBotSidebarSummary(s) {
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

// discContentBody 是机器人/讨论会话的全高双栏布局（与工作区 main + filesPanel 同构）：
// 左列为顶栏 + 正文，右栏通顶与工作区文件栏共用一套 titleHeight 顶栏与右上角固定开关按钮。
func (a *app) discContentBody(d *discDetail, discWS *workspace, roomKey string) {
	c := ui.Current()
	b, m := &a.disc, L()
	p := colors(c.Theme())
	// TODO(mygo 1.0): .Background(p.card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	body := ui.Row().Key("disc-body-"+roomKey).Style(style.Grow(1), style.MinHeight(0), style.Align(style.Stretch), style.Background(p.card), style.Overflow(style.Clip))
	w := body.LayoutBounds().W
	if w <= 0 {
		// 新挂载时尚无布局宽度，下一帧再按真实宽度决定消息区是否被右侧栏覆盖（避免首帧误标已读）。
		// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
		c.AnimationFrame()
		return
	}
	maxWidth := min(float32(filesPanelMax), w-discMinMessages())
	compact := maxWidth < filesPanelMin
	// 纯只读互斥兜底：工作区文件栏开着时不展开群聊详情栏，杜绝渲染期写盘与同屏双右栏
	panelOpen := b.panel && d != nil && !a.filesPanelOpen()
	open := float32(0)
	if panelOpen {
		open = 1
	}
	// TODO(mygo 1.0): animations keyed on an element are gone: make an animated value once (ui.AnimateTo, ui.Spring) or animate the element's style with ui.Animate(…)
	raw := body.AnimateTo("details", open, panelSlideAnim)
	shown := panelSlideProgress(raw)
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	drag := ui.Local(body, "resize", func() rightPanelDrag { return rightPanelDrag{} })
	resizable := panelOpen && shown >= 0.99 && !compact
	if !resizable {
		*drag = rightPanelDrag{}
	}
	body.Children(func() {
		width := w
		if !compact {
			preferred := cmp.Or(drag.width, a.state.DiscPanelWidth, float32(discPanelDefault))
			width = min(max(preferred, filesPanelMin), maxWidth)
		}
		slotW := panelSlotWidth(width, shown)
		hasPanel := d != nil && (panelOpen || slotW > 0)
		covered := compact && hasPanel
		// 开关始终固定在右上角（与工作区 filesPanelButton 同位），左列顶栏按右栏当前槽宽连续互补留位。
		rightReserve := float32(0)
		if d != nil {
			if compact {
				rightReserve = buttonBox()
			} else {
				rightReserve = max(0, buttonBox()-slotW)
			}
		}

		// 左列：顶栏 + 正文（加载中或消息流/子 Tab）
		ui.Column().Key("disc-main-col").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Overflow(style.Clip)).IgnoreInput(covered && panelOpen).Children(func() {
			a.discTopBar(d, discWS, roomKey, rightReserve)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if d == nil {
				ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Text(m.CommonLoading()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
				})
				return
			}
			if covered && shown >= 1 && panelOpen {
				return
			}
			st := a.discTabsFor(d.key)
			a.syncDiscLiveWorkerTabs(d, st)
			a.pruneDiscSubTabs(d.key, st)
			subTab, hasSub := a.activeDiscSubTab(st)
			ui.Row().Key("disc-main-area").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Align(style.Stretch)).IgnoreInput(covered && panelOpen).Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if hasSub {
					// 切到终端或文件子 Tab 时立即作废未消费的回车发送标记，防止回到对话时延后误发
					a.disc.enterSendKey = ""
					a.disc.enterSendText = ""
					ui.Column().Key("disc-sub-pane").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
						a.discSubTabBody(d, subTab)
					})
				} else {
					ui.Column().Key("disc-thread").Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
						a.discDetailView(d, !covered)
					})
				}
			})
		})

		// 右侧栏：与工作区文件栏一致的全高停靠抽屉（顶栏同高 + 统一图标页签）
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if hasPanel {
			if compact {
				// TODO(mygo 1.0): .Right(-(1 - shown) * width) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Right(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Width(width) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				outer := ui.Box().Key("disc-details-pane").Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(-(1-shown)*width), style.Width(width), style.Overflow(style.Clip)).IgnoreInput(!panelOpen)
				if shown < 1 {
					// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
					// TODO(mygo 1.0): .BorderWidth is an attribute now: put s.BorderWidth(…) in the element's Style, given a signal or a function of the state
					outer.BorderWidth(0, 0, 0, hairline).BorderColor(p.line)
				}
				outer.Children(func() {
					a.discRightSidebar(d, discWS, width, shown, true)
				})
			} else {
				// TODO(mygo 1.0): .Width(slotW) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Key("disc-details-pane").Style(style.Width(slotW), style.NoShrink(true), style.Overflow(style.Clip)).IgnoreInput(!panelOpen).Children(func() {
					// TODO(mygo 1.0): .Width(width) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					inner := ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Left(0), style.Width(width), style.BorderColor(p.line), style.BorderWidth(0, 0, 0, hairline))
					inner.Children(func() {
						a.discRightSidebar(d, discWS, width, shown, false)
					})
				})
				if resizable {
					// TODO(mygo 1.0): rightPanelGrip no longer takes a context: give the key to the element it makes with .Key
					a.rightPanelGrip(drag, width, maxWidth, &a.state.DiscPanelWidth)
				}
			}
		}

		// 右侧栏开关始终固定在右上角（样式、高度与位置和工作区 filesPanelButton 严格一致）
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d != nil {
			ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Right(iconBarPad()), style.Height(titleHeight()), style.Padding(0, 0, hairline, 0), style.Align(style.Center)).Children(func() {
				a.discPanelButton()
			})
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
	c := ui.Current()
	t, m := c.Theme(), L()
	archived := d.info.Status == "archived"
	info := ui.Row().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(pageGap))
	// 操作按钮先占位，剩下的宽度不够时，把次要信息排到标题下方。
	w := info.LayoutBounds().W
	if w <= 0 {
		// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
		c.AnimationFrame()
	}
	stacked := w > 0 && w < discMinMessages()
	titleSize := fsTitle
	if stacked {
		titleSize = fsBody
		// TODO(mygo 1.0): .Gap is an attribute now: put s.Gap(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Justify is an attribute now: put s.Justify(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .AlignItems is an attribute now: put s.Align(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .AlignSelf is an attribute now: put s.AlignSelf(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Column is an attribute now: put s.Direction(s.Vertical) in the element's Style, given a signal or a function of the state
		info.Column().AlignSelf(style.Stretch).AlignItems(style.Stretch).Justify(style.Center).Gap(2)
	}
	info.Children(func() {
		ui.Row().Style(style.MinWidth(0), style.Shrink(1), style.Gap(8)).Children(func() {
			titleText(d.info.Title, titleSize).Style(style.LineHeight(1), style.MaxLines(1), style.Shrink(1), style.MinWidth(0)).Selectable().Tooltip(d.info.Title)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if archived && stacked {
				ui.Icon(iconArchive).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true)).Label(m.DiscArchivedBadge()).Tooltip(m.DiscArchivedBadge())
			} else if archived {
				// TODO(mygo 1.0): .Background(colors(t).fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.DiscArchivedBadge()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.Padding(2, 6), style.Radius(rSmall), style.Background(colors(t).fill), style.NoShrink(true))
			}
		})
		count := m.DiscMemberCount(len(activeMembers(d)))
		projectName := a.projectTitle(m, project{ID: d.info.ProjectID, Name: d.info.ProjectName})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if stacked && w < discHeaderMetaMin() {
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
			ui.Text(count).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.LineHeight(1), style.MaxLines(1)).Tooltip(strings.Join(tip, "\n"))
			return
		}
		details := ui.Row().Style(style.MinWidth(0), style.Gap(12), style.NoShrink(true), style.Overflow(style.ClipX))
		if !stacked {
			// TODO(mygo 1.0): .MaxWidthPercent is an attribute now: put s.MaxWidth(…) in the element's Style, given a signal or a function of the state
			details.MaxWidthPercent(50)
		}
		details.Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if d.hostRole() {
				wsLabel := projectName
				if d.info.BotID != "" {
					wsLabel = cmp.Or(a.botChatWorkspaceDisplay(m, d.info), projectName)
				}
				ui.Row().Style(style.MinWidth(0), style.Shrink(1), style.Gap(4), style.Align(style.Center), style.Overflow(style.ClipX)).Children(func() {
					ui.Icon(iconFolder).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					ui.Text(wsLabel).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.LineHeight(1), style.MaxLines(1), style.MinWidth(0), style.Shrink(1)).Tooltip(cmp.Or(d.info.ProjectPath, wsLabel))
				})
			}
			ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Icon(iconPeople).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				ui.Text(count).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.LineHeight(1), style.MaxLines(1), style.NoShrink(true))
			})
			a.collabMeta(d)
		})
	})
}

func (a *app) discPanelButton() {
	c := ui.Current()
	m := L()
	b := &a.disc
	panelOpen := b.panel && !a.filesPanelOpen()
	panelTip := m.DiscShowPanel()
	if panelOpen {
		panelTip = m.DiscHidePanel()
	}
	// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
	btn := iconButton(iconPanelRight, panelTip)
	if panelOpen {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		btn.Background(colors(c.Theme()).tint)
	}
	btn.OnClick(func() {
		a.setDiscPanel(!b.panel)
	})
}

func (a *app) discHeaderActions(d *discDetail, rightReserve float32) {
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
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		pressable(textButton(m.BotsNewChat())).OnClick(func() {
			a.resetBotDirectChat(resetBotID, d.key)
		})
	}
	// 「更多」在左、右侧详情栏开关靠最右（与文件栏开关及 macOS Inspector 习惯一致）
	// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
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
		if host && !archived && pm.Item(m.DiscEditEllipsis()).Icon(iconPencil).Chosen() {
			b.edit = discEditForm{open: true, title: d.info.Title, desc: d.info.Description, ws: a.wsLabel(d.info.WorkspaceID)}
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
	if rightReserve > 0 {
		ui.Box().Style(style.Width(rightReserve), style.NoShrink(true))
	}
}

func (a *app) setDiscPanel(open bool) {
	a.disc.panel = open
	a.state.DiscPanelHidden = !open
	a.saveState()
	if open && a.filesPanelOpen() {
		a.closeFilesPanel()
	}
}

func (a *app) discDetailView(d *discDetail, visible bool) {
	c := ui.Current()
	t, m := c.Theme(), L()
	col := ui.Column().Style(style.Grow(1), style.MinHeight(0)).Focusable()
	consumeReadOnlyFocus := func() {
		if a.disc.sel == d.key && a.disc.focusInput == d.key {
			a.disc.focusInput = ""
			// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
			col.Focus()
		}
	}
	col.Children(func() {
		ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() { a.discMessages(d, visible) })
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.info.Status == "archived" {
			consumeReadOnlyFocus()
			hline()
			ui.Row().Style(style.Padding(cardPad), style.Gap(8)).Children(func() {
				ui.Text(m.DiscArchivedNote()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.Grow(1))
				pressable(textButton(m.CommonRestore())).OnClick(func() {
					a.discArchive(d.key, false)
				})
			})
			return
		}
		if a.collabBanner(d) {
			consumeReadOnlyFocus()
			return
		}
		a.discPausedBanner(d)
		a.discPipelineHandoffBar(d)
		a.discComposer(d)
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
func (a *app) discMessages(d *discDetail, visible bool) {
	c := ui.Current()
	t, m := c.Theme(), L()
	b := &a.disc
	isCurrent := b.d != nil && b.d.key == d.key
	s := &d.scroll
	atBottom := s.MaxY <= 0 || s.Y >= s.MaxY-4
	last := int64(0)
	if len(d.msgs) > 0 {
		last = d.msgs[len(d.msgs)-1].Seq
	}
	// 跟随只看是不是正好在底：ui.List 在离开底部时自动停止 FollowEnd，滚回底部时自动恢复；
	// 首帧按 d.follow 初始化 FollowEnd，避免显式定位到顶部/指定偏移时被拉到底部；
	// 显式 stickBottom 帧（s.Y == math.MaxFloat32）不因上一帧尚未落底的 AtEnd() 瞬态清掉 d.follow。
	atEnd := s.MaxY <= 0 || s.Y >= s.MaxY-0.5
	if d.listReady {
		if s.Y == math.MaxFloat32 && !d.moreAfter {
			d.follow = true
		} else if !atEnd || !d.list.AtEnd() {
			d.follow = false
		} else if !d.moreAfter {
			d.follow = true
		}
		d.list.FollowEnd = !d.moreAfter
	} else {
		d.list.FollowEnd = d.follow && !d.moreAfter
		if !atEnd {
			d.follow = false
			d.list.FollowEnd = false
		}
	}
	if visible && atBottom && last > 0 && !d.moreAfter {
		d.seen = max(d.seen, last)
		if isCurrent && a.win != nil && a.win.IsFocused() {
			a.markDiscRead(d.key, d.info.MsgSeq)
		}
	}
	box := ui.Box().Style(style.Grow(1), style.MinHeight(0))
	if isCurrent {
		b.view = box.Bounds()
	}
	a.discThumbs.wanted = 0
	const inset = discContentInset - discMessagePadX
	msgOffset := 0
	if d.more {
		msgOffset = 1
	}
	rowCount := msgOffset + len(d.msgs)
	if d.moreAfter {
		rowCount++
	}
	if isCurrent && b.reveal != "" {
		if idx := d.msgIndex(b.reveal); idx >= 0 {
			rowIdx := msgOffset + idx
			if b.flash == b.reveal {
				d.list.ScrollTo(rowIdx, style.Center)
			} else {
				d.list.ScrollIntoView(rowIdx)
			}
			b.reveal, b.revealed = "", b.reveal
		}
	}
	box.Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if rowCount == 0 {
			ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).TrackScroll(s).Children(func() {
				ui.Column().Style(style.Padding(12, inset, 16, inset), style.Gap(16)).Children(func() {
					ui.Text(m.DiscNoMessagesHint()).Style(style.Padding(0, discMessagePadX), style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
				})
			})
		} else {
			d.list.Key = func(i int) any {
				if d.more && i == 0 {
					return "older"
				}
				mi := i - msgOffset
				if mi >= 0 && mi < len(d.msgs) {
					return d.msgs[mi].ID
				}
				return "newer"
			}
			// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
			ui.List(&d.list, rowCount, func(i int) {
				if d.more && i == 0 {
					ui.Row().Key("older").Style(style.Justify(style.Center)).Children(func() {
						label := m.DiscLoadOlder()
						if b.older {
							label = m.CommonLoading()
						}
						// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
						if pressable(textButton(label)).Clicked() && !b.older {
							a.loadOlder(d.key)
						}
					})
					return
				}
				mi := i - msgOffset
				if mi >= 0 && mi < len(d.msgs) {
					a.discMessageRow(d, d.msgs[mi])
					return
				}
				ui.Row().Key("newer").Style(style.Justify(style.Center)).Children(func() {
					label := m.DiscLoadNewer()
					if b.older {
						label = m.CommonLoading()
					}
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(textButton(label)).Clicked() && !b.older {
						a.loadNewer(d.key)
					}
				})
			}).Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(12, inset, 16, inset), style.Gap(16)).TrackScroll(s)
			d.listReady = true
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.moreAfter {
			// 看着更早的一段：新消息没接上来，给回到最新的入口
			ui.Row().Style(style.Position(style.Absolute), style.Bottom(12), style.Left(0), style.Right(0), style.Justify(style.Center)).Children(func() {
				pill := ui.Row().Key("latest-pill").Style(style.Gap(6), style.Padding(6, 12), style.Radius(full(28)), style.Align(style.Center)).Role(ui.RoleButton)
				bg := style.Palette.Accent
				// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if pill.Pressed() {
					bg = style.Palette.AccentPressed
				} else if pill.Hovered() {
					bg = style.Palette.AccentHover
				}
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
				pill.Background(pill.AnimateColor("bg", bg, hover))
				pressable(pill)
				pill.Children(func() {
					ui.Icon(iconArrowDown).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.AccentText))
					ui.Text(m.DiscJumpLatest()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.AccentText))
				})
				elevFloat(pill)
				pill.OnClick(func() {
					a.jumpLatest()
				})
			})
		} else if fresh := countAfter(d.msgs, d.seen); fresh > 0 && !atBottom {
			ui.Row().Style(style.Position(style.Absolute), style.Bottom(12), style.Left(0), style.Right(0), style.Justify(style.Center)).Children(func() {
				pill := ui.Row().Key("new-pill").Style(style.Gap(6), style.Padding(6, 12), style.Radius(full(28)), style.Align(style.Center)).Role(ui.RoleButton)
				bg := style.Palette.Accent
				// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if pill.Pressed() {
					bg = style.Palette.AccentPressed
				} else if pill.Hovered() {
					bg = style.Palette.AccentHover
				}
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				pill.Background(pill.AnimateColor("bg", bg, hover))
				pressable(pill)
				pill.Children(func() {
					ui.Icon(iconArrowDown).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.AccentText))
					ui.Text(m.DiscNewMessages(fresh)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.TextColor(style.Palette.AccentText))
				})
				elevFloat(pill)
				// TODO(mygo 1.0): this handler changes d.follow, s.Y, d.list.FollowEnd, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pill.OnClick(func() {
					// 虚拟列表底部可能存在未测高的长消息，直接通过 list.ScrollToEnd 按末尾行锚点精确落底并恢复跟随。
					d.follow, s.Y = true, math.MaxFloat32
					d.list.FollowEnd = true
					d.list.ScrollToEnd()
				})
			})
		}
	})
	if b.flash != "" && time.Since(b.flashAt) > 2*time.Second {
		b.flash = ""
	} else if b.flash != "" {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(time.Second)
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

func (a *app) discMessageRow(d *discDetail, msg discMessage) {
	c := ui.Current()
	t, m := c.Theme(), L()
	b := &a.disc
	archived := !d.writable()
	// 别人发的消息写他的名字；自己（或第一阶段房主本机）的写「你」
	other := msg.AuthorName != "" && msg.AuthorID != "" && (d.collab == nil || msg.AuthorID != d.collab.Self)
	// 自己发的话（发言、请求、回答）靠右、强调色淡底，和别人、Agent 的消息分开
	own := !other && (msg.Kind == "user" || msg.Kind == "answer")
	row := ui.Row().Key(msg.ID).Style(style.Gap(12), style.Align(style.Start), style.Padding(6, discMessagePadX), style.Radius(rControl))
	// 消息不铺底色（操作统一收在右键菜单，@ 你的靠「@你」标签），只有跳过去时高亮一下
	if b.flash == msg.ID {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		row.Background(colors(t).mark)
	}
	row.Children(func() {
		if own {
			a.discOwnMessage(d, msg)
			return
		}
		// 头像：绑定全局角色的成员显示角色圆形头像，其余成员显示 agent 图标，人是他的头像（没有画首字）；名字按身份取最新的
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
			if p := d.person(msg.AuthorID); p != nil {
				author, avatar = cmp.Or(p.Name, author), p.Avatar
			}
			a.personAvatar(avatar, msg.AuthorID, author, tileMedium())
		}
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(6)).Children(func() {
			// 行高固定为 compactBox()；悬停操作条采用绝对定位浮在右上角，出现与消失零高度变化。
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.MinHeight(compactBox())).Children(func() {
				ui.Text(author).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
				a.discMessageTags(d, msg, colors(t).tint)
			})
			a.discMessageBody(d, msg, false)
			if msg.Kind == "reply" {
				a.discReplyFooter(d, msg)
			}
			if msg.Kind == "question" {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if ans, ok := d.answerBody(msg.Question); ok {
					// 已回答的问题原地轻态回显，保留原回答首字符（如 -O2 / #123 / *ptr），不剥除 Markdown 前缀符号。
					ansText := firstNonEmptyLine(ans)
					if ansText != "" {
						// TODO(mygo 1.0): .Background(colors(t).wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Row().Key("answered-"+msg.ID).Style(style.Gap(8), style.Padding(6, 12), style.Radius(rRow), style.Background(colors(t).wash), style.Align(style.Stretch)).Children(func() {
							// TODO(mygo 1.0): .Background(colors(t).sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().Style(style.Width(2), style.AlignSelf(style.Stretch), style.Radius(full(2)), style.Background(colors(t).sage), style.NoShrink(true))
							ui.Text(m.DiscAnsweredInline(ansText)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.4), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						})
					}
				} else if !archived && d.execs[msg.Execution].State == "waiting" && d.mine(d.execs[msg.Execution].Owner) {
					if msg.Multi && len(msg.Choices) > 0 {
						// 多选题自带可选附言框，清掉可能残留的底部回答态，避免双入口冲突
						if b.answerQ == msg.Question {
							b.answerQ = ""
						}
						draft := b.multiDraft(msg.Question, len(msg.Choices))
						changed := false
						// TODO(mygo 1.0): .Background(colors(t).wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Row().Style(style.Gap(8), style.Padding(12), style.Radius(rCard), style.Background(colors(t).wash), style.Align(style.Stretch)).Children(func() {
							// TODO(mygo 1.0): .Background(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().Style(style.Width(3), style.AlignSelf(style.Stretch), style.Radius(full(3)), style.Background(colors(t).honey), style.NoShrink(true))
							ui.Column().Style(style.Gap(8), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
								ui.Column().Style(style.Gap(6)).Children(func() {
									for i, choice := range msg.Choices {
										on := draft.selected[i]
										// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep on in a *ui.Signal and pass it
										// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
										if ui.Checkbox(&on, choice).Key(fmt.Sprint("mchoice-", msg.ID, "-", i)).Disabled(b.sending).Changed() {
											draft.selected[i] = on
											changed = true
										}
									}
								})
								prevNote := draft.note
								ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
									// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
									fieldInput(&draft.note, m.DiscMultiNotePlaceholder()).Style(style.Grow(1))
									if draft.note != prevNote {
										changed = true
									}
									ans := store.FormatMultiAnswer(msg.Choices, draft.selected, draft.note)
									ready := ans != "" && !b.sending
									// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
									// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
									if pressable(accentButton(m.DiscSubmitAnswer()).Disabled(!ready)).Clicked() && ready {
										b.setMultiDraft(msg.Question, draft)
										a.sendDiscAnswer(msg.Question, ans, false)
									}
								})
							})
						})
						if changed {
							b.setMultiDraft(msg.Question, draft)
						}
					} else {
						// 复刻飞书卡片 2.0 单选自适应：超过 3 项或较长时纵向全宽排布，短选项横向折行；末尾「回答…」保持次级态
						stacked := len(msg.Choices) > 0 && discShouldStackChoices(msg.Choices)
						renderCustom := func() {
							custom := ui.ButtonBase().Key("answer-"+msg.ID).Style(style.Height(sz(24)), style.Padding(0, 8, 0, 6), style.Gap(4), style.Radius(rRow), style.Align(style.Center)).Label(m.DiscAnswerEllipsis())
							bg := style.Transparent
							// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
							if custom.Hovered() {
								bg = colors(t).fill
							}
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
							custom.Background(custom.AnimateColor("bg", bg, hover))
							pressable(custom)
							custom.Children(func() {
								ui.Icon(iconPencil).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.NoShrink(true))
								ui.Text(m.DiscAnswerEllipsis()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Accent), style.Margin(0, 0, 2*cjkLift, 0), style.SingleLine(true))
							})
							// TODO(mygo 1.0): this handler changes b.answerQ, b.quote, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
							custom.OnClick(func() {
								b.answerQ, b.quote = msg.Question, ""
								b.clearRecipients()
							})
						}
						// TODO(mygo 1.0): .Background(colors(t).wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Row().Style(style.Gap(8), style.Padding(8, 12), style.Radius(rCard), style.Background(colors(t).wash), style.Align(style.Stretch)).Children(func() {
							// TODO(mygo 1.0): .Background(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().Style(style.Width(3), style.AlignSelf(style.Stretch), style.Radius(full(3)), style.Background(colors(t).honey), style.NoShrink(true))
							if stacked {
								ui.Column().Style(style.Gap(6), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
									for i, choice := range msg.Choices {
										btn := ui.ButtonBase().Key(fmt.Sprint("choice-", msg.ID, "-", i)).Style(style.MinHeight(sz(28)), style.Padding(4, 12), style.Radius(rRow), style.Align(style.Center)).Label(choice)
										bg := colors(t).fill
										// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
										if btn.Hovered() {
											bg = colors(t).fillHi
										}
										// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
										btn.Background(btn.AnimateColor("bg", bg, hover))
										pressable(btn)
										btn.Children(func() {
											ui.Text(choice).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.LineHeight(1.4), style.Grow(1), style.Shrink(1), style.MinWidth(0))
										})
										// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
										if btn.Clicked() && !b.sending {
											b.sending = true
											a.sendDiscAnswer(msg.Question, choice, false)
										}
									}
									ui.Row().Style(style.Align(style.Center)).Children(renderCustom)
								})
							} else {
								ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
									for i, choice := range msg.Choices {
										// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
										// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
										if pressable(compactButton(choice)).Clicked() && !b.sending {
											b.sending = true
											a.sendDiscAnswer(msg.Question, choice, false)
										}
									}
									renderCustom()
								})
							}
						})
					}
				}
			}
			// 请求下面跟它的执行状态：用户发的，和成员 @ 成员的
			if msg.Kind == "user" || msg.Kind == "delegate" {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
	a.discMessageContextMenu(row, d, msg, archived)
}

// discMessageContextMenu 为消息行及可选正文挂统一右键菜单（有选区时复制选区，否则复制整条正文），
// 避免 Selectable() 内置菜单拦截正文右键导致找不到「引用 / 标为关键」。
func (a *app) discMessageContextMenu(target ui.Element, d *discDetail, msg discMessage, archived bool) {
	m := L()
	contextMenu(target, func(pm *popMenu) {
		if !archived && pm.Item(m.DiscQuote()).Icon(iconQuote).Chosen() {
			a.quoteDiscMessage(d, msg)
		}
		keyLabel := m.DiscMarkKey()
		if msg.KeyAt != nil {
			keyLabel = m.DiscUnmarkKey()
		}
		if !archived && pm.Item(keyLabel).Icon(iconStar).Chosen() {
			go a.discussionRequest().discCall("discussion.key", map[string]any{"message": msg.ID, "on": msg.KeyAt == nil})
		}
		if pm.Item(m.CommonCopy()).Icon(iconCopy).Chosen() {
			text := msg.Body
			if sels := target.SelectedTexts(); len(sels) > 0 {
				var parts []string
				for _, s := range sels {
					if s.Text != "" {
						parts = append(parts, s.Text)
					}
				}
				if len(parts) > 0 {
					text = strings.Join(parts, "\n")
				}
			}
			mygo.Clipboard.WriteText(text)
		}
		if pm.Item(m.DiscCopyID()).Chosen() {
			mygo.Clipboard.WriteText(msg.ID)
		}
	})
}

// discOwnMessage 是自己发的一条：靠右、最宽八成，用轻淡圆角气泡承载正文与引用，和成员回复自然分层。
func (a *app) discOwnMessage(d *discDetail, msg discMessage) {
	c := ui.Current()
	t, m := c.Theme(), L()
	ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Start), style.Justify(style.End)).Children(func() {
			ui.Column().Key("own-col-"+msg.ID).Style(style.Gap(4), style.Align(style.End), style.MaxWidth(style.Percent(80)), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true), style.Justify(style.End), style.MinHeight(compactBox())).Children(func() {
					a.discMessageTags(d, msg, colors(t).tint)
				})
				// TODO(mygo 1.0): .Background(colors(t).wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Column().Style(style.Gap(6), style.Padding(8, 12), style.Radius(rCard), style.Background(colors(t).wash), style.Align(style.Stretch), style.MinWidth(0)).Children(func() {
					a.discMessageBody(d, msg, true)
				})
			})
			a.personAvatar(a.selfAvatar(), a.selfID(d), cmp.Or(a.selfName(d), m.DiscYou()), tileMedium())
		})
		if msg.Kind == "user" {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if xs := d.execsFor(msg.ID, msg.targetList()); len(xs) > 0 {
				ui.Row().Style(style.Justify(style.End), style.Padding(0, tileMedium()+8, 0, 0)).Children(func() {
					ui.Column().Style(style.Gap(6), style.Align(style.End), style.MaxWidth(style.Percent(80)), style.Shrink(1), style.MinWidth(0)).Children(func() {
						for _, x := range xs {
							a.execCard(d, x, len(xs) > 1)
						}
					})
				})
			}
		}
	})
}

// discMessageTags 是名字后面的一串小标：问题、失败、回答的说明，@ 的成员和人，关键标记，时间。
// chip 是 @ 标签的底色：自己那条的淡底块上换一种，不然看不出来。
func (a *app) discMessageTags(d *discDetail, msg discMessage, chip style.Color) {
	c := ui.Current()
	t, m := c.Theme(), L()
	switch {
	case msg.Kind == "question":
		x := d.execs[msg.Execution]
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if x.State == "waiting" && !answered(d, msg) {
			pendingLabel()
		} else {
			ui.Text(m.DiscQuestionLabel()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		}
	case msg.Kind == "reply" && msg.Outcome == "failed":
		ui.Text(m.DiscReportedFailed()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Danger))
	case msg.Kind == "answer":
		ui.Text(m.DiscAnswerLabel()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
	}
	targets := msg.targetList()
	hideDirectTarget := d.info.BotID != "" && msg.Kind == "user" && len(targets) == 1
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if !hideDirectTarget {
		for _, tgt := range targets {
			if tgt.Name == "" {
				continue
			}
			ui.Text("@"+tgt.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Accent), style.Padding(2, 6), style.Radius(rSmall), style.Background(chip), style.NoShrink(true))
		}
	}
	if msg.MentionName != "" {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.collab != nil && msg.Mention == d.collab.Self {
			ui.Text(m.DiscAtYou()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.AccentText), style.Padding(2, 6), style.Radius(rSmall), style.Background(style.Palette.
				Accent), style.NoShrink(true))
		} else {
			// TODO(mygo 1.0): .Background(colors(t).fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text("@"+msg.MentionName).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.Padding(2, 6), style.Radius(rSmall), style.Background(colors(t).fill), style.NoShrink(true)).Tooltip(m.CollabMentionNote())
		}
	}
	if msg.KeyAt != nil {
		// TODO(mygo 1.0): .TextColor(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Icon(iconStar).Style(style.FontSize(fsSmall), style.TextColor(colors(t).honey)).Tooltip(m.DiscKeyMessage())
	}
	ui.Text(m.AppTime(msg.CreatedAt.Local())).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
}

// discMessageBody 是一条消息的内容：引用、正文（回复按 Markdown）、报告文件、附件。
func (a *app) discMessageBody(d *discDetail, msg discMessage, inBubble bool) {
	c := ui.Current()
	t := c.Theme()
	if msg.Quote != "" {
		a.quoteBlock(d, msg.Quote, inBubble)
	}
	if strings.TrimSpace(msg.Body) != "" {
		archived := !d.writable()
		if msg.Kind == "reply" || msg.Kind == "delegate" {
			blocks, ok := d.md[msg.ID]
			if !ok {
				blocks = parseMarkdown(strings.TrimSpace(msg.Body))
				d.md[msg.ID] = blocks
			}
			bodyEl := ui.Column().Key("body-md-" + msg.ID).Selectable().Children(func() { mdView{size: a.mdSize()}.page(blocks) })
			a.discMessageContextMenu(bodyEl, d, msg, archived)
		} else {
			bodyEl := ui.Text(msg.Body).Key("body-txt-"+msg.ID).Style(style.FontSize(fsBody), style.LineHeight(1.55)).Selectable()
			a.discMessageContextMenu(bodyEl, d, msg, archived)
		}
	}
	if msg.Report != "" {
		ui.Row().Children(func() {
			chip := ui.Row().Key("report-"+msg.ID).Style(style.Gap(6), style.Padding(4, 8), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton).Tooltip(msg.Report)
			bg := colors(t).wash
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if chip.Hovered() {
				bg = colors(t).fill
			}
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
			chip.Background(chip.AnimateColor("bg", bg, hover))
			pressable(chip)
			chip.Children(func() {
				fileGlyph(msg.Report, fsSmall)
				ui.Text(shortPath(msg.Report)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.Accent), style.MaxLines(1), style.Shrink(1))
			})
			chip.OnClick(func() {
				a.openDiscFile(msg.Report)
			})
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

// quoteBlock 是消息里引用的原文：作者和第一行，点了跳过去。nested 表示嵌在气泡/输入卡内，改用反色底与同心小圆角。
func (a *app) quoteBlock(d *discDetail, id string, nested bool) {
	c := ui.Current()
	t, m := c.Theme(), L()
	p := colors(t)
	q := d.msg(id)
	radius := float32(rRow)
	baseBg, hoverBg := p.wash, p.fill
	if nested {
		radius = rSmall
		baseBg, hoverBg = p.card, p.fill
	}
	box := ui.Row().Key("q-"+id).Style(style.Gap(8), style.Padding(6, 12), style.Radius(radius)).Role(ui.RoleButton)
	bg := baseBg
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if box.Hovered() {
		bg = hoverBg
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	box.Background(box.AnimateColor("bg", bg, hover))
	pressable(box)
	box.Children(func() {
		ui.Box().Style(style.Width(2), style.AlignSelf(style.Stretch), style.Radius(full(2)), style.Background(style.Palette.Accent), style.NoShrink(true))
		ui.Column().Style(style.Gap(2), style.Shrink(1), style.MinWidth(0)).Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if q == nil {
				ui.Text(m.DiscQuotedEarlier()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				return
			}
			who := m.DiscYou()
			switch {
			case q.Kind == "reply" || q.Kind == "question":
				who = q.AuthorName
			case q.AuthorName != "" && q.AuthorID != "" && (d.collab == nil || q.AuthorID != d.collab.Self):
				who = d.personName(q.AuthorID, q.AuthorName)
			}
			ui.Text(who).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
			ui.Text(firstLineText(q.Body)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.35))
		})
	})
	box.OnClick(func() {
		a.discJump(d, id, 0)
	})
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

// firstLineText 是正文第一行有字的内容，去掉 Markdown 的标题、列表和引用记号。
func firstLineText(s string) string {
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
	c := ui.Current()
	t, m := c.Theme(), L()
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
			chip := ui.Row().Key("att-"+att.ID).Style(style.Gap(6), style.Padding(4, 8), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton)
			bg := colors(t).fill
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if !missing && chip.Hovered() {
				bg = colors(t).fillHi
			}
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
			chip.Background(chip.AnimateColor("bg", bg, hover))
			if !missing {
				pressable(chip)
			}
			chip.Children(func() {
				fileGlyph(att.Name, fsSmall)
				color := style.Palette.Text
				if missing {
					color = style.Palette.TextMuted
				}
				ui.Text(att.Name).Style(style.FontSize(fsSmall), style.TextColor(color), style.MaxLines(1))
				label := humanSize(att.Size)
				if missing {
					label = m.DiscAttachmentMissing()
				}
				ui.Text(label).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
			})
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if chip.Clicked() && !missing {
				mygo.Shell.OpenPath(abs)
			}
			contextMenu(chip, func(pm *popMenu) {
				if !missing && pm.Item(m.CommonRevealInFinder()).Icon(iconFolder).Chosen() {
					mygo.Shell.ShowItemInFolder(abs)
				}
				if pm.Item(m.CommonCopyPath()).Icon(iconCopy).Chosen() {
					mygo.Clipboard.WriteText(abs)
				}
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
	c := ui.Current()
	t, m := c.Theme(), L()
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
	// 不用你处理的（结束了的，别人电脑上正常进行的）收成一行小字，不画卡片；要处理的才是卡片
	settled := x.State == "done" || x.State == "cancelled" || x.State == "stopped" || x.State == "merged"
	if !lost && (accept == "" || accept == "accepted") && (settled || !mine && (x.State == "queued" || x.State == "claimed" || x.State == "starting" || x.State == "running")) {
		a.execLine(d, x, name, text, glyph, mine, showMember)
		return
	}
	var cached *discExecTrace
	if tr, ok := b.traceData[x.ID]; ok {
		cached = &tr
	}
	traceable := canShowTrace(x, mine, cached)
	traceOpen := traceable && b.traceOpen[x.ID]
	dur := execDurationText(x)
	p := colors(t)
	var pendingPerms []discPerm
	if mine && d.writable() && (x.State == "starting" || x.State == "running" || x.State == "waiting") {
		pendingPerms = d.permsForExec(x.ID)
	}
	cardBg := p.wash
	railColor := p.line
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
	// TODO(mygo 1.0): .Background(cardBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	box := ui.Row().Key("exec-"+x.ID).Style(style.Gap(8), style.Padding(8, 12), style.Radius(rCard), style.Background(cardBg), style.Align(style.Stretch))
	box.Children(func() {
		// TODO(mygo 1.0): .Background(railColor) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(style.Width(3), style.AlignSelf(style.Stretch), style.Radius(full(3)), style.Background(railColor), style.NoShrink(true))
		ui.Column().Style(style.Gap(8), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				if showMember {
					roleID := ""
					if member != nil {
						roleID = member.BotID
					}
					a.memberRoleAvatar(roleID, x.Agent, fsSmall)
					ui.Text(name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.NoShrink(true))
				}
				// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				switch glyph {
				case "ended":
					ui.Icon(iconHexOutline).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				case "failed":
					ui.Icon(iconHexOutline).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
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
				ui.Text(text).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(color), style.NoShrink(true))
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if dur != "" {
					ui.Text(dur).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if modelLabel != "" {
					// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(modelLabel).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.Padding(2, 6), style.Radius(rSmall), style.Background(p.fill), style.SingleLine(true), style.NoShrink(true))
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if mine && x.WorkspaceLabel != "" {
					ui.Icon(iconBranch).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
					ui.Text(a.workspaceRecordLabel(m, x.WorkspaceID, x.WorkspaceLabel)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.MaxLines(1), style.Shrink(1))
				}
				if x.RetryOf != "" {
					ui.Text(m.DiscRetried()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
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
			if traceOpen {
				a.discTracePanel(x)
			}
			if x.Reason != "" && x.State != "done" {
				ui.Text(execReason(m, x)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45)).Selectable()
			}
			// 别人电脑上的执行：拥有者没连着时照实写，不判成完成或失败
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if lost {
				// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.CollabExecLost()).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.LineHeight(1.45))
			}
			if !d.writable() || !mine {
				return
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if d.alive(x) && pressable(compactButton(m.DiscOpenTerminal())).Clicked() {
					a.openDiscWorkerTerminal(x.WorkspaceID, x.Worker)
				}
				switch x.State {
				case "queued", "blocked":
					if x.State == "queued" && (!d.info.Mirror || accept == "accepted") && d.isFirstPendingForMember(x.Member, x.ID) {
						if prev := d.activeExecForMember(x.Member, x.ID); prev != nil && prev.State != "starting" {
							// TODO(mygo 1.0): compactAccentButton no longer takes a context: give the key to the element it makes with .Key
							pressable(compactAccentButton(m.DiscInterruptPrev())).OnClick(func() {
								go a.discussionRequest().discCall("discussion.interrupt_prev", map[string]any{"execution": x.ID, "prevExec": prev.ID})
							})
						}
					}
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if x.State == "blocked" && pressable(compactAccentButton(m.DiscRestartContinue())).Clicked() {
						go a.discussionRequest().discCall("discussion.member.restart", map[string]any{"member": x.Member})
					}
					pressable(compactButton(m.CommonCancel())).OnClick(func() {
						go a.discussionRequest().discCall("discussion.cancel", map[string]any{"execution": x.ID})
					})
				case "held":
					pressable(compactAccentButton(m.DiscContinueAnyway())).OnClick(func() {
						go a.discussionRequest().discCall("discussion.confirm", map[string]any{"execution": x.ID})
					})
					pressable(compactButton(m.DiscIsolate())).OnClick(func() {
						go a.discussionRequest().discCall("discussion.isolate", map[string]any{"execution": x.ID})
					})
					pressable(compactButton(m.CommonCancel())).OnClick(func() {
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
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if member != nil && member.RemovedAt == nil && !retried(d, x) && pressable(compactButton(m.CommonRetry())).Clicked() {
						go a.discussionRequest().discCall("discussion.retry", map[string]any{"execution": x.ID})
					}
				}
			})
		})
	})
}

// execLine 是收成一行的执行状态：状态、耗时，后面跟着能点的过程与打开终端（文字链接，不是按钮）。
func (a *app) execLine(d *discDetail, x discExec, name, text, glyph string, mine, showMember bool) {
	c := ui.Current()
	t, m := c.Theme(), L()
	b := &a.disc
	var cached *discExecTrace
	if tr, ok := b.traceData[x.ID]; ok {
		cached = &tr
	}
	traceable := canShowTrace(x, mine, cached)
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
				ui.Text(name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			}
			if glyph == "ended" {
				ui.Icon(iconHexOutline).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			} else {
				statusGlyph(glyph, fsSmall)
			}
			ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if dur != "" {
				ui.Text(dur).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			}
			if traceable {
				a.discTraceToggle(x, traceOpen)
			}
			if !mine {
				return
			}
			link := func(key, label string) bool {
				l := ui.Row().Key(key+x.ID).Style(style.Padding(2, 6), style.Radius(rSmall), style.Align(style.Center), style.NoShrink(true)).Role(ui.RoleButton).Label(label)
				bg := style.Transparent
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if l.Hovered() {
					bg = colors(t).wash
				}
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
				l.Background(l.AnimateColor("bg", bg, hover))
				pressable(l)
				l.Children(func() {
					ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.SingleLine(true))
				})
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				return l.Clicked()
			}
			if d.alive(x) && link("open-", m.DiscOpenTerminal()) {
				a.openDiscWorkerTerminal(x.WorkspaceID, x.Worker)
			}
		})
		if traceOpen {
			a.discTracePanel(x)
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
	c := ui.Current()
	t, m := c.Theme(), L()
	// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	for _, mem := range activeMembers(d) {
		if mem.Paused == "" || !d.mine(mem.Owner) {
			continue
		}
		queued := 0
		for _, x := range d.execs {
			if x.Member == mem.ID && (x.State == "queued" || x.State == "blocked") {
				queued++
			}
		}
		if mem.Paused == configConflict || mem.Paused == needsConfirm {
			// TODO(mygo 1.0): .Background(soft(t, colors(t).honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			elevSheet(ui.Row().Key("paused-"+mem.ID)).Style(style.Gap(8), style.Padding(8, cardPad), style.Background(soft(t, colors(t).honey)), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): .TextColor(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Icon(iconHexAlert).Style(style.FontSize(fsBody), style.TextColor(colors(t).honey))
				text := m.CollabConfigConflict(mem.Name)
				if mem.Paused == needsConfirm {
					text = m.CollabConfigConfirm(mem.Name)
				}
				ui.Text(text).Style(style.FontSize(fsSmall), style.LineHeight(1.45), style.Grow(1), style.Shrink(1))
				pressable(accentButton(m.CollabReviewSettings())).OnClick(func() {
					a.openMemberForm(d, mem.ID)
				})
			})
			continue
		}
		if queued == 0 {
			continue
		}
		if mem.Paused == collabLostReason || mem.Paused == needsWorkspace {
			// TODO(mygo 1.0): .Background(soft(t, colors(t).honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			elevSheet(ui.Row().Key("paused-"+mem.ID)).Style(style.Gap(8), style.Padding(8, cardPad), style.Background(soft(t, colors(t).honey)), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): .TextColor(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Icon(iconPause).Style(style.FontSize(fsBody), style.TextColor(colors(t).honey))
				if mem.Paused == needsWorkspace {
					ui.Text(m.CollabChooseWorkspace(mem.Name)).Style(style.FontSize(fsSmall), style.LineHeight(1.45), style.Grow(1), style.Shrink(1))
					pressable(accentButton(m.CollabChooseWorkspaceVerb())).OnClick(func() {
						a.openMemberForm(d, mem.ID)
					})
					return
				}
				ui.Text(m.CollabPausedLost(mem.Name, queued)).Style(style.FontSize(fsSmall), style.LineHeight(1.45), style.Grow(1), style.Shrink(1))
				pressable(accentButton(m.CollabResume())).OnClick(func() {
					go a.discussionRequest().discCall("discussion.member.resume", map[string]any{"member": mem.ID})
				})
			})
			continue
		}
		// TODO(mygo 1.0): .Background(soft(t, colors(t).honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		elevSheet(ui.Row().Key("paused-"+mem.ID)).Style(style.Gap(8), style.Padding(8, cardPad), style.Background(soft(t, colors(t).honey)), style.Align(style.Center)).Children(func() {
			// TODO(mygo 1.0): .TextColor(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Icon(iconPause).Style(style.FontSize(fsBody), style.TextColor(colors(t).honey))
			ui.Text(m.DiscPaused(mem.Name, queued)).Style(style.FontSize(fsSmall), style.LineHeight(1.45), style.Grow(1), style.Shrink(1))
			pressable(accentButton(m.DiscRestartContinue())).OnClick(func() {
				go a.discussionRequest().discCall("discussion.member.restart", map[string]any{"member": mem.ID})
			})
		})
	}
}

// discPipelineHandoffBar 在流水线小队讨论的第 k 棒完成后展示一键交棒给下一棒成员的快捷条（人类点击按 DiscUser 发起，Depth=0）。
func (a *app) discPipelineHandoffBar(d *discDetail) {
	c := ui.Current()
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
	for i := range d.members {
		if d.members[i].ID == lastDone.Member {
			prevName = d.members[i].Name
			break
		}
	}
	t, m := c.Theme(), L()
	p := colors(t)
	ui.Box().Style(style.Padding(4, discContentInset, 0, discContentInset)).Children(func() {
		// TODO(mygo 1.0): .Background(soft(t, p.sky)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("disc-pipeline-handoff-"+lastDone.ID).Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(soft(t, p.sky)), style.Align(style.Center)).Children(func() {
			// TODO(mygo 1.0): .TextColor(p.sky) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Icon(iconArrowRight).Style(style.FontSize(fsSmall), style.TextColor(p.sky), style.NoShrink(true))
			ui.Text(m.DiscPipelineHandoffStatus(idx+1, len(d.info.PipelineOrder), nextMem.Name)).
				Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			targetID := nextMem.ID
			body := fmt.Sprintf("Continue pipeline step %d/%d based on %s's reply above.", idx+2, len(d.info.PipelineOrder), prevName)
			clientID := "ui-handoff:" + lastDone.ID + ":" + targetID
			// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactButton(m.DiscPipelineHandoffAction(nextMem.Name))).OnClick(func() {
				go a.discussionRequest().discCall("discussion.post", map[string]any{
					"discussion": d.key,
					"target":     targetID,
					"body":       body,
					"clientId":   clientID,
				})
			})
		})
	})
}

// discComposer 是输入区：接收者、引用、附件、正文，↩ 发送、⇧↩ 换行（兼容 ⌘↩）。回答问题时换成回答模式。
func (a *app) discComposer(d *discDetail) {
	c := ui.Current()
	t, m := c.Theme(), L()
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
	if len(b.targets) > 0 {
		var keep []string
		for _, tid := range b.targets {
			if slices.ContainsFunc(members, func(x discMember) bool { return x.ID == tid && d.canUse(x) }) || (d.writable() && roleByID(tid) != nil) {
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
	box := ui.Column().Style(style.Padding(8, discContentInset, discContentInset, discContentInset))
	sent := false
	box.Children(func() {
		card := ui.Column().Key("disc-composer-card").Style(style.Padding(8, 12), style.Gap(8))
		var in ui.Element
		card.Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if question != nil {
				// TODO(mygo 1.0): .Background(soft(t, colors(t).honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Style(style.Gap(8), style.Padding(6, 8), style.Radius(rControl), style.Background(soft(t, colors(t).honey)), style.Align(style.Center)).Children(func() {
					// TODO(mygo 1.0): .TextColor(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Icon(iconReply).Style(style.FontSize(fsSmall), style.TextColor(colors(t).honey), style.NoShrink(true))
					// TODO(mygo 1.0): .TextColor(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.DiscAnsweringTo(question.AuthorName)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(colors(t).honey), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					// TODO(mygo 1.0): this handler changes b.answerQ, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					pressable(iconButtonSized(iconClose, m.CommonCancel(), miniBox(), fsSmall)).OnClick(func() {
						b.answerQ = ""
					})
				})
			} else if b.quote != "" {
				// 引用预览嵌入输入卡内，关闭按钮收在引用条内部右侧，避免悬空脱节
				// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Style(style.Gap(8), style.Padding(6, 6, 6, 12), style.Radius(rControl), style.Background(colors(t).card), style.Align(style.Center)).Children(func() {
					ui.Box().Style(style.Width(2), style.AlignSelf(style.Stretch), style.Radius(full(2)), style.Background(style.Palette.Accent), style.NoShrink(true))
					ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						q := d.msg(b.quote)
						if q == nil {
							ui.Text(m.DiscQuotedEarlier()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
						} else {
							who := m.DiscYou()
							switch {
							case q.Kind == "reply" || q.Kind == "question":
								who = q.AuthorName
							case q.AuthorName != "" && q.AuthorID != "" && (d.collab == nil || q.AuthorID != d.collab.Self):
								who = d.personName(q.AuthorID, q.AuthorName)
							}
							ui.Text(who).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
							ui.Text(firstLineText(q.Body)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.35))
						}
					})
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					pressable(iconButtonSized(iconClose, m.CommonCancel(), miniBox(), fsSmall)).OnClick(func() {
						a.clearDiscQuote()
					})
				})
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if question == nil && len(b.atts) > 0 {
				ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
					for i, p := range b.atts {
						// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Row().Key(fmt.Sprint("draft-att-", i)).Style(style.Gap(4), style.Padding(2, 4, 2, 8), style.Radius(rRow), style.Background(colors(t).card), style.Align(style.Center)).Children(func() {
							fileGlyph(p, fsSmall)
							ui.Text(filepath.Base(p)).Style(style.FontSize(fsSmall), style.MaxLines(1))
							// TODO(mygo 1.0): this handler changes b.atts, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
							// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
							pressable(iconButtonSized(iconClose, m.CommonRemove(), miniBox(), fsSmall)).OnClick(func() {
								removePasted(b.atts[i : i+1])
								b.atts = slices.Delete(slices.Clone(b.atts), i, i+1)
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
				placeholder = m.DiscPlaceholderTo(directBot.Name)
			}
			// TODO(mygo 1.0): ui.TextAreaBase takes a signal in 1.0, not a pointer: keep b.text in a *ui.Signal and pass it
			in = ui.TextAreaBase(&b.text).Placeholder(placeholder).Key("disc-input").Label(placeholder).Style(style.Height(sz(56)), style.FontSize(fsBody))
			if b.focusInput == d.key {
				b.focusInput = ""
				// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
				in.Focus()
			}
			sent = a.pressedIn(in, "sendMessage") && !in.Composing()
			if b.enterSendKey != "" {
				if b.enterSendKey == d.key {
					b.text = b.enterSendText
					sent = true
				}
				b.enterSendKey = ""
				b.enterSendText = ""
			}
			// 打 @ 弹出候选（回答问题时不弹）：光标前是 @ 加没打完的名字，没按 Esc 关掉过
			if b.at.caretTo >= 0 && b.at.focus {
				in.SetTextSelection(b.at.caretTo, b.at.caretTo)
				// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
				in.Focus()
				b.at.caretTo, b.at.focus = -1, false
			}
			atPos, atQuery := -1, ""
			if question == nil && in.Focused() && !in.Composing() {
				_, caret := in.TextSelection()
				atPos, atQuery = atToken(b.text, caret)
				if b.at.skip != atPos+1 {
					b.at.skip = 0
				} else {
					atPos = -1
				}
			}
			var cands []atCandidate
			if atPos >= 0 {
				cands = atCandidatesWithRoles(d, members, globalRoles, atQuery)
			}
			if len(cands) == 0 {
				b.at.hot, atPos = 0, -1
			} else {
				b.at.hot = min(b.at.hot, len(cands)-1)
			}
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
								return true
							}
						}
					}
				}
				if k.Key == ui.KeyEnter && k.Mods == 0 {
					// OnTextKey 在 IME 组合输入时不会触发，中文选词按回车不会误发；Shift+Enter 放行换行；发送中不重复排队
					if !b.sending && (strings.TrimSpace(txt) != "" || hasSendPayload) {
						b.text = txt
						b.enterSendKey = roomKey
						b.enterSendText = txt
					}
					return true
				}
				return false
			})
			if atPos >= 0 {
				defer a.atPopup(d, box, cands, atPos, atQuery)
			}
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
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					pressable(iconButtonSized(iconPaperclip, m.DiscAttach(), compactBox(), smallIcon())).OnClick(func() {
						a.pickAttachments(m)
					})
					// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					for _, tid := range b.targets {
						if mem := d.member(tid); mem != nil {
							// TODO(mygo 1.0): .Background(colors(t).tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Row().Key("target-chip-"+tid).Style(style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 4, 2, 8), style.Shrink(1), style.MinWidth(0), style.Radius(rRow), style.Background(colors(t).tint), style.Align(style.Center)).Children(func() {
								a.memberRoleAvatar(mem.BotID, mem.Agent, fsSmall)
								ui.Text("@"+mem.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Accent), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(mem.Name)
								// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
								pressable(iconButtonSized(iconClose, m.CommonRemove(), miniBox(), fsSmall)).OnClick(func() {
									b.removeTarget(tid)
								})
							})
							continue
						}
						if r := roleByID(tid); r != nil {
							// TODO(mygo 1.0): .Background(colors(t).tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Row().Key("target-chip-"+tid).Style(style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 4, 2, 8), style.Shrink(1), style.MinWidth(0), style.Radius(rRow), style.Background(colors(t).tint), style.Align(style.Center)).Children(func() {
								a.roleAvatar(*r, fsSmall)
								ui.Text("@"+r.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Accent), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(r.Name)
								// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
								pressable(iconButtonSized(iconClose, m.CommonRemove(), miniBox(), fsSmall)).OnClick(func() {
									b.removeTarget(tid)
								})
							})
						}
					}
					// 1:1 机器人直聊与单机器人飞书会话默认直达该机器人，隐藏多余的「所有人」切换菜单
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if !(directBot != nil && d.collab == nil && len(b.targets) == 0 && b.mention == "") {
						var btn ui.Element
						if len(b.targets) == 0 {
							label := m.DiscEveryone()
							if p := d.person(b.mention); p != nil {
								label = m.CollabMentionLabel(p.Name)
							}
							// 图标侧右内边距比左内边距少 2px，保持光学居中
							btn = ui.Row().Key("target").Style(style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 6, 2, 8), style.Shrink(1), style.MinWidth(0), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleButton)
							btnBg := colors(t).card
							// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
							if btn.Hovered() {
								btnBg = colors(t).fillHi
							}
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
							btn.Background(btn.AnimateColor("bg", btnBg, hover))
							pressable(btn)
							btn.Children(func() {
								ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
								ui.Icon(iconDown).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
							})
						} else {
							btn = ui.Box().Key("target").Style(style.Width(compactBox()), style.Height(compactBox()), style.Radius(rRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Role(ui.RoleButton).Label(m.DiscAddTarget()).Tooltip(m.DiscAddTarget())
							btnBg := colors(t).card
							// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
							if btn.Hovered() {
								btnBg = colors(t).fillHi
							}
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							btn.Background(btn.AnimateColor("bg", btnBg, hover))
							pressable(btn)
							btn.Children(func() {
								ui.Icon(iconPlus).Style(style.FontSize(smallIcon()), style.TextColor(style.Palette.TextMuted))
							})
						}
						menuButton(btn, func(pm *popMenu) {
							if pm.Item(m.DiscEveryoneHint()).Checked(len(b.targets) == 0 && b.mention == "").Chosen() {
								b.clearRecipients()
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
								it := pm.Item(label).Checked(b.hasTarget(mc.ID)).Lead(func() { a.memberRoleAvatar(mc.BotID, mc.Agent, smallIcon()) }).Disabled(!d.canUse(mc))
								if it.Chosen() {
									b.toggleTarget(mc.ID, discMaxTargets)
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
										it := pm.Item("@" + rc.Name).Checked(b.hasTarget(rc.ID)).Lead(func() {
											a.roleAvatar(rc, smallIcon())
										})
										if it.Chosen() {
											b.toggleTarget(rc.ID, discMaxTargets)
										}
									}
								}
								pm.Separator()
								if pm.Item(m.BotsModalBrowseOrNew()).Icon(iconRole).Chosen() {
									a.openDiscRoleRecipientsModal(d, members, m)
								}
							}
							if d.collab != nil {
								var people []discPerson
								for _, p := range d.collab.People {
									if p.State == "active" && p.FP != d.collab.Self {
										people = append(people, p)
									}
								}
								if len(people) > 0 {
									pm.Separator()
								}
								for _, p := range people {
									if pm.Item(m.CollabMentionPerson(p.Name)).Icon(iconAt).Checked(b.mention == p.FP).Chosen() {
										b.setMention(p.FP)
									}
								}
							}
							if !botOrLark {
								pm.Separator()
								if pm.Item(m.DiscAddMemberEllipsis()).Icon(iconPlus).Chosen() {
									a.openMemberForm(d, "")
								}
							}
						})
					}
				})
				verb := m.DiscSend()
				if question != nil {
					verb = m.TasksReplyButton()
				}
				empty := strings.TrimSpace(b.text) == "" && (len(b.atts) == 0 || question != nil)
				btn := discSendButton(verb, a.withKey(verb, "sendMessage"), empty || b.sending)
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if !(empty || b.sending) && btn.Clicked() {
					sent = true
				}
			})
		})
		discComposerSurface(card, in.Focused())
	})
	if !sent || b.sending || strings.TrimSpace(b.text) == "" && (len(b.atts) == 0 || question != nil) {
		return
	}
	if question != nil {
		b.sending = true
		a.sendDiscAnswer(question.Question, strings.TrimSpace(b.text), true)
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
	if len(b.targets) > 1 {
		params["targets"] = slices.Clone(b.targets)
	}
	var atts []map[string]string
	for _, p := range b.atts {
		atts = append(atts, map[string]string{"path": p})
	}
	params["attachments"] = atts
	a.sendDiscMessage(d.key, params)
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
	c := ui.Current()
	t, m := c.Theme(), L()
	dr := a.disc.drafts[d.key]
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
	directBot := singleDirectBotMember(d, activeMembers(d))
	box := ui.Column().Key("disc-composer-inactive-" + d.key).Style(style.Padding(8, discContentInset, discContentInset, discContentInset)).Role(ui.RoleButton)
	box.Children(func() {
		card := ui.Column().Style(style.Padding(8, 12), style.Gap(8))
		card.Children(func() {
			preview := dr.text
			fg := style.Palette.Text
			if strings.TrimSpace(preview) == "" {
				if directBot != nil {
					preview = m.DiscPlaceholderTo(directBot.Name)
				} else {
					preview = m.DiscPlaceholder()
				}
				fg = style.Palette.TextMuted
			}
			ui.Box().Style(style.Height(sz(56))).Children(func() {
				ui.Text(preview).Style(style.FontSize(fsBody), style.TextColor(fg), style.MaxLines(3))
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					for _, tid := range dr.targets {
						if mem := d.member(tid); mem != nil {
							// TODO(mygo 1.0): .Background(colors(t).tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Row().Key("inactive-target-"+tid).Style(style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 8), style.Radius(rRow), style.Background(colors(t).tint), style.Align(style.Center)).Children(func() {
								a.memberRoleAvatar(mem.BotID, mem.Agent, fsSmall)
								ui.Text("@"+mem.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Accent), style.SingleLine(true))
							})
						} else if r := roleByID(tid); r != nil {
							// TODO(mygo 1.0): .Background(colors(t).tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Row().Key("inactive-target-"+tid).Style(style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 8), style.Radius(rRow), style.Background(colors(t).tint), style.Align(style.Center)).Children(func() {
								a.roleAvatar(*r, fsSmall)
								ui.Text("@"+r.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Accent), style.SingleLine(true))
							})
						}
					}
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if len(dr.targets) == 0 && !(directBot != nil && d.collab == nil && dr.mention == "") {
						label := m.DiscEveryone()
						if p := d.person(dr.mention); p != nil {
							label = m.CollabMentionLabel(p.Name)
						}
						// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Row().Style(style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 8), style.Radius(rRow), style.Background(colors(t).card), style.Align(style.Center)).Children(func() {
							ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
						})
					}
				})
				discSendButton(m.DiscSend(), a.withKey(m.DiscSend(), "sendMessage"), true)
			})
		})
		discComposerSurface(card, false)
	})
	box.OnClick(func() {
		a.openDiscTab(d.key)
	})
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
		err := q.call("discussion.answer", map[string]any{"question": question, "body": text, "clientId": request.clientID}, nil, 10*time.Second)
		a.update(func() {
			b := &a.disc
			b.finishSend(key, request, err == nil && q.current())
			if err == nil && q.current() && a.activeDiscKey() == key {
				b.stickBottom()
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
			}
			d.follow = false
			d.list.HoldPlace()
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
				for _, m := range v.Messages {
					if d.msg(m.ID) == nil {
						d.msgs = append(d.msgs, m)
					}
				}
				d.moreAfter = v.MoreAfter
				d.trim(true)
			case "around":
				d.msgs, d.more, d.moreAfter = v.Messages, v.More, v.MoreAfter
				// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
				d.list, d.listReady = ui.ListState{}, false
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
}

// discJump 定位到一条消息：读进来的窗口里有就滚过去；没有时取以它为中心的一页（不管多远）。
// seq 为 0（引用里还没读进来的原文）时按消息 ID 定位。
func (a *app) discJump(d *discDetail, id string, seq int64) {
	b := &a.disc
	d.follow = false
	d.list.HoldPlace()
	if d.msg(id) != nil {
		b.reveal, b.flash, b.flashAt = id, id, time.Now()
		return
	}
	params := map[string]any{"message": id}
	if seq > 0 {
		params = map[string]any{"around": seq}
	}
	a.loadPage(d.key, "around", params, id)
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
		return
	}
	q := a.discussionRequest()
	a.confirm(m.DiscArchiveConfirm(d.info.Title), m.DiscArchiveBody(), m.DiscArchive(), func() {
		q.discCall("discussion.archive", map[string]any{"discussion": d.key, "archived": true})
	})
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
			a.confirm(m.DiscCleanNothing(), m.DiscCleanNothingBody(), m.CommonOk(), func() {})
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
	c := ui.Current()
	t, m := c.Theme(), L()
	b := &a.disc
	ui.Row().Style(style.Padding(8, 12, 4, 12), style.Gap(8), style.NoShrink(true)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() { a.discSearchField(d.key) })
		// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if compact && iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
			a.setDiscPanel(false)
		}
	})
	if b.hits != nil {
		a.discSearchResults(d, compact)
		return
	}
	archived := !d.writable()
	members := activeMembers(d)
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Padding(12, 12, cardPad, 12), style.Gap(16)).Children(func() {
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					cardTitle(m.DiscDetails()).Style(style.Grow(1))
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if !archived && d.hostRole() && pressable(iconButtonSized(iconPencil, m.DiscEditEllipsis(), compactBox(), smallIcon())).Clicked() {
						b.edit = discEditForm{open: true, title: d.info.Title, desc: d.info.Description, ws: a.wsLabel(d.info.WorkspaceID)}
					}
				})
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if d.info.Description != "" {
					ui.Text(d.info.Description).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5)).Selectable()
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(m.DiscCreatedAt(d.info.CreatedAt.Local())).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if d.info.MsgSeq > 0 {
						ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Tooltip(m.HistoryMessageCount(int(d.info.MsgSeq))).Children(func() {
							// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Icon(iconDiscussion).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint))
							ui.Text(fmt.Sprint(d.info.MsgSeq)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
						})
					}
				})
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if d.info.Summary != "" {
				hline()
				if d.summarySrc != d.info.Summary {
					d.summaryMD, d.summarySrc = parseMarkdown(d.info.Summary), d.info.Summary
				}
				ui.Column().Style(style.Gap(8)).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						cardTitle(m.DiscSummary()).Style(style.Grow(1))
						if d.info.SummaryBy != "" {
							// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Text(d.info.SummaryBy).Style(style.FontSize(fsSmall), style.TextColor(colors(t).faint), style.SingleLine(true), style.NoShrink(true))
						}
					})
					// TODO(mygo 1.0): .Background(colors(t).wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Column().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(colors(t).wash)).Selectable().Children(func() {
						mdView{size: fsSmall}.page(d.summaryMD)
					})
				})
			}
			hline()
			botOrLark := d.info.BotID != "" || d.info.Lark
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					cardTitle(m.DiscMembers())
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if len(members) > 0 {
						// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(fmt.Sprint(len(members))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(colors(t).faint))
					}
					ui.Spacer()
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if !archived && !botOrLark && pressable(iconButtonSized(iconPlus, m.DiscAddMemberEllipsis(), compactBox(), smallIcon())).Clicked() {
						a.openMemberForm(d, "")
					}
				})
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if len(members) == 0 {
					ui.Text(m.DiscNoMembers()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5))
				}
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
					// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(fmt.Sprint(len(d.keyMsgs))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(colors(t).faint))
				})
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for _, k := range d.keyMsgs {
					row := ui.Row().Key("key-"+k.ID).Style(style.Gap(8), style.Padding(6, 8), style.Radius(rRow), style.Align(style.Start)).Role(ui.RoleButton)
					bg := style.Transparent
					// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
					if row.Hovered() {
						bg = colors(t).wash
					}
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
					row.Background(row.AnimateColor("bg", bg, hover))
					row.Children(func() {
						// TODO(mygo 1.0): .TextColor(colors(t).honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Icon(iconStar).Style(style.FontSize(fsSmall), style.TextColor(colors(t).honey), style.Margin(2, 0, 0, 0), style.NoShrink(true))
						ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
							who := m.DiscYou()
							if k.AuthorName != "" && (d.collab == nil || k.AuthorID != d.collab.Self) {
								who = d.personName(k.AuthorID, k.AuthorName)
							}
							ui.Text(who).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)))
							ui.Text(firstLineText(k.Body)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.35))
						})
						canUnmark := d.collab == nil || d.hostRole() || k.KeyBy == "" || k.KeyBy == d.collab.Self
						// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
						// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
						if !archived && canUnmark && pressable(iconButtonSized(iconClose, m.DiscUnmarkKey(), miniBox(), fsSmall)).Clicked() {
							go a.discussionRequest().discCall("discussion.key", map[string]any{"message": k.ID, "on": false})
						}
					})
					// TODO(mygo 1.0): this handler changes b.panel, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					row.OnClick(func() {
						if compact {
							b.panel = false
						}
						a.discJump(d, k.ID, k.Seq)
					})
				}
			})
		})
	})
}

func (a *app) memberRow(d *discDetail, mem discMember) {
	c := ui.Current()
	t, m := c.Theme(), L()
	p := colors(t)
	row := ui.Row().Key("mem-"+mem.ID).Style(style.Gap(8), style.Padding(8), style.Radius(rControl), style.Align(style.Start))
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	hovered := row.Hovered()
	bg := style.Transparent
	if hovered {
		bg = p.wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	row.Background(row.AnimateColor("bg", bg, hover))
	memberMenu := func(pm *popMenu) {
		if !d.mine(mem.Owner) {
			// 别人的 Agent：拥有者放开给你的可以 @ 它，否则只能 @ 它的拥有者请他安排
			if d.canUse(mem) && pm.Item(m.DiscMention()).Icon(iconAt).Chosen() {
				a.disc.addTarget(mem.ID, discMaxTargets)
				a.disc.answerQ = ""
			}
			if per := d.person(mem.Owner); per != nil && per.State == "active" && pm.Item(m.CollabMentionPerson(per.Name)).Icon(iconAt).Chosen() {
				a.disc.setMention(per.FP)
				a.disc.answerQ = ""
			}
			return
		}
		if pm.Item(m.DiscMention()).Icon(iconAt).Chosen() {
			a.disc.addTarget(mem.ID, discMaxTargets)
			a.disc.answerQ = ""
		}
		if mem.Terminal != nil && d.live[mem.Worker] != "gone" && pm.Item(m.DiscOpenTerminal()).Icon(iconTerminal).Chosen() {
			a.openDiscWorkerTerminal(mem.Terminal.WorkspaceID, mem.Worker)
		}
		if pm.Item(m.DiscEditMemberEllipsis()).Icon(iconPencil).Chosen() {
			a.openMemberForm(d, mem.ID)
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
		icon := a.memberRoleAvatar(mem.BotID, mem.Agent, iconSize)
		// TODO(mygo 1.0): .Margin is an attribute now: put s.Margin(…) in the element's Style, given a signal or a function of the state
		icon.Margin(2, 0, 0, 0)
		ui.Column().Style(style.Gap(4), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.MinHeight(miniBox())).Children(func() {
				ui.Text(mem.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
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
					ui.Text(status).Style(style.FontSize(fsSmall), style.TextColor(statusColor), style.NoShrink(true))
				}
				ui.Spacer()
				// 悬停或更多菜单展开期间保持快捷 @ 与菜单锚点挂载，防止指针移入弹出菜单时菜单卸载
				// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
				memMenuOpen := ui.Local(row, "mem-menu-open", func() bool { return false })
				if (hovered || *memMenuOpen) && d.writable() {
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if d.canUse(mem) && pressable(iconButtonSized(iconAt, m.DiscMention(), miniBox(), fsSmall)).Clicked() {
						a.disc.addTarget(mem.ID, discMaxTargets)
						a.disc.answerQ = ""
					}
					// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
					more := pressable(iconButtonSized(iconMore, m.DiscMore(), miniBox(), fsSmall))
					menuButton(more, memberMenu)
					*memMenuOpen = menuStateOf(more).open
				} else if *memMenuOpen {
					*memMenuOpen = false
				}
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if mem.Role != "" && !(d.info.BotID != "" && strings.TrimSpace(mem.Role) == strings.TrimSpace(d.info.Description)) {
				ui.Text(mem.Role).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.4))
			}
			// 1:1 机器人会话的工作区已在下方「基础」区提供可切换入口，成员行不再重复展示
			model := strings.Join(slices.DeleteFunc([]string{mem.Model, mem.Effort}, func(s string) bool { return s == "" }), " · ")
			showWS := d.info.BotID == ""
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if model != "" || !d.mine(mem.Owner) || (showWS && a.workspaceRecordLabel(m, mem.WorkspaceID, mem.WorkspaceLabel) != "") {
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					if model != "" {
						// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(model).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.Padding(2, 6), style.Radius(rSmall), style.Background(p.fill), style.MaxLines(1), style.NoShrink(true))
					}
					if !d.mine(mem.Owner) {
						ui.Text(m.CollabOwnedBy(d.ownerName(mem.Owner))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(1), style.Shrink(1))
					} else if showWS {
						if ws := a.workspaceRecordLabel(m, mem.WorkspaceID, mem.WorkspaceLabel); ws != "" {
							ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() {
								// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
								ui.Icon(iconBranch).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
								ui.Text(ws).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
							})
						}
					}
				})
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if s := accessSummary(m, d, mem); s != "" {
				ui.Text(s).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.LineHeight(1.4))
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if d.mine(mem.Owner) && mem.TaskID != "" && mem.WorkerConfig != 0 && mem.WorkerConfig != mem.ConfigVersion {
				// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.DiscConfigPending()).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.LineHeight(1.45))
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
	c := ui.Current()
	if d.info.BotID == "" && !d.info.Lark {
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L()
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
			if lb.TargetBotID == botID && lb.Enabled {
				larkLabel = cmp.Or(lb.Name, lb.Profile)
				break
			}
		}
	}
	canSwitchWS := !archived && d.hostRole() && d.info.BotID != "" && len(a.workspaces) > 0
	hasSkills := role != nil && len(role.Skills) > 0
	hasWritePaths := role != nil && len(role.WritePaths) > 0 && perm != store.BotPermReadOnly
	hasHosts := role != nil && len(role.ReadOnlyHosts) > 0
	hasScripts := role != nil && len(role.TrustedScripts) > 0

	if agentName == "" && perm == "" && wsLabel == "" && larkLabel == "" && !hasSkills && !hasWritePaths && !hasHosts && !hasScripts {
		return
	}

	hline()
	ui.Column().Key("disc-basic-info").Style(style.Gap(12)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			cardTitle(m.BotsEditTabBase()).Style(style.Grow(1))
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if botID != "" && d.hostRole() && pressable(iconButtonSized(iconSettings, m.BotsManageMenu(), compactBox(), smallIcon())).Clicked() {
				a.openRolesWindowToRole(botID)
			}
		})

		infoRow := func(label string, val func()) {
			ui.Row().Style(style.MinHeight(sz(24)), style.Gap(12), style.Align(style.Center)).Children(func() {
				ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))
				ui.Spacer()
				val()
			})
		}

		tagBlock := func(label string, items []string, mono bool) {
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					const maxShown = 6
					shown := min(len(items), maxShown)
					for i := range shown {
						// TODO(mygo 1.0): .Background(p.wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						tx := ui.Text(items[i]).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.Padding(2, 6), style.Radius(rSmall), style.Background(p.wash), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(items[i])
						if mono {
							// TODO(mygo 1.0): .Font is an attribute now: put s.Font(…) in the element's Style, given a signal or a function of the state
							tx.Font(monoFont)
						}
					}
					if len(items) > maxShown {
						// TODO(mygo 1.0): .Background(p.wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Textf("+%d", len(items)-maxShown).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.
							TextMuted), style.Padding(2, 6), style.Radius(rSmall), style.Background(p.wash), style.SingleLine(true))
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
						ui.Text(strings.Join(parts, " · ")).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					})
				})
			}
			if perm != "" {
				infoRow(m.BotsPermLabel(), func() {
					rolePermBadge(m, perm)
				})
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if wsLabel != "" || canSwitchWS {
				label := cmp.Or(wsLabel, m.BotsWorkspaceAutoOption())
				infoRow(m.DiscProject(), func() {
					if canSwitchWS {
						btn := ui.Row().Key("disc-info-ws").Style(style.Padding(2, 6), style.Gap(4), style.Radius(rSmall), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Role(ui.RoleButton).Label(label).Tooltip(m.BotsSwitchWorkspace()).Focusable()
						bg := style.Transparent
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if btn.Hovered() {
							bg = p.wash
						}
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
						btn.Background(btn.AnimateColor("bg", bg, hover)).Children(func() {
							// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Icon(iconBranch).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
							ui.Text(label).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
							// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Icon(iconDown).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
						})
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
						ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() {
							// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Icon(iconBranch).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
							ui.Text(label).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
						})
					}
				})
			}
			if larkLabel != "" {
				infoRow(m.LarkTitle(), func() {
					ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() {
						larkIcon(smallIcon()-2, larkLabel)
						ui.Text(larkLabel).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					})
				})
			}
			if hasSkills {
				tagBlock(m.BotsSkillsLabel(), role.Skills, false)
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
	var submit bool
	// TODO(mygo 1.0): searchField no longer takes a context: give the key to the element it makes with .Key
	in, _ := searchField(&b.search, m.DiscSearchPlaceholder(), func() {
		// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		submit = iconButtonSized(iconSearch, m.DiscSearch(), compactBox(), smallIcon()).Clicked()
	})
	if b.search != "" && in.Shortcut(0, ui.KeyEscape) {
		b.search = ""
	}
	q := strings.TrimSpace(b.search)
	if q != b.searchQ {
		b.searchQ, b.hits = "", nil
	}
	if q == "" || !(submit || in.Submitted()) {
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
}

func (a *app) discSearchResults(d *discDetail, compact bool) {
	c := ui.Current()
	b, t, m := &a.disc, c.Theme(), L()
	ui.ScrollView().Style(style.Grow(1)).Children(func() {
		ui.Column().Style(style.Padding(8), style.Gap(2)).Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if len(b.hits) == 0 {
				ui.Text(m.DiscNoMatches()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(8, 8))
			}
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, h := range b.hits {
				row := ui.Column().Key("hit-"+h.ID).Style(style.Gap(2), style.Padding(6, 8), style.Radius(rRow)).Role(ui.RoleButton)
				bg := style.Transparent
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if row.Hovered() {
					bg = colors(t).wash
				}
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
				row.Background(row.AnimateColor("bg", bg, hover))
				row.Children(func() {
					who := m.DiscYou()
					if h.AuthorName != "" {
						who = d.personName(h.AuthorID, h.AuthorName)
					}
					ui.Row().Style(style.Gap(6)).Children(func() {
						ui.Text(who).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)))
						ui.Text(m.AppDateTime(h.CreatedAt.Local())).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
					})
					ui.Text(snippet(h.Body, b.searchQ)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(3), style.LineHeight(1.4))
				})
				// TODO(mygo 1.0): this handler changes b.panel, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				row.OnClick(func() {
					if compact {
						b.panel = false
					}
					a.discJump(d, h.ID, h.Seq)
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
}

func (a *app) projectByName(name string) *project {
	for i := range a.projects {
		if a.projects[i].Name == name {
			return &a.projects[i]
		}
	}
	return nil
}

func (a *app) newDiscussionDialog() {
	c := ui.Current()
	t, m := c.Theme(), L()
	b := &a.disc
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep b.newOpen in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&b.newOpen, func() {
		ui.Column().Style(style.Width(460), style.Gap(12)).Children(func() {
			titleText(m.DiscNewTitle(), fsTitle)
			fieldInput(&b.newTitle, m.DiscTitlePlaceholder()).AutoFocus()
			fieldArea(&b.newDesc, m.DiscDescPlaceholder(), 72)
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Text(m.DiscProject()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				if a.projectSelect(&b.newProj) {
					b.newWS = ""
					b.newMode = 0
				}
			})
			p := a.projectByName(b.newProj)
			isGit := p != nil && p.Kind == "git"
			if !isGit {
				b.newMode = 0
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if p != nil {
				workspaces := a.byProject[p.ID]
				if len(workspaces) > 0 && !slices.ContainsFunc(workspaces, func(w workspace) bool { return w.Label == b.newWS }) {
					b.newWS = workspaces[0].Label
				}
				ui.Column().Style(style.Gap(6)).Children(func() {
					ui.Text(m.DiscDefaultWorkspace()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
					if isGit {
						segmented(&b.newMode, m.DiscDefaultWorkspace(), m.DiscExistingWorkspace(), m.DiscNewWorktree())
					}
					if isGit && b.newMode == 1 {
						fieldInput(&b.newWorktree, m.TasksBranchPlaceholder())
						ui.Text(m.DiscWorktreeNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
					} else {
						chooseWorkspaceTitle(&b.newWS, a.workspaceChoices(m, workspaces))
						ui.Text(m.DiscDefaultWorkspaceNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
					}
				})
			}
			ready := strings.TrimSpace(b.newTitle) != "" && p != nil && (b.newMode == 0 || strings.TrimSpace(b.newWorktree) != "")
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this handler changes b.newOpen, b.newBusy, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					b.newOpen = false
					b.newBusy = false
				})
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if pressable(accentButton(m.DiscCreate()).Disabled(!ready || b.newBusy)).Clicked() && ready && !b.newBusy {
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
								q.app.disc.newOpen = false
								q.app.disc.newBusy = false
							}
							q.app.openDiscussion(d.Key)
						})
					}()
				}
			})
		})
	})
}

func (a *app) editDiscussionDialog() {
	c := ui.Current()
	t, m := c.Theme(), L()
	b := &a.disc
	f := &b.edit
	if !f.open || b.d == nil {
		f.open = false
		return
	}
	d := b.d
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep f.open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&f.open, func() {
		ui.Column().Style(style.Width(460), style.Gap(12)).Children(func() {
			titleText(m.DiscEditTitle(), fsTitle)
			fieldInput(&f.title, m.DiscTitlePlaceholder()).AutoFocus()
			fieldArea(&f.desc, m.DiscDescPlaceholder(), 72)
			ui.Column().Style(style.Gap(6)).Children(func() {
				ui.Text(m.DiscDefaultWorkspace()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				wsList := a.byProject[d.info.ProjectID]
				if d.info.BotID != "" && len(a.workspaces) > 0 {
					wsList = a.workspaces
				}
				chooseWorkspaceTitle(&f.ws, a.workspaceChoices(m, wsList))
			})
			ready := strings.TrimSpace(f.title) != ""
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this handler changes f.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					f.open = false
				})
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if pressable(accentButton(m.CommonSave()).Disabled(!ready)).Clicked() && ready {
					f.open = false
					params := map[string]any{"discussion": d.key, "title": strings.TrimSpace(f.title), "description": strings.TrimSpace(f.desc)}
					if w := a.workspaceByLabel(f.ws); w != nil {
						params["workspace"] = w.ID
					}
					go a.discussionRequest().discCall("discussion.update", params)
				}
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
	c := ui.Current()
	t, m := c.Theme(), L()
	b := &a.disc
	f := &b.form
	if !f.open || b.d == nil {
		f.open = false
		return
	}
	d := b.d
	editing := d.member(f.id)
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep f.open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&f.open, func() {
		ui.Column().Style(style.Width(480), style.Gap(12)).Children(func() {
			title := m.DiscAddMemberTitle()
			if editing != nil {
				title = m.DiscEditMemberTitle()
			}
			titleText(title, fsTitle)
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
			ui.Column().Style(style.Gap(12)).Disabled(f.busy).Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if editing == nil && a == a.windowOwner() {
					a.ensureRolesLoaded()
					choicesCopy := slices.Clone(choices)
					wsChoicesCopy := slices.Clone(wsChoices)
					ui.Column().Style(style.Gap(6)).Children(func() {
						ui.Text(m.GroupChatRoleFromLibrary()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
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
									f.roleID = ""
									f.permission = ""
									return
								}
								rc := a.findGlobalRole(roleID)
								if rc == nil {
									return
								}
								f.roleID = rc.ID
								f.name = rc.Name
								f.role = rc.Description
								f.permission = rc.Permission
								if rc.Agent != "" && slices.Contains(choicesCopy, rc.Agent) {
									f.agent = rc.Agent
									f.model, f.effort, f.modelLabel = rc.Model, rc.Effort, ""
									if agentCanConfigureModel(f.agent) && a.modelsSupported() {
										a.ensureAgentModels(f.agent, false)
									}
								} else if rc.Agent == "" {
									f.model, f.effort, f.modelLabel = "", "", ""
								}
								if rc.DefaultWorkspaceID != "" {
									for _, wc := range wsChoicesCopy {
										if wc.ID == rc.DefaultWorkspaceID {
											f.ws = wc.Label
											f.mode = 0
											break
										}
									}
								}
							},
						})
						if roleEscaped {
							f.open = true
						}
					})
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if len(choices) == 0 {
					ui.Text(m.TasksNoAgents()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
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
						},
					})
					if pickerEscaped {
						f.open = true
					}
				}
				fieldInput(&f.name, m.DiscMemberNamePlaceholder()).AutoFocus()
				fieldArea(&f.role, m.DiscRolePlaceholder(), 56)
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if agentCanConfigureModel(f.agent) && !a.modelsSupported() {
					ui.Row().Style(style.Gap(8)).Children(func() {
						ui.Box().Style(style.Grow(1), style.Basis(0)).Children(func() { fieldInput(&f.model, m.DiscModelPlaceholder()) })
						ui.Box().Style(style.Grow(1), style.Basis(0)).Children(func() { fieldInput(&f.effort, m.DiscEffortPlaceholder()) })
					})
				}
				ui.Column().Style(style.Gap(6)).Children(func() {
					if isGit {
						segmented(&f.mode, m.DiscWorkDir(), m.DiscExistingWorkspace(), m.DiscNewWorktree())
					}
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if isGit && f.mode == 1 {
						fieldInput(&f.worktree, m.TasksBranchPlaceholder())
						ui.Text(m.DiscWorktreeNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
					} else {
						chooseWorkspaceTitle(&f.ws, a.workspaceChoices(m, wsChoices))
						note := m.DiscSharedDirNote()
						switch {
						case d.info.Mirror:
							note = m.CollabLocalWorkspaceNote()
						case !isGit:
							note = m.DiscNoGitNote()
						}
						ui.Text(note).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
					}
				})
				if d.collab != nil {
					a.memberAccessField(d, f)
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if editing != nil && editing.TaskID != "" {
					ui.Column().Style(style.Gap(6)).Children(func() {
						// TODO(mygo 1.0): ui.Checkbox takes a signal in 1.0, not a pointer: keep f.applyNow in a *ui.Signal and pass it
						ui.Checkbox(&f.applyNow, m.DiscApplyNow()).Key("apply-now")
						ui.Text(m.DiscApplyNowNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
					})
				}
			})
			ready := len(choices) > 0 && strings.TrimSpace(f.name) != "" && (f.mode == 0 || strings.TrimSpace(f.worktree) != "") &&
				(f.access != 2 || f.accessValue() != "")
			ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): this handler changes f.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					f.open = false
				})
				verb := m.DiscAddMember()
				if editing != nil {
					verb = m.CommonSave()
				}
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if pressable(accentButton(verb).Disabled(!ready || f.busy)).Clicked() && ready && !f.busy {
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
				}
			})
		})
	})
}
