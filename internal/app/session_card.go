package app

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"hash"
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
	// cardStreamTopPad 为对话流顶部保留呼吸留白，兼顾顶部悬浮加载胶囊（Top 6 + 高度 24 <= 32）不遮挡首条消息。
	cardStreamTopPad = 32
	// cardStreamBottomPad 为阅读流底部保留舒适留白（底部输入与浮层已迁入独立 flex 停靠区，不再盖住正文）。
	cardStreamBottomPad = 24
	// cardChatEstimatedRowH 为对话流虚拟列表提供贴近气泡/步骤卡均高的初始估高，避免默认 ~28px 造成滚动条大幅跳变。
	cardChatEstimatedRowH = 180
	// cardAutoLoadOlderPx / cardAutoLoadOlderRows 控制向上滚动时的提前预加载窗口。
	cardAutoLoadOlderPx   = 400
	cardAutoLoadOlderRows = 4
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
	store                *chatStore
	opened               map[string]bool // stepGroupID -> 显式展开/收起覆盖
	toolOpened           map[string]bool // stepID / think:<id> -> 单步详情展开态
	changedOpen          map[string]bool // turnID -> 本轮改动文件卡展开态
	changedFileOpen      map[string]bool // turnID|path -> 单文件 Diff 展开态
	todoOpen             map[string]bool // turnID -> 本轮任务清单归档卡展开态
	chatModel            *chatTranscriptModel
	chatModelKey         chatModelCacheKey
	copiedKey            string
	copiedSig            *ui.Signal[string]
	copiedStop           func()
	mdCache              map[string]cachedChatMD
	chatImgs             *mdImages
	chatImgRoot          string
	chatImgReq           appRequest
	chatRefImgs          *mdImages
	chatRefImgRoot       string
	chatRefImgReq        appRequest
	chatRefImgSupports   bool
	lastGen              int
	lastPrependSeq       uint64
	pendingAnchorMsgID   string
	pendingPrependManual bool
	pendingScrollMsgID   string
	pendingScrollRowID   string
	pendingScrollAlign   style.Alignment
	flashMsgID           string
	flashUntil           time.Time
	flashStop            func()
	chatSessionID        string
	chatTranscriptPath   string
	lastIncomingMsgs     int
	unreadAway           int
	unreadAwaySig        *ui.Signal[int]
	activeTurnSig        *ui.Signal[string]
	visibleTurnsSig      *ui.Signal[chatVisibleTurnRange]
	fadeInPending        bool
	paneEl               ui.Element

	// M3/M4/M5 双向交互输入、排队托盘、图片大图预览、页内查找与终端速览状态
	comp                chatComposerState
	compSig             *ui.Signal[uint64]
	todoSeen            bool
	todoAllDone         bool
	todoCollapsed       bool
	todoLastSig         uint64
	todoDismissedSig    uint64
	todoAutoHideSig     uint64
	todoAutoHidePending bool
	todoAutoHideStop    func()
	bgTasksSeen         bool
	bgTasksAllDone      bool
	bgTasksCollapsed    bool
	bgTasksLastSig      uint64
	bgTasksDismissedSig uint64
	bgTasksExpireSig    uint64
	bgTasksExpireStop   func()
	queueCollapsed      bool
	queueBusy           map[string]bool
	queueRevSig         *ui.Signal[uint64]
	queueThumbs         map[string]*ui.Bitmap
	queueThumbPending   map[string]bool
	lightbox            chatLightboxState
	lastWorkDisp        string
	workingHandoff      chatWorkingHandoffState
	permBusy            map[string]bool
	permErr             map[string]string
	permExpanded        map[string]bool
	permFeedback        string
	permFeedbackStop    func()
	permUIRev           uint64
	permFocusID         string
	permFocusIdx        int
	permFocusScroll     bool
	findOpen            bool
	findOpenSig         *ui.Signal[bool]
	findFocusSig        *ui.Signal[uint64]
	findInputEl         *ui.TextInputElement
	findFocused         bool
	findQuery           string
	findCur             int
	findFocus           bool
	findAnimated        bool
	findMatches         []chatFindMatch
	findSig             *ui.Signal[uint64]
	termPeekOpen        bool
	termPeekOpenSig     *ui.Signal[bool]
	termPeekLoading     bool
	termPeekLines       []string
	termPeekErr         string
	termPeekSeq         uint64
	termPeekSig         *ui.Signal[uint64]

	// 只读历史会话模式（全局历史 / 工作区历史标签 / 休眠固定会话预览复用同一套步骤时间线、Diff 与导轨）
	readOnly          bool
	historyDetail     *historyDetail
	historySubagents  map[string][]history.Message
	historyQueryWords []string
	historyHitSeq     int
	historyHitRowID   string
	onLoadOlder       func(manual bool)
	revSig            *ui.Signal[uint64]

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

	atEndSig *ui.Signal[bool]
	scroll   *ui.ScrollState
	listEl   *ui.ListElement[cardTranscriptRow, cardTranscriptKey]
}

type cardRowKind uint8

