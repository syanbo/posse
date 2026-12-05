package plugin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const maxThemeFileBytes = 2 * 1024 * 1024

// ImportedThemeResult 描述一次主题文件导入为本地 L0 插件的结果。
type ImportedThemeResult struct {
	PluginID   string        `json:"pluginId"`
	ThemeID    string        `json:"themeId"`
	ScopedID   string        `json:"scopedId"`
	Name       string        `json:"name"`
	Appearance string        `json:"appearance"`
	Format     string        `json:"format"`
	PluginDir  string        `json:"pluginDir"`
	Warnings   []string      `json:"warnings,omitempty"`
	Resolved   ResolvedTheme `json:"-"`
}

func stripUTF8BOM(b []byte) []byte {
	return bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
}

// readBoundedFile 先校验普通文件与尺寸上限，再经 LimitReader 限长读取，避免误选大文件或特殊设备导致 OOM。
func readBoundedFile(path string, maxBytes int64) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("theme file is not a regular file")
	}
	if fi.Size() > maxBytes {
		return nil, fmt.Errorf("theme file exceeds 2 MiB limit")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("theme file exceeds 2 MiB limit")
	}
	return data, nil
}

// ParseGhosttyTheme 解析 Ghostty 主题文件（key = value，含 background/foreground/cursor-color/palette = N=#...）。
// 仅按底色亮度设置 Dark，不强制置 AlwaysDark，以便双模插件同时声明浅/深 Ghostty 文件时正常工作。
func ParseGhosttyTheme(data []byte, id, name string) (ResolvedTheme, []string, error) {
	data = stripUTF8BOM(data)
	var (
		bg, fg, cur, curText, selBg, selFg RGBA
		hasBg, hasFg                       bool
		pal                                [16]RGBA
		warns                              []string
	)
	parseHex := func(raw string) (RGBA, error) {
		s := strings.TrimSpace(raw)
		s = strings.Trim(s, `"'`)
		if s != "" && !strings.HasPrefix(s, "#") {
			s = "#" + s
		}
		return ParseColor(s)
	}

	for lineNo, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(k))
		val := strings.TrimSpace(v)
		switch key {
		case "background":
			c, err := parseHex(val)
			if err != nil {
				warns = append(warns, fmt.Sprintf("line %d ignored background: %v", lineNo+1, err))
			} else {
				bg, hasBg = c, true
			}
		case "foreground":
			c, err := parseHex(val)
			if err != nil {
				warns = append(warns, fmt.Sprintf("line %d ignored foreground: %v", lineNo+1, err))
			} else {
				fg, hasFg = c, true
			}
		case "cursor-color":
			if c, err := parseHex(val); err == nil {
				cur = c
			} else {
				warns = append(warns, fmt.Sprintf("line %d ignored cursor-color: %v", lineNo+1, err))
			}
		case "cursor-text":
			if c, err := parseHex(val); err == nil {
				curText = c
			}
		case "selection-background":
			if c, err := parseHex(val); err == nil {
				selBg = c
			}
		case "selection-foreground":
			if c, err := parseHex(val); err == nil {
				selFg = c
			}
		case "palette":
			idxStr, colStr, ok := strings.Cut(val, "=")
			if !ok {
				warns = append(warns, fmt.Sprintf("line %d malformed palette entry", lineNo+1))
				continue
			}
			idx, err := strconv.Atoi(strings.TrimSpace(idxStr))
			if err != nil || idx < 0 || idx >= 16 {
				continue
			}
			c, err := parseHex(colStr)
			if err != nil {
				warns = append(warns, fmt.Sprintf("line %d ignored palette[%d]: %v", lineNo+1, idx, err))
				continue
			}
			pal[idx] = c
		}
	}
	if !hasBg || !hasFg {
		return ResolvedTheme{}, warns, fmt.Errorf("ghostty theme requires background and foreground colors")
	}
	if name == "" {
		name = id
	}
	res := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID:         id,
		Family:     inferThemeFamily(id),
		Name:       name,
		Desc:       "Imported from Ghostty theme",
		Background: bg,
		Foreground: fg,
		Cursor:     cur,
		CursorText: curText,
		Selection:  selBg,
		SelText:    selFg,
		Palette:    pal,
	})
	return res, warns, nil
}

