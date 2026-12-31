package app

import (
	"os"
	"path/filepath"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/plugin"
)

func TestBuiltinThemesFamiliesAndEditorSync(t *testing.T) {
	t.Cleanup(func() {
		applyPluginThemeSet(nil, nil)
		flushUIStateSaves()
	})

	fams := plugin.BuiltinThemeFamilies()
	if len(fams) != 8 {
		t.Fatalf("expected 8 builtin theme families, got %d", len(fams))
	}

	a := &app{home: t.TempDir()}
	t.Cleanup(flushUIStateSaves)
	a.loadPluginsAndThemes()
	if len(a.plugins.families) < 8 {
		t.Fatalf("expected at least 8 loaded families, got %d", len(a.plugins.families))
	}

	// 1. 选中双模家族 Merino：同时设置浅色和深色槽，终端光标与编辑器语法色同步生效
	var merino themeFamilyOption
	for _, f := range a.plugins.families {
		if f.ID == "merino" {
			merino = f
			break
		}
	}
	if merino.ID == "" {
		t.Fatalf("merino family not found")
	}
	a.selectThemeFamily(merino, false)
	if a.state.ThemeLight != "merino-light" || a.state.ThemeDark != "merino-dark" {
		t.Fatalf("merino family did not set both slots: light=%q dark=%q", a.state.ThemeLight, a.state.ThemeDark)
	}
	if posseTheme(true).Background != s.Hex("#0D1117") {
		t.Fatalf("merino dark bg = %+v, want #0D1117", posseTheme(true).Background)
	}
	if posseTheme(false).Accent != s.Hex("#0969DA") {
		t.Fatalf("merino light accent = %+v, want #0969DA", posseTheme(false).Accent)
	}
	ltTerm, dtTerm := terminalThemes()
	if dtTerm.Cursor != s.Hex("#2F81F7") || ltTerm.Cursor != s.Hex("#0969DA") {
		t.Fatalf("terminal cursor not synced: light=%+v dark=%+v", ltTerm.Cursor, dtTerm.Cursor)
	}
	edDark := editorTheme(true)
	if edDark.Background != s.Hex("#0D1117") || edDark.Tokens[editor.TokenKeyword].Color != s.Hex("#FF7B72") {
		t.Fatalf("editor dark theme not synced: bg=%+v kw=%+v", edDark.Background, edDark.Tokens[editor.TokenKeyword].Color)
	}

	// 2. 选中 AlwaysDark 家族 Abyssal Trench：浅色槽也必须 Dark=true 且保持深色背景，主按钮 AccentText 为深色字
	var abyssal themeFamilyOption
	for _, f := range a.plugins.families {
		if f.ID == "abyssal-trench" {
			abyssal = f
			break
		}
	}
	if !abyssal.AlwaysDark {
		t.Fatalf("abyssal-trench should be AlwaysDark")
	}
	a.state.Theme = "light"
	a.selectThemeFamily(abyssal, false)
	if _, ok := a.activeThemeAlwaysDark(); !ok {
		t.Fatalf("expected activeThemeAlwaysDark=true")
	}
	lt := posseTheme(false)
	if !lt.Dark || lt.Background != s.Hex("#06101A") {
		t.Fatalf("AlwaysDark theme should keep Dark=true and dark bg under light mode, got Dark=%v bg=%+v", lt.Dark, lt.Background)
	}
	if lt.AccentText == white {
		t.Fatalf("bright cyan accent #4FE3C1 should pick dark AccentText for readability, got white")
	}
	// 切回双模家族后恢复用户原本的 Theme 偏好
	a.selectThemeFamily(merino, false)
	if _, ok := a.activeThemeAlwaysDark(); ok {
		t.Fatalf("expected AlwaysDark cleared after switching back to merino")
	}
	if a.state.Theme != "light" {
		t.Fatalf("user Theme preference was overwritten: %q", a.state.Theme)
	}
}

