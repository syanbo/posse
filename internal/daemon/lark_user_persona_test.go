package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/store"
)

type daemonTestUserClient struct {
	ownerID     string
	recentMsgs  map[string][]lark.FetchedMessage
	polledMsgs  map[string][]lark.FetchedMessage
	sentReplies []string
}

func (c *daemonTestUserClient) Profiles(context.Context) ([]lark.ProfileInfo, error) { return nil, nil }
func (c *daemonTestUserClient) OwnerOpenID(context.Context, string) (string, error) {
	return c.ownerID, nil
}
func (c *daemonTestUserClient) Consume(ctx context.Context, _, _ string, _ func(), _ func([]byte)) error {
	<-ctx.Done()
	return ctx.Err()
}
func (c *daemonTestUserClient) SendCard(context.Context, string, string, string) (string, error) {
	return "om_card", nil
}
func (c *daemonTestUserClient) ReplyCard(context.Context, string, string, bool, string) (string, error) {
	return "om_rcard", nil
}
func (c *daemonTestUserClient) ReplyText(context.Context, string, string, bool, string) (string, error) {
	return "om_rtext", nil
}
func (c *daemonTestUserClient) PatchCard(context.Context, string, string, string) error { return nil }
func (c *daemonTestUserClient) SendFile(context.Context, string, string, string) error  { return nil }
func (c *daemonTestUserClient) DownloadResource(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}
func (c *daemonTestUserClient) ListUserChats(context.Context, string) (lark.ChatListResult, error) {
	return lark.ChatListResult{Chats: []lark.ChatInfo{{ChatID: "oc_real_grp", Name: "Real Group"}}}, nil
}
func (c *daemonTestUserClient) ListChatMessagesAsUser(_ context.Context, _, chatID string, _ time.Time, _ int) ([]lark.FetchedMessage, bool, error) {
	return c.polledMsgs[chatID], false, nil
}
func (c *daemonTestUserClient) ListRecentMessagesAsUser(_ context.Context, _, chatID string, _ int) ([]lark.FetchedMessage, error) {
	return c.recentMsgs[chatID], nil
}
func (c *daemonTestUserClient) ListChatMembersAsUser(context.Context, string, string) ([]lark.ChatSender, error) {
	return nil, nil
}
func (c *daemonTestUserClient) GetMessageAsUser(context.Context, string, string, string) (lark.FetchedMessage, error) {
	return lark.FetchedMessage{}, os.ErrNotExist
}
func (c *daemonTestUserClient) DownloadResourceAsUser(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}
func (c *daemonTestUserClient) ReplyTextAsUser(_ context.Context, _, messageID string, _ bool, text string) (string, error) {
	c.sentReplies = append(c.sentReplies, messageID+"=>"+text)
	return "om_sent_real", nil
}
func (c *daemonTestUserClient) SendTextAsUser(_ context.Context, _, chatID, text string) (string, error) {
	c.sentReplies = append(c.sentReplies, chatID+"=>"+text)
	return "om_sent_real", nil
}
func (c *daemonTestUserClient) AddReactionAsUser(context.Context, string, string, string) error {
	return nil
}

