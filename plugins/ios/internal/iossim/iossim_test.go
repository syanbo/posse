package iossim

import (
	"bytes"
	"context"
	"errors"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	ocr "posse/internal/deviceocr"
)

func TestParseSimctlDevices(t *testing.T) {
	raw := []byte(`{
		"devices": {
			"com.apple.CoreSimulator.SimRuntime.iOS-26-4": [
				{"udid":"u1","name":"iPhone 16","state":"Shutdown","isAvailable":true}
			],
			"com.apple.CoreSimulator.SimRuntime.iOS-27-1": [
				{"udid":"u2","name":"iPhone Duo","state":"Booted","isAvailable":true},
				{"udid":"u3","name":"Unavailable","state":"Shutdown","isAvailable":false}
			],
			"com.apple.CoreSimulator.SimRuntime.watchOS-27-0": [
				{"udid":"w1","name":"Apple Watch","state":"Booted","isAvailable":true}
			]
		}
	}`)
	devs, err := parseSimctlDevices(raw)
	if err != nil {
		t.Fatalf("parseSimctlDevices: %v", err)
	}
	if len(devs) != 2 {
		t.Fatalf("expected 2 iOS devices, got %d: %+v", len(devs), devs)
	}
	if devs[0].UDID != "u2" || !devs[0].Booted() || devs[0].Runtime != "iOS 27.1" {
		t.Fatalf("unexpected first device: %+v", devs[0])
	}
	if devs[1].UDID != "u1" || devs[1].Booted() || devs[1].Runtime != "iOS 26.4" {
		t.Fatalf("unexpected second device: %+v", devs[1])
	}
}

func TestParseDevicectlDisplays(t *testing.T) {
	raw := []byte(`Some header text
{
  "result": {
    "displays": [
      {"displayId":1,"uniqueId":"u-outer","name":"LCD","primary":true,"active":false,"pointScale":3,"currentOrientation":"rot0","nativeSize":[1398,2034]},
      {"displayId":3,"uniqueId":"u-inner","name":"LCD-1","primary":false,"active":true,"pointScale":3,"currentOrientation":"rot180","nativeSize":[2007,2853]}
    ]
  }
}`)
	list, err := parseDevicectlDisplays(raw)
	if err != nil {
		t.Fatalf("parseDevicectlDisplays: %v", err)
	}
	act, ok := ActiveDisplay(list)
	if !ok || act.DisplayID != 3 || act.Width != 2007 || act.Orientation != "rot180" || act.RenderOrientation() != "rot180" {
		t.Fatalf("unexpected active display: %+v", act)
	}
}

func TestParseDevicectlDisplaysDeviceOrientation(t *testing.T) {
	raw := []byte(`{
  "result": {
    "displays": [
      {"displayId":1,"uniqueId":"u-lcd","name":"LCD","primary":true,"backlightState":"activeOn","pointScale":3,"currentOrientation":"rot0","nativeSize":[1206,2622]}
    ],
    "orientation": {
      "currentDeviceOrientation": "landscapeRight",
      "currentDeviceNonFlatOrientation": "landscapeRight"
    }
  }
}`)
	list, err := parseDevicectlDisplays(raw)
	if err != nil {
		t.Fatalf("parseDevicectlDisplays: %v", err)
	}
	act, ok := ActiveDisplay(list)
	if !ok || !act.Active || act.Orientation != "rot0" || act.DeviceOrientation != "landscapeRight" {
		t.Fatalf("unexpected display: %+v", act)
	}
	if got := act.RenderOrientation(); got != "rot90" {
		t.Fatalf("RenderOrientation() = %q, want rot90", got)
	}
	// 无障碍树坐标空间仍保持界面方向（Home 屏竖屏），避免错位。
	if act.OrientedWidth() != 1206 || act.OrientedHeight() != 2622 {
		t.Fatalf("Oriented size = %dx%d, want 1206x2622", act.OrientedWidth(), act.OrientedHeight())
	}
}

