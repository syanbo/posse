package mobile

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/internal/term"
)

type chatExtrasFakeHost struct {
	*fakeHost
	meta HostMeta

	emu        sync.Mutex
	queue      ChatQueueState
	queueCh    chan struct{}
	queueCalls atomic.Int32
	tasks      ChatTasksState
	taskCh     chan struct{}
	tasksCalls atomic.Int32
	tasksWatch bool // true 时返回 ok=false 模拟终端退出
	signed     int
	lastRPC    string
	lastDevice string
	lastParams json.RawMessage
	termSIDFn  func(id string) string
	resolveFn  func(ctx context.Context, agentName, sessionID, hintPath string) (string, bool)
	rpcFn      func(ctx context.Context, device, method string, params json.RawMessage) (any, error)
	imageFn    func(ctx context.Context, params json.RawMessage) (rpc.SessionChatImageResult, error)
	contextFn  func(ctx context.Context, params json.RawMessage) (rpc.SessionChatContextResult, error)
	taskShowFn func(ctx context.Context, taskID string) (TaskLookupResult, error)
	reportFn   func(ctx context.Context, taskID string) (TaskReportResult, error)
}

func (h *chatExtrasFakeHost) HostMeta() HostMeta { return h.meta }

func (h *chatExtrasFakeHost) TerminalSessionID(id string) string {
	h.emu.Lock()
	fn := h.termSIDFn
	h.emu.Unlock()
	if fn != nil {
		return fn(id)
	}
	return h.fakeHost.TerminalSessionID(id)
}

func (h *chatExtrasFakeHost) ResolveChatTranscriptPath(ctx context.Context, agentName, sessionID, hintPath string) (string, bool) {
	h.emu.Lock()
	fn := h.resolveFn
	h.emu.Unlock()
	if fn != nil {
		return fn(ctx, agentName, sessionID, hintPath)
	}
	if ag := agent.NormalizeName(agentName); ag == "queue" {
		return "", false
	}
	return hintPath, true
}

func (h *chatExtrasFakeHost) setQueue(q ChatQueueState) {
	h.emu.Lock()
	h.queue = q
	if h.queueCh != nil {
		close(h.queueCh)
		h.queueCh = nil
	}
	h.emu.Unlock()
}

func (h *chatExtrasFakeHost) setTasks(st ChatTasksState) {
	h.emu.Lock()
	h.tasks = st
	if h.taskCh != nil {
		close(h.taskCh)
		h.taskCh = nil
	}
	h.emu.Unlock()
}

func (h *chatExtrasFakeHost) SessionChatQueueWatch(terminalID string) (ChatQueueState, <-chan struct{}, bool) {
	h.queueCalls.Add(1)
	if h.Terminal(terminalID) == nil {
		return ChatQueueState{Items: []ChatQueueItem{}}, nil, false
	}
	h.emu.Lock()
	defer h.emu.Unlock()
	if h.queueCh == nil {
		h.queueCh = make(chan struct{})
	}
	return h.queue, h.queueCh, true
}

func (h *chatExtrasFakeHost) SessionChatQueueRPC(ctx context.Context, device, method string, params json.RawMessage) (any, error) {
	h.emu.Lock()
	h.lastRPC = method
	h.lastDevice = device
	h.lastParams = append(json.RawMessage(nil), params...)
	fn := h.rpcFn
	h.emu.Unlock()
	if fn != nil {
		return fn(ctx, device, method, params)
	}
	return ChatQueueResult{Terminal: "t_1", Queue: h.queue}, nil
}

func (h *chatExtrasFakeHost) SessionChatTasksWatch(_ context.Context, terminalID, _, _, _ string) (ChatTasksState, <-chan struct{}, bool) {
	h.tasksCalls.Add(1)
	h.emu.Lock()
	denyWatch := h.tasksWatch
	h.emu.Unlock()
	if denyWatch || h.Terminal(terminalID) == nil {
		return ChatTasksState{Items: []ChatTaskItem{}}, nil, false
	}
	h.emu.Lock()
	defer h.emu.Unlock()
	if h.taskCh == nil {
		h.taskCh = make(chan struct{})
	}
	return h.tasks, h.taskCh, true
}

func (h *chatExtrasFakeHost) SignChatMessages(_, _, _ string, msgs []history.ChatMessage) {
	h.emu.Lock()
	h.signed++
	h.emu.Unlock()
	for i := range msgs {
		for j := range msgs[i].Blocks {
			b := &msgs[i].Blocks[j]
			if b.Type == "image-ref" {
				b.ImageRef = "signed-ref-1"
				if b.Path != "" {
					b.Path = filepath.Base(b.Path)
				}
			}
		}
	}
}

func (h *chatExtrasFakeHost) SessionChatImage(ctx context.Context, params json.RawMessage) (rpc.SessionChatImageResult, error) {
	if h.imageFn != nil {
		return h.imageFn(ctx, params)
	}
	return rpc.SessionChatImageResult{}, errorf("not_found", "no image")
}

