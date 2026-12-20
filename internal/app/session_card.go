package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
)

var (
	// cardPollInterval 是 B 面可见且会话活跃时的后台节流刷新周期，测试可按需调短。
	cardPollInterval = 1500 * time.Millisecond
	// cardSubmitEnterDelay 匹配 daemon.terminalSend：文本粘贴与回车提交分批发送，防止 TUI 把回车吞进粘贴块。
	cardSubmitEnterDelay = 120 * time.Millisecond
	// cardRecentSendWindow 是用户在 B 面刚发消息后的积极轮询窗口，即使状态尚未切到 working 也及时拉取首条回显。
	cardRecentSendWindow = 15 * time.Second
)

// sessionCardView 持有单个活跃 Agent 终端的 B 面结构化卡片流运行时状态与缓存。
type sessionCardView struct {
	termID   string
	req      uint64
	cancel   context.CancelFunc
	pollStop func()
	polling  bool
	visible  bool
	loading  bool
	err      string
	notFound bool

	sessionID       string
	transcriptPath  string
	historyGen      uint64
	lastStatus      string
	lastFetch       time.Time
	lastFingerprint string
	recentSendAt    time.Time

	detail *historyDetail
	tools  bool
	scroll *ui.ScrollState
	listEl *ui.ListElement[cardTranscriptRow, cardTranscriptKey]

	draft    string
	draftSig *ui.Signal[string]
}

type cardTranscriptKey struct {
	seq     int
	isTools bool
}

// cardTranscriptRow 是 B 面虚拟列表的可比较行快照：全部字段均支持值相等比较，
// 增量刷新时历史消息行无需重建，仅新增或变化的行按需更新。
type cardTranscriptRow struct {
	seq           int
	isTools       bool
	role          string
	text          string
	atUnixNano    int64
	child         string
	childPath     string
	toolCount     int
	toolSubagents int
	expanded      bool
	opened        bool
	agent         string
	sessionKey    string
	imageReq      uint64
	mdSize        float32
	theme         *ui.Theme
	locale        string
}

type cardBodyKind uint8

const (
	cardBodyLoading cardBodyKind = iota
	cardBodyWaiting
	cardBodyError
	cardBodyList
)

// canFlipCardMode 报告终端是否支持 A 面（PTY）↔ B 面（结构化卡片流）双面翻转。
func canFlipCardMode(t *terminalInfo) bool {
	return t != nil && t.Agent != "" && !t.Parked && !t.Lost
}

// isCardMode 报告指定终端当前是否处于 B 面结构化卡片流。
func (a *app) isCardMode(termID string) bool {
	if a == nil || termID == "" || !a.cardMode[termID] {
		return false
	}
	_, t := a.findTerminal(termID)
	return canFlipCardMode(t)
}

func (a *app) ensureCardView(termID string) *sessionCardView {
	if a.cardViews == nil {
		a.cardViews = map[string]*sessionCardView{}
	}
	cv := a.cardViews[termID]
	if cv == nil {
		cv = &sessionCardView{
			termID:   termID,
			scroll:   ui.NewScrollState(),
			draftSig: ui.NewSignal(""),
		}
		a.cardViews[termID] = cv
	}
	if cv.scroll == nil {
		cv.scroll = ui.NewScrollState()
	}
	if cv.draftSig == nil {
		cv.draftSig = ui.NewSignal(cv.draft)
	}
	return cv
}

// focusedPaneTerminal 返回当前焦点分栏格正在显示的终端；分栏未同步时回退到工作区当前终端。
func (a *app) focusedPaneTerminal(w *workspace) *terminalInfo {
	if w == nil {
		return nil
	}
	if a.pane >= 0 && a.pane < len(a.cols) {
		active := a.cols[a.pane].active
		if isTermKey(active) {
			if tw, t := a.findTerminal(active); tw != nil && tw.ID == w.ID {
				return t
			}
		}
		if active != "" {
			return nil
		}
	}
	return a.currentTerminal(w)
}

// toggleActiveCardMode 响应全局快捷键 ⇧⌘J，切换当前焦点工作区激活 Agent 终端的 A/B 视图面。
func (a *app) toggleActiveCardMode() {
	if a.selected == previewBoardID || isBoard(a.selected) || isDiscKey(a.selected) {
		return
	}
	w := a.workspace(a.selected)
	if w == nil || a.parkedPreviewFocused(w) {
		return
	}
	term := a.focusedPaneTerminal(w)
	if !canFlipCardMode(term) {
		return
	}
	a.toggleCardMode(term.ID)
}

