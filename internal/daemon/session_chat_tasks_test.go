package daemon

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestBuildSessionChatTasksAntigravityCalibration(t *testing.T) {
	now := time.Now()
	oldStart := now.Add(-5 * time.Minute).UnixMilli()
	s := &session{
		agent:               "antigravity",
		agyStatuslineSeen:   true,
		agyStatuslineSID:    "sid-1",
		agyStatuslineAt:     now,
		agyTaskCount:        4,
		agyRunningSubagents: 1,
		agySubagents:        []antigravitySubagentInfo{{ID: "sub-1", Role: "Reviewer", Status: "running"}},
	}
	scanned := []history.ChatTask{
		{ID: "t1", Kind: "daemon", Status: "running", Command: "npm run dev", StartedAtMs: oldStart},
		{ID: "t2", Kind: "shell", Status: "completed", Command: "go test ./...", StartedAtMs: oldStart},
	}

	got := buildSessionChatTasks(s, "antigravity", "sid-1", scanned, nil)
	// statusLine 报告 4 个后台任务 + 1 个子代理：运行总数至少为 5，同时补齐 statusLine 中未落盘的子代理；已结束的历史命令不收录。
	if got.RunningCount != 5 {
		t.Fatalf("RunningCount = %d, want 5 (items=%+v)", got.RunningCount, got.Items)
	}
	if len(got.Items) != 2 {
		t.Fatalf("Items = %d, want 2 running only: %+v", len(got.Items), got.Items)
	}

	// statusLine 清零后且超出防抖窗口，残留 running 项应收口并清空列表，避免已结束任务挂屏。
	s.mu.Lock()
	s.agyTaskCount = 0
	s.agyRunningSubagents = 0
	s.agySubagents = []antigravitySubagentInfo{{ID: "sub-1", Role: "Reviewer", Status: "completed"}}
	s.agyStatuslineAt = now.Add(time.Second)
	s.mu.Unlock()

	cleared := buildSessionChatTasks(s, "antigravity", "sid-1", scanned, nil)
	if cleared.RunningCount != 0 || len(cleared.Items) != 0 {
		t.Fatalf("after clear want empty state, got RunningCount=%d items=%+v", cleared.RunningCount, cleared.Items)
	}

	// /tasks 手动杀掉部分任务后 agyTaskCount 从 2 降到 1：收口最旧多余任务，不让陈旧日志顶高 RunningCount。
	s.mu.Lock()
	s.agyTaskCount = 1
	s.agyRunningSubagents = 0
	s.agySubagents = nil
	s.agyStatuslineAt = now.Add(2 * time.Second)
	s.mu.Unlock()
	partialScanned := []history.ChatTask{
		{ID: "old-killed", Kind: "daemon", Status: "running", Command: "npm run preview", StartedAtMs: now.Add(-10 * time.Minute).UnixMilli()},
		{ID: "still-live", Kind: "daemon", Status: "running", Command: "npm run dev", StartedAtMs: now.Add(-2 * time.Minute).UnixMilli()},
	}
	partial := buildSessionChatTasks(s, "antigravity", "sid-1", partialScanned, nil)
	if partial.RunningCount != 1 || len(partial.Items) != 1 || partial.Items[0].ID != "still-live" {
		t.Fatalf("partial /tasks kill should keep only 1 live task, got %+v", partial)
	}
}

func TestBuildSessionChatTasksClaudeHookSnapshot(t *testing.T) {
	payload := json.RawMessage(`{
		"session_id": "cs-1",
		"background_tasks": [
			{"id": "bg-1", "type": "shell", "status": "running", "command": "vite --port 5173"},
			{"id": "sub-1", "type": "subagent", "status": "running", "description": "Explore auth"}
		],
		"session_crons": [
			{"id": "c1", "cron": "*/5 * * * *", "prompt": "Check build"}
		]
	}`)
	tasks, ok := agent.ExtractBackgroundTasks("claude", "Stop", payload)
	if !ok || len(tasks) != 3 {
		t.Fatalf("ExtractBackgroundTasks = (%+v, %v), want 3", tasks, ok)
	}

	now := time.Now()
	s := &session{
		agent:             "claude",
		claudeBGTasksSeen: true,
		claudeBGTasksSID:  "cs-1",
		claudeBGTasksAt:   now,
		claudeBGTasks:     tasks,
	}
	scanned := []history.ChatTask{
		{ID: "bg-1", Kind: "shell", Status: "running", Command: "npm run dev", StartedAtMs: now.Add(-2 * time.Minute).UnixMilli()},
		{ID: "bg-stale", Kind: "shell", Status: "running", Command: "old server", StartedAtMs: now.Add(-10 * time.Minute).UnixMilli()},
	}
	got := buildSessionChatTasks(s, "claude", "cs-1", scanned, nil)
	if got.RunningCount != 3 || len(got.Items) != 3 {
		t.Fatalf("RunningCount=%d len=%d, want 3 running only (items=%+v)", got.RunningCount, len(got.Items), got.Items)
	}
	byID := map[string]string{}
	for _, it := range got.Items {
		byID[it.ID] = it.Status
	}
	if _, exists := byID["bg-stale"]; exists {
		t.Fatalf("stale stopped task must be excluded from live /tasks items: %+v", got.Items)
	}
	if byID["cron:c1"] != "running" || byID["sub-1"] != "running" || byID["bg-1"] != "running" {
		t.Fatalf("unexpected task statuses: %+v", byID)
	}
}

