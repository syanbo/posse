package app

import (
	"encoding/json"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
)

// TestChromeColorsVibrancy 验证实色与玻璃/系统毛玻璃在有/无 Vibrancy 下的外框不透明度策略：
// 实色或无材质时保持 100% 不透明，开启材质时仅外框透出毛玻璃，卡片和终端保持不透明。
func TestChromeColorsVibrancy(t *testing.T) {
	t.Cleanup(func() { applyPluginThemeSet(nil, nil) })
	applyPluginThemeSet(nil, nil)

	var (
		solidSide, glassSide, nativeSide style.Color
		noVibGlassSide                   style.Color
	)
	tt := newTester(func() {
		c := ui.Current()
		c.SetTheme(posseTheme(true))
		ui.Effect(func() {
			s1, _, _ := chromeColors(themeMaterialSolid)
			s2, _, _ := chromeColors(themeMaterialGlass)
			s3, _, _ := chromeColors(themeMaterialNative)
			if c.Vibrancy().Get() {
				solidSide, glassSide, nativeSide = s1, s2, s3
			} else {
				noVibGlassSide = s2
			}
		})
	}, 200, 120)

	tt.SetVibrancy(false)
	tt.Frame()
	if noVibGlassSide.A != 255 {
		t.Fatalf("without vibrancy, chrome must stay opaque; got A=%d", noVibGlassSide.A)
	}

	tt.SetVibrancy(true)
	tt.Frame()
	if solidSide.A != 255 {
		t.Fatalf("solid material must stay opaque; got A=%d", solidSide.A)
	}
	if glassSide.A >= 255 || glassSide.A < 140 {
		t.Fatalf("glass material side alpha out of expected translucent range: A=%d", glassSide.A)
	}
	if nativeSide.A >= glassSide.A || nativeSide.A < 90 {
		t.Fatalf("native material should be clearer than tinted glass: native A=%d glass A=%d", nativeSide.A, glassSide.A)
	}
	if hex := vibrancyTintHex(true); len(hex) != 7 || hex[0] != '#' {
		t.Fatalf("unexpected vibrancyTintHex: %q", hex)
	}
}

