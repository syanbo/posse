package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"posse/internal/client"
	"posse/internal/history"
	"posse/internal/rpc"
)

type chatPhase uint8

const (
	chatPhaseLoading chatPhase = iota
	chatPhaseReady
	chatPhaseUnavailable
	chatPhaseFailed
)

const (
	chatPageInitialUnits  = 80
	chatPageInitialMaxRaw = 800
	chatPageOlderUnits    = 60
	chatPageOlderMaxRaw   = 600
	chatPageFallbackLimit = 60
)

var (
	// chatMissGrace 在屏幕上已有消息时容忍瞬时会话/文件读取丢失，避免界面闪白清空。
	chatMissGrace              = 10 * time.Second
	chatTickSilence            = 30 * time.Second
	chatUntickSilence          = 90 * time.Second
	chatUnavailableIdleWait    = 15 * time.Second
	chatUnavailableWorkingWait = 2 * time.Second
	chatRetryBase              = time.Second
	chatRetryMax               = 5 * time.Second
	chatFastBase               = 250 * time.Millisecond
	chatSettleWindow           = 2 * time.Second
	chatOlderFailBackoff       = 3 * time.Second
	chatLiveMinInterval        = 250 * time.Millisecond
)

// chatStoreState 是单终端对话状态的不可变快照：UI 线程只读，绝不原地修改其中的切片或映射。
type chatStoreState struct {
	Phase           chatPhase
	UnavailableCode string
	ErrorMsg        string
	LegacyFallback  bool

	Agent          string
	SessionID      string
	TranscriptPath string

	Messages        []history.ChatMessage
	BeforeOffset    int64
	EndOffset       int64
	HasMore         bool
	LoadingOlder    bool
	OlderErr        string
	Generation      int
	PrependSeq      uint64
	PrependAnchorID string
	PrependManual   bool
	AppendCount     int
	IncomingMsgs    int // 仅统计真正新追加的外部/助手消息条数（扣减本端乐观对账与原地流式更新）

	Sending     []chatSendingItem
	SentAs      map[string]string
	Todos       []history.TodoItem
	Tasks       rpc.SessionChatTasksState
	Permissions []rpc.SessionChatPerm
	Queue       rpc.SessionChatQueueState
	Meta        *rpc.SessionChatMeta
}

func cloneChatTasksState(t rpc.SessionChatTasksState) rpc.SessionChatTasksState {
	out := t
	if len(t.Items) > 0 {
		out.Items = make([]rpc.SessionChatTask, len(t.Items))
		for i, it := range t.Items {
			cp := it
			if it.ExitCode != nil {
				code := *it.ExitCode
				cp.ExitCode = &code
			}
			out.Items[i] = cp
		}
	}
	return out
}

func cloneChatQueueState(q rpc.SessionChatQueueState) rpc.SessionChatQueueState {
	out := q
	if len(q.Items) > 0 {
		out.Items = make([]rpc.SessionChatQueueItem, len(q.Items))
		for i, it := range q.Items {
			cp := it
			if len(it.Cites) > 0 {
				cp.Cites = slices.Clone(it.Cites)
			}
			if len(it.Attachments) > 0 {
				cp.Attachments = slices.Clone(it.Attachments)
			}
			out.Items[i] = cp
		}
	}
	return out
}

// ApplyQueue 立即把写 RPC 返回的最新队列快照写入本地状态，消除等待流帧的视觉延迟。
func (s *chatStore) ApplyQueue(q rpc.SessionChatQueueState) {
	if s == nil {
		return
	}
	cp := cloneChatQueueState(q)
	s.set(func(st *chatStoreState) {
		st.Queue = cp
	})
}

// chatLiveState 存放高频变化的实时状态行与流式回复草稿，经独立 chatLiveSig 驱动局部重绘。
type chatLiveState struct {
	StatusLine string
	Draft      string
}

type chatFollowResult uint8

const (
	chatFollowClosed chatFollowResult = iota
	chatFollowCatchUp
	chatFollowReplace
	chatFollowFallback
)

