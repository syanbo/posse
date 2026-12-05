package app

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/plugin"
	"posse/locales"
)

// TestThemeEditorLifecycleAndPreviewIsolation 验证可视化主题编辑器的完整生命周期：
// 打开预览不写 ui.json/Claude 配置 -> 改色实时预览 -> 还原 -> 取消无痕回滚 -> 保存新建 -> 原地编辑 -> 删除回退。
func TestThemeEditorLifecycleAndPreviewIsolation(t *testing.T) {
	home := t.TempDir()
	t.Cleanup(flushUIStateSaves)
	t.Cleanup(func() { applyPluginThemeSet(nil, nil) })

	claudeDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	claudeSettings := filepath.Join(claudeDir, "settings.json")
	if err := os.WriteFile(claudeSettings, []byte("{\"theme\":\"light-ansi\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.home = home
	a.state.Theme = "light"
	a.state.ThemeSyncClaude = true
	a.loadPluginsAndThemes()
	a.openSettingsRoute(settingsRouteAppearance)

	m := locales.In("zh-Hans")
	beforeLight := currentThemeSet().light.Background

	// 1. 打开新建深色主题编辑器：开启实时预览后，深色快照切换为草稿色，但绝不写入 Claude settings 或 ui.json。
	a.openNewThemeEditor(m, true)
	if !a.themeEdit.open || !a.themeEdit.preview || !a.themeEdit.dark {
		t.Fatalf("expected dark theme editor open with live preview")
	}
	customBG := plugin.RGBA{R: 0x0B, G: 0x13, B: 0x2B, A: 255}
	a.themeEditorApplySlotColor(themeSlotBG, customBG)
	if got := currentThemeSet().dark.Background; got.R != 0x0B || got.G != 0x13 || got.B != 0x2B {
		t.Fatalf("expected live preview dark bg #0B132B, got %+v", got)
	}
	time.Sleep(80 * time.Millisecond)
	if got := readClaudeThemeField(t, claudeSettings); got != agent.ClaudeThemeLightANSI {
		t.Fatalf("theme editor live preview must NOT write claude settings; got %q", got)
	}

	// 2. 点击「还原」恢复初始色板；关闭取消后无痕回滚。
	a.themeEditorRevert()
	if got := a.themeEdit.slots[themeSlotBG].color; got == customBG {
		t.Fatalf("expected revert to restore initial background")
	}
	a.closeThemeEditor()
	if a.themeEdit.open {
		t.Fatalf("expected editor closed")
	}
	if currentThemeSet().light.Background != beforeLight {
		t.Fatalf("expected light theme unchanged after cancel")
	}

	// 3. 校验非法十六进制阻止保存。
	a.openNewThemeEditor(m, true)
	a.themeEdit.name = "My Cobalt Studio"
	a.themeEdit.slots[themeSlotBG].hex = "#ZZZZZZ"
	a.themeEdit.slots[themeSlotBG].invalid = true
	if err := a.saveThemeEditorSync(m); err == nil {
		t.Fatalf("expected invalid hex to block save")
	}

	// 4. 修正色值后保存并应用：自动落盘为 custom.my-cobalt-studio 并成为当前选中主题。
	a.themeEditorApplySlotColor(themeSlotBG, customBG)
	if err := a.saveThemeEditorSync(m); err != nil {
		t.Fatalf("saveThemeEditorSync: %v", err)
	}
	if a.themeEdit.open {
		t.Fatalf("expected editor closed after save")
	}
	if a.state.ThemeDark != "custom.my-cobalt-studio:my-cobalt-studio" {
		t.Fatalf("expected saved custom theme applied to ThemeDark, got %q", a.state.ThemeDark)
	}

	// 5. 原地编辑已保存主题并改名为 "Cobalt Dawn"（浅色）。
	var savedOpt *pluginThemeOption
	for i := range a.plugins.darkList {
		if a.plugins.darkList[i].PluginID == "custom.my-cobalt-studio" {
			savedOpt = &a.plugins.darkList[i]
			break
		}
	}
	if savedOpt == nil {
		t.Fatalf("saved custom theme missing from darkList")
	}
	a.openEditThemeEditor(*savedOpt)
	a.themeEdit.name = "Cobalt Dawn"
	a.themeEditorSetDark(m, false)
	a.themeEditorApplySlotColor(themeSlotBG, plugin.RGBA{R: 0xF7, G: 0xFA, B: 0xFC, A: 255})
	if err := a.saveThemeEditorSync(m); err != nil {
		t.Fatalf("saveThemeEditorSync edit: %v", err)
	}
	if a.state.ThemeLight != "custom.my-cobalt-studio:my-cobalt-studio" {
		t.Fatalf("expected edited light custom theme applied to ThemeLight, got %q", a.state.ThemeLight)
	}
	if a.state.ThemeDark != "" {
		t.Fatalf("expected stale dark slot cleared when edited to light, got %q", a.state.ThemeDark)
	}

	// 5b. 过期 opSeq 的异步保存回调不得篡改当前新打开的编辑器会话。
	a.openNewThemeEditor(m, false)
	staleSeq := a.themeEdit.opSeq - 1
	a.finishThemeEditorSave(staleSeq, plugin.ImportedThemeResult{PluginID: "custom.old"}, nil)
	if !a.themeEdit.open {
		t.Fatalf("stale async save callback must not close newly opened theme editor")
	}

	// 6. 在最小高度窗口（settingsWindowMinHeight=520）渲染可视化编辑器弹框（含展开 HSV 选色板），确保底栏主按钮与导出按钮不裁切。
	a.themeEdit.activeSlot = themeSlotCursor
	a.themeEdit.pickH, a.themeEdit.pickS, a.themeEdit.pickV = themeEditorHSVFromRGBA(a.themeEdit.slots[themeSlotCursor].color)
	tt := newTester(a.settingsWindowView, settingsWindowMinWidth, settingsWindowMinHeight)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	if !tt.HasText("保存并应用") || !tt.HasText("导出…") || !tt.HasText("终端基础色") || !tt.HasText("色相") {
		t.Fatalf("expected theme editor modal, export button and inline HSV picker rendered")
	}
	if saveRect, ok := tt.Find("保存并应用"); !ok || saveRect.W <= 0 || saveRect.H <= 0 || saveRect.Y+saveRect.H > float32(settingsWindowMinHeight) {
		t.Fatalf("Save & Apply button clipped on min-height window: ok=%v rect=%+v", ok, saveRect)
	}

	// 6b. 编辑器内导出当前草稿：非法色值阻止导出，合法草稿导出为可重新导入的 Posse JSON 并展示成功提示。
	a.themeEdit.name = "Cobalt Export"
	a.themeEditorSetDark(m, true)
	a.themeEdit.slots[themeSlotBG].invalid = true
	if err := a.exportThemeEditorSync(m, filepath.Join(t.TempDir(), "bad.json")); err == nil {
		t.Fatalf("expected invalid hex to block export")
	}
	a.themeEditorApplySlotColor(themeSlotBG, plugin.RGBA{R: 0x15, G: 0x18, B: 0x22, A: 255})
	exportDst := filepath.Join(t.TempDir(), "cobalt-export.json")
	if err := a.exportThemeEditorSync(m, exportDst); err != nil {
		t.Fatalf("exportThemeEditorSync: %v", err)
	}
	if a.themeEdit.notice == "" || a.plugins.themeExportName != "Cobalt Export" || a.plugins.themeExportPath != exportDst {
		t.Fatalf("expected export notice populated, notice=%q name=%q path=%q", a.themeEdit.notice, a.plugins.themeExportName, a.plugins.themeExportPath)
	}
	a.closeThemeEditor()

	// 6c. 导出后的 JSON 文件可经导入流程无损回载，且导出按钮与横幅在设置页正常渲染。
	impHome := t.TempDir()
	b := previewApp(t)
	b.home = impHome
	b.loadPluginsAndThemes()
	b.importThemeFromPathSync(exportDst)
	if b.plugins.themeImportErr != "" || b.plugins.themeImportName != "Cobalt Export" {
		t.Fatalf("re-import exported theme failed: name=%q err=%q", b.plugins.themeImportName, b.plugins.themeImportErr)
	}
	if err := b.exportThemeToPathSync(filepath.Join(t.TempDir(), "active.json"), b.activeResolvedTheme(true)); err != nil {
		t.Fatalf("exportThemeToPathSync active theme: %v", err)
	}
	if b.plugins.themeExportName != "Cobalt Export" {
		t.Fatalf("expected active export name Cobalt Export, got %q", b.plugins.themeExportName)
	}

	// 7. 删除自定义主题后自动回退内置默认，且不会把非分离模式静默切为 ThemeSplit。
	if err := a.deleteCustomThemeSync("custom.my-cobalt-studio"); err != nil {
		t.Fatalf("deleteCustomThemeSync: %v", err)
	}
	if a.state.ThemeLight != "" || a.state.ThemeSplit {
		t.Fatalf("expected ThemeLight reset to default and ThemeSplit=false after delete, got light=%q split=%v", a.state.ThemeLight, a.state.ThemeSplit)
	}
}

// TestPreviewThemeEditorModal 离屏 2× 渲染可视化主题编辑器与 Mayoi 选中徽标外观页，供视觉核验。
func TestPreviewThemeEditorModal(t *testing.T) {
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
	tt.Advance(220 * time.Millisecond)
	tt.Frame()
	save("appearance-mayoi-badge.png", tt)

	m := locales.In("zh-Hans")
	a.openNewThemeEditor(m, false)
	a.themeEdit.activeSlot = themeSlotCursor
	a.themeEdit.pickH, a.themeEdit.pickS, a.themeEdit.pickV = themeEditorHSVFromRGBA(a.themeEdit.slots[themeSlotCursor].color)
	tt.SetDark(false)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	save("theme-editor-light-hsv.png", tt)

	a.openNewThemeEditor(m, true)
	a.themeEdit.editingPluginID = "custom.preview-sample"
	a.themeEdit.name = "Cobalt Midnight"
	a.themeEdit.touched = true
	a.themeEdit.activeSlot = themeSlotANSI0 + 2
	a.themeEdit.pickH, a.themeEdit.pickS, a.themeEdit.pickV = themeEditorHSVFromRGBA(a.themeEdit.slots[themeSlotANSI0+2].color)
	tt.SetDark(true)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	save("theme-editor-dark.png", tt)
}
