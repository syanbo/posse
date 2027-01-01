// Package app 是 posse 的原生窗口（MyGo 原生 UI）：侧栏列出项目和工作区，
// 右侧以标签页显示工作区里的终端。终端由常驻进程托管，窗口只接入当前可见的那一个，
// 关掉窗口或切换标签不会影响 agent。
package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/cliinstall"
	"posse/internal/daemon"
	"posse/internal/errtext"
	"posse/internal/gitx"
	"posse/internal/procmem"
	"posse/internal/projicon"
	"posse/internal/remote"
	"posse/internal/rpc"
	"posse/locales"
)

type project struct {
	ID, Name, Path, Kind string
	SingleRepo           bool // 关掉了"识别多个 Git 仓库"
	SortOrder            int  // 服务端保存的侧栏排序序号（0 表示未手动排过序）
}

type agentState struct {
	Status, Message           string
	SessionID, TranscriptPath string
	Title                     string // posse session title 起的会话名
	BackgroundWait            bool   // 主线程已空闲，但仍有定时或非子 agent 后台任务
}

type terminalInfo struct {
	ID, WorkspaceID, Title, Agent string
	BotID                         string // 以全局角色启动的独立终端归属角色 ID
	ExitedAgent                   string // 退出回 shell 后保留的上次 agent 名，已固定会话继续显示原图标
	SessionID                     string // 休眠或未恢复时保留的会话 ID
	SessionTitle                  string // 退出或未恢复时保留的显式会话标题，优先级高于任务标题
	FallbackTitle                 string // 退出或恢复 shell 时保留的兜底标题，优先级低于任务标题
	Dir                           string // 终端启动时的目录
	AgentState                    *agentState
	AntigravityDir                string
	AntigravityDirs               []string
	Running                       bool
	CreatedAt                     time.Time // 终端启动时间（用于侧栏相对耗时与排序）
	ExitCode                      *int
	Pid                           int    // 终端里 shell 的进程，底栏的内存浮窗按它的进程树统计
	WaitingTasks                  bool   // 里面的 agent 正阻塞在 posse task wait 上（旧常驻进程没有这个字段）
	PhoneSized                    bool   // 手机正看着，终端按手机的尺寸排版（旧常驻进程没有这个字段）
	SizeOwnerKind                 string // 当前控制尺寸的一方类型：phone | desktop
	SizeOwnerID                   string // 当前控制尺寸的一方标识（桌面为 ClientID）
	SizeOwnerLabel                string // 当前控制尺寸的一方展示名（如主机名）
	Name                          string // 用户改的标签名，常驻进程记着（terminal.rename），手机也用它
	Lost                          bool   // 上一个常驻进程留下、还没恢复：接入时常驻进程才拉起它
	Pinned                        bool   // 已固定在侧栏的 Agent 会话
	Parked                        bool   // 已固定且关闭标签后的休眠态：只留在侧栏，点击再拉起
	RunGen                        int64  // 终端运行代次：同 ID 原地恢复出新进程时递增，界面据此断开旧连接重连
	Unread                        bool   // 本轮完成了还没看，常驻进程记着（旧常驻进程没有这个字段）
	CanUndoTurn                   bool   // 存在可撤回的上一轮 Agent 工作区改动（旧常驻进程无此字段）
	CanRedoTurn                   bool   // 存在可重做的已撤回轮次改动（旧常驻进程无此字段）
	LastTurnFiles                 int    // 最近一轮可撤回改动涉及的文件数
	RedoTurnFiles                 int    // 最近一轮可重做改动涉及的文件数
	UndoTurnSeq                   uint64 // 栈顶可撤回快照序号，供服务端防错轮次覆盖
	RedoTurnSeq                   uint64 // 栈顶可重做快照序号，供服务端防错轮次覆盖
	Lark                          bool   // 活跃飞书机器人/群分身绑定的讨论 worker（旧常驻进程没有这个字段）
	DiscussionID                  string // 托管该终端的群聊 ID（旧常驻进程没有这个字段）
	DiscussionTitle               string // 托管该终端的群聊标题
	MemberName                    string // 托管该终端的群聊成员名
	Permission                    string // 活跃 Agent 终端的当前权限档位（ask | skip | readonly）
	CanDetachToWritable           bool   // 只读托管终端是否允许人类显式脱离并热重启为可写个人会话
}

// navTarget 是侧栏一行选中的东西：工作区，或其中的一个 agent 会话（term 非空）。
type navTarget struct{ ws, term string }

// wsRepo 是多仓库 worktree 工作区里的一个仓库：在工作区里的相对路径和它的基准分支。
type wsRepo struct{ Path, Base string }

type workspace struct {
	ID, ProjectID, Name, Path, Kind, Branch, BaseRef, Project, Label string
	Terminals                                                        []terminalInfo
	// Repos 是多仓库目录上的 worktree 工作区里的各个仓库，这时 BaseRef 为空
	Repos []wsRepo
	// Missing 是目录已经不在了（在外面删掉或挪走，又没被 dropGoneWorktrees 自动移除），窗口每秒查一次
	Missing bool `json:"-"`
	// Shown 是从别处加进来的 worktree 显示的名字：它当前的分支（目录名常和仓库同名，看不出是哪个）；
	// 空时用 Name。只用来显示，CLI 和常驻进程照旧认 Name
	Shown string `json:"-"`
}

type taskInfo struct {
	ID, Title, Coordinator, Worker, Group, Status string
	DiscussionID                                  string // 讨论成员的专用 worker
	ScheduleID                                    string // 定时任务专属 worker：由定时收件箱统一通知
}

type daemonStatus struct {
	FootprintKB  int64
	Terminals    int
	Running      int
	Home         string            `json:"home"`
	Awake        *awakeStatus      // 旧常驻进程没有防休眠时为空
	Usage        *planStatus       // 旧常驻进程没有套餐用量时为空
	Version      string            `json:"version"`
	Build        string            `json:"build"` // 旧常驻进程没有这个字段时为空
	Edition      string            `json:"edition"`
	Pid          int               `json:"pid"`
	StartedAt    time.Time         `json:"startedAt"`
	GitTraceSeq  int64             `json:"gitTraceSeq"`  // 终端 git 命令记录的最新序号，旧常驻进程没有时为 0
	HistoryGen   uint64            `json:"historyGen"`   // 会话索引做完的次数，旧常驻进程没有时为 0
	SnippetsRev  int64             `json:"snippetsRev"`  // 常用提示词片段版本号，旧常驻进程没有时为 0
	MobileOnline []string          `json:"mobileOnline"` // 现在连着的手机，旧常驻进程没有这个字段
	DeskViewer   string            `json:"deskViewer"`   // 正在看桌面的手机
	DeskSeq      uint64            `json:"deskSeq"`      // 远程桌面状态单调序号
	DeskMissing  []string          `json:"deskMissing"`  // 看桌面缺的授权：screen、accessibility
	Agents       []string          `json:"agents"`       // 目标主机装了的 agent，旧常驻进程没有、或还没检测完时为 nil
	Chat         *rpc.ChatLocation `json:"chat,omitempty"`
	Sandbox      *sandboxStatus    `json:"sandbox,omitempty"`
}