// toggleCardMode 在指定 Agent 终端的 A 面（PTY）与 B 面（结构化卡片流）之间切换。
func (a *app) toggleCardMode(termID string) {
	a.setCardMode(termID, !a.isCardMode(termID))
}

// setCardMode 显式设置终端的 B 面卡片流开关；不销毁或重启底层 PTY 进程与 termView。
func (a *app) setCardMode(termID string, on bool) {
	if termID == "" {
		return
	}
	if on {
		_, term := a.findTerminal(termID)
		if !canFlipCardMode(term) {
			return
		}
		if a.cardMode == nil {
			a.cardMode = map[string]bool{}
		}
		if a.cardMode[termID] {
			return
		}
		a.cardMode[termID] = true
		cv := a.ensureCardView(termID)
		cv.err = ""
		a.markCardModeDirty()
		return
	}
	if !a.cardMode[termID] {
		return
	}
	delete(a.cardMode, termID)
	a.releaseCardViewData(termID)
	a.focusTerm = true
	a.markCardModeDirty()
}

// releaseCardViewData 停止指定终端的 B 面轮询、取消在途请求并释放详情与图片缓存。
func (a *app) releaseCardViewData(termID string) {
	cv := a.cardViews[termID]
	if cv == nil {
		return
	}
	if cv.pollStop != nil {
		cv.pollStop()
		cv.pollStop = nil
	}
	cv.polling = false
	cv.visible = false
	if cv.cancel != nil {
		cv.cancel()
		cv.cancel = nil
	}
	cv.req++
	cv.loading = false
	cv.detail.closeImages()
	cv.detail = nil
	cv.listEl = nil
	cv.lastFingerprint = ""
}

// pauseCardView 在切走标签/分栏时暂停后台轮询并释放图片缓存，同时保留 cardMode 记忆状态。
func (a *app) pauseCardView(termID string) {
	a.releaseCardViewData(termID)
}

// dropCardView 在终端关闭或失效时彻底清理 B 面状态、轮询与图片缓存。
func (a *app) dropCardView(termID string) {
	hadMode := a.cardMode[termID]
	delete(a.cardMode, termID)
	a.releaseCardViewData(termID)
	delete(a.cardViews, termID)
	if hadMode {
		a.markCardModeDirty()
	}
}

// pruneCardViews 在终端列表同步后清理已关闭、休眠、丢失或已退回纯 shell 的 B 面记录。
func (a *app) pruneCardViews() {
	for id := range a.cardMode {
		if _, t := a.findTerminal(id); !canFlipCardMode(t) {
			a.dropCardView(id)
		}
	}
	for id := range a.cardViews {
		if _, t := a.findTerminal(id); !canFlipCardMode(t) {
			a.dropCardView(id)
		}
	}
}

// closeAllCardViews 在切换目标主机时取消全部 B 面轮询并释放图片缓存。
func (a *app) closeAllCardViews() {
	for id := range a.cardViews {
		a.releaseCardViewData(id)
	}
	if len(a.cardMode) > 0 {
		a.markCardModeDirty()
		a.markCardViewDirty()
	}
}

// cardFlipButton 渲染第 i 格标签栏右侧的 A/B 面翻转按钮（Agent 终端可切换，纯 shell 优雅禁用）。
func (a *app) cardFlipButton(w *workspace, i int, previewing bool) {
	if previewing || w == nil || i < 0 || i >= len(a.cols) {
		return
	}
	active := a.cols[i].active
	if !isTermKey(active) {
		return
	}
	_, term := a.findTerminal(active)
	if term == nil || term.Parked || term.Lost {
		return
	}
	wsID := w.ID
	termID := term.ID
	isAgent := term.Agent != ""
	c := ui.Current()
	type flipBtnKey struct {
		termID  string
		isAgent bool
		on      bool
		hk      string
		theme   *ui.Theme
		locale  string
	}
	ui.DynamicOn(func() flipBtnKey {
		a.sigs.cardModeSig().Get()
		return flipBtnKey{
			termID:  termID,
			isAgent: isAgent,
			on:      isAgent && a.isCardMode(termID),
			hk:      a.keyText("toggleCardView"),
			theme:   currentTheme(c),
			locale:  c.Locale(),
		}
	}, func(k flipBtnKey) {
		m := L()
		if !k.isAgent {
			b := iconButton(iconCardView, m.CardFlipShellDisabled())
			b.Key("card-flip:" + k.termID).Disabled(true).Style(style.Disabled(style.Opacity(0.4)))
			return
		}
		tip := a.withKey(m.CardFlipToCards(), "toggleCardView")
		if k.on {
			tip = a.withKey(m.CardFlipToTerminal(), "toggleCardView")
		}
		b := toggleIconBox("card-flip:"+k.termID, iconCardView, tip, k.on, buttonBox(), iconSize, rControl)
		b.OnClick(func() {
			if curW := a.workspace(wsID); curW != nil && len(a.cols) >= 2 && i != a.pane {
				a.focusColumn(curW, i, false)
			}
			a.toggleCardMode(k.termID)
		})
	})
}

