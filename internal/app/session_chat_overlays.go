package app

import (
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

const (
	chatTimelineMaxDots   = 24
	chatTimelineMinTurns  = 2
	chatFlashHighlightDur = 1800 * time.Millisecond
)

// paneCardModeToggle 在分栏标签栏右侧渲染「对话 | 终端」中性滑块切换，取代覆盖正文顶部的悬浮状态胶囊。
// 独立订阅 cardModeSig、主题与语言，切视图时不触发布局整树重建。
func (a *app) paneCardModeToggle(termID string, compact bool) {
	c := ui.Current()
	type toggleKey struct {
		inChat  bool
		compact bool
		theme   *ui.Theme
		locale  string
	}
	ui.DynamicOn(func() toggleKey {
		a.sigs.cardModeSig().Get()
		return toggleKey{
			inChat:  a.isCardMode(termID),
			compact: compact,
			theme:   currentTheme(c),
			locale:  c.Locale(),
		}
	}, func(k toggleKey) {
		m := L()
		chatTip := a.withKey(m.CardFlipToCards(), "toggleCardView")
		termTip := a.withKey(m.CardFlipToTerminal(), "toggleCardView")
		chatViewTogglePill(
			"pane-view-seg:"+termID,
			k.inChat,
			k.compact,
			m.CardViewTabChat(),
			m.CardViewTabTerminal(),
			m.ChatViewToggleLabel(),
			chatTip,
			termTip,
			func(wantChat bool) {
				if wantChat == k.inChat {
					return
				}
				if col := a.colOf(termID); col >= 0 && len(a.cols) >= 2 && col != a.pane {
					if curW := a.workspace(a.selected); curW != nil {
						a.focusColumn(curW, col, false)
					}
				}
				a.setCardMode(termID, wantChat)
			},
		)
	})
}

// --- WorkingBar 运行态玻璃胶囊（紧贴 Composer 正上方，统一承载活动短句、实时跳表与轻量停止钮）

func (a *app) chatWorkingBar(c *ui.Context, termID string, cv *sessionCardView) {
	type workKey struct {
		show       bool
		active     bool
		timerArmed bool
		status     string
		stopping   bool
		canWrite   bool
		theme      *ui.Theme
		locale     string
	}
	ui.DynamicOn(func() workKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		cv.compSig.Get()
		_, t := a.findTerminal(termID)
		k := workKey{
			timerArmed: cv.workTickStop != nil && !cv.workStarted.IsZero(),
			stopping:   cv.comp.stopping,
			canWrite:   a.request().canWrite(),
			theme:      currentTheme(c),
			locale:     c.Locale(),
		}
		if t == nil || !t.Running {
			return k
		}
		st := a.cardDisplayStatus(*t)
		switch st {
		case agent.StatusWorking, statusTasks, statusBackground:
			k.active = true
			k.status = st
			k.show = !cv.chatHasPendingPermissions()
		case agent.StatusWaiting:
			// 审批或等待交互暂停期间保留已计秒表起点，避免批准后从 0:00 重跑。
			k.active = true
		}
		return k
	}, func(k workKey) {
		if !k.show {
			if k.active {
				cv.pauseWorkTicker()
			} else {
				cv.stopWorkTimer()
			}
			return
		}
		var turnStart int64
		if cv.chatModel != nil {
			turnStart = cv.chatModel.ActiveTurnStart
		}
		cv.ensureWorkTimer(c, turnStart)
		_, p := curPalette()
		m := L()
		h := sz(36)

		a.transcriptColumn(func() {
			bar := ui.Row().Key("chat-working-bar").Style(
				style.Width(style.Fill),
				style.MinHeight(h),
				style.Padding(4, 6, 4, 12),
				style.Gap(8),
				style.Radius(full(h)),
				style.Background(p.raised),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Align(style.Center),
			)
			elevCard(bar)
			bar.Children(func() {
				a.statusIcon(termID, k.status, smallIcon())

				// 活动文本独立订阅 chatLiveSig 与 cardViewSig，≤4Hz 局部刷新不重建胶囊外框与按钮。
				ui.Box().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					ui.DynamicOn(func() string {
						a.sigs.chatLiveSig().Get()
						a.sigs.cardViewSig().Get()
						if k.stopping {
							return m.ChatStopping()
						}
						if cv.usingChatStore() {
							if line := oneLine(cv.store.Live().StatusLine); line != "" {
								return line
							}
							if cv.chatModel != nil && cv.chatModel.LastGroup != "" {
								if g := cv.chatModel.Groups[cv.chatModel.LastGroup]; g != nil && g.RunningLabel != "" {
									return g.RunningLabel
								}
							}
						}
						switch k.status {
						case statusTasks:
							return m.CardStatusWaitingTasks()
						case statusBackground:
							return m.CardStatusBackground()
						default:
							return m.CardStatusWorking()
						}
					}, func(activity string) {
						smallText(activity, noticeTextColor(), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Tooltip(activity)
					})
				})

				// 实时滚动秒表（仅订阅 workTickSig，1Hz 更新单个文本节点）
				ui.DynamicOn(func() int64 {
					return cv.workTickSig.Get()
				}, func(_ int64) {
					if cv.workStarted.IsZero() {
						return
					}
					smallText(formatChatStopwatch(time.Since(cv.workStarted)), p.faint, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
				})

				if k.status == agent.StatusWorking {
					stopLabel := m.ChatComposerStop()
					if k.stopping {
						stopLabel = m.ChatStopping()
					}
					btn := chatGhostStopButton(stopLabel, !k.canWrite || k.stopping).Key("chat-stop-btn")
					btn.OnClick(func() {
						if k.canWrite && !k.stopping {
							a.stopChatGeneration(termID, cv)
						}
					})
				}
			})
		})
	})
}

