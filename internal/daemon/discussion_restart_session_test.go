package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"posse/internal/store"
)

func TestDiscussionRestartSessionClearsNativeContextWithoutArchiving(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	now := time.Now()

	mID, _, err := d.store.AddMemberOnce(store.Member{
		ID:          store.NewID("mb_"),
		Discussion:  disc.Key,
		Name:        "猎荒者 · 马克",
		Role:        "triage",
		Agent:       "antigravity",
		Model:       "gemini-4-neon",
		Effort:      "high",
		WorkspaceID: w.ID,
		Owner:       disc.Host,
		BotID:       "role_triage",
		Permission:  store.BotPermAsk,
		CreatedAt:   now,
	}, "")
	if err != nil {
		t.Fatalf("AddMemberOnce: %v", err)
	}
	m, err := d.store.Member(mID)
	if err != nil {
		t.Fatalf("Member: %v", err)
	}
	if err := d.store.UpdateMemberNativeSession(m.ID, "antigravity", "sess-old-123", "/tmp/transcript.jsonl", w.Path); err != nil {
		t.Fatalf("UpdateMemberNativeSession: %v", err)
	}
	if err := d.store.SaveLarkBinding(store.LarkBinding{
		BotID:         "lbot_1",
		ChatID:        "oc_triage",
		ChatType:      "group",
		DiscussionKey: disc.Key,
		MemberID:      m.ID,
		Active:        true,
		CreatedAt:     now,
		UpdatedAt:     now,
	}); err != nil {
		t.Fatalf("SaveLarkBinding: %v", err)
	}

	// 1. 空闲态调用 discussion.restart_session：清空原生会话锚点，不归档讨论、保留飞书绑定
	raw, _ := json.Marshal(map[string]any{"discussion": disc.Key})
	resAny, err := d.discRestartSession(context.Background(), raw)
	if err != nil {
		t.Fatalf("discRestartSession idle: %v", err)
	}
	res := resAny.(map[string]any)
	if res["restarted"] != 1 || res["stopped"] != 0 {
		t.Fatalf("unexpected restart result: %+v", res)
	}

	gotDisc, err := d.store.Discussion(disc.Key)
	if err != nil || gotDisc.Status != store.DiscussionActive {
		t.Fatalf("discussion must remain active, got %+v err=%v", gotDisc, err)
	}
	gotMember, err := d.store.Member(m.ID)
	if err != nil {
		t.Fatalf("Member: %v", err)
	}
	if gotMember.NativeSessionID != "" || gotMember.NativeTranscriptPath != "" || gotMember.NativeAgent != "" || gotMember.NativeCWD != "" {
		t.Fatalf("expected native session fields cleared, got %+v", gotMember)
	}
	if _, err := d.store.ActiveLarkBinding("lbot_1", "oc_triage"); err != nil {
		t.Fatalf("lark binding must stay active: %v", err)
	}

	// 2. 忙碌态（有排队请求）：force=false 返回忙碌错误，force=true 中止请求并清空原生上下文
	if err := d.store.UpdateMemberNativeSession(m.ID, "antigravity", "sess-busy-456", "/tmp/transcript2.jsonl", w.Path); err != nil {
		t.Fatalf("UpdateMemberNativeSession(2): %v", err)
	}
	_, exec, _, err := d.store.PostMessage(store.PostInput{
		Discussion: disc.Key,
		Body:       "排查报障",
		Target:     m.ID,
		At:         time.Now(),
	})
	if err != nil || exec == nil {
		t.Fatalf("PostMessage: exec=%v err=%v", exec, err)
	}

	rawNoForce, _ := json.Marshal(map[string]any{"discussion": disc.Key, "force": false})
	if _, err := d.discRestartSession(context.Background(), rawNoForce); err == nil {
		t.Fatal("expected busy error when force=false")
	}
	if still, _ := d.store.Member(m.ID); still.NativeSessionID != "sess-busy-456" {
		t.Fatalf("busy refusal must not clear native session, got %q", still.NativeSessionID)
	}

	rawForce, _ := json.Marshal(map[string]any{"discussion": disc.Key, "force": true})
	resForceAny, err := d.discRestartSession(context.Background(), rawForce)
	if err != nil {
		t.Fatalf("discRestartSession force: %v", err)
	}
	resForce := resForceAny.(map[string]any)
	if resForce["restarted"] != 1 || resForce["stopped"] != 1 {
		t.Fatalf("unexpected force result: %+v", resForce)
	}
	if after, _ := d.store.Member(m.ID); after.NativeSessionID != "" {
		t.Fatalf("expected native session cleared after force restart, got %q", after.NativeSessionID)
	}
	if gotDisc, _ := d.store.Discussion(disc.Key); gotDisc.Status != store.DiscussionActive {
		t.Fatalf("discussion must stay active after force restart, got %s", gotDisc.Status)
	}
	if x, err := d.store.Execution(exec.ID); err != nil || x.State != store.ExecCancelled {
		t.Fatalf("queued execution should be cancelled, got %+v err=%v", x, err)
	}

	// 3. discussion.member.restart：默认保留 native_session_id，传 fresh=true 清空
	if err := d.store.UpdateMemberNativeSession(m.ID, "antigravity", "sess-keep-789", "/tmp/transcript3.jsonl", w.Path); err != nil {
		t.Fatalf("UpdateMemberNativeSession(3): %v", err)
	}
	rawKeep, _ := json.Marshal(map[string]any{"member": m.ID})
	if _, err := d.discMemberRestart(context.Background(), rawKeep); err != nil {
		t.Fatalf("discMemberRestart keep: %v", err)
	}
	if kept, _ := d.store.Member(m.ID); kept.NativeSessionID != "sess-keep-789" {
		t.Fatalf("default member.restart must preserve native session, got %q", kept.NativeSessionID)
	}
	rawFresh, _ := json.Marshal(map[string]any{"member": m.ID, "fresh": true})
	if _, err := d.discMemberRestart(context.Background(), rawFresh); err != nil {
		t.Fatalf("discMemberRestart fresh: %v", err)
	}
	if cleared, _ := d.store.Member(m.ID); cleared.NativeSessionID != "" {
		t.Fatalf("member.restart fresh=true must clear native session, got %q", cleared.NativeSessionID)
	}

	// 4. 迁移/开发库兼容：非镜像本地讨论且 m.Owner == disc.Host，即使 store.Self() 切换也不误拒
	d.store.SetSelf("other-dev-installation-fp")
	if err := d.store.UpdateMemberNativeSession(m.ID, "antigravity", "sess-migrated-999", "/tmp/transcript4.jsonl", w.Path); err != nil {
		t.Fatalf("UpdateMemberNativeSession(4): %v", err)
	}
	rawMigrated, _ := json.Marshal(map[string]any{"discussion": disc.Key})
	if _, err := d.discRestartSession(context.Background(), rawMigrated); err != nil {
		t.Fatalf("discRestartSession migrated local host discussion: %v", err)
	}
	if cleared, _ := d.store.Member(m.ID); cleared.NativeSessionID != "" {
		t.Fatalf("expected migrated local host native session cleared, got %q", cleared.NativeSessionID)
	}
}
