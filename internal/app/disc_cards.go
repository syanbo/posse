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
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/lark"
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
	if botID != "" {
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
		}
		statusLabel, statusColor, statusGlyphKind := m.DiscBotStatusIdle(), style.Palette.TextMuted, ""
		if primary != nil {
			live, hasLive := d.live[primary.Worker]
			hasPendingPerm := false
			if primary.Worker != "" {
				for _, perm := range d.perms {
					if perm.Worker == primary.Worker {
						hasPendingPerm = true
						break
					}
				}
			}
			switch {
			case hasPendingPerm:
				statusLabel, statusGlyphKind = m.DiscPermRequired(), agent.StatusWaiting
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
		if primary != nil && (primary.ApplyPending || (primary.TaskID != "" && primary.WorkerConfig != 0 && primary.WorkerConfig != primary.ConfigVersion)) {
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
		if !archived && (d.info.BotID != "" || d.info.Lark) {
			ui.Row().Style(style.Gap(6), style.Wrap(true), style.Padding(4, 0, 0, 0)).Children(func() {
				pressable(compactButton(m.DiscRestartSession()).Key("bot-ins-restart-session")).OnClick(func() {
					a.askRestartDiscSession(m, d.key, false)
				})
				if d.info.BotID != "" {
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
				}
			})
		}
	})
}

