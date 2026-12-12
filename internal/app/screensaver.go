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

	screenSaverUnlockShortcut = "shortcut"
	screenSaverUnlockPassword = "password"

	screenSaverDefaultIdleMinutes        = 5
	screenSaverDebounce                  = 300 * time.Millisecond
	screenSaverWakeHint                  = 4 * time.Second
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
	unlock          string
	salt            string // 活动会话冻结的密码盐快照，防止穿透期间修改设置破坏当前解锁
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
	lastDaemonPid           int
	excludeMu               sync.Mutex
	excludeWins             []uint32
	excludeVer              uint64
	excludeAcked            uint64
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

	pwdEditing   bool
	pwdSwitching bool
	pwdDraft     string
	pwdConfirm   string
	pwdErr       string

	// 测试替身，生产为 nil
	nowFn                 func() time.Time
	idleFn                func() time.Duration
	displaysFn            func() []screenSaverDisplay
	cursorFn              func() mygo.Point
	appActiveFn           func() bool
	isDarwinFn            func() bool
	hasModalFn            func() bool
	newShieldFn           func(d screenSaverDisplay, onActivity func(clicked bool)) shieldWindow
	openPanelFn           func(target screenSaverDisplay)
	closePanelFn          func()
	presentationFn        func(bool)
	hideCursorFn          func(bool)
	registerHotkeyFn      func(string, func()) error
	unregisterFn          func(string)
	focusPanelFn          func()
	postMainFn            func(func())
	probeLocalStatusFn    func(context.Context) (localDaemonSnapshot, bool)
	showingRemoteFn       func() bool
	setPanelPassthroughFn func(passthrough bool)
	syncExcludeFn         func(ids []uint32) error
	notifySuppressedFn    func(bool)
	drawWhenOccludedFn    func(bool)
	hideAuxFn             func()
	restoreAuxFn          func(inactive bool)
	syncMenuFn            func(blocking bool)
	lockSystemFn          func() bool
	systemLockedInitFn    func() bool
}

func (a *app) ssNow() time.Time {
	if a.screenSaver.nowFn != nil {
		return a.screenSaver.nowFn()
	}
	return time.Now()
}

func (a *app) ssIsDarwin() bool {
	if a.screenSaver.isDarwinFn != nil {
		return a.screenSaver.isDarwinFn()
	}
	return runtime.GOOS == "darwin"
}

func (a *app) ssIdleTime() time.Duration {
	if a.screenSaver.idleFn != nil {
		return a.screenSaver.idleFn()
	}
	return mygo.Power.IdleTime()
}

func (a *app) ssHasModal() bool {
	if a.screenSaver.hasModalFn != nil {
		return a.screenSaver.hasModalFn()
	}
	return mygo.HasModalWindow()
}

func (a *app) ssPostMain(fn func()) {
	if a.screenSaver.postMainFn != nil {
		a.screenSaver.postMainFn(fn)
		return
	}
	mygo.PostMain(fn)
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
		out = append(out, screenSaverDisplay{
			ID:          d.ID,
			Bounds:      d.Bounds,
			ScaleFactor: d.ScaleFactor,
			Primary:     d.Primary,
		})
	}
	return out
}

func (a *app) ssCursorPoint() mygo.Point {
	if a.screenSaver.cursorFn != nil {
		return a.screenSaver.cursorFn()
	}
	return mygo.Screen.CursorScreenPoint()
}

func (a *app) ssAppActive() bool {
	if a.screenSaver.appActiveFn != nil {
		return a.screenSaver.appActiveFn()
	}
	return mygo.App.IsActive()
}

func (a *app) ssSetPresentation(on bool) {
	if a.screenSaver.presentationFn != nil {
		a.screenSaver.presentationFn(on)
		return
	}
	mygo.SetScreenShieldPresentation(on)
}

func (a *app) ssSetNotifySuppressed(suppress bool) {
	if a.screenSaver.notifySuppressedFn != nil {
		a.screenSaver.notifySuppressedFn(suppress)
		return
	}
	mygo.SetScreenShieldNotifySuppressed(suppress)
}

// ssSetDrawWhenOccluded 在穿透模式下临时放开遮挡绘制，确保正式发行包被黑屏盖住时底层终端仍持续刷新。
func (a *app) ssSetDrawWhenOccluded(on bool) {
	want := on || daemon.RunningDevBundle()
	if a.screenSaver.drawWhenOccludedFn != nil {
		a.screenSaver.drawWhenOccludedFn(want)
		return
	}
	// TODO(mygo 1.0): ui.DrawWhenOccluded is not in 1.0: see docs/ui/migration.md
	ui.DrawWhenOccluded = want
	if on {
		a.windowOwner().invalidateAllWindows()
	}
}

func (a *app) ssLockSystemScreen() bool {
	if a.screenSaver.lockSystemFn != nil {
		return a.screenSaver.lockSystemFn()
	}
	return lockSystemScreen()
}

