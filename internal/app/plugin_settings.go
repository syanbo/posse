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
// 仅订阅 pluginsSig，使主窗口和其他设置域的刷新不会重建插件列表。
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
	owner.reactiveOn((*appSignals).pluginsSig, func() {
		_, pal := curPalette()
		m := L()
		zh := isChineseLocale()

		// 仅在注册表文件本身损坏无法加载时兜底展示顶栏错误；常规安装/启停/脚本反馈全部就地落位，零整页位移。
		if ph.err != "" {
			card().Style(s.Padding(16)).Children(func() {
				smallText(ph.err, s.Palette.Danger)
			})
		}

		installedByID := make(map[string]plugin.Installed, len(ph.plugins))
		var customInstalled []plugin.Installed
		hasInstalledOfficial := false
		for _, p := range ph.plugins {
			installedByID[p.Manifest.ID] = p
			if plugin.IsOfficialID(p.Manifest.ID) {
				if p.State.Source != "link" && !p.IsSymlink {
					hasInstalledOfficial = true
				}
				continue
			}
			customInstalled = append(customInstalled, p)
		}

		// 1. 官方插件固定分组：安装前后位置不动，仅原地切换状态与动作，避免跨区跳动。
		officialCatalog := plugin.OfficialCatalog()
		updateStatusColor := pal.sage
		if ph.updateNoticeErr {
			updateStatusColor = s.Palette.Danger
		}
		pluginSection(m.PluginsOfficialTitle(), "", ph.updateNotice, updateStatusColor, func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				if hasInstalledOfficial {
					lbl := m.PluginsCheckUpdates()
					if ph.manualCheckBusy {
						lbl = m.PluginsCheckingUpdates()
					}
					// MinWidth 覆盖中英文「检查更新」与「检查中…」，切换检查态不横向跳动。
					pressable(compactButton(lbl).Style(s.MinWidth(sz(90))).Disabled(ph.manualCheckBusy || ph.busyID != "")).Key("plugins-check-updates").OnClick(func() {
						owner.checkOfficialPluginUpdates(true)
					})
				}
				pressable(compactButton(m.PluginsOpenFolder())).Key("plugins-open-folder").OnClick(func() {
					owner.openLocalDir(plugin.PluginsDir(owner.home))
				})
			})
		}, func() {
			ui.Column().Style(s.Padding(12, cardPad), s.Gap(12)).Children(func() {
				for _, off := range officialCatalog {
					offEntry := off
					if inst, ok := installedByID[offEntry.ID]; ok {
						owner.renderInstalledPluginRow(m, zh, pal, inst, &offEntry)
					} else {
						owner.renderAvailableOfficialPluginRow(m, pal, offEntry)
					}
				}
			})
		})

		// 2. 已安装第三方插件
		pluginSection(m.PluginsInstalledTitle(), m.PluginsInstalledNote(), "", s.Palette.TextMuted, nil, func() {
			ui.Column().Style(s.Padding(12, cardPad), s.Gap(12)).Children(func() {
				if len(customInstalled) == 0 {
					mutedText(m.PluginsThirdPartyEmpty())
					return
				}
				for _, p := range customInstalled {
					owner.renderInstalledPluginRow(m, zh, pal, p, nil)
				}
			})
		})

		// 3. 单文件用户脚本（$POSSE_HOME/scripts/）：输出与错误就地内联在区块标题栏，不顶动上方插件。
		scriptStatusColor := pal.sage
		if ph.scriptNoticeErr {
			scriptStatusColor = s.Palette.Danger
		}
		pluginSection(m.PluginsScriptsTitle(), m.PluginsScriptsNote(), ph.scriptNotice, scriptStatusColor, func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				pressable(compactButton(m.PluginsOpenScripts())).Key("plugins-open-scripts").OnClick(func() {
					owner.openLocalDir(plugin.ScriptsDir(owner.home))
				})
				pressable(compactAccentButton(m.PluginsNewScriptBtn())).Key("plugins-new-script").OnClick(func() {
					owner.plugins.scriptDlg = &pluginNewScriptDialog{
						body: "#!/usr/bin/env bash\nset -euo pipefail\necho \"Hello from Posse script\"\n",
					}
					owner.markPluginsDirty()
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
					running := ph.runningScript == script.Name
					btnLbl := m.PluginsRunScript()
					if running {
						btnLbl = m.PluginsRunningScript()
					}
					ui.Row().Key("script:"+sc.Name).Style(s.Gap(8), s.Align(s.Center), s.Padding(4, 0)).Children(func() {
						ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
							bodyText(script.Title, s.FontWeight(s.Weight(fwMedium)), s.MaxLines(1))
							if script.Description != "" {
								mutedText(script.Description, s.MaxLines(2), s.LineHeight(1.4)).Tooltip(script.Description)
							}
						})
						pressable(textButton(btnLbl).Style(s.MinWidth(sz(68)), s.NoShrink(true)).Disabled(ph.runningScript != "")).Key("run-script:" + script.Name).OnClick(func() {
							owner.runUserScript(script)
						})
					})
				}
			})
		})
	})
}