// sessionCardPane 渲染单个活跃 Agent 终端的 B 面结构化卡片流：
// 顶部状态与快捷控制栏 + 中部增量刷新卡片流 + 底部快捷续发输入栏。
func (a *app) sessionCardPane(wsID string, paneIdx int, termID string) {
	c := ui.Current()
	cv := a.ensureCardView(termID)
	cv.visible = true
	a.cardOpen.Add(1)
	ui.OnCleanup(func() {
		a.cardOpen.Add(-1)
		a.pauseCardView(termID)
	})

	// 挂载后立刻拉取一次并启动节流轮询；daemon.HistoryGen 或终端会话元数据更新时及时跟进。
	a.fetchSessionCard(termID, cv.detail != nil)
	a.scheduleCardPoll(termID)
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		if !cv.visible || !a.isCardMode(termID) {
			return
		}
		if a.cardPollNeeded(cv, false) {
			a.fetchSessionCard(termID, cv.detail != nil)
		}
		a.scheduleCardPoll(termID)
	})

	box := ui.Column().Key("session-card:"+termID).Style(
		style.Grow(1),
		style.MinHeight(0),
		style.Background(func() style.Color {
			_, p := curPalette()
			return p.card
		}),
	).Focusable().FocusRing(false)
	box.Children(func() {
		a.cardHeader(wsID, termID, cv)
		hline()
		a.cardTranscriptBody(c, termID, cv)
		a.cardWaitingBanner(termID)
		hline()
		a.cardComposer(c, termID, cv)
	})
	if paneIdx == a.pane {
		box.AutoFocus()
	}
}

// cardHeader 绘制 B 面顶部状态栏：Agent 图标、标题、状态与本轮耗时、工具开关与返回终端主按钮。
func (a *app) cardHeader(wsID, termID string, cv *sessionCardView) {
	c := ui.Current()
	type headerKey struct {
		agent          string
		title          string
		status         string
		running        bool
		turnStarted    int64
		turnDurationMs int64
		tools          bool
		hk             string
		theme          *ui.Theme
		locale         string
	}
	ui.DynamicOn(func() headerKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		_, t := a.findTerminal(termID)
		k := headerKey{
			tools:  cv.tools,
			hk:     a.keyText("toggleCardView"),
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
		if t == nil {
			return k
		}
		k.agent = t.Agent
		k.running = t.Running
		k.status = a.cardDisplayStatus(*t)
		name, detail := a.terminalDisplay(L(), *t)
		k.title = oneLine(cmp.Or(detail, name, agentTitle(t.Agent)))
		if cv.detail != nil && cv.detail.Session.Title != "" && (k.title == "" || strings.EqualFold(k.title, agentTitle(t.Agent))) {
			k.title = oneLine(cv.detail.Session.Title)
		}
		if t.TurnStartedAt != nil {
			k.turnStarted = t.TurnStartedAt.UnixNano()
		}
		k.turnDurationMs = t.TurnDurationMs
		return k
	}, func(k headerKey) {
		_, p := curPalette()
		m := L()
		_, liveTerm := a.findTerminal(termID)
		if liveTerm == nil {
			return
		}
		ui.Row().Key("card-header").Style(
			style.Background(p.card),
			style.Padding(8, cardPad),
			style.Gap(8),
			style.Align(style.Center),
			style.NoShrink(true),
		).Children(func() {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				agentTile(liveTerm.Agent, iconSize)
				if k.title != "" {
					bodyText(k.title, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1), style.MinWidth(0)).Tooltip(k.title)
				}
				a.cardStatusChip(*liveTerm, k.status)
				a.sessionTurnTrailing(*liveTerm, a.sessionStatus(*liveTerm))
			})
			ui.Row().Style(style.Gap(12), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				toolsSig := ui.NewSignal(cv.tools)
				ui.Watch(toolsSig.Get, func(on, _ bool) {
					if cv.tools == on {
						return
					}
					cv.tools = on
					if cv.listEl != nil && cv.listEl.Valid() {
						cv.listEl.HoldPlace()
					}
					a.markCardViewDirty()
				})
				ui.Checkbox(toolsSig, m.HistoryShowToolCalls())
				backLabel := a.withKey(m.CardFlipToTerminal(), "toggleCardView")
				pressable(compactAccentButton(backLabel)).Key("card-back-terminal").Tooltip(backLabel).OnClick(func() {
					a.setCardMode(termID, false)
				})
			})
		})
	})
}

