package plugin

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// RGBA 是独立于 GUI 框架的颜色值，供 internal/plugin 与 internal/app/style.go 共用。
type RGBA struct {
	R, G, B, A uint8
}

// Over 将 c（作为前景，非预乘 Alpha）合成在不透明背景 bg 上，得到不透明色。
func (c RGBA) Over(bg RGBA) RGBA {
	if c.A == 255 {
		return c
	}
	if c.A == 0 {
		return RGBA{bg.R, bg.G, bg.B, 255}
	}
	a := float64(c.A) / 255.0
	inv := 1.0 - a
	return RGBA{
		R: clampByte(float64(c.R)*a + float64(bg.R)*inv),
		G: clampByte(float64(c.G)*a + float64(bg.G)*inv),
		B: clampByte(float64(c.B)*a + float64(bg.B)*inv),
		A: 255,
	}
}

// WithAlpha 返回修改透明度后的副本。
func (c RGBA) WithAlpha(alpha float64) RGBA {
	return RGBA{c.R, c.G, c.B, clampByte(alpha * 255.0)}
}

// ParseColor 安全解析十六进制色值（#RGB、#RGBA、#RRGGBB、#RRGGBBAA），永不 panic。
func ParseColor(s string) (RGBA, error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "#") {
		return RGBA{}, fmt.Errorf("color %q must start with #", s)
	}
	hex := s[1:]
	switch len(hex) {
	case 3, 4:
		r, err1 := parseHexNibble(hex[0])
		g, err2 := parseHexNibble(hex[1])
		b, err3 := parseHexNibble(hex[2])
		a := uint8(255)
		var err4 error
		if len(hex) == 4 {
			a, err4 = parseHexNibble(hex[3])
		}
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
			return RGBA{}, fmt.Errorf("invalid hex color %q", s)
		}
		return RGBA{r, g, b, a}, nil
	case 6, 8:
		v, err := strconv.ParseUint(hex, 16, 32)
		if err != nil {
			return RGBA{}, fmt.Errorf("invalid hex color %q", s)
		}
		if len(hex) == 6 {
			return RGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255}, nil
		}
		return RGBA{uint8(v >> 24), uint8(v >> 16), uint8(v >> 8), uint8(v)}, nil
	default:
		return RGBA{}, fmt.Errorf("invalid hex color length %q", s)
	}
}

func parseHexNibble(b byte) (uint8, error) {
	var v uint8
	switch {
	case b >= '0' && b <= '9':
		v = b - '0'
	case b >= 'a' && b <= 'f':
		v = b - 'a' + 10
	case b >= 'A' && b <= 'F':
		v = b - 'A' + 10
	default:
		return 0, fmt.Errorf("invalid hex digit %q", b)
	}
	return v*16 + v, nil
}

// ResolvedTheme 是经安全解析、Alpha 压平与对比度保底后的完整主题色表，可直接被 style.go 消费。
type ResolvedTheme struct {
	ID       string
	PluginID string
	Name     string
	NameZh   string
	Dark     bool
	UI       ResolvedUIColors
	Palette  ResolvedPaletteColors
	Terminal ResolvedTerminalColors
}

type ResolvedUIColors struct {
	Background   RGBA
	Surface      RGBA
	SurfaceHover RGBA
	SurfacePress RGBA
	Border       RGBA
	Text         RGBA
	TextMuted    RGBA
	Accent       RGBA
	AccentHover  RGBA
	AccentPress  RGBA
	Danger       RGBA
	Selection    RGBA
	Focus        RGBA
}

type ResolvedPaletteColors struct {
	Honey        RGBA
	Sage         RGBA
	Side         RGBA
	Canvas       RGBA
	Card         RGBA
	Band         RGBA
	Raised       RGBA
	Code         RGBA
	Line         RGBA
	Wash         RGBA
	Fill         RGBA
	FillHi       RGBA
	Faint        RGBA
	Shadow       RGBA
	Scrim        RGBA
	GitUntracked RGBA
	Data         [6]RGBA
	SearchText   RGBA // 搜索当前命中高亮上的自适应前景色（确保 WCAG 对比度 >= 4.5）
}

