package app

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/internal/skills"
	"posse/internal/store"
	"posse/locales"
)

const (
	discMaxDraftAttachments = 10
	discQueueExecIDPrefix   = "exec:"
)

type discLightboxSource uint8

const (
	discLightboxNone discLightboxSource = iota
	discLightboxDraft
	discLightboxQueue
)

type discLightboxEntry struct {
	LocalIndex   int    // 本地 b.atts 下标；<0 表示非本地附件
	RecalledIdx  int    // 召回 b.recalledAtts 下标；<0 表示非召回附件
	AttachmentID string // 排队草稿内的 store.Attachment.ID
	Path         string // 本机绝对路径
	Name         string
	Thumb        *ui.Bitmap
}

type discLightboxState struct {
	open       bool
	openSig    *ui.Signal[bool]
	revSig     *ui.Signal[uint64]
	source     discLightboxSource
	itemID     string // 排队草稿 ID（dq_...）
	queuePos   int
	index      int
	loadingKey string
	fullPath   string
	fullBitmap *ui.Bitmap
	fullInfo   imageInfo
	fullErr    string
	mediaDoc   *fileDoc
}

func (st *discLightboxState) syncMediaDoc(path string, bm *ui.Bitmap, info imageInfo) *fileDoc {
	if bm == nil {
		st.mediaDoc = nil
		return nil
	}
	if info.w <= 0 || info.h <= 0 {
		bw, bh := bm.Size()
		info.w, info.h = bw, bh
	}
	if st.mediaDoc != nil && st.mediaDoc.img == bm && st.mediaDoc.path == path {
		st.mediaDoc.imgInfo = info
		return st.mediaDoc
	}
	st.mediaDoc = &fileDoc{fileDocument: &fileDocument{
		path:    path,
		kind:    docImage,
		img:     bm,
		imgInfo: info,
	}}
	return st.mediaDoc
}

// discDockState 承载单条机器人/讨论会话底部停靠栈与输入卡的持久运行时状态，
// 独立于 *discDetail 存活，使全量 discussion.show 刷新或轮询更新不销毁 TextArea、缩略图缓存、弹窗与定时器。
type discDockState struct {
	compSig   *ui.Signal[uint64]
	queueSig  *ui.Signal[uint64]
	ctxSig    *ui.Signal[uint64]
	permSig   *ui.Signal[uint64]
	copiedSig *ui.Signal[string]

	textSig      *ui.Signal[string]
	inputEl      *ui.TextAreaElement
	inputFocused bool
	stopping     bool
	composerErr  string

	slashHot      int
	slashHotSig   *ui.Signal[int]
	slashSkipText string
	slashAnimated bool
	skills        []cheatsheet.Skill
	skillsLoaded  bool
	skillsLoading bool
	skillsAgent   string
	skillsDir     string

	todoSeen            bool
	todoAllDone         bool
	todoCollapsed       bool
	todoLastSig         uint64
	todoDismissedSig    uint64
	todoAutoHideSig     uint64
	todoAutoHidePending bool
	todoDoneMsgSeq      int64
	todoAutoHideStop    func()

	bgTasksSeen         bool
	bgTasksAllDone      bool
	bgTasksCollapsed    bool
	bgTasksLastSig      uint64
	bgTasksDismissedSig uint64
	bgTasksExpireSig    uint64
	bgTasksExpireStop   func()

	permFocusID      string
	permFocusIdx     int
	permFocusScroll  bool
	permFeedback     string
	permFeedbackStop func()
	copiedKey        string
	copiedStop       func()

	queueCollapsed    bool
	queueBusy         map[string]bool
	queueThumbs       map[string]*ui.Bitmap
	queueThumbPending map[string]bool

	draftThumbs       map[string]*ui.Bitmap
	draftThumbPending map[string]bool

	lightbox discLightboxState

	ctxOpen        bool
	ctxOpenSig     *ui.Signal[bool]
	ctxAnimated    bool
	ctxDismissedAt time.Time
	ctxLoading     bool
	ctxData        *rpc.SessionChatContextResult
	ctxErr         string
	ctxReqSeq      uint64
	ctxExpanded    map[string]bool
	ctxMemberID    string
	ctxSessionID   string

	termPeekOpen    bool
	termPeekOpenSig *ui.Signal[bool]
	termPeekSig     *ui.Signal[uint64]
	termPeekWorker  string
	termPeekWSID    string
	termPeekLoading bool
	termPeekLines   []string
	termPeekErr     string
	termPeekSeq     uint64
}

func (a *app) discDockFor(roomKey string) *discDockState {
	if a.disc.dockStates == nil {
		a.disc.dockStates = map[string]*discDockState{}
	}
	ds := a.disc.dockStates[roomKey]
	if ds == nil {
		ds = &discDockState{
			compSig:          ui.NewSignal(uint64(1)),
			queueSig:         ui.NewSignal(uint64(1)),
			ctxSig:           ui.NewSignal(uint64(1)),
			permSig:          ui.NewSignal(uint64(1)),
			copiedSig:        ui.NewSignal(""),
			slashHotSig:      ui.NewSignal(0),
			ctxOpenSig:       ui.NewSignal(false),
			termPeekOpenSig:  ui.NewSignal(false),
			termPeekSig:      ui.NewSignal(uint64(1)),
			todoCollapsed:    true,
			bgTasksCollapsed: true,
		}
		a.disc.dockStates[roomKey] = ds
	}
	return ds
}

func (ds *discDockState) ensureTextSig(initial string) *ui.Signal[string] {
	if ds.textSig == nil {
		ds.textSig = ui.NewSignal(initial)
	}
	return ds.textSig
}