func (a *app) cardDisplayStatus(term terminalInfo) string {
	if !term.Running {
		return "exited"
	}
	if st := a.sessionStatus(term); st != "" {
		return st
	}
	if term.AgentState != nil && term.AgentState.Status != "" {
		return term.AgentState.Status
	}
	return agent.StatusIdle
}

func (a *app) cardStatusChip(term terminalInfo, status string) {
	_, p := curPalette()
	m := L()
	var label string
	var col style.Color
	switch status {
	case agent.StatusWorking:
		label, col = m.CardStatusWorking(), style.Palette.Accent
	case agent.StatusWaiting:
		label, col = m.TermPending(), p.honey
	case statusTasks:
		label, col = m.CardStatusWaitingTasks(), style.Palette.TextMuted
	case statusBackground:
		label, col = m.CardStatusBackground(), style.Palette.TextMuted
	case "exited":
		label, col = m.CardStatusExited(), style.Palette.TextMuted
	default:
		label, col = m.CardStatusDone(), p.sage
	}
	ui.Row().Key("card-status").Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		if st := a.sessionStatus(term); st != "" {
			a.statusIcon("card:"+term.ID, st, smallIcon())
		} else if status == "exited" {
			styledIcon(iconHexLost, smallIcon(), style.Palette.TextMuted)
		} else {
			styledIcon(iconHexOutline, smallIcon(), p.sage)
		}
		smallText(label, col, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
	})
}

// cardTranscriptBody 渲染中部结构化卡片流：
// 列表挂载后由局部 cardViewSig 增量驱动行变化，零整树重建且不抢占用户滚动位置。
func (a *app) cardTranscriptBody(c *ui.Context, termID string, cv *sessionCardView) {
	type bodyModeKey struct {
		kind   cardBodyKind
		errMsg string
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() bodyModeKey {
		a.sigs.cardViewSig().Get()
		k := bodyModeKey{
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
		switch {
		case cv.detail == nil && cv.loading:
			k.kind = cardBodyLoading
		case cv.detail == nil && cv.err != "":
			k.kind = cardBodyError
			k.errMsg = cv.err
		case cv.detail == nil || len(cv.detail.Messages) == 0:
			k.kind = cardBodyWaiting
		default:
			k.kind = cardBodyList
		}
		return k
	}, func(k bodyModeKey) {
		_, p := curPalette()
		m := L()
		pane := ui.Box().Key("card-body").Style(style.Grow(1), style.MinHeight(0), style.Background(p.card), style.Overflow(style.Clip))
		switch k.kind {
		case cardBodyLoading:
			pane.Style(style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				posseLoader(tileLarge(), style.Palette.Accent, reduceMotion(c))
			})
		case cardBodyWaiting:
			pane.Children(func() {
				ui.Column().Style(style.Grow(1), style.MinHeight(0)).Children(func() {
					a.historyEmpty(m.CardWaitingSessionTitle(), m.CardWaitingSessionBody())
				})
			})
		case cardBodyError:
			pane.Children(func() {
				ui.Column().Style(style.Padding(24, 20), style.Gap(12), style.Align(style.Start)).Children(func() {
					bodyText(m.CardRefreshFailed(k.errMsg), style.FontWeight(style.Weight(fwMedium)))
					pressable(textButton(m.CommonRetry())).OnClick(func() {
						cv.err = ""
						a.fetchSessionCard(termID, false)
					})
				})
			})
		case cardBodyList:
			pane.Children(func() {
				a.cardTranscriptList(c, cv)
			})
		}
	})
}

