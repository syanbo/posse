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

// settingsRow 是左边名称、右边控件的一行。
func settingsRow(label string, right func()) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(label).Style(style.FontSize(fsBody), style.Grow(1), style.Shrink(1))
		right()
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
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&sel, m.SettingsLanguageTitle(), labels...) {
				tag := ""
				if sel > 0 {
					tag = langs[sel-1]
				}
				a.setLocale(tag)
			}
		})
	})
}

func (a *app) chatDirGrouped() {
	m := L()
	settingsSection(m.ChatTitle(), m.ChatSettingsNote(), nil, func() {
		settingsFormRow(shortPath(a.chatPath()), "", func() {
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if a.chatPath() != agent.DefaultChatDir() && pressable(textButton(m.CommonResetToDefault())).Clicked() {
				a.setChatDir("")
			}
			// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
			pressable(textButton(m.ChatChangeFolderButton())).OnClick(func() {
				go a.pickChatDir(m)
			})
		})
	})
}

func (a *app) cliGrouped() {
	c := ui.Current()
	owner := a.windowOwner()
	if !owner.cliInfoLoaded {
		owner.refreshCLIInfo()
	}
	info := owner.cliInfo
	t, p, m := c.Theme(), colors(c.Theme()), L()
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
				ui.Text(status).Style(style.FontSize(fsBody), style.TextColor(statusColor))
			})
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				if info.State == cliinstall.StateInstalled || info.State == cliinstall.StateOutdated {
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					pressable(textButton(m.SettingsCLIUninstall())).OnClick(func() {
						owner.uninstallCLICommand()
					})
				}
				label := m.SettingsCLIInstall()
				if info.State == cliinstall.StateInstalled || info.State == cliinstall.StateOutdated {
					label = m.SettingsCLIReinstall()
				}
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				pressable(accentButton(label)).Disabled(info.State == cliinstall.StateConflict).OnClick(func() {
					owner.installCLICommand(true)
				})
			})
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if info.State == cliinstall.StateInstalled && !info.DirInPATH {
			settingsDivider()
			ui.Column().Style(style.Padding(8, cardPad)).Children(func() {
				ui.Text(m.CliInstalledPathHint(shortPath(filepath.Dir(info.LinkPath)))).Style(style.FontSize(fsSmall), style.TextColor(statusColor), style.LineHeight(1.45))
			})
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if info.OtherInPATH != "" {
			settingsDivider()
			ui.Column().Style(style.Padding(8, cardPad)).Children(func() {
				ui.Text(m.SettingsCLIOtherInPATH(shortPath(info.OtherInPATH))).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45))
			})
		}
	})
}

func (a *app) sessionBehaviorGrouped() {
	m := L()
	settingsSection(m.SettingsSessionBehaviorTitle(), "", nil, func() {
		restoreOn := a.restoreAll
		settingsFormRow(m.SettingsRestoreAll(), m.SettingsRestoreNote(), func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep restoreOn in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&restoreOn).Key("restoreAll").Label(m.SettingsRestoreAll()).Changed() {
				a.setRestoreAll(restoreOn)
			}
		})
		settingsDivider()
		closeOn := !a.state.CloseNoConfirm
		settingsFormRow(m.SettingsCloseConfirm(), m.SettingsCloseNote(), func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep closeOn in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&closeOn).Key("closeConfirm").Label(m.SettingsCloseConfirm()).Changed() {
				a.state.CloseNoConfirm = !closeOn
				a.saveState()
			}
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

// --- 5. 终端与编辑器（终端 4 列排版+预览、选区与链接、编辑器 4 列排版+预览）

func (a *app) settingsTerminalPage() {
	a.termFontSettings()
	a.terminalInteractionGrouped()
	a.editorFontSettings()
}

func (a *app) terminalInteractionGrouped() {
	m := L()
	settingsSection(m.SettingsTerminalInteractionTitle(), "", nil, func() {
		copyOn := a.state.TermCopyOnSelect
		settingsFormRow(m.SettingsCopyOnSelect(), "", func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep copyOn in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&copyOn).Key("termCopyOnSelect").Label(m.SettingsCopyOnSelect()).Changed() {
				a.setCopyOnSelect(copyOn)
			}
		})
		settingsDivider()
		clickOpen := a.state.LinkClickOpens
		settingsFormRow(m.SettingsLinkClickOpens(), m.SettingsLinkClickNote(), func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep clickOpen in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&clickOpen).Key("linkClickOpens").Label(m.SettingsLinkClickOpens()).Changed() {
				a.state.LinkClickOpens = clickOpen
				a.saveState()
			}
		})
		settingsDivider()
		swap := a.state.LinkSwapSystem
		settingsFormRow(m.SettingsLinkSwapSystem(), m.SettingsLinkSwapNote(), func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep swap in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&swap).Key("linkSwapSystem").Label(m.SettingsLinkSwapSystem()).Changed() {
				a.state.LinkSwapSystem = swap
				a.saveState()
			}
		})
	})
}

