package app

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/store"
	"posse/locales"
)

// discBotPendingInfo 记录某条 1:1 会话忙时修改配置后仍在运行中的旧 worker 真实配置。
type discBotPendingInfo struct {
	Worker         string `json:"worker,omitempty"`
	Agent          string `json:"agent,omitempty"`
	Model          string `json:"model,omitempty"`
	Effort         string `json:"effort,omitempty"`
	WorkspaceID    string `json:"workspaceId,omitempty"`
	WorkspaceLabel string `json:"workspaceLabel,omitempty"`
	ConfigVersion  int64  `json:"configVersion,omitempty"`
}

// discBotInspector 渲染机器人会话右侧 4-Tab 详情栏（环境 / 记忆 / 回合 / 飞书）：
// 默认展示「环境」Tab（机器人身份、执行环境、可展开白名单、会话信息与并行/归档生命周期），
// 一键切换到「记忆」（跨会话 MEMORY.md 快速追加 + SOUL.md + 本会话摘要）、「回合」（回合目录秒跳与关键消息）与「飞书」（群旁听同步开关）。
func (a *app) discBotInspector(d *discDetail, members []discMember, archived, compact bool) {
	_, p := curPalette()
	m := L()

	botID := d.effectiveBotID()
	var primary *discMember
	for i := range members {
		if botID != "" && members[i].BotID == botID {
			primary = &members[i]
			break
		}
	}
	if primary == nil && len(members) > 0 {
		primary = &members[0]
	}
	var role *store.Bot
	if botID != "" && d.hostRole() {
		a.ensureRolesLoaded()
		role = a.findGlobalRole(botID)
	}
	if a.loaded {
		a.ensureLarkLoaded()
	}

	tab := a.discBotInspectorTabs(d)
	switch tab {
	case "memory":
		a.discInspectorMemoryTab(d, primary, archived)
		return
	case "turns":
		a.discInspectorTurnsTab(d, archived, compact)
		return
	case "lark":
		a.discInspectorLarkTab(d)
		return
	}

	// --- 1. 机器人身份与实时状态 ---
	ui.Column().Key("bot-inspector-identity").Style(style.Gap(8)).Children(func() {
		botName := d.info.Title
		botDesc := d.info.Description
		agName := ""
		if role != nil {
			botName = cmp.Or(role.Name, botName)
			botDesc = cmp.Or(role.Description, botDesc)
			agName = role.Agent
		}
		if primary != nil {
			botName = cmp.Or(primary.Name, botName)
			if primary.Agent != "" {
				agName = primary.Agent
			}
			if botDesc == "" {
				botDesc = primary.Role
			}
		}
		statusLabel, statusColor, statusGlyphKind := m.DiscBotStatusIdle(), style.Palette.TextMuted, ""
		if primary != nil {
			live, hasLive := d.live[primary.Worker]
			switch {
			case primary.Paused != "":
				statusLabel, statusColor = m.DiscMemberPaused(), p.honey
			case primary.TaskID == "":
				statusLabel = m.DiscBotStatusIdle()
			case hasLive && live == "gone":
				statusLabel, statusColor = m.DiscExecBlocked(), p.honey
			case hasLive:
				if txt := sessionStatusText(m, live); txt != "" {
					statusLabel, statusGlyphKind = txt, live
				}
			case primary.Terminal != nil && primary.Terminal.AgentState != nil:
				if txt := sessionStatusText(m, primary.Terminal.AgentState.Status); txt != "" {
					statusLabel, statusGlyphKind = txt, primary.Terminal.AgentState.Status
				}
			}
			if statusGlyphKind == agent.StatusWaiting {
				statusColor = p.honey
			} else if statusGlyphKind == agent.StatusWorking || statusGlyphKind == agent.StatusStarting {
				statusColor = p.sky
			}
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			a.memberRoleAvatar(botID, agName, tileMedium())
			ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					bodyText(botName, style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
					if statusGlyphKind != "" {
						statusGlyph(statusGlyphKind, fsSmall)
					}
					smallText(statusLabel, statusColor, style.NoShrink(true))
				})
				if botDesc != "" && !strings.HasPrefix(botDesc, "Feishu chat oc_") {
					mutedText(botDesc, style.MaxLines(2), style.LineHeight(1.4))
				}
			})
			if primary != nil && primary.Terminal != nil && d.live[primary.Worker] != "gone" {
				pressable(iconButtonSized(iconTerminal, m.DiscOpenTerminal(), compactBox(), smallIcon())).OnClick(func() {
					a.openDiscWorkerTerminal(primary.Terminal.WorkspaceID, primary.Worker)
					a.markDirty()
				})
			}
		})
		if primary != nil && d.mine(primary.Owner) && (primary.ApplyPending || (primary.TaskID != "" && primary.WorkerConfig != 0 && primary.WorkerConfig != primary.ConfigVersion)) {
			smallText(m.DiscConfigPending(), p.honey, style.LineHeight(1.4))
		}
	})

	// --- 2. 执行环境 ---
	hline()
	a.discBotInspectorEnv(d, primary, role, archived)

	// --- 3. 会话信息与生命周期操作（区分新建并行 vs 归档换新）---
	hline()
	ui.Column().Key("bot-inspector-session").Style(style.Gap(8)).Children(func() {
		cardTitle(m.DiscInspectorSessionInfo())
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			mutedText(m.DiscCreatedAt(d.info.CreatedAt.Local()), style.FontFeatures("tnum"), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			if d.info.MsgSeq > 0 {
				ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Tooltip(m.HistoryMessageCount(int(d.info.MsgSeq))).Children(func() {
					styledIcon(iconDiscussion, fsSmall, p.faint)
					mutedText(fmt.Sprint(d.info.MsgSeq), style.FontFeatures("tnum"), style.SingleLine(true))
				})
			}
		})
		if !archived && d.hostRole() && d.info.BotID != "" {
			ui.Row().Style(style.Gap(6), style.Wrap(true), style.Padding(4, 0, 0, 0)).Children(func() {
				pressable(compactButton(m.DiscNewParallelAction()).Key("bot-ins-parallel")).OnClick(func() {
					a.createBotChat(d.info.BotID, d.info.WorkspaceID)
				})
				pressable(compactButton(m.DiscArchiveResetAction()).Key("bot-ins-reset")).OnClick(func() {
					owner := a.rolesOwner()
					if owner == nil {
						return
					}
					botID, discKey := d.info.BotID, d.key
					a.confirm(m.DiscArchiveResetConfirmTitle(), m.DiscArchiveResetConfirmBody(), m.DiscArchiveResetAction(), func() {
						owner.resetBotDirectChatConfirmed(botID, discKey)
					})
				})
			})
		}
	})
}

