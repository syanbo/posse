package app

import (
	"fmt"
	"slices"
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
	a.releaseInactiveDiscTermViews()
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
			owner.pinHotBot(s.BotID)
			*owner.botTreeOpenPtr(s.BotID) = true
		} else if s.Lark {
			for _, mb := range s.MemberList {
				if mb.BotID != "" {
					owner.pinHotBot(mb.BotID)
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
			hotRoles, standbyRoles := a.partitionSidebarRoles(roles, roleChats, roleGroups, curKey)
			if len(hotRoles) > 0 {
				// 方案 C：仅当存在折叠抽屉时显示「正在活跃」分区微标题，左缘统一对齐顶层图标（navPad）
				ui.Column(c).Gap(2).Padding(0, 0, 0, 4).Children(func() {
					if len(standbyRoles) > 0 {
						ui.Row(c).Padding(4, navPad, 2, 6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, m.BotsSidebarActive(len(hotRoles))).FontSize(fsSmall).FontWeight(fwMedium).TextColor(p.faint).SingleLine()
						})
					}
					for _, r := range hotRoles {
						a.botTreeSection(c, m, r, roleChats[r.ID], roleGroups[r.ID], curKey)
					}
				})
			}
			if len(standbyRoles) > 0 {
				a.botStandbyDrawer(c, m, standbyRoles, roleChats, roleGroups)
			}
			if len(orphanLark) > 0 {
				ui.Column(c).Gap(2).Padding(0, 0, 0, navIndent).Children(func() {
					for i, os := range orphanLark {
						if len(roles) > 0 || i > 0 {
							hline(c).Margin(2, navPad)
						}
						a.groupChatSidebarRow(c, m, os, curKey == os.Key)
					}
				})
			}
		})
	})
	return true
}

const (
	botSidebarSplitThreshold = 3
	// botTreeGuideLeft 是机器人展开子树左侧竖向引导线的偏移（对齐折叠箭头槽中线）。
	botTreeGuideLeft = 13
	// botChatSubTextIndent 是子会话第二行相对图标的左对齐缩进（对齐第一行标题文字左缘）。
	botChatSubTextIndent = 18
)

// botSidebarStats 汇总单个机器人在侧栏展示所需的未读、活跃与最新时间戳。
type botSidebarStats struct {
	unread      int
	questions   int
	active      int
	hasSelected bool
	hasChildren bool
	latestAt    time.Time
}

func (a *app) computeBotSidebarStats(chats, groups []discSummary, curKey string) botSidebarStats {
	var st botSidebarStats
	st.hasChildren = len(chats) > 0 || len(groups) > 0
	accum := func(s discSummary) {
		st.unread += a.discUnread(s)
		st.questions += s.Questions
		st.active += s.Active
		if curKey != "" && s.Key == curKey {
			st.hasSelected = true
		}
		at := s.CreatedAt
		if s.Last != nil && !s.Last.CreatedAt.IsZero() {
			at = s.Last.CreatedAt
		}
		if at.After(st.latestAt) {
			st.latestAt = at
		}
	}
	for _, s := range chats {
		accum(s)
	}
	for _, s := range groups {
		accum(s)
	}
	return st
}

// partitionSidebarRoles 将机器人拆分为上方「活跃区」与底部「折叠抽屉」：
// 总数不超过 3 个时直接全部平铺；超过 3 个时把有未读/待确认/工作中/当前选中/已展开/已点开的机器人留在活跃区，
// 若全部静默则兜底展示最近活跃的前 3 个，其余收拢进抽屉以释放首屏高度。
func (a *app) partitionSidebarRoles(roles []store.Bot, roleChats, roleGroups map[string][]discSummary, curKey string) (hot, standby []store.Bot) {
	if len(roles) <= botSidebarSplitThreshold {
		return roles, nil
	}
	stats := make(map[string]botSidebarStats, len(roles))
	isHot := make(map[string]bool, len(roles))
	hotCount := 0
	for _, r := range roles {
		st := a.computeBotSidebarStats(roleChats[r.ID], roleGroups[r.ID], curKey)
		stats[r.ID] = st
		expanded := a.botTreeOpen != nil && a.botTreeOpen[r.ID] != nil && *a.botTreeOpen[r.ID]
		pinned := a.botHotPinned != nil && a.botHotPinned[r.ID]
		if st.unread > 0 || st.questions > 0 || st.active > 0 || st.hasSelected || expanded || pinned {
			isHot[r.ID] = true
			hotCount++
		}
	}
	if hotCount == 0 {
		// 全部静默时优先取有会话且最近活跃的前 3 个，避免活跃区一片空白
		type cand struct {
			id       string
			hasChild bool
			at       time.Time
			idx      int
		}
		cands := make([]cand, len(roles))
		for i, r := range roles {
			st := stats[r.ID]
			cands[i] = cand{id: r.ID, hasChild: st.hasChildren, at: st.latestAt, idx: i}
		}
		slices.SortStableFunc(cands, func(x, y cand) int {
			if x.hasChild != y.hasChild {
				if x.hasChild {
					return -1
				}
				return 1
			}
			if !x.at.Equal(y.at) {
				if x.at.After(y.at) {
					return -1
				}
				return 1
			}
			return x.idx - y.idx
		})
		for i := 0; i < min(botSidebarSplitThreshold, len(cands)); i++ {
			isHot[cands[i].id] = true
		}
	}
	for _, r := range roles {
		if isHot[r.ID] {
			hot = append(hot, r)
		} else {
			standby = append(standby, r)
		}
	}
	return hot, standby
}

