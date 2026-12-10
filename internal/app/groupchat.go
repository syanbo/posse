package app

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/store"
	"posse/locales"
)

// discKeyPrefix 是独立群聊视图的选中键前缀（disc:<roomKey>），与工作区 ID（w_）和模块 ID 隔离。
const discKeyPrefix = "disc:"

func discTabKey(roomKey string) string { return discKeyPrefix + roomKey }
func isDiscKey(k string) bool          { return strings.HasPrefix(k, discKeyPrefix) }
func discRoomKey(k string) string      { return strings.TrimPrefix(k, discKeyPrefix) }

// activeDiscKey 返回当前窗口正在查看的群聊 key（独立群聊视图 disc:<roomKey>）。
func (a *app) activeDiscKey() string {
	if isDiscKey(a.selected) {
		return discRoomKey(a.selected)
	}
	return ""
}

// withRealWorkspace 保证针对未建盘虚拟草稿容器的操作先落盘创建真实草稿工作区后再执行。
func (a *app) withRealWorkspace(m locales.Messages, w *workspace, fn func(*workspace)) {
	if w == nil {
		return
	}
	if w.ID != chatVirtualID {
		fn(w)
		return
	}
	a.ensureChatAnd(m, func(wsID string) {
		if a.selected == chatVirtualID {
			a.selected = wsID
		}
		if cw := a.workspace(wsID); cw != nil {
			fn(cw)
		}
	})
}

// focusWorkspaceSurface 切到工作区常规视图并收起休眠会话预览。
func (a *app) focusWorkspaceSurface(w *workspace) {
	if w == nil {
		return
	}
	a.clearParkedPreview()
	a.selected = w.ID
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
	if s := owner.discussion(roomKey); s != nil {
		if s.Status == "archived" {
			owner.discArchivedOpen = true
		}
		if s.BotID != "" {
			*owner.botTreeOpenPtr(s.BotID) = true
		} else if s.Lark {
			for _, mb := range s.MemberList {
				if mb.BotID != "" {
					*owner.botTreeOpenPtr(mb.BotID) = true
					break
				}
			}
		}
	}
	owner.selectDiscussion(roomKey)
	owner.disc.focusInput = roomKey
}

// closeDiscTabsForRoom 在退出共享讨论等场景下关闭当前群聊视图并释放其详情缓存与内嵌终端连接。
func (a *app) closeDiscTabsForRoom(roomKey string) {
	if roomKey == "" {
		return
	}
	a.closeDiscTabsState(roomKey)
	if a.selected == discTabKey(roomKey) {
		a.closeBoard()
	}
	if a.disc.sel != roomKey {
		delete(a.disc.details, roomKey)
	}
}