func (a *app) discBotInspectorEnv(d *discDetail, primary *discMember, role *store.Bot, archived bool) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	botID := d.effectiveBotID()

	agentName, modelName, effortName, perm := "", "", "", ""
	if primary != nil {
		agentName, modelName, effortName, perm = primary.Agent, primary.Model, primary.Effort, primary.Permission
	}
	if role != nil {
		if agentName == "" {
			agentName = role.Agent
		}
		if modelName == "" {
			modelName = role.Model
		}
		if effortName == "" {
			effortName = role.Effort
		}
		if perm == "" {
			perm = role.Permission
		}
	}
	wsLabel := ""
	if primary != nil {
		wsLabel = a.workspaceRecordLabel(m, primary.WorkspaceID, primary.WorkspaceLabel)
	}
	if wsLabel == "" {
		wsLabel = a.botChatWorkspaceDisplay(m, d.info)
	}
	larkLabel := ""
	if d.info.Lark {
		for _, lb := range a.lark.bots {
			if lb.ID == d.info.LarkBotID {
				larkLabel = cmp.Or(lb.Name, lb.Profile)
				break
			}
		}
		if larkLabel == "" {
			if d.info.LarkChatType == "group" {
				larkLabel = m.BotsLarkGroupBadge()
			} else {
				larkLabel = m.BotsLarkDmBadge()
			}
		}
	} else if botID != "" {
		for _, lb := range a.lark.bots {
			if !lb.IsUserMode() && lb.TargetBotID == botID && lb.Enabled {
				larkLabel = cmp.Or(lb.Name, lb.Profile)
				break
			}
		}
	}

	canSwitchWS := !archived && d.hostRole() && botID != "" && len(a.workspaces) > 0
	hasWritePaths := role != nil && len(role.WritePaths) > 0 && perm != store.BotPermReadOnly
	hasHosts := role != nil && len(role.ReadOnlyHosts) > 0
	hasScripts := role != nil && len(role.TrustedScripts) > 0

	ui.Column().Key("disc-basic-info").Style(style.Gap(12)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			cardTitle(m.DiscInspectorEnv()).Style(style.Grow(1))
			if botID != "" && d.hostRole() {
				pressable(iconButtonSized(iconSettings, m.DiscBotGlobalSettings(), compactBox(), smallIcon())).OnClick(func() {
					a.openRolesWindowToRole(botID)
				})
			}
		})

		infoRow := func(label string, val func()) {
			ui.Row().Style(style.MinHeight(sz(24)), style.Gap(12), style.Align(style.Center)).Children(func() {
				mutedText(label, style.SingleLine(true), style.NoShrink(true))
				ui.Spacer()
				val()
			})
		}

		// 可展开的长标签列表：默认展示前 6 项，超出时提供真实的展开/收起按钮。
		expandableTags := func(groupKey, label string, items []string, mono bool) {
			expKey := d.key + ":" + groupKey
			expanded := b.inspectorExpanded[expKey]
			const maxShown = 6
			shown := items
			if !expanded && len(items) > maxShown {
				shown = items[:maxShown]
			}
			ui.Column().Key("tagblk-" + groupKey).Style(style.Gap(6)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					mutedText(label, style.SingleLine(true))
					smallText(fmt.Sprint(len(items)), p.faint, style.FontFeatures("tnum"))
					ui.Spacer()
					if len(items) > maxShown {
						toggleLbl := m.DiscInspectorExpandAll(len(items))
						if expanded {
							toggleLbl = m.DiscInspectorCollapse()
						}
						btn := ui.Row().Key("tagexp-"+groupKey).Style(
							style.Padding(2, 6), style.Radius(rSmall), style.Align(style.Center),
							style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
						).Role(ui.RoleButton).Label(toggleLbl)
						pressable(btn)
						btn.Children(func() { smallText(toggleLbl, style.Palette.Accent, style.SingleLine(true)) })
						btn.OnClick(func() {
							if b.inspectorExpanded == nil {
								b.inspectorExpanded = map[string]bool{}
							}
							b.inspectorExpanded[expKey] = !expanded
							a.markDirty()
						})
					}
				})
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					for _, item := range shown {
						tx := smallText(item, style.Palette.Text, style.Padding(2, 6), style.Radius(rSmall), style.Background(p.wash), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(item)
						if mono {
							tx.Style(style.Font(monoFont))
						}
					}
				})
			})
		}

		ui.Column().Style(style.Gap(8)).Children(func() {
			if agentName != "" || modelName != "" {
				infoRow(m.BotsAgentLabel(), func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() {
						if agentName != "" {
							agentTile(agentName, smallIcon())
						}
						parts := slices.DeleteFunc([]string{agentTitle(agentName), modelName, effortName}, func(s string) bool { return s == "" })
						smallText(strings.Join(parts, " · "), style.Palette.Text, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					})
				})
			}
			if perm != "" {
				infoRow(m.BotsPermLabel(), func() { rolePermBadge(m, perm) })
			}
			if wsLabel != "" || canSwitchWS {
				label := cmp.Or(wsLabel, m.BotsWorkspaceAutoOption())
				drawWS := func(withCaret bool) {
					styledIcon(iconBranch, fsSmall, p.faint)
					smallText(label, style.Palette.Text, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					if withCaret {
						styledIcon(iconDown, fsSmall, p.faint)
					}
				}
				infoRow(m.DiscProject(), func() {
					if canSwitchWS {
						btn := ui.Row().Key("disc-info-ws").Style(
							style.Padding(2, 6), style.Gap(4), style.Radius(rSmall), style.Align(style.Center), style.Shrink(1), style.MinWidth(0),
							style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
						).Role(ui.RoleButton).Label(label).Tooltip(m.BotsSwitchWorkspace()).Focusable()
						btn.Children(func() { drawWS(true) })
						defWS := ""
						if role != nil {
							defWS = role.DefaultWorkspaceID
						}
						menuButton(btn, func(pm *popMenu) {
							a.populateBotWorkspaceMenu(pm, m, d.info.WorkspaceID, defWS, false, func(wsID string) {
								a.updateBotChatConfig(d.key, map[string]any{"workspaceId": wsID})
							})
						})
					} else {
						ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() { drawWS(false) })
					}
				})
			}
			if larkLabel != "" {
				infoRow(m.LarkTitle(), func() {
					ui.Row().Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() {
						larkIcon(smallIcon()-2, larkLabel)
						smallText(larkLabel, style.Palette.Text, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					})
				})
			}
			if hasWritePaths {
				expandableTags("writePaths", m.BotsWritePathsLabel(), role.WritePaths, true)
			}
			if hasHosts {
				expandableTags("hosts", m.BotsReadOnlyHostsLabel(), role.ReadOnlyHosts, true)
			}
			if hasScripts {
				expandableTags("scripts", m.BotsTrustedScriptsLabel(), role.TrustedScripts, true)
			}
		})
	})
}

func (a *app) discInspectorSummarySection(d *discDetail, primary *discMember, archived bool) {
	_, p := curPalette()
	m := L()
	ui.Column().Key("disc-summary-sec").Style(style.Gap(8)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			cardTitle(m.DiscSummary())
			discTag(m.DiscSummaryShortBadge(), p.wash, style.Palette.TextMuted, style.NoShrink(true))
			ui.Spacer()
			if d.info.SummaryBy != "" && d.info.Summary != "" {
				smallText(d.info.SummaryBy, p.faint, style.SingleLine(true), style.NoShrink(true))
			}
			if !archived && d.hostRole() {
				if primary != nil && d.info.MsgSeq > 0 {
					lbl := m.DiscSummaryGenerate()
					if d.info.Summary != "" {
						lbl = m.DiscSummaryUpdate()
					}
					pressable(compactButton(lbl).Key("disc-sum-gen")).OnClick(func() {
						a.requestDiscSummary(d, primary.ID)
					})
				}
				if d.info.Summary != "" {
					pressable(iconButtonSized(iconClose, m.FieldClear(), miniBox(), fsSmall)).OnClick(func() {
						go a.discussionRequest().discCall("discussion.summary.clear", map[string]any{"discussion": d.key})
					})
				}
			}
		})
		if d.info.Summary != "" {
			if d.summarySrc != d.info.Summary {
				d.summaryMD, d.summarySrc = parseMarkdown(d.info.Summary), d.info.Summary
			}
			ui.Column().Style(style.Padding(8, 12), style.Radius(rControl), style.Background(p.wash)).Selectable().Children(func() {
				mdView{size: fsSmall}.page(d.summaryMD)
			})
		} else {
			mutedText(m.DiscSummaryEmpty(), style.LineHeight(1.45))
		}
	})
}