func (h *chatExtrasFakeHost) SessionChatContext(ctx context.Context, params json.RawMessage) (rpc.SessionChatContextResult, error) {
	if h.contextFn != nil {
		return h.contextFn(ctx, params)
	}
	return rpc.SessionChatContextResult{Known: true, TotalTokens: 1200, MaxTokens: 200000}, nil
}

func (h *chatExtrasFakeHost) TaskShow(ctx context.Context, taskID string) (TaskLookupResult, error) {
	if h.taskShowFn != nil {
		return h.taskShowFn(ctx, taskID)
	}
	return TaskLookupResult{ID: taskID, Title: "Review", Status: "running", WorktreeID: "p1::w1", TerminalID: "t_1", WorkerRunning: true, HasReport: true}, nil
}

func (h *chatExtrasFakeHost) TaskReportRead(ctx context.Context, taskID string) (TaskReportResult, error) {
	if h.reportFn != nil {
		return h.reportFn(ctx, taskID)
	}
	return TaskReportResult{TaskID: taskID, Name: "report.md", Content: "# Report\nOK", Size: 11}, nil
}

func newExtrasPhone(t *testing.T, h *chatExtrasFakeHost) (*term.Terminal, *Server, *phone) {
	t.Helper()
	tm := startTestShell(t, "t_1")
	h.fakeHost = &fakeHost{terms: map[string]*term.Terminal{"t_1": tm}, order: []string{"t_1"}}
	srv, p := newHostPhone(t, h)
	return tm, srv, p
}

func claudeTodoLine(id, content, status string) string {
	return `{"type":"assistant","uuid":"` + id + `","message":{"content":[{"type":"tool_use","id":"tu_` + id + `","name":"TodoWrite","input":{"todos":[{"content":"` + content + `","status":"` + status + `"}]}}]}}`
}

func waitFramePred(t *testing.T, p *phone, id, typ string, timeout time.Duration, pred func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		m, ok := p.nextWithin(id, time.Until(deadline))
		if !ok {
			t.Fatalf("timed out waiting for %s frame", typ)
		}
		r := result(t, m)
		if r["type"] == typ && (pred == nil || pred(r)) {
			return r
		}
	}
}

