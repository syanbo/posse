package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/lark"
	"posse/internal/store"
	"posse/locales"
)

// rolesBoardID 是全局导航栏里「角色」一项的 ID；工作区 ID 都以 w_ 开头，不会冲突。
const rolesBoardID = "roles"

type roleFormState struct {
	open       bool
	busy       bool
	id         string
	name       string
	desc       string
	agent      string
	model      string
	modelLabel string
	effort     string
	permIdx    int // 0=只读 | 1=需审批 | 2=自动
	color      int
	wsID       string
	err        string
}

type rolesView struct {
	visible bool
	loading bool
	loaded  bool
	busy    bool
	list    []store.Role
	err     string
	form    roleFormState
}

func (a *app) setRolesVisible(v bool) {
	opened := v && !a.roles.visible
	a.roles.visible = v
	if opened {
		a.loadRoles()
	}
}

func (a *app) loadRoles() {
	if a.roles.loading || a.c == nil {
		return
	}
	a.roles.loading = true
	r := a.request()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Roles []store.Role `json:"roles"`
		}
		err := r.client.Call(ctx, "role.list", nil, &out)
		cancel()
		r.update(func() {
			a.roles.loading = false
			a.roles.loaded = true
			if err != nil {
				a.roles.err = errtext.Text(err)
				return
			}
			a.roles.err = ""
			a.roles.list = out.Roles
		})
	}()
}

func (a *app) rolesSidebarItem(c *ui.Context) ui.Element {
	item := a.navTile(c, rolesBoardID, iconRole, L(c).RolesTitle(), nil)
	if a.revealSel && a.selected == rolesBoardID {
		item.ScrollIntoView()
		a.revealSel = false
	}
	return item
}

func rolePermIndex(perm string) int {
	switch perm {
	case store.RolePermReadOnly:
		return 0
	case store.RolePermSkip:
		return 2
	default:
		return 1
	}
}

func rolePermFromIndex(idx int) string {
	switch idx {
	case 0:
		return store.RolePermReadOnly
	case 2:
		return store.RolePermSkip
	default:
		return store.RolePermAsk
	}
}

func (a *app) openRoleEditor(r *store.Role) {
	choices := a.discussionAgentChoices()
	defaultAgent := ""
	if len(choices) > 0 {
		defaultAgent = choices[0]
	}
	if r == nil {
		nextColor := len(a.roles.list) % len(lightData)
		a.roles.form = roleFormState{
			open:    true,
			agent:   defaultAgent,
			permIdx: 1,
			color:   nextColor,
		}
		return
	}
	ag := r.Agent
	if ag == "" {
		ag = defaultAgent
	}
	a.roles.form = roleFormState{
		open:    true,
		id:      r.ID,
		name:    r.Name,
		desc:    r.Description,
		agent:   ag,
		model:   r.Model,
		effort:  r.Effort,
		permIdx: rolePermIndex(r.Permission),
		color:   r.Color % len(lightData),
		wsID:    r.DefaultWorkspaceID,
	}
}

func (a *app) duplicateRole(m locales.Messages, r store.Role) {
	dup := r
	dup.ID = ""
	dup.Name = strings.TrimSpace(r.Name) + m.RolesCopySuffix()
	dup.Color = (r.Color + 1) % len(lightData)
	a.openRoleEditor(&dup)
}

func (a *app) saveRoleForm() {
	f := &a.roles.form
	if f.busy || a.c == nil {
		return
	}
	f.busy = true
	f.err = ""
	params := map[string]any{
		"id":                 f.id,
		"name":               strings.TrimSpace(f.name),
		"description":        strings.TrimSpace(f.desc),
		"agent":              f.agent,
		"model":              strings.TrimSpace(f.model),
		"effort":             strings.TrimSpace(f.effort),
		"permission":         rolePermFromIndex(f.permIdx),
		"color":              f.color % len(lightData),
		"defaultWorkspaceId": f.wsID,
	}
	r := a.request()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var saved store.Role
		err := r.client.Call(ctx, "role.save", params, &saved)
		cancel()
		r.update(func() {
			a.roles.form.busy = false
			if err != nil {
				a.roles.form.err = errtext.Text(err)
				return
			}
			a.roles.form.open = false
			a.roles.form.err = ""
			a.loadRoles()
		})
	}()
}

func (a *app) deleteRole(id string) {
	if a.roles.busy || a.c == nil {
		return
	}
	a.roles.busy = true
	r := a.request()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err := r.client.Call(ctx, "role.delete", map[string]string{"id": id}, nil)
		cancel()
		r.update(func() {
			a.roles.busy = false
			if err != nil {
				a.roles.err = errtext.Text(err)
				return
			}
			a.roles.err = ""
			a.loadRoles()
		})
	}()
}

