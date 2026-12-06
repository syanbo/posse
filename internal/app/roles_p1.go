package app

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/skills"
	"posse/internal/store"
	"posse/locales"
)

type roleDiscovered struct {
	SourceKind string     `json:"sourceKind"`
	SourcePath string     `json:"sourcePath"`
	Role       store.Role `json:"role"`
}

type roleSkillOption struct {
	Name string
	Desc string
}

const maxRoleSkillsUI = 32

func appendUniqueTrimmed(dst []string, raw string) []string {
	v := strings.TrimSpace(raw)
	if v == "" || slices.Contains(dst, v) {
		return dst
	}
	return append(dst, v)
}

// loadRepoRoles 异步扫描指定工作区目录内的仓库级角色定义（.posse/roles、.claude/agents、.cursor/agents）。
func (a *app) loadRepoRoles(wsID string, force bool) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || a.remoteHost() || wsID == "" {
		return
	}
	if owner.roles.repoWSID != wsID {
		owner.roles.repoRoles = nil
		owner.roles.repoLoaded = false
		if owner.roles.modal.sourceFilter == 2 {
			owner.roles.modal.sourceFilter = 0
		}
	} else if !force && owner.roles.repoLoaded {
		return
	}
	owner.roles.repoWSID = wsID
	owner.roles.repoLoaded = false
	owner.roles.repoSeq++
	seq := owner.roles.repoSeq
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		var out struct {
			Roles []roleDiscovered `json:"roles"`
		}
		err := client.Call(ctx, "role.discover", map[string]any{"workspace": wsID}, &out)
		cancel()
		owner.update(func() {
			if owner.roles.repoSeq != seq {
				return
			}
			if err == nil {
				owner.roles.repoLoaded = true
				owner.roles.repoRoles = out.Roles
			} else {
				owner.roles.repoLoaded = false
				owner.roles.repoRoles = nil
			}
			if len(owner.roles.repoRoles) == 0 && owner.roles.modal.sourceFilter == 2 {
				owner.roles.modal.sourceFilter = 0
			}
		})
	}()
}

// ensureRoleSkillOptions 异步扫描本机与当前工作区已安装技能，供角色编辑器「能力与边界」页勾选挂载。
func (a *app) ensureRoleSkillOptions(wsPath string) {
	owner := a.rolesOwner()
	if owner == nil || owner.roles.skillsLoading {
		return
	}
	if owner.roles.skillsLoaded && owner.roles.skillsDir == wsPath {
		return
	}
	owner.roles.skillsLoading = true
	owner.roles.skillsDir = wsPath
	owner.roles.skillsSeq++
	seq := owner.roles.skillsSeq
	h := homeDir
	go func() {
		cat := skills.Scan(skills.Options{Home: h, Dir: wsPath})
		seen := map[string]bool{}
		opts := make([]roleSkillOption, 0, len(cat.Skills))
		for _, sk := range cat.Skills {
			name := strings.TrimSpace(sk.Name)
			if name == "" || seen[strings.ToLower(name)] {
				continue
			}
			seen[strings.ToLower(name)] = true
			opts = append(opts, roleSkillOption{
				Name: name,
				Desc: strings.TrimSpace(sk.Description),
			})
		}
		slices.SortFunc(opts, func(x, y roleSkillOption) int {
			return cmp.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
		})
		owner.update(func() {
			if owner.roles.skillsSeq != seq {
				return
			}
			owner.roles.skillsLoading = false
			owner.roles.skillsLoaded = true
			owner.roles.skillOptions = opts
			owner.invalidateSettingsWindow()
		})
	}()
}

