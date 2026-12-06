package app

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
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
func settingsCard(c *ui.Context, title, note string, body func()) {
	settingsSection(c, title, note, nil, func() {
		ui.Column(c).Padding(12, cardPad).Gap(12).Children(body)
	})
}

// settingsRow 是左边名称、右边控件的一行。
func settingsRow(c *ui.Context, label string, right func()) {
	ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(c, label).FontSize(fsBody).Grow(1).Shrink(1)
		right()
	})
}

// --- 1. Posse 服务（顶部 Hero：更新 + 常驻进程 + 诊断与数据）

func (a *app) settingsServicePage(c *ui.Context) {
	a.updateSettings(c)
	a.aboutSettings(c)
}

// --- 2. 通用（语言、草稿目录、命令行工具、会话与关闭行为）

func (a *app) settingsGeneralPage(c *ui.Context) {
	a.languageGrouped(c)
	a.chatDirGrouped(c)
	a.cliGrouped(c)
	a.sessionBehaviorGrouped(c)
}

func (a *app) languageGrouped(c *ui.Context) {
	m := L(c)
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
	settingsSection(c, m.SettingsLanguageTitle(), m.SettingsLanguageNote(), nil, func() {
		settingsFormRow(c, m.SettingsLanguageTitle(), "", func() {
			if segmented(c.Key("lang-seg"), &sel, m.SettingsLanguageTitle(), labels...) {
				tag := ""
				if sel > 0 {
					tag = langs[sel-1]
				}
				a.setLocale(tag)
			}
		})
	})
}

func (a *app) chatDirGrouped(c *ui.Context) {
	m := L(c)
	foot := m.ChatSettingsNote()
	if grok := m.ChatGrokNote(); grok != "" {
		foot += "\n" + grok
	}
	settingsSection(c, m.ChatTitle(), foot, nil, func() {
		settingsFormRow(c, shortPath(a.chatPath()), "", func() {
			if a.chatPath() != agent.DefaultChatDir() && pressable(textButton(c.Key("chat-reset"), m.CommonResetToDefault())).Clicked() {
				a.setChatDir("")
			}
			if pressable(textButton(c.Key("chat-pick"), m.ChatChangeFolderButton())).Clicked() {
				go a.pickChatDir(m)
			}
		})
	})
}

func (a *app) cliGrouped(c *ui.Context) {
	owner := a.windowOwner()
	if !owner.cliInfoLoaded {
		owner.refreshCLIInfo()
	}
	info := owner.cliInfo
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	linkText := shortPath(info.LinkPath)

	var status string
	statusColor := t.TextMuted
	switch info.State {
	case cliinstall.StateInstalled:
		status = m.SettingsCLIInstalled(linkText)
		statusColor = p.sage
	case cliinstall.StateOutdated:
		status = m.SettingsCLIOutdated(linkText)
		statusColor = p.honey
	case cliinstall.StateConflict:
		status = m.SettingsCLIConflict(linkText)
		statusColor = t.Danger
	default:
		status = m.SettingsCLINotInstalled(linkText)
	}

	settingsSection(c, m.SettingsCLITitle(), m.SettingsCLIUsage(info.Command), nil, func() {
		ui.Row(c).MinHeight(settingsRowMinHeight()).Padding(8, cardPad).Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, status).FontSize(fsBody).TextColor(statusColor).Wrap()
				ui.Text(c, m.SettingsCLINote()).FontSize(fsSmall).TextColor(t.TextMuted).LineHeight(1.45).Wrap()
			})
			ui.Row(c).Gap(8).AlignItems(ui.Center).Shrink(0).Children(func() {
				if info.State == cliinstall.StateInstalled || info.State == cliinstall.StateOutdated {
					if pressable(textButton(c.Key("cli-rm"), m.SettingsCLIUninstall())).Clicked() {
						owner.uninstallCLICommand()
					}
				}
				label := m.SettingsCLIInstall()
				if info.State == cliinstall.StateInstalled || info.State == cliinstall.StateOutdated {
					label = m.SettingsCLIReinstall()
				}
				if pressable(accentButton(c.Key("cli-inst"), label)).Disabled(info.State == cliinstall.StateConflict).Clicked() {
					owner.installCLICommand(true)
				}
			})
		})
		if info.State == cliinstall.StateInstalled && !info.DirInPATH {
			settingsDivider(c)
			ui.Column(c).Padding(8, cardPad).Children(func() {
				ui.Text(c, m.CliInstalledPathHint(shortPath(filepath.Dir(info.LinkPath)))).FontSize(fsSmall).TextColor(statusColor).LineHeight(1.45).Wrap()
			})
		}
		if info.OtherInPATH != "" {
			settingsDivider(c)
			ui.Column(c).Padding(8, cardPad).Children(func() {
				ui.Text(c, m.SettingsCLIOtherInPATH(shortPath(info.OtherInPATH))).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).LineHeight(1.45).Wrap()
			})
		}
	})
}

func (a *app) sessionBehaviorGrouped(c *ui.Context) {
	m := L(c)
	settingsSection(c, m.SettingsSessionBehaviorTitle(), "", nil, func() {
		restoreOn := a.restoreAll
		settingsFormRow(c, m.SettingsRestoreAll(), m.SettingsRestoreNote(), func() {
			if ui.Switch(c.Key("restoreAll"), &restoreOn).Label(m.SettingsRestoreAll()).Changed() {
				a.setRestoreAll(restoreOn)
			}
		})
		settingsDivider(c)
		closeOn := !a.state.CloseNoConfirm
		settingsFormRow(c, m.SettingsCloseConfirm(), m.SettingsCloseNote(), func() {
			if ui.Switch(c.Key("closeConfirm"), &closeOn).Label(m.SettingsCloseConfirm()).Changed() {
				a.state.CloseNoConfirm = !closeOn
				a.saveState()
			}
		})
	})
}

// --- 3. 个人资料

func (a *app) settingsProfilePage(c *ui.Context) {
	a.profileSettings(c)
}

// --- 4. 外观与界面（三联缩略图 + L0 主题色板卡 + 3 列界面排版 + 主窗口布局）