// ParseITermTheme 解析 iTerm2 .itermcolors XML plist 配色文件（纯标准库 encoding/xml）。
func ParseITermTheme(data []byte, id, name string) (ResolvedTheme, []string, error) {
	colors, err := parseITermPlistColors(stripUTF8BOM(data))
	if err != nil {
		return ResolvedTheme{}, nil, fmt.Errorf("parse itermcolors plist: %w", err)
	}
	bg, hasBg := colors["Background Color"]
	fg, hasFg := colors["Foreground Color"]
	if !hasBg || !hasFg {
		return ResolvedTheme{}, nil, fmt.Errorf("itermcolors missing Background Color or Foreground Color")
	}
	var pal [16]RGBA
	for i := range 16 {
		if c, ok := colors[fmt.Sprintf("Ansi %d Color", i)]; ok {
			pal[i] = c
		}
	}
	if name == "" {
		name = id
	}
	res := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID:         id,
		Family:     inferThemeFamily(id),
		Name:       name,
		Desc:       "Imported from iTerm2 color scheme",
		Background: bg,
		Foreground: fg,
		Cursor:     colors["Cursor Color"],
		CursorText: colors["Cursor Text Color"],
		Selection:  colors["Selection Color"],
		SelText:    colors["Selected Text Color"],
		Palette:    pal,
	})
	return res, nil, nil
}

// parseITermPlistColors 解析 Apple XML plist 顶层 <dict> 里的颜色键。
func parseITermPlistColors(data []byte) (map[string]RGBA, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "dict" {
			break
		}
	}
	out := map[string]RGBA{}
	var curKey string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch el := tok.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "key":
				var k string
				if err := dec.DecodeElement(&k, &el); err != nil {
					return nil, err
				}
				curKey = strings.TrimSpace(k)
			case "dict":
				c, ok, err := readITermColorDict(dec)
				if err != nil {
					return nil, err
				}
				if ok && curKey != "" {
					out[curKey] = c
				}
				curKey = ""
			default:
				if err := dec.Skip(); err != nil {
					return nil, err
				}
				curKey = ""
			}
		case xml.EndElement:
			if el.Name.Local == "dict" {
				return out, nil
			}
		}
	}
	return out, nil
}

func readITermColorDict(dec *xml.Decoder) (RGBA, bool, error) {
	var r, g, b float64
	a := 1.0
	var hasR, hasG, hasB bool
	var key string
	for {
		tok, err := dec.Token()
		if err != nil {
			return RGBA{}, false, err
		}
		switch el := tok.(type) {
		case xml.StartElement:
			switch el.Name.Local {
			case "key":
				var k string
				if err := dec.DecodeElement(&k, &el); err != nil {
					return RGBA{}, false, err
				}
				key = strings.TrimSpace(k)
			case "real", "integer", "string":
				var raw string
				if err := dec.DecodeElement(&raw, &el); err != nil {
					return RGBA{}, false, err
				}
				if v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64); err == nil {
					switch key {
					case "Red Component":
						r, hasR = v, true
					case "Green Component":
						g, hasG = v, true
					case "Blue Component":
						b, hasB = v, true
					case "Alpha Component":
						a = v
					}
				}
				key = ""
			default:
				if err := dec.Skip(); err != nil {
					return RGBA{}, false, err
				}
				key = ""
			}
		case xml.EndElement:
			if el.Name.Local == "dict" {
				if !hasR || !hasG || !hasB {
					return RGBA{}, false, nil
				}
				return RGBA{
					R: clampByte(r * 255.0),
					G: clampByte(g * 255.0),
					B: clampByte(b * 255.0),
					A: clampByte(a * 255.0),
				}, true, nil
			}
		}
	}
}

