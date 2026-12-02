package app

import (
	"slices"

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

	// 1. 官方可选装插件（按需下载安装）
	installedSet := make(map[string]bool, len(ph.plugins))
	for _, p := range ph.plugins {
		installedSet[p.Manifest.ID] = true
	}
	settingsCard(c, m.PluginsOfficialTitle(), m.PluginsOfficialNote(), func() {
		for _, off := range plugin.OfficialCatalog() {
			title, desc := officialPluginLabels(m, off)
			ui.Row(c.Key("off:" + off.ID)).Gap(12).AlignItems(ui.Center).Children(func() {
				ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(c, title).FontSize(fsBody).FontWeight(fwMedium)
					ui.Text(c, desc).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
				})
				switch {
				case installedSet[off.ID]:
					ui.Text(c, m.PluginsInstalledBadge()).FontSize(fsSmall).TextColor(colors(t).sage).Shrink(0)
				case ph.busyID == off.ID:
					accentButton(c, m.PluginsInstalling()).Disabled(true).Shrink(0)
				default:
					if pressable(accentButton(c, m.PluginsInstall()).Disabled(ph.busyID != "")).Shrink(0).Clicked() && ph.busyID == "" {
						owner.installOfficialPlugin(off)
					}
				}
			})
		}
	})

	// 2. 已安装插件
	settingsCard(c, m.PluginsInstalledTitle(), m.PluginsInstalledNote(), func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if pressable(textButton(c, m.PluginsReload())).Clicked() {
				owner.loadPluginsAndThemes()
				owner.refreshPluginStatuses()
			}
			if pressable(textButton(c, m.PluginsOpenFolder())).Clicked() {
				owner.openLocalDir(plugin.PluginsDir(owner.home))
			}
		})
		if len(ph.plugins) == 0 {
			ui.Text(c, m.PluginsInstalledEmpty()).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
			return
		}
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
	})

	// 3. 单文件用户脚本（$POSSE_HOME/scripts/）
	settingsCard(c, m.PluginsScriptsTitle(), m.PluginsScriptsNote(), func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			if pressable(textButton(c, m.PluginsOpenScripts())).Clicked() {
				owner.openLocalDir(plugin.ScriptsDir(owner.home))
			}
		})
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