type ResolvedTerminalColors struct {
	Background RGBA
	Foreground RGBA
	Palette    [16]RGBA
}

// DefaultResolvedTheme 返回 Posse 内置基线主题（与 internal/app/style.go 和 internal/term/colors.go 一致）。
func DefaultResolvedTheme(dark bool) ResolvedTheme {
	if dark {
		return ResolvedTheme{
			ID:   "builtin-dark",
			Name: "Posse Dark",
			Dark: true,
			UI: ResolvedUIColors{
				Background:   mustRGBA("#1E1E1D"),
				Surface:      mustRGBA("#2A2A27"),
				SurfaceHover: mustRGBA("#31312E"),
				SurfacePress: mustRGBA("#383835"),
				Border:       mustRGBA("#3A3936"),
				Text:         mustRGBA("#ECEBE4"),
				TextMuted:    mustRGBA("#B4B2AC"),
				Accent:       mustRGBA("#D97757"),
				AccentHover:  mustRGBA("#E38C70"),
				AccentPress:  mustRGBA("#C4643F"),
				Danger:       mustRGBA("#E5534B"),
				Selection:    RGBA{217, 119, 87, 89},
				Focus:        RGBA{217, 119, 87, 153},
			},
			Palette: ResolvedPaletteColors{
				Honey:        mustRGBA("#F2AA2E"),
				Sage:         mustRGBA("#8DBB92"),
				Side:         mustRGBA("#2A2A27"),
				Canvas:       mustRGBA("#171716"),
				Card:         mustRGBA("#1E1E1D"),
				Band:         mustRGBA("#1C1C1B"),
				Raised:       mustRGBA("#2A2A27"),
				Code:         mustRGBA("#141413"),
				Line:         RGBA{255, 255, 255, 20},
				Wash:         RGBA{255, 255, 255, 13},
				Fill:         RGBA{255, 255, 255, 23},
				FillHi:       RGBA{255, 255, 255, 36},
				Faint:        mustRGBA("#7D7B76"),
				Shadow:       RGBA{0, 0, 0, 89},
				Scrim:        RGBA{0, 0, 0, 140},
				GitUntracked: mustRGBA("#E88F89"),
				Data: [6]RGBA{
					mustRGBA("#D97757"), mustRGBA("#7AA2F7"), mustRGBA("#5FBFA0"),
					mustRGBA("#B36AD9"), mustRGBA("#D9A441"), mustRGBA("#4BB3B3"),
				},
				SearchText: mustRGBA("#1E1E1D"),
			},
			Terminal: ResolvedTerminalColors{
				Background: mustRGBA("#1E1E1D"),
				Foreground: mustRGBA("#ECEBE4"),
				Palette: [16]RGBA{
					mustRGBA("#1E1E1D"), mustRGBA("#E06C75"), mustRGBA("#98C379"), mustRGBA("#E5C07B"),
					mustRGBA("#61AFEF"), mustRGBA("#C678DD"), mustRGBA("#56B6C2"), mustRGBA("#DCDAD5"),
					mustRGBA("#5C5B57"), mustRGBA("#E88388"), mustRGBA("#A8CC8C"), mustRGBA("#DBAB79"),
					mustRGBA("#71BEF2"), mustRGBA("#D290E4"), mustRGBA("#66C2CD"), mustRGBA("#ECEBE4"),
				},
			},
		}
	}
	return ResolvedTheme{
		ID:   "builtin-light",
		Name: "Posse Light",
		Dark: false,
		UI: ResolvedUIColors{
			Background:   mustRGBA("#FFFFFF"),
			Surface:      mustRGBA("#F3F2EF"),
			SurfaceHover: mustRGBA("#ECEBE7"),
			SurfacePress: mustRGBA("#E4E2DD"),
			Border:       mustRGBA("#DCDAD5"),
			Text:         mustRGBA("#1F1E1D"),
			TextMuted:    mustRGBA("#6B6966"),
			Accent:       mustRGBA("#C15F3C"),
			AccentHover:  mustRGBA("#AD5333"),
			AccentPress:  mustRGBA("#98482B"),
			Danger:       mustRGBA("#CF222E"),
			Selection:    RGBA{193, 95, 60, 56},
			Focus:        RGBA{193, 95, 60, 128},
		},
		Palette: ResolvedPaletteColors{
			Honey:        mustRGBA("#B5700E"),
			Sage:         mustRGBA("#3E8A4C"),
			Side:         mustRGBA("#F3F2EF"),
			Canvas:       mustRGBA("#F4F3F0"),
			Card:         mustRGBA("#FFFFFF"),
			Band:         mustRGBA("#F8F7F5"),
			Raised:       mustRGBA("#FFFFFF"),
			Code:         mustRGBA("#F5F4F1"),
			Line:         RGBA{0, 0, 0, 20},
			Wash:         RGBA{0, 0, 0, 10},
			Fill:         RGBA{0, 0, 0, 15},
			FillHi:       RGBA{0, 0, 0, 26},
			Faint:        mustRGBA("#999793"),
			Shadow:       RGBA{0, 0, 0, 20},
			Scrim:        RGBA{0, 0, 0, 140},
			GitUntracked: mustRGBA("#B23247"),
			Data: [6]RGBA{
				mustRGBA("#C15F3C"), mustRGBA("#3B6FD9"), mustRGBA("#21866A"),
				mustRGBA("#8E4BB8"), mustRGBA("#A9771A"), mustRGBA("#2B8A8A"),
			},
			SearchText: mustRGBA("#FFFFFF"),
		},
		Terminal: ResolvedTerminalColors{
			Background: mustRGBA("#FFFFFF"),
			Foreground: mustRGBA("#1F1E1D"),
			Palette: [16]RGBA{
				mustRGBA("#1F1E1D"), mustRGBA("#C93B3B"), mustRGBA("#2E7D32"), mustRGBA("#A16207"),
				mustRGBA("#2563EB"), mustRGBA("#9333EA"), mustRGBA("#0E7490"), mustRGBA("#D4D3CE"),
				mustRGBA("#73726E"), mustRGBA("#DC2626"), mustRGBA("#16A34A"), mustRGBA("#CA8A04"),
				mustRGBA("#3B82F6"), mustRGBA("#A855F7"), mustRGBA("#0891B2"), mustRGBA("#F4F3F0"),
			},
		},
	}
}

