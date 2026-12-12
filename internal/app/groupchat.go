package app

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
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
	owner.markDirty()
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

func (a *app) groupChatsSidebar() bool {
	// 群聊属于本机模块，切到远端 SSH 主机时不混入远端项目侧栏
	c := ui.Current()
	if a.remoteHost() {
		return false
	}
	m, p := L(), colors(currentTheme(c))
	open := a.groupChatsOpenPtr()
	questions, unread := a.discCounts()

	trailing := func() {
		if !*open {
			if questions > 0 {
				statusGlyph(agent.StatusWaiting, fsSmall)
			} else if unread > 0 {
				ui.Text(fmt.Sprint(unread)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			}
		}
		// 与草稿行的「+ / 折叠箭头」同尺寸（miniBox + fsSmall）同间距（Gap 4），让两行加号像素对齐
		ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			plusHovered := ui.NewSignal(false)
			plus := ui.Box().Key("groupchat-plus").Style(
				style.Width(miniBox()), style.Height(miniBox()), style.Radius(rSmall),
				style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
				style.Background(style.Transparent),
				style.Hover(style.Background(p.wash)),
				hoverColorTransition,
			).Label(m.BotsNew()).Tooltip(m.BotsNew()).Role(ui.RoleButton).Focusable()
			plus.OnHover(func(in bool) { plusHovered.Set(in) })
			pressable(plus)
			plus.Children(func() {
				ui.Icon(iconPlus).Style(style.FontSize(fsSmall), style.TextColor(func() style.Color {
					if plusHovered.Get() {
						return style.Palette.Text
					}
					return style.Palette.TextMuted
				}))
			})
			plus.OnClick(func() {
				a.openRolesWindowNewBot()
				a.markDirty()
			})
			before := *open
			navDisclosure(open, m.GroupChatShow(), m.GroupChatHide())
			if *open != before {
				a.setGroupChatsOpen(*open)
			}
		})
	}

	// 头部行用 RoleGroup 容器，避免外层 RoleButton 吞掉子按钮，确保右侧「+ 新建机器人」与折叠箭头在无障碍树中独立可定位
	head := ui.Row().Key("groupchats-head").Style(style.Height(sz(32)), style.Padding(0, navPad), style.Gap(8), style.Radius(rControl), style.NoShrink(true), style.Align(style.Center)).
		Label(m.GroupChatTitle()).Role(ui.RoleGroup)
	selectedBg(head, false)
	head.Children(func() {
		toggle := ui.Row().Key("groupchats-toggle").Style(style.Grow(1), style.Shrink(1), style.Gap(8), style.Align(style.Center), style.MinWidth(0)).
			Role(ui.RoleButton).Focusable()
		toggle.Children(func() {
			ui.Icon(iconRole).Style(style.FontSize(iconSize), style.TextColor(style.Palette.Accent), style.NoShrink(true))
			ui.Text(m.GroupChatTitle()).Style(style.FontSize(fsBody), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
		})
		toggle.OnClick(func() {
			a.setGroupChatsOpen(!*open)
			a.markDirty()
		})
		trailing()
	})
	head.OnClick(func() {
		a.setGroupChatsOpen(!*open)
		a.markDirty()
	})

	target := float32(0)
	if *open {
		target = 1
	}
	collapsible(target, func() {
		if a.loaded {
			a.ensureRolesLoaded()
			if wait := a.rolesRetryWait(); wait > 0 {
				c.After(wait, a.markDirty)
			}
			a.ensureLarkLoaded()
			if wait := a.larkRetryWait(); wait > 0 {
				c.After(wait, a.markDirty)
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
			chats = orderBotChatsPrimaryFirst(chats, botPrimaryChatKey(chats, r.Name))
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

		ui.Column().Style(style.Gap(2), style.Padding(2, 0, 2, 0)).Children(func() {
			if len(roles) == 0 && len(orphanLark) == 0 {
				ui.Row().Style(style.Height(sz(28)), style.Padding(0, navPad, 0, navIndent+navPad), style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Text(m.GroupChatEmpty()).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.SingleLine(true))
					ui.Spacer()
					pressable(textButton(m.BotsNew())).OnClick(func() {
						a.openRolesWindowNewBot()
						a.markDirty()
					})
				})
				return
			}
			hotRoles, standbyRoles := a.partitionSidebarRoles(roles, roleChats, roleGroups, curKey)
			if len(hotRoles) > 0 {
				ui.Column().Style(style.Gap(2), style.Padding(0, 0, 0, 4)).Children(func() {
					for _, r := range hotRoles {
						a.botTreeSection(m, r, roleChats[r.ID], roleGroups[r.ID], curKey)
					}
				})
			}
			if len(standbyRoles) > 0 {
				a.botStandbyDrawer(m, standbyRoles, roleChats, roleGroups)
			}
			if len(orphanLark) > 0 {
				ui.Column().Style(style.Gap(2), style.Padding(0, 0, 0, navIndent)).Children(func() {
					for i, os := range orphanLark {
						if len(roles) > 0 || i > 0 {
							hline().Style(style.Margin(2, navPad))
						}
						a.groupChatSidebarRow(m, os, curKey == os.Key)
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
	if hotCount < botSidebarSplitThreshold {
		// 活跃区不足 3 个时，用最近活跃的其余机器人补满前 3 个席位，
		// 避免点击展开或选中某个静默机器人时，其余机器人瞬间被吸进底部抽屉造成列表跳动。
		type cand struct {
			id       string
			hasChild bool
			at       time.Time
			idx      int
		}
		cands := make([]cand, 0, len(roles)-hotCount)
		for i, r := range roles {
			if isHot[r.ID] {
				continue
			}
			st := stats[r.ID]
			cands = append(cands, cand{id: r.ID, hasChild: st.hasChildren, at: st.latestAt, idx: i})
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
		need := min(botSidebarSplitThreshold-hotCount, len(cands))
		for i := range need {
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
func (a *app) botTreeSection(m locales.Messages, r store.Bot, chats, groups []discSummary, curKey string) {
	ui.Column().Key("bot-sec-" + r.ID).Children(func() {
		a.botTreeSectionInner(m, r, chats, groups, curKey)
	})
}

func (a *app) botTreeSectionInner(m locales.Messages, r store.Bot, chats, groups []discSummary, curKey string) {
	c := ui.Current()
	p := colors(currentTheme(c))
	open := a.botTreeOpenPtr(r.ID)
	st := a.computeBotSidebarStats(chats, groups, curKey)
	hasChildren := st.hasChildren
	hasLark := a.roleHasLarkDM(r.ID) || len(groups) > 0
	tip := a.botSidebarTooltip(m, r, hasLark)

	plusMenuKey := "bot-sb-plus:" + r.ID
	moreMenuKey := "bot-sb-more:" + r.ID
	headHovered := ui.NewSignal(false)
	plusMenuOpen := ui.NewSignal(a.disc.botMenuOpen[plusMenuKey])
	moreMenuOpen := ui.NewSignal(a.disc.botMenuOpen[moreMenuKey])
	showActions := func() bool {
		return headHovered.Get() || plusMenuOpen.Get() || moreMenuOpen.Get()
	}
	setBotMenuOpen := func(key string, sig *ui.Signal[bool], on bool) {
		if on {
			if a.disc.botMenuOpen == nil {
				a.disc.botMenuOpen = map[string]bool{}
			}
			a.disc.botMenuOpen[key] = true
		} else {
			delete(a.disc.botMenuOpen, key)
		}
		sig.Set(on)
	}
	ringBg := p.side
	// 分组头使用 RoleGroup 容器，避免外层吞掉右侧悬停按钮的点击与无障碍语义
	head := ui.Row().Key("bot-sb-"+r.ID).Style(
		style.Height(sz(30)), style.Padding(0, navPad, 0, 6), style.Gap(6), style.Radius(rControl), style.Align(style.Center),
		style.Background(func() style.Color {
			if showActions() {
				return p.wash
			}
			return style.Transparent
		}),
		hoverColorTransition,
	).Label(r.Name).Tooltip(tip).Role(ui.RoleGroup)
	head.OnHover(func(in bool) { headHovered.Set(in) })
	head.Children(func() {
		toggle := ui.Row().Key("bot-sb-toggle-"+r.ID).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.AlignSelf(style.Stretch), style.Gap(6), style.Align(style.Center)).Role(ui.RoleButton).Label(r.Name).Focusable()
		toggle.Children(func() {
			// 固定宽度折叠槽，保证有无子会话的机器人头像严格垂直对齐
			ui.Box().Style(style.Width(sz(14)), style.Height(sz(14)), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				if hasChildren {
					chev := iconChevron
					if *open {
						chev = iconDown
					}
					ui.Icon(chev).Style(style.FontSize(fsSmall), style.TextColor(func() style.Color {
						if headHovered.Get() {
							return style.Palette.TextMuted
						}
						return p.faint
					}))
				}
			})
			sessionTileWithBadges(smallIcon(), false, false, hasLark, ringBg, func() ui.Element {
				return a.roleAvatar(r, smallIcon())
			})
			ui.Text(r.Name).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			ui.Show(func() bool { return !showActions() }, func() {
				// 静止折叠态右侧仅呈现真正需要关注的动态信号（待确认 / 工作中 / 未读数）
				if !*open {
					if st.questions > 0 {
						statusGlyph(agent.StatusWaiting, fsSmall)
					} else if st.active > 0 {
						statusGlyph(agent.StatusWorking, fsSmall)
					}
					if st.unread > 0 {
						unreadBadge(st.unread).Tooltip(m.DiscUnreadTip(st.unread))
					}
				}
			})
		})
		toggle.OnClick(func() {
			if hasChildren {
				*open = !*open
				if !*open {
					delete(a.botHotPinned, r.ID)
				}
			} else {
				a.createBotChat(r.ID, "")
			}
			a.markDirty()
		})

		ui.Show(showActions, func() {
			// 悬停或菜单展开时无缝显露「+ 新建并行会话」与「··· 更多」
			plusHovered := ui.NewSignal(false)
			plus := ui.Box().Key("bot-sb-new-"+r.ID).Style(
				style.Width(miniBox()), style.Height(miniBox()), style.Radius(rSmall),
				style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
				style.Background(style.Transparent),
				style.Hover(style.Background(p.fill)),
				hoverColorTransition,
			).Label(m.BotsNewParallelChat()).Tooltip(m.BotsNewParallelChat()).Role(ui.RoleButton).Focusable()
			plus.OnHover(func(in bool) { plusHovered.Set(in) })
			pressable(plus)
			plus.Children(func() {
				ui.Icon(iconPlus).Style(style.FontSize(fsSmall), style.TextColor(func() style.Color {
					if plusHovered.Get() {
						return style.Palette.Text
					}
					return style.Palette.TextMuted
				}))
			})
			if len(a.workspaces) > 0 {
				plusSt := menuStateByKey(plus, plusMenuKey)
				plus.OnClick(func() {
					plusSt.open = !plusSt.open
					plusSt.reset()
				})
				menuAt(plus, plusSt, func(pm *popMenu) {
					a.populateBotWorkspaceMenu(pm, m, "", r.DefaultWorkspaceID, true, func(wsID string) {
						a.createBotChat(r.ID, wsID)
					})
				})
				plusSt.onClose = func() { setBotMenuOpen(plusMenuKey, plusMenuOpen, false) }
				ui.Watch(func() bool { return plusSt.openGenSig.Get() != 0 }, func(v, prev bool) {
					if v == prev {
						return
					}
					setBotMenuOpen(plusMenuKey, plusMenuOpen, v)
				})
			} else {
				plus.OnClick(func() {
					a.createBotChat(r.ID, "")
					a.markDirty()
				})
			}

			more := pressable(iconButtonSized(iconMore, m.DiscMore(), miniBox(), fsSmall)).Key("bot-sb-more-" + r.ID)
			moreSt := menuStateByKey(more, moreMenuKey)
			more.OnClick(func() {
				moreSt.open = !moreSt.open
				moreSt.reset()
			})
			menuAt(more, moreSt, func(pm *popMenu) {
				a.buildBotContextMenu(pm, m, r)
			})
			moreSt.onClose = func() { setBotMenuOpen(moreMenuKey, moreMenuOpen, false) }
			ui.Watch(func() bool { return moreSt.openGenSig.Get() != 0 }, func(v, prev bool) {
				if v == prev {
					return
				}
				setBotMenuOpen(moreMenuKey, moreMenuOpen, v)
			})
		})
	})
	contextMenu(head, func(pm *popMenu) {
		a.buildBotContextMenu(pm, m, r)
	})

	if !hasChildren {
		return
	}
	target := float32(0)
	if *open {
		target = 1
	}
	collapsible(target, func() {
		// 左侧 1px 竖向树引导线垂直对准折叠槽中线，右侧与分组头 navPad 对齐，同时释放标题与预览宽度
		ui.Column().Style(style.Gap(2), style.Margin(2, 2, 4, sz(botTreeGuideLeft)), style.Padding(0, 0, 0, 8), style.BorderColor(p.line), style.BorderWidth(0, 0, 0, hairline)).Children(func() {
			primaryKey := botPrimaryChatKey(chats, r.Name)
			for _, s := range chats {
				a.botChatSubRow(m, r, s, curKey == s.Key, primaryKey)
			}
			for _, gs := range groups {
				a.botLarkSubRow(m, gs, curKey == gs.Key)
			}
		})
	})
}

// botStandbyDrawer 渲染底部「其他 N 个机器人」折叠抽屉：收起时以叠放小头像预告，
// 展开后以 2 列紧凑卡片呈现，已有会话点即置入活跃区并打开，无会话点即选项目发起对话。
func (a *app) botStandbyDrawer(m locales.Messages, standby []store.Bot, roleChats, roleGroups map[string][]discSummary) {
	ui.Column().Key("bot-standby-sec").Children(func() {
		a.botStandbyDrawerInner(m, standby, roleChats, roleGroups)
	})
}

func (a *app) botStandbyDrawerInner(m locales.Messages, standby []store.Bot, roleChats, roleGroups map[string][]discSummary) {
	c := ui.Current()
	p := colors(currentTheme(c))
	open := a.botDrawerOpenPtr()

	ringBg := p.wash.Over(p.side)
	bar := ui.Row().Key("bot-standby-drawer").Style(
		style.Margin(6, navPad, 2, navPad), style.Padding(6, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center),
		style.Background(p.wash), style.BorderWidth(hairline), style.BorderColor(p.line),
		style.Hover(style.Background(p.fill)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(m.BotsSidebarOtherDrawer(len(standby))).Focusable()
	bar.Children(func() {
		a.botDrawerAvatarStack(standby, ringBg)
		ui.Text(m.BotsSidebarOtherDrawer(len(standby))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		chev := iconChevron
		if *open {
			chev = iconDown
		}
		ui.Icon(chev).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
	})
	bar.OnClick(func() {
		*open = !*open
		a.markDirty()
	})

	target := float32(0)
	if *open {
		target = 1
	}
	collapsible(target, func() {
		ui.Column().Style(style.Gap(4), style.Margin(4, navPad, 4, navPad)).Children(func() {
			for i := 0; i < len(standby); i += 2 {
				ui.Row().Style(style.Gap(6), style.Align(style.Stretch)).Children(func() {
					a.botStandbyCard(m, standby[i], roleChats[standby[i].ID], roleGroups[standby[i].ID])
					if i+1 < len(standby) {
						a.botStandbyCard(m, standby[i+1], roleChats[standby[i+1].ID], roleGroups[standby[i+1].ID])
					} else {
						ui.Box().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0))
					}
				})
			}
		})
	})
}

// botDrawerAvatarStack 绘制抽屉条左侧最多 4 个叠放圆形机器人小头像（带抠边外圈）。
func (a *app) botDrawerAvatarStack(roles []store.Bot, ringBg style.Color) {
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
	ui.Box().Style(style.Width(stackW), style.Height(outer), style.NoShrink(true)).Children(func() {
		for i := range shown {
			r := roles[i]
			ui.Box().Key(fmt.Sprint("bds-", i, "-", r.ID)).Style(style.Position(style.Absolute), style.Top(0), style.Left(float32(i)*step), style.Width(outer), style.Height(outer), style.Radius(full(outer)), style.Background(ringBg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				a.roleAvatarView(nil, r.Avatar, r.ID, r.Name, r.Color, tileSz, &ringBg)
			})
		}
	})
}

func (a *app) botStandbyCard(m locales.Messages, r store.Bot, chats, groups []discSummary) {
	c := ui.Current()
	p := colors(currentTheme(c))
	totalChats := len(chats) + len(groups)
	hasLark := a.roleHasLarkDM(r.ID) || len(groups) > 0
	tip := a.botSidebarTooltip(m, r, hasLark)

	ringBg := p.wash.Over(p.side)
	card := ui.Row().Key("bot-drawer-card-"+r.ID).Style(
		style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0),
		style.Padding(6, 8), style.Gap(6), style.Radius(rSmall), style.Align(style.Center),
		style.Background(p.wash), style.BorderWidth(hairline), style.BorderColor(style.Transparent),
		style.Hover(style.Background(p.fill), style.BorderColor(p.line)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(r.Name).Tooltip(tip).Focusable()
	card.Children(func() {
		sessionTileWithBadges(smallIcon(), false, false, hasLark, ringBg, func() ui.Element {
			return a.roleAvatar(r, smallIcon())
		})
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(r.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.MinWidth(0))
			sub := m.BotsSidebarClickToStart()
			if totalChats > 0 {
				sub = m.BotsSidebarChatCount(totalChats)
			}
			ui.Text(sub).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.SingleLine(true), style.MinWidth(0))
		})
	})

	if totalChats > 0 {
		card.OnClick(func() {
			a.pinHotBot(r.ID)
			*a.botTreeOpenPtr(r.ID) = true
			if len(chats) > 0 {
				a.openDiscTab(chats[0].Key)
			} else if len(groups) > 0 {
				a.openDiscTab(groups[0].Key)
			}
			a.markDirty()
		})
	} else if len(a.workspaces) > 0 {
		menuButton(card, func(pm *popMenu) {
			a.populateBotWorkspaceMenu(pm, m, "", r.DefaultWorkspaceID, true, func(wsID string) {
				a.createBotChat(r.ID, wsID)
			})
		})
	} else {
		card.OnClick(func() {
			a.createBotChat(r.ID, "")
			a.markDirty()
		})
	}

	contextMenu(card, func(pm *popMenu) {
		a.buildBotContextMenu(pm, m, r)
	})
}

// botPrimaryChatKey 与服务端 EarliestBotChatKey 对齐：先找出全部活跃会话里最早创建的一条，
// 仅当该最早会话仍使用默认标题（空或与机器人同名）时返回其 key，避免新建并行会话误顶替为「主聊天」。
func botPrimaryChatKey(chats []discSummary, botName string) string {
	if len(chats) == 0 {
		return ""
	}
	earliest := chats[len(chats)-1]
	for i := len(chats) - 2; i >= 0; i-- {
		c := chats[i]
		if !c.CreatedAt.IsZero() && (earliest.CreatedAt.IsZero() || c.CreatedAt.Before(earliest.CreatedAt)) {
			earliest = c
		}
	}
	t := strings.TrimSpace(earliest.Title)
	if t != "" && t != strings.TrimSpace(botName) {
		return ""
	}
	return earliest.Key
}

// orderBotChatsPrimaryFirst 将「主聊天」置顶为机器人名下第一条，其余并行会话保持原有最近活跃倒序。
func orderBotChatsPrimaryFirst(chats []discSummary, primaryKey string) []discSummary {
	if primaryKey == "" || len(chats) <= 1 || chats[0].Key == primaryKey {
		return chats
	}
	idx := -1
	for i := 1; i < len(chats); i++ {
		if chats[i].Key == primaryKey {
			idx = i
			break
		}
	}
	if idx < 0 {
		return chats
	}
	out := make([]discSummary, 0, len(chats))
	out = append(out, chats[idx])
	out = append(out, chats[:idx]...)
	out = append(out, chats[idx+1:]...)
	return out
}

// botChatDisplayTitle 将机器人名下未单独起名的首个默认会话显示为「主聊天」，
// 避免子树里重复出现机器人名；其余尚未发消息的新建并行会话显示为「新会话」。
func botChatDisplayTitle(m locales.Messages, botName string, s discSummary, primaryKey string) string {
	t := strings.TrimSpace(s.Title)
	if t != "" && t != strings.TrimSpace(botName) {
		return t
	}
	if primaryKey != "" && s.Key == primaryKey {
		return m.BotsMainChat()
	}
	return m.BotsUntitledChat()
}

// botChatSubRow 渲染机器人子树下的单条并行 1:1 会话：展示标题、最新预览与状态灯，工作项目收进悬停提示与右键菜单。
func (a *app) botChatSubRow(m locales.Messages, r store.Bot, s discSummary, selected bool, primaryKey string) {
	c := ui.Current()
	p := colors(currentTheme(c))
	c.After(30*time.Second, a.markDirty)
	unread := a.discUnread(s)
	wsLabel := a.botChatWorkspaceDisplay(m, s)
	displayTitle := botChatDisplayTitle(m, r.Name, s, primaryKey)

	row := ui.Column().Key("bot-chat-"+s.Key).Style(style.Padding(6, 8), style.Gap(4), style.Radius(rSmall), style.Align(style.Stretch)).Role(ui.RoleButton).Label(displayTitle).Focusable()
	if wsLabel != "" {
		row.Tooltip(wsLabel)
	}
	selectedBg(row, selected)
	row.Children(func() {
		// 第一行：渠道图标 + 会话标题 + 未读/状态灯/耗时
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			if s.Lark {
				larkIcon(smallIcon()-2, m.BotsLarkDmBadge())
			} else {
				ui.Icon(iconDiscussion).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			}
			title := ui.Text(displayTitle).Style(style.FontSize(fsBody), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			if selected {
				title.Style(style.FontWeight(style.Weight(fwMedium)))
			}
			if unread > 0 {
				unreadBadge(unread).Tooltip(m.DiscUnreadTip(unread))
			}
			switch {
			case s.Questions > 0:
				statusGlyph(agent.StatusWaiting, fsSmall)
			case s.Active > 0:
				statusGlyph(agent.StatusWorking, fsSmall)
			default:
				at := s.CreatedAt
				if s.Last != nil {
					at = s.Last.CreatedAt
				}
				if !at.IsZero() {
					ui.Text(elapsed(m, at)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(p.faint), style.SingleLine(true), style.NoShrink(true))
				}
			}
		})
		// 第二行：与标题左缘对齐的纯消息预览（1:1 机器人子树下不再重复机器人名前缀与项目标签）
		ui.Row().Style(style.Gap(6), style.Padding(0, 0, 0, sz(botChatSubTextIndent)), style.Align(style.Center)).Children(func() {
			sub, subColor := "", p.faint
			switch {
			case s.Questions > 0:
				sub, subColor = m.DiscQuestionsWaiting(s.Questions), p.honey
			case s.Last != nil:
				sub = discPreviewBody(*s.Last)
			default:
				sub = m.DiscNoMessages()
			}
			ui.Text(sub).Style(style.FontSize(fsSmall), style.TextColor(subColor), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		})
	})
	row.OnClick(func() {
		a.openDiscTab(s.Key)
		a.markDirty()
	})
	contextMenu(row, func(pm *popMenu) {
		if pm.Item(m.DiscEditEllipsis()).Icon(iconPencil).Chosen() {
			a.openDiscTab(s.Key)
			a.disc.edit = discEditForm{open: true, title: s.Title, desc: s.Description, ws: a.wsLabel(s.WorkspaceID)}
			a.markDirty()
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
		row.ScrollIntoView(ui.ScrollIntoViewOptions{})
		a.revealSel = false
	}
}

func (a *app) botLarkSubRow(m locales.Messages, s discSummary, selected bool) {
	c := ui.Current()
	p := colors(currentTheme(c))
	unread := a.discUnread(s)
	row := ui.Row().Key("bot-lark-sub-"+s.Key).Style(style.Padding(6, 8), style.Gap(6), style.Radius(rSmall), style.Align(style.Center)).Role(ui.RoleButton).Label(s.Title).Focusable()
	selectedBg(row, selected)
	row.Children(func() {
		larkIcon(smallIcon()-2, m.BotsLarkGroupBadge())
		fg := style.Palette.TextMuted
		if selected {
			fg = style.Palette.Text
		}
		ui.Text(s.Title).Style(style.FontSize(fsBody), style.TextColor(fg), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		if unread > 0 {
			unreadBadge(unread).Tooltip(m.DiscUnreadTip(unread))
		}
		switch {
		case s.Questions > 0:
			statusGlyph(agent.StatusWaiting, fsSmall)
		case s.Active > 0:
			statusGlyph(agent.StatusWorking, fsSmall)
		default:
			at := s.CreatedAt
			if s.Last != nil {
				at = s.Last.CreatedAt
			}
			if !at.IsZero() {
				ui.Text(elapsed(m, at)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(p.faint), style.SingleLine(true), style.NoShrink(true))
			}
		}
	})
	row.OnClick(func() {
		a.openDiscTab(s.Key)
		a.markDirty()
	})
	contextMenu(row, func(pm *popMenu) {
		if pm.Item(m.GroupChatOpen()).Icon(iconDiscussion).Chosen() {
			a.openDiscTab(s.Key)
			a.markDirty()
		}
		if !s.Mirror {
			pm.Separator()
			if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
				a.askArchiveSummary(m, s)
			}
		}
	})
	if a.revealSel && selected {
		row.ScrollIntoView(ui.ScrollIntoViewOptions{})
		a.revealSel = false
	}
}

func (a *app) groupChatSidebarRow(m locales.Messages, s discSummary, selected bool) {
	c := ui.Current()
	p := colors(currentTheme(c))
	c.After(30*time.Second, a.markDirty)
	unread := a.discUnread(s)
	archived := s.Status == "archived"
	row := ui.Column().Key("gc-"+s.Key).Style(style.Padding(8, navPad), style.Gap(4), style.Radius(rControl), style.Align(style.Stretch)).Role(ui.RoleButton).Label(s.Title).Focusable()
	_, ringBg := sidebarCardColor(row, selected)
	selectedBg(row, selected)
	row.Children(func() {
		// 第一行：标题 + 未读胶囊 + 等宽耗时
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			title := ui.Text(s.Title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			if archived {
				title.Style(style.TextColor(style.Palette.TextMuted))
			}
			if unread > 0 {
				unreadBadge(unread).Tooltip(m.DiscUnreadTip(unread))
			}
			at := s.CreatedAt
			if s.Last != nil {
				at = s.Last.CreatedAt
			}
			if !at.IsZero() {
				ui.Text(elapsed(m, at)).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))
			}
		})
		// 第二行：优先判断待办提醒，未命中时再计算最近一条消息预览，避免无谓扫描长消息体
		sub, subColor := "", style.Palette.TextMuted
		switch {
		case a.discMentioned(s):
			sub, subColor = m.DiscMentionedYou(), style.Palette.Accent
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
		ui.Text(sub).Style(style.FontSize(fsSmall), style.TextColor(subColor), style.SingleLine(true), style.MinWidth(0))
		// 第三行：Orca 风格叠放成员/角色头像组 + 来源项目/飞书标签 + 右侧实时状态图形
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
			a.memberAvatarStack(s.MemberList, s.Members, ringBg)
			origin := ""
			if s.Mirror {
				origin = m.CollabHostedBy(s.ProjectName)
			} else if s.ProjectName != "" {
				origin = a.projectTitle(m, project{ID: s.ProjectID, Name: s.ProjectName})
			}
			if origin != "" {
				ui.Text(origin).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
			}
			if s.Lark {
				larkIcon(smallIcon(), m.GroupChatLarkBadge())
			}
			if s.Shared {
				ui.Icon(iconShare).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.NoShrink(true)).Tooltip(m.CollabSharedBadge())
			}
			ui.Spacer()
			switch {
			case s.Questions > 0:
				statusGlyph(agent.StatusWaiting, fsSmall)
			case s.Active > 0:
				statusGlyph(agent.StatusWorking, fsSmall)
			case archived:
				ui.Icon(iconArchive).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.NoShrink(true))
			}
		})
	})
	row.OnClick(func() {
		a.openDiscTab(s.Key)
		a.markDirty()
	})
	contextMenu(row, func(pm *popMenu) {
		if pm.Item(m.GroupChatOpen()).Icon(iconDiscussion).Chosen() {
			a.openDiscTab(s.Key)
			a.markDirty()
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
		row.ScrollIntoView(ui.ScrollIntoViewOptions{})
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
func (a *app) groupChatPage(roomKey string) {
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
			a.filesTick(discWS)
		} else {
			a.pollReposBackground(discWS)
		}
	}
	a.discContentBody(d, discWS, roomKey)
}

// --- 工作区侧栏默认折叠群聊后台终端 + 终端顶部回跳条 ---

// workspaceSessionRows 在工作区侧栏仅列出常规会话（含用户手动置顶的终端）；
// 机器人后台 worker 终端已收口到机器人会话页内以 Tab 方式查看，不再在项目侧栏重复暴露。
func (a *app) workspaceSessionRows(w workspace, sessions []terminalInfo, links *remoteLinks) {
	regular, _ := splitWorkspaceSessions(sessions)
	a.sessionRows(w, regular, links)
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

// discTerminalBar 在群聊后台 worker 终端顶部显示轻量托管提示条与一键「打开群聊」按钮。
func (a *app) discTerminalBar(_ *workspace, term terminalInfo) {
	c := ui.Current()
	if term.DiscussionID == "" {
		return
	}
	p, m := colors(c.Theme()), L()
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
	ui.Row().Key("disc-hosted-bar-"+term.ID).Style(style.Height(sz(36)), style.NoShrink(true), style.Padding(0, 12, 0, 16), style.Gap(8), style.Align(style.Center), style.Background(p.band), style.BorderColor(p.line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
		ui.Icon(iconRole).Style(style.FontSize(fsBody), style.TextColor(style.Palette.Accent), style.NoShrink(true))
		ui.Text(msg).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
		ui.Spacer()
		// 讨论资源归属本机，远端 worker 终端只展示托管信息，不提供跨主机回跳按钮。
		if a == a.windowOwner() {
			pressable(compactButton(m.GroupChatOpen())).OnClick(func() {
				a.openDiscussion(term.DiscussionID)
				a.markDirty()
			})
		}
	})
}