func rolePermText(m locales.Messages, perm string) string {
	switch perm {
	case store.BotPermReadOnly:
		return m.BotsPermReadOnly()
	case store.BotPermSkip:
		return m.BotsPermSkip()
	default:
		return m.BotsPermAsk()
	}
}

// botSidebarTooltip 汇总机器人的权限、引擎、默认项目与飞书状态，供侧栏悬停查看而不在行内堆砌色块。
func (a *app) botSidebarTooltip(m locales.Messages, r store.Bot, hasLark bool) string {
	parts := []string{r.Name, rolePermText(m, r.Permission)}
	if r.Agent != "" {
		parts = append(parts, agentTitle(r.Agent))
	}
	if r.DefaultWorkspaceID != "" {
		if w := a.workspace(r.DefaultWorkspaceID); w != nil {
			parts = append(parts, m.BotsSidebarDefaultProject(a.botWorkspaceOptionLabel(m, *w)))
		}
	}
	if hasLark {
		parts = append(parts, m.BotsSidebarLarkLinked())
	}
	return strings.Join(parts, " · ")
}

func (a *app) buildBotContextMenu(pm *popMenu, m locales.Messages, r store.Bot) {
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
}

// botTreeSection 渲染活跃区单个机器人的并行会话树：固定左侧折叠槽消除错位，飞书标收敛到头像角标，
// 权限与详情收进悬停提示，右侧静止态只保留未读/状态灯，悬停无缝显露「+ / ···」快捷动作。
func (a *app) botTreeSection(c *ui.Context, m locales.Messages, r store.Bot, chats, groups []discSummary, curKey string) {
	ui.Column(c.Key("bot-sec-" + r.ID)).Children(func() {
		a.botTreeSectionInner(c, m, r, chats, groups, curKey)
	})
}