func TestSessionChatSubscribeStreamsBackgroundTasks(t *testing.T) {
	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "antigravity", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	tpath := filepath.Join(t.TempDir(), "transcript.jsonl")
	initial := "" +
		`{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-12-31T13:33:00Z","content":"start dev servers"}` + "\n" +
		`{"step_index":2,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"2026-12-31T13:33:01Z","tool_calls":[{"name":"run_command","args":{"CommandLine":"\"npm run dev -- --force\"","IsDaemon":"true"}}]}` + "\n" +
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"2026-12-31T13:33:01Z","content":"Tool is running as a background task with task id: sid-live/task-3\nTask Description: npm run dev -- --force"}` + "\n"
	if err := os.WriteFile(tpath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{
		Status:         agent.StatusIdle,
		BackgroundWait: true,
		SessionID:      "sid-live",
		TranscriptPath: tpath,
	})

	sock, desk := startSessionChatServer(t, d)
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(8 * time.Second))

	req, _ := json.Marshal(map[string]any{
		"method": "session.chat.subscribe",
		"params": rpc.SessionChatSubscribeParams{
			Terminal:  s.ID,
			SessionID: "sid-live",
			Desktop:   &desk,
		},
	})
	if _, err := conn.Write(append(req, '\n')); err != nil {
		t.Fatal(err)
	}

	rd := bufio.NewReader(conn)
	if _, err := rd.ReadBytes('\n'); err != nil {
		t.Fatalf("read subscribe init: %v", err)
	}

	readTaskFrame := func(wantRunning int) rpc.SessionChatTasksState {
		t.Helper()
		for {
			line, err := rd.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read frame waiting for running=%d: %v", wantRunning, err)
			}
			var f rpc.SessionChatFrame
			if json.Unmarshal(line, &f) != nil {
				continue
			}
			if f.Type == rpc.ChatFrameTasks && f.Tasks != nil && f.Tasks.RunningCount == wantRunning {
				return *f.Tasks
			}
		}
	}

	got1 := readTaskFrame(1)
	if len(got1.Items) != 1 || got1.Items[0].Kind != "daemon" || got1.Items[0].Command != "npm run dev -- --force" {
		t.Fatalf("unexpected initial tasks frame: %+v", got1)
	}

	// 追加任务结束系统消息，订阅流应推送更新后的 tasks 帧（RunningCount=0, Status=completed）。
	f, err := os.OpenFile(tpath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"step_index":4,"type":"SYSTEM_MESSAGE","source":"SYSTEM","status":"DONE","created_at":"2026-12-31T13:34:00Z","content":"Task id \"sid-live/task-3\" finished with result:\nCommand exited with code 0."}` + "\n")
	_ = f.Close()

	got2 := readTaskFrame(0)
	if len(got2.Items) != 0 {
		t.Fatalf("expected empty items once all tasks complete, got: %+v", got2)
	}
}