func TestChatStreamExtrasFramesAndBackwardCompat(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "sess.jsonl")
	writeLines(t, transcript, claudeLine("m1", "hello"), claudeTodoLine("td1", "Run tests", "in_progress"))

	h := &chatExtrasFakeHost{
		queue: ChatQueueState{
			Paused:      true,
			PauseReason: "send_failed",
			// 带旧版 rpc 错误码前缀，验证 P2-2 剥离后命中中文译文。
			PauseError: "conflict: terminal has exited",
			Items: []ChatQueueItem{{
				ID:          "q-1",
				Caption:     "next step",
				RawText:     "next step",
				CreatedAtMs: 1700000000000,
				Attachments: []ChatQueueAttachment{{Name: "shot.png", IsImage: true, Handle: "ref-q1", ImageRef: "ref-q1"}},
			}},
		},
		tasks: ChatTasksState{
			RunningCount: 1,
			Items: []ChatTaskItem{
				{
					ID:          "worker:k_11111111",
					Kind:        "worker",
					Status:      "running",
					Command:     "codex · Root task",
					Description: "k_11111111",
					TerminalID:  "t_w1",
					Depth:       0,
					Agent:       "codex",
					StartedAtMs: 1700000000100,
				},
				{
					ID:          "worker:k_22222222",
					Kind:        "worker",
					Status:      "completed",
					Command:     "claude · Child task",
					Description: "k_22222222",
					TerminalID:  "t_w2",
					ParentID:    "worker:k_11111111",
					Depth:       1,
					Agent:       "claude",
					Summary:     "checked",
					HasReport:   true,
					StartedAtMs: 1700000000200,
					EndedAtMs:   1700000005000,
				},
			},
		},
	}
	tm, srv, legacyPhone := newExtrasPhone(t, h)
	tm.SetAgent(term.AgentState{Status: "working", SessionID: "sid-1", TranscriptPath: transcript})

	// 1. 老客户端未声明 posse.chatQueue.v1 / posse.chatExtras.v1：零额外帧，完全向后兼容。
	legacySub := legacyPhone.call("nativeChat.subscribe", map[string]any{
		"agent": "claude", "sessionId": "sid-1", "transcriptPath": transcript, "limit": 20, "subscriptionId": "legacy",
	})
	first := result(t, legacyPhone.next(legacySub))
	if first["type"] != "snapshot" {
		t.Fatalf("legacy first frame = %v, want snapshot", first["type"])
	}
	h.setQueue(h.queue)
	h.setTasks(h.tasks)
	if extra, ok := legacyPhone.nextWithin(legacySub, 700*time.Millisecond); ok {
		t.Fatalf("legacy client unexpectedly received extra frame: %v", extra)
	}
	legacyPhone.next(legacyPhone.call("nativeChat.unsubscribe", map[string]any{"subscriptionId": "legacy"}))

	// 2. 新客户端声明 posse.chatQueue.v1 + posse.chatExtras.v1 + locale=zh-Hans。
	pairInfo, err := srv.Pair(false, "")
	if err != nil {
		t.Fatal(err)
	}
	p := dialPhone(t, srv, pairInfo)
	p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "locale": "zh-Hans",
		"capabilities": []string{capChatQueue, capChatExtras},
	}))

	subID := p.call("nativeChat.subscribe", map[string]any{
		"agent": "claude", "sessionId": "sid-1", "transcriptPath": transcript, "limit": 20, "subscriptionId": "modern",
	})

	var sawSnap, sawQueue, sawTasks, sawTodos bool
	deadline := time.Now().Add(3 * time.Second)
	for !sawSnap || !sawQueue || !sawTasks || !sawTodos {
		m, ok := p.nextWithin(subID, time.Until(deadline))
		if !ok {
			t.Fatalf("missing initial frames: snap=%v queue=%v tasks=%v todos=%v", sawSnap, sawQueue, sawTasks, sawTodos)
		}
		f := result(t, m)
		switch f["type"] {
		case "snapshot":
			sawSnap = true
		case "queue":
			sawQueue = true
			if f["paused"] != true || f["pauseReason"] != "send_failed" || f["pauseError"] != "terminal has exited" || f["pauseErrorText"] != "终端已经退出了" {
				t.Fatalf("unexpected queue frame (P2-2 translation check): %+v", f)
			}
			items := f["items"].([]any)
			if len(items) != 1 {
				t.Fatalf("queue items = %+v", items)
			}
			it := items[0].(map[string]any)
			att := it["attachments"].([]any)[0].(map[string]any)
			if att["handle"] != "ref-q1" || att["imageRef"] != "ref-q1" || att["path"] != nil {
				t.Fatalf("queue attachment leaked path or missing handle/imageRef: %+v", att)
			}
		case "tasks":
			sawTasks = true
			if f["runningCount"] != float64(1) {
				t.Fatalf("unexpected tasks runningCount: %+v", f)
			}
			raw, _ := json.Marshal(f)
			if strings.Contains(string(raw), `"report"`) {
				t.Fatalf("tasks frame leaked report path: %s", raw)
			}
			items := f["items"].([]any)
			if len(items) != 2 {
				t.Fatalf("tasks items = %+v", items)
			}
			child := items[1].(map[string]any)
			if child["parentId"] != "worker:k_11111111" || child["depth"] != float64(1) || child["hasReport"] != true || child["agent"] != "claude" {
				t.Fatalf("unexpected child task node: %+v", child)
			}
		case "todos":
			sawTodos = true
			todos := f["todos"].([]any)
			if len(todos) != 1 || todos[0].(map[string]any)["content"] != "Run tests" {
				t.Fatalf("unexpected todos frame: %+v", f)
			}
		}
	}

	// 验证队列变更即时唤醒（远快于 chatPollMax 5s）。
	start := time.Now()
	h.setQueue(ChatQueueState{
		Paused: false,
		Items: []ChatQueueItem{
			{ID: "q-1", Caption: "next step", RawText: "next step", CreatedAtMs: 1700000000000},
			{ID: "q-2", Caption: "second step", RawText: "second step", CreatedAtMs: 1700000001000},
		},
	})
	qFrame := waitFramePred(t, p, subID, "queue", time.Second, func(f map[string]any) bool {
		items, _ := f["items"].([]any)
		return len(items) == 2
	})
	if elapsed := time.Since(start); elapsed > 400*time.Millisecond {
		t.Fatalf("queue wakeup took %v, expected immediate wakeup", elapsed)
	}
	if qFrame["paused"] != false {
		t.Fatalf("expected paused=false after update, got %+v", qFrame)
	}

	// 验证任务变更即时唤醒，及 Nit-2 watchOK==false 对称清零。
	tStart := time.Now()
	h.setTasks(ChatTasksState{RunningCount: 2, Items: []ChatTaskItem{{ID: "worker:k_33333333", Kind: "worker", Status: "running"}}})
	waitFramePred(t, p, subID, "tasks", time.Second, func(f map[string]any) bool {
		return f["runningCount"] == float64(2)
	})
	if elapsed := time.Since(tStart); elapsed > 400*time.Millisecond {
		t.Fatalf("tasks wakeup took %v, expected immediate wakeup", elapsed)
	}
	h.emu.Lock()
	h.tasksWatch = true
	if h.taskCh != nil {
		close(h.taskCh)
		h.taskCh = nil
	}
	h.emu.Unlock()
	waitFramePred(t, p, subID, "tasks", time.Second, func(f map[string]any) bool {
		items, _ := f["items"].([]any)
		return f["runningCount"] == float64(0) && len(items) == 0
	})
}

