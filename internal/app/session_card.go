package app

import (
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/fnv"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
)

var (
	// cardPollInterval 是旧版回退路径（history.show）的后台节流刷新周期，测试可按需调短。
	cardPollInterval = 1500 * time.Millisecond
)

const (
	// cardStreamTopPad 为顶部居中浮动状态胶囊让出呼吸空间，避免首条消息被遮挡。
	cardStreamTopPad = 56
	// cardStreamBottomPad 为阅读流底部保留舒适留白（底部输入与浮层已迁入独立 flex 停靠区，不再盖住正文）。
	cardStreamBottomPad = 24
	// maxKeptCardViews 限制后台驻留的未挂载 B 面会话缓存上限，避免多终端切换造成内存无界增长。
	maxKeptCardViews = 8
	// maxChatMDCache 限制单个会话缓存的已解析 Markdown AST 条目上限。
	maxChatMDCache = 256
	// maxSessionViewModes 限制 ui.json 里持久化记忆的终端视图偏好上限。
	maxSessionViewModes = 64

	sessionViewTerminal = "terminal"
	sessionViewChat     = "chat"
)

type cachedChatMD struct {
	hash   uint64
	blocks []mdBlock
}

// sessionCardView 持有单个活跃 Agent 终端的 B 面结构化对话流运行时状态与缓存。
type sessionCardView struct {
	termID   string
	lastUsed uint64
	mounted  int // 当前屏幕上挂载的 B 面实例数，与数据释放（closeTargetPreviews）解耦

	// 统一增量会话流路径（session.chat.v1）
	store              *chatStore
	opened             map[string]bool // foldID -> 显式展开/收起覆盖；未登记时工具组跟随 cv.tools、思考组默认折叠
	mdCache            map[string]cachedChatMD
	chatImgs           *mdImages
	chatImgRoot        string
	chatImgReq         appRequest
	lastGen            int
	lastPrependSeq     uint64
	pendingAnchorMsgID string
	pendingScrollMsgID string
	flashMsgID         string
	flashUntil         time.Time
	flashStop          func()
	chatSessionID      string
	chatTranscriptPath string

	// M3 双向交互输入与覆盖层状态
	comp             chatComposerState
	compSig          *ui.Signal[uint64]
	todoCollapsed    bool
	todoLastSig      uint64
	permBusy         map[string]bool
	permErr          map[string]string
	permExpanded     map[string]bool
	permFeedback     string
	permFeedbackStop func()
	permUIRev        uint64

	// 旧版回退路径（history.show，供不支持 session.chat.v1 的旧常驻进程使用）
	req             uint64
	cancel          context.CancelFunc
	pollStop        func()
	loading         bool
	err             string
	notFound        bool
	sessionID       string
	transcriptPath  string
	historyGen      uint64
	lastStatus      string
	lastFingerprint uint64
	detail          *historyDetail

	tools    bool
	toolsSig *ui.Signal[bool]
	atEndSig *ui.Signal[bool]
	scroll   *ui.ScrollState
	listEl   *ui.ListElement[cardTranscriptRow, cardTranscriptKey]
}

type cardRowKind uint8

const (
	cardRowLoadOlder cardRowKind = iota
	cardRowFold
	cardRowEntry
	cardRowSending
)

// cardTranscriptKey 是虚拟列表的稳定行键：以字符串 ID 为主键，向上翻旧页前插历史时旧行键值不变。
// 乐观发送项与转正后的真实消息共享 cardRowEntry 键类型及相同 id（ShownAs），实现零闪烁平滑过渡。
type cardTranscriptKey struct {
	id   string
	kind cardRowKind
}

// cardTranscriptRow 是 B 面虚拟列表的可比较行快照：全部字段均支持值相等比较，
// 增量刷新时历史消息行无需重建，仅新增或变化的行按需更新。
type cardTranscriptRow struct {
	id            string
	origID        string
	msgID         string
	kind          cardRowKind
	legacy        bool
	seq           int
	isTools       bool
	role          string
	text          string
	imagePaths    string // 多个 image-ref 路径以 \x00 连接，保持值可比较且不受空格/括号影响
	atUnixNano    int64
	child         string
	childPath     string
	toolName      string
	isError       bool
	toolCount     int
	toolSubagents int
	expanded      bool
	opened        bool
	sending       bool
	unconfirmed   bool
	flash         bool
	loadingOlder  bool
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

// canFlipCardMode 报告终端是否支持 A 面（PTY）↔ B 面（结构化对话视图）双面翻转。
func canFlipCardMode(t *terminalInfo) bool {
	return t != nil && t.Agent != "" && !t.Parked && !t.Lost
}

// isCardMode 报告指定终端当前是否处于 B 面结构化对话视图：
// 优先读本次运行时的显式状态，其次读持久化终端偏好，最后回退全局默认视图配置。
func (a *app) isCardMode(termID string) bool {
	if a == nil || termID == "" {
		return false
	}
	_, t := a.findTerminal(termID)
	if !canFlipCardMode(t) {
		return false
	}
	if on, ok := a.cardMode[termID]; ok {
		return on
	}
	if mode, ok := a.state.SessionViewModes[termID]; ok {
		return mode == sessionViewChat
	}
	return a.state.DefaultSessionView == sessionViewChat
}

// focusedCardMode 报告工作区 w 当前焦点分栏格是否正停留在 B 面结构化对话视图（供 ⌘+/⌘-/⌘0 缩放路由使用）。
func (a *app) focusedCardMode(w *workspace) bool {
	if w == nil || a.parkedPreviewFocused(w) {
		return false
	}
	term := a.focusedPaneTerminal(w)
	return term != nil && a.isCardMode(term.ID)
}

func (a *app) chatClient() *client.Client {
	if a == nil {
		return nil
	}
	if a.host != nil {
		return a.host.snapshot().Client
	}
	return a.c
}

func (a *app) canUseChatStore() bool {
	if a == nil || !a.supportsTargetFeature("session.chat.v1") || a.chatClient() == nil {
		return false
	}
	return a.chatUnsupportedTarget == "" || a.chatUnsupportedTarget != a.projectOrderTargetKey()
}

func (cv *sessionCardView) usingChatStore() bool {
	return cv != nil && cv.store != nil && !cv.store.State().LegacyFallback
}

func (cv *sessionCardView) closeChatImages() {
	if cv != nil && cv.chatImgs != nil {
		cv.chatImgs.close()
		cv.chatImgs = nil
		cv.chatImgRoot = ""
	}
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
			atEndSig: ui.NewSignal(true),
		}
		a.cardViews[termID] = cv
	}
	a.cardViewClock++
	cv.lastUsed = a.cardViewClock
	if cv.scroll == nil {
		cv.scroll = ui.NewScrollState()
	}
	if cv.toolsSig == nil {
		cv.toolsSig = ui.NewSignal(cv.tools)
	}
	if cv.atEndSig == nil {
		cv.atEndSig = ui.NewSignal(true)
	}
	cv.initComposer(a.state.ChatDrafts[termID])
	return cv
}

