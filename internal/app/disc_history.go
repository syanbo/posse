package app

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/store"
)

const (
	discHistTabChats    = ""
	discHistTabSessions = "sessions"

	discHistScopeBot     = ""
	discHistScopeAllBots = "all_bots"
	discHistScopeProject = "project"

	discHistStatusArchived = ""
	discHistStatusAll      = "all"
)

// discHistoryPanel 渲染机器人会话右侧栏「历史」页签（形态 2）：
// 顶部提供「对话记录」（含已归档/重置备份与一键恢复）与「底层会话」（按机器人精准过滤的原生 Agent 会话）两段切换。
func (a *app) discHistoryPanel(d *discDetail, w *workspace) {
	botID := ""
	if d != nil {
		botID = d.effectiveBotID()
	}
	if botID == "" {
		// 非机器人普通群聊仍沿用项目历史列表
		if w != nil {
			a.recentList(w)
		}
		return
	}

	_, p := curPalette()
	m := L()
	h := &a.disc.hist

	ui.Dynamic(func() {
		a.sigs.discSig().Get()
		// 统计当前机器人已归档条数用于页签轻角标
		archivedCount := len(a.botHistorySummaries(botID, discHistScopeBot, discHistStatusArchived))

		ui.Row().Key("disc-hist-tabs").Style(
			style.Margin(8, 8, 0, 8), style.Padding(2), style.Gap(2), style.Radius(rControl),
			style.Background(p.wash), style.BorderWidth(hairline), style.BorderColor(p.line),
			style.NoShrink(true),
		).Children(func() {
			drawTab := func(id, label string, count int) {
				active := h.tab == id
				bg := style.Transparent
				fg := style.Palette.TextMuted
				if active {
					bg = p.card
					fg = style.Palette.Text
				}
				btn := ui.Row().Key("dh-tab-"+cmp.Or(id, "chats")).Style(
					style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(sz(24)),
					style.Gap(4), style.Radius(rRow), style.Align(style.Center), style.Justify(style.Center),
					style.Background(bg), style.Hover(style.Background(p.fill)), hoverColorTransition,
				).Role(ui.RoleButton).Label(label)
				pressable(btn)
				btn.Children(func() {
					tx := smallText(label, fg, style.SingleLine(true))
					if active {
						tx.Style(style.FontWeight(style.Weight(fwMedium)))
					}
					if count > 0 {
						smallText(fmt.Sprint(count), p.faint, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
					}
				})
				btn.OnClick(func() {
					if h.tab == id {
						return
					}
					h.tab = id
					a.disc.uiRev++
					a.markDiscDirty()
					a.markFilesDirty()
				})
			}
			drawTab(discHistTabChats, m.DiscHistoryChatsTab(), archivedCount)
			drawTab(discHistTabSessions, m.DiscHistorySessionsTab(), 0)
		})
	})

	ui.DynamicOn(func() [2]string {
		a.sigs.discSig().Get()
		return [2]string{h.tab, h.sessScope}
	}, func(st [2]string) {
		if st[0] == discHistTabSessions {
			a.discHistorySessionsView(d, w, botID)
			return
		}
		a.discHistoryChatsView(d, botID)
	})
}

// discHistoryChatsView 渲染机器人「对话记录」子页：默认展示当前机器人的已归档对话，
// 支持按标题/摘要/项目筛选、切换范围（当前机器人/全部机器人）与状态（仅已归档/全部），点击只读查看、行尾一键恢复。
func (a *app) discHistoryChatsView(d *discDetail, botID string) {
	_, p := curPalette()
	m := L()
	h := &a.disc.hist

	// 搜索框（持久信号，局部驱动列表过滤而不重建外层侧栏或破坏中文 IME 预编辑）+ 范围/状态筛选漏斗
	querySig := h.ensureChatQuerySig()
	ui.Row().Style(style.Padding(8, 8, 4, 8), style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			in := fieldBox(querySig, &h.chatQuery, m.DiscHistorySearchChats(), 0, 0, true, nil, nil)
			in.Element.Label(m.DiscHistorySearchChats())
			in.OnShortcut(0, ui.KeyEscape, func() {
				if h.chatQuery != "" {
					h.setChatQuery("")
				}
			})
		})

		ui.Dynamic(func() {
			a.sigs.discSig().Get()
			filtered := h.chatScope != discHistScopeBot || h.chatStatus != discHistStatusArchived
			ic := iconFilter
			if filtered {
				ic = iconFilterFilled
			}
			fb := toggleIconBox("disc-hist-chat-filter", ic, m.DiscHistoryFilterTip(), filtered, compactBox(), fsBody, rRow)
			menuButton(fb, func(pm *popMenu) {
				if pm.Item(m.DiscHistoryScopeBot()).Checked(h.chatScope == discHistScopeBot).Chosen() {
					h.chatScope = discHistScopeBot
					a.disc.uiRev++
					a.markDiscDirty()
				}
				if pm.Item(m.DiscHistoryScopeAllBots()).Checked(h.chatScope == discHistScopeAllBots).Chosen() {
					h.chatScope = discHistScopeAllBots
					a.disc.uiRev++
					a.markDiscDirty()
				}
				pm.Separator()
				if pm.Item(m.DiscHistoryStatusArchived()).Checked(h.chatStatus == discHistStatusArchived).Chosen() {
					h.chatStatus = discHistStatusArchived
					a.disc.uiRev++
					a.markDiscDirty()
				}
				if pm.Item(m.DiscHistoryStatusAll()).Checked(h.chatStatus == discHistStatusAll).Chosen() {
					h.chatStatus = discHistStatusAll
					a.disc.uiRev++
					a.markDiscDirty()
				}
			})
		})
	})

	ui.Dynamic(func() {
		a.sigs.discSig().Get()
		rawQuery := querySig.Get()
		curKey := ""
		if d != nil {
			curKey = d.key
		}
		list := a.botHistorySummaries(botID, h.chatScope, h.chatStatus)
		q := strings.ToLower(strings.TrimSpace(rawQuery))
		if q != "" {
			filtered := make([]discSummary, 0, len(list))
			for _, s := range list {
				title := strings.ToLower(a.botHistoryRowTitle(s))
				ws := strings.ToLower(cmp.Or(a.botChatWorkspaceDisplay(m, s), s.ProjectName))
				prev := ""
				if s.Last != nil {
					prev = strings.ToLower(s.Last.Body)
				}
				if strings.Contains(title, q) || strings.Contains(ws, q) || strings.Contains(prev, q) {
					filtered = append(filtered, s)
				}
			}
			list = filtered
		}

		ui.ScrollView().TrackScroll(a.scrollSlot("disc-hist-chats", botID+":"+h.chatScope+":"+h.chatStatus+":"+q)).Style(style.Grow(1)).Children(func() {
			ui.Column().Style(style.Padding(4, 12, 16, 8), style.Gap(2)).Children(func() {
				if len(list) == 0 {
					msg := m.DiscHistoryArchivedEmpty()
					if q != "" {
						msg = m.HistoryNoResults(strings.TrimSpace(rawQuery))
					} else if h.chatStatus == discHistStatusAll {
						msg = m.DiscHistoryChatsEmpty()
					}
					usageNote(msg)
					return
				}
				canWrite := a.request().canWrite()
				for i, s := range list {
					if i > 0 {
						hline().Style(style.Margin(0, 8))
					}
					s := s
					archived := s.Status == "archived"
					selected := curKey == s.Key
					title := a.botHistoryRowTitle(s)
					wsLabel := cmp.Or(a.botChatWorkspaceDisplay(m, s), a.projectTitle(m, project{ID: s.ProjectID, Name: s.ProjectName}))
					ts := discSummaryTime(s)
					if archived && s.ArchivedAt != nil && !s.ArchivedAt.IsZero() {
						ts = *s.ArchivedAt
					}
					preview := m.DiscNoMessages()
					if s.Last != nil {
						preview = discPreview(m, *s.Last, a.disc.self)
					}

					row := ui.Row().Key("dh-chat-"+s.Key).Style(
						style.Padding(8, 8), style.Gap(8), style.Radius(rControl), style.Align(style.Start),
					).Label(title)
					selectedBg(row, selected)
					row.Children(func() {
						ui.Row().Style(style.Height(sz(20)), style.Align(style.Center), style.NoShrink(true)).Children(func() {
							if s.Lark {
								larkIcon(smallIcon(), m.GroupChatLarkBadge())
							} else if archived {
								styledIcon(iconArchive, smallIcon()-1, style.Palette.TextMuted)
							} else {
								styledIcon(iconChat, smallIcon()-1, style.Palette.Accent)
							}
						})
						ui.Column().Style(style.Gap(4), style.Grow(1), style.Shrink(1), style.Basis(0), style.MinWidth(0)).Children(func() {
							ui.Row().Style(style.Height(sz(20)), style.Gap(6), style.Align(style.Center)).Children(func() {
								ui.Text(title).Style(
									style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)),
									style.TextColor(style.Palette.Text), style.SingleLine(true),
									style.Grow(1), style.Shrink(1), style.MinWidth(0),
								).Tooltip(title)
								if !ts.IsZero() {
									ui.Text(ago(m, ts)).Style(
										style.FontSize(fsSmall), style.FontFeatures("tnum"),
										style.TextColor(p.faint), style.SingleLine(true), style.NoShrink(true),
									).Tooltip(m.AppDateTime(ts.Local()))
								}
							})
							if preview != "" {
								smallText(preview, style.Palette.TextMuted, style.SingleLine(true), style.MinWidth(0))
							}
							ui.Row().Style(style.MinHeight(compactBox()), style.Gap(6), style.Align(style.Center)).Children(func() {
								if h.chatScope == discHistScopeAllBots {
									if ownerBot := a.summaryOwnerBot(s); ownerBot != nil {
										ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
											a.roleAvatar(*ownerBot, sz(14))
											smallText(ownerBot.Name, p.faint, style.SingleLine(true))
										})
									}
								}
								if wsLabel != "" {
									smallText(wsLabel, style.Palette.TextMuted, style.Font(monoFont), style.Padding(2, 6), style.Radius(rSmall), style.Background(p.wash), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
								}
								ui.Spacer()
								if archived && canWrite {
									restoreBtn := compactButton(m.CommonRestore()).Key("dh-restore-" + s.Key)
									restoreBtn.OnClick(func() {
										a.discArchive(s.Key, false)
									})
								}
							})
						})
					})
					row.OnClick(func() {
						a.openDiscTab(s.Key)
						a.markDirty()
					})
					contextMenuKey(row, "dh-chat-ctx:"+s.Key, func(pm *popMenu) {
						if pm.Item(m.GroupChatOpen()).Icon(iconDiscussion).Chosen() {
							a.openDiscTab(s.Key)
							a.markDirty()
						}
						if canWrite {
							pm.Separator()
							if archived {
								if pm.Item(m.CommonRestore()).Icon(iconRollback).Chosen() {
									a.discArchive(s.Key, false)
								}
								if pm.Item(m.DiscCleanAttachmentsEllipsis()).Icon(iconTrash).Chosen() {
									go a.discussionRequest().askCleanAttachments(m, s.Key)
								}
							} else if pm.Item(m.DiscArchive()).Icon(iconArchive).Chosen() {
								a.askArchiveSummary(m, s)
							}
						}
					})
				}
			})
		})
	})
}