func TestBuildSessionChatTasksReviewRegressions(t *testing.T) {
	now := time.Now()

	// 1. P1-2 & P1-3: Claude CronCreate(裸 id="c1") 与 session_crons("cron:c1") 合并为同一条；旧 running 快照不复活日志已终态任务。
	sClaude := &session{
		agent:             "claude",
		claudeBGTasksSeen: true,
		claudeBGTasksSID:  "cs-reg",
		claudeBGTasksAt:   now.Add(-30 * time.Second),
		claudeBGTasks: []agent.BackgroundTask{
			{ID: "cron:c1", Type: "cron", Status: "running", Command: "*/5 * * * * · ping"},
			{ID: "bg-done", Type: "shell", Status: "running", Command: "go test ./..."},
		},
	}
	scannedClaude := []history.ChatTask{
		{ID: "c1", Kind: "cron", Status: "running", Command: "*/5 * * * * · ping", StartedAtMs: now.Add(-2 * time.Minute).UnixMilli()},
		{ID: "bg-done", Kind: "shell", Status: "completed", Command: "go test ./...", StartedAtMs: now.Add(-2 * time.Minute).UnixMilli(), EndedAtMs: now.UnixMilli()},
	}
	gotClaude := buildSessionChatTasks(sClaude, "claude", "cs-reg", scannedClaude, nil)
	if gotClaude.RunningCount != 1 || len(gotClaude.Items) != 1 || gotClaude.Items[0].ID != "c1" || gotClaude.Items[0].Status != "running" {
		t.Fatalf("expected only live cron c1 (completed bg-done must not be resurrected or listed), got %+v", gotClaude)
	}

	// 2. P1-5: sid 为空时不吞入非空旧会话快照。
	emptySID := buildSessionChatTasks(sClaude, "claude", "", nil, nil)
	if emptySID.RunningCount != 0 || len(emptySID.Items) != 0 {
		t.Fatalf("empty sid swallowed non-empty session snapshot: %+v", emptySID)
	}

	// 3. P1-3: Antigravity 旧清零 statusLine（agyAt < StartedAtMs）即使 idleNoBG 也不误杀刚启动的新任务。
	sAgy := &session{
		agent:               "antigravity",
		agyStatuslineSeen:   true,
		agyStatuslineSID:    "sid-new",
		agyStatuslineAt:     now.Add(-5 * time.Second),
		agyTaskCount:        0,
		agyRunningSubagents: 0,
	}
	freshTask := []history.ChatTask{
		{ID: "conv/task-fresh", Kind: "shell", Status: "running", Command: "go build ./...", StartedAtMs: now.UnixMilli()},
	}
	gotAgy := buildSessionChatTasks(sAgy, "antigravity", "sid-new", freshTask, nil)
	if gotAgy.RunningCount != 1 || len(gotAgy.Items) != 1 || gotAgy.Items[0].Status != "running" {
		t.Fatalf("stale zero statusLine killed newly started task: %+v", gotAgy)
	}

	// 3.5 合并本终端派发且仍在运行的 posse task worker（已结束的不收录），并附带目标终端 ID。
	gotWithWorkers := buildSessionChatTasks(sAgy, "antigravity", "sid-new", freshTask, []store.Task{
		{ID: "k_run1", Title: "审查 iOS 方案", Agent: "antigravity", Model: "carbon", Worker: "t_worker_1", Status: store.TaskRunning, CreatedAt: now},
		{ID: "k_done", Title: "已完成任务", Agent: "claude", Worker: "t_worker_2", Status: store.TaskDone, CreatedAt: now.Add(-time.Minute)},
	})
	if gotWithWorkers.RunningCount != 2 || len(gotWithWorkers.Items) != 2 {
		t.Fatalf("expected 1 fresh task + 1 running worker, got %+v", gotWithWorkers)
	}
	foundWorker := false
	for _, it := range gotWithWorkers.Items {
		if it.Kind == "worker" {
			foundWorker = true
			if it.ID != "worker:k_run1" || it.TerminalID != "t_worker_1" || it.Command != "antigravity · carbon · 审查 iOS 方案" {
				t.Fatalf("unexpected worker task item: %+v", it)
			}
		}
	}
	if !foundWorker {
		t.Fatalf("missing merged posse task worker in %+v", gotWithWorkers.Items)
	}

	// 4. P1-6: From > 0 续订空任务会话必须下发首个空 tasks 帧清掉客户端旧缓存。
	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	st, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "antigravity", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{st}, time.Second) })
	tpath := filepath.Join(t.TempDir(), "empty.jsonl")
	content := `{"step_index":1,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"2026-12-31T13:33:00Z","content":"hi"}` + "\n"
	if err := os.WriteFile(tpath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	d.setAgent(st, host.AgentState{Status: agent.StatusIdle, SessionID: "sid-empty", TranscriptPath: tpath})
	sock, desk := startSessionChatServer(t, d)
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	req, _ := json.Marshal(map[string]any{
		"method": "session.chat.subscribe",
		"params": rpc.SessionChatSubscribeParams{
			Terminal:  st.ID,
			SessionID: "sid-empty",
			From:      int64(len(content)),
			Desktop:   &desk,
		},
	})
	if _, err := conn.Write(append(req, '\n')); err != nil {
		t.Fatal(err)
	}
	rd := bufio.NewReader(conn)
	_, _ = rd.ReadBytes('\n') // init
	gotEmptyFrame := false
	for range 8 {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			t.Fatalf("waiting for empty tasks frame on From>0 reconnect: %v", err)
		}
		var f rpc.SessionChatFrame
		if json.Unmarshal(line, &f) == nil && f.Type == rpc.ChatFrameTasks && f.Tasks != nil {
			if f.Tasks.RunningCount == 0 && len(f.Tasks.Items) == 0 {
				gotEmptyFrame = true
				break
			}
		}
	}
	if !gotEmptyFrame {
		t.Fatal("expected initial empty tasks frame on From>0 reconnect")
	}
}