func (a *app) ensureChatStore(termID string, cv *sessionCardView) *chatStore {
	if cv == nil || !a.canUseChatStore() {
		return nil
	}
	if cv.store != nil {
		return cv.store
	}
	targetKey := a.projectOrderTargetKey()
	store := newChatStore(termID, func() *client.Client { return a.chatClient() })
	store.OnChange = func() {
		a.updateScoped(nil, func() {
			if cv.store != store {
				return
			}
			st := store.State()
			if st.LegacyFallback {
				a.chatUnsupportedTarget = targetKey
				cv.loading = false
				if cv.mounted > 0 && a.isCardMode(termID) {
					a.fetchSessionCard(termID, cv.detail != nil)
					a.scheduleCardPoll(termID)
				}
				a.markCardViewDirty()
				return
			}
			if st.Phase != chatPhaseLoading {
				cv.loading = false
			}
			if st.Generation != cv.lastGen {
				cv.lastGen = st.Generation
				if st.SessionID != cv.chatSessionID || st.TranscriptPath != cv.chatTranscriptPath {
					cv.opened = nil
					cv.mdCache = nil
					cv.pendingAnchorMsgID = ""
					cv.resetTodoState()
					cv.closeChatImages()
					cv.chatSessionID = st.SessionID
					cv.chatTranscriptPath = st.TranscriptPath
					if cv.listEl != nil && cv.listEl.Valid() {
						cv.listEl.ScrollToEnd()
					}
				}
			}
			if st.PrependSeq != cv.lastPrependSeq {
				cv.lastPrependSeq = st.PrependSeq
				cv.pendingAnchorMsgID = st.PrependAnchorID
				if cv.listEl != nil && cv.listEl.Valid() {
					cv.listEl.HoldPlace()
				}
			}
			a.markCardViewDirty()
		})
	}
	store.OnLiveChange = func() {
		a.updateScoped(nil, func() {
			if cv.store != store {
				return
			}
			a.markChatLiveDirty()
		})
	}
	cv.store = store
	return store
}

