package app

import (
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/remote"
	"posse/locales"
)

func clampPercent(v float64) int {
	return max(0, min(100, int(math.Round(v*100))))
}

func (a *app) connectStageText(m locales.Messages) string {
	if s := a.windowOwner().sshAuth; s != nil && s.current() != nil {
		return m.HostStageAuth()
	}
	switch a.connectStage {
	case remote.StageAuth:
		return m.HostStageAuth()
	case remote.StageProbe:
		return m.HostStageProbe()
	case remote.StagePackage:
		return m.HostStagePackage()
	case remote.StageUpload:
		return m.HostStageUpload(clampPercent(a.connectPct))
	case remote.StageStart:
		return m.HostStageStart()
	case remote.StageUpgrade:
		return m.HostStageUpgrade()
	case remote.StageActivate:
		return m.HostStageActivate()
	case remote.StageHandshake:
		return m.HostStageHandshake()
	default:
		return m.HostConnecting()
	}
}

func (a *app) upgradeStageText(m locales.Messages) string {
	switch a.upgradeStage {
	case remote.StagePackage:
		return m.HostStagePackage()
	case remote.StageUpload:
		return m.HostStageUpload(clampPercent(a.upgradePct))
	case remote.StageUpgrade:
		return m.HostStageUpgrade()
	case remote.StageActivate:
		return m.HostStageActivate()
	case remote.StageHandshake:
		return m.HostStageReattach()
	default:
		return m.HostUpgrading()
	}
}

