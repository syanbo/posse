package app

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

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
	// 先在已加载讨论列表中命中活跃 1:1 直聊，秒开零等待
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
func (a *app) roleLarkDeployCard(c *ui.Context, m locales.Messages, roleID, roleName, roleMemory string) {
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

	settingsGroupCard(c.Key("rw-lark-deploy-card")).Padding(12, 16).Gap(12).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, m.BotsLarkDeployTitle()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
			ui.Spacer(c)
			if len(l.bots) == 0 {
				if pressable(textButton(c.Key("rw-deploy-goto-apps"), m.BotsTabLarkApps())).Clicked() {
					owner.openRolesWindowToLark("")
				}
			} else if inlineEditingThisRole {
				if pressable(textButton(c.Key("rw-deploy-close"), m.CommonCancel())).Clicked() {
					owner.closeLarkChatEditor()
				}
			} else {
				if pressable(compactButton(c.Key("rw-deploy-add"), m.BotsLarkDeployAdd())).Clicked() {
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
				}
			}
		})

		if len(dms) == 0 && len(grps) == 0 && !inlineEditingThisRole {
			ui.Text(c, m.BotsLarkDeployEmpty()).FontSize(fsSmall).TextColor(p.faint).Wrap()
		}

		for _, dm := range dms {
			bot := dm.bot
			ui.Row(c.Key("rw-ldm-"+bot.ID)).Padding(8, 12).Gap(8).Radius(rControl).Background(p.fill).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Padding(2, 6).Radius(rSmall).Background(soft(t, p.sage)).Shrink(0).Children(func() {
					ui.Text(c, m.BotsLarkDmBadge()).FontSize(fsSmall).TextColor(p.sage).SingleLine()
				})
				ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
					ui.Text(c, cmp.Or(bot.Name, bot.Profile)).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
					ui.Text(c, bot.Profile).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine()
				})
				if pressable(textButton(c.Key("rw-ldm-view-"+bot.ID), m.BotsTabLarkApps())).Clicked() {
					owner.openRolesWindowToLark(bot.ID)
				}
				if pressable(textButton(c.Key("rw-ldm-unbind-"+bot.ID), m.BotsUnbind())).Clicked() {
					owner.unbindRoleFromLarkDM(bot)
				}
			})
		}

		for _, g := range grps {
			bot, ov := g.bot, g.ov
			eff, noMention := bot.EffectiveForChat(ov.ChatID)
			title := cmp.Or(ov.Name, ov.ChatID)
			ui.Row(c.Key("rw-lgrp-"+bot.ID+"-"+ov.ChatID)).Padding(8, 12).Gap(8).Radius(rControl).Background(p.fill).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Padding(2, 6).Radius(rSmall).Background(p.tint).Shrink(0).Children(func() {
					ui.Text(c, m.BotsLarkGroupBadge()).FontSize(fsSmall).TextColor(t.Accent).SingleLine()
				})
				ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
					ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, title).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Shrink(1)
						if noMention {
							badge := m.LarkChatNoMentionBadge()
							if eff.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist {
								badge = m.LarkChatNoMentionAllowlistBadge()
							}
							ui.Text(c, badge).FontSize(fsSmall).TextColor(p.sage).Shrink(0)
						}
					})
					meta := cmp.Or(bot.Name, bot.Profile)
					if wl := owner.larkWorkspaceLabel(m, eff.WorkspaceID); wl != "" {
						meta += " · " + wl
					}
					ui.Text(c, meta).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
				})
				if pressable(textButton(c.Key("rw-lgrp-ed-"+bot.ID+"-"+ov.ChatID), m.LarkEditBot())).Clicked() {
					owner.openLarkChatEditor(bot.ID, ov, false)
				}
				if pressable(textButton(c.Key("rw-lgrp-rm-"+bot.ID+"-"+ov.ChatID), m.BotsUnbind())).Clicked() {
					owner.deleteLarkChat(bot.ID, ov.ChatID)
				}
			})
		}

		// 原地内联派驻编辑器（含多应用选择与公开群 MEMORY 隐私提示）
		if inlineEditingThisRole {
			if len(l.bots) > 1 {
				ui.Row(c).Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
					ui.Text(c, m.BotsTabLarkApps()).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
					for _, b := range l.bots {
						bot := b
						selected := l.chatBotID == bot.ID
						if selected {
							pressable(compactTintButton(c.Key("rw-dep-app-"+bot.ID), cmp.Or(bot.Name, bot.Profile)))
						} else if pressable(compactButton(c.Key("rw-dep-app-"+bot.ID), cmp.Or(bot.Name, bot.Profile))).Clicked() {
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
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, p.honey)).Children(func() {
					ui.Text(c, m.BotsLarkPublicMemoryWarn()).FontSize(fsSmall).TextColor(p.honey).Wrap()
				})
			}
			owner.larkChatEditor(c)
		}
	})
}

