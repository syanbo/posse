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
	"github.com/kubai087/kubai-icons/packages/mygo/kubai"

	"posse/internal/agent"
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

// openRolesWindowExportBot 唤起「机器人」管理窗、定位到指定机器人并打开分享弹窗（经未保存守卫保护防双模态叠出）。
func (a *app) openRolesWindowExportBot(roleID string) {
	a.openRolesWindowTab(0, func(owner *app) {
		if roleID == "" {
			return
		}
		owner.selectRoleInWindow(roleID)
		if r := owner.findGlobalRole(roleID); r != nil {
			owner.openBotExportDialog(*r)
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
		if s.Status != "archived" && s.BotID == roleID {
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
		owner.confirm(m.BotsResetThisChat(), m.BotsNewChatActiveConfirm(), m.BotsResetThisChat(), func() {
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
	if next.OwnerDM != nil {
		next.OwnerDM.TargetBotID = ""
	}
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
	if st.NeedsReauth {
		return m.LarkStateNeedsReauth(), style.Palette.Danger, style.Palette.Danger
	}
	if st.MsgReady && st.CardReady && (!bot.TaskAgentEnabled() || st.TaskReady) {
		return m.LarkStateReady(), p.sage, p.sage
	}
	return m.LarkStateConnecting(), p.honey, p.honey
}

// larkTaskAgentStateInfo 返回飞书任务智能体入口的展示文案与状态色。
func larkTaskAgentStateInfo(m locales.Messages, bot lark.BotConfig, st lark.BotStatus, p palette) (string, style.Color) {
	if !bot.TaskAgentEnabled() {
		return m.LarkTaskAgentStateOff(), style.Palette.TextMuted
	}
	switch st.TaskAgentState {
	case lark.TaskAgentStateReady:
		return m.LarkTaskAgentStateReady(), p.sage
	case lark.TaskAgentStateNotRegistered:
		return m.LarkTaskAgentStateNotRegistered(), p.honey
	case lark.TaskAgentStateScopeMissing:
		return m.LarkTaskAgentStateScopeMissing(), style.Palette.Danger
	case lark.TaskAgentStateError:
		return m.LarkTaskAgentStateError(), style.Palette.Danger
	case lark.TaskAgentStateDisabled:
		return m.LarkTaskAgentStateOff(), style.Palette.TextMuted
	default:
		if st.TaskReady {
			return m.LarkTaskAgentStateReady(), p.sage
		}
		if bot.TaskAgent != nil && !bot.TaskAgent.Registered {
			return m.LarkTaskAgentStateNotRegistered(), p.honey
		}
		return m.LarkTaskAgentStateConnecting(), p.honey
	}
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
	var taskApps []lark.BotConfig
	for _, b := range l.bots {
		if !b.IsUserMode() && b.TargetBotID == roleID {
			dms = append(dms, b)
		}
		if !b.IsUserMode() && b.TaskAgentEnabled() && b.EffectiveForTask(true).TargetBotID == roleID {
			taskApps = append(taskApps, b)
		}
		for _, ch := range b.Chats {
			if cmp.Or(ch.TargetBotID, b.TargetBotID) == roleID {
				grps = append(grps, grpRef{bot: b, ov: ch})
			}
		}
	}

	rolesSectionCard(12, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			rolesFieldLabel(m.BotsLarkDeployTitle())
			ui.Spacer()
			if len(l.bots) == 0 {
				pressable(textButton(m.BotsTabLarkApps())).OnClick(func() { owner.openRolesWindowToLark("") })
			} else {
				pressable(compactButton(m.BotsLarkDeployAdd())).OnClick(func() {
					defWS := ""
					if r := owner.findGlobalRole(roleID); r != nil {
						defWS = r.DefaultWorkspaceID
					}
					owner.openLarkChatEditor(l.bots[0].ID, lark.ChatOverride{
						TargetBotID: roleID, WorkspaceID: defWS, TriggerPolicy: lark.TriggerGroup,
					}, true)
					owner.markRolesDirty()
				})
			}
		})

		if len(dms) == 0 && len(grps) == 0 && len(taskApps) == 0 {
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
				pressable(textButton(m.BotsUnbind())).OnClick(func() { owner.unbindRoleFromLarkDM(bot); owner.markRolesDirty() })
			})
		}

		for _, bot := range taskApps {
			bot := bot
			ui.Row().Key("rw-ltask-"+bot.ID).Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
				rolesSoftBadge(m.BotsLarkTaskBadge(), p.sky)
				ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					bodyText(cmp.Or(bot.Name, bot.Profile), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
					mutedText(bot.Profile, style.Font(monoFont), style.SingleLine(true))
				})
				pressable(textButton(m.BotsTabLarkApps())).OnClick(func() { owner.openRolesWindowToLark(bot.ID) })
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
				pressable(textButton(m.LarkEditBot())).OnClick(func() { owner.openLarkChatEditor(bot.ID, ov, false); owner.markRolesDirty() })
				pressable(textButton(m.BotsUnbind())).OnClick(func() { owner.deleteLarkChat(bot.ID, ov.ChatID); owner.markRolesDirty() })
			})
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
			owner.closeLarkTaskAgentEditor()
			owner.closeLarkRotateSecret()
			owner.closeLarkStyleLearn()
			l.setup.testCardErr = ""
			owner.markRolesDirty()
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
		emptyStateKubai(kubai.MessagesSquare(), m.LarkTitle(), m.LarkEmpty(), func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				pressable(textButton(m.LarkAddBot())).OnClick(func() { owner.openLarkBotSetupWizard() })
				pressable(textButton(m.LarkSetupUserButton())).OnClick(func() { owner.openLarkSetupWizard() })
			})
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
			owner.markRolesDirty()
		})
		pressable(textButton(m.LarkEditBot())).OnClick(func() { owner.openLarkBotEditor(bot); owner.markRolesDirty() })
		pressable(pillDangerButton(m.LarkDeleteBot())).OnClick(func() { owner.deleteLarkBot(bot.ID); owner.markRolesDirty() })
	})

	hline()

	ui.ScrollView().Key("rw-lark-detail-scroll").TrackScroll(owner.rolesWin.detailScroll.get("lark:"+bot.ID)).Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Padding(16), style.Gap(16)).Children(func() {
			if l.err != "" {
				rolesAlertBox(style.Palette.Danger, l.err)
			}
			if st.LastError != "" && !(bot.IsUserMode() && st.NeedsReauth) {
				rolesAlertBox(style.Palette.Danger, st.LastError)
			}

			// Phase 2：个人分身授权失效提示 + 一键重新授权 / Secret 轮换入口
			if bot.IsUserMode() && st.NeedsReauth {
				rolesSectionCard(8, func() {
					rolesAlertBox(style.Palette.Danger, m.LarkUserReauthNeeded())
					if st.LastError != "" {
						smallText(st.LastError, p.faint, style.Font(monoFont))
					}
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
						pressable(accentButton(m.LarkUserReauthNow())).Key("rw-lark-reauth-" + bot.ID).OnClick(func() {
							owner.openLarkSetupReauth(bot)
						})
						if l.setup.rotateBotID != bot.ID {
							pressable(textButton(m.LarkUserRotateSecret())).Key("rw-lark-rotate-" + bot.ID).OnClick(func() {
								owner.openLarkRotateSecret(bot)
							})
						}
					})
				})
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
				connOwner := lark.Config{OwnerOpenID: l.owner, Bots: l.bots}.OwnerOpenIDForBot(bot)
				if connOwner != "" {
					kvRow(m.LarkOwnerLabel(), func() { mutedText(connOwner, style.Font(monoFont), style.Shrink(1)) })
				}
				if bot.IsUserMode() {
					showRotateTrigger := !st.NeedsReauth && l.setup.rotateBotID != bot.ID
					if l.setup.rotateDoneBotID == bot.ID || showRotateTrigger {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							if l.setup.rotateDoneBotID == bot.ID {
								smallText(m.LarkRotateSecretDone(), p.sage)
							}
							ui.Spacer()
							if showRotateTrigger {
								pressable(compactButton(m.LarkUserRotateSecret())).OnClick(func() {
									owner.openLarkRotateSecret(bot)
								})
							}
						})
					}
					if l.setup.rotateBotID == bot.ID {
						ui.Column().Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill)).Children(func() {
							smallText(m.LarkRotateSecretTitle(bot.Profile), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)))
							if l.setup.rotateAppID == "" {
								larkLabeledInputRow(m.LarkSetupAppID(), &l.setup.rotateAppID, "cli_xxxxxxxxxxxx", owner.markRolesDirty)
							}
							in := fieldInput(&l.setup.rotateSecret, m.LarkSetupAppSecretPlaceholder()).Password(true)
							in.Element.Key("rw-lark-rotate-secret-input")
							in.OnChange(owner.markRolesDirty)
							if l.setup.rotateErr != "" {
								smallText(l.setup.rotateErr, style.Palette.Danger)
							}
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								ui.Spacer()
								pressable(textButton(m.LarkCancel())).Disabled(l.setup.rotateBusy).OnClick(func() {
									owner.closeLarkRotateSecret()
									owner.markRolesDirty()
								})
								canRot := !l.setup.rotateBusy && strings.TrimSpace(l.setup.rotateAppID) != "" && strings.TrimSpace(l.setup.rotateSecret) != ""
								pressable(accentButton(m.LarkRotateSecretSubmit())).Disabled(!canRot).OnClick(func() {
									owner.submitLarkRotateSecret()
								})
							})
						})
					}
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

			// 飞书任务智能体配置与注册卡（仅自建应用机器人支持）
			if !bot.IsUserMode() {
				owner.larkTaskAgentCard(m, bot, st, p)
			}

			// Phase 2：Bot 模式详情页连接与卡片回调验收（复用运行中网关，不另起短时探针）
			if !bot.IsUserMode() {
				rolesSectionCard(8, func() {
					rolesFieldLabel(m.LarkBotVerifyTitle())
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						bodyText(m.LarkBotVerifyMsgStream(), style.Grow(1), style.Shrink(1), style.SingleLine(true))
						if !bot.Enabled {
							rolesSoftBadge(m.LarkStateOff(), style.Palette.TextMuted)
						} else if st.MsgReady {
							rolesSoftBadge(m.LarkSetupReadyBadge(), p.sage)
						} else {
							rolesSoftBadge(m.LarkStateConnecting(), p.honey)
						}
					})
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						bodyText(m.LarkBotVerifyCardStream(), style.Grow(1), style.Shrink(1), style.SingleLine(true))
						if !bot.Enabled {
							rolesSoftBadge(m.LarkStateOff(), style.Palette.TextMuted)
						} else if st.CardReady {
							rolesSoftBadge(m.LarkSetupReadyBadge(), p.sage)
						} else {
							rolesSoftBadge(m.LarkStateConnecting(), p.honey)
						}
					})
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						bodyText(m.LarkBotVerifyCardTest(), style.Grow(1), style.Shrink(1), style.SingleLine(true))
						if st.TestCardVerified {
							rolesSoftBadge(m.LarkBotTestCardVerified(), p.sage)
						} else {
							sending := l.setup.testCardSending == bot.ID
							lbl := m.LarkBotSendTestCard()
							if sending {
								lbl = m.LarkBotSendingTestCard()
							}
							canSend := bot.Enabled && st.MsgReady && st.CardReady && !sending
							pressable(compactButton(lbl)).Key("rw-lark-test-card-" + bot.ID).Disabled(!canSend).OnClick(func() {
								owner.sendLarkBotTestCard(bot.ID)
							})
						}
					})
					if st.TestCardSentAt > 0 && !st.TestCardVerified {
						c := ui.Current()
						ui.OnCleanup(c.After(3*time.Second, func() {
							owner.loadLark()
							owner.markRolesDirty()
						}))
						smallText(m.LarkBotTestCardSent(), p.sky)
					}
					if l.setup.testCardErr != "" {
						smallText(l.setup.testCardErr, style.Palette.Danger)
					}
				})
			}

			// Phase 3：个人飞书分身详情页复用口吻与 stop-slop 状态卡（含空骨架创建、SHA-256 安装与采样学习入口）
			if bot.IsUserMode() {
				rolesSectionCard(8, func() {
					rolesFieldLabel(m.SettingsStyleTitle())
					owner.renderLarkStyleStatusBody(m, p, &bot)
				})
			}

			// 个人飞书分身待审草稿卡（存在 pending 草稿时显示）
			if bot.IsUserMode() {
				var pending []lark.UserDraft
				for _, dr := range l.drafts {
					if dr.BotID == bot.ID && dr.Status == lark.DraftStatusPending {
						pending = append(pending, dr)
					}
				}
				if len(pending) > 0 {
					rolesSectionCard(8, func() {
						ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
							rolesFieldLabel(m.LarkUserDraftsTitle())
							rolesSoftBadge(m.LarkUserDraftsCount(fmt.Sprint(len(pending))), p.honey)
						})
						for _, dr := range pending {
							draft := dr
							editPtr := owner.draftEditPtr(draft)
							paused := isUserLoopPaused(st, draft.ChatID)
							ui.Column().Key("rw-lark-draft-"+draft.ID).Style(style.Padding(8, 12), style.Gap(6), style.Radius(rControl), style.Background(p.fill)).Children(func() {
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
								draftSig := ptrSignal(editPtr, nil)
								fieldAreaSig(draftSig, m.LarkUserDraftsTitle(), sz(72)).Key("rw-lark-draft-text-" + draft.ID).OnChange(func() {
									*editPtr = draftSig.Peek()
								})
								ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
									if paused {
										pressable(textButton(m.LarkUserResumeLoop())).OnClick(func() {
											owner.resumeLarkUserLoop(bot.ID, draft.ChatID)
											owner.markRolesDirty()
										})
									}
									ui.Spacer()
									busy := l.draftActing != ""
									skipBtn := compactButton(m.LarkUserDraftSkip())
									if !busy {
										pressable(skipBtn).OnClick(func() {
											owner.skipLarkDraft(draft.ID)
											owner.markRolesDirty()
										})
									}
									pressable(accentButton(m.LarkUserDraftSend())).Disabled(func() bool {
										return l.draftActing != "" || strings.TrimSpace(draftSig.Get()) == ""
									}).OnClick(func() {
										txt := strings.TrimSpace(draftSig.Peek())
										if l.draftActing != "" || txt == "" {
											return
										}
										owner.approveLarkDraft(draft.ID, txt)
										owner.markRolesDirty()
									})
								})
							})
						}
					})
				}
			}

			// 全部群/私聊分身总览卡
			rolesSectionCard(12, func() {
				chatsTitle, chatsHint, addChatLabel, chatsEmpty := m.LarkChatsTitle(), m.LarkChatsHint(), m.LarkAddChat(), m.LarkChatsEmpty()
				if bot.IsUserMode() {
					chatsTitle, chatsHint, addChatLabel, chatsEmpty = m.LarkUserChatsTitle(), m.LarkUserChatsHint(), m.LarkUserAddChat(), m.LarkUserChatsEmpty()
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					rolesFieldLabel(chatsTitle)
					smallText(chatsHint, p.faint, style.Shrink(1))
					ui.Spacer()
					pressable(compactButton(addChatLabel)).OnClick(func() {
						owner.openLarkChatEditor(bot.ID, lark.ChatOverride{}, true)
						owner.markRolesDirty()
					})
				})
				if len(bot.Chats) == 0 {
					smallText(chatsEmpty, p.faint)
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
								owner.markRolesDirty()
							})
						}
						pressable(textButton(m.LarkEditBot())).OnClick(func() { owner.openLarkChatEditor(bot.ID, ov, false); owner.markRolesDirty() })
						pressable(textButton(m.BotsUnbind())).OnClick(func() { owner.deleteLarkChat(bot.ID, ov.ChatID); owner.markRolesDirty() })
					})
				}
			})
		})
	})
}