func (ds *discDockState) bumpComp() {
	if ds != nil && ds.compSig != nil {
		ds.compSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (ds *discDockState) bumpQueue() {
	if ds != nil && ds.queueSig != nil {
		ds.queueSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (ds *discDockState) bumpCtx() {
	if ds != nil && ds.ctxSig != nil {
		ds.ctxSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (ds *discDockState) bumpPerm() {
	if ds != nil && ds.permSig != nil {
		ds.permSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (ds *discDockState) bumpTermPeek() {
	if ds != nil && ds.termPeekSig != nil {
		ds.termPeekSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (ds *discDockState) setSlashHot(idx int) {
	ds.slashHot = idx
	if ds.slashHotSig != nil {
		ds.slashHotSig.Set(idx)
	}
}

func (ds *discDockState) setQueueBusy(key string, busy bool) {
	if ds == nil {
		return
	}
	if busy {
		if ds.queueBusy == nil {
			ds.queueBusy = map[string]bool{}
		}
		ds.queueBusy[key] = true
	} else {
		delete(ds.queueBusy, key)
	}
	ds.bumpQueue()
}

func (ds *discDockState) isQueueBusy(key string) bool {
	return ds != nil && (ds.queueBusy[key] || ds.queueBusy["*"])
}

func (ds *discDockState) stopTodoAutoHide() {
	if ds == nil {
		return
	}
	if ds.todoAutoHideStop != nil {
		ds.todoAutoHideStop()
		ds.todoAutoHideStop = nil
	}
	ds.todoAutoHidePending = false
}

func (ds *discDockState) resetTodoState() {
	if ds == nil {
		return
	}
	ds.stopTodoAutoHide()
	ds.todoSeen = false
	ds.todoAllDone = false
	ds.todoCollapsed = true
	ds.todoLastSig = 0
	ds.todoDismissedSig = 0
	ds.todoAutoHideSig = 0
	ds.todoDoneMsgSeq = 0
}

func (ds *discDockState) dismissCompletedTodo(a *app) {
	if ds == nil || !ds.todoAllDone || ds.todoLastSig == 0 {
		return
	}
	ds.stopTodoAutoHide()
	ds.todoDismissedSig = ds.todoLastSig
	ds.todoCollapsed = true
	if a != nil {
		a.markDiscDirty()
	}
}

func (ds *discDockState) stopBGTasksExpire() {
	if ds == nil {
		return
	}
	if ds.bgTasksExpireStop != nil {
		ds.bgTasksExpireStop()
		ds.bgTasksExpireStop = nil
	}
	ds.bgTasksExpireSig = 0
}

func (ds *discDockState) resetBGTasksState() {
	if ds == nil {
		return
	}
	ds.stopBGTasksExpire()
	ds.bgTasksSeen = false
	ds.bgTasksAllDone = false
	ds.bgTasksCollapsed = true
	ds.bgTasksLastSig = 0
	ds.bgTasksDismissedSig = 0
}

func (ds *discDockState) dismissEndedBGTasks(a *app) {
	if ds == nil || !ds.bgTasksAllDone || ds.bgTasksLastSig == 0 {
		return
	}
	ds.stopBGTasksExpire()
	ds.bgTasksDismissedSig = ds.bgTasksLastSig
	ds.bgTasksCollapsed = true
	if a != nil {
		a.markDiscDirty()
	}
}

func (ds *discDockState) initLightbox() {
	if ds == nil {
		return
	}
	if ds.lightbox.openSig == nil {
		ds.lightbox.openSig = ui.NewSignal(false)
	}
	if ds.lightbox.revSig == nil {
		ds.lightbox.revSig = ui.NewSignal(uint64(1))
	}
}

func (ds *discDockState) bumpLightbox() {
	if ds != nil && ds.lightbox.revSig != nil {
		ds.lightbox.revSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (ds *discDockState) closeLightbox() {
	if ds == nil {
		return
	}
	wasOpen := ds.lightbox.open || (ds.lightbox.openSig != nil && ds.lightbox.openSig.Peek())
	ds.lightbox.open = false
	ds.lightbox.source = discLightboxNone
	ds.lightbox.itemID = ""
	ds.lightbox.queuePos = 0
	ds.lightbox.index = 0
	ds.lightbox.loadingKey = ""
	ds.lightbox.fullPath = ""
	ds.lightbox.fullBitmap = nil
	ds.lightbox.fullInfo = imageInfo{}
	ds.lightbox.fullErr = ""
	ds.lightbox.mediaDoc = nil
	if !wasOpen {
		return
	}
	if ds.lightbox.openSig != nil {
		ds.lightbox.openSig.Set(false)
	}
	ds.bumpLightbox()
}

func (ds *discDockState) closeContextPop() {
	if ds == nil || !ds.ctxOpen {
		return
	}
	ds.ctxOpen = false
	ds.ctxAnimated = false
	if ds.ctxOpenSig != nil {
		ds.ctxOpenSig.Set(false)
	}
}

func (ds *discDockState) dismissContextPopOutside() {
	if ds == nil || !ds.ctxOpen {
		return
	}
	ds.ctxDismissedAt = time.Now()
	ds.closeContextPop()
}

func (ds *discDockState) toggleContextPop() bool {
	if ds == nil {
		return false
	}
	if ds.ctxOpen {
		ds.closeContextPop()
		return false
	}
	if time.Since(ds.ctxDismissedAt) < 160*time.Millisecond {
		return false
	}
	ds.ctxOpen = true
	ds.ctxAnimated = false
	if ds.ctxOpenSig != nil {
		ds.ctxOpenSig.Set(true)
	}
	return true
}

func (ds *discDockState) closeTermPeekNoFocus() {
	if ds == nil {
		return
	}
	wasOpen := ds.termPeekOpen || (ds.termPeekOpenSig != nil && ds.termPeekOpenSig.Peek())
	ds.termPeekOpen = false
	ds.termPeekLoading = false
	ds.termPeekLines = nil
	ds.termPeekErr = ""
	ds.termPeekSeq++
	if !wasOpen {
		return
	}
	if ds.termPeekOpenSig != nil {
		ds.termPeekOpenSig.Set(false)
	}
	ds.bumpTermPeek()
}

func (ds *discDockState) closeTransientOverlays() {
	if ds == nil {
		return
	}
	ds.closeContextPop()
	ds.closeTermPeekNoFocus()
	ds.closeLightbox()
}

func (ds *discDockState) hasTransientOverlaysOpen() bool {
	if ds == nil {
		return false
	}
	return ds.ctxOpen || ds.termPeekOpen || ds.lightbox.open ||
		(ds.ctxOpenSig != nil && ds.ctxOpenSig.Peek()) ||
		(ds.termPeekOpenSig != nil && ds.termPeekOpenSig.Peek()) ||
		(ds.lightbox.openSig != nil && ds.lightbox.openSig.Peek())
}

// stopTimersOnly 仅停表与释放位图缓存，不写任何 Signal，可在构建作用域内安全调用。
func (ds *discDockState) stopTimersOnly() {
	if ds == nil {
		return
	}
	ds.stopTodoAutoHide()
	ds.stopBGTasksExpire()
	if ds.permFeedbackStop != nil {
		ds.permFeedbackStop()
		ds.permFeedbackStop = nil
	}
	if ds.copiedStop != nil {
		ds.copiedStop()
		ds.copiedStop = nil
	}
	ds.queueThumbs = nil
	ds.queueThumbPending = nil
	ds.draftThumbs = nil
	ds.draftThumbPending = nil
	ds.queueBusy = nil
}

func (ds *discDockState) cancelTimers() {
	if ds == nil {
		return
	}
	ds.stopTimersOnly()
	ds.closeTransientOverlays()
}

// --- 辅助：路径、图片判定、活跃执行、热升级降级判定

func isDiscAttachmentImage(name, mimeType string) bool {
	if isImagePath(name) {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(mimeType)), "image/")
}

func (a *app) resolveDiscAttachmentAbsPath(d *discDetail, relOrAbs string) string {
	p := strings.TrimSpace(relOrAbs)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return p
	}
	if d == nil {
		return p
	}
	root := a.discAttachmentRoot(d)
	if root == "" {
		return p
	}
	return filepath.Join(root, p)
}

func isRPCMethodNotFound(err error) bool {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code == rpc.CodeUnknown || re.Code == "method_not_found"
	}
	return false
}

// discActiveExec 返回当前讨论中正在运行/启动/等待中的执行（优先目标直聊机器人）。
func (a *app) discActiveExec(d *discDetail) *discExec {
	if d == nil || len(d.execs) == 0 {
		return nil
	}
	if direct := singleDirectBotMember(d, activeMembers(d)); direct != nil {
		if x := d.activeExecForMember(direct.ID, ""); x != nil {
			return x
		}
	}
	var best *discExec
	for _, x := range d.execs {
		if x.State != "starting" && x.State != "running" && x.State != "waiting" {
			continue
		}
		if best == nil || x.CreatedAt.Before(best.CreatedAt) || (x.CreatedAt.Equal(best.CreatedAt) && x.ID < best.ID) {
			xc := x
			best = &xc
		}
	}
	return best
}

// discShouldEnqueue 判断当前发消息是否应路由到持久化预发送队列 discussion.queue.enqueue：
// 当目标成员忙碌、或队列已暂停、或预发送队列非空时一律入队；空闲且队列未暂停且为空时直接走 discussion.post。
func (a *app) discShouldEnqueue(d *discDetail, target *discMember) bool {
	if d == nil {
		return false
	}
	if d.queuePaused || len(d.queuedDrafts) > 0 {
		return true
	}
	if target != nil {
		return d.activeExecForMember(target.ID, "") != nil
	}
	return false
}

// --- 1. 底部 Todo 条（复用 chatTodoBarView，4s 完成自动退场与双层门控）

func discSelectMemberTodos(d *discDetail) []history.TodoItem {
	if d == nil || len(d.memberTodos) == 0 {
		return nil
	}
	members := activeMembers(d)
	if direct := singleDirectBotMember(d, members); direct != nil {
		if todos := d.memberTodos[direct.ID]; len(todos) > 0 {
			return todos
		}
	}
	hasIncomplete := func(todos []history.TodoItem) bool {
		for _, it := range todos {
			if it.Status != "completed" {
				return true
			}
		}
		return false
	}
	// 多成员讨论室按优先级择优，避免保活暖 worker 的已完成旧 Todo 遮蔽其他正在运行成员的活跃 Todo：
	// 1) 有未完成 Todo 且成员有活跃执行 -> 2) 有未完成 Todo -> 3) 成员有活跃执行 -> 4) 首个非空 Todo。
	order := make([]string, 0, len(members)+len(d.memberTodos))
	seen := make(map[string]bool, len(members)+len(d.memberTodos))
	for _, mem := range members {
		if !seen[mem.ID] {
			seen[mem.ID] = true
			order = append(order, mem.ID)
		}
	}
	extraKeys := make([]string, 0, len(d.memberTodos))
	for k := range d.memberTodos {
		if !seen[k] {
			extraKeys = append(extraKeys, k)
		}
	}
	slices.Sort(extraKeys)
	order = append(order, extraKeys...)

	var tier1, tier2, tier3, tier4 []history.TodoItem
	for _, memID := range order {
		todos := d.memberTodos[memID]
		if len(todos) == 0 {
			continue
		}
		incomplete := hasIncomplete(todos)
		active := d.activeExecForMember(memID, "") != nil
		switch {
		case incomplete && active:
			if tier1 == nil {
				tier1 = todos
			}
		case incomplete:
			if tier2 == nil {
				tier2 = todos
			}
		case active:
			if tier3 == nil {
				tier3 = todos
			}
		default:
			if tier4 == nil {
				tier4 = todos
			}
		}
	}
	switch {
	case len(tier1) > 0:
		return tier1
	case len(tier2) > 0:
		return tier2
	case len(tier3) > 0:
		return tier3
	default:
		return tier4
	}
}

func (a *app) scheduleDiscTodoAutoHide(c *ui.Context, ds *discDockState, sig uint64) {
	if ds == nil || sig == 0 {
		return
	}
	ds.stopTodoAutoHide()
	ds.todoAutoHideSig = sig
	ctx := c
	if ctx == nil {
		ctx = a.uiContext()
	}
	if ctx == nil {
		return
	}
	ds.todoAutoHideStop = ctx.After(chatTodoAllDoneLinger, func() {
		ds.todoAutoHideStop = nil
		if ds.todoLastSig != sig || ds.todoDismissedSig == sig || !ds.todoAllDone {
			return
		}
		if !ds.todoCollapsed {
			ds.todoAutoHidePending = true
			return
		}
		ds.todoDismissedSig = sig
		ds.todoCollapsed = true
		a.markDiscDirty()
	})
}

func (a *app) discTodoBar(c *ui.Context, roomKey string, ds *discDockState) {
	readSnap := func() chatTodoBarSnapshot {
		a.sigs.discSig().Get()
		ds.compSig.Get()
		th := currentTheme(c)
		loc := clockLocale(c.Locale(), c.Region().Get().HourCycle)
		rm := reduceMotion(c)
		d := a.discDetailFor(roomKey)
		working := a.discActiveExec(d) != nil
		s := chatTodoBarSnapshot{
			Collapsed:    ds.todoCollapsed,
			Working:      working,
			MaxWidth:     a.transcriptWidth(),
			Theme:        th,
			Locale:       loc,
			ReduceMotion: rm,
		}
		if d == nil || !d.writable() {
			return s
		}
		todos := discSelectMemberTodos(d)
		sig := chatTodosFingerprint(todos)
		if sig == 0 {
			ds.resetTodoState()
			s.Collapsed = true
			return s
		}
		done := 0
		for _, it := range todos {
			if it.Status == "completed" {
				done++
			}
		}
		allDone := len(todos) > 0 && done == len(todos)
		latestUserSeq := int64(0)
		for i := len(d.msgs) - 1; i >= 0; i-- {
			if d.msgs[i].Kind == "user" {
				latestUserSeq = d.msgs[i].Seq
				break
			}
		}
		if ds.todoDismissedSig != 0 && ds.todoDismissedSig != sig {
			ds.todoDismissedSig = 0
			ds.todoAutoHideSig = 0
			ds.todoDoneMsgSeq = 0
			ds.stopTodoAutoHide()
		}
		if !ds.todoSeen {
			ds.todoSeen = true
			ds.todoAllDone = allDone
			ds.todoCollapsed = true
			if allDone {
				ds.todoDoneMsgSeq = latestUserSeq
			}
			if allDone && !working {
				ds.todoDismissedSig = sig
			} else if allDone {
				a.scheduleDiscTodoAutoHide(c, ds, sig)
			}
		} else if !ds.todoAllDone && allDone {
			ds.todoAllDone = true
			ds.todoCollapsed = true
			ds.todoDoneMsgSeq = latestUserSeq
			a.scheduleDiscTodoAutoHide(c, ds, sig)
		} else {
			ds.todoAllDone = allDone
			if !allDone {
				ds.todoAutoHideSig = 0
				ds.todoDoneMsgSeq = 0
				ds.stopTodoAutoHide()
			} else if ds.todoDismissedSig != sig && ds.todoAutoHideSig != sig {
				a.scheduleDiscTodoAutoHide(c, ds, sig)
			}
		}
		staleTurn := allDone && ds.todoDoneMsgSeq > 0 && latestUserSeq > ds.todoDoneMsgSeq
		if staleTurn {
			ds.stopTodoAutoHide()
			ds.todoDismissedSig = sig
			ds.todoCollapsed = true
		}
		ds.todoLastSig = sig
		if ds.todoDismissedSig == sig {
			s.Collapsed = ds.todoCollapsed
			return s
		}
		m := locales.In(loc)
		s.Visible = true
		s.Sig = sig
		s.Items = todos
		s.Collapsed = ds.todoCollapsed
		s.Msg = &m
		s.OnToggle = func() {
			ds.todoCollapsed = !ds.todoCollapsed
			if ds.todoCollapsed && ds.todoAutoHidePending && ds.todoAllDone && ds.todoLastSig == sig {
				ds.todoAutoHidePending = false
				ds.todoDismissedSig = sig
			}
			a.markDiscDirty()
		}
		s.OnDismiss = func() {
			ds.stopTodoAutoHide()
			ds.todoDismissedSig = sig
			ds.todoCollapsed = true
			a.markDiscDirty()
		}
		return s
	}

	chatTodoBarView(chatTodoBarConfig{
		SlotKey: "disc-todo-bar-slot:" + roomKey,
		Read:    readSnap,
		Chevron: a.chevronIcon,
	})
}

// --- 2. 多级后台任务条（复用 chatTasksBarView，Depth*12pt 缩进、存活直达本机终端、已结束走 openChatTaskWith）

func discAggregateMemberTasks(d *discDetail) (runningCount int, items []chatTaskItemView) {
	if d == nil || len(d.memberTasks) == 0 {
		return 0, nil
	}
	seenID := map[string]bool{}
	seenMem := map[string]bool{}
	appendState := func(st rpc.SessionChatTasksState) {
		runningCount += st.RunningCount
		for _, it := range sessionChatTasksToViews(st.Items) {
			if it.ID != "" && seenID[it.ID] {
				continue
			}
			if it.ID != "" {
				seenID[it.ID] = true
			}
			items = append(items, it)
		}
	}
	members := activeMembers(d)
	if direct := singleDirectBotMember(d, members); direct != nil {
		if st, ok := d.memberTasks[direct.ID]; ok {
			seenMem[direct.ID] = true
			appendState(st)
		}
	}
	for _, mem := range members {
		if seenMem[mem.ID] {
			continue
		}
		if st, ok := d.memberTasks[mem.ID]; ok {
			seenMem[mem.ID] = true
			appendState(st)
		}
	}
	var extraKeys []string
	for k := range d.memberTasks {
		if !seenMem[k] {
			extraKeys = append(extraKeys, k)
		}
	}
	slices.Sort(extraKeys)
	for _, k := range extraKeys {
		appendState(d.memberTasks[k])
	}
	return runningCount, items
}

func discLatestUserMsgMs(d *discDetail) int64 {
	if d == nil {
		return 0
	}
	for i := len(d.msgs) - 1; i >= 0; i-- {
		if d.msgs[i].Kind == "user" && !d.msgs[i].CreatedAt.IsZero() {
			return d.msgs[i].CreatedAt.UnixMilli()
		}
	}
	return 0
}

func (a *app) scheduleDiscBGTasksExpire(c *ui.Context, ds *discDockState, sig uint64, visible []chatTaskItemView, now time.Time) {
	if ds == nil || sig == 0 || ds.bgTasksExpireSig == sig {
		return
	}
	var earliest time.Time
	for _, it := range visible {
		if it.Status == "running" || it.EndedAtMs <= 0 {
			continue
		}
		exp := time.UnixMilli(it.EndedAtMs).Add(chatTaskEndedRetainTTL)
		if earliest.IsZero() || exp.Before(earliest) {
			earliest = exp
		}
	}
	if earliest.IsZero() {
		ds.stopBGTasksExpire()
		return
	}
	wait := earliest.Sub(now)
	if wait < 0 {
		wait = 0
	}
	ctx := c
	if ctx == nil {
		ctx = a.uiContext()
	}
	if ctx == nil {
		return
	}
	ds.stopBGTasksExpire()
	ds.bgTasksExpireSig = sig
	ds.bgTasksExpireStop = ctx.After(wait+50*time.Millisecond, func() {
		ds.bgTasksExpireStop = nil
		ds.bgTasksExpireSig = 0
		a.markDiscDirty()
	})
}

func (a *app) openDiscTaskItem(c *ui.Context, roomKey string, it chatTaskItemView) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if it.TerminalID != "" {
		if w, term := owner.findTerminal(it.TerminalID); w != nil && term != nil && term.Running {
			owner = a.activateLocalOwnerView()
			owner.openTerminal(w.ID, term.ID)
			owner.markDirty()
			return
		}
	}
	if it.Kind == "worker" {
		if tid := extractTaskIDFromTaskItem(it.ID); tid != "" {
			owner = a.activateLocalOwnerView()
			q := owner.discussionRequest()
			owner.openChatTaskWith(tid, chatTaskOpenOptions{
				LocalFS: true,
				Invoke:  q.invoke,
				Update:  q.update,
			})
			return
		}
	}
	if copyText := strings.TrimSpace(cmp.Or(it.Command, it.Description, it.ID)); copyText != "" && c != nil {
		c.WriteClipboard(copyText)
	}
}

func (a *app) discTasksBar(c *ui.Context, roomKey string, ds *discDockState) {
	readSnap := func() chatTasksBarSnapshot {
		a.sigs.discSig().Get()
		ds.compSig.Get()
		th := currentTheme(c)
		loc := clockLocale(c.Locale(), c.Region().Get().HourCycle)
		d := a.discDetailFor(roomKey)
		s := chatTasksBarSnapshot{
			Collapsed: ds.bgTasksCollapsed,
			MaxWidth:  a.transcriptWidth(),
			Theme:     th,
			Locale:    loc,
		}
		if d == nil || !d.writable() {
			return s
		}
		runningCount, rawItems := discAggregateMemberTasks(d)
		now := time.Now()
		visible := chatFilterVisibleTasks(rawItems, now)
		sig := chatTaskItemsFingerprint(runningCount, visible)
		if sig == 0 {
			ds.resetBGTasksState()
			s.Collapsed = true
			return s
		}
		allEnded := runningCount <= 0 && len(visible) > 0
		latestEndedMs := chatLatestEndedTaskMs(visible)
		staleEnded := allEnded && latestEndedMs > 0 && discLatestUserMsgMs(d) > latestEndedMs
		if ds.bgTasksDismissedSig != 0 && ds.bgTasksDismissedSig != sig {
			ds.bgTasksDismissedSig = 0
		}
		if !ds.bgTasksSeen {
			ds.bgTasksSeen = true
			ds.bgTasksAllDone = allEnded
			ds.bgTasksCollapsed = true
		} else if !ds.bgTasksAllDone && allEnded {
			ds.bgTasksAllDone = true
			ds.bgTasksCollapsed = true
		} else {
			ds.bgTasksAllDone = allEnded
		}
		if staleEnded {
			ds.stopBGTasksExpire()
			ds.bgTasksDismissedSig = sig
			ds.bgTasksCollapsed = true
		}
		hasTimedEnded := false
		for _, it := range visible {
			if it.Status != "running" && it.EndedAtMs > 0 {
				hasTimedEnded = true
				break
			}
		}
		if hasTimedEnded && !staleEnded && ds.bgTasksDismissedSig != sig {
			a.scheduleDiscBGTasksExpire(c, ds, sig, visible, now)
		} else {
			ds.stopBGTasksExpire()
		}
		ds.bgTasksLastSig = sig
		if ds.bgTasksDismissedSig == sig {
			s.Collapsed = ds.bgTasksCollapsed
			return s
		}
		m := locales.In(loc)
		s.Visible = true
		s.Sig = sig
		s.RunningCount = runningCount
		s.VisibleItems = visible
		s.Collapsed = ds.bgTasksCollapsed
		s.Msg = &m
		s.OnToggle = func() {
			ds.bgTasksCollapsed = !ds.bgTasksCollapsed
			a.markDiscDirty()
		}
		if liveWorkers := a.discLiveWorkers(d); len(liveWorkers) > 0 {
			lw := liveWorkers[0]
			s.OnOpenTerminal = func() {
				a.openDiscTabTerm(d.key, lw.wsID, lw.termID)
				a.markDirty()
			}
		}
		s.OnDismiss = func() {
			ds.stopBGTasksExpire()
			ds.bgTasksDismissedSig = sig
			ds.bgTasksCollapsed = true
			a.markDiscDirty()
		}
		s.OnClickItem = func(it chatTaskItemView) {
			a.openDiscTaskItem(c, roomKey, it)
		}
		return s
	}

	chatTasksBarView(chatTasksBarConfig{
		SlotKey: "disc-tasks-bar-slot:" + roomKey,
		Read:    readSnap,
		Chevron: a.chevronIcon,
	})
}

// --- 3. 底部停靠垂直编号权限审批卡（复用 chatPermissionDock，替换旧横向审批条）

func discPermsFingerprint(perms []discPerm, busy, expanded map[string]bool, errs map[string]string) uint64 {
	if len(perms) == 0 {
		return 0
	}
	h := fnv.New64a()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	for _, p := range perms {
		write(p.ID)
		write(p.Tool)
		write(p.Summary)
		write(p.FullCommand)
		write(p.Workspace)
		write(p.RuleLabel)
		for _, seg := range p.BlockedSegments {
			write(seg)
		}
		if p.AllowRoundEligible {
			write("R")
		}
		if busy[p.ID] {
			write("B")
		}
		if expanded[p.ID] {
			write("E")
		}
		write(errs[p.ID])
	}
	return h.Sum64()
}

func (a *app) copyDiscPermText(ds *discDockState, copyKey, text string) {
	if ds == nil || text == "" {
		return
	}
	if c := a.uiContext(); c != nil {
		c.WriteClipboard(text)
	} else {
		mygo.Clipboard.WriteText(text)
	}
	ds.copiedKey = copyKey
	if ds.copiedSig != nil {
		ds.copiedSig.Set(copyKey)
	}
	if ds.copiedStop != nil {
		ds.copiedStop()
		ds.copiedStop = nil
	}
	if c := a.uiContext(); c != nil {
		ds.copiedStop = c.After(1500*time.Millisecond, func() {
			ds.copiedStop = nil
			if ds.copiedKey == copyKey {
				ds.copiedKey = ""
				if ds.copiedSig != nil {
					ds.copiedSig.Set("")
				}
			}
		})
	}
}

func (a *app) scheduleDiscPermFeedbackClear(ds *discDockState) {
	if ds.permFeedbackStop != nil {
		ds.permFeedbackStop()
		ds.permFeedbackStop = nil
	}
	c := a.uiContext()
	if c == nil {
		return
	}
	ds.permFeedbackStop = c.After(4*time.Second, func() {
		ds.permFeedbackStop = nil
		if ds.permFeedback != "" {
			ds.permFeedback = ""
			ds.bumpPerm()
			a.markDiscDirty()
		}
	})
}

func (a *app) decideDiscPermission(roomKey string, ds *discDockState, permID, behavior string) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	b := &owner.disc
	if permID == "" || b.permBusy[permID] {
		return
	}
	if b.permBusy == nil {
		b.permBusy = map[string]bool{}
	}
	b.permBusy[permID] = true
	delete(b.permErr, permID)
	if ds != nil {
		ds.bumpPerm()
	}
	owner.markDiscDirty()

	q := owner.discussionRequest()
	go func() {
		var res rpc.PermissionDecideResult
		err := q.call("discussion.permission.decide", map[string]any{"permId": permID, "behavior": behavior}, &res, 10*time.Second)
		owner.update(func() {
			delete(owner.disc.permBusy, permID)
			if err != nil {
				if owner.disc.permErr == nil {
					owner.disc.permErr = map[string]string{}
				}
				owner.disc.permErr[permID] = errtext.Text(err)
			} else {
				delete(owner.disc.permErr, permID)
				if !res.Decided && res.Resolved != nil && ds != nil {
					ds.permFeedback = formatPermResolvedFeedback(appL(), res.Resolved)
					owner.scheduleDiscPermFeedbackClear(ds)
				}
			}
			if ds != nil {
				ds.bumpPerm()
			}
			owner.markDiscDirty()
		})
		q.refresh()
	}()
}

// handleDiscPermKey 在挂起权限审批卡存在且输入区纯空、无浮层遮挡、无 IME 组合态时，承接 ↑/↓/←/→、Enter 与 1–4 快捷审批。
func (a *app) handleDiscPermKey(roomKey string, d *discDetail, ds *discDockState, key ui.Key, mods ui.Modifiers) bool {
	if mods != 0 || d == nil || ds == nil || !d.writable() || len(d.perms) == 0 ||
		ds.termPeekOpen || ds.lightbox.open || ds.ctxOpen {
		return false
	}
	b := &a.disc
	if b.sel != roomKey || b.answerQ != "" {
		return false
	}
	curText := b.text
	if ds.textSig != nil {
		curText = ds.textSig.Peek()
	}
	if strings.TrimSpace(curText) != "" || len(b.atts) > 0 || len(b.recalledAtts) > 0 {
		return false
	}
	if ds.inputEl != nil && ds.inputEl.Valid() && ds.inputEl.Composing() {
		return false
	}
	perm := d.perms[0]
	if b.permBusy[perm.ID] {
		return false
	}
	opts := chatPermOptionsFrom(appL(), perm.AllowRoundEligible, perm.RuleLabel)
	if len(opts) == 0 {
		return false
	}
	if ds.permFocusID != perm.ID {
		ds.permFocusID = perm.ID
		ds.permFocusIdx = 0
	}
	if ds.permFocusIdx < 0 || ds.permFocusIdx >= len(opts) {
		ds.permFocusIdx = 0
	}

	switch key {
	case ui.KeyUp, ui.KeyLeft:
		ds.permFocusIdx = (ds.permFocusIdx - 1 + len(opts)) % len(opts)
		ds.permFocusScroll = true
		ds.bumpPerm()
		return true
	case ui.KeyDown, ui.KeyRight:
		ds.permFocusIdx = (ds.permFocusIdx + 1) % len(opts)
		ds.permFocusScroll = true
		ds.bumpPerm()
		return true
	case ui.KeyEnter:
		a.decideDiscPermission(roomKey, ds, perm.ID, opts[ds.permFocusIdx].Behavior)
		return true
	case ui.Key1, ui.Key2, ui.Key3, ui.Key4:
		idx := int(key - ui.Key1)
		if idx >= 0 && idx < len(opts) {
			ds.permFocusIdx = idx
			a.decideDiscPermission(roomKey, ds, perm.ID, opts[idx].Behavior)
			return true
		}
	}
	return false
}

func (a *app) discPermissionDockView(c *ui.Context, roomKey string, ds *discDockState) {
	type permDockKey struct {
		count    int
		sig      uint64
		permRev  uint64
		canWrite bool
		feedback string
		theme    *ui.Theme
		locale   string
	}
	ui.DynamicOn(func() permDockKey {
		a.sigs.discSig().Get()
		permRev := ds.permSig.Get()
		d := a.discDetailFor(roomKey)
		k := permDockKey{
			permRev:  permRev,
			canWrite: d != nil && d.writable(),
			feedback: ds.permFeedback,
			theme:    currentTheme(c),
			locale:   clockLocale(c.Locale(), c.Region().Get().HourCycle),
		}
		if d != nil && d.writable() {
			k.count = len(d.perms)
			k.sig = discPermsFingerprint(d.perms, a.disc.permBusy, a.disc.permExpanded, a.disc.permErr)
		}
		return k
	}, func(k permDockKey) {
		if k.count == 0 && k.feedback == "" {
			return
		}
		d := a.discDetailFor(roomKey)
		m := locales.In(k.locale)
		b := &a.disc
		var items []chatPermissionItem
		focusIdx := -1
		if d != nil && k.count > 0 {
			items = make([]chatPermissionItem, 0, len(d.perms))
			for idx, perm := range d.perms {
				if idx == 0 {
					opts := chatPermOptionsFrom(m, perm.AllowRoundEligible, perm.RuleLabel)
					if ds.permFocusID != perm.ID {
						ds.permFocusID = perm.ID
						ds.permFocusIdx = 0
					}
					if ds.permFocusIdx < 0 || ds.permFocusIdx >= len(opts) {
						ds.permFocusIdx = 0
					}
					focusIdx = ds.permFocusIdx
				}
				items = append(items, chatPermissionItem{
					ID:                 perm.ID,
					Tool:               perm.Tool,
					Summary:            perm.Summary,
					FullCommand:        perm.FullCommand,
					Workspace:          perm.Workspace,
					BlockedSegments:    perm.BlockedSegments,
					RuleLabel:          perm.RuleLabel,
					AllowRoundEligible: perm.AllowRoundEligible,
					Busy:               b.permBusy[perm.ID],
					Error:              b.permErr[perm.ID],
					Expanded:           b.permExpanded[perm.ID],
				})
			}
		}

		chatPermissionDock(chatPermissionDockConfig{
			Items:             items,
			Feedback:          k.feedback,
			CanWrite:          k.canWrite,
			PrimaryFocusIdx:   focusIdx,
			ScrollFocusedInto: ds.permFocusScroll,
			OnFocusScrolled: func() {
				ds.permFocusScroll = false
			},
			CopiedSig: ds.copiedSig,
			MaxWidth:  a.transcriptWidth(),
			Theme:     k.theme,
			Msg:       &m,
			OnDismissFeedback: func() {
				ds.permFeedback = ""
				ds.bumpPerm()
			},
			OnPeekTerminal: func(permID string) {
				det := a.discDetailFor(roomKey)
				if det == nil {
					return
				}
				for _, perm := range det.perms {
					if perm.ID == permID && perm.Worker != "" {
						wsID := det.info.WorkspaceID
						if x, ok := det.execs[perm.ExecID]; ok && x.WorkspaceID != "" {
							wsID = x.WorkspaceID
						} else if mem := det.member(perm.Member); mem != nil && mem.WorkspaceID != "" {
							wsID = mem.WorkspaceID
						}
						a.openDiscTermPeek(roomKey, wsID, perm.Worker, ds)
						return
					}
				}
			},
			OnToggleFold: func(permID string, nextExpanded bool) {
				if b.permExpanded == nil {
					b.permExpanded = map[string]bool{}
				}
				b.permExpanded[permID] = nextExpanded
				ds.bumpPerm()
				a.markDiscDirty()
			},
			OnCopyCommand: func(_, copyKey, cmd string) {
				a.copyDiscPermText(ds, copyKey, cmd)
			},
			OnDecide: func(permID, behavior string) {
				a.decideDiscPermission(roomKey, ds, permID, behavior)
			},
		})
	})
}

// --- 机器人审批终端速览弹窗（经本机 discussionRequest 调 terminal.read）

func (a *app) openDiscTermPeek(roomKey, wsID, workerID string, ds *discDockState) {
	if ds == nil || workerID == "" {
		return
	}
	ds.termPeekOpen = true
	ds.termPeekWorker = workerID
	ds.termPeekWSID = wsID
	ds.termPeekLines = nil
	ds.termPeekErr = ""
	if ds.termPeekOpenSig != nil {
		ds.termPeekOpenSig.Set(true)
	}
	a.refreshDiscTermPeek(roomKey, ds)
}

func (a *app) closeDiscTermPeek(ds *discDockState) {
	if ds == nil || !ds.termPeekOpen {
		return
	}
	ds.termPeekOpen = false
	ds.termPeekLoading = false
	ds.termPeekLines = nil
	ds.termPeekErr = ""
	ds.termPeekSeq++
	if ds.termPeekOpenSig != nil {
		ds.termPeekOpenSig.Set(false)
	}
	ds.bumpTermPeek()
	if ds.inputEl != nil && ds.inputEl.Valid() {
		ds.inputEl.Focus()
	}
}

func (a *app) refreshDiscTermPeek(roomKey string, ds *discDockState) {
	if ds == nil || ds.termPeekWorker == "" {
		return
	}
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	q := owner.discussionRequest()
	if q.client == nil {
		ds.termPeekLoading = false
		ds.termPeekErr = errtext.Text(rpc.Errorf(rpc.CodeInternal, "disconnected"))
		ds.bumpTermPeek()
		return
	}
	ds.termPeekSeq++
	seq := ds.termPeekSeq
	workerID := ds.termPeekWorker
	ds.termPeekLoading = true
	ds.termPeekErr = ""
	ds.bumpTermPeek()

	go func() {
		ctx, cancel := context.WithTimeout(owner.windowContext(), 8*time.Second)
		var res struct {
			Lines []string `json:"lines"`
		}
		err := q.invoke(ctx, "terminal.read", map[string]any{"terminal": workerID, "screen": true}, &res)
		cancel()
		owner.updateScoped(nil, func() {
			if ds.termPeekSeq != seq || !ds.termPeekOpen {
				return
			}
			ds.termPeekLoading = false
			if err != nil {
				ds.termPeekErr = errtext.Text(err)
			} else {
				lines := slices.Clone(res.Lines)
				for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
					lines = lines[:len(lines)-1]
				}
				ds.termPeekLines = lines
			}
			ds.bumpTermPeek()
		})
	}()
}

func (a *app) discTermPeekOverlay(c *ui.Context, roomKey string, ds *discDockState) {
	ui.Show(func() bool {
		return ds.termPeekOpenSig != nil && ds.termPeekOpenSig.Get()
	}, func() {
		ui.Shortcut(0, ui.KeyEscape, func() {
			if ds.termPeekOpen {
				a.closeDiscTermPeek(ds)
			}
		})
		type peekChromeKey struct {
			theme  *ui.Theme
			locale string
		}
		ui.DynamicOn(func() peekChromeKey {
			return peekChromeKey{
				theme:  currentTheme(c),
				locale: clockLocale(c.Locale(), c.Region().Get().HourCycle),
			}
		}, func(ck peekChromeKey) {
			p := colors(ck.theme)
			m := locales.In(ck.locale)
			ui.Box().Key("disc-term-peek-backdrop").Style(
				style.Position(style.Absolute),
				style.Top(0),
				style.Right(0),
				style.Bottom(0),
				style.Left(0),
				style.Align(style.Center),
				style.Justify(style.Center),
				style.Padding(20),
			).PassThrough(true).Children(func() {
				panel := floatingStatic(ui.Column().Key("disc-term-peek-card").Style(
					style.Width(style.Fill),
					style.MaxWidth(chatTermPeekWidth),
					style.MaxHeight(chatTermPeekMaxH),
					style.Padding(12),
					style.Gap(8),
					style.Overflow(style.Clip),
				)).Role(ui.RoleDialog).Label(m.ChatPeekTerminalTitle()).Focusable().FocusRing(false)
				panel.AutoFocus()
				panel.OnKey(func(ev ui.KeyEvent) bool {
					if ev.Mods == 0 && ev.Key == ui.KeyEscape {
						a.closeDiscTermPeek(ds)
						return true
					}
					return false
				})
				panel.Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
						styledIcon(iconTerminal, smallIcon(), p.faint)
						smallText(m.ChatPeekTerminalTitle(), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						ui.DynamicOn(func() bool {
							ds.termPeekSig.Get()
							return ds.termPeekLoading
						}, func(loading bool) {
							if loading {
								hexSpinner(fsSmall, style.Palette.Accent, m.ChatPeekTerminalLoading())
							}
							pressable(iconButtonSized(iconRefresh, m.ChatPeekTerminalRefresh(), compactBox(), smallIcon()).Disabled(loading)).
								Key("disc-peek-refresh").KeepFocus().OnClick(func() {
								if !loading {
									a.refreshDiscTermPeek(roomKey, ds)
								}
							})
						})
						pressable(compactButton(m.CardHandleInTerminal())).Key("disc-peek-switch").OnClick(func() {
							wsID, wid := ds.termPeekWSID, ds.termPeekWorker
							a.closeDiscTermPeek(ds)
							if wid != "" {
								a.openDiscWorkerTerminal(wsID, wid)
							}
						})
						pressable(iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon())).Key("disc-peek-close").OnClick(func() {
							a.closeDiscTermPeek(ds)
						})
					})
					hline()
					type peekBodyKey struct {
						rev    uint64
						theme  *ui.Theme
						locale string
					}
					ui.DynamicOn(func() peekBodyKey {
						return peekBodyKey{
							rev:    ds.termPeekSig.Get(),
							theme:  currentTheme(c),
							locale: clockLocale(c.Locale(), c.Region().Get().HourCycle),
						}
					}, func(bk peekBodyKey) {
						pal := colors(bk.theme)
						msg := locales.In(bk.locale)
						switch {
						case ds.termPeekLoading && len(ds.termPeekLines) == 0:
							ui.Row().Style(style.Padding(12), style.Gap(8), style.Align(style.Center)).Children(func() {
								hexSpinner(fsSmall, style.Palette.Accent, msg.ChatPeekTerminalLoading())
								smallText(msg.ChatPeekTerminalLoading(), style.Palette.TextMuted)
							})
						case ds.termPeekErr != "":
							smallText(ds.termPeekErr, style.Palette.Danger, style.Padding(8))
						case len(ds.termPeekLines) == 0:
							smallText(msg.ChatPeekTerminalEmpty(), style.Palette.TextMuted, style.Padding(8))
						default:
							body := strings.Join(ds.termPeekLines, "\n")
							ui.ScrollView().Style(
								style.Width(style.Fill),
								style.Grow(1),
								style.MinHeight(sz(120)),
								style.MaxHeight(sz(290)),
								style.Radius(rControl),
								style.Background(pal.code),
								style.BorderWidth(hairline),
								style.BorderColor(pal.line),
							).Children(func() {
								ui.Box().Style(style.Padding(8, 12)).Children(func() {
									ui.Text(body).Style(
										style.Font(monoFont),
										style.FontSize(fsSmall),
										style.TextColor(style.Palette.Text),
										style.LineHeight(1.45),
									).Selectable()
								})
							})
						}
					})
				})
			})
		})
	})
}

// --- 4. 独立圆角排队消息托盘（d.queuedDrafts + 兼容外部飞书 ExecQueued）

type discQueueSnapshotResp struct {
	Discussion       string                    `json:"discussion"`
	QueuedDrafts     []store.DiscQueuedMessage `json:"queuedDrafts"`
	QueuePaused      bool                      `json:"queuePaused,omitempty"`
	QueuePauseReason string                    `json:"queuePauseReason,omitempty"`
	QueuePauseError  string                    `json:"queuePauseError,omitempty"`
}

type discQueueRecallResp struct {
	Discussion       string                    `json:"discussion"`
	Item             store.DiscQueuedMessage   `json:"item"`
	RecalledToken    string                    `json:"recalledToken"`
	QueuedDrafts     []store.DiscQueuedMessage `json:"queuedDrafts"`
	QueuePaused      bool                      `json:"queuePaused,omitempty"`
	QueuePauseReason string                    `json:"queuePauseReason,omitempty"`
	QueuePauseError  string                    `json:"queuePauseError,omitempty"`
}

func (a *app) applyDiscQueueSnapshot(roomKey string, drafts []store.DiscQueuedMessage, paused bool, reason, pauseErr string) {
	if d := a.discDetailFor(roomKey); d != nil {
		d.queuedDrafts = drafts
		d.queuePaused = paused
		d.queuePauseReason = reason
		d.queuePauseError = pauseErr
	}
	if ds := a.disc.dockStates[roomKey]; ds != nil {
		ds.bumpQueue()
	}
	a.markDiscDirty()
}

func (ds *discDockState) pruneDiscQueueThumbs(keepPaths map[string]struct{}) {
	if ds == nil || len(ds.queueThumbs) == 0 {
		return
	}
	for p := range ds.queueThumbs {
		if _, ok := keepPaths[p]; !ok {
			delete(ds.queueThumbs, p)
		}
	}
}

func (ds *discDockState) pruneDiscDraftThumbs(keepPaths map[string]struct{}) {
	if ds == nil || len(ds.draftThumbs) == 0 {
		return
	}
	for p := range ds.draftThumbs {
		if _, ok := keepPaths[p]; !ok {
			delete(ds.draftThumbs, p)
		}
	}
}

func (a *app) ensureDiscQueueThumb(roomKey string, ds *discDockState, absPath string) *ui.Bitmap {
	if ds == nil || absPath == "" {
		return nil
	}
	if ds.queueThumbs != nil {
		if bm, ok := ds.queueThumbs[absPath]; ok {
			return bm
		}
	}
	if ds.queueThumbPending != nil && ds.queueThumbPending[absPath] {
		return nil
	}
	if ds.queueThumbPending == nil {
		ds.queueThumbPending = map[string]bool{}
	}
	ds.queueThumbPending[absPath] = true
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	path := absPath
	go func() {
		chatThumbSem <- struct{}{}
		bm := decodeChatAttachmentThumbFile(path)
		<-chatThumbSem
		owner.updateScoped(nil, func() {
			delete(ds.queueThumbPending, path)
			if bm == nil {
				return
			}
			if ds.queueThumbs == nil {
				ds.queueThumbs = map[string]*ui.Bitmap{}
			}
			ds.queueThumbs[path] = bm
			ds.bumpQueue()
			if ds.lightbox.open && ds.lightbox.source == discLightboxQueue {
				ds.bumpLightbox()
			}
		})
	}()
	return nil
}

func (a *app) ensureDiscDraftThumb(roomKey string, ds *discDockState, absPath string) *ui.Bitmap {
	if ds == nil || absPath == "" {
		return nil
	}
	if ds.draftThumbs != nil {
		if bm, ok := ds.draftThumbs[absPath]; ok {
			return bm
		}
	}
	if ds.draftThumbPending != nil && ds.draftThumbPending[absPath] {
		return nil
	}
	if ds.draftThumbPending == nil {
		ds.draftThumbPending = map[string]bool{}
	}
	ds.draftThumbPending[absPath] = true
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	path := absPath
	go func() {
		chatThumbSem <- struct{}{}
		bm := decodeChatAttachmentThumbFile(path)
		<-chatThumbSem
		owner.updateScoped(nil, func() {
			delete(ds.draftThumbPending, path)
			if bm == nil {
				return
			}
			if ds.draftThumbs == nil {
				ds.draftThumbs = map[string]*ui.Bitmap{}
			}
			ds.draftThumbs[path] = bm
			ds.bumpComp()
			if ds.lightbox.open && ds.lightbox.source == discLightboxDraft {
				ds.bumpLightbox()
			}
		})
	}()
	return nil
}

type discMergedQueueEntry struct {
	draft      *store.DiscQueuedMessage
	exec       *discExec
	canPreempt bool
}

// discMergedQueueEntries 按服务端 dispatchMember 的真实调度顺序归并本地 queuedDrafts 与外部 ExecQueued：
// 1) queuePaused == true 时，外部 ExecQueued 不受本地草稿暂停阻塞，排在已暂停的本地草稿之前；
// 2) queuePaused == false 时，按同一时间轴稳定归并（dq.CreatedAt.UnixMilli() < discExecOrderKey(qx) 时草稿在前）；
// 3) 仅位于全局未暂停队首（前方无更早未暂停本地草稿）且为成员首条待执行的 ExecQueued 才允许插队。
func discMergedQueueEntries(d *discDetail) []discMergedQueueEntry {
	if d == nil {
		return nil
	}
	_, _, queuedExecs := discSortedPendingExecs(d)
	if len(d.queuedDrafts) == 0 && len(queuedExecs) == 0 {
		return nil
	}
	out := make([]discMergedQueueEntry, 0, len(d.queuedDrafts)+len(queuedExecs))
	var earlierDraftAll bool
	var earlierDraftByMember map[string]bool
	recordDraft := func(dq store.DiscQueuedMessage) {
		if d.queuePaused {
			return
		}
		if dq.Target == "" {
			earlierDraftAll = true
			return
		}
		if earlierDraftByMember == nil {
			earlierDraftByMember = map[string]bool{}
		}
		earlierDraftByMember[dq.Target] = true
	}
	execCanPreempt := func(qx discExec) bool {
		if !d.queuePaused && (earlierDraftAll || earlierDraftByMember[qx.Member]) {
			return false
		}
		if !d.isFirstPendingForMember(qx.Member, qx.ID) {
			return false
		}
		prev := d.activeExecForMember(qx.Member, qx.ID)
		return prev != nil && prev.State != "starting"
	}

	if d.queuePaused {
		for i := range queuedExecs {
			qx := queuedExecs[i]
			out = append(out, discMergedQueueEntry{
				exec:       &qx,
				canPreempt: execCanPreempt(qx),
			})
		}
		for i := range d.queuedDrafts {
			dq := d.queuedDrafts[i]
			out = append(out, discMergedQueueEntry{draft: &dq})
		}
		return out
	}

	di, ei := 0, 0
	for di < len(d.queuedDrafts) && ei < len(queuedExecs) {
		dq := d.queuedDrafts[di]
		qx := queuedExecs[ei]
		if dq.CreatedAt.UnixMilli() < discExecOrderKey(qx) {
			recordDraft(dq)
			out = append(out, discMergedQueueEntry{draft: &dq})
			di++
		} else {
			out = append(out, discMergedQueueEntry{
				exec:       &qx,
				canPreempt: execCanPreempt(qx),
			})
			ei++
		}
	}
	for ; di < len(d.queuedDrafts); di++ {
		dq := d.queuedDrafts[di]
		recordDraft(dq)
		out = append(out, discMergedQueueEntry{draft: &dq})
	}
	for ; ei < len(queuedExecs); ei++ {
		qx := queuedExecs[ei]
		out = append(out, discMergedQueueEntry{
			exec:       &qx,
			canPreempt: execCanPreempt(qx),
		})
	}
	return out
}

func discQueueTrayFingerprint(d *discDetail, entries []discMergedQueueEntry, busy map[string]bool) uint64 {
	h := fnv.New64a()
	write := func(s string) {
		_, _ = h.Write([]byte(s))
		_, _ = h.Write([]byte{0})
	}
	if d == nil {
		return 0
	}
	if d.queuePaused {
		write("P")
	}
	write(d.queuePauseReason)
	write(d.queuePauseError)
	for _, entry := range entries {
		if entry.draft != nil {
			dq := *entry.draft
			write("D:" + dq.ID)
			write(dq.Body)
			if busy[dq.ID] {
				write("B")
			}
			for _, att := range dq.Attachments {
				write(att.ID)
				write(att.Path)
				write(att.Name)
			}
			continue
		}
		if entry.exec != nil {
			x := *entry.exec
			write(discQueueExecIDPrefix + x.ID)
			write(x.Message)
			if entry.canPreempt {
				if prev := d.activeExecForMember(x.Member, x.ID); prev != nil {
					write("PRE:" + prev.ID)
				}
			}
			if busy[discQueueExecIDPrefix+x.ID] {
				write("B")
			}
		}
	}
	if busy["resume"] {
		write("R")
	}
	return h.Sum64()
}

func (a *app) discQueueTray(c *ui.Context, roomKey string, ds *discDockState) {
	type queueTrayKey struct {
		show      bool
		count     int
		paused    bool
		collapsed bool
		waiting   bool
		canWrite  bool
		sig       uint64
		rev       uint64
		theme     *ui.Theme
		locale    string
	}
	ui.DynamicOn(func() queueTrayKey {
		a.sigs.discSig().Get()
		rev := ds.queueSig.Get()
		d := a.discDetailFor(roomKey)
		k := queueTrayKey{
			collapsed: ds.queueCollapsed,
			canWrite:  d != nil && d.writable(),
			rev:       rev,
			theme:     currentTheme(c),
			locale:    clockLocale(c.Locale(), c.Region().Get().HourCycle),
		}
		if d == nil || !d.writable() {
			return k
		}
		entries := discMergedQueueEntries(d)
		if len(entries) == 0 {
			return k
		}
		k.show = true
		k.count = len(entries)
		k.paused = d.queuePaused
		k.waiting = len(d.perms) > 0 || d.hasLiveWaiting()
		k.sig = discQueueTrayFingerprint(d, entries, ds.queueBusy)
		return k
	}, func(k queueTrayKey) {
		d := a.discDetailFor(roomKey)
		if !k.show || d == nil {
			ds.pruneDiscQueueThumbs(nil)
			return
		}
		entries := discMergedQueueEntries(d)
		if len(entries) == 0 {
			ds.pruneDiscQueueThumbs(nil)
			return
		}
		m := locales.In(k.locale)
		keepThumbs := map[string]struct{}{}
		items := make([]chatQueueTrayItem, 0, len(entries))
		execMap := make(map[string]discExec)

		for _, entry := range entries {
			if entry.draft != nil {
				dq := *entry.draft
				var imgAtts []store.Attachment
				for _, att := range dq.Attachments {
					if isDiscAttachmentImage(att.Name, att.Type) {
						imgAtts = append(imgAtts, att)
					}
				}
				thumbs := make([]chatQueueTrayThumb, len(imgAtts))
				for ti, imgAtt := range imgAtts {
					abs := a.resolveDiscAttachmentAbsPath(d, imgAtt.Path)
					if abs != "" {
						keepThumbs[abs] = struct{}{}
					}
					var bm *ui.Bitmap
					if ti < chatQueueMaxVisibleThumbs && abs != "" {
						bm = a.ensureDiscQueueThumb(roomKey, ds, abs)
					}
					thumbs[ti] = chatQueueTrayThumb{
						Bitmap: bm,
						Label:  cmp.Or(imgAtt.Name, m.ChatLightboxTitle()),
					}
				}
				summary := oneLine(dq.Body)
				muted := false
				if summary == "" {
					muted = true
					if len(imgAtts) > 0 {
						summary = m.ChatQueueImageOnlyLabel(len(imgAtts))
					} else if len(dq.Attachments) > 0 {
						summary = m.ChatQueueAttachmentsCount(len(dq.Attachments))
					} else {
						summary = dq.ID
					}
				}
				items = append(items, chatQueueTrayItem{
					ID:           dq.ID,
					Summary:      summary,
					SummaryMuted: muted,
					Thumbs:       thumbs,
					Busy:         ds.isQueueBusy(dq.ID),
				})
				continue
			}
			if entry.exec != nil {
				qx := *entry.exec
				itemID := discQueueExecIDPrefix + qx.ID
				execMap[itemID] = qx
				pm := d.msg(qx.Message)
				var thumbs []chatQueueTrayThumb
				var imgAtts []discAttachment
				if pm != nil {
					for _, att := range pm.Attachments {
						if isDiscAttachmentImage(att.Name, att.Type) {
							imgAtts = append(imgAtts, att)
						}
					}
					thumbs = make([]chatQueueTrayThumb, len(imgAtts))
					for ti, imgAtt := range imgAtts {
						abs := a.resolveDiscAttachmentAbsPath(d, imgAtt.Path)
						if abs != "" {
							keepThumbs[abs] = struct{}{}
						}
						var bm *ui.Bitmap
						if ti < chatQueueMaxVisibleThumbs && abs != "" {
							bm = a.ensureDiscQueueThumb(roomKey, ds, abs)
						}
						thumbs[ti] = chatQueueTrayThumb{
							Bitmap: bm,
							Label:  cmp.Or(imgAtt.Name, m.ChatLightboxTitle()),
						}
					}
				}
				summary := ""
				if pm != nil {
					summary = oneLine(pm.Body)
				}
				muted := false
				if summary == "" {
					muted = true
					if len(imgAtts) > 0 {
						summary = m.ChatQueueImageOnlyLabel(len(imgAtts))
					} else if pm != nil && len(pm.Attachments) > 0 {
						summary = m.ChatQueueAttachmentsCount(len(pm.Attachments))
					} else {
						summary = qx.ID
					}
				}
				sourceTag := ""
				if d.info.Lark {
					switch d.info.LarkChatType {
					case "task":
						sourceTag = m.BotsLarkTaskBadge()
					case "group":
						sourceTag = m.DiscLarkSource()
					default:
						sourceTag = m.DiscPermSourceFeishu()
					}
				} else if pm != nil && pm.AuthorName != "" && pm.AuthorID != a.selfID(d) {
					sourceTag = pm.AuthorName
				}
				items = append(items, chatQueueTrayItem{
					ID:           itemID,
					Summary:      summary,
					SummaryMuted: muted,
					SourceTag:    sourceTag,
					Thumbs:       thumbs,
					Busy:         ds.isQueueBusy(itemID),
					HideSendNow:  !entry.canPreempt,
					HideEdit:     true,
				})
			}
		}

		ds.pruneDiscQueueThumbs(keepThumbs)

		var onResume func()
		if len(d.queuedDrafts) > 0 {
			onResume = func() {
				a.resumeDiscQueue(roomKey, ds)
			}
		}

		chatQueueTrayView(chatQueueTrayConfig{
			Items:       items,
			Paused:      d.queuePaused,
			PauseReason: d.queuePauseReason,
			PauseError:  d.queuePauseError,
			Waiting:     k.waiting,
			Collapsed:   k.collapsed,
			CanWrite:    k.canWrite,
			ResumeBusy:  ds.isQueueBusy("resume"),
			MaxWidth:    a.transcriptWidth(),
			Theme:       k.theme,
			Msg:         &m,
			OnToggleCollapse: func() {
				ds.queueCollapsed = !ds.queueCollapsed
				ds.bumpQueue()
			},
			OnResume: onResume,
			OnOpenThumb: func(itemID string, pos, imgIdx int) {
				det := a.discDetailFor(roomKey)
				if det == nil {
					return
				}
				if strings.HasPrefix(itemID, discQueueExecIDPrefix) {
					if qx, ok := execMap[itemID]; ok {
						if pm := det.msg(qx.Message); pm != nil {
							idx := 0
							for _, att := range pm.Attachments {
								if !isDiscAttachmentImage(att.Name, att.Type) {
									continue
								}
								if idx == imgIdx {
									if abs := a.resolveDiscAttachmentAbsPath(det, att.Path); abs != "" {
										a.openDiscImage(abs)
										a.markDirty()
									}
									return
								}
								idx++
							}
						}
					}
					return
				}
				a.openDiscQueueLightbox(roomKey, det, ds, itemID, pos, imgIdx)
			},
			OnSendNow: func(itemID string) {
				if strings.HasPrefix(itemID, discQueueExecIDPrefix) {
					if ds.isQueueBusy(itemID) {
						return
					}
					det := a.discDetailFor(roomKey)
					if qx, ok := execMap[itemID]; ok && det != nil {
						if prev := det.activeExecForMember(qx.Member, qx.ID); prev != nil && prev.State != "starting" {
							ds.dismissEndedBGTasks(a)
							ds.setQueueBusy(itemID, true)
							owner := a.windowOwner()
							if owner == nil {
								owner = a
							}
							q := owner.discussionRequest()
							execID, prevID := qx.ID, prev.ID
							go func() {
								err := q.call("discussion.interrupt_prev", map[string]any{"execution": execID, "prevExec": prevID}, nil, 15*time.Second)
								owner.update(func() {
									ds.setQueueBusy(itemID, false)
									if err != nil {
										ds.composerErr = errtext.Text(err)
										ds.bumpComp()
									}
								})
								q.refresh()
							}()
						}
					}
					return
				}
				a.sendNowDiscQueueItem(roomKey, ds, itemID)
			},
			OnEdit: func(itemID string) {
				if strings.HasPrefix(itemID, discQueueExecIDPrefix) {
					return
				}
				a.recallDiscQueueItem(roomKey, ds, itemID)
			},
			OnRemove: func(itemID string) {
				if strings.HasPrefix(itemID, discQueueExecIDPrefix) {
					if ds.isQueueBusy(itemID) {
						return
					}
					if qx, ok := execMap[itemID]; ok {
						ds.setQueueBusy(itemID, true)
						owner := a.windowOwner()
						if owner == nil {
							owner = a
						}
						q := owner.discussionRequest()
						execID := qx.ID
						go func() {
							err := q.call("discussion.cancel", map[string]any{"execution": execID}, nil, 15*time.Second)
							owner.update(func() {
								ds.setQueueBusy(itemID, false)
								if err != nil {
									ds.composerErr = errtext.Text(err)
									ds.bumpComp()
								}
							})
							q.refresh()
						}()
					}
					return
				}
				a.removeDiscQueueItem(roomKey, ds, itemID, "")
			},
		})
	})
}

// --- 机器人预发送队列写操作与无弹窗软停（全部走本机 windowOwner().discussionRequest()）

func (a *app) enqueueDiscMessage(key string, params map[string]any, fallbackPost bool) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	q := owner.discussionRequest()
	ds := owner.discDockFor(key)
	ds.dismissCompletedTodo(owner)
	ds.dismissEndedBGTasks(owner)
	body, _ := params["body"].(string)
	request := owner.disc.beginSend("", body, false)
	params["clientId"] = request.clientID
	ds.composerErr = ""
	ds.bumpComp()

	go func() {
		var res discQueueSnapshotResp
		ctx, cancel := context.WithTimeout(owner.windowContext(), 30*time.Second)
		err := q.invoke(ctx, "discussion.queue.enqueue", params, &res)
		cancel()
		if err != nil && fallbackPost && isRPCMethodNotFound(err) {
			// 热升级兼容降级：老常驻进程尚未实现 discussion.queue.enqueue 时，对普通文本/新附件自动回退 discussion.post。
			var postRes struct{ Message discMessage }
			postErr := q.call("discussion.post", params, &postRes, 30*time.Second)
			owner.update(func() {
				b := &owner.disc
				b.finishSend(key, request, postErr == nil && q.current())
				if postErr == nil && q.current() && owner.activeDiscKey() == key {
					b.stickBottom()
					if postRes.Message.Seq > 0 {
						owner.markDiscRead(key, postRes.Message.Seq)
					}
				}
				if postErr != nil {
					ds.composerErr = errtext.Text(postErr)
				}
				ds.bumpComp()
				owner.markDiscDirty()
			})
			q.refresh()
			return
		}
		if err != nil {
			owner.update(func() {
				owner.err = errtext.Text(err)
				ds.composerErr = errtext.Text(err)
				owner.disc.finishSend(key, request, false)
				ds.bumpComp()
				owner.markDiscDirty()
			})
			return
		}
		owner.update(func() {
			b := &owner.disc
			b.finishSend(key, request, q.current())
			if q.current() {
				owner.applyDiscQueueSnapshot(key, res.QueuedDrafts, res.QueuePaused, res.QueuePauseReason, res.QueuePauseError)
			}
			ds.bumpComp()
		})
		q.refresh()
	}()
}

func (a *app) recallDiscQueueItem(roomKey string, ds *discDockState, itemID string) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if ds == nil || itemID == "" || ds.isQueueBusy(itemID) {
		return
	}
	d := owner.discDetailFor(roomKey)
	if d == nil || !d.writable() {
		return
	}
	// 发起召回前先校验合并后附件数不超 10 个，避免超限时已把服务端条目移出队列。
	if idx := slices.IndexFunc(d.queuedDrafts, func(it store.DiscQueuedMessage) bool { return it.ID == itemID }); idx >= 0 {
		dr := owner.disc.discDraft
		if owner.disc.sel != roomKey {
			dr = owner.disc.drafts[roomKey]
		}
		total := len(dr.atts) + len(dr.recalledAtts)
		for _, att := range d.queuedDrafts[idx].Attachments {
			if !slices.ContainsFunc(dr.recalledAtts, func(cur discRecalledAttachment) bool { return cur.AttachmentID == att.ID }) {
				total++
			}
		}
		if total > discMaxDraftAttachments {
			ds.composerErr = appL().DiscTooManyAttachments(discMaxDraftAttachments)
			ds.bumpComp()
			return
		}
	}

	q := owner.discussionRequest()
	ds.setQueueBusy(itemID, true)
	go func() {
		var res discQueueRecallResp
		err := q.call("discussion.queue.recall", map[string]any{"discussion": roomKey, "id": itemID}, &res, 15*time.Second)
		owner.update(func() {
			ds.setQueueBusy(itemID, false)
			if err != nil {
				ds.composerErr = errtext.Text(err)
				ds.bumpComp()
				return
			}
			if ds.lightbox.open && ds.lightbox.source == discLightboxQueue && ds.lightbox.itemID == itemID {
				ds.closeLightbox()
			}
			owner.applyDiscQueueSnapshot(roomKey, res.QueuedDrafts, res.QueuePaused, res.QueuePauseReason, res.QueuePauseError)

			det := owner.discDetailFor(roomKey)
			b := &owner.disc
			recalledText := res.Item.Body
			ds.composerErr = ""
			wasFocused := b.sel == roomKey
			var finalText string
			var limitErr string
			b.editDraft(roomKey, func(dr *discDraft) {
				curText := dr.text
				if b.sel == roomKey && ds.textSig != nil {
					curText = ds.textSig.Peek()
				}
				mergedText := recalledText
				if strings.TrimSpace(curText) != "" {
					if strings.TrimSpace(recalledText) != "" {
						mergedText = strings.TrimRight(recalledText, "\n") + "\n" + curText
					} else {
						mergedText = curText
					}
				}
				finalText = mergedText
				dr.text = mergedText
				if dr.quote == "" && res.Item.Quote != "" {
					dr.quote = res.Item.Quote
				}
				if res.Item.SyncToLark {
					dr.syncToLark = true
				}
				for _, att := range res.Item.Attachments {
					if slices.ContainsFunc(dr.recalledAtts, func(cur discRecalledAttachment) bool { return cur.AttachmentID == att.ID }) {
						continue
					}
					if len(dr.atts)+len(dr.recalledAtts) >= discMaxDraftAttachments {
						limitErr = appL().DiscTooManyAttachments(discMaxDraftAttachments)
						break
					}
					dr.recalledAtts = append(dr.recalledAtts, discRecalledAttachment{
						Token:        res.RecalledToken,
						AttachmentID: att.ID,
						Name:         att.Name,
						Path:         att.Path,
						Type:         att.Type,
						Size:         att.Size,
					})
					if isDiscAttachmentImage(att.Name, att.Type) {
						abs := owner.resolveDiscAttachmentAbsPath(det, att.Path)
						if abs != "" && ds.queueThumbs != nil {
							if bm := ds.queueThumbs[abs]; bm != nil {
								if ds.draftThumbs == nil {
									ds.draftThumbs = map[string]*ui.Bitmap{}
								}
								ds.draftThumbs[abs] = bm
							}
						}
					}
				}
				dr.clientID = ""
				if b.sel == roomKey {
					setTextAreaTextAtEnd(ds.inputEl, ds.textSig, mergedText, true)
				}
			})
			if wasFocused {
				b.saveDraft()
			} else {
				// 分屏非焦点房间召回成功后主动切焦至该会话并将光标置尾，避免召回内容停在只读输入卡。
				owner.openDiscTab(roomKey)
				if ds.inputEl != nil && ds.inputEl.Valid() {
					ds.inputEl.ReplaceText(0, math.MaxInt, finalText)
					end := utf8.RuneCountInString(finalText)
					ds.inputEl.SetTextSelection(end, end)
					ds.inputEl.Focus()
				}
			}
			// setTextAreaTextAtEnd / ReplaceText 会同步触发 in.OnChange 清空 composerErr，因此在文本写回后再保留超限告警。
			if limitErr != "" {
				ds.composerErr = limitErr
			}
			ds.bumpComp()
			owner.markDiscDirty()
		})
		q.refresh()
	}()
}

