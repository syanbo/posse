package app

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"golang.org/x/crypto/argon2"

	"posse/internal/daemon"
	"posse/internal/desk"
	"posse/locales"
)

const (
	screenSaverStyleBlack = "black"
	screenSaverStyleClock = "clock"

	screenSaverAutoOff     = "off"
	screenSaverAutoDisplay = "display"
	screenSaverAutoAlways  = "always"

	screenSaverDefaultIdleMinutes        = 5
	screenSaverDebounce                  = 300 * time.Millisecond
	screenSaverWakePassword              = 20 * time.Second
	screenSaverLocalProbeTimeout         = 2 * time.Second
	screenSaverRemoteUnlockArmTimeout    = 8 * time.Second
	screenSaverRemoteUnlockConfirmWindow = 2 * time.Second
	// 点阵时钟秒切换采用 Dots Engine 的 flow 过渡（约 280ms 缓入缓出），过渡结束后停帧不空转。
	dotClockMorphDuration = 280 * time.Millisecond
	dotClockMorphFrame    = time.Second / 60

	// Argon2id 参数：1 次迭代、64 MiB 内存、4 线程、32 字节摘要（单次约 30ms，轻量安全）。
	screenSaverArgonTime    = 1
	screenSaverArgonMemory  = 64 * 1024
	screenSaverArgonThreads = 4
	screenSaverArgonKeyLen  = 32
	screenSaverSaltLen      = 16
)

var screenSaverIdleOptions = []int{3, 5, 10, 15}

// screenSaverClockDrifts 按整分钟轮换极简时钟浮窗的轻微偏移，防止 OLED 烧屏。
var screenSaverClockDrifts = []mygo.Point{
	{X: 0, Y: 0},
	{X: 24, Y: -16},
	{X: -24, Y: 16},
	{X: 18, Y: 20},
	{X: -18, Y: -20},
	{X: 28, Y: 6},
	{X: -28, Y: -6},
}

// screenSaverDisplay 记录单块显示器的几何快照，用于过滤仅 WorkArea 变化引起的 OnDisplaysChanged。
type screenSaverDisplay struct {
	ID          int64
	Bounds      mygo.Rectangle
	ScaleFactor float64
	Primary     bool
}

// shieldWindow 抽象单块显示器的纯黑底窗，便于生产用 *mygo.Window、单测演练多屏换序与回收。
type shieldWindow interface {
	SetBounds(mygo.Rectangle)
	ShowInactive()
	SetIgnoreMouseEvents(bool)
	SetContentProtection(bool)
	NativeWindowID() uint32
	Close()
}

type localDaemonSnapshot struct {
	Pid        int
	DeskViewer string
	DeskSeq    uint64
	AwakeMode  string
	HasAwake   bool
}

type deskLocalEvent struct {
	Event  string `json:"event"`
	Viewer string `json:"viewer"`
	Locked bool   `json:"locked"`
	Seq    uint64 `json:"seq,omitempty"`
}

// screenSaverState 保存本机全屏隐私屏保的运行时状态，只由 windowOwner 持有。
type screenSaverState struct {
	active          bool
	style           string
	salt            string // 活动会话冻结的密码盐快照，防止穿透期间修改或清除设置破坏当前解锁
	hash            string // 活动会话冻结的密码哈希快照
	shields         map[int64]shieldWindow
	displays        []screenSaverDisplay
	panel           *mygo.Window
	panelDisplayID  int64
	panelFocused    bool
	wakeUntil       time.Time
	cursorHidden    bool
	lastToggle      time.Time
	resetAt         time.Time
	systemLocked    bool
	systemSuspended bool
	clockDriftStep  int
	lastClockMinute int64

	// autoEnabled 和 tickActive 供后台 1s ticker 无锁判断是否需要调度主线程，空闲纯黑本机屏保零空转。
	autoEnabled   atomic.Bool
	tickActive    atomic.Bool
	idleProbeBusy atomic.Bool
	deskProbeBusy atomic.Bool

	// deskViewer、passthrough 与 localUnlocking 管理「手机看桌面时电脑保持黑屏、手机端穿透操作」的联动态。
	deskViewer              string
	deskLocked              bool
	deskSubConnected        bool   // desk.subscribe 实时长连接存活中，轮询不得用旧快照覆盖 s.deskViewer
	deskSeq                 uint64 // 已消费的最新远程桌面状态序号，过滤乱序旧快照
	passthrough             bool
	localUnlocking          bool
	remoteUnlockArmed       bool      // 手机发密码解锁系统锁屏前已预垫黑窗，等待解锁确认
	remoteUnlockArmDeadline time.Time // 预垫超时（密码输错未解锁时自动收起）
	remoteUnlockSession     bool      // 本次活动屏保由手机远程解锁系统锁屏触发
	localInputMonitorOn     bool      // 穿透态下本机实体键鼠监听是否已挂载
	lastDaemonPid           int
	excludeMu               sync.Mutex
	excludeWins             []uint32
	excludeVer              uint64
	excludeAcked            uint64
	excludeDeskSeq          uint64
	excludeAckReason        string
	excludeSending          bool

	// 点阵时钟按秒缓存，并记录上一秒亮度快照用于秒变化时的平滑过渡。
	dotCacheText  string
	dotCacheCols  int
	dotCacheRows  int
	dotCacheLit   []bool
	dotPrevLight  []float32
	dotMorphStart time.Time

	registeredAccels []string
	hotkeyConflict   bool
	conflictKeys     string

	input      string
	inputErr   string
	focusInput bool

	pwdEditing     bool
	pwdFocusReveal bool
	pwdDraft       string
	pwdConfirm     string
	pwdErr         string

	// 测试替身，生产为 nil
	nowFn                  func() time.Time
	idleFn                 func() time.Duration
	displaysFn             func() []screenSaverDisplay
	cursorFn               func() mygo.Point
	appActiveFn            func() bool
	isDarwinFn             func() bool
	hasModalFn             func() bool
	newShieldFn            func(d screenSaverDisplay, onActivity func(clicked bool)) shieldWindow
	openPanelFn            func(target screenSaverDisplay)
	closePanelFn           func()
	presentationFn         func(bool)
	hideCursorFn           func(bool)
	registerHotkeyFn       func(string, func()) error
	unregisterFn           func(string)
	focusPanelFn           func()
	postMainFn             func(func())
	probeLocalStatusFn     func(context.Context) (localDaemonSnapshot, bool)
	showingRemoteFn        func() bool
	setPanelPassthroughFn  func(passthrough bool)
	setLocalInputMonitorFn func(ignoreUserData int64, fn func(clicked bool))
	syncExcludeFn          func(ids []uint32) error
	syncExcludeAckFn       func(ids []uint32, ackSeq uint64, ackReason string) error
	notifySuppressedFn     func(bool)
	drawWhenOccludedFn     func(bool)
	hideAuxFn              func()
	restoreAuxFn           func(inactive bool)
	syncMenuFn             func(blocking bool)
	lockSystemFn           func() bool
	systemLockedInitFn     func() bool
}

func callOr[T any](override, fallback func() T) T {
	if override != nil {
		return override()
	}
	return fallback()
}

func callOr1[T any](override, fallback func(T), v T) {
	if override != nil {
		override(v)
		return
	}
	fallback(v)
}

func (a *app) ssNow() time.Time { return callOr(a.screenSaver.nowFn, time.Now) }
func (a *app) ssIsDarwin() bool {
	return callOr(a.screenSaver.isDarwinFn, func() bool { return runtime.GOOS == "darwin" })
}
func (a *app) ssIdleTime() time.Duration { return callOr(a.screenSaver.idleFn, mygo.Power.IdleTime) }
func (a *app) ssHasModal() bool          { return callOr(a.screenSaver.hasModalFn, mygo.HasModalWindow) }
func (a *app) ssPostMain(fn func())      { callOr1(a.screenSaver.postMainFn, mygo.PostMain, fn) }
func (a *app) ssCursorPoint() mygo.Point {
	return callOr(a.screenSaver.cursorFn, mygo.Screen.CursorScreenPoint)
}
func (a *app) ssAppActive() bool { return callOr(a.screenSaver.appActiveFn, mygo.App.IsActive) }
func (a *app) ssSetPresentation(on bool) {
	callOr1(a.screenSaver.presentationFn, mygo.SetScreenShieldPresentation, on)
}
func (a *app) ssSetNotifySuppressed(s bool) {
	callOr1(a.screenSaver.notifySuppressedFn, mygo.SetScreenShieldNotifySuppressed, s)
}
func (a *app) ssLockSystemScreen() bool { return callOr(a.screenSaver.lockSystemFn, lockSystemScreen) }
func (a *app) ssSystemScreenLocked() bool {
	return callOr(a.screenSaver.systemLockedInitFn, isSystemScreenLocked)
}

func (a *app) ssShowingRemote() bool {
	if a.screenSaver.showingRemoteFn != nil {
		return a.screenSaver.showingRemoteFn()
	}
	owner := a.windowOwner()
	return owner.views != nil && owner.displayed() != owner
}

func (a *app) ssDisplays() []screenSaverDisplay {
	if a.screenSaver.displaysFn != nil {
		return a.screenSaver.displaysFn()
	}
	ds := mygo.Screen.Displays()
	out := make([]screenSaverDisplay, 0, len(ds))
	for _, d := range ds {
		out = append(out, screenSaverDisplay{ID: d.ID, Bounds: d.Bounds, ScaleFactor: d.ScaleFactor, Primary: d.Primary})
	}
	return out
}

// ssSetDrawWhenOccluded 在穿透模式下临时放开遮挡绘制，确保正式发行包被黑屏盖住时底层终端仍持续刷新。
func (a *app) ssSetDrawWhenOccluded(on bool) {
	want := on || daemon.RunningDevBundle()
	if a.screenSaver.drawWhenOccludedFn != nil {
		a.screenSaver.drawWhenOccludedFn(want)
		return
	}
	ui.DrawWhenOccluded = want
	if on {
		a.windowOwner().invalidateAllWindows()
	}
}

func (a *app) syncScreenSaverTickFlag() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	need := s.active && (owner.ssShowingRemote() || s.localUnlocking || s.remoteUnlockArmed)
	s.tickActive.Store(need)
}

func (a *app) screenSaverPassthrough() bool {
	if owner := a.windowOwner(); owner != nil {
		return owner.screenSaver.active && owner.screenSaver.passthrough && !owner.screenSaver.localUnlocking
	}
	return a.screenSaver.active && a.screenSaver.passthrough && !a.screenSaver.localUnlocking
}

func (a *app) ssSetCursorHidden(hide bool) {
	if a.screenSaver.cursorHidden == hide {
		return
	}
	a.screenSaver.cursorHidden = hide
	if a.screenSaver.hideCursorFn != nil {
		a.screenSaver.hideCursorFn(hide)
		return
	}
	mygo.HideCursorUntilMouseMoves(hide)
}

func (a *app) screenSaverActive() bool {
	if owner := a.windowOwner(); owner != nil {
		return owner.screenSaver.active
	}
	return a.screenSaver.active
}

// screenSaverBlocking 报告隐私屏保当前是否处于本地拦截态（非穿透，或穿透期间本地按热键正在输密码解锁）。
// 远程桌面穿透操作期间返回 false，允许正常显示与操作设置、角色、设备独立窗口及菜单快捷键。
func (a *app) screenSaverBlocking() bool {
	return a.screenSaverActive() && !a.screenSaverPassthrough()
}

