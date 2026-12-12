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

// openRolesWindowNewBot 唤起「机器人」管理窗并直接进入新建机器人草稿态（供侧栏 +、全局 + 与管理窗复用）。
func (a *app) openRolesWindowNewBot() {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.openRolesWindow()
	owner.guardRolesWindowLeave(func() {
		owner.rolesWin.tab = 0
		owner.startNewRoleDraftInWindow()
	})
}

// openRolesWindowToRole 唤起「机器人」管理窗并定位到指定机器人。
func (a *app) openRolesWindowToRole(roleID string) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.openRolesWindow()
	owner.guardRolesWindowLeave(func() {
		owner.rolesWin.tab = 0
		if roleID != "" {
			owner.selectRoleInWindow(roleID)
		}
	})
}

// openRolesWindowToLark 唤起「机器人」管理窗并切到「飞书应用」Tab（可选定位指定飞书应用）。
func (a *app) openRolesWindowToLark(botID string) {
	owner := a.rolesOwner()
	if owner == nil {
		return
	}
	owner.openRolesWindow()
	owner.guardRolesWindowLeave(func() {
		owner.rolesWin.tab = 1
		if botID != "" {
			owner.lark.selectedBotID = botID
		}
		if !owner.lark.loaded || time.Since(owner.lark.loadedAt) > 10*time.Second {
			owner.loadLark()
		}
		owner.invalidateRolesWindow()
	})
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
		if s.Status == "archived" || s.Mirror {
			continue
		}
		if s.BotID == roleID {
			owner.openDiscTab(s.Key)
			owner.focusMainWindow()
			return
		}
	}
	if owner.rolesWin.botChatOpening == roleID {
		return
	}
	owner.rolesWin.botChatOpening = roleID
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		var out struct {
			Discussion struct {
				Key string `json:"key"`
			} `json:"discussion"`
		}
		err := owner.c.Call(ctx, "bot.chat.open", map[string]string{"id": roleID}, &out)
		cancel()
		owner.update(func() {
			if owner.rolesWin.botChatOpening == roleID {
				owner.rolesWin.botChatOpening = ""
			}
			if err != nil {
				msg := errtext.Text(err)
				owner.err = msg
				owner.roles.err = msg
				return
			}
			owner.err = ""
			owner.roles.err = ""
			if out.Discussion.Key != "" {
				owner.discSeq.Store(0)
				owner.wakePoll()
				owner.openDiscTab(out.Discussion.Key)
				owner.focusMainWindow()
			}
		})
	}()
}