func mustRGBA(s string) RGBA {
	c, err := ParseColor(s)
	if err != nil {
		panic(err)
	}
	return c
}

// posseThemeFile 是 Posse 原生主题 JSON 的序列化结构。
type posseThemeFile struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	NameZh     string `json:"nameZh,omitempty"`
	Appearance string `json:"appearance"`
	UI         struct {
		Background   string `json:"background"`
		Surface      string `json:"surface"`
		SurfaceHover string `json:"surfaceHover"`
		SurfacePress string `json:"surfacePressed"`
		Border       string `json:"border"`
		Text         string `json:"text"`
		TextMuted    string `json:"textMuted"`
		Accent       string `json:"accent"`
		AccentHover  string `json:"accentHover"`
		AccentPress  string `json:"accentPressed"`
		Danger       string `json:"danger"`
		Selection    string `json:"selection"`
		Focus        string `json:"focus"`
	} `json:"ui"`
	Palette struct {
		Honey        string   `json:"honey"`
		Sage         string   `json:"sage"`
		Side         string   `json:"side"`
		Canvas       string   `json:"canvas"`
		Card         string   `json:"card"`
		Band         string   `json:"band"`
		Raised       string   `json:"raised"`
		Code         string   `json:"code"`
		Line         string   `json:"line"`
		Faint        string   `json:"faint"`
		GitUntracked string   `json:"gitUntracked"`
		Data         []string `json:"data"`
	} `json:"palette"`
	Terminal struct {
		Background string   `json:"background"`
		Foreground string   `json:"foreground"`
		Palette    []string `json:"palette"`
	} `json:"terminal"`
}

// vsCodeThemeFile 是 VS Code Color Theme JSON 的最小子集结构。
type vsCodeThemeFile struct {
	Name    string            `json:"name"`
	Type    string            `json:"type"`
	Include string            `json:"include"`
	Colors  map[string]string `json:"colors"`
}