// TestLarkV3ConfigNotRemigratedOnV4Upgrade 验证 P1-1：存量 v3 配置升级到 v4 时不重跑 v1/v2 迁移、不篡改空 TargetBotID。
func TestLarkV3ConfigNotRemigratedOnV4Upgrade(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	role, err := d.store.SaveBot(store.Bot{
		Name:               "Group Role",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	v3 := lark.Config{
		SchemaVersion: 3,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{{
			ID:      "bot_v3",
			Name:    "V3 App",
			Profile: "p_v3",
			Enabled: true,
			// 应用层故意不绑默认单聊角色，只绑群分身角色
			Chats: []lark.ChatOverride{{
				ChatID:      "oc_v3",
				TargetBotID: role.ID,
			}},
		}},
	}
	if err := lark.SaveConfig(d.cfg.Home, v3); err != nil {
		t.Fatal(err)
	}
	beforeRoles, _ := d.store.Bots()

	got, err := migrateLarkConfig(d.cfg.Home, d.store)
	if err != nil {
		t.Fatal(err)
	}
	if got.Bots[0].TargetBotID != "" {
		t.Fatalf("v3 empty TargetBotID must not be overwritten during v4 startup, got %q", got.Bots[0].TargetBotID)
	}
	afterRoles, _ := d.store.Bots()
	if len(afterRoles) != len(beforeRoles) {
		t.Fatalf("expected no extra roles created on v3 startup: before=%d after=%d", len(beforeRoles), len(afterRoles))
	}
	if _, err := os.Stat(filepath.Join(d.cfg.Home, "lark-bots.v1.bak.json")); !os.IsNotExist(err) {
		t.Fatalf("v3 config must not produce lark-bots.v1.bak.json")
	}
}

// TestDaemonUserPersonaEndToEndSyncTargetAndScheduleIsolation 验证真实 Daemon + SQLite + larkHost 闭环（覆盖 P0-2、P1-7）。
func TestDaemonUserPersonaEndToEndSyncTargetAndScheduleIsolation(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	role, err := d.store.SaveBot(store.Bot{
		Name:               "Support",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	uc := &daemonTestUserClient{
		ownerID: "ou_owner",
		recentMsgs: map[string][]lark.FetchedMessage{
			"oc_real_grp": {{MessageID: "om_0", MessagePosition: json.Number("5")}},
		},
		polledMsgs: map[string][]lark.FetchedMessage{},
	}
	d.lark.client = uc

	bot := lark.NormalizeBot(lark.BotConfig{
		ID:           "lbot_u1",
		Name:         "Personal",
		Profile:      "default",
		Enabled:      true,
		IdentityMode: lark.IdentityUser,
		TargetBotID:  role.ID,
		WorkspaceID:  w.ID,
		Chats: []lark.ChatOverride{{
			ChatID:       "oc_real_grp",
			Name:         "Real Group",
			TargetBotID:  role.ID,
			ReplyTrigger: lark.UserTriggerMentionOrReply,
			OutboundMode: lark.OutboundDraft,
		}},
	})
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots:          []lark.BotConfig{bot},
	}); err != nil {
		t.Fatal(err)
	}

	// 验证 P1-7：定时任务目标列表过滤掉个人飞书分身
	rawTargets, err := d.scheduleLarkTargets(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if targets, ok := rawTargets.([]scheduleLarkTarget); !ok || len(targets) != 0 {
		t.Fatalf("scheduleLarkTargets must exclude IdentityUser bots, got %+v", rawTargets)
	}

	// 启动真实 Gateway（关闭真实外部 stop-slop 避免环境依赖，用 StopSlopEnabled=false 聚焦测试真实 larkHost.SyncTarget + RPC）
	slopOff := false
	bot.Chats[0].StopSlopEnabled = &slopOff
	gw := lark.NewGateway(d.cfg.Home, uc, larkHost{d: d})
	d.lark.mu.Lock()
	d.lark.gw = gw
	d.lark.mu.Unlock()
	gw.Reload(lark.Config{SchemaVersion: lark.CurrentSchemaVersion, OwnerOpenID: "ou_owner", Bots: []lark.BotConfig{bot}})

	ctx := context.Background()
	if err := gw.PollUserBotOnce(ctx, bot, "ou_owner"); err != nil {
		t.Fatal(err)
	}
	uc.polledMsgs["oc_real_grp"] = []lark.FetchedMessage{{
		MessageID: "om_ask_1", MessagePosition: json.Number("6"), MsgType: "text",
		Content:  "@我 接口挂了吗",
		Sender:   lark.FetchedSender{ID: "ou_peer", Name: "Peer", SenderType: "user"},
		Mentions: []lark.MessageMention{{ID: "ou_owner", Name: "Owner"}},
	}}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_owner"); err != nil {
		t.Fatal(err)
	}

	// 验证真实 lark_cards(kind="exec") 已写入且真实 larkHost.SyncTarget 可查回
	binding, err := d.store.ActiveLarkBinding("lbot_u1", "oc_real_grp")
	if err != nil {
		t.Fatalf("expected active binding created by EnsureDiscussion: %v", err)
	}
	execs, err := d.store.Executions(binding.DiscussionKey)
	if err != nil || len(execs) == 0 {
		t.Fatalf("expected execution created in SQLite, got %d (%v)", len(execs), err)
	}
	execID := execs[len(execs)-1].ID
	if _, replyTo, _, ok := (larkHost{d: d}).SyncTarget(binding.DiscussionKey, execID, false); !ok || replyTo != "om_ask_1" {
		t.Fatalf("real larkHost.SyncTarget failed: ok=%v replyTo=%q", ok, replyTo)
	}

	// 终态回调通过真实 larkHost.SyncTarget 产出 pending 草稿，再通过 larkDraftApprove RPC 发出
	gw.OnExecFinishedWithCard(binding.DiscussionKey, execID, "done", "刚看日志 请求没到服务端", "")
	drafts := gw.ListUserDrafts("lbot_u1", "oc_real_grp", lark.DraftStatusPending)
	if len(drafts) != 1 {
		t.Fatalf("expected 1 pending draft through real larkHost, got %d", len(drafts))
	}
	approveReq, _ := json.Marshal(map[string]any{"id": drafts[0].ID})
	if _, err := d.larkDraftApprove(ctx, approveReq); err != nil {
		t.Fatalf("larkDraftApprove RPC failed: %v", err)
	}
	if len(uc.sentReplies) != 1 || uc.sentReplies[0] != "om_ask_1=>🤖：刚看日志 请求没到服务端" {
		t.Fatalf("unexpected sent replies: %+v", uc.sentReplies)
	}
}

// TestDaemonUserPersonaP2PDoesNotReuseOwnerBotChat 验证个人飞书分身的指定联系人私聊绝不混入主人本机角色直聊。
func TestDaemonUserPersonaP2PDoesNotReuseOwnerBotChat(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	role, err := d.store.SaveBot(store.Bot{
		Name:               "P2P Helper",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 先建一条本机主人专属的 1:1 角色直聊
	ownerChat, _, _, err := d.openOrCreateBotChat(context.Background(), role, "")
	if err != nil {
		t.Fatalf("openOrCreateBotChat failed: %v", err)
	}

	uc := &daemonTestUserClient{
		ownerID: "ou_owner",
		recentMsgs: map[string][]lark.FetchedMessage{
			"oc_dm_peer": {{MessageID: "om_0", MessagePosition: json.Number("1")}},
		},
		polledMsgs: map[string][]lark.FetchedMessage{},
	}
	d.lark.client = uc
	slopOff := false
	bot := lark.NormalizeBot(lark.BotConfig{
		ID:           "lbot_u_dm",
		Name:         "Personal",
		Profile:      "default",
		Enabled:      true,
		IdentityMode: lark.IdentityUser,
		TargetBotID:  role.ID,
		WorkspaceID:  w.ID,
		Chats: []lark.ChatOverride{{
			ChatID:          "oc_dm_peer",
			ChatType:        "p2p",
			Name:            "同事小王",
			TargetBotID:     role.ID,
			OutboundMode:    lark.OutboundDraft,
			StopSlopEnabled: &slopOff,
		}},
	})
	gw := lark.NewGateway(d.cfg.Home, uc, larkHost{d: d})
	d.lark.mu.Lock()
	d.lark.gw = gw
	d.lark.mu.Unlock()
	// 故意将全局 OwnerOpenID 设为同事账号 ou_wang，模拟多 profile 场景（P1-1）：
	// 个人飞书分身仍必须强制 isOwner=false，绝不提权或触发桌面轮次向同事私聊回写。
	gw.Reload(lark.Config{SchemaVersion: lark.CurrentSchemaVersion, OwnerOpenID: "ou_wang", Bots: []lark.BotConfig{bot}})
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_wang",
		Bots:          []lark.BotConfig{bot},
	}); err != nil {
		t.Fatal(err)
	}

	// 验证 P1-2：即使个人连接在配置中残留 TargetBotID，botChatList 也不得将其暴露为角色的飞书单聊绑定
	listRes, err := d.botChatList(context.Background(), nil)
	if err != nil {
		t.Fatalf("botChatList failed: %v", err)
	}
	foundRole := false
	for _, it := range listRes.(map[string]any)["items"].([]botChatItem) {
		if it.Bot.ID == role.ID {
			foundRole = true
			if it.LarkDMAppID != "" {
				t.Fatalf("IdentityUser bot must not appear as role LarkDMAppID, got %q", it.LarkDMAppID)
			}
		}
	}
	if !foundRole {
		t.Fatalf("role %q missing from botChatList items", role.ID)
	}

	ctx := context.Background()
	if err := gw.PollUserBotOnce(ctx, bot, "ou_owner"); err != nil {
		t.Fatal(err)
	}
	uc.polledMsgs["oc_dm_peer"] = []lark.FetchedMessage{{
		MessageID: "om_dm_ask", MessagePosition: json.Number("2"), MsgType: "text",
		Content: "接口文档更新了吗",
		Sender:  lark.FetchedSender{ID: "ou_wang", Name: "同事小王", SenderType: "user"},
	}}
	if err := gw.PollUserBotOnce(ctx, bot, "ou_owner"); err != nil {
		t.Fatal(err)
	}

	binding, err := d.store.ActiveLarkBinding("lbot_u_dm", "oc_dm_peer")
	if err != nil {
		t.Fatalf("expected active binding for colleague p2p chat: %v", err)
	}
	if binding.DiscussionKey == ownerChat.Key {
		t.Fatalf("colleague p2p chat must NOT reuse owner's 1:1 bot chat %q", ownerChat.Key)
	}
	if binding.ChatType != "p2p" || binding.IsOwner {
		t.Fatalf("unexpected colleague p2p binding metadata: chatType=%q isOwner=%v", binding.ChatType, binding.IsOwner)
	}
	// 验证 P1-1：桌面端在该讨论发起的无 exec 卡普通轮次，SyncTarget 必须拒绝回写到同事私聊
	if _, _, _, ok := (larkHost{d: d}).SyncTarget(binding.DiscussionKey, "exec_desktop_only", false); ok {
		t.Fatalf("desktop execution without lark exec card must NOT sync to colleague p2p chat")
	}
	disc, err := d.store.Discussion(binding.DiscussionKey)
	if err != nil || disc.Title != "同事小王" {
		t.Fatalf("expected colleague DM discussion titled 同事小王, got %+v (%v)", disc, err)
	}

	execs, err := d.store.Executions(binding.DiscussionKey)
	if err != nil || len(execs) == 0 {
		t.Fatalf("expected execution created in SQLite: %v", err)
	}
	execID := execs[len(execs)-1].ID
	gw.OnExecFinishedWithCard(binding.DiscussionKey, execID, "done", "刚更新了 你拉下最新分支看", "")
	drafts := gw.ListUserDrafts("lbot_u_dm", "oc_dm_peer", lark.DraftStatusPending)
	if len(drafts) != 1 || drafts[0].ChatName != "同事小王" {
		t.Fatalf("expected 1 pending draft for 同事小王, got %+v", drafts)
	}
	approveReq, _ := json.Marshal(map[string]any{"id": drafts[0].ID})
	if _, err := d.larkDraftApprove(ctx, approveReq); err != nil {
		t.Fatalf("larkDraftApprove RPC failed: %v", err)
	}
	if len(uc.sentReplies) != 1 || uc.sentReplies[0] != "om_dm_ask=>🤖：刚更新了 你拉下最新分支看" {
		t.Fatalf("unexpected sent replies: %+v", uc.sentReplies)
	}
}

// TestLarkBotSaveUserModePushesDownRoleWithPreserveChats 验证 preserveChats=true 下切入个人分身清空连接级角色时，
// 服务端原子将原连接默认角色下沉至空角色子会话，且不篡改已显式指定角色的子会话。
func TestLarkBotSaveUserModePushesDownRoleWithPreserveChats(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	roleA, err := d.store.SaveBot(store.Bot{
		Name:               "Default Role A",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	roleB, err := d.store.SaveBot(store.Bot{
		Name:               "Custom Role B",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	initial := lark.NormalizeBot(lark.BotConfig{
		ID:          "lbot_pushdown",
		Name:        "App To User",
		Profile:     "p_pd",
		Enabled:     true,
		TargetBotID: roleA.ID,
		WorkspaceID: w.ID,
		Chats: []lark.ChatOverride{
			{ChatID: "oc_inherited", Name: "继承群"},
			{ChatID: "oc_explicit", Name: "自定义群", TargetBotID: roleB.ID},
		},
	})
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots:          []lark.BotConfig{initial},
	}); err != nil {
		t.Fatal(err)
	}

	// 模拟桌面端 saveLarkBot（preserveChats=true，Chats 未回传）将连接切为个人分身并清空连接级 TargetBotID
	req, _ := json.Marshal(map[string]any{
		"preserveChats": true,
		"bot": lark.BotConfig{
			ID:           initial.ID,
			Name:         initial.Name,
			Profile:      initial.Profile,
			Enabled:      true,
			IdentityMode: lark.IdentityUser,
			TargetBotID:  "",
			WorkspaceID:  w.ID,
		},
	})
	res, err := d.larkBotSave(context.Background(), req)
	if err != nil {
		t.Fatalf("larkBotSave failed: %v", err)
	}
	saved := res.(lark.BotConfig)
	if !saved.IsUserMode() || saved.TargetBotID != "" {
		t.Fatalf("expected user-mode bot with cleared TargetBotID, got mode=%q target=%q", saved.IdentityMode, saved.TargetBotID)
	}
	if len(saved.Chats) != 2 {
		t.Fatalf("expected 2 preserved chats, got %+v", saved.Chats)
	}
	byID := map[string]lark.ChatOverride{}
	for _, ch := range saved.Chats {
		byID[ch.ChatID] = ch
	}
	if byID["oc_inherited"].TargetBotID != roleA.ID {
		t.Fatalf("expected oc_inherited to receive pushed-down roleA %q, got %q", roleA.ID, byID["oc_inherited"].TargetBotID)
	}
	if byID["oc_explicit"].TargetBotID != roleB.ID {
		t.Fatalf("expected oc_explicit to keep explicit roleB %q, got %q", roleB.ID, byID["oc_explicit"].TargetBotID)
	}
}

func TestDaemonUserPersonaOwnerSelfMentionBlocksRoleInvite(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	skipBot, err := d.store.SaveBot(store.Bot{
		Name:               "高权跳过角色",
		Agent:              "claude",
		Permission:         store.BotPermSkip,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	userBot := lark.NormalizeBot(lark.BotConfig{
		ID:           "lbot_user_sec",
		Name:         "咖啡",
		Profile:      "p_sec",
		Enabled:      true,
		IdentityMode: lark.IdentityUser,
		WorkspaceID:  w.ID,
		Chats:        []lark.ChatOverride{{ChatID: "oc_sec_grp", Name: "咖啡群"}},
	})
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		Bots:          []lark.BotConfig{userBot},
	}); err != nil {
		t.Fatal(err)
	}

	host := larkHost{d: d}
	b, err := host.EnsureDiscussion(userBot, "oc_sec_grp", "group", "咖啡群", false)
	if err != nil {
		t.Fatalf("EnsureDiscussion: %v", err)
	}
	// 即便主人显式 @自己 触发 isOwner=true，首部 @高权跳过角色 也绝不允许拉入该同事群讨论。
	execIDs, err := host.PostFromLarkCaller(b, "@高权跳过角色 @邓博 帮我看看", "[Feishu chat_id=oc_sec_grp chat_type=group sender=邓博]", nil, nil, true, "ou_me", "", "邓博")
	if err != nil {
		t.Fatalf("PostFromLarkCaller: %v", err)
	}
	if len(execIDs) != 1 {
		t.Fatalf("expected 1 execution targeting default persona member, got %d", len(execIDs))
	}
	members, err := d.store.Members(b.DiscussionKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if m.BotID == skipBot.ID || m.Name == skipBot.Name {
			t.Fatalf("user-mode chat must not invite global skip role via leading @mention: %+v", members)
		}
	}
	x, err := d.store.Execution(execIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	if x.Member != b.MemberID {
		t.Fatalf("execution routed to member %q, want default persona member %q", x.Member, b.MemberID)
	}
}

func TestDaemonUserChatPermissionAndSandboxReconcile(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	userBot := lark.NormalizeBot(lark.BotConfig{
		ID:           "lbot_user_perm",
		Name:         "咖啡",
		Profile:      "p_perm",
		Enabled:      true,
		IdentityMode: lark.IdentityUser,
		WorkspaceID:  w.ID,
		Chats: []lark.ChatOverride{{
			ChatID:         "oc_perm_grp",
			Name:           "咖啡",
			PermissionMode: lark.PermAsk,
		}},
	})
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		Bots:          []lark.BotConfig{userBot},
	}); err != nil {
		t.Fatal(err)
	}

	host := larkHost{d: d}
	b, err := host.EnsureDiscussion(userBot, "oc_perm_grp", "group", "咖啡", false)
	if err != nil {
		t.Fatalf("EnsureDiscussion: %v", err)
	}
	disc, err := d.store.Discussion(b.DiscussionKey)
	if err != nil {
		t.Fatal(err)
	}
	m, err := d.store.Member(b.MemberID)
	if err != nil {
		t.Fatal(err)
	}

	// 初始：未绑机器人且 permissionMode=ask -> 启用外部审批，带本群 ID 与代理警告抑制变量
	perm, sbx, ext, _, env := d.memberLaunchOptions(disc, m, w)
	if perm != agent.PermissionAsk || sbx != agent.SandboxHost || !ext ||
		!slices.Contains(env, "POSSE_EXTERNAL_APPROVAL=1") ||
		!slices.Contains(env, "POSSE_LARK_CHAT_ID=oc_perm_grp") ||
		!slices.Contains(env, "LARK_CLI_NO_PROXY_WARN=1") {
		t.Fatalf("initial ask launch opts = (perm=%q sbx=%q ext=%v env=%v)", perm, sbx, ext, env)
	}

	// 切为 skip + workspace 沙箱下限：保存后同步绑定权限并按工作区沙箱免审启动，仍带代理警告抑制变量
	saveChat := func(pm, ms string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"botId": userBot.ID,
			"chat": lark.ChatOverride{
				ChatID:         "oc_perm_grp",
				Name:           "咖啡",
				WorkspaceID:    w.ID,
				PermissionMode: pm,
				MinSandbox:     ms,
			},
		})
		if _, err := d.larkBotChatSave(context.Background(), raw); err != nil {
			t.Fatalf("larkBotChatSave(%q, %q): %v", pm, ms, err)
		}
	}

	saveChat(lark.PermSkip, lark.SandboxWorkspace)
	perm, sbx, ext, _, env = d.memberLaunchOptions(disc, m, w)
	if perm != agent.PermissionSkip || sbx != agent.SandboxWorkspace || ext ||
		!slices.Contains(env, "POSSE_SANDBOX=workspace") ||
		!slices.Contains(env, "LARK_CLI_NO_PROXY_WARN=1") {
		t.Fatalf("skip+workspace launch opts = (perm=%q sbx=%q ext=%v env=%v)", perm, sbx, ext, env)
	}

	// 切为 skip + readonly 沙箱下限：严禁退化为无 Seatbelt 且无 POSSE_READONLY=1 的裸 skip，必须单调收紧为 readonly
	saveChat(lark.PermSkip, lark.SandboxReadOnly)
	perm, sbx, ext, _, env = d.memberLaunchOptions(disc, m, w)
	if perm != agent.PermissionReadOnly || sbx != agent.SandboxReadOnly || ext ||
		!slices.Contains(env, "POSSE_READONLY=1") ||
		!slices.Contains(env, "POSSE_LARK_CHAT_ID=oc_perm_grp") {
		t.Fatalf("skip+readonly launch opts = (perm=%q sbx=%q ext=%v env=%v)", perm, sbx, ext, env)
	}

	// 切为 readonly：即使沙箱下限写 host，仍强制收紧到只读权限与只读沙箱
	saveChat(lark.PermReadOnly, lark.SandboxHost)
	perm, sbx, ext, _, env = d.memberLaunchOptions(disc, m, w)
	if perm != agent.PermissionReadOnly || sbx != agent.SandboxReadOnly || ext ||
		!slices.Contains(env, "POSSE_READONLY=1") ||
		!slices.Contains(env, "POSSE_LARK_CHAT_ID=oc_perm_grp") {
		t.Fatalf("readonly launch opts = (perm=%q sbx=%q ext=%v env=%v)", perm, sbx, ext, env)
	}

	// 绑定 skip 全局机器人 -> 解绑并切回会话 readonly：必须清空成员旧 BotID/Permission/Sandbox，否则会残留 skip
	skipBot, err := d.store.SaveBot(store.Bot{
		Name:               "自动机器人",
		Agent:              "antigravity",
		Permission:         store.BotPermSkip,
		Sandbox:            agent.SandboxHost,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	rawBind, _ := json.Marshal(map[string]any{
		"botId": userBot.ID,
		"chat": lark.ChatOverride{
			ChatID:      "oc_perm_grp",
			Name:        "咖啡",
			TargetBotID: skipBot.ID,
			WorkspaceID: w.ID,
		},
	})
	if _, err := d.larkBotChatSave(context.Background(), rawBind); err != nil {
		t.Fatalf("bind skip bot: %v", err)
	}
	bAfterBind, err := d.store.ActiveLarkBinding(userBot.ID, "oc_perm_grp")
	if err != nil {
		t.Fatal(err)
	}
	mBound, err := d.store.Member(bAfterBind.MemberID)
	if err != nil || mBound.BotID != skipBot.ID || mBound.Permission != store.BotPermSkip {
		t.Fatalf("expected bound skip member, got %+v err=%v", mBound, err)
	}

	// 解绑全局机器人并切回 readonly
	saveChat(lark.PermReadOnly, lark.SandboxReadOnly)
	mUnbound, err := d.store.Member(bAfterBind.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	if mUnbound.BotID != "" || mUnbound.Permission != "" || mUnbound.Sandbox != "" {
		t.Fatalf("unbinding global bot must clear BotID/Permission/Sandbox, got %+v", mUnbound)
	}
	perm, sbx, ext, _, env = d.memberLaunchOptions(disc, mUnbound, w)
	if perm != agent.PermissionReadOnly || sbx != agent.SandboxReadOnly || ext || !slices.Contains(env, "POSSE_READONLY=1") {
		t.Fatalf("after unbind readonly launch opts = (perm=%q sbx=%q ext=%v env=%v)", perm, sbx, ext, env)
	}
	if slices.Contains(env, "POSSE_BOT_ID="+skipBot.ID) {
		t.Fatalf("unbound member must not carry stale POSSE_BOT_ID: %v", env)
	}
}
