package app

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/lark"
	"posse/internal/store"
	"posse/locales"
)

func (a *app) openRolesWindowTab(tab int, after func(*app)) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.openRolesWindow()
	owner.guardRolesWindowLeave(func() {
		owner.rolesWin.tab = tab
		if after != nil {
			after(owner)
		}
	})
}

// openRolesWindowNewBot 唤起「机器人」管理窗并直接进入新建机器人草稿态（供侧栏 +、全局 + 与管理窗复用）。
func (a *app) openRolesWindowNewBot() {
	a.openRolesWindowTab(0, func(owner *app) { owner.startNewRoleDraftInWindow() })
}

// openRolesWindowToRole 唤起「机器人」管理窗并定位到指定机器人。
func (a *app) openRolesWindowToRole(roleID string) {
	a.openRolesWindowTab(0, func(owner *app) {
		if roleID != "" {
			owner.selectRoleInWindow(roleID)
		}
	})
}

// openRolesWindowToLark 唤起「机器人」管理窗并切到「飞书应用」Tab（可选定位指定飞书应用）。
func (a *app) openRolesWindowToLark(botID string) {
	a.openRolesWindowTab(1, func(owner *app) {
		if botID != "" {
			owner.lark.selectedBotID = botID
		}
		if !owner.lark.loaded || time.Since(owner.lark.loadedAt) > 10*time.Second {
			owner.loadLark()
		}
		owner.invalidateRolesWindow()
	})
}

func (a *app) callBotChatOpen(reqKey, method string, params map[string]string, onKey func(*app, string)) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || owner.rolesWin.botChatOpening == reqKey {
		return
	}
	owner.rolesWin.botChatOpening = reqKey
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		var out struct {
			Discussion struct {
				Key string `json:"key"`
			} `json:"discussion"`
		}
		err := owner.c.Call(ctx, method, params, &out)
		cancel()
		owner.update(func() {
			if owner.rolesWin.botChatOpening == reqKey {
				owner.rolesWin.botChatOpening = ""
			}
			if err != nil {
				msg := errtext.Text(err)
				owner.err, owner.roles.err = msg, msg
				return
			}
			owner.err, owner.roles.err = "", ""
			if out.Discussion.Key != "" {
				if onKey != nil {
					onKey(owner, out.Discussion.Key)
				}
				owner.discSeq.Store(0)
				owner.wakePoll()
				owner.openDiscTab(out.Discussion.Key)
				owner.focusMainWindow()
			}
		})
	}()
}

// openBotDirectChat 幂等打开（或新建）指定机器人的 1:1 专属直聊并聚焦主窗口。
func (a *app) openBotDirectChat(roleID string) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || strings.TrimSpace(roleID) == "" {
		return
	}
	// 先在已加载讨论列表中命中最近活跃的 1:1 直聊，秒开零等待
	if r := owner.findGlobalRole(roleID); r != nil {
		if chats := owner.matchRoleDirectSummaries(*r); len(chats) > 0 {
			owner.openDiscTab(chats[0].Key)
			owner.focusMainWindow()
			return
		}
	}
	for _, s := range owner.disc.list {
		if s.Status != "archived" && !s.Mirror && s.BotID == roleID {
			owner.openDiscTab(s.Key)
			owner.focusMainWindow()
			return
		}
	}
	owner.callBotChatOpen(roleID, "bot.chat.open", map[string]string{"id": roleID}, nil)
}

// createBotChat 为指定机器人新建一条并行 1:1 会话，可显式指定工作项目/工作区（留空则使用机器人默认工作区）。
func (a *app) createBotChat(roleID, workspaceID string) {
	if strings.TrimSpace(roleID) == "" {
		return
	}
	ws := strings.TrimSpace(workspaceID)
	params := map[string]string{"id": roleID}
	if ws != "" {
		params["workspaceId"] = ws
	}
	a.callBotChatOpen(roleID+"\x00"+ws, "bot.chat.create", params, func(owner *app, _ string) {
		owner.pinHotBot(roleID)
		*owner.botTreeOpenPtr(roleID) = true
	})
}