// LoadThemeContribution 加载并解析单个插件的主题贡献点，返回规范化主题与非致命诊断警告。
func LoadThemeContribution(pluginDir string, tc ThemeContribution) (ResolvedTheme, []string, error) {
	full, err := ResolveInside(pluginDir, tc.Path)
	if err != nil {
		return ResolvedTheme{}, nil, err
	}
	dark := tc.Appearance == "dark"
	format := tc.Format
	if format == "" {
		format = "posse"
	}

	var res ResolvedTheme
	var warns []string
	switch format {
	case "posse":
		res, warns, err = loadPosseTheme(full, dark)
	case "vscode":
		res, warns, err = loadVSCodeTheme(pluginDir, full, dark)
	default:
		return ResolvedTheme{}, nil, fmt.Errorf("unsupported theme format %q", format)
	}
	if err != nil {
		return ResolvedTheme{}, warns, err
	}
	res.ID = tc.ID
	if tc.Name != "" {
		res.Name = tc.Name
	}
	if tc.NameZh != "" {
		res.NameZh = tc.NameZh
	}
	res.Dark = dark
	finalizeTheme(&res)
	return res, warns, nil
}

func loadPosseTheme(path string, dark bool) (ResolvedTheme, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ResolvedTheme{}, nil, err
	}
	var f posseThemeFile
	if err := json.Unmarshal(stripJSONC(raw), &f); err != nil {
		return ResolvedTheme{}, nil, fmt.Errorf("parse theme json: %w", err)
	}
	res := DefaultResolvedTheme(dark)
	var warns []string
	applyOpaque := func(field, s string, dst *RGBA, bg RGBA) {
		if strings.TrimSpace(s) == "" {
			return
		}
		c, err := ParseColor(s)
		if err != nil {
			warns = append(warns, fmt.Sprintf("ignored %s: %v", field, err))
			return
		}
		*dst = c.Over(bg)
	}
	applyColor := func(field, s string, dst *RGBA) {
		if strings.TrimSpace(s) == "" {
			return
		}
		c, err := ParseColor(s)
		if err != nil {
			warns = append(warns, fmt.Sprintf("ignored %s: %v", field, err))
			return
		}
		*dst = c
	}

	applyOpaque("ui.background", f.UI.Background, &res.UI.Background, res.UI.Background)
	bg := res.UI.Background
	res.Palette.Card = bg
	res.Terminal.Background = bg

	applyOpaque("ui.surface", f.UI.Surface, &res.UI.Surface, bg)
	if f.UI.SurfaceHover != "" {
		applyOpaque("ui.surfaceHover", f.UI.SurfaceHover, &res.UI.SurfaceHover, bg)
	} else if f.UI.Surface != "" {
		res.UI.SurfaceHover = shiftLightness(res.UI.Surface, dark, 0.04)
	}
	if f.UI.SurfacePress != "" {
		applyOpaque("ui.surfacePressed", f.UI.SurfacePress, &res.UI.SurfacePress, bg)
	} else if f.UI.Surface != "" {
		res.UI.SurfacePress = shiftLightness(res.UI.Surface, dark, 0.08)
	}
	applyColor("ui.border", f.UI.Border, &res.UI.Border)
	applyOpaque("ui.text", f.UI.Text, &res.UI.Text, bg)
	res.Terminal.Foreground = res.UI.Text
	applyOpaque("ui.textMuted", f.UI.TextMuted, &res.UI.TextMuted, bg)
	applyOpaque("ui.accent", f.UI.Accent, &res.UI.Accent, bg)
	if f.UI.AccentHover != "" {
		applyOpaque("ui.accentHover", f.UI.AccentHover, &res.UI.AccentHover, bg)
	} else if f.UI.Accent != "" {
		res.UI.AccentHover = shiftLightness(res.UI.Accent, dark, 0.06)
	}
	if f.UI.AccentPress != "" {
		applyOpaque("ui.accentPressed", f.UI.AccentPress, &res.UI.AccentPress, bg)
	} else if f.UI.Accent != "" {
		res.UI.AccentPress = shiftLightness(res.UI.Accent, dark, -0.07)
	}
	applyOpaque("ui.danger", f.UI.Danger, &res.UI.Danger, bg)
	if f.UI.Selection != "" {
		applyColor("ui.selection", f.UI.Selection, &res.UI.Selection)
	} else if f.UI.Accent != "" {
		alpha := 0.22
		if dark {
			alpha = 0.35
		}
		res.UI.Selection = res.UI.Accent.WithAlpha(alpha)
	}
	if f.UI.Focus != "" {
		applyColor("ui.focus", f.UI.Focus, &res.UI.Focus)
	} else if f.UI.Accent != "" {
		alpha := 0.50
		if dark {
			alpha = 0.60
		}
		res.UI.Focus = res.UI.Accent.WithAlpha(alpha)
	}

	applyOpaque("palette.honey", f.Palette.Honey, &res.Palette.Honey, bg)
	applyOpaque("palette.sage", f.Palette.Sage, &res.Palette.Sage, bg)
	applyOpaque("palette.side", f.Palette.Side, &res.Palette.Side, bg)
	applyOpaque("palette.canvas", f.Palette.Canvas, &res.Palette.Canvas, bg)
	applyOpaque("palette.card", f.Palette.Card, &res.Palette.Card, bg)
	applyOpaque("palette.band", f.Palette.Band, &res.Palette.Band, bg)
	applyOpaque("palette.raised", f.Palette.Raised, &res.Palette.Raised, bg)
	applyOpaque("palette.code", f.Palette.Code, &res.Palette.Code, bg)
	if f.Palette.Line != "" {
		var line RGBA
		applyColor("palette.line", f.Palette.Line, &line)
		// 透明边框（alpha < 0.04）会抹掉分隔线和浮层高光，回退默认
		if line.A >= 10 {
			res.Palette.Line = line
		}
	}
	applyOpaque("palette.faint", f.Palette.Faint, &res.Palette.Faint, bg)
	applyOpaque("palette.gitUntracked", f.Palette.GitUntracked, &res.Palette.GitUntracked, bg)
	for i := 0; i < len(f.Palette.Data) && i < len(res.Palette.Data); i++ {
		applyOpaque(fmt.Sprintf("palette.data[%d]", i), f.Palette.Data[i], &res.Palette.Data[i], bg)
	}

	applyOpaque("terminal.background", f.Terminal.Background, &res.Terminal.Background, bg)
	applyOpaque("terminal.foreground", f.Terminal.Foreground, &res.Terminal.Foreground, res.Terminal.Background)
	for i := 0; i < len(f.Terminal.Palette) && i < 16; i++ {
		applyOpaque(fmt.Sprintf("terminal.palette[%d]", i), f.Terminal.Palette[i], &res.Terminal.Palette[i], res.Terminal.Background)
	}
	return res, warns, nil
}