func (a *app) importRolePresets(m locales.Messages) {
	if a.roles.busy || a.c == nil {
		return
	}
	a.roles.busy = true
	presets := []map[string]any{
		{
			"name":        m.RolesPresetArchitectName(),
			"description": m.RolesPresetArchitectDesc(),
			"permission":  store.RolePermReadOnly,
			"color":       0,
		},
		{
			"name":        m.RolesPresetFrontendName(),
			"description": m.RolesPresetFrontendDesc(),
			"permission":  store.RolePermAsk,
			"color":       1,
		},
		{
			"name":        m.RolesPresetBackendName(),
			"description": m.RolesPresetBackendDesc(),
			"permission":  store.RolePermAsk,
			"color":       2,
		},
		{
			"name":        m.RolesPresetReviewerName(),
			"description": m.RolesPresetReviewerDesc(),
			"permission":  store.RolePermReadOnly,
			"color":       3,
		},
	}
	r := a.request()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Roles []store.Role `json:"roles"`
		}
		err := r.client.Call(ctx, "role.presets", map[string]any{"roles": presets}, &out)
		cancel()
		r.update(func() {
			a.roles.busy = false
			if err != nil {
				a.roles.err = errtext.Text(err)
				return
			}
			a.roles.err = ""
			a.roles.list = out.Roles
			a.roles.loaded = true
		})
	}()
}

func roleInitial(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "?"
	}
	r, _ := utf8.DecodeRuneInString(name)
	return strings.ToUpper(string(r))
}

func rolePermBadge(c *ui.Context, m locales.Messages, perm string) {
	t, p := c.Theme(), colors(c.Theme())
	label, bg, fg := m.RolesPermAsk(), soft(t, p.honey), p.honey
	switch perm {
	case store.RolePermReadOnly:
		label, bg, fg = m.RolesPermReadOnly(), soft(t, p.sky), p.sky
	case store.RolePermSkip:
		label, bg, fg = m.RolesPermSkip(), p.fill, t.TextMuted
	}
	ui.Box(c).Padding(2, 6).Radius(rSmall).Background(bg).Shrink(0).Children(func() {
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(fg).SingleLine()
	})
}

func (a *app) rolesBoard(c *ui.Context) {
	t, m := c.Theme(), L(c)
	if !a.roles.loaded && !a.roles.loading {
		a.loadRoles()
	}
	a.band(c, func() {
		titleText(c, a.moduleLabel(c, rolesBoardID, m.RolesTitle()), fsTitle)
		if len(a.roles.list) > 0 {
			ui.Text(c, m.RolesCount(len(a.roles.list))).FontSize(fsSmall).TextColor(t.TextMuted).FontFeatures("tnum").Shrink(0)
		}
		ui.Spacer(c)
		if pressable(textButton(c.Key("roles-presets"), m.RolesImportPresets())).Disabled(a.roles.busy).Clicked() {
			a.importRolePresets(m)
		}
		if pressable(accentButton(c.Key("roles-new"), m.RolesNew())).Clicked() {
			a.openRoleEditor(nil)
		}
		a.closeBoardButton(c)
	})
	ui.Scroll(c.Key("roles-scroll")).Grow(1).MinHeight(0).Children(func() {
		ui.Column(c).Padding(24).Gap(16).AlignItems(ui.Center).Children(func() {
			ui.Column(c).WidthPercent(100).MaxWidth(1040).Gap(16).Children(func() {
				if a.roles.err != "" {
					a.rolesErrorBanner(c)
				}
				if len(a.roles.list) == 0 {
					a.rolesEmptyState(c, m)
					return
				}
				cols := 2
				ww, _ := c.Size()
				avail := ww - navigationWidth() - 48
				if avail >= 920 {
					cols = 3
				} else if avail < 600 {
					cols = 1
				}
				for i := 0; i < len(a.roles.list); i += cols {
					ui.Row(c.Key(fmt.Sprintf("roles-row-%d", i))).Gap(pageGap).AlignItems(ui.Stretch).Children(func() {
						for j := 0; j < cols; j++ {
							idx := i + j
							if idx < len(a.roles.list) {
								a.roleCard(c, m, a.roles.list[idx])
							} else {
								ui.Box(c).Grow(1).Basis(0)
							}
						}
					})
				}
			})
		})
	})
}

