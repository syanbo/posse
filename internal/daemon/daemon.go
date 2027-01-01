// Package daemon 是常驻进程：托管终端、管理项目和工作区，通过 unix socket 对外提供 RPC。
package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"posse/internal/agent"
	"posse/internal/buildinfo"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/mobile"
	"posse/internal/plugin"
	"posse/internal/procmem"
	"posse/internal/rpc"
	"posse/internal/spawn"
	"posse/internal/store"
	"posse/internal/term"
	"posse/internal/tslink"
	"posse/internal/writecoord"
)

const Version = buildinfo.Version

// DefaultShutdownTimeout 是收到退出信号后优雅清理的硬超时上限，防止清理卡死永久占住 possed.lock。
const DefaultShutdownTimeout = 10 * time.Second

type Config struct {
	Home       string
	Scrollback int
	// HistoryRoots 非空时在进程内更新会话历史索引并从这里读会话文件，测试用
	HistoryRoots *history.Roots
	// ShutdownTimeout > 0 时在退出信号触发后启动硬超时看门狗，超时转储 goroutine 栈并调用 ShutdownForceExit（默认 os.Exit）。
	ShutdownTimeout   time.Duration
	ShutdownForceExit func(code int)
	// ShutdownHook 仅供单测在关闭末尾注入阻塞，验证退出看门狗兜底。
	ShutdownHook func()
}

func SocketPath(home string) string { return filepath.Join(home, "possed.sock") }

// session 是一个托管中的终端及其在 posse 里的元数据。
type session struct {
	host.Terminal
	// 建好后不变的信息，从 Terminal.Info 抄一份，免得到处调方法
	ID            string
	WorkspaceID   string
	BotID         string // 可选：以全局角色启动的独立终端归属角色 ID
	sandbox       string // 启动时生效的沙箱边界（readonly | workspace | host），用于派发子任务时防提权
	taskWorker    bool   // 启动时带有 POSSE_TASK_ID 环境变量的任务/讨论/定时 worker 终端
	Dir           string
	origDir       string // 启动时的原始目录（用于聊天子目录归属，不随恢复后的前台目录改变）
	Command       []string
	CreatedAt     time.Time
	runGen        int64         // 本次运行代次，用于避免旧实例退出/关闭覆盖已恢复的新实例
	resumeToken   string        // 本次休眠恢复尝试的唯一令牌，非休眠恢复启动时为空
	restarting    atomic.Bool   // 正在原地重启并关闭旧进程：抑制旧进程 onExitGen 的延迟退库与误报 workerGone
	discWorker    atomic.Bool   // 曾绑定为讨论 worker：供 PTY 读协程零查库决定是否推进讨论列表游标
	attachClients atomic.Int32  // 当前通过 terminal.attach 附着观看的桌面/插件连接数（防空闲回收踢掉正在观看的面板）
	schedReadGen  atomic.Uint64 // 最近一次触发定时任务未读核对时的代次，避免按键热路径重复查 SQLite

	nameMu                  sync.Mutex // 改名写库单独串行，不能让数据库等待占住 PTY 回调用的 mu
	resumeMu                sync.Mutex // 恢复记录写库单独串行，避免并发覆盖或持 mu 等 SQLite
	turnSnapOpMu            sync.Mutex // 串行化同一终端的 Git 隐式快照与恢复 IO（锁序严格外于 mu）
	taskScanMu              sync.Mutex // 串行化后台任务/Todo/轻量上下文的增量扫盘与短 TTL 缓存（锁序严格外于 mu）
	taskScanner             *history.ChatTaskScanner
	taskScanAgent           string
	taskScanSID             string
	taskScanPath            string
	taskScanStamp           string
	taskScanLastOut         time.Time
	taskScanAt              time.Time
	taskScanSnapshot        []history.ChatTask
	todoScanPath            string
	todoScanStamp           string
	todoScanLastOut         time.Time
	todoScanAt              time.Time
	todoScanCache           []history.TodoItem
	ctxBriefPath            string
	ctxBriefStamp           string
	ctxBriefLastOut         time.Time
	ctxBriefAt              time.Time
	ctxBriefCache           *rpc.SessionChatContextBrief
	chatMetaPath            string
	chatMetaStamp           string
	chatMetaModel           string
	chatMetaLive            history.SessionLiveMeta
	chatMetaCtx             *rpc.SessionChatContext
	chatMetaValid           bool
	mu                      sync.Mutex
	agent                   string // 终端里的 agent：启动时指定的，或之后在前台认出来的
	agentGen                uint64 // agent 实例代际，启动、切换或退出递增，用来挡住过期的退出和标题事件
	model                   string // 当前会话的模型 ID（启动指定或 statusLine 实时上报）
	effort                  string // 当前会话的思考深度
	modelReported           bool   // 当前 model/effort 来自实时 statusLine 上报（优先于尚未写入新轮次的会话文件）
	fast                    *bool  // 启动时显式覆盖的快速模式（nil 表示沿用默认）
	permission              string // 当前终端生效的权限档位（ask | skip | readonly），空串沿用全局设置
	hooked                  bool   // agent 是 posse 启动的那个，带着注入的 hooks
	agentPg                 int    // agent 的进程组（组长就是 agent 进程），在前台认出它或收到 hook 时记下，0 是还不知道
	fg                      int    // 上次检查时的前台进程组
	agyDir                  string
	agyDirs                 []string
	agyRecordedSID          string
	agyStoppedAt            time.Time // 最近一次经 Antigravity Stop hook 确认回合结束的时间
	agyStoppedGen           uint64
	agyStoppedNormal        bool                    // 这次 Stop 是否为正常完成（NO_TOOL_CALL），决定反序降级时是否保留完成语义
	agyStoppedBG            bool                    // 这次 Stop 是否以「后台等待」结束，供随后的 Approve plan 折算保留 BackgroundWait
	agyBackgroundBusy       bool                    // Stop 明确报 fullyIdle=false 且无法确认无子 agent：保持工作中并禁止屏幕兜底误降为空闲
	agyBusyAt               time.Time               // 进入 agyBackgroundBusy 的时间，供后续 statusLine 反序收敛校验
	agyPlanFromWorking      bool                    // 当前 Approve plan waiting 来自 working，降回 idle 时可还原完成副作用
	agyPlanCleared          bool                    // 收到 OSC clear 后置位，阻止已排队的屏幕兜底复用旧 AgentState
	agyDelivery             antigravityStopDelivery // Stop 返回 continue 后的待确认提醒
	agyDeliveryToken        uint64
	agyPreInvocationSeen    bool      // 当前实例已收到过 PreInvocation hook（旧版未重启的 agy 不进入 BackgroundWait，防止唤醒丢失）
	agyTurnAt               time.Time // 最近一次主会话 PreInvocation 时间，用于判定 statusLine 快照是否已反映本轮状态
	agyStatuslineSeen       bool      // 以下 statusLine 状态机字段统一归 s.mu 保护，避免与 agyReportMu 锁序反转
	agyStatuslinePG         int
	agyStatuslineSID        string
	agyStatuslineAt         time.Time
	agyStatuslineClearToken uint64
	agyTaskCount            int
	agyRunningSubagents     int
	agySubagents            []antigravitySubagentInfo
	claudePendingBGWait     bool // Claude Stop 携带后台等待但因 preferOSC 暂留非 idle，待随后的 OSC done/idle 补上
	claudePendingBGWaitSID  string
	claudeParkedBGWait      bool // Claude Stop 同时存在子 agent 与定时/后台任务，待最后一个子 agent 结束宽限回退时恢复后台等待
	claudeParkedBGWaitSID   string
	claudeSessionBGWait     bool // 当前 Claude 会话最近一次显式 Stop/StopFailure 确认存在定时/后台任务，供缺任务字段的 StopFailure 恢复
	claudeSessionBGWaitSID  string
	claudeBGTasks           []agent.BackgroundTask // Claude/Grok 最近一次 Stop 快照上报的后台任务与定时任务明细
	claudeBGTasksSID        string
	claudeBGTasksAt         time.Time
	claudeBGTasksSeen       bool
	agyReportMu             sync.Mutex
	agyReportPG             int
	agyReportAt             time.Time
	agyReportSID            string
	agyReportTitle          string
	agyReportModel          string
	agyReportEffort         string
	agyReportCtxPct         int
	agyReportHasCtxPct      bool
	agyReportCtx            history.ContextBreakdown
	// grok 上次空闲时标题里的会话名：工作中的标题只是状态，手机的标签名用它
	grokName string
	// agentTitle 是当前 agent 运行期间看到过的最后一个非空终端标题，agent 退出回 shell 时用来留住手机标签名。
	agentTitle string
	// exitedAgent、exitedSessionTitle、exitedTitle 是上次退出的 agent 留给界面、手机和恢复记录的身份、会话名与兜底标签名，
	// 退出回 shell 后保留原图标与标题而不突然退回 "shell" / 「终端」；再次启动新 agent 时清空。
	exitedAgent        string
	exitedSessionTitle string
	exitedTitle        string
	name               string    // 用户给标签起的名字（terminal.rename），桌面和手机共用，存在 terminals.title
	pinned             bool      // 是否已固定在侧栏（terminal.pin），关闭标签后转为休眠态
	saved              resumeRec // 库里记着的恢复信息（saveResume）
	savedGen           uint64    // saved 对应的 agentGen；不同实例不借用旧记录的会话 ID 或标题
	savedSet           bool      // saved 已成功同步到数据库；写库失败时不误认为数据库已一致
	settleGen          uint64    // 已排好 resumeSettle 复查的退出代际，0 表示没有待复查的退出
	unread             bool      // 本轮完成了还没看（unread.go）
	schedTurnOwned     bool      // 当前回合由定时任务触发，供推送去重；用户接手输入后释放
	schedSuppressIdle  bool      // 本轮定时任务以静默/主动停止结案，消费随后的单次 working->idle 幽灵未读
	viewers            int       // 正看着它的手机页面数
	runtime            string    // 拉起这个终端的常驻进程所在的副本目录，不在副本里运行时为空；它活着副本就不能删
	// osc 是经 OSC 7501 报过状态的 agent（不是当前 agent 时不算），oscStatus/oscMsg 是它最近报的状态与说明（progstatus.go）
	osc               string
	oscStatus         string
	oscMsg            string
	oscAt             time.Time // 开始以 7501 为准的时间
	oscTurn           bool      // 这之后 hook 或 daemon 注入已开启一轮
	oscWorkingIgnored bool      // 最近一次 OSC working 因未开启一轮被门控忽略

	discussionTurn discussionTurn
	chatQueue      sessionChatQueue

	hookSeq                uint64    // 收到的 hook 事件计数：本轮结束时交了提醒，靠它看 agent 之后有没有接着做
	agentStartHookSeq      uint64    // 当前 agent 实例启动时的 hookSeq 基线，用来界定「尚未收到任何 hook 的启动期」
	agentWorked            bool      // 当前 agent 实例是否已进入过工作态，用于永久关闭启动期信任弹窗扫描
	turnAt                 time.Time // 这一轮开始工作的时间，痕迹账本凭它判断文件是不是这一轮新建的
	turnSnap               turnSnapState
	lastBusyAt             time.Time // 最近一次进入 working/waiting 的时间，供讨论 worker 退回空闲时核对是否已在本轮开始工作
	lastIdleAt             time.Time // 最近一次进入 idle 的时间（不依赖外部调用方是否填充 AgentState.At）
	lastInterruptAt        time.Time // 最近一次在终端内键入 Esc / Ctrl+C 的时间，用于区分主动中断与未汇报停下
	softStopGen            uint64    // 讨论软停单调代次：deliver 在 150ms 提交窗口内检测软停避免补发 \r
	lastUserTypingAt       time.Time // 最近一次真实键盘打字输入的时间（排除鼠标、焦点、终端查询应答）
	lastRoundAt            time.Time // 最近一次向该 worker 派发讨论轮次的内存单调时间，避免与 SQLite 毫秒截断竞态
	lastStopReply          string    // 本轮 Stop hook 携带的最后一条助手回复（未按状态摘要二次截断，受 Grok 32KB 载荷上限约束）
	lastStopReplyTruncated bool      // Stop hook 是否标记 last_assistant_message_truncated=true
	lastStopReplyAt        time.Time
	// syncStopEvents 与 grokPromptEvents 为有界 FIFO 队列，专供原生机器人反向同步按序消费，
	// 不受 UserPromptSubmit 清除 lastStopReply 影响，也避免极快连发覆盖未消费快照。
	syncStopEvents    []sessionSyncStopEvent
	lastSyncStopSeq   uint64
	grokPromptEvents  []sessionGrokPromptEvent
	lastGrokPromptSeq uint64
	pushAt            time.Time     // 上次给手机推送这个终端的时间（push.go）
	closed            bool          // session.Close 已触发，用于立即取消待确认的后台投递定时器
	closedCh          chan struct{} // 懒初始化，在 Close 时关闭
	confirmSeq        atomic.Uint64 // 单调递增的投递确认代次，较新投递自动令旧确认失效
}

