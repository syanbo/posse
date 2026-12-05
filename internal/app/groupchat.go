package app

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/locales"
)

// discKeyPrefix 是工作区标签栏中「群聊 Tab」的键前缀，与终端 ID（t_）和文件键（doc:）隔离。
const discKeyPrefix = "disc:"

func discTabKey(roomKey string) string { return discKeyPrefix + roomKey }
func isDiscKey(k string) bool          { return strings.HasPrefix(k, discKeyPrefix) }
func discRoomKey(k string) string      { return strings.TrimPrefix(k, discKeyPrefix) }

// activeDiscKey 返回当前窗口正在查看的群聊 key（独立群聊视图 disc:<roomKey>、兼容态 discBoardID 或遗留工作区 Tab）。
func (a *app) activeDiscKey() string {
	if a.selected == discBoardID {
		return a.disc.sel
	}
	if isDiscKey(a.selected) {
		return discRoomKey(a.selected)
	}
	if !a.workspaceModule() {
		return ""
	}
	if id := a.activeTerm[a.selected]; isDiscKey(id) {
		key := discRoomKey(id)
		if slices.Contains(a.openDiscTabs[a.selected], key) {
			return key
		}
	}
	return ""
}

// groupChatWorkspace 为群聊选择宿主工作区：
// 本机项目群聊优先挂载到其默认工作区或项目主工作区；
// 局域网 Mirror 群聊或已无本机项目的群聊统一挂载到草稿工作区（未建草稿时使用 chatVirtualID 容器）。
func (a *app) groupChatWorkspace(roomKey string) string {
	var info *discSummary
	if s := a.discussion(roomKey); s != nil {
		info = s
	} else if a.disc.d != nil && a.disc.d.key == roomKey {
		info = &a.disc.d.info
	}
	if info != nil && !info.Mirror {
		if info.WorkspaceID != "" && a.workspace(info.WorkspaceID) != nil {
			return info.WorkspaceID
		}
		if info.ProjectID != "" {
			if main := a.projectMain(info.ProjectID); main != "" {
				return main
			}
		}
	}
	if cw := a.chatWorkspace(); cw != nil {
		return cw.ID
	}
	return chatVirtualID
}

// virtualChatWorkspace 在选中 chatVirtualID 且存在已打开的群聊 Tab 时构造虚拟工作区容器，
// 确保本机零项目或尚未创建草稿目录时，Mirror / 跨项目群聊仍可完整挂载到分栏 Tab 中。
func (a *app) virtualChatWorkspace() *workspace {
	if a.selected != chatVirtualID || a.chatWorkspace() != nil || len(a.openDiscTabs[chatVirtualID]) == 0 {
		return nil
	}
	return &workspace{ID: chatVirtualID, Kind: "main", Path: a.chatPath()}
}

func (a *app) workspaceOrVirtual(id string) *workspace {
	if w := a.workspace(id); w != nil {
		return w
	}
	if id == chatVirtualID {
		return a.virtualChatWorkspace()
	}
	return nil
}

// withRealWorkspace 保证针对虚拟草稿容器的操作先落盘创建真实草稿工作区并迁移群聊 Tab 后再执行。
func (a *app) withRealWorkspace(m locales.Messages, w *workspace, fn func(*workspace)) {
	if w == nil {
		return
	}
	if w.ID != chatVirtualID {
		fn(w)
		return
	}
	a.ensureChatAnd(m, func(wsID string) {
		a.migrateVirtualDiscTabs()
		if cw := a.workspace(wsID); cw != nil {
			fn(cw)
		}
	})
}

