package app

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/cliinstall"
	"posse/internal/daemon"
	"posse/internal/errtext"
	"posse/internal/plugin"
	"posse/locales"
)

// settingsCard 保持外部调用方（插件、快捷键、飞书、个人资料、套餐用量）兼容，采用 Rex 风格 Grouped Form：
// 标题在卡片外侧上方，长说明作为卡片外侧下方脚注，卡片自身带 hairline 细线。
func settingsCard(title, note string, body func()) {
	settingsSection(title, note, nil, func() {
		ui.Column().Style(style.Padding(12, cardPad), style.Gap(12)).Children(body)
	})
}

// settingsRow 是左边名称、右边控件的一行；窄宽下右侧控件过宽时折到下一行，避免左侧标题被挤成竖排单字或右侧越界。
func settingsRow(label string, right func()) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
		bodyText(label, style.Grow(1), style.Shrink(1), style.MinWidth(sz(104)))
		right()
	})
}

// settingsSwitchRow 渲染分组卡片里带开关的标准行。
func (a *app) settingsSwitchRow(key, label, desc string, val bool, onChange func(bool)) {
	sig := ui.NewSignal(val)
	settingsFormRow(label, desc, func() {
		ui.Switch(sig, "").Key(key).Label(label).OnChange(func() {
			onChange(sig.Peek())
			a.markDirty()
		})
	})
}

// --- 1. Posse 服务（顶部 Hero：更新 + 常驻进程 + 诊断与数据）

func (a *app) settingsServicePage() {
	a.updateSettings()
	a.aboutSettings()
}

// --- 2. 通用（语言、草稿目录、命令行工具、会话与关闭行为）

func (a *app) settingsGeneralPage() {
	a.languageGrouped()
	a.chatDirGrouped()
	a.worktreeDirGrouped()
	a.cliGrouped()
	a.sessionBehaviorGrouped()
}

func (a *app) languageGrouped() {
	m := L()
	langs := mygo.App.Languages()
	labels := []string{m.SettingsLanguageSystem()}
	sel := 0
	chosen := ""
	if a.locale != "" {
		chosen = i18nMatchLocale(a.locale, langs)
	}
	for i, tag := range langs {
		labels = append(labels, cmp.Or(autonymOf(tag), tag))
		if tag == chosen {
			sel = i + 1
		}
	}
	settingsSection(m.SettingsLanguageTitle(), "", nil, func() {
		settingsFormRow(m.SettingsLanguageTitle(), "", func() {
			segmented(&sel, m.SettingsLanguageTitle(), labels...).Key("lang-seg").OnChange(func() {
				tag := ""
				if sel > 0 {
					tag = langs[sel-1]
				}
				a.setLocale(tag)
				a.markDirty()
			})
		})
	})
}

func (a *app) chatDirGrouped() {
	m := L()
	settingsSection(m.ChatTitle(), m.ChatSettingsNote(), nil, func() {
		settingsFormRow(shortPath(a.chatPath()), "", func() {
			if a.chatPath() != agent.DefaultChatDir() {
				pressable(textButton(m.CommonResetToDefault()).Key("chat-reset")).OnClick(func() {
					a.setChatDir("")
					a.markDirty()
				})
			}
			pressable(textButton(m.ChatChangeFolderButton()).Key("chat-change")).OnClick(func() {
				go a.pickChatDir(m)
			})
		})
	})
}

func (a *app) worktreeDirGrouped() {
	m := L()
	def := agent.DefaultWorktreeDir(a.home)
	settingsSection(m.WorktreeDirTitle(), m.WorktreeDirSettingsNote(), nil, func() {
		settingsFormRow(shortPath(a.worktreePath()), "", func() {
			if a.worktreePath() != def {
				pressable(textButton(m.CommonResetToDefault()).Key("worktree-dir-reset")).OnClick(func() {
					a.setWorktreeDir("")
					a.markDirty()
				})
			}
			pressable(textButton(m.ChatChangeFolderButton()).Key("worktree-dir-change")).OnClick(func() {
				go a.pickWorktreeDir(m)
			})
		})
	})
}

func (a *app) cliGrouped() {
	owner := a.windowOwner()
	if !owner.cliInfoLoaded {
		owner.refreshCLIInfo()
	}
	info := owner.cliInfo
	_, p := curPalette()
	m := L()
	linkText := shortPath(info.LinkPath)

	var status string
	statusColor := style.Palette.TextMuted
	switch info.State {
	case cliinstall.StateInstalled:
		status = m.SettingsCLIInstalled(linkText)
		statusColor = p.sage
	case cliinstall.StateOutdated:
		status = m.SettingsCLIOutdated(linkText)
		statusColor = p.honey
	case cliinstall.StateConflict:
		status = m.SettingsCLIConflict(linkText)
		statusColor = style.Palette.Danger
	default:
		status = m.SettingsCLINotInstalled(linkText)
	}

	settingsSection(m.SettingsCLITitle(), m.SettingsCLIUsage(info.Command), nil, func() {
		ui.Row().Style(style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				bodyText(status, style.TextColor(statusColor))
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				if info.State == cliinstall.StateInstalled || info.State == cliinstall.StateOutdated {
					pressable(textButton(m.SettingsCLIUninstall()).Key("cli-uninstall")).OnClick(func() {
						owner.uninstallCLICommand()
						owner.markDirty()
					})
				}
				label := m.SettingsCLIInstall()
				if info.State == cliinstall.StateInstalled || info.State == cliinstall.StateOutdated {
					label = m.SettingsCLIReinstall()
				}
				pressable(accentButton(label).Key("cli-install")).Disabled(info.State == cliinstall.StateConflict).OnClick(func() {
					owner.installCLICommand(true)
					owner.markDirty()
				})
			})
		})
		if info.State == cliinstall.StateInstalled && !info.DirInPATH {
			settingsDivider()
			ui.Column().Style(style.Padding(8, cardPad)).Children(func() {
				smallText(m.CliInstalledPathHint(shortPath(filepath.Dir(info.LinkPath))), statusColor, style.LineHeight(1.45))
			})
		}
		if info.OtherInPATH != "" {
			settingsDivider()
			ui.Column().Style(style.Padding(8, cardPad)).Children(func() {
				mutedText(m.SettingsCLIOtherInPATH(shortPath(info.OtherInPATH)), style.Font(monoFont), style.LineHeight(1.45))
			})
		}
	})
}

func (a *app) sessionBehaviorGrouped() {
	m := L()
	settingsSection(m.SettingsSessionBehaviorTitle(), "", nil, func() {
		a.settingsSwitchRow("restoreAll", m.SettingsRestoreAll(), m.SettingsRestoreNote(), a.restoreAll, a.setRestoreAll)
		settingsDivider()
		a.settingsSwitchRow("closeConfirm", m.SettingsCloseConfirm(), m.SettingsCloseNote(), !a.state.CloseNoConfirm, func(on bool) {
			a.state.CloseNoConfirm = !on
			a.saveState()
		})
	})
}

