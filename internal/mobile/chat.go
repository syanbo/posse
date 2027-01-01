package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"posse/internal/agent"
	"posse/internal/chatfeed"
	"posse/internal/errtext"
	"posse/internal/history"
	"posse/internal/host"
)

const (
	chatPoll    = 500 * time.Millisecond
	chatPollMax = 5 * time.Second
	statusEvery = 500 * time.Millisecond
)

type chatSub struct {
	Agent          string `json:"agent"`
	SessionID      string `json:"sessionId"`
	TranscriptPath string `json:"transcriptPath"`
	Terminal       string `json:"terminal"`
	Limit          int    `json:"limit"`
	Units          int    `json:"units"`
	MaxRaw         int    `json:"maxRaw"`
	AlignTurn      bool   `json:"alignTurn"`
	BeforeOffset   int64  `json:"beforeOffset"`
	SubscriptionID string `json:"subscriptionId"`
	Capabilities   struct {
		TranscriptPending int `json:"transcriptPending"`
	} `json:"capabilities"`
}

func (a chatSub) pageBudget() history.ChatPageBudget {
	if a.Units <= 0 {
		return history.ChatPageBudget{}
	}
	units := min(a.Units, 240)
	maxRaw := a.MaxRaw
	if maxRaw <= 0 {
		maxRaw = max(units*10, 400)
	}
	if maxRaw > 1600 {
		maxRaw = 1600
	}
	return history.ChatPageBudget{
		Units:     units,
		StepCap:   history.DefaultChatStepCap,
		MaxRaw:    maxRaw,
		AlignTurn: a.AlignTurn,
	}
}

func (c *conn) resolveVerifiedTranscriptPath(ctx context.Context, a *chatSub) (bool, bool) {
	if !c.hasCapability(capChatExtras) {
		return false, true
	}
	resolver, ok := c.srv.host.(SessionChatTranscriptResolver)
	if !ok {
		return true, true
	}
	a.Agent = agent.NormalizeName(a.Agent)
	a.SessionID = strings.TrimSpace(a.SessionID)
	resolved, valid := resolver.ResolveChatTranscriptPath(ctx, a.Agent, a.SessionID, strings.TrimSpace(a.TranscriptPath))
	if !valid {
		return false, false
	}
	a.TranscriptPath = resolved
	return true, true
}

