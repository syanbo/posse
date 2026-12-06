package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestPhase2RolePolicySnapshotAndGrokReadOnlyRejected(t *testing.T) {
	d, _ := newTestDaemon(t)

	// 1. 拒绝 grok + readonly 角色定义
	badRaw, _ := json.Marshal(roleSaveParams{
		Name:       "Bad Grok RO",
		Agent:      "grok",
		Permission: store.RolePermReadOnly,
	})
	if _, err := d.roleSave(context.Background(), badRaw); err == nil {
		t.Fatal("grok + readonly role should be rejected")
	}

	// 2. 正常保存角色自动写出 $POSSE_HOME/role-policies.json，更新与删除均实时同步
	saveRaw, _ := json.Marshal(roleSaveParams{
		Name:           "Docs Writer",
		Agent:          "claude",
		Permission:     store.RolePermAsk,
		WritePaths:     []string{"docs/**"},
		ReadOnlyHosts:  []string{"api.example.com"},
		TrustedScripts: []string{"/usr/local/bin/diag.sh"},
	})
	res, err := d.roleSave(context.Background(), saveRaw)
	if err != nil {
		t.Fatalf("roleSave: %v", err)
	}
	saved := res.(roleSaveResult).Role

	entry, ok, err := agent.LoadRolePolicy(d.cfg.Home, saved.ID)
	if err != nil || !ok {
		t.Fatalf("LoadRolePolicy after save: ok=%v err=%v", ok, err)
	}
	if !slices.Equal(entry.WritePaths, []string{"docs/**"}) || entry.Permission != store.RolePermAsk {
		t.Fatalf("unexpected policy entry: %+v", entry)
	}

	delRaw, _ := json.Marshal(map[string]string{"id": saved.ID})
	if _, err := d.roleDelete(context.Background(), delRaw); err != nil {
		t.Fatalf("roleDelete: %v", err)
	}
	if _, ok, err := agent.LoadRolePolicy(d.cfg.Home, saved.ID); err != nil || ok {
		t.Fatalf("deleted role should be removed from role-policies.json: ok=%v err=%v", ok, err)
	}
}