// --- 3. 个人资料

func (a *app) settingsProfilePage() {
	a.profileSettings()
}

// --- 4. 外观与界面（三联缩略图 + L0 主题色板卡 + 3 列界面排版 + 主窗口布局）

func (a *app) settingsAppearancePage() {
	a.themeSettings()
	a.interfaceSettings()
	a.windowLayoutSettings()
}

// --- 5. 终端与编辑器（终端 4 列排版+预览、选区与链接、编辑器 4 列排版+预览、自动保存）

func (a *app) settingsTerminalPage() {
	a.termFontSettings()
	a.terminalInteractionGrouped()
	a.editorFontSettings()
	a.autoSaveSettings()
}

func (a *app) autoSaveSettings() {
	m := L()
	settingsSection(m.SettingsAutoSaveTitle(), m.SettingsAutoSaveNote(), nil, func() {
		a.settingsSwitchRow("autoSave", m.SettingsAutoSaveEnable(), m.SettingsAutoSaveEnableNote(), a.autoSaveEnabled(), func(on bool) {
			a.state.AutoSave = on
			a.saveState()
			a.syncAutoSaveTimers()
		})
		if !a.autoSaveEnabled() {
			return
		}
		settingsDivider()
		a.settingsSwitchRow("autoSaveBlur", m.SettingsAutoSaveOnBlur(), m.SettingsAutoSaveOnBlurNote(), !a.state.AutoSaveBlurOff, func(on bool) {
			a.state.AutoSaveBlurOff = !on
			a.saveState()
		})
		settingsDivider()
		a.settingsSwitchRow("autoSaveIdle", m.SettingsAutoSaveOnIdle(), "", !a.state.AutoSaveIdleOff, func(on bool) {
			a.state.AutoSaveIdleOff = !on
			a.saveState()
			a.syncAutoSaveTimers()
		})
		if !a.state.AutoSaveIdleOff {
			settingsDivider()
			settingsFormRow(m.SettingsAutoSaveIdleDelay(), "", func() {
				sel := max(slices.Index(autoSaveIdleOptions, a.autoSaveIdleSeconds()), 0)
				labels := make([]string, len(autoSaveIdleOptions))
				for i, sec := range autoSaveIdleOptions {
					labels[i] = m.SettingsAutoSaveIdleSeconds(sec)
				}
				segmented(&sel, m.SettingsAutoSaveIdleDelay(), labels...).Key("autoSaveIdleSec").OnChange(func() {
					a.state.AutoSaveIdleSec = autoSaveIdleOptions[sel]
					a.saveState()
					a.syncAutoSaveTimers()
					a.markDirty()
				})
			})
		}
	})
}

func (a *app) terminalInteractionGrouped() {
	m := L()
	settingsSection(m.SettingsTerminalInteractionTitle(), "", nil, func() {
		a.settingsSwitchRow("termCopyOnSelect", m.SettingsCopyOnSelect(), "", a.state.TermCopyOnSelect, a.setCopyOnSelect)
		settingsDivider()
		a.settingsSwitchRow("termInlineImages", m.SettingsTerminalInlineImages(), m.SettingsTerminalInlineImagesNote(), a.inlineImagesOn(), a.setInlineImages)
		settingsDivider()
		a.settingsSwitchRow("linkClickOpens", m.SettingsLinkClickOpens(), m.SettingsLinkClickNote(), a.state.LinkClickOpens, func(on bool) {
			a.state.LinkClickOpens = on
			a.saveState()
		})
		settingsDivider()
		a.settingsSwitchRow("linkSwapSystem", m.SettingsLinkSwapSystem(), m.SettingsLinkSwapNote(), a.state.LinkSwapSystem, func(on bool) {
			a.state.LinkSwapSystem = on
			a.saveState()
		})
	})
}

// --- 6. Agent（各家开关 + 默认会话视图 + 权限模式 + 会话历史回溯 + 套餐用量）

func (a *app) settingsAgentPage() {
	a.agentSettings()
	a.defaultSessionViewSettings()
	a.permissionSettings()
	a.historyRecallSettings()
	a.planSettings()
}

func (a *app) defaultSessionViewSettings() {
	owner := a.windowOwner()
	m := L()
	defaultViewSel := 0
	if owner.state.DefaultSessionView == sessionViewChat {
		defaultViewSel = 1
	}
	settingsSection(m.SettingsDefaultSessionViewLabel(), "", nil, func() {
		settingsFormRow(m.SettingsDefaultSessionViewLabel(), m.SettingsDefaultSessionViewNote(), func() {
			segmented(&defaultViewSel, m.SettingsDefaultSessionViewLabel(), m.CardViewTabTerminal(), m.CardViewTabChat()).
				Key("default-session-view").OnChange(func() {
				next := sessionViewTerminal
				if defaultViewSel == 1 {
					next = sessionViewChat
				}
				if owner.state.DefaultSessionView != next {
					owner.state.DefaultSessionView = next
					owner.saveState()
					owner.markCardModeDirty()
				}
			})
		})
	})
}

// --- 7. 通知与防休眠（通知 + 防休眠 + 隐私屏保，三张分组卡片直接平铺）

func (a *app) settingsNotifyPage() {
	a.notifySettings()
	a.awakeSettings()
	a.screenSaverSection()
}

func (a *app) screenSaverSection() {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
		return
	}
	m := L()
	settingsSection(m.ScreenSaverTitle(), m.ScreenSaverNote(), func() {
		pressable(compactButton(m.ScreenSaverStartNow()).Key("ss-start-now")).OnClick(func() {
			owner.startScreenSaverFromUser()
		})
	}, func() {
		owner.screenSaverControls()
	})
}

// --- 细项实现

func (a *app) awakeSettings() {
	st, m := a.daemon.Awake, L()

	settingsSection(m.SettingsAwakeTitle(), "", nil, func() {
		if st == nil {
			ui.Column().Style(style.Padding(12, cardPad)).Children(func() {
				bodyText(m.SettingsUpdateDaemonFirst(), style.TextColor(style.Palette.TextMuted))
			})
			return
		}
		sel := 0
		var labels []string
		for i, am := range awakeModes {
			labels = append(labels, am.seg(m))
			if am.mode == st.Mode {
				sel = i
			}
		}
		settingsFormRow(m.SettingsAwakeTitle(), awakeTip(m, st), func() {
			segmented(&sel, m.SettingsAwakeTitle(), labels...).Key("awake-seg").OnChange(func() {
				a.setAwake(awakeModes[sel].mode)
				a.markDirty()
			})
		})
	})
}