// pluginSection 与 settingsSection 视觉同源，但在标题旁预留单行截断的内联状态位，更新与脚本反馈不增减页面高度。
func pluginSection(title, foot, inlineStatus string, statusColor s.Color, rightAction func(), body func()) {
	ui.Column().Style(s.Gap(6)).Children(func() {
		if title != "" || rightAction != nil || inlineStatus != "" {
			ui.Row().Style(s.Padding(0, 6), s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Row().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(8), s.Align(s.Center)).Children(func() {
					if title != "" {
						bodyText(title, s.FontWeight(s.Weight(fwBold)), s.NoShrink(true))
					}
					if inlineStatus != "" {
						smallText(inlineStatus, statusColor, s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0)).Tooltip(inlineStatus)
					}
				})
				if rightAction != nil {
					rightAction()
				}
			})
		}
		settingsGroupCard().Children(body)
		if foot != "" {
			mutedText(foot, s.LineHeight(1.5), s.Padding(2, 6, 0, 6))
		}
	})
}

func (a *app) renderInstalledPluginRow(m locales.Messages, zh bool, pal palette, p plugin.Installed, offEntry *plugin.OfficialEntry) {
	owner := a.windowOwner()
	ph := &owner.plugins
	id := p.Manifest.ID
	name := p.Manifest.DisplayName(zh)
	desc := p.Manifest.DisplayDescription(zh)
	enabled := p.State.Enabled
	st := ph.statuses[id]
	upd, hasUpd := ph.updates[id]
	canUpdate := hasUpd && offEntry != nil && p.State.Source != "link" && !p.IsSymlink && plugin.CompareVersions(upd.Version, p.Manifest.Version) > 0
	isBusy := ph.busyID == id
	anyBusy := ph.busyID != "" || ph.stoppingID == id
	rowErr := ph.itemErr[id]

	statusLabel, statusColor := m.PluginsStatusIdle(), s.Palette.TextMuted
	switch {
	case p.LoadErr != "":
		statusLabel, statusColor = p.LoadErr, s.Palette.Danger
	case !enabled:
		statusLabel = m.PluginsStatusDisabled()
	case st.Running:
		statusLabel, statusColor = m.PluginsStatusRunning(formatPluginMemory(st.MemoryKB)), pal.sage
	}

	ui.Row().Key("inst:"+id).Style(s.Gap(12), s.Align(s.Center), s.Padding(6, 0)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				bodyText(name, s.FontWeight(s.Weight(fwMedium)), s.MaxLines(1))
				if plugin.IsOfficialID(id) {
					pluginOfficialBadge(m.PluginsOfficialBadge())
				}
				smallText(p.Manifest.Version, pal.faint, s.NoShrink(true))
				if canUpdate {
					pluginUpdateBadge(m.PluginsUpdateAvailable(upd.Version))
				}
			})
			if desc != "" {
				mutedText(desc, s.MaxLines(2), s.LineHeight(1.4)).Tooltip(desc)
			}
			if rowErr != "" {
				owner.renderPluginRowError(m, id, rowErr, func() {
					if canUpdate && offEntry != nil {
						owner.updateOfficialPlugin(*offEntry)
					} else {
						owner.setPluginEnabled(id, !enabled)
					}
				})
			} else {
				smallText(statusLabel, statusColor, s.SingleLine(true), s.Ellipsis("…"))
			}
		})

		// 方案 A：右侧常驻固定 2 槽（定宽主按钮 + ⋯ 更多菜单），避免异步回填运行态/更新态撑宽挤压左侧折行。
		ui.Row().Style(s.Gap(6), s.NoShrink(true), s.Align(s.Center)).Children(func() {
			if canUpdate {
				lbl := m.PluginsUpdate()
				if isBusy {
					lbl = m.PluginsUpdating()
				}
				pressable(accentButton(lbl).Style(s.MinWidth(sz(78))).Disabled(anyBusy)).Key("primary:" + id).OnClick(func() {
					if !anyBusy && offEntry != nil {
						owner.updateOfficialPlugin(*offEntry)
					}
				})
			} else {
				lbl := m.PluginsEnable()
				if enabled {
					lbl = m.PluginsDisable()
				}
				pressable(textButton(lbl).Style(s.MinWidth(sz(78))).Disabled(anyBusy)).Key("primary:" + id).OnClick(func() {
					if !anyBusy {
						owner.setPluginEnabled(id, !enabled)
					}
				})
			}

			more := pressable(iconButton(iconMore, m.PluginsMoreActions()).Key("more:" + id).Tooltip(m.PluginsMoreActions()).Disabled(anyBusy))
			menuButtonKey(more, "plugin-more:"+id, func(pm *popMenu) {
				if canUpdate && offEntry != nil && pm.Item(m.PluginsUpdateTo(upd.Version)).Icon(iconRefresh).Chosen() {
					owner.updateOfficialPlugin(*offEntry)
				}
				if st.Running && pm.Item(m.PluginsStop()).Icon(iconClose).Chosen() {
					owner.stopPluginProcess(id)
				}
				if canUpdate {
					toggleLabel := m.PluginsEnable()
					if enabled {
						toggleLabel = m.PluginsDisable()
					}
					if pm.Item(toggleLabel).Icon(iconCheck).Chosen() {
						owner.setPluginEnabled(id, !enabled)
					}
				}
				if pm.Item(m.PluginsOpenFolder()).Icon(iconFolder).Chosen() {
					owner.openLocalDir(p.Dir)
				}
				pm.Separator()
				if pm.Item(m.PluginsRemove()).Icon(iconTrash).Danger().Chosen() {
					owner.settingsConfirm(
						m.PluginsRemoveConfirmTitle(name),
						m.PluginsRemoveConfirmBody(),
						m.PluginsRemove(),
						func() { owner.removePluginByID(id) },
					)
				}
			})
		})
	})
}