func (a *app) ssSyncMenu() {
	owner := a.windowOwner()
	if owner.screenSaver.syncMenuFn != nil {
		owner.screenSaver.syncMenuFn(owner.screenSaverBlocking())
		return
	}
	owner.refreshMenu()
}

func (a *app) forEachAuxWindow(fn func(w *mygo.Window, hidden *bool)) {
	owner := a.windowOwner()
	if owner.settings.win != nil {
		fn(owner.settings.win, &owner.settings.hiddenBySS)
	}
	if owner.rolesWin.win != nil {
		fn(owner.rolesWin.win, &owner.rolesWin.hiddenBySS)
	}
	for _, slot := range slices.Clone(owner.pluginDev.detached) {
		if slot != nil && !slot.closing && slot.win != nil {
			fn(slot.win, &slot.hiddenBySS)
		}
	}
	for _, dw := range slices.Clone(owner.deskViewers) {
		if dw != nil && !dw.closing.Load() && dw.win != nil {
			fn(dw.win, &dw.hiddenBySS)
		}
	}
}

func (a *app) hideAuxWindowsForScreenSaver() {
	owner := a.windowOwner()
	if owner.screenSaver.hideAuxFn != nil {
		owner.screenSaver.hideAuxFn()
		return
	}
	owner.forEachAuxWindow(func(w *mygo.Window, hidden *bool) {
		if w.IsVisible() && !w.IsMinimized() {
			*hidden = true
			w.Hide()
		}
	})
}

func (a *app) restoreAuxWindowsForScreenSaver(inactive bool) {
	owner := a.windowOwner()
	if owner.screenSaver.restoreAuxFn != nil {
		owner.screenSaver.restoreAuxFn(inactive)
		return
	}
	owner.forEachAuxWindow(func(w *mygo.Window, hidden *bool) {
		if *hidden {
			*hidden = false
			if inactive {
				w.ShowInactive()
			} else {
				w.Show()
			}
		}
	})
}

func (a *app) screenSaverStyle() string {
	if a.state.ScreenSaverStyle == screenSaverStyleClock {
		return screenSaverStyleClock
	}
	return screenSaverStyleBlack
}

func (a *app) screenSaverAuto() string {
	switch a.state.ScreenSaverAuto {
	case screenSaverAutoDisplay, screenSaverAutoAlways:
		return a.state.ScreenSaverAuto
	default:
		return screenSaverAutoOff
	}
}

func (a *app) syncScreenSaverAutoFlag() {
	owner := a.windowOwner()
	owner.screenSaver.autoEnabled.Store(owner.screenSaverAuto() != screenSaverAutoOff)
}

func (a *app) screenSaverIdleMinutes() int {
	if slices.Contains(screenSaverIdleOptions, a.state.ScreenSaverIdleMinutes) {
		return a.state.ScreenSaverIdleMinutes
	}
	return screenSaverDefaultIdleMinutes
}

// decodeScreenSaverPassword 严格校验已保存盐与摘要的 Base64 编码及固定长度，防止损坏凭据锁死窗口。
func decodeScreenSaverPassword(saltB64, hashB64 string) (salt, hash []byte, ok bool) {
	if saltB64 == "" || hashB64 == "" {
		return nil, nil, false
	}
	salt, err := base64.StdEncoding.DecodeString(saltB64)
	if err != nil || len(salt) != screenSaverSaltLen {
		return nil, nil, false
	}
	hash, err = base64.StdEncoding.DecodeString(hashB64)
	if err != nil || len(hash) != screenSaverArgonKeyLen {
		return nil, nil, false
	}
	return salt, hash, true
}

func (a *app) screenSaverHasPassword() bool {
	if a.state.ScreenSaverUnlock == "shortcut" {
		return false
	}
	_, _, ok := decodeScreenSaverPassword(a.state.ScreenSaverPasswordSalt, a.state.ScreenSaverPasswordHash)
	return ok
}

func (a *app) screenSaverRemoteUnlock() bool {
	return !a.state.ScreenSaverRemoteUnlockOff
}

func (a *app) screenSaverRelockOnDisconnect() bool {
	return a.screenSaverRemoteUnlock() && a.state.ScreenSaverRelockOnDisconnect
}

// hashScreenSaverPassword 用随机盐 + Argon2id 计算本地解锁密码摘要。
func hashScreenSaverPassword(password string) (saltB64, hashB64 string, err error) {
	salt := make([]byte, screenSaverSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", "", err
	}
	hash := argon2.IDKey([]byte(password), salt, screenSaverArgonTime, screenSaverArgonMemory, screenSaverArgonThreads, screenSaverArgonKeyLen)
	return base64.StdEncoding.EncodeToString(salt), base64.StdEncoding.EncodeToString(hash), nil
}

// verifyScreenSaverPassword 用恒定时间比对校验密码是否匹配已存固定长度盐和摘要。
func verifyScreenSaverPassword(password, saltB64, hashB64 string) bool {
	if password == "" {
		return false
	}
	salt, want, ok := decodeScreenSaverPassword(saltB64, hashB64)
	if !ok {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, screenSaverArgonTime, screenSaverArgonMemory, screenSaverArgonThreads, screenSaverArgonKeyLen)
	return subtle.ConstantTimeCompare(got, want) == 1
}

// startScreenSaverWatch 在本机主窗口就绪后注册全局快捷键、显示器/电源监听与自动空闲轮询。
func (a *app) startScreenSaverWatch(ctx context.Context) {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
		return
	}
	owner.screenSaver.systemLocked = owner.ssSystemScreenLocked()
	owner.resetScreenSaverIdle()
	owner.syncScreenSaverAutoFlag()
	owner.syncGlobalShortcuts()
	owner.startDeskSubscription(ctx)

	mygo.Screen.OnDisplaysChanged(func() {
		owner.ssPostMain(owner.onScreenSaverDisplaysChanged)
	})
	mygo.Power.OnLockScreen(func() {
		owner.ssPostMain(func() { owner.onSystemLockScreen(true) })
	})
	mygo.Power.OnUnlockScreen(func() {
		owner.ssPostMain(func() { owner.onSystemLockScreen(false) })
	})
	mygo.Power.OnSuspend(func() {
		owner.ssPostMain(func() { owner.onSystemSuspend(true) })
	})
	mygo.Power.OnResume(func() {
		owner.ssPostMain(func() { owner.onSystemSuspend(false) })
	})
	mygo.App.OnDidBecomeActive(func() {
		owner.ssPostMain(owner.onScreenSaverAppActivated)
	})

	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				// 仅在开启自动屏保，或屏保开启且需要远端轮询/本地解锁超时检查时才唤醒主线程。
				if !owner.screenSaver.autoEnabled.Load() && !owner.screenSaver.tickActive.Load() {
					continue
				}
				owner.ssPostMain(owner.onScreenSaverTick)
			}
		}
	}()
}

func (a *app) resetScreenSaverIdle() {
	owner := a.windowOwner()
	owner.screenSaver.resetAt = owner.ssNow()
}

func (a *app) onSystemLockScreen(locked bool) {
	owner := a.windowOwner()
	owner.screenSaver.systemLocked = locked
	if locked {
		owner.stopScreenSaver()
	} else {
		owner.screenSaver.deskLocked = false
		owner.resetScreenSaverIdle()
		owner.confirmRemoteUnlockScreenSaver()
	}
}

func (a *app) confirmRemoteUnlockScreenSaver() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active || !s.remoteUnlockArmed {
		return
	}
	s.remoteUnlockArmed = false
	s.remoteUnlockArmDeadline = time.Time{}
	owner.syncScreenSaverTickFlag()
}

// startDeskSubscription 建立到本机常驻进程的 desk.subscribe 长连接，实时接收锁屏与远程密码解锁事件。
func (a *app) startDeskSubscription(ctx context.Context) {
	owner := a.windowOwner()
	if owner.c == nil || owner.c.Remote {
		return
	}
	go func() {
		backoff := 500 * time.Millisecond
		for ctx.Err() == nil {
			var ack struct {
				Subscribed bool `json:"subscribed"`
			}
			conn, r, err := owner.c.Open(ctx, "desk.subscribe", nil, &ack)
			if err != nil {
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
					backoff = min(backoff*2, 5*time.Second)
					continue
				}
			}
			backoff = 500 * time.Millisecond
			owner.readDeskEvents(ctx, conn, r)
			_ = conn.Close()
			if ctx.Err() == nil {
				owner.ssPostMain(owner.onScreenSaverDaemonLost)
			}
		}
	}()
}

func (a *app) readDeskEvents(ctx context.Context, conn interface{ Close() error }, r *bufio.Reader) {
	owner := a.windowOwner()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	for {
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		var ev deskLocalEvent
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		owner.ssPostMain(func() { owner.onDeskLocalEvent(ev) })
	}
}

func (a *app) onDeskLocalEvent(ev deskLocalEvent) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	s.deskSubConnected = true
	if ev.Seq != 0 && ev.Seq < s.deskSeq {
		return
	}
	if ev.Seq > s.deskSeq {
		s.deskSeq = ev.Seq
	}
	switch ev.Event {
	case "snapshot":
		s.deskLocked = ev.Locked
		owner.resetScreenSaverExcludeAck()
		owner.syncScreenSaverDeskViewer(ev.Viewer)
		// 冷启动或断线重连后立即对齐真实遮罩窗口集合（含空集），清除 daemon 中可能残留的旧进程窗口 ID。
		owner.forceSyncScreenSaverExcludedWindows()
	case "viewer":
		s.deskLocked = ev.Locked
		owner.syncScreenSaverDeskViewer(ev.Viewer)
	case "locked":
		s.deskLocked = true
		if ev.Viewer != "" {
			owner.syncScreenSaverDeskViewer(ev.Viewer)
		}
	case "unlocked":
		s.deskLocked = false
		owner.confirmRemoteUnlockScreenSaver()
		if ev.Viewer != "" {
			owner.syncScreenSaverDeskViewer(ev.Viewer)
		}
	case "unlock_attempt":
		owner.onDeskUnlockAttempt(ev.Viewer, ev.Locked)
	case "shield_on":
		if ev.Viewer != "" {
			owner.syncScreenSaverDeskViewer(ev.Viewer)
		}
		if !owner.screenSaverHasPassword() {
			owner.forceSyncScreenSaverExcludedWindowsAckReason(ev.Seq, "password_required")
			return
		}
		if !owner.ssIsDarwin() || owner.ssHasModal() || s.systemLocked || s.deskLocked || ev.Locked || s.systemSuspended {
			owner.forceSyncScreenSaverExcludedWindowsAck(ev.Seq)
			return
		}
		if !s.active {
			owner.startScreenSaver()
		}
		owner.forceSyncScreenSaverExcludedWindowsAck(ev.Seq)
	case "shield_off":
		if s.systemLocked || s.deskLocked || ev.Locked {
			owner.forceSyncScreenSaverExcludedWindowsAck(ev.Seq)
			return
		}
		if s.active && s.passthrough {
			// 保留 remoteUnlockSession，避免远程会话中途关闭黑屏保护后破坏“断开自动锁回系统锁屏”策略。
			owner.stopScreenSaverInternal(true)
		}
		owner.forceSyncScreenSaverExcludedWindowsAck(ev.Seq)
	case "password_typed":
		// 密码已按回车：绝不新建遮罩也不倒置 s.deskLocked，仅在仍在预垫等待期时将超时收紧为短确认窗口。
		if s.active && s.remoteUnlockArmed {
			deadline := owner.ssNow().Add(screenSaverRemoteUnlockConfirmWindow)
			if s.remoteUnlockArmDeadline.IsZero() || deadline.Before(s.remoteUnlockArmDeadline) {
				s.remoteUnlockArmDeadline = deadline
			}
		}
	}
}