type sandboxStatus struct {
	Backend   string    `json:"backend"`
	Available bool      `json:"available"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
}

// termView 是当前接入的终端：界面侧的终端内核，它持有到常驻进程的连接。
type termView struct {
	id      string
	term    *terminal.Terminal
	conn    *client.Conn
	runGen  int64
	request appRequest
	// dir 是 shell 报告的当前目录（OSC 7），每帧取一次：终端的回调持着终端的锁，不能再调 term.Dir
	dir string
	// attached 是接入的时间，painted 是屏幕上出现过内容；两者给 startingHint 用
	attached time.Time
	painted  bool
	copySeq  atomic.Uint64 // 每次复制或远端复制转发递增，避免迟到的 RPC 覆盖更新的剪贴板内容
	find     termFind
	area     ui.Element // 终端容器节点，供 openLink 同步采样点击局部坐标
}

type app struct {
	c   *client.Client
	win *mygo.Window
	// 视图上下文的主机归属创建后不变；连接、控制身份的变化只由 host 管理。
	host              *hostSession
	views             *hostViews
	sshAuth           *sshAuthentication // 窗口共用，只由 windowOwner 持有。
	hosts             *hostConnections
	hostMenu          hostMenuState
	hostDlg           hostDialogState     // 窗口共用，只由 windowOwner 持有
	direct            directSettingsState // 本机免 SSH 多流 QUIC 被控管理状态（仅由 windowOwner 持有）
	connecting        bool
	connectedHost     remote.Host     // 当前已连上 SSH 隧道时的真实主机快照（独立于弹窗编辑草稿）
	platform          string          // 最近一次连上目标 daemon 时的操作系统（darwin/linux），断开后保留判断
	remoteInfo        *rpc.RemoteInfo // 最近一次通过 daemon.info 读取到的远端节点快照（仅内存，供非活动或断开态概览参考）
	upgrading         atomic.Bool     // 远端无头服务端热升级进行中（跨界面线程与轮询协程读写）
	upgradeHandingOff atomic.Bool     // 已进入 daemon.handoff 阶段：仅此短窗口内抑制心跳断线与轮询报错，上传阶段继续续租
	upgradeStage      remote.Stage
	upgradePct        float64
	upgradeErr        string
	upgradeNotice     string
	upgradeCancel     context.CancelFunc
	upgradeCheck      *remote.ServerUpgradeCheck
	upgradeCheckKey   string
	upgradeChecking   bool
	upgradeCheckErr   string
	upgradeCheckGen   uint64
	connectStage      remote.Stage
	connectPct        float64
	viewID            string
	viewGeneration    atomic.Uint64
	windowFocused     atomic.Bool // 实际窗口焦点，由本机上下文持有

	// 讨论页（discussions.go）：轮询在后台协程里读 discWant、discSeq
	disc        discBoard
	discView    discViewer     // 窗口级近全屏媒体浮层（图片 / SVG / 视频，讨论、对话与历史共用）
	mdPreview   mdPreviewState // 窗口级 Markdown 内容放大浮层（表格 / Mermaid / 代码块）
	discThumbs  discThumbs     // 讨论里图片附件的缩略图：整个窗口一份，换讨论不清空，后台解码的并发按它算
	discMu      sync.Mutex
	discWant    string // 要取详情的讨论
	discWantRev int64  // 它已有的版本，0 要全量
	discWantGen int64  // 意图的代号，换讨论、跳到最新时加一（discGen）
	discSeq     atomic.Int64
	discLoaded  bool // 拿到过一次列表：之后的变化才发通知

	discRefreshMu   sync.Mutex
	lastDiscPoll    *discPoll
	lastDiscRequest discussionRequest
	// trashItem 把文件移到废纸篓，nil 时用 mygo.Shell.TrashItem（要主线程跑着）；测试里换掉
	trashItem func(path string) error
	// mainUpdate 把函数交给主线程跑，为 nil 时用 win.Update；测试里直接跑
	mainUpdate func(func())

	projects            []project
	workspaces          []workspace
	tasks               []taskInfo
	daemon              daemonStatus
	planBusy            bool      // 套餐用量正在刷新
	planAutoAt          time.Time // 用量浮层上次自动补查的时间
	selfKB              int64
	termKB              int64 // 所有终端进程树的内存，底栏的总内存要加上它
	loaded              bool
	err                 string
	dismissedErr        string // 用户关掉的那条侧栏错误：同一条后台重试不再弹
	dismissedSandboxErr string // 用户关掉的沙箱自检告警指纹：恢复后自动清零

	// 由 apply、applyTasks 算好的派生数据，免得每帧重算
	byProject     map[string][]workspace   // 项目 ID → 它的工作区，主工作区在前
	remoteWorkers map[string][]sessionNode // 派发方终端 ID → 它派到别的工作区的 worker（影子行），indexRemoteWorkers 算
	// linkHandles 是跨工作区连线要定位的行（会话按终端 ID，工作区列表按 "list:"+项目 ID）。
	linkHandles map[string]ui.Element
	workerTitle map[string]string    // worker 终端 ID → 任务标题，标签页和侧栏上显示
	workerTask  map[string]*taskInfo // worker 终端 ID → 进行中或最后一个任务，O(1) 查找
	taskByID    map[string]*taskInfo // task ID → 任务快照，供正文任务芯片 O(1) 查找
	taskIdxPtr  *taskInfo            // 上次建索引时 a.tasks 底层数组首元素指针，防等长替换未重索引
	taskIdxLen  int                  // 上次建索引时 len(a.tasks)
	taskIDsGen  uint64               // 已知任务 ID 集合增减代数（状态轮询不变，避免无谓重绘）
	taskOpenSeq uint64               // 任务号异步 task.show 跳转单调序号，丢弃过时响应
	coordOf     map[string]string    // worker 终端 ID → 派发它的终端（用户派发的没有），侧栏把 worker 排在它下面
	runningFor  map[string]int       // 派发方终端 ID → 它还在进行中的任务数
	groupCount  map[string]int       // 任务组 ID → 同组任务数（>1 时允许并排对比）
	setupTrust  setupTrustView       // 仓库 .posse/worktree-setup 审阅与信任弹窗
	taskGroup   taskGroupView        // 多模型任务并排对比弹窗
	navProjects []project            // 侧栏这一帧遍历的项目，复用底层数组
	plugins     pluginHostState      // 本机插件目录、L0 主题、脚本与 plugin.subscribe 状态（只由 windowOwner 持有）
	themePick   themePickerState     // 快捷颜色主题实时预览面板（⇧⌘T，只由 windowOwner 持有）
	themeEdit   themeEditorState     // 可视化自定义主题编辑器弹框（只由 windowOwner 持有）
	screenSaver screenSaverState     // 本机全屏隐私屏保运行时状态（只由 windowOwner 持有）

	selected              string                // 侧栏选中的工作区 ID
	revealSel             bool                  // 下一帧把选中项滚进可见区
	revealKeepWS          string                // 启动恢复滚动的目标工作区：仅对该工作区保留已收起的侧栏分组，不吞掉后续显式跳转
	activeTerm            map[string]string     // 工作区 ID → 选中的终端 ID
	resumingSeq           uint64                // 显式唤醒请求序号
	resumingParked        map[string]parkResume // 正在显式唤醒（terminal.resume）的固定休眠会话，绑定请求身份防跨主机残留
	restarting            map[string]bool       // 正在快速重启（terminal.restart）的终端 ID，防重复触发
	turnRestoring         map[string]bool       // 正在执行轮次快照撤回/重做（terminal.turnUndo/turnRedo）的终端 ID，防重复触发
	parkedPreview         parkedPreviewView     // 当前工作区主区域正在只读预览的固定休眠会话
	cardMode              map[string]bool       // 终端 ID → 是否显示 B 面结构化卡片流
	cardViews             map[string]*sessionCardView
	cardViewClock         uint64            // B 面视图 LRU 访问单调时钟
	chatUnsupportedTarget string            // 已确认不支持 session.chat.v1 的目标代次（inst:<id> / pid:<pid>），热升级后自动重试
	cardOpen              atomic.Int32      // 当前可见的 B 面卡片流挂载计数，供状态轮询通知常驻进程开启历史目录监视
	sectionsOpen          map[string]*bool  // 项目 ID → 侧栏分组是否展开
	workersOpen           map[string]*bool  // 派发方终端 ID → 侧栏里它的 worker 是否展开（默认展开，不记进 ui.json）
	runOrder              []string          // 侧栏「运行中」里会话的顺序（终端 ID），nil 表示下一帧按状态重排
	pollDown              bool              // 最近一次轮询连不上常驻进程，侧栏的会话列表是旧的
	navOrder              []navTarget       // 侧栏看得见、可选中的行，按显示顺序，供方向键移动
	navCur                int               // navOrder 里当前选中的行，没有时为 -1
	lastStatus            map[string]string // 终端 ID → 上次看到的 agent 状态，用于通知
	badge                 int               // Dock 角标现在显示的数，只由窗口 owner 持有
	setBadge              func(int)         // 测试替换系统角标输出，nil 时调用 MyGo
	// 轮询上次交给界面的数据，没变就不更新界面；refreshMu 保护
	workspaceHeads workspaceHeadCache
	lastPoll       *pollResult
	lastPollClient *client.Client       // 换身份后的首轮必须重新提交，旧回调可能在主线程排队时失效
	paneGone       map[string]time.Time // 分栏里记着、列表里不见了的终端 → 第一次不见的时间（prunePanes）
	paneDue        atomic.Bool          // paneGone 里有等着到期的：轮询结果没变、不走 apply 时轮询也在界面线程上跑一次 prunePanes
	termAt         time.Time            // 上次统计终端内存的时间（轮询协程里用）
	lastTerm       int64
	pollForce      atomic.Bool   // 下一次轮询无论有没有变化都交给界面
	pollWake       chan struct{} // 切回本机或热交接后立刻唤醒轮询，不等下一个 1 秒周期
	refreshQueued  atomic.Bool   // selectSchedule 排的那次轮询还没开始
	// shade 是窗口上一帧的深浅：0 还没画过，1 浅色，2 深色；轮询报给常驻进程（statusParams）
	shade        atomic.Int32
	inlineImages atomic.Int32 // 0=未初始化，1=关闭，2=开启；供轮询线程无锁随 daemon.status 上报
	// panes 是主区域每格接入的终端（下标同 cols，选中的不是终端的格为 nil）；pane 是焦点所在的格
	panes [maxColumns]*termView
	pane  int
	cols  []colView // 这一帧显示的几格（syncColumns 定），没分栏时只有一格
	tree  *nodeView // 这一帧显示的分割树
	// cellSize 是各格内容区上一帧的大小，判断还分不分得开
	cellSize [maxColumns]ui.Point
	// paneRef 是各分栏格内容区的元素引用，用于判断键盘焦点是否在其它分栏格中
	paneRef [maxColumns]ui.Element
	sigs    appSignals
	// docFocusPane 是正在画的文件所在格是否为焦点格（columnBody 设，docArea / docFind 用）
	docFocusPane bool
	// frameSeq 每帧 build 递增，用于识别本帧未渲染的视频并自动暂停。
	frameSeq uint64
	// carryFind 是被常驻进程断开、等着重新接入的终端的查找栏，键是终端 ID
	carryFind     map[string]termFind
	fontSize      float32
	editorSize    float32
	termFamily    string // 终端字体，空是默认
	editorFamily  string // 编辑器字体，空是默认
	settingsTab   string // 设置页左边选中的分类，空是第一个
	settings      settingsWindowState
	rolesWin      rolesWindowState
	profile       profileState
	lark          larkUIState
	avatars       map[string]avatarEntry // 头像图片，键是摘要
	roleAvatars   map[string]avatarEntry // 全局角色自定义头像缓存，键是摘要（仅由 windowOwner 持有）
	locale        string                 // 设置页选的界面语言（mygo.App.ChosenLocale），空是跟随系统
	termPick      fontPick
	editorPick    fontPick
	editorDemo    *editor.State // 设置页编辑器预览的只读编辑器，第一次打开时建
	permission    string        // agent 的权限档位，存在 $POSSE_HOME/agents.json
	disabled      []string      // 设置里关掉的 agent，也在 agents.json
	agentOrder    []string      // 设置里拖动排序后的 agent 顺序，也在 agents.json
	restoreAll    bool          // 常驻进程启动时恢复全部终端，也在 agents.json
	historyRecall bool          // 允许个人终端回溯近期会话与调用 history read，也在 agents.json（默认关闭）
	chatDir       string        // 草稿目录，也在 agents.json（chat.go）
	worktreeDir   string        // 托管 worktree 根目录，也在 agents.json（chat.go）
	chatAdding    *appRequest   // 正在登记聊天项目的固定请求，旧结果不清掉后来的请求。
	chatPicker    *chatLaunchPicker
	home          string          // $POSSE_HOME，ui.json 所在目录；为空时不保存
	state         uiState         // 写进 ui.json 的界面状态
	webHist       webHistoryStore // 网页与本地 HTML 访问历史（$POSSE_HOME/web-history.json）

	// 定时任务
	sched  schedulesView
	lastWS string // 上次选中的工作区：关掉定时任务、历史等页面后回到这里
	// wantSched 由界面线程写、轮询协程读：当前正在看哪个定时任务详情
	wantMu    sync.Mutex
	wantSched string

	history            historyView
	usage              usageView                 // 右侧"技能与工具"面板
	cheat              cheatView                 // 右侧"命令速查"面板
	panelShown         float32                   // 右侧面板滑入的进度，1 是停稳了
	panelAnim          *ui.Animated              // 主窗口右侧浮层面板的动画源，供悬浮按钮与浮层零重建响应式读取
	sideAnim           *ui.Animated              // 左侧栏滑移动画源，供顶栏 barInset 零重建连续避让
	filesAnim          *ui.Animated              // 右侧文件栏滑移动画源，供标签栏按钮组零重建连续留位
	keptAnims          map[string]*keptAnimState // 跨 reactive 重建保活的折叠/箭头动画进度，避免局部重建打断过渡
	recent             recentView                // 右侧历史面板
	recentOpen         atomic.Int32              // 右侧历史面板挂载计数，供状态轮询通知常驻进程开启历史目录监视
	skills             skillsView                // 侧栏的「技能」页
	roles              rolesView                 // 侧栏的「角色」页
	groupChatsOpen     *bool                     // 工作区侧栏置顶「群聊」分组是否展开
	botTreeOpen        map[string]*bool          // 侧栏各机器人并行会话树的展开状态（默认收起，打开/新建会话时自动展开）
	skillsTab          skillsPanelView           // 文件栏的「技能」页签
	instTab            instructionsPanelView     // 文件栏的「指令」子页签
	memTab             memoryPanelView           // 文件栏的「记忆」子页签
	skillChange        skillChangeView           // 开关技能的确认框
	skillInstall       skillInstallView          // 安装技能的对话框
	skillRun           skillRunView              // 技能的安装、更新、删除：对话框里嵌终端跑命令
	hiddenTerms        map[string]bool           // 不进标签栏和侧栏的终端（技能命令的对话框里那个）
	skillNew           skillNewView              // 新建项目技能的对话框
	instNew            instructionNewView        // 新建项目指令的对话框
	memNew             memoryNewView             // 新建记忆的对话框
	memPreview         memoryPreviewView         // 只读记忆预览对话框（Codex SQLite）
	posseSkills        posseSkillsView           // Posse 自带技能装了没有（posseskills.go）
	images             imagesView                // 右侧图片面板
	mobile             mobileView                // 设置窗口「手机」页与底栏在线浮窗状态
	mem                memView                   // 底栏的内存浮窗
	memOpen            atomic.Int32              // 内存浮窗挂载计数（只由 windowOwner 持有），供后台轮询无锁读取
	memHover           atomic.Int32              // 底栏内存芯片悬停计数（只由 windowOwner 持有），供后台轮询无锁读取
	displayedSelfKB    atomic.Int64              // 主线程最近一次写到界面的窗口自身内存（KB，只由 windowOwner 持有），供轮询无锁对齐 lastPoll
	planOpen           bool                      // 状态栏的套餐用量详情
	planScroll         ui.ScrollState            // 套餐用量浮层滚动位置（跨刷新保留）
	scrollSlots        map[string]*keyedScroll   // 各响应式面板/浮层的持久化滚动位置槽位
	emptyHeight        float32                   // 空工作区页滚动区上一帧的高度
	emptyWidth         float32                   // 空工作区页滚动区上一帧的宽度
	files              map[string]*filesView     // 工作区 ID → 文件标签
	preview            *filesView                // 临时外部文件预览视图（不持久化到 ui.json）
	cliInfo            cliinstall.Info           // 缓存的 CLI 安装状态，避免每帧系统调用
	cliInfoLoaded      bool
	cliInstallOpts     func() cliinstall.Options // 单测注入用，nil 时走默认配置
	openMu             sync.Mutex
	openReady          chan struct{}       // 本机首轮/重连同步完成后广播关闭
	pendingOpens       []pendingOpenEntry  // 冷启动或重连前到达的 OnOpenFile/OnOpenURL 请求队列
	pluginDev          pluginDeviceState   // L3 通用设备画布插件状态（Android / iOS 等）
	deskViewers        []*deskViewerWindow // 独立打开的 Mac 远程桌面观看窗口（仅 windowOwner 持有）
	quick              quickOpen           // ⌘P 快速打开
	defPick            defPick             // 几处同名定义的选择对话框（definition.go）
	unsaved            *unsavedAsk         // 问要不要保存修改的对话框
	unsavedSeq         uint64
	confirmCancel      func()
	confirmSeq         uint64
	confirmFocusCancel bool // 三按钮确认框（如关闭未固定会话）打开时仍聚焦取消，防误按回车
	// 菜单的 ⌘W 记在这里，下一帧再关标签
	menuCloseTab bool
	// 网页标签关联状态：弹窗表、最近视口尺寸（供后台标签 InitialSize）、动态菜单加速键状态与待粘贴槽位
	webPopups       *webPopupState
	lastWebSize     mygo.Size
	webMenuActive   bool
	webModalOpen    bool
	lastDark        bool
	pendingWebPaste *pendingWebPaste
	pendingSkill    *pendingSkillRename
	// 快捷键（keymap.go）：keyRec 是设置页里正在录的一项，keysVer 在改了快捷键后加一，edBind 是按它缓存的编辑器按键
	keyRec     *keyRecording
	keyQuery   string // 设置页快捷键的搜索词
	keysVer    int
	edBind     []editor.Binding
	edBindKeys int
	// Git：分支弹窗、输入框对话框、Push 对话框
	branchPop             *branchPopup
	snippets              snippetsState
	branchFolds           map[string]bool       // 分支弹窗里各组的展开状态，键是 recent、local、remote:<远端>，没有记过的用默认
	track                 map[string]*trackInfo // 工作区 ID → 当前分支的传入、传出提交数，标签栏的分支按钮用
	fetchAt               map[string]time.Time  // 项目和仓库相对位置 → 上次自动 fetch 的时间
	fetchRetry            map[string]time.Time  // 同位置仓库的下次准备或查询时间，不算作已发起
	targetPushes          []*targetPushOperation
	targetUpdates         []*targetUpdateOperation
	targetBranches        []*targetBranchOperation
	targetPaths           []*targetPathsOperation
	targetCommits         []*targetCommitOperation
	targetStashes         []*targetStashOperation
	targetWorkspaceMerges []*targetWorkspaceMerge
	targetHistories       []*targetHistoryOperation
	targetIntegrations    []*targetIntegrateOperation
	targetFetches         []*targetFetch    // 本主机的有界操作记录，包含仍需查询的原 ref
	gitRuns               []gitx.Run        // Git 操作记录里的命令（gitconsole.go），所有项目共用
	runWS                 map[string]string // 命令目录 → 所在工作区 ID（runWorkspace），工作区列表变了就清掉
	realPaths             map[string]string // 工作区路径 → 解析过符号链接的路径
	consoleErr            map[string]bool   // 有没在操作记录里看过的失败命令的目录，标签按项目带红点
	consoleQ              chan consoleWrite // 交给写 git-console.jsonl 的协程
	consoleLines          int               // git-console.jsonl 里有几行，攒多了重写
	consoleSorted         bool              // 读回的记录已经按项目限过条数（要等拿到工作区列表）
	consoleOnce           sync.Once
	traceSeq              int64 // 已经取到的终端 git 命令序号（git.trace），只在轮询协程里用
	traceLoaded           bool
	filesPanelRef         ui.Element
	doubleTaps            uint64                 // 上一帧看到的 mygo 双击修饰键计数（c.DoubleTap）
	quickGen              int                    // 随处搜索里文本、符号检索的编号（nextQuickGen）
	termAreaRef           [maxColumns]ui.Element // 每一栏的终端内容区（终端和它上面的查找栏）
	// 文件栏展开的进度：0 收起，1 打开，中间是动画
	filesPanelShown     float32
	filesPanelSlotW     float32 // 本帧文件栏实际占位宽度
	filesPanelAnimating bool    // 文件栏弹簧动画尚在进行中
	promptDlg           *promptState
	push                *pushState
	// 关窗口和退出的钩子里要读，用原子量
	dirtyCount            atomic.Int32  // 有未保存改动的文件数，每帧更新
	closeOK               atomic.Bool   // 用户处理完未保存的改动，放行这次关闭
	quitting              atomic.Bool   // 这次关窗口是退出引起的
	closeAutoSaveSeq      uint64        // 关窗自动保存的序号，屏蔽重复触发的旧回调
	windowClosingAutoSave bool          // 正在执行关窗前的自动保存，防止标签级关闭回退覆盖关窗确认框
	autoSaveDelayOverride time.Duration // 仅单测覆盖停止编辑后的自动保存防抖时长
	pendingMu             sync.Mutex
	pending               []func() // 测试里没有窗口时，update 交来的函数
	// imagesDrawn 是这一帧画没画图片面板，没画就放掉它的位图
	imagesDrawn bool
	// linkCard 是终端里点击文件链接或路径后弹出的卡片
	linkCard    *linkCard
	linkOpenSeq uint64 // 每次点击终端链接递增，丢弃同一主机上迟到的远端路径查询回调
	// linkChecks 缓存终端里的链接能不能打开（文件还在不在），悬停时每帧都要问
	linkChecks map[string]linkCheck
	// chatFileChecks 缓存对话 Markdown 里本地文件路径是否存在，避免每帧重复 os.Stat
	chatFileChecks map[string]linkCheck
	// viewed 按终端记 Codex 会话看过的图片路径，终端里只打印了文件名时靠它找到文件，见 viewed.go
	viewed map[string]*viewedImages
	// 悬停在终端里的图片链接上时预览：hoverImage 是图片路径，previews 是解码好的预览
	hoverImage           string
	hoverTerm            string // 悬停的是哪个终端里的链接：分栏时预览只画在那一栏
	hoverPreviewAnimated string // 已播过入场动画的悬停预览图路径，避免同图重建重播淡入
	// focusTerm 让下一帧把焦点交给终端：从文件栏拖文件进来后接着就能打字
	focusTerm      bool
	previews       map[string]ui.ImageSource
	hoverInfo      map[string]imageInfo      // 悬停预览下面的原图像素和文件大小，键和 previews 一样
	iconEdit       iconEditor                // 更换项目图标的对话框
	projIcons      map[string]projectIcon    // 项目自定义的图标，键是项目 ID
	projIconCache  map[string]ui.ImageSource // 项目图标的图片，键是文件名
	hostIconCache  map[string]hostIconEntry  // SSH 主机自定义图标的图片缓存，只由 windowOwner 持有
	previewLoading map[string]bool
	// lastPanel 是最后打开的右侧面板：关闭动画期间还要画它
	lastPanel string
	shownTab  [maxColumns]string // 各栏最近一次滚进可见范围的标签，见 revealTab
	termCtx   menuState          // 终端内容区的右键菜单（termMenu）
	sysMenu   sysMenu            // mygo 交来的编辑菜单（menu.go 的 presentMenu）
	termCtxID string             // 它是哪个终端的：切走了就不画
	// 正在改名的终端标签（终端 ID）和输入框里的文字，见 tabname.go
	renaming, renameText string
	renameRequest        appRequest
	lastPanels           panelSnap            // 上一帧的项目和它的文件栏、日志浮层开关（snapPanels）
	nameSent             map[string]string    // 已经交给常驻进程的标签名（terminal.rename），每个只发一次
	renameQ              chan termNameRequest // 交给按顺序发改名的协程（renameWorker）
	renameOnce           sync.Once
	tabStripW            [maxColumns]float32        // 各栏标签栏能放标签的宽度，变了就把当前标签再滚进来
	activeTabRef         [maxColumns]ui.Element     // 各栏当前激活标签节点，供标签栏缩窄后直接滚回视野
	tabScroll            map[string]*ui.ScrollState // 各工作区分栏标签栏的横向滚动状态（按 工作区:分栏ID 隔离）
	previewScroll        ui.ScrollState             // 临时预览顶栏标签的横向滚动状态
	// overPanelButton 是这一帧指针是否在标签栏的面板按钮上：在按钮上按下交给按钮切换，不算点了面板外面
	overPanelButton  bool
	resizingPanel    bool // 正在拖文件栏的左边缘，松手时写 ui.json
	resizingSide     bool // 正在拖侧栏的右边缘，松手时写 ui.json
	paneWidthSigs    map[*float32]*ui.Signal[float32]
	resizingSplit    string          // 正在拖的分栏线（gripKey），松手时写 ui.json
	splitGrab        float32         // 拖分隔线时指针相对分隔线的按下偏移
	splitDirty       bool            // 拖分隔线时已改动比例，松手或中止时写 ui.json
	splitDbl         string          // 双击平分的分隔线键，在本次按压松手前抑制进入拖拽态
	gripDrawn        bool            // 这一帧画了正在拖的分隔线
	split            bool            // 这一帧主区域分成了几格（syncColumns 定）
	focusHidden      bool            // 这一帧焦点格看不见（它的终端一时不在列表里）
	splitPending     map[string]bool // 正在为「向右分栏」新开终端的工作区
	sidebarShown     float32         // 侧栏滑进滑出的进度，1 是完全展开
	sidebarSlotW     float32         // 本帧侧栏实际占位宽度
	sidebarAnimating bool            // 侧栏弹簧动画尚在进行中
	resizingLog      bool            // 正在拖 Git 日志浮层的上边缘，松手时写 ui.json
	resizingCompare  bool            // 正在拖分支比较两栏之间的分隔条，松手时写 ui.json
	resizingStash    bool            // 正在拖储藏分页上下两栏之间的分隔条，松手时写 ui.json
	stashGripDrawn   bool            // 上一帧画了储藏分隔条；消失时兜底结束拖动并保存 ui.json
	rollback         rollbackDlg
	rollbackBox      dialogBox  // 回滚对话框拖到的位置、拉伸过的尺寸
	rollbackDiffBox  dialogBox  // 回滚对话框里点开的 diff 浮窗的
	pushBox          dialogBox  // Push 对话框的
	toasts           []ui.Toast // 等下一帧交给 mygo 显示的提示：后台操作完成时手里没有 Context

	// overBranchButton 是指针是否在状态栏的分支按钮上，作用同 overPanelButton
	overBranchButton bool

	// 新建工作区对话框
	creating      bool
	newRequest    appRequest
	newProject    string
	newName       string
	newAgent      int // newAgentChoices 的序号，0 是不启动 agent
	newPrompt     string
	newLaunch     map[string]agentLaunchPref // 新建工作区弹窗局部配置草稿，取消不落盘
	newLaunchOpen bool
	// 多仓库目录的项目上勾的仓库（在项目目录里的相对路径）：勾了就给它们各建 worktree，不勾是同一目录上的工作区
	newRepos    map[string]bool
	newReposFor string // newRepos 是哪个项目的，换了项目重来

	// 当前主机视图的 agent 模型目录缓存（按主机实例隔离，切主机不串台）
	modelCatalogs           map[string]agent.ModelList
	modelCatalogRev         uint64
	modelLoading            map[string]bool
	modelReqGen             map[string]uint64
	modelsUnsupported       bool
	modelsHostGen           uint64
	modelsSeenInfo          *rpc.RemoteInfo
	modelsStaleInfo         *rpc.RemoteInfo
	remoteInfoGen           uint64
	projectOrderSeq         uint64
	pendingProjectOrder     []string // 拖拽排序提交中的乐观顺序，防止下一次轮询回跳
	projectOrderMigrated    bool     // 本机旧 ui.json 的 ProjectOrder 已尝试迁入服务端
	projectOrderLocalTarget string   // 返回过 CodeUnknown 的 daemon 目标标识，实例/PID 变化后自动失效
	// 共享的右侧启动配置面板临时编辑态（搜索词、提示词、打开的 agent）
	launchPanel launchPanelState

	confirming      bool
	confirmTitle    string
	confirmSubtitle string
	confirmBody     string
	confirmVerb     string // 确认按钮的文字，说清楚会发生什么
	confirmDo       func()
	// confirmAltVerb、confirmAltDo 是确认框的另一个动作（confirmChoice），排在确认按钮左边；为空时没有
	confirmAltVerb string
	confirmAltDo   func()

	traces tracesView // agent 痕迹的确认框（traces.go）

	refreshMu sync.Mutex

	// 常驻进程跑的是旧包时交给本窗口的包接着跑（upgrade.go）
	upgrade upgradeState

	// 窗口自己的 Posse.app 被换掉后提示重开（relaunch.go）
	exe         exeWatch
	exeReplaced atomic.Bool // 轮询线程里只报一次
	staleApp    bool
	targetDir   *targetDirectory
	dialogOpen  bool       // 系统文件对话框开着（inDialog），不再开第二个
	staleHidden bool       // 这次窗口里收起了重开提示，底栏齿轮旁留一个圆点
	upd         selfUpdate // 自动更新的检查和下载（appupdate.go）
	updating    bool       // 正在换包、交接常驻进程，接着重开窗口

	// 本轮完成了还没看由常驻进程记（terminalInfo.Unread），桌面和手机共用；这里只管怎么画、什么时候报看过（unread.go）
	unreadAt map[string]time.Time // 第一次见到它没看的时刻，铃铛每轮摇动从这时起算
	viewing  string               // 窗口有焦点时正看着的会话，常驻进程还没收到看过之前它不画铃铛
	seenFor  string               // 已经为它报过看过的会话，同一次看只报一次
	focused  atomic.Bool          // 窗口有焦点：在后台时看着的会话也不算看过
}

// agentChoices 是本机装了、又没在设置里关掉的 agent，菜单和选项只列这些，按 agent.Known 的顺序。
func (a *app) agentChoices() []string {
	return slices.DeleteFunc(slices.Clone(a.installedAgents()), func(n string) bool { return slices.Contains(a.disabled, n) })
}

func (a *app) discussionAgentChoices() []string {
	return slices.DeleteFunc(a.agentChoices(), func(name string) bool { return !agent.CanJoinDiscussion(name) })
}

// installedAgents 优先用常驻进程的安装检测结果，按当前版本支持的 agent 过滤并套用设置里的自定义顺序（保留检测中/为空语义）。
func (a *app) installedAgents() []string {
	order := a.agentOrder
	if len(order) == 0 {
		if owner := a.windowOwner(); owner != nil {
			order = owner.agentOrder
		}
	}
	if a.daemon.Agents == nil {
		return agent.ApplyOrder(agent.FallbackAgents(), order)
	}
	out := make([]string, 0, len(a.daemon.Agents))
	for _, name := range a.daemon.Agents {
		if slices.Contains(agent.Known, name) {
			out = append(out, name)
		}
	}
	return agent.ApplyOrder(out, order)
}

// newAgentChoices 与新建工作区对话框的"同时启动"分段一一对应，0 是只建工作区。
func (a *app) newAgentChoices() []string {
	return append([]string{""}, a.agentChoices()...)
}

func agentTitles(agents []string) []string {
	out := make([]string, len(agents))
	for i, ag := range agents {
		out[i] = agentTitle(ag)
	}
	return out
}

// taskBoardID 是侧栏里"定时任务"模块在 ui.json 中的持久化 ID（保留历史键值 "tasks" 兼容已有排序）；工作区 ID 都以 w_ 开头，不会冲突。
const taskBoardID = "tasks"

const defaultFontSize = 14

// 窗口最小尺寸：默认宽的侧栏（272）旁边，默认字号的终端还有约 72 列；高度够放下对话框和 30 行左右的终端。
const minWindowWidth, minWindowHeight = 900, 560

func newWindowApp(c *client.Client) *app {
	a := newHostApp(c, c.Home)
	a.host = newHostSession(localHostID, windowClientLabel())
	a.hosts = newHostConnections(newHostViews(a))
	a.loadHostMenu()
	return a
}

// Run 打开窗口；必须在 main goroutine 调用。
func Run(c *client.Client) error {
	applyDefaultWindowMemoryLimit()
	// 同一 home 只开一个窗口：一开始就占住 app.sock，已有窗口在应答就把它叫到前面，自己退出
	ctl, err := listenCtl(CtlSocket(c.Home))
	if errors.Is(err, errCtlBusy) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := rpc.Call(ctx, CtlSocket(c.Home), "app.focus", nil, nil); err != nil {
			return fmt.Errorf("a Posse window is already open for %s but did not respond: %w", c.Home, err)
		}
		fmt.Fprintln(os.Stderr, "posse: a Posse window is already open for", c.Home)
		return nil
	}
	if err != nil {
		log.Printf("posse web: %v", err)
	}
	// 开发包放在别的窗口后面也照常画：验收工具从后面截图、操作它，不用把窗口叫到最前抢用户的屏幕。
	// 日常的包照旧被挡住时不画，省电
	ui.DrawWhenOccluded = daemon.RunningDevBundle()
	a := newWindowApp(c)
	a.exe = newExeWatch()
	views := a.views
	var pollDone chan struct{}
	var stopCtl func()
	a.projIcons = projicon.Load(a.home)
	a.traceGit()
	if a.state.FontSize > 0 {
		a.fontSize = a.state.FontSize
	}
	a.termFamily, a.editorFamily = a.state.TermFont, a.state.EditorFont
	a.editorSize = editorSizeOf(a.state)
	uiSmooth = a.state.UISmooth
	registerBundledFonts()
	setUIFont(a.state.UIFont)
	setUIType(a.state.UIFontSize, a.state.UIWeight, a.state.UIBoldWeight)
	if a.state.IconSize > 0 {
		iconSize = a.state.IconSize
	}
	// Run 之前注册 OnOpenFile / OnOpenURL：macOS 冷启动的 openURLs 事件可能早于 WhenReady 到达
	mygo.App.OnOpenFile(func(path string) {
		a.handleOSOpenFile(path)
	})
	mygo.App.OnOpenURL(func(raw string) {
		a.handleOSOpenURL(raw)
	})
	mygo.App.OnDidBecomeActive(func() {
		a.wakePoll()
		if a.win != nil {
			a.update(func() { a.refreshCLIInfo() })
		}
	})
	// Run 之前设好，窗口一出来就是选定的深浅和 L0 主题，不先按系统画一帧
	a.loadPluginsAndThemes()
	if _, forceDark := a.activeThemeAlwaysDark(); forceDark {
		mygo.Theme.SetSource(mygo.ThemeDark)
	} else {
		mygo.Theme.SetSource(themeSource(a.state.Theme))
	}
	registerHTMLResources()
	mygo.App.WhenReady(func() {
		a.win = mygo.NewWindow(mygo.WindowOptions{
			Title:         appName(),
			Width:         1200,
			Height:        780,
			MinWidth:      minWindowWidth,
			MinHeight:     minWindowHeight,
			StateKey:      "main",
			TitleBarStyle: mygo.TitleBarHidden,
			// 红绿灯在 40 高的顶栏里上下居中，和右边的应用名、侧栏开关、标签对齐（照 Orca）
			TrafficLightPosition: &mygo.Point{X: trafficLightX, Y: 13},
			Content:              ui.View(views.build),
		})
		a.syncWindowMaterial()
		if a.state.ThemeSyncClaude {
			a.syncClaudeThemeAsync(false)
		}
		a.watchClose()
		// 避免窗口隐藏、最小化或被其他全屏应用遮挡时触发 macOS App Nap 拖慢轮询心跳导致 15 秒租约过期；
		// KeepRunning 使用 NSActivityUserInitiatedAllowingIdleSystemSleep，不阻止系统空闲休眠。
		stopKeepRunning := mygo.Power.KeepRunning("Keep Posse desktop session heartbeat active")
		mygo.App.OnQuit(stopKeepRunning)
		mygo.Power.OnResume(func() { a.wakePoll() })
		mygo.Power.OnUnlockScreen(func() { a.wakePoll() })
		mygo.App.OnQuit(a.stopScreenSaver)
		mygo.App.OnQuit(a.unregisterGlobalShortcuts)
		mygo.App.OnQuit(a.closeAllPluginSurfaces)
		mygo.App.OnQuit(a.closeAllDeskViewers)
		mygo.App.OnQuit(a.closeSettingsWindow)
		mygo.App.OnQuit(a.closeRolesWindowForce)
		mygo.App.OnDidResignActive(func() {
			a.update(a.autoSaveOnBlur)
		})
		a.win.OnHide(func() {
			a.closeDockedPluginSurface()
			a.autoSaveOnBlur()
		})
		a.win.OnMinimize(func() {
			a.closeDockedPluginSurface()
			a.autoSaveOnBlur()
		})
		a.win.OnClosed(a.stopScreenSaver)
		a.win.OnClosed(a.closeAllPluginSurfaces)
		a.win.OnClosed(a.closeAllDeskViewers)
		a.win.OnClosed(a.closeSettingsWindow)
		a.win.OnClosed(a.closeRolesWindowForce)
		a.win.OnRestore(a.win.Invalidate)
		a.win.OnRestore(a.syncSnappedPluginSurfaces)
		a.win.OnShow(a.win.Invalidate)
		a.win.OnShow(a.syncSnappedPluginSurfaces)
		a.win.OnMove(a.syncSnappedPluginSurfaces)
		a.win.OnResize(a.syncSnappedPluginSurfaces)
		a.win.OnLeaveFullScreen(a.syncSnappedPluginSurfaces)
		a.startLocale()
		a.trackWebPopups()
		a.installMenu()
		a.watchFocus()
		a.startScreenSaverWatch(a.hosts.ctx)
		a.startPluginSubscription()
		a.startUpdates()
		a.update(a.readPosseSkills)
		mygo.App.OnNotificationClick(func(id string) {
			if a.screenSaverActive() {
				return
			}
			// 通知 ID 形如 posse:<工作区>:<终端>、posse-sched:<定时任务>:<运行> 或 posse-disc:<讨论>
			parts := strings.Split(id, ":")
			switch {
			case len(parts) == 3 && parts[0] == "posse":
				a.update(func() { a.openTerminal(parts[1], parts[2]) })
			case len(parts) == 3 && parts[0] == "posse-sched":
				a.update(func() { a.openSchedule(parts[1]) })
			case len(parts) == 2 && parts[0] == "posse-disc":
				a.update(func() { a.openDiscussion(parts[1]) })
			default:
				return
			}
			a.win.Show()
			a.win.Focus()
		})
		pollDone = make(chan struct{})
		go func() { defer close(pollDone); a.poll(a.hosts.ctx) }()
		if ctl != nil {
			stopCtl = a.serveCtl(ctl)
		}
	})
	err = mygo.App.Run()
	a.stopPluginSubscription()
	a.hosts.close()
	if pollDone != nil {
		<-pollDone
	}
	if stopCtl != nil {
		stopCtl()
	}
	flushUIStateSaves()
	return err
}

// windowShown 报告窗口在屏幕上：没隐藏、没最小化。
func (a *app) windowShown() bool {
	return a.win != nil && a.win.IsVisible() && !a.win.IsMinimized()
}

// statusParams 是轮询 daemon.status 的参数：带上终端在用的配色，常驻进程换到所有终端上，
// 新终端也按它起（见 daemon 的 windowColors）；窗口还没画过时不带，免得先报错一套
func (a *app) setRecentVisible(on bool) {
	if on {
		a.recentOpen.Add(1)
	} else {
		a.recentOpen.Add(-1)
	}
}

func (a *app) statusParams() any {
	a.history.mu.Lock()
	open := a.history.visible
	a.history.mu.Unlock()
	if !open {
		open = a.recentOpen.Load() > 0 || a.cardOpen.Load() > 0
	}
	p := map[string]any{}
	if open {
		p["history"] = true
	}
	switch a.shade.Load() {
	case 1:
		p["colors"] = windowColors(false)
	case 2:
		p["colors"] = windowColors(true)
	}
	switch a.inlineImages.Load() {
	case 1:
		p["inlineImages"] = false
	case 2:
		p["inlineImages"] = true
	}
	if len(p) == 0 {
		return nil
	}
	return p
}

func (a *app) wakePoll() {
	owner := a.windowOwner()
	if owner.pollWake == nil {
		return
	}
	select {
	case owner.pollWake <- struct{}{}:
	default:
	}
}

// poll 定期从常驻进程拉取项目、工作区和终端状态；常驻进程不在时拉起它。
func (a *app) poll(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for ctx.Err() == nil {
		current := a.displayed()
		if current == a && a.host != nil && !a.host.snapshot().Connected {
			a.connectLocal(ctx)
		}
		if current != a.windowOwner() {
			a.discussionRequest().refreshDiscussions()
		}
		if a.hosts == nil || a.hosts.heartbeat(current) {
			current.refresh()
			current.historyTick()
		} else if current == a.windowOwner() {
			a.discussionRequest().refreshDiscussions()
		}
		if a.hosts != nil {
			a.hosts.heartbeatBackground(current)
		}
		a.checkReplaced()
		a.checkHostsFile()
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-a.pollWake:
		}
	}
}

// 本机 socket 不可达时沿用启动流程，随后仍须重新协商身份，不能借 base client 写入。
func (a *app) connectLocal(ctx context.Context) {
	h := a.host
	generation := h.snapshot().Generation
	err := h.connectAt(ctx, a.c, generation)
	generation++
	if isDialError(err) && ctx.Err() == nil && a.displayed() == a && h.snapshot().Generation == generation {
		if err = a.c.EnsureDaemonContext(ctx); err == nil {
			err = h.connectAt(ctx, a.c, generation)
			generation++
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		a.update(func() {
			if a.displayed() == a && h.snapshot().Generation == generation {
				a.err = errtext.Text(err)
			}
		})
	}
}

// pollResult 是一次轮询拿到的、界面要显示的数据。内存按界面显示的精度（MB）记，
// 只有零头变了不算变化。
type pollResult struct {
	err         string
	projects    []project
	workspaces  []workspace
	tasks       []taskInfo
	schedules   []scheduleInfo
	schedOK     bool
	schedDetail *scheduleDetail
	schedUnsup  bool
	running     int
	daemonMB    string
	selfMB      string
	termMB      string
	totalMB     string
	daemonKB    int64
	selfKB      int64
	termKB      int64
	awake       *awakeStatus
	usage       *planStatus
	daemonInfo  daemonStatus // 版本、构建、pid、启动时间（设置页的"关于"用），连着的手机
}

func (a *app) refresh() {
	a.refreshRequest(a.request())
}

func (a *app) refreshRequest(q appRequest) {
	a.refreshMu.Lock()
	defer a.refreshMu.Unlock()
	if q.host == nil && a.host != nil {
		// 讨论动作可能请求刷新窗口，但桌面轮询仍须使用本机当前身份。
		generation := q.viewGeneration
		q = a.request()
		q.viewGeneration = generation
	}
	if !q.current() || q.client == nil {
		return
	}
	a.refreshQueued.Store(false)
	if a == a.windowOwner() && !q.client.Remote {
		defer a.discussionRequest().refreshDiscussions()
	}
	changed := a.lastPollClient != q.client
	if changed {
		a.traceSeq, a.traceLoaded = 0, false
	}
	ctx, cancel := context.WithTimeout(a.windowContext(), 5*time.Second)
	defer cancel()
	var r pollResult
	var st daemonStatus
	err := q.invoke(ctx, "project.list", nil, &r.projects)
	if isDialError(err) && q.host == nil && !q.client.Remote {
		// 有主机会话时由连接流程恢复，轮询不能绕过重新协商身份。
		if err = q.client.EnsureDaemonContext(a.windowContext()); err == nil {
			err = q.invoke(ctx, "project.list", nil, &r.projects)
		}
	}
	// 状态先取：后面的列表在版本对不上的旧常驻进程上可能失败，有了状态照样能发现版本差、自动交接
	statusOK := false
	if err == nil {
		// 带上终端在用的配色：常驻进程换到所有终端上，新终端也按它起（见 daemon 的 windowColors）
		err = q.invoke(ctx, "daemon.status", a.statusParams(), &st)
		statusOK = err == nil
		if statusOK {
			a.history.mu.Lock()
			a.history.indexGen = st.HistoryGen
			a.history.mu.Unlock()
			if !q.client.Remote && a == a.windowOwner() {
				a.noteSnippetsRevFromPoll(st.SnippetsRev)
			}
		}
	}
	if err == nil {
		err = q.invoke(ctx, "workspace.list", nil, &r.workspaces)
		if !q.client.Remote {
			r.workspaces = a.dropGoneWorktreesRequest(ctx, r.workspaces, q)
			for i := range r.workspaces {
				if _, err := os.Stat(r.workspaces[i].Path); errors.Is(err, fs.ErrNotExist) {
					// 记着的分支是旧的，不再显示；分支按钮和日志浮层也跟着收起
					r.workspaces[i].Missing, r.workspaces[i].Branch = true, ""
				}
			}
			a.workspaceHeads.apply(a.windowContext(), r.workspaces, gitx.HeadRef)
		}
	}
	if err == nil {
		err = q.invoke(ctx, "task.list", map[string]any{"compact": true}, &r.tasks)
	}
	if err == nil {
		// 旧版常驻进程或精简 mock 不含 schedule.list 时静默降级隐藏入口；非 unknown 失败保留上一份列表不清空
		if serr := q.invoke(ctx, "schedule.list", map[string]any{"compact": true}, &r.schedules); serr != nil {
			var re *rpc.Error
			if errors.As(serr, &re) && re.Code == rpc.CodeUnknown {
				r.schedUnsup = true
			}
		} else {
			r.schedOK = true
			if sid := a.wantedSchedule(); sid != "" {
				var sd scheduleDetail
				if q.invoke(ctx, "schedule.show", map[string]any{"id": sid, "limit": 30}, &sd) == nil {
					r.schedDetail = &sd
				}
			}
		}
	}
	if err == nil {
		a.pollGitTraceRequest(ctx, st.GitTraceSeq, q)
	}
	if !q.current() {
		return
	}
	if err != nil {
		r = pollResult{err: errtext.Text(err)}
		if statusOK {
			r.daemonInfo = daemonStatus{Version: st.Version, Build: st.Build, Edition: st.Edition, Pid: st.Pid, Home: st.Home, Terminals: st.Terminals, StartedAt: st.StartedAt, DeskViewer: st.DeskViewer, DeskSeq: st.DeskSeq}
			if !q.client.Remote {
				a.autoUpgrade(r.daemonInfo)
			}
			r.err = a.staleDaemonError(appL(), r.daemonInfo, err)
		}
	} else {
		self := int64(procmem.Footprint(os.Getpid()) >> 10)
		// 终端的进程树每 5 秒统计一次：几十个进程，几毫秒。窗口隐藏或最小化时底栏看不见，不统计；
		// 问窗口状态要切到主线程等它，所以也是 5 秒才问一次
		if time.Since(a.termAt) > 5*time.Second {
			a.termAt = time.Now()
			if !q.client.Remote && a.windowShown() {
				a.lastTerm = terminalsFootprint(r.workspaces)
			}
		}
		r.running, r.daemonKB, r.selfKB, r.termKB, r.awake = st.Running, st.FootprintKB, self, a.lastTerm, st.Awake
		r.usage = st.Usage
		r.daemonInfo = daemonStatus{Version: st.Version, Build: st.Build, Edition: st.Edition, Pid: st.Pid, Home: st.Home, Terminals: st.Terminals, StartedAt: st.StartedAt, MobileOnline: st.MobileOnline, DeskViewer: st.DeskViewer, DeskSeq: st.DeskSeq, DeskMissing: st.DeskMissing, Agents: st.Agents, Chat: st.Chat, Sandbox: st.Sandbox}
		r.daemonMB, r.selfMB, r.termMB, r.totalMB = mb(st.FootprintKB), mb(self), mb(a.lastTerm), mb(st.FootprintKB+self+a.lastTerm)
		if !q.client.Remote {
			a.autoUpgrade(r.daemonInfo)
		}
	}
	if !q.current() {
		return
	}
	if a.lastPoll != nil {
		if owner := a.windowOwner(); owner != nil {
			if disp := owner.displayedSelfKB.Load(); disp > 0 && a.lastPoll.selfKB != disp {
				a.lastPoll.selfKB = disp
				a.lastPoll.selfMB = mb(disp)
				if !q.client.Remote {
					a.lastPoll.totalMB = mb(a.lastPoll.daemonKB + disp + a.lastPoll.termKB)
				}
			}
		}
	}
	force := a.pollForce.Swap(false)
	if !force && !changed && a.lastPoll != nil && (samePoll(a.lastPoll, &r) || a.skipSelfOnlyMemoryPoll(a.lastPoll, &r, q.client.Remote)) {
		if r.err == "" && a.paneDue.Load() {
			q.updateScoped(func() {}, func() {
				if a.prunePanes(time.Now()) {
					a.markDirty()
				}
			})
		}
		return
	}
	prevPoll := a.lastPoll
	prevErr := prevPoll != nil && prevPoll.err != ""
	a.lastPoll, a.lastPollClient = &r, q.client
	// 若项目、工作区、任务、定时任务及常驻进程元信息都未变，仅内存/用量/防休眠变动时走细粒度信号，
	// 避免每秒内存抖动重建侧栏、导航栏、标签栏、文件面板及独立设置/角色窗。
	if !force && !changed && prevPoll != nil && r.err == "" && !prevErr && samePollCore(prevPoll, &r) {
		memOnly := reflect.DeepEqual(prevPoll.awake, r.awake) && reflect.DeepEqual(prevPoll.usage, r.usage)
		mark := a.markStatusDirty
		if memOnly {
			mark = a.markMemoryDirty
		}
		q.updateScoped(mark, func() {
			a.daemon.FootprintKB = r.daemonKB
			a.daemon.Running = r.running
			a.daemon.Awake = r.awake
			a.daemon.Usage = r.usage
			a.termKB = r.termKB
			a.setSelfKB(r.selfKB)
		})
		if a.paneDue.Load() {
			q.updateScoped(func() {}, func() {
				if a.prunePanes(time.Now()) {
					a.markDirty()
				}
			})
		}
		return
	}
	q.update(func() {
		if a.upgradeHandingOff.Load() && r.err != "" {
			return
		}
		a.pollDown = r.err != ""
		if r.err != "" {
			a.err = r.err
			// 设置「关于」靠它显示版本和更新、重启常驻进程的按钮
			if r.daemonInfo.Pid != 0 {
				a.daemon = r.daemonInfo
			}
			// 本机常驻进程失联时立刻退出穿透态恢复遮罩拦截；若 status 已成功但后续列表失败，仍同步最新 DeskViewer 与 Pid。
			if !a.remoteHost() && a == a.windowOwner() {
				if r.daemonInfo.Pid != 0 {
					a.onLocalDaemonPid(r.daemonInfo.Pid)
					a.syncScreenSaverDeskViewerFromPoll(r.daemonInfo.DeskViewer, r.daemonInfo.DeskSeq)
				} else {
					a.onScreenSaverDaemonLost()
				}
			}
			return
		}
		// 只清掉轮询自己报的连接错误，动作的报错留着等用户关掉
		if prevErr {
			a.err = ""
		}
		info := r.daemonInfo
		info.FootprintKB, info.Running, info.Awake, info.Usage = r.daemonKB, r.running, r.awake, r.usage
		a.daemon, a.termKB = info, r.termKB
		a.setSelfKB(r.selfKB)
		if info.Chat != nil && info.Chat.Path != "" && (q.client.Remote || !agent.HasCustomChatDir(a.home)) {
			a.chatDir = info.Chat.Path
		}
		// 先建 task 索引再 apply，确保 noticeStatus 与 badgeCount 能准确识别定时任务 worker（避免首轮误弹终端完成通知）
		a.applyTasks(r.tasks)
		// apply 会就地排序，r 还要留给下次比较
		a.apply(slices.Clone(r.projects), slices.Clone(r.workspaces))
		a.sched.unsupported = r.schedUnsup
		if r.schedOK {
			a.applySchedules(slices.Clone(r.schedules), r.schedDetail)
		}
		if !a.remoteHost() {
			a.invalidateDetachedPluginWindows()
			if a == a.windowOwner() {
				a.onLocalDaemonPid(info.Pid)
				a.syncScreenSaverDeskViewerFromPoll(info.DeskViewer, info.DeskSeq)
				a.refreshPluginDevicesOnDaemonReady()
			}
		}
	})
}

// samePoll 比较两次轮询界面看得到的部分；KB 精度的内存不比。
func samePoll(x, y *pollResult) bool {
	a, b := *x, *y
	a.daemonKB, a.selfKB, b.daemonKB, b.selfKB = 0, 0, 0, 0
	a.termKB, b.termKB = 0, 0
	return reflect.DeepEqual(a, b)
}

// samePollCore 比较除状态栏高频字段（内存、运行终端数、防休眠、套餐用量）之外的全部轮询结果。
func samePollCore(x, y *pollResult) bool {
	a, b := *x, *y
	a.daemonKB, a.selfKB, a.termKB, b.daemonKB, b.selfKB, b.termKB = 0, 0, 0, 0, 0, 0
	a.daemonInfo.SnippetsRev, b.daemonInfo.SnippetsRev = 0, 0
	a.daemonMB, a.selfMB, a.termMB, a.totalMB = "", "", "", ""
	b.daemonMB, b.selfMB, b.termMB, b.totalMB = "", "", "", ""
	a.running, b.running = 0, 0
	a.awake, b.awake = nil, nil
	a.usage, b.usage = nil, nil
	return reflect.DeepEqual(a, b)
}

// idleSelfMemHysteresisKB 是无运行中终端且未查看内存浮层时，仅窗口自身内存上升触发底栏刷新的最小增量阈值，
// 避免空闲态零星 Go 堆抖动反复重置 Metal 2 秒 trim 计时器。
const idleSelfMemHysteresisKB = 16 << 10

// samePollExceptSelf 比较两次正常轮询除窗口自身内存（selfKB/selfMB/totalMB）之外的全部界面可见字段。
func samePollExceptSelf(x, y *pollResult) bool {
	if x == nil || y == nil || x.err != "" || y.err != "" {
		return false
	}
	a, b := *x, *y
	a.daemonKB, a.selfKB, a.termKB = 0, 0, 0
	b.daemonKB, b.selfKB, b.termKB = 0, 0, 0
	a.selfMB, a.totalMB = "", ""
	b.selfMB, b.totalMB = "", ""
	return reflect.DeepEqual(a, b)
}

// setSelfKB 在界面主线程更新窗口自身内存，并同步写入 windowOwner 与无锁展示基准，
// 确保远端主机浮窗实时反映本机窗口内存，且短开闭浮窗后轮询基线不会与界面失步。
func (a *app) setSelfKB(selfKB int64) {
	a.selfKB = selfKB
	if owner := a.windowOwner(); owner != nil {
		if owner != a {
			owner.selfKB = selfKB
		}
		owner.displayedSelfKB.Store(selfKB)
	}
}

// skipSelfOnlyMemoryPoll 在轮询仅有窗口自身内存（selfMB）变化时决定是否跳过刷脏：
// 窗口空闲满 Metal 2s trimAfter 会释放 ~76MB 显存使 selfMB 下降，若此时为了更新右下角底栏数字重绘，
// 会立刻打断 trim 重建显存并在 3 秒后形成自激震荡。
// 远端视图底栏不展示本机 selfKB，仅在打开内存浮窗时放行；本机视图在打开内存浮窗或悬停底栏内存芯片时放行，
// 否则跳过仅 selfMB 下降及无运行中终端时低于迟滞阈值的微小上升。
func (a *app) skipSelfOnlyMemoryPoll(prev, cur *pollResult, remote bool) bool {
	if !samePollExceptSelf(prev, cur) {
		return false
	}
	owner := a.windowOwner()
	if remote {
		return owner == nil || owner.memOpen.Load() <= 0
	}
	if owner != nil && (owner.memOpen.Load() > 0 || owner.memHover.Load() > 0) {
		return false
	}
	if cur.selfKB <= prev.selfKB {
		return true
	}
	if cur.running == 0 && cur.selfKB-prev.selfKB < idleSelfMemHysteresisKB {
		return true
	}
	return false
}

// isDialError 判断是不是连不上常驻进程的 socket（没在运行）。
func isDialError(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// apply 在主线程更新状态，并为状态变化发通知。
func (a *app) apply(ps []project, ws []workspace) {
	if a.useServerProjectOrder() {
		switch {
		case len(a.pendingProjectOrder) > 0:
			sortProjects(ps, a.pendingProjectOrder)
		case hasServerProjectOrder(ps):
			// 服务端已有排序，直接以服务端返回的顺序为准，实现多端同步
		case len(a.state.ProjectOrder) > 0:
			sortProjects(ps, a.state.ProjectOrder)
			if !a.remoteHost() && !a.projectOrderMigrated && a.request().canWrite() {
				a.projectOrderMigrated = true
				a.submitProjectOrder(projectIDs(ps), true)
			}
		}
	} else {
		sortProjects(ps, a.state.ProjectOrder)
	}
	a.pruneProjectIcons(ps)
	for i := range ws {
		// ws 是浅拷贝，终端列表还和上次轮询的结果共用，排序前先复制
		ws[i].Terminals = slices.Clone(ws[i].Terminals)
		// 技能命令的对话框里嵌着的终端不进标签栏和侧栏，它的状态交给对话框
		ws[i].Terminals = slices.DeleteFunc(ws[i].Terminals, func(t terminalInfo) bool {
			if a.hiddenTerms[t.ID] {
				a.skillRunExited(t)
				return true
			}
			return false
		})
		sortTerminals(ws[i].Terminals, a.state.TermOrder[ws[i].ID])
		for j := range ws[i].Terminals {
			a.syncTermName(&ws[i].Terminals[j])
		}
	}
	sort.SliceStable(ws, func(i, j int) bool {
		if ws[i].Project != ws[j].Project {
			return ws[i].Project < ws[j].Project
		}
		return ws[i].Kind == "main" && ws[j].Kind != "main"
	})
	a.projects, a.workspaces, a.loaded = ps, ws, true
	a.indexWorkspaces()
	for id := range a.state.TermOrder {
		if a.workspace(id) == nil {
			delete(a.state.TermOrder, id)
		}
	}
	for id := range a.state.TermNames {
		if _, t := a.findTerminal(id); t == nil {
			delete(a.state.TermNames, id)
			delete(a.state.TermNameBases, id)
		}
	}
	for id, entry := range a.resumingParked {
		if !entry.req.current() {
			delete(a.resumingParked, id)
			continue
		}
		// 仅在终端已彻底消失时清理；已变为非休眠态时保留到 openParked 回调收尾，避免预览被提前自动清空。
		if _, t := a.findTerminal(id); t == nil {
			delete(a.resumingParked, id)
		}
	}
	a.prunePanes(time.Now())
	a.pruneCardViews()
	if len(ps) > 0 && len(a.state.CollapsedSections) > 0 {
		valid := make(map[string]bool, len(ps))
		for _, p := range ps {
			valid[p.ID] = true
		}
		kept := slices.DeleteFunc(slices.Clone(a.state.CollapsedSections), func(id string) bool { return !valid[id] })
		if len(kept) != len(a.state.CollapsedSections) {
			a.state.CollapsedSections = kept
			a.saveState()
		}
	}
	for _, p := range ps {
		a.sectionOpenPtr(p.ID)
	}
	// 只在选中的工作区被删掉时换到第一个；定时任务、历史、手机、设置、群聊和尚未建盘的虚拟草稿页不是工作区，要保留
	if a.selected == chatVirtualID {
		if w := a.chatWorkspace(); w != nil {
			a.selected = w.ID
		} else if !a.scratchPinned() && len(ws) > 0 {
			a.selected, a.revealSel = ws[0].ID, true
		}
	} else if !isBoard(a.selected) && !isDiscKey(a.selected) && a.workspace(a.selected) == nil && len(ws) > 0 {
		a.selected, a.revealSel = ws[0].ID, true
	}
	a.migratePanels()
	if !a.consoleSorted {
		a.consoleSorted = true
		a.trimGitRuns()
	}
	seen := map[string]bool{}
	for _, w := range ws {
		for _, t := range w.Terminals {
			if t.Parked {
				continue
			}
			a.noticeStatus(w, t)
			seen[t.ID] = true
			if !t.Unread {
				delete(a.unreadAt, t.ID)
			} else if _, ok := a.unreadAt[t.ID]; !ok {
				if a.unreadAt == nil {
					a.unreadAt = map[string]time.Time{}
				}
				a.unreadAt[t.ID] = time.Now()
			}
		}
	}
	for id := range a.lastStatus {
		if !seen[id] {
			delete(a.lastStatus, id)
		}
	}
	for id := range a.unreadAt {
		if !seen[id] {
			delete(a.unreadAt, id)
		}
	}
	a.updateBadge()
	a.notifyOpenReady()
	a.pruneFiles()
}

// indexWorkspaces 按项目分好工作区，侧栏每帧要用。
func (a *app) indexWorkspaces() {
	a.runWS = nil
	a.byProject = make(map[string][]workspace, len(a.projects))
	for _, w := range a.workspaces {
		a.byProject[w.ProjectID] = append(a.byProject[w.ProjectID], w)
	}
	a.indexRemoteWorkers()
	a.pruneLinkHandles()
}

func (a *app) noticeStatus(w workspace, t terminalInfo) {
	status := ""
	if t.AgentState != nil {
		status = t.AgentState.Status
	}
	prev, seen := a.lastStatus[t.ID]
	a.lastStatus[t.ID] = status
	if !seen || a.state.NotifyOff || a.screenSaverActive() {
		return
	}
	m := appL()
	title := noticeTitle(m, prev, status, t)
	if title == "" {
		return
	}
	// 未固定的机器人后台 worker 完成汇报已由 discNotice 发讨论通知，不重复弹终端「已完成」通知；
	// 定时任务专属 worker 完成汇报已由定时收件箱统一通知，同样不重复弹终端「已完成」通知；
	// 工具权限等等待处理（StatusWaiting）保留通知，但正在看对应讨论会话时不打扰。
	if status != agent.StatusWaiting {
		if isHiddenDiscWorker(t) {
			return
		}
		if a.isScheduleSuppressedTerminal(t) {
			return
		}
	}
	// 正在看的终端或所属讨论页不打扰
	if a.displayed() == a && a.win != nil && a.win.IsFocused() {
		if (a.selected == w.ID && a.showing(t.ID)) || (t.DiscussionID != "" && a.activeDiscKey() == t.DiscussionID) {
			return
		}
	}
	subtitle, body := a.noticeContent(m, w, t)
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:       "posse:" + w.ID + ":" + t.ID,
		Title:    title,
		Subtitle: subtitle,
		Body:     body,
		Group:    w.ID,
	})
	go func() {
		if err := n.Show(); err != nil {
			log.Printf("notification: %v", err)
		}
	}()
}

// noticeContent 组装系统通知的副标题与正文：有会话标题时副标题写工作区、正文写会话标题（有 agent 消息时接在后面）；
// 尚无会话标题时回退为工作区名。
func (a *app) noticeContent(m locales.Messages, w workspace, t terminalInfo) (subtitle, body string) {
	ws := a.workspaceTitle(m, &w)
	session := a.noticeSessionTitle(m, t)
	msg := ""
	if t.AgentState != nil {
		msg = strings.TrimSpace(t.AgentState.Message)
	}
	if session != "" {
		subtitle = ws
		body = truncate(session, 120)
		if msg != "" {
			body = m.AppNoticeBody(truncate(session, 80), truncate(msg, 120))
		}
		return subtitle, body
	}
	body = ws
	if msg != "" {
		body = m.AppNoticeBody(ws, truncate(msg, 120))
	}
	return "", body
}

// noticeSessionTitle 取通知展示用的会话标题，与侧栏/标签栏命名优先级一致：
// 手动改名 > 显式会话标题 > 任务标题 > 非冗余终端标题（过滤 agent 自身名字和命令名）。
func (a *app) noticeSessionTitle(m locales.Messages, t terminalInfo) string {
	exited := !t.Running && !t.Lost && !t.Parked
	var detail string
	if exited {
		if t.Name != "" {
			detail = t.Name
		} else {
			detail = sessionTitleOf(t)
		}
	} else {
		_, detail = a.terminalDisplay(m, t)
	}
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return ""
	}
	if cmd := agent.Command[t.Agent]; cmd != "" && strings.EqualFold(detail, cmd) {
		return ""
	}
	return detail
}

// noticeTitle 是终端状态从 prev 变成 status 时系统通知的标题，不用通知时为空。
// 已完成跟着常驻进程的未读：手机看着时完成的不算未读，也就不通知。
func noticeTitle(m locales.Messages, prev, status string, t terminalInfo) string {
	if prev == status || t.Agent == "" {
		return ""
	}
	switch {
	case status == agent.StatusWaiting:
		return m.AppNoticeWaiting(agentTitle(t.Agent))
	case status == agent.StatusIdle && prev == agent.StatusWorking && t.Unread:
		return m.AppNoticeDone(agentTitle(t.Agent))
	}
	return ""
}

// badgeCount 是 Dock 角标的数：侧栏显示成待处理和铃铛的 agent 会话数，按 sessionStatus 算，和侧栏一致
// （等待任务、还没恢复和收口在机器人会话里的后台 worker 不算；正看着的会话完成了不算未读，窗口下一帧就报看过）。
func (a *app) badgeCount() int {
	n := 0
	for _, w := range a.workspaces {
		for _, t := range w.Terminals {
			if t.Agent == "" || isHiddenDiscWorker(t) {
				continue
			}
			s := a.sessionStatus(t)
			// 定时任务回合进行中或收件箱仍有未读时，完成未读由下方定时任务未读数统一计入（避免双计与忽略 NotifyDesktop）；
			// 若定时回合已结案且收件箱已读，用户接手该终端继续人工对话产生的新未读仍正常计入角标与桌面通知。
			if s == statusUnread && a.isScheduleSuppressedTerminal(t) {
				continue
			}
			if s == agent.StatusWaiting || s == statusUnread {
				n++
			}
		}
	}
	for _, sc := range a.sched.list {
		if sc.NotifyDesktop && sc.UnreadCount > 0 {
			n += sc.UnreadCount
		}
	}
	if !a.remoteHost() {
		// 记录已被用户 Pinned 并在上方终端循环中计入等待态的讨论 key，避免 LiveWaiting 与显式终端双计。
		pinnedWaitingDisc := map[string]int{}
		for _, w := range a.workspaces {
			for _, t := range w.Terminals {
				if t.Agent == "" || isHiddenDiscWorker(t) || t.DiscussionID == "" {
					continue
				}
				if a.sessionStatus(t) == agent.StatusWaiting {
					pinnedWaitingDisc[t.DiscussionID]++
				}
			}
		}
		owner := a.rolesOwner()
		rolesLoaded := owner != nil && owner.roles.loaded
		for _, s := range a.disc.list {
			if s.Status == "archived" || !isBotSidebarSummary(s) {
				continue
			}
			wait := s.PendingPerms + max(0, s.LiveWaiting-pinnedWaitingDisc[s.Key])
			if wait <= 0 {
				continue
			}
			if rolesLoaded && !s.Lark && s.BotID != "" && a.findGlobalRole(s.BotID) == nil {
				continue
			}
			n += wait
		}
	}
	return n
}

// updateBadge 按当前的终端状态更新 Dock 角标，数没变时不调系统。轮询的数据变了、每帧看过的会话换了时都调。
func (a *app) updateBadge() {
	if a.displayed() != a {
		return
	}
	// 窗口失去焦点时不重画，viewing 要到下一帧才清掉：这里先清，切走后完成的会话马上算进角标
	if !a.focused.Load() {
		a.viewing = ""
	}
	n := 0
	if !a.state.BadgeOff {
		n = a.badgeCount()
	}
	// 没有窗口（测试、离屏预览）时 mygo 的应用没在运行，不能调
	owner := a.windowOwner()
	if n == owner.badge || a.win == nil && owner.setBadge == nil {
		return
	}
	owner.badge = n
	if owner.setBadge != nil {
		owner.setBadge(n)
	} else {
		mygo.App.SetBadgeCount(n)
	}
}

func (a *app) workspace(id string) *workspace {
	for i := range a.workspaces {
		if a.workspaces[i].ID == id {
			return &a.workspaces[i]
		}
	}
	return nil
}

// findTerminal 找终端和它所在的工作区，找不到返回 nil。
func (a *app) findTerminal(id string) (*workspace, *terminalInfo) {
	for i := range a.workspaces {
		w := &a.workspaces[i]
		for j := range w.Terminals {
			if w.Terminals[j].ID == id {
				return w, &w.Terminals[j]
			}
		}
	}
	return nil, nil
}

// openTerminal 选中工作区并切到其中的终端，侧栏滚到它。
// 未固定的机器人/讨论后台终端收口在所属机器人会话内 Tab，不混入项目标签栏。
func (a *app) openTerminal(workspaceID, terminalID string) {
	if !a.remoteHost() {
		if _, term := a.findTerminal(terminalID); term != nil {
			if isHiddenDiscWorker(*term) {
				wsID := workspaceID
				if wsID == "" {
					wsID = term.WorkspaceID
				}
				owner := a.windowOwner()
				owner.openDiscRoom(term.DiscussionID, false)
				owner.openDiscTabTerm(term.DiscussionID, wsID, terminalID)
				return
			}
			if botID := a.botTaskOwnerID(*term); botID != "" {
				if !*a.groupChatsOpenPtr() {
					a.setGroupChatsOpen(true)
				}
				*a.botTreeOpenPtr(botID) = true
			}
		}
	}
	if prevW := a.workspace(a.selected); prevW != nil {
		a.autoSaveActiveDoc(prevW)
	}
	w := a.workspace(workspaceID)
	if workspaceID == a.selected && len(a.cols) > 0 {
		a.clearParkedPreviewForKey(w, terminalID)
	} else {
		a.clearParkedPreview()
	}
	a.blurVisibleWebView(w, terminalID)
	a.selected, a.revealSel = workspaceID, true
	a.releaseInactiveDiscTermViews()
	a.activeTerm[workspaceID] = terminalID
	a.activateExistingTabInLayout(w, terminalID)
	a.focusTerm = true
}

// installMenu 换掉 mygo 的默认菜单：macOS 先把按键交给菜单，默认的"关闭窗口"占着 ⌘W，界面收不到，
// 关最后一个标签就把窗口连同 app 关了；View 菜单还占着 ⌘R、⌘=、⌘-、⌘0（字号）。⌘W 改成关闭当前标签。
func (a *app) installMenu() {
	if a.screenSaverBlocking() {
		// 屏保本地拦截期间替换应用菜单，移除 ⌘H / ⌘W / ⇧⌘W / ⌘, / ⌘Q 等绕过或误关快捷键；
		// 手机远程桌面穿透操作期间保留完整菜单，允许正常打开设置与使用快捷键。
		mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
			{Role: mygo.RoleAppMenu, Submenu: []*mygo.MenuItem{
				{Label: locales.MenuStartScreenSaver(), Click: func(*mygo.MenuItem, *mygo.Window) {
					a.windowOwner().startScreenSaverFromUser()
				}},
			}},
			{Role: mygo.RoleEditMenu},
		}))
		return
	}
	mygo.App.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
		{Role: mygo.RoleAppMenu, Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleAbout},
			{Label: locales.MenuCheckForUpdates(), Hidden: !mygo.Updater.Configured(), Click: func(*mygo.MenuItem, *mygo.Window) {
				a.update(a.openAbout)
				go a.windowOwner().checkUpdate(true)
			}},
			mygo.Separator(),
			{Label: locales.MenuSettings(), Accelerator: a.accel("settings"), Click: func(*mygo.MenuItem, *mygo.Window) {
				a.update(a.openSettings)
			}},
			{Label: locales.MenuInstallCLI(cliinstall.DefaultCommand(daemon.RunningDevBundle())), Click: func(*mygo.MenuItem, *mygo.Window) {
				a.update(func() { a.windowOwner().installCLICommand(true) })
			}},
			mygo.Separator(),
			{Role: mygo.RoleServices},
			mygo.Separator(),
			{Role: mygo.RoleHide},
			{Role: mygo.RoleHideOthers},
			{Role: mygo.RoleUnhide},
			mygo.Separator(),
			{Role: mygo.RoleQuit},
		}},
		{Label: locales.MenuFile(), Submenu: []*mygo.MenuItem{
			{Label: locales.MenuNewWeb(), Accelerator: a.accel("newWeb"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isWebPopupWindow(win) || a.isAuxWindow(win) {
					return
				}
				a.update(func() {
					d := a.displayed()
					if owner := d.windowOwner(); owner != nil && owner.webModalOpen {
						return
					}
					if w := d.workspace(d.selected); w != nil {
						d.openNewWeb(w)
					}
				})
			}},
			mygo.Separator(),
			{Label: locales.MenuCloseTab(), Accelerator: a.accel("closeTab"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isWebPopupWindow(win) || a.isAuxWindow(win) {
					win.Close()
					return
				}
				a.update(func() { a.displayed().menuCloseTab = true })
			}},
			{Role: mygo.RoleClose, Accelerator: a.accel("closeWindow")},
		}},
		{Role: mygo.RoleEditMenu},
		// 网页有焦点时键盘在 WebKit 手里，窗口的快捷键收不到；macOS 先把按键交给菜单，放这里网页里也认
		{Label: locales.MenuView(), Submenu: []*mygo.MenuItem{
			{Label: locales.MenuReloadPage(), Accelerator: a.deviceAwareWebAccel("webReload"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isAuxWindow(win) {
					return
				}
				if a.isWebPopupWindow(win) && win.Page() != nil {
					win.Page().Reload()
					return
				}
				a.update(func() { a.displayed().menuWeb("reload") })
			}},
			{Label: locales.MenuForceReloadPage(), Accelerator: a.deviceAwareWebAccel("webHardReload"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isAuxWindow(win) {
					return
				}
				if a.isWebPopupWindow(win) && win.Page() != nil {
					win.Page().ReloadIgnoringCache()
					return
				}
				a.update(func() { a.displayed().menuWeb("hardReload") })
			}},
			mygo.Separator(),
			{Label: locales.MenuWebFind(), Accelerator: a.webOnlyAccel("webFind"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isWebPopupWindow(win) || a.isAuxWindow(win) {
					return
				}
				a.update(func() { a.displayed().menuWeb("find") })
			}},
			{Label: locales.MenuWebDevTools(), Accelerator: a.deviceAwareWebAccel("webDevTools"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isAuxWindow(win) {
					return
				}
				if a.isWebPopupWindow(win) && win.Page() != nil {
					p := win.Page()
					if p.IsDevToolsOpened() {
						p.CloseDevTools()
					} else {
						p.OpenDevTools()
					}
					return
				}
				a.update(func() { a.displayed().menuWeb("devtools") })
			}},
			{Label: locales.MenuWebInspect(), Accelerator: a.webOnlyAccel("webInspect"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isWebPopupWindow(win) || a.isAuxWindow(win) {
					return
				}
				a.update(func() { a.displayed().menuWeb("inspect") })
			}},
			mygo.Separator(),
			{Label: locales.MenuZoomIn(), Accelerator: a.webOnlyAccel("zoomIn"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isAuxWindow(win) {
					return
				}
				if a.isWebPopupWindow(win) {
					stepPopupZoom(win, 1)
					return
				}
				a.update(func() {
					d := a.displayed()
					d.zoomActiveView(d.workspace(d.selected), 1)
				})
			}},
			{Label: locales.MenuZoomOut(), Accelerator: a.webOnlyAccel("zoomOut"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isAuxWindow(win) {
					return
				}
				if a.isWebPopupWindow(win) {
					stepPopupZoom(win, -1)
					return
				}
				a.update(func() {
					d := a.displayed()
					d.zoomActiveView(d.workspace(d.selected), -1)
				})
			}},
			{Label: locales.MenuZoomReset(), Accelerator: a.webOnlyAccel("zoomReset"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isAuxWindow(win) {
					return
				}
				if a.isWebPopupWindow(win) {
					stepPopupZoom(win, 0)
					return
				}
				a.update(func() {
					d := a.displayed()
					d.zoomActiveView(d.workspace(d.selected), 0)
				})
			}},
			mygo.Separator(),
			{Label: locales.MenuTheme(), Submenu: []*mygo.MenuItem{
				{Label: locales.MenuSwitchTheme(), Accelerator: a.accel("switchTheme"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
					if a.isWebPopupWindow(win) {
						return
					}
					host := themePickerHostMain
					if a.isSettingsWindow(win) {
						host = themePickerHostSettings
					}
					a.update(func() {
						owner := a.windowOwner()
						if host == themePickerHostMain && owner.win != nil && !owner.screenSaverBlocking() {
							owner.win.Show()
							owner.win.Focus()
						}
						owner.openThemePicker(host)
					})
				}},
				mygo.Separator(),
				{Type: mygo.MenuItemRadio, Checked: a.windowOwner().state.Theme == "", Label: locales.SettingsThemeSystem(), Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() { a.windowOwner().setAppearanceMode("") })
				}},
				{Type: mygo.MenuItemRadio, Checked: a.windowOwner().state.Theme == "light", Label: locales.SettingsThemeLight(), Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() { a.windowOwner().setAppearanceMode("light") })
				}},
				{Type: mygo.MenuItemRadio, Checked: a.windowOwner().state.Theme == "dark", Label: locales.SettingsThemeDark(), Click: func(*mygo.MenuItem, *mygo.Window) {
					a.update(func() { a.windowOwner().setAppearanceMode("dark") })
				}},
			}},
			mygo.Separator(),
			{Label: locales.MenuMobilePreview(), Accelerator: a.webOnlyAccel("webMobile"), Click: func(_ *mygo.MenuItem, win *mygo.Window) {
				if a.isWebPopupWindow(win) || a.isAuxWindow(win) {
					return
				}
				a.update(func() { a.displayed().menuWeb("mobile") })
			}},
		}},
		{Label: locales.MenuWindow(), Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleMinimize},
			{Role: mygo.RoleZoom},
			{Role: mygo.RoleToggleFullScreen},
			mygo.Separator(),
			{Label: locales.MenuStartScreenSaver(), Hidden: !a.windowOwner().ssIsDarwin(), Click: func(*mygo.MenuItem, *mygo.Window) {
				a.update(func() { a.windowOwner().startScreenSaverFromUser() })
			}},
			mygo.Separator(),
			{Role: mygo.RoleFront},
		}},
	}))
}

// webOnlyAccel 仅在当前前台展示网页标签时挂菜单加速键，避免抢走终端、历史页与编辑器的 ⌘F 和缩放键。
func (a *app) webOnlyAccel(id string) string {
	if !a.webMenuActive {
		return ""
	}
	return a.deviceAwareWebAccel(id)
}

// accel 是快捷键表里 id 的第一组键在菜单上的写法，没有键时为空（菜单项不带快捷键）。
func (a *app) accel(id string) string {
	for _, kc := range a.keysFor(id) {
		if s := kc.accelerator(); s != "" {
			return s
		}
	}
	return ""
}

// closeTab 是 ⌘W：预览休眠项时先退出预览；文件标签里关当前文件（没有文件时回到终端），否则关当前终端（先问）。
func (a *app) closeTab(m locales.Messages) {
	if a.skillFileActive() {
		a.closeSkillDocument(a.skills.reader.path)
		return
	}
	if a.selected == previewBoardID {
		if a.preview != nil && a.preview.cur != nil {
			a.closeDoc(a.preview, a.preview.cur)
		} else {
			a.closeBoard()
		}
		return
	}
	if isDiscKey(a.selected) {
		roomKey := discRoomKey(a.selected)
		if st := a.disc.tabStates[roomKey]; st != nil && st.active != "" {
			a.closeDiscSubTab(roomKey, st.active)
			return
		}
		a.closeBoard()
		return
	}
	if isBoard(a.selected) {
		a.closeBoard()
		return
	}
	w := a.workspace(a.selected)
	if a.parkedPreviewFocused(w) {
		a.clearParkedPreview()
		return
	}
	if a.filesActive(w) {
		if v := a.filesFor(w); v.cur != nil {
			a.closeDoc(v, v.cur)
		} else {
			a.leaveFiles(w)
		}
		return
	}
	if cur := a.currentTerminal(w); cur != nil {
		a.askClose(m, *cur)
	}
}

// supportsPin 报告当前目标主机是否支持 Agent 会话固定与休眠（terminal.pin.v1）。
// 远端旧常驻进程未宣告该特性时隐藏固定入口与「固定并关闭」，避免误把关闭发给旧服务。
func (a *app) supportsPin() bool {
	return a.supportsTargetFeature("terminal.pin.v1")
}

// supportsRestart 报告当前目标主机是否支持原地快速重启会话（terminal.restart.v1）。
func (a *app) supportsRestart() bool {
	return a.supportsTargetFeature("terminal.restart.v1")
}

// supportsProjectOrder 报告当前目标主机是否支持服务端项目列表排序（project.order.v1）。
func (a *app) supportsProjectOrder() bool {
	return a.supportsTargetFeature("project.order.v1")
}

func hasServerProjectOrder(ps []project) bool {
	for _, p := range ps {
		if p.SortOrder > 0 {
			return true
		}
	}
	return false
}

func projectIDs(ps []project) []string {
	ids := make([]string, len(ps))
	for i, p := range ps {
		ids[i] = p.ID
	}
	return ids
}

func (a *app) projectOrderTargetKey() string {
	if a.host != nil {
		if id := a.host.snapshot().Desktop.InstanceID; id != "" {
			return "inst:" + id
		}
	}
	if a.daemon.Pid != 0 {
		return fmt.Sprintf("pid:%d", a.daemon.Pid)
	}
	return "default"
}

func (a *app) useServerProjectOrder() bool {
	if !a.supportsProjectOrder() || a.c == nil {
		return false
	}
	if a.projectOrderLocalTarget != "" && a.projectOrderLocalTarget == a.projectOrderTargetKey() {
		return false
	}
	return true
}

func (a *app) submitProjectOrder(order []string, silent bool) {
	r := a.request()
	if !r.canWrite() {
		return
	}
	targetKey := a.projectOrderTargetKey()
	a.projectOrderSeq++
	seq := a.projectOrderSeq
	ids := slices.Clone(order)
	if !silent {
		a.pendingProjectOrder = ids
	}
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		err := r.invoke(ctx, "project.reorder", map[string]any{"projects": ids}, nil)
		cancel()
		a.update(func() {
			if a.projectOrderSeq != seq {
				return
			}
			a.pendingProjectOrder = nil
			if err != nil {
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeUnknown {
					// 本机跑着旧常驻进程时静默回退到本地 ui.json 排序，不弹错误条
					a.projectOrderLocalTarget = targetKey
					return
				}
				if silent {
					// 瞬时错误（如 handoff 忙碌）允许下次轮询重试迁移
					a.projectOrderMigrated = false
					return
				}
				if r.current() {
					a.err = errtext.Text(err)
				}
				// 服务端实际顺序未变，强制刷新一次以把 UI 从乐观顺序回滚回服务端顺序
				a.pollForce.Store(true)
				return
			}
			if !silent && r.current() {
				a.state.ProjectOrder = ids
				a.saveState()
			}
		})
		if err == nil || !silent {
			r.refresh()
		}
	}()
}

func (a *app) supportsTargetFeature(feature string) bool {
	if a.remoteInfo != nil {
		if a.host != nil {
			snap := a.host.snapshot()
			if a.remoteInfo.InstanceID != "" && snap.Desktop.InstanceID != "" && snap.Desktop.InstanceID == a.remoteInfo.InstanceID {
				return slices.Contains(a.remoteInfo.Features, feature)
			}
			if snap.Generation == 0 || a.remoteInfoGen == 0 || a.remoteInfoGen == snap.Generation {
				return slices.Contains(a.remoteInfo.Features, feature)
			}
		} else {
			return slices.Contains(a.remoteInfo.Features, feature)
		}
	}
	return !a.remoteHost()
}

// isOpenTab 报告终端是否应显示在项目工作区的标签栏和分屏里：
// 休眠中的固定项只在侧栏展示；未固定的机器人/讨论后台终端收口在机器人会话内 Tab，不混入项目标签栏。
func (a *app) isOpenTab(t terminalInfo) bool {
	return !t.Parked && !isHiddenDiscWorker(t)
}

// openTerminals 返回工作区里显示在标签栏上的终端（不含侧栏休眠项与未固定的机器人后台终端）。
func (a *app) openTerminals(w *workspace) []terminalInfo {
	if w == nil || len(w.Terminals) == 0 {
		return nil
	}
	var out []terminalInfo
	for _, t := range w.Terminals {
		if a.isOpenTab(t) {
			out = append(out, t)
		}
	}
	return out
}

type parkResume struct {
	req appRequest
	seq uint64
}

func (a *app) isResumingParked(id string) bool {
	entry, ok := a.resumingParked[id]
	return ok && entry.req.current()
}

// openParked 经显式 terminal.resume 唤醒固定休眠会话，成功刷新后再退出预览并切到标签页；只读查看态不拉起进程。
func (a *app) openParked(wsID string, term terminalInfo) {
	r := a.request()
	if !r.mayWrite() {
		return
	}
	if prev, ok := a.resumingParked[term.ID]; ok && prev.req.current() {
		return
	}
	if a.resumingParked == nil {
		a.resumingParked = map[string]parkResume{}
	}
	a.resumingSeq++
	seq := a.resumingSeq
	a.resumingParked[term.ID] = parkResume{req: r, seq: seq}
	// 记住点击时的完整导航现场（含真实标签键与分屏焦点格）：等待期间若用户已切去别的工作区、格、预览或标签，恢复成功后只刷新列表、不抢焦点。
	wantWS := a.selected
	wantPreview := a.parkedPreview.termID
	wantPreviewPane := a.parkedPreview.paneID
	wantActive := a.activeTerm[wsID]
	wantKey := ""
	wantPreviewFocused := false
	if w := a.workspace(wsID); w != nil {
		wantKey = a.currentKey(w)
		wantPreviewFocused = a.parkedPreviewFocused(w)
	}
	wantFocusPane := ""
	if a.pane >= 0 && a.pane < len(a.cols) {
		wantFocusPane = a.cols[a.pane].id
	}
	go func() {
		var resumed terminalInfo
		err := r.call("terminal.resume", map[string]any{"terminal": term.ID}, &resumed, 10*time.Second)
		if err == nil {
			r.refresh()
		}
		r.update(func() {
			defer func() {
				if cur, ok := a.resumingParked[term.ID]; ok && cur.seq == seq {
					delete(a.resumingParked, term.ID)
				}
			}()
			if err != nil {
				return
			}
			id := resumed.ID
			if id == "" {
				id = term.ID
			}
			curKey := ""
			curPreviewFocused := false
			if w := a.workspace(wsID); w != nil {
				curKey = a.currentKey(w)
				curPreviewFocused = a.parkedPreviewFocused(w)
			}
			curFocusPane := ""
			if a.pane >= 0 && a.pane < len(a.cols) {
				curFocusPane = a.cols[a.pane].id
			}
			// 唤醒后的刷新若抢先触发了一帧布局同步，原本无活动标签的工作区或空预览格可能已自动把选中落到刚恢复的 id 上。
			activeSame := a.activeTerm[wsID] == wantActive || (wantKey == "" && a.activeTerm[wsID] == id)
			keySame := curKey == wantKey || (wantKey == "" && curKey == id)
			stillHere := a.selected == wantWS &&
				a.parkedPreview.termID == wantPreview &&
				a.parkedPreview.paneID == wantPreviewPane &&
				activeSame &&
				keySame &&
				curFocusPane == wantFocusPane &&
				curPreviewFocused == wantPreviewFocused
			if !stillHere {
				// 用户在等待期间已切走：若非焦点格仍挂着刚唤醒项的旧预览，顺手退出该失效预览，不抢当前焦点。
				if a.parkedPreview.wsID == wsID && a.parkedPreview.termID == term.ID {
					a.clearParkedPreview()
				}
				return
			}
			// 预览撑着空分屏格时，先把刚恢复的会话放入该格再清预览，避免 clearParkedPreview 提前把空格收起。
			if wantPreview == term.ID && wantPreviewPane != "" {
				if saved, ok := a.layoutOf(wsID); ok {
					st := saved.clone()
					if l := st.leaf(wantPreviewPane); l != nil && len(l.Tabs) == 0 &&
						!slices.ContainsFunc(st.Root.leaves(nil), func(leaf *paneNode) bool { return slices.Contains(leaf.Tabs, id) }) {
						l.Tabs = append(l.Tabs, id)
						l.Active = id
						st.Focus = l.ID
						a.setLayoutState(wsID, st, false)
					}
				}
			}
			a.clearParkedPreview()
			a.openTerminal(wsID, id)
		})
	}()
}

// currentTerminal 返回选中工作区里应显示的终端，记住的那个不在了就换成第一个打开的标签；选中文件标签或只有休眠项时为 nil。
func (a *app) currentTerminal(w *workspace) *terminalInfo {
	if w == nil || len(w.Terminals) == 0 {
		return nil
	}
	id := a.activeTerm[w.ID]
	if id == filesTabID {
		return nil
	}
	for i := range w.Terminals {
		if w.Terminals[i].ID == id && a.isOpenTab(w.Terminals[i]) {
			return &w.Terminals[i]
		}
	}
	// 焦点格一时看不见（交接时它的终端不在列表里）：画面上的第一格当焦点格，不改记下的选中
	if a.focusHidden && w.ID == a.selected && len(a.cols) > 0 {
		for i := range w.Terminals {
			if w.Terminals[i].ID == a.cols[0].active && a.isOpenTab(w.Terminals[i]) {
				return &w.Terminals[i]
			}
		}
		return nil
	}
	// 还没选过（刚打开窗口）或选的没了：分了栏时选焦点格选中的终端，否则第一个打开的标签
	pick := -1
	if f := a.splitFocusTerm(w); f != "" {
		pick = slices.IndexFunc(w.Terminals, func(t terminalInfo) bool { return t.ID == f && a.isOpenTab(t) })
	}
	if pick < 0 {
		pick = slices.IndexFunc(w.Terminals, func(t terminalInfo) bool { return a.isOpenTab(t) })
	}
	if pick < 0 {
		return nil
	}
	a.activeTerm[w.ID] = w.Terminals[pick].ID
	return &w.Terminals[pick]
}

// attachView 接入一个终端，失败时报错并返回 nil。
func (a *app) attachView(id string) *termView {
	r := a.request()
	if !r.current() || r.client == nil {
		return nil
	}
	conn := r.client.Attach(id)
	var initGen int64
	if _, ti := a.findTerminal(id); ti != nil {
		initGen = ti.RunGen
	}
	v := &termView{id: id, conn: conn, runGen: initGen, attached: time.Now(), request: r}
	if f, ok := a.carryFind[id]; ok {
		v.find = f
	}
	light, dark := terminalThemes()
	t, err := terminal.New(terminal.Options{
		Conn:      conn,
		Font:      a.termFont(),
		Theme:     light,
		DarkTheme: dark,
		// 回滚区与常驻进程一致，接入时的快照不会超出
		Scrollback: 4 << 20,
		ImageLimit: a.termImageLimitOption(),
		// 按着 ⌘ 滑触控板（⌘ 点链接、⌘ 选区时常碰到）不缩放字号，照常滚动；⌘=、⌘- 仍可调
		NoWheelZoom:  true,
		CopyOnSelect: a.copyOnSelect(),
		// ⌘= ⌘- ⌘0 由界面的快捷键改设置里的字号（setFontSize），不让终端自己再临时缩放这一个：
		// 两边各改各的，设置页的数字和终端实际的字号会对不上
		OnZoom:        func(terminal.Zoom) bool { return true },
		OnCopy:        func(_ string, _ terminal.CopySource) { v.copySeq.Add(1) },
		OnForwardCopy: func(seq []byte) bool { return a.forwardRemoteCopyKey(v, id, seq) },
		LinkClick:     func(link string, mods ui.Modifiers) bool { return a.openLink(v, link, mods) },
		LinkUsable:    func(link string) bool { return a.linkUsable(v, link) },
		OnHoverLink:   func(link string) { a.onHoverLink(v, link) },
		OnKey:         func(mods ui.Modifiers, key ui.Key) bool { return a.termKey(v, id, mods, key) },
		OnText:        func(text string) bool { return a.termFindText(v, text) },
		// 剪贴板里只有图片时 Cmd+V 拿不到文本：和 Orca 一样，由 Posse 把图片存成临时文件、粘贴它的路径，
		// Claude 和 Codex 会把粘贴的图片路径当成附件。
		ContextMenu: func(x, y float32) {
			a.openTermContextMenu(id, x, y)
		},
		OnPaste: func(d transfer.Data) bool {
			if v.term == nil {
				return false
			}
			// 访达里复制的文件（视频、图片、任何文件）：剪贴板的文本只是文件名，照拖进终端一样贴完整路径
			if paths := copiedFiles(d); len(paths) > 0 {
				agent := ""
				if _, t := a.findTerminal(id); t != nil {
					agent = t.Agent
				}
				a.pasteFiles(v, paths, agent)
				return true
			}
			if text, _ := d.Read(transfer.Text); len(text) > 0 {
				return false
			}
			_, t := a.findTerminal(id)
			if t == nil || t.Agent == "" {
				return false
			}
			png, _ := d.Read(transfer.PNG)
			if len(png) == 0 {
				// 不是图片（比如复制的是文件），交给程序自己处理
				v.term.Send([]byte{0x16})
				return true
			}
			a.pasteImage(v, png)
			return true
		},
		// 连接结束：程序退出时刷新列表；程序仍在运行（被判定跟不上而断开）时重新接入；
		// 接入握手本身失败时，目录缺失的工作区不再重连，其余情况退避后重试，避免紧循环打爆 UI 与 daemon。
		OnExit: func(int) {
			openErr := conn.OpenErr()
			r.update(func() {
				i := slices.Index(a.panes[:], v)
				inDisc := i < 0 && a.disc.termViews != nil && a.disc.termViews[id] == v
				if i < 0 && !inDisc {
					return
				}
				if exited, _ := conn.Exited(); !exited {
					if openErr != nil {
						if w, _ := a.findTerminal(id); w != nil && w.Missing {
							return
						}
						time.AfterFunc(time.Second, func() {
							r.update(func() {
								if !v.current() {
									return
								}
								idx := slices.Index(a.panes[:], v)
								inDiscNow := idx < 0 && a.disc.termViews != nil && a.disc.termViews[id] == v
								if idx < 0 && !inDiscNow {
									return
								}
								if w, _ := a.findTerminal(id); w != nil && w.Missing {
									return
								}
								a.rememberFind(v)
								v.term.Close()
								if idx >= 0 {
									a.panes[idx] = nil
								} else {
									delete(a.disc.termViews, id)
								}
							})
						})
						return
					}
					// 重新接入的是同一个终端：查找栏照旧（开着的由 termFindBar 按原来的词再搜，关着的留着上次的词）
					a.rememberFind(v)
					v.term.Close()
					if i >= 0 {
						a.panes[i] = nil
					} else {
						delete(a.disc.termViews, id)
					}
				}
			})
			if openErr == nil {
				go r.refresh()
			}
		},
	})
	if err != nil {
		conn.Close()
		a.err = errtext.Text(err)
		return nil
	}
	v.term = t
	return v
}

// saveState 在后台写 ui.json；界面状态丢了不影响使用，失败不提示。
func (a *app) saveState() {
	if v := a.views; v != nil {
		if a != v.local {
			if v.active.Load() == a {
				copyWindowPreferences(&v.local.state, a.state)
				v.local.saveStateFile()
			} else {
				copyWindowPreferences(&a.state, v.local.state)
			}
		} else {
			for _, h := range v.all {
				if h != v.local {
					v.copyPreferences(h)
				}
			}
		}
	}
	a.saveStateFile()
	a.invalidateAllWindows()
}

func (a *app) saveStateFile() {
	if a.home == "" {
		return
	}
	s := a.state
	s.ProjectOrder = slices.Clone(s.ProjectOrder)
	s.ScheduleOrder = slices.Clone(s.ScheduleOrder)
	s.CollapsedSections = slices.Clone(s.CollapsedSections)
	s.UsageOrder = slices.Clone(s.UsageOrder)
	s.TopTiles = slices.Clone(s.TopTiles)
	s.NavigationOrder = slices.Clone(s.NavigationOrder)
	s.HostOrder = slices.Clone(s.HostOrder)
	s.DisconnectedHosts = slices.Clone(s.DisconnectedHosts)
	s.PinnedWorkspaces = slices.Clone(s.PinnedWorkspaces)
	s.DisabledPosseSkills = slices.Clone(s.DisabledPosseSkills)
	s.TermOrder = maps.Clone(s.TermOrder)
	s.TermNames = maps.Clone(s.TermNames)
	s.TermNameBases = maps.Clone(s.TermNameBases)
	s.GitConsoleClearedAt = maps.Clone(s.GitConsoleClearedAt)
	s.FilesPanels, s.LogPanels = maps.Clone(s.FilesPanels), maps.Clone(s.LogPanels)
	s.MobileAddresses = slices.Clone(s.MobileAddresses)
	s.Files = cloneFilesState(s.Files)
	s.Keys = cloneKeyBindings(s.Keys)
	s.DiscRead = maps.Clone(s.DiscRead)
	s.Panes = clonePanes(s.Panes)
	s.AgentLaunch = cloneAgentLaunch(s.AgentLaunch)
	s.ChatLaunch.agentLaunchPref = s.ChatLaunch.agentLaunchPref.clone()
	s.SessionViewModes = maps.Clone(s.SessionViewModes)
	s.ChatDrafts = maps.Clone(s.ChatDrafts)
	// 编号在这里取：协程开始的先后不等于发起的先后
	seq := uiSaveSeq.Add(1)
	home := a.home
	uiSaveWG.Add(1)
	go func() {
		defer uiSaveWG.Done()
		_ = saveUIStateSeq(home, s, seq)
	}()
}

func (a *app) setFontSize(size float32) {
	a.fontSize = min(max(size, minFontSize), maxFontSize)
	a.applyTermFont()
	if a.state.FontSize != a.fontSize {
		a.state.FontSize = a.fontSize
		// 旧版的 ui.json 没有编辑器字号，启动时由终端字号推算；先记下来，免得下次启动跟着新的终端字号变
		if a.state.EditorFontSize == 0 {
			a.state.EditorFontSize = a.editorSize
		}
		a.saveState()
	}
}

const minFontSize, maxFontSize = 9, 28

// --- 动作：都在后台 goroutine 里调用常驻进程，完成后刷新

// call 调用常驻进程，出错时显示在侧栏的提示里。
func (a *app) call(method string, params any, out any, timeout time.Duration) error {
	switch method {
	case "usage.set", "awake.set", "daemon.stop", "relay.clear", "mobile.rm", "mobile.devices", "desk.stop":
		return (appRequest{app: a, client: a.c, viewGeneration: a.viewGeneration.Load()}).call(method, params, out, timeout)
	}
	return a.request().call(method, params, out, timeout)
}

func (a *app) startTerminal(workspaceID, agentName string) {
	a.startTerminalWith(workspaceID, agentName, agent.Model{}, "")
}

func (a *app) startTerminalWith(workspaceID, agentName string, model agent.Model, prompt string) {
	if workspaceID == chatVirtualID {
		a.ensureChatAnd(appL(), func(wsID string) {
			a.startTerminalWith(wsID, agentName, model, prompt)
		})
		return
	}
	r := a.request()
	if !r.canWrite() {
		return
	}
	params := map[string]any{"workspace": workspaceID, "agent": agentName}
	if w := a.workspace(workspaceID); w != nil && a.isChat(w.ID) {
		params["requireChat"] = true
	}
	if strings.TrimSpace(model.Name) != "" {
		params["model"] = strings.TrimSpace(model.Name)
	}
	if strings.TrimSpace(model.Effort) != "" {
		params["effort"] = strings.TrimSpace(model.Effort)
	}
	if model.Fast != nil {
		params["fast"] = *model.Fast
	}
	if strings.TrimSpace(prompt) != "" {
		params["prompt"] = strings.TrimSpace(prompt)
	}
	go func() {
		var t terminalInfo
		err := r.call("terminal.create", params, &t, 10*time.Second)
		// 先刷新让新终端进列表再选中：列表里还没有它时 currentTerminal 会把选中换回第一个
		r.refresh()
		if err == nil {
			r.update(func() { a.openTerminal(workspaceID, t.ID) })
		}
	}()
}

// startRoleTerminal 以全局角色在指定工作区启动一个独立终端（沿用角色的引擎、模型、权限与职责说明）。
func (a *app) startRoleTerminal(workspaceID, roleID string) {
	if roleID == "" {
		return
	}
	if workspaceID == chatVirtualID {
		a.ensureChatAnd(appL(), func(wsID string) {
			a.startRoleTerminal(wsID, roleID)
		})
		return
	}
	r := a.request()
	if !r.canWrite() {
		return
	}
	params := map[string]any{"workspace": workspaceID, "botId": roleID}
	if w := a.workspace(workspaceID); w != nil && a.isChat(w.ID) {
		params["requireChat"] = true
	}
	go func() {
		var t terminalInfo
		err := r.call("terminal.create", params, &t, 10*time.Second)
		r.refresh()
		if err == nil {
			r.update(func() { a.openTerminal(workspaceID, t.ID) })
		}
	}()
}

// closeSessionSubtitle 提取关闭确认弹窗中展示的会话标题；若与 Agent 默认名或普通 shell 重复则省略。
func closeSessionSubtitle(t terminalInfo, label string) string {
	title := strings.TrimSpace(termTitle(t))
	if title == "" {
		return ""
	}
	if strings.EqualFold(title, label) ||
		strings.EqualFold(title, displayAgent(t)) ||
		strings.EqualFold(title, "claude code") ||
		strings.EqualFold(title, "shell") {
		return ""
	}
	return title
}

func (a *app) askClose(m locales.Messages, t terminalInfo) {
	r := a.request()
	// 普通关闭绝不删除已休眠的固定会话，避免重复点关闭误删记录；删除只走显式「取消固定」。
	if t.Parked {
		return
	}
	if !t.Running || a.state.CloseNoConfirm {
		go r.closeTerminal(t.ID)
		return
	}
	name := agentTitle(displayAgent(t))
	if name == "" {
		name = m.TermName()
	}
	subtitle := closeSessionSubtitle(t, name)
	if t.Agent != "" && !t.Pinned && a.supportsPin() {
		a.confirmCancelChoice(m.AppCloseConfirm(name), m.AppClosePinOfferBody(), m.CommonClose(), func() { r.closeTerminal(t.ID) }, m.AppPinAndClose(), func() { r.parkTerminal(t.ID) })
		a.confirmSubtitle = subtitle
		return
	}
	body := m.AppCloseBody()
	if t.Pinned {
		body = m.AppClosePinnedBody()
	}
	a.confirm(m.AppCloseConfirm(name), body, m.CommonClose(), func() { r.closeTerminal(t.ID) })
	a.confirmSubtitle = subtitle
}

// askCloseAll 一次关掉几个终端：有程序在运行时只问一次；跳过已休眠项，已固定的运行中会话会一起休眠保留在侧栏。
func (a *app) askCloseAll(m locales.Messages, terms []terminalInfo) {
	r := a.request()
	var targets []terminalInfo
	running := 0
	hasPinned := false
	for _, t := range terms {
		if t.Parked {
			continue
		}
		targets = append(targets, t)
		if t.Running {
			running++
		}
		if t.Pinned {
			hasPinned = true
		}
	}
	if len(targets) == 0 {
		return
	}
	closeAll := func() {
		if r.host == nil || r.snapshot.Controlled {
			r.update(func() {
				for _, t := range targets {
					if w, _ := a.findTerminal(t.ID); w != nil {
						a.dropColumnKey(w, t.ID)
					}
				}
			})
		}
		for _, t := range targets {
			r.call("terminal.close", map[string]any{"terminal": t.ID}, nil, 10*time.Second)
			if !r.current() {
				break
			}
		}
		r.refresh()
	}
	if running == 0 || a.state.CloseNoConfirm {
		go closeAll()
		return
	}
	body := m.AppCloseAllBody()
	if hasPinned {
		body = m.AppCloseAllPinnedBody()
	}
	a.confirm(m.AppCloseAllConfirm(len(targets)), body, m.CommonClose(), closeAll)
}

func (r appRequest) closeTerminal(id string) {
	a := r.app
	// 先从分栏里拿掉：关掉之后轮询可能先一步把它从列表删了，就找不到它在哪个工作区、挨着谁
	if r.host == nil || r.snapshot.Controlled {
		r.update(func() {
			if w, _ := a.findTerminal(id); w != nil {
				a.dropColumnKey(w, id)
			}
			a.dropCardView(id)
		})
	}
	r.call("terminal.close", map[string]any{"terminal": id}, nil, 10*time.Second)
	r.refresh()
	r.update(func() {
		if a.mem.open {
			a.mem.poll.at = time.Time{}
		}
	})
}

// restartTerminal 立即原地重启终端：关闭旧进程树释放内存并复用原 ID 续接会话，完成后刷新列表与内存浮窗。
func (a *app) restartTerminal(term terminalInfo) {
	if term.ID == "" || term.Parked {
		return
	}
	r := a.request()
	if !r.canWrite() || !a.supportsRestart() || a.restarting[term.ID] {
		return
	}
	if a.restarting == nil {
		a.restarting = map[string]bool{}
	}
	a.restarting[term.ID] = true
	go func() {
		var restarted terminalInfo
		_ = r.call("terminal.restart", map[string]any{"terminal": term.ID}, &restarted, 15*time.Second)
		r.refresh()
		a.update(func() {
			delete(a.restarting, term.ID)
			if a.mem.open {
				a.mem.poll.at = time.Time{}
			}
		})
	}()
}

// detachReadOnlyTerminal 人类显式确认后脱离只读/定时任务/只读机器人边界，原地热重启续接当前会话为「逐项确认」可写模式。
func (a *app) detachReadOnlyTerminal(term terminalInfo) {
	if term.ID == "" || term.Parked || !term.CanDetachToWritable {
		return
	}
	r := a.request()
	if !r.canWrite() || r.client == nil || !a.supportsRestart() || a.restarting[term.ID] {
		return
	}
	if a.restarting == nil {
		a.restarting = map[string]bool{}
	}
	a.restarting[term.ID] = true
	a.markDirty()
	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 20*time.Second)
		defer cancel()
		_, err := r.client.SessionChatPermission(ctx, rpc.SessionChatPermissionParams{
			Terminal:   term.ID,
			Permission: agent.PermissionAsk,
			Detach:     true,
		})
		a.update(func() {
			delete(a.restarting, term.ID)
			if err != nil {
				a.showErr(errtext.Text(err))
			} else if cv := a.cardViews[term.ID]; cv != nil {
				cv.comp.ctxData = nil
				cv.bumpCtx()
			}
			a.markDirty()
		})
		r.refresh()
	}()
}

// parkTerminal 发送独立的 terminal.park RPC 固定并关闭会话，连旧 daemon 时会被安全拒绝而不会静默删掉会话；
// 确认服务端成功提交休眠后再调整分栏，失败或结果未知时保留原布局。
func (r appRequest) parkTerminal(id string) {
	a := r.app
	if err := r.call("terminal.park", map[string]any{"terminal": id}, nil, 10*time.Second); err != nil {
		r.refresh()
		return
	}
	if r.host == nil || r.snapshot.Controlled {
		r.update(func() {
			if w, _ := a.findTerminal(id); w != nil {
				a.dropColumnKey(w, id)
			}
			a.dropCardView(id)
		})
	}
	r.refresh()
	r.update(func() {
		if a.mem.open {
			a.mem.poll.at = time.Time{}
		}
	})
}

func (r appRequest) pinTerminal(id string, pinned, ifNotParked bool) {
	if !r.mayWrite() {
		return
	}
	params := map[string]any{"terminal": id, "pinned": pinned}
	if ifNotParked {
		params["ifNotParked"] = true
	}
	r.call("terminal.pin", params, nil, 10*time.Second)
	r.refresh()
}

// askRemoveProject 从 Posse 里移除 main 工作区 w 所在的项目：只删记录，不碰磁盘上的文件。
// 常驻进程要求先删掉 worktree 工作区，这里先挡住并说明要删哪些。
func (a *app) askRemoveProject(m locales.Messages, w workspace) {
	r := a.request()
	projectName := a.workspaceProjectTitle(m, w)
	var worktrees []string
	for _, x := range a.byProject[w.ProjectID] {
		if x.Kind == "worktree" {
			worktrees = append(worktrees, x.Name)
		}
	}
	gone := w.Missing
	for _, x := range a.byProject[w.ProjectID] {
		if x.Kind == "worktree" && (x.Missing || r.client != nil && !r.client.Remote && a.repoGone(x)) {
			gone = true
		}
	}
	if len(worktrees) > 0 && gone {
		// 项目目录不在了（也可能是磁盘没挂载）：git 删不了它的 worktree，常驻进程带 force 时连同 worktree 工作区一起移除
		var paths []string
		for _, x := range a.byProject[w.ProjectID] {
			if x.Kind == "worktree" && !x.Missing {
				paths = append(paths, x.Path)
			}
		}
		remove := func(discard bool) func() {
			return func() {
				r.call("project.rm", map[string]any{"project": w.ProjectID, "force": true, "discardFiles": discard}, nil, 30*time.Second)
				r.refresh()
			}
		}
		if len(paths) == 0 {
			a.confirm(m.AppRemoveProjectConfirm(projectName), m.AppRemoveProjectBody(), m.CommonRemove(), remove(false))
			return
		}
		a.confirmChoice(m.AppOrphanProjectTitle(projectName), m.AppOrphanProjectBody(strings.Join(paths, "\n")),
			m.AppOrphanKeepFiles(), remove(false), m.AppOrphanDeleteFiles(), remove(true))
		return
	}
	if len(worktrees) > 0 {
		a.err = m.AppRemoveWorktreesFirst(projectName, strings.Join(worktrees, m.AppListSeparator()))
		return
	}
	a.confirm(m.AppRemoveProjectConfirm(projectName), m.AppRemoveProjectBody(), m.CommonRemove(), func() {
		r.call("project.rm", map[string]any{"project": w.ProjectID, "force": true}, nil, 30*time.Second)
		r.refresh()
	})
}

// showBranches 给从别处加进来的 worktree 填上显示名 Shown：当前分支，游离时不填。
func showBranches(ws []workspace, headRef func(string) (string, bool)) {
	mainPath := map[string]string{}
	for _, w := range ws {
		if w.Kind == "main" {
			mainPath[w.ProjectID] = w.Path
		}
	}
	for i := range ws {
		w := &ws[i]
		if m := mainPath[w.ProjectID]; w.Kind == "folder" && !w.Missing && m != "" && filepath.Clean(w.Path) != filepath.Clean(m) {
			if head, detached := headRef(w.Path); head != "" && !detached {
				w.Shown = head
			}
		}
	}
}

// repoGone 报告 worktree 工作区 w 用的仓库已经不在了（项目目录被删、挪走，或所在的磁盘没挂载）。
// 这时 git 删不了它，也查不了它目录里有没有没提交的改动。
func (a *app) repoGone(w workspace) bool {
	if a.remoteHost() {
		return false
	}
	main := ""
	for _, x := range a.byProject[w.ProjectID] {
		if x.Kind == "main" {
			main = x.Path
		}
	}
	if main == "" {
		return false
	}
	missing := func(p string) bool {
		_, err := os.Stat(p)
		return errors.Is(err, fs.ErrNotExist)
	}
	if missing(main) {
		return true
	}
	if len(w.Repos) == 0 {
		return missing(filepath.Join(main, ".git"))
	}
	for _, r := range w.Repos {
		if missing(filepath.Join(main, r.Path)) {
			return true
		}
	}
	return false
}

// askRemoveOrphan 删仓库已经不在的 worktree 工作区：两个动作，默认只移除记录、留着目录（可能只是磁盘没挂载），
// 另一个连同受管 worktree 根目录里的目录一起删。
func (a *app) askRemoveOrphan(m locales.Messages, w workspace) {
	r := a.request()
	remove := func(discard bool) func() {
		return func() {
			r.call("workspace.rm", map[string]any{"workspace": w.ID, "force": true, "discardFiles": discard}, nil, 30*time.Second)
			r.refresh()
		}
	}
	a.confirmChoice(m.AppOrphanWorkspaceTitle(a.workspaceTitle(m, &w)), m.AppOrphanWorkspaceBody(w.Path),
		m.AppOrphanKeepFiles(), remove(false), m.AppOrphanDeleteFiles(), remove(true))
}

// askRemoveMissing 移除目录已经不在的工作区：只删记录，不碰分支；项目目录不在时移除的是整个项目。
func (a *app) askRemoveMissing(m locales.Messages, w workspace) {
	r := a.request()
	if w.Kind == "main" {
		a.askRemoveProject(m, w)
		return
	}
	repo := ""
	for _, x := range a.byProject[w.ProjectID] {
		if x.Kind == "main" && !x.Missing {
			repo = x.Path
		}
	}
	a.confirm(m.AppRemoveWorkspaceConfirm(a.workspaceTitle(m, &w)), m.AppRemoveWorkspaceBody(), m.CommonRemove(), func() {
		if r.call("workspace.rm", map[string]any{"workspace": w.ID, "force": true}, nil, 30*time.Second) != nil {
			return
		}
		// 清掉 git 的 worktree 记录，分支才不算还检出在那里
		if repo != "" && !r.client.Remote && r.current() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			gitx.PruneWorktrees(ctx, repo)
			cancel()
		}
		r.refresh()
	})
}

// relocateWorkspace 给目录已经不在的工作区重新选目录（目录在外面挪了地方）。
func (a *app) relocateWorkspace(m locales.Messages, w workspace) {
	r := a.request()
	title := m.AppRelocateTitle(a.workspaceTitle(m, &w))
	relocate := func(path string) {
		if r.call("workspace.relocate", map[string]any{"workspace": w.ID, "path": path}, nil, 30*time.Second) == nil {
			r.refresh()
		}
	}
	if r.client != nil && r.client.Remote {
		r.chooseTargetDirectory(title, m.AppRelocateButton(), filepath.Dir(w.Path), relocate)
		return
	}
	if !r.canChooseLocalDirectory() {
		return
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: title, ButtonLabel: m.AppRelocateButton(),
			DefaultPath: nearestDir(w.Path), Directory: true})
		if err == nil && len(paths) > 0 {
			relocate(paths[0])
		}
	}()
}

// nearestDir 是 path 往上第一个还在的目录，选目录的对话框从这里开始。
func nearestDir(path string) string {
	for d := filepath.Dir(path); ; d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			return d
		}
		if d == filepath.Dir(d) {
			return ""
		}
	}
}

func (a *app) cancelConfirmation() {
	cancel := a.confirmCancel
	a.confirmCancel = nil
	if cancel != nil {
		cancel()
	}
}

func (a *app) confirm(title, body, verb string, do func()) {
	a.cancelConfirmation()
	a.confirmSeq++
	a.confirmTitle, a.confirmSubtitle, a.confirmBody, a.confirmVerb, a.confirmDo = title, "", body, verb, do
	a.confirmAltVerb, a.confirmAltDo = "", nil
	a.confirmFocusCancel = false
	a.confirming = true
	a.markDirty()
}

// confirmChoice 是有两个动作的确认框：verb、do 是稳妥的那个，打开时选中它（回车按它）；alt 是会丢东西的那个。
func (a *app) confirmChoice(title, body, verb string, do func(), altVerb string, alt func()) {
	a.confirm(title, body, verb, do)
	a.confirmAltVerb, a.confirmAltDo = altVerb, alt
}

// confirmCancelChoice 同 confirmChoice，但打开时默认聚焦在取消按钮（关闭类确认防误按回车）。
func (a *app) confirmCancelChoice(title, body, verb string, do func(), altVerb string, alt func()) {
	a.confirmChoice(title, body, verb, do, altVerb, alt)
	a.confirmFocusCancel = true
}

func (a *app) addProject(m locales.Messages) {
	a.request().addProject(m)
}

func (r appRequest) addProject(m locales.Messages) {
	a := r.app
	if r.client != nil && r.client.Remote {
		start := "/"
		var fallbacks []string
		userHome := filepath.Clean(r.client.UserHome)
		if !filepath.IsAbs(userHome) || userHome == "/" {
			// 兼容旧版未上报 UserHome 的远端 daemon：仅当数据目录名为隐藏目录（如 ~/.posse）时才推算父级
			if h := filepath.Clean(r.client.Home); filepath.IsAbs(h) && h != "/" && strings.HasPrefix(filepath.Base(h), ".") {
				userHome = filepath.Dir(h)
			} else {
				userHome = ""
			}
		}
		if userHome != "" && userHome != "/" {
			start = filepath.Join(userHome, "Desktop")
			fallbacks = []string{userHome, "/"}
		}
		r.chooseTargetDirectoryWithFallbacks(m.AppAddProjectTitle(), m.AppAddProjectButton(), start, fallbacks, func(path string) {
			if r.call("project.add", map[string]any{"path": path}, nil, 10*time.Second) == nil {
				r.refresh()
			}
		})
		return
	}
	if !r.canChooseLocalDirectory() {
		return
	}
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Parent: a.win, Title: m.AppAddProjectTitle(), ButtonLabel: m.AppAddProjectButton(), Directory: true})
	if err != nil || len(paths) == 0 {
		return
	}
	if r.call("project.add", map[string]any{"path": paths[0]}, nil, 10*time.Second) != nil {
		return
	}
	r.refresh()
}

func (a *app) openNewWorkspace() {
	if !a.request().canWrite() {
		return
	}
	a.newRequest = a.request()
	a.creating = true
	a.newName, a.newPrompt, a.newAgent = "", "", 1
	a.newLaunch = cloneAgentLaunch(a.state.AgentLaunch)
	a.newLaunchOpen = false
	a.newRepos, a.newReposFor = map[string]bool{}, ""
	if w := a.workspace(a.selected); w != nil {
		a.newProject = w.Project
		// 默认勾上正在看的仓库
		if v := a.files[w.ID]; v != nil && v.git.repo != "" {
			if rel, ok := repoRel(v, v.git); ok {
				a.newRepos[rel], a.newReposFor = true, w.Project
			}
		}
	} else if len(a.projects) > 0 {
		a.newProject = a.projects[0].Name
	}
	a.markDirty()
}

// projectRepos 是项目目录里找到的仓库（相对项目目录的路径）；项目的文件栏还没找过就先去找，找完下一帧再给。
func (a *app) projectRepos(name string) []string {
	for _, w := range a.workspaces {
		if w.Project != name || w.Kind != "main" {
			continue
		}
		v := a.filesFor(&w)
		if !v.repos.scanned {
			a.scanRepos(v)
			return nil
		}
		var out []string
		for _, g := range v.repos.list {
			if rel, ok := repoRel(v, g); ok {
				out = append(out, rel)
			}
		}
		return out
	}
	return nil
}

// repoRel 是仓库在工作区里的相对路径（斜杠分隔）；工作区所在的上级仓库不算。
func repoRel(v *filesView, g *gitState) (string, bool) {
	for _, base := range []string{v.root, v.realRoot} {
		if base == "" {
			continue
		}
		rel, err := filepath.Rel(base, g.repo)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel), true
		}
	}
	return "", false
}

func (r appRequest) createWorkspace(m locales.Messages, params map[string]any) {
	a := r.app
	var w struct {
		ID        string
		Terminals []terminalInfo
		Setup     *struct {
			OK     bool
			Output string
		}
	}
	if err := r.call("workspace.create", params, &w, 2*time.Minute); err == nil {
		r.update(func() {
			if w.Setup != nil && !w.Setup.OK {
				a.err = m.AppSetupError(truncate(w.Setup.Output, 200))
			}
			a.selected, a.revealSel = w.ID, true
			if len(w.Terminals) > 0 {
				a.openTerminal(w.ID, w.Terminals[0].ID)
			}
		})
	} else if strings.Contains(err.Error(), "untrusted repo setup script") {
		if projSel, ok := params["project"].(string); ok && projSel != "" {
			r.update(func() {
				a.err = ""
				a.openSetupTrust(projSel, params)
			})
		}
	}
	r.refresh()
}

// dropGoneWorktreesRequest 在每秒的轮询里找出目录已被删掉的 worktree 工作区（posse 建的和加进来的），
// 删掉它的记录、清掉 git 的 worktree 记录，返回剩下的。上一级目录也不在时不动：可能是外接盘没挂上。
// 里面还有终端在跑的也不动，等终端退出：删了记录，终端就没有归属了。
func (a *app) dropGoneWorktreesRequest(ctx context.Context, ws []workspace, q appRequest) []workspace {
	if q.client == nil || q.client.Remote || !q.current() || q.host != nil && !q.snapshot.Controlled {
		return ws
	}
	mainPath := map[string]string{}
	for _, w := range ws {
		if w.Kind == "main" {
			mainPath[w.ProjectID] = w.Path
		}
	}
	var gone []workspace
	keep := ws[:0:0]
	for _, w := range ws {
		isWT := w.Kind == "worktree" || w.Kind == "folder" && mainPath[w.ProjectID] != "" && filepath.Clean(w.Path) != filepath.Clean(mainPath[w.ProjectID])
		if isWT && !slices.ContainsFunc(w.Terminals, func(t terminalInfo) bool { return t.Running }) {
			if _, err := os.Stat(w.Path); errors.Is(err, fs.ErrNotExist) {
				if _, err := os.Stat(filepath.Dir(w.Path)); err == nil {
					gone = append(gone, w)
					continue
				}
			}
		}
		keep = append(keep, w)
	}
	if len(gone) == 0 {
		return ws
	}
	var removed []workspace
	for _, w := range gone {
		if q.invoke(ctx, "workspace.rm", map[string]any{"workspace": w.ID, "force": true}, nil) != nil {
			keep = append(keep, w)
			continue
		}
		removed = append(removed, w)
		if p := mainPath[w.ProjectID]; p != "" && q.current() {
			gitx.PruneWorktrees(ctx, p)
		}
	}
	if len(removed) > 0 {
		q.update(func() {
			m := appL()
			// 首次轮询时窗口还没有工作区列表，用本轮取得的主工作区判定草稿归属。
			chatDir := filepath.Clean(a.chatPath())
			names := make([]string, 0, len(removed))
			for _, w := range removed {
				root := mainPath[w.ProjectID]
				names = append(names, w.title(m, root != "" && filepath.Clean(root) == chatDir))
			}
			a.notify(m.AppWorkspacesRemoved(strings.Join(names, m.AppListSeparator())), "", nil)
		})
	}
	return keep
}

func truncate(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}