// TestPhase3SettingsUIAndPaneLayout 验证设置页外观控件、材质/密度/压暗分栏渲染及磁盘热重载。
func TestPhase3SettingsUIAndPaneLayout(t *testing.T) {
	home := t.TempDir()
	t.Cleanup(flushUIStateSaves)
	t.Cleanup(func() { applyPluginThemeSet(nil, nil) })

	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	claudeSettings := filepath.Join(claudeDir, "settings.json")
	if err := os.WriteFile(claudeSettings, []byte("{\"theme\":\"dark\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.home = home
	a.state.Theme = "light"
	a.loadPluginsAndThemes()
	a.openSettingsRoute(settingsRouteAppearance)

	tt := newTester(a.settingsWindowView, settingsWindowWidth, 1400)
	tt.SetVibrancy(true)
	tt.Frame()

	// 验证点击 AlwaysDark 主题（Abyssal Trench）与普通双模主题（Merino）之间切换时，
	// 4×2 预设网格的垂直位置完全不变（零抖动），且内联提示正常出现。
	tt.Frame()
	beforeRect, ok := tt.Find("Abyssal Trench")
	if !ok {
		t.Fatalf("expected Abyssal Trench swatch visible")
	}
	if err := tt.Click("Abyssal Trench"); err != nil {
		t.Fatalf("click Abyssal Trench: %v", err)
	}
	tt.Frame()
	afterRect, ok := tt.Find("Abyssal Trench")
	if !ok {
		t.Fatalf("expected Abyssal Trench swatch visible after click")
	}
	if beforeRect.Y != afterRect.Y {
		t.Fatalf("selecting AlwaysDark theme shifted swatch grid vertically: before Y=%g, after Y=%g", beforeRect.Y, afterRect.Y)
	}
	if !tt.HasText("始终深色主题，浅色外观下仍保持深色") {
		t.Fatalf("expected inline AlwaysDark hint in preset header row")
	}
	// 切回双模主题（Merino）后网格垂直位置仍不变，且浅色外观恢复生效。
	if err := tt.Click("Merino"); err != nil {
		t.Fatalf("click Merino: %v", err)
	}
	tt.Frame()
	backRect, ok := tt.Find("Abyssal Trench")
	if !ok || backRect.Y != beforeRect.Y {
		t.Fatalf("switching back from AlwaysDark shifted swatch grid: before Y=%g, back Y=%g", beforeRect.Y, backRect.Y)
	}

	// 切换窗口材质 -> 液态玻璃
	if err := tt.Click("液态玻璃"); err != nil {
		t.Fatalf("click 液态玻璃: %v", err)
	}
	if a.state.ThemeMaterial != themeMaterialGlass {
		t.Fatalf("expected themeMaterial=glass, got %q", a.state.ThemeMaterial)
	}

	// 切换窗格密度 -> 舒展，并验证压暗非聚焦分栏与 Claude Code 同步行渲染及开关行为
	if err := tt.Click("舒展"); err != nil {
		t.Fatalf("click 舒展: %v", err)
	}
	if a.state.PaneDensity != paneDensityComfortable {
		t.Fatalf("expected paneDensity=comfortable, got %q", a.state.PaneDensity)
	}
	if !tt.HasText("压暗非聚焦分栏") || !tt.HasText("同步 Claude Code 主题") {
		t.Fatalf("expected Phase 3 rows rendered in settings appearance page")
	}
	a.setInactivePaneDim(true)
	if !a.state.InactivePaneDim {
		t.Fatalf("expected inactivePaneDim=true")
	}

	// 开启 Claude Code 主题同步，等待后台协程完成并核对 settings.json 写入 light-ansi
	a.setThemeSyncClaude(true)
	if !a.state.ThemeSyncClaude {
		t.Fatalf("expected themeSyncClaude=true")
	}
	waitClaudeTheme(t, claudeSettings, agent.ClaudeThemeLightANSI)
	// syncClaudeThemeAsync 写完 settings.json 后还会写同步状态文件再通过 runOnMain 投递到 UI，
	// 轮询驱动几帧等待异步回调落盘到视图状态。
	bannerDeadline := time.Now().Add(3 * time.Second)
	for {
		tt.Frame()
		if tt.HasText("Claude Code 已同步为 light-ansi") {
			break
		}
		if time.Now().After(bannerDeadline) {
			t.Fatalf("expected synced status banner in settings appearance page")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 打开快捷主题实时预览面板并切换预览到 AlwaysDark，期间不得改写 Claude Code 配置！
	a.openThemePicker(themePickerHostMain)
	for _, fam := range a.plugins.families {
		if fam.AlwaysDark {
			a.previewThemeOption(fam)
			break
		}
	}
	time.Sleep(80 * time.Millisecond)
	if got := readClaudeThemeField(t, claudeSettings); got != agent.ClaudeThemeLightANSI {
		t.Fatalf("live preview in themePicker must NOT write claude settings; got %q", got)
	}
	a.cancelThemePicker()

	// 真正切到深色外观后应自动同步为 dark-ansi
	a.setAppearanceMode("dark")
	waitClaudeTheme(t, claudeSettings, agent.ClaudeThemeDarkANSI)

	// 切回主窗口在舒展+压暗+玻璃材质下渲染一整帧，确保无崩溃或布局异常
	mainTester := newTester(a.build, 1100, 720)
	mainTester.SetVibrancy(true)
	mainTester.Frame()

	// 验证磁盘热重载能同步 Phase 3 新字段并关闭 Claude 同步还原原始值
	flushUIStateSaves()
	disk := loadUIState(home)
	disk.ThemeMaterial = themeMaterialNative
	disk.PaneDensity = paneDensityCompact
	disk.InactivePaneDim = false
	disk.ThemeSyncClaude = false
	data, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "ui.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	a.reloadThemeFromDisk()
	if a.state.ThemeMaterial != themeMaterialNative || a.state.PaneDensity != paneDensityCompact || a.state.InactivePaneDim || a.state.ThemeSyncClaude {
		t.Fatalf("reloadThemeFromDisk mismatch: mat=%q density=%q dim=%v claude=%v",
			a.state.ThemeMaterial, a.state.PaneDensity, a.state.InactivePaneDim, a.state.ThemeSyncClaude)
	}
	waitClaudeTheme(t, claudeSettings, "dark")
}

func readClaudeThemeField(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return ""
	}
	s, _ := m["theme"].(string)
	return s
}

func waitClaudeTheme(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if readClaudeThemeField(t, path) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for claude settings theme=%q, got %q", want, readClaudeThemeField(t, path))
}

// TestPreviewThemeAppearance 离屏渲染外观设置页（Merino 深色 + 跟随系统、Abyssal Trench 始终深色），
// 仅在设置 POSSE_PREVIEW_DIR 时输出 PNG 供视觉自检。
func TestPreviewThemeAppearance(t *testing.T) {
	dir := os.Getenv("POSSE_PREVIEW_DIR")
	if dir == "" {
		return
	}
	t.Cleanup(func() { applyPluginThemeSet(nil, nil) })
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	save := func(name string, tt *ui.Tester) {
		t.Helper()
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}

	a := previewApp(t)
	a.home = ""
	a.state.Theme = ""
	a.state.ThemeLight = "merino-light"
	a.state.ThemeDark = "merino-dark"
	a.loadPluginsAndThemes()
	a.openSettingsRoute(settingsRouteAppearance)

	tt := newTester(a.settingsWindowView, settingsWindowWidth, settingsWindowHeight)
	tt.SetScale(2)
	tt.SetDark(true)
	tt.Frame()
	save("appearance-merino-dark.png", tt)

	if err := tt.Click("Abyssal Trench"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	save("appearance-abyssal-always-dark.png", tt)
}