func (a *app) removeDiscQueueItem(roomKey string, ds *discDockState, itemID, attachmentID string) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if ds == nil || itemID == "" || ds.isQueueBusy(itemID) {
		return
	}
	q := owner.discussionRequest()
	ds.setQueueBusy(itemID, true)
	params := map[string]any{"discussion": roomKey, "id": itemID}
	if attachmentID != "" {
		params["attachmentId"] = attachmentID
	}
	go func() {
		var res discQueueSnapshotResp
		err := q.call("discussion.queue.remove", params, &res, 15*time.Second)
		owner.update(func() {
			ds.setQueueBusy(itemID, false)
			if err != nil {
				ds.composerErr = errtext.Text(err)
				ds.bumpComp()
				return
			}
			owner.applyDiscQueueSnapshot(roomKey, res.QueuedDrafts, res.QueuePaused, res.QueuePauseReason, res.QueuePauseError)
			if ds.lightbox.open && ds.lightbox.source == discLightboxQueue && ds.lightbox.itemID == itemID {
				if attachmentID == "" {
					ds.closeLightbox()
				} else {
					det := owner.discDetailFor(roomKey)
					imgs, _ := owner.resolveDiscLightboxImages(roomKey, det, ds)
					if len(imgs) == 0 {
						ds.closeLightbox()
					} else {
						if ds.lightbox.index >= len(imgs) {
							ds.lightbox.index = len(imgs) - 1
						}
						ds.lightbox.fullPath = ""
						ds.lightbox.fullBitmap = nil
						ds.lightbox.fullErr = ""
						ds.bumpLightbox()
						owner.ensureDiscLightboxBitmap(roomKey, ds, imgs[ds.lightbox.index])
					}
				}
			}
		})
		q.refresh()
	}()
}