// switchBotChatWorkspace 为指定机器人并行会话跨项目切换工作项目/工作区。
func (a *app) switchBotChatWorkspace(discKey, workspaceID string) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || strings.TrimSpace(discKey) == "" || strings.TrimSpace(workspaceID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		var out struct {
			Pending bool `json:"pending"`
		}
		err := owner.c.Call(ctx, "bot.chat.workspace", map[string]string{
			"discussion":  discKey,
			"workspaceId": workspaceID,
		}, &out)
		cancel()
		owner.update(func() {
			if err != nil {
				owner.err = errtext.Text(err)
				return
			}
			owner.err = ""
			if out.Pending {
				owner.roles.notice = appL().BotsWorkspaceSwitchedPending()
				owner.roles.noticeUntil = time.Now().Add(4 * time.Second)
			}
			owner.discSeq.Store(0)
			if owner.disc.d != nil && owner.disc.d.key == discKey {
				owner.setWantedDisc(discKey, 0)
			}
			owner.wakePoll()
		})
	}()
}

func (a *app) botTreeOpenPtr(roleID string) *bool {
	if a.botTreeOpen == nil {
		a.botTreeOpen = map[string]*bool{}
	}
	open := a.botTreeOpen[roleID]
	if open == nil {
		v := false
		open = &v
		a.botTreeOpen[roleID] = open
	}
	return open
}

func (a *app) botDrawerOpenPtr() *bool {
	if a.botDrawerOpen == nil {
		v := false
		a.botDrawerOpen = &v
	}
	return a.botDrawerOpen
}

func (a *app) pinHotBot(roleID string) {
	if roleID == "" {
		return
	}
	if a.botHotPinned == nil {
		a.botHotPinned = map[string]bool{}
	}
	a.botHotPinned[roleID] = true
}

// botWorkspaceOptionLabel 返回工作项目菜单里单个工作区的展示名称（单工作区项目只写项目名，多工作区写「项目 · 分支」）。
func (a *app) botWorkspaceOptionLabel(m locales.Messages, w workspace) string {
	if a.isChat(w.ID) || a.isChatProject(w.ProjectID) {
		return m.ChatTitle()
	}
	projName := cmp.Or(strings.TrimSpace(w.Project), w.Label)
	if list := a.byProject[w.ProjectID]; len(list) > 1 {
		wsName := cmp.Or(strings.TrimSpace(w.Name), strings.TrimSpace(w.Branch))
		if wsName != "" && !strings.EqualFold(wsName, projName) {
			return projName + " · " + wsName
		}
	}
	return projName
}

// botChatWorkspaceDisplay 返回并行会话在侧栏与顶栏展示的工作项目紧凑标签。
func (a *app) botChatWorkspaceDisplay(m locales.Messages, s discSummary) string {
	if s.WorkspaceID != "" {
		if w := a.workspace(s.WorkspaceID); w != nil {
			return a.botWorkspaceOptionLabel(m, *w)
		}
	}
	if s.ProjectID != "" {
		return a.projectTitle(m, project{ID: s.ProjectID, Name: s.ProjectName})
	}
	return strings.TrimSpace(s.ProjectName)
}

// populateBotWorkspaceMenu 构建统一的工作项目/工作区选择菜单，供新建并行会话与切换工作项目共用。
func (a *app) populateBotWorkspaceMenu(pm *popMenu, m locales.Messages, currentWSID, defaultWSID string, allowDefault bool, onPick func(wsID string)) {
	if allowDefault {
		defLabel := m.BotsWorkspaceAutoOption()
		if defaultWSID != "" {
			if w := a.workspace(defaultWSID); w != nil {
				defLabel = m.BotsDefaultWorkspaceOption(a.botWorkspaceOptionLabel(m, *w))
			}
		}
		if pm.Item(defLabel).Icon(iconRole).Chosen() {
			onPick("")
		}
		if len(a.workspaces) > 0 {
			pm.Separator()
		}
	}
	addItem := func(w workspace, ic *ui.SVG) {
		it := pm.Item(a.botWorkspaceOptionLabel(m, w)).Icon(ic)
		if currentWSID != "" {
			it.Checked(w.ID == currentWSID)
		}
		if it.Chosen() {
			onPick(w.ID)
		}
	}
	var scratchWS []workspace
	addedProject := false
	for _, p := range a.projects {
		wsList := a.byProject[p.ID]
		if len(wsList) == 0 {
			continue
		}
		if a.isChatProject(p.ID) {
			scratchWS = append(scratchWS, wsList...)
			continue
		}
		for _, w := range wsList {
			addItem(w, iconFolder)
			addedProject = true
		}
	}
	if len(scratchWS) > 0 {
		if addedProject {
			pm.Separator()
		}
		for _, w := range scratchWS {
			addItem(w, iconScratch)
		}
	}
}

