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
	if err := s.DeactivateLarkBinding("bot1", "oc_1", ""); err != nil {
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