// --- 6. Agent（各家开关 + 权限模式 + 套餐用量）

func (a *app) settingsAgentPage() {
	a.agentSettings()
	a.permissionSettings()
	a.planSettings()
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
		// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
		pressable(compactButton(m.ScreenSaverStartNow())).OnClick(func() {
			owner.startScreenSaver()
		})
	}, func() {
		owner.screenSaverControls()
	})
}

// --- 细项实现

func (a *app) awakeSettings() {
	c := ui.Current()
	st := a.daemon.Awake
	t, m := c.Theme(), L()

	settingsSection(m.SettingsAwakeTitle(), "", nil, func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if st == nil {
			ui.Column().Style(style.Padding(12, cardPad)).Children(func() {
				ui.Text(m.SettingsUpdateDaemonFirst()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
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
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&sel, m.SettingsAwakeTitle(), labels...) {
				a.setAwake(awakeModes[sel].mode)
			}
		})
	})
}

// notifySettings 是系统通知和 Dock 角标。通知由窗口发，关掉窗口后就不再有。
func (a *app) notifySettings() {
	m := L()
	settingsSection(m.SettingsNotifyTitle(), m.SettingsNotifyNote(), nil, func() {
		notify, badge := !a.state.NotifyOff, !a.state.BadgeOff
		settingsFormRow(m.SettingsNotifySystem(), "", func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep notify in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&notify).Key("notify").Label(m.SettingsNotifySystem()).Changed() {
				a.state.NotifyOff = !notify
				a.saveState()
			}
		})
		settingsDivider()
		settingsFormRow(m.SettingsNotifyBadge(), "", func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep badge in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&badge).Key("badge").Label(m.SettingsNotifyBadge()).Changed() {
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
		settingsFormRow(m.SettingsPermissionTitle(), permissionModes[sel].tip(m), func() {
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&sel, m.SettingsPermissionTitle(), labels...) {
				a.setPermission(permissionModes[sel].mode)
			}
		})
	})
}

type agentOrderDrag struct{ name string }

