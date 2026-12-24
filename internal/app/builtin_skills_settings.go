package app

import (
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/plugin"
	"posse/internal/skills"
	"posse/locales"
)

// builtinSkillsSettings 渲染「设置 → 内置技能」独立一级页：
// 骨架与各行 Switch 信号持久存活，仅状态胶囊、动态操作按钮与插件列表做细粒度响应，
// 避免点击 Switch 时整页重建打断 140ms 滑块过渡动画引起闪烁。
func (a *app) builtinSkillsSettings() {
	owner := a.windowOwner()
	if !owner.posseSkills.read && !owner.posseSkills.reading {
		owner.posseSkills.st, owner.posseSkills.read = skills.ReadPosse(homeDir), true
	}
	if !owner.plugins.loaded {
		owner.loadPluginsAndThemes()
	}
	ui.DynamicOn(curTheme, func(*ui.Theme) {
		m := L()
		_, pal := curPalette()

		owner.reactiveOn((*appSignals).settingsSig, func() {
			if owner.posseSkills.err == "" {
				return
			}
			settingsGroupCard().Style(style.Padding(12, cardPad)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					smallText(owner.posseSkills.err, style.Palette.Danger, style.Grow(1), style.Shrink(1), style.LineHeight(1.4))
					pressable(ui.ButtonBase().Key("builtin-err-close").Style(style.Padding(2, 6), style.Radius(rSmall), style.NoShrink(true)).Label(m.CommonClose()).OnClick(func() {
						owner.posseSkills.err = ""
						owner.markSettingsDirty()
					}).Children(func() {
						smallText(m.CommonClose(), style.Palette.TextMuted)
					}))
				})
			})
		})

		// 1. Posse 核心技能
		coreRight := func() {
			owner.reactiveOn((*appSignals).settingsSig, func() {
				if len(owner.pendingPosseSkills()) > 0 {
					pressable(compactAccentButton(m.BuiltinSkillsFixAll())).Key("builtin-skills-fix-all").OnClick(func() {
						owner.fixAllPosseCoreSkills()
					})
				}
			})
		}
		settingsSection(m.BuiltinSkillsCoreTitle(), m.BuiltinSkillsCoreNote(), coreRight, func() {
			ui.Column().Style(style.Padding(6, cardPad)).Children(func() {
				for i, sk := range skills.PosseSkills() {
					if i > 0 {
						settingsDivider()
					}
					owner.renderBuiltinCoreSkillRow(m, pal, sk.Name)
				}
			})
		})

		// 2. 同步目标目录
		settingsSection(m.BuiltinSkillsSyncTitle(), m.BuiltinSkillsSyncNote(), nil, func() {
			ui.Column().Style(style.Padding(6, cardPad)).Children(func() {
				ui.Row().Key("sync-target:agents").Style(style.Gap(12), style.Align(style.Center), style.Padding(8, 0)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
							bodyText(m.BuiltinSkillsSyncSharedTitle(), style.FontWeight(style.Weight(fwMedium)))
							builtinSkillBadge(m.BuiltinSkillsSyncPrimaryBadge(), pal.sage, soft(curTheme(), pal.sage))
						})
						smallText("~/.agents/skills", style.Palette.TextMuted, style.Font(monoFont))
						mutedText(m.BuiltinSkillsSyncSharedNote(), style.LineHeight(1.4))
					})
					builtinSkillBadge(m.BuiltinSkillsSyncDefaultOn(), style.Palette.TextMuted, pal.wash)
				})
				settingsDivider()
				owner.renderBuiltinSyncTargetRow(m, pal, skills.PosseSyncTargetClaude, "Claude Code", "~/.claude/skills", func() bool {
					return !owner.state.PosseSyncClaudeOff
				})
				settingsDivider()
				owner.renderBuiltinSyncTargetRow(m, pal, skills.PosseSyncTargetAntigravity, "Antigravity", "~/.gemini/config/skills", func() bool {
					return !owner.state.PosseSyncAntigravityOff
				})
			})
		})

		// 3. 插件内置技能（相同插件技能合并在同一行，订阅 pluginsSig 随插件启停实时同步）
		pluginRight := func() {
			pressable(ui.ButtonBase().Key("builtin-goto-plugins").Style(
				style.Padding(2, 6),
				style.Radius(rSmall),
				style.Background(style.Transparent),
				style.Hover(style.Background(pal.wash)),
				hoverColorTransition,
			).Label(m.BuiltinSkillsManagePlugins()).OnClick(func() {
				owner.navigateSettings(settingsRoutePlugins)
			}).Children(func() {
				ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
					smallText(m.BuiltinSkillsManagePlugins(), style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)))
					styledIcon(iconChevron, fsSmall, style.Palette.Accent)
				})
			}))
		}
		settingsSection(m.BuiltinSkillsPluginTitle(), "", pluginRight, func() {
			owner.reactiveOn((*appSignals).pluginsSig, func() {
				zh := isChineseLocale()
				var hosted []plugin.Installed
				for _, p := range owner.plugins.plugins {
					if p.Active() && len(plugin.PluginSkillNames(p)) > 0 {
						hosted = append(hosted, p)
					}
				}
				ui.Column().Style(style.Padding(6, cardPad)).Children(func() {
					if len(hosted) == 0 {
						ui.Box().Style(style.Padding(8, 0)).Children(func() {
							mutedText(m.BuiltinSkillsPluginEmpty())
						})
						return
					}
					for i, p := range hosted {
						if i > 0 {
							settingsDivider()
						}
						names := plugin.PluginSkillNames(p)
						pluginName := p.Manifest.DisplayName(zh)
						ui.Row().Key("hosted-plugin:"+p.Manifest.ID).Style(style.Gap(12), style.Align(style.Center), style.Padding(8, 0)).Children(func() {
							ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
								for j, skName := range names {
									if j > 0 {
										smallText("·", pal.faint, style.NoShrink(true))
									}
									bodyText(skName, style.Font(monoFont), style.FontWeight(style.Weight(fwMedium)))
								}
							})
							pressable(ui.ButtonBase().Key("hosted-link:"+p.Manifest.ID).Style(
								style.Padding(2, 6),
								style.Radius(rSmall),
								style.NoShrink(true),
								style.Background(style.Transparent),
								style.Hover(style.Background(pal.wash)),
								hoverColorTransition,
							).Label(pluginName).OnClick(func() {
								owner.navigateSettings(settingsRoutePlugins)
							}).Children(func() {
								ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
									smallText(pluginName, style.Palette.TextMuted, style.SingleLine(true))
									styledIcon(iconChevron, fsSmall, pal.faint)
								})
							}))
						})
					}
				})
			})
		})
	})
}

