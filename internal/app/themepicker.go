package app

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/plugin"
	"posse/locales"
)

const (
	themePickerHostMain     = 1
	themePickerHostSettings = 2
)

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
// themePickerState 是快捷颜色主题实时预览面板的状态（参考 Mayoi themepicker）：
// 预览期间所有临时值隔离在 preview* 字段中，绝不修改 owner.state，防止跨窗或自动保存误落盘；
// Enter 确认时再一次性拷入 owner.state 并写盘，Esc / 点遮罩 / 关设置窗则直接丢弃预览。
type themePickerState struct {
	open             bool
	host             int
	query            string
	lastQuery        string
	sel              int
	moved            bool
	list             ui.ListState
	lastPointerX     float32
	lastPointerY     float32
	hasPointer       bool
	previewTheme     string
	previewLight     string
	previewDark      string
	previewSplit     bool
	baseSplit        bool
	previewingID     string
	userPickedFamily bool
}

func themeFamilyLabel(m locales.Messages, zh bool, f themeFamilyOption) string {
	if f.ID == "posse-warm" {
		return m.SettingsThemeBuiltin()
	}
	if zh && f.NameZh != "" {
		return f.NameZh
	}
	if f.Name != "" {
		return f.Name
	}
	return f.ID
}

func themeFamilyDesc(m locales.Messages, zh bool, f themeFamilyOption) string {
	if f.Builtin {
		switch f.ID {
		case "posse-warm":
			return m.ThemeDescPosseWarm()
		case "merino":
			return m.ThemeDescMerino()
		case "tokyo-night":
			return m.ThemeDescTokyoNight()
		case "claude":
			return m.ThemeDescClaude()
		case "coastal-linen":
			return m.ThemeDescCoastalLinen()
		case "grok-bot":
			return m.ThemeDescGrokBot()
		case "abyssal-trench":
			return m.ThemeDescAbyssalTrench()
		case "cathode-amber":
			return m.ThemeDescCathodeAmber()
		}
	}
	if zh && f.DescZh != "" {
		return f.DescZh
	}
	return f.Desc
}

// familyPreviewColors 直接从 ResolvedTheme 读取色板卡与快捷面板所需色值，零额外主题对象分配。
func familyPreviewColors(f themeFamilyOption, wantDark bool) (bg, fg, accent style.Color, dots []style.Color) {
	var res plugin.ResolvedTheme
	switch {
	case (wantDark || f.AlwaysDark) && f.Dark != nil:
		res = f.Dark.Resolved
	case f.Light != nil:
		res = f.Light.Resolved
	case f.Dark != nil:
		res = f.Dark.Resolved
	default:
		res = plugin.DefaultResolvedTheme(wantDark)
	}
	dots = make([]style.Color, len(res.Palette.Data))
	for i, dc := range res.Palette.Data {
		dots[i] = pluginColor(dc)
	}
	return pluginColor(res.UI.Background), pluginColor(res.UI.Text), pluginColor(res.UI.Accent), dots
}

// openThemePicker 打开快捷颜色主题实时预览面板，并将当前配置拷贝到独立预览字段中。
func (a *app) openThemePicker(host int) {
	owner := a.windowOwner()
	if owner.themeEdit.open {
		owner.closeThemeEditor()
	}
	if !owner.plugins.loaded {
		owner.loadPluginsAndThemes()
	}
	tp := &owner.themePick
	if tp.open {
		if tp.host != host {
			tp.host = host
			owner.invalidateAllWindows()
		}
		return
	}
	tp.open = true
	tp.host = host
	tp.query = ""
	tp.lastQuery = ""
	tp.hasPointer = false
	tp.previewTheme = owner.state.Theme
	tp.previewLight = owner.state.ThemeLight
	tp.previewDark = owner.state.ThemeDark
	tp.previewSplit = owner.state.ThemeSplit
	tp.baseSplit = owner.state.ThemeSplit
	tp.sel = 0
	tp.previewingID = ""
	tp.userPickedFamily = false
	for i, fam := range owner.plugins.families {
		if owner.isThemeFamilySelectedState(fam, owner.state.ThemeLight, owner.state.ThemeDark, owner.state.ThemeSplit) {
			tp.sel = i
			tp.previewingID = fam.ID
			break
		}
	}
	tp.moved = true
	owner.invalidateAllWindows()
}

// commitThemePicker 确认应用当前预览中的主题并写入 ui.json。
func (a *app) commitThemePicker() {
	owner := a.windowOwner()
	tp := &owner.themePick
	if !tp.open {
		return
	}
	owner.state.Theme = tp.previewTheme
	owner.state.ThemeLight = tp.previewLight
	owner.state.ThemeDark = tp.previewDark
	owner.state.ThemeSplit = tp.previewSplit
	tp.open = false
	tp.previewingID = ""
	tp.hasPointer = false
	owner.saveState()
	owner.applyActiveThemes()
	owner.refreshMenu()
	owner.invalidateAllWindows()
}