func TestChatStreamExtrasBackgroundPauseAndForegroundCatchup(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "bg.jsonl")
	writeLines(t, transcript, claudeLine("m1", "initial"))

	h := &chatExtrasFakeHost{
		queue: ChatQueueState{Items: []ChatQueueItem{}},
		tasks: ChatTasksState{Items: []ChatTaskItem{}},
	}
	tm, _, p := newExtrasPhone(t, h)
	tm.SetAgent(term.AgentState{Status: "working", SessionID: "sid-bg", TranscriptPath: transcript})

	p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1,
		"capabilities": []string{capChatQueue, capChatExtras},
	}))

	subID := p.call("nativeChat.subscribe", map[string]any{
		"agent": "claude", "sessionId": "sid-bg", "transcriptPath": transcript, "limit": 20, "subscriptionId": "bg",
	})
	seen := map[string]bool{}
	deadline := time.Now().Add(3 * time.Second)
	for len(seen) < 4 {
		m, ok := p.nextWithin(subID, time.Until(deadline))
		if !ok {
			t.Fatalf("initial frames incomplete: %+v", seen)
		}
		seen[result(t, m)["type"].(string)] = true
	}

	// 退后台：暂停所有流式推送。
	p.next(p.call("posse.push.presence", map[string]any{"foreground": false}))

	h.setQueue(ChatQueueState{
		Paused: false,
		Items:  []ChatQueueItem{{ID: "q-bg", Caption: "queued in bg", RawText: "queued in bg", CreatedAtMs: 1700000009000}},
	})
	h.setTasks(ChatTasksState{
		RunningCount: 1,
		Items:        []ChatTaskItem{{ID: "worker:k_aaaaaaaa", Kind: "worker", Status: "running", Depth: 0, Agent: "codex"}},
	})
	appendLine(t, transcript, claudeLine("m2", "during bg"))
	appendLine(t, transcript, claudeTodoLine("td-bg", "BG todo", "in_progress"))

	if m, ok := p.nextWithin(subID, 700*time.Millisecond); ok {
		t.Fatalf("received stream frame while backgrounded: %v", m)
	}

	// 切回前台：立即补齐最新 appended + queue + tasks + todos。
	fgStart := time.Now()
	p.next(p.call("posse.push.presence", map[string]any{"foreground": true}))

	got := map[string]bool{}
	fgDeadline := time.Now().Add(2 * time.Second)
	for !got["appended"] || !got["queue"] || !got["tasks"] || !got["todos"] {
		m, ok := p.nextWithin(subID, time.Until(fgDeadline))
		if !ok {
			t.Fatalf("foreground catchup missing frames: %+v", got)
		}
		f := result(t, m)
		switch f["type"] {
		case "appended":
			if msgText(t, f, 0) == "during bg" {
				got["appended"] = true
			}
		case "queue":
			items, _ := f["items"].([]any)
			if len(items) == 1 && items[0].(map[string]any)["id"] == "q-bg" {
				got["queue"] = true
			}
		case "tasks":
			if f["runningCount"] == float64(1) {
				got["tasks"] = true
			}
		case "todos":
			todos, _ := f["todos"].([]any)
			if len(todos) == 1 && todos[0].(map[string]any)["content"] == "BG todo" {
				got["todos"] = true
			}
		}
	}
	if elapsed := time.Since(fgStart); elapsed > 1200*time.Millisecond {
		t.Fatalf("foreground catchup took %v, expected immediate sync", elapsed)
	}
}

// P0-1 回归：快速前后台抖动消耗 timer.C / queueCh 后仍必须重武装定时器与监听通道，绝不永久挂起流。
func TestChatStreamBackgroundFlapDoesNotHang(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "flap.jsonl")
	writeLines(t, transcript, claudeLine("m1", "start"))

	h := &chatExtrasFakeHost{
		queue: ChatQueueState{Items: []ChatQueueItem{}},
		tasks: ChatTasksState{Items: []ChatTaskItem{}},
	}
	tm, srv, p := newExtrasPhone(t, h)
	// 空闲终端（不主动写 PTY），模拟仅靠 timer.C 与 queueCh 驱动的场景。
	tm.SetAgent(term.AgentState{Status: "idle", SessionID: "sid-flap", TranscriptPath: transcript})

	p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1,
		"capabilities": []string{capChatQueue, capChatExtras},
	}))

	subID := p.call("nativeChat.subscribe", map[string]any{
		"agent": "claude", "sessionId": "sid-flap", "transcriptPath": transcript, "limit": 20, "subscriptionId": "flap",
	})
	waitFramePred(t, p, subID, "queue", 2*time.Second, nil)

	// 在 timer.C 与 queueCh 唤醒窗口并发执行多次瞬时 background(true)->background(false) 抖动。
	srv.mu.Lock()
	var activeConn *conn
	for c := range srv.conns {
		activeConn = c
	}
	srv.mu.Unlock()
	if activeConn == nil {
		t.Fatal("missing active server conn")
	}
	for i := range 20 {
		activeConn.setBackground(true)
		h.setQueue(ChatQueueState{Items: []ChatQueueItem{{ID: "q-flap", Caption: strings.Repeat("x", i+1), RawText: "flap"}}})
		time.Sleep(5 * time.Millisecond)
		activeConn.setBackground(false)
		time.Sleep(5 * time.Millisecond)
	}

	// 抖动结束后终端保持静默，验证 timer 与 queueCh 均未失效：新增队列与追加日志必须按时送达。
	h.setQueue(ChatQueueState{Items: []ChatQueueItem{{ID: "q-after-flap", Caption: "alive", RawText: "alive"}}})
	waitFramePred(t, p, subID, "queue", 2*time.Second, func(f map[string]any) bool {
		items, _ := f["items"].([]any)
		return len(items) == 1 && items[0].(map[string]any)["id"] == "q-after-flap"
	})

	appendLine(t, transcript, claudeLine("m2", "post-flap"))
	waitFramePred(t, p, subID, "appended", 3*time.Second, func(f map[string]any) bool {
		return msgText(t, f, 0) == "post-flap"
	})
}