// chatStore 管理单个终端的统一增量会话状态机（分页、流订阅、断线/交接追平、乐观发送与宽限期）。
type chatStore struct {
	termID   string
	clientFn func() *client.Client
	// OnChange 在消息/状态/权限/Todo 变更后触发（可来自后台协程，外层经 a.updateScoped 回主线程）。
	OnChange func()
	// OnLiveChange 在实时草稿或状态行变更后触发（≤4Hz 节流带尾帧补推，仅推进 chatLiveSig）。
	OnLiveChange func()

	mu             sync.Mutex
	state          chatStoreState
	live           chatLiveState
	draftBase      string
	index          map[string]int
	mustReplace    bool
	sessionID      string
	generation     int
	nudges         int
	working        bool
	closed         bool
	missSince      time.Time
	olderRetryAt   time.Time
	lastLiveEmit   time.Time
	liveFlushTimer *time.Timer

	closeCtx     context.Context
	closeCancel  context.CancelFunc
	cancel       context.CancelFunc
	followCancel context.CancelFunc
	runDone      chan struct{}
	nudgeCh      chan struct{}
	lingerTimers map[string]*time.Timer
}

func newChatStore(termID string, clientFn func() *client.Client) *chatStore {
	closeCtx, closeCancel := context.WithCancel(context.Background())
	return &chatStore{
		termID:      termID,
		clientFn:    clientFn,
		state:       chatStoreState{Phase: chatPhaseLoading},
		index:       map[string]int{},
		mustReplace: true,
		closeCtx:    closeCtx,
		closeCancel: closeCancel,
		nudgeCh:     make(chan struct{}, 1),
	}
}

func (s *chatStore) State() chatStoreState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

func (s *chatStore) Live() chatLiveState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live
}