func (cv *sessionCardView) ensureWorkTimer(c *ui.Context, turnStartNano int64) {
	if cv == nil {
		return
	}
	if cv.workStarted.IsZero() {
		if turnStartNano > 0 {
			ts := time.Unix(0, turnStartNano)
			if d := time.Since(ts); d >= 0 && d < 12*time.Hour {
				cv.workStarted = ts
			}
		}
		if cv.workStarted.IsZero() {
			cv.workStarted = time.Now()
		}
	}
	if cv.workTickStop != nil || c == nil {
		return
	}
	var arm func()
	arm = func() {
		cv.workTickStop = c.After(time.Second, func() {
			cv.workTickStop = nil
			if cv.mounted <= 0 || cv.workStarted.IsZero() {
				return
			}
			if cv.workTickSig != nil {
				cv.workTickSig.Update(func(n int64) int64 { return n + 1 })
			}
			arm()
		})
	}
	arm()
}

// pauseWorkTicker 仅停止 1Hz 定时器而保留本轮起始时间，用于切标签或审批卡临时遮挡后无跳变接续。
func (cv *sessionCardView) pauseWorkTicker() {
	if cv == nil {
		return
	}
	if cv.workTickStop != nil {
		cv.workTickStop()
		cv.workTickStop = nil
	}
}

func (cv *sessionCardView) stopWorkTimer() {
	if cv == nil {
		return
	}
	cv.pauseWorkTicker()
	cv.workStarted = time.Time{}
}

// --- 全局可折叠 Todo 条（默认收起为单行进度胶囊，全部完成后自动折起，支持按签名隐藏）

func chatTodosFingerprint(todos []history.TodoItem) uint64 {
	if len(todos) == 0 {
		return 0
	}
	h := fnv.New64a()
	var buf [8]byte
	for _, it := range todos {
		binary.LittleEndian.PutUint64(buf[:], uint64(len(it.Content)))
		_, _ = h.Write(buf[:])
		_, _ = h.Write([]byte(it.Content))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.Status))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.ActiveForm))
	}
	return h.Sum64()
}