func (a *app) renderBuiltinCoreSkillRow(m locales.Messages, pal palette, name string) {
	owner := a.windowOwner()

	var triggerLbl, desc string
	var bindUI bool
	switch name {
	case skills.TasksSkill:
		triggerLbl = m.BuiltinSkillsTriggerAuto()
		desc = m.BuiltinSkillsTasksDesc()
	case skills.RenameSkill:
		triggerLbl = m.BuiltinSkillsTriggerManual()
		desc = m.BuiltinSkillsRenameDesc()
		bindUI = true
	case skills.LearnSkill:
		triggerLbl = m.BuiltinSkillsTriggerManual()
		desc = m.BuiltinSkillsLearnDesc()
	case skills.CLISkill:
		triggerLbl = m.BuiltinSkillsTriggerAuto()
		desc = m.BuiltinSkillsCLIDesc()
	}

	swVal := func() bool {
		if slices.Contains(owner.posseSkills.st.Taken, name) {
			return true
		}
		return !owner.posseSkillDisabled(name)
	}
	swSig := ui.NewSignal(swVal())
	ui.Watch(owner.sigs.settingsSig().Get, func(_, _ uint64) {
		want := swVal()
		if swSig.Peek() != want {
			swSig.Set(want)
		}
	})

	ui.Row().Key("builtin-core:"+name).Style(style.Gap(12), style.Align(style.Center), style.Padding(8, 0)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				bodyText(name, style.Font(monoFont), style.FontWeight(style.Weight(fwMedium)))
				if triggerLbl != "" {
					builtinSkillBadge(triggerLbl, style.Palette.TextMuted, pal.wash)
				}
				if bindUI {
					builtinSkillBadge(m.BuiltinSkillsBindContextMenu(), style.Palette.Accent, pal.tint)
				}
				owner.reactiveOn((*appSignals).settingsSig, func() {
					t := curTheme()
					st := owner.posseSkills.st
					disabled := owner.posseSkillDisabled(name)
					taken := slices.Contains(st.Taken, name)
					outdated := slices.Contains(st.Outdated, name)
					missing := slices.Contains(st.Missing, name)
					var statusLbl string
					var statusFg, statusBg style.Color
					switch {
					case taken:
						statusLbl, statusFg, statusBg = m.BuiltinSkillsStatusTaken(), style.Palette.TextMuted, pal.wash
					case disabled:
						statusLbl, statusFg, statusBg = m.BuiltinSkillsStatusDisabled(), style.Palette.TextMuted, pal.wash
					case missing:
						statusLbl, statusFg, statusBg = m.BuiltinSkillsStatusMissing(), style.Palette.Danger, soft(t, style.Palette.Danger)
					case outdated:
						statusLbl, statusFg, statusBg = m.BuiltinSkillsStatusOutdated(), pal.honey, soft(t, pal.honey)
					default:
						statusLbl, statusFg, statusBg = m.BuiltinSkillsStatusSynced(), pal.sage, soft(t, pal.sage)
					}
					builtinSkillBadge(statusLbl, statusFg, statusBg)
				})
			})
			if desc != "" {
				mutedText(desc, style.LineHeight(1.45))
			}
			owner.reactiveOn((*appSignals).settingsSig, func() {
				st := owner.posseSkills.st
				disabled := owner.posseSkillDisabled(name)
				switch {
				case slices.Contains(st.Taken, name):
					smallText(m.BuiltinSkillsTakenHint(), pal.faint, style.LineHeight(1.4))
				case !disabled && slices.Contains(st.Missing, name):
					smallText(m.BuiltinSkillsMissingHint(), style.Palette.Danger, style.LineHeight(1.4))
				}
			})
		})

		ui.Row().Style(style.Gap(8), style.NoShrink(true), style.Align(style.Center)).Children(func() {
			owner.reactiveOn((*appSignals).settingsSig, func() {
				st := owner.posseSkills.st
				disabled := owner.posseSkillDisabled(name)
				taken := slices.Contains(st.Taken, name)
				if taken || disabled {
					return
				}
				switch {
				case slices.Contains(st.Missing, name):
					pressable(compactAccentButton(m.BuiltinSkillsRestore())).Key("builtin-restore:" + name).OnClick(func() {
						owner.togglePosseCoreSkill(name, true)
					})
				case slices.Contains(st.Outdated, name):
					pressable(compactButton(m.SkillsUpdate())).Key("builtin-update:" + name).OnClick(func() {
						owner.togglePosseCoreSkill(name, true)
					})
				}
			})

			sw := ui.Switch(swSig, "").Key("builtin-sw:" + name).Label(name).OnChange(func() {
				if slices.Contains(owner.posseSkills.st.Taken, name) {
					swSig.Set(true)
					return
				}
				owner.togglePosseCoreSkill(name, swSig.Peek())
			})
			ui.Effect(func() {
				owner.sigs.settingsSig().Get()
				sw.Disabled(slices.Contains(owner.posseSkills.st.Taken, name))
			})
		})
	})
}