func TestBuildObservation(t *testing.T) {
	obs := BuildObservation([]RawAXNode{
		{Role: "AXApplication", Label: "Settings", X: 0, Y: 0, W: 400, H: 800, Enabled: true},
		{Role: "AXButton", Label: "General", Identifier: "com.apple.settings.general", X: 20, Y: 100, W: 360, H: 44, Enabled: true},
		{Role: "AXTextField", Label: "Search", Value: "Wi-Fi", X: 20, Y: 50, W: 360, H: 36, Enabled: true, Focused: true},
	}, 1200, 2400, 3, "", "")
	if obs.ForegroundPackage != "Settings" {
		t.Fatalf("unexpected foreground: %q", obs.ForegroundPackage)
	}
	if len(obs.Nodes) != 2 {
		t.Fatalf("expected 2 meaningful nodes, got %d: %+v", len(obs.Nodes), obs.Nodes)
	}
	if obs.Nodes[0].Ref != "e1" || obs.Nodes[0].Type != "button" || obs.Nodes[0].Bounds.Left != 60 || obs.Nodes[0].Bounds.Right != 1140 {
		t.Fatalf("unexpected node 0: %+v", obs.Nodes[0])
	}
	if obs.Nodes[1].Ref != "e2" || obs.Nodes[1].Type != "input" || !obs.Nodes[1].HasTrait("editable") || !obs.Nodes[1].HasTrait("focused") {
		t.Fatalf("unexpected node 1: %+v", obs.Nodes[1])
	}
}

func TestMapTouchPointAndScaleDims(t *testing.T) {
	p := mapTouchPoint(100, 200, 1000, 2000, 400, 800, "rot180")
	if int(p.X) != 360 || int(p.Y) != 720 {
		t.Fatalf("unexpected rot180 point: %+v", p)
	}
	w, h := scaleDims(2007, 2853, 1280)
	if h != 1280 || w != 900 {
		t.Fatalf("unexpected scaled dims: %dx%d", w, h)
	}
}

func TestButtonSourceCode(t *testing.T) {
	cases := []struct {
		kind ButtonKind
		want uint32
	}{
		{ButtonHome, 0},
		{ButtonLock, 1},
		{ButtonSide, 1},
		{ButtonSiri, 0xbb8},
	}
	for _, tc := range cases {
		got, err := buttonSourceCode(tc.kind)
		if err != nil || got != tc.want {
			t.Fatalf("buttonSourceCode(%q) = (%d, %v), want (%d, nil)", tc.kind, got, err, tc.want)
		}
	}
	if _, err := buttonSourceCode("unknown"); err == nil {
		t.Fatalf("expected error for unknown button kind")
	}
}

func TestLiveSimulatorPurego(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("POSSE_LIVE_IOS_SIM") != "1" {
		t.Skip("set POSSE_LIVE_IOS_SIM=1 on macOS to run live booted simulator test")
	}
	tc, err := DiscoverToolchain("")
	if err != nil {
		t.Fatalf("DiscoverToolchain: %v", err)
	}
	t.Logf("Toolchain: Xcode %s (%s), SimulatorKit=%s, Devicectl=%s", tc.XcodeVersion, tc.DeveloperDir, tc.SimulatorKitPath, tc.DevicectlPath)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	devs, err := tc.ListDevices(ctx)
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	var booted Device
	for _, d := range devs {
		if d.Booted() {
			booted = d
			break
		}
	}
	if booted.UDID == "" {
		t.Skip("no booted simulator")
	}
	t.Logf("Booted simulator: %s (%s, %s)", booted.Name, booted.UDID, booted.Runtime)

	gotFrame := make(chan *image.RGBA, 1)
	sess, err := OpenSession(ctx, tc, booted.UDID, SessionOptions{
		MaxLongSide: 1280,
		OnFrame: func(frame *image.RGBA, disp DisplayInfo) {
			select {
			case gotFrame <- frame:
			default:
			}
		},
	})
	if err != nil {
		t.Fatalf("OpenSession: %v", err)
	}
	defer sess.Close()

	var frame *image.RGBA
	select {
	case frame = <-gotFrame:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial IOSurface frame")
	}
	t.Logf("Got IOSurface frame via purego: %dx%d, activeDisplay=%+v", frame.Bounds().Dx(), frame.Bounds().Dy(), sess.ActiveDisplayInfo())

	t0 := time.Now()
	obs, err := sess.Observe(ctx)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	t.Logf("Observe via purego AXPTranslator: %s, foreground=%q, nodes=%d, elapsed=%s", obs.Source, obs.ForegroundPackage, len(obs.Nodes), time.Since(t0))

	if ocr.Available() {
		t1 := time.Now()
		boxes, err := ocr.RecognizeImage(ctx, frame, ocr.Options{Accurate: false})
		if err != nil {
			t.Fatalf("Vision OCR failed: %v", err)
		}
		t.Logf("Vision OCR (Fast): boxes=%d, elapsed=%s", len(boxes), time.Since(t1))
	}
}

