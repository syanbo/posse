package app

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"

	"posse/internal/plugin"
	"posse/internal/vt"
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
