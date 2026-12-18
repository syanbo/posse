package androiddevice

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

type testBridge func(context.Context, ...string) (string, error)

func (f testBridge) DeviceCommand(ctx context.Context, serial string, args ...string) (string, error) {
	if serial != "selected-usb" {
		return "", errors.New("wrong device")
	}
	return f(ctx, args...)
}
func fakeDevice(f testBridge) Device { return Device{Serial: "selected-usb", Bridge: f} }

type testApps struct{ testBridge }

func (f testApps) LauncherList(context.Context, string) (string, error) {
	return "INFO: List of apps:\n * The System Settings       test.settings\n - A name longer than the original thirty character limit\n                                  test.notes\n", nil
}
func TestAndroidLauncherActivityAndErrors(t *testing.T) {
	var count int
	f := testBridge(func(ctx context.Context, args ...string) (string, error) {
		count++
		if args[1] == "cmd" {
			return "test.notes/.Notes\ntest.settings/.Main\ntest.settings/.Other\n", nil
		}
		if !slices.Contains(args, "'test.notes/.Notes'") {
			t.Fatal("wrong activity", args)
		}
		return "Starting: Intent\nStatus: ok\n", nil
	})
	d := Device{testApps{f}, "selected-usb"}
	apps, err := d.Apps(t.Context())
	if err != nil || len(apps) != 2 || apps[0].Package != "test.notes" || !strings.HasPrefix(apps[0].Label, "A name longer") || apps[1].Label != "The System Settings" || !apps[1].System {
		t.Fatalf("apps %#v, %v", apps, err)
	}
	if err = d.Launch(t.Context(), apps[0].Activity); err != nil {
		t.Fatal(err)
	}
	if err = d.Launch(t.Context(), "app/.Main; echo secret"); err == nil || count != 2 {
		t.Fatal("non-activity accepted")
	}
	for _, out := range []string{"Error: activity not found", "Status: timeout", "unknown vendor reply", ""} {
		if startResult(out, nil) == nil {
			t.Fatalf("unexpected launch success %q", out)
		}
	}
	if err := startResult("Starting: Intent { cmp=com.example.ExceptionApp/.ExceptionActivity }\nStatus: ok\nActivity: com.example.ExceptionApp/.ExceptionActivity\n", nil); err != nil {
		t.Fatalf("valid activity containing Exception rejected: %v", err)
	}
}
func fakeFiles(ctx context.Context, args ...string) (string, error) {
	switch args[0] {
	case "shell":
		out, err := exec.CommandContext(ctx, "/bin/sh", "-c", strings.Join(args[1:], " ")).CombinedOutput()
		return string(out), err
	case "push", "pull":
		content, err := os.ReadFile(args[1])
		if err != nil {
			return "", err
		}
		return "", os.WriteFile(args[2], content, 0600)
	}
	return "", errors.New("unexpected device action")
}
func TestAndroidDeviceTransfersAndQuoting(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "dir ' $(whoami)")
	src := filepath.Join(t.TempDir(), "line\n'$x.txt")
	dst := filepath.Join(t.TempDir(), "local")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, ".nested"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	d := fakeDevice(fakeFiles)
	if err := d.Upload(t.Context(), src, dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := d.Upload(t.Context(), src, dir); err == nil {
		t.Fatal("existing phone file was replaced")
	}
	list, err := d.Files(t.Context(), dir)
	if err != nil || !slices.Equal(list, []Entry{{".nested", true}, {filepath.Base(src), false}}) {
		t.Fatalf("list %#v: %v", list, err)
	}
	remote := filepath.Join(dir, filepath.Base(src))
	if err = d.Download(t.Context(), remote, dst); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "first" {
		t.Fatal("bad downloaded content", err)
	}
	d = fakeDevice(func(ctx context.Context, args ...string) (string, error) {
		os.WriteFile(args[2], []byte("partial"), 0600)
		return "", errors.New("disconnected")
	})
	if err = d.Download(t.Context(), remote, dst); err == nil {
		t.Fatal("partial download reported success")
	}
	got, err = os.ReadFile(dst)
	if err != nil || string(got) != "first" {
		t.Fatal("partial download replaced local file")
	}
	leftovers, _ := os.ReadDir(filepath.Dir(dst))
	if len(leftovers) != 1 {
		t.Fatal("partial files remain")
	}
	if _, err = d.Files(t.Context(), "/sdcard/../private"); err == nil {
		t.Fatal("unclean Android path accepted")
	}
}
func TestAndroidProxyConfigurationAndMacCandidates(t *testing.T) {
	for _, bad := range []Proxy{{Host: "proxy", Port: "65536"}, {Host: "proxy", Port: "3128", Bypass: "*.example.org, x;bad"}, {Host: "proxy", Port: "3128", Bypass: "..example.org"}} {
		if _, err := bad.normalized(); err == nil {
			t.Fatal("invalid proxy accepted")
		}
	}
	gotProxy, err := (Proxy{Host: "proxy.example", Port: "3128", Bypass: ".example.org, 10.0.0.0/8, ::1, *.internal.local"}).normalized()
	if err != nil || gotProxy.Bypass != ".example.org,10.0.0.0/8,::1,*.internal.local" {
		t.Fatalf("valid bypass entries rejected: %+v, %v", gotProxy, err)
	}
	candidates, local := macProxyCandidates(" HTTPEnable : 1\n HTTPProxy : 127.0.0.1\n HTTPPort : 8888\n HTTPSEnable : 1\n HTTPSProxy : proxy.example\n HTTPSPort : 3128", []string{"192.0.2.12"})
	if !local || !slices.Equal(candidates, []Proxy{{Host: "192.0.2.12", Port: "8888"}, {Host: "proxy.example", Port: "3128"}}) {
		t.Fatal("bad Mac candidates", candidates)
	}
}
func TestAndroidDeviceChangesNeedConfirmation(t *testing.T) {
	n := 0
	d := fakeDevice(func(ctx context.Context, args ...string) (string, error) {
		n++
		switch args[0] {
		case "install":
			return "Failure [INSTALL_FAILED_INVALID_APK]", nil
		case "reboot":
			return "", nil
		}
		if slices.Contains(args, "show_touches") {
			return "0", nil
		}
		return "Error: unavailable", nil
	})
	if err := d.SetTouches(t.Context(), true); err == nil {
		t.Fatal("failed change reported success")
	}
	if err := d.Hotspot(t.Context()); err == nil {
		t.Fatal("missing settings activity reported success")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := d.Reboot(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatal("unrequested action", n)
	}
}

func TestDisplayPowerParsing(t *testing.T) {
	if got := parsePowerWakefulness("  mWakefulness=Dozing\n"); got != DisplayOff {
		t.Fatalf("Dozing = %v", got)
	}
	if got := parsePowerWakefulness("  mWakefulness=GoingToSleep\n"); got != DisplayOff {
		t.Fatalf("GoingToSleep = %v", got)
	}
	if got := parsePowerWakefulness("  mWakefulness=Awake\n"); got != DisplayOn {
		t.Fatalf("Awake = %v", got)
	}
	if got := parseDisplayState("Display Id=0\n  Display State=OFF\nDisplay Id=1\n  Display State=ON\n"); got != DisplayOff {
		t.Fatalf("primary OFF = %v", got)
	}
	if got := parseDisplayState("Display Id=0\n  Display State=ON\n"); got != DisplayOn {
		t.Fatalf("primary ON = %v", got)
	}
}

func TestReadFileFilterTruncationAndFindFilesRich(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "app.log")
	content := "14:30 info start\n14:35 warn old\n14:44 error login failed\n14:45 error retry ok\n"
	if err := os.WriteFile(logPath, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	d := fakeDevice(fakeFiles)

	// 默认 head 截断应报告精确 TotalBytes 与 Truncated=true
	headRes, err := d.ReadFile(t.Context(), logPath, ReadFileOptions{MaxBytes: 20})
	if err != nil {
		t.Fatal(err)
	}
	if !headRes.Truncated || headRes.TotalBytes != int64(len(content)) || headRes.ShownBytes != 20 {
		t.Fatalf("headRes = %+v, want truncated 20/%d", headRes, len(content))
	}

	// --tail N 返回最新行且未触发字节截断时 Truncated=false
	tailRes, err := d.ReadFile(t.Context(), logPath, ReadFileOptions{TailLines: 2, MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	if tailRes.Truncated || !strings.Contains(string(tailRes.Content), "14:45 error retry ok") || strings.Contains(string(tailRes.Content), "14:30") {
		t.Fatalf("tailRes = %+v content=%q", tailRes, string(tailRes.Content))
	}

	// --grep + --tail 组合过滤
	grepRes, err := d.ReadFile(t.Context(), logPath, ReadFileOptions{Grep: "error", TailLines: 1, MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	if grepRes.Truncated || strings.TrimSpace(string(grepRes.Content)) != "14:45 error retry ok" {
		t.Fatalf("grepRes = %+v content=%q", grepRes, string(grepRes.Content))
	}

	// grep 零匹配不应报错，但非法正则必须返回错误
	missRes, err := d.ReadFile(t.Context(), logPath, ReadFileOptions{Grep: "no-such-token", MaxBytes: 1024})
	if err != nil || len(missRes.Content) != 0 || missRes.Truncated {
		t.Fatalf("missRes = %+v err=%v", missRes, err)
	}
	if _, err := d.ReadFile(t.Context(), logPath, ReadFileOptions{Grep: "[unclosed", Regex: true, MaxBytes: 1024}); err == nil {
		t.Fatal("expected invalid regex to return error")
	}

	// 多字节 UTF-8 日志截断不应产生无效 UTF-8 续字节
	utf8Path := filepath.Join(t.TempDir(), "zh.log")
	if err := os.WriteFile(utf8Path, []byte("一二三四五六七八九十\n"), 0600); err != nil {
		t.Fatal(err)
	}
	zhTail, err := d.ReadFile(t.Context(), utf8Path, ReadFileOptions{TailLines: 5, MaxBytes: 10})
	if err != nil || !zhTail.Truncated || !utf8.Valid(zhTail.Content) {
		t.Fatalf("zhTail = %+v valid=%v err=%v", zhTail, utf8.Valid(zhTail.Content), err)
	}

	// FindFilesRich 返回文件大小与修改时间
	rich, err := d.FindFilesRich(t.Context(), dir, ".log")
	if err != nil || len(rich) != 1 || rich[0].Name != "app.log" || rich[0].Size != int64(len(content)) || rich[0].ModTime <= 0 {
		t.Fatalf("FindFilesRich = %+v err=%v", rich, err)
	}
}

func TestKeyguardDarkModeAndLaunchNoWait(t *testing.T) {
	if locked, known := parseKeyguardLocked("KeyguardServiceDelegate\n  showing=true\n"); !known || !locked {
		t.Fatalf("KeyguardServiceDelegate showing=true => locked=%v known=%v", locked, known)
	}
	if locked, known := parseKeyguardLocked("  isKeyguardLocked=false\n"); !known || locked {
		t.Fatalf("isKeyguardLocked=false => locked=%v known=%v", locked, known)
	}
	if dark, known := parseDarkMode("Night mode: yes\n"); !known || !dark {
		t.Fatalf("Night mode: yes => dark=%v known=%v", dark, known)
	}
	if dark, known := parseDarkMode("Night mode: no\n"); !known || dark {
		t.Fatalf("Night mode: no => dark=%v known=%v", dark, known)
	}

	var gotArgs []string
	d := fakeDevice(func(ctx context.Context, args ...string) (string, error) {
		gotArgs = args
		return "Starting: Intent { act=android.intent.action.MAIN cmp=com.demo/.Main }\n", nil
	})
	if err := d.LaunchTargetWithOptions(t.Context(), "com.demo/.Main", true); err != nil {
		t.Fatalf("LaunchTargetWithOptions(noWait=true) err=%v", err)
	}
	if slices.Contains(gotArgs, "-W") {
		t.Fatalf("noWait=true should omit -W, got %v", gotArgs)
	}
}