// resetBotDirectChatConfirmed 在用户已确认后执行 bot.chat.reset；可在 confirm 后台回调中安全调用。
func (a *app) resetBotDirectChatConfirmed(roleID, discKey string) {
	reqKey := roleID + "\x00" + discKey
	// a.confirm 回调运行在后台协程，先回到界面线程检查并设置去重标记再发起 RPC。
	a.update(func() {
		owner := a.rolesOwner()
		if owner == nil || owner.c == nil || owner.rolesWin.botChatResetting == reqKey {
			return
		}
		owner.rolesWin.botChatResetting = reqKey
		go owner.callBotChatReset(roleID, discKey, reqKey)
	})
}

func (a *app) callBotChatReset(roleID, discKey, reqKey string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	var out struct {
		Archived   string `json:"archived"`
		Discussion struct {
			Key string `json:"key"`
		} `json:"discussion"`
	}
	err := a.c.Call(ctx, "bot.chat.reset", map[string]string{
		"id":         roleID,
		"discussion": discKey,
	}, &out)
	cancel()
	a.update(func() {
		if a.rolesWin.botChatResetting == reqKey {
			a.rolesWin.botChatResetting = ""
		}
		if err != nil {
			msg := errtext.Text(err)
			a.err = msg
			a.roles.err = msg
			return
		}
		a.err = ""
		a.roles.err = ""
		a.discSeq.Store(0)
		a.wakePoll()
		if out.Discussion.Key != "" {
			a.openDiscTab(out.Discussion.Key)
		}
	})
}

// resetBotDirectChat 执行 /new：归档当前 1:1 机器人会话（保留 SOUL/MEMORY），并无缝切入全新会话。
// 若当前会话存在进行中的轮次，先弹窗确认以防误触打断。
func (a *app) resetBotDirectChat(roleID, discKey string) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil {
		return
	}
	reqKey := roleID + "\x00" + discKey
	if owner.rolesWin.botChatResetting == reqKey {
		return
	}
	hasActive := false
	if discKey != "" {
		d := owner.disc.details[discKey]
		if d == nil && owner.disc.d != nil && owner.disc.d.key == discKey {
			d = owner.disc.d
		}
		if d != nil {
			for _, x := range d.execs {
				if store.ExecActive(x.State) {
					hasActive = true
					break
				}
			}
		}
	}
	if hasActive {
		m := appL()
		owner.confirm(m.BotsNewChat(), m.BotsNewChatActiveConfirm(), m.BotsNewChat(), func() {
			owner.resetBotDirectChatConfirmed(roleID, discKey)
		})
		return
	}
	owner.rolesWin.botChatResetting = reqKey
	go owner.callBotChatReset(roleID, discKey, reqKey)
}

// unbindRoleFromLarkDM 解除指定飞书应用默认单聊对该机器人的绑定。
func (a *app) unbindRoleFromLarkDM(bot lark.BotConfig) {
	next := lark.CloneBot(bot)
	next.TargetBotID = ""
	a.saveLarkBot(next)
}

func larkNoMentionBadge(m locales.Messages, eff lark.BotConfig, noMention bool, p palette) {
	if !noMention {
		return
	}
	badge := m.LarkChatNoMentionBadge()
	if eff.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist {
		badge = m.LarkChatNoMentionAllowlistBadge()
	}
	smallText(badge, p.sage, style.NoShrink(true))
}

func larkBotStateInfo(m locales.Messages, bot lark.BotConfig, st lark.BotStatus, p palette) (label string, dotCol, stateCol style.Color) {
	if !bot.Enabled {
		return m.LarkStateOff(), p.faint, style.Palette.TextMuted
	}
	if st.MsgReady && st.CardReady {
		return m.LarkStateReady(), p.sage, p.sage
	}
	return m.LarkStateConnecting(), p.honey, p.honey
}