// rolesMasterLarkList 渲染「飞书应用」Tab 左栏的应用列表（带实时长连接状态与分身计数）。
func (a *app) rolesMasterLarkList(c *ui.Context, m locales.Messages) {
	owner := a.rolesOwner()
	t, p := c.Theme(), colors(c.Theme())
	l := &owner.lark
	if (!l.loaded || time.Since(l.loadedAt) > 10*time.Second) && !l.loading && owner.c != nil {
		owner.loadLark()
	}

	if l.editing && l.draft.ID == "" {
		draftTitle := cmp.Or(strings.TrimSpace(l.draft.Name), m.LarkAddBot())
		row := ui.Row(c.Key("rw-lark-draft")).Padding(8, 8).Gap(8).Radius(rControl).AlignItems(ui.Center).
			Background(p.tint).BorderWidth(hairline).BorderColor(t.Accent).Role(ui.RoleTab).Checked(true).Focusable()
		row.Children(func() {
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, draftTitle).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
				ui.Text(c, cmp.Or(l.draft.Profile, "lark-cli")).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine()
			})
			ui.Box(c).Padding(2, 6).Radius(rSmall).Background(soft(t, p.honey)).Shrink(0).Children(func() {
				ui.Text(c, m.BotsDraftBadge()).FontSize(fsSmall).TextColor(p.honey).SingleLine()
			})
		})
	}

	q := strings.ToLower(strings.TrimSpace(owner.rolesWin.search))
	matched := 0
	for _, b := range l.bots {
		bot := b
		if q != "" &&
			!strings.Contains(strings.ToLower(bot.Name), q) &&
			!strings.Contains(strings.ToLower(bot.Profile), q) {
			continue
		}
		matched++
		active := l.selectedBotID == bot.ID && !(l.editing && l.draft.ID == "")
		bg := ui.Transparent
		if active {
			bg = p.fill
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
		row := ui.Row(c.Key("rw-lark-app-"+bot.ID)).Padding(8, 8).Gap(8).Radius(rControl).AlignItems(ui.Center).
			Background(bg).Role(ui.RoleTab).Checked(active).Focusable()
		if !active && row.Hovered() {
			row.Background(p.wash)
		}
		row.Children(func() {
			dot := sz(8)
			ui.Box(c).Size(dot, dot).Radius(full(dot)).Background(dotColor).Shrink(0)
			ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
				ui.Text(c, cmp.Or(bot.Name, bot.Profile)).FontSize(fsBody).FontWeight(fwMedium).SingleLine()
				sub := bot.Profile
				if len(bot.Chats) > 0 {
					sub = fmt.Sprintf("%s · %d %s", bot.Profile, len(bot.Chats), m.LarkChatsTitle())
				}
				ui.Text(c, sub).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).SingleLine()
			})
		})
		if row.Clicked() {
			l.selectedBotID = bot.ID
			owner.closeLarkBotEditor()
			owner.closeLarkChatEditor()
		}
	}
	if matched == 0 && !(l.editing && l.draft.ID == "") {
		ui.Text(c, m.LarkEmpty()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(12, 8).Wrap()
	}
}