func (s *session) closedDone() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closedCh == nil {
		s.closedCh = make(chan struct{})
		if s.closed {
			close(s.closedCh)
		}
	}
	return s.closedCh
}

func (s *session) nextConfirmSeq() uint64 {
	return s.confirmSeq.Add(1)
}

func (s *session) currentConfirmSeq() uint64 {
	return s.confirmSeq.Load()
}

func (s *session) currentHookSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hookSeq
}

func (s *session) Close(grace time.Duration) {
	s.mu.Lock()
	s.closed = true
	if s.closedCh != nil {
		select {
		case <-s.closedCh:
		default:
			close(s.closedCh)
		}
	}
	s.mu.Unlock()
	s.chatQueue.closeAndCleanup()
	s.closeTurnSnapshots()
	if s.Terminal != nil {
		s.Terminal.Close(grace)
	}
}

func (s *session) noteBusy(at time.Time) {
	if at.IsZero() {
		at = time.Now()
	}
	s.mu.Lock()
	if at.After(s.lastBusyAt) {
		s.lastBusyAt = at
	}
	s.mu.Unlock()
}

func (s *session) lastBusy() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastBusyAt
}

func (s *session) noteIdleLocked(at time.Time) time.Time {
	if at.IsZero() {
		at = time.Now()
	}
	// 同一纳秒级测试连续切换时确保 idle 时间严格晚于本次 busy，便于先后判定。
	if !s.lastBusyAt.IsZero() && !at.After(s.lastBusyAt) {
		at = s.lastBusyAt.Add(time.Nanosecond)
	}
	s.lastIdleAt = at
	return at
}

func (s *session) noteIdle(at time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.noteIdleLocked(at)
}

func (s *session) lastIdle() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastIdleAt
}

func (s *session) noteInterrupt(at time.Time) {
	if at.IsZero() {
		at = time.Now()
	}
	s.mu.Lock()
	s.lastInterruptAt = at
	s.mu.Unlock()
}

func (s *session) lastInterrupt() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastInterruptAt
}

func (s *session) noteSoftStop() uint64 {
	s.mu.Lock()
	s.softStopGen++
	gen := s.softStopGen
	s.mu.Unlock()
	return gen
}

func (s *session) softStopSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.softStopGen
}

func (s *session) noteUserTyping(at time.Time) {
	if at.IsZero() {
		at = time.Now()
	}
	s.mu.Lock()
	s.lastUserTypingAt = at
	s.mu.Unlock()
}

func (s *session) lastUserTyping() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastUserTypingAt
}

func (s *session) noteRoundStart(at time.Time) {
	if at.IsZero() {
		at = time.Now()
	}
	s.mu.Lock()
	if at.After(s.lastRoundAt) {
		s.lastRoundAt = at
	}
	// 若本轮已在 BindWorker 期间极快产生 Stop 回复（时间戳严格晚于本轮起点），不可倒序擦除。
	if s.lastStopReplyAt.IsZero() || !s.lastStopReplyAt.After(at) {
		s.clearStopReplyLocked()
	}
	s.mu.Unlock()
}

func (s *session) lastRoundStart() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastRoundAt
}

const maxSessionSyncHookEvents = 16

type sessionSyncStopEvent struct {
	seq       uint64
	reply     string
	truncated bool
	at        time.Time
}

type sessionGrokPromptEvent struct {
	seq    uint64
	prompt string
	at     time.Time
}

func (s *session) noteStopReplyLocked(reply string, truncated bool, at time.Time) {
	reply = strings.TrimSpace(reply)
	if reply == "" {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	s.lastStopReply = reply
	s.lastStopReplyTruncated = truncated
	s.lastStopReplyAt = at
	s.lastSyncStopSeq++
	s.syncStopEvents = append(s.syncStopEvents, sessionSyncStopEvent{
		seq:       s.lastSyncStopSeq,
		reply:     reply,
		truncated: truncated,
		at:        at,
	})
	if len(s.syncStopEvents) > maxSessionSyncHookEvents {
		s.syncStopEvents = append([]sessionSyncStopEvent(nil), s.syncStopEvents[len(s.syncStopEvents)-maxSessionSyncHookEvents:]...)
	}
}

func (s *session) noteGrokPromptLocked(prompt string, at time.Time) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	s.lastGrokPromptSeq++
	s.grokPromptEvents = append(s.grokPromptEvents, sessionGrokPromptEvent{
		seq:    s.lastGrokPromptSeq,
		prompt: prompt,
		at:     at,
	})
	if len(s.grokPromptEvents) > maxSessionSyncHookEvents {
		s.grokPromptEvents = append([]sessionGrokPromptEvent(nil), s.grokPromptEvents[len(s.grokPromptEvents)-maxSessionSyncHookEvents:]...)
	}
}

func (s *session) latestSyncHookSeqs() (stopSeq, promptSeq uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastSyncStopSeq, s.lastGrokPromptSeq
}

func (s *session) syncStopEventsSince(afterSeq uint64) ([]sessionSyncStopEvent, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []sessionSyncStopEvent
	for _, ev := range s.syncStopEvents {
		if ev.seq > afterSeq {
			out = append(out, ev)
		}
	}
	return out, s.lastSyncStopSeq
}

func (s *session) grokPromptEventsSince(afterSeq uint64) ([]sessionGrokPromptEvent, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []sessionGrokPromptEvent
	for _, ev := range s.grokPromptEvents {
		if ev.seq > afterSeq {
			out = append(out, ev)
		}
	}
	return out, s.lastGrokPromptSeq
}

func (s *session) syncStopReplySnapshot() (reply string, truncated bool, seq uint64, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.syncStopEvents); n > 0 {
		ev := s.syncStopEvents[n-1]
		return ev.reply, ev.truncated, s.lastSyncStopSeq, ev.at
	}
	return "", false, s.lastSyncStopSeq, time.Time{}
}

func (s *session) grokPromptSnapshot() (prompt string, seq uint64, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.grokPromptEvents); n > 0 {
		ev := s.grokPromptEvents[n-1]
		return ev.prompt, s.lastGrokPromptSeq, ev.at
	}
	return "", s.lastGrokPromptSeq, time.Time{}
}

// discardRoundSyncHookEvents 按轮次时间窗 [roundStart, settleAt] 双队列裁剪同步用 Stop 与 Grok UserPromptSubmit 快照：
// 剔除归属当前 Posse 轮次的 hook 快照（防 >32KB 截断回退双写与残留单边 prompt 锁死 inPosseTurn），
// 同时保留轮前尚未同步与轮后新到达的终端直输事件。
func (s *session) discardRoundSyncHookEvents(roundStart, settleAt time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	inRound := func(at time.Time) bool {
		if !roundStart.IsZero() && at.Before(roundStart) {
			return false
		}
		if !settleAt.IsZero() && at.After(settleAt) {
			return false
		}
		return true
	}
	if len(s.syncStopEvents) > 0 {
		kept := s.syncStopEvents[:0]
		for _, ev := range s.syncStopEvents {
			if !inRound(ev.at) {
				kept = append(kept, ev)
			}
		}
		s.syncStopEvents = kept
	}
	if len(s.grokPromptEvents) > 0 {
		kept := s.grokPromptEvents[:0]
		for _, ev := range s.grokPromptEvents {
			if !inRound(ev.at) {
				kept = append(kept, ev)
			}
		}
		s.grokPromptEvents = kept
	}
}

func (s *session) clearSyncHookBuffersLocked() {
	s.syncStopEvents = nil
	s.grokPromptEvents = nil
}

func (s *session) agentProcessGroup() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agentPg
}

func (s *session) clearStopReplyLocked() {
	s.lastStopReply, s.lastStopReplyTruncated, s.lastStopReplyAt = "", false, time.Time{}
}

func (s *session) roundStopReply(roundStart time.Time) string {
	reply, _ := s.roundStopReplyInfo(roundStart)
	return reply
}

func (s *session) roundStopReplyInfo(roundStart time.Time) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastStopReply == "" || s.lastStopReplyAt.IsZero() {
		return "", false
	}
	if !roundStart.IsZero() && s.lastStopReplyAt.Before(roundStart) {
		return "", false
	}
	return s.lastStopReply, s.lastStopReplyTruncated
}

func (s *session) antigravityBusy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agent == "antigravity" && (s.agyBackgroundBusy || s.agyRunningSubagents > 0)
}

func (s *session) resetDiscTrackingLocked() {
	s.lastBusyAt, s.lastIdleAt = time.Time{}, time.Time{}
	s.lastInterruptAt, s.lastUserTypingAt, s.lastRoundAt = time.Time{}, time.Time{}, time.Time{}
	s.lastStopReply, s.lastStopReplyTruncated, s.lastStopReplyAt = "", false, time.Time{}
	s.clearSyncHookBuffersLocked()
}

func (s *session) userName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.name
}

func (s *session) isPinned() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pinned
}

func (s *session) ViewerCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewers
}

func (s *session) AttachCount() int32 {
	return s.attachClients.Load()
}

func (s *session) savedAgent() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saved.agent
}

func (s *session) savedCwd() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saved.cwd
}