// openDiscWorkerTerminal 从群聊/机器人会话点「打开终端」时：
// 若当前正在会话页内，直接在该会话的顶部 Tab 栏中打开并切入对应终端 Tab（不跳离当前会话）；
// 否则退回工作区打开终端，保持跨入口兼容。
func (a *app) openDiscWorkerTerminal(workspaceID, terminalID string) {
	if roomKey := a.activeDiscKey(); roomKey != "" {
		a.openDiscTabTerm(roomKey, workspaceID, terminalID)
		return
	}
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
				Label(m.BotsNew()).Tooltip(m.BotsNew()).Role(ui.RoleButton).Focusable()
			plusBg, plusFg := ui.Transparent, t.TextMuted
			if plus.Hovered() {
				plusBg, plusFg = p.wash, t.Text
			}
			plus.Background(plus.AnimateColor("bg", plusBg, hover))
			pressable(plus)
			plus.Children(func() {
				ui.Icon(c, iconPlus).FontSize(fsSmall).TextColor(plusFg)
			})
			if plus.Clicked() {
				plusClicked = true
				a.openRolesWindowNewBot()
			}
			before := *open
			navDisclosure(c, open, m.GroupChatShow(), m.GroupChatHide())
			if *open != before {
				discToggled = true
				a.setGroupChatsOpen(*open)
			}
		})
	}

	// 头部行用 RoleGroup 容器，避免外层 RoleButton 吞掉子按钮，确保右侧「+ 新建机器人」与折叠箭头在无障碍树中独立可定位
	head := ui.Row(c.Key("groupchats-head")).Height(sz(32)).Padding(0, navPad).Gap(8).Radius(rControl).Shrink(0).AlignItems(ui.Center).
		Label(m.GroupChatTitle()).Role(ui.RoleGroup)
	selectedBg(c, head, false)
	head.Children(func() {
		toggle := ui.Row(c.Key("groupchats-toggle")).Grow(1).Shrink(1).Gap(8).AlignItems(ui.Center).MinWidth(0).
			Role(ui.RoleButton).Focusable()
		toggle.Children(func() {
			ui.Icon(c, iconRole).FontSize(iconSize).TextColor(t.Accent).Shrink(0)
			ui.Text(c, m.GroupChatTitle()).FontSize(fsBody).SingleLine().Shrink(1).MinWidth(0)
		})
		if toggle.Clicked() {
			discToggled = true
			a.setGroupChatsOpen(!*open)
		}
		trailing()
	})
	if head.Clicked() && !plusClicked && !discToggled && !plus.Hovered() {
		a.setGroupChatsOpen(!*open)
	}

	target := float32(0)
	if *open {
		target = 1
	}
	shown := head.AnimateTo("groupchats-open", target, ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut})
	collapsible(c, shown, func() {
		if a.loaded {
			a.ensureRolesLoaded()
			if wait := a.rolesRetryWait(); wait > 0 {
				c.After(wait)
			}
			a.ensureLarkLoaded()
			if wait := a.larkRetryWait(); wait > 0 {
				c.After(wait)
			}
		}
		roles := a.availableGlobalRoles()
		curKey := a.activeDiscKey()

		// 收集每个机器人名下的全部并行 1:1 会话与活跃飞书同事群会话，彻底过滤旧多人群聊
		usedDisc := map[string]bool{}
		roleChats := make(map[string][]discSummary, len(roles))
		roleGroups := map[string][]discSummary{}
		for _, r := range roles {
			chats := a.matchRoleDirectSummaries(r)
			roleChats[r.ID] = chats
			for _, dm := range chats {
				usedDisc[dm.Key] = true
			}
		}
		for _, s := range a.disc.list {
			if s.Status == "archived" || s.Mirror || !s.Lark || usedDisc[s.Key] {
				continue
			}
			matchedBotID := ""
			// 优先从飞书应用 Chats 配置按 chatId 反查所属机器人
			for _, b := range a.lark.bots {
				if b.ID != s.LarkBotID {
					continue
				}
				for _, ch := range b.Chats {
					if ch.ChatID == s.LarkChatID {
						matchedBotID = ch.TargetBotID
						if matchedBotID == "" {
							matchedBotID = b.TargetBotID
						}
						break
					}
				}
				if matchedBotID != "" {
					break
				}
			}
			if matchedBotID == "" {
				for _, mb := range s.MemberList {
					if mb.BotID != "" {
						matchedBotID = mb.BotID
						break
					}
				}
			}
			if matchedBotID != "" && a.findGlobalRole(matchedBotID) != nil {
				roleGroups[matchedBotID] = append(roleGroups[matchedBotID], s)
				usedDisc[s.Key] = true
			}
		}
		var orphanLark []discSummary
		for _, s := range a.disc.list {
			if s.Status == "archived" || s.Mirror || !s.Lark || usedDisc[s.Key] {
				continue
			}
			orphanLark = append(orphanLark, s)
		}

		ui.Column(c).Gap(2).Padding(2, 0, 2, 0).Children(func() {
			if len(roles) == 0 && len(orphanLark) == 0 {
				ui.Row(c).Height(sz(28)).Padding(0, navPad, 0, navIndent+navPad).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, m.GroupChatEmpty()).FontSize(fsSmall).TextColor(p.faint).SingleLine()
					ui.Spacer(c)
					if pressable(textButton(c.Key("bots-empty-add"), m.BotsNew())).Clicked() {
						a.openRolesWindowNewBot()
					}
				})
				return
			}
			ui.Column(c).Gap(2).Padding(0, 0, 0, navIndent).Children(func() {
				for i, r := range roles {
					if i > 0 {
						hline(c).Margin(2, navPad)
					}
					chats := roleChats[r.ID]
					groups := roleGroups[r.ID]
					a.botTreeSection(c, m, r, chats, groups, curKey)
				}
				for _, os := range orphanLark {
					hline(c).Margin(2, navPad)
					a.groupChatSidebarRow(c, m, os, curKey == os.Key)
				}
			})
		})
	})
	return true
}

