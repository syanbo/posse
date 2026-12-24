package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiscussionAndLarkTerminalsActiveFilter(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// 创建一个普通群聊和成员，并挂上活跃的飞书绑定
	key, err := s.CreateDiscussion(Discussion{
		Key:       "fp/d_lark",
		Title:     "Release Review",
		ProjectID: "p1",
		Status:    "active",
	}, "client1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(Member{
		ID:         "mb1",
		Discussion: key,
		Name:       "Reviewer",
		Agent:      "codex",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE disc_members SET worker=? WHERE id=?`, "t_worker_1", "mb1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveLarkBinding(LarkBinding{
		BotID:         "bot1",
		ChatID:        "oc_1",
		ChatType:      "group",
		DiscussionKey: key,
		MemberID:      "mb1",
		Active:        true,
	}); err != nil {
		t.Fatal(err)
	}

	// 活跃绑定下：既能查到群聊托管元信息，也标记为 LarkActive
	metas, err := s.DiscussionTerminals()
	if err != nil {
		t.Fatal(err)
	}
	meta, ok := metas["t_worker_1"]
	if !ok {
		t.Fatal("expected t_worker_1 in DiscussionTerminals")
	}
	if meta.DiscussionID != key || meta.DiscussionTitle != "Release Review" || meta.MemberName != "Reviewer" || !meta.LarkActive {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	single, ok := s.DiscussionTerminal("t_worker_1")
	if !ok || single != meta {
		t.Fatalf("DiscussionTerminal = (%+v, %v), want (%+v, true)", single, ok, meta)
	}
	larkIDs, err := s.LarkTerminalIDs()
	if err != nil {
		t.Fatal(err)
	}
	if !larkIDs["t_worker_1"] || !s.IsLarkTerminal("t_worker_1") {
		t.Fatal("expected active lark binding terminal to be marked as Lark")
	}

	// 退役飞书绑定后：仍属于群聊托管终端，但不再标记为活跃飞书终端
	if err := s.DeactivateLarkBinding("bot1", "oc_1"); err != nil {
		t.Fatal(err)
	}
	metas, err = s.DiscussionTerminals()
	if err != nil {
		t.Fatal(err)
	}
	meta = metas["t_worker_1"]
	if meta.DiscussionID != key || meta.LarkActive {
		t.Fatalf("after deactivate meta = %+v, want DiscussionID=%s and LarkActive=false", meta, key)
	}
	single, ok = s.DiscussionTerminal("t_worker_1")
	if !ok || single.LarkActive {
		t.Fatalf("after deactivate DiscussionTerminal = (%+v, %v), want LarkActive=false", single, ok)
	}
	larkIDs, err = s.LarkTerminalIDs()
	if err != nil {
		t.Fatal(err)
	}
	if larkIDs["t_worker_1"] || s.IsLarkTerminal("t_worker_1") {
		t.Fatal("retired lark binding terminal should no longer be marked as Lark")
	}
}

// TestLarkLegacyThreadBindingsDeactivated 验证旧库残留的按话题绑定（thread_key != ”）在重新打开库时自动停用，
// 聊天记录原样保留，按群共享绑定（thread_key == ”）不受影响。
func TestLarkLegacyThreadBindingsDeactivated(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "posse.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	discKey, err := s.CreateDiscussion(Discussion{Key: "fp/d_thr", Title: "Old Thread", ProjectID: "p1", Status: "active"}, "c_thr")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO lark_bindings(id, bot_id, chat_id, chat_type, thread_key, discussion_key, active, created_at, updated_at) VALUES('lb_thr','bot1','oc_1','group','omt_old',?,1,1,1)`, discKey); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveLarkBinding(LarkBinding{ID: "lb_chat", BotID: "bot1", ChatID: "oc_1", ChatType: "group", DiscussionKey: discKey, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	var thrActive int
	if err := s2.db.QueryRow(`SELECT active FROM lark_bindings WHERE id='lb_thr'`).Scan(&thrActive); err != nil {
		t.Fatal(err)
	}
	if thrActive != 0 {
		t.Fatalf("legacy thread binding should be deactivated on open, got active=%d", thrActive)
	}
	b, err := s2.ActiveLarkBinding("bot1", "oc_1")
	if err != nil || b.ID != "lb_chat" {
		t.Fatalf("chat binding should remain active, got %+v err=%v", b, err)
	}
	if d, err := s2.Discussion(discKey); err != nil || d.Status != DiscussionActive {
		t.Fatalf("discussion history must be preserved, got %+v err=%v", d, err)
	}
}

func TestLarkCardThreadIDRoundTrip(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	want := LarkCard{
		Kind:          "exec",
		RefID:         "x_thread",
		BotID:         "bot1",
		ChatID:        "oc_1",
		ReplyTo:       "om_src",
		ThreadID:      "omt_1",
		CardMsgID:     "om_card_1",
		DiscussionKey: "fp/d1",
		Status:        "active",
	}
	if err := s.SaveLarkCard(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LarkCard("exec", "x_thread")
	if err != nil {
		t.Fatal(err)
	}
	if got.ReplyTo != "om_src" || got.ThreadID != "omt_1" || got.CardMsgID != "om_card_1" {
		t.Fatalf("LarkCard = %+v, want replyTo=om_src threadId=omt_1 cardMsgId=om_card_1", got)
	}
	byMsg, err := s.LarkCardByMessageID("om_card_1")
	if err != nil {
		t.Fatal(err)
	}
	if byMsg.ThreadID != "omt_1" {
		t.Fatalf("LarkCardByMessageID threadId = %q, want omt_1", byMsg.ThreadID)
	}
	// 空 card_msg_id（例如免 @ 群延迟未发卡记录）不得被 LarkCardByMessageID("") 误查命中
	deferred := LarkCard{
		Kind:          "exec",
		RefID:         "x_deferred",
		BotID:         "bot1",
		ChatID:        "oc_1",
		ReplyTo:       "om_src_2",
		CardMsgID:     "",
		DiscussionKey: "fp/d1",
		Status:        "deferred",
	}
	if err := s.SaveLarkCard(deferred); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LarkCardByMessageID(""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("LarkCardByMessageID(\"\") err = %v, want ErrNotFound", err)
	}
}

func TestLarkResultActionsNormalizeAndClaim(t *testing.T) {
	// 1. 规范化：去空白、去重、数量与长度校验
	got, err := NormalizeResultActions([]string{"  确认回填 ", "", "暂不回填", "确认回填"})
	if err != nil || len(got) != 2 || got[0] != "确认回填" || got[1] != "暂不回填" {
		t.Fatalf("NormalizeResultActions = (%v, %v)", got, err)
	}
	if _, err := NormalizeResultActions([]string{"A", "B", "C", "D"}); err == nil {
		t.Fatal("expected error for more than MaxResultActions")
	}
	if _, err := NormalizeResultActions([]string{strings.Repeat("x", MaxResultActionLen+1)}); err == nil {
		t.Fatal("expected error for overlong action label")
	}
	if _, err := NormalizeResultActions([]string{"__posse_archived__"}); err == nil {
		t.Fatal("expected error for reserved __posse_ prefix")
	}

	// 2. 持久化、原子占领防重与回滚
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	card := LarkCard{
		Kind:          "result",
		RefID:         "x_act",
		BotID:         "bot1",
		ChatID:        "oc_1",
		CardMsgID:     "om_res_1",
		DiscussionKey: "fp/d1",
		Status:        "done",
		Actions:       []string{"确认回填", "暂不回填"},
	}
	if err := s.SaveLarkCard(card); err != nil {
		t.Fatal(err)
	}
	loaded, err := s.LarkCard("result", "x_act")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Actions) != 2 || loaded.Actions[0] != "确认回填" || loaded.ActedAction != "" {
		t.Fatalf("unexpected loaded card: %+v", loaded)
	}

	claimed, cur, err := s.ClaimLarkResultAction("x_act", "确认回填")
	if err != nil || !claimed || cur.ActedAction != "确认回填" {
		t.Fatalf("first claim = (%v, %+v, %v), want true", claimed, cur, err)
	}
	claimed2, cur2, err := s.ClaimLarkResultAction("x_act", "暂不回填")
	if err != nil || claimed2 || cur2.ActedAction != "确认回填" {
		t.Fatalf("second claim = (%v, %+v, %v), want false keeping first action", claimed2, cur2, err)
	}

	// 回滚仅在匹配原 acted_action 时生效
	if err := s.ResetLarkResultAction("x_act", "错误值"); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.LarkCard("result", "x_act"); c.ActedAction != "确认回填" {
		t.Fatalf("mismatch reset should not clear acted_action, got %q", c.ActedAction)
	}
	if err := s.ResetLarkResultAction("x_act", "确认回填"); err != nil {
		t.Fatal(err)
	}
	if c, _ := s.LarkCard("result", "x_act"); c.ActedAction != "" {
		t.Fatalf("expected reset to clear acted_action, got %q", c.ActedAction)
	}
	claimed3, _, err := s.ClaimLarkResultAction("x_act", "暂不回填")
	if err != nil || !claimed3 {
		t.Fatalf("re-claim after reset failed: claimed=%v err=%v", claimed3, err)
	}
}

// TestLarkCardsLegacyMigrationWithoutActions 验证旧版 lark_cards 表无 actions/acted_action 列时 Open 自动补列并兼容读旧行。
func TestLarkCardsLegacyMigrationWithoutActions(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE lark_cards (
		kind TEXT NOT NULL,
		ref_id TEXT NOT NULL,
		bot_id TEXT NOT NULL,
		chat_id TEXT NOT NULL,
		reply_to TEXT NOT NULL DEFAULT '',
		card_msg_id TEXT NOT NULL,
		discussion_key TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL,
		PRIMARY KEY (kind, ref_id)
	);
	INSERT INTO lark_cards(kind, ref_id, bot_id, chat_id, reply_to, card_msg_id, discussion_key, status, updated_at)
	VALUES('result','x_old','bot1','oc_1','om_0','om_old','fp/d1','done',1);`)
	raw.Close()
	if err != nil {
		t.Fatal(err)
	}

	s, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open legacy db failed: %v", err)
	}
	defer s.Close()

	old, err := s.LarkCard("result", "x_old")
	if err != nil {
		t.Fatalf("LarkCard old row: %v", err)
	}
	if old.CardMsgID != "om_old" || len(old.Actions) != 0 || old.ActedAction != "" || old.CardSpec != "" {
		t.Fatalf("unexpected migrated legacy row: %+v", old)
	}

	// 验证新增的 card_spec 列可正常写入、读回与覆盖更新
	spec := `{"schema":"2.0","header":{"template":"orange"},"body":{"elements":[{"tag":"markdown","content":"ok"}]}}`
	old.Actions = []string{"确认回填"}
	old.CardSpec = spec
	if err := s.SaveLarkCard(old); err != nil {
		t.Fatalf("SaveLarkCard with card_spec failed: %v", err)
	}
	reloaded, err := s.LarkCard("result", "x_old")
	if err != nil {
		t.Fatalf("LarkCard reload failed: %v", err)
	}
	if reloaded.CardSpec != spec || len(reloaded.Actions) != 1 || reloaded.Actions[0] != "确认回填" {
		t.Fatalf("unexpected reloaded card_spec row: %+v", reloaded)
	}
}

func TestLarkBindingLastCtxMsgIDPersistence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ctx.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SaveLarkBinding(LarkBinding{
		ID:            "lb_ctx_1",
		BotID:         "bot1",
		ChatID:        "oc_grp",
		ChatType:      "group",
		DiscussionKey: "fp/d_ctx_1",
		Active:        true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateLarkBindingLastCtxMsgID("lb_ctx_1", "om_100"); err != nil {
		t.Fatal(err)
	}
	// 后续 SaveLarkBinding 若未携带 LastCtxMsgID，不应把已持久化的水位清零
	if err := s.SaveLarkBinding(LarkBinding{
		ID:            "lb_ctx_1",
		BotID:         "bot1",
		ChatID:        "oc_grp",
		ChatType:      "group",
		DiscussionKey: "fp/d_ctx_1",
		WorkspaceID:   "w2",
		Active:        true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()

	got, err := s2.ActiveLarkBinding("bot1", "oc_grp")
	if err != nil {
		t.Fatal(err)
	}
	if got.LastCtxMsgID != "om_100" || got.WorkspaceID != "w2" {
		t.Fatalf("reopened binding = %+v, want LastCtxMsgID=om_100 WorkspaceID=w2", got)
	}

	// 模拟 /new：退役旧绑定并创建新绑定后，新绑定水位应为空
	if err := s2.DeactivateLarkBinding("bot1", "oc_grp"); err != nil {
		t.Fatal(err)
	}
	if err := s2.SaveLarkBinding(LarkBinding{
		ID:            "lb_ctx_2",
		BotID:         "bot1",
		ChatID:        "oc_grp",
		ChatType:      "group",
		DiscussionKey: "fp/d_ctx_2",
		Active:        true,
	}); err != nil {
		t.Fatal(err)
	}
	fresh, err := s2.ActiveLarkBinding("bot1", "oc_grp")
	if err != nil {
		t.Fatal(err)
	}
	if fresh.ID != "lb_ctx_2" || fresh.LastCtxMsgID != "" {
		t.Fatalf("new binding after /new = %+v, want empty LastCtxMsgID", fresh)
	}
}

func TestLarkPermRequestsAndDeliveriesPersistence(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "posse.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	req := LarkPermRequest{
		PermID:          "perm_db_1",
		ExecID:          "x_db_1",
		BotID:           "lbot_1",
		OriginChatID:    "oc_triage",
		OriginChatName:  "报障排查",
		CallerOpenID:    "ou_colleague",
		Trust:           TrustExternal,
		AgentName:       "Gemini Neon",
		WSLabel:         "Works/main",
		WorkDir:         "/tmp/works",
		Tool:            "run_command",
		Summary:         "python3 fix.py",
		BlockedSegments: []string{"python3 fix.py"},
		RuleLabel:       "",
		AllowRound:      false,
		State:           "waiting",
	}
	if err := s.SaveLarkPermRequest(req); err != nil {
		t.Fatalf("SaveLarkPermRequest: %v", err)
	}
	if err := s.SaveLarkPermDelivery(LarkPermDelivery{
		PermID:         "perm_db_1",
		DeliveryChatID: "oc_approval_inbox",
		CardMsgID:      "om_card_1",
		ApproverOpenID: "ou_owner",
	}); err != nil {
		t.Fatalf("SaveLarkPermDelivery: %v", err)
	}

	got, err := s.GetLarkPermRequest("perm_db_1")
	if err != nil {
		t.Fatalf("GetLarkPermRequest: %v", err)
	}
	if got.OriginChatName != "报障排查" || got.Trust != TrustExternal || len(got.BlockedSegments) != 1 || got.BlockedSegments[0] != "python3 fix.py" {
		t.Fatalf("unexpected perm request: %+v", got)
	}

	if err := s.UpdateLarkPermRequestDecision("perm_db_1", "allow", "ou_owner", "feishu"); err != nil {
		t.Fatalf("UpdateLarkPermRequestDecision: %v", err)
	}
	got2, err := s.GetLarkPermRequest("perm_db_1")
	if err != nil || got2.State != "allow" || got2.DecidedBy != "ou_owner" || got2.DecidedSource != "feishu" {
		t.Fatalf("updated perm request = (%+v, %v)", got2, err)
	}

	deliveries, err := s.ListLarkPermDeliveries("perm_db_1")
	if err != nil || len(deliveries) != 1 || deliveries[0].DeliveryChatID != "oc_approval_inbox" || deliveries[0].CardMsgID != "om_card_1" {
		t.Fatalf("ListLarkPermDeliveries = (%+v, %v)", deliveries, err)
	}
}