// markHooked 在收到 hook 事件时调用：用户在 shell 里经 posse 的同名脚本手动启动的 agent 也带着 hooks，
// 状态以 hooks 为准，不再只看标题。切换新实例时在同一临界区重置终端会话态（写入新会话 ID），返回实例代际。
func (s *session) markHooked(name, sessionID string) uint64 {
	pg := s.Foreground()
	// hook 可能在 agent 让出前台（开着编辑器）时到达，这时的前台不是 agent，不能记成它的进程组
	isAgent := false
	if pg > 0 {
		found, _ := agent.OfProcess(pg)
		isAgent = found == name
	}
	s.mu.Lock()
	switched := false
	if name != s.agent || (isAgent && s.agentPg != 0 && s.agentPg != pg) {
		switched = true
		s.agentGen++
		s.agentPg, s.osc, s.oscStatus, s.oscMsg, s.oscTurn, s.oscWorkingIgnored = 0, "", "", "", false, false
		s.model, s.effort, s.fast = "", "", nil
		s.agentTitle, s.grokName = "", ""
		s.exitedAgent, s.exitedSessionTitle, s.exitedTitle = "", "", ""
		s.settleGen = 0
		s.unread = false
		s.agyDir, s.agyDirs = "", nil
		s.resetAntigravityTransientLocked()
		s.resetClaudeTransientLocked()
		s.discussionTurn = discussionTurn{}
		s.resetDiscTrackingLocked()
		s.agentStartHookSeq, s.agentWorked = s.hookSeq, false
		s.resetActiveTurnSnapLocked()
		// 切到新 agent 实例时清空上个实例残留的退出态、会话 ID 与标题（session.mu → Terminal.mu）。
		s.ResetAgent(host.AgentState{SessionID: sessionID, At: time.Now()})
	} else if sessionID != "" {
		// 同一实例补记会话归属（如 Cursor 先到工具事件、后到 sessionStart 带 ID），保留当前状态、事件、消息与时间。
		s.UpdateAgent(func(cur host.AgentState) (host.AgentState, bool) {
			if cur.SessionID != "" {
				return cur, false
			}
			cur.SessionID = sessionID
			if cur.At.IsZero() {
				cur.At = time.Now()
			}
			return cur, true
		})
	}
	s.agent, s.hooked = name, true
	if isAgent {
		s.agentPg = pg
	}
	if pg > 0 {
		s.fg = pg
	}
	gen := s.agentGen
	s.mu.Unlock()
	if switched {
		s.chatQueue.clearAndCleanup()
	}
	return gen
}

// clearAgentWithState 在同一 session.mu 临界区内校验代际/进程组/会话 ID、保留退出前标题、摘掉 agent 并写入退出态，
// 遵循 session.mu → Terminal.mu 锁序，避免与新启动 agent 或同进程换会话交错覆盖。
func (s *session) clearAgentWithState(pg int, wantGen uint64, wantSessionID string, st host.AgentState, trustCurTitle bool) (prev, next host.AgentState, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agent == "" || pg != 0 && pg != s.agentPg || wantGen != 0 && s.agentGen != wantGen {
		return prev, next, false
	}
	prev = s.Agent()
	if wantSessionID != "" && prev.SessionID != "" && prev.SessionID != wantSessionID {
		return prev, next, false
	}
	s.exitedAgent = s.agent
	s.exitedSessionTitle = prev.Title
	s.exitedTitle = exitedAgentTitle(s.agent, s.grokName, s.agentTitle)
	s.agentGen++
	s.agent, s.hooked, s.agentPg, s.osc, s.oscStatus, s.oscMsg, s.oscTurn, s.oscWorkingIgnored = "", false, 0, "", "", "", false, false
	s.model, s.effort, s.fast = "", "", nil
	s.agentTitle, s.grokName = "", ""
	s.agyDir, s.agyDirs = "", nil
	s.resetActiveTurnSnapLocked()
	s.resetAntigravityTransientLocked()
	s.resetClaudeTransientLocked()
	s.agentStartHookSeq, s.agentWorked = s.hookSeq, false
	s.discussionTurn = discussionTurn{}
	return s.UpdateAgent(func(host.AgentState) (host.AgentState, bool) { return st, true })
}

func (s *session) resetClaudeTransientLocked() {
	s.claudePendingBGWait, s.claudePendingBGWaitSID = false, ""
	s.claudeParkedBGWait, s.claudeParkedBGWaitSID = false, ""
	s.claudeSessionBGWait, s.claudeSessionBGWaitSID = false, ""
	s.claudeBGTasks, s.claudeBGTasksSID, s.claudeBGTasksAt, s.claudeBGTasksSeen = nil, "", time.Time{}, false
}

// setAgentIfGen 在同一 session.mu 临界区内校验代际并写入非退出态，防止旧实例覆盖新实例的状态。
func (s *session) setAgentIfGen(st host.AgentState, wantGen uint64) (prev, next host.AgentState, ok bool) {
	return s.updateAgentIfGen(wantGen, func(cur host.AgentState) (host.AgentState, bool) {
		return keepWorking(st, cur), true
	})
}

// updateAgentIfGen 在同一 session.mu 临界区内校验代际并按 fn 更新终端状态。
func (s *session) updateAgentIfGen(wantGen uint64, fn func(cur host.AgentState) (host.AgentState, bool)) (prev, next host.AgentState, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if wantGen != 0 && s.agentGen != wantGen {
		return host.AgentState{}, host.AgentState{}, false
	}
	return s.UpdateAgent(fn)
}

// confirmedAgentTitleLocked 返回当前运行中 agent 在本代际下确认过的兜底标题：
// 只消费本实例经 onTitle（前台确认为该 agent）、同会话续接或旧版交接初始化的标题，
// 不直接读取可能残留自上一代 agent 或 shell 的 PTY OSC 标题。调用方须持有 s.mu。
func (s *session) confirmedAgentTitleLocked() string {
	if s.agent == "" {
		return ""
	}
	if s.agent == "grok" {
		return s.grokName
	}
	return agent.BareTitle(s.agentTitle)
}

type sessionView struct {
	agent              string
	state              host.AgentState
	name               string
	confirmedTitle     string
	exitedAgent        string
	exitedSessionTitle string
	exitedTitle        string
	ptyTitle           string
	pinned             bool
	unread             bool
	turnSnap           turnSnapSummary
	agyDir             string
	agyDirs            []string
}

// snapshotView 在同一 session.mu → Terminal.mu 临界区内采集同一代际的 agent、会话态、名称与标题，
// 避免桌面或手机在 agent 切换瞬间拼出新 agent 搭配旧标题/旧会话 ID 的撕裂快照。
func (s *session) snapshotView() sessionView {
	s.mu.Lock()
	exitedAgent := s.exitedAgent
	if s.agent == "" && exitedAgent == "" && s.pinned && s.saved.agent != "" {
		exitedAgent = s.saved.agent
	}
	v := sessionView{
		agent:              s.agent,
		state:              s.Agent(),
		name:               s.name,
		confirmedTitle:     s.confirmedAgentTitleLocked(),
		exitedAgent:        exitedAgent,
		exitedSessionTitle: s.exitedSessionTitle,
		exitedTitle:        s.exitedTitle,
		pinned:             s.pinned,
		unread:             s.unread,
		turnSnap:           s.turnSnap.summary(),
		agyDir:             s.agyDir,
		agyDirs:            slices.Clone(s.agyDirs),
	}
	if v.agent == "" {
		v.ptyTitle = s.Title()
	}
	s.mu.Unlock()
	return v
}

func exitedAgentTitle(agentName, grokName, agentTitle string) string {
	if agentName == "grok" {
		if grokName != "" {
			return grokName
		}
		if t := agent.BareTitle(agentTitle); t != "" {
			if n, ok := agent.GrokName(t); ok && n != "" {
				return n
			}
			return t
		}
		return "grok"
	}
	if t := agent.BareTitle(agentTitle); t != "" {
		return t
	}
	return agentName
}

// goneAgent 返回已经不在了的 agent 进程组、实例代际与名字，agent 还在或不知道时 pg 为 0。崩溃、被杀、
// 没有 hooks 的 agent 退出都不发 SessionEnd，只能这样发现；只看前台不行，agent 临时打开编辑器
// 也会让出前台。看组长而不是整个组：agent 退出后它拉起的 MCP 服务等可能还留在组里。
func (s *session) goneAgent() (int, uint64, string) {
	s.mu.Lock()
	name, pg, gen := s.agent, s.agentPg, s.agentGen
	s.mu.Unlock()
	if name == "" || pg <= 0 {
		return 0, 0, ""
	}
	if err := syscall.Kill(pg, 0); errors.Is(err, syscall.ESRCH) {
		return pg, gen, name
	}
	// 进程还在但 exec 成了别的程序（如 agent 退出后 exec 回 shell）；读不到 argv 时当作还在
	if found, args := agent.OfProcess(pg); args != nil && found != name {
		return pg, gen, name
	}
	return 0, 0, ""
}

func (s *session) goneAgentPg() int {
	pg, _, _ := s.goneAgent()
	return pg
}

// matchesSenderPg 判断已确认来源的 OSC 标题（senderPg / name）是否仍属于当前绑定实例。
// 已有 agentPg 时严格比对进程组（保留同一实例让出前台开编辑器的行为）；尚未记下 agentPg 时确认该进程组仍在且未换成同家新进程组。
func (s *session) matchesSenderPg(name string, gen uint64, senderPg int) bool {
	if senderPg <= 0 {
		return false
	}
	s.mu.Lock()
	if s.agent != name || s.agentGen != gen {
		s.mu.Unlock()
		return false
	}
	boundPg := s.agentPg
	s.mu.Unlock()
	if boundPg > 0 {
		return boundPg == senderPg
	}
	if curPg := s.Foreground(); curPg > 0 && curPg != senderPg {
		if found, _ := agent.OfProcess(curPg); found == name {
			return false
		}
	}
	if err := syscall.Kill(senderPg, 0); errors.Is(err, syscall.ESRCH) {
		return false
	}
	if found, args := agent.OfProcess(senderPg); args != nil && found != name {
		return false
	}
	return true
}

func (s *session) agentIdentity() (string, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agent, s.agentGen
}

// agentStillRuns 报告终端里的 agent 进程 name 还在：前台还是它，或者记着的进程组还活着
// （agent 开着编辑器时前台让出去了）。
func (s *session) agentStillRuns(name string) bool {
	if pg := s.Foreground(); pg > 0 {
		if found, _ := agent.OfProcess(pg); found == name {
			return true
		}
	}
	s.mu.Lock()
	pg := s.agentPg
	s.mu.Unlock()
	return pg > 0 && s.goneAgentPg() == 0
}

// terminalHost 是托管终端的宿主；测试里直接构造的 Daemon 没设，用进程内的。
func (d *Daemon) terminalHost() host.Host {
	if d.host == nil {
		return host.Local{}
	}
	return d.host
}

func (s *session) isHooked() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hooked
}

func (s *session) agentName() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agent
}