func loadVSCodeTheme(pluginDir, path string, dark bool) (ResolvedTheme, []string, error) {
	colors, warns, err := readVSCodeColors(pluginDir, path, 0)
	if err != nil {
		return ResolvedTheme{}, warns, err
	}
	res := DefaultResolvedTheme(dark)

	pick := func(keys ...string) (RGBA, bool) {
		for _, k := range keys {
			raw, ok := colors[k]
			if !ok || strings.TrimSpace(raw) == "" {
				continue
			}
			c, err := ParseColor(raw)
			if err != nil {
				warns = append(warns, fmt.Sprintf("ignored vscode %s: %v", k, err))
				continue
			}
			return c, true
		}
		return RGBA{}, false
	}

	if c, ok := pick("editor.background"); ok {
		res.UI.Background = c.Over(res.UI.Background)
	}
	bg := res.UI.Background
	res.Palette.Card = bg
	res.Terminal.Background = bg

	if c, ok := pick("editor.foreground", "foreground"); ok {
		res.UI.Text = c.Over(bg)
		res.Terminal.Foreground = res.UI.Text
	}
	if c, ok := pick("descriptionForeground", "tab.inactiveForeground", "sideBar.foreground"); ok {
		res.UI.TextMuted = c.Over(bg)
	}
	if c, ok := pick("sideBar.background", "editorWidget.background"); ok {
		s := c.Over(bg)
		res.UI.Surface = s
		res.UI.SurfaceHover = shiftLightness(s, dark, 0.04)
		res.UI.SurfacePress = shiftLightness(s, dark, 0.08)
		res.Palette.Side = s
	}
	if c, ok := pick("activityBar.background", "editorGroupHeader.tabsBackground", "sideBar.background"); ok {
		res.Palette.Canvas = c.Over(bg)
	}
	if c, ok := pick("titleBar.activeBackground", "statusBar.background", "sideBar.background"); ok {
		res.Palette.Band = c.Over(bg)
	}
	if c, ok := pick("menu.background", "editorWidget.background", "dropdown.background", "sideBar.background"); ok {
		res.Palette.Raised = c.Over(bg)
	}
	if c, ok := pick("textCodeBlock.background", "terminal.background", "editor.background"); ok {
		res.Palette.Code = c.Over(bg)
	}
	if c, ok := pick("button.background", "focusBorder", "activityBarBadge.background"); ok {
		ac := c.Over(bg)
		res.UI.Accent = ac
		res.UI.AccentHover = shiftLightness(ac, dark, 0.06)
		res.UI.AccentPress = shiftLightness(ac, dark, -0.07)
		if dark {
			res.UI.Selection = ac.WithAlpha(0.35)
			res.UI.Focus = ac.WithAlpha(0.60)
		} else {
			res.UI.Selection = ac.WithAlpha(0.22)
			res.UI.Focus = ac.WithAlpha(0.50)
		}
	}
	if c, ok := pick("focusBorder"); ok && c.A >= 16 {
		res.UI.Focus = c
	}
	if c, ok := pick("panel.border", "sideBar.border", "editorGroup.border"); ok && c.A >= 10 {
		res.UI.Border = c.Over(bg)
		res.Palette.Line = c
	}
	if c, ok := pick("editorError.foreground", "errorForeground"); ok {
		res.UI.Danger = c.Over(bg)
	}
	if c, ok := pick("editorWarning.foreground"); ok {
		res.Palette.Honey = c.Over(bg)
	}
	if c, ok := pick("gitDecoration.addedResourceForeground"); ok {
		res.Palette.Sage = c.Over(bg)
	}
	if c, ok := pick("gitDecoration.untrackedResourceForeground"); ok {
		res.Palette.GitUntracked = c.Over(bg)
	}
	if c, ok := pick("disabledForeground", "editorLineNumber.foreground"); ok {
		res.Palette.Faint = c.Over(bg)
	}

	// 终端前景/背景与 ANSI 16 色映射
	if c, ok := pick("terminal.background"); ok {
		res.Terminal.Background = c.Over(bg)
	}
	if c, ok := pick("terminal.foreground"); ok {
		res.Terminal.Foreground = c.Over(res.Terminal.Background)
	}
	ansiKeys := [16]string{
		"terminal.ansiBlack", "terminal.ansiRed", "terminal.ansiGreen", "terminal.ansiYellow",
		"terminal.ansiBlue", "terminal.ansiMagenta", "terminal.ansiCyan", "terminal.ansiWhite",
		"terminal.ansiBrightBlack", "terminal.ansiBrightRed", "terminal.ansiBrightGreen", "terminal.ansiBrightYellow",
		"terminal.ansiBrightBlue", "terminal.ansiBrightMagenta", "terminal.ansiBrightCyan", "terminal.ansiBrightWhite",
	}
	for i, k := range ansiKeys {
		if c, ok := pick(k); ok {
			res.Terminal.Palette[i] = c.Over(res.Terminal.Background)
		}
	}
	return res, warns, nil
}

