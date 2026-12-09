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
	raw, _ := json.Marshal(roleSaveParams{
		Name:        "Soul Reviewer",
		Description: "One-line summary",
		Agent:       "claude",
		Permission:  store.BotPermReadOnly,
		Color:       2,
		Soul:        &soulText,
	})
	res, err := d.roleSave(ctx, raw)
	if err != nil {
		t.Fatalf("roleSave with soul: %v", err)
	}
	saved := res.(roleSaveResult).Bot

	// 写入遗留路径 role-memory/<id>.md，验证首次读取与 append 平滑迁移不丢历史记忆
	legacyPath := filepath.Join(d.cfg.Home, "role-memory", saved.ID+".md")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte("- legacy lesson\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	gotAny, err := d.roleMemoryGet(ctx, roleStage1JSON(t, roleMemoryParams{ID: saved.ID}))
	if err != nil {
		t.Fatalf("roleMemoryGet legacy fallback: %v", err)
	}
	if gotAny.(roleMemoryResult).Content != "- legacy lesson" {
		t.Fatalf("legacy fallback content = %q", gotAny.(roleMemoryResult).Content)
	}

	// 服务端原子 append：保留旧记录 + 自动补 `- ` 前缀 + 迁移到新路径 + 清理旧文件
	appAny, err := d.roleMemorySet(ctx, roleStage1JSON(t, roleMemoryParams{
		ID:      saved.ID,
		Mode:    "append",
		Content: "new lesson",
	}))
	if err != nil {
		t.Fatalf("roleMemorySet append: %v", err)
	}
	gotApp := appAny.(roleMemoryResult).Content
	if gotApp != "- legacy lesson\n- new lesson" {
		t.Fatalf("appended content = %q", gotApp)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("legacy memory file should be cleaned after migration, stat err=%v", err)
	}
	newMemPath := filepath.Join(d.cfg.Home, "bots", saved.ID, "MEMORY.md")
	if _, err := os.Stat(newMemPath); err != nil {
		t.Fatalf("new memory file missing: %v", err)
	}

	// 幂等精确行去重
	dupAny, err := d.roleMemorySet(ctx, roleStage1JSON(t, roleMemoryParams{
		ID:      saved.ID,
		Mode:    "append",
		Content: "- new lesson",
	}))
	if err != nil {
		t.Fatalf("duplicate append: %v", err)
	}
	if dupAny.(roleMemoryResult).Content != "- legacy lesson\n- new lesson" {
		t.Fatalf("duplicate append not deduplicated: %q", dupAny.(roleMemoryResult).Content)
	}

	// 并发 append 无丢失无数据竞争
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		note := "concurrent note " + string(rune('A'+i))
		go func(n string) {
			defer wg.Done()
			if _, _, err := d.appendRoleMemory(saved.ID, n); err != nil {
				t.Errorf("concurrent append %q: %v", n, err)
			}
		}(note)
	}
	wg.Wait()
	finalMem, _, err := d.readRoleMemory(saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		want := "- concurrent note " + string(rune('A'+i))
		if !strings.Contains(finalMem, want) {
			t.Fatalf("missing concurrent entry %q in %q", want, finalMem)
		}
	}

	// 验证启动期 migrateLegacyBotFiles 可把旧版 roles/<id>/SOUL.md 平滑迁移到 bots/<id>/SOUL.md
	legacyID := "role_legacy_soul"
	legacyRoleDir := filepath.Join(d.cfg.Home, "roles", legacyID)
	if err := os.MkdirAll(legacyRoleDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyRoleDir, "SOUL.md"), []byte("Legacy soul line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.migrateLegacyBotFiles()
	if gotSoul, _, serr := d.readRoleSoul(legacyID); serr != nil || gotSoul != "Legacy soul line" {
		t.Fatalf("migrated soul = %q err=%v", gotSoul, serr)
	}
	if _, err := os.Stat(filepath.Join(d.cfg.Home, "bots", legacyID, "SOUL.md")); err != nil {
		t.Fatalf("expected SOUL.md in bots dir after migration: %v", err)
	}

	// 删除机器人一并清理 bots/<id>/ 与旧 roles/<id>/
	if _, err := d.roleDelete(ctx, roleStage1JSON(t, map[string]string{"id": saved.ID})); err != nil {
		t.Fatalf("roleDelete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(d.cfg.Home, "bots", saved.ID)); !os.IsNotExist(err) {
		t.Fatalf("bot dir should be deleted, stat err=%v", err)
	}
}

func TestRoleSoulInjectionAndLegacyDeduplication(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := context.Background()

	// 1. 新角色带 SOUL.md：roleBrief / discWorkerPrompt / renderContext / workerPromptWithRole 均注入 SOUL.md
	soul := "# Soul: Architect\n- Conclusions first."
	res, err := d.roleSave(ctx, roleStage1JSON(t, roleSaveParams{
		Name:        "Arch Soul",
		Description: "Short summary",
		Agent:       "claude",
		Permission:  store.BotPermReadOnly,
		Soul:        &soul,
	}))
	if err != nil {
		t.Fatal(err)
	}
	rNew := res.(roleSaveResult).Bot

	brief := d.roleBrief(rNew.ID)
	if !strings.Contains(brief, "Role Summary: Short summary") || !strings.Contains(brief, "Role Soul & Instructions:\n# Soul: Architect") {
		t.Fatalf("unexpected roleBrief: %q", brief)
	}
	discText, _ := renderContext(store.ContextSource{
		Discussion: store.Discussion{Key: "d1", Title: "Design"},
		Member:     store.Member{ID: "m1", Name: rNew.Name, Agent: "claude", Role: rNew.Description, BotID: rNew.ID},
		Exec:       store.Execution{ID: "x1"},
		Members:    []store.Member{{ID: "m1", Name: rNew.Name, Agent: "claude", Role: rNew.Description, BotID: rNew.ID}},
		Bots:       []store.Bot{rNew},
		BotSoul:    d.roleSoulText(rNew.ID),
	})
	if !strings.Contains(discText, "Role Soul & Instructions:\n# Soul: Architect") {
		t.Fatalf("renderContext missing SOUL.md: %q", discText)
	}
	if strings.Count(discText, "Short summary") > 2 {
		// Your role + Members 列表各一次，不应再重复 Role Summary
		t.Fatalf("renderContext duplicated summary: %q", discText)
	}

	// 2. 未迁移老角色（无 SOUL.md，完整指令在 Description 且已拷入 m.Role）：绝不双倍重复注入
	legacyDesc := "Legacy multi-line instructions\nLine two."
	resOld, err := d.roleSave(ctx, roleStage1JSON(t, roleSaveParams{
		Name:        "Legacy Role",
		Description: legacyDesc,
		Agent:       "claude",
		Permission:  store.BotPermAsk,
	}))
	if err != nil {
		t.Fatal(err)
	}
	rOld := resOld.(roleSaveResult).Bot

	oldDisc, _ := renderContext(store.ContextSource{
		Discussion: store.Discussion{Key: "d2", Title: "Legacy"},
		Member:     store.Member{ID: "m2", Name: rOld.Name, Agent: "claude", Role: legacyDesc, BotID: rOld.ID},
		Exec:       store.Execution{ID: "x2"},
		Members:    []store.Member{{ID: "m2", Name: rOld.Name, Agent: "claude", Role: legacyDesc, BotID: rOld.ID}},
		Bots:       []store.Bot{rOld},
		BotSoul:    d.roleSoulText(rOld.ID),
	})
	if strings.Contains(oldDisc, "Role Instructions:") {
		t.Fatalf("legacy role should not double-inject Role Instructions when m.Role == Description: %q", oldDisc)
	}
	oldBrief := d.roleBrief(rOld.ID)
	if !strings.Contains(oldBrief, "Role Instructions:\n"+legacyDesc) {
		t.Fatalf("legacy roleBrief should fall back to Description: %q", oldBrief)
	}
}

func TestRoleUsageDetailAndGenerateGrokDowngrade(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	// 1. role.generate 拆出 soul 且自动把 grok + readonly 降级为 ask
	d.roleGenRunner = func(_ context.Context, _ string, _ string) (string, error) {
		return `{"name":"Grok Guard","description":"One-line audit summary","soul":"# Soul: Grok Guard\n- Concise.","agent":"grok","permission":"readonly","color":1,"skills":[],"writePaths":["docs/**"]}`, nil
	}
	genAny, err := d.roleGenerate(ctx, roleStage1JSON(t, roleGenerateParams{Prompt: "grok audit"}))
	if err != nil {
		t.Fatalf("roleGenerate: %v", err)
	}
	gen := genAny.(roleGenerateResult)
	if gen.Role.Agent != "grok" || gen.Role.Permission != store.BotPermAsk {
		t.Fatalf("expected grok+readonly downgraded to ask, got %+v", gen.Role)
	}
	if !strings.Contains(gen.Soul, "# Soul: Grok Guard") {
		t.Fatalf("expected soul extracted, got %q", gen.Soul)
	}

	// 2. role.usage & role.detail 聚合群聊、小队、定时、飞书
	soul := "# Soul: Tracked"
	mem := "- tracked memory"
	savedRes, err := d.roleSave(ctx, roleStage1JSON(t, roleSaveParams{
		Name:       "Tracked Role",
		Agent:      "claude",
		Permission: store.BotPermAsk,
		Soul:       &soul,
		Memory:     &mem,
	}))
	if err != nil {
		t.Fatal(err)
	}
	r := savedRes.(roleSaveResult).Bot

	if _, err := d.squadSave(ctx, roleStage1JSON(t, squadSaveParams{
		Name:      "Tracked Squad",
		Mode:      store.SquadModePipeline,
		BotIDs:    []string{r.ID},
		LeadBotID: r.ID,
	})); err != nil {
		t.Fatal(err)
	}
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

	detAny, err := d.roleDetail(ctx, roleStage1JSON(t, map[string]string{"id": r.ID}))
	if err != nil {
		t.Fatalf("roleDetail: %v", err)
	}
	det := detAny.(roleDetailResult)
	if det.Soul != soul || det.Memory != mem {
		t.Fatalf("detail files mismatch: soul=%q mem=%q", det.Soul, det.Memory)
	}
	if len(det.Usage.Discussions) != 1 || len(det.Usage.Squads) != 1 || !det.Usage.Squads[0].IsLead ||
		len(det.Usage.Schedules) != 1 || len(det.Usage.LarkBots) != 1 || len(det.Usage.DeleteBlockedBy) != 2 {
		t.Fatalf("unexpected usage: %+v", det.Usage)
	}
}

func TestReadOnlyCallerPeerPIDEnforcement(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	roRes, err := d.roleSave(ctx, roleStage1JSON(t, roleSaveParams{
		Name:       "RO Auditor",
		Agent:      "claude",
		Permission: store.BotPermReadOnly,
	}))
	if err != nil {
		t.Fatal(err)
	}
	roRole := roRes.(roleSaveResult).Bot

	otherRes, err := d.roleSave(ctx, roleStage1JSON(t, roleSaveParams{
		Name:       "Other Role",
		Agent:      "claude",
		Permission: store.BotPermAsk,
	}))
	if err != nil {
		t.Fatal(err)
	}
	otherRole := otherRes.(roleSaveResult).Bot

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
	if _, err := d.roleSave(peerCtx, roleStage1JSON(t, roleSaveParams{ID: roRole.ID, Name: roRole.Name, Agent: "claude", Permission: store.BotPermSkip})); err == nil {
		t.Fatal("readonly peer must not escalate role permission via role.save")
	}
	if _, err := d.roleDelete(peerCtx, roleStage1JSON(t, map[string]string{"id": otherRole.ID})); err == nil {
		t.Fatal("readonly peer must not delete roles")
	}
	if _, err := d.roleSoulSet(peerCtx, roleStage1JSON(t, roleMemoryParams{Self: true, Content: "poisoned soul"})); err == nil {
		t.Fatal("readonly peer must not write SOUL.md")
	}
	if _, err := d.roleMemorySet(peerCtx, roleStage1JSON(t, roleMemoryParams{Self: true, Mode: "set", Content: "wipe"})); err == nil {
		t.Fatal("readonly peer must not overwrite MEMORY.md via set")
	}
	if _, err := d.roleMemorySet(peerCtx, roleStage1JSON(t, roleMemoryParams{ID: otherRole.ID, Mode: "append", Content: "cross role"})); err == nil {
		t.Fatal("readonly peer must not append to another role")
	}
	if _, err := d.roleMemorySet(peerCtx, roleStage1JSON(t, roleMemoryParams{Self: true, Mode: "append", Content: strings.Repeat("a", maxRoleReadOnlyAppendBytes+1)})); err == nil {
		t.Fatal("readonly peer append > 1024B must be rejected")
	}
	if _, err := d.roleMemorySet(peerCtx, roleStage1JSON(t, roleMemoryParams{Self: true, Caller: "t_spoofed", Mode: "append", Content: "ok"})); err == nil {
		t.Fatal("mismatched caller terminal must be rejected")
	}

	// 2. 合法的交互只读会话 --self --append 放行并落盘
	okAny, err := d.roleMemorySet(peerCtx, roleStage1JSON(t, roleMemoryParams{
		Self:    true,
		Caller:  s.ID,
		Mode:    "append",
		Content: "verified readonly self-append",
	}))
	if err != nil {
		t.Fatalf("expected valid readonly self-append to succeed, got %v", err)
	}
	if !strings.Contains(okAny.(roleMemoryResult).Content, "- verified readonly self-append") {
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
	if _, err := d.roleMemorySet(peerCtx, roleStage1JSON(t, roleMemoryParams{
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
	savedAny, err := d.roleSave(context.Background(), roleStage1JSON(t, map[string]any{
		"name":        "Grok Reviewer",
		"description": "Fast code reviewer",
		"agent":       "grok",
		"permission":  store.BotPermAsk,
		"soul":        "# Grok Reviewer\nAlways check nil pointers first.",
		"memory":      "- Prefer stdlib slices package",
	}))
	if err != nil {
		t.Fatalf("roleSave: %v", err)
	}
	r := savedAny.(roleSaveResult).Bot

	// 1. Grok 角色独立终端启动时应通过 --rules 注入 SOUL.md 与 MEMORY.md
	infoAny, err := d.terminalCreate(context.Background(), roleStage1JSON(t, map[string]any{
		"workspace": w.ID,
		"roleId":    r.ID,
	}))
	if err != nil {
		t.Fatalf("terminalCreate(grok role): %v", err)
	}
	info := infoAny.(terminalInfo)
	s, err := d.session(info.ID)
	if err != nil || s == nil {
		t.Fatalf("missing created grok session: err=%v", err)
	}
	cmd := strings.Join(s.Command, " ")
	if !strings.Contains(cmd, "--rules") || !strings.Contains(cmd, "Always check nil pointers first.") || !strings.Contains(cmd, "Prefer stdlib slices package") {
		t.Fatalf("grok role terminal command missing --rules SOUL/MEMORY injection: %q", cmd)
	}

	// 2. Claude 角色独立终端在 /compact 与 /clear 后经真实 d.hookEvent 链路重新注入 SOUL.md 与 MEMORY.md，且 compact 不覆盖运行态
	claudeAny, err := d.terminalCreate(context.Background(), roleStage1JSON(t, map[string]any{
		"workspace": w.ID,
		"roleId":    r.ID,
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

func roleStage1JSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