// migrateVirtualDiscTabs 在真实草稿工作区建立后，把暂存在 chatVirtualID 下的选中态、群聊 Tab 与分栏布局平滑迁入。
func (a *app) migrateVirtualDiscTabs() {
	cw := a.chatWorkspace()
	if cw == nil {
		return
	}
	if a.selected == chatVirtualID {
		a.selected = cw.ID
	}
	vtabs := a.openDiscTabs[chatVirtualID]
	if len(vtabs) > 0 {
		if a.openDiscTabs == nil {
			a.openDiscTabs = map[string][]string{}
		}
		for _, k := range vtabs {
			if !slices.Contains(a.openDiscTabs[cw.ID], k) {
				a.openDiscTabs[cw.ID] = append(a.openDiscTabs[cw.ID], k)
			}
		}
		delete(a.openDiscTabs, chatVirtualID)
	}
	if vret := a.discReturn[chatVirtualID]; len(vret) > 0 {
		if a.discReturn == nil {
			a.discReturn = map[string]map[string]string{}
		}
		if a.discReturn[cw.ID] == nil {
			a.discReturn[cw.ID] = map[string]string{}
		}
		for rk, ret := range vret {
			if _, exists := a.discReturn[cw.ID][rk]; !exists {
				a.discReturn[cw.ID][rk] = ret
			}
		}
		delete(a.discReturn, chatVirtualID)
	}
	if isDiscKey(a.activeTerm[chatVirtualID]) {
		a.activeTerm[cw.ID] = a.activeTerm[chatVirtualID]
		delete(a.activeTerm, chatVirtualID)
	}
	if st, ok := a.state.Panes[chatVirtualID]; ok {
		if _, exists := a.state.Panes[cw.ID]; !exists {
			a.state.Panes[cw.ID] = st
		}
		delete(a.state.Panes, chatVirtualID)
		a.saveState()
	}
}

// focusWorkspaceSurface 切到工作区常规视图：若该工作区当前停在群聊 Tab 上，切回非群聊标签（或工作区空态）。
func (a *app) focusWorkspaceSurface(w *workspace) {
	if w == nil {
		return
	}
	a.clearParkedPreview()
	a.selected = w.ID
	if !isDiscKey(a.activeTerm[w.ID]) {
		return
	}
	for _, t := range w.Terminals {
		if a.isOpenTab(t) {
			a.selectKey(w, t.ID, true)
			a.setWantedDisc("", 0)
			return
		}
	}
	if v := a.files[w.ID]; v != nil && len(v.docs) > 0 {
		d := v.cur
		if d == nil || !slices.Contains(v.docs, d) {
			d = v.docs[0]
		}
		a.selectKey(w, docKey(d), true)
		a.setWantedDisc("", 0)
		return
	}
	a.activeTerm[w.ID] = ""
	a.setWantedDisc("", 0)
}

// openDiscTab 打开并聚焦指定群聊的独立单顶栏视图（本机模块）：
// 左侧保持工作区侧栏便于在群聊与项目会话间切换，右侧独占群聊自己的单层顶栏，不再混入项目标签栏。
func (a *app) openDiscTab(roomKey string) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if owner.views != nil {
		if owner.host != nil {
			owner.host.prepareLocalReturn()
		}
		owner.views.activate(localHostID)
	}
	tabKey := discTabKey(roomKey)
	if curW := owner.workspace(owner.selected); curW != nil && curW.ID != chatVirtualID {
		owner.lastWS = curW.ID
		owner.blurVisibleWebView(curW, tabKey)
	}
	owner.selected, owner.revealSel, owner.revealKeepWS = tabKey, true, ""
	if !*owner.groupChatsOpenPtr() {
		owner.setGroupChatsOpen(true)
	}
	if s := owner.discussion(roomKey); s != nil && s.Status == "archived" {
		owner.discArchivedOpen = true
	}
	owner.selectDiscussion(roomKey)
	owner.disc.focusInput = roomKey
}

// closeDiscTabsForRoom 在退出共享讨论等场景下关闭该群聊视图并清理所有遗留标签。
func (a *app) closeDiscTabsForRoom(roomKey string) {
	if roomKey == "" {
		return
	}
	if a.selected == discTabKey(roomKey) {
		a.closeBoard()
	}
	var wsIDs []string
	for wsID, list := range a.openDiscTabs {
		if slices.Contains(list, roomKey) {
			wsIDs = append(wsIDs, wsID)
		}
	}
	for _, wsID := range wsIDs {
		w := a.workspace(wsID)
		if w == nil && wsID == chatVirtualID {
			w = &workspace{ID: chatVirtualID}
		}
		if w != nil {
			a.closeDiscTab(w, roomKey)
		}
	}
}