// onDeskUnlockAttempt 在手机向系统锁屏提交密码时提前在 loginwindow 下方预垫穿透态黑窗并同步排除列表，
// 保证系统解锁那一帧直接露出隐私屏保、桌面零闪现；若密码错误未解锁则在超时后自动收起。
func (a *app) onDeskUnlockAttempt(viewer string, deskLocked bool) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !owner.ssIsDarwin() || !owner.screenSaverRemoteUnlock() || !owner.screenSaverHasPassword() || owner.ssHasModal() {
		return
	}
	if deskLocked {
		s.deskLocked = true
	}
	if viewer != "" {
		s.deskViewer = viewer
	}
	if s.active {
		if s.remoteUnlockArmed {
			s.remoteUnlockArmDeadline = owner.ssNow().Add(screenSaverRemoteUnlockArmTimeout)
		}
		return
	}
	if !s.systemLocked && !s.deskLocked {
		return
	}
	if s.deskViewer == "" {
		if owner.daemon.DeskViewer != "" {
			s.deskViewer = owner.daemon.DeskViewer
		} else {
			s.deskViewer = "remote"
		}
	}
	owner.startScreenSaverInternal(true)
}

func (a *app) onSystemSuspend(suspended bool) {
	owner := a.windowOwner()
	owner.screenSaver.systemSuspended = suspended
	if suspended {
		owner.stopScreenSaver()
	} else {
		owner.resetScreenSaverIdle()
	}
}

func (a *app) isRecordingKey() bool {
	owner := a.windowOwner()
	if owner.keyRec != nil {
		return true
	}
	if owner.views != nil {
		if cur := owner.displayed(); cur != nil && cur.keyRec != nil {
			return true
		}
	}
	return false
}

func (a *app) clearKeyRecording() {
	owner := a.windowOwner()
	owner.keyRec = nil
	if owner.views != nil {
		if cur := owner.displayed(); cur != nil {
			cur.keyRec = nil
		}
	}
}

// syncGlobalShortcuts 将 keymap 中的 screenSaver 快捷键同步注册到 macOS 全局热键。
func (a *app) syncGlobalShortcuts() {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
		return
	}
	if owner.win == nil && owner.screenSaver.registerHotkeyFn == nil {
		return
	}
	unreg := owner.screenSaver.unregisterFn
	if unreg == nil {
		unreg = mygo.GlobalShortcut.Unregister
	}
	reg := owner.screenSaver.registerHotkeyFn
	if reg == nil {
		reg = mygo.GlobalShortcut.Register
	}

	for _, acc := range owner.screenSaver.registeredAccels {
		unreg(acc)
	}
	owner.screenSaver.registeredAccels = nil
	owner.screenSaver.hotkeyConflict = false
	owner.screenSaver.conflictKeys = ""

	var failed []string
	seen := map[string]bool{}
	for _, kc := range owner.keysFor("screenSaver") {
		acc := kc.accelerator()
		if acc == "" || seen[acc] {
			continue
		}
		seen[acc] = true
		if err := reg(acc, owner.handleScreenSaverHotkey); err != nil {
			owner.screenSaver.hotkeyConflict = true
			failed = append(failed, kc.String())
			continue
		}
		owner.screenSaver.registeredAccels = append(owner.screenSaver.registeredAccels, acc)
	}
	if len(failed) > 0 {
		owner.screenSaver.conflictKeys = failed[0]
	}
}

func (a *app) unregisterGlobalShortcuts() {
	owner := a.windowOwner()
	unreg := owner.screenSaver.unregisterFn
	if unreg == nil {
		if owner.win == nil {
			return
		}
		unreg = mygo.GlobalShortcut.Unregister
	}
	for _, acc := range owner.screenSaver.registeredAccels {
		unreg(acc)
	}
	owner.screenSaver.registeredAccels = nil
}

func (a *app) enterScreenSaverLocalUnlock() {
	owner := a.windowOwner()
	if !owner.screenSaver.passthrough {
		return
	}
	owner.screenSaver.localUnlocking = true
	owner.syncScreenSaverLocalInputMonitor()
	owner.syncScreenSaverTickFlag()
	owner.applyScreenSaverShieldMouse()
	owner.applyScreenSaverPanelMode()
	owner.syncScreenSaverExcludedWindows()
	owner.ssSyncMenu()
}

// syncScreenSaverLocalInputMonitor 仅在穿透态隐私屏保（手机连着、电脑未进入本地解锁）期间挂载实体键鼠监听，
// 过滤带有 desk.RemoteInputUserData 标记的手机注入事件，让回到电脑前的物理操作可直接唤出本机密码框。
func (a *app) syncScreenSaverLocalInputMonitor() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	want := owner.ssIsDarwin() && s.active && s.passthrough && !s.localUnlocking
	if s.localInputMonitorOn == want {
		return
	}
	s.localInputMonitorOn = want
	var ignoreTag int64
	var cb func(clicked bool)
	if want {
		ignoreTag = desk.RemoteInputUserData
		cb = func(clicked bool) {
			owner.ssPostMain(func() { owner.onScreenSaverLocalInput(clicked) })
		}
	}
	if s.setLocalInputMonitorFn != nil {
		s.setLocalInputMonitorFn(ignoreTag, cb)
		return
	}
	mygo.SetScreenShieldLocalInputMonitor(ignoreTag, cb)
}

func (a *app) onScreenSaverLocalInput(_ bool) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active || !s.passthrough || s.localUnlocking {
		return
	}
	// 多屏环境下将密码浮窗移到当前实体指针所在的显示器。
	if len(s.displays) > 0 {
		target := pickDisplayForPoint(s.displays, owner.ssCursorPoint())
		if target.ID != 0 && target.ID != s.panelDisplayID {
			s.panelDisplayID = target.ID
			owner.repositionScreenSaverPanel()
		}
	}
	owner.enterScreenSaverLocalUnlock()
	owner.wakeScreenSaver(true)
}

func (a *app) onScreenSaverAppActivated() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active || (s.passthrough && !s.localUnlocking) {
		return
	}
	if owner.ssNow().Before(s.wakeUntil) && s.panel != nil {
		if !s.panelFocused {
			s.panel.Focus()
			s.panelFocused = s.panel.IsFocused()
		}
		s.focusInput = true
		owner.invalidateWin(s.panel)
	}
}

func (a *app) openScreenSaverPasswordSetup() {
	owner := a.windowOwner()
	owner.screenSaver.resetPwdDraft(true)
	owner.screenSaver.pwdFocusReveal = true
	if owner.win != nil {
		owner.openSettingsRoute(settingsRouteNotify)
	}
	owner.markDirty()
}

// startScreenSaverFromUser 供菜单、命令面板、设置页与快捷键等本机手动触发：
// 已开启时唤出本机密码框；尚未设置密码时展开设密表单而不允许无密码黑屏。
func (a *app) startScreenSaverFromUser() {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
		return
	}
	if owner.screenSaver.active {
		owner.enterScreenSaverLocalUnlock()
		owner.wakeScreenSaver(true)
		return
	}
	if !owner.screenSaverHasPassword() {
		owner.openScreenSaverPasswordSetup()
		return
	}
	owner.startScreenSaver()
}

// handleScreenSaverHotkey 响应全局或窗口内屏保快捷键（统一 300ms 防抖）。
func (a *app) handleScreenSaverHotkey() {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
		return
	}
	// 仅在未开启屏保时因正在录制快捷键放行；已开启后绝不被录制状态阻断解锁。
	if !owner.screenSaver.active && owner.isRecordingKey() {
		return
	}
	now := owner.ssNow()
	if !owner.screenSaver.lastToggle.IsZero() && now.Sub(owner.screenSaver.lastToggle) < screenSaverDebounce {
		return
	}
	owner.screenSaver.lastToggle = now
	if !owner.screenSaver.active {
		owner.startScreenSaverFromUser()
		return
	}
	// 穿透或非穿透期间按全局快捷键，统一唤出并聚焦本机密码框。
	owner.enterScreenSaverLocalUnlock()
	owner.wakeScreenSaver(true)
}

// startScreenSaver 幂等开启全屏隐私屏保；若未设置密码则静默跳过，若已开启则将焦点拉回密码浮窗。
func (a *app) startScreenSaver() {
	a.startScreenSaverInternal(false)
}

func (a *app) startScreenSaverInternal(remoteUnlock bool) {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
		return
	}
	if !owner.screenSaverHasPassword() {
		return
	}
	// 存在应用级模态框（如原生弹窗）时不覆盖，防止模态事件循环阻断密码框输入。
	if owner.ssHasModal() {
		return
	}
	// 手动从原生菜单开启时立刻结束可能进行中的快捷键录制与主题预览，避免阻断后续解锁或污染配置。
	owner.clearKeyRecording()
	if owner.themePick.open {
		owner.cancelThemePicker()
	}
	if owner.themeEdit.open {
		owner.closeThemeEditor()
	}
	if owner.screenSaver.active {
		if remoteUnlock {
			if owner.screenSaver.remoteUnlockArmed {
				owner.screenSaver.remoteUnlockArmDeadline = owner.ssNow().Add(screenSaverRemoteUnlockArmTimeout)
			}
			return
		}
		owner.enterScreenSaverLocalUnlock()
		owner.wakeScreenSaver(true)
		return
	}
	displays := owner.ssDisplays()
	if len(displays) == 0 {
		return
	}
	s := &owner.screenSaver
	if !remoteUnlock && !s.deskSubConnected && !owner.ssShowingRemote() {
		s.deskViewer = owner.daemon.DeskViewer
	}
	passthrough := remoteUnlock || s.deskViewer != ""
	s.active = true
	s.passthrough = passthrough
	s.localUnlocking = false
	s.remoteUnlockArmed = remoteUnlock
	if remoteUnlock {
		s.remoteUnlockSession = true
	}
	if remoteUnlock {
		s.remoteUnlockArmDeadline = owner.ssNow().Add(screenSaverRemoteUnlockArmTimeout)
	} else {
		s.remoteUnlockArmDeadline = time.Time{}
	}
	s.style = owner.screenSaverStyle()
	// 冻结当前会话的密码凭据快照，防止穿透期间被误清空或替换导致本地锁死。
	s.salt = owner.state.ScreenSaverPasswordSalt
	s.hash = owner.state.ScreenSaverPasswordHash
	s.displays = displays
	s.clockDriftStep = 0
	s.lastClockMinute = owner.ssNow().Unix() / 60
	s.resetDotClock()
	s.input = ""
	s.inputErr = ""
	s.panelFocused = false
	s.cursorHidden = false
	if passthrough {
		s.wakeUntil = time.Time{}
		s.focusInput = false
	} else {
		s.wakeUntil = owner.ssNow().Add(screenSaverWakePassword)
		s.focusInput = true
	}

	owner.syncScreenSaverTickFlag()
	owner.syncScreenSaverLocalInputMonitor()
	// 通知抑制独立于菜单栏展示选项，贯穿整个隐私屏保生命周期。
	owner.ssSetNotifySuppressed(true)
	// 穿透模式不隐藏系统菜单栏和 Dock，并允许底层窗口被黑屏遮挡时持续绘制。
	if passthrough {
		owner.ssSetDrawWhenOccluded(true)
	} else {
		owner.ssSetPresentation(true)
		owner.hideAuxWindowsForScreenSaver()
	}
	owner.ssSyncMenu()
	owner.openScreenSaverWindows(displays)
	owner.syncScreenSaverExcludedWindows()
	owner.markDirty()
}

