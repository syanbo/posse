package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"posse/internal/plugin"
	"posse/internal/rpc"
)

type cliThemeEntry struct {
	ID         string `json:"id"`
	Family     string `json:"family,omitempty"`
	Name       string `json:"name"`
	Appearance string `json:"appearance"`
	AlwaysDark bool   `json:"alwaysDark,omitempty"`
	Source     string `json:"source"`
	PluginID   string `json:"pluginId,omitempty"`
}

type cliThemeState struct {
	Mode   string `json:"mode"`
	Light  string `json:"light"`
	Dark   string `json:"dark"`
	Split  bool   `json:"split,omitempty"`
	Accent string `json:"accent,omitempty"`
}

func uiJSONPath(home string) string { return filepath.Join(home, "ui.json") }

// notifyAppThemeReload 尽力通知运行中的 Posse 桌面窗口从 ui.json 热重载主题，防止窗口旧内存态覆盖 CLI 写入。
func (e *env) notifyAppThemeReload() {
	sock := rpc.AppCtlSocket(e.home)
	if _, err := os.Stat(sock); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = rpc.Call(ctx, sock, "theme.reload", nil, nil)
}

func readUIStateRaw(home string) (map[string]any, error) {
	b, err := os.ReadFile(uiJSONPath(home))
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return map[string]any{}, nil
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("parse ui.json: %w", err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func writeUIStateRaw(home string, m map[string]any) error {
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(home, ".ui.json-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(append(data, '\n')); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, uiJSONPath(home)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func extractThemeState(raw map[string]any) cliThemeState {
	str := func(k string) string {
		if v, ok := raw[k].(string); ok {
			return v
		}
		return ""
	}
	st := cliThemeState{
		Mode:   str("theme"),
		Light:  str("themeLight"),
		Dark:   str("themeDark"),
		Accent: str("themeAccent"),
	}
	if st.Mode == "" {
		st.Mode = "system"
	}
	if b, ok := raw["themeSplit"].(bool); ok {
		st.Split = b
	}
	return st
}

func collectAllCLIThemes(home string) ([]cliThemeEntry, error) {
	var out []cliThemeEntry
	for _, bf := range plugin.BuiltinThemeFamilies() {
		if bf.Light != nil {
			id := bf.Light.ID
			if id == "" {
				id = "posse-warm-light"
			}
			out = append(out, cliThemeEntry{
				ID: id, Family: bf.ID, Name: bf.Name, Appearance: "light", Source: "builtin",
			})
		}
		if bf.Dark != nil {
			id := bf.Dark.ID
			if id == "" {
				id = "posse-warm-dark"
			}
			out = append(out, cliThemeEntry{
				ID: id, Family: bf.ID, Name: bf.Name, Appearance: "dark", AlwaysDark: bf.AlwaysDark, Source: "builtin",
			})
		}
	}
	reg, err := plugin.NewRegistry(home)
	if err != nil {
		return out, err
	}
	// 与桌面端 loadPluginsAndThemes 保持一致：加载主题内容、按 (pluginID, family) 归并判定 AlwaysDark。
	for _, p := range reg.List() {
		if !p.Active() {
			continue
		}
		type loadedItem struct {
			entry cliThemeEntry
			fam   string
		}
		var items []loadedItem
		famHasLight := map[string]bool{}
		for _, tc := range p.Manifest.Contributes.Themes {
			res, _, err := plugin.LoadThemeContribution(p.Dir, tc)
			if err != nil {
				continue
			}
			famKey := p.Manifest.ID + ":" + res.Family
			if tc.Appearance == "light" {
				famHasLight[famKey] = true
			}
			items = append(items, loadedItem{
				entry: cliThemeEntry{
					ID:         p.Manifest.ID + ":" + res.ID,
					Family:     famKey,
					Name:       res.Name,
					Appearance: tc.Appearance,
					AlwaysDark: res.AlwaysDark,
					Source:     "plugin",
					PluginID:   p.Manifest.ID,
				},
				fam: famKey,
			})
		}
		for _, it := range items {
			if it.entry.Appearance == "dark" && !famHasLight[it.fam] {
				it.entry.AlwaysDark = true
			}
			out = append(out, it.entry)
		}
	}
	return out, nil
}

func cmdThemeList(e *env, args []string) error {
	fs := flag.NewFlagSet("theme list", flag.ContinueOnError)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	raw, err := readUIStateRaw(e.home)
	if err != nil {
		return err
	}
	active := extractThemeState(raw)
	entries, err := collectAllCLIThemes(e.home)
	if err != nil {
		return err
	}
	return e.emit(map[string]any{
		"active": active,
		"themes": entries,
	}, func() {
		fmt.Fprintf(e.out, "Active: mode=%s light=%s dark=%s", active.Mode, emptyOrDefault(active.Light, "default"), emptyOrDefault(active.Dark, "default"))
		if active.Accent != "" {
			fmt.Fprintf(e.out, " accent=%s", active.Accent)
		}
		fmt.Fprintln(e.out)
		tw := e.table()
		fmt.Fprintln(tw, "ID\tFAMILY\tAPPEARANCE\tSOURCE\tNAME")
		for _, it := range entries {
			app := it.Appearance
			if it.AlwaysDark {
				app = "dark (always)"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", it.ID, it.Family, app, it.Source, it.Name)
		}
		_ = tw.Flush()
	})
}

func cmdThemeSet(e *env, args []string) error {
	fs := flag.NewFlagSet("theme set", flag.ContinueOnError)
	mode := fs.String("mode", "", "appearance mode: system, light, or dark")
	light := fs.String("light", "", "explicit light theme id (use 'default' for built-in)")
	dark := fs.String("dark", "", "explicit dark theme id (use 'default' for built-in)")
	accent := fs.String("accent", "", "accent color override hex (#RRGGBB) or 'none' to reset")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 1 {
		return fmt.Errorf("unexpected extra arguments: %s", strings.Join(pos[1:], " "))
	}
	if len(pos) == 0 && *mode == "" && *light == "" && *dark == "" && *accent == "" {
		return fmt.Errorf("specify a theme family/id or at least one flag (--mode, --light, --dark, --accent)")
	}

	raw, err := readUIStateRaw(e.home)
	if err != nil {
		return err
	}
	entries, err := collectAllCLIThemes(e.home)
	if err != nil {
		return err
	}

	if *mode != "" {
		switch strings.ToLower(strings.TrimSpace(*mode)) {
		case "system", "auto":
			delete(raw, "theme")
		case "light":
			raw["theme"] = "light"
		case "dark":
			raw["theme"] = "dark"
		default:
			return fmt.Errorf("invalid appearance mode %q (want system, light, or dark)", *mode)
		}
	}

	if *accent != "" {
		a := strings.TrimSpace(*accent)
		if strings.EqualFold(a, "none") || strings.EqualFold(a, "default") || strings.EqualFold(a, "auto") {
			delete(raw, "themeAccent")
		} else {
			c, err := plugin.ParseColor(a)
			if err != nil || c.A == 0 {
				return fmt.Errorf("invalid accent color %q", a)
			}
			// 规范化为不透明 6 位十六进制，避免半透明强调色导致控件隐形。
			raw["themeAccent"] = plugin.FormatHex(plugin.RGBA{R: c.R, G: c.G, B: c.B, A: 255})
		}
	}

	if len(pos) > 0 {
		target := strings.TrimSpace(pos[0])
		if err := applyCLIThemeTarget(raw, entries, target); err != nil {
			return err
		}
	}

	if *light != "" {
		v, err := resolveCLISlotID(entries, *light, "light")
		if err != nil {
			return err
		}
		setOrDeleteString(raw, "themeLight", v)
		raw["themeSplit"] = true
	}
	if *dark != "" {
		v, err := resolveCLISlotID(entries, *dark, "dark")
		if err != nil {
			return err
		}
		setOrDeleteString(raw, "themeDark", v)
		raw["themeSplit"] = true
	}

	if err := writeUIStateRaw(e.home, raw); err != nil {
		return err
	}
	e.notifyAppThemeReload()
	active := extractThemeState(raw)
	return e.emit(active, func() {
		fmt.Fprintf(e.out, "Updated theme: mode=%s light=%s dark=%s", active.Mode, emptyOrDefault(active.Light, "default"), emptyOrDefault(active.Dark, "default"))
		if active.Accent != "" {
			fmt.Fprintf(e.out, " accent=%s", active.Accent)
		}
		fmt.Fprintln(e.out)
	})
}

func cmdThemeImport(e *env, args []string) error {
	fs := flag.NewFlagSet("theme import", flag.ContinueOnError)
	name := fs.String("name", "", "override imported theme display name")
	applyNow := fs.Bool("apply", false, "immediately set the imported theme in ui.json")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if err := need(pos, 1, "theme import"); err != nil {
		return err
	}
	res, err := plugin.ImportThemeFile(e.home, pos[0], *name)
	if err != nil {
		return err
	}
	if *applyNow {
		raw, err := readUIStateRaw(e.home)
		if err != nil {
			return err
		}
		if res.Appearance == "dark" {
			raw["themeLight"] = res.ScopedID
			raw["themeDark"] = res.ScopedID
			delete(raw, "themeSplit")
		} else {
			raw["themeLight"] = res.ScopedID
			raw["themeSplit"] = true
		}
		if err := writeUIStateRaw(e.home, raw); err != nil {
			return err
		}
	}
	e.reloadDaemonPlugins(res.PluginID)
	e.notifyAppThemeReload()
	return e.emit(res, func() {
		fmt.Fprintf(e.out, "Imported %s theme %q as %s (%s)\n", res.Format, res.Name, res.ScopedID, res.Appearance)
	})
}

func applyCLIThemeTarget(raw map[string]any, entries []cliThemeEntry, target string) error {
	low := strings.ToLower(target)
	if low == "default" || low == "posse-warm" || low == "posse" {
		delete(raw, "themeLight")
		delete(raw, "themeDark")
		delete(raw, "themeSplit")
		return nil
	}
	// 先匹配家族（同时配置浅色与深色）
	var famLight, famDark *cliThemeEntry
	for i := range entries {
		it := &entries[i]
		if strings.EqualFold(it.Family, target) || strings.EqualFold(it.Name, target) || (it.PluginID != "" && strings.EqualFold(it.PluginID, target)) {
			if it.Appearance == "light" && famLight == nil {
				famLight = it
			}
			if it.Appearance == "dark" && famDark == nil {
				famDark = it
			}
		}
	}
	if famLight != nil || famDark != nil {
		if famDark != nil && famLight == nil && famDark.AlwaysDark {
			raw["themeLight"] = famDark.ID
			raw["themeDark"] = famDark.ID
			delete(raw, "themeSplit")
			return nil
		}
		if famLight != nil {
			setOrDeleteString(raw, "themeLight", normalizeDefaultID(famLight.ID))
		}
		if famDark != nil {
			setOrDeleteString(raw, "themeDark", normalizeDefaultID(famDark.ID))
		}
		delete(raw, "themeSplit")
		return nil
	}
	// 再按具体主题 ID 匹配
	for i := range entries {
		it := &entries[i]
		if strings.EqualFold(it.ID, target) {
			if it.AlwaysDark {
				raw["themeLight"] = it.ID
				raw["themeDark"] = it.ID
				delete(raw, "themeSplit")
				return nil
			}
			if it.Appearance == "dark" {
				setOrDeleteString(raw, "themeDark", normalizeDefaultID(it.ID))
			} else {
				setOrDeleteString(raw, "themeLight", normalizeDefaultID(it.ID))
			}
			raw["themeSplit"] = true
			return nil
		}
	}
	return fmt.Errorf("theme %q not found", target)
}

func resolveCLISlotID(entries []cliThemeEntry, target, wantAppearance string) (string, error) {
	low := strings.ToLower(strings.TrimSpace(target))
	if low == "default" || low == "posse-warm" || low == "builtin" {
		return "", nil
	}
	for _, it := range entries {
		if it.Appearance != wantAppearance {
			continue
		}
		if strings.EqualFold(it.ID, target) || strings.EqualFold(it.Family, target) || strings.EqualFold(it.Name, target) {
			return normalizeDefaultID(it.ID), nil
		}
	}
	return "", fmt.Errorf("%s theme %q not found", wantAppearance, target)
}

func normalizeDefaultID(id string) string {
	if id == "posse-warm-light" || id == "posse-warm-dark" {
		return ""
	}
	return id
}

func setOrDeleteString(m map[string]any, key, val string) {
	if val == "" {
		delete(m, key)
	} else {
		m[key] = val
	}
}

func emptyOrDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