func TestPhase2TaskStartWithRoleAndRestoreNoEscalation(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.agents.installed = []string{"claude", "codex", "grok", "antigravity"}

	projDir := t.TempDir()
	proj := store.Project{ID: "p_trole", Name: "trole", Path: projDir, Kind: "folder", CreatedAt: time.Now()}
	if err := d.store.AddProject(proj); err != nil {
		t.Fatal(err)
	}
	ws := store.Workspace{ID: "w_trole", ProjectID: proj.ID, Name: "main", Path: projDir, Kind: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(ws); err != nil {
		t.Fatal(err)
	}

	// 保存只读角色与长期记忆
	roRole, err := d.store.SaveRole(store.Role{
		Name:        "Security Auditor",
		Description: "Audit code strictly without editing repository files.",
		Agent:       "claude",
		Model:       "opus",
		Effort:      "high",
		Permission:  store.RolePermReadOnly,
		Skills:      []string{"security-check"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.writeRoleMemory(roRole.ID, "- Always check SQL injection"); err != nil {
		t.Fatal(err)
	}

	// 1. 校验 workerPromptWithRole 完整注入角色职责、Skills、记忆
	prompt := workerPromptWithRole(store.Task{ID: "k_test1", Agent: "claude", Spec: "Review auth.go"}, ws, &roRole, d.roleSoulText(roRole.ID), d.roleMemorySection(roRole.ID))
	for _, want := range []string{"Security Auditor", "Audit code strictly", "security-check", "Always check SQL injection", "Review auth.go"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("worker prompt missing %q:\n%s", want, prompt)
		}
	}

	// 2. taskStart 拒绝将 readonly 角色覆盖到 grok 引擎
	badStart, _ := json.Marshal(taskStartParams{
		Workspace: ws.ID,
		Role:      roRole.Name,
		Agent:     "grok",
		Spec:      "Audit auth",
	})
	if _, err := d.taskStart(context.Background(), badStart); err == nil {
		t.Fatal("taskStart with readonly role + grok should be rejected")
	}

	// 3. 验证 restoreLaunchOptions：保留 Worker=true 与任务权限快照，角色被删除后原 readonly 任务绝不提权为 ask
	termRO := store.Terminal{ID: "t_ro_worker", WorkspaceID: ws.ID, Agent: "codex", RoleID: roRole.ID, State: "lost", CreatedAt: time.Now()}
	if err := d.store.AddTerminal(termRO); err != nil {
		t.Fatal(err)
	}
	taskRO := store.Task{
		ID:          "k_ro_restore",
		Title:       "RO Audit",
		Spec:        "Audit",
		WorkspaceID: ws.ID,
		Worker:      termRO.ID,
		Agent:       "codex",
		RoleID:      roRole.ID,
		Permission:  store.RolePermReadOnly,
		Status:      store.TaskRunning,
		CreatedAt:   time.Now(),
	}
	if err := d.store.AddTask(taskRO); err != nil {
		t.Fatal(err)
	}

	// 角色存在时
	m1, env1 := d.restoreLaunchOptions(termRO, ws)
	if !m1.Worker || m1.Permission != agent.PermissionReadOnly || m1.NotesDir != filepath.Join(projDir, ".posse", "tasks", taskRO.ID) {
		t.Fatalf("restore with live role unexpected: %+v", m1)
	}
	if !slices.Contains(env1, "POSSE_READONLY=1") || !slices.Contains(env1, "POSSE_ROLE_ID="+roRole.ID) || !slices.Contains(env1, "POSSE_TASK_ID="+taskRO.ID) {
		t.Fatalf("restore env unexpected: %v", env1)
	}

	// 删除角色后：原 readonly 任务必须维持 PermissionReadOnly + POSSE_READONLY=1，绝不提权到 ask
	if err := d.store.DeleteRole(roRole.ID); err != nil {
		t.Fatal(err)
	}
	m2, env2 := d.restoreLaunchOptions(termRO, ws)
	if !m2.Worker || m2.Permission != agent.PermissionReadOnly {
		t.Fatalf("deleted role escalated readonly task: %+v", m2)
	}
	if !slices.Contains(env2, "POSSE_READONLY=1") {
		t.Fatalf("deleted role lost POSSE_READONLY=1: %v", env2)
	}

	// 原 skip 任务在角色被删除后降级为 ask（不继续自动跳过）
	skipRole, err := d.store.SaveRole(store.Role{Name: "Auto Fixer", Agent: "claude", Permission: store.RolePermSkip})
	if err != nil {
		t.Fatal(err)
	}
	termSkip := store.Terminal{ID: "t_skip_worker", WorkspaceID: ws.ID, Agent: "claude", RoleID: skipRole.ID, State: "lost", CreatedAt: time.Now()}
	if err := d.store.AddTerminal(termSkip); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddTask(store.Task{
		ID: "k_skip_restore", Title: "Fix", Spec: "Fix", WorkspaceID: ws.ID, Worker: termSkip.ID,
		Agent: "claude", RoleID: skipRole.ID, Permission: store.RolePermSkip, Status: store.TaskRunning, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.DeleteRole(skipRole.ID); err != nil {
		t.Fatal(err)
	}
	m3, _ := d.restoreLaunchOptions(termSkip, ws)
	if !m3.Worker || m3.Permission != agent.PermissionAsk {
		t.Fatalf("deleted skip role should downgrade to ask with Worker=true, got %+v", m3)
	}
}

func TestPhase2ScheduleRoleBindingDynamicModelAndDeleteGuard(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.agents.installed = []string{"claude", "codex"}

	projDir := t.TempDir()
	proj := store.Project{ID: "p_srole", Name: "srole", Path: projDir, Kind: "folder", CreatedAt: time.Now()}
	if err := d.store.AddProject(proj); err != nil {
		t.Fatal(err)
	}
	ws := store.Workspace{ID: "w_srole", ProjectID: proj.ID, Name: "main", Path: projDir, Kind: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(ws); err != nil {
		t.Fatal(err)
	}

	role, err := d.store.SaveRole(store.Role{
		Name:        "Nightly Inspector",
		Description: "Inspect error logs and report regressions.",
		Agent:       "claude",
		Model:       "sonnet",
		Permission:  store.RolePermReadOnly,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. role 与 shell 互斥
	badCreate, _ := json.Marshal(scheduleCreateParams{
		Name:      "Invalid Shell Role",
		Expr:      "0 9 * * *",
		Workspace: ws.ID,
		Role:      role.Name,
		Agent:     store.ScheduleAgentShell,
		Prompt:    "echo hi",
	})
	if _, err := d.scheduleCreate(context.Background(), badCreate); err == nil {
		t.Fatal("scheduleCreate with role + shell should be rejected")
	}

	// 2. 仅传 --role（不传 agent/permission）创建定时任务
	createRaw, _ := json.Marshal(scheduleCreateParams{
		Name:      "Nightly Audit",
		Expr:      "0 9 * * *",
		Workspace: ws.ID,
		Role:      role.Name,
		Prompt:    "Check latest commits",
	})
	createdAny, err := d.scheduleCreate(context.Background(), createRaw)
	if err != nil {
		t.Fatalf("scheduleCreate: %v", err)
	}
	created := createdAny.(scheduleInfo)
	if created.RoleID != role.ID || created.Agent != "claude" || created.Permission != store.RolePermReadOnly || created.Model != "sonnet" {
		t.Fatalf("unexpected created schedule: %+v", created)
	}

	// 3. 删除仍被定时任务引用的角色必须被拦截并返回 CodeConflict
	delRaw, _ := json.Marshal(map[string]string{"id": role.ID})
	_, err = d.roleDelete(context.Background(), delRaw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
		t.Fatalf("roleDelete referenced by schedule should return CodeConflict, got %v", err)
	}

	// 4. 修改角色模型后，下次定时任务执行自动使用新模型且带上 POSSE_ROLE_ID 与 POSSE_READONLY=1
	role.Model = "opus"
	if _, err := d.store.SaveRole(role); err != nil {
		t.Fatal(err)
	}
	launched := make(chan struct {
		sc     store.Schedule
		prompt string
		env    []string
	}, 1)
	d.sched.launch = func(w store.Workspace, sc store.Schedule, run store.ScheduleRun, prompt string, env ...string) (*session, error) {
		launched <- struct {
			sc     store.Schedule
			prompt string
			env    []string
		}{sc: sc, prompt: prompt, env: slices.Clone(env)}
		return nil, errors.New("stubbed stop after capture")
	}

	run := store.ScheduleRun{
		ID:          store.NewID("sr_"),
		ScheduleID:  created.ID,
		TriggerKind: store.ScheduleTriggerManual,
		ScheduledAt: time.Now(),
		Status:      store.ScheduleRunQueued,
		CreatedAt:   time.Now(),
	}
	if _, err := d.store.AddScheduleRun(run); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.executeScheduleRun(ctx, cancel, created.Schedule, run)

	select {
	case got := <-launched:
		if got.sc.Model != "opus" {
			t.Fatalf("expected updated role model opus, got %q", got.sc.Model)
		}
		if !slices.Contains(got.env, "POSSE_ROLE_ID="+role.ID) || !slices.Contains(got.env, "POSSE_READONLY=1") {
			t.Fatalf("expected POSSE_ROLE_ID and POSSE_READONLY=1, got %v", got.env)
		}
		if !strings.Contains(got.prompt, "Nightly Inspector") || !strings.Contains(got.prompt, "Inspect error logs") {
			t.Fatalf("schedule prompt missing role details:\n%s", got.prompt)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for schedule launch")
	}

	// 5. 若底层角色缺失，运行时必须 fail-closed 失败而非裸跑
	if err := d.store.DeleteRole(role.ID); err != nil {
		t.Fatal(err)
	}
	run2 := store.ScheduleRun{
		ID:          store.NewID("sr_"),
		ScheduleID:  created.ID,
		TriggerKind: store.ScheduleTriggerManual,
		ScheduledAt: time.Now(),
		Status:      store.ScheduleRunQueued,
		CreatedAt:   time.Now(),
	}
	if _, err := d.store.AddScheduleRun(run2); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	d.executeScheduleRun(ctx2, cancel2, created.Schedule, run2)
	gotRun2, err := d.store.ScheduleRun(run2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotRun2.Status != store.ScheduleRunFailed || !strings.Contains(gotRun2.Summary, "not found") {
		t.Fatalf("missing bound role should fail-closed run, got status=%s summary=%q", gotRun2.Status, gotRun2.Summary)
	}
}