// stopScreenSaver 幂等退出全屏隐私屏保，释放所有遮罩窗并恢复菜单、展示选项与空闲基准。
func (a *app) stopScreenSaver() {
	a.stopScreenSaverInternal(false)
}

func (a *app) stopScreenSaverInternal(keepRemoteUnlock bool) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active {
		return
	}
	s.active = false
	s.passthrough = false
	s.localUnlocking = false
	s.remoteUnlockArmed = false
	s.remoteUnlockArmDeadline = time.Time{}
	if !keepRemoteUnlock {
		s.remoteUnlockSession = false
	}
	s.salt, s.hash = "", ""
	s.input = ""
	s.inputErr = ""
	s.focusInput = false
	s.panelFocused = false
	s.displays = nil
	s.panelDisplayID = 0
	s.resetDotClock()

	owner.syncScreenSaverLocalInputMonitor()
	owner.syncScreenSaverTickFlag()
	owner.closeScreenSaverWindows()
	owner.syncScreenSaverExcludedWindows()
	owner.ssSetDrawWhenOccluded(false)
	owner.ssSetCursorHidden(false)
	owner.ssSetPresentation(false)
	owner.ssSetNotifySuppressed(false)
	owner.resetScreenSaverIdle()
	owner.restoreAuxWindowsForScreenSaver(false)
	owner.ssSyncMenu()
	owner.invalidateWin(owner.win)
}

func screenSaverWindowOptions(bounds mygo.Rectangle, level int, contentProtection bool) mygo.WindowOptions {
	return mygo.WindowOptions{
		Title:             appName(),
		X:                 bounds.X,
		Y:                 bounds.Y,
		Width:             bounds.Width,
		Height:            bounds.Height,
		Hidden:            true,
		DisableResize:     true,
		DisableMove:       true,
		DisableMinimize:   true,
		DisableMaximize:   true,
		DisableClose:      true,
		DisableFullScreen: true,
		DisableShadow:     true,
		BackgroundColor:   "#000000",
		ContentProtection: contentProtection,
		ScreenShield:      true,
		ScreenShieldLevel: level,
	}
}

func (a *app) createShieldWindow(d screenSaverDisplay) shieldWindow {
	owner := a.windowOwner()
	dispID := d.ID
	onAct := func(clicked bool) {
		owner.onScreenSaverShieldActivity(dispID, clicked)
	}
	if owner.screenSaver.newShieldFn != nil {
		return owner.screenSaver.newShieldFn(d, onAct)
	}
	opts := screenSaverWindowOptions(d.Bounds, 0, owner.screenSaver.passthrough)
	opts.Blank = true
	opts.OnActivity = onAct
	return mygo.NewWindow(opts)
}

func (a *app) openScreenSaverWindows(displays []screenSaverDisplay) {
	owner := a.windowOwner()
	s := &owner.screenSaver

	// 按 Display.ID 持有每块物理显示器的 0 MB 原生纯黑底窗（ShowInactive 不切换当前 Space）。
	s.shields = make(map[int64]shieldWindow, len(displays))
	for _, d := range displays {
		w := owner.createShieldWindow(d)
		if w != nil {
			w.SetIgnoreMouseEvents(s.passthrough)
			w.SetContentProtection(s.passthrough)
			w.ShowInactive()
			s.shields[d.ID] = w
		}
	}

	target := pickDisplayForPoint(displays, owner.ssCursorPoint())
	s.panelDisplayID = target.ID
	if s.openPanelFn != nil {
		s.openPanelFn(target)
		if s.setPanelPassthroughFn != nil {
			s.setPanelPassthroughFn(s.passthrough && !s.localUnlocking)
		}
		return
	}

	// 全局唯一的紧凑 ui.View 浮窗承载时钟/提示/密码框，定位在指针所在屏居中。
	opts := screenSaverWindowOptions(screenSaverPanelBounds(target.Bounds, s.clockDriftOffset()), 1, s.passthrough)
	opts.Content = ui.View(owner.buildScreenSaverPanel)
	panel := mygo.NewWindow(opts)
	panel.OnClose(func(e *mygo.CloseEvent) {
		if s.active {
			e.PreventDefault()
		}
	})
	panel.OnFocus(func() {
		s.panelFocused = true
		s.focusInput = true
		owner.invalidateWin(panel)
	})
	panel.OnBlur(func() {
		s.panelFocused = false
		owner.invalidateWin(panel)
	})
	s.panel = panel
	if s.passthrough {
		// 穿透态下不抢前台焦点：纯黑样式保持隐藏，时钟样式仅静默置顶并穿透鼠标。
		panel.SetIgnoreMouseEvents(true)
		if s.style == screenSaverStyleClock {
			panel.ShowInactive()
			owner.invalidateWin(panel)
		}
	} else {
		panel.Show()
		s.panelFocused = panel.IsFocused()
		owner.invalidateWin(panel)
	}
}

func (a *app) closeScreenSaverWindows() {
	s := &a.screenSaver
	if s.closePanelFn != nil {
		s.closePanelFn()
	} else if s.panel != nil {
		p := s.panel
		s.panel = nil
		p.Close()
	}
	shields := s.shields
	s.shields = nil
	for _, w := range shields {
		if w != nil {
			w.Close()
		}
	}
}

func (a *app) onScreenSaverShieldActivity(displayID int64, clicked bool) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active || (s.passthrough && !s.localUnlocking) {
		return
	}
	if displayID != 0 && displayID != s.panelDisplayID {
		s.panelDisplayID = displayID
		owner.repositionScreenSaverPanel()
	}
	owner.wakeScreenSaver(clicked)
}

func (a *app) wakeScreenSaver(focus bool) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active {
		return
	}
	owner.ssSetCursorHidden(false)
	s.wakeUntil = owner.ssNow().Add(screenSaverWakePassword)
	if focus {
		s.focusInput = true
		if s.focusPanelFn != nil {
			s.focusPanelFn()
		} else if s.panel != nil {
			s.panel.Focus()
			s.panelFocused = s.panel.IsFocused()
		}
	}
	owner.invalidateWin(s.panel)
}

func (a *app) dismissScreenSaverWake() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active {
		return
	}
	s.wakeUntil = time.Time{}
	s.input = ""
	s.inputErr = ""
	s.focusInput = false
	if s.passthrough && s.localUnlocking {
		owner.expireScreenSaverLocalUnlock()
		return
	}
	owner.ssSetCursorHidden(true)
	owner.invalidateWin(s.panel)
}

func (a *app) onScreenSaverDisplaysChanged() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active {
		return
	}
	next := owner.ssDisplays()
	if len(next) == 0 || slices.Equal(s.displays, next) {
		// 仅 WorkArea 变化时不做任何重建，避免 presentationOptions 引发自触发闪烁。
		return
	}
	s.displays = next
	if s.shields == nil {
		s.shields = map[int64]shieldWindow{}
	}
	seen := make(map[int64]bool, len(next))
	for _, d := range next {
		seen[d.ID] = true
		if w, ok := s.shields[d.ID]; ok && w != nil {
			// 按 Display.ID 复用原有黑底窗，确保其 OnActivity 闭包绑定的 ID 永远不会错位。
			w.SetBounds(d.Bounds)
			w.ShowInactive()
			continue
		}
		if w := owner.createShieldWindow(d); w != nil {
			w.SetIgnoreMouseEvents(s.passthrough && !s.localUnlocking)
			w.SetContentProtection(s.passthrough)
			w.ShowInactive()
			s.shields[d.ID] = w
		}
	}
	for id, w := range s.shields {
		if !seen[id] {
			delete(s.shields, id)
			if w != nil {
				w.Close()
			}
		}
	}
	owner.repositionScreenSaverPanel()
	owner.syncScreenSaverExcludedWindows()
}

func (a *app) repositionScreenSaverPanel() {
	s := &a.screenSaver
	if !s.active || len(s.displays) == 0 {
		return
	}
	target := findDisplayByID(s.displays, s.panelDisplayID)
	s.panelDisplayID = target.ID
	if s.panel == nil {
		return
	}
	bounds := screenSaverPanelBounds(target.Bounds, s.clockDriftOffset())
	s.panel.SetBounds(bounds)
	if s.passthrough && !s.localUnlocking {
		if s.style == screenSaverStyleClock {
			s.panel.ShowInactive()
		}
		return
	}
	if s.panelFocused {
		s.panel.Focus()
	} else {
		s.panel.ShowInactive()
	}
}

func (s *screenSaverState) clockDriftOffset() mygo.Point {
	if s.style != screenSaverStyleClock || len(screenSaverClockDrifts) == 0 {
		return mygo.Point{}
	}
	return screenSaverClockDrifts[s.clockDriftStep%len(screenSaverClockDrifts)]
}

func (a *app) advanceScreenSaverClock() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active || s.style != screenSaverStyleClock {
		return
	}
	s.clockDriftStep = (s.clockDriftStep + 1) % len(screenSaverClockDrifts)
	owner.repositionScreenSaverPanel()
	owner.invalidateWin(s.panel)
}

func pickDisplay(displays []screenSaverDisplay, match func(screenSaverDisplay) bool) screenSaverDisplay {
	for _, d := range displays {
		if match(d) {
			return d
		}
	}
	for _, d := range displays {
		if d.Primary {
			return d
		}
	}
	return displays[0]
}

func pickDisplayForPoint(displays []screenSaverDisplay, p mygo.Point) screenSaverDisplay {
	return pickDisplay(displays, func(d screenSaverDisplay) bool {
		b := d.Bounds
		return p.X >= b.X && p.X < b.X+b.Width && p.Y >= b.Y && p.Y < b.Y+b.Height
	})
}

func findDisplayByID(displays []screenSaverDisplay, id int64) screenSaverDisplay {
	return pickDisplay(displays, func(d screenSaverDisplay) bool { return d.ID == id })
}

func screenSaverPanelBounds(display mygo.Rectangle, drift mygo.Point) mygo.Rectangle {
	w := min(int(screenSaverPanelWidth()), max(display.Width, 1))
	h := min(int(screenSaverPanelHeight()), max(display.Height, 1))
	x := display.X + (display.Width-w)/2 + drift.X
	y := display.Y + (display.Height-h)/2 + drift.Y
	x = min(max(x, display.X), display.X+max(display.Width-w, 0))
	y = min(max(y, display.Y), display.Y+max(display.Height-h, 0))
	return mygo.Rectangle{X: x, Y: y, Width: w, Height: h}
}

// expireScreenSaverLocalUnlock 在穿透期间的本地解锁倒计时结束后幂等回落到穿透态，
// 统一恢复遮罩穿透、浮窗模式、排除列表、期间挂起的辅助窗口以及完整应用菜单。
func (a *app) expireScreenSaverLocalUnlock() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active || !s.passthrough || !s.localUnlocking || owner.ssNow().Before(s.wakeUntil) {
		return
	}
	s.localUnlocking = false
	s.input = ""
	s.inputErr = ""
	s.focusInput = false
	owner.syncScreenSaverLocalInputMonitor()
	owner.syncScreenSaverTickFlag()
	owner.applyScreenSaverShieldMouse()
	owner.applyScreenSaverPanelMode()
	owner.syncScreenSaverExcludedWindows()
	owner.restoreAuxWindowsForScreenSaver(true)
	owner.ssSyncMenu()
}

