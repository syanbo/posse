package app

import (
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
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
	chatTimelineMaxDots        = 24
	chatTimelineMinTurns       = 2
	chatFlashHighlightDur      = 1800 * time.Millisecond
	chatWorkingHandoffDur      = 220 * time.Millisecond
	chatWorkingHandoffOutDur   = 150 * time.Millisecond
	chatWorkingHandoffInShift  = float32(5)
	chatWorkingHandoffOutShift = float32(4)
)

// chatWorkingHandoffState 追踪从末尾「正在处理」平滑衔接到首个运行中步骤组（「思考中 / 步骤摘要」）的一次性过渡动画。
type chatWorkingHandoffState struct {
	inlineVisible bool
	groupID       string
	startAt       time.Time
	done          map[string]bool
	stop          func()
}

func (cv *sessionCardView) stopWorkingHandoffActive() {
	if cv == nil {
		return
	}
	if cv.workingHandoff.stop != nil {
		cv.workingHandoff.stop()
		cv.workingHandoff.stop = nil
	}
	cv.workingHandoff.groupID = ""
	cv.workingHandoff.startAt = time.Time{}
}

func (cv *sessionCardView) resetWorkingHandoff() {
	if cv == nil {
		return
	}
	cv.stopWorkingHandoffActive()
	cv.workingHandoff.inlineVisible = false
	cv.workingHandoff.done = nil
}

// chatInlineWorkingCoveredByStepGroup 报告末尾运行中的步骤组是否已承接纯「正在处理」态，
// 避免在「思考了 Xs … >」正下方再叠一行重复的「正在处理」；正在停止、等待任务或后台等待时仍保留展示，
// 实时 StatusLine 由运行中步骤组自身订阅 chatLiveSig 展示，避免触发 cardViewSig 重建列表。
func (a *app) chatInlineWorkingCoveredByStepGroup(cv *sessionCardView, rows []cardTranscriptRow, workStatus string) bool {
	if workStatus != agent.StatusWorking || len(rows) == 0 {
		return false
	}
	last := rows[len(rows)-1]
	if last.kind != cardRowStepGroup || !last.working {
		return false
	}
	if cv != nil && cv.comp.stopping {
		return false
	}
	return true
}

// chatInlineWorkingCoveredByTasksBar 报告底部可见的后台任务条是否已承接当前等待状态：
// 当主会话处于等待任务/后台运行，或助手正文已落盘且仅有后台任务在跑时，
// 底部任务条已展示运行中任务，不在回复正下方再叠一行重复的「正在处理」。
func (a *app) chatInlineWorkingCoveredByTasksBar(cv *sessionCardView, rows []cardTranscriptRow, workStatus string) bool {
	if cv == nil || !cv.usingChatStore() || cv.comp.stopping {
		return false
	}
	tasks := cv.store.State().Tasks
	if tasks.RunningCount <= 0 {
		return false
	}
	if sig := chatTasksFingerprint(tasks); sig != 0 && cv.bgTasksDismissedSig == sig {
		return false
	}
	switch workStatus {
	case statusTasks, statusBackground:
		return true
	case agent.StatusWorking:
		if len(rows) == 0 {
			return false
		}
		last := rows[len(rows)-1]
		return last.kind == cardRowEntry && last.role == "assistant"
	default:
		return false
	}
}

func (a *app) startChatWorkingHandoff(cv *sessionCardView, groupID string) {
	if cv == nil || groupID == "" {
		return
	}
	cv.stopWorkingHandoffActive()
	cv.workingHandoff.inlineVisible = false
	cv.workingHandoff.groupID = groupID
	cv.workingHandoff.startAt = time.Now()
	if cv.workingHandoff.done == nil {
		cv.workingHandoff.done = map[string]bool{}
	}
	cv.workingHandoff.done[groupID] = true
	if c := a.uiContext(); c != nil {
		cv.workingHandoff.stop = c.After(chatWorkingHandoffDur+30*time.Millisecond, func() {
			cv.workingHandoff.stop = nil
			if cv.workingHandoff.groupID == groupID {
				cv.workingHandoff.groupID = ""
				cv.workingHandoff.startAt = time.Time{}
				cv.notifyDirty(a)
			}
		})
	}
}

// --- 轻量化无边框行内处理状态（挂在对话流末尾，替代旧版 WorkingBar 胶囊与秒表）

func (a *app) chatWorkingDisplayStatus(termID string, cv *sessionCardView) string {
	_, t := a.findTerminal(termID)
	if t == nil || !t.Running {
		return ""
	}
	if cv != nil && cv.chatHasPendingPermissions() {
		return ""
	}
	st := a.cardDisplayStatus(*t)
	switch st {
	case agent.StatusWorking, statusTasks, statusBackground:
		return st
	default:
		return ""
	}
}

// chatInlineWorkingRow 在对话流末尾渲染无边框轻量「正在处理」行，不附带秒表、背景卡与多余 Tooltip。
func (a *app) chatInlineWorkingRow(c *ui.Context, termID string, cv *sessionCardView) {
	type inlineWorkKey struct {
		status   string
		stopping bool
		theme    *ui.Theme
		locale   string
	}
	ui.DynamicOn(func() inlineWorkKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		if cv != nil && cv.compSig != nil {
			cv.compSig.Get()
		}
		return inlineWorkKey{
			status:   a.chatWorkingDisplayStatus(termID, cv),
			stopping: cv != nil && cv.comp.stopping,
			theme:    currentTheme(c),
			locale:   c.Locale(),
		}
	}, func(k inlineWorkKey) {
		if k.status == "" {
			return
		}
		_, p := curPalette()
		m := L()
		a.transcriptColumn(func() {
			ui.Row().Key("chat-inline-working").Style(
				style.Width(style.Fill),
				style.Height(sz(26)),
				style.Gap(6),
				style.Align(style.Center),
			).Children(func() {
				statusGlyphElement(k.status, fsSmall)
				ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.DynamicOn(func() string {
						a.sigs.chatLiveSig().Get()
						if k.stopping {
							return m.ChatStopping()
						}
						var primary string
						switch k.status {
						case statusTasks:
							primary = m.CardStatusWaitingTasks()
						case statusBackground:
							primary = m.CardStatusBackground()
						default:
							primary = m.ChatStatusProcessing()
						}
						if cv != nil && cv.usingChatStore() {
							if line := oneLine(cv.store.Live().StatusLine); line != "" {
								return primary + " · " + line
							}
						}
						return primary
					}, func(label string) {
						smallText(label, p.faint, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
					})
				})
			})
		})
	})
}

// --- 全局可折叠 Todo 条（默认收起为单行进度胶囊，全部完成后短暂停留并平滑退场归档到轮次尾注）

var (
	// chatTodoAllDoneLinger 是任务清单全部完成后在底部停靠确认的时长，超时后平滑收起退场。
	chatTodoAllDoneLinger = 4 * time.Second
	// chatTodoBarMotion 驱动底部 Todo 条进出场的引擎级高度折叠 + 淡入淡出过渡（零 Go 侧逐帧重排）。
	chatTodoBarMotion = &ui.Transition{
		Animation:    ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut},
		ExitDuration: 240 * time.Millisecond,
		ExitEase:     ui.EaseOut,
	}
	// chatTodoListMotion 驱动 Todo 展开列表与轮次归档卡片的平滑折叠过渡。
	chatTodoListMotion = &ui.Transition{
		Animation: ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut},
	}
)

