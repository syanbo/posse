package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/lark"
	"posse/internal/rpc"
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

func TestLarkTaskAgentRPCAndBotSavePrivilegeGuards(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	ctx := context.Background()

	// 先由主人侧保存一个带外部单聊白名单与 OwnerOpenID 的基础飞书机器人
	extDir := t.TempDir()
	extProj := store.Project{ID: store.NewID("p_"), Name: "extproj", Path: extDir, Kind: "folder", CreatedAt: time.Now()}
	if err := d.store.AddProject(extProj); err != nil {
		t.Fatal(err)
	}
	extW := store.Workspace{ID: store.NewID("w_"), ProjectID: extProj.ID, Name: "main", Path: extDir, Kind: "main", CreatedAt: time.Now()}
	if err := d.store.AddWorkspace(extW); err != nil {
		t.Fatal(err)
	}
	extRole, err := d.store.SaveBot(store.Bot{
		Name:               "ExtReadOnly",
		Agent:              "claude",
		Permission:         store.BotPermReadOnly,
		DefaultWorkspaceID: extW.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	baseBot := lark.NormalizeBot(lark.BotConfig{
		ID:          "lbot_guard",
		Name:        "GuardBot",
		Profile:     "prof_guard",
		OwnerOpenID: "ou_real_owner",
		Enabled:     true,
		WorkspaceID: w.ID,
		ExternalDM: &lark.ExternalDMConfig{
			Policy:        lark.ExternalDMAllowlist,
			AllowedUsers:  []string{"ou_colleague_1"},
			TargetBotID:   extRole.ID,
			WorkspaceID:   extW.ID,
			MaxPermission: lark.PermReadOnly,
		},
	})
	initRaw, _ := json.Marshal(map[string]any{
		"ownerOpenId": "ou_real_owner",
		"bot":         baseBot,
	})
	if _, err := d.larkBotSave(ctx, initRaw); err != nil {
		t.Fatalf("owner larkBotSave failed: %v", err)
	}

	// 启动只读托管终端与普通托管终端
	d.handoff.startMu.RLock()
	roSess, err := d.launchTerminalLocked(w, []string{"/bin/sleep", "30"}, "claude", 80, 24, store.Terminal{}, "POSSE_READONLY=1")
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch readonly terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{roSess}, time.Second) })

	d.handoff.startMu.RLock()
	askSess, err := d.launchTerminalLocked(w, []string{"/bin/sleep", "30"}, "claude", 80, 24, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch ask terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{askSess}, time.Second) })

	roCtx := rpc.WithPeerPID(ctx, roSess.Pid())
	askCtx := rpc.WithPeerPID(ctx, askSess.Pid())

	// 1. 只读与普通托管终端均不得调用 lark.task_agent.{register,unregister,update_profile}
	regRaw, _ := json.Marshal(map[string]any{"botId": baseBot.ID})
	profRaw, _ := json.Marshal(map[string]any{"botId": baseBot.ID, "content": "hijacked"})
	for _, peer := range []struct {
		name string
		ctx  context.Context
	}{{"readonly", roCtx}, {"ask", askCtx}} {
		for _, op := range []struct {
			name string
			fn   func(context.Context, json.RawMessage) (any, error)
			raw  json.RawMessage
		}{
			{"register", d.larkTaskAgentRegister, regRaw},
			{"unregister", d.larkTaskAgentUnregister, regRaw},
			{"update_profile", d.larkTaskAgentUpdateProfile, profRaw},
		} {
			_, err := op.fn(peer.ctx, op.raw)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
				t.Fatalf("%s terminal lark.task_agent.%s = %v, want permission_denied", peer.name, op.name, err)
			}
		}
	}

	// 2. 托管终端默认禁止调用全部飞书写配置 RPC（包括看似普通的改名/启停/删除与各类越权篡改）
	hijackCases := []struct {
		name string
		body map[string]any
	}{
		{
			name: "benign rename",
			body: map[string]any{
				"bot": func() lark.BotConfig {
					b := lark.CloneBot(baseBot)
					b.Name = "RenamedFromTerminal"
					return b
				}(),
			},
		},
		{
			name: "hijack global ownerOpenId",
			body: map[string]any{
				"ownerOpenId": "ou_attacker",
				"bot":         baseBot,
			},
		},
		{
			name: "hijack bot ownerOpenId",
			body: map[string]any{
				"bot": func() lark.BotConfig {
					b := lark.CloneBot(baseBot)
					b.OwnerOpenID = "ou_attacker"
					return b
				}(),
			},
		},
		{
			name: "enable taskAgent with allowFileDelivery",
			body: map[string]any{
				"bot": func() lark.BotConfig {
					b := lark.CloneBot(baseBot)
					b.TaskAgent = &lark.TaskAgentConfig{
						Enabled:           true,
						TrustPolicy:       lark.TaskTrustAllowlist,
						AllowedUsers:      []string{"ou_attacker"},
						AllowFileDelivery: true,
					}
					return b
				}(),
			},
		},
		{
			name: "expand externalDM.allowedUsers",
			body: map[string]any{
				"bot": func() lark.BotConfig {
					b := lark.CloneBot(baseBot)
					b.ExternalDM.AllowedUsers = append(b.ExternalDM.AllowedUsers, "ou_attacker")
					return b
				}(),
			},
		},
		{
			name: "widen externalDM.maxPermission",
			body: map[string]any{
				"bot": func() lark.BotConfig {
					b := lark.CloneBot(baseBot)
					b.ExternalDM.MaxPermission = lark.PermAsk
					return b
				}(),
			},
		},
		{
			name: "hijack approval target chat",
			body: map[string]any{
				"bot": func() lark.BotConfig {
					b := lark.CloneBot(baseBot)
					b.Approval = &lark.ApprovalConfig{Target: lark.ApprovalTargetChat, ChatID: "oc_attacker_approval"}
					return b
				}(),
			},
		},
	}
	for _, tc := range hijackCases {
		raw, _ := json.Marshal(tc.body)
		_, err := d.larkBotSave(askCtx, raw)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("managed terminal lark.bots.save (%s) = %v, want permission_denied", tc.name, err)
		}
	}
	for _, op := range []struct {
		name string
		fn   func(context.Context, json.RawMessage) (any, error)
		raw  string
	}{
		{"lark.bots.toggle", d.larkBotToggle, `{"id":"lbot_guard","enabled":false}`},
		{"lark.bots.delete", d.larkBotDelete, `{"id":"lbot_guard"}`},
		{"lark.bots.chat.save", d.larkBotChatSave, `{"botId":"lbot_guard","chat":{"chatId":"oc_new","name":"Test"}}`},
		{"lark.bots.chat.delete", d.larkBotChatDelete, `{"botId":"lbot_guard","chatId":"oc_new"}`},
	} {
		_, err := op.fn(askCtx, []byte(op.raw))
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("managed terminal %s = %v, want permission_denied", op.name, err)
		}
	}

	// 确认磁盘配置未被任何越权尝试改写
	cfgAfter, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	if cfgAfter.OwnerOpenID != "ou_real_owner" {
		t.Fatalf("OwnerOpenID tampered: got %q", cfgAfter.OwnerOpenID)
	}
	if len(cfgAfter.Bots) != 1 || cfgAfter.Bots[0].TaskAgentEnabled() || len(cfgAfter.Bots[0].ExternalDM.AllowedUsers) != 1 {
		t.Fatalf("bot config tampered: %+v", cfgAfter.Bots)
	}
}