func (a *app) requestDiscSummary(d *discDetail, memberID string) {
	a = a.windowOwner()
	m := L()
	params := map[string]any{
		"discussion": d.key,
		"body":       m.DiscSummaryPrompt(),
		"target":     memberID,
		"clientId":   fmt.Sprintf("sum_%x", time.Now().UnixNano()),
	}
	go a.discussionRequest().discCall("discussion.post", params)
}

func (a *app) discInspectorKeyMessages(d *discDetail, archived, compact bool) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			cardTitle(m.DiscKeyMessages())
			smallText(fmt.Sprint(len(d.keyMsgs)), p.faint, style.FontFeatures("tnum"))
		})
		for _, km := range d.keyMsgs {
			km := km
			row := ui.Row().Key("key-"+km.ID).Style(
				style.Gap(8), style.Padding(6, 8), style.Radius(rRow), style.Align(style.Start),
				style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
			).Role(ui.RoleButton)
			row.Children(func() {
				styledIcon(iconStar, fsSmall, p.honey, style.Margin(2, 0, 0, 0))
				ui.Column().Style(style.Gap(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					who := m.DiscYou()
					if km.AuthorName != "" && (d.collab == nil || km.AuthorID != d.collab.Self) {
						who = d.personName(km.AuthorID, km.AuthorName)
					}
					ui.Text(who).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)))
					mutedText(firstLineText(km.Body), style.MaxLines(2), style.LineHeight(1.35))
				})
				canUnmark := d.collab == nil || d.hostRole() || km.KeyBy == "" || km.KeyBy == d.collab.Self
				if !archived && canUnmark {
					pressable(iconButtonSized(iconClose, m.DiscUnmarkKey(), miniBox(), fsSmall)).OnClick(func() {
						go a.discussionRequest().discCall("discussion.key", map[string]any{"message": km.ID, "on": false})
					})
				}
			})
			row.OnClick(func() {
				if compact {
					b.panel = false
				}
				a.discJump(d, km.ID, km.Seq)
				a.markDirty()
			})
		}
	})
}

// --- 目标 2：动态任务条、排队队列与单会话环境配置 ---

func discSortedPendingExecs(d *discDetail) (active []discExec, held []discExec, queued []discExec) {
	for _, x := range d.execs {
		switch x.State {
		case "starting", "running", "waiting":
			active = append(active, x)
		case "held", "blocked":
			held = append(held, x)
		case "queued":
			queued = append(queued, x)
		}
	}
	orderKey := func(x discExec) int64 {
		if x.QueueOrder > 0 {
			return x.QueueOrder
		}
		return x.CreatedAt.UnixMilli()
	}
	cmpExec := func(a, b discExec) int {
		if c := cmp.Compare(orderKey(a), orderKey(b)); c != 0 {
			return c
		}
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	}
	slices.SortFunc(active, cmpExec)
	slices.SortFunc(held, cmpExec)
	slices.SortFunc(queued, cmpExec)
	return active, held, queued
}