// closeDiscTab 关闭工作区里的一个群聊 Tab（仅收起视图，不归档或删除群聊）。
func (a *app) closeDiscTab(w *workspace, roomKey string) {
	if w == nil {
		return
	}
	list := a.openDiscTabs[w.ID]
	idx := slices.Index(list, roomKey)
	if idx < 0 {
		return
	}
	key := discTabKey(roomKey)
	origKey := a.currentKey(w)
	closingCur := origKey == key
	fallback := a.tabReturnKey(w, key)
	origReturn := ""
	if closingCur {
		origReturn = a.resolveClosingReturn(w, key, map[string]bool{key: true})
	}

	// 从分栏树移除并优先切回来源标签（需在删除 openDiscTabs 前读取关闭前标签顺序与来源状态）。
	handledSplit := false
	if _, ok := a.layoutOf(w.ID); ok {
		handledSplit = a.dropColumnKeysWithReturn(w, map[string]bool{key: true}, origKey, origReturn)
	}

	a.openDiscTabs[w.ID] = slices.Delete(list, idx, idx+1)
	if len(a.openDiscTabs[w.ID]) == 0 {
		delete(a.openDiscTabs, w.ID)
	}
	a.setTabReturnKey(w, key, "")
	a.rewireTabReturn(w, key, fallback)

	if handledSplit {
		if a.activeTerm[w.ID] == key {
			a.activeTerm[w.ID] = ""
		}
	} else if a.activeTerm[w.ID] == key {
		if origReturn != "" && a.hasTabKey(w, origReturn) {
			a.selectKey(w, origReturn, true)
		} else {
			next := ""
			keys := a.tabKeys(w)
			if len(keys) > 0 {
				next = keys[len(keys)-1]
			}
			a.activeTerm[w.ID] = next
			if next != "" {
				a.selectKey(w, next, true)
			}
		}
	}
	if a.activeDiscKey() == "" {
		a.setWantedDisc("", 0)
	}
	// 若该群聊在所有工作区中均已关闭且非当前焦点详情，释放详情缓存
	stillOpen := false
	for _, keys := range a.openDiscTabs {
		if slices.Contains(keys, roomKey) {
			stillOpen = true
			break
		}
	}
	if !stillOpen && a.disc.sel != roomKey {
		delete(a.disc.details, roomKey)
	}
}

// openDiscWorkerTerminal 从群聊点「打开终端」时直接切到对应后台 worker 终端；
// 终端顶部保留托管回跳条，可一键返回群聊，不再把群聊与项目终端混在同一套标签栏里分屏。
func (a *app) openDiscWorkerTerminal(workspaceID, terminalID string) {
	a.openTerminal(workspaceID, terminalID)
}

// --- 工作区侧栏「群聊」置顶分组 ---