func (a *app) renderAvailableOfficialPluginRow(m locales.Messages, pal palette, offEntry plugin.OfficialEntry) {
	owner := a.windowOwner()
	ph := &owner.plugins
	id := offEntry.ID
	title, desc := officialPluginLabels(m, offEntry)
	isBusy := ph.busyID == id
	rowErr := ph.itemErr[id]

	ui.Row().Key("off:"+id).Style(s.Gap(12), s.Align(s.Center), s.Padding(6, 0)).Children(func() {
		ui.Column().Style(s.Grow(1), s.Shrink(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				bodyText(title, s.FontWeight(s.Weight(fwMedium)), s.MaxLines(1))
				pluginOfficialBadge(m.PluginsOfficialBadge())
			})
			mutedText(desc, s.MaxLines(2), s.LineHeight(1.4)).Tooltip(desc)
			switch {
			case rowErr != "":
				owner.renderPluginRowError(m, id, rowErr, func() {
					owner.installOfficialPlugin(offEntry)
				})
			case isBusy:
				smallText(m.PluginsStatusInstalling(), s.Palette.TextMuted, s.SingleLine(true), s.Ellipsis("…"))
			default:
				smallText(m.PluginsStatusNotInstalled(), pal.faint, s.SingleLine(true))
			}
		})
		lbl := m.PluginsInstall()
		if isBusy {
			lbl = m.PluginsInstalling()
		}
		pressable(accentButton(lbl).Style(s.MinWidth(sz(78)), s.NoShrink(true)).Disabled(ph.busyID != "")).Key("install:" + id).OnClick(func() {
			if ph.busyID == "" {
				owner.installOfficialPlugin(offEntry)
			}
		})
	})
}

