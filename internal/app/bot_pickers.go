package app

import (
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