func (a *app) chatTodoBar(c *ui.Context, termID string, cv *sessionCardView) {
	type todoKey struct {
		count     int
		sig       uint64
		collapsed bool
		dismissed bool
		working   bool
		theme     *ui.Theme
		locale    string
	}
	ui.DynamicOn(func() todoKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		k := todoKey{
			collapsed: cv.todoCollapsed,
			working:   a.chatTerminalWorking(termID),
			theme:     currentTheme(c),
			locale:    c.Locale(),
		}
		if !cv.usingChatStore() {
			return k
		}
		todos := cv.store.State().Todos
		k.count = len(todos)
		k.sig = chatTodosFingerprint(todos)
		if k.sig == 0 {
			cv.resetTodoState()
			k.collapsed = true
			return k
		}
		done := 0
		for _, it := range todos {
			if it.Status == "completed" {
				done++
			}
		}
		allDone := len(todos) > 0 && done == len(todos)
		if cv.todoDismissedSig != 0 && cv.todoDismissedSig != k.sig {
			cv.todoDismissedSig = 0
		}
		if !cv.todoSeen {
			cv.todoSeen = true
			cv.todoAllDone = allDone
			cv.todoCollapsed = true // 默认收起为单行，避免长任务列表抢占阅读高度
		} else if !cv.todoAllDone && allDone {
			cv.todoAllDone = true
			cv.todoCollapsed = true // 全部完成后自动折起
		} else {
			cv.todoAllDone = allDone
		}
		cv.todoLastSig = k.sig
		k.collapsed = cv.todoCollapsed
		k.dismissed = cv.todoDismissedSig == k.sig
		return k
	}, func(k todoKey) {
		if k.count == 0 || k.dismissed || !cv.usingChatStore() {
			return
		}
		todos := cv.store.State().Todos
		if len(todos) == 0 {
			return
		}
		t, p := curPalette()
		m := L()
		done := 0
		activeText := ""
		activeInProgress := false
		for _, it := range todos {
			if it.Status == "completed" {
				done++
			} else if it.Status == "in_progress" && activeText == "" {
				activeInProgress = true
				activeText = cmp.Or(strings.TrimSpace(it.ActiveForm), strings.TrimSpace(it.Content))
			}
		}
		allDone := done == len(todos)
		summary := activeText
		if summary == "" {
			if allDone {
				summary = m.ChatTodoAllDone()
			} else {
				summary = strings.TrimSpace(todos[0].Content)
			}
		}

		a.transcriptColumn(func() {
			box := ui.Column().Key("chat-todo-bar").Style(
				style.Background(p.raised),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Radius(rCard),
				style.Overflow(style.Clip),
			)
			elevCard(box)
			box.Children(func() {
				ui.Row().Key("chat-todo-head-wrap").Style(style.Padding(4, 6), style.Gap(4), style.Align(style.Center)).Children(func() {
					head := ui.Row().Key("chat-todo-header").Style(
						style.Grow(1),
						style.Shrink(1),
						style.MinWidth(0),
						style.Gap(8),
						style.Align(style.Center),
						style.Padding(4, 6),
						style.Radius(rRow),
						style.Background(style.Transparent),
						style.Hover(style.Background(p.wash)),
						hoverColorTransition,
					).Role(ui.RoleButton).Label(m.ChatTodoProgress(done, len(todos)))
					head.Children(func() {
						switch {
						case allDone:
							styledIcon(iconCheck, fsSmall, p.sage)
						case k.collapsed && k.working && activeInProgress:
							hexSpinner(fsSmall, style.Palette.Accent, summary)
						default:
							styledIcon(iconTasks, fsSmall, p.faint)
						}
						txtCol := style.Palette.Text
						fw := fwMedium
						if allDone {
							txtCol = style.Palette.TextMuted
							fw = fwBody
						}
						smallText(summary, txtCol, style.FontWeight(style.Weight(fw)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						pillBg, pillFg := p.wash, style.Palette.TextMuted
						if allDone {
							pillBg, pillFg = soft(t, p.sage), p.sage
						}
						ui.Row().Style(
							style.Padding(2, 6),
							style.Radius(full(sz(18))),
							style.Background(pillBg),
							style.Align(style.Center),
							style.NoShrink(true),
						).Children(func() {
							smallText(fmt.Sprintf("%d/%d", done, len(todos)), pillFg, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.SingleLine(true))
						})
						a.chevronIcon("chat-todo-chev", !k.collapsed, fsSmall, p.faint)
					})
					head.OnClick(func() {
						cv.todoCollapsed = !cv.todoCollapsed
						a.markCardViewDirty()
					})

					pressable(iconButtonSized(iconClose, m.ChatTodoDismiss(), compactBox(), fsSmall)).Key("chat-todo-dismiss").OnClick(func() {
						cv.todoDismissedSig = k.sig
						cv.todoCollapsed = true
						a.markCardViewDirty()
					})
				})

				if !k.collapsed {
					hline()
					ui.ScrollView().Style(style.MaxHeight(200)).Children(func() {
						ui.Column().Style(style.Gap(2), style.Padding(6, 8)).Children(func() {
							for i, it := range todos {
								rowCol := style.Palette.TextMuted
								weight := style.Weight(fwBody)
								rowBg := style.Transparent
								ic := iconHexOutline
								icCol := p.faint
								switch it.Status {
								case "completed":
									ic, icCol = iconCheck, p.sage
								case "in_progress":
									ic, icCol = iconSparkles, style.Palette.Accent
									rowCol = style.Palette.Text
									weight = style.Weight(fwMedium)
									rowBg = p.wash
								}
								ui.Row().Key("chat-todo-item-"+strconv.Itoa(i)).Style(
									style.Gap(8),
									style.Padding(4, 6),
									style.Radius(rRow),
									style.Background(rowBg),
									style.Align(style.Center),
								).Children(func() {
									if it.Status == "in_progress" && k.working {
										hexSpinner(fsSmall, style.Palette.Accent, it.Content)
									} else {
										styledIcon(ic, fsSmall, icCol)
									}
									smallText(strings.TrimSpace(it.Content), rowCol, style.FontWeight(weight), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Tooltip(it.Content)
								})
							}
						})
					})
				}
			})
		})
	})
}

// --- 权限审批卡片（严格正交区分 allow_round 与 allow_session，外层限高滚动不挤掉输入框）

func chatPermsFingerprint(perms []rpc.SessionChatPerm) uint64 {
	if len(perms) == 0 {
		return 0
	}
	h := fnv.New64a()
	for _, p := range perms {
		_, _ = h.Write([]byte(p.ID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(p.Tool))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(p.Summary))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(p.Workspace))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(p.RuleLabel))
		if p.AllowRoundEligible {
			_, _ = h.Write([]byte{1})
		} else {
			_, _ = h.Write([]byte{0})
		}
	}
	return h.Sum64()
}