// createBotChat 为指定机器人新建一条并行 1:1 会话，可显式指定工作项目/工作区（留空则使用机器人默认工作区）。
func (a *app) createBotChat(roleID, workspaceID string) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || strings.TrimSpace(roleID) == "" {
		return
	}
	reqKey := roleID + "\x00" + strings.TrimSpace(workspaceID)
	if owner.rolesWin.botChatOpening == reqKey {
		return
	}
	owner.rolesWin.botChatOpening = reqKey
	params := map[string]string{"id": roleID}
	if ws := strings.TrimSpace(workspaceID); ws != "" {
		params["workspaceId"] = ws
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		var out struct {
			Discussion struct {
				Key string `json:"key"`
			} `json:"discussion"`
		}
		err := owner.c.Call(ctx, "bot.chat.create", params, &out)
		cancel()
		owner.update(func() {
			if owner.rolesWin.botChatOpening == reqKey {
				owner.rolesWin.botChatOpening = ""
			}
			if err != nil {
				msg := errtext.Text(err)
				owner.err = msg
				owner.roles.err = msg
				return
			}
			owner.err = ""
			owner.roles.err = ""
			if out.Discussion.Key != "" {
				owner.pinHotBot(roleID)
				*owner.botTreeOpenPtr(roleID) = true
				owner.discSeq.Store(0)
				owner.wakePoll()
				owner.openDiscTab(out.Discussion.Key)
				owner.focusMainWindow()
			}
		})
	}()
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
			label := a.botWorkspaceOptionLabel(m, w)
			it := pm.Item(label).Icon(iconFolder)
			if currentWSID != "" {
				it.Checked(w.ID == currentWSID)
			}
			if it.Chosen() {
				onPick(w.ID)
			}
			addedProject = true
		}
	}
	if len(scratchWS) > 0 {
		if addedProject {
			pm.Separator()
		}
		for _, w := range scratchWS {
			label := a.botWorkspaceOptionLabel(m, w)
			it := pm.Item(label).Icon(iconScratch)
			if currentWSID != "" {
				it.Checked(w.ID == currentWSID)
			}
			if it.Chosen() {
				onPick(w.ID)
			}
		}
	}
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
	runReset := func() {
		if owner.rolesWin.botChatResetting == reqKey {
			return
		}
		owner.rolesWin.botChatResetting = reqKey
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			var out struct {
				Archived   string `json:"archived"`
				Discussion struct {
					Key string `json:"key"`
				} `json:"discussion"`
			}
			err := owner.c.Call(ctx, "bot.chat.reset", map[string]string{
				"id":         roleID,
				"discussion": discKey,
			}, &out)
			cancel()
			owner.update(func() {
				if owner.rolesWin.botChatResetting == reqKey {
					owner.rolesWin.botChatResetting = ""
				}
				if err != nil {
					msg := errtext.Text(err)
					owner.err = msg
					owner.roles.err = msg
					return
				}
				owner.err = ""
				owner.roles.err = ""
				owner.discSeq.Store(0)
				owner.wakePoll()
				if out.Discussion.Key != "" {
					owner.openDiscTab(out.Discussion.Key)
				}
			})
		}()
	}
	if hasActive {
		m := appL()
		owner.confirm(m.BotsNewChat(), m.BotsNewChatActiveConfirm(), m.BotsNewChat(), runReset)
		return
	}
	runReset()
}

// unbindRoleFromLarkDM 解除指定飞书应用默认单聊对该机器人的绑定。
func (a *app) unbindRoleFromLarkDM(bot lark.BotConfig) {
	next := lark.CloneBot(bot)
	next.TargetBotID = ""
	a.saveLarkBot(next)
}

