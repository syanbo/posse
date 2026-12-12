package app

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/skills"
	"posse/internal/store"
	"posse/locales"
)

type roleDiscovered struct {
	SourceKind string    `json:"sourceKind"`
	SourcePath string    `json:"sourcePath"`
	Role       store.Bot `json:"role"`
	Soul       string    `json:"soul,omitempty"`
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
		err := client.Call(ctx, "bot.discover", map[string]any{"workspace": wsID}, &out)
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
			owner.invalidateRolesWindow()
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
			owner.invalidateAllWindows()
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
			Role      store.Bot `json:"role"`
			Soul      string    `json:"soul"`
			Generator string    `json:"generator"`
		}
		err := client.Call(ctx, "bot.generate", map[string]any{
			"prompt":          prompt,
			"availableSkills": avail,
			"locale":          lang,
		}, &out)
		cancel()
		owner.update(func() {
			if owner.roles.aiSeq != aiSeq || owner.roles.form.seq != formSeq || !owner.rolesWindowOpen() || owner.rolesWin.selectedBotID != roleDraftID {
				return
			}
			owner.roles.form.aiBusy = false
			if err != nil {
				owner.roles.form.err = errtext.Text(err)
				owner.invalidateRolesWindow()
				return
			}
			r := out.Role
			if r.Name != "" {
				owner.roles.form.name = r.Name
			}
			if r.Description != "" {
				owner.roles.form.desc = r.Description
			}
			if strings.TrimSpace(out.Soul) != "" {
				owner.roles.form.soul = out.Soul
				owner.roles.form.soulDirty = true
				owner.rolesWin.docTab = 0
			}
			if r.Agent != "" {
				owner.roles.form.agent = r.Agent
				owner.roles.form.model, owner.roles.form.modelLabel, owner.roles.form.effort = "", "", ""
				owner.roles.form.modelDirty = true
				owner.ensureAgentModels(r.Agent, false)
			}
			owner.roles.form.permIdx = rolePermIndex(r.Permission)
			owner.roles.form.color = store.NormalizeBotColor(r.Color)
			owner.roles.form.skills = slices.Clone(r.Skills)
			owner.roles.form.writePaths = slices.Clone(r.WritePaths)
			owner.roles.form.aiNotice = m.BotsAIGenDone()
			owner.invalidateRolesWindow()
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
		"color":          store.NormalizeBotColor(r.Color),
		"skills":         slices.Clone(r.Skills),
		"writePaths":     slices.Clone(r.WritePaths),
		"readOnlyHosts":  slices.Clone(r.ReadOnlyHosts),
		"trustedScripts": slices.Clone(r.TrustedScripts),
	}
	if strings.TrimSpace(dr.Soul) != "" {
		params["soul"] = dr.Soul
	}
	client := owner.c
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		var saved store.Bot
		err := client.Call(ctx, "bot.save", params, &saved)
		cancel()
		owner.update(func() {
			owner.roles.busy = false
			if err != nil {
				// 同名冲突或模型校验不通过时，预填进新建草稿供用户改名后保存
				if owner.rolesWindowOpen() {
					copyRole := dr.Role
					copyRole.ID = ""
					owner.startNewRoleDraftWithPrefill(&copyRole, dr.Soul)
					owner.roles.form.err = errtext.Text(err)
				} else {
					owner.roles.err = errtext.Text(err)
				}
				owner.invalidateAllWindows()
				return
			}
			if saved.ID != "" && !slices.ContainsFunc(owner.roles.list, func(x store.Bot) bool { return x.ID == saved.ID }) {
				owner.roles.list = append(owner.roles.list, saved)
			}
			owner.roles.notice = m.BotsRepoImported(saved.Name)
			owner.roles.noticeUntil = time.Now().Add(4 * time.Second)
			if owner.rolesWindowOpen() && saved.ID != "" {
				owner.rolesWin.tab = 0
				owner.selectRoleInWindow(saved.ID)
			}
			owner.loadRoles()
			owner.refresh()
			owner.invalidateAllWindows()
		})
	}()
}

// roleFormWorkspacePath 返回当前角色表单关联工作区（默认工作区优先，其次主窗口当前工作区）的路径，用于技能扫描。
func (a *app) roleFormWorkspacePath(wsID string) string {
	owner := a.rolesOwner()
	if wsID != "" {
		if w := owner.workspace(wsID); w != nil {
			return w.Path
		}
	}
	if w := owner.workspace(owner.selected); w != nil {
		return w.Path
	}
	return ""
}