// generateRoleFromPrompt 调用 daemon role.generate，按一句话描述自动填充新建角色表单。
func (a *app) generateRoleFromPrompt(m locales.Messages, locale string) {
	owner := a.rolesOwner()
	f := &owner.roles.form
	prompt := strings.TrimSpace(f.aiPrompt)
	if f.aiBusy || f.busy || owner.c == nil || prompt == "" {
		return
	}
	f.aiBusy = true
	f.aiNotice = ""
	f.err = ""
	formSeq := f.seq
	owner.roles.aiSeq++
	aiSeq := owner.roles.aiSeq
	avail := make([]string, 0, len(owner.roles.skillOptions))
	for _, sk := range owner.roles.skillOptions {
		avail = append(avail, sk.Name)
	}
	lang := strings.TrimSpace(locale)
	if lang == "" {
		lang = "zh-Hans"
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 95*time.Second)
		var out struct {
			Role      store.Role `json:"role"`
			Generator string     `json:"generator"`
		}
		err := client.Call(ctx, "role.generate", map[string]any{
			"prompt":          prompt,
			"availableSkills": avail,
			"locale":          lang,
		}, &out)
		cancel()
		owner.update(func() {
			if owner.roles.aiSeq != aiSeq || owner.roles.form.seq != formSeq || !owner.roles.modal.open || !owner.roles.modal.editing {
				return
			}
			owner.roles.form.aiBusy = false
			if err != nil {
				owner.roles.form.err = errtext.Text(err)
				owner.invalidateSettingsWindow()
				return
			}
			r := out.Role
			if r.Name != "" {
				owner.roles.form.name = r.Name
			}
			if r.Description != "" {
				owner.roles.form.desc = r.Description
			}
			if r.Agent != "" {
				owner.roles.form.agent = r.Agent
				owner.roles.form.model, owner.roles.form.modelLabel, owner.roles.form.effort = "", "", ""
				owner.roles.form.modelDirty = true
				owner.ensureAgentModels(r.Agent, false)
			}
			owner.roles.form.permIdx = rolePermIndex(r.Permission)
			owner.roles.form.color = store.NormalizeRoleColor(r.Color)
			owner.roles.form.skills = slices.Clone(r.Skills)
			owner.roles.form.writePaths = slices.Clone(r.WritePaths)
			owner.roles.form.aiNotice = m.RolesAIGenDone()
			owner.invalidateSettingsWindow()
		})
	}()
}

// importRepoRole 将仓库发现的角色转存到本机全局角色库；若发生同名冲突则打开编辑态预填内容供用户改名保存。
func (a *app) importRepoRole(m locales.Messages, dr roleDiscovered) {
	owner := a.rolesOwner()
	if owner.roles.busy || owner.roles.form.busy || owner.c == nil {
		return
	}
	owner.roles.busy = true
	owner.roles.err = ""
	r := dr.Role
	params := map[string]any{
		"name":           strings.TrimSpace(r.Name),
		"description":    strings.TrimSpace(r.Description),
		"agent":          r.Agent,
		"model":          r.Model,
		"effort":         r.Effort,
		"permission":     r.Permission,
		"color":          store.NormalizeRoleColor(r.Color),
		"skills":         slices.Clone(r.Skills),
		"writePaths":     slices.Clone(r.WritePaths),
		"readOnlyHosts":  slices.Clone(r.ReadOnlyHosts),
		"trustedScripts": slices.Clone(r.TrustedScripts),
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var saved store.Role
		err := client.Call(ctx, "role.save", params, &saved)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				// 同名冲突或模型校验不通过时，若用户仍在列表页则预填进编辑态供微调；已关闭或正在编辑其他角色时仅记错误
				if owner.roles.modal.open && !owner.roles.modal.editing {
					copyRole := dr.Role
					copyRole.ID = ""
					owner.openRoleEditor(&copyRole)
					owner.roles.form.err = errtext.Text(err)
				} else {
					owner.roles.err = errtext.Text(err)
				}
				owner.invalidateSettingsWindow()
				return
			}
			if saved.ID != "" && !slices.ContainsFunc(owner.roles.list, func(x store.Role) bool { return x.ID == saved.ID }) {
				owner.roles.list = append(owner.roles.list, saved)
			}
			owner.roles.notice = m.RolesRepoImported(saved.Name)
			owner.roles.noticeUntil = time.Now().Add(4 * time.Second)
			owner.loadRoles()
			owner.refresh()
			owner.invalidateSettingsWindow()
		})
	}()
}

func filterDiscoveredRoles(roles []roleDiscovered, search string, permFilter int) []roleDiscovered {
	q := strings.ToLower(strings.TrimSpace(search))
	out := make([]roleDiscovered, 0, len(roles))
	for _, dr := range roles {
		r := dr.Role
		switch permFilter {
		case 1:
			if r.Permission != store.RolePermReadOnly {
				continue
			}
		case 2:
			if r.Permission != store.RolePermAsk {
				continue
			}
		case 3:
			if r.Permission != store.RolePermSkip {
				continue
			}
		}
		if q != "" {
			match := strings.Contains(strings.ToLower(r.Name), q) ||
				strings.Contains(strings.ToLower(r.Description), q) ||
				strings.Contains(strings.ToLower(dr.SourcePath), q) ||
				strings.Contains(strings.ToLower(r.Agent), q) ||
				slices.ContainsFunc(r.Skills, func(s string) bool { return strings.Contains(strings.ToLower(s), q) })
			if !match {
				continue
			}
		}
		out = append(out, dr)
	}
	return out
}