// rolesDetailLarkPane 渲染「飞书应用」Tab 右栏：应用连接状态、默认单聊接待机器人与全部同事群分身总览。
func (a *app) rolesDetailLarkPane(c *ui.Context, m locales.Messages) {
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

	if l.editing {
		ui.Scroll(c.Key("rw-lark-bot-edit-scroll")).Grow(1).Basis(0).MinHeight(0).Children(func() {
			ui.Column(c).Padding(16, 16, 24, 16).Gap(12).Children(func() {
				if l.err != "" {
					ui.Text(c, l.err).FontSize(fsSmall).TextColor(t.Danger)
				}
				owner.larkBotEditor(c)
			})
		})
		return
	}

	if cur == nil {
		ui.Column(c).Fill().Center().Padding(24).Gap(12).Children(func() {
			ui.Text(c, m.LarkTitle()).FontSize(fsTitle).FontWeight(fwMedium)
			ui.Text(c, m.LarkEmpty()).FontSize(fsBody).TextColor(t.TextMuted).Wrap()
			if pressable(accentButton(c.Key("rw-lark-empty-add"), m.LarkAddBot())).Clicked() {
				owner.startNewLarkBot()
			}
		})
		return
	}

	bot := *cur
	st := l.statuses[bot.ID]
	stateLabel, stateColor := m.LarkStateOff(), t.TextMuted
	if bot.Enabled {
		if st.MsgReady && st.CardReady {
			stateLabel, stateColor = m.LarkStateReady(), p.sage
		} else {
			stateLabel, stateColor = m.LarkStateConnecting(), p.honey
		}
	}

	// 顶部详情栏
	ui.Row(c.Key("rw-lark-head")).Padding(12, 16).Gap(12).AlignItems(ui.Center).Shrink(0).Children(func() {
		ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				titleText(c, cmp.Or(bot.Name, bot.Profile), fsTitle)
				ui.Box(c).Padding(2, 6).Radius(rSmall).Background(soft(t, stateColor)).Shrink(0).Children(func() {
					ui.Text(c, stateLabel).FontSize(fsSmall).TextColor(stateColor).SingleLine()
				})
			})
			ui.Text(c, bot.Profile).FontSize(fsSmall).Font(monoFont).TextColor(p.faint).SingleLine()
		})
		on := bot.Enabled
		if ui.Switch(c.Key("rw-lark-en-"+bot.ID), &on).Label(bot.Name).Changed() {
			owner.toggleLarkBot(bot.ID, on)
		}
		if pressable(textButton(c.Key("rw-lark-ed-"+bot.ID), m.LarkEditBot())).Clicked() {
			owner.openLarkBotEditor(bot)
		}
		if pressable(pillDangerButton(c.Key("rw-lark-rm-"+bot.ID), m.LarkDeleteBot())).Clicked() {
			owner.deleteLarkBot(bot.ID)
		}
	})

	hline(c)

	ui.Scroll(c.Key("rw-lark-detail-scroll")).Grow(1).Basis(0).MinHeight(0).Children(func() {
		ui.Column(c).Padding(16).Gap(16).Children(func() {
			if l.err != "" {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, t.Danger)).Children(func() {
					ui.Text(c, l.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
				})
			}
			if st.LastError != "" {
				ui.Box(c).Padding(8, 12).Radius(rControl).Background(soft(t, t.Danger)).Children(func() {
					ui.Text(c, st.LastError).FontSize(fsSmall).TextColor(t.Danger).Wrap()
				})
			}

			// 应用连接与默认单聊摘要卡
			settingsGroupCard(c.Key("rw-lark-meta")).Padding(12, 16).Gap(8).Children(func() {
				ui.Text(c, m.LarkNote()).FontSize(fsSmall).TextColor(t.TextMuted).Wrap()
				if l.owner != "" {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, m.LarkOwnerLabel()).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
						ui.Spacer(c)
						ui.Text(c, l.owner).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).Shrink(1)
					})
				}
				boundRole := owner.findGlobalRole(bot.TargetBotID)
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, m.LarkBindRole()).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
					ui.Spacer(c)
					if boundRole != nil {
						btn := ui.Row(c.Key("rw-lark-jump-dm-role")).Padding(4, 8).Gap(6).Radius(rSmall).Background(p.fill).AlignItems(ui.Center).Role(ui.RoleButton).Focusable()
						btn.Children(func() {
							owner.roleAvatar(c, *boundRole, smallIcon())
							ui.Text(c, boundRole.Name).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.Accent).SingleLine()
						})
						if btn.Clicked() {
							owner.openRolesWindowToRole(boundRole.ID)
						}
					} else {
						ui.Text(c, m.LarkRoleUnbound()).FontSize(fsSmall).TextColor(p.faint)
					}
				})
				if wl := owner.larkWorkspaceLabel(m, bot.WorkspaceID); wl != "" {
					ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, m.LarkFieldWorkspace()).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
						ui.Spacer(c)
						ui.Text(c, wl).FontSize(fsSmall).TextColor(t.Text).SingleLine()
					})
				}
			})

			// 全部同事群分身总览卡
			settingsGroupCard(c.Key("rw-lark-chats")).Padding(12, 16).Gap(12).Children(func() {
				ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, m.LarkChatsTitle()).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted)
					ui.Text(c, m.LarkChatsHint()).FontSize(fsSmall).TextColor(p.faint).Shrink(1)
					ui.Spacer(c)
					if pressable(compactButton(c.Key("rw-lark-add-chat-"+bot.ID), m.LarkAddChat())).Clicked() {
						owner.openLarkChatEditor(bot.ID, lark.ChatOverride{}, true)
					}
				})
				editingHere := l.chatEditing && l.chatEditOriginTab == 1 && l.chatBotID == bot.ID
				if len(bot.Chats) == 0 && !editingHere {
					ui.Text(c, m.LarkChatsEmpty()).FontSize(fsSmall).TextColor(p.faint).Wrap()
				}
				for _, ch := range bot.Chats {
					ov := ch
					eff, noMention := bot.EffectiveForChat(ov.ChatID)
					chatRole := owner.findGlobalRole(eff.TargetBotID)
					title := cmp.Or(ov.Name, ov.ChatID)
					ui.Row(c.Key("rw-lark-ov-"+bot.ID+"-"+ov.ChatID)).Padding(8, 12).Gap(8).Radius(rControl).Background(p.fill).AlignItems(ui.Center).Children(func() {
						if chatRole != nil {
							owner.roleAvatar(c, *chatRole, iconSize)
						}
						ui.Column(c).Gap(2).Grow(1).Shrink(1).MinWidth(0).Children(func() {
							ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
								ui.Text(c, title).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Shrink(1)
								if noMention {
									badge := m.LarkChatNoMentionBadge()
									if eff.EffectiveNoMentionPolicy() == lark.NoMentionAllowlist {
										badge = m.LarkChatNoMentionAllowlistBadge()
									}
									ui.Text(c, badge).FontSize(fsSmall).TextColor(p.sage).Shrink(0)
								}
								if ov.Name != "" {
									ui.Text(c, shortChatID(ov.ChatID)).FontSize(fsSmall).Font(monoFont).TextColor(p.faint).Shrink(0)
								}
							})
							ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
								if chatRole != nil {
									rbtn := ui.Box(c.Key("rw-lark-ov-role-" + ov.ChatID)).Role(ui.RoleButton).Focusable()
									rbtn.Children(func() {
										ui.Text(c, chatRole.Name).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.Accent).SingleLine()
									})
									if rbtn.Clicked() {
										owner.openRolesWindowToRole(chatRole.ID)
									}
								}
								if wl := owner.larkWorkspaceLabel(m, eff.WorkspaceID); wl != "" {
									ui.Text(c, wl).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
								}
							})
						})
						if pressable(textButton(c.Key("rw-lark-ov-ed-"+ov.ChatID), m.LarkEditBot())).Clicked() {
							owner.openLarkChatEditor(bot.ID, ov, false)
						}
						if pressable(textButton(c.Key("rw-lark-ov-rm-"+ov.ChatID), m.BotsUnbind())).Clicked() {
							owner.deleteLarkChat(bot.ID, ov.ChatID)
						}
					})
				}
				if editingHere {
					owner.larkChatEditor(c)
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

// matchRoleDirectSummary 找出归属指定机器人的活跃 1:1 直聊摘要（含已绑定该机器人的飞书单聊）。
func (a *app) matchRoleDirectSummary(r store.Bot) *discSummary {
	var best *discSummary
	for i := range a.disc.list {
		s := &a.disc.list[i]
		if s.Status == "archived" || s.Mirror {
			continue
		}
		if s.BotID == r.ID {
			if best == nil || s.Changed > best.Changed {
				best = s
			}
		}
	}
	if best != nil {
		return best
	}
	for _, b := range a.lark.bots {
		if b.TargetBotID != r.ID {
			continue
		}
		for i := range a.disc.list {
			s := &a.disc.list[i]
			if s.Status != "archived" && !s.Mirror && s.Lark && s.LarkBotID == b.ID && s.LarkChatType == "p2p" {
				return s
			}
		}
	}
	return nil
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