func (a *app) botTreeSectionInner(c *ui.Context, m locales.Messages, r store.Bot, chats, groups []discSummary, curKey string) {
	t, p := c.Theme(), colors(c.Theme())
	open := a.botTreeOpenPtr(r.ID)
	st := a.computeBotSidebarStats(chats, groups, curKey)
	hasChildren := st.hasChildren
	hasLark := a.roleHasLarkDM(r.ID) || len(groups) > 0
	tip := a.botSidebarTooltip(m, r, hasLark)

	var plus, more ui.Element
	plusClicked, moreClicked := false, false
	// 分组头使用 RoleGroup 容器，避免外层吞掉右侧悬停按钮的点击与无障碍语义
	head := ui.Row(c.Key("bot-sb-"+r.ID)).Height(sz(30)).Padding(0, navPad, 0, 6).Gap(6).Radius(rControl).
		AlignItems(ui.Center).Label(r.Name).Tooltip(tip).Role(ui.RoleGroup)
	menuOpen := ui.Local(head, "bot-head-menu-open", func() bool { return false })
	hovered := head.Hovered()
	showActions := hovered || *menuOpen
	headBg := ui.Transparent
	if showActions {
		headBg = p.wash
	}
	ringBg := headBg.Over(p.side)
	head.Background(head.AnimateColor("bg", headBg, hover))
	head.Children(func() {
		toggle := ui.Row(c.Key("bot-sb-toggle-" + r.ID)).Grow(1).Shrink(1).Basis(0).MinWidth(0).Gap(6).
			AlignItems(ui.Center).Role(ui.RoleButton).Label(r.Name).Focusable()
		toggle.Children(func() {
			// 固定宽度折叠槽，保证有无子会话的机器人头像严格垂直对齐
			ui.Box(c).Width(sz(14)).Height(sz(14)).Center().Shrink(0).Children(func() {
				if hasChildren {
					chev := iconChevron
					chevColor := p.faint
					if *open {
						chev = iconDown
					}
					if hovered {
						chevColor = t.TextMuted
					}
					ui.Icon(c, chev).FontSize(fsSmall).TextColor(chevColor)
				}
			})
			sessionTileWithBadges(c, smallIcon(), false, false, hasLark, ringBg, func() ui.Element {
				return a.roleAvatar(c, r, smallIcon())
			})
			ui.Text(c, r.Name).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Grow(1).Shrink(1).MinWidth(0)
		})
		if toggle.Clicked() {
			if hasChildren {
				*open = !*open
				if !*open {
					delete(a.botHotPinned, r.ID)
				}
			} else {
				a.createBotChat(r.ID, "")
			}
		}

		if showActions {
			// 悬停或菜单展开时无缝显露「+ 新建并行会话」与「··· 更多」
			plus = ui.Box(c.Key("bot-sb-new-"+r.ID)).Size(miniBox(), miniBox()).Radius(rSmall).Center().Shrink(0).
				Label(m.BotsNewParallelChat()).Tooltip(m.BotsNewParallelChat()).Role(ui.RoleButton).Focusable()
			plusBg, plusFg := ui.Transparent, t.TextMuted
			if plus.Hovered() {
				plusBg, plusFg = p.fill, t.Text
			}
			plus.Background(plus.AnimateColor("bg", plusBg, hover))
			pressable(plus)
			plus.Children(func() {
				ui.Icon(c, iconPlus).FontSize(fsSmall).TextColor(plusFg)
			})
			plusMenuOpen := false
			if len(a.workspaces) > 0 {
				if plus.Clicked() {
					plusClicked = true
				}
				menuButton(c, plus, func(pm *popMenu) {
					a.populateBotWorkspaceMenu(pm, m, "", r.DefaultWorkspaceID, true, func(wsID string) {
						a.createBotChat(r.ID, wsID)
					})
				})
				plusMenuOpen = menuStateOf(plus).open
			} else if plus.Clicked() {
				plusClicked = true
				a.createBotChat(r.ID, "")
			}

			more = pressable(iconButtonSized(c.Key("bot-sb-more-"+r.ID), iconMore, m.DiscMore(), miniBox(), fsSmall))
			if more.Clicked() {
				moreClicked = true
			}
			menuButton(c, more, func(pm *popMenu) {
				a.buildBotContextMenu(pm, m, r)
			})
			*menuOpen = plusMenuOpen || menuStateOf(more).open
		} else {
			*menuOpen = false
			// 静止折叠态右侧仅呈现真正需要关注的动态信号（待确认 / 工作中 / 未读数）
			if !*open {
				if st.questions > 0 {
					statusGlyph(c, agent.StatusWaiting, fsSmall)
				} else if st.active > 0 {
					statusGlyph(c, agent.StatusWorking, fsSmall)
				}
				if st.unread > 0 {
					unreadBadge(c, st.unread).Tooltip(m.DiscUnreadTip(st.unread))
				}
			}
		}
	})
	if head.Clicked() && !plusClicked && !moreClicked && !(showActions && (plus.Hovered() || more.Hovered())) {
		if hasChildren {
			*open = !*open
			if !*open {
				delete(a.botHotPinned, r.ID)
			}
		} else {
			a.createBotChat(r.ID, "")
		}
	}
	contextMenu(c, head, func(pm *popMenu) {
		a.buildBotContextMenu(pm, m, r)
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
		// 左侧 1px 竖向树引导线垂直对准折叠槽中线，右侧与分组头 navPad 对齐，同时释放标题与预览宽度
		ui.Column(c).Gap(2).Margin(2, 2, 4, sz(botTreeGuideLeft)).Padding(0, 0, 0, 8).
			BorderWidth(0, 0, 0, hairline).BorderColor(p.line).Children(func() {
			for _, s := range chats {
				a.botChatSubRow(c, m, r, s, curKey == s.Key)
			}
			for _, gs := range groups {
				a.botLarkSubRow(c, m, gs, curKey == gs.Key)
			}
		})
	})
}

