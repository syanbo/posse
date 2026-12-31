package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestSessionChatTasksMultiLevelBFSAndCycleGuard(t *testing.T) {
	d, w := newTestDaemon(t)
	now := time.Now()
	recentEnd := now.Add(-2 * time.Minute)
	oldEnd := now.Add(-15 * time.Minute)

	addT := func(tk store.Task, endAt *time.Time) {
		t.Helper()
		if err := d.store.AddTask(tk); err != nil {
			t.Fatal(err)
		}
		if endAt != nil {
			if ok, err := d.store.FinishTask(tk.ID, tk.Status, tk.Summary, tk.Report, *endAt); err != nil || !ok {
				// 初始若非 running，直接更新
				t.Fatalf("FinishTask %s: ok=%v err=%v", tk.ID, ok, err)
			}
		}
	}

	// 树结构：
	// t_root
	//  ├─ k_l0_run (worker: t_l0, running)
	//  │   └─ k_l1_run (worker: t_l1, running)
	//  │       ├─ k_l2_done (worker: t_l2, done 2m ago, summary+report)
	//  │       │   └─ k_l3_run (worker: t_l3, running)
	//  │       │       └─ k_l4_too_deep (worker: t_l4, running) -> 超出深度上限 4，不应出现
	//  │       └─ k_l2_cycle (worker: t_root, running) -> 指向根防环
	//  ├─ k_l0_done_recent (worker: t_done1, done 2m ago)
	//  └─ k_l0_done_old (worker: t_done2, done 15m ago) -> 超出 10 分钟窗口，不应出现
	addT(store.Task{ID: "k_l0_run", Title: "Level 0 Run", Spec: "s", Coordinator: "t_root", WorkspaceID: w.ID, Worker: "t_l0", Agent: "claude", Status: store.TaskRunning, CreatedAt: now.Add(-5 * time.Minute)}, nil)
	addT(store.Task{ID: "k_l1_run", Title: "Level 1 Run", Spec: "s", Coordinator: "t_l0", WorkspaceID: w.ID, Worker: "t_l1", Agent: "codex", Status: store.TaskRunning, CreatedAt: now.Add(-4 * time.Minute)}, nil)
	addT(store.Task{ID: "k_l2_done", Title: "Level 2 Done", Spec: "s", Coordinator: "t_l1", WorkspaceID: w.ID, Worker: "t_l2", Agent: "grok", Status: store.TaskRunning, CreatedAt: now.Add(-3 * time.Minute)}, nil)
	if _, err := d.store.FinishTask("k_l2_done", store.TaskDone, "l2 summary", "/tmp/l2-report.md", recentEnd); err != nil {
		t.Fatal(err)
	}
	addT(store.Task{ID: "k_l3_run", Title: "Level 3 Run", Spec: "s", Coordinator: "t_l2", WorkspaceID: w.ID, Worker: "t_l3", Agent: "claude", Status: store.TaskRunning, CreatedAt: now.Add(-2 * time.Minute)}, nil)
	addT(store.Task{ID: "k_l4_too_deep", Title: "Level 4 Cut", Spec: "s", Coordinator: "t_l3", WorkspaceID: w.ID, Worker: "t_l4", Agent: "claude", Status: store.TaskRunning, CreatedAt: now.Add(-1 * time.Minute)}, nil)
	addT(store.Task{ID: "k_l2_cycle", Title: "Cycle Back To Root", Spec: "s", Coordinator: "t_l1", WorkspaceID: w.ID, Worker: "t_root", Agent: "claude", Status: store.TaskRunning, CreatedAt: now.Add(-2 * time.Minute)}, nil)
	addT(store.Task{ID: "k_l0_done_recent", Title: "Recent Failed", Spec: "s", Coordinator: "t_root", WorkspaceID: w.ID, Worker: "t_done1", Agent: "codex", Status: store.TaskRunning, CreatedAt: now.Add(-6 * time.Minute)}, nil)
	if _, err := d.store.FinishTask("k_l0_done_recent", store.TaskFailed, "boom", "", recentEnd); err != nil {
		t.Fatal(err)
	}
	addT(store.Task{ID: "k_l0_done_old", Title: "Old Done", Spec: "s", Coordinator: "t_root", WorkspaceID: w.ID, Worker: "t_done2", Agent: "codex", Status: store.TaskRunning, CreatedAt: now.Add(-20 * time.Minute)}, nil)
	if _, err := d.store.FinishTask("k_l0_done_old", store.TaskDone, "old", "", oldEnd); err != nil {
		t.Fatal(err)
	}

	nodes := d.collectWorkerTaskTree(context.Background(), "t_root", nil, now)
	st := buildSessionChatTasksTree(nil, "", "", nil, nodes, now)

	// 运行中任务数应为 4：k_l0_run、k_l1_run、k_l3_run、k_l2_cycle（不含 2 条终态任务）
	if st.RunningCount != 4 {
		t.Fatalf("RunningCount = %d, want 4 (items=%+v)", st.RunningCount, st.Items)
	}
	byID := map[string]rpc.SessionChatTask{}
	indexByID := map[string]int{}
	for i, it := range st.Items {
		byID[it.ID] = it
		indexByID[it.ID] = i
	}
	if _, exists := byID["worker:k_l4_too_deep"]; exists {
		t.Fatalf("depth-4 task must be excluded by max depth 4: %+v", st.Items)
	}
	if _, exists := byID["worker:k_l0_done_old"]; exists {
		t.Fatalf("15m-old done task must be excluded by 10m window: %+v", st.Items)
	}
	l0 := byID["worker:k_l0_run"]
	l1 := byID["worker:k_l1_run"]
	l2 := byID["worker:k_l2_done"]
	l3 := byID["worker:k_l3_run"]
	if l0.Depth != 0 || l0.ParentID != "" {
		t.Fatalf("bad l0: %+v", l0)
	}
	if l1.Depth != 1 || l1.ParentID != "worker:k_l0_run" || l1.Agent != "codex" {
		t.Fatalf("bad l1: %+v", l1)
	}
	if l2.Depth != 2 || l2.ParentID != "worker:k_l1_run" || l2.Status != "completed" || l2.Summary != "l2 summary" || l2.Report != "/tmp/l2-report.md" {
		t.Fatalf("bad l2: %+v", l2)
	}
	if l3.Depth != 3 || l3.ParentID != "worker:k_l2_done" {
		t.Fatalf("bad l3: %+v", l3)
	}
	// 前序树序保证父节点总在子节点之前
	if !(indexByID["worker:k_l0_run"] < indexByID["worker:k_l1_run"] &&
		indexByID["worker:k_l1_run"] < indexByID["worker:k_l2_done"] &&
		indexByID["worker:k_l2_done"] < indexByID["worker:k_l3_run"]) {
		t.Fatalf("tree pre-order violated: %+v", indexByID)
	}
	if rec := byID["worker:k_l0_done_recent"]; rec.Status != "failed" || rec.Summary != "boom" {
		t.Fatalf("recent failed worker missing or wrong: %+v", rec)
	}
}