// botTreeSection 渲染单个机器人的并行会话树：顶部为机器人分组头（含「+」选工作项目新建并行会话），
// 展开后依次列出名下全部并行 1:1 会话与飞书同事群分身。
func (a *app) botTreeSection(c *ui.Context, m locales.Messages, r store.Bot, chats, groups []discSummary, curKey string) {
	t, p := c.Theme(), colors(c.Theme())
	open := a.botTreeOpenPtr(r.ID)
	hasChildren := len(chats) > 0 || len(groups) > 0

	// 汇总该机器人名下全部会话的未读、提问与运行状态（折叠时在分组头展示）
	totalUnread, totalQuestions, totalActive := 0, 0, 0
	for _, s := range chats {
		totalUnread += a.discUnread(s)
		totalQuestions += s.Questions
		totalActive += s.Active
	}
	for _, s := range groups {
		totalUnread += a.discUnread(s)
		totalQuestions += s.Questions
		totalActive += s.Active
	}

	var plus ui.Element
	plusClicked := false
	// 分组头使用 RoleGroup 容器，避免外层吞掉右侧「+」新建按钮的点击与无障碍语义
	head := ui.Row(c.Key("bot-sb-"+r.ID)).Height(sz(32)).Padding(0, navPad).Gap(6).Radius(rControl).
		AlignItems(ui.Center).Label(r.Name).Role(ui.RoleGroup)
	headBg := ui.Transparent
	if head.Hovered() {
		headBg = p.wash
	}
	head.Background(head.AnimateColor("bg", headBg, hover))
	head.Children(func() {
		toggle := ui.Row(c.Key("bot-sb-toggle-" + r.ID)).Grow(1).Shrink(1).Basis(0).MinWidth(0).Gap(6).
			AlignItems(ui.Center).Role(ui.RoleButton).Label(r.Name).Focusable()
		toggle.Children(func() {
			if hasChildren {
				chev := iconChevron
				if *open {
					chev = iconDown
				}
				ui.Icon(c, chev).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
			}
			a.roleAvatar(c, r, smallIcon())
			ui.Text(c, r.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			rolePermBadge(c, m, r.Permission)
			if a.roleHasLarkDM(r.ID) {
				larkIcon(c, smallIcon(), m.BotsLarkDmBadge())
			}
		})
		if toggle.Clicked() {
			if hasChildren {
				*open = !*open
			} else {
				a.createBotChat(r.ID, "")
			}
		}

		// 折叠态或存在待处理项时在右侧显示聚合状态
		if !*open {
			if totalQuestions > 0 {
				statusGlyph(c, agent.StatusWaiting, fsSmall)
			} else if totalActive > 0 {
				statusGlyph(c, agent.StatusWorking, fsSmall)
			}
			if totalUnread > 0 {
				unreadBadge(c, totalUnread).Tooltip(m.DiscUnreadTip(totalUnread))
			}
		}

		// 右侧「+」按钮：点击弹出工作项目菜单新建并行会话（无项目时直接按默认新建）
		plus = ui.Box(c.Key("bot-sb-new-"+r.ID)).Size(miniBox(), miniBox()).Radius(rSmall).Center().Shrink(0).
			Label(m.BotsNewParallelChat()).Tooltip(m.BotsNewParallelChat()).Role(ui.RoleButton).Focusable()
		plusBg, plusFg := ui.Transparent, t.TextMuted
		if plus.Hovered() {
			plusBg, plusFg = p.wash, t.Text
		}
		plus.Background(plus.AnimateColor("bg", plusBg, hover))
		pressable(plus)
		plus.Children(func() {
			ui.Icon(c, iconPlus).FontSize(fsSmall).TextColor(plusFg)
		})
		if len(a.workspaces) > 0 {
			if plus.Clicked() {
				plusClicked = true
			}
			menuButton(c, plus, func(pm *popMenu) {
				a.populateBotWorkspaceMenu(pm, m, "", r.DefaultWorkspaceID, true, func(wsID string) {
					a.createBotChat(r.ID, wsID)
				})
			})
		} else if plus.Clicked() {
			plusClicked = true
			a.createBotChat(r.ID, "")
		}
	})
	if head.Clicked() && !plusClicked && !plus.Hovered() {
		if hasChildren {
			*open = !*open
		} else {
			a.createBotChat(r.ID, "")
		}
	}
	contextMenu(c, head, func(pm *popMenu) {
		if pm.Item(m.BotsNewParallelChat()).Icon(iconPlus).Chosen() {
			a.createBotChat(r.ID, "")
		}
		if len(a.workspaces) > 0 {
			pm.Submenu(m.BotsNewParallelChatInWS(), func(sub *popMenu) {
				a.populateBotWorkspaceMenu(sub, m, "", r.DefaultWorkspaceID, false, func(wsID string) {
					a.createBotChat(r.ID, wsID)
				})
			}).Icon(iconFolder)
		}
		pm.Separator()
		if pm.Item(m.BotsManageMenu()).Icon(iconRole).Chosen() {
			a.openRolesWindowToRole(r.ID)
		}
	})

	if !hasChildren {
		return
	}
	target := float32(0)
	if *open {
		target = 1
	}
	shown := head.AnimateTo("bot-tree-"+r.ID, target, ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut})
	collapsible(c, shown, func() {
		ui.Column(c).Gap(2).Padding(2, 0, 2, navIndent).Children(func() {
			for _, s := range chats {
				a.botChatSubRow(c, m, r, s, curKey == s.Key)
			}
			for _, gs := range groups {
				a.botLarkSubRow(c, m, gs, curKey == gs.Key)
			}
		})
	})
}