// detectAgent 看终端前台是哪个 agent。用户在 shell 里自己启动了另一个 agent（或者退出后
// 再手动启动一次）时换成它，这时没有 hooks。前台回到 shell 或别的程序时不改：
// agent 临时打开编辑器、跑 ! 命令也会让出前台，不能当成退出。
// 换了 agent 时 sid 是从它的参数里读到的会话 ID（SessionFromArgs），读不到为空。
func (s *session) detectAgent() (name string, hooked, changed bool, sid string, gen uint64) {
	pg := s.Foreground()
	s.mu.Lock()
	defer s.mu.Unlock()
	if pg <= 0 || pg == s.fg {
		return s.agent, s.hooked, false, "", s.agentGen
	}
	s.fg = pg
	found, args := agent.OfProcess(pg)
	switch {
	case found == "":
	case s.hooked && found == s.agent && (s.agentPg == 0 || s.agentPg == pg):
		s.agentPg = pg
	case found != s.agent || s.hooked || (s.agentPg != 0 && s.agentPg != pg):
		s.agentGen++
		s.agent, s.hooked, s.agentPg, s.osc, s.oscStatus, s.oscMsg, s.oscTurn, s.oscWorkingIgnored, changed = found, false, pg, "", "", "", false, false, true
		s.model, s.effort, s.fast = "", "", nil
		s.agentTitle, s.grokName = "", ""
		s.exitedAgent, s.exitedSessionTitle, s.exitedTitle = "", "", ""
		s.settleGen = 0
		s.unread = false
		s.agyDir, s.agyDirs = "", nil
		s.resetAntigravityTransientLocked()
		s.resetClaudeTransientLocked()
		s.discussionTurn = discussionTurn{}
		s.resetDiscTrackingLocked()
		s.agentStartHookSeq, s.agentWorked = s.hookSeq, false
		sid = agent.SessionFromArgs(found, args)
		// 切换 agent 与重置终端状态放进同一临界区，避免旧退出在两者之间覆盖新实例状态。
		s.ResetAgent(host.AgentState{Status: agent.StatusIdle, Event: "process", SessionID: sid, At: time.Now()})
	default:
		s.agentPg = pg
	}
	return s.agent, s.hooked, changed, sid, s.agentGen
}

type Daemon struct {
	cfg        Config
	store      *store.Store
	started    time.Time
	launcher   agent.Launcher
	runtime    string // 自己所在的副本目录（spawn.RuntimeDir），不在副本里运行时为空
	instanceID string
	desktop    desktopControl
	writes     writecoord.Coordinator

	avatarMu     sync.Mutex                                                          // 头像落盘、改引用和回收不交错（profile.go）
	snippetsMu   sync.Mutex                                                          // 叶锁：保护 snippets.json 读写与 snippetsRev 推进
	snippetsRev  atomic.Int64                                                        // 常用提示词片段单调版本号，供桌面与手机同步对齐
	botFileMu    sync.Mutex                                                          // 叶锁：仅保护 bots/<id>/{SOUL,MEMORY}.md 文件读写
	botPolicyMu  sync.Mutex                                                          // 叶锁：串行化 bot-policies.json 快照读与原子替换，防旧快照覆盖
	botGenRunner func(ctx context.Context, agentName, prompt string) (string, error) // 仅供单测注入，避免联网调外部 CLI
	chatMu       sync.Mutex                                                          // 同时到达的聊天创建只登记一次项目。
	botChatMu    sync.Mutex                                                          // 串行化机器人 1:1 直聊的创建、飞书单聊复用与 /new 重置
	dispatchMu   sync.Mutex                                                          // 串行化讨论 --dispatch 托管派单并发上限检查与原子建单（锁序严格外于 handoff.startMu）

	mu      sync.Mutex
	terms   map[string]*session
	pending map[string]*pendingResume // 正在校验启动回执的休眠恢复候选会话，仅供 hook 路由，未提交前不对外发布
	// window 是窗口报来的终端配色，新终端按它起（见 windowColors）
	window       windowColors
	inlineImages windowInlineImages

	tmu                    sync.Mutex
	waiting                map[string]int // 正阻塞在 task wait 里的派发方终端（同一终端可能同时有几次）
	tchanged               chan struct{}  // 任务或消息变化时关闭并替换
	taskVersion            atomic.Uint64  // 每次 taskNotify 单调递增，供任务树缓存零延迟失效
	workerTreeMu           sync.Mutex     // 叶锁：缓存 collectWorkerTaskTree 结果，绝不在持锁期间查 SQLite
	workerTreeCache        map[string]cachedWorkerTaskTree
	chatMetaDiskReads      atomic.Uint64 // 供单测验证 buildSessionChatMeta 缓存命中率，无锁零开销
	workerTreeDBQueries    atomic.Uint64 // 供单测验证 collectWorkerTaskTree 缓存命中率，无锁零开销
	nudgeMu                sync.Mutex
	confirmMu              sync.Mutex     // 纯叶锁：串行化 scheduleDeliverConfirm 与 closeAll 对 confirmClosed / confirmWG.Add 的访问
	confirmClosed          bool           // closeAll 置位后拒绝新投递确认入队，杜绝 Add/Wait 并发竞态
	confirmWG              sync.WaitGroup // 跟踪 deliver/CompactSession 单次投递确认协程，关闭时安全排空
	deliverConfirmResent   atomic.Uint64  // 投递确认窗口内触发单次 \r 补发的累计计数（便于诊断与回归观测）
	deliverNoAcceptRetried atomic.Uint64  // 投递无接单看门狗触发单次自动重投的累计计数
	deliverNoAcceptFailed  atomic.Uint64  // 重投后仍未接单触发快速失败中止的累计计数
	stopping               atomic.Bool
	// exiting 在常驻进程开始退出（收到信号、daemon.stop）时置上：这之后终端和 agent 的退出都不记，
	// 留着等下次启动恢复
	exiting         atomic.Bool
	runCtx          context.Context
	exitChMu        sync.Mutex
	exitChOnce      sync.Once
	exitCh          chan struct{}
	hostProxy       hostProxyPool
	events          eventBus
	restoreMu       sync.Mutex  // 恢复终端一个一个来，同一个终端不会拉起两次
	noLost          atomic.Bool // 已经没有启动遗留的 lost 终端了（lostOnlyIn）
	parkedMu        sync.Mutex
	parkedGen       uint64 // parked 变更代次，防空查询覆写并发写入
	plugins         *plugin.Manager
	pluginLockReady chan struct{}
	pluginSubs      pluginSubHub
	pluginCLIMu     sync.Mutex
	pluginCLIActive map[uint64]pluginActiveCLICall
	sandboxHealth   sandboxHealthState
	pluginCLISeq    uint64
	noParked        bool
	termLocksMu     sync.Mutex
	termLocks       map[string]*termLockEntry

	history            historyState
	media              mediaState
	chatImages         chatImageState
	mobileQueueRecalls mobileQueueRecallState
	mobile             *mobile.Server
	mobileReady        atomic.Bool
	sendDedup          agent.SendDeduper
	rpcSrv             *rpc.Server
	direct             directQUICState
	wol                wolState
	remotePairs        remotePairManager
	tsMu               sync.Mutex
	tsAllowed          bool
	tsStopped          bool
	ts                 *tslink.Node
	host               host.Host // 托管终端，测试里为空时用进程内的
	awake              *awake    // 防休眠，测试里为空
	desk               deskState // 手机看桌面，同一时间一台
	usage              usageState
	gitTrace           *gitTrace // 终端里的 git 命令，测试里为空
	ln                 *gateListener
	handoff            handoffState
	agents             agentScan                                                // 本机装了哪些 agent（agents.go）
	models             agentModelsState                                         // 本机各家 agent 可用模型缓存（models.go）
	chatCtx            chatContextState                                         // 活跃对话上下文窗口明细缓存（session_chat_context.go）
	disc               discState                                                // 讨论的调度（discussion.go）
	sched              schedState                                               // 定时任务调度（schedule.go）
	perms              permissionHub                                            // 手机与飞书共用的权限审批协调（permission.go）
	lark               larkState                                                // 飞书多机器人网关（lark.go）
	mem                daemonMemoryState                                        // daemon.memory 的 singleflight 与短缓存（server_manage.go）
	autostart          func(context.Context) (rpc.AutostartStatus, error)       // 测试替换自启状态查询
	setAutostart       func(context.Context, bool) (rpc.AutostartStatus, error) // 测试替换自启开关写入
	clipChangeCount    func() (int64, bool)                                     // 测试替换系统剪贴板版本号读取
	clipText           func(int) (string, bool)                                 // 测试替换系统剪贴板文本读取
	clipPollInterval   time.Duration                                            // 测试缩短剪贴板轮询间隔

	// zsh 集成和同名脚本（agent.WriteShellFiles）：写成功一次就不再写
	shellMu     sync.Mutex
	shellReady  bool
	userZdotdir string // 用户原来的 ZDOTDIR
}

func (d *Daemon) shellFiles() error {
	d.shellMu.Lock()
	defer d.shellMu.Unlock()
	if d.shellReady {
		return nil
	}
	if err := agent.WriteShellFiles(d.cfg.Home, d.launcher.Exe); err != nil {
		log.Printf("shell integration: %v", err)
		return err
	}
	d.shellReady = true
	return nil
}

// userZdotdir 取用户原来的 ZDOTDIR。常驻进程可能是从 posse 终端里拉起的，
// 那时 ZDOTDIR 已经指向 posse 的集成目录，原来的在 POSSE_USER_ZDOTDIR 里。
func userZdotdir(home string) string {
	z := os.Getenv("ZDOTDIR")
	if z == agent.ZshDir(home) {
		return os.Getenv("POSSE_USER_ZDOTDIR")
	}
	return z
}

func (d *Daemon) daemonCtx() context.Context {
	if d.runCtx != nil {
		return d.runCtx
	}
	return context.Background()
}

func (d *Daemon) exitDone() <-chan struct{} {
	d.exitChMu.Lock()
	if d.exitCh == nil {
		d.exitCh = make(chan struct{})
	}
	ch := d.exitCh
	d.exitChMu.Unlock()
	if d.exiting.Load() {
		d.exitChOnce.Do(func() { close(ch) })
	}
	return ch
}

func (d *Daemon) markExiting() {
	d.exiting.Store(true)
	d.exitChMu.Lock()
	if d.exitCh == nil {
		d.exitCh = make(chan struct{})
	}
	ch := d.exitCh
	d.exitChMu.Unlock()
	d.exitChOnce.Do(func() { close(ch) })
}