// discTaskBar 在输入区上方渲染当前会话的动态任务条：
// 覆盖执行中、待审批、待回答、工作区冲突、排队计数、停止与快速跳转；全部空闲时完全收起不占空间。
func (a *app) discTaskBar(d *discDetail) {
	if !d.writable() {
		return
	}
	active, held, queued := discSortedPendingExecs(d)
	var waitingQ *discMessage
	for i := len(d.msgs) - 1; i >= 0; i-- {
		msg := d.msgs[i]
		if msg.Kind == "question" && !answered(d, msg) && d.execs[msg.Execution].State == "waiting" {
			waitingQ = &d.msgs[i]
			break
		}
	}
	pendingPerms := d.perms
	if len(active) == 0 && len(held) == 0 && len(queued) == 0 && waitingQ == nil && len(pendingPerms) == 0 {
		return
	}
	t, p := curPalette()
	m := L()

	// 按紧急程度确定主状态：待审批 > 冲突/阻塞 > 待回答 > 运行中 > 排队
	var bg style.Color = p.wash
	var accent style.Color = p.sky
	var glyph string = agent.StatusWorking
	var label, detail, jumpMsgID string
	var stopExec *discExec

	switch {
	case len(pendingPerms) > 0:
		bg, accent, glyph = soft(t, p.honey), p.honey, agent.StatusWaiting
		label = m.DiscTaskBarApproval(len(pendingPerms))
		detail = pendingPerms[0].Tool
		if x, ok := d.execs[pendingPerms[0].ExecID]; ok {
			jumpMsgID = x.Message
		}
	case len(held) > 0:
		bg, accent, glyph = soft(t, p.honey), p.honey, agent.StatusWaiting
		label = m.DiscTaskBarConflict()
		detail = execReason(m, held[0])
		jumpMsgID = held[0].Message
	case waitingQ != nil:
		bg, accent, glyph = soft(t, p.honey), p.honey, agent.StatusWaiting
		label = m.DiscTaskBarWaiting()
		detail = firstLineText(waitingQ.Body)
		jumpMsgID = waitingQ.ID
	case len(active) > 0:
		x := active[0]
		name := x.Member
		if mem := d.member(x.Member); mem != nil {
			name = mem.Name
		}
		label = m.DiscTaskBarRunning(name)
		if pr, ok := d.progress[x.ID]; ok {
			if pr.Tool != "" {
				detail = pr.Tool
				if pr.ToolInput != "" {
					detail += " · " + pr.ToolInput
				}
			} else if pr.Phase != "" {
				detail = pr.Phase
			}
		}
		jumpMsgID = x.Message
		if d.mine(x.Owner) && (x.State == "running" || x.State == "waiting") {
			xc := x
			stopExec = &xc
		}
	case len(queued) > 0:
		accent, glyph = style.Palette.TextMuted, "ended"
		label = m.DiscTaskBarQueued(len(queued))
		jumpMsgID = queued[0].Message
	}

	ui.Row().Key("disc-task-bar-"+d.key).Style(
		style.Padding(6, discContentInset), style.Gap(8), style.Align(style.Center),
		style.Background(bg), style.BorderWidth(hairline, 0, 0, 0), style.BorderColor(p.line),
	).Children(func() {
		accentBar(3, accent)
		if glyph == "ended" {
			styledIcon(iconHexOutline, fsSmall, style.Palette.TextMuted)
		} else {
			statusGlyph(glyph, fsSmall)
		}
		smallText(label, accent, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
		if detail != "" {
			mutedText(detail, style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
		}
		ui.Spacer()
		if len(queued) > 0 && len(active) > 0 {
			discTag(m.DiscTaskBarQueued(len(queued)), p.fill, style.Palette.TextMuted, style.FontFeatures("tnum"), style.NoShrink(true))
		}
		if jumpMsgID != "" {
			pressable(compactButton(m.DiscTaskBarJump()).Key("taskbar-jump")).OnClick(func() {
				a.discJump(d, jumpMsgID, 0)
				a.markDirty()
			})
		}
		if stopExec != nil {
			sx := *stopExec
			stopName := sx.Member
			if mem := d.member(sx.Member); mem != nil {
				stopName = mem.Name
			}
			pressable(compactButton(m.DiscStop()).Key("taskbar-stop")).OnClick(func() {
				q := a.discussionRequest()
				a.confirm(m.DiscStopConfirm(stopName), m.DiscStopBody(), m.DiscStop(), func() {
					q.discCall("discussion.stop", map[string]any{"execution": sx.ID})
				})
			})
		}
	})
}

// discQueueStrip 展示尚未开始的排队执行，支持查看内容预览、调整顺序（discussion.queue.reorder）和移出队列（discussion.cancel）。
func (a *app) discQueueStrip(d *discDetail) {
	if !d.writable() || d.info.Mirror {
		return
	}
	_, _, queued := discSortedPendingExecs(d)
	var ownQueued []discExec
	for _, x := range queued {
		if d.mine(x.Owner) {
			ownQueued = append(ownQueued, x)
		}
	}
	if len(ownQueued) == 0 {
		return
	}
	_, p := curPalette()
	m := L()
	// 按成员分组以便多成员群里每组独立重排；单人直聊只有一组。
	byMember := map[string][]discExec{}
	var memberOrder []string
	for _, x := range ownQueued {
		if _, exists := byMember[x.Member]; !exists {
			memberOrder = append(memberOrder, x.Member)
		}
		byMember[x.Member] = append(byMember[x.Member], x)
	}
	ui.Column().Key("disc-queue-strip-"+d.key).Style(
		style.Padding(6, discContentInset), style.Gap(4),
		style.Background(p.card), style.BorderWidth(hairline, 0, 0, 0), style.BorderColor(p.line),
	).Children(func() {
		mutedText(m.DiscQueueHeader(len(ownQueued)), style.FontWeight(style.Weight(fwMedium)))
		for _, memID := range memberOrder {
			group := byMember[memID]
			for idx, x := range group {
				i, xc, grp := idx, x, group
				preview := ""
				if msg := d.msg(xc.Message); msg != nil {
					preview = firstLineText(msg.Body)
				}
				if preview == "" {
					preview = xc.ID
				}
				ui.Row().Key("qitem-"+xc.ID).Style(
					style.Gap(6), style.Padding(4, 8), style.Radius(rSmall), style.Background(p.wash), style.Align(style.Center),
				).Children(func() {
					smallText(fmt.Sprintf("#%d", i+1), p.faint, style.FontFeatures("tnum"), style.NoShrink(true))
					if len(memberOrder) > 1 {
						if mem := d.member(xc.Member); mem != nil {
							discTag("@"+mem.Name, p.fill, style.Palette.Accent, style.NoShrink(true))
						}
					}
					smallText(preview, style.Palette.Text, style.MaxLines(1), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					if len(grp) > 1 {
						pressable(iconButtonSized(iconArrowUp, m.DiscQueueMoveUp(), miniBox(), fsSmall).Key("qup-" + xc.ID).Disabled(i == 0)).OnClick(func() {
							if i > 0 {
								a.reorderDiscQueue(d.key, xc.Member, grp, i, i-1)
							}
						})
						pressable(iconButtonSized(iconArrowDown, m.DiscQueueMoveDown(), miniBox(), fsSmall).Key("qdn-" + xc.ID).Disabled(i == len(grp)-1)).OnClick(func() {
							if i < len(grp)-1 {
								a.reorderDiscQueue(d.key, xc.Member, grp, i, i+1)
							}
						})
					}
					pressable(iconButtonSized(iconClose, m.DiscQueueRemove(), miniBox(), fsSmall).Key("qrm-" + xc.ID)).OnClick(func() {
						go a.discussionRequest().discCall("discussion.cancel", map[string]any{"execution": xc.ID})
					})
				})
			}
		}
	})
}

func (a *app) reorderDiscQueue(discKey, memberID string, group []discExec, from, to int) {
	if from < 0 || to < 0 || from >= len(group) || to >= len(group) || from == to {
		return
	}
	ids := make([]string, len(group))
	for i, x := range group {
		ids[i] = x.ID
	}
	ids[from], ids[to] = ids[to], ids[from]
	go a.discussionRequest().discCall("discussion.queue.reorder", map[string]any{
		"discussion": discKey,
		"member":     memberID,
		"executions": ids,
	})
}

// discBotPendingBanner 当 1:1 机器人直聊在忙时修改了环境配置，在输入框内顶部诚实对比「本轮生效中」与「下轮待生效」。
func (a *app) discBotPendingBanner(d *discDetail, mem *discMember) {
	if mem == nil || !d.mine(mem.Owner) {
		return
	}
	pending := mem.ApplyPending || (mem.TaskID != "" && mem.WorkerConfig != 0 && mem.WorkerConfig != mem.ConfigVersion)
	if !pending {
		delete(a.disc.pendingWorker, d.key)
		return
	}
	t, p := curPalette()
	m := L()
	nextParts := slices.DeleteFunc([]string{
		a.workspaceRecordLabel(m, mem.WorkspaceID, mem.WorkspaceLabel),
		discPermShortLabel(m, mem.Permission),
		mem.Model,
		mem.Effort,
	}, func(s string) bool { return s == "" })
	activeParts := []string{}
	if aw, ok := a.disc.pendingWorker[d.key]; ok && aw.Worker != "" && aw.Worker == mem.Worker {
		activeParts = slices.DeleteFunc([]string{
			a.workspaceRecordLabel(m, aw.WorkspaceID, aw.WorkspaceLabel),
			aw.Model,
			aw.Effort,
		}, func(s string) bool { return s == "" })
	} else {
		for _, x := range d.execs {
			if x.Member == mem.ID && store.ExecActive(x.State) {
				activeParts = slices.DeleteFunc([]string{
					a.workspaceRecordLabel(m, x.WorkspaceID, x.WorkspaceLabel),
					x.Model,
					x.Effort,
				}, func(s string) bool { return s == "" })
				break
			}
		}
	}
	if len(activeParts) == 0 {
		activeParts = []string{agentTitle(mem.Agent)}
	}
	ui.Row().Key("bot-pending-cfg-"+d.key).Style(
		style.Gap(6), style.Padding(6, 8), style.Radius(rSmall), style.Background(soft(t, p.honey)), style.Align(style.Center),
	).Children(func() {
		styledIcon(iconHexAlert, fsSmall, p.honey)
		smallText(m.DiscConfigPendingBanner(strings.Join(nextParts, " · "), strings.Join(activeParts, " · ")), p.honey, style.LineHeight(1.35), style.Grow(1), style.Shrink(1), style.MinWidth(0))
	})
}

func discPermShortLabel(m locales.Messages, perm string) string {
	switch perm {
	case store.BotPermReadOnly:
		return m.BotsPermReadOnly()
	case store.BotPermSkip:
		return m.BotsPermSkip()
	case store.BotPermAsk:
		return m.BotsPermAsk()
	default:
		return ""
	}
}

// discBotEnvBar 在 1:1 机器人直聊输入框底部提供本会话专属的项目/分支、权限、模型与思考深度选择器。
// 所有修改仅走 bot.chat.config 作用于当前会话，不改全局默认或其他并行会话；模型与思考深度按真实 agent.models 能力动态渲染。
func (a *app) discBotEnvBar(d *discDetail, mem *discMember, role *store.Bot) {
	if mem == nil || d.info.BotID == "" || !d.hostRole() || !d.writable() {
		return
	}
	_, p := curPalette()
	m := L()
	agName := agent.NormalizeName(mem.Agent)
	if agentCanConfigureModel(agName) {
		a.ensureAgentModels(agName, false)
	}
	chipStyle := func(key, tip string) ui.Element {
		el := ui.Row().Key(key).Style(
			style.Gap(4), style.MinHeight(compactBox()), style.Padding(2, 6), style.Radius(rRow), style.Align(style.Center),
			style.Background(p.card), style.Hover(style.Background(p.fillHi)), hoverColorTransition, style.Shrink(1), style.MinWidth(0),
		).Role(ui.RoleButton).Tooltip(tip)
		pressable(el)
		return el
	}

	// 1. 项目/分支
	if len(a.workspaces) > 0 {
		wsLabel := cmp.Or(a.workspaceRecordLabel(m, mem.WorkspaceID, mem.WorkspaceLabel), a.botChatWorkspaceDisplay(m, d.info), m.BotsWorkspaceAutoOption())
		btn := chipStyle("env-ws-"+d.key, m.DiscConfigSessionScope())
		btn.Children(func() {
			styledIcon(iconBranch, fsSmall, style.Palette.TextMuted)
			smallText(wsLabel, style.Palette.Text, style.Font(monoFont), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
			styledIcon(iconDown, fsSmall, style.Palette.TextMuted)
		})
		defWS := ""
		if role != nil {
			defWS = role.DefaultWorkspaceID
		}
		menuButton(btn, func(pm *popMenu) {
			a.populateBotWorkspaceMenu(pm, m, mem.WorkspaceID, defWS, false, func(wsID string) {
				a.updateBotChatConfig(d.key, map[string]any{"workspaceId": wsID})
			})
		})
	}

	// 2. 权限档位
	effPerm := mem.Permission
	if effPerm == "" && role != nil {
		effPerm = role.Permission
	}
	permLabel := cmp.Or(discPermShortLabel(m, effPerm), m.BotsPermAsk())
	permBtn := chipStyle("env-perm-"+d.key, m.DiscConfigSessionScope())
	permBtn.Children(func() {
		smallText(permLabel, style.Palette.Text, style.SingleLine(true))
		styledIcon(iconDown, fsSmall, style.Palette.TextMuted)
	})
	menuButton(permBtn, func(pm *popMenu) {
		for _, opt := range []struct {
			val, label string
		}{
			{store.BotPermAsk, m.BotsPermAsk()},
			{store.BotPermSkip, m.BotsPermSkip()},
			{store.BotPermReadOnly, m.BotsPermReadOnly()},
		} {
			o := opt
			if pm.Item(o.label).Checked(effPerm == o.val).Chosen() {
				a.updateBotChatConfig(d.key, map[string]any{"permission": o.val})
			}
		}
	})

	// 3. 模型与思考深度（基于真实 agent.models 目录与 effectiveLaunchCap 动态展示）
	if agentCanConfigureModel(agName) {
		list := a.modelCatalogs[agName]
		displayModels := agent.DisplayModels(list)
		curModel := strings.TrimSpace(mem.Model)
		curEffort := strings.TrimSpace(mem.Effort)
		selOpt, _, efforts, _ := effectiveLaunchCap(agName, list, agentLaunchPref{Model: curModel, Effort: curEffort})
		modelLabel := curModel
		if selOpt != nil && selOpt.Label != "" {
			modelLabel = selOpt.Label
		}
		if modelLabel == "" {
			if list.DefaultModel != "" {
				modelLabel = m.DiscConfigModelDefault(list.DefaultModel)
			} else {
				modelLabel = m.DiscConfigModelAuto()
			}
		}
		mBtn := chipStyle("env-model-"+d.key, m.DiscConfigSessionScope())
		mBtn.Children(func() {
			smallText(modelLabel, style.Palette.Text, style.Font(monoFont), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
			styledIcon(iconDown, fsSmall, style.Palette.TextMuted)
		})
		menuButton(mBtn, func(pm *popMenu) {
			defLbl := m.DiscConfigModelAuto()
			if list.DefaultModel != "" {
				defLbl = m.DiscConfigModelDefault(list.DefaultModel)
			}
			if pm.Item(defLbl).Checked(curModel == "").Chosen() {
				a.updateBotChatConfig(d.key, map[string]any{"model": "", "effort": ""})
			}
			if len(displayModels) > 0 {
				pm.Separator()
				for _, opt := range displayModels {
					o := opt
					lbl := cmp.Or(o.Label, o.ID)
					if pm.Item(lbl).Checked(strings.EqualFold(curModel, o.ID)).Chosen() {
						patch := map[string]any{"model": o.ID}
						if curEffort != "" && len(o.Efforts) > 0 && !slices.ContainsFunc(o.Efforts, func(e string) bool { return strings.EqualFold(e, curEffort) }) {
							patch["effort"] = ""
						}
						a.updateBotChatConfig(d.key, patch)
					}
				}
			}
		})

		if len(efforts) > 0 {
			effLabel := cmp.Or(curEffort, m.DiscConfigEffortAuto())
			eBtn := chipStyle("env-effort-"+d.key, m.DiscConfigSessionScope())
			eBtn.Children(func() {
				smallText(effLabel, style.Palette.Text, style.Font(monoFont), style.SingleLine(true))
				styledIcon(iconDown, fsSmall, style.Palette.TextMuted)
			})
			menuButton(eBtn, func(pm *popMenu) {
				if pm.Item(m.DiscConfigEffortAuto()).Checked(curEffort == "").Chosen() {
					a.updateBotChatConfig(d.key, map[string]any{"effort": ""})
				}
				pm.Separator()
				for _, ef := range efforts {
					ev := ef
					if pm.Item(ev).Checked(strings.EqualFold(curEffort, ev)).Chosen() {
						a.updateBotChatConfig(d.key, map[string]any{"effort": ev})
					}
				}
			})
		}
	}
}

// updateBotChatConfig 调用单会话配置接口 bot.chat.config；失败时诚实报错绝不伪造成功，忙时暂存并记录旧 worker 配置。
func (a *app) updateBotChatConfig(discKey string, patch map[string]any) {
	owner := a.rolesOwner()
	if owner == nil || owner.c == nil || strings.TrimSpace(discKey) == "" {
		return
	}
	req := map[string]any{"discussion": discKey}
	for k, v := range patch {
		req[k] = v
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		var out struct {
			Pending      bool                `json:"pending"`
			ActiveWorker *discBotPendingInfo `json:"activeWorker,omitempty"`
		}
		err := owner.c.Call(ctx, "bot.chat.config", req, &out)
		cancel()
		owner.update(func() {
			if err != nil {
				owner.err = errtext.Text(err)
				return
			}
			owner.err = ""
			if out.Pending && out.ActiveWorker != nil {
				if owner.disc.pendingWorker == nil {
					owner.disc.pendingWorker = map[string]discBotPendingInfo{}
				}
				owner.disc.pendingWorker[discKey] = *out.ActiveWorker
			} else if !out.Pending {
				delete(owner.disc.pendingWorker, discKey)
			}
			owner.discSeq.Store(0)
			if owner.disc.d != nil && owner.disc.d.key == discKey {
				owner.setWantedDisc(discKey, 0)
			}
			owner.wakePoll()
		})
	}()
}

// --- 目标 3：可发现消息操作入口（固定高度零布局抖动，兼容文本选区与右键菜单）---

func (a *app) discMessageMoreButton(rowEl ui.Element, d *discDetail, msg discMessage, archived bool) {
	m := L()
	btn := iconButtonSized(iconMore, m.DiscMore(), miniBox(), fsSmall).Key("msg-more-" + msg.ID)
	pressable(btn)
	menuButton(btn, func(pm *popMenu) {
		a.populateDiscMessageMenu(pm, rowEl, d, msg, archived)
	})
}

func (a *app) populateDiscMessageMenu(pm *popMenu, target ui.Element, d *discDetail, msg discMessage, archived bool) {
	m := L()
	if !archived {
		if pm.Item(m.DiscQuote()).Chosen() {
			a.quoteDiscMessage(d, msg)
		}
		keyLabel := m.DiscMarkKey()
		if msg.KeyAt != nil {
			keyLabel = m.DiscUnmarkKey()
		}
		if pm.Item(keyLabel).Chosen() {
			go a.discussionRequest().discCall("discussion.key", map[string]any{"message": msg.ID, "on": msg.KeyAt == nil})
		}
		saveBotID := d.effectiveBotID()
		if msg.AuthorMember != "" {
			if mem := d.member(msg.AuthorMember); mem != nil && mem.BotID != "" {
				saveBotID = mem.BotID
			}
		}
		if msg.Kind == "reply" && saveBotID != "" && d.hostRole() && strings.TrimSpace(msg.Body) != "" {
			if pm.Item(m.DiscMemorySaveToBot()).Chosen() {
				a.appendDiscBotMemory(saveBotID, firstLineText(msg.Body))
				a.setDiscInspectorTab(d.key, "memory")
			}
		}
	}
	if pm.Item(m.CommonCopy()).Chosen() {
		text := msg.Body
		if sels := target.SelectedTexts(); len(sels) > 0 {
			var parts []string
			for _, sel := range sels {
				if sel.Text != "" {
					parts = append(parts, sel.Text)
				}
			}
			if len(parts) > 0 {
				text = strings.Join(parts, "\n")
			}
		}
		mygo.Clipboard.WriteText(text)
	}
	if pm.Item(m.DiscCopyID()).Chosen() {
		mygo.Clipboard.WriteText(msg.ID)
	}
}

// --- 目标 4 & 6：已裁决审批回显（状态 + 决策来源）---

func discExecResolvedPerms(all []discResolvedPerm, x discExec) []discResolvedPerm {
	if len(all) == 0 || x.Worker == "" {
		return nil
	}
	var items []discResolvedPerm
	for _, rp := range all {
		if rp.Worker != x.Worker {
			continue
		}
		if x.StartedAt != nil && rp.CreatedAt.Before(x.StartedAt.Add(-2*time.Second)) {
			continue
		}
		// 同一 worker 跨多轮复用时，用结束时间上界避免后续轮次的审批回显到已结束轮次上。
		if x.EndedAt != nil && rp.CreatedAt.After(x.EndedAt.Add(2*time.Second)) {
			continue
		}
		items = append(items, rp)
	}
	return items
}

func (a *app) discResolvedPermStrip(d *discDetail, x discExec) {
	items := discExecResolvedPerms(d.resolvedPerms, x)
	if len(items) == 0 {
		return
	}
	_, p := curPalette()
	m := L()
	ui.Column().Key("rperms-"+x.ID).Style(style.Gap(4), style.MinWidth(0)).Children(func() {
		for _, rp := range items {
			statusText, statusColor := discResolvedPermText(m, p, rp.Behavior, rp.Source)
			srcLabel := discPermSourceLabel(m, rp.Source)
			ui.Row().Key("rperm-"+rp.ID).Style(
				style.Gap(6), style.Padding(4, 8), style.Radius(rSmall), style.Background(p.card), style.Align(style.Center), style.Wrap(true),
			).Children(func() {
				styledIcon(iconCheck, fsSmall, statusColor)
				smallText(statusText, statusColor, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
				if srcLabel != "" {
					discTag(srcLabel, p.fill, style.Palette.TextMuted, style.NoShrink(true))
				}
				if rp.Tool != "" {
					smallText(rp.Tool, style.Palette.Text, style.Font(monoFont), style.NoShrink(true))
				}
				if rp.Summary != "" {
					mutedText(rp.Summary, style.Font(monoFont), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
				}
			})
		}
	})
}

func discResolvedPermText(m locales.Messages, p palette, behavior, source string) (string, style.Color) {
	cleanSrc := strings.TrimSuffix(source, ":session")
	sessionScoped := strings.HasSuffix(source, ":session")
	switch {
	case behavior == "allow" && sessionScoped:
		return m.DiscPermResolvedAllowSession(), p.sage
	case behavior == "allow":
		return m.DiscPermResolvedAllow(), p.sage
	case cleanSrc == "timeout":
		return m.DiscPermResolvedTimeout(), p.honey
	case cleanSrc == "cancelled":
		return m.DiscPermResolvedCancelled(), style.Palette.TextMuted
	case behavior == "deny":
		return m.DiscPermResolvedDeny(), style.Palette.Danger
	case cleanSrc == "desktop" && behavior == "":
		return m.DiscPermResolvedTerminal(), style.Palette.TextMuted
	default:
		return m.DiscPermResolvedAllow(), style.Palette.TextMuted
	}
}

func discPermSourceLabel(m locales.Messages, source string) string {
	switch strings.TrimSuffix(source, ":session") {
	case "desktop":
		return m.DiscPermSourceDesktop()
	case "mobile":
		return m.DiscPermSourceMobile()
	case "feishu":
		return m.DiscPermSourceFeishu()
	default:
		return ""
	}
}

// --- 目标 5：本轮真实文件变更与真实测试结果交付条 ---

func (a *app) discDeliverableBar(d *discDetail, x discExec) {
	var files []store.ExecTraceFile
	var tests []store.ExecTraceTest
	if x.Deliverable != nil {
		files = x.Deliverable.Files
		tests = x.Deliverable.Tests
	} else if tr, ok := a.disc.traceData[x.ID]; ok {
		files = tr.Summary.Files
		tests = tr.Summary.Tests
	}
	if len(files) == 0 && len(tests) == 0 {
		return
	}
	t, p := curPalette()
	m := L()
	ws := a.workspace(x.WorkspaceID)
	if ws == nil && d.info.WorkspaceID != "" {
		ws = a.workspace(d.info.WorkspaceID)
	}
	ui.Column().Key("deliv-"+x.ID).Style(style.Gap(6), style.Padding(4, 0, 0, 0), style.MinWidth(0)).Children(func() {
		if len(files) > 0 {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				mutedText(m.DiscDeliverableFiles(len(files)), style.NoShrink(true))
				var root string
				if ws != nil {
					// 文件/Git 面板尚未打开时 v.git.repo 为空，需回退 ws.Path 才能加载 diff。
					if v := a.files[ws.ID]; v != nil && v.root == filepath.Clean(ws.Path) {
						root = v.git.repo
					}
					root = cmp.Or(root, ws.Path)
				}
				siblings := make([]diffSpec, 0, len(files))
				for _, f := range files {
					siblings = append(siblings, diffSpec{root: root, rel: f.Path, oldRev: "HEAD"})
				}
				for i, f := range files {
					f := f
					spec := siblings[i]
					if ws == nil {
						ui.Row().Key(fmt.Sprint("dfile-", x.ID, "-", i)).Style(
							style.Gap(4), style.Padding(2, 8), style.Radius(rRow), style.Align(style.Center),
							style.Background(p.wash),
						).Tooltip(f.Path).Children(func() {
							fileGlyph(f.Path, fsSmall)
							smallText(shortPath(f.Path), style.Palette.TextMuted, style.Font(monoFont), style.MaxLines(1))
						})
						continue
					}
					chip := ui.Row().Key(fmt.Sprint("dfile-", x.ID, "-", i)).Style(
						style.Gap(4), style.Padding(2, 8), style.Radius(rRow), style.Align(style.Center),
						style.Background(p.wash), style.Hover(style.Background(p.fill)), hoverColorTransition,
					).Role(ui.RoleButton).Tooltip(m.DiscDeliverableOpenDiff(f.Path))
					pressable(chip)
					chip.Children(func() {
						fileGlyph(f.Path, fsSmall)
						smallText(shortPath(f.Path), style.Palette.Accent, style.Font(monoFont), style.MaxLines(1))
					})
					chip.OnClick(func() {
						if ws.Branch != "" {
							a.openDiff(ws, spec, siblings, true)
						} else {
							a.openFile(ws, filepath.Join(ws.Path, filepath.FromSlash(f.Path)), 0, [2]int{})
						}
						a.markDirty()
					})
				}
			})
		}
		if len(tests) > 0 {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				mutedText(m.DiscDeliverableTests(), style.NoShrink(true))
				for i, tr := range tests {
					badge, bg, fg := m.DiscTestUnknown(), p.wash, style.Palette.TextMuted
					switch tr.Status {
					case "passed":
						badge, bg, fg = m.DiscTestPassed(), soft(t, p.sage), p.sage
					case "failed":
						badge, bg, fg = m.DiscTestFailed(), soft(t, style.Palette.Danger), style.Palette.Danger
					}
					ui.Row().Key(fmt.Sprint("dtest-", x.ID, "-", i)).Style(
						style.Gap(4), style.Padding(2, 8), style.Radius(rRow), style.Background(bg), style.Align(style.Center),
					).Tooltip(tr.Command).Children(func() {
						smallText(badge, fg, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
						smallText(tr.Command, style.Palette.Text, style.Font(monoFont), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
					})
				}
			})
		}
	})
}

// --- 目标 7：第三方飞书卡片 2.0 结构化只读展示 ---

func discExternalCardAccent(t *ui.Theme, p palette, colorName string) (style.Color, style.Color) {
	switch colorName {
	case "red":
		return style.Palette.Danger, soft(t, style.Palette.Danger)
	case "orange", "yellow":
		return p.honey, soft(t, p.honey)
	case "green":
		return p.sage, soft(t, p.sage)
	case "purple":
		c := dataColor(t, 3)
		return c, soft(t, c)
	case "grey":
		return style.Palette.TextMuted, p.wash
	default:
		return p.sky, soft(t, p.sky)
	}
}

func (a *app) discExternalCard(d *discDetail, msg discMessage, card *store.ExternalCard) {
	if card == nil {
		return
	}
	t, p := curPalette()
	m := L()
	b := &a.disc
	showFallback := b.extCardFallback[msg.ID]
	hdrAccent, hdrBg := discExternalCardAccent(t, p, card.HeaderColor)

	ui.Column().Key("extcard-"+msg.ID).Style(
		style.Radius(rCard), style.Background(p.card),
		style.BorderWidth(hairline), style.BorderColor(p.line),
		style.Overflow(style.Clip), style.MinWidth(0),
	).Children(func() {
		// 顶色带：反映 Card 2.0 header.template 语义色，展示标题、标签、只读标识、来源与时间
		ui.Column().Style(
			style.Gap(4), style.Padding(8, 12), style.Background(hdrBg),
			style.BorderWidth(0, 0, hairline, 0), style.BorderColor(p.line),
		).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
				larkIcon(smallIcon()-2, m.DiscExtCardBadge())
				discTag(m.DiscExtCardBadge(), p.card, hdrAccent, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
				for i, tg := range card.HeaderTags {
					discTag(tg, p.card, hdrAccent, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true)).Key(fmt.Sprint("exttag-", msg.ID, "-", i))
				}
				if card.Source != "" {
					smallText(card.Source, style.Palette.TextMuted, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
				}
				ui.Spacer()
				if card.SentAt != nil {
					mutedText(m.AppTime(card.SentAt.Local()), style.FontFeatures("tnum"), style.NoShrink(true))
				}
			})
			if card.Title != "" {
				bodyText(card.Title, style.FontWeight(style.Weight(fwMedium)), style.TextColor(hdrAccent), style.LineHeight(1.4)).Selectable()
			}
			if card.Subtitle != "" {
				mutedText(card.Subtitle, style.LineHeight(1.4)).Selectable()
			}
		})

		ui.Column().Style(style.Gap(8), style.Padding(8, 12), style.MinWidth(0)).Children(func() {
			if strings.TrimSpace(card.Body) != "" {
				blocks := parseMarkdown(strings.TrimSpace(card.Body))
				ui.Column().Key("extcard-body-" + msg.ID).Selectable().Children(func() {
					mdView{size: fsSmall}.page(blocks)
				})
			}
			if len(card.Persons) > 0 {
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					for i, person := range card.Persons {
						discTag("@"+person, p.wash, style.Palette.TextMuted, style.NoShrink(true)).Key(fmt.Sprint("extp-", msg.ID, "-", i))
					}
				})
			}
			if len(card.Fields) > 0 {
				ui.Column().Style(style.Gap(4), style.Padding(6, 8), style.Radius(rSmall), style.Background(p.wash)).Children(func() {
					for i, f := range card.Fields {
						ui.Row().Key(fmt.Sprint("extf-", msg.ID, "-", i)).Style(style.Gap(8), style.Align(style.Start)).Children(func() {
							if f.Label != "" {
								mutedText(f.Label, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
							}
							smallText(f.Value, style.Palette.Text, style.LineHeight(1.4), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Selectable()
						})
					}
				})
			}
			// Card 2.0 结构化表格
			for ti, tbl := range card.Tables {
				if len(tbl.Rows) == 0 {
					continue
				}
				ui.Column().Key(fmt.Sprint("exttbl-", msg.ID, "-", ti)).Style(
					style.Radius(rSmall), style.BorderWidth(hairline), style.BorderColor(p.line), style.Overflow(style.Clip),
				).Children(func() {
					if len(tbl.Columns) > 0 {
						ui.Row().Style(style.Padding(6, 8), style.Gap(8), style.Background(p.wash), style.BorderWidth(0, 0, hairline, 0), style.BorderColor(p.line)).Children(func() {
							for ci, col := range tbl.Columns {
								mutedText(col, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Basis(0), style.MinWidth(0), style.MaxLines(1)).Key(fmt.Sprint("th-", ci))
							}
						})
					}
					for ri, row := range tbl.Rows {
						bw := float32(hairline)
						if ri == len(tbl.Rows)-1 {
							bw = 0
						}
						ui.Row().Key(fmt.Sprint("tr-", ri)).Style(style.Padding(6, 8), style.Gap(8), style.BorderWidth(0, 0, bw, 0), style.BorderColor(p.line)).Children(func() {
							for ci, cell := range row {
								smallText(cell, style.Palette.Text, style.Grow(1), style.Basis(0), style.MinWidth(0), style.MaxLines(2)).Key(fmt.Sprint("td-", ci)).Selectable()
							}
						})
					}
				})
			}
			// Card 2.0 可折叠面板（默认收起）
			for pi, panel := range card.Panels {
				pKey := fmt.Sprint(msg.ID, ":", pi)
				open := b.cardPanelOpen[pKey]
				pTitle := cmp.Or(panel.Title, m.DiscExtCardPanelDefault())
				ui.Column().Key("extpnl-"+pKey).Style(
					style.Radius(rSmall), style.BorderWidth(hairline), style.BorderColor(p.line), style.Overflow(style.Clip),
				).Children(func() {
					head := ui.Row().Style(
						style.Gap(6), style.Padding(6, 8), style.Background(p.wash),
						style.Hover(style.Background(p.fill)), hoverColorTransition, style.Align(style.Center),
					).Role(ui.RoleButton).Label(pTitle)
					pressable(head)
					head.Children(func() {
						ic := iconChevron
						if open {
							ic = iconDown
						}
						styledIcon(ic, fsSmall, style.Palette.TextMuted)
						mutedText(pTitle, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.MinWidth(0), style.MaxLines(1))
					})
					head.OnClick(func() {
						if b.cardPanelOpen == nil {
							b.cardPanelOpen = map[string]bool{}
						}
						b.cardPanelOpen[pKey] = !open
						b.uiRev++
						a.markDiscDirty()
					})
					if open && strings.TrimSpace(panel.Body) != "" {
						ui.Box().Style(style.Padding(6, 8), style.Background(p.code)).Children(func() {
							smallText(panel.Body, style.Palette.TextMuted, style.Font(monoFont), style.LineHeight(1.45)).Selectable()
						})
					}
				})
			}
			// 仅展示安全校验通过的 http/https 外链与可靠的原消息链接；被剥离的回调按钮以灰态只读胶囊诚实提示。
			var safeLinks []store.CardLink
			for _, lk := range card.Links {
				if u := safeExternalCardURL(lk.URL); u != "" {
					safeLinks = append(safeLinks, store.CardLink{Label: lk.Label, URL: u})
				}
			}
			safeMsgURL := safeExternalCardURL(card.MessageURL)
			if len(safeLinks) > 0 || safeMsgURL != "" || len(card.DisabledActions) > 0 {
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					for i, lk := range safeLinks {
						urlStr := lk.URL
						chip := ui.Row().Key(fmt.Sprint("extlk-", msg.ID, "-", i)).Style(
							style.Gap(4), style.Padding(4, 8), style.Radius(rRow), style.Align(style.Center),
							style.Background(p.wash), style.Hover(style.Background(p.fill)), hoverColorTransition,
						).Role(ui.RoleButton).Tooltip(urlStr)
						pressable(chip)
						chip.Children(func() {
							styledIcon(iconLink, fsSmall, style.Palette.Accent)
							smallText(cmp.Or(lk.Label, urlStr), style.Palette.Accent, style.MaxLines(1))
						})
						chip.OnClick(func() {
							if safe := safeExternalCardURL(urlStr); safe != "" {
								_ = mygo.Shell.OpenExternal(safe)
							}
						})
					}
					if safeMsgURL != "" {
						msgURL := safeMsgURL
						orig := ui.Row().Key("extorig-"+msg.ID).Style(
							style.Gap(4), style.Padding(4, 8), style.Radius(rRow), style.Align(style.Center),
							style.Background(p.tint), style.Hover(style.Background(p.fill)), hoverColorTransition,
						).Role(ui.RoleButton).Tooltip(msgURL)
						pressable(orig)
						orig.Children(func() {
							styledIcon(iconLink, fsSmall, style.Palette.Accent)
							smallText(m.DiscExtCardOpenOriginal(), style.Palette.Accent, style.NoShrink(true))
						})
						orig.OnClick(func() {
							if safe := safeExternalCardURL(msgURL); safe != "" {
								_ = mygo.Shell.OpenExternal(safe)
							}
						})
					}
					for i, act := range card.DisabledActions {
						ui.Row().Key(fmt.Sprint("extdis-", msg.ID, "-", i)).Style(
							style.Gap(4), style.Padding(2, 8), style.Radius(rRow), style.Align(style.Center),
							style.Background(p.wash), style.BorderWidth(hairline), style.BorderColor(p.line),
						).Children(func() {
							styledIcon(iconLock, fsSmall-1, p.faint)
							smallText(m.DiscExtCardDisabledHint(act), p.faint, style.SingleLine(true))
						})
					}
				})
			}
			if card.TemplateID != "" {
				mutedText(m.DiscExtCardTemplateRef(card.TemplateID), style.Font(monoFont))
			}
			if card.CardID != "" {
				mutedText(m.DiscExtCardEntityRef(card.CardID), style.Font(monoFont))
			}
			if note := discExternalCardDegradeNote(card.DegradeNote); note != "" {
				smallText(note, p.honey, style.LineHeight(1.35))
			}
			if showFallback && strings.TrimSpace(card.Fallback) != "" {
				ui.Box().Style(style.Padding(6, 8), style.Radius(rSmall), style.Background(p.code)).Children(func() {
					ui.Text(card.Fallback).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.4)).Selectable()
				})
			}
			if strings.TrimSpace(card.Fallback) != "" || d.writable() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					if d.writable() {
						qbtn := ui.Row().Key("extq-"+msg.ID).Style(
							style.Gap(4), style.Padding(2, 6), style.Radius(rSmall), style.Background(style.Transparent),
							style.Hover(style.Background(p.wash)), hoverColorTransition, style.Align(style.Center),
						).Role(ui.RoleButton).Label(m.DiscExtCardQuoteInspect())
						pressable(qbtn)
						qbtn.Children(func() {
							styledIcon(iconReply, fsSmall, style.Palette.Accent)
							smallText(m.DiscExtCardQuoteInspect(), style.Palette.Accent, style.SingleLine(true))
						})
						qbtn.OnClick(func() { a.quoteDiscMessage(d, msg) })
					}
					ui.Spacer()
					if strings.TrimSpace(card.Fallback) != "" {
						lbl := m.DiscExtCardShowFallback()
						if showFallback {
							lbl = m.DiscExtCardHideFallback()
						}
						btn := ui.Row().Key("extfb-"+msg.ID).Style(
							style.Padding(2, 6), style.Radius(rSmall), style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
						).Role(ui.RoleButton).Label(lbl)
						pressable(btn)
						btn.Children(func() { smallText(lbl, style.Palette.Accent, style.SingleLine(true)) })
						btn.OnClick(func() {
							if b.extCardFallback == nil {
								b.extCardFallback = map[string]bool{}
							}
							b.extCardFallback[msg.ID] = !showFallback
							a.markDirty()
						})
					}
				})
			}
		})
	})
}

// safeExternalCardURL 仅放行带有效 Host 的 http/https 外链，防止非 HTTP 协议被传入系统打开。
func safeExternalCardURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	if !webURL(u.String()) {
		return ""
	}
	return u.String()
}

// discExternalCardDegradeNote 翻译第三方卡片的英文降级提示，兼容空格拼接的多句降级说明。
func discExternalCardDegradeNote(note string) string {
	note = strings.TrimSpace(note)
	if note == "" {
		return ""
	}
	if translated := errtext.Message(note); translated != note {
		return translated
	}
	parts := strings.Split(note, ". ")
	if len(parts) <= 1 {
		return note
	}
	out := make([]string, len(parts))
	for i, part := range parts {
		s := strings.TrimSpace(part)
		if i < len(parts)-1 && !strings.HasSuffix(s, ".") {
			s += "."
		}
		out[i] = errtext.Message(s)
	}
	return strings.Join(out, " ")
}
