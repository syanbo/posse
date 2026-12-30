package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestLarkTaskControlledStoreCASCommandsAndConditionalStop(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "posse.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	// 1. CAS 版本校验防止迟到旧回调覆写新轮次
	r1 := LarkTaskRun{
		BotID:         "b1",
		TaskGUID:      "guid_1",
		DiscussionKey: "disc_1",
		Trust:         TrustOwner,
		State:         LarkTaskRunRunning,
		CurrentExecID: "x_1",
		ExecutionID:   "exec_1",
		Generation:    1,
	}
	if err := s.SaveLarkTaskRunCAS(r1, 0); err != nil {
		t.Fatalf("initial SaveLarkTaskRunCAS: %v", err)
	}
	// 再次用 expectedGen=0 必须冲突
	if err := s.SaveLarkTaskRunCAS(r1, 0); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate insert expected ErrConflict, got %v", err)
	}
	r2 := r1
	r2.CurrentExecID = "x_2"
	r2.ExecutionID = "exec_2"
	r2.Generation = 2
	if err := s.SaveLarkTaskRunCAS(r2, 1); err != nil {
		t.Fatalf("upgrade to gen 2: %v", err)
	}
	// 迟到旧回调仍按 gen 1 写入必须被拒
	r1Stale := r1
	r1Stale.State = LarkTaskRunFailed
	if err := s.SaveLarkTaskRunCAS(r1Stale, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale gen 1 write expected ErrConflict, got %v", err)
	}
	got, err := s.LarkTaskRun("b1", "guid_1")
	if err != nil || got.CurrentExecID != "x_2" || got.Generation != 2 {
		t.Fatalf("unexpected run after stale CAS: %+v err=%v", got, err)
	}

	// 2. 受控命令表：只读查询绝不制造假 STOP；写入 stop_seen 单调保留
	if _, err := s.GetLarkTaskCommand("b1", "guid_1", "exec_3"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for unseen command, got %v", err)
	}
	if err := s.SaveLarkTaskCommand(LarkTaskCommand{
		BotID:       "b1",
		TaskGUID:    "guid_1",
		ExecutionID: "exec_3",
		StopSeen:    true,
	}); err != nil {
		t.Fatalf("save stop_seen: %v", err)
	}
	if err := s.SaveLarkTaskCommand(LarkTaskCommand{
		BotID:         "b1",
		TaskGUID:      "guid_1",
		ExecutionID:   "exec_3",
		StartDecision: "rejected",
		StopSeen:      false, // 不得清掉已记录的 stop_seen
	}); err != nil {
		t.Fatalf("update command: %v", err)
	}
	cmd, err := s.GetLarkTaskCommand("b1", "guid_1", "exec_3")
	if err != nil || !cmd.StopSeen || cmd.StartDecision != "rejected" {
		t.Fatalf("unexpected command state: %+v err=%v", cmd, err)
	}

	// 3. 原生结构化结果意图落库与回读
	if err := s.SaveLarkTaskExecResult(LarkTaskExecResult{
		ExecID:        "x_2",
		DiscussionKey: "disc_1",
		RawBody:       "请确认\n```posse-task\n{\"status\":\"need_help\",\"question\":\"选 A 还是 B？\"}\n```",
		CleanBody:     "请确认",
	}); err != nil {
		t.Fatalf("save exec result: %v", err)
	}
	res, err := s.GetLarkTaskExecResult("x_2")
	if err != nil || res.CleanBody != "请确认" || res.RawBody == res.CleanBody {
		t.Fatalf("unexpected exec result: %+v err=%v", res, err)
	}

	// 4. 单调降级 binding 与清除 native session
	if err := s.SaveLarkBinding(LarkBinding{
		ID:            "lb_1",
		BotID:         "b1",
		ChatID:        "task:guid_1",
		ChatType:      "task",
		DiscussionKey: "disc_1",
		Active:        true,
		IsOwner:       true,
	}); err != nil {
		t.Fatalf("save binding: %v", err)
	}
	if err := s.DowngradeLarkBindingToExternal("b1", "task:guid_1"); err != nil {
		t.Fatalf("downgrade binding: %v", err)
	}
	b, err := s.ActiveLarkBinding("b1", "task:guid_1")
	if err != nil || b.IsOwner {
		t.Fatalf("expected downgraded binding IsOwner=false, got %+v err=%v", b, err)
	}

	// 5. HasLarkEvent 只读查询不写入
	has, err := s.HasLarkEvent("b1", "probe_key")
	if err != nil || has {
		t.Fatalf("HasLarkEvent before mark = (%v, %v), want (false, nil)", has, err)
	}
	fresh, err := s.MarkLarkEvent("b1", "probe_key", time.Now())
	if err != nil || !fresh {
		t.Fatalf("MarkLarkEvent after HasLarkEvent = (%v, %v), want (true, nil)", fresh, err)
	}
}