func (a *app) cardTranscriptList(c *ui.Context, cv *sessionCardView) {
	_, p := curPalette()
	rowsFn := func() []cardTranscriptRow {
		a.sigs.cardViewSig().Get()
		th := currentTheme(c)
		loc := c.Locale()
		return a.buildCardTranscriptRows(cv, th, loc)
	}
	list := ui.List(rowsFn, func(it cardTranscriptRow) cardTranscriptKey {
		return cardTranscriptKey{seq: it.seq, isTools: it.isTools}
	}, func(it cardTranscriptRow, _ ui.ListRow) {
		d := cv.detail
		if d == nil {
			return
		}
		if it.isTools {
			run := findTranscriptRun(d, it.seq, it.role)
			if len(run) == 0 {
				return
			}
			if it.role == "reasoning" {
				a.thinkRun(d, run, it.expanded)
			} else {
				a.toolRun(d, run, it.expanded)
			}
			return
		}
		var at time.Time
		if it.atUnixNano != 0 {
			at = time.Unix(0, it.atUnixNano)
		}
		msg := history.Message{
			Seq:       it.seq,
			Role:      it.role,
			Text:      it.text,
			At:        at,
			Child:     it.child,
			ChildPath: it.childPath,
		}
		a.messageViewOf(d, d.Session, msg, nil, false, it.imageReq)
	}).Style(
		style.Width(style.Fill),
		style.Height(style.Fill),
		style.Padding(cardPad-8, 0, 32, 0),
		style.Gap(6),
	)
	list.FollowEnd()
	list.TrackScroll(cv.scroll)
	fadeEdges(list.Element, cv.scroll, p.card)
	cv.listEl = list
	ui.OnCleanup(func() {
		if cv.listEl == list {
			cv.listEl = nil
		}
	})

	// 用户手动上滚回看旧消息时浮出「回到底部」胶囊，一键恢复贴底跟随。
	ui.Show(func() bool { return !list.AtEnd() }, func() {
		ui.Row().Key("card-jump-wrap").Style(
			style.Position(style.Absolute),
			style.Bottom(12),
			style.Right(cardPad),
		).Children(func() {
			btn := pressable(compactTintButton(L().CardJumpLatest())).Key("card-jump-latest")
			elevFloat(btn)
			btn.OnClick(func() {
				list.ScrollToEnd()
			})
		})
	})
}

func (a *app) buildCardTranscriptRows(cv *sessionCardView, th *ui.Theme, loc string) []cardTranscriptRow {
	d := cv.detail
	if d == nil {
		return nil
	}
	items := d.visible(cv.tools, -1)
	if len(items) == 0 {
		return nil
	}
	sKey := sessionKey(d.Session)
	mdSz := a.mdSize()
	rows := make([]cardTranscriptRow, 0, len(items))
	for i, it := range items {
		if it.tools != nil {
			expanded := i+1 < len(items) && items[i+1].tools == nil && items[i+1].msg.Seq == it.tools[0].Seq
			subCount := 0
			for _, tm := range it.tools {
				if tm.ChildPath != "" {
					subCount++
				}
			}
			rows = append(rows, cardTranscriptRow{
				seq:           it.msg.Seq,
				isTools:       true,
				role:          it.msg.Role,
				toolCount:     len(it.tools),
				toolSubagents: subCount,
				expanded:      expanded,
				opened:        d.opened[it.msg.Seq],
				agent:         d.Session.Agent,
				sessionKey:    sKey,
				imageReq:      d.imageReq,
				mdSize:        mdSz,
				theme:         th,
				locale:        loc,
			})
			continue
		}
		var atNano int64
		if !it.msg.At.IsZero() {
			atNano = it.msg.At.UnixNano()
		}
		rows = append(rows, cardTranscriptRow{
			seq:        it.msg.Seq,
			isTools:    false,
			role:       it.msg.Role,
			text:       it.msg.Text,
			atUnixNano: atNano,
			child:      it.msg.Child,
			childPath:  it.msg.ChildPath,
			agent:      d.Session.Agent,
			sessionKey: sKey,
			imageReq:   d.imageReq,
			mdSize:     mdSz,
			theme:      th,
			locale:     loc,
		})
	}
	return rows
}

func findTranscriptRun(d *historyDetail, startSeq int, role string) []history.Message {
	if d == nil {
		return nil
	}
	idx := slices.IndexFunc(d.Messages, func(m history.Message) bool {
		return m.Seq == startSeq && m.Role == role
	})
	if idx < 0 {
		return nil
	}
	end := idx + 1
	for end < len(d.Messages) && d.Messages[end].Role == role {
		end++
	}
	return d.Messages[idx:end]
}