func (a *app) rolesErrorBanner(c *ui.Context) {
	t := c.Theme()
	ui.Row(c).Padding(8, 12).Gap(8).Radius(rControl).Background(soft(t, t.Danger)).AlignItems(ui.Center).Children(func() {
		ui.Text(c, a.roles.err).FontSize(fsBody).TextColor(t.Danger).Grow(1).Shrink(1)
		if iconButtonSized(c.Key("roles-err-close"), iconClose, L(c).CommonClose(), miniBox(), fsSmall).Clicked() {
			a.roles.err = ""
		}
	})
}

func (a *app) rolesEmptyState(c *ui.Context, m locales.Messages) {
	t := c.Theme()
	ui.Column(c).Padding(32, 0).AlignItems(ui.Center).Children(func() {
		card(c).Width(460).Padding(24).Gap(16).AlignItems(ui.Center).Children(func() {
			tile(c, iconRole, tileLarge(), colors(t).tint, t.Accent)
			ui.Column(c).Gap(6).AlignItems(ui.Center).Children(func() {
				titleText(c, m.RolesEmptyTitle(), fsPage)
				ui.Text(c, m.RolesEmptyNote()).FontSize(fsBody).TextColor(t.TextMuted).LineHeight(1.5).TextAlign(ui.Center).Wrap()
			})
			ui.Row(c).Gap(8).Children(func() {
				if pressable(accentButton(c.Key("roles-empty-presets"), m.RolesImportPresets())).Disabled(a.roles.busy).Clicked() {
					a.importRolePresets(m)
				}
				if pressable(textButton(c.Key("roles-empty-new"), m.RolesNew())).Clicked() {
					a.openRoleEditor(nil)
				}
			})
		})
	})
}

func (a *app) roleCard(c *ui.Context, m locales.Messages, r store.Role) {
	t := c.Theme()
	accent := dataColor(t, r.Color)
	box := card(c.Key("role-card-" + r.ID)).Grow(1).Shrink(1).Basis(0).MinWidth(0).Padding(16).Gap(12)
	box.Children(func() {
		// 顶行：色标工牌头像 + 角色名 + 权限徽标
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Box(c).Size(tileMedium(), tileMedium()).Radius(rControl).Background(soft(t, accent)).Center().Shrink(0).Children(func() {
				ui.Text(c, roleInitial(r.Name)).FontSize(fsTitle).FontWeight(fwBold).TextColor(accent)
			})
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, r.Name).FontSize(fsTitle).FontWeight(fwMedium).SingleLine().Shrink(1).MinWidth(0)
					ui.Spacer(c)
					rolePermBadge(c, m, r.Permission)
				})
				if r.DefaultWorkspaceID != "" {
					if ws := a.workspace(r.DefaultWorkspaceID); ws != nil {
						ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
							ui.Icon(c, iconFolder).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
							ui.Text(c, a.workspaceLabel(m, *ws)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
						})
					}
				}
			})
		})
		// 职责描述
		desc := strings.TrimSpace(r.Description)
		descColor := t.TextMuted
		if desc == "" {
			desc = m.RolesNoDesc()
			descColor = colors(t).faint
		}
		ui.Text(c, desc).FontSize(fsBody).TextColor(descColor).LineHeight(1.5).MaxLines(3).Grow(1)

		hline(c)

		// 底行：Agent + 模型/档位 + 操作按钮
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if r.Agent != "" {
				agentIcon(c, r.Agent, smallIcon())
				ui.Text(c, agentTitle(r.Agent)).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).SingleLine().Shrink(0)
				if modelPart := lark.FormatModelLabel("", r.Model, r.Effort); modelPart != "" {
					ui.Text(c, modelPart).FontSize(fsSmall).TextColor(colors(t).faint).SingleLine().Grow(1).Shrink(1).MinWidth(0)
				} else {
					ui.Spacer(c)
				}
			} else {
				ui.Spacer(c)
			}
			if iconButtonSized(c.Key("role-edit-"+r.ID), iconPencil, m.RolesEditTitle(), compactBox(), smallIcon()).Clicked() {
				copyRole := r
				a.openRoleEditor(&copyRole)
			}
			if iconButtonSized(c.Key("role-dup-"+r.ID), iconCopy, m.RolesDuplicate(), compactBox(), smallIcon()).Clicked() {
				a.duplicateRole(m, r)
			}
			if iconButtonSized(c.Key("role-del-"+r.ID), iconTrash, m.CommonDelete(), compactBox(), smallIcon()).Disabled(a.roles.busy).Clicked() {
				a.deleteRole(r.ID)
			}
		})
	})
}

func (a *app) workspaceLabel(m locales.Messages, w workspace) string {
	proj := a.workspaceProjectTitle(m, w)
	if w.Kind == "main" {
		return proj
	}
	return proj + " / " + w.Name
}