func (a *app) renderPluginRowError(m locales.Messages, id, errMsg string, onRetry func()) {
	owner := a.windowOwner()
	ui.Row().Style(s.Gap(8), s.Align(s.Center), s.MinWidth(0)).Children(func() {
		smallText(errMsg, s.Palette.Danger, s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0)).Tooltip(errMsg)
		if onRetry != nil {
			pressable(ui.ButtonBase().Key("retry:"+id).Style(s.Padding(0, 2), s.NoShrink(true)).Label(m.CommonRetry()).OnClick(func() {
				if owner.plugins.busyID == "" {
					onRetry()
				}
			}).Children(func() {
				smallText(m.CommonRetry(), s.Palette.Accent)
			}))
		}
		pressable(ui.ButtonBase().Key("dismiss-err:"+id).Style(s.Padding(0, 2), s.NoShrink(true)).Label(m.CommonClose()).OnClick(func() {
			owner.plugins.clearItemErr(id)
			owner.markPluginsDirty()
		}).Children(func() {
			smallText(m.CommonClose(), s.Palette.TextMuted)
		}))
	})
}

func pluginOfficialBadge(label string) {
	_, p := curPalette()
	ui.Box().Style(s.Padding(2, 6), s.Radius(rSmall), s.Background(p.tint), s.NoShrink(true)).Children(func() {
		smallText(label, s.Palette.Accent, s.FontWeight(s.Weight(fwMedium)))
	})
}