func hostChipRow(p palette) ui.Element {
	return ui.Row().Key("host-chip").Style(
		style.Height(sz(24)),
		style.Padding(0, chipPad),
		style.Gap(6),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Shrink(1),
		style.MinWidth(fsBody+2*chipPad),
		style.Background(style.Transparent),
		style.Hover(style.Background(p.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton)
}

func hostSpinnerIcon(c *ui.Context, col style.Color, label string) {
	if reduceMotion(c) {
		styledIcon(iconHexOutline, fsSmall, col)
	} else {
		hexSpinner(fsSmall, col, label)
	}
}

func hostChipLabel(text string, tnum bool) {
	attrs := []style.Attr{style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(hostChipNameMax()), style.Shrink(1), style.MinWidth(0)}
	if tnum {
		attrs = append(attrs, style.FontFeatures("tnum"))
	}
	mutedText(text, attrs...)
}

// hostChip 画在状态栏内存按钮左边、a.loaded 判断之外，仅在需要引导或处理异常状态时出现：
// 1. 尚无任何远程主机且在本机：轻量的「添加 SSH」入口；
// 2. 远端连接/部署中：转圈 + 阶段文字，点击可取消；
// 3. 远端查看中：眼睛图标 + 查看状态，点击可接管；
// 4. 远端已断开：断线图标 + 已断开，点击可重连；
// 5. 已有主机且在本机，或远端已正常控制：隐藏不占位（归属由导航栏选中磁贴和侧栏主机行表达）。
func (a *app) hostChip() {
	if a.views == nil {
		return
	}
	c := ui.Current()
	_, p := curPalette()
	m := L()
	owner := a.windowOwner()

	var s hostSnapshot
	if a.host != nil {
		s = a.host.snapshot()
	}

	if !a.remoteHost() {
		// 本机处于只读查看态（例如被其他端持有控制）时照常显示查看芯片，不因已配远程主机而藏起异常状态。
		if !s.Connected || s.Controlled {
			if len(owner.hostMenu.hosts) > 0 {
				return
			}
			b := hostChipRow(p).Label(m.HostAddItem()).Tooltip(a.withKey(m.HostAddItem(), "switchHost"))
			b.Children(func() {
				styledIcon(iconHost, fsBody, style.Palette.TextMuted)
				mutedText(m.HostAddShort(), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
			})
			b.OnClick(func() {
				a.openHostDialog(remote.Host{})
				a.markDirty()
			})
			return
		}
	}

	if !a.connecting && !a.upgrading.Load() && s.Connected && s.Controlled {
		return
	}

	b := hostChipRow(p)
	switch {
	case a.upgrading.Load():
		stage := a.upgradeStageText(m)
		b.Label(stage).Tooltip(stage).Children(func() {
			hostSpinnerIcon(c, p.honey, stage)
			hostChipLabel(stage, true)
		})
		b.OnClick(func() {
			if h, ok := a.findSavedHost(a.viewID); ok {
				a.openHostDetails(h)
				a.markDirty()
			}
		})
	case a.connecting:
		stage := a.connectStageText(m)
		b.Label(stage).Tooltip(a.withKey(stage, "switchHost")).Children(func() {
			hostSpinnerIcon(c, style.Palette.TextMuted, stage)
			hostChipLabel(stage, true)
		})
		menuButton(b, func(menu *popMenu) {
			if menu.Item(m.HostCancelConnect()).Chosen() {
				owner.hosts.disconnect(a.viewID)
				a.markDirty()
			}
		})
	case !s.Connected:
		iconColor := p.faint
		if a.err != "" {
			iconColor = style.Palette.Danger
		}
		label := m.HostDisconnected()
		b.Label(label).Tooltip(a.withKey(label, "switchHost")).Children(func() {
			styledIcon(iconHost, fsBody, iconColor)
			hostChipLabel(label, false)
		})
		b.OnClick(func() {
			if h, ok := a.findSavedHost(a.viewID); ok {
				a.selectRemoteHost(h)
				a.markDirty()
			}
		})
	default:
		label := m.HostViewing()
		if s.Desktop.Owner != "" && s.Desktop.Owner != a.host.controllerID {
			label = m.HostViewingOwner(s.Desktop.Label)
		}
		b.Label(label).Tooltip(a.withKey(label, "switchHost")).Children(func() {
			styledIcon(iconEye, fsSmall, style.Palette.TextMuted)
			hostChipLabel(label, false)
		})
		b.OnClick(func() {
			a.takeHost(m, s)
			a.markDirty()
		})
	}
}

// hostHeaderBadge 画在工作区、聊天、任务、历史模块侧栏标题（如「项目」）右侧，
// 仅远端主机显示，与标题垂直居中对齐；点击展开当前主机的操作菜单（不重复列主机切换列表）。
func (a *app) hostHeaderBadge() {
	if !a.remoteHost() {
		return
	}
	_, p := curPalette()
	m := L()
	name := a.hostName(m)
	saved, ok := a.findSavedHost(a.viewID)
	if !ok {
		saved = remote.Host{ID: a.viewID, Name: name}
	}
	chip := ui.Row().Key("host-context-badge").Style(
		style.Height(sz(22)),
		style.Padding(0, 6),
		style.Gap(4),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Shrink(1),
		style.MinWidth(0),
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
		style.Background(p.fill),
		style.Hover(style.Background(p.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(name)
	chip.Children(func() {
		a.hostMiniGlyph(saved)
		smallText(name, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
	})
	var build func(*popMenu)
	menuButton(chip, func(menu *popMenu) {
		if build == nil {
			build = a.hostActionsBuild(m, saved, true)
		}
		build(menu)
	})
}

// remoteOffline 表示远端主机当前处于连接中或已断开状态（无可用实时连接）。
func (a *app) remoteOffline() bool {
	if !a.remoteHost() {
		return false
	}
	if a.connecting {
		return true
	}
	return a.host != nil && !a.host.snapshot().Connected
}

// hasActiveDocTab 判断当前工作区是否存在已打开且正在显示的内存文档标签，
// 远端断开时仍允许查看与复制已保留的未保存草稿。
func (a *app) hasActiveDocTab(w *workspace) bool {
	if w == nil || !a.loaded {
		return false
	}
	for _, col := range a.cols {
		if isDocKey(col.active) && a.docByKey(w, col.active) != nil {
			return true
		}
	}
	if len(a.cols) == 0 {
		if key := a.activeTerm[w.ID]; isDocKey(key) && a.docByKey(w, key) != nil {
			return true
		}
	}
	return false
}

// remoteLandingCard 在远端主机连接中、失败或已断开且当前未浏览内存文档标签时占据主区域中央，
// 避免退回空工作区启动页或整块白屏，并直接提供重新连接入口。
func (a *app) remoteLandingCard(w *workspace) bool {
	if !a.remoteHost() {
		return false
	}
	var s hostSnapshot
	if a.host != nil {
		s = a.host.snapshot()
	}
	offline := a.connecting || (!a.loaded && !s.Connected) || (a.host != nil && !s.Connected)
	if !offline || a.hasActiveDocTab(w) {
		return false
	}
	c := ui.Current()
	minWidth := func() float32 {
		a.sigs.layoutSig().Get()
		width := c.Size().Get().Width
		available := width - navigationWidth() - 2*hostLandingPad - a.sidebarSlotWidth()
		return min(hostStatusCardMinWidth(), max(0, available))
	}
	ui.Column().Key("remote-landing").Style(style.Grow(1)).Children(func() {
		a.band(func() {})
		ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Padding(hostLandingPad)).Children(func() {
			a.remoteStatusCard(minWidth)
		})
	})
	return true
}

func (a *app) remoteStatusCard(minWidth func() float32) {
	c := ui.Current()
	_, p := curPalette()
	m := L()
	name := a.hostName(m)
	renderProgress := func(title, stage, cancelLabel string, onCancel func()) {
		posseLoader(tileLarge(), style.Palette.Accent, reduceMotion(c))
		titleText(title, fsTitle)
		bodyText(stage, style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
		if onCancel != nil {
			ui.Row().Style(style.Gap(8), style.Padding(8, 0, 0, 0)).Children(func() {
				confirmButton(pressable(textButton(cancelLabel))).OnClick(onCancel)
			})
		}
	}
	cardStyle := []style.Attr{style.MaxWidth(hostDialogWidth()), style.Padding(24), style.Gap(12), style.Radius(rCard), style.Background(p.card), style.Align(style.Center)}
	if minWidth != nil {
		cardStyle = append(cardStyle, style.MinWidth(minWidth))
	}
	card := elevCard(ui.Column().Style(cardStyle...))
	card.Children(func() {
		if a.upgrading.Load() {
			var onCancel func()
			if a.upgradeCancel != nil {
				onCancel = func() {
					if k := a.windowOwner().hosts; k != nil {
						k.cancelHostUpgrade(a.viewID)
					}
					a.markDirty()
				}
			}
			renderProgress(m.HostUpgradingTitle(name), a.upgradeStageText(m), m.HostUpgradeCancelBtn(), onCancel)
			return
		}
		if a.connecting {
			renderProgress(m.HostConnectingTitle(name), a.connectStageText(m), m.CommonCancel(), func() {
				a.windowOwner().hosts.disconnect(a.viewID)
				a.markDirty()
			})
			return
		}
		iconColor, title, body, primary := style.Palette.TextMuted, m.HostDisconnectedTitle(name), m.HostDisconnectedBody(), m.HostReconnect()
		if a.err != "" {
			iconColor, title, body, primary = style.Palette.Danger, m.HostFailedTitle(name), a.err, m.CommonRetry()
		}
		ui.Icon(iconHost).Style(style.FontSize(tileLarge()), style.TextColor(iconColor))
		titleText(title, fsTitle)
		if body != "" {
			bodyText(body, style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5), style.TextAlign(style.Center))
		}
		ui.Row().Style(style.Gap(8), style.Padding(8, 0, 0, 0)).Children(func() {
			confirmButton(pressable(textButton(m.HostBackLocal()))).OnClick(func() {
				a.selectLocalHost()
				a.markDirty()
			})
			if h, ok := a.findSavedHost(a.viewID); ok {
				confirmButton(pressable(textButton(m.HostEditItem()))).OnClick(func() {
					a.openHostDialog(h)
					a.markDirty()
				})
				confirmButton(pressable(accentButton(primary))).OnClick(func() {
					a.selectRemoteHost(h)
					a.markDirty()
				})
			}
		})
	})
}