func (a *app) sendNowDiscQueueItem(roomKey string, ds *discDockState, itemID string) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if ds == nil || itemID == "" || ds.isQueueBusy(itemID) {
		return
	}
	ds.dismissCompletedTodo(owner)
	ds.dismissEndedBGTasks(owner)
	q := owner.discussionRequest()
	ds.setQueueBusy(itemID, true)
	go func() {
		var res discQueueSnapshotResp
		err := q.call("discussion.queue.sendNow", map[string]any{"discussion": roomKey, "id": itemID}, &res, 25*time.Second)
		owner.update(func() {
			ds.setQueueBusy(itemID, false)
			if err != nil {
				ds.composerErr = errtext.Text(err)
				ds.bumpComp()
				return
			}
			if ds.lightbox.open && ds.lightbox.source == discLightboxQueue && ds.lightbox.itemID == itemID {
				ds.closeLightbox()
			}
			owner.applyDiscQueueSnapshot(roomKey, res.QueuedDrafts, res.QueuePaused, res.QueuePauseReason, res.QueuePauseError)
		})
		q.refresh()
	}()
}

func (a *app) resumeDiscQueue(roomKey string, ds *discDockState) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if ds == nil || ds.isQueueBusy("resume") {
		return
	}
	ds.dismissCompletedTodo(owner)
	ds.dismissEndedBGTasks(owner)
	q := owner.discussionRequest()
	ds.setQueueBusy("resume", true)
	go func() {
		var res discQueueSnapshotResp
		err := q.call("discussion.queue.resume", map[string]any{"discussion": roomKey}, &res, 15*time.Second)
		owner.update(func() {
			ds.setQueueBusy("resume", false)
			if err != nil {
				ds.composerErr = errtext.Text(err)
				ds.bumpComp()
				return
			}
			owner.applyDiscQueueSnapshot(roomKey, res.QueuedDrafts, res.QueuePaused, res.QueuePauseReason, res.QueuePauseError)
		})
		q.refresh()
	}()
}

