package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/deviceui"
	"posse/plugins/android/internal/androiddevice"
	"posse/plugins/android/internal/androidmirror"
)

func TestAndroidCLIFlagHelpers(t *testing.T) {
	if !isElementRef("e1") || !isElementRef("E42") || isElementRef("e") || isElementRef("12") || isElementRef("abc") {
		t.Fatal("isElementRef mismatch")
	}
	code, ok := parseAndroidKeyCode("back")
	if !ok || code != 4 {
		t.Fatalf("parseAndroidKeyCode(back) = %d, %v", code, ok)
	}
	if _, ok := parseAndroidKeyCode("nonexistent"); ok {
		t.Fatal("expected unknown key to fail")
	}
	x1, y1, x2, y2, ok := directionSwipeCoords("up", 1000, 2000)
	if !ok || x1 != 500 || y1 <= y2 || x2 != 500 {
		t.Fatalf("directionSwipeCoords(up) = (%d,%d)->(%d,%d) ok=%v", x1, y1, x2, y2, ok)
	}
	cond, err := parseWaitCondition("text=Submit,type=Button")
	if err != nil || cond.Text != "Submit" || cond.Type != "Button" {
		t.Fatalf("parseWaitCondition = %+v, %v", cond, err)
	}
	plain, err := parseWaitCondition("Welcome")
	if err != nil || plain.Text != "Welcome" {
		t.Fatalf("parseWaitCondition plain = %+v, %v", plain, err)
	}
	if got := escapeADBInputText("hi there & $1"); got != `hi%sthere%s\&%s\$1` {
		t.Fatalf("escapeADBInputText = %q", got)
	}
	if got := resolveLocalPath("/tmp/work", "out/a.mp4"); got != "/tmp/work/out/a.mp4" {
		t.Fatalf("resolveLocalPath relative = %q", got)
	}
	if got := resolveLocalPath("/tmp/work", "/var/tmp/b.mp4"); got != "/var/tmp/b.mp4" {
		t.Fatalf("resolveLocalPath abs = %q", got)
	}
	if got := resolveLocalPath("", "out/a.mp4"); got != "out/a.mp4" {
		t.Fatalf("resolveLocalPath empty cwd = %q", got)
	}
}

func TestAndroidPrefsTool(t *testing.T) {
	srv := &androidPluginServer{
		maxSize: 0,
		fps:     0,
		bitrate: 8,
		snaps:   map[string]*deviceui.SnapshotStore{},
	}
	data, _ := json.Marshal(map[string]any{"maxSize": 1080, "fps": 30, "bitrateMbps": 6.0, "audio": true})
	res, err := srv.handlePrefsTool(deviceToolRequest{Tool: "prefs", Action: "set", Data: data})
	if err != nil {
		t.Fatal(err)
	}
	m := res.(map[string]any)
	if m["maxSize"] != 1080 || m["fps"] != 30 || m["bitrateMbps"] != 6.0 || m["audio"] != true {
		t.Fatalf("unexpected prefs result: %#v", m)
	}

	// 自定义支持原生分辨率(0)、不限帧率(0)与高码率(24 Mbps)
	dataZero, _ := json.Marshal(map[string]any{"qualityPreset": "custom", "maxSize": 0, "fps": 0, "bitrateMbps": 24.0})
	res, err = srv.handlePrefsTool(deviceToolRequest{Tool: "prefs", Action: "set", Data: dataZero})
	if err != nil {
		t.Fatal(err)
	}
	m = res.(map[string]any)
	if m["qualityPreset"] != "custom" || m["maxSize"] != 0 || m["fps"] != 0 || m["bitrateMbps"] != 24.0 {
		t.Fatalf("unexpected custom zero prefs result: %#v", m)
	}

	// 切换原画预设回到 (0, 0, 8)
	dataOrig, _ := json.Marshal(map[string]any{"qualityPreset": "original"})
	res, err = srv.handlePrefsTool(deviceToolRequest{Tool: "prefs", Action: "set", Data: dataOrig})
	if err != nil {
		t.Fatal(err)
	}
	m = res.(map[string]any)
	if m["qualityPreset"] != "original" || m["maxSize"] != 0 || m["fps"] != 0 || m["bitrateMbps"] != 8.0 {
		t.Fatalf("unexpected original preset result: %#v", m)
	}
}