func (s *chatStore) set(patch func(*chatStoreState)) {
	s.mu.Lock()
	patch(&s.state)
	s.state.Generation = s.generation
	fn := s.OnChange
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (s *chatStore) emitLiveChange() {
	s.mu.Lock()
	fn := s.OnLiveChange
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// Start 启动后台同步协程；已运行、已关闭或已降级时为空操作。
func (s *chatStore) Start() {
	s.mu.Lock()
	if s.closed || s.cancel != nil || s.state.LegacyFallback {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(s.closeCtx)
	s.cancel = cancel
	prevDone := s.runDone
	done := make(chan struct{})
	s.runDone = done
	if s.nudgeCh == nil {
		s.nudgeCh = make(chan struct{}, 1)
	}
	s.mu.Unlock()
	go s.run(ctx, prevDone, done)
}

// Stop 停止后台流订阅（保留内存中的消息快照与偏移，供切回标签时秒开并用 since 追平），
// 同时清理实时草稿/尾帧定时器以免重入或跨会话残留。
func (s *chatStore) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	followCancel := s.followCancel
	s.followCancel = nil
	clearedLive := s.clearLiveLocked()
	liveFn := s.OnLiveChange
	s.mu.Unlock()
	if followCancel != nil {
		followCancel()
	}
	if cancel != nil {
		cancel()
	}
	if clearedLive && liveFn != nil {
		liveFn()
	}
}

// Close 彻底停止后台循环、取消全部在途操作并清理兜底定时器。
func (s *chatStore) Close() {
	s.mu.Lock()
	s.closed = true
	closeCancel := s.closeCancel
	cancel := s.cancel
	s.cancel = nil
	followCancel := s.followCancel
	s.followCancel = nil
	s.stopAllLingerTimersLocked()
	clearedLive := s.clearLiveLocked()
	liveFn := s.OnLiveChange
	s.mu.Unlock()
	if followCancel != nil {
		followCancel()
	}
	if cancel != nil {
		cancel()
	}
	if closeCancel != nil {
		closeCancel()
	}
	if clearedLive && liveFn != nil {
		liveFn()
	}
}

// Nudge 在终端元数据或状态变化时立刻唤醒等待中的拉取循环。
func (s *chatStore) Nudge() {
	s.mu.Lock()
	s.nudges++
	ch := s.nudgeCh
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// SetWorking 同步终端是否在工作中，用于 unavailable 状态下缩短重试等待。
func (s *chatStore) SetWorking(working bool) {
	s.mu.Lock()
	if s.working == working {
		s.mu.Unlock()
		return
	}
	s.working = working
	var ch chan struct{}
	if working {
		s.nudges++
		ch = s.nudgeCh
	}
	s.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// SyncSession 检测到终端切换到新的非空会话 ID 时，立刻中断当前流并整页重载。
func (s *chatStore) SyncSession(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	if s.sessionID == "" || s.sessionID == sessionID {
		s.mu.Unlock()
		return
	}
	s.mustReplace = true
	s.nudges++
	followCancel := s.followCancel
	s.followCancel = nil
	ch := s.nudgeCh
	s.mu.Unlock()
	if followCancel != nil {
		followCancel()
	}
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// LoadOlder 自动向上预加载一页更早的历史消息，自带 Generation 校验与 3s 失败退避。
func (s *chatStore) LoadOlder() {
	s.loadOlder(false)
}

// LoadOlderManual 响应用户显式点击加载/重试，清除退避计时立即拉取并在完成后柔滑揭示新前插内容。
func (s *chatStore) LoadOlderManual() {
	s.loadOlder(true)
}

func (s *chatStore) loadOlder(manual bool) {
	s.mu.Lock()
	if s.closed || !s.state.HasMore || s.state.LoadingOlder || s.state.LegacyFallback || s.state.BeforeOffset <= 0 {
		s.mu.Unlock()
		return
	}
	if !manual && !s.olderRetryAt.IsZero() && time.Now().Before(s.olderRetryAt) {
		s.mu.Unlock()
		return
	}
	if manual {
		s.olderRetryAt = time.Time{}
	}
	before := s.state.BeforeOffset
	gen := s.generation
	clientFn := s.clientFn
	baseCtx := s.closeCtx
	s.mu.Unlock()

	if clientFn == nil {
		return
	}
	c := clientFn()
	if c == nil {
		return
	}
	s.set(func(st *chatStoreState) {
		st.LoadingOlder = true
		st.OlderErr = ""
	})

	go func() {
		ctx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		page, err := c.SessionChatPage(ctx, rpc.SessionChatPageParams{
			Terminal:  s.termID,
			Before:    before,
			Limit:     chatPageFallbackLimit,
			Units:     chatPageOlderUnits,
			MaxRaw:    chatPageOlderMaxRaw,
			AlignTurn: true,
		})
		if err != nil || page.Unavailable != nil {
			errMsg := ""
			if err != nil {
				errMsg = err.Error()
			} else if page.Unavailable != nil {
				errMsg = page.Unavailable.Message
			}
			s.mu.Lock()
			s.olderRetryAt = time.Now().Add(chatOlderFailBackoff)
			closed := s.closed
			s.mu.Unlock()
			if !closed {
				s.set(func(st *chatStoreState) {
					st.LoadingOlder = false
					st.OlderErr = errMsg
				})
			}
			return
		}
		s.set(func(st *chatStoreState) {
			st.LoadingOlder = false
			if s.closed || gen != s.generation {
				return
			}
			s.olderRetryAt = time.Time{}
			st.OlderErr = ""
			anchorID := ""
			if len(st.Messages) > 0 {
				anchorID = st.Messages[0].ID
			}
			fresh := make([]history.ChatMessage, 0, len(page.Messages)+len(st.Messages))
			for _, m := range page.Messages {
				if _, exists := s.index[m.ID]; !exists {
					fresh = append(fresh, m)
				}
			}
			if len(fresh) > 0 {
				st.PrependAnchorID = anchorID
				st.PrependManual = manual
				st.PrependSeq++
			}
			merged := append(fresh, st.Messages...)
			st.Messages = s.rebuildIndexLocked(merged)
			st.BeforeOffset = page.BeforeOffset
			st.HasMore = page.HasMore
		})
	}()
}

func (s *chatStore) run(ctx context.Context, prevDone <-chan struct{}, done chan struct{}) {
	defer close(done)
	if prevDone != nil {
		select {
		case <-prevDone:
		case <-ctx.Done():
			return
		}
	}
	failStreak := 0
	fastStreak := 0
	for ctx.Err() == nil {
		seenNudges := s.nudgeCount()
		loaded, fallback := s.loadLatest(ctx)
		if ctx.Err() != nil || fallback {
			return
		}
		st := s.State()
		if st.Phase == chatPhaseUnavailable {
			failStreak, fastStreak = 0, 0
			s.waitForNudge(ctx, seenNudges)
			continue
		}
		if st.Phase != chatPhaseReady {
			failStreak++
			fastStreak = 0
			wait := chatBackoff(chatRetryBase, chatRetryMax, failStreak-1)
			if s.sleepOrNudgeSince(ctx, seenNudges, wait) && failStreak > 1 {
				chatSleepCtx(ctx, chatFastBase)
			}
			continue
		}
		s.mu.Lock()
		replace := s.mustReplace
		s.mu.Unlock()
		if !loaded && replace {
			wait := chatBackoff(chatRetryBase, chatRetryMax, failStreak)
			failStreak++
			fastStreak = 0
			if s.sleepOrNudgeSince(ctx, seenNudges, wait) && failStreak > 1 {
				chatSleepCtx(ctx, chatFastBase)
			}
			continue
		}
		if loaded {
			failStreak = 0
		}
		followNudges := s.nudgeCount()
		followStart := time.Now()
		res := s.follow(ctx)
		if ctx.Err() != nil || res == chatFollowFallback {
			return
		}
		settled := time.Since(followStart) >= chatSettleWindow
		if settled {
			fastStreak, failStreak = 0, 0
		}
		immediate := false
		switch res {
		case chatFollowReplace:
			s.mu.Lock()
			s.mustReplace = true
			s.mu.Unlock()
			immediate = true
		case chatFollowCatchUp:
			immediate = true
		default:
			s.mu.Lock()
			immediate = s.mustReplace
			s.mu.Unlock()
		}
		if immediate {
			if !loaded {
				wait := chatBackoff(chatRetryBase, chatRetryMax, failStreak)
				failStreak++
				fastStreak = 0
				if s.sleepOrNudgeSince(ctx, followNudges, wait) && failStreak > 1 {
					chatSleepCtx(ctx, chatFastBase)
				}
				continue
			}
			if fastStreak > 0 {
				wait := chatBackoff(chatFastBase, chatRetryMax, fastStreak-1)
				if s.sleepOrNudgeSince(ctx, followNudges, wait) && fastStreak > 1 {
					chatSleepCtx(ctx, chatFastBase)
				}
			}
			fastStreak++
			continue
		}
		fastStreak = 0
		wait := chatRetryBase
		if !loaded {
			wait = chatBackoff(chatRetryBase, chatRetryMax, failStreak)
			failStreak++
		}
		if s.sleepOrNudgeSince(ctx, followNudges, wait) && !settled {
			chatSleepCtx(ctx, chatFastBase)
		}
	}
}

func isUnsupportedChatRPC(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code == rpc.CodeUnknown
	}
	return strings.Contains(err.Error(), "unknown method") || strings.Contains(err.Error(), "not available through the desktop connection")
}

func isInstanceChangedRPC(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code == rpc.CodeConflict && strings.Contains(strings.ToLower(re.Message), "daemon instance changed")
	}
	return false
}

// chatKeepsThroughMiss 对所有 unavailable 状态统一施加 10s 宽限期防瞬断闪白；
// 超时后放行进入 chatPhaseUnavailable（其中 read_failed 仍保留已加载消息，且后台退入静默等待不空转建流）。
func chatKeepsThroughMiss(since *time.Time, now time.Time) bool {
	if since.IsZero() {
		*since = now
	}
	return now.Sub(*since) < chatMissGrace
}

func (s *chatStore) loadLatest(ctx context.Context) (loaded bool, fallback bool) {
	c := s.currentClient()
	if c == nil {
		return false, false
	}
	s.mu.Lock()
	params := rpc.SessionChatPageParams{
		Terminal:  s.termID,
		Limit:     chatPageFallbackLimit,
		Units:     chatPageInitialUnits,
		MaxRaw:    chatPageInitialMaxRaw,
		AlignTurn: true,
	}
	if !s.mustReplace && len(s.state.Messages) > 0 && s.state.EndOffset > 0 {
		params.Since = s.state.EndOffset
	}
	s.mu.Unlock()

	reqCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	page, err := c.SessionChatPage(reqCtx, params)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return false, false
		}
		if isUnsupportedChatRPC(err) {
			s.set(func(st *chatStoreState) { st.LegacyFallback = true })
			return false, true
		}
		// Daemon 热交接引发 instanceID 变更：保留屏幕现有内容，不进 missGrace 倒计时，等重绑身份后用 since 追平。
		if isInstanceChangedRPC(err) {
			return false, false
		}
		s.mu.Lock()
		s.missSince = time.Time{}
		s.mu.Unlock()
		s.set(func(st *chatStoreState) {
			if len(st.Messages) == 0 {
				st.Phase = chatPhaseFailed
				st.ErrorMsg = err.Error()
			}
		})
		return false, false
	}
	if ctx.Err() != nil {
		return false, false
	}

	if page.Unavailable != nil {
		code := page.Unavailable.Code
		s.mu.Lock()
		keep := len(s.state.Messages) > 0 && chatKeepsThroughMiss(&s.missSince, time.Now())
		s.mu.Unlock()
		if keep {
			return false, false
		}
		clearedLive := false
		s.set(func(st *chatStoreState) {
			st.Phase = chatPhaseUnavailable
			st.UnavailableCode = code
			st.ErrorMsg = page.Unavailable.Message
			clearedLive = s.clearLiveLocked()
			if code == rpc.ChatUnavailableReadFailed {
				return
			}
			s.mustReplace = true
			s.sessionID = ""
			s.generation++
			st.SessionID = ""
			st.TranscriptPath = ""
			st.Messages = s.rebuildIndexLocked(nil)
			st.BeforeOffset = 0
			st.EndOffset = 0
			st.HasMore = false
			st.OlderErr = ""
			st.Todos = nil
			st.Tasks = rpc.SessionChatTasksState{}
			st.Permissions = nil
			st.Queue = rpc.SessionChatQueueState{}
			s.clearSendingLocked(st)
		})
		if clearedLive {
			s.emitLiveChange()
		}
		return false, false
	}

	clearedLive := false
	s.set(func(st *chatStoreState) {
		s.missSince = time.Time{}
		sessionChanged := page.SessionID != "" && s.sessionID != "" && page.SessionID != s.sessionID
		shrank := st.EndOffset > 0 && page.EndOffset < st.EndOffset
		replaced := s.mustReplace || page.Replaced || len(st.Messages) == 0 || sessionChanged || shrank
		if page.SessionID != "" {
			s.sessionID = page.SessionID
		}
		st.Agent = page.Agent
		st.SessionID = s.sessionID
		if page.TranscriptPath != "" {
			st.TranscriptPath = page.TranscriptPath
		}
		if replaced {
			if sessionChanged {
				st.Todos = nil
				st.Tasks = rpc.SessionChatTasksState{}
				st.Permissions = nil
				st.Queue = rpc.SessionChatQueueState{}
				s.clearSendingLocked(st)
				clearedLive = s.clearLiveLocked()
			}
			st.Messages = s.rebuildIndexLocked(slices.Clone(page.Messages))
			s.reconcilePageLocked(st)
			st.BeforeOffset = page.BeforeOffset
			st.EndOffset = page.EndOffset
			st.HasMore = page.HasMore
			st.OlderErr = ""
			s.generation++
			s.mustReplace = false
		} else {
			beforeLen := len(st.Messages)
			arrivals := s.collectNewUserArrivalsLocked(page.Messages)
			var added int
			st.Messages, added = s.upsertLocked(st.Messages, page.Messages)
			matched := s.reconcileArrivalsLocked(st, arrivals)
			if len(st.Messages) != beforeLen {
				st.AppendCount++
			}
			if net := added - matched; net > 0 {
				st.IncomingMsgs += net
			}
			if page.EndOffset > st.EndOffset {
				st.EndOffset = page.EndOffset
			}
		}
		if todos, ok := history.ExtractTodosFromMessages(page.Messages); ok {
			st.Todos = todos
		}
		st.Phase = chatPhaseReady
		st.UnavailableCode = ""
		st.ErrorMsg = ""
	})
	if clearedLive {
		s.emitLiveChange()
	}
	return true, false
}

func (s *chatStore) follow(ctx context.Context) chatFollowResult {
	c := s.currentClient()
	if c == nil {
		return chatFollowClosed
	}
	followCtx, followCancel := context.WithCancel(ctx)
	s.mu.Lock()
	if s.mustReplace {
		s.mu.Unlock()
		followCancel()
		return chatFollowReplace
	}
	s.followCancel = followCancel
	from := s.state.EndOffset
	sid := s.sessionID
	s.mu.Unlock()
	defer func() {
		followCancel()
		s.mu.Lock()
		s.followCancel = nil
		s.mu.Unlock()
	}()

	dialCtx, dialCancel := context.WithTimeout(followCtx, 10*time.Second)
	stream, err := c.OpenSessionChat(dialCtx, rpc.SessionChatSubscribeParams{
		Terminal:  s.termID,
		From:      from,
		SessionID: sid,
		Limit:     chatPageFallbackLimit,
		Units:     chatPageInitialUnits,
		MaxRaw:    chatPageInitialMaxRaw,
		AlignTurn: true,
	})
	dialCancel()
	if err != nil {
		if isUnsupportedChatRPC(err) {
			s.set(func(st *chatStoreState) { st.LegacyFallback = true })
			return chatFollowFallback
		}
		return chatFollowClosed
	}
	defer stream.Close()

	ticked := false
	for {
		limit := chatUntickSilence
		if ticked {
			limit = chatTickSilence
		}
		frame, err := stream.Next(followCtx, limit)
		if err != nil {
			return chatFollowClosed
		}
		if ctx.Err() != nil {
			return chatFollowClosed
		}
		switch frame.Type {
		case rpc.ChatFrameTick:
			ticked = true
			s.mu.Lock()
			s.missSince = time.Time{}
			curEnd := s.state.EndOffset
			s.mu.Unlock()
			if frame.EndOffset > 0 && curEnd > 0 && frame.EndOffset < curEnd {
				return chatFollowReplace
			}
			if frame.EndOffset > curEnd {
				return chatFollowCatchUp
			}
		case rpc.ChatFrameSnapshot, rpc.ChatFrameReplace:
			clearedLive := false
			s.set(func(st *chatStoreState) {
				s.missSince = time.Time{}
				sessionChanged := frame.SessionID != "" && s.sessionID != "" && frame.SessionID != s.sessionID
				if frame.SessionID != "" {
					s.sessionID = frame.SessionID
					st.SessionID = frame.SessionID
				}
				if frame.TranscriptPath != "" {
					st.TranscriptPath = frame.TranscriptPath
				}
				if sessionChanged {
					st.Todos = nil
					st.Tasks = rpc.SessionChatTasksState{}
					st.Permissions = nil
					st.Queue = rpc.SessionChatQueueState{}
					s.clearSendingLocked(st)
					clearedLive = s.clearLiveLocked()
				}
				st.Messages = s.rebuildIndexLocked(slices.Clone(frame.Messages))
				s.reconcilePageLocked(st)
				st.BeforeOffset = frame.BeforeOffset
				st.EndOffset = frame.EndOffset
				st.HasMore = frame.HasMore
				st.OlderErr = ""
				st.Phase = chatPhaseReady
				st.UnavailableCode = ""
				st.ErrorMsg = ""
				s.generation++
			})
			if clearedLive {
				s.emitLiveChange()
			}
		case rpc.ChatFrameItems:
			s.set(func(st *chatStoreState) {
				s.missSince = time.Time{}
				if frame.EndOffset > 0 {
					st.EndOffset = frame.EndOffset
				}
				if len(frame.Messages) > 0 {
					arrivals := s.collectNewUserArrivalsLocked(frame.Messages)
					var added int
					st.Messages, added = s.upsertLocked(st.Messages, frame.Messages)
					matched := s.reconcileArrivalsLocked(st, arrivals)
					st.AppendCount++
					if net := added - matched; net > 0 {
						st.IncomingMsgs += net
					}
				}
			})
		case rpc.ChatFrameLive:
			s.applyLiveFrame(frame)
		case rpc.ChatFrameTodos:
			s.set(func(st *chatStoreState) {
				s.missSince = time.Time{}
				st.Todos = slices.Clone(frame.Todos)
			})
		case rpc.ChatFrameTasks:
			var tasks rpc.SessionChatTasksState
			if frame.Tasks != nil {
				tasks = cloneChatTasksState(*frame.Tasks)
			}
			s.set(func(st *chatStoreState) {
				s.missSince = time.Time{}
				st.Tasks = tasks
			})
		case rpc.ChatFramePermissions:
			s.set(func(st *chatStoreState) {
				s.missSince = time.Time{}
				st.Permissions = slices.Clone(frame.Permissions)
			})
		case rpc.ChatFrameQueue:
			var q rpc.SessionChatQueueState
			if frame.Queue != nil {
				q = cloneChatQueueState(*frame.Queue)
			}
			s.set(func(st *chatStoreState) {
				s.missSince = time.Time{}
				st.Queue = q
			})
		case rpc.ChatFrameMeta:
			if frame.Meta != nil {
				m := *frame.Meta
				s.set(func(st *chatStoreState) {
					s.missSince = time.Time{}
					st.Meta = &m
					if m.Agent != "" {
						st.Agent = m.Agent
					}
					if m.SessionID != "" && st.SessionID == "" {
						st.SessionID = m.SessionID
						s.sessionID = m.SessionID
					}
				})
			}
		case rpc.ChatFrameSessionChanged:
			return chatFollowReplace
		case rpc.ChatFrameUnavailable:
			return chatFollowReplace
		}
	}
}

func (s *chatStore) applyLiveFrame(frame rpc.SessionChatFrame) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.missSince = time.Time{}
	prevDraft := s.live.Draft
	prevStatus := s.live.StatusLine
	nextDraft := prevDraft
	switch frame.DraftMode {
	case "clear":
		s.draftBase = ""
		nextDraft = ""
	case "replace":
		s.draftBase = frame.Draft
		nextDraft = frame.Draft
	case "append":
		s.draftBase += frame.Draft
		nextDraft = s.draftBase
	}
	if frame.StatusLine == prevStatus && nextDraft == prevDraft {
		s.mu.Unlock()
		return
	}
	s.live.StatusLine = frame.StatusLine
	s.live.Draft = nextDraft
	now := time.Now()
	// 仅在由非空刚清空为零值或满节流间隔时立即推送；否则挂单槽尾帧定时器，保证 ≤4Hz 节流且不丢末段草稿（PM-008）。
	cleared := (prevDraft != "" && nextDraft == "") || (prevStatus != "" && frame.StatusLine == "")
	var fn func()
	if cleared || s.lastLiveEmit.IsZero() || now.Sub(s.lastLiveEmit) >= chatLiveMinInterval {
		if s.liveFlushTimer != nil {
			s.liveFlushTimer.Stop()
			s.liveFlushTimer = nil
		}
		s.lastLiveEmit = now
		fn = s.OnLiveChange
	} else if s.liveFlushTimer == nil {
		wait := chatLiveMinInterval - now.Sub(s.lastLiveEmit)
		if wait < time.Millisecond {
			wait = time.Millisecond
		}
		s.liveFlushTimer = time.AfterFunc(wait, s.flushLive)
	}
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (s *chatStore) flushLive() {
	s.mu.Lock()
	s.liveFlushTimer = nil
	if s.closed || s.cancel == nil {
		s.mu.Unlock()
		return
	}
	s.lastLiveEmit = time.Now()
	fn := s.OnLiveChange
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

func (s *chatStore) clearLiveLocked() bool {
	if s.liveFlushTimer != nil {
		s.liveFlushTimer.Stop()
		s.liveFlushTimer = nil
	}
	had := s.live.Draft != "" || s.live.StatusLine != ""
	s.draftBase = ""
	s.live = chatLiveState{}
	return had
}

func (s *chatStore) currentClient() *client.Client {
	if s.clientFn == nil {
		return nil
	}
	return s.clientFn()
}

func (s *chatStore) rebuildIndexLocked(msgs []history.ChatMessage) []history.ChatMessage {
	s.index = make(map[string]int, len(msgs))
	for i, m := range msgs {
		s.index[m.ID] = i
	}
	return msgs
}

// upsertLocked 按消息 ID 原地替换或追加，绝不修改之前发布的旧快照底层数组元素；同时返回新增 ID 数。
func (s *chatStore) upsertLocked(current, fresh []history.ChatMessage) ([]history.ChatMessage, int) {
	if len(fresh) == 0 {
		return current, 0
	}
	out := make([]history.ChatMessage, len(current), len(current)+len(fresh))
	copy(out, current)
	added := 0
	for _, m := range fresh {
		if idx, ok := s.index[m.ID]; ok && idx >= 0 && idx < len(out) {
			out[idx] = m
		} else {
			s.index[m.ID] = len(out)
			out = append(out, m)
			added++
		}
	}
	return out, added
}

func (s *chatStore) nudgeCount() int {
	s.mu.Lock()
	n := s.nudges
	s.mu.Unlock()
	return n
}

func (s *chatStore) sleepOrNudgeSince(ctx context.Context, seen int, d time.Duration) bool {
	s.mu.Lock()
	ch := s.nudgeCh
	if s.nudges != seen {
		s.mu.Unlock()
		return true
	}
	s.mu.Unlock()
	t := time.NewTimer(d)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return false
		case <-ch:
			if s.nudgeCount() != seen {
				return true
			}
		}
	}
}

func (s *chatStore) waitForNudge(ctx context.Context, seen int) {
	s.mu.Lock()
	if s.nudges != seen {
		s.mu.Unlock()
		chatSleepCtx(ctx, 200*time.Millisecond)
		return
	}
	ch := s.nudgeCh
	wait := chatUnavailableIdleWait
	if s.working && (s.state.UnavailableCode == rpc.ChatUnavailableNoAgentSession || s.state.UnavailableCode == rpc.ChatUnavailableTranscriptNotFound) {
		wait = chatUnavailableWorkingWait
	}
	s.mu.Unlock()
	t := time.NewTimer(wait)
	defer t.Stop()
	for s.nudgeCount() == seen && ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			return
		case <-ch:
		}
	}
	if s.nudgeCount() != seen {
		chatSleepCtx(ctx, 200*time.Millisecond)
	}
}

func chatSleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func chatBackoff(base, maxD time.Duration, attempt int) time.Duration {
	if attempt <= 0 || base >= maxD {
		return min(base, maxD)
	}
	d := base
	for i := 0; i < attempt && d < maxD; i++ {
		d *= 2
	}
	return min(d, maxD)
}
