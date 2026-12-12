package app

import (
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/remote"
	"posse/locales"
)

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
		pct := int(math.Round(a.connectPct * 100))
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		return m.HostStageUpload(pct)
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
		pct := int(math.Round(a.upgradePct * 100))
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		return m.HostStageUpload(pct)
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

// hostChip 画在状态栏内存按钮左边、a.loaded 判断之外，仅在需要引导或处理异常状态时出现：
// 1. 尚无任何远程主机且在本机：轻量的「添加 SSH」入口；
// 2. 远端连接/部署中：转圈 + 阶段文字，点击可取消；
// 3. 远端查看中：眼睛图标 + 查看状态，点击可接管；
// 4. 远端已断开：断线图标 + 已断开，点击可重连；
// 5. 已有主机且在本机，或远端已正常控制：隐藏不占位（归属由导航栏选中磁贴和侧栏主机行表达）。
func (a *app) hostChip() {
	c := ui.Current()
	if a.views == nil {
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L()
	owner := a.windowOwner()

	var s hostSnapshot
	if a.host != nil {
		s = a.host.snapshot()
	}

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if !a.remoteHost() {
		// 本机处于只读查看态（例如被其他端持有控制）时照常显示查看芯片，不因已配远程主机而藏起异常状态。
		if !s.Connected || s.Controlled {
			if len(owner.hostMenu.hosts) > 0 {
				return
			}
			b := ui.Row().Key("host-chip").Style(style.Height(sz(24)), style.Padding(0, chipPad), style.Gap(6), style.Radius(rRow), style.Align(style.Center), style.Shrink(1), style.MinWidth(fsBody+2*chipPad)).Role(ui.RoleButton).Label(m.HostAddItem()).Tooltip(a.withKey(m.HostAddItem(), "switchHost"))
			bg := style.Transparent
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if b.Hovered() {
				bg = p.wash
			}
			// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
			// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
			b.Background(b.AnimateColor("bg", bg, hover)).Children(func() {
				ui.Icon(iconHost).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				ui.Text(m.HostAddShort()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
			})
			b.OnClick(func() {
				a.openHostDialog(remote.Host{})
			})
			return
		}
	}

	if !a.connecting && !a.upgrading.Load() && s.Connected && s.Controlled {
		return
	}

	b := ui.Row().Key("host-chip").Style(style.Height(sz(24)), style.Padding(0, chipPad), style.Gap(6), style.Radius(rRow), style.Align(style.Center), style.Shrink(1), style.MinWidth(fsBody+2*chipPad)).Role(ui.RoleButton)
	bg := style.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if b.Hovered() {
		bg = p.wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	b.Background(b.AnimateColor("bg", bg, hover))

	// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	switch {
	case a.upgrading.Load():
		stage := a.upgradeStageText(m)
		b.Label(stage).Tooltip(stage).Children(func() {
			if c.Preferences().ReduceMotion {
				// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Icon(iconHexOutline).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.NoShrink(true))
			} else {
				hexSpinner(fsSmall, p.honey, stage)
			}
			ui.Text(stage).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(hostChipNameMax()), style.Shrink(1), style.MinWidth(0))
		})
		b.OnClick(func() {
			if h, ok := a.findSavedHost(a.viewID); ok {
				a.openHostDetails(h)
			}
		})
	case a.connecting:
		stage := a.connectStageText(m)
		b.Label(stage).Tooltip(a.withKey(stage, "switchHost")).Children(func() {
			if c.Preferences().ReduceMotion {
				ui.Icon(iconHexOutline).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			} else {
				hexSpinner(fsSmall, style.Palette.TextMuted, stage)
			}
			ui.Text(stage).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(hostChipNameMax()), style.Shrink(1), style.MinWidth(0))
		})
		menuButton(b, func(menu *popMenu) {
			if menu.Item(m.HostCancelConnect()).Chosen() {
				owner.hosts.disconnect(a.viewID)
			}
		})
	case !s.Connected:
		iconColor := p.faint
		if a.err != "" {
			iconColor = style.Palette.Danger
		}
		label := m.HostDisconnected()
		b.Label(label).Tooltip(a.withKey(label, "switchHost")).Children(func() {
			// TODO(mygo 1.0): .TextColor(iconColor) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Icon(iconHost).Style(style.FontSize(fsBody), style.TextColor(iconColor), style.NoShrink(true))
			ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(hostChipNameMax()), style.Shrink(1), style.MinWidth(0))
		})
		b.OnClick(func() {
			if h, ok := a.findSavedHost(a.viewID); ok {
				a.selectRemoteHost(h)
			}
		})
	default:
		label := m.HostViewing()
		if s.Desktop.Owner != "" && s.Desktop.Owner != a.host.controllerID {
			label = m.HostViewingOwner(s.Desktop.Label)
		}
		b.Label(label).Tooltip(a.withKey(label, "switchHost")).Children(func() {
			ui.Icon(iconEye).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(hostChipNameMax()), style.Shrink(1), style.MinWidth(0))
		})
		b.OnClick(func() {
			a.takeHost(m, s)
		})
	}
}