// agentSettings 是各家 agent 的开关与顺序：支持上下拖动调整默认优先顺序，关掉的不出现在新建会话、定时任务和手机里。
func (a *app) agentSettings() {
	c := ui.Current()
	p, m := colors(c.Theme()), L()
	installed := a.installedAgents()
	settingsSection(m.SettingsAgentsTitle(), m.SettingsAgentsNote(), nil, func() {
		// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		for i, name := range installed {
			if i > 0 {
				settingsDivider()
			}
			name := name
			on := !slices.Contains(a.disabled, name)
			slot := ui.Box().Key("ag-slot:" + name).Children(func() {
				row := ui.Row().Key("ag-row:"+name).Style(style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center))
				row.Children(func() {
					if len(installed) > 1 {
						// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Icon(iconGrip).Style(style.FontSize(smallIcon()), style.TextColor(p.faint), style.NoShrink(true))
					}
					agentIcon(name, iconSize)
					ui.Text(agentTitle(name)).Style(style.FontSize(fsBody), style.Grow(1), style.Shrink(1))
					// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep on in a *ui.Signal and pass it
					// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
					// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
					if ui.Switch(&on).Key("agent:" + name).Label(agentTitle(name)).Changed() {
						a.setAgentEnabled(name, on)
					}
				})
				if len(installed) > 1 {
					row.Drag(agentOrderDrag{name})
					// TODO(mygo 1.0): Dragging() is gone: use .OnDragging(func(bool) { … })
					if row.Dragging() {
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						row.Style(ui.LiveOpacity(0.4))
					}
				}
			})
			if len(installed) > 1 {
				// TODO(mygo 1.0): ui.DragOver is gone: use el.OnDragOver(func(v T, over bool) { … })
				if d, over := ui.DragOver[agentOrderDrag](slot); over && d.name != name {
					navDropMark(slot, slices.Index(installed, d.name) < slices.Index(installed, name))
				}
				// TODO(mygo 1.0): ui.Drop is gone: use el.OnDrop(func(v T, at ui.Point) { … })
				if d, ok := ui.Drop[agentOrderDrag](slot); ok && d.name != name {
					a.setAgentOrder(moveID(installed, d.name, name))
					// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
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
func (a *app) themeSettings() {
	c := ui.Current()
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
	}
	t, m := c.Theme(), L()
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
			// TODO(mygo 1.0): compactIconButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactIconButton(iconPlus, m.SettingsThemeNew())).OnClick(func() {
				owner.openNewThemeEditor(m, t.Dark)
			})
			// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactButton(m.SettingsThemeImport())).OnClick(func() {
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
			// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactButton(m.SettingsThemeExport())).OnClick(func() {
				owner.promptExportTheme(m, owner.activeResolvedTheme(t.Dark))
			})
			// TODO(mygo 1.0): compactTintButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactTintButton(m.SettingsThemeQuickPreview())).
				Tooltip(owner.withKey(m.SettingsThemeQuickPreview(), "switchTheme")).OnClick(func() {
				owner.openThemePicker(themePickerHostSettings)
			})
		})
	}

	settingsSection(m.SettingsThemeTitle(), "", rightAction, func() {
		// 三联视觉缩略图：跟随系统 / 浅色 / 深色
		ui.Row().Key("theme-thumbs").Style(style.Padding(16, cardPad), style.Gap(12)).Children(func() {
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for i, md := range modes {
				selected := i == sel
				opt := ui.Column().Key("scheme:"+md.id).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(6), style.Align(style.Center)).Role(ui.RoleRadio).Checked(selected).Label(md.label)
				if alwaysDark && md.id == "light" {
					// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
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
					lbl := ui.Text(md.label).Style(style.FontSize(fsSmall))
					if selected {
						// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
						// TODO(mygo 1.0): .FontWeight is an attribute now: put s.FontWeight(…) in the element's Style, given a signal or a function of the state
						lbl.FontWeight(fwMedium).TextColor(style.Palette.Text)
					} else {
						// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
						lbl.TextColor(style.Palette.TextMuted)
					}
				})
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if opt.Clicked() && i != sel {
					owner.setAppearanceMode(themeSources[i])
				}
			}
		})
		a.pluginThemeSwatches()
	})
}