func (a *app) roleEditorDialog(c *ui.Context) {
	t, m := c.Theme(), L(c)
	f := &a.roles.form
	if !f.open {
		return
	}
	ui.Modal(c, &f.open, func() {
		ui.Column(c).Width(sz(480)).Gap(12).Children(func() {
			title := m.RolesNewTitle()
			if f.id != "" {
				title = m.RolesEditTitle()
			}
			titleText(c, title, fsTitle)

			if f.err != "" {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, t.Danger)).Children(func() {
					ui.Text(c, f.err).FontSize(fsSmall).TextColor(t.Danger)
				})
			}

			choices := a.discussionAgentChoices()
			if f.agent != "" && !slices.Contains(choices, f.agent) {
				choices = append(choices, f.agent)
			}
			if len(choices) > 0 && f.agent == "" {
				f.agent = choices[0]
			}

			ui.Column(c).Gap(12).Disabled(f.busy).Children(func() {
				// 名称
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.RolesNameLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					fieldInput(c.Key("role-name"), &f.name, m.RolesNamePlaceholder()).AutoFocus()
				})

				// 色标
				ui.Column(c).Gap(6).Children(func() {
					ui.Text(c, m.RolesColorLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						for i := 0; i < len(lightData); i++ {
							col := dataColor(t, i)
							selected := f.color == i
							dot := ui.Box(c.Key(fmt.Sprintf("role-color-%d", i))).Size(sz(24), sz(24)).Radius(full(sz(24))).Background(col).Center().Role(ui.RoleButton).Focusable()
							if selected {
								dot.Children(func() {
									ui.Icon(c, iconCheck).FontSize(fsSmall).TextColor(white)
								})
							}
							if dot.Clicked() {
								f.color = i
							}
						}
					})
				})

				// Agent 与模型
				if len(choices) > 0 {
					ui.Column(c).Gap(4).Children(func() {
						ui.Text(c, m.RolesAgentLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
						pickerEscaped := a.agentModelPicker(c, agentModelPickerOpts{
							key:       "role-agent-model",
							label:     m.RolesAgentLabel(),
							choices:   choices,
							curAgent:  f.agent,
							curPref:   agentLaunchPref{Model: f.model, ModelLabel: f.modelLabel, Effort: f.effort},
							fullWidth: true,
							hideFast:  true,
							disabled:  f.busy,
							onSelect: func(ag string, pref agentLaunchPref, _, _, _, _ bool) {
								f.agent = ag
								f.model, f.modelLabel, f.effort = pref.Model, pref.ModelLabel, pref.Effort
							},
						})
						if pickerEscaped {
							f.open = true
						}
					})
				}

				// 权限模式
				ui.Column(c).Gap(6).Children(func() {
					ui.Text(c, m.RolesPermLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					segmented(c.Key("role-perm"), &f.permIdx, m.RolesPermLabel(),
						m.RolesPermReadOnly(), m.RolesPermAsk(), m.RolesPermSkip())
					hint := m.RolesPermAskHint()
					switch f.permIdx {
					case 0:
						hint = m.RolesPermReadOnlyHint()
					case 2:
						hint = m.RolesPermSkipHint()
					}
					ui.Text(c, hint).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.5)
				})

				// 职责说明
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.RolesDescLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					fieldArea(c.Key("role-desc"), &f.desc, m.RolesDescPlaceholder(), sz(80))
				})

				// 可选默认工作区
				ui.Column(c).Gap(4).Children(func() {
					ui.Text(c, m.RolesWorkspaceLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					wsChoices := []workspaceChoice{{id: "", value: "", title: m.RolesWorkspaceNone()}}
					for _, p := range a.projects {
						for _, w := range a.byProject[p.ID] {
							wsChoices = append(wsChoices, workspaceChoice{id: w.ID, value: w.ID, title: a.workspaceLabel(m, w)})
						}
					}
					chooseWorkspaceTitle(c.Key("role-ws"), &f.wsID, wsChoices)
				})
			})

			// 底部按钮
			ui.Row(c).Gap(8).Justify(ui.End).Children(func() {
				if pressable(textButton(c.Key("role-cancel"), m.CommonCancel())).Disabled(f.busy).Clicked() {
					f.open = false
				}
				canSave := strings.TrimSpace(f.name) != "" && !f.busy && (f.agent == "" || agent.CanJoinDiscussion(f.agent))
				if pressable(accentButton(c.Key("role-save"), m.CommonSave())).Disabled(!canSave).Clicked() {
					a.saveRoleForm()
				}
			})
		})
	})
}
