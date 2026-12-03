package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

type fakeShield struct {
	id         int64
	bounds     mygo.Rectangle
	shown      int
	closed     bool
	onActivity func(bool)
}

func (f *fakeShield) SetBounds(r mygo.Rectangle) { f.bounds = r }
func (f *fakeShield) ShowInactive()              { f.shown++ }
func (f *fakeShield) Close()                     { f.closed = true }

func newTestScreenSaverApp(t *testing.T, now *time.Time) *app {
	t.Helper()
	a := &app{
		home:         t.TempDir(),
		activeTerm:   map[string]string{},
		sectionsOpen: map[string]*bool{},
		lastStatus:   map[string]string{},
		lastTask:     map[string]string{},
		diffs:        map[string]*worktreeDiff{},
		fontSize:     defaultFontSize,
		editorSize:   defaultEditorFontSize,
		loaded:       true,
		daemon:       daemonStatus{Awake: &awakeStatus{Mode: "display", Active: true}},
	}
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
		return &fakeShield{id: d.ID, bounds: d.Bounds, onActivity: onActivity}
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

	tt := newTester(a.buildScreenSaverPanel, 420, 240)
	tt.Frame()

	// 极简时钟、快捷键提示与本地解锁按钮
	if !tt.HasText("20:15") {
		t.Fatalf("expected clock time 20:15, got %v", tt.Texts())
	}
	if !tt.HasText("⌃⌥⌘L") || !tt.HasText("解锁") {
		t.Fatalf("expected shortcut hint and local unlock button, got %v", tt.Texts())
	}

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

	// 密码模式：不显示本地解锁按钮，且具备真焦点守卫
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

	// 拿到真焦点后显示密码框：输错提示，点右侧提交按钮或回车输对解锁
	a.screenSaver.panelFocused = true
	a.screenSaver.focusInput = true
	tt.Frame()
	tt.Type("bad")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if !a.screenSaverActive() || !tt.HasText("密码不正确") {
		t.Fatalf("expected wrong password error, active=%v texts=%v", a.screenSaverActive(), tt.Texts())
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

	tt := newTester(func(c *ui.Context) {
		c.SetTheme(posseTheme(true))
		ui.Column(c).Grow(1).Padding(16).Children(func() {
			a.awakeSettings(c)
		})
	}, 640, 720)
	tt.Frame()

	if !tt.HasText("隐私屏保") {
		t.Fatalf("expected screen saver section in settings, got %v", tt.Texts())
	}

	// 切到密码模式时未设密码：展开设密表单，但不直接落盘为 password 模式
	if err := tt.Click("密码"); err != nil {
		t.Fatalf("click password unlock: %v", err)
	}
	tt.Frame()
	if !a.screenSaver.pwdEditing || a.state.ScreenSaverUnlock == screenSaverUnlockPassword {
		t.Fatalf("expected inline password form without switching unlock mode yet")
	}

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
	now := time.Date(2026, 12, 3, 20, 48, 0, 0, time.Local)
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
	tt1 := newTester(a.buildScreenSaverPanel, 420, 240)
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

	// 2. 设置页防休眠与隐私屏保卡片
	a.stopScreenSaver()
	tt2 := newTester(func(c *ui.Context) {
		c.SetTheme(posseTheme(true))
		ui.Column(c).Grow(1).Background(c.Theme().Background).Padding(20).Children(func() {
			a.awakeSettings(c)
		})
	}, 640, 560)
	tt2.Frame()
	saveTestPNG(t, filepath.Join(dir, "screensaver-settings.png"), tt2)
}