// discHistorySessionsView 渲染机器人「底层会话」子页：默认仅展示当前机器人跑过的原生 Agent 会话，
// 漏斗支持切到「全部机器人」或「当前项目全部」以及按 Agent 筛选。
func (a *app) discHistorySessionsView(d *discDetail, w *workspace, botID string) {
	m := L()
	h := &a.disc.hist

	scope := h.sessScope
	if scope == discHistScopeProject && w == nil {
		scope = discHistScopeBot
	}

	var target recentTarget
	var scopeTip string
	switch scope {
	case discHistScopeAllBots:
		target = recentTarget{key: "all_bots", botOnly: true, keepFilter: true}
		scopeTip = m.DiscHistoryScopeAllBots()
	case discHistScopeProject:
		target = a.projectRecentTarget(w)
		target.keepFilter = true
		scopeTip = m.DiscHistoryScopeProject()
	default:
		target = recentTarget{key: "bot:" + botID, botID: botID, keepFilter: true}
		scopeTip = m.DiscHistoryScopeBot()
	}

	setScope := func(next string) {
		if h.sessScope == next {
			return
		}
		h.sessScope = next
		a.disc.uiRev++
		a.recent.poll.at, a.recent.poll.busy = time.Time{}, false
		a.markDiscDirty()
		a.markFilesDirty()
	}

	scopeFiltered := scope != discHistScopeBot
	a.recentListWithTarget(w, target, scopeFiltered, scopeTip, func(menu *popMenu) {
		if menu.Item(m.DiscHistoryScopeBot()).Checked(scope == discHistScopeBot).Chosen() {
			setScope(discHistScopeBot)
		}
		if menu.Item(m.DiscHistoryScopeAllBots()).Checked(scope == discHistScopeAllBots).Chosen() {
			setScope(discHistScopeAllBots)
		}
		if w != nil && menu.Item(m.DiscHistoryScopeProject()).Checked(scope == discHistScopeProject).Chosen() {
			setScope(discHistScopeProject)
		}
	})
}

