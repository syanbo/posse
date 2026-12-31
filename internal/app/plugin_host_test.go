package app

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/plugin"
	"posse/internal/vt"
	"posse/locales"
)

func TestPluginThemeHotSwitchAndFallback(t *testing.T) {
	t.Cleanup(func() {
		applyPluginThemeSet(nil, nil)
	})

	home := t.TempDir()
	// 安装官方示例 Tokyo Night 主题插件到隔离 POSSE_HOME
	pdir := filepath.Join(plugin.PluginsDir(home), "example.tokyo-night")
	if err := os.MkdirAll(filepath.Join(pdir, "themes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, plugin.ManifestFilename), []byte(`{
  "schemaVersion": 1,
  "id": "example.tokyo-night",
  "name": "Tokyo Night",
  "version": "1.0.0",
  "runtime": {"type": "none"},
  "contributes": {
    "themes": [
      {"id": "tokyo-dark", "name": "Tokyo Dark", "appearance": "dark", "format": "vscode", "path": "themes/dark.json"}
    ]
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "themes", "dark.json"), []byte(`{
  "colors": {
    "editor.background": "#1a1b26",
    "editor.foreground": "#c0caf5",
    "button.background": "#7aa2f7",
    "terminal.background": "#1a1b26",
    "terminal.foreground": "#c0caf5"
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	a := &app{home: home}
	a.state.ThemeDark = "tokyo-dark"
	a.loadPluginsAndThemes()

	dt := posseTheme(true)
	if dt.Background != s.Hex("#1A1B26") {
		t.Fatalf("expected custom dark background #1A1B26, got %+v", dt.Background)
	}
	if dt.Accent != s.Hex("#7AA2F7") {
		t.Fatalf("expected custom dark accent #7AA2F7, got %+v", dt.Accent)
	}
	wc := windowColors(true)
	if wc.Background != (vt.RGB{R: 0x1a, G: 0x1b, B: 0x26}) {
		t.Fatalf("expected windowColors synced with plugin theme, got %+v", wc.Background)
	}
	_, ttDark := terminalThemes()
	if ttDark.Background != s.Hex("#1A1B26") {
		t.Fatalf("expected terminalThemes synced with plugin theme, got %+v", ttDark.Background)
	}

	// 选回不存在的主题 ID 时必须安全无声回退到内置默认主题
	a.state.ThemeDark = "missing-theme"
	a.applyActiveThemes()
	if posseTheme(true).Background == s.Hex("#1A1B26") {
		t.Fatalf("expected fallback to built-in dark theme")
	}
}

func TestPluginSurfaceBufferSafeAfterSHMClose(t *testing.T) {
	const w, h = 16, 16
	ring, err := plugin.CreateSHMRing(t.TempDir(), w*h*4)
	if err != nil {
		t.Fatalf("CreateSHMRing: %v", err)
	}
	raw := make([]byte, w*h*4)
	for i := 0; i < len(raw); i += 4 {
		raw[i], raw[i+1], raw[i+2], raw[i+3] = 10, 20, 30, 255
	}
	if _, err := ring.WriteRGBA(w, h, 0, 1, raw); err != nil {
		t.Fatalf("WriteRGBA: %v", err)
	}

	var buf pluginSurfaceBuffer
	img, meta, ok, err := buf.CopyFromSHM(ring)
	if err != nil || !ok || meta.Width != w || meta.Height != h {
		t.Fatalf("CopyFromSHM = (%v, %+v, %v, %v)", img != nil, meta, ok, err)
	}

	// 立即 munmap 关闭 SHM 后，窗口侧拿到的 Go 堆 *image.RGBA 仍可安全读取且绝不 SIGSEGV
	if err := ring.Close(); err != nil {
		t.Fatalf("ring.Close: %v", err)
	}
	if img.Pix[0] != 10 || img.Pix[1] != 20 || img.Pix[2] != 30 || img.Pix[3] != 255 {
		t.Fatalf("unexpected copied pixel after munmap: %v", img.Pix[:4])
	}
}

func TestPluginAddAndNewScriptFlows(t *testing.T) {
	home := t.TempDir()
	a := &app{home: home}

	// 1. 新建用户脚本（包含自带 shebang + 标题），验证 shebang 仍在第一行且可执行
	a.plugins.scriptDlg = &pluginNewScriptDialog{
		name:  "quick-hi",
		title: "Quick Hi",
		body:  "#!/usr/bin/env bash\nset -euo pipefail\necho \"hello-ui\"\n",
	}
	a.submitNewUserScript()
	if a.plugins.scriptDlg != nil {
		t.Fatalf("expected scriptDlg closed, err=%q", a.plugins.scriptDlg.err)
	}
	if len(a.plugins.scripts) != 1 || a.plugins.scripts[0].Title != "Quick Hi" {
		t.Fatalf("unexpected discovered scripts: %+v", a.plugins.scripts)
	}
	raw, err := os.ReadFile(a.plugins.scripts[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), "#!/usr/bin/env bash\n# @posse.title Quick Hi\n") {
		t.Fatalf("shebang and title header misaligned: %q", string(raw))
	}
	var out bytes.Buffer
	if err := plugin.RunScript(context.Background(), a.plugins.scripts[0], plugin.ScriptRunOptions{
		Home:   home,
		Stdout: &out,
	}); err != nil || strings.TrimSpace(out.String()) != "hello-ui" {
		t.Fatalf("RunScript = (%q, %v)", out.String(), err)
	}

	// 非法文件名保持弹窗打开并给出错误提示
	a.plugins.scriptDlg = &pluginNewScriptDialog{name: "../bad"}
	a.submitNewUserScript()
	if a.plugins.scriptDlg == nil || a.plugins.scriptDlg.err == "" {
		t.Fatalf("expected invalid script name error")
	}
	a.plugins.scriptDlg = nil

	// 2. 创建模板插件（异步 goroutine 完成后自动关闭弹窗并刷新插件列表）
	a.plugins.addDlg = &pluginAddDialog{tab: 2, tmplID: "my-demo-theme", tmplKind: 0}
	a.createPluginTemplate()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if a.plugins.addDlg == nil && len(a.plugins.plugins) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.plugins.addDlg != nil || len(a.plugins.plugins) != 1 || a.plugins.plugins[0].Manifest.ID != "my-demo-theme" {
		t.Fatalf("createPluginTemplate failed: addDlg=%+v plugins=%+v", a.plugins.addDlg, a.plugins.plugins)
	}

	// 3. 本地目录安装另一款插件
	srcDir := filepath.Join(t.TempDir(), "local-cli")
	if err := plugin.InitTemplate(srcDir, "local-cli", "cli"); err != nil {
		t.Fatal(err)
	}
	a.plugins.addDlg = &pluginAddDialog{tab: 0}
	a.installLocalPluginPath(srcDir, true)
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if a.plugins.addDlg == nil && len(a.plugins.plugins) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.plugins.addDlg != nil || len(a.plugins.plugins) != 2 {
		t.Fatalf("installLocalPluginPath failed: addDlg=%+v plugins=%+v", a.plugins.addDlg, a.plugins.plugins)
	}
}

func TestSurfaceInputQueueOrderingAndMoveCoalesce(t *testing.T) {
	s := &pluginSurfaceSession{}
	s.enqueueInput(plugin.SurfaceInput{Kind: "touch", Action: "down", PointerID: 1, X: 10, Y: 10})
	s.enqueueInput(plugin.SurfaceInput{Kind: "touch", Action: "move", PointerID: 1, X: 20, Y: 20})
	s.enqueueInput(plugin.SurfaceInput{Kind: "touch", Action: "move", PointerID: 1, X: 30, Y: 30})
	s.enqueueInput(plugin.SurfaceInput{Kind: "touch", Action: "up", PointerID: 1, X: 30, Y: 30})
	s.enqueueInput(plugin.SurfaceInput{Kind: "key", Key: "enter"})

	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if len(s.inputQueue) != 4 {
		t.Fatalf("expected 4 coalesced inputs, got %d: %+v", len(s.inputQueue), s.inputQueue)
	}
	if s.inputQueue[0].Action != "down" || s.inputQueue[1].Action != "move" || s.inputQueue[1].X != 30 || s.inputQueue[2].Action != "up" || s.inputQueue[3].Kind != "key" {
		t.Fatalf("unexpected input queue order: %+v", s.inputQueue)
	}
}

func TestPluginSurfaceStateUpdatesAndAPKClassification(t *testing.T) {
	a := &app{}
	sess := &pluginSurfaceSession{pluginID: plugin.OfficialAndroid, deviceID: "ser1", sessionID: "and_1"}
	a.pluginDev.docked = sess

	fps58 := 58.0
	audioOn := true
	vol := 75
	audioErr := "audio unavailable"
	needRec := true
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID:             "and_1",
		Ready:                 true,
		FPS:                   &fps58,
		ScreenState:           "off",
		AudioOn:               &audioOn,
		AudioVolume:           &vol,
		AudioError:            &audioErr,
		ClipboardMode:         "send",
		SettingsNeedReconnect: &needRec,
		QualityFallback:       "hardware_fallback_software",
	})
	a.runPending()
	if sess.fps != 58 || sess.screenState != "off" || !sess.audioOn || sess.audioVolume != 75 || sess.audioErr != audioErr || sess.clipboardMode != "send" || !sess.settingsNeedReconnect || sess.qualityFallback == "" {
		t.Fatalf("unexpected surface state after update: %+v", sess)
	}

	// 验证显式 0 FPS 与空 AudioError 能清零旧状态
	fps0 := 0.0
	clearErr := ""
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID:  "and_1",
		FPS:        &fps0,
		AudioError: &clearErr,
	})
	a.runPending()
	if sess.fps != 0 || sess.audioErr != "" {
		t.Fatalf("expected fps=0 and cleared audioErr, got fps=%v audioErr=%q", sess.fps, sess.audioErr)
	}

	// 验证弱网模拟状态同步与关闭清零
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID: "and_1",
		Throttle: &plugin.SurfaceThrottleState{
			Active:      true,
			Preset:      "3g",
			DownKBps:    100,
			UpKBps:      50,
			LatencyMs:   250,
			JitterMs:    50,
			DropPct:     2,
			DownRateBps: 81920,
			UpRateBps:   4096,
			ActiveConns: 3,
		},
	})
	a.runPending()
	if !sess.throttleActive || sess.throttlePreset != "3g" || sess.throttleDownKBps != 100 || sess.throttleConns != 3 {
		t.Fatalf("unexpected throttle state: active=%v preset=%q down=%d conns=%d", sess.throttleActive, sess.throttlePreset, sess.throttleDownKBps, sess.throttleConns)
	}
	if formatThrottleRate(81920) != "80 KB/s" || formatThrottleRate(512) != "512 B/s" {
		t.Fatalf("unexpected formatThrottleRate output")
	}
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID: "and_1",
		Throttle:  &plugin.SurfaceThrottleState{Active: false, Preset: "off"},
	})
	a.runPending()
	if sess.throttleActive || sess.throttlePreset != "off" {
		t.Fatalf("expected throttle cleared, got active=%v preset=%q", sess.throttleActive, sess.throttlePreset)
	}

	if !isAPKFileList([]string{"/tmp/a.apk", "/tmp/b.xapk"}) || isAPKFileList([]string{"/tmp/a.apk", "/tmp/b.png"}) {
		t.Fatal("unexpected isAPKFileList result")
	}
}

func TestSurfaceTextClientAndActionGating(t *testing.T) {
	a := &app{}
	androidRes := plugin.SurfaceOpenResult{
		SupportsClipboard: true,
		Toolbar: []plugin.ToolbarItem{
			{ID: "back"},
			{ID: "home"},
			{ID: "recent"},
			{ID: "clipboard"},
		},
	}
	iosRes := plugin.SurfaceOpenResult{
		Toolbar: []plugin.ToolbarItem{
			{ID: "home"},
			{ID: "screenshot"},
		},
	}
	androidSess := &pluginSurfaceSession{
		pluginID: plugin.OfficialAndroid,
		deviceID: "ser1",
	}
	if !surfaceHasAction(androidRes, "back") || surfaceHasAction(iosRes, "back") || surfaceHasAction(iosRes, "recent") {
		t.Fatalf("unexpected surfaceHasAction gating")
	}

	// 验证控制键与 TextClient 的文字输入、编辑菜单路由
	if got := surfaceControlKeyName(ui.KeyEvent{Key: ui.KeyEnter}); got != "enter" {
		t.Fatalf("surfaceControlKeyName(Enter) = %q, want enter", got)
	}
	if got := surfaceControlKeyName(ui.KeyEvent{Key: ui.KeyA}); got != "" {
		t.Fatalf("surfaceControlKeyName(KeyA) = %q, want empty", got)
	}

	tc := &surfaceTextClient{owner: a, sess: androidSess, res: androidRes}
	tc.InsertText("你好!", false, 0, 0)
	if !tc.Command("copy", false) || !tc.Command("selectAll", true) || !tc.Command("cut", true) || !tc.Command("undo", true) {
		t.Fatalf("expected Edit menu commands to be supported")
	}
	if tc.Command("unknownCommand", false) {
		t.Fatalf("unexpected unknownCommand support")
	}
	iosTC := &surfaceTextClient{owner: a, sess: androidSess, res: iosRes}
	if iosTC.Command("copy", false) || iosTC.Command("paste", false) {
		t.Fatalf("expected iOS without SupportsClipboard to disable copy/paste Edit commands")
	}
	androidSess.inputMu.Lock()
	defer androidSess.inputMu.Unlock()
	if len(androidSess.inputQueue) != 4 {
		t.Fatalf("expected 4 queued inputs, got %d: %+v", len(androidSess.inputQueue), androidSess.inputQueue)
	}
	if androidSess.inputQueue[0].Kind != "text" || androidSess.inputQueue[0].Text != "你好!" {
		t.Fatalf("unexpected InsertText input: %+v", androidSess.inputQueue[0])
	}
	if androidSess.inputQueue[1].Kind != "key" || androidSess.inputQueue[1].Key != "a" || androidSess.inputQueue[1].Mods != uint32(ui.Ctrl) ||
		androidSess.inputQueue[2].Key != "x" || androidSess.inputQueue[3].Key != "z" {
		t.Fatalf("unexpected Edit command inputs: %+v", androidSess.inputQueue[1:])
	}

	// 验证窗口归属隔离（避免主窗与独立窗同时渲染同一弹窗）
	mainWin := &mygo.Window{}
	detachedWin := &mygo.Window{}
	a.win = mainWin
	if !a.pluginDialogBelongsTo(nil, mainWin) || a.pluginDialogBelongsTo(nil, detachedWin) {
		t.Fatalf("nil dialog hostWin should default to main window only")
	}
	if a.pluginDialogBelongsTo(detachedWin, mainWin) || !a.pluginDialogBelongsTo(detachedWin, detachedWin) {
		t.Fatalf("detached dialog hostWin should render on detached window only")
	}

	// 验证重启确认弹窗已纳入主窗口自响应位掩码（bit 22）
	if a.openSelfReactiveDialogsMask()&(1<<22) != 0 {
		t.Fatalf("expected bit 22 clear when rebootSess is nil")
	}
	a.pluginDev.rebootSess = androidSess
	if a.openSelfReactiveDialogsMask()&(1<<22) == 0 {
		t.Fatalf("expected bit 22 set when rebootSess is non-nil")
	}
	a.pluginDev.rebootSess = nil
}

func TestSnappedPluginSurfacePositionAndToggle(t *testing.T) {
	wa := mygo.Rectangle{X: 0, Y: 25, Width: 1728, Height: 1055}

	// 1. 常规窗口：紧贴主窗口右缘且顶部对齐
	x, y := calcSnappedSurfacePos(mygo.Rectangle{X: 100, Y: 80, Width: 1000, Height: 760}, wa, 380, 760)
	if x != 1100 || y != 80 {
		t.Fatalf("normal snap pos = (%d,%d), want (1100,80)", x, y)
	}

	// 2. 主窗口最大化贴近右缘：钳制在工作区右缘内且保持顶部与主窗对齐
	x2, y2 := calcSnappedSurfacePos(mygo.Rectangle{X: 0, Y: 25, Width: 1728, Height: 1055}, wa, 380, 760)
	if x2 != 1728-380 || y2 != 25 {
		t.Fatalf("maximized snap pos = (%d,%d), want (%d,25)", x2, y2, 1728-380)
	}

	// 3. 副屏（负坐标左屏）：仍在副屏工作区内正确对齐
	leftWA := mygo.Rectangle{X: -1920, Y: 0, Width: 1920, Height: 1080}
	x3, y3 := calcSnappedSurfacePos(mygo.Rectangle{X: -1800, Y: 40, Width: 1000, Height: 700}, leftWA, 360, 700)
	if x3 != -800 || y3 != 40 {
		t.Fatalf("secondary display snap pos = (%d,%d), want (-800,40)", x3, y3)
	}

	// 4. 解除吸附与重新吸附切换（多窗互斥仅保留一个吸附窗）
	a := &app{}
	s1 := &pluginSurfaceSession{pluginID: plugin.OfficialAndroid, deviceID: "ser1"}
	s2 := &pluginSurfaceSession{pluginID: plugin.OfficialIOS, deviceID: "udid2"}
	slot1 := &pluginDetachedWindow{snapped: true, sess: s1}
	slot2 := &pluginDetachedWindow{snapped: false, sess: s2}
	s1.detachedWin = slot1
	s2.detachedWin = slot2
	a.pluginDev.detached = []*pluginDetachedWindow{slot1, slot2}

	a.detachPluginSurface(s1)
	if slot1.snapped {
		t.Fatalf("expected detachPluginSurface to unsnap slot1")
	}
	a.dockPluginSurface(s1)
	if !slot1.snapped || slot2.snapped {
		t.Fatalf("expected slot1 snapped and slot2 unsnapped")
	}
	a.dockPluginSurface(s2)
	if slot1.snapped || !slot2.snapped {
		t.Fatalf("expected docking slot2 to unsnap slot1")
	}

	// 5. 设备独立窗不得设置 Parent，避免 macOS 子窗强制盖在主窗上方及跨屏抢切 Space
	snappedOpts := pluginSurfaceWindowOptions("CLS AL30", 360, 760, true, mygo.Rectangle{X: 100, Y: 80, Width: 1000, Height: 760}, wa, "dev:cls", nil)
	if snappedOpts.Parent != nil {
		t.Fatalf("snapped plugin window must not set Parent")
	}
	if snappedOpts.Position == nil || snappedOpts.Position.X != 1100 || snappedOpts.Position.Y != 80 {
		t.Fatalf("snapped plugin window Position = %+v, want (1100,80)", snappedOpts.Position)
	}
	if snappedOpts.StateKey != "" {
		t.Fatalf("snapped plugin window StateKey = %q, want empty", snappedOpts.StateKey)
	}
	freeOpts := pluginSurfaceWindowOptions("CLS AL30", 360, 760, false, mygo.Rectangle{X: 100, Y: 80, Width: 1000, Height: 760}, wa, "dev:cls", nil)
	if freeOpts.Parent != nil {
		t.Fatalf("free plugin window must not set Parent")
	}
	if freeOpts.Position != nil {
		t.Fatalf("free plugin window Position = %+v, want nil", freeOpts.Position)
	}
	if freeOpts.StateKey != "dev:cls" {
		t.Fatalf("free plugin window StateKey = %q, want %q", freeOpts.StateKey, "dev:cls")
	}
}

func TestPrepareSafeLocalFileAndAndroidFilesRoot(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "posse-safe-preview-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tmpDir)

	// 1. 合法临时文件（即使原带 +x 权限）必须被放行并清除执行位为 0600
	good := filepath.Join(tmpDir, "crash.ips")
	if err := os.WriteFile(good, []byte("log"), 0o755); err != nil {
		t.Fatal(err)
	}
	if !prepareSafeLocalFile(good) {
		t.Fatal("expected TempDir regular file to be allowed")
	}
	if fi, err := os.Lstat(good); err != nil || fi.Mode().Perm()&0o111 != 0 {
		t.Fatalf("expected execute bits stripped, got mode=%v err=%v", fi.Mode(), err)
	}

	// 2. 危险后缀（.tool / .term / .dmg / .webloc）必须拦截
	for _, name := range []string{"run.tool", "open.term", "disk.dmg", "link.webloc", "script.sh"} {
		bad := filepath.Join(tmpDir, name)
		if err := os.WriteFile(bad, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if prepareSafeLocalFile(bad) {
			t.Fatalf("expected dangerous file %q to be rejected", name)
		}
	}

	// 3. 符号链接必须拦截
	sym := filepath.Join(tmpDir, "link.txt")
	if err := os.Symlink(good, sym); err != nil {
		t.Fatal(err)
	}
	if prepareSafeLocalFile(sym) {
		t.Fatal("expected symlink preview file to be rejected")
	}

	// 4. 临时目录外的普通文件必须拦截
	if prepareSafeLocalFile("/etc/hosts") {
		t.Fatal("expected file outside TempDir to be rejected")
	}

	// 5. Android 文件弹窗初始目录为 /sdcard，但 filesRoot 必须为 "/"，保障可点击返回上级目录
	a := &app{}
	sess := &pluginSurfaceSession{pluginID: plugin.OfficialAndroid, deviceID: "ser1"}
	a.openPluginToolDialog(sess, "files")
	if a.pluginDev.tool == nil || a.pluginDev.tool.dir != "/sdcard" || a.pluginDev.tool.filesRoot != "/" {
		t.Fatalf("unexpected Android files dialog state: %+v", a.pluginDev.tool)
	}
}

func TestPluginSurfaceAICursorLifecycleAndAutoIdleClear(t *testing.T) {
	origIdle := pluginAIIdleTimeout
	pluginAIIdleTimeout = 120 * time.Millisecond
	t.Cleanup(func() { pluginAIIdleTimeout = origIdle })

	a := &app{}
	sess := &pluginSurfaceSession{
		pluginID:  plugin.OfficialAndroid,
		deviceID:  "ser1",
		sessionID: "and_1",
	}
	a.pluginDev.docked = sess

	// 1. 收到 AI tap 光标：激活 AI 控制态与活跃光标态
	a.onPluginSurfaceCursor(plugin.SurfaceCursor{
		SessionID: "and_1",
		Kind:      "tap",
		X1:        200,
		Y1:        400,
		Width:     576,
		Height:    1280,
	})
	a.runPending()
	if !sess.aiActive || !sess.aiCursorActive || sess.aiCursor == nil {
		t.Fatalf("expected active AI cursor, got active=%v cursorActive=%v cur=%+v", sess.aiActive, sess.aiCursorActive, sess.aiCursor)
	}

	// 2. 超过 activeDur+pluginAIIdleTimeout 无新指令后，自动退出 AI 控制态避免底栏永久残留
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if !sess.aiActive && sess.aiCursor == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if sess.aiActive || sess.aiCursor != nil {
		t.Fatalf("expected AI control to auto-clear after idle timeout, got active=%v cur=%+v", sess.aiActive, sess.aiCursor)
	}

	// 3. 收到 swipe 后用户主动调用 clearAIPointer，必须立即清空并不受旧定时器回写
	a.onPluginSurfaceCursor(plugin.SurfaceCursor{
		SessionID:  "and_1",
		Kind:       "swipe",
		X1:         200,
		Y1:         900,
		X2:         200,
		Y2:         300,
		Width:      576,
		Height:     1280,
		DurationMs: 260,
	})
	a.runPending()
	if !sess.aiActive || !sess.aiCursorActive {
		t.Fatalf("expected active AI swipe cursor")
	}
	sess.clearAIPointer()
	if sess.aiActive || sess.aiCursorActive || sess.aiCursor != nil {
		t.Fatalf("expected clearAIPointer to reset immediately")
	}

	// 4. 仅由 surface.state AIActive=true 开启的状态也必须在空闲后自动释放
	on := true
	a.onPluginSurfaceState(plugin.SurfaceState{SessionID: "and_1", AIActive: &on})
	a.runPending()
	if !sess.aiActive {
		t.Fatalf("expected AIActive=true to activate aiActive")
	}
	deadline = time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if !sess.aiActive {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if sess.aiActive {
		t.Fatalf("expected AIActive=true state to auto-clear after idle timeout")
	}
}

func TestSurfaceThrottlePresetLabel(t *testing.T) {
	m := L()
	cases := []struct {
		in   string
		want string
	}{
		{"", m.DeviceThrottleOff()},
		{"off", m.DeviceThrottleOff()},
		{"4g_weak", m.DeviceThrottlePreset4GWeak()},
		{"3g", m.DeviceThrottlePreset3G()},
		{"edge", "EDGE"},
		{"2g", m.DeviceThrottlePreset2G()},
		{"jitter", m.DeviceThrottlePresetJitter()},
		{"dns", "DNS 3s"},
		{"offline", m.DeviceThrottlePresetOffline()},
		{"custom", m.DeviceThrottlePresetCustom()},
		{"SlowNetworkLTE", "LTE"},
	}
	for _, tc := range cases {
		if got := throttlePresetLabel(m, tc.in); got != tc.want {
			t.Errorf("throttlePresetLabel(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestPluginSettingsStableLayoutAndSignalIsolation(t *testing.T) {
	a := previewApp(t)
	a.home = t.TempDir()
	a.plugins.loaded = true
	a.plugins.updatesChecked = true
	a.plugins.scripts = []plugin.Script{{
		Name:        "check-usage.sh",
		Title:       "Check Usage",
		Description: "Quick summary script",
	}}
	a.openSettingsRoute(settingsRoutePlugins)

	m := locales.In("zh-Hans")
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 720)
	settle(tt)

	scriptsHead, ok := tt.Find(m.PluginsScriptsTitle())
	if !ok {
		t.Fatalf("scripts section title %q not found in %v", m.PluginsScriptsTitle(), tt.Texts())
	}
	baseY := scriptsHead.Y

	assertScriptsStable := func(stage string) {
		t.Helper()
		cur, ok := tt.Find(m.PluginsScriptsTitle())
		if !ok {
			t.Fatalf("[%s] scripts section title missing", stage)
		}
		if math.Abs(float64(cur.Y-baseY)) > 0.5 {
			t.Fatalf("[%s] scripts section shifted vertically: baseY=%v curY=%v (delta=%v)", stage, baseY, cur.Y, cur.Y-baseY)
		}
	}

	// 1. 安装中态：定宽按钮与就地状态文字不引起下方区域垂直位移
	installBtnBefore, ok := tt.Find(m.PluginsInstall())
	if !ok {
		t.Fatalf("install button not found: %v", tt.Texts())
	}
	a.plugins.busyID = plugin.OfficialAndroid
	a.markPluginsDirty()
	settle(tt)
	installingBtn, ok := tt.Find(m.PluginsInstalling())
	if !ok {
		t.Fatalf("installing button not found: %v", tt.Texts())
	}
	if math.Abs(float64(installingBtn.W-installBtnBefore.W)) > 1.0 {
		t.Fatalf("install button width jumped: before=%v after=%v", installBtnBefore.W, installingBtn.W)
	}
	assertScriptsStable("installing")

	// 2. 安装超时报错：就地展示红字与重试/关闭，不往顶部插大卡片，下方零位移
	a.plugins.busyID = ""
	a.plugins.setItemErr(plugin.OfficialAndroid, "网络请求超时，请检查网络或系统代理设置")
	a.markPluginsDirty()
	settle(tt)
	if !tt.HasText("网络请求超时，请检查网络或系统代理设置") || !tt.HasText(m.CommonRetry()) {
		t.Fatalf("inline row error or retry missing: %v", tt.Texts())
	}
	assertScriptsStable("install-error")

	// 点关闭按钮就地清除行错误
	if err := tt.Click(m.CommonClose()); err != nil {
		t.Fatalf("click dismiss row error: %v", err)
	}
	settle(tt)
	if a.plugins.itemErr[plugin.OfficialAndroid] != "" {
		t.Fatalf("expected row error cleared after dismiss, got %q", a.plugins.itemErr[plugin.OfficialAndroid])
	}
	assertScriptsStable("dismiss-error")

	// 3. 官方插件安装完成 + 异步运行态 + 发现新版回填：
	//    原地保持在官方插件分组，右侧固定 2 槽（主按钮「更新」+ ⋯ 菜单），不跨区搬家且下方零位移
	a.plugins.plugins = []plugin.Installed{{
		Manifest: plugin.Manifest{
			SchemaVersion: plugin.CurrentSchemaVersion,
			ID:            plugin.OfficialAndroid,
			Name:          "Android Device & Mirror",
			NameZh:        m.PluginsOfficialAndroidName(),
			DescriptionZh: m.PluginsOfficialAndroidDesc(),
			Version:       "0.2.3",
		},
		Dir:   filepath.Join(plugin.PluginsDir(a.home), plugin.OfficialAndroid),
		State: plugin.EntryState{Enabled: true, Source: "official"},
	}}
	a.plugins.statuses = map[string]plugin.RuntimeStatus{
		plugin.OfficialAndroid: {ID: plugin.OfficialAndroid, Running: true, MemoryKB: 24576},
	}
	a.plugins.updates = map[string]plugin.ReleaseManifest{
		plugin.OfficialAndroid: {ID: plugin.OfficialAndroid, Version: "0.2.6"},
	}
	a.plugins.updateNotice = m.PluginsUpdatesFound(1)
	a.markPluginsDirty()
	settle(tt)
	if !tt.HasText(m.PluginsUpdate()) || !tt.HasText(m.PluginsUpdateAvailable("0.2.6")) {
		t.Fatalf("expected Plan A update button & badge: %v", tt.Texts())
	}
	if tt.HasText(m.PluginsStop()) || tt.HasText(m.PluginsRemove()) {
		t.Fatalf("stop/remove should be tucked inside overflow menu, not inline: %v", tt.Texts())
	}
	assertScriptsStable("installed-running-with-update")

	// 4. 运行脚本状态与输出就地展示在脚本区标题栏，零垂直位移
	a.plugins.runningScript = "check-usage.sh"
	a.markPluginsDirty()
	settle(tt)
	if !tt.HasText(m.PluginsRunningScript()) {
		t.Fatalf("expected running script button label: %v", tt.Texts())
	}
	assertScriptsStable("script-running")

	a.plugins.runningScript = ""
	a.plugins.scriptNotice = "Codex 82%"
	a.markPluginsDirty()
	settle(tt)
	if !tt.HasText("Codex 82%") {
		t.Fatalf("expected inline script output: %v", tt.Texts())
	}
	assertScriptsStable("script-output")

	// 5. 信号隔离：主窗口 markDirty() 与 markSettingsDirty() 不推进 pluginsSig；
	//    静默检查更新期间按钮保持「检查更新」不闪烁也不卡死在「检查中…」
	a.plugins.checkingUpdates = true
	a.plugins.manualCheckBusy = false
	a.markPluginsDirty()
	settle(tt)
	if !tt.HasText(m.PluginsCheckUpdates()) || tt.HasText(m.PluginsCheckingUpdates()) {
		t.Fatalf("silent update check should keep button label %q, texts=%v", m.PluginsCheckUpdates(), tt.Texts())
	}
	a.plugins.checkingUpdates = false
	beforePluginsRev := a.sigs.pluginsSig().Peek()
	for range 3 {
		a.markDirty()
		settle(tt)
		a.markSettingsDirty()
		settle(tt)
	}
	if afterPluginsRev := a.sigs.pluginsSig().Peek(); afterPluginsRev != beforePluginsRev {
		t.Fatalf("background markDirty/markSettingsDirty bumped pluginsSig: before=%d after=%d", beforePluginsRev, afterPluginsRev)
	}
	assertScriptsStable("after-background-dirty")

	// 6. 打开 ⋯ 更多菜单点击卸载，应弹出二次确认对话框
	if err := tt.Click(m.PluginsMoreActions()); err != nil {
		t.Fatalf("open overflow menu: %v", err)
	}
	settle(tt)
	if err := tt.Click(m.PluginsRemove()); err != nil {
		t.Fatalf("click remove in overflow menu: %v", err)
	}
	settle(tt)
	if !a.settings.confirming || !tt.HasText(m.PluginsRemoveConfirmTitle(m.PluginsOfficialAndroidName())) {
		t.Fatalf("expected remove confirmation dialog: confirming=%v texts=%v", a.settings.confirming, tt.Texts())
	}
}

func TestPluginSurfaceActionBannerClearAndRunnerDialogRefresh(t *testing.T) {
	a := &app{}
	sess := &pluginSurfaceSession{
		pluginID:  plugin.OfficialIOS,
		deviceID:  "00008120-000A084C01A1A01E",
		sessionID: "ios_1",
		actionBanner: &plugin.SurfaceBanner{
			Text:        "View-only (USB L1)",
			ActionLabel: "Enable Touch Control",
			ToolKind:    "runner",
			Tone:        "info",
		},
	}
	a.pluginDev.docked = sess
	tool := &pluginToolState{
		pluginID:       plugin.OfficialIOS,
		deviceID:       sess.deviceID,
		kind:           "runner",
		sess:           sess,
		runnerTeamID:   "UNSAVEDTEAM",
		runnerBundleID: "app.posse.iosrunner.unsaved",
		runnerDirty:    true,
	}
	a.pluginDev.tool = tool

	drainLoading := func() {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			if !tool.loading {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("timed out waiting for async tool reload to settle")
	}

	// 1. 收到非 nil 空 ActionBanner（Runner 启动后清空底栏）：清空旧提示条、触发被动刷新且保留用户未保存的输入
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID:    "ios_1",
		Ready:        true,
		ActionBanner: &plugin.SurfaceBanner{},
	})
	a.runPending()
	if sess.actionBanner != nil {
		t.Fatalf("expected actionBanner cleared, got %+v", sess.actionBanner)
	}
	if !tool.loading || !tool.runnerPreserveInputs {
		t.Fatalf("expected passive reload preserving dirty inputs, got loading=%v preserve=%v", tool.loading, tool.runnerPreserveInputs)
	}
	// 排空步骤 1 异步回调（避免后台 goroutine 污染后续断言），且未保存输入和 loadedSeq 必须完整保留
	drainLoading()
	if tool.runnerTeamID != "UNSAVEDTEAM" || tool.runnerBundleID != "app.posse.iosrunner.unsaved" || tool.loadedSeq != 0 {
		t.Fatalf("passive reload overwrote dirty inputs: team=%q bundle=%q loadedSeq=%d", tool.runnerTeamID, tool.runnerBundleID, tool.loadedSeq)
	}

	// 2. 在 RPC 在途（loading == true）期间再次收到状态变更，应置位 runnerReloadPending 避免吞掉状态翻转
	tool.loading = true
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID: "ios_1",
		Ready:     true,
		ActionBanner: &plugin.SurfaceBanner{
			Text:        "Touch control idle",
			ActionLabel: "Activate",
			ToolKind:    "runner",
			Tone:        "info",
		},
	})
	a.runPending()
	if !tool.runnerReloadPending {
		t.Fatal("expected runnerReloadPending while loading")
	}
	tool.loading = false
	tool.runnerReloadPending = false

	// 3. 相同 ActionBanner 重复到达不得再次触发弹窗重载，避免循环刷新
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID: "ios_1",
		Ready:     true,
		ActionBanner: &plugin.SurfaceBanner{
			Text:        "Touch control idle",
			ActionLabel: "Activate",
			ToolKind:    "runner",
			Tone:        "info",
		},
	})
	a.runPending()
	if tool.loading {
		t.Fatalf("duplicate identical actionBanner must not trigger runner dialog reload")
	}
}

func TestPluginSurfaceBottomBarActivateOpensRunnerDialog(t *testing.T) {
	a := previewApp(t)
	sess := &pluginSurfaceSession{
		pluginID:  plugin.OfficialIOS,
		deviceID:  "00008120-000A084C01A1A01E",
		sessionID: "ios_1",
		actionBanner: &plugin.SurfaceBanner{
			Text:        "Touch control idle",
			ActionLabel: "Activate",
			ToolKind:    "runner",
			Tone:        "info",
		},
	}
	a.pluginDev.docked = sess

	tt := newTester(func() { a.drawPluginSurfaceBottomBar(sess, false) }, 420, 48)
	settle(tt)

	if err := tt.Click(errtext.Message("Activate")); err != nil {
		t.Fatalf("click Activate button: %v (texts=%v)", err, tt.Texts())
	}
	settle(tt)

	if a.pluginDev.tool == nil || a.pluginDev.tool.kind != "runner" {
		t.Fatalf("clicking Activate should open runner dialog, got tool=%+v", a.pluginDev.tool)
	}
}

func TestPluginSurfaceNV12BufferAccountingAndPull(t *testing.T) {
	const w, h = 160, 120
	_, uvStride, yBytes, uvBytes, total := plugin.NV12Layout(w, h)
	ring, err := plugin.CreateSHMRing(t.TempDir(), total+1024)
	if err != nil {
		t.Fatalf("CreateSHMRing: %v", err)
	}
	defer ring.Close()

	yBuf := make([]byte, yBytes)
	uvBuf := make([]byte, uvBytes)
	for i := range yBuf {
		yBuf[i] = 180
	}
	for i := range uvBuf {
		uvBuf[i] = 128
	}
	if _, err := ring.WriteNV12(w, h, 0, plugin.YUVMatrixBT709, true, 1, yBuf, w, uvBuf, uvStride); err != nil {
		t.Fatalf("WriteNV12: %v", err)
	}

	sess := &pluginSurfaceSession{
		pluginID:  plugin.OfficialIOS,
		deviceID:  "00008120-000A084C01A1A01E",
		sessionID: "ios_nv12",
		ring:      ring,
	}
	if !sess.pullFrame() {
		t.Fatal("expected pullFrame to decode NV12 frame")
	}
	if sess.bitmap == nil || sess.lastNV12 == nil || sess.frameW != w || sess.frameH != h {
		t.Fatalf("unexpected session state after NV12 pull: bitmap=%v lastNV12=%v %dx%d", sess.bitmap != nil, sess.lastNV12 != nil, sess.frameW, sess.frameH)
	}
	if kb := sess.hostBufferKB(); kb == 0 {
		t.Fatalf("expected non-zero hostBufferKB for NV12 buffer, got %d", kb)
	}
}

func TestPluginSurfaceLockedOverlayHidesLastFrameWithSolidBlack(t *testing.T) {
	a := previewApp(t)
	// 构造一张纯白亮帧作为锁屏前的“最后一帧”，验证锁屏遮罩能将其彻底压黑。
	img := image.NewRGBA(image.Rect(0, 0, 200, 400))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = 240, 240, 240, 255
	}
	sess := &pluginSurfaceSession{
		pluginID:    plugin.OfficialIOS,
		deviceID:    "00008101-0019292E14D2001E",
		sessionID:   "ios_lock",
		bitmap:      ui.NewBitmap(img),
		lastFrame:   img,
		frameW:      200,
		frameH:      400,
		screenState: "normal",
	}
	a.pluginDev.docked = sess

	tt := newTester(func() { a.pluginSurfaceView(sess) }, 320, 620)
	settle(tt)

	// 解锁态下画布上边缘区域应显示亮帧像素。
	bright := tt.Image().RGBAAt(160, 120)
	if bright.R < 200 || bright.G < 200 || bright.B < 200 {
		t.Fatalf("expected bright frame pixel before lock, got %+v", bright)
	}

	// 切换至 locked 后，原画布区域应被纯黑遮罩完全覆盖，仅居中展示锁屏提示卡。
	sess.screenState = "locked"
	sess.bumpState(a)
	settle(tt)

	dark := tt.Image().RGBAAt(160, 120)
	if dark.R != 0 || dark.G != 0 || dark.B != 0 {
		t.Fatalf("expected solid black pixel when locked, got %+v", dark)
	}
	m := locales.In("zh-Hans")
	if !tt.HasText(m.DeviceScreenLockedTitle()) {
		t.Fatalf("expected locked overlay title %q, texts=%v", m.DeviceScreenLockedTitle(), tt.Texts())
	}
}

func TestRunnerToolBuildButtonVisibilityWhenRunning(t *testing.T) {
	a := previewApp(t)
	m := locales.In("zh-Hans")
	ts := &pluginToolState{
		pluginID:             plugin.OfficialIOS,
		deviceID:             "00008120-000A084C01A1A01E",
		kind:                 "runner",
		runnerTeamID:         "MBNS5262S5",
		runnerBundleID:       "app.posse.iosrunner.mbns5262s5",
		runnerRunning:        true,
		runnerPort:           51234,
		runnerActiveTeamID:   "MBNS5262S5",
		runnerActiveBundleID: "app.posse.iosrunner.mbns5262s5",
	}
	a.pluginDev.tool = ts

	tt := newTester(func() { a.drawRunnerToolBody(ts) }, 560, 520)
	settle(tt)

	// 1. Runner 运行中且配置未改动：隐藏「编译并启用」，保留「停止 Runner / 保存配置 / 重新编译」
	if tt.HasText(m.DeviceRunnerBuildAndStart()) {
		t.Fatalf("running runner with unchanged config should hide %q, texts=%v", m.DeviceRunnerBuildAndStart(), tt.Texts())
	}
	if !tt.HasText(m.DeviceRunnerStop()) || !tt.HasText(m.DeviceRunnerRebuild()) {
		t.Fatalf("expected stop & rebuild buttons, texts=%v", tt.Texts())
	}

	// 2. 通过真实输入框键入字符（走 fieldInputSig -> ptrSignal -> onEdit 链路）：自动标记 runnerDirty 并重新显示「编译并启用」
	if err := tt.Click(m.DeviceRunnerTeamID()); err != nil {
		t.Fatalf("click team input: %v", err)
	}
	tt.Type("X")
	settle(tt)
	if !ts.runnerDirty || !strings.Contains(ts.runnerTeamID, "X") {
		t.Fatalf("typing into team input did not update dirty state: dirty=%v team=%q", ts.runnerDirty, ts.runnerTeamID)
	}
	if !tt.HasText(m.DeviceRunnerBuildAndStart()) {
		t.Fatalf("typed TeamID change should show %q, texts=%v", m.DeviceRunnerBuildAndStart(), tt.Texts())
	}

	// 3. 恢复原 TeamID 但停止运行：重新显示「编译并启用」
	ts.runnerTeamID = "MBNS5262S5"
	ts.runnerRunning = false
	ts.runnerActiveTeamID = ""
	ts.runnerActiveBundleID = ""
	a.markDirty()
	settle(tt)
	if !tt.HasText(m.DeviceRunnerBuildAndStart()) {
		t.Fatalf("stopped runner should show %q, texts=%v", m.DeviceRunnerBuildAndStart(), tt.Texts())
	}
}

func TestDevicePopoverScrollableWhenTall(t *testing.T) {
	a := previewApp(t)
	m := locales.In("zh-Hans")
	a.plugins.plugins = []plugin.Installed{
		{
			State: plugin.EntryState{Enabled: true},
			Manifest: plugin.Manifest{
				ID:          plugin.OfficialAndroid,
				Contributes: plugin.Contributes{DeviceProvider: &plugin.DeviceProviderSpec{}},
			},
		},
		{
			State: plugin.EntryState{Enabled: true},
			Manifest: plugin.Manifest{
				ID:          plugin.OfficialIOS,
				Contributes: plugin.Contributes{DeviceProvider: &plugin.DeviceProviderSpec{}},
			},
		},
	}
	a.pluginDev.lastRefresh = time.Now()
	devices := []plugin.DeviceInfo{
		{PluginID: plugin.OfficialAndroid, Platform: "android", ID: "and-1", Name: "HUAWEI Mate 70", OSVersion: "Android 12", Kind: "usb", State: "online", Connected: true, Controllable: true},
		{PluginID: plugin.OfficialIOS, Platform: "ios", ID: "ios-usb-1", Name: "iPhone 15", OSVersion: "iOS 18.5", Kind: "usb", State: "online", Connected: true, Controllable: true},
	}
	for i := range 14 {
		state := "shutdown"
		connected := false
		if i < 2 {
			state = "booted"
			connected = true
		}
		devices = append(devices, plugin.DeviceInfo{
			PluginID:     plugin.OfficialIOS,
			Platform:     "ios",
			ID:           fmt.Sprintf("sim-%d", i),
			Name:         fmt.Sprintf("iOS Simulator %02d", i+1),
			OSVersion:    "iOS 27.3",
			Kind:         "simulator",
			State:        state,
			Connected:    connected,
			Controllable: connected,
		})
	}
	devices = append(devices, plugin.DeviceInfo{
		PluginID:  plugin.OfficialAndroid,
		Platform:  "android",
		ID:        "192.168.1.99:5555",
		ManagedID: "hist-1",
		Name:      "Offline Pixel",
		OSVersion: "Android 15",
		Kind:      "wifi",
		Offline:   true,
	})
	a.pluginDev.devices = devices

	tt := newTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Spacer()
			a.statusBarView()
		})
	}, minWindowWidth, minWindowHeight)
	tt.SetDark(true)
	settle(tt)

	// 1. 点击状态栏设备入口打开浮层
	if err := tt.Click(m.DeviceChipCount(4)); err != nil {
		t.Fatalf("click device chip: %v", err)
	}
	settle(tt)
	if !a.pluginDev.popOpen {
		t.Fatal("expected device popover to open")
	}

	// 2. 顶部标题与底部「无线连接」都在窗口可见范围内，且列表区启用了滚动
	titleRect, ok := tt.Find(m.DevicePopoverTitle())
	if !ok {
		t.Fatalf("missing popover title %q", m.DevicePopoverTitle())
	}
	wlRect, ok := tt.Find(m.DeviceWirelessBtn())
	if !ok {
		t.Fatalf("missing wireless button %q", m.DeviceWirelessBtn())
	}
	if titleRect.Y < 0 || wlRect.Y+wlRect.H > minWindowHeight {
		t.Fatalf("popover overflows min window height (%v): title=%+v wireless=%+v", minWindowHeight, titleRect, wlRect)
	}
	if span := wlRect.Y + wlRect.H - titleRect.Y; span > deviceScrollMaxHeight()+120 {
		t.Fatalf("popover content span too tall: %v (limit ~%v)", span, deviceScrollMaxHeight()+120)
	}
	if maxY := a.pluginDev.popScroll.MaxY(); maxY <= 0 {
		t.Fatalf("expected scrollable device list with MaxY > 0, got %v", maxY)
	}
	if maxX := a.pluginDev.popScroll.MaxX(); maxX != 0 {
		t.Fatalf("unexpected horizontal overflow in device list: MaxX=%v", maxX)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		tt.SetScale(2)
		settle(tt)
		savePNG(t, tt, "device-popover-top.png")
	}

	// 3. 在列表区域内滚轮下滑：ScrollState.Y 前进，且刷新列表时不跳回顶部
	midPt := ui.Point{X: titleRect.X + 80, Y: (titleRect.Y + titleRect.H + wlRect.Y) / 2}
	tt.MoveTo(midPt)
	tt.Scroll(midPt, 0, 240)
	settle(tt)
	scrolledY := a.pluginDev.popScroll.Y()
	if scrolledY <= 0 {
		t.Fatalf("expected device list to scroll down, got Y=%v (MaxY=%v)", scrolledY, a.pluginDev.popScroll.MaxY())
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "device-popover-scrolled.png")
	}
	a.markDeviceDirty()
	settle(tt)
	if got := a.pluginDev.popScroll.Y(); got != scrolledY {
		t.Fatalf("expected scroll position preserved across refresh: got %v, want %v", got, scrolledY)
	}

	// 4. 列表骤减到 1 台设备时：自动回夹到顶部且不产生空白或滚动条
	a.pluginDev.devices = devices[:1]
	a.markDeviceDirty()
	settle(tt)
	if maxY, curY := a.pluginDev.popScroll.MaxY(), a.pluginDev.popScroll.Y(); maxY != 0 || curY != 0 {
		t.Fatalf("expected compact single-device list with Y=0 MaxY=0, got Y=%v MaxY=%v", curY, maxY)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "device-popover-compact.png")
	}

	// 5. 恢复长列表并滚动后，关闭再重新打开浮层：滚动位置重置回顶部
	a.pluginDev.devices = devices
	a.markDeviceDirty()
	settle(tt)
	tt.Scroll(midPt, 0, 240)
	settle(tt)
	if a.pluginDev.popScroll.Y() <= 0 {
		t.Fatalf("expected restored long list to scroll down, got Y=%v", a.pluginDev.popScroll.Y())
	}
	if err := tt.Click(m.DeviceChipCount(4)); err != nil {
		t.Fatalf("close device popover: %v", err)
	}
	settle(tt)
	if a.pluginDev.popOpen {
		t.Fatal("expected device popover to close")
	}
	if err := tt.Click(m.DeviceChipCount(4)); err != nil {
		t.Fatalf("reopen device popover: %v", err)
	}
	settle(tt)
	if got := a.pluginDev.popScroll.Y(); got != 0 {
		t.Fatalf("expected scroll position reset to 0 on reopen, got %v", got)
	}

	// 6. 空列表回退态不崩溃且无滚动溢出
	a.pluginDev.devices = nil
	a.markDeviceDirty()
	settle(tt)
	if !tt.HasText(m.DeviceEmpty()) {
		t.Fatalf("expected empty state text %q, texts=%v", m.DeviceEmpty(), tt.Texts())
	}
}

func TestPluginDevicePopoverShutdownAndDisconnectButtons(t *testing.T) {
	a := previewApp(t)
	m := locales.In("zh-Hans")
	a.plugins.plugins = []plugin.Installed{
		{
			State: plugin.EntryState{Enabled: true},
			Manifest: plugin.Manifest{
				ID:          plugin.OfficialAndroid,
				Contributes: plugin.Contributes{DeviceProvider: &plugin.DeviceProviderSpec{}},
			},
		},
		{
			State: plugin.EntryState{Enabled: true},
			Manifest: plugin.Manifest{
				ID:          plugin.OfficialIOS,
				Contributes: plugin.Contributes{DeviceProvider: &plugin.DeviceProviderSpec{}},
			},
		},
	}
	a.pluginDev.lastRefresh = time.Now()
	a.pluginDev.devices = []plugin.DeviceInfo{
		{
			PluginID:     plugin.OfficialAndroid,
			Platform:     "android",
			ID:           "usb-android-1",
			Name:         "CLS AL30",
			Kind:         "usb",
			State:        "online",
			Connected:    true,
			Controllable: true,
			MemoryKB:     116 * 1024,
		},
		{
			PluginID:     plugin.OfficialAndroid,
			Platform:     "android",
			ID:           "emulator-5554",
			Name:         "Pixel API 35",
			Kind:         "emulator",
			State:        "online",
			Connected:    true,
			Controllable: true,
			MemoryKB:     2457 * 1024,
		},
		{
			PluginID:     plugin.OfficialIOS,
			Platform:     "ios",
			ID:           "usb-ios-1",
			Name:         "iPhone 15",
			OSVersion:    "iOS 18.5",
			Kind:         "usb",
			State:        "online",
			Connected:    true,
			Controllable: true,
			MemoryKB:     186 * 1024,
		},
		{
			PluginID:     plugin.OfficialIOS,
			Platform:     "ios",
			ID:           "usb-ios-disc",
			Name:         "iPhone 14",
			OSVersion:    "iOS 18.5",
			Kind:         "usb",
			State:        "disconnected",
			Connected:    false,
			Controllable: false,
		},
		{
			PluginID:     plugin.OfficialIOS,
			Platform:     "ios",
			ID:           "sim-booted",
			Name:         "iPhone 18 Pro",
			OSVersion:    "iOS 27.3",
			Kind:         "simulator",
			State:        "booted",
			Connected:    true,
			Controllable: true,
			MemoryKB:     1843 * 1024,
		},
		{
			PluginID:     plugin.OfficialIOS,
			Platform:     "ios",
			ID:           "sim-off",
			Name:         "iPad (A16)",
			OSVersion:    "iOS 27.3",
			Kind:         "simulator",
			State:        "shutdown",
			Connected:    false,
			Controllable: false,
		},
	}

	// 为运行中模拟器挂一个已打开的停靠画布，验证点击关机时立即释放宿主画布与帧缓冲。
	docked := &pluginSurfaceSession{
		pluginID:  plugin.OfficialIOS,
		platform:  "ios",
		deviceID:  "sim-booted",
		lastFrame: image.NewRGBA(image.Rect(0, 0, 16, 16)),
	}
	docked.buf.bufs[0] = image.NewRGBA(image.Rect(0, 0, 16, 16))
	a.pluginDev.docked = docked

	tt := newTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Spacer()
			a.statusBarView()
		})
	}, minWindowWidth, minWindowHeight)
	tt.SetDark(true)
	settle(tt)

	if err := tt.Click(m.DeviceChipCount(4)); err != nil {
		t.Fatalf("click device chip: %v", err)
	}
	settle(tt)

	// 验证四类按钮与内存占用文本全部渲染，且无横向溢出
	for _, want := range []string{m.DeviceShutdown(), m.DeviceBoot(), m.DeviceDisconnect(), m.DeviceWirelessConnect(), "4.5 GB", "1.8 GB", "186 MB", "116 MB"} {
		if !tt.HasText(want) {
			t.Fatalf("missing expected label %q in popover texts=%v", want, tt.Texts())
		}
	}
	if maxX := a.pluginDev.popScroll.MaxX(); maxX != 0 {
		t.Fatalf("unexpected horizontal overflow with action buttons: MaxX=%v", maxX)
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		tt.SetScale(2)
		settle(tt)
		savePNG(t, tt, "device-popover-actions.png")
	}

	// 通过真实按钮点击「关机」：立即关闭对应画布并释放缓冲，同时不冒泡关闭浮层或重新打开画布。
	// （列表中有运行中 Android 模拟器和运行中 iOS 模拟器，依次点击两个「关机」按钮或定位到 sim-booted。）
	a.pluginDev.devices = a.pluginDev.devices[2:]
	a.markDeviceDirty()
	settle(tt)
	if err := tt.Click(m.DeviceShutdown()); err != nil {
		t.Fatalf("click shutdown button: %v", err)
	}
	settle(tt)
	if a.pluginDev.docked != nil {
		t.Fatal("expected docked surface for sim-booted to be closed on shutdown click")
	}
	if docked.lastFrame != nil || docked.buf.bufs[0] != nil {
		t.Fatal("expected closed surface frame buffers to be released")
	}
	if !a.pluginDev.popOpen {
		t.Fatal("expected device popover to stay open after shutdown button click (must not bubble to row)")
	}
}