func (a *app) discBotInspectorEnv(d *discDetail, primary *discMember, role *store.Bot, archived bool) {
	_, p := curPalette()
	m := L()
	b := &a.disc
	botID := d.effectiveBotID()

	agentName, modelName, effortName, perm, sandbox := "", "", "", "", ""
	if primary != nil {
		agentName, modelName, effortName, perm, sandbox = primary.Agent, primary.Model, primary.Effort, primary.Permission, primary.Sandbox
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
		if sandbox == "" {
			sandbox = role.Sandbox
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
		clamped := a.resolveDiscLarkPolicy(d, botID, perm, sandbox)
		perm, sandbox, larkLabel = clamped.perm, clamped.sandbox, clamped.larkLabel
		if d.info.LarkChatType == "task" {
			if larkLabel != "" {
				larkLabel += " · " + m.BotsLarkTaskBadge()
			} else {
				larkLabel = m.BotsLarkTaskBadge()
			}
		} else if larkLabel == "" {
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

	hasWritePaths := role != nil && len(role.WritePaths) > 0 && perm != store.BotPermReadOnly
	hasHosts := role != nil && len(role.ReadOnlyHosts) > 0
	hasScripts := role != nil && len(role.TrustedScripts) > 0
	hasMCP := role != nil && len(role.AllowedMCPServers) > 0
	hasPlugins := role != nil && len(role.AllowedPlugins) > 0

	ui.Column().Key("disc-basic-info").Style(style.Gap(12)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			cardTitle(m.DiscInspectorEnv()).Style(style.Grow(1))
			if botID != "" {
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
		// 路径类列表（可写路径、受信脚本）逐条换行完整展示，避免同前缀长路径被截断成完全相同的尾巴。
		expandableTags := func(groupKey, label string, items []string, mono, multiline bool) {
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
				if multiline {
					ui.Column().Style(style.Gap(6)).Children(func() {
						for _, item := range shown {
							tx := smallText(item, style.Palette.Text, style.Width(style.Fill), style.Padding(4, 8), style.Radius(rSmall), style.Background(p.wash), style.BreakAll(true), style.LineHeight(1.35)).Selectable()
							if mono {
								tx.Style(style.Font(monoFont))
							}
						}
					})
				} else {
					ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
						for _, item := range shown {
							tx := smallText(item, style.Palette.Text, style.Padding(2, 6), style.Radius(rSmall), style.Background(p.wash), style.BreakAll(true), style.LineHeight(1.3)).Selectable()
							if mono {
								tx.Style(style.Font(monoFont))
							}
						}
					})
				}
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
				infoRow(m.BotsPermLabel(), func() { rolePolicyBadge(m, perm, sandbox) })
			}
			if wsLabel != "" || botID != "" {
				label := cmp.Or(wsLabel, m.BotsWorkspaceAutoOption())
				infoRow(m.DiscProject(), func() {
					ui.Row().Key("disc-info-ws").Style(style.Gap(4), style.Align(style.Center), style.Shrink(1), style.MinWidth(0)).Children(func() {
						styledIcon(iconBranch, fsSmall, p.faint)
						smallText(label, style.Palette.Text, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					})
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
				expandableTags("writePaths", m.BotsWritePathsLabel(), role.WritePaths, true, true)
			}
			if hasHosts {
				expandableTags("hosts", m.BotsReadOnlyHostsLabel(), role.ReadOnlyHosts, true, false)
			}
			if hasScripts {
				expandableTags("scripts", m.BotsTrustedScriptsLabel(), role.TrustedScripts, true, true)
			}
			if hasMCP {
				expandableTags("mcpServers", m.BotsAllowedMCPServersLabel(), role.AllowedMCPServers, true, false)
			}
			if hasPlugins {
				expandableTags("plugins", m.BotsAllowedPluginsLabel(), role.AllowedPlugins, true, false)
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
			if !archived {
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
				a.discMarkdownView(d, discMessage{}, fsSmall, 0, nil).page(d.summaryMD)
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
					if km.AuthorName != "" {
						who = km.AuthorName
					}
					ui.Text(who).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)))
					mutedText(firstLineText(km.Body), style.MaxLines(2), style.LineHeight(1.35))
				})
				if !archived {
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

// discExecOrderKey 返回排队执行的调度排序键，与常驻进程 dispatchMember 保持一致（QueueOrder 优先，回退 CreatedAt 毫秒）。
func discExecOrderKey(x discExec) int64 {
	if x.QueueOrder > 0 {
		return x.QueueOrder
	}
	return x.CreatedAt.UnixMilli()
}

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
	cmpExec := func(a, b discExec) int {
		if c := cmp.Compare(discExecOrderKey(a), discExecOrderKey(b)); c != 0 {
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

// discBotPendingHint 当 1:1 机器人直聊在忙时修改了环境配置，在底部配置栏末尾展示极简「下轮生效」标记，
// 悬停提示再展开「本轮生效中」与「下轮待生效」完整对比，避免在输入框顶部铺整条黄色横幅。
func (a *app) discBotPendingHint(d *discDetail, mem *discMember) {
	if mem == nil {
		return
	}
	pending := mem.ApplyPending || (mem.TaskID != "" && mem.WorkerConfig != 0 && mem.WorkerConfig != mem.ConfigVersion)
	if !pending {
		delete(a.disc.pendingWorker, d.key)
		return
	}
	_, p := curPalette()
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
	tip := m.DiscConfigPendingBanner(strings.Join(nextParts, " · "), strings.Join(activeParts, " · "))
	ui.Row().Key("bot-pending-cfg-"+d.key).Style(
		style.Gap(4), style.MinHeight(compactBox()), style.Padding(0, 4), style.Align(style.Center), style.NoShrink(true),
	).Tooltip(tip).Children(func() {
		styledIcon(iconHexAlert, fsSmall, p.honey)
		smallText(m.DiscConfigPendingShort(), p.honey, style.SingleLine(true))
	})
}

func discPermShortLabel(m locales.Messages, perm string) string {
	return discPolicyShortLabel(m, perm, "")
}

func discPolicyShortLabel(m locales.Messages, perm, sandbox string) string {
	switch perm {
	case store.BotPermReadOnly:
		return m.BotsPermReadOnly()
	case store.BotPermSkip:
		if strings.EqualFold(strings.TrimSpace(sandbox), agent.SandboxWorkspace) {
			return m.BotsPermWorkspace()
		}
		return m.BotsPermSkip()
	case store.BotPermAsk:
		return m.BotsPermAsk()
	default:
		return ""
	}
}

type discLarkPolicyClamp struct {
	perm       string
	sandbox    string
	maxPerm    string // 非空时表示飞书渠道施加的权限上限
	minSandbox string // 非空时表示飞书渠道施加的沙箱下限
	larkLabel  string
}

// resolveDiscLarkPolicy 统一执行飞书权限策略裁剪（taskAgent 上限、群聊/用户模式 EffectiveForChat、
// 外部 p2p allowlist 上限），确保右侧检查器与输入卡无底色环境栏展示及可选上限完全一致。
func (a *app) resolveDiscLarkPolicy(d *discDetail, botID, perm, sandbox string) discLarkPolicyClamp {
	res := discLarkPolicyClamp{perm: perm, sandbox: sandbox}
	if d == nil || !d.info.Lark {
		return res
	}
	botRefID := d.info.LarkBotID
	if botRefID == "" {
		if s := a.discussion(d.key); s != nil {
			botRefID = s.LarkBotID
		}
	}
	for _, lb := range a.lark.bots {
		if lb.ID != botRefID {
			continue
		}
		res.larkLabel = cmp.Or(lb.Name, lb.Profile)
		if d.info.LarkChatType == "task" {
			// 任务会话在运行期受 taskAgent.maxPermission 硬收敛，检查器与环境栏同步展示生效上限。
			if capPerm := lb.EffectiveTaskMaxPermission(true); capPerm == lark.PermReadOnly {
				res.perm = store.BotPermReadOnly
				res.maxPerm = store.BotPermReadOnly
				res.minSandbox = agent.SandboxReadOnly
			} else if capPerm == lark.PermAsk {
				res.maxPerm = store.BotPermAsk
				if res.perm != store.BotPermReadOnly {
					res.perm = store.BotPermAsk
				}
			}
		} else if d.info.LarkChatID != "" && (lb.IsUserMode() || d.info.LarkChatType == "group") {
			eff, _ := lb.EffectiveForChat(d.info.LarkChatID)
			res.maxPerm = eff.EffectiveMaxPerm
			res.minSandbox = eff.EffectiveMinSandbox
			pol := agent.EffectivePolicy(cmp.Or(res.perm, eff.PermissionMode), res.sandbox, eff.EffectiveMaxPerm, eff.EffectiveMinSandbox, "")
			if pol.Permission != "" {
				res.perm = pol.Permission
			}
			if pol.Sandbox != "" {
				res.sandbox = pol.Sandbox
			}
		} else if !lb.IsUserMode() && d.info.LarkChatType == "p2p" && lb.ExternalDM != nil &&
			lb.ExternalDM.Policy == lark.ExternalDMAllowlist && botID != "" && botID == lb.ExternalDM.TargetBotID {
			extMax := cmp.Or(lb.ExternalDM.MaxPermission, lark.PermReadOnly)
			res.maxPerm = extMax
			res.minSandbox = lb.ExternalDM.MinSandbox
			pol := agent.EffectivePolicy(res.perm, res.sandbox, extMax, lb.ExternalDM.MinSandbox, "")
			if pol.Permission != "" {
				res.perm = pol.Permission
			}
			if pol.Sandbox != "" {
				res.sandbox = pol.Sandbox
			}
		}
		break
	}
	return res
}

// discPolicyPresetBlocked 报告某项权限/沙箱预设是否因超出飞书渠道上限而被裁剪禁用。
func discPolicyPresetBlocked(perm, sandbox, maxPerm, minSandbox string) bool {
	if maxPerm == "" && minSandbox == "" {
		return false
	}
	pol := agent.EffectivePolicy(perm, sandbox, maxPerm, minSandbox, "")
	if pol.Permission != "" && pol.Permission != perm {
		return true
	}
	if minSandbox != "" && pol.Sandbox != "" && !strings.EqualFold(pol.Sandbox, sandbox) {
		return true
	}
	return false
}

// discBotEnvBar 在 1:1 机器人直聊输入框底部提供无底色、本会话专属的项目/分支、权限、模型与思考深度选择器。
// 所有修改仅走 bot.chat.config 作用于当前会话，不改全局默认或其他并行会话；飞书会话完整套用飞书权限策略裁剪。
func (a *app) discBotEnvBar(d *discDetail, mem *discMember, role *store.Bot) {
	if mem == nil || d.info.BotID == "" || !d.writable() {
		return
	}
	_, p := curPalette()
	m := L()
	agName := agent.NormalizeName(mem.Agent)
	if agentCanConfigureModel(agName) {
		a.ensureAgentModels(agName, false)
	}
	if a.loaded && d.info.Lark {
		a.ensureLarkLoaded()
	}
	chipStyle := func(key, tip string) ui.Element {
		el := ui.Row().Key(key).Style(
			style.Gap(4), style.Height(compactBox()), style.Padding(0, 6), style.Radius(rRow), style.Align(style.Center),
			style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition, style.Shrink(1), style.MinWidth(0),
		).Role(ui.RoleButton).Tooltip(tip)
		pressable(el)
		return el
	}

	// 1. 项目/分支
	if len(a.workspaces) > 0 {
		wsLabel := cmp.Or(a.workspaceRecordLabel(m, mem.WorkspaceID, mem.WorkspaceLabel), a.botChatWorkspaceDisplay(m, d.info), m.BotsWorkspaceAutoOption())
		btn := chipStyle("env-ws-"+d.key, m.DiscConfigSessionScope())
		btn.Children(func() {
			styledIcon(iconBranch, fsSmall, p.faint)
			smallText(wsLabel, style.Palette.TextMuted, style.Font(monoFont), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
			styledIcon(iconDown, fsSmall, p.faint)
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

	// 2. 权限档位（4 档预设：只读 / 需审批 / 工作区自动 / 完全自动；飞书会话按策略上限裁剪并禁用越权档）
	effPerm := mem.Permission
	effSandbox := mem.Sandbox
	if effPerm == "" && role != nil {
		effPerm = role.Permission
	}
	if effSandbox == "" && role != nil {
		effSandbox = role.Sandbox
	}
	clamped := a.resolveDiscLarkPolicy(d, d.effectiveBotID(), effPerm, effSandbox)
	effPerm, effSandbox = clamped.perm, clamped.sandbox
	permLabel := cmp.Or(discPolicyShortLabel(m, effPerm, effSandbox), m.BotsPermAsk())
	permBtn := chipStyle("env-perm-"+d.key, m.DiscConfigSessionScope())
	permBtn.Children(func() {
		smallText(permLabel, style.Palette.TextMuted, style.SingleLine(true))
		styledIcon(iconDown, fsSmall, p.faint)
	})
	curPreset := rolePolicyPresetIndex(effPerm, effSandbox)
	menuButton(permBtn, func(pm *popMenu) {
		for _, opt := range []struct {
			idx           int
			perm, sandbox string
			label         string
		}{
			{0, store.BotPermReadOnly, agent.SandboxReadOnly, m.BotsPermReadOnly()},
			{1, store.BotPermAsk, agent.SandboxHost, m.BotsPermAsk()},
			{2, store.BotPermSkip, agent.SandboxWorkspace, m.BotsPermWorkspace()},
			{3, store.BotPermSkip, agent.SandboxHost, m.BotsPermSkip()},
		} {
			o := opt
			blocked := discPolicyPresetBlocked(o.perm, o.sandbox, clamped.maxPerm, clamped.minSandbox)
			if pm.Item(o.label).Checked(curPreset == o.idx).Disabled(blocked).Chosen() {
				a.updateBotChatConfig(d.key, map[string]any{"permission": o.perm, "sandbox": o.sandbox})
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
			smallText(modelLabel, style.Palette.TextMuted, style.Font(monoFont), style.MaxLines(1), style.Shrink(1), style.MinWidth(0))
			styledIcon(iconDown, fsSmall, p.faint)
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
				smallText(effLabel, style.Palette.TextMuted, style.Font(monoFont), style.SingleLine(true))
				styledIcon(iconDown, fsSmall, p.faint)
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

func (a *app) populateDiscMessageMenu(pm *popMenu, target ui.Element, d *discDetail, msg discMessage, archived bool) {
	if d != nil {
		if cur := d.msg(msg.ID); cur != nil {
			msg = *cur
		}
	}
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
		if msg.Kind == "reply" && saveBotID != "" && strings.TrimSpace(msg.Body) != "" {
			if pm.Item(m.DiscMemorySaveToBot()).Chosen() {
				a.appendDiscBotMemory(saveBotID, firstLineText(msg.Body))
				a.setDiscInspectorTab(d.key, "memory")
			}
		}
	}
	if pm.Item(m.CommonCopy()).Chosen() {
		// 右键正文/续块时 target 为对应的 Selectable 容器，优先复制当前选区；
		// 顶栏「...」菜单传入的是首行外层 row（不含跨行续块选区作用域），无选区时统一回退复制整条完整正文。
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
		if strings.TrimSpace(text) == "" && msg.Card != nil {
			text = cmp.Or(strings.TrimSpace(msg.Card.Fallback), strings.TrimSpace(msg.Card.Body), strings.TrimSpace(msg.Card.Title))
		}
		writeTextClipboard(text)
	}
	if pm.Item(m.DiscCopyID()).Chosen() {
		writeTextClipboard(msg.ID)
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

// discCachedCardTable 按外部卡片实例指针缓存 cardTableToMDBlock 转换结果（连带 mdTableSize 测宽缓存）。
type discCachedCardTable struct {
	card   *store.ExternalCard
	blocks []mdBlock
}

func (d *discDetail) cachedCardTables(msgID string, card *store.ExternalCard) []mdBlock {
	if card == nil || len(card.Tables) == 0 {
		return nil
	}
	if d == nil || msgID == "" {
		out := make([]mdBlock, len(card.Tables))
		for i, tbl := range card.Tables {
			out[i] = cardTableToMDBlock(tbl)
		}
		return out
	}
	if d.cardTables != nil {
		if c, ok := d.cardTables[msgID]; ok && c.card == card && len(c.blocks) == len(card.Tables) {
			return c.blocks
		}
	}
	out := make([]mdBlock, len(card.Tables))
	for i, tbl := range card.Tables {
		out[i] = cardTableToMDBlock(tbl)
	}
	if d.cardTables == nil {
		d.cardTables = map[string]discCachedCardTable{}
	}
	d.cardTables[msgID] = discCachedCardTable{card: card, blocks: out}
	return out
}

// cardTableToMDBlock 将飞书卡片 2.0 结构化表格转换为标准 mdTable 块，
// 支持无表头兜底、单元格内联 Markdown 解析与数值列右对齐，复用 mdView.table 横滑与 openMDTablePreview 近全屏放大。
func cardTableToMDBlock(tbl store.CardTable) mdBlock {
	cols := len(tbl.Columns)
	for _, r := range tbl.Rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	if cols == 0 {
		return mdBlock{kind: mdTable, size: &mdTableSize{}}
	}
	parseRow := func(rawRow []string) [][]mdInline {
		out := make([][]mdInline, cols)
		for ci := range cols {
			if ci < len(rawRow) {
				out[ci] = parseCardTableCellInlines(rawRow[ci])
			}
		}
		return out
	}

	var rows [][][]mdInline
	var alignSample [][]string
	if len(tbl.Columns) > 0 {
		rows = make([][][]mdInline, 0, 1+len(tbl.Rows))
		rows = append(rows, parseRow(tbl.Columns))
		for _, r := range tbl.Rows {
			rows = append(rows, parseRow(r))
		}
		alignSample = tbl.Rows
	} else if len(tbl.Rows) > 0 {
		// 无表头兜底：保留首行作为表头槽位，避免丢失数据或伪造占位列名。
		rows = make([][][]mdInline, 0, len(tbl.Rows))
		for _, r := range tbl.Rows {
			rows = append(rows, parseRow(r))
		}
		if len(tbl.Rows) > 1 {
			alignSample = tbl.Rows[1:]
		} else {
			alignSample = tbl.Rows
		}
	}

	align := make([]style.Alignment, cols)
	for ci := range cols {
		align[ci] = style.Start
		seen, allNum := 0, true
		for _, r := range alignSample {
			if ci >= len(r) {
				continue
			}
			cell := strings.TrimSpace(r[ci])
			if cell == "" || cell == "-" || cell == "—" {
				continue
			}
			seen++
			if !cardTableCellIsNumeric(cell) {
				allNum = false
				break
			}
		}
		if seen > 0 && allNum {
			align[ci] = style.End
		}
	}
	return mdBlock{
		kind:  mdTable,
		rows:  rows,
		align: align,
		size:  &mdTableSize{},
	}
}

func parseCardTableCellInlines(raw string) []mdInline {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if s == "" {
		return nil
	}
	blocks := parseMarkdown(s)
	if len(blocks) == 0 {
		return []mdInline{{text: s}}
	}
	var out []mdInline
	var collect func(bs []mdBlock)
	collect = func(bs []mdBlock) {
		for _, b := range bs {
			if len(out) > 0 {
				out = append(out, mdInline{text: "\n"})
			}
			switch b.kind {
			case mdPara, mdHeading:
				out = append(out, b.inlines...)
			case mdCode:
				if code := strings.TrimSpace(b.code); code != "" {
					out = append(out, mdInline{text: code, style: mdMono})
				}
			case mdQuote:
				collect(b.blocks)
			case mdList:
				for idx, it := range b.items {
					if idx > 0 {
						out = append(out, mdInline{text: "\n"})
					}
					collect(it.blocks)
				}
			default:
				if len(b.inlines) > 0 {
					out = append(out, b.inlines...)
				} else if len(b.blocks) > 0 {
					collect(b.blocks)
				}
			}
		}
	}
	collect(blocks)
	if len(out) == 0 {
		return []mdInline{{text: s}}
	}
	return out
}

func cardTableCellIsNumeric(s string) bool {
	// 剥离简单行内 Markdown 记号后再判数值，确保 `41.6%` / **3,012 ms** 等指标列正常右对齐。
	s = strings.TrimSpace(strings.Trim(s, "`*_~"))
	if s == "" {
		return false
	}
	// 剥离常见延迟、容量或倍率后缀
	for _, suf := range []string{"ms", "us", "µs", "ns", "GB", "MB", "KB", "TB", "B", "s", "%", "x", "×"} {
		if strings.HasSuffix(s, suf) {
			s = strings.TrimSpace(strings.TrimSuffix(s, suf))
			break
		}
	}
	if s == "" {
		return false
	}
	hasDigit := false
	for _, r := range s {
		switch {
		case unicode.IsDigit(r):
			hasDigit = true
		case r == '.' || r == ',' || r == '+' || r == '-' || r == ' ' || r == '/' || r == '<' || r == '>' || r == '~' || r == '≈':
		default:
			return false
		}
	}
	return hasDigit
}

func (a *app) discExternalCard(d *discDetail, msg discMessage, card *store.ExternalCard) {
	if card == nil {
		return
	}
	t, p := curPalette()
	m := L()
	b := &a.disc
	archived := !d.writable()
	showFallback := b.extCardFallback[msg.ID]
	tone := discExternalCardTone(t, p, card.HeaderColor)
	cardAvailW := max(a.transcriptWidth()-32, 0)
	cardMV := a.discMarkdownView(d, msg, fsSmall, cardAvailW, nil)

	cardBox := discExtCardSurface(ui.Column().Key("extcard-"+msg.ID), t, p).Style(style.Width(style.Fill), style.MinWidth(0))
	cardSize := cardBox.Size()

	cardBox.Children(func() {
		// 柔和语义淡渐变顶带：去掉重色闷块、黑底挖孔标签与重复来源/时间行
		hdr := paintExtCardHeaderBand(ui.Column().Style(
			style.Width(style.Fill),
			style.Gap(6),
			style.Padding(12, 16),
			style.BorderWidth(0, 0, hairline, 0),
			style.BorderColor(p.line),
		), tone.hdrTop)
		hdr.Children(func() {
			distinctSource := strings.TrimSpace(card.Source)
			if distinctSource != "" && strings.EqualFold(distinctSource, strings.TrimSpace(msg.AuthorName)) {
				distinctSource = ""
			}
			showTopRow := distinctSource != "" || len(card.HeaderTags) > 0
			if showTopRow {
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					ui.Box().Style(
						style.Width(discCardDotSize()),
						style.Height(discCardDotSize()),
						style.Radius(full(discCardDotSize())),
						style.Background(tone.dot),
						style.NoShrink(true),
					)
					if distinctSource != "" {
						smallText(distinctSource, style.Palette.TextMuted, style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					}
					for i, tg := range card.HeaderTags {
						ui.Row().Key(fmt.Sprint("exttag-", msg.ID, "-", i)).Style(
							style.Padding(2, 6),
							style.Radius(rSmall),
							style.Background(tone.tagBg),
							style.BorderWidth(hairline),
							style.BorderColor(tone.tagBorder),
							style.Align(style.Center),
							style.NoShrink(true),
						).Children(func() {
							smallText(tg, tone.fg, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
						})
					}
				})
			}
			if card.Title != "" {
				if !showTopRow {
					ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						ui.Box().Style(
							style.Width(discCardDotSize()),
							style.Height(discCardDotSize()),
							style.Radius(full(discCardDotSize())),
							style.Background(tone.dot),
							style.NoShrink(true),
						)
						titleEl := bodyText(card.Title, style.FontWeight(style.Weight(fwBold)), style.TextColor(style.Palette.Text), style.LineHeight(1.45), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Selectable()
						a.discMessageContextMenu(titleEl, d, msg, archived)
					})
				} else {
					titleEl := bodyText(card.Title, style.FontWeight(style.Weight(fwBold)), style.TextColor(style.Palette.Text), style.LineHeight(1.45)).Selectable()
					a.discMessageContextMenu(titleEl, d, msg, archived)
				}
			}
			if card.Subtitle != "" {
				subEl := mutedText(card.Subtitle, style.LineHeight(1.45)).Selectable()
				a.discMessageContextMenu(subEl, d, msg, archived)
			}
		})

		ui.Column().Style(style.Width(style.Fill), style.Gap(12), style.Padding(12, 16), style.MinWidth(0)).Children(func() {
			if blocks := d.cachedMarkdown(msg.ID, card.Body); len(blocks) > 0 {
				bodyEl := ui.Column().Key("extcard-body-"+msg.ID).Style(style.Width(style.Fill), style.MinWidth(0)).Selectable()
				bodyEl.Children(func() {
					cardMV.page(blocks)
				})
				a.discMessageContextMenu(bodyEl, d, msg, archived)
			}
			if len(card.Persons) > 0 {
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					for i, person := range card.Persons {
						discTag("@"+person, p.wash, style.Palette.TextMuted, style.NoShrink(true)).Key(fmt.Sprint("extp-", msg.ID, "-", i))
					}
				})
			}
			if len(card.Fields) > 0 {
				renderField := func(i int, f store.CardField, twoCol bool) {
					r := ui.Row().Key(fmt.Sprint("extf-", msg.ID, "-", i)).Style(style.Gap(8), style.Align(style.Start), style.MinWidth(0))
					if twoCol {
						r.Style(style.Grow(1), style.Basis(0))
					} else {
						r.Style(style.Width(style.Fill))
					}
					r.Children(func() {
						if f.Label != "" {
							mutedText(f.Label, style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
						}
						smallText(f.Value, style.Palette.Text, style.LineHeight(1.4), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Selectable()
					})
				}
				ui.Column().Style(style.Width(style.Fill), style.Padding(8, 12), style.Radius(rRow), style.Background(p.wash), style.MinWidth(0)).Children(func() {
					ui.DynamicOn(func() bool {
						w := cardSize.Get().Width
						return w > 0 && w < discCardNarrowBreak()
					}, func(narrow bool) {
						if narrow || len(card.Fields) == 1 {
							ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.MinWidth(0)).Children(func() {
								for i, f := range card.Fields {
									renderField(i, f, false)
								}
							})
							return
						}
						ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.MinWidth(0)).Children(func() {
							for i := 0; i < len(card.Fields); i += 2 {
								ui.Row().Style(style.Width(style.Fill), style.Gap(16), style.Align(style.Start), style.MinWidth(0)).Children(func() {
									renderField(i, card.Fields[i], true)
									if i+1 < len(card.Fields) {
										renderField(i+1, card.Fields[i+1], true)
									} else {
										ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
									}
								})
							}
						})
					})
				})
			}
			// Card 2.0 宽表格：经 cardTableToMDBlock 复用 mdView.table 横滑与 openMDTablePreview 近全屏放大
			for ti, blk := range d.cachedCardTables(msg.ID, card) {
				if len(blk.rows) == 0 {
					continue
				}
				ui.Column().Key(fmt.Sprint("exttbl-", msg.ID, "-", ti)).Style(style.Width(style.Fill), style.MinWidth(0)).Selectable().Children(func() {
					cardMV.table(blk)
				})
			}
			// Card 2.0 可折叠面板（默认收起）
			for pi, panel := range card.Panels {
				pKey := fmt.Sprint(msg.ID, ":", pi)
				open := b.cardPanelOpen[pKey]
				pTitle := cmp.Or(panel.Title, m.DiscExtCardPanelDefault())
				ui.Column().Key("extpnl-"+pKey).Style(
					style.Width(style.Fill), style.Radius(rRow), style.BorderWidth(hairline), style.BorderColor(p.line), style.Overflow(style.Clip),
				).Children(func() {
					head := ui.Row().Style(
						style.Gap(6), style.Padding(8, 12), style.Background(p.wash),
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
						ui.Box().Style(style.Padding(8, 12), style.Background(p.code), style.BorderWidth(hairline, 0, 0, 0), style.BorderColor(p.line)).Children(func() {
							smallText(panel.Body, style.Palette.TextMuted, style.Font(monoFont), style.LineHeight(1.45)).Selectable()
						})
					}
				})
			}
			// 仅展示安全校验通过的 http/https 外链与原消息链接；统一单色线性图标与 26px 胶囊，只读回调加虚线框。
			var safeLinks []store.CardLink
			for _, lk := range card.Links {
				if u := safeExternalCardURL(lk.URL); u != "" {
					safeLinks = append(safeLinks, store.CardLink{Label: lk.Label, URL: u})
				}
			}
			safeMsgURL := safeExternalCardURL(card.MessageURL)
			if len(safeLinks) > 0 || safeMsgURL != "" || len(card.DisabledActions) > 0 {
				chipH := discCardChipHeight()
				ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
					for i, lk := range safeLinks {
						urlStr := lk.URL
						chip := ui.Row().Key(fmt.Sprint("extlk-", msg.ID, "-", i)).Style(
							style.Height(chipH), style.Gap(6), style.Padding(0, 8), style.Radius(rRow), style.Align(style.Center),
							style.Background(p.wash), style.BorderWidth(hairline), style.BorderColor(p.line),
							style.Hover(style.Background(p.fill)), hoverColorTransition,
						).Role(ui.RoleButton).Tooltip(urlStr)
						pressable(chip)
						chip.Children(func() {
							styledIcon(iconOpen, fsSmall, style.Palette.TextMuted)
							smallText(cmp.Or(lk.Label, urlStr), style.Palette.Text, style.MaxLines(1))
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
							style.Height(chipH), style.Gap(6), style.Padding(0, 8), style.Radius(rRow), style.Align(style.Center),
							style.Background(p.fill), style.BorderWidth(hairline), style.BorderColor(p.line),
							style.Hover(style.Background(p.fillHi)), hoverColorTransition,
						).Role(ui.RoleButton).Tooltip(msgURL)
						pressable(orig)
						orig.Children(func() {
							styledIcon(iconOpen, fsSmall, p.sky)
							smallText(m.DiscExtCardOpenOriginal(), style.Palette.Text, style.NoShrink(true))
						})
						orig.OnClick(func() {
							if safe := safeExternalCardURL(msgURL); safe != "" {
								_ = mygo.Shell.OpenExternal(safe)
							}
						})
					}
					for i, act := range card.DisabledActions {
						dis := paintDashedChipBorder(ui.Row().Key(fmt.Sprint("extdis-", msg.ID, "-", i)).Style(
							style.Height(chipH), style.Gap(6), style.Padding(0, 8), style.Radius(rRow), style.Align(style.Center),
							style.Background(style.Transparent),
						), t, p)
						dis.Children(func() {
							styledIcon(iconLock, fsSmall, p.faint)
							smallText(m.DiscExtCardDisabledHint(act), p.faint, style.SingleLine(true))
						})
					}
				})
			}
			if note := discExternalCardDegradeNote(card.DegradeNote); note != "" {
				warnTone := discExternalCardTone(t, p, "orange")
				ui.Row().Style(
					style.Width(style.Fill), style.Gap(6), style.Padding(8, 12), style.Radius(rRow),
					style.Background(warnTone.hdrTop), style.BorderWidth(hairline), style.BorderColor(warnTone.tagBorder),
					style.Align(style.Start),
				).Children(func() {
					styledIcon(iconInfo, fsSmall, warnTone.fg, style.Margin(2, 0, 0, 0))
					smallText(note, warnTone.fg, style.LineHeight(1.45), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				})
			}
			if card.TemplateID != "" || card.CardID != "" {
				var refs []string
				if card.TemplateID != "" {
					refs = append(refs, m.DiscExtCardTemplateRef(card.TemplateID))
				}
				if card.CardID != "" {
					refs = append(refs, m.DiscExtCardEntityRef(card.CardID))
				}
				smallText(strings.Join(refs, " · "), p.faint, style.Font(monoFont))
			}
			if showFallback && strings.TrimSpace(card.Fallback) != "" {
				ui.Box().Style(style.Width(style.Fill), style.Padding(8, 12), style.Radius(rRow), style.Background(p.code)).Children(func() {
					ui.Text(card.Fallback).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.45)).Selectable()
				})
			}
			ui.Row().Style(
				style.Width(style.Fill), style.Gap(8), style.Padding(8, 0, 0, 0),
				style.BorderWidth(hairline, 0, 0, 0), style.BorderColor(p.line),
				style.Align(style.Center),
			).Children(func() {
				if d.writable() {
					qbtn := ui.Row().Key("extq-"+msg.ID).Style(
						style.Gap(6), style.Padding(4, 8), style.Radius(rRow), style.Background(style.Transparent),
						style.Hover(style.Background(p.wash)), hoverColorTransition, style.Align(style.Center),
					).Role(ui.RoleButton).Label(m.DiscExtCardQuoteInspect())
					pressable(qbtn)
					qbtn.Children(func() {
						styledIcon(iconReply, fsSmall, style.Palette.TextMuted)
						smallText(m.DiscExtCardQuoteInspect(), style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
					})
					qbtn.OnClick(func() { a.quoteDiscMessage(d, msg) })
				}
				ui.Spacer()
				smallText(m.DiscExtCardBadge(), p.faint, style.SingleLine(true), style.NoShrink(true))
				if strings.TrimSpace(card.Fallback) != "" {
					lbl := m.DiscExtCardShowFallback()
					if showFallback {
						lbl = m.DiscExtCardHideFallback()
					}
					btn := ui.Row().Key("extfb-"+msg.ID).Style(
						style.Padding(4, 8), style.Radius(rRow), style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition,
					).Role(ui.RoleButton).Label(lbl)
					pressable(btn)
					btn.Children(func() {
						smallText(lbl, style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
					})
					btn.OnClick(func() {
						if b.extCardFallback == nil {
							b.extCardFallback = map[string]bool{}
						}
						b.extCardFallback[msg.ID] = !showFallback
						a.markDirty()
					})
				}
			})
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
