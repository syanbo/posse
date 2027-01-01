package app

import (
	"cmp"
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
	a.openDiscRoom(roomKey, true)
}

func (a *app) openDiscRoom(roomKey string, preferChatTab bool) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	wasLocal := owner.views == nil || owner.views.active.Load() == owner
	if owner.views != nil {
		if owner.host != nil {
			owner.host.prepareLocalReturn()
		}
		owner.views.activate(localHostID)
	}
	tabKey := discTabKey(roomKey)
	alreadyHere := wasLocal && owner.selected == tabKey && owner.disc.sel == roomKey
	if curW := owner.workspace(owner.selected); curW != nil && curW.ID != chatVirtualID {
		owner.lastWS = curW.ID
		owner.blurVisibleWebView(curW, tabKey)
	}
	owner.selected, owner.revealSel, owner.revealKeepWS = tabKey, true, ""
	sidebarChanged := false
	if !*owner.groupChatsOpenPtr() {
		owner.setGroupChatsOpen(true)
		sidebarChanged = true
	}
	s := owner.discussion(roomKey)
	if s != nil {
		if s.BotID != "" {
			if p := owner.botTreeOpenPtr(s.BotID); !*p {
				*p = true
				sidebarChanged = true
			}
		} else if ownerID := owner.larkSessionOwnerBotID(*s); ownerID != "" {
			if p := owner.botTreeOpenPtr(ownerID); !*p {
				*p = true
				sidebarChanged = true
			}
		}
	}
	hasAttention := s != nil && (owner.discUnread(*s) > 0 || discWaitingCount(*s) > 0)
	st := owner.disc.tabStates[roomKey]
	if alreadyHere && !sidebarChanged {
		if st != nil && st.active != "" {
			// 无未读时保持子 Tab 原状避免误关活跃终端；有未读或待处理时切回主「对话」Tab 让用户立刻看到并消未读。
			if preferChatTab && hasAttention {
				owner.setDiscActiveTab(st, "")
				owner.disc.focusInput = roomKey
				owner.markDirty()
			}
			return
		}
		// 已在主「对话」Tab 且消息列表已挂载但滚离底部/处于历史页时，点击侧栏行回到最新底部并推进已读。
		if preferChatTab {
			if d := owner.disc.d; d != nil && d.key == roomKey && d.listReady {
				switch {
				case d.moreAfter:
					owner.jumpLatest()
				case !d.follow:
					owner.disc.stickBottom()
					owner.markDiscDirty()
				case hasAttention:
					owner.disc.stickBottom()
					owner.disc.uiRev++
					owner.markDiscDirty()
				}
			}
		}
		if owner.disc.inputFocusedKey != roomKey {
			owner.disc.focusInput = roomKey
			owner.markDiscDirty()
		}
		return
	}
	// 从别处切进该机器人会话时（非直接打开子终端），默认回到主「对话」Tab，防止停在旧子 Tab 导致未读消不掉。
	if preferChatTab && st != nil && st.active != "" {
		owner.setDiscActiveTab(st, "")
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
	if ds := a.disc.dockStates[roomKey]; ds != nil {
		ds.cancelTimers()
		delete(a.disc.dockStates, roomKey)
	}
	if a.selected == discTabKey(roomKey) {
		a.closeBoard()
	}
	if a.disc.sel != roomKey {
		delete(a.disc.details, roomKey)
	}
}

// activateLocalOwnerView 将窗口从远端主机视图切回本机宿主，确保本机讨论任务跳转、终端切入与内置预览生效。
func (a *app) activateLocalOwnerView() *app {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if owner.views != nil && (owner.views.active.Load() != owner || owner.views.target != owner) {
		if owner.host != nil {
			owner.host.prepareLocalReturn()
		}
		owner.views.activate(localHostID)
	}
	return owner
}

// openDiscWorkerTerminal 从群聊/机器人会话点「打开终端」时：
// 若当前正在会话页内，直接在该会话的顶部 Tab 栏中打开并切入对应终端 Tab（不跳离当前会话）；
// 否则退回工作区打开终端，保持跨入口兼容。
func (a *app) openDiscWorkerTerminal(workspaceID, terminalID string) {
	owner := a.activateLocalOwnerView()
	if roomKey := owner.activeDiscKey(); roomKey != "" {
		owner.openDiscTabTerm(roomKey, workspaceID, terminalID)
		owner.markDirty()
		return
	}
	owner.openTerminal(workspaceID, terminalID)
	owner.markDirty()
}

// --- 工作区侧栏「群聊」置顶分组 ---

// sidebarMiniPlusButton 渲染侧栏分组头与机器人行统一的 miniBox 加号按钮。
func sidebarMiniPlusButton(key, label string, hoverBg style.Color) ui.Element {
	hovered := ui.NewSignal(false)
	btn := ui.Box().Key(key).Style(
		style.Width(miniBox()), style.Height(miniBox()), style.Radius(rSmall),
		style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		style.Background(style.Transparent), style.Hover(style.Background(hoverBg)), hoverColorTransition,
	).Label(label).Tooltip(label).Role(ui.RoleButton).Focusable()
	btn.OnHover(func(in bool) { hovered.Set(in) })
	pressable(btn)
	btn.Children(func() {
		ui.Icon(iconPlus).Style(style.FontSize(fsSmall), style.TextColor(func() style.Color {
			if hovered.Get() {
				return style.Palette.Text
			}
			return style.Palette.TextMuted
		}))
	})
	return btn
}