// onScreenSaverTick 由后台 1 秒定时器切回主线程调用：检查空闲自动触发、远程解锁预垫超时、本地密码解锁超时，以及远端视图本机看桌面状态。
func (a *app) onScreenSaverTick() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	owner.checkScreenSaverIdle()
	if s.active && s.remoteUnlockArmed && !owner.ssNow().Before(s.remoteUnlockArmDeadline) {
		owner.stopScreenSaver()
		return
	}
	owner.expireScreenSaverLocalUnlock()
	if s.active && owner.ssShowingRemote() {
		owner.probeLocalScreenSaverDeskViewer()
	}
}

// syncScreenSaverDeskViewerFromPoll 处理低频轮询快照：若实时订阅存活则忽略轮询，否则按序号丢弃乱序旧快照。
func (a *app) syncScreenSaverDeskViewerFromPoll(viewer string, seq uint64) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if s.deskSubConnected {
		return
	}
	if seq != 0 && seq < s.deskSeq {
		return
	}
	if seq > s.deskSeq {
		s.deskSeq = seq
	}
	owner.syncScreenSaverDeskViewer(viewer)
}

// syncScreenSaverDeskViewer 在本机看桌面观看者变化时联动切换隐私屏保穿透态：
// 手机看桌面时电脑端保持黑屏遮挡，遮罩窗放开鼠标穿透且交还菜单栏/Dock 给采集端；
// 手机断开时按远程解锁联动策略收起未确认预垫、保持隐私屏保或先触发系统重锁再交由锁屏回调收起（Fail-Closed）。
func (a *app) syncScreenSaverDeskViewer(viewer string) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if s.deskViewer == viewer {
		return
	}
	s.deskViewer = viewer
	want := viewer != ""
	if !want {
		if s.active && s.remoteUnlockArmed {
			owner.stopScreenSaver()
			return
		}
		relock := s.remoteUnlockSession
		s.remoteUnlockSession = false
		if relock && owner.screenSaverRelockOnDisconnect() {
			// 先保留黑屏遮罩（若开启）并立即请求锁回 macOS：成功时等待 onSystemLockScreen(true) 零闪现收起遮罩，
			// 失败时继续落入下方非穿透拦截态（Fail-Closed），避免暴露真实桌面。
			_ = owner.ssLockSystemScreen()
		}
	}
	if !s.active {
		return
	}
	if s.passthrough == want {
		return
	}
	s.passthrough = want
	s.localUnlocking = false
	owner.syncScreenSaverTickFlag()
	owner.applyScreenSaverPassthrough()
}

// onScreenSaverDaemonLost 在本机常驻进程暂时失联或订阅断开时复位实时态并安全退出穿透态恢复拦截，不触发系统重锁。
func (a *app) onScreenSaverDaemonLost() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	s.deskSubConnected = false
	s.deskSeq = 0
	owner.resetScreenSaverExcludeAck()
	s.deskViewer = ""
	s.deskLocked = false
	s.remoteUnlockSession = false
	if !s.active {
		return
	}
	if s.remoteUnlockArmed {
		owner.stopScreenSaver()
		return
	}
	if !s.passthrough {
		return
	}
	s.passthrough = false
	s.localUnlocking = false
	owner.syncScreenSaverTickFlag()
	owner.applyScreenSaverPassthrough()
}

func (a *app) applyScreenSaverShieldMouse() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	ignore := s.passthrough && !s.localUnlocking
	for _, w := range s.shields {
		if w != nil {
			w.SetIgnoreMouseEvents(ignore)
		}
	}
}

func (a *app) applyScreenSaverContentProtection() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	// 远程穿透态下将遮罩与时钟浮窗设为 NSWindowSharingNone：
	// 实体显示器保持纯黑防窥，同时飞书/微信/系统等截屏工具可直接穿透黑屏截取真实桌面；
	// 退出穿透态退回本机锁屏时恢复默认，保持本地隐私 Fail-Closed。
	protect := s.passthrough
	for _, w := range s.shields {
		if w != nil {
			w.SetContentProtection(protect)
		}
	}
	if s.panel != nil {
		s.panel.SetContentProtection(protect)
	}
}

func (a *app) applyScreenSaverPassthrough() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	owner.applyScreenSaverShieldMouse()
	owner.applyScreenSaverContentProtection()
	if s.passthrough {
		s.wakeUntil = time.Time{}
		s.input = ""
		s.inputErr = ""
		s.focusInput = false
		s.panelFocused = false
		owner.ssSetCursorHidden(false)
		owner.ssSetPresentation(false)
		owner.ssSetDrawWhenOccluded(true)
		owner.restoreAuxWindowsForScreenSaver(true)
	} else {
		owner.ssSetDrawWhenOccluded(false)
		owner.ssSetPresentation(true)
		owner.hideAuxWindowsForScreenSaver()
	}
	owner.ssSyncMenu()
	owner.syncScreenSaverLocalInputMonitor()
	owner.applyScreenSaverPanelMode()
	owner.syncScreenSaverExcludedWindows()
}

func (a *app) applyScreenSaverPanelMode() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	panelPassthrough := s.passthrough && !s.localUnlocking
	if s.setPanelPassthroughFn != nil {
		s.setPanelPassthroughFn(panelPassthrough)
	}
	if s.panel == nil {
		return
	}
	if panelPassthrough {
		// 先 Hide 释放可能持有的键盘焦点，时钟样式再以不抢焦点、忽略鼠标的方式重新静默显示。
		s.panel.Hide()
		s.panel.SetIgnoreMouseEvents(true)
		s.panelFocused = false
		if s.style == screenSaverStyleClock {
			s.panel.ShowInactive()
			owner.invalidateWin(s.panel)
		}
		return
	}
	s.panel.SetIgnoreMouseEvents(false)
	// 退出穿透态（手机断开）或本地按热键唤起密码框时收回键盘焦点，防止物理按键落入底层应用。
	s.panel.Show()
	s.panelFocused = s.panel.IsFocused()
	owner.invalidateWin(s.panel)
}

// onLocalDaemonPid 在发现本机常驻进程 PID 变化（重启/交接）时强制重报当前屏保排除窗口集合（含空集）。
func (a *app) onLocalDaemonPid(pid int) {
	if pid == 0 {
		return
	}
	owner := a.windowOwner()
	s := &owner.screenSaver
	if s.lastDaemonPid == pid {
		return
	}
	prev := s.lastDaemonPid
	s.lastDaemonPid = pid
	if prev != 0 {
		s.deskSubConnected = false
		s.deskSeq = 0
		owner.resetScreenSaverExcludeAck()
		owner.forceSyncScreenSaverExcludedWindows()
	}
}

func (a *app) resetScreenSaverExcludeAck() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	s.excludeMu.Lock()
	s.excludeDeskSeq = 0
	s.excludeAckReason = ""
	s.excludeMu.Unlock()
}

func (a *app) collectScreenSaverWindowIDs() []uint32 {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active {
		return nil
	}
	ids := make([]uint32, 0, len(s.shields)+1)
	for _, w := range s.shields {
		if w != nil {
			if id := w.NativeWindowID(); id != 0 {
				ids = append(ids, id)
			}
		}
	}
	if s.panel != nil {
		if id := s.panel.NativeWindowID(); id != 0 {
			ids = append(ids, id)
		}
	}
	return desk.NormalizeWindowIDs(ids)
}

// syncScreenSaverExcludedWindows 把当前屏保窗口 ID 串行按序同步给本机常驻进程，确认后才去重，避免异步倒序或丢失。
func (a *app) syncScreenSaverExcludedWindows() {
	a.pushScreenSaverExcludedWindowsAck(false, 0, "")
}

func (a *app) forceSyncScreenSaverExcludedWindows() {
	a.pushScreenSaverExcludedWindowsAck(true, 0, "")
}

func (a *app) forceSyncScreenSaverExcludedWindowsAck(ackSeq uint64) {
	a.pushScreenSaverExcludedWindowsAck(true, ackSeq, "")
}

func (a *app) forceSyncScreenSaverExcludedWindowsAckReason(ackSeq uint64, ackReason string) {
	a.pushScreenSaverExcludedWindowsAck(true, ackSeq, ackReason)
}

func (a *app) pushScreenSaverExcludedWindowsAck(force bool, ackSeq uint64, ackReason string) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	ids := owner.collectScreenSaverWindowIDs()
	s.excludeMu.Lock()
	changed := !slices.Equal(s.excludeWins, ids)
	if changed {
		s.excludeWins = slices.Clone(ids)
	}
	if ackSeq > s.excludeDeskSeq {
		s.excludeDeskSeq = ackSeq
		s.excludeAckReason = ackReason
	} else if ackSeq == s.excludeDeskSeq && ackReason != "" {
		s.excludeAckReason = ackReason
	}
	if changed || force || ackSeq > 0 || s.excludeAcked != s.excludeVer {
		s.excludeVer++
	} else {
		s.excludeMu.Unlock()
		return
	}
	if s.syncExcludeAckFn != nil {
		ver := s.excludeVer
		snap := slices.Clone(s.excludeWins)
		seq := s.excludeDeskSeq
		reason := s.excludeAckReason
		s.excludeMu.Unlock()
		if err := s.syncExcludeAckFn(snap, seq, reason); err == nil {
			s.excludeMu.Lock()
			if s.excludeAcked < ver {
				s.excludeAcked = ver
			}
			s.excludeMu.Unlock()
		}
		return
	}
	if s.syncExcludeFn != nil {
		ver := s.excludeVer
		snap := slices.Clone(s.excludeWins)
		s.excludeMu.Unlock()
		if err := s.syncExcludeFn(snap); err == nil {
			s.excludeMu.Lock()
			if s.excludeAcked < ver {
				s.excludeAcked = ver
			}
			s.excludeMu.Unlock()
		}
		return
	}
	if owner.c == nil || s.excludeSending {
		s.excludeMu.Unlock()
		return
	}
	s.excludeSending = true
	s.excludeMu.Unlock()
	go owner.drainScreenSaverExcludedWindows()
}

func (a *app) drainScreenSaverExcludedWindows() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	for {
		s.excludeMu.Lock()
		if s.excludeAcked == s.excludeVer {
			s.excludeSending = false
			s.excludeMu.Unlock()
			return
		}
		ver := s.excludeVer
		snap := slices.Clone(s.excludeWins)
		ackSeq := s.excludeDeskSeq
		ackReason := s.excludeAckReason
		s.excludeMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), screenSaverLocalProbeTimeout)
		err := owner.c.Call(ctx, "desk.excludeWindows", struct {
			Windows   []uint32 `json:"windows"`
			AckSeq    uint64   `json:"ackSeq,omitempty"`
			AckReason string   `json:"ackReason,omitempty"`
		}{Windows: snap, AckSeq: ackSeq, AckReason: ackReason}, nil)
		cancel()

		s.excludeMu.Lock()
		if err == nil {
			if s.excludeAcked < ver {
				s.excludeAcked = ver
			}
			if s.excludeAcked == s.excludeVer {
				s.excludeSending = false
				s.excludeMu.Unlock()
				return
			}
			s.excludeMu.Unlock()
			continue
		}
		// 失败时结束本次发送，保留未确认版本供下次状态刷新或常驻进程重连后重报。
		s.excludeSending = false
		s.excludeMu.Unlock()
		return
	}
}

func (a *app) probeLocalScreenSaverDeskViewer() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.deskProbeBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.deskProbeBusy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), screenSaverLocalProbeTimeout)
		defer cancel()
		snap, ok := owner.probeLocalDaemonStatus(ctx)
		owner.ssPostMain(func() {
			if !ok {
				// 探测不到本机常驻进程时安全退出穿透态，恢复实体屏遮罩拦截。
				owner.onScreenSaverDaemonLost()
				return
			}
			if snap.Pid != 0 {
				owner.onLocalDaemonPid(snap.Pid)
			}
			owner.syncScreenSaverDeskViewerFromPoll(snap.DeskViewer, snap.DeskSeq)
		})
	}()
}

