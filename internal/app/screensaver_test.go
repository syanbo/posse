package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type fakeShield struct {
	id                int64
	nativeID          uint32
	bounds            mygo.Rectangle
	shown             int
	ignoreMouse       bool
	contentProtection bool
	closed            bool
	onActivity        func(bool)
}

func (f *fakeShield) SetBounds(r mygo.Rectangle)  { f.bounds = r }
func (f *fakeShield) ShowInactive()               { f.shown++ }
func (f *fakeShield) SetIgnoreMouseEvents(v bool) { f.ignoreMouse = v }
func (f *fakeShield) SetContentProtection(v bool) { f.contentProtection = v }
func (f *fakeShield) NativeWindowID() uint32      { return f.nativeID }
func (f *fakeShield) Close()                      { f.closed = true }

func newTestScreenSaverApp(t *testing.T, now *time.Time) *app {
	t.Helper()
	a := &app{
		home:         t.TempDir(),
		activeTerm:   map[string]string{},
		sectionsOpen: map[string]*bool{},
		lastStatus:   map[string]string{},
		fontSize:     defaultFontSize,
		editorSize:   defaultEditorFontSize,
		loaded:       true,
		daemon:       daemonStatus{Awake: &awakeStatus{Mode: "display", Active: true}},
	}
	// 等待异步 ui.json 落盘协程结束再让 t.TempDir() 清理，防止与目录删除竞态。
	t.Cleanup(flushUIStateSaves)
	a.screenSaver.nowFn = func() time.Time { return *now }
	a.screenSaver.isDarwinFn = func() bool { return true }
	a.screenSaver.hasModalFn = func() bool { return false }
	a.screenSaver.displaysFn = func() []screenSaverDisplay {
		return []screenSaverDisplay{
			{ID: 1, Bounds: mygo.Rectangle{X: 0, Y: 0, Width: 1728, Height: 1117}, ScaleFactor: 2, Primary: true},
			{ID: 2, Bounds: mygo.Rectangle{X: -1920, Y: 0, Width: 1920, Height: 1080}, ScaleFactor: 1},
		}
	}
	a.screenSaver.cursorFn = func() mygo.Point { return mygo.Point{X: 500, Y: 500} }
	a.screenSaver.appActiveFn = func() bool { return true }
	a.screenSaver.newShieldFn = func(d screenSaverDisplay, onActivity func(bool)) shieldWindow {
		return &fakeShield{id: d.ID, nativeID: uint32(1000 + d.ID), bounds: d.Bounds, onActivity: onActivity}
	}
	a.screenSaver.openPanelFn = func(screenSaverDisplay) {}
	a.screenSaver.closePanelFn = func() {}
	a.screenSaver.presentationFn = func(bool) {}
	a.screenSaver.hideCursorFn = func(bool) {}
	a.screenSaver.focusPanelFn = func() { a.screenSaver.panelFocused = true }
	a.screenSaver.postMainFn = func(fn func()) { fn() }
	a.resetScreenSaverIdle()
	return a
}

func TestScreenSaverPasswordHash(t *testing.T) {
	salt1, hash1, err := hashScreenSaverPassword("secret123")
	if err != nil {
		t.Fatalf("hash failed: %v", err)
	}
	salt2, hash2, err := hashScreenSaverPassword("secret123")
	if err != nil {
		t.Fatalf("second hash failed: %v", err)
	}
	if salt1 == salt2 || hash1 == hash2 {
		t.Fatalf("expected unique random salt per hash")
	}
	if !verifyScreenSaverPassword("secret123", salt1, hash1) {
		t.Fatalf("expected correct password to verify")
	}
	if verifyScreenSaverPassword("wrong", salt1, hash1) {
		t.Fatalf("expected wrong password to fail")
	}
	if verifyScreenSaverPassword("", salt1, hash1) {
		t.Fatalf("expected empty password to fail")
	}
	if verifyScreenSaverPassword("secret123", "!!!bad-base64!!!", hash1) {
		t.Fatalf("expected malformed salt to fail")
	}

	// 损坏凭据（非法 Base64 或非 16/32 字节长度）必须被拒绝并安全回退快捷键模式
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)
	a.state.ScreenSaverUnlock = screenSaverUnlockPassword
	a.state.ScreenSaverPasswordSalt = base64.StdEncoding.EncodeToString([]byte("short"))
	a.state.ScreenSaverPasswordHash = base64.StdEncoding.EncodeToString([]byte("short-hash"))
	if a.screenSaverHasPassword() {
		t.Fatalf("corrupt salt/hash length must not count as valid password")
	}
	if got := a.screenSaverUnlockMode(); got != screenSaverUnlockShortcut {
		t.Fatalf("unlock mode with corrupt credentials = %q, want shortcut", got)
	}
	a.startScreenSaver()
	if a.screenSaver.unlock != screenSaverUnlockShortcut {
		t.Fatalf("started screen saver unlock = %q, want shortcut fallback", a.screenSaver.unlock)
	}
}

func TestScreenSaverHotkeyLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)

	var registered []string
	var unregistered []string
	var presCalls []bool
	a.screenSaver.presentationFn = func(on bool) { presCalls = append(presCalls, on) }
	a.screenSaver.registerHotkeyFn = func(acc string, _ func()) error {
		registered = append(registered, acc)
		return nil
	}
	a.screenSaver.unregisterFn = func(acc string) {
		unregistered = append(unregistered, acc)
	}

	a.syncGlobalShortcuts()
	if len(registered) != 1 || registered[0] != "Super+Ctrl+Alt+l" {
		t.Fatalf("unexpected registered hotkeys: %v", registered)
	}
	if a.screenSaver.hotkeyConflict {
		t.Fatalf("unexpected hotkey conflict")
	}

	// 未开启屏保时正在录制快捷键：忽略全局热键
	a.keyRec = &keyRecording{id: "screenSaver", idx: 0}
	a.handleScreenSaverHotkey()
	if a.screenSaverActive() {
		t.Fatalf("hotkey should be ignored while recording shortcut")
	}

	// 从菜单手动开启屏保时自动结束录制，不阻断后续解锁
	a.startScreenSaver()
	if !a.screenSaverActive() {
		t.Fatalf("expected manual start to activate screen saver")
	}
	if a.keyRec != nil {
		t.Fatalf("expected manual start to clear keyRec")
	}
	now = now.Add(time.Second)
	a.handleScreenSaverHotkey()
	if a.screenSaverActive() {
		t.Fatalf("expected hotkey to unlock after clearing keyRec")
	}

	// 存在应用级模态对话框时延后开启，不盖住模态窗
	a.screenSaver.hasModalFn = func() bool { return true }
	now = now.Add(time.Second)
	a.startScreenSaver()
	if a.screenSaverActive() {
		t.Fatalf("must not activate screen saver while modal window is open")
	}
	a.screenSaver.hasModalFn = func() bool { return false }

	// 正常热键开启 + 300ms 防抖 + 解锁
	presCalls = nil
	now = now.Add(time.Second)
	a.handleScreenSaverHotkey()
	if !a.screenSaverActive() {
		t.Fatalf("expected screen saver to activate")
	}
	if len(presCalls) != 1 || !presCalls[0] {
		t.Fatalf("expected presentation(true), got %v", presCalls)
	}

	now = now.Add(150 * time.Millisecond)
	a.handleScreenSaverHotkey()
	if !a.screenSaverActive() {
		t.Fatalf("expected debounce to keep screen saver active")
	}

	now = now.Add(250 * time.Millisecond)
	a.handleScreenSaverHotkey()
	if a.screenSaverActive() {
		t.Fatalf("expected shortcut mode hotkey to unlock")
	}
	if len(presCalls) != 2 || presCalls[1] {
		t.Fatalf("expected presentation(false) on stop, got %v", presCalls)
	}

	// 密码模式下按全局快捷键不解锁，只拉焦点并续期唤醒
	salt, hash, err := hashScreenSaverPassword("pass42")
	if err != nil {
		t.Fatal(err)
	}
	a.state.ScreenSaverUnlock = screenSaverUnlockPassword
	a.state.ScreenSaverPasswordSalt = salt
	a.state.ScreenSaverPasswordHash = hash
	now = now.Add(time.Second)
	a.handleScreenSaverHotkey()
	if !a.screenSaverActive() || a.screenSaver.unlock != screenSaverUnlockPassword {
		t.Fatalf("expected password mode screen saver active")
	}
	a.screenSaver.panelFocused = false
	now = now.Add(time.Second)
	a.handleScreenSaverHotkey()
	if !a.screenSaverActive() {
		t.Fatalf("password mode must not unlock via shortcut")
	}
	if !a.screenSaver.panelFocused {
		t.Fatalf("expected hotkey in password mode to focus panel")
	}

	// 外部软件占用热键时记为冲突但不崩溃
	a.screenSaver.registerHotkeyFn = func(string, func()) error { return errors.New("in use") }
	a.syncGlobalShortcuts()
	if !a.screenSaver.hotkeyConflict || a.screenSaver.conflictKeys == "" {
		t.Fatalf("expected conflict flag and key label")
	}
	if len(unregistered) == 0 {
		t.Fatalf("expected old global hotkey to be unregistered on resync")
	}
}