// SniffThemeFormat 根据扩展名和文件头内容嗅探主题格式（iterm2 / vscode / posse / ghostty）。
func SniffThemeFormat(path string, data []byte) string {
	ext := strings.ToLower(filepath.Ext(path))
	trim := bytes.TrimSpace(stripUTF8BOM(data))
	if ext == ".itermcolors" || bytes.HasPrefix(trim, []byte("<?xml")) || bytes.Contains(trim[:min(len(trim), 256)], []byte("<plist")) {
		return "iterm2"
	}
	if ext == ".json" || ext == ".jsonc" || bytes.HasPrefix(trim, []byte("{")) || bytes.HasPrefix(trim, []byte("//")) || bytes.HasPrefix(trim, []byte("/*")) {
		var probe struct {
			Schema      string         `json:"$schema"`
			Include     string         `json:"include"`
			Colors      map[string]any `json:"colors"`
			TokenColors any            `json:"tokenColors"`
		}
		if json.Unmarshal(stripJSONC(trim), &probe) == nil {
			if len(probe.Colors) > 0 || strings.TrimSpace(probe.Include) != "" || probe.TokenColors != nil || strings.Contains(strings.ToLower(probe.Schema), "vscode") {
				return "vscode"
			}
		}
		return "posse"
	}
	return "ghostty"
}

