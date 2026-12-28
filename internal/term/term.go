// Package term 托管 PTY 进程，并用 libghostty-vt 在常驻进程里维护每个终端的屏幕状态，
// 供 CLI 读取文本、界面接入时取快照。
package term

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"

	"posse/internal/vt"
)

const DefaultScrollback = 4 << 20

// 常驻进程单终端 Kitty 图形存储上限，兼顾内联图片与多终端 phys_footprint
const DefaultKittyImageLimit = 32 << 20

// 终端空闲这么久之后压缩回滚区
const compressAfter = 5 * time.Second

// 每个接入者排队未取走的输出上限；条数上限之外再限字节数，免得界面卡住时积压大量内存
const maxQueuedBytes = 4 << 20

type Options struct {
	ID          string
	WorkspaceID string
	Dir         string
	Command     []string
	Env         []string
	Cols, Rows  int
	Scrollback  int
	CreatedAt   time.Time // 空是现在；重启后恢复的终端沿用原来的，标签顺序不变
	OnExit      func(t *Terminal, code int)
	OnTitle     func(t *Terminal, title string)
	// OnProgramStatus 收到程序经 OSC 7501 报告的状态，在读协程里调用
	OnProgramStatus func(t *Terminal, st ProgramStatus)
	// Colors 是起始的默认配色，nil 时按系统外观选
	Colors *Colors
	// ImageLimit 是 Kitty 图形存储字节上限；nil 表示 DefaultKittyImageLimit，指针指向 0 表示禁用内联图片。
	ImageLimit *uint64
}

// AgentState 来自 agent 的 hooks 上报。
type AgentState struct {
	Status         string `json:"status"` // working | waiting | idle | exited
	Event          string `json:"event,omitempty"`
	SessionID      string `json:"sessionId,omitempty"`
	TranscriptPath string `json:"transcriptPath,omitempty"`
	Message        string `json:"message,omitempty"`
	ToolName       string `json:"toolName,omitempty"`
	ToolInput      string `json:"toolInput,omitempty"` // 权限请求的一行摘要
	Prompt         string `json:"prompt,omitempty"`    // 手机上的 interactivePrompt：答题卡原文或审批 JSON
	// Title 是 posse session title 给这个会话起的标题，界面和手机用它当会话名；
	// TitlePending 是 Claude 还没拿到它（下一次 UserPromptSubmit 时经 hook 交过去）
	Title        string `json:"title,omitempty"`
	TitlePending bool   `json:"titlePending,omitempty"`
	// NativeTitle 是上一次读到的原生标题，用来识别之后在 agy 里改名。
	NativeTitle string `json:"nativeTitle,omitempty"`
	// Subagents 是还在跑的后台子 agent（Claude 主线程 Stop 的 background_tasks，SubagentStop 划掉）：
	// 它们跑着时主线程停下不算本轮完成
	Subagents []string `json:"subagents,omitempty"`
	// BackgroundWait 表示主线程已空闲，但仍有定时任务或非子 agent 后台任务挂起等待。
	BackgroundWait bool `json:"backgroundWait,omitempty"`
	// KeepBackgroundWait 仅用于同会话附带空闲事件（如 Claude 60s idle_prompt、PostCompact）在 mergeAgent 中保留原 BackgroundWait，不序列化。
	KeepBackgroundWait bool      `json:"-"`
	At                 time.Time `json:"at"`
}

var libOnce sync.Once
var libErr error
var termEpochSeq atomic.Uint64

const termResumeRingCap = 2 << 20 // 2MB 原始输出环形缓冲，供断链重连增量续接

func nextTermEpoch() uint64 {
	seq := termEpochSeq.Add(1)
	// 严格控制在 IEEE-754 53 位安全整数范围内，防止经 JSON float64 往返丢失低位。
	const maxSafeEpoch = (uint64(1) << 52) - 1
	ep := ((uint64(time.Now().UnixMilli()) << 10) ^ (seq & 0x3ff)) & maxSafeEpoch
	if ep == 0 {
		ep = (seq & maxSafeEpoch) | 1
	}
	return ep
}

// Preload 提前加载 libghostty-vt，供无头服务端在启动阶段早失败检查。
func Preload() error { return loadLib() }

// loadLib 加载 libghostty-vt。
func loadLib() error {
	libOnce.Do(func() {
		path, err := vt.LibraryPath()
		if err != nil {
			libErr = err
			return
		}
		libErr = vt.Load(path)
	})
	return libErr
}

type Terminal struct {
	ID          string
	WorkspaceID string
	Command     []string
	Dir         string
	CreatedAt   time.Time

	cmd *exec.Cmd
	pid int // 接过来的终端没有 cmd，pid 来自交接记录
	pty *os.File
	// replies 把内核对终端查询的应答交给写入协程：应答产生于持锁的 Write 期间，不能在那里阻塞
	replies       chan []byte
	inputOnce     sync.Once
	inputGate     chan struct{}
	pasteCloseRem []byte // 上一次括号粘贴中途取消后尚未写出的 ESC[201~ 剩余字节，受 inputGate 保护

	lastOutput atomic.Int64
	lastInput  atomic.Int64
	// mouseLast 为 true 表示最近一次写进 PTY 的是鼠标报告，见 dropStaleMouse
	mouseLast atomic.Bool
	// size 是列数<<32|行数，与内核尺寸同步更新，读取时不必抢 smu
	size atomic.Uint64
	// answer 为 true 时由常驻进程里的内核应答程序的终端查询；
	// 界面接入后改由界面应答，避免程序收到两份回复。
	answer atomic.Bool
	// colors 是内核应答的默认配色：建终端时按系统外观选，窗口接入后换成窗口终端在用的（见 colors.go）
	colors atomic.Pointer[Colors]
	// imageLimit 是当前 Kitty 图形存储字节上限（0 为禁用）；Start、pullBack 与 Adopt 重建内核时统一读取。
	imageLimit atomic.Uint64

	exited   chan struct{}
	exitCode atomic.Int64
	readDone chan struct{} // 读协程结束（PTY 读到结尾）时关闭

	// pauseMu 保护 pause：交接期间读协程停在 park 里
	pauseMu sync.Mutex
	pause   *pauseState
	start   func() // 接过来的终端还没开始读 PTY 时，Resume 调它

	// smu 保护 emu（libghostty-vt 非线程安全），并串行化"喂给内核 + 广播给接入者"，
	// 接入时的快照与之后的输出流因此恰好衔接
	smu        sync.Mutex
	emu        *vt.Terminal
	scrollback int         // 内核的回滚区大小，重建内核时沿用
	grew       int         // 行数变多时 libghostty 留在底部的空行数，尺寸稳定后 pullBack 收掉
	settle     *time.Timer // 尺寸稳定的计时
	subs       map[*Subscriber]struct{}
	ended      bool   // PTY 已读到结尾
	tail       []byte // 读到的输出末尾没写完的转义序列或 UTF-8 字符，交接时带过去
	titleDirty bool
	prog       progScanner

	// posse.termresume.v1 增量续接状态（受 smu 保护）
	epoch         uint64
	outSeq        uint64
	lastResizeSeq uint64
	outRing       []byte
	outRingHead   int
	outRingLen    int
	idle          *time.Timer

	// pmu 串行化调整 PTY 尺寸和关闭 PTY
	pmu       sync.Mutex
	ptyClosed bool

	// zmu 保护尺寸的归属：手机查看期间终端按手机屏幕排版，界面的尺寸先记在 desk；
	// 多桌面同时看同一终端时，deskOwner 为尺寸主权者兼唯一查询应答者，其余桌面按主权者网格固定显示。
	// 锁序：永远先 zmu 再 smu。
	zmu                 sync.Mutex
	holds               []sizeHold
	desk                [2]int
	deskOwner           string
	deskOwnerLabel      string
	deskOwnerGraceUntil time.Time
	deskOwnerTimer      *time.Timer
	deskOwnerGen        uint64
	desks               []*deskSlot

	mu      sync.Mutex
	changed chan struct{} // 有新输出或状态变化时关闭并替换
	watched bool          // changed 已交给调用方；没人拿走时不必替换
	title   string
	agent   AgentState
	closing bool
	onTitle func(t *Terminal, title string)
	onProg  func(t *Terminal, st ProgramStatus)
}

// Subscriber 是一个接入的界面，收到快照之后的全部输出。
// C 被关闭表示程序已结束，或接入者跟不上被断开。
type Subscriber struct {
	C chan []byte
	// queued 是已放进 C 还没取走的字节数
	queued atomic.Int64
	// quiet 的接入者（手机）不应答终端查询，仍由常驻进程里的内核应答
	quiet bool
	// 固定网格的查看端或非主权桌面端遇到尺寸变化要重新取快照；手机 Watch 自己管理尺寸。
	fixedGrid bool
	grid      [2]int
	// sizeKey 是多桌面并发接入时对应的桌面客户端键；空表示单桌面/查看/手机接入。
	sizeKey string
	// kicked 是被断开后要马上重新接入：内核重建，或手机/另一桌面占用、放开、收回尺寸改了格子。程序仍在运行。
	kicked atomic.Bool
}

