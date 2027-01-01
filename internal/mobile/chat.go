package mobile

import (
	"context"
	"encoding/json"
	"errors"
	"time"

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

func (c *conn) readNativeChat(id string, p json.RawMessage) error {
	var a chatSub
	if err := json.Unmarshal(p, &a); err != nil {
		return errorf("invalid_params", "%v", err)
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
	} else if c.hasCapability(capChatExtras) {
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
	sub := a.SubscriptionID
	if sub == "" {
		sub = a.Agent + ":" + a.SessionID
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
	// 状态行和草稿每次终端有输出都可能变，转圈符号一秒好几帧；最多这么久看一次屏幕，
	// 跳过的那次约好稍后再看，停下来的最后一帧不会漏
	status, statusAt := "", time.Time{}
	draft := newDrafter(a.Agent)
	sendDraft := func(screen []string, cols int, working bool) bool {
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
	var hadQueue, hadTasks, hadTodos bool

	sendQueue := func() bool {
		qp, ok := c.srv.host.(SessionChatQueueProvider)
		if !ok || !c.hasCapability(capChatQueue) {
			queueCh = nil
			return true
		}
		if term == nil {
			queueCh = nil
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
		tid := term.Info().ID
		q, ch, watchOK := qp.SessionChatQueueWatch(tid)
		queueCh = ch
		if !watchOK {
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

	sendTasks := func() bool {
		ep, ok := c.srv.host.(SessionChatExtrasProvider)
		if !ok || !c.hasCapability(capChatExtras) {
			taskCh = nil
			return true
		}
		if term == nil {
			taskCh = nil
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
		tid := term.Info().ID
		tasks, ch, watchOK := ep.SessionChatTasksWatch(ctx, tid, a.Agent, a.SessionID, follower.Path())
		taskCh = ch
		if !watchOK {
			return true
		}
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

	sendTodos := func() bool {
		ep, ok := c.srv.host.(SessionChatExtrasProvider)
		if !ok || !c.hasCapability(capChatExtras) {
			return true
		}
		if term == nil {
			if !hadTodos {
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
		tid := term.Info().ID
		todos, ok := ep.SessionChatTodos(ctx, tid, a.Agent, a.SessionID, follower.Path())
		if !ok {
			return true
		}
		if todos == nil {
			todos = []history.TodoItem{}
		}
		sigBytes, _ := json.Marshal(todos)
		sig := tid + "\x00" + string(sigBytes)
		if sig == lastTodosSig {
			return true
		}
		lastTodosSig = sig
		hadTodos = len(todos) > 0
		return c.stream(reqID, map[string]any{
			"type":     "todos",
			"terminal": tid,
			"todos":    todos,
		}) == nil
	}

	sendExtras := func() bool {
		if !sendStatus() {
			return false
		}
		if !sendQueue() {
			return false
		}
		if !sendTasks() {
			return false
		}
		return sendTodos()
	}

	arm := func(wait time.Duration) {
		c.noteChat(key, gen, reqID, a)
		wake = nil
		term = c.chatTerminal(a)
		if term != nil {
			wake = term.Changed()
			c.watchView(viewKey, term.Info().ID)
		} else {
			c.unwatchView(viewKey)
		}
		timer.Reset(wait)
	}
	// 先发一帧，再进入轮询。文件还没出现时只有声明了 transcriptPending 才带 pending。
	ok, wait := c.chatTick(reqID, &a, follower, draft.Note)
	if !ok {
		return
	}
	arm(wait)
	if !sendExtras() {
		return
	}
	for {
		if c.background.Load() {
			// 手机在后台时暂停推送增量消息、状态行与队列/任务/Todo 扩展帧，避免写满已冻结的 socket 触发写超时断链；
			// 切回前台由 foregroundSignal 立即唤醒并一次性补齐最新状态，循环重取通道防瞬时切后台击穿。
			if !c.waitForeground(ctx) {
				return
			}
			ok, wait = c.chatTick(reqID, &a, follower, draft.Note)
			if !ok {
				return
			}
			arm(wait)
			if !sendExtras() {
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
				continue
			}
			if !sendQueue() {
				return
			}
			continue
		case <-taskCh:
			taskCh = nil
			if c.background.Load() {
				continue
			}
			if !sendTasks() {
				return
			}
			continue
		case <-timer.C:
		case <-recheck:
			recheck = nil
			if c.background.Load() {
				continue
			}
			if !sendStatus() {
				return
			}
			continue
		}
		if c.background.Load() {
			continue
		}
		ok, wait = c.chatTick(reqID, &a, follower, draft.Note)
		if !ok {
			return
		}
		arm(wait)
		if !sendExtras() {
			return
		}
	}
}

func (c *conn) chatTerminal(a chatSub) host.Terminal {
	if a.Terminal != "" {
		if t := c.srv.host.Terminal(a.Terminal); t != nil && t.Running() {
			if a.SessionID == "" || c.srv.host.TerminalSessionID(a.Terminal) == a.SessionID || t.Agent().SessionID == a.SessionID {
				return t
			}
		}
	}
	return c.sessionTerminal(a.Agent, a.SessionID)
}

func (c *conn) sessionTerminal(agentName, sessionID string) host.Terminal {
	if sessionID == "" {
		return nil
	}
	return c.srv.host.SessionTerminal(agentName, sessionID)
}

// chatTick 委托共享的 chatfeed.Follower 读盘并转换成手机端帧格式。
func (c *conn) chatTick(reqID string, a *chatSub, follower *chatfeed.Follower, seen func([]history.ChatMessage)) (bool, time.Duration) {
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
		return c.stream(reqID, map[string]any{
			"type": typ, "messages": res.Messages, "hasMore": res.HasMore, "beforeOffset": res.BeforeOffset,
		}) == nil, res.Wait
	case chatfeed.KindAppended:
		seen(res.Messages)
		sign(res.Messages)
		return c.stream(reqID, map[string]any{"type": "appended", "messages": res.Messages}) == nil, res.Wait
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
