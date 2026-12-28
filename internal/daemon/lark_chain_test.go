package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/lark"
	"posse/internal/store"
)

func saveTestRole(t *testing.T, d *Daemon, name, perm string, ws store.Workspace) store.Bot {
	t.Helper()
	r, err := d.store.SaveBot(store.Bot{Name: name, Agent: "codex", Permission: perm, DefaultWorkspaceID: ws.ID})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func saveTestLarkConfig(t *testing.T, d *Daemon, bots ...lark.BotConfig) {
	t.Helper()
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{SchemaVersion: lark.CurrentSchemaVersion, OwnerOpenID: "ou_owner", Bots: bots}); err != nil {
		t.Fatal(err)
	}
}

// 飞书绑定的默认角色是「自动通过」时，被 @ 进群的「需审批」角色仍然走审批（审批卡发到飞书），只读角色仍是只读。
func TestMemberPermissionWinsOverLarkBinding(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	skipRole := saveTestRole(t, d, "Auto", store.BotPermSkip, w)
	askRole := saveTestRole(t, d, "Careful", store.BotPermAsk, w)
	roRole := saveTestRole(t, d, "Reader", store.BotPermReadOnly, w)
	bot := lark.BotConfig{ID: "bot_p", Name: "P", Profile: "p", Enabled: true, TargetBotID: skipRole.ID, WorkspaceID: w.ID}
	saveTestLarkConfig(t, d, bot)
	h := larkHost{d: d}
	b, err := h.EnsureDiscussion(bot, "oc_perm", "group", "Perm", true)
	if err != nil {
		t.Fatal(err)
	}
	if b.PermissionMode != lark.PermSkip {
		t.Fatalf("binding perm = %q, want skip", b.PermissionMode)
	}
	disc, _ := d.store.Discussion(b.DiscussionKey)
	cases := []struct {
		role     store.Bot
		perm     string
		external bool
		env      string
	}{
		{askRole, agent.PermissionAsk, true, "POSSE_LARK_APPROVAL=1"},
		{skipRole, agent.PermissionSkip, false, ""},
		{roRole, agent.PermissionReadOnly, false, "POSSE_READONLY=1"},
	}
	for _, c := range cases {
		m, err := d.ensureRoleMember(context.Background(), disc, c.role)
		if err != nil {
			t.Fatal(err)
		}
		perm, _, ext, _, env := d.memberLaunchOptions(disc, m, w)
		if perm != c.perm || ext != c.external {
			t.Fatalf("%s: perm=%q external=%v, want %q %v", c.role.Name, perm, ext, c.perm, c.external)
		}
		if c.env != "" && !slices.Contains(env, c.env) {
			t.Fatalf("%s: env %v missing %s", c.role.Name, env, c.env)
		}
	}
	// 默认 skip 绑定里，ask 成员自己的 worker 通过 BindingByTerminal 必须拿到 PermAsk 才能推送审批卡
	askMember, err := d.ensureRoleMember(context.Background(), disc, askRole)
	if err != nil {
		t.Fatal(err)
	}
	_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: disc.Key, Body: "need approval", Target: askMember.ID, Targets: []string{askMember.ID}, ClientID: "perm-bt-1", At: time.Now(),
	})
	if err != nil || len(xs) == 0 {
		t.Fatalf("post ask member: %v", err)
	}
	if _, ok, err := d.claimExecution(store.ClaimInput{Exec: xs[0].ID, TaskID: "k_ask_bt", At: time.Now()}); err != nil || !ok {
		t.Fatalf("claim ask exec: ok=%v err=%v", ok, err)
	}
	if err := d.store.BindWorker(xs[0].ID, store.Task{
		ID:           "k_ask_bt",
		Title:        "ask",
		WorkspaceID:  w.ID,
		Worker:       "t_ask_bt",
		Agent:        askMember.Agent,
		DiscussionID: disc.Key,
		Status:       store.TaskRunning,
		CreatedAt:    time.Now(),
	}); err != nil {
		t.Fatalf("BindWorker: %v", err)
	}
	if got, ok := h.BindingByTerminal("t_ask_bt"); !ok || got.PermissionMode != lark.PermAsk {
		t.Fatalf("BindingByTerminal for ask member = (%+v, %v), want PermissionMode=ask", got, ok)
	}
}