func (a *app) settingsAppearancePage(c *ui.Context) {
	a.themeSettings(c)
	a.interfaceSettings(c)
	a.windowLayoutSettings(c)
}

// --- 5. 终端与编辑器（终端 4 列排版+预览、选区与链接、编辑器 4 列排版+预览）

func (a *app) settingsTerminalPage(c *ui.Context) {
	a.termFontSettings(c)
	a.terminalInteractionGrouped(c)
	a.editorFontSettings(c)
}

func (a *app) terminalInteractionGrouped(c *ui.Context) {
	m := L(c)
	settingsSection(c, m.SettingsTerminalInteractionTitle(), m.SettingsLinkNote(), nil, func() {
		copyOn := a.state.TermCopyOnSelect
		settingsFormRow(c, m.SettingsCopyOnSelect(), m.SettingsSelectNote(), func() {
			if ui.Switch(c.Key("termCopyOnSelect"), &copyOn).Label(m.SettingsCopyOnSelect()).Changed() {
				a.setCopyOnSelect(copyOn)
			}
		})
		settingsDivider(c)
		clickOpen := a.state.LinkClickOpens
		settingsFormRow(c, m.SettingsLinkClickOpens(), "", func() {
			if ui.Switch(c.Key("linkClickOpens"), &clickOpen).Label(m.SettingsLinkClickOpens()).Changed() {
				a.state.LinkClickOpens = clickOpen
				a.saveState()
			}
		})
		settingsDivider(c)
		swap := a.state.LinkSwapSystem
		settingsFormRow(c, m.SettingsLinkSwapSystem(), "", func() {
			if ui.Switch(c.Key("linkSwapSystem"), &swap).Label(m.SettingsLinkSwapSystem()).Changed() {
				a.state.LinkSwapSystem = swap
				a.saveState()
			}
		})
	})
}

// --- 6. Agent（各家开关 + 权限模式 + 套餐用量）

func (a *app) settingsAgentPage(c *ui.Context) {
	a.agentSettings(c)
	a.permissionSettings(c)
	a.planSettings(c)
}

// --- 7. 通知与防休眠（通知 + 防休眠 + 隐私屏保，三张分组卡片直接平铺）

func (a *app) settingsNotifyPage(c *ui.Context) {
	a.notifySettings(c)
	a.awakeSettings(c)
	a.screenSaverSection(c)
}

func (a *app) screenSaverSection(c *ui.Context) {
	owner := a.windowOwner()
	if !owner.ssIsDarwin() {
		return
	}
	m := L(c)
	settingsSection(c, m.ScreenSaverTitle(), m.ScreenSaverNote(), func() {
		if pressable(compactButton(c.Key("ss-start-now"), m.ScreenSaverStartNow())).Clicked() {
			owner.startScreenSaver()
		}
	}, func() {
		ui.Column(c).Padding(12, cardPad).Gap(12).Children(func() {
			owner.screenSaverControls(c)
		})
	})
}

// --- 细项实现