func (a *app) startCardView(termID string, cv *sessionCardView) {
	if cv == nil || cv.mounted <= 0 || !a.isCardMode(termID) {
		return
	}
	if store := a.ensureChatStore(termID, cv); store != nil && !store.State().LegacyFallback {
		_, term := a.findTerminal(termID)
		if term != nil {
			status := ""
			if term.AgentState != nil {
				status = term.AgentState.Status
			}
			store.SetWorking(status == agent.StatusWorking || status == agent.StatusWaiting)
			if sid := sessionID(*term); sid != "" {
				store.SyncSession(sid)
			}
		}
		st := store.State()
		if st.Phase == chatPhaseLoading && len(st.Messages) == 0 && len(st.Sending) == 0 {
			cv.loading = true
		}
		store.Start()
		return
	}
	a.fetchSessionCard(termID, cv.detail != nil)
	a.scheduleCardPoll(termID)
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

// toggleCardMode 在指定 Agent 终端的 A 面（PTY）与 B 面（结构化对话视图）之间切换。
func (a *app) toggleCardMode(termID string) {
	a.setCardMode(termID, !a.isCardMode(termID))
}

func (a *app) recordSessionViewMode(termID string, on bool) {
	wantDefault := a.state.DefaultSessionView == sessionViewChat
	if on == wantDefault {
		if len(a.state.SessionViewModes) > 0 {
			if _, ok := a.state.SessionViewModes[termID]; ok {
				delete(a.state.SessionViewModes, termID)
				if len(a.state.SessionViewModes) == 0 {
					a.state.SessionViewModes = nil
				}
				a.saveStateFile()
			}
		}
		return
	}
	mode := sessionViewTerminal
	if on {
		mode = sessionViewChat
	}
	if a.state.SessionViewModes[termID] == mode {
		return
	}
	if a.state.SessionViewModes == nil {
		a.state.SessionViewModes = map[string]string{}
	}
	a.state.SessionViewModes[termID] = mode
	if len(a.state.SessionViewModes) > maxSessionViewModes {
		for id := range a.state.SessionViewModes {
			if id == termID {
				continue
			}
			if _, t := a.findTerminal(id); !canFlipCardMode(t) {
				delete(a.state.SessionViewModes, id)
				if len(a.state.SessionViewModes) <= maxSessionViewModes {
					break
				}
			}
		}
		for id := range a.state.SessionViewModes {
			if len(a.state.SessionViewModes) <= maxSessionViewModes {
				break
			}
			if id != termID {
				delete(a.state.SessionViewModes, id)
			}
		}
	}
	a.saveStateFile()
}

// setCardMode 显式设置终端的 B 面对话视图开关；不销毁或重启底层 PTY 进程与 termView。
func (a *app) setCardMode(termID string, on bool) {
	if termID == "" {
		return
	}
	if on {
		_, term := a.findTerminal(termID)
		if !canFlipCardMode(term) {
			return
		}
		if a.isCardMode(termID) {
			if a.cardMode == nil {
				a.cardMode = map[string]bool{}
			}
			a.cardMode[termID] = true
			return
		}
		if a.cardMode == nil {
			a.cardMode = map[string]bool{}
		}
		a.cardMode[termID] = true
		cv := a.ensureCardView(termID)
		cv.err = ""
		a.recordSessionViewMode(termID, true)
		a.markCardModeDirty()
		return
	}
	if !a.isCardMode(termID) {
		return
	}
	if a.state.DefaultSessionView == sessionViewChat {
		if a.cardMode == nil {
			a.cardMode = map[string]bool{}
		}
		a.cardMode[termID] = false
	} else {
		delete(a.cardMode, termID)
	}
	a.recordSessionViewMode(termID, false)
	a.pauseCardView(termID)
	a.focusTerm = true
	a.markCardModeDirty()
}

// releaseLegacyCardViewData 停止指定终端的旧版轮询、取消在途请求并释放详情与图片缓存。
func (a *app) releaseLegacyCardViewData(termID string) {
	cv := a.cardViews[termID]
	if cv == nil {
		return
	}
	if cv.pollStop != nil {
		cv.pollStop()
		cv.pollStop = nil
	}
	if cv.cancel != nil {
		cv.cancel()
		cv.cancel = nil
	}
	cv.req++
	cv.loading = false
	cv.notFound = false
	cv.err = ""
	cv.detail.closeImages()
	cv.detail = nil
	cv.lastFingerprint = 0
	cv.historyGen = 0
}

// releaseCardViewData 彻底停止流订阅与旧版轮询并释放详情、图片与缓存。
// 注意：不修改 cv.mounted，挂载计数仅由 sessionCardPane 生命周期配对维护，避免 closeTargetPreviews 使在屏 B 面永久假死。
func (a *app) releaseCardViewData(termID string) {
	cv := a.cardViews[termID]
	if cv == nil {
		return
	}
	if cv.store != nil {
		cv.store.Close()
		cv.store = nil
	}
	cv.opened = nil
	cv.mdCache = nil
	cv.pendingAnchorMsgID = ""
	cv.cancelAllChatTimers()
	cv.cleanupOwnedAttachments()
	cv.resetComposerRuntime()
	cv.chatSessionID = ""
	cv.chatTranscriptPath = ""
	cv.lastGen = 0
	cv.lastPrependSeq = 0
	cv.closeChatImages()
	cv.listEl = nil
	a.releaseLegacyCardViewData(termID)
}

// pauseCardView 在切走标签/分栏或切回终端时停止实时订阅流并立刻释放图片纹理（PM-006），
// 同时裁剪过期 Markdown AST 并保留 chatStore 内存消息与偏移（受 LRU 上限保护）以便切回秒开。
func (a *app) pauseCardView(termID string) {
	cv := a.cardViews[termID]
	if cv == nil {
		return
	}
	if cv.store != nil {
		cv.store.Stop()
		cv.pruneMDCache()
	}
	a.flushChatDraft(termID, cv)
	cv.clearOverlayTimers()
	cv.closeChatImages()
	cv.listEl = nil
	a.releaseLegacyCardViewData(termID)
	a.evictCardViewsLRU()
}

func (cv *sessionCardView) pruneMDCache() {
	if len(cv.mdCache) == 0 {
		return
	}
	if cv.store == nil {
		cv.mdCache = nil
		return
	}
	msgs := cv.store.State().Messages
	keep := make(map[string]struct{}, len(msgs))
	for _, m := range msgs {
		keep[m.ID] = struct{}{}
	}
	for k := range cv.mdCache {
		base := k
		if cut, _, ok := strings.Cut(k, "#"); ok {
			base = cut
		}
		if _, ok := keep[base]; !ok {
			delete(cv.mdCache, k)
		}
	}
}

func (a *app) evictCardViewsLRU() {
	for {
		unmounted := 0
		var oldestID string
		var oldestUsed uint64
		for id, cv := range a.cardViews {
			if cv == nil || cv.mounted > 0 {
				continue
			}
			unmounted++
			if oldestID == "" || cv.lastUsed < oldestUsed {
				oldestID = id
				oldestUsed = cv.lastUsed
			}
		}
		if unmounted <= maxKeptCardViews || oldestID == "" {
			return
		}
		a.releaseCardViewData(oldestID)
		delete(a.cardViews, oldestID)
	}
}

// dropCardView 在终端关闭、休眠或退回纯 shell 时彻底清理 B 面状态、流订阅、轮询与图片缓存。
func (a *app) dropCardView(termID string) {
	cv := a.cardViews[termID]
	wasMounted := cv != nil && cv.mounted > 0
	hadMode := a.cardMode[termID]
	_, hadPersisted := a.state.SessionViewModes[termID]
	delete(a.cardMode, termID)
	if hadPersisted {
		delete(a.state.SessionViewModes, termID)
		if len(a.state.SessionViewModes) == 0 {
			a.state.SessionViewModes = nil
		}
		a.saveStateFile()
	}
	a.releaseCardViewData(termID)
	a.dropChatDraft(termID)
	delete(a.cardViews, termID)
	if hadMode || hadPersisted || wasMounted {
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
	if len(a.state.SessionViewModes) > 0 && (a.loaded || len(a.workspaces) > 0) {
		changed := false
		for id := range a.state.SessionViewModes {
			if _, t := a.findTerminal(id); !canFlipCardMode(t) {
				delete(a.state.SessionViewModes, id)
				changed = true
			}
		}
		if changed {
			if len(a.state.SessionViewModes) == 0 {
				a.state.SessionViewModes = nil
			}
			a.saveStateFile()
		}
	}
	a.pruneChatDrafts()
}

// closeAllCardViews 在切换目标主机或控制身份变更时停止全部 B 面订阅/轮询并释放缓存；
// 对仍在屏幕上挂载的 B 面视图立刻重启，以便新身份就绪后自动自愈重载。
func (a *app) closeAllCardViews() {
	for id, cv := range a.cardViews {
		a.releaseCardViewData(id)
		if cv.mounted > 0 && a.isCardMode(id) {
			a.startCardView(id, cv)
		}
	}
	if len(a.cardMode) > 0 || a.state.DefaultSessionView == sessionViewChat || len(a.state.SessionViewModes) > 0 {
		a.markCardModeDirty()
		a.markCardViewDirty()
		a.markChatLiveDirty()
	}
}

// sessionCardPane 渲染单个活跃 Agent 终端的 B 面结构化对话流：
// 满屏居中阅读流 + 顶部轻量浮动状态胶囊 + 底部统一防重叠浮层栈 + 右上角原生 sessionButtons 胶囊。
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

	a.startCardView(termID, cv)

	box := ui.Column().Key("session-card:"+termID).Style(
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
		// 上半区：居中对话流 + 顶部胶囊 + 右侧迷你轮次导轨 + 回到底部/实时草稿/斜杠补全浮层 + 右上角会话按钮
		ui.Box().Key("session-card-stage:"+termID).Style(
			style.Grow(1),
			style.MinHeight(0),
			style.Width(style.Fill),
			style.Overflow(style.Clip),
		).Children(func() {
			a.cardTranscriptBody(c, termID, cv)
			a.cardFloatingCapsule(c, termID, cv)
			a.cardStreamFloatingFooter(c, cv)
			a.chatSlashFloatingOverlay(c, termID, cv)
			a.reactive(func() {
				_, liveCur := a.findTerminal(termID)
				if liveCur == nil {
					return
				}
				rightmost := paneIdx >= 0 && paneIdx < len(a.cols) && a.cols[paneIdx].right
				if col := a.colOf(termID); col >= 0 && col < len(a.cols) {
					rightmost = a.cols[col].right
				}
				a.chatTimelineRail(c, cv, rightmost)
				a.sessionButtons(liveCur, rightmost)
			})
		})

		// 下半区：结构化停靠栈（Todo 条 + 权限审批卡 + 非 hook 等待卡 + 多行 Composer），绝不遮挡正文末行
		ui.Column().Key("session-card-dock:"+termID).Style(
			style.Width(style.Fill),
			style.Padding(0, 0, 12, 0),
			style.Gap(8),
			style.NoShrink(true),
		).Children(func() {
			a.chatTodoBar(c, cv)
			a.chatPermissionCards(c, termID, cv)
			a.cardWaitingBannerCard(c, termID, cv)
			type composerMountKey struct {
				interactive bool
				theme       *ui.Theme
				locale      string
			}
			ui.DynamicOn(func() composerMountKey {
				a.sigs.cardViewSig().Get()
				return composerMountKey{
					interactive: cv.usingChatStore(),
					theme:       currentTheme(c),
					locale:      c.Locale(),
				}
			}, func(k composerMountKey) {
				if k.interactive {
					a.chatComposerDock(c, termID, cv)
				}
			})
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
		// 远端 remoteInfo 异步就绪或本机热升级后若支持 session.chat.v1，自动从旧版轮询晋升至 ChatStore。
		if !cv.usingChatStore() && a.canUseChatStore() {
			if cv.store != nil && cv.store.State().LegacyFallback {
				cv.store.Close()
				cv.store = nil
			}
			a.releaseLegacyCardViewData(termID)
			a.startCardView(termID, cv)
			return
		}
		if cv.usingChatStore() {
			_, term := a.findTerminal(termID)
			if term != nil {
				status := ""
				if term.AgentState != nil {
					status = term.AgentState.Status
				}
				cv.store.SetWorking(status == agent.StatusWorking || status == agent.StatusWaiting)
				if sid := sessionID(*term); sid != "" {
					cv.store.SyncSession(sid)
				}
				if status != cv.lastStatus || (a.daemon.HistoryGen != 0 && a.daemon.HistoryGen != cv.historyGen) {
					cv.lastStatus = status
					cv.historyGen = a.daemon.HistoryGen
					cv.store.Nudge()
				}
			}
			return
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
// 展示实时状态、Agent 名称、可选实时状态行及一键展开/收起工具开关，不占固定顶栏高度。
func (a *app) cardFloatingCapsule(c *ui.Context, termID string, cv *sessionCardView) {
	type capsuleKey struct {
		agent       string
		status      string
		hasMessages bool
		theme       *ui.Theme
		locale      string
	}
	ui.DynamicOn(func() capsuleKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		_, t := a.findTerminal(termID)
		hasMsgs := cv.detail != nil && len(cv.detail.Messages) > 0
		if cv.usingChatStore() {
			st := cv.store.State()
			hasMsgs = len(st.Messages) > 0 || len(st.Sending) > 0
		}
		k := capsuleKey{
			hasMessages: hasMsgs,
			theme:       currentTheme(c),
			locale:      c.Locale(),
		}
		if t == nil {
			return k
		}
		k.agent = t.Agent
		k.status = a.cardDisplayStatus(*t)
		return k
	}, func(k capsuleKey) {
		if k.agent == "" {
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
			// 全局切换「展开工具 / 收起工具」时清理单组工具覆写，使所有工具组一致响应全局开关；保留思考组折叠态。
			for fid := range cv.opened {
				if strings.Contains(fid, "#k") {
					delete(cv.opened, fid)
				}
			}
			if cv.listEl != nil && cv.listEl.Valid() {
				cv.listEl.HoldPlace()
			}
			a.markCardViewDirty()
		})
		ui.Row().Key("card-capsule-wrap").Style(
			style.Position(style.Absolute),
			style.Top(12),
			style.Left(48),
			style.Right(64),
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
				style.MaxWidth(style.Percent(100)),
				style.Shrink(1),
				style.MinWidth(0),
			)
			elevFloat(pill)
			pill.Children(func() {
				a.cardStatusChip(*liveTerm, k.status)
				a.chatCapsuleLiveStatus(cv)
				smallText("·", p.faint)
				smallText(agentTitle(liveTerm.Agent), style.Palette.TextMuted, style.SingleLine(true), style.NoShrink(true))
				if k.hasMessages {
					smallText("·", p.faint)
					a.cardToolsCapsuleToggle(cv)
				}
				smallText("·", p.faint)
				a.cardViewSegmentedToggle(termID)
			})
		})
	})
}

// chatCapsuleLiveStatus 独立订阅 chatLiveSig 渲染实时状态短句，不触碰列表或全局信号。
func (a *app) chatCapsuleLiveStatus(cv *sessionCardView) {
	ui.DynamicOn(func() string {
		a.sigs.chatLiveSig().Get()
		if !cv.usingChatStore() {
			return ""
		}
		return oneLine(cv.store.Live().StatusLine)
	}, func(line string) {
		if line == "" {
			return
		}
		_, p := curPalette()
		smallText("·", p.faint)
		smallText(line, style.Palette.TextMuted, style.SingleLine(true), style.MaxWidth(220)).Tooltip(line)
	})
}

// cardStreamFloatingFooter 把阅读区底部的「回到底部」胶囊与流式实时草稿卡归入同一纵向栈，
// 停靠在底部输入区之上，彼此独立响应局部信号且绝不重叠。
func (a *app) cardStreamFloatingFooter(c *ui.Context, cv *sessionCardView) {
	ui.Column().Key("card-stream-footer-overlays").Style(
		style.Position(style.Absolute),
		style.Bottom(12),
		style.Left(0),
		style.Right(0),
		style.Align(style.Center),
		style.Padding(0, 24),
		style.Gap(8),
	).PassThrough(true).Children(func() {
		a.cardJumpLatestPill(cv)
		a.chatLiveDraftCard(c, cv)
	})
}

func (a *app) cardJumpLatestPill(cv *sessionCardView) {
	ui.Show(func() bool { return !cv.atEndSig.Get() }, func() {
		_, p := curPalette()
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
			if cv.listEl != nil && cv.listEl.Valid() {
				cv.listEl.ScrollToEnd()
			}
		})
	})
}