// cancelThemePicker 放弃预览，直接退出预览态并恢复 owner.state 的主题生效。
func (a *app) cancelThemePicker() {
	owner := a.windowOwner()
	tp := &owner.themePick
	if !tp.open {
		return
	}
	tp.open = false
	tp.previewingID = ""
	tp.hasPointer = false
	owner.applyActiveThemes()
	owner.invalidateAllWindows()
}

func (a *app) filterThemeFamilies(m locales.Messages, zh bool, query string) []themeFamilyOption {
	owner := a.windowOwner()
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return owner.plugins.families
	}
	var out []themeFamilyOption
	for _, fam := range owner.plugins.families {
		hay := strings.ToLower(strings.Join([]string{
			fam.ID, fam.Name, fam.NameZh, themeFamilyLabel(m, zh, fam),
			fam.Desc, fam.DescZh, themeFamilyDesc(m, zh, fam), fam.PluginID,
		}, " "))
		if fam.AlwaysDark {
			hay += " always dark " + strings.ToLower(m.SettingsThemeAlwaysDarkBadge())
		}
		if strings.Contains(hay, q) {
			out = append(out, fam)
		}
	}
	return out
}

func (a *app) previewThemeOption(fam themeFamilyOption) {
	owner := a.windowOwner()
	tp := &owner.themePick
	if !tp.open {
		return
	}
	if tp.previewingID == fam.ID && tp.userPickedFamily {
		return
	}
	tp.previewingID = fam.ID
	tp.userPickedFamily = true
	// 以打开面板时的 baseSplit 为基准，避免方向键滑过 AlwaysDark 后把原本的双模 split 状态不可逆抹掉。
	tp.previewLight, tp.previewDark, tp.previewSplit = themeFamilySlots(fam, owner.state.ThemeLight, owner.state.ThemeDark, tp.baseSplit)
	owner.applyActiveThemes()
}