// 群聊里只有飞书发起的轮次（含同一条飞书消息的其他目标）回写飞书，桌面发起的轮次不回写；单聊全同步。
func TestLarkSyncTargetOnlyFeishuRounds(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	defRole := saveTestRole(t, d, "Lead", store.BotPermAsk, w)
	saveTestRole(t, d, "QA", store.BotPermReadOnly, w)
	saveTestRole(t, d, "Dev", store.BotPermAsk, w)
	bot := lark.BotConfig{ID: "bot_s", Name: "S", Profile: "s", Enabled: true, TargetBotID: defRole.ID, WorkspaceID: w.ID}
	saveTestLarkConfig(t, d, bot)
	h := larkHost{d: d}
	b, err := h.EnsureDiscussion(bot, "oc_sync", "group", "Sync", true)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := h.PostFromLark(b, "@QA @Dev check the release", "", nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 {
		t.Fatalf("expected two rounds for @QA @Dev, got %v", ids)
	}
	// 只给第一轮登记进度卡，第二轮靠同一条飞书消息找回（含原话题 ID 透传）
	if err := d.store.SaveLarkCard(store.LarkCard{Kind: "exec", RefID: ids[0], BotID: bot.ID, ChatID: "oc_sync", ReplyTo: "om_src", ThreadID: "omt_sync", CardMsgID: "om_card", DiscussionKey: b.DiscussionKey}); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		got, replyTo, threadID, ok := h.SyncTarget(b.DiscussionKey, id, false)
		if !ok || got.ChatID != "oc_sync" || replyTo != "om_src" || threadID != "omt_sync" {
			t.Fatalf("exec %s: sync target %+v replyTo=%q threadID=%q ok=%v", id, got, replyTo, threadID, ok)
		}
	}
	_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: b.DiscussionKey, Body: "desktop follow-up", Target: b.MemberID, Targets: []string{b.MemberID},
		ClientID: "desk-1", At: time.Now(),
	})
	if err != nil || len(xs) == 0 {
		t.Fatalf("desktop post: %v", err)
	}
	if _, _, _, ok := h.SyncTarget(b.DiscussionKey, xs[0].ID, false); ok {
		t.Fatal("desktop round in a group chat must not be synced to Feishu")
	}

	pb, err := h.EnsureDiscussion(bot, "oc_dm", "p2p", "DM", true)
	if err != nil {
		t.Fatal(err)
	}
	_, pxs, _, err := d.store.PostMessageMulti(store.PostInput{
		Discussion: pb.DiscussionKey, Body: "desktop in dm", Target: pb.MemberID, Targets: []string{pb.MemberID},
		ClientID: "desk-2", At: time.Now(),
	})
	if err != nil || len(pxs) == 0 {
		t.Fatalf("desktop dm post: %v", err)
	}
	if got, _, _, ok := h.SyncTarget(pb.DiscussionKey, pxs[0].ID, false); !ok || got.ChatID != "oc_dm" {
		t.Fatalf("p2p binding should sync desktop rounds, got %+v ok=%v", got, ok)
	}
}