// botChatSubRow 渲染机器人子树下的单条并行 1:1 会话：展示标题、工作项目标签、最新预览与状态灯。
func (a *app) botChatSubRow(c *ui.Context, m locales.Messages, r store.Bot, s discSummary, selected bool) {
	t, p := c.Theme(), colors(c.Theme())
	c.After(30 * time.Second)
	unread := a.discUnread(s)
	wsLabel := a.botChatWorkspaceDisplay(m, s)

	row := ui.Column(c.Key("bot-chat-"+s.Key)).Padding(6, navPad).Gap(4).Radius(rSmall).
		AlignItems(ui.Stretch).Role(ui.RoleButton).Label(s.Title).Focusable()
	bg, _ := sidebarCardColor(c, row, selected)
	row.Background(bg)
	row.Children(func() {
		// 第一行：渠道图标 + 会话标题 + 未读/耗时/状态灯
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if s.Lark {
				larkIcon(c, smallIcon(), m.BotsLarkDmBadge())
			} else {
				ui.Icon(c, iconDiscussion).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
			}
			ui.Text(c, s.Title).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			if unread > 0 {
				unreadBadge(c, unread).Tooltip(m.DiscUnreadTip(unread))
			}
			switch {
			case s.Questions > 0:
				statusGlyph(c, agent.StatusWaiting, fsSmall)
			case s.Active > 0:
				statusGlyph(c, agent.StatusWorking, fsSmall)
			default:
				at := s.CreatedAt
				if s.Last != nil {
					at = s.Last.CreatedAt
				}
				if !at.IsZero() {
					ui.Text(c, elapsed(m, at)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine().Shrink(0)
				}
			}
		})
		// 第二行：工作项目标签 + 消息预览
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if wsLabel != "" {
				ui.Row(c).Gap(4).Padding(2, 6).Radius(rSmall).Background(p.fill).AlignItems(ui.Center).Shrink(0).Children(func() {
					ui.Icon(c, a.projectDefaultIcon(s.ProjectID)).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
					ui.Text(c, wsLabel).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().MaxWidth(sz(110))
				})
			}
			sub, subColor := "", t.TextMuted
			switch {
			case s.Questions > 0:
				sub, subColor = m.DiscQuestionsWaiting(s.Questions), p.honey
			case s.Last != nil:
				sub = discPreview(m, *s.Last, a.disc.self)
			default:
				sub = m.DiscNoMessages()
			}
			ui.Text(c, sub).FontSize(fsSmall).TextColor(subColor).SingleLine().Grow(1).Shrink(1).MinWidth(0)
		})
	})
	if row.Clicked() {
		a.openDiscTab(s.Key)
	}
	contextMenu(c, row, func(pm *popMenu) {
		if pm.Item(m.DiscEditEllipsis()).Icon(iconPencil).Chosen() {
			a.openDiscTab(s.Key)
			a.disc.edit = discEditForm{open: true, title: s.Title, desc: s.Description, ws: a.wsLabel(s.WorkspaceID)}
		}
		if len(a.workspaces) > 0 {
			pm.Submenu(m.BotsSwitchWorkspace(), func(sub *popMenu) {
				a.populateBotWorkspaceMenu(sub, m, s.WorkspaceID, r.DefaultWorkspaceID, false, func(wsID string) {
					a.switchBotChatWorkspace(s.Key, wsID)
				})
			}).Icon(iconFolder)
		}
		if pm.Item(m.BotsResetThisChat()).Icon(iconRefresh).Chosen() {
			a.resetBotDirectChat(r.ID, s.Key)
		}
		pm.Separator()
		if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
			a.askArchiveSummary(m, s)
		}
	})
	if a.revealSel && selected {
		row.ScrollIntoView()
		a.revealSel = false
	}
}

