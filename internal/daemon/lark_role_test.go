package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	execID, err := h.PostFromLark(bNew, "@QA check regression logs", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	x, err := d.store.Execution(execID)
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
}