// P1-6 回归：Agent 退出回普通 Shell 立即解绑、Antigravity 权威会话锁优先于缓存、空 sessionId 首次锁死防跨 /clear 串会话。
func TestChatStreamUnbindsOnAgentExitToShellAndLocksEmptySessionID(t *testing.T) {
	t.Run("agent exit to shell unbinds despite stale Agent.SessionID", func(t *testing.T) {
		dir := t.TempDir()
		transcript := filepath.Join(dir, "exit.jsonl")
		writeLines(t, transcript, claudeLine("m1", "hi"), claudeTodoLine("td1", "Active task", "in_progress"))

		h := &chatExtrasFakeHost{
			queue: ChatQueueState{Items: []ChatQueueItem{{ID: "q-1", Caption: "queued", RawText: "queued"}}},
			tasks: ChatTasksState{RunningCount: 1, Items: []ChatTaskItem{{ID: "worker:k_11111111", Kind: "worker", Status: "running"}}},
		}
		tm, _, p := newExtrasPhone(t, h)
		tm.SetAgent(term.AgentState{Status: "working", SessionID: "sid-exit", TranscriptPath: transcript})

		p.next(p.call("runtime.clientCapabilities.update", map[string]any{
			"client": "posse-flutter", "version": 1,
			"capabilities": []string{capChatQueue, capChatExtras},
		}))
		subID := p.call("nativeChat.subscribe", map[string]any{
			"terminal": "t_1", "agent": "claude", "sessionId": "sid-exit", "transcriptPath": transcript, "limit": 20, "subscriptionId": "exit",
		})
		waitFramePred(t, p, subID, "queue", 2*time.Second, func(f map[string]any) bool {
			return len(f["items"].([]any)) == 1
		})

		// 模拟 Agent 退出回普通 Shell：tm.Running() 仍为 true 且 tm.Agent().SessionID 残留 "sid-exit"，但 TerminalAgent("t_1") 变为空。
		h.fakeHost.mu.Lock()
		h.fakeHost.agents = map[string]string{"t_1": ""}
		h.fakeHost.mu.Unlock()
		h.emu.Lock()
		h.termSIDFn = func(string) string { return "" }
		h.emu.Unlock()
		// 触发一次终端输出唤醒。
		_ = tm.Send([]byte("\n"))

		var clearedQueue, clearedTasks, clearedTodos bool
		deadline := time.Now().Add(3 * time.Second)
		for !clearedQueue || !clearedTasks || !clearedTodos {
			m, ok := p.nextWithin(subID, time.Until(deadline))
			if !ok {
				t.Fatalf("did not emit clear frames on shell exit: queue=%v tasks=%v todos=%v", clearedQueue, clearedTasks, clearedTodos)
			}
			f := result(t, m)
			switch f["type"] {
			case "queue":
				if len(f["items"].([]any)) == 0 {
					clearedQueue = true
				}
			case "tasks":
				if f["runningCount"] == float64(0) && len(f["items"].([]any)) == 0 {
					clearedTasks = true
				}
			case "todos":
				if len(f["todos"].([]any)) == 0 {
					clearedTodos = true
				}
			}
		}
	})

	t.Run("empty initial sessionId locks on first sid and detaches after clear", func(t *testing.T) {
		dir := t.TempDir()
		transcript := filepath.Join(dir, "lock.jsonl")
		writeLines(t, transcript, claudeLine("m1", "first session"))

		var curSID atomic.Value
		curSID.Store("")
		h := &chatExtrasFakeHost{
			queue: ChatQueueState{Items: []ChatQueueItem{{ID: "q-s1", Caption: "s1", RawText: "s1"}}},
			tasks: ChatTasksState{Items: []ChatTaskItem{}},
			termSIDFn: func(string) string {
				return curSID.Load().(string)
			},
			resolveFn: func(_ context.Context, _, sid, hint string) (string, bool) {
				if sid == "sid-first" {
					return transcript, true
				}
				return hint, true
			},
		}
		tm, _, p := newExtrasPhone(t, h)
		tm.SetAgent(term.AgentState{Status: "working"})

		p.next(p.call("runtime.clientCapabilities.update", map[string]any{
			"client": "posse-flutter", "version": 1,
			"capabilities": []string{capChatQueue, capChatExtras},
		}))
		// 仅传 terminal（sessionId 为空），默认 subscriptionId 应纳入 terminal 不冲突。
		subID := p.call("nativeChat.subscribe", map[string]any{
			"terminal": "t_1", "agent": "claude", "limit": 20,
		})
		waitFramePred(t, p, subID, "queue", 2*time.Second, func(f map[string]any) bool {
			return len(f["items"].([]any)) == 1
		})

		// 终端首次上报 sid-first：流应锁定 sid-first 并拉取该会话快照。
		curSID.Store("sid-first")
		tm.SetAgent(term.AgentState{Status: "working", SessionID: "sid-first", TranscriptPath: transcript})
		waitFramePred(t, p, subID, "snapshot", 2*time.Second, func(f map[string]any) bool {
			msgs, _ := f["messages"].([]any)
			return len(msgs) == 1 && msgText(t, f, 0) == "first session"
		})

		// 模拟 /clear 切换到 sid-second（甚至 tm.Agent().SessionID 缓存尚未同步，仍残留 sid-first）：
		// 权威 TerminalSessionID 已为 sid-second，chatTerminal 必须立即解绑并清空队列。
		curSID.Store("sid-second")
		_ = tm.Send([]byte("\n"))
		waitFramePred(t, p, subID, "queue", 2*time.Second, func(f map[string]any) bool {
			return len(f["items"].([]any)) == 0
		})
	})
}

