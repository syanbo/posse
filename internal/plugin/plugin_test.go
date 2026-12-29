package plugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"image"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestManifestValidation(t *testing.T) {
	valid := Manifest{
		SchemaVersion: CurrentSchemaVersion,
		ID:            "demo.tool",
		Name:          "Demo Tool",
		Version:       "0.1.0",
		Runtime:       RuntimeSpec{Type: RuntimeExec, Command: "bin/run.sh"},
		Contributes: Contributes{
			CLI: []CLICommand{{Name: "demo", Summary: "Demo command"}},
		},
	}
	if err := valid.Validate(""); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}

	// 内置一级命令保留字禁止插件劫持
	badCLI := valid
	badCLI.Contributes.CLI = []CLICommand{{Name: "hook"}}
	if err := badCLI.Validate(""); err == nil {
		t.Fatalf("expected reserved cli command 'hook' to be rejected")
	}

	// disclaim 仅允许独立 .app 包
	badDisclaim := valid
	badDisclaim.Runtime.Disclaim = true
	if err := badDisclaim.Validate(""); err == nil {
		t.Fatalf("expected bare executable with disclaim=true to be rejected")
	}
	goodDisclaim := valid
	goodDisclaim.Runtime.Command = "bin/Demo.app/Contents/MacOS/demo"
	goodDisclaim.Runtime.Disclaim = true
	if err := goodDisclaim.Validate(""); err != nil {
		t.Fatalf("expected .app bundle with disclaim=true to pass: %v", err)
	}

	// 未知伪沙箱权限必须被拒绝
	badCap := valid
	badCap.HostCapabilities = []string{"network"}
	if err := badCap.Validate(""); err == nil {
		t.Fatalf("expected unsupported capability 'network' to be rejected")
	}

	// 路径穿越必须被拒绝
	badPath := valid
	badPath.Runtime.Command = "../outside.sh"
	if err := badPath.Validate(""); err == nil {
		t.Fatalf("expected escaping runtime.command to be rejected")
	}
}