func (a *app) chatPermissionCards(c *ui.Context, termID string, cv *sessionCardView) {
	type permKey struct {
		count    int
		sig      uint64
		uiRev    uint64
		canWrite bool
		feedback string
		theme    *ui.Theme
		locale   string
	}
	ui.DynamicOn(func() permKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		k := permKey{
			uiRev:    cv.permUIRev,
			canWrite: a.request().canWrite(),
			feedback: cv.permFeedback,
			theme:    currentTheme(c),
			locale:   c.Locale(),
		}
		if cv.usingChatStore() {
			perms := cv.store.State().Permissions
			k.count = len(perms)
			k.sig = chatPermsFingerprint(perms)
		}
		return k
	}, func(k permKey) {
		if k.count == 0 && k.feedback == "" {
			return
		}
		_, p := curPalette()
		m := L()
		a.transcriptColumn(func() {
			ui.Column().Key("chat-perm-stack").Style(style.Gap(8)).Children(func() {
				// 即使仍有其他权限挂起，也立即展示已由他端处理的回显条。
				if k.feedback != "" {
					ui.Row().Key("chat-perm-feedback").Style(
						style.Padding(6, 12),
						style.Gap(8),
						style.Radius(rCard),
						style.Background(p.raised),
						style.BorderWidth(hairline),
						style.BorderColor(p.line),
						style.Align(style.Center),
					).Children(func() {
						styledIcon(iconCheck, fsSmall, p.sage)
						smallText(k.feedback, style.Palette.TextMuted, style.Grow(1), style.Shrink(1), style.MinWidth(0))
						pressable(iconButtonSized(iconClose, m.CommonClose(), miniBox(), fsSmall)).OnClick(func() {
							cv.permFeedback = ""
							cv.permUIRev++
							a.markCardViewDirty()
						})
					})
				}
				if k.count == 0 || !cv.usingChatStore() {
					return
				}
				ui.ScrollView().Style(style.MaxHeight(220)).Children(func() {
					ui.Column().Style(style.Gap(8)).Children(func() {
						for _, perm := range cv.store.State().Permissions {
							a.renderChatPermissionCard(termID, cv, perm, k.canWrite)
						}
					})
				})
			})
		})
	})
}