func Run(ctx context.Context, cfg Config) error {
	runDone := make(chan struct{})
	defer close(runDone)
	// Go 堆的软上限；libghostty-vt 的内存不受此限制，靠回滚上限控制
	debug.SetMemoryLimit(64 << 20)
	if cfg.Scrollback == 0 {
		cfg.Scrollback = term.DefaultScrollback
	}
	if err := os.MkdirAll(cfg.Home, 0o700); err != nil {
		return err
	}
	stopUSR1 := watchGoroutineDumpSignal(cfg.Home)
	defer stopUSR1()
	// 升级交接：旧进程还活着、持着锁，先把终端接过来，回话之后旧进程才退出、放锁
	in, err := receiveHandoff()
	if err != nil {
		return err
	}
	sock := SocketPath(cfg.Home)
	lockPath := filepath.Join(cfg.Home, "possed.lock")
	var lockMu sync.Mutex
	var unlock func()
	if in == nil {
		if unlock, err = lock(lockPath, 10*time.Second); err != nil {
			return err
		}
		// 交接过来的新进程拿到监听后不等锁就开始服务：socket 有人应答就说明它在，不能删掉它的 socket
		if c, err := net.DialTimeout("unix", sock, 500*time.Millisecond); err == nil {
			c.Close()
			unlock()
			return errors.New("another daemon is serving " + sock)
		}
		// 持有锁之后才动 socket：旧进程可能仍在关闭终端，必须等它完全退出
		os.Remove(sock)
	}

	if Edition == "headless" {
		if err := term.Preload(); err != nil {
			if in != nil {
				in.answer(err)
				in.close()
			}
			if unlock != nil {
				unlock()
			}
			return err
		}
	}

	st, err := store.Open(filepath.Join(cfg.Home, "posse.db"))
	if err != nil {
		if in != nil {
			in.answer(err)
			in.close()
		}
		return err
	}
	defer st.Close()

	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if err := spawn.Retain(exe, cfg.Home); err != nil {
		log.Printf("runtime copy: %v", err)
	}
	hookExe := PosseLink(cfg.Home)
	if in == nil {
		var lerr error
		hookExe, lerr = linkPosse(cfg.Home, exe)
		if lerr != nil {
			log.Printf("link %s: %v", PosseLink(cfg.Home), lerr)
			hookExe = exe
		}
	}
	if err := agent.RemoveOldPlugins(cfg.Home); err != nil {
		log.Printf("old plugins: %v", err)
	}
	d := &Daemon{cfg: cfg, store: st, started: time.Now(), terms: map[string]*session{}, tchanged: make(chan struct{}),
		launcher: agent.Launcher{Exe: hookExe, Home: cfg.Home}, runtime: spawn.RuntimeDirFor(exe, cfg.Home, Edition),
		awake: newAwake(cfg.Home), userZdotdir: userZdotdir(cfg.Home), host: host.Local{}}
	d.initSnippetsRev()
	d.perms.SetRootsResolver(d.larkReadOnlyRoots)
	d.perms.SetWorkspaceResolver(func(terminalID string) string {
		if s := d.liveSession(terminalID); s != nil {
			return s.Dir
		}
		return ""
	})
	d.perms.SetExecContextResolver(func(terminalID string) execPermContext {
		var runGen int64
		if s := d.liveSession(terminalID); s != nil {
			runGen = s.runGen
		}
		if d.store != nil && terminalID != "" {
			if xs, err := d.store.ActiveExecutions(); err == nil {
				for _, x := range xs {
					if x.Worker == terminalID {
						ownerBypass := false
						if x.Trust == store.TrustOwner {
							ownerBypass = d.larkChatOwnerBypass(x.Discussion)
						}
						return execPermContext{
							ExecID:       x.ID,
							RunGen:       runGen,
							CallerOpenID: x.CallerOpenID,
							Trust:        x.Trust,
							OwnerBypass:  ownerBypass,
						}
					}
				}
			}
		}
		return execPermContext{RunGen: runGen, Trust: store.TrustOwner}
	})
	d.perms.SetDiscussionWatcher(d.isDiscussionWorkerTerminal, d.taskNotify)
	d.perms.SetHoldStateWatcher(d.onPermHoldState)

	if err := d.launcher.EnsureAntigravityHooks(); err != nil {
		log.Printf("ensure antigravity hooks: %v", err)
	}
	if err := d.launcher.EnsureGrokHooks(); err != nil {
		log.Printf("ensure grok hooks: %v", err)
	}
	if err := d.launcher.EnsureOpenCodeHooks(); err != nil {
		log.Printf("ensure opencode hooks: %v", err)
	}
	d.syncBotPolicies()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d.runCtx = ctx
	context.AfterFunc(ctx, d.markExiting)
	if cfg.ShutdownTimeout > 0 {
		context.AfterFunc(ctx, func() {
			timer := time.NewTimer(cfg.ShutdownTimeout)
			defer timer.Stop()
			select {
			case <-runDone:
				return
			case <-timer.C:
			}
			log.Printf("daemon shutdown timed out after %s; dumping goroutines and forcing exit", cfg.ShutdownTimeout)
			DumpGoroutines(cfg.Home, "shutdown timeout "+cfg.ShutdownTimeout.String())
			if !d.handoff.handedOff() {
				os.Remove(sock)
				os.Remove(filepath.Join(cfg.Home, "possed.pid"))
			}
			forceExit := cfg.ShutdownForceExit
			if forceExit == nil {
				forceExit = os.Exit
			}
			forceExit(1)
		})
	}
	var keep []string
	var ln *net.UnixListener
	if in != nil {
		d.desktop.blocked = true
		err := d.adopt(in)
		if aerr := in.answer(err); err == nil && aerr != nil {
			err = aerr
		}
		if err != nil {
			in.close()
			return fmt.Errorf("adopt: %w", err)
		}
		// 交接成功后才切 $POSSE_HOME/bin/posse，避免 adopt 失败留下指向坏版本的链接
		if linked, lerr := linkPosse(cfg.Home, exe); lerr != nil {
			log.Printf("link %s: %v", PosseLink(cfg.Home), lerr)
		} else {
			d.launcher.Exe = linked
		}
		if herr := d.launcher.EnsureAntigravityHooks(); herr != nil {
			log.Printf("ensure antigravity hooks: %v", herr)
		}
		if herr := d.launcher.EnsureGrokHooks(); herr != nil {
			log.Printf("ensure grok hooks: %v", herr)
		}
		if herr := d.launcher.EnsureOpenCodeHooks(); herr != nil {
			log.Printf("ensure opencode hooks: %v", herr)
		}
		keep, ln = in.ids(), in.ln
		// 回话成功才开始读 PTY：失败时旧进程恢复读，这边不能先读走输出
		d.mu.Lock()
		for _, s := range d.terms {
			s.Resume()
		}
		d.mu.Unlock()
		log.Printf("took over %d terminals", len(in.batch.Terms))
	}
	defer func() {
		lockMu.Lock()
		if unlock != nil {
			unlock()
		}
		lockMu.Unlock()
	}()

	if in != nil {
		d.recordEndedAdopted(in.batch.Terms)
	}
	if err := reconcileRecords(st, keep, in != nil); err != nil {
		return err
	}
	// 讨论的轮次对账：普通启动马上做（进行中的轮次中断、排队的暂停等用户确认）；交接过来的等拿到锁再做，
	// 旧进程可能还在启动某一轮的 worker
	d.loadSelf()
	if in == nil {
		d.reconcileDiscussions(true)
		d.purgeExpiredDiscRecalls()
		d.sweepOrphanDiscAttachments(0)
	} else {
		d.disc.waitLock.Store(true)
		d.sched.waitLock.Store(true)
	}
	// 交接过来的终端还用着旧进程的副本，上一个常驻进程崩溃时留下的登记在这里去掉；
	// 另在宽限期满后兜底扫一次，避免无终端退出事件时旧版本目录长期滞留。
	go func() {
		d.collectRuntimes("")
		timer := time.NewTimer(spawn.RefGrace + 5*time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
			d.collectRuntimes("")
		}
	}()

	if ln == nil {
		l, err := net.Listen("unix", sock)
		if err != nil {
			return err
		}
		os.Chmod(sock, 0o600)
		ln = l.(*net.UnixListener)
	}
	d.ln = newGateListener(ln)
	// 交接出去之后 socket 和 pid 文件归新进程
	defer func() {
		if !d.handoff.handedOff() {
			os.Remove(sock)
		}
	}()
	pidFile := filepath.Join(cfg.Home, "possed.pid")
	os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	defer func() {
		if !d.handoff.handedOff() {
			os.Remove(pidFile)
		}
	}()

	defer d.awake.close()
	go d.awakeLoop(ctx)
	d.openUsage()
	d.openGitTrace(ctx)
	if in == nil {
		cleanStalePluginTemp(cfg.Home)
	}
	d.initPlugins(in != nil)
	// 先建好手机服务、免 SSH 直连身份和未启动的内置 Tailscale 节点，并先完成 RPC 路由注册再开监听。
	d.newTailscale()
	d.initDirectQUIC()
	d.newMobile()
	srv := rpc.NewServer()
	srv.SetAuth(d.authorizeExternalCallerRPC)
	d.register(srv, cancel)
	d.rpcSrv = srv
	go d.agentLoop(ctx)
	go d.detectLoop(ctx)
	go d.startSandboxSelfTest(ctx)
	d.disc.settle = discSettle
	go d.discLoop(ctx)
	go d.schedLoop(ctx)
	go d.mobileStageLoop(ctx)
	if in == nil {
		d.startMobile()
		d.larkStart(ctx)
	} else {
		// 异步自愈托管无头节点的 server/current，不阻塞 PTY 恢复与 RPC 受理；遇锁冲突有限重试并响应退出取消。
		go d.activateAdoptedServer(ctx, exe)
		// 交接过来的不等锁就开始服务（hook 只等 2 秒），旧进程退出放锁之后才开手机服务：端口在它手里。
		// 一直等下去，等不到也不退出，终端都在这个进程里
		go func() {
			for ctx.Err() == nil {
				u, err := lock(lockPath, time.Minute)
				if err != nil {
					log.Printf("waiting for the old daemon to exit: %v", err)
					continue
				}
				lockMu.Lock()
				unlock = u
				lockMu.Unlock()
				if ctx.Err() != nil {
					return
				}
				d.desktop.unblock()
				d.releasePluginLockGate()
				d.startMobile()
				d.disc.mu.Lock()
				d.reconcileDiscussions(false)
				d.disc.waitLock.Store(false)
				d.disc.mu.Unlock()
				// 拿锁后复查一次调度 running/prechecking 对账，避免交接瞬间遗留的 prechecking 或已退回 Shell 的终端永远占槽
				d.sched.mu.Lock()
				var liveWorkers []string
				d.mu.Lock()
				for id, s := range d.terms {
					if s != nil && s.Running() && s.agentName() != "" {
						liveWorkers = append(liveWorkers, id)
					}
				}
				d.mu.Unlock()
				lostCount, _ := d.store.MarkRunningScheduleRunsLost(time.Now(), liveWorkers)
				d.sched.waitLock.Store(false)
				d.sched.mu.Unlock()
				if lostCount > 0 {
					d.bumpScheduleUnreadGen()
					d.taskNotify()
					d.emitEvent("schedule", "updated", "", 0)
				}
				d.larkStart(ctx)
				d.discKick()
				d.schedKick()
				return
			}
		}()
	}
	// 交接过来的进程不自动恢复：留下的终端在旧进程启动时就该恢复了，没恢复的是用户还没点开的
	if in == nil && agent.RestoreAll(cfg.Home) {
		go d.restoreAll()
	}
	log.Printf("posse daemon %s (%s) listening on %s (pid %d)", Version, Build, sock, os.Getpid())
	err = srv.Serve(ctx, d.ln)
	d.stopPlugins()
	d.larkStop()
	d.mobileReady.Store(false)
	d.closeDirectQUIC()
	// 先停远程配对作业，让仍在连的手机流收到 restarting 帧并回收 SSH 进程组，再关闭手机传输层。
	d.hostProxy.Close()
	d.remotePairs.Close()
	if d.mobile != nil {
		d.mobile.Close()
	}
	d.stopTailscale()
	d.closeAll()
	d.closeHistory()
	if cfg.ShutdownHook != nil {
		cfg.ShutdownHook()
	}
	return err
}