func TestFitFrameToSHMAndInputMapping(t *testing.T) {
	// 槽内尺寸应直接返回原图（零缩放拷贝）
	small := image.NewRGBA(image.Rect(0, 0, 1080, 2400))
	if got := fitFrameToSHM(small, 36<<20); got != small {
		t.Fatalf("expected in-budget frame to be returned unchanged")
	}

	// 超槽尺寸应等比缩小到槽内上限且对齐偶数边
	large := image.NewRGBA(image.Rect(0, 0, 1440, 3200))
	const cap16MiB = 16 << 20
	fitted := fitFrameToSHM(large, cap16MiB)
	if fitted == large {
		t.Fatalf("expected oversized 1440x3200 frame to be scaled down for 16 MiB slot")
	}
	b := fitted.Bounds()
	if b.Dx()*b.Dy()*4 > cap16MiB || b.Dx()%2 != 0 || b.Dy()%2 != 0 {
		t.Fatalf("fitted bounds %dx%d exceed cap or not even", b.Dx(), b.Dy())
	}

	// 输入坐标按比例反算回解码原帧尺寸
	surf := &androidSurface{frameW: 1440, frameH: 3200}
	mx, my, mw, mh := mapInputToVideoFrame(surf, b.Dx()/2, b.Dy()/2, b.Dx(), b.Dy())
	if mw != 1440 || mh != 3200 || mx < 718 || mx > 722 || my < 1598 || my > 1602 {
		t.Fatalf("unexpected mapped coords: (%d,%d) in %dx%d", mx, my, mw, mh)
	}

	// 安全默认判定与归一化
	if !isSafeDefaultVideo(androidmirror.VideoOptions{MaxSize: 0, MaxFPS: 0, BitRate: safeDefaultBitrateBps}) {
		t.Fatal("expected (0,0,8Mbps) to be safe default")
	}
	if isSafeDefaultVideo(androidmirror.VideoOptions{MaxSize: 2560, MaxFPS: 60, BitRate: 16_000_000}) {
		t.Fatal("expected sharp preset not to be safe default")
	}
	safe := safeDefaultVideo(androidmirror.VideoOptions{MaxSize: 2560, MaxFPS: 60, BitRate: 16_000_000, Encoder: softwareH264Encoder, ClipboardAutosync: true})
	if !isSafeDefaultVideo(safe) || safe.Encoder != "" || !safe.ClipboardAutosync {
		t.Fatalf("unexpected safeDefaultVideo: %+v", safe)
	}
}

func TestSleepCtxAndObserveDarkFrameWakeTail(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := sleepCtx(ctx, 5*time.Second); err == nil {
		t.Fatal("expected canceled error from sleepCtx")
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatalf("sleepCtx did not return promptly on canceled ctx: %v", time.Since(start))
	}

	// 亮屏静态尾帧落在 500ms 采样节流窗内时，非 normal 态必须立刻恢复为 normal，不能卡在息屏浮卡
	darkImg := image.NewRGBA(image.Rect(0, 0, 32, 32))
	brightImg := image.NewRGBA(image.Rect(0, 0, 32, 32))
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			brightImg.SetRGBA(x, y, color.RGBA{R: 220, G: 220, B: 220, A: 255})
		}
	}
	srv := &androidPluginServer{}
	surf := &androidSurface{id: "s1", screenState: "waking"}
	t0 := time.Now()
	srv.observeDarkFrame(context.Background(), androidmirror.Client{}, surf, darkImg, t0)
	// 仅过 50ms 收到亮屏尾帧，必须突破 500ms 节流并恢复 normal
	srv.observeDarkFrame(context.Background(), androidmirror.Client{}, surf, brightImg, t0.Add(50*time.Millisecond))
	surf.stateMu.Lock()
	gotState := surf.screenState
	surf.stateMu.Unlock()
	if gotState != "normal" {
		t.Fatalf("expected screenState normal after bright wake frame within 50ms, got %q", gotState)
	}
}

