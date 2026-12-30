package app

import (
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/remote"
	"posse/locales"
)

const workspacesBoardID = "workspaces"

type navigationDrag struct{ id string }
type hostDrag struct{ id string }

type tileState int

const (
	tileNormal tileState = iota
	tileCurrentHost
	tileSelected
)

func isSecondaryTile(id string) bool {
	return id == rolesBoardID || id == skillsBoardID
}

func (a *app) navigationOrder() []string {
	migrateNavigation(&a.state)
	order := []string{workspacesBoardID}
	for _, secondary := range []bool{false, true} {
		for _, id := range append(slices.Clone(a.state.NavigationOrder), globalTiles...) {
			if !slices.Contains(globalTiles, id) || slices.Contains(order, id) {
				continue
			}
			if isSecondaryTile(id) == secondary {
				order = append(order, id)
			}
		}
	}
	return order
}

func (a *app) workspaceModule() bool { return !isBoard(a.selected) }
func (a *app) hasContextSidebar() bool {
	switch a.selected {
	case taskBoardID, historyBoardID, skillsBoardID:
		return true
	}
	return !isBoard(a.selected)
}

func localModule(id string) bool {
	return id == rolesBoardID || id == skillsBoardID
}

func (a *app) moduleOwner(id string) *app {
	if a.views == nil {
		return a
	}
	if localModule(id) {
		return a.views.local
	}
	return a.views.target
}

func (a *app) showModule(id string) *app {
	return a.showModuleReady(id, nil)
}

func (a *app) showModuleReady(id string, onReady func(*app)) *app {
	owner := a.moduleOwner(id)
	if owner.views != nil {
		if owner == owner.views.local && owner.host != nil {
			owner.host.prepareLocalReturn()
		}
		if owner != owner.views.local && owner.views.suspendedRemote != nil && owner.views.suspendedRemote.id == owner.viewID && owner.views.local.hosts != nil {
			saved := owner.views.suspendedRemote.host
			owner.views.suspendedRemote = nil
			if !owner.connecting && (owner.host == nil || !owner.host.snapshot().Connected) {
				if h, ok := owner.findSavedHost(owner.viewID); ok && h.SameConnection(saved) {
					owner.views.local.hosts.connectRemoteReady(h, true, onReady)
					return owner
				}
			}
		}
		owner.views.show(owner.viewID)
	}
	if onReady != nil {
		onReady(owner)
	}
	return owner
}

func (a *app) openBoard(id string) {
	owner := a.showModule(id)
	if id == taskBoardID {
		owner.showScheduleHome()
	}
	owner.selected, owner.revealSel = id, true
}

func (a *app) moduleLabel(id, label string) string {
	if a.views != nil && a.views.target != a.views.local && localModule(id) {
		return L().NavigationLocal(label)
	}
	return label
}

func (a *app) openWorkspaces() {
	a = a.showModule(workspacesBoardID)
	id := a.state.LastWorkspace
	if a.workspace(id) == nil {
		id = ""
		for _, w := range a.workspaces {
			if !a.isChat(w.ID) {
				id = w.ID
				break
			}
		}
		if id == "" && len(a.workspaces) > 0 {
			id = a.workspaces[0].ID
		}
	}
	a.selected, a.revealSel = id, true
}

func (a *app) navigation() {
	_, p := curPalette()
	local, target := a.windowOwner(), a.moduleOwner(workspacesBoardID)
	sideBg, _, _ := chromeColors(local.state.ThemeMaterial)
	// 顶栏的底线和右边的分隔线都避开红绿灯：底线接上侧栏和主区域顶栏的线，竖线从顶栏下面开始
	ui.Column().Key("global-navigation").Style(style.Width(navigationWidth()), style.NoShrink(true), style.Background(sideBg)).Children(func() {
		ui.Box().Style(style.Height(titleHeight()), style.NoShrink(true), style.BorderColor(p.line), style.BorderWidth(0, 0, hairline, 0)).DragWindow()
		ui.Column().Style(style.Grow(1), style.MinHeight(0), style.Padding(8, 4), style.Gap(8), style.Align(style.Center), style.BorderColor(p.line), style.BorderWidth(0, hairline, 0, 0)).Children(func() {
			a.navigationItems(local, target)
		})
	})
}

