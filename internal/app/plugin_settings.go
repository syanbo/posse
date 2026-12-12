package app

import (
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/plugin"
	"posse/locales"
)

// pluginSettings 渲染「设置 → 插件」页面（固定作用于本机 $POSSE_HOME，不受远端 SSH 视图影响）。
func (a *app) pluginSettings() {
	c := ui.Current()
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
		owner.refreshPluginStatuses()
	}
	m := L()
	t := c.Theme()
	zh := isChineseLocale()

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ph.err != "" {
		card().Style(s.Padding(16)).Children(func() {
			ui.Text(ph.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
		})
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if ph.notice != "" {
		card().Style(s.Padding(16)).Children(func() {
			ui.Text(ph.notice).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
		})
	}

	// 1. 插件列表（已安装插件在前，官方插件带「官方」标识；未安装的官方插件排在下方可直接一键安装）
	installedSet := make(map[string]bool, len(ph.plugins))
	for _, p := range ph.plugins {
		installedSet[p.Manifest.ID] = true
	}
	var availableOfficial []plugin.OfficialEntry
	for _, off := range plugin.OfficialCatalog() {
		if !installedSet[off.ID] {
			availableOfficial = append(availableOfficial, off)
		}
	}

	settingsSection(m.PluginsInstalledTitle(), m.PluginsInstalledNote(), func() {
		// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
		pressable(compactButton(m.PluginsOpenFolder())).OnClick(func() {
			owner.openLocalDir(plugin.PluginsDir(owner.home))
		})
	}, func() {
		ui.Column().Style(s.Padding(12, cardPad), s.Gap(12)).Children(func() {
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, p := range ph.plugins {
				id := p.Manifest.ID
				st := ph.statuses[id]
				statusLabel := m.PluginsStatusIdle()
				statusColor := s.Palette.TextMuted
				if p.LoadErr != "" {
					statusLabel = p.LoadErr
					statusColor = s.Palette.Danger
				} else if !p.State.Enabled {
					statusLabel = m.PluginsStatusDisabled()
				} else if st.Running {
					statusLabel = m.PluginsStatusRunning(formatPluginMemory(st.MemoryKB))
					statusColor = colors(t).sage
				}

				ui.Row().Key("inst:"+id).Style(s.Gap(8), s.Align(s.Center), s.Padding(6, 0)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
							ui.Text(p.Manifest.DisplayName(zh)).Style(s.FontSize(fsBody), s.FontWeight(s.Weight(fwMedium)))
							if plugin.IsOfficialID(id) {
								pluginOfficialBadge(m.PluginsOfficialBadge())
							}
							// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Text(p.Manifest.Version).Style(s.FontSize(fsSmall), s.TextColor(colors(t).faint))
						})
						if desc := p.Manifest.DisplayDescription(zh); desc != "" {
							ui.Text(desc).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
						}
						ui.Text(statusLabel).Style(s.FontSize(fsSmall), s.TextColor(statusColor))
					})
					ui.Row().Style(s.Gap(6), s.NoShrink(true), s.Align(s.Center)).Children(func() {
						if st.Running {
							pressable(textButton(m.PluginsStop())).OnClick(func() {
								owner.stopPluginProcess(id)
							})
						}
						toggleLabel := m.PluginsEnable()
						if p.State.Enabled {
							toggleLabel = m.PluginsDisable()
						}
						// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
						if pressable(textButton(toggleLabel).Disabled(ph.busyID != "")).Clicked() && ph.busyID == "" {
							owner.setPluginEnabled(id, !p.State.Enabled)
						}
						// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
						if pressable(textButton(m.PluginsRemove()).Disabled(ph.busyID != "")).Clicked() && ph.busyID == "" {
							owner.removePluginByID(id)
						}
					})
				})
			}
			if len(ph.plugins) > 0 && len(availableOfficial) > 0 {
				hline()
			}
			for _, off := range availableOfficial {
				title, desc := officialPluginLabels(m, off)
				ui.Row().Key("off:"+off.ID).Style(s.Gap(12), s.Align(s.Center), s.Padding(6, 0)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
							ui.Text(title).Style(s.FontSize(fsBody), s.FontWeight(s.Weight(fwMedium)))
							pluginOfficialBadge(m.PluginsOfficialBadge())
						})
						ui.Text(desc).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
						// TODO(mygo 1.0): .TextColor(colors(t).faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(m.PluginsStatusNotInstalled()).Style(s.FontSize(fsSmall), s.TextColor(colors(t).faint))
					})
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if ph.busyID == off.ID {
						accentButton(m.PluginsInstalling()).Disabled(true).Style(s.NoShrink(true))
					} else if pressable(accentButton(m.PluginsInstall()).Disabled(ph.busyID != "")).Style(s.NoShrink(true)).Clicked() && ph.busyID == "" {
						owner.installOfficialPlugin(off)
					}
				})
			}
		})
	})

	// 2. 单文件用户脚本（$POSSE_HOME/scripts/）
	settingsSection(m.PluginsScriptsTitle(), m.PluginsScriptsNote(), func() {
		ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
			// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactButton(m.PluginsOpenScripts())).OnClick(func() {
				owner.openLocalDir(plugin.ScriptsDir(owner.home))
			})
			// TODO(mygo 1.0): this handler changes owner.plugins.scriptDlg, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): compactAccentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(compactAccentButton(m.PluginsNewScriptBtn())).OnClick(func() {
				owner.plugins.scriptDlg = &pluginNewScriptDialog{
					body: "#!/usr/bin/env bash\nset -euo pipefail\necho \"Hello from Posse script\"\n",
				}
			})
		})
	}, func() {
		ui.Column().Style(s.Padding(12, cardPad), s.Gap(8)).Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if len(ph.scripts) == 0 {
				ui.Text(m.PluginsScriptsEmpty()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
				return
			}
			// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			for _, sc := range ph.scripts {
				script := sc
				ui.Row().Key("script:"+sc.Name).Style(s.Gap(8), s.Align(s.Center), s.Padding(4, 0)).Children(func() {
					ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
						ui.Text(script.Title).Style(s.FontSize(fsBody), s.FontWeight(s.Weight(fwMedium)))
						if script.Description != "" {
							ui.Text(script.Description).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
						}
					})
					pressable(textButton(m.PluginsRunScript())).Style(s.NoShrink(true)).OnClick(func() {
						owner.runUserScript(script)
					})
				})
			}
		})
	})
}