// reconcileRecords 把上一个常驻进程留下、这里没有接着跑的终端和任务记为 lost，清掉已结束的终端记录。
// 交接过来时（handoff）旧进程已经认定交接成功、终端都在这个进程里：对账失败只记日志接着服务，
// 没对上的记录留到下次启动再对；退出的话交过来的终端全部丢失。普通启动还没有活着的终端，照旧报错退出。
func reconcileRecords(st *store.Store, keep []string, handoff bool) error {
	steps := []struct {
		name string
		run  func() error
	}{
		{"mark running terminals lost", func() error {
			n, err := st.MarkRunningLost(keep)
			if err == nil && n > 0 {
				log.Printf("%d terminals from the previous daemon are waiting to be restored", n)
			}
			return err
		}},
		{"prune ended terminals", st.PruneTerminals},
		{"mark running tasks lost", func() error { return st.MarkRunningTasksLost(time.Now(), keep) }},
		{"mark running schedule runs lost", func() error { _, err := st.MarkRunningScheduleRunsLost(time.Now(), keep); return err }},
	}
	for _, step := range steps {
		err := step.run()
		if err == nil {
			continue
		}
		if !handoff {
			return err
		}
		log.Printf("after handoff: %s: %v; keeping the adopted terminals, these records are reconciled on the next start", step.name, err)
	}
	return nil
}

// lock 独占 path 上的文件锁，保证一个 home 只有一个常驻进程。
func lock(path string, wait time.Duration) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { f.Close() }, nil
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("another daemon holds %s", path)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (d *Daemon) closeAll() {
	d.desktop.shutdown()
	d.media.close()
	d.chatImages.clear()
	d.closeModels()
	d.closeChatContext()
	// Serve 出错返回时 ctx 还没取消，这里也要置上，关掉的终端留着恢复
	d.markExiting()
	// 等已经进入启动段的恢复登记完即放锁；后来到达的启动会看到 exiting 并退出，
	// 避免持 startMu 调用 closeSessions → lockTerminal 与 restore/restart 的 lockTerminal → startMu 反转死锁。
	d.handoff.startMu.Lock()
	handedOff := d.handoff.handedOff()
	if !handedOff {
		// 常驻进程退出时关掉的 worker 不算意外退出，也不再提醒任何人
		d.stopping.Store(true)
	}
	d.handoff.startMu.Unlock()
	if handedOff {
		d.confirmMu.Lock()
		d.confirmClosed = true
		d.confirmMu.Unlock()
		d.confirmWG.Wait()
		return
	}
	d.closeSessions(d.sessionsIn(""), 2*time.Second)
	d.confirmMu.Lock()
	d.confirmClosed = true
	d.confirmMu.Unlock()
	d.confirmWG.Wait()
}

