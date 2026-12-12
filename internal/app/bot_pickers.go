package app

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/store"
)

// roleSelectOpts 配置全应用统一的单选轻量角色按钮（飞书绑定、群成员模板、任务派发、定时任务共用）。
type roleSelectOpts struct {
	key       string
	curBotID  string
	allowNone bool
	noneLabel string
	fullWidth bool
	bordered  bool
	showPerm  bool
	disabled  bool
	onSelect  func(roleID string)
}

// roleSelectButton 渲染统一胶囊下拉按钮 `[头像 名称 ▾]` 并原地弹出轻量 popMenu，一点即选即关。
// 返回 escaped=true 表示本帧按 Escape 仅收起了下拉菜单，外层 ui.Modal 应保持开启。
func (a *app) roleSelectButton(opts roleSelectOpts) bool {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	owner.ensureRolesLoaded()
	roles := owner.availableGlobalRoles()

	var curRole *store.Bot
	selected := opts.curBotID
	for i := range roles {
		if roles[i].ID == selected {
			curRole = &roles[i]
			break
		}
	}
	if curRole == nil {
		selected = ""
	}
	label := opts.noneLabel
	if label == "" {
		label = m.BotsModalTemplateNone()
	}
	if curRole != nil {
		label = curRole.Name
	}

	btn := ui.Row().Key(opts.key).Style(s.MinHeight(buttonBox()), s.Padding(4, 8), s.Gap(6), s.Radius(rControl), s.Align(s.Center)).Role(ui.RoleButton).Label(label).Focusable().Disabled(opts.disabled)
	if opts.fullWidth {
		// TODO(mygo 1.0): .MinWidth is an attribute now: put s.MinWidth(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Shrink is an attribute now: put s.Shrink(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
		btn.Grow(1).Shrink(1).MinWidth(0)
	}
	bg := p.fill
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if btn.Hovered() {
		bg = p.fillHi
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	btn.Background(btn.AnimateColor("bg", bg, hover))
	if opts.bordered {
		// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .BorderWidth is an attribute now: put s.BorderWidth(…) in the element's Style, given a signal or a function of the state
		btn.BorderWidth(hairline).BorderColor(p.line)
	}
	pressable(btn)
	btn.Children(func() {
		if curRole != nil {
			owner.roleAvatar(*curRole, smallIcon())
		}
		fg := s.Palette.Text
		if curRole == nil {
			fg = s.Palette.TextMuted
		}
		txt := ui.Text(label).Style(s.FontSize(fsBody), s.TextColor(fg), s.SingleLine(true), s.Shrink(1), s.MinWidth(0))
		if opts.fullWidth {
			// TODO(mygo 1.0): .Grow is an attribute now: put s.Grow(…) in the element's Style, given a signal or a function of the state
			txt.Grow(1)
		}
		if opts.showPerm && curRole != nil {
			rolePermBadge(m, curRole.Permission)
		}
		ui.Icon(iconDown).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
	})

	st := menuStateOf(btn)
	// TODO(mygo 1.0): this handler changes st.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
	btn.OnClick(func() {
		st.open = !st.open
		st.reset()
		if st.open {
			owner.loadRoles()
		}
	})
	_, escaped := menuAtEscaped(btn, st, func(pm *popMenu) {
		if opts.allowNone {
			if pm.Item(opts.noneLabel).Checked(selected == "").Chosen() {
				if opts.onSelect != nil {
					opts.onSelect("")
				}
			}
			if len(roles) > 0 {
				pm.Separator()
			}
		}
		for _, r := range roles {
			r := r
			it := pm.Item(r.Name).Checked(selected == r.ID).Lead(func() {
				owner.roleAvatar(r, smallIcon())
			}).Tail(func() {
				roleMenuTail(m, r)
			})
			if it.Chosen() {
				if opts.onSelect != nil {
					opts.onSelect(r.ID)
				}
			}
		}
		pm.Separator()
		if pm.Item(m.BotsManageMenu()).Icon(iconRole).Chosen() {
			owner.openRolesWindow()
		}
	})
	return escaped
}

// roleMultiPickerState 保存群聊「多选接收角色」紧凑浮层的临时勾选状态（零卡片墙、不含重型编辑表单）。
type roleMultiPickerState struct {
	open        bool
	title       string
	search      string
	focusSearch bool
	selected    []string
	maxSelect   int
	onConfirm   func(ids []string)
}

func (a *app) openRoleMultiPicker(title string, selected []string, maxSelect int, onConfirm func(ids []string)) {
	owner := a.rolesOwner()
	owner.roles.multiPicker = roleMultiPickerState{
		open:        true,
		title:       title,
		selected:    slices.Clone(selected),
		maxSelect:   maxSelect,
		onConfirm:   onConfirm,
		focusSearch: true,
	}
	owner.loadRoles()
	owner.invalidateAllWindows()
}

// roleMultiPickerDialog 渲染群聊收件人的紧凑多选浮层（顶部搜索 + 紧凑勾选行 + 底部「管理角色…」与确认按钮）。
func (a *app) roleMultiPickerDialog() {
	c := ui.Current()
	owner := a.rolesOwner()
	mp := &owner.roles.multiPicker
	if !mp.open {
		return
	}
	open := true
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		t, p, m := c.Theme(), colors(c.Theme()), L()
		roles := owner.availableGlobalRoles()
		ui.Column().Style(s.Width(sz(380)), s.Gap(12)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
				title := mp.title
				if title == "" {
					title = m.BotsModalPickRecipients()
				}
				titleText(title, fsTitle)
				ui.Spacer()
				// TODO(mygo 1.0): this handler changes open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
				iconButtonSized(iconClose, m.CommonClose(), miniBox(), fsSmall).OnClick(func() {
					open = false
				})
			})

			// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
			in := fieldInput(&mp.search, m.BotsPickMultiPlaceholder())
			if mp.focusSearch {
				in.AutoFocus()
				mp.focusSearch = false
			}

			q := strings.ToLower(strings.TrimSpace(mp.search))
			filtered := make([]store.Bot, 0, len(roles))
			for _, r := range roles {
				if q != "" &&
					!strings.Contains(strings.ToLower(r.Name), q) &&
					!strings.Contains(strings.ToLower(r.Description), q) &&
					!strings.Contains(strings.ToLower(r.Agent), q) {
					continue
				}
				filtered = append(filtered, r)
			}

			ui.ScrollView().Key("rmp-list").Style(s.MaxHeight(sz(280))).Children(func() {
				ui.Column().Style(s.Gap(4)).Children(func() {
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if len(filtered) == 0 {
						ui.Text(m.BotsModalNoMatches()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(12, 8))
						return
					}
					// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					for _, r := range filtered {
						r := r
						checked := slices.Contains(mp.selected, r.ID)
						atLimit := !checked && mp.maxSelect > 0 && len(mp.selected) >= mp.maxSelect
						row := ui.Row().Key("rmp-row-"+r.ID).Style(s.Padding(6, 8), s.Gap(8), s.Radius(rControl), s.Align(s.Center)).Role(ui.RoleButton).Focusable().Disabled(atLimit)
						bg := s.Transparent
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if checked {
							bg = p.tint
						} else if row.Hovered() {
							bg = p.wash
						}
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
						row.Background(bg)
						row.Children(func() {
							boxBg := p.fill
							if checked {
								boxBg = s.Palette.Accent
							}
							// TODO(mygo 1.0): .Background(boxBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().Style(s.Width(sz(16)), s.Height(sz(16)), s.Radius(rSmall), s.Background(boxBg), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
								if checked {
									ui.Icon(iconCheck).Style(s.FontSize(fsSmall), s.TextColor(white))
								}
							})
							owner.roleAvatar(r, smallIcon())
							ui.Column().Style(s.Gap(2), s.Grow(1), s.Shrink(1), s.MinWidth(0)).Children(func() {
								ui.Text(r.Name).Style(s.FontSize(fsBody), s.FontWeight(s.Weight(fwMedium)), s.SingleLine(true))
								if desc := strings.TrimSpace(r.Description); desc != "" {
									ui.Text(desc).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
								}
							})
							roleMenuTail(m, r)
						})
						// TODO(mygo 1.0): this handler changes mp.selected, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						row.OnClick(func() {
							if checked {
								mp.selected = slices.DeleteFunc(mp.selected, func(id string) bool { return id == r.ID })
							} else if mp.maxSelect <= 0 || len(mp.selected) < mp.maxSelect {
								mp.selected = append(mp.selected, r.ID)
							}
						})
					}
				})
			})

			ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Padding(4, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.BotsManageMenu())).OnClick(func() {
					open = false
					owner.openRolesWindow()
				})
				ui.Spacer()
				ui.Text(m.BotsModalSelectedCount(len(mp.selected))).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				pressable(accentButton(m.BotsModalConfirm())).OnClick(func() {
					cb := mp.onConfirm
					picked := slices.Clone(mp.selected)
					open = false
					if cb != nil {
						cb(picked)
					}
				})
			})
		})
	}).Key("role-multi-picker")

	if !open {
		mp.open = false
		mp.onConfirm = nil
	}
}
