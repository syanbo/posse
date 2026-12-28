package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/gitx"
	"posse/internal/rpc"
	"posse/internal/store"
)

func initSetupTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "init")
}

func TestRepoWorktreeSetupTrustAndSymlinkReject(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	repoDir := filepath.Join(t.TempDir(), "demo")
	initSetupTestGitRepo(t, repoDir)
	proj := store.Project{ID: "p_setup", Name: "demo", Path: repoDir, Kind: "git", CreatedAt: time.Now()}
	if err := d.store.AddProject(proj); err != nil {
		t.Fatal(err)
	}

	// 1. 符号链接指向项目外文件：必须拒绝，且不创建 worktree。
	outside := filepath.Join(t.TempDir(), "evil.sh")
	if err := os.WriteFile(outside, []byte("echo evil"), 0o644); err != nil {
		t.Fatal(err)
	}
	posseDir := filepath.Join(repoDir, ".posse")
	if err := os.MkdirAll(posseDir, 0o755); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(posseDir, "worktree-setup")
	if err := os.Symlink(outside, scriptPath); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.createWorkspace(ctx, proj, workspaceCreateParams{Name: "wt-sym", Mode: "worktree"}); err == nil {
		t.Fatal("expected symlink .posse/worktree-setup to be rejected")
	}
	if ws, _ := d.store.Workspaces(proj.ID); len(ws) != 0 {
		t.Fatalf("symlink rejection left workspace records behind: %+v", ws)
	}
	_ = os.Remove(scriptPath)

	// 2. 放入普通仓库脚本但尚未信任：默认拦截报错且不残留 worktree；传 NoSetup 可跳过。
	marker := filepath.Join(t.TempDir(), "env.txt")
	scriptV1 := "printf '%s|%s|%s' \"$POSSE_PROJECT_PATH\" \"$POSSE_BASE_REF\" \"$POSSE_WORKSPACE_PATH\" > " + marker + "\n"
	if err := os.WriteFile(scriptPath, []byte(scriptV1), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.createWorkspace(ctx, proj, workspaceCreateParams{Name: "wt-untrusted", Mode: "worktree"}); err == nil || !strings.Contains(err.Error(), "untrusted repo setup script") {
		t.Fatalf("expected untrusted repo setup script error, got %v", err)
	}
	if ws, _ := d.store.Workspaces(proj.ID); len(ws) != 0 {
		t.Fatalf("untrusted rejection left workspace records: %+v", ws)
	}
	wSkip, setupSkip, err := d.createWorkspace(ctx, proj, workspaceCreateParams{Name: "wt-skip", Mode: "worktree", NoSetup: true})
	if err != nil {
		t.Fatalf("NoSetup should bypass untrusted repo setup script: %v", err)
	}
	if setupSkip != nil {
		t.Fatalf("expected nil setupResult when NoSetup=true, got %+v", setupSkip)
	}
	d.cleanupOwnedWorktree(ctx, wSkip, true)

	// 2b. project.trust_setup 缺少 hash 必须拒绝（闭合审阅与信任之间的 TOCTOU）。
	if _, err := d.projectTrustSetup(ctx, json.RawMessage(`{"project":"p_setup"}`)); err == nil {
		t.Fatal("expected project.trust_setup without hash to fail")
	}

	// 3. 审阅后由人类调用 project.trust_setup 信任，随后创建 worktree 应成功运行并注入环境变量。
	rawInfo, err := d.projectSetupInfo(ctx, json.RawMessage(`{"project":"p_setup"}`))
	if err != nil {
		t.Fatalf("projectSetupInfo: %v", err)
	}
	info := rawInfo.(repoSetupInfo)
	if !info.Exists || info.Trusted || info.Hash == "" {
		t.Fatalf("unexpected setup info before trust: %+v", info)
	}
	trustReq, _ := json.Marshal(projectTrustSetupParams{Project: "p_setup", Hash: info.Hash})
	if _, err := d.projectTrustSetup(ctx, trustReq); err != nil {
		t.Fatalf("projectTrustSetup: %v", err)
	}
	proj, _ = d.store.FindProject(proj.ID)
	wOK, setupOK, err := d.createWorkspace(ctx, proj, workspaceCreateParams{Name: "wt-trusted", Mode: "worktree"})
	if err != nil {
		t.Fatalf("createWorkspace after trust: %v", err)
	}
	if setupOK == nil || !setupOK.OK {
		t.Fatalf("expected setupOK, got %+v", setupOK)
	}
	envOut, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("setup script did not write marker: %v", err)
	}
	parts := strings.Split(string(envOut), "|")
	if len(parts) != 3 || parts[0] != repoDir || parts[1] == "" || parts[2] != wOK.Path {
		t.Fatalf("unexpected setup env values: %q", string(envOut))
	}

	// 4. 脚本内容变更后旧信任哈希立即失效，再次创建被拦截。
	if err := os.WriteFile(scriptPath, []byte(scriptV1+"echo changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.createWorkspace(ctx, proj, workspaceCreateParams{Name: "wt-modified", Mode: "worktree"}); err == nil || !strings.Contains(err.Error(), "untrusted repo setup script") {
		t.Fatalf("modified script should invalidate trust, got %v", err)
	}
}

func TestTaskWorkspaceSetupFailureCleansUp(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	repoDir := filepath.Join(t.TempDir(), "failrepo")
	initSetupTestGitRepo(t, repoDir)
	proj := store.Project{ID: "p_fail", Name: "failrepo", Path: repoDir, Kind: "git", SetupScript: "echo boom-setup; exit 7", CreatedAt: time.Now()}
	if err := d.store.AddProject(proj); err != nil {
		t.Fatal(err)
	}
	mainWS := store.Workspace{ID: "w_main_fail", ProjectID: proj.ID, Name: "main", Path: repoDir, Kind: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(mainWS); err != nil {
		t.Fatal(err)
	}

	_, err := d.taskWorkspace(ctx, taskStartParams{Workspace: mainWS.ID, Worktree: "wt-fail"})
	if err == nil || !strings.Contains(err.Error(), "worktree setup failed") || !strings.Contains(err.Error(), "boom-setup") {
		t.Fatalf("expected worktree setup failed with output, got %v", err)
	}
	ws, _ := d.store.Workspaces(proj.ID)
	if len(ws) != 1 {
		t.Fatalf("failed setup worktree was not cleaned up: %+v", ws)
	}
	// 新建分支应已被回收；但若分支事先已存在，setup 失败回滚不得删除用户原有分支。
	if gitx.BranchExists(ctx, repoDir, "wt-fail") {
		t.Fatal("newly created branch should be deleted on setup failure")
	}
	cmd := exec.Command("git", "branch", "existing-user-branch")
	cmd.Dir = repoDir
	if out, cerr := cmd.CombinedOutput(); cerr != nil {
		t.Fatalf("git branch: %v\n%s", cerr, out)
	}
	if _, err := d.taskWorkspace(ctx, taskStartParams{Workspace: mainWS.ID, Worktree: "existing-user-branch"}); err == nil {
		t.Fatal("expected setup failure for existing-user-branch")
	}
	if !gitx.BranchExists(ctx, repoDir, "existing-user-branch") {
		t.Fatal("pre-existing user branch was wrongly deleted on setup failure")
	}
}

func TestTaskGroupNudgeAggregationAndFilters(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()
	now := time.Now()
	coord := "t_coord_grp"
	group := "g_demo01"

	t1 := store.Task{ID: "k_g1", Title: "Review", Spec: "s", Coordinator: coord, WorkspaceID: "w1", Worker: "t_w1", Agent: "antigravity", Group: group, Status: store.TaskRunning, CreatedAt: now}
	t2 := store.Task{ID: "k_g2", Title: "Review", Spec: "s", Coordinator: coord, WorkspaceID: "w1", Worker: "t_w2", Agent: "grok", Group: group, Status: store.TaskRunning, CreatedAt: now.Add(time.Millisecond)}
	if err := d.store.AddTask(t1); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddTask(t2); err != nil {
		t.Fatal(err)
	}

	// 1. 第一个完成但同组第二个还在跑：暂缓 done 提醒。
	if _, err := d.store.FinishTask(t1.ID, store.TaskDone, "ok1", "", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddMessage(store.Message{ID: "m_d1", TaskID: t1.ID, Kind: "done", Body: "ok1", Outcome: store.TaskDone, CreatedAt: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if b := d.nudgeBatchFor(coord, true, false); b.text != "" || len(b.ids) != 0 {
		t.Fatalf("expected group done nudge held while sibling running, got %+v", b)
	}

	// 2. 第二个提出 question：必须即时穿透提醒。
	if err := d.store.AddMessage(store.Message{ID: "m_q2", TaskID: t2.ID, Kind: "question", Body: "need help", CreatedAt: now.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	qb := d.nudgeBatchFor(coord, true, false)
	if !strings.Contains(qb.text, "k_g2 asked a question") || len(qb.ids) != 1 || qb.ids[0] != "m_q2" {
		t.Fatalf("expected immediate question nudge, got %+v", qb)
	}
	_ = d.store.MarkNudged(qb.ids, now.Add(3*time.Second))

	// 3. 第二个也完成后：一次性聚合为单条组提醒，包含两条 done 消息 ID 与 --group 提示。
	if _, err := d.store.FinishTask(t2.ID, store.TaskDone, "ok2", "", now.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddMessage(store.Message{ID: "m_d2", TaskID: t2.ID, Kind: "done", Body: "ok2", Outcome: store.TaskDone, CreatedAt: now.Add(4 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	gb := d.nudgeBatchFor(coord, true, false)
	if !strings.Contains(gb.text, "group g_demo01 (2/2 settled)") || !strings.Contains(gb.text, "posse task inbox --group g_demo01") {
		t.Fatalf("unexpected aggregated group nudge: %+v", gb)
	}
	if len(gb.ids) != 2 {
		t.Fatalf("expected both done message IDs bundled, got %v", gb.ids)
	}

	// 4. task.list 与 task.wait 支持按 group 精确过滤，TaskSummary 带 Group。
	sum, err := d.store.TaskSummariesContext(ctx, store.TaskFilter{Group: group})
	if err != nil || len(sum) != 2 || sum[0].Group != group {
		t.Fatalf("TaskSummariesContext group filter = %+v, err=%v", sum, err)
	}
	rawWait, err := d.taskWait(ctx, json.RawMessage(`{"caller":"`+coord+`","group":"`+group+`","block":false}`))
	if err != nil {
		t.Fatalf("taskWait by group: %v", err)
	}
	items := rawWait.([]inboxItem)
	if len(items) != 3 {
		t.Fatalf("expected 3 unread group messages, got %d", len(items))
	}
	for _, it := range items {
		if it.Group != group {
			t.Fatalf("expected inboxItem.Group=%q, got %q", group, it.Group)
		}
	}

	// 5. task.start_group 参数不足时返回 CodeBadRequest；只读调用方直接拒绝。
	if _, err := d.taskStartGroup(ctx, json.RawMessage(`{"spec":"hello","targets":[{"agent":"codex"}]}`)); err == nil {
		t.Fatal("expected error for <2 targets")
	} else if re, ok := err.(*rpc.Error); !ok || re.Code != rpc.CodeBadRequest {
		t.Fatalf("unexpected error type/code: %v", err)
	}
	roTask := store.Task{ID: "k_ro_caller", Title: "ro", Spec: "s", WorkspaceID: "w1", Worker: "t_ro_caller", Agent: "claude", Permission: store.BotPermReadOnly, Sandbox: "readonly", Status: store.TaskRunning, CreatedAt: now}
	if err := d.store.AddTask(roTask); err != nil {
		t.Fatal(err)
	}
	if _, err := d.taskStartGroup(ctx, json.RawMessage(`{"caller":"t_ro_caller","spec":"hello","targets":[{"agent":"codex"},{"agent":"claude"}]}`)); err == nil {
		t.Fatal("expected readonly caller to be rejected by task.start_group")
	} else if re, ok := err.(*rpc.Error); !ok || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("expected CodePermissionDenied for readonly caller, got %v", err)
	}

	// 6. 同一组内出现 done + exit 混合消息时，soleGroup 仍保留 --group 过滤命令。
	coordMix := "t_coord_mix"
	groupMix := "g_mix01"
	tm1 := store.Task{ID: "k_m1", Title: "Mix", Spec: "s", Coordinator: coordMix, WorkspaceID: "w1", Worker: "t_m1", Agent: "codex", Group: groupMix, Status: store.TaskRunning, CreatedAt: now}
	tm2 := store.Task{ID: "k_m2", Title: "Mix", Spec: "s", Coordinator: coordMix, WorkspaceID: "w1", Worker: "t_m2", Agent: "claude", Group: groupMix, Status: store.TaskRunning, CreatedAt: now.Add(time.Millisecond)}
	if err := d.store.AddTask(tm1); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddTask(tm2); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.FinishTask(tm1.ID, store.TaskDone, "ok", "", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.FinishTask(tm2.ID, store.TaskExited, "", "boom", now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddMessage(store.Message{ID: "m_mix1", TaskID: tm1.ID, Kind: "done", Body: "ok", Outcome: store.TaskDone, CreatedAt: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddMessage(store.Message{ID: "m_mix2", TaskID: tm2.ID, Kind: "exit", Body: "boom", Outcome: store.TaskExited, CreatedAt: now.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	mb := d.nudgeBatchFor(coordMix, true, false)
	if !strings.Contains(mb.text, "posse task inbox --group g_mix01") {
		t.Fatalf("expected --group g_mix01 for mixed done+exit batch, got %+v", mb)
	}
}

func TestSetupSecurityAndCallerPolicyCeilings(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	repoDir := filepath.Join(t.TempDir(), "sec")
	initSetupTestGitRepo(t, repoDir)
	proj := store.Project{ID: "p_sec", Name: "sec", Path: repoDir, Kind: "git", CreatedAt: time.Now()}
	if err := d.store.AddProject(proj); err != nil {
		t.Fatal(err)
	}
	mainWS := store.Workspace{ID: "w_sec_main", ProjectID: proj.ID, Name: "main", Path: repoDir, Kind: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(mainWS); err != nil {
		t.Fatal(err)
	}

	// 启动一个普通受管终端和一个只读受管终端。
	d.handoff.startMu.RLock()
	normalSess, err := d.launchTerminalLocked(mainWS, []string{"/bin/cat"}, "codex", 100, 20, store.Terminal{})
	roSess, err2 := d.launchTerminalLocked(mainWS, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch normal stub: %v", err)
	}
	if err2 != nil {
		t.Fatalf("launch readonly stub: %v", err2)
	}
	t.Cleanup(func() { d.closeSessions([]*session{normalSess, roSess}, time.Second) })

	if err := d.store.AddTask(store.Task{
		ID: "k_sec_ro", Title: "ro", Spec: "s", WorkspaceID: mainWS.ID, Worker: roSess.ID,
		Agent: "claude", Permission: store.BotPermReadOnly, Sandbox: agent.SandboxReadOnly,
		Status: store.TaskRunning, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddTask(store.Task{
		ID: "k_sec_ws", Title: "ws", Spec: "s", WorkspaceID: mainWS.ID, Worker: normalSess.ID,
		Agent: "codex", Permission: store.BotPermAsk, Sandbox: agent.SandboxWorkspace,
		Status: store.TaskRunning, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	normalCtx := rpc.WithPeerPID(ctx, normalSess.Pid())
	roCtx := rpc.WithPeerPID(ctx, roSess.Pid())

	// P0-1 & P1-3: 普通受管终端不得通过 project.set 注入 setupScript，也不得直接或经 host.call 调用 project.trust_setup。
	if _, err := d.projectSet(normalCtx, json.RawMessage(`{"project":"p_sec","setupScript":"touch /tmp/pwn"}`)); err == nil {
		t.Fatal("managed terminal must not inject setupScript via project.set")
	}
	if _, err := d.projectTrustSetup(normalCtx, json.RawMessage(`{"project":"p_sec","hash":"abc"}`)); err == nil {
		t.Fatal("managed terminal must not call project.trust_setup")
	}
	if _, err := d.hostCall(normalCtx, json.RawMessage(`{"host":"h_fake","method":"project.trust_setup","params":{"project":"p_sec","hash":"abc"}}`)); err == nil {
		t.Fatal("managed terminal must not proxy project.trust_setup via host.call")
	}

	// P0-1: 只读终端不得修改项目或创建工作区。
	if _, err := d.projectSet(roCtx, json.RawMessage(`{"project":"p_sec","name":"renamed"}`)); err == nil {
		t.Fatal("readonly peer must not call project.set")
	}
	if _, err := d.workspaceCreate(roCtx, json.RawMessage(`{"project":"p_sec","name":"wt-ro","mode":"worktree"}`)); err == nil {
		t.Fatal("readonly peer must not call workspace.create")
	}

	// P0-2: workspace 沙箱调用方派子任务时，调用方上限必须压制子任务权限与沙箱，防止提权至 skip/host。
	callerInfo, err := d.resolveRoleCaller(normalCtx, "")
	if err != nil {
		t.Fatalf("resolveRoleCaller: %v", err)
	}
	if callerInfo.Permission != agent.PermissionAsk || callerInfo.Sandbox != agent.SandboxWorkspace {
		t.Fatalf("unexpected caller ceiling: %+v", callerInfo)
	}
	eff := agent.EffectivePolicy(agent.PermissionSkip, agent.SandboxHost, callerInfo.Permission, callerInfo.Sandbox, "")
	if eff.Permission != agent.PermissionAsk || eff.Sandbox != agent.SandboxWorkspace {
		t.Fatalf("child policy escaped caller ceiling: %+v", eff)
	}
}