func (c *conn) readNativeChat(id string, p json.RawMessage) error {
	var a chatSub
	if err := json.Unmarshal(p, &a); err != nil {
		return errorf("invalid_params", "%v", err)
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	canSign, valid := c.resolveVerifiedTranscriptPath(ctx, &a)
	if !valid {
		return errorf("permission_denied", "transcript path does not match requested session")
	}
	page, err := history.ReadChatTailBudget(a.Agent, a.SessionID, a.TranscriptPath, a.Limit, a.BeforeOffset, a.pageBudget())
	if errors.Is(err, history.ErrChatNotFound) {
		return errorf("not_found", "transcript not found")
	}
	if err != nil {
		return errorf("internal_error", "%v", err)
	}
	if page.Messages == nil {
		page.Messages = []history.ChatMessage{}
	} else if canSign {
		if ep, ok := c.srv.host.(SessionChatExtrasProvider); ok {
			ep.SignChatMessages(a.Agent, a.SessionID, a.TranscriptPath, page.Messages)
		}
	}
	return c.reply(id, map[string]any{
		"beforeOffset": page.BeforeOffset, "hasMore": page.HasMore, "messages": page.Messages,
	})
}

func (c *conn) subscribeNativeChat(id string, p json.RawMessage) error {
	var a chatSub
	if err := json.Unmarshal(p, &a); err != nil {
		return errorf("invalid_params", "%v", err)
	}
	if c.hasCapability(capChatExtras) {
		if norm := agent.NormalizeName(a.Agent); norm != "" {
			a.Agent = norm
		}
		a.SessionID = strings.TrimSpace(a.SessionID)
		a.Terminal = strings.TrimSpace(a.Terminal)
		if resolver, ok := c.srv.host.(SessionChatTranscriptResolver); ok && (a.SessionID != "" || strings.TrimSpace(a.TranscriptPath) != "") {
			ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
			resolved, valid := resolver.ResolveChatTranscriptPath(ctx, a.Agent, a.SessionID, strings.TrimSpace(a.TranscriptPath))
			cancel()
			if !valid {
				return errorf("permission_denied", "transcript path does not match requested session")
			}
			a.TranscriptPath = resolved
		}
	}
	sub := a.SubscriptionID
	if sub == "" {
		if a.Terminal != "" {
			sub = a.Terminal + ":" + a.Agent + ":" + a.SessionID
		} else {
			sub = a.Agent + ":" + a.SessionID
		}
	}
	key := "chat:" + sub
	ctx, gen := c.startKeyedStream(key)
	go c.chatStream(ctx, key, gen, id, a)
	return nil
}

func (c *conn) unsubscribeNativeChat(id string, p json.RawMessage) error {
	var a struct {
		SubscriptionID string `json:"subscriptionId"`
	}
	json.Unmarshal(p, &a)
	if a.SubscriptionID == "" {
		c.stopStreamsPrefix("chat:")
	} else {
		c.stopStream("chat:" + a.SubscriptionID)
	}
	return c.async(id, func() error {
		return c.reply(id, map[string]any{"unsubscribed": true})
	})
}

// chatStream 不订阅终端画面，所以不会按手机尺寸改桌面 PTY。
func (c *conn) chatStream(ctx context.Context, key string, gen uint64, reqID string, a chatSub) {
	defer func() {
		c.clearChatWatch(key, gen)
		c.stream(reqID, map[string]any{"type": "end"})
		c.endStreamGen(key, gen)
	}()
	c.noteChat(key, gen, reqID, a)
	follower := chatfeed.New(chatfeed.Config{
		Agent:          a.Agent,
		SessionID:      a.SessionID,
		TranscriptPath: a.TranscriptPath,
		Limit:          a.Limit,
		Budget:         a.pageBudget(),
		Poll:           chatPoll,
		PollMax:        chatPollMax,
	})
	timer := time.NewTimer(chatPoll)
	defer timer.Stop()
	var wake <-chan struct{}
	var queueCh <-chan struct{}
	var taskCh <-chan struct{}
	var term host.Terminal
	// 会话页开着且在前台时才算正在看这个终端；退后台由 setBackground 释放 View，避免吞掉完成推送。
	viewKey := "chat:" + key
	defer c.unwatchView(viewKey)
	// 状态行、草稿与任务树在终端高频输出时按 statusEvery 节流；跳过的那次约好尾帧兜底。
	status, statusAt := "", time.Time{}
	draft := newDrafter(a.Agent)
	sendDraft := func(screen []string, cols int, working bool) bool {
		if draft == nil {
			return true
		}
		if text, changed := draft.Next(screen, cols, working); changed {
			return c.stream(reqID, draft.Frame(text)) == nil
		}
		return true
	}
	var recheck <-chan time.Time
	sendStatus := func() bool {
		wantStatus := c.hasCapability("posse.status.v1")
		wantDraft := draft != nil && c.hasCapability("posse.draft.v1")
		if term == nil {
			// 终端不在了，草稿撤掉
			return !wantDraft || sendDraft(nil, 0, false)
		}
		if !wantStatus && !wantDraft {
			return true
		}
		if wait := statusEvery - time.Since(statusAt); wait > 0 {
			if recheck == nil {
				recheck = time.After(wait)
			}
			return true
		}
		recheck = nil
		statusAt = time.Now()
		agy := wantDraft && a.Agent == "antigravity"
		var screen []string
		working := false
		if !agy {
			screen = term.Screen()
		} else if term.Agent().Status == "working" {
			tid := term.Info().ID
			// 屏幕与已缓存的会话 UUID 不会同时更新，读取前后都核对前台会话锁。
			if c.srv.host.TerminalSessionID(tid) == a.SessionID {
				screen = term.Screen()
				working = term.Agent().Status == "working" && c.srv.host.TerminalSessionID(tid) == a.SessionID
				if !working {
					screen = nil
				}
			}
		}
		next := agentStatus(screen)
		if wantStatus && next != status {
			status = next
			if c.stream(reqID, map[string]any{"type": "status", "text": next}) != nil {
				return false
			}
		}
		if wantDraft {
			cols, _ := term.Size()
			if !agy {
				working = term.Agent().Status == "working" || next != ""
			}
			return sendDraft(screen, cols, working)
		}
		return true
	}

	var lastQueueSig, lastTasksSig, lastTodosSig string
	var lastQueueTermID, lastTasksTermID string
	var hadQueue, hadTasks, hadTodos, wasAttached bool
	var tasksAt time.Time
	var tasksRecheck <-chan time.Time

	clearQueue := func() bool {
		queueCh = nil
		lastQueueTermID = ""
		if !hadQueue {
			return true
		}
		empty := ChatQueueState{Items: []ChatQueueItem{}}
		sigBytes, _ := json.Marshal(empty)
		sig := "\x00" + string(sigBytes)
		if sig == lastQueueSig {
			return true
		}
		lastQueueSig = sig
		hadQueue = false
		return c.stream(reqID, map[string]any{
			"type":   "queue",
			"paused": false,
			"items":  empty.Items,
		}) == nil
	}

	sendQueue := func(force bool) bool {
		qp, ok := c.srv.host.(SessionChatQueueProvider)
		if !ok || !c.hasCapability(capChatQueue) {
			queueCh = nil
			lastQueueTermID = ""
			return true
		}
		if term == nil {
			return clearQueue()
		}
		tid := term.Info().ID
		// 队列由 queueCh 事件精确驱动：绑定终端未变且监听通道仍打开时，普通输出 wake 无需重复拉取。
		if !force && queueCh != nil && tid == lastQueueTermID {
			return true
		}
		q, ch, watchOK := qp.SessionChatQueueWatch(tid)
		queueCh = ch
		if !watchOK {
			return clearQueue()
		}
		lastQueueTermID = tid
		q = normalizeQueueState(q, c.language())
		sigBytes, _ := json.Marshal(q)
		sig := tid + "\x00" + string(sigBytes)
		if sig == lastQueueSig {
			return true
		}
		lastQueueSig = sig
		hadQueue = q.Paused || len(q.Items) > 0
		frame := map[string]any{
			"type":     "queue",
			"terminal": tid,
			"paused":   q.Paused,
			"items":    q.Items,
		}
		if q.PauseReason != "" {
			frame["pauseReason"] = q.PauseReason
		}
		if q.PauseError != "" {
			frame["pauseError"] = q.PauseError
			if q.PauseErrorText != "" {
				frame["pauseErrorText"] = q.PauseErrorText
			}
		}
		return c.stream(reqID, frame) == nil
	}

	clearTasks := func() bool {
		taskCh = nil
		lastTasksTermID = ""
		tasksRecheck = nil
		if !hadTasks {
			return true
		}
		empty := ChatTasksState{Items: []ChatTaskItem{}}
		sigBytes, _ := json.Marshal(empty)
		sig := "\x00" + string(sigBytes)
		if sig == lastTasksSig {
			return true
		}
		lastTasksSig = sig
		hadTasks = false
		return c.stream(reqID, map[string]any{
			"type":         "tasks",
			"runningCount": 0,
			"items":        empty.Items,
		}) == nil
	}

	sendTasks := func(force bool) bool {
		ep, ok := c.srv.host.(SessionChatExtrasProvider)
		if !ok || !c.hasCapability(capChatExtras) {
			taskCh = nil
			lastTasksTermID = ""
			tasksRecheck = nil
			return true
		}
		if term == nil {
			return clearTasks()
		}
		tid := term.Info().ID
		// 高频输出 wake 按 statusEvery 节流并预约尾帧兜底；收到 taskCh、切终端或前台补齐时强制立即拉取。
		if !force && taskCh != nil && tid == lastTasksTermID {
			if wait := statusEvery - time.Since(tasksAt); wait > 0 {
				if tasksRecheck == nil {
					tasksRecheck = time.After(wait)
				}
				return true
			}
		}
		tasksRecheck = nil
		tasksAt = time.Now()
		tasks, ch, watchOK := ep.SessionChatTasksWatch(ctx, tid, a.Agent, a.SessionID, follower.Path())
		taskCh = ch
		if !watchOK {
			return clearTasks()
		}
		lastTasksTermID = tid
		tasks = normalizeTasksState(tasks)
		sigBytes, _ := json.Marshal(tasks)
		sig := tid + "\x00" + string(sigBytes)
		if sig == lastTasksSig {
			return true
		}
		lastTasksSig = sig
		hadTasks = tasks.RunningCount > 0 || len(tasks.Items) > 0
		return c.stream(reqID, map[string]any{
			"type":         "tasks",
			"terminal":     tid,
			"runningCount": tasks.RunningCount,
			"items":        tasks.Items,
		}) == nil
	}

	// Todo 直接从 chatfeed 已读入内存的消息增量提取，零额外读盘且不在长工具轮次中误清空活跃清单。
	sendTodosFrom := func(msgs []history.ChatMessage, clearIfAbsent bool) bool {
		if !c.hasCapability(capChatExtras) {
			return true
		}
		if _, ok := c.srv.host.(SessionChatExtrasProvider); !ok {
			return true
		}
		todos, ok := history.ExtractTodosFromMessages(msgs)
		if !ok {
			if !clearIfAbsent {
				return true
			}
			// 首次快照或整页替换无 Todo 时仅在尚未下发过或此前非空时发空数组，确保断线重连清掉旧缓存。
			if lastTodosSig != "" && !hadTodos {
				return true
			}
			todos = []history.TodoItem{}
		}
		if todos == nil {
			todos = []history.TodoItem{}
		}
		sigBytes, _ := json.Marshal(todos)
		sig := string(sigBytes)
		if sig == lastTodosSig {
			return true
		}
		lastTodosSig = sig
		hadTodos = len(todos) > 0
		frame := map[string]any{
			"type":  "todos",
			"todos": todos,
		}
		if term != nil {
			frame["terminal"] = term.Info().ID
		}
		return c.stream(reqID, frame) == nil
	}

	clearTodosIfDetached := func() bool {
		if term != nil || !wasAttached {
			return true
		}
		wasAttached = false
		if !hadTodos || !c.hasCapability(capChatExtras) {
			return true
		}
		if _, ok := c.srv.host.(SessionChatExtrasProvider); !ok {
			return true
		}
		empty := []history.TodoItem{}
		sigBytes, _ := json.Marshal(empty)
		sig := "\x00" + string(sigBytes)
		if sig == lastTodosSig {
			return true
		}
		lastTodosSig = sig
		hadTodos = false
		return c.stream(reqID, map[string]any{
			"type":  "todos",
			"todos": empty,
		}) == nil
	}

	// bindTerminal 先绑定当前存活终端，并在仅传 terminal（sessionId 为空）时于首次观测到会话 ID 时锁定会话。
	bindTerminal := func() {
		wake = nil
		term = c.chatTerminal(a)
		if term != nil {
			wasAttached = true
			tid := term.Info().ID
			if a.SessionID == "" {
				curSID := strings.TrimSpace(c.srv.host.TerminalSessionID(tid))
				if curSID == "" {
					curSID = strings.TrimSpace(term.Agent().SessionID)
				}
				if curSID != "" {
					a.SessionID = curSID
					if a.Agent == "" {
						a.Agent = agent.NormalizeName(c.srv.terminalAgent(tid))
						if a.Agent != "" && draft == nil {
							draft = newDrafter(a.Agent)
						}
					}
					tpath := a.TranscriptPath
					if resolver, ok := c.srv.host.(SessionChatTranscriptResolver); ok && c.hasCapability(capChatExtras) {
						if resolved, valid := resolver.ResolveChatTranscriptPath(ctx, a.Agent, a.SessionID, tpath); valid {
							tpath = resolved
							a.TranscriptPath = resolved
						}
					}
					follower.ResetSession(a.Agent, a.SessionID, tpath)
				}
			}
			wake = term.Changed()
			c.watchView(viewKey, tid)
		} else {
			c.unwatchView(viewKey)
		}
		c.noteChat(key, gen, reqID, a)
	}

	arm := func(wait time.Duration) {
		bindTerminal()
		timer.Reset(wait)
	}

	sendExtras := func(force bool) bool {
		if !sendStatus() {
			return false
		}
		if !sendQueue(force) {
			return false
		}
		if !sendTasks(force) {
			return false
		}
		return clearTodosIfDetached()
	}

	// 启动前先绑定终端，确保首帧 snapshot 提取的 todos 带上 terminal 且空 sessionId 能及时锁定。
	bindTerminal()
	// 先发一帧，再进入轮询。文件还没出现时只有声明了 transcriptPending 才带 pending。
	ok, wait := c.chatTick(reqID, &a, follower, draftNote(draft), sendTodosFrom)
	if !ok {
		return
	}
	arm(wait)
	if !sendExtras(true) {
		return
	}
	needCatchup := false
	for {
		if c.background.Load() || needCatchup {
			// 手机在后台时暂停推送增量消息、状态行与队列/任务/Todo 扩展帧，避免写满已冻结的 socket 触发写超时断链；
			// 若在 select 唤醒窗口发生快速前后台抖动，needCatchup 保证回前台后必定执行 chatTick + arm(wait) + sendExtras 补齐。
			if !c.waitForeground(ctx) {
				return
			}
			needCatchup = false
			bindTerminal()
			ok, wait = c.chatTick(reqID, &a, follower, draftNote(draft), sendTodosFrom)
			if !ok {
				return
			}
			arm(wait)
			if !sendExtras(true) {
				return
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-queueCh:
			queueCh = nil
			if c.background.Load() {
				needCatchup = true
				continue
			}
			if !sendQueue(true) {
				return
			}
			continue
		case <-taskCh:
			taskCh = nil
			if c.background.Load() {
				needCatchup = true
				continue
			}
			if !sendTasks(true) {
				return
			}
			continue
		case <-timer.C:
		case <-recheck:
			recheck = nil
			if c.background.Load() {
				needCatchup = true
				continue
			}
			if !sendStatus() {
				return
			}
			continue
		case <-tasksRecheck:
			tasksRecheck = nil
			if c.background.Load() {
				needCatchup = true
				continue
			}
			if !sendTasks(true) {
				return
			}
			continue
		}
		if c.background.Load() {
			needCatchup = true
			continue
		}
		bindTerminal()
		ok, wait = c.chatTick(reqID, &a, follower, draftNote(draft), sendTodosFrom)
		if !ok {
			return
		}
		arm(wait)
		if !sendExtras(false) {
			return
		}
	}
}

func draftNote(d *drafter) func([]history.ChatMessage) {
	if d == nil {
		return func([]history.ChatMessage) {}
	}
	return d.Note
}

func (c *conn) chatTerminal(a chatSub) host.Terminal {
	if a.Terminal != "" {
		t := c.srv.host.Terminal(a.Terminal)
		if t == nil || !t.Running() {
			return nil
		}
		// 核验前台活跃 Agent 身份：已退出回普通 Shell 或切换了 Agent 时立即解绑，绝不回退残留 SessionID。
		if _, hasProvider := c.srv.host.(TerminalAgentProvider); hasProvider {
			curAg := agent.NormalizeName(c.srv.terminalAgent(a.Terminal))
			if curAg == "" {
				return nil
			}
			if wantAg := agent.NormalizeName(a.Agent); wantAg != "" && curAg != wantAg {
				return nil
			}
		}
		if a.SessionID == "" {
			return t
		}
		// 权威会话 ID 非空时严格匹配权威值（防 Antigravity 切会话瞬间被旧缓存 SessionID 误命中）；
		// 仅当权威值为空（如 Antigravity 执行前台工具子命令临时无锁）时回退 t.Agent().SessionID。
		if curSID := strings.TrimSpace(c.srv.host.TerminalSessionID(a.Terminal)); curSID != "" {
			if curSID == a.SessionID {
				return t
			}
			return nil
		}
		if t.Agent().SessionID == a.SessionID {
			return t
		}
		return nil
	}
	return c.sessionTerminal(agent.NormalizeName(a.Agent), a.SessionID)
}

func (c *conn) sessionTerminal(agentName, sessionID string) host.Terminal {
	if sessionID == "" {
		return nil
	}
	return c.srv.host.SessionTerminal(agentName, sessionID)
}

// chatTick 委托共享的 chatfeed.Follower 读盘并转换成手机端帧格式。
func (c *conn) chatTick(reqID string, a *chatSub, follower *chatfeed.Follower, seen func([]history.ChatMessage), onTodos func([]history.ChatMessage, bool) bool) (bool, time.Duration) {
	res := follower.Tick()
	sign := func(msgs []history.ChatMessage) {
		if len(msgs) == 0 || !c.hasCapability(capChatExtras) {
			return
		}
		if ep, ok := c.srv.host.(SessionChatExtrasProvider); ok {
			ep.SignChatMessages(a.Agent, a.SessionID, follower.Path(), msgs)
		}
	}
	switch res.Kind {
	case chatfeed.KindNone:
		return true, res.Wait
	case chatfeed.KindPending:
		frame := map[string]any{"type": "snapshot", "messages": []any{}, "hasMore": false, "beforeOffset": 0}
		if a.Capabilities.TranscriptPending == 1 {
			frame["pending"] = true
		}
		return c.stream(reqID, frame) == nil, res.Wait
	case chatfeed.KindSnapshot, chatfeed.KindReplacement:
		seen(res.Messages)
		sign(res.Messages)
		typ := "snapshot"
		if res.Kind == chatfeed.KindReplacement {
			typ = "replacement"
		}
		if c.stream(reqID, map[string]any{
			"type": typ, "messages": res.Messages, "hasMore": res.HasMore, "beforeOffset": res.BeforeOffset,
		}) != nil {
			return false, res.Wait
		}
		if onTodos != nil && !onTodos(res.Messages, true) {
			return false, res.Wait
		}
		return true, res.Wait
	case chatfeed.KindAppended:
		seen(res.Messages)
		sign(res.Messages)
		if c.stream(reqID, map[string]any{"type": "appended", "messages": res.Messages}) != nil {
			return false, res.Wait
		}
		if onTodos != nil && !onTodos(res.Messages, false) {
			return false, res.Wait
		}
		return true, res.Wait
	case chatfeed.KindError:
		return c.stream(reqID, map[string]any{"type": "error", "message": errtext.TextIn(c.language(), res.Err)}) == nil, res.Wait
	default:
		return true, res.Wait
	}
}

// completeOffset 把位置退到最后一个换行之后，委托共享 history.CompleteLineOffset 处理超 64KiB 尾半行。
func completeOffset(path string, size int64) int64 {
	return history.CompleteLineOffset(path, size)
}

// sessionContext 是会话最后一次请求占用的上下文（Posse 扩展，声明了 posse.context.v1 才有）：
// 手机终端太窄，Claude 自己状态栏里的百分比常被截掉，手机把它写在标题下面。
// 只有 claude 和 codex 的会话文件记了用量，别家和还没有回复的会话回 known=false。
func (c *conn) sessionContext(id string, p json.RawMessage) error {
	if !c.hasCapability("posse.context.v1") {
		return errorf("method_not_found", "Unknown method: session.context")
	}
	var a chatSub
	if err := json.Unmarshal(p, &a); err != nil {
		return errorf("invalid_params", "%v", err)
	}
	path := history.TranscriptPath(a.Agent, a.SessionID, a.TranscriptPath)
	ctx, ok := history.ReadReportedContext(c.srv.home, a.Agent, a.SessionID, path)
	if !ok {
		ctx, ok = history.ReadContext(a.Agent, path, "")
	}
	if !ok || ctx.ReportedPercent == nil && ctx.Window <= 0 && ctx.Used <= 0 {
		return c.reply(id, map[string]any{"known": false})
	}
	var percent *int
	if ctx.ReportedPercent != nil || ctx.Window > 0 {
		v := ctx.Percent()
		percent = &v
	}
	return c.reply(id, map[string]any{"known": true, "used": ctx.Used, "window": ctx.Window, "percent": percent})
}