func (a *app) navigationItems(local, target *app) {
	m := L()
	hosts := a.orderedHosts()
	monograms := hostMonograms(hosts)
	activeID := localHostID
	targetID := localHostID
	if a.views != nil {
		if act := a.views.active.Load(); act != nil {
			activeID = act.viewID
		}
		if a.views.target != nil {
			targetID = a.views.target.viewID
		}
	}
	onWorkspaces := a.workspaceModule()
	order := a.navigationOrder()
	// 窄图标栏总宽仅 41px，隐藏覆盖式滚动条避免压住磁贴与右上角角标，仍支持滚轮与触控板滚动。
	ui.ScrollView().TrackScroll(a.scrollSlot("nav", "nav")).Scrollbars(false).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Align(style.Center)).Children(func() {
			secondary := false
			for _, id := range order {
				id := id
				if !secondary && isSecondaryTile(id) {
					secondary = true
					hline().Style(style.AlignSelf(style.Stretch), style.Margin(8, 0))
				}
				if id == workspacesBoardID {
					ui.Box().Style(style.Padding(0, 0, 4, 0), style.NoShrink(true)).Children(func() {
						st := tileNormal
						if targetID == localHostID {
							if onWorkspaces && activeID == localHostID {
								st = tileSelected
							} else {
								st = tileCurrentHost
							}
						}
						var badge func()
						if activeID == localHostID {
							badge = local.workspacesBadge()
						}
						item := navigationTile(id, iconHost, "", m.SidebarWorkspaces(), st, badge)
						item.OnClick(func() {
							a.selectLocalHost()
							local.openWorkspaces()
							a.markDirty()
						})
						var localBuild func(*popMenu)
						contextMenu(item, func(menu *popMenu) {
							if localBuild == nil {
								localBuild = a.hostActionsBuild(m, remote.Host{ID: localHostID, Name: m.HostLocal()}, activeID == localHostID)
							}
							localBuild(menu)
						})
						hasTargetTile := false
						for _, h := range hosts {
							if h.ID == targetID {
								hasTargetTile = true
								break
							}
						}
						if targetID == localHostID || !hasTargetTile {
							a.consumeHostSwitchMenu(item, m)
						}
					})
					// 远端 SSH 主机紧跟在本机电脑图标下方平级排开，有远端时画一条分隔线
					if len(hosts) > 0 {
						for _, h := range hosts {
							a.remoteHostTile(m, h, monograms[h.ID], hosts, activeID, targetID, onWorkspaces)
						}
						hline().Style(style.AlignSelf(style.Stretch), style.Margin(8, 0))
					}
					continue
				}
				sec := secondary
				var item ui.Element
				// 用带上下内边距的外层槽位承接 DragOver/Drop，视觉间距保持 8px 同时消除磁贴间缝隙脱靶
				slot := ui.Box().Key("navigation-slot-"+id).Style(style.Padding(4, 0), style.NoShrink(true)).Children(func() {
					switch id {
					case taskBoardID:
						item = target.scheduleSidebarItem()
					case historyBoardID:
						item = target.historySidebarItem()
					case rolesBoardID:
						item = local.rolesSidebarItem()
					case skillsBoardID:
						item = local.skillsSidebarItem()
					}
				})
				item.Drag(navigationDrag{id})
				dragging := ui.NewSignal(false)
				item.OnDragging(func(on bool) { dragging.Set(on) })
				item.Style(style.Opacity(func() float32 {
					if dragging.Get() {
						return 0.4
					}
					return 1
				}))
				sameGroup := func(dragID string) bool {
					return isSecondaryTile(dragID) == sec
				}
				dropDir := ui.NewSignal(0) // -1 before, 1 after, 0 none
				slot.OnDragOver(func(d navigationDrag, over bool) {
					if over && d.id != id && sameGroup(d.id) {
						if slices.Index(order, d.id) < slices.Index(order, id) {
							dropDir.Set(1)
						} else {
							dropDir.Set(-1)
						}
					} else {
						dropDir.Set(0)
					}
					slot.Repaint()
				})
				navDropMarkLive(slot, dropDir)
				slot.OnDrop(func(d navigationDrag, _ ui.Point) {
					dropDir.Set(0)
					if d.id != id && sameGroup(d.id) {
						a.state.NavigationOrder = moveID(order[1:], d.id, id)
						a.saveState()
						a.markDirty()
					}
				})
			}
		})
	})
	menuButton(navigationButton("navigation-new", iconPlus, m.CommonNew(), false, nil), func(menu *popMenu) { a.newMenu(menu) })
	if a.staleApp && a.staleHidden {
		a.staleDot()
	}
	navigationButton(settingsBoardID, iconSettings, a.withKey(a.moduleLabel(settingsBoardID, m.SettingsTitle()), "settings"), a.windowOwner().settingsOpen(), nil).OnClick(func() {
		a.toggleSettings()
		a.markDirty()
	})
}