// readVSCodeColors 解析 VS Code 主题（允许 JSONC 和单层同插件目录内相对 include）。
func readVSCodeColors(pluginDir, path string, depth int) (map[string]string, []string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var tf vsCodeThemeFile
	if err := json.Unmarshal(stripJSONC(raw), &tf); err != nil {
		return nil, nil, fmt.Errorf("parse vscode theme: %w", err)
	}
	out := make(map[string]string, len(tf.Colors))
	var warns []string
	if tf.Include != "" {
		if depth >= 1 {
			warns = append(warns, fmt.Sprintf("skipped nested include %q (max depth 1)", tf.Include))
		} else {
			incRel, err := filepath.Rel(pluginDir, filepath.Join(filepath.Dir(path), tf.Include))
			if err != nil {
				warns = append(warns, fmt.Sprintf("invalid include %q", tf.Include))
			} else if incPath, err := ResolveInside(pluginDir, incRel); err != nil {
				warns = append(warns, fmt.Sprintf("blocked include outside plugin root: %q", tf.Include))
			} else {
				baseColors, baseWarns, err := readVSCodeColors(pluginDir, incPath, depth+1)
				warns = append(warns, baseWarns...)
				if err != nil {
					warns = append(warns, fmt.Sprintf("include %q failed: %v", tf.Include, err))
				} else {
					for k, v := range baseColors {
						out[k] = v
					}
				}
			}
		}
	}
	for k, v := range tf.Colors {
		out[k] = v
	}
	return out, warns, nil
}