// roleLarkDeployCard 在机器人详情页直接展示与管理该机器人接管的飞书单聊与同事群分身（原地派驻/解绑，零跨窗跳转）。
func (a *app) roleLarkDeployCard(m locales.Messages, roleID, roleName, roleMemory string) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	l := &owner.lark
	if (!l.loaded || time.Since(l.loadedAt) > 15*time.Second) && !l.loading && owner.c != nil {
		owner.loadLark()
	}

	type dmRef struct {
		bot lark.BotConfig
	}
	type grpRef struct {
		bot lark.BotConfig
		ov  lark.ChatOverride
	}
	var dms []dmRef
	var grps []grpRef
	for _, b := range l.bots {
		if b.TargetBotID == roleID {
			dms = append(dms, dmRef{bot: b})
		}
		for _, ch := range b.Chats {
			effRole := ch.TargetBotID
			if effRole == "" {
				effRole = b.TargetBotID
			}
			if effRole == roleID {
				grps = append(grps, grpRef{bot: b, ov: ch})
			}
		}
	}

	inlineEditingThisRole := l.chatEditing && l.chatEditOriginTab == 0 && l.chatEditOriginBotID == roleID && owner.rolesWin.tab == 0

	// TODO(mygo 1.0): settingsGroupCard no longer takes a context: give the key to the element it makes with .Key
	settingsGroupCard().Style(style.Padding(12, 16), style.Gap(12)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(m.BotsLarkDeployTitle()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
			ui.Spacer()
			if len(l.bots) == 0 {
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.BotsTabLarkApps())).OnClick(func() {
					owner.openRolesWindowToLark("")
				})
			} else if inlineEditingThisRole {
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.CommonCancel())).OnClick(func() {
					owner.closeLarkChatEditor()
				})
			} else {
				// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
				pressable(compactButton(m.BotsLarkDeployAdd())).OnClick(func() {
					targetApp := l.bots[0]
					defWS := ""
					if r := owner.findGlobalRole(roleID); r != nil && r.DefaultWorkspaceID != "" {
						defWS = r.DefaultWorkspaceID
					}
					owner.openLarkChatEditor(targetApp.ID, lark.ChatOverride{
						TargetBotID:   roleID,
						WorkspaceID:   defWS,
						TriggerPolicy: lark.TriggerGroup,
					}, true)
				})
			}
		})

		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(dms) == 0 && len(grps) == 0 && !inlineEditingThisRole {
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(m.BotsLarkDeployEmpty()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
		}

		for _, dm := range dms {
			bot := dm.bot
			// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Key("rw-ldm-"+bot.ID).Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): .Background(soft(t, p.sage)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(soft(t, p.sage)), style.NoShrink(true)).Children(func() {
					// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.BotsLarkDmBadge()).Style(style.FontSize(fsSmall), style.TextColor(p.sage), style.SingleLine(true))
				})
				ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					ui.Text(cmp.Or(bot.Name, bot.Profile)).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
					ui.Text(bot.Profile).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				})
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.BotsTabLarkApps())).OnClick(func() {
					owner.openRolesWindowToLark(bot.ID)
				})
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.BotsUnbind())).OnClick(func() {
					owner.unbindRoleFromLarkDM(bot)
				})
			})
		}

		for _, g := range grps {
			bot, ov := g.bot, g.ov
			eff, noMention := bot.EffectiveForChat(ov.ChatID)
			title := cmp.Or(ov.Name, ov.ChatID)
			// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Key("rw-lgrp-"+bot.ID+"-"+ov.ChatID).Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
				// TODO(mygo 1.0): .Background(p.tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(p.tint), style.NoShrink(true)).Children(func() {
					ui.Text(m.BotsLarkGroupBadge()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent), style.SingleLine(true))
				})
				ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1))
						if noMention {
							badge := m.LarkChatNoMentionBadge()
							if eff.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist {
								badge = m.LarkChatNoMentionAllowlistBadge()
							}
							// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Text(badge).Style(style.FontSize(fsSmall), style.TextColor(p.sage), style.NoShrink(true))
						}
					})
					meta := cmp.Or(bot.Name, bot.Profile)
					if wl := owner.larkWorkspaceLabel(m, eff.WorkspaceID); wl != "" {
						meta += " · " + wl
					}
					ui.Text(meta).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				})
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.LarkEditBot())).OnClick(func() {
					owner.openLarkChatEditor(bot.ID, ov, false)
				})
				// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
				pressable(textButton(m.BotsUnbind())).OnClick(func() {
					owner.deleteLarkChat(bot.ID, ov.ChatID)
				})
			})
		}

		// 原地内联派驻编辑器（含多应用选择与公开群 MEMORY 隐私提示）
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if inlineEditingThisRole {
			if len(l.bots) > 1 {
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					ui.Text(m.BotsTabLarkApps()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					for _, b := range l.bots {
						bot := b
						selected := l.chatBotID == bot.ID
						// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
						// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
						if selected {
							// TODO(mygo 1.0): compactTintButton no longer takes a context: give the key to the element it makes with .Key
							pressable(compactTintButton(cmp.Or(bot.Name, bot.Profile)))
						} else if pressable(compactButton(cmp.Or(bot.Name, bot.Profile))).Clicked() {
							l.chatBotID = bot.ID
							l.chatListLoaded = false
							owner.loadLarkBotChats(bot.ID)
						}
					}
				})
			}
			effTrig := l.chatDraft.TriggerPolicy
			if effTrig == "" {
				for _, b := range l.bots {
					if b.ID == l.chatBotID {
						effTrig = b.TriggerPolicy
						break
					}
				}
			}
			if effTrig != "" && effTrig != lark.TriggerSelf && strings.TrimSpace(roleMemory) != "" {
				// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, p.honey))).Children(func() {
					// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.BotsLarkPublicMemoryWarn()).Style(style.FontSize(fsSmall), style.TextColor(p.honey))
				})
			}
			owner.larkChatEditor()
		}
	})
}

