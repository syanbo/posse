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