// notifySettings 是系统通知和 Dock 角标。通知由窗口发，关掉窗口后就不再有。
func (a *app) notifySettings() {
	m := L()
	settingsSection(m.SettingsNotifyTitle(), m.SettingsNotifyNote(), nil, func() {
		a.settingsSwitchRow("notify", m.SettingsNotifySystem(), "", !a.state.NotifyOff, func(on bool) {
			a.state.NotifyOff = !on
			a.saveState()
		})
		settingsDivider()
		a.settingsSwitchRow("badge", m.SettingsNotifyBadge(), "", !a.state.BadgeOff, func(on bool) {
			a.state.BadgeOff = !on
			a.saveState()
			a.updateBadge()
		})
	})
}

func (a *app) setRestoreAll(on bool) {
	if a.home != "" {
		if err := agent.SetRestoreAll(a.home, on); err != nil {
			a.err = errtext.Text(err)
			return
		}
	}
	a.restoreAll = on
}

var permissionModes = []struct {
	mode     string
	seg, tip func(locales.Messages) string
}{
	{agent.PermissionSkip, locales.Messages.SettingsPermissionSkip, locales.Messages.SettingsPermissionSkipTip},
	{agent.PermissionAsk, locales.Messages.SettingsPermissionAsk, nil},
}

func (a *app) permissionSettings() {
	m := L()
	sel := 0
	var labels []string
	for i, pm := range permissionModes {
		labels = append(labels, pm.seg(m))
		if pm.mode == a.permission {
			sel = i
		}
	}
	settingsSection(m.SettingsPermissionTitle(), m.SettingsPermissionNote(), nil, func() {
		tip := ""
		if permissionModes[sel].tip != nil {
			tip = permissionModes[sel].tip(m)
		}
		settingsFormRow(m.SettingsPermissionTitle(), tip, func() {
			segmented(&sel, m.SettingsPermissionTitle(), labels...).Key("perm-seg").OnChange(func() {
				a.setPermission(permissionModes[sel].mode)
				a.markDirty()
			})
		})
	})
}

type agentOrderDrag struct{ name string }

// agentSettings 是各家 agent 的开关与顺序：支持上下拖动调整默认优先顺序，关掉的不出现在新建会话、定时任务和手机里。
func (a *app) agentSettings() {
	_, p := curPalette()
	m := L()
	installed := a.installedAgents()
	settingsSection(m.SettingsAgentsTitle(), m.SettingsAgentsNote(), nil, func() {
		for i, name := range installed {
			if i > 0 {
				settingsDivider()
			}
			name := name
			onSig := ui.NewSignal(!slices.Contains(a.disabled, name))
			slot := ui.Box().Key("ag-slot:" + name).Children(func() {
				row := ui.Row().Key("ag-row:"+name).Style(style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center))
				row.Children(func() {
					if len(installed) > 1 {
						styledIcon(iconGrip, smallIcon(), p.faint)
					}
					agentIcon(name, iconSize)
					bodyText(agentTitle(name), style.Grow(1), style.Shrink(1))
					ui.Switch(onSig, "").Key("agent:" + name).Label(agentTitle(name)).OnChange(func() {
						a.setAgentEnabled(name, onSig.Peek())
						a.markDirty()
					})
				})
				if len(installed) > 1 {
					dragging := ui.NewSignal(false)
					row.Drag(agentOrderDrag{name}).OnDragging(func(on bool) { dragging.Set(on) })
					row.Style(ui.LiveOpacity(func() float32 {
						if dragging.Get() {
							return 0.4
						}
						return 1
					}))
				}
			})
			if len(installed) > 1 {
				dropDir := ui.NewSignal(0)
				slot.OnDragOver(func(d agentOrderDrag, over bool) {
					if over && d.name != name {
						if slices.Index(installed, d.name) < slices.Index(installed, name) {
							dropDir.Set(1)
						} else {
							dropDir.Set(-1)
						}
					} else {
						dropDir.Set(0)
					}
					slot.Repaint()
				})
				navDropMarkLive(slot, dropDir)
				slot.OnDrop(func(d agentOrderDrag, _ ui.Point) {
					dropDir.Set(0)
					if d.name != name {
						a.setAgentOrder(moveID(installed, d.name, name))
						a.markDirty()
					}
				})
			}
		}
	})
}

func (a *app) setAgentOrder(order []string) {
	if a.home != "" {
		if err := agent.SetOrder(a.home, order); err != nil {
			a.err = errtext.Text(err)
			return
		}
		a.agentOrder = agent.Order(a.home)
	} else {
		a.agentOrder = slices.Clone(order)
	}
	a.invalidateAllWindows()
}

func (a *app) setAgentEnabled(name string, on bool) {
	if a.home != "" {
		if err := agent.SetEnabled(a.home, name, on); err != nil {
			a.err = errtext.Text(err)
			return
		}
		a.disabled = agent.Disabled(a.home)
	}
}

func (a *app) setPermission(mode string) {
	if a.home != "" {
		if err := agent.SetPermissionMode(a.home, mode); err != nil {
			a.err = errtext.Text(err)
			return
		}
	}
	a.permission = mode
}

func (a *app) historyRecallSettings() {
	m := L()
	settingsSection(m.SettingsHistoryRecallTitle(), m.SettingsHistoryRecallNote(), nil, func() {
		a.settingsSwitchRow("historyRecall", m.SettingsHistoryRecallEnable(), "", a.historyRecall, a.setHistoryRecall)
	})
}

func (a *app) setHistoryRecall(on bool) {
	if a.home != "" {
		if err := agent.SetHistoryRecall(a.home, on); err != nil {
			a.err = errtext.Text(err)
			return
		}
	}
	a.historyRecall = on
}

// themeSources 是主题卡片的三档，下标即分段的位置；值存进 ui.json 的 theme
var themeSources = []string{"", "light", "dark"}

func themeSource(s string) mygo.ThemeSource {
	switch s {
	case "light":
		return mygo.ThemeLight
	case "dark":
		return mygo.ThemeDark
	}
	return mygo.ThemeSystem
}