func (d *Daemon) register(srv *rpc.Server, stop context.CancelFunc) {
	d.registerRemote(srv)
	d.registerDesktop(srv)
	d.registerDirect(srv)
	d.registerWoL(srv)
	d.registerPlugins(srv)
	srv.Handle("daemon.status", d.status)
	srv.Handle("daemon.memory", d.daemonMemory)
	srv.Handle("host.call", d.hostCall)
	srv.HandleStream("events.subscribe", d.eventsSubscribe)
	srv.Handle("server.autostart.status", d.serverAutostartStatus)
	srv.Handle("server.autostart.set", d.serverAutostartSet)
	srv.Handle("desk.stop", d.deskStop)
	srv.Handle("desk.status", d.deskStatusRPC)
	srv.Handle("desk.openSettings", d.deskOpenSettingsRPC)
	srv.Handle("desk.excludeWindows", d.deskSetExcludeWindows)
	srv.HandleStream("desk.subscribe", d.deskSubscribe)
	srv.HandleStream("desk.watch.open", d.deskWatchOpen)
	srv.HandleStream("desk.watch.drop", d.deskWatchDrop)
	srv.HandleStream("desk.watch.pull", d.deskWatchPull)
	srv.Handle("desk.watch.punch", d.deskWatchPunch)
	srv.Handle("desk.watch.display", d.deskWatchDisplay)
	srv.Handle("desk.watch.windows", d.deskWatchWindows)
	srv.Handle("desk.watch.window", d.deskWatchWindow)
	srv.Handle("desk.watch.fps", d.deskWatchFPS)
	srv.Handle("desk.watch.resolution", d.deskWatchResolution)
	srv.Handle("desk.watch.virtualDisplay", d.deskWatchVirtualDisplay)
	srv.Handle("desk.watch.matchMode", d.deskWatchMatchMode)
	srv.Handle("desk.watch.restoreMode", d.deskWatchRestoreMode)
	srv.Handle("desk.watch.revealDrop", d.deskWatchRevealDrop)
	srv.Handle("daemon.handoff", func(ctx context.Context, raw json.RawMessage) (any, error) {
		return d.daemonHandoff(ctx, raw, stop)
	})
	srv.Handle("awake.set", d.awakeSet)
	srv.Handle("config.get", d.configGet)
	srv.Handle("config.set", d.configSet)
	srv.Handle("usage.get", d.usageGet)
	srv.Handle("usage.set", d.usageSet)
	srv.Handle("usage.refresh", d.usageRefresh)
	srv.Handle("session.title", d.sessionTitle)
	srv.Handle("git.trace", d.gitTraceList)
	srv.Handle("usage.report", d.usageReport)
	srv.Handle("statusline.antigravity", d.antigravityStatusline)
	srv.Handle("daemon.stop", func(ctx context.Context, _ json.RawMessage) (any, error) {
		// 先回复再退出
		time.AfterFunc(100*time.Millisecond, stop)
		return map[string]bool{"stopping": true}, nil
	})
	srv.Handle("chat.ensure", d.chatEnsure)
	srv.Handle("project.add", d.projectAdd)
	srv.Handle("project.list", d.projectList)
	srv.Handle("project.set", d.projectSet)
	srv.Handle("project.setup_info", d.projectSetupInfo)
	srv.Handle("project.trust_setup", d.projectTrustSetup)
	srv.Handle("project.reorder", d.projectReorder)
	srv.Handle("project.rm", d.projectRm)
	srv.Handle("workspace.create", d.workspaceCreate)
	srv.Handle("workspace.list", d.workspaceList)
	srv.Handle("workspace.show", d.workspaceShow)
	srv.Handle("workspace.current", d.workspaceCurrent)
	srv.Handle("workspace.rm", d.workspaceRm)
	srv.Handle("workspace.relocate", d.workspaceRelocate)
	srv.Handle("terminal.create", d.terminalCreate)
	srv.Handle("terminal.list", d.terminalList)
	srv.Handle("terminal.cheatsheet", d.terminalCheatsheet)
	srv.Handle("snippets.list", d.snippetsList)
	srv.Handle("snippets.save", d.snippetsSave)
	srv.Handle("snippets.delete", d.snippetsDelete)
	srv.Handle("snippets.reorder", d.snippetsReorder)
	srv.Handle("terminal.show", d.terminalShow)
	srv.Handle("terminal.read", d.terminalRead)
	srv.Handle("terminal.send", d.terminalSend)
	srv.Handle("terminal.wait", d.terminalWait)
	srv.Handle("terminal.resize", d.terminalResize)
	srv.Handle("terminal.clear", d.terminalClear)
	srv.Handle("terminal.turnSnapshots", d.terminalTurnSnapshots)
	srv.Handle("terminal.turnUndo", d.terminalTurnUndo)
	srv.Handle("terminal.turnRedo", d.terminalTurnRedo)
	srv.Handle("terminal.copyKey", d.terminalCopyKey)
	srv.Handle("terminal.rename", d.terminalRename)
	srv.Handle("terminal.pin", d.terminalPin)
	srv.Handle("terminal.park", d.terminalPark)
	srv.Handle("terminal.resume", d.terminalResume)
	srv.Handle("terminal.restart", d.terminalRestart)
	srv.Handle("terminal.seen", d.terminalSeen)
	srv.Handle("terminal.reclaimSize", d.terminalReclaimSize)
	srv.Handle("terminal.close", d.terminalClose)
	srv.Handle("workspace.diff", d.workspaceDiff)
	srv.Handle("workspace.merge", d.workspaceMerge)
	srv.Handle("task.start", d.taskStart)
	srv.Handle("task.start_group", d.taskStartGroup)
	srv.Handle("task.list", d.taskList)
	srv.Handle("task.show", d.taskShow)
	srv.Handle("task.done", d.taskDone)
	srv.Handle("task.ask", d.taskAsk)
	srv.Handle("task.check", d.taskCheck)
	srv.Handle("task.wait", d.taskWait)
	srv.Handle("task.reply", d.taskReply)
	srv.Handle("task.send", d.taskSend)
	srv.Handle("task.close", d.taskClose)
	srv.Handle("task.clear", d.taskClear)
	srv.Handle("schedule.list", d.scheduleList)
	srv.Handle("schedule.show", d.scheduleShow)
	srv.Handle("schedule.runs", d.scheduleRuns)
	srv.Handle("schedule.create", d.scheduleCreate)
	srv.Handle("schedule.update", d.scheduleUpdate)
	srv.Handle("schedule.reorder", d.scheduleReorder)
	srv.Handle("schedule.exportPreview", d.scheduleExportPreview)
	srv.Handle("schedule.export", d.scheduleExport)
	srv.Handle("schedule.import", d.scheduleImport)
	srv.Handle("schedule.delete", d.scheduleDelete)
	srv.Handle("schedule.run", d.scheduleRun)
	srv.Handle("schedule.cancel", d.scheduleCancel)
	srv.Handle("schedule.markRead", d.scheduleMarkRead)
	srv.Handle("schedule.memoryWrite", d.scheduleMemoryWrite)
	srv.Handle("schedule.larkTargets", d.scheduleLarkTargets)
	srv.Handle("files.entry", d.filesEntry)
	srv.Handle("files.trash", d.filesTrash)
	srv.Handle("files.version", d.filesVersion)
	srv.Handle("files.save", d.filesSave)
	srv.Handle("files.mkdir", d.filesMkdir)
	srv.Handle("files.pasteImage", d.filesPasteImage)
	srv.Handle("files.pasteFile", d.filesPasteFile)
	srv.Handle("media.list", d.mediaList)
	srv.Handle("media.path", d.mediaPath)
	srv.Handle("git.discover", d.gitDiscover)
	srv.Handle("git.status", d.gitStatus)
	srv.Handle("git.branches", d.gitBranches)
	srv.Handle("git.file", d.gitFile)
	srv.Handle("git.blobRange", d.gitBlobRange)
	srv.Handle("git.log", d.gitLog)
	srv.Handle("git.commitFiles", d.gitCommitFiles)
	srv.Handle("git.blame", d.gitBlame)
	srv.Handle("git.compare", d.gitCompare)
	srv.Handle("git.worktreeCompare", d.gitWorktreeCompare)
	srv.Handle("git.pushPreview", d.gitPushPreview)
	srv.Handle("git.fetch", d.gitFetch)
	srv.Handle("git.push", d.gitPush)
	srv.Handle("git.update", d.gitUpdate)
	srv.Handle("git.branch", d.gitBranch)
	srv.Handle("git.paths", d.gitPaths)
	srv.Handle("git.commit", d.gitCommit)
	srv.Handle("git.stash", d.gitStash)
	srv.Handle("git.integrate", d.gitIntegrate)
	srv.Handle("git.history", d.gitHistory)
	srv.Handle("git.remotesContaining", d.gitRemotesContaining)
	srv.Handle("git.divergence", d.gitDivergence)
	srv.Handle("files.stat", d.filesStat)
	srv.Handle("files.readDirs", d.filesReadDirs)
	srv.Handle("files.readRange", d.filesReadRange)
	srv.Handle("files.resourceRange", d.filesResourceRange)
	srv.Handle("files.resourceVersion", d.filesResourceVersion)
	srv.Handle("files.list", d.filesList)
	srv.Handle("files.search", d.filesSearch)
	srv.Handle("files.symbols", d.filesSymbols)
	srv.Handle("files.definition", d.filesDefinition)
	srv.Handle("history.search", d.historySearch)
	srv.Handle("history.list", d.historyList)
	srv.Handle("history.brief", d.historyBrief)
	srv.Handle("history.show", d.historyShow)
	srv.Handle("history.read", d.historyRead)
	srv.Handle("history.resume", d.historyResume)
	srv.Handle("history.trash", d.historyTrash)
	srv.Handle("history.index", d.historyIndexNow)
	srv.Handle("session.chat.page", d.sessionChatPage)
	srv.Handle("session.chat.pending", d.sessionChatPending)
	srv.Handle("session.chat.send", d.sessionChatSend)
	srv.Handle("session.chat.context", d.sessionChatContext)
	srv.Handle("session.chat.permission", d.sessionChatPermission)
	srv.Handle("session.chat.queue.enqueue", d.sessionChatQueueEnqueue)
	srv.Handle("session.chat.queue.remove", d.sessionChatQueueRemove)
	srv.Handle("session.chat.queue.sendNow", d.sessionChatQueueSendNow)
	srv.Handle("session.chat.queue.resume", d.sessionChatQueueResume)
	srv.Handle("session.chat.image", d.sessionChatImage)
	srv.Handle("hook.event", d.hookEvent)
	srv.Handle("trace.list", d.traceList)
	srv.Handle("trace.forget", d.traceForget)
	srv.Handle("hook.permission.hold", d.hookPermission)
	srv.Handle("mobile.pair", d.mobilePair)
	srv.Handle("mobile.devices", d.mobileDevices)
	srv.Handle("mobile.rm", d.mobileRm)
	srv.Handle("relay.status", d.relayStatus)
	srv.Handle("relay.set", d.relaySet)
	srv.Handle("relay.clear", d.relayClear)
	srv.Handle("relay.invite", d.relayInvite)
	srv.Handle("tailscale.status", d.tailscaleStatus)
	srv.Handle("tailscale.peers", d.tailscalePeers)
	srv.Handle("tailscale.set", d.tailscaleSet)
	srv.Handle("tailscale.login", d.tailscaleLogin)
	srv.Handle("tailscale.reset", d.tailscaleReset)
	srv.Handle("discussion.list", d.discList)
	srv.Handle("discussion.show", d.discShow)
	srv.Handle("discussion.update", d.discUpdate)
	srv.Handle("discussion.archive", d.discArchive)
	srv.Handle("discussion.attachments", d.discAttachments)
	srv.Handle("discussion.member.update", d.discMemberUpdate)
	srv.Handle("discussion.member.restart", d.discMemberRestart)
	srv.Handle("discussion.restart_session", d.discRestartSession)
	srv.Handle("discussion.post", d.discPost)
	srv.Handle("discussion.wait", d.discWait)
	srv.Handle("discussion.answer", d.discAnswer)
	srv.Handle("discussion.key", d.discKey)
	srv.Handle("discussion.search", d.discSearch)
	srv.Handle("discussion.cancel", d.discCancel)
	srv.Handle("discussion.stop", d.discStop)
	srv.Handle("discussion.interrupt_prev", d.discInterruptPrev)
	srv.Handle("discussion.permission.decide", d.discPermissionDecide)
	srv.Handle("permission.list", d.permissionList)
	srv.Handle("permission.decide", d.permissionDecide)
	srv.Handle("discussion.retry", d.discRetry)
	srv.Handle("discussion.confirm", d.discConfirm)
	srv.Handle("discussion.isolate", d.discIsolate)
	srv.Handle("discussion.queue.reorder", d.discQueueReorder)
	srv.Handle("discussion.queue.enqueue", d.discQueueEnqueue)
	srv.Handle("discussion.queue.recall", d.discQueueRecall)
	srv.Handle("discussion.queue.remove", d.discQueueRemove)
	srv.Handle("discussion.queue.sendNow", d.discQueueSendNow)
	srv.Handle("discussion.queue.resume", d.discQueueResume)
	srv.Handle("discussion.read", d.discRead)
	srv.Handle("discussion.ack", d.discAck)
	srv.Handle("discussion.pending", d.discPending)
	srv.Handle("discussion.summarize", d.discSummarize)
	srv.Handle("discussion.summary.clear", d.discSummaryClear)
	srv.Handle("discussion.execution.trace", d.discExecTrace)
	srv.Handle("agent.models", d.agentModelsRPC)
	srv.Handle("lark.profiles", d.larkProfiles)
	srv.Handle("lark.bots.list", d.larkBotsList)
	srv.Handle("lark.bots.save", d.larkBotSave)
	srv.Handle("lark.bots.delete", d.larkBotDelete)
	srv.Handle("lark.bots.toggle", d.larkBotToggle)
	srv.Handle("lark.bots.chats", d.larkBotChats)
	srv.Handle("lark.bots.chat.senders", d.larkBotChatSenders)
	srv.Handle("lark.bots.chat.save", d.larkBotChatSave)
	srv.Handle("lark.bots.chat.delete", d.larkBotChatDelete)
	srv.Handle("lark.chat.sync.set", d.larkChatSyncSet)
	srv.Handle("lark.status", d.larkStatus)
	srv.Handle("lark.drafts.list", d.larkDraftsList)
	srv.Handle("lark.drafts.approve", d.larkDraftApprove)
	srv.Handle("lark.drafts.skip", d.larkDraftSkip)
	srv.Handle("lark.user.resume", d.larkUserResume)
	srv.Handle("lark.style.status", d.larkStyleStatus)
	srv.Handle("lark.style.initSkeleton", d.larkStyleInitSkeleton)
	srv.Handle("lark.style.installStopSlop", d.larkStyleInstallStopSlop)
	srv.Handle("lark.style.sample", d.larkStyleSample)
	srv.Handle("lark.setup.doctor", d.larkSetupDoctor)
	srv.Handle("lark.setup.importProfile", d.larkSetupImportProfile)
	srv.HandleStream("lark.setup.auth", d.larkSetupAuth)
	srv.Handle("lark.bots.testCard", d.larkBotTestCard)
	srv.Handle("lark.task_agent.register", d.larkTaskAgentRegister)
	srv.Handle("lark.task_agent.unregister", d.larkTaskAgentUnregister)
	srv.Handle("lark.task_agent.update_profile", d.larkTaskAgentUpdateProfile)
	// 全局机器人规范接口（bot.*）
	srv.Handle("bot.list", d.botList)
	srv.Handle("bot.get", d.botGet)
	srv.Handle("bot.save", d.botSave)
	srv.Handle("bot.avatar", d.botAvatar)
	srv.Handle("bot.delete", d.botDelete)
	srv.Handle("bot.reorder", d.botReorder)
	srv.Handle("bot.presets", d.botPresets)
	srv.Handle("bot.discover", d.botDiscover)
	srv.Handle("bot.generate", d.botGenerate)
	srv.Handle("bot.memory.get", d.botMemoryGet)
	srv.Handle("bot.memory.set", d.botMemorySet)
	srv.Handle("bot.soul.get", d.botSoulGet)
	srv.Handle("bot.soul.set", d.botSoulSet)
	srv.Handle("bot.usage", d.botUsage)
	srv.Handle("bot.detail", d.botDetail)
	srv.Handle("bot.exportPreview", d.botExportPreview)
	srv.Handle("bot.export", d.botExport)
	srv.Handle("bot.import", d.botImport)
	srv.Handle("bot.chat.list", d.botChatList)
	srv.Handle("bot.chat.open", d.botChatOpen)
	srv.Handle("bot.chat.create", d.botChatCreate)
	srv.Handle("bot.chat.workspace", d.botChatWorkspace)
	srv.Handle("bot.chat.config", d.botChatConfig)
	srv.Handle("bot.chat.reset", d.botChatReset)
	srv.Handle("profile.get", d.profileGet)
	srv.Handle("profile.set", d.profileSet)
	srv.HandleStream("terminal.attach", d.terminalAttach)
	srv.HandleStream("session.chat.subscribe", d.sessionChatSubscribe)
}

type statusResult struct {
	Version   string     `json:"version"`
	Build     string     `json:"build"`
	Edition   string     `json:"edition,omitempty"`
	Pid       int        `json:"pid"`
	Home      string     `json:"home"`
	StartedAt time.Time  `json:"startedAt"`
	Terminals int        `json:"terminals"`
	Running   int        `json:"running"`
	PTY       *ptyStatus `json:"pty,omitempty"`
	RSSKB     int64      `json:"rssKB"`
	// FootprintKB 是 phys_footprint，与活动监视器一致；内存预算以它为准
	FootprintKB int64        `json:"footprintKB"`
	Awake       *awakeStatus `json:"awake,omitempty"`
	Usage       *usageStatus `json:"usage,omitempty"`
	// GitTraceSeq 是终端 git 命令记录的最新序号，界面看到它变了再取（git.trace）
	GitTraceSeq int64 `json:"gitTraceSeq,omitempty"`
	// HistoryGen 是会话索引做完的次数。历史页开着时看到它变了再刷新；旧窗口不认识这个字段。
	HistoryGen uint64 `json:"historyGen,omitempty"`
	// SnippetsRev 是常用片段库的版本号，桌面端看到变化后静默拉取同步。
	SnippetsRev int64 `json:"snippetsRev,omitempty"`
	// MobileOnline 是现在连着的手机的名字，界面在侧栏「手机」上标出来
	MobileOnline []string `json:"mobileOnline,omitempty"`
	// DeskViewer 是正在看桌面的手机，界面在手机页写出来并给「停止」（desk.stop）
	DeskViewer string `json:"deskViewer,omitempty"`
	// DeskSeq 是远程桌面状态单调序号，供本机 GUI 丢弃晚于 desk.subscribe 实时流的旧轮询快照。
	DeskSeq uint64 `json:"deskSeq,omitempty"`
	// DeskMissing 是看桌面缺的系统授权：screen、accessibility。看过一次才知道
	DeskMissing []string `json:"deskMissing,omitempty"`
	// Agents 是本机装了的 agent，界面和手机只列这些；还没检测完时为 null
	Agents  []string         `json:"agents"`
	Chat    rpc.ChatLocation `json:"chat"`
	Sandbox *sandboxStatus   `json:"sandbox,omitempty"`
}