func (a *app) groupChatsSidebar(c *ui.Context) bool {
	// 群聊属于本机模块，切到远端 SSH 主机时不混入远端项目侧栏
	if a.remoteHost() {
		return false
	}
	m, t, p := L(c), c.Theme(), colors(c.Theme())
	open := a.groupChatsOpenPtr()
	questions, unread := a.discCounts()

	var plus ui.Element
	plusClicked, discToggled := false, false
	trailing := func() {
		if !*open {
			if questions > 0 {
				statusGlyph(c, agent.StatusWaiting, fsSmall)
			} else if unread > 0 {
				ui.Text(c, fmt.Sprint(unread)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine()
			}
		}
		// 与草稿行的「+ / 折叠箭头」同尺寸（miniBox + fsSmall）同间距（Gap 4），让两行加号像素对齐
		ui.Row(c).Gap(4).AlignItems(ui.Center).Shrink(0).Children(func() {
			plus = ui.Box(c.Key("groupchat-plus")).Size(miniBox(), miniBox()).Radius(rSmall).Center().Shrink(0).
				Label(m.GroupChatNew()).Tooltip(m.GroupChatNew()).Role(ui.RoleButton).Focusable()
			plusBg, plusFg := ui.Transparent, t.TextMuted
			if plus.Hovered() {
				plusBg, plusFg = p.wash, t.Text
			}
			plus.Background(plus.AnimateColor("bg", plusBg, hover))
			pressable(plus)
			plus.Children(func() {
				ui.Icon(c, iconPlus).FontSize(fsSmall).TextColor(plusFg)
			})
			menuButton(c, plus, func(pm *popMenu) {
				if pm.Item(m.GroupChatNew()).Icon(iconDiscussion).Disabled(len(a.projects) == 0).Chosen() {
					plusClicked = true
					a.openNewDiscussion()
				}
				if pm.Item(m.GroupChatJoin()).Icon(iconPeople).Chosen() {
					plusClicked = true
					a.openJoin()
				}
			})
			before := *open
			navDisclosure(c, open, m.GroupChatShow(), m.GroupChatHide())
			if *open != before {
				discToggled = true
				a.setGroupChatsOpen(*open)
			}
		})
	}

	icon := func() { ui.Icon(c, iconDiscussion).FontSize(iconSize).TextColor(t.Accent).Shrink(0) }
	head := a.navRowAt(c, "groupchats-head", false, icon, m.GroupChatTitle(), "", "", trailing)
	if head.Clicked() && !plusClicked && !discToggled && !plus.Hovered() {
		a.setGroupChatsOpen(!*open)
	}

	target := float32(0)
	if *open {
		target = 1
	}
	shown := head.AnimateTo("groupchats-open", target, ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut})
	collapsible(c, shown, func() {
		var activeList, archivedList []discSummary
		for _, s := range a.disc.list {
			if s.Status == "archived" {
				archivedList = append(archivedList, s)
			} else {
				activeList = append(activeList, s)
			}
		}
		curKey := a.activeDiscKey()
		// 群聊卡片与分界线共用 navIndent 缩进对齐到侧栏子级；
		// 「已归档」行参考「群聊后台终端」用 statusSlot 放折叠箭头，让「已归档 (N)」文字与卡片正文左对齐。
		ui.Column(c).Gap(2).Padding(2, 0, 2, 0).Children(func() {
			if len(activeList) == 0 && len(archivedList) == 0 {
				ui.Row(c).Height(sz(28)).Padding(0, navPad, 0, navIndent+navPad).AlignItems(ui.Center).Children(func() {
					ui.Text(c, m.GroupChatEmpty()).FontSize(fsSmall).TextColor(p.faint).SingleLine()
				})
				return
			}
			if len(activeList) > 0 {
				ui.Column(c).Gap(2).Padding(0, 0, 0, navIndent).Children(func() {
					for i, s := range activeList {
						if i > 0 {
							line := hline(c).Margin(0, navPad)
							// 紧挨选中项的分界线隐藏并保留等高占位，避免切换选中时列表抖动
							if curKey == activeList[i-1].Key || curKey == s.Key {
								line.Background(ui.Transparent)
							}
						}
						a.groupChatSidebarRow(c, m, s, curKey == s.Key)
					}
				})
			}
			if len(archivedList) > 0 {
				archRow := ui.Row(c.Key("groupchats-archived-toggle")).Height(sz(28)).Radius(rRow).
					AlignItems(ui.Center).Role(ui.RoleButton).Focusable()
				archBg := ui.Transparent
				if archRow.Hovered() {
					archBg = p.wash
				}
				archRow.Background(archRow.AnimateColor("bg", archBg, hover))
				archRow.Children(func() {
					chevron := iconChevron
					if a.discArchivedOpen {
						chevron = iconDown
					}
					statusSlot(c, func() {
						ui.Box(c).Size(smallIcon(), smallIcon()).Center().Shrink(0).Children(func() {
							ui.Icon(c, chevron).FontSize(fsSmall).TextColor(t.TextMuted)
						})
					})
					ui.Row(c).Padding(0, navPad).Grow(1).Shrink(1).Basis(0).AlignItems(ui.Center).Children(func() {
						ui.Text(c, m.GroupChatArchivedCount(len(archivedList))).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine()
					})
				})
				if archRow.Clicked() {
					a.discArchivedOpen = !a.discArchivedOpen
				}
				if a.discArchivedOpen {
					ui.Column(c).Gap(2).Padding(0, 0, 0, navIndent).Children(func() {
						for i, s := range archivedList {
							if i > 0 {
								line := hline(c).Margin(0, navPad)
								if curKey == archivedList[i-1].Key || curKey == s.Key {
									line.Background(ui.Transparent)
								}
							}
							a.groupChatSidebarRow(c, m, s, curKey == s.Key)
						}
					})
				}
			}
		})
	})
	return true
}