// hostHeaderBadge 画在工作区、聊天、任务、历史模块侧栏标题（如「项目」）右侧，
// 仅远端主机显示，与标题垂直居中对齐；点击展开当前主机的操作菜单（不重复列主机切换列表）。
func (a *app) hostHeaderBadge() {
	c := ui.Current()
	if !a.remoteHost() {
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L()
	name := a.hostName(m)
	saved, ok := a.findSavedHost(a.viewID)
	if !ok {
		saved = remote.Host{ID: a.viewID, Name: name}
	}
	// TODO(mygo 1.0): .BorderColor(p.line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	chip := ui.Row().Key("host-context-badge").Style(style.Height(sz(22)), style.Padding(0, 6), style.Gap(4), style.Radius(rRow), style.Align(style.Center), style.Shrink(1), style.MinWidth(0), style.BorderWidth(hairline), style.BorderColor(p.line)).Role(ui.RoleButton).Label(name)

	bg := p.fill
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if chip.Hovered() {
		bg = p.wash
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	chip.Background(chip.AnimateColor("bg", bg, hover)).Children(func() {
		a.hostMiniGlyph(saved)
		ui.Text(name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Text), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
	})
	var build func(*popMenu)
	menuButton(chip, func(menu *popMenu) {
		if build == nil {
			build = a.hostActionsBuild(m, saved, true)
		}
		// TODO(mygo 1.0): build reads ui.Current() itself in 1.0, where this call gave it a context taken elsewhere: call it while that window's view, handlers or effects run, or keep the context in a parameter of another type
		build()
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
	c := ui.Current()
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
	// TODO(mygo 1.0): c.Size() returns a ui.Reader[ui.Size] (.Get().Width, .Get().Height) in 1.0: read it with Get in a binding to follow it
	width, _ := c.Size()
	available := width - navigationWidth() - 2*hostLandingPad - a.sidebarSlotW
	minWidth := min(hostStatusCardMinWidth(), max(0, available))
	ui.Column().Key("remote-landing").Style(style.Grow(1)).Children(func() {
		a.band(func() {})
		ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Padding(hostLandingPad)).Children(func() {
			a.remoteStatusCard(minWidth)
		})
	})
	return true
}

func (a *app) remoteStatusCard(minWidth float32) {
	c := ui.Current()
	t, p, m := c.Theme(), colors(c.Theme()), L()
	name := a.hostName(m)
	// TODO(mygo 1.0): .Background(p.card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	card := ui.Column().Style(style.MinWidth(minWidth), style.MaxWidth(hostDialogWidth()), style.Padding(24), style.Gap(12), style.Radius(rCard), style.Background(p.card), style.Align(style.Center))
	elevCard(card)
	card.Children(func() {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if a.upgrading.Load() {
			posseLoader(tileLarge(), style.Palette.Accent, c.Preferences().ReduceMotion)
			titleText(m.HostUpgradingTitle(name), fsTitle)
			ui.Text(a.upgradeStageText(m)).Style(style.FontSize(fsBody), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			if a.upgradeCancel != nil {
				ui.Row().Style(style.Gap(8), style.Padding(8, 0, 0, 0)).Children(func() {
					confirmButton(pressable(textButton(m.HostUpgradeCancelBtn()))).OnClick(func() {
						if k := a.windowOwner().hosts; k != nil {
							k.cancelHostUpgrade(a.viewID)
						}
					})
				})
			}
			return
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if a.connecting {
			posseLoader(tileLarge(), style.Palette.Accent, c.Preferences().ReduceMotion)
			titleText(m.HostConnectingTitle(name), fsTitle)
			ui.Text(a.connectStageText(m)).Style(style.FontSize(fsBody), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			ui.Row().Style(style.Gap(8), style.Padding(8, 0, 0, 0)).Children(func() {
				confirmButton(pressable(textButton(m.CommonCancel()))).OnClick(func() {
					a.windowOwner().hosts.disconnect(a.viewID)
				})
			})
			return
		}
		failed := a.err != ""
		iconColor := style.Palette.TextMuted
		title := m.HostDisconnectedTitle(name)
		body := m.HostDisconnectedBody()
		primary := m.HostReconnect()
		if failed {
			iconColor = style.Palette.Danger
			title = m.HostFailedTitle(name)
			body = a.err
			primary = m.CommonRetry()
		}
		ui.Icon(iconHost).Style(style.FontSize(tileLarge()), style.TextColor(iconColor))
		titleText(title, fsTitle)
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if body != "" {
			ui.Text(body).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5), style.TextAlign(style.Center))
		}
		ui.Row().Style(style.Gap(8), style.Padding(8, 0, 0, 0)).Children(func() {
			confirmButton(pressable(textButton(m.HostBackLocal()))).OnClick(func() {
				a.selectLocalHost()
			})
			if h, ok := a.findSavedHost(a.viewID); ok {
				confirmButton(pressable(textButton(m.HostEditItem()))).OnClick(func() {
					a.openHostDialog(h)
				})
				confirmButton(pressable(accentButton(primary))).OnClick(func() {
					a.selectRemoteHost(h)
				})
			}
		})
	})
}