// themeSettings 选窗口的深浅（Rex 风格三联缩略图）、8 套内置精选与 L0 插件主题家族色板卡，
// 以及可选的浅/深色独立双槽模式。
func (a *app) themeSettings() {
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
	}
	t, m := curTheme(), L()
	sel := max(slices.Index(themeSources, owner.state.Theme), 0)
	modes := []struct {
		id    string
		label string
	}{
		{"", m.SettingsThemeSystem()},
		{"light", m.SettingsThemeLight()},
		{"dark", m.SettingsThemeDark()},
	}
	_, alwaysDark := owner.activeThemeAlwaysDark()

	rightAction := func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			pressable(compactIconButton(iconPlus, m.SettingsThemeNew()).Key("theme-new")).OnClick(func() {
				owner.openNewThemeEditor(m, t.Dark)
			})
			pressable(compactButton(m.SettingsThemeImport()).Key("theme-import")).OnClick(func() {
				title := m.SettingsThemeImportTitle()
				go func() {
					paths, err := openDialog(mygo.OpenDialogOptions{
						Parent: owner.settingsDialogParent(),
						Title:  title,
					})
					if err != nil || len(paths) == 0 {
						return
					}
					owner.importThemeFromPath(paths[0])
				}()
			})
			pressable(compactButton(m.SettingsThemeExport()).Key("theme-export")).OnClick(func() {
				owner.promptExportTheme(m, owner.activeResolvedTheme(t.Dark))
			})
			pressable(compactTintButton(m.SettingsThemeQuickPreview()).Key("theme-preview")).
				Tooltip(owner.withKey(m.SettingsThemeQuickPreview(), "switchTheme")).OnClick(func() {
				owner.openThemePicker(themePickerHostSettings)
			})
		})
	}

	settingsSection(m.SettingsThemeTitle(), "", rightAction, func() {
		// 三联视觉缩略图：跟随系统 / 浅色 / 深色
		ui.Row().Key("theme-thumbs").Style(style.Padding(16, cardPad), style.Gap(12)).Children(func() {
			for i, md := range modes {
				idx := i
				selected := idx == sel
				opt := ui.Column().Key("scheme:"+md.id).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(6), style.Align(style.Center)).Role(ui.RoleRadio).Checked(selected).Label(md.label)
				if alwaysDark && md.id == "light" {
					opt.Style(ui.LiveOpacity(0.55)).Tooltip(m.SettingsThemeAlwaysDarkNote())
				}
				opt.Children(func() {
					thumb := ui.Box().Style(style.Width(style.Percent(100)), style.Height(settingsSchemeThumbHeight()), style.Radius(rControl))
					settingsSelectRing(thumb, selected)
					modeName := md.id
					thumbSel := selected
					thumb.Draw(func(painter *ui.Painter, r ui.Rect) {
						paintSchemeThumb(painter, r, modeName, style.Color{}, thumbSel)
					})
					if selected {
						smallText(md.label, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)))
					} else {
						mutedText(md.label)
					}
				})
				opt.OnClick(func() {
					if idx != sel {
						owner.setAppearanceMode(themeSources[idx])
						owner.markDirty()
					}
				})
			}
		})
		a.pluginThemeSwatches()
	})
}

// themeSwatchCard 渲染单张主题色板卡并挂载右键编辑/复制/导出/删除菜单。
func themeSwatchCard(owner *app, m locales.Messages, key, name string, selected bool, bg, fg, accent style.Color, dots []style.Color, extra func(), onClick func(),
	pluginID string, editable bool, editOpt *pluginThemeOption, resolveSeed func() (plugin.ResolvedTheme, bool)) {
	btn := ui.Column().Key(key).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(4), style.Align(style.Center)).Role(ui.RoleRadio).Checked(selected).Label(name)
	btn.Children(func() {
		sw := ui.Box().Style(style.Width(style.Percent(100)), style.Height(settingsSwatchHeight()), style.Radius(rControl))
		settingsSelectRing(sw, selected)
		sw.Draw(func(painter *ui.Painter, r ui.Rect) {
			paintThemeSwatch(painter, r, bg, fg, accent, dots, selected)
		})
		if selected {
			smallText(name, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
		} else {
			mutedText(name, style.SingleLine(true))
		}
		if extra != nil {
			extra()
		}
	})
	btn.OnClick(func() {
		if !selected {
			onClick()
			owner.markDirty()
		}
	})
	contextMenu(btn, func(pm *popMenu) {
		if editable && pm.Item(m.SettingsThemeEditMenu()).Icon(iconScratch).Chosen() {
			owner.openEditThemeEditor(*editOpt)
		}
		if pm.Item(m.SettingsThemeDuplicateMenu()).Icon(iconCopy).Chosen() {
			seed, seedDark := resolveSeed()
			owner.openDuplicateThemeEditor(m, name, seedDark, seed)
		}
		if pm.Item(m.SettingsThemeExportMenu()).Icon(iconSave).Chosen() {
			seed, _ := resolveSeed()
			if strings.TrimSpace(seed.Name) == "" {
				seed.Name = name
			}
			owner.promptExportTheme(m, seed)
		}
		if editable {
			pm.Separator()
			if pm.Item(m.SettingsThemeDeleteMenu()).Icon(iconTrash).Danger().Chosen() {
				owner.settingsConfirm(
					m.SettingsThemeDeleteTitle(name),
					m.SettingsThemeDeleteBody(),
					m.CommonDelete(),
					func() { owner.deleteCustomTheme(pluginID) },
				)
			}
		}
	})
}