func pluginUpdateBadge(label string) {
	t, p := curPalette()
	ui.Box().Style(s.Padding(2, 6), s.Radius(rSmall), s.Background(soft(t, p.honey)), s.NoShrink(true)).Children(func() {
		smallText(label, p.honey, s.FontWeight(s.Weight(fwMedium)))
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

func pluginDialogFooter(cancelKey string, busy bool, onCancel func(), primary func()) {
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
		owner.sigs.pluginsSig().Get()
		return owner.plugins.addDlg != nil
	}, func() {
		owner.plugins.addDlg = nil
	})
	anchoredDialog(openSig, 0.11, func(panel ui.Element) {
		panel.Key("plugin-add-dialog")
		ui.DynamicOn(func() *pluginAddDialog {
			owner.sigs.pluginsSig().Get()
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

			ui.Watch(owner.sigs.pluginsSig().Get, func(_, _ uint64) {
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
				owner.markPluginsDirty()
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
					owner.runOnMainQuiet(func() {
						owner.installLocalPluginPath(paths[0], isDir)
						owner.markPluginsDirty()
					})
				}()
			}
			submitURL := func() {
				if !dlg.busy && strings.TrimSpace(dlg.url) != "" {
					owner.installPluginURL()
					owner.markPluginsDirty()
				}
			}
			submitTmpl := func() {
				if !dlg.busy && strings.TrimSpace(dlg.tmplID) != "" {
					owner.createPluginTemplate()
					owner.markPluginsDirty()
				}
			}
			ui.Column().Style(s.Width(sz(440)), s.MaxWidth(s.Percent(100)), s.Shrink(1), s.MinHeight(0), s.Gap(12)).Children(func() {
				titleText(m.PluginsAddTitle(), fsTitle)
				// 顶部分段常驻；表单正文区与底栏分离，报错收纳在滚动正文区底部，不顶动底栏按钮。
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
										owner.sigs.pluginsSig().Get()
										return dlg.busy
									}).OnClick(func() {
										pickLocal(m.PluginsAddChooseFolder(), true, nil)
									})
									pressable(textButton(m.PluginsAddChooseArchive())).Key("plugin-add-arc").Disabled(func() bool {
										owner.sigs.pluginsSig().Get()
										return dlg.busy
									}).OnClick(func() {
										title := m.PluginsAddChooseArchive()
										pickLocal(title, false, []mygo.FileFilter{{Name: title, Extensions: []string{"zip", "gz", "tgz"}}})
									})
								})

							case 1:
								urlIn := fieldBox(urlSig, &dlg.url, m.PluginsAddURLPlaceholder(), 0, 0, false, nil)
								urlIn.Key("plugin-add-url").AutoFocus()
								urlIn.OnChange(func() {
									dlg.url = urlSig.Peek()
									bumpForm()
								})
								urlIn.OnSubmit(submitURL)

							case 2:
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
						ui.Dynamic(func() {
							owner.sigs.pluginsSig().Get()
							formRev.Get()
							if dlg.err != "" {
								smallText(dlg.err, s.Palette.Danger)
							}
						})
					})
				})

				ui.Dynamic(func() {
					owner.sigs.pluginsSig().Get()
					formRev.Get()
					tab := tabSig.Get()
					switch tab {
					case 1:
						pluginDialogFooter("plugin-add-cancel", dlg.busy, closeAdd, func() {
							label := m.PluginsInstall()
							if dlg.busy {
								label = m.PluginsInstalling()
							}
							canSubmit := !dlg.busy && strings.TrimSpace(dlg.url) != ""
							pressable(accentButton(label).Style(s.MinWidth(sz(78)))).Key("plugin-add-submit-url").Disabled(!canSubmit).OnClick(submitURL)
						})
					case 2:
						pluginDialogFooter("plugin-add-cancel", dlg.busy, closeAdd, func() {
							canSubmit := !dlg.busy && strings.TrimSpace(dlg.tmplID) != ""
							pressable(accentButton(m.PluginsAddCreate()).Style(s.MinWidth(sz(78)))).Key("plugin-add-submit-tmpl").Disabled(!canSubmit).OnClick(submitTmpl)
						})
					default:
						pluginDialogFooter("plugin-add-cancel", dlg.busy, closeAdd, nil)
					}
				})
			})
		})
	})
}

func (a *app) drawPluginNewScriptDialog() {
	owner := a.windowOwner()
	openSig := owner.dialogOpenCondSig(func() bool {
		owner.sigs.pluginsSig().Get()
		return owner.plugins.scriptDlg != nil
	}, func() {
		owner.plugins.scriptDlg = nil
	})
	anchoredDialog(openSig, 0.11, func(panel ui.Element) {
		panel.Key("plugin-new-script-dialog")
		ui.DynamicOn(func() *pluginNewScriptDialog {
			owner.sigs.pluginsSig().Get()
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

			ui.Watch(owner.sigs.pluginsSig().Get, func(_, _ uint64) {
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
						ui.Dynamic(func() {
							owner.sigs.pluginsSig().Get()
							formRev.Get()
							if dlg.err != "" {
								smallText(dlg.err, s.Palette.Danger)
							}
						})
					})
				})
				ui.Dynamic(func() {
					owner.sigs.pluginsSig().Get()
					formRev.Get()
					pluginDialogFooter("plugin-script-cancel", dlg.busy, func() {
						owner.plugins.scriptDlg = nil
						openSig.Set(false)
						owner.markPluginsDirty()
					}, func() {
						canSubmit := !dlg.busy && strings.TrimSpace(dlg.name) != ""
						pressable(accentButton(m.PluginsAddCreate()).Style(s.MinWidth(sz(78)))).Key("plugin-script-create").Disabled(!canSubmit).OnClick(func() {
							if canSubmit {
								owner.submitNewUserScript()
								owner.markPluginsDirty()
							}
						})
					})
				})
			})
		})
	})
}
