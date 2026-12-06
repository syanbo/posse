package plugin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseGhosttyAndImport(t *testing.T) {
	sample := `# Ghostty sample theme
background = #1a1b26
foreground = #c0caf5
cursor-color = #7aa2f7
cursor-text = #1a1b26
selection-background = #283457
selection-foreground = #c0caf5
palette = 0=#15161e
palette = 1=#f7768e
palette = 2=#9ece6a
palette = 3=#e0af68
palette = 4=#7aa2f7
palette = 5=#bb9af7
palette = 6=#7dcfff
palette = 7=#a9b1d6
palette = 8=#414868
palette = 9=#f7768e
palette = 10=#9ece6a
palette = 11=#e0af68
palette = 12=#7aa2f7
palette = 13=#bb9af7
palette = 14=#7dcfff
palette = 15=#c0caf5
`
	res, warns, err := ParseGhosttyTheme([]byte(sample), "ghost-tokyo", "Ghost Tokyo")
	if err != nil {
		t.Fatalf("ParseGhosttyTheme failed: %v", err)
	}
	if len(warns) != 0 {
		t.Fatalf("unexpected warnings: %v", warns)
	}
	if !res.Dark || res.AlwaysDark {
		t.Fatalf("expected dark theme without forced AlwaysDark, got Dark=%v AlwaysDark=%v", res.Dark, res.AlwaysDark)
	}
	if res.UI.Background != mustRGBA("#1A1B26") || res.Terminal.Cursor != mustRGBA("#7AA2F7") {
		t.Fatalf("unexpected colors: bg=%+v cursor=%+v", res.UI.Background, res.Terminal.Cursor)
	}

	home := t.TempDir()
	src := filepath.Join(t.TempDir(), "Nordic Dusk")
	if err := os.WriteFile(src, []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}
	imp, err := ImportThemeFile(home, src, "")
	if err != nil {
		t.Fatalf("ImportThemeFile failed: %v", err)
	}
	if imp.Format != "ghostty" || imp.PluginID != "imported.nordic-dusk" || imp.ScopedID != "imported.nordic-dusk:nordic-dusk" {
		t.Fatalf("unexpected import result: %+v", imp)
	}
	reg, err := NewRegistry(home)
	if err != nil {
		t.Fatal(err)
	}
	inst, ok := reg.Get(imp.PluginID)
	if !ok || !inst.Active() || len(inst.Manifest.Contributes.Themes) != 1 {
		t.Fatalf("imported theme plugin not registered cleanly: ok=%v inst=%+v", ok, inst)
	}
	loaded, _, err := LoadThemeContribution(inst.Dir, inst.Manifest.Contributes.Themes[0])
	if err != nil {
		t.Fatalf("LoadThemeContribution on imported plugin failed: %v", err)
	}
	if loaded.UI.Background != mustRGBA("#1A1B26") {
		t.Fatalf("reloaded background mismatch: %+v", loaded.UI.Background)
	}
}