func (a *app) groupChatsSidebar() bool {
	// 群聊属于本机模块，切到远端 SSH 主机时不混入远端项目侧栏
	if a.remoteHost() {
		return false
	}
	t, p := curPalette()
	m := L()
	// 即使「机器人」分组处于收起态，也提前拉取全局机器人列表，避免冷启动时任务终端先落到工作区或折叠计数漏算。
	if a.loaded {
		a.ensureRolesLoaded()
		if wait := a.rolesRetryWait(); wait > 0 {
			ui.OnCleanup(afterUI(wait, a.markDirty))
		}
	}
	open := a.groupChatsOpenPtr()
	questions, unread := a.discCounts()
	discToggled := false

	trailing := func() {
		if questions > 0 {
			if *open {
				// 展开态同样在「机器人」分组头保留轻量黄色待处理计数，无需逐行扫视即可发现待审批/提问。
				ui.Row().Key("groupchats-waiting").Style(
					style.Gap(4), style.Padding(2, 6), style.Radius(rSmall),
					style.Background(soft(t, p.honey)), style.Align(style.Center), style.NoShrink(true),
				).Tooltip(m.TermStatusWaiting()).Children(func() {
					statusGlyph(agent.StatusWaiting, fsSmall)
					smallText(fmt.Sprint(questions), p.honey, style.FontWeight(style.Weight(fwBold)), style.FontFeatures("tnum"), style.SingleLine(true))
				})
			} else {
				statusGlyph(agent.StatusWaiting, fsSmall)
			}
		} else if !*open && unread > 0 {
			mutedText(fmt.Sprint(unread), style.FontFeatures("tnum"), style.SingleLine(true))
		}
		// 与草稿行的「+ / 折叠箭头」同尺寸（miniBox + fsSmall）同间距（Gap 4），让两行加号像素对齐
		ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			sidebarMiniPlusButton("groupchat-plus", m.BotsNew(), p.wash).OnClick(func() {
				a.openRolesWindowNewBot()
				a.markDirty()
			})
			a.navDisclosureOn("groupchats", open, m.GroupChatShow(), m.GroupChatHide(), func(next bool) {
				discToggled = true
				afterUI(0, func() { discToggled = false })
				a.setGroupChatsOpen(next)
				a.markDirty()
			})
		})
	}

	// 与草稿/项目分组一致，头部和折叠体包在无 Gap 容器里、顶距放进折叠体内，避免收起卸载时产生 2px 跳变
	ui.Column().Key("groupchats-sec").Style(style.NoShrink(true)).Children(func() {
		// 头部行用 RoleGroup 容器，避免外层 RoleButton 吞掉子按钮，确保右侧「+ 新建机器人」与折叠箭头在无障碍树中独立可定位
		head := ui.Row().Key("groupchats-head").Style(style.Height(sz(32)), style.Padding(0, navPad), style.Gap(8), style.Radius(rControl), style.NoShrink(true), style.Align(style.Center)).
			Label(m.GroupChatTitle()).Role(ui.RoleGroup)
		selectedBg(head, false)
		toggleOpen := func() {
			if discToggled {
				discToggled = false
				return
			}
			a.setGroupChatsOpen(!*open)
			a.markDirty()
		}
		head.Children(func() {
			toggle := ui.Row().Key("groupchats-toggle").Style(style.Grow(1), style.Shrink(1), style.Gap(8), style.Align(style.Center), style.MinWidth(0)).
				Role(ui.RoleButton).Focusable()
			toggle.Children(func() {
				styledIcon(iconRole, iconSize, style.Palette.Accent)
				bodyText(m.GroupChatTitle(), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
			})
			toggle.OnClick(toggleOpen)
			trailing()
		})
		head.OnClick(toggleOpen)

		a.collapsible("groupchats", *open, 180*time.Millisecond, func() {
			if a.loaded {
				a.ensureLarkLoaded()
				if wait := a.larkRetryWait(); wait > 0 {
					ui.OnCleanup(afterUI(wait, a.markDirty))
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
				if s.Status == "archived" || !s.Lark || usedDisc[s.Key] {
					continue
				}
				if matchedBotID := a.larkSessionOwnerBotID(s); matchedBotID != "" {
					roleGroups[matchedBotID] = append(roleGroups[matchedBotID], s)
					usedDisc[s.Key] = true
				}
			}
			var orphanLark []discSummary
			for _, s := range a.disc.list {
				if s.Status == "archived" || !s.Lark || usedDisc[s.Key] {
					continue
				}
				orphanLark = append(orphanLark, s)
			}

			roleTasks := a.botTaskItemsByRole()

			ui.Column().Style(style.Gap(2), style.Padding(2, 0, 2, 0)).Children(func() {
				if len(roles) == 0 && len(orphanLark) == 0 {
					ui.Row().Style(style.Height(sz(28)), style.Padding(0, navPad, 0, navIndent+navPad), style.Align(style.Center), style.Gap(8)).Children(func() {
						smallText(m.GroupChatEmpty(), p.faint, style.SingleLine(true))
						ui.Spacer()
						pressable(textButton(m.BotsNew())).OnClick(func() { a.openRolesWindowNewBot(); a.markDirty() })
					})
					return
				}
				for _, r := range roles {
					a.botTreeSection(m, r, roleChats[r.ID], roleGroups[r.ID], roleTasks[r.ID], curKey)
				}
				if len(orphanLark) > 0 && len(roles) > 0 {
					// 与上方展开的机器人子树拉开边界，避免无折叠箭头的独立飞书群在视觉上误像最后一个机器人的子项
					hline().Style(style.Margin(4, navPad))
				}
				for _, os := range orphanLark {
					a.groupChatSidebarRow(m, os, curKey == os.Key)
				}
			})
		}, style.Padding(2, 0, 0, 0))
	})
	return true
}

// botDisclosureSlotWidth 返回机器人行左侧折叠槽宽度，与顶层「机器人」分组头图标及字号缩放保持中线对齐。
func botDisclosureSlotWidth() float32 { return max(iconSize, sz(14)) }

// botTreeGuideLeft 返回机器人展开子树左侧 hairline 竖向引导线的左边缘偏移（线中线对齐左侧折叠槽中线）。
func botTreeGuideLeft() float32 { return navPad + botDisclosureSlotWidth()/2 - hairline/2 }

// larkSessionOwnerBotID 反查飞书会话（单聊或群聊）归属的存活全局机器人 ID：
//  1. 优先按 s.LarkBotID 匹配飞书应用配置：个人分身（UserMode）仅采纳显式群覆写 TargetBotID，
//     普通机器人应用通过 EffectiveForChat 合并按群覆写与应用默认 TargetBotID；
//  2. 若配置侧未指定或指向的机器人已被删除，回退到会话成员列表中首个存活的全局机器人。
func (a *app) larkSessionOwnerBotID(s discSummary) string {
	if !s.Lark {
		return ""
	}
	if s.LarkBotID != "" {
		for _, b := range a.lark.bots {
			if b.ID != s.LarkBotID {
				continue
			}
			var cand string
			if b.IsUserMode() {
				if ov, ok := b.ChatOverrideOf(s.LarkChatID); ok {
					cand = ov.TargetBotID
				}
			} else if s.LarkChatType == "task" {
				eff := b.EffectiveForTask(true)
				cand = eff.TargetBotID
			} else {
				eff, _ := b.EffectiveForChat(s.LarkChatID)
				cand = eff.TargetBotID
			}
			if cand != "" && a.findGlobalRole(cand) != nil {
				return cand
			}
			break
		}
	}
	for _, mb := range s.MemberList {
		if mb.BotID != "" && a.findGlobalRole(mb.BotID) != nil {
			return mb.BotID
		}
	}
	return ""
}

// botTaskItem 描述归属到某个机器人侧栏子树下展示的运行中任务终端。
type botTaskItem struct {
	ws   workspace
	term terminalInfo
	task *taskInfo
}

// botTaskOwnerID 返回应聚合到「机器人」侧栏对应机器人子树下展示的任务终端的机器人 ID：
// 仅在本地视角生效，匹配运行中、非讨论宿主、未手动置顶、关联了任务且目标机器人仍存活的终端。
func (a *app) botTaskOwnerID(t terminalInfo) string {
	if a.remoteHost() || !t.Running || t.DiscussionID != "" || t.Pinned || t.BotID == "" {
		return ""
	}
	if a.taskByWorker(t.ID) == nil {
		return ""
	}
	if a.findGlobalRole(t.BotID) == nil {
		return ""
	}
	return t.BotID
}

// botTaskItemsByRole 按目标机器人汇总所有应展示在「机器人」侧栏中的运行中任务终端，按创建时间倒序排。
func (a *app) botTaskItemsByRole() map[string][]botTaskItem {
	if a.remoteHost() || len(a.tasks) == 0 {
		return nil
	}
	var out map[string][]botTaskItem
	for _, w := range a.workspaces {
		for _, t := range w.Terminals {
			botID := a.botTaskOwnerID(t)
			if botID == "" {
				continue
			}
			if out == nil {
				out = map[string][]botTaskItem{}
			}
			out[botID] = append(out[botID], botTaskItem{ws: w, term: t, task: a.taskByWorker(t.ID)})
		}
	}
	for botID, items := range out {
		slices.SortFunc(items, func(x, y botTaskItem) int {
			if !x.term.CreatedAt.Equal(y.term.CreatedAt) {
				if x.term.CreatedAt.After(y.term.CreatedAt) {
					return -1
				}
				return 1
			}
			return cmp.Compare(x.term.ID, y.term.ID)
		})
		out[botID] = items
	}
	return out
}

// excludeBotTaskSessions 过滤已聚合到「机器人」侧栏展示的任务终端，避免在项目工作区侧栏重复出现。
func (a *app) excludeBotTaskSessions(sessions []terminalInfo) []terminalInfo {
	if len(sessions) == 0 || a.remoteHost() || len(a.tasks) == 0 {
		return sessions
	}
	var out []terminalInfo
	for i, t := range sessions {
		if a.botTaskOwnerID(t) == "" {
			if out != nil {
				out = append(out, t)
			}
			continue
		}
		if out == nil {
			out = make([]terminalInfo, i, len(sessions)-1)
			copy(out, sessions[:i])
		}
	}
	if out == nil {
		return sessions
	}
	return out
}

// workspaceSidebarSessions 返回应在项目/草稿工作区侧栏列出的会话（排除讨论后台终端与已聚合到机器人名下的任务终端）。
func (a *app) workspaceSidebarSessions(ts []terminalInfo) []terminalInfo {
	return a.excludeBotTaskSessions(sidebarSessions(ts))
}

// viewingBotTaskTerminal 报告当前窗口焦点是否正停在归属到「机器人」侧栏展示的任务终端上。
func (a *app) viewingBotTaskTerminal(w *workspace) bool {
	if w == nil || a.selected != w.ID || a.activeDiscKey() != "" {
		return false
	}
	if a.previewingParked(w) != nil && a.parkedPreviewFocused(w) {
		return false
	}
	if a.filesActive(w) {
		return false
	}
	cur := a.currentTerminal(w)
	return cur != nil && a.botTaskOwnerID(*cur) != ""
}

// botSidebarStats 汇总单个机器人在侧栏展示所需的未读与活跃状态。
type botSidebarStats struct {
	unread      int
	questions   int
	active      int
	hasChildren bool
}

func (a *app) computeBotSidebarStats(chats, groups []discSummary) botSidebarStats {
	var st botSidebarStats
	st.hasChildren = len(chats) > 0 || len(groups) > 0
	accum := func(s discSummary) {
		st.unread += a.discUnread(s)
		st.questions += discWaitingCount(s)
		st.active += s.Active
	}
	for _, s := range chats {
		accum(s)
	}
	for _, s := range groups {
		accum(s)
	}
	return st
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
	if archived := a.botArchivedSummaries(r); len(archived) > 0 {
		pm.Separator()
		cnt := fmt.Sprint(len(archived))
		it := pm.Item(m.BotsArchivedChatsMenu()).Icon(iconArchive).Tail(func() {
			smallText(cnt, style.Palette.TextMuted, style.FontFeatures("tnum"), style.NoShrink(true))
		})
		if it.Chosen() {
			a.openBotArchivedHistory(r)
		}
	}
	pm.Separator()
	if pm.Item(m.BotsManageMenu()).Icon(iconRole).Chosen() {
		a.openRolesWindowToRole(r.ID)
	}
	if pm.Item(m.BotsShareMenu()).Icon(iconExport).Chosen() {
		a.openRolesWindowExportBot(r.ID)
	}
}

// discUnreadCount 以与侧栏「草稿 / 项目」行尾数量一致的纯等宽次要文字样式渲染未读数。
func discUnreadCount(m locales.Messages, n int) ui.Element {
	return mutedText(fmt.Sprint(n), style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true)).Tooltip(m.DiscUnreadTip(n))
}

