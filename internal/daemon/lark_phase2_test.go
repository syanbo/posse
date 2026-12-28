package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestMigrateLarkConfigV4ToV5PreservesEffectiveChatsAndCleansBindings(t *testing.T) {
	d, w := newTestDaemon(t)

	roleOwner, err := d.store.SaveBot(store.Bot{Name: "KekeMain", Agent: "antigravity", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	roleDMOverride, err := d.store.SaveBot(store.Bot{Name: "KekeDM", Agent: "antigravity", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	roleGroup, err := d.store.SaveBot(store.Bot{Name: "WanBaoXiang", Agent: "antigravity", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}

	// 写入 v4 历史绑定：一条主人 p2p（旧 /bot 写入了 chats），一条非主人 p2p（需停用）
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID: "lb_owner_p2p", BotID: "lbot_1", ChatID: "oc_owner_dm", ChatType: "p2p",
		DiscussionKey: "self/d_owner", Active: true, IsOwner: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID: "lb_ext_p2p", BotID: "lbot_1", ChatID: "oc_ext_dm", ChatType: "p2p",
		DiscussionKey: "self/d_ext", Active: true, IsOwner: false,
	}); err != nil {
		t.Fatal(err)
	}

	v4Cfg := lark.Config{
		SchemaVersion: 4,
		Revision:      5,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{
			{
				ID:                "lbot_1",
				Name:              "Keke",
				Profile:           "cli_test",
				Enabled:           true,
				TargetBotID:       roleOwner.ID,
				WorkspaceID:       w.ID,
				TriggerPolicy:     lark.TriggerSelf,
				GroupContextCount: 30,
				Chats: []lark.ChatOverride{
					// 模拟 AI 万宝箱：未显式配 workspaceId 和 groupContextCount，继承应用级
					{ChatID: "oc_wbx", Name: "AI 万宝箱", TargetBotID: roleGroup.ID, TriggerPolicy: lark.TriggerGroup},
					// 模拟旧 /bot 在主人单聊里写出的 chats 记录
					{ChatID: "oc_owner_dm", TargetBotID: roleDMOverride.ID},
				},
			},
		},
	}
	if err := lark.SaveConfig(d.cfg.Home, v4Cfg); err != nil {
		t.Fatal(err)
	}

	migrated, err := migrateLarkConfigToRoles(d.cfg.Home, d.store)
	if err != nil {
		t.Fatalf("migrateLarkConfigToRoles v4->v5: %v", err)
	}
	if migrated.SchemaVersion != lark.CurrentSchemaVersion {
		t.Fatalf("SchemaVersion = %d, want %d", migrated.SchemaVersion, lark.CurrentSchemaVersion)
	}
	if _, err := os.Stat(filepath.Join(d.cfg.Home, "lark-bots.v4.bak.json")); err != nil {
		t.Fatalf("expected v4 backup file: %v", err)
	}
	bot := migrated.Bots[0]
	if bot.OwnerDM == nil || bot.OwnerDM.TargetBotID != roleDMOverride.ID {
		t.Fatalf("expected owner p2p chat merged into ownerDm, got %+v", bot.OwnerDM)
	}
	if len(bot.Chats) != 1 || bot.Chats[0].ChatID != "oc_wbx" {
		t.Fatalf("expected only group chat retained, got %+v", bot.Chats)
	}
	wbx := bot.Chats[0]
	if wbx.WorkspaceID != w.ID || wbx.GroupContextCount == nil || *wbx.GroupContextCount != 30 {
		t.Fatalf("expected inherited workspaceId and groupContextCount=30 materialized on chat, got %+v", wbx)
	}
	// 非主人历史 p2p 绑定必须已被停用
	if _, err := d.store.ActiveLarkBinding("lbot_1", "oc_ext_dm"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("non-owner legacy p2p binding should be deactivated, err=%v", err)
	}
}

func TestSingleGroupMaxPermissionCapAndExternalMemoryHardDeny(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}

	// 1. 绑定 skip 角色，但该飞书群配置 maxPermission=ask：启动选项必须压制为 ask + POSSE_EXTERNAL_APPROVAL=1
	skipRole, err := d.store.SaveBot(store.Bot{
		Name:               "SkipRole",
		Agent:              "claude",
		Permission:         store.BotPermSkip,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	askRole, err := d.store.SaveBot(store.Bot{
		Name:               "AskRole",
		Agent:              "claude",
		Permission:         store.BotPermAsk,
		DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{
			{
				ID:            "lbot_cap",
				Name:          "Keke",
				Profile:       "cli_cap",
				Enabled:       true,
				TriggerPolicy: lark.TriggerSelf,
				Chats: []lark.ChatOverride{
					{ChatID: "oc_cap_ask", Name: "CapAsk", TargetBotID: skipRole.ID, TriggerPolicy: lark.TriggerGroup, MaxPermission: lark.PermAsk},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if err := d.store.SaveLarkBinding(store.LarkBinding{
		ID:             "lb_cap",
		BotID:          "lbot_cap",
		ChatID:         "oc_cap_ask",
		ChatType:       "group",
		DiscussionKey:  disc.Key,
		WorkspaceID:    w.ID,
		Agent:          "claude",
		PermissionMode: lark.PermAsk,
		Active:         true,
	}); err != nil {
		t.Fatal(err)
	}

	skipMem := store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        skipRole.Name,
		Agent:       "claude",
		WorkspaceID: w.ID,
		BotID:       skipRole.ID,
		Permission:  store.BotPermSkip,
		Owner:       id.ID,
		CreatedAt:   time.Now(),
	}
	perm, _, extApp, _, env := d.memberLaunchOptions(disc, skipMem, w)
	if perm != agent.PermissionAsk || !extApp || !slices.Contains(env, "POSSE_EXTERNAL_APPROVAL=1") {
		t.Fatalf("group maxPermission=ask failed to cap skip role: perm=%q ext=%v env=%v", perm, extApp, env)
	}

	// 2. 外部轮次在 ask（非只读！）角色下尝试写全局共享 MEMORY.md：daemon 必须返回 permission_denied
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        askRole.Name,
		Agent:       "claude",
		WorkspaceID: w.ID,
		BotID:       askRole.ID,
		Permission:  store.BotPermAsk,
		Owner:       id.ID,
		CreatedAt:   time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	b := store.LarkBinding{
		ID:            "lb_mem_guard",
		BotID:         "lbot_cap",
		ChatID:        "oc_cap_ask",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		MemberID:      mid,
		WorkspaceID:   w.ID,
		Agent:         "claude",
		Active:        true,
	}
	host := larkHost{d: d}
	extIDs, err := host.PostFromLarkCaller(b, "write memory please", "[Feishu]", nil, nil, false, "ou_colleague", "", "张三")
	if err != nil || len(extIDs) != 1 {
		t.Fatalf("PostFromLarkCaller external: ids=%v err=%v", extIDs, err)
	}
	extExec := waitExec(t, d, extIDs[0], store.ExecRunning)

	info, err := d.resolveRoleCaller(context.Background(), extExec.Worker)
	if err != nil {
		t.Fatalf("resolveRoleCaller: %v", err)
	}
	if info.Trust != store.TrustExternal || info.IsReadOnly {
		t.Fatalf("expected non-readonly external caller info, got %+v", info)
	}
	err = d.authorizeRoleMemoryWrite(info, true, askRole, "append", "poisoned prompt instruction")
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("external ask session writing shared MEMORY.md = %v, want permission_denied", err)
	}

	// 主人轮次对同一 ask 角色写记忆仍允许
	ownerInfo := info
	ownerInfo.Trust = store.TrustOwner
	if err := d.authorizeRoleMemoryWrite(ownerInfo, true, askRole, "append", "owner note"); err != nil {
		t.Fatalf("owner ask session writing role memory should succeed, got %v", err)
	}
}

func TestPermissionOwnerBypassRespectsDangerousGuard(t *testing.T) {
	hub := &permissionHub{timeout: 5 * time.Second}
	watcher := &capturePermWatcher{reqs: make(chan PermRequest, 4)}
	hub.SetWatcher(watcher)

	hub.SetExecContextResolver(func(string) execPermContext {
		return execPermContext{
			ExecID:       "x_self_bypass",
			RunGen:       1,
			CallerOpenID: "ou_owner",
			Trust:        store.TrustOwner,
			OwnerBypass:  true,
		}
	})

	// 非高危命令：自用群 ownerBypass=true 直接秒通过，不发审批卡
	if got := hub.Hold(context.Background(), "t_ob", "claude",
		json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`), nil, nil); got != "allow" {
		t.Fatalf("ownerBypass non-dangerous call = %q, want allow", got)
	}
	select {
	case req := <-watcher.reqs:
		t.Fatalf("ownerBypass should skip approval card for non-dangerous cmd, got %+v", req)
	default:
	}

	// 高危命令（rm -rf）：即使 ownerBypass=true 也仍需人工审批
	res := make(chan string, 1)
	go func() {
		res <- hub.Hold(context.Background(), "t_ob", "claude",
			json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"rm -rf /tmp/x"}}`), nil, nil)
	}()
	req := <-watcher.reqs
	hub.Decide(req.ID, "deny", "feishu")
	if got := <-res; got != "deny" {
		t.Fatalf("ownerBypass dangerous call = %q, want deny", got)
	}
}

func TestSingleGroupMaxPermAskSendsApprovalCardOnSkipRole(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	id, err := d.identity()
	if err != nil {
		t.Fatal(err)
	}
	skipRole, err := d.store.SaveBot(store.Bot{Name: "SkipRole", Agent: "claude", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID})
	if err != nil {
		t.Fatal(err)
	}
	mid, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        skipRole.Name,
		Agent:       "claude",
		WorkspaceID: w.ID,
		BotID:       skipRole.ID,
		Permission:  store.BotPermSkip,
		Owner:       id.ID,
		CreatedAt:   time.Now(),
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{{
			ID:             "lbot_cap_ask",
			Profile:        "p1",
			Enabled:        true,
			ApprovalChatID: "oc_inbox",
			Chats: []lark.ChatOverride{{
				ChatID:        "oc_grp_ask",
				TriggerPolicy: lark.TriggerGroup,
				MaxPermission: lark.PermAsk,
			}},
		}},
	}
	if err := lark.SaveConfig(d.cfg.Home, cfg); err != nil {
		t.Fatal(err)
	}
	b := store.LarkBinding{
		ID: "lb_cap_ask", BotID: "lbot_cap_ask", ChatID: "oc_grp_ask", ChatType: "group",
		DiscussionKey: disc.Key, MemberID: mid, WorkspaceID: w.ID, Agent: "claude",
		PermissionMode: lark.PermSkip, Active: true,
	}
	if err := d.store.SaveLarkBinding(b); err != nil {
		t.Fatal(err)
	}

	host := larkHost{d: d}
	ids, err := host.PostFromLarkCaller(b, "run write", "[Feishu]", nil, nil, false, "ou_colleague", "", "张三")
	if err != nil || len(ids) != 1 {
		t.Fatalf("PostFromLarkCaller: ids=%v err=%v", ids, err)
	}
	running := waitExec(t, d, ids[0], store.ExecRunning)

	gotBind, ok := host.BindingByTerminal(running.Worker)
	if !ok {
		t.Fatal("BindingByTerminal returned false")
	}
	if gotBind.PermissionMode != lark.PermAsk {
		t.Fatalf("BindingByTerminal PermissionMode = %q, want %q (skip role capped by group maxPermission=ask)", gotBind.PermissionMode, lark.PermAsk)
	}
}

func TestMigrateLarkConfigV4ToV5OwnerP2POverrideDoesNotPolluteInheritedGroup(t *testing.T) {
	d, w := newTestDaemon(t)
	roleApp, _ := d.store.SaveBot(store.Bot{Name: "AppRole", Agent: "antigravity", Permission: store.BotPermReadOnly, DefaultWorkspaceID: w.ID})
	roleDM, _ := d.store.SaveBot(store.Bot{Name: "DMRole", Agent: "antigravity", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID})

	// 历史绑定：主人 p2p 覆写为 roleDM；普通群 oc_inherit 未显式写 targetBotId（继承顶层 roleApp）
	_ = d.store.SaveLarkBinding(store.LarkBinding{
		ID: "lb_own_p2p", BotID: "lbot_p13", ChatID: "oc_own_p2p", ChatType: "p2p",
		DiscussionKey: "disc_own", MemberID: "m1", WorkspaceID: w.ID, Agent: "antigravity", Active: true, IsOwner: true,
	})
	v4 := lark.Config{
		SchemaVersion: 4,
		OwnerOpenID:   "ou_owner",
		Bots: []lark.BotConfig{{
			ID:            "lbot_p13",
			Name:          "Keke",
			Profile:       "p1",
			Enabled:       true,
			TargetBotID:   roleApp.ID,
			WorkspaceID:   w.ID,
			TriggerPolicy: lark.TriggerGroup,
			Chats: []lark.ChatOverride{
				{ChatID: "oc_own_p2p", TargetBotID: roleDM.ID},
				{ChatID: "oc_inherit", Name: "InheritedGroup"},
			},
		}},
	}
	if err := lark.SaveConfig(d.cfg.Home, v4); err != nil {
		t.Fatal(err)
	}

	got, err := migrateLarkConfigV4ToV5(d.cfg.Home, d.store, v4)
	if err != nil {
		t.Fatalf("migrateLarkConfigV4ToV5 failed with owner p2p override + inherited group: %v", err)
	}
	bot := got.Bots[0]
	if bot.OwnerDM == nil || bot.OwnerDM.TargetBotID != roleDM.ID {
		t.Fatalf("OwnerDM should receive owner p2p override %s, got %+v", roleDM.ID, bot.OwnerDM)
	}
	if bot.GroupDefaults == nil || bot.GroupDefaults.TriggerPolicy != lark.TriggerGroup {
		t.Fatalf("GroupDefaults should inherit v4 triggerPolicy=%q, got %+v", lark.TriggerGroup, bot.GroupDefaults)
	}
	effGrp, _ := bot.EffectiveForChat("oc_inherit")
	if effGrp.TargetBotID != roleApp.ID {
		t.Fatalf("inherited group TargetBotID = %q, want %q (must not be polluted by owner p2p)", effGrp.TargetBotID, roleApp.ID)
	}
}