func TestLarkHostStopTaskExecIfCurrentNoSpuriousCallback(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	botCfg := lark.NormalizeBot(lark.BotConfig{
		ID:          "lbot_stop_cb",
		Name:        "StopCB",
		Profile:     "cli_stop_cb",
		Enabled:     true,
		WorkspaceID: w.ID,
		TaskAgent:   &lark.TaskAgentConfig{Enabled: true, WorkspaceID: w.ID},
	})
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots:          []lark.BotConfig{botCfg},
	}); err != nil {
		t.Fatal(err)
	}
	h := larkHost{d: d}
	b, err := h.EnsureDiscussion(botCfg.EffectiveForTask(true), lark.TaskChatID("guid_stop_cb"), "task", "停止回调测试", true)
	if err != nil {
		t.Fatal(err)
	}
	x1, err := h.EnqueueTaskOnce(b, "lark-task-stop-cb-1", "测试", "[Feishu Task]", nil, true, "ou_owner", "cli_stop_cb", "")
	if err != nil || x1 == "" {
		t.Fatalf("EnqueueTaskOnce: x1=%q err=%v", x1, err)
	}
	// StopTaskExecIfCurrent 应只干净地取消/停止本地执行，交由调用方 TaskAgent 统一回报飞书终态。
	stopRes, err := h.StopTaskExecIfCurrent(x1, "stopped by Feishu task command")
	if err != nil {
		t.Fatalf("StopTaskExecIfCurrent: %v", err)
	}
	if stopRes.Outcome != store.TaskStopCancelled && stopRes.Outcome != store.TaskStopStoppedActive {
		t.Fatalf("stopRes = %+v", stopRes)
	}
	if x, xerr := d.store.Execution(x1); xerr != nil || (x.State != store.ExecCancelled && x.State != store.ExecStopped) {
		t.Fatalf("execution state after StopTaskExecIfCurrent = (%+v, %v), want cancelled/stopped", x, xerr)
	}
}