// 非主人只能 @ 默认接待成员和只读成员。
func TestLarkNonOwnerCannotMentionWriteMembers(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	defRole := saveTestRole(t, d, "Front", store.BotPermReadOnly, w)
	backend := saveTestRole(t, d, "Backend", store.BotPermSkip, w)
	reader := saveTestRole(t, d, "Reader", store.BotPermReadOnly, w)
	bot := lark.BotConfig{ID: "bot_n", Name: "N", Profile: "n", Enabled: true, TargetBotID: defRole.ID, WorkspaceID: w.ID, TriggerPolicy: lark.TriggerGroup}
	saveTestLarkConfig(t, d, bot)
	h := larkHost{d: d}
	b, err := h.EnsureDiscussion(bot, "oc_open", "group", "Open", true)
	if err != nil {
		t.Fatal(err)
	}
	disc, _ := d.store.Discussion(b.DiscussionKey)
	for _, r := range []store.Bot{backend, reader} {
		if _, err := d.ensureRoleMember(context.Background(), disc, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.PostFromLark(b, "@Backend drop tables", "", nil, false); err == nil {
		t.Fatal("non-owner must not @ an in-group skip member")
	}
	if _, err := h.PostFromLark(b, "@Reader read logs", "", nil, false); err != nil {
		t.Fatalf("non-owner @ readonly member: %v", err)
	}
	if _, err := h.PostFromLark(b, "@Backend deploy", "", nil, true); err != nil {
		t.Fatalf("owner @ skip member: %v", err)
	}
}

// 改角色会同步到已入群成员；仍被飞书引用的角色不能删除；同名旧成员被认领为角色。
func TestRoleSavePropagatesAndDeleteGuard(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	role := saveTestRole(t, d, "Ops", store.BotPermSkip, w)
	legacy := addMember(t, d, disc, "Ops", "codex")
	m, err := d.ensureRoleMember(context.Background(), disc, role)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != legacy.ID || m.BotID != role.ID || m.Permission != store.BotPermSkip {
		t.Fatalf("legacy same-name member not adopted: %+v", m)
	}
	raw, _ := json.Marshal(map[string]any{"id": role.ID, "name": "Ops", "agent": "codex", "permission": store.BotPermReadOnly, "description": "watch only"})
	if _, err := d.roleSave(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	m2, _ := d.store.Member(m.ID)
	if m2.Permission != store.BotPermReadOnly || m2.Role != "watch only" {
		t.Fatalf("role edit not propagated: %+v", m2)
	}

	saveTestLarkConfig(t, d, lark.BotConfig{ID: "bot_r", Name: "R", Profile: "r", Enabled: true, TargetBotID: role.ID})
	del, _ := json.Marshal(map[string]any{"id": role.ID})
	if _, err := d.roleDelete(context.Background(), del); err == nil || !strings.Contains(err.Error(), "still used") {
		t.Fatalf("expected delete guard, got %v", err)
	}
	saveTestLarkConfig(t, d, lark.BotConfig{ID: "bot_r", Name: "R", Profile: "r", Enabled: true})
	if _, err := d.roleDelete(context.Background(), del); err != nil {
		t.Fatalf("delete after unbinding: %v", err)
	}
}

// 群分身换角色时留在原群聊里换接待成员，不归档也不另建群聊。
func TestLarkReconcileRebindsInPlace(t *testing.T) {
	d, w, _ := newDiscDaemon(t)
	roleA := saveTestRole(t, d, "Alpha", store.BotPermAsk, w)
	roleB := saveTestRole(t, d, "Beta", store.BotPermReadOnly, w)
	bot := lark.BotConfig{ID: "bot_i", Name: "I", Profile: "i", Enabled: true, TargetBotID: roleA.ID, WorkspaceID: w.ID}
	saveTestLarkConfig(t, d, bot)
	h := larkHost{d: d}
	b, err := h.EnsureDiscussion(bot, "oc_inplace", "group", "Inplace", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.mutateLarkChatOverride(bot.ID, "oc_inplace", func(c *lark.ChatOverride) { c.TargetBotID = roleB.ID }); err != nil {
		t.Fatal(err)
	}
	nb, err := d.store.ActiveLarkBinding(bot.ID, "oc_inplace")
	if err != nil {
		t.Fatalf("binding retired instead of rebound: %v", err)
	}
	if nb.DiscussionKey != b.DiscussionKey {
		t.Fatalf("group chat changed: %s -> %s", b.DiscussionKey, nb.DiscussionKey)
	}
	nm, _ := d.store.Member(nb.MemberID)
	if nm.BotID != roleB.ID {
		t.Fatalf("binding member not switched to Beta: %+v", nm)
	}
	disc, _ := d.store.Discussion(b.DiscussionKey)
	if disc.Status != store.DiscussionActive {
		t.Fatalf("group chat archived on role change: %s", disc.Status)
	}
}

func TestReconcileLarkChatTighteningReleasesAllMembersWithoutBlocking(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	ctx := context.Background()

	// 创建两个全局角色（均为 skip），加入同一飞书绑定讨论（多成员 -> 非原生模式）
	botA, err := d.store.SaveBot(store.Bot{
		Name: "LarkHost", Agent: "claude", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	botB, err := d.store.SaveBot(store.Bot{
		Name: "LarkPeer", Agent: "claude", Permission: store.BotPermSkip, DefaultWorkspaceID: w.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	addMem := func(bot store.Bot) store.Member {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{
			"discussion": disc.Key,
			"botId":      bot.ID,
			"workspace":  w.ID,
		})
		res, err := d.discMemberAdd(ctx, raw)
		if err != nil {
			t.Fatalf("discMemberAdd(%s): %v", bot.Name, err)
		}
		return res.(store.Member)
	}
	m1 := addMem(botA)
	m2 := addMem(botB)

	// 绑定到飞书群 oc_tighten（默认接待成员 m1）
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		BotID: "lk_bot_1", ChatID: "oc_tighten",
		DiscussionKey: disc.Key, MemberID: m1.ID,
		Active: true, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	// 为两个成员各跑完一轮并保留空闲存活的旧 skip worker 与 TaskDone 绑定
	attachIdleWorker := func(m store.Member) *session {
		t.Helper()
		d.handoff.startMu.RLock()
		s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{BotID: m.BotID})
		d.handoff.startMu.RUnlock()
		if err != nil {
			t.Fatalf("launch worker: %v", err)
		}
		t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })
		_, x, _, err := d.store.PostMessage(store.PostInput{
			Discussion: disc.Key, Author: disc.Host, Body: "seed " + m.ID,
			Target: m.ID, ClientID: "seed-" + m.ID, At: time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		taskID := store.NewID("k_")
		if _, ok, err := d.store.ClaimExecution(store.ClaimInput{
			Exec: x.ID, TaskID: taskID, At: time.Now(),
			Render: func(store.ContextSource) (string, []store.ContextEnd) { return "ctx", nil },
		}); err != nil || !ok {
			t.Fatalf("claim seed exec: ok=%v err=%v", ok, err)
		}
		if err := d.store.BindWorker(x.ID, store.Task{
			ID: taskID, WorkspaceID: w.ID, DiscussionID: disc.Key, Worker: s.ID,
			Agent: "claude", BotID: m.BotID, Permission: store.BotPermSkip,
			Status: store.TaskRunning, CreatedAt: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.store.FinishExecution(store.FinishInput{
			RoundCheck: store.RoundCheck{TaskID: taskID, Exec: x.ID, Worker: s.ID},
			Body:       "seed done",
			Summary:    "seed done",
			TaskMsg:    store.Message{ID: "m_seed_" + m.ID, TaskID: taskID, Kind: "done", Body: "seed done", Outcome: store.TaskDone, CreatedAt: time.Now()},
			SkipAck:    true,
			At:         time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		afterSeed, err := d.store.Member(m.ID)
		if err != nil || afterSeed.TaskID == "" || afterSeed.Worker != s.ID {
			t.Fatalf("expected idle worker binding preserved after FinishExecution, got %+v err=%v", afterSeed, err)
		}
		return s
	}
	s1 := attachIdleWorker(m1)
	s2 := attachIdleWorker(m2)

	prevBot := lark.BotConfig{
		ID: "lk_bot_1", Name: "LarkBot", Profile: "p1", Enabled: true,
		TargetBotID: botA.ID, WorkspaceID: w.ID, Agent: "claude",
		PermissionMode: lark.PermSkip,
		Chats:          []lark.ChatOverride{{ChatID: "oc_tighten", MaxPermission: lark.PermSkip}},
	}
	nextBot := prevBot
	nextBot.Chats = []lark.ChatOverride{{ChatID: "oc_tighten", MaxPermission: lark.PermReadOnly}}

	d.reconcileLarkChatBindings(ctx, prevBot, nextBot, "oc_tighten")

	// 1. m1 与同群 m2 的空闲旧 skip worker 都必须被解绑且销毁（不能遗留指向死终端的 task_id/worker，也不能漏放 m2）
	got1, err := d.store.Member(m1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got1.TaskID != "" || got1.Worker != "" {
		t.Fatalf("m1 worker binding leaked after tightening: task=%q worker=%q", got1.TaskID, got1.Worker)
	}
	if s1.Running() {
		t.Fatal("m1 old skip worker still running after tightening")
	}
	got2, err := d.store.Member(m2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got2.TaskID != "" || got2.Worker != "" {
		t.Fatalf("sibling member m2 worker binding leaked after tightening: task=%q worker=%q", got2.TaskID, got2.Worker)
	}
	if s2.Running() {
		t.Fatal("sibling member m2 old skip worker escaped group maxPermission tightening")
	}

	// 2. 向 m1 派发下一条消息不得进入 ExecBlocked（以前因残留死亡 TaskID/Worker 会永久卡死）
	var launched int
	d.disc.launch = func(ws store.Workspace, _ string, _ agent.Model, _ string, _ ...string) (*session, error) {
		launched++
		d.handoff.startMu.RLock()
		ns, lerr := d.launchTerminalLocked(ws, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
		d.handoff.startMu.RUnlock()
		if lerr == nil {
			t.Cleanup(func() { d.closeSessions([]*session{ns}, time.Second) })
		}
		return ns, lerr
	}
	postRaw, _ := json.Marshal(map[string]any{
		"discussion": disc.Key,
		"body":       "next message after tighten",
		"target":     m1.ID,
	})
	if _, err := d.discPost(ctx, postRaw); err != nil {
		t.Fatalf("discPost after tighten: %v", err)
	}
	d.dispatchAll()
	execs, err := d.store.Executions(disc.Key)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range execs {
		if x.State == store.ExecBlocked {
			t.Fatalf("member execution wedged in ExecBlocked after tightening: %+v", x)
		}
	}
	if launched == 0 {
		t.Fatal("expected next round to launch a fresh worker instead of blocking")
	}
}