func (a *app) remoteHostTile(m locales.Messages, h remote.Host, monogram string, ordered []remote.Host, activeID, targetID string, onWorkspaces bool) {
	c := ui.Current()
	st := tileNormal
	if targetID == h.ID {
		if onWorkspaces && activeID == h.ID {
			st = tileSelected
		} else {
			st = tileCurrentHost
		}
	}
	var badge func()
	if activeID == h.ID && a.views != nil {
		if v := a.views.all[h.ID]; v != nil {
			badge = v.remoteHostBadge()
		}
	}
	connState := a.remoteHostConnState(h.ID)
	p := colors(currentTheme(c))
	var tile ui.Element
	slot := ui.Box().Key("navigation-host-slot-"+h.ID).Style(style.Padding(4, 0), style.NoShrink(true)).Children(func() {
		attrs := []style.Attr{
			style.Width(navigationBox()),
			style.Height(navigationBox()),
			style.NoShrink(true),
			style.Radius(rControl),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.BorderWidth(hairline),
			hoverColorTransition,
		}
		fg := style.Palette.TextMuted
		switch st {
		case tileSelected:
			fg = style.Palette.Accent
			attrs = append(attrs, style.Background(p.tint), style.BorderColor(style.Palette.Accent))
		case tileCurrentHost:
			fg = style.Palette.Accent
			attrs = append(attrs, style.Background(p.fill), style.BorderColor(style.Palette.Accent), style.Hover(style.Background(p.wash)))
		default:
			attrs = append(attrs, style.Background(p.fill), style.BorderColor(p.line), style.Hover(style.Background(p.wash)))
		}
		tile = ui.Box().Key("navigation-host-" + h.ID).Style(attrs...).Label(h.Name).Role(ui.RoleButton).Focusable()
		tile.Children(func() {
			a.hostTileGlyph(h, monogram, fg)
			if badge != nil {
				ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Right(0), style.Align(style.Center)).Children(badge)
			}
			a.remoteHostStatusDot(connState)
		})
		tile.OnClick(func() {
			a.openHost(h)
			a.markDirty()
		})
		var tileBuild func(*popMenu)
		contextMenuKey(tile, "nav-host:"+h.ID, func(menu *popMenu) {
			if tileBuild == nil {
				tileBuild = a.hostActionsBuild(m, h, activeID == h.ID)
			}
			tileBuild(menu)
		})
		if targetID == h.ID {
			a.consumeHostSwitchMenu(tile, m)
		}
	})
	tile.Drag(hostDrag{h.ID})
	dragging := ui.NewSignal(false)
	tile.OnDragging(func(on bool) { dragging.Set(on) })
	tile.Style(style.Opacity(func() float32 {
		if dragging.Get() {
			return 0.4
		}
		return 1
	}))
	hostIndex := func(id string) int {
		return slices.IndexFunc(ordered, func(item remote.Host) bool { return item.ID == id })
	}
	dropDir := ui.NewSignal(0)
	slot.OnDragOver(func(d hostDrag, over bool) {
		if over && d.id != h.ID {
			if hostIndex(d.id) < hostIndex(h.ID) {
				dropDir.Set(1)
			} else {
				dropDir.Set(-1)
			}
		} else {
			dropDir.Set(0)
		}
		slot.Repaint()
	})
	navDropMarkLive(slot, dropDir)
	slot.OnDrop(func(d hostDrag, _ ui.Point) {
		dropDir.Set(0)
		if d.id != h.ID {
			owner := a.windowOwner()
			ids := make([]string, len(ordered))
			for i, item := range ordered {
				ids[i] = item.ID
			}
			owner.state.HostOrder = moveID(ids, d.id, h.ID)
			owner.saveState()
			a.markDirty()
		}
	})
}

func (a *app) consumeHostSwitchMenu(anchor ui.Element, m locales.Messages) {
	owner := a.windowOwner()
	st := menuStateOf(anchor)
	if owner.hostMenu.openRequested {
		owner.hostMenu.openRequested = false
		st.open = true
		st.reset()
	}
	var build func(*popMenu)
	menuAtRight(anchor, st, func(menu *popMenu) {
		if build == nil {
			if !st.focused {
				a.loadHostMenu()
			}
			build = a.hostSwitchBuild(m)
		}
		build(menu)
	})
}

type hostConnState int