func (a *app) summaryOwnerBotID(s discSummary) string {
	if s.BotID != "" {
		return s.BotID
	}
	if s.Lark {
		if id := a.larkSessionOwnerBotID(s); id != "" {
			return id
		}
	}
	for _, mb := range s.MemberList {
		if mb.BotID != "" {
			return mb.BotID
		}
	}
	return ""
}

func (a *app) summaryOwnerBot(s discSummary) *store.Bot {
	id := a.summaryOwnerBotID(s)
	if id == "" {
		return nil
	}
	return a.findGlobalRole(id)
}

func (a *app) botHistoryRowTitle(s discSummary) string {
	m := L()
	disp := strings.TrimSpace(a.discDisplayTitle(s))
	if bot := a.summaryOwnerBot(s); bot != nil {
		if s.Status != "archived" && a.isBotPrimaryChat(bot.ID, s.Key) {
			return m.BotsMainChat()
		}
		if disp == "" || disp == strings.TrimSpace(bot.Name) {
			if s.Status == "archived" {
				return m.BotsMainChat()
			}
			return m.BotsUntitledChat()
		}
	}
	return cmp.Or(disp, m.BotsUntitledChat())
}

// botHistorySummaries 返回符合 scope 与 status 条件的机器人会话列表（按归档时间/最近活动时间倒序）。
func (a *app) botHistorySummaries(botID, scope, status string) []discSummary {
	var out []discSummary
	for _, s := range a.disc.list {
		if s.Mirror {
			continue
		}
		archived := s.Status == "archived"
		if status == discHistStatusArchived && !archived {
			continue
		}
		owner := a.summaryOwnerBotID(s)
		if owner == "" {
			continue
		}
		if scope == discHistScopeBot && owner != botID {
			continue
		}
		out = append(out, s)
	}
	sortTime := func(s discSummary) time.Time {
		if s.Status == "archived" && s.ArchivedAt != nil && !s.ArchivedAt.IsZero() {
			return *s.ArchivedAt
		}
		return discSummaryTime(s)
	}
	slices.SortFunc(out, func(x, y discSummary) int {
		tx, ty := sortTime(x), sortTime(y)
		if !tx.Equal(ty) {
			if ty.After(tx) {
				return 1
			}
			return -1
		}
		return cmp.Compare(y.Changed, x.Changed)
	})
	return out
}