// pluginThemeSwatches 在主题卡片内渲染内置 8 套精选与 L0 插件主题：
// 默认按 4 列均匀网格展示「主题家族」（8 套内置恰好 4×2 齐整）；展开「分别指定浅色与深色主题」后支持自由混搭。
func (a *app) pluginThemeSwatches() {
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
	}
	t, p := curPalette()
	m := L()
	zh := isChineseLocale()

	const cols = 4
	_, alwaysDark := owner.activeThemeAlwaysDark()
	if !owner.state.ThemeSplit {
		settingsDivider()
		ui.Column().Key("preset-families").Style(style.Padding(12, cardPad), style.Gap(8)).Children(func() {
			// 始终深色提示内联固定在「配色预设」同一标题行右侧（恒定单行高），切主题时零垂直位移、不抖动。
			ui.Row().Key("preset-head").Style(style.Height(settingsPresetHeadHeight()), style.Gap(8), style.Align(style.Center)).Children(func() {
				mutedText(m.SettingsThemePresets(), style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
				ui.Spacer()
				if alwaysDark && owner.state.Theme != "dark" {
					ui.Row().Key("always-dark-note").Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Tooltip(m.SettingsThemeAlwaysDarkNote()).Children(func() {
						styledIcon(iconInfo, fsSmall, style.Palette.TextMuted)
						mutedText(m.SettingsThemeAlwaysDarkNote(), style.SingleLine(true), style.Shrink(1))
					})
				}
			})
			ui.Column().Style(style.Gap(12)).Children(func() {
				for start := 0; start < len(ph.families); start += cols {
					end := min(start+cols, len(ph.families))
					ui.Row().Key(fmt.Sprintf("fam-row:%d", start)).Style(style.Gap(8), style.Align(style.Start)).Children(func() {
						for i := start; i < end; i++ {
							f := ph.families[i]
							selected := owner.isThemeFamilySelected(f)
							bg, fg, accent, dots := familyPreviewColors(f, t.Dark || f.AlwaysDark)
							name := themeFamilyLabel(m, zh, f)
							var extra func()
							if f.AlwaysDark {
								extra = func() {
									ui.Box().Style(style.Padding(0, 6), style.Radius(rSmall), style.Background(p.fill)).Children(func() {
										mutedText(m.SettingsThemeAlwaysDarkBadge(), style.SingleLine(true))
									})
								}
							}
							var singleOpt *pluginThemeOption
							if f.Light != nil && f.Dark == nil {
								singleOpt = f.Light
							} else if f.Dark != nil && f.Light == nil {
								singleOpt = f.Dark
							}
							editable := !f.Builtin && singleOpt != nil && owner.isSingleThemeCustomPlugin(f.PluginID)
							themeSwatchCard(owner, m, "fam:"+f.ID, name, selected, bg, fg, accent, dots, extra,
								func() { owner.selectThemeFamily(f, true) },
								f.PluginID, editable, singleOpt,
								func() (plugin.ResolvedTheme, bool) {
									seedDark := t.Dark || f.AlwaysDark
									switch {
									case seedDark && f.Dark != nil:
										return f.Dark.Resolved, true
									case !seedDark && f.Light != nil:
										return f.Light.Resolved, false
									case f.Dark != nil:
										return f.Dark.Resolved, true
									case f.Light != nil:
										return f.Light.Resolved, false
									default:
										return plugin.DefaultResolvedTheme(seedDark), seedDark
									}
								})
						}
						for pad := end - start; pad < cols; pad++ {
							ui.Box().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0))
						}
					})
				}
			})
		})
	} else {
		renderStrip := func(key, label, currentID string, darkStrip bool, opts []pluginThemeOption, onSelect func(id string)) {
			settingsDivider()
			ui.Column().Key(key).Style(style.Padding(12, cardPad), style.Gap(8)).Children(func() {
				mutedText(label, style.FontWeight(style.Weight(fwMedium)))
				toDots := func(src []plugin.RGBA) []style.Color {
					out := make([]style.Color, len(src))
					for i, dc := range src {
						out[i] = pluginColor(dc)
					}
					return out
				}
				type swatchItem struct {
					id, rawID, pluginID, name string
					builtin                   bool
					opt                       *pluginThemeOption
					resolved                  plugin.ResolvedTheme
					bg, fg, accent            style.Color
					dots                      []style.Color
				}
				defTheme := plugin.DefaultResolvedTheme(darkStrip)
				items := []swatchItem{{
					id: "", name: m.SettingsThemeBuiltin(), builtin: true, resolved: defTheme,
					bg: pluginColor(defTheme.UI.Background), fg: pluginColor(defTheme.UI.Text),
					accent: pluginColor(defTheme.UI.Accent), dots: toDots(defTheme.Palette.Data[:]),
				}}
				for i := range opts {
					o := opts[i]
					items = append(items, swatchItem{
						id: o.ID, rawID: o.RawID, pluginID: o.PluginID, name: themeOptionName(zh, o),
						builtin: o.Builtin, opt: &o, resolved: o.Resolved,
						bg: pluginColor(o.Resolved.UI.Background), fg: pluginColor(o.Resolved.UI.Text),
						accent: pluginColor(o.Resolved.UI.Accent), dots: toDots(o.Resolved.Palette.Data[:]),
					})
				}
				ui.Column().Style(style.Gap(12)).Children(func() {
					for start := 0; start < len(items); start += cols {
						end := min(start+cols, len(items))
						ui.Row().Key(fmt.Sprintf("%s-row:%d", key, start)).Style(style.Gap(8), style.Align(style.Start)).Children(func() {
							for i := start; i < end; i++ {
								item := items[i]
								selected := item.id == currentID || (item.rawID != "" && !strings.Contains(currentID, ":") && item.rawID == currentID)
								editable := !item.builtin && item.opt != nil && owner.isSingleThemeCustomPlugin(item.pluginID)
								themeSwatchCard(owner, m, "sw:"+item.id, item.name, selected, item.bg, item.fg, item.accent, item.dots, nil,
									func() { onSelect(item.id) },
									item.pluginID, editable, item.opt,
									func() (plugin.ResolvedTheme, bool) { return item.resolved, darkStrip })
							}
							for pad := end - start; pad < cols; pad++ {
								ui.Box().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0))
							}
						})
					}
				})
			})
		}
		renderStrip("preset-light", m.SettingsThemeLightPreset(), owner.state.ThemeLight, false, ph.lightList, func(id string) {
			owner.state.ThemeLight = id
			owner.saveState()
			owner.applyActiveThemes()
		})
		renderStrip("preset-dark", m.SettingsThemeDarkPreset(), owner.state.ThemeDark, true, ph.darkList, func(id string) {
			owner.state.ThemeDark = id
			owner.saveState()
			owner.applyActiveThemes()
		})
	}

	banner := func(key string, col style.Color, body func()) ui.Element {
		return ui.Row().Key(key).Style(style.Margin(0, cardPad, 12, cardPad), style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(soft(t, col)), style.Align(style.Center)).Children(body)
	}

	// 若探测到本机 Ghostty 主题，且存在对应文件，提供一键导入快捷行
	owner.ensureGhosttyThemeDetected()
	if ph.ghosttyPath != "" {
		settingsDivider()
		settingsFormRow(m.SettingsThemeImportGhostty(ph.ghosttyName), shortPath(ph.ghosttyPath), func() {
			pressable(compactButton(m.SettingsThemeImport()).Key("theme-import-ghostty")).OnClick(func() {
				owner.importThemeFromPath(ph.ghosttyPath)
			})
		})
	}
	switch {
	case ph.themeImportErr != "":
		banner("theme-import-err", style.Palette.Danger, func() { smallText(ph.themeImportErr, style.Palette.Danger) })
	case ph.themeImportName != "":
		banner("theme-import-ok", p.sage, func() { smallText(m.SettingsThemeImportSuccess(ph.themeImportName), p.sage) })
	case ph.themeExportErr != "":
		banner("theme-export-err", style.Palette.Danger, func() { smallText(ph.themeExportErr, style.Palette.Danger) })
	case ph.themeExportName != "":
		banner("theme-export-ok", p.sage, func() {
			smallText(m.SettingsThemeExportSuccess(ph.themeExportName), p.sage, style.NoShrink(true))
			if ph.themeExportPath != "" {
				mutedText(shortPath(ph.themeExportPath), style.SingleLine(true), style.Shrink(1))
			}
		}).Tooltip(ph.themeExportPath)
	}

	// 强调色微调行：跟随主题 + 6 颗精选强调色圆点
	settingsDivider()
	settingsFormRow(m.SettingsThemeAccentLabel(), "", func() {
		ui.Row().Key("theme-accent-bar").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			autoSel := strings.TrimSpace(owner.state.ThemeAccent) == ""
			autoBtn := ui.ButtonBase().Key("accent-auto").Style(style.Height(sz(24)), style.Padding(0, 8), style.Radius(full(sz(24)))).
				Role(ui.RoleRadio).Checked(autoSel).Label(m.SettingsThemeAccentAuto())
			if autoSel {
				autoBtn.Style(style.Background(p.tint))
			} else {
				autoBtn.Style(style.Background(p.fill), style.Hover(style.Background(p.fillHi)), hoverColorTransition)
			}
			autoBtn.Children(func() {
				if autoSel {
					smallText(m.SettingsThemeAccentAuto(), style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				} else {
					mutedText(m.SettingsThemeAccentAuto(), style.SingleLine(true))
				}
			})
			autoBtn.OnClick(func() {
				if !autoSel {
					owner.setThemeAccent("")
					owner.markDirty()
				}
			})
			for _, ap := range themeAccentPresets {
				preset := ap
				sel := strings.EqualFold(owner.state.ThemeAccent, preset.hex)
				lbl := preset.label(m)
				dot := ui.ButtonBase().Key("accent:"+preset.hex).Style(style.Width(sz(22)), style.Height(sz(22)), style.Radius(full(sz(22)))).
					Role(ui.RoleRadio).Checked(sel).Label(lbl).Tooltip(lbl)
				dot.Draw(func(painter *ui.Painter, r ui.Rect) {
					paintAccentDot(painter, r, preset.color, style.Palette.Text, sel)
				})
				dot.OnClick(func() {
					if !sel {
						owner.setThemeAccent(preset.hex)
						owner.markDirty()
					}
				})
			}
		})
	})

	settingsDivider()
	owner.settingsSwitchRow("theme-split", m.SettingsThemeSplitLabel(), "", owner.state.ThemeSplit, func(on bool) {
		owner.alignThemeSplit(on, t.Dark)
	})

	// 窗口背景材质（实色 / 液态玻璃 / 系统毛玻璃）
	settingsDivider()
	matOpts := []string{themeMaterialSolid, themeMaterialGlass, themeMaterialNative}
	matSel := max(slices.Index(matOpts, normalizeThemeMaterial(owner.state.ThemeMaterial)), 0)
	settingsFormRow(m.SettingsThemeMaterialLabel(), m.SettingsThemeMaterialNote(), func() {
		segmented(&matSel, m.SettingsThemeMaterialLabel(),
			m.SettingsThemeMaterialSolid(), m.SettingsThemeMaterialGlass(), m.SettingsThemeMaterialNative()).
			Key("theme-material").OnChange(func() {
			owner.setThemeMaterial(matOpts[matSel])
			owner.markDirty()
		})
	})

	// Claude Code CLI 主题联动（显式 opt-in，含冲突检测与还原）
	settingsDivider()
	owner.settingsSwitchRow("theme-sync-claude", m.SettingsThemeSyncClaudeLabel(), m.SettingsThemeSyncClaudeNote(), owner.state.ThemeSyncClaude, owner.setThemeSyncClaude)
	switch {
	case ph.claudeSyncErr != "":
		banner("claude-sync-err", style.Palette.Danger, func() { smallText(ph.claudeSyncErr, style.Palette.Danger) })
	case owner.state.ThemeSyncClaude && ph.claudeSyncStatus == agent.ClaudeSyncConflict:
		banner("claude-sync-conflict", p.honey, func() {
			smallText(m.SettingsThemeSyncClaudeConflict(cmp.Or(ph.claudeSyncCurrent, m.CommonDefault())), p.honey, style.Grow(1), style.Shrink(1))
			pressable(compactButton(m.SettingsThemeSyncClaudeOverwrite()).Key("claude-sync-overwrite")).OnClick(func() {
				owner.forceSyncClaudeTheme()
			})
		})
	case owner.state.ThemeSyncClaude && ph.claudeSyncStatus == agent.ClaudeSyncOK && ph.claudeSyncCurrent != "":
		banner("claude-sync-ok", p.sage, func() { smallText(m.SettingsThemeSyncClaudeSynced(ph.claudeSyncCurrent), p.sage) })
	}
}