// ImportThemeFile 解析 Ghostty / iTerm2 / VS Code / Posse 主题文件并安装为本地 L0 插件（imported.<slug>）。
func ImportThemeFile(home, srcPath, customName string) (ImportedThemeResult, error) {
	if strings.TrimSpace(home) == "" {
		return ImportedThemeResult{}, fmt.Errorf("missing posse home directory")
	}
	absPath, err := filepath.Abs(strings.TrimSpace(srcPath))
	if err != nil {
		return ImportedThemeResult{}, fmt.Errorf("resolve theme path: %w", err)
	}
	raw, err := readBoundedFile(absPath, maxThemeFileBytes)
	if err != nil {
		return ImportedThemeResult{}, fmt.Errorf("read theme file: %w", err)
	}
	if len(bytes.TrimSpace(stripUTF8BOM(raw))) == 0 {
		return ImportedThemeResult{}, fmt.Errorf("theme file is empty")
	}

	base := filepath.Base(absPath)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	displayName := strings.TrimSpace(customName)
	if displayName == "" {
		displayName = strings.TrimSpace(stem)
	}
	if displayName == "" {
		displayName = "Imported Theme"
	}
	slug := themeSlugForName(displayName)

	format := SniffThemeFormat(absPath, raw)
	var (
		res   ResolvedTheme
		warns []string
	)
	switch format {
	case "iterm2":
		res, warns, err = ParseITermTheme(raw, slug, displayName)
		if err == nil {
			res.AlwaysDark = res.Dark
		}
	case "ghostty":
		res, warns, err = ParseGhosttyTheme(raw, slug, displayName)
		if err == nil {
			res.AlwaysDark = res.Dark
		}
	case "vscode":
		dark, explicit := detectVSCodeDark(raw)
		res, warns, err = loadVSCodeTheme(filepath.Dir(absPath), absPath, dark)
		if err == nil {
			// 未显式声明 type 时，结合最终 include 后的 editor.background 重算深浅，避免浅底被误判为深色。
			if !explicit {
				inferredDark := IsDarkColor(res.UI.Background)
				if inferredDark != dark {
					res, warns, err = loadVSCodeTheme(filepath.Dir(absPath), absPath, inferredDark)
				}
			}
		}
		if err == nil {
			res.ID = slug
			res.Family = inferThemeFamily(slug)
			if strings.TrimSpace(customName) != "" || res.Name == "" {
				res.Name = displayName
			}
			res.AlwaysDark = res.Dark
			finalizeTheme(&res)
		}
	case "posse":
		dark, explicit := detectPosseDark(raw)
		res, warns, err = loadPosseTheme(absPath, dark)
		if err == nil && !explicit {
			inferredDark := IsDarkColor(res.UI.Background)
			if inferredDark != dark {
				res, warns, err = loadPosseTheme(absPath, inferredDark)
			}
		}
		if err == nil {
			res.ID = slug
			if res.Family == "" {
				res.Family = inferThemeFamily(slug)
			}
			if strings.TrimSpace(customName) != "" || res.Name == "" {
				res.Name = displayName
			}
			finalizeTheme(&res)
		}
	default:
		return ImportedThemeResult{}, fmt.Errorf("unsupported theme format %q", format)
	}
	if err != nil {
		return ImportedThemeResult{}, err
	}

	appearance := "light"
	if res.Dark {
		appearance = "dark"
	}
	pluginID := "imported." + slug
	if !ValidID(pluginID) {
		h := sha256.Sum256([]byte(displayName))
		slug = "theme-" + hex.EncodeToString(h[:4])
		pluginID = "imported." + slug
		res.ID = slug
	}
	pluginDir := filepath.Join(PluginsDir(home), pluginID)
	// 拒绝穿透软链覆写外部 link 插件目录。
	if lfi, lerr := os.Lstat(pluginDir); lerr == nil && lfi.Mode()&os.ModeSymlink != 0 {
		return ImportedThemeResult{}, fmt.Errorf("refusing to overwrite symlinked plugin directory")
	}

	themeRel := filepath.Join("themes", slug+".json")
	themeJSON, err := MarshalPosseThemeJSON(res)
	if err != nil {
		return ImportedThemeResult{}, fmt.Errorf("encode imported theme: %w", err)
	}
	manifest := Manifest{
		SchemaVersion: CurrentSchemaVersion,
		ID:            pluginID,
		Name:          res.Name,
		Version:       "1.0.0",
		Description:   fmt.Sprintf("Imported %s color theme", format),
		Author:        "Imported",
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
		return ImportedThemeResult{}, fmt.Errorf("encode plugin manifest: %w", err)
	}

	themesDir := filepath.Join(pluginDir, "themes")
	if err := os.MkdirAll(themesDir, 0o755); err != nil {
		return ImportedThemeResult{}, fmt.Errorf("create imported plugin dir: %w", err)
	}
	// 清理同名导入插件目录里残留的旧主题 JSON 文件。
	if ents, rerr := os.ReadDir(themesDir); rerr == nil {
		wantName := slug + ".json"
		for _, ent := range ents {
			if !ent.IsDir() && ent.Name() != wantName && strings.HasSuffix(ent.Name(), ".json") {
				_ = os.Remove(filepath.Join(themesDir, ent.Name()))
			}
		}
	}
	if err := writeFileAtomic(filepath.Join(pluginDir, themeRel), append(themeJSON, '\n'), 0o644); err != nil {
		return ImportedThemeResult{}, fmt.Errorf("write imported theme json: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(pluginDir, ManifestFilename), append(manifestBytes, '\n'), 0o644); err != nil {
		return ImportedThemeResult{}, fmt.Errorf("write imported plugin manifest: %w", err)
	}

	reg, err := NewRegistry(home)
	if err != nil {
		return ImportedThemeResult{}, fmt.Errorf("reload plugin registry: %w", err)
	}
	if err := reg.UpdateEntry(pluginID, func(st *EntryState) {
		st.Enabled = true
	}); err != nil {
		return ImportedThemeResult{}, fmt.Errorf("enable imported theme plugin: %w", err)
	}

	res.PluginID = pluginID
	return ImportedThemeResult{
		PluginID:   pluginID,
		ThemeID:    res.ID,
		ScopedID:   pluginID + ":" + res.ID,
		Name:       res.Name,
		Appearance: appearance,
		Format:     format,
		PluginDir:  pluginDir,
		Warnings:   warns,
		Resolved:   res,
	}, nil
}

// DetectGhosttyTheme 从常见 Ghostty 配置路径探测当前配置的主题文件（支持 XDG_CONFIG_HOME、~/ 与 dark:...,light:... 语法）。
func DetectGhosttyTheme(userHome string) (themeName, themePath string, ok bool) {
	if strings.TrimSpace(userHome) == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", "", false
		}
		userHome = h
	}
	cfgCandidates := make([]string, 0, 3)
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		cfgCandidates = append(cfgCandidates, filepath.Join(xdg, "ghostty", "config"))
	}
	cfgCandidates = append(cfgCandidates,
		filepath.Join(userHome, ".config", "ghostty", "config"),
		filepath.Join(userHome, "Library", "Application Support", "com.mitchellh.ghostty", "config"),
	)
	var rawTheme string
	for _, p := range cfgCandidates {
		b, err := readBoundedFile(p, 512*1024)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(stripUTF8BOM(b)), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, has := strings.Cut(line, "=")
			if has && strings.TrimSpace(k) == "theme" {
				rawTheme = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		if rawTheme != "" {
			break
		}
	}
	if rawTheme == "" {
		return "", "", false
	}
	chosen := rawTheme
	if strings.Contains(rawTheme, ",") || strings.Contains(rawTheme, ":") {
		parts := strings.Split(rawTheme, ",")
		chosen = ""
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if strings.HasPrefix(part, "dark:") {
				chosen = strings.TrimSpace(strings.TrimPrefix(part, "dark:"))
				break
			}
		}
		if chosen == "" && len(parts) > 0 {
			p := strings.TrimSpace(parts[0])
			if _, rhs, has := strings.Cut(p, ":"); has {
				chosen = strings.TrimSpace(rhs)
			} else {
				chosen = p
			}
		}
	}
	if chosen == "" {
		return "", "", false
	}
	if strings.HasPrefix(chosen, "~/") {
		chosen = filepath.Join(userHome, strings.TrimPrefix(chosen, "~/"))
	}
	if filepath.IsAbs(chosen) {
		if st, err := os.Stat(chosen); err == nil && st.Mode().IsRegular() {
			return filepath.Base(chosen), chosen, true
		}
	}
	searchDirs := make([]string, 0, 4)
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		searchDirs = append(searchDirs, filepath.Join(xdg, "ghostty", "themes"))
	}
	searchDirs = append(searchDirs,
		filepath.Join(userHome, ".config", "ghostty", "themes"),
		filepath.Join(userHome, "Library", "Application Support", "com.mitchellh.ghostty", "themes"),
		"/Applications/Ghostty.app/Contents/Resources/ghostty/themes",
	)
	for _, dir := range searchDirs {
		cand, err := ResolveInside(dir, chosen)
		if err != nil {
			continue
		}
		if st, err := os.Stat(cand); err == nil && st.Mode().IsRegular() {
			return chosen, cand, true
		}
	}
	return chosen, "", false
}