func TestStopTaskExecutionIfCurrentPreservesReusedWorker(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	now := time.Now()
	if err := s.AddProject(Project{ID: "p1", Name: "p", Path: "/tmp/p", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddWorkspace(Workspace{ID: "w1", ProjectID: "p1", Name: "main", Path: "/tmp/p", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateDiscussion(Discussion{Key: "d1", LocalID: "d1", Title: "t", Host: "me", ProjectID: "p1", WorkspaceID: "w1", Status: DiscussionActive, CreatedAt: now}, ""); err != nil {
		t.Fatal(err)
	}
	mid, _, err := s.AddMemberOnce(Member{ID: "m1", Discussion: "d1", Name: "Keke", Agent: "antigravity", WorkspaceID: "w1", Owner: "me", CreatedAt: now}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddTask(Task{ID: "tk1", Title: "worker", Worker: "term1", DiscussionID: "d1", WorkspaceID: "w1", Agent: "antigravity", Status: TaskRunning, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	_, _ = s.db.Exec(`UPDATE disc_members SET worker='term1', task_id='tk1' WHERE id=?`, mid)

	// 场景 A：X1 已自然结束，热 worker tk1/term1 已复用给正在运行的 X2；对 X1 调 StopTaskExecutionIfCurrent 绝不能停 X2 或销毁 term1！
	_, xs1, _, err := s.PostMessageMulti(PostInput{Discussion: "d1", Body: "m1", Target: mid, Targets: []string{mid}, ClientID: "lark-1", At: now})
	if err != nil || len(xs1) != 1 {
		t.Fatalf("post m1: %v", err)
	}
	_, _ = s.db.Exec(`UPDATE disc_executions SET state=?, task_id='tk1', worker='term1' WHERE id=?`, ExecDone, xs1[0].ID)

	_, xs2, _, err := s.PostMessageMulti(PostInput{Discussion: "d1", Body: "m2", Target: mid, Targets: []string{mid}, ClientID: "lark-2", At: now.Add(time.Second)})
	if err != nil || len(xs2) != 1 {
		t.Fatalf("post m2: %v", err)
	}
	_, _ = s.db.Exec(`UPDATE disc_executions SET state=?, task_id='tk1', worker='term1' WHERE id=?`, ExecRunning, xs2[0].ID)

	res1, err := s.StopTaskExecutionIfCurrent(xs1[0].ID, "stop x1", now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("stop x1: %v", err)
	}
	if res1.Outcome != TaskStopAlreadySettled || res1.ShouldDestroyWorker {
		t.Fatalf("stopping settled x1 must return already_settled without destroying worker, got %+v", res1)
	}
	x2Cur, err := s.Execution(xs2[0].ID)
	if err != nil || x2Cur.State != ExecRunning {
		t.Fatalf("x2 must remain running, got %+v err=%v", x2Cur, err)
	}

	// 场景 B：对正在运行的 X2 调 StopTaskExecutionIfCurrent 才精确停掉 X2 并返回 ShouldDestroyWorker=true
	res2, err := s.StopTaskExecutionIfCurrent(xs2[0].ID, "stop x2", now.Add(3*time.Second))
	if err != nil {
		t.Fatalf("stop x2: %v", err)
	}
	if res2.Outcome != TaskStopStoppedActive || !res2.ShouldDestroyWorker || res2.Worker != "term1" {
		t.Fatalf("stopping active x2 unexpected result: %+v", res2)
	}

	// 场景 C：blocked 状态的 pending exec 也能被精准取消
	_, xs3, _, err := s.PostMessageMulti(PostInput{Discussion: "d1", Body: "m3", Target: mid, Targets: []string{mid}, ClientID: "lark-3", At: now.Add(4 * time.Second)})
	if err != nil || len(xs3) != 1 {
		t.Fatalf("post m3: %v", err)
	}
	_, _ = s.db.Exec(`UPDATE disc_executions SET state=? WHERE id=?`, ExecBlocked, xs3[0].ID)
	res3, err := s.StopTaskExecutionIfCurrent(xs3[0].ID, "stop blocked x3", now.Add(5*time.Second))
	if err != nil || res3.Outcome != TaskStopCancelled {
		t.Fatalf("stopping blocked x3 expected cancelled, got (%+v, %v)", res3, err)
	}
}
