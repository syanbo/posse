package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestRoleDualFilesMigrationAndAtomicAppend(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	soulText := "# Soul: Reviewer\n- Direct, evidence-first review."
	raw, _ := json.Marshal(botSaveParams{
		Name:        "Soul Reviewer",
		Description: "One-line summary",
		Agent:       "claude",
		Permission:  store.BotPermReadOnly,
		Color:       2,
		Soul:        &soulText,
	})
	res, err := d.botSave(ctx, raw)
	if err != nil {
		t.Fatalf("botSave with soul: %v", err)
	}
	saved := res.(botSaveResult).Bot

	// 写入初始记忆并验证读取与原子 append（自动补 `- ` 前缀）
	newMemPath := filepath.Join(d.cfg.Home, "bots", saved.ID, "MEMORY.md")
	if err := os.MkdirAll(filepath.Dir(newMemPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newMemPath, []byte("- initial lesson\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	gotAny, err := d.botMemoryGet(ctx, roleStage1JSON(t, botMemoryParams{ID: saved.ID}))
	if err != nil {
		t.Fatalf("botMemoryGet: %v", err)
	}
	if gotAny.(botMemoryResult).Content != "- initial lesson" {
		t.Fatalf("memory content = %q", gotAny.(botMemoryResult).Content)
	}

	// 服务端原子 append：保留旧记录 + 自动补 `- ` 前缀
	appAny, err := d.botMemorySet(ctx, roleStage1JSON(t, botMemoryParams{
		ID:      saved.ID,
		Mode:    "append",
		Content: "new lesson",
	}))
	if err != nil {
		t.Fatalf("botMemorySet append: %v", err)
	}
	gotApp := appAny.(botMemoryResult).Content
	if gotApp != "- initial lesson\n- new lesson" {
		t.Fatalf("appended content = %q", gotApp)
	}
	if _, err := os.Stat(newMemPath); err != nil {
		t.Fatalf("memory file missing: %v", err)
	}

	// 幂等精确行去重
	dupAny, err := d.botMemorySet(ctx, roleStage1JSON(t, botMemoryParams{
		ID:      saved.ID,
		Mode:    "append",
		Content: "- new lesson",
	}))
	if err != nil {
		t.Fatalf("duplicate append: %v", err)
	}
	if dupAny.(botMemoryResult).Content != "- initial lesson\n- new lesson" {
		t.Fatalf("duplicate append not deduplicated: %q", dupAny.(botMemoryResult).Content)
	}

	// 并发 append 无丢失无数据竞争
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		note := "concurrent note " + string(rune('A'+i))
		go func(n string) {
			defer wg.Done()
			if _, _, err := d.appendBotMemory(saved.ID, n); err != nil {
				t.Errorf("concurrent append %q: %v", n, err)
			}
		}(note)
	}
	wg.Wait()
	finalMem, _, err := d.readBotMemory(saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		want := "- concurrent note " + string(rune('A'+i))
		if !strings.Contains(finalMem, want) {
			t.Fatalf("missing concurrent entry %q in %q", want, finalMem)
		}
	}

	// 删除机器人一并清理 bots/<id>/
	if _, err := d.botDelete(ctx, roleStage1JSON(t, map[string]string{"id": saved.ID})); err != nil {
		t.Fatalf("botDelete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.cfg.Home, "bots", saved.ID)); !os.IsNotExist(err) {
		t.Fatalf("bot dir should be deleted, stat err=%v", err)
	}
}

func TestRoleSoulInjectionAndLegacyDeduplication(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 1. 新机器人带 SOUL.md：botBrief / discWorkerPrompt / renderContext / workerPromptWithBot 均注入 SOUL.md
	soul := "# Soul: Architect\n- Conclusions first."
	res, err := d.botSave(ctx, roleStage1JSON(t, botSaveParams{
		Name:        "Arch Soul",
		Description: "Short summary",
		Agent:       "claude",
		Permission:  store.BotPermReadOnly,
		Soul:        &soul,
	}))
	if err != nil {
		t.Fatal(err)
	}
	rNew := res.(botSaveResult).Bot

	brief := d.botBrief(rNew.ID)
	if !strings.Contains(brief, "Bot Summary: Short summary") || !strings.Contains(brief, "Bot Soul & Instructions:\n# Soul: Architect") {
		t.Fatalf("unexpected botBrief: %q", brief)
	}
	discText, _ := renderContext(store.ContextSource{
		Discussion: store.Discussion{Key: "d1", Title: "Design"},
		Member:     store.Member{ID: "m1", Name: rNew.Name, Agent: "claude", BotID: rNew.ID},
		Exec:       store.Execution{ID: "x1"},
		Members:    []store.Member{{ID: "m1", Name: rNew.Name, Agent: "claude", BotID: rNew.ID}},
		Bots:       []store.Bot{rNew},
		BotSoul:    d.botSoulText(rNew.ID),
	})
	if !strings.Contains(discText, "Bot Soul & Instructions:\n# Soul: Architect") {
		t.Fatalf("renderContext missing SOUL.md: %q", discText)
	}

	// 2. 无 SOUL.md 的机器人：回退注入 Description 作为 Bot Instructions
	legacyDesc := "Legacy multi-line instructions\nLine two."
	resOld, err := d.botSave(ctx, roleStage1JSON(t, botSaveParams{
		Name:        "Desc Only Bot",
		Description: legacyDesc,
		Agent:       "claude",
		Permission:  store.BotPermAsk,
	}))
	if err != nil {
		t.Fatal(err)
	}
	rOld := resOld.(botSaveResult).Bot

	oldDisc, _ := renderContext(store.ContextSource{
		Discussion: store.Discussion{Key: "d2", Title: "Legacy"},
		Member:     store.Member{ID: "m2", Name: rOld.Name, Agent: "claude", BotID: rOld.ID},
		Exec:       store.Execution{ID: "x2"},
		Members:    []store.Member{{ID: "m2", Name: rOld.Name, Agent: "claude", BotID: rOld.ID}},
		Bots:       []store.Bot{rOld},
		BotSoul:    d.botSoulText(rOld.ID),
	})
	if !strings.Contains(oldDisc, "Bot Instructions:\n"+legacyDesc) {
		t.Fatalf("renderContext should fall back to Description: %q", oldDisc)
	}
	oldBrief := d.botBrief(rOld.ID)
	if !strings.Contains(oldBrief, "Bot Instructions:\n"+legacyDesc) {
		t.Fatalf("botBrief should fall back to Description: %q", oldBrief)
	}
}

func TestRoleUsageDetailAndGenerateGrokDowngrade(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	// 1. bot.generate 拆出 soul 且自动把 grok + readonly 降级为 ask
	d.botGenRunner = func(_ context.Context, _ string, _ string) (string, error) {
		return `{"name":"Grok Guard","description":"One-line audit summary","soul":"# Soul: Grok Guard\n- Concise.","agent":"grok","permission":"readonly","color":1,"writePaths":["docs/**"]}`, nil
	}
	genAny, err := d.botGenerate(ctx, roleStage1JSON(t, botGenerateParams{Prompt: "grok audit"}))
	if err != nil {
		t.Fatalf("botGenerate: %v", err)
	}
	gen := genAny.(botGenerateResult)
	if gen.Bot.Agent != "grok" || gen.Bot.Permission != store.BotPermAsk {
		t.Fatalf("expected grok+readonly downgraded to ask, got %+v", gen.Bot)
	}
	if !strings.Contains(gen.Soul, "# Soul: Grok Guard") {
		t.Fatalf("expected soul extracted, got %q", gen.Soul)
	}

	// 2. role.usage & role.detail 聚合群聊、小队、定时、飞书
	soul := "# Soul: Tracked"
	mem := "- tracked memory"
	savedRes, err := d.botSave(ctx, roleStage1JSON(t, botSaveParams{
		Name:       "Tracked Role",
		Agent:      "claude",
		Permission: store.BotPermAsk,
		Soul:       &soul,
		Memory:     &mem,
	}))
	if err != nil {
		t.Fatal(err)
	}
	r := savedRes.(botSaveResult).Bot

	disc := store.Discussion{
		Key: "d_usage", LocalID: "d_usage", Title: "Usage Room",
		ProjectID: w.ProjectID, ProjectName: "proj", WorkspaceID: w.ID,
		Status: store.DiscussionActive, CreatedAt: time.Now(),
	}
	if _, err := d.store.CreateDiscussion(disc, ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.store.AddMemberOnce(store.Member{
		ID: store.NewID("dmb_"), Discussion: disc.Key, Name: r.Name,
		Agent: "claude", BotID: r.ID, WorkspaceID: w.ID, CreatedAt: time.Now(),
	}, ""); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddSchedule(store.Schedule{
		ID: store.NewID("sc_"), Name: "Daily Role Check", Enabled: true,
		Expr: "0 9 * * *", Timezone: "UTC", ProjectID: w.ProjectID, WorkspaceID: w.ID,
		Agent: "claude", BotID: r.ID, Permission: store.SchedulePermAsk, Prompt: "check",
	}); err != nil {
		t.Fatal(err)
	}
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		Bots: []lark.BotConfig{{ID: "bot_1", Name: "OpsBot", TargetBotID: r.ID}},
	}); err != nil {
		t.Fatal(err)
	}

	detAny, err := d.botDetail(ctx, roleStage1JSON(t, map[string]string{"id": r.ID}))
	if err != nil {
		t.Fatalf("botDetail: %v", err)
	}
	det := detAny.(botDetailResult)
	if det.Soul != soul || det.Memory != mem {
		t.Fatalf("detail files mismatch: soul=%q mem=%q", det.Soul, det.Memory)
	}
	if len(det.Usage.Discussions) != 1 ||
		len(det.Usage.Schedules) != 1 || len(det.Usage.LarkBots) != 1 || len(det.Usage.DeleteBlockedBy) != 2 {
		t.Fatalf("unexpected usage: %+v", det.Usage)
	}
}

func TestReadOnlyCallerPeerPIDEnforcement(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	roRes, err := d.botSave(ctx, roleStage1JSON(t, botSaveParams{
		Name:       "RO Auditor",
		Agent:      "claude",
		Permission: store.BotPermReadOnly,
	}))
	if err != nil {
		t.Fatal(err)
	}
	roRole := roRes.(botSaveResult).Bot

	otherRes, err := d.botSave(ctx, roleStage1JSON(t, botSaveParams{
		Name:       "Other Role",
		Agent:      "claude",
		Permission: store.BotPermAsk,
	}))
	if err != nil {
		t.Fatal(err)
	}
	otherRole := otherRes.(botSaveResult).Bot

	// 模拟一个只读角色运行中终端
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{BotID: roRole.ID})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })
	peerCtx := rpc.WithPeerPID(ctx, s.Pid())

	// 1. 即使不传 caller（模拟 env -u POSSE_TERMINAL_ID / Codex Seatbelt），peerPID 仍识别为只读会话并拦截所有写管理 RPC
	if _, err := d.botSave(peerCtx, roleStage1JSON(t, botSaveParams{ID: roRole.ID, Name: roRole.Name, Agent: "claude", Permission: store.BotPermSkip})); err == nil {
		t.Fatal("readonly peer must not escalate role permission via role.save")
	}
	if _, err := d.botDelete(peerCtx, roleStage1JSON(t, map[string]string{"id": otherRole.ID})); err == nil {
		t.Fatal("readonly peer must not delete roles")
	}
	if _, err := d.botSoulSet(peerCtx, roleStage1JSON(t, botMemoryParams{Self: true, Content: "poisoned soul"})); err == nil {
		t.Fatal("readonly peer must not write SOUL.md")
	}
	if _, err := d.botMemorySet(peerCtx, roleStage1JSON(t, botMemoryParams{Self: true, Mode: "set", Content: "wipe"})); err == nil {
		t.Fatal("readonly peer must not overwrite MEMORY.md via set")
	}
	if _, err := d.botMemorySet(peerCtx, roleStage1JSON(t, botMemoryParams{ID: otherRole.ID, Mode: "append", Content: "cross role"})); err == nil {
		t.Fatal("readonly peer must not append to another role")
	}
	if _, err := d.botMemorySet(peerCtx, roleStage1JSON(t, botMemoryParams{Self: true, Mode: "append", Content: strings.Repeat("a", maxBotReadOnlyAppendBytes+1)})); err == nil {
		t.Fatal("readonly peer append > 1024B must be rejected")
	}
	if _, err := d.botMemorySet(peerCtx, roleStage1JSON(t, botMemoryParams{Self: true, Caller: "t_spoofed", Mode: "append", Content: "ok"})); err == nil {
		t.Fatal("mismatched caller terminal must be rejected")
	}

	// 2. 合法的交互只读会话 --self --append 放行并落盘
	okAny, err := d.botMemorySet(peerCtx, roleStage1JSON(t, botMemoryParams{
		Self:    true,
		Caller:  s.ID,
		Mode:    "append",
		Content: "verified readonly self-append",
	}))
	if err != nil {
		t.Fatalf("expected valid readonly self-append to succeed, got %v", err)
	}
	if !strings.Contains(okAny.(botMemoryResult).Content, "- verified readonly self-append") {
		t.Fatalf("unexpected memory content: %+v", okAny)
	}

	// 3. 飞书只读终端禁止自写记忆（通过活跃 lark_bindings + 任务 worker 关联）
	larkDisc := store.Discussion{
		Key: "d_lark_ro", LocalID: "d_lark_ro", Title: "Lark Room",
		ProjectID: w.ProjectID, ProjectName: "proj", WorkspaceID: w.ID,
		Status: store.DiscussionActive, CreatedAt: time.Now(),
	}
	if _, err := d.store.CreateDiscussion(larkDisc, ""); err != nil {
		t.Fatal(err)
	}
	if err := d.store.AddTask(store.Task{
		ID: store.NewID("k_"), Title: "Lark task", Spec: "hi", WorkspaceID: w.ID,
		Worker: s.ID, Agent: "claude", BotID: roRole.ID, Permission: store.BotPermReadOnly,
		Status: store.TaskRunning, DiscussionID: larkDisc.Key, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		BotID: "bot_ro", ChatID: "oc_ro", DiscussionKey: larkDisc.Key, WorkspaceID: w.ID, Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.botMemorySet(peerCtx, roleStage1JSON(t, botMemoryParams{
		Self:    true,
		Caller:  s.ID,
		Mode:    "append",
		Content: "feishu should fail",
	})); err == nil {
		t.Fatal("readonly Feishu session must be rejected from self-append")
	}
}

func TestGrokRoleTerminalInjectsSoulAndMemoryRulesAndClaudeCompactReinjects(t *testing.T) {
	d, w := newTestDaemon(t)
	d.launcher.Home = d.cfg.Home
	savedAny, err := d.botSave(context.Background(), roleStage1JSON(t, map[string]any{
		"name":        "Grok Reviewer",
		"description": "Fast code reviewer",
		"agent":       "grok",
		"permission":  store.BotPermAsk,
		"soul":        "# Grok Reviewer\nAlways check nil pointers first.",
		"memory":      "- Prefer stdlib slices package",
	}))
	if err != nil {
		t.Fatalf("botSave: %v", err)
	}
	r := savedAny.(botSaveResult).Bot

	// 1. Grok 机器人独立终端启动时应通过 --rules 注入 SOUL.md 与 MEMORY.md
	infoAny, err := d.terminalCreate(context.Background(), roleStage1JSON(t, map[string]any{
		"workspace": w.ID,
		"botId":     r.ID,
	}))
	if err != nil {
		t.Fatalf("terminalCreate(grok bot): %v", err)
	}
	info := infoAny.(terminalInfo)
	s, err := d.session(info.ID)
	if err != nil || s == nil {
		t.Fatalf("missing created grok session: err=%v", err)
	}
	cmd := strings.Join(s.Command, " ")
	if !strings.Contains(cmd, "--rules") || !strings.Contains(cmd, "Always check nil pointers first.") || !strings.Contains(cmd, "Prefer stdlib slices package") {
		t.Fatalf("grok bot terminal command missing --rules SOUL/MEMORY injection: %q", cmd)
	}

	// 2. Claude 机器人独立终端在 /compact 与 /clear 后经真实 d.hookEvent 链路重新注入 SOUL.md 与 MEMORY.md，且 compact 不覆盖运行态
	claudeAny, err := d.terminalCreate(context.Background(), roleStage1JSON(t, map[string]any{
		"workspace": w.ID,
		"botId":     r.ID,
		"agent":     "claude",
	}))
	if err != nil {
		t.Fatalf("terminalCreate(claude role): %v", err)
	}
	claudeInfo := claudeAny.(terminalInfo)
	claudeSess, err := d.session(claudeInfo.ID)
	if err != nil || claudeSess == nil {
		t.Fatalf("missing created claude session: err=%v", err)
	}
	claudeSess.SetAgent(host.AgentState{Status: agent.StatusWorking, SessionID: "sid-compact-test"})
	for _, src := range []string{"compact", "clear"} {
		resAny, herr := d.hookEvent(context.Background(), roleStage1JSON(t, hookEventParams{
			TerminalID: claudeInfo.ID,
			Agent:      "claude",
			Event:      "SessionStart",
			Payload:    json.RawMessage(`{"session_id":"sid-compact-test","source":"` + src + `"}`),
		}))
		if herr != nil {
			t.Fatalf("hookEvent(claude %s): %v", src, herr)
		}
		res, ok := resAny.(hookEventResult)
		if !ok {
			t.Fatalf("hookEvent(claude %s) returned %T (%+v), want hookEventResult", src, resAny, resAny)
		}
		if !strings.Contains(res.Brief, "Always check nil pointers first.") || !strings.Contains(res.Brief, "Prefer stdlib slices package") {
			t.Fatalf("claude %s hookEvent did not reinject role SOUL/MEMORY: %q", src, res.Brief)
		}
		if src == "compact" && claudeSess.Agent().Status != agent.StatusWorking {
			t.Fatalf("claude compact clobbered working status to %q", claudeSess.Agent().Status)
		}
	}
}

func TestBotLarkSubEntryReferencesAndSaveValidation(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	saveBot := func(name, ag string) store.Bot {
		t.Helper()
		res, err := d.botSave(ctx, roleStage1JSON(t, botSaveParams{
			Name:       name,
			Agent:      ag,
			Permission: store.BotPermReadOnly,
		}))
		if err != nil {
			t.Fatalf("save bot %s: %v", name, err)
		}
		return res.(botSaveResult).Bot
	}

	ownerBot := saveBot("OwnerBot", "claude")
	dmOwnerBot := saveBot("OwnerDMBot", "claude")
	extBot := saveBot("ExternalDMBot", "claude")
	taskBot := saveBot("TaskAgentBot", "claude")

	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		Bots: []lark.BotConfig{{
			ID:          "lbot_subrefs",
			Name:        "FeishuApp",
			Profile:     "prof_subrefs",
			Enabled:     true,
			TargetBotID: ownerBot.ID,
			WorkspaceID: w.ID,
			OwnerDM:     &lark.OwnerDMConfig{TargetBotID: dmOwnerBot.ID},
			ExternalDM:  &lark.ExternalDMConfig{Policy: lark.ExternalDMOff, TargetBotID: extBot.ID, MaxPermission: lark.PermReadOnly},
			TaskAgent: &lark.TaskAgentConfig{
				Enabled:       true,
				TargetBotID:   taskBot.ID,
				TrustPolicy:   lark.TaskTrustAllowlist,
				AllowedUsers:  []string{"ou_colleague"},
				MaxPermission: lark.PermReadOnly,
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		bot       store.Bot
		wantLabel string
	}{
		{dmOwnerBot, "FeishuApp / Owner DM"},
		{extBot, "FeishuApp / External DM"},
		{taskBot, "FeishuApp / Task Agent"},
	} {
		usage, err := d.collectBotUsage(tc.bot.ID)
		if err != nil {
			t.Fatalf("collectBotUsage(%s): %v", tc.bot.Name, err)
		}
		if len(usage.LarkBots) != 1 || usage.LarkBots[0].Label != tc.wantLabel {
			t.Fatalf("%s usage.LarkBots = %+v, want label %q", tc.bot.Name, usage.LarkBots, tc.wantLabel)
		}
		if _, err := d.botDelete(ctx, roleStage1JSON(t, map[string]string{"id": tc.bot.ID})); err == nil || !strings.Contains(err.Error(), tc.wantLabel) {
			t.Fatalf("botDelete(%s) = %v, want conflict naming %q", tc.bot.Name, err, tc.wantLabel)
		}
	}

	// 修改仅绑定在 TaskAgent（allowlist）上的机器人为不支持外部只读的 agent（如 codex）或空 agent，必须被 botSave 拦截。
	if _, err := d.botSave(ctx, roleStage1JSON(t, botSaveParams{
		ID:         taskBot.ID,
		Name:       taskBot.Name,
		Agent:      "codex",
		Permission: store.BotPermReadOnly,
	})); err == nil || !strings.Contains(err.Error(), "does not support external read-only mode") {
		t.Fatalf("botSave switching TaskAgent allowlist bot to codex = %v, want external read-only rejection", err)
	}
	if _, err := d.botSave(ctx, roleStage1JSON(t, botSaveParams{
		ID:         taskBot.ID,
		Name:       taskBot.Name,
		Agent:      "",
		Permission: store.BotPermReadOnly,
	})); err == nil || !strings.Contains(err.Error(), "must specify an agent") {
		t.Fatalf("botSave clearing TaskAgent allowlist bot agent = %v, want empty-agent rejection", err)
	}

	// OwnerDM.TargetBotID 与顶层 TargetBotID 同值时，larkBotUsages 不应双计引用；且 larkBotSave 按名称绑定时应归一化为规范 Bot ID。
	savedAny, err := d.larkBotSave(ctx, roleStage1JSON(t, map[string]any{
		"bot": lark.BotConfig{
			ID:          "lbot_same_owner",
			Name:        "SameOwnerApp",
			Profile:     "prof_same_owner",
			Enabled:     true,
			TargetBotID: ownerBot.Name,
			WorkspaceID: w.ID,
			OwnerDM:     &lark.OwnerDMConfig{TargetBotID: ownerBot.Name},
		},
	}))
	if err != nil {
		t.Fatalf("larkBotSave with bot name: %v", err)
	}
	savedBot := savedAny.(lark.BotConfig)
	if savedBot.TargetBotID != ownerBot.ID || savedBot.OwnerDM == nil || savedBot.OwnerDM.TargetBotID != ownerBot.ID {
		t.Fatalf("larkBotSave did not normalize bot names to IDs: target=%q ownerDM=%+v", savedBot.TargetBotID, savedBot.OwnerDM)
	}
	ownerUsage, err := d.collectBotUsage(ownerBot.ID)
	if err != nil {
		t.Fatalf("collectBotUsage(ownerBot): %v", err)
	}
	sameCount := 0
	for _, u := range ownerUsage.LarkBots {
		if u.BotID == "lbot_same_owner" {
			sameCount++
		}
	}
	if sameCount != 1 {
		t.Fatalf("expected 1 usage entry for lbot_same_owner when TargetBotID == OwnerDM.TargetBotID, got %d: %+v", sameCount, ownerUsage.LarkBots)
	}
}

func roleStage1JSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
