package app

import (
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/plugin"
	"posse/locales"
)

// pluginSettings 渲染「设置 → 插件」页面（固定作用于本机 $POSSE_HOME，不受远端 SSH 视图影响）。
func (a *app) pluginSettings(c *ui.Context) {
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
		owner.refreshPluginStatuses()
	}
	m := L(c)
	t := c.Theme()
	zh := isChineseLocale(c)

	if ph.err != "" {
		card(c).Padding(16).Children(func() {
			ui.Text(c, ph.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
		})
	}
	if ph.notice != "" {
		card(c).Padding(16).Children(func() {
			ui.Text(c, ph.notice).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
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

	settingsSection(c, m.PluginsInstalledTitle(), m.PluginsInstalledNote(), func() {
		if pressable(compactButton(c.Key("plug-open-dir"), m.PluginsOpenFolder())).Clicked() {
			owner.openLocalDir(plugin.PluginsDir(owner.home))
		}
	}, func() {
		ui.Column(c).Padding(12, cardPad).Gap(12).Children(func() {
			for _, p := range ph.plugins {
				id := p.Manifest.ID
				st := ph.statuses[id]
				statusLabel := m.PluginsStatusIdle()
				statusColor := t.TextMuted
				if p.LoadErr != "" {
					statusLabel = p.LoadErr
					statusColor = t.Danger
				} else if !p.State.Enabled {
					statusLabel = m.PluginsStatusDisabled()
				} else if st.Running {
					statusLabel = m.PluginsStatusRunning(formatPluginMemory(st.MemoryKB))
					statusColor = colors(t).sage
				}

				ui.Row(c.Key("inst:"+id)).Gap(8).AlignItems(ui.Center).Padding(6, 0).Children(func() {
					ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, p.Manifest.DisplayName(zh)).FontSize(fsBody).FontWeight(fwMedium)
							if plugin.IsOfficialID(id) {
								pluginOfficialBadge(c, m.PluginsOfficialBadge())
							}
							ui.Text(c, p.Manifest.Version).FontSize(fsSmall).TextColor(colors(t).faint)
						})
						if desc := p.Manifest.DisplayDescription(zh); desc != "" {
							ui.Text(c, desc).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
						}
						ui.Text(c, statusLabel).FontSize(fsSmall).TextColor(statusColor)
					})
					ui.Row(c).Gap(6).Shrink(0).AlignItems(ui.Center).Children(func() {
						if st.Running {
							if pressable(textButton(c, m.PluginsStop())).Clicked() {
								owner.stopPluginProcess(id)
							}
						}
						toggleLabel := m.PluginsEnable()
						if p.State.Enabled {
							toggleLabel = m.PluginsDisable()
						}
						if pressable(textButton(c, toggleLabel).Disabled(ph.busyID != "")).Clicked() && ph.busyID == "" {
							owner.setPluginEnabled(id, !p.State.Enabled)
						}
						if pressable(textButton(c, m.PluginsRemove()).Disabled(ph.busyID != "")).Clicked() && ph.busyID == "" {
							owner.removePluginByID(id)
						}
					})
				})
			}
			if len(ph.plugins) > 0 && len(availableOfficial) > 0 {
				hline(c)
			}
			for _, off := range availableOfficial {
				title, desc := officialPluginLabels(m, off)
				ui.Row(c.Key("off:"+off.ID)).Gap(12).AlignItems(ui.Center).Padding(6, 0).Children(func() {
					ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
						ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, title).FontSize(fsBody).FontWeight(fwMedium)
							pluginOfficialBadge(c, m.PluginsOfficialBadge())
						})
						ui.Text(c, desc).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
						ui.Text(c, m.PluginsStatusNotInstalled()).FontSize(fsSmall).TextColor(colors(t).faint)
					})
					if ph.busyID == off.ID {
						accentButton(c, m.PluginsInstalling()).Disabled(true).Shrink(0)
					} else if pressable(accentButton(c, m.PluginsInstall()).Disabled(ph.busyID != "")).Shrink(0).Clicked() && ph.busyID == "" {
						owner.installOfficialPlugin(off)
					}
				})
			}
		})
	})

	// 2. 单文件用户脚本（$POSSE_HOME/scripts/）
	settingsSection(c, m.PluginsScriptsTitle(), m.PluginsScriptsNote(), func() {
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if pressable(compactButton(c.Key("plug-open-scripts"), m.PluginsOpenScripts())).Clicked() {
				owner.openLocalDir(plugin.ScriptsDir(owner.home))
			}
			if pressable(compactAccentButton(c.Key("plug-new-script"), m.PluginsNewScriptBtn())).Clicked() {
				owner.plugins.scriptDlg = &pluginNewScriptDialog{
					body: "#!/usr/bin/env bash\nset -euo pipefail\necho \"Hello from Posse script\"\n",
				}
			}
		})
	}, func() {
		ui.Column(c).Padding(12, cardPad).Gap(8).Children(func() {
			if len(ph.scripts) == 0 {
				ui.Text(c, m.PluginsScriptsEmpty()).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
				return
			}
			for _, sc := range ph.scripts {
				script := sc
				ui.Row(c.Key("script:"+sc.Name)).Gap(8).AlignItems(ui.Center).Padding(4, 0).Children(func() {
					ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(c, script.Title).FontSize(fsBody).FontWeight(fwMedium)
						if script.Description != "" {
							ui.Text(c, script.Description).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
						}
					})
					if pressable(textButton(c, m.PluginsRunScript())).Shrink(0).Clicked() {
						owner.runUserScript(script)
					}
				})
			}
		})
	})
}