const (
	cardRowFold cardRowKind = iota
	cardRowStepGroup
	cardRowEntry
	cardRowSending
	cardRowWorking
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
	id             string
	origID         string
	msgID          string
	kind           cardRowKind
	legacy         bool
	seq            int
	isTools        bool
	role           string
	text           string
	imagePaths     string // 多个 image-ref 路径以 \x00 连接，保持值可比较且不受空格/括号影响
	atUnixNano     int64
	child          string
	childPath      string
	toolCount      int
	toolSubagents  int
	expanded       bool
	opened         bool
	hit            bool
	sending        bool
	unconfirmed    bool
	flash          bool
	working        bool
	workingHandoff bool
	changedOpen    bool
	todoOpen       bool
	stepSig        uint64
	toolOpenSig    uint64
	turnEndSig     uint64
	subagentSig    uint64
	taskLinkSig    uint64
	findQuery      string
	findCurrent    bool
	agent          string
	sessionKey     string
	imageReq       uint64
	mdSize         float32
	theme          *ui.Theme
	locale         string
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

func (a *app) canUseChatQueue() bool {
	return a.canUseChatStore() && a.supportsTargetFeature("session.chat.queue.v1")
}

func (cv *sessionCardView) usingChatStore() bool {
	return cv != nil && cv.store != nil && !cv.store.State().LegacyFallback
}

func (cv *sessionCardView) closeMDImages() {
	if cv != nil && cv.chatImgs != nil {
		cv.chatImgs.close()
		cv.chatImgs = nil
		cv.chatImgRoot = ""
		cv.chatImgReq = appRequest{}
	}
}

func (cv *sessionCardView) closeChatRefImages() {
	if cv == nil {
		return
	}
	if cv.chatRefImgs != nil {
		cv.chatRefImgs.close()
		cv.chatRefImgs = nil
	}
	cv.chatRefImgRoot = ""
	cv.chatRefImgReq = appRequest{}
	cv.chatRefImgSupports = false
}

func (cv *sessionCardView) closeChatImages() {
	cv.closeMDImages()
	cv.closeChatRefImages()
}

func (a *app) ensureCardView(termID string) *sessionCardView {
	if a.cardViews == nil {
		a.cardViews = map[string]*sessionCardView{}
	}
	cv := a.cardViews[termID]
	if cv == nil {
		cv = &sessionCardView{
			termID:          termID,
			scroll:          ui.NewScrollState(),
			copiedSig:       ui.NewSignal(""),
			atEndSig:        ui.NewSignal(true),
			unreadAwaySig:   ui.NewSignal(0),
			activeTurnSig:   ui.NewSignal(""),
			visibleTurnsSig: ui.NewSignal(chatVisibleTurnRange{}),
			findOpenSig:     ui.NewSignal(false),
			findFocusSig:    ui.NewSignal(uint64(1)),
			findSig:         ui.NewSignal(uint64(1)),
			termPeekOpenSig: ui.NewSignal(false),
			termPeekSig:     ui.NewSignal(uint64(1)),
		}
		a.cardViews[termID] = cv
	}
	a.cardViewClock++
	cv.lastUsed = a.cardViewClock
	if cv.scroll == nil {
		cv.scroll = ui.NewScrollState()
	}
	if cv.copiedSig == nil {
		cv.copiedSig = ui.NewSignal(cv.copiedKey)
	}
	if cv.atEndSig == nil {
		cv.atEndSig = ui.NewSignal(true)
	}
	if cv.unreadAwaySig == nil {
		cv.unreadAwaySig = ui.NewSignal(cv.unreadAway)
	}
	if cv.activeTurnSig == nil {
		cv.activeTurnSig = ui.NewSignal("")
	}
	if cv.visibleTurnsSig == nil {
		cv.visibleTurnsSig = ui.NewSignal(chatVisibleTurnRange{})
	}
	if cv.findOpenSig == nil {
		cv.findOpenSig = ui.NewSignal(cv.findOpen)
	}
	if cv.findFocusSig == nil {
		cv.findFocusSig = ui.NewSignal(uint64(1))
	}
	if cv.findSig == nil {
		cv.findSig = ui.NewSignal(uint64(1))
	}
	if cv.termPeekOpenSig == nil {
		cv.termPeekOpenSig = ui.NewSignal(cv.termPeekOpen)
	}
	if cv.termPeekSig == nil {
		cv.termPeekSig = ui.NewSignal(uint64(1))
	}
	if cv.queueRevSig == nil {
		cv.queueRevSig = ui.NewSignal(uint64(1))
	}
	cv.initLightbox()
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
					cv.toolOpened = nil
					cv.changedOpen = nil
					cv.changedFileOpen = nil
					cv.todoOpen = nil
					cv.chatModel = nil
					cv.chatModelKey = chatModelCacheKey{}
					cv.mdCache = nil
					cv.pendingAnchorMsgID = ""
					cv.pendingScrollRowID = ""
					cv.unreadAway = 0
					if cv.atEndSig != nil {
						cv.atEndSig.Set(true)
					}
					if cv.unreadAwaySig != nil {
						cv.unreadAwaySig.Set(0)
					}
					if cv.activeTurnSig != nil {
						cv.activeTurnSig.Set("")
					}
					if cv.visibleTurnsSig != nil {
						cv.visibleTurnsSig.Set(chatVisibleTurnRange{})
					}
					cv.lastIncomingMsgs = st.IncomingMsgs
					cv.findOpen = false
					cv.findAnimated = false
					cv.findMatches = nil
					cv.findCur = 0
					if cv.findOpenSig != nil {
						cv.findOpenSig.Set(false)
					}
					cv.bumpFind()
					cv.termPeekOpen = false
					cv.termPeekLoading = false
					cv.termPeekLines = nil
					cv.termPeekErr = ""
					cv.termPeekSeq++
					if cv.termPeekOpenSig != nil {
						cv.termPeekOpenSig.Set(false)
					}
					cv.bumpTermPeek()
					cv.permFocusID = ""
					cv.permFocusIdx = 0
					cv.comp.cites = nil
					cv.comp.histIdx = -1
					cv.comp.histSavedDraft = ""
					cv.bumpComp()
					cv.resetTodoState()
					cv.resetBGTasksState()
					cv.resetQueueUIState(true)
					cv.resetWorkingHandoff()
					cv.closeChatImages()
					cv.chatSessionID = st.SessionID
					cv.chatTranscriptPath = st.TranscriptPath
					if cv.listEl != nil && cv.listEl.Valid() {
						cv.listEl.ScrollToEnd()
					}
				}
			}
			if st.IncomingMsgs > cv.lastIncomingMsgs {
				delta := st.IncomingMsgs - cv.lastIncomingMsgs
				cv.lastIncomingMsgs = st.IncomingMsgs
				if cv.atEndSig != nil && !cv.atEndSig.Peek() {
					cv.unreadAway += delta
					if cv.unreadAwaySig != nil {
						cv.unreadAwaySig.Set(cv.unreadAway)
					}
				}
			} else if st.IncomingMsgs < cv.lastIncomingMsgs {
				cv.lastIncomingMsgs = st.IncomingMsgs
			}
			if st.PrependSeq != cv.lastPrependSeq {
				cv.lastPrependSeq = st.PrependSeq
				cv.pendingAnchorMsgID = st.PrependAnchorID
				cv.pendingPrependManual = st.PrependManual
				if cv.listEl != nil && cv.listEl.Valid() {
					cv.listEl.HoldPlace()
				}
			}
			// 查找栏打开期间在主线程回调中提前刷新模型与命中集，避免在 ui.List 受管作用域内写信号。
			if cv.findOpen {
				turnActive := a.chatTerminalTurnActive(termID)
				cacheKey := chatModelCacheKey{
					gen:         st.Generation,
					prependSeq:  st.PrependSeq,
					appendCount: st.AppendCount,
					endOffset:   st.EndOffset,
					msgCount:    len(st.Messages),
					turnActive:  turnActive,
				}
				if cv.chatModel == nil || cv.chatModelKey != cacheKey {
					cv.chatModel = buildChatTranscriptModel(&st, turnActive)
					cv.chatModelKey = cacheKey
				}
				a.recomputeChatFind(cv, false, false)
				cv.bumpFind()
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
		cv.fadeInPending = true
		if a.linkCard != nil && (a.linkCard.term == "" || a.linkCard.term == termID) {
			a.linkCard = nil
		}
		a.recordSessionViewMode(termID, true)
		a.focusTerm = true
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
	cv.toolOpened = nil
	cv.changedOpen = nil
	cv.changedFileOpen = nil
	cv.todoOpen = nil
	cv.chatModel = nil
	cv.chatModelKey = chatModelCacheKey{}
	cv.mdCache = nil
	cv.pendingAnchorMsgID = ""
	cv.pendingScrollRowID = ""
	cv.unreadAway = 0
	cv.lastIncomingMsgs = 0
	if cv.atEndSig != nil {
		cv.atEndSig.Set(true)
	}
	if cv.unreadAwaySig != nil {
		cv.unreadAwaySig.Set(0)
	}
	if cv.activeTurnSig != nil {
		cv.activeTurnSig.Set("")
	}
	if cv.visibleTurnsSig != nil {
		cv.visibleTurnsSig.Set(chatVisibleTurnRange{})
	}
	cv.findOpen = false
	cv.findAnimated = false
	cv.findMatches = nil
	cv.findCur = 0
	if cv.findOpenSig != nil {
		cv.findOpenSig.Set(false)
	}
	cv.bumpFind()
	cv.termPeekLines = nil
	cv.termPeekErr = ""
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
	cv.resetQueueUIState(false)
	cv.closeChatImages()
	a.closeDiscImageOwnedBy("term:" + termID)
	if a.linkCard != nil && (a.linkCard.term == "" || a.linkCard.term == termID) {
		a.linkCard = nil
	}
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
// 满屏居中阅读流 + 右侧迷你轮次导轨与会话按钮 + 底部结构化停靠栈（状态横幅区 + 自增高 Composer）。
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

	inFocusedPane := func() bool {
		if col := a.colOf(termID); col >= 0 {
			return col == a.pane
		}
		return paneIdx == a.pane
	}

	box := ui.Column().Key("session-card:"+termID).Style(
		style.Grow(1),
		style.MinHeight(0),
		style.Background(func() style.Color {
			_, p := curPalette()
			return p.card
		}),
		style.Overflow(style.Clip),
	).Focusable().FocusRing(false)
	if cv.fadeInPending {
		cv.fadeInPending = false
		if !reduceMotion(c) {
			chatPaneFadeIn(box)
		}
	}
	cv.paneEl = box
	ui.OnCleanup(func() {
		if cv.paneEl == box {
			cv.paneEl = ui.Element{}
		}
	})
	box.OnKey(func(ev ui.KeyEvent) bool {
		return a.cardPaneKey(wsID, termID, box, ev)
	})
	// 为焦点分栏注册窗口级查找快捷键（⌘F / ⌘G / ⇧⌘G），保证焦点落在侧栏或顶栏时与 paneFindActive 门控一致。
	type chatFindShortcutKey struct {
		open      bool
		focusPane bool
		keysVer   int
	}
	ui.DynamicOn(func() chatFindShortcutKey {
		a.sigs.track()
		open := cv.findOpenSig != nil && cv.findOpenSig.Get()
		return chatFindShortcutKey{
			open:      open,
			focusPane: inFocusedPane(),
			keysVer:   a.keysVer,
		}
	}, func(k chatFindShortcutKey) {
		if !k.focusPane {
			return
		}
		a.bindShortcut("editor.find", func() {
			if !a.focusInOtherPane() {
				a.openChatFind(cv)
			}
		})
		if !k.open {
			return
		}
		a.bindShortcut("editor.findNext", func() {
			if !a.focusInOtherPane() {
				a.stepChatFind(cv, 1)
			}
		})
		a.bindShortcut("editor.findPrevious", func() {
			if !a.focusInOtherPane() {
				a.stepChatFind(cv, -1)
			}
		})
	})
	box.OnFileDrop(func(dropped []string) {
		if len(dropped) == 0 || !cv.usingChatStore() {
			return
		}
		a.attachChatComposerPaths(termID, cv, dropped)
	})
	box.Children(func() {
		// 上半区：居中对话流 + 右侧迷你轮次导轨 + 回到底部/实时草稿/斜杠补全/页内查找/终端速览浮层 + 右上角会话按钮
		ui.Box().Key("session-card-stage:"+termID).Style(
			style.Grow(1),
			style.MinHeight(sz(120)),
			style.Width(style.Fill),
			style.Overflow(style.Clip),
		).Children(func() {
			a.cardTranscriptBody(c, termID, cv)
			a.chatLoadOlderOverlay(c, cv)
			a.cardStreamFloatingFooter(c, termID, cv)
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
			a.chatFindBar(c, termID, cv, paneIdx, inFocusedPane)
			a.chatTermPeekOverlay(c, termID, cv)
			a.chatImageLightbox(c, termID, cv)
		})

		// 下半区：结构化停靠栈（受限高保护的上层状态横幅区 + 固定不压缩的多行 Composer），矮窗/上下分栏不压扁阅读区也不裁切输入栏
		ui.Column().Key("session-card-dock:"+termID).Style(
			style.Width(style.Fill),
			style.Padding(0, 0, 12, 0),
			style.Gap(8),
			style.Shrink(1),
			style.MinHeight(0),
		).Children(func() {
			ui.ScrollView().Key("session-card-dock-banners:"+termID).Style(
				style.Width(style.Fill),
				style.Shrink(1),
				style.MinHeight(0),
				style.MaxHeight(sz(440)),
			).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
					a.chatTodoBar(c, termID, cv)
					a.chatTasksBar(c, termID, cv)
					a.chatPermissionCards(c, termID, cv)
					a.cardWaitingBannerCard(c, termID, cv)
				})
			})
			a.chatQueueTray(c, termID, cv)
			type composerMountKey struct {
				interactive bool
				theme       *ui.Theme
				locale      string
			}
			// 输入卡显式 NoShrink，确保矮窗或上下分栏压缩高度时仅折叠上方 banners 滚动区，底栏绝不被裁切。
			ui.Box().Key("session-card-dock-composer:"+termID).Style(
				style.Width(style.Fill),
				style.NoShrink(true),
			).Children(func() {
				ui.DynamicOn(func() composerMountKey {
					a.sigs.cardViewSig().Get()
					return composerMountKey{
						interactive: cv.usingChatStore(),
						theme:       currentTheme(c),
						locale:      c.Locale(),
					}
				}, func(k composerMountKey) {
					if k.interactive {
						findHoldsFocus := cv.findOpen && (cv.findFocus || cv.findFocused || (cv.findInputEl != nil && cv.findInputEl.Valid() && cv.findInputEl.Focused()))
						a.chatComposerDock(c, termID, cv, inFocusedPane() && a.renaming == "" && !findHoldsFocus)
					}
				})
			})
		})
		// 链接操作浮卡（复用终端 A 面 linkCard，挂在会话面板顶层避免被滚动区裁切）
		a.reactive(func() {
			a.linkCardView(box, termID)
		})
	})

	focusChatPane := func() {
		if in := cv.comp.inputEl; in != nil && in.Valid() {
			in.Focus()
			return
		}
		box.Focus()
	}
	if inFocusedPane() {
		box.AutoFocus()
		if a.focusTerm {
			a.focusTerm = false
			if a.renaming == "" {
				focusChatPane()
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
				focusChatPane()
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
		workDisp := a.chatWorkingDisplayStatus(termID, cv)
		workDispChanged := workDisp != cv.lastWorkDisp
		if workDispChanged {
			cv.lastWorkDisp = workDisp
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
					statusChanged := status != cv.lastStatus
					cv.lastStatus = status
					cv.historyGen = a.daemon.HistoryGen
					cv.store.Nudge()
					if statusChanged || workDispChanged {
						a.markCardViewDirty()
						return
					}
				}
			}
			if workDispChanged {
				a.markCardViewDirty()
			}
			return
		}
		if workDispChanged {
			a.markCardViewDirty()
		}
		if a.cardPollNeeded(cv, false) {
			a.fetchSessionCard(termID, cv.detail != nil)
		}
		a.scheduleCardPoll(termID)
	})
}