func (a *app) renderBuiltinSyncTargetRow(m locales.Messages, pal palette, target, title, path string, current func() bool) {
	owner := a.windowOwner()
	swSig := ui.NewSignal(current())
	ui.Watch(owner.sigs.settingsSig().Get, func(_, _ uint64) {
		want := current()
		if swSig.Peek() != want {
			swSig.Set(want)
		}
	})

	ui.Row().Key("sync-target:"+target).Style(style.Gap(12), style.Align(style.Center), style.Padding(8, 0)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				bodyText(title, style.FontWeight(style.Weight(fwMedium)))
				builtinSkillBadge(m.BuiltinSkillsSyncSymlinkBadge(), style.Palette.TextMuted, pal.wash)
			})
			smallText(path, style.Palette.TextMuted, style.Font(monoFont))
		})
		ui.Switch(swSig, "").Key("sync-sw:" + target).Label(title).OnChange(func() {
			owner.setPosseSyncTarget(target, swSig.Peek())
		})
	})
}

func builtinSkillBadge(label string, fg, bg style.Color) {
	ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(bg), style.NoShrink(true)).Children(func() {
		smallText(label, fg, style.FontWeight(style.Weight(fwMedium)))
	})
}

// openSkillInMainWindow 从设置窗口切到主窗口「技能」页并定位到指定名称的技能（若为空则仅打开技能页）。
func (a *app) openSkillInMainWindow(name string) {
	owner := a.windowOwner()
	owner.openBoard(skillsBoardID)
	mod := owner.moduleOwner(skillsBoardID)
	mod.skills.page = 0
	if mod.state.SidebarHidden {
		mod.toggleSidebar()
	}
	if name != "" {
		found := false
		for _, sk := range mod.skills.cat.Skills {
			if sk.Name == name && sk.Scope != skills.ScopeProject {
				mod.selectSkillDetail(sk)
				found = true
				break
			}
		}
		if !found {
			mod.skills.pendingSelectName = name
			mod.scanSkills()
		}
	}
	if owner.win != nil {
		owner.win.Focus()
	}
	owner.markDirty()
}

// pluginDisplayNameByID 根据插件 ID 查找当前语言下的插件显示名称，找不到时回退到 ID。
func (a *app) pluginDisplayNameByID(id string, zh bool) string {
	owner := a.windowOwner()
	for _, p := range owner.plugins.plugins {
		if p.Manifest.ID == id {
			return p.Manifest.DisplayName(zh)
		}
	}
	for _, off := range plugin.OfficialCatalog() {
		if off.ID == id {
			title, _ := officialPluginLabels(L(), off)
			return title
		}
	}
	return id
}