// stopDiscActiveExec 无确认弹窗直接软停当前机器人活跃轮次（调用 discussion.stop）。
func (a *app) stopDiscActiveExec(roomKey string, d *discDetail, ds *discDockState) {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if d == nil || !d.writable() || ds == nil || ds.stopping {
		return
	}
	exec := owner.discActiveExec(d)
	if exec == nil {
		return
	}
	ds.stopping = true
	ds.composerErr = ""
	ds.bumpComp()
	owner.markDiscDirty()

	q := owner.discussionRequest()
	execID := exec.ID
	go func() {
		err := q.call("discussion.stop", map[string]any{"execution": execID}, nil, 15*time.Second)
		owner.update(func() {
			ds.stopping = false
			if err != nil {
				ds.composerErr = errtext.Text(err)
			}
			ds.bumpComp()
			owner.markDiscDirty()
		})
		q.refresh()
	}()
}

// --- 5. 228.5° 上下文表盘与构成浮卡（经本机 discussionRequest 调 session.chat.context）

func discPrimaryContextMember(d *discDetail) (*discMember, *rpc.SessionChatContextBrief) {
	if d == nil {
		return nil, nil
	}
	members := activeMembers(d)
	if direct := singleDirectBotMember(d, members); direct != nil {
		if b, ok := d.memberContext[direct.ID]; ok && b.Known {
			bc := b
			return direct, &bc
		}
		return direct, nil
	}
	// 多成员讨论室优先选择当前有活跃执行且上下文已知的成员，再回退首个已知成员。
	for i := range members {
		if d.activeExecForMember(members[i].ID, "") == nil {
			continue
		}
		if b, ok := d.memberContext[members[i].ID]; ok && b.Known {
			bc := b
			return &members[i], &bc
		}
	}
	for i := range members {
		if b, ok := d.memberContext[members[i].ID]; ok && b.Known {
			bc := b
			return &members[i], &bc
		}
	}
	return nil, nil
}

func (a *app) fetchDiscContextBreakdown(roomKey, memberID, workerID string, ds *discDockState, refresh bool) {
	if ds == nil || (roomKey == "" && memberID == "" && workerID == "") {
		return
	}
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	q := owner.discussionRequest()
	if q.client == nil {
		return
	}
	ds.ctxReqSeq++
	seq := ds.ctxReqSeq
	ds.ctxMemberID = memberID
	ds.ctxLoading = true
	ds.ctxErr = ""
	ds.bumpCtx()

	go func() {
		ctx, cancel := context.WithTimeout(owner.windowContext(), 20*time.Second)
		defer cancel()
		var res rpc.SessionChatContextResult
		err := q.invoke(ctx, "session.chat.context", rpc.SessionChatContextParams{
			Terminal:   workerID,
			Discussion: roomKey,
			Member:     memberID,
			Refresh:    refresh,
		}, &res)
		owner.updateScoped(nil, func() {
			if ds.ctxReqSeq != seq {
				return
			}
			ds.ctxLoading = false
			if err != nil {
				ds.ctxErr = errtext.Text(err)
			} else {
				cp := res
				ds.ctxData = &cp
				ds.ctxSessionID = res.SessionID
				ds.ctxErr = ""
			}
			ds.bumpCtx()
		})
	}()
}

func (a *app) readDiscContextBreakdown(roomKey string, fallback *discDetail, ds *discDockState) chatContextBreakdownState {
	a.sigs.discSig().Get()
	ds.ctxSig.Get()
	d := a.discDetailFor(roomKey)
	if d == nil {
		d = fallback
	}
	mem, brief := discPrimaryContextMember(d)
	ag := ""
	if mem != nil {
		ag = mem.Agent
	}
	if brief != nil && brief.Agent != "" {
		ag = brief.Agent
	}
	data := ds.ctxData
	if data != nil && mem != nil && ds.ctxMemberID != "" && ds.ctxMemberID != mem.ID {
		data = nil
	}
	if data != nil && brief != nil && brief.SessionID != "" && data.SessionID != "" && data.SessionID != brief.SessionID {
		data = nil
	}

	out := chatContextBreakdownState{
		Loading:    ds.ctxLoading,
		Error:      ds.ctxErr,
		AgentTitle: agentTitle(ag),
		HasData:    data != nil,
	}
	if data != nil && data.Known {
		out.Known = true
		out.Used = data.TotalTokens
		out.MaxTokens = data.MaxTokens
		if data.Percent != nil {
			out.Percent = *data.Percent
			out.HasPercent = true
		} else if out.MaxTokens > 0 {
			out.Percent = min(100, (out.Used*100+out.MaxTokens/2)/out.MaxTokens)
			out.HasPercent = true
		}
	} else if brief != nil && brief.Known {
		out.Known = true
		out.Used = brief.Used
		out.MaxTokens = brief.Window
		if brief.Percent != nil {
			out.Percent = *brief.Percent
			out.HasPercent = true
		} else if out.MaxTokens > 0 {
			out.Percent = min(100, (out.Used*100+out.MaxTokens/2)/out.MaxTokens)
			out.HasPercent = true
		}
	}
	if data != nil {
		out.Detailed = data.Detailed
		out.Categories = data.Categories
		out.Sections = data.Sections
		out.ExpandedSections = ds.ctxExpanded
		out.AutoCompactEnabled = data.AutoCompactEnabled
		out.AutoCompactThreshold = data.AutoCompactThreshold
		out.AutoCompactRemaining = data.AutoCompactRemaining
	}
	return out
}