// cardWaitingBanner 在 Agent 等待确认或交互输入时展示提示条，支持一键切回 PTY 终端处理。
func (a *app) cardWaitingBanner(termID string) {
	c := ui.Current()
	type waitKey struct {
		waiting bool
		msg     string
		theme   *ui.Theme
		locale  string
	}
	ui.DynamicOn(func() waitKey {
		a.sigs.track()
		_, t := a.findTerminal(termID)
		k := waitKey{
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
		if t != nil && t.Running && t.AgentState != nil && t.AgentState.Status == agent.StatusWaiting {
			k.waiting = true
			k.msg = oneLine(t.AgentState.Message)
		}
		return k
	}, func(k waitKey) {
		if !k.waiting {
			return
		}
		t, p := curPalette()
		m := L()
		msg := cmp.Or(k.msg, m.CardWaitingNotice())
		hline()
		ui.Row().Key("card-waiting-banner").Style(
			style.Background(soft(t, p.honey)),
			style.Padding(8, cardPad),
			style.Gap(8),
			style.Align(style.Center),
			style.NoShrink(true),
		).Children(func() {
			styledIcon(iconHexAlert, smallIcon(), p.honey)
			smallText(msg, style.Palette.Text, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Tooltip(msg)
			pressable(compactTintButton(m.CardHandleInTerminal())).Key("card-handle-terminal").OnClick(func() {
				a.setCardMode(termID, false)
			})
		})
	})
}

// cardComposer 渲染底部快捷续发输入栏：独立于卡片流信号，刷新消息时不打断焦点与输入法。
func (a *app) cardComposer(c *ui.Context, termID string, cv *sessionCardView) {
	type composerKey struct {
		running  bool
		writable bool
		theme    *ui.Theme
		locale   string
	}
	ui.DynamicOn(func() composerKey {
		a.sigs.track()
		_, t := a.findTerminal(termID)
		running := t != nil && t.Running
		writable := a.request().canWrite()
		if tv := a.paneViewByTermID(termID); tv != nil && tv.term != nil && tv.term.ReadOnly() {
			writable = false
		}
		return composerKey{
			running:  running,
			writable: writable,
			theme:    currentTheme(c),
			locale:   c.Locale(),
		}
	}, func(k composerKey) {
		_, p := curPalette()
		m := L()
		canSend := k.running && k.writable
		placeholder := m.CardInputPlaceholder()
		if !k.running {
			placeholder = m.CardInputExited()
		} else if !k.writable {
			placeholder = m.CardInputReadOnly()
		}
		ui.Row().Key("card-composer").Style(
			style.Background(p.card),
			style.Padding(8, cardPad),
			style.Gap(8),
			style.Align(style.Center),
			style.NoShrink(true),
		).Children(func() {
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				in := fieldInputSig(cv.draftSig, placeholder)
				in.Element.Key("card-input:" + termID)
				in.ReadOnly(!canSend)
				in.OnChange(func() {
					cv.draft = cv.draftSig.Peek()
				})
				in.OnSubmit(func() {
					if canSend {
						a.sendCardMessage(termID)
					}
				})
			})
			sendBtn := pressable(accentButton(m.CardSend())).Key("card-send:" + termID)
			sendBtn.Disabled(func() bool {
				return !canSend || strings.TrimSpace(cv.draftSig.Get()) == ""
			})
			sendBtn.OnClick(func() {
				if canSend {
					a.sendCardMessage(termID)
				}
			})
		})
	})
}

func (a *app) paneViewByTermID(termID string) *termView {
	for _, v := range a.panes {
		if v != nil && v.id == termID {
			return v
		}
	}
	return nil
}

