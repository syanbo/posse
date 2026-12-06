package plugin

import (
	"encoding/json"
	"fmt"
	"math"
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
	ID         string
	Family     string
	PluginID   string
	Name       string
	NameZh     string
	Desc       string
	DescZh     string
	Dark       bool
	AlwaysDark bool
	Builtin    bool
	UI         ResolvedUIColors
	Palette    ResolvedPaletteColors
	Terminal   ResolvedTerminalColors
	Editor     ResolvedEditorSyntax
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
	AccentText   RGBA // 主按钮与强调徽标上的自适应前景色（按 APCA 感知对比度选纯白或深色）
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
	Background    RGBA
	Foreground    RGBA
	Cursor        RGBA
	CursorText    RGBA
	Selection     RGBA
	SelectionText RGBA
	Palette       [16]RGBA
}

// ResolvedEditorSyntax 是代码编辑器、Diff 与 Markdown 代码块随主题联动的语法色表。
type ResolvedEditorSyntax struct {
	Keyword  RGBA
	Type     RGBA
	Function RGBA
	Constant RGBA
	String   RGBA
	Comment  RGBA
	Tag      RGBA
	Added    RGBA
	Deleted  RGBA
	Modified RGBA
}

// DefaultResolvedTheme 返回 Posse 内置基线主题（与 internal/app/style.go 和 internal/term/colors.go 一致）。
func DefaultResolvedTheme(dark bool) ResolvedTheme {
	if dark {
		return ResolvedTheme{
			ID:      "builtin-dark",
			Family:  "posse-warm",
			Name:    "Posse Default",
			Desc:    "Warm charcoal with terracotta accent",
			Dark:    true,
			Builtin: true,
			UI: ResolvedUIColors{
				Background:   mustRGBA("#20201E"),
				Surface:      mustRGBA("#2A2A27"),
				SurfaceHover: mustRGBA("#31312E"),
				SurfacePress: mustRGBA("#383835"),
				Border:       mustRGBA("#3A3936"),
				Text:         mustRGBA("#ECEBE8"),
				TextMuted:    mustRGBA("#B4B2AC"),
				Accent:       mustRGBA("#D97757"),
				AccentHover:  mustRGBA("#E38C70"),
				AccentPress:  mustRGBA("#C4643F"),
				AccentText:   mustRGBA("#FFFFFF"),
				Danger:       mustRGBA("#E5534B"),
				Selection:    RGBA{217, 119, 87, 89},
				Focus:        RGBA{217, 119, 87, 153},
			},
			Palette: ResolvedPaletteColors{
				Honey:        mustRGBA("#F2AA2E"),
				Sage:         mustRGBA("#8DBB92"),
				Side:         mustRGBA("#1C1C1B"),
				Canvas:       mustRGBA("#171716"),
				Card:         mustRGBA("#20201E"),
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
				SearchText: mustRGBA("#20201E"),
			},
			Terminal: ResolvedTerminalColors{
				Background: mustRGBA("#20201E"),
				Foreground: mustRGBA("#ECEBE8"),
				Cursor:     mustRGBA("#D97757"),
				CursorText: mustRGBA("#20201E"),
				Selection:  RGBA{217, 119, 87, 89},
				Palette: [16]RGBA{
					mustRGBA("#000000"), mustRGBA("#CD3131"), mustRGBA("#0DBC79"), mustRGBA("#E5E510"),
					mustRGBA("#2472C8"), mustRGBA("#BC3FBC"), mustRGBA("#11A8CD"), mustRGBA("#E5E5E5"),
					mustRGBA("#666666"), mustRGBA("#F14C4C"), mustRGBA("#23D18B"), mustRGBA("#F5F543"),
					mustRGBA("#3B8EEA"), mustRGBA("#D670D6"), mustRGBA("#29B8DB"), mustRGBA("#FFFFFF"),
				},
			},
			Editor: ResolvedEditorSyntax{
				Keyword:  mustRGBA("#FF7B72"),
				Type:     mustRGBA("#FFA657"),
				Function: mustRGBA("#D2A8FF"),
				Constant: mustRGBA("#79C0FF"),
				String:   mustRGBA("#A5D6FF"),
				Comment:  mustRGBA("#8B949E"),
				Tag:      mustRGBA("#7EE787"),
				Added:    mustRGBA("#5ECC71"),
				Deleted:  mustRGBA("#FF6762"),
				Modified: mustRGBA("#69B1FF"),
			},
		}
	}
	return ResolvedTheme{
		ID:      "builtin-light",
		Family:  "posse-warm",
		Name:    "Posse Default",
		Desc:    "Warm ivory with terracotta accent",
		Dark:    false,
		Builtin: true,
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
			AccentText:   mustRGBA("#FFFFFF"),
			Danger:       mustRGBA("#CF222E"),
			Selection:    RGBA{193, 95, 60, 56},
			Focus:        RGBA{193, 95, 60, 128},
		},
		Palette: ResolvedPaletteColors{
			Honey:        mustRGBA("#B5700E"),
			Sage:         mustRGBA("#3E8A4C"),
			Side:         mustRGBA("#F8F7F5"),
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
			Cursor:     mustRGBA("#C15F3C"),
			CursorText: mustRGBA("#FFFFFF"),
			Selection:  RGBA{193, 95, 60, 56},
			Palette: [16]RGBA{
				mustRGBA("#000000"), mustRGBA("#CD3131"), mustRGBA("#00BC00"), mustRGBA("#949800"),
				mustRGBA("#0451A5"), mustRGBA("#BC05BC"), mustRGBA("#0598BC"), mustRGBA("#555555"),
				mustRGBA("#666666"), mustRGBA("#CD3131"), mustRGBA("#14CE14"), mustRGBA("#B5BA00"),
				mustRGBA("#0451A5"), mustRGBA("#BC05BC"), mustRGBA("#0598BC"), mustRGBA("#A5A5A5"),
			},
		},
		Editor: ResolvedEditorSyntax{
			Keyword:  mustRGBA("#CF222E"),
			Type:     mustRGBA("#953800"),
			Function: mustRGBA("#8250DF"),
			Constant: mustRGBA("#0550AE"),
			String:   mustRGBA("#0A3069"),
			Comment:  mustRGBA("#6E7781"),
			Tag:      mustRGBA("#116329"),
			Added:    mustRGBA("#0DBE4E"),
			Deleted:  mustRGBA("#FF2E3F"),
			Modified: mustRGBA("#009FFF"),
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
	Family     string `json:"family,omitempty"`
	Name       string `json:"name"`
	NameZh     string `json:"nameZh,omitempty"`
	Desc       string `json:"desc,omitempty"`
	DescZh     string `json:"descZh,omitempty"`
	Appearance string `json:"appearance"`
	AlwaysDark bool   `json:"alwaysDark,omitempty"`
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
		Background    string   `json:"background"`
		Foreground    string   `json:"foreground"`
		Cursor        string   `json:"cursor"`
		CursorText    string   `json:"cursorText"`
		Selection     string   `json:"selection"`
		SelectionText string   `json:"selectionText"`
		Palette       []string `json:"palette"`
	} `json:"terminal"`
	Editor struct {
		Keyword  string `json:"keyword"`
		Type     string `json:"type"`
		Function string `json:"function"`
		Constant string `json:"constant"`
		String   string `json:"string"`
		Comment  string `json:"comment"`
		Tag      string `json:"tag"`
		Added    string `json:"added"`
		Deleted  string `json:"deleted"`
		Modified string `json:"modified"`
	} `json:"editor"`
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
	case "ghostty":
		raw, rerr := readBoundedFile(full, maxThemeFileBytes)
		if rerr != nil {
			return ResolvedTheme{}, nil, rerr
		}
		res, warns, err = ParseGhosttyTheme(raw, tc.ID, tc.Name)
	case "iterm2":
		raw, rerr := readBoundedFile(full, maxThemeFileBytes)
		if rerr != nil {
			return ResolvedTheme{}, nil, rerr
		}
		res, warns, err = ParseITermTheme(raw, tc.ID, tc.Name)
	default:
		return ResolvedTheme{}, nil, fmt.Errorf("unsupported theme format %q", format)
	}
	if err != nil {
		return ResolvedTheme{}, warns, err
	}
	res.ID = tc.ID
	res.Builtin = false
	if res.Family == "" {
		res.Family = inferThemeFamily(tc.ID)
	}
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
	raw, err := readBoundedFile(path, maxThemeFileBytes)
	if err != nil {
		return ResolvedTheme{}, nil, err
	}
	var f posseThemeFile
	if err := json.Unmarshal(stripJSONC(stripUTF8BOM(raw)), &f); err != nil {
		return ResolvedTheme{}, nil, fmt.Errorf("parse theme json: %w", err)
	}
	res := DefaultResolvedTheme(dark)
	res.ID = strings.TrimSpace(f.ID)
	res.Family = strings.TrimSpace(f.Family)
	res.Name = strings.TrimSpace(f.Name)
	res.NameZh = strings.TrimSpace(f.NameZh)
	res.Desc = f.Desc
	res.DescZh = f.DescZh
	res.AlwaysDark = f.AlwaysDark
	res.Terminal.Cursor = RGBA{}
	res.Terminal.CursorText = RGBA{}
	res.Terminal.Selection = RGBA{}
	res.Terminal.SelectionText = RGBA{}
	res.Editor = ResolvedEditorSyntax{}
	var warns []string
	applied := 0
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
		applied++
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
		applied++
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
	if strings.TrimSpace(f.Palette.Band) == "" && strings.TrimSpace(f.Palette.Side) != "" {
		res.Palette.Band = res.Palette.Side
	}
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
	applyOpaque("terminal.cursor", f.Terminal.Cursor, &res.Terminal.Cursor, res.Terminal.Background)
	applyOpaque("terminal.cursorText", f.Terminal.CursorText, &res.Terminal.CursorText, res.Terminal.Background)
	applyColor("terminal.selection", f.Terminal.Selection, &res.Terminal.Selection)
	applyOpaque("terminal.selectionText", f.Terminal.SelectionText, &res.Terminal.SelectionText, res.Terminal.Background)
	for i := 0; i < len(f.Terminal.Palette) && i < 16; i++ {
		applyOpaque(fmt.Sprintf("terminal.palette[%d]", i), f.Terminal.Palette[i], &res.Terminal.Palette[i], res.Terminal.Background)
	}
	applyOpaque("editor.keyword", f.Editor.Keyword, &res.Editor.Keyword, bg)
	applyOpaque("editor.type", f.Editor.Type, &res.Editor.Type, bg)
	applyOpaque("editor.function", f.Editor.Function, &res.Editor.Function, bg)
	applyOpaque("editor.constant", f.Editor.Constant, &res.Editor.Constant, bg)
	applyOpaque("editor.string", f.Editor.String, &res.Editor.String, bg)
	applyOpaque("editor.comment", f.Editor.Comment, &res.Editor.Comment, bg)
	applyOpaque("editor.tag", f.Editor.Tag, &res.Editor.Tag, bg)
	applyOpaque("editor.added", f.Editor.Added, &res.Editor.Added, bg)
	applyOpaque("editor.deleted", f.Editor.Deleted, &res.Editor.Deleted, bg)
	applyOpaque("editor.modified", f.Editor.Modified, &res.Editor.Modified, bg)
	if applied == 0 {
		return ResolvedTheme{}, warns, fmt.Errorf("posse theme json contains no color definitions")
	}
	return res, warns, nil
}