// pluginThemeSwatches 在主题卡片内渲染内置 8 套精选与 L0 插件主题：
// 默认按 4 列均匀网格展示「主题家族」（8 套内置恰好 4×2 齐整）；展开「分别指定浅色与深色主题」后支持自由混搭。
func (a *app) pluginThemeSwatches() {
	c := ui.Current()
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
	}
	t, p, m := c.Theme(), colors(c.Theme()), L()
	zh := isChineseLocale()

	const cols = 4
	_, alwaysDark := owner.activeThemeAlwaysDark()
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if !owner.state.ThemeSplit {
		settingsDivider()
		ui.Column().Key("preset-families").Style(style.Padding(12, cardPad), style.Gap(8)).Children(func() {
			// 始终深色提示内联固定在「配色预设」同一标题行右侧（恒定单行高），切主题时零垂直位移、不抖动。
			ui.Row().Key("preset-head").Style(style.Height(settingsPresetHeadHeight()), style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.Text(m.SettingsThemePresets()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				ui.Spacer()
				if alwaysDark && owner.state.Theme != "dark" {
					ui.Row().Key("always-dark-note").Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Tooltip(m.SettingsThemeAlwaysDarkNote()).Children(func() {
						ui.Icon(iconInfo).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
						ui.Text(m.SettingsThemeAlwaysDarkNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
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
							btn := ui.Column().Key("fam:"+f.ID).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(4), style.Align(style.Center)).Role(ui.RoleRadio).Checked(selected).Label(name)
							btn.Children(func() {
								sw := ui.Box().Style(style.Width(style.Percent(100)), style.Height(settingsSwatchHeight()), style.Radius(rControl))
								settingsSelectRing(sw, selected)
								swSel := selected
								sw.Draw(func(painter *ui.Painter, r ui.Rect) {
									paintThemeSwatch(painter, r, bg, fg, accent, dots, swSel)
								})
								lbl := ui.Text(name).Style(style.FontSize(fsSmall), style.SingleLine(true))
								if selected {
									// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
									// TODO(mygo 1.0): .FontWeight is an attribute now: put s.FontWeight(…) in the element's Style, given a signal or a function of the state
									lbl.FontWeight(fwMedium).TextColor(style.Palette.Text)
								} else {
									// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
									lbl.TextColor(style.Palette.TextMuted)
								}
								if f.AlwaysDark {
									// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
									ui.Box().Style(style.Padding(0, 6), style.Radius(rSmall), style.Background(p.fill)).Children(func() {
										ui.Text(m.SettingsThemeAlwaysDarkBadge()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
									})
								}
							})
							// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
							if btn.Clicked() && !selected {
								owner.selectThemeFamily(f, true)
							}
							famCopy := f
							contextMenu(btn, func(pm *popMenu) {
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
				ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
				defTheme := plugin.DefaultResolvedTheme(darkStrip)
				defDots := make([]style.Color, len(defTheme.Palette.Data))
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
					bg       style.Color
					fg       style.Color
					accent   style.Color
					dots     []style.Color
				}
				items := []swatchItem{{
					id: "", name: m.SettingsThemeBuiltin(), builtin: true, resolved: defTheme,
					bg: pluginColor(defTheme.UI.Background), fg: pluginColor(defTheme.UI.Text),
					accent: pluginColor(defTheme.UI.Accent), dots: defDots,
				}}
				for i := range opts {
					o := opts[i]
					optCopy := o
					dots := make([]style.Color, 0, len(o.Resolved.Palette.Data))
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
				ui.Column().Style(style.Gap(12)).Children(func() {
					for start := 0; start < len(items); start += cols {
						end := min(start+cols, len(items))
						ui.Row().Key(fmt.Sprintf("%s-row:%d", key, start)).Style(style.Gap(8), style.Align(style.Start)).Children(func() {
							for i := start; i < end; i++ {
								item := items[i]
								selected := item.id == currentID || (item.rawID != "" && !strings.Contains(currentID, ":") && item.rawID == currentID)
								btn := ui.Column().Key("sw:"+item.id).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.Gap(4), style.Align(style.Center)).Role(ui.RoleRadio).Checked(selected).Label(item.name)
								btn.Children(func() {
									sw := ui.Box().Style(style.Width(style.Percent(100)), style.Height(settingsSwatchHeight()), style.Radius(rControl))
									settingsSelectRing(sw, selected)
									swSel := selected
									sw.Draw(func(painter *ui.Painter, r ui.Rect) {
										paintThemeSwatch(painter, r, item.bg, item.fg, item.accent, item.dots, swSel)
									})
									lbl := ui.Text(item.name).Style(style.FontSize(fsSmall), style.SingleLine(true))
									if selected {
										// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
										// TODO(mygo 1.0): .FontWeight is an attribute now: put s.FontWeight(…) in the element's Style, given a signal or a function of the state
										lbl.FontWeight(fwMedium).TextColor(style.Palette.Text)
									} else {
										// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
										lbl.TextColor(style.Palette.TextMuted)
									}
								})
								// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
								if btn.Clicked() && !selected {
									onSelect(item.id)
								}
								itCopy := item
								contextMenu(btn, func(pm *popMenu) {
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

	// 若探测到本机 Ghostty 主题，且存在对应文件，提供一键导入快捷行
	owner.ensureGhosttyThemeDetected()
	if ph.ghosttyPath != "" {
		settingsDivider()
		settingsFormRow(m.SettingsThemeImportGhostty(ph.ghosttyName), shortPath(ph.ghosttyPath), func() {
			// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactButton(m.SettingsThemeImport())).OnClick(func() {
				owner.importThemeFromPath(ph.ghosttyPath)
			})
		})
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ph.themeImportErr != "" {
		ui.Row().Key("theme-import-err").Style(style.Margin(0, cardPad, 12, cardPad), style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, style.Palette.
			Danger)), style.Align(style.Center)).Children(func() {
			ui.Text(ph.themeImportErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
		})
	} else if ph.themeImportName != "" {
		// TODO(mygo 1.0): .Background(soft(t, p.sage)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("theme-import-ok").Style(style.Margin(0, cardPad, 12, cardPad), style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, p.sage)), style.Align(style.Center)).Children(func() {
			// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(m.SettingsThemeImportSuccess(ph.themeImportName)).Style(style.FontSize(fsSmall), style.TextColor(p.sage))
		})
	} else if ph.themeExportErr != "" {
		ui.Row().Key("theme-export-err").Style(style.Margin(0, cardPad, 12, cardPad), style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, style.Palette.
			Danger)), style.Align(style.Center)).Children(func() {
			ui.Text(ph.themeExportErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
		})
	} else if ph.themeExportName != "" {
		// TODO(mygo 1.0): .Background(soft(t, p.sage)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("theme-export-ok").Style(style.Margin(0, cardPad, 12, cardPad), style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, p.sage)), style.Align(style.Center), style.Gap(8)).Tooltip(ph.themeExportPath).Children(func() {
			// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(m.SettingsThemeExportSuccess(ph.themeExportName)).Style(style.FontSize(fsSmall), style.TextColor(p.sage), style.NoShrink(true))
			if ph.themeExportPath != "" {
				ui.Text(shortPath(ph.themeExportPath)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1))
			}
		})
	}

	// 强调色微调行：跟随主题 + 6 颗精选强调色圆点
	settingsDivider()
	settingsFormRow(m.SettingsThemeAccentLabel(), "", func() {
		ui.Row().Key("theme-accent-bar").Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			autoSel := strings.TrimSpace(owner.state.ThemeAccent) == ""
			autoBtn := ui.ButtonBase().Key("accent-auto").Style(style.Height(sz(24)), style.Padding(0, 8), style.Radius(full(sz(24)))).
				Role(ui.RoleRadio).Checked(autoSel).Label(m.SettingsThemeAccentAuto())
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if autoSel {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				autoBtn.Background(p.tint)
			} else if autoBtn.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				autoBtn.Background(p.fillHi)
			} else {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				autoBtn.Background(p.fill)
			}
			autoBtn.Children(func() {
				lbl := ui.Text(m.SettingsThemeAccentAuto()).Style(style.FontSize(fsSmall), style.SingleLine(true))
				if autoSel {
					// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
					// TODO(mygo 1.0): .FontWeight is an attribute now: put s.FontWeight(…) in the element's Style, given a signal or a function of the state
					lbl.FontWeight(fwMedium).TextColor(style.Palette.Accent)
				} else {
					// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
					lbl.TextColor(style.Palette.TextMuted)
				}
			})
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if autoBtn.Clicked() && !autoSel {
				owner.setThemeAccent("")
			}
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, ap := range themeAccentPresets {
				preset := ap
				sel := strings.EqualFold(owner.state.ThemeAccent, preset.hex)
				lbl := preset.label(m)
				dot := ui.ButtonBase().Key("accent:"+preset.hex).Style(style.Width(sz(22)), style.Height(sz(22)), style.Radius(full(sz(22)))).
					Role(ui.RoleRadio).Checked(sel).Label(lbl).Tooltip(lbl)
				ringCol := style.Palette.Text
				fillCol := preset.color
				dot.Draw(func(painter *ui.Painter, r ui.Rect) {
					paintAccentDot(painter, r, fillCol, ringCol, sel)
				})
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if dot.Clicked() && !sel {
					owner.setThemeAccent(preset.hex)
				}
			}
		})
	})

	settingsDivider()
	settingsFormRow(m.SettingsThemeSplitLabel(), "", func() {
		split := owner.state.ThemeSplit
		// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep split in a *ui.Signal and pass it
		// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
		// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ui.Switch(&split).Key("theme-split").Label(m.SettingsThemeSplitLabel()).Changed() {
			owner.alignThemeSplit(split, t.Dark)
		}
	})

	// 窗口背景材质（实色 / 液态玻璃 / 系统毛玻璃）
	settingsDivider()
	matOpts := []string{themeMaterialSolid, themeMaterialGlass, themeMaterialNative}
	matSel := max(slices.Index(matOpts, normalizeThemeMaterial(owner.state.ThemeMaterial)), 0)
	settingsFormRow(m.SettingsThemeMaterialLabel(), m.SettingsThemeMaterialNote(), func() {
		// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
		if segmented(&matSel, m.SettingsThemeMaterialLabel(),
			m.SettingsThemeMaterialSolid(), m.SettingsThemeMaterialGlass(), m.SettingsThemeMaterialNative()) {
			owner.setThemeMaterial(matOpts[matSel])
		}
	})

	// Claude Code CLI 主题联动（显式 opt-in，含冲突检测与还原）
	settingsDivider()
	syncClaude := owner.state.ThemeSyncClaude
	settingsFormRow(m.SettingsThemeSyncClaudeLabel(), m.SettingsThemeSyncClaudeNote(), func() {
		// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep syncClaude in a *ui.Signal and pass it
		// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
		// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ui.Switch(&syncClaude).Key("theme-sync-claude").Label(m.SettingsThemeSyncClaudeLabel()).Changed() {
			owner.setThemeSyncClaude(syncClaude)
		}
	})
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ph.claudeSyncErr != "" {
		ui.Row().Key("claude-sync-err").Style(style.Margin(0, cardPad, 12, cardPad), style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, style.Palette.
			Danger)), style.Align(style.Center)).Children(func() {
			ui.Text(ph.claudeSyncErr).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
		})
	} else if owner.state.ThemeSyncClaude && ph.claudeSyncStatus == agent.ClaudeSyncConflict {
		// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("claude-sync-conflict").Style(style.Margin(0, cardPad, 12, cardPad), style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(soft(t, p.honey)), style.Align(style.Center)).Children(func() {
			// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(m.SettingsThemeSyncClaudeConflict(cmp.Or(ph.claudeSyncCurrent, m.CommonDefault()))).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.Grow(1), style.Shrink(1))
			// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactButton(m.SettingsThemeSyncClaudeOverwrite())).OnClick(func() {
				owner.forceSyncClaudeTheme()
			})
		})
	} else if owner.state.ThemeSyncClaude && ph.claudeSyncStatus == agent.ClaudeSyncOK && ph.claudeSyncCurrent != "" {
		// TODO(mygo 1.0): .Background(soft(t, p.sage)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Key("claude-sync-ok").Style(style.Margin(0, cardPad, 12, cardPad), style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, p.sage)), style.Align(style.Center)).Children(func() {
			// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(m.SettingsThemeSyncClaudeSynced(ph.claudeSyncCurrent)).Style(style.FontSize(fsSmall), style.TextColor(p.sage))
		})
	}
}