// DesktopClient 标识接入同一终端的一台桌面客户端。
type DesktopClient struct {
	Key   string
	Label string
}

// SizeOwner 描述当前驱动该终端 PTY 尺寸的一方。
type SizeOwner struct {
	Kind  string // "" | "phone" | "desktop"
	Key   string
	Label string
}

type deskSlot struct {
	key        string
	label      string
	cols, rows int
	sub        *Subscriber
}

// Kicked 报告 C 是因为要重新取快照而关闭的，程序仍在运行。
func (s *Subscriber) Kicked() bool { return s.kicked.Load() }

type sizeHold struct {
	key        any
	cols, rows int
}

// Received 由接入者在从 C 取出 p 后调用，释放排队额度。
func (s *Subscriber) Received(p []byte) { s.queued.Add(-int64(len(p))) }

func Start(o Options) (*Terminal, error) {
	if len(o.Command) == 0 {
		return nil, errors.New("empty command")
	}
	if err := loadLib(); err != nil {
		return nil, fmt.Errorf("libghostty-vt: %w", err)
	}
	if o.Cols <= 0 || o.Rows <= 0 {
		o.Cols, o.Rows = 120, 40
	}
	t := newTerminal(o)
	t.storeSize(o.Cols, o.Rows)
	emu, err := t.newEmu(o.Cols, o.Rows, o.Scrollback)
	if err != nil {
		return nil, err
	}
	t.emu = emu

	cmd := exec.Command(o.Command[0], o.Command[1:]...)
	cmd.Dir = o.Dir
	cmd.Env = Environ(o.Env)
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(o.Cols), Rows: uint16(o.Rows)})
	if err == nil {
		f, err = pollable(f)
	}
	if err != nil {
		emu.Free()
		return nil, err
	}
	t.cmd, t.pty = cmd, f
	t.idle = time.AfterFunc(compressAfter, t.compress)
	t.run()
	go func() {
		code := 0
		if err := cmd.Wait(); err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else {
				code = -1
			}
		}
		t.finish(code, o.OnExit)
	}()
	return t, nil
}

func newTerminal(o Options) *Terminal {
	if o.CreatedAt.IsZero() {
		o.CreatedAt = time.Now()
	}
	t := &Terminal{
		ID:          o.ID,
		WorkspaceID: o.WorkspaceID,
		Command:     o.Command,
		Dir:         o.Dir,
		CreatedAt:   o.CreatedAt,
		replies:     make(chan []byte, 256),
		exited:      make(chan struct{}),
		readDone:    make(chan struct{}),
		changed:     make(chan struct{}),
		subs:        map[*Subscriber]struct{}{},
		onTitle:     o.OnTitle,
		onProg:      o.OnProgramStatus,
		scrollback:  o.Scrollback,
		epoch:       nextTermEpoch(),
	}
	if o.Colors != nil {
		c := *o.Colors
		t.colors.Store(&c)
	} else {
		c := DefaultColors(systemDark())
		t.colors.Store(&c)
	}
	t.answer.Store(true)
	if o.ImageLimit != nil {
		t.imageLimit.Store(*o.ImageLimit)
	} else {
		t.imageLimit.Store(DefaultKittyImageLimit)
	}
	t.lastOutput.Store(time.Now().UnixNano())
	return t
}

func (t *Terminal) newEmu(cols, rows, scrollback int) (*vt.Terminal, error) {
	if scrollback == 0 {
		scrollback = DefaultScrollback
	}
	// Size 回调读这个内核自己：Adopt 和 pullBack 往新内核里重放快照时 t.emu 还是 nil 或旧的那个，
	// 快照里带着 CSI ? 2048 h（程序开过尺寸通知）时内核马上要尺寸
	var emu *vt.Terminal
	emu, err := vt.NewTerminal(cols, rows, vt.Effects{
		WritePTY: func(p []byte) {
			if !t.answer.Load() {
				return
			}
			select {
			case t.replies <- append([]byte(nil), p...):
			default:
			}
		},
		TitleChanged: func() { t.titleDirty = true },
		Size: func() (int, int, int, int) {
			if emu == nil {
				return cols, rows, 8, 16
			}
			c, r := emu.Size()
			return c, r, 8, 16
		},
		Dark: func() bool { return t.colors.Load().Dark() },
	})
	if err != nil {
		return nil, fmt.Errorf("terminal emulator: %w", err)
	}
	emu.SetTerminfoName("xterm-256color")
	c := t.colors.Load()
	var cursorPtr *vt.RGB
	if c.HasCursor {
		cur := c.Cursor
		cursorPtr = &cur
	}
	emu.SetColors(c.Foreground, c.Background, cursorPtr, c.palette256())
	// 字素簇占其宽度的格数，与界面里的 MyGo 终端一致
	emu.SetModeDefault(vt.ModeGraphemes, true)
	emu.SetScrollback(scrollback)
	emu.SetImageLimit(t.imageLimit.Load())
	// 初始化单格像素尺寸，使启动阶段（窗口尚未 Resize 前）的 Kitty 放置与 CSI 14t/16t 尺寸计算一致
	_ = emu.Resize(cols, rows, 8, 16)
	return emu, nil
}

// ImageLimit 返回当前终端内核的 Kitty 图形存储上限（0 表示禁用）。
func (t *Terminal) ImageLimit() uint64 { return t.imageLimit.Load() }

// SetImageLimit 动态调整终端内核的 Kitty 图形存储上限；设为 0 时同时释放已存图片并拒绝后续 a=q 探测。
func (t *Terminal) SetImageLimit(limit uint64) {
	t.smu.Lock()
	defer t.smu.Unlock()
	t.imageLimit.Store(limit)
	if t.emu != nil {
		t.emu.SetImageLimit(limit)
	}
}

// run 起读协程和应答写入协程。
func (t *Terminal) run() {
	go t.readLoop()
	go func() {
		for {
			select {
			case p := <-t.replies:
				t.writeInput(context.Background(), p)
			case <-t.exited:
				return
			}
		}
	}()
}

// finish 记下程序退出。
func (t *Terminal) finish(code int, onExit func(*Terminal, int)) {
	t.exitCode.Store(int64(code))
	// 先记录退出再放行等待者，常驻进程关闭时才不会在写库前关掉存储
	if onExit != nil {
		onExit(t, code)
	}
	close(t.exited)
	t.notify()
}

func (t *Terminal) readLoop() {
	buf := make([]byte, 64<<10)
	for {
		n, err := t.pty.Read(buf)
		if n > 0 {
			t.smu.Lock()
			title, titled := "", false
			t.tail = carry(t.tail, buf[:n])
			// 在交给内核之前：探测的应答要先于内核对紧跟着的 CSI c 的应答写回去。界面接入时也由这里应答，
			// 界面的内核同样不认识 7501
			var reports []ProgramStatus
			t.prog.feed(buf[:n], func(body []byte) {
				st, probe, ok := parseProgramStatus(body)
				switch {
				case probe:
					select {
					case t.replies <- progReply:
					default:
					}
				case ok:
					reports = append(reports, st)
				}
			})
			if t.emu != nil {
				tracking := mouseTracking(t.emu)
				t.emu.Write(buf[:n])
				if tracking && !mouseTracking(t.emu) {
					t.dropStaleMouse()
				}
				if t.titleDirty {
					t.titleDirty = false
					title, titled = t.emu.Title(), true
				}
			}
			t.appendOutRingLocked(buf[:n])
			t.broadcast(buf[:n])
			t.smu.Unlock()
			t.lastOutput.Store(time.Now().UnixNano())
			t.idle.Reset(compressAfter)
			// 程序清空标题（OSC 2 带空串）也要送出去，不然一直留着旧标题
			if titled {
				t.setTitle(title)
			}
			if t.onProg != nil {
				for _, st := range reports {
					t.onProg(t, st)
				}
			}
			t.notify()
		}
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				t.park()
				continue
			}
			break
		}
	}
	defer close(t.readDone)
	t.smu.Lock()
	t.ended = true
	for s := range t.subs {
		close(s.C)
	}
	t.subs = nil
	t.smu.Unlock()
}

// broadcast 在持有 smu 时把一段输出推给所有接入者。
func (t *Terminal) broadcast(data []byte) {
	if len(t.subs) == 0 {
		return
	}
	chunk := append([]byte(nil), data...)
	for s := range t.subs {
		if s.queued.Add(int64(len(chunk))) <= maxQueuedBytes {
			select {
			case s.C <- chunk:
				continue
			default:
			}
		}
		// 跟不上的接入者直接断开，标记 kicked 让接入方立即重连取完整快照（避免空等退出宽限）
		s.kicked.Store(true)
		delete(t.subs, s)
		close(s.C)
	}
	t.updateAnswer()
}