// rolesMasterLarkList 渲染「飞书应用」Tab 左栏的应用列表（带实时长连接状态与分身计数）。
func (a *app) rolesMasterLarkList(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	l := &owner.lark
	if (!l.loaded || time.Since(l.loadedAt) > 10*time.Second) && !l.loading && owner.c != nil {
		owner.loadLark()
	}

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if l.editing && l.draft.ID == "" {
		draftTitle := cmp.Or(strings.TrimSpace(l.draft.Name), m.LarkAddBot())
		// TODO(mygo 1.0): .Background(p.tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		row := ui.Row().Key("rw-lark-draft").Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.Background(p.tint), style.BorderWidth(hairline), style.BorderColor(style.Palette.
			Accent)).Role(ui.RoleTab).Checked(true).Focusable()
		row.Children(func() {
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(draftTitle).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				ui.Text(cmp.Or(l.draft.Profile, "lark-cli")).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
			// TODO(mygo 1.0): .Background(soft(t, p.honey)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(soft(t, p.honey)), style.NoShrink(true)).Children(func() {
				// TODO(mygo 1.0): .TextColor(p.honey) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(m.BotsDraftBadge()).Style(style.FontSize(fsSmall), style.TextColor(p.honey), style.SingleLine(true))
			})
		})
	}

	q := strings.ToLower(strings.TrimSpace(owner.rolesWin.search))
	matched := 0
	// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	for _, b := range l.bots {
		bot := b
		if q != "" &&
			!strings.Contains(strings.ToLower(bot.Name), q) &&
			!strings.Contains(strings.ToLower(bot.Profile), q) {
			continue
		}
		matched++
		active := l.selectedBotID == bot.ID && !(l.editing && l.draft.ID == "")
		bg := style.Transparent
		border := style.Transparent
		if active {
			bg = p.fill
			border = p.line
		}
		st := l.statuses[bot.ID]
		dotColor := p.faint
		if bot.Enabled {
			if st.MsgReady && st.CardReady {
				dotColor = p.sage
			} else {
				dotColor = p.honey
			}
		}
		row := ui.Row().Key("rw-lark-app-"+bot.ID).Style(style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Center), style.BorderWidth(hairline), style.BorderColor(border)).Role(ui.RoleTab).Checked(active).Focusable()
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if !active && row.Hovered() {
			bg = p.wash
		}
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
		row.Background(row.AnimateColor("bg", bg, hover))
		row.Children(func() {
			dot := sz(8)
			// TODO(mygo 1.0): .Background(dotColor) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Width(dot), style.Height(dot), style.Radius(full(dot)), style.Background(dotColor), style.NoShrink(true))
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(cmp.Or(bot.Name, bot.Profile)).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
				sub := bot.Profile
				if len(bot.Chats) > 0 {
					sub = fmt.Sprintf("%s · %d %s", bot.Profile, len(bot.Chats), m.LarkChatsTitle())
				}
				ui.Text(sub).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			})
		})
		// TODO(mygo 1.0): this handler changes l.selectedBotID, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
		row.OnClick(func() {
			l.selectedBotID = bot.ID
			owner.closeLarkBotEditor()
			owner.closeLarkChatEditor()
		})
	}
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if matched == 0 && !(l.editing && l.draft.ID == "") {
		ui.Text(m.LarkEmpty()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(12, 8))
	}
}