func (a *app) groupChatSidebarRow(c *ui.Context, m locales.Messages, s discSummary, selected bool) {
	t, p := c.Theme(), colors(c.Theme())
	c.After(30 * time.Second)
	unread := a.discUnread(s)
	archived := s.Status == "archived"
	row := ui.Column(c.Key("gc-"+s.Key)).Padding(8, navPad).Gap(4).Radius(rControl).
		AlignItems(ui.Stretch).Role(ui.RoleButton).Label(s.Title).Focusable()
	bg, ringBg := sidebarCardColor(c, row, selected)
	row.Background(bg)
	row.Children(func() {
		// 第一行：标题 + 未读胶囊 + 等宽耗时
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			title := ui.Text(c, s.Title).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			if archived {
				title.TextColor(t.TextMuted)
			}
			if unread > 0 {
				unreadBadge(c, unread).Tooltip(m.DiscUnreadTip(unread))
			}
			at := s.CreatedAt
			if s.Last != nil {
				at = s.Last.CreatedAt
			}
			if !at.IsZero() {
				ui.Text(c, elapsed(m, at)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine().Shrink(0)
			}
		})
		// 第二行：优先判断待办提醒，未命中时再计算最近一条消息预览，避免无谓扫描长消息体
		sub, subColor := "", t.TextMuted
		switch {
		case a.discMentioned(s):
			sub, subColor = m.DiscMentionedYou(), t.Accent
		case s.Questions > 0:
			sub, subColor = m.DiscQuestionsWaiting(s.Questions), p.honey
		case s.Requests > 0:
			sub, subColor = m.CollabRequestsBadge(s.Requests), p.honey
		case s.Joined == "pending":
			sub, subColor = m.CollabListPending(), p.honey
		case s.Joined == "leaving":
			sub, subColor = m.CollabListLeaving(), p.honey
		case s.Joined == "rejected" || s.Joined == "removed" || s.Joined == "left":
			sub = m.CollabListLeft()
		case s.Last != nil:
			sub = discPreview(m, *s.Last, a.disc.self)
		default:
			sub = m.DiscNoMessages()
		}
		ui.Text(c, sub).FontSize(fsSmall).TextColor(subColor).SingleLine().MinWidth(0)
		// 第三行：Orca 风格叠放成员/角色头像组 + 来源项目/飞书标签 + 右侧实时状态图形
		ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(2, 0, 0, 0).Children(func() {
			a.memberAvatarStack(c, s.MemberList, s.Members, ringBg)
			origin := ""
			if s.Mirror {
				origin = m.CollabHostedBy(s.ProjectName)
			} else if s.ProjectName != "" {
				origin = a.projectTitle(m, project{ID: s.ProjectID, Name: s.ProjectName})
			}
			if origin != "" {
				ui.Text(c, origin).FontSize(fsSmall).TextColor(p.faint).SingleLine().Shrink(1).MinWidth(0)
			}
			if s.Lark {
				larkIcon(c, smallIcon(), m.GroupChatLarkBadge())
			}
			if s.Shared {
				ui.Icon(c, iconShare).FontSize(fsSmall).TextColor(t.Accent).Tooltip(m.CollabSharedBadge()).Shrink(0)
			}
			ui.Spacer(c)
			switch {
			case s.Questions > 0:
				statusGlyph(c, agent.StatusWaiting, fsSmall)
			case s.Active > 0:
				statusGlyph(c, agent.StatusWorking, fsSmall)
			case archived:
				ui.Icon(c, iconArchive).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
			}
		})
	})
	if row.Clicked() {
		a.openDiscTab(s.Key)
	}
	contextMenu(c, row, func(pm *popMenu) {
		if pm.Item(m.GroupChatOpen()).Icon(iconDiscussion).Chosen() {
			a.openDiscTab(s.Key)
		}
		if !s.Mirror {
			pm.Separator()
			if archived {
				if pm.Item(m.CommonRestore()).Icon(iconRollback).Chosen() {
					a.discArchive(s.Key, false)
				}
			} else if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
				a.askArchiveSummary(m, s)
			}
		}
	})
	if a.revealSel && selected {
		row.ScrollIntoView()
		a.revealSel = false
	}
}

