package plugin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveUpdateAndDeleteCustomTheme(t *testing.T) {
	home := t.TempDir()
	base := DefaultResolvedTheme(true)
	in := TerminalPaletteInput{
		Name:       "Midnight Slate",
		Appearance: "dark",
		Background: RGBA{0x12, 0x16, 0x1F, 255},
		Foreground: RGBA{0xE6, 0xED, 0xF5, 255},
		Cursor:     RGBA{0x38, 0xBD, 0xF8, 255},
		CursorText: RGBA{0x12, 0x16, 0x1F, 255},
		Selection:  RGBA{0x26, 0x4F, 0x78, 255},
		SelText:    RGBA{0xFF, 0xFF, 0xFF, 255},
		Palette:    base.Terminal.Palette,
	}

	// 1. 新建自定义主题落盘为 custom.midnight-slate
	res1, err := SaveCustomTheme(home, "", in)
	if err != nil {
		t.Fatalf("SaveCustomTheme create: %v", err)
	}
	if res1.PluginID != "custom.midnight-slate" || res1.Appearance != "dark" {
		t.Fatalf("unexpected res1: %+v", res1)
	}

	// 2. 同名再新建不得覆盖已有主题，应自动分配 -2
	res2, err := SaveCustomTheme(home, "", in)
	if err != nil {
		t.Fatalf("SaveCustomTheme duplicate name: %v", err)
	}
	if res2.PluginID == res1.PluginID || res2.PluginID != "custom.midnight-slate-2" {
		t.Fatalf("expected unique custom.midnight-slate-2, got %q", res2.PluginID)
	}

	// 3. 原地编辑已有自定义主题（改名并切为浅色）
	inEdit := in
	inEdit.Name = "Morning Paper"
	inEdit.Appearance = "light"
	inEdit.Background = RGBA{0xFA, 0xF8, 0xF5, 255}
	inEdit.Foreground = RGBA{0x1F, 0x1E, 0x1D, 255}
	resEdit, err := SaveCustomTheme(home, res1.PluginID, inEdit)
	if err != nil {
		t.Fatalf("SaveCustomTheme edit: %v", err)
	}
	if resEdit.PluginID != res1.PluginID || resEdit.Appearance != "light" || resEdit.Name != "Morning Paper" {
		t.Fatalf("unexpected resEdit: %+v", resEdit)
	}
	reg, err := NewRegistry(home)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	inst, ok := reg.Get(res1.PluginID)
	if !ok || !inst.Active() || len(inst.Manifest.Contributes.Themes) != 1 || inst.Manifest.Contributes.Themes[0].Appearance != "light" {
		t.Fatalf("unexpected updated plugin entry: %+v ok=%v", inst, ok)
	}

	// 4. 删除自定义主题，非 custom/imported 插件必须拒绝删除
	if err := DeleteCustomTheme(home, "posse.android"); err == nil {
		t.Fatalf("expected non-custom plugin delete to fail")
	}
	if err := DeleteCustomTheme(home, res1.PluginID); err != nil {
		t.Fatalf("DeleteCustomTheme: %v", err)
	}
	if _, err := os.Stat(res1.PluginDir); !os.IsNotExist(err) {
		t.Fatalf("expected plugin dir removed, err=%v", err)
	}

	// 5. 软链插件目录必须拒绝覆盖与删除
	symTarget := t.TempDir()
	symDir := filepath.Join(PluginsDir(home), "custom.sym-test")
	if err := os.Symlink(symTarget, symDir); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveCustomTheme(home, "custom.sym-test", in); err == nil {
		t.Fatalf("expected symlink overwrite refused")
	}
	if err := DeleteCustomTheme(home, "custom.sym-test"); err == nil {
		t.Fatalf("expected symlink delete refused")
	}

	// 6. 内部 themes 子目录为软链时同样必须拒绝覆盖写入。
	subSymPlugin := filepath.Join(PluginsDir(home), "custom.sub-sym")
	if err := os.MkdirAll(subSymPlugin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(subSymPlugin, "themes")); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveCustomTheme(home, "custom.sub-sym", in); err == nil {
		t.Fatalf("expected symlinked themes subdir overwrite refused")
	}
}

func TestExportCustomThemeRoundTrip(t *testing.T) {
	home := t.TempDir()
	base := DefaultResolvedTheme(true)
	in := TerminalPaletteInput{
		Name:       "Amber Velvet",
		Appearance: "dark",
		Background: RGBA{0x18, 0x15, 0x12, 255},
		Foreground: RGBA{0xF2, 0xEB, 0xE1, 255},
		Cursor:     RGBA{0xD7, 0x77, 0x57, 255},
		CursorText: RGBA{0x18, 0x15, 0x12, 255},
		Selection:  RGBA{0x44, 0x35, 0x2A, 255},
		SelText:    RGBA{0xFF, 0xFF, 0xFF, 255},
		Palette:    base.Terminal.Palette,
	}
	saved, err := SaveCustomTheme(home, "", in)
	if err != nil {
		t.Fatalf("SaveCustomTheme: %v", err)
	}
	if fn := ExportThemeFilename(saved.Name, saved.ThemeID); fn != "amber-velvet.json" {
		t.Fatalf("unexpected default export filename %q", fn)
	}

	outFile := filepath.Join(t.TempDir(), "nested", "custom-export.json")
	if err := ExportThemeFile(outFile, saved.Resolved); err != nil {
		t.Fatalf("ExportThemeFile: %v", err)
	}

	// 软链目标文件必须拒绝覆写。
	symDst := filepath.Join(t.TempDir(), "link.json")
	if err := os.Symlink(outFile, symDst); err != nil {
		t.Fatal(err)
	}
	if err := ExportThemeFile(symDst, saved.Resolved); err == nil {
		t.Fatalf("expected symlink export destination refused")
	}

	// 导入到全新目录后，主题名称、明暗、背景、前景与光标色必须无损还原。
	home2 := t.TempDir()
	imp, err := ImportThemeFile(home2, outFile, "")
	if err != nil {
		t.Fatalf("ImportThemeFile round-trip: %v", err)
	}
	if imp.Format != "posse" || imp.Name != "Amber Velvet" || imp.Appearance != "dark" {
		t.Fatalf("unexpected round-trip import metadata: %+v", imp)
	}
	if imp.Resolved.UI.Background != in.Background || imp.Resolved.UI.Text != in.Foreground || imp.Resolved.Terminal.Cursor != in.Cursor {
		t.Fatalf("round-trip colors drifted: bg=%+v fg=%+v cursor=%+v", imp.Resolved.UI.Background, imp.Resolved.UI.Text, imp.Resolved.Terminal.Cursor)
	}
}