// rolesDetailLarkPane 渲染「飞书应用」Tab 右栏：应用连接状态、默认单聊接待机器人与全部同事群分身总览。
func (a *app) rolesDetailLarkPane(m locales.Messages) {
	c := ui.Current()
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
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

	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if l.editing {
		ui.ScrollView().Key("rw-lark-bot-edit-scroll").Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
			ui.Column().Style(style.Padding(16, 16, 24, 16), style.Gap(12)).Children(func() {
				if l.err != "" {
					ui.Text(l.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
				}
				owner.larkBotEditor()
			})
		})
		return
	}

	if cur == nil {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(24), style.Gap(12)).Children(func() {
			ui.Text(m.LarkTitle()).Style(style.FontSize(fsTitle), style.FontWeight(style.Weight(fwMedium)))
			ui.Text(m.LarkEmpty()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
			// TODO(mygo 1.0): accentButton no longer takes a context: give the key to the element it makes with .Key
			pressable(accentButton(m.LarkAddBot())).OnClick(func() {
				owner.startNewLarkBot()
			})
		})
		return
	}

	bot := *cur
	st := l.statuses[bot.ID]
	stateLabel, stateColor := m.LarkStateOff(), style.Palette.TextMuted
	if bot.Enabled {
		if st.MsgReady && st.CardReady {
			stateLabel, stateColor = m.LarkStateReady(), p.sage
		} else {
			stateLabel, stateColor = m.LarkStateConnecting(), p.honey
		}
	}

	// 顶部详情栏
	ui.Row().Key("rw-lark-head").Style(style.Padding(12, 16), style.Gap(12), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				titleText(cmp.Or(bot.Name, bot.Profile), fsTitle)
				ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(soft(t, stateColor)), style.NoShrink(true)).Children(func() {
					ui.Text(stateLabel).Style(style.FontSize(fsSmall), style.TextColor(stateColor), style.SingleLine(true))
				})
			})
			// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Text(bot.Profile).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(p.faint), style.SingleLine(true))
		})
		on := bot.Enabled
		// TODO(mygo 1.0): ui.Switch takes a signal in 1.0, not a pointer: keep on in a *ui.Signal and pass it
		// TODO(mygo 1.0): ui.Switch takes a label in 1.0, as Checkbox does: ui.Switch(on, "Label")
		// TODO(mygo 1.0): Changed() is gone: .OnChange(fn) runs after the user changes the widget's value; ui.Watch or ui.Effect on its signal follow the app's writes too
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if ui.Switch(&on).Key("rw-lark-en-" + bot.ID).Label(bot.Name).Changed() {
			owner.toggleLarkBot(bot.ID, on)
		}
		// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
		pressable(textButton(m.LarkEditBot())).OnClick(func() {
			owner.openLarkBotEditor(bot)
		})
		// TODO(mygo 1.0): pillDangerButton no longer takes a context: give the key to the element it makes with .Key
		pressable(pillDangerButton(m.LarkDeleteBot())).OnClick(func() {
			owner.deleteLarkBot(bot.ID)
		})
	})

	hline()

	ui.ScrollView().Key("rw-lark-detail-scroll").Style(style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Padding(16), style.Gap(16)).Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if l.err != "" {
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, style.Palette.Danger))).Children(func() {
					ui.Text(l.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
				})
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if st.LastError != "" {
				ui.Box().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(soft(t, style.Palette.Danger))).Children(func() {
					ui.Text(st.LastError).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
				})
			}

			// 应用连接与默认单聊摘要卡
			// TODO(mygo 1.0): settingsGroupCard no longer takes a context: give the key to the element it makes with .Key
			settingsGroupCard().Style(style.Padding(12, 16), style.Gap(8)).Children(func() {
				ui.Text(m.LarkNote()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if l.owner != "" {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(m.LarkOwnerLabel()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
						ui.Spacer()
						ui.Text(l.owner).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.Shrink(1))
					})
				}
				boundRole := owner.findGlobalRole(bot.TargetBotID)
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(m.LarkBindRole()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
					ui.Spacer()
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if boundRole != nil {
						// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						btn := ui.Row().Key("rw-lark-jump-dm-role").Style(style.Padding(4, 8), style.Gap(6), style.Radius(rSmall), style.Background(p.fill), style.Align(style.Center)).Role(ui.RoleButton).Focusable()
						btn.Children(func() {
							owner.roleAvatar(*boundRole, smallIcon())
							ui.Text(boundRole.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Accent), style.SingleLine(true))
						})
						btn.OnClick(func() {
							owner.openRolesWindowToRole(boundRole.ID)
						})
					} else {
						// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Text(m.LarkRoleUnbound()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
					}
				})
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if wl := owner.larkWorkspaceLabel(m, bot.WorkspaceID); wl != "" {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Text(m.LarkFieldWorkspace()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
						ui.Spacer()
						ui.Text(wl).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.SingleLine(true))
					})
				}
			})

			// 全部同事群分身总览卡
			// TODO(mygo 1.0): settingsGroupCard no longer takes a context: give the key to the element it makes with .Key
			settingsGroupCard().Style(style.Padding(12, 16), style.Gap(12)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(m.LarkChatsTitle()).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted))
					// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.LarkChatsHint()).Style(style.FontSize(fsSmall), style.TextColor(p.faint), style.Shrink(1))
					ui.Spacer()
					// TODO(mygo 1.0): compactButton no longer takes a context: give the key to the element it makes with .Key
					pressable(compactButton(m.LarkAddChat())).OnClick(func() {
						owner.openLarkChatEditor(bot.ID, lark.ChatOverride{}, true)
					})
				})
				editingHere := l.chatEditing && l.chatEditOriginTab == 1 && l.chatBotID == bot.ID
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if len(bot.Chats) == 0 && !editingHere {
					// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Text(m.LarkChatsEmpty()).Style(style.FontSize(fsSmall), style.TextColor(p.faint))
				}
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for _, ch := range bot.Chats {
					ov := ch
					eff, noMention := bot.EffectiveForChat(ov.ChatID)
					chatRole := owner.findGlobalRole(eff.TargetBotID)
					title := cmp.Or(ov.Name, ov.ChatID)
					// TODO(mygo 1.0): .Background(p.fill) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().Key("rw-lark-ov-"+bot.ID+"-"+ov.ChatID).Style(style.Padding(8, 12), style.Gap(8), style.Radius(rControl), style.Background(p.fill), style.Align(style.Center)).Children(func() {
						if chatRole != nil {
							owner.roleAvatar(*chatRole, iconSize)
						}
						ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Text(title).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1))
								if noMention {
									badge := m.LarkChatNoMentionBadge()
									if eff.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist {
										badge = m.LarkChatNoMentionAllowlistBadge()
									}
									// TODO(mygo 1.0): .TextColor(p.sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
									ui.Text(badge).Style(style.FontSize(fsSmall), style.TextColor(p.sage), style.NoShrink(true))
								}
								if ov.Name != "" {
									// TODO(mygo 1.0): .TextColor(p.faint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
									ui.Text(shortChatID(ov.ChatID)).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(p.faint), style.NoShrink(true))
								}
							})
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								if chatRole != nil {
									rbtn := ui.Box().Key("rw-lark-ov-role-" + ov.ChatID).Role(ui.RoleButton).Focusable()
									rbtn.Children(func() {
										ui.Text(chatRole.Name).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.Accent), style.SingleLine(true))
									})
									rbtn.OnClick(func() {
										owner.openRolesWindowToRole(chatRole.ID)
									})
								}
								if wl := owner.larkWorkspaceLabel(m, eff.WorkspaceID); wl != "" {
									ui.Text(wl).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
								}
							})
						})
						// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
						pressable(textButton(m.LarkEditBot())).OnClick(func() {
							owner.openLarkChatEditor(bot.ID, ov, false)
						})
						// TODO(mygo 1.0): textButton no longer takes a context: give the key to the element it makes with .Key
						pressable(textButton(m.BotsUnbind())).OnClick(func() {
							owner.deleteLarkChat(bot.ID, ov.ChatID)
						})
					})
				}
				if editingHere {
					owner.larkChatEditor()
				}
			})
		})
	})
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
		if b.TargetBotID != r.ID {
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

// matchRoleDirectSummary 找出归属指定机器人最近活跃的一条 1:1 直聊摘要（含已绑定该机器人的飞书单聊）。
func (a *app) matchRoleDirectSummary(r store.Bot) *discSummary {
	list := a.matchRoleDirectSummaries(r)
	if len(list) == 0 {
		return nil
	}
	cp := list[0]
	return &cp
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