func (a *app) discContextControl(c *ui.Context, roomKey string, fallback *discDetail, ds *discDockState) {
	type ctxChipKey struct {
		memID    string
		workerID string
		ctxKnown bool
		ctxUsed  int
		ctxWin   int
		ctxPct   int
		hasPct   bool
		open     bool
		theme    *ui.Theme
		locale   string
	}
	ui.DynamicOn(func() ctxChipKey {
		a.sigs.discSig().Get()
		open := ds.ctxOpenSig.Get()
		d := a.discDetailFor(roomKey)
		if d == nil {
			d = fallback
		}
		k := ctxChipKey{
			open:   open,
			theme:  currentTheme(c),
			locale: clockLocale(c.Locale(), c.Region().Get().HourCycle),
		}
		mem, brief := discPrimaryContextMember(d)
		if mem != nil {
			k.memID = mem.ID
			k.workerID = mem.Worker
		}
		if brief != nil && brief.Known {
			k.ctxKnown = true
			k.ctxUsed = brief.Used
			k.ctxWin = brief.Window
			if brief.Percent != nil {
				k.ctxPct = *brief.Percent
				k.hasPct = true
			} else if brief.Window > 0 {
				k.ctxPct = min(100, (brief.Used*100+brief.Window/2)/brief.Window)
				k.hasPct = true
			}
		}
		return k
	}, func(k ctxChipKey) {
		if !k.ctxKnown {
			return
		}
		m := locales.In(k.locale)
		chatContextGaugeControl(chatContextGaugeConfig{
			Key:        "disc-ctx-meter-" + roomKey,
			PopoverKey: "disc-ctx-popover-" + roomKey,
			Known:      k.ctxKnown,
			Used:       k.ctxUsed,
			Window:     k.ctxWin,
			Pct:        k.ctxPct,
			HasPct:     k.hasPct,
			Open:       k.open,
			Animated:   &ds.ctxAnimated,
			Theme:      k.theme,
			Msg:        &m,
			OnToggle: func() {
				if ds.toggleContextPop() {
					a.fetchDiscContextBreakdown(roomKey, k.memID, k.workerID, ds, false)
				}
			},
			OnDismiss: func() {
				ds.closeContextPop()
			},
			OnPressOutside: func() {
				ds.dismissContextPopOutside()
			},
			PopoverOpen: func() bool {
				return ds.ctxOpenSig.Get()
			},
			ReadBreakdown: func() chatContextBreakdownState {
				return a.readDiscContextBreakdown(roomKey, fallback, ds)
			},
			OnRefresh: func() {
				a.fetchDiscContextBreakdown(roomKey, k.memID, k.workerID, ds, true)
			},
			OnToggleSection: func(secID string) {
				if ds.ctxExpanded == nil {
					ds.ctxExpanded = map[string]bool{}
				}
				ds.ctxExpanded[secID] = !ds.ctxExpanded[secID]
				ds.bumpCtx()
			},
		})
	})
}

// --- 6. 拖拽与剪贴板多文件附件接入 + 共享多图大图预览（Lightbox）

func (a *app) attachDiscDraftPaths(roomKey string, ds *discDockState, paths []string) bool {
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	if len(paths) == 0 {
		return false
	}
	d := owner.discDetailFor(roomKey)
	if d == nil || !d.writable() || owner.disc.sel != roomKey || owner.sanitizeDiscComposerDraft(d) != nil {
		return false
	}
	m := appL()
	valid, errText := filterValidChatAttachmentPaths(paths, false, m)
	if errText != "" && ds != nil {
		ds.composerErr = errText
	}
	if len(valid) == 0 {
		if errText != "" && ds != nil {
			ds.bumpComp()
			return true
		}
		return false
	}
	added := false
	var imgPaths []string
	owner.disc.editDraft(roomKey, func(dr *discDraft) {
		for _, p := range valid {
			if slices.Contains(dr.atts, p) {
				continue
			}
			if len(dr.atts)+len(dr.recalledAtts) >= discMaxDraftAttachments {
				if ds != nil {
					ds.composerErr = m.DiscTooManyAttachments(discMaxDraftAttachments)
				}
				break
			}
			dr.atts = append(dr.atts, p)
			added = true
			if isImagePath(p) {
				imgPaths = append(imgPaths, p)
			}
		}
	})
	if added {
		owner.disc.saveDraft()
	}
	if ds != nil {
		for _, p := range imgPaths {
			owner.ensureDiscDraftThumb(roomKey, ds, p)
		}
		ds.bumpComp()
	}
	return added || errText != ""
}

func (a *app) resolveDiscLightboxImages(roomKey string, d *discDetail, ds *discDockState) (imgs []discLightboxEntry, queuePos int) {
	if ds == nil {
		return nil, 0
	}
	switch ds.lightbox.source {
	case discLightboxQueue:
		if d == nil {
			return nil, 0
		}
		entries := discMergedQueueEntries(d)
		for i, entry := range entries {
			if entry.draft == nil || entry.draft.ID != ds.lightbox.itemID {
				continue
			}
			for _, att := range entry.draft.Attachments {
				if !isDiscAttachmentImage(att.Name, att.Type) {
					continue
				}
				abs := a.resolveDiscAttachmentAbsPath(d, att.Path)
				var thumb *ui.Bitmap
				if ds.queueThumbs != nil && abs != "" {
					thumb = ds.queueThumbs[abs]
				}
				imgs = append(imgs, discLightboxEntry{
					LocalIndex:   -1,
					RecalledIdx:  -1,
					AttachmentID: att.ID,
					Path:         abs,
					Name:         cmp.Or(att.Name, filepath.Base(att.Path)),
					Thumb:        thumb,
				})
			}
			return imgs, i + 1
		}
		return nil, 0
	case discLightboxDraft:
		b := &a.disc
		dr := b.discDraft
		if b.sel != roomKey {
			dr = b.drafts[roomKey]
		}
		for ri, ra := range dr.recalledAtts {
			if !isDiscAttachmentImage(ra.Name, ra.Type) {
				continue
			}
			abs := a.resolveDiscAttachmentAbsPath(d, ra.Path)
			var thumb *ui.Bitmap
			if ds.draftThumbs != nil && abs != "" {
				thumb = ds.draftThumbs[abs]
			}
			imgs = append(imgs, discLightboxEntry{
				LocalIndex:   -1,
				RecalledIdx:  ri,
				AttachmentID: ra.AttachmentID,
				Path:         abs,
				Name:         cmp.Or(ra.Name, filepath.Base(ra.Path)),
				Thumb:        thumb,
			})
		}
		for li, p := range dr.atts {
			if !isImagePath(p) {
				continue
			}
			var thumb *ui.Bitmap
			if ds.draftThumbs != nil {
				thumb = ds.draftThumbs[p]
			}
			imgs = append(imgs, discLightboxEntry{
				LocalIndex:  li,
				RecalledIdx: -1,
				Path:        p,
				Name:        filepath.Base(p),
				Thumb:       thumb,
			})
		}
		return imgs, 0
	default:
		return nil, 0
	}
}

func (a *app) ensureDiscLightboxBitmap(roomKey string, ds *discDockState, entry discLightboxEntry) {
	if ds == nil || entry.Path == "" {
		return
	}
	if ds.lightbox.fullPath == entry.Path && (ds.lightbox.fullBitmap != nil || ds.lightbox.fullErr != "") {
		return
	}
	if ds.lightbox.loadingKey == entry.Path {
		return
	}
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	ds.lightbox.loadingKey = entry.Path
	ds.lightbox.fullErr = ""
	path := entry.Path
	go func() {
		chatThumbSem <- struct{}{}
		bm, info, err := decodeChatLightboxFile(path)
		<-chatThumbSem
		owner.updateScoped(nil, func() {
			if !ds.lightbox.open || ds.lightbox.loadingKey != path {
				return
			}
			ds.lightbox.loadingKey = ""
			ds.lightbox.fullPath = path
			if err != nil {
				ds.lightbox.fullBitmap = nil
				ds.lightbox.fullInfo = imageInfo{}
				ds.lightbox.fullErr = appL().ChatLightboxLoadError()
			} else {
				ds.lightbox.fullBitmap = bm
				ds.lightbox.fullInfo = info
				ds.lightbox.fullErr = ""
			}
			ds.bumpLightbox()
		})
	}()
}

func (a *app) openDiscDraftLightbox(roomKey string, d *discDetail, ds *discDockState, imgIdx int) {
	if ds == nil {
		return
	}
	ds.initLightbox()
	ds.lightbox.open = true
	ds.lightbox.source = discLightboxDraft
	ds.lightbox.itemID = ""
	ds.lightbox.queuePos = 0
	ds.lightbox.index = max(0, imgIdx)
	ds.lightbox.fullPath = ""
	ds.lightbox.fullBitmap = nil
	ds.lightbox.fullErr = ""
	imgs, _ := a.resolveDiscLightboxImages(roomKey, d, ds)
	if len(imgs) == 0 {
		ds.closeLightbox()
		return
	}
	if ds.lightbox.index >= len(imgs) {
		ds.lightbox.index = len(imgs) - 1
	}
	ds.lightbox.openSig.Set(true)
	ds.bumpLightbox()
	a.ensureDiscLightboxBitmap(roomKey, ds, imgs[ds.lightbox.index])
}

func (a *app) openDiscQueueLightbox(roomKey string, d *discDetail, ds *discDockState, itemID string, queuePos, imgIdx int) {
	if ds == nil || itemID == "" {
		return
	}
	ds.initLightbox()
	ds.lightbox.open = true
	ds.lightbox.source = discLightboxQueue
	ds.lightbox.itemID = itemID
	ds.lightbox.queuePos = queuePos
	ds.lightbox.index = max(0, imgIdx)
	ds.lightbox.fullPath = ""
	ds.lightbox.fullBitmap = nil
	ds.lightbox.fullErr = ""
	imgs, pos := a.resolveDiscLightboxImages(roomKey, d, ds)
	if len(imgs) == 0 {
		ds.closeLightbox()
		return
	}
	if pos > 0 {
		ds.lightbox.queuePos = pos
	}
	if ds.lightbox.index >= len(imgs) {
		ds.lightbox.index = len(imgs) - 1
	}
	ds.lightbox.openSig.Set(true)
	ds.bumpLightbox()
	a.ensureDiscLightboxBitmap(roomKey, ds, imgs[ds.lightbox.index])
}

func (a *app) stepDiscLightbox(roomKey string, ds *discDockState, delta int) {
	if ds == nil || !ds.lightbox.open {
		return
	}
	d := a.discDetailFor(roomKey)
	imgs, _ := a.resolveDiscLightboxImages(roomKey, d, ds)
	if len(imgs) <= 1 {
		return
	}
	next := (ds.lightbox.index + delta) % len(imgs)
	if next < 0 {
		next += len(imgs)
	}
	ds.lightbox.index = next
	ds.lightbox.fullPath = ""
	ds.lightbox.fullBitmap = nil
	ds.lightbox.fullErr = ""
	ds.bumpLightbox()
	a.ensureDiscLightboxBitmap(roomKey, ds, imgs[next])
}

func (a *app) removeDiscLightboxCurrentImage(roomKey string, ds *discDockState, entry discLightboxEntry) {
	if ds == nil || !ds.lightbox.open {
		return
	}
	switch ds.lightbox.source {
	case discLightboxDraft:
		a.disc.editDraft(roomKey, func(dr *discDraft) {
			if entry.RecalledIdx >= 0 && entry.RecalledIdx < len(dr.recalledAtts) {
				dr.recalledAtts = slices.Delete(slices.Clone(dr.recalledAtts), entry.RecalledIdx, entry.RecalledIdx+1)
			} else if entry.LocalIndex >= 0 && entry.LocalIndex < len(dr.atts) {
				removePasted(dr.atts[entry.LocalIndex : entry.LocalIndex+1])
				dr.atts = slices.Delete(slices.Clone(dr.atts), entry.LocalIndex, entry.LocalIndex+1)
			}
		})
		a.disc.saveDraft()
		ds.bumpComp()
		d := a.discDetailFor(roomKey)
		imgs, _ := a.resolveDiscLightboxImages(roomKey, d, ds)
		if len(imgs) == 0 {
			ds.closeLightbox()
			return
		}
		if ds.lightbox.index >= len(imgs) {
			ds.lightbox.index = len(imgs) - 1
		}
		ds.lightbox.fullPath = ""
		ds.lightbox.fullBitmap = nil
		ds.lightbox.fullErr = ""
		ds.bumpLightbox()
		a.ensureDiscLightboxBitmap(roomKey, ds, imgs[ds.lightbox.index])
	case discLightboxQueue:
		a.removeDiscQueueItem(roomKey, ds, ds.lightbox.itemID, entry.AttachmentID)
	}
}

