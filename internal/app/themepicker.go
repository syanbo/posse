package app

import (
	"slices"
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
	scroll           *ui.ScrollState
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
	owner := a.windowOwner()
	tp := &owner.themePick
	openSig := owner.dialogOpenCondSig(func() bool {
		if host == themePickerHostSettings {
			owner.sigs.settingsSig().Get()
		}
		return tp.open && tp.host == host
	}, func() {
		owner.cancelThemePicker()
	})
	anchoredDialog(openSig, 0.10, func(panel ui.Element) {
		panel.Key("theme-picker-dialog")
		m := L()
		zh := isChineseLocale()
		querySig := ui.NewSignal(tp.query)
		pickerRev := ui.NewSignal(uint64(0))
		bumpPicker := func() { pickerRev.Update(func(n uint64) uint64 { return n + 1 }) }

		ui.Watch(func() [2]uint64 {
			sec := uint64(0)
			if host == themePickerHostSettings {
				sec = owner.sigs.settingsSig().Get()
			}
			return [2]uint64{owner.sigs.track(), sec}
		}, func(_, _ [2]uint64) {
			if !tp.open || tp.host != host {
				return
			}
			if querySig.Peek() != tp.query {
				querySig.Set(tp.query)
				bumpPicker()
			}
		})

		onQueryChanged := func() {
			tp.query = querySig.Peek()
			tp.lastQuery = tp.query
			tp.sel = 0
			tp.moved = true
			curItems := owner.filterThemeFamilies(L(), isChineseLocale(), tp.query)
			if len(curItems) > 0 {
				// 搜索词变动或清空后，立即将实时预览同步到当前高亮项并通知全窗应用新主题。
				owner.previewThemeOption(curItems[0])
				owner.invalidateAllWindows()
			}
			bumpPicker()
		}
		stepSel := func(delta int) {
			curItems := owner.filterThemeFamilies(L(), isChineseLocale(), tp.query)
			if len(curItems) == 0 {
				return
			}
			tp.sel = (tp.sel + delta + len(curItems)) % len(curItems)
			tp.moved = true
			owner.previewThemeOption(curItems[tp.sel])
			owner.invalidateAllWindows()
			bumpPicker()
		}

		c := ui.Current()
		col := ui.Column().Style(style.Width(sz(480)), style.MaxWidth(style.Percent(100)), style.Shrink(1), style.MinHeight(0), style.Gap(8))
		col.Children(func() {
			// 标题与外观快速切换胶囊（跟随系统 / 浅色 / 深色）：独立常驻，切换外观时不重建外层弹窗与搜索框。
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				titleText(m.ThemePickerTitle(), fsTitle).Style(style.TextColor(style.Palette.Text), style.SingleLine(true))
				ui.Spacer()
				modes := [3]string{m.SettingsThemeSystem(), m.SettingsThemeLight(), m.SettingsThemeDark()}
				modeSig := ui.NewSignal(max(0, slices.Index(themeSources, tp.previewTheme)))
				ui.Watch(func() [3]uint64 {
					sec := uint64(0)
					if host == themePickerHostSettings {
						sec = owner.sigs.settingsSig().Get()
					}
					return [3]uint64{owner.sigs.track(), sec, pickerRev.Get()}
				}, func(_, _ [3]uint64) {
					idx := max(0, slices.Index(themeSources, tp.previewTheme))
					if modeSig.Peek() != idx {
						modeSig.Set(idx)
					}
				})
				ui.Row().Key("tp-modes").Style(style.Padding(2), style.Gap(2), style.Radius(rControl), style.Background(style.Palette.Surface), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					for i, lbl := range modes {
						idx := i
						lbl := lbl
						b := ui.ButtonBase().Key("tp-mode:"+themeSources[idx]).KeepFocus().Checked(func() bool { return modeSig.Get() == idx }).Style(
							style.Padding(2, 8),
							style.Radius(rRow),
							style.Background(style.Transparent),
							style.Hover(style.Background(style.Palette.SurfaceHover)),
							style.Checked(style.Background(style.Palette.Background)),
							hoverColorTransition,
						).Label(lbl)
						b.Children(func() {
							ui.Text(lbl).Style(
								style.FontSize(fsSmall),
								style.SingleLine(true),
								style.TextColor(func() style.Color {
									if modeSig.Get() == idx {
										return style.Palette.Text
									}
									return style.Palette.TextMuted
								}),
								style.FontWeight(func() style.Weight {
									if modeSig.Get() == idx {
										return style.Weight(fwMedium)
									}
									return style.Weight(fwBody)
								}),
							)
						})
						b.OnClick(func() {
							if tp.previewTheme != themeSources[idx] {
								tp.previewTheme = themeSources[idx]
								modeSig.Set(idx)
								owner.applyActiveThemes()
								bumpPicker()
								owner.invalidateAllWindows()
							}
						})
					}
				})
			})

			in := fieldBox(querySig, &tp.query, m.ThemePickerPlaceholder(), 0, 0, true, nil, onQueryChanged)
			in.Element.Key("theme-picker-search")
			in.AutoFocus()
			in.OnChange(onQueryChanged)
			in.OnShortcut(0, ui.KeyDown, func() { stepSel(1) })
			in.OnShortcut(0, ui.KeyUp, func() { stepSel(-1) })
			in.OnSubmit(func() {
				curItems := owner.filterThemeFamilies(L(), isChineseLocale(), tp.query)
				if len(curItems) > 0 && (tp.userPickedFamily || tp.previewingID != "") {
					idx := min(max(tp.sel, 0), len(curItems)-1)
					owner.previewThemeOption(curItems[idx])
				}
				owner.commitThemePicker()
			})

			ui.Dynamic(func() {
				owner.sigs.track()
				if host == themePickerHostSettings {
					owner.sigs.settingsSig().Get()
				}
				pickerRev.Get()
				if !tp.open || tp.host != host {
					return
				}
				t, p := curPalette()
				m := L()
				zh := isChineseLocale()
				items := owner.filterThemeFamilies(m, zh, tp.query)
				queryChanged := tp.query != tp.lastQuery
				if queryChanged {
					tp.lastQuery = tp.query
					tp.sel = 0
					tp.moved = true
				}
				if len(items) == 0 {
					tp.sel = 0
				} else if tp.sel >= len(items) {
					tp.sel = 0
				} else if tp.sel < 0 {
					tp.sel = len(items) - 1
				}
				if queryChanged && len(items) > 0 {
					// 搜索词变动或清空后，立即将实时预览同步到当前高亮项，避免高亮与窗口画面脱节。
					owner.previewThemeOption(items[tp.sel])
				}

				tagPill := func(text string, vPad float32) {
					ui.Box().Style(style.Padding(vPad, 6), style.Radius(rSmall), style.Background(p.fill), style.NoShrink(true)).Children(func() {
						mutedText(text, style.SingleLine(true))
					})
				}
				listH := func() float32 {
					wh := c.Size().Get().Height
					return max(sz(140), min(sz(340), wh-sz(260)))
				}
				if len(items) == 0 {
					ui.Row().Style(style.Height(listH), style.Shrink(1), style.MinHeight(0), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						bodyText(m.ThemePickerEmpty(), style.TextColor(style.Palette.TextMuted))
					})
				} else {
					rowH := sz(46)
					if tp.scroll == nil {
						tp.scroll = ui.NewScrollState()
					}
					list := ui.List(items, func(f themeFamilyOption) string { return f.ID }, func(fam themeFamilyOption, lr ui.ListRow) {
						i := lr.Index()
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
						selectedBg(row, selected)
						// 仅当指针真实位移时才让悬停接管选中项，避免方向键滚动列表时静止光标把高亮拉回去。
						row.OnPointerMove(func(x, y float32) {
							b := row.Bounds()
							wx, wy := b.X+x, b.Y+y
							moved := tp.hasPointer && (wx != tp.lastPointerX || wy != tp.lastPointerY)
							tp.lastPointerX, tp.lastPointerY, tp.hasPointer = wx, wy, true
							if moved && tp.sel != i {
								tp.sel = i
								owner.previewThemeOption(fam)
								owner.invalidateAllWindows()
								bumpPicker()
							}
						})
						row.Children(func() {
							dot := ui.Box().Style(style.Width(sz(38)), style.Height(sz(24)), style.Radius(rRow), style.NoShrink(true))
							dot.Draw(func(painter *ui.Painter, r ui.Rect) {
								paintThemePickerDot(painter, r, bgCol, accCol, c1, c2, borderCol)
							})
							ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
									bodyText(themeFamilyLabel(m, zh, fam), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Shrink(1))
									if isOrig {
										tagPill(m.ThemePickerCurrentTag(), 0)
									}
								})
								if desc := themeFamilyDesc(m, zh, fam); desc != "" {
									mutedText(desc, style.SingleLine(true))
								}
							})
							if fam.AlwaysDark {
								tagPill(m.SettingsThemeAlwaysDarkBadge(), 2)
							} else if !fam.Builtin {
								tagPill(m.ThemePickerPluginTag(), 2)
							}
						})
						row.OnClick(func() {
							tp.sel = i
							owner.previewThemeOption(fam)
							owner.commitThemePicker()
						})
					}).RowHeight(rowH).Style(style.Height(listH), style.Shrink(1), style.MinHeight(0))
					list.Key("theme-picker-list")
					list.TrackScroll(tp.scroll)
					fadeEdges(list.Element, tp.scroll, style.Palette.Background)
					if tp.moved {
						list.ScrollTo(tp.sel, style.Center)
						tp.moved = false
					}
				}
			})

			_ = zh
			hline()
			ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
				mutedText(m.ThemePickerHintPreview(), style.SingleLine(true))
				mutedText(m.ThemePickerHintApply(), style.SingleLine(true))
				mutedText(m.ThemePickerHintCancel(), style.SingleLine(true))
			})
		})
	})
}