// cardPaneKey 在 B 面获焦时承接与 A 面终端对等的分栏管理快捷键（⌘D / ⇧⌘D / ⌘W / ⌘[ / ⌘]）、
// 对话内查找（⌘F / ⌘G / ⇧⌘G）、审批键盘快选（↑/↓/Enter / 1–4）及浮层 Esc 关闭。
func (a *app) cardPaneKey(wsID, termID string, paneEl ui.Element, ev ui.KeyEvent) bool {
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
	cv := a.cardViews[termID]
	// 仅在键盘焦点位于面板自身或空 Composer 输入框时允许转发权限快选，避免 Tab 聚焦其他按钮按 Enter 误裁决。
	permFocusAllowed := cv != nil && (paneEl.Focused() || (cv.comp.inputEl != nil && cv.comp.inputEl.Valid() && cv.comp.inputEl.Focused()))
	switch {
	case ev.Mods == 0 && ev.Key == ui.KeyEscape && a.linkCard != nil && (a.linkCard.term == "" || a.linkCard.term == termID):
		a.linkCard = nil
		a.markDirty()
		return true
	case cv != nil && ev.Mods == 0 && ev.Key == ui.KeyEscape && cv.termPeekOpen:
		a.closeChatTermPeek(cv)
		return true
	case cv != nil && ev.Mods == 0 && ev.Key == ui.KeyEscape && cv.findOpen:
		a.closeChatFind(cv)
		return true
	case cv != nil && a.keyIs("editor.find", ev.Mods, ev.Key):
		a.openChatFind(cv)
		return true
	case cv != nil && cv.findOpen && a.keyIs("editor.findNext", ev.Mods, ev.Key):
		a.stepChatFind(cv, 1)
		return true
	case cv != nil && cv.findOpen && a.keyIs("editor.findPrevious", ev.Mods, ev.Key):
		a.stepChatFind(cv, -1)
		return true
	case permFocusAllowed && a.handleChatPermKey(termID, cv, ev.Key, ev.Mods):
		return true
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

// cardStreamFloatingFooter 把阅读区底部的「回到底部」胶囊与流式实时草稿卡归入同一纵向栈，
// 停靠在底部输入区之上，彼此独立响应局部信号且绝不重叠。
func (a *app) cardStreamFloatingFooter(c *ui.Context, termID string, cv *sessionCardView) {
	ui.Column().Key("card-stream-footer-overlays").Style(
		style.Position(style.Absolute),
		style.Bottom(12),
		style.Left(0),
		style.Right(0),
		style.Align(style.Center),
		style.Padding(0, 24),
		style.Gap(8),
	).PassThrough(true).Children(func() {
		a.cardJumpLatestPill(c, termID, cv)
		a.chatLiveDraftCard(c, cv)
	})
}

func (a *app) cardJumpLatestPill(c *ui.Context, termID string, cv *sessionCardView) {
	type jumpKey struct {
		show    bool
		unread  int
		working bool
		theme   *ui.Theme
		locale  string
	}
	ui.DynamicOn(func() jumpKey {
		a.sigs.track()
		show := !cv.atEndSig.Get()
		unread := 0
		if cv.unreadAwaySig != nil {
			unread = cv.unreadAwaySig.Get()
		}
		return jumpKey{
			show:    show,
			unread:  unread,
			working: a.chatTerminalWorking(termID),
			theme:   currentTheme(c),
			locale:  c.Locale(),
		}
	}, func(k jumpKey) {
		if !k.show {
			return
		}
		m := L()
		tip := m.CardJumpLatest()
		if k.unread > 0 {
			tip = m.ChatUnreadJump(k.unread)
		}
		btn := chatScrollBottomButton(k.unread, k.working, m.CardJumpLatest(), tip)
		btn.OnClick(func() {
			cv.unreadAway = 0
			if cv.unreadAwaySig != nil {
				cv.unreadAwaySig.Set(0)
			}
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

// cardTranscriptBody 渲染满屏居中结构化阅读流：
// 列表挂载后由局部 cardViewSig 增量驱动行变化，零整树重建且不抢占用户滚动位置。
func (a *app) cardTranscriptBody(c *ui.Context, termID string, cv *sessionCardView) {
	type bodyModeKey struct {
		kind   cardBodyKind
		errMsg string
		agent  string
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
						agentIcon(k.agent, tileLarge())
					}
					title := m.CardNewSessionFallback()
					if name := agentTitle(k.agent); name != "" {
						title = m.CardNewSessionTitle(name)
					}
					titleText(title, fsTitle)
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

func cardStreamTopPadding() float32 {
	return max(float32(cardStreamTopPad), 6+sz(24)+4)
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
			lastRows = a.buildCardTranscriptRows(termID, cv, th, loc)
		}
		return lastRows
	}
	var list *ui.ListElement[cardTranscriptRow, cardTranscriptKey]
	triggerAutoLoadOlder := func() {
		if !cv.usingChatStore() || list == nil || !list.Valid() {
			return
		}
		st := cv.store.State()
		if !st.HasMore || st.LoadingOlder {
			return
		}
		if ui.Untrack(func() float32 { return cv.scroll.MaxY() }) <= 2 {
			list.HoldPlace()
		}
		cv.store.LoadOlder()
	}
	list = ui.List(rowsFn, func(it cardTranscriptRow) cardTranscriptKey {
		kind := it.kind
		// 乐观发送项与转正后的真实消息共享 cardRowEntry 键类型，保证 key 完全一致零闪烁。
		if kind == cardRowSending {
			kind = cardRowEntry
		}
		return cardTranscriptKey{id: it.id, kind: kind}
	}, func(it cardTranscriptRow, _ ui.ListRow) {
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
	}).EstimatedRowHeight(cardChatEstimatedRowH).NearStart(cardAutoLoadOlderRows).NearStartPx(cardAutoLoadOlderPx).StartReached(func(int) {
		triggerAutoLoadOlder()
	}).Style(
		style.Width(style.Fill),
		style.Height(style.Fill),
		style.Padding(cardStreamTopPadding(), 0, cardStreamBottomPad, 0),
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

	// 追踪当前视口可见的轮次区间给右侧细线导轨高亮：静止态亮起视口内所有可见轮次。
	updateActiveTurn := func() {
		if len(lastRows) == 0 || !list.Valid() {
			return
		}
		first, last := list.Visible()
		cv.syncVisibleTurns(lastRows, first, last, list.AtEnd())
	}

	// 注册在 ui.List 之后：同一帧内 bindItems 先把 lastRows 写入列表，再对齐前插锚点行、页内查找命中行或轮次导轨跳转目标。
	scrollAnim := func() []ui.Animation {
		if reduceMotion(c) {
			return nil
		}
		return []ui.Animation{{Duration: 180 * time.Millisecond, Ease: ui.EaseOut}}
	}
	ui.Watch(a.sigs.cardViewSig().Get, func(_, _ uint64) {
		if !list.Valid() {
			return
		}
		updateActiveTurn()
		if rowID := cv.pendingScrollRowID; rowID != "" {
			cv.pendingScrollRowID = ""
			align := cv.pendingScrollAlign
			idx := slices.IndexFunc(lastRows, func(r cardTranscriptRow) bool {
				return r.id == rowID
			})
			if idx >= 0 {
				list.HoldPlace()
				list.ScrollTo(idx, align, scrollAnim()...)
			}
		}
		if scrollID := cv.pendingScrollMsgID; scrollID != "" {
			cv.pendingScrollMsgID = ""
			idx := slices.IndexFunc(lastRows, func(r cardTranscriptRow) bool {
				return r.msgID == scrollID
			})
			if idx >= 0 {
				list.HoldPlace()
				list.ScrollTo(idx, style.Start, scrollAnim()...)
			}
		}
		anchorID := cv.pendingAnchorMsgID
		manual := cv.pendingPrependManual
		if anchorID != "" {
			cv.pendingAnchorMsgID = ""
			cv.pendingPrependManual = false
			// 自动预加载完全依赖 ui.List 原生 v.sync() 按真实首行 anchorKey 零跳动平移，绝不调 ScrollTo 掐断滚轮惯性；
			// 仅在用户停在顶边显式点击「加载更早消息」且列表可滚时，温和揭示紧邻上方的新前插轮次。
			if manual {
				idx := slices.IndexFunc(lastRows, func(r cardTranscriptRow) bool {
					return r.msgID == anchorID
				})
				if idx > 0 && ui.Untrack(func() float32 { return cv.scroll.Y() }) <= 24 && ui.Untrack(func() float32 { return cv.scroll.MaxY() }) > 2 {
					reveal := chatManualPrependRevealIdx(lastRows, idx)
					list.HoldPlace()
					list.ScrollTo(reveal, style.Start, scrollAnim()...)
				}
			}
		}
	})

	// 同步贴底状态到局部信号，回到最底时立刻清零未读离底计数并更新末轮高亮。
	ui.Watch(list.AtEnd, func(atEnd, _ bool) {
		cv.atEndSig.Set(atEnd)
		if atEnd && cv.unreadAway > 0 {
			cv.unreadAway = 0
			if cv.unreadAwaySig != nil {
				cv.unreadAwaySig.Set(0)
			}
		}
		updateActiveTurn()
	})

	ui.Watch(func() float32 {
		return cv.scroll.Y()
	}, func(_, _ float32) {
		updateActiveTurn()
	})
}

func (cv *sessionCardView) trackView(a *app) uint64 {
	if cv != nil && cv.revSig != nil {
		return cv.revSig.Get()
	}
	return a.sigs.cardViewSig().Get()
}

func (cv *sessionCardView) notifyDirty(a *app) {
	if cv != nil && cv.revSig != nil {
		cv.revSig.Update(func(n uint64) uint64 { return n + 1 })
		return
	}
	a.markCardViewDirty()
}

func (cv *sessionCardView) chatMessages() []history.ChatMessage {
	if cv == nil {
		return nil
	}
	if cv.usingChatStore() {
		return cv.store.State().Messages
	}
	if cv.historyDetail != nil {
		return cv.historyDetail.ChatMessages
	}
	return nil
}

func (cv *sessionCardView) effectiveFindWords() []string {
	if cv == nil {
		return nil
	}
	fw := cv.chatFindWords()
	if len(cv.historyQueryWords) == 0 {
		return fw
	}
	if len(fw) == 0 {
		return cv.historyQueryWords
	}
	out := make([]string, 0, len(cv.historyQueryWords)+len(fw))
	out = append(out, cv.historyQueryWords...)
	for _, w := range fw {
		if !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

func (cv *sessionCardView) historyBaseDir() string {
	if cv != nil && cv.historyDetail != nil {
		return cv.historyDetail.Session.Cwd
	}
	return ""
}

// chatManualPrependRevealIdx 计算用户停在顶边显式点击「加载更早消息」后温和揭示的目标行：
// 向前露出紧邻旧首行的一轮（优先停在上一轮的 user 提示词），避免既不动又跳飞到最远端。
func chatManualPrependRevealIdx(rows []cardTranscriptRow, anchorIdx int) int {
	if anchorIdx <= 0 {
		return 0
	}
	for i := anchorIdx - 1; i >= max(0, anchorIdx-4); i-- {
		if rows[i].kind == cardRowEntry && rows[i].role == "user" {
			return i
		}
	}
	return anchorIdx - 1
}

// chatLoadOlderOverlay 将「加载更早消息 / 加载中 / 重试」悬浮在阅读区顶部，
// 不占用 ui.List 的 rows[0]，从而保证虚拟列表的 v.anchorKey 永远锚在真实消息行上。
func (a *app) chatLoadOlderOverlay(c *ui.Context, cv *sessionCardView) {
	type olderKey struct {
		show    bool
		loading bool
		errMsg  string
		theme   *ui.Theme
		locale  string
	}
	ui.DynamicOn(func() olderKey {
		cv.trackView(a)
		var hasMore, loading bool
		var errMsg string
		switch {
		case cv.historyDetail != nil:
			hasMore = cv.historyDetail.ChatHasMore
			loading = cv.historyDetail.chatLoadingOlder
			errMsg = cv.historyDetail.chatOlderErr
		case cv.usingChatStore():
			st := cv.store.State()
			hasMore = st.HasMore
			loading = st.LoadingOlder
			errMsg = st.OlderErr
		}
		if !hasMore && !loading && errMsg == "" {
			return olderKey{theme: currentTheme(c), locale: c.Locale()}
		}
		y := cv.scroll.Y()
		maxY := cv.scroll.MaxY()
		nearTop := maxY <= 2 || y <= 24
		nearErr := maxY <= 2 || y <= cardAutoLoadOlderPx
		if !nearErr && cv.listEl != nil && cv.listEl.Valid() {
			first, _ := cv.listEl.Visible()
			nearErr = first <= cardAutoLoadOlderRows
		}
		show := loading || (errMsg != "" && nearErr) || (hasMore && nearTop)
		return olderKey{
			show:    show,
			loading: loading,
			errMsg:  errMsg,
			theme:   currentTheme(c),
			locale:  c.Locale(),
		}
	}, func(k olderKey) {
		if !k.show {
			return
		}
		_, p := curPalette()
		m := L()
		trigger := func() {
			if cv.listEl != nil && cv.listEl.Valid() {
				cv.listEl.HoldPlace()
			}
			if cv.onLoadOlder != nil {
				cv.onLoadOlder(true)
				return
			}
			if cv.usingChatStore() {
				cv.store.LoadOlderManual()
			}
		}
		ui.Box().Key("card-load-older-overlay").Style(
			style.Position(style.Absolute),
			style.Top(6),
			style.Left(0),
			style.Right(0),
			style.Align(style.Center),
		).PassThrough(true).Children(func() {
			h := sz(24)
			switch {
			case k.loading:
				pill := ui.Row().Key("card-load-older-loading").Style(
					style.Height(h),
					style.Padding(0, 12),
					style.Gap(6),
					style.Radius(full(h)),
					style.Background(p.raised),
					style.BorderWidth(hairline),
					style.BorderColor(p.line),
					style.Align(style.Center),
				)
				elevFloat(pill)
				pill.Children(func() {
					hexSpinner(fsSmall, style.Palette.Accent, m.CardLoadingEarlier())
					smallText(m.CardLoadingEarlier(), style.Palette.TextMuted, style.SingleLine(true))
				})
			case k.errMsg != "":
				btn := ui.Row().Key("card-load-older-retry").Style(
					style.Height(h),
					style.Padding(0, 12),
					style.Gap(6),
					style.Radius(full(h)),
					style.Background(p.raised),
					style.BorderWidth(hairline),
					style.BorderColor(p.line),
					style.Hover(style.Background(p.wash)),
					hoverColorTransition,
					style.Align(style.Center),
				).Role(ui.RoleButton).Label(m.CommonRetry()).Tooltip(k.errMsg)
				elevFloat(btn)
				btn.Children(func() {
					styledIcon(iconRefresh, fsSmall, style.Palette.Danger)
					smallText(m.CommonRetry(), style.Palette.Danger, style.SingleLine(true))
				})
				pressable(btn).OnClick(trigger)
			default:
				btn := ui.Row().Key("card-load-older").Style(
					style.Height(h),
					style.Padding(0, 12),
					style.Gap(4),
					style.Radius(full(h)),
					style.Background(p.raised),
					style.BorderWidth(hairline),
					style.BorderColor(p.line),
					style.Hover(style.Background(p.wash)),
					hoverColorTransition,
					style.Align(style.Center),
				).Role(ui.RoleButton).Label(m.CardLoadEarlier())
				elevFloat(btn)
				btn.Children(func() {
					smallText(m.CardLoadEarlier(), style.Palette.TextMuted, style.SingleLine(true))
				})
				pressable(btn).OnClick(trigger)
			}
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
	atUnixNano int64
}

func chatToolOpenFingerprint(cv *sessionCardView, g *chatStepGroup) uint64 {
	if cv == nil || g == nil || len(cv.toolOpened) == 0 {
		return 0
	}
	h := fnv.New64a()
	for _, it := range g.Items {
		key := it.ID
		if it.Kind == "reasoning" {
			key = "think:" + it.ID
		}
		if ov, ok := cv.toolOpened[key]; ok {
			_, _ = h.Write([]byte(key))
			if ov {
				_, _ = h.Write([]byte{1})
			} else {
				_, _ = h.Write([]byte{2})
			}
		}
	}
	return h.Sum64()
}

func chatChangedFileOpenFingerprint(cv *sessionCardView, turnID string, files []chatChangedFile) uint64 {
	if cv == nil || len(cv.changedFileOpen) == 0 || len(files) == 0 {
		return 0
	}
	h := fnv.New64a()
	for _, f := range files {
		key := turnID + "|" + f.Path
		if cv.changedFileOpen[key] {
			_, _ = h.Write([]byte(key))
			_, _ = h.Write([]byte{1})
		}
	}
	return h.Sum64()
}

func (a *app) buildChatStoreRows(termID string, cv *sessionCardView, th *ui.Theme, loc string) []cardTranscriptRow {
	st := cv.store.State()
	turnActive := a.chatTerminalTurnActive(termID)
	cacheKey := chatModelCacheKey{
		gen:         st.Generation,
		prependSeq:  st.PrependSeq,
		appendCount: st.AppendCount,
		endOffset:   st.EndOffset,
		msgCount:    len(st.Messages),
		turnActive:  turnActive,
	}
	if cv.chatModel == nil || cv.chatModelKey != cacheKey {
		cv.chatModel = buildChatTranscriptModel(&st, turnActive)
		cv.chatModelKey = cacheKey
	}
	model := cv.chatModel

	findQuery := ""
	findCurrentRowID := ""
	if cv.findOpen {
		findQuery = strings.ToLower(strings.TrimSpace(strings.ReplaceAll(cv.findQuery, "\x00", "")))
		if len(cv.findMatches) > 0 && cv.findCur >= 0 && cv.findCur < len(cv.findMatches) {
			findCurrentRowID = cv.findMatches[cv.findCur].RowID
		}
	}

	mdSz := a.mdSize()
	ag := st.Agent
	if ag == "" {
		if _, t := a.findTerminal(termID); t != nil {
			ag = t.Agent
		}
	}
	sKey := ag + ":" + cmp.Or(st.SessionID, st.TranscriptPath, termID)
	rows := make([]cardTranscriptRow, 0, len(model.Nodes)+len(st.Sending)+1)

	for _, node := range model.Nodes {
		if node.IsSteps && node.Group != nil {
			g := node.Group
			live := turnActive && g.ID == model.LastGroup && len(st.Sending) == 0
			exp, chosen := cv.opened[g.ID]
			toolOpenSig := chatToolOpenFingerprint(cv, g)
			var turnEndSig uint64
			var changedOpen, todoOpen bool
			if end, ok := model.TurnEnds[g.ID]; ok {
				turnEndSig = chatTurnEndFingerprint(end)
				changedOpen = cv.changedOpen[end.TurnID]
				todoOpen = cv.todoOpen[end.TurnID]
				toolOpenSig ^= chatChangedFileOpenFingerprint(cv, end.TurnID, end.Files)
			}
			rows = append(rows, cardTranscriptRow{
				id:          g.ID,
				origID:      g.ID,
				msgID:       g.MsgID,
				kind:        cardRowStepGroup,
				expanded:    exp,
				opened:      chosen,
				working:     live,
				changedOpen: changedOpen,
				todoOpen:    todoOpen,
				stepSig:     chatStepGroupFingerprint(g),
				toolOpenSig: toolOpenSig,
				turnEndSig:  turnEndSig,
				taskLinkSig: a.chatStepGroupTaskLinkSig(g),
				findQuery:   findQuery,
				findCurrent: findCurrentRowID != "" && findCurrentRowID == g.ID,
				agent:       ag,
				sessionKey:  sKey,
				mdSize:      mdSz,
				theme:       th,
				locale:      loc,
			})
			continue
		}
		e := node.Entry
		flash := cv.flashMsgID != "" && e.msgID == cv.flashMsgID && time.Now().Before(cv.flashUntil)
		var turnEndSig uint64
		var changedOpen, todoOpen bool
		var fileOpenSig uint64
		if e.role != "user" {
			if end, ok := model.TurnEnds[e.origID]; ok {
				turnEndSig = chatTurnEndFingerprint(end)
				changedOpen = cv.changedOpen[end.TurnID]
				todoOpen = cv.todoOpen[end.TurnID]
				fileOpenSig = chatChangedFileOpenFingerprint(cv, end.TurnID, end.Files)
			}
		}
		rows = append(rows, cardTranscriptRow{
			id:          e.id,
			origID:      e.origID,
			msgID:       e.msgID,
			kind:        cardRowEntry,
			role:        e.role,
			text:        e.text,
			imagePaths:  strings.Join(e.images, "\x00"),
			atUnixNano:  e.atUnixNano,
			flash:       flash,
			changedOpen: changedOpen,
			todoOpen:    todoOpen,
			turnEndSig:  turnEndSig,
			toolOpenSig: fileOpenSig,
			taskLinkSig: a.chatTextTaskLinkSig(e.text),
			findQuery:   findQuery,
			findCurrent: findCurrentRowID != "" && findCurrentRowID == e.id,
			agent:       ag,
			sessionKey:  sKey,
			mdSize:      mdSz,
			theme:       th,
			locale:      loc,
		})
	}

	for _, s := range st.Sending {
		var atNano int64
		if !s.SentAt.IsZero() {
			atNano = s.SentAt.UnixNano()
		}
		displayText := s.Text
		imgPaths := strings.Join(s.ImagePaths, "\x00")
		if len(s.ImagePaths) > 0 || s.ImageCount > 0 {
			displayText = s.Caption
			if len(s.ImagePaths) == 0 && s.ImageCount > 0 {
				placeholders := make([]string, s.ImageCount)
				for i := range placeholders {
					placeholders[i] = chatImgPrefixSending
				}
				imgPaths = strings.Join(placeholders, "\x00")
			}
		}
		rows = append(rows, cardTranscriptRow{
			id:          s.ID,
			origID:      s.ID,
			msgID:       s.ID,
			kind:        cardRowSending,
			role:        "user",
			text:        displayText,
			imagePaths:  imgPaths,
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
	workStatus := a.chatWorkingDisplayStatus(termID, cv)
	if a.chatInlineWorkingCoveredByStepGroup(cv, rows, workStatus) {
		lastIdx := len(rows) - 1
		lastID := rows[lastIdx].id
		if cv.workingHandoff.inlineVisible && !cv.workingHandoff.done[lastID] {
			a.startChatWorkingHandoff(cv, lastID)
		}
		if cv.workingHandoff.groupID == lastID && time.Since(cv.workingHandoff.startAt) < chatWorkingHandoffDur {
			rows[lastIdx].workingHandoff = true
		}
	} else if a.chatInlineWorkingCoveredByTasksBar(cv, rows, workStatus) {
		cv.workingHandoff.inlineVisible = false
		cv.stopWorkingHandoffActive()
	} else if workStatus != "" {
		if workStatus == agent.StatusWorking {
			cv.workingHandoff.inlineVisible = true
		} else {
			cv.workingHandoff.inlineVisible = false
		}
		rows = append(rows, cardTranscriptRow{
			id:         "chat-working-inline",
			origID:     "chat-working-inline",
			kind:       cardRowWorking,
			role:       workStatus,
			agent:      ag,
			sessionKey: sKey,
			mdSize:     mdSz,
			theme:      th,
			locale:     loc,
		})
	} else {
		cv.workingHandoff.inlineVisible = false
		cv.stopWorkingHandoffActive()
	}
	return rows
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

// chatTextTaskLinkSig 对正文里已命中当前任务索引的 k_[0-9a-f]{8} 列表计算稳定签名，
// 让 applyTasks 拉回新任务时仅重绘真正新增或失效芯片的消息行，避免整表全刷。
func (a *app) chatTextTaskLinkSig(text string) uint64 {
	if a == nil || len(a.tasks) == 0 || !strings.Contains(text, "k_") {
		return 0
	}
	var h hash.Hash64
	for i := 0; i <= len(text)-10; {
		off := strings.Index(text[i:], "k_")
		if off < 0 {
			break
		}
		start := i + off
		end := start + 10
		if end > len(text) {
			break
		}
		id := text[start:end]
		if isExactTaskID(id) && a.task(id) != nil {
			if h == nil {
				h = fnv.New64a()
			}
			_, _ = h.Write([]byte(id))
			_, _ = h.Write([]byte{0})
			i = end
			continue
		}
		i = start + 2
	}
	if h == nil {
		return 0
	}
	return h.Sum64()
}

func (a *app) chatStepGroupTaskLinkSig(g *chatStepGroup) uint64 {
	if a == nil || g == nil || len(a.tasks) == 0 {
		return 0
	}
	h := fnv.New64a()
	var buf [8]byte
	matched := false
	for _, item := range g.Items {
		if item.Kind != "reasoning" || !strings.Contains(item.Text, "k_") {
			continue
		}
		if s := a.chatTextTaskLinkSig(item.Text); s != 0 {
			binary.LittleEndian.PutUint64(buf[:], s)
			_, _ = h.Write(buf[:])
			matched = true
		}
	}
	if !matched {
		return 0
	}
	return h.Sum64()
}

func (a *app) chatImagesFor(termID string, cv *sessionCardView) *mdImages {
	if cv == nil {
		return nil
	}
	if cv.historyDetail != nil {
		return a.historyImagesFor(cv.historyDetail, cv.historyDetail.Session, cv.historyDetail.imageReq)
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
	cv.closeMDImages()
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

func (a *app) renderChatStoreRow(termID string, cv *sessionCardView, it cardTranscriptRow) {
	if it.kind == cardRowWorking {
		a.chatInlineWorkingRow(ui.Current(), termID, cv)
		return
	}
	if it.kind == cardRowStepGroup {
		if cv.chatModel != nil {
			if g := cv.chatModel.Groups[it.id]; g != nil {
				a.renderChatStepGroup(termID, cv, g, it.working, it.findCurrent)
			}
		}
		return
	}

	t, p := curPalette()
	m := L()
	var at time.Time
	if it.atUnixNano != 0 {
		at = time.Unix(0, it.atUnixNano)
	}
	text := strings.TrimSpace(it.text)
	var findWords []string
	if it.findQuery != "" {
		for _, w := range strings.Split(it.findQuery, "\x00") {
			if w != "" {
				findWords = append(findWords, w)
			}
		}
	}

	a.transcriptColumn(func() {
		switch it.role {
		case "user":
			displayText := chatUserDisplayText(text, it.imagePaths != "")
			bg := p.band
			if t.Dark {
				bg = p.raised
			}
			if it.flash || it.hit {
				bg = chatHitBg(t, p)
			} else if it.findCurrent {
				bg = chatFindMatchBg(t, p)
			}
			copyKey := "user:" + it.id
			hovSig := ui.NewSignal(false)
			wrap := ui.Column().Style(style.Width(style.Fill), style.Align(style.End), style.Gap(4))
			wrap.OnHover(func(in bool) { hovSig.Set(in) })
			wrap.Children(func() {
				box := ui.Column().Style(
					style.AlignSelf(style.End),
					style.MaxWidth(a.transcriptWidth()*0.82),
					style.Padding(8, 12),
					style.Gap(6),
					style.Radius(rCard),
					style.Background(bg),
				)
				if it.unconfirmed {
					box.Style(style.BorderWidth(hairline), style.BorderColor(p.honey))
				} else if it.flash || it.hit {
					box.Style(style.BorderWidth(hairline), style.BorderColor(chatHitBorder(t, p)))
				}
				if !at.IsZero() {
					box.Tooltip(m.AppDateTime(at.Local()))
				}
				box.Children(func() {
					if it.imagePaths != "" {
						a.renderChatImageRefs(termID, cv, it.imagePaths, true)
					}
					if displayText != "" {
						highlighted(displayText, findWords).Style(style.FontSize(a.mdSize()), style.LineHeight(1.55)).Selectable()
					}
					if it.unconfirmed {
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

				if displayText != "" && !it.sending {
					ui.Row().Key("user-acts-"+it.id).Style(
						style.Height(compactBox()),
						style.Gap(2),
						style.Align(style.Center),
						style.Opacity(func() float32 {
							if hovSig.Get() || (cv.copiedSig != nil && cv.copiedSig.Get() == copyKey) {
								return 1
							}
							return 0
						}),
						hoverColorTransition,
					).Children(func() {
						if !at.IsZero() {
							smallText(m.AppTime(at.Local()), p.faint, style.FontFeatures("tnum"), style.Margin(0, 4, 0, 0)).
								Tooltip(m.AppDateTime(at.Local()))
						}
						if !cv.readOnly {
							chatActionIconButton(iconReply, m.ChatActionQuote(), p.faint).Key("user-quote-" + it.id).OnClick(func() {
								a.addChatQuote(termID, cv, displayText)
							})
						}
						ui.DynamicOn(func() bool {
							return cv.copiedSig != nil && cv.copiedSig.Get() == copyKey
						}, func(copied bool) {
							cpIcon, cpCol, cpTip := iconCopy, p.faint, m.ChatActionCopy()
							if copied {
								cpIcon, cpCol, cpTip = iconCheck, p.sage, m.ChatActionCopied()
							}
							chatActionIconButton(cpIcon, cpTip, cpCol).Key("user-copy-" + it.id).OnClick(func() {
								a.copyChatText(cv, copyKey, displayText)
							})
						})
					})
				}
			})

		case "assistant":
			var end chatTurnEnd
			hasEnd := false
			if cv.chatModel != nil {
				end, hasEnd = cv.chatModel.TurnEnds[it.origID]
			}
			hovSig := ui.NewSignal(false)
			box := ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(4, 2), style.Gap(8))
			if it.hit {
				box.Style(style.Background(chatHitBg(t, p)), style.BorderWidth(hairline), style.BorderColor(chatHitBorder(t, p)), style.Radius(rCard), style.Padding(12, 16))
			} else if it.findCurrent {
				box.Style(style.Background(chatFindMatchBg(t, p)), style.Radius(rRow), style.Padding(4, 8))
			}
			if hasEnd {
				box.OnHover(func(in bool) { hovSig.Set(in) })
			}
			box.Children(func() {
				if text != "" {
					ui.Column().Style(style.Width(style.Fill), style.MinWidth(0)).Selectable().Children(func() {
						a.withMDPreviewHooks(mdView{
							words:        findWords,
							size:         a.mdSize(),
							thinRule:     true,
							fileLink:     a.chatMarkdownFileLinkFor(termID, cv),
							codeFileLink: a.chatMarkdownCodeFileLinkFor(termID, cv),
							taskLink:     a.chatMarkdownTaskLinkFor(termID, cv),
							pathIsDir:    a.chatMarkdownPathIsDirFor(termID, cv),
							webLink:      a.chatMarkdownWebLinkFor(termID, cv),
							imgs:         a.chatImagesFor(termID, cv),
						}, termID, cv).page(cv.chatMarkdown(it.origID, text))
					})
				}
				if it.imagePaths != "" {
					a.renderChatImageRefs(termID, cv, it.imagePaths, false)
				}
				if hasEnd {
					a.renderChatTurnFooter(termID, cv, end, hovSig)
				}
			})

		default:
			box := ui.Column().Style(style.Padding(8, 12), style.Gap(6), style.Radius(rCard))
			if it.hit {
				box.Style(style.Background(chatHitBg(t, p)), style.BorderWidth(hairline), style.BorderColor(chatHitBorder(t, p)))
			}
			box.Children(func() {
				if text != "" {
					highlighted(text, findWords).Style(style.FontSize(a.mdSize()), style.LineHeight(1.55)).Selectable()
				}
				if it.imagePaths != "" {
					a.renderChatImageRefs(termID, cv, it.imagePaths, false)
				}
			})
		}
	})
}

func (a *app) buildCardTranscriptRows(termID string, cv *sessionCardView, th *ui.Theme, loc string) []cardTranscriptRow {
	d := cv.detail
	if d == nil {
		return nil
	}
	items := d.visible(-1)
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
			id:          rowID,
			origID:      rowID,
			msgID:       rowID,
			kind:        cardRowEntry,
			legacy:      true,
			seq:         it.msg.Seq,
			isTools:     false,
			role:        it.msg.Role,
			text:        it.msg.Text,
			atUnixNano:  atNano,
			child:       it.msg.Child,
			childPath:   it.msg.ChildPath,
			taskLinkSig: a.chatTextTaskLinkSig(it.msg.Text),
			agent:       d.Session.Agent,
			sessionKey:  sKey,
			imageReq:    d.imageReq,
			mdSize:      mdSz,
			theme:       th,
			locale:      loc,
		})
	}
	if workStatus := a.chatWorkingDisplayStatus(termID, cv); workStatus != "" {
		rows = append(rows, cardTranscriptRow{
			id:         "chat-working-inline",
			origID:     "chat-working-inline",
			kind:       cardRowWorking,
			role:       workStatus,
			agent:      d.Session.Agent,
			sessionKey: sKey,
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
				style.Padding(8, 12),
				style.Gap(8),
				style.Align(style.Center),
			)
			chatPromptBannerSurface(card)
			card.Children(func() {
				styledIcon(iconHexAlert, smallIcon(), p.honey)
				smallText(msg, style.Palette.Text, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				pressable(compactButton(m.ChatPeekTerminal())).Key("card-waiting-peek").OnClick(func() {
					a.openChatTermPeek(termID, cv)
				})
				tip := a.withKey(m.CardHandleInTerminal(), "toggleCardView")
				pressable(compactTintButton(m.CardHandleInTerminal())).Key("card-handle-terminal").Tooltip(tip).OnClick(func() {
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