// P1-7 回归：高频 wake 下 Queue 事件驱动不重复轮询、Tasks 500ms 节流、45 条工具消息不误清空活跃 Todo。
func TestChatStreamWakeThrottlingAndLongTurnKeepsTodos(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "long.jsonl")
	writeLines(t, transcript, claudeLine("m0", "start"), claudeTodoLine("td0", "Keep active todo", "in_progress"))

	h := &chatExtrasFakeHost{
		queue: ChatQueueState{Items: []ChatQueueItem{}},
		tasks: ChatTasksState{RunningCount: 1, Items: []ChatTaskItem{{ID: "worker:k_99999999", Kind: "worker", Status: "running"}}},
	}
	tm, _, p := newExtrasPhone(t, h)
	tm.SetAgent(term.AgentState{Status: "working", SessionID: "sid-long", TranscriptPath: transcript})

	p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1,
		"capabilities": []string{capChatQueue, capChatExtras},
	}))
	subID := p.call("nativeChat.subscribe", map[string]any{
		"agent": "claude", "sessionId": "sid-long", "transcriptPath": transcript, "limit": 60, "subscriptionId": "long",
	})
	waitFramePred(t, p, subID, "todos", 2*time.Second, func(f map[string]any) bool {
		todos, _ := f["todos"].([]any)
		return len(todos) == 1 && todos[0].(map[string]any)["content"] == "Keep active todo"
	})
	waitFramePred(t, p, subID, "tasks", 2*time.Second, nil)

	qBefore := h.queueCalls.Load()
	tBefore := h.tasksCalls.Load()

	// 150ms 内高频触发 20 次终端输出 wake：queue 不应被重调，tasks 应被 500ms 节流至 <= 2 次。
	for range 20 {
		_ = tm.Send([]byte("x"))
		time.Sleep(5 * time.Millisecond)
	}
	if qDelta := h.queueCalls.Load() - qBefore; qDelta != 0 {
		t.Fatalf("expected 0 extra SessionChatQueueWatch calls on plain wake, got %d", qDelta)
	}
	if tDelta := h.tasksCalls.Load() - tBefore; tDelta > 2 {
		t.Fatalf("expected SessionChatTasksWatch throttled (<=2 calls during burst), got %d", tDelta)
	}

	// 追加 45 条不含 TodoWrite 的工具消息：必须收到 appended，且绝不能下发清空 todos:[] 帧。
	var sb strings.Builder
	for i := 1; i <= 45; i++ {
		sb.WriteString(`{"type":"assistant","uuid":"step-`)
		sb.WriteString(string(rune('a' + i%26)))
		sb.WriteString(strings.Repeat("1", i%5+1))
		sb.WriteString(`","message":{"content":[{"type":"tool_use","id":"tu-`)
		sb.WriteString(strings.Repeat("z", i%4+1))
		sb.WriteString(`","name":"Read","input":{"file_path":"a.go"}}]}}` + "\n")
	}
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(sb.String())
	f.Close()

	sawAppended := false
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m, ok := p.nextWithin(subID, 400*time.Millisecond)
		if !ok {
			if sawAppended {
				break
			}
			continue
		}
		fr := result(t, m)
		if fr["type"] == "appended" {
			sawAppended = true
		}
		if fr["type"] == "todos" {
			t.Fatalf("long turn without TodoWrite unexpectedly cleared/changed todos: %+v", fr)
		}
	}
	if !sawAppended {
		t.Fatal("expected appended frame for 45 tool messages")
	}
}

