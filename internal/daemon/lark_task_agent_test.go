package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/lark"
	"posse/internal/store"
)

func TestLarkTaskAgentPermissionAndReconcileIsolation(t *testing.T) {
	d, w, _ := newDiscDaemon(t)

	roleDefault, err := d.store.SaveBot(store.Bot{
		Name:               "DefaultBot",
		Agent:              "antigravity",
		Permission:         store.BotPermSkip,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	roleTask, err := d.store.SaveBot(store.Bot{
		Name:               "TaskInvestigator",
		Agent:              "antigravity",
		Permission:         store.BotPermReadOnly,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	botCfg := lark.NormalizeBot(lark.BotConfig{
		ID:            "lbot_task",
		Name:          "Keke",
		Profile:       "cli_test",
		Enabled:       true,
		TargetBotID:   roleDefault.ID,
		WorkspaceID:   w.ID,
		TriggerPolicy: lark.TriggerSelf,
		GroupDefaults: &lark.GroupDefaultsConfig{
			TriggerPolicy: lark.TriggerSelf,
			MaxPermission: lark.PermSkip,
			OwnerBypass:   true,
		},
		TaskAgent: &lark.TaskAgentConfig{
			Enabled:       true,
			TargetBotID:   roleTask.ID,
			WorkspaceID:   w.ID,
			TrustPolicy:   lark.TaskTrustAllowlist,
			AllowedUsers:  []string{"ou_colleague"},
			MaxPermission: lark.PermReadOnly,
		},
	})
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots:          []lark.BotConfig{botCfg},
	}); err != nil {
		t.Fatal(err)
	}

	h := larkHost{d: d}
	binding, err := h.EnsureDiscussion(botCfg.EffectiveForTask(true), lark.TaskChatID("guid_abc"), "task", "排查任务", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion task: %v", err)
	}

	// P0-1 & P0-2：群默认 skip + ownerBypass=true 绝不能泄漏到 task 讨论
	if got := d.larkChatMaxPermission(binding.DiscussionKey); got != lark.PermReadOnly {
		t.Fatalf("larkChatMaxPermission(task) = %q, want readonly", got)
	}
	if d.larkChatOwnerBypass(binding.DiscussionKey) {
		t.Fatal("larkChatOwnerBypass(task) must be false even when groupDefaults.ownerBypass=true")
	}

	// P0-3：SyncTarget 无需 lark_cards 即可定位 task binding
	gotB, _, _, ok := h.SyncTarget(binding.DiscussionKey, "x_any", false)
	if !ok || gotB.ChatType != "task" || gotB.ChatID != lark.TaskChatID("guid_abc") {
		t.Fatalf("SyncTarget(task) = (%+v, ok=%v), want task binding", gotB, ok)
	}

	// P0-9：native 提示词针对 task 讨论使用 posse-task 而非 posse-lark
	disc, _ := d.store.Discussion(binding.DiscussionKey)
	member, _ := d.store.Member(binding.MemberID)
	prompt := nativeBotStartPromptForBinding(disc, member, store.ContextSource{Request: store.DiscMessage{Body: "检查日志"}}, w, &roleTask, "", "", true, binding.ChatType)
	if !strings.Contains(prompt, "posse-task") || strings.Contains(prompt, "posse-lark") {
		t.Fatalf("task native prompt should contain posse-task and omit posse-lark: %s", prompt)
	}

	// P0-5：保存一次修改群配置的 Bot 配置，不得把 task 讨论改绑成默认角色，也不得误杀白名单外部执行
	extIDs, err := h.PostFromLarkCaller(binding, "排查接口超时", "[Feishu Task]", nil, nil, false, "ou_colleague", "", "同事")
	if err != nil || len(extIDs) != 1 {
		t.Fatalf("PostFromLarkCaller external task: ids=%v err=%v", extIDs, err)
	}
	extExecID := extIDs[0]
	waitExec(t, d, extExecID, store.ExecRunning)

	nextBot := lark.CloneBot(botCfg)
	nextBot.GroupContextCount = 15 // 无关群字段变更
	d.reconcileLarkBotChanges(context.Background(), botCfg, nextBot)

	afterB, err := d.store.ActiveLarkBinding(botCfg.ID, lark.TaskChatID("guid_abc"))
	if err != nil {
		t.Fatalf("task binding should stay active after unrelated config save: %v", err)
	}
	afterM, err := d.store.Member(afterB.MemberID)
	if err != nil || afterM.BotID != roleTask.ID {
		t.Fatalf("task member role must stay TaskInvestigator (%s), got %+v err=%v", roleTask.ID, afterM, err)
	}
	afterX, err := d.store.Execution(extExecID)
	if err != nil || afterX.State != store.ExecRunning {
		t.Fatalf("allowed external task execution must keep running on unrelated save, got state=%q err=%v", afterX.State, err)
	}

	// 将 ou_colleague 移出 TaskAgent.AllowedUsers 后，其运行中执行必须被精准撤销
	revokedBot := lark.CloneBot(nextBot)
	revokedBot.TaskAgent.AllowedUsers = nil
	d.reconcileLarkBotChanges(context.Background(), nextBot, revokedBot)
	revokedX, err := d.store.Execution(extExecID)
	if err != nil || (revokedX.State != store.ExecStopped && revokedX.State != store.ExecCancelled) {
		t.Fatalf("removed task allowlist caller execution must be revoked, got state=%q err=%v", revokedX.State, err)
	}
}

func TestMigrateLarkConfigV5ToV6PreservesConfigAndCreatesBackup(t *testing.T) {
	d, _ := newTestDaemon(t)
	v5 := lark.Config{
		SchemaVersion: 5,
		Revision:      3,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{
			{ID: "b1", Name: "Keke", Profile: "cli_test", Enabled: true},
		},
	}
	if err := lark.SaveConfig(d.cfg.Home, v5); err != nil {
		t.Fatal(err)
	}
	migrated, err := migrateLarkConfig(d.cfg.Home, d.store)
	if err != nil {
		t.Fatalf("migrate v5->v6: %v", err)
	}
	if migrated.SchemaVersion != lark.CurrentSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", migrated.SchemaVersion, lark.CurrentSchemaVersion)
	}
	if _, err := os.Stat(filepath.Join(d.cfg.Home, "lark-bots.v5.bak.json")); err != nil {
		t.Fatalf("expected v5 backup file: %v", err)
	}
}

func TestLarkTaskBindingDowngradesOwnerPermissionOnExternalComment(t *testing.T) {
	d, w, _ := newDiscDaemon(t)

	botCfg := lark.NormalizeBot(lark.BotConfig{
		ID:             "lbot_task_esc",
		Name:           "Keke",
		Profile:        "cli_test",
		Enabled:        true,
		WorkspaceID:    w.ID,
		ApprovalChatID: "oc_ap",
		TaskAgent: &lark.TaskAgentConfig{
			Enabled:           true,
			WorkspaceID:       w.ID,
			TrustPolicy:       lark.TaskTrustAllowlist,
			AllowedUsers:      []string{"ou_ext"},
			MaxPermission:     lark.PermAsk,
			AllowFileDelivery: true,
		},
	})
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots:          []lark.BotConfig{botCfg},
	}); err != nil {
		t.Fatal(err)
	}

	h := larkHost{d: d}
	chatID := lark.TaskChatID("guid_esc_1")

	// 1. 主人创建任务：绑定为 owner，权限上限 ask，无 readonly 沙箱下限
	bOwner, err := h.EnsureDiscussion(botCfg.EffectiveForTask(true), chatID, "task", "主人任务", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion owner: %v", err)
	}
	if !bOwner.IsOwner {
		t.Fatal("expected initial owner task binding IsOwner=true")
	}
	if got := d.larkChatMaxPermission(bOwner.DiscussionKey); got != lark.PermAsk {
		t.Fatalf("owner task maxPermission = %q, want ask", got)
	}

	// 2. 外部白名单同事在该任务上评论：必须立即将 task 绑定降级为非主人（readonly + readonly sandbox）
	bExt, err := h.EnsureDiscussion(botCfg.EffectiveForTask(false), chatID, "task", "主人任务", false)
	if err != nil {
		t.Fatalf("EnsureDiscussion external: %v", err)
	}
	if bExt.IsOwner {
		t.Fatal("task binding stayed IsOwner=true after external user comment")
	}
	if got := d.larkChatMaxPermission(bExt.DiscussionKey); got != lark.PermReadOnly {
		t.Fatalf("larkChatMaxPermission after external comment = %q, want readonly", got)
	}
	if got := d.larkChatMinSandbox(bExt.DiscussionKey); got != lark.SandboxReadOnly {
		t.Fatalf("larkChatMinSandbox after external comment = %q, want readonly", got)
	}

	// 3. 已被外部输入污染的任务讨论，即使主人后续评论也不得重新提权回 IsOwner=true
	bOwnerAgain, err := h.EnsureDiscussion(botCfg.EffectiveForTask(true), chatID, "task", "主人任务", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion owner again: %v", err)
	}
	if bOwnerAgain.IsOwner {
		t.Fatal("tainted external task binding must not escalate back to IsOwner=true")
	}

	// 4. 空闲主人热 worker 在外部评论降级时必须立即 ReleaseWorker 解绑
	chatIdle := lark.TaskChatID("guid_esc_idle")
	bIdle, err := h.EnsureDiscussion(botCfg.EffectiveForTask(true), chatIdle, "task", "空闲热 worker 任务", true)
	if err != nil {
		t.Fatal(err)
	}
	_, xsIdle, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: bIdle.DiscussionKey, Body: "owner turn", Target: bIdle.MemberID, Targets: []string{bIdle.MemberID},
		ClientID: "c-idle-1", At: time.Now(),
	})
	if err != nil || len(xsIdle) != 1 {
		t.Fatalf("post idle round: %v", err)
	}
	idleTaskID := store.NewID("k_")
	idleX, ok, err := d.claimExecution(store.ClaimInput{Exec: xsIdle[0].ID, TaskID: idleTaskID, At: time.Now()})
	if err != nil || !ok {
		t.Fatalf("claim idle round: ok=%v err=%v", ok, err)
	}
	if err := d.store.BindWorker(idleX.ID, store.Task{
		ID: idleTaskID, Title: "idle", Agent: "claude", WorkspaceID: w.ID,
		Worker: "t_warm_owner", Status: store.TaskRunning, DiscussionID: bIdle.DiscussionKey, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.AckContext(idleX.ID, 0, idleX.ContextLen); err != nil {
		t.Fatal(err)
	}
	idleTk, err := d.store.Task(idleTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.discDone(idleTk, taskDoneParams{
		Task: idleTaskID, Caller: idleTk.Worker, Execution: idleX.ID, Body: "done",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.EnsureDiscussion(botCfg.EffectiveForTask(false), chatIdle, "task", "空闲热 worker 任务", false); err != nil {
		t.Fatal(err)
	}
	if mAfter, err := d.store.Member(bIdle.MemberID); err != nil || mAfter.Worker != "" || mAfter.TaskID != "" {
		t.Fatalf("idle owner warm worker must be released on external downgrade, got %+v err=%v", mAfter, err)
	}

	// 5. 主人轮次处于 ExecStarting 窗口（m.Worker==""）时外部评论降级：必须置 ApplyPending=true 且经 BindWorker 后仍保留
	chatStart := lark.TaskChatID("guid_esc_starting")
	bStart, err := h.EnsureDiscussion(botCfg.EffectiveForTask(true), chatStart, "task", "启动中任务", true)
	if err != nil {
		t.Fatal(err)
	}
	_, xsStart, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: bStart.DiscussionKey, Body: "owner starting", Target: bStart.MemberID, Targets: []string{bStart.MemberID},
		ClientID: "c-start-1", At: time.Now(),
	})
	if err != nil || len(xsStart) != 1 {
		t.Fatalf("post starting round: %v", err)
	}
	startTaskID := store.NewID("k_")
	startX, ok, err := d.claimExecution(store.ClaimInput{Exec: xsStart[0].ID, TaskID: startTaskID, At: time.Now()})
	if err != nil || !ok || startX.State != store.ExecStarting {
		t.Fatalf("claim starting round: x=%+v ok=%v err=%v", startX, ok, err)
	}
	if _, err := h.EnsureDiscussion(botCfg.EffectiveForTask(false), chatStart, "task", "启动中任务", false); err != nil {
		t.Fatal(err)
	}
	if err := d.store.BindWorker(startX.ID, store.Task{
		ID: startTaskID, Title: "starting", Agent: "claude", WorkspaceID: w.ID,
		Worker: "t_starting_owner", Status: store.TaskRunning, DiscussionID: bStart.DiscussionKey, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if mAfterBind, err := d.store.Member(bStart.MemberID); err != nil || !mAfterBind.ApplyPending {
		t.Fatalf("starting owner worker must retain ApplyPending=true after BindWorker, got %+v err=%v", mAfterBind, err)
	}
}

func TestLarkTaskEnqueueIdempotentStopAndNativeSessionClear(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	botCfg := lark.NormalizeBot(lark.BotConfig{
		ID:          "lbot_ctrl_daemon",
		Name:        "Keke",
		Profile:     "cli_test",
		Enabled:     true,
		WorkspaceID: w.ID,
		TaskAgent: &lark.TaskAgentConfig{
			Enabled:      true,
			WorkspaceID:  w.ID,
			TrustPolicy:  lark.TaskTrustAllowlist,
			AllowedUsers: []string{"ou_ext"},
		},
	})
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots:          []lark.BotConfig{botCfg},
	}); err != nil {
		t.Fatal(err)
	}

	h := larkHost{d: d}
	b, err := h.EnsureDiscussion(botCfg.EffectiveForTask(true), lark.TaskChatID("guid_idem"), "task", "受控测试", true)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 稳定 clientID 重复入队返回同一个 execID，绝不双派
	x1, err := h.EnqueueTaskOnce(b, "lark-task-idem-1", "测试正文", "[Feishu Task]", nil, true, "ou_owner", "cli_test", "")
	if err != nil || x1 == "" {
		t.Fatalf("EnqueueTaskOnce #1: x1=%q err=%v", x1, err)
	}
	x1Dup, err := h.EnqueueTaskOnce(b, "lark-task-idem-1", "测试正文", "[Feishu Task]", nil, true, "ou_owner", "cli_test", "")
	if err != nil || x1Dup != x1 {
		t.Fatalf("EnqueueTaskOnce dup = (%q, %v), want %q", x1Dup, err, x1)
	}

	// 2. 条件停止精确取消/停掉该 execID
	stopRes, err := h.StopTaskExecIfCurrent(x1, "stopped by test")
	if err != nil {
		t.Fatalf("StopTaskExecIfCurrent: %v", err)
	}
	if stopRes.Outcome != store.TaskStopCancelled && stopRes.Outcome != store.TaskStopStoppedActive {
		t.Fatalf("unexpected stop outcome: %+v", stopRes)
	}

	// 3. 写入 native_session_id 后由外部评论触发降级：必须清除 native_session_id 防跨信任复用上下文
	if err := d.store.UpdateMemberNativeSession(b.MemberID, "antigravity", "sess_owner_priv", "/tmp/t.jsonl", w.Path); err != nil {
		t.Fatal(err)
	}
	if _, err := h.EnsureDiscussion(botCfg.EffectiveForTask(false), lark.TaskChatID("guid_idem"), "task", "受控测试", false); err != nil {
		t.Fatal(err)
	}
	mAfter, err := d.store.Member(b.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	if mAfter.NativeSessionID != "" {
		t.Fatalf("external downgrade must clear NativeSessionID, got %q", mAfter.NativeSessionID)
	}
}