// chatLiveDraftCard 独立订阅 chatLiveSig 渲染流式回复草稿，≤4Hz 局部刷新不重建消息列表。
func (a *app) chatLiveDraftCard(c *ui.Context, cv *sessionCardView) {
	type liveKey struct {
		draft string
		theme *ui.Theme
	}
	ui.DynamicOn(func() liveKey {
		a.sigs.chatLiveSig().Get()
		if !cv.usingChatStore() {
			return liveKey{theme: currentTheme(c)}
		}
		return liveKey{
			draft: strings.TrimSpace(cv.store.Live().Draft),
			theme: currentTheme(c),
		}
	}, func(k liveKey) {
		if k.draft == "" {
			return
		}
		_, p := curPalette()
		card := ui.Row().Key("card-live-draft").Style(
			style.Width(style.Fill),
			style.MaxWidth(a.transcriptWidth()),
			style.Background(p.raised),
			style.BorderWidth(hairline),
			style.BorderColor(p.line),
			style.Radius(rCard),
			style.Padding(8, 12),
			style.Gap(8),
			style.Align(style.Stretch),
		)
		elevFloat(card)
		card.Children(func() {
			accentBar(3, style.Palette.Accent)
			ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
				ui.Text(k.draft).Style(
					style.FontSize(fsSmall),
					style.TextColor(style.Palette.TextMuted),
					style.LineHeight(1.5),
					style.MaxLines(4),
				)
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
		if cv.usingChatStore() {
			st := cv.store.State()
			hasItems := len(st.Messages) > 0 || len(st.Sending) > 0
			switch {
			case hasItems:
				k.kind = cardBodyList
			case st.Phase == chatPhaseLoading:
				k.kind = cardBodyLoading
			case st.Phase == chatPhaseFailed:
				k.kind = cardBodyError
				k.errMsg = st.ErrorMsg
			case st.Phase == chatPhaseUnavailable && st.UnavailableCode == rpc.ChatUnavailableReadFailed:
				k.kind = cardBodyError
				k.errMsg = st.ErrorMsg
			default:
				k.kind = cardBodyWaiting
			}
			return k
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
						if cv.usingChatStore() {
							cv.store.Nudge()
							return
						}
						cv.err = ""
						a.fetchSessionCard(termID, false)
					})
				})
			})
		case cardBodyList:
			pane.Children(func() {
				a.cardTranscriptList(c, termID, cv)
			})
		}
	})
}

