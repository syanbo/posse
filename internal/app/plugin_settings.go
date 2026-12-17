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
	if !ph.updatesChecked {
		owner.checkOfficialPluginUpdates(false)
	}
	owner.reactive(func() {
		_, pal := curPalette()
		m := L()
		zh := isChineseLocale()

		if ph.err != "" {
			card().Style(s.Padding(16)).Children(func() {
				smallText(ph.err, s.Palette.Danger)
			})
		}
		if ph.notice != "" {
			card().Style(s.Padding(16)).Children(func() {
				mutedText(ph.notice)
			})
		}

		// 1. 插件列表（已安装插件在前，官方插件带「官方」标识；未安装的官方插件排在下方可直接一键安装）
		installedSet := make(map[string]bool, len(ph.plugins))
		hasInstalledOfficial := false
		for _, p := range ph.plugins {
			installedSet[p.Manifest.ID] = true
			if plugin.IsOfficialID(p.Manifest.ID) && p.State.Source != "link" && !p.IsSymlink {
				hasInstalledOfficial = true
			}
		}
		officialByID := make(map[string]plugin.OfficialEntry)
		var availableOfficial []plugin.OfficialEntry
		for _, off := range plugin.OfficialCatalog() {
			officialByID[off.ID] = off
			if !installedSet[off.ID] {
				availableOfficial = append(availableOfficial, off)
			}
		}

		settingsSection(m.PluginsInstalledTitle(), m.PluginsInstalledNote(), func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				if hasInstalledOfficial {
					lbl := m.PluginsCheckUpdates()
					if ph.checkingUpdates {
						lbl = m.PluginsCheckingUpdates()
					}
					pressable(compactButton(lbl).Disabled(ph.checkingUpdates || ph.busyID != "")).Key("plugins-check-updates").OnClick(func() {
						owner.checkOfficialPluginUpdates(true)
					})
				}
				pressable(compactButton(m.PluginsOpenFolder())).Key("plugins-open-folder").OnClick(func() {
					owner.openLocalDir(plugin.PluginsDir(owner.home))
				})
			})
		}, func() {
			ui.Column().Style(s.Padding(12, cardPad), s.Gap(12)).Children(func() {
				for _, p := range ph.plugins {
					id := p.Manifest.ID
					enabled := p.State.Enabled
					st := ph.statuses[id]
					statusLabel, statusColor := m.PluginsStatusIdle(), s.Palette.TextMuted
					switch {
					case p.LoadErr != "":
						statusLabel, statusColor = p.LoadErr, s.Palette.Danger
					case !enabled:
						statusLabel = m.PluginsStatusDisabled()
					case st.Running:
						statusLabel, statusColor = m.PluginsStatusRunning(formatPluginMemory(st.MemoryKB)), pal.sage
					}
					upd, hasUpd := ph.updates[id]
					offEntry, isOfficial := officialByID[id]

					ui.Row().Key("inst:"+id).Style(s.Gap(8), s.Align(s.Center), s.Padding(6, 0)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
								bodyText(p.Manifest.DisplayName(zh), s.FontWeight(s.Weight(fwMedium)))
								if plugin.IsOfficialID(id) {
									pluginOfficialBadge(m.PluginsOfficialBadge())
								}
								smallText(p.Manifest.Version, pal.faint)
							})
							if desc := p.Manifest.DisplayDescription(zh); desc != "" {
								mutedText(desc)
							}
							smallText(statusLabel, statusColor)
						})
						ui.Row().Style(s.Gap(6), s.NoShrink(true), s.Align(s.Center)).Children(func() {
							if hasUpd && isOfficial && p.State.Source != "link" && !p.IsSymlink && plugin.CompareVersions(upd.Version, p.Manifest.Version) > 0 {
								if ph.busyID == id {
									accentButton(m.PluginsUpdating()).Disabled(true)
								} else {
									pressable(accentButton(m.PluginsUpdateTo(upd.Version)).Disabled(ph.busyID != "")).Key("upd:" + id).OnClick(func() {
										if ph.busyID == "" {
											owner.updateOfficialPlugin(offEntry)
											owner.markDirty()
										}
									})
								}
							}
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
								bodyText(title, s.FontWeight(s.Weight(fwMedium)))
								pluginOfficialBadge(m.PluginsOfficialBadge())
							})
							mutedText(desc)
							smallText(m.PluginsStatusNotInstalled(), pal.faint)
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
					mutedText(m.PluginsScriptsEmpty())
					return
				}
				for _, sc := range ph.scripts {
					script := sc
					ui.Row().Key("script:"+sc.Name).Style(s.Gap(8), s.Align(s.Center), s.Padding(4, 0)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							bodyText(script.Title, s.FontWeight(s.Weight(fwMedium)))
							if script.Description != "" {
								mutedText(script.Description)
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
	_, p := curPalette()
	ui.Box().Style(s.Padding(2, 6), s.Radius(rSmall), s.Background(p.tint), s.NoShrink(true)).Children(func() {
		smallText(label, s.Palette.Accent, s.FontWeight(s.Weight(fwMedium)))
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

func pluginDialogFooter(errText, cancelKey string, busy bool, onCancel func(), primary func()) {
	if errText != "" {
		smallText(errText, s.Palette.Danger)
	}
	ui.Row().Style(s.Gap(8), s.Justify(s.End), s.Padding(4, 0, 0, 0)).Children(func() {
		pressable(textButton(L().CommonCancel())).Key(cancelKey).Disabled(busy).OnClick(func() {
			if !busy {
				onCancel()
			}
		})
		if primary != nil {
			primary()
		}
	})
}

func (a *app) drawPluginAddDialog() {
	owner := a.windowOwner()
	openSig := owner.dialogOpenCondSig(func() bool {
		owner.sigs.settingsSig().Get()
		return owner.plugins.addDlg != nil
	}, func() {
		owner.plugins.addDlg = nil
	})
	anchoredDialog(openSig, 0.11, func(panel ui.Element) {
		panel.Key("plugin-add-dialog")
		ui.DynamicOn(func() *pluginAddDialog {
			owner.sigs.track()
			owner.sigs.settingsSig().Get()
			return owner.plugins.addDlg
		}, func(dlg *pluginAddDialog) {
			if dlg == nil {
				return
			}
			m := L()
			tabSig := ui.NewSignal(dlg.tab)
			urlSig := ui.NewSignal(dlg.url)
			tmplIDSig := ui.NewSignal(dlg.tmplID)
			tmplKindSig := ui.NewSignal(dlg.tmplKind)
			formRev := ui.NewSignal(uint64(0))
			bumpForm := func() { formRev.Update(func(n uint64) uint64 { return n + 1 }) }

			ui.Watch(func() [2]uint64 {
				return [2]uint64{owner.sigs.track(), owner.sigs.settingsSig().Get()}
			}, func(_, _ [2]uint64) {
				if owner.plugins.addDlg != dlg {
					return
				}
				changed := false
				if tabSig.Peek() != dlg.tab {
					tabSig.Set(dlg.tab)
					changed = true
				}
				if urlSig.Peek() != dlg.url {
					urlSig.Set(dlg.url)
					changed = true
				}
				if tmplIDSig.Peek() != dlg.tmplID {
					tmplIDSig.Set(dlg.tmplID)
					changed = true
				}
				if tmplKindSig.Peek() != dlg.tmplKind {
					tmplKindSig.Set(dlg.tmplKind)
					changed = true
				}
				if changed {
					bumpForm()
				}
			})

			closeAdd := func() {
				owner.plugins.addDlg = nil
				openSig.Set(false)
				owner.markDirty()
			}
			pickLocal := func(title string, isDir bool, filters []mygo.FileFilter) {
				if dlg.busy {
					return
				}
				go func() {
					paths, err := openDialog(mygo.OpenDialogOptions{
						Parent:      owner.settingsDialogParent(),
						Title:       title,
						ButtonLabel: title,
						Directory:   isDir,
						Filters:     filters,
					})
					if err != nil || len(paths) == 0 {
						return
					}
					owner.runOnMain(func() {
						owner.installLocalPluginPath(paths[0], isDir)
						owner.markDirty()
					})
				}()
			}
			submitURL := func() {
				if !dlg.busy && strings.TrimSpace(dlg.url) != "" {
					owner.installPluginURL()
					owner.markDirty()
				}
			}
			submitTmpl := func() {
				if !dlg.busy && strings.TrimSpace(dlg.tmplID) != "" {
					owner.createPluginTemplate()
					owner.markDirty()
				}
			}
			ui.Column().Style(s.Width(sz(440)), s.MaxWidth(s.Percent(100)), s.Shrink(1), s.MinHeight(0), s.Gap(12)).Children(func() {
				titleText(m.PluginsAddTitle(), fsTitle)
				// 顶部分段常驻；表单正文区与底栏分离，表单槽按最小稳态高度对齐（英文两行说明或报错时可向下安全撑开且支持滚动兜底）。
				segmentedSig(tabSig, m.PluginsAddTitle(),
					m.PluginsAddTabLocal(), m.PluginsAddTabURL(), m.PluginsAddTabTemplate()).Key("plugin-add-tab").OnChange(func() {
					dlg.tab = tabSig.Peek()
					dlg.err = ""
					bumpForm()
				})

				ui.ScrollView().Key("plugin-add-scroll").Style(s.Shrink(1), s.MinHeight(0)).Children(func() {
					ui.Column().Style(s.MinHeight(sz(116)), s.Gap(12)).Children(func() {
						ui.DynamicOn(tabSig.Get, func(tab int) {
							switch tab {
							case 0:
								mutedText(m.PluginsAddLocalNote())
								ui.Row().Style(s.Gap(8)).Children(func() {
									pressable(accentButton(m.PluginsAddChooseFolder())).Key("plugin-add-dir").Disabled(func() bool {
										owner.sigs.track()
										owner.sigs.settingsSig().Get()
										return dlg.busy
									}).OnClick(func() {
										pickLocal(m.PluginsAddChooseFolder(), true, nil)
									})
									pressable(textButton(m.PluginsAddChooseArchive())).Key("plugin-add-arc").Disabled(func() bool {
										owner.sigs.track()
										owner.sigs.settingsSig().Get()
										return dlg.busy
									}).OnClick(func() {
										title := m.PluginsAddChooseArchive()
										pickLocal(title, false, []mygo.FileFilter{{Name: title, Extensions: []string{"zip", "gz", "tgz"}}})
									})
								})

							case 1:
								mutedText(m.PluginsAddURLNote())
								urlIn := fieldBox(urlSig, &dlg.url, m.PluginsAddURLPlaceholder(), 0, 0, false, nil)
								urlIn.Key("plugin-add-url").AutoFocus()
								urlIn.OnChange(func() {
									dlg.url = urlSig.Peek()
									bumpForm()
								})
								urlIn.OnSubmit(submitURL)

							case 2:
								mutedText(m.PluginsAddTemplateNote())
								segmentedSig(tmplKindSig, m.PluginsAddTabTemplate(),
									m.PluginsAddTemplateTheme(), m.PluginsAddTemplateCLI()).Key("plugin-add-tmpl-kind").OnChange(func() {
									dlg.tmplKind = tmplKindSig.Peek()
									bumpForm()
								})
								idIn := fieldBox(tmplIDSig, &dlg.tmplID, m.PluginsAddTemplateID(), 0, 0, false, nil)
								idIn.Key("plugin-add-tmpl-id").AutoFocus()
								idIn.OnChange(func() {
									dlg.tmplID = tmplIDSig.Peek()
									bumpForm()
								})
								idIn.OnSubmit(submitTmpl)
							}
						})
					})
				})

				ui.Dynamic(func() {
					owner.sigs.track()
					owner.sigs.settingsSig().Get()
					formRev.Get()
					tab := tabSig.Get()
					switch tab {
					case 1:
						pluginDialogFooter(dlg.err, "plugin-add-cancel-1", dlg.busy, closeAdd, func() {
							label := m.PluginsInstall()
							if dlg.busy {
								label = m.PluginsInstalling()
							}
							canSubmit := !dlg.busy && strings.TrimSpace(dlg.url) != ""
							pressable(accentButton(label)).Key("plugin-add-submit-url").Disabled(!canSubmit).OnClick(submitURL)
						})
					case 2:
						pluginDialogFooter(dlg.err, "plugin-add-cancel-2", dlg.busy, closeAdd, func() {
							canSubmit := !dlg.busy && strings.TrimSpace(dlg.tmplID) != ""
							pressable(accentButton(m.PluginsAddCreate())).Key("plugin-add-submit-tmpl").Disabled(!canSubmit).OnClick(submitTmpl)
						})
					default:
						pluginDialogFooter(dlg.err, "plugin-add-cancel-0", dlg.busy, closeAdd, nil)
					}
				})
			})
		})
	})
}

func (a *app) drawPluginNewScriptDialog() {
	owner := a.windowOwner()
	openSig := owner.dialogOpenCondSig(func() bool {
		owner.sigs.settingsSig().Get()
		return owner.plugins.scriptDlg != nil
	}, func() {
		owner.plugins.scriptDlg = nil
	})
	anchoredDialog(openSig, 0.11, func(panel ui.Element) {
		panel.Key("plugin-new-script-dialog")
		ui.DynamicOn(func() *pluginNewScriptDialog {
			owner.sigs.track()
			owner.sigs.settingsSig().Get()
			return owner.plugins.scriptDlg
		}, func(dlg *pluginNewScriptDialog) {
			if dlg == nil {
				return
			}
			m := L()
			nameSig := ui.NewSignal(dlg.name)
			titleSig := ui.NewSignal(dlg.title)
			bodySig := ui.NewSignal(dlg.body)
			formRev := ui.NewSignal(uint64(0))
			bumpForm := func() { formRev.Update(func(n uint64) uint64 { return n + 1 }) }

			ui.Watch(func() [2]uint64 {
				return [2]uint64{owner.sigs.track(), owner.sigs.settingsSig().Get()}
			}, func(_, _ [2]uint64) {
				if owner.plugins.scriptDlg != dlg {
					return
				}
				changed := false
				if nameSig.Peek() != dlg.name {
					nameSig.Set(dlg.name)
					changed = true
				}
				if titleSig.Peek() != dlg.title {
					titleSig.Set(dlg.title)
					changed = true
				}
				if bodySig.Peek() != dlg.body {
					bodySig.Set(dlg.body)
					changed = true
				}
				if changed {
					bumpForm()
				}
			})

			ui.Column().Style(s.Width(sz(460)), s.MaxWidth(s.Percent(100)), s.Shrink(1), s.MinHeight(0), s.Gap(12)).Children(func() {
				titleText(m.PluginsNewScriptTitle(), fsTitle)
				ui.ScrollView().Key("plugin-script-scroll").Style(s.Shrink(1), s.MinHeight(0)).Children(func() {
					ui.Column().Style(s.Gap(12)).Children(func() {
						nameIn := fieldBox(nameSig, &dlg.name, m.PluginsNewScriptName(), 0, 0, false, nil)
						nameIn.Key("plugin-script-name").AutoFocus()
						nameIn.OnChange(func() {
							dlg.name = nameSig.Peek()
							bumpForm()
						})
						titleIn := fieldBox(titleSig, &dlg.title, m.PluginsNewScriptDisplayTitle(), 0, 0, false, nil)
						titleIn.Key("plugin-script-title").OnChange(func() {
							dlg.title = titleSig.Peek()
						})
						bodyIn := fieldAreaSig(bodySig, m.PluginsNewScriptBody(), sz(140))
						bodyIn.Key("plugin-script-body").OnChange(func() {
							dlg.body = bodySig.Peek()
						})
					})
				})
				ui.Dynamic(func() {
					owner.sigs.track()
					owner.sigs.settingsSig().Get()
					formRev.Get()
					pluginDialogFooter(dlg.err, "plugin-script-cancel", dlg.busy, func() {
						owner.plugins.scriptDlg = nil
						openSig.Set(false)
						owner.markDirty()
					}, func() {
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
	})
}
