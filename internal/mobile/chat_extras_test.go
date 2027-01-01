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
	"testing"
	"time"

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
	tasks      ChatTasksState
	taskCh     chan struct{}
	todos      []history.TodoItem
	signed     int
	lastRPC    string
	lastDevice string
	lastParams json.RawMessage
	rpcFn      func(ctx context.Context, device, method string, params json.RawMessage) (any, error)
	imageFn    func(ctx context.Context, params json.RawMessage) (rpc.SessionChatImageResult, error)
	contextFn  func(ctx context.Context, params json.RawMessage) (rpc.SessionChatContextResult, error)
	taskShowFn func(ctx context.Context, taskID string) (TaskLookupResult, error)
	reportFn   func(ctx context.Context, taskID string) (TaskReportResult, error)
}

func (h *chatExtrasFakeHost) HostMeta() HostMeta { return h.meta }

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

func (h *chatExtrasFakeHost) setTodos(todos []history.TodoItem) {
	h.emu.Lock()
	h.todos = todos
	h.emu.Unlock()
}

func (h *chatExtrasFakeHost) SessionChatQueueWatch(terminalID string) (ChatQueueState, <-chan struct{}, bool) {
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
	if h.Terminal(terminalID) == nil {
		return ChatTasksState{Items: []ChatTaskItem{}}, nil, false
	}
	h.emu.Lock()
	defer h.emu.Unlock()
	if h.taskCh == nil {
		h.taskCh = make(chan struct{})
	}
	return h.tasks, h.taskCh, true
}

func (h *chatExtrasFakeHost) SessionChatTodos(_ context.Context, terminalID, _, _, _ string) ([]history.TodoItem, bool) {
	if h.Terminal(terminalID) == nil {
		return nil, false
	}
	h.emu.Lock()
	defer h.emu.Unlock()
	out := make([]history.TodoItem, len(h.todos))
	copy(out, h.todos)
	return out, true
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
	writeLines(t, transcript, claudeLine("m1", "hello"))

	h := &chatExtrasFakeHost{
		queue: ChatQueueState{
			Paused:      true,
			PauseReason: "stopped",
			PauseError:  "stopped by user",
			Items: []ChatQueueItem{{
				ID:          "q-1",
				Caption:     "next step",
				RawText:     "next step",
				CreatedAtMs: 1700000000000,
				Attachments: []ChatQueueAttachment{{Name: "shot.png", IsImage: true, ImageRef: "ref-q1"}},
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
		todos: []history.TodoItem{
			{Content: "Run tests", Status: "in_progress", ActiveForm: "Running tests"},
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
	// 期间主动修改队列与任务并等待一轮轮询，旧客户端不得收到任何 queue/tasks/todos 帧。
	h.setQueue(h.queue)
	h.setTasks(h.tasks)
	if extra, ok := legacyPhone.nextWithin(legacySub, 700*time.Millisecond); ok {
		t.Fatalf("legacy client unexpectedly received extra frame: %v", extra)
	}
	legacyPhone.next(legacyPhone.call("nativeChat.unsubscribe", map[string]any{"subscriptionId": "legacy"}))

	// 2. 新客户端声明 posse.chatQueue.v1 + posse.chatExtras.v1：接收 queue / tasks / todos，且队列变更即时唤醒。
	pairInfo, err := srv.Pair(false, "")
	if err != nil {
		t.Fatal(err)
	}
	p := dialPhone(t, srv, pairInfo)
	p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1,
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
			if f["paused"] != true || f["pauseReason"] != "stopped" || f["pauseError"] != "stopped by user" {
				t.Fatalf("unexpected queue frame: %+v", f)
			}
			items := f["items"].([]any)
			if len(items) != 1 {
				t.Fatalf("queue items = %+v", items)
			}
			it := items[0].(map[string]any)
			att := it["attachments"].([]any)[0].(map[string]any)
			if att["imageRef"] != "ref-q1" || att["path"] != nil {
				t.Fatalf("queue attachment leaked path or missing imageRef: %+v", att)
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

	// 验证任务变更即时唤醒。
	tStart := time.Now()
	h.setTasks(ChatTasksState{RunningCount: 0, Items: []ChatTaskItem{}})
	waitFramePred(t, p, subID, "tasks", time.Second, func(f map[string]any) bool {
		return f["runningCount"] == float64(0)
	})
	if elapsed := time.Since(tStart); elapsed > 400*time.Millisecond {
		t.Fatalf("tasks wakeup took %v, expected immediate wakeup", elapsed)
	}
}

func TestChatStreamExtrasBackgroundPauseAndForegroundCatchup(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "bg.jsonl")
	writeLines(t, transcript, claudeLine("m1", "initial"))

	h := &chatExtrasFakeHost{
		queue: ChatQueueState{Items: []ChatQueueItem{}},
		tasks: ChatTasksState{Items: []ChatTaskItem{}},
		todos: []history.TodoItem{},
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
	// 等首轮 4 帧（snapshot + queue + tasks + todos）全部就绪。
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
	h.setTodos([]history.TodoItem{{Content: "BG todo", Status: "in_progress"}})
	appendLine(t, transcript, claudeLine("m2", "during bg"))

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

	// 拒绝携带 path 参数、非法 taskId 或未知字段。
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
