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

	// 4. Claude（复刻 Mayoi Claude：象牙白与暖近黑，配 Claude 橙与蓝紫选区）
	claudeLight := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "claude-light", Family: "claude", Name: "Claude",
		Desc:       "Ivory and near-black, with Claude's orange",
		Builtin:    true,
		Background: mustRGBA("#FDFCFA"), Foreground: mustRGBA("#1A1918"),
		Cursor: mustRGBA("#C4613F"), CursorText: mustRGBA("#FDFCFA"),
		Selection: RGBA{87, 105, 247, 41},
		Accent:    mustRGBA("#C4613F"),
		Band:      mustRGBA("#F5F4F1"), Canvas: mustRGBA("#EEEDE9"), Raised: mustRGBA("#FFFFFF"), Code: mustRGBA("#F5F4F1"),
		Palette: pal([16]string{
			"#1A1918", "#AB2B3F", "#2C7A39", "#966C1E", "#3A63C8", "#C8207C", "#0F6E6E", "#86847E",
			"#66645F", "#C8374F", "#3C9A4C", "#B08428", "#5769F7", "#E0409A", "#1F8A8A", "#4A4843",
		}),
	})
	claudeLight.UI.Surface = mustRGBA("#F4F3EF")
	claudeLight.UI.SurfaceHover = mustRGBA("#EBE9E4")
	claudeLight.UI.SurfacePress = mustRGBA("#E2E0DA")
	claudeLight.UI.Border = mustRGBA("#DCDAD4")
	claudeLight.UI.TextMuted = mustRGBA("#66645F")
	claudeLight.UI.Selection = RGBA{87, 105, 247, 41}
	claudeLight.UI.Focus = RGBA{196, 97, 63, 128}
	claudeLight.UI.Danger = mustRGBA("#AB2B3F")
	claudeLight.Palette.Honey = mustRGBA("#966C1E")
	claudeLight.Palette.Sage = mustRGBA("#2C7A39")
	claudeLight.Palette.Faint = mustRGBA("#8A8882")
	claudeLight.Palette.GitUntracked = mustRGBA("#C8374F")
	claudeLight.Palette.Data = [6]RGBA{
		mustRGBA("#C4613F"), mustRGBA("#5769F7"), mustRGBA("#2C7A39"),
		mustRGBA("#C8207C"), mustRGBA("#966C1E"), mustRGBA("#0F6E6E"),
	}
	claudeLight.Editor = ResolvedEditorSyntax{
		Keyword:  mustRGBA("#4C5EE0"),
		Type:     mustRGBA("#0F6E6E"),
		Function: mustRGBA("#B0532F"),
		Constant: mustRGBA("#966C1E"),
		String:   mustRGBA("#2C7A39"),
		Comment:  mustRGBA("#87857F"),
		Tag:      mustRGBA("#C8207C"),
		Added:    mustRGBA("#2C7A39"),
		Deleted:  mustRGBA("#C8374F"),
		Modified: mustRGBA("#5769F7"),
	}
	finalizeTheme(&claudeLight)

	claudeDark := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "claude-dark", Family: "claude", Name: "Claude",
		Desc:       "Ivory and near-black, with Claude's orange",
		Builtin:    true,
		Background: mustRGBA("#1A1917"), Foreground: mustRGBA("#ECEBE6"),
		Cursor: mustRGBA("#D77757"), CursorText: mustRGBA("#1A1917"),
		Selection: RGBA{177, 185, 249, 61},
		Accent:    mustRGBA("#D77757"),
		Band:      mustRGBA("#141312"), Canvas: mustRGBA("#11100F"), Raised: mustRGBA("#201F1D"), Code: mustRGBA("#171615"),
		Palette: pal([16]string{
			"#34322F", "#FF6B80", "#4EBA65", "#F2C14E", "#6A9FE0", "#FD5DB1", "#5FB3A6", "#C9C8C3",
			"#62605B", "#FF8A9B", "#6FD685", "#FFD451", "#8DB8F0", "#FF85C6", "#7FCFC2", "#FFFFFF",
		}),
	})
	claudeDark.UI.Surface = mustRGBA("#201F1D")
	claudeDark.UI.SurfaceHover = mustRGBA("#272523")
	claudeDark.UI.SurfacePress = mustRGBA("#2E2C29")
	claudeDark.UI.Border = mustRGBA("#34322F")
	claudeDark.UI.TextMuted = mustRGBA("#9A9893")
	claudeDark.UI.AccentHover = mustRGBA("#DB8568")
	claudeDark.UI.AccentPress = mustRGBA("#B7654A")
	claudeDark.UI.Selection = RGBA{177, 185, 249, 61}
	claudeDark.UI.Focus = RGBA{215, 119, 87, 140}
	claudeDark.UI.Danger = mustRGBA("#FF6B80")
	claudeDark.Palette.Honey = mustRGBA("#F2C14E")
	claudeDark.Palette.Sage = mustRGBA("#4EBA65")
	claudeDark.Palette.Faint = mustRGBA("#6B6964")
	claudeDark.Palette.GitUntracked = mustRGBA("#FF6B80")
	claudeDark.Palette.Line = RGBA{255, 245, 230, 22}
	claudeDark.Palette.Wash = RGBA{255, 245, 230, 13}
	claudeDark.Palette.Fill = RGBA{255, 245, 230, 22}
	claudeDark.Palette.FillHi = RGBA{255, 245, 230, 36}
	claudeDark.Palette.Data = [6]RGBA{
		mustRGBA("#D77757"), mustRGBA("#B1B9F9"), mustRGBA("#4EBA65"),
		mustRGBA("#FD5DB1"), mustRGBA("#F2C14E"), mustRGBA("#5FB3A6"),
	}
	claudeDark.Editor = ResolvedEditorSyntax{
		Keyword:  mustRGBA("#B1B9F9"),
		Type:     mustRGBA("#5FB3A6"),
		Function: mustRGBA("#F0A585"),
		Constant: mustRGBA("#F2C55C"),
		String:   mustRGBA("#8FCF8F"),
		Comment:  mustRGBA("#7A7873"),
		Tag:      mustRGBA("#FD5DB1"),
		Added:    mustRGBA("#4EBA65"),
		Deleted:  mustRGBA("#FF6B80"),
		Modified: mustRGBA("#B1B9F9"),
	}
	finalizeTheme(&claudeDark)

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

	// 6. Grok Bot（复刻 Mayoi Grok Bot：Sand 黑白灰阶与蓝色强调）
	grokBotLight := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "grok-bot-light", Family: "grok-bot", Name: "Grok Bot",
		Desc:       "Grok Bot's Sand: monochrome, with its blue",
		Builtin:    true,
		Background: mustRGBA("#FFFFFF"), Foreground: mustRGBA("#1C1C1C"),
		Cursor: mustRGBA("#0B6DD3"), CursorText: mustRGBA("#FFFFFF"),
		Selection: RGBA{30, 134, 252, 51},
		Accent:    mustRGBA("#0B6DD3"),
		Band:      mustRGBA("#F5F5F5"), Canvas: mustRGBA("#EFEFEF"), Raised: mustRGBA("#FFFFFF"), Code: mustRGBA("#F5F5F5"),
		Palette: pal([16]string{
			// ANSI 15 采用 Sand Light 弱灰 #808080，满足浅底 >= 2.5 对比度要求。
			"#1C1C1C", "#CD2834", "#00854A", "#AA6300", "#0B6DD3", "#C62378", "#008273", "#878787",
			"#656565", "#E72E3B", "#10AB61", "#DA830E", "#1680F3", "#E52F8B", "#10A693", "#808080",
		}),
	})
	grokBotLight.UI.Surface = mustRGBA("#F1F1F1")
	grokBotLight.UI.SurfaceHover = mustRGBA("#E8E8E8")
	grokBotLight.UI.SurfacePress = mustRGBA("#DFDFDF")
	grokBotLight.UI.Border = mustRGBA("#E5E5E5")
	grokBotLight.UI.TextMuted = mustRGBA("#656565")
	grokBotLight.UI.Selection = RGBA{30, 134, 252, 51}
	grokBotLight.UI.Focus = RGBA{22, 128, 243, 128}
	grokBotLight.UI.Danger = mustRGBA("#E72E3B")
	grokBotLight.Palette.Honey = mustRGBA("#DA830E")
	grokBotLight.Palette.Sage = mustRGBA("#10AB61")
	grokBotLight.Palette.Faint = mustRGBA("#808080")
	grokBotLight.Palette.GitUntracked = mustRGBA("#E72E3B")
	grokBotLight.Palette.Data = [6]RGBA{
		mustRGBA("#1680F3"), mustRGBA("#7547D0"), mustRGBA("#00854A"),
		mustRGBA("#C62378"), mustRGBA("#DA830E"), mustRGBA("#008273"),
	}
	grokBotLight.Editor = ResolvedEditorSyntax{
		Keyword:  mustRGBA("#7547D0"),
		Type:     mustRGBA("#008273"),
		Function: mustRGBA("#0B6DD3"),
		Constant: mustRGBA("#C14C00"),
		String:   mustRGBA("#00854A"),
		Comment:  mustRGBA("#878787"),
		Tag:      mustRGBA("#CD2834"),
		Added:    mustRGBA("#00854A"),
		Deleted:  mustRGBA("#CD2834"),
		Modified: mustRGBA("#1680F3"),
	}
	finalizeTheme(&grokBotLight)

	grokBotDark := DeriveThemeFromTerminalColors(TerminalPaletteInput{
		ID: "grok-bot-dark", Family: "grok-bot", Name: "Grok Bot",
		Desc:       "Grok Bot's Sand: monochrome, with its blue",
		Builtin:    true,
		Background: mustRGBA("#161616"), Foreground: mustRGBA("#EDEDED"),
		Cursor: mustRGBA("#4D9BFF"), CursorText: mustRGBA("#161616"),
		Selection: RGBA{24, 132, 252, 77},
		Accent:    mustRGBA("#4D9BFF"),
		Band:      mustRGBA("#0E0E0E"), Canvas: mustRGBA("#0A0A0A"), Raised: mustRGBA("#1F1F1F"), Code: mustRGBA("#121212"),
		Palette: pal([16]string{
			"#2A2825", "#D7766C", "#91C17A", "#CFB47C", "#93ADFF", "#BC97FF", "#29C6BE", "#D7D1C9",
			"#8D867E", "#FF908B", "#A4CB92", "#E3CB98", "#AEC2FF", "#CDB5FF", "#59D6CF", "#F2EDE5",
		}),
	})
	grokBotDark.UI.Surface = mustRGBA("#1F1F1F")
	grokBotDark.UI.SurfaceHover = mustRGBA("#262626")
	grokBotDark.UI.SurfacePress = mustRGBA("#2E2E2E")
	grokBotDark.UI.Border = mustRGBA("#262626")
	grokBotDark.UI.TextMuted = mustRGBA("#A9A9A9")
	grokBotDark.UI.Selection = RGBA{24, 132, 252, 77}
	grokBotDark.UI.Focus = RGBA{77, 155, 255, 140}
	grokBotDark.UI.Danger = mustRGBA("#FF6463")
	grokBotDark.Palette.Honey = mustRGBA("#E28600")
	grokBotDark.Palette.Sage = mustRGBA("#00BA69")
	grokBotDark.Palette.Faint = mustRGBA("#737373")
	grokBotDark.Palette.GitUntracked = mustRGBA("#FF6463")
	grokBotDark.Palette.Line = RGBA{255, 255, 255, 22}
	grokBotDark.Palette.Wash = RGBA{255, 255, 255, 15}
	grokBotDark.Palette.Fill = RGBA{255, 255, 255, 23}
	grokBotDark.Palette.FillHi = RGBA{255, 255, 255, 36}
	grokBotDark.Palette.Data = [6]RGBA{
		mustRGBA("#4D9BFF"), mustRGBA("#BC97FF"), mustRGBA("#91C17A"),
		mustRGBA("#D7766C"), mustRGBA("#CFB47C"), mustRGBA("#29C6BE"),
	}
	grokBotDark.Editor = ResolvedEditorSyntax{
		Keyword:  mustRGBA("#BC97FF"),
		Type:     mustRGBA("#29C6BE"),
		Function: mustRGBA("#93ADFF"),
		Constant: mustRGBA("#D59556"),
		String:   mustRGBA("#91C17A"),
		Comment:  mustRGBA("#8D867E"),
		Tag:      mustRGBA("#D7766C"),
		Added:    mustRGBA("#9ECE6A"),
		Deleted:  mustRGBA("#F7768E"),
		Modified: mustRGBA("#4D9BFF"),
	}
	finalizeTheme(&grokBotDark)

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
			ID: "claude", Name: "Claude",
			Desc:  "Ivory and near-black, with Claude's orange",
			Light: &claudeLight, Dark: &claudeDark,
		},
		{
			ID: "coastal-linen", Name: "Coastal Linen",
			Desc:  "Warm linen paper and sea teal",
			Light: &linenLight, Dark: &linenDark,
		},
		{
			ID: "grok-bot", Name: "Grok Bot",
			Desc:  "Grok Bot's Sand: monochrome, with its blue",
			Light: &grokBotLight, Dark: &grokBotDark,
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