// interfaceSettings 是界面的字号、字重、粗体、图标大小与字体平滑（3 列紧凑排版条）。
func (a *app) interfaceSettings() {
	m := L()
	setType := func(f func(s *uiState)) {
		f(&a.state)
		setUIType(a.state.UIFontSize, a.state.UIWeight, a.state.UIBoldWeight)
		a.saveState()
		a.markDirty()
	}
	settingsSection(m.SettingsInterfaceTitle(), "", nil, func() {
		ui.Row().Key("ui-typo-strip").Style(style.Align(style.Stretch)).Children(func() {
			settingsCompactStepper("ui-size", m.SettingsFontSize(), fmt.Sprintf("%g", fsBody),
				a.state.UIFontSize == 0,
				func(d int) {
					setType(func(s *uiState) {
						next := min(max(fsBody+float32(d), minUIFontSize), maxUIFontSize)
						s.UIFontSize = 0
						if next != defaultUIFontSize {
							s.UIFontSize = next
						}
					})
				},
				func() { setType(func(s *uiState) { s.UIFontSize = 0 }) })
			vline().Style(style.Margin(12, 0))
			settingsCompactStepper("ui-weight", m.SettingsFontWeight(), fmt.Sprint(fwBody),
				a.state.UIWeight == 0,
				func(d int) { setType(func(s *uiState) { s.UIWeight = stepWeight(fwBody, d) }) },
				func() { setType(func(s *uiState) { s.UIWeight = 0 }) })
			vline().Style(style.Margin(12, 0))
			settingsCompactStepper("ui-bold", m.SettingsBoldWeight(), fmt.Sprint(fwBold),
				a.state.UIBoldWeight == 0,
				func(d int) { setType(func(s *uiState) { s.UIBoldWeight = stepWeight(fwBold, d) }) },
				func() { setType(func(s *uiState) { s.UIBoldWeight = 0 }) })
		})
		settingsDivider()
		settingsFormRow(m.SettingsUIFont(), "", func() {
			sel := 0
			if a.state.UIFont == uiFontChoiceSystem {
				sel = 1
			}
			segmented(&sel, m.SettingsUIFont(), m.SettingsUIFontGeist(), m.SettingsUIFontSystem()).OnChange(func() {
				next := uiFontChoiceGeist
				if sel == 1 {
					next = uiFontChoiceSystem
				}
				if a.state.UIFont == next {
					return
				}
				a.state.UIFont = next
				setUIFont(next)
				a.saveState()
				a.markDirty()
			})
		})
		settingsDivider()
		settingsFormRow(m.SettingsIconSize(), "", func() {
			sel := 0
			var labels []string
			for i, s := range iconSizes {
				labels = append(labels, s.label(m))
				if s.size == iconSize {
					sel = i
				}
			}
			segmented(&sel, m.SettingsIconSize(), labels...).Key("icon-size").OnChange(func() {
				iconSize = iconSizes[sel].size
				a.state.IconSize = 0
				if iconSize != defaultIconSize {
					a.state.IconSize = iconSize
				}
				a.saveState()
				a.markDirty()
			})
		})
		settingsDivider()
		smoothSig := ui.NewSignal(uiSmooth)
		settingsFormRow(m.SettingsFontSmoothing(), "", func() {
			ui.Switch(smoothSig, "").Key("ui-smooth").Label(m.SettingsInterfaceFontSmoothing()).OnChange(func() {
				uiSmooth = smoothSig.Peek()
				a.state.UISmooth = uiSmooth
				a.saveState()
				a.markDirty()
			})
		})
	})
}