func (a *app) discDraftAndQueueLightbox(c *ui.Context, roomKey string, ds *discDockState) {
	ds.initLightbox()
	ui.Watch(ds.lightbox.openSig.Get, func(open, prev bool) {
		if prev && !open && ds.lightbox.open {
			ds.closeLightbox()
		}
	})
	type lbWatchKey struct {
		disc  uint64
		comp  uint64
		queue uint64
	}
	ui.Watch(func() lbWatchKey {
		return lbWatchKey{
			disc:  a.sigs.discSig().Get(),
			comp:  ds.compSig.Get(),
			queue: ds.queueSig.Get(),
		}
	}, func(_, _ lbWatchKey) {
		if !ds.lightbox.open {
			return
		}
		d := a.discDetailFor(roomKey)
		imgs, _ := a.resolveDiscLightboxImages(roomKey, d, ds)
		if len(imgs) == 0 {
			ds.closeLightbox()
			return
		}
		if ds.lightbox.index >= len(imgs) {
			ds.lightbox.index = len(imgs) - 1
		}
		if ds.lightbox.index < 0 {
			ds.lightbox.index = 0
		}
		cur := imgs[ds.lightbox.index]
		if cur.Path != ds.lightbox.fullPath && cur.Path != ds.lightbox.loadingKey {
			ds.lightbox.fullPath = ""
			ds.lightbox.fullBitmap = nil
			ds.lightbox.fullErr = ""
			ds.bumpLightbox()
			a.ensureDiscLightboxBitmap(roomKey, ds, cur)
		}
	})

	chatMediaOverlayShell(chatMediaOverlayShellConfig{
		OpenSig:      ds.lightbox.openSig,
		BackdropKey:  "disc-lightbox-backdrop",
		PanelKey:     "disc-lightbox-panel",
		PanelLabelFn: func() string { return locales.In(c.Locale()).ChatLightboxTitle() },
		Shortcuts: func() {
			ui.Shortcut(0, ui.KeyLeft, func() {
				a.stepDiscLightbox(roomKey, ds, -1)
			})
			ui.Shortcut(0, ui.KeyRight, func() {
				a.stepDiscLightbox(roomKey, ds, 1)
			})
		},
		Body: func() {
			type lbKey struct {
				rev      uint64
				discRev  uint64
				compRev  uint64
				queueRev uint64
				theme    *ui.Theme
				locale   string
				winW     int
				winH     int
			}
			ui.DynamicOn(func() lbKey {
				winSz := c.Size().Get()
				return lbKey{
					rev:      ds.lightbox.revSig.Get(),
					discRev:  a.sigs.discSig().Get(),
					compRev:  ds.compSig.Get(),
					queueRev: ds.queueSig.Get(),
					theme:    currentTheme(c),
					locale:   clockLocale(c.Locale(), c.Region().Get().HourCycle),
					winW:     int(math.Round(float64(winSz.Width))),
					winH:     int(math.Round(float64(winSz.Height))),
				}
			}, func(k lbKey) {
				if !ds.lightbox.open {
					return
				}
				d := a.discDetailFor(roomKey)
				imgs, pos := a.resolveDiscLightboxImages(roomKey, d, ds)
				if len(imgs) == 0 {
					return
				}
				idx := min(max(ds.lightbox.index, 0), len(imgs)-1)
				queuePos := ds.lightbox.queuePos
				if pos > 0 {
					queuePos = pos
				}
				cur := imgs[idx]
				pal := colors(k.theme)
				msg := locales.In(k.locale)
				canWrite := d != nil && d.writable()

				var displayBM *ui.Bitmap
				var displayInfo imageInfo
				if ds.lightbox.fullPath == cur.Path && ds.lightbox.fullBitmap != nil {
					displayBM = ds.lightbox.fullBitmap
					displayInfo = ds.lightbox.fullInfo
				} else if cur.Thumb != nil {
					displayBM = cur.Thumb
				}
				doc := ds.lightbox.syncMediaDoc(cur.Path, displayBM, displayInfo)

				var zoomCtrl *chatMediaZoomControls
				if doc != nil {
					pct := 100
					if z := doc.curZoom(); z > 0 {
						pct = max(int(math.Round(float64(z*100))), 1)
					}
					zoomCtrl = &chatMediaZoomControls{
						Percent:      pct,
						ZoomOutKey:   "disc-lb-zoom-out",
						ZoomInKey:    "disc-lb-zoom-in",
						ZoomResetKey: "disc-lb-zoom-reset",
						OnZoomOut:    func() { doc.zoomStep(false); ds.bumpLightbox() },
						OnZoomIn:     func() { doc.zoomStep(true); ds.bumpLightbox() },
						OnZoomReset:  func() { doc.setZoom(0, 0, 0); ds.bumpLightbox() },
					}
				}
				var navCtrl *chatMediaOverlayNav
				if len(imgs) > 1 {
					navCtrl = &chatMediaOverlayNav{
						PrevKey:   "disc-lightbox-prev",
						NextKey:   "disc-lightbox-next",
						PrevLabel: msg.ChatLightboxPrev(),
						NextLabel: msg.ChatLightboxNext(),
						OnPrev:    func() { a.stepDiscLightbox(roomKey, ds, -1) },
						OnNext:    func() { a.stepDiscLightbox(roomKey, ds, 1) },
					}
				}

				sourceText := msg.ChatLightboxDraftSource()
				if ds.lightbox.source == discLightboxQueue {
					sourceText = msg.ChatLightboxQueueSource(max(queuePos, 1))
				}
				meta := ""
				if displayInfo.w > 0 && displayInfo.h > 0 {
					meta = imageMetaText(displayInfo)
				}

				chatMediaOverlayChrome(chatMediaOverlayChromeConfig{
					StageKey:      "disc-lightbox-stage",
					HeaderKey:     "disc-lightbox-header",
					FooterKey:     "disc-lightbox-footer",
					CloseKey:      "disc-lightbox-close",
					WinW:          k.winW,
					WinH:          k.winH,
					Theme:         k.theme,
					Msg:           &msg,
					Zoom:          zoomCtrl,
					Nav:           navCtrl,
					BindKeyAction: a.bindScopedShortcut,
					OnClose:       func() { ds.closeLightbox() },
					Canvas: func(_, _ float32) {
						switch {
						case doc != nil && displayBM != nil:
							a.mediaCanvasViewWith(doc, "disc-lb-canvas:"+cur.Path, doc.imgInfo.alpha, ds.bumpLightbox, func(pt *ui.Painter, dst ui.Rect, _ bool) {
								pt.ImageRegion(doc.img, ui.Rect{}, dst, ui.ImageOptions{})
							})
						case ds.lightbox.fullPath == cur.Path && ds.lightbox.fullErr != "":
							ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
								smallText(ds.lightbox.fullErr, style.Palette.TextMuted)
							})
						default:
							ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
								ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
									hexSpinner(fsSmall, style.Palette.Accent, msg.ChatLightboxLoading())
									smallText(msg.ChatLightboxLoading(), style.Palette.TextMuted)
								})
							})
						}
					},
					FooterDockLeft: func() {
						ui.Row().Style(
							style.MaxWidth(style.Percent(100)),
							style.MinWidth(0),
							style.Padding(4, 12),
							style.Gap(8),
							style.Radius(rPill),
							style.Align(style.Center),
							style.Background(pal.card),
							style.BorderWidth(hairline),
							style.BorderColor(pal.line),
						).Children(func() {
							smallText(sourceText, style.Palette.TextMuted, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
							if len(imgs) > 1 {
								smallText(fmt.Sprintf("%d / %d", idx+1, len(imgs)), pal.faint, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
							}
							smallText(cur.Name, style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
							if meta != "" {
								smallText(meta, pal.faint, style.FontFeatures("tnum"), style.SingleLine(true), style.NoShrink(true))
							}
						})
					},
					FooterDockCenter: func() {
						if len(imgs) <= 1 {
							return
						}
						stripSz := sz(32)
						ui.Row().Key("disc-lightbox-strip").Style(
							style.Padding(4, 6),
							style.Gap(6),
							style.Radius(rPill),
							style.Align(style.Center),
							style.Background(pal.card),
							style.BorderWidth(hairline),
							style.BorderColor(pal.line),
						).Children(func() {
							for si, item := range imgs {
								sIdx := si
								entry := item
								bm := entry.Thumb
								if bm == nil && entry.Path != "" {
									if ds.lightbox.source == discLightboxQueue {
										bm = a.ensureDiscQueueThumb(roomKey, ds, entry.Path)
									} else {
										bm = a.ensureDiscDraftThumb(roomKey, ds, entry.Path)
									}
								}
								bCol := pal.line
								bw := float32(hairline)
								if sIdx == idx {
									bCol = style.Palette.Accent
									bw = 1.5
								}
								tile := ui.Box().Key("disc-lightbox-thumb-"+strconv.Itoa(sIdx)).Style(
									style.Width(stripSz),
									style.Height(stripSz),
									style.Radius(rSmall),
									style.Background(pal.code),
									style.BorderWidth(bw),
									style.BorderColor(bCol),
									style.Overflow(style.Clip),
									style.Align(style.Center),
									style.Justify(style.Center),
									style.NoShrink(true),
								).Role(ui.RoleButton).Label(fmt.Sprintf("#%d %s", sIdx+1, entry.Name))
								tile.Children(func() {
									if bm != nil {
										ui.Image(bm).Fit(ui.Cover).Style(style.Width(stripSz), style.Height(stripSz))
									} else {
										styledIcon(iconImage, fsSmall, pal.faint)
									}
								})
								pressable(tile).OnClick(func() {
									if sIdx != ds.lightbox.index {
										ds.lightbox.index = sIdx
										ds.lightbox.fullPath = ""
										ds.lightbox.fullBitmap = nil
										ds.lightbox.fullErr = ""
										ds.bumpLightbox()
										a.ensureDiscLightboxBitmap(roomKey, ds, entry)
									}
								})
							}
						})
					},
					FooterDockRight: func() {
						ui.Row().Style(
							style.Padding(4, 6),
							style.Gap(6),
							style.Radius(rPill),
							style.Align(style.Center),
							style.Background(pal.card),
							style.BorderWidth(hairline),
							style.BorderColor(pal.line),
						).Children(func() {
							if cur.Path != "" {
								openPath := cur.Path
								pressable(compactButton(msg.ChatLightboxOpenInTab())).
									Key("disc-lightbox-open-tab").OnClick(func() {
									ds.closeLightbox()
									owner := a.activateLocalOwnerView()
									if isImagePath(openPath) || isSVG(openPath) || isVideoPath(openPath) {
										owner.openChatFileTab("", nil, openPath, 0)
										return
									}
									_ = mygo.Shell.OpenPath(openPath)
								})
							}
							rmBusy := ds.lightbox.source == discLightboxQueue && ds.isQueueBusy(ds.lightbox.itemID)
							rmBtn := ui.Row().Key("disc-lightbox-remove").Style(
								style.Height(sz(24)),
								style.Padding(0, 12),
								style.Radius(rPill),
								style.Background(chatDangerPillBg),
								style.BorderWidth(hairline),
								style.BorderColor(chatDangerPillBorder),
								style.Hover(style.Background(chatDangerPillHoverBg)),
								style.Align(style.Center),
								style.Justify(style.Center),
								style.NoShrink(true),
								hoverColorTransition,
							).Role(ui.RoleButton).Label(msg.ChatLightboxRemoveImage()).Disabled(!canWrite || rmBusy)
							rmBtn.Children(func() {
								smallText(msg.ChatLightboxRemoveImage(), style.Palette.Danger, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
							})
							pressable(rmBtn).OnClick(func() {
								if canWrite && !rmBusy {
									a.removeDiscLightboxCurrentImage(roomKey, ds, cur)
								}
							})
						})
					},
				})
			})
		},
	})
}

// --- 7. 机器人输入卡斜杠浮层（/new 及本机可用技能，ui.AttachTo 锚定输入卡）

func (a *app) ensureDiscSlashSkills(roomKey string, d *discDetail, ds *discDockState) {
	if d == nil || ds == nil || ds.skillsLoading {
		return
	}
	direct := singleDirectBotMember(d, activeMembers(d))
	if direct == nil || direct.Agent == "" {
		return
	}
	dir := direct.Path
	if dir == "" {
		if w := a.discWorkspaceObj(d); w != nil {
			dir = w.Path
		}
	}
	if ds.skillsLoaded && ds.skillsAgent == direct.Agent && ds.skillsDir == dir {
		return
	}
	ds.skillsLoading = true
	ds.skillsAgent = direct.Agent
	ds.skillsDir = dir
	ag := direct.Agent
	owner := a.windowOwner()
	if owner == nil {
		owner = a
	}
	go func() {
		list := cheatsheet.AvailableSkills(skills.Options{
			Home: homeDir,
			Dir:  dir,
		}, ag)
		owner.updateScoped(nil, func() {
			if ds.skillsAgent != ag || ds.skillsDir != dir {
				return
			}
			ds.skillsLoading = false
			ds.skillsLoaded = true
			ds.skills = list
			ds.bumpComp()
		})
	}()
}