// --- 工作区群聊 Tab 标签与内容 ---

// discDetailFor 返回指定群聊的详情对象（优先当前焦点 b.d，其次已打开群聊缓存 b.details，支撑分屏双群聊对照）。
func (a *app) discDetailFor(roomKey string) *discDetail {
	if a.disc.d != nil && a.disc.d.key == roomKey {
		return a.disc.d
	}
	return a.disc.details[roomKey]
}

func (a *app) discTabTitle(m locales.Messages, roomKey string) (string, bool, bool) {
	if s := a.discussion(roomKey); s != nil {
		return s.Title, s.Questions > 0, s.Active > 0
	}
	if d := a.discDetailFor(roomKey); d != nil {
		return d.info.Title, d.info.Questions > 0, d.info.Active > 0
	}
	return m.GroupChatTitle(), false, false
}

func (a *app) discTab(c *ui.Context, w *workspace, roomKey string, i int, active, focused bool) {
	t, m := c.Theme(), L(c)
	key := discTabKey(roomKey)
	title, hasQuestion, hasActive := a.discTabTitle(m, roomKey)
	row := documentTabRow(c.Key("disc-tab-"+roomKey), title, active).Tooltip(title)
	hovered, closeClicked := row.Hovered(), false
	row.Children(func() {
		switch {
		case hasQuestion:
			statusGlyph(c, agent.StatusWaiting, smallIcon())
		case hasActive:
			statusGlyph(c, agent.StatusWorking, smallIcon())
		default:
			fg := t.TextMuted
			if active {
				fg = t.Accent
			}
			ui.Icon(c, iconDiscussion).FontSize(smallIcon()).TextColor(fg).Shrink(0)
		}
		tabText(c, ui.Text(c, title).FontSize(fsSmall).SingleLine().MaxWidth(180), active)
		btn := ui.Box(c.Key("close")).Size(miniBox(), miniBox()).Radius(rSmall).Center().Shrink(0).
			Role(ui.RoleButton).Label(m.CommonClose()).Tooltip(a.withKey(m.CommonClose(), "closeTab"))
		if btn.Hovered() {
			btn.Background(t.SurfacePressed)
		}
		btn.Children(func() {
			if active || hovered {
				ui.Icon(c, iconClose).FontSize(fsSmall).TextColor(t.TextMuted)
			}
		})
		if (active || hovered) && btn.Clicked() {
			closeClicked = true
		}
	})

	a.revealTab(row, i, key, active)
	if active && focused && a.splitShown() {
		tabMark(c, row)
	}
	if closeClicked || row.MiddleClicked() {
		a.closeDiscTab(w, roomKey)
	}
	contextMenu(c, row, func(pm *popMenu) {
		a.columnMenu(m, pm, w, key)
		pm.Separator()
		if pm.Item(m.CommonClose()).Icon(iconClose).Keys(a.keyText("closeTab")).Chosen() {
			a.closeDiscTab(w, roomKey)
		}
	})
	a.reorderableTab(c, row, w, key, i)
	if row.Clicked() && !closeClicked && !(active && focused) {
		prev := a.currentKey(w)
		if i == a.parkedPreviewCol(w) {
			a.clearParkedPreview()
		}
		a.selectKey(w, key, true)
		a.rememberTabReturn(w, key, prev)
	}
}

