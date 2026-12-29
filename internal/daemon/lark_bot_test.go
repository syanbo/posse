package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/store"
)

func strPtr(s string) *string { return &s }

// TestLarkRoutingAndReset 验证飞书三层解耦全链路：
// 1. EnsureDiscussion 支持绑定已有群聊与新建无 [Feishu] 前缀的标准群聊，DiscussionSummary.Lark == true；
// 2. PostFromLark 支持飞书 @机器人名 精准路由（未入群全局机器人自动入群）；
// 3. ResetBinding (/new) 按独占/共享精确分流：独占讨论原子归档并退役绑定，下条消息开启全新讨论。
func TestLarkV1MigrationAndRoleRouting(t *testing.T) {
	d, w, existingDisc := newDiscDaemon(t)

	opsBot, err := d.store.SaveBot(store.Bot{
		Name:               "Ops Bot",
		Description:        "Handle operations",
		Agent:              "claude",
		Model:              "sonnet",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	bot := lark.BotConfig{
		ID:          "bot_ops",
		Name:        "Ops Bot",
		Profile:     "ops",
		Enabled:     true,
		WorkspaceID: w.ID,
		TargetBotID: opsBot.ID,
	}

	// 2. EnsureDiscussion 绑定到已有 Posse 群聊：不建新讨论，直接把机器人接入已有群聊
	h := larkHost{d: d}
	boundExistingBot := bot
	boundExistingBot.DiscussionKey = existingDisc.Key
	bExist, err := h.EnsureDiscussion(boundExistingBot, "oc_existing", "group", "Existing Group", true)
	if err != nil {
		t.Fatal(err)
	}
	if bExist.DiscussionKey != existingDisc.Key {
		t.Fatalf("expected reuse of existing discussion %q, got %q", existingDisc.Key, bExist.DiscussionKey)
	}

	// 3. EnsureDiscussion 新建标准群聊：不带 [Feishu] 硬编码前缀，DiscussionSummary.Lark == true
	bNew, err := h.EnsureDiscussion(bot, "oc_fresh", "group", "Release War Room", true)
	if err != nil {
		t.Fatal(err)
	}
	discNew, err := d.store.Discussion(bNew.DiscussionKey)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(discNew.Title, "[Feishu]") || discNew.Title != "Release War Room" {
		t.Fatalf("unexpected discussion title: %q", discNew.Title)
	}
	sums, err := d.store.DiscussionSummaries()
	if err != nil {
		t.Fatal(err)
	}
	foundLark := false
	for _, s := range sums {
		if s.Key == discNew.Key && s.Lark {
			foundLark = true
		}
	}
	if !foundLark {
		t.Fatalf("expected DiscussionSummary.Lark=true for %s", discNew.Key)
	}

	// 4. 飞书消息 @角色名 精准路由（未入群的全局角色自动入群）
	qaRole, err := d.store.SaveBot(store.Bot{
		Name:               "QA",
		Description:        "Verify test cases",
		Agent:              "codex",
		Permission:         store.BotPermReadOnly,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	execIDs, err := h.PostFromLark(bNew, "@QA check regression logs", "", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	x, err := d.store.Execution(execIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	xm, err := d.store.Member(x.Member)
	if err != nil {
		t.Fatal(err)
	}
	if xm.BotID != qaRole.ID || xm.Name != "QA" {
		t.Fatalf("expected @QA mention to route to QA role, got member %+v", xm)
	}

	// 5. ResetBinding (/new)：飞书独占讨论即使 @ 拉入过多个全局角色，/new 仍应原子归档旧讨论并退役绑定，下条消息开全新讨论
	shared, err := h.ResetBinding(bot.ID, "oc_fresh")
	if err != nil {
		t.Fatal(err)
	}
	if shared {
		t.Fatalf("expected exclusive feishu discussion (even after @QA) to be reset as non-shared")
	}
	discAfterReset, err := d.store.Discussion(bNew.DiscussionKey)
	if err != nil || discAfterReset.Status != store.DiscussionArchived {
		t.Fatalf("expected exclusive discussion to be archived after /new, got status=%q err=%v", discAfterReset.Status, err)
	}
	if _, err := d.store.ActiveLarkBinding(bot.ID, "oc_fresh"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected old exclusive binding deactivated after /new, got err=%v", err)
	}
	bFreshNext, err := h.EnsureDiscussion(bot, "oc_fresh", "group", "Fresh", true)
	if err != nil {
		t.Fatal(err)
	}
	if bFreshNext.DiscussionKey == bNew.DiscussionKey || !bFreshNext.Exclusive {
		t.Fatalf("expected next message after /new to create a brand-new exclusive discussion, old=%s new=%+v", bNew.DiscussionKey, bFreshNext)
	}
}

// TestStage3ReviewRegressions 覆盖阶段三审查的全部关键回归点：
// - P0-1.4：恢复/重启绑定只读讨论成员的终端保留只读权限与环境变量；
// - P0-3：切换 RoleID 刷新绑定、取消 queued 轮次、且绝不误归档用户已有共享群聊；
// - P0-4：/new 在存在在途与排队轮次时不把成员卡死在 paused 且清空旧队列；
// - P1-1：中文无空格自然 @ 与含空格角色名识别、链深上限与私有成员过滤；
// - P1-2：非主人全群触发拒绝自动召唤非只读全局角色，允许只读全局角色；
// - P1-4：UpdateMember 支持显式清空 RoleID/Permission，并发 ensureBotMember 不插双成员；
// - P2-1：超长 ChatID 自动迁移生成的角色名不超过 40 字符上限。
func TestStage3ReviewRegressions(t *testing.T) {
	d, w, sharedDisc := newDiscDaemon(t)
	h := larkHost{d: d}

	// 1. 创建机器人 A（只读）、机器人 B（高权限 skip）、含空格机器人
	roleA, err := d.store.SaveBot(store.Bot{Name: "架构师", Description: "只读架构评审", Agent: "codex", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	roleB, err := d.store.SaveBot(store.Bot{Name: "Backend", Description: "读写开发", Agent: "claude", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	roleSpaced, err := d.store.SaveBot(store.Bot{Name: "Claude 方案", Description: "方案设计", Agent: "claude", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}

	// 3. P0-3: 绑定已有共享群聊 -> 切换 RoleID -> 共享群聊不被归档、queued 轮次被取消、新消息切到新角色
	botA := lark.BotConfig{ID: "bot_r", Name: "Router", Profile: "p", Enabled: true, TargetBotID: roleA.ID, DiscussionKey: sharedDisc.Key, WorkspaceID: w.ID}
	b1, err := h.EnsureDiscussion(botA, "oc_shared", "group", "Shared", true)
	if err != nil {
		t.Fatal(err)
	}
	// 直接写入一条 queued 排队轮次（不触发后台派发，模拟成员队列积压场景）
	_, qxs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: b1.DiscussionKey,
		Body:       "queued before switch",
		Target:     b1.MemberID,
		Targets:    []string{b1.MemberID},
		ClientID:   "test-reconcile-q1",
		At:         time.Now(),
	})
	if err != nil || len(qxs) == 0 {
		t.Fatalf("post queued execution: %v", err)
	}
	qxID := qxs[0].ID
	botB := botA
	botB.TargetBotID = roleB.ID
	d.reconcileLarkChatBindings(context.Background(), botA, botB, "oc_shared")
	// 共享群聊绝不能被归档
	if gotDisc, err := d.store.Discussion(sharedDisc.Key); err != nil || gotDisc.Status != store.DiscussionActive {
		t.Fatalf("shared discussion was archived on config change: status=%q err=%v", gotDisc.Status, err)
	}
	// 旧 queued 轮次必须已取消
	if qx, err := d.store.Execution(qxID); err != nil || qx.State != store.ExecCancelled {
		t.Fatalf("queued execution not cancelled on reconcile: state=%q err=%v", qx.State, err)
	}
	// 下一次 EnsureDiscussion 切到 roleB 成员
	b2, err := h.EnsureDiscussion(botB, "oc_shared", "group", "Shared", true)
	if err != nil {
		t.Fatal(err)
	}
	m2, err := d.store.Member(b2.MemberID)
	if err != nil || m2.BotID != roleB.ID {
		t.Fatalf("expected member switched to roleB (%s), got %+v err=%v", roleB.ID, m2, err)
	}

	// 4. P1-2: 非主人全群触发，拒绝自动召唤非只读全局角色，允许只读全局角色
	botOnlyA := lark.BotConfig{ID: "bot_pub", Name: "Pub", Profile: "p", Enabled: true, TargetBotID: roleA.ID, WorkspaceID: w.ID, TriggerPolicy: lark.TriggerGroup}
	bPub, err := h.EnsureDiscussion(botOnlyA, "oc_pub", "group", "Public Room", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.PostFromLark(bPub, "@Backend drop all tables", "", nil, false); err == nil {
		t.Fatal("expected non-owner @Backend (skip role) to be rejected")
	}
	if _, err := h.PostFromLark(bPub, "@Claude 方案 帮我看看架构", "", nil, false); err != nil {
		t.Fatalf("expected non-owner @Claude 方案 (readonly role) to succeed, got %v", err)
	}
	if !h.MatchesBotOrMember(botOnlyA, "oc_pub", "@Claude 方案 帮我看看") {
		t.Fatal("MatchesBotOrMember failed for spaced role name")
	}
	if !h.MatchesBotOrMember(botOnlyA, "oc_pub", "@架构师看下日志") {
		t.Fatal("MatchesBotOrMember failed for CJK no-space role name")
	}

	// 5. P0-4 & P0-1.4: 先构造一条真实 running 在途轮次与一条 queued 排队轮次，验证 restoreLaunchOptions 继承只读约束，
	// 再触发 /new (ResetBinding) 验证在途轮次被 EndTask 停止、排队轮次被取消、且成员绝不卡死在 paused。
	_, rxs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: bPub.DiscussionKey,
		Body:       "running task",
		Target:     bPub.MemberID,
		Targets:    []string{bPub.MemberID},
		ClientID:   "test-reset-run1",
		At:         time.Now(),
	})
	if err != nil || len(rxs) == 0 {
		t.Fatalf("post running execution: %v", err)
	}
	execRunID := rxs[0].ID
	if _, ok, err := d.claimExecution(store.ClaimInput{Exec: execRunID, TaskID: "k_ro_restore", At: time.Now()}); err != nil || !ok {
		t.Fatalf("claim running execution: ok=%v err=%v", ok, err)
	}
	if err := d.store.BindWorker(execRunID, store.Task{ID: "k_ro_restore", WorkspaceID: w.ID, Worker: "t_ro_worker", Agent: "codex", Status: store.TaskRunning, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// P0-1.4: 验证绑定在只读成员上的 worker 恢复/重启时继承只读参数、放行目录与环境变量
	lm, env := d.restoreLaunchOptions(store.Terminal{ID: "t_ro_worker", Agent: "codex"}, w)
	if lm.Permission != agent.PermissionReadOnly || !strings.HasSuffix(lm.NotesDir, filepath.Join(".posse", "discussions")) {
		t.Fatalf("restoreLaunchOptions lost readonly constraint: model=%+v", lm)
	}
	if !slices.Contains(env, "POSSE_READONLY=1") || !slices.Contains(env, "POSSE_BOT_ID="+roleA.ID) {
		t.Fatalf("restoreLaunchOptions missing readonly env: %v", env)
	}

	_, pxs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: bPub.DiscussionKey,
		Body:       "pending task",
		Target:     bPub.MemberID,
		Targets:    []string{bPub.MemberID},
		ClientID:   "test-reset-q1",
		At:         time.Now(),
	})
	if err != nil || len(pxs) == 0 {
		t.Fatalf("post pending execution: %v", err)
	}
	execPendID := pxs[0].ID
	if sharedReset, err := h.ResetBinding(botOnlyA.ID, "oc_pub"); err != nil || sharedReset {
		t.Fatalf("expected exclusive reset without error, shared=%v err=%v", sharedReset, err)
	}
	if rx, err := d.store.Execution(execRunID); err != nil || rx.State != store.ExecStopped {
		t.Fatalf("running execution not stopped by /new: state=%q err=%v", rx.State, err)
	}
	if px, err := d.store.Execution(execPendID); err != nil || px.State != store.ExecCancelled {
		t.Fatalf("pending execution not cancelled by /new: state=%q err=%v", px.State, err)
	}
	if pm, err := d.store.Member(bPub.MemberID); err != nil || pm.Paused != "" || pm.TaskID != "" || pm.Worker != "" {
		t.Fatalf("member stuck paused or still bound after /new: %+v err=%v", pm, err)
	}
	if dd, err := d.store.Discussion(bPub.DiscussionKey); err != nil || dd.Status != store.DiscussionArchived {
		t.Fatalf("expected exclusive discussion archived after /new, got status=%q err=%v", dd.Status, err)
	}

	// 7. P1-1: 中文无空格 @ + 含空格角色名 + 链深上限与私有成员过滤
	toks := extractAtTokens("请让@架构师先看方案，再给@Claude 方案复核，忽略foo@bar.com", "架构师", "Claude 方案")
	if !slices.Contains(toks, "架构师") || !slices.Contains(toks, "Claude 方案") || slices.Contains(toks, "bar") {
		t.Fatalf("extractAtTokens unexpected: %v", toks)
	}
	var sb strings.Builder
	appendMentionedCollaborators(&sb, store.ContextSource{
		Discussion: store.Discussion{Host: "host1"},
		Member:     store.Member{Name: "Main", Owner: "peer2"},
		Members: []store.Member{
			{Name: "SecretAgent", Owner: "host1", Access: ""},
		},
		Bots:    []store.Bot{roleA, roleSpaced},
		Request: store.DiscMessage{Body: "请让@SecretAgent和@架构师一起看"},
		Exec:    store.Execution{ID: "x_1", Depth: 1},
	})
	if strings.Contains(sb.String(), "SecretAgent") || !strings.Contains(sb.String(), "架构师") {
		t.Fatalf("appendMentionedCollaborators access filter failed: %q", sb.String())
	}
	sb.Reset()
	appendMentionedCollaborators(&sb, store.ContextSource{
		Discussion: store.Discussion{Host: "host1"},
		Member:     store.Member{Name: "Main"},
		Bots:       []store.Bot{roleA},
		Request:    store.DiscMessage{Body: "请让@架构师看下"},
		Exec:       store.Execution{ID: "x_max", Depth: store.MaxChainDepth},
	})
	if sb.Len() != 0 {
		t.Fatalf("appendMentionedCollaborators must skip at MaxChainDepth, got %q", sb.String())
	}

	// 8. P1-4: UpdateMember 允许显式清空 BotID / Permission；并发 ensureBotMember 不插重名双成员
	cleared, err := d.store.UpdateMember(store.Member{
		ID: m2.ID, Name: m2.Name, Agent: m2.Agent, WorkspaceID: m2.WorkspaceID,
		WorkspaceLabel: m2.WorkspaceLabel, BotID: "", Permission: "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.BotID != "" || cleared.Permission != "" {
		t.Fatalf("UpdateMember did not clear RoleID/Permission: %+v", cleared)
	}

	roleConc, err := d.store.SaveBot(store.Bot{Name: "ConcReviewer", Description: "并发去重", Agent: "codex", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 4)
	ids := make([]string, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			m, err := d.ensureBotMember(context.Background(), sharedDisc, roleConc)
			errs[idx], ids[idx] = err, m.ID
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent ensureBotMember[%d] err: %v", i, e)
		}
		if ids[i] != ids[0] {
			t.Fatalf("concurrent ensureBotMember inserted duplicate members: %v", ids)
		}
	}
}

// TestPhase1LarkV3MigrationWhitelistIsolation 验证 Phase 1.2 白名单按引用拓扑安全克隆隔离：
//  1. 私聊机器人（TriggerSelf，带 TrustedScripts/ReadOnlyHosts）与公开群机器人（TriggerGroup，空白名单）共享同一全局角色时，
//     迁移到 v3 自动克隆派生专属角色承接私聊白名单，绝不污染原共享角色；
//  2. 仅被单一机器人独占的角色原地合并白名单；
//  3. v2 迁移保留 lark-bots.v2.bak.json，且重复迁移幂等。
func TestPhase1LarkV3MigrationWhitelistIsolation(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	sharedRole, err := d.store.SaveBot(store.Bot{
		Name:               "SharedBackend",
		Description:        "Backend engineer",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	exclusiveRole, err := d.store.SaveBot(store.Bot{
		Name:               "SoloOps",
		Description:        "Solo ops",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(t.TempDir(), "deploy.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho ok\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	v2 := lark.Config{
		SchemaVersion: 2,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{
			{
				ID:             "bot_priv",
				Name:           "PrivateOps",
				Profile:        "priv",
				Enabled:        true,
				TargetBotID:    sharedRole.ID,
				TriggerPolicy:  lark.TriggerSelf,
				ReadOnlyHosts:  []string{"internal.corp.local"},
				TrustedScripts: []string{scriptPath},
			},
			{
				ID:            "bot_pub",
				Name:          "PublicQA",
				Profile:       "pub",
				Enabled:       true,
				TargetBotID:   sharedRole.ID,
				TriggerPolicy: lark.TriggerGroup,
			},
			{
				ID:             "bot_solo",
				Name:           "SoloBot",
				Profile:        "solo",
				Enabled:        true,
				TargetBotID:    exclusiveRole.ID,
				TriggerPolicy:  lark.TriggerSelf,
				ReadOnlyHosts:  []string{"metrics.corp.local"},
				TrustedScripts: []string{scriptPath},
			},
		},
	}
	if err := lark.SaveConfig(d.cfg.Home, v2); err != nil {
		t.Fatal(err)
	}

	migrated, err := migrateLarkConfig(d.cfg.Home, d.store)
	if err != nil {
		t.Fatal(err)
	}
	if migrated.SchemaVersion != lark.CurrentSchemaVersion {
		t.Fatalf("expected schemaVersion=%d, got %d", lark.CurrentSchemaVersion, migrated.SchemaVersion)
	}
	if _, err := os.Stat(filepath.Join(d.cfg.Home, "lark-bots.v2.bak.json")); err != nil {
		t.Fatalf("expected v2 backup file: %v", err)
	}

	privBot, pubBot, soloBot := migrated.Bots[0], migrated.Bots[1], migrated.Bots[2]
	if privBot.TargetBotID == sharedRole.ID {
		t.Fatalf("expected private bot sharing role with public bot to clone a dedicated role, still=%s", privBot.TargetBotID)
	}
	if pubBot.TargetBotID != sharedRole.ID {
		t.Fatalf("expected public bot to stay on original shared role %s, got %s", sharedRole.ID, pubBot.TargetBotID)
	}
	if soloBot.TargetBotID != exclusiveRole.ID {
		t.Fatalf("expected exclusive role to merge in place %s, got %s", exclusiveRole.ID, soloBot.TargetBotID)
	}
	for _, b := range migrated.Bots {
		if len(b.ReadOnlyHosts) != 0 || len(b.TrustedScripts) != 0 || b.Agent != "" || b.PermissionMode != "" {
			t.Fatalf("expected v3 bot cleaned of legacy fields/whitelists: %+v", b)
		}
	}

	origSharedAfter, err := d.store.Bot(sharedRole.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(origSharedAfter.ReadOnlyHosts) != 0 || len(origSharedAfter.TrustedScripts) != 0 {
		t.Fatalf("shared role polluted with private whitelist: %+v", origSharedAfter)
	}
	clonedPrivRole, err := d.store.Bot(privBot.TargetBotID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(clonedPrivRole.ReadOnlyHosts, "internal.corp.local") || !slices.Contains(clonedPrivRole.TrustedScripts, scriptPath) {
		t.Fatalf("cloned private role missing whitelist: %+v", clonedPrivRole)
	}
	mergedSolo, err := d.store.Bot(exclusiveRole.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(mergedSolo.ReadOnlyHosts, "metrics.corp.local") || !slices.Contains(mergedSolo.TrustedScripts, scriptPath) {
		t.Fatalf("exclusive role missing merged whitelist: %+v", mergedSolo)
	}

	// 二次调用严格幂等
	rolesBefore, _ := d.store.Bots()
	if _, err := migrateLarkConfig(d.cfg.Home, d.store); err != nil {
		t.Fatal(err)
	}
	rolesAfter, _ := d.store.Bots()
	if len(rolesAfter) != len(rolesBefore) {
		t.Fatalf("expected idempotent v3 migration, roles grew from %d to %d", len(rolesBefore), len(rolesAfter))
	}
}

type fakePermWatcher struct {
	mu       sync.Mutex
	resolved []string
}

func (f *fakePermWatcher) WatchPermission(PermRequest) bool { return true }
func (f *fakePermWatcher) PermissionResolved(reqID, behavior, source string) {
	f.mu.Lock()
	f.resolved = append(f.resolved, reqID+":"+behavior+":"+source)
	f.mu.Unlock()
}

// TestPhase1ResetBindingSharedVsExclusiveAndPendingPerms 验证 Phase 1.1 关键边界：
// 1. 绑定已有共享群聊时 /new 走分支 B：不归档群聊、不停用绑定、不碰同群其他成员、仅停止接待成员且不标 paused；
// 2. 独占讨论存在无 TaskID 的 starting 轮次与挂起权限审批时，/new 单事务归档不报 ErrBusyDiscuss，挂起审批立即被取消，且 SyncTarget 退役后仍能凭 lark_cards 收拢终态卡。
func TestPhase1ResetBindingSharedVsExclusiveAndPendingPerms(t *testing.T) {
	d, w, sharedDisc := newDiscDaemon(t)
	h := larkHost{d: d}

	rMain, err := d.store.SaveBot(store.Bot{Name: "MainBot", Agent: "claude", Permission: store.BotPermAsk, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	rPeer, err := d.store.SaveBot(store.Bot{Name: "PeerDev", Agent: "codex", Permission: store.BotPermAsk, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	peerMember, err := d.ensureBotMember(context.Background(), sharedDisc, rPeer)
	if err != nil {
		t.Fatal(err)
	}

	bot := lark.BotConfig{
		ID:          "bot_p1",
		Name:        "P1Bot",
		Profile:     "p1",
		Enabled:     true,
		TargetBotID: rMain.ID,
		Chats: []lark.ChatOverride{{
			ChatID:        "oc_shared",
			DiscussionKey: sharedDisc.Key,
		}},
	}
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{SchemaVersion: lark.CurrentSchemaVersion, OwnerOpenID: "ou_owner", Bots: []lark.BotConfig{bot}}); err != nil {
		t.Fatal(err)
	}

	// 1. 共享群聊分支 B：同群 peerMember 有排队轮次时，/new 只停接待成员，不归档共享群也不取消 peerMember 的轮次
	effShared, _ := bot.EffectiveForChat("oc_shared")
	bShared, err := h.EnsureDiscussion(effShared, "oc_shared", "group", "Shared", true)
	if err != nil {
		t.Fatal(err)
	}
	if bShared.Exclusive {
		t.Fatalf("expected bound existing discussion to have Exclusive=false")
	}
	_, peerExecs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: sharedDisc.Key,
		Body:       "peer work",
		Target:     peerMember.ID,
		Targets:    []string{peerMember.ID},
		ClientID:   "peer-q-1",
		At:         time.Now(),
	})
	if err != nil || len(peerExecs) == 0 {
		t.Fatalf("post peer work: %v", err)
	}
	_, hostExecs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: sharedDisc.Key,
		Body:       "host work",
		Target:     bShared.MemberID,
		Targets:    []string{bShared.MemberID},
		ClientID:   "host-q-1",
		At:         time.Now(),
	})
	if err != nil || len(hostExecs) == 0 {
		t.Fatalf("post host work: %v", err)
	}

	isShared, err := h.ResetBinding(bot.ID, "oc_shared")
	if err != nil || !isShared {
		t.Fatalf("expected shared=true reset without error, got shared=%v err=%v", isShared, err)
	}
	if sd, err := d.store.Discussion(sharedDisc.Key); err != nil || sd.Status != store.DiscussionActive {
		t.Fatalf("shared discussion must stay active after /new: status=%q err=%v", sd.Status, err)
	}
	if px, err := d.store.Execution(peerExecs[0].ID); err != nil || px.State != store.ExecQueued {
		t.Fatalf("peer member queued execution must not be cancelled: state=%q err=%v", px.State, err)
	}
	if hx, err := d.store.Execution(hostExecs[0].ID); err != nil || hx.State != store.ExecCancelled {
		t.Fatalf("receiving member queued execution should be cancelled: state=%q err=%v", hx.State, err)
	}
	if hm, err := d.store.Member(bShared.MemberID); err != nil || hm.Paused != "" {
		t.Fatalf("receiving member must not be paused after shared /new: %+v err=%v", hm, err)
	}

	// 2. 独占群聊分支 A：存在无 TaskID 的 starting 轮次 + 挂起权限审批 + lark_cards 兜底
	bExcl, err := h.EnsureDiscussion(bot, "oc_p2p", "p2p", "DM", true)
	if err != nil {
		t.Fatal(err)
	}
	if !bExcl.Exclusive {
		t.Fatalf("expected auto-created p2p discussion to have Exclusive=true")
	}
	_, startExecs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: bExcl.DiscussionKey,
		Body:       "starting round",
		Target:     bExcl.MemberID,
		Targets:    []string{bExcl.MemberID},
		ClientID:   "start-1",
		At:         time.Now(),
	})
	if err != nil || len(startExecs) == 0 {
		t.Fatalf("post starting work: %v", err)
	}
	// 人工置为 starting 且不绑定 TaskID，模拟 startRound 启动窗口
	if _, ok, err := d.claimExecution(store.ClaimInput{Exec: startExecs[0].ID, At: time.Now()}); err != nil || !ok {
		t.Fatalf("claim starting exec: ok=%v err=%v", ok, err)
	}
	_ = d.store.SaveLarkCard(store.LarkCard{
		Kind: "exec", RefID: startExecs[0].ID, BotID: bot.ID, ChatID: "oc_p2p",
		ReplyTo: "om_1", CardMsgID: "om_card_1", DiscussionKey: bExcl.DiscussionKey, Status: "active",
	})

	// 挂起一个终端权限等待，验证 CancelTerminal 立即取消返回 deny
	watcher := &fakePermWatcher{}
	d.perms.SetWatcher(watcher)
	d.perms.timeout = 10 * time.Second
	holdRes := make(chan string, 1)
	go func() {
		holdRes <- d.perms.Hold(context.Background(), "t_fake_hold", "claude", json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"rm -rf /tmp/x"}}`), nil, nil)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for !d.perms.HasPending("t_fake_hold") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	d.perms.CancelTerminal("t_fake_hold")
	select {
	case res := <-holdRes:
		if res != "deny" {
			t.Fatalf("expected CancelTerminal to resolve Hold with deny, got %q", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Hold did not unblock after CancelTerminal")
	}

	isSharedExcl, err := h.ResetBinding(bot.ID, "oc_p2p")
	if err != nil || isSharedExcl {
		t.Fatalf("expected exclusive reset even with taskless starting round, shared=%v err=%v", isSharedExcl, err)
	}
	if ed, err := d.store.Discussion(bExcl.DiscussionKey); err != nil || ed.Status != store.DiscussionArchived {
		t.Fatalf("expected exclusive discussion archived, status=%q err=%v", ed.Status, err)
	}
	if sx, err := d.store.Execution(startExecs[0].ID); err != nil || sx.State != store.ExecStopped {
		t.Fatalf("expected taskless starting round stopped, state=%q err=%v", sx.State, err)
	}
	// 绑定已退役后，SyncTarget(!followRoot) 仍应通过 lark_cards 兜底定位，确保卡片可收拢
	tb, replyTo, _, ok := h.SyncTarget(bExcl.DiscussionKey, startExecs[0].ID, false)
	if !ok || tb.BotID != bot.ID || tb.ChatID != "oc_p2p" || replyTo != "om_1" {
		t.Fatalf("expected SyncTarget fallback via lark_cards after deactivation, got ok=%v tb=%+v replyTo=%q", ok, tb, replyTo)
	}
}

// TestLarkHostPostResultActionRoutingQuoteAndPermissions 验证结果卡快捷操作在真实 Daemon/Store 下：
// 1. discDone 校验 --action 数量/长度并放行合法 actions；
// 2. ExecutionReply 可跨重启读回原回复正文；
// 3. PostResultAction 定向路由回原结果卡所属成员且 Quote 指向原回复消息；
// 4. 非主人不能借按钮触发非默认写权限成员（默认成员与只读成员允许，主人允许），归档讨论返回 ErrArchived。
func TestLarkHostPostResultActionRoutingQuoteAndPermissions(t *testing.T) {
	d, w1, _ := newDiscDaemon(t)
	h := larkHost{d: d}

	bot := lark.BotConfig{
		ID: "bot_act", Name: "群助手", Profile: "bot-act", Enabled: true,
		Agent: "claude", WorkspaceID: w1.ID,
	}
	b, err := h.EnsureDiscussion(bot, "oc_act", "group", "报障群", true)
	if err != nil {
		t.Fatal(err)
	}
	// 添加两个额外成员：写权限成员 Backend 与只读成员 Reader
	backendID, _, err := d.store.AddMemberOnce(store.Member{
		ID: store.NewID("mb_"), Discussion: b.DiscussionKey, Name: "Backend",
		Agent: "claude", WorkspaceID: w1.ID, Permission: store.BotPermAsk, CreatedAt: time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	readerID, _, err := d.store.AddMemberOnce(store.Member{
		ID: store.NewID("mb_"), Discussion: b.DiscussionKey, Name: "Reader",
		Agent: "claude", WorkspaceID: w1.ID, Permission: store.BotPermReadOnly, CreatedAt: time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	finishRound := func(memberID, replyBody string, actions []string) (string, string) {
		t.Helper()
		_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
			Discussion: b.DiscussionKey, Body: "分析问题", Target: memberID, Targets: []string{memberID},
			ClientID: "c-" + store.NewID(""), At: time.Now(),
		})
		if err != nil || len(xs) != 1 {
			t.Fatalf("post round: %v", err)
		}
		taskID := store.NewID("k_")
		x, ok, err := d.claimExecution(store.ClaimInput{Exec: xs[0].ID, TaskID: taskID, At: time.Now()})
		if err != nil || !ok {
			t.Fatalf("claim: ok=%v err=%v", ok, err)
		}
		workerID := "t_w_" + taskID
		if err := d.store.BindWorker(x.ID, store.Task{
			ID: taskID, Title: "round", Agent: "claude", WorkspaceID: w1.ID,
			Worker: workerID, Status: store.TaskRunning, DiscussionID: b.DiscussionKey, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.store.AckContext(x.ID, 0, x.ContextLen); err != nil {
			t.Fatal(err)
		}
		tk, err := d.store.Task(taskID)
		if err != nil {
			t.Fatal(err)
		}
		// 超过上限应被 discDone 拒绝（且不结束轮次）
		if _, err := d.discDone(tk, taskDoneParams{
			Task: taskID, Caller: tk.Worker, Execution: x.ID, Body: replyBody,
			Actions: []string{"1", "2", "3", "4"},
		}); err == nil {
			t.Fatal("expected discDone to reject >3 actions")
		}
		if _, err := d.discDone(tk, taskDoneParams{
			Task: taskID, Caller: tk.Worker, Execution: x.ID, Body: replyBody, Actions: actions,
		}); err != nil {
			t.Fatalf("discDone valid actions failed: %v", err)
		}
		doneX, err := d.store.Execution(x.ID)
		if err != nil {
			t.Fatal(err)
		}
		return doneX.ID, doneX.Reply
	}

	// 1. 非默认写权限成员 Backend 产出的结果卡：非主人被拒，主人成功且精准路由回 Backend 并引用原回复
	beExecID, beReplyID := finishRound(backendID, "请确认是否回填表格", []string{"确认回填"})
	if gotBody, ok := h.ExecutionReply(beExecID); !ok || gotBody != "请确认是否回填表格" {
		t.Fatalf("ExecutionReply = (%q, %v), want reply body", gotBody, ok)
	}
	if _, err := h.PostResultAction(b, beExecID, "确认回填", "[Feishu chat_id=oc_act]", false); err == nil {
		t.Fatal("non-owner must not trigger non-default write member via result action")
	}
	ids, err := h.PostResultAction(b, beExecID, "确认回填", "[Feishu chat_id=oc_act parent_id=om_res_1]", true)
	if err != nil || len(ids) != 1 {
		t.Fatalf("owner PostResultAction failed: ids=%v err=%v", ids, err)
	}
	nx, err := d.store.Execution(ids[0])
	if err != nil {
		t.Fatal(err)
	}
	if nx.Member != backendID {
		t.Fatalf("follow-up execution routed to %q, want original member %q", nx.Member, backendID)
	}
	nmsg, err := d.store.DiscMessage(nx.Message)
	if err != nil {
		t.Fatal(err)
	}
	if nmsg.Quote != beReplyID {
		t.Fatalf("follow-up message quote = %q, want original reply %q", nmsg.Quote, beReplyID)
	}

	// 2. 只读成员 Reader 产出的结果卡：白名单非主人也可点击，路由回 Reader
	rdExecID, rdReplyID := finishRound(readerID, "是否补充排查日志？", []string{"继续查日志"})
	rdNextIDs, err := h.PostResultAction(b, rdExecID, "继续查日志", "[Feishu chat_id=oc_act]", false)
	if err != nil || len(rdNextIDs) != 1 {
		t.Fatalf("non-owner PostResultAction on readonly member failed: ids=%v err=%v", rdNextIDs, err)
	}
	rdNx, _ := d.store.Execution(rdNextIDs[0])
	rdMsg, _ := d.store.DiscMessage(rdNx.Message)
	if rdNx.Member != readerID || rdMsg.Quote != rdReplyID {
		t.Fatalf("readonly follow-up = (member=%q quote=%q), want (%q, %q)", rdNx.Member, rdMsg.Quote, readerID, rdReplyID)
	}

	// 3. 原成员被移除后点击其结果卡按钮：返回 ErrMemberGone，不得静默回退到默认接待成员
	if _, _, err := d.store.DrainMemberForReset(backendID, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.RemoveMember(backendID, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.PostResultAction(b, beExecID, "确认回填", "[Feishu chat_id=oc_act]", false); !errors.Is(err, store.ErrMemberGone) {
		t.Fatalf("expected ErrMemberGone when source member removed, got %v", err)
	}

	// 4. 归档讨论后点击结果卡按钮返回 store.ErrArchived
	if _, _, err := d.store.ArchiveAndDrainDiscussion(b.DiscussionKey, "reset by /new", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.PostResultAction(b, beExecID, "确认回填", "[Feishu chat_id=oc_act]", true); err == nil || !strings.Contains(strings.ToLower(err.Error()), "archived") {
		t.Fatalf("expected archived error, got %v", err)
	}
}

func TestLarkHostPostResultActionRetryCreatesFreshExecution(t *testing.T) {
	d, w1, _ := newDiscDaemon(t)
	h := larkHost{d: d}

	bot := lark.BotConfig{
		ID: "bot_retry", Name: "群助手", Profile: "bot-retry", Enabled: true,
		Agent: "claude", WorkspaceID: w1.ID,
	}
	b, err := h.EnsureDiscussion(bot, "oc_retry", "group", "重试群", true)
	if err != nil {
		t.Fatal(err)
	}

	_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: b.DiscussionKey, Body: "分析问题", Target: b.MemberID, Targets: []string{b.MemberID},
		ClientID: "c-src-" + store.NewID(""), At: time.Now(),
	})
	if err != nil || len(xs) != 1 {
		t.Fatalf("post src round: %v", err)
	}
	srcExecID := xs[0].ID
	srcTaskID := store.NewID("k_")
	x, ok, err := d.claimExecution(store.ClaimInput{Exec: srcExecID, TaskID: srcTaskID, At: time.Now()})
	if err != nil || !ok {
		t.Fatalf("claim src: ok=%v err=%v", ok, err)
	}
	if err := d.store.BindWorker(x.ID, store.Task{
		ID: srcTaskID, Title: "src", Agent: "claude", WorkspaceID: w1.ID,
		Worker: "t_w_" + srcTaskID, Status: store.TaskRunning, DiscussionID: b.DiscussionKey, CreatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.store.AckContext(x.ID, 0, x.ContextLen); err != nil {
		t.Fatal(err)
	}
	tk, err := d.store.Task(srcTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.discDone(tk, taskDoneParams{
		Task: srcTaskID, Caller: tk.Worker, Execution: x.ID,
		Body: "请确认操作", Actions: []string{"确认回填", "取消"},
	}); err != nil {
		t.Fatalf("discDone src: %v", err)
	}
	if err := h.SaveCard(store.LarkCard{
		Kind: "result", RefID: srcExecID, BotID: bot.ID, ChatID: "oc_retry",
		CardMsgID: "om_res_retry", DiscussionKey: b.DiscussionKey, Status: "done",
		Actions: []string{"确认回填", "取消"},
	}); err != nil {
		t.Fatal(err)
	}

	// 第一次点击「确认回填」
	claimed, _, err := h.ClaimResultAction(srcExecID, "确认回填")
	if err != nil || !claimed {
		t.Fatalf("first claim: claimed=%v err=%v", claimed, err)
	}
	firstIDs, err := h.PostResultActionCaller(b, srcExecID, "确认回填", "[Feishu chat_id=oc_retry]", true, "ou_owner", "", "Owner")
	if err != nil || len(firstIDs) != 1 {
		t.Fatalf("first PostResultActionCaller: ids=%v err=%v", firstIDs, err)
	}
	firstExecID := firstIDs[0]

	// 模拟首轮快捷动作被取消/终止并由 finishInlineResultAction 释放占领
	if ok, err := d.store.CancelExecution(firstExecID); err != nil || !ok {
		t.Fatalf("CancelExecution: ok=%v err=%v", ok, err)
	}
	if err := h.ResetResultAction(srcExecID, "确认回填"); err != nil {
		t.Fatalf("ResetResultAction: %v", err)
	}

	// 第二次重试点击「确认回填」：必须创建全新排队执行，不能复用已终止的 firstExecID
	claimed2, _, err := h.ClaimResultAction(srcExecID, "确认回填")
	if err != nil || !claimed2 {
		t.Fatalf("retry claim: claimed=%v err=%v", claimed2, err)
	}
	retryIDs, err := h.PostResultActionCaller(b, srcExecID, "确认回填", "[Feishu chat_id=oc_retry]", true, "ou_owner", "", "Owner")
	if err != nil || len(retryIDs) != 1 {
		t.Fatalf("retry PostResultActionCaller: ids=%v err=%v", retryIDs, err)
	}
	if retryIDs[0] == firstExecID {
		t.Fatalf("retry reused stale terminal execution %q instead of scheduling a fresh execution", retryIDs[0])
	}
	retryExec, err := d.store.Execution(retryIDs[0])
	if err != nil {
		t.Fatalf("load retry exec: %v", err)
	}
	if retryExec.State != store.ExecQueued {
		t.Fatalf("retry exec state = %q, want %q", retryExec.State, store.ExecQueued)
	}

	// 再次终止后改点另一个按钮「取消」：同样必须创建新执行并携带「取消」正文
	if ok, err := d.store.CancelExecution(retryExec.ID); err != nil || !ok {
		t.Fatalf("CancelExecution retry: ok=%v err=%v", ok, err)
	}
	if err := h.ResetResultAction(srcExecID, "确认回填"); err != nil {
		t.Fatalf("ResetResultAction 2: %v", err)
	}
	claimed3, _, err := h.ClaimResultAction(srcExecID, "取消")
	if err != nil || !claimed3 {
		t.Fatalf("second button claim: claimed=%v err=%v", claimed3, err)
	}
	cancelIDs, err := h.PostResultActionCaller(b, srcExecID, "取消", "[Feishu chat_id=oc_retry]", true, "ou_owner", "", "Owner")
	if err != nil || len(cancelIDs) != 1 {
		t.Fatalf("cancel PostResultActionCaller: ids=%v err=%v", cancelIDs, err)
	}
	if cancelIDs[0] == firstExecID || cancelIDs[0] == retryExec.ID {
		t.Fatalf("cancel reused stale execution %q", cancelIDs[0])
	}
	cancelExec, err := d.store.Execution(cancelIDs[0])
	if err != nil {
		t.Fatalf("load cancel exec: %v", err)
	}
	cancelMsg, err := d.store.DiscMessage(cancelExec.Message)
	if err != nil {
		t.Fatalf("load cancel msg: %v", err)
	}
	if !strings.Contains(cancelMsg.Body, "取消") {
		t.Fatalf("cancel message body = %q, want to contain 取消", cancelMsg.Body)
	}
}