// roleRepoCard 渲染从仓库 .claude/agents、.cursor/agents、.posse/roles 自动发现的角色卡。
func (a *app) roleRepoCard(c *ui.Context, m locales.Messages, dr roleDiscovered) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	r := dr.Role
	box := ui.Column(c.Key("rm-repo-" + dr.SourcePath)).MinWidth(0).Padding(12).Gap(8).Radius(rControl).Background(p.fill)
	box.Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Children(func() {
			owner.roleAvatar(c, r, tileMedium())
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, r.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Shrink(1).MinWidth(0)
					ui.Spacer(c)
					ui.Box(c).Padding(2, 6).Radius(rSmall).Background(soft(t, p.sky)).Shrink(0).Children(func() {
						ui.Text(c, m.RolesRepoBadge()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(p.sky).SingleLine()
					})
					rolePermBadge(c, m, r.Permission)
				})
				ui.Text(c, dr.SourcePath).FontSize(fsSmall).Font(monoFont).TextColor(p.faint).SingleLine().Shrink(1).MinWidth(0).Tooltip(dr.SourcePath)
			})
		})

		desc := strings.TrimSpace(r.Description)
		descColor := t.TextMuted
		if desc == "" {
			desc = m.RolesNoDesc()
			descColor = p.faint
		}
		ui.Text(c, desc).FontSize(fsSmall).TextColor(descColor).LineHeight(1.45).MaxLines(2).Grow(1)

		if len(r.Skills) > 0 || (r.Permission != store.RolePermReadOnly && len(r.WritePaths) > 0) {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Wrap().Children(func() {
				if len(r.Skills) > 0 {
					ui.Row(c).Padding(2, 6).Gap(4).Radius(rSmall).Background(p.wash).AlignItems(ui.Center).Shrink(0).Children(func() {
						ui.Icon(c, iconSkill).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, m.RolesSkillsBadge(len(r.Skills))).FontSize(fsSmall).TextColor(t.TextMuted).FontFeatures("tnum").SingleLine()
					})
				}
				if r.Permission != store.RolePermReadOnly && len(r.WritePaths) > 0 {
					ui.Row(c).Padding(2, 6).Gap(4).Radius(rSmall).Background(p.wash).AlignItems(ui.Center).Shrink(0).Children(func() {
						ui.Icon(c, iconFolder).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, m.RolesPathsScopedBadge()).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
					})
				}
			})
		}

		hline(c)

		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if r.Agent != "" {
				agentIcon(c, r.Agent, smallIcon())
				ui.Text(c, agentTitle(r.Agent)).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).SingleLine().Shrink(0)
			} else {
				ui.Text(c, m.CommonDefault()).FontSize(fsSmall).TextColor(p.faint).SingleLine().Shrink(0)
			}
			ui.Spacer(c)
			disabled := owner.roles.busy || owner.roles.form.busy
			if iconButtonSized(c.Key("rm-repo-edit-"+dr.SourcePath), iconPencil, m.RolesEditTitle(), compactBox(), smallIcon()).Disabled(disabled).Clicked() {
				copyRole := dr.Role
				copyRole.ID = ""
				owner.openRoleEditor(&copyRole)
			}
			if pressable(compactButton(c.Key("rm-repo-import-"+dr.SourcePath), m.RolesRepoImport())).Disabled(disabled).Clicked() {
				owner.importRepoRole(m, dr)
			}
		})
	})
}