// roleLarkDeployCard 在机器人详情页直接展示与管理该机器人接管的飞书单聊与同事群分身（原地派驻/解绑，零跨窗跳转）。
func (a *app) roleLarkDeployCard(m locales.Messages, roleID, roleName, roleMemory string) {
	owner := a.rolesOwner()
	_, p := curPalette()
	l := &owner.lark
	if (!l.loaded || time.Since(l.loadedAt) > 15*time.Second) && !l.loading && owner.c != nil {
		owner.loadLark()
	}

	type grpRef struct {
		bot lark.BotConfig
		ov  lark.ChatOverride
	}
	var dms []lark.BotConfig
	var grps []grpRef
	for _, b := range l.bots {
		if b.TargetBotID == roleID {
			dms = append(dms, b)
		}
		for _, ch := range b.Chats {
			if cmp.Or(ch.TargetBotID, b.TargetBotID) == roleID {
				grps = append(grps, grpRef{bot: b, ov: ch})
			}
		}
	}

	inlineEditingThisRole := l.chatEditing && l.chatEditOriginTab == 0 && l.chatEditOriginBotID == roleID && owner.rolesWin.tab == 0

	rolesSectionCard(12, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			rolesFieldLabel(m.BotsLarkDeployTitle())
			ui.Spacer()
			if len(l.bots) == 0 {
				pressable(textButton(m.BotsTabLarkApps())).OnClick(func() { owner.openRolesWindowToLark("") })
			} else if inlineEditingThisRole {
				pressable(textButton(m.CommonCancel())).OnClick(func() { owner.closeLarkChatEditor(); owner.markDirty() })
			} else {
				pressable(compactButton(m.BotsLarkDeployAdd())).OnClick(func() {
					defWS := ""
					if r := owner.findGlobalRole(roleID); r != nil {
						defWS = r.DefaultWorkspaceID
					}
					owner.openLarkChatEditor(l.bots[0].ID, lark.ChatOverride{
						TargetBotID: roleID, WorkspaceID: defWS, TriggerPolicy: lark.TriggerGroup,
					}, true)
					owner.markDirty()
				})
			}
		})

		if len(dms) == 0 && len(grps) == 0 && !inlineEditingThisRole {
			smallText(m.BotsLarkDeployEmpty(), p.faint)
		}

		for _, bot := range dms {
			bot := bot
			ui.Row().Key("rw-ldm-"+bot.ID).Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
				rolesSoftBadge(m.BotsLarkDmBadge(), p.sage)
				ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					bodyText(cmp.Or(bot.Name, bot.Profile), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
					mutedText(bot.Profile, style.Font(monoFont), style.SingleLine(true))
				})
				pressable(textButton(m.BotsTabLarkApps())).OnClick(func() { owner.openRolesWindowToLark(bot.ID) })
				pressable(textButton(m.BotsUnbind())).OnClick(func() { owner.unbindRoleFromLarkDM(bot); owner.markDirty() })
			})
		}

		for _, g := range grps {
			bot, ov := g.bot, g.ov
			eff, noMention := bot.EffectiveForChat(ov.ChatID)
			ui.Row().Key("rw-lgrp-"+bot.ID+"-"+ov.ChatID).Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
				if bot.IsUserMode() && ov.IsP2P() {
					rolesSoftBadge(m.LarkChatTypeP2P(), p.sky)
				} else {
					rolesBadge(m.BotsLarkGroupBadge(), p.tint, style.Palette.Accent)
				}
				ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						bodyText(cmp.Or(ov.Name, ov.ChatID), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1))
						larkChatModeBadge(m, bot, ov, eff, noMention, p)
					})
					meta := cmp.Or(bot.Name, bot.Profile)
					if wl := owner.larkWorkspaceLabel(m, eff.WorkspaceID); wl != "" {
						meta += " · " + wl
					}
					mutedText(meta, style.SingleLine(true))
				})
				pressable(textButton(m.LarkEditBot())).OnClick(func() { owner.openLarkChatEditor(bot.ID, ov, false); owner.markDirty() })
				pressable(textButton(m.BotsUnbind())).OnClick(func() { owner.deleteLarkChat(bot.ID, ov.ChatID); owner.markDirty() })
			})
		}

		// 原地内联派驻编辑器（含多应用选择与公开群 MEMORY 隐私提示）
		if inlineEditingThisRole {
			if len(l.bots) > 1 {
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					mutedText(m.BotsTabLarkApps(), style.NoShrink(true))
					for _, b := range l.bots {
						bot := b
						name := cmp.Or(bot.Name, bot.Profile)
						if l.chatBotID == bot.ID {
							pressable(compactTintButton(name)).Key("rw-lapp-" + bot.ID)
						} else {
							pressable(compactButton(name)).Key("rw-lapp-" + bot.ID).OnClick(func() {
								l.chatBotID = bot.ID
								l.chatListLoaded = false
								owner.loadLarkBotChats(bot.ID)
								owner.markDirty()
							})
						}
					}
				})
			}
			effTrig := l.chatDraft.TriggerPolicy
			selectedUserMode := false
			for _, b := range l.bots {
				if b.ID == l.chatBotID {
					selectedUserMode = b.IsUserMode()
					if effTrig == "" {
						effTrig = b.TriggerPolicy
					}
					break
				}
			}
			if (selectedUserMode || (effTrig != "" && effTrig != lark.TriggerSelf)) && strings.TrimSpace(roleMemory) != "" {
				rolesAlertBox(p.honey, m.BotsLarkPublicMemoryWarn())
			}
			owner.larkChatEditor()
		}
	})
}