// pluginThemePickers 在「设置 → 外观」主题卡片内渲染浅色/深色 L0 主题插件选择器。
func (a *app) pluginThemePickers(c *ui.Context) {
	owner := a.windowOwner()
	ph := &owner.plugins
	if !ph.loaded {
		owner.loadPluginsAndThemes()
	}
	if len(ph.lightList) == 0 && len(ph.darkList) == 0 {
		return
	}
	m := L(c)
	zh := isChineseLocale(c)

	renderPicker := func(label, currentID string, opts []pluginThemeOption, onSelect func(id string)) {
		if len(opts) == 0 {
			return
		}
		ids := make([]string, 0, len(opts)+1)
		names := make([]string, 0, len(opts)+1)
		ids = append(ids, "")
		names = append(names, m.SettingsThemeBuiltin())
		for _, o := range opts {
			ids = append(ids, o.ID)
			name := o.Name
			if zh && o.NameZh != "" {
				name = o.NameZh
			}
			names = append(names, name)
		}
		sel := max(slices.Index(ids, currentID), 0)
		settingsRow(c, label, func() {
			if segmented(c, &sel, label, names...) {
				onSelect(ids[sel])
			}
		})
	}

	renderPicker(m.SettingsThemeLightPreset(), owner.state.ThemeLight, ph.lightList, func(id string) {
		owner.state.ThemeLight = id
		owner.saveState()
		owner.applyActiveThemes()
	})
	renderPicker(m.SettingsThemeDarkPreset(), owner.state.ThemeDark, ph.darkList, func(id string) {
		owner.state.ThemeDark = id
		owner.saveState()
		owner.applyActiveThemes()
	})
}