// botTreeSection 渲染侧栏单个机器人的并行会话树：固定左侧折叠槽消除错位，飞书标收敛到头像角标，
// 右侧静止态只保留未读/状态灯，悬停无缝显露「+ / ···」快捷动作。
func (a *app) botTreeSection(m locales.Messages, r store.Bot, chats, groups []discSummary, tasks []botTaskItem, curKey string) {
	ui.Column().Key("bot-sec-" + r.ID).Children(func() {
		a.botTreeSectionInner(m, r, chats, groups, tasks, curKey)
	})
}

func (a *app) botTreeSectionInner(m locales.Messages, r store.Bot, chats, groups []discSummary, tasks []botTaskItem, curKey string) {
	_, p := curPalette()
	open := a.botTreeOpenPtr(r.ID)
	st := a.computeBotSidebarStats(chats, groups)
	for _, bt := range tasks {
		st.hasChildren = true
		switch a.sessionStatus(bt.term) {
		case agent.StatusWaiting:
			st.questions++
		case statusUnread:
			st.unread++
		case agent.StatusWorking, agent.StatusStarting:
			st.active++
		}
	}
	hasChildren := st.hasChildren
	hasLark := a.roleHasLarkDM(r.ID) || len(groups) > 0

	plusMenuKey := "bot-sb-plus:" + r.ID
	moreMenuKey := "bot-sb-more:" + r.ID
	headHovered := ui.NewSignal(false)
	plusMenuOpen := ui.NewSignal(a.disc.botMenuOpen[plusMenuKey])
	moreMenuOpen := ui.NewSignal(a.disc.botMenuOpen[moreMenuKey])
	showActions := func() bool { return headHovered.Get() || plusMenuOpen.Get() || moreMenuOpen.Get() }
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
	bindBotMenu := func(btn ui.Element, key string, sig *ui.Signal[bool], build func(*popMenu)) {
		ms := menuStateByKey(btn, key)
		btn.OnClick(func() { ms.open = !ms.open; ms.reset() })
		menuAt(btn, ms, build)
		ms.onClose = func() { setBotMenuOpen(key, sig, false) }
		ui.Watch(func() bool { return ms.openGenSig.Get() != 0 }, func(v, prev bool) {
			if v != prev {
				setBotMenuOpen(key, sig, v)
			}
		})
		// 若菜单展开期间发生侧栏/分组卸载，menuStateFor 回收不会触发 onClose；
		// 重挂载在本帧同步 adoptFrom 之后核对真实状态，防止 botMenuOpen 残留锁死悬停态。
		if sig.Peek() {
			ui.OnCleanup(afterUI(0, func() {
				if ms.openGenSig.Peek() == 0 && sig.Peek() {
					setBotMenuOpen(key, sig, false)
				}
			}))
		}
	}
	ringBg := p.side
	// 分组头使用 RoleGroup 容器，避免外层吞掉右侧悬停按钮的点击与无障碍语义；
	// 左右内边距均为 navPad，与「机器人」分组头、草稿和项目行保持同一套胶囊边界与三列网格。
	head := ui.Row().Key("bot-sb-"+r.ID).Style(
		style.Height(sz(30)), style.Padding(0, navPad), style.Gap(6), style.Radius(rControl), style.Align(style.Center),
		style.Background(func() style.Color {
			if showActions() {
				return p.wash
			}
			return style.Transparent
		}),
		hoverColorTransition,
	).Label(r.Name).Role(ui.RoleGroup)
	head.OnHover(func(in bool) { headHovered.Set(in) })
	head.Children(func() {
		toggle := ui.Row().Key("bot-sb-toggle-"+r.ID).Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0), style.AlignSelf(style.Stretch), style.Gap(6), style.Align(style.Center)).Role(ui.RoleButton).Label(r.Name).Focusable()
		toggle.Children(func() {
			// 固定宽度折叠槽，保证有无子会话的机器人头像严格垂直对齐，且中线与顶层分组头图标一致
			slotW := botDisclosureSlotWidth()
			ui.Box().Style(style.Width(slotW), style.Height(sz(14)), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
				if hasChildren {
					turn := float32(0)
					if *open {
						turn = 90
					}
					chevAnim := a.keptAnim("chev:bot:"+r.ID, turn, ui.Animation{Duration: 150 * time.Millisecond, Ease: ui.EaseOut})
					ui.Icon(iconChevron).Style(style.FontSize(fsSmall), ui.LivePose(ui.AnimatedPose{Rotate: chevAnim}), style.TextColor(func() style.Color {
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
			bodyText(r.Name, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			ui.Show(func() bool { return !showActions() }, func() {
				// 静止折叠态右侧仅呈现真正需要关注的动态信号（待确认 / 工作中 / 未读数）
				if !*open {
					if st.questions > 0 {
						statusGlyph(agent.StatusWaiting, fsSmall)
					} else if st.active > 0 {
						statusGlyph(agent.StatusWorking, fsSmall)
					}
					if st.unread > 0 {
						discUnreadCount(m, st.unread)
					}
				}
			})
		})
		toggle.OnClick(func() {
			if hasChildren {
				*open = !*open
			} else {
				a.createBotChat(r.ID, "")
			}
			a.markDirty()
		})

		ui.Show(showActions, func() {
			// 悬停或菜单展开时无缝显露「+ 新建并行会话」与「··· 更多」，与「机器人」头部的「+ / 折叠箭头」同间距并像素对齐
			ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				plus := sidebarMiniPlusButton("bot-sb-new-"+r.ID, m.BotsNewParallelChat(), p.fill)
				if len(a.workspaces) > 0 {
					bindBotMenu(plus, plusMenuKey, plusMenuOpen, func(pm *popMenu) {
						a.populateBotWorkspaceMenu(pm, m, "", r.DefaultWorkspaceID, true, func(wsID string) {
							a.createBotChat(r.ID, wsID)
						})
					})
				} else {
					if a.disc.botMenuOpen[plusMenuKey] {
						delete(a.disc.botMenuOpen, plusMenuKey)
						ui.OnCleanup(afterUI(0, func() { plusMenuOpen.Set(false) }))
					}
					plus.OnClick(func() { a.createBotChat(r.ID, ""); a.markDirty() })
				}
				more := pressable(iconButtonSized(iconMore, m.DiscMore(), miniBox(), fsSmall)).Key("bot-sb-more-" + r.ID)
				more.Style(style.Margin(0, -navRightShift(), 0, 0))
				bindBotMenu(more, moreMenuKey, moreMenuOpen, func(pm *popMenu) { a.buildBotContextMenu(pm, m, r) })
			})
		})
	})
	contextMenuKey(head, "bot-ctx:"+r.ID, func(pm *popMenu) { a.buildBotContextMenu(pm, m, r) })

	if !hasChildren {
		return
	}
	a.collapsible("bot:"+r.ID, *open, 160*time.Millisecond, func() {
		// 左侧 hairline 竖向引导线中线对准折叠槽中线，子行胶囊从 navPad+slotW 起铺满到右边界，
		// 使各字号与图标档位下子行图标框/标题列与父级头像/名称保持 0px 严丝合缝
		guideLeft := botTreeGuideLeft()
		guidePad := max(float32(4), (navPad+botDisclosureSlotWidth())-guideLeft-hairline)
		ui.Column().Style(style.Gap(2), style.Margin(2, 0, 4, guideLeft), style.Padding(0, 0, 0, guidePad), style.BorderColor(p.line), style.BorderWidth(0, 0, 0, hairline)).Children(func() {
			primaryKey := botPrimaryChatKey(chats, r.Name)
			ordered := orderBotChatsPrimaryFirst(chats, primaryKey)
			for _, s := range ordered {
				a.botChatSubRow(m, r, s, curKey == s.Key, primaryKey)
			}
			for _, gs := range groups {
				a.botLarkSubRow(m, gs, curKey == gs.Key)
			}
			for _, bt := range tasks {
				a.botTaskSubRow(m, bt)
			}
		})
	})
}

// botPrimaryChatKey 与服务端 EarliestBotChatKey 对齐：在存在 bot_id 非空的直聊时仅从其中选取最早创建的一条，
// 避免未绑定 bot_id 的飞书同事私聊顶替本机主聊天；保证「主聊天」始终稳居第一位且不可修改名称。
// 同毫秒或缺少创建时间时按默认标题优先、再按 key 决胜，保证与切片当前顺序无关且幂等。
func botPrimaryChatKey(chats []discSummary, botName string) string {
	if len(chats) == 0 {
		return ""
	}
	botName = strings.TrimSpace(botName)
	hasBotID := false
	for _, c := range chats {
		if c.BotID != "" {
			hasBotID = true
			break
		}
	}
	isDefault := func(c discSummary) bool {
		t := strings.TrimSpace(c.Title)
		return t == "" || (botName != "" && t == botName)
	}
	before := func(a, b discSummary) bool {
		if hasBotID && (a.BotID != "") != (b.BotID != "") {
			return a.BotID != ""
		}
		if !a.CreatedAt.IsZero() && !b.CreatedAt.IsZero() && !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		if a.CreatedAt.IsZero() != b.CreatedAt.IsZero() {
			return !a.CreatedAt.IsZero()
		}
		if da, db := isDefault(a), isDefault(b); da != db {
			return da
		}
		return a.Key < b.Key
	}
	earliest := chats[0]
	for i := 1; i < len(chats); i++ {
		if before(chats[i], earliest) {
			earliest = chats[i]
		}
	}
	return earliest.Key
}

// isBotPrimaryChat 报告给定会话是否是指定机器人的默认主聊天（不可重命名且置顶在第一位）。
func (a *app) isBotPrimaryChat(botID, discKey string) bool {
	if botID == "" || discKey == "" {
		return false
	}
	var chats []discSummary
	botName := ""
	if r := a.findGlobalRole(botID); r != nil {
		botName = r.Name
		chats = a.matchRoleDirectSummaries(*r)
	} else {
		for _, s := range a.disc.list {
			if s.Status != "archived" && s.BotID == botID {
				chats = append(chats, s)
			}
		}
	}
	return botPrimaryChatKey(chats, botName) == discKey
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

// botChatDisplayTitle 将机器人的主聊天恒定显示为「主聊天」，
// 避免子树里重复出现机器人名或被旧标题覆盖；其余尚未发消息的新建并行会话显示为「新会话」。
func botChatDisplayTitle(m locales.Messages, botName string, s discSummary, primaryKey string) string {
	if primaryKey != "" && s.Key == primaryKey {
		return m.BotsMainChat()
	}
	t := strings.TrimSpace(s.Title)
	if t != "" && t != strings.TrimSpace(botName) {
		return t
	}
	return m.BotsUntitledChat()
}

// discSummaryTime 返回讨论摘要最近活动时间（优先最后一条消息时间）。
func discSummaryTime(s discSummary) time.Time {
	if s.Last != nil {
		return s.Last.CreatedAt
	}
	return s.CreatedAt
}

// discRowStatusTail 渲染侧栏会话行尾信号：待审批/待回答优先显示带琥珀底色的黄色等待徽标（不增加多余文字以免挤压长标题），
// 其次显示进行中星形；静止态有未读时仅展示未读数，避免「15 小时 17」类数字粘连；全已读时再展示相对耗时。
func discRowStatusTail(m locales.Messages, s discSummary, unread int, timeCol style.Color) {
	t, p := curPalette()
	switch {
	case discWaitingCount(s) > 0:
		tip := m.TermStatusWaiting()
		if s.PendingPerms > 0 {
			tip = m.DiscPermRequired()
		}
		ui.Box().Style(
			style.Padding(2, 4), style.Radius(rSmall), style.Background(soft(t, p.honey)),
			style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		).Tooltip(tip).Children(func() {
			statusGlyph(agent.StatusWaiting, fsSmall)
		})
	case s.Active > 0:
		statusGlyph(agent.StatusWorking, fsSmall)
	case unread == 0:
		if at := discSummaryTime(s); !at.IsZero() {
			smallText(elapsed(m, at), timeCol, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
		}
	}
	if unread > 0 {
		discUnreadCount(m, unread)
	}
}

func discSubRowTooltip(m locales.Messages, s discSummary, extra ...string) string {
	var parts []string
	for _, e := range extra {
		if e = strings.TrimSpace(e); e != "" {
			parts = append(parts, e)
		}
	}
	if at := discSummaryTime(s); !at.IsZero() {
		parts = append(parts, elapsed(m, at))
	}
	return strings.Join(parts, " · ")
}

func (a *app) maybeRevealRow(row ui.Element, selected bool) {
	if a.revealSel && selected {
		row.ScrollIntoView(ui.ScrollIntoViewOptions{})
		a.revealSel = false
	}
}

// larkGroupChatName 按飞书群元数据与本地飞书应用配置解析飞书群名称（忽略空值或原样 chat_id）。
func (a *app) larkGroupChatName(botID, chatID, knownName string) string {
	chatID = strings.TrimSpace(chatID)
	if name := strings.TrimSpace(knownName); name != "" && name != chatID {
		return name
	}
	botID = strings.TrimSpace(botID)
	if botID == "" || chatID == "" {
		return ""
	}
	for _, b := range a.lark.bots {
		if b.ID != botID {
			continue
		}
		if ov, ok := b.ChatOverrideOf(chatID); ok {
			if name := strings.TrimSpace(ov.Name); name != "" && name != chatID {
				return name
			}
		}
		break
	}
	return ""
}

// discDisplayTitle 返回讨论在侧栏、标签与通知中的展示名：飞书群聊优先使用飞书群名称，避免首条图片或闲聊消息占位。
func (a *app) discDisplayTitle(s discSummary) string {
	if s.Lark && s.LarkChatType == "group" {
		if name := a.larkGroupChatName(s.LarkBotID, s.LarkChatID, s.LarkChatName); name != "" {
			return name
		}
	}
	return s.Title
}

// discDetailTitle 返回讨论详情页顶栏与主对话标签的展示名。
func (a *app) discDetailTitle(d *discDetail) string {
	if d == nil {
		return ""
	}
	if d.info.Lark && d.info.LarkChatType == "group" {
		if name := a.larkGroupChatName(d.info.LarkBotID, d.info.LarkChatID, d.info.LarkChatName); name != "" {
			return name
		}
		if s := a.discussion(d.key); s != nil {
			if name := a.larkGroupChatName(s.LarkBotID, s.LarkChatID, s.LarkChatName); name != "" {
				return name
			}
		}
	}
	if d.info.BotID != "" && d.info.Status != "archived" && a.isBotPrimaryChat(d.info.BotID, d.key) {
		if r := a.findGlobalRole(d.info.BotID); r != nil && strings.TrimSpace(r.Name) != "" {
			return r.Name
		}
	}
	return d.info.Title
}

// botChatSubRow 渲染机器人子树下的单条并行 1:1 会话：单行紧凑展示，图标列与标题列分别对齐父级头像与名称，
// 字号与工作区会话行一致（fsSmall）以拉开父子层级。
func (a *app) botChatSubRow(m locales.Messages, r store.Bot, s discSummary, selected bool, primaryKey string) {
	_, p := curPalette()
	ui.OnCleanup(afterUI(30*time.Second, a.markDirty))
	unread := a.discUnread(s)
	wsLabel := a.botChatWorkspaceDisplay(m, s)
	displayTitle := botChatDisplayTitle(m, r.Name, s, primaryKey)

	row := ui.Row().Key("bot-chat-"+s.Key).Style(style.Height(sz(28)), style.Padding(0, navPad, 0, 6), style.Gap(6), style.Radius(rSmall), style.Align(style.Center)).Role(ui.RoleButton).Label(displayTitle).Focusable().KeepFocus()
	if tip := discSubRowTooltip(m, s, wsLabel); tip != "" {
		row.Tooltip(tip)
	}
	selectedBg(row, selected)
	row.Children(func() {
		ui.Box().Style(style.Width(smallIcon()), style.Height(smallIcon()), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
			if s.Lark {
				larkIcon(smallIcon()-2, m.BotsLarkDmBadge())
			} else {
				styledIcon(iconChat, smallIcon()-2, style.Palette.Accent)
			}
		})
		title := ui.Text(displayTitle).Style(style.FontSize(fsSmall), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		if selected {
			title.Style(style.FontWeight(style.Weight(fwMedium)))
		}
		discRowStatusTail(m, s, unread, p.faint)
	})
	row.OnClick(func() { a.openDiscTab(s.Key) })
	isPrimary := primaryKey != "" && s.Key == primaryKey
	contextMenuKey(row, "bot-chat-ctx:"+s.Key, func(pm *popMenu) {
		if !isPrimary && pm.Item(m.DiscEditEllipsis()).Icon(iconPencil).Chosen() {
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
		if s.Status != "archived" && pm.Item(m.DiscRestartSession()).Icon(iconRefresh).Disabled(a.disc.restarting[s.Key]).Chosen() {
			a.askRestartDiscSession(m, s.Key, s.Active > 0 || s.Pending > 0)
		}
		if pm.Item(m.BotsResetThisChat()).Icon(iconRefresh).Chosen() {
			a.resetBotDirectChat(r.ID, s.Key)
		}
		if !isPrimary {
			pm.Separator()
			if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
				a.askArchiveSummary(m, s)
			}
		}
	})
	a.maybeRevealRow(row, selected)
}

func (a *app) botLarkSubRow(m locales.Messages, s discSummary, selected bool) {
	_, p := curPalette()
	ui.OnCleanup(afterUI(30*time.Second, a.markDirty))
	unread := a.discUnread(s)
	displayTitle := a.discDisplayTitle(s)
	row := ui.Row().Key("bot-lark-sub-"+s.Key).Style(style.Height(sz(28)), style.Padding(0, navPad, 0, 6), style.Gap(6), style.Radius(rSmall), style.Align(style.Center)).Role(ui.RoleButton).Label(displayTitle).Focusable().KeepFocus()
	var tipExtra []string
	if s.LarkChatType == "task" {
		tipExtra = append(tipExtra, m.BotsLarkTaskBadge())
	}
	if tip := discSubRowTooltip(m, s, tipExtra...); tip != "" {
		row.Tooltip(tip)
	}
	selectedBg(row, selected)
	row.Children(func() {
		ui.Box().Style(style.Width(smallIcon()), style.Height(smallIcon()), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
			badge := m.BotsLarkGroupBadge()
			switch s.LarkChatType {
			case "p2p":
				badge = m.BotsLarkDmBadge()
			case "task":
				badge = m.BotsLarkTaskBadge()
			}
			larkIcon(smallIcon()-2, badge)
		})
		title := ui.Text(displayTitle).Style(style.FontSize(fsSmall), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		if selected {
			title.Style(style.FontWeight(style.Weight(fwMedium)))
		}
		if s.LarkChatType == "task" {
			rolesSoftBadge(m.BotsLarkTaskShortBadge(), p.sky)
		}
		discRowStatusTail(m, s, unread, p.faint)
	})
	row.OnClick(func() { a.openDiscTab(s.Key) })
	contextMenuKey(row, "bot-lark-ctx:"+s.Key, func(pm *popMenu) {
		if pm.Item(m.GroupChatOpen()).Icon(iconDiscussion).Chosen() {
			a.openDiscTab(s.Key)
			a.markDirty()
		}
		if s.Status != "archived" {
			if pm.Item(m.DiscRestartSession()).Icon(iconRefresh).Disabled(a.disc.restarting[s.Key]).Chosen() {
				a.askRestartDiscSession(m, s.Key, s.Active > 0 || s.Pending > 0)
			}
		}
		pm.Separator()
		if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
			a.askArchiveSummary(m, s)
		}
	})
	a.maybeRevealRow(row, selected)
}

// botTaskDisplayTitle 返回机器人子树下运行中任务终端的展示标题：优先用户手动改名，其次任务标题，最后回退终端展示名。
func (a *app) botTaskDisplayTitle(m locales.Messages, bt botTaskItem) string {
	if name := strings.TrimSpace(bt.term.Name); name != "" {
		return name
	}
	if bt.task != nil {
		if title := strings.TrimSpace(bt.task.Title); title != "" {
			return title
		}
	}
	name, detail := a.terminalDisplay(m, bt.term)
	return cmp.Or(strings.TrimSpace(detail), strings.TrimSpace(name))
}

// isScheduleBotTask 判断机器人子树下的任务终端是否由定时任务触发。
func isScheduleBotTask(bt botTaskItem, displayTitle string) bool {
	if bt.task != nil {
		if bt.task.ScheduleID != "" {
			return true
		}
		if strings.HasPrefix(strings.TrimSpace(bt.task.Title), "[Schedule]") {
			return true
		}
	}
	return strings.HasPrefix(strings.TrimSpace(displayTitle), "[Schedule]")
}

// botTaskSubRowIcon 返回机器人子树下任务终端对应的子行图标与无障碍语义：定时任务用定时日历图标，普通任务用终端图标。
func botTaskSubRowIcon(m locales.Messages, bt botTaskItem, displayTitle string) (*ui.SVG, string) {
	if isScheduleBotTask(bt, displayTitle) {
		return iconSchedule, m.SchedTitle()
	}
	return iconTerminal, ""
}

// stripScheduleTitlePrefix 剥离定时任务标题前冗余的 "[Schedule]" 前缀（侧栏已用 iconSchedule 标识）；剥完为空时保留原文。
func stripScheduleTitlePrefix(title string) string {
	s := strings.TrimSpace(title)
	if !strings.HasPrefix(s, "[Schedule]") {
		return s
	}
	if rest := strings.TrimSpace(strings.TrimPrefix(s, "[Schedule]")); rest != "" {
		return rest
	}
	return s
}

// botTaskSubRow 渲染聚合到机器人子树下的运行中任务终端：与机器人并行会话子行共享紧凑单行网格，单击直接切入对应终端。
func (a *app) botTaskSubRow(m locales.Messages, bt botTaskItem) {
	_, p := curPalette()
	ui.OnCleanup(afterUI(30*time.Second, a.markDirty))
	rawTitle := a.botTaskDisplayTitle(m, bt)
	ico, iconLabel := botTaskSubRowIcon(m, bt, rawTitle)
	displayTitle := rawTitle
	if ico == iconSchedule {
		displayTitle = stripScheduleTitlePrefix(rawTitle)
	}
	selected := a.selected == bt.ws.ID && a.activeDiscKey() == "" && a.selectedSession(&bt.ws) == bt.term.ID
	status := a.sessionStatus(bt.term)

	var tipParts []string
	if wsTitle := strings.TrimSpace(a.workspaceTitle(m, &bt.ws)); wsTitle != "" {
		tipParts = append(tipParts, wsTitle)
	}
	if !bt.term.CreatedAt.IsZero() {
		tipParts = append(tipParts, elapsed(m, bt.term.CreatedAt))
	}

	row := ui.Row().Key("bot-task-"+bt.term.ID).Style(style.Height(sz(28)), style.Padding(0, navPad, 0, 6), style.Gap(6), style.Radius(rSmall), style.Align(style.Center)).Role(ui.RoleButton).Label(displayTitle).Focusable().KeepFocus()
	if tip := strings.Join(tipParts, " · "); tip != "" {
		row.Tooltip(tip)
	}
	selectedBg(row, selected)
	row.Children(func() {
		ui.Box().Style(style.Width(smallIcon()), style.Height(smallIcon()), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
			el := styledIcon(ico, smallIcon()-2, style.Palette.Accent)
			if iconLabel != "" {
				el.Label(iconLabel)
			}
		})
		title := ui.Text(displayTitle).Style(style.FontSize(fsSmall), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		if selected {
			title.Style(style.FontWeight(style.Weight(fwMedium)))
		}
		switch status {
		case agent.StatusWaiting, statusUnread, agent.StatusWorking, agent.StatusStarting:
			a.statusIcon(bt.term.ID, status, fsSmall)
		default:
			if !bt.term.CreatedAt.IsZero() {
				smallText(elapsed(m, bt.term.CreatedAt), p.faint, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
			}
		}
	})
	row.OnClick(func() {
		a.openTerminal(bt.ws.ID, bt.term.ID)
		a.markDirty()
	})
	contextMenuKey(row, "bot-task-ctx:"+bt.term.ID, func(pm *popMenu) {
		a.sessionMenu(m, pm, bt.term, func() {
			a.openTerminal(bt.ws.ID, bt.term.ID)
		})
		pm.Separator()
		if pm.Item(m.SidebarCloseSession()).Icon(iconClose).Danger().Chosen() {
			a.askClose(m, bt.term)
		}
	})
	if a.revealSel && selected {
		a.revealRow(row)
	}
}

// groupChatSidebarRow 渲染未归属具体机器人的独立飞书群会话：与机器人行共享同一套单行三列网格，
// 来源项目与最新消息摘要收进悬停提示，避免三行卡片与缩进分割线割裂侧栏节奏。
func (a *app) groupChatSidebarRow(m locales.Messages, s discSummary, selected bool) {
	_, p := curPalette()
	ui.OnCleanup(afterUI(30*time.Second, a.markDirty))
	unread := a.discUnread(s)
	archived := s.Status == "archived"
	displayTitle := a.discDisplayTitle(s)

	var origin, sub string
	if s.ProjectName != "" {
		origin = a.projectTitle(m, project{ID: s.ProjectID, Name: s.ProjectName})
	}
	switch {
	case s.PendingPerms > 0:
		sub = m.DiscPermRequired()
	case s.LiveWaiting > 0:
		sub = m.CardWaitingNotice()
	case s.Questions > 0:
		sub = m.DiscQuestionsWaiting(s.Questions)
	case s.Last != nil:
		sub = discPreview(m, *s.Last, a.disc.self)
	default:
		sub = m.DiscNoMessages()
	}

	row := ui.Row().Key("gc-"+s.Key).Style(style.Height(sz(30)), style.Padding(0, navPad), style.Gap(6), style.Radius(rControl), style.Align(style.Center)).Role(ui.RoleButton).Label(displayTitle).Focusable().KeepFocus()
	if tip := discSubRowTooltip(m, s, origin, sub); tip != "" {
		row.Tooltip(tip)
	}
	selectedBg(row, selected)
	row.Children(func() {
		// 占位与上方机器人行同宽的折叠槽，使飞书图标与机器人头像严格垂直对齐
		ui.Box().Style(style.Width(botDisclosureSlotWidth()), style.Height(sz(14)), style.NoShrink(true))
		if s.Lark {
			larkIcon(smallIcon(), m.GroupChatLarkBadge())
		} else {
			styledIcon(iconDiscussion, smallIcon(), style.Palette.Accent)
		}
		title := bodyText(displayTitle, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		if archived {
			title.Style(style.TextColor(style.Palette.TextMuted))
		}
		if archived {
			styledIcon(iconArchive, fsSmall, p.faint)
		} else {
			discRowStatusTail(m, s, unread, p.faint)
		}
	})
	row.OnClick(func() { a.openDiscTab(s.Key) })
	contextMenuKey(row, "gc-ctx:"+s.Key, func(pm *popMenu) {
		if pm.Item(m.GroupChatOpen()).Icon(iconDiscussion).Chosen() {
			a.openDiscTab(s.Key)
			a.markDirty()
		}
		if !archived && s.Members > 0 {
			if pm.Item(m.DiscRestartSession()).Icon(iconRefresh).Disabled(a.disc.restarting[s.Key]).Chosen() {
				a.askRestartDiscSession(m, s.Key, s.Active > 0 || s.Pending > 0)
			}
		}
		pm.Separator()
		if archived {
			if pm.Item(m.CommonRestore()).Icon(iconRollback).Chosen() {
				a.discArchive(s.Key, false)
			}
		} else if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
			a.askArchiveSummary(m, s)
		}
	})
	a.maybeRevealRow(row, selected)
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
	d := a.discDetailFor(roomKey)
	hasLiveWait := d != nil && (len(d.perms) > 0 || d.hasLiveWaiting())
	if s := a.discussion(roomKey); s != nil {
		return a.discDisplayTitle(*s), discWaitingCount(*s) > 0 || hasLiveWait, s.Active > 0
	}
	if d != nil {
		return a.discDetailTitle(d), discWaitingCount(d.info) > 0 || hasLiveWait, d.info.Active > 0
	}
	return m.GroupChatTitle(), false, false
}

// groupChatPage 是从工作区侧栏点开机器人/群聊后的独立单顶栏工作台视图：
// 顶部提供类似项目区的 Tab 栏（主「对话」Tab + 可关闭的终端/文件/Diff Tab），右侧复用文件栏并在独立页签中承载会话详情。
func (a *app) groupChatPage(roomKey string) {
	a.discContentBody(roomKey)
}

// --- 工作区侧栏默认折叠群聊后台终端 + 终端顶部回跳条 ---

// workspaceSessionRows 在工作区侧栏仅列出常规会话（含用户手动置顶的终端）；
// 机器人后台 worker 终端与聚合到机器人名下的任务终端不再在项目侧栏重复暴露。
func (a *app) workspaceSessionRows(w workspace, sessions []terminalInfo, links *remoteLinks) {
	regular, _ := splitWorkspaceSessions(sessions)
	regular = a.excludeBotTaskSessions(regular)
	a.sessionRows(w, regular, links)
}

// isHiddenDiscWorker 报告终端是否是收口在机器人/讨论会话内部的未固定后台 worker。
// 这类终端不在工作区侧栏与项目标签栏露出，也不计入工作区汇总和 Dock 角标。
func isHiddenDiscWorker(t terminalInfo) bool {
	return t.DiscussionID != "" && !t.Pinned
}

// splitWorkspaceSessions 将工作区终端拆分为常规会话与群聊后台 worker 终端；
// 被用户手动固定（Pinned）的终端保留在常规区。
func splitWorkspaceSessions(sessions []terminalInfo) (regular, discWorkers []terminalInfo) {
	for _, t := range sessions {
		if isHiddenDiscWorker(t) {
			discWorkers = append(discWorkers, t)
		} else {
			regular = append(regular, t)
		}
	}
	return regular, discWorkers
}

// discTerminalBar 在群聊后台 worker 终端顶部显示轻量托管提示条与一键「打开群聊」按钮。
func (a *app) discTerminalBar(_ *workspace, term terminalInfo) {
	if term.DiscussionID == "" {
		return
	}
	_, p := curPalette()
	m := L()
	title := ""
	if s := a.discussion(term.DiscussionID); s != nil {
		title = a.discDisplayTitle(*s)
	}
	if title == "" {
		title = term.DiscussionTitle
	}
	if title == "" {
		title = m.GroupChatTitle()
	}
	msg := m.GroupChatHostedBy(title)
	if term.MemberName != "" {
		msg = m.GroupChatHostedByMember(title, term.MemberName)
	}
	ui.Row().Key("disc-hosted-bar-"+term.ID).Style(style.Height(sz(36)), style.NoShrink(true), style.Padding(0, 12, 0, 16), style.Gap(8), style.Align(style.Center), style.Background(p.band), style.BorderColor(p.line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
		styledIcon(iconRole, fsBody, style.Palette.Accent)
		mutedText(msg, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
		ui.Spacer()
		// 讨论资源归属本机，远端 worker 终端只展示托管信息，不提供跨主机回跳按钮。
		if a == a.windowOwner() {
			pressable(compactButton(m.GroupChatOpen())).OnClick(func() { a.openDiscussion(term.DiscussionID); a.markDirty() })
		}
	})
}