// botStandbyDrawer 渲染底部「其他 N 个机器人」折叠抽屉：收起时以叠放小头像预告，
// 展开后以 2 列紧凑卡片呈现，已有会话点即置入活跃区并打开，无会话点即选项目发起对话。
func (a *app) botStandbyDrawer(c *ui.Context, m locales.Messages, standby []store.Bot, roleChats, roleGroups map[string][]discSummary) {
	ui.Column(c.Key("bot-standby-sec")).Children(func() {
		a.botStandbyDrawerInner(c, m, standby, roleChats, roleGroups)
	})
}

func (a *app) botStandbyDrawerInner(c *ui.Context, m locales.Messages, standby []store.Bot, roleChats, roleGroups map[string][]discSummary) {
	t, p := c.Theme(), colors(c.Theme())
	open := a.botDrawerOpenPtr()

	bar := ui.Row(c.Key("bot-standby-drawer")).Margin(6, navPad, 2, navPad).Padding(6, 8).Gap(8).
		Radius(rControl).AlignItems(ui.Center).Role(ui.RoleButton).Label(m.BotsSidebarOtherDrawer(len(standby))).Focusable()
	bg := p.wash
	if bar.Hovered() {
		bg = p.fill
	}
	ringBg := bg.Over(p.side)
	bar.Background(bar.AnimateColor("bg", bg, hover)).BorderWidth(hairline).BorderColor(p.line)
	bar.Children(func() {
		a.botDrawerAvatarStack(c, standby, ringBg)
		ui.Text(c, m.BotsSidebarOtherDrawer(len(standby))).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Grow(1).Shrink(1).MinWidth(0)
		chev := iconChevron
		if *open {
			chev = iconDown
		}
		ui.Icon(c, chev).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
	})
	if bar.Clicked() {
		*open = !*open
	}

	target := float32(0)
	if *open {
		target = 1
	}
	shown := bar.AnimateTo("bot-drawer-open", target, ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut})
	collapsible(c, shown, func() {
		ui.Column(c).Gap(4).Margin(4, navPad, 4, navPad).Children(func() {
			for i := 0; i < len(standby); i += 2 {
				ui.Row(c).Gap(6).AlignItems(ui.Stretch).Children(func() {
					a.botStandbyCard(c, m, standby[i], roleChats[standby[i].ID], roleGroups[standby[i].ID])
					if i+1 < len(standby) {
						a.botStandbyCard(c, m, standby[i+1], roleChats[standby[i+1].ID], roleGroups[standby[i+1].ID])
					} else {
						ui.Box(c).Grow(1).Shrink(1).Basis(0).MinWidth(0)
					}
				})
			}
		})
	})
}

// botDrawerAvatarStack 绘制抽屉条左侧最多 4 个叠放圆形机器人小头像（带抠边外圈）。
func (a *app) botDrawerAvatarStack(c *ui.Context, roles []store.Bot, ringBg ui.Color) {
	const maxShown = 4
	shown := min(len(roles), maxShown)
	if shown == 0 {
		return
	}
	tileSz := max(float32(14), smallIcon()-2)
	ringPad := float32(1.5)
	outer := tileSz + 2*ringPad
	step := tileSz - 2
	stackW := outer + float32(shown-1)*step
	ui.Box(c).Size(stackW, outer).Shrink(0).Children(func() {
		for i := range shown {
			r := roles[i]
			ui.Box(c.Key(fmt.Sprint("bds-", i, "-", r.ID))).Absolute().Top(0).Left(float32(i)*step).
				Size(outer, outer).Radius(full(outer)).Background(ringBg).Center().Children(func() {
				a.roleAvatarView(c, nil, r.Avatar, r.Name, r.Color, tileSz, &ringBg)
			})
		}
	})
}