func pluginOfficialBadge(c *ui.Context, label string) {
	t := c.Theme()
	ui.Box(c).Padding(2, 6).Radius(rSmall).Background(colors(t).tint).Shrink(0).Children(func() {
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.Accent)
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
func (a *app) pluginSettingsDialogs(c *ui.Context) {
	a.drawPluginAddDialog(c)
	a.drawPluginNewScriptDialog(c)
}

func (a *app) drawPluginAddDialog(c *ui.Context) {
	owner := a.windowOwner()
	open := owner.plugins.addDlg != nil
	ui.Modal(c, &open, func() {
		dlg := owner.plugins.addDlg
		if dlg == nil {
			return
		}
		m := L(c)
		t := c.Theme()
		ui.Column(c).Width(sz(440)).Gap(12).Children(func() {
			titleText(c, m.PluginsAddTitle(), fsTitle)
			if segmented(c.Key("plug-add-tabs"), &dlg.tab, m.PluginsAddTitle(),
				m.PluginsAddTabLocal(), m.PluginsAddTabURL(), m.PluginsAddTabTemplate()) {
				dlg.err = ""
			}

			switch dlg.tab {
			case 0:
				ui.Text(c, m.PluginsAddLocalNote()).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
				ui.Row(c).Gap(8).Children(func() {
					if pressable(accentButton(c.Key("plug-pick-dir"), m.PluginsAddChooseFolder())).Disabled(dlg.busy).Clicked() && !dlg.busy {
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
					if pressable(textButton(c.Key("plug-pick-arc"), m.PluginsAddChooseArchive())).Disabled(dlg.busy).Clicked() && !dlg.busy {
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
					ui.Text(c, dlg.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
				}
				ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
					if pressable(textButton(c.Key("plug-add-close"), m.CommonCancel())).Disabled(dlg.busy).Clicked() && !dlg.busy {
						owner.plugins.addDlg = nil
					}
				})

			case 1:
				ui.Text(c, m.PluginsAddURLNote()).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
				submitted := fieldInput(c.Key("plug-add-url"), &dlg.url, m.PluginsAddURLPlaceholder()).AutoFocus().Submitted()
				if dlg.err != "" {
					ui.Text(c, dlg.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
				}
				ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
					if pressable(textButton(c.Key("plug-url-cancel"), m.CommonCancel())).Disabled(dlg.busy).Clicked() && !dlg.busy {
						owner.plugins.addDlg = nil
					}
					label := m.PluginsInstall()
					if dlg.busy {
						label = m.PluginsInstalling()
					}
					canSubmit := !dlg.busy && strings.TrimSpace(dlg.url) != ""
					if pressable(accentButton(c.Key("plug-url-submit"), label)).Disabled(!canSubmit).Clicked() || (submitted && canSubmit) {
						owner.installPluginURL()
					}
				})

			case 2:
				ui.Text(c, m.PluginsAddTemplateNote()).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
				segmented(c.Key("plug-tmpl-kind"), &dlg.tmplKind, m.PluginsAddTabTemplate(),
					m.PluginsAddTemplateTheme(), m.PluginsAddTemplateCLI())
				submitted := fieldInput(c.Key("plug-tmpl-id"), &dlg.tmplID, m.PluginsAddTemplateID()).AutoFocus().Submitted()
				if dlg.err != "" {
					ui.Text(c, dlg.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
				}
				ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
					if pressable(textButton(c.Key("plug-tmpl-cancel"), m.CommonCancel())).Disabled(dlg.busy).Clicked() && !dlg.busy {
						owner.plugins.addDlg = nil
					}
					canSubmit := !dlg.busy && strings.TrimSpace(dlg.tmplID) != ""
					if pressable(accentButton(c.Key("plug-tmpl-submit"), m.PluginsAddCreate())).Disabled(!canSubmit).Clicked() || (submitted && canSubmit) {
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

func (a *app) drawPluginNewScriptDialog(c *ui.Context) {
	owner := a.windowOwner()
	open := owner.plugins.scriptDlg != nil
	ui.Modal(c, &open, func() {
		dlg := owner.plugins.scriptDlg
		if dlg == nil {
			return
		}
		m := L(c)
		t := c.Theme()
		ui.Column(c).Width(sz(460)).Gap(12).Children(func() {
			titleText(c, m.PluginsNewScriptTitle(), fsTitle)
			fieldInput(c.Key("plug-sc-name"), &dlg.name, m.PluginsNewScriptName()).AutoFocus()
			fieldInput(c.Key("plug-sc-title"), &dlg.title, m.PluginsNewScriptDisplayTitle())
			fieldArea(c.Key("plug-sc-body"), &dlg.body, m.PluginsNewScriptBody(), sz(140))
			if dlg.err != "" {
				ui.Text(c, dlg.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
			}
			ui.Row(c).Gap(8).Justify(ui.End).Padding(4, 0, 0, 0).Children(func() {
				if pressable(textButton(c.Key("plug-sc-cancel"), m.CommonCancel())).Disabled(dlg.busy).Clicked() && !dlg.busy {
					owner.plugins.scriptDlg = nil
				}
				canSubmit := !dlg.busy && strings.TrimSpace(dlg.name) != ""
				if pressable(accentButton(c.Key("plug-sc-submit"), m.PluginsAddCreate())).Disabled(!canSubmit).Clicked() && canSubmit {
					owner.submitNewUserScript()
				}
			})
		})
	})
	if !open {
		owner.plugins.scriptDlg = nil
	}
}