func (a *app) cardTranscriptList(c *ui.Context, termID string, cv *sessionCardView) {
	_, p := curPalette()
	var lastRows []cardTranscriptRow
	rowsFn := func() []cardTranscriptRow {
		a.sigs.cardViewSig().Get()
		th := currentTheme(c)
		loc := c.Locale()
		if cv.usingChatStore() {
			lastRows = a.buildChatStoreRows(termID, cv, th, loc)
		} else {
			lastRows = a.buildCardTranscriptRows(cv, th, loc)
		}
		return lastRows
	}
	list := ui.List(rowsFn, func(it cardTranscriptRow) cardTranscriptKey {
		kind := it.kind
		// 乐观发送项与转正后的真实消息共享 cardRowEntry 键类型，保证 key 完全一致零闪烁。
		if kind == cardRowSending {
			kind = cardRowEntry
		}
		return cardTranscriptKey{id: it.id, kind: kind}
	}, func(it cardTranscriptRow, _ ui.ListRow) {
		if it.kind == cardRowLoadOlder {
			a.chatLoadOlderRow(cv, it.loadingOlder)
			return
		}
		if !it.legacy {
			a.renderChatStoreRow(termID, cv, it)
			return
		}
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
		cv.atEndSig.Set(true)
		if cv.listEl == list {
			cv.listEl = nil
		}
	})

	// 注册在 ui.List 之后：同一帧内 bindItems 先把 lastRows 写入列表，再对齐前插锚点行或轮次导轨跳转目标。
	ui.Watch(a.sigs.cardViewSig().Get, func(_, _ uint64) {
		if !list.Valid() {
			return
		}
		if scrollID := cv.pendingScrollMsgID; scrollID != "" {
			cv.pendingScrollMsgID = ""
			idx := slices.IndexFunc(lastRows, func(r cardTranscriptRow) bool {
				return r.kind != cardRowLoadOlder && r.msgID == scrollID
			})
			if idx >= 0 {
				list.HoldPlace()
				list.ScrollTo(idx, style.Start)
			}
		}
		anchorID := cv.pendingAnchorMsgID
		if anchorID == "" {
			return
		}
		cv.pendingAnchorMsgID = ""
		idx := slices.IndexFunc(lastRows, func(r cardTranscriptRow) bool {
			return r.kind != cardRowLoadOlder && r.msgID == anchorID
		})
		if idx >= 0 {
			list.HoldPlace()
			if ui.Untrack(func() float32 { return cv.scroll.Y() }) < 80 {
				list.ScrollTo(idx, style.Start)
			}
		}
	})

	// 同步贴底状态到局部信号，供底部浮层栈展示/隐藏「回到底部」胶囊。
	ui.Watch(list.AtEnd, func(atEnd, _ bool) {
		cv.atEndSig.Set(atEnd)
	})

	// 向上滚近顶部时自动触发向上翻旧页（仅在用户从 >=80px 滚入 <80px 时触发，防止短对话空转）。
	ui.Watch(func() float32 {
		return cv.scroll.Y()
	}, func(y, prev float32) {
		if !cv.usingChatStore() {
			return
		}
		if y < 80 && prev >= 80 {
			st := cv.store.State()
			if st.HasMore && !st.LoadingOlder {
				cv.store.LoadOlder()
			}
		}
	})
}

func (a *app) chatLoadOlderRow(cv *sessionCardView, loading bool) {
	m := L()
	a.transcriptColumn(func() {
		ui.Row().Key("card-load-older-wrap").Style(style.Justify(style.Center), style.Padding(4, 0)).Children(func() {
			if loading {
				smallText(m.CardLoadingEarlier(), style.Palette.TextMuted)
				return
			}
			pressable(textButton(m.CardLoadEarlier())).Key("card-load-older").OnClick(func() {
				if cv.usingChatStore() {
					cv.store.LoadOlder()
				}
			})
		})
	})
}

type chatFlatEntry struct {
	id         string
	origID     string
	msgID      string
	role       string // user | assistant | reasoning | tool | system
	text       string
	images     []string
	toolName   string
	isError    bool
	atUnixNano int64
}

