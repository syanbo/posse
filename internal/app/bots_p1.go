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

// roleSkillOptionsMerged 合并本机扫描技能与当前角色已保存但暂未扫到的技能，避免编辑时静默丢失，
// 并返回按小写名称索引的描述表，供内联胶囊与选择弹窗共用。
func (a *app) roleSkillOptionsMerged(f *roleFormState) ([]roleSkillOption, map[string]string) {
	owner := a.rolesOwner()
	opts := make([]roleSkillOption, 0, len(owner.roles.skillOptions)+len(f.skills))
	descByName := make(map[string]string, len(owner.roles.skillOptions))
	seen := make(map[string]bool, len(owner.roles.skillOptions)+len(f.skills))
	for _, sk := range owner.roles.skillOptions {
		low := strings.ToLower(sk.Name)
		seen[low] = true
		descByName[low] = sk.Desc
		opts = append(opts, sk)
	}
	for _, mounted := range f.skills {
		low := strings.ToLower(mounted)
		if !seen[low] {
			seen[low] = true
			opts = append(opts, roleSkillOption{Name: mounted})
		}
	}
	return opts, descByName
}

// openRoleSkillPicker 打开角色技能多选弹窗，清空上次搜索词并聚焦搜索框。
func (a *app) openRoleSkillPicker() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.ensureRoleSkillOptions(owner.roleFormWorkspacePath(owner.roles.form.wsID))
	owner.roles.form.skillSearch = ""
	owner.rolesWin.skillPickerOpen = true
	owner.rolesWin.skillPickerFocus = true
	// 打开弹窗时固定置顶快照，勾选或取消勾选时列表项不再原地跳行。
	owner.rolesWin.skillPickerInitial = slices.Clone(owner.roles.form.skills)
	owner.markRolesDirty()
	owner.invalidateRolesWindow()
}

