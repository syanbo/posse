// Package host 是常驻进程和手机操作终端的边界：它们只经这里的 Host、Terminal 接口操作终端，
// 实现是进程内的，包着 internal/term。升级交接（Pause 导出、Adopt 重建）也在这层，方案见 docs/plans/terminal-host.md。
package host

import (
	"context"
	"image"
	"os"
	"time"

	"posse/internal/term"
)

// AgentState 是终端的 agent 状态，交接时随终端带给新常驻进程。
type AgentState = term.AgentState

// Record 是升级时交给新常驻进程的一个终端，和 PTY 描述符一起经交接 socket 传过去。
type Record = term.State

// Colors 是终端的默认配色，见 term.Colors
type Colors = term.Colors

// ProgramStatus 是程序经 OSC 7501 报告的状态，见 term.ProgramStatus
type ProgramStatus = term.ProgramStatus

// DesktopClient 标识多桌面并发接入同一终端的一台桌面客户端。
type DesktopClient = term.DesktopClient

// SizeOwner 描述当前驱动终端 PTY 尺寸的一方。
type SizeOwner = term.SizeOwner

// Info 是终端建好后就不变的信息。
type Info struct {
	ID          string
	WorkspaceID string
	Dir         string
	Command     []string
	CreatedAt   time.Time
}

// StartOptions 开一个终端。回调只带终端 ID：宿主独立成进程后它们来自事件订阅。
type StartOptions struct {
	ID          string
	WorkspaceID string
	Dir         string
	Command     []string
	Env         []string
	Cols, Rows  int
	Scrollback  int
	CreatedAt   time.Time // 空是现在
	Colors      *Colors   // 起始配色，nil 时按系统外观选
	ImageLimit  *uint64   // Kitty 图形存储上限，nil 为默认开启，指向 0 为禁用
	OnTitle     func(id, title string)
	// OnTitleMeta 可选：在 OnTitle 之前同步回调，带上回调瞬间的前台进程组 ID，供调用方核对发出者。
	OnTitleMeta func(id, title string, fg int)
	OnExit      func(id string, code int)
	// OnProgramStatus 收到程序经 OSC 7501 报告的状态
	OnProgramStatus func(id string, st ProgramStatus)
}

// Host 托管所有终端。
type Host interface {
	Start(o StartOptions) (Terminal, error)
	// Adopt 按交接记录重建终端，f 是 PTY 主端（程序已结束时为 nil）；o 只用回调和回滚上限
	Adopt(o StartOptions, r Record, f *os.File) (Terminal, error)
}

// Terminal 是控制进程能对一个终端做的事。
type Terminal interface {
	Info() Info

	Running() bool
	Exited() <-chan struct{}
	ExitCode() int
	Pid() int
	// Foreground 是前台进程组 ID，取不到时为 0
	Foreground() int
	Title() string
	Size() (cols, rows int)
	LastOutput() time.Time
	LastInput() time.Time
	// Changed 在输出、标题、agent 状态变化时关闭
	Changed() <-chan struct{}

	Agent() AgentState
	SetAgent(s AgentState)
	// UpdateAgent 按当前状态算下一个状态，读写在同一把锁里，见 term.Terminal.UpdateAgent
	UpdateAgent(fn func(cur AgentState) (AgentState, bool)) (prev, next AgentState, changed bool)
	ResetAgent(s AgentState)
	// DropSubagent 划掉一个结束的后台子 agent（它们跑着时主线程停下不算完成）
	DropSubagent(id string) AgentState
	// SetTitle 给当前会话记下标题，TakeTitle 取走还没交给 agent 的那个（Claude 经 hook 拿）
	SetTitle(title, sessionID string, pending bool)
	TakeTitle() string

	// Send 是有人键入（会让"桌面有人在打字"的判断生效），Inject 是 posse 自己输入的提醒
	Send(data []byte) error
	SendContext(ctx context.Context, data []byte) error
	Inject(data []byte) error
	InjectWhen(ctx context.Context, data []byte, ready func() bool) (bool, error)
	Resize(cols, rows int)
	ResizeDesktop(key string, cols, rows int)
	// HoldSize 让终端暂时按 key 的尺寸排版（手机看着时），ReleaseSize 放掉
	HoldSize(key string, cols, rows int)
	ReleaseSize(key string)
	// SizeHeld 报告是不是按手机的尺寸排版，SizeOwner 报告当前尺寸主权方，ReclaimSize/ReclaimSizeBy 收回尺寸
	SizeHeld() bool
	SizeOwner() SizeOwner
	// CursorKeysApp 报告程序是否开着光标键应用模式，见 term.Terminal.CursorKeysApp
	CursorKeysApp() bool
	// BracketedPaste 报告程序是否开着括号粘贴模式，见 term.Terminal.BracketedPaste
	BracketedPaste() bool
	ReclaimSize()
	ReclaimSizeBy(dc DesktopClient, cols, rows int)
	Clear(redraw bool) error
	ClearContext(context.Context, bool) error
	// Colors 是程序查到的默认配色（窗口终端在用的那套），SetColors 由窗口报来
	Colors() Colors
	SetColors(c Colors)
	// ImageLimit 是当前 Kitty 图形存储上限（0 为禁用），SetImageLimit 在切换设置时实时生效
	ImageLimit() uint64
	SetImageLimit(limit uint64)

	Lines() []string
	ContainsText(sub string) bool
	Screen() []string
	ScreenTextColorsDiffer(positions func([]string) (image.Point, image.Point, bool)) bool

	// Attach 接入界面：返回快照和之后的输出，接入期间由接入方应答终端查询。
	// AttachDesktop 支持多桌面并发读写接入并按单终端协商尺寸主权与查询应答权。
	// Watch 是只看不应答的接入（手机）。
	Attach(cols, rows int) ([]byte, Subscription)
	AttachDesktop(dc DesktopClient, cols, rows int) ([]byte, Subscription, int, int, bool, bool, SizeOwner)
	Watch() ([]byte, Subscription)
	WatchSize() ([]byte, Subscription, int, int)

	Close(grace time.Duration)

	// Pause 停下读 PTY，导出交接记录和一份 PTY 描述符；交接失败时 Resume 接着读
	Pause() (Record, *os.File, error)
	Resume()
}