func flattenChatMessages(st *chatStoreState) []chatFlatEntry {
	if st == nil || len(st.Messages) == 0 {
		return nil
	}
	out := make([]chatFlatEntry, 0, len(st.Messages))
	for _, m := range st.Messages {
		var atNano int64
		if m.Timestamp != nil && *m.Timestamp != 0 {
			atNano = time.UnixMilli(*m.Timestamp).UnixNano()
		}
		if len(m.Blocks) == 0 {
			continue
		}
		// Codex 等源会把推理或工具直接写成顶层 role；其余源把块混在 assistant 消息内。
		var textBuf []string
		var imgBuf []string
		firstSegIdx := -1
		flushText := func() {
			if len(textBuf) == 0 && len(imgBuf) == 0 {
				return
			}
			joined := strings.TrimSpace(strings.Join(textBuf, "\n\n"))
			imgs := slices.Clone(imgBuf)
			segIdx := firstSegIdx
			textBuf = textBuf[:0]
			imgBuf = imgBuf[:0]
			firstSegIdx = -1
			if joined == "" && len(imgs) == 0 {
				return
			}
			role := m.Role
			if role == "" {
				role = "assistant"
			}
			id := m.ID
			if segIdx > 0 {
				id = m.ID + "#t" + strconv.Itoa(segIdx)
			}
			shownID := id
			if role == "user" && segIdx == 0 {
				shownID = st.ShownAs(m.ID)
			}
			out = append(out, chatFlatEntry{
				id:         shownID,
				origID:     id,
				msgID:      m.ID,
				role:       role,
				text:       joined,
				images:     imgs,
				atUnixNano: atNano,
			})
		}

		for bi, b := range m.Blocks {
			switch {
			case b.Type == "reasoning" || (m.Role == "reasoning" && b.Type == "text"):
				flushText()
				txt := strings.TrimSpace(b.Text)
				if txt == "" {
					continue
				}
				// 无条件带 #r<bi> 后缀，流式单块增长为多块时行键保持稳定不弹回折叠态。
				id := m.ID + "#r" + strconv.Itoa(bi)
				out = append(out, chatFlatEntry{
					id:         id,
					origID:     id,
					msgID:      m.ID,
					role:       "reasoning",
					text:       txt,
					atUnixNano: atNano,
				})
			case b.Type == "tool-call" || b.Type == "tool-result" || (m.Role == "tool" && b.Type == "text"):
				flushText()
				txt := formatChatToolBlock(b)
				if txt == "" {
					continue
				}
				id := m.ID + "#k" + strconv.Itoa(bi)
				out = append(out, chatFlatEntry{
					id:         id,
					origID:     id,
					msgID:      m.ID,
					role:       "tool",
					text:       txt,
					toolName:   b.Name,
					isError:    b.IsError,
					atUnixNano: atNano,
				})
			case b.Type == "image-ref":
				ref := cmp.Or(strings.TrimSpace(b.Path), strings.TrimSpace(b.URL))
				if ref != "" {
					if firstSegIdx < 0 {
						firstSegIdx = bi
					}
					imgBuf = append(imgBuf, ref)
				}
			default:
				if txt := strings.TrimSpace(b.Text); txt != "" {
					if firstSegIdx < 0 {
						firstSegIdx = bi
					}
					textBuf = append(textBuf, txt)
				}
			}
		}
		flushText()
	}
	return out
}

func formatChatToolBlock(b history.ChatBlock) string {
	switch b.Type {
	case "tool-call":
		summary := summarizeToolInput(b.Input)
		name := strings.TrimSpace(b.Name)
		switch {
		case name != "" && summary != "":
			return name + ": " + summary
		case name != "":
			return name
		default:
			return summary
		}
	case "tool-result":
		out := strings.TrimSpace(b.Output)
		if out == "" && b.IsError {
			return "error"
		}
		return out
	default:
		return strings.TrimSpace(b.Text)
	}
}