// rolesMasterLarkList 渲染「飞书应用」Tab 左栏的应用列表（带实时长连接状态与分身计数）。
func (a *app) rolesMasterLarkList(m locales.Messages) {
	owner := a.rolesOwner()
	_, p := curPalette()
	l := &owner.lark
	if (!l.loaded || time.Since(l.loadedAt) > 10*time.Second) && !l.loading && owner.c != nil {
		owner.loadLark()
	}

	if l.editing && l.draft.ID == "" {
		draftTitle := cmp.Or(strings.TrimSpace(l.draft.Name), m.LarkAddBot())
		rolesDraftRow("rw-lark-draft", func() {
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				bodyText(draftTitle, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				mutedText(cmp.Or(l.draft.Profile, "lark-cli"), style.Font(monoFont), style.SingleLine(true))
			})
			rolesSoftBadge(m.BotsDraftBadge(), p.honey)
		})
	}

	q := strings.ToLower(strings.TrimSpace(owner.rolesWin.search))
	matched := 0
	for _, b := range l.bots {
		bot := b
		if q != "" && !strings.Contains(strings.ToLower(bot.Name), q) && !strings.Contains(strings.ToLower(bot.Profile), q) {
			continue
		}
		matched++
		active := l.selectedBotID == bot.ID && !(l.editing && l.draft.ID == "")
		_, dotColor, _ := larkBotStateInfo(m, bot, l.statuses[bot.ID], p)
		row := rolesMasterRow("rw-lark-app-"+bot.ID, active, func() {
			d := sz(8)
			ui.Box().Style(style.Width(d), style.Height(d), style.Radius(full(d)), style.Background(dotColor), style.NoShrink(true))
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				bodyText(cmp.Or(bot.Name, bot.Profile), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				sub := bot.Profile
				if len(bot.Chats) > 0 {
					sub = fmt.Sprintf("%s · %d %s", bot.Profile, len(bot.Chats), m.LarkChatsTitle())
				}
				mutedText(sub, style.Font(monoFont), style.SingleLine(true))
			})
			larkIdentityBadge(m, bot, p)
		})
		row.OnClick(func() {
			l.selectedBotID = bot.ID
			owner.closeLarkBotEditor()
			owner.closeLarkChatEditor()
			owner.markDirty()
		})
	}
	if matched == 0 && !(l.editing && l.draft.ID == "") {
		mutedText(m.LarkEmpty(), style.Padding(12, 8))
	}
}