func (a *app) windowLayoutSettings() {
	owner := a.windowOwner()
	m := L()
	settingsSection(m.SettingsWindowLayoutTitle(), "", nil, func() {
		densitySel := 0
		if normalizePaneDensity(owner.state.PaneDensity) == paneDensityComfortable {
			densitySel = 1
		}
		settingsFormRow(m.SettingsPaneDensityLabel(), "", func() {
			segmented(&densitySel, m.SettingsPaneDensityLabel(), m.SettingsPaneDensityCompact(), m.SettingsPaneDensityComfortable()).
				Key("pane-density").OnChange(func() {
				if densitySel == 1 {
					owner.setPaneDensity(paneDensityComfortable)
				} else {
					owner.setPaneDensity(paneDensityCompact)
				}
				owner.markDirty()
			})
		})
		settingsDivider()
		owner.settingsSwitchRow("inactive-pane-dim", m.SettingsInactivePaneDimLabel(), "", owner.state.InactivePaneDim, owner.setInactivePaneDim)
		settingsDivider()
		a.settingsSwitchRow("proj-meta", m.SettingsProjectMeta(), "", !a.state.ProjectMetaHidden, func(on bool) {
			a.state.ProjectMetaHidden = !on
			a.saveState()
		})
		settingsDivider()
		a.settingsSwitchRow("ws-meta", m.SettingsWorkspaceMeta(), "", !a.state.WorkspaceMetaHidden, func(on bool) {
			a.state.WorkspaceMetaHidden = !on
			a.saveState()
		})
		settingsDivider()
		settingsFormRow(m.SettingsFilesPanel(), "", func() {
			sel := 0
			if a.state.FilesPanelShared {
				sel = 1
			}
			segmented(&sel, m.SettingsFilesPanel(), m.SettingsFilesPanelPerProject(), m.SettingsFilesPanelShared()).
				Key("files-panel").OnChange(func() {
				a.setFilesPanelShared(sel == 1)
				a.markDirty()
			})
		})
		settingsDivider()
		settingsFormRow(m.SettingsGitPlace(), "", func() {
			sel := 1
			if a.state.GitInTabBar {
				sel = 0
			}
			segmented(&sel, m.SettingsGitPlace(), m.SettingsGitPlaceTabBar(), m.SettingsGitPlaceStatusBar()).
				Key("git-place").OnChange(func() {
				a.state.GitInTabBar = sel == 0
				a.branchPop = nil
				a.saveState()
				a.markDirty()
			})
		})
	})
}

func (a *app) fontSettingsSection(title, note, prefix string, picker func(), curSize, defSize float32, setSize func(float32),
	fields func(s *uiState) (*int, *int, *float32, *bool), defLineHeight, maxLineHeight float32,
	setStyle func(func(*uiState)), preview func(), smoothVal bool, setSmooth func(bool)) {
	_, p := curPalette()
	m := L()
	settingsSection(title, note, nil, func() {
		settingsFormRow(m.SettingsFont(), "", picker)
		settingsDivider()
		a.fontTypographyStrip(prefix, curSize, defSize, setSize, fields, defLineHeight, maxLineHeight, setStyle)
		settingsDivider()
		ui.Column().Style(style.Padding(12, cardPad)).Children(func() {
			ui.Column().Style(style.Padding(12), style.Radius(rControl), style.Background(p.code)).Children(preview)
		})
		settingsDivider()
		a.settingsSwitchRow(prefix+"-smooth", m.SettingsFontSmoothing(), "", smoothVal, setSmooth)
	})
}

func (a *app) termFontSettings() {
	m := L()
	a.fontSettingsSection(m.SettingsTerminalTitle(), "", "term",
		func() {
			a.fontPicker(&a.termPick, a.termFamily, m.SettingsTerminalFont(), termFontFamily, m.FontsDefault(defaultTermFontName), a.setTermFamily)
		},
		a.fontSize, defaultFontSize, a.setFontSize,
		func(s *uiState) (*int, *int, *float32, *bool) {
			return &s.TermWeight, &s.TermBoldWeight, &s.TermLineHeight, &s.TermSmooth
		}, defaultTermLineHeight, maxTermLineHeight, a.setTermStyle, a.termPreviewContent, a.state.TermSmooth,
		func(on bool) { a.setTermStyle(func(s *uiState) { s.TermSmooth = on }) })
}

func (a *app) editorFontSettings() {
	m := L()
	a.fontSettingsSection(m.SettingsEditorTitle(), m.SettingsEditorNote(), "ed",
		func() {
			a.fontPicker(&a.editorPick, a.editorFamily, m.SettingsEditorFont(), editorFontFamily, m.FontsDefault(defaultEditorFontName), a.setEditorFamily)
		},
		a.editorSize, defaultEditorFontSize, a.setEditorFontSize,
		func(s *uiState) (*int, *int, *float32, *bool) {
			return &s.EditorWeight, &s.EditorBoldWeight, &s.EditorLineHeight, &s.EditorSmooth
		}, defaultEditorLineHeight, maxEditorLineHeight, a.setEditorStyle, a.editorPreviewContent, a.state.EditorSmooth,
		func(on bool) { a.setEditorStyle(func(s *uiState) { s.EditorSmooth = on }) })
}

// fontTypographyStrip 渲染借鉴 Rex 的 4 列横排排版条（字号 | 字重 | 粗体 | 行高）。
func (a *app) fontTypographyStrip(prefix string, curSize, defSize float32, setSize func(float32),
	fields func(s *uiState) (weight, bold *int, lineHeight *float32, smooth *bool),
	defLineHeight, maxLineHeight float32, setStyle func(f func(s *uiState))) {
	w, b, l, _ := fields(&a.state)
	weight, bold := weightsOf(*w, *b)
	lh := cmp.Or(*l, defLineHeight)
	change := func(f func(w, b *int, l *float32, sm *bool)) {
		setStyle(func(s *uiState) { f(fields(s)) })
		a.markDirty()
	}
	m := L()
	ui.Row().Key(prefix + "-typo-strip").Style(style.Align(style.Stretch)).Children(func() {
		settingsCompactStepper(prefix+"-sz", m.SettingsFontSize(), fmt.Sprintf("%g", curSize),
			curSize == defSize,
			func(d int) { setSize(curSize + float32(d)); a.markDirty() },
			func() { setSize(defSize); a.markDirty() })
		vline().Style(style.Margin(12, 0))
		settingsCompactStepper(prefix+"-wt", m.SettingsFontWeight(), fmt.Sprint(weight),
			*w == 0,
			func(d int) { change(func(w, _ *int, _ *float32, _ *bool) { *w = stepWeight(weight, d) }) },
			func() { change(func(w, _ *int, _ *float32, _ *bool) { *w = 0 }) })
		vline().Style(style.Margin(12, 0))
		settingsCompactStepper(prefix+"-bd", m.SettingsBoldWeight(), fmt.Sprint(bold),
			*b == 0,
			func(d int) { change(func(_, b *int, _ *float32, _ *bool) { *b = stepWeight(bold, d) }) },
			func() { change(func(_, b *int, _ *float32, _ *bool) { *b = 0 }) })
		vline().Style(style.Margin(12, 0))
		settingsCompactStepper(prefix+"-lh", m.SettingsLineHeight(), fmt.Sprintf("%.1f", lh),
			*l == 0,
			func(d int) {
				change(func(_, _ *int, l *float32, _ *bool) { *l = stepLineHeight(lh, d, maxLineHeight) })
			},
			func() { change(func(_, _ *int, l *float32, _ *bool) { *l = 0 }) })
	})
}