func summarizeToolInput(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return ""
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil && len(obj) > 0 {
		for _, k := range []string{"command", "cmd", "file_path", "path", "pattern", "query", "url", "prompt"} {
			v, ok := obj[k]
			if !ok || v == nil {
				continue
			}
			switch val := v.(type) {
			case string:
				if s := strings.TrimSpace(val); s != "" {
					return s
				}
			case []any:
				parts := make([]string, 0, len(val))
				for _, elem := range val {
					if s, ok := elem.(string); ok && s != "" {
						parts = append(parts, s)
					}
				}
				if len(parts) > 0 {
					return strings.Join(parts, " ")
				}
			}
		}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return trimmed
}

func (cv *sessionCardView) foldExpanded(foldID, role string) bool {
	if ov, has := cv.opened[foldID]; has {
		return ov
	}
	return role == "tool" && cv.tools
}

func (a *app) buildChatStoreRows(termID string, cv *sessionCardView, th *ui.Theme, loc string) []cardTranscriptRow {
	st := cv.store.State()
	entries := flattenChatMessages(&st)
	mdSz := a.mdSize()
	ag := st.Agent
	if ag == "" {
		if _, t := a.findTerminal(termID); t != nil {
			ag = t.Agent
		}
	}
	sKey := ag + ":" + cmp.Or(st.SessionID, st.TranscriptPath, termID)
	rows := make([]cardTranscriptRow, 0, len(entries)+len(st.Sending)+2)

	if st.HasMore {
		rows = append(rows, cardTranscriptRow{
			id:           "__load_older__",
			kind:         cardRowLoadOlder,
			loadingOlder: st.LoadingOlder,
			theme:        th,
			locale:       loc,
		})
	}

	for i := 0; i < len(entries); {
		e := entries[i]
		if e.role == "reasoning" || e.role == "tool" {
			j := i + 1
			for j < len(entries) && entries[j].role == e.role {
				j++
			}
			foldID := e.origID
			expanded := cv.foldExpanded(foldID, e.role)
			rows = append(rows, cardTranscriptRow{
				id:         foldID,
				origID:     foldID,
				msgID:      e.msgID,
				kind:       cardRowFold,
				isTools:    true,
				role:       e.role,
				toolCount:  j - i,
				expanded:   expanded,
				opened:     expanded,
				agent:      ag,
				sessionKey: sKey,
				mdSize:     mdSz,
				theme:      th,
				locale:     loc,
			})
			if expanded {
				for k := i; k < j; k++ {
					item := entries[k]
					rows = append(rows, cardTranscriptRow{
						id:         item.id,
						origID:     item.origID,
						msgID:      item.msgID,
						kind:       cardRowEntry,
						role:       item.role,
						text:       item.text,
						toolName:   item.toolName,
						isError:    item.isError,
						atUnixNano: item.atUnixNano,
						agent:      ag,
						sessionKey: sKey,
						mdSize:     mdSz,
						theme:      th,
						locale:     loc,
					})
				}
			}
			i = j
			continue
		}
		flash := cv.flashMsgID != "" && e.msgID == cv.flashMsgID && time.Now().Before(cv.flashUntil)
		rows = append(rows, cardTranscriptRow{
			id:         e.id,
			origID:     e.origID,
			msgID:      e.msgID,
			kind:       cardRowEntry,
			role:       e.role,
			text:       e.text,
			imagePaths: strings.Join(e.images, "\x00"),
			atUnixNano: e.atUnixNano,
			flash:      flash,
			agent:      ag,
			sessionKey: sKey,
			mdSize:     mdSz,
			theme:      th,
			locale:     loc,
		})
		i++
	}

	for _, s := range st.Sending {
		var atNano int64
		if !s.SentAt.IsZero() {
			atNano = s.SentAt.UnixNano()
		}
		displayText := s.Text
		if len(s.ImagePaths) > 0 {
			displayText = s.Caption
		}
		rows = append(rows, cardTranscriptRow{
			id:          s.ID,
			origID:      s.ID,
			msgID:       s.ID,
			kind:        cardRowSending,
			role:        "user",
			text:        displayText,
			imagePaths:  strings.Join(s.ImagePaths, "\x00"),
			atUnixNano:  atNano,
			sending:     true,
			unconfirmed: s.Unconfirmed,
			agent:       ag,
			sessionKey:  sKey,
			mdSize:      mdSz,
			theme:       th,
			locale:      loc,
		})
	}
	return rows
}

func (a *app) chatFoldButton(cv *sessionCardView, key, foldID, role string, rotated bool, lead *ui.SVG, label string) ui.Element {
	_, p := curPalette()
	row := ui.Row().Key(key).Style(
		style.Height(sz(26)),
		style.Padding(0, 8),
		style.Gap(6),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Background(style.Transparent),
		style.Hover(style.Background(p.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label)
	row.Children(func() {
		if lead != nil {
			styledIcon(lead, fsSmall, p.faint)
		}
		mutedText(label, style.FontWeight(style.Weight(fwMedium)))
		a.chevronIcon("chat-fold:"+foldID, rotated, fsSmall, p.faint)
	})
	row.OnClick(func() {
		if cv.opened == nil {
			cv.opened = map[string]bool{}
		}
		next := !cv.foldExpanded(foldID, role)
		defaultOpen := role == "tool" && cv.tools
		if next == defaultOpen {
			delete(cv.opened, foldID)
		} else {
			cv.opened[foldID] = next
		}
		if cv.listEl != nil && cv.listEl.Valid() {
			cv.listEl.HoldPlace()
		}
		a.markCardViewDirty()
	})
	return row
}

func (cv *sessionCardView) chatMarkdown(msgID, text string) []mdBlock {
	if cv.mdCache == nil {
		cv.mdCache = map[string]cachedChatMD{}
	}
	h := fnv64String(text)
	if cached, ok := cv.mdCache[msgID]; ok && cached.hash == h {
		return cached.blocks
	}
	if len(cv.mdCache) >= maxChatMDCache {
		cv.pruneMDCache()
		if len(cv.mdCache) >= maxChatMDCache {
			cv.mdCache = make(map[string]cachedChatMD, 32)
		}
	}
	blocks := parseHistoryMarkdown(strings.TrimSpace(text))
	cv.mdCache[msgID] = cachedChatMD{hash: h, blocks: blocks}
	return blocks
}

func fnv64String(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))
	return h.Sum64()
}

func (a *app) chatImagesFor(termID string, cv *sessionCardView) *mdImages {
	if cv == nil {
		return nil
	}
	root := ""
	if w, _ := a.findTerminal(termID); w != nil && filepath.IsAbs(w.Path) {
		root = w.Path
	}
	if root == "" && cv.store != nil {
		if tp := cv.store.State().TranscriptPath; filepath.IsAbs(tp) {
			root = filepath.Dir(tp)
		}
	}
	if !filepath.IsAbs(root) {
		return nil
	}
	if cv.chatImgs != nil && cv.chatImgRoot == root && cv.chatImgReq.current() {
		return cv.chatImgs
	}
	cv.closeChatImages()
	r := a.request()
	if !r.current() {
		return nil
	}
	l := newMDImages(root, root)
	if r.targetFiles() {
		l.request = r
		l.readLocal = l.readTargetImage
	} else {
		local := &mdImages{dir: root, root: root}
		l.readLocal = func(src string) ([]byte, string, error) {
			if l.ctx.Err() != nil || !r.current() {
				return nil, "", context.Canceled
			}
			// 用户附件或系统截图可能位于临时目录或会话根之外的绝对路径，先尝试本地路径读取。
			if filepath.IsAbs(src) {
				u := url.URL{Scheme: "file", Path: src}
				data, name, err := local.read(u.String())
				if l.ctx.Err() != nil || !r.current() {
					return nil, "", context.Canceled
				}
				return data, name, err
			}
			path, err := targetImagePath(root, root, src)
			if err != nil {
				return nil, "", err
			}
			u := url.URL{Scheme: "file", Path: root + "/" + path}
			data, name, err := local.read(u.String())
			if l.ctx.Err() != nil || !r.current() {
				return nil, "", context.Canceled
			}
			return data, name, err
		}
	}
	cv.chatImgs = l
	cv.chatImgRoot = root
	cv.chatImgReq = r
	return l
}

// renderChatImageRefs 直接经 mdView.image 渲染消息附带的 image-ref 列表，
// 既支持用户气泡出图，也避免含空格与圆括号的 macOS 截图路径在 Markdown 语法中解析断裂。
func (a *app) renderChatImageRefs(termID string, cv *sessionCardView, joined string) {
	if joined == "" {
		return
	}
	imgs := a.chatImagesFor(termID, cv)
	mv := mdView{size: a.mdSize(), imgs: imgs}
	paths := strings.Split(joined, "\x00")
	ui.Column().Style(style.Gap(6)).Children(func() {
		for _, p := range paths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			mv.image(&mdImg{src: p, alt: filepath.Base(p)}, "", true)
		}
	})
}

