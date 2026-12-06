package app

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"posse/internal/store"
)

// roleSelectOpts 配置全应用统一的单选轻量角色按钮（飞书绑定、群成员模板、任务派发、定时任务共用）。
type roleSelectOpts struct {
	key       string
	curRoleID string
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
func (a *app) roleSelectButton(c *ui.Context, opts roleSelectOpts) bool {
	owner := a.rolesOwner()
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	owner.ensureRolesLoaded()
	roles := owner.availableGlobalRoles()

	var curRole *store.Role
	selected := opts.curRoleID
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
		label = m.RolesModalTemplateNone()
	}
	if curRole != nil {
		label = curRole.Name
	}

	btn := ui.Row(c.Key(opts.key)).MinHeight(buttonBox()).Padding(4, 8).Gap(6).Radius(rControl).
		AlignItems(ui.Center).Role(ui.RoleButton).Label(label).Focusable().Disabled(opts.disabled)
	if opts.fullWidth {
		btn.Grow(1).Shrink(1).MinWidth(0)
	}
	bg := p.fill
	if btn.Hovered() {
		bg = p.fillHi
	}
	btn.Background(btn.AnimateColor("bg", bg, hover))
	if opts.bordered {
		btn.BorderWidth(hairline).BorderColor(p.line)
	}
	pressable(btn)
	btn.Children(func() {
		if curRole != nil {
			owner.roleAvatar(c, *curRole, smallIcon())
		}
		fg := t.Text
		if curRole == nil {
			fg = t.TextMuted
		}
		txt := ui.Text(c, label).FontSize(fsBody).TextColor(fg).SingleLine().Shrink(1).MinWidth(0)
		if opts.fullWidth {
			txt.Grow(1)
		}
		if opts.showPerm && curRole != nil {
			rolePermBadge(c, m, curRole.Permission)
		}
		ui.Icon(c, iconDown).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
	})

	st := menuStateOf(btn)
	if btn.Clicked() {
		st.open = !st.open
		st.reset()
		if st.open {
			owner.loadRoles()
		}
	}
	_, escaped := menuAtEscaped(c, btn, st, func(pm *popMenu) {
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
				owner.roleAvatar(c, r, smallIcon())
			}).Tail(func() {
				roleMenuTail(c, m, r)
			})
			if it.Chosen() {
				if opts.onSelect != nil {
					opts.onSelect(r.ID)
				}
			}
		}
		pm.Separator()
		if pm.Item(m.RolesManageMenu()).Icon(iconRole).Chosen() {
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
func (a *app) roleMultiPickerDialog(c *ui.Context) {
	owner := a.rolesOwner()
	mp := &owner.roles.multiPicker
	if !mp.open {
		return
	}
	open := true
	ui.Modal(c.Key("role-multi-picker"), &open, func() {
		t, p, m := c.Theme(), colors(c.Theme()), L(c)
		roles := owner.availableGlobalRoles()
		ui.Column(c).Width(sz(380)).Gap(12).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				title := mp.title
				if title == "" {
					title = m.RolesModalPickRecipients()
				}
				titleText(c, title, fsTitle)
				ui.Spacer(c)
				if iconButtonSized(c.Key("rmp-close"), iconClose, m.CommonClose(), miniBox(), fsSmall).Clicked() {
					open = false
				}
			})

			in := fieldInput(c.Key("rmp-search"), &mp.search, m.RolesPickMultiPlaceholder())
			if mp.focusSearch {
				in.AutoFocus()
				mp.focusSearch = false
			}

			q := strings.ToLower(strings.TrimSpace(mp.search))
			filtered := make([]store.Role, 0, len(roles))
			for _, r := range roles {
				if q != "" &&
					!strings.Contains(strings.ToLower(r.Name), q) &&
					!strings.Contains(strings.ToLower(r.Description), q) &&
					!strings.Contains(strings.ToLower(r.Agent), q) {
					continue
				}
				filtered = append(filtered, r)
			}

			ui.Scroll(c.Key("rmp-list")).MaxHeight(sz(280)).Children(func() {
				ui.Column(c).Gap(4).Children(func() {
					if len(filtered) == 0 {
						ui.Text(c, m.RolesModalNoMatches()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 8)
						return
					}
					for _, r := range filtered {
						r := r
						checked := slices.Contains(mp.selected, r.ID)
						atLimit := !checked && mp.maxSelect > 0 && len(mp.selected) >= mp.maxSelect
						row := ui.Row(c.Key("rmp-row-"+r.ID)).Padding(6, 8).Gap(8).Radius(rControl).
							AlignItems(ui.Center).Role(ui.RoleButton).Focusable().Disabled(atLimit)
						bg := ui.Transparent
						if checked {
							bg = p.tint
						} else if row.Hovered() {
							bg = p.wash
						}
						row.Background(bg)
						row.Children(func() {
							boxBg := p.fill
							if checked {
								boxBg = t.Accent
							}
							ui.Box(c).Size(sz(16), sz(16)).Radius(rSmall).Background(boxBg).Center().Shrink(0).Children(func() {
								if checked {
									ui.Icon(c, iconCheck).FontSize(fsSmall).TextColor(white)
								}
							})
							owner.roleAvatar(c, r, smallIcon())
							ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
								ui.Text(c, r.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
								if desc := strings.TrimSpace(r.Description); desc != "" {
									ui.Text(c, desc).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
								}
							})
							roleMenuTail(c, m, r)
						})
						if row.Clicked() {
							if checked {
								mp.selected = slices.DeleteFunc(mp.selected, func(id string) bool { return id == r.ID })
							} else if mp.maxSelect <= 0 || len(mp.selected) < mp.maxSelect {
								mp.selected = append(mp.selected, r.ID)
							}
						}
					}
				})
			})

			ui.Row(c).Gap(8).AlignItems(ui.Center).Padding(4, 0, 0, 0).Children(func() {
				if pressable(textButton(c.Key("rmp-manage"), m.RolesManageMenu())).Clicked() {
					open = false
					owner.openRolesWindow()
				}
				ui.Spacer(c)
				ui.Text(c, m.RolesModalSelectedCount(len(mp.selected))).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
				if pressable(accentButton(c.Key("rmp-ok"), m.RolesModalConfirm())).Clicked() {
					cb := mp.onConfirm
					picked := slices.Clone(mp.selected)
					open = false
					if cb != nil {
						cb(picked)
					}
				}
			})
		})
	})
	if !open {
		mp.open = false
		mp.onConfirm = nil
	}
}