func TestSessionChatTasksOriginFallbackAfterWorkerReclaim(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	m := addMember(t, d, disc, "Bot", "claude")
	// 确认主机器人无存活 worker（模拟空闲回收后 m.Worker == ""）
	if m.Worker != "" {
		t.Fatalf("expected empty worker on fresh member, got %q", m.Worker)
	}

	now := time.Now()
	// 两个托管子任务挂在已回收的旧终端 t_old_bot 下，但通过 task_origins 绑定到 (disc.Key, m.ID)
	if err := d.store.AddTaskWithOrigin(store.Task{
		ID: "k_orig_run", Title: "Running Origin", Spec: "s", Coordinator: "t_old_bot",
		WorkspaceID: w.ID, Worker: "t_sub_1", Agent: "claude", Status: store.TaskRunning, CreatedAt: now.Add(-2 * time.Minute),
	}, &store.TaskOrigin{DiscussionKey: disc.Key, MemberID: m.ID, CreatedAt: now.Add(-2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	// 二级子任务由 t_sub_1 派出
	if err := d.store.AddTask(store.Task{
		ID: "k_orig_child", Title: "Child of Origin", Spec: "s", Coordinator: "t_sub_1",
		WorkspaceID: w.ID, Worker: "t_sub_2", Agent: "codex", Status: store.TaskRunning, CreatedAt: now.Add(-1 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	// 最近 3 分钟刚结束的托管子任务也应可见
	if err := d.store.AddTaskWithOrigin(store.Task{
		ID: "k_orig_done", Title: "Recent Done Origin", Spec: "s", Coordinator: "t_old_bot",
		WorkspaceID: w.ID, Worker: "t_sub_3", Agent: "grok", Status: store.TaskRunning, CreatedAt: now.Add(-5 * time.Minute),
	}, &store.TaskOrigin{DiscussionKey: disc.Key, MemberID: m.ID, CreatedAt: now.Add(-5 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.FinishTask("k_orig_done", store.TaskDone, "finished ok", "", now.Add(-3*time.Minute)); err != nil {
		t.Fatal(err)
	}

	// 即使 since == disc.Rev（增量轮询 v.Members == []），顶层 MemberTasks 仍应完整返回多级托管子任务树
	curDisc, _ := d.store.Discussion(disc.Key)
	view := call(t, d.discShow, map[string]any{"discussion": disc.Key, "since": curDisc.Rev}).(discView)
	if !view.Delta || len(view.Members) != 0 {
		t.Fatalf("expected delta view with empty Members, got delta=%v members=%d", view.Delta, len(view.Members))
	}
	mt, ok := view.MemberTasks[m.ID]
	if !ok {
		t.Fatalf("expected MemberTasks[%s] even after worker reclaim, got %+v", m.ID, view.MemberTasks)
	}
	if mt.RunningCount != 2 || len(mt.Items) != 3 {
		t.Fatalf("expected RunningCount=2 and 3 items (2 running + 1 recent done), got %+v", mt)
	}
	foundChild := false
	for _, it := range mt.Items {
		if it.ID == "worker:k_orig_child" && it.Depth == 1 && it.ParentID == "worker:k_orig_run" {
			foundChild = true
		}
	}
	if !foundChild {
		t.Fatalf("missing depth-1 child under origin task: %+v", mt.Items)
	}
}

func TestSessionChatTasksConcurrentScanNoRace(t *testing.T) {
	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	tpath := filepath.Join(t.TempDir(), "claude.jsonl")
	initLine := `{"type":"assistant","timestamp":"2026-12-31T10:00:00Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":5000,"output_tokens":500},"content":[{"type":"tool_use","id":"tu_1","name":"TodoWrite","input":{"todos":[{"content":"step 1","status":"in_progress"}]}},{"type":"tool_use","id":"tu_bg","name":"Bash","input":{"command":"sleep 30","run_in_background":true}}]}}` + "\n" +
		`{"type":"user","timestamp":"2026-12-31T10:00:01Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_bg","content":"task_id: bg_race_1"}]}}` + "\n"
	if err := os.WriteFile(tpath, []byte(initLine), 0o600); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, SessionID: "sid-race", TranscriptPath: tpath})

	m := store.Member{ID: "mb_race", Agent: "claude", Worker: s.ID}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 20 {
				_ = d.sessionChatTasks(context.Background(), s)
				_ = d.sessionChatTodos(context.Background(), s)
				_ = d.memberContextBrief(context.Background(), m, s)
				if j%5 == 0 {
					d.setAgent(s, host.AgentState{Status: agent.StatusWorking, SessionID: "sid-race", TranscriptPath: tpath, At: time.Now()})
				}
				_ = id
			}
		}(i)
	}
	wg.Wait()

	gotTasks := d.sessionChatTasks(context.Background(), s)
	if gotTasks.RunningCount != 1 {
		t.Fatalf("expected 1 running bg task after concurrent scans, got %+v", gotTasks)
	}
	gotTodos := d.sessionChatTodos(context.Background(), s)
	if len(gotTodos) != 1 || gotTodos[0].Content != "step 1" {
		t.Fatalf("expected 1 todo after concurrent scans, got %+v", gotTodos)
	}
	gotCtx := d.memberContextBrief(context.Background(), m, s)
	if gotCtx == nil || !gotCtx.Known || gotCtx.Used <= 0 {
		t.Fatalf("expected known context brief, got %+v", gotCtx)
	}
}

func TestDiscShowDeltaFieldsPermInfoOfflineContextAndTaskShow(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	d.disc.settle = 0
	mLive := addMember(t, d, disc, "LiveBot", "claude")
	mOffline := addMember(t, d, disc, "OfflineBot", "claude")

	// 为离线机器人写入原生会话日志文件与 NativeTranscriptPath（模拟空闲回收后 worker="" 的状态）
	offPath := filepath.Join(t.TempDir(), "offline-claude.jsonl")
	offJSONL := `{"type":"assistant","timestamp":"2026-12-31T10:00:00Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":12000,"cache_read_input_tokens":8000,"output_tokens":1000},"content":[{"type":"text","text":"hello"}]}}` + "\n"
	if err := os.WriteFile(offPath, []byte(offJSONL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.store.UpdateMemberNativeSession(mOffline.ID, "claude", "sid-off-1", offPath, w.Path); err != nil {
		t.Fatal(err)
	}

	// 启动 mLive 进入运行中并绑定带 Todo + usage 的会话日志
	p1 := postTo(t, d, disc, "work on it", mLive.ID, "live-1")
	x1 := waitExec(t, d, p1.Execution.ID, store.ExecRunning)
	livePath := filepath.Join(t.TempDir(), "live-claude.jsonl")
	liveJSONL := `{"type":"assistant","timestamp":"2026-12-31T10:01:00Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":25000,"output_tokens":2000},"content":[{"type":"tool_use","id":"tu_todo","name":"TodoWrite","input":{"todos":[{"content":"check discView","status":"in_progress"}]}}]}}` + "\n"
	if err := os.WriteFile(livePath, []byte(liveJSONL), 0o600); err != nil {
		t.Fatal(err)
	}
	liveSess := d.liveSession(x1.Worker)
	d.setAgent(liveSess, host.AgentState{Status: agent.StatusWorking, SessionID: "sid-live-1", TranscriptPath: livePath})

	// 入队一条预发送草稿
	call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     mLive.ID,
		"body":       "queued next",
	})

	// 挂起一条权限请求，验证 discPermInfo 透出 AllowRoundEligible 与 BlockedSegments
	d.perms.mu.Lock()
	if d.perms.waits == nil {
		d.perms.waits = map[string]*permWaiter{}
	}
	d.perms.waits["perm_test_1"] = &permWaiter{
		req: PermRequest{
			ID:                 "perm_test_1",
			TerminalID:         x1.Worker,
			ExecID:             x1.ID,
			Agent:              "claude",
			Tool:               "Bash",
			Summary:            "git push origin main",
			FullCommand:        "git status && git push origin main",
			BlockedSegments:    []string{"git push origin main"},
			AllowRoundEligible: true,
			RoundDangerous:     false,
			CreatedAt:          time.Now(),
		},
		ch:           make(chan permOutcome, 1),
		isDiscussion: true,
	}
	d.perms.mu.Unlock()
	t.Cleanup(func() { d.perms.CancelTerminal(x1.Worker) })

	// 增量轮询 since == curDisc.Rev（v.Delta == true 且 v.Members == []）
	curDisc, _ := d.store.Discussion(disc.Key)
	view := call(t, d.discShow, map[string]any{"discussion": disc.Key, "since": curDisc.Rev}).(discView)
	if !view.Delta || len(view.Members) != 0 {
		t.Fatalf("expected delta response with empty Members, got delta=%v members=%d", view.Delta, len(view.Members))
	}
	if len(view.QueuedDrafts) != 1 || view.QueuedDrafts[0].Body != "queued next" {
		t.Fatalf("delta view missing top-level QueuedDrafts: %+v", view.QueuedDrafts)
	}
	if todos := view.MemberTodos[mLive.ID]; len(todos) != 1 || todos[0].Content != "check discView" {
		t.Fatalf("delta view missing top-level MemberTodos: %+v", view.MemberTodos)
	}
	if lc := view.MemberContext[mLive.ID]; !lc.Known || lc.Used != 25000 || lc.Model != "claude-sonnet-4-6" {
		t.Fatalf("delta view missing live MemberContext: %+v", view.MemberContext)
	}
	if oc := view.MemberContext[mOffline.ID]; !oc.Known || oc.Used != 20000 || oc.SessionID != "sid-off-1" {
		t.Fatalf("delta view missing offline MemberContext fallback: %+v", view.MemberContext)
	}
	if len(view.Permissions) != 1 || !view.Permissions[0].AllowRoundEligible || len(view.Permissions[0].BlockedSegments) != 1 || view.Permissions[0].BlockedSegments[0] != "git push origin main" {
		t.Fatalf("discPermInfo missing AllowRoundEligible or BlockedSegments: %+v", view.Permissions)
	}

	// 验证 session.chat.context 在无存活 terminal 时按 discussion + member 回退解析 NativeTranscriptPath
	rawCtx, _ := json.Marshal(rpc.SessionChatContextParams{Discussion: disc.Key, Member: mOffline.ID})
	ctxResAny, err := d.sessionChatContext(context.Background(), rawCtx)
	if err != nil {
		t.Fatalf("sessionChatContext offline fallback: %v", err)
	}
	ctxRes := ctxResAny.(rpc.SessionChatContextResult)
	if !ctxRes.Known || ctxRes.TotalTokens != 20000 || ctxRes.SessionID != "sid-off-1" || len(ctxRes.Categories) == 0 {
		t.Fatalf("unexpected offline session.chat.context result: %+v", ctxRes)
	}

	// 验证 task.show 返回存活终端的 nativeSessionId 与 transcriptPath
	showLive := call(t, d.taskShow, map[string]any{"task": x1.TaskID}).(taskInfo)
	if showLive.NativeSessionID != "sid-live-1" || showLive.TranscriptPath != livePath {
		t.Fatalf("task.show(live) = (sid=%q path=%q), want (%q, %q)", showLive.NativeSessionID, showLive.TranscriptPath, "sid-live-1", livePath)
	}

	// 模拟任务结束且 worker 终端已关闭，但原生锚点已落盘在 disc_members/terminals/disc_exec_trace：task.show 仍返回 nativeSessionId 与 transcriptPath
	if err := d.store.UpdateMemberNativeSession(mLive.ID, "claude", "sid-live-1", livePath, w.Path); err != nil {
		t.Fatal(err)
	}
	d.closeSession(liveSess, time.Second)
	showEnded := call(t, d.taskShow, map[string]any{"task": x1.TaskID}).(taskInfo)
	if showEnded.NativeSessionID != "sid-live-1" || showEnded.TranscriptPath != livePath {
		t.Fatalf("task.show(ended) = (sid=%q path=%q), want (%q, %q)", showEnded.NativeSessionID, showEnded.TranscriptPath, "sid-live-1", livePath)
	}
	_ = fmt.Sprint(showEnded.ID)
}

// TestSessionChatTasksCacheInvalidatesOnTranscriptChangeWithoutPTYOutput 覆盖 P1-7：
// 在 750ms TTL 内且 PTY LastOutput 未变化时，只要转录文件 Size/ModTime 发生变化，
// sessionChatTasks、sessionChatTodos 与 memberContextBrief 均须立即失效缓存读到最新状态。
func TestSessionChatTasksCacheInvalidatesOnTranscriptChangeWithoutPTYOutput(t *testing.T) {
	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	tpath := filepath.Join(t.TempDir(), "stamp-cache.jsonl")
	line1 := `{"type":"assistant","timestamp":"2026-12-31T10:00:00Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":10000,"output_tokens":100},"content":[{"type":"tool_use","id":"tu_t1","name":"TodoWrite","input":{"todos":[{"content":"old todo","status":"in_progress"}]}}]}}` + "\n"
	if err := os.WriteFile(tpath, []byte(line1), 0o600); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, SessionID: "sid-stamp", TranscriptPath: tpath})
	m := store.Member{ID: "mb_stamp", Agent: "claude", Worker: s.ID}

	// 1. 预热三处 750ms 缓存
	if got := d.sessionChatTasks(context.Background(), s); got.RunningCount != 0 {
		t.Fatalf("initial RunningCount = %d, want 0", got.RunningCount)
	}
	if todos := d.sessionChatTodos(context.Background(), s); len(todos) != 1 || todos[0].Content != "old todo" {
		t.Fatalf("initial todos = %+v", todos)
	}
	if ctxB := d.memberContextBrief(context.Background(), m, s); ctxB == nil || ctxB.Used != 10000 {
		t.Fatalf("initial context brief = %+v, want Used=10000", ctxB)
	}
	lastOutBefore := s.LastOutput()

	// 2. 不向 PTY 写任何输出，立即（<50ms）追加新任务、新 Todo 与新 usage 到转录文件
	line2 := `{"type":"assistant","timestamp":"2026-12-31T10:00:02Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":30000,"output_tokens":200},"content":[{"type":"tool_use","id":"tu_t2","name":"TodoWrite","input":{"todos":[{"content":"new todo","status":"in_progress"}]}},{"type":"tool_use","id":"tu_bg2","name":"Bash","input":{"command":"sleep 60","run_in_background":true}}]}}` + "\n" +
		`{"type":"user","timestamp":"2026-12-31T10:00:03Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_bg2","content":"task_id: bg_fresh_1"}]}}` + "\n"
	f, err := os.OpenFile(tpath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(line2); err != nil {
		f.Close()
		t.Fatal(err)
	}
	_ = f.Close()

	if !s.LastOutput().Equal(lastOutBefore) {
		t.Fatalf("expected PTY LastOutput unchanged during test")
	}

	// 3. 仍在 750ms TTL 内再次调用三者，必须立即看到最新文件变更
	if got := d.sessionChatTasks(context.Background(), s); got.RunningCount != 1 {
		t.Fatalf("fresh RunningCount = %d, want 1 (items=%+v)", got.RunningCount, got.Items)
	}
	if todos := d.sessionChatTodos(context.Background(), s); len(todos) != 1 || todos[0].Content != "new todo" {
		t.Fatalf("fresh todos = %+v, want 'new todo'", todos)
	}
	if ctxB := d.memberContextBrief(context.Background(), m, s); ctxB == nil || ctxB.Used != 30000 {
		t.Fatalf("fresh context brief = %+v, want Used=30000", ctxB)
	}
}

// TestSessionChatContextOfflineClaudeDoesNotSpawnCLI 覆盖 P1-8：
// 离线 Claude 成员（m.Worker == ""）调用 session.chat.context 时绝不拉起 claude -p --resume 子进程，直接走磁盘只读解析。
func TestSessionChatContextOfflineClaudeDoesNotSpawnCLI(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	mOffline := addMember(t, d, disc, "OfflineClaude", "claude")

	tmpDir := t.TempDir()
	marker := filepath.Join(tmpDir, "claude-was-spawned")
	binDir := filepath.Join(tmpDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeClaude := filepath.Join(binDir, "claude")
	script := fmt.Sprintf("#!/bin/sh\necho spawned > %q\nexit 1\n", marker)
	if err := os.WriteFile(fakeClaude, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	offPath := filepath.Join(tmpDir, "offline.jsonl")
	offJSONL := `{"type":"assistant","timestamp":"2026-12-31T10:00:00Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":15000,"cache_read_input_tokens":5000,"output_tokens":500},"content":[{"type":"text","text":"offline"}]}}` + "\n"
	if err := os.WriteFile(offPath, []byte(offJSONL), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.store.UpdateMemberNativeSession(mOffline.ID, "claude", "sid-offline-no-cli", offPath, w.Path); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(rpc.SessionChatContextParams{Discussion: disc.Key, Member: mOffline.ID})
	resAny, err := d.sessionChatContext(context.Background(), raw)
	if err != nil {
		t.Fatalf("sessionChatContext offline: %v", err)
	}
	res := resAny.(rpc.SessionChatContextResult)
	if !res.Known || res.TotalTokens != 20000 || res.SessionID != "sid-offline-no-cli" {
		t.Fatalf("unexpected offline context result: %+v", res)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("offline Claude session.chat.context spawned claude CLI unexpectedly (marker %s exists)", marker)
	}
}

// TestTaskShowAuthGateAndEndedTaskNoSessionCrossTalk 覆盖 P1-9：
// 1. trust=external 会话与普通托管 worker 调 task.show 时响应不暴露 nativeSessionId/transcriptPath，桌面端正常返回；
// 2. 热终端复用切到 sid_2 后，对已结束旧任务 k_1 调 task.show 精确返回 disc_exec_trace 中的 sid_1 而非串号到 sid_2。
func TestTaskShowAuthGateAndEndedTaskNoSessionCrossTalk(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "ReuseBot", "claude")

	// 启动轮次 1（任务 k_1，worker 终端 t_shared）
	p1 := postTo(t, d, disc, "round 1", m.ID, "p19-r1")
	x1 := waitExec(t, d, p1.Execution.ID, store.ExecRunning)
	sharedSess := d.liveSession(x1.Worker)
	if sharedSess == nil {
		t.Fatal("missing live worker session")
	}
	path1 := filepath.Join(t.TempDir(), "sid-1.jsonl")
	path2 := filepath.Join(t.TempDir(), "sid-2.jsonl")
	_ = os.WriteFile(path1, []byte("{}\n"), 0o600)
	_ = os.WriteFile(path2, []byte("{}\n"), 0o600)
	d.setAgent(sharedSess, host.AgentState{Status: agent.StatusWorking, SessionID: "sid_1", TranscriptPath: path1})
	if err := d.store.SaveExecTraceAnchor(x1.ID, "claude", "sid_1", path1, 0, time.Now()); err != nil {
		t.Fatal(err)
	}

	// 准备外部信任讨论成员（trust=external，readonly 避免同目录互斥）作为子任务协调者
	mExtID, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        "ExtBot",
		Agent:       "claude",
		Permission:  store.BotPermReadOnly,
		Owner:       d.store.Self(),
		WorkspaceID: w.ID,
		CreatedAt:   time.Now(),
	}, "ext-member-1")
	if err != nil {
		t.Fatal(err)
	}
	_, extXs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "ext", Target: mExtID, Targets: []string{mExtID}, Trust: store.TrustExternal, At: time.Now(),
	})
	if err != nil || len(extXs) != 1 {
		t.Fatalf("post ext: %v", err)
	}
	extExec := waitExec(t, d, extXs[0].ID, store.ExecRunning)
	// 创建一条由外部信任终端协调的子任务 k_ext_child（绑定到带原生会话的 worker）
	if err := d.store.AddTask(store.Task{
		ID: "k_ext_child", Title: "child", Spec: "s", Coordinator: extExec.Worker,
		WorkspaceID: w.ID, Worker: x1.Worker, Agent: "claude", Status: store.TaskRunning, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	// 桌面端无 caller：应看到 sid_1 与 path1
	deskInfo := call(t, d.taskShow, map[string]any{"task": x1.TaskID}).(taskInfo)
	if deskInfo.NativeSessionID != "sid_1" || deskInfo.TranscriptPath != path1 {
		t.Fatalf("desktop task.show = (%q, %q), want (sid_1, %q)", deskInfo.NativeSessionID, deskInfo.TranscriptPath, path1)
	}

	// 托管 worker 终端自身调用 task.show：必须置空 nativeSessionId 与 transcriptPath
	workerInfo := call(t, d.taskShow, map[string]any{"task": x1.TaskID, "caller": x1.Worker}).(taskInfo)
	if workerInfo.NativeSessionID != "" || workerInfo.TranscriptPath != "" {
		t.Fatalf("worker caller task.show leaked native session: (%q, %q)", workerInfo.NativeSessionID, workerInfo.TranscriptPath)
	}

	// trust=external 终端查看其子任务 k_ext_child：必须置空 nativeSessionId 与 transcriptPath
	extInfo := call(t, d.taskShow, map[string]any{"task": "k_ext_child", "caller": extExec.Worker}).(taskInfo)
	if extInfo.NativeSessionID != "" || extInfo.TranscriptPath != "" {
		t.Fatalf("external caller task.show leaked native session: (%q, %q)", extInfo.NativeSessionID, extInfo.TranscriptPath)
	}

	// 结束任务 k_1，并模拟热终端 sharedSess 复用切到新会话 sid_2 / path2
	if _, err := d.store.FinishTask(x1.TaskID, store.TaskDone, "done 1", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	d.setAgent(sharedSess, host.AgentState{Status: agent.StatusIdle, SessionID: "sid_2", TranscriptPath: path2})
	if _, err := d.store.SetTerminalResumeGen(x1.Worker, sharedSess.runGen, "claude", "sid_2", w.Path, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := d.store.UpdateMemberNativeSession(m.ID, "claude", "sid_2", path2, w.Path); err != nil {
		t.Fatal(err)
	}

	// 桌面端查询已结束旧任务 k_1：必须精确返回 sid_1 / path1，绝不串号到 sid_2 / path2
	endedInfo := call(t, d.taskShow, map[string]any{"task": x1.TaskID}).(taskInfo)
	if endedInfo.NativeSessionID != "sid_1" || endedInfo.TranscriptPath != path1 {
		t.Fatalf("ended task.show cross-talked: got (%q, %q), want (sid_1, %q)", endedInfo.NativeSessionID, endedInfo.TranscriptPath, path1)
	}
}

// TestSessionChatTasksMaxNodesPrioritizesRunningOverDone 覆盖 P2-4：
// 同一协调者 5 分钟内有 33 个 done 任务与 2 个最新 running 任务时，32 节点上限必须优先保留全部 2 个 running 且 RunningCount == 2。
func TestSessionChatTasksMaxNodesPrioritizesRunningOverDone(t *testing.T) {
	d, w := newTestDaemon(t)
	now := time.Now()
	for i := range 33 {
		id := fmt.Sprintf("k_done_%02d", i)
		created := now.Add(-time.Duration(5*60-i) * time.Second)
		ended := created.Add(5 * time.Second)
		if err := d.store.AddTask(store.Task{
			ID: id, Title: id, Spec: "s", Coordinator: "t_cap_root",
			WorkspaceID: w.ID, Worker: fmt.Sprintf("t_w_done_%02d", i), Agent: "codex", Status: store.TaskRunning, CreatedAt: created,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.store.FinishTask(id, store.TaskDone, "ok", "", ended); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 2 {
		id := fmt.Sprintf("k_run_new_%d", i)
		if err := d.store.AddTask(store.Task{
			ID: id, Title: id, Spec: "s", Coordinator: "t_cap_root",
			WorkspaceID: w.ID, Worker: fmt.Sprintf("t_w_run_%d", i), Agent: "claude", Status: store.TaskRunning, CreatedAt: now.Add(-time.Duration(2-i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}

	nodes := d.collectWorkerTaskTree(context.Background(), "t_cap_root", nil, now)
	if len(nodes) != chatTaskTreeMaxNodes {
		t.Fatalf("len(nodes) = %d, want %d", len(nodes), chatTaskTreeMaxNodes)
	}
	st := buildSessionChatTasksTree(nil, "", "", nil, nodes, now)
	if st.RunningCount != 2 {
		t.Fatalf("RunningCount = %d, want 2", st.RunningCount)
	}
	foundRun := 0
	for _, it := range st.Items {
		if it.ID == "worker:k_run_new_0" || it.ID == "worker:k_run_new_1" {
			foundRun++
		}
	}
	if foundRun != 2 {
		t.Fatalf("expected both newest running tasks preserved in 32-node cap, found %d", foundRun)
	}
}

// TestDiscShowHistoryPageSkipsLiveScanAndSnapshotConsistency 覆盖 P2-5：
// 历史翻页（before/after/around）跳过全员 taskScanner 扫盘与顶层实时态；首屏与增量轮询原子读取队列列表与暂停态。
func TestDiscShowHistoryPageSkipsLiveScanAndSnapshotConsistency(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.disc.settle = 0
	m := addMember(t, d, disc, "Pager", "claude")

	p1 := postTo(t, d, disc, "msg 1", m.ID, "pg-1")
	x1 := waitExec(t, d, p1.Execution.ID, store.ExecRunning)
	liveSess := d.liveSession(x1.Worker)
	tpath := filepath.Join(t.TempDir(), "pager.jsonl")
	_ = os.WriteFile(tpath, []byte(`{"type":"assistant","timestamp":"2026-12-31T10:00:00Z","message":{"role":"assistant","model":"claude-sonnet-4-6","usage":{"input_tokens":8000,"output_tokens":100},"content":[{"type":"tool_use","id":"tu_p","name":"TodoWrite","input":{"todos":[{"content":"do paging","status":"in_progress"}]}}]}}`+"\n"), 0o600)
	d.setAgent(liveSess, host.AgentState{Status: agent.StatusWorking, SessionID: "sid-pager", TranscriptPath: tpath})

	call(t, d.discQueueEnqueue, map[string]any{
		"discussion": disc.Key,
		"target":     m.ID,
		"body":       "queued draft",
	})

	// 历史翻页 before=seq+1 不应触发 taskScanner 扫盘，也不填充顶层实时态
	histView := call(t, d.discShow, map[string]any{"discussion": disc.Key, "before": p1.Message.Seq + 1}).(discView)
	liveSess.taskScanMu.Lock()
	scanAt := liveSess.taskScanAt
	todoAt := liveSess.todoScanAt
	ctxAt := liveSess.ctxBriefAt
	liveSess.taskScanMu.Unlock()
	if !scanAt.IsZero() || !todoAt.IsZero() || !ctxAt.IsZero() {
		t.Fatalf("history page discShow(before) should skip live disk scan, got scanAt=%v todoAt=%v ctxAt=%v", scanAt, todoAt, ctxAt)
	}
	if len(histView.QueuedDrafts) != 0 || len(histView.MemberTasks) != 0 || len(histView.MemberTodos) != 0 || len(histView.MemberContext) != 0 {
		t.Fatalf("history page should omit top-level live fields: drafts=%d tasks=%d todos=%d ctx=%d",
			len(histView.QueuedDrafts), len(histView.MemberTasks), len(histView.MemberTodos), len(histView.MemberContext))
	}

	// 普通增量轮询（since > 0）正常触发扫描并原子返回一致队列状态
	curDisc, _ := d.store.Discussion(disc.Key)
	deltaView := call(t, d.discShow, map[string]any{"discussion": disc.Key, "since": curDisc.Rev}).(discView)
	if len(deltaView.QueuedDrafts) != 1 || deltaView.QueuePaused {
		t.Fatalf("delta view unexpected queue state: drafts=%d paused=%v", len(deltaView.QueuedDrafts), deltaView.QueuePaused)
	}
	if len(deltaView.MemberTodos[m.ID]) != 1 || !deltaView.MemberContext[m.ID].Known {
		t.Fatalf("delta view missing live todos/context: todos=%+v ctx=%+v", deltaView.MemberTodos, deltaView.MemberContext)
	}
}