func (a *app) renderChatStoreRow(termID string, cv *sessionCardView, it cardTranscriptRow) {
	if it.kind == cardRowFold {
		a.transcriptColumn(func() {
			if it.role == "reasoning" {
				a.chatFoldButton(cv, "think", it.id, it.role, it.expanded, iconSparkles, L().HistoryRoleReasoning()).
					Style(style.AlignSelf(style.Start))
				return
			}
			a.chatFoldButton(cv, "tools", it.id, it.role, it.expanded, iconTerminal, L().HistoryToolCalls(it.toolCount)).
				Style(style.AlignSelf(style.Start))
		})
		return
	}

	t, p := curPalette()
	var at time.Time
	if it.atUnixNano != 0 {
		at = time.Unix(0, it.atUnixNano)
	}
	text := strings.TrimSpace(it.text)

	a.transcriptColumn(func() {
		switch it.role {
		case "user":
			bg := p.band
			if t.Dark {
				bg = p.raised
			}
			if it.flash {
				bg = soft(t, p.honey)
			}
			border := p.line
			if it.unconfirmed {
				border = p.honey
			}
			box := ui.Column().Style(
				style.AlignSelf(style.End),
				style.MaxWidth(a.transcriptWidth()*0.8),
				style.Padding(12, 16),
				style.Gap(6),
				style.Radius(rCard),
				style.Background(bg),
				style.BorderWidth(hairline),
				style.BorderColor(border),
			)
			if !at.IsZero() {
				box.Tooltip(L().AppDateTime(at.Local()))
			}
			box.Children(func() {
				if text != "" {
					ui.Text(text).Style(style.FontSize(a.mdSize()), style.LineHeight(1.55)).Selectable()
				}
				if it.imagePaths != "" {
					a.renderChatImageRefs(termID, cv, it.imagePaths)
				}
				if it.unconfirmed {
					m := L()
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
						smallText(m.CardUnconfirmedSend(), p.honey)
						pressable(compactButton(m.ChatResendEnter())).Key("chat-resend-enter-" + it.id).OnClick(func() {
							a.resendChatEnter(termID, cv)
						})
						pressable(compactButton(m.CardHandleInTerminal())).Key("chat-unconfirmed-term-" + it.id).OnClick(func() {
							a.setCardMode(termID, false)
						})
					})
				}
			})

		case "reasoning":
			row := ui.Row().Style(style.Padding(6, 12), style.Gap(12), style.Radius(rControl), style.Align(style.Stretch))
			row.Children(func() {
				accentBar(2, p.line)
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.LineHeight(1.55)).Selectable()
				})
			})

		case "tool":
			card := ui.Column().Style(
				style.Padding(8, 12),
				style.Gap(6),
				style.Radius(rControl),
				style.Background(p.code),
				style.BorderWidth(hairline),
				style.BorderColor(p.line),
			)
			card.Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					styledIcon(iconTerminal, fsSmall, p.faint)
					label := cmp.Or(it.toolName, L().HistoryRoleTool())
					smallText(label, style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)))
					ui.Spacer()
					if !at.IsZero() {
						smallText(L().AppDateTime(at.Local()), p.faint, style.FontFeatures("tnum"))
					}
				})
				textCol := style.Palette.TextMuted
				if it.isError {
					textCol = p.honey
				}
				ui.Text(text).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(textCol), style.MaxLines(6), style.LineHeight(1.45)).Selectable()
			})

		case "assistant":
			box := ui.Column().Style(style.Padding(8, 4), style.Gap(8), style.Radius(rCard))
			box.Children(func() {
				if text != "" {
					ui.Column().Selectable().Children(func() {
						mdView{size: a.mdSize(), imgs: a.chatImagesFor(termID, cv)}.page(cv.chatMarkdown(it.origID, text))
					})
				}
				if it.imagePaths != "" {
					a.renderChatImageRefs(termID, cv, it.imagePaths)
				}
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					if it.agent != "" {
						agentTile(it.agent, smallIcon())
					}
					smallText(roleName(L(), it.role, it.agent), p.faint, style.FontWeight(style.Weight(fwMedium)))
					if !at.IsZero() {
						smallText(L().AppDateTime(at.Local()), p.faint, style.FontFeatures("tnum"))
					}
				})
			})

		default:
			box := ui.Column().Style(style.Padding(8, 12), style.Gap(6), style.Radius(rCard))
			box.Children(func() {
				if text != "" {
					ui.Text(text).Style(style.FontSize(a.mdSize()), style.LineHeight(1.55)).Selectable()
				}
				if it.imagePaths != "" {
					a.renderChatImageRefs(termID, cv, it.imagePaths)
				}
			})
		}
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
		rowID := "legacy-" + strconv.Itoa(it.msg.Seq)
		if it.tools != nil {
			expanded := i+1 < len(items) && items[i+1].tools == nil && items[i+1].msg.Seq == it.tools[0].Seq
			subCount := 0
			for _, tm := range it.tools {
				if tm.ChildPath != "" {
					subCount++
				}
			}
			rows = append(rows, cardTranscriptRow{
				id:            rowID,
				origID:        rowID,
				msgID:         rowID,
				kind:          cardRowFold,
				legacy:        true,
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
			id:         rowID,
			origID:     rowID,
			msgID:      rowID,
			kind:       cardRowEntry,
			legacy:     true,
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

// cardWaitingBannerCard 在非 hook 等待确认或交互输入时展示琥珀操作卡；
// 若已由结构化权限审批卡承接（len(st.Permissions) > 0），自动让位避免重复提示。
func (a *app) cardWaitingBannerCard(c *ui.Context, termID string, cv *sessionCardView) {
	type waitKey struct {
		waiting bool
		msg     string
		hk      string
		theme   *ui.Theme
		locale  string
	}
	ui.DynamicOn(func() waitKey {
		a.sigs.track()
		a.sigs.cardViewSig().Get()
		_, t := a.findTerminal(termID)
		k := waitKey{
			hk:     a.keyText("toggleCardView"),
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
		if cv.chatHasPendingPermissions() {
			return k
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
		a.transcriptColumn(func() {
			card := ui.Row().Key("card-waiting-banner").Style(
				style.Width(style.Fill),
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

// --- 旧版回退路径（history.show）：供旧远端常驻进程与兼容测试使用

func (a *app) cardPollNeeded(cv *sessionCardView, fromTimer bool) bool {
	if cv == nil || cv.mounted <= 0 || !a.isCardMode(cv.termID) || cv.usingChatStore() {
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
	if cv == nil || cv.mounted <= 0 || !a.isCardMode(termID) || cv.usingChatStore() {
		return
	}
	if cv.pollStop != nil {
		return
	}
	c := a.uiContext()
	if c == nil {
		return
	}
	cv.pollStop = c.After(cardPollInterval, func() {
		cv.pollStop = nil
		if cv.mounted <= 0 || !a.isCardMode(termID) || cv.usingChatStore() {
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
	if cv == nil || cv.mounted <= 0 || !a.isCardMode(termID) || cv.usingChatStore() {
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