// interfaceSettings 是界面的字号、字重、粗体、图标大小与字体平滑（3 列紧凑排版条）。
func (a *app) interfaceSettings() {
	m := L()
	setType := func(f func(s *uiState)) {
		f(&a.state)
		setUIType(a.state.UIFontSize, a.state.UIWeight, a.state.UIBoldWeight)
		a.saveState()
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
		settingsFormRow(m.SettingsIconSize(), "", func() {
			sel := 0
			var labels []string
			for i, s := range iconSizes {
				labels = append(labels, s.label(m))
				if s.size == iconSize {
					sel = i
				}
			}
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&sel, m.SettingsIconSize(), labels...) {
				iconSize = iconSizes[sel].size
				a.state.IconSize = 0
				if iconSize != defaultIconSize {
					a.state.IconSize = iconSize
				}
				a.saveState()
			}
		})
		settingsDivider()
		smooth := uiSmooth
		settingsFormRow(m.SettingsFontSmoothing(), "", func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep smooth in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&smooth).Key("ui-smooth").Label(m.SettingsInterfaceFontSmoothing()).Changed() {
				uiSmooth = smooth
				a.state.UISmooth = uiSmooth
				a.saveState()
			}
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
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&densitySel, m.SettingsPaneDensityLabel(), m.SettingsPaneDensityCompact(), m.SettingsPaneDensityComfortable()) {
				if densitySel == 1 {
					owner.setPaneDensity(paneDensityComfortable)
				} else {
					owner.setPaneDensity(paneDensityCompact)
				}
			}
		})
		settingsDivider()
		dimInactive := owner.state.InactivePaneDim
		settingsFormRow(m.SettingsInactivePaneDimLabel(), "", func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep dimInactive in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&dimInactive).Key("inactive-pane-dim").Label(m.SettingsInactivePaneDimLabel()).Changed() {
				owner.setInactivePaneDim(dimInactive)
			}
		})
		settingsDivider()
		projMeta := !a.state.ProjectMetaHidden
		settingsFormRow(m.SettingsProjectMeta(), "", func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep projMeta in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&projMeta).Key("proj-meta").Label(m.SettingsProjectMeta()).Changed() {
				a.state.ProjectMetaHidden = !projMeta
				a.saveState()
			}
		})
		settingsDivider()
		wsMeta := !a.state.WorkspaceMetaHidden
		settingsFormRow(m.SettingsWorkspaceMeta(), "", func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep wsMeta in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&wsMeta).Key("ws-meta").Label(m.SettingsWorkspaceMeta()).Changed() {
				a.state.WorkspaceMetaHidden = !wsMeta
				a.saveState()
			}
		})
		settingsDivider()
		settingsFormRow(m.SettingsFilesPanel(), "", func() {
			sel := 0
			if a.state.FilesPanelShared {
				sel = 1
			}
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&sel, m.SettingsFilesPanel(), m.SettingsFilesPanelPerProject(), m.SettingsFilesPanelShared()) {
				a.setFilesPanelShared(sel == 1)
			}
		})
		settingsDivider()
		settingsFormRow(m.SettingsGitPlace(), "", func() {
			sel := 1
			if a.state.GitInTabBar {
				sel = 0
			}
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&sel, m.SettingsGitPlace(), m.SettingsGitPlaceTabBar(), m.SettingsGitPlaceStatusBar()) {
				a.state.GitInTabBar = sel == 0
				a.branchPop = nil
				a.saveState()
			}
		})
	})
}