// versionLabel 把版本和构建标识（提交加可执行文件时间）写成"0.1.0（提交，有未提交改动，10-18 15:15 构建）"的样子。
// 带上构建时间：同一个提交打两次包时，只看提交分不出窗口和常驻进程哪个旧。两样都没有时只写版本。
func versionLabel(m locales.Messages, version, build string) string {
	rev, _, _ := strings.Cut(build, " ")
	var parts []string
	if rev != "" {
		parts = append(parts, strings.TrimSuffix(rev, "+"))
	}
	if strings.HasSuffix(rev, "+") {
		parts = append(parts, m.SettingsVersionDirty())
	}
	if t, ok := buildTime(build); ok {
		parts = append(parts, m.SettingsVersionBuilt(m.AppDigitsDateTime(t.Local().Format("01-02"), t.Local())))
	}
	if len(parts) == 0 {
		return version
	}
	return m.SettingsVersionDetails(version, strings.Join(parts, m.SettingsVersionSeparator()))
}

func (a *app) aboutSettings() {
	t, p := curPalette()
	m := L()
	d := a.daemon
	stale := d.Build != daemon.Build

	updating, unsupported := a.upgrade.status(d.Pid)
	canUpdate := d.Pid != 0 && stale && !unsupported && d.Build != ""
	// 窗口比常驻进程旧（打开了旧的 Posse.app）时不催更新：更新会把常驻进程换成窗口的旧版本
	windowOlder := false
	if mine, ok := buildTime(daemon.Build); ok {
		if theirs, ok := buildTime(d.Build); ok {
			windowOlder = mine.Before(theirs)
		}
	}

	var staleNote string
	if d.Pid != 0 && stale {
		staleNote = m.SettingsDaemonStale()
		switch {
		case updating:
			staleNote = m.SettingsDaemonUpdating()
		case !canUpdate:
			staleNote = m.SettingsDaemonNeedsRestart()
		case windowOlder:
			staleNote = m.SettingsDaemonWindowOlder()
		}
	}

	settingsSection(m.SettingsAboutDaemon(), staleNote, nil, func() {
		settingsFormRow(m.SettingsAboutWindow(), "", func() {
			ui.Text(versionLabel(m, daemon.Version, daemon.Build)).Style(style.FontSize(fsCode), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
		})
		settingsDivider()
		daemonSub := ""
		if d.Pid != 0 {
			ui.OnCleanup(afterUI(time.Minute, a.markDirty))
			daemonSub = m.SettingsDaemonStarted(fmt.Sprint(d.Pid), agoInline(m, d.StartedAt))
		}
		settingsFormRow(m.SettingsAboutDaemon(), daemonSub, func() {
			switch {
			case d.Pid == 0:
				bodyText(m.SettingsDaemonNotConnected(), style.TextColor(style.Palette.TextMuted))
			case d.Build == "":
				ui.Text(m.SettingsDaemonOldVersion(d.Version)).Style(style.FontSize(fsCode), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
			default:
				ui.Text(versionLabel(m, d.Version, d.Build)).Style(style.FontSize(fsCode), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
			}
		})
		if d.Pid != 0 {
			settingsDivider()
			ui.Row().Style(style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center)).Children(func() {
				badgeCol, badgeText := p.sage, m.SettingsServiceVersionMatch()
				if stale {
					badgeCol, badgeText = p.honey, m.SettingsServiceStale()
				}
				ui.Box().Style(style.Padding(2, 8), style.Radius(rSmall), style.Background(soft(t, badgeCol))).Children(func() {
					smallText(badgeText, badgeCol, style.FontWeight(style.Weight(fwMedium)))
				})
				ui.Spacer()
				if canUpdate {
					update := accentButton
					if windowOlder {
						update = textButton
					}
					b := pressable(update(m.SettingsUpdateDaemon()).Key("upd-daemon"))
					if updating {
						b.Disabled(true)
					}
					b.OnClick(func() {
						a.upgradeDaemon(m, d.Pid, false)
					})
				}
			})
		}
	})

	diagPathRow := func(key, label, path string) {
		row := ui.Row().Key(key).Style(
			style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center),
			style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
		).Role(ui.RoleButton).Label(label)
		row.Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				bodyText(label)
				if path != "" {
					mutedText(shortPath(path), style.Font(monoFont), style.MaxLines(1))
				}
			})
			styledIcon(iconChevron, fsSmall, p.faint)
		})
		row.OnClick(func() {
			if path != "" {
				mygo.Shell.OpenPath(path)
			}
		})
	}
	settingsSection(m.SettingsDiagnosticsTitle(), "", nil, func() {
		logPath := ""
		if a.home != "" {
			logPath = filepath.Join(a.home, "daemon.log")
		}
		diagPathRow("diag-log", m.SettingsOpenLog(), logPath)
		settingsDivider()
		diagPathRow("diag-dir", m.SettingsOpenDataDir(), a.home)
		settingsDivider()
		settingsFormRow(m.SettingsRestartDaemon(), "", func() {
			button := textButton
			if d.Pid != 0 && stale && !canUpdate {
				button = accentButton
			}
			pressable(button(m.SettingsRestartDaemon()).Key("diag-restart")).OnClick(func() {
				a.askRestartDaemon(m)
			})
		})
	})
}

// askRestartDaemon 先确认再停掉常驻进程；下一次轮询连不上 socket 时，窗口用自己的包把它拉起来。
func (a *app) askRestartDaemon(m locales.Messages) {
	a.settingsConfirm(m.SettingsRestartDaemonConfirm(), m.SettingsRestartDaemonBody(max(a.daemon.Running, 0)), m.SettingsRestart(), func() {
		go func() {
			a.call("daemon.stop", nil, nil, 5*time.Second)
			a.refresh()
		}()
	})
}
