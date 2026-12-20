package app

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"hash/fnv"
	"slices"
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
)

const (
	// cardStreamTopPad 为顶部居中浮动状态胶囊让出呼吸空间，避免首条消息被遮挡。
	cardStreamTopPad = 56
	// cardStreamBottomPad 为纯阅读流底部保留舒适留白，并在等待浮卡出现时避让不压文字。
	cardStreamBottomPad = 56
)

// sessionCardView 持有单个活跃 Agent 终端的 B 面纯阅读结构化卡片流运行时状态与缓存。
type sessionCardView struct {
	termID   string
	req      uint64
	cancel   context.CancelFunc
	pollStop func()
	polling  bool
	mounted  int // 当前屏幕上挂载的 B 面实例数，与数据释放（closeTargetPreviews）解耦
	loading  bool
	err      string
	notFound bool

	sessionID       string
	transcriptPath  string
	historyGen      uint64
	lastStatus      string
	lastFetch       time.Time
	lastFingerprint uint64

	detail   *historyDetail
	tools    bool
	toolsSig *ui.Signal[bool]
	scroll   *ui.ScrollState
	listEl   *ui.ListElement[cardTranscriptRow, cardTranscriptKey]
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

// canFlipCardMode 报告终端是否支持 A 面（PTY）↔ B 面（结构化阅读视图）双面翻转。
func canFlipCardMode(t *terminalInfo) bool {
	return t != nil && t.Agent != "" && !t.Parked && !t.Lost
}

// isCardMode 报告指定终端当前是否处于 B 面结构化阅读视图。
func (a *app) isCardMode(termID string) bool {
	if a == nil || termID == "" || !a.cardMode[termID] {
		return false
	}
	_, t := a.findTerminal(termID)
	return canFlipCardMode(t)
}

// focusedCardMode 报告工作区 w 当前焦点分栏格是否正停留在 B 面结构化阅读视图（供 ⌘+/⌘-/⌘0 缩放路由使用）。
func (a *app) focusedCardMode(w *workspace) bool {
	if w == nil || a.parkedPreviewFocused(w) {
		return false
	}
	term := a.focusedPaneTerminal(w)
	return term != nil && a.isCardMode(term.ID)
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
			toolsSig: ui.NewSignal(false),
		}
		a.cardViews[termID] = cv
	}
	if cv.scroll == nil {
		cv.scroll = ui.NewScrollState()
	}
	if cv.toolsSig == nil {
		cv.toolsSig = ui.NewSignal(cv.tools)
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
	if a.quick.open || a.selected == previewBoardID || isBoard(a.selected) || isDiscKey(a.selected) {
		return
	}
	if c := a.uiContext(); c != nil && c.ModalOpen() {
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

// toggleCardMode 在指定 Agent 终端的 A 面（PTY）与 B 面（结构化阅读视图）之间切换。
func (a *app) toggleCardMode(termID string) {
	a.setCardMode(termID, !a.isCardMode(termID))
}

// setCardMode 显式设置终端的 B 面阅读视图开关；不销毁或重启底层 PTY 进程与 termView。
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
// 注意：不修改 cv.mounted，挂载计数仅由 sessionCardPane 生命周期配对维护，避免 closeTargetPreviews 使在屏 B 面永久假死。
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
	if cv.cancel != nil {
		cv.cancel()
		cv.cancel = nil
	}
	cv.req++
	cv.loading = false
	cv.detail.closeImages()
	cv.detail = nil
	cv.listEl = nil
	cv.lastFingerprint = 0
	cv.historyGen = 0
}

// pauseCardView 在切走标签/分栏时暂停后台轮询并释放图片缓存，同时保留 cardMode 记忆状态。
func (a *app) pauseCardView(termID string) {
	a.releaseCardViewData(termID)
}

// dropCardView 在终端关闭、休眠或退回纯 shell 时彻底清理 B 面状态、轮询与图片缓存。
func (a *app) dropCardView(termID string) {
	hadMode := a.cardMode[termID]
	delete(a.cardMode, termID)
	a.releaseCardViewData(termID)
	delete(a.cardViews, termID)
	if hadMode {
		// 若终端本身仍打开（例如 Agent 退出回到纯 shell）且位于当前焦点格，把焦点归还给 A 面 PTY。
		if _, t := a.findTerminal(termID); t != nil && a.isOpenTab(*t) && a.colOf(termID) == a.pane {
			a.focusTerm = true
		}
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

// closeAllCardViews 在切换目标主机或控制身份变更时取消全部 B 面轮询并释放图片缓存；
// 对仍在屏幕上挂载的 B 面视图重排轮询，以便新身份就绪后自动自愈重载。
func (a *app) closeAllCardViews() {
	for id, cv := range a.cardViews {
		a.releaseCardViewData(id)
		if cv.mounted > 0 && a.isCardMode(id) {
			a.scheduleCardPoll(id)
		}
	}
	if len(a.cardMode) > 0 {
		a.markCardModeDirty()
		a.markCardViewDirty()
	}
}

// sessionCardPane 渲染单个活跃 Agent 终端的 B 面纯阅读结构化卡片流（无固定顶栏、无底部输入框）：
// 满屏居中阅读流 + 顶部轻量浮动状态胶囊 + 右上角原生 sessionButtons 胶囊 + 仅等待确认态浮出的琥珀操作卡。
func (a *app) sessionCardPane(wsID string, paneIdx int, termID string) {
	c := ui.Current()
	cv := a.ensureCardView(termID)
	cv.mounted++
	a.cardOpen.Add(1)
	ui.OnCleanup(func() {
		a.cardOpen.Add(-1)
		if cv.mounted > 0 {
			cv.mounted--
		}
		if cv.mounted == 0 {
			a.pauseCardView(termID)
		}
	})

	// 挂载后立刻拉取一次并启动节流轮询；daemon.HistoryGen、会话元数据或连接身份变化时及时跟进。
	a.fetchSessionCard(termID, cv.detail != nil)
	a.scheduleCardPoll(termID)

	box := ui.Box().Key("session-card:"+termID).Style(
		style.Grow(1),
		style.MinHeight(0),
		style.Background(func() style.Color {
			_, p := curPalette()
			return p.card
		}),
		style.Overflow(style.Clip),
	).Focusable().FocusRing(false)
	box.OnKey(func(ev ui.KeyEvent) bool {
		return a.cardPaneKey(wsID, termID, ev)
	})
	box.Children(func() {
		a.cardTranscriptBody(c, termID, cv)
		a.cardFloatingCapsule(c, termID, cv)
		a.cardWaitingBanner(termID)
		a.reactive(func() {
			_, liveCur := a.findTerminal(termID)
			if liveCur == nil {
				return
			}
			rightmost := paneIdx >= 0 && paneIdx < len(a.cols) && a.cols[paneIdx].right
			if col := a.colOf(termID); col >= 0 && col < len(a.cols) {
				rightmost = a.cols[col].right
			}
			a.sessionButtons(liveCur, rightmost)
		})
	})

	inFocusedPane := func() bool {
		if col := a.colOf(termID); col >= 0 {
			return col == a.pane
		}
		return paneIdx == a.pane
	}
	if inFocusedPane() {
		box.AutoFocus()
		if a.focusTerm {
			a.focusTerm = false
			if a.renaming == "" {
				box.Focus()
			}
		}
	}
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		if cv.mounted <= 0 || !a.isCardMode(termID) {
			return
		}
		if a.focusTerm && inFocusedPane() {
			a.focusTerm = false
			if a.renaming == "" {
				box.Focus()
			}
		}
		if a.cardPollNeeded(cv, false) {
			a.fetchSessionCard(termID, cv.detail != nil)
		}
		a.scheduleCardPoll(termID)
	})
}

// cardPaneKey 在 B 面获焦时承接与 A 面终端对等的分栏管理快捷键（⌘D / ⇧⌘D / ⌘W / ⌘[ / ⌘]）。
func (a *app) cardPaneKey(wsID, termID string, ev ui.KeyEvent) bool {
	if a.keyRec != nil || a.screenSaverBlocking() {
		return false
	}
	w := a.workspace(wsID)
	if w == nil {
		return false
	}
	if col := a.colOf(termID); col >= 0 && col != a.pane && a.splitShown() && !a.focusTerm {
		a.focusColumn(w, col, false)
	}
	switch {
	case a.keyIs("splitRight", ev.Mods, ev.Key):
		a.splitNew(appL(), w, sideRight)
	case a.keyIs("splitDown", ev.Mods, ev.Key):
		a.splitNew(appL(), w, sideBottom)
	case a.keyIs("closeSplit", ev.Mods, ev.Key):
		if !a.splitShown() {
			return false
		}
		a.mergeColumns(w)
	case a.keyIs("switchPane", ev.Mods, ev.Key):
		if !a.splitShown() {
			return false
		}
		dir := 1
		if ev.Key == ui.KeyBracketLeft {
			dir = -1
		}
		a.switchColumn(w, dir)
	default:
		return false
	}
	a.markDirty()
	return true
}

// cardFloatingCapsule 在 B 面顶部居中浮出一枚轻量圆角胶囊：
// 展示实时状态、本轮耗时、Agent 名称及一键展开/收起工具开关，不占固定顶栏高度。
func (a *app) cardFloatingCapsule(c *ui.Context, termID string, cv *sessionCardView) {
	type capsuleKey struct {
		agent          string
		status         string
		running        bool
		turnStarted    int64
		turnDurationMs int64
		hasMessages    bool
		theme          *ui.Theme
		locale         string
	}
	ui.DynamicOn(func() capsuleKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		_, t := a.findTerminal(termID)
		k := capsuleKey{
			hasMessages: cv.detail != nil && len(cv.detail.Messages) > 0,
			theme:       currentTheme(c),
			locale:      c.Locale(),
		}
		if t == nil {
			return k
		}
		k.agent = t.Agent
		k.running = t.Running
		k.status = a.cardDisplayStatus(*t)
		if t.TurnStartedAt != nil {
			k.turnStarted = t.TurnStartedAt.UnixNano()
		}
		k.turnDurationMs = t.TurnDurationMs
		return k
	}, func(k capsuleKey) {
		if k.agent == "" || !k.hasMessages {
			return
		}
		_, p := curPalette()
		_, liveTerm := a.findTerminal(termID)
		if liveTerm == nil {
			return
		}
		ui.Watch(cv.toolsSig.Get, func(on, _ bool) {
			if cv.tools == on {
				return
			}
			cv.tools = on
			if cv.listEl != nil && cv.listEl.Valid() {
				cv.listEl.HoldPlace()
			}
			a.markCardViewDirty()
		})
		ui.Row().Key("card-capsule-wrap").Style(
			style.Position(style.Absolute),
			style.Top(12),
			style.Left(0),
			style.Right(0),
			style.Justify(style.Center),
		).PassThrough(true).Children(func() {
			h := sz(28)
			pill := ui.Row().Key("card-status-capsule").Style(
				style.Height(h),
				style.Padding(0, 12),
				style.Gap(8),
				style.Radius(full(h)),
				style.Background(p.raised),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Align(style.Center),
				style.NoShrink(true),
			)
			elevFloat(pill)
			pill.Children(func() {
				a.cardStatusChip(*liveTerm, k.status)
				a.sessionTurnTrailing(*liveTerm, a.sessionStatus(*liveTerm))
				smallText("·", p.faint)
				smallText(agentTitle(liveTerm.Agent), style.Palette.TextMuted, style.SingleLine(true), style.NoShrink(true))
				smallText("·", p.faint)
				a.cardToolsCapsuleToggle(cv)
			})
		})
	})
}