// clearSeq 清掉屏幕、回滚区与 Kitty 图形放置，光标回到左上角。
var clearSeq = []byte("\x1b[H\x1b[2J\x1b[3J\x1b_Ga=d,d=A,q=2\x1b\\")

// Clear 清屏并清空回滚区（界面的 ⌘K）：终端内核和各接入者都当作程序输出了一段清屏，
// 之后接入拿到的快照也是空的。redraw 时再给程序发 Ctrl+L，让 shell 重画提示符、TUI 重画界面；
// 在清屏之后发，程序重画的内容不会被清掉。
func (t *Terminal) Clear(redraw bool) error {
	return t.ClearContext(context.Background(), redraw)
}

// ClearContext 让重绘输入也服从操作取消，避免队列满时退出流程等不到清屏完成。
func (t *Terminal) ClearContext(ctx context.Context, redraw bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	t.smu.Lock()
	if t.emu != nil {
		t.emu.Write(clearSeq)
		// 彻底释放残留的 Kitty 图片存储（含 U=1 虚拟放置），随后恢复当前配额
		if limit := t.imageLimit.Load(); limit > 0 {
			t.emu.SetImageLimit(0)
			t.emu.SetImageLimit(limit)
		}
	}
	t.broadcast(clearSeq)
	t.lastResizeSeq = t.outSeq
	t.epoch = nextTermEpoch()
	t.smu.Unlock()
	t.notify()
	if redraw {
		return t.SendContext(ctx, []byte{0x0c})
	}
	return nil
}

// CursorKeysApp 报告程序是否开着光标键应用模式（DECCKM）：开着时方向键、Home、End 要发 ESC O 开头的编码，
// htop 这类 ncurses 程序只认这种。
func (t *Terminal) CursorKeysApp() bool {
	t.smu.Lock()
	defer t.smu.Unlock()
	return t.emu != nil && t.emu.Mode(vt.ModeCursorKeys)
}

// BracketedPaste 报告程序是否开着括号粘贴模式（DECSET 2004）：开着时整段文字包在 ESC[200~ 和 ESC[201~ 之间送进去，
// 程序当成一次粘贴，里面的换行不会被当成回车提交。
func (t *Terminal) BracketedPaste() bool {
	t.smu.Lock()
	defer t.smu.Unlock()
	return t.emu != nil && t.emu.Mode(vt.ModeBracketedPaste)
}

// compress 在终端空闲时压缩回滚区，降低常驻内存。
func (t *Terminal) compress() {
	t.smu.Lock()
	defer t.smu.Unlock()
	for t.emu != nil && t.emu.Compress() {
	}
}

func (t *Terminal) setTitle(title string) {
	t.mu.Lock()
	t.title = title
	t.mu.Unlock()
	if t.onTitle != nil {
		t.onTitle(t, title)
	}
}

// Attach 按界面的尺寸调整终端，返回当前快照和之后的输出流。
func (t *Terminal) Attach(cols, rows int) ([]byte, *Subscriber) {
	if cols > 0 && rows > 0 {
		t.Resize(cols, rows)
		// 刚改成的就是接入者的尺寸，不用等它稳定：先把底部的空行收掉，快照里就是拉回来的样子
		t.smu.Lock()
		t.pullBack()
		t.smu.Unlock()
	}
	return t.subscribe(&Subscriber{C: make(chan []byte, 1024)})
}

// Colors 是终端当前的默认配色。
func (t *Terminal) Colors() Colors { return *t.colors.Load() }

// SetColors 换成窗口终端在用的配色：内核照它应答程序的颜色查询，手机照它画。
func (t *Terminal) SetColors(c Colors) {
	if *t.colors.Load() == c {
		return
	}
	t.smu.Lock()
	defer t.smu.Unlock()
	t.colors.Store(&c)
	if t.emu != nil {
		var cursorPtr *vt.RGB
		if c.HasCursor {
			cur := c.Cursor
			cursorPtr = &cur
		}
		t.emu.SetColors(c.Foreground, c.Background, cursorPtr, c.palette256())
	}
}

// deskOwnerGrace 是被踢线的主权桌面重连的宽限时间；超时未重连时自动回收或交接主权，防止幽灵主权。
var deskOwnerGrace = 3 * time.Second

func (t *Terminal) hasDeskSlotLocked(key string) bool {
	for _, slot := range t.desks {
		if slot.key == key {
			return true
		}
	}
	return false
}

func (t *Terminal) cancelOwnerGraceLocked() {
	if t.deskOwnerTimer != nil {
		t.deskOwnerTimer.Stop()
		t.deskOwnerTimer = nil
	}
	t.deskOwnerGraceUntil = time.Time{}
}

func (t *Terminal) armOwnerGraceLocked() {
	t.cancelOwnerGraceLocked()
	t.deskOwnerGen++
	gen := t.deskOwnerGen
	grace := deskOwnerGrace
	t.deskOwnerGraceUntil = time.Now().Add(grace)
	t.deskOwnerTimer = time.AfterFunc(grace, func() {
		t.zmu.Lock()
		defer t.zmu.Unlock()
		if t.deskOwnerGen != gen || t.deskOwner == "" || t.hasDeskSlotLocked(t.deskOwner) {
			return
		}
		t.deskOwnerTimer = nil
		t.deskOwnerGraceUntil = time.Time{}
		t.handoffOwnerLocked()
	})
}

// handoffOwnerLocked 在当前主权端离线或超时未重连时把主权清空或交接给仍在看的下一个桌面端。
func (t *Terminal) handoffOwnerLocked() {
	if len(t.desks) == 0 {
		t.deskOwner, t.deskOwnerLabel = "", ""
		return
	}
	next := t.desks[0]
	t.deskOwner, t.deskOwnerLabel = next.key, next.label
	if !t.Running() {
		return
	}
	t.armOwnerGraceLocked()
	want := t.ownerDeskWantLocked()
	if len(t.holds) == 0 && want[0] > 0 && want[1] > 0 {
		if c, r := t.Size(); c != want[0] || r != want[1] {
			t.resize(want[0], want[1], true)
			return
		}
	}
	t.kickDesktops()
}

// AttachDesktop 让一台带身份的桌面端以读写模式接入终端：
// 首入端或当前主权端驱动 PTY 尺寸并负责终端查询应答；后入的并发桌面端仍可输入，但本地网格固定（held=true）
// 且不抢答查询（answerQueries=false），等主权端离开或主动 ReclaimSizeBy 后再切换尺寸主权。
// 返回的 cols、rows 直接来自订阅快照同一把锁内的网格尺寸，避免与快照失配。
func (t *Terminal) AttachDesktop(dc DesktopClient, cols, rows int) (snap []byte, sub *Subscriber, gridCols, gridRows int, held bool, answerQueries bool, owner SizeOwner) {
	if dc.Key == "" {
		snap, sub = t.Attach(cols, rows)
		return snap, sub, sub.grid[0], sub.grid[1], t.SizeHeld(), true, t.SizeOwner()
	}
	t.zmu.Lock()
	defer t.zmu.Unlock()

	// 若原主权端已无存活连接且过了重连宽限期，直接允许当前新接入方接管，杜绝幽灵主权。
	if t.deskOwner != "" && t.deskOwner != dc.Key && !t.hasDeskSlotLocked(t.deskOwner) && !time.Now().Before(t.deskOwnerGraceUntil) {
		t.cancelOwnerGraceLocked()
		t.deskOwner, t.deskOwnerLabel = "", ""
	}

	isOwner := t.deskOwner == "" || t.deskOwner == dc.Key
	if isOwner {
		t.cancelOwnerGraceLocked()
		t.deskOwner = dc.Key
		if dc.Label != "" {
			t.deskOwnerLabel = dc.Label
		}
		// 同一桌面客户端并发重连时，先把旧连接的应答权收掉并踢出，避免双份查询应答。
		t.kickKeyLocked(dc.Key)
		if cols > 0 && rows > 0 {
			if len(t.holds) > 0 {
				t.desk = [2]int{cols, rows}
			} else {
				t.resize(cols, rows, false)
				t.smu.Lock()
				t.pullBack()
				t.smu.Unlock()
			}
		}
		sub = &Subscriber{C: make(chan []byte, 1024), sizeKey: dc.Key}
		answerQueries = true
		held = len(t.holds) > 0
	} else {
		sub = &Subscriber{C: make(chan []byte, 1024), quiet: true, fixedGrid: true, sizeKey: dc.Key}
		answerQueries = false
		held = true
	}
	var ended bool
	snap, sub, ended = t.subscribeState(sub)
	if ended {
		// 终端已退出：若之前尚未登记任何活跃连接，不要留下空的 deskOwner。
		if isOwner && !t.hasDeskSlotLocked(dc.Key) {
			t.deskOwner, t.deskOwnerLabel = "", ""
		}
	} else {
		t.desks = append(t.desks, &deskSlot{key: dc.Key, label: dc.Label, cols: cols, rows: rows, sub: sub})
	}
	return snap, sub, sub.grid[0], sub.grid[1], held, answerQueries, t.sizeOwnerLocked()
}