// Subscription 是一路输出。Output 关闭表示程序结束、接入方跟不上被断开，或内核重建（Kicked）。
type Subscription interface {
	Output() <-chan []byte
	// Received 在从 Output 取出 p 之后调用，释放排队额度
	Received(p []byte)
	// Kicked 报告 Output 是因为内核重建而关闭的，程序仍在运行，接入方要马上重新接入
	Kicked() bool
	Close()
}

// Local 是进程内的宿主：终端就在调用方的进程里。
type Local struct{}

func (Local) Start(o StartOptions) (Terminal, error) {
	t, err := term.Start(termOptions(o))
	if err != nil {
		return nil, err
	}
	return Wrap(t), nil
}

func (Local) Adopt(o StartOptions, r Record, f *os.File) (Terminal, error) {
	t, err := term.Adopt(termOptions(o), r, f)
	if err != nil {
		return nil, err
	}
	return Wrap(t), nil
}

func termOptions(o StartOptions) term.Options {
	opts := term.Options{
		ID: o.ID, WorkspaceID: o.WorkspaceID, Dir: o.Dir, Command: o.Command, Env: o.Env,
		Cols: o.Cols, Rows: o.Rows, Scrollback: o.Scrollback, CreatedAt: o.CreatedAt, Colors: o.Colors,
		ImageLimit: o.ImageLimit,
	}
	if o.OnTitle != nil || o.OnTitleMeta != nil {
		opts.OnTitle = func(t *term.Terminal, title string) {
			if o.OnTitleMeta != nil {
				o.OnTitleMeta(t.ID, title, t.Foreground())
			}
			if o.OnTitle != nil {
				o.OnTitle(t.ID, title)
			}
		}
	}
	if o.OnExit != nil {
		opts.OnExit = func(t *term.Terminal, code int) { o.OnExit(t.ID, code) }
	}
	if o.OnProgramStatus != nil {
		opts.OnProgramStatus = func(t *term.Terminal, st term.ProgramStatus) { o.OnProgramStatus(t.ID, st) }
	}
	return opts
}

// Wrap 把进程内的终端包成 Terminal（测试里自己 term.Start 的终端也用它）。
func Wrap(t *term.Terminal) Terminal { return &local{t} }

type local struct{ t *term.Terminal }

func (l *local) Info() Info {
	return Info{ID: l.t.ID, WorkspaceID: l.t.WorkspaceID, Dir: l.t.Dir, Command: l.t.Command, CreatedAt: l.t.CreatedAt}
}