func (s *screenSaverState) resetDotClock() {
	s.dotCacheText = ""
	s.dotCacheLit = nil
	s.dotPrevLight = nil
	s.dotMorphStart = time.Time{}
}

func (s *screenSaverState) resetPwdDraft(editing bool) {
	s.pwdEditing, s.pwdFocusReveal, s.pwdDraft, s.pwdConfirm, s.pwdErr = editing, false, "", "", ""
}

func (a *app) screenSaverCanAutoStart() bool {
	owner := a.windowOwner()
	s := &owner.screenSaver
	return owner.ssIsDarwin() && owner.screenSaverHasPassword() && !s.active && !s.systemLocked && !s.deskLocked && !s.systemSuspended && !owner.isRecordingKey() && !owner.ssHasModal()
}

// checkScreenSaverIdle 按本机空闲时长和自动策略决定是否自动开启屏保。
func (a *app) checkScreenSaverIdle() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !owner.screenSaverCanAutoStart() {
		return
	}
	auto := owner.screenSaverAuto()
	if auto == screenSaverAutoOff {
		return
	}
	now := owner.ssNow()
	if s.resetAt.IsZero() {
		s.resetAt = now
		return
	}
	sinceReset := max(now.Sub(s.resetAt), 0)
	if min(owner.ssIdleTime(), sinceReset) < time.Duration(owner.screenSaverIdleMinutes())*time.Minute {
		return
	}

	// 正在查看远端主机时，owner.daemon 未每秒刷新：达阈值后异步核实本机最新的 DeskViewer 与 Awake 状态。
	if owner.ssShowingRemote() {
		owner.verifyLocalAndStartScreenSaver(auto)
		return
	}
	if s.deskViewer != "" || (!s.deskSubConnected && owner.daemon.DeskViewer != "") {
		return
	}
	if auto == screenSaverAutoDisplay && owner.localAwakeMode() != "display" {
		return
	}
	owner.startScreenSaver()
}

func (a *app) verifyLocalAndStartScreenSaver(auto string) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.idleProbeBusy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.idleProbeBusy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), screenSaverLocalProbeTimeout)
		defer cancel()
		snap, ok := owner.probeLocalDaemonStatus(ctx)
		owner.ssPostMain(func() {
			if !owner.screenSaverCanAutoStart() || owner.screenSaverAuto() != auto {
				return
			}
			sinceReset := max(owner.ssNow().Sub(s.resetAt), 0)
			if min(owner.ssIdleTime(), sinceReset) < time.Duration(owner.screenSaverIdleMinutes())*time.Minute {
				return
			}
			if ok {
				if s.deskViewer != "" || snap.DeskViewer != "" {
					return
				}
				if auto == screenSaverAutoDisplay {
					mode := snap.AwakeMode
					if !snap.HasAwake {
						mode = owner.localAwakeMode()
					}
					if mode != "display" {
						return
					}
				}
			} else if owner.daemon.DeskViewer != "" || (auto == screenSaverAutoDisplay && owner.localAwakeMode() != "display") {
				// 连不上本机常驻进程时，退回本地记录，仅在未记录手机观看且满足档位时开启。
				return
			}
			owner.startScreenSaver()
		})
	}()
}

func (a *app) probeLocalDaemonStatus(ctx context.Context) (localDaemonSnapshot, bool) {
	owner := a.windowOwner()
	if owner.screenSaver.probeLocalStatusFn != nil {
		return owner.screenSaver.probeLocalStatusFn(ctx)
	}
	if owner.c == nil {
		return localDaemonSnapshot{}, false
	}
	var st struct {
		Pid        int          `json:"pid"`
		DeskViewer string       `json:"deskViewer"`
		DeskSeq    uint64       `json:"deskSeq"`
		Awake      *awakeStatus `json:"awake"`
	}
	if err := owner.c.Call(ctx, "daemon.status", nil, &st); err != nil {
		return localDaemonSnapshot{}, false
	}
	snap := localDaemonSnapshot{Pid: st.Pid, DeskViewer: st.DeskViewer, DeskSeq: st.DeskSeq}
	if st.Awake != nil {
		snap.AwakeMode = st.Awake.Mode
		snap.HasAwake = true
	}
	return snap, true
}

// localAwakeMode 读取本机防休眠档位：切到远端主机期间 owner.daemon.Awake 可能未刷新，兜底读本机 awake.json。
func (a *app) localAwakeMode() string {
	owner := a.windowOwner()
	if !owner.ssShowingRemote() && owner.daemon.Awake != nil && owner.daemon.Awake.Mode != "" {
		return owner.daemon.Awake.Mode
	}
	if owner.home != "" {
		var saved struct {
			Mode string `json:"mode"`
		}
		if b, err := os.ReadFile(filepath.Join(owner.home, "awake.json")); err == nil && json.Unmarshal(b, &saved) == nil && saved.Mode != "" {
			return saved.Mode
		}
	}
	if owner.daemon.Awake != nil {
		return owner.daemon.Awake.Mode
	}
	return ""
}

// bindScreenSaverPanelKeys 在屏保浮窗内独立绑定屏保快捷键与 Esc 收起密码框，不受主窗口快捷键录制态影响。
func (a *app) bindScreenSaverPanelKeys() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	keys := owner.keysFor("screenSaver")
	for _, kc := range keys {
		if kc.thenKey != 0 {
			continue
		}
		ui.Shortcut(kc.mods, kc.key, func() {
			if !s.active {
				return
			}
			owner.handleScreenSaverHotkey()
		})
	}
	ui.Shortcut(0, ui.KeyEscape, func() {
		owner.dismissScreenSaverWake()
	})
}

func (a *app) submitScreenSaverPassword(m locales.Messages) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	salt, hash := s.salt, s.hash
	if salt == "" || hash == "" {
		salt, hash = owner.state.ScreenSaverPasswordSalt, owner.state.ScreenSaverPasswordHash
	}
	if verifyScreenSaverPassword(s.input, salt, hash) {
		owner.stopScreenSaver()
		return
	}
	s.input = ""
	s.inputErr = m.ScreenSaverPasswordWrong()
	s.focusInput = true
	s.wakeUntil = owner.ssNow().Add(screenSaverWakePassword)
	owner.invalidateWin(s.panel)
}

// dotClockGlyphs 定义 5×7 点阵字形（Dots Engine 风格方形 LED 矩阵），支持 24h 与 12h 钟点显示。
var dotClockGlyphs = map[rune][]string{
	'0': {".###.", "#...#", "#...#", "#...#", "#...#", "#...#", ".###."},
	'1': {"..#..", ".##..", "..#..", "..#..", "..#..", "..#..", ".###."},
	'2': {".###.", "#...#", "....#", "..##.", ".#...", "#....", "#####"},
	'3': {".###.", "#...#", "....#", "..##.", "....#", "#...#", ".###."},
	'4': {"...#.", "..##.", ".#.#.", "#..#.", "#####", "...#.", "...#."},
	'5': {"#####", "#....", "####.", "....#", "....#", "#...#", ".###."},
	'6': {".###.", "#...#", "#....", "####.", "#...#", "#...#", ".###."},
	'7': {"#####", "....#", "...#.", "..#..", ".#...", ".#...", ".#..."},
	'8': {".###.", "#...#", "#...#", ".###.", "#...#", "#...#", ".###."},
	'9': {".###.", "#...#", "#...#", ".####", "....#", "#...#", ".###."},
	':': {".", ".", "#", ".", "#", ".", "."},
	'A': {".###.", "#...#", "#...#", "#####", "#...#", "#...#", "#...#"},
	'P': {"####.", "#...#", "#...#", "####.", "#....", "#....", "#...."},
	'M': {"#...#", "##.##", "#.#.#", "#...#", "#...#", "#...#", "#...#"},
	' ': {"..", "..", "..", "..", "..", "..", ".."},
}

// splitDotClockText 把本地化钟点文本拆为纯数字冒号串与时段文本（如中文「上午」「下午」、英文「AM」「PM」），
// 既保留 12 小时制完整语义，又保证点阵始终按固定 8 字符宽渲染、跨整点不缩放不抖动。
func splitDotClockText(text string) (digits, period string) {
	var d, p strings.Builder
	for _, r := range text {
		if (r >= '0' && r <= '9') || r == ':' {
			d.WriteRune(r)
		} else if r != ' ' && r != '\u00a0' && r != '\u202f' {
			p.WriteRune(r)
		}
	}
	return d.String(), strings.TrimSpace(p.String())
}

// buildDotClockMatrix 把纯数字冒号钟点展开为固定 41×9（对应 HH:MM:SS + 1 圈暗底边框）的布尔点阵（行优先）。
// 12 小时制 1 位数小时（如 9:59:59）在固定 41 列矩阵中居中排布，跳到 10:00:00 时外框与点距零变化。
func buildDotClockMatrix(text string) (cols, rows int, lit []bool) {
	const (
		glyphRows = 7
		pad       = 1
		gap       = 1
		// 固定 6 个 5 列数字 + 2 个 1 列冒号 + 7 个 1 列间隙 + 左右各 1 列边框 = 41 列
		fixedCols = 41
	)
	digits, _ := splitDotClockText(text)
	var glyphs [][]string
	for _, r := range digits {
		if g, ok := dotClockGlyphs[r]; ok {
			glyphs = append(glyphs, g)
		}
	}
	if len(glyphs) == 0 {
		return 0, 0, nil
	}
	contentCols := 0
	for i, g := range glyphs {
		if i > 0 {
			contentCols += gap
		}
		contentCols += len(g[0])
	}
	cols = max(fixedCols, contentCols+pad*2)
	rows = glyphRows + pad*2
	lit = make([]bool, cols*rows)
	x := (cols - contentCols) / 2
	for i, g := range glyphs {
		if i > 0 {
			x += gap
		}
		for row, line := range g {
			for col := 0; col < len(line); col++ {
				if line[col] == '#' {
					lit[(pad+row)*cols+(x+col)] = true
				}
			}
		}
		x += len(g[0])
	}
	return cols, rows, lit
}

func easeInOutCubic(t float32) float32 {
	t = max(0, min(t, 1))
	if t < 0.5 {
		return 4 * t * t * t
	}
	u := -2*t + 2
	return 1 - u*u*u/2
}

// dotClockMorphProgress 计算点阵时钟秒变化过渡的缓动进度及是否仍在动画期。
func dotClockMorphProgress(start, now time.Time, reduceMotion bool) (float32, bool) {
	if reduceMotion || start.IsZero() {
		return 1, false
	}
	elapsed := now.Sub(start)
	if elapsed <= 0 {
		return 0, true
	}
	if elapsed >= dotClockMorphDuration {
		return 1, false
	}
	return easeInOutCubic(float32(elapsed) / float32(dotClockMorphDuration)), true
}

func dotClockCellLight(prev []float32, lit []bool, idx int, p float32) float32 {
	target := float32(0)
	if lit[idx] {
		target = 1
	}
	if p >= 1 || len(prev) != len(lit) {
		return target
	}
	from := prev[idx]
	return from + (target-from)*p
}