func (t *Terminal) kickKeyLocked(key string) {
	t.smu.Lock()
	for sub := range t.subs {
		if sub.sizeKey == key {
			sub.quiet = true
			sub.kicked.Store(true)
			delete(t.subs, sub)
			close(sub.C)
		}
	}
	t.updateAnswer()
	t.smu.Unlock()
}

// Watch 与 Attach 相同但不改尺寸，接入者也不接管终端查询的应答。
func (t *Terminal) Watch() ([]byte, *Subscriber) {
	return t.subscribe(&Subscriber{C: make(chan []byte, 1024), quiet: true})
}

// appendOutRingLocked 将新读到的原始字节写入 2MB 环形缓冲并推进 outSeq（调用方持有 smu）。
func (t *Terminal) appendOutRingLocked(p []byte) {
	if len(p) == 0 {
		return
	}
	t.outSeq += uint64(len(p))
	if len(p) >= termResumeRingCap {
		if len(t.outRing) < termResumeRingCap {
			t.outRing = make([]byte, termResumeRingCap)
		}
		copy(t.outRing, p[len(p)-termResumeRingCap:])
		t.outRingHead = 0
		t.outRingLen = termResumeRingCap
		return
	}
	if len(t.outRing) < termResumeRingCap {
		need := t.outRingLen + len(p)
		if need > len(t.outRing) {
			nextCap := max(len(t.outRing)*2, 64<<10)
			for nextCap < need && nextCap < termResumeRingCap {
				nextCap *= 2
			}
			if nextCap > termResumeRingCap {
				nextCap = termResumeRingCap
			}
			grown := make([]byte, nextCap)
			if t.outRingLen > 0 {
				t.copyRingLocked(grown, t.outRingLen)
			}
			t.outRing = grown
			t.outRingHead = 0
		}
	}
	capN := len(t.outRing)
	writePos := (t.outRingHead + t.outRingLen) % capN
	first := min(len(p), capN-writePos)
	copy(t.outRing[writePos:], p[:first])
	if rem := len(p) - first; rem > 0 {
		copy(t.outRing[0:], p[first:])
	}
	if t.outRingLen+len(p) <= capN {
		t.outRingLen += len(p)
	} else {
		overflow := t.outRingLen + len(p) - capN
		t.outRingHead = (t.outRingHead + overflow) % capN
		t.outRingLen = capN
	}
}

func (t *Terminal) copyRingLocked(dst []byte, n int) {
	if n <= 0 || len(t.outRing) == 0 {
		return
	}
	capN := len(t.outRing)
	start := (t.outRingHead + t.outRingLen - n) % capN
	first := min(n, capN-start)
	copy(dst, t.outRing[start:start+first])
	if rem := n - first; rem > 0 {
		copy(dst[first:], t.outRing[0:rem])
	}
}

// WatchResume 在持有 smu 下原子订阅输出：若 epoch 匹配、未跨尺寸/清屏变更且缺口仍在 2MB 环内，
// 返回增量字节 [seq, outSeq) 与 resumed=true；否则回退完整快照。
func (t *Terminal) WatchResume(epoch, seq uint64) (delta, snap []byte, resumed bool, curEpoch, curSeq uint64, sub *Subscriber) {
	s := &Subscriber{C: make(chan []byte, 1024), quiet: true}
	t.smu.Lock()
	defer t.smu.Unlock()
	s.grid[0], s.grid[1] = t.Size()
	curEpoch = t.epoch
	curSeq = t.outSeq
	if epoch != 0 && epoch == t.epoch && seq >= t.lastResizeSeq && seq <= t.outSeq && t.outSeq-seq <= uint64(t.outRingLen) {
		want := int(t.outSeq - seq)
		if want > 0 {
			delta = make([]byte, want)
			t.copyRingLocked(delta, want)
		}
		resumed = true
	} else if t.emu != nil {
		snap = t.emu.Snapshot()
		snap = append(snap[:len(snap):len(snap)], t.tail...)
	}
	if t.ended {
		close(s.C)
		return delta, snap, resumed, curEpoch, curSeq, s
	}
	t.subs[s] = struct{}{}
	t.updateAnswer()
	return delta, snap, resumed, curEpoch, curSeq, s
}

func (t *Terminal) WatchSize() ([]byte, *Subscriber, int, int) {
	snap, sub := t.subscribe(&Subscriber{C: make(chan []byte, 1024), quiet: true, fixedGrid: true})
	return snap, sub, sub.grid[0], sub.grid[1]
}

func (t *Terminal) subscribe(s *Subscriber) ([]byte, *Subscriber) {
	snap, sub, _ := t.subscribeState(s)
	return snap, sub
}

func (t *Terminal) subscribeState(s *Subscriber) ([]byte, *Subscriber, bool) {
	t.smu.Lock()
	defer t.smu.Unlock()
	s.grid[0], s.grid[1] = t.Size()
	var snap []byte
	if t.emu != nil {
		// PTY 一次读约 1KB，常停在转义序列中间，内核已经吃进前半截。快照后面接上这半截，
		// 接入方的解析器才和内核在同一处；否则后半截被当成文字，少一次光标移动，按差异重画的 agent 就一直错位
		snap = t.emu.Snapshot()
		snap = append(snap[:len(snap):len(snap)], t.tail...)
	}
	if t.ended {
		close(s.C)
		return snap, s, true
	}
	t.subs[s] = struct{}{}
	t.updateAnswer()
	return snap, s, false
}

// updateAnswer 在持有 smu 时调用：没有会应答的接入者时由内核应答。
func (t *Terminal) updateAnswer() {
	for s := range t.subs {
		if !s.quiet {
			t.answer.Store(false)
			return
		}
	}
	t.answer.Store(true)
}

// Subscribers 是现在接入着的个数（测试核对接入断开后不留订阅者）。
func (t *Terminal) Subscribers() int {
	t.smu.Lock()
	defer t.smu.Unlock()
	return len(t.subs)
}

func (t *Terminal) Detach(s *Subscriber) {
	if s.sizeKey == "" {
		t.smu.Lock()
		if _, ok := t.subs[s]; ok {
			delete(t.subs, s)
			close(s.C)
		}
		t.updateAnswer()
		t.smu.Unlock()
		return
	}
	t.zmu.Lock()
	defer t.zmu.Unlock()
	t.smu.Lock()
	if _, ok := t.subs[s]; ok {
		delete(t.subs, s)
		close(s.C)
	}
	t.updateAnswer()
	t.smu.Unlock()

	removed := false
	t.desks = slices.DeleteFunc(t.desks, func(slot *deskSlot) bool {
		if slot.sub == s {
			removed = true
			return true
		}
		return false
	})
	if !removed || t.deskOwner != s.sizeKey {
		return
	}
	// 同一桌面客户端可能还有另一路正在交接的新连接，存在时保持主权不变。
	if t.hasDeskSlotLocked(s.sizeKey) {
		return
	}
	// 被踢线是为了立刻重连刷新状态：给短宽限窗口等待原主权端重连，超时未回再自动交接或清空。
	if s.Kicked() {
		t.armOwnerGraceLocked()
		return
	}
	t.cancelOwnerGraceLocked()
	t.handoffOwnerLocked()
}

func (t *Terminal) notify() {
	t.mu.Lock()
	if t.watched {
		close(t.changed)
		t.changed = make(chan struct{})
		t.watched = false
	}
	t.mu.Unlock()
}

// Changed 返回一个在下次输出或状态变化时关闭的 channel。
func (t *Terminal) Changed() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.watched = true
	return t.changed
}

func (t *Terminal) Exited() <-chan struct{} { return t.exited }

func (t *Terminal) Running() bool {
	select {
	case <-t.exited:
		return false
	default:
		return true
	}
}

func (t *Terminal) ExitCode() int { return int(t.exitCode.Load()) }

func (t *Terminal) Pid() int {
	if t.cmd == nil {
		return t.pid
	}
	if t.cmd.Process == nil {
		return 0
	}
	return t.cmd.Process.Pid
}

// Foreground 返回终端前台进程组的 ID，取不到（已关闭等）时返回 0。
// 经 SyscallConn 取描述符：调 Fd() 会把 PTY 改成阻塞模式。
func (t *Terminal) Foreground() int {
	t.pmu.Lock()
	defer t.pmu.Unlock()
	if t.ptyClosed {
		return 0
	}
	rc, err := t.pty.SyscallConn()
	if err != nil {
		return 0
	}
	pg := 0
	rc.Control(func(fd uintptr) {
		if v, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP); err == nil {
			pg = v
		}
	})
	return pg
}

