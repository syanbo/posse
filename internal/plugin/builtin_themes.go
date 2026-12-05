package plugin

import "sync"

// BuiltinThemeFamily 表示一套内置主题家族：双模家族同时包含浅色与深色变体，
// AlwaysDark 家族仅包含深色主题，在浅色外观下也会保持深色氛围。
type BuiltinThemeFamily struct {
	ID         string
	Name       string
	Desc       string
	AlwaysDark bool
	Light      *ResolvedTheme
	Dark       *ResolvedTheme
}

var (
	builtinOnce     sync.Once
	builtinFamilies []BuiltinThemeFamily
	builtinAll      []ResolvedTheme
	builtinByID     map[string]ResolvedTheme
)

func initBuiltinThemes() {
	pal := func(hexes [16]string) [16]RGBA {
		var out [16]RGBA
		for i, h := range hexes {
			out[i] = mustRGBA(h)
		}
		return out
	}

	// 1. Posse 默认（ID 为空用于 ui.json 默认占位）
	posseLight := DefaultResolvedTheme(false)
	posseLight.ID = ""
	posseDark := DefaultResolvedTheme(true)
	posseDark.ID = ""

	// 2. Merino（参考 Rex：冷静石墨与海蓝）
	merinoLight := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "merino-light", Family: "merino", Name: "Merino",
		Desc:       "Crisp paper and cobalt blue",
		Builtin:    true,
		Background: mustRGBA("#FFFFFF"), Foreground: mustRGBA("#1F2328"),
		Cursor: mustRGBA("#0969DA"), CursorText: mustRGBA("#FFFFFF"),
		Accent: mustRGBA("#0969DA"),
		Band:   mustRGBA("#F6F8FA"), Canvas: mustRGBA("#EFF2F5"), Raised: mustRGBA("#FFFFFF"), Code: mustRGBA("#F6F8FA"),
		Palette: pal([16]string{
			"#24292F", "#CF222E", "#116329", "#9D5C00", "#0969DA", "#8250DF", "#1B7C83", "#6E7781",
			"#57606A", "#A40E26", "#1A7F37", "#C47A00", "#218BFF", "#A475F9", "#3192AA", "#8C959F",
		}),
	})
	merinoDark := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "merino-dark", Family: "merino", Name: "Merino",
		Desc:       "Cool graphite and cobalt blue",
		Builtin:    true,
		Background: mustRGBA("#0D1117"), Foreground: mustRGBA("#E6EDF3"),
		Cursor: mustRGBA("#2F81F7"), CursorText: mustRGBA("#0D1117"),
		Accent: mustRGBA("#2F81F7"),
		Band:   mustRGBA("#0A0D12"), Canvas: mustRGBA("#090C10"), Raised: mustRGBA("#161B22"), Code: mustRGBA("#12171F"),
		Palette: pal([16]string{
			"#484F58", "#FF7B72", "#3FB950", "#D29922", "#58A6FF", "#BC8CFF", "#39C5CF", "#B1BAC4",
			"#6E7681", "#FFA198", "#56D364", "#E3B341", "#79C0FF", "#D2A8FF", "#56D4DD", "#FFFFFF",
		}),
	})

	// 3. Tokyo Night（浅 Day + 深 Night）
	tokyoLight := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "tokyo-night-light", Family: "tokyo-night", Name: "Tokyo Night",
		Desc:       "Soft twilight daylight blue",
		Builtin:    true,
		Background: mustRGBA("#E1E2E7"), Foreground: mustRGBA("#2E3C64"),
		Cursor: mustRGBA("#2E7DE9"), CursorText: mustRGBA("#E1E2E7"),
		Accent: mustRGBA("#2E7DE9"),
		Band:   mustRGBA("#D5D6DB"), Canvas: mustRGBA("#D0D1D7"), Raised: mustRGBA("#EBECF0"), Code: mustRGBA("#D6D7DC"),
		Palette: pal([16]string{
			"#2E3C64", "#D9265C", "#3D6B2A", "#8C5E1A", "#2468C9", "#7E3FD9", "#006989", "#546080",
			"#5C678A", "#E6376B", "#467830", "#9E6B1E", "#2E7DE9", "#9154E8", "#007B9E", "#6C7696",
		}),
	})
	tokyoDark := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "tokyo-night-dark", Family: "tokyo-night", Name: "Tokyo Night",
		Desc:       "Midnight indigo and lavender",
		Builtin:    true,
		Background: mustRGBA("#1A1B26"), Foreground: mustRGBA("#C0CAF5"),
		Cursor: mustRGBA("#7AA2F7"), CursorText: mustRGBA("#1A1B26"),
		Accent: mustRGBA("#7AA2F7"),
		Band:   mustRGBA("#16161E"), Canvas: mustRGBA("#13141C"), Raised: mustRGBA("#24283B"), Code: mustRGBA("#16161E"),
		Palette: pal([16]string{
			"#15161E", "#F7768E", "#9ECE6A", "#E0AF68", "#7AA2F7", "#BB9AF7", "#7DCFFF", "#A9B1D6",
			"#5A638C", "#F7768E", "#9ECE6A", "#E0AF68", "#7AA2F7", "#BB9AF7", "#7DCFFF", "#C0CAF5",
		}),
	})

	// 4. Catppuccin（Latte + Mocha）
	catLight := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "catppuccin-latte", Family: "catppuccin", Name: "Catppuccin",
		Desc:       "Soothing pastel Latte and Mocha",
		Builtin:    true,
		Background: mustRGBA("#EFF1F5"), Foreground: mustRGBA("#4C4F69"),
		Cursor: mustRGBA("#8839EF"), CursorText: mustRGBA("#EFF1F5"),
		Accent: mustRGBA("#8839EF"),
		Band:   mustRGBA("#E6E9EF"), Canvas: mustRGBA("#DCE0E8"), Raised: mustRGBA("#FFFFFF"), Code: mustRGBA("#E6E9EF"),
		Palette: pal([16]string{
			"#4C4F69", "#D20F39", "#40A02B", "#DF8E1D", "#1E66F5", "#EA76CB", "#179299", "#5C5F77",
			"#6C6F85", "#D20F39", "#40A02B", "#DF8E1D", "#1E66F5", "#EA76CB", "#179299", "#7C7F93",
		}),
	})
	catDark := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "catppuccin-mocha", Family: "catppuccin", Name: "Catppuccin",
		Desc:       "Soothing pastel Latte and Mocha",
		Builtin:    true,
		Background: mustRGBA("#1E1E2E"), Foreground: mustRGBA("#CDD6F4"),
		Cursor: mustRGBA("#CBA6F7"), CursorText: mustRGBA("#1E1E2E"),
		Accent: mustRGBA("#CBA6F7"),
		Band:   mustRGBA("#181825"), Canvas: mustRGBA("#11111B"), Raised: mustRGBA("#313244"), Code: mustRGBA("#181825"),
		Palette: pal([16]string{
			"#45475A", "#F38BA8", "#A6E3A1", "#F9E2AF", "#89B4FA", "#F5C2E7", "#94E2D5", "#BAC2DE",
			"#585B70", "#F38BA8", "#A6E3A1", "#F9E2AF", "#89B4FA", "#F5C2E7", "#94E2D5", "#A6ADC8",
		}),
	})

	// 5. Coastal Linen（参考 Rex：暖纸亚麻与玄武岩海青）
	linenLight := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "coastal-linen-light", Family: "coastal-linen", Name: "Coastal Linen",
		Desc:       "Warm linen paper and sea teal",
		Builtin:    true,
		Background: mustRGBA("#FAF6EE"), Foreground: mustRGBA("#3D4652"),
		Cursor: mustRGBA("#2F8FA6"), CursorText: mustRGBA("#FAF6EE"),
		Accent: mustRGBA("#2F8FA6"),
		Band:   mustRGBA("#F2ECE1"), Canvas: mustRGBA("#EAE2D4"), Raised: mustRGBA("#FFFDF8"), Code: mustRGBA("#F1EBDF"),
		Palette: pal([16]string{
			"#3D4652", "#C25547", "#477D3E", "#9A6F18", "#326CA3", "#884E91", "#237D93", "#646D78",
			"#69727D", "#D16658", "#57904D", "#AC8125", "#3A74AD", "#91589A", "#2F8FA6", "#7E8690",
		}),
	})
	linenDark := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "coastal-linen-dark", Family: "coastal-linen", Name: "Coastal Linen",
		Desc:       "Basalt slate and seafoam mint",
		Builtin:    true,
		Background: mustRGBA("#14181A"), Foreground: mustRGBA("#C8D3D3"),
		Cursor: mustRGBA("#7FD8C4"), CursorText: mustRGBA("#14181A"),
		Accent: mustRGBA("#7FD8C4"),
		Band:   mustRGBA("#111517"), Canvas: mustRGBA("#0D1012"), Raised: mustRGBA("#1E2427"), Code: mustRGBA("#101416"),
		Palette: pal([16]string{
			"#1E2427", "#E07A6E", "#74BD74", "#D4B25E", "#6D9CBA", "#A488BD", "#7FD8C4", "#B0BCBC",
			"#5A696B", "#ED8F84", "#89CF89", "#E4C474", "#82B0CC", "#B89ED0", "#95E5D3", "#DDE7E7",
		}),
	})

	// 6. Forest（参考 Mayoi Qoder：森林绿与墨青）
	forestLight := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "forest-light", Family: "forest", Name: "Forest",
		Desc:       "Crisp sage paper and forest green",
		Builtin:    true,
		Background: mustRGBA("#F7FAF8"), Foreground: mustRGBA("#1D2B24"),
		Cursor: mustRGBA("#238656"), CursorText: mustRGBA("#F7FAF8"),
		Accent: mustRGBA("#238656"),
		Band:   mustRGBA("#EDF3EF"), Canvas: mustRGBA("#E4EDE7"), Raised: mustRGBA("#FFFFFF"), Code: mustRGBA("#ECF2EE"),
		Palette: pal([16]string{
			"#1D2B24", "#CC3F4C", "#238656", "#A46B12", "#2C74B3", "#7E57C2", "#1F8A8C", "#5B6F64",
			"#52675C", "#DB525E", "#2D9B65", "#B47918", "#3B86C7", "#916BD4", "#2B9D9F", "#768A7F",
		}),
	})
	forestDark := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "forest-dark", Family: "forest", Name: "Forest",
		Desc:       "Deep pine charcoal and emerald",
		Builtin:    true,
		Background: mustRGBA("#141E18"), Foreground: mustRGBA("#D3E2D8"),
		Cursor: mustRGBA("#49C285"), CursorText: mustRGBA("#141E18"),
		Accent: mustRGBA("#49C285"),
		Band:   mustRGBA("#111914"), Canvas: mustRGBA("#0C120E"), Raised: mustRGBA("#1E2C23"), Code: mustRGBA("#0F1712"),
		Palette: pal([16]string{
			"#1E2C23", "#E56B73", "#49C285", "#E2B459", "#67ACE8", "#B18AE8", "#56C2C2", "#A9BEB0",
			"#587061", "#F2828A", "#63D69C", "#F0C571", "#80BEFA", "#C4A0F5", "#6ED6D6", "#E4EFE8",
		}),
	})

	// 7. Abyssal Trench（参考 Rex：深海青磷，Always Dark）
	abyssalDark := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "abyssal-trench", Family: "abyssal-trench", Name: "Abyssal Trench",
		Desc:       "Deep ocean navy and bioluminescent cyan",
		AlwaysDark: true, Builtin: true,
		Background: mustRGBA("#06101A"), Foreground: mustRGBA("#B8CDD9"),
		Cursor: mustRGBA("#4FE3C1"), CursorText: mustRGBA("#06101A"),
		Accent: mustRGBA("#4FE3C1"),
		Band:   mustRGBA("#07131E"), Canvas: mustRGBA("#040C14"), Raised: mustRGBA("#0E2030"), Code: mustRGBA("#050E17"),
		Palette: pal([16]string{
			"#0E1C29", "#E26A6A", "#52C79A", "#D4B25E", "#4A90C9", "#9179C9", "#3FBDC9", "#9DB4C2",
			"#47606F", "#F18787", "#74DCB2", "#E6CA7F", "#6DABDD", "#AB95DC", "#64D5DF", "#DCEBF3",
		}),
	})

	// 8. Cathode Amber（参考 Rex：复古琥珀荧光终端，Always Dark）
	amberDark := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "cathode-amber", Family: "cathode-amber", Name: "Cathode Amber",
		Desc:       "Warm phosphor amber terminal glow",
		AlwaysDark: true, Builtin: true,
		Background: mustRGBA("#140F08"), Foreground: mustRGBA("#F0C88A"),
		Cursor: mustRGBA("#FFB642"), CursorText: mustRGBA("#140F08"),
		Accent: mustRGBA("#FFB642"),
		Band:   mustRGBA("#181209"), Canvas: mustRGBA("#100C06"), Raised: mustRGBA("#241B0E"), Code: mustRGBA("#0F0B05"),
		Palette: pal([16]string{
			"#241A0E", "#E86452", "#8EC06C", "#F5C451", "#6FA8DC", "#D488B8", "#68BFB0", "#D4B17C",
			"#7A6242", "#F57C6B", "#A6D684", "#FFD56E", "#8AC0F0", "#E4A0CC", "#84D6C8", "#FCE1B3",
		}),
	})

	builtinFamilies = []BuiltinThemeFamily{
		{
			ID: "posse-warm", Name: "Posse Default",
			Desc:  "Warm grey with terracotta accent",
			Light: &posseLight, Dark: &posseDark,
		},
		{
			ID: "merino", Name: "Merino",
			Desc:  "Crisp graphite and cobalt blue",
			Light: &merinoLight, Dark: &merinoDark,
		},
		{
			ID: "tokyo-night", Name: "Tokyo Night",
			Desc:  "Midnight indigo and lavender",
			Light: &tokyoLight, Dark: &tokyoDark,
		},
		{
			ID: "catppuccin", Name: "Catppuccin",
			Desc:  "Soothing pastel Latte and Mocha",
			Light: &catLight, Dark: &catDark,
		},
		{
			ID: "coastal-linen", Name: "Coastal Linen",
			Desc:  "Warm linen paper and sea teal",
			Light: &linenLight, Dark: &linenDark,
		},
		{
			ID: "forest", Name: "Forest",
			Desc:  "Pine charcoal and emerald green",
			Light: &forestLight, Dark: &forestDark,
		},
		{
			ID: "abyssal-trench", Name: "Abyssal Trench",
			Desc:       "Deep ocean navy and cyan glow",
			AlwaysDark: true, Dark: &abyssalDark,
		},
		{
			ID: "cathode-amber", Name: "Cathode Amber",
			Desc:       "Warm phosphor amber terminal",
			AlwaysDark: true, Dark: &amberDark,
		},
	}

	builtinByID = make(map[string]ResolvedTheme, 16)
	for _, f := range builtinFamilies {
		if f.Light != nil && f.Light.ID != "" {
			builtinAll = append(builtinAll, *f.Light)
			builtinByID[f.Light.ID] = *f.Light
		}
		if f.Dark != nil && f.Dark.ID != "" {
			builtinAll = append(builtinAll, *f.Dark)
			builtinByID[f.Dark.ID] = *f.Dark
		}
	}
}

// BuiltinThemeFamilies 返回全部 8 套官方内置主题家族（保持展示顺序）。
func BuiltinThemeFamilies() []BuiltinThemeFamily {
	builtinOnce.Do(initBuiltinThemes)
	out := make([]BuiltinThemeFamily, len(builtinFamilies))
	copy(out, builtinFamilies)
	return out
}

// BuiltinThemes 返回所有非默认 ID 的官方内置主题（浅色与深色平铺）。
func BuiltinThemes() []ResolvedTheme {
	builtinOnce.Do(initBuiltinThemes)
	out := make([]ResolvedTheme, len(builtinAll))
	copy(out, builtinAll)
	return out
}

// BuiltinThemeByID 按主题 ID 查找内置精选主题。
func BuiltinThemeByID(id string) (ResolvedTheme, bool) {
	builtinOnce.Do(initBuiltinThemes)
	t, ok := builtinByID[id]
	return t, ok
}