func (a *app) ssSystemScreenLocked() bool {
	if a.screenSaver.systemLockedInitFn != nil {
		return a.screenSaver.systemLockedInitFn()
	}
	return isSystemScreenLocked()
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

func (a *app) hideAuxWindowsForScreenSaver() {
	owner := a.windowOwner()
	if owner.screenSaver.hideAuxFn != nil {
		owner.screenSaver.hideAuxFn()
		return
	}
	if owner.settings.win != nil && owner.settings.win.IsVisible() && !owner.settings.win.IsMinimized() {
		owner.settings.hiddenBySS = true
		owner.settings.win.Hide()
	}
	if owner.rolesWin.win != nil && owner.rolesWin.win.IsVisible() && !owner.rolesWin.win.IsMinimized() {
		owner.rolesWin.hiddenBySS = true
		owner.rolesWin.win.Hide()
	}
	for _, slot := range slices.Clone(owner.pluginDev.detached) {
		if slot != nil && !slot.closing && slot.win != nil && slot.win.IsVisible() && !slot.win.IsMinimized() {
			slot.hiddenBySS = true
			slot.win.Hide()
		}
	}
}

func (a *app) restoreAuxWindowsForScreenSaver(inactive bool) {
	owner := a.windowOwner()
	if owner.screenSaver.restoreAuxFn != nil {
		owner.screenSaver.restoreAuxFn(inactive)
		return
	}
	show := func(w *mygo.Window) {
		if inactive {
			w.ShowInactive()
		} else {
			w.Show()
		}
	}
	if owner.settings.hiddenBySS && owner.settings.win != nil {
		owner.settings.hiddenBySS = false
		show(owner.settings.win)
	}
	if owner.rolesWin.hiddenBySS && owner.rolesWin.win != nil {
		owner.rolesWin.hiddenBySS = false
		show(owner.rolesWin.win)
	}
	for _, slot := range slices.Clone(owner.pluginDev.detached) {
		if slot != nil && !slot.closing && slot.hiddenBySS && slot.win != nil {
			slot.hiddenBySS = false
			show(slot.win)
		}
	}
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
	_, _, ok := decodeScreenSaverPassword(a.state.ScreenSaverPasswordSalt, a.state.ScreenSaverPasswordHash)
	return ok
}

func (a *app) screenSaverUnlockMode() string {
	if a.state.ScreenSaverUnlock == screenSaverUnlockPassword && a.screenSaverHasPassword() {
		return screenSaverUnlockPassword
	}
	return screenSaverUnlockShortcut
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
	if !owner.ssIsDarwin() || !owner.screenSaverRemoteUnlock() || owner.ssHasModal() {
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
		owner.startScreenSaver()
		return
	}
	if owner.screenSaver.unlock == screenSaverUnlockShortcut {
		owner.stopScreenSaver()
		return
	}
	if owner.screenSaver.passthrough {
		// 穿透期间在电脑上按全局快捷键，临时恢复遮罩拦截并唤出本地密码框解锁。
		owner.screenSaver.localUnlocking = true
		owner.syncScreenSaverTickFlag()
		owner.applyScreenSaverShieldMouse()
		owner.applyScreenSaverPanelMode()
		owner.syncScreenSaverExcludedWindows()
		owner.ssSyncMenu()
	}
	owner.wakeScreenSaver(true)
}

// startScreenSaver 幂等开启全屏隐私屏保；若已开启则将焦点拉回交互浮窗。
func (a *app) startScreenSaver() {
	a.startScreenSaverInternal(false)
}

func (a *app) startScreenSaverInternal(remoteUnlock bool) {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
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
		if owner.screenSaver.passthrough {
			owner.screenSaver.localUnlocking = true
			owner.syncScreenSaverTickFlag()
			owner.applyScreenSaverShieldMouse()
			owner.applyScreenSaverPanelMode()
			owner.syncScreenSaverExcludedWindows()
			owner.ssSyncMenu()
		}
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
	s.remoteUnlockSession = remoteUnlock
	if remoteUnlock {
		s.remoteUnlockArmDeadline = owner.ssNow().Add(screenSaverRemoteUnlockArmTimeout)
	} else {
		s.remoteUnlockArmDeadline = time.Time{}
	}
	s.style = owner.screenSaverStyle()
	s.unlock = owner.screenSaverUnlockMode()
	// 冻结当前会话的密码凭据快照，防止穿透期间被误清空或替换导致本地锁死。
	if s.unlock == screenSaverUnlockPassword {
		s.salt = owner.state.ScreenSaverPasswordSalt
		s.hash = owner.state.ScreenSaverPasswordHash
	} else {
		s.salt, s.hash = "", ""
	}
	s.displays = displays
	s.clockDriftStep = 0
	s.lastClockMinute = owner.ssNow().Unix() / 60
	s.dotCacheText = ""
	s.dotCacheLit = nil
	s.dotPrevLight = nil
	s.dotMorphStart = time.Time{}
	s.input = ""
	s.inputErr = ""
	s.panelFocused = false
	s.cursorHidden = false
	if passthrough {
		s.wakeUntil = time.Time{}
		s.focusInput = false
	} else {
		s.wakeUntil = owner.ssNow().Add(screenSaverWakeHint)
		if s.unlock == screenSaverUnlockPassword {
			s.wakeUntil = owner.ssNow().Add(screenSaverWakePassword)
			s.focusInput = true
		}
	}

	owner.syncScreenSaverTickFlag()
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
}

// stopScreenSaver 幂等退出全屏隐私屏保，释放所有遮罩窗并恢复菜单、展示选项与空闲基准。
func (a *app) stopScreenSaver() {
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
	s.remoteUnlockSession = false
	s.salt, s.hash = "", ""
	s.input = ""
	s.inputErr = ""
	s.focusInput = false
	s.panelFocused = false
	s.displays = nil
	s.panelDisplayID = 0
	s.dotCacheText = ""
	s.dotCacheLit = nil
	s.dotPrevLight = nil
	s.dotMorphStart = time.Time{}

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
	if owner.win != nil {
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		owner.win.Invalidate()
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
	return mygo.NewWindow(mygo.WindowOptions{
		Title:             appName(),
		X:                 d.Bounds.X,
		Y:                 d.Bounds.Y,
		Width:             d.Bounds.Width,
		Height:            d.Bounds.Height,
		Hidden:            true,
		DisableResize:     true,
		DisableMove:       true,
		DisableMinimize:   true,
		DisableMaximize:   true,
		DisableClose:      true,
		DisableFullScreen: true,
		DisableShadow:     true,
		BackgroundColor:   "#000000",
		ScreenShield:      true,
		ScreenShieldLevel: 0,
		Blank:             true,
		OnActivity:        onAct,
	})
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
	bounds := screenSaverPanelBounds(target.Bounds, s.clockDriftOffset())
	panel := mygo.NewWindow(mygo.WindowOptions{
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
		ScreenShield:      true,
		ScreenShieldLevel: 1,
		Content:           ui.View(owner.buildScreenSaverPanel),
	})
	panel.OnClose(func(e *mygo.CloseEvent) {
		if s.active {
			e.PreventDefault()
		}
	})
	panel.OnFocus(func() {
		s.panelFocused = true
		if s.unlock == screenSaverUnlockPassword {
			s.focusInput = true
		}
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		panel.Invalidate()
	})
	panel.OnBlur(func() {
		s.panelFocused = false
		panel.Invalidate()
	})
	s.panel = panel
	if s.passthrough {
		// 穿透态下不抢前台焦点：纯黑样式保持隐藏，时钟样式仅静默置顶并穿透鼠标。
		panel.SetIgnoreMouseEvents(true)
		if s.style == screenSaverStyleClock {
			panel.ShowInactive()
			panel.Invalidate()
		}
	} else {
		panel.Show()
		s.panelFocused = panel.IsFocused()
		panel.Invalidate()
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
	dur := screenSaverWakeHint
	if s.unlock == screenSaverUnlockPassword {
		dur = screenSaverWakePassword
	}
	s.wakeUntil = owner.ssNow().Add(dur)
	if focus {
		if s.unlock == screenSaverUnlockPassword {
			s.focusInput = true
		}
		if s.focusPanelFn != nil {
			s.focusPanelFn()
		} else if s.panel != nil {
			s.panel.Focus()
			s.panelFocused = s.panel.IsFocused()
		}
	}
	if s.panel != nil {
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		s.panel.Invalidate()
	}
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
	if s.panel != nil {
		// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
		s.panel.Invalidate()
	}
}

func pickDisplayForPoint(displays []screenSaverDisplay, p mygo.Point) screenSaverDisplay {
	for _, d := range displays {
		b := d.Bounds
		if p.X >= b.X && p.X < b.X+b.Width && p.Y >= b.Y && p.Y < b.Y+b.Height {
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

func findDisplayByID(displays []screenSaverDisplay, id int64) screenSaverDisplay {
	for _, d := range displays {
		if d.ID == id {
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
	if !s.active {
		return
	}
	want := viewer != ""
	if !want {
		if s.remoteUnlockArmed {
			owner.stopScreenSaver()
			return
		}
		if s.remoteUnlockSession && owner.screenSaverRelockOnDisconnect() {
			// 先保留黑屏遮罩并立即请求锁回 macOS：成功时等待 onSystemLockScreen(true) 零闪现收起遮罩，
			// 失败时继续落入下方非穿透拦截态（Fail-Closed），避免暴露真实桌面。
			_ = owner.ssLockSystemScreen()
		}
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
	s.deskViewer = ""
	s.deskLocked = false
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

func (a *app) applyScreenSaverPassthrough() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	owner.applyScreenSaverShieldMouse()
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
			// TODO(mygo 1.0): w.Invalidate() only repaints in 1.0, and runs no view again: keep what the view shows in signals, and set them (from a goroutine, in c.Post or w.Update)
			s.panel.Invalidate()
		}
		return
	}
	s.panel.SetIgnoreMouseEvents(false)
	// 退出穿透态（手机断开）或本地按热键唤起密码框时收回键盘焦点，防止物理按键落入底层应用。
	s.panel.Show()
	s.panelFocused = s.panel.IsFocused()
	s.panel.Invalidate()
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
		owner.forceSyncScreenSaverExcludedWindows()
	}
}

// screenSaverExcludedWindows 返回当前隐私屏保遮罩窗（纯黑底窗与交互浮窗）的 CGWindowID 集合。
func (a *app) screenSaverExcludedWindows() []uint32 {
	owner := a.windowOwner()
	s := &owner.screenSaver
	s.excludeMu.Lock()
	defer s.excludeMu.Unlock()
	return slices.Clone(s.excludeWins)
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
	a.pushScreenSaverExcludedWindows(false)
}

func (a *app) forceSyncScreenSaverExcludedWindows() {
	a.pushScreenSaverExcludedWindows(true)
}

func (a *app) pushScreenSaverExcludedWindows(force bool) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	ids := owner.collectScreenSaverWindowIDs()
	s.excludeMu.Lock()
	changed := !slices.Equal(s.excludeWins, ids)
	if changed {
		s.excludeWins = slices.Clone(ids)
	}
	if changed || force || s.excludeAcked != s.excludeVer {
		s.excludeVer++
	} else {
		s.excludeMu.Unlock()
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
		s.excludeMu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), screenSaverLocalProbeTimeout)
		err := owner.c.Call(ctx, "desk.excludeWindows", struct {
			Windows []uint32 `json:"windows"`
		}{Windows: snap}, nil)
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

// checkScreenSaverIdle 按本机空闲时长和自动策略决定是否自动开启屏保。
func (a *app) checkScreenSaverIdle() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !owner.ssIsDarwin() || s.active || s.systemLocked || s.deskLocked || s.systemSuspended || owner.isRecordingKey() || owner.ssHasModal() {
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
	sinceReset := now.Sub(s.resetAt)
	if sinceReset < 0 {
		sinceReset = 0
	}
	effIdle := min(owner.ssIdleTime(), sinceReset)
	threshold := time.Duration(owner.screenSaverIdleMinutes()) * time.Minute
	if effIdle < threshold {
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
			if !owner.ssIsDarwin() || s.active || s.systemLocked || s.deskLocked || s.systemSuspended || owner.isRecordingKey() || owner.ssHasModal() {
				return
			}
			if owner.screenSaverAuto() != auto {
				return
			}
			now := owner.ssNow()
			sinceReset := max(now.Sub(s.resetAt), 0)
			threshold := time.Duration(owner.screenSaverIdleMinutes()) * time.Minute
			if min(owner.ssIdleTime(), sinceReset) < threshold {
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
			} else {
				// 连不上本机常驻进程时，退回本地记录，仅在未记录手机观看且满足档位时开启。
				if owner.daemon.DeskViewer != "" {
					return
				}
				if auto == screenSaverAutoDisplay && owner.localAwakeMode() != "display" {
					return
				}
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

func (a *app) screenSaverShortcutLabel() string {
	if text := a.windowOwner().keyText("screenSaver"); text != "" {
		return text
	}
	return shortcutText(0, ui.KeyEscape)
}

// pressedScreenSaverKey 在屏保浮窗内独立检测屏保快捷键，不受主窗口快捷键录制态影响。
func (a *app) pressedScreenSaverKey() bool {
	c := ui.Current()
	for _, kc := range a.windowOwner().keysFor("screenSaver") {
		// TODO(mygo 1.0): c.Shortcut is gone: use ui.Shortcut(mods, key, func() { … })
		if kc.thenKey == 0 && c.Shortcut(kc.mods, kc.key) {
			return true
		}
	}
	return false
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
}

// dotClockGlyphs 定义 5×7 点阵字形（Dots Engine 风格方形 LED 矩阵），支持 24h 与 12h 钟点显示。
var dotClockGlyphs = map[rune][]string{
	'0': {
		".###.",
		"#...#",
		"#...#",
		"#...#",
		"#...#",
		"#...#",
		".###.",
	},
	'1': {
		"..#..",
		".##..",
		"..#..",
		"..#..",
		"..#..",
		"..#..",
		".###.",
	},
	'2': {
		".###.",
		"#...#",
		"....#",
		"..##.",
		".#...",
		"#....",
		"#####",
	},
	'3': {
		".###.",
		"#...#",
		"....#",
		"..##.",
		"....#",
		"#...#",
		".###.",
	},
	'4': {
		"...#.",
		"..##.",
		".#.#.",
		"#..#.",
		"#####",
		"...#.",
		"...#.",
	},
	'5': {
		"#####",
		"#....",
		"####.",
		"....#",
		"....#",
		"#...#",
		".###.",
	},
	'6': {
		".###.",
		"#...#",
		"#....",
		"####.",
		"#...#",
		"#...#",
		".###.",
	},
	'7': {
		"#####",
		"....#",
		"...#.",
		"..#..",
		".#...",
		".#...",
		".#...",
	},
	'8': {
		".###.",
		"#...#",
		"#...#",
		".###.",
		"#...#",
		"#...#",
		".###.",
	},
	'9': {
		".###.",
		"#...#",
		"#...#",
		".####",
		"....#",
		"#...#",
		".###.",
	},
	':': {
		".",
		".",
		"#",
		".",
		"#",
		".",
		".",
	},
	'A': {
		".###.",
		"#...#",
		"#...#",
		"#####",
		"#...#",
		"#...#",
		"#...#",
	},
	'P': {
		"####.",
		"#...#",
		"#...#",
		"####.",
		"#....",
		"#....",
		"#....",
	},
	'M': {
		"#...#",
		"##.##",
		"#.#.#",
		"#...#",
		"#...#",
		"#...#",
		"#...#",
	},
	' ': {
		"..",
		"..",
		"..",
		"..",
		"..",
		"..",
		"..",
	},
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

// paintDotClock 绘制 Dots Engine 风格点阵时钟：外圈暗底网格 + 柔和微光方形点阵，秒变化时平滑过渡且尺寸固定防抖动。
func (a *app) paintDotClock(timeText string) {
	c := ui.Current()
	s := &a.windowOwner().screenSaver
	still := c.Preferences().ReduceMotion
	now := c.Now()
	if s.nowFn != nil {
		now = s.nowFn()
	}
	if s.dotCacheText != timeText || len(s.dotCacheLit) == 0 {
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
	cols, rows, lit := s.dotCacheCols, s.dotCacheRows, s.dotCacheLit
	if cols == 0 || rows == 0 {
		return
	}
	prev := s.dotPrevLight
	morphStart := s.dotMorphStart
	_, period := splitDotClockText(timeText)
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

	ui.Column().Key("ss-clock-wrap").Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(4)).Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if period != "" {
			ui.Text(period).Key("ss-clock-period").
				Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(screenSaverHintFg), mygostyle.SingleLine(true))
		}
		// TODO(mygo 1.0): .Size(w) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Key("ss-clock").
			Style(mygostyle.Width(w), mygostyle.Height(h), mygostyle.NoShrink(true)).
			Label(timeText).
			Draw(func(p *ui.Painter, r ui.Rect) {
				frameNow := p.Now()
				if s.nowFn != nil {
					frameNow = s.nowFn()
				}
				prog, animating := dotClockMorphProgress(morphStart, frameNow, still)
				if animating {
					rem := dotClockMorphDuration - max(frameNow.Sub(morphStart), 0)
					p.RepaintAfter(min(dotClockMorphFrame, max(rem, time.Millisecond)))
				}
				for row := range rows {
					y := r.Y + float32(row)*pitch
					for col := range cols {
						cell := ui.Rect{
							X: r.X + float32(col)*pitch,
							Y: y,
							W: dot,
							H: dot,
						}
						light := dotClockCellLight(prev, lit, row*cols+col, prog)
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
	now := owner.ssNow()

	root := ui.Column().Key("screensaver-panel").
		Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.Background(black), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Gap(screenSaverSlotGap()), mygostyle.Padding(20))

	if !s.active {
		return
	}

	// 窗口内快捷键统一经 handleScreenSaverHotkey 共享 300ms 防抖；清空绑定时快捷键模式支持 Esc 兜底。
	// TODO(mygo 1.0): c.Shortcut is gone: use ui.Shortcut(mods, key, func() { … })
	if owner.pressedScreenSaverKey() {
		owner.handleScreenSaverHotkey()
		if !s.active {
			return
		}
	} else if s.unlock == screenSaverUnlockShortcut && len(owner.keysFor("screenSaver")) == 0 && c.Shortcut(0, ui.KeyEscape) {
		if s.lastToggle.IsZero() || now.Sub(s.lastToggle) >= screenSaverDebounce {
			s.lastToggle = now
			owner.stopScreenSaver()
			return
		}
	}

	root.OnClick(func() {
		owner.wakeScreenSaver(true)
	})

	awake := now.Before(s.wakeUntil)
	if awake {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(s.wakeUntil.Sub(now))
	} else {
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
	}

	if s.style == screenSaverStyleClock {
		curMin := now.Unix() / 60
		if s.lastClockMinute != 0 && curMin != s.lastClockMinute {
			s.lastClockMinute = curMin
			// 仅在静默未唤醒时微移防烧屏，避免输入密码或点击解锁瞬间窗口跳动。
			if !awake {
				owner.advanceScreenSaverClock()
			}
		} else if s.lastClockMinute == 0 {
			s.lastClockMinute = curMin
		}
		nextSec := now.Truncate(time.Second).Add(time.Second)
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(max(nextSec.Sub(now), 50*time.Millisecond))
	}

	// 固定上下双槽高度，确保唤醒、切换焦点、输入密码与报错时时钟及输入框像素坐标全程不抖动。
	root.Children(func() {
		ui.Column().Key("ss-top-slot").
			Style(mygostyle.Height(screenSaverTopSlotHeight()), mygostyle.NoShrink(true), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.End)).
			Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if s.style == screenSaverStyleClock {
					owner.paintDotClock(m.AppTimeSeconds(now))
				} else if awake {
					ui.Icon(iconLock).Key("ss-lock-icon").Style(mygostyle.FontSize(screenSaverLockIcon()), mygostyle.TextColor(screenSaverHintFg), mygostyle.Margin(0, 0, 8, 0))
				}
			})

		ui.Column().Key("ss-action-slot").
			Style(mygostyle.Height(screenSaverActionSlotHeight()), mygostyle.NoShrink(true), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Start)).
			Children(func() {
				if !awake {
					return
				}
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if s.unlock == screenSaverUnlockShortcut {
					ui.Column().Key("ss-shortcut-box").Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(12)).Children(func() {
						// 快捷键模式下提供极简暗色胶囊本地解锁按钮：若外部软件静默截走 Carbon 全局热键仍可可靠退出。
						btnH := sz(30)
						btn := ui.ButtonBase().Key("ss-local-unlock").
							Style(mygostyle.Height(btnH), mygostyle.Padding(0, 20), mygostyle.Radius(full(btnH)), mygostyle.BorderWidth(hairline), mygostyle.BorderColor(screenSaverPillBorder)).
							Label(m.ScreenSaverUnlockAction())
						bg := screenSaverPillBg
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if btn.Hovered() {
							bg = screenSaverPillHoverBg
						}
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
						btn.Background(btn.AnimateColor("bg", bg, hover))
						btn.Children(func() {
							ui.Text(m.ScreenSaverUnlockAction()).Style(mygostyle.FontSize(fsSmall), mygostyle.FontWeight(mygostyle.Weight(fwMedium)), mygostyle.TextColor(screenSaverClockFg), mygostyle.SingleLine(true))
						})
						btn.OnClick(func() {
							owner.stopScreenSaver()
						})
						ui.Text(m.ScreenSaverUnlockHint(owner.screenSaverShortcutLabel())).Key("ss-shortcut-hint").
							Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(screenSaverHintFg), mygostyle.SingleLine(true))
					})
					return
				}

				// 密码解锁模式：仅在浮窗持有键盘焦点且应用活跃时渲染输入框，降低失焦盲打把密码输入到底层应用的风险。
				hasFocus := s.panelFocused && owner.ssAppActive()
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if !hasFocus {
					ui.Row().Key("ss-focus-box").
						Style(mygostyle.Height(screenSaverPillHeight()), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).
						Children(func() {
							hint := m.ScreenSaverUnlockClickOnlyHint()
							if keys := owner.keyText("screenSaver"); keys != "" {
								hint = m.ScreenSaverUnlockClickHint(keys)
							}
							ui.Text(hint).Key("ss-focus-hint").
								Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(screenSaverHintFg), mygostyle.SingleLine(true))
						})
					return
				}

				// 无外层套框的单层胶囊密码槽（对标 macOS 锁屏），右下内置圆形提交箭头按钮，底部预留固定行高错误位避免抖动。
				ui.Column().Key("ss-password-area").Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
					pillH := screenSaverPillHeight()
					pill := ui.Row().Key("ss-password-pill").
						Style(mygostyle.Width(screenSaverInputWidth()), mygostyle.Height(pillH), mygostyle.Padding(0, 6, 0, 16), mygostyle.Gap(6), mygostyle.Radius(full(pillH)), mygostyle.Background(screenSaverPillBg), mygostyle.Align(mygostyle.Center))
					var in ui.Element
					pill.Children(func() {
						// TODO(mygo 1.0): ui.TextInputBase takes a signal in 1.0, not a pointer: keep s.input in a *ui.Signal and pass it
						// TODO(mygo 1.0): InputMethod is gone: el.TextInputClient(client), or el.TextClient(tc)
						in = ui.TextInputBase(&s.input).
							Placeholder(m.ScreenSaverPasswordPlaceholder()).
							Password(true).Key("ss-password-input").
							Label(m.ScreenSaverPasswordPlaceholder()).
							Style(mygostyle.FontSize(fsBody), mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0)).InputMethod(false)

						if s.focusInput {
							// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
							in.Focus()
							s.focusInput = false
						}
						// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
						if in.Changed() {
							s.inputErr = ""
							s.wakeUntil = owner.ssNow().Add(screenSaverWakePassword)
						}
						in.OnSubmit(func() {
							owner.submitScreenSaverPassword(m)
						})

						// 右侧提交按钮：空输入时为透明底弱箭头，有输入时亮起为柔和银白圆钮。
						box := screenSaverSubmitBox()
						ready := s.input != ""
						sub := ui.ButtonBase().Key("ss-password-submit").
							Style(mygostyle.Width(box), mygostyle.Height(box), mygostyle.NoShrink(true), mygostyle.Radius(full(box)), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).
							Label(m.ScreenSaverUnlockAction())
						subBg, subFg := mygostyle.Transparent, screenSaverHintFg
						if ready {
							subBg, subFg = screenSaverSubmitReadyBg, black
							// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
							if sub.Hovered() {
								subBg = screenSaverSubmitHoverBg
							}
						}
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						sub.Background(subBg)
						sub.Children(func() {
							ui.Icon(iconArrowRight).Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(subFg))
						})
						// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
						if ready && sub.Clicked() {
							owner.submitScreenSaverPassword(m)
						}
					})
					border := screenSaverPillBorder
					switch {
					case s.inputErr != "":
						border = screenSaverErrBorder
					case in.Focused():
						border = screenSaverPillFocusBorder
					}
					// TODO(mygo 1.0): .Border is an attribute now: put s.BorderWidth(…), s.BorderColor(…) in the element's Style, given a signal or a function of the state
					pill.Border(hairline, border)

					ui.Row().Key("ss-password-status").Style(mygostyle.Height(screenSaverHintHeight()), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).Children(func() {
						// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
						if s.inputErr != "" {
							ui.Text(s.inputErr).Key("ss-password-err").
								Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(screenSaverErrFg), mygostyle.SingleLine(true))
						}
					})
				})
			})
	})
}

