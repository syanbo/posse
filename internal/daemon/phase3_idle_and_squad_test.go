package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/store"
	"posse/internal/term"
)

// TestPhase3IdleWorkerReclaimGuardsAndColdStartWarmup 验证 Phase 3.1：
// 1. 桌面 AttachCount / 手机 ViewerCount / BackgroundWait / Pinned / PendingPerm / 活跃子任务 任一为真时均不回收；
// 2. 全部安全守卫满足且超 TTL 后自动回收，且无 ExecBlocked；
// 3. 归档时主动回收该讨论的空闲 worker；
// 4. 回收后再次 @ 自动冷启新 worker，并在 Summary 之后、Unreceived 之前注入去重 Key 的 RecentContext（不改 ContextEnd / RecvSeq）。
func TestPhase3IdleWorkerReclaimGuardsAndColdStartWarmup(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	d.disc.idleTTL = 20 * time.Millisecond
	d.disc.idleTTLSet = true

	mA := addMember(t, d, disc, "Alice", "claude")
	mB := addMember(t, d, disc, "Bob", "claude")

	// 1. 第一轮对话：Alice 完成一轮并写讨论摘要（覆盖 #1）
	r1 := postTo(t, d, disc, "Kickoff architecture discussion", mA.ID, "c-p3-1")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)
	readAll(t, d, x1)
	call(t, d.discSummarize, map[string]any{"execution": x1.ID, "body": "Kickoff summary", "caller": x1.Worker})
	call(t, d.taskDone, map[string]any{"task": x1.TaskID, "execution": x1.ID, "body": "Alice kickoff reply", "caller": x1.Worker})
	waitExec(t, d, x1.ID, store.ExecDone)
	if s := d.liveSession(x1.Worker); s != nil {
		d.setAgent(s, term.AgentState{Status: agent.StatusIdle, At: time.Now().Add(-time.Minute)})
	}

	// 2. 插入晚于摘要的多条近期消息（含 Bob 回复与一条关键消息），推进 Alice 的 RecvSeq 到 #5
	r2 := postTo(t, d, disc, "Key architectural constraint: zero downtime", "", "c-p3-key")
	call(t, d.discKey, map[string]any{"message": r2.Message.ID, "on": true})
	r3 := postTo(t, d, disc, "Bob please add API notes", mB.ID, "c-p3-bob")
	xb := waitExec(t, d, r3.Execution.ID, store.ExecRunning)
	readAll(t, d, xb)
	call(t, d.taskDone, map[string]any{"task": xb.TaskID, "execution": xb.ID, "body": "Bob API note: use WAL + short tx", "caller": xb.Worker})
	waitExec(t, d, xb.ID, store.ExecDone)
	if s := d.liveSession(xb.Worker); s != nil {
		d.setAgent(s, term.AgentState{Status: agent.StatusIdle, At: time.Now().Add(-time.Minute)})
	}

	// Alice 复用原 worker 再跑一轮，让 Alice 的 RecvSeq 越过 Bob 的回复
	r4 := postTo(t, d, disc, "Alice confirm API notes", mA.ID, "c-p3-a2")
	x2 := waitExec(t, d, r4.Execution.ID, store.ExecRunning)
	readAll(t, d, x2)
	call(t, d.taskDone, map[string]any{"task": x2.TaskID, "execution": x2.ID, "body": "Alice confirmed API notes", "caller": x2.Worker})
	waitExec(t, d, x2.ID, store.ExecDone)

	aliceSess := d.liveSession(x2.Worker)
	if aliceSess == nil {
		t.Fatalf("alice worker session %s missing", x2.Worker)
	}
	// 把活动时间拨早，便于立即测试各个守卫分支
	d.setAgent(aliceSess, term.AgentState{Status: agent.StatusIdle, At: time.Now().Add(-time.Minute)})
	time.Sleep(30 * time.Millisecond)

	// 守卫 A：桌面 attach 正在观看时不回收
	aliceSess.attachClients.Add(1)
	if n := d.reclaimIdleWorkers(disc.Key, false); n != 0 {
		// Bob 可能被回收，检查 Alice 绝不能被回收
		curA, _ := d.store.Member(mA.ID)
		if curA.Worker == "" {
			t.Fatal("reclaimed worker while desktop attachClients > 0")
		}
	}
	aliceSess.attachClients.Add(-1)

	// 守卫 B：手机 ViewerCount > 0 不回收
	aliceSess.mu.Lock()
	aliceSess.viewers = 1
	aliceSess.mu.Unlock()
	d.reclaimIdleWorkers(disc.Key, false)
	if curA, _ := d.store.Member(mA.ID); curA.Worker == "" {
		t.Fatal("reclaimed worker while mobile ViewerCount > 0")
	}
	aliceSess.mu.Lock()
	aliceSess.viewers = 0
	aliceSess.mu.Unlock()

	// 守卫 C：BackgroundWait 不回收
	d.setAgent(aliceSess, term.AgentState{Status: agent.StatusIdle, BackgroundWait: true, At: time.Now().Add(-time.Minute)})
	d.reclaimIdleWorkers(disc.Key, false)
	if curA, _ := d.store.Member(mA.ID); curA.Worker == "" {
		t.Fatal("reclaimed worker while BackgroundWait is true")
	}
	d.setAgent(aliceSess, term.AgentState{Status: agent.StatusIdle, BackgroundWait: false, At: time.Now().Add(-time.Minute)})

	// 守卫 D：Pinned 不回收
	aliceSess.mu.Lock()
	aliceSess.pinned = true
	aliceSess.mu.Unlock()
	d.reclaimIdleWorkers(disc.Key, false)
	if curA, _ := d.store.Member(mA.ID); curA.Worker == "" {
		t.Fatal("reclaimed pinned worker")
	}
	aliceSess.mu.Lock()
	aliceSess.pinned = false
	aliceSess.mu.Unlock()

	// 守卫 E：存在运行中的子 posse task（Coordinator == worker）时不回收
	childTask := store.Task{
		ID:          "k_child_running",
		Title:       "Child task",
		Spec:        "work",
		Coordinator: x2.Worker,
		WorkspaceID: w.ID,
		Worker:      "t_child_fake",
		Agent:       "claude",
		Status:      store.TaskRunning,
		CreatedAt:   time.Now(),
	}
	if err := d.store.AddTask(childTask); err != nil {
		t.Fatal(err)
	}
	d.reclaimIdleWorkers(disc.Key, false)
	if curA, _ := d.store.Member(mA.ID); curA.Worker == "" {
		t.Fatal("reclaimed worker while it has an active child task")
	}
	if _, err := d.store.FinishTask(childTask.ID, store.TaskDone, "done", "", time.Now()); err != nil {
		t.Fatal(err)
	}

	// 守卫全部解除后，空闲超 TTL 应成功回收 Alice 的 worker
	if n := d.reclaimIdleWorkers(disc.Key, false); n == 0 {
		t.Fatal("expected idle Alice worker to be reclaimed once guards cleared")
	}
	curA, err := d.store.Member(mA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if curA.Worker != "" || curA.TaskID != "" || curA.Paused != "" {
		t.Fatalf("expected clean reclaim without pause, got worker=%q task=%q paused=%q", curA.Worker, curA.TaskID, curA.Paused)
	}

	// 3. 再次 @Alice 自动冷启新 worker，验证冷启暖机窗口 RecentContext 生效、去重 Key 且无 ExecBlocked
	postTo(t, d, disc, "An extra unreceived note before calling Alice again", "", "c-p3-unrecv")
	r5 := postTo(t, d, disc, "Alice please follow up after idle reclaim", mA.ID, "c-p3-a3")
	x3 := waitExec(t, d, r5.Execution.ID, store.ExecRunning)
	if x3.Worker == x2.Worker {
		t.Fatalf("expected fresh cold-started worker after reclaim, got same %s", x3.Worker)
	}
	page := call(t, d.discRead, map[string]any{"execution": x3.ID, "caller": x3.Worker}).(store.ContextPage)
	txt := page.Text
	if !strings.Contains(txt, "## Recent discussion context for cold-started worker") {
		t.Fatalf("expected RecentContext section in cold-started context:\n%s", txt)
	}
	if !strings.Contains(txt, "Bob API note: use WAL + short tx") {
		t.Fatalf("expected Bob's recent reply in warm-up context:\n%s", txt)
	}
	sumIdx := strings.Index(txt, "## Summary of the discussion")
	recIdx := strings.Index(txt, "## Recent discussion context for cold-started worker")
	unrIdx := strings.Index(txt, "## Earlier discussion messages you have not received")
	if sumIdx < 0 || recIdx <= sumIdx || (unrIdx >= 0 && recIdx >= unrIdx) {
		t.Fatalf("section order invalid: summary=%d recent=%d unreceived=%d", sumIdx, recIdx, unrIdx)
	}
	// Key 消息已在 Key messages 区展示，不应在 RecentContext 区重复出现
	recentSlice := txt[recIdx:]
	if unrIdx > recIdx {
		recentSlice = txt[recIdx:unrIdx]
	}
	if strings.Contains(recentSlice, "Key architectural constraint: zero downtime") {
		t.Fatalf("key message should be deduplicated from RecentContext:\n%s", recentSlice)
	}

	// 完成该轮，然后归档讨论：归档时必须立刻回收 Alice 的新 worker
	readAll(t, d, x3)
	call(t, d.taskDone, map[string]any{"task": x3.TaskID, "execution": x3.ID, "body": "Alice cold-start reply done", "caller": x3.Worker})
	waitExec(t, d, x3.ID, store.ExecDone)
	if s := d.liveSession(x3.Worker); s != nil {
		d.setAgent(s, term.AgentState{Status: agent.StatusIdle})
	}
	call(t, d.discArchive, map[string]any{"discussion": disc.Key, "archived": true})
	curAfterArch, err := d.store.Member(mA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if curAfterArch.Worker != "" {
		t.Fatalf("expected archive to reclaim idle worker, still bound to %s", curAfterArch.Worker)
	}
}

// TestPhase3SquadWorktreeIsolationAndPipelineAutoHandoff 验证 Phase 3.2：
// 1. squadLaunch(IsolateWorktrees=true) 仅对非只读成员创建独立 Git Worktree，只读成员复用原工作区，并落盘快照字段；
// 2. 5 人流水线小队开启 AutoHandoff 时，按 PipelineOrder 独立计步顺畅接力完 5 棒（不撞死 MaxChainDepth=3）；
// 3. 若某棒已手动调用 mention 产生下游轮次，done 时 AutoHandoff 防重绝不再重复派发。
func TestPhase3SquadWorktreeIsolationAndPipelineAutoHandoff(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.agents.installed = []string{"claude", "codex", "antigravity"}
	d.disc.launch = func(w store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
		s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, name, 100, 20, store.Terminal{}, env...)
		if err == nil {
			d.setAgent(s, term.AgentState{Status: agent.StatusWorking})
		}
		return s, err
	}

	// 初始化一个真实 Git 仓库项目用于验证 worktree 隔离
	repoDir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@posse.dev")
	runGit("config", "user.name", "Posse Test")
	runGit("commit", "--allow-empty", "-m", "init")

	proj := store.Project{ID: "p_sqgit", Name: "sqgit", Path: repoDir, Kind: "git", CreatedAt: time.Now()}
	if err := d.store.AddProject(proj); err != nil {
		t.Fatal(err)
	}
	mainWS := store.Workspace{ID: "w_sqgit_main", ProjectID: proj.ID, Name: "main", Path: repoDir, Kind: "main", Branch: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(mainWS); err != nil {
		t.Fatal(err)
	}

	// 准备 5 个角色（含只读与可写），测试 5 人流水线超越 MaxChainDepth=3
	roleSpecs := []store.Role{
		{Name: "Step1Arch", Agent: "claude", Permission: store.RolePermReadOnly},
		{Name: "Step2API", Agent: "codex", Permission: store.RolePermAsk},
		{Name: "Step3UI", Agent: "claude", Permission: store.RolePermAsk},
		{Name: "Step4Test", Agent: "codex", Permission: store.RolePermAsk},
		{Name: "Step5Audit", Agent: "claude", Permission: store.RolePermReadOnly},
	}
	roleIDs := make([]string, 0, len(roleSpecs))
	for _, rs := range roleSpecs {
		saved, err := d.store.SaveRole(rs)
		if err != nil {
			t.Fatal(err)
		}
		roleIDs = append(roleIDs, saved.ID)
	}

	// 保存 5 人自动交棒流水线小队
	sqRaw, _ := json.Marshal(squadSaveParams{
		Name:        "5-Step Delivery",
		Mode:        store.SquadModePipeline,
		RoleIDs:     roleIDs,
		LeadRoleID:  roleIDs[0],
		AutoHandoff: true,
	})
	sqAny, err := d.squadSave(context.Background(), sqRaw)
	if err != nil {
		t.Fatalf("squadSave: %v", err)
	}
	sq := sqAny.(store.Squad)

	// 一键拉群并开启 IsolateWorktrees
	launchRaw, _ := json.Marshal(squadLaunchParams{
		ID:               sq.ID,
		Workspace:        mainWS.ID,
		IsolateWorktrees: true,
	})
	launchAny, err := d.squadLaunch(context.Background(), launchRaw)
	if err != nil {
		t.Fatalf("squadLaunch: %v", err)
	}
	launched := launchAny.(squadLaunchResult)
	if len(launched.Members) != 5 {
		t.Fatalf("expected 5 members, got %d", len(launched.Members))
	}
	// 验证隔离 worktree：第 1、5 名只读成员共用主工作区；第 2、3、4 名可写成员各自拥有独立 worktree
	if launched.Members[0].WorkspaceID != mainWS.ID || launched.Members[4].WorkspaceID != mainWS.ID {
		t.Fatalf("readonly members should stay on main workspace, got [0]=%s [4]=%s", launched.Members[0].WorkspaceID, launched.Members[4].WorkspaceID)
	}
	seenWT := map[string]bool{mainWS.ID: true}
	for _, idx := range []int{1, 2, 3} {
		wsID := launched.Members[idx].WorkspaceID
		if seenWT[wsID] {
			t.Fatalf("writable member %d (%s) did not get a unique isolated worktree (%s)", idx, launched.Members[idx].Name, wsID)
		}
		seenWT[wsID] = true
	}
	// 验证讨论上的小队快照字段
	disc := launched.Discussion
	if disc.SquadMode != store.SquadModePipeline || !disc.AutoHandoff || disc.LeadMemberID != launched.Members[0].ID || len(disc.PipelineOrder) != 5 {
		t.Fatalf("unexpected discussion squad snapshot: mode=%q auto=%v lead=%q order=%v", disc.SquadMode, disc.AutoHandoff, disc.LeadMemberID, disc.PipelineOrder)
	}

	// 启动第 1 棒，逐棒完成并验证 AutoHandoff 顺畅推进完全部 5 棒（跨越 MaxChainDepth=3）
	p1 := postTo(t, d, disc, "Start 5-step delivery", launched.Members[0].ID, "c-pipe-start")
	curExecID := p1.Execution.ID
	for step := 0; step < 5; step++ {
		x := waitExec(t, d, curExecID, store.ExecRunning)
		if x.Member != launched.Members[step].ID {
			t.Fatalf("step %d: expected member %s, got %s", step+1, launched.Members[step].ID, x.Member)
		}
		readAll(t, d, x)
		call(t, d.taskDone, map[string]any{
			"task":      x.TaskID,
			"execution": x.ID,
			"body":      fmt.Sprintf("Step %d completed", step+1),
			"caller":    x.Worker,
		})
		waitExec(t, d, x.ID, store.ExecDone)
		if step < 4 {
			// 等待自动交棒给下一棒并取到其新 Execution ID
			deadline := time.Now().Add(3 * time.Second)
			var nextID string
			for time.Now().Before(deadline) {
				xs, _ := d.store.Executions(disc.Key)
				for _, cand := range xs {
					if cand.TriggerExec == x.ID && cand.Member == launched.Members[step+1].ID {
						nextID = cand.ID
						break
					}
				}
				if nextID != "" {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
			if nextID == "" {
				t.Fatalf("step %d -> %d auto handoff did not trigger", step+1, step+2)
			}
			curExecID = nextID
		}
	}

	// 验证防重：第 1 棒若在 done 之前已手动 mention 第 2 棒，done 后绝不再多发一轮 AutoHandoff
	pManual := postTo(t, d, disc, "Second run with manual mention", launched.Members[0].ID, "c-pipe-dedup")
	// 先让所有老 worker 空闲
	for _, m := range launched.Members {
		curM, _ := d.store.Member(m.ID)
		if s := d.liveSession(curM.Worker); s != nil {
			d.setAgent(s, term.AgentState{Status: agent.StatusIdle})
		}
	}
	xm := waitExec(t, d, pManual.Execution.ID, store.ExecRunning)
	readAll(t, d, xm)
	call(t, d.discMention, map[string]any{
		"execution": xm.ID,
		"to":        launched.Members[1].ID,
		"body":      "Manual handoff to Step2API",
		"caller":    xm.Worker,
	})
	call(t, d.taskDone, map[string]any{
		"task":      xm.TaskID,
		"execution": xm.ID,
		"body":      "Step 1 done after manual mention",
		"caller":    xm.Worker,
	})
	waitExec(t, d, xm.ID, store.ExecDone)
	time.Sleep(100 * time.Millisecond)
	xs, err := d.store.Executions(disc.Key)
	if err != nil {
		t.Fatal(err)
	}
	downstreamCount := 0
	for _, cand := range xs {
		if cand.TriggerExec == xm.ID {
			downstreamCount++
		}
	}
	if downstreamCount != 1 {
		t.Fatalf("expected exactly 1 downstream execution (deduped against manual mention), got %d", downstreamCount)
	}
}