// sendCardMessage 将 B 面底部输入框的追问经现有 PTY 通道直接投递到当前终端并触发提交。
func (a *app) sendCardMessage(termID string) bool {
	cv := a.cardViews[termID]
	if cv == nil {
		return false
	}
	text := strings.TrimSpace(cv.draftSig.Peek())
	if text == "" {
		text = strings.TrimSpace(cv.draft)
	}
	if text == "" {
		return false
	}
	_, term := a.findTerminal(termID)
	if term == nil || !term.Running || !a.request().mayWrite() {
		return false
	}
	tv := a.paneViewByTermID(termID)
	if tv == nil || tv.term == nil || tv.term.ReadOnly() {
		return false
	}
	payload := sanitizeForTerminal(text)
	if payload == "" {
		return false
	}
	if !tv.term.BracketedPaste() && strings.Contains(payload, "\n") {
		payload = flattenTerminalLine(payload)
	}
	tv.term.Paste(payload)
	sendEnter := func() {
		if a.live(tv) && tv.term != nil && !tv.term.ReadOnly() {
			tv.term.Send([]byte{'\r'})
		}
	}
	if cardSubmitEnterDelay <= 0 {
		sendEnter()
	} else if c := a.uiContext(); c != nil {
		c.After(cardSubmitEnterDelay, sendEnter)
	} else {
		time.AfterFunc(cardSubmitEnterDelay, func() {
			a.updateScoped(nil, sendEnter)
		})
	}
	cv.draft = ""
	cv.draftSig.Set("")
	cv.recentSendAt = time.Now()
	if cv.listEl != nil && cv.listEl.Valid() {
		cv.listEl.ScrollToEnd()
	}
	a.scheduleCardPoll(termID)
	return true
}

// --- 后台增量拉取与节流轮询

func (a *app) cardPollNeeded(cv *sessionCardView, fromTimer bool) bool {
	if cv == nil || !cv.visible || !a.isCardMode(cv.termID) {
		return false
	}
	_, term := a.findTerminal(cv.termID)
	if !canFlipCardMode(term) {
		return false
	}
	sid := sessionID(*term)
	tpath := ""
	status := ""
	if term.AgentState != nil {
		tpath = term.AgentState.TranscriptPath
		status = term.AgentState.Status
	}
	if cv.detail == nil && !cv.loading && !cv.notFound && cv.err == "" {
		return true
	}
	if sid != cv.sessionID || tpath != cv.transcriptPath {
		return true
	}
	if a.daemon.HistoryGen != 0 && a.daemon.HistoryGen != cv.historyGen {
		return true
	}
	if status != cv.lastStatus {
		return true
	}
	if !fromTimer {
		return false
	}
	active := status == agent.StatusWorking || status == agent.StatusWaiting
	recentSend := !cv.recentSendAt.IsZero() && time.Since(cv.recentSendAt) < cardRecentSendWindow
	if active || recentSend || cv.notFound {
		return true
	}
	return false
}

func (a *app) scheduleCardPoll(termID string) {
	cv := a.cardViews[termID]
	if cv == nil || !cv.visible || !a.isCardMode(termID) {
		return
	}
	if cv.pollStop != nil {
		return
	}
	c := a.uiContext()
	if c == nil {
		return
	}
	cv.polling = true
	cv.pollStop = c.After(cardPollInterval, func() {
		cv.pollStop = nil
		if !cv.visible || !a.isCardMode(termID) {
			cv.polling = false
			return
		}
		if a.cardPollNeeded(cv, true) {
			a.fetchSessionCard(termID, cv.detail != nil)
		}
		a.scheduleCardPoll(termID)
	})
}