// roleEditorCapabilitiesTab 渲染角色编辑器「能力与边界」页：挂载 Skills、文件可写路径、只读主机与受信脚本。
func (a *app) roleEditorCapabilitiesTab(m locales.Messages, f *roleFormState) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	owner.ensureRoleSkillOptions(owner.roleFormWorkspacePath(f.wsID))

	ui.Column().Style(style.Gap(16)).Disabled(f.busy || f.aiBusy).Children(func() {
		// 1. 挂载本机技能
		ui.Column().Style(style.Gap(6)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(m.BotsSkillsLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				ui.Spacer()
				// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.BotsSkillsSelectedCount(len(f.skills))).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.FontFeatures("tnum"))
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
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				fieldInput(&f.skillSearch, m.BotsSkillsSearchPlaceholder())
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
				// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(p.fill)).Children(func() {
					// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.BotsSkillsEmpty()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
				})
			} else {
				ui.Box().Key("role-skills-grid").Style(style.Columns(style.Repeat(2, style.Fr(1))), style.Gap(8), style.Align(style.Stretch)).Children(func() {
					for _, opt := range filtered {
						mounted := slices.ContainsFunc(f.skills, func(s string) bool { return strings.EqualFold(s, opt.Name) })
						atLimit := !mounted && len(f.skills) >= maxRoleSkillsUI
						bg := p.fill
						if mounted {
							bg = p.tint
						}
						// TODO(mygo 1.0): .Background(bg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						cell := ui.Row().Key("role-sk-"+opt.Name).Style(style.MinWidth(0), style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.Background(bg)).Role(ui.RoleCheckBox).Label(opt.Name).Checked(mounted).Disabled(atLimit).Focusable()
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if !mounted && !atLimit && cell.Hovered() {
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							cell.Background(p.fillHi)
						}
						cell.Children(func() {
							roleSelectDot(mounted)
							ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
								ui.Text(opt.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
								if opt.Desc != "" {
									ui.Text(opt.Desc).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(opt.Desc)
								}
							})
						})
						// TODO(mygo 1.0): this handler changes f.skills, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						cell.OnClick(func() {
							if mounted {
								f.skills = slices.DeleteFunc(f.skills, func(s string) bool { return strings.EqualFold(s, opt.Name) })
							} else if len(f.skills) < maxRoleSkillsUI {
								f.skills = append(f.skills, opt.Name)
							}
						})
					}
				})
			}
		})

		// 2. 文件可写范围（仅非只读模式生效）
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if f.permIdx == 0 {
			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.Text(m.BotsWritePathsLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(p.fill)).Children(func() {
					// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.BotsWritePathsReadOnlyHint()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
				})
			})
		} else {
			ui.Column().Style(style.Gap(6)).Children(func() {
				roleChipListField(m, "role-wpath", m.BotsWritePathsLabel(), m.BotsWritePathsPlaceholder(), m.BotsWritePathsEmptyHint(), &f.writePaths, &f.newWritePath)
				hintCol := p.faint
				if f.agent == "codex" || f.agent == "grok" {
					hintCol = p.honey
				}
				// TODO(mygo 1.0): .TextColor(hintCol) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.BotsWritePathsEngineHint()).Style(style.FontSize(fsSmall), style.TextColor(hintCol), style.LineHeight(1.4))
			})
		}

		// 3. 只读主机白名单 & 受信脚本（透出后端已有字段）
		roleChipListField(m, "role-host", m.BotsReadOnlyHostsLabel(), m.BotsReadOnlyHostsPlaceholder(), "", &f.readOnlyHosts, &f.newHost)
		roleChipListField(m, "role-script", m.BotsTrustedScriptsLabel(), m.BotsTrustedScriptsPlaceholder(), "", &f.trustedScripts, &f.newScript)
	})
}

func roleChipListField(m locales.Messages, key, label, placeholder, emptyHint string, items *[]string, draft *string) {
	c := ui.Current()
	t, p := c.Theme(), colors(c.Theme())
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(*items) > 0 {
			ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
				for i, item := range *items {
					idx := i
					// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().Key(key+"-chip-"+item).Style(style.Padding(2, 4, 2, 8), style.Gap(4), style.Radius(rSmall), style.Background(p.fill), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Tooltip(item).Children(func() {
						ui.Text(item).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
						// TODO(mygo 1.0): this handler changes *items, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
						// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
						iconButtonSized(iconClose, m.BotsChipRemove(), miniBox(), fsSmall).Style(style.NoShrink(true)).OnClick(func() {
							*items = slices.Delete(*items, idx, idx+1)
						})
					})
				}
			})
		} else if emptyHint != "" {
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(emptyHint).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			var in ui.Element
			ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				in = fieldInput(draft, placeholder)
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
			in.OnSubmit(func() {
				add()
			})
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.BotsChipAdd())).Disabled(strings.TrimSpace(*draft) == "").OnClick(func() {
				add()
			})
		})
	})
}