func TestParseColorAndVSCodeTheme(t *testing.T) {
	// 非法色值必须返回错误，严禁 panic
	for _, bad := range []string{"", "123456", "#12345", "#zzzzzz", "rgb(1,2,3)"} {
		if _, err := ParseColor(bad); err == nil {
			t.Errorf("ParseColor(%q) unexpectedly succeeded", bad)
		}
	}
	c, err := ParseColor("#1A2B3C80")
	if err != nil || c.R != 0x1a || c.G != 0x2b || c.B != 0x3c || c.A != 0x80 {
		t.Fatalf("ParseColor 8-digit = (%+v, %v)", c, err)
	}

	dir := t.TempDir()
	baseTheme := `{
		// base vscode theme with JSONC comments and trailing comma
		"colors": {
			"editor.background": "#1a1b26",
			"editor.foreground": "#c0caf5",
			"terminal.ansiRed": "#f7768e",
		},
	}`
	mainTheme := `{
		"include": "./base.json",
		"colors": {
			"sideBar.background": "#1a1b26cc",
			"activityBar.background": "#1a1b26",
			"panel.border": "#00000000",
			"button.background": "#7aa2f7",
			"editorWarning.foreground": "#ffff00",
			"editorError.foreground": "not-a-color"
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, "base.json"), []byte(baseTheme), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.json"), []byte(mainTheme), 0o644); err != nil {
		t.Fatal(err)
	}

	resolved, warns, err := LoadThemeContribution(dir, ThemeContribution{
		ID:         "tokyo",
		Name:       "Tokyo Night",
		Appearance: "dark",
		Format:     "vscode",
		Path:       "main.json",
	})
	if err != nil {
		t.Fatalf("LoadThemeContribution failed: %v", err)
	}
	if len(warns) == 0 {
		t.Fatalf("expected warning for invalid editorError.foreground")
	}
	// 底色必须压平为不透明
	if resolved.Palette.Side.A != 255 {
		t.Fatalf("expected opaque side color, got alpha=%d", resolved.Palette.Side.A)
	}
	// panel.border 为完全透明时必须回退默认分隔线，不能消失
	if resolved.Palette.Line.A < 10 {
		t.Fatalf("expected transparent panel.border to fall back, got alpha=%d", resolved.Palette.Line.A)
	}
	// card 与 canvas 相同时必须自动微调 canvas 保持卡片层级可见
	if resolved.Palette.Card == resolved.Palette.Canvas {
		t.Fatalf("expected card/canvas luminance guard to separate identical colors")
	}
	// 亮黄警告底色上的搜索文字必须是黑色以保证 WCAG 对比度
	if resolved.Palette.SearchText != (RGBA{0, 0, 0, 255}) {
		t.Fatalf("expected black search text on bright yellow highlight, got %+v", resolved.Palette.SearchText)
	}
	// include 继承的 terminal.ansiRed 必须生效
	if resolved.Terminal.Palette[1] != (RGBA{0xf7, 0x76, 0x8e, 255}) {
		t.Fatalf("expected included terminal.ansiRed, got %+v", resolved.Terminal.Palette[1])
	}
}

func TestBuiltinThemesAndDerivation(t *testing.T) {
	fams := BuiltinThemeFamilies()
	if len(fams) != 8 {
		t.Fatalf("expected 8 builtin theme families, got %d", len(fams))
	}
	if fams[3].ID != "claude" || fams[5].ID != "grok-bot" {
		t.Fatalf("expected slot 4=claude and slot 6=grok-bot, got %q and %q", fams[3].ID, fams[5].ID)
	}
	for _, removed := range []string{"catppuccin-latte", "catppuccin-mocha", "forest-light", "forest-dark"} {
		if _, ok := BuiltinThemeByID(removed); ok {
			t.Errorf("removed builtin theme %q should not exist", removed)
		}
	}
	if claudeDark, ok := BuiltinThemeByID("claude-dark"); !ok || claudeDark.UI.Background != mustRGBA("#1A1917") || claudeDark.UI.Accent != mustRGBA("#D77757") || claudeDark.Editor.Keyword != mustRGBA("#B1B9F9") {
		t.Fatalf("unexpected claude-dark theme: ok=%v bg=%+v accent=%+v kw=%+v", ok, claudeDark.UI.Background, claudeDark.UI.Accent, claudeDark.Editor.Keyword)
	}
	if grokDark, ok := BuiltinThemeByID("grok-bot-dark"); !ok || grokDark.UI.Background != mustRGBA("#161616") || grokDark.UI.Accent != mustRGBA("#4D9BFF") || grokDark.Editor.Keyword != mustRGBA("#BC97FF") {
		t.Fatalf("unexpected grok-bot-dark theme: ok=%v bg=%+v accent=%+v kw=%+v", ok, grokDark.UI.Background, grokDark.UI.Accent, grokDark.Editor.Keyword)
	}
	all := BuiltinThemes()
	if len(all) != 12 {
		t.Fatalf("expected 12 non-default builtin variants (5 pairs + 2 always-dark), got %d", len(all))
	}
	for _, th := range all {
		if _, ok := BuiltinThemeByID(th.ID); !ok {
			t.Errorf("BuiltinThemeByID(%q) missing", th.ID)
		}
		if th.Terminal.Cursor.A == 0 || th.Terminal.CursorText.A == 0 {
			t.Errorf("theme %q missing cursor colors", th.ID)
		}
		if th.Editor.Keyword.A == 0 || th.Editor.String.A == 0 || th.Editor.Comment.A == 0 {
			t.Errorf("theme %q missing derived editor syntax colors", th.ID)
		}
		if contrastRatio(th.UI.Text, th.UI.Background) < 4.5 {
			t.Errorf("theme %q text/bg contrast too low: %.2f", th.ID, contrastRatio(th.UI.Text, th.UI.Background))
		}
		if apcaContrast(th.UI.AccentText, th.UI.Accent) < 50 {
			t.Errorf("theme %q AccentText/Accent APCA contrast too low: %.2f", th.ID, apcaContrast(th.UI.AccentText, th.UI.Accent))
		}
		switch th.ID {
		case "claude-light", "claude-dark", "merino-light", "merino-dark", "grok-bot-light", "grok-bot-dark", "tokyo-night-light", "tokyo-night-dark", "coastal-linen-light":
			if th.UI.AccentText != mustRGBA("#FFFFFF") {
				t.Errorf("theme %q should use white AccentText, got %+v", th.ID, th.UI.AccentText)
			}
		case "coastal-linen-dark", "abyssal-trench", "cathode-amber":
			if th.UI.AccentText == mustRGBA("#FFFFFF") {
				t.Errorf("bright accent theme %q should use dark AccentText, got white", th.ID)
			}
		}
		if contrastRatio(th.Terminal.Palette[15], th.Terminal.Background) < 2.5 {
			t.Errorf("theme %q ANSI 15/bg contrast too low: %.2f", th.ID, contrastRatio(th.Terminal.Palette[15], th.Terminal.Background))
		}
		if th.Palette.Card == th.Palette.Canvas {
			t.Errorf("theme %q card and canvas must remain distinct", th.ID)
		}
	}
}

func TestSHMRingConcurrentAndSCM_RIGHTS(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	const w, h = 64, 64
	ringA, err := CreateSHMRing(t.TempDir(), w*h*4)
	if err != nil {
		t.Fatalf("CreateSHMRing: %v", err)
	}
	defer ringA.Close()

	// 验证经 Socketpair + SCM_RIGHTS 跨端传递匿名 FD 后可正常打开
	parentConn, childFile, err := Socketpair()
	if err != nil {
		t.Fatalf("Socketpair: %v", err)
	}
	defer parentConn.Close()
	defer childFile.Close()
	childConnRaw, err := os.OpenFile(childFile.Name(), os.O_RDWR, 0)
	_ = childConnRaw // 仅验证 FD 传递走 net.FileConn
	ucChild, err := fileToUnixConn(childFile)
	if err != nil {
		t.Fatalf("fileToUnixConn: %v", err)
	}
	defer ucChild.Close()

	sendErr := make(chan error, 1)
	go func() {
		sendErr <- SendFD(parentConn, ringA.File())
	}()
	recvFile, err := RecvFD(ucChild, "shm-recv")
	if err != nil {
		t.Fatalf("RecvFD: %v", err)
	}
	if err := <-sendErr; err != nil {
		t.Fatalf("SendFD: %v", err)
	}
	ringB, err := OpenSHMRingFromFile(recvFile)
	if err != nil {
		t.Fatalf("OpenSHMRingFromFile: %v", err)
	}
	defer ringB.Close()

	// 并发高频写读压测：每帧全屏填充同一校验字节，读者校验整帧绝无撕裂混合
	var stop atomic.Bool
	var tearCount atomic.Int64
	var readFrames atomic.Int64
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		var dst *image.RGBA
		var lastSeq uint64
		for !stop.Load() {
			var meta FrameMeta
			var ok bool
			dst, meta, ok, err = ringB.CopyLatest(dst, lastSeq)
			if err != nil {
				t.Errorf("CopyLatest error: %v", err)
				return
			}
			if !ok {
				continue
			}
			lastSeq = meta.Seq
			readFrames.Add(1)
			want := dst.Pix[0]
			for i := 0; i < len(dst.Pix); i += 4 {
				if dst.Pix[i] != want || dst.Pix[i+1] != want || dst.Pix[i+2] != want || dst.Pix[i+3] != 255 {
					tearCount.Add(1)
					break
				}
			}
		}
	}()

	frame := make([]byte, w*h*4)
	for i := 1; i <= 400 || (readFrames.Load() == 0 && i <= 4000); i++ {
		v := byte(i % 251)
		for p := 0; p < len(frame); p += 4 {
			frame[p] = v
			frame[p+1] = v
			frame[p+2] = v
			frame[p+3] = 255
		}
		if _, err := ringA.WriteRGBA(w, h, 0, int64(i), frame); err != nil {
			t.Fatalf("WriteRGBA %d: %v", i, err)
		}
		if i%20 == 0 && readFrames.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	stop.Store(true)
	wg.Wait()

	if tearCount.Load() != 0 {
		t.Fatalf("detected %d torn frames in SHM ring", tearCount.Load())
	}
	if readFrames.Load() == 0 {
		t.Fatalf("reader copied 0 frames")
	}
}

func TestProtoBidirectionalAndCancel(t *testing.T) {
	parentConn, childFile, err := Socketpair()
	if err != nil {
		t.Fatal(err)
	}
	defer parentConn.Close()
	defer childFile.Close()
	childConn, err := fileToUnixConn(childFile)
	if err != nil {
		t.Fatal(err)
	}
	defer childConn.Close()

	host := NewConn(parentConn)
	guest := NewConn(childConn)

	go func() {
		_ = guest.SendHello(HelloMessage{ID: "demo.rpc", Version: "1.0.0"})
	}()
	h, err := host.ReadHello(2 * time.Second)
	if err != nil || h.ID != "demo.rpc" {
		t.Fatalf("ReadHello = (%+v, %v)", h, err)
	}

	canceled := make(chan struct{}, 1)
	guest.Handle("echo", func(ctx context.Context, params json.RawMessage) (any, error) {
		return map[string]string{"raw": string(params)}, nil
	})
	guest.Handle("slow", func(ctx context.Context, params json.RawMessage) (any, error) {
		<-ctx.Done()
		canceled <- struct{}{}
		return nil, ctx.Err()
	})
	host.StartLoop()
	guest.StartLoop()

	var out map[string]string
	if err := host.Call(context.Background(), "echo", map[string]int{"n": 42}, &out); err != nil {
		t.Fatalf("echo call: %v", err)
	}
	if !strings.Contains(out["raw"], "42") {
		t.Fatalf("unexpected echo result: %+v", out)
	}

	cctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	if err := host.Call(cctx, "slow", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatalf("expected guest slow handler to receive rpc.cancel")
	}
}

func TestScriptsDiscoverAndRun(t *testing.T) {
	home := t.TempDir()
	sdir := ScriptsDir(home)
	if err := os.MkdirAll(sdir, 0o755); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(sdir, "hello.sh")
	src := "#!/usr/bin/env bash\n# @posse.title Say Hello\n# @posse.description Greeting script\n# @posse.mode toast\necho \"hi:$1:$POSSE_SCRIPT_NAME\"\n"
	if err := os.WriteFile(scriptPath, []byte(src), 0o755); err != nil {
		t.Fatal(err)
	}
	// 非可执行文件应被跳过
	if err := os.WriteFile(filepath.Join(sdir, "ignored.txt"), []byte("noop"), 0o644); err != nil {
		t.Fatal(err)
	}

	list, err := DiscoverScripts(home)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "hello" || list[0].Title != "Say Hello" || list[0].Mode != "toast" {
		t.Fatalf("unexpected scripts: %+v", list)
	}

	var buf bytes.Buffer
	if err := RunScript(context.Background(), list[0], ScriptRunOptions{
		Home:   home,
		Args:   []string{"world"},
		Stdout: &buf,
	}); err != nil {
		t.Fatalf("RunScript: %v", err)
	}
	if strings.TrimSpace(buf.String()) != "hi:world:hello" {
		t.Fatalf("unexpected script output: %q", buf.String())
	}
}

func TestSkillsSyncTakeoverAndIsolation(t *testing.T) {
	userHome := t.TempDir()
	pdir := t.TempDir()
	skDir := filepath.Join(pdir, "skills", "posse-android")
	if err := os.MkdirAll(skDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skDir, "SKILL.md"), []byte("---\nname: posse-android\ndescription: Android plugin\n---\n\nRun posse android guide.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 模拟老版本遗留的 managed-by: posse 技能与 .skill-lock.json 记录
	legacyDir := filepath.Join(userHome, ".agents", "skills", "posse-android")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "SKILL.md"), []byte("---\nname: posse-android\nmetadata:\n  managed-by: posse\n---\nold\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userHome, ".agents", ".skill-lock.json"), []byte(`{"skills":{"posse-android":{"sourceType":"local"},"keep-me":{"sourceType":"github"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	p := Installed{
		Dir: pdir,
		Manifest: Manifest{
			SchemaVersion: 1,
			ID:            OfficialAndroid,
			Name:          "Android",
			Version:       "1.0.0",
			Contributes:   Contributes{Skills: []string{"skills/posse-android"}},
		},
	}
	if err := SyncPluginSkills(userHome, p); err != nil {
		t.Fatalf("SyncPluginSkills takeover failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(legacyDir, "SKILL.md"))
	if err != nil || !strings.Contains(string(got), "managed-by: posse-plugin:posse.android") {
		t.Fatalf("expected updated plugin marker, got %q (%v)", string(got), err)
	}
	// 验证 Claude 与 Antigravity 相对软链均已建立
	for _, link := range []string{
		filepath.Join(userHome, ".claude", "skills", "posse-android"),
		filepath.Join(userHome, ".gemini", "config", "skills", "posse-android"),
	} {
		if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("expected symlink at %s", link)
		}
	}
	// 验证 .skill-lock.json 中仅清除了 posse-android，保留 keep-me
	lockRaw, _ := os.ReadFile(filepath.Join(userHome, ".agents", ".skill-lock.json"))
	if strings.Contains(string(lockRaw), "posse-android") || !strings.Contains(string(lockRaw), "keep-me") {
		t.Fatalf("unexpected lock file after sync: %s", string(lockRaw))
	}

	// 卸载移除应清理技能与软链
	if err := RemovePluginSkills(userHome, p); err != nil {
		t.Fatalf("RemovePluginSkills: %v", err)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("expected skill dir removed")
	}
}

func TestInstallerOfficialSignedAndTarSlip(t *testing.T) {
	home := t.TempDir()
	reg, err := NewRegistry(home)
	if err != nil {
		t.Fatal(err)
	}

	// 构造一个合法主题插件 tar.gz 并使用 Ed25519 签发测试清单
	archivePath := filepath.Join(t.TempDir(), "posse.demo.tar.gz")
	manifestJSON := `{"schemaVersion":1,"id":"posse.demo","name":"Demo","version":"0.2.0","runtime":{"type":"none"}}`
	writeTestTarGz(t, archivePath, map[string]string{
		"posse.demo/plugin.json": manifestJSON,
	})
	sum, err := fileSHA256(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			rm := ReleaseManifest{
				ID:      "posse.demo",
				Version: "0.2.0",
				Assets: map[string]ReleaseAsset{
					runtime.GOOS + "-" + runtime.GOARCH: {
						URL:    srv.URL + "/archive.tar.gz",
						SHA256: sum,
					},
				},
			}
			_ = SignReleaseManifest(&rm, priv)
			_ = json.NewEncoder(w).Encode(rm)
		case "/archive.tar.gz":
			_, _ = w.Write(archiveBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	installed, err := InstallOfficial(
		context.Background(),
		reg,
		OfficialEntry{ID: "posse.demo", ManifestURL: srv.URL + "/manifest.json"},
		base64.StdEncoding.EncodeToString(pub),
		srv.Client(),
		nil,
	)
	if err != nil {
		t.Fatalf("InstallOfficial failed: %v", err)
	}
	if installed.Manifest.ID != "posse.demo" || installed.State.Source != "official" {
		t.Fatalf("unexpected installed plugin: %+v", installed)
	}

	// 验证 TarSlip 路径穿越被拒绝
	badTar := filepath.Join(t.TempDir(), "evil.tar.gz")
	writeTestTarGz(t, badTar, map[string]string{
		"../escape.txt": "bad",
	})
	if _, err := InstallFromArchive(reg, badTar, "", "local", nil); err == nil {
		t.Fatalf("expected TarSlip archive to be rejected")
	}
}

func writeTestTarGz(t *testing.T, outPath string, files map[string]string) {
	t.Helper()
	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		hdr := &tar.Header{
			Name: name,
			Mode: 0o644,
			Size: int64(len(body)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	_ = sha256.New()
	_ = hex.EncodeToString(nil)
}

func fileToUnixConn(f *os.File) (*net.UnixConn, error) {
	c, err := net.FileConn(f)
	if err != nil {
		return nil, err
	}
	uc, ok := c.(*net.UnixConn)
	if !ok {
		c.Close()
		return nil, errors.New("not unix conn")
	}
	return uc, nil
}

// TestHelperRPCPlugin 供 TestManagerLockGateAndSubprocess 作为真实子进程入口运行。
func TestHelperRPCPlugin(t *testing.T) {
	if os.Getenv("POSSE_PLUGIN_TEST_HELPER") != "1" {
		return
	}
	f := os.NewFile(3, "plugin-fd")
	if f == nil {
		os.Exit(2)
	}
	uc, err := fileToUnixConn(f)
	if err != nil {
		os.Exit(3)
	}
	conn := NewConn(uc)
	StartParentWatchdog(conn)
	if err := conn.SendHello(HelloMessage{ID: os.Getenv("POSSE_PLUGIN_ID"), Version: "0.1.0"}); err != nil {
		os.Exit(4)
	}
	conn.Handle("plugin.init", func(ctx context.Context, params json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, nil
	})
	conn.Handle("ping", func(ctx context.Context, params json.RawMessage) (any, error) {
		return map[string]string{"pong": os.Getenv("POSSE_PLUGIN_ID")}, nil
	})
	conn.Handle("plugin.shutdown", func(ctx context.Context, params json.RawMessage) (any, error) {
		go func() {
			time.Sleep(10 * time.Millisecond)
			os.Exit(0)
		}()
		return map[string]bool{"bye": true}, nil
	})
	conn.StartLoop()
	<-conn.Done()
	os.Exit(0)
}

func TestManagerLockGateAndSubprocess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only")
	}
	home := t.TempDir()
	pdir := filepath.Join(PluginsDir(home), "posse.echo")
	binDir := filepath.Join(pdir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapper := "#!/bin/sh\nPOSSE_PLUGIN_TEST_HELPER=1 exec \"" + testExe + "\" -test.run=^TestHelperRPCPlugin$\n"
	if err := os.WriteFile(filepath.Join(binDir, "run.sh"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	m := Manifest{
		SchemaVersion: CurrentSchemaVersion,
		ID:            "posse.echo",
		Name:          "Echo",
		Version:       "0.1.0",
		Runtime:       RuntimeSpec{Type: RuntimeRPC, Command: "bin/run.sh"},
	}
	if err := writeJSONFile(filepath.Join(pdir, ManifestFilename), m); err != nil {
		t.Fatal(err)
	}

	reg, err := NewRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	lockReady := make(chan struct{})
	mgr := NewManager(reg, ManagerOptions{Home: home, LockReady: lockReady})
	defer mgr.Shutdown(context.Background())

	// possed.lock 未就绪时必须挂起并响应 ctx 取消，绝不提前双开插件
	shortCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := mgr.EnsureRunning(shortCtx, "posse.echo"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected LockReady gate to block startup, got %v", err)
	}

	close(lockReady)
	var out map[string]string
	if err := mgr.Call(context.Background(), "posse.echo", "ping", nil, &out); err != nil {
		t.Fatalf("Manager.Call ping failed: %v", err)
	}
	if out["pong"] != "posse.echo" {
		t.Fatalf("unexpected ping response: %+v", out)
	}

	// 验证活跃事务阻断 handoff 开关与状态统计
	endTx := mgr.BeginTransaction("posse.echo")
	if !mgr.HasActiveTransactions() {
		t.Fatalf("expected HasActiveTransactions=true")
	}
	endTx()
	if mgr.HasActiveTransactions() {
		t.Fatalf("expected HasActiveTransactions=false after release")
	}

	sts := mgr.Statuses(context.Background())
	if len(sts) != 1 || !sts[0].Running || sts[0].PID <= 0 {
		t.Fatalf("unexpected runtime status: %+v", sts)
	}

	if err := mgr.Stop(context.Background(), "posse.echo"); err != nil {
		t.Fatalf("Manager.Stop failed: %v", err)
	}
	sts = mgr.Statuses(context.Background())
	if len(sts) != 1 || sts[0].Running {
		t.Fatalf("expected plugin stopped, got %+v", sts)
	}
}

func TestResolveAndInstallFromURL(t *testing.T) {
	// 1. 测试 ResolveInstallURL 各种合法与非法输入
	cases := []struct {
		in      string
		wantURL string
		wantSrc string
		wantErr bool
	}{
		{"syanbo/demo-theme", "https://github.com/syanbo/demo-theme/archive/HEAD.zip", "github", false},
		{"https://github.com/syanbo/demo-theme", "https://github.com/syanbo/demo-theme/archive/HEAD.zip", "github", false},
		{"https://github.com/syanbo/demo-theme.git", "https://github.com/syanbo/demo-theme/archive/HEAD.zip", "github", false},
		{"https://example.com/releases/my-plugin.zip", "https://example.com/releases/my-plugin.zip", "url", false},
		{"https://github.com/syanbo/posse/releases/latest/download/demo.tar.gz", "https://github.com/syanbo/posse/releases/latest/download/demo.tar.gz", "github", false},
		{"http://example.com/plugin.zip", "", "", true},
		{"../evil/repo", "", "", true},
		{"https://example.com/not-an-archive", "", "", true},
		{"", "", "", true},
	}
	for _, tc := range cases {
		gotURL, gotSrc, err := ResolveInstallURL(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ResolveInstallURL(%q) expected error, got (%q, %q)", tc.in, gotURL, gotSrc)
			}
			continue
		}
		if err != nil || gotURL != tc.wantURL || gotSrc != tc.wantSrc {
			t.Errorf("ResolveInstallURL(%q) = (%q, %q, %v), want (%q, %q, nil)", tc.in, gotURL, gotSrc, err, tc.wantURL, tc.wantSrc)
		}
	}

	// 2. 测试 InstallFromURL 从本地 HTTP 测试服务器下载嵌套根目录 zip 并安装
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	addFile := func(name, content string) {
		t.Helper()
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	addFile("demo-repo-main/plugin.json", `{
  "schemaVersion": 1,
  "id": "demo.url-theme",
  "name": "URL Theme",
  "version": "1.0.0",
  "runtime": {"type": "none"},
  "contributes": {
    "themes": [{"id": "url-dark", "name": "URL Dark", "appearance": "dark", "format": "posse", "path": "themes/dark.json"}]
  }
}`)
	addFile("demo-repo-main/themes/dark.json", `{"background":"#111318","surface":"#181b22","text":"#e5e7eb","accent":"#60a5fa"}`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	payload := zipBuf.Bytes()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/demo-theme.zip" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	home := t.TempDir()
	reg, err := NewRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	inst, err := InstallFromURL(context.Background(), reg, srv.URL+"/demo-theme.zip", srv.Client(), nil)
	if err != nil {
		t.Fatalf("InstallFromURL failed: %v", err)
	}
	if inst.Manifest.ID != "demo.url-theme" || !inst.State.Enabled || inst.State.Source != "url" {
		t.Fatalf("unexpected installed plugin: %+v", inst)
	}
}

func TestCompareVersionsAndCheckOfficialUpdates(t *testing.T) {
	if CompareVersions("0.2.0", "0.1.0") <= 0 ||
		CompareVersions("0.10.0", "0.2.0") <= 0 ||
		CompareVersions("v0.2.0", "0.2.0") != 0 ||
		CompareVersions("0.2.0", "0.2.0-rc1") <= 0 ||
		CompareVersions("0.2.0-rc.10", "0.2.0-rc.2") <= 0 ||
		CompareVersions("0.1.0", "0.2.0") >= 0 {
		t.Fatalf("CompareVersions returned unexpected ordering")
	}

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	plat := runtime.GOOS + "-" + runtime.GOARCH

	androidManifest := ReleaseManifest{
		ID:      OfficialAndroid,
		Version: "0.2.0",
		Assets:  map[string]ReleaseAsset{plat: {URL: "https://example.com/android.zip", SHA256: "abc"}},
	}
	if err := SignReleaseManifest(&androidManifest, priv); err != nil {
		t.Fatal(err)
	}
	iosManifest := ReleaseManifest{
		ID:      OfficialIOS,
		Version: "0.1.0",
		Assets:  map[string]ReleaseAsset{plat: {URL: "https://example.com/ios.zip", SHA256: "def"}},
	}
	if err := SignReleaseManifest(&iosManifest, priv); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/android.json":
			_ = json.NewEncoder(w).Encode(androidManifest)
		case "/ios.json":
			_ = json.NewEncoder(w).Encode(iosManifest)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	catalog := []OfficialEntry{
		{ID: OfficialAndroid, ManifestURL: srv.URL + "/android.json"},
		{ID: OfficialIOS, ManifestURL: srv.URL + "/ios.json"},
	}
	installed := []Installed{
		{Manifest: Manifest{ID: OfficialAndroid, Version: "0.1.0"}, State: EntryState{Source: "official"}},
		{Manifest: Manifest{ID: OfficialIOS, Version: "0.1.0"}, State: EntryState{Source: "official"}},
	}

	updates, err := CheckOfficialUpdates(context.Background(), installed, catalog, pubB64, srv.Client())
	if err != nil {
		t.Fatalf("CheckOfficialUpdates: %v", err)
	}
	if len(updates) != 1 || updates[OfficialAndroid].Version != "0.2.0" {
		t.Fatalf("expected only android 0.2.0 update, got %+v", updates)
	}

	// link 本地软链开发版（含未写入 plugins.json 的磁盘符号链接）不提示远端覆盖更新
	linked := []Installed{
		{Manifest: Manifest{ID: OfficialAndroid, Version: "0.1.0"}, State: EntryState{Source: "link"}},
		{Manifest: Manifest{ID: OfficialAndroid, Version: "0.1.0"}, State: EntryState{Source: "local"}, IsSymlink: true},
	}
	updatesLinked, err := CheckOfficialUpdates(context.Background(), linked, catalog, pubB64, srv.Client())
	if err != nil || len(updatesLinked) != 0 {
		t.Fatalf("expected link/symlink plugin skipped, got updates=%+v err=%v", updatesLinked, err)
	}
}

func TestPluginTransactionEventLifecycle(t *testing.T) {
	rp := &runningPlugin{id: OfficialAndroid}
	m := &Manager{running: map[string]*runningPlugin{OfficialAndroid: rp}}

	if m.HasActiveTransactions() {
		t.Fatal("expected no active transactions initially")
	}
	// 重复 begin 同一 ID 幂等去重
	if rp.applyTransactionEvent(TransactionEvent{ID: "rec-1", Action: "begin", Kind: "recording"}) {
		t.Fatal("begin should not report becameZero")
	}
	if rp.applyTransactionEvent(TransactionEvent{ID: "rec-1", Action: "begin", Kind: "recording"}) {
		t.Fatal("duplicate begin should not report becameZero")
	}
	if got := rp.activeTx.Load(); got != 1 || !m.HasActiveTransactions() {
		t.Fatalf("activeTx = %d, HasActiveTransactions = %v", got, m.HasActiveTransactions())
	}

	// 与宿主侧 BeginTransaction 叠加计数互不干扰
	endHost := m.BeginTransaction(OfficialAndroid)
	if got := rp.activeTx.Load(); got != 2 {
		t.Fatalf("expected activeTx=2 with host+plugin tx, got %d", got)
	}
	if rp.applyTransactionEvent(TransactionEvent{ID: "rec-1", Action: "end"}) {
		t.Fatal("ending plugin tx while host tx remains should not report becameZero")
	}
	if got := rp.activeTx.Load(); got != 1 {
		t.Fatalf("expected activeTx=1 after plugin tx ended, got %d", got)
	}
	// 重复 end 不会下溢
	if rp.applyTransactionEvent(TransactionEvent{ID: "rec-1", Action: "end"}) {
		t.Fatal("duplicate end should not report becameZero")
	}
	endHost()
	if got := rp.activeTx.Load(); got != 0 || m.HasActiveTransactions() {
		t.Fatalf("expected activeTx=0 after all ended, got %d", got)
	}

	// 仅插件事务从 1 归 0 时应返回 becameZero=true
	rp.applyTransactionEvent(TransactionEvent{ID: "rec-2", Action: "begin", Kind: "recording"})
	if !rp.applyTransactionEvent(TransactionEvent{ID: "rec-2", Action: "end"}) {
		t.Fatal("expected becameZero=true when last plugin tx ends")
	}
}

func TestPluginTransactionWireRoundTrip(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	hostConn := NewConn(c1)
	pluginConn := NewConn(c2)

	rp := &runningPlugin{id: OfficialAndroid, conn: hostConn}
	m := &Manager{running: map[string]*runningPlugin{OfficialAndroid: rp}}

	gotStopAll := make(chan struct{}, 1)
	pluginConn.OnEvent(func(event string, _ json.RawMessage) {
		if event == "surface.stopAllStreams" {
			select {
			case gotStopAll <- struct{}{}:
			default:
			}
		}
	})
	gotBegin := make(chan struct{}, 1)
	hostConn.OnEvent(func(event string, params json.RawMessage) {
		if event != EventTransaction {
			return
		}
		var ev TransactionEvent
		if json.Unmarshal(params, &ev) == nil {
			becameZero := rp.applyTransactionEvent(ev)
			if ev.Action == "begin" {
				select {
				case gotBegin <- struct{}{}:
				default:
				}
			}
			if becameZero && rp.surfaceViewers.Load() == 0 {
				_ = rp.conn.Notify("surface.stopAllStreams", nil)
			}
		}
	})

	hostConn.StartLoop()
	pluginConn.StartLoop()
	defer hostConn.Close()
	defer pluginConn.Close()

	// 模拟关窗后无观看者但有活跃录屏：BeginTransaction 后 activeTx=1，EndTransaction 后归 0 并收到 stopAllStreams。
	pluginConn.BeginTransaction("cli-rec:rec_wire_1", "recording")
	select {
	case <-gotBegin:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for BeginTransaction wire event")
	}
	if !m.HasActiveTransactions() {
		t.Fatal("expected HasActiveTransactions=true after BeginTransaction")
	}
	// 观看者为 0 时调用 SetSurfaceViewers(0) 不应提前发 stopAllStreams
	m.SetSurfaceViewers(OfficialAndroid, 0)
	select {
	case <-gotStopAll:
		t.Fatal("unexpected surface.stopAllStreams while transaction is active")
	case <-time.After(50 * time.Millisecond):
	}

	pluginConn.EndTransaction("cli-rec:rec_wire_1")
	select {
	case <-gotStopAll:
	case <-time.After(2 * time.Second):
		t.Fatal("expected surface.stopAllStreams once last transaction ended with 0 viewers")
	}
	if m.HasActiveTransactions() {
		t.Fatal("expected HasActiveTransactions=false after EndTransaction")
	}
}

func TestInstallerHTTPClientAndStallTimeout(t *testing.T) {
	c := defaultPluginHTTPClient()
	if c != defaultPluginHTTPClient() {
		t.Fatal("defaultPluginHTTPClient should reuse singleton client and connection pool")
	}
	if c.Timeout != 0 {
		t.Fatalf("defaultPluginHTTPClient should not set total Timeout, got %v", c.Timeout)
	}
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil || tr.ResponseHeaderTimeout != downloadHeaderTimeout {
		t.Fatalf("unexpected transport config: ok=%v proxy=%v hdrTimeout=%v", ok, tr != nil && tr.Proxy != nil, tr.ResponseHeaderTimeout)
	}

	home := t.TempDir()
	reg, err := NewRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(t.TempDir(), "posse.slow.tar.gz")
	writeTestTarGz(t, archivePath, map[string]string{
		"posse.slow/plugin.json": `{"schemaVersion":1,"id":"posse.slow","name":"Slow","version":"0.1.0","runtime":{"type":"none"}}`,
	})
	sum, err := fileSHA256(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	archiveBytes, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	origStall := downloadStallTimeout
	origManifestTimeout := manifestFetchTimeout
	t.Cleanup(func() {
		downloadStallTimeout = origStall
		manifestFetchTimeout = origManifestTimeout
	})

	t.Run("manifest body timeout wraps url error", func(t *testing.T) {
		manifestFetchTimeout = 80 * time.Millisecond
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"posse.slow"`))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		}))
		defer srv.Close()

		_, err := FetchOfficialManifest(
			context.Background(),
			OfficialEntry{ID: "posse.slow", ManifestURL: srv.URL + "/manifest.json"},
			base64.StdEncoding.EncodeToString(pub),
			srv.Client(),
		)
		var ue *url.Error
		if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &ue) {
			t.Fatalf("expected wrapped *url.Error with DeadlineExceeded, got %T: %v", err, err)
		}
		manifestFetchTimeout = origManifestTimeout
	})

	t.Run("stalled download cancels with url timeout", func(t *testing.T) {
		downloadStallTimeout = 80 * time.Millisecond
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/manifest.json":
				rm := ReleaseManifest{
					ID:      "posse.slow",
					Version: "0.1.0",
					Assets: map[string]ReleaseAsset{
						runtime.GOOS + "-" + runtime.GOARCH: {
							URL:    srv.URL + "/archive.tar.gz",
							SHA256: sum,
						},
					},
				}
				_ = SignReleaseManifest(&rm, priv)
				_ = json.NewEncoder(w).Encode(rm)
			case "/archive.tar.gz":
				w.Header().Set("Content-Length", "999999")
				_, _ = w.Write(archiveBytes[:16])
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-r.Context().Done()
			}
		}))
		defer srv.Close()

		_, err := InstallOfficial(
			context.Background(),
			reg,
			OfficialEntry{ID: "posse.slow", ManifestURL: srv.URL + "/manifest.json"},
			base64.StdEncoding.EncodeToString(pub),
			srv.Client(),
			nil,
		)
		var ue *url.Error
		if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &ue) {
			t.Fatalf("expected wrapped *url.Error with DeadlineExceeded, got %T: %v", err, err)
		}
	})

	t.Run("steady slow stream completes past stall window", func(t *testing.T) {
		downloadStallTimeout = 250 * time.Millisecond
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/manifest.json":
				rm := ReleaseManifest{
					ID:      "posse.slow",
					Version: "0.1.0",
					Assets: map[string]ReleaseAsset{
						runtime.GOOS + "-" + runtime.GOARCH: {
							URL:    srv.URL + "/archive.tar.gz",
							SHA256: sum,
						},
					},
				}
				_ = SignReleaseManifest(&rm, priv)
				_ = json.NewEncoder(w).Encode(rm)
			case "/archive.tar.gz":
				// 分 5 段、总计 ~280ms > 250ms 停滞窗口，每段间隔 70ms（留足 180ms 调度余量），应顺利下完。
				chunks := 5
				step := max(1, len(archiveBytes)/chunks)
				for off := 0; off < len(archiveBytes); off += step {
					end := min(len(archiveBytes), off+step)
					_, _ = w.Write(archiveBytes[off:end])
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
					if end < len(archiveBytes) {
						time.Sleep(70 * time.Millisecond)
					}
				}
			}
		}))
		defer srv.Close()

		inst, err := InstallOfficial(
			context.Background(),
			reg,
			OfficialEntry{ID: "posse.slow", ManifestURL: srv.URL + "/manifest.json"},
			base64.StdEncoding.EncodeToString(pub),
			srv.Client(),
			nil,
		)
		if err != nil {
			t.Fatalf("expected steady slow download to succeed, got %v", err)
		}
		if inst.Manifest.ID != "posse.slow" {
			t.Fatalf("unexpected installed manifest: %+v", inst.Manifest)
		}
	})

	t.Run("install from url uses default client and handles stall", func(t *testing.T) {
		downloadStallTimeout = 80 * time.Millisecond
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/ok.tar.gz":
				_, _ = w.Write(archiveBytes)
			case "/stall.tar.gz":
				w.Header().Set("Content-Length", "999999")
				_, _ = w.Write(archiveBytes[:16])
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-r.Context().Done()
			}
		}))
		defer srv.Close()

		// 传 nil 验证 defaultPluginHTTPClient（netproxy loopback 直连）可正常安装与触发停滞超时。
		inst, err := InstallFromURL(context.Background(), reg, srv.URL+"/ok.tar.gz", nil, nil)
		if err != nil || inst.Manifest.ID != "posse.slow" {
			t.Fatalf("InstallFromURL ok failed: inst=%+v err=%v", inst, err)
		}
		_, err = InstallFromURL(context.Background(), reg, srv.URL+"/stall.tar.gz", nil, nil)
		var ue *url.Error
		if !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &ue) {
			t.Fatalf("InstallFromURL stall expected *url.Error+DeadlineExceeded, got %T: %v", err, err)
		}
	})
}

func TestPluginSkillNamesAndOfficialCatalogSkills(t *testing.T) {
	got := PluginSkillNames(Installed{
		Manifest: Manifest{
			Contributes: Contributes{
				Skills: []string{"skills/posse-android", "./skills/posse-android/", "skills/extra-tool", ""},
			},
		},
	})
	want := []string{"posse-android", "extra-tool"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("PluginSkillNames = %v, want %v", got, want)
	}

	catalog := OfficialCatalog()
	byID := map[string]OfficialEntry{}
	for _, e := range catalog {
		byID[e.ID] = e
	}
	if len(byID[OfficialAndroid].Skills) != 1 || byID[OfficialAndroid].Skills[0] != "posse-android" {
		t.Fatalf("android official skills = %v, want [posse-android]", byID[OfficialAndroid].Skills)
	}
	if len(byID[OfficialIOS].Skills) != 1 || byID[OfficialIOS].Skills[0] != "posse-ios" {
		t.Fatalf("ios official skills = %v, want [posse-ios]", byID[OfficialIOS].Skills)
	}
}

func TestExtractArchiveBlocksSymlinkChainEscape(t *testing.T) {
	t.Run("tar.gz", func(t *testing.T) {
		outer := t.TempDir()
		dst := filepath.Join(outer, "stage", "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(outer, "evil.tar.gz")
		f, err := os.Create(archive)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		writeHdr := func(h *tar.Header, body string) {
			t.Helper()
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if body != "" {
				if _, err := tw.Write([]byte(body)); err != nil {
					t.Fatal(err)
				}
			}
		}
		writeHdr(&tar.Header{
			Name:     "sub/d1/d2/d3/d4/d5/link1",
			Typeflag: tar.TypeSymlink,
			Linkname: "../../../../..",
			Mode:     0o777,
		}, "")
		writeHdr(&tar.Header{
			Name:     "sub/d1/d2/d3/d4/d5/link1/escape",
			Typeflag: tar.TypeSymlink,
			Linkname: "../../../../..",
			Mode:     0o777,
		}, "")
		writeHdr(&tar.Header{
			Name:     "sub/escape/pwned.txt",
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len("pwned")),
		}, "pwned")
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		if err := extractTarGz(archive, dst); err == nil {
			t.Fatal("extractTarGz unexpectedly allowed symlink-chain escape")
		}
		if _, err := os.Stat(filepath.Join(outer, "pwned.txt")); !os.IsNotExist(err) {
			t.Fatalf("escaped file exists outside dst: %v", err)
		}
	})

	t.Run("zip", func(t *testing.T) {
		outer := t.TempDir()
		dst := filepath.Join(outer, "stage", "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := filepath.Join(outer, "evil.zip")
		f, err := os.Create(archive)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		addSymlink := func(name, target string) {
			t.Helper()
			hdr := &zip.FileHeader{Name: name, Method: zip.Store}
			hdr.SetMode(os.ModeSymlink | 0o777)
			w, err := zw.CreateHeader(hdr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(target)); err != nil {
				t.Fatal(err)
			}
		}
		addSymlink("sub/d1/d2/d3/d4/d5/link1", "../../../../..")
		addSymlink("sub/d1/d2/d3/d4/d5/link1/escape", "../../../../..")
		w, err := zw.Create("sub/escape/pwned.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("pwned")); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}

		if err := extractZip(archive, dst); err == nil {
			t.Fatal("extractZip unexpectedly allowed symlink-chain escape")
		}
		if _, err := os.Stat(filepath.Join(outer, "pwned.txt")); !os.IsNotExist(err) {
			t.Fatalf("escaped file exists outside dst: %v", err)
		}
	})
}

func TestExtractArchiveBlocksLexicalCollapseAndForwardSymlinkEscape(t *testing.T) {
	makeTarGz := func(t *testing.T, entries []struct {
		name     string
		typeflag byte
		link     string
		body     string
	}) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "test.tar.gz")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		for _, e := range entries {
			h := &tar.Header{Name: e.name, Typeflag: e.typeflag, Linkname: e.link, Mode: 0o644, Size: int64(len(e.body))}
			if e.typeflag == tar.TypeSymlink {
				h.Mode = 0o777
				h.Size = 0
			}
			if err := tw.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
			if e.body != "" {
				if _, err := tw.Write([]byte(e.body)); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		return p
	}

	makeZip := func(t *testing.T, links [][2]string) string {
		t.Helper()
		p := filepath.Join(t.TempDir(), "test.zip")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for _, l := range links {
			h := &zip.FileHeader{Name: l[0], Method: zip.Store}
			h.SetMode(os.ModeSymlink | 0o777)
			w, err := zw.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := w.Write([]byte(l[1])); err != nil {
				t.Fatal(err)
			}
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		return p
	}

	t.Run("tar.gz in-order lexical collapse", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := makeTarGz(t, []struct {
			name     string
			typeflag byte
			link     string
			body     string
		}{
			{name: "sub/up", typeflag: tar.TypeSymlink, link: ".."},
			{name: "sub/escape", typeflag: tar.TypeSymlink, link: "up/.."},
		})
		if err := extractTarGz(archive, dst); err == nil {
			realEsc, _ := filepath.EvalSymlinks(filepath.Join(dst, "sub", "escape"))
			t.Fatalf("extractTarGz allowed lexical-collapse symlink escape (resolved=%q, dst=%q)", realEsc, dst)
		}
	})

	t.Run("tar.gz reverse-order forward symlink", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := makeTarGz(t, []struct {
			name     string
			typeflag byte
			link     string
			body     string
		}{
			{name: "sub/escape", typeflag: tar.TypeSymlink, link: "up/.."},
			{name: "sub/up", typeflag: tar.TypeSymlink, link: ".."},
		})
		if err := extractTarGz(archive, dst); err == nil {
			realEsc, _ := filepath.EvalSymlinks(filepath.Join(dst, "sub", "escape"))
			t.Fatalf("extractTarGz allowed forward-reference symlink escape (resolved=%q, dst=%q)", realEsc, dst)
		}
	})

	t.Run("zip in-order lexical collapse", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := makeZip(t, [][2]string{{"sub/up", ".."}, {"sub/escape", "up/.."}})
		if err := extractZip(archive, dst); err == nil {
			realEsc, _ := filepath.EvalSymlinks(filepath.Join(dst, "sub", "escape"))
			t.Fatalf("extractZip allowed lexical-collapse symlink escape (resolved=%q, dst=%q)", realEsc, dst)
		}
	})

	t.Run("InstallFromArchive single-top-dir escape", func(t *testing.T) {
		home := t.TempDir()
		reg, err := NewRegistry(home)
		if err != nil {
			t.Fatal(err)
		}
		archive := makeTarGz(t, []struct {
			name     string
			typeflag byte
			link     string
			body     string
		}{
			{name: "pkg/plugin.json", typeflag: tar.TypeReg, body: `{"schemaVersion":1,"id":"demo.escape","name":"Demo","version":"0.1.0","runtime":{"type":"exec","command":"bin/run.sh"},"contributes":{"cli":[{"name":"demoescape","summary":"demo"}]}}`},
			{name: "pkg/bin/run.sh", typeflag: tar.TypeReg, body: "#!/bin/sh\necho ok\n"},
			{name: "pkg/out", typeflag: tar.TypeSymlink, link: ".."},
		})
		if _, err := InstallFromArchive(reg, archive, "", "test", nil); err == nil {
			t.Fatal("InstallFromArchive allowed single-top-dir symlink escaping plugin root")
		}
	})

	t.Run("zip reverse-order forward symlink", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := makeZip(t, [][2]string{{"sub/escape", "up/.."}, {"sub/up", ".."}})
		if err := extractZip(archive, dst); err == nil {
			t.Fatal("extractZip allowed forward-reference symlink escape")
		}
	})

	t.Run("symlink cycle rejected", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := makeZip(t, [][2]string{{"a", "b"}, {"b", "a"}})
		if err := extractZip(archive, dst); err == nil {
			t.Fatal("extractZip allowed cyclic symlink chain")
		}
	})

	t.Run("tar hardlink rejected", func(t *testing.T) {
		dst := filepath.Join(t.TempDir(), "extract")
		if err := os.MkdirAll(dst, 0o755); err != nil {
			t.Fatal(err)
		}
		archive := makeTarGz(t, []struct {
			name     string
			typeflag byte
			link     string
			body     string
		}{
			{name: "a.txt", typeflag: tar.TypeReg, body: "hi"},
			{name: "hl.txt", typeflag: tar.TypeLink, link: "a.txt"},
		})
		if err := extractTarGz(archive, dst); err == nil {
			t.Fatal("extractTarGz unexpectedly accepted tar hardlink")
		}
	})

	t.Run("valid relative dotdot and dangling symlinks allowed", func(t *testing.T) {
		home := t.TempDir()
		reg, err := NewRegistry(home)
		if err != nil {
			t.Fatal(err)
		}
		archive := makeTarGz(t, []struct {
			name     string
			typeflag byte
			link     string
			body     string
		}{
			{name: "pkg/plugin.json", typeflag: tar.TypeReg, body: `{"schemaVersion":1,"id":"demo.validlink","name":"Demo","version":"0.1.0","runtime":{"type":"exec","command":"bin/tool"},"contributes":{"cli":[{"name":"demovalidlink","summary":"demo"}]}}`},
			{name: "pkg/libexec/tool", typeflag: tar.TypeReg, body: "#!/bin/sh\necho ok\n"},
			{name: "pkg/bin/tool", typeflag: tar.TypeSymlink, link: "../libexec/tool"},
			{name: "pkg/sub/dangling", typeflag: tar.TypeSymlink, link: "../missing"},
		})
		if _, err := InstallFromArchive(reg, archive, "", "test", nil); err != nil {
			t.Fatalf("InstallFromArchive rejected valid in-root relative/dangling symlinks: %v", err)
		}
	})
}

func TestManagerDoesNotPoisonRunningOnStartupCrash(t *testing.T) {
	home := t.TempDir()
	plugDir := filepath.Join(home, "plugins", "crash.init")
	binDir := filepath.Join(plugDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	flagFile := filepath.Join(t.TempDir(), "should-crash")
	if err := os.WriteFile(flagFile, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 首次启动握手 hello 后在收到 plugin.init 时立即崩溃退出；删掉标志文件后第二次启动应可正常恢复响应。
	script := `#!/usr/bin/env python3
import json, os, socket, sys
fd = int(os.environ["POSSE_PLUGIN_FD"])
sock = socket.fromfd(fd, socket.AF_UNIX, socket.SOCK_STREAM)
f = sock.makefile("rwb", buffering=0)
hello = {"type":"hello","protocol":1,"id":"crash.init","version":"0.1.0"}
f.write((json.dumps(hello) + "\n").encode())
for raw in f:
    msg = json.loads(raw.decode())
    if msg.get("method") == "plugin.init":
        if os.path.exists(` + `"` + flagFile + `"` + `):
            sys.exit(1)
        f.write((json.dumps({"id": msg["id"], "result": {}}) + "\n").encode())
    elif msg.get("method") == "ping":
        f.write((json.dumps({"id": msg["id"], "result": {"pong": True}}) + "\n").encode())
    elif msg.get("method") == "plugin.shutdown":
        f.write((json.dumps({"id": msg["id"], "result": {}}) + "\n").encode())
        sys.exit(0)
`
	binPath := filepath.Join(binDir, "run.py")
	if err := os.WriteFile(binPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"schemaVersion":1,"id":"crash.init","name":"CrashInit","version":"0.1.0","runtime":{"type":"rpc","command":"bin/run.py"}}`
	if err := os.WriteFile(filepath.Join(plugDir, ManifestFilename), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	reg, err := NewRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpdateEntry("crash.init", func(e *EntryState) { e.Enabled = true }); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(reg, ManagerOptions{Home: home})
	t.Cleanup(func() { mgr.Shutdown(context.Background()) })

	// 第一次调用：插件在 plugin.init 阶段崩溃，EnsureRunning 绝不能将死连接塞进 m.running 毒化后续调用。
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = mgr.EnsureRunning(ctx, "crash.init")
	if err == nil {
		t.Fatal("expected EnsureRunning to fail when plugin crashes during plugin.init")
	}

	// 移除崩溃开关后再次调用必须自动拉起新进程并成功返回，而非永远报 "plugin connection closed"。
	if err := os.Remove(flagFile); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Pong bool `json:"pong"`
	}
	if err := mgr.Call(ctx, "crash.init", "ping", nil, &out); err != nil {
		t.Fatalf("plugin remained poisoned after startup crash: %v", err)
	}
	if !out.Pong {
		t.Fatalf("unexpected ping response: %+v", out)
	}

	// 确认状态字符串里不含永久残留错误
	for _, st := range mgr.Statuses(ctx) {
		if st.ID == "crash.init" && (!st.Running || strings.Contains(st.LastError, "exited")) {
			t.Fatalf("unexpected status after recovery: %+v", st)
		}
	}
}