func (d *Daemon) status(ctx context.Context, raw json.RawMessage) (any, error) {
	// 窗口的轮询带着它的终端配色（见 windowColors）与终端内联图片开关；CLI 不带
	var p struct {
		Colors       *host.Colors `json:"colors"`
		InlineImages *bool        `json:"inlineImages"`
		History      bool         `json:"history"`
	}
	if rpc.Decode(raw, &p) == nil {
		if p.Colors != nil {
			d.desktopWindowReported(ctx, *p.Colors)
		}
		if p.InlineImages != nil {
			d.desktopInlineImagesReported(ctx, *p.InlineImages)
		}
		// 历史页开着才监视会话目录。旧窗口不带这个字段，索引仍按查询时的 15 秒。
		if p.History {
			d.noteHistoryPage()
		}
	}
	d.mu.Lock()
	total, running, activePTY := len(d.terms), 0, 0
	for _, s := range d.terms {
		if s.Running() {
			running++
			if s.Terminal != nil {
				activePTY++
			}
		}
	}
	d.mu.Unlock()
	r := statusResult{
		Version: Version, Build: Build, Edition: Edition, Pid: os.Getpid(), Home: d.cfg.Home, StartedAt: d.started,
		Terminals: total, Running: running, PTY: d.ptyStatusSnapshot(activePTY),
		RSSKB: int64(procmem.Resident(os.Getpid()) >> 10), FootprintKB: int64(procmem.Footprint(os.Getpid()) >> 10),
	}
	if d.awake != nil {
		st := d.awake.status()
		r.Awake = &st
	}
	r.Usage = d.usageSnapshot(!isDesktopRequest(ctx))
	r.GitTraceSeq = d.gitTrace.latest()
	r.HistoryGen = d.historyGeneration()
	r.SnippetsRev = d.snippetsRevision()
	if d.mobile != nil {
		for _, dv := range d.mobile.Devices() {
			if dv.Online {
				r.MobileOnline = append(r.MobileOnline, dv.Name)
			}
		}
	}
	r.DeskViewer, r.DeskMissing, r.DeskSeq = d.deskStatusWithSeq()
	r.Agents = d.installedAgents()
	r.Sandbox = d.sandboxStatusSnapshot()
	var err error
	r.Chat, err = d.chatLocationContext(ctx)
	return r, err
}

// --- 查找

func (d *Daemon) session(id string) (*session, error) {
	if id == "" {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "terminal id required")
	}
	if s := d.liveSession(id); s != nil {
		return s, nil
	}
	// 上一个常驻进程留下的终端在第一次用到时恢复
	return d.restoreTerminal(id, 0, 0)
}

// liveSession 只找正托管着的终端，不恢复留下的。
func (d *Daemon) liveSession(id string) *session {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.terms[id]
}

func (d *Daemon) project(sel string) (store.Project, error) {
	if sel == "" {
		return store.Project{}, rpc.Errorf(rpc.CodeBadRequest, "project required")
	}
	p, err := d.store.FindProject(sel)
	if errors.Is(err, store.ErrNotFound) {
		return p, rpc.Errorf(rpc.CodeNotFound, "project %q not found", sel)
	}
	return p, err
}

func (d *Daemon) workspace(sel string) (store.Workspace, error) {
	if sel == "" {
		return store.Workspace{}, rpc.Errorf(rpc.CodeBadRequest, "workspace required")
	}
	ws, err := d.store.FindWorkspaces(sel)
	if err != nil {
		return store.Workspace{}, err
	}
	switch len(ws) {
	case 0:
		return store.Workspace{}, rpc.Errorf(rpc.CodeNotFound, "workspace %q not found", sel)
	case 1:
		return ws[0], nil
	}
	var names []string
	for _, w := range ws {
		names = append(names, d.workspaceLabel(w)+" ("+w.ID+")")
	}
	return store.Workspace{}, rpc.Errorf(rpc.CodeConflict, "workspace %q is ambiguous: %s", sel, strings.Join(names, ", "))
}

func (d *Daemon) workspaceLabel(w store.Workspace) string {
	p, err := d.store.FindProject(w.ProjectID)
	if err != nil {
		return w.Name
	}
	return p.Name + "/" + w.Name
}

// workspaceIndex 是一次请求里批量查好的工作区和项目名，列表接口用它代替逐条查询。
type workspaceIndex struct {
	workspaces map[string]store.Workspace
	projects   map[string]string // 项目 ID → 名称
}

func (d *Daemon) loadWorkspaceIndex(withWorkspaces bool) (*workspaceIndex, error) {
	return d.loadWorkspaceIndexContext(context.Background(), withWorkspaces)
}

func (d *Daemon) loadWorkspaceIndexContext(ctx context.Context, withWorkspaces bool) (*workspaceIndex, error) {
	ps, err := d.store.ProjectsContext(ctx)
	if err != nil {
		return nil, err
	}
	x := &workspaceIndex{projects: make(map[string]string, len(ps))}
	for _, p := range ps {
		x.projects[p.ID] = p.Name
	}
	if withWorkspaces {
		ws, err := d.store.WorkspacesContext(ctx, "")
		if err != nil {
			return nil, err
		}
		x.workspaces = make(map[string]store.Workspace, len(ws))
		for _, w := range ws {
			x.workspaces[w.ID] = w
		}
	}
	return x, nil
}

// label 与 workspaceLabel 相同。
func (x *workspaceIndex) label(w store.Workspace) string {
	if name, ok := x.projects[w.ProjectID]; ok {
		return name + "/" + w.Name
	}
	return w.Name
}

type termLockEntry struct {
	mu   sync.Mutex
	refs int
}

// lockTerminal 按终端 ID 串行化固定、休眠、关闭、恢复、改名与延迟退出提交，防止并发交错。
func (d *Daemon) lockTerminal(id string) func() {
	d.termLocksMu.Lock()
	if d.termLocks == nil {
		d.termLocks = map[string]*termLockEntry{}
	}
	e := d.termLocks[id]
	if e == nil {
		e = &termLockEntry{}
		d.termLocks[id] = e
	}
	e.refs++
	d.termLocksMu.Unlock()
	e.mu.Lock()
	return func() {
		e.mu.Unlock()
		d.termLocksMu.Lock()
		e.refs--
		if e.refs == 0 && d.termLocks[id] == e {
			delete(d.termLocks, id)
		}
		d.termLocksMu.Unlock()
	}
}

func (d *Daemon) markParkedChanged() {
	d.parkedMu.Lock()
	d.parkedGen++
	d.noParked = false
	d.parkedMu.Unlock()
}

// closeSession 结束终端并从托管列表里移除。已固定的 Agent 会话在关闭标签后转为休眠态（parked），
// 保留恢复记录与聊天文件夹；常驻进程退出时保持 running 等下次启动转 lost。
func (d *Daemon) closeSession(s *session, grace time.Duration) {
	if s == nil {
		return
	}
	unlock := d.lockTerminal(s.ID)
	defer unlock()
	_, _ = d.closeSessionLocked(s, grace, false, false)
}

func (d *Daemon) closeSessionLocked(s *session, grace time.Duration, forcePin, destroy bool) (bool, error) {
	if d.liveSession(s.ID) != s {
		return false, nil
	}
	if forcePin && s.agentName() == "" && s.savedAgent() == "" {
		return false, rpc.Errorf(rpc.CodeBadRequest, "only agent sessions can be pinned")
	}
	park := !destroy && !d.exiting.Load() && (forcePin || s.isPinned()) && (s.agentName() != "" || s.savedAgent() != "")
	if park {
		// 进程仍在跑时先同步最新会话信息并校验写库成功，写库失败时不杀进程也不丢内存记录。
		if s.Running() {
			if err := d.saveResumeErr(s, false); err != nil {
				return false, err
			}
		}
		ok, err := d.store.ParkRunningTerminal(s.ID, s.runGen)
		if err != nil {
			return false, err
		}
		if !ok {
			return false, rpc.Errorf(rpc.CodeConflict, "terminal state changed; refresh and try again")
		}
		s.mu.Lock()
		s.pinned = true
		s.mu.Unlock()
		d.markParkedChanged()
		// 固定休眠落盘成功后再中止关联的运行中定时任务与权限等待，防止随后 s.Close 触发 workerGone 误报失败。
		d.perms.CancelTerminal(s.ID)
		d.stopRunningScheduleTasksForWorker(s.ID)
		s.Close(grace)
		d.mu.Lock()
		if d.terms[s.ID] == s {
			delete(d.terms, s.ID)
		}
		d.mu.Unlock()
		d.sendDedup.DropTerminal(s.ID)
		d.dropNativeBotSyncByWorker(s.ID)
		if d.mobile != nil {
			d.mobile.DropTerminalSendDedup(s.ID)
		}
		return true, nil
	}
	s.Close(grace)
	d.mu.Lock()
	if d.terms[s.ID] == s {
		delete(d.terms, s.ID)
	}
	d.mu.Unlock()
	d.sendDedup.DropTerminal(s.ID)
	d.dropNativeBotSyncByWorker(s.ID)
	if d.mobile != nil {
		d.mobile.DropTerminalSendDedup(s.ID)
	}
	// 用户关的马上记成退出（onExit 要等 resumeSettle 才记）；常驻进程退出时关的留着恢复
	if !d.exiting.Load() {
		changed, err := d.store.ExitTerminalForGen(s.ID, s.runGen)
		if err != nil {
			log.Printf("terminal %s: record exit: %v", s.ID, err)
		}
		if changed {
			d.dropChatFolder(s.ID, cmp.Or(s.origDir, s.Dir))
		}
	}
	return false, nil
}

// closeSessions 并行关闭多个终端（用于移除工作区/项目或退出常驻进程，彻底结束不转为休眠），等全部结束后返回。
func (d *Daemon) closeSessions(ss []*session, grace time.Duration) {
	var wg sync.WaitGroup
	for _, s := range ss {
		wg.Go(func() {
			unlock := d.lockTerminal(s.ID)
			defer unlock()
			_, _ = d.closeSessionLocked(s, grace, false, true)
		})
	}
	wg.Wait()
}

func (d *Daemon) sessionsIn(workspaceID string) []*session {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []*session
	for _, s := range d.terms {
		if workspaceID == "" || s.WorkspaceID == workspaceID {
			out = append(out, s)
		}
	}
	sortSessions(out)
	return out
}

// sessionsByWorkspace 按工作区分组全部终端，各组按创建时间排序。
func (d *Daemon) sessionsByWorkspace() map[string][]*session {
	d.mu.Lock()
	out := map[string][]*session{}
	for _, s := range d.terms {
		out[s.WorkspaceID] = append(out[s.WorkspaceID], s)
	}
	d.mu.Unlock()
	for _, ss := range out {
		sortSessions(ss)
	}
	return out
}

func sortSessions(ss []*session) {
	sort.Slice(ss, func(i, j int) bool { return ss[i].CreatedAt.Before(ss[j].CreatedAt) })
}