// ResetAgent 整个换掉 agent 状态，不沿用之前的会话信息：终端里换了一个 agent 时用。
func (t *Terminal) ResetAgent(s AgentState) {
	t.mu.Lock()
	t.agent = s
	t.mu.Unlock()
	t.notify()
}

// SetTitle 的会话 ID 来自当前命令环境；先于新会话的 hook 到达时也要更新归属。
func (t *Terminal) SetTitle(title, sessionID string, pending bool) {
	t.mu.Lock()
	if sessionID != "" && t.agent.SessionID != sessionID {
		switched := t.agent.SessionID != ""
		t.agent.SessionID = sessionID
		// 旧会话的消息、审批和子 agent 不能跟着新标题归到新会话。
		t.agent.TranscriptPath, t.agent.Message = "", ""
		t.agent.ToolName, t.agent.ToolInput, t.agent.Prompt = "", "", ""
		t.agent.Subagents = nil
		t.agent.NativeTitle = ""
		if switched {
			t.agent.BackgroundWait = false
		}
	}
	t.agent.Title, t.agent.TitlePending = title, pending
	t.mu.Unlock()
	t.notify()
}

// TakeTitle 返回还没交给 agent 的标题并标成已交，没有时返回空。
func (t *Terminal) TakeTitle() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.agent.TitlePending {
		return ""
	}
	t.agent.TitlePending = false
	return t.agent.Title
}

func (t *Terminal) LastOutput() time.Time { return time.Unix(0, t.lastOutput.Load()) }

func (t *Terminal) Title() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.title
}

func (t *Terminal) Agent() AgentState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.agent
}

func (t *Terminal) SetAgent(s AgentState) {
	t.mu.Lock()
	t.agent = t.mergeAgent(s)
	t.mu.Unlock()
	t.notify()
}

// UpdateAgent 按当前状态算出下一个状态并记下，读和写在同一把锁里：同时到的 hook 带来的字段不会被旧值盖掉。
// fn 返回 false 时不改；fn 里不能再调 Terminal 的方法。返回改之前和改之后的状态。
func (t *Terminal) UpdateAgent(fn func(cur AgentState) (AgentState, bool)) (prev, next AgentState, changed bool) {
	t.mu.Lock()
	prev = t.agent
	s, ok := fn(prev)
	if ok {
		t.agent = t.mergeAgent(s)
	}
	next = t.agent
	t.mu.Unlock()
	if ok {
		t.notify()
	}
	return prev, next, ok
}

// mergeAgent 在持有 mu 时把新状态和当前的合起来。
func (t *Terminal) mergeAgent(s AgentState) AgentState {
	// 有的事件不带会话信息，沿用之前拿到的。离开等待就清掉卡片，免得上一张审批卡
	// 停在已经继续干活的会话上。仍在等待、但这次没带新提示的事件要留着原卡片：
	// Claude 的 Notification permission_prompt 会在答题卡还在时再响一次，payload 是空的。
	switched := t.agent.SessionID != "" && s.SessionID != "" && s.SessionID != t.agent.SessionID
	if s.SessionID == "" {
		s.SessionID = t.agent.SessionID
	}
	if s.TranscriptPath == "" && s.SessionID == t.agent.SessionID {
		s.TranscriptPath = t.agent.TranscriptPath
	}
	// 标题跟着会话走：同一个会话的后续事件沿用，换了会话（新开的 agent、/clear）就不再是它的标题
	if s.Title == "" && s.SessionID == t.agent.SessionID {
		s.Title, s.TitlePending = t.agent.Title, t.agent.TitlePending
	}
	if s.NativeTitle == "" && s.SessionID == t.agent.SessionID {
		s.NativeTitle = t.agent.NativeTitle
	}
	if s.Subagents == nil && s.SessionID == t.agent.SessionID {
		s.Subagents = t.agent.Subagents
	}
	if s.Status != "idle" {
		s.BackgroundWait = false
	} else if !s.BackgroundWait && s.KeepBackgroundWait && !switched && t.agent.Status == "idle" {
		s.BackgroundWait = t.agent.BackgroundWait
	}
	s.KeepBackgroundWait = false
	if s.Status != "waiting" {
		s.ToolName, s.ToolInput, s.Prompt = "", "", ""
	} else if s.Prompt == "" {
		s.ToolName, s.ToolInput, s.Prompt = t.agent.ToolName, t.agent.ToolInput, t.agent.Prompt
	}
	return s
}

// DropSubagent 划掉一个结束的子 agent，返回改后的状态。
func (t *Terminal) DropSubagent(id string) AgentState {
	t.mu.Lock()
	// 新建切片：交出去的旧状态里的切片不能跟着变
	var list []string
	for _, v := range t.agent.Subagents {
		if v != id {
			list = append(list, v)
		}
	}
	t.agent.Subagents = list
	s := t.agent
	t.mu.Unlock()
	t.notify()
	return s
}

// Size 返回终端尺寸；终端关闭后为 0, 0。
func (t *Terminal) Size() (cols, rows int) {
	v := t.size.Load()
	return int(v >> 32), int(uint32(v))
}

// storeSize 按内核的取值范围记录尺寸。
func (t *Terminal) storeSize(cols, rows int) {
	t.size.Store(uint64(max(1, min(cols, 0xFFFF)))<<32 | uint64(max(1, min(rows, 0xFFFF))))
}

// Resize 是界面或 CLI 调整尺寸；手机查看期间只记下来，等手机离开再生效。
func (t *Terminal) Resize(cols, rows int) {
	t.zmu.Lock()
	defer t.zmu.Unlock()
	if len(t.holds) > 0 {
		t.desk = [2]int{cols, rows}
		return
	}
	t.resize(cols, rows, false)
}

// ResizeDesktop 处理带身份的桌面端尺寸变化：主权端立即驱动 PTY（手机占用时仅记为期望尺寸），
// 非主权端只记录各自期望尺寸，不改 PTY 避免多屏乒乓。
func (t *Terminal) ResizeDesktop(key string, cols, rows int) {
	if key == "" {
		t.Resize(cols, rows)
		return
	}
	t.zmu.Lock()
	defer t.zmu.Unlock()
	for _, slot := range t.desks {
		if slot.key == key {
			slot.cols, slot.rows = cols, rows
		}
	}
	if t.deskOwner != "" && t.deskOwner != key {
		return
	}
	if len(t.holds) > 0 {
		t.desk = [2]int{cols, rows}
		return
	}
	t.resize(cols, rows, false)
}

// HoldSize 让终端按 key（一个手机订阅）的尺寸排版，直到 ReleaseSize；多个手机时最后来的说了算。
func (t *Terminal) HoldSize(key any, cols, rows int) {
	t.zmu.Lock()
	defer t.zmu.Unlock()
	flip := len(t.holds) == 0
	if flip {
		t.desk[0], t.desk[1] = t.Size()
	}
	t.holds = slices.DeleteFunc(t.holds, func(h sizeHold) bool { return h.key == key })
	t.holds = append(t.holds, sizeHold{key, cols, rows})
	if c, r := t.Size(); c != cols || r != rows {
		t.resize(cols, rows, true)
	} else if flip {
		t.kickDesktops()
	}
}

func (t *Terminal) ReleaseSize(key any) {
	t.zmu.Lock()
	defer t.zmu.Unlock()
	n := len(t.holds)
	t.holds = slices.DeleteFunc(t.holds, func(h sizeHold) bool { return h.key == key })
	if len(t.holds) == n || !t.Running() {
		return
	}
	want := t.ownerDeskWantLocked()
	if len(t.holds) > 0 {
		h := t.holds[len(t.holds)-1]
		want = [2]int{h.cols, h.rows}
	} else {
		// 手机占用全部释放后清掉陈旧的 t.desk，避免后续无尺寸记录的新主权端误用历史尺寸。
		t.desk = [2]int{}
	}
	if c, r := t.Size(); want[0] > 0 && want[1] > 0 && (c != want[0] || r != want[1]) {
		t.resize(want[0], want[1], true)
	} else if len(t.holds) == 0 {
		t.kickDesktops()
	}
}

func (t *Terminal) ownerDeskWantLocked() [2]int {
	if t.deskOwner != "" {
		// 倒序取同一主权端最新一路连接的期望尺寸。
		for i := len(t.desks) - 1; i >= 0; i-- {
			slot := t.desks[i]
			if slot.key == t.deskOwner && slot.cols > 0 && slot.rows > 0 {
				return [2]int{slot.cols, slot.rows}
			}
		}
	}
	return t.desk
}

// SizeHeld 报告终端现在是不是按手机的尺寸排版。
func (t *Terminal) SizeHeld() bool {
	t.zmu.Lock()
	defer t.zmu.Unlock()
	return len(t.holds) > 0
}

// SizeOwner 返回当前驱动该终端 PTY 尺寸的一方（手机优先，其次桌面尺寸主权者）。
func (t *Terminal) SizeOwner() SizeOwner {
	t.zmu.Lock()
	defer t.zmu.Unlock()
	return t.sizeOwnerLocked()
}