// syncDotClockCache 根据当前钟点文本更新点阵矩阵与秒切换过渡基准。
func (s *screenSaverState) syncDotClockCache(timeText string, now time.Time, still bool) {
	if s.dotCacheText == timeText && len(s.dotCacheLit) > 0 {
		return
	}
	newCols, newRows, newLit := buildDotClockMatrix(timeText)
	if !still && s.dotCacheText != "" && s.dotCacheCols == newCols && s.dotCacheRows == newRows && len(s.dotCacheLit) == len(newLit) {
		prevP, _ := dotClockMorphProgress(s.dotMorphStart, now, false)
		prev := make([]float32, len(newLit))
		for i := range newLit {
			prev[i] = dotClockCellLight(s.dotPrevLight, s.dotCacheLit, i, prevP)
		}
		s.dotPrevLight = prev
		s.dotMorphStart = now
	} else {
		s.dotPrevLight = nil
		s.dotMorphStart = time.Time{}
	}
	s.dotCacheCols, s.dotCacheRows, s.dotCacheLit = newCols, newRows, newLit
	s.dotCacheText = timeText
}

// paintDotClock 绘制 Dots Engine 风格点阵时钟：外圈暗底网格 + 柔和微光方形点阵，
// 尺寸固定防抖动，Draw 内直接由 p.RepaintAfter / p.RepaintNext 驱动秒切换 280ms 缓动与整秒推进。
func (a *app) paintDotClock(m locales.Messages) {
	c := ui.Current()
	owner := a.windowOwner()
	s := &owner.screenSaver
	still := reduceMotion(c)
	initNow := owner.ssNow()
	initText := m.AppTimeSeconds(initNow)
	s.syncDotClockCache(initText, initNow, still)
	cols, rows := s.dotCacheCols, s.dotCacheRows
	if cols == 0 || rows == 0 {
		return
	}
	_, initPeriod := splitDotClockText(initText)
	periodSig := ui.NewSignal(initPeriod)
	labelSig := ui.NewSignal(initText)

	pitch := screenSaverDotPitch()
	dot := screenSaverDotSize()
	radius := screenSaverDotRadius()
	glowBlur := screenSaverDotGlowBlur()
	maxW := screenSaverPanelWidth() - 40
	rawW := float32(cols-1)*pitch + dot
	if rawW > maxW && rawW > 0 {
		scale := maxW / rawW
		pitch *= scale
		dot *= scale
		radius *= scale
		glowBlur *= scale
	}
	w := float32(cols-1)*pitch + dot
	h := float32(rows-1)*pitch + dot

	// 按整秒调度时段文本与整分钟防烧屏微移，避免在 Draw 中写信号。
	syncLabels := func(text string) {
		_, per := splitDotClockText(text)
		if periodSig.Peek() != per {
			periodSig.Set(per)
		}
		if labelSig.Peek() != text {
			labelSig.Set(text)
		}
	}
	var cancelTick func()
	var tickSec func()
	tickSec = func() {
		if !s.active || s.style != screenSaverStyleClock {
			return
		}
		now := owner.ssNow()
		syncLabels(m.AppTimeSeconds(now))
		curMin := now.Unix() / 60
		if s.lastClockMinute != 0 && curMin != s.lastClockMinute {
			s.lastClockMinute = curMin
			if !now.Before(s.wakeUntil) {
				owner.advanceScreenSaverClock()
			}
		} else if s.lastClockMinute == 0 {
			s.lastClockMinute = curMin
		}
		nextSec := now.Truncate(time.Second).Add(time.Second)
		cancelTick = afterUI(max(nextSec.Sub(now), 50*time.Millisecond), tickSec)
	}
	nextSec := initNow.Truncate(time.Second).Add(time.Second)
	cancelTick = afterUI(max(nextSec.Sub(initNow), 50*time.Millisecond), tickSec)
	ui.Watch(func() string {
		owner.sigs.track()
		return m.AppTimeSeconds(owner.ssNow())
	}, func(text, _ string) { syncLabels(text) })
	ui.OnCleanup(func() {
		if cancelTick != nil {
			cancelTick()
		}
	})

	ui.Column().Key("ss-clock-wrap").Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(4)).Children(func() {
		ui.Show(func() bool { return periodSig.Get() != "" }, func() {
			ui.Text(periodSig).Key("ss-clock-period").
				Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(screenSaverHintFg), mygostyle.SingleLine(true))
		})
		ui.Box().Key("ss-clock").
			Style(mygostyle.Width(w), mygostyle.Height(h), mygostyle.NoShrink(true)).
			Label(labelSig).
			Draw(func(p *ui.Painter, r ui.Rect) {
				drawStill := p.Preferences().ReduceMotion
				frameNow := p.Now()
				if s.nowFn != nil {
					frameNow = s.nowFn()
				}
				timeText := m.AppTimeSeconds(frameNow)
				s.syncDotClockCache(timeText, frameNow, drawStill)
				cCols, cRows, lit := s.dotCacheCols, s.dotCacheRows, s.dotCacheLit
				if cCols == 0 || cRows == 0 {
					return
				}
				prog, animating := dotClockMorphProgress(s.dotMorphStart, frameNow, drawStill)
				if animating {
					rem := dotClockMorphDuration - max(frameNow.Sub(s.dotMorphStart), 0)
					if rem <= dotClockMorphFrame {
						p.RepaintNext()
					} else {
						p.RepaintAfter(dotClockMorphFrame)
					}
				} else {
					next := frameNow.Truncate(time.Second).Add(time.Second)
					p.RepaintAfter(max(next.Sub(frameNow), 50*time.Millisecond))
				}
				for row := range cRows {
					y := r.Y + float32(row)*pitch
					for col := range cCols {
						cell := ui.Rect{
							X: r.X + float32(col)*pitch,
							Y: y,
							W: dot,
							H: dot,
						}
						light := dotClockCellLight(s.dotPrevLight, lit, row*cCols+col, prog)
						paintScreenSaverDot(p, cell, radius, glowBlur, light)
					}
				}
			})
	})
}

// buildScreenSaverPanel 绘制全局唯一的屏保交互浮窗：锁定深色主题、纯黑底、点阵时钟与固定槽位防抖动交互区。
func (a *app) buildScreenSaverPanel() {
	c := ui.Current()
	owner := a.windowOwner()
	s := &owner.screenSaver
	c.SetTheme(posseTheme(true))
	m := L()

	root := ui.Column().Key("screensaver-panel").
		Focusable().TabStop(false).FocusRing(false).
		Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.Background(black), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Gap(screenSaverSlotGap()), mygostyle.Padding(20))

	if !s.active {
		return
	}

	ui.DynamicOn(func() int {
		owner.sigs.track()
		return owner.keysVer
	}, func(int) {
		owner.bindScreenSaverPanelKeys()
	})
	root.OnClick(func() {
		owner.wakeScreenSaver(true)
	})
	root.OnPointerMove(func(_, _ float32) {
		if !s.passthrough && !owner.ssNow().Before(s.wakeUntil) {
			owner.wakeScreenSaver(false)
		}
	})
	root.OnKey(func(k ui.KeyEvent) bool {
		if !s.passthrough && !owner.ssNow().Before(s.wakeUntil) && k.Key != ui.KeyEscape {
			owner.wakeScreenSaver(true)
			return true
		}
		return false
	})

	// 跟踪唤醒超时与静默收尾：唤醒结束时清理密码输入、隐藏光标或在穿透态下交还穿透。
	var cancelWake func()
	checkWake := func() bool {
		if cancelWake != nil {
			cancelWake()
			cancelWake = nil
		}
		now := owner.ssNow()
		if now.Before(s.wakeUntil) {
			cancelWake = afterUI(s.wakeUntil.Sub(now), owner.markDirty)
			return true
		}
		if s.input != "" || s.inputErr != "" {
			s.input = ""
			s.inputErr = ""
		}
		if s.passthrough {
			if s.localUnlocking {
				owner.ssPostMain(owner.expireScreenSaverLocalUnlock)
			}
		} else {
			owner.ssSetCursorHidden(true)
		}
		return false
	}
	ui.OnCleanup(func() {
		if cancelWake != nil {
			cancelWake()
		}
	})
	checkWake()

	// 固定上下双槽高度，确保唤醒、切换焦点、输入密码与报错时时钟及输入框像素坐标全程不抖动。
	root.Children(func() {
		ui.Column().Key("ss-top-slot").
			Style(mygostyle.Height(screenSaverTopSlotHeight()), mygostyle.NoShrink(true), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.End)).
			Children(func() {
				if s.style == screenSaverStyleClock {
					owner.paintDotClock(m)
					return
				}
				ui.Show(func() bool {
					owner.sigs.track()
					return checkWake()
				}, func() {
					ui.Icon(iconLock).Key("ss-lock-icon").Style(mygostyle.FontSize(screenSaverLockIcon()), mygostyle.TextColor(screenSaverHintFg), mygostyle.Margin(0, 0, 8, 0))
				})
			})

		ui.Column().Key("ss-action-slot").
			Style(mygostyle.Height(screenSaverActionSlotHeight()), mygostyle.NoShrink(true), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Start)).
			Children(func() {
				const (
					slotHidden = iota
					slotNeedFocus
					slotPassword
				)
				ui.DynamicOn(func() int {
					owner.sigs.track()
					if !s.active || !checkWake() {
						return slotHidden
					}
					if !s.panelFocused || !owner.ssAppActive() {
						return slotNeedFocus
					}
					return slotPassword
				}, func(mode int) {
					switch mode {
					case slotHidden:
						if !s.passthrough {
							root.Focus()
						}

					case slotNeedFocus:
						ui.Row().Key("ss-focus-box").
							Style(mygostyle.Height(screenSaverPillHeight()), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).
							Children(func() {
								hint := m.ScreenSaverUnlockClickOnlyHint()
								if keys := owner.keyText("screenSaver"); keys != "" {
									hint = m.ScreenSaverUnlockClickHint(keys)
								}
								smallText(hint, screenSaverHintFg, mygostyle.SingleLine(true)).Key("ss-focus-hint")
							})

					case slotPassword:
						// 无外层套框的单层胶囊密码槽（对标 macOS 锁屏），右下内置圆形提交箭头按钮，底部预留固定行高错误位避免抖动。
						inputSig := ui.NewSignal(s.input)
						focusedSig := ui.NewSignal(false)
						ui.Watch(func() string {
							owner.sigs.track()
							return s.input
						}, func(v, _ string) {
							if inputSig.Peek() != v {
								inputSig.Set(v)
							}
						})
						ui.Column().Key("ss-password-area").Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
							pillH := screenSaverPillHeight()
							pill := ui.Row().Key("ss-password-pill").
								Style(
									mygostyle.Width(screenSaverInputWidth()),
									mygostyle.Height(pillH),
									mygostyle.Padding(0, 6, 0, 16),
									mygostyle.Gap(6),
									mygostyle.Radius(full(pillH)),
									mygostyle.Background(screenSaverPillBg),
									mygostyle.Align(mygostyle.Center),
									mygostyle.BorderWidth(hairline),
									mygostyle.BorderColor(func() mygostyle.Color {
										owner.sigs.track()
										switch {
										case s.inputErr != "":
											return screenSaverErrBorder
										case focusedSig.Get():
											return screenSaverPillFocusBorder
										default:
											return screenSaverPillBorder
										}
									}),
								)
							pill.Children(func() {
								in := ui.TextInputBase(inputSig).
									Placeholder(m.ScreenSaverPasswordPlaceholder()).
									Password(true)
								in.Element.Key("ss-password-input").
									Label(m.ScreenSaverPasswordPlaceholder()).
									Style(mygostyle.FontSize(fsBody), mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0))
								in.OnFocus(func(f bool) {
									focusedSig.Set(f)
								})
								if s.focusInput {
									in.AutoFocus()
									s.focusInput = false
								}
								ui.Watch(func() bool {
									owner.sigs.track()
									return s.focusInput
								}, func(want, _ bool) {
									if want {
										in.Focus()
										s.focusInput = false
									}
								})
								in.OnChange(func() {
									s.input = inputSig.Peek()
									s.inputErr = ""
									s.wakeUntil = owner.ssNow().Add(screenSaverWakePassword)
									owner.markDirty()
								})
								in.OnSubmit(func() {
									s.input = inputSig.Peek()
									owner.submitScreenSaverPassword(m)
								})

								// 右侧提交按钮：空输入时为透明底弱箭头，有输入时亮起为柔和银白圆钮。
								box := screenSaverSubmitBox()
								sub := ui.ButtonBase().Key("ss-password-submit").
									Style(
										mygostyle.Width(box),
										mygostyle.Height(box),
										mygostyle.NoShrink(true),
										mygostyle.Radius(full(box)),
										mygostyle.Align(mygostyle.Center),
										mygostyle.Justify(mygostyle.Center),
										mygostyle.Dynamic(func() mygostyle.Attr {
											if inputSig.Get() != "" {
												return mygostyle.Of(
													mygostyle.Background(screenSaverSubmitReadyBg),
													mygostyle.Hover(mygostyle.Background(screenSaverSubmitHoverBg)),
												)
											}
											return mygostyle.Background(mygostyle.Transparent)
										}),
									).
									Label(m.ScreenSaverUnlockAction())
								sub.Children(func() {
									ui.Icon(iconArrowRight).Style(
										mygostyle.FontSize(fsSmall),
										mygostyle.TextColor(func() mygostyle.Color {
											if inputSig.Get() != "" {
												return black
											}
											return screenSaverHintFg
										}),
									)
								})
								sub.OnClick(func() {
									if inputSig.Peek() != "" {
										s.input = inputSig.Peek()
										owner.submitScreenSaverPassword(m)
									}
								})
							})

							ui.Row().Key("ss-password-status").Style(mygostyle.Height(screenSaverHintHeight()), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).Children(func() {
								ui.Show(func() bool {
									owner.sigs.track()
									return s.inputErr != ""
								}, func() {
									ui.Text(func() string {
										owner.sigs.track()
										return s.inputErr
									}).Key("ss-password-err").
										Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(screenSaverErrFg), mygostyle.SingleLine(true))
								})
							})
						})
					}
				})
			})
	})
}