func (a *app) cardToolsCapsuleToggle(cv *sessionCardView) {
	ui.DynamicOn(func() bool {
		return cv.toolsSig.Get()
	}, func(on bool) {
		_, p := curPalette()
		m := L()
		label := m.CardExpandTools()
		col := style.Palette.TextMuted
		if on {
			label = m.CardCollapseTools()
			col = style.Palette.Accent
		}
		btn := ui.Row().Key("card-tools-toggle").Style(
			style.Height(sz(20)),
			style.Padding(0, 6),
			style.Radius(rSmall),
			style.Align(style.Center),
			style.Background(style.Transparent),
			style.Hover(style.Background(p.wash)),
			hoverColorTransition,
		).Role(ui.RoleButton).Label(label).Tooltip(m.HistoryShowToolCalls())
		pressable(btn)
		btn.Children(func() {
			smallText(label, col, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
		})
		btn.OnClick(func() {
			cv.toolsSig.Set(!cv.toolsSig.Peek())
		})
	})
}

func (a *app) cardDisplayStatus(term terminalInfo) string {
	if !term.Running {
		return "exited"
	}
	if st := a.sessionStatus(term); st != "" && st != statusUnread {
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
		switch status {
		case agent.StatusWorking, agent.StatusWaiting, statusTasks, statusBackground:
			a.statusIcon(term.ID, status, smallIcon())
		case "exited":
			styledIcon(iconHexLost, smallIcon(), style.Palette.TextMuted)
		default:
			styledIcon(iconHexOutline, smallIcon(), p.sage)
		}
		smallText(label, col, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
	})
}

// cardTranscriptBody 渲染满屏居中结构化阅读流：
// 列表挂载后由局部 cardViewSig 增量驱动行变化，零整树重建且不抢占用户滚动位置。
func (a *app) cardTranscriptBody(c *ui.Context, termID string, cv *sessionCardView) {
	type bodyModeKey struct {
		kind   cardBodyKind
		errMsg string
		agent  string
		hk     string
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() bodyModeKey {
		a.sigs.cardViewSig().Get()
		_, t := a.findTerminal(termID)
		ag := ""
		if t != nil {
			ag = t.Agent
		}
		k := bodyModeKey{
			agent:  ag,
			hk:     a.keyText("toggleCardView"),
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
		pane := ui.Box().Key("card-body").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(p.card), style.Overflow(style.Clip))
		switch k.kind {
		case cardBodyLoading:
			pane.Style(style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				posseLoader(tileLarge(), style.Palette.Accent, reduceMotion(c))
			})
		case cardBodyWaiting:
			pane.Style(style.Align(style.Center), style.Justify(style.Center), style.Padding(24)).Children(func() {
				ui.Column().Style(style.Align(style.Center), style.Gap(12), style.MaxWidth(380)).Children(func() {
					if k.agent != "" {
						agentTile(k.agent, tileLarge())
					}
					titleText(m.CardWaitingSessionTitle(), fsTitle)
					mutedText(m.CardWaitingSessionBody(), style.LineHeight(1.55))
					backLabel := a.withKey(m.CardFlipToTerminal(), "toggleCardView")
					pressable(textButton(backLabel)).Key("card-empty-back").OnClick(func() {
						a.setCardMode(termID, false)
					})
				})
			})
		case cardBodyError:
			pane.Style(style.Align(style.Center), style.Justify(style.Center), style.Padding(24)).Children(func() {
				ui.Column().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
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
		style.Padding(cardStreamTopPad, 0, cardStreamBottomPad, 0),
		style.Gap(12),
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

	// 用户手动上滚回看旧消息时底部居中浮出「回到底部」胶囊，一键恢复贴底跟随。
	ui.Show(func() bool { return !list.AtEnd() }, func() {
		ui.Row().Key("card-jump-wrap").Style(
			style.Position(style.Absolute),
			style.Bottom(16),
			style.Left(0),
			style.Right(0),
			style.Justify(style.Center),
		).PassThrough(true).Children(func() {
			h := sz(28)
			btn := ui.Row().Key("card-jump-latest").Style(
				style.Height(h),
				style.Padding(0, 12),
				style.Gap(6),
				style.Radius(full(h)),
				style.Background(p.raised),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Align(style.Center),
				style.Hover(style.Background(p.fillHi)),
				hoverColorTransition,
			).Role(ui.RoleButton).Label(L().CardJumpLatest())
			pressable(btn)
			elevFloat(btn)
			btn.Children(func() {
				styledIcon(iconArrowDown, fsSmall, style.Palette.TextMuted)
				smallText(L().CardJumpLatest(), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
			})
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

// cardWaitingBanner 仅在 Agent 等待确认或交互输入时于底部居中浮出琥珀操作卡，平时完全不占画面。
func (a *app) cardWaitingBanner(termID string) {
	c := ui.Current()
	type waitKey struct {
		waiting bool
		msg     string
		hk      string
		theme   *ui.Theme
		locale  string
	}
	ui.DynamicOn(func() waitKey {
		a.sigs.track()
		_, t := a.findTerminal(termID)
		k := waitKey{
			hk:     a.keyText("toggleCardView"),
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
		_, p := curPalette()
		m := L()
		msg := cmp.Or(k.msg, m.CardWaitingNotice())
		ui.Box().Key("card-waiting-wrap").Style(
			style.Position(style.Absolute),
			style.Bottom(16),
			style.Left(0),
			style.Right(0),
			style.Align(style.Center),
			style.Padding(0, 24),
		).PassThrough(true).Children(func() {
			card := ui.Row().Key("card-waiting-banner").Style(
				style.Width(style.Fill),
				style.MaxWidth(a.transcriptWidth()),
				style.Background(p.raised),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
				style.Radius(rCard),
				style.Padding(8, 12),
				style.Gap(8),
				style.Align(style.Center),
			)
			elevFloat(card)
			card.Children(func() {
				accentBar(3, p.honey)
				styledIcon(iconHexAlert, smallIcon(), p.honey)
				smallText(msg, style.Palette.Text, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Tooltip(msg)
				tip := a.withKey(m.CardHandleInTerminal(), "toggleCardView")
				pressable(accentButton(m.CardHandleInTerminal())).Key("card-handle-terminal").Tooltip(tip).OnClick(func() {
					a.setCardMode(termID, false)
				})
			})
		})
	})
}

// --- 后台增量拉取与节流轮询

func (a *app) cardPollNeeded(cv *sessionCardView, fromTimer bool) bool {
	if cv == nil || cv.mounted <= 0 || !a.isCardMode(cv.termID) {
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
	// 已有在途请求且目标会话未切换时，不重复并发打断当前请求。
	if cv.cancel != nil && sid == cv.sessionID && tpath == cv.transcriptPath {
		return false
	}
	if cv.detail != nil && cv.detail.request.app != nil && !cv.detail.request.current() {
		return true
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
	if active || cv.notFound {
		return true
	}
	return false
}

func (a *app) scheduleCardPoll(termID string) {
	cv := a.cardViews[termID]
	if cv == nil || cv.mounted <= 0 || !a.isCardMode(termID) {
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
		if cv.mounted <= 0 || !a.isCardMode(termID) {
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
	if cv == nil || cv.mounted <= 0 || !a.isCardMode(termID) {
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
	fetchGen := a.daemon.HistoryGen
	cv.lastFetch = time.Now()

	if sid == "" && tpath == "" {
		changed := !cv.notFound || cv.loading || cv.err != "" || cv.detail != nil
		cv.sessionID = sid
		cv.transcriptPath = tpath
		cv.historyGen = fetchGen
		cv.lastStatus = status
		cv.loading = false
		cv.notFound = true
		cv.err = ""
		if cv.detail != nil {
			cv.detail.closeImages()
			cv.detail = nil
			cv.lastFingerprint = 0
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
		// 走 a.updateScoped 而非 r.updateScoped：在途换代时仍必须先复位 cv.loading 与 cv.cancel，防止卡死转圈。
		a.updateScoped(nil, func() {
			if cv.req != req {
				detail.closeImages()
				return
			}
			cv.cancel = nil
			wasLoading := cv.loading
			cv.loading = false
			if !r.current() || cv.mounted <= 0 || !a.isCardMode(termID) {
				detail.closeImages()
				if wasLoading {
					a.markCardViewDirty()
				}
				return
			}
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
					cv.sessionID = sid
					cv.transcriptPath = tpath
					cv.historyGen = fetchGen
					cv.lastStatus = status
					changed := wasLoading || !cv.notFound || cv.err != "" || cv.detail != nil
					cv.detail.closeImages()
					cv.detail = nil
					cv.lastFingerprint = 0
					cv.notFound = true
					cv.err = ""
					if changed {
						a.markCardViewDirty()
					}
					return
				}
				// keepView 瞬时失败时不推进 historyGen/lastStatus，保证下一轮询自动补拉新消息。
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

			cv.sessionID = sid
			cv.transcriptPath = tpath
			cv.historyGen = fetchGen
			cv.lastStatus = status

			fp := transcriptFingerprint(detail)
			reqStale := cv.detail != nil && cv.detail.request.app != nil && !cv.detail.request.current()
			if cv.detail != nil && fp == cv.lastFingerprint && !reqStale {
				detail.closeImages()
				if wasLoading {
					a.markCardViewDirty()
				}
				return
			}

			// 原地更新 *historyDetail，保证 ui.List 复用行里 historyFoldButton 的 OnClick 闭包始终指向当前活跃详情。
			scrollToEnd := false
			if cv.detail == nil {
				cv.detail = &historyDetail{}
				cv.detail.request, cv.detail.imageReq = r, req
			} else {
				sameSession := sessionKey(cv.detail.Session) == sessionKey(detail.Session)
				if sameSession {
					cv.detail.md = carryParsedMarkdown(cv.detail, detail.Messages)
					if cv.detail.imgs == nil || !cv.detail.request.current() {
						cv.detail.closeImages()
						cv.detail.request, cv.detail.imageReq = r, req
					}
				} else {
					// 同终端内 /clear 或 /resume 切到新会话时重置折叠态与缓存，并滚到底部。
					cv.detail.closeImages()
					cv.detail.opened = nil
					cv.detail.openedV = 0
					cv.detail.md = nil
					cv.detail.request, cv.detail.imageReq = r, req
					scrollToEnd = true
				}
			}
			cv.detail.Session = detail.Session
			cv.detail.Messages = detail.Messages
			cv.detail.Terminal = detail.Terminal
			cv.detail.Context = detail.Context
			cv.detail.items = nil
			cv.detail.itemsKey = ""
			cv.detail.onChange = func() {
				if cv.listEl != nil && cv.listEl.Valid() {
					cv.listEl.HoldPlace()
				}
				a.markCardViewDirty()
			}
			cv.lastFingerprint = fp
			cv.notFound = false
			cv.err = ""
			a.markCardViewDirty()
			if scrollToEnd && cv.listEl != nil && cv.listEl.Valid() {
				cv.listEl.ScrollToEnd()
			}
		})
	}()
}

// transcriptFingerprint 对 transcript 全量内容计算 64 位 FNV-1a 哈希：
// 定长零常驻堆分配，覆盖完整正文与时间戳，避免中段等长变更漏刷。
func transcriptFingerprint(d historyDetail) uint64 {
	h := fnv.New64a()
	writeStr := func(s string) {
		var lenBuf [8]byte
		binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(s)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	writeInt := func(v int64) {
		var buf [8]byte
		binary.LittleEndian.PutUint64(buf[:], uint64(v))
		_, _ = h.Write(buf[:])
	}
	writeStr(sessionKey(d.Session))
	writeStr(d.Session.Title)
	writeInt(d.Session.UpdatedAt.UnixNano())
	writeInt(int64(len(d.Messages)))
	for _, m := range d.Messages {
		writeInt(int64(m.Seq))
		writeStr(m.Role)
		writeInt(m.At.UnixNano())
		writeStr(m.Child)
		writeStr(m.ChildPath)
		writeStr(m.Text)
	}
	return h.Sum64()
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