// P1-8（手机侧限流）回归：session.chat.context 接入 acquireHostSlots(false)，单连接并发上限 2。
func TestChatContextEnforcesHostSlotConcurrencyLimit(t *testing.T) {
	entered := make(chan struct{}, 4)
	release := make(chan struct{})
	h := &chatExtrasFakeHost{
		contextFn: func(ctx context.Context, _ json.RawMessage) (rpc.SessionChatContextResult, error) {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return rpc.SessionChatContextResult{}, ctx.Err()
			}
			return rpc.SessionChatContextResult{Known: true, TotalTokens: 100, MaxTokens: 1000}, nil
		},
	}
	_, _, p := newExtrasPhone(t, h)
	p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1,
		"capabilities": []string{capChatExtras},
	}))

	id1 := p.call("session.chat.context", map[string]any{"terminal": "t_1"})
	id2 := p.call("session.chat.context", map[string]any{"terminal": "t_1"})
	<-entered
	<-entered

	// 第 3 个并发请求必须立即命中单连接上限返回 busy。
	id3 := p.call("session.chat.context", map[string]any{"terminal": "t_1"})
	res3 := p.next(id3)
	if res3["ok"] != false || res3["error"].(map[string]any)["code"] != "busy" {
		close(release)
		t.Fatalf("3rd concurrent session.chat.context = %+v, want busy", res3)
	}
	close(release)
	if p.next(id1)["ok"] != true || p.next(id2)["ok"] != true {
		t.Fatal("first two context requests should succeed")
	}
}

func TestChatExtrasRPCGatesBulkAndStrictTaskValidation(t *testing.T) {
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	h := &chatExtrasFakeHost{
		imageFn: func(_ context.Context, _ json.RawMessage) (rpc.SessionChatImageResult, error) {
			return rpc.SessionChatImageResult{Data: pngBuf.Bytes(), Mime: "image/png", Width: 8, Height: 8}, nil
		},
	}
	_, _, p := newExtrasPhone(t, h)

	// 1. 未声明能力时全部返回 method_not_found。
	for _, method := range []string{
		"session.chat.queue.enqueue",
		"session.chat.queue.remove",
		"session.chat.queue.sendNow",
		"session.chat.queue.resume",
		"session.chat.upload.begin",
		"session.chat.image",
		"session.chat.context",
		"task.show",
		"task.report.read",
	} {
		res := p.next(p.call(method, map[string]any{}))
		if res["ok"] != false || res["error"].(map[string]any)["code"] != "method_not_found" {
			t.Fatalf("%s without capability = %v, want method_not_found", method, res)
		}
	}

	// 2. 仅声明 posse.chatQueue.v1：队列与 session.chat.image 放行，context/task 仍返回 method_not_found。
	p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1,
		"capabilities": []string{capChatQueue},
	}))
	imgRes := result(t, p.next(p.call("session.chat.image", map[string]any{"handle": "h1", "terminal": "t_1"})))
	gotB64, _ := imgRes["content"].(string)
	decoded, err := base64.StdEncoding.DecodeString(gotB64)
	if err != nil || !bytes.Equal(decoded, pngBuf.Bytes()) || imgRes["mime"] != "image/png" {
		t.Fatalf("unexpected non-bulk image reply: %v (err=%v)", imgRes, err)
	}
	for _, method := range []string{"session.chat.context", "task.show", "task.report.read"} {
		res := p.next(p.call(method, map[string]any{"taskId": "k_1234abcd"}))
		if res["ok"] != false || res["error"].(map[string]any)["code"] != "method_not_found" {
			t.Fatalf("%s with only chatQueue = %v, want method_not_found", method, res)
		}
	}

	// 3. 声明 posse.chatExtras.v1 + posse.bulk.v1：验证 task.show / task.report.read 严格参数校验与 bulk 图片分块。
	p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1,
		"capabilities": []string{capChatQueue, capChatExtras, "posse.bulk.v1"},
	}))

	for _, bad := range []map[string]any{
		{"taskId": "k_1234abcd", "path": "/etc/passwd"},
		{"taskId": "../etc/passwd"},
		{"taskId": "k_1234ABCD"},
		{"taskId": "k_1234"},
		{"unknown": "x"},
	} {
		for _, method := range []string{"task.show", "task.report.read"} {
			res := p.next(p.call(method, bad))
			if res["ok"] != false || res["error"].(map[string]any)["code"] != "bad_params" {
				t.Fatalf("%s(%v) = %v, want bad_params", method, bad, res)
			}
		}
	}

	// P1-3：agent="queue" 必须被 ResolveChatTranscriptPath 拒绝，无法借 readSession 伪造句柄。
	spoof := p.next(p.call("nativeChat.readSession", map[string]any{
		"agent": "queue", "sessionId": "t_1:sid_1", "transcriptPath": "/tmp/fake.jsonl",
	}))
	if spoof["ok"] != false || spoof["error"].(map[string]any)["code"] != "permission_denied" {
		t.Fatalf("readSession with agent=queue = %+v, want permission_denied", spoof)
	}

	ts := result(t, p.next(p.call("task.show", map[string]any{"taskId": "k_1234abcd"})))
	if ts["id"] != "k_1234abcd" || ts["worktreeId"] != "p1::w1" || ts["hasReport"] != true {
		t.Fatalf("unexpected task.show: %+v", ts)
	}
	rep := result(t, p.next(p.call("task.report.read", map[string]any{"taskId": "k_1234abcd"})))
	if rep["content"] != "# Report\nOK" || rep["name"] != "report.md" {
		t.Fatalf("unexpected task.report.read: %+v", rep)
	}

	// 验证开启 posse.bulk.v1 后 session.chat.image 走二进制 blob 帧传输。
	bulkReply := result(t, p.next(p.call("session.chat.image", map[string]any{"handle": "h1", "terminal": "t_1"})))
	blobs, _ := bulkReply["blobs"].(map[string]any)
	if blobs == nil || blobs["content"] == nil {
		t.Fatalf("expected bulk blob for session.chat.image, got %+v", bulkReply)
	}

	// 验证 nativeChat.readSession 仅在声明 posse.chatExtras.v1 时为 image-ref 签发句柄。
	dir := t.TempDir()
	imgFile := filepath.Join(dir, "pic.png")
	if err := os.WriteFile(imgFile, pngBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(dir, "img.jsonl")
	line := `{"type":"user","uuid":"u-img","message":{"content":[{"type":"text","text":"see ` + imgFile + `"}]}}`
	writeLines(t, transcript, line)
	page := result(t, p.next(p.call("nativeChat.readSession", map[string]any{
		"agent": "claude", "sessionId": "sid-img", "transcriptPath": transcript, "limit": 10,
	})))
	msgs := page["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("readSession messages = %+v", page)
	}
	if h.signed == 0 {
		t.Fatalf("expected SignChatMessages to be called when posse.chatExtras.v1 is active")
	}
}