func (cv *sessionCardView) stopTodoAutoHide() {
	if cv == nil {
		return
	}
	if cv.todoAutoHideStop != nil {
		cv.todoAutoHideStop()
		cv.todoAutoHideStop = nil
	}
	cv.todoAutoHidePending = false
}

func (a *app) scheduleChatTodoAutoHide(c *ui.Context, cv *sessionCardView, sig uint64) {
	if cv == nil || sig == 0 {
		return
	}
	cv.stopTodoAutoHide()
	cv.todoAutoHideSig = sig
	ctx := c
	if ctx == nil {
		ctx = a.uiContext()
	}
	if ctx == nil {
		return
	}
	cv.todoAutoHideStop = ctx.After(chatTodoAllDoneLinger, func() {
		cv.todoAutoHideStop = nil
		if cv.todoLastSig != sig || cv.todoDismissedSig == sig || !cv.todoAllDone {
			return
		}
		// 用户正展开查看清单时不打断阅读，等收起后再退场。
		if !cv.todoCollapsed {
			cv.todoAutoHidePending = true
			return
		}
		cv.todoDismissedSig = sig
		cv.todoCollapsed = true
		a.markCardViewDirty()
	})
}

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
		st := cv.store.State()
		todos := st.Todos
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
		// 新发消息或日志已进入更新的用户轮次时，旧轮次清单不再停靠底部（已归档至该轮尾注）。
		staleTurn := len(st.Sending) > 0 || (cv.chatModel != nil && cv.chatModel.LastTodoTurnIdx > 0 && cv.chatModel.LastTodoTurnIdx < cv.chatModel.UserTurnCount)
		if cv.todoDismissedSig != 0 && cv.todoDismissedSig != k.sig {
			cv.todoDismissedSig = 0
			cv.todoAutoHideSig = 0
			cv.stopTodoAutoHide()
		}
		if !cv.todoSeen {
			cv.todoSeen = true
			cv.todoAllDone = allDone
			cv.todoCollapsed = true // 默认收起为单行，避免长任务列表抢占阅读高度
			if allDone && !k.working {
				// 恢复旧会话时已是完成态的清单不再从底部弹出占位，直接在对应轮次尾注随时展开。
				cv.todoDismissedSig = k.sig
			} else if allDone {
				a.scheduleChatTodoAutoHide(c, cv, k.sig)
			}
		} else if !cv.todoAllDone && allDone {
			cv.todoAllDone = true
			cv.todoCollapsed = true // 全部完成后自动折起，短暂停留后平滑退场
			a.scheduleChatTodoAutoHide(c, cv, k.sig)
		} else {
			cv.todoAllDone = allDone
			if !allDone {
				cv.todoAutoHideSig = 0
				cv.stopTodoAutoHide()
			} else if cv.todoDismissedSig != k.sig && cv.todoAutoHideSig != k.sig {
				a.scheduleChatTodoAutoHide(c, cv, k.sig)
			}
		}
		cv.todoLastSig = k.sig
		k.collapsed = cv.todoCollapsed
		k.dismissed = staleTurn || cv.todoDismissedSig == k.sig
		return k
	}, func(k todoKey) {
		if k.count == 0 || k.dismissed || !cv.usingChatStore() {
			return
		}
		todos := cv.store.State().Todos
		if len(todos) == 0 {
			return
		}
		t := k.theme
		p := colors(t)
		m := locales.In(k.locale)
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

		// 将引擎级 Enter/Exit 过渡挂在 ui.DynamicOn 直接子节点上：入场即刻可交互并轻柔上浮淡入，退场平滑折叠高度并向上柔和退场（零 Go 侧逐帧重建）。
		ui.Box().Key("chat-todo-bar-slot").Style(
			style.Width(style.Fill),
			style.Align(style.Center),
			style.Padding(0, 24),
			style.NoShrink(true),
			style.Overflow(style.Clip),
			ui.Animate(chatTodoBarMotion),
			style.Enter(style.Of(style.Opacity(0), style.Translate(0, 4))),
			style.Exit(style.Of(style.Collapse(true), style.Opacity(0), style.Translate(0, -6))),
		).Children(func() {
			ui.Column().Style(
				style.Width(style.Fill),
				style.MaxWidth(a.transcriptWidth()),
				style.MinWidth(0),
			).Children(func() {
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
							if cv.todoCollapsed && cv.todoAutoHidePending && cv.todoAllDone && cv.todoLastSig == k.sig {
								cv.todoAutoHidePending = false
								cv.todoDismissedSig = k.sig
							}
							a.markCardViewDirty()
						})

						pressable(iconButtonSized(iconClose, m.ChatTodoDismiss(), compactBox(), fsSmall)).Key("chat-todo-dismiss").OnClick(func() {
							cv.stopTodoAutoHide()
							cv.todoDismissedSig = k.sig
							cv.todoCollapsed = true
							a.markCardViewDirty()
						})
					})

					if !k.collapsed {
						ui.Column().Key("chat-todo-list").Style(
							style.Width(style.Fill),
							style.Overflow(style.Clip),
							ui.Animate(chatTodoListMotion),
							style.Enter(style.Of(style.Opacity(0), style.Translate(0, -2))),
							style.Exit(style.Of(style.Collapse(true), style.Opacity(0))),
						).Children(func() {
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
											smallText(strings.TrimSpace(it.Content), rowCol, style.FontWeight(weight), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
										})
									}
								})
							})
						})
					}
				})
			})
		})
	})
}

// --- 会话后台任务条（/tasks：后台命令、守护进程、定时器与子代理，默认收起为单行胶囊，全部结束后自动折起）

func chatTasksFingerprint(st rpc.SessionChatTasksState) uint64 {
	if st.RunningCount == 0 {
		return 0
	}
	h := fnv.New64a()
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(st.RunningCount))
	_, _ = h.Write(buf[:])
	for _, it := range st.Items {
		if it.Status != "running" {
			continue
		}
		_, _ = h.Write([]byte(it.ID))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.Kind))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.Status))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.Command))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.Description))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(it.TerminalID))
		binary.LittleEndian.PutUint64(buf[:], uint64(it.StartedAtMs))
		_, _ = h.Write(buf[:])
	}
	return h.Sum64()
}

func chatTaskKindLabel(m locales.Messages, kind string) string {
	switch kind {
	case "daemon":
		return m.ChatTaskKindDaemon()
	case "shell":
		return m.ChatTaskKindShell()
	case "cron":
		return m.ChatTaskKindCron()
	case "subagent":
		return m.ChatTaskKindSubagent()
	case "monitor":
		return m.ChatTaskKindMonitor()
	case "worker":
		return m.ChatTaskKindWorker()
	default:
		return m.ChatTaskKindUnknown()
	}
}

func chatTaskStatusLabel(m locales.Messages, it rpc.SessionChatTask) string {
	switch it.Status {
	case "running":
		return m.ChatTaskStatusRunning()
	case "failed":
		if it.ExitCode != nil {
			return m.ChatTaskStatusExitCode(*it.ExitCode)
		}
		return m.ChatTaskStatusFailed()
	case "stopped":
		return m.ChatTaskStatusStopped()
	default:
		return m.ChatTaskStatusCompleted()
	}
}