func (a *app) awakeSettings(c *ui.Context) {
	st := a.daemon.Awake
	t, m := c.Theme(), L(c)

	settingsSection(c, m.SettingsAwakeTitle(), m.SettingsAwakeNote(), nil, func() {
		if st == nil {
			ui.Column(c).Padding(12, cardPad).Children(func() {
				ui.Text(c, m.SettingsUpdateDaemonFirst()).FontSize(fsBody).TextColor(t.TextMuted)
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
		settingsFormRow(c, m.SettingsAwakeTitle(), awakeTip(m, st), func() {
			if segmented(c.Key("awake-seg"), &sel, m.SettingsAwakeTitle(), labels...) {
				a.setAwake(awakeModes[sel].mode)
			}
		})
	})
}

// notifySettings 是系统通知和 Dock 角标。通知由窗口发，关掉窗口后就不再有。
func (a *app) notifySettings(c *ui.Context) {
	m := L(c)
	settingsSection(c, m.SettingsNotifyTitle(), m.SettingsNotifyNote(), nil, func() {
		notify, badge := !a.state.NotifyOff, !a.state.BadgeOff
		settingsFormRow(c, m.SettingsNotifySystem(), "", func() {
			if ui.Switch(c.Key("notify"), &notify).Label(m.SettingsNotifySystem()).Changed() {
				a.state.NotifyOff = !notify
				a.saveState()
			}
		})
		settingsDivider(c)
		settingsFormRow(c, m.SettingsNotifyBadge(), "", func() {
			if ui.Switch(c.Key("badge"), &badge).Label(m.SettingsNotifyBadge()).Changed() {
				a.state.BadgeOff = !badge
				a.saveState()
				a.updateBadge()
			}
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
	{agent.PermissionAsk, locales.Messages.SettingsPermissionAsk, locales.Messages.SettingsPermissionAskTip},
}

func (a *app) permissionSettings(c *ui.Context) {
	m := L(c)
	sel := 0
	var labels []string
	for i, pm := range permissionModes {
		labels = append(labels, pm.seg(m))
		if pm.mode == a.permission {
			sel = i
		}
	}
	settingsSection(c, m.SettingsPermissionTitle(), m.SettingsPermissionNote(), nil, func() {
		settingsFormRow(c, m.SettingsPermissionTitle(), permissionModes[sel].tip(m), func() {
			if segmented(c.Key("perm-seg"), &sel, m.SettingsPermissionTitle(), labels...) {
				a.setPermission(permissionModes[sel].mode)
			}
		})
	})
}

type agentOrderDrag struct{ name string }

// agentSettings 是各家 agent 的开关与顺序：支持上下拖动调整默认优先顺序，关掉的不出现在新建会话、派发任务和手机里。
func (a *app) agentSettings(c *ui.Context) {
	p, m := colors(c.Theme()), L(c)
	installed := a.installedAgents()
	settingsSection(c, m.SettingsAgentsTitle(), m.SettingsAgentsNote(), nil, func() {
		for i, name := range installed {
			if i > 0 {
				settingsDivider(c)
			}
			name := name
			on := !slices.Contains(a.disabled, name)
			slot := ui.Box(c.Key("ag-slot:" + name)).Children(func() {
				row := ui.Row(c.Key("ag-row:"+name)).MinHeight(settingsRowMinHeight()).Padding(8, cardPad).Gap(12).AlignItems(ui.Center)
				row.Children(func() {
					if len(installed) > 1 {
						ui.Icon(c, iconGrip).FontSize(smallIcon()).TextColor(p.faint).Shrink(0)
					}
					agentIcon(c, name, iconSize)
					ui.Text(c, agentTitle(name)).FontSize(fsBody).Grow(1).Shrink(1)
					if ui.Switch(c.Key("agent:"+name), &on).Label(agentTitle(name)).Changed() {
						a.setAgentEnabled(name, on)
					}
				})
				if len(installed) > 1 {
					row.Drag(agentOrderDrag{name})
					if row.Dragging() {
						row.Opacity(0.4)
					}
				}
			})
			if len(installed) > 1 {
				if d, over := ui.DragOver[agentOrderDrag](slot); over && d.name != name {
					navDropMark(c, slot, slices.Index(installed, d.name) < slices.Index(installed, name))
				}
				if d, ok := ui.Drop[agentOrderDrag](slot); ok && d.name != name {
					a.setAgentOrder(moveID(installed, d.name, name))
					c.AnimationFrame()
				}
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
func (a *app) themeSettings(c *ui.Context) {
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
	}
	t, m := c.Theme(), L(c)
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
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if pressable(compactIconButton(c.Key("new-theme-btn"), iconPlus, m.SettingsThemeNew())).Clicked() {
				owner.openNewThemeEditor(m, t.Dark)
			}
			if pressable(compactButton(c.Key("import-theme-btn"), m.SettingsThemeImport())).Clicked() {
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
			}
			if pressable(compactButton(c.Key("export-theme-btn"), m.SettingsThemeExport())).Clicked() {
				owner.promptExportTheme(m, owner.activeResolvedTheme(t.Dark))
			}
			if pressable(compactTintButton(c.Key("open-theme-picker"), m.SettingsThemeQuickPreview())).
				Tooltip(owner.withKey(m.SettingsThemeQuickPreview(), "switchTheme")).Clicked() {
				owner.openThemePicker(themePickerHostSettings)
			}
		})
	}

	settingsSection(c, m.SettingsThemeTitle(), m.SettingsThemeNote(), rightAction, func() {
		// 三联视觉缩略图：跟随系统 / 浅色 / 深色
		ui.Row(c.Key("theme-thumbs")).Padding(16, cardPad).Gap(12).Children(func() {
			for i, md := range modes {
				selected := i == sel
				opt := ui.Column(c.Key("scheme:" + md.id)).Grow(1).Shrink(1).Basis(0).MinWidth(0).Gap(6).
					AlignItems(ui.Center).Role(ui.RoleRadio).Checked(selected).Label(md.label)
				if alwaysDark && md.id == "light" {
					opt.Opacity(0.55).Tooltip(m.SettingsThemeAlwaysDarkNote())
				}
				opt.Children(func() {
					thumb := ui.Box(c).WidthPercent(100).Height(settingsSchemeThumbHeight()).Radius(rControl)
					settingsSelectRing(c, thumb, selected)
					modeName := md.id
					thumbSel := selected
					thumb.Draw(func(painter *ui.Painter, r ui.Rect) {
						paintSchemeThumb(painter, r, modeName, ui.Color{}, thumbSel)
					})
					lbl := ui.Text(c, md.label).FontSize(fsSmall)
					if selected {
						lbl.FontWeight(fwMedium).TextColor(t.Text)
					} else {
						lbl.TextColor(t.TextMuted)
					}
				})
				if opt.Clicked() && i != sel {
					owner.setAppearanceMode(themeSources[i])
				}
			}
		})
		a.pluginThemeSwatches(c)
	})
}

// pluginThemeSwatches 在主题卡片内渲染内置 8 套精选与 L0 插件主题：
// 默认按 4 列均匀网格展示「主题家族」（8 套内置恰好 4×2 齐整）；展开「分别指定浅色与深色主题」后支持自由混搭。
func (a *app) pluginThemeSwatches(c *ui.Context) {
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
	}
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	zh := isChineseLocale(c)

	const cols = 4
	_, alwaysDark := owner.activeThemeAlwaysDark()
	if !owner.state.ThemeSplit {
		settingsDivider(c)
		ui.Column(c.Key("preset-families")).Padding(12, cardPad).Gap(8).Children(func() {
			// 始终深色提示内联固定在「配色预设」同一标题行右侧（恒定单行高），切主题时零垂直位移、不抖动。
			ui.Row(c.Key("preset-head")).Height(settingsPresetHeadHeight()).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, m.SettingsThemePresets()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).Shrink(0)
				ui.Spacer(c)
				if alwaysDark && owner.state.Theme != "dark" {
					ui.Row(c.Key("always-dark-note")).Gap(4).AlignItems(ui.Center).Shrink(1).MinWidth(0).Tooltip(m.SettingsThemeAlwaysDarkNote()).Children(func() {
						ui.Icon(c, iconInfo).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
						ui.Text(c, m.SettingsThemeAlwaysDarkNote()).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1)
					})
				}
			})
			ui.Column(c).Gap(12).Children(func() {
				for start := 0; start < len(ph.families); start += cols {
					end := min(start+cols, len(ph.families))
					ui.Row(c.Key(fmt.Sprintf("fam-row:%d", start))).Gap(8).AlignItems(ui.Start).Children(func() {
						for i := start; i < end; i++ {
							f := ph.families[i]
							selected := owner.isThemeFamilySelected(f)
							bg, fg, accent, dots := familyPreviewColors(f, t.Dark || f.AlwaysDark)
							name := themeFamilyLabel(m, zh, f)
							btn := ui.Column(c.Key("fam:" + f.ID)).Grow(1).Shrink(1).Basis(0).MinWidth(0).Gap(4).
								AlignItems(ui.Center).Role(ui.RoleRadio).Checked(selected).Label(name)
							btn.Children(func() {
								sw := ui.Box(c).WidthPercent(100).Height(settingsSwatchHeight()).Radius(rControl)
								settingsSelectRing(c, sw, selected)
								swSel := selected
								sw.Draw(func(painter *ui.Painter, r ui.Rect) {
									paintThemeSwatch(painter, r, bg, fg, accent, dots, swSel)
								})
								lbl := ui.Text(c, name).FontSize(fsSmall).SingleLine()
								if selected {
									lbl.FontWeight(fwMedium).TextColor(t.Text)
								} else {
									lbl.TextColor(t.TextMuted)
								}
								if f.AlwaysDark {
									ui.Box(c).Padding(0, 6).Radius(rSmall).Background(p.fill).Children(func() {
										ui.Text(c, m.SettingsThemeAlwaysDarkBadge()).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
									})
								}
							})
							if btn.Clicked() && !selected {
								owner.selectThemeFamily(f, true)
							}
							famCopy := f
							contextMenu(c, btn, func(pm *popMenu) {
								var singleOpt *pluginThemeOption
								if famCopy.Light != nil && famCopy.Dark == nil {
									singleOpt = famCopy.Light
								} else if famCopy.Dark != nil && famCopy.Light == nil {
									singleOpt = famCopy.Dark
								}
								editable := !famCopy.Builtin && singleOpt != nil && owner.isSingleThemeCustomPlugin(famCopy.PluginID)
								if editable {
									if pm.Item(m.SettingsThemeEditMenu()).Icon(iconScratch).Chosen() {
										owner.openEditThemeEditor(*singleOpt)
									}
								}
								resolveFamilyVariant := func() (plugin.ResolvedTheme, bool) {
									seedDark := t.Dark || famCopy.AlwaysDark
									switch {
									case seedDark && famCopy.Dark != nil:
										return famCopy.Dark.Resolved, true
									case !seedDark && famCopy.Light != nil:
										return famCopy.Light.Resolved, false
									case famCopy.Dark != nil:
										return famCopy.Dark.Resolved, true
									case famCopy.Light != nil:
										return famCopy.Light.Resolved, false
									default:
										return plugin.DefaultResolvedTheme(seedDark), seedDark
									}
								}
								if pm.Item(m.SettingsThemeDuplicateMenu()).Icon(iconCopy).Chosen() {
									seed, seedDark := resolveFamilyVariant()
									owner.openDuplicateThemeEditor(m, name, seedDark, seed)
								}
								if pm.Item(m.SettingsThemeExportMenu()).Icon(iconSave).Chosen() {
									seed, _ := resolveFamilyVariant()
									if strings.TrimSpace(seed.Name) == "" {
										seed.Name = name
									}
									owner.promptExportTheme(m, seed)
								}
								if editable {
									pm.Separator()
									if pm.Item(m.SettingsThemeDeleteMenu()).Icon(iconTrash).Danger().Chosen() {
										pid := famCopy.PluginID
										delName := name
										owner.settingsConfirm(
											m.SettingsThemeDeleteTitle(delName),
											m.SettingsThemeDeleteBody(),
											m.CommonDelete(),
											func() { owner.deleteCustomTheme(pid) },
										)
									}
								}
							})
						}
						for pad := end - start; pad < cols; pad++ {
							ui.Box(c).Grow(1).Shrink(1).Basis(0).MinWidth(0)
						}
					})
				}
			})
		})
	} else {
		renderStrip := func(key, label, currentID string, darkStrip bool, opts []pluginThemeOption, onSelect func(id string)) {
			settingsDivider(c)
			ui.Column(c.Key(key)).Padding(12, cardPad).Gap(8).Children(func() {
				ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
				defTheme := plugin.DefaultResolvedTheme(darkStrip)
				defDots := make([]ui.Color, len(defTheme.Palette.Data))
				for i, dc := range defTheme.Palette.Data {
					defDots[i] = pluginColor(dc)
				}
				type swatchItem struct {
					id       string
					rawID    string
					pluginID string
					name     string
					builtin  bool
					opt      *pluginThemeOption
					resolved plugin.ResolvedTheme
					bg       ui.Color
					fg       ui.Color
					accent   ui.Color
					dots     []ui.Color
				}
				items := []swatchItem{{
					id: "", name: m.SettingsThemeBuiltin(), builtin: true, resolved: defTheme,
					bg: pluginColor(defTheme.UI.Background), fg: pluginColor(defTheme.UI.Text),
					accent: pluginColor(defTheme.UI.Accent), dots: defDots,
				}}
				for i := range opts {
					o := opts[i]
					optCopy := o
					dots := make([]ui.Color, 0, len(o.Resolved.Palette.Data))
					for _, dc := range o.Resolved.Palette.Data {
						dots = append(dots, pluginColor(dc))
					}
					items = append(items, swatchItem{
						id: o.ID, rawID: o.RawID, pluginID: o.PluginID, name: themeOptionName(zh, o),
						builtin: o.Builtin, opt: &optCopy, resolved: o.Resolved,
						bg: pluginColor(o.Resolved.UI.Background), fg: pluginColor(o.Resolved.UI.Text),
						accent: pluginColor(o.Resolved.UI.Accent), dots: dots,
					})
				}
				ui.Column(c).Gap(12).Children(func() {
					for start := 0; start < len(items); start += cols {
						end := min(start+cols, len(items))
						ui.Row(c.Key(fmt.Sprintf("%s-row:%d", key, start))).Gap(8).AlignItems(ui.Start).Children(func() {
							for i := start; i < end; i++ {
								item := items[i]
								selected := item.id == currentID || (item.rawID != "" && !strings.Contains(currentID, ":") && item.rawID == currentID)
								btn := ui.Column(c.Key("sw:" + item.id)).Grow(1).Shrink(1).Basis(0).MinWidth(0).Gap(4).
									AlignItems(ui.Center).Role(ui.RoleRadio).Checked(selected).Label(item.name)
								btn.Children(func() {
									sw := ui.Box(c).WidthPercent(100).Height(settingsSwatchHeight()).Radius(rControl)
									settingsSelectRing(c, sw, selected)
									swSel := selected
									sw.Draw(func(painter *ui.Painter, r ui.Rect) {
										paintThemeSwatch(painter, r, item.bg, item.fg, item.accent, item.dots, swSel)
									})
									lbl := ui.Text(c, item.name).FontSize(fsSmall).SingleLine()
									if selected {
										lbl.FontWeight(fwMedium).TextColor(t.Text)
									} else {
										lbl.TextColor(t.TextMuted)
									}
								})
								if btn.Clicked() && !selected {
									onSelect(item.id)
								}
								itCopy := item
								contextMenu(c, btn, func(pm *popMenu) {
									editable := !itCopy.builtin && itCopy.opt != nil && owner.isSingleThemeCustomPlugin(itCopy.pluginID)
									if editable {
										if pm.Item(m.SettingsThemeEditMenu()).Icon(iconScratch).Chosen() {
											owner.openEditThemeEditor(*itCopy.opt)
										}
									}
									if pm.Item(m.SettingsThemeDuplicateMenu()).Icon(iconCopy).Chosen() {
										owner.openDuplicateThemeEditor(m, itCopy.name, darkStrip, itCopy.resolved)
									}
									if pm.Item(m.SettingsThemeExportMenu()).Icon(iconSave).Chosen() {
										res := itCopy.resolved
										if strings.TrimSpace(res.Name) == "" {
											res.Name = itCopy.name
										}
										owner.promptExportTheme(m, res)
									}
									if editable {
										pm.Separator()
										if pm.Item(m.SettingsThemeDeleteMenu()).Icon(iconTrash).Danger().Chosen() {
											pid := itCopy.pluginID
											delName := itCopy.name
											owner.settingsConfirm(
												m.SettingsThemeDeleteTitle(delName),
												m.SettingsThemeDeleteBody(),
												m.CommonDelete(),
												func() { owner.deleteCustomTheme(pid) },
											)
										}
									}
								})
							}
							for pad := end - start; pad < cols; pad++ {
								ui.Box(c).Grow(1).Shrink(1).Basis(0).MinWidth(0)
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

	// 若探测到本机 Ghostty 主题，且存在对应文件，提供一键导入快捷行
	owner.ensureGhosttyThemeDetected()
	if ph.ghosttyPath != "" {
		settingsDivider(c)
		settingsFormRow(c, m.SettingsThemeImportGhostty(ph.ghosttyName), shortPath(ph.ghosttyPath), func() {
			if pressable(compactButton(c.Key("import-ghostty"), m.SettingsThemeImport())).Clicked() {
				owner.importThemeFromPath(ph.ghosttyPath)
			}
		})
	}
	if ph.themeImportErr != "" {
		ui.Row(c.Key("theme-import-err")).Margin(0, cardPad, 12, cardPad).Padding(8, 12).Radius(rControl).
			Background(soft(t, t.Danger)).AlignItems(ui.Center).Children(func() {
			ui.Text(c, ph.themeImportErr).FontSize(fsSmall).TextColor(t.Danger)
		})
	} else if ph.themeImportName != "" {
		ui.Row(c.Key("theme-import-ok")).Margin(0, cardPad, 12, cardPad).Padding(8, 12).Radius(rControl).
			Background(soft(t, p.sage)).AlignItems(ui.Center).Children(func() {
			ui.Text(c, m.SettingsThemeImportSuccess(ph.themeImportName)).FontSize(fsSmall).TextColor(p.sage)
		})
	} else if ph.themeExportErr != "" {
		ui.Row(c.Key("theme-export-err")).Margin(0, cardPad, 12, cardPad).Padding(8, 12).Radius(rControl).
			Background(soft(t, t.Danger)).AlignItems(ui.Center).Children(func() {
			ui.Text(c, ph.themeExportErr).FontSize(fsSmall).TextColor(t.Danger)
		})
	} else if ph.themeExportName != "" {
		ui.Row(c.Key("theme-export-ok")).Margin(0, cardPad, 12, cardPad).Padding(8, 12).Radius(rControl).
			Background(soft(t, p.sage)).AlignItems(ui.Center).Gap(8).Tooltip(ph.themeExportPath).Children(func() {
			ui.Text(c, m.SettingsThemeExportSuccess(ph.themeExportName)).FontSize(fsSmall).TextColor(p.sage).Shrink(0)
			if ph.themeExportPath != "" {
				ui.Text(c, shortPath(ph.themeExportPath)).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1)
			}
		})
	}

	// 强调色微调行：跟随主题 + 6 颗精选强调色圆点
	settingsDivider(c)
	settingsFormRow(c, m.SettingsThemeAccentLabel(), m.SettingsThemeAccentNote(), func() {
		ui.Row(c.Key("theme-accent-bar")).Gap(6).AlignItems(ui.Center).Children(func() {
			autoSel := strings.TrimSpace(owner.state.ThemeAccent) == ""
			autoBtn := ui.ButtonBase(c.Key("accent-auto")).Height(sz(24)).Padding(0, 8).Radius(full(sz(24))).
				Role(ui.RoleRadio).Checked(autoSel).Label(m.SettingsThemeAccentAuto())
			if autoSel {
				autoBtn.Background(p.tint)
			} else if autoBtn.Hovered() {
				autoBtn.Background(p.fillHi)
			} else {
				autoBtn.Background(p.fill)
			}
			autoBtn.Children(func() {
				lbl := ui.Text(c, m.SettingsThemeAccentAuto()).FontSize(fsSmall).SingleLine()
				if autoSel {
					lbl.FontWeight(fwMedium).TextColor(t.Accent)
				} else {
					lbl.TextColor(t.TextMuted)
				}
			})
			if autoBtn.Clicked() && !autoSel {
				owner.setThemeAccent("")
			}
			for _, ap := range themeAccentPresets {
				preset := ap
				sel := strings.EqualFold(owner.state.ThemeAccent, preset.hex)
				lbl := preset.label(m)
				dot := ui.ButtonBase(c.Key("accent:"+preset.hex)).Size(sz(22), sz(22)).Radius(full(sz(22))).
					Role(ui.RoleRadio).Checked(sel).Label(lbl).Tooltip(lbl)
				ringCol := t.Text
				fillCol := preset.color
				dot.Draw(func(painter *ui.Painter, r ui.Rect) {
					paintAccentDot(painter, r, fillCol, ringCol, sel)
				})
				if dot.Clicked() && !sel {
					owner.setThemeAccent(preset.hex)
				}
			}
		})
	})

	settingsDivider(c)
	settingsFormRow(c, m.SettingsThemeSplitLabel(), m.SettingsThemeSplitNote(), func() {
		split := owner.state.ThemeSplit
		if ui.Switch(c.Key("theme-split"), &split).Label(m.SettingsThemeSplitLabel()).Changed() {
			owner.alignThemeSplit(split, t.Dark)
		}
	})

	// 窗口背景材质（实色 / 液态玻璃 / 系统毛玻璃）
	settingsDivider(c)
	matOpts := []string{themeMaterialSolid, themeMaterialGlass, themeMaterialNative}
	matSel := max(slices.Index(matOpts, normalizeThemeMaterial(owner.state.ThemeMaterial)), 0)
	settingsFormRow(c, m.SettingsThemeMaterialLabel(), m.SettingsThemeMaterialNote(), func() {
		if segmented(c.Key("theme-material"), &matSel, m.SettingsThemeMaterialLabel(),
			m.SettingsThemeMaterialSolid(), m.SettingsThemeMaterialGlass(), m.SettingsThemeMaterialNative()) {
			owner.setThemeMaterial(matOpts[matSel])
		}
	})

	// Claude Code CLI 主题联动（显式 opt-in，含冲突检测与还原）
	settingsDivider(c)
	syncClaude := owner.state.ThemeSyncClaude
	settingsFormRow(c, m.SettingsThemeSyncClaudeLabel(), m.SettingsThemeSyncClaudeNote(), func() {
		if ui.Switch(c.Key("theme-sync-claude"), &syncClaude).Label(m.SettingsThemeSyncClaudeLabel()).Changed() {
			owner.setThemeSyncClaude(syncClaude)
		}
	})
	if ph.claudeSyncErr != "" {
		ui.Row(c.Key("claude-sync-err")).Margin(0, cardPad, 12, cardPad).Padding(8, 12).Radius(rControl).
			Background(soft(t, t.Danger)).AlignItems(ui.Center).Children(func() {
			ui.Text(c, ph.claudeSyncErr).FontSize(fsSmall).TextColor(t.Danger).Wrap()
		})
	} else if owner.state.ThemeSyncClaude && ph.claudeSyncStatus == agent.ClaudeSyncConflict {
		ui.Row(c.Key("claude-sync-conflict")).Margin(0, cardPad, 12, cardPad).Padding(8, 12).Gap(8).Radius(rControl).
			Background(soft(t, p.honey)).AlignItems(ui.Center).Children(func() {
			ui.Text(c, m.SettingsThemeSyncClaudeConflict(cmp.Or(ph.claudeSyncCurrent, m.CommonDefault()))).FontSize(fsSmall).TextColor(p.honey).Grow(1).Shrink(1).Wrap()
			if pressable(compactButton(c.Key("claude-sync-force"), m.SettingsThemeSyncClaudeOverwrite())).Clicked() {
				owner.forceSyncClaudeTheme()
			}
		})
	} else if owner.state.ThemeSyncClaude && ph.claudeSyncStatus == agent.ClaudeSyncOK && ph.claudeSyncCurrent != "" {
		ui.Row(c.Key("claude-sync-ok")).Margin(0, cardPad, 12, cardPad).Padding(8, 12).Radius(rControl).
			Background(soft(t, p.sage)).AlignItems(ui.Center).Children(func() {
			ui.Text(c, m.SettingsThemeSyncClaudeSynced(ph.claudeSyncCurrent)).FontSize(fsSmall).TextColor(p.sage)
		})
	}
}

// interfaceSettings 是界面的字号、字重、粗体、图标大小与字体平滑（3 列紧凑排版条）。
func (a *app) interfaceSettings(c *ui.Context) {
	m := L(c)
	setType := func(f func(s *uiState)) {
		f(&a.state)
		setUIType(a.state.UIFontSize, a.state.UIWeight, a.state.UIBoldWeight)
		a.saveState()
	}
	settingsSection(c, m.SettingsInterfaceTitle(), m.SettingsInterfaceNote(), nil, func() {
		ui.Row(c.Key("ui-typo-strip")).AlignItems(ui.Stretch).Children(func() {
			settingsCompactStepper(c, "ui-size", m.SettingsFontSize(), fmt.Sprintf("%g", fsBody),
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
			vline(c).Margin(12, 0)
			settingsCompactStepper(c, "ui-weight", m.SettingsFontWeight(), fmt.Sprint(fwBody),
				a.state.UIWeight == 0,
				func(d int) { setType(func(s *uiState) { s.UIWeight = stepWeight(fwBody, d) }) },
				func() { setType(func(s *uiState) { s.UIWeight = 0 }) })
			vline(c).Margin(12, 0)
			settingsCompactStepper(c, "ui-bold", m.SettingsBoldWeight(), fmt.Sprint(fwBold),
				a.state.UIBoldWeight == 0,
				func(d int) { setType(func(s *uiState) { s.UIBoldWeight = stepWeight(fwBold, d) }) },
				func() { setType(func(s *uiState) { s.UIBoldWeight = 0 }) })
		})
		settingsDivider(c)
		settingsFormRow(c, m.SettingsIconSize(), "", func() {
			sel := 0
			var labels []string
			for i, s := range iconSizes {
				labels = append(labels, s.label(m))
				if s.size == iconSize {
					sel = i
				}
			}
			if segmented(c.Key("icon-sz"), &sel, m.SettingsIconSize(), labels...) {
				iconSize = iconSizes[sel].size
				a.state.IconSize = 0
				if iconSize != defaultIconSize {
					a.state.IconSize = iconSize
				}
				a.saveState()
			}
		})
		settingsDivider(c)
		smooth := uiSmooth
		settingsFormRow(c, m.SettingsFontSmoothing(), "", func() {
			if ui.Switch(c.Key("ui-smooth"), &smooth).Label(m.SettingsInterfaceFontSmoothing()).Changed() {
				uiSmooth = smooth
				a.state.UISmooth = uiSmooth
				a.saveState()
			}
		})
	})
}

func (a *app) windowLayoutSettings(c *ui.Context) {
	owner := a.windowOwner()
	m := L(c)
	settingsSection(c, m.SettingsWindowLayoutTitle(), "", nil, func() {
		densitySel := 0
		if normalizePaneDensity(owner.state.PaneDensity) == paneDensityComfortable {
			densitySel = 1
		}
		settingsFormRow(c, m.SettingsPaneDensityLabel(), "", func() {
			if segmented(c.Key("pane-density"), &densitySel, m.SettingsPaneDensityLabel(), m.SettingsPaneDensityCompact(), m.SettingsPaneDensityComfortable()) {
				if densitySel == 1 {
					owner.setPaneDensity(paneDensityComfortable)
				} else {
					owner.setPaneDensity(paneDensityCompact)
				}
			}
		})
		settingsDivider(c)
		dimInactive := owner.state.InactivePaneDim
		settingsFormRow(c, m.SettingsInactivePaneDimLabel(), m.SettingsInactivePaneDimNote(), func() {
			if ui.Switch(c.Key("inactive-pane-dim"), &dimInactive).Label(m.SettingsInactivePaneDimLabel()).Changed() {
				owner.setInactivePaneDim(dimInactive)
			}
		})
		settingsDivider(c)
		projMeta := !a.state.ProjectMetaHidden
		settingsFormRow(c, m.SettingsProjectMeta(), "", func() {
			if ui.Switch(c.Key("proj-meta"), &projMeta).Label(m.SettingsProjectMeta()).Changed() {
				a.state.ProjectMetaHidden = !projMeta
				a.saveState()
			}
		})
		settingsDivider(c)
		wsMeta := !a.state.WorkspaceMetaHidden
		settingsFormRow(c, m.SettingsWorkspaceMeta(), "", func() {
			if ui.Switch(c.Key("ws-meta"), &wsMeta).Label(m.SettingsWorkspaceMeta()).Changed() {
				a.state.WorkspaceMetaHidden = !wsMeta
				a.saveState()
			}
		})
		settingsDivider(c)
		settingsFormRow(c, m.SettingsFilesPanel(), "", func() {
			sel := 0
			if a.state.FilesPanelShared {
				sel = 1
			}
			if segmented(c.Key("files-panel"), &sel, m.SettingsFilesPanel(), m.SettingsFilesPanelPerProject(), m.SettingsFilesPanelShared()) {
				a.setFilesPanelShared(sel == 1)
			}
		})
		settingsDivider(c)
		settingsFormRow(c, m.SettingsGitPlace(), "", func() {
			sel := 1
			if a.state.GitInTabBar {
				sel = 0
			}
			if segmented(c.Key("git-place"), &sel, m.SettingsGitPlace(), m.SettingsGitPlaceTabBar(), m.SettingsGitPlaceStatusBar()) {
				a.state.GitInTabBar = sel == 0
				a.branchPop = nil
				a.saveState()
			}
		})
	})
}

func (a *app) termFontSettings(c *ui.Context) {
	m := L(c)
	settingsSection(c, m.SettingsTerminalTitle(), m.SettingsTerminalNote(), nil, func() {
		settingsFormRow(c, m.SettingsFont(), "", func() {
			a.fontPicker(c, &a.termPick, a.termFamily, m.SettingsTerminalFont(), termFontFamily, m.FontsDefault(defaultTermFontName), a.setTermFamily)
		})
		settingsDivider(c)
		a.fontTypographyStrip(c, "term", a.fontSize, defaultFontSize, a.setFontSize,
			func(s *uiState) (*int, *int, *float32, *bool) {
				return &s.TermWeight, &s.TermBoldWeight, &s.TermLineHeight, &s.TermSmooth
			}, defaultTermLineHeight, maxTermLineHeight, a.setTermStyle)
		settingsDivider(c)
		ui.Column(c).Padding(12, cardPad).Children(func() {
			ui.Column(c).Padding(12).Radius(rControl).Background(colors(c.Theme()).code).Children(func() {
				a.termPreviewContent(c)
			})
		})
		settingsDivider(c)
		smooth := a.state.TermSmooth
		settingsFormRow(c, m.SettingsFontSmoothing(), "", func() {
			if ui.Switch(c.Key("term-smooth"), &smooth).Label(m.SettingsFontSmoothing()).Changed() {
				a.setTermStyle(func(s *uiState) { s.TermSmooth = smooth })
			}
		})
	})
}

func (a *app) editorFontSettings(c *ui.Context) {
	m := L(c)
	settingsSection(c, m.SettingsEditorTitle(), m.SettingsEditorNote(), nil, func() {
		settingsFormRow(c, m.SettingsFont(), "", func() {
			a.fontPicker(c, &a.editorPick, a.editorFamily, m.SettingsEditorFont(), editorFontFamily, m.FontsDefault(defaultEditorFontName), a.setEditorFamily)
		})
		settingsDivider(c)
		a.fontTypographyStrip(c, "ed", a.editorSize, defaultEditorFontSize, a.setEditorFontSize,
			func(s *uiState) (*int, *int, *float32, *bool) {
				return &s.EditorWeight, &s.EditorBoldWeight, &s.EditorLineHeight, &s.EditorSmooth
			}, defaultEditorLineHeight, maxEditorLineHeight, a.setEditorStyle)
		settingsDivider(c)
		ui.Column(c).Padding(12, cardPad).Children(func() {
			ui.Column(c).Padding(12).Radius(rControl).Background(colors(c.Theme()).code).Children(func() {
				a.editorPreviewContent(c)
			})
		})
		settingsDivider(c)
		smooth := a.state.EditorSmooth
		settingsFormRow(c, m.SettingsFontSmoothing(), "", func() {
			if ui.Switch(c.Key("ed-smooth"), &smooth).Label(m.SettingsFontSmoothing()).Changed() {
				a.setEditorStyle(func(s *uiState) { s.EditorSmooth = smooth })
			}
		})
	})
}

// fontTypographyStrip 渲染借鉴 Rex 的 4 列横排排版条（字号 | 字重 | 粗体 | 行高）。
func (a *app) fontTypographyStrip(c *ui.Context, prefix string, curSize, defSize float32, setSize func(float32),
	fields func(s *uiState) (weight, bold *int, lineHeight *float32, smooth *bool),
	defLineHeight, maxLineHeight float32, setStyle func(f func(s *uiState))) {
	w, b, l, _ := fields(&a.state)
	weight, bold := weightsOf(*w, *b)
	lh := cmp.Or(*l, defLineHeight)
	change := func(f func(w, b *int, l *float32, sm *bool)) {
		setStyle(func(s *uiState) { f(fields(s)) })
	}
	m := L(c)
	ui.Row(c.Key(prefix + "-typo-strip")).AlignItems(ui.Stretch).Children(func() {
		settingsCompactStepper(c, prefix+"-sz", m.SettingsFontSize(), fmt.Sprintf("%g", curSize),
			curSize == defSize,
			func(d int) { setSize(curSize + float32(d)) },
			func() { setSize(defSize) })
		vline(c).Margin(12, 0)
		settingsCompactStepper(c, prefix+"-wt", m.SettingsFontWeight(), fmt.Sprint(weight),
			*w == 0,
			func(d int) { change(func(w, _ *int, _ *float32, _ *bool) { *w = stepWeight(weight, d) }) },
			func() { change(func(w, _ *int, _ *float32, _ *bool) { *w = 0 }) })
		vline(c).Margin(12, 0)
		settingsCompactStepper(c, prefix+"-bd", m.SettingsBoldWeight(), fmt.Sprint(bold),
			*b == 0,
			func(d int) { change(func(_, b *int, _ *float32, _ *bool) { *b = stepWeight(bold, d) }) },
			func() { change(func(_, b *int, _ *float32, _ *bool) { *b = 0 }) })
		vline(c).Margin(12, 0)
		settingsCompactStepper(c, prefix+"-lh", m.SettingsLineHeight(), fmt.Sprintf("%.1f", lh),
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

func (a *app) aboutSettings(c *ui.Context) {
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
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

	settingsSection(c, m.SettingsAboutDaemon(), staleNote, nil, func() {
		settingsFormRow(c, m.SettingsAboutWindow(), "", func() {
			ui.Text(c, versionLabel(m, daemon.Version, daemon.Build)).FontSize(fsCode).Font(monoFont).TextColor(t.TextMuted)
		})
		settingsDivider(c)
		daemonSub := ""
		if d.Pid != 0 {
			c.After(time.Minute)
			daemonSub = m.SettingsDaemonStarted(fmt.Sprint(d.Pid), agoInline(m, d.StartedAt))
		}
		settingsFormRow(c, m.SettingsAboutDaemon(), daemonSub, func() {
			switch {
			case d.Pid == 0:
				ui.Text(c, m.SettingsDaemonNotConnected()).FontSize(fsBody).TextColor(t.TextMuted)
			case d.Build == "":
				ui.Text(c, m.SettingsDaemonOldVersion(d.Version)).FontSize(fsCode).Font(monoFont).TextColor(t.TextMuted)
			default:
				ui.Text(c, versionLabel(m, d.Version, d.Build)).FontSize(fsCode).Font(monoFont).TextColor(t.TextMuted)
			}
		})
		if d.Pid != 0 {
			settingsDivider(c)
			ui.Row(c).MinHeight(settingsRowMinHeight()).Padding(8, cardPad).Gap(12).AlignItems(ui.Center).Children(func() {
				if !stale {
					ui.Box(c).Padding(2, 8).Radius(rSmall).Background(soft(t, p.sage)).Children(func() {
						ui.Text(c, m.SettingsServiceVersionMatch()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(p.sage)
					})
				} else {
					ui.Box(c).Padding(2, 8).Radius(rSmall).Background(soft(t, p.honey)).Children(func() {
						ui.Text(c, m.SettingsServiceStale()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(p.honey)
					})
				}
				ui.Spacer(c)
				if canUpdate {
					update := accentButton
					if windowOlder {
						update = textButton
					}
					b := pressable(update(c.Key("upd-daemon"), m.SettingsUpdateDaemon()))
					if updating {
						b.Disabled(true)
					}
					if b.Clicked() {
						a.upgradeDaemon(m, d.Pid, false)
					}
				}
			})
		}
	})

	settingsSection(c, m.SettingsDiagnosticsTitle(), "", nil, func() {
		logRow := ui.Row(c.Key("diag-log")).MinHeight(settingsRowMinHeight()).Padding(8, cardPad).Gap(12).
			AlignItems(ui.Center).Role(ui.RoleButton).Label(m.SettingsOpenLog())
		if logRow.Hovered() {
			logRow.Background(p.wash)
		}
		logRow.Children(func() {
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, m.SettingsOpenLog()).FontSize(fsBody)
				if a.home != "" {
					ui.Text(c, shortPath(filepath.Join(a.home, "daemon.log"))).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).MaxLines(1)
				}
			})
			ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
		})
		if logRow.Clicked() && a.home != "" {
			mygo.Shell.OpenPath(filepath.Join(a.home, "daemon.log"))
		}

		settingsDivider(c)
		dirRow := ui.Row(c.Key("diag-dir")).MinHeight(settingsRowMinHeight()).Padding(8, cardPad).Gap(12).
			AlignItems(ui.Center).Role(ui.RoleButton).Label(m.SettingsOpenDataDir())
		if dirRow.Hovered() {
			dirRow.Background(p.wash)
		}
		dirRow.Children(func() {
			ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, m.SettingsOpenDataDir()).FontSize(fsBody)
				if a.home != "" {
					ui.Text(c, shortPath(a.home)).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).MaxLines(1)
				}
			})
			ui.Icon(c, iconChevron).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
		})
		if dirRow.Clicked() && a.home != "" {
			mygo.Shell.OpenPath(a.home)
		}

		settingsDivider(c)
		settingsFormRow(c, m.SettingsRestartDaemon(), "", func() {
			button := textButton
			if d.Pid != 0 && stale && !canUpdate {
				button = accentButton
			}
			if pressable(button(c.Key("diag-restart"), m.SettingsRestartDaemon())).Clicked() {
				a.askRestartDaemon(m)
			}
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