func TestParseITermThemeAndImport(t *testing.T) {
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Background Color</key>
	<dict>
		<key>Red Component</key><real>0.980392</real>
		<key>Green Component</key><real>0.964706</real>
		<key>Blue Component</key><real>0.933333</real>
	</dict>
	<key>Foreground Color</key>
	<dict>
		<key>Red Component</key><real>0.239216</real>
		<key>Green Component</key><real>0.274510</real>
		<key>Blue Component</key><real>0.321569</real>
	</dict>
	<key>Cursor Color</key>
	<dict>
		<key>Red Component</key><real>0.184314</real>
		<key>Green Component</key><real>0.560784</real>
		<key>Blue Component</key><real>0.650980</real>
	</dict>
	<key>Ansi 1 Color</key>
	<dict>
		<key>Red Component</key><real>0.760784</real>
		<key>Green Component</key><real>0.333333</real>
		<key>Blue Component</key><real>0.278431</real>
	</dict>
</dict>
</plist>`

	res, _, err := ParseITermTheme([]byte(plist), "paper-iterm", "Paper iTerm")
	if err != nil {
		t.Fatalf("ParseITermTheme failed: %v", err)
	}
	if res.Dark || res.AlwaysDark {
		t.Fatalf("expected light theme for light background, got Dark=%v", res.Dark)
	}
	if res.Terminal.Palette[1].R < 180 {
		t.Fatalf("expected Ansi 1 red parsed, got %+v", res.Terminal.Palette[1])
	}

	home := t.TempDir()
	src := filepath.Join(t.TempDir(), "Warm Paper.itermcolors")
	if err := os.WriteFile(src, []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	imp, err := ImportThemeFile(home, src, "")
	if err != nil {
		t.Fatalf("ImportThemeFile(itermcolors) failed: %v", err)
	}
	if imp.Format != "iterm2" || imp.Appearance != "light" {
		t.Fatalf("unexpected iterm import: %+v", imp)
	}
}

func TestDetectGhosttyThemeAndAccentOverride(t *testing.T) {
	fakeHome := t.TempDir()
	cfgDir := filepath.Join(fakeHome, ".config", "ghostty")
	themesDir := filepath.Join(cfgDir, "themes")
	if err := os.MkdirAll(themesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config"), []byte("font-size = 14\ntheme = dark:MyNight,light:MyDay\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantPath := filepath.Join(themesDir, "MyNight")
	if err := os.WriteFile(wantPath, []byte("background = #111111\nforeground = #eeeeee\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	name, path, ok := DetectGhosttyTheme(fakeHome)
	if !ok || name != "MyNight" || path != wantPath {
		t.Fatalf("DetectGhosttyTheme = (%q, %q, %v), want (MyNight, %q, true)", name, path, ok, wantPath)
	}

	th := DefaultResolvedTheme(true)
	if !ApplyAccentOverride(&th, "#4FE3C1") {
		t.Fatalf("ApplyAccentOverride failed")
	}
	if th.UI.Accent != mustRGBA("#4FE3C1") || th.Terminal.Cursor != mustRGBA("#4FE3C1") {
		t.Fatalf("accent override not applied: accent=%+v cursor=%+v", th.UI.Accent, th.Terminal.Cursor)
	}
	if apcaContrast(th.UI.AccentText, th.UI.Accent) < 50 {
		t.Fatalf("accent override failed AccentText APCA contrast: %.2f", apcaContrast(th.UI.AccentText, th.UI.Accent))
	}
	if th.UI.AccentText == mustRGBA("#FFFFFF") {
		t.Fatalf("bright cyan accent #4FE3C1 should pick dark AccentText, got white")
	}
	if th.Terminal.CursorText != th.UI.AccentText {
		t.Fatalf("expected CursorText synced with AccentText, got %+v vs %+v", th.Terminal.CursorText, th.UI.AccentText)
	}
	if !ApplyAccentOverride(&th, "#D97757") {
		t.Fatalf("ApplyAccentOverride warm orange failed")
	}
	if th.UI.AccentText != mustRGBA("#FFFFFF") {
		t.Fatalf("warm orange accent #D97757 should pick white AccentText, got %+v", th.UI.AccentText)
	}
	if ApplyAccentOverride(&th, "#2F81F700") {
		t.Fatalf("fully transparent accent should be rejected")
	}
}

func TestImportEdgeCasesSecurityAndBOM(t *testing.T) {
	home := t.TempDir()
	tmp := t.TempDir()

	// 1. 两个不同中文名主题不得互相碰撞覆盖
	srcA := filepath.Join(tmp, "竹林.ghostty")
	srcB := filepath.Join(tmp, "深海.ghostty")
	_ = os.WriteFile(srcA, []byte("background = #102018\nforeground = #d0e8dc\n"), 0o644)
	_ = os.WriteFile(srcB, []byte("background = #081424\nforeground = #cde0f5\n"), 0o644)
	impA, err := ImportThemeFile(home, srcA, "")
	if err != nil {
		t.Fatalf("import chinese A: %v", err)
	}
	impB, err := ImportThemeFile(home, srcB, "")
	if err != nil {
		t.Fatalf("import chinese B: %v", err)
	}
	if impA.PluginID == impB.PluginID {
		t.Fatalf("chinese theme names collided to same pluginID: %s", impA.PluginID)
	}

	// 2. 无关 JSON（如 package.json）必须被拒绝，不能静默导入成默认主题
	pkgJSON := filepath.Join(tmp, "package.json")
	_ = os.WriteFile(pkgJSON, []byte(`{"name":"demo","version":"1.0.0"}`), 0o644)
	if _, err := ImportThemeFile(home, pkgJSON, ""); err == nil {
		t.Fatalf("unrelated package.json should fail theme import")
	}

	// 3. 带 UTF-8 BOM 的 VS Code include 浅色主题必须正确识别为 light
	baseVS := filepath.Join(tmp, "base-light.json")
	childVS := filepath.Join(tmp, "child-light.json")
	_ = os.WriteFile(baseVS, []byte("\xEF\xBB\xBF"+`{"colors":{"editor.background":"#ffffff","editor.foreground":"#1f2328"}}`), 0o644)
	_ = os.WriteFile(childVS, []byte("\xEF\xBB\xBF"+`{"include":"./base-light.json"}`), 0o644)
	impVS, err := ImportThemeFile(home, childVS, "")
	if err != nil {
		t.Fatalf("import BOM vscode include theme failed: %v", err)
	}
	if impVS.Appearance != "light" {
		t.Fatalf("expected light appearance for white include theme, got %s", impVS.Appearance)
	}

	// 4. 软链插件目录必须被拒绝覆写
	extTarget := t.TempDir()
	symDir := filepath.Join(PluginsDir(home), "imported.symlink-guard")
	_ = os.MkdirAll(PluginsDir(home), 0o755)
	if err := os.Symlink(extTarget, symDir); err != nil {
		t.Fatal(err)
	}
	symSrc := filepath.Join(tmp, "symlink-guard")
	_ = os.WriteFile(symSrc, []byte("background = #111111\nforeground = #eeeeee\n"), 0o644)
	if _, err := ImportThemeFile(home, symSrc, ""); err == nil {
		t.Fatalf("expected symlinked plugin directory to be rejected")
	}
}