func (a *app) chatTasksBar(c *ui.Context, termID string, cv *sessionCardView) {
	type bgTasksKey struct {
		running   int
		count     int
		sig       uint64
		collapsed bool
		dismissed bool
		theme     *ui.Theme
		locale    string
	}
	ui.DynamicOn(func() bgTasksKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		k := bgTasksKey{
			collapsed: cv.bgTasksCollapsed,
			theme:     currentTheme(c),
			locale:    clockLocale(c.Locale(), c.Region().Get().HourCycle),
		}
		if !cv.usingChatStore() {
			return k
		}
		tasks := cv.store.State().Tasks
		k.running = tasks.RunningCount
		k.count = len(tasks.Items)
		k.sig = chatTasksFingerprint(tasks)
		if k.sig == 0 {
			cv.resetBGTasksState()
			k.collapsed = true
			return k
		}
		if cv.bgTasksDismissedSig != 0 && cv.bgTasksDismissedSig != k.sig {
			cv.bgTasksDismissedSig = 0
		}
		if !cv.bgTasksSeen {
			cv.bgTasksSeen = true
			cv.bgTasksCollapsed = true // 默认收起为单行，避免多后台进程挤占阅读高度
		}
		cv.bgTasksLastSig = k.sig
		k.collapsed = cv.bgTasksCollapsed
		k.dismissed = cv.bgTasksDismissedSig == k.sig
		return k
	}, func(k bgTasksKey) {
		if k.running == 0 || k.dismissed || !cv.usingChatStore() {
			return
		}
		tasks := cv.store.State().Tasks
		if tasks.RunningCount == 0 {
			return
		}
		t, p := k.theme, colors(k.theme)
		m := locales.In(k.locale)

		firstCmd := ""
		visibleRunning := 0
		for _, it := range tasks.Items {
			if it.Status == "running" {
				visibleRunning++
				if firstCmd == "" {
					firstCmd = oneLine(cmp.Or(it.Command, it.Description, it.ID))
				}
			}
		}
		summary := m.ChatTasksRunningSummary(tasks.RunningCount)
		if firstCmd != "" {
			summary += " · " + firstCmd
		}
		pillText := m.ChatTasksRunningBadge(tasks.RunningCount)
		pillBg, pillFg := soft(t, p.sage), p.sage

		a.transcriptColumn(func() {
			box := ui.Column().Key("chat-tasks-bar").Style(
				style.Background(p.raised),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Radius(rCard),
				style.Overflow(style.Clip),
			)
			elevCard(box)
			box.Children(func() {
				ui.Row().Key("chat-tasks-head-wrap").Style(style.Padding(4, 6), style.Gap(4), style.Align(style.Center)).Children(func() {
					head := ui.Row().Key("chat-tasks-header").Style(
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
					).Role(ui.RoleButton).Label(summary)
					head.Children(func() {
						ui.Box().Style(
							style.Width(sz(7)),
							style.Height(sz(7)),
							style.Radius(full(sz(7))),
							style.Background(p.sage),
							style.NoShrink(true),
						)
						smallText(summary, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						ui.Row().Style(
							style.Padding(2, 6),
							style.Radius(full(sz(18))),
							style.Background(pillBg),
							style.Align(style.Center),
							style.NoShrink(true),
						).Children(func() {
							smallText(pillText, pillFg, style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.SingleLine(true))
						})
						a.chevronIcon("chat-tasks-chev", !k.collapsed, fsSmall, p.faint)
					})
					head.OnClick(func() {
						cv.bgTasksCollapsed = !cv.bgTasksCollapsed
						a.markCardViewDirty()
					})

					pressable(iconButtonSized(iconTerminal, m.ChatTasksOpenInTerminal(), compactBox(), fsSmall)).Key("chat-tasks-terminal").OnClick(func() {
						a.setCardMode(termID, false)
					})
					pressable(iconButtonSized(iconClose, m.ChatTasksDismiss(), compactBox(), fsSmall)).Key("chat-tasks-dismiss").OnClick(func() {
						cv.bgTasksDismissedSig = k.sig
						cv.bgTasksCollapsed = true
						a.markCardViewDirty()
					})
				})

				if !k.collapsed {
					hline()
					ui.ScrollView().Style(style.MaxHeight(sz(220))).Children(func() {
						ui.Column().Style(style.Gap(2), style.Padding(6, 8)).Children(func() {
							for i, it := range tasks.Items {
								if it.Status != "running" {
									continue
								}
								cmd := oneLine(cmp.Or(it.Command, it.Description, it.ID))
								copyText := strings.TrimSpace(cmp.Or(it.Command, it.Description, it.ID))
								dotCol := p.sage
								statusCol := p.sage
								rowTxtCol := style.Palette.Text
								tagBg, tagFg := p.wash, style.Palette.TextMuted
								switch it.Kind {
								case "daemon":
									tagBg, tagFg = soft(t, p.sky), p.sky
								case "cron":
									tagBg, tagFg = soft(t, p.honey), p.honey
								case "subagent", "worker":
									tagBg, tagFg = soft(t, style.Palette.Accent), style.Palette.Accent
								}
								row := ui.Row().Key("chat-task-item-"+strconv.Itoa(i)).Style(
									style.Gap(8),
									style.Padding(4, 6),
									style.Radius(rRow),
									style.Background(style.Transparent),
									style.Hover(style.Background(p.wash)),
									hoverColorTransition,
									style.Align(style.Center),
								).Role(ui.RoleButton).Label(cmd).Tooltip(copyText)
								row.Children(func() {
									ui.Box().Style(
										style.Width(sz(6)),
										style.Height(sz(6)),
										style.Radius(full(sz(6))),
										style.Background(dotCol),
										style.NoShrink(true),
									)
									if it.StartedAtMs > 0 {
										ts := "[" + m.AppTimeSeconds(time.UnixMilli(it.StartedAtMs)) + "]"
										smallText(ts, p.faint, style.Font(monoFont), style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
									}
									ui.Row().Style(
										style.Padding(2, 6),
										style.Radius(rRow),
										style.Background(tagBg),
										style.Align(style.Center),
										style.NoShrink(true),
									).Children(func() {
										smallText(chatTaskKindLabel(m, it.Kind), tagFg, style.SingleLine(true))
									})
									smallText(cmd, rowTxtCol, style.Font(monoFont), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
									smallText(chatTaskStatusLabel(m, it), statusCol, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
								})
								if targetTerm := it.TerminalID; targetTerm != "" {
									row.OnClick(func() {
										if w, _ := a.findTerminal(targetTerm); w != nil {
											a.openTerminal(w.ID, targetTerm)
											a.markDirty()
										} else if copyText != "" {
											c.WriteClipboard(copyText)
										}
									})
								} else if copyText != "" {
									row.OnClick(func() {
										c.WriteClipboard(copyText)
									})
								}
							}
							if extra := tasks.RunningCount - visibleRunning; extra > 0 {
								ui.Row().Key("chat-task-untracked").Style(
									style.Gap(8),
									style.Padding(4, 6),
									style.Align(style.Center),
								).Children(func() {
									ui.Box().Style(
										style.Width(sz(6)),
										style.Height(sz(6)),
										style.Radius(full(sz(6))),
										style.Background(p.sage),
										style.NoShrink(true),
									)
									smallText(m.ChatTasksMoreUntracked(extra), style.Palette.TextMuted, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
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
				// 统一由外层 session-card-dock-banners 负责纵向滚动，避免内外双层 ScrollView 嵌套。
				ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					for idx, perm := range cv.store.State().Permissions {
						a.renderChatPermissionCard(termID, cv, perm, k.canWrite, idx == 0)
					}
				})
			})
		})
	})
}

func (a *app) renderChatPermissionCard(termID string, cv *sessionCardView, perm rpc.SessionChatPerm, canWrite, isPrimary bool) {
	t, p := curPalette()
	m := L()
	busy := cv.permBusy[perm.ID]
	errMsg := cv.permErr[perm.ID]
	expanded := cv.permExpanded[perm.ID]
	rawCmd := cmp.Or(strings.TrimSpace(perm.FullCommand), strings.TrimSpace(perm.Summary))
	hasFull := perm.FullCommand != "" && perm.FullCommand != perm.Summary
	shownCmd, foldedLines := foldChatCommandLines(rawCmd, expanded)
	if !expanded && hasFull && strings.TrimSpace(perm.Summary) != "" && foldedLines == 0 {
		shownCmd = strings.TrimSpace(perm.Summary)
	}
	canFold := hasFull || foldedLines > 0
	opts := chatPermOptions(m, perm)
	focusIdx := -1
	if isPrimary {
		if cv.permFocusID != perm.ID {
			cv.permFocusID = perm.ID
			cv.permFocusIdx = 0
		}
		if cv.permFocusIdx < 0 || cv.permFocusIdx >= len(opts) {
			cv.permFocusIdx = 0
		}
		focusIdx = cv.permFocusIdx
	}

	card := ui.Column().Key("chat-perm-"+perm.ID).Style(
		style.Width(style.Fill),
		style.Padding(8, 8, 6, 8),
		style.Gap(6),
	)
	chatPromptBannerSurface(card)
	card.Children(func() {
		// 顶栏：柔和琥珀色工具标题 + 工作目录 + 右上角终端速览与快捷拒绝轻图标（对齐 Alma PromptBanner）
		ui.Row().Style(style.Width(style.Fill), style.Padding(0, 4), style.Gap(8), style.Align(style.Start)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					styledIcon(iconHexAlert, fsSmall, p.honey)
					smallText(m.ChatPermTitle(cmp.Or(perm.Tool, "Tool")), p.honey, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				})
				if ws := strings.TrimSpace(perm.Workspace); ws != "" {
					ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
						styledIcon(iconFolder, fsSmall, p.faint)
						smallText(ws, style.Palette.TextMuted, style.Font(monoFont), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(ws)
					})
				}
			})
			ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				chatActionIconButton(iconTerminal, m.ChatPeekTerminal(), p.faint).Key("chat-perm-peek-" + perm.ID).OnClick(func() {
					a.openChatTermPeek(termID, cv)
				})
				if canWrite && !busy {
					chatActionIconButton(iconClose, m.ChatPermDeny(), p.faint).Key("chat-perm-dismiss-" + perm.ID).Style(
						style.Hover(style.TextColor(style.Palette.Danger), style.Background(soft(t, style.Palette.Danger))),
					).OnClick(func() {
						a.decideChatPermission(termID, cv, perm.ID, "deny")
					})
				}
			})
		})

		// 命令预览区：静谧等宽代码盒 + 折叠切换 + 右上角复制钮
		if shownCmd != "" {
			copyKey := "perm:" + perm.ID
			ui.Row().Style(
				style.Width(style.Fill),
				style.Padding(8, 12),
				style.Gap(8),
				style.Radius(rControl),
				style.Background(p.code),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Align(style.Start),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(4)).Children(func() {
					renderCmd := func() {
						cmdText := ui.Text(shownCmd).Style(
							style.FontSize(fsSmall),
							style.Font(monoFont),
							style.TextColor(style.Palette.Text),
							style.LineHeight(1.45),
						).Selectable()
						if !expanded {
							cmdText.Style(style.MaxLines(chatPermCmdFoldLines))
						}
					}
					if expanded {
						// 展开态长命令单独限高滚动，避免把下方的 1–4 审批选项与收起按钮顶出停靠区视口。
						ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(sz(180))).Children(renderCmd)
					} else {
						renderCmd()
					}
					if foldedLines > 0 {
						smallText(m.ChatDiffMoreLines(foldedLines), p.faint, style.Font(monoFont), style.FontFeatures("tnum"))
					}
					if canFold {
						lbl := m.ChatPermShowCommand()
						if expanded {
							lbl = m.ChatPermHideCommand()
						}
						foldBtn := ui.Row().Key("chat-perm-fold-"+perm.ID).Style(
							style.AlignSelf(style.Start),
							style.Padding(2, 4),
							style.Radius(rSmall),
							style.Hover(style.Background(p.wash)),
							hoverColorTransition,
						).Role(ui.RoleButton).Label(lbl)
						foldBtn.Children(func() {
							smallText(lbl, style.Palette.TextMuted)
						})
						pressable(foldBtn).OnClick(func() {
							if cv.permExpanded == nil {
								cv.permExpanded = map[string]bool{}
							}
							cv.permExpanded[perm.ID] = !expanded
							cv.permUIRev++
							a.markCardViewDirty()
						})
					}
				})
				ui.DynamicOn(func() bool {
					return cv.copiedSig != nil && cv.copiedSig.Get() == copyKey
				}, func(copied bool) {
					ic, col, tip := iconCopy, p.faint, m.ChatActionCopy()
					if copied {
						ic, col, tip = iconCheck, p.sage, m.ChatActionCopied()
					}
					chatActionIconButton(ic, tip, col).Key("chat-perm-copy-" + perm.ID).OnClick(func() {
						a.copyChatText(cv, copyKey, rawCmd)
					})
				})
			})
		}

		if len(perm.BlockedSegments) > 0 {
			smallText(m.ChatPermBlockedWarning(strings.Join(perm.BlockedSegments, ", ")), style.Palette.TextMuted, style.Padding(0, 4), style.LineHeight(1.35))
		}
		if !canWrite {
			smallText(m.ChatComposerReadOnly(), p.honey, style.Padding(0, 4), style.LineHeight(1.35))
		}
		if errMsg != "" {
			smallText(errMsg, style.Palette.Danger, style.Padding(0, 4), style.LineHeight(1.35))
		}

		// 纵向全宽编号选项列表（1/2/3/4 + 标题 + 副标题说明 + 键盘选中淡底）
		ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
			for oi, opt := range opts {
				behavior := opt.Behavior
				num := ""
				if isPrimary && oi < 4 {
					num = strconv.Itoa(oi + 1)
				}
				row := chatPermOptionRow(num, opt.Label, opt.Detail, opt.Tip, oi == focusIdx, opt.Kind == "danger", !canWrite || busy)
				row.Key("chat-perm-" + behavior + "-" + perm.ID).OnClick(func() {
					if canWrite && !busy {
						a.decideChatPermission(termID, cv, perm.ID, behavior)
					}
				})
				if isPrimary && oi == focusIdx && cv.permFocusScroll {
					cv.permFocusScroll = false
					row.ScrollIntoView(ui.ScrollIntoViewOptions{})
				}
			}
		})

		if isPrimary && canWrite && !busy {
			smallText(m.ChatPermKeyHint(min(len(opts), 4)), p.faint, style.Padding(0, 8))
		}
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

// --- 右侧无边框波浪细线时间线导轨与悬停预览浮卡（避让右上角 sessionButtons 与右侧面板）

type chatVisibleTurnRange struct {
	firstID string
	lastID  string
}

// computeChatVisibleTurnRange 根据列表当前可见半开区间 [first, last) 与贴底态，
// 计算视口内可见的用户轮次闭区间 [firstID, lastID]，供右侧导轨静止态区间高亮。
func computeChatVisibleTurnRange(rows []cardTranscriptRow, first, last int, atEnd bool) chatVisibleTurnRange {
	n := len(rows)
	if n == 0 {
		return chatVisibleTurnRange{}
	}
	findUserBack := func(from int) string {
		if from >= n {
			from = n - 1
		}
		for i := from; i >= 0; i-- {
			if rows[i].kind == cardRowEntry && rows[i].role == "user" && rows[i].msgID != "" {
				return rows[i].msgID
			}
		}
		return ""
	}
	findUserForward := func(from int) string {
		if from < 0 {
			from = 0
		}
		for i := from; i < n; i++ {
			if rows[i].kind == cardRowEntry && rows[i].role == "user" && rows[i].msgID != "" {
				return rows[i].msgID
			}
		}
		return ""
	}
	// 首帧尚未完成布局时 list.Visible() 为 (0, 0)：按贴底态或首轮兜底。
	if first == 0 && last == 0 {
		if atEnd {
			id := findUserBack(n - 1)
			return chatVisibleTurnRange{firstID: id, lastID: id}
		}
		id := findUserForward(0)
		return chatVisibleTurnRange{firstID: id, lastID: id}
	}
	if first < 0 {
		first = 0
	}
	if first >= n {
		first = n - 1
	}
	lastIdx := last - 1
	if lastIdx < first {
		lastIdx = first
	}
	if lastIdx >= n {
		lastIdx = n - 1
	}
	firstID := findUserBack(first)
	if firstID == "" {
		firstID = findUserForward(first)
	}
	var lastID string
	if atEnd {
		lastID = findUserBack(n - 1)
	} else {
		lastID = findUserBack(lastIdx)
	}
	if lastID == "" {
		lastID = firstID
	}
	if firstID == "" {
		firstID = lastID
	}
	return chatVisibleTurnRange{firstID: firstID, lastID: lastID}
}

func (cv *sessionCardView) syncVisibleTurns(rows []cardTranscriptRow, first, last int, atEnd bool) {
	if cv == nil || len(rows) == 0 {
		return
	}
	r := computeChatVisibleTurnRange(rows, first, last, atEnd)
	if r.firstID == "" && r.lastID == "" {
		return
	}
	activeID := r.firstID
	if atEnd && r.lastID != "" {
		activeID = r.lastID
	}
	if cv.activeTurnSig != nil && activeID != "" && cv.activeTurnSig.Peek() != activeID {
		cv.activeTurnSig.Set(activeID)
	}
	if cv.visibleTurnsSig != nil && cv.visibleTurnsSig.Peek() != r {
		cv.visibleTurnsSig.Set(r)
	}
}

// chatTimelineTickWidth 计算单根刻度线在静止或波浪悬停态下的目标宽度（pt）。
// 静止态保留按轮次内容量比例变化的长短（6..14pt）；悬停时在焦点附近展开平滑波浪（28 -> 22 -> 17 -> 13..15pt），
// 远离波峰的刻度继续保持各自默认比例长度。
func chatTimelineTickWidth(idx, hoveredIdx int, weight float32) float32 {
	if weight < 0 {
		weight = 0
	} else if weight > 1 {
		weight = 1
	}
	base := 6 + weight*8
	if hoveredIdx < 0 {
		return base
	}
	switch absInt(idx - hoveredIdx) {
	case 0:
		return 28
	case 1:
		return 22
	case 2:
		return 17
	case 3:
		return 13 + weight*2
	default:
		return base
	}
}

// chatTimelinePointerIndex 把指针在导轨容器内的局部 Y 坐标映射到对应的刻度下标。
func chatTimelinePointerIndex(y float32, count int) int {
	if count <= 0 {
		return -1
	}
	idx := int((y - chatTimelineRailPadY) / chatTimelineTickPitch)
	if idx < 0 {
		return 0
	}
	if idx >= count {
		return count - 1
	}
	return idx
}

type chatTimelineReplyKind uint8

const (
	chatReplyLineBody chatTimelineReplyKind = iota
	chatReplyLineHeading
	chatReplyLineBullet
)

type chatTimelineReplyLine struct {
	Kind chatTimelineReplyKind
	Text string
}

type chatTurnMarker struct {
	Index          int
	MsgID          string
	Preview        string
	Title          string
	ReplyPreview   string
	ReplyLines     []chatTimelineReplyLine
	ReplyTruncated bool
	Weight         float32
	AtUnixNano     int64
}

// stripInlineMarkdown 轻量剥离常见行内 Markdown 标记，避免预览浮卡出现裸星号或链接语法。
func stripInlineMarkdown(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// 将 [label](url) 折叠为 label。
	for {
		open := strings.IndexByte(s, '[')
		if open < 0 {
			break
		}
		mid := strings.Index(s[open+1:], "](")
		if mid < 0 {
			break
		}
		closeIdx := strings.IndexByte(s[open+1+mid+2:], ')')
		if closeIdx < 0 {
			break
		}
		label := s[open+1 : open+1+mid]
		s = s[:open] + label + s[open+1+mid+2+closeIdx+1:]
	}
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	return strings.TrimSpace(s)
}

func isMarkdownRuleLine(s string) bool {
	if len(s) < 3 {
		return false
	}
	ch := s[0]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != ch && s[i] != ' ' {
			return false
		}
	}
	return true
}

