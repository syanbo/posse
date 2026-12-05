package plugin

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// IsEditableCustomThemePlugin 判断插件 ID 是否为用户通过可视化编辑器或主题导入生成的本地主题插件。
func IsEditableCustomThemePlugin(pluginID string) bool {
	return strings.HasPrefix(pluginID, "custom.") || strings.HasPrefix(pluginID, "imported.")
}

// SaveCustomTheme 将可视化主题编辑器的 22 色输入推导为完整 Posse 主题并保存为本地 L0 插件：
// existingPluginID 为空时自动分配不冲突的新 custom.<slug> ID；非空时原地更新已有的 custom.*/imported.* 插件。
func SaveCustomTheme(home, existingPluginID string, in TerminalPaletteInput) (ImportedThemeResult, error) {
	if strings.TrimSpace(home) == "" {
		return ImportedThemeResult{}, fmt.Errorf("posse home is empty")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return ImportedThemeResult{}, fmt.Errorf("theme name is required")
	}
	in.Name = name

	var pluginID, slug string
	if existingPluginID != "" {
		if !ValidID(existingPluginID) || !IsEditableCustomThemePlugin(existingPluginID) {
			return ImportedThemeResult{}, fmt.Errorf("plugin %q is not an editable custom theme", existingPluginID)
		}
		pluginID = existingPluginID
		if _, after, ok := strings.Cut(pluginID, "."); ok && after != "" {
			slug = after
		} else {
			slug = themeSlugForName(name)
		}
	} else {
		baseSlug := themeSlugForName(name)
		slug, pluginID = allocateCustomThemeID(home, baseSlug, name)
	}

	in.ID = slug
	in.Family = slug
	in.Builtin = false
	res := DeriveThemeFromTerminalColors(in)
	res.ID = slug
	res.Family = slug
	res.Name = name

	appearance := "light"
	if res.Dark {
		appearance = "dark"
	}

	pluginDir, err := ResolveInside(PluginsDir(home), pluginID)
	if err != nil {
		return ImportedThemeResult{}, fmt.Errorf("resolve custom theme dir: %w", err)
	}
	if lfi, lerr := os.Lstat(pluginDir); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
		return ImportedThemeResult{}, fmt.Errorf("refusing to overwrite symlinked plugin directory")
	}

	themeRel := filepath.Join("themes", slug+".json")
	themeJSON, err := MarshalPosseThemeJSON(res)
	if err != nil {
		return ImportedThemeResult{}, fmt.Errorf("encode custom theme: %w", err)
	}
	author := "Custom"
	desc := "Custom color theme"
	if strings.HasPrefix(pluginID, "imported.") {
		author = "Imported"
		desc = "Customized imported color theme"
	}
	manifest := Manifest{
		SchemaVersion: CurrentSchemaVersion,
		ID:            pluginID,
		Name:          res.Name,
		Version:       "1.0.0",
		Description:   desc,
		Author:        author,
		Runtime:       RuntimeSpec{Type: RuntimeNone},
		Contributes: Contributes{
			Themes: []ThemeContribution{{
				ID:         res.ID,
				Name:       res.Name,
				Appearance: appearance,
				Format:     "posse",
				Path:       filepath.ToSlash(themeRel),
			}},
		},
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return ImportedThemeResult{}, fmt.Errorf("encode custom plugin manifest: %w", err)
	}

	themesDir := filepath.Join(pluginDir, "themes")
	// 防御内部 themes 子目录、主题文件或 manifest 为软链时的越权写删。
	for _, p := range []string{themesDir, filepath.Join(pluginDir, themeRel), filepath.Join(pluginDir, ManifestFilename)} {
		if lfi, lerr := os.Lstat(p); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
			return ImportedThemeResult{}, fmt.Errorf("refusing to overwrite symlinked plugin directory")
		}
	}
	if err := os.MkdirAll(themesDir, 0o755); err != nil {
		return ImportedThemeResult{}, fmt.Errorf("create custom plugin dir: %w", err)
	}
	if lfi, lerr := os.Lstat(themesDir); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
		return ImportedThemeResult{}, fmt.Errorf("refusing to overwrite symlinked plugin directory")
	}
	if ents, rerr := os.ReadDir(themesDir); rerr == nil {
		wantName := slug + ".json"
		for _, ent := range ents {
			if !ent.IsDir() && ent.Name() != wantName && strings.HasSuffix(ent.Name(), ".json") {
				_ = os.Remove(filepath.Join(themesDir, ent.Name()))
			}
		}
	}
	if err := writeFileAtomic(filepath.Join(pluginDir, themeRel), append(themeJSON, '\n'), 0o644); err != nil {
		return ImportedThemeResult{}, fmt.Errorf("write custom theme json: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(pluginDir, ManifestFilename), append(manifestBytes, '\n'), 0o644); err != nil {
		return ImportedThemeResult{}, fmt.Errorf("write custom plugin manifest: %w", err)
	}

	reg, err := NewRegistry(home)
	if err != nil {
		return ImportedThemeResult{}, fmt.Errorf("reload plugin registry: %w", err)
	}
	if err := reg.UpdateEntry(pluginID, func(st *EntryState) {
		st.Enabled = true
	}); err != nil {
		return ImportedThemeResult{}, fmt.Errorf("enable custom theme plugin: %w", err)
	}

	res.PluginID = pluginID
	return ImportedThemeResult{
		PluginID:   pluginID,
		ThemeID:    res.ID,
		ScopedID:   pluginID + ":" + res.ID,
		Name:       res.Name,
		Appearance: appearance,
		Format:     "posse",
		PluginDir:  pluginDir,
		Resolved:   res,
	}, nil
}