func TestSelectorMatchingAndShortMatchText(t *testing.T) {
	obs := &deviceui.Observation{
		ForegroundPackage: "com.demo.app",
		Nodes: []deviceui.Node{
			{Ref: "e1", Text: "退出登录", Type: "Button", ResourceID: "com.demo.app:id/btn_logout", Bounds: deviceui.Rect{Left: 100, Top: 200, Right: 500, Bottom: 300}},
			{Ref: "e2", Label: "设置", Type: "ImageView", ResourceID: "com.demo.app:id/icon_settings", Bounds: deviceui.Rect{Left: 800, Top: 100, Right: 900, Bottom: 200}},
			{Ref: "e3", Text: "登录即同意《中国联通认证服务协议》和《朵朵兔用户协议》和《隐私协议》", Type: "TextView", Bounds: deviceui.Rect{Left: 163, Top: 2338, Right: 1125, Bottom: 2438}},
		},
	}
	obs.AllNodes = obs.Nodes

	m1 := matchNodesByCondition(obs, deviceui.Condition{Text: "退出登录"})
	if len(m1) != 1 || m1[0].Ref != "e1" {
		t.Fatalf("exact text selector = %+v", m1)
	}
	m2 := matchNodesByCondition(obs, deviceui.Condition{ID: "icon_settings"})
	if len(m2) != 1 || m2[0].Ref != "e2" {
		t.Fatalf("compact id selector = %+v", m2)
	}
	// 模糊包含兜底（容忍前后空白与部分文案）
	m3 := matchNodesByCondition(obs, deviceui.Condition{Text: "退出"})
	if len(m3) != 1 || m3[0].Ref != "e1" {
		t.Fatalf("fuzzy text selector = %+v", m3)
	}
	// 短按钮走 UI 树，超长富文本协议段必须判为非短匹配从而转交 OCR 子串精确定位
	if !isShortMatchText("退出登录", "退出登录") || !isShortMatchText("去设置", "设置") {
		t.Fatal("expected short button text to match UI tree")
	}
	if isShortMatchText("登录即同意《中国联通认证服务协议》和《朵朵兔用户协议》和《隐私协议》", "隐私协议") {
		t.Fatal("expected long rich-text agreement paragraph to fall back to OCR substring")
	}
}

func TestDeriveAndroidCapabilitiesStatic(t *testing.T) {
	emu := deriveAndroidCapabilities(androidmirror.Device{ID: "emulator-5554", State: "device"})
	if !emu.IsEmulator || !emu.SupportsTouch || !emu.SupportsUI || len(emu.UnavailableReasons) != 0 {
		t.Fatalf("unexpected ready emulator caps: %+v", emu)
	}
	off := deriveAndroidCapabilities(androidmirror.Device{ID: "USB-1", State: "offline"})
	if off.IsEmulator || off.SupportsTouch || off.UnavailableReasons["touch"] != "device_offline" {
		t.Fatalf("unexpected offline device caps: %+v", off)
	}
}

func TestTickDarkScreenProbesAtZeroFPSWithDisplayOff(t *testing.T) {
	darkImg := image.NewRGBA(image.Rect(0, 0, 32, 32))
	srv := &androidPluginServer{}
	surf := &androidSurface{
		id:          "s-sleep",
		screenState: "normal",
		displayOff:  true, // 模拟用户曾点过息屏控制，之后设备真实休眠停帧
	}
	t0 := time.Now().Add(-3 * time.Second)
	// 第 1 帧黑帧记下 darkSince，之后停在 0 FPS
	srv.observeDarkFrame(context.Background(), androidmirror.Client{}, surf, darkImg, t0)
	// 1Hz 心跳推进到 2 秒后应触发暗屏探测；因无 ADB 探测失败（非确定结果），不应锁死 probedDark，而应推进 darkSince 等待下次重试。
	srv.tickDarkScreen(context.Background(), androidmirror.Client{}, surf, darkImg, t0.Add(2*time.Second))
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		surf.stateMu.Lock()
		advanced := surf.darkSince.After(t0)
		probed := surf.probedDark
		surf.stateMu.Unlock()
		if advanced && !probed {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected inconclusive probe to advance darkSince without locking probedDark")
}

func TestLandscapeOCRDimensionsAndSurfaceMapping(t *testing.T) {
	srv := &androidPluginServer{snaps: map[string]*deviceui.SnapshotStore{}}
	// 模拟快照/wm size 为竖屏 1080x2400，但当前视频流帧为横屏 1280x576
	srv.snapshotStore("SER-LAND").Save(&deviceui.Observation{Width: 1080, Height: 2400}, 0)
	dev := androiddevice.Device{Serial: "SER-LAND"}
	landImg := image.NewRGBA(image.Rect(0, 0, 1280, 576))
	srcW, srcH, dstW, dstH := srv.androidOCRDimensions(context.Background(), dev, landImg)
	if srcW != 1280 || srcH != 576 || dstW != 2400 || dstH != 1080 {
		t.Fatalf("androidOCRDimensions = (%d,%d)->(%d,%d), want (1280,576)->(2400,1080)", srcW, srcH, dstW, dstH)
	}
	surf := &androidSurface{sess: &androidmirror.Session{}, frameW: 1280, frameH: 576}
	sx, sy, sw, sh, ok := srv.mapPhysicalToSurface(context.Background(), dev, surf, 1200, 540)
	if !ok || sw != 1280 || sh != 576 || sx != 640 || sy != 288 {
		t.Fatalf("mapPhysicalToSurface = (%d,%d)/(%d,%d) ok=%v, want (640,288)/(1280,576)", sx, sy, sw, sh, ok)
	}
}

// ensureMockAndroidBridge 在 127.0.0.1:5037 未被宿主机 ADB 占用时启动轻量测试桩，
// 响应 checkLocalBridge 的 host:version 握手，避免无本地 ADB 的 CI 触发 fakeADB start-server。
func ensureMockAndroidBridge(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:5037")
	if err != nil {
		return
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				var req [16]byte
				_, _ = io.ReadFull(c, req[:])
				_, _ = c.Write([]byte("OKAY00040029"))
			}(conn)
		}
	}()
}