func (a *app) renderChatPermissionCard(termID string, cv *sessionCardView, perm rpc.SessionChatPerm, canWrite bool) {
	_, p := curPalette()
	m := L()
	busy := cv.permBusy[perm.ID]
	errMsg := cv.permErr[perm.ID]
	expanded := cv.permExpanded[perm.ID]
	hasFull := perm.FullCommand != "" && perm.FullCommand != perm.Summary
	// 双按钮正交门控（与飞书审批卡 / disctrace 一致）：
	// - 本轮允许：严格依据服务端 AllowRoundEligible，下发 allow_round（仅当前执行轮次生效）
	// - 本会话允许同类：依据服务端派生的 RuleLabel，下发 allow_session
	allowRound := perm.AllowRoundEligible
	allowSession := perm.RuleLabel != ""

	card := ui.Row().Key("chat-perm-"+perm.ID).Style(
		style.Width(style.Fill),
		style.Background(p.raised),
		style.BorderWidth(hairline),
		style.BorderColor(p.honey),
		style.Radius(rCard),
		style.Padding(12),
		style.Gap(8),
		style.Align(style.Stretch),
	)
	elevFloat(card)
	card.Children(func() {
		accentBar(3, p.honey)
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6)).Children(func() {
			ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
				styledIcon(iconHexAlert, smallIcon(), p.honey)
				smallText(m.ChatPermTitle(cmp.Or(perm.Tool, "Tool")), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				if hasFull {
					lbl := m.ChatPermShowCommand()
					if expanded {
						lbl = m.ChatPermHideCommand()
					}
					pressable(compactButton(lbl)).OnClick(func() {
						if cv.permExpanded == nil {
							cv.permExpanded = map[string]bool{}
						}
						cv.permExpanded[perm.ID] = !expanded
						cv.permUIRev++
						a.markCardViewDirty()
					})
				}
			})

			if ws := strings.TrimSpace(perm.Workspace); ws != "" {
				ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
					styledIcon(iconFolder, fsSmall, p.faint)
					smallText(ws, style.Palette.TextMuted, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(ws)
				})
			}

			if summary := strings.TrimSpace(perm.Summary); summary != "" {
				ui.Box().Style(style.Padding(6, 8), style.Radius(rControl), style.Background(p.code)).Children(func() {
					body := summary
					if expanded && hasFull {
						body = perm.FullCommand
					}
					ui.Text(body).Style(
						style.FontSize(fsSmall),
						style.Font(monoFont),
						style.TextColor(style.Palette.Text),
						style.MaxLines(6),
						style.LineHeight(1.45),
					).Selectable()
				})
			}

			if len(perm.BlockedSegments) > 0 {
				smallText(m.ChatPermBlockedWarning(strings.Join(perm.BlockedSegments, ", ")), style.Palette.TextMuted, style.LineHeight(1.35))
			}
			if allowSession {
				smallText(m.DiscPermScopeSession(perm.RuleLabel), style.Palette.TextMuted, style.LineHeight(1.35))
			}
			if !canWrite {
				smallText(m.ChatComposerReadOnly(), p.honey, style.LineHeight(1.35))
			}
			if errMsg != "" {
				smallText(errMsg, style.Palette.Danger, style.LineHeight(1.35))
			}

			ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
				decide := func(behavior string) {
					a.decideChatPermission(termID, cv, perm.ID, behavior)
				}
				pressable(compactAccentButton(m.ChatPermAllow()).Disabled(!canWrite || busy)).
					Key("chat-perm-allow-" + perm.ID).
					OnClick(func() {
						if canWrite && !busy {
							decide("allow")
						}
					})
				if allowRound {
					pressable(compactButton(m.ChatPermAllowRound()).Disabled(!canWrite || busy)).
						Key("chat-perm-round-" + perm.ID).
						OnClick(func() {
							if canWrite && !busy {
								decide("allow_round")
							}
						})
				}
				if allowSession {
					pressable(compactButton(m.DiscPermAllowSession()).Disabled(!canWrite || busy).Tooltip(perm.RuleLabel)).
						Key("chat-perm-session-" + perm.ID).
						OnClick(func() {
							if canWrite && !busy {
								decide("allow_session")
							}
						})
				}
				pressable(compactDangerButton(m.ChatPermDeny()).Disabled(!canWrite || busy)).
					Key("chat-perm-deny-" + perm.ID).
					OnClick(func() {
						if canWrite && !busy {
							decide("deny")
						}
					})
			})
		})
	})
}