func (a *app) termFontSettings() {
	c := ui.Current()
	m := L()
	settingsSection(m.SettingsTerminalTitle(), "", nil, func() {
		settingsFormRow(m.SettingsFont(), "", func() {
			a.fontPicker(&a.termPick, a.termFamily, m.SettingsTerminalFont(), termFontFamily, m.FontsDefault(defaultTermFontName), a.setTermFamily)
		})
		settingsDivider()
		a.fontTypographyStrip("term", a.fontSize, defaultFontSize, a.setFontSize,
			func(s *uiState) (*int, *int, *float32, *bool) {
				return &s.TermWeight, &s.TermBoldWeight, &s.TermLineHeight, &s.TermSmooth
			}, defaultTermLineHeight, maxTermLineHeight, a.setTermStyle)
		settingsDivider()
		ui.Column().Style(style.Padding(12, cardPad)).Children(func() {
			// TODO(mygo 1.0): .Background(colors(c.Theme()).code) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(style.Padding(12), style.Radius(rControl), style.Background(colors(c.Theme()).code)).Children(func() {
				a.termPreviewContent()
			})
		})
		settingsDivider()
		smooth := a.state.TermSmooth
		settingsFormRow(m.SettingsFontSmoothing(), "", func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep smooth in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&smooth).Key("term-smooth").Label(m.SettingsFontSmoothing()).Changed() {
				a.setTermStyle(func(s *uiState) { s.TermSmooth = smooth })
			}
		})
	})
}