// larkTaskAgentCard 在飞书应用详情页渲染「飞书任务智能体」专用卡片：
// 提供开关、侧栏注册/注销按钮、权限与触发策略摘要，以及原地展开的内联编辑表单。
func (a *app) larkTaskAgentCard(m locales.Messages, bot lark.BotConfig, st lark.BotStatus, p palette) {
	l := &a.lark
	editing := l.taskEditBotID == bot.ID
	stateLabel, stateCol := larkTaskAgentStateInfo(m, bot, st, p)
	registered := bot.TaskAgent != nil && bot.TaskAgent.Registered
	acting := l.taskActing == bot.ID

	rolesSectionCard(8, func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			rolesFieldLabel(m.LarkTaskAgentTitle())
			rolesSoftBadge(stateLabel, stateCol)
			ui.Spacer()
			if !editing {
				pressable(textButton(m.LarkEditBot())).Key("rw-lark-task-edit-" + bot.ID).OnClick(func() {
					a.openLarkTaskAgentEditor(bot)
					a.markRolesDirty()
				})
			}
			enVal := bot.TaskAgentEnabled()
			if editing {
				enVal = l.taskDraft.Enabled
			}
			onSig := ui.NewSignal(enVal)
			ui.Switch(onSig, "").Key("rw-lark-task-en-" + bot.ID).Label(m.LarkTaskAgentTitle()).Disabled(func() bool {
				return l.saving
			}).OnChange(func() {
				if editing {
					l.taskDraft.Enabled = onSig.Peek()
				} else {
					a.toggleLarkTaskAgent(bot, onSig.Peek())
				}
				a.markRolesDirty()
			})
		})

		smallText(m.LarkTaskAgentHint(), p.faint)

		if st.TaskLastError != "" {
			rolesAlertBox(style.Palette.Danger, st.TaskLastError)
		}

		// 飞书任务侧栏注册状态与显式注册/注销操作
		ui.Row().Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
			mutedText(m.LarkTaskAgentSidebarLabel(), style.NoShrink(true))
			if registered {
				rolesSoftBadge(m.LarkTaskAgentRegisteredBadge(), p.sage)
			} else {
				rolesSoftBadge(m.LarkTaskAgentUnregisteredBadge(), p.honey)
			}
			ui.Spacer()
			if registered {
				btn := compactButton(m.LarkTaskAgentUnregister()).Key("rw-lark-task-unreg-" + bot.ID)
				if !acting {
					pressable(btn).OnClick(func() {
						a.unregisterLarkTaskAgent(bot.ID)
						a.markRolesDirty()
					})
				} else {
					btn.Disabled(true)
				}
			} else {
				btn := compactButton(m.LarkTaskAgentRegister()).Key("rw-lark-task-reg-" + bot.ID)
				if !acting {
					pressable(btn).OnClick(func() {
						a.registerLarkTaskAgent(bot.ID)
						a.markRolesDirty()
					})
				} else {
					btn.Disabled(true)
				}
			}
		})

		if editing {
			d := &l.taskDraft
			a.larkRoleRow("rw-lark-task-role-"+bot.ID, true, true, &d.TargetBotID)
			a.larkWorkspaceRow("rw-lark-task-ws-"+bot.ID, true, &d.WorkspaceID, l.taskWSPicking, l.taskWSErr, func() {
				a.pickLarkWorkspaceFolder(m, larkPickTask)
			})

			permIdx := 0
			if d.MaxPermission == lark.PermAsk {
				permIdx = 1
			}
			askBlocked := d.MaxPermission == lark.PermAsk && bot.EffectiveApprovalChatID() == ""
			ui.Column().Style(style.Gap(4)).Children(func() {
				settingsRow(m.LarkTaskAgentMaxPermLabel(), func() {
					segmented(&permIdx, m.LarkTaskAgentMaxPermLabel(), m.LarkTaskAgentPermReadOnly(), m.LarkTaskAgentPermAsk()).OnChange(func() {
						if permIdx == 1 {
							d.MaxPermission = lark.PermAsk
						} else {
							d.MaxPermission = lark.PermReadOnly
						}
						a.markRolesDirty()
					})
				})
				if askBlocked {
					smallText(m.LarkTaskAgentApprovalRequiredHint(), style.Palette.Danger)
				}
			})

			trustIdx := 0
			if d.TrustPolicy == lark.TaskTrustAllowlist {
				trustIdx = 1
			}
			settingsRow(m.LarkTaskAgentTrustLabel(), func() {
				segmented(&trustIdx, m.LarkTaskAgentTrustLabel(), m.LarkTaskAgentTrustOwner(), m.LarkTaskAgentTrustAllowlist()).OnChange(func() {
					if trustIdx == 1 {
						d.TrustPolicy = lark.TaskTrustAllowlist
					} else {
						d.TrustPolicy = lark.TaskTrustOwnerOnly
					}
					a.markRolesDirty()
				})
			})
			if d.TrustPolicy == lark.TaskTrustAllowlist {
				a.larkAllowlistEditor("rw-lark-task-allow-"+bot.ID, &d.AllowedUsers, &l.taskAllowInput, m.LarkAllowlistOwnerHint(), bot.ID, "")
			}

			syncSig := ui.NewSignal(d.EffectiveSyncSteps())
			settingsRow(m.LarkTaskAgentSyncSteps(), func() {
				ui.Switch(syncSig, "").Key("rw-lark-task-steps-" + bot.ID).Label(m.LarkTaskAgentSyncSteps()).OnChange(func() {
					v := syncSig.Peek()
					d.SyncSteps = &v
					a.markRolesDirty()
				})
			})
			ackSig := ui.NewSignal(d.AckComment)
			settingsRow(m.LarkTaskAgentAckComment(), func() {
				ui.Switch(ackSig, "").Key("rw-lark-task-ack-" + bot.ID).Label(m.LarkTaskAgentAckComment()).OnChange(func() {
					d.AckComment = ackSig.Peek()
					a.markRolesDirty()
				})
			})
			fileSig := ui.NewSignal(d.AllowFileDelivery)
			settingsRow(m.LarkTaskAgentAllowFileDelivery(), func() {
				ui.Switch(fileSig, "").Key("rw-lark-task-file-" + bot.ID).Label(m.LarkTaskAgentAllowFileDelivery()).OnChange(func() {
					d.AllowFileDelivery = fileSig.Peek()
					a.markRolesDirty()
				})
			})

			canSave := !l.saving && !l.taskWSPicking && !askBlocked
			larkEditorFooter(m.LarkCancel(), func() {
				a.closeLarkTaskAgentEditor()
				a.markRolesDirty()
			}, canSave, m.LarkSave(), func() {
				addAllowlistIDs(&d.AllowedUsers, l.taskAllowInput)
				l.taskAllowInput = ""
				next := lark.CloneBot(bot)
				ta := *d
				ta.AllowedUsers = append([]string(nil), d.AllowedUsers...)
				if d.SyncSteps != nil {
					v := *d.SyncSteps
					ta.SyncSteps = &v
				}
				// 保留最新注册态，避免编辑期间并发注册或注销被旧草稿覆盖
				if bot.TaskAgent != nil {
					ta.Registered = bot.TaskAgent.Registered
				}
				next.TaskAgent = &ta
				a.saveLarkBot(next)
				a.markRolesDirty()
			})
			return
		}

		// 只读摘要视图
		kvRow := func(label string, val func()) {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				mutedText(label, style.NoShrink(true))
				ui.Spacer()
				val()
			})
		}
		eff := bot.EffectiveForTask(true)
		taskRole := a.findGlobalRole(eff.TargetBotID)
		explicitRole := bot.TaskAgent != nil && bot.TaskAgent.TargetBotID != ""
		kvRow(m.LarkBindRole(), func() {
			if taskRole != nil {
				btn := ui.Row().Key("rw-lark-jump-task-role-"+bot.ID).Style(style.Padding(4, 8), style.Gap(6), style.Radius(rSmall), style.Background(p.fill), style.Align(style.Center)).Role(ui.RoleButton).Focusable()
				btn.Children(func() {
					a.roleAvatar(*taskRole, smallIcon())
					lbl := taskRole.Name
					if !explicitRole {
						lbl += " · " + m.LarkTaskAgentInheritDefault()
					}
					smallText(lbl, style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				})
				btn.OnClick(func() { a.openRolesWindowToRole(taskRole.ID) })
			} else {
				smallText(m.LarkRoleUnbound(), p.faint)
			}
		})
		if wl := a.larkWorkspaceLabel(m, eff.WorkspaceID); wl != "" {
			explicitWS := bot.TaskAgent != nil && bot.TaskAgent.WorkspaceID != ""
			if !explicitWS {
				wl += " · " + m.LarkTaskAgentInheritDefault()
			}
			kvRow(m.LarkFieldWorkspace(), func() { smallText(wl, style.Palette.Text, style.SingleLine(true)) })
		}

		permLabel := m.LarkTaskAgentPermReadOnly()
		permCol := p.sky
		if bot.TaskAgent != nil && bot.TaskAgent.MaxPermission == lark.PermAsk {
			permLabel = m.LarkTaskAgentPermAsk()
			permCol = p.honey
		}
		kvRow(m.LarkTaskAgentMaxPermLabel(), func() {
			rolesSoftBadge(permLabel, permCol)
		})

		trustLabel := m.LarkTaskAgentTrustOwner()
		if bot.TaskAgent != nil && bot.TaskAgent.TrustPolicy == lark.TaskTrustAllowlist {
			trustLabel = fmt.Sprintf("%s (%d)", m.LarkTaskAgentTrustAllowlist(), len(bot.TaskAgent.AllowedUsers))
		}
		kvRow(m.LarkTaskAgentTrustLabel(), func() {
			smallText(trustLabel, style.Palette.Text, style.SingleLine(true))
		})

		ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
			if bot.TaskAgent.EffectiveSyncSteps() {
				rolesSoftBadge(m.LarkTaskAgentSyncSteps(), p.sage)
			}
			if bot.TaskAgent != nil && bot.TaskAgent.AckComment {
				rolesSoftBadge(m.LarkTaskAgentAckComment(), p.sky)
			}
			if bot.TaskAgent != nil && bot.TaskAgent.AllowFileDelivery {
				rolesSoftBadge(m.LarkTaskAgentAllowFileDelivery(), p.honey)
			}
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

// larkChatModeBadge 按连接身份模式展示群聊徽章：个人飞书分身展示出站模式与未绑机器人时的生效权限，应用机器人展示免 @ 状态，两者均展示收敛后的群沙箱下限。
func larkChatModeBadge(m locales.Messages, bot lark.BotConfig, ov lark.ChatOverride, eff lark.BotConfig, noMention bool, p palette) {
	effPerm := ""
	if bot.IsUserMode() {
		if ov.EffectiveOutboundMode() == lark.OutboundAuto {
			rolesSoftBadge(m.LarkUserOutboundAuto(), p.sage)
		} else {
			rolesBadge(m.LarkUserOutboundDraft(), p.tint, style.Palette.Accent)
		}
		if ov.TargetBotID == "" {
			pol := agent.EffectivePolicy(eff.PermissionMode, "", eff.EffectiveMaxPerm, eff.EffectiveMinSandbox, "")
			effPerm = pol.Permission
			switch effPerm {
			case lark.PermReadOnly:
				rolesSoftBadge(m.BotsPermReadOnly(), p.sky)
			case lark.PermSkip:
				rolesBadge(m.BotsPermSkip(), p.fill, style.Palette.TextMuted)
			default:
				rolesSoftBadge(m.BotsPermAsk(), p.honey)
			}
		}
	} else {
		larkNoMentionBadge(m, eff, noMention, p)
	}
	if minSB := strings.ToLower(strings.TrimSpace(eff.EffectiveMinSandbox)); minSB != "" {
		if effPerm == lark.PermReadOnly {
			minSB = lark.SandboxReadOnly
		}
		switch minSB {
		case lark.SandboxReadOnly:
			rolesSoftBadge(m.LarkChatMinSandboxBadge(m.LarkMinSandboxReadOnly()), p.sky)
		case lark.SandboxWorkspace:
			rolesSoftBadge(m.LarkChatMinSandboxBadge(m.LarkMinSandboxWorkspace()), p.sage)
		case lark.SandboxHost:
			rolesBadge(m.LarkChatMinSandboxBadge(m.LarkMinSandboxHost()), p.fill, style.Palette.TextMuted)
		}
	}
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
	return s.BotID != "" || s.Lark
}

// matchRoleDirectSummaries 返回归属指定机器人的全部活跃并行 1:1 直聊（含关联飞书单聊），按最近活跃倒序去重。
func (a *app) matchRoleDirectSummaries(r store.Bot) []discSummary {
	var out []discSummary
	seen := map[string]bool{}
	for _, s := range a.disc.list {
		if s.Status == "archived" {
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
			if s.Status != "archived" && s.Lark && s.LarkBotID == b.ID && s.LarkChatType == "p2p" && !seen[s.Key] {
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

// roleHasLarkDM 报告该机器人是否已绑定任意飞书应用的默认单聊接待（个人飞书分身不承接默认单聊）。
func (a *app) roleHasLarkDM(roleID string) bool {
	for _, b := range a.lark.bots {
		if !b.IsUserMode() && b.TargetBotID == roleID {
			return true
		}
	}
	return false
}
