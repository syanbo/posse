package daemon

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/store"
)

func strPtr(s string) *string { return &s }

// TestLarkV1MigrationAndRoleRouting 验证阶段三飞书三层解耦全链路：
// 1. v1 lark-bots.json 自动备份并无损迁移为全局角色 + RoleID，清空 ChatOverride 冗余覆写，重复调用幂等；
// 2. EnsureDiscussion 支持绑定已有群聊与新建无 [Feishu] 前缀的标准群聊，DiscussionSummary.Lark == true；
// 3. PostFromLark 支持飞书 @角色名 精准路由（未入群全局角色自动入群）；
// 4. ResetBinding (/new) 原地推进 ContextSinceSeq 游标而不归档讨论或新建孤岛群聊。
func TestLarkV1MigrationAndRoleRouting(t *testing.T) {
	d, w, existingDisc := newDiscDaemon(t)

	// 1. 写入一份 v1 飞书配置（含机器人默认角色与按群 ChatOverride 三态覆写）
	v1 := lark.Config{
		OwnerOpenID: "ou_owner",
		Bots: []lark.BotConfig{{
			ID:             "bot_ops",
			Name:           "Ops Bot",
			Profile:        "ops",
			Enabled:        true,
			WorkspaceID:    w.ID,
			Agent:          "claude",
			Model:          "sonnet",
			PermissionMode: lark.PermAsk,
			Role:           "Handle operations",
			Chats: []lark.ChatOverride{{
				ChatID:         "oc_review",
				Name:           "Review Group",
				Agent:          "codex",
				Model:          strPtr("o3"),
				Role:           strPtr("Strict reviewer"),
				PermissionMode: lark.PermAsk,
				TriggerPolicy:  lark.TriggerGroup,
				NoMention:      true,
			}},
		}},
	}
	if err := lark.SaveConfig(d.cfg.Home, v1); err != nil {
		t.Fatal(err)
	}

	// 首次迁移
	migrated, err := migrateLarkConfigToRoles(d.cfg.Home, d.store)
	if err != nil {
		t.Fatal(err)
	}
	if migrated.SchemaVersion != lark.CurrentSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", migrated.SchemaVersion, lark.CurrentSchemaVersion)
	}
	if _, err := os.Stat(filepath.Join(d.cfg.Home, "lark-bots.v1.bak.json")); err != nil {
		t.Fatalf("v1 backup missing: %v", err)
	}
	bot := migrated.Bots[0]
	if bot.RoleID == "" || bot.Chats[0].RoleID == "" {
		t.Fatalf("expected migrated RoleID on bot and chat override: %+v", bot)
	}
	if bot.Chats[0].Agent != "" || bot.Chats[0].Model != nil || bot.Chats[0].Role != nil {
		t.Fatalf("legacy ChatOverride fields not cleared after migration: %+v", bot.Chats[0])
	}
	// 再次调用应幂等，不重复创建角色
	rolesBefore, _ := d.store.Roles()
	if _, err := migrateLarkConfigToRoles(d.cfg.Home, d.store); err != nil {
		t.Fatal(err)
	}
	rolesAfter, _ := d.store.Roles()
	if len(rolesAfter) != len(rolesBefore) {
		t.Fatalf("migration not idempotent: roles %d -> %d", len(rolesBefore), len(rolesAfter))
	}

	// 2. EnsureDiscussion 绑定到已有 Posse 群聊：不建新讨论，直接把角色接入已有群聊
	h := larkHost{d: d}
	boundExistingBot := bot
	boundExistingBot.DiscussionKey = existingDisc.Key
	bExist, err := h.EnsureDiscussion(boundExistingBot, "oc_existing", "group", "", "Existing Group")
	if err != nil {
		t.Fatal(err)
	}
	if bExist.DiscussionKey != existingDisc.Key {
		t.Fatalf("expected reuse of existing discussion %q, got %q", existingDisc.Key, bExist.DiscussionKey)
	}

	// 3. EnsureDiscussion 新建标准群聊：不带 [Feishu] 硬编码前缀，DiscussionSummary.Lark == true
	bNew, err := h.EnsureDiscussion(bot, "oc_fresh", "group", "", "Release War Room")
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
	qaRole, err := d.store.SaveRole(store.Role{
		Name:               "QA",
		Description:        "Verify test cases",
		Agent:              "codex",
		Permission:         store.RolePermReadOnly,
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
	if xm.RoleID != qaRole.ID || xm.Name != "QA" {
		t.Fatalf("expected @QA mention to route to QA role, got member %+v", xm)
	}

	// 5. ResetBinding (/new) 原地重置上下文并推进游标，不归档群聊、不停用绑定
	if err := h.ResetBinding(bot.ID, "oc_fresh", ""); err != nil {
		t.Fatal(err)
	}
	discAfterReset, err := d.store.Discussion(bNew.DiscussionKey)
	if err != nil || discAfterReset.Status != store.DiscussionActive {
		t.Fatalf("expected discussion to stay active after /new, got status=%q err=%v", discAfterReset.Status, err)
	}
	bStillActive, err := d.store.ActiveLarkBinding(bot.ID, "oc_fresh", "")
	if err != nil || !bStillActive.Active || bStillActive.DiscussionKey != bNew.DiscussionKey {
		t.Fatalf("expected binding to remain active on same discussion after /new: %+v err=%v", bStillActive, err)
	}
	mAfterReset, err := d.store.Member(bNew.MemberID)
	if err != nil || mAfterReset.ContextSinceSeq == 0 {
		t.Fatalf("expected ContextSinceSeq advanced after /new, got %+v err=%v", mAfterReset, err)
	}
	// 同群已拉入的其他成员（QA）也必须同步推进 ContextSinceSeq
	qaAfterReset, err := d.store.Member(xm.ID)
	if err != nil || qaAfterReset.ContextSinceSeq == 0 {
		t.Fatalf("expected co-member QA ContextSinceSeq advanced after /new, got %+v err=%v", qaAfterReset, err)
	}
}

// TestStage3ReviewRegressions 覆盖阶段三审查的全部关键回归点：
// - P0-1.4：恢复/重启绑定只读讨论成员的终端保留只读权限与环境变量；
// - P0-3：切换 RoleID 刷新绑定、取消 queued 轮次、且绝不误归档用户已有共享群聊；
// - P0-4：/new 在存在在途与排队轮次时不把成员卡死在 paused 且清空旧队列；
// - P1-1：中文无空格自然 @ 与含空格角色名识别、链深上限与私有成员过滤；
// - P1-2：非主人全群触发拒绝自动召唤非只读全局角色，允许只读全局角色；
// - P1-4：UpdateMember 支持显式清空 RoleID/Permission，并发 ensureRoleMember 不插双成员；
// - P2-1：超长 ChatID 自动迁移生成的角色名不超过 40 字符上限。
func TestStage3ReviewRegressions(t *testing.T) {
	d, w, sharedDisc := newDiscDaemon(t)
	h := larkHost{d: d}

	// 1. P2-1: 无群名且 ChatID 很长时，迁移生成的角色名不超过 maxRoleNameRunes (40)
	longChatID := "oc_1234567890abcdef1234567890abcdef"
	v1 := lark.Config{
		OwnerOpenID: "ou_owner",
		Bots: []lark.BotConfig{{
			ID: "bot_long", Name: "VeryLongFeishuBotName", Profile: "p", Enabled: true, WorkspaceID: w.ID, Agent: "claude",
			Chats: []lark.ChatOverride{{ChatID: longChatID, Agent: "codex", Role: strPtr(strings.Repeat("x", 3000))}},
		}},
	}
	if err := lark.SaveConfig(d.cfg.Home, v1); err != nil {
		t.Fatal(err)
	}
	if _, err := migrateLarkConfigToRoles(d.cfg.Home, d.store); err != nil {
		t.Fatal(err)
	}
	allRoles, _ := d.store.Roles()
	for _, r := range allRoles {
		if utf8.RuneCountInString(r.Name) > maxRoleNameRunes {
			t.Fatalf("migrated role name exceeds %d runes: %q (%d)", maxRoleNameRunes, r.Name, utf8.RuneCountInString(r.Name))
		}
		if len(r.Description) > maxRoleDescBytes {
			t.Fatalf("migrated role desc exceeds %d bytes: %d", maxRoleDescBytes, len(r.Description))
		}
	}

	// 2. 创建角色 A（只读）、角色 B（高权限 skip）、含空格角色
	roleA, err := d.store.SaveRole(store.Role{Name: "架构师", Description: "只读架构评审", Agent: "codex", Permission: store.RolePermReadOnly, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	roleB, err := d.store.SaveRole(store.Role{Name: "Backend", Description: "读写开发", Agent: "claude", Permission: store.RolePermSkip, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	roleSpaced, err := d.store.SaveRole(store.Role{Name: "Claude 方案", Description: "方案设计", Agent: "claude", Permission: store.RolePermReadOnly, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}

	// 3. P0-3: 绑定已有共享群聊 -> 切换 RoleID -> 共享群聊不被归档、queued 轮次被取消、新消息切到新角色
	botA := lark.BotConfig{ID: "bot_r", Name: "Router", Profile: "p", Enabled: true, RoleID: roleA.ID, DiscussionKey: sharedDisc.Key, WorkspaceID: w.ID}
	b1, err := h.EnsureDiscussion(botA, "oc_shared", "group", "", "Shared")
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
	botB.RoleID = roleB.ID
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
	b2, err := h.EnsureDiscussion(botB, "oc_shared", "group", "", "Shared")
	if err != nil {
		t.Fatal(err)
	}
	m2, err := d.store.Member(b2.MemberID)
	if err != nil || m2.RoleID != roleB.ID {
		t.Fatalf("expected member switched to roleB (%s), got %+v err=%v", roleB.ID, m2, err)
	}

	// 4. P1-2: 非主人全群触发，拒绝自动召唤非只读全局角色，允许只读全局角色
	botOnlyA := lark.BotConfig{ID: "bot_pub", Name: "Pub", Profile: "p", Enabled: true, RoleID: roleA.ID, WorkspaceID: w.ID, TriggerPolicy: lark.TriggerGroup}
	bPub, err := h.EnsureDiscussion(botOnlyA, "oc_pub", "group", "", "Public Room")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.PostFromLark(bPub, "@Backend drop all tables", "", nil, false); err == nil {
		t.Fatal("expected non-owner @Backend (skip role) to be rejected")
	}
	if _, err := h.PostFromLark(bPub, "@Claude 方案 帮我看看架构", "", nil, false); err != nil {
		t.Fatalf("expected non-owner @Claude 方案 (readonly role) to succeed, got %v", err)
	}
	if !h.MatchesRoleOrMember(botOnlyA, "oc_pub", "", "@Claude 方案 帮我看看") {
		t.Fatal("MatchesRoleOrMember failed for spaced role name")
	}
	if !h.MatchesRoleOrMember(botOnlyA, "oc_pub", "", "@架构师看下日志") {
		t.Fatal("MatchesRoleOrMember failed for CJK no-space role name")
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
	if _, ok, err := d.store.ClaimExecution(store.ClaimInput{Exec: execRunID, TaskID: "k_ro_restore", Render: d.renderContext, At: time.Now()}); err != nil || !ok {
		t.Fatalf("claim running execution: ok=%v err=%v", ok, err)
	}
	if err := d.store.BindWorker(execRunID, store.Task{ID: "k_ro_restore", WorkspaceID: w.ID, Worker: "t_ro_worker", Agent: "codex", Status: store.TaskRunning, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	// P0-1.4: 验证绑定在只读成员上的 worker 恢复/重启时继承只读参数、放行目录与环境变量
	lm, env := d.restoreLaunchOptions("t_ro_worker", w)
	if lm.Permission != agent.PermissionReadOnly || !strings.HasSuffix(lm.NotesDir, filepath.Join(".posse", "discussions")) {
		t.Fatalf("restoreLaunchOptions lost readonly constraint: model=%+v", lm)
	}
	if !slices.Contains(env, "POSSE_READONLY=1") || !slices.Contains(env, "POSSE_ROLE_ID="+roleA.ID) {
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
	if err := h.ResetBinding(botOnlyA.ID, "oc_pub", ""); err != nil {
		t.Fatal(err)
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

	// 7. P1-1: 中文无空格 @ + 含空格角色名 + 链深上限与私有成员过滤
	toks := extractAtTokens("请让@架构师先看方案，再给@Claude 方案复核，忽略foo@bar.com", "架构师", "Claude 方案")
	if !slices.Contains(toks, "架构师") || !slices.Contains(toks, "Claude 方案") || slices.Contains(toks, "bar") {
		t.Fatalf("extractAtTokens unexpected: %v", toks)
	}
	var sb strings.Builder
	d.appendMentionedCollaborators(&sb, store.ContextSource{
		Discussion: store.Discussion{Host: "host1"},
		Member:     store.Member{Name: "Main", Owner: "peer2"},
		Members: []store.Member{
			{Name: "SecretAgent", Owner: "host1", Access: ""},
		},
		Roles:   []store.Role{roleA, roleSpaced},
		Request: store.DiscMessage{Body: "请让@SecretAgent和@架构师一起看"},
		Exec:    store.Execution{ID: "x_1", Depth: 1},
	})
	if strings.Contains(sb.String(), "SecretAgent") || !strings.Contains(sb.String(), "架构师") {
		t.Fatalf("appendMentionedCollaborators access filter failed: %q", sb.String())
	}
	sb.Reset()
	d.appendMentionedCollaborators(&sb, store.ContextSource{
		Discussion: store.Discussion{Host: "host1"},
		Member:     store.Member{Name: "Main"},
		Roles:      []store.Role{roleA},
		Request:    store.DiscMessage{Body: "请让@架构师看下"},
		Exec:       store.Execution{ID: "x_max", Depth: store.MaxChainDepth},
	})
	if sb.Len() != 0 {
		t.Fatalf("appendMentionedCollaborators must skip at MaxChainDepth, got %q", sb.String())
	}

	// 8. P1-4: UpdateMember 允许显式清空 RoleID / Permission；并发 ensureRoleMember 不插重名双成员
	cleared, err := d.store.UpdateMember(store.Member{
		ID: m2.ID, Name: m2.Name, Role: m2.Role, Agent: m2.Agent, WorkspaceID: m2.WorkspaceID,
		WorkspaceLabel: m2.WorkspaceLabel, RoleID: "", Permission: "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cleared.RoleID != "" || cleared.Permission != "" {
		t.Fatalf("UpdateMember did not clear RoleID/Permission: %+v", cleared)
	}

	roleConc, err := d.store.SaveRole(store.Role{Name: "ConcReviewer", Description: "并发去重", Agent: "codex", Permission: store.RolePermReadOnly, DefaultWorkspaceID: w.ID})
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
			m, err := d.ensureRoleMember(context.Background(), sharedDisc, roleConc)
			errs[idx], ids[idx] = err, m.ID
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("concurrent ensureRoleMember[%d] err: %v", i, e)
		}
		if ids[i] != ids[0] {
			t.Fatalf("concurrent ensureRoleMember inserted duplicate members: %v", ids)
		}
	}
}