// groupChatPage 是从工作区侧栏点开群聊后的独立单顶栏主视图：
// 顶部仅呈现群聊自己的单层标题栏（标题、项目/协作信息、成员数、更多、最右侧详情开关），不混入项目会话标签栏。
func (a *app) groupChatPage(c *ui.Context, roomKey string) {
	b, m := &a.disc, L(c)
	if b.sel != roomKey {
		a.selectDiscussion(roomKey)
	}
	d := a.discDetailFor(roomKey)
	if key, _ := a.wantedDisc(); key != roomKey {
		var rev int64
		if d != nil {
			rev = d.rev
		}
		a.setWantedDisc(roomKey, rev)
	}
	a.band(c, func() {
		if d != nil {
			a.discHeaderInfo(c, d)
			a.discHeaderActions(c, d)
		} else {
			title, _, _ := a.discTabTitle(m, roomKey)
			titleText(c, title, fsTitle).MaxLines(1).Shrink(1).MinWidth(0)
			ui.Spacer(c)
		}
	})
	a.discContentBody(c, roomKey)
}

func (a *app) discTabBody(c *ui.Context, _ *workspace, roomKey string, focused bool) {
	b, m, p := &a.disc, L(c), colors(c.Theme())
	if focused && b.sel != roomKey {
		a.selectDiscussion(roomKey)
	}
	d := a.discDetailFor(roomKey)
	if focused {
		if key, _ := a.wantedDisc(); key != roomKey {
			var rev int64
			if d != nil {
				rev = d.rev
			}
			a.setWantedDisc(roomKey, rev)
		}
	}

	ui.Column(c.Key("disc-tab-body-" + roomKey)).Grow(1).MinHeight(0).Background(p.card).Children(func() {
		// 紧凑的群聊信息与操作条（位于工作区标签栏下方）
		ui.Row(c.Key("disc-tab-bar")).MinHeight(sz(38)).Shrink(0).Padding(6, 12, 6, 16).Gap(12).AlignItems(ui.Center).
			Background(p.band).BorderWidth(0, 0, hairline, 0).BorderColor(p.line).Children(func() {
			if d != nil {
				a.discHeaderInfo(c, d)
				a.discHeaderActions(c, d)
			} else {
				title, _, _ := a.discTabTitle(m, roomKey)
				titleText(c, title, fsBody).MaxLines(1).Shrink(1).MinWidth(0)
				ui.Spacer(c)
			}
		})
		a.discContentBody(c, roomKey)
	})
}

// --- 工作区侧栏默认折叠群聊后台终端 + 终端顶部回跳条 ---

// workspaceSessionRows 在工作区侧栏先列出常规会话，再把群聊后台 worker 终端折叠在下方。
func (a *app) workspaceSessionRows(c *ui.Context, w workspace, sessions []terminalInfo, links *remoteLinks) {
	regular, discWorkers := splitWorkspaceSessions(sessions)
	a.sessionRows(c, w, regular, links)
	a.discWorkersGroup(c, w, discWorkers, links)
}

// splitWorkspaceSessions 将工作区终端拆分为常规会话与群聊后台 worker 终端；
// 被用户手动固定（Pinned）的终端保留在常规区。
func splitWorkspaceSessions(sessions []terminalInfo) (regular, discWorkers []terminalInfo) {
	for _, t := range sessions {
		if t.DiscussionID != "" && !t.Pinned {
			discWorkers = append(discWorkers, t)
		} else {
			regular = append(regular, t)
		}
	}
	return regular, discWorkers
}