func (l *local) Running() bool            { return l.t.Running() }
func (l *local) Exited() <-chan struct{}  { return l.t.Exited() }
func (l *local) ExitCode() int            { return l.t.ExitCode() }
func (l *local) Pid() int                 { return l.t.Pid() }
func (l *local) Foreground() int          { return l.t.Foreground() }
func (l *local) Title() string            { return l.t.Title() }
func (l *local) Size() (int, int)         { return l.t.Size() }
func (l *local) LastOutput() time.Time    { return l.t.LastOutput() }
func (l *local) LastInput() time.Time     { return l.t.LastInput() }
func (l *local) Changed() <-chan struct{} { return l.t.Changed() }
func (l *local) Agent() AgentState        { return l.t.Agent() }
func (l *local) SetAgent(s AgentState)    { l.t.SetAgent(s) }
func (l *local) ResetAgent(s AgentState)  { l.t.ResetAgent(s) }
func (l *local) UpdateAgent(fn func(AgentState) (AgentState, bool)) (AgentState, AgentState, bool) {
	return l.t.UpdateAgent(fn)
}
func (l *local) DropSubagent(id string) AgentState { return l.t.DropSubagent(id) }
func (l *local) SetTitle(title, sessionID string, pending bool) {
	l.t.SetTitle(title, sessionID, pending)
}
func (l *local) TakeTitle() string      { return l.t.TakeTitle() }
func (l *local) Send(data []byte) error { return l.t.Send(data) }
func (l *local) SendContext(ctx context.Context, data []byte) error {
	return l.t.SendContext(ctx, data)
}
func (l *local) Inject(data []byte) error { return l.t.Inject(data) }
func (l *local) InjectWhen(ctx context.Context, data []byte, ready func() bool) (bool, error) {
	return l.t.InjectWhen(ctx, data, ready)
}
func (l *local) Resize(cols, rows int)                    { l.t.Resize(cols, rows) }
func (l *local) ResizeDesktop(key string, cols, rows int) { l.t.ResizeDesktop(key, cols, rows) }
func (l *local) HoldSize(key string, c, r int)            { l.t.HoldSize(key, c, r) }
func (l *local) ReleaseSize(key string)                   { l.t.ReleaseSize(key) }
func (l *local) SizeHeld() bool                           { return l.t.SizeHeld() }
func (l *local) SizeOwner() SizeOwner                     { return l.t.SizeOwner() }
func (l *local) Subscribers() int                         { return l.t.Subscribers() }
func (l *local) CursorKeysApp() bool                      { return l.t.CursorKeysApp() }
func (l *local) BracketedPaste() bool                     { return l.t.BracketedPaste() }
func (l *local) ReclaimSize()                             { l.t.ReclaimSize() }
func (l *local) ReclaimSizeBy(dc DesktopClient, cols, rows int) {
	l.t.ReclaimSizeBy(dc, cols, rows)
}
func (l *local) Clear(redraw bool) error { return l.t.Clear(redraw) }
func (l *local) ClearContext(ctx context.Context, redraw bool) error {
	return l.t.ClearContext(ctx, redraw)
}
func (l *local) Colors() Colors               { return l.t.Colors() }
func (l *local) SetColors(c Colors)           { l.t.SetColors(c) }
func (l *local) ImageLimit() uint64           { return l.t.ImageLimit() }
func (l *local) SetImageLimit(limit uint64)   { l.t.SetImageLimit(limit) }
func (l *local) Lines() []string              { return l.t.Lines() }
func (l *local) ContainsText(sub string) bool { return l.t.ContainsText(sub) }
func (l *local) Screen() []string             { return l.t.Screen() }
func (l *local) ScreenTextColorsDiffer(positions func([]string) (image.Point, image.Point, bool)) bool {
	return l.t.ScreenTextColorsDiffer(positions)
}
func (l *local) Close(grace time.Duration) { l.t.Close(grace) }
func (l *local) Resume()                   { l.t.Resume() }

func (l *local) Pause() (Record, *os.File, error) { return l.t.Pause() }

func (l *local) WatchSize() ([]byte, Subscription, int, int) {
	snap, sub, cols, rows := l.t.WatchSize()
	return snap, &localSub{l.t, sub}, cols, rows
}

func (l *local) Attach(cols, rows int) ([]byte, Subscription) {
	snap, sub := l.t.Attach(cols, rows)
	return snap, &localSub{l.t, sub}
}

func (l *local) AttachDesktop(dc DesktopClient, cols, rows int) ([]byte, Subscription, int, int, bool, bool, SizeOwner) {
	snap, sub, cols, rows, held, answerQueries, owner := l.t.AttachDesktop(dc, cols, rows)
	return snap, &localSub{l.t, sub}, cols, rows, held, answerQueries, owner
}

func (l *local) Watch() ([]byte, Subscription) {
	snap, sub := l.t.Watch()
	return snap, &localSub{l.t, sub}
}

func (l *local) WatchResume(epoch, seq uint64) ([]byte, []byte, bool, uint64, uint64, Subscription) {
	delta, snap, resumed, curEpoch, curSeq, sub := l.t.WatchResume(epoch, seq)
	return delta, snap, resumed, curEpoch, curSeq, &localSub{l.t, sub}
}

type localSub struct {
	t   *term.Terminal
	sub *term.Subscriber
}

func (s *localSub) Output() <-chan []byte { return s.sub.C }
func (s *localSub) Received(p []byte)     { s.sub.Received(p) }
func (s *localSub) Kicked() bool          { return s.sub.Kicked() }
func (s *localSub) Close()                { s.t.Detach(s.sub) }