func (t *Terminal) sizeOwnerLocked() SizeOwner {
	if len(t.holds) > 0 {
		return SizeOwner{Kind: "phone"}
	}
	if t.deskOwner != "" {
		label := t.deskOwnerLabel
		for _, slot := range t.desks {
			if slot.key == t.deskOwner && slot.label != "" {
				label = slot.label
				break
			}
		}
		return SizeOwner{Kind: "desktop", Key: t.deskOwner, Label: label}
	}
	return SizeOwner{}
}

// ReclaimSize 让电脑收回尺寸：放掉所有手机的占用，按界面最后要的尺寸重排。手机的订阅还在，
// 之后它离开时 ReleaseSize 找不到自己的占用，什么也不做；手机重新打开这个终端才会再占。
func (t *Terminal) ReclaimSize() {
	t.ReclaimSizeBy(DesktopClient{}, 0, 0)
}

// ReclaimSizeBy 让指定桌面端收回尺寸主权（同时释放手机占用与另一台桌面的主权），按其期望尺寸重排。
func (t *Terminal) ReclaimSizeBy(dc DesktopClient, cols, rows int) {
	t.zmu.Lock()
	defer t.zmu.Unlock()
	hadPhone := len(t.holds) > 0
	t.holds = nil
	changedOwner := false
	if dc.Key != "" {
		changedOwner = t.deskOwner != dc.Key
		t.deskOwner = dc.Key
		if dc.Label != "" {
			t.deskOwnerLabel = dc.Label
		}
		for _, slot := range t.desks {
			if slot.key == dc.Key {
				if dc.Label != "" {
					slot.label = dc.Label
				}
				if cols > 0 && rows > 0 {
					slot.cols, slot.rows = cols, rows
				}
			}
		}
	}
	if !hadPhone && !changedOwner && (cols <= 0 || rows <= 0) {
		return
	}
	if !t.Running() {
		return
	}
	want := t.ownerDeskWantLocked()
	if cols > 0 && rows > 0 {
		want = [2]int{cols, rows}
	}
	t.desk = [2]int{}
	if dc.Key != "" {
		t.armOwnerGraceLocked()
	}
	if c, r := t.Size(); want[0] > 0 && want[1] > 0 && (c != want[0] || r != want[1]) {
		t.resize(want[0], want[1], true)
	} else if hadPhone || changedOwner {
		t.kickDesktops()
	}
}

// kickDesktops 在尺寸主权或手机占用状态翻转、格子却没变时断开桌面接入，让桌面重新握手刷新 Held 与应答权。
func (t *Terminal) kickDesktops() {
	t.smu.Lock()
	defer t.smu.Unlock()
	for sub := range t.subs {
		if !sub.quiet || sub.sizeKey != "" {
			sub.kicked.Store(true)
			delete(t.subs, sub)
			close(sub.C)
		}
	}
	t.updateAnswer()
}

// external 是手机占用、放开或电脑收回尺寸。格子变了就踢开窗口那路接入，让它重新接入拿新快照：
// 光标在底部或备用屏幕时 pullBack 不会断开它，本地格子会停在手机宽度。窗口自己拖动改尺寸不踢，
// 否则拖窗口会每帧重连。手机的只看接入（quiet）不踢，它轮询尺寸后自己重取快照。
func (t *Terminal) resize(cols, rows int, external bool) {
	t.smu.Lock()
	if t.emu != nil {
		oldCols, oldRows := t.emu.Size()
		_, cy := t.emu.Cursor()
		bar := t.emu.Scrollbar()
		if t.emu.Resize(cols, rows, 8, 16) == nil {
			t.storeSize(cols, rows)
			if c, r := t.Size(); c != oldCols || r != oldRows {
				t.lastResizeSeq = t.outSeq
				t.epoch = nextTermEpoch()
				for sub := range t.subs {
					if sub.fixedGrid || (external && !sub.quiet) {
						sub.kicked.Store(true)
						delete(t.subs, sub)
						close(sub.C)
					}
				}
				t.updateAnswer()
			}
			switch {
			case rows < oldRows:
				// 变少时 libghostty 先去掉底部的空行
				t.grew = max(0, t.grew-(oldRows-rows))
			case rows > oldRows && !t.emu.AltScreen() && bar.Total > bar.Len && cy < oldRows-1:
				t.grew += rows - oldRows
				if t.settle == nil {
					t.settle = time.AfterFunc(settleAfter, t.settleRows)
				} else {
					t.settle.Reset(settleAfter)
				}
			}
		}
	}
	t.smu.Unlock()
	t.setPTYSize(cols, rows)
}

// settleAfter 是改尺寸后多久没再改算稳定：拖窗口时每帧都来一次，不能每次都重建内核。
const settleAfter = 150 * time.Millisecond

func (t *Terminal) settleRows() {
	t.smu.Lock()
	defer t.smu.Unlock()
	t.pullBack()
}

// 快照后一段里恢复光标的序列，和程序设过的滚动区域
var (
	cupRe    = regexp.MustCompile(`\x1b\[(\d+);(\d+)H`)
	regionRe = regexp.MustCompile(`\x1b\[\d+;\d+r`)
)

// pullBack 把行数变多时留在底部的空行收掉、回滚区的内容拉回屏幕，像 Terminal.app 那样内容贴着底部，
// 光标和内容的相对位置不变。libghostty 只在光标在最后一行时这么做；光标在上面时（Claude Code 的光标在
// 输入框里，下面还有状态行）新加的行空在底部，程序收到 SIGWINCH 又只在原地重画，底部就一直空着。
// 窗口变高、手机看完离开改回电脑尺寸都会这样。做法是按同样的尺寸重建内核、重放去掉底部空行的快照，
// 再断开所有接入者：它们按自己当下的尺寸重新接入拿新快照（窗口经 OnExit 重新接入，手机的流重发快照），
// 比在输出流里广播快照稳妥：窗口拖动时发出去的快照到达时尺寸可能已经变了。
// 持有 smu 时调用。程序在备用屏幕、开了原点模式或设了滚动区域（自己管着整屏的 TUI）时不动。
func (t *Terminal) pullBack() {
	grew := t.grew
	t.grew = 0
	if grew == 0 || t.emu == nil || t.ended || t.emu.AltScreen() {
		return
	}
	cols, rows := t.emu.Size()
	_, cy := t.emu.Cursor()
	// 只收掉底部连续的空行，最多 grew 行，也不动光标所在的行
	k := 0
	for k < min(grew, rows-1-cy) && t.emu.RowBlank(rows-1-k) {
		k++
	}
	if k == 0 {
		return
	}
	body, suffix := t.emu.SnapshotParts(k)
	if suffix == nil || bytes.Contains(body, []byte("\x1b[?6h")) || regionRe.Match(suffix) {
		return
	}
	cups := cupRe.FindAllSubmatchIndex(suffix, -1)
	if len(cups) == 0 {
		return
	}
	emu, err := t.newEmu(cols, rows, t.scrollback)
	if err != nil {
		return
	}
	// 重放时内核不应答：快照里没有查询，尾巴是没写完的序列、凑不成查询
	t.answer.Store(false)
	emu.Write(body)
	_, endY := emu.Cursor() // 保留下来的最后一行现在的位置
	shift := endY - (rows - 1 - k)
	// 光标跟着内容挪：改写恢复光标那一句的行号，后面重打的字（待换行状态）照旧
	cup := cups[len(cups)-1]
	row, _ := strconv.Atoi(string(suffix[cup[2]:cup[3]]))
	fixed := append([]byte(nil), suffix[:cup[2]]...)
	fixed = strconv.AppendInt(fixed, int64(row+shift), 10)
	fixed = append(fixed, suffix[cup[3]:]...)
	emu.Write(fixed)
	if title := t.emu.Title(); title != "" {
		emu.Write([]byte("\x1b]2;" + title + "\x07"))
	}
	emu.Write(t.tail)
	t.titleDirty = false
	t.emu.Free()
	t.emu = emu
	if t.idle != nil {
		t.idle.Reset(compressAfter) // 新内核的回滚区还没压缩
	}
	for s := range t.subs {
		s.kicked.Store(true)
		delete(t.subs, s)
		close(s.C)
	}
	t.updateAnswer()
}

// setPTYSize 只改 PTY 的尺寸。不用 pty.Setsize：它经 Fd() 把 PTY 改回阻塞模式。
func (t *Terminal) setPTYSize(cols, rows int) {
	t.pmu.Lock()
	defer t.pmu.Unlock()
	if t.ptyClosed {
		return
	}
	if rc, err := t.pty.SyscallConn(); err == nil {
		rc.Control(func(fd uintptr) {
			unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{Col: uint16(cols), Row: uint16(rows)})
		})
	}
}