// botArchivedSummaries 返回指定机器人名下的全部已归档会话（供侧栏机器人「···」菜单计数与跳转）。
func (a *app) botArchivedSummaries(r store.Bot) []discSummary {
	return a.botHistorySummaries(r.ID, discHistScopeBot, discHistStatusArchived)
}

// openBotArchivedHistory 从侧栏机器人「··· → 已归档会话」直达该机器人右侧栏的「历史 → 对话记录（仅已归档）」。
func (a *app) openBotArchivedHistory(r store.Bot) {
	// 仅当当前界面正停留在该机器人的会话页时才免跳转；若当前在工作区终端页则必须切回该机器人会话。
	activeKey := a.activeDiscKey()
	curBelongs := activeKey != "" && a.disc.d != nil && a.disc.d.key == activeKey && a.summaryOwnerBotID(a.disc.d.info) == r.ID
	if !curBelongs {
		active := a.matchRoleDirectSummaries(r)
		if len(active) > 0 {
			ordered := orderBotChatsPrimaryFirst(active, botPrimaryChatKey(active, r.Name))
			a.openDiscTab(ordered[0].Key)
		} else if archived := a.botArchivedSummaries(r); len(archived) > 0 {
			a.openDiscTab(archived[0].Key)
		}
	}
	a.disc.rightTab = discRightHistory
	a.disc.hist.tab = discHistTabChats
	a.disc.hist.chatScope = discHistScopeBot
	a.disc.hist.chatStatus = discHistStatusArchived
	a.disc.hist.setChatQuery("")
	a.disc.uiRev++
	a.setDiscPanel(true)
	a.markDirty()
}