// rolesDetailLarkPane 渲染「飞书应用」Tab 右栏：应用连接状态、默认单聊接待机器人与全部同事群分身总览。
func (a *app) rolesDetailLarkPane(m locales.Messages) {
	owner := a.rolesOwner()
	_, p := curPalette()
	l := &owner.lark

	// 确保选中态有效
	var cur *lark.BotConfig
	if len(l.bots) > 0 {
		for i := range l.bots {
			if l.bots[i].ID == l.selectedBotID {
				cur = &l.bots[i]
				break
			}
		}
		if cur == nil {
			l.selectedBotID = l.bots[0].ID
			cur = &l.bots[0]
		}
	}

	if l.editing {
		editKey := fmt.Sprint("lark-edit:", l.draft.ID, ":", l.botEditGen)
		ui.ScrollView().Key("rw-lark-bot-edit-scroll").TrackScroll(owner.rolesWin.detailScroll.get(editKey)).Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
			ui.Column().Style(style.Padding(16, 16, 24, 16), style.Gap(12)).Children(func() {
				if l.err != "" {
					smallText(l.err, style.Palette.Danger)
				}
				owner.larkBotEditor()
			})
		})
		return
	}

	if cur == nil {
		emptyState(nil, m.LarkTitle(), m.LarkEmpty(), func() {
			pressable(accentButton(m.LarkAddBot())).OnClick(func() { owner.startNewLarkBot(); owner.markDirty() })
		})
		return
	}

	bot := *cur
	st := l.statuses[bot.ID]
	stateLabel, _, stateColor := larkBotStateInfo(m, bot, st, p)

	// 顶部详情栏
	rolesDetailHeader("rw-lark-head", func() {
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				titleText(cmp.Or(bot.Name, bot.Profile), fsTitle)
				larkIdentityBadge(m, bot, p)
				rolesSoftBadge(stateLabel, stateColor)
			})
			smallText(bot.Profile, p.faint, style.Font(monoFont), style.SingleLine(true))
		})
		onSig := ui.NewSignal(bot.Enabled)
		ui.Switch(onSig, "").Key("rw-lark-en-" + bot.ID).Label(bot.Name).OnChange(func() {
			owner.toggleLarkBot(bot.ID, onSig.Peek())
			owner.markDirty()
		})
		pressable(textButton(m.LarkEditBot())).OnClick(func() { owner.openLarkBotEditor(bot); owner.markDirty() })
		pressable(pillDangerButton(m.LarkDeleteBot())).OnClick(func() { owner.deleteLarkBot(bot.ID); owner.markDirty() })
	})

	hline()

	ui.ScrollView().Key("rw-lark-detail-scroll").TrackScroll(owner.rolesWin.detailScroll.get("lark:"+bot.ID)).Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Padding(16), style.Gap(16)).Children(func() {
			if l.err != "" {
				rolesAlertBox(style.Palette.Danger, l.err)
			}
			if st.LastError != "" {
				rolesAlertBox(style.Palette.Danger, st.LastError)
			}

			// 应用连接与默认单聊摘要卡
			rolesSectionCard(8, func() {
				kvRow := func(label string, val func()) {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						mutedText(label, style.NoShrink(true))
						ui.Spacer()
						val()
					})
				}
				if l.owner != "" {
					kvRow(m.LarkOwnerLabel(), func() { mutedText(l.owner, style.Font(monoFont), style.Shrink(1)) })
				}
				if !bot.IsUserMode() {
					boundRole := owner.findGlobalRole(bot.TargetBotID)
					kvRow(m.LarkBindRole(), func() {
						if boundRole != nil {
							btn := ui.Row().Key("rw-lark-jump-dm-role").Style(style.Padding(4, 8), style.Gap(6), style.Radius(rSmall), style.Background(p.fill), style.Align(style.Center)).Role(ui.RoleButton).Focusable()
							btn.Children(func() {
								owner.roleAvatar(*boundRole, smallIcon())
								smallText(boundRole.Name, style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
							})
							btn.OnClick(func() { owner.openRolesWindowToRole(boundRole.ID) })
						} else {
							smallText(m.LarkRoleUnbound(), p.faint)
						}
					})
					if wl := owner.larkWorkspaceLabel(m, bot.WorkspaceID); wl != "" {
						kvRow(m.LarkFieldWorkspace(), func() { smallText(wl, style.Palette.Text, style.SingleLine(true)) })
					}
				}
			})

			// 个人飞书分身待审草稿卡（存在 pending 草稿时显示）
			if bot.IsUserMode() {
				var pending []lark.UserDraft
				for _, dr := range l.drafts {
					if dr.BotID == bot.ID && dr.Status == lark.DraftStatusPending {
						pending = append(pending, dr)
					}
				}
				if len(pending) > 0 {
					rolesSectionCard(10, func() {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							rolesFieldLabel(m.LarkUserDraftsTitle())
							rolesSoftBadge(m.LarkUserDraftsCount(fmt.Sprint(len(pending))), p.honey)
						})
						for _, dr := range pending {
							draft := dr
							editPtr := owner.draftEditPtr(draft)
							paused := isUserLoopPaused(st, draft.ChatID)
							ui.Column().Key("rw-lark-draft-"+draft.ID).Style(style.Padding(10, 12), style.Gap(6), style.Radius(rControl), style.Background(p.fill)).Children(func() {
								ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
									bodyText(cmp.Or(draft.ChatName, draft.ChatID), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1))
									if draft.SenderName != "" {
										mutedText(draft.SenderName, style.SingleLine(true))
									}
									if draft.Prefix != "" {
										smallText(draft.Prefix, p.faint, style.Font(monoFont), style.NoShrink(true))
									}
									ui.Spacer()
									if draft.DegradedReason != "" {
										smallText(draft.DegradedReason, p.honey, style.SingleLine(true))
									}
								})
								if draft.SourceText != "" {
									mutedText(draft.SourceText, style.SingleLine(true))
								}
								fieldArea(editPtr, m.LarkUserDraftsTitle(), sz(72)).Key("rw-lark-draft-text-" + draft.ID)
								ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
									if paused {
										pressable(textButton(m.LarkUserResumeLoop())).OnClick(func() {
											owner.resumeLarkUserLoop(bot.ID, draft.ChatID)
											owner.markDirty()
										})
									}
									ui.Spacer()
									busy := l.draftActing != ""
									skipBtn := compactButton(m.LarkUserDraftSkip())
									if !busy {
										pressable(skipBtn).OnClick(func() {
											owner.skipLarkDraft(draft.ID)
											owner.markDirty()
										})
									}
									sendBtn := accentButton(m.LarkUserDraftSend())
									if !busy {
										pressable(sendBtn).OnClick(func() {
											owner.approveLarkDraft(draft.ID, *editPtr)
											owner.markDirty()
										})
									}
								})
							})
						}
					})
				}
			}

			// 全部同事群分身总览卡
			rolesSectionCard(12, func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					rolesFieldLabel(m.LarkChatsTitle())
					smallText(m.LarkChatsHint(), p.faint, style.Shrink(1))
					ui.Spacer()
					pressable(compactButton(m.LarkAddChat())).OnClick(func() {
						owner.openLarkChatEditor(bot.ID, lark.ChatOverride{}, true)
						owner.markDirty()
					})
				})
				editingHere := l.chatEditing && l.chatEditOriginTab == 1 && l.chatBotID == bot.ID
				if len(bot.Chats) == 0 && !editingHere {
					smallText(m.LarkChatsEmpty(), p.faint)
				}
				for _, ch := range bot.Chats {
					ov := ch
					eff, noMention := bot.EffectiveForChat(ov.ChatID)
					chatRole := owner.findGlobalRole(eff.TargetBotID)
					ui.Row().Key("rw-lark-ov-"+bot.ID+"-"+ov.ChatID).Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
						if chatRole != nil {
							owner.roleAvatar(*chatRole, iconSize)
						}
						ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								bodyText(cmp.Or(ov.Name, ov.ChatID), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1))
								if bot.IsUserMode() && ov.IsP2P() {
									rolesSoftBadge(m.LarkChatTypeP2P(), p.sky)
								}
								larkChatModeBadge(m, bot, ov, eff, noMention, p)
								if ov.Name != "" {
									smallText(shortChatID(ov.ChatID), p.faint, style.Font(monoFont), style.NoShrink(true))
								}
							})
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								if chatRole != nil {
									rbtn := ui.Box().Key("rw-lark-ov-role-" + ov.ChatID).Role(ui.RoleButton).Focusable()
									rbtn.Children(func() {
										smallText(chatRole.Name, style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
									})
									rbtn.OnClick(func() { owner.openRolesWindowToRole(chatRole.ID) })
								}
								if wl := owner.larkWorkspaceLabel(m, eff.WorkspaceID); wl != "" {
									mutedText(wl, style.SingleLine(true))
								}
							})
						})
						if bot.IsUserMode() && isUserLoopPaused(st, ov.ChatID) {
							pressable(textButton(m.LarkUserResumeLoop())).OnClick(func() {
								owner.resumeLarkUserLoop(bot.ID, ov.ChatID)
								owner.markDirty()
							})
						}
						pressable(textButton(m.LarkEditBot())).OnClick(func() { owner.openLarkChatEditor(bot.ID, ov, false); owner.markDirty() })
						pressable(textButton(m.BotsUnbind())).OnClick(func() { owner.deleteLarkChat(bot.ID, ov.ChatID); owner.markDirty() })
					})
				}
				if editingHere {
					owner.larkChatEditor()
				}
			})
		})
	})
}