func formatPermResolvedFeedback(m locales.Messages, res *rpc.SessionPermResolved) string {
	if res == nil {
		return ""
	}
	rawSource := strings.TrimSpace(res.Source)
	roundScoped := strings.HasSuffix(rawSource, ":round")
	sessionScoped := strings.HasSuffix(rawSource, ":session")
	cleanSource := strings.TrimSuffix(strings.TrimSuffix(rawSource, ":session"), ":round")

	var status string
	switch res.Behavior {
	case "allow":
		switch {
		case roundScoped:
			status = m.ChatPermResolvedAllowedRound()
		case sessionScoped:
			status = m.ChatPermResolvedAllowedSession()
		default:
			status = m.ChatPermResolvedAllowed()
		}
	case "deny":
		switch cleanSource {
		case "timeout":
			return m.ChatPermResolvedTimedOut()
		case "cancelled":
			return m.ChatPermResolvedCancelled()
		default:
			status = m.ChatPermResolvedDenied()
		}
	default:
		switch cleanSource {
		case "desktop":
			return m.ChatPermResolvedHandledInTerminal()
		case "cancelled":
			return m.ChatPermResolvedCancelled()
		default:
			return m.ChatPermResolvedTimedOut()
		}
	}
	if cleanSource != "" && cleanSource != "timeout" && cleanSource != "cancelled" {
		return m.ChatPermResolvedElsewhere(status, cleanSource)
	}
	return status
}

func (a *app) decideChatPermission(termID string, cv *sessionCardView, permID, behavior string) {
	if cv == nil || permID == "" || cv.permBusy[permID] {
		return
	}
	r := a.request()
	if !r.mayWrite() || r.client == nil {
		return
	}
	if cv.permBusy == nil {
		cv.permBusy = map[string]bool{}
	}
	cv.permBusy[permID] = true
	delete(cv.permErr, permID)
	cv.permUIRev++
	a.markCardViewDirty()

	go func() {
		ctx, cancel := context.WithTimeout(a.windowContext(), 10*time.Second)
		res, err := r.client.PermissionDecide(ctx, permID, behavior)
		cancel()
		a.updateScoped(nil, func() {
			if !r.current() || a.cardViews[termID] != cv {
				return
			}
			delete(cv.permBusy, permID)
			if err != nil {
				if cv.permErr == nil {
					cv.permErr = map[string]string{}
				}
				cv.permErr[permID] = errtext.Text(err)
			} else {
				delete(cv.permErr, permID)
				if !res.Decided && res.Resolved != nil {
					cv.permFeedback = formatPermResolvedFeedback(appL(), res.Resolved)
					a.schedulePermFeedbackClear(cv)
				}
			}
			cv.permUIRev++
			a.markCardViewDirty()
		})
	}()
}