// roleEditorCapabilitiesTab 渲染角色编辑器「能力与边界」页：挂载 Skills、文件可写路径、只读主机与受信脚本。
func (a *app) roleEditorCapabilitiesTab(c *ui.Context, m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	var wsPath string
	if targetWS := owner.roleLaunchTargetWorkspace(&owner.roles.modal, store.Role{DefaultWorkspaceID: f.wsID}); targetWS != nil {
		wsPath = targetWS.Path
	}
	owner.ensureRoleSkillOptions(wsPath)

	ui.Column(c).Gap(16).Disabled(f.busy || f.aiBusy).Children(func() {
		// 1. 挂载本机技能
		ui.Column(c).Gap(6).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, m.RolesSkillsLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				ui.Spacer(c)
				ui.Text(c, m.RolesSkillsSelectedCount(len(f.skills))).FontSize(fsSmall).TextColor(p.faint).FontFeatures("tnum")
			})

			// 合并已安装技能与当前角色已保存但本机暂未扫到的技能，避免编辑时静默丢失
			opts := make([]roleSkillOption, 0, len(owner.roles.skillOptions)+len(f.skills))
			seen := map[string]bool{}
			for _, sk := range owner.roles.skillOptions {
				seen[strings.ToLower(sk.Name)] = true
				opts = append(opts, sk)
			}
			for _, mounted := range f.skills {
				if !seen[strings.ToLower(mounted)] {
					seen[strings.ToLower(mounted)] = true
					opts = append(opts, roleSkillOption{Name: mounted})
				}
			}

			if len(opts) > 6 || f.skillSearch != "" {
				fieldInput(c.Key("role-skill-search"), &f.skillSearch, m.RolesSkillsSearchPlaceholder())
			}

			q := strings.ToLower(strings.TrimSpace(f.skillSearch))
			var filtered []roleSkillOption
			for _, opt := range opts {
				if q != "" && !strings.Contains(strings.ToLower(opt.Name), q) && !strings.Contains(strings.ToLower(opt.Desc), q) {
					continue
				}
				filtered = append(filtered, opt)
			}

			if len(filtered) == 0 {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(p.fill).Children(func() {
					ui.Text(c, m.RolesSkillsEmpty()).FontSize(fsSmall).TextColor(p.faint)
				})
			} else {
				ui.Grid(c.Key("role-skills-grid")).Columns(2).Gap(8).AlignItems(ui.Stretch).Children(func() {
					for _, opt := range filtered {
						mounted := slices.ContainsFunc(f.skills, func(s string) bool { return strings.EqualFold(s, opt.Name) })
						atLimit := !mounted && len(f.skills) >= maxRoleSkillsUI
						bg := p.fill
						if mounted {
							bg = p.tint
						}
						cell := ui.Row(c.Key("role-sk-"+opt.Name)).MinWidth(0).Padding(8, 12).Gap(8).Radius(rControl).
							AlignItems(ui.Center).Background(bg).Role(ui.RoleCheckBox).Label(opt.Name).Checked(mounted).Disabled(atLimit).Focusable()
						if !mounted && !atLimit && cell.Hovered() {
							cell.Background(p.fillHi)
						}
						cell.Children(func() {
							roleSelectDot(c, mounted)
							ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
								ui.Text(c, opt.Name).FontSize(fsSmall).FontWeight(fwMedium).SingleLine().Shrink(1).MinWidth(0)
								if opt.Desc != "" {
									ui.Text(c, opt.Desc).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0).Tooltip(opt.Desc)
								}
							})
						})
						if cell.Clicked() {
							if mounted {
								f.skills = slices.DeleteFunc(f.skills, func(s string) bool { return strings.EqualFold(s, opt.Name) })
							} else if len(f.skills) < maxRoleSkillsUI {
								f.skills = append(f.skills, opt.Name)
							}
						}
					}
				})
			}
		})

		// 2. 文件可写范围（仅非只读模式生效）
		if f.permIdx == 0 {
			ui.Column(c).Gap(4).Children(func() {
				ui.Text(c, m.RolesWritePathsLabel()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(p.fill).Children(func() {
					ui.Text(c, m.RolesWritePathsReadOnlyHint()).FontSize(fsSmall).TextColor(p.faint)
				})
			})
		} else {
			ui.Column(c).Gap(6).Children(func() {
				roleChipListField(c, m, "role-wpath", m.RolesWritePathsLabel(), m.RolesWritePathsPlaceholder(), m.RolesWritePathsEmptyHint(), &f.writePaths, &f.newWritePath)
				hintCol := p.faint
				if f.agent == "codex" || f.agent == "grok" {
					hintCol = p.honey
				}
				ui.Text(c, m.RolesWritePathsEngineHint()).FontSize(fsSmall).TextColor(hintCol).LineHeight(1.4)
			})
		}

		// 3. 只读主机白名单 & 受信脚本（透出后端已有字段）
		roleChipListField(c, m, "role-host", m.RolesReadOnlyHostsLabel(), m.RolesReadOnlyHostsPlaceholder(), "", &f.readOnlyHosts, &f.newHost)
		roleChipListField(c, m, "role-script", m.RolesTrustedScriptsLabel(), m.RolesTrustedScriptsPlaceholder(), "", &f.trustedScripts, &f.newScript)
	})
}