// larkIdentityBadge 区分展示飞书连接的身份模式：个人飞书分身（主强调色）与飞书应用机器人（信息蓝）。
func larkIdentityBadge(m locales.Messages, bot lark.BotConfig, p palette) {
	if bot.IsUserMode() {
		rolesBadge(m.LarkIdentityUserBadge(), p.tint, style.Palette.Accent)
		return
	}
	rolesSoftBadge(m.LarkIdentityBotBadge(), p.sky)
}

// larkChatModeBadge 按连接身份模式展示群聊徽章：个人飞书分身展示出站模式，机器人展示免 @ 触发状态。
func larkChatModeBadge(m locales.Messages, bot lark.BotConfig, ov lark.ChatOverride, eff lark.BotConfig, noMention bool, p palette) {
	if bot.IsUserMode() {
		if ov.EffectiveOutboundMode() == lark.OutboundAuto {
			rolesSoftBadge(m.LarkUserOutboundAuto(), p.sage)
		} else {
			rolesBadge(m.LarkUserOutboundDraft(), p.tint, style.Palette.Accent)
		}
		return
	}
	larkNoMentionBadge(m, eff, noMention, p)
}

// isUserLoopPaused 依据网关实时回报的 LoopStatuses 判断该同事群当前是否被防死循环安全阀暂停。
func isUserLoopPaused(st lark.BotStatus, chatID string) bool {
	for _, ls := range st.LoopStatuses {
		if ls.ChatID == chatID && ls.Paused {
			return true
		}
	}
	return false
}

