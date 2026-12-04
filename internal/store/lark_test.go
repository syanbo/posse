package store

import (
	"path/filepath"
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
}