func TestSecureTextFieldDesenseAndFocusedPassword(t *testing.T) {
	raw := []RawAXNode{
		{Role: "AXTextField", Subrole: "AXSecureTextField", Label: "Password", Value: "s3cr3t!", X: 10, Y: 20, W: 200, H: 40, Enabled: true, Focused: true},
		{Role: "AXTextField", Label: "Email", Value: "alice@example.com", X: 10, Y: 80, W: 200, H: 40, Enabled: true, Focused: false},
	}
	obs := BuildObservation(raw, 1179, 2556, 3, "com.example.app", "axp-translator")
	if len(obs.Nodes) != 2 {
		t.Fatalf("expected 2 nodes, got %d", len(obs.Nodes))
	}
	pw := obs.Nodes[0]
	if pw.Text != "" {
		t.Fatalf("password node leaked text: %q", pw.Text)
	}
	if !pw.HasTrait("password") || !pw.HasTrait("focused") {
		t.Fatalf("password node traits = %v, want password+focused", pw.Traits)
	}
	if !HasFocusedPasswordField(obs) {
		t.Fatal("expected HasFocusedPasswordField to return true")
	}

	raw[0].Focused = false
	obs2 := BuildObservation(raw, 1179, 2556, 3, "com.example.app", "axp-translator")
	if HasFocusedPasswordField(obs2) {
		t.Fatal("expected HasFocusedPasswordField to return false when unfocused")
	}
}

func TestParseCompactLogLine(t *testing.T) {
	e := parseCompactLogLine("2026-12-17 18:10:01.123456 E SpringBoard[1234:5678] [UI] something failed")
	if e.Time != "18:10:01.123" || e.Process != "SpringBoard" || e.Level != "error" || e.Message != "[UI] something failed" {
		t.Fatalf("unexpected parsed log entry: %+v", e)
	}
	w := parseCompactLogLine("2026-12-17 18:10:02.000 W MyApp[42:99] slow query")
	if w.Level != "warn" || w.Process != "MyApp" || w.Message != "slow query" {
		t.Fatalf("unexpected warn log entry: %+v", w)
	}
}

func TestParseSimctlRuntimes(t *testing.T) {
	raw := []byte(`{
		"runtimes": [
			{"identifier":"com.apple.CoreSimulator.SimRuntime.watchOS-11-0","name":"watchOS 11.0","version":"11.0","buildversion":"22R349","platform":"watchOS","isAvailable":true},
			{"identifier":"com.apple.CoreSimulator.SimRuntime.iOS-26-4","name":"iOS 26.4.1","version":"26.4.1","buildversion":"23E254a","platform":"iOS","isAvailable":true},
			{"identifier":"com.apple.CoreSimulator.SimRuntime.iOS-27-2","name":"iOS 27.2","version":"27.2","buildversion":"24C100","platform":"iOS","isAvailable":true},
			{"identifier":"com.apple.CoreSimulator.SimRuntime.iOS-17-0","name":"iOS 17.0","version":"17.0","buildversion":"21A328","platform":"iOS","isAvailable":false}
		]
	}`)
	rts, err := parseSimctlRuntimes(raw)
	if err != nil {
		t.Fatalf("parseSimctlRuntimes: %v", err)
	}
	if len(rts) != 4 {
		t.Fatalf("len(rts) = %d, want 4", len(rts))
	}
	if rts[0].Name != "iOS 27.2" || rts[1].Name != "iOS 26.4.1" || rts[2].Name != "watchOS 11.0" || rts[3].Available {
		t.Fatalf("unexpected runtime order: %+v", rts)
	}
}

func TestBuildSimctlLaunchCmd(t *testing.T) {
	args, env, err := buildSimctlLaunchCmd("UDID-1", "com.example.app", LaunchOptions{
		Terminate: true,
		Env: map[string]string{
			"Z_FLAG":   "1",
			"API_HOST": "http://127.0.0.1:8080/v1?a=1&b=2",
		},
		Args: []string{"-reset", "foo"},
	})
	if err != nil {
		t.Fatalf("buildSimctlLaunchCmd: %v", err)
	}
	wantArgs := []string{"launch", "--terminate-running-process", "UDID-1", "com.example.app", "-reset", "foo"}
	if len(args) != len(wantArgs) {
		t.Fatalf("args = %v, want %v", args, wantArgs)
	}
	for i := range wantArgs {
		if args[i] != wantArgs[i] {
			t.Fatalf("args[%d] = %q, want %q", i, args[i], wantArgs[i])
		}
	}
	wantEnv := []string{
		"SIMCTL_CHILD_API_HOST=http://127.0.0.1:8080/v1?a=1&b=2",
		"SIMCTL_CHILD_Z_FLAG=1",
	}
	if len(env) != len(wantEnv) || env[0] != wantEnv[0] || env[1] != wantEnv[1] {
		t.Fatalf("env = %v, want %v", env, wantEnv)
	}
	if _, _, err := buildSimctlLaunchCmd("UDID-1", "com.example.app", LaunchOptions{Env: map[string]string{"BAD=KEY": "1"}}); err == nil {
		t.Fatal("expected invalid env key to fail")
	}
}

func TestToolchainScreenshotStagesViaTempDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell fake simctl test requires unix")
	}
	dir := t.TempDir()
	argsLog := filepath.Join(dir, "simctl-args.txt")
	fakeSimctl := filepath.Join(dir, "fake-simctl")
	script := `#!/bin/sh
set -e
printf '%s\n' "$@" > "` + argsLog + `"
for last; do :; done
printf 'FAKEPNGDATA' > "$last"
`
	if err := os.WriteFile(fakeSimctl, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	tc := Toolchain{SimctlPath: fakeSimctl}
	outPath := filepath.Join(dir, "nested", "shot.jpg")
	if err := tc.Screenshot(context.Background(), "UDID-SIM-1", outPath); err != nil {
		t.Fatalf("Screenshot: %v", err)
	}

	gotBytes, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read final screenshot: %v", err)
	}
	if !bytes.Equal(gotBytes, []byte("FAKEPNGDATA")) {
		t.Fatalf("final screenshot bytes = %q, want FAKEPNGDATA", gotBytes)
	}

	rawArgs, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatalf("read simctl args log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawArgs)), "\n")
	if len(lines) < 5 {
		t.Fatalf("unexpected simctl args: %v", lines)
	}
	gotSimctlOut := lines[len(lines)-1]
	if gotSimctlOut == outPath {
		t.Fatalf("simctl received final destination %q directly instead of temp path", gotSimctlOut)
	}
	tmpRoot := filepath.Clean(os.TempDir())
	if !strings.HasPrefix(filepath.Clean(gotSimctlOut), tmpRoot+string(os.PathSeparator)) {
		t.Fatalf("simctl output path %q is not under os.TempDir() %q", gotSimctlOut, tmpRoot)
	}
	foundJPEGFlag := false
	for _, a := range lines {
		if a == "--type=jpeg" {
			foundJPEGFlag = true
			break
		}
	}
	if !foundJPEGFlag {
		t.Fatalf("expected --type=jpeg for .jpg output, got args: %v", lines)
	}
	if _, err := os.Stat(gotSimctlOut); !os.IsNotExist(err) {
		t.Fatalf("temp screenshot %q was not cleaned up (err=%v)", gotSimctlOut, err)
	}
	if _, err := os.Stat(filepath.Dir(gotSimctlOut)); !os.IsNotExist(err) {
		t.Fatalf("temp screenshot dir %q was not cleaned up (err=%v)", filepath.Dir(gotSimctlOut), err)
	}
}

func TestToolchainRunSimctlTimeoutKillsProcessGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix process group kill test")
	}
	dir := t.TempDir()
	childPIDFile := filepath.Join(dir, "child.pid")
	fakeSimctl := filepath.Join(dir, "hang-simctl")
	script := `#!/bin/sh
sleep 30 &
echo $! > "` + childPIDFile + `"
wait
`
	if err := os.WriteFile(fakeSimctl, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	tc := Toolchain{SimctlPath: fakeSimctl}
	// macOS 对新写入临时脚本的首次 execve 扫描可能超过 250ms，留足窗口待子进程落盘后再触发超时。
	ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := tc.runSimctl(ctx, nil, "io", "UDID-1", "screenshot", filepath.Join(dir, "out.png"))
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("runSimctl took too long to abort on timeout: %v", elapsed)
	}

	rawPID, rerr := os.ReadFile(childPIDFile)
	if rerr != nil {
		t.Fatalf("expected fake simctl to record child pid before timeout: %v", rerr)
	}
	childPID, perr := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if perr != nil || childPID <= 0 {
		t.Fatalf("invalid child pid %q: %v", string(rawPID), perr)
	}
	// 等待内核完成信号投递后确认孙子进程已消失，绝无孤儿残留。
	dead := false
	for range 20 {
		if kerr := syscall.Kill(childPID, 0); errors.Is(kerr, syscall.ESRCH) {
			dead = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !dead {
		_ = syscall.Kill(childPID, syscall.SIGKILL)
		t.Fatalf("child process %d survived process-group kill after simctl timeout", childPID)
	}
}