func extractChatReplyPreviewLines(raw string) ([]chatTimelineReplyLine, bool) {
	const (
		maxBlocks = 3
		maxRunes  = 160
	)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	lines := strings.Split(raw, "\n")
	var out []chatTimelineReplyLine
	totalRunes := 0
	truncated := false
	inFence := false
	for _, rawLine := range lines {
		trimmed := strings.TrimSpace(rawLine)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			continue
		}
		if trimmed == "" || isMarkdownRuleLine(trimmed) {
			continue
		}
		if len(out) >= maxBlocks || totalRunes >= maxRunes {
			truncated = true
			break
		}
		kind := chatReplyLineBody
		text := trimmed
		if !inFence {
			switch {
			case strings.HasPrefix(text, "#"):
				stripped := strings.TrimLeft(text, "#")
				if len(stripped) < len(text) && strings.HasPrefix(stripped, " ") {
					kind = chatReplyLineHeading
					text = strings.TrimSpace(stripped)
				}
			case strings.HasPrefix(text, "- ") || strings.HasPrefix(text, "* ") || strings.HasPrefix(text, "+ "):
				kind = chatReplyLineBullet
				text = strings.TrimSpace(text[2:])
			case strings.HasPrefix(text, "• "):
				kind = chatReplyLineBullet
				text = strings.TrimSpace(strings.TrimPrefix(text, "• "))
			case strings.HasPrefix(text, "**") && strings.HasSuffix(text, "**") && len(text) > 4 && !strings.Contains(text[2:len(text)-2], "**"):
				kind = chatReplyLineHeading
				text = strings.TrimSpace(text[2 : len(text)-2])
			case strings.HasPrefix(text, "> "):
				text = strings.TrimSpace(text[2:])
			}
		}
		text = oneLine(stripInlineMarkdown(text))
		if text == "" {
			continue
		}
		rem := maxRunes - totalRunes
		if r := []rune(text); len(r) > rem {
			if rem > 1 {
				text = strings.TrimSpace(string(r[:rem])) + " …"
			}
			truncated = true
			out = append(out, chatTimelineReplyLine{Kind: kind, Text: text})
			break
		}
		totalRunes += len([]rune(text))
		out = append(out, chatTimelineReplyLine{Kind: kind, Text: text})
	}
	if truncated && len(out) > 0 && !strings.HasSuffix(out[len(out)-1].Text, "…") {
		out[len(out)-1].Text += " …"
	}
	return out, truncated
}