// Send 直接写入 PTY，等同于用户键入。
func (t *Terminal) Send(data []byte) error { return t.SendContext(context.Background(), data) }

func (t *Terminal) SendContext(ctx context.Context, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// 鼠标移动/滚轮与窗口焦点报告不是用户键入，不刷新 lastInput，免得看终端或晃鼠标一直推迟任务提醒（nudgeQuiet）
	if !isNonTypingInput(data) {
		t.lastInput.Store(time.Now().UnixNano())
	}
	return t.inject(ctx, data)
}

// Inject 是 posse 自己往终端里打字（如提醒 agent 有新消息），不算作用户输入。
func (t *Terminal) Inject(data []byte) error { return t.inject(context.Background(), data) }

// InjectWhen 抢到写入次序后复查条件，再连续写入。返回值表示已经开始尝试写入。
func (t *Terminal) InjectWhen(ctx context.Context, data []byte, ready func() bool) (bool, error) {
	attempted := false
	err := t.writeInputWhen(ctx, data, func() bool {
		if !t.Running() || !ready() {
			return false
		}
		t.mouseLast.Store(false)
		attempted = true
		return true
	})
	return attempted, err
}

func (t *Terminal) inject(ctx context.Context, data []byte) error {
	if !t.Running() {
		return errors.New("terminal has exited")
	}
	mouse := isMouseReport(data)
	if mouse && lossyMouse(data) {
		// 程序忙着没读输入时（Codex 回合中、重画长会话），macOS 的 PTY 输入队列只放得下约 1 KB，
		// 再写就在报告中间截断、等程序读走再写后半截；程序读到结尾孤零零的 ESC 当成按了 Esc，
		// 后半截"[<64;53;8M"成了输入框里的字。滚轮、移动的报告丢几个无妨，不往堆着没读的队列里写；
		// 按下、松开不丢，丢了松开程序会以为键一直按着。丢掉的也按写入成功返回。
		if q := t.inputQueued(); q > mouseQueued || q+len(data) > ptyInputMax {
			return nil
		}
	}
	t.mouseLast.Store(mouse)
	return t.writeInput(ctx, data)
}

// 不给共享 PTY 设置写期限，避免取消桌面输入时也打断手机或 CLI 的写入。
// 描述符本来就是非阻塞的；只有队列写满时短暂等待，期间响应本次输入的取消。
func (t *Terminal) writeInput(ctx context.Context, data []byte) error {
	return t.writeInputWhen(ctx, data, nil)
}

const (
	bracketedPasteStart = "\x1b[200~"
	bracketedPasteEnd   = "\x1b[201~"
)

func (t *Terminal) writeInputWhen(ctx context.Context, data []byte, ready func() bool) error {
	t.inputOnce.Do(func() { t.inputGate = make(chan struct{}, 1) })
	select {
	case t.inputGate <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-t.inputGate }()
	if err := ctx.Err(); err != nil {
		return err
	}
	if ready != nil && !ready() {
		return nil
	}
	raw, err := t.pty.SyscallConn()
	if err != nil {
		return err
	}
	// 上一次括号粘贴若在中途被取消、只写进了 ESC[200~ 而丢了 ESC[201~，
	// 下次写入前先补发结束标记，避免 TUI 永久停在粘贴态吞掉后续按键。
	if len(t.pasteCloseRem) > 0 {
		wrote, werr := writePTYAll(ctx, raw, t.pasteCloseRem)
		t.pasteCloseRem = t.pasteCloseRem[wrote:]
		if len(t.pasteCloseRem) == 0 {
			t.pasteCloseRem = nil
		}
		if werr != nil {
			return werr
		}
	}
	isBracketed := len(data) >= len(bracketedPasteStart)+len(bracketedPasteEnd) &&
		bytes.HasPrefix(data, []byte(bracketedPasteStart)) &&
		bytes.HasSuffix(data, []byte(bracketedPasteEnd))
	wrote, werr := writePTYAll(ctx, raw, data)
	if werr != nil && isBracketed && wrote >= len(bracketedPasteStart) && wrote < len(data) && t.Running() {
		rem := data[wrote:]
		if len(rem) < len(bracketedPasteEnd) {
			t.pasteCloseRem = append([]byte(nil), rem...)
		} else {
			t.pasteCloseRem = []byte(bracketedPasteEnd)
		}
	}
	return werr
}

func writePTYAll(ctx context.Context, raw syscall.RawConn, data []byte) (int, error) {
	var tick *time.Ticker
	defer func() {
		if tick != nil {
			tick.Stop()
		}
	}()
	wrote := 0
	spun := 0
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return wrote, err
		}
		var n int
		var werr error
		if err := raw.Control(func(fd uintptr) { n, werr = unix.Write(int(fd), data) }); err != nil {
			return wrote, err
		}
		if n > 0 {
			wrote += n
			data = data[n:]
			spun = 0
		}
		if werr == unix.EINTR {
			continue
		}
		if werr != nil && werr != unix.EAGAIN {
			return wrote, werr
		}
		if len(data) == 0 {
			return wrote, nil
		}
		if werr != unix.EAGAIN && n > 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return wrote, err
		}
		// 队列满时用短超时 poll 等 PTY 可写：程序一读走就立即唤醒，避免每 1KB 固定睡 5ms；
		// 每轮最多等 5ms，既响应 ctx 取消也不长期占用 raw.Control 挡住 PTY 关闭。
		if spun < 2 {
			waitMs := 5
			if dl, ok := ctx.Deadline(); ok {
				rem := time.Until(dl)
				if rem <= 0 {
					return wrote, context.DeadlineExceeded
				}
				if ms := int((rem + time.Millisecond - 1) / time.Millisecond); ms < waitMs {
					waitMs = max(ms, 1)
				}
			}
			var pn int
			var perr error
			if err := raw.Control(func(fd uintptr) {
				pfds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
				pn, perr = unix.Poll(pfds, waitMs)
			}); err != nil {
				return wrote, err
			}
			if perr == nil && pn > 0 {
				spun++
				continue
			}
			if perr == nil || perr == unix.EINTR {
				spun = 0
				continue
			}
		}
		if tick == nil {
			tick = time.NewTicker(5 * time.Millisecond)
		}
		select {
		case <-ctx.Done():
			return wrote, ctx.Err()
		case <-tick.C:
			spun = 0
		}
	}
	return wrote, nil
}

// mouseQueued 是 PTY 输入队列里没读的字节超过多少时不再写滚轮、移动的报告：程序已经跟不上了。
// ptyInputMax 是写完后队列最多到多少字节，低于 macOS 约 1 KB 的上限，一次带着多条报告的写入也截不断。
const (
	mouseQueued = 256
	ptyInputMax = 960
)

// lossyMouse 判断 data（整段都是鼠标报告）是否全是滚轮或移动的报告：按键码带 64（滚轮）或 32（移动）。
func lossyMouse(data []byte) bool {
	for len(data) > 0 {
		var code, n int
		if m := sgrReport.FindSubmatch(data); m != nil {
			code, _ = strconv.Atoi(string(m[1]))
			n = len(m[0])
		} else if len(data) >= 6 {
			// X10：\x1b[M 后三个字节，按键码加了 32
			code, n = int(data[3])-32, 6
		} else {
			return false
		}
		if code&(32|64) == 0 {
			return false
		}
		data = data[n:]
	}
	return true
}

var sgrReport = regexp.MustCompile(`^\x1b\[<(\d+);\d+;\d+[Mm]`)

// inputQueued 返回程序还没读的输入字节数，取不到时为 0。
func (t *Terminal) inputQueued() int {
	t.pmu.Lock()
	defer t.pmu.Unlock()
	if t.ptyClosed {
		return 0
	}
	n := 0
	if rc, err := t.pty.SyscallConn(); err == nil {
		rc.Control(func(fd uintptr) {
			n = ptyInputQueued(fd)
		})
	}
	return n
}

var kittyGraphicsReplyRe = regexp.MustCompile(`^\x1b_G[^\x1b]*\x1b\\`)

// isNonTypingInput 报告整段输入是否只含非键入控制报告（鼠标报告、窗口焦点报告 ESC[I / ESC[O、
// Kitty 图形协议应答 ESC_G...ESC\），这类流量不应刷新 lastInput，以免影响任务提醒的安静窗口或误判为新一轮用户输入。
func isNonTypingInput(data []byte) bool {
	if len(data) == 0 {
		return true
	}
	for len(data) > 0 {
		if m := sgrReport.Find(data); m != nil {
			data = data[len(m):]
			continue
		}
		if m := kittyGraphicsReplyRe.Find(data); m != nil {
			data = data[len(m):]
			continue
		}
		if len(data) >= 6 && data[0] == 0x1b && data[1] == '[' && data[2] == 'M' && data[3] >= 0x20 && data[4] >= 0x20 && data[5] >= 0x20 {
			data = data[6:]
			continue
		}
		if len(data) >= 3 && data[0] == 0x1b && data[1] == '[' && (data[2] == 'I' || data[2] == 'O') {
			data = data[3:]
			continue
		}
		return false
	}
	return true
}

