package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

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
	if dt.Background != ui.Hex("#1A1B26") {
		t.Fatalf("expected custom dark background #1A1B26, got %+v", dt.Background)
	}
	if dt.Accent != ui.Hex("#7AA2F7") {
		t.Fatalf("expected custom dark accent #7AA2F7, got %+v", dt.Accent)
	}
	wc := windowColors(true)
	if wc.Background != (vt.RGB{R: 0x1a, G: 0x1b, B: 0x26}) {
		t.Fatalf("expected windowColors synced with plugin theme, got %+v", wc.Background)
	}
	_, ttDark := terminalThemes()
	if ttDark.Background != ui.Hex("#1A1B26") {
		t.Fatalf("expected terminalThemes synced with plugin theme, got %+v", ttDark.Background)
	}

	// 选回不存在的主题 ID 时必须安全无声回退到内置默认主题
	a.state.ThemeDark = "missing-theme"
	a.applyActiveThemes()
	if posseTheme(true).Background == ui.Hex("#1A1B26") {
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