func TestThemePickerLivePreviewIsolationAndRollback(t *testing.T) {
	t.Cleanup(func() {
		applyPluginThemeSet(nil, nil)
		flushUIStateSaves()
	})

	a := &app{home: t.TempDir()}
	t.Cleanup(flushUIStateSaves)
	a.loadPluginsAndThemes()

	// 打开面板并搜索 tokyo：实时预览生效，但绝不污染 owner.state
	a.openThemePicker(themePickerHostSettings)
	if !a.themePick.open {
		t.Fatalf("theme picker did not open")
	}
	tt := newTester(func() {
		c := ui.Current()
		c.SetTheme(posseTheme(true))
		a.reactive(func() {
			a.themePickerDialog(themePickerHostSettings)
		})
	}, 720, 560)
	tt.Frame()

	a.themePick.query = "tokyo"
	a.markDirty()
	tt.Frame()
	if a.state.ThemeDark != "" || a.state.ThemeLight != "" {
		t.Fatalf("live preview must not mutate owner.state, got light=%q dark=%q", a.state.ThemeLight, a.state.ThemeDark)
	}
	if posseTheme(true).Background != s.Hex("#1A1B26") {
		t.Fatalf("expected live preview bg #1A1B26, got %+v", posseTheme(true).Background)
	}

	// 点击搜索框右侧「清空」× 按钮：只清空查询词并恢复高亮预览，绝不关闭面板
	if err := tt.Click("清空"); err != nil {
		t.Fatalf("click clear button: %v", err)
	}
	tt.Frame()
	if !a.themePick.open || a.themePick.query != "" {
		t.Fatalf("clicking clear button should keep picker open and clear query, open=%v query=%q", a.themePick.open, a.themePick.query)
	}
	if posseTheme(true).Background == s.Hex("#1A1B26") {
		t.Fatalf("clearing query should restore preview to highlighted first item")
	}

	// 再次预览 claude 后关闭设置窗口：必须自动取消并恢复原主题
	a.themePick.query = "claude"
	a.markDirty()
	tt.Frame()
	if posseTheme(true).Background != s.Hex("#1A1917") {
		t.Fatalf("expected claude preview bg #1A1917, got %+v", posseTheme(true).Background)
	}
	a.closeSettingsWindow()
	if a.themePick.open {
		t.Fatalf("closing settings window should cancel settings-hosted theme picker")
	}
	if a.state.ThemeDark != "" || posseTheme(true).Background == s.Hex("#1A1917") {
		t.Fatalf("closing settings window should roll back preview cleanly")
	}

	// 独立双槽混搭下打开面板，只切外观按 Enter 不应覆盖双槽主题
	a.state.ThemeSplit = true
	a.state.ThemeLight = "merino-light"
	a.state.ThemeDark = "grok-bot-dark"
	a.applyActiveThemes()
	a.openThemePicker(themePickerHostMain)
	a.themePick.previewTheme = "dark"
	ttMain := newTester(func() {
		c := ui.Current()
		c.SetTheme(posseTheme(true))
		a.reactive(func() {
			a.themePickerDialog(themePickerHostMain)
		})
	}, 720, 560)
	ttMain.Frame()
	ttMain.Key(0, ui.KeyEnter)
	ttMain.Frame()
	if a.state.Theme != "dark" || a.state.ThemeLight != "merino-light" || a.state.ThemeDark != "grok-bot-dark" || !a.state.ThemeSplit {
		t.Fatalf("appearance-only Enter overwrote split themes: %+v", a.state)
	}
}