func (a *app) schedulePermFeedbackClear(cv *sessionCardView) {
	if cv.permFeedbackStop != nil {
		cv.permFeedbackStop()
		cv.permFeedbackStop = nil
	}
	c := a.uiContext()
	if c == nil {
		return
	}
	cv.permFeedbackStop = c.After(4*time.Second, func() {
		cv.permFeedbackStop = nil
		if cv.permFeedback != "" {
			cv.permFeedback = ""
			cv.permUIRev++
			a.markCardViewDirty()
		}
	})
}

// --- 右侧迷你轮次导轨（避让右上角 sessionButtons 与右侧面板，纵向自适应滚动不截断）

type chatTurnMarker struct {
	Index   int
	MsgID   string
	Preview string
}

func extractChatTurnMarkers(msgs []history.ChatMessage) []chatTurnMarker {
	var turns []chatTurnMarker
	idx := 0
	for _, m := range msgs {
		if m.Role != "user" {
			continue
		}
		txt := oneLine(chatMessagePlainText(m))
		if txt == "" {
			continue
		}
		idx++
		if r := []rune(txt); len(r) > 48 {
			txt = string(r[:48]) + "…"
		}
		turns = append(turns, chatTurnMarker{
			Index:   idx,
			MsgID:   m.ID,
			Preview: txt,
		})
	}
	if len(turns) < chatTimelineMinTurns {
		return nil
	}
	if len(turns) <= chatTimelineMaxDots {
		return turns
	}
	// 均匀采样保留首尾轮次，避免超长会话导轨溢出。
	out := make([]chatTurnMarker, 0, chatTimelineMaxDots)
	step := float64(len(turns)-1) / float64(chatTimelineMaxDots-1)
	for i := 0; i < chatTimelineMaxDots; i++ {
		pos := int(float64(i)*step + 0.5)
		if pos >= len(turns) {
			pos = len(turns) - 1
		}
		out = append(out, turns[pos])
	}
	return out
}

func (a *app) chatTimelineRail(c *ui.Context, cv *sessionCardView, rightmost bool) {
	type railKey struct {
		count  int
		first  string
		last   string
		flash  string
		right  float32
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() railKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		right := float32(findBarRight - sessionColGap)
		if rightmost {
			if shown := a.rightPanelShown(); shown > 0 {
				right += shown * (panelWidth + sessionColGap)
			}
		}
		k := railKey{
			flash:  cv.flashMsgID,
			right:  right,
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
		if !cv.usingChatStore() {
			return k
		}
		turns := extractChatTurnMarkers(cv.store.State().Messages)
		k.count = len(turns)
		if k.count > 0 {
			k.first = turns[0].MsgID
			k.last = turns[k.count-1].MsgID
		}
		return k
	}, func(k railKey) {
		if k.count < chatTimelineMinTurns || !cv.usingChatStore() {
			return
		}
		turns := extractChatTurnMarkers(cv.store.State().Messages)
		if len(turns) < chatTimelineMinTurns {
			return
		}
		_, p := curPalette()
		m := L()
		ui.Box().Key("chat-timeline-rail-wrap").Style(
			style.Position(style.Absolute),
			style.Right(k.right),
			style.Top(248),
			style.Bottom(56),
			style.Justify(style.Center),
		).PassThrough(true).Children(func() {
			ui.ScrollView().Key("chat-timeline-rail").Style(
				style.MaxHeight(style.Percent(100)),
				style.Radius(rCard),
				style.Background(p.raised),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
			).Children(func() {
				ui.Column().Style(style.Gap(6), style.Padding(6, 4), style.Align(style.Center)).Children(func() {
					for _, turn := range turns {
						tm := turn
						dotCol := p.faint
						if tm.MsgID == k.flash {
							dotCol = style.Palette.Accent
						}
						label := m.ChatTimelineTurnLabel(tm.Index, tm.Preview)
						dot := ui.Box().Key("turn-dot-"+tm.MsgID).Style(
							style.Width(8),
							style.Height(8),
							style.Radius(full(8)),
							style.Background(dotCol),
							style.Hover(style.Background(style.Palette.Accent)),
							hoverColorTransition,
						).Role(ui.RoleButton).Label(label).Tooltip(label)
						pressable(dot)
						dot.OnClick(func() {
							a.jumpToChatTurn(cv, tm.MsgID)
						})
					}
				})
			})
		})
	})
}