const (
	hostConnOffline hostConnState = iota
	hostConnConnecting
	hostConnUpgrading
	hostConnOnline
	hostConnViewing
	hostConnError
)

func (a *app) remoteHostConnState(id string) hostConnState {
	var v *app
	if a.views != nil {
		v = a.views.all[id]
	}
	if v != nil {
		if v.upgrading.Load() {
			return hostConnUpgrading
		}
		if v.connecting {
			return hostConnConnecting
		}
		if v.host != nil {
			if s := v.host.snapshot(); s.Connected {
				if s.Controlled {
					return hostConnOnline
				}
				return hostConnViewing
			}
		}
	}
	if k := a.windowOwner().hosts; k != nil && k.poolConnected(id) {
		return hostConnOnline
	}
	if v != nil && v.err != "" {
		return hostConnError
	}
	return hostConnOffline
}

// remoteHostStatusDot 画在远端主机磁贴右下角：在线绿点、连接中/查看中琥珀点、错误红点、已断开空心灰圈。
func (a *app) remoteHostStatusDot(state hostConnState) {
	c := ui.Current()
	p := colors(currentTheme(c))
	outer := hostStatusDot()
	inset := hostStatusDotInset()
	if state == hostConnOffline {
		inner := hostStatusDotInner()
		ui.Box().Style(style.Position(style.Absolute), style.Bottom(inset), style.Right(inset), style.Width(outer), style.Height(outer), style.Radius(full(outer)), style.Background(p.side), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			ui.Box().Style(style.Width(inner), style.Height(inner), style.Radius(full(inner)), style.Background(p.side), style.BorderWidth(hostStatusDotStroke()), style.BorderColor(style.Palette.TextMuted))
		})
		return
	}
	col := p.sage
	switch state {
	case hostConnConnecting, hostConnUpgrading, hostConnViewing:
		col = p.honey
	case hostConnError:
		col = style.Palette.Danger
	}
	ui.Box().Style(style.Position(style.Absolute), style.Bottom(inset), style.Right(inset), style.Width(outer), style.Height(outer), style.Radius(full(outer)), style.Background(col), style.BorderWidth(hostStatusDotRing()), style.BorderColor(p.side))
}

func (a *app) remoteHostBadge() func() {
	if a.connecting || (a.host != nil && !a.host.snapshot().Connected) {
		return nil
	}
	return a.workspacesBadge()
}

// workspacesBadge 汇总所有工作区、机器人任务终端与本机讨论等待状态（含待审批/待回答）。
func (a *app) workspacesBadge() func() {
	status := ""
	for _, w := range a.workspaces {
		if _, s := a.terminalSummary(w.Terminals); statusRank(s) > statusRank(status) {
			status = s
		}
	}
	for _, items := range a.botTaskItemsByRole() {
		for _, bt := range items {
			if s := a.sessionStatus(bt.term); statusRank(s) > statusRank(status) {
				status = s
			}
		}
	}
	if !a.remoteHost() {
		if questions, _ := a.discCounts(); questions > 0 && statusRank(agent.StatusWaiting) > statusRank(status) {
			status = agent.StatusWaiting
		}
	}
	if status == "" {
		return nil
	}
	return func() { statusGlyph(status, smallIcon()) }
}

// navDropMarkLive 在全局导航磁贴的无间隙槽位边缘按 dropDir（-1 上缘、1 下缘、0 不画）画强调色落点线。
func navDropMarkLive(slot ui.Element, dropDir *ui.Signal[int]) {
	accent := style.Palette.Accent
	slot.DrawOver(func(p *ui.Painter, r ui.Rect) {
		dir := dropDir.Peek()
		if dir == 0 {
			return
		}
		y := r.Y
		if dir > 0 {
			y = r.Y + r.H - dropMarkWidth
		}
		p.Fill(ui.Rect{X: r.X + 4, Y: y, W: r.W - 8, H: dropMarkWidth}, accent, full(dropMarkWidth))
	})
}

func navigationButton(key string, glyph *ui.SVG, label string, selected bool, badge func()) ui.Element {
	st := tileNormal
	if selected {
		st = tileSelected
	}
	return navigationTile(key, glyph, "", label, st, badge)
}