func (a *app) discWorkersGroup(c *ui.Context, w workspace, workers []terminalInfo, links *remoteLinks) {
	if len(workers) == 0 {
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	if a.discWorkersOpen == nil {
		a.discWorkersOpen = map[string]*bool{}
	}
	open := a.discWorkersOpen[w.ID]
	if open == nil {
		v := false
		open = &v
		a.discWorkersOpen[w.ID] = open
	}
	// 边沿触发自动展开：新进入 waiting 或侧栏定位到其中某个后台终端时自动展开一次，之后允许用户手动折叠；
	// 折叠态按 statusRank 汇总最要紧的后台状态（待处理 > 完成未读 > 工作中 > 等待任务 > 启动中），避免未读或运行态被静默藏起。
	hasWaiting := false
	hasSelected := false
	status, statusID := "", ""
	cur := ""
	if a.selected == w.ID {
		cur = a.selectedSession(a.workspace(w.ID))
	}
	for _, term := range workers {
		s := a.sessionStatus(term)
		if s == agent.StatusWaiting {
			hasWaiting = true
		}
		if statusRank(s) > statusRank(status) {
			status, statusID = s, term.ID
		}
		if cur != "" && term.ID == cur {
			hasSelected = true
		}
	}
	if a.discWorkersAuto == nil {
		a.discWorkersAuto = map[string]bool{}
	}
	if (hasWaiting && !a.discWorkersAuto[w.ID]) || (a.revealSel && hasSelected) {
		*open = true
	}
	a.discWorkersAuto[w.ID] = hasWaiting
	expanded := *open

	// 与 navSession 共用 statusSlot + Padding(0, navPad) + Gap(8) 布局：
	// 折叠箭头对齐上方状态星号槽中线，群聊图标与文字分别和上下会话行的 agent 图标、标题像素对齐。
	row := ui.Row(c.Key("disc-workers-" + w.ID)).Height(sz(28)).Radius(rRow).
		AlignItems(ui.Center).Role(ui.RoleButton).Focusable()
	rowBg := ui.Transparent
	if row.Hovered() {
		rowBg = p.wash
	}
	row.Background(row.AnimateColor("bg", rowBg, hover))
	row.Children(func() {
		chev := iconChevron
		if expanded {
			chev = iconDown
		}
		statusSlot(c, func() {
			ui.Box(c).Size(smallIcon(), smallIcon()).Center().Shrink(0).Children(func() {
				ui.Icon(c, chev).FontSize(fsSmall).TextColor(t.TextMuted)
			})
		})
		ui.Row(c).Padding(0, navPad).Gap(8).Grow(1).Shrink(1).Basis(0).AlignItems(ui.Center).Children(func() {
			ui.Icon(c, iconDiscussion).FontSize(smallIcon()).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, m.GroupChatWorkers(len(workers))).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			if !expanded && status != "" {
				ui.Row(c).Gap(6).AlignItems(ui.Center).Shrink(0).Children(func() {
					switch status {
					case agent.StatusWaiting:
						pendingLabel(c)
					case statusUnread:
						doneLabel(c)
					}
					a.statusIcon(c, statusID, status, smallIcon())
				})
			}
		})
	})
	if row.Clicked() {
		*open = !*open
	}
	if expanded {
		a.sessionRows(c, w, workers, links)
	}
}

// discTerminalBar 在群聊后台 worker 终端顶部显示轻量托管提示条与一键「打开群聊」按钮。
func (a *app) discTerminalBar(c *ui.Context, _ *workspace, term terminalInfo) {
	if term.DiscussionID == "" {
		return
	}
	t, p, m := c.Theme(), colors(c.Theme()), L(c)
	title := term.DiscussionTitle
	if title == "" {
		if s := a.discussion(term.DiscussionID); s != nil {
			title = s.Title
		}
	}
	if title == "" {
		title = m.GroupChatTitle()
	}
	msg := m.GroupChatHostedBy(title)
	if term.MemberName != "" {
		msg = m.GroupChatHostedByMember(title, term.MemberName)
	}
	ui.Row(c.Key("disc-hosted-bar-"+term.ID)).Height(sz(36)).Shrink(0).Padding(0, 12, 0, 16).Gap(8).AlignItems(ui.Center).
		Background(p.band).BorderWidth(0, 0, hairline, 0).BorderColor(p.line).Children(func() {
		ui.Icon(c, iconDiscussion).FontSize(fsBody).TextColor(t.Accent).Shrink(0)
		ui.Text(c, msg).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
		ui.Spacer(c)
		// 讨论资源归属本机，远端 worker 终端只展示托管信息，不提供跨主机回跳按钮。
		if a == a.windowOwner() && pressable(compactButton(c.Key("disc-hosted-open"), m.GroupChatOpen())).Clicked() {
			a.openDiscussion(term.DiscussionID)
		}
	})
}