func (a *app) jumpToChatTurn(cv *sessionCardView, msgID string) {
	if cv == nil || msgID == "" {
		return
	}
	cv.pendingScrollMsgID = msgID
	cv.flashMsgID = msgID
	cv.flashUntil = time.Now().Add(chatFlashHighlightDur)
	if cv.flashStop != nil {
		cv.flashStop()
		cv.flashStop = nil
	}
	if c := a.uiContext(); c != nil {
		cv.flashStop = c.After(chatFlashHighlightDur, func() {
			cv.flashStop = nil
			if cv.flashMsgID == msgID {
				cv.flashMsgID = ""
				a.markCardViewDirty()
			}
		})
	}
	a.markCardViewDirty()
}

// chatHasPendingPermissions 报告当前终端是否存在由结构化审批卡承接的挂起权限。
func (cv *sessionCardView) chatHasPendingPermissions() bool {
	return cv.usingChatStore() && len(cv.store.State().Permissions) > 0
}

// clearOverlayTimers 清理瞬时定时器与审批态，保留 todoCollapsed / todoLastSig 及 workStarted 供切标签返回时平滑接续。
func (cv *sessionCardView) clearOverlayTimers() {
	if cv.permFeedbackStop != nil {
		cv.permFeedbackStop()
		cv.permFeedbackStop = nil
	}
	if cv.flashStop != nil {
		cv.flashStop()
		cv.flashStop = nil
	}
	if cv.copiedStop != nil {
		cv.copiedStop()
		cv.copiedStop = nil
	}
	cv.pauseWorkTicker()
	cv.copiedKey = ""
	if cv.copiedSig != nil {
		cv.copiedSig.Set("")
	}
	cv.flashMsgID = ""
	cv.pendingScrollMsgID = ""
	cv.permBusy = nil
	cv.permErr = nil
	cv.permExpanded = nil
	cv.permFeedback = ""
}

// resetTodoState 在彻底释放视图或切换会话时重置 Todo 折叠态。
func (cv *sessionCardView) resetTodoState() {
	cv.todoSeen = false
	cv.todoAllDone = false
	cv.todoCollapsed = true
	cv.todoLastSig = 0
	cv.todoDismissedSig = 0
}

// cancelAllChatTimers 在释放视图时收尾 Composer 与覆盖层全部定时器。
func (cv *sessionCardView) cancelAllChatTimers() {
	cv.cancelComposerTimers()
	cv.clearOverlayTimers()
	cv.stopWorkTimer()
	cv.resetTodoState()
}

// dropChatDraft 删除已关闭终端在 ui.json 里保存的文本草稿。
func (a *app) dropChatDraft(termID string) {
	if len(a.state.ChatDrafts) == 0 {
		return
	}
	if _, ok := a.state.ChatDrafts[termID]; !ok {
		return
	}
	delete(a.state.ChatDrafts, termID)
	if len(a.state.ChatDrafts) == 0 {
		a.state.ChatDrafts = nil
	}
	a.saveStateFile()
}

// pruneChatDrafts 清理不再属于活跃 Agent 终端的持久化文本草稿。
func (a *app) pruneChatDrafts() {
	if len(a.state.ChatDrafts) == 0 || (!a.loaded && len(a.workspaces) == 0) {
		return
	}
	changed := false
	for id := range a.state.ChatDrafts {
		if _, t := a.findTerminal(id); !canFlipCardMode(t) {
			delete(a.state.ChatDrafts, id)
			changed = true
		}
	}
	if changed {
		if len(a.state.ChatDrafts) == 0 {
			a.state.ChatDrafts = nil
		}
		a.saveStateFile()
	}
}