func navigationTile(key string, glyph *ui.SVG, text, label string, st tileState, badge func()) ui.Element {
	c := ui.Current()
	p := colors(currentTheme(c))
	attrs := []style.Attr{
		style.Width(navigationBox()),
		style.Height(navigationBox()),
		style.NoShrink(true),
		style.Radius(rControl),
		style.Align(style.Center),
		style.Justify(style.Center),
		hoverColorTransition,
	}
	switch st {
	case tileSelected:
		attrs = append(attrs, style.Background(p.tint), style.TextColor(style.Palette.Accent))
	case tileCurrentHost:
		attrs = append(attrs, style.Background(style.Transparent), style.TextColor(style.Palette.Accent), style.Hover(style.Background(p.wash)))
	default:
		attrs = append(attrs, style.Background(style.Transparent), style.TextColor(style.Palette.TextMuted), style.Hover(style.Background(p.wash), style.TextColor(style.Palette.Text)))
	}
	b := ui.Box().Key("navigation-" + key).Style(attrs...).Label(label).Role(ui.RoleButton).Focusable()
	var tileHover bool
	var iconEl ui.Element
	lineIc := navigationRailLineIcon(key)
	tr := railNavTrigger(key)
	b.Children(func() {
		if lineIc != nil {
			accent := st == tileSelected || st == tileCurrentHost
			iconEl = kubaiLineNavIcon(lineIc, navigationRailIconSize(key), accent, func() bool { return tileHover }, tr)
		} else if glyph != nil {
			ui.Icon(glyph).Style(style.FontSize(navigationIcon()))
		} else {
			size := fsTitle
			maxW := navigationBox() - 8
			if w, _ := measureSpans(0, ui.Span{Text: text, Style: style.Of(style.FontSize(size), style.FontWeight(style.Weight(fwMedium)))}); w > maxW && w > 0 {
				size *= maxW / w
			}
			ui.Text(text).Style(style.FontSize(size), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
		}
		if badge != nil {
			ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Right(0), style.Align(style.Center)).Children(badge)
		}
	})
	if lineIc != nil {
		b.OnHover(func(in bool) {
			tileHover = in
			iconEl.Repaint()
		})
		if tr != nil {
			b.OnPress(func(down bool) {
				if down {
					tr.Fire()
					iconEl.Repaint()
				}
			})
		}
	}
	return b
}

func (a *app) newMenu(m *popMenu) {
	l := L()
	target := a.moduleOwner(workspacesBoardID)
	suspended := target.views != nil && target.views.suspendedRemote != nil && target.views.suspendedRemote.id == target.viewID
	remoteDisabled := a.windowOwner().hosts != nil && target.remoteOffline() && !suspended
	if m.Item(l.SidebarAddProject()).Disabled(remoteDisabled).Chosen() {
		a.showModuleReady(workspacesBoardID, func(target *app) {
			r := target.request()
			go r.addProject(l)
		})
	}
	if m.Item(l.SidebarNewWorkspace()).Disabled(remoteDisabled).Keys(a.keyText("newWorkspace")).Chosen() {
		a.showModuleReady(workspacesBoardID, func(target *app) {
			target.openNewWorkspace()
		})
	}
	if m.Item(l.SidebarNewBot()).Chosen() {
		a.openRolesWindowNewBot()
	}
	m.Separator()
	if m.Item(l.HostAddItem()).Chosen() {
		a.openHostDialog(remote.Host{})
	}
	m.Separator()
	if m.Item(l.SidebarConnectPhone()).Chosen() {
		a.openMobile()
	}
}

func (a *app) sidebarNotices() {
	if !a.loaded && !a.remoteHost() {
		msg, color := L().SidebarConnecting(), style.Palette.TextMuted
		if a.err != "" {
			msg, color = L().SidebarConnectError(a.err), style.Palette.Danger
		}
		ui.Text(msg).Style(style.FontSize(fsSmall), style.TextColor(color), style.Padding(6, 16))
	}
	a.staleBar()
	a.updateBar()
	a.posseSkillsBar()
	a.sandboxAlertBar()
	a.errorBar()
}

// moduleHeader 是工作区、群聊、定时任务、历史这几个模块侧栏顶上的标题行，右边放这个模块的操作；
// 远端主机时把主机名标签紧跟在标题右侧并垂直居中对齐。
// 操作按钮有 buttonBox 和 compactBox 两种大小，行高按大的定，切换模块时标题和下面的列表不跳。
func (a *app) moduleHeader(title string, actions func()) ui.Element {
	return ui.Row().Style(style.MinHeight(buttonBox()+20), style.Padding(12, iconBarPad(), 8, trafficLightX), style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		titleText(title, fsTitle).Style(style.MaxLines(1), style.NoShrink(true))
		a.hostHeaderBadge()
		ui.Spacer()
		actions()
	})
}