func loadVSCodeTheme(pluginDir, path string, dark bool) (ResolvedTheme, []string, error) {
	colors, warns, err := readVSCodeColors(pluginDir, path, 0)
	if err != nil {
		return ResolvedTheme{}, warns, err
	}
	res := DefaultResolvedTheme(dark)
	res.Family = ""
	res.Terminal.Cursor = RGBA{}
	res.Terminal.CursorText = RGBA{}
	res.Terminal.Selection = RGBA{}
	res.Terminal.SelectionText = RGBA{}
	res.Editor = ResolvedEditorSyntax{}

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
	if c, ok := pick("titleBar.activeBackground", "sideBar.background", "statusBar.background"); ok {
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

	// 终端前景/背景、光标、选区与 ANSI 16 色映射
	if c, ok := pick("terminal.background"); ok {
		res.Terminal.Background = c.Over(bg)
	}
	if c, ok := pick("terminal.foreground"); ok {
		res.Terminal.Foreground = c.Over(res.Terminal.Background)
	}
	if c, ok := pick("terminalCursor.foreground", "editorCursor.foreground"); ok {
		res.Terminal.Cursor = c.Over(res.Terminal.Background)
	}
	if c, ok := pick("terminalCursor.background"); ok {
		res.Terminal.CursorText = c.Over(res.Terminal.Background)
	}
	if c, ok := pick("terminal.selectionBackground", "editor.selectionBackground"); ok {
		res.Terminal.Selection = c
	}
	if c, ok := pick("terminal.selectionForeground", "editor.selectionForeground"); ok {
		res.Terminal.SelectionText = c.Over(res.Terminal.Background)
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
	raw, err := readBoundedFile(path, maxThemeFileBytes)
	if err != nil {
		return nil, nil, err
	}
	var tf vsCodeThemeFile
	if err := json.Unmarshal(stripJSONC(stripUTF8BOM(raw)), &tf); err != nil {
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

// finalizeTheme 执行不透明底色保底、卡片/画布最小明度差保底、光标/编辑器语法色派生与搜索高亮对比度保底。
func finalizeTheme(t *ResolvedTheme) {
	// 卡片不画边框，完全靠 card 与 canvas 明度差区分；差值 < 0.02 时微调 canvas。
	if math.Abs(relLuminance(t.Palette.Card)-relLuminance(t.Palette.Canvas)) < 0.02 {
		if t.Dark {
			t.Palette.Canvas = shiftLightness(t.Palette.Card, true, -0.03)
		} else {
			t.Palette.Canvas = shiftLightness(t.Palette.Card, false, -0.04)
		}
	}
	// 光标与选区回退
	if t.Terminal.Cursor.A == 0 {
		t.Terminal.Cursor = t.UI.Accent
	}
	if t.Terminal.CursorText.A == 0 {
		t.Terminal.CursorText = t.Terminal.Background
	}
	if t.Terminal.Selection.A == 0 {
		t.Terminal.Selection = t.UI.Selection
	}
	// 编辑器语法高亮缺省从终端 ANSI 16 色与语义色自动推导，确保切换任意主题后编辑器和 Markdown 代码块都风格一致。
	fillColor := func(dst *RGBA, fallback RGBA) {
		if dst.A == 0 {
			*dst = fallback
		}
	}
	fillColor(&t.Editor.Keyword, t.Terminal.Palette[1])
	fillColor(&t.Editor.Type, t.Terminal.Palette[3])
	fillColor(&t.Editor.Function, t.Terminal.Palette[5])
	fillColor(&t.Editor.Constant, t.Terminal.Palette[4])
	fillColor(&t.Editor.String, t.Terminal.Palette[2])
	fillColor(&t.Editor.Comment, t.UI.TextMuted)
	fillColor(&t.Editor.Tag, t.Terminal.Palette[6])
	fillColor(&t.Editor.Added, t.Palette.Sage)
	fillColor(&t.Editor.Deleted, t.UI.Danger)
	fillColor(&t.Editor.Modified, t.Palette.Data[1])

	// 主按钮与强调徽标上的前景色按 APCA 感知对比度选纯白或深色：
	// 相比 WCAG 2.1，APCA 在暖橙、钴蓝、海青等中亮高饱和强调色上更贴近人眼直觉，
	// 仅在薄荷绿、琥珀黄等高亮荧光色上切换为深色字。
	t.UI.AccentText = pickAccentText(t.UI.Accent)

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

// inferThemeFamily 根据主题 ID 推导所属家族（去掉常见 -light/-dark/-latte/-mocha 后缀）。
func inferThemeFamily(id string) string {
	low := strings.ToLower(strings.TrimSpace(id))
	for _, suf := range []string{"-light", "-dark", "-latte", "-mocha"} {
		if strings.HasSuffix(low, suf) && len(low) > len(suf) {
			return low[:len(low)-len(suf)]
		}
	}
	return low
}

// mixRGBA 线性混合两色并压成不透明色，供主题自动推导底色与辅助层。
func mixRGBA(a, b RGBA, ratio float64) RGBA {
	if ratio <= 0 {
		return RGBA{a.R, a.G, a.B, 255}
	}
	if ratio >= 1 {
		return RGBA{b.R, b.G, b.B, 255}
	}
	inv := 1.0 - ratio
	return RGBA{
		R: clampByte(float64(a.R)*inv + float64(b.R)*ratio),
		G: clampByte(float64(a.G)*inv + float64(b.G)*ratio),
		B: clampByte(float64(a.B)*inv + float64(b.B)*ratio),
		A: 255,
	}
}

// IsDarkColor 按 ITU-R BT.601 感知亮度判断底色是否为深色（与 term.Colors.Dark 算法一致）。
func IsDarkColor(c RGBA) bool {
	return 299*int(c.R)+587*int(c.G)+114*int(c.B) < 128*1000
}

// TerminalPaletteInput 是参考 Rex ThemeDerivation 的最小终端色板输入，供内置主题和 Ghostty/iTerm2 导入器共用。
type TerminalPaletteInput struct {
	ID         string
	Family     string
	Name       string
	NameZh     string
	Desc       string
	DescZh     string
	Appearance string // 可选显式明暗（"light" / "dark"），空时按 Background 感知亮度自动判定
	AlwaysDark bool
	Builtin    bool
	Background RGBA
	Foreground RGBA
	Cursor     RGBA
	CursorText RGBA
	Selection  RGBA
	SelText    RGBA
	Accent     RGBA
	Band       RGBA // 可选覆盖顶栏/侧栏色
	Canvas     RGBA // 可选覆盖画布色
	Raised     RGBA // 可选覆盖浮层色
	Code       RGBA // 可选覆盖代码块色
	Palette    [16]RGBA
}

// DeriveThemeFromTerminalColors 从终端核心色自动推导完整的 UI、Palette 与 Editor 主题，并执行对比度与明度差守护。
func DeriveThemeFromTerminalColors(in TerminalPaletteInput) ResolvedTheme {
	bg := RGBA{in.Background.R, in.Background.G, in.Background.B, 255}
	fg := in.Foreground.Over(bg)
	dark := IsDarkColor(bg)
	switch strings.ToLower(strings.TrimSpace(in.Appearance)) {
	case "dark":
		dark = true
	case "light":
		dark = false
	}

	res := DefaultResolvedTheme(dark)
	res.ID = in.ID
	res.Family = in.Family
	if res.Family == "" {
		res.Family = inferThemeFamily(in.ID)
	}
	res.Name = in.Name
	res.NameZh = in.NameZh
	res.Desc = in.Desc
	res.DescZh = in.DescZh
	res.Dark = dark
	res.AlwaysDark = in.AlwaysDark
	res.Builtin = in.Builtin

	accent := in.Accent
	if accent.A == 0 {
		if in.Cursor.A > 0 && contrastRatio(in.Cursor.Over(bg), bg) >= 2.6 {
			accent = in.Cursor.Over(bg)
		} else if in.Palette[4].A > 0 {
			accent = in.Palette[4].Over(bg)
		} else {
			accent = res.UI.Accent
		}
	} else {
		accent = accent.Over(bg)
	}

	var surface, band, canvas, raised, code, border, muted, faint RGBA
	if dark {
		surface = mixRGBA(bg, fg, 0.08)
		band = mixRGBA(bg, RGBA{0, 0, 0, 255}, 0.14)
		canvas = mixRGBA(bg, RGBA{0, 0, 0, 255}, 0.24)
		raised = mixRGBA(bg, fg, 0.10)
		code = mixRGBA(bg, RGBA{0, 0, 0, 255}, 0.28)
		border = mixRGBA(bg, fg, 0.16)
		muted = mixRGBA(fg, bg, 0.30)
		faint = mixRGBA(fg, bg, 0.52)
	} else {
		surface = mixRGBA(bg, fg, 0.05)
		band = mixRGBA(bg, fg, 0.035)
		canvas = mixRGBA(bg, fg, 0.055)
		raised = mixRGBA(bg, RGBA{255, 255, 255, 255}, 0.65)
		code = mixRGBA(bg, fg, 0.045)
		border = mixRGBA(bg, fg, 0.14)
		muted = mixRGBA(fg, bg, 0.34)
		faint = mixRGBA(fg, bg, 0.55)
	}
	if in.Band.A > 0 {
		band = in.Band.Over(bg)
	}
	if in.Canvas.A > 0 {
		canvas = in.Canvas.Over(bg)
	}
	if in.Raised.A > 0 {
		raised = in.Raised.Over(bg)
	}
	if in.Code.A > 0 {
		code = in.Code.Over(bg)
	}

	res.UI.Background = bg
	res.UI.Surface = surface
	res.UI.SurfaceHover = shiftLightness(surface, dark, 0.04)
	res.UI.SurfacePress = shiftLightness(surface, dark, 0.08)
	res.UI.Border = border
	res.UI.Text = fg
	res.UI.TextMuted = muted
	res.UI.Accent = accent
	res.UI.AccentHover = shiftLightness(accent, dark, 0.06)
	res.UI.AccentPress = shiftLightness(accent, dark, -0.07)
	if dark {
		res.UI.Selection = accent.WithAlpha(0.35)
		res.UI.Focus = accent.WithAlpha(0.60)
	} else {
		res.UI.Selection = accent.WithAlpha(0.22)
		res.UI.Focus = accent.WithAlpha(0.50)
	}

	for i := range 16 {
		if in.Palette[i].A > 0 {
			res.Terminal.Palette[i] = in.Palette[i].Over(bg)
		}
	}
	res.Terminal.Background = bg
	res.Terminal.Foreground = fg
	res.Terminal.Cursor = in.Cursor
	res.Terminal.CursorText = in.CursorText
	res.Terminal.Selection = in.Selection
	res.Terminal.SelectionText = in.SelText

	res.UI.Danger = res.Terminal.Palette[1]
	res.Palette.Honey = res.Terminal.Palette[3]
	res.Palette.Sage = res.Terminal.Palette[2]
	res.Palette.GitUntracked = res.Terminal.Palette[1]
	res.Palette.Side = band
	res.Palette.Canvas = canvas
	res.Palette.Card = bg
	res.Palette.Band = band
	res.Palette.Raised = raised
	res.Palette.Code = code
	res.Palette.Faint = faint
	if dark {
		res.Palette.Line = RGBA{fg.R, fg.G, fg.B, 24}
		res.Palette.Wash = RGBA{fg.R, fg.G, fg.B, 14}
		res.Palette.Fill = RGBA{fg.R, fg.G, fg.B, 24}
		res.Palette.FillHi = RGBA{fg.R, fg.G, fg.B, 38}
	} else {
		res.Palette.Line = RGBA{fg.R, fg.G, fg.B, 22}
		res.Palette.Wash = RGBA{fg.R, fg.G, fg.B, 11}
		res.Palette.Fill = RGBA{fg.R, fg.G, fg.B, 16}
		res.Palette.FillHi = RGBA{fg.R, fg.G, fg.B, 28}
	}
	res.Palette.Data = [6]RGBA{
		accent,
		res.Terminal.Palette[4],
		res.Terminal.Palette[2],
		res.Terminal.Palette[5],
		res.Terminal.Palette[3],
		res.Terminal.Palette[6],
	}
	res.Editor = ResolvedEditorSyntax{}
	finalizeTheme(&res)
	return res
}

// FormatHex 将 RGBA 序列化为 #RRGGBB 或带透明度的 #RRGGBBAA。
func FormatHex(c RGBA) string {
	if c.A == 255 {
		return fmt.Sprintf("#%02X%02X%02X", c.R, c.G, c.B)
	}
	return fmt.Sprintf("#%02X%02X%02X%02X", c.R, c.G, c.B, c.A)
}

// ApplyAccentOverride 将用户自定义的强调色（十六进制）叠加到主题快照上，
// 拒绝全透明色，自动保证强调色对底色具备可读对比度，并同步重算悬停/按下、选区/聚焦、
// 主按钮自适应前景色 AccentText 以及终端光标/光标前景色 CursorText。
func ApplyAccentOverride(t *ResolvedTheme, accentHex string) bool {
	if t == nil {
		return false
	}
	s := strings.TrimSpace(accentHex)
	if s == "" {
		return false
	}
	c, err := ParseColor(s)
	if err != nil || c.A == 0 {
		return false
	}
	// 忽略透明度取纯色，避免半透明强调色合成到底色上退化消失。
	ac := RGBA{c.R, c.G, c.B, 255}
	// 确保强调色作为链接、图标和光标时相对底色具备至少 3.5:1 可读对比度。
	for step := 0; step < 8 && contrastRatio(ac, t.UI.Background) < 3.5; step++ {
		if t.Dark {
			ac = shiftLightness(ac, true, 0.05)
		} else {
			ac = shiftLightness(ac, false, 0.06)
		}
	}
	t.UI.Accent = ac
	t.UI.AccentHover = shiftLightness(ac, t.Dark, 0.06)
	t.UI.AccentPress = shiftLightness(ac, t.Dark, -0.07)
	if t.Dark {
		t.UI.Selection = ac.WithAlpha(0.35)
		t.UI.Focus = ac.WithAlpha(0.60)
	} else {
		t.UI.Selection = ac.WithAlpha(0.22)
		t.UI.Focus = ac.WithAlpha(0.50)
	}
	t.Palette.Data[0] = ac
	t.Terminal.Cursor = ac
	t.Terminal.Selection = t.UI.Selection
	finalizeTheme(t)
	t.Terminal.CursorText = t.UI.AccentText
	return true
}

// MarshalPosseThemeJSON 将规范化后的 ResolvedTheme 导出为标准 Posse 原生主题 JSON，
// 供导入器持久化落盘及自定义主题导出共用。
func MarshalPosseThemeJSON(t ResolvedTheme) ([]byte, error) {
	var f posseThemeFile
	f.ID = t.ID
	f.Family = t.Family
	f.Name = t.Name
	f.NameZh = t.NameZh
	f.Desc = t.Desc
	f.DescZh = t.DescZh
	if t.Dark {
		f.Appearance = "dark"
	} else {
		f.Appearance = "light"
	}
	f.AlwaysDark = t.AlwaysDark

	f.UI.Background = FormatHex(t.UI.Background)
	f.UI.Surface = FormatHex(t.UI.Surface)
	f.UI.SurfaceHover = FormatHex(t.UI.SurfaceHover)
	f.UI.SurfacePress = FormatHex(t.UI.SurfacePress)
	f.UI.Border = FormatHex(t.UI.Border)
	f.UI.Text = FormatHex(t.UI.Text)
	f.UI.TextMuted = FormatHex(t.UI.TextMuted)
	f.UI.Accent = FormatHex(t.UI.Accent)
	f.UI.AccentHover = FormatHex(t.UI.AccentHover)
	f.UI.AccentPress = FormatHex(t.UI.AccentPress)
	f.UI.Danger = FormatHex(t.UI.Danger)
	f.UI.Selection = FormatHex(t.UI.Selection)
	f.UI.Focus = FormatHex(t.UI.Focus)

	f.Palette.Honey = FormatHex(t.Palette.Honey)
	f.Palette.Sage = FormatHex(t.Palette.Sage)
	f.Palette.Side = FormatHex(t.Palette.Side)
	f.Palette.Canvas = FormatHex(t.Palette.Canvas)
	f.Palette.Card = FormatHex(t.Palette.Card)
	f.Palette.Band = FormatHex(t.Palette.Band)
	f.Palette.Raised = FormatHex(t.Palette.Raised)
	f.Palette.Code = FormatHex(t.Palette.Code)
	f.Palette.Line = FormatHex(t.Palette.Line)
	f.Palette.Faint = FormatHex(t.Palette.Faint)
	f.Palette.GitUntracked = FormatHex(t.Palette.GitUntracked)
	f.Palette.Data = make([]string, len(t.Palette.Data))
	for i, c := range t.Palette.Data {
		f.Palette.Data[i] = FormatHex(c)
	}

	f.Terminal.Background = FormatHex(t.Terminal.Background)
	f.Terminal.Foreground = FormatHex(t.Terminal.Foreground)
	f.Terminal.Cursor = FormatHex(t.Terminal.Cursor)
	f.Terminal.CursorText = FormatHex(t.Terminal.CursorText)
	f.Terminal.Selection = FormatHex(t.Terminal.Selection)
	if t.Terminal.SelectionText.A > 0 {
		f.Terminal.SelectionText = FormatHex(t.Terminal.SelectionText)
	}
	f.Terminal.Palette = make([]string, len(t.Terminal.Palette))
	for i, c := range t.Terminal.Palette {
		f.Terminal.Palette[i] = FormatHex(c)
	}

	f.Editor.Keyword = FormatHex(t.Editor.Keyword)
	f.Editor.Type = FormatHex(t.Editor.Type)
	f.Editor.Function = FormatHex(t.Editor.Function)
	f.Editor.Constant = FormatHex(t.Editor.Constant)
	f.Editor.String = FormatHex(t.Editor.String)
	f.Editor.Comment = FormatHex(t.Editor.Comment)
	f.Editor.Tag = FormatHex(t.Editor.Tag)
	f.Editor.Added = FormatHex(t.Editor.Added)
	f.Editor.Deleted = FormatHex(t.Editor.Deleted)
	f.Editor.Modified = FormatHex(t.Editor.Modified)

	return json.MarshalIndent(f, "", "  ")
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

// apcaContrast 按 APCA（W3 0.0.98G-4g）计算文本与背景的感知对比度绝对值 |Lc|（0..108）。
func apcaContrast(text, bg RGBA) float64 {
	y := func(c RGBA) float64 {
		v := 0.2126729*math.Pow(float64(c.R)/255.0, 2.4) +
			0.7151522*math.Pow(float64(c.G)/255.0, 2.4) +
			0.0721750*math.Pow(float64(c.B)/255.0, 2.4)
		if v < 0.022 {
			v += math.Pow(0.022-v, 1.414)
		}
		return v
	}
	yt, yb := y(text), y(bg)
	if math.Abs(yb-yt) < 0.0005 {
		return 0
	}
	if yb > yt {
		sapc := (math.Pow(yb, 0.56) - math.Pow(yt, 0.57)) * 1.14
		if sapc < 0.1 {
			return 0
		}
		return (sapc - 0.027) * 100
	}
	sapc := (math.Pow(yb, 0.65) - math.Pow(yt, 0.62)) * 1.14
	if sapc > -0.1 {
		return 0
	}
	return -(sapc + 0.027) * 100
}

func pickAccentText(accent RGBA) RGBA {
	ink := RGBA{20, 20, 19, 255}
	white := RGBA{255, 255, 255, 255}
	if apcaContrast(white, accent) >= apcaContrast(ink, accent) {
		return white
	}
	return ink
}