func TestPluginDarkOnlyAlwaysDarkAndNamespaceIsolation(t *testing.T) {
	t.Cleanup(func() {
		applyPluginThemeSet(nil, nil)
		flushUIStateSaves()
	})

	home := t.TempDir()
	t.Cleanup(flushUIStateSaves)
	// 插件 1：故意与内置同裸 ID（tokyo-night-dark），且只有深色变体（应自动判为 AlwaysDark）
	pdir := filepath.Join(plugin.PluginsDir(home), "third.tokyo-dark")
	if err := os.MkdirAll(filepath.Join(pdir, "themes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, plugin.ManifestFilename), []byte(`{
  "schemaVersion": 1,
  "id": "third.tokyo-dark",
  "name": "Custom Tokyo",
  "version": "1.0.0",
  "runtime": {"type": "none"},
  "contributes": {
    "themes": [
      {"id": "tokyo-night-dark", "name": "Custom Tokyo Dark", "appearance": "dark", "format": "vscode", "path": "themes/dark.json"}
    ]
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "themes", "dark.json"), []byte(`{
  "colors": {
    "editor.background": "#101218",
    "editor.foreground": "#E2E6F0",
    "sideBar.background": "#0C0E14",
    "statusBar.background": "#007ACC",
    "button.background": "#5EC2F0"
  }
}`), 0o644); err != nil {
		t.Fatal(err)
	}

	a := &app{home: home}
	a.loadPluginsAndThemes()

	// 1. 选内置 Tokyo Night 必须拿到内置 #1A1B26，不被同裸 ID 插件覆写
	var builtinTokyo, plugTokyo themeFamilyOption
	for _, f := range a.plugins.families {
		if f.Builtin && f.ID == "tokyo-night" {
			builtinTokyo = f
		}
		if !f.Builtin && f.PluginID == "third.tokyo-dark" {
			plugTokyo = f
		}
	}
	if builtinTokyo.ID == "" || plugTokyo.ID == "" {
		t.Fatalf("missing expected families: builtin=%+v plugin=%+v", builtinTokyo.ID, plugTokyo.ID)
	}
	a.selectThemeFamily(builtinTokyo, false)
	if posseTheme(true).Background != s.Hex("#1A1B26") {
		t.Fatalf("builtin tokyo-night was overwritten by plugin, got %+v", posseTheme(true).Background)
	}
	if a.isThemeFamilySelected(plugTokyo) {
		t.Fatalf("plugin family must not appear selected when builtin tokyo-night is active")
	}

	// 2. 选单模深色插件：AlwaysDark 必须回写生效，浅色外观也渲染为插件深底 #101218，且 statusBar 亮蓝不污染侧栏
	if !plugTokyo.AlwaysDark {
		t.Fatalf("dark-only plugin family should be AlwaysDark")
	}
	a.state.Theme = "light"
	a.selectThemeFamily(plugTokyo, false)
	if _, ok := a.activeThemeAlwaysDark(); !ok {
		t.Fatalf("dark-only plugin failed activeThemeAlwaysDark check")
	}
	lt := posseTheme(false)
	if !lt.Dark || lt.Background != s.Hex("#101218") {
		t.Fatalf("dark-only plugin should render dark in light mode, got Dark=%v bg=%+v", lt.Dark, lt.Background)
	}
	if colors(lt).side == s.Hex("#007ACC") {
		t.Fatalf("VS Code statusBar.background leaked into sidebar color")
	}

	// 3. ThemeSplit 双向切换归一
	a.alignThemeSplit(true, false)
	if !a.state.ThemeSplit || a.state.ThemeLight != "" {
		t.Fatalf("enabling ThemeSplit from AlwaysDark plugin should reset light slot, got %+v", a.state)
	}
	a.state.ThemeLight = "merino-light"
	a.state.ThemeDark = "claude-dark"
	a.alignThemeSplit(false, true)
	if a.state.ThemeSplit || a.state.ThemeLight != "claude-light" || a.state.ThemeDark != "claude-dark" {
		t.Fatalf("disabling ThemeSplit should unify to dark slot's family, got light=%q dark=%q split=%v", a.state.ThemeLight, a.state.ThemeDark, a.state.ThemeSplit)
	}

	// 4. 旧版已移除内置预设（如 forest-light / forest-dark）加载时归回默认，不误触发 ThemeSplit。
	stale := &app{home: newTestHome(t)}
	stale.state.ThemeLight = "forest-light"
	stale.state.ThemeDark = "forest-dark"
	stale.loadPluginsAndThemes()
	if stale.state.ThemeSplit || stale.state.ThemeLight != "" || stale.state.ThemeDark != "" {
		t.Fatalf("removed builtin presets should reset cleanly without enabling ThemeSplit, got %+v", stale.state)
	}
}

func TestThemeAccentOverrideAndFileImportFlow(t *testing.T) {
	t.Cleanup(func() {
		applyPluginThemeSet(nil, nil)
	})
	home := t.TempDir()
	t.Cleanup(flushUIStateSaves)

	a := &app{home: home}
	a.loadPluginsAndThemes()

	// 1. 在默认主题上叠加钴蓝强调色，UI Accent、终端光标与编辑器光标必须同步更新
	a.setThemeAccent("#2F81F7")
	if posseTheme(true).Accent != s.Hex("#2F81F7") || posseTheme(false).Accent != s.Hex("#2F81F7") {
		t.Fatalf("accent override not applied to builtin themes")
	}
	_, dtTerm := terminalThemes()
	if dtTerm.Cursor != s.Hex("#2F81F7") {
		t.Fatalf("accent override not synced to terminal cursor: %+v", dtTerm.Cursor)
	}
	if editorTheme(true).Cursor != s.Hex("#2F81F7") {
		t.Fatalf("accent override not synced to editor cursor: %+v", editorTheme(true).Cursor)
	}

	// 重置为跟随主题
	a.setThemeAccent("")
	if posseTheme(true).Accent == s.Hex("#2F81F7") {
		t.Fatalf("resetting accent override did not restore default accent")
	}

	// 2. 通过 importThemeFromPathSync 导入 Ghostty 文件并自动激活
	src := filepath.Join(t.TempDir(), "Nord Pulse")
	if err := os.WriteFile(src, []byte("background = #101620\nforeground = #d8dee9\ncursor-color = #88c0d0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.importThemeFromPathSync(src)
	if a.plugins.themeImportErr != "" {
		t.Fatalf("importThemeFromPathSync error: %s", a.plugins.themeImportErr)
	}
	if a.state.ThemeDark != "imported.nord-pulse:nord-pulse" {
		t.Fatalf("imported theme not auto-selected, got ThemeDark=%q", a.state.ThemeDark)
	}
	if posseTheme(true).Background != s.Hex("#101620") {
		t.Fatalf("imported theme bg not active, got %+v", posseTheme(true).Background)
	}

	// 3. 验证 reloadThemeFromDisk 仅同步主题 5 字段且不丢其他内存态
	// 先刷完前面 setThemeAccent/importTheme 触发的异步写盘，避免竞态覆盖下面写入的测试配置。
	flushUIStateSaves()
	a.state.UIFontSize = 16
	if err := os.WriteFile(uiStatePath(home), []byte(`{"theme":"dark","themeLight":"merino-light","themeDark":"merino-dark","themeAccent":"#238656"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a.reloadThemeFromDisk()
	if a.state.UIFontSize != 16 {
		t.Fatalf("reloadThemeFromDisk overwrote unrelated state: UIFontSize=%v", a.state.UIFontSize)
	}
	if a.state.ThemeDark != "merino-dark" || a.state.ThemeAccent != "#238656" {
		t.Fatalf("reloadThemeFromDisk did not apply disk theme: %+v", a.state)
	}
	if posseTheme(true).Background != s.Hex("#0D1117") {
		t.Fatalf("reloadThemeFromDisk did not hot-switch active theme")
	}
}