// isBotSidebarSummary 判断该讨论是否属于桌面侧栏可见的机器人 1:1 直聊或活跃飞书会话（彻底过滤旧多人群聊）。
func isBotSidebarSummary(s discSummary) bool {
	if s.Mirror {
		return false
	}
	return s.BotID != "" || s.Lark
}

// matchRoleDirectSummaries 返回归属指定机器人的全部活跃并行 1:1 直聊（含关联飞书单聊），按最近活跃倒序去重。
func (a *app) matchRoleDirectSummaries(r store.Bot) []discSummary {
	var out []discSummary
	seen := map[string]bool{}
	for _, s := range a.disc.list {
		if s.Status == "archived" || s.Mirror {
			continue
		}
		if s.BotID == r.ID {
			out = append(out, s)
			seen[s.Key] = true
		}
	}
	for _, b := range a.lark.bots {
		if b.TargetBotID != r.ID || b.IsUserMode() {
			continue
		}
		for _, s := range a.disc.list {
			if s.Status != "archived" && !s.Mirror && s.Lark && s.LarkBotID == b.ID && s.LarkChatType == "p2p" && !seen[s.Key] {
				out = append(out, s)
				seen[s.Key] = true
			}
		}
	}
	slices.SortFunc(out, func(x, y discSummary) int {
		if x.Changed != y.Changed {
			return cmp.Compare(y.Changed, x.Changed)
		}
		return cmp.Compare(y.CreatedAt.UnixNano(), x.CreatedAt.UnixNano())
	})
	return out
}

// roleHasLarkDM 报告该机器人是否已绑定任意飞书应用的默认单聊接待。
func (a *app) roleHasLarkDM(roleID string) bool {
	for _, b := range a.lark.bots {
		if b.TargetBotID == roleID {
			return true
		}
	}
	return false
}