func TestResolveAndroidTapTextBlocksOCRWhenPasswordFieldFocused(t *testing.T) {
	ensureMockAndroidBridge(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "screencap_called")
	fakeADB := filepath.Join(dir, "adb")
	xmlPayload := `<?xml version='1.0' encoding='UTF-8' standalone='yes' ?>` +
		`<hierarchy rotation="0">` +
		`<node index="0" text="" class="android.widget.FrameLayout" bounds="[0,0][1080,2400]">` +
		`<node index="0" text="••••••••" class="android.widget.EditText" password="true" focused="true" focusable="true" clickable="true" bounds="[100,400][980,520]" />` +
		`<node index="1" text="Sign In" class="android.widget.Button" clickable="true" bounds="[100,600][980,720]" />` +
		`</node></hierarchy>`
	script := "#!/bin/sh\n" +
		"case \"$*\" in\n" +
		"  *\"uiautomator dump\"*)\n" +
		"    printf '%s\\n' '" + xmlPayload + "'\n" +
		"    exit 0\n" +
		"    ;;\n" +
		"  *\"wm size\"*)\n" +
		"    echo 'Physical size: 1080x2400'\n" +
		"    exit 0\n" +
		"    ;;\n" +
		"  *\"secure_input_status\"*)\n" +
		"    echo '1'\n" +
		"    exit 0\n" +
		"    ;;\n" +
		"  *\"screencap\"*)\n" +
		"    echo called > '" + marker + "'\n" +
		"    exit 1\n" +
		"    ;;\n" +
		"  *)\n" +
		"    exit 1\n" +
		"    ;;\n" +
		"esac\n"
	if err := os.WriteFile(fakeADB, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	cli := androidmirror.Client{ADBPath: fakeADB}
	dev := androiddevice.Device{Bridge: cli, Serial: "SER-PWD"}
	srv := &androidPluginServer{
		snaps: map[string]*deviceui.SnapshotStore{},
		hds:   map[string]*androiddevice.HierarchyDaemon{},
	}

	t.Run("fallback OCR blocked when password field focused", func(t *testing.T) {
		_ = os.Remove(marker)
		_, _, _, err := srv.resolveAndroidTapText(context.Background(), cli, dev, "MySecret123", 0, false)
		if _, statErr := os.Stat(marker); statErr == nil {
			t.Fatal("resolveAndroidTapText(forceOCR=false) invoked screencap/OCR despite focused password field")
		}
		var ae *deviceui.ActionError
		if err == nil || !errors.As(err, &ae) || ae.Code != deviceui.ErrCodeUnsupportedOperation || ae.Reason != "password_field_focused" {
			t.Fatalf("expected ActionError(unsupported_operation, password_field_focused), got %v", err)
		}
	})

	t.Run("forceOCR blocked when password field focused", func(t *testing.T) {
		_ = os.Remove(marker)
		_, _, _, err := srv.resolveAndroidTapText(context.Background(), cli, dev, "MySecret123", 0, true)
		if _, statErr := os.Stat(marker); statErr == nil {
			t.Fatal("resolveAndroidTapText(forceOCR=true) invoked screencap/OCR despite focused password field")
		}
		var ae *deviceui.ActionError
		if err == nil || !errors.As(err, &ae) || ae.Code != deviceui.ErrCodeUnsupportedOperation || ae.Reason != "password_field_focused" {
			t.Fatalf("expected ActionError(unsupported_operation, password_field_focused), got %v", err)
		}
	})

	t.Run("ordinary UI button still clickable via UI tree", func(t *testing.T) {
		_ = os.Remove(marker)
		pt, source, matched, err := srv.resolveAndroidTapText(context.Background(), cli, dev, "Sign In", 0, false)
		if err != nil {
			t.Fatalf("expected Sign In UI button match to succeed, got %v", err)
		}
		if source != "ui" || matched != "Sign In" || pt.X != 540 || pt.Y != 660 {
			t.Fatalf("unexpected UI match: pt=%v source=%q matched=%q", pt, source, matched)
		}
		if _, statErr := os.Stat(marker); statErr == nil {
			t.Fatal("ordinary UI match unexpectedly invoked screencap")
		}
	})

	t.Run("unfocused password placeholder clickable via UI tree without OCR", func(t *testing.T) {
		dirHint := t.TempDir()
		markerHint := filepath.Join(dirHint, "screencap_called")
		adbHint := filepath.Join(dirHint, "adb")
		xmlHint := `<?xml version='1.0' encoding='UTF-8' standalone='yes' ?>` +
			`<hierarchy rotation="0">` +
			`<node index="0" text="" class="android.widget.FrameLayout" bounds="[0,0][1080,2400]">` +
			`<node index="0" text="Enter password" showing-hint="true" class="android.widget.EditText" password="true" focused="false" focusable="true" clickable="true" bounds="[100,400][980,520]" />` +
			`</node></hierarchy>`
		sc := "#!/bin/sh\ncase \"$*\" in\n" +
			"  *\"uiautomator dump\"*) printf '%s\\n' '" + xmlHint + "'; exit 0;;\n" +
			"  *\"wm size\"*) echo 'Physical size: 1080x2400'; exit 0;;\n" +
			"  *\"secure_input_status\"*) echo '1'; exit 0;;\n" +
			"  *\"screencap\"*) echo called > '" + markerHint + "'; exit 1;;\n" +
			"  *) exit 1;;\nesac\n"
		if err := os.WriteFile(adbHint, []byte(sc), 0o755); err != nil {
			t.Fatal(err)
		}
		cliH := androidmirror.Client{ADBPath: adbHint}
		devH := androiddevice.Device{Bridge: cliH, Serial: "SER-HINT"}
		srvH := &androidPluginServer{snaps: map[string]*deviceui.SnapshotStore{}, hds: map[string]*androiddevice.HierarchyDaemon{}}
		pt, source, matched, err := srvH.resolveAndroidTapText(context.Background(), cliH, devH, "Enter password", 0, false)
		if err != nil {
			t.Fatalf("unfocused password placeholder should match UI tree, got err=%v", err)
		}
		if source != "ui" || matched != "Enter password" || pt.X != 540 || pt.Y != 460 {
			t.Fatalf("unexpected placeholder match: pt=%v source=%q matched=%q", pt, source, matched)
		}
		if _, statErr := os.Stat(markerHint); statErr == nil {
			t.Fatal("unfocused password placeholder UI match unexpectedly invoked screencap")
		}
	})

	t.Run("uiautomator failure and partial snapshot fail closed without OCR", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			resp string
			code int
		}{
			{"dump_error", "", 1},
			{"partial_xml", `<?xml version='1.0' encoding='UTF-8' standalone='yes' ?><hierarchy rotation="0" partial="true"><node index="0" text="OK" class="android.widget.Button" bounds="[0,0][100,100]" /></hierarchy>`, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := t.TempDir()
				mk := filepath.Join(d, "screencap_called")
				adb := filepath.Join(d, "adb")
				dumpBody := "exit 1"
				if tc.code == 0 {
					dumpBody = "printf '%s\\n' '" + tc.resp + "'; exit 0"
				}
				sc := "#!/bin/sh\ncase \"$*\" in\n" +
					"  *\"uiautomator dump\"*) " + dumpBody + ";;\n" +
					"  *\"wm size\"*) echo 'Physical size: 1080x2400'; exit 0;;\n" +
					"  *\"secure_input_status\"*) echo '1'; exit 0;;\n" +
					"  *\"screencap\"*) echo called > '" + mk + "'; exit 1;;\n" +
					"  *) exit 1;;\nesac\n"
				if err := os.WriteFile(adb, []byte(sc), 0o755); err != nil {
					t.Fatal(err)
				}
				c := androidmirror.Client{ADBPath: adb}
				dv := androiddevice.Device{Bridge: c, Serial: "SER-" + tc.name}
				sv := &androidPluginServer{snaps: map[string]*deviceui.SnapshotStore{}, hds: map[string]*androiddevice.HierarchyDaemon{}}
				_, _, _, err := sv.resolveAndroidTapText(context.Background(), c, dv, "NotFound", 0, true)
				if _, statErr := os.Stat(mk); statErr == nil {
					t.Fatalf("%s: resolveAndroidTapText invoked screencap/OCR despite %s", tc.name, tc.name)
				}
				var ae *deviceui.ActionError
				if err == nil || !errors.As(err, &ae) || ae.Code != deviceui.ErrCodeUnsupportedOperation || ae.Reason != "accessibility_unavailable" {
					t.Fatalf("%s: got err=%v, want ActionError(unsupported_operation, accessibility_unavailable)", tc.name, err)
				}
			})
		}
	})

	t.Run("batch tap-text preserves unsupported_operation password_field_focused and retryable=false", func(t *testing.T) {
		pdir := t.TempDir()
		assetsDir := filepath.Join(pdir, "assets")
		if err := os.MkdirAll(assetsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(assetsDir, "scrcpy-server"), []byte("dummy"), 0o644); err != nil {
			t.Fatal(err)
		}
		mk := filepath.Join(pdir, "screencap_called")
		adb := filepath.Join(assetsDir, "adb")
		sc := "#!/bin/sh\ncase \"$*\" in\n" +
			"  *\"devices -l\"*) printf 'List of devices attached\\nSER-BATCH\\tdevice model:Test\\n'; exit 0;;\n" +
			"  *\"uiautomator dump\"*) printf '%s\\n' '" + xmlPayload + "'; exit 0;;\n" +
			"  *\"wm size\"*) echo 'Physical size: 1080x2400'; exit 0;;\n" +
			"  *\"secure_input_status\"*) echo '1'; exit 0;;\n" +
			"  *\"screencap\"*) echo called > '" + mk + "'; exit 1;;\n" +
			"  *) exit 1;;\nesac\n"
		if err := os.WriteFile(adb, []byte(sc), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("POSSE_PLUGIN_DIR", pdir)
		sv := &androidPluginServer{snaps: map[string]*deviceui.SnapshotStore{}, hds: map[string]*androiddevice.HierarchyDaemon{}}
		var out, errOut bytes.Buffer
		exitCode := sv.runAndroidCLI(context.Background(), []string{
			"batch", "-s", "SER-BATCH", `[{"action":"tap-text","query":"MySecret123","ocr":true}]`, "--no-observe",
		}, true, "", "", &out, &errOut)
		if exitCode == 0 {
			t.Fatalf("expected batch tap-text to fail when password focused, out=%s", out.String())
		}
		if _, statErr := os.Stat(mk); statErr == nil {
			t.Fatal("batch tap-text invoked screencap/OCR despite focused password field")
		}
		var payload struct {
			OK    bool `json:"ok"`
			Error struct {
				Code      string `json:"code"`
				Reason    string `json:"reason"`
				Retryable bool   `json:"retryable"`
			} `json:"error"`
		}
		if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
			t.Fatalf("unmarshal batch error JSON %q: %v", out.String(), err)
		}
		if payload.Error.Code != deviceui.ErrCodeUnsupportedOperation || payload.Error.Reason != "password_field_focused" || payload.Error.Retryable {
			t.Fatalf("batch tap-text mangled ActionError: %+v (raw=%s)", payload.Error, out.String())
		}
	})
}
