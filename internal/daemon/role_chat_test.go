package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"posse/internal/lark"
	"posse/internal/store"
)

func TestRoleChatOpenListResetAndLarkSync(t *testing.T) {
	d, w, legacyGroupDisc := newDiscDaemon(t)
	ctx := context.Background()

	// 创建两个全局机器人：一个用于主 1:1 直聊 + 飞书单聊，一个用于只读值班同事群分身
	devRole, err := d.store.SaveRole(store.Role{
		Name:               "Dev Partner",
		Description:        "Primary coding bot",
		Agent:              "claude",
		Permission:         store.RolePermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	oncallRole, err := d.store.SaveRole(store.Role{
		Name:               "OnCall Reader",
		Description:        "Read-only incident triage",
		Agent:              "claude",
		Permission:         store.RolePermReadOnly,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.writeRoleSoul(devRole.ID, "Keep replies crisp."); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.writeRoleMemory(devRole.ID, "- always run go test"); err != nil {
		t.Fatal(err)
	}

	// 配置 1 个飞书应用：单聊默认接待 devRole，同事群 oc_oncall 路由给 oncallRole
	cfg := lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{{
			ID:            "lbot_main",
			Name:          "Main Lark App",
			Profile:       "default",
			Enabled:       true,
			RoleID:        devRole.ID,
			WorkspaceID:   w.ID,
			TriggerPolicy: lark.TriggerSelf,
			Chats: []lark.ChatOverride{{
				ChatID:        "oc_oncall",
				Name:          "Payment OnCall Group",
				RoleID:        oncallRole.ID,
				WorkspaceID:   w.ID,
				TriggerPolicy: lark.TriggerGroup,
			}},
		}},
	}
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		t.Fatal(err)
	}

	// 1. 桌面端先打开 devRole 的 1:1 专属直聊（幂等）
	openRaw, _ := json.Marshal(map[string]string{"id": devRole.ID})
	res1Any, err := d.roleChatOpen(ctx, openRaw)
	if err != nil {
		t.Fatalf("roleChatOpen: %v", err)
	}
	res1 := res1Any.(map[string]any)
	disc1 := res1["discussion"].(store.Discussion)
	if disc1.BotRoleID != devRole.ID || !res1["created"].(bool) {
		t.Fatalf("unexpected first open: disc=%+v created=%v", disc1, res1["created"])
	}
	res2Any, err := d.roleChatOpen(ctx, openRaw)
	if err != nil {
		t.Fatalf("second roleChatOpen: %v", err)
	}
	res2 := res2Any.(map[string]any)
	disc2 := res2["discussion"].(store.Discussion)
	if disc2.Key != disc1.Key || res2["created"].(bool) {
		t.Fatalf("expected idempotent reuse, got %s vs %s", disc2.Key, disc1.Key)
	}

	// 2. 飞书单聊（p2p）发来消息时，自动复用桌面端这条 1:1 专属直聊（双向同步）
	dmBinding, err := (larkHost{d: d}).EnsureDiscussion(cfg.Bots[0], "oc_dm_owner", "p2p", "", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion p2p: %v", err)
	}
	if dmBinding.DiscussionKey != disc1.Key {
		t.Fatalf("expected p2p to reuse desktop 1:1 chat %s, got %s", disc1.Key, dmBinding.DiscussionKey)
	}

	// 3. 飞书同事群分身（group）发来消息时，创建独立讨论，绝不混入 oncallRole 或 devRole 的 1:1 私聊
	effGrp, _ := cfg.Bots[0].EffectiveForChat("oc_oncall")
	grpBinding, err := (larkHost{d: d}).EnsureDiscussion(effGrp, "oc_oncall", "group", "Payment OnCall Group", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion group: %v", err)
	}
	if grpBinding.DiscussionKey == disc1.Key {
		t.Fatalf("group chat must not share 1:1 discussion")
	}
	grpDisc, err := d.store.Discussion(grpBinding.DiscussionKey)
	if err != nil || grpDisc.BotRoleID != "" {
		t.Fatalf("group chat should not be marked as 1:1 bot chat: %+v err=%v", grpDisc, err)
	}

	// 4. role.chat.list 汇总机器人 1:1 直聊与飞书同事群，且彻底不包含普通旧多人群聊 legacyGroupDisc
	listAny, err := d.roleChatList(ctx, nil)
	if err != nil {
		t.Fatalf("roleChatList: %v", err)
	}
	listMap := listAny.(map[string]any)
	items := listMap["items"].([]roleChatItem)
	if len(items) != 2 {
		t.Fatalf("expected 2 bot items, got %d", len(items))
	}
	var gotDev, gotOncall roleChatItem
	for _, it := range items {
		if it.Role.ID == devRole.ID {
			gotDev = it
		}
		if it.Role.ID == oncallRole.ID {
			gotOncall = it
		}
		if it.DirectChat != nil && it.DirectChat.Key == legacyGroupDisc.Key {
			t.Fatalf("legacy group discussion leaked into directChat")
		}
		for _, g := range it.LarkGroups {
			if g.Discussion != nil && g.Discussion.Key == legacyGroupDisc.Key {
				t.Fatalf("legacy group discussion leaked into larkGroups")
			}
		}
	}
	if gotDev.DirectChat == nil || gotDev.DirectChat.Key != disc1.Key || !gotDev.DirectChat.Lark || gotDev.LarkDMAppID != "lbot_main" {
		t.Fatalf("unexpected dev item: %+v", gotDev)
	}
	if len(gotOncall.LarkGroups) != 1 || gotOncall.LarkGroups[0].ChatID != "oc_oncall" || gotOncall.LarkGroups[0].Discussion == nil || gotOncall.LarkGroups[0].Discussion.Key != grpBinding.DiscussionKey {
		t.Fatalf("unexpected oncall item: %+v", gotOncall)
	}

	// 5. role.chat.reset (/new) 归档旧 1:1 会话、退役旧飞书绑定并立即重建新 1:1 会话，同时保留 SOUL/MEMORY
	resetRaw, _ := json.Marshal(map[string]string{"id": devRole.ID, "discussion": disc1.Key})
	resetAny, err := d.roleChatReset(ctx, resetRaw)
	if err != nil {
		t.Fatalf("roleChatReset: %v", err)
	}
	resetMap := resetAny.(map[string]any)
	nextDisc := resetMap["discussion"].(store.Discussion)
	if resetMap["archived"].(string) != disc1.Key || nextDisc.Key == "" || nextDisc.Key == disc1.Key {
		t.Fatalf("unexpected reset result: %+v", resetMap)
	}
	oldDisc, _ := d.store.Discussion(disc1.Key)
	if oldDisc.Status != store.DiscussionArchived {
		t.Fatalf("expected old 1:1 chat archived, got %s", oldDisc.Status)
	}
	if soul, _, _ := d.readRoleSoul(devRole.ID); soul == "" {
		t.Fatalf("SOUL.md should be preserved after reset")
	}
	if mem, _, _ := d.readRoleMemory(devRole.ID); mem == "" {
		t.Fatalf("MEMORY.md should be preserved after reset")
	}
}

func TestRoleChatSecurityIsolationAndMobileGateway(t *testing.T) {
	d, w, legacyGroupDisc := newDiscDaemon(t)
	ctx := context.Background()

	// 第二个工作区，用于验证默认工作区变更在 /new 后生效以及非法 --workspace 被拒绝
	ws2Dir := t.TempDir()
	w2 := store.Workspace{ID: "w_second", ProjectID: w.ProjectID, Name: "ws2", Path: ws2Dir}
	if err := d.store.AddWorkspace(w2); err != nil {
		t.Fatal(err)
	}

	devRole, err := d.store.SaveRole(store.Role{
		Name:               "Owner Bot",
		Description:        "Private assistant",
		Agent:              "claude",
		Permission:         store.RolePermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg := lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{{
			ID:            "lbot_iso",
			Name:          "Iso App",
			Profile:       "default",
			Enabled:       true,
			RoleID:        devRole.ID,
			WorkspaceID:   w.ID,
			TriggerPolicy: lark.TriggerSelf,
			Chats: []lark.ChatOverride{{
				ChatID:        "oc_colleague_grp",
				Name:          "Colleague Group",
				RoleID:        devRole.ID,
				WorkspaceID:   w.ID,
				TriggerPolicy: lark.TriggerGroup,
			}},
		}},
	}
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		t.Fatal(err)
	}

	// 1. 打开主人的 1:1 直聊，并用两个不同的飞书单聊（主人 + 非主人同事）验证隔离与多绑定重置
	openRaw, _ := json.Marshal(map[string]string{"id": devRole.ID})
	openAny, err := d.roleChatOpen(ctx, openRaw)
	if err != nil {
		t.Fatalf("roleChatOpen: %v", err)
	}
	ownerDisc := openAny.(map[string]any)["discussion"].(store.Discussion)

	host := larkHost{d: d}
	// 非主人同事发来 p2p 单聊：绝不可并入主人的 1:1 直聊，且 BotRoleID 为空、SyncTarget 不向其同步桌面消息
	colleagueDM, err := host.EnsureDiscussion(cfg.Bots[0], "oc_dm_colleague", "p2p", "Colleague DM", false)
	if err != nil {
		t.Fatalf("EnsureDiscussion colleague p2p: %v", err)
	}
	if colleagueDM.DiscussionKey == ownerDisc.Key {
		t.Fatalf("non-owner p2p must NOT reuse owner 1:1 chat %s", ownerDisc.Key)
	}
	if colleagueDM.IsOwner {
		t.Fatalf("non-owner p2p binding must have IsOwner=false")
	}
	colDisc, _ := d.store.Discussion(colleagueDM.DiscussionKey)
	if colDisc.BotRoleID != "" {
		t.Fatalf("non-owner p2p discussion must not set BotRoleID, got %q", colDisc.BotRoleID)
	}
	if _, _, _, ok := host.SyncTarget(colleagueDM.DiscussionKey, "x_desktop_reply", false); ok {
		t.Fatalf("SyncTarget must not push desktop reply to non-owner p2p binding")
	}

	// 主人自己发来 p2p 单聊：复用 ownerDisc 且 IsOwner=true，SyncTarget 允许回写
	ownerDM, err := host.EnsureDiscussion(cfg.Bots[0], "oc_dm_owner_1", "p2p", "", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion owner p2p: %v", err)
	}
	if ownerDM.DiscussionKey != ownerDisc.Key || !ownerDM.IsOwner {
		t.Fatalf("owner p2p should reuse %s with IsOwner=true, got %+v", ownerDisc.Key, ownerDM)
	}
	if tb, _, _, ok := host.SyncTarget(ownerDisc.Key, "x_desktop_reply", false); !ok || tb.ChatID != "oc_dm_owner_1" {
		t.Fatalf("SyncTarget should route owner desktop reply to owner p2p, got ok=%v tb=%+v", ok, tb)
	}

	// 即使 1:1 直聊上挂了多条活跃飞书绑定（例如两个飞书应用都绑了同一机器人），/new 仍应一次性归档并全部停用
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID: "lb_extra", BotID: "lbot_second", ChatID: "oc_dm_owner_2", ChatType: "p2p",
		DiscussionKey: ownerDisc.Key, MemberID: ownerDM.MemberID, WorkspaceID: w.ID,
		Agent: "claude", Active: true, Exclusive: true, IsOwner: true,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. 更新机器人的默认工作区后执行 /new，新直聊应立即切到新默认工作区且旧直聊的所有绑定均停用
	devRole.DefaultWorkspaceID = w2.ID
	if _, err := d.store.SaveRole(devRole); err != nil {
		t.Fatal(err)
	}
	resetRaw, _ := json.Marshal(map[string]string{"id": devRole.ID, "discussion": ownerDisc.Key})
	resetAny, err := d.roleChatReset(ctx, resetRaw)
	if err != nil {
		t.Fatalf("multi-binding roleChatReset: %v", err)
	}
	nextDisc := resetAny.(map[string]any)["discussion"].(store.Discussion)
	if nextDisc.WorkspaceID != w2.ID {
		t.Fatalf("expected reopened chat to use updated default workspace %s, got %s", w2.ID, nextDisc.WorkspaceID)
	}
	if oldD, _ := d.store.Discussion(ownerDisc.Key); oldD.Status != store.DiscussionArchived {
		t.Fatalf("expected old multi-binding 1:1 chat archived, got %s", oldD.Status)
	}
	if left, _ := d.store.LarkBindingsByDiscussion(ownerDisc.Key); len(left) != 0 {
		t.Fatalf("expected all lark bindings deactivated after /new, got %d", len(left))
	}

	// 3. 飞书同事群：discussion.show 必须返回 Lark=true，且 /new 重置同事群时不得误创建/切入 1:1 私聊
	effGrp, _ := cfg.Bots[0].EffectiveForChat("oc_colleague_grp")
	grpB, err := host.EnsureDiscussion(effGrp, "oc_colleague_grp", "group", "Colleague Group", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion group: %v", err)
	}
	showRaw, _ := json.Marshal(map[string]string{"discussion": grpB.DiscussionKey})
	showAny, err := d.discShow(ctx, showRaw)
	if err != nil {
		t.Fatalf("discShow: %v", err)
	}
	showView := showAny.(discView)
	if !showView.Discussion.Lark || showView.Discussion.LarkChatType != "group" {
		t.Fatalf("discShow must populate Lark/LarkChatType, got %+v", showView.Discussion)
	}
	grpResetRaw, _ := json.Marshal(map[string]string{"discussion": grpB.DiscussionKey})
	grpResetAny, err := d.roleChatReset(ctx, grpResetRaw)
	if err != nil {
		t.Fatalf("group roleChatReset: %v", err)
	}
	grpResetMap := grpResetAny.(map[string]any)
	if _, hasNext := grpResetMap["discussion"]; hasNext {
		t.Fatalf("resetting a Feishu colleague group must not reopen a 1:1 DM, got %+v", grpResetMap)
	}

	// 4. 安全校验：非法 --workspace、任意普通讨论、以及只读沙箱 caller 均被拒绝
	badWSRaw, _ := json.Marshal(map[string]string{"id": devRole.ID, "workspaceId": "ws_nonexistent"})
	if _, err := d.roleChatOpen(ctx, badWSRaw); err == nil {
		t.Fatalf("expected invalid workspaceId to be rejected")
	}
	badResetRaw, _ := json.Marshal(map[string]string{"discussion": legacyGroupDisc.Key})
	if _, err := d.roleChatReset(ctx, badResetRaw); err == nil {
		t.Fatalf("expected role.chat.reset to reject arbitrary non-bot discussion")
	}
	// 构造一个只读角色 worker 终端，验证其 caller 被 role.chat.open 与 role.chat.reset 拒绝
	roRole, err := d.store.SaveRole(store.Role{Name: "RO Guard", Agent: "claude", Permission: store.RolePermReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	roTermID := "t_ro_guard"
	if err := d.store.AddTask(store.Task{
		ID: "k_ro_guard", Worker: roTermID, WorkspaceID: w.ID,
		RoleID: roRole.ID, Permission: store.RolePermReadOnly, Status: store.TaskRunning,
	}); err != nil {
		t.Fatal(err)
	}
	roOpenRaw, _ := json.Marshal(map[string]string{"id": devRole.ID, "caller": roTermID})
	if _, err := d.roleChatOpen(ctx, roOpenRaw); err == nil {
		t.Fatalf("expected readonly caller to be rejected by role.chat.open")
	}
	roResetRaw, _ := json.Marshal(map[string]string{"id": devRole.ID, "caller": roTermID})
	if _, err := d.roleChatReset(ctx, roResetRaw); err == nil {
		t.Fatalf("expected readonly caller to be rejected by role.chat.reset")
	}

	// 5. Mobile 网关端到端转发 role.chat.list / role.chat.open / role.chat.reset
	mh := mobileHost{d: d}
	mListAny, err := mh.Discussions(ctx, "dev_phone", "role.chat.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("mobile role.chat.list: %v", err)
	}
	mList := mListAny.(map[string]any)
	if _, ok := mList["items"].([]any); !ok {
		t.Fatalf("expected items array from mobile role.chat.list, got %#v", mList)
	}
	mOpenRaw, _ := json.Marshal(map[string]string{
		"id":          roRole.ID,
		"workspaceId": w.ProjectID + "::" + w.ID,
	})
	mOpenAny, err := mh.Discussions(ctx, "dev_phone", "role.chat.open", mOpenRaw)
	if err != nil {
		t.Fatalf("mobile role.chat.open: %v", err)
	}
	mDisc := mOpenAny.(map[string]any)["discussion"].(map[string]any)
	if mDisc["workspaceId"] != w.ProjectID+"::"+w.ID {
		t.Fatalf("expected mobile workspaceId proj::wid, got %v", mDisc["workspaceId"])
	}
	if _, ok := mDisc["projectPath"]; ok {
		t.Fatalf("mobile output must strip projectPath")
	}
	mResetRaw, _ := json.Marshal(map[string]string{"id": roRole.ID})
	if _, err := mh.Discussions(ctx, "dev_phone", "role.chat.reset", mResetRaw); err != nil {
		t.Fatalf("mobile role.chat.reset: %v", err)
	}

	// 6. 删除机器人时自动归档其活跃 1:1 直聊（先解除飞书配置引用）
	cfg.Bots = nil
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		t.Fatal(err)
	}
	roActive, err := d.store.ActiveBotChat(roRole.ID)
	if err != nil {
		t.Fatalf("expected active bot chat for roRole before delete: %v", err)
	}
	delRaw, _ := json.Marshal(map[string]string{"id": roRole.ID})
	if _, err := d.roleDelete(ctx, delRaw); err != nil {
		t.Fatalf("roleDelete: %v", err)
	}
	if afterDel, _ := d.store.Discussion(roActive.Key); afterDel.Status != store.DiscussionArchived {
		t.Fatalf("expected active 1:1 bot chat archived when role is deleted, got %s", afterDel.Status)
	}
}