// DeleteCustomTheme 安全删除用户自定义或导入的本地 L0 主题插件并清理注册表项。
func DeleteCustomTheme(home, pluginID string) error {
	if strings.TrimSpace(home) == "" {
		return fmt.Errorf("posse home is empty")
	}
	if !ValidID(pluginID) || !IsEditableCustomThemePlugin(pluginID) {
		return fmt.Errorf("plugin %q is not an editable custom theme", pluginID)
	}
	pluginDir, err := ResolveInside(PluginsDir(home), pluginID)
	if err != nil {
		return fmt.Errorf("resolve custom theme dir: %w", err)
	}
	if lfi, lerr := os.Lstat(pluginDir); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to delete symlinked plugin directory")
	}
	if err := os.RemoveAll(pluginDir); err != nil {
		return fmt.Errorf("remove custom theme dir: %w", err)
	}
	if reg, err := NewRegistry(home); err == nil {
		_ = reg.RemoveEntry(pluginID)
	}
	return nil
}

// ExportThemeFilename 生成主题导出的默认文件名（<slug>.json）。
func ExportThemeFilename(name, fallbackID string) string {
	base := strings.TrimSpace(name)
	if base == "" {
		base = strings.TrimSpace(fallbackID)
	}
	return themeSlugForName(base) + ".json"
}

// ExportThemeFile 将 ResolvedTheme 导出为可无损重新导入的标准 Posse 主题 JSON 文件。
func ExportThemeFile(dstPath string, t ResolvedTheme) error {
	dst := strings.TrimSpace(dstPath)
	if dst == "" {
		return fmt.Errorf("export path is empty")
	}
	if lfi, err := os.Lstat(dst); err == nil {
		if lfi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to overwrite symlinked export path")
		}
		if lfi.IsDir() {
			return fmt.Errorf("export path is a directory")
		}
	}
	if strings.TrimSpace(t.Name) == "" {
		if strings.TrimSpace(t.ID) != "" {
			t.Name = strings.TrimSpace(t.ID)
		} else {
			t.Name = "Custom Theme"
		}
	}
	if strings.TrimSpace(t.ID) == "" {
		t.ID = themeSlugForName(t.Name)
	}
	if strings.TrimSpace(t.Family) == "" {
		t.Family = inferThemeFamily(t.ID)
	}
	data, err := MarshalPosseThemeJSON(t)
	if err != nil {
		return fmt.Errorf("encode exported theme: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("create export directory: %w", err)
	}
	if err := writeFileAtomic(dst, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("write exported theme: %w", err)
	}
	return nil
}

func allocateCustomThemeID(home, baseSlug, displayName string) (slug, pluginID string) {
	try := func(s string) (string, string, bool) {
		pid := "custom." + s
		if !ValidID(pid) {
			return "", "", false
		}
		dir := filepath.Join(PluginsDir(home), pid)
		if _, err := os.Lstat(dir); os.IsNotExist(err) {
			return s, pid, true
		}
		return "", "", false
	}
	if s, pid, ok := try(baseSlug); ok {
		return s, pid
	}
	for n := 2; n <= 99; n++ {
		suf := "-" + strconv.Itoa(n)
		cand := baseSlug
		if len(cand)+len(suf) > 48 {
			cand = strings.TrimRight(cand[:48-len(suf)], "-")
		}
		if s, pid, ok := try(cand + suf); ok {
			return s, pid
		}
	}
	var buf [4]byte
	for range 16 {
		if _, err := rand.Read(buf[:]); err == nil {
			cand := "theme-" + hex.EncodeToString(buf[:])
			if s, pid, ok := try(cand); ok {
				return s, pid
			}
		}
	}
	fallback := "theme-" + hex.EncodeToString(buf[:])
	return fallback, "custom." + fallback
}