func screenSaverAutoNote(m locales.Messages, mode string) string {
	switch mode {
	case screenSaverAutoDisplay:
		return m.ScreenSaverAutoDisplayNote()
	case screenSaverAutoAlways:
		return ""
	default:
		return m.ScreenSaverAutoOffNote()
	}
}

// screenSaverControls 渲染隐私屏保分组配置行（远程控制联动 / 空闲自动开启与画面 / 本机操作），供设置窗口与测试共用。
func (a *app) screenSaverControls() {
	owner := a.windowOwner()
	s := &owner.screenSaver

	owner.reactive(func() {
		m := L()
		// 第一组：远程控制联动
		remoteShield := owner.screenSaverRemoteUnlock()
		owner.settingsSwitchRow("ss-remote-unlock", m.ScreenSaverRemoteUnlock(), m.ScreenSaverRemoteUnlockNote(), remoteShield, func(on bool) {
			owner.state.ScreenSaverRemoteUnlockOff = !on
			owner.saveState()
		})
		if remoteShield {
			settingsDivider()
			owner.settingsSwitchRow("ss-relock-disconnect", m.ScreenSaverRelockOnDisconnect(), "", owner.state.ScreenSaverRelockOnDisconnect, func(on bool) {
				owner.state.ScreenSaverRelockOnDisconnect = on
				owner.saveState()
			})
		}

		// 第二组：空闲自动开启与画面
		settingsDivider()
		autoModes := []string{screenSaverAutoOff, screenSaverAutoDisplay, screenSaverAutoAlways}
		curAuto := owner.screenSaverAuto()
		settingsFormRow(m.ScreenSaverAuto(), screenSaverAutoNote(m, curAuto), func() {
			sel := max(slices.Index(autoModes, curAuto), 0)
			segmented(&sel, m.ScreenSaverAuto(), m.ScreenSaverAutoOff(), m.ScreenSaverAutoDisplay(), m.ScreenSaverAutoAlways()).Key("ss-auto").OnChange(func() {
				owner.state.ScreenSaverAuto = autoModes[sel]
				owner.syncScreenSaverAutoFlag()
				owner.resetScreenSaverIdle()
				owner.saveState()
				owner.markDirty()
			})
		})

		if curAuto != screenSaverAutoOff {
			settingsDivider()
			settingsFormRow(m.ScreenSaverIdle(), "", func() {
				sel := max(slices.Index(screenSaverIdleOptions, owner.screenSaverIdleMinutes()), 0)
				labels := make([]string, len(screenSaverIdleOptions))
				for i, mins := range screenSaverIdleOptions {
					labels[i] = m.ScreenSaverIdleMinutes(mins)
				}
				segmented(&sel, m.ScreenSaverIdle(), labels...).Key("ss-idle").OnChange(func() {
					owner.state.ScreenSaverIdleMinutes = screenSaverIdleOptions[sel]
					owner.resetScreenSaverIdle()
					owner.saveState()
					owner.markDirty()
				})
			})
		}

		settingsDivider()
		settingsFormRow(m.ScreenSaverStyle(), "", func() {
			sel := 0
			if owner.screenSaverStyle() == screenSaverStyleClock {
				sel = 1
			}
			segmented(&sel, m.ScreenSaverStyle(), m.ScreenSaverStyleBlack(), m.ScreenSaverStyleClock()).Key("ss-style").OnChange(func() {
				if sel == 1 {
					owner.state.ScreenSaverStyle = screenSaverStyleClock
				} else {
					owner.state.ScreenSaverStyle = screenSaverStyleBlack
				}
				owner.saveState()
				owner.markDirty()
			})
		})

		// 第三组：本机解锁密码（隐私屏保统一使用独立密码解锁，手机端始终免密穿透）
		settingsDivider()
		hasPwd := owner.screenSaverHasPassword()
		pwdNote := m.ScreenSaverPasswordRequiredNote()
		if hasPwd {
			pwdNote = m.ScreenSaverUnlockNote()
		}
		settingsFormRow(m.ScreenSaverUnlockPassword(), pwdNote, func() {
			ui.Row().Key("ss-pwd-actions").Style(mygostyle.Gap(8), mygostyle.Align(mygostyle.Center)).Children(func() {
				if !hasPwd {
					pressable(textButton(m.ScreenSaverPasswordSet())).Key("ss-pwd-set").OnClick(func() {
						s.resetPwdDraft(true)
						owner.markDirty()
					})
					return
				}
				pressable(textButton(m.ScreenSaverPasswordChange())).Key("ss-pwd-change").OnClick(func() {
					s.resetPwdDraft(true)
					owner.markDirty()
				})
				pressable(textButton(m.ScreenSaverPasswordClear())).Key("ss-pwd-clear").OnClick(func() {
					owner.state.ScreenSaverPasswordSalt = ""
					owner.state.ScreenSaverPasswordHash = ""
					owner.state.ScreenSaverUnlock = ""
					s.resetPwdDraft(false)
					owner.saveState()
					owner.markDirty()
				})
			})
		})
	})

	ui.Show(func() bool {
		owner.sigs.track()
		return s.pwdEditing
	}, func() {
		ui.Column().Style(mygostyle.Padding(0, cardPad, 12, cardPad)).Children(func() {
			owner.screenSaverPasswordForm()
		})
	})

	owner.reactive(func() {
		m := L()
		settingsDivider()
		keys := owner.keyText("screenSaver")
		var note string
		noteColor := mygostyle.Palette.TextMuted
		switch {
		case keys == "":
			note = m.ScreenSaverShortcutUnset()
		case s.hotkeyConflict:
			note = m.ScreenSaverShortcutConflict(s.conflictKeys)
			noteColor = mygostyle.Palette.Danger
		default:
			note = m.ScreenSaverShortcutPasswordHint(keys)
		}
		ui.Row().Key("ss-keys-row").Style(mygostyle.MinHeight(settingsRowMinHeight()), mygostyle.Padding(8, cardPad), mygostyle.Gap(12), mygostyle.Align(mygostyle.Center)).Children(func() {
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
				bodyText(m.ScreenSaverShortcutLabel())
				smallText(note, noteColor, mygostyle.LineHeight(1.45))
			})
			pressable(textButton(m.ScreenSaverShortcutEdit())).Key("ss-keys-edit").OnClick(func() {
				owner.keyQuery = m.KeysScreenSaverLabel()
				owner.navigateSettings(settingsRouteKeys)
				owner.markDirty()
			})
		})
	})
}

func (a *app) screenSaverPasswordForm() {
	_, p := curPalette()
	owner := a.windowOwner()
	s := &owner.screenSaver
	m := L()

	submit := func() {
		if s.pwdDraft == "" {
			s.pwdErr = m.ScreenSaverPasswordEmpty()
			owner.markDirty()
			return
		}
		if s.pwdDraft != s.pwdConfirm {
			s.pwdErr = m.ScreenSaverPasswordMismatch()
			owner.markDirty()
			return
		}
		salt, hash, err := hashScreenSaverPassword(s.pwdDraft)
		if err != nil {
			s.pwdErr = m.ScreenSaverPasswordHashFailed()
			owner.markDirty()
			return
		}
		owner.state.ScreenSaverPasswordSalt = salt
		owner.state.ScreenSaverPasswordHash = hash
		owner.state.ScreenSaverUnlock = "password"
		s.resetPwdDraft(false)
		owner.saveState()
		owner.markDirty()
	}

	reveal := s.pwdFocusReveal
	if reveal {
		s.pwdFocusReveal = false
	}
	pwdField := func(key string, ptr *string, placeholder string, autoFocus bool) {
		ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1)).Children(func() {
			in := fieldInput(ptr, placeholder).Password(true)
			in.Element.Key(key)
			if autoFocus {
				in.AutoFocus()
			}
			in.OnChange(func() {
				if s.pwdErr != "" {
					s.pwdErr = ""
					owner.markDirty()
				}
			})
			in.OnSubmit(submit)
		})
	}
	form := ui.Column().Key("ss-pwd-form").Style(mygostyle.Gap(8), mygostyle.Padding(12), mygostyle.Radius(rControl), mygostyle.Background(p.wash))
	if reveal {
		form.ScrollIntoView(ui.ScrollIntoViewOptions{})
	}
	form.Children(func() {
		ui.Row().Key("ss-pwd-inputs").Style(mygostyle.Gap(8)).Children(func() {
			pwdField("ss-pwd-new", &s.pwdDraft, m.ScreenSaverPasswordNew(), reveal)
			pwdField("ss-pwd-confirm", &s.pwdConfirm, m.ScreenSaverPasswordConfirm(), false)
		})
		ui.Show(func() bool {
			owner.sigs.track()
			return s.pwdErr != ""
		}, func() {
			ui.Text(func() string {
				owner.sigs.track()
				return s.pwdErr
			}).Key("ss-pwd-err").Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(mygostyle.Palette.Danger))
		})
		ui.Row().Key("ss-pwd-btns").Style(mygostyle.Gap(8), mygostyle.Justify(mygostyle.End)).Children(func() {
			pressable(textButton(m.CommonCancel())).Key("ss-pwd-cancel").OnClick(func() {
				s.resetPwdDraft(false)
				owner.markDirty()
			})
			pressable(accentButton(m.CommonSave())).Key("ss-pwd-save").OnClick(submit)
		})
	})
}