// isMouseReport 报告整段输入都是鼠标报告（SGR 和 X10 两种编码）。X10 的三个字节是原始字节（32 加按键、列、行），
// 第 96 列、行以后是 0x80 以上，不是 UTF-8：Go 的正则按 UTF-8 码点匹配，认不出这些字节，所以逐字节看。
func isMouseReport(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	for len(data) > 0 {
		if m := sgrReport.Find(data); m != nil {
			data = data[len(m):]
			continue
		}
		if len(data) >= 6 && data[0] == 0x1b && data[1] == '[' && data[2] == 'M' && data[3] >= 0x20 && data[4] >= 0x20 && data[5] >= 0x20 {
			data = data[6:]
			continue
		}
		return false
	}
	return true
}

func mouseTracking(emu *vt.Terminal) bool {
	return emu.Mode(9) || emu.Mode(1000) || emu.Mode(1002) || emu.Mode(1003)
}

// dropStaleMouse 在程序关掉鼠标跟踪时丢掉 PTY 里还没读的输入，前提是最后写进去的是鼠标报告。
// 程序退出前先不读输入、最后才关鼠标跟踪（Codex 的 Shutting down…），这期间鼠标在终端上移动的
// 报告堆在 PTY 里，接着运行的 shell 会把它们读成一串"35;12;8M"。最后写的是键盘输入时不丢，免得吞掉用户打的字。
func (t *Terminal) dropStaleMouse() {
	if !t.mouseLast.Load() {
		return
	}
	t.pmu.Lock()
	defer t.pmu.Unlock()
	if t.ptyClosed {
		return
	}
	if rc, err := t.pty.SyscallConn(); err == nil {
		rc.Control(func(fd uintptr) {
			flushPTYInput(fd)
		})
	}
}

// LastInput 是最近一次用户或其他程序键入的时间，从未键入时为零值。
func (t *Terminal) LastInput() time.Time {
	if v := t.lastInput.Load(); v != 0 {
		return time.Unix(0, v)
	}
	return time.Time{}
}

// Lines 返回回滚区加屏幕的文本，去掉行尾空白和末尾空行。
func (t *Terminal) Lines() []string {
	t.smu.Lock()
	text := ""
	if t.emu != nil {
		text = t.emu.Text()
	}
	t.smu.Unlock()
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// ContainsText 判断 Lines() 的某一行是否包含 sub。
func (t *Terminal) ContainsText(sub string) bool {
	// sub 不跨行、也不以空白结尾时，在整段文本里能找到就等于在某一行里能找到（行尾被去掉的只有空白），
	// 免去逐行切分和去空白
	if sub != "" && !strings.Contains(sub, "\n") && !strings.HasSuffix(sub, " ") && !strings.HasSuffix(sub, "\t") {
		t.smu.Lock()
		text := ""
		if t.emu != nil {
			text = t.emu.Text()
		}
		t.smu.Unlock()
		return strings.Contains(text, sub)
	}
	for _, l := range t.Lines() {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

// Screen 返回当前屏幕的每一行。
func (t *Terminal) Screen() []string {
	t.smu.Lock()
	defer t.smu.Unlock()
	return t.screenLocked()
}

// ScreenTextColorsDiffer 在同一帧里定位并比较两格文字颜色，避免重画时把不同帧的内容和颜色拼在一起。
func (t *Terminal) ScreenTextColorsDiffer(positions func([]string) (image.Point, image.Point, bool)) bool {
	t.smu.Lock()
	defer t.smu.Unlock()
	if t.emu == nil {
		return false
	}
	a, b, ok := positions(t.screenLocked())
	return ok && t.emu.DifferentTextColors(a, b)
}

func (t *Terminal) screenLocked() []string {
	if t.emu == nil {
		return nil
	}
	_, rows := t.emu.Size()
	lines := make([]string, rows)
	for y := range rows {
		text, _ := t.emu.RowText(y)
		lines[y] = strings.TrimRight(string(text), " \t")
	}
	return lines
}

// Close 挂断程序（SIGHUP），宽限期后仍未退出则杀掉整个进程组，最后释放终端内核。
func (t *Terminal) Close(grace time.Duration) {
	t.mu.Lock()
	if t.closing {
		t.mu.Unlock()
		return
	}
	t.closing = true
	t.mu.Unlock()
	t.zmu.Lock()
	t.cancelOwnerGraceLocked()
	t.zmu.Unlock()
	if t.Running() {
		if pid := t.Pid(); pid > 0 {
			syscall.Kill(-pid, syscall.SIGHUP)
		}
		// 关闭主端等同于挂断终端，前台作业（如 agent，自成进程组）也会收到 SIGHUP
		t.closePTY()
		select {
		case <-t.exited:
		case <-time.After(grace):
			if pid := t.Pid(); pid > 0 {
				syscall.Kill(-pid, syscall.SIGKILL)
			}
			<-t.exited
		}
	}
	t.closePTY()
	t.idle.Stop()
	t.smu.Lock()
	if t.emu != nil {
		t.emu.Free()
		t.emu = nil
		t.size.Store(0)
	}
	t.smu.Unlock()
}

// closePTY 与调整尺寸互斥：手机离开时恢复尺寸可能和关闭终端同时发生。
func (t *Terminal) closePTY() {
	t.pmu.Lock()
	defer t.pmu.Unlock()
	if !t.ptyClosed {
		t.ptyClosed = true
		t.pty.Close()
	}
}

// strippedEnv 是不应从启动常驻进程的环境泄漏进新终端的变量。
var strippedPrefixes = []string{"ORCA_", "CLAUDE_CODE_", "POSSE_", "TERM_PROGRAM", "GROK_", "ANTIGRAVITY_", "AGY_CLI_"}
var strippedNames = map[string]bool{"CLAUDECODE": true, "CLAUDE_PID": true, "CLAUDE_EFFORT": true, "TERM": true, "COLORTERM": true, "FORCE_HYPERLINK": true,
	// agent 给工具调用设的非交互环境（关颜色、关分页、git 不开编辑器不问密码）。agent 在终端里用 open 拉起 Posse.app 时，
	// 窗口和常驻进程会继承它们，再漏进之后的每个终端：Claude Code 看到 NO_COLOR 就整屏没颜色。
	// 交互 shell 会重新读用户的启动文件，用户自己设的照样生效。
	"NO_COLOR": true, "FORCE_COLOR": true, "CLICOLOR": true, "CLICOLOR_FORCE": true,
	"PAGER": true, "GIT_PAGER": true, "GH_PAGER": true, "AWS_PAGER": true, "MANPAGER": true, "SYSTEMD_PAGER": true,
	"GIT_EDITOR": true, "GIT_SEQUENCE_EDITOR": true, "GIT_TERMINAL_PROMPT": true,
	"NPM_CONFIG_COLOR": true, "PIP_NO_COLOR": true, "PIP_PROGRESS_BAR": true, "CARGO_TERM_COLOR": true}

// strippedValues 只在值和 agent 的非交互设置一样时去掉：这些变量平时也用来放 JVM 参数。
var strippedValues = map[string]string{"GRADLE_OPTS": "-Dorg.gradle.console=plain", "MAVEN_OPTS": "-Dstyle.color=never"}

// Environ 生成终端进程的环境变量。
func Environ(extra []string) []string {
	var env []string
	hasLang := false
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if strippedNames[k] || hasAnyPrefix(k, strippedPrefixes) || (strippedValues[k] != "" && strippedValues[k] == v) {
			continue
		}
		switch k {
		case "PATH":
			kv = "PATH=" + buildPath(v)
		case "LANG":
			hasLang = true
		}
		env = append(env, kv)
	}
	// 终端支持超链接（OSC 8），但 TERM_PROGRAM=posse 不在常见的支持名单里：Claude Code 等按 supports-hyperlinks
	// 判断，要 FORCE_HYPERLINK 才会把 [Image #N]、文件路径输出成可点的链接
	env = append(env, "TERM=xterm-256color", "COLORTERM=truecolor", "TERM_PROGRAM=posse", "FORCE_HYPERLINK=1")
	if !hasLang {
		if runtime.GOOS == "linux" {
			env = append(env, "LANG=C.UTF-8")
		} else {
			env = append(env, "LANG=en_US.UTF-8")
		}
	}
	return append(env, extra...)
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

// buildPath 把 posse 自身所在目录放到最前，保证终端里的 agent 能调用 posse。
func buildPath(path string) string {
	var parts []string
	if exe, err := os.Executable(); err == nil {
		parts = append(parts, filepath.Dir(exe))
	}
	for _, p := range filepath.SplitList(path) {
		if p == "" || strings.Contains(p, "/Orca.app/") || (len(parts) > 0 && p == parts[0]) {
			continue
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, string(filepath.ListSeparator))
}
