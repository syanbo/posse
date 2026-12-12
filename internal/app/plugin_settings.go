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
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
		owner.refreshPluginStatuses()
	}
	owner.reactive(func() {
		c := ui.Current()
		m := L()
		t := c.Theme()
		zh := isChineseLocale()

		if ph.err != "" {
			card().Style(s.Padding(16)).Children(func() {
				ui.Text(ph.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
			})
		}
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
			pressable(compactButton(m.PluginsOpenFolder())).Key("plugins-open-folder").OnClick(func() {
				owner.openLocalDir(plugin.PluginsDir(owner.home))
			})
		}, func() {
			ui.Column().Style(s.Padding(12, cardPad), s.Gap(12)).Children(func() {
				for _, p := range ph.plugins {
					id := p.Manifest.ID
					enabled := p.State.Enabled
					st := ph.statuses[id]
					statusLabel := m.PluginsStatusIdle()
					statusColor := s.Palette.TextMuted
					if p.LoadErr != "" {
						statusLabel = p.LoadErr
						statusColor = s.Palette.Danger
					} else if !enabled {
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
									owner.markDirty()
								})
							}
							toggleLabel := m.PluginsEnable()
							if enabled {
								toggleLabel = m.PluginsDisable()
							}
							pressable(textButton(toggleLabel).Disabled(ph.busyID != "")).OnClick(func() {
								if ph.busyID == "" {
									owner.setPluginEnabled(id, !enabled)
									owner.markDirty()
								}
							})
							pressable(textButton(m.PluginsRemove()).Disabled(ph.busyID != "")).OnClick(func() {
								if ph.busyID == "" {
									owner.removePluginByID(id)
									owner.markDirty()
								}
							})
						})
					})
				}
				if len(ph.plugins) > 0 && len(availableOfficial) > 0 {
					hline()
				}
				for _, off := range availableOfficial {
					offEntry := off
					title, desc := officialPluginLabels(m, offEntry)
					ui.Row().Key("off:"+offEntry.ID).Style(s.Gap(12), s.Align(s.Center), s.Padding(6, 0)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
								ui.Text(title).Style(s.FontSize(fsBody), s.FontWeight(s.Weight(fwMedium)))
								pluginOfficialBadge(m.PluginsOfficialBadge())
							})
							ui.Text(desc).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
							ui.Text(m.PluginsStatusNotInstalled()).Style(s.FontSize(fsSmall), s.TextColor(colors(t).faint))
						})
						if ph.busyID == offEntry.ID {
							accentButton(m.PluginsInstalling()).Disabled(true).Style(s.NoShrink(true))
						} else {
							pressable(accentButton(m.PluginsInstall()).Disabled(ph.busyID != "")).Style(s.NoShrink(true)).OnClick(func() {
								if ph.busyID == "" {
									owner.installOfficialPlugin(offEntry)
									owner.markDirty()
								}
							})
						}
					})
				}
			})
		})

		// 2. 单文件用户脚本（$POSSE_HOME/scripts/）
		settingsSection(m.PluginsScriptsTitle(), m.PluginsScriptsNote(), func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				pressable(compactButton(m.PluginsOpenScripts())).Key("plugins-open-scripts").OnClick(func() {
					owner.openLocalDir(plugin.ScriptsDir(owner.home))
				})
				pressable(compactAccentButton(m.PluginsNewScriptBtn())).Key("plugins-new-script").OnClick(func() {
					owner.plugins.scriptDlg = &pluginNewScriptDialog{
						body: "#!/usr/bin/env bash\nset -euo pipefail\necho \"Hello from Posse script\"\n",
					}
					owner.markDirty()
				})
			})
		}, func() {
			ui.Column().Style(s.Padding(12, cardPad), s.Gap(8)).Children(func() {
				if len(ph.scripts) == 0 {
					ui.Text(m.PluginsScriptsEmpty()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
					return
				}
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
	})
}

func pluginOfficialBadge(label string) {
	c := ui.Current()
	t := currentTheme(c)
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
	openSig := owner.dialogOpenCondSig(func() bool { return owner.plugins.addDlg != nil }, func() {
		owner.plugins.addDlg = nil
	})
	ui.Dialog(openSig, func(_ ui.Element) {
		dlg := owner.plugins.addDlg
		if dlg == nil {
			return
		}
		m := L()
		ui.Column().Style(s.Width(sz(440)), s.Gap(12)).Children(func() {
			titleText(m.PluginsAddTitle(), fsTitle)
			segmented(&dlg.tab, m.PluginsAddTitle(),
				m.PluginsAddTabLocal(), m.PluginsAddTabURL(), m.PluginsAddTabTemplate()).Key("plugin-add-tab").OnChange(func() {
				dlg.err = ""
				owner.markDirty()
			})

			ui.DynamicOn(func() int {
				owner.sigs.track()
				return dlg.tab
			}, func(tab int) {
				switch tab {
				case 0:
					owner.reactive(func() {
						ui.Text(m.PluginsAddLocalNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
						ui.Row().Style(s.Gap(8)).Children(func() {
							pressable(accentButton(m.PluginsAddChooseFolder())).Key("plugin-add-dir").Disabled(dlg.busy).OnClick(func() {
								if dlg.busy {
									return
								}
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
										owner.markDirty()
									})
								}()
							})
							pressable(textButton(m.PluginsAddChooseArchive())).Key("plugin-add-arc").Disabled(dlg.busy).OnClick(func() {
								if dlg.busy {
									return
								}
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
										owner.markDirty()
									})
								}()
							})
						})
						if dlg.err != "" {
							ui.Text(dlg.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
						}
						ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
							pressable(textButton(m.CommonCancel())).Key("plugin-add-cancel-0").Disabled(dlg.busy).OnClick(func() {
								if !dlg.busy {
									owner.plugins.addDlg = nil
									owner.markDirty()
								}
							})
						})
					})

				case 1:
					submitURL := func() {
						if !dlg.busy && strings.TrimSpace(dlg.url) != "" {
							owner.installPluginURL()
							owner.markDirty()
						}
					}
					ui.Text(m.PluginsAddURLNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
					urlIn := fieldInput(&dlg.url, m.PluginsAddURLPlaceholder())
					urlIn.Key("plugin-add-url").AutoFocus()
					urlIn.OnChange(owner.markDirty)
					urlIn.OnSubmit(submitURL)
					owner.reactive(func() {
						if dlg.err != "" {
							ui.Text(dlg.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
						}
						ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
							pressable(textButton(m.CommonCancel())).Key("plugin-add-cancel-1").Disabled(dlg.busy).OnClick(func() {
								if !dlg.busy {
									owner.plugins.addDlg = nil
									owner.markDirty()
								}
							})
							label := m.PluginsInstall()
							if dlg.busy {
								label = m.PluginsInstalling()
							}
							canSubmit := !dlg.busy && strings.TrimSpace(dlg.url) != ""
							pressable(accentButton(label)).Key("plugin-add-submit-url").Disabled(!canSubmit).OnClick(submitURL)
						})
					})

				case 2:
					submitTmpl := func() {
						if !dlg.busy && strings.TrimSpace(dlg.tmplID) != "" {
							owner.createPluginTemplate()
							owner.markDirty()
						}
					}
					ui.Text(m.PluginsAddTemplateNote()).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.TextMuted))
					segmented(&dlg.tmplKind, m.PluginsAddTabTemplate(),
						m.PluginsAddTemplateTheme(), m.PluginsAddTemplateCLI()).Key("plugin-add-tmpl-kind")
					idIn := fieldInput(&dlg.tmplID, m.PluginsAddTemplateID())
					idIn.Key("plugin-add-tmpl-id").AutoFocus()
					idIn.OnChange(owner.markDirty)
					idIn.OnSubmit(submitTmpl)
					owner.reactive(func() {
						if dlg.err != "" {
							ui.Text(dlg.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
						}
						ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
							pressable(textButton(m.CommonCancel())).Key("plugin-add-cancel-2").Disabled(dlg.busy).OnClick(func() {
								if !dlg.busy {
									owner.plugins.addDlg = nil
									owner.markDirty()
								}
							})
							canSubmit := !dlg.busy && strings.TrimSpace(dlg.tmplID) != ""
							pressable(accentButton(m.PluginsAddCreate())).Key("plugin-add-submit-tmpl").Disabled(!canSubmit).OnClick(submitTmpl)
						})
					})
				}
			})
		})
	})
}