// R2-P1-1 回归：未落盘本人规范路径经 ResolveChatTranscriptPath 返回 ("", true) 时，
// nativeChat.readSession 返回 not_found（非 permission_denied），nativeChat.subscribe 返回 pending: true。
func TestNativeChatUncreatedCanonicalPathReturnsNotFoundAndPending(t *testing.T) {
	fakeHome := t.TempDir()
	ownPath := filepath.Join(fakeHome, ".claude", "projects", "p1", "sid-uncreated-r2p11.jsonl")
	h := &chatExtrasFakeHost{
		resolveFn: func(_ context.Context, agentName, sessionID, hintPath string) (string, bool) {
			if agent.NormalizeName(agentName) == "claude" && sessionID == "sid-uncreated-r2p11" && hintPath == ownPath {
				return "", true
			}
			return "", false
		},
	}
	_, _, p := newExtrasPhone(t, h)
	p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1,
		"capabilities": []string{capChatExtras},
	}))

	readRes := p.next(p.call("nativeChat.readSession", map[string]any{
		"agent": "claude", "sessionId": "sid-uncreated-r2p11", "transcriptPath": ownPath, "limit": 10,
	}))
	if readRes["ok"] != false || readRes["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("readSession for uncreated canonical path = %+v, want not_found", readRes)
	}

	subID := p.call("nativeChat.subscribe", map[string]any{
		"agent": "claude", "sessionId": "sid-uncreated-r2p11", "transcriptPath": ownPath,
		"capabilities": map[string]any{"transcriptPending": 1},
	})
	first := p.next(subID)
	if first["streaming"] != true {
		t.Fatalf("subscribe for uncreated canonical path = %+v, want pending stream frame", first)
	}
	data := result(t, first)
	if data["type"] != "snapshot" || data["pending"] != true {
		t.Fatalf("expected snapshot pending=true, got %+v", data)
	}

	// 跨会话/越界路径仍返回 permission_denied。
	badSub := p.next(p.call("nativeChat.subscribe", map[string]any{
		"agent": "claude", "sessionId": "sid-uncreated-r2p11", "transcriptPath": "/etc/passwd",
	}))
	if badSub["ok"] != false || badSub["error"].(map[string]any)["code"] != "permission_denied" {
		t.Fatalf("subscribe for foreign path = %+v, want permission_denied", badSub)
	}
}