func extractChatTurnMarkers(msgs []history.ChatMessage) []chatTurnMarker {
	var turns []chatTurnMarker
	var lengths []int
	var rawReplies []string
	idx := 0
	for _, m := range msgs {
		if m.Role == "user" {
			txt := oneLine(chatMessagePlainText(m))
			if txt == "" {
				continue
			}
			idx++
			preview := txt
			if r := []rune(preview); len(r) > 48 {
				preview = string(r[:48]) + "…"
			}
			title := txt
			if r := []rune(title); len(r) > 160 {
				title = string(r[:160]) + "…"
			}
			var atNano int64
			if m.Timestamp != nil && *m.Timestamp != 0 {
				atNano = time.UnixMilli(*m.Timestamp).UnixNano()
			}
			turns = append(turns, chatTurnMarker{
				Index:      idx,
				MsgID:      m.ID,
				Preview:    preview,
				Title:      title,
				AtUnixNano: atNano,
			})
			lengths = append(lengths, len(txt))
			rawReplies = append(rawReplies, "")
			continue
		}
		if len(turns) == 0 {
			continue
		}
		raw := strings.TrimSpace(chatMessagePlainText(m))
		if raw != "" {
			reply := oneLine(raw)
			lengths[len(lengths)-1] += len(reply)
			if rawReplies[len(rawReplies)-1] == "" {
				rawReplies[len(rawReplies)-1] = raw
			} else if len(rawReplies[len(rawReplies)-1]) < 480 {
				rawReplies[len(rawReplies)-1] += "\n" + raw
			}
			if turns[len(turns)-1].ReplyPreview == "" {
				if r := []rune(reply); len(r) > 84 {
					reply = string(r[:84]) + "…"
				}
				turns[len(turns)-1].ReplyPreview = reply
			}
		}
	}
	if len(turns) < chatTimelineMinTurns {
		return nil
	}
	var maxLog float64
	for _, n := range lengths {
		if l := math.Log1p(float64(max(n, 1))); l > maxLog {
			maxLog = l
		}
	}
	for i := range turns {
		if maxLog > 0 {
			turns[i].Weight = float32(math.Log1p(float64(max(lengths[i], 1))) / maxLog)
		}
		if rawReplies[i] != "" {
			turns[i].ReplyLines, turns[i].ReplyTruncated = extractChatReplyPreviewLines(rawReplies[i])
		}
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

func chatTimelineFingerprint(turns []chatTurnMarker) uint64 {
	h := fnv.New64a()
	var buf [8]byte
	writeU64 := func(v uint64) {
		binary.LittleEndian.PutUint64(buf[:], v)
		_, _ = h.Write(buf[:])
	}
	writeU64(uint64(len(turns)))
	for _, tm := range turns {
		writeU64(uint64(tm.Index))
		writeU64(uint64(len(tm.MsgID)))
		_, _ = h.Write([]byte(tm.MsgID))
		writeU64(uint64(len(tm.Title)))
		_, _ = h.Write([]byte(tm.Title))
		writeU64(uint64(len(tm.ReplyPreview)))
		_, _ = h.Write([]byte(tm.ReplyPreview))
		writeU64(uint64(len(tm.ReplyLines)))
		for _, rl := range tm.ReplyLines {
			writeU64(uint64(rl.Kind))
			writeU64(uint64(len(rl.Text)))
			_, _ = h.Write([]byte(rl.Text))
		}
		writeU64(uint64(tm.Weight * 1000))
		writeU64(uint64(tm.AtUnixNano))
	}
	return h.Sum64()
}

// chatTimelineAnimator 在零重排 Draw 通道中驱动全部刻度线的宽度与不透明度插值：
// 采用帧率无关指数阻尼（与 60/120Hz 屏幕刷新率解耦），全部刻度收敛后停止请求重绘（0 空闲开销）。
type chatTimelineAnimator struct {
	curW      []float32
	curA      []float32
	targetW   []float32
	targetA   []float32
	inited    bool
	animating bool
	lastNow   time.Time
}

func newChatTimelineAnimator(n int) *chatTimelineAnimator {
	return &chatTimelineAnimator{
		curW:    make([]float32, n),
		curA:    make([]float32, n),
		targetW: make([]float32, n),
		targetA: make([]float32, n),
	}
}

func (a *chatTimelineAnimator) setTarget(i int, w, alpha float32) {
	a.targetW[i] = w
	a.targetA[i] = alpha
	if !a.inited {
		a.curW[i] = w
		a.curA[i] = alpha
	}
}

func (a *chatTimelineAnimator) markReady() {
	a.inited = true
}

// step 将全部刻度推进到时刻 now，返回是否仍需在下一帧继续重绘。
func (a *chatTimelineAnimator) step(now time.Time, reduceMotion bool) bool {
	const (
		widthTau = 0.048 // 约 48ms 时间常数：33ms ~50%，100ms ~88%，160ms ~96%
		alphaTau = 0.045
		maxDt    = 0.05
		epsW     = 0.08
		epsA     = 0.004
	)
	var dt float64
	if !a.animating || a.lastNow.IsZero() {
		// 刚从静止唤醒的首帧仅锚定起点时间戳，后续帧按真实帧间隔推进，保证 60/120Hz 曲线完全一致。
		dt = 0
	} else {
		dt = now.Sub(a.lastNow).Seconds()
		if dt < 0 {
			dt = 0
		} else if dt > maxDt {
			dt = maxDt
		}
	}
	a.lastNow = now

	kw := float32(1 - math.Exp(-dt/widthTau))
	ka := float32(1 - math.Exp(-dt/alphaTau))
	moving := false
	for i := range a.curW {
		tw, ta := a.targetW[i], a.targetA[i]
		if reduceMotion {
			a.curW[i] = tw
		} else if a.curW[i] != tw {
			nextW := a.curW[i] + (tw-a.curW[i])*kw
			if math.Abs(float64(tw-nextW)) < epsW {
				a.curW[i] = tw
			} else {
				a.curW[i] = nextW
				moving = true
			}
		}
		if a.curA[i] != ta {
			nextA := a.curA[i] + (ta-a.curA[i])*ka
			if math.Abs(float64(ta-nextA)) < epsA {
				a.curA[i] = ta
			} else {
				a.curA[i] = nextA
				moving = true
			}
		}
	}
	a.animating = moving
	return moving
}

func (a *app) chatTimelineRail(c *ui.Context, cv *sessionCardView, rightmost bool) {
	type railKey struct {
		count  int
		sig    uint64
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() railKey {
		cv.trackView(a)
		k := railKey{
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
		msgs := cv.chatMessages()
		if len(msgs) == 0 {
			return k
		}
		turns := extractChatTurnMarkers(msgs)
		k.count = len(turns)
		if k.count >= chatTimelineMinTurns {
			k.sig = chatTimelineFingerprint(turns)
		}
		return k
	}, func(k railKey) {
		allMsgs := cv.chatMessages()
		if k.count < chatTimelineMinTurns || len(allMsgs) == 0 {
			return
		}
		turns := extractChatTurnMarkers(allMsgs)
		if len(turns) < chatTimelineMinTurns {
			return
		}
		// 构造全量消息用户轮次顺序，将视口可见区间 [firstID, lastID] 映射到当前刻度集合。
		turnPos := make(map[string]int, len(allMsgs)/2)
		turnOrder := 0
		for _, msg := range allMsgs {
			if msg.Role == "user" && oneLine(chatMessagePlainText(msg)) != "" {
				turnOrder++
				turnPos[msg.ID] = turnOrder
			}
		}
		nearestSamplePos := func(targetIdx int) int {
			if targetIdx <= 0 || len(turns) == 0 {
				return -1
			}
			bestPos := 0
			bestDist := absInt(turns[0].Index - targetIdx)
			for i := 1; i < len(turns); i++ {
				if d := absInt(turns[i].Index - targetIdx); d < bestDist {
					bestDist = d
					bestPos = i
				}
			}
			return bestPos
		}
		resolveViewportBounds := func(r chatVisibleTurnRange, activeFallback string) (visFirst, visLast, nearFirst, nearLast int) {
			if r.firstID == "" && r.lastID == "" && activeFallback != "" {
				r = chatVisibleTurnRange{firstID: activeFallback, lastID: activeFallback}
			}
			visFirst = turnPos[r.firstID]
			visLast = turnPos[r.lastID]
			if visFirst == 0 && visLast == 0 {
				return 0, 0, -1, -1
			}
			if visFirst == 0 {
				visFirst = visLast
			}
			if visLast == 0 {
				visLast = visFirst
			}
			if visFirst > visLast {
				visFirst, visLast = visLast, visFirst
			}
			return visFirst, visLast, nearestSamplePos(visFirst), nearestSamplePos(visLast)
		}

		dark := k.theme == nil || k.theme.Dark
		m := L()
		hovTurnSig := ui.NewSignal(-1)
		anim := newChatTimelineAnimator(len(turns))

		syncTargets := func(hi int, r chatVisibleTurnRange, activeFallback string) {
			railHov := hi >= 0
			var visFirst, visLast, nearFirst, nearLast int
			if !railHov {
				visFirst, visLast, nearFirst, nearLast = resolveViewportBounds(r, activeFallback)
			}
			for i, tm := range turns {
				inView := false
				if !railHov && visFirst > 0 {
					inView = (tm.Index >= visFirst && tm.Index <= visLast) || i == nearFirst || i == nearLast
				}
				w := chatTimelineTickWidth(i, hi, tm.Weight)
				alpha := chatTimelineTickAlpha(dark, hi == i, railHov, inView)
				anim.setTarget(i, w, alpha)
			}
			anim.markReady()
		}

		// 首帧预置初始静态目标，确保首次绘制无多余入场跳变。
		var initRange chatVisibleTurnRange
		if cv.visibleTurnsSig != nil {
			initRange = cv.visibleTurnsSig.Peek()
		}
		initActive := ""
		if cv.activeTurnSig != nil {
			initActive = cv.activeTurnSig.Peek()
		}
		syncTargets(-1, initRange, initActive)

		var anchorEl ui.Element

		ui.Row().Key("chat-timeline-rail-wrap").Style(
			style.Position(style.Absolute),
			style.Right(func() float32 {
				a.sigs.track()
				right := float32(findBarRight - sessionColGap)
				if rightmost {
					if shown := a.rightPanelShown(); shown > 0 {
						right += shown * (panelWidth + sessionColGap)
					}
				}
				return right
			}),
			style.Top(func() float32 {
				if cv.readOnly {
					return 16
				}
				a.sigs.track()
				if a.state.SessionButtonsHidden {
					return 16
				}
				return chatTimelineRailTop
			}),
			style.Bottom(chatTimelineRailBottom),
			style.Align(style.Center),
		).PassThrough(true).Children(func() {
			// 右对齐无边框细线导轨：单画布零重排自绘全部刻度线的波浪宽与明暗过渡，
			// 上层叠放无子节点透明热区按钮保留无障碍与点击跳转能力。
			ui.ScrollView().Key("chat-timeline-rail").Style(
				style.MaxHeight(style.Percent(100)),
			).Scrollbars(false).Children(func() {
				railCol := ui.Column().Style(
					style.Width(chatTimelineRailHitWidth),
					style.Padding(chatTimelineRailPadY, 0),
					style.Align(style.End),
					style.Cursor(style.CursorPointer),
				)
				railCol.Draw(func(p *ui.Painter, r ui.Rect) {
					if anim.step(p.Now(), p.ReduceMotion()) {
						p.RepaintNext()
					}
					tickR := float32(chatTimelineTickHeight) / 2
					rightEdge := r.X + r.W
					topOff := r.Y + chatTimelineRailPadY + (chatTimelineTickPitch-chatTimelineTickHeight)/2
					for i, w := range anim.curW {
						rect := ui.Rect{
							X: rightEdge - w,
							Y: topOff + float32(i)*chatTimelineTickPitch,
							W: w,
							H: chatTimelineTickHeight,
						}
						p.Fill(rect, chatTimelineTickColorAlpha(anim.curA[i]), tickR)
					}
				})
				railCol.OnPointerMove(func(_, y float32) {
					idx := chatTimelinePointerIndex(y, len(turns))
					if idx >= 0 && hovTurnSig.Peek() != idx {
						hovTurnSig.Set(idx)
					}
				})
				railCol.OnHover(func(in bool) {
					if !in && hovTurnSig.Peek() != -1 {
						hovTurnSig.Set(-1)
					}
				})
				railCol.Children(func() {
					// 单一隐形定位锚点：跟随当前悬停刻度垂直移动，供复用式 AttachTo 浮层精准居中对齐。
					anchorEl = ui.Box().Style(
						style.Position(style.Absolute),
						style.Right(0),
						style.Width(chatTimelineRailHitWidth),
						style.Height(chatTimelineTickPitch),
						style.Top(func() float32 {
							hi := hovTurnSig.Get()
							if hi < 0 {
								hi = 0
							}
							return chatTimelineRailPadY + float32(hi)*chatTimelineTickPitch
						}),
					).PassThrough(true)

					for ti, turn := range turns {
						idx := ti
						tm := turn
						label := m.ChatTimelineTurnLabel(tm.Index, tm.Preview)
						hit := ui.Box().Key("turn-dot-"+tm.MsgID).Style(
							style.Width(style.Fill),
							style.Height(chatTimelineTickPitch),
						).Role(ui.RoleButton).Label(label)
						hit.OnHover(func(in bool) {
							if in && hovTurnSig.Peek() != idx {
								hovTurnSig.Set(idx)
							}
						})
						hit.OnClick(func() {
							a.jumpToChatTurn(cv, tm.MsgID)
						})
					}
				})

				// 单一 Watch 聚合监听悬停下标与视口轮次区间：状态变化时只触发 railCol 局部重绘，零样式重算、零布局。
				type railDrawInput struct {
					hov    int
					vis    chatVisibleTurnRange
					active string
				}
				ui.Watch(func() railDrawInput {
					var vis chatVisibleTurnRange
					if cv.visibleTurnsSig != nil {
						vis = cv.visibleTurnsSig.Get()
					}
					active := ""
					if cv.activeTurnSig != nil {
						active = cv.activeTurnSig.Get()
					}
					return railDrawInput{hov: hovTurnSig.Get(), vis: vis, active: active}
				}, func(in, _ railDrawInput) {
					syncTargets(in.hov, in.vis, in.active)
					if railCol.Valid() {
						railCol.Repaint()
					}
				})
			})

			// 悬停预览浮卡：整个悬停期内复用单一 AttachTo Layer，仅随锚点垂直定位并切换内容，零 Layer 抖动重建。
			ui.Show(func() bool {
				return hovTurnSig.Get() >= 0
			}, func() {
				if !anchorEl.Valid() {
					return
				}
				ui.AttachTo(anchorEl, ui.Placement{
					Side:       ui.SideLeft,
					Align:      style.Center,
					Offset:     chatTimelinePreviewOffset,
					EdgeMargin: 12,
				}, func(panel ui.Element) {
					chatTimelinePreviewSurface(panel, true).Key("chat-timeline-preview").Style(
						style.Width(sz(chatTimelinePreviewWidth)),
						style.MaxWidth(sz(chatTimelinePreviewWidth)),
						style.Padding(12, 16),
					).PassThrough(true)
					panel.Children(func() {
						ui.DynamicOn(func() int {
							return hovTurnSig.Get()
						}, func(hi int) {
							if hi < 0 || hi >= len(turns) {
								return
							}
							tm := turns[hi]
							ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
								title := cmp.Or(tm.Title, tm.Preview)
								ui.Text(title).Style(
									style.FontSize(fsBody),
									style.FontWeight(style.Weight(fwMedium)),
									style.TextColor(style.Palette.Text),
									style.SingleLine(true),
									style.LineHeight(1.38),
								)
								if len(tm.ReplyLines) > 0 {
									ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
										singleBlock := len(tm.ReplyLines) == 1
										for li, rl := range tm.ReplyLines {
											maxLines := 2
											if singleBlock {
												maxLines = 3
											} else if li == 0 {
												maxLines = 2
											}
											switch rl.Kind {
											case chatReplyLineHeading:
												ui.Text(rl.Text).Style(
													style.FontSize(fsBody),
													style.FontWeight(style.Weight(fwMedium)),
													style.TextColor(style.Palette.TextMuted),
													style.MaxLines(1),
													style.LineHeight(1.42),
												)
											case chatReplyLineBullet:
												ui.Row().Style(
													style.Width(style.Fill),
													style.Padding(0, 0, 0, 6),
													style.Gap(6),
													style.Align(style.Start),
												).Children(func() {
													ui.Text("•").Style(
														style.FontSize(fsBody),
														style.TextColor(style.Palette.TextMuted),
														style.LineHeight(1.42),
														style.NoShrink(true),
													)
													ui.Text(rl.Text).Style(
														style.FontSize(fsBody),
														style.TextColor(style.Palette.TextMuted),
														style.MaxLines(maxLines),
														style.LineHeight(1.42),
														style.Grow(1),
														style.Shrink(1),
														style.MinWidth(0),
													)
												})
											default:
												ui.Text(rl.Text).Style(
													style.FontSize(fsBody),
													style.TextColor(style.Palette.TextMuted),
													style.MaxLines(maxLines),
													style.LineHeight(1.42),
												)
											}
										}
									})
								}
							})
						})
					})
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
				cv.notifyDirty(a)
			}
		})
	}
	cv.notifyDirty(a)
}

// chatHasPendingPermissions 报告当前终端是否存在由结构化审批卡承接的挂起权限。
func (cv *sessionCardView) chatHasPendingPermissions() bool {
	return cv.usingChatStore() && len(cv.store.State().Permissions) > 0
}

// clearOverlayTimers 清理瞬时定时器、预览弹窗与审批态，保留 todoCollapsed / todoLastSig 供切标签返回时平滑接续。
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
	cv.stopWorkingHandoffActive()
	cv.stopTodoAutoHide()
	cv.closeLightbox()
	cv.copiedKey = ""
	if cv.copiedSig != nil {
		cv.copiedSig.Set("")
	}
	cv.flashMsgID = ""
	cv.pendingScrollMsgID = ""
	cv.pendingScrollRowID = ""
	cv.permBusy = nil
	cv.permErr = nil
	cv.permExpanded = nil
	cv.permFeedback = ""
	cv.permFocusID = ""
	cv.permFocusIdx = 0
	cv.termPeekOpen = false
	cv.termPeekLoading = false
	cv.termPeekLines = nil
	cv.termPeekErr = ""
	cv.termPeekSeq++
	if cv.termPeekOpenSig != nil {
		cv.termPeekOpenSig.Set(false)
	}
	cv.bumpTermPeek()
}

// resetTodoState 在彻底释放视图或切换会话时重置 Todo 折叠态。
func (cv *sessionCardView) resetTodoState() {
	cv.stopTodoAutoHide()
	cv.todoSeen = false
	cv.todoAllDone = false
	cv.todoCollapsed = true
	cv.todoLastSig = 0
	cv.todoDismissedSig = 0
	cv.todoAutoHideSig = 0
}

// resetBGTasksState 在彻底释放视图或切换会话时重置后台任务栏折叠态。
func (cv *sessionCardView) resetBGTasksState() {
	cv.bgTasksSeen = false
	cv.bgTasksAllDone = false
	cv.bgTasksCollapsed = true
	cv.bgTasksLastSig = 0
	cv.bgTasksDismissedSig = 0
}

// cancelAllChatTimers 在释放视图时收尾 Composer 与覆盖层全部定时器。
func (cv *sessionCardView) cancelAllChatTimers() {
	cv.cancelComposerTimers()
	cv.clearOverlayTimers()
	cv.queueThumbs = nil
	cv.queueThumbPending = nil
	cv.queueBusy = nil
	cv.resetTodoState()
	cv.resetBGTasksState()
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