func (a *app) botLarkSubRow(c *ui.Context, m locales.Messages, s discSummary, selected bool) {
	t := c.Theme()
	unread := a.discUnread(s)
	row := ui.Row(c.Key("bot-lark-sub-"+s.Key)).Padding(6, navPad).Gap(6).Radius(rSmall).
		AlignItems(ui.Center).Role(ui.RoleButton).Label(s.Title).Focusable()
	bg, _ := sidebarCardColor(c, row, selected)
	row.Background(bg)
	row.Children(func() {
		larkIcon(c, smallIcon(), m.BotsLarkGroupBadge())
		ui.Text(c, s.Title).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Grow(1).Shrink(1).MinWidth(0)
		if unread > 0 {
			unreadBadge(c, unread).Tooltip(m.DiscUnreadTip(unread))
		}
		switch {
		case s.Questions > 0:
			statusGlyph(c, agent.StatusWaiting, fsSmall)
		case s.Active > 0:
			statusGlyph(c, agent.StatusWorking, fsSmall)
		}
	})
	if row.Clicked() {
		a.openDiscTab(s.Key)
	}
	if a.revealSel && selected {
		row.ScrollIntoView()
		a.revealSel = false
	}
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

// --- 独立单顶栏群聊页面 ---

// discDetailFor 返回指定群聊的详情对象（优先当前焦点 b.d，其次已访问群聊缓存 b.details）。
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

// groupChatPage 是从工作区侧栏点开机器人/群聊后的独立单顶栏工作台视图：
// 顶部提供类似项目区的 Tab 栏（主「对话」Tab + 可关闭的终端/文件/Diff Tab），右侧复用文件栏并在独立页签中承载会话详情。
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
	discWS := a.discWorkspaceObj(d)
	if discWS != nil && !discWS.Missing {
		if a.discFilesShown(d, discWS) {
			a.filesTick(c, discWS)
		} else {
			a.pollReposBackground(c, discWS)
		}
	}
	a.band(c, func() {
		if d != nil {
			a.discTabBar(c, d, discWS)
		} else {
			title, _, _ := a.discTabTitle(m, roomKey)
			titleText(c, title, fsTitle).MaxLines(1).Shrink(1).MinWidth(0)
			ui.Spacer(c)
		}
	})
	a.discContentBody(c, roomKey)
}

// --- 工作区侧栏默认折叠群聊后台终端 + 终端顶部回跳条 ---

// workspaceSessionRows 在工作区侧栏仅列出常规会话（含用户手动置顶的终端）；
// 机器人后台 worker 终端已收口到机器人会话页内以 Tab 方式查看，不再在项目侧栏重复暴露。
func (a *app) workspaceSessionRows(c *ui.Context, w workspace, sessions []terminalInfo, links *remoteLinks) {
	regular, _ := splitWorkspaceSessions(sessions)
	a.sessionRows(c, w, regular, links)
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
			ui.Icon(c, iconRole).FontSize(smallIcon()).TextColor(t.TextMuted).Shrink(0)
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
		ui.Icon(c, iconRole).FontSize(fsBody).TextColor(t.Accent).Shrink(0)
		ui.Text(c, msg).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
		ui.Spacer(c)
		// 讨论资源归属本机，远端 worker 终端只展示托管信息，不提供跨主机回跳按钮。
		if a == a.windowOwner() && pressable(compactButton(c.Key("disc-hosted-open"), m.GroupChatOpen())).Clicked() {
			a.openDiscussion(term.DiscussionID)
		}
	})
}