// roleSkillPickerDialog 渲染独立角色窗口的技能多选浮层（顶部搜索 + 已挂载置顶单列滚动列表 + 清空/完成底栏）。
func (a *app) roleSkillPickerDialog() {
	c := ui.Current()
	owner := a.rolesOwner()
	rw := &owner.rolesWin
	f := &owner.roles.form
	openSig := owner.dialogOpenCondSig(func() bool {
		owner.sigs.rolesSig().Get()
		return rw.skillPickerOpen
	}, func() {
		rw.skillPickerOpen = false
		rw.skillPickerFocus = false
	})
	anchoredDialog(openSig, 0.11, func(panel ui.Element) {
		panel.Key("role-skill-picker")
		listScroll := ui.NewScrollState()
		searchSig := ui.NewSignal(f.skillSearch)
		searchRev := ui.NewSignal(uint64(0))
		bumpSearch := func() { searchRev.Update(func(n uint64) uint64 { return n + 1 }) }
		var in *ui.TextInputElement

		ui.Watch(owner.sigs.rolesSig().Get, func(_, _ uint64) {
			if !rw.skillPickerOpen {
				return
			}
			if searchSig.Peek() != f.skillSearch {
				searchSig.Set(f.skillSearch)
				bumpSearch()
			}
			if rw.skillPickerFocus && in != nil {
				rw.skillPickerFocus = false
				in.Focus()
			}
		})

		m := L()
		ui.Column().Style(style.Width(sz(460)), style.MaxWidth(style.Percent(100)), style.Shrink(1), style.MinHeight(0), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				titleText(m.BotsSkillsLabel(), fsTitle)
				ui.Spacer()
				iconButtonSized(iconClose, m.CommonClose(), miniBox(), fsSmall).OnClick(func() {
					openSig.Set(false)
				})
			})

			in = fieldBox(searchSig, &f.skillSearch, m.BotsSkillsSearchPlaceholder(), 0, 0, false, nil)
			in.Key("role-skill-search")
			in.OnChange(func() {
				f.skillSearch = searchSig.Peek()
				bumpSearch()
			})
			in.AutoFocus()
			rw.skillPickerFocus = false

			ui.Dynamic(func() {
				owner.sigs.rolesSig().Get()
				searchRev.Get()
				if !rw.skillPickerOpen {
					return
				}
				p, m := colors(currentTheme(c)), L()
				opts, _ := owner.roleSkillOptionsMerged(f)
				q := strings.ToLower(strings.TrimSpace(f.skillSearch))
				filtered := make([]roleSkillOption, 0, len(opts))
				for _, opt := range opts {
					if q != "" && !strings.Contains(strings.ToLower(opt.Name), q) && !strings.Contains(strings.ToLower(opt.Desc), q) {
						continue
					}
					filtered = append(filtered, opt)
				}
				// 未输入筛选词时按打开弹窗时的已挂载快照置顶，避免点击勾选时行跳动。
				if q == "" && len(rw.skillPickerInitial) > 0 {
					slices.SortStableFunc(filtered, func(a, b roleSkillOption) int {
						am := slices.ContainsFunc(rw.skillPickerInitial, func(s string) bool { return strings.EqualFold(s, a.Name) })
						bm := slices.ContainsFunc(rw.skillPickerInitial, func(s string) bool { return strings.EqualFold(s, b.Name) })
						if am != bm {
							if am {
								return -1
							}
							return 1
						}
						return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
					})
				}

				ui.ScrollView().Key("role-skill-picker-list").TrackScroll(listScroll).Style(style.Shrink(1), style.MinHeight(0), style.MaxHeight(func() float32 {
					wh := c.Size().Get().Height
					return max(sz(160), min(sz(340), wh-sz(240)))
				})).Children(func() {
					ui.Column().Style(style.Gap(4)).Children(func() {
						if len(opts) == 0 {
							ui.Text(m.BotsSkillsEmpty()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 8))
							return
						}
						if len(filtered) == 0 {
							ui.Text(m.BotsSkillsNoMatches()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 8))
							return
						}
						for _, opt := range filtered {
							opt := opt
							mounted := slices.ContainsFunc(f.skills, func(s string) bool { return strings.EqualFold(s, opt.Name) })
							atLimit := !mounted && len(f.skills) >= maxRoleSkillsUI
							row := ui.Row().Key("role-sk-"+opt.Name).Style(style.Padding(6, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), hoverColorTransition).Role(ui.RoleCheckBox).Label(opt.Name).Checked(mounted).Disabled(atLimit).Focusable()
							if mounted {
								row.Style(style.Background(p.tint))
							} else {
								row.Style(style.Background(style.Transparent), style.Hover(style.Background(p.wash)))
							}
							row.Children(func() {
								boxBg := p.fill
								if mounted {
									boxBg = style.Palette.Accent
								}
								ui.Box().Style(style.Width(sz(16)), style.Height(sz(16)), style.Radius(rSmall), style.Background(boxBg), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
									if mounted {
										ui.Icon(iconCheck).Style(style.FontSize(fsSmall), style.TextColor(white))
									}
								})
								ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
									ui.Text(opt.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
									if desc := strings.TrimSpace(opt.Desc); desc != "" {
										ui.Text(desc).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true)).Tooltip(desc)
									}
								})
							})
							row.OnClick(func() {
								if mounted {
									f.skills = slices.DeleteFunc(f.skills, func(s string) bool { return strings.EqualFold(s, opt.Name) })
								} else if len(f.skills) < maxRoleSkillsUI {
									f.skills = append(f.skills, opt.Name)
								}
								owner.markRolesDirty()
								owner.invalidateRolesWindow()
							})
						}
					})
				})

				ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Padding(4, 0, 0, 0), style.NoShrink(true)).Children(func() {
					if len(f.skills) > 0 {
						pressable(textButton(m.BotsSkillsClear())).OnClick(func() {
							f.skills = nil
							owner.markRolesDirty()
							owner.invalidateRolesWindow()
						})
					}
					ui.Spacer()
					ui.Text(m.BotsSkillsSelectedCount(len(f.skills))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.FontFeatures("tnum"), style.SingleLine(true))
					pressable(accentButton(m.BotsSkillsDone())).OnClick(func() {
						openSig.Set(false)
					})
				})
			})
		})
	})
}