func TestScreenSaverIdleAutoStart(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)
	idle := 10 * time.Minute
	a.screenSaver.idleFn = func() time.Duration { return idle }

	// 默认关闭不触发
	now = now.Add(10 * time.Minute)
	a.checkScreenSaverIdle()
	if a.screenSaverActive() {
		t.Fatalf("auto=off must not start screen saver")
	}

	// 仅亮屏时：auto 档不触发
	a.state.ScreenSaverAuto = screenSaverAutoDisplay
	a.state.ScreenSaverIdleMinutes = 5
	a.daemon.Awake = &awakeStatus{Mode: "auto", Active: true}
	a.checkScreenSaverIdle()
	if a.screenSaverActive() {
		t.Fatalf("auto=display must not start when awake mode is auto")
	}

	// 手机正在看桌面时跳过自动触发
	a.daemon.Awake = &awakeStatus{Mode: "display", Active: true}
	a.daemon.DeskViewer = "iPhone"
	a.checkScreenSaverIdle()
	if a.screenSaverActive() {
		t.Fatalf("must skip auto-start while mobile desk viewer is connected")
	}
	a.daemon.DeskViewer = ""

	// 亮屏档且有效空闲满 5 分钟触发
	a.checkScreenSaverIdle()
	if !a.screenSaverActive() {
		t.Fatalf("expected auto-start when display awake and idle >= 5m")
	}

	// 系统锁屏自动收起软件屏保
	a.onSystemLockScreen(true)
	if a.screenSaverActive() {
		t.Fatalf("expected system lock to dismiss software screen saver")
	}

	// Touch ID / Apple Watch 无键鼠解锁：系统 IdleTime 仍是 10 分钟，解锁瞬间不能二次误触发
	a.onSystemLockScreen(false)
	a.checkScreenSaverIdle()
	if a.screenSaverActive() {
		t.Fatalf("must not auto-start immediately after biometric unlock")
	}

	// 锁屏复位后再过满 5 分钟才再次自动触发
	now = now.Add(5 * time.Minute)
	a.checkScreenSaverIdle()
	if !a.screenSaverActive() {
		t.Fatalf("expected auto-start after 5m since unlock reset")
	}
	a.stopScreenSaver()

	// 查看远端主机期间：实时核实本机 DeskViewer 状态（有手机连入跳过，断开后开启）
	a.screenSaver.showingRemoteFn = func() bool { return true }
	a.daemon.DeskViewer = "" // 本机缓存为空但实际已有手机连入
	done := make(chan struct{}, 2)
	snap := localDaemonSnapshot{DeskViewer: "iPhone-Live", AwakeMode: "display", HasAwake: true}
	a.screenSaver.probeLocalStatusFn = func(context.Context) (localDaemonSnapshot, bool) {
		return snap, true
	}
	a.screenSaver.postMainFn = func(fn func()) {
		fn()
		done <- struct{}{}
	}
	now = now.Add(6 * time.Minute)
	a.checkScreenSaverIdle()
	<-done
	if a.screenSaverActive() {
		t.Fatalf("remote view must skip auto-start when live local probe reports DeskViewer")
	}

	// 远端视图下手机断开后（即使旧缓存曾有 DeskViewer），实时核实后应开启
	a.daemon.DeskViewer = "stale-iPhone"
	snap.DeskViewer = ""
	a.checkScreenSaverIdle()
	<-done
	if !a.screenSaverActive() {
		t.Fatalf("remote view must auto-start after live local probe shows DeskViewer disconnected")
	}
	a.stopScreenSaver()

	// 远端主机视图下兜底读本机 awake.json
	if err := os.WriteFile(filepath.Join(a.home, "awake.json"), []byte(`{"mode":"display"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a.daemon.Awake = nil
	if got := a.localAwakeMode(); got != "display" {
		t.Fatalf("localAwakeMode fallback = %q, want display", got)
	}
}

func TestScreenSaverDisplayReorderAndRemoval(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)
	created := map[int64]*fakeShield{}
	createCount := 0
	a.screenSaver.newShieldFn = func(d screenSaverDisplay, onActivity func(bool)) shieldWindow {
		createCount++
		f := &fakeShield{id: d.ID, bounds: d.Bounds, onActivity: onActivity}
		created[d.ID] = f
		return f
	}
	a.screenSaver.displaysFn = func() []screenSaverDisplay {
		return []screenSaverDisplay{
			{ID: 10, Bounds: mygo.Rectangle{X: 0, Y: 0, Width: 1728, Height: 1117}, ScaleFactor: 2, Primary: true},
			{ID: 20, Bounds: mygo.Rectangle{X: 1728, Y: 0, Width: 1920, Height: 1080}, ScaleFactor: 1},
			{ID: 30, Bounds: mygo.Rectangle{X: -1920, Y: 0, Width: 1920, Height: 1080}, ScaleFactor: 1},
		}
	}

	a.startScreenSaver()
	if createCount != 3 || len(a.screenSaver.shields) != 3 {
		t.Fatalf("expected 3 shields created, got createCount=%d len=%d", createCount, len(a.screenSaver.shields))
	}

	// 仅 WorkArea 变更（Bounds/ScaleFactor 不变）：不新建、不关闭
	a.onScreenSaverDisplaysChanged()
	if createCount != 3 || created[10].closed || created[20].closed || created[30].closed {
		t.Fatalf("unchanged displays must not recreate or close shields")
	}

	// 互换主副屏顺序并移除中间屏 20：[10, 20, 30] -> [30, 10]
	a.screenSaver.displaysFn = func() []screenSaverDisplay {
		return []screenSaverDisplay{
			{ID: 30, Bounds: mygo.Rectangle{X: 0, Y: 0, Width: 1920, Height: 1080}, ScaleFactor: 1, Primary: true},
			{ID: 10, Bounds: mygo.Rectangle{X: 1920, Y: 0, Width: 1728, Height: 1117}, ScaleFactor: 2},
		}
	}
	a.onScreenSaverDisplaysChanged()
	if createCount != 3 {
		t.Fatalf("reordering existing displays should reuse shields without recreating, createCount=%d", createCount)
	}
	if !created[20].closed {
		t.Fatalf("removed middle display 20 must be closed")
	}
	if created[10].closed || created[30].closed {
		t.Fatalf("retained displays 10 and 30 must remain open")
	}
	if created[10].bounds.X != 1920 || created[30].bounds.X != 0 {
		t.Fatalf("reused shields must update bounds: 10=%+v 30=%+v", created[10].bounds, created[30].bounds)
	}

	// 触发 30 号屏交互，浮窗应精准落到 30 号屏而非错位到 10 号屏
	created[30].onActivity(true)
	if a.screenSaver.panelDisplayID != 30 {
		t.Fatalf("panelDisplayID = %d, want 30", a.screenSaver.panelDisplayID)
	}
	created[10].onActivity(true)
	if a.screenSaver.panelDisplayID != 10 {
		t.Fatalf("panelDisplayID = %d, want 10", a.screenSaver.panelDisplayID)
	}

	// 副屏负坐标下的浮窗居中与边界夹紧
	neg := mygo.Rectangle{X: -1920, Y: -200, Width: 1920, Height: 1080}
	r := screenSaverPanelBounds(neg, mygo.Point{X: 24, Y: -16})
	if r.X < neg.X || r.Y < neg.Y || r.X+r.Width > neg.X+neg.Width || r.Y+r.Height > neg.Y+neg.Height {
		t.Fatalf("panel bounds out of negative display: %+v not inside %+v", r, neg)
	}
}

func TestScreenSaverPanelUI(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 15, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)
	a.state.ScreenSaverStyle = screenSaverStyleClock
	a.handleScreenSaverHotkey()

	tt := newTester(a.buildScreenSaverPanel, 480, 240)
	tt.Frame()

	// 点阵时钟（含秒）、快捷键提示与本地解锁按钮
	clockRect, ok := tt.Find("20:15:00")
	if !ok {
		t.Fatalf("expected dot clock label 20:15:00")
	}
	if !tt.HasText("⌃⌥⌘L") || !tt.HasText("解锁") {
		t.Fatalf("expected shortcut hint and local unlock button, got %v", tt.Texts())
	}

	// 静默未唤醒态与唤醒态时钟几何坐标完全一致，无上下抖动
	a.screenSaver.wakeUntil = now.Add(-time.Second)
	tt.Frame()
	if idleRect, ok := tt.Find("20:15:00"); !ok || idleRect != clockRect {
		t.Fatalf("clock shifted between awake (%+v) and idle (%+v)", clockRect, idleRect)
	}
	a.screenSaver.wakeUntil = now.Add(screenSaverWakeHint)
	tt.Frame()

	// 窗口内快捷键同样遵守 300ms 防抖
	now = now.Add(100 * time.Millisecond)
	tt.Key(ui.Cmd|ui.Alt|ui.Ctrl, ui.KeyL)
	tt.Frame()
	if !a.screenSaverActive() {
		t.Fatalf("window shortcut inside 300ms debounce must not unlock")
	}

	// 超过 300ms 后点击本地「解锁」按钮可可靠退出（兜底外部应用截走全局热键）
	now = now.Add(400 * time.Millisecond)
	if err := tt.Click("解锁"); err != nil {
		t.Fatalf("click local unlock button: %v", err)
	}
	tt.Frame()
	if a.screenSaverActive() {
		t.Fatalf("expected local unlock button to dismiss screen saver")
	}

	// 清空快捷键后提示并支持 Esc 解锁
	a.setKeys("screenSaver", nil)
	now = now.Add(time.Second)
	a.startScreenSaver()
	tt.Frame()
	if !tt.HasText("⎋") {
		t.Fatalf("expected Esc hint when shortcut cleared, got %v", tt.Texts())
	}
	now = now.Add(time.Second)
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if a.screenSaverActive() {
		t.Fatalf("expected Esc to unlock when shortcut cleared")
	}

	// 密码模式：不显示本地解锁按钮，且具备真焦点守卫；切换焦点、打字、报错与跨整分钟均不抖动
	salt, hash, err := hashScreenSaverPassword("open99")
	if err != nil {
		t.Fatal(err)
	}
	a.state.ScreenSaverUnlock = screenSaverUnlockPassword
	a.state.ScreenSaverPasswordSalt = salt
	a.state.ScreenSaverPasswordHash = hash
	now = now.Add(time.Second)
	a.startScreenSaver()
	a.screenSaver.panelFocused = false
	tt.Frame()
	if tt.HasText("解锁") {
		t.Fatalf("password mode must not show local unlock button")
	}
	if !strings.Contains(strings.Join(tt.Texts(), " "), "点击屏幕") {
		t.Fatalf("expected focus guard prompt when unfocused, got %v", tt.Texts())
	}
	if unfocusedRect, ok := tt.Find("20:15:03"); !ok || unfocusedRect != clockRect {
		t.Fatalf("clock shifted in unfocused password guard: got %+v want %+v", unfocusedRect, clockRect)
	}

	// 拿到真焦点后显示密码框：输错提示，点右侧提交按钮或回车输对解锁；全过程时钟与防烧屏偏移零抖动
	a.screenSaver.panelFocused = true
	a.screenSaver.focusInput = true
	a.markDirty()
	tt.Frame()
	if focusedRect, ok := tt.Find("20:15:03"); !ok || focusedRect != clockRect {
		t.Fatalf("clock shifted when password input focused: got %+v want %+v", focusedRect, clockRect)
	}
	driftBefore := a.screenSaver.clockDriftStep
	tt.Type("bad")
	tt.Frame()
	if typingRect, ok := tt.Find("20:15:03"); !ok || typingRect != clockRect {
		t.Fatalf("clock shifted while typing password: got %+v want %+v", typingRect, clockRect)
	}
	// 输入密码期间跳秒、跨整分钟只更新时刻数字，不触发防烧屏窗口偏移且时钟几何零抖动
	now = now.Add(time.Second)
	a.screenSaver.wakeUntil = now.Add(screenSaverWakePassword)
	tt.Advance(time.Second)
	if nextSecRect, ok := tt.Find("20:15:04"); !ok || nextSecRect != clockRect {
		t.Fatalf("clock shifted on second tick during password entry: got %+v want %+v", nextSecRect, clockRect)
	}
	now = now.Add(time.Minute)
	a.screenSaver.wakeUntil = now.Add(screenSaverWakePassword)
	tt.Advance(time.Minute)
	if a.screenSaver.clockDriftStep != driftBefore {
		t.Fatalf("clock drifted during active password entry: %d -> %d", driftBefore, a.screenSaver.clockDriftStep)
	}
	if nextMinRect, ok := tt.Find("20:16:04"); !ok || nextMinRect != clockRect {
		t.Fatalf("clock shifted on minute rollover during password entry: got %+v want %+v", nextMinRect, clockRect)
	}
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !a.screenSaverActive() || !tt.HasText("密码不正确") {
		t.Fatalf("expected wrong password error, active=%v texts=%v", a.screenSaverActive(), tt.Texts())
	}
	if errRect, ok := tt.Find("20:16:04"); !ok || errRect != clockRect {
		t.Fatalf("clock shifted on wrong password error: got %+v want %+v", errRect, clockRect)
	}

	tt.Type("open99")
	tt.Frame()
	if err := tt.Click("解锁"); err != nil {
		t.Fatalf("click submit arrow button: %v", err)
	}
	tt.Frame()
	if a.screenSaverActive() {
		t.Fatalf("expected submit button with correct password to unlock")
	}
}

func TestScreenSaverSettingsUI(t *testing.T) {
	now := time.Date(2026, 12, 3, 20, 0, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)

	a.openSettingsRoute(settingsRouteNotify)
	tt := newTester(func() {
		c := ui.Current()
		c.SetTheme(posseTheme(true))
		a.settingsWindowView()
	}, settingsWindowWidth, settingsWindowHeight)
	tt.Frame()

	if !tt.HasText("隐私屏保") || !tt.HasText("手机解锁后保持遮屏") || !tt.HasText("断开后锁回系统锁屏") {
		t.Fatalf("expected reorganized screen saver section in settings, got %v", tt.Texts())
	}
	if !a.screenSaverRemoteUnlock() || a.screenSaverRelockOnDisconnect() {
		t.Fatalf("unexpected remote unlock defaults: shield=%v relock=%v", a.screenSaverRemoteUnlock(), a.screenSaverRelockOnDisconnect())
	}

	// 滚到「本机解锁方式」区域，切到独立密码模式时未设密码：展开设密表单，但不直接落盘为 password 模式
	tt.Scroll(ui.Point{X: 560, Y: 400}, 0, 320)
	tt.Frame()
	if err := tt.Click("独立密码"); err != nil {
		t.Fatalf("click password unlock: %v", err)
	}
	tt.Frame()
	if !a.screenSaver.pwdEditing || a.state.ScreenSaverUnlock == screenSaverUnlockPassword {
		t.Fatalf("expected inline password form without switching unlock mode yet")
	}
	tt.Scroll(ui.Point{X: 560, Y: 400}, 0, 260)
	tt.Frame()

	// 两次密码不一致报错
	a.screenSaver.pwdDraft = "abc123"
	a.screenSaver.pwdConfirm = "xyz789"
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click save: %v", err)
	}
	tt.Frame()
	if !tt.HasText("两次输入的密码不一致") {
		t.Fatalf("expected mismatch error, got %v", tt.Texts())
	}

	// 报错行展开后会把下方按钮继续往下推，再滚到底部后再点保存
	tt.Scroll(ui.Point{X: 560, Y: 400}, 0, 120)
	tt.Frame()

	// 一致时保存盐+哈希并切为密码模式
	a.screenSaver.pwdConfirm = "abc123"
	if err := tt.Click("保存"); err != nil {
		t.Fatalf("click save: %v", err)
	}
	tt.Frame()
	if a.state.ScreenSaverUnlock != screenSaverUnlockPassword || !a.screenSaverHasPassword() {
		t.Fatalf("expected password mode saved with hash")
	}
	if a.screenSaver.pwdDraft != "" || a.screenSaver.pwdConfirm != "" {
		t.Fatalf("expected draft fields cleared after save")
	}

	// 清除密码回退快捷键模式
	if err := tt.Click("清除密码"); err != nil {
		t.Fatalf("click clear password: %v", err)
	}
	tt.Frame()
	if a.state.ScreenSaverUnlock != screenSaverUnlockShortcut || a.screenSaverHasPassword() {
		t.Fatalf("expected clearing password to revert to shortcut unlock")
	}
}

func saveTestPNG(t *testing.T, path string, tt *ui.Tester) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, tt.Image()); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
}

func TestPreviewScreenSaver(t *testing.T) {
	dir := os.Getenv("POSSE_PREVIEW_DIR")
	if dir == "" {
		t.Skip("POSSE_PREVIEW_DIR not set")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 3, 20, 48, 35, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)
	salt, hash, err := hashScreenSaverPassword("preview123")
	if err != nil {
		t.Fatal(err)
	}
	a.state.ScreenSaverStyle = screenSaverStyleClock
	a.state.ScreenSaverAuto = screenSaverAutoDisplay
	a.state.ScreenSaverUnlock = screenSaverUnlockPassword
	a.state.ScreenSaverPasswordSalt = salt
	a.state.ScreenSaverPasswordHash = hash

	// 1. 屏保浮窗（极简时钟 + 已输入密码态）
	a.startScreenSaver()
	a.screenSaver.panelFocused = true
	a.screenSaver.input = "123456"
	tt1 := newTester(a.buildScreenSaverPanel, 480, 240)
	tt1.Frame()
	saveTestPNG(t, filepath.Join(dir, "screensaver-panel-filled.png"), tt1)

	// 2. 屏保浮窗（极简时钟 + 空输入占位态）
	a.screenSaver.input = ""
	a.screenSaver.inputErr = ""
	tt1.Frame()
	saveTestPNG(t, filepath.Join(dir, "screensaver-panel-empty.png"), tt1)

	// 3. 屏保浮窗（极简时钟 + 密码错误态）
	a.screenSaver.inputErr = "密码不正确"
	tt1.Frame()
	saveTestPNG(t, filepath.Join(dir, "screensaver-panel-error.png"), tt1)

	// 4. 屏保浮窗（纯黑 + 密码输入态）
	a.screenSaver.style = screenSaverStyleBlack
	a.screenSaver.input = "123456"
	a.screenSaver.inputErr = ""
	tt1.Frame()
	saveTestPNG(t, filepath.Join(dir, "screensaver-panel-black.png"), tt1)

	// 5. 屏保浮窗（快捷键解锁态）
	a.screenSaver.style = screenSaverStyleClock
	a.screenSaver.unlock = screenSaverUnlockShortcut
	tt1.Frame()
	saveTestPNG(t, filepath.Join(dir, "screensaver-panel-shortcut.png"), tt1)

	// 6. 屏保浮窗（点阵时钟秒变化中段过渡态：35 -> 36，140ms）
	now = now.Add(time.Second)
	tt1.Frame()
	now = now.Add(dotClockMorphDuration / 2)
	tt1.Frame()
	saveTestPNG(t, filepath.Join(dir, "screensaver-panel-morph.png"), tt1)

	// 2. 设置页隐私屏保卡片
	a.stopScreenSaver()
	tt2 := newTester(func() {
		c := ui.Current()
		c.SetTheme(posseTheme(true))
		ui.Column().Style(s.Grow(1), s.Background(s.Palette.Background), s.Padding(20)).Children(func() {
			a.screenSaverSection()
		})
	}, 640, 680)
	tt2.Frame()
	saveTestPNG(t, filepath.Join(dir, "screensaver-settings.png"), tt2)
}

func TestScreenSaverDeskPassthrough(t *testing.T) {
	now := time.Date(2026, 12, 4, 3, 0, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)

	var presCalls []bool
	var notifyCalls []bool
	var occludedCalls []bool
	var panelPassthroughCalls []bool
	var synced [][]uint32
	a.screenSaver.presentationFn = func(on bool) { presCalls = append(presCalls, on) }
	a.screenSaver.notifySuppressedFn = func(on bool) { notifyCalls = append(notifyCalls, on) }
	a.screenSaver.drawWhenOccludedFn = func(on bool) { occludedCalls = append(occludedCalls, on) }
	a.screenSaver.setPanelPassthroughFn = func(v bool) { panelPassthroughCalls = append(panelPassthroughCalls, v) }
	a.screenSaver.syncExcludeFn = func(ids []uint32) error {
		synced = append(synced, ids)
		return nil
	}

	// 1. 先开屏保，再连上手机看桌面：电脑保持黑屏，遮罩切换鼠标穿透、放开菜单栏与 Dock、开启遮挡绘制、通知抑制保持开启
	a.startScreenSaver()
	if !a.screenSaverActive() || a.screenSaver.passthrough {
		t.Fatalf("expected active non-passthrough saver")
	}
	if len(synced) != 1 || !slices.Equal(synced[0], []uint32{1001, 1002}) {
		t.Fatalf("initial synced windows = %v, want [[1001 1002]]", synced)
	}
	if len(notifyCalls) == 0 || !notifyCalls[len(notifyCalls)-1] {
		t.Fatalf("notify suppression should be active, got %v", notifyCalls)
	}
	for _, w := range a.screenSaver.shields {
		if w.(*fakeShield).ignoreMouse {
			t.Fatalf("shield should intercept mouse before phone watches")
		}
	}

	a.syncScreenSaverDeskViewer("iPhone 16 Pro")
	if !a.screenSaverActive() || !a.screenSaver.passthrough || !a.screenSaverPassthrough() {
		t.Fatalf("expected saver to stay active in passthrough mode")
	}
	for _, w := range a.screenSaver.shields {
		if !w.(*fakeShield).ignoreMouse {
			t.Fatalf("shield should ignore mouse during phone viewing")
		}
	}
	if len(presCalls) < 2 || presCalls[len(presCalls)-1] {
		t.Fatalf("presentation should be released during passthrough, got %v", presCalls)
	}
	if !notifyCalls[len(notifyCalls)-1] {
		t.Fatalf("notify suppression must remain active during passthrough, got %v", notifyCalls)
	}
	if len(occludedCalls) == 0 || !occludedCalls[len(occludedCalls)-1] {
		t.Fatalf("drawWhenOccluded should be enabled during passthrough, got %v", occludedCalls)
	}
	if len(panelPassthroughCalls) == 0 || !panelPassthroughCalls[len(panelPassthroughCalls)-1] {
		t.Fatalf("panel should enter passthrough, got %v", panelPassthroughCalls)
	}

	// 常驻进程重启（PID 变化）强制重报当前排除窗口
	a.onLocalDaemonPid(100)
	prevSynced := len(synced)
	a.onLocalDaemonPid(200)
	if len(synced) != prevSynced+1 || !slices.Equal(synced[len(synced)-1], []uint32{1001, 1002}) {
		t.Fatalf("daemon pid change should re-sync excluded windows, got %v", synced)
	}

	// 穿透期间热插拔新增一块屏，新黑底窗直接穿透且重新上报窗口 ID
	a.screenSaver.displaysFn = func() []screenSaverDisplay {
		return []screenSaverDisplay{
			{ID: 1, Bounds: mygo.Rectangle{X: 0, Y: 0, Width: 1728, Height: 1117}, Primary: true},
			{ID: 3, Bounds: mygo.Rectangle{X: 1728, Y: 0, Width: 1920, Height: 1080}},
		}
	}
	a.onScreenSaverDisplaysChanged()
	if sh3, ok := a.screenSaver.shields[3].(*fakeShield); !ok || !sh3.ignoreMouse {
		t.Fatalf("hotplugged shield should inherit passthrough=true")
	}
	if !slices.Equal(synced[len(synced)-1], []uint32{1001, 1003}) {
		t.Fatalf("hotplug synced windows = %v, want [1001 1003]", synced[len(synced)-1])
	}

	// 2. 手机退出看桌面后，屏保保持开启并恢复拦截鼠标与 presentation
	a.syncScreenSaverDeskViewer("")
	if !a.screenSaverActive() || a.screenSaver.passthrough {
		t.Fatalf("expected saver to remain active and exit passthrough")
	}
	for _, w := range a.screenSaver.shields {
		if w.(*fakeShield).ignoreMouse {
			t.Fatalf("shield should restore mouse interception after phone disconnects")
		}
	}
	if !presCalls[len(presCalls)-1] {
		t.Fatalf("presentation should be re-enabled after phone disconnects, got %v", presCalls)
	}

	// 3. 退出屏保清空排除列表并解除通知抑制
	a.stopScreenSaver()
	if len(synced[len(synced)-1]) != 0 {
		t.Fatalf("stop should clear excluded windows, got %v", synced[len(synced)-1])
	}
	if notifyCalls[len(notifyCalls)-1] {
		t.Fatalf("stop should clear notify suppression, got %v", notifyCalls)
	}

	// 4. 手机已在看桌面时手动开启屏保（密码模式）：冻结凭据、按全局快捷键临时恢复遮罩拦截并唤出密码框，
	// 20 秒后由定时 tick 不依赖重绘自动回落穿透态
	salt, hash, err := hashScreenSaverPassword("pass123")
	if err != nil {
		t.Fatal(err)
	}
	a.state.ScreenSaverUnlock = screenSaverUnlockPassword
	a.state.ScreenSaverPasswordSalt = salt
	a.state.ScreenSaverPasswordHash = hash
	a.daemon.DeskViewer = "iPhone 16 Pro"
	presBefore := len(presCalls)
	a.startScreenSaver()
	if !a.screenSaverActive() || !a.screenSaver.passthrough {
		t.Fatalf("starting saver while watching should enter passthrough immediately")
	}
	if len(presCalls) != presBefore {
		t.Fatalf("starting saver in passthrough should not enable presentation, got %v", presCalls[presBefore:])
	}
	// 活动期间清空 settings 中的密码凭据，不影响当前冻结快照解锁
	a.state.ScreenSaverPasswordSalt = ""
	a.state.ScreenSaverPasswordHash = ""

	// 穿透态下未唤起本地解锁时，底窗活动保持静默不抢焦点也不移动浮窗
	a.onScreenSaverShieldActivity(3, true)
	if a.screenSaver.panelDisplayID != 1 {
		t.Fatalf("passthrough shield activity should not move panel, got display %d", a.screenSaver.panelDisplayID)
	}

	now = now.Add(time.Second)
	a.handleScreenSaverHotkey()
	if !a.screenSaver.localUnlocking || panelPassthroughCalls[len(panelPassthroughCalls)-1] {
		t.Fatalf("hotkey in password passthrough should wake local unlock panel")
	}
	for _, w := range a.screenSaver.shields {
		if w.(*fakeShield).ignoreMouse {
			t.Fatalf("shields should temporarily intercept mouse during local password entry")
		}
	}
	// 本地解锁期间点击另一块屏的遮罩窗，应把密码浮窗移到该屏
	a.onScreenSaverShieldActivity(3, true)
	if a.screenSaver.panelDisplayID != 3 {
		t.Fatalf("clicking another display during localUnlocking should move panel to display 3, got %d", a.screenSaver.panelDisplayID)
	}
	// 超过 20 秒后，无需浮窗重绘，由 onScreenSaverTick 直接回落穿透态
	now = now.Add(screenSaverWakePassword + time.Second)
	a.onScreenSaverTick()
	if a.screenSaver.localUnlocking || !panelPassthroughCalls[len(panelPassthroughCalls)-1] {
		t.Fatalf("expired local unlock should return panel to passthrough via tick")
	}
	for _, w := range a.screenSaver.shields {
		if !w.(*fakeShield).ignoreMouse {
			t.Fatalf("shields should resume passthrough after local unlock expires")
		}
	}

	// 使用冻结的原密码依然可以可靠解锁
	now = now.Add(time.Second)
	a.handleScreenSaverHotkey()
	a.screenSaver.input = "pass123"
	a.submitScreenSaverPassword(appL())
	if a.screenSaverActive() {
		t.Fatalf("frozen password snapshot should unlock even after settings credentials cleared")
	}

	// 5. 12 小时制点阵时钟：保留中文上午/下午与英文 AM/PM，9:59:59 与 10:00:00 固定 41 列宽不抖动
	c9, r9, _ := buildDotClockMatrix("9:59:59 AM")
	c10, r10, _ := buildDotClockMatrix("10:00:00 AM")
	if c9 != 41 || c10 != 41 || r9 != 9 || r10 != 9 {
		t.Fatalf("12h dot matrix dimensions changed: 9h=%dx%d 10h=%dx%d", c9, r9, c10, r10)
	}
	if d, p := splitDotClockText("上午3:04:05"); d != "3:04:05" || p != "上午" {
		t.Fatalf("splitDotClockText zh AM = (%q, %q)", d, p)
	}
	if d, p := splitDotClockText("下午3:04:05"); d != "3:04:05" || p != "下午" {
		t.Fatalf("splitDotClockText zh PM = (%q, %q)", d, p)
	}
}

func TestDotClockSecondMorph(t *testing.T) {
	now := time.Date(2026, 12, 4, 20, 48, 35, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)
	a.state.ScreenSaverStyle = screenSaverStyleClock
	a.startScreenSaver()

	tt := newTester(a.buildScreenSaverPanel, 480, 240)
	tt.Frame()
	// 首次展示不触发历史残影过渡
	if !a.screenSaver.dotMorphStart.IsZero() {
		t.Fatalf("initial dot clock render must not morph from empty state")
	}
	imgBefore := tt.Image()

	// 秒数从 35 切到 36：在 t=0 应启动过渡，中段（140ms）与前后稳态均存在像素差异
	now = now.Add(time.Second)
	tt.Advance(time.Second)
	if !a.screenSaver.dotMorphStart.Equal(now) {
		t.Fatalf("dotMorphStart = %v, want %v", a.screenSaver.dotMorphStart, now)
	}
	if len(a.screenSaver.dotPrevLight) != len(a.screenSaver.dotCacheLit) {
		t.Fatalf("dotPrevLight len = %d, want %d", len(a.screenSaver.dotPrevLight), len(a.screenSaver.dotCacheLit))
	}

	now = now.Add(dotClockMorphDuration / 2)
	tt.Advance(dotClockMorphDuration / 2)
	imgMid := tt.Image()
	prog, anim := dotClockMorphProgress(a.screenSaver.dotMorphStart, now, false)
	if !anim || prog <= 0.4 || prog >= 0.6 {
		t.Fatalf("midpoint morph progress = (%v, %v), want animating near 0.5", prog, anim)
	}

	now = now.Add(dotClockMorphDuration)
	tt.Advance(dotClockMorphDuration)
	imgAfter := tt.Image()
	if progEnd, animEnd := dotClockMorphProgress(a.screenSaver.dotMorphStart, now, false); animEnd || progEnd != 1 {
		t.Fatalf("finished morph progress = (%v, %v), want (1, false)", progEnd, animEnd)
	}

	if bytes.Equal(imgBefore.Pix, imgMid.Pix) || bytes.Equal(imgMid.Pix, imgAfter.Pix) || bytes.Equal(imgBefore.Pix, imgAfter.Pix) {
		t.Fatalf("expected distinct pixels across before / mid-morph / after frames")
	}

	// 开启系统减少动态效果后直接跳切，不启动过渡动画
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	now = now.Add(time.Second)
	tt.Advance(time.Second)
	if !a.screenSaver.dotMorphStart.IsZero() {
		t.Fatalf("ReduceMotion must skip dot clock morph animation")
	}
}

func TestScreenSaverRemoteUnlockShield(t *testing.T) {
	now := time.Date(2026, 12, 7, 21, 0, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)

	var presCalls []bool
	var synced [][]uint32
	var lockCalls int
	lockOK := true
	a.screenSaver.presentationFn = func(on bool) { presCalls = append(presCalls, on) }
	a.screenSaver.syncExcludeFn = func(ids []uint32) error {
		synced = append(synced, ids)
		return nil
	}
	a.screenSaver.lockSystemFn = func() bool {
		lockCalls++
		return lockOK
	}

	// 1. 默认行为：系统锁屏 -> 手机发密码预垫黑窗 -> 系统解锁确认 -> 手机断开后保留隐私屏保且不锁系统
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 10})
	if !a.screenSaverActive() || !a.screenSaver.passthrough || !a.screenSaver.remoteUnlockArmed || !a.screenSaver.remoteUnlockSession {
		t.Fatalf("expected pre-armed passthrough shield on remote unlock attempt")
	}
	if !a.screenSaver.tickActive.Load() {
		t.Fatalf("tickActive should be enabled while remoteUnlockArmed")
	}
	if len(presCalls) != 0 {
		t.Fatalf("pre-armed passthrough should not enable presentation, got %v", presCalls)
	}
	if len(synced) == 0 || !slices.Equal(synced[len(synced)-1], []uint32{1001, 1002}) {
		t.Fatalf("expected shield windows synced immediately, got %v", synced)
	}

	// P1-1 回归：旧轮询在预垫期间携带空 viewer 到达时不得误拆预垫黑窗
	a.syncScreenSaverDeskViewerFromPoll("", 9)
	if !a.screenSaverActive() || !a.screenSaver.remoteUnlockArmed {
		t.Fatalf("stale poll must not tear down pre-armed shield")
	}

	a.onSystemLockScreen(false)
	if !a.screenSaverActive() || !a.screenSaver.passthrough || a.screenSaver.remoteUnlockArmed || !a.screenSaver.remoteUnlockSession {
		t.Fatalf("expected confirmed passthrough shield after macOS unlock")
	}

	// P2-1 回归：系统已解锁后晚到的 password_typed 不得倒置 s.deskLocked 或重开预垫
	a.onDeskLocalEvent(deskLocalEvent{Event: "password_typed", Viewer: "iPhone 16 Pro", Locked: true, Seq: 11})
	if a.screenSaver.deskLocked || a.screenSaver.remoteUnlockArmed {
		t.Fatalf("late password_typed must not flip deskLocked or re-arm shield")
	}

	// P1-1 回归：手机仍在观看时旧轮询空 viewer 不得误断开
	a.syncScreenSaverDeskViewerFromPoll("", 9)
	if !a.screenSaverActive() || !a.screenSaver.passthrough || lockCalls != 0 {
		t.Fatalf("stale poll during active viewing must be ignored")
	}

	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "", Locked: false, Seq: 12})
	if !a.screenSaverActive() || a.screenSaver.passthrough || lockCalls != 0 {
		t.Fatalf("disconnect with default settings should keep privacy shield without relocking macOS (active=%v passthrough=%v lockCalls=%d)",
			a.screenSaverActive(), a.screenSaver.passthrough, lockCalls)
	}
	if len(presCalls) == 0 || !presCalls[len(presCalls)-1] {
		t.Fatalf("disconnect should restore shield presentation, got %v", presCalls)
	}
	a.stopScreenSaver()

	// P1-5 回归：手机刚断开但 owner.daemon.DeskViewer 仍滞后非空时，本机手动开启屏保必须为非穿透态
	a.daemon.DeskViewer = "iPhone 16 Pro"
	a.startScreenSaver()
	if !a.screenSaverActive() || a.screenSaver.passthrough {
		t.Fatalf("manual start after realtime disconnect must not inherit stale daemon.DeskViewer")
	}
	a.stopScreenSaver()
	a.daemon.DeskViewer = ""

	// 2. 开启「断开后锁回系统锁屏」：先调用 SACLockScreenImmediate 同时保持遮罩拦截防闪现，待系统锁屏回调收起
	a.state.ScreenSaverRelockOnDisconnect = true
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 20})
	a.onSystemLockScreen(false)
	// P1-1 回归：观看中旧轮询携带空 viewer 绝不误调 SACLockScreenImmediate
	a.syncScreenSaverDeskViewerFromPoll("", 15)
	if lockCalls != 0 || !a.screenSaver.passthrough {
		t.Fatalf("stale poll must not trigger relock during active session, lockCalls=%d", lockCalls)
	}
	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "", Locked: false, Seq: 21})
	if lockCalls != 1 || !a.screenSaverActive() || a.screenSaver.passthrough {
		t.Fatalf("relock should keep non-passthrough shield until onSystemLockScreen(true), active=%v passthrough=%v lockCalls=%d",
			a.screenSaverActive(), a.screenSaver.passthrough, lockCalls)
	}
	a.onSystemLockScreen(true)
	if a.screenSaverActive() {
		t.Fatalf("onSystemLockScreen(true) should close shield cleanly after relock")
	}

	// P1-4 回归：SACLockScreenImmediate 失败时 Fail-Closed 保持非穿透隐私屏保遮挡
	lockOK = false
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 30})
	a.onSystemLockScreen(false)
	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "", Locked: false, Seq: 31})
	if lockCalls != 2 || !a.screenSaverActive() || a.screenSaver.passthrough {
		t.Fatalf("failed relock must Fail-Closed and keep non-passthrough shield, active=%v passthrough=%v lockCalls=%d",
			a.screenSaverActive(), a.screenSaver.passthrough, lockCalls)
	}
	a.stopScreenSaver()
	lockOK = true

	// 3. 若本机已提前解除隐私屏保，手机断开时不应再锁回系统
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 40})
	a.onSystemLockScreen(false)
	a.stopScreenSaver()
	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "", Locked: false, Seq: 41})
	if lockCalls != 2 {
		t.Fatalf("local unlock before disconnect must cancel system relock, lockCalls=%d", lockCalls)
	}

	// 4. 密码输错未解锁：password_typed 把确认窗口收紧至 2 秒；重试 unlock_attempt 会续期；超时自动收起
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 50})
	a.onDeskLocalEvent(deskLocalEvent{Event: "password_typed", Viewer: "iPhone 16 Pro", Locked: true, Seq: 51})
	now = now.Add(screenSaverRemoteUnlockConfirmWindow + 100*time.Millisecond)
	a.onScreenSaverTick()
	if a.screenSaverActive() || lockCalls != 2 {
		t.Fatalf("tightened password_typed window should expire quickly on wrong password, active=%v lockCalls=%d", a.screenSaverActive(), lockCalls)
	}

	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 52})
	now = now.Add(screenSaverRemoteUnlockArmTimeout - time.Second)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 53})
	now = now.Add(2 * time.Second)
	a.onScreenSaverTick()
	if !a.screenSaverActive() || !a.screenSaver.remoteUnlockArmed {
		t.Fatalf("retry attempt should extend pre-arm deadline")
	}
	now = now.Add(screenSaverRemoteUnlockArmTimeout)
	a.onScreenSaverTick()
	if a.screenSaverActive() || lockCalls != 2 {
		t.Fatalf("expired pre-arm should stop cleanly without relock, active=%v lockCalls=%d", a.screenSaverActive(), lockCalls)
	}

	// 5. 预垫期间手机在解锁前断开：自动收起遮罩且不触发系统重锁
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 60})
	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "", Locked: false, Seq: 61})
	if a.screenSaverActive() || lockCalls != 2 {
		t.Fatalf("disconnect before unlock should disarm cleanly, active=%v lockCalls=%d", a.screenSaverActive(), lockCalls)
	}

	// 6. 本机 Touch ID 亲自解锁（无手机密码事件）：不自动盖黑屏，断开也不锁系统
	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "iPhone 16 Pro", Locked: true, Seq: 70})
	a.onSystemLockScreen(false)
	if a.screenSaverActive() {
		t.Fatalf("local Touch ID unlock must not trigger remote-unlock shield")
	}
	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "", Locked: false, Seq: 71})
	if lockCalls != 2 {
		t.Fatalf("disconnect after local unlock must not relock macOS, lockCalls=%d", lockCalls)
	}

	// 7. 临时常驻进程失联：复位 deskSubConnected/deskSeq、退出穿透恢复拦截但不误锁系统；重连 snapshot 重报空排除列表
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 80})
	a.onSystemLockScreen(false)
	a.onScreenSaverDaemonLost()
	if !a.screenSaverActive() || a.screenSaver.passthrough || a.screenSaver.deskSubConnected || lockCalls != 2 {
		t.Fatalf("daemon loss should reset subscription and keep non-passthrough shield without relocking macOS")
	}
	a.stopScreenSaver()
	prevSyncs := len(synced)
	a.onDeskLocalEvent(deskLocalEvent{Event: "snapshot", Viewer: "", Locked: false, Seq: 1})
	if len(synced) <= prevSyncs || len(synced[len(synced)-1]) != 0 {
		t.Fatalf("snapshot reconnect should force-sync empty excluded windows, got %v", synced[prevSyncs:])
	}

	// 8. 正在查看远端主机时本机锁屏被手机远程解锁，同样自动预垫并在解锁后保持遮罩
	a.screenSaver.showingRemoteFn = func() bool { return true }
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 2})
	a.onSystemLockScreen(false)
	if !a.screenSaverActive() || !a.screenSaver.passthrough || a.screenSaver.remoteUnlockArmed {
		t.Fatalf("remote unlock should shield local displays even while viewing a remote host")
	}
	a.stopScreenSaver()
	a.screenSaver.showingRemoteFn = nil

	// 9. P1-5 回归：实时订阅已知手机正在看桌面，即使 daemon.DeskViewer 滞后为空，空闲也不得误启屏保
	a.state.ScreenSaverAuto = screenSaverAutoAlways
	a.state.ScreenSaverIdleMinutes = 3
	a.screenSaver.idleFn = func() time.Duration { return 5 * time.Minute }
	a.screenSaver.resetAt = now.Add(-5 * time.Minute)
	a.daemon.DeskViewer = ""
	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "iPhone 16 Pro", Locked: false, Seq: 3})
	a.checkScreenSaverIdle()
	if a.screenSaverActive() {
		t.Fatalf("idle auto-start must skip when realtime s.deskViewer is non-empty")
	}
	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "", Locked: false, Seq: 4})

	// 10. 关闭「手机解锁后保持遮屏」：锁屏下收到远程密码事件不触发遮罩
	a.state.ScreenSaverRemoteUnlockOff = true
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone 16 Pro", Locked: true, Seq: 5})
	if a.screenSaverActive() {
		t.Fatalf("disabled remote-unlock shielding must not activate shield")
	}
}

func TestScreenSaverPassthroughAuxWindowsAndMenu(t *testing.T) {
	now := time.Date(2026, 12, 9, 8, 30, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)
	a.mainUpdate = func(fn func()) { fn() }

	var hideCalls int
	var restoreCalls []bool
	var menuBlocking []bool
	a.screenSaver.hideAuxFn = func() { hideCalls++ }
	a.screenSaver.restoreAuxFn = func(inactive bool) { restoreCalls = append(restoreCalls, inactive) }
	a.screenSaver.syncMenuFn = func(blocking bool) { menuBlocking = append(menuBlocking, blocking) }

	// 1. 非穿透开启屏保：隐藏辅助窗口、切换拦截菜单、外部打开被拒绝
	a.startScreenSaver()
	if !a.screenSaverBlocking() {
		t.Fatalf("expected screenSaverBlocking=true in non-passthrough mode")
	}
	if hideCalls != 1 {
		t.Fatalf("hideCalls = %d, want 1", hideCalls)
	}
	if !slices.Equal(menuBlocking, []bool{true}) {
		t.Fatalf("menuBlocking = %v, want [true]", menuBlocking)
	}
	if _, err := a.openExternalItems(context.Background(), nil, openSourceCLI, false); err == nil || !strings.Contains(err.Error(), "screen saver is active") {
		t.Fatalf("expected openExternalItems blocked in non-passthrough, got %v", err)
	}

	// 2. 手机连上进入穿透态：不抢焦点恢复辅助窗口、恢复完整菜单、放行外部打开与终端焦点恢复
	a.syncScreenSaverDeskViewer("iPhone Duo")
	if a.screenSaverBlocking() {
		t.Fatalf("expected screenSaverBlocking=false in passthrough mode")
	}
	if !slices.Equal(restoreCalls, []bool{true}) {
		t.Fatalf("restoreCalls = %v, want [true]", restoreCalls)
	}
	if !slices.Equal(menuBlocking, []bool{true, false}) {
		t.Fatalf("menuBlocking = %v, want [true false]", menuBlocking)
	}
	if _, err := a.openExternalItems(context.Background(), nil, openSourceCLI, false); err != nil {
		t.Fatalf("expected openExternalItems allowed in passthrough, got %v", err)
	}

	// 3. 穿透期间本地按热键唤起密码框：菜单切回拦截态，但不隐藏远端正在看的辅助窗口
	salt, hash, err := hashScreenSaverPassword("pass123")
	if err != nil {
		t.Fatal(err)
	}
	a.screenSaver.unlock = screenSaverUnlockPassword
	a.screenSaver.salt = salt
	a.screenSaver.hash = hash
	now = now.Add(time.Second)
	a.handleScreenSaverHotkey()
	if !a.screenSaverBlocking() {
		t.Fatalf("expected screenSaverBlocking=true during localUnlocking")
	}
	if hideCalls != 1 {
		t.Fatalf("localUnlocking must not hide aux windows while phone is watching, hideCalls=%d", hideCalls)
	}
	if !slices.Equal(menuBlocking, []bool{true, false, true}) {
		t.Fatalf("menuBlocking = %v, want [true false true]", menuBlocking)
	}

	// 4. 本地密码框超时回落穿透态：恢复完整菜单并静默放回期间可能挂起的辅助窗口
	now = now.Add(screenSaverWakePassword + time.Second)
	a.onScreenSaverTick()
	if a.screenSaverBlocking() {
		t.Fatalf("expected screenSaverBlocking=false after localUnlocking expires")
	}
	if !slices.Equal(restoreCalls, []bool{true, true}) {
		t.Fatalf("restoreCalls = %v, want [true true]", restoreCalls)
	}
	if !slices.Equal(menuBlocking, []bool{true, false, true, false}) {
		t.Fatalf("menuBlocking = %v, want [true false true false]", menuBlocking)
	}

	// 5. 手机断开退出穿透态：重新隐藏辅助窗口并切回拦截菜单
	a.syncScreenSaverDeskViewer("")
	if !a.screenSaverBlocking() {
		t.Fatalf("expected screenSaverBlocking=true after phone disconnects")
	}
	if hideCalls != 2 {
		t.Fatalf("hideCalls = %d, want 2", hideCalls)
	}
	if !slices.Equal(menuBlocking, []bool{true, false, true, false, true}) {
		t.Fatalf("menuBlocking = %v, want [true false true false true]", menuBlocking)
	}

	// 6. 退出屏保：正常恢复辅助窗口与完整菜单
	a.stopScreenSaver()
	if a.screenSaverBlocking() {
		t.Fatalf("expected screenSaverBlocking=false after stop")
	}
	if !slices.Equal(restoreCalls, []bool{true, true, false}) {
		t.Fatalf("restoreCalls = %v, want [true true false]", restoreCalls)
	}
	if !slices.Equal(menuBlocking, []bool{true, false, true, false, true, false}) {
		t.Fatalf("menuBlocking = %v, want [true false true false true false]", menuBlocking)
	}

	// 7. 手机已在看桌面时开启屏保（直接进入穿透态）：不隐藏已有辅助窗口，菜单保持完整
	a.daemon.DeskViewer = "iPhone Duo"
	hideBefore := hideCalls
	a.startScreenSaver()
	if a.screenSaverBlocking() {
		t.Fatalf("starting saver while phone watching must not block aux windows or menu")
	}
	if hideCalls != hideBefore {
		t.Fatalf("starting saver in passthrough must not hide aux windows, hideCalls=%d want %d", hideCalls, hideBefore)
	}
	if menuBlocking[len(menuBlocking)-1] {
		t.Fatalf("starting saver in passthrough must keep full menu, got %v", menuBlocking)
	}

	// 8. P1 回归：穿透期间由 buildScreenSaverPanel 帧渲染抢先命中超时，必须同样恢复菜单与挂起辅助窗口
	a.screenSaver.unlock = screenSaverUnlockPassword
	a.screenSaver.salt = salt
	a.screenSaver.hash = hash
	now = now.Add(time.Second)
	a.handleScreenSaverHotkey()
	if !a.screenSaverBlocking() || !menuBlocking[len(menuBlocking)-1] {
		t.Fatalf("expected localUnlocking blocking menu before panel timeout")
	}
	panelTT := newTester(a.buildScreenSaverPanel, 480, 240)
	panelTT.Frame()
	restoreBefore := len(restoreCalls)
	menuBefore := len(menuBlocking)
	now = now.Add(screenSaverWakePassword + time.Second)
	panelTT.Advance(screenSaverWakePassword + time.Second)
	if a.screenSaver.localUnlocking || a.screenSaverBlocking() {
		t.Fatalf("buildScreenSaverPanel timeout should return to passthrough")
	}
	if len(restoreCalls) != restoreBefore+1 || !restoreCalls[len(restoreCalls)-1] {
		t.Fatalf("buildScreenSaverPanel timeout should restore aux windows inactive, got %v", restoreCalls[restoreBefore:])
	}
	if len(menuBlocking) != menuBefore+1 || menuBlocking[len(menuBlocking)-1] {
		t.Fatalf("buildScreenSaverPanel timeout should restore full menu, got %v", menuBlocking[menuBefore:])
	}
	// 随后 1s tick 到来应为幂等空操作，不重复回调
	a.onScreenSaverTick()
	if len(restoreCalls) != restoreBefore+1 || len(menuBlocking) != menuBefore+1 {
		t.Fatalf("subsequent tick after panel timeout must be idempotent")
	}

	// 9. P2 回归：主窗口在穿透屏保期间切到远端主机视图时同步开启 tickActive
	if a.screenSaver.tickActive.Load() {
		t.Fatalf("expected tickActive=false on local view with ScreenSaverAuto=off")
	}
	views := newHostViews(a)
	remoteApp := &app{activeTerm: map[string]string{}, sectionsOpen: map[string]*bool{}, lastStatus: map[string]string{}}
	views.add("remote-1", remoteApp)
	views.target = remoteApp
	views.show("remote-1")
	if !a.screenSaver.tickActive.Load() {
		t.Fatalf("switching to remote host view during active saver must enable tickActive")
	}
	views.target = a
	views.show(localHostID)
	if a.screenSaver.tickActive.Load() {
		t.Fatalf("switching back to local host view should disable tickActive")
	}

	// 10. 常驻进程失联 Fail-Closed：立刻隐藏辅助窗口并切回拦截菜单
	hideBefore = hideCalls
	menuBefore = len(menuBlocking)
	a.onScreenSaverDaemonLost()
	if !a.screenSaverBlocking() {
		t.Fatalf("daemon loss must fail closed into blocking mode")
	}
	if hideCalls != hideBefore+1 {
		t.Fatalf("daemon loss should hide aux windows, hideCalls=%d want %d", hideCalls, hideBefore+1)
	}
	if len(menuBlocking) != menuBefore+1 || !menuBlocking[len(menuBlocking)-1] {
		t.Fatalf("daemon loss should restore blocking menu, got %v", menuBlocking[menuBefore:])
	}
}

// 远程穿透态下遮罩窗必须开启 ContentProtection（NSWindowSharingNone），让飞书/微信/系统截图穿透黑屏采到真实桌面；
// 退回纯本机锁屏时自动关闭，保证本地防窥 Fail-Closed。
func TestScreenSaverContentProtectionFollowsPassthrough(t *testing.T) {
	now := time.Date(2026, 12, 20, 19, 30, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)
	a.mainUpdate = func(fn func()) { fn() }

	displays := []screenSaverDisplay{
		{ID: 1, Bounds: mygo.Rectangle{Width: 1440, Height: 900}, ScaleFactor: 2, Primary: true},
	}
	a.screenSaver.displaysFn = func() []screenSaverDisplay { return displays }
	shields := map[int64]*fakeShield{}
	a.screenSaver.newShieldFn = func(d screenSaverDisplay, onActivity func(bool)) shieldWindow {
		f := &fakeShield{id: d.ID, nativeID: uint32(100 + d.ID), bounds: d.Bounds, onActivity: onActivity}
		shields[d.ID] = f
		return f
	}

	// 1. 纯本机锁屏启动：不设 ContentProtection
	a.startScreenSaver()
	if shields[1] == nil || shields[1].contentProtection {
		t.Fatalf("local screensaver should keep contentProtection=false, got %+v", shields[1])
	}

	// 2. 手机远程连入进入穿透态：动态开启 ContentProtection，允许第三方截图工具穿透黑屏
	a.syncScreenSaverDeskViewer("iPad Pro")
	if !shields[1].contentProtection {
		t.Fatalf("passthrough mode must enable contentProtection=true on shields")
	}

	// 3. 穿透态下新接外接显示器：新创建的遮罩窗也同步开启 ContentProtection
	displays = append(displays, screenSaverDisplay{ID: 2, Bounds: mygo.Rectangle{X: 1440, Width: 2560, Height: 1440}, ScaleFactor: 2})
	a.onScreenSaverDisplaysChanged()
	if shields[2] == nil || !shields[2].contentProtection {
		t.Fatalf("newly plugged display shield in passthrough must enable contentProtection=true, got %+v", shields[2])
	}

	// 4. 手机断开退出穿透态：全部遮罩恢复 contentProtection=false
	a.syncScreenSaverDeskViewer("")
	if shields[1].contentProtection || shields[2].contentProtection {
		t.Fatalf("exiting passthrough must restore contentProtection=false on all shields")
	}
	a.stopScreenSaver()

	// 5. 手机解锁系统锁屏自动预垫黑窗：创建窗口初始参数即开启 ContentProtection
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPad Pro", Locked: true, Seq: 1})
	if shields[1] == nil || !shields[1].contentProtection {
		t.Fatalf("remote-unlock pre-armed shield must start with contentProtection=true")
	}
	if opts := screenSaverWindowOptions(displays[0].Bounds, 0, true); !opts.ContentProtection {
		t.Fatalf("screenSaverWindowOptions(..., true) must set ContentProtection=true")
	}
	if opts := screenSaverWindowOptions(displays[0].Bounds, 0, false); opts.ContentProtection {
		t.Fatalf("screenSaverWindowOptions(..., false) must set ContentProtection=false")
	}
}

// 手机远程桌面开关屏幕保护：收到 shield_on 时直接进入穿透保护态并开启 ContentProtection，收到 shield_off 时关闭遮罩。
func TestScreenSaverRemoteShieldEvents(t *testing.T) {
	now := time.Date(2026, 12, 20, 20, 0, 0, 0, time.Local)
	a := newTestScreenSaverApp(t, &now)
	a.mainUpdate = func(fn func()) { fn() }

	displays := []screenSaverDisplay{
		{ID: 1, Bounds: mygo.Rectangle{Width: 1440, Height: 900}, ScaleFactor: 2, Primary: true},
	}
	a.screenSaver.displaysFn = func() []screenSaverDisplay { return displays }
	var shield *fakeShield
	a.screenSaver.newShieldFn = func(d screenSaverDisplay, onActivity func(bool)) shieldWindow {
		shield = &fakeShield{id: d.ID, nativeID: 501, bounds: d.Bounds, onActivity: onActivity}
		return shield
	}
	var synced [][]uint32
	a.screenSaver.syncExcludeFn = func(ids []uint32) error {
		synced = append(synced, slices.Clone(ids))
		return nil
	}

	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "iPhone", Seq: 1})
	a.onDeskLocalEvent(deskLocalEvent{Event: "shield_on", Viewer: "iPhone", Seq: 2})
	if !a.screenSaverActive() || !a.screenSaver.passthrough {
		t.Fatalf("shield_on must start screensaver in passthrough mode, active=%v passthrough=%v", a.screenSaverActive(), a.screenSaver.passthrough)
	}
	if shield == nil || !shield.contentProtection || !shield.ignoreMouse {
		t.Fatalf("shield_on shield = %+v, want contentProtection=true ignoreMouse=true", shield)
	}
	if len(synced) == 0 || !slices.Equal(synced[len(synced)-1], []uint32{501}) {
		t.Fatalf("shield_on synced windows = %v, want [501]", synced)
	}

	a.onDeskLocalEvent(deskLocalEvent{Event: "shield_off", Viewer: "iPhone", Seq: 3})
	if a.screenSaverActive() {
		t.Fatalf("shield_off must stop active screensaver")
	}
	if len(synced[len(synced)-1]) != 0 {
		t.Fatalf("shield_off must clear excluded windows, got %v", synced[len(synced)-1])
	}

	// 系统锁屏期间收到 shield_on 不得误开遮罩
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "shield_on", Viewer: "iPhone", Locked: true, Seq: 4})
	if a.screenSaverActive() {
		t.Fatalf("shield_on while system locked must not activate screensaver")
	}
	a.onSystemLockScreen(false)

	// 本机已处于非穿透屏保时收到 shield_on：必须切入穿透态并开启 ContentProtection
	a.syncScreenSaverDeskViewer("")
	a.startScreenSaver()
	if !a.screenSaverActive() || a.screenSaver.passthrough || shield.contentProtection {
		t.Fatalf("expected local non-passthrough saver before shield_on")
	}
	a.onDeskLocalEvent(deskLocalEvent{Event: "shield_on", Viewer: "iPhone", Seq: 5})
	if !a.screenSaver.passthrough || !shield.contentProtection || !shield.ignoreMouse {
		t.Fatalf("shield_on over local saver must enter passthrough with contentProtection=true, got passthrough=%v shield=%+v", a.screenSaver.passthrough, shield)
	}
	a.onDeskLocalEvent(deskLocalEvent{Event: "shield_off", Viewer: "iPhone", Seq: 6})

	// 远程密码解锁会话中途关闭屏幕保护后断开连接，仍必须按 RelockOnDisconnect 锁回系统锁屏
	lockCalls := 0
	a.screenSaver.lockSystemFn = func() bool {
		lockCalls++
		return true
	}
	a.state.ScreenSaverRelockOnDisconnect = true
	a.syncScreenSaverDeskViewer("")
	a.onSystemLockScreen(true)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlock_attempt", Viewer: "iPhone", Locked: true, Seq: 7})
	a.onSystemLockScreen(false)
	a.onDeskLocalEvent(deskLocalEvent{Event: "unlocked", Viewer: "iPhone", Locked: false, Seq: 8})
	a.onDeskLocalEvent(deskLocalEvent{Event: "shield_off", Viewer: "iPhone", Seq: 9})
	if a.screenSaverActive() {
		t.Fatalf("expected shield_off to turn off shield mid-session")
	}
	a.onDeskLocalEvent(deskLocalEvent{Event: "viewer", Viewer: "", Seq: 10})
	if lockCalls != 1 {
		t.Fatalf("disconnect after mid-session shield_off must still relock system, lockCalls=%d", lockCalls)
	}
}
