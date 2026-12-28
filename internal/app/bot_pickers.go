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
	p, m := colors(currentTheme(c)), L()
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

	btn := ui.Row().Key(opts.key).Style(
		s.MinHeight(buttonBox()), s.Padding(4, 8), s.Gap(6), s.Radius(rControl), s.Align(s.Center),
		s.Background(p.fill), s.Hover(s.Background(p.fillHi)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Focusable().Disabled(opts.disabled)
	if opts.fullWidth {
		btn.Style(s.Grow(1), s.Shrink(1), s.MinWidth(0))
	}
	if opts.bordered {
		btn.Style(s.BorderWidth(hairline), s.BorderColor(p.line))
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
			txt.Style(s.Grow(1))
		}
		if opts.showPerm && curRole != nil {
			rolePolicyBadge(m, curRole.Permission, curRole.Sandbox)
		}
		ui.Icon(iconDown).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.NoShrink(true))
	})

	st := menuStateByKey(btn, opts.key)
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
	openSig := owner.dialogOpenSig(&mp.open, func() {
		mp.onConfirm = nil
	})
	anchoredDialog(openSig, 0.11, func(panel ui.Element) {
		panel.Key("role-multi-picker")
		listScroll := ui.NewScrollState()
		searchSig := ui.NewSignal(mp.search)
		searchRev := ui.NewSignal(uint64(0))
		bumpSearch := func() { searchRev.Update(func(n uint64) uint64 { return n + 1 }) }
		m := L()
		var in *ui.TextInputElement

		ui.Watch(func() [2]uint64 {
			return [2]uint64{owner.sigs.track(), owner.sigs.rolesSig().Get()}
		}, func(_, _ [2]uint64) {
			if !mp.open {
				return
			}
			if searchSig.Peek() != mp.search {
				searchSig.Set(mp.search)
				bumpSearch()
			}
			if mp.focusSearch && in != nil {
				mp.focusSearch = false
				in.Focus()
			}
		})

		ui.Column().Style(s.Width(sz(380)), s.MaxWidth(s.Percent(100)), s.Shrink(1), s.MinHeight(0), s.Gap(12)).Children(func() {
			ui.Row().Style(s.Gap(8), s.Align(s.Center), s.NoShrink(true)).Children(func() {
				ui.Text(func() string {
					owner.sigs.track()
					owner.sigs.rolesSig().Get()
					if mp.title != "" {
						return mp.title
					}
					return L().BotsModalPickRecipients()
				}).Style(s.FontSize(fsTitle), s.FontWeight(s.Weight(fwBold)), s.TextColor(s.Palette.Text))
				ui.Spacer()
				iconButtonSized(iconClose, m.CommonClose(), miniBox(), fsSmall).OnClick(func() {
					openSig.Set(false)
				})
			})

			in = fieldBox(searchSig, &mp.search, m.BotsPickMultiPlaceholder(), 0, 0, false, nil)
			in.Key("rmp-search")
			in.OnChange(func() {
				mp.search = searchSig.Peek()
				bumpSearch()
			})
			in.AutoFocus()
			mp.focusSearch = false

			ui.Dynamic(func() {
				owner.sigs.track()
				owner.sigs.rolesSig().Get()
				searchRev.Get()
				if !mp.open {
					return
				}
				p, m := colors(currentTheme(c)), L()
				roles := owner.availableGlobalRoles()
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

				ui.ScrollView().Key("rmp-list").TrackScroll(listScroll).Style(s.Margin(0, -dialogPad), s.Shrink(1), s.MinHeight(0), s.MaxHeight(func() float32 {
					wh := c.Size().Get().Height
					return max(sz(120), min(sz(280), wh-sz(240)))
				})).Children(func() {
					ui.Column().Style(s.Gap(4), s.Padding(2, dialogPad)).Children(func() {
						if len(filtered) == 0 {
							ui.Text(m.BotsModalNoMatches()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.Padding(12, 8))
							return
						}
						for _, r := range filtered {
							r := r
							checked := slices.Contains(mp.selected, r.ID)
							atLimit := !checked && mp.maxSelect > 0 && len(mp.selected) >= mp.maxSelect
							row := ui.Row().Key("rmp-row-"+r.ID).Style(s.Padding(6, 8), s.Gap(8), s.Radius(rControl), s.Align(s.Center), hoverColorTransition).Role(ui.RoleButton).Focusable().Disabled(atLimit)
							if checked {
								row.Style(s.Background(p.tint))
							} else {
								row.Style(s.Background(s.Transparent), s.Hover(s.Background(p.wash)))
							}
							row.Children(func() {
								boxBg := p.fill
								if checked {
									boxBg = s.Palette.Accent
								}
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
							row.OnClick(func() {
								if checked {
									mp.selected = slices.DeleteFunc(mp.selected, func(id string) bool { return id == r.ID })
								} else if mp.maxSelect <= 0 || len(mp.selected) < mp.maxSelect {
									mp.selected = append(mp.selected, r.ID)
								}
								bumpSearch()
							})
						}
					})
				})

				ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Padding(4, 0, 0, 0), s.NoShrink(true)).Children(func() {
					pressable(textButton(m.BotsManageMenu())).OnClick(func() {
						openSig.Set(false)
						owner.openRolesWindow()
					})
					ui.Spacer()
					ui.Text(m.BotsModalSelectedCount(len(mp.selected))).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted), s.SingleLine(true))
					pressable(accentButton(m.BotsModalConfirm())).OnClick(func() {
						cb := mp.onConfirm
						picked := slices.Clone(mp.selected)
						openSig.Set(false)
						if cb != nil {
							cb(picked)
						}
						owner.markDirty()
					})
				})
			})
		})
	})
}