// themeSlugForName 生成安全且不碰撞的插件 slug：含非 ASCII、为空或超长时附带短哈希，避免不同中文/长名主题相互覆盖。
func themeSlugForName(displayName string) string {
	trimmed := strings.TrimSpace(displayName)
	var b strings.Builder
	prevDash := false
	hasNonASCII := false
	for _, r := range strings.ToLower(trimmed) {
		if r > 127 {
			hasNonASCII = true
			continue
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	needHash := hasNonASCII || slug == "" || len(slug) > 40
	if !needHash {
		return slug
	}
	h := sha256.Sum256([]byte(trimmed))
	suf := hex.EncodeToString(h[:4])
	if len(slug) > 30 {
		slug = strings.TrimRight(slug[:30], "-")
	}
	if slug == "" {
		return "theme-" + suf
	}
	return slug + "-" + suf
}

func detectVSCodeDark(raw []byte) (dark bool, explicit bool) {
	var tf vsCodeThemeFile
	if err := json.Unmarshal(stripJSONC(stripUTF8BOM(raw)), &tf); err != nil {
		return true, false
	}
	if strings.EqualFold(tf.Type, "light") {
		return false, true
	}
	if strings.EqualFold(tf.Type, "dark") || strings.EqualFold(tf.Type, "hc") || strings.EqualFold(tf.Type, "hcDark") {
		return true, true
	}
	if bg, ok := tf.Colors["editor.background"]; ok {
		if c, err := ParseColor(bg); err == nil {
			return IsDarkColor(c), false
		}
	}
	return true, false
}

func detectPosseDark(raw []byte) (dark bool, explicit bool) {
	var pf posseThemeFile
	if err := json.Unmarshal(stripJSONC(stripUTF8BOM(raw)), &pf); err != nil {
		return true, false
	}
	if strings.EqualFold(pf.Appearance, "light") {
		return false, true
	}
	if strings.EqualFold(pf.Appearance, "dark") {
		return true, true
	}
	if pf.UI.Background != "" {
		if c, err := ParseColor(pf.UI.Background); err == nil {
			return IsDarkColor(c), false
		}
	}
	return true, false
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".posse-theme-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Chmod(perm); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
