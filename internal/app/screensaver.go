package app

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"golang.org/x/crypto/argon2"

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

	screenSaverDefaultIdleMinutes = 5
	screenSaverDebounce           = 300 * time.Millisecond
	screenSaverWakeHint           = 4 * time.Second
	screenSaverWakePassword       = 20 * time.Second
	screenSaverLocalProbeTimeout  = 2 * time.Second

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
	Close()
}

type localDaemonSnapshot struct {
	DeskViewer string
	AwakeMode  string
	HasAwake   bool
}

// screenSaverState 保存本机全屏隐私屏保的运行时状态，只由 windowOwner 持有。
type screenSaverState struct {
	active          bool
	style           string
	unlock          string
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

	// autoEnabled 供后台 1s ticker 无锁判断是否需要调度主线程检查，关闭自动屏保时零开销。
	autoEnabled   atomic.Bool
	idleProbeBusy atomic.Bool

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
	nowFn              func() time.Time
	idleFn             func() time.Duration
	displaysFn         func() []screenSaverDisplay
	cursorFn           func() mygo.Point
	appActiveFn        func() bool
	isDarwinFn         func() bool
	hasModalFn         func() bool
	newShieldFn        func(d screenSaverDisplay, onActivity func(clicked bool)) shieldWindow
	openPanelFn        func(target screenSaverDisplay)
	closePanelFn       func()
	presentationFn     func(bool)
	hideCursorFn       func(bool)
	registerHotkeyFn   func(string, func()) error
	unregisterFn       func(string)
	focusPanelFn       func()
	postMainFn         func(func())
	probeLocalStatusFn func(context.Context) (localDaemonSnapshot, bool)
	showingRemoteFn    func() bool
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
	owner.resetScreenSaverIdle()
	owner.syncScreenSaverAutoFlag()
	owner.syncGlobalShortcuts()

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
				// 关闭自动屏保时不向主线程投递任务，避免每秒无谓唤醒与重绘主窗口。
				if !owner.screenSaver.autoEnabled.Load() {
					continue
				}
				owner.ssPostMain(owner.checkScreenSaverIdle)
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
		owner.resetScreenSaverIdle()
	}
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
	owner.wakeScreenSaver(true)
}

// startScreenSaver 幂等开启全屏隐私屏保；若已开启则将焦点拉回交互浮窗。
func (a *app) startScreenSaver() {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
		return
	}
	// 存在应用级模态框（如原生弹窗）时不覆盖，防止模态事件循环阻断密码框输入。
	if owner.ssHasModal() {
		return
	}
	// 手动从原生菜单开启时立刻结束可能进行中的快捷键录制，避免录制态阻断后续解锁。
	owner.clearKeyRecording()
	if owner.screenSaver.active {
		owner.wakeScreenSaver(true)
		return
	}
	displays := owner.ssDisplays()
	if len(displays) == 0 {
		return
	}
	s := &owner.screenSaver
	s.active = true
	s.style = owner.screenSaverStyle()
	s.unlock = owner.screenSaverUnlockMode()
	s.displays = displays
	s.clockDriftStep = 0
	s.lastClockMinute = owner.ssNow().Unix() / 60
	s.input = ""
	s.inputErr = ""
	s.panelFocused = false
	s.cursorHidden = false
	s.wakeUntil = owner.ssNow().Add(screenSaverWakeHint)
	if s.unlock == screenSaverUnlockPassword {
		s.wakeUntil = owner.ssNow().Add(screenSaverWakePassword)
		s.focusInput = true
	}

	owner.ssSetPresentation(true)
	if owner.win != nil {
		owner.installMenu()
	}
	owner.openScreenSaverWindows(displays)
}