func pluginOfficialBadge(label string) {
	c := ui.Current()
	t := c.Theme()
	// TODO(mygo 1.0): .Background(colors(t).tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Box().Style(s.Padding(2, 6), s.Radius(rSmall), s.Background(colors(t).tint), s.NoShrink(true)).Children(func() {
		ui.Text(label).Style(s.FontSize(fsSmall), s.FontWeight(s.Weight(fwMedium)), s.TextColor(s.Palette.Accent))
	})
}

func officialPluginLabels(m locales.Messages, off plugin.OfficialEntry) (string, string) {
	switch off.ID {
	case plugin.OfficialAndroid:
		return m.PluginsOfficialAndroidName(), m.PluginsOfficialAndroidDesc()
	case plugin.OfficialIOS:
		return m.PluginsOfficialIOSName(), m.PluginsOfficialIOSDesc()
	default:
		return off.Name, off.Description
	}
}

// pluginSettingsDialogs 渲染插件设置页的「添加插件」与「新建脚本」弹窗。
func (a *app) pluginSettingsDialogs() {
	a.drawPluginAddDialog()
	a.drawPluginNewScriptDialog()
}

func (a *app) drawPluginAddDialog() {
	owner := a.windowOwner()
	open := owner.plugins.addDlg != nil
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		dlg := owner.plugins.addDlg
		if dlg == nil {
			return
		}
		m := L()

		ui.Column().Style(s.Width(sz(440)), s.Gap(12)).Children(func() {
			titleText(m.PluginsAddTitle(), fsTitle)
			// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
			if segmented(&dlg.tab, m.PluginsAddTitle(),
				m.PluginsAddTabLocal(), m.PluginsAddTabURL(), m.PluginsAddTabTemplate()) {
				dlg.err = ""
			}

			// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			switch dlg.tab {
			case 0:
				ui.Text(m.PluginsAddLocalNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
				ui.Row().Style(s.Gap(8)).Children(func() {
					// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(accentButton(m.PluginsAddChooseFolder())).Disabled(dlg.busy).Clicked() && !dlg.busy {
						title := m.PluginsAddChooseFolder()
						go func() {
							paths, err := openDialog(mygo.OpenDialogOptions{
								Parent:      owner.settingsDialogParent(),
								Title:       title,
								ButtonLabel: title,
								Directory:   true,
							})
							if err != nil || len(paths) == 0 {
								return
							}
							owner.runOnMain(func() {
								owner.installLocalPluginPath(paths[0], true)
							})
						}()
					}
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(textButton(m.PluginsAddChooseArchive())).Disabled(dlg.busy).Clicked() && !dlg.busy {
						title := m.PluginsAddChooseArchive()
						go func() {
							paths, err := openDialog(mygo.OpenDialogOptions{
								Parent:      owner.settingsDialogParent(),
								Title:       title,
								ButtonLabel: title,
								Filters:     []mygo.FileFilter{{Name: title, Extensions: []string{"zip", "gz", "tgz"}}},
							})
							if err != nil || len(paths) == 0 {
								return
							}
							owner.runOnMain(func() {
								owner.installLocalPluginPath(paths[0], false)
							})
						}()
					}
				})
				if dlg.err != "" {
					ui.Text(dlg.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
				}
				ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(textButton(m.CommonCancel())).Disabled(dlg.busy).Clicked() && !dlg.busy {
						owner.plugins.addDlg = nil
					}
				})

			case 1:
				ui.Text(m.PluginsAddURLNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
				submitted := fieldInput(&dlg.url, m.PluginsAddURLPlaceholder()).AutoFocus().Submitted()
				if dlg.err != "" {
					ui.Text(dlg.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
				}
				ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(textButton(m.CommonCancel())).Disabled(dlg.busy).Clicked() && !dlg.busy {
						owner.plugins.addDlg = nil
					}
					label := m.PluginsInstall()
					if dlg.busy {
						label = m.PluginsInstalling()
					}
					canSubmit := !dlg.busy && strings.TrimSpace(dlg.url) != ""
					// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(accentButton(label)).Disabled(!canSubmit).Clicked() || (submitted && canSubmit) {
						owner.installPluginURL()
					}
				})

			case 2:
				ui.Text(m.PluginsAddTemplateNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
				// TODO(mygo 1.0): segmented no longer takes a context: give the key to the element it makes with .Key
				segmented(&dlg.tmplKind, m.PluginsAddTabTemplate(),
					m.PluginsAddTemplateTheme(), m.PluginsAddTemplateCLI())
				// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
				// TODO(mygo 1.0): Submitted() is gone: run the code in .OnSubmit(func() { … })
				submitted := fieldInput(&dlg.tmplID, m.PluginsAddTemplateID()).AutoFocus().Submitted()
				if dlg.err != "" {
					ui.Text(dlg.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
				}
				ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
					// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(textButton(m.CommonCancel())).Disabled(dlg.busy).Clicked() && !dlg.busy {
						owner.plugins.addDlg = nil
					}
					canSubmit := !dlg.busy && strings.TrimSpace(dlg.tmplID) != ""
					// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if pressable(accentButton(m.PluginsAddCreate())).Disabled(!canSubmit).Clicked() || (submitted && canSubmit) {
						owner.createPluginTemplate()
					}
				})
			}
		})
	})
	if !open {
		owner.plugins.addDlg = nil
	}
}