func (a *app) fetchSessionCard(termID string, keepView bool) {
	cv := a.cardViews[termID]
	if cv == nil || !cv.visible || !a.isCardMode(termID) {
		return
	}
	_, term := a.findTerminal(termID)
	if !canFlipCardMode(term) {
		return
	}
	sid := sessionID(*term)
	tpath := ""
	status := ""
	if term.AgentState != nil {
		tpath = term.AgentState.TranscriptPath
		status = term.AgentState.Status
	}
	cv.sessionID = sid
	cv.transcriptPath = tpath
	cv.historyGen = a.daemon.HistoryGen
	cv.lastStatus = status
	cv.lastFetch = time.Now()

	if sid == "" && tpath == "" {
		changed := !cv.notFound || cv.loading || cv.err != "" || cv.detail != nil
		cv.loading = false
		cv.notFound = true
		cv.err = ""
		if cv.detail != nil {
			cv.detail.closeImages()
			cv.detail = nil
			cv.lastFingerprint = ""
		}
		if changed {
			a.markCardViewDirty()
		}
		return
	}
	if cv.cancel != nil {
		cv.cancel()
		cv.cancel = nil
	}
	cv.req++
	req := cv.req
	if !keepView {
		cv.loading = true
		cv.err = ""
		cv.notFound = false
		a.markCardViewDirty()
	}
	r := a.request()
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	cv.cancel = cancel
	sess := history.Session{Agent: term.Agent, ID: sid, Path: tpath}
	go func() {
		detail, err := r.showHistory(ctx, sess)
		// 新建会话文件可能尚未入索引：若按路径查询未命中且有会话 ID，回退按 ID 查询触发服务端增量索引刷新。
		if err != nil && sess.Path != "" && sess.ID != "" {
			var re *rpc.Error
			if errors.As(err, &re) && re.Code == rpc.CodeNotFound {
				detail, err = r.showHistory(ctx, history.Session{Agent: sess.Agent, ID: sess.ID})
			}
		}
		cancel()
		r.updateScoped(nil, func() {
			if cv.req != req || !cv.visible || !a.isCardMode(termID) {
				detail.closeImages()
				return
			}
			cv.cancel = nil
			wasLoading := cv.loading
			cv.loading = false
			if err != nil {
				detail.closeImages()
				if errors.Is(err, context.Canceled) {
					if wasLoading {
						a.markCardViewDirty()
					}
					return
				}
				var re *rpc.Error
				if errors.As(err, &re) && re.Code == rpc.CodeNotFound {
					changed := wasLoading || !cv.notFound || cv.err != "" || cv.detail != nil
					cv.detail.closeImages()
					cv.detail = nil
					cv.lastFingerprint = ""
					cv.notFound = true
					cv.err = ""
					if changed {
						a.markCardViewDirty()
					}
					return
				}
				if keepView && cv.detail != nil {
					if wasLoading {
						a.markCardViewDirty()
					}
					return
				}
				cv.err = errtext.Text(err)
				cv.notFound = false
				a.markCardViewDirty()
				return
			}

			fp := transcriptFingerprint(detail)
			if cv.detail != nil && fp == cv.lastFingerprint {
				detail.closeImages()
				if wasLoading {
					a.markCardViewDirty()
				}
				return
			}
			// 增量更新：保留用户手动展开的思考/工具折叠态、未变化消息的 Markdown 缓存及同会话图片缓存。
			if old := cv.detail; old != nil {
				detail.opened, detail.openedV = old.opened, old.openedV
				detail.md = carryParsedMarkdown(old, detail.Messages)
				if sessionKey(old.Session) == sessionKey(detail.Session) && old.imgs != nil && old.request.current() {
					detail.imgs = old.imgs
					detail.request = old.request
					detail.imageReq = old.imageReq
					old.imgs = nil
				} else {
					old.closeImages()
					detail.request, detail.imageReq = r, req
				}
			} else {
				detail.request, detail.imageReq = r, req
			}
			detail.onChange = func() {
				if cv.listEl != nil && cv.listEl.Valid() {
					cv.listEl.HoldPlace()
				}
				a.markCardViewDirty()
			}
			cv.detail = &detail
			cv.lastFingerprint = fp
			cv.notFound = false
			cv.err = ""
			a.markCardViewDirty()
		})
	}()
}

// transcriptFingerprint 生成 transcript 内容指纹，无变化时跳过重复渲染与图片重建。
func transcriptFingerprint(d historyDetail) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s|%d|%d", sessionKey(d.Session), d.Session.Title, d.Session.UpdatedAt.UnixNano(), len(d.Messages))
	for _, m := range d.Messages {
		fmt.Fprintf(&b, "|%d:%s:%d:%s:%s", m.Seq, m.Role, len(m.Text), m.Child, m.ChildPath)
		if len(m.Text) <= 64 {
			b.WriteByte('=')
			b.WriteString(m.Text)
		} else {
			b.WriteByte('=')
			b.WriteString(m.Text[:32])
			b.WriteByte('~')
			b.WriteString(m.Text[len(m.Text)-32:])
		}
	}
	return b.String()
}

// carryParsedMarkdown 在增量刷新时复用正文未变化消息已解析的 Markdown AST，避免全量重解析。
func carryParsedMarkdown(old *historyDetail, next []history.Message) map[int][]mdBlock {
	if old == nil || len(old.md) == 0 || len(next) == 0 {
		return nil
	}
	oldText := make(map[int]string, len(old.Messages))
	for _, m := range old.Messages {
		oldText[m.Seq] = m.Text
	}
	out := make(map[int][]mdBlock, len(old.md))
	for _, m := range next {
		if m.Role != "assistant" {
			continue
		}
		if prev, ok := oldText[m.Seq]; ok && prev == m.Text {
			if blocks, cached := old.md[m.Seq]; cached {
				out[m.Seq] = blocks
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