// roleEditorCapabilitiesTab 渲染角色编辑器「能力与边界」页：挂载 Skills、文件可写路径、只读主机与受信脚本。
func (a *app) roleEditorCapabilitiesTab(m locales.Messages, f *roleFormState) {
	c := ui.Current()
	owner := a.rolesOwner()
	p := colors(currentTheme(c))
	owner.ensureRoleSkillOptions(owner.roleFormWorkspacePath(f.wsID))

	ui.Column().Style(style.Gap(16)).Disabled(f.busy || f.aiBusy).Children(func() {
		// 1. 挂载本机技能：表单内仅展示已挂载胶囊（支持一键移除），点「选择技能」在紧凑多选浮层中搜索勾选。
		ui.Column().Style(style.Gap(6)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(m.BotsSkillsLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				if len(f.skills) > 0 {
					ui.Text(m.BotsSkillsSelectedCount(len(f.skills))).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.FontFeatures("tnum"))
				}
				ui.Spacer()
				pickBtn := ui.Row().Key("role-skills-pick").Style(
					style.Padding(4, 8), style.Gap(4), style.Radius(rControl), style.Align(style.Center),
					style.Background(p.fill), style.Hover(style.Background(p.fillHi)), hoverColorTransition,
				).Role(ui.RoleButton).Label(m.BotsSkillsPick()).Focusable()
				pressable(pickBtn)
				pickBtn.Children(func() {
					ui.Icon(iconPlus).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					ui.Text(m.BotsSkillsPick()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				})
				pickBtn.OnClick(func() {
					owner.openRoleSkillPicker()
				})
			})

			_, descByName := owner.roleSkillOptionsMerged(f)
			if len(f.skills) > 0 {
				ui.Row().Key("role-skills-chips").Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					for i, name := range f.skills {
						idx, skillName := i, name
						tip := skillName
						if d := strings.TrimSpace(descByName[strings.ToLower(skillName)]); d != "" {
							tip = skillName + "\n" + d
						}
						ui.Row().Key("role-sk-chip-"+skillName).Style(style.Padding(2, 4, 2, 8), style.Gap(4), style.Radius(rSmall), style.Background(p.fill), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Tooltip(tip).Children(func() {
							ui.Text(skillName).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
							iconButtonSized(iconClose, m.BotsChipRemove(), miniBox(), fsSmall).Style(style.NoShrink(true)).OnClick(func() {
								f.skills = slices.Delete(f.skills, idx, idx+1)
								owner.markRolesDirty()
							})
						})
					}
				})
			} else {
				ui.Text(m.BotsSkillsEmptyHint()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
			}
		})

		// 2. 文件可写范围（仅非只读模式生效）
		if f.permIdx == 0 {
			ui.Column().Style(style.Gap(4)).Children(func() {
				ui.Text(m.BotsWritePathsLabel()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(p.fill)).Children(func() {
					ui.Text(m.BotsWritePathsReadOnlyHint()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
				})
			})
		} else {
			ui.Column().Style(style.Gap(6)).Children(func() {
				roleChipListField(m, "role-wpath", m.BotsWritePathsLabel(), m.BotsWritePathsPlaceholder(), m.BotsWritePathsEmptyHint(), &f.writePaths, &f.newWritePath, owner.markRolesDirty)
				hintCol := p.faint
				if f.agent == "codex" || f.agent == "grok" || f.agent == "opencode" {
					hintCol = p.honey
				}
				ui.Text(m.BotsWritePathsEngineHint()).Style(style.FontSize(fsSmall), style.TextColor(hintCol), style.LineHeight(1.4))
			})
		}

		// 3. 只读主机白名单 & 受信脚本（透出后端已有字段）
		roleChipListField(m, "role-host", m.BotsReadOnlyHostsLabel(), m.BotsReadOnlyHostsPlaceholder(), "", &f.readOnlyHosts, &f.newHost, owner.markRolesDirty)
		roleChipListField(m, "role-script", m.BotsTrustedScriptsLabel(), m.BotsTrustedScriptsPlaceholder(), "", &f.trustedScripts, &f.newScript, owner.markRolesDirty)
	})
}

func roleChipListField(m locales.Messages, key, label, placeholder, emptyHint string, items *[]string, draft *string, onChange ...func()) {
	c := ui.Current()
	p := colors(currentTheme(c))
	notify := func() {
		for _, fn := range onChange {
			if fn != nil {
				fn()
			}
		}
	}
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
		if len(*items) > 0 {
			ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
				for i, item := range *items {
					idx := i
					ui.Row().Key(key+"-chip-"+item).Style(style.Padding(2, 4, 2, 8), style.Gap(4), style.Radius(rSmall), style.Background(p.fill), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Tooltip(item).Children(func() {
						ui.Text(item).Style(style.FontSize(fsSmall), style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
						iconButtonSized(iconClose, m.BotsChipRemove(), miniBox(), fsSmall).Style(style.NoShrink(true)).OnClick(func() {
							*items = slices.Delete(*items, idx, idx+1)
							notify()
						})
					})
				}
			})
		} else if emptyHint != "" {
			ui.Text(emptyHint).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			draftRev := ui.NewSignal(uint64(0))
			var in *ui.TextInputElement
			ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				in = fieldInput(draft, placeholder)
				in.Element.Key(key + "-input")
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
				notify()
			}
			in.OnChange(func() {
				draftRev.Update(func(n uint64) uint64 { return n + 1 })
			})
			in.OnSubmit(func() {
				add()
			})
			pressable(textButton(m.BotsChipAdd())).Disabled(func() bool {
				draftRev.Get()
				return strings.TrimSpace(*draft) == ""
			}).OnClick(func() {
				add()
			})
		})
	})
}