func (a *app) botStandbyCard(c *ui.Context, m locales.Messages, r store.Bot, chats, groups []discSummary) {
	p := colors(c.Theme())
	totalChats := len(chats) + len(groups)
	hasLark := a.roleHasLarkDM(r.ID) || len(groups) > 0
	tip := a.botSidebarTooltip(m, r, hasLark)

	card := ui.Row(c.Key("bot-drawer-card-"+r.ID)).Grow(1).Shrink(1).Basis(0).MinWidth(0).
		Padding(6, 8).Gap(6).Radius(rSmall).AlignItems(ui.Center).
		Role(ui.RoleButton).Label(r.Name).Tooltip(tip).Focusable()
	bg := p.wash
	border := ui.Transparent
	if card.Hovered() {
		bg = p.fill
		border = p.line
	}
	ringBg := bg.Over(p.side)
	card.Background(card.AnimateColor("bg", bg, hover)).BorderWidth(hairline).BorderColor(border)
	card.Children(func() {
		sessionTileWithBadges(c, smallIcon(), false, false, hasLark, ringBg, func() ui.Element {
			return a.roleAvatar(c, r, smallIcon())
		})
		ui.Column(c).Grow(1).Shrink(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, r.Name).FontSize(fsSmall).FontWeight(fwMedium).SingleLine().MinWidth(0)
			sub := m.BotsSidebarClickToStart()
			if totalChats > 0 {
				sub = m.BotsSidebarChatCount(totalChats)
			}
			ui.Text(c, sub).FontSize(fsSmall).TextColor(p.faint).SingleLine().MinWidth(0)
		})
	})

	if totalChats > 0 {
		if card.Clicked() {
			a.pinHotBot(r.ID)
			*a.botTreeOpenPtr(r.ID) = true
			if len(chats) > 0 {
				a.openDiscTab(chats[0].Key)
			} else if len(groups) > 0 {
				a.openDiscTab(groups[0].Key)
			}
		}
	} else if len(a.workspaces) > 0 {
		menuButton(c, card, func(pm *popMenu) {
			a.populateBotWorkspaceMenu(pm, m, "", r.DefaultWorkspaceID, true, func(wsID string) {
				a.createBotChat(r.ID, wsID)
			})
		})
	} else if card.Clicked() {
		a.createBotChat(r.ID, "")
	}

	contextMenu(c, card, func(pm *popMenu) {
		a.buildBotContextMenu(pm, m, r)
	})
}

// botChatSubRow 渲染机器人子树下的单条并行 1:1 会话：展示标题、紧凑项目标签、最新预览与状态灯。
func (a *app) botChatSubRow(c *ui.Context, m locales.Messages, r store.Bot, s discSummary, selected bool) {
	t, p := c.Theme(), colors(c.Theme())
	c.After(30 * time.Second)
	unread := a.discUnread(s)
	wsLabel := a.botChatWorkspaceDisplay(m, s)

	row := ui.Column(c.Key("bot-chat-"+s.Key)).Padding(6, 8).Gap(4).Radius(rSmall).
		AlignItems(ui.Stretch).Role(ui.RoleButton).Label(s.Title).Focusable()
	bg, _ := sidebarCardColor(c, row, selected)
	row.Background(bg)
	row.Children(func() {
		// 第一行：渠道图标 + 会话标题 + 未读/状态灯/耗时
		ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
			if s.Lark {
				larkIcon(c, smallIcon()-2, m.BotsLarkDmBadge())
			} else {
				ui.Icon(c, iconDiscussion).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
			}
			title := ui.Text(c, s.Title).FontSize(fsBody).SingleLine().Grow(1).Shrink(1).MinWidth(0)
			if selected {
				title.FontWeight(fwMedium)
			}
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
					ui.Text(c, elapsed(m, at)).FontSize(fsSmall).FontFeatures("tnum").TextColor(p.faint).SingleLine().Shrink(0)
				}
			}
		})
		// 第二行：与标题左缘对齐的紧凑工作项目标签 + 消息预览
		ui.Row(c).Gap(6).Padding(0, 0, 0, sz(botChatSubTextIndent)).AlignItems(ui.Center).Children(func() {
			if wsLabel != "" {
				ui.Box(c).Padding(2, 6).Radius(rSmall).Background(p.fill).Shrink(0).Children(func() {
					ui.Text(c, wsLabel).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().MaxWidth(sz(96))
				})
			}
			sub, subColor := "", p.faint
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
	t, p := c.Theme(), colors(c.Theme())
	unread := a.discUnread(s)
	row := ui.Row(c.Key("bot-lark-sub-"+s.Key)).Padding(6, 8).Gap(6).Radius(rSmall).
		AlignItems(ui.Center).Role(ui.RoleButton).Label(s.Title).Focusable()
	bg, _ := sidebarCardColor(c, row, selected)
	row.Background(bg)
	row.Children(func() {
		larkIcon(c, smallIcon()-2, m.BotsLarkGroupBadge())
		fg := t.TextMuted
		if selected {
			fg = t.Text
		}
		ui.Text(c, s.Title).FontSize(fsBody).TextColor(fg).SingleLine().Grow(1).Shrink(1).MinWidth(0)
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
				ui.Text(c, elapsed(m, at)).FontSize(fsSmall).FontFeatures("tnum").TextColor(p.faint).SingleLine().Shrink(0)
			}
		}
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
			if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
				a.askArchiveSummary(m, s)
			}
		}
	})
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
	b := &a.disc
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
	a.discTopBar(c, d, discWS, roomKey)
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