func (a *app) discSlashItems(c *ui.Context, d *discDetail, ds *discDockState, text string) []chatSlashItem {
	if d == nil || ds == nil || !d.writable() || a.disc.answerQ != "" {
		return nil
	}
	if (ds.slashSkipText != "" && text == ds.slashSkipText) || !strings.HasPrefix(text, "/") || strings.ContainsAny(text, " \t\n\r") {
		return nil
	}
	q := strings.ToLower(strings.TrimPrefix(text, "/"))
	m := locales.In(c.Locale())
	var out []chatSlashItem
	seen := map[string]bool{}
	add := func(it chatSlashItem) {
		key := strings.ToLower(it.Name)
		if seen[key] {
			return
		}
		if q != "" && !strings.Contains(strings.ToLower(strings.TrimPrefix(it.Name, "/")), q) &&
			!strings.Contains(strings.ToLower(it.Desc), q) {
			return
		}
		seen[key] = true
		out = append(out, it)
	}
	if d.info.BotID != "" || d.info.Lark {
		add(chatSlashItem{Insert: "/new", Name: "/new", Desc: m.BotsResetThisChat(), Warn: true})
	}
	for _, sk := range ds.skills {
		name := "/" + strings.TrimPrefix(sk.Name, "/")
		add(chatSlashItem{Insert: name + " ", Name: name, Desc: sk.Description})
	}
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

func (a *app) discSlashInputRanges(c *ui.Context, d *discDetail, ds *discDockState, text string) []ui.TextRange {
	if d == nil || ds == nil || !strings.HasPrefix(text, "/") {
		return nil
	}
	endByte := strings.IndexAny(text, " \t\n\r")
	hasSep := endByte >= 0
	cmd := text
	if hasSep {
		cmd = text[:endByte]
	}
	if len(cmd) <= 1 || strings.Contains(cmd[1:], "/") {
		return nil
	}
	found, warn := false, false
	if (d.info.BotID != "" || d.info.Lark) && strings.EqualFold(cmd, "/new") {
		found, warn = true, true
	} else {
		for _, sk := range ds.skills {
			name := "/" + strings.TrimPrefix(sk.Name, "/")
			if strings.EqualFold(name, cmd) {
				found = true
				break
			}
		}
	}
	if !found && !hasSep {
		return nil
	}
	t, p := curPalette()
	fg, bg := t.Accent, p.tint
	if warn {
		fg, bg = p.honey, soft(t, p.honey)
	}
	return []ui.TextRange{{
		Start:      0,
		End:        utf8.RuneCountInString(cmd),
		Color:      fg,
		Weight:     style.Weight(fwMedium),
		Background: bg,
		Radius:     rSmall,
		PaddingX:   4,
		Font:       monoFont,
	}}
}

func (a *app) applyDiscSlashItem(roomKey string, ds *discDockState, item chatSlashItem) {
	a.disc.text = item.Insert
	setTextAreaTextAtEnd(ds.inputEl, ds.textSig, item.Insert, true)
	ds.setSlashHot(0)
	ds.slashSkipText = item.Insert
	a.disc.saveDraft()
	ds.bumpComp()
}

func (a *app) discSlashFloatingOverlay(c *ui.Context, anchor ui.Element, roomKey string, fallback *discDetail, ds *discDockState) {
	ds.initLightbox()
	hotSig := ds.slashHotSig
	type slashKey struct {
		active   bool
		focused  bool
		text     string
		skipText string
		skills   int
		theme    *ui.Theme
		locale   string
	}
	ui.DynamicOn(func() slashKey {
		a.sigs.discSig().Get()
		ds.compSig.Get()
		ctxOpen := ds.ctxOpenSig.Get()
		peekOpen := ds.termPeekOpenSig.Get()
		lbOpen := ds.lightbox.openSig.Get()
		txt := ""
		if ds.textSig != nil {
			txt = ds.textSig.Get()
		}
		d := a.discDetailFor(roomKey)
		if d == nil {
			d = fallback
		}
		focused := ds.inputFocused || (ds.inputEl != nil && ds.inputEl.Valid() && ds.inputEl.Focused())
		blocked := ctxOpen || peekOpen || lbOpen || a.disc.answerQ != ""
		return slashKey{
			active:   d != nil && d.writable() && a.disc.sel == roomKey && !blocked,
			focused:  focused,
			text:     txt,
			skipText: ds.slashSkipText,
			skills:   len(ds.skills),
			theme:    currentTheme(c),
			locale:   c.Locale(),
		}
	}, func(k slashKey) {
		if !k.active || !k.focused {
			ds.slashAnimated = false
			return
		}
		d := a.discDetailFor(roomKey)
		if d == nil {
			d = fallback
		}
		items := a.discSlashItems(c, d, ds, k.text)
		if len(items) == 0 {
			ds.slashAnimated = false
			return
		}
		if ds.slashHot >= len(items) {
			ds.setSlashHot(0)
		}
		_, p := curPalette()
		dismiss := func() {
			ds.slashSkipText = k.text
			ds.slashAnimated = false
			ds.bumpComp()
		}
		ui.AttachTo(anchor, ui.Placement{Side: ui.SideTop, Align: style.Start, Offset: 6, MatchWidth: true}, func(panel ui.Element) {
			panel.Key("disc-slash-popover").KeepFocus().Role(ui.RolePopup).Style(
				style.Padding(6),
				style.Gap(2),
				style.Cursor(style.CursorDefault),
			)
			floatingOnce(panel, &ds.slashAnimated)
			panel.OnPressOutside(dismiss)
			panel.OverlayShortcut(0, ui.KeyEscape, dismiss)
			panel.OnShortcut(0, ui.KeyEscape, dismiss)
			panel.Children(func() {
				ui.Row().Style(style.Padding(2, 8), style.Align(style.Center)).Children(func() {
					smallText(L().ChatSlashTitle(), p.faint, style.FontWeight(style.Weight(fwMedium)))
				})
				ui.ScrollView().Style(style.MaxHeight(220)).Children(func() {
					ui.Column().Style(style.Gap(2)).Children(func() {
						for i, it := range items {
							idx := i
							item := it
							row := ui.Row().Key("disc-slash-item-"+item.Name).KeepFocus().Style(
								style.Padding(6, 8),
								style.Gap(8),
								style.Radius(rRow),
								style.Align(style.Center),
								style.Background(func() style.Color {
									if hotSig.Get() == idx {
										return p.wash
									}
									return style.Transparent
								}),
								style.Hover(style.Background(p.wash)),
								hoverColorTransition,
							).Role(ui.RoleButton).Label(item.Name)
							ui.Watch(hotSig.Get, func(_, cur int) {
								if cur == idx && row.Valid() {
									row.ScrollIntoView(ui.ScrollIntoViewOptions{})
								}
							})
							row.Children(func() {
								nameCol := style.Palette.Text
								if item.Warn {
									nameCol = p.honey
								}
								smallText(item.Name, nameCol, style.Font(monoFont), style.FontWeight(style.Weight(fwMedium)), style.NoShrink(true))
								if item.Args != "" {
									smallText(item.Args, p.faint, style.Font(monoFont), style.NoShrink(true))
								}
								if item.Desc != "" {
									smallText(item.Desc, style.Palette.TextMuted, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
								}
							})
							row.OnClick(func() {
								a.applyDiscSlashItem(roomKey, ds, item)
							})
						}
					})
				})
			})
		})
	})
}

// --- 8. 零抖动独立圆角输入卡内的局部动态槽位

func (a *app) discComposerQuoteAndAnswerSlot(c *ui.Context, roomKey string, fallback *discDetail, ds *discDockState) {
	type stripKey struct {
		answerQ    string
		answerFrom string
		quoteID    string
		quoteSig   uint64
		theme      *ui.Theme
		locale     string
	}
	ui.DynamicOn(func() stripKey {
		a.sigs.discSig().Get()
		ds.compSig.Get()
		d := a.discDetailFor(roomKey)
		if d == nil {
			d = fallback
		}
		k := stripKey{
			theme:  currentTheme(c),
			locale: clockLocale(c.Locale(), c.Region().Get().HourCycle),
		}
		if d == nil || a.disc.sel != roomKey {
			return k
		}
		if q := a.sanitizeDiscComposerDraft(d); q != nil {
			k.answerQ = q.Question
			k.answerFrom = q.AuthorName
			return k
		}
		if a.disc.quote != "" {
			k.quoteID = a.disc.quote
			h := fnv.New64a()
			if qm := d.msg(a.disc.quote); qm != nil {
				qmMsg := locales.In(k.locale)
				_, _ = h.Write([]byte(discQuoteAuthor(qmMsg, d, qm)))
				_, _ = h.Write([]byte{0})
				_, _ = h.Write([]byte(discQuoteSummary(qm)))
			}
			k.quoteSig = h.Sum64()
		}
		return k
	}, func(k stripKey) {
		if k.answerQ == "" && k.quoteID == "" {
			return
		}
		t, p := colors(k.theme), colors(k.theme)
		_ = t
		m := locales.In(k.locale)
		d := a.discDetailFor(roomKey)
		if d == nil {
			d = fallback
		}
		if k.answerQ != "" {
			ui.Row().Key("disc-answer-strip").Style(
				style.Width(style.Fill),
				style.Gap(8),
				style.Padding(6, 8),
				style.Radius(rControl),
				style.Background(soft(k.theme, p.honey)),
				style.Align(style.Center),
			).Children(func() {
				styledIcon(iconReply, fsSmall, p.honey)
				smallText(m.DiscAnsweringTo(k.answerFrom), p.honey, style.FontWeight(style.Weight(fwMedium)), style.Grow(1), style.Shrink(1), style.MinWidth(0))
				pressable(iconButtonSized(iconClose, m.CommonCancel(), miniBox(), fsSmall)).Key("disc-answer-clear").KeepFocus().OnClick(func() {
					a.disc.answerQ = ""
					ds.bumpComp()
					a.markDiscDirty()
				})
			})
			return
		}
		// 无竖杠单行引用条：↩ 作者 摘要 + × 清除
		ui.Row().Key("disc-quote-strip").Style(
			style.Width(style.Fill),
			style.Padding(4, 6, 4, 8),
			style.Gap(6),
			style.Radius(rRow),
			style.Background(p.wash),
			style.Align(style.Center),
		).Children(func() {
			styledIcon(iconReply, fsSmall, p.faint)
			if d == nil {
				smallText(m.DiscQuotedEarlier(), style.Palette.TextMuted, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			} else if qm := d.msg(k.quoteID); qm == nil {
				smallText(m.DiscQuotedEarlier(), style.Palette.TextMuted, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
			} else {
				smallText(discQuoteAuthor(m, d, qm), style.Palette.Text, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.NoShrink(true))
				summary := oneLine(cmp.Or(discQuoteSummary(qm), m.DiscQuotedEarlier()))
				smallText(summary, style.Palette.TextMuted, style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Tooltip(summary)
			}
			pressable(iconButtonSized(iconClose, m.CommonCancel(), miniBox(), fsSmall)).Key("disc-quote-clear").KeepFocus().OnClick(func() {
				a.clearDiscQuote()
				ds.bumpComp()
				a.markDiscDirty()
			})
		})
	})
}

func (a *app) discComposerAttachmentsSlot(c *ui.Context, roomKey string, fallback *discDetail, ds *discDockState) {
	type attKey struct {
		rev    uint64
		sig    uint64
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() attKey {
		a.sigs.discSig().Get()
		rev := ds.compSig.Get()
		d := a.discDetailFor(roomKey)
		if d == nil {
			d = fallback
		}
		k := attKey{
			rev:    rev,
			theme:  currentTheme(c),
			locale: clockLocale(c.Locale(), c.Region().Get().HourCycle),
		}
		if d == nil || a.disc.sel != roomKey || a.sanitizeDiscComposerDraft(d) != nil {
			return k
		}
		if len(a.disc.recalledAtts) == 0 && len(a.disc.atts) == 0 {
			return k
		}
		h := fnv.New64a()
		var buf [8]byte
		for _, ra := range a.disc.recalledAtts {
			_, _ = h.Write([]byte("R:"))
			_, _ = h.Write([]byte(ra.AttachmentID))
			_, _ = h.Write([]byte{0})
			_, _ = h.Write([]byte(ra.Path))
			abs := a.resolveDiscAttachmentAbsPath(d, ra.Path)
			if ds.draftThumbs != nil && ds.draftThumbs[abs] != nil {
				_, _ = h.Write([]byte{1})
			}
		}
		for _, p := range a.disc.atts {
			_, _ = h.Write([]byte("L:"))
			_, _ = h.Write([]byte(p))
			if ds.draftThumbs != nil && ds.draftThumbs[p] != nil {
				_, _ = h.Write([]byte{1})
			}
		}
		binary.LittleEndian.PutUint64(buf[:], uint64(len(a.disc.recalledAtts)+len(a.disc.atts)))
		_, _ = h.Write(buf[:])
		k.sig = h.Sum64()
		return k
	}, func(k attKey) {
		if k.sig == 0 {
			if a.disc.sel == roomKey && len(a.disc.recalledAtts) == 0 && len(a.disc.atts) == 0 {
				ds.pruneDiscDraftThumbs(nil)
			}
			return
		}
		d := a.discDetailFor(roomKey)
		if d == nil {
			d = fallback
		}
		if d == nil || a.disc.sel != roomKey || a.sanitizeDiscComposerDraft(d) != nil {
			return
		}
		b := &a.disc
		recalledCount := len(b.recalledAtts)
		items := make([]chatDraftAttachmentItem, 0, recalledCount+len(b.atts))
		keepThumbs := make(map[string]struct{}, recalledCount+len(b.atts))
		for _, ra := range b.recalledAtts {
			abs := a.resolveDiscAttachmentAbsPath(d, ra.Path)
			isImg := isDiscAttachmentImage(ra.Name, ra.Type)
			var bm *ui.Bitmap
			if isImg && abs != "" {
				keepThumbs[abs] = struct{}{}
				bm = a.ensureDiscDraftThumb(roomKey, ds, abs)
			}
			items = append(items, chatDraftAttachmentItem{
				ID:      "rec-" + ra.AttachmentID,
				Path:    cmp.Or(abs, ra.Path),
				Name:    cmp.Or(ra.Name, filepath.Base(ra.Path)),
				IsImage: isImg,
				Thumb:   bm,
			})
		}
		for i, p := range b.atts {
			isImg := isImagePath(p)
			var bm *ui.Bitmap
			if isImg {
				keepThumbs[p] = struct{}{}
				bm = a.ensureDiscDraftThumb(roomKey, ds, p)
			}
			items = append(items, chatDraftAttachmentItem{
				ID:      fmt.Sprintf("loc-%d-%s", i, filepath.Base(p)),
				Path:    p,
				Name:    filepath.Base(p),
				IsImage: isImg,
				Thumb:   bm,
			})
		}
		ds.pruneDiscDraftThumbs(keepThumbs)
		if len(items) == 0 {
			return
		}
		m := locales.In(k.locale)
		chatDraftImagesStrip(chatDraftImagesStripConfig{
			Key:        "disc-att-tray",
			ItemPrefix: "disc-att",
			Items:      items,
			Theme:      k.theme,
			Msg:        &m,
			OnOpen: func(imgIdx int, _ chatDraftAttachmentItem) {
				det := a.discDetailFor(roomKey)
				if det == nil {
					det = fallback
				}
				a.openDiscDraftLightbox(roomKey, det, ds, imgIdx)
			},
			OnRemove: func(idx int, _ chatDraftAttachmentItem) {
				if idx < 0 {
					return
				}
				if idx < len(b.recalledAtts) {
					b.recalledAtts = slices.Delete(slices.Clone(b.recalledAtts), idx, idx+1)
				} else {
					locIdx := idx - len(b.recalledAtts)
					if locIdx >= 0 && locIdx < len(b.atts) {
						removePasted(b.atts[locIdx : locIdx+1])
						b.atts = slices.Delete(slices.Clone(b.atts), locIdx, locIdx+1)
					}
				}
				b.saveDraft()
				ds.bumpComp()
			},
		})
	})
}

func (a *app) discComposerNoticeSlot(c *ui.Context, ds *discDockState) {
	type noticeKey struct {
		errMsg string
		theme  *ui.Theme
		locale string
	}
	ui.DynamicOn(func() noticeKey {
		ds.compSig.Get()
		return noticeKey{
			errMsg: ds.composerErr,
			theme:  currentTheme(c),
			locale: c.Locale(),
		}
	}, func(k noticeKey) {
		if k.errMsg == "" {
			return
		}
		m := locales.In(k.locale)
		ui.Row().Key("disc-send-err").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			smallText(k.errMsg, style.Palette.Danger, style.Grow(1), style.Shrink(1), style.MinWidth(0))
			pressable(iconButtonSized(iconClose, m.CommonClose(), miniBox(), fsSmall)).Key("disc-send-err-close").KeepFocus().OnClick(func() {
				ds.composerErr = ""
				ds.bumpComp()
			})
		})
	})
}

func (a *app) discEnvBarHash(d *discDetail, mem *discMember, role *store.Bot) uint64 {
	h := discHashOffset64
	discHashBool(&h, d != nil)
	if d == nil {
		return h
	}
	discHashStr(&h, d.info.BotID)
	discHashStr(&h, d.info.WorkspaceID)
	discHashBool(&h, d.info.Lark)
	discHashStr(&h, d.info.LarkBotID)
	discHashStr(&h, d.info.LarkChatID)
	discHashStr(&h, d.info.LarkChatType)
	discHashBool(&h, mem != nil)
	if mem != nil {
		discHashStr(&h, mem.ID)
		discHashStr(&h, mem.Agent)
		discHashStr(&h, mem.WorkspaceID)
		discHashStr(&h, mem.WorkspaceLabel)
		discHashStr(&h, mem.Permission)
		discHashStr(&h, mem.Sandbox)
		discHashStr(&h, mem.Model)
		discHashStr(&h, mem.Effort)
		discHashStr(&h, mem.Worker)
		discHashStr(&h, mem.TaskID)
		discHashBool(&h, mem.ApplyPending)
		discHashU64(&h, uint64(mem.ConfigVersion))
		discHashU64(&h, uint64(mem.WorkerConfig))
		if aw, ok := a.disc.pendingWorker[d.key]; ok {
			discHashStr(&h, aw.Worker)
			discHashStr(&h, aw.WorkspaceID)
			discHashStr(&h, aw.WorkspaceLabel)
			discHashStr(&h, aw.Model)
			discHashStr(&h, aw.Effort)
		}
		var activeExecIDs []string
		for id, x := range d.execs {
			if x.Member == mem.ID && store.ExecActive(x.State) {
				activeExecIDs = append(activeExecIDs, id)
			}
		}
		slices.Sort(activeExecIDs)
		for _, id := range activeExecIDs {
			x := d.execs[id]
			discHashStr(&h, x.ID)
			discHashStr(&h, x.State)
			discHashStr(&h, x.WorkspaceID)
			discHashStr(&h, x.WorkspaceLabel)
			discHashStr(&h, x.Model)
			discHashStr(&h, x.Effort)
		}
		agName := agent.NormalizeName(mem.Agent)
		discHashU64(&h, uint64(a.modelCatalogRev))
		if list, ok := a.modelCatalogs[agName]; ok {
			discHashStr(&h, list.DefaultModel)
			discHashU64(&h, uint64(len(list.Models)))
			for _, mo := range list.Models {
				discHashStr(&h, mo.ID)
				discHashStr(&h, mo.Label)
				for _, ef := range mo.Efforts {
					discHashStr(&h, ef)
				}
			}
		}
	}
	discHashBool(&h, role != nil)
	if role != nil {
		discHashStr(&h, role.ID)
		discHashStr(&h, role.DefaultWorkspaceID)
		discHashStr(&h, role.Permission)
		discHashStr(&h, role.Sandbox)
	}
	if d.info.Lark {
		effPerm, effSandbox := "", ""
		if mem != nil {
			effPerm, effSandbox = mem.Permission, mem.Sandbox
		}
		if effPerm == "" && role != nil {
			effPerm = role.Permission
		}
		if effSandbox == "" && role != nil {
			effSandbox = role.Sandbox
		}
		clamped := a.resolveDiscLarkPolicy(d, d.effectiveBotID(), effPerm, effSandbox)
		discHashStr(&h, clamped.perm)
		discHashStr(&h, clamped.sandbox)
		discHashStr(&h, clamped.maxPerm)
		discHashStr(&h, clamped.minSandbox)
		discHashStr(&h, clamped.larkLabel)
	}
	discHashU64(&h, uint64(a.lark.revision))
	discHashU64(&h, uint64(len(a.lark.bots)))
	discHashU64(&h, uint64(len(a.workspaces)))
	for i := range a.workspaces {
		w := &a.workspaces[i]
		discHashStr(&h, w.ID)
		discHashStr(&h, w.ProjectID)
		discHashStr(&h, w.Name)
		discHashStr(&h, w.Shown)
		discHashStr(&h, w.Label)
		discHashStr(&h, w.Branch)
		discHashStr(&h, w.Path)
		discHashBool(&h, w.Missing)
	}
	discHashU64(&h, uint64(len(a.projects)))
	for i := range a.projects {
		pr := &a.projects[i]
		discHashStr(&h, pr.ID)
		discHashStr(&h, pr.Name)
		discHashStr(&h, pr.Path)
	}
	return h
}