func (a *app) editorFontSettings() {
	c := ui.Current()
	m := L()
	settingsSection(m.SettingsEditorTitle(), m.SettingsEditorNote(), nil, func() {
		settingsFormRow(m.SettingsFont(), "", func() {
			a.fontPicker(&a.editorPick, a.editorFamily, m.SettingsEditorFont(), editorFontFamily, m.FontsDefault(defaultEditorFontName), a.setEditorFamily)
		})
		settingsDivider()
		a.fontTypographyStrip("ed", a.editorSize, defaultEditorFontSize, a.setEditorFontSize,
			func(s *uiState) (*int, *int, *float32, *bool) {
				return &s.EditorWeight, &s.EditorBoldWeight, &s.EditorLineHeight, &s.EditorSmooth
			}, defaultEditorLineHeight, maxEditorLineHeight, a.setEditorStyle)
		settingsDivider()
		ui.Column().Style(style.Padding(12, cardPad)).Children(func() {
			// TODO(mygo 1.0): .Background(colors(c.Theme()).code) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(style.Padding(12), style.Radius(rControl), style.Background(colors(c.Theme()).code)).Children(func() {
				a.editorPreviewContent()
			})
		})
		settingsDivider()
		smooth := a.state.EditorSmooth
		settingsFormRow(m.SettingsFontSmoothing(), "", func() {
			// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep smooth in a *ui.Signal and pass it
			// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
			// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if ui.Switch(&smooth).Key("ed-smooth").Label(m.SettingsFontSmoothing()).Changed() {
				a.setEditorStyle(func(s *uiState) { s.EditorSmooth = smooth })
			}
		})
	})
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
	}
	m := L()
	ui.Row().Key(prefix + "-typo-strip").Style(style.Align(style.Stretch)).Children(func() {
		settingsCompactStepper(prefix+"-sz", m.SettingsFontSize(), fmt.Sprintf("%g", curSize),
			curSize == defSize,
			func(d int) { setSize(curSize + float32(d)) },
			func() { setSize(defSize) })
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
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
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
			// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
			c.After(time.Minute)
			daemonSub = m.SettingsDaemonStarted(fmt.Sprint(d.Pid), agoInline(m, d.StartedAt))
		}
		settingsFormRow(m.SettingsAboutDaemon(), daemonSub, func() {
			// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			switch {
			case d.Pid == 0:
				ui.Text(m.SettingsDaemonNotConnected()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
			case d.Build == "":
				ui.Text(m.SettingsDaemonOldVersion(d.Version)).Style(style.FontSize(fsCode), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
			default:
				ui.Text(versionLabel(m, d.Version, d.Build)).Style(style.FontSize(fsCode), style.Font(monoFont), style.TextColor(style.Palette.TextMuted))
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if d.Pid != 0 {
			settingsDivider()
			ui.Row().Style(style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center)).Children(func() {
				if !stale {
					// TODO(mygo 1.0): .Background(soft(t, p.sage)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Padding(2, 8), style.Radius(rSmall), style.Background(soft(t, p.sage))).Children(func() {
						// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(m.SettingsServiceVersionMatch()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(p.sage))
					})
				} else {
					// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Box().Style(style.Padding(2, 8), style.Radius(rSmall), style.Background(soft(t, p.honey))).Children(func() {
						// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(m.SettingsServiceStale()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(p.honey))
					})
				}
				ui.Spacer()
				if canUpdate {
					update := accentButton
					if windowOlder {
						update = textButton
					}
					// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
					b := pressable(update(c.Key("upd-daemon"), m.SettingsUpdateDaemon()))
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

	settingsSection(m.SettingsDiagnosticsTitle(), "", nil, func() {
		logRow := ui.Row().Key("diag-log").Style(style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center)).Role(ui.RoleButton).Label(m.SettingsOpenLog())
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if logRow.Hovered() {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			logRow.Background(p.wash)
		}
		logRow.Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(m.SettingsOpenLog()).Style(style.FontSize(fsBody))
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if a.home != "" {
					ui.Text(shortPath(filepath.Join(a.home, "daemon.log"))).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.MaxLines(1))
				}
			})
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if logRow.Clicked() && a.home != "" {
			mygo.Shell.OpenPath(filepath.Join(a.home, "daemon.log"))
		}

		settingsDivider()
		dirRow := ui.Row().Key("diag-dir").Style(style.MinHeight(settingsRowMinHeight()), style.Padding(8, cardPad), style.Gap(12), style.Align(style.Center)).Role(ui.RoleButton).Label(m.SettingsOpenDataDir())
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if dirRow.Hovered() {
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			dirRow.Background(p.wash)
		}
		dirRow.Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(m.SettingsOpenDataDir()).Style(style.FontSize(fsBody))
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if a.home != "" {
					ui.Text(shortPath(a.home)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.MaxLines(1))
				}
			})
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Icon(iconChevron).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
		})
		// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
		if dirRow.Clicked() && a.home != "" {
			mygo.Shell.OpenPath(a.home)
		}

		settingsDivider()
		settingsFormRow(m.SettingsRestartDaemon(), "", func() {
			button := textButton
			if d.Pid != 0 && stale && !canUpdate {
				button = accentButton
			}
			pressable(button(c.Key("diag-restart"), m.SettingsRestartDaemon())).OnClick(func() {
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
