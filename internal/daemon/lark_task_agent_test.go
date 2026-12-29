package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	migrated, err := migrateLarkConfigToRoles(d.cfg.Home, d.store)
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