func screenSaverAutoNote(m locales.Messages, mode string) string {
	switch mode {
	case screenSaverAutoDisplay:
		return m.ScreenSaverAutoDisplayNote()
	case screenSaverAutoAlways:
		return m.ScreenSaverAutoAlwaysNote()
	default:
		return m.ScreenSaverAutoOffNote()
	}
}

// screenSaverControls 渲染隐私屏保分组配置行（远程控制联动 / 空闲自动开启与画面 / 本机操作），供设置窗口与测试共用。
func (a *app) screenSaverControls() {
	owner := a.windowOwner()

	m := L()
	s := &owner.screenSaver

	// 第一组：远程控制联动
	remoteShield := owner.screenSaverRemoteUnlock()
	settingsFormRow(m.ScreenSaverRemoteUnlock(), m.ScreenSaverRemoteUnlockNote(), func() {
		// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep remoteShield in a *ui.Signal and pass it
		// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
		// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ui.Switch(&remoteShield).Key("ss-remote-unlock").Label(m.ScreenSaverRemoteUnlock()).Changed() {
			owner.state.ScreenSaverRemoteUnlockOff = !remoteShield
			owner.saveState()
		}
	})
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if remoteShield {
		settingsDivider()
		relock := owner.state.ScreenSaverRelockOnDisconnect
		settingsFormRow(m.ScreenSaverRelockOnDisconnect(), m.ScreenSaverRelockOnDisconnectNote(), func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep relock in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			if ui.Switch(&relock).Key("ss-relock-disconnect").Label(m.ScreenSaverRelockOnDisconnect()).Changed() {
				owner.state.ScreenSaverRelockOnDisconnect = relock
				owner.saveState()
			}
		})
	}

	// 第二组：空闲自动开启与画面
	settingsDivider()
	autoModes := []string{screenSaverAutoOff, screenSaverAutoDisplay, screenSaverAutoAlways}
	curAuto := owner.screenSaverAuto()
	settingsFormRow(m.ScreenSaverAuto(), screenSaverAutoNote(m, curAuto), func() {
		sel := max(slices.Index(autoModes, curAuto), 0)
		// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
		if segmented(&sel, m.ScreenSaverAuto(), m.ScreenSaverAutoOff(), m.ScreenSaverAutoDisplay(), m.ScreenSaverAutoAlways()) {
			owner.state.ScreenSaverAuto = autoModes[sel]
			owner.syncScreenSaverAutoFlag()
			owner.resetScreenSaverIdle()
			owner.saveState()
		}
	})

	if curAuto != screenSaverAutoOff {
		settingsDivider()
		settingsFormRow(m.ScreenSaverIdle(), "", func() {
			sel := max(slices.Index(screenSaverIdleOptions, owner.screenSaverIdleMinutes()), 0)
			labels := make([]string, len(screenSaverIdleOptions))
			for i, mins := range screenSaverIdleOptions {
				labels[i] = m.ScreenSaverIdleMinutes(mins)
			}
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&sel, m.ScreenSaverIdle(), labels...) {
				owner.state.ScreenSaverIdleMinutes = screenSaverIdleOptions[sel]
				owner.resetScreenSaverIdle()
				owner.saveState()
			}
		})
	}

	settingsDivider()
	settingsFormRow(m.ScreenSaverStyle(), "", func() {
		sel := 0
		if owner.screenSaverStyle() == screenSaverStyleClock {
			sel = 1
		}
		// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
		if segmented(&sel, m.ScreenSaverStyle(), m.ScreenSaverStyleBlack(), m.ScreenSaverStyleClock()) {
			if sel == 1 {
				owner.state.ScreenSaverStyle = screenSaverStyleClock
			} else {
				owner.state.ScreenSaverStyle = screenSaverStyleBlack
			}
			owner.saveState()
		}
	})

	// 第三组：本机操作（明确仅用于电脑前解除遮罩，与系统密码及手机穿透解耦）
	settingsDivider()
	settingsFormRow(m.ScreenSaverUnlock(), m.ScreenSaverUnlockNote(), func() {
		sel := 0
		if owner.screenSaverUnlockMode() == screenSaverUnlockPassword || s.pwdSwitching {
			sel = 1
		}
		// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
		if segmented(&sel, m.ScreenSaverUnlock(), m.ScreenSaverUnlockShortcut(), m.ScreenSaverUnlockPassword()) {
			if sel == 0 {
				owner.state.ScreenSaverUnlock = screenSaverUnlockShortcut
				s.pwdEditing, s.pwdSwitching, s.pwdDraft, s.pwdConfirm, s.pwdErr = false, false, "", "", ""
				owner.saveState()
			} else if owner.screenSaverHasPassword() {
				owner.state.ScreenSaverUnlock = screenSaverUnlockPassword
				s.pwdEditing, s.pwdSwitching = false, false
				owner.saveState()
			} else {
				// 尚未设密码或凭据已损坏时先展开内联设密表单，保存成功前不切换 unlock 字段，防止空密码锁屏。
				s.pwdEditing = true
				s.pwdSwitching = true
				s.pwdDraft, s.pwdConfirm, s.pwdErr = "", "", ""
			}
		}
	})

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if owner.screenSaverUnlockMode() == screenSaverUnlockPassword && !s.pwdEditing {
		ui.Row().Key("ss-pwd-actions").Style(mygostyle.Padding(0, cardPad, 12, cardPad), mygostyle.Gap(8), mygostyle.Align(mygostyle.Center)).Children(func() {
			// TODO(mygo 1.0): this handler changes s.pwdEditing, s.pwdSwitching, s.pwdDraft, s.pwdConfirm, s.pwdErr, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.ScreenSaverPasswordChange())).OnClick(func() {
				s.pwdEditing = true
				s.pwdSwitching = false
				s.pwdDraft, s.pwdConfirm, s.pwdErr = "", "", ""
			})
			// TODO(mygo 1.0): this handler changes owner.state.ScreenSaverPasswordSalt, owner.state.ScreenSaverPasswordHash, owner.state.ScreenSaverUnlock, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.ScreenSaverPasswordClear())).OnClick(func() {
				owner.state.ScreenSaverPasswordSalt = ""
				owner.state.ScreenSaverPasswordHash = ""
				owner.state.ScreenSaverUnlock = screenSaverUnlockShortcut
				s.pwdEditing, s.pwdSwitching, s.pwdDraft, s.pwdConfirm, s.pwdErr = false, false, "", "", ""
				owner.saveState()
			})
		})
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if s.pwdEditing {
		ui.Column().Style(mygostyle.Padding(0, cardPad, 12, cardPad)).Children(func() {
			owner.screenSaverPasswordForm()
		})
	}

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
	case owner.screenSaverUnlockMode() == screenSaverUnlockPassword:
		note = m.ScreenSaverShortcutPasswordHint(keys)
	default:
		note = m.ScreenSaverShortcutHint(keys)
	}
	ui.Row().Key("ss-keys-row").Style(mygostyle.MinHeight(settingsRowMinHeight()), mygostyle.Padding(8, cardPad), mygostyle.Gap(12), mygostyle.Align(mygostyle.Center)).Children(func() {
		ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
			ui.Text(m.ScreenSaverShortcutLabel()).Style(mygostyle.FontSize(fsBody))
			ui.Text(note).Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(noteColor), mygostyle.LineHeight(1.45))
		})
		// TODO(mygo 1.0): this handler changes owner.keyQuery, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		pressable(textButton(m.ScreenSaverShortcutEdit())).OnClick(func() {
			owner.keyQuery = m.KeysScreenSaverLabel()
			owner.navigateSettings(settingsRouteKeys)
		})
	})
}