func roleChipListField(c *ui.Context, m locales.Messages, key, label, placeholder, emptyHint string, items *[]string, draft *string) {
	t, p := c.Theme(), colors(c.Theme())
	ui.Column(c).Gap(6).Children(func() {
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
		if len(*items) > 0 {
			ui.Row(c).Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
				for i, item := range *items {
					idx := i
					ui.Row(c.Key(key+"-chip-"+item)).Padding(2, 4, 2, 8).Gap(4).Radius(rSmall).Background(p.fill).AlignItems(ui.Center).Shrink(1).MinWidth(0).Tooltip(item).Children(func() {
						ui.Text(c, item).FontSize(fsSmall).Font(monoFont).SingleLine().Shrink(1).MinWidth(0)
						if iconButtonSized(c.Key(key+"-rm-"+item), iconClose, m.RolesChipRemove(), miniBox(), fsSmall).Shrink(0).Clicked() {
							*items = slices.Delete(*items, idx, idx+1)
						}
					})
				}
			})
		} else if emptyHint != "" {
			ui.Text(c, emptyHint).FontSize(fsSmall).TextColor(p.faint)
		}
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			var in ui.Element
			ui.Box(c).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				in = fieldInput(c.Key(key+"-in"), draft, placeholder)
			})
			add := func() {
				v := strings.TrimSpace(*draft)
				if v == "" {
					return
				}
				if !slices.Contains(*items, v) {
					*items = append(*items, v)
				}
				*draft = ""
			}
			if in.Submitted() {
				add()
			}
			if pressable(textButton(c.Key(key+"-add"), m.RolesChipAdd())).Disabled(strings.TrimSpace(*draft) == "").Clicked() {
				add()
			}
		})
	})
}

// roleAIGenerateBar 在新建角色基础页顶部提供「一句话 AI 生成」轻量输入栏。
func (a *app) roleAIGenerateBar(c *ui.Context, m locales.Messages, f *roleFormState) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	var wsPath string
	if targetWS := owner.roleLaunchTargetWorkspace(&owner.roles.modal, store.Role{DefaultWorkspaceID: f.wsID}); targetWS != nil {
		wsPath = targetWS.Path
	}
	owner.ensureRoleSkillOptions(wsPath)

	ui.Column(c).Padding(12).Gap(6).Radius(rControl).Background(p.tint).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			var in ui.Element
			ui.Box(c).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				in = fieldInput(c.Key("role-ai-prompt"), &f.aiPrompt, m.RolesAIGenPlaceholder())
			})
			if in.Submitted() && strings.TrimSpace(f.aiPrompt) != "" && !f.aiBusy {
				owner.generateRoleFromPrompt(m, c.Locale())
			}
			btnLabel := m.RolesAIGenAction()
			if f.aiBusy {
				btnLabel = m.RolesAIGenRunning()
			}
			canGen := strings.TrimSpace(f.aiPrompt) != "" && !f.aiBusy && !f.busy && owner.c != nil
			if pressable(accentButton(c.Key("role-ai-run"), btnLabel)).Disabled(!canGen).Clicked() {
				owner.generateRoleFromPrompt(m, c.Locale())
			}
		})
		if f.aiNotice != "" {
			ui.Text(c, f.aiNotice).FontSize(fsSmall).TextColor(t.TextMuted)
		}
	})
}

func roleFilterMatchesText(r store.Role, q string) bool {
	return strings.Contains(strings.ToLower(r.Name), q) ||
		strings.Contains(strings.ToLower(r.Description), q) ||
		strings.Contains(strings.ToLower(r.Agent), q) ||
		strings.Contains(strings.ToLower(agentTitle(r.Agent)), q) ||
		strings.Contains(strings.ToLower(r.Model), q) ||
		slices.ContainsFunc(r.Skills, func(s string) bool { return strings.Contains(strings.ToLower(s), q) })
}

// isAgentAvailableForRole 检查引擎名是否在当前角色编辑器的合法选项中。
func isAgentAvailableForRole(ag string) bool {
	return ag == "" || agent.CanJoinDiscussion(ag)
}