// stopScreenSaver 幂等退出全屏隐私屏保，释放所有遮罩窗并恢复菜单、展示选项与空闲基准。
func (a *app) stopScreenSaver() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !s.active {
		return
	}
	s.active = false
	s.input = ""
	s.inputErr = ""
	s.focusInput = false
	s.panelFocused = false
	s.displays = nil
	s.panelDisplayID = 0

	owner.closeScreenSaverWindows()
	owner.ssSetCursorHidden(false)
	owner.ssSetPresentation(false)
	owner.resetScreenSaverIdle()
	if owner.win != nil {
		owner.installMenu()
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
			w.ShowInactive()
			s.shields[d.ID] = w
		}
	}

	target := pickDisplayForPoint(displays, owner.ssCursorPoint())
	s.panelDisplayID = target.ID
	if s.openPanelFn != nil {
		s.openPanelFn(target)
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
		panel.Invalidate()
	})
	panel.OnBlur(func() {
		s.panelFocused = false
		panel.Invalidate()
	})
	s.panel = panel
	panel.Show()
	s.panelFocused = panel.IsFocused()
	panel.Invalidate()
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
	if !s.active {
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

// checkScreenSaverIdle 按本机空闲时长和自动策略决定是否自动开启屏保。
func (a *app) checkScreenSaverIdle() {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if !owner.ssIsDarwin() || s.active || s.systemLocked || s.systemSuspended || owner.isRecordingKey() || owner.ssHasModal() {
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
	if owner.daemon.DeskViewer != "" {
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
			if !owner.ssIsDarwin() || s.active || s.systemLocked || s.systemSuspended || owner.isRecordingKey() || owner.ssHasModal() {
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
				if snap.DeskViewer != "" {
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
		DeskViewer string       `json:"deskViewer"`
		Awake      *awakeStatus `json:"awake"`
	}
	if err := owner.c.Call(ctx, "daemon.status", nil, &st); err != nil {
		return localDaemonSnapshot{}, false
	}
	snap := localDaemonSnapshot{DeskViewer: st.DeskViewer}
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
func (a *app) pressedScreenSaverKey(c *ui.Context) bool {
	for _, kc := range a.windowOwner().keysFor("screenSaver") {
		if kc.thenKey == 0 && c.Shortcut(kc.mods, kc.key) {
			return true
		}
	}
	return false
}

func (a *app) submitScreenSaverPassword(m locales.Messages) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	if verifyScreenSaverPassword(s.input, owner.state.ScreenSaverPasswordSalt, owner.state.ScreenSaverPasswordHash) {
		owner.stopScreenSaver()
		return
	}
	s.input = ""
	s.inputErr = m.ScreenSaverPasswordWrong()
	s.focusInput = true
	s.wakeUntil = owner.ssNow().Add(screenSaverWakePassword)
}

// buildScreenSaverPanel 绘制全局唯一的屏保交互浮窗：锁定深色主题、纯黑底、极简时钟与真焦点守卫密码框。
func (a *app) buildScreenSaverPanel(c *ui.Context) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	c.SetTheme(posseTheme(true))
	m := L(c)
	now := owner.ssNow()

	root := ui.Column(c.Key("screensaver-panel")).
		Grow(1).Shrink(1).
		Background(black).
		AlignItems(ui.Center).Justify(ui.Center).
		Gap(16).Padding(20)

	if !s.active {
		return
	}

	// 窗口内快捷键统一经 handleScreenSaverHotkey 共享 300ms 防抖；清空绑定时快捷键模式支持 Esc 兜底。
	if owner.pressedScreenSaverKey(c) {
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

	if root.Clicked() {
		owner.wakeScreenSaver(true)
	}

	awake := now.Before(s.wakeUntil)
	if awake {
		c.After(s.wakeUntil.Sub(now))
	} else {
		if s.input != "" || s.inputErr != "" {
			s.input = ""
			s.inputErr = ""
		}
		owner.ssSetCursorHidden(true)
	}

	if s.style == screenSaverStyleClock {
		curMin := now.Unix() / 60
		if s.lastClockMinute != 0 && curMin != s.lastClockMinute {
			s.lastClockMinute = curMin
			owner.advanceScreenSaverClock()
		} else if s.lastClockMinute == 0 {
			s.lastClockMinute = curMin
		}
		nextMin := now.Truncate(time.Minute).Add(time.Minute)
		c.After(max(nextMin.Sub(now), time.Second))
	}

	root.Children(func() {
		if s.style == screenSaverStyleClock {
			ui.Text(c.Key("ss-clock"), m.AppTime(now)).
				FontSize(fsScreenSaverClock()).
				FontWeight(fwClock).
				FontFeatures("tnum").
				TextColor(screenSaverClockFg).
				SingleLine()
		}
		if !awake {
			return
		}
		if s.unlock == screenSaverUnlockShortcut {
			ui.Column(c.Key("ss-shortcut-box")).AlignItems(ui.Center).Gap(12).Children(func() {
				if s.style != screenSaverStyleClock {
					ui.Icon(c.Key("ss-lock-icon"), iconLock).FontSize(screenSaverLockIcon()).TextColor(screenSaverHintFg)
				}
				// 快捷键模式下提供极简暗色胶囊本地解锁按钮：若外部软件静默截走 Carbon 全局热键仍可可靠退出。
				btnH := sz(30)
				btn := ui.ButtonBase(c.Key("ss-local-unlock")).
					Height(btnH).Padding(0, 20).Radius(full(btnH)).
					Border(hairline, screenSaverPillBorder).
					Label(m.ScreenSaverUnlockAction())
				bg := screenSaverPillBg
				if btn.Hovered() {
					bg = screenSaverPillHoverBg
				}
				btn.Background(btn.AnimateColor("bg", bg, hover))
				btn.Children(func() {
					ui.Text(c, m.ScreenSaverUnlockAction()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(screenSaverClockFg).SingleLine()
				})
				if btn.Clicked() {
					owner.stopScreenSaver()
				}
				ui.Text(c.Key("ss-shortcut-hint"), m.ScreenSaverUnlockHint(owner.screenSaverShortcutLabel())).
					FontSize(fsSmall).
					TextColor(screenSaverHintFg).
					SingleLine()
			})
			return
		}

		// 密码解锁模式：仅在浮窗持有键盘焦点且应用活跃时渲染输入框，降低失焦盲打把密码输入到底层应用的风险。
		hasFocus := s.panelFocused && owner.ssAppActive()
		if !hasFocus {
			ui.Column(c.Key("ss-focus-box")).AlignItems(ui.Center).Gap(8).Children(func() {
				if s.style != screenSaverStyleClock {
					ui.Icon(c.Key("ss-lock-icon"), iconLock).FontSize(screenSaverLockIcon()).TextColor(screenSaverHintFg)
				}
				hint := m.ScreenSaverUnlockClickOnlyHint()
				if keys := owner.keyText("screenSaver"); keys != "" {
					hint = m.ScreenSaverUnlockClickHint(keys)
				}
				ui.Text(c.Key("ss-focus-hint"), hint).
					FontSize(fsSmall).
					TextColor(screenSaverHintFg).
					SingleLine()
			})
			return
		}

		// 无外层套框的单层胶囊密码槽（对标 macOS 锁屏），右下内置圆形提交箭头按钮，底部预留固定行高错误位避免抖动。
		ui.Column(c.Key("ss-password-area")).AlignItems(ui.Center).Gap(8).Children(func() {
			if s.style != screenSaverStyleClock {
				ui.Icon(c.Key("ss-lock-icon"), iconLock).FontSize(screenSaverLockIcon()).TextColor(screenSaverHintFg).Margin(0, 0, 4, 0)
			}
			pillH := screenSaverPillHeight()
			pill := ui.Row(c.Key("ss-password-pill")).
				Width(screenSaverInputWidth()).Height(pillH).
				Padding(0, 6, 0, 16).Gap(6).
				Radius(full(pillH)).
				Background(screenSaverPillBg).
				AlignItems(ui.Center)
			var in ui.Element
			pill.Children(func() {
				in = ui.TextInputBase(c.Key("ss-password-input"), &s.input).
					Placeholder(m.ScreenSaverPasswordPlaceholder()).
					Label(m.ScreenSaverPasswordPlaceholder()).
					FontSize(fsBody).
					Password().InputMethod(false).
					Grow(1).Shrink(1).MinWidth(0)
				if s.focusInput {
					in.Focus()
					s.focusInput = false
				}
				if in.Changed() {
					s.inputErr = ""
					s.wakeUntil = owner.ssNow().Add(screenSaverWakePassword)
				}
				if in.Submitted() {
					owner.submitScreenSaverPassword(m)
				}

				// 右侧提交按钮：空输入时为透明底弱箭头，有输入时亮起为柔和银白圆钮。
				box := screenSaverSubmitBox()
				ready := s.input != ""
				sub := ui.ButtonBase(c.Key("ss-password-submit")).
					Size(box, box).Shrink(0).
					Radius(full(box)).
					AlignItems(ui.Center).Justify(ui.Center).
					Label(m.ScreenSaverUnlockAction())
				subBg, subFg := ui.Transparent, screenSaverHintFg
				if ready {
					subBg, subFg = screenSaverSubmitReadyBg, black
					if sub.Hovered() {
						subBg = screenSaverSubmitHoverBg
					}
				}
				sub.Background(subBg)
				sub.Children(func() {
					ui.Icon(c, iconArrowRight).FontSize(fsSmall).TextColor(subFg)
				})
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
			pill.Border(hairline, border)

			ui.Row(c.Key("ss-password-status")).Height(screenSaverHintHeight()).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				if s.inputErr != "" {
					ui.Text(c.Key("ss-password-err"), s.inputErr).
						FontSize(fsSmall).
						TextColor(screenSaverErrFg).
						SingleLine()
				}
			})
		})
	})
}

// screenSaverSettings 渲染设置页「防休眠」卡片内的隐私屏保子区块（仅 macOS 显示）。
func (a *app) screenSaverSettings(c *ui.Context) {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
		return
	}
	t := c.Theme()
	m := L(c)
	s := &owner.screenSaver

	ui.Row(c.Key("ss-sep")).Height(hairline).Background(colors(t).line).Margin(4, 0)

	ui.Row(c.Key("ss-head")).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, m.ScreenSaverTitle()).FontSize(fsBody).FontWeight(fwMedium).Grow(1).Shrink(1)
		if pressable(textButton(c.Key("ss-start-now"), m.ScreenSaverStartNow())).Clicked() {
			owner.startScreenSaver()
		}
	})
	ui.Text(c, m.ScreenSaverNote()).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.5)

	// 屏保画面：纯黑 / 极简时钟
	settingsRow(c, m.ScreenSaverStyle(), func() {
		sel := 0
		if owner.screenSaverStyle() == screenSaverStyleClock {
			sel = 1
		}
		if segmented(c.Key("ss-style"), &sel, m.ScreenSaverStyle(), m.ScreenSaverStyleBlack(), m.ScreenSaverStyleClock()) {
			if sel == 1 {
				owner.state.ScreenSaverStyle = screenSaverStyleClock
			} else {
				owner.state.ScreenSaverStyle = screenSaverStyleBlack
			}
			owner.saveState()
		}
	})

	// 自动开启：关闭 / 仅亮屏时 / 始终
	autoModes := []string{screenSaverAutoOff, screenSaverAutoDisplay, screenSaverAutoAlways}
	settingsRow(c, m.ScreenSaverAuto(), func() {
		sel := max(slices.Index(autoModes, owner.screenSaverAuto()), 0)
		if segmented(c.Key("ss-auto"), &sel, m.ScreenSaverAuto(), m.ScreenSaverAutoOff(), m.ScreenSaverAutoDisplay(), m.ScreenSaverAutoAlways()) {
			owner.state.ScreenSaverAuto = autoModes[sel]
			owner.syncScreenSaverAutoFlag()
			owner.resetScreenSaverIdle()
			owner.saveState()
		}
	})

	// 空闲时间：自动开启非关闭时显示
	if owner.screenSaverAuto() != screenSaverAutoOff {
		settingsRow(c, m.ScreenSaverIdle(), func() {
			sel := max(slices.Index(screenSaverIdleOptions, owner.screenSaverIdleMinutes()), 0)
			labels := make([]string, len(screenSaverIdleOptions))
			for i, mins := range screenSaverIdleOptions {
				labels[i] = m.ScreenSaverIdleMinutes(mins)
			}
			if segmented(c.Key("ss-idle"), &sel, m.ScreenSaverIdle(), labels...) {
				owner.state.ScreenSaverIdleMinutes = screenSaverIdleOptions[sel]
				owner.resetScreenSaverIdle()
				owner.saveState()
			}
		})
	}

	// 解锁方式：快捷键 / 密码
	settingsRow(c, m.ScreenSaverUnlock(), func() {
		sel := 0
		if owner.screenSaverUnlockMode() == screenSaverUnlockPassword || s.pwdSwitching {
			sel = 1
		}
		if segmented(c.Key("ss-unlock"), &sel, m.ScreenSaverUnlock(), m.ScreenSaverUnlockShortcut(), m.ScreenSaverUnlockPassword()) {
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

	// 全局快捷键提示与跳转按钮
	ui.Row(c.Key("ss-keys-row")).Gap(8).AlignItems(ui.Center).Children(func() {
		keys := owner.keyText("screenSaver")
		var note string
		noteColor := t.TextMuted
		switch {
		case keys == "":
			note = m.ScreenSaverShortcutUnset()
		case s.hotkeyConflict:
			note = m.ScreenSaverShortcutConflict(s.conflictKeys)
			noteColor = t.Danger
		default:
			note = m.ScreenSaverShortcutHint(keys)
		}
		ui.Text(c, note).FontSize(fsSmall).TextColor(noteColor).Grow(1).Shrink(1).LineHeight(1.4)
		if pressable(textButton(c.Key("ss-edit-key"), m.ScreenSaverShortcutEdit())).Clicked() {
			a.settingsTab = "keys"
			a.keyQuery = m.KeysScreenSaverLabel()
		}
	})

	// 密码管理区
	if owner.screenSaverUnlockMode() == screenSaverUnlockPassword && !s.pwdEditing {
		ui.Row(c.Key("ss-pwd-actions")).Gap(8).AlignItems(ui.Center).Children(func() {
			if pressable(textButton(c.Key("ss-pwd-change"), m.ScreenSaverPasswordChange())).Clicked() {
				s.pwdEditing = true
				s.pwdSwitching = false
				s.pwdDraft, s.pwdConfirm, s.pwdErr = "", "", ""
			}
			if pressable(textButton(c.Key("ss-pwd-clear"), m.ScreenSaverPasswordClear())).Clicked() {
				owner.state.ScreenSaverPasswordSalt = ""
				owner.state.ScreenSaverPasswordHash = ""
				owner.state.ScreenSaverUnlock = screenSaverUnlockShortcut
				s.pwdEditing, s.pwdSwitching, s.pwdDraft, s.pwdConfirm, s.pwdErr = false, false, "", "", ""
				owner.saveState()
			}
		})
	}
	if s.pwdEditing {
		owner.screenSaverPasswordForm(c)
	}
}

func (a *app) screenSaverPasswordForm(c *ui.Context) {
	owner := a.windowOwner()
	s := &owner.screenSaver
	m := L(c)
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

	ui.Column(c.Key("ss-pwd-form")).Gap(8).Padding(12).Radius(rControl).Background(colors(t).wash).Children(func() {
		ui.Row(c.Key("ss-pwd-inputs")).Gap(8).Children(func() {
			ui.Column(c).Grow(1).Shrink(1).Children(func() {
				in1 := fieldInput(c.Key("ss-pwd-new"), &s.pwdDraft, m.ScreenSaverPasswordNew()).Password().InputMethod(false)
				if in1.Changed() {
					s.pwdErr = ""
				}
				if in1.Submitted() {
					submit()
				}
			})
			ui.Column(c).Grow(1).Shrink(1).Children(func() {
				in2 := fieldInput(c.Key("ss-pwd-confirm"), &s.pwdConfirm, m.ScreenSaverPasswordConfirm()).Password().InputMethod(false)
				if in2.Changed() {
					s.pwdErr = ""
				}
				if in2.Submitted() {
					submit()
				}
			})
		})
		if s.pwdErr != "" {
			ui.Text(c.Key("ss-pwd-err"), s.pwdErr).FontSize(fsSmall).TextColor(t.Danger)
		}
		ui.Row(c.Key("ss-pwd-btns")).Gap(8).Justify(ui.End).Children(func() {
			if pressable(textButton(c.Key("ss-pwd-cancel"), m.CommonCancel())).Clicked() {
				s.pwdEditing, s.pwdSwitching, s.pwdDraft, s.pwdConfirm, s.pwdErr = false, false, "", "", ""
			}
			if pressable(accentButton(c.Key("ss-pwd-save"), m.CommonSave())).Clicked() {
				submit()
			}
		})
	})
}