func (a *app) screenSaverPasswordForm() {
	c := ui.Current()
	owner := a.windowOwner()
	s := &owner.screenSaver
	m := L()
	t := c.Theme()

	submit := func() {
		if s.pwdDraft == "" {
			s.pwdErr = m.ScreenSaverPasswordEmpty()
			return
		}
		if s.pwdDraft != s.pwdConfirm {
			s.pwdErr = m.ScreenSaverPasswordMismatch()
			return
		}
		salt, hash, err := hashScreenSaverPassword(s.pwdDraft)
		if err != nil {
			s.pwdErr = m.ScreenSaverPasswordHashFailed()
			return
		}
		owner.state.ScreenSaverPasswordSalt = salt
		owner.state.ScreenSaverPasswordHash = hash
		owner.state.ScreenSaverUnlock = screenSaverUnlockPassword
		s.pwdEditing, s.pwdSwitching, s.pwdDraft, s.pwdConfirm, s.pwdErr = false, false, "", "", ""
		owner.saveState()
	}

	// TODO(mygo 1.0): .Background(colors(t).wash) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("ss-pwd-form").Style(mygostyle.Gap(8), mygostyle.Padding(12), mygostyle.Radius(rControl), mygostyle.Background(colors(t).wash)).Children(func() {
		ui.Row().Key("ss-pwd-inputs").Style(mygostyle.Gap(8)).Children(func() {
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1)).Children(func() {
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				// TODO(mygo 1.0): InputMethod is gone: el.TextInputClient(client), or el.TextClient(tc)
				in1 := fieldInput(&s.pwdDraft, m.ScreenSaverPasswordNew()).Password(true).InputMethod(false)
				// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
				if in1.Changed() {
					s.pwdErr = ""
				}
				in1.OnSubmit(func() {
					submit()
				})
			})
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1)).Children(func() {
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				in2 := fieldInput(&s.pwdConfirm, m.ScreenSaverPasswordConfirm()).Password(true).InputMethod(false)
				// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
				if in2.Changed() {
					s.pwdErr = ""
				}
				in2.OnSubmit(func() {
					submit()
				})
			})
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if s.pwdErr != "" {
			ui.Text(s.pwdErr).Key("ss-pwd-err").Style(mygostyle.FontSize(fsSmall), mygostyle.TextColor(mygostyle.Palette.Danger))
		}
		ui.Row().Key("ss-pwd-btns").Style(mygostyle.Gap(8), mygostyle.Justify(mygostyle.End)).Children(func() {
			// TODO(mygo 1.0): this handler changes s.pwdEditing, s.pwdSwitching, s.pwdDraft, s.pwdConfirm, s.pwdErr, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.CommonCancel())).OnClick(func() {
				s.pwdEditing, s.pwdSwitching, s.pwdDraft, s.pwdConfirm, s.pwdErr = false, false, "", "", ""
			})
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(accentButton(m.CommonSave())).OnClick(func() {
				submit()
			})
		})
	})
}