// finalizeTheme 执行不透明底色保底、卡片/画布最小明度差保底与搜索高亮对比度保底。
func finalizeTheme(t *ResolvedTheme) {
	// 卡片不画边框，完全靠 card 与 canvas 明度差区分；差值 < 0.02 时微调 canvas。
	if math.Abs(relLuminance(t.Palette.Card)-relLuminance(t.Palette.Canvas)) < 0.02 {
		if t.Dark {
			t.Palette.Canvas = shiftLightness(t.Palette.Card, true, -0.03)
		} else {
			t.Palette.Canvas = shiftLightness(t.Palette.Card, false, -0.04)
		}
	}
	// 搜索当前命中底色为 honey @ 0.65 压在终端底色上；按 WCAG 对比度自适应选黑或白字。
	markOn := t.Palette.Honey.WithAlpha(0.65).Over(t.Terminal.Background)
	black := RGBA{0, 0, 0, 255}
	white := RGBA{255, 255, 255, 255}
	if contrastRatio(markOn, black) >= contrastRatio(markOn, white) {
		t.Palette.SearchText = black
	} else {
		t.Palette.SearchText = white
	}
}

// stripJSONC 剥离 JSONC 中的 // 行注释、/* */ 块注释和对象/数组尾逗号。
func stripJSONC(in []byte) []byte {
	out := make([]byte, 0, len(in))
	inStr := false
	esc := false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if inStr {
			out = append(out, c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			out = append(out, c)
			continue
		}
		if c == '/' && i+1 < len(in) {
			if in[i+1] == '/' {
				i += 2
				for i < len(in) && in[i] != '\n' {
					i++
				}
				if i < len(in) {
					out = append(out, '\n')
				}
				continue
			}
			if in[i+1] == '*' {
				i += 2
				for i+1 < len(in) && !(in[i] == '*' && in[i+1] == '/') {
					i++
				}
				i++
				continue
			}
		}
		out = append(out, c)
	}
	// 第二遍剥离尾逗号（逗号后紧跟空白和 } 或 ]）
	res := make([]byte, 0, len(out))
	inStr, esc = false, false
	for i := 0; i < len(out); i++ {
		c := out[i]
		if inStr {
			res = append(res, c)
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			res = append(res, c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(out) && (out[j] == ' ' || out[j] == '\t' || out[j] == '\r' || out[j] == '\n') {
				j++
			}
			if j < len(out) && (out[j] == '}' || out[j] == ']') {
				continue
			}
		}
		res = append(res, c)
	}
	return res
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func shiftLightness(c RGBA, dark bool, delta float64) RGBA {
	// 浅色主题下默认反转增亮方向（悬停微暗）
	if !dark && delta > 0 {
		delta = -delta
	}
	adjust := func(ch uint8) uint8 {
		v := float64(ch)/255.0 + delta
		return clampByte(v * 255.0)
	}
	return RGBA{adjust(c.R), adjust(c.G), adjust(c.B), 255}
}

func relLuminance(c RGBA) float64 {
	lin := func(u uint8) float64 {
		s := float64(u) / 255.0
		if s <= 0.03928 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

func contrastRatio(a, b RGBA) float64 {
	la, lb := relLuminance(a), relLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}
