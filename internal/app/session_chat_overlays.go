package app

import (
	"cmp"
	"context"
	"encoding/binary"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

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

// cardViewSegmentedToggle 在顶部胶囊内提供「对话 | 终端」一键分段切换，保留 ⇧⌘J 与右上角会话按钮。
func (a *app) cardViewSegmentedToggle(termID string) {
	_, p := curPalette()
	m := L()
	h := sz(20)
	ui.Row().Key("card-view-seg").Style(
		style.Height(h),
		style.Padding(2),
		style.Gap(2),
		style.Radius(full(h)),
		style.Background(p.card),
		style.Align(style.Center),
		style.NoShrink(true),
	).Children(func() {
		chatPill := ui.Row().Key("card-seg-chat").Style(
			style.Height(h-4),
			style.Padding(0, 8),
			style.Radius(full(h-4)),
			style.Align(style.Center),
			style.Background(p.tint),
		).Role(ui.RoleButton).Label(m.CardViewTabChat())
		chatPill.Children(func() {
			smallText(m.CardViewTabChat(), style.Palette.Accent, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
		})

		termPill := ui.Row().Key("card-seg-terminal").Style(
			style.Height(h-4),
			style.Padding(0, 8),
			style.Radius(full(h-4)),
			style.Align(style.Center),
			style.Background(style.Transparent),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
		).Role(ui.RoleButton).Label(m.CardViewTabTerminal())
		pressable(termPill)
		termPill.Children(func() {
			smallText(m.CardViewTabTerminal(), style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
		})
		termPill.OnClick(func() {
			a.setCardMode(termID, false)
		})
	})
}

// --- 全局可折叠 Todo 条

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

func (a *app) chatTodoBar(c *ui.Context, cv *sessionCardView) {
	type todoKey struct {
		count     int
		sig       uint64
		collapsed bool
		theme     *ui.Theme
		locale    string
	}
	ui.DynamicOn(func() todoKey {
		a.sigs.cardViewSig().Get()
		k := todoKey{
			collapsed: cv.todoCollapsed,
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
			cv.todoLastSig = 0
			cv.todoCollapsed = false
			k.collapsed = false
		} else if k.sig != cv.todoLastSig {
			cv.todoLastSig = k.sig
			cv.todoCollapsed = false
			k.collapsed = false
		}
		return k
	}, func(k todoKey) {
		if k.count == 0 || !cv.usingChatStore() {
			return
		}
		todos := cv.store.State().Todos
		if len(todos) == 0 {
			return
		}
		_, p := curPalette()
		m := L()
		done := 0
		activeText := ""
		for _, it := range todos {
			if it.Status == "completed" {
				done++
			} else if it.Status == "in_progress" && activeText == "" {
				activeText = cmp.Or(strings.TrimSpace(it.ActiveForm), strings.TrimSpace(it.Content))
			}
		}
		summary := activeText
		if summary == "" {
			if done == len(todos) {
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
				style.Padding(6, 12),
				style.Gap(6),
			)
			box.Children(func() {
				head := ui.Row().Key("chat-todo-header").Style(
					style.Gap(8),
					style.Align(style.Center),
					style.Padding(2, 0),
				).Role(ui.RoleButton).Label(m.ChatTodoProgress(done, len(todos)))
				head.Children(func() {
					dotCol := style.Palette.Accent
					if done == len(todos) {
						dotCol = p.sage
					}
					styledIcon(iconTasks, fsSmall, dotCol)
					smallText(summary, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					smallText(m.ChatTodoProgress(done, len(todos)), style.Palette.TextMuted, style.FontFeatures("tnum"), style.NoShrink(true))
					a.chevronIcon("chat-todo-chev", !k.collapsed, fsSmall, p.faint)
				})
				head.OnClick(func() {
					cv.todoCollapsed = !cv.todoCollapsed
					a.markCardViewDirty()
				})

				if !k.collapsed {
					ui.ScrollView().Style(style.MaxHeight(140)).Children(func() {
						ui.Column().Style(style.Gap(4), style.Padding(2, 0)).Children(func() {
							for i, it := range todos {
								rowCol := style.Palette.TextMuted
								weight := style.Weight(fwBody)
								ic := iconHexOutline
								icCol := p.faint
								switch it.Status {
								case "completed":
									ic, icCol = iconCheck, p.sage
								case "in_progress":
									ic, icCol = iconSparkles, style.Palette.Accent
									rowCol = style.Palette.Text
									weight = style.Weight(fwMedium)
								}
								ui.Row().Key("chat-todo-item-"+strconv.Itoa(i)).Style(style.Gap(6), style.Align(style.Center)).Children(func() {
									styledIcon(ic, fsSmall, icCol)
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

// clearOverlayTimers 清理瞬时定时器与审批态，保留 todoCollapsed / todoLastSig 供切标签返回时维持折叠记忆。
func (cv *sessionCardView) clearOverlayTimers() {
	if cv.permFeedbackStop != nil {
		cv.permFeedbackStop()
		cv.permFeedbackStop = nil
	}
	if cv.flashStop != nil {
		cv.flashStop()
		cv.flashStop = nil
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
	cv.todoCollapsed = false
	cv.todoLastSig = 0
}

// cancelAllChatTimers 在释放视图时收尾 Composer 与覆盖层全部定时器。
func (cv *sessionCardView) cancelAllChatTimers() {
	cv.cancelComposerTimers()
	cv.clearOverlayTimers()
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