func (a *app) drawPluginNewScriptDialog() {
	owner := a.windowOwner()
	open := owner.plugins.scriptDlg != nil
	// TODO(mygo 1.0): ui.Modal takes a signal in 1.0, not a pointer: keep open in a *ui.Signal and pass it
	// TODO(mygo 1.0): ui.Modal is gone: use ui.Dialog(open, func(panel ui.Element) { … })
	ui.Modal(&open, func() {
		dlg := owner.plugins.scriptDlg
		if dlg == nil {
			return
		}
		m := L()

		ui.Column().Style(s.Width(sz(460)), s.Gap(12)).Children(func() {
			titleText(m.PluginsNewScriptTitle(), fsTitle)
			// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
			fieldInput(&dlg.name, m.PluginsNewScriptName()).AutoFocus()
			// TODO(mygo 1.0): fieldInput no longer takes a context: give the key to the element it makes with .Key
			fieldInput(&dlg.title, m.PluginsNewScriptDisplayTitle())
			// TODO(mygo 1.0): fieldArea no longer takes a context: give the key to the element it makes with .Key
			fieldArea(&dlg.body, m.PluginsNewScriptBody(), sz(140))
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if dlg.err != "" {
				ui.Text(dlg.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
			}
			ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if pressable(textButton(m.CommonCancel())).Disabled(dlg.busy).Clicked() && !dlg.busy {
					owner.plugins.scriptDlg = nil
				}
				canSubmit := !dlg.busy && strings.TrimSpace(dlg.name) != ""
				// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if pressable(accentButton(m.PluginsAddCreate())).Disabled(!canSubmit).Clicked() && canSubmit {
					owner.submitNewUserScript()
				}
			})
		})
	})
	if !open {
		owner.plugins.scriptDlg = nil
	}
}