func (a *app) drawPluginNewScriptDialog() {
	owner := a.windowOwner()
	openSig := owner.dialogOpenCondSig(func() bool { return owner.plugins.scriptDlg != nil }, func() {
		owner.plugins.scriptDlg = nil
	})
	ui.Dialog(openSig, func(_ ui.Element) {
		dlg := owner.plugins.scriptDlg
		if dlg == nil {
			return
		}
		m := L()
		ui.Column().Style(s.Width(sz(460)), s.Gap(12)).Children(func() {
			titleText(m.PluginsNewScriptTitle(), fsTitle)
			nameIn := fieldInput(&dlg.name, m.PluginsNewScriptName())
			nameIn.Key("plugin-script-name").AutoFocus()
			nameIn.OnChange(owner.markDirty)
			fieldInput(&dlg.title, m.PluginsNewScriptDisplayTitle()).Key("plugin-script-title")
			fieldArea(&dlg.body, m.PluginsNewScriptBody(), sz(140)).Key("plugin-script-body")
			owner.reactive(func() {
				if dlg.err != "" {
					ui.Text(dlg.err).Style(s.FontSize(fsSmall), s.TextColor(s.Palette.Danger))
				}
				ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
					pressable(textButton(m.CommonCancel())).Key("plugin-script-cancel").Disabled(dlg.busy).OnClick(func() {
						if !dlg.busy {
							owner.plugins.scriptDlg = nil
							owner.markDirty()
						}
					})
					canSubmit := !dlg.busy && strings.TrimSpace(dlg.name) != ""
					pressable(accentButton(m.PluginsAddCreate())).Key("plugin-script-create").Disabled(!canSubmit).OnClick(func() {
						if canSubmit {
							owner.submitNewUserScript()
							owner.markDirty()
						}
					})
				})
			})
		})
	})
}
