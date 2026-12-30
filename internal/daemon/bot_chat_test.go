package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/lark"
	"posse/internal/store"
)

func TestRoleChatOpenListResetAndLarkSync(t *testing.T) {
	d, w, legacyGroupDisc := newDiscDaemon(t)
	ctx := context.Background()

	// 创建两个全局机器人：一个用于主 1:1 直聊 + 飞书单聊，一个用于只读值班同事群分身
	devRole, err := d.store.SaveBot(store.Bot{
		Name:               "Dev Partner",
		Description:        "Primary coding bot",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	oncallRole, err := d.store.SaveBot(store.Bot{
		Name:               "OnCall Reader",
		Description:        "Read-only incident triage",
		Agent:              "claude",
		Permission:         store.BotPermReadOnly,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.writeBotSoul(devRole.ID, "Keep replies crisp."); err != nil {
		t.Fatal(err)
	}
	if _, _, err := d.writeBotMemory(devRole.ID, "- always run go test"); err != nil {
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
			TargetBotID:   devRole.ID,
			WorkspaceID:   w.ID,
			TriggerPolicy: lark.TriggerSelf,
			Chats: []lark.ChatOverride{{
				ChatID:        "oc_oncall",
				Name:          "Payment OnCall Group",
				TargetBotID:   oncallRole.ID,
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
	res1Any, err := d.botChatOpen(ctx, openRaw)
	if err != nil {
		t.Fatalf("botChatOpen: %v", err)
	}
	res1 := res1Any.(map[string]any)
	disc1 := res1["discussion"].(store.Discussion)
	if disc1.BotID != devRole.ID || !res1["created"].(bool) {
		t.Fatalf("unexpected first open: disc=%+v created=%v", disc1, res1["created"])
	}
	res2Any, err := d.botChatOpen(ctx, openRaw)
	if err != nil {
		t.Fatalf("second botChatOpen: %v", err)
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
	if err != nil || grpDisc.BotID != "" {
		t.Fatalf("group chat should not be marked as 1:1 bot chat: %+v err=%v", grpDisc, err)
	}

	// 4. role.chat.list 汇总机器人 1:1 直聊与飞书同事群，且彻底不包含普通旧多人群聊 legacyGroupDisc
	listAny, err := d.botChatList(ctx, nil)
	if err != nil {
		t.Fatalf("botChatList: %v", err)
	}
	listMap := listAny.(map[string]any)
	items := listMap["items"].([]botChatItem)
	if len(items) != 2 {
		t.Fatalf("expected 2 bot items, got %d", len(items))
	}
	var gotDev, gotOncall botChatItem
	for _, it := range items {
		if it.Bot.ID == devRole.ID {
			gotDev = it
		}
		if it.Bot.ID == oncallRole.ID {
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
	resetAny, err := d.botChatReset(ctx, resetRaw)
	if err != nil {
		t.Fatalf("botChatReset: %v", err)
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
	if soul, _, _ := d.readBotSoul(devRole.ID); soul == "" {
		t.Fatalf("SOUL.md should be preserved after reset")
	}
	if mem, _, _ := d.readBotMemory(devRole.ID); mem == "" {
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

	devRole, err := d.store.SaveBot(store.Bot{
		Name:               "Owner Bot",
		Description:        "Private assistant",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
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
			TargetBotID:   devRole.ID,
			WorkspaceID:   w.ID,
			TriggerPolicy: lark.TriggerSelf,
			Chats: []lark.ChatOverride{{
				ChatID:        "oc_colleague_grp",
				Name:          "Colleague Group",
				TargetBotID:   devRole.ID,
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
	openAny, err := d.botChatOpen(ctx, openRaw)
	if err != nil {
		t.Fatalf("botChatOpen: %v", err)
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
	if colDisc.BotID != "" {
		t.Fatalf("non-owner p2p discussion must not set BotRoleID, got %q", colDisc.BotID)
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
	if _, err := d.store.SaveBot(devRole); err != nil {
		t.Fatal(err)
	}
	resetRaw, _ := json.Marshal(map[string]string{"id": devRole.ID, "discussion": ownerDisc.Key})
	resetAny, err := d.botChatReset(ctx, resetRaw)
	if err != nil {
		t.Fatalf("multi-binding botChatReset: %v", err)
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

	// 3. 飞书同事群：discussion.show 与 discussion.list 必须返回 Lark=true 及飞书群名 LarkChatName，且 /new 重置同事群时不得误创建/切入 1:1 私聊
	effGrp, _ := cfg.Bots[0].EffectiveForChat("oc_colleague_grp")
	grpB, err := host.EnsureDiscussion(effGrp, "oc_colleague_grp", "group", "![Image](img_v3_legacy)", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion group: %v", err)
	}
	showRaw, _ := json.Marshal(map[string]string{"discussion": grpB.DiscussionKey})
	showAny, err := d.discShow(ctx, showRaw)
	if err != nil {
		t.Fatalf("discShow: %v", err)
	}
	showView := showAny.(discView)
	if !showView.Discussion.Lark || showView.Discussion.LarkChatType != "group" || showView.Discussion.LarkChatName != "Colleague Group" {
		t.Fatalf("discShow must populate Lark/LarkChatType/LarkChatName, got %+v", showView.Discussion)
	}
	listAny, err := d.discList(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("discList: %v", err)
	}
	foundGrpName := ""
	for _, it := range listAny.(map[string]any)["items"].([]store.DiscussionSummary) {
		if it.Key == grpB.DiscussionKey {
			foundGrpName = it.LarkChatName
			break
		}
	}
	if foundGrpName != "Colleague Group" {
		t.Fatalf("discList must populate LarkChatName=%q, got %q", "Colleague Group", foundGrpName)
	}
	grpResetRaw, _ := json.Marshal(map[string]string{"discussion": grpB.DiscussionKey})
	grpResetAny, err := d.botChatReset(ctx, grpResetRaw)
	if err != nil {
		t.Fatalf("group botChatReset: %v", err)
	}
	grpResetMap := grpResetAny.(map[string]any)
	if _, hasNext := grpResetMap["discussion"]; hasNext {
		t.Fatalf("resetting a Feishu colleague group must not reopen a 1:1 DM, got %+v", grpResetMap)
	}

	// 4. 安全校验：非法 --workspace、任意普通讨论、以及只读沙箱 caller 均被拒绝
	badWSRaw, _ := json.Marshal(map[string]string{"id": devRole.ID, "workspaceId": "ws_nonexistent"})
	if _, err := d.botChatOpen(ctx, badWSRaw); err == nil {
		t.Fatalf("expected invalid workspaceId to be rejected")
	}
	badResetRaw, _ := json.Marshal(map[string]string{"discussion": legacyGroupDisc.Key})
	if _, err := d.botChatReset(ctx, badResetRaw); err == nil {
		t.Fatalf("expected role.chat.reset to reject arbitrary non-bot discussion")
	}
	// 构造一个只读角色 worker 终端，验证其 caller 被 role.chat.open 与 role.chat.reset 拒绝
	roRole, err := d.store.SaveBot(store.Bot{Name: "RO Guard", Agent: "claude", Permission: store.BotPermReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	roTermID := "t_ro_guard"
	if err := d.store.AddTask(store.Task{
		ID: "k_ro_guard", Worker: roTermID, WorkspaceID: w.ID,
		BotID: roRole.ID, Permission: store.BotPermReadOnly, Status: store.TaskRunning,
	}); err != nil {
		t.Fatal(err)
	}
	roOpenRaw, _ := json.Marshal(map[string]string{"id": devRole.ID, "caller": roTermID})
	if _, err := d.botChatOpen(ctx, roOpenRaw); err == nil {
		t.Fatalf("expected readonly caller to be rejected by role.chat.open")
	}
	roResetRaw, _ := json.Marshal(map[string]string{"id": devRole.ID, "caller": roTermID})
	if _, err := d.botChatReset(ctx, roResetRaw); err == nil {
		t.Fatalf("expected readonly caller to be rejected by role.chat.reset")
	}

	// 5. Mobile 网关端到端转发 bot.chat.list / bot.chat.open / bot.chat.reset
	mh := mobileHost{d: d}
	mListAny, err := mh.Discussions(ctx, "dev_phone", "bot.chat.list", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("mobile bot.chat.list: %v", err)
	}
	mList := mListAny.(map[string]any)
	if _, ok := mList["items"].([]any); !ok {
		t.Fatalf("expected items array from mobile bot.chat.list, got %#v", mList)
	}
	mOpenRaw, _ := json.Marshal(map[string]string{
		"id":          roRole.ID,
		"workspaceId": w.ProjectID + "::" + w.ID,
	})
	mOpenAny, err := mh.Discussions(ctx, "dev_phone", "bot.chat.open", mOpenRaw)
	if err != nil {
		t.Fatalf("mobile bot.chat.open: %v", err)
	}
	mDisc := mOpenAny.(map[string]any)["discussion"].(map[string]any)
	if mDisc["workspaceId"] != w.ProjectID+"::"+w.ID {
		t.Fatalf("expected mobile workspaceId proj::wid, got %v", mDisc["workspaceId"])
	}
	if _, ok := mDisc["projectPath"]; ok {
		t.Fatalf("mobile output must strip projectPath")
	}
	mResetRaw, _ := json.Marshal(map[string]string{"id": roRole.ID})
	if _, err := mh.Discussions(ctx, "dev_phone", "bot.chat.reset", mResetRaw); err != nil {
		t.Fatalf("mobile bot.chat.reset: %v", err)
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
	if _, err := d.botDelete(ctx, delRaw); err != nil {
		t.Fatalf("botDelete: %v", err)
	}
	if afterDel, _ := d.store.Discussion(roActive.Key); afterDel.Status != store.DiscussionArchived {
		t.Fatalf("expected active 1:1 bot chat archived when role is deleted, got %s", afterDel.Status)
	}
}

func TestBotDirectChatPostAutoRoutesWithoutMention(t *testing.T) {
	d, w, legacyGroupDisc := newDiscDaemon(t)
	ctx := context.Background()

	bot, err := d.store.SaveBot(store.Bot{
		Name:               "Architect",
		Description:        "Design architecture",
		Agent:              "claude",
		Permission:         store.BotPermReadOnly,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 1:1 机器人直聊不带 target 直接发消息 -> 自动路由到该机器人并生成 Execution
	openRaw, _ := json.Marshal(map[string]string{"bot": bot.ID, "workspaceId": w.ID})
	openRes, err := d.botChatOpen(ctx, openRaw)
	if err != nil {
		t.Fatalf("botChatOpen: %v", err)
	}
	resMap := openRes.(map[string]any)
	disc := resMap["discussion"].(store.Discussion)
	mem := resMap["member"].(store.Member)

	postRaw, _ := json.Marshal(map[string]any{
		"discussion": disc.Key,
		"body":       "hi without mention",
	})
	postAny, err := d.discPost(ctx, postRaw)
	if err != nil {
		t.Fatalf("discPost direct bot chat: %v", err)
	}
	postRes := postAny.(discPostResult)
	if postRes.Message.Target != mem.ID {
		t.Fatalf("expected auto-routed target %q, got %q", mem.ID, postRes.Message.Target)
	}
	if postRes.Execution == nil || postRes.Execution.Member != mem.ID {
		t.Fatalf("expected execution created for member %q, got %+v", mem.ID, postRes.Execution)
	}

	// 2. 单机器人飞书会话（BotID 为空但 Lark=true 且仅 1 个活跃成员）不带 target 发消息 -> 自动路由
	larkBot := lark.BotConfig{
		ID:          "lbot_auto",
		Name:        "飞书助手",
		Enabled:     true,
		WorkspaceID: w.ID,
		TargetBotID: bot.ID,
	}
	grpBinding, err := (larkHost{d: d}).EnsureDiscussion(larkBot, "oc_group_auto", "group", "飞书同事群", true)
	if err != nil {
		t.Fatalf("EnsureDiscussion group: %v", err)
	}
	larkPostRaw, _ := json.Marshal(map[string]any{
		"discussion": grpBinding.DiscussionKey,
		"body":       "ping from desktop in lark session",
	})
	larkPostAny, err := d.discPost(ctx, larkPostRaw)
	if err != nil {
		t.Fatalf("discPost lark chat: %v", err)
	}
	larkPostRes := larkPostAny.(discPostResult)
	if larkPostRes.Execution == nil || larkPostRes.Execution.Member != grpBinding.MemberID {
		t.Fatalf("expected lark single-bot execution for %q, got %+v", grpBinding.MemberID, larkPostRes.Execution)
	}

	// 3. 普通群聊（BotID 为空且非飞书）不带 target 发消息 -> 保持原样不自动派发
	groupPostRaw, _ := json.Marshal(map[string]any{
		"discussion": legacyGroupDisc.Key,
		"body":       "plain group chat note",
	})
	groupPostAny, err := d.discPost(ctx, groupPostRaw)
	if err != nil {
		t.Fatalf("discPost group chat: %v", err)
	}
	groupPostRes := groupPostAny.(discPostResult)
	if groupPostRes.Execution != nil || groupPostRes.Message.Target != "" {
		t.Fatalf("expected regular group chat without @ not to dispatch, got target=%q exec=%+v", groupPostRes.Message.Target, groupPostRes.Execution)
	}
}

func TestRoleChatParallelTreeAndWorkspaceIsolation(t *testing.T) {
	d, w1, _ := newDiscDaemon(t)
	ctx := context.Background()

	// 再注册第二个独立项目及其工作区，验证同一机器人可跨项目并行多会话并独立切换工作项目
	p2Dir := t.TempDir()
	p2 := store.Project{ID: "p_other", Name: "payments", Path: p2Dir}
	if err := d.store.AddProject(p2); err != nil {
		t.Fatal(err)
	}
	w2 := store.Workspace{ID: "w_other", ProjectID: p2.ID, Name: "main", Path: p2Dir}
	if err := d.store.AddWorkspace(w2); err != nil {
		t.Fatal(err)
	}

	bot, err := d.store.SaveBot(store.Bot{
		Name:               "全栈搭档",
		Description:        "Parallel multi-chat bot",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w1.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 同一机器人连续创建两条并行会话：第一条走默认工作区 w1，第二条显式指定另一个项目工作区 w2
	create1Raw, _ := json.Marshal(map[string]string{"id": bot.ID})
	c1Any, err := d.botChatCreate(ctx, create1Raw)
	if err != nil {
		t.Fatalf("botChatCreate #1: %v", err)
	}
	d1 := c1Any.(map[string]any)["discussion"].(store.Discussion)
	if d1.WorkspaceID != w1.ID || d1.WorkspacePinned {
		t.Fatalf("chat #1 expected default ws %s (pinned=false), got ws=%s pinned=%v", w1.ID, d1.WorkspaceID, d1.WorkspacePinned)
	}

	create2Raw, _ := json.Marshal(map[string]string{"id": bot.ID, "workspaceId": w2.ID})
	c2Any, err := d.botChatCreate(ctx, create2Raw)
	if err != nil {
		t.Fatalf("botChatCreate #2: %v", err)
	}
	d2 := c2Any.(map[string]any)["discussion"].(store.Discussion)
	if d2.Key == d1.Key {
		t.Fatalf("expected second parallel chat to have distinct key, got duplicate %s", d2.Key)
	}
	if d2.WorkspaceID != w2.ID || d2.ProjectID != p2.ID || !d2.WorkspacePinned {
		t.Fatalf("chat #2 expected pinned ws=%s proj=%s, got %+v", w2.ID, p2.ID, d2)
	}

	// 2. bot.chat.list 应返回两条并行会话（chats 长度 = 2）
	listAny, err := d.botChatList(ctx, nil)
	if err != nil {
		t.Fatalf("botChatList: %v", err)
	}
	items := listAny.(map[string]any)["items"].([]botChatItem)
	if len(items) != 1 || len(items[0].Chats) != 2 {
		t.Fatalf("expected 1 bot with 2 parallel chats, got %+v", items)
	}

	// 3. 第一条默认会话（主聊天）发消息不自动改名；第二条并行会话首条用户消息发出后自动命名，互不影响
	post1Raw, _ := json.Marshal(map[string]any{
		"discussion": d1.Key,
		"body":       "随便聊两句",
	})
	if _, err := d.discPost(ctx, post1Raw); err != nil {
		t.Fatalf("discPost chat #1: %v", err)
	}
	d1After, err := d.store.Discussion(d1.Key)
	if err != nil {
		t.Fatal(err)
	}
	if d1After.Title != bot.Name {
		t.Fatalf("primary default chat should keep default title %q, got %q", bot.Name, d1After.Title)
	}

	postRaw, _ := json.Marshal(map[string]any{
		"discussion": d2.Key,
		"body":       "排查支付回调幂等超时问题\n顺便看看重试队列",
	})
	if _, err := d.discPost(ctx, postRaw); err != nil {
		t.Fatalf("discPost chat #2: %v", err)
	}
	d2After, err := d.store.Discussion(d2.Key)
	if err != nil {
		t.Fatal(err)
	}
	if d2After.Title != "排查支付回调幂等超时问题" {
		t.Fatalf("expected auto title from first line, got %q", d2After.Title)
	}

	// 4. 在会话 #1 内跨项目切换工作区到 w2（bot.chat.workspace）
	swRaw, _ := json.Marshal(map[string]string{"discussion": d1.Key, "workspaceId": w2.ID})
	swAny, err := d.botChatWorkspace(ctx, swRaw)
	if err != nil {
		t.Fatalf("botChatWorkspace: %v", err)
	}
	swMap := swAny.(map[string]any)
	d1Switched := swMap["discussion"].(store.Discussion)
	m1Switched := swMap["member"].(store.Member)
	if d1Switched.WorkspaceID != w2.ID || d1Switched.ProjectID != p2.ID || !d1Switched.WorkspacePinned {
		t.Fatalf("expected switched discussion ws=%s proj=%s pinned=true, got %+v", w2.ID, p2.ID, d1Switched)
	}
	if m1Switched.WorkspaceID != w2.ID {
		t.Fatalf("expected member workspace updated to %s, got %s", w2.ID, m1Switched.WorkspaceID)
	}

	// 5. 变更机器人默认工作区与名称并触发 propagateBot：
	//    仍使用旧机器人名的默认主会话应同步改名，已固定工作项目的并行会话与自动生成的标题均不得被覆盖
	prevBotName := bot.Name
	bot.DefaultWorkspaceID = w1.ID
	bot.Name = "全栈搭档V2"
	savedBot, err := d.store.SaveBot(bot)
	if err != nil {
		t.Fatal(err)
	}
	d.propagateBot(ctx, savedBot, prevBotName)
	d1AfterProp, _ := d.store.Discussion(d1.Key)
	if d1AfterProp.Title != "全栈搭档V2" {
		t.Fatalf("propagateBot should sync default-titled chat to new bot name, got %q", d1AfterProp.Title)
	}
	d2AfterProp, _ := d.store.Discussion(d2.Key)
	if d2AfterProp.WorkspaceID != w2.ID || d2AfterProp.Title != "排查支付回调幂等超时问题" {
		t.Fatalf("propagateBot must preserve pinned workspace and chat title, got ws=%s title=%q", d2AfterProp.WorkspaceID, d2AfterProp.Title)
	}

	// 6. 重置带 WorkspacePinned 的并行会话：归档旧会话并在同一指定工作区重建干净会话，另一条并行会话不受影响
	resetRaw, _ := json.Marshal(map[string]string{"id": bot.ID, "discussion": d2.Key})
	resetAny, err := d.botChatReset(ctx, resetRaw)
	if err != nil {
		t.Fatalf("botChatReset pinned chat: %v", err)
	}
	d2Next := resetAny.(map[string]any)["discussion"].(store.Discussion)
	if d2Next.WorkspaceID != w2.ID || !d2Next.WorkspacePinned {
		t.Fatalf("expected reset of pinned chat to keep ws=%s pinned=true, got %+v", w2.ID, d2Next)
	}
	if d1Still, _ := d.store.Discussion(d1.Key); d1Still.Status != store.DiscussionActive {
		t.Fatalf("expected sibling parallel chat %s to remain active, got %s", d1.Key, d1Still.Status)
	}

	// 7. 删除机器人时应一次性归档其名下全部活跃并行会话
	delRaw, _ := json.Marshal(map[string]string{"id": bot.ID})
	if _, err := d.botDelete(ctx, delRaw); err != nil {
		t.Fatalf("botDelete: %v", err)
	}
	if left, _ := d.store.ActiveBotChats(bot.ID); len(left) != 0 {
		t.Fatalf("expected all parallel bot chats archived on delete, got %d left", len(left))
	}
}

// TestBotPrimaryChatImmutableAndAlwaysFirst 验证机器人主聊天：
// 1) discussion.update 拒绝重命名主聊天，但允许重命名并行会话；
// 2) bot.chat.list 始终将主聊天排在 Chats 第一位；
// 3) 存在并行会话时重置主聊天，新建的主聊天仍保持最早创建时间、稳居第一位且不可重命名。
func TestBotPrimaryChatImmutableAndAlwaysFirst(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	ctx := context.Background()

	bot, err := d.store.SaveBot(store.Bot{
		Name:               "猎荒者",
		Agent:              "claude",
		DefaultWorkspaceID: w.ID,
		Permission:         store.BotPermAsk,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 创建主聊天与一条并行会话
	d1, _, _, err := d.openOrCreateBotChat(ctx, bot, "")
	if err != nil {
		t.Fatalf("open primary chat: %v", err)
	}
	createRaw, _ := json.Marshal(map[string]string{"id": bot.ID, "title": "并行任务"})
	createAny, err := d.botChatCreate(ctx, createRaw)
	if err != nil {
		t.Fatalf("create parallel chat: %v", err)
	}
	d2 := createAny.(map[string]any)["discussion"].(store.Discussion)

	// 1. 禁止重命名主聊天
	updPrimary, _ := json.Marshal(map[string]string{"discussion": d1.Key, "title": "试图改名"})
	if _, err := d.discUpdate(ctx, updPrimary); err == nil || !strings.Contains(err.Error(), "primary bot chat cannot be renamed") {
		t.Fatalf("expected primary bot chat rename rejection, got err=%v", err)
	}

	// 2. 允许重命名并行会话（会刷新并行会话 Changed，验证列表仍把主聊天排在第一位）
	updParallel, _ := json.Marshal(map[string]string{"discussion": d2.Key, "title": "并行任务V2"})
	if _, err := d.discUpdate(ctx, updParallel); err != nil {
		t.Fatalf("rename parallel chat failed: %v", err)
	}
	listAny, err := d.botChatList(ctx, nil)
	if err != nil {
		t.Fatalf("botChatList: %v", err)
	}
	items := listAny.(map[string]any)["items"].([]botChatItem)
	if len(items) != 1 || len(items[0].Chats) != 2 {
		t.Fatalf("unexpected bot chat list: %+v", items)
	}
	if items[0].Chats[0].Key != d1.Key {
		t.Fatalf("expected primary chat %s at index 0, got %s", d1.Key, items[0].Chats[0].Key)
	}

	// 3. 重置主聊天后，重建的新主聊天依然是 EarliestBotChatKey 且排在 Chats[0]
	resetRaw, _ := json.Marshal(map[string]string{"id": bot.ID, "discussion": d1.Key})
	resetAny, err := d.botChatReset(ctx, resetRaw)
	if err != nil {
		t.Fatalf("reset primary chat: %v", err)
	}
	d1Next := resetAny.(map[string]any)["discussion"].(store.Discussion)
	earliest, err := d.store.EarliestBotChatKey(bot.ID)
	if err != nil || earliest != d1Next.Key {
		t.Fatalf("after resetting primary chat, EarliestBotChatKey = %q (err=%v), want %q", earliest, err, d1Next.Key)
	}
	listAny2, err := d.botChatList(ctx, nil)
	if err != nil {
		t.Fatalf("botChatList after reset: %v", err)
	}
	items2 := listAny2.(map[string]any)["items"].([]botChatItem)
	if len(items2) != 1 || len(items2[0].Chats) != 2 || items2[0].Chats[0].Key != d1Next.Key {
		t.Fatalf("after resetting primary chat, expected %s at index 0, got %+v", d1Next.Key, items2[0].Chats)
	}
	updNext, _ := json.Marshal(map[string]string{"discussion": d1Next.Key, "title": "再次改名"})
	if _, err := d.discUpdate(ctx, updNext); err == nil || !strings.Contains(err.Error(), "primary bot chat cannot be renamed") {
		t.Fatalf("expected recreated primary chat rename rejection, got err=%v", err)
	}

	// 4. 恢复刚才重置归档的旧主聊天后，新主聊天仍严格早于旧主聊天，双端与 EarliestBotChatKey 稳定一致不分裂
	restoreRaw, _ := json.Marshal(map[string]any{"discussion": d1.Key, "archived": false})
	if _, err := d.discArchive(ctx, restoreRaw); err != nil {
		t.Fatalf("restore archived old primary chat: %v", err)
	}
	earliestAfterRestore, err := d.store.EarliestBotChatKey(bot.ID)
	if err != nil || earliestAfterRestore != d1Next.Key {
		t.Fatalf("after restoring old primary chat, EarliestBotChatKey = %q (err=%v), want %q", earliestAfterRestore, err, d1Next.Key)
	}
	listAny3, err := d.botChatList(ctx, nil)
	if err != nil {
		t.Fatalf("botChatList after restore: %v", err)
	}
	items3 := listAny3.(map[string]any)["items"].([]botChatItem)
	if len(items3) != 1 || len(items3[0].Chats) != 3 || items3[0].Chats[0].Key != d1Next.Key {
		t.Fatalf("after restoring old primary chat, expected %s first, got %+v", d1Next.Key, items3[0].Chats)
	}
}

// TestRoleChatListIncludesBotTasksAndUserModeOwnership 验证：
// 1) bot.chat.list 聚合运行中、未置顶、带 BotID 的任务终端并附带 scheduleId，按创建时间倒序排，排除已置顶终端；
// 2) 个人分身（UserMode）飞书群仅在显式配置群级 TargetBotID 时归属到机器人，不误继承应用默认 TargetBotID。
func TestRoleChatListIncludesBotTasksAndUserModeOwnership(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	ctx := context.Background()

	bot, err := d.store.SaveBot(store.Bot{
		Name:               "荷光者",
		Agent:              "claude",
		DefaultWorkspaceID: w.ID,
		Permission:         store.BotPermAsk,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 启动 3 个运行中终端：普通任务（较早）、定时任务（较晚）、已置顶任务（应排除）
	sNormal, err := d.startTerminal(w, []string{"/bin/cat"}, "", 80, 24)
	if err != nil {
		t.Fatalf("start sNormal: %v", err)
	}
	t.Cleanup(func() { d.closeSession(sNormal, 100*time.Millisecond) })
	sSched, err := d.startTerminal(w, []string{"/bin/cat"}, "", 80, 24)
	if err != nil {
		t.Fatalf("start sSched: %v", err)
	}
	t.Cleanup(func() { d.closeSession(sSched, 100*time.Millisecond) })
	sPinned, err := d.startTerminal(w, []string{"/bin/cat"}, "", 80, 24)
	if err != nil {
		t.Fatalf("start sPinned: %v", err)
	}
	t.Cleanup(func() { d.closeSession(sPinned, 100*time.Millisecond) })

	now := time.Now()
	d.mu.Lock()
	sNormal.BotID = bot.ID
	sNormal.CreatedAt = now.Add(-2 * time.Minute)
	sSched.BotID = bot.ID
	sSched.CreatedAt = now.Add(-1 * time.Minute)
	sPinned.BotID = bot.ID
	sPinned.CreatedAt = now
	d.mu.Unlock()
	sPinned.mu.Lock()
	sPinned.pinned = true
	sPinned.mu.Unlock()

	if err := d.store.AddTask(store.Task{
		ID:          "k_normal",
		Title:       "核查移动端列表",
		WorkspaceID: w.ID,
		Worker:      sNormal.ID,
		BotID:       bot.ID,
		Status:      store.TaskRunning,
		CreatedAt:   now.Add(-2 * time.Minute),
	}); err != nil {
		t.Fatalf("add normal task: %v", err)
	}
	if err := d.store.AddTask(store.Task{
		ID:          "k_sched",
		Title:       "[Schedule] 晚间巡检",
		WorkspaceID: w.ID,
		Worker:      sSched.ID,
		BotID:       bot.ID,
		Status:      store.TaskRunning,
		CreatedAt:   now.Add(-1 * time.Minute),
	}); err != nil {
		t.Fatalf("add sched task: %v", err)
	}
	if err := d.store.AddTask(store.Task{
		ID:          "k_pinned",
		Title:       "已固定任务",
		WorkspaceID: w.ID,
		Worker:      sPinned.ID,
		BotID:       bot.ID,
		Status:      store.TaskRunning,
		CreatedAt:   now,
	}); err != nil {
		t.Fatalf("add pinned task: %v", err)
	}
	if err := d.store.AddSchedule(store.Schedule{
		ID:          "sc_night",
		Name:        "晚间巡检",
		Expr:        "0 21 * * *",
		Timezone:    "Asia/Shanghai",
		ProjectID:   w.ProjectID,
		WorkspaceID: w.ID,
		Prompt:      "check",
		Enabled:     true,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("add schedule: %v", err)
	}
	if _, err := d.store.AddScheduleRun(store.ScheduleRun{
		ID:          "sr_1",
		ScheduleID:  "sc_night",
		TriggerKind: store.ScheduleTriggerCron,
		ScheduledAt: now,
		Status:      store.ScheduleRunRunning,
		TaskID:      "k_sched",
		WorkspaceID: w.ID,
		CreatedAt:   now,
	}); err != nil {
		t.Fatalf("add schedule run: %v", err)
	}

	// 创建真实的飞书活跃会话，验证：
	// 1) 非 UserMode 应用仅设应用默认 TargetBotID 时，未在 Chats 显式列出的动态群与非主人 p2p 单聊都归属到目标机器人；
	// 2) TargetBotID 指向已删除机器人时，回退到 MemberList 中首个存活机器人；
	// 3) 重复 Chats 指向同一讨论时不重复绑定同一个 discussion key。
	addLarkDisc := func(id, title, botAppID, chatID, chatType, memberBotID string) string {
		t.Helper()
		discKey, err := d.store.CreateDiscussion(store.Discussion{
			Key:         "self/" + id,
			Title:       title,
			ProjectID:   w.ProjectID,
			WorkspaceID: w.ID,
			Status:      store.DiscussionActive,
		}, "self")
		if err != nil {
			t.Fatalf("create lark disc %s: %v", id, err)
		}
		memberID := ""
		if memberBotID != "" {
			mid, _, err := d.store.AddMemberOnce(store.Member{
				Discussion:  discKey,
				Name:        bot.Name,
				Agent:       "claude",
				WorkspaceID: w.ID,
				BotID:       memberBotID,
			}, "")
			if err != nil {
				t.Fatalf("add member %s: %v", id, err)
			}
			memberID = mid
		}
		if err := d.store.SaveLarkBinding(store.LarkBinding{
			ID:            "lb_" + id,
			BotID:         botAppID,
			ChatID:        chatID,
			ChatType:      chatType,
			DiscussionKey: discKey,
			MemberID:      memberID,
			WorkspaceID:   w.ID,
			Agent:         "claude",
			Active:        true,
		}); err != nil {
			t.Fatalf("save lark binding %s: %v", id, err)
		}
		return discKey
	}
	dDynGroupKey := addLarkDisc("d_dyn_grp", "默认绑定动态群", "app_default", "oc_dyn_1", "group", "")
	dColleagueP2PKey := addLarkDisc("d_peer_p2p", "同事私聊", "app_default", "oc_peer_1", "p2p", "")
	dFallbackKey := addLarkDisc("d_fallback", "旧应用回退群", "app_deleted_target", "oc_fb_1", "group", bot.ID)
	dDupSharedKey := addLarkDisc("d_dup_shared", "重复绑定群", "app_default", "oc_dup_1", "group", "")

	// 配置一个 UserMode 个人分身 + 一个普通飞书机器人应用 + 一个 TargetBotID 已删的飞书应用
	cfg := lark.Config{
		Bots: []lark.BotConfig{
			{
				ID:           "u_persona",
				Name:         "个人分身",
				IdentityMode: lark.IdentityUser,
				TargetBotID:  bot.ID,
				Chats: []lark.ChatOverride{
					{ChatID: "oc_unmapped", Name: "普通同事群"},
					{ChatID: "oc_mapped", Name: "指定机器人群", TargetBotID: bot.ID},
				},
			},
			{
				ID:          "app_default",
				Name:        "默认机器人应用",
				TargetBotID: bot.ID,
				Chats: []lark.ChatOverride{
					{ChatID: "oc_dup_1", Name: "重复群A", DiscussionKey: dDupSharedKey},
					{ChatID: "oc_dup_2", Name: "重复群B", DiscussionKey: dDupSharedKey},
				},
			},
			{
				ID:          "app_deleted_target",
				Name:        "已删机器人应用",
				TargetBotID: "bot_deleted_gone",
			},
		},
	}
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		t.Fatalf("save lark config: %v", err)
	}

	listAny, err := d.botChatList(ctx, nil)
	if err != nil {
		t.Fatalf("botChatList: %v", err)
	}
	resMap := listAny.(map[string]any)
	items := resMap["items"].([]botChatItem)
	unassigned := resMap["unassignedLark"].([]store.DiscussionSummary)
	if len(items) != 1 {
		t.Fatalf("expected 1 bot item, got %d", len(items))
	}
	it := items[0]
	if len(it.Tasks) != 2 {
		t.Fatalf("expected 2 aggregated bot tasks (excluding pinned), got %+v", it.Tasks)
	}
	if it.Tasks[0].TerminalID != sSched.ID || it.Tasks[0].ScheduleID != "sc_night" || it.Tasks[0].TaskTitle != "[Schedule] 晚间巡检" || it.Tasks[0].WorktreeID != w.ProjectID+"::"+w.ID {
		t.Fatalf("expected newest schedule task first with scheduleId/taskTitle/worktreeId, got %+v", it.Tasks[0])
	}
	if it.Tasks[1].TerminalID != sNormal.ID || it.Tasks[1].ScheduleID != "" || it.Tasks[1].TaskTitle != "核查移动端列表" {
		t.Fatalf("expected older normal task second without scheduleId, got %+v", it.Tasks[1])
	}
	// 校验飞书群归属与去重：oc_unmapped 不得出现；oc_mapped、dDynGroupKey、dColleagueP2PKey、dFallbackKey 均应归入 bot；dDupSharedKey 仅绑定一次
	seenChatID := map[string]bool{}
	dupDiscCount := 0
	seenDiscKey := map[string]int{}
	for _, g := range it.LarkGroups {
		seenChatID[g.ChatID] = true
		if g.Discussion != nil {
			seenDiscKey[g.Discussion.Key]++
			if g.Discussion.Key == dDupSharedKey {
				dupDiscCount++
			}
		}
	}
	if seenChatID["oc_unmapped"] || !seenChatID["oc_mapped"] {
		t.Fatalf("unexpected UserMode chat mapping: %+v", it.LarkGroups)
	}
	for _, wantKey := range []string{dDynGroupKey, dColleagueP2PKey, dFallbackKey} {
		if seenDiscKey[wantKey] != 1 {
			t.Fatalf("expected lark discussion %s bound once to bot, got count=%d groups=%+v", wantKey, seenDiscKey[wantKey], it.LarkGroups)
		}
	}
	if dupDiscCount != 1 {
		t.Fatalf("expected shared discussion %s bound only once, got %d", dDupSharedKey, dupDiscCount)
	}
	if len(unassigned) != 0 {
		t.Fatalf("expected 0 unassigned lark sessions, got %+v", unassigned)
	}
}

func TestBotChatListPendingPermsAndSeq(t *testing.T) {
	d, _, disc := newDiscDaemon(t)
	d.perms.SetDiscussionWatcher(d.isDiscussionWorkerTerminal, d.taskNotify)
	d.perms.timeout = 10 * time.Second

	bot, err := d.store.SaveBot(store.Bot{Name: "审批测试机器人", Agent: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, _ := json.Marshal(map[string]string{"id": bot.ID})
	openRes, err := d.botChatOpen(context.Background(), openRaw)
	if err != nil {
		t.Fatal(err)
	}
	dm := openRes.(map[string]any)["discussion"].(store.Discussion)
	_ = disc
	mems, err := d.store.Members(dm.Key)
	if err != nil || len(mems) == 0 {
		t.Fatalf("expected bot direct chat member, err=%v mems=%+v", err, mems)
	}
	r1 := postTo(t, d, dm, "run check", mems[0].ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)

	before := call(t, d.botChatList, map[string]any{}).(map[string]any)
	seqBefore := before["seq"].(int64)

	holdRes := make(chan string, 1)
	go func() {
		holdRes <- d.perms.Hold(context.Background(), x1.Worker, "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"git status"}}`), nil, nil)
	}()

	var permID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if reqs := d.perms.PendingFor(map[string]bool{x1.Worker: true}); len(reqs) == 1 {
			permID = reqs[0].ID
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if permID == "" {
		t.Fatal("permission did not enter pending queue")
	}

	during := call(t, d.botChatList, map[string]any{}).(map[string]any)
	seqDuring := during["seq"].(int64)
	if seqDuring <= seqBefore {
		t.Fatalf("bot.chat.list seq did not advance on pending perm: before=%d during=%d", seqBefore, seqDuring)
	}
	items := during["items"].([]botChatItem)
	found := false
	for _, it := range items {
		if it.Bot.ID == bot.ID && len(it.Chats) > 0 && it.Chats[0].Key == dm.Key {
			found = true
			if it.Chats[0].PendingPerms != 1 {
				t.Fatalf("bot.chat.list PendingPerms = %d, want 1", it.Chats[0].PendingPerms)
			}
		}
	}
	if !found {
		t.Fatalf("bot direct chat %s not found in bot.chat.list: %+v", dm.Key, items)
	}

	if !d.perms.Decide(permID, "allow", "desktop") {
		t.Fatal("failed to decide pending perm")
	}
	<-holdRes
	after := call(t, d.botChatList, map[string]any{}).(map[string]any)
	if after["seq"].(int64) <= seqDuring {
		t.Fatalf("bot.chat.list seq did not advance after decide: during=%d after=%d", seqDuring, after["seq"])
	}
	for _, it := range after["items"].([]botChatItem) {
		if it.Bot.ID == bot.ID && len(it.Chats) > 0 && it.Chats[0].Key == dm.Key && it.Chats[0].PendingPerms != 0 {
			t.Fatalf("bot.chat.list PendingPerms after decide = %d, want 0", it.Chats[0].PendingPerms)
		}
	}
}

func TestBotChatGrokPreToolUsePermissionHoldAndLiveWaiting(t *testing.T) {
	d, _, _ := newDiscDaemon(t)
	d.perms.SetDiscussionWatcher(d.isDiscussionWorkerTerminal, d.taskNotify)
	d.perms.SetHoldStateWatcher(d.onPermHoldState)
	d.perms.timeout = 10 * time.Second

	bot, err := d.store.SaveBot(store.Bot{Name: "Grok主聊测试", Agent: "grok", Permission: store.BotPermAsk})
	if err != nil {
		t.Fatal(err)
	}
	openRaw, _ := json.Marshal(map[string]string{"id": bot.ID})
	openRes, err := d.botChatOpen(context.Background(), openRaw)
	if err != nil {
		t.Fatal(err)
	}
	dm := openRes.(map[string]any)["discussion"].(store.Discussion)
	mems, err := d.store.Members(dm.Key)
	if err != nil || len(mems) == 0 {
		t.Fatalf("expected grok bot member, err=%v mems=%+v", err, mems)
	}
	r1 := postTo(t, d, dm, "跑一下构建", mems[0].ID, "")
	x1 := waitExec(t, d, r1.Execution.ID, store.ExecRunning)

	// 1. Grok PreToolUse 经 hookPermission 进入 permissionHub 审批队列
	holdCh := make(chan string, 1)
	go func() {
		raw, _ := json.Marshal(map[string]any{
			"terminalId": x1.Worker,
			"agent":      "grok",
			"event":      "PreToolUse",
			"payload": map[string]any{
				"sessionId": "sid-grok-1",
				"toolName":  "run_terminal_command",
				"toolInput": map[string]any{"command": "go test ./..."},
			},
		})
		res, err := d.hookPermission(context.Background(), raw)
		if err != nil {
			holdCh <- "ERR:" + err.Error()
			return
		}
		holdCh <- res.(map[string]any)["behavior"].(string)
	}()

	var permID string
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if reqs := d.perms.PendingFor(map[string]bool{x1.Worker: true}); len(reqs) == 1 {
			permID = reqs[0].ID
			if reqs[0].Tool != "run_terminal_command" || reqs[0].Summary != "go test ./..." {
				t.Fatalf("unexpected grok perm request: %+v", reqs[0])
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if permID == "" {
		t.Fatal("grok PreToolUse did not enter permissionHub")
	}

	viewDuringPerm := call(t, d.discShow, map[string]any{"discussion": dm.Key}).(discView)
	if len(viewDuringPerm.Permissions) != 1 || viewDuringPerm.Permissions[0].Tool != "run_terminal_command" {
		t.Fatalf("discussion.show missing grok permission: %+v", viewDuringPerm.Permissions)
	}
	if !d.perms.Decide(permID, "allow", "desktop") {
		t.Fatal("failed to allow grok permission")
	}
	if got := <-holdCh; got != "allow" {
		t.Fatalf("hookPermission(grok PreToolUse) = %q, want allow", got)
	}

	// 2. 非 permissionHub 的终端等待态（如 AskQuestion / Notification）：
	// discussion.list & bot.chat.list 推进 seq 并返回 LiveWaiting=1，discussion.show 的 Progress 返回 Waiting + 问题文案，
	// 且 sweepStuckRunningExecution 豁免等待态不误杀。
	listBefore := call(t, d.discList, map[string]any{}).(map[string]any)
	seqBefore := listBefore["seq"].(int64)

	s := d.liveSession(x1.Worker)
	if s == nil {
		t.Fatalf("worker session %s missing", x1.Worker)
	}
	d.setAgent(s, host.AgentState{
		Status:   agent.StatusWaiting,
		Event:    "PreToolUse",
		ToolName: "AskQuestion",
		Message:  "AskQuestion",
		Prompt:   `{"questions":[{"question":"是否发布到预发环境？"}]}`,
		At:       time.Now(),
	})

	listWait := call(t, d.discList, map[string]any{"since": seqBefore}).(map[string]any)
	seqWait := listWait["seq"].(int64)
	if seqWait <= seqBefore {
		t.Fatalf("discussion.list seq did not advance on LiveWaiting: before=%d wait=%d", seqBefore, seqWait)
	}
	discItems := listWait["items"].([]store.DiscussionSummary)
	var sawDiscWait bool
	for _, it := range discItems {
		if it.Key == dm.Key {
			sawDiscWait = true
			if it.LiveWaiting != 1 || it.PendingPerms != 0 {
				t.Fatalf("discussion.list LiveWaiting=%d PendingPerms=%d, want 1/0", it.LiveWaiting, it.PendingPerms)
			}
		}
	}
	if !sawDiscWait {
		t.Fatalf("discussion %s missing in discussion.list", dm.Key)
	}

	botListWait := call(t, d.botChatList, map[string]any{}).(map[string]any)
	var sawBotWait bool
	for _, it := range botListWait["items"].([]botChatItem) {
		if it.Bot.ID == bot.ID && len(it.Chats) > 0 && it.Chats[0].Key == dm.Key {
			sawBotWait = true
			if it.Chats[0].LiveWaiting != 1 {
				t.Fatalf("bot.chat.list LiveWaiting = %d, want 1", it.Chats[0].LiveWaiting)
			}
		}
	}
	if !sawBotWait {
		t.Fatalf("bot chat %s missing in bot.chat.list", dm.Key)
	}

	viewWait := call(t, d.discShow, map[string]any{"discussion": dm.Key}).(discView)
	if viewWait.Live[x1.Worker] != agent.StatusWaiting {
		t.Fatalf("discussion.show Live[%s] = %q, want waiting", x1.Worker, viewWait.Live[x1.Worker])
	}
	prog, ok := viewWait.Progress[x1.ID]
	if !ok || !prog.Waiting || prog.WaitingMessage != "是否发布到预发环境？" {
		t.Fatalf("discussion.show Progress[%s] = %+v (ok=%v), want Waiting=true + question text", x1.ID, prog, ok)
	}

	// 超时巡检必须豁免处于 StatusWaiting 的执行
	oldTimeout := discStuckExecTimeout
	discStuckExecTimeout = time.Nanosecond
	defer func() { discStuckExecTimeout = oldTimeout }()
	if d.sweepStuckRunningExecution(x1, s) {
		t.Fatal("sweepStuckRunningExecution must not interrupt a worker in StatusWaiting")
	}

	// 退出等待态后 seq 再次递增且 LiveWaiting 归零，且旧 Prompt 被清理
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, Event: "PostToolUse", At: time.Now()})
	listAfter := call(t, d.discList, map[string]any{"since": seqWait}).(map[string]any)
	if listAfter["seq"].(int64) <= seqWait {
		t.Fatalf("discussion.list seq did not advance after leaving waiting: wait=%d after=%d", seqWait, listAfter["seq"].(int64))
	}
	for _, it := range listAfter["items"].([]store.DiscussionSummary) {
		if it.Key == dm.Key && it.LiveWaiting != 0 {
			t.Fatalf("discussion.list LiveWaiting after working = %d, want 0", it.LiveWaiting)
		}
	}

	// 3. P1-1 回归守卫：Claude PermissionRequest 命中 sessionRule 自动放行后，
	// hookPermission 必须把临时 StatusWaiting 恢复为 StatusWorking，不残留 LiveWaiting=1。
	d.perms.mu.Lock()
	if d.perms.sessionRules == nil {
		d.perms.sessionRules = map[sessionRuleScope]map[string]bool{}
	}
	d.perms.sessionRules[sessionRuleScope{terminalID: x1.Worker, trust: store.TrustOwner}] = map[string]bool{"cmd:go test": true}
	d.perms.mu.Unlock()
	rawFast, _ := json.Marshal(map[string]any{
		"terminalId": x1.Worker,
		"agent":      "claude",
		"event":      "PermissionRequest",
		"payload":    map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "go test ./..."}},
	})
	fastRes, err := d.hookPermission(context.Background(), rawFast)
	if err != nil || fastRes.(map[string]any)["behavior"] != "allow" {
		t.Fatalf("expected session-allowed fast path allow, got res=%+v err=%v", fastRes, err)
	}
	if cur := s.Agent(); cur.Status == agent.StatusWaiting || cur.Prompt != "" {
		t.Fatalf("fast-path allowed PermissionRequest must not leave StatusWaiting or stale Prompt: %+v", cur)
	}
	listFast := call(t, d.discList, map[string]any{}).(map[string]any)
	for _, it := range listFast["items"].([]store.DiscussionSummary) {
		if it.Key == dm.Key && it.LiveWaiting != 0 {
			t.Fatalf("fast-path allowed PermissionRequest leaked LiveWaiting=%d", it.LiveWaiting)
		}
	}

	// 4. P0-4 回归守卫：apply_patch 不得生成 tool:edit 会话规则且 RoundDangerous=true；Monitor 按高危 Shell 规则解析
	roots := agent.DefaultScratchRoots()
	if keys, _ := derivePermRuleWithRoots("apply_patch", map[string]any{"patch": "*** Begin Patch\n*** Delete File: a.go\n*** End Patch"}, "/repo", roots); len(keys) != 0 {
		t.Fatalf("apply_patch must not derive session rule keys, got %v", keys)
	}
	if !isDangerousForRoundAllow("apply_patch", "", map[string]any{"patch": "*** Begin Patch\n*** Update File: a.go\n*** End Patch"}, "/repo", roots) {
		t.Fatal("apply_patch must be RoundDangerous")
	}
	if !isDangerousForRoundAllow("Monitor", "rm -rf build", map[string]any{"command": "rm -rf build"}, "/repo", roots) {
		t.Fatal("Monitor running rm must be RoundDangerous")
	}

	// 5. Grok 2.0.31 原生 ask_user_question 使用 questions[].prompt 字段，waitingPromptSummary 应提取实际问题正文而非 Notification 泛文案
	grokPrompt := `{"questions":[{"id":"output_format","prompt":"Which output format do you prefer? (JSON / YAML)","options":[{"id":"json","label":"JSON"},{"id":"yaml","label":"YAML"}]}],"title":"Output format"}`
	if got := waitingPromptSummary(host.AgentState{
		Status:   agent.StatusWaiting,
		Event:    "Notification",
		ToolName: "ask_user_question",
		Message:  "User question requested",
		Prompt:   grokPrompt,
	}); got != "Which output format do you prefer? (JSON / YAML)" {
		t.Fatalf("waitingPromptSummary(grok ask_user_question) = %q", got)
	}
}