func (a *app) themePickerDialog(host int) {
	c := ui.Current()
	owner := a.windowOwner()
	tp := &owner.themePick
	if !tp.open || tp.host != host {
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L()
	zh := isChineseLocale()

	open := true
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		col := ui.Column().Style(style.Width(sz(480)), style.Gap(8))
		// TODO(mygo 1.0): PointerPosition is gone: .OnPointerMove(func(x, y float32) { … }), or X and Y of .OnPointer's ui.PointerEvent
		px, py, over := col.PointerPosition()
		pointerMoved := over && tp.hasPointer && (px != tp.lastPointerX || py != tp.lastPointerY)
		if over {
			tp.lastPointerX, tp.lastPointerY, tp.hasPointer = px, py, true
		}
		col.Children(func() {
			// 标题与外观快速切换胶囊（跟随系统 / 浅色 / 深色）
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(m.ThemePickerTitle()).Style(style.FontSize(fsTitle), style.FontWeight(style.Weight(fwBold)), style.TextColor(style.Palette.Text), style.SingleLine(true))
				ui.Spacer()
				selMode := max(0, indexOfString(themeSources, tp.previewTheme))
				modes := [3]string{m.SettingsThemeSystem(), m.SettingsThemeLight(), m.SettingsThemeDark()}
				// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Key("tp-modes").Style(style.Padding(2), style.Gap(2), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
					// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					for i, lbl := range modes {
						active := i == selMode
						b := ui.ButtonBase().Key("tp-mode:"+themeSources[i]).Style(style.Padding(2, 8), style.Radius(rRow)).Label(lbl)
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if active {
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							b.Background(p.card)
						} else if b.Hovered() {
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							b.Background(p.wash)
						}
						b.Children(func() {
							txt := ui.Text(lbl).Style(style.FontSize(fsSmall), style.SingleLine(true))
							if active {
								// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
								// TODO(mygo 1.0): .FontWeight is an attribute now: put s.FontWeight(…) in the element's Style, given a signal or a function of the state
								txt.FontWeight(fwMedium).TextColor(style.Palette.Text)
							} else {
								// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
								txt.TextColor(style.Palette.TextMuted)
							}
						})
						// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
						if b.Clicked() && !active {
							tp.previewTheme = themeSources[i]
							owner.applyActiveThemes()
						}
					}
				})
			})

			in, cleared := clearableField(&tp.query, m.ThemePickerPlaceholder())
			in.AutoFocus()

			queryChanged := in.Changed() || cleared || tp.query != tp.lastQuery
			if queryChanged {
				tp.lastQuery = tp.query
				tp.sel = 0
				tp.moved = true
			}

			items := owner.filterThemeFamilies(m, zh, tp.query)
			if len(items) == 0 {
				tp.sel = 0
			} else if tp.sel >= len(items) {
				tp.sel = 0
			} else if tp.sel < 0 {
				tp.sel = len(items) - 1
			}

			if len(items) > 0 {
				if in.Shortcut(0, ui.KeyDown) {
					tp.sel = (tp.sel + 1) % len(items)
					tp.moved = true
					owner.previewThemeOption(items[tp.sel])
				} else if in.Shortcut(0, ui.KeyUp) {
					tp.sel = (tp.sel - 1 + len(items)) % len(items)
					tp.moved = true
					owner.previewThemeOption(items[tp.sel])
				} else if queryChanged {
					// 搜索词变动或清空后，立即将实时预览同步到当前高亮项，避免高亮与窗口画面脱节。
					owner.previewThemeOption(items[tp.sel])
				}
			}

			submitted := in.Submitted()

			listH := sz(340)
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if len(items) == 0 {
				ui.Row().Style(style.Height(listH), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Text(m.ThemePickerEmpty()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
				})
			} else {
				rowH := sz(46)
				tp.list.Key = func(i int) any { return items[i].ID }
				// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
				list := ui.List(&tp.list, len(items), func(i int) {
					fam := items[i]
					selected := i == tp.sel
					isOrig := owner.isThemeFamilySelectedState(fam, owner.state.ThemeLight, owner.state.ThemeDark, owner.state.ThemeSplit)
					wantDark := t.Dark || fam.AlwaysDark
					bgCol, _, accCol, dots := familyPreviewColors(fam, wantDark)
					c1, c2 := p.sage, p.sky
					if len(dots) >= 3 {
						c1, c2 = dots[1], dots[2]
					}
					borderCol := p.line

					row := ui.Row().Key("tp-row:"+fam.ID).Style(style.Height(rowH), style.Padding(0, 8), style.Gap(12), style.Radius(rRow), style.Align(style.Center)).Role(ui.RoleOption).Checked(selected).Label(themeFamilyLabel(m, zh, fam))
					// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
					if selected {
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						row.Background(p.tint)
					} else if row.Hovered() {
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						row.Background(p.wash)
					}
					// 仅当指针真实位移时才让悬停接管选中项，避免方向键滚动列表时静止光标把高亮拉回去。
					// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
					if pointerMoved && row.Hovered() {
						tp.sel = i
						owner.previewThemeOption(fam)
					}
					row.Children(func() {
						dot := ui.Box().Style(style.Width(sz(38)), style.Height(sz(24)), style.Radius(rRow), style.NoShrink(true))
						dot.Draw(func(painter *ui.Painter, r ui.Rect) {
							paintThemePickerDot(painter, r, bgCol, accCol, c1, c2, borderCol)
						})
						ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Text(themeFamilyLabel(m, zh, fam)).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Shrink(1))
								if isOrig {
									// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
									ui.Box().Style(style.Padding(0, 6), style.Radius(rSmall), style.Background(p.fill), style.NoShrink(true)).Children(func() {
										ui.Text(m.ThemePickerCurrentTag()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
									})
								}
							})
							if desc := themeFamilyDesc(m, zh, fam); desc != "" {
								ui.Text(desc).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
							}
						})
						if fam.AlwaysDark {
							// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.fill), style.NoShrink(true)).Children(func() {
								ui.Text(m.SettingsThemeAlwaysDarkBadge()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
							})
						} else if !fam.Builtin {
							// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.fill), style.NoShrink(true)).Children(func() {
								ui.Text(m.ThemePickerPluginTag()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
							})
						}
					})
					// TODO(mygo 1.0): this handler changes tp.sel, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
					row.OnClick(func() {
						tp.sel = i
						owner.previewThemeOption(fam)
						owner.commitThemePicker()
					})
				}).Key("theme-picker-list").
					Style(style.Height(listH))
				fadeEdges(list, &tp.list, style.Palette.Background)
				if tp.moved {
					tp.list.ScrollTo(tp.sel, style.Center)
					tp.moved = false
				}
			}

			hline()
			ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
				ui.Text(m.ThemePickerHintPreview()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				ui.Text(m.ThemePickerHintApply()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				ui.Text(m.ThemePickerHintCancel()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})

			if submitted {
				if len(items) > 0 && (tp.userPickedFamily || tp.previewingID != "") {
					owner.previewThemeOption(items[tp.sel])
				}
				owner.commitThemePicker()
			}
		})
	})
	if !open && tp.open {
		owner.cancelThemePicker()
	}
}

func indexOfString(list []string, target string) int {
	for i, s := range list {
		if s == target {
			return i
		}
	}
	return -1
}
