package lark

import (
	"context"
	"strings"
	"testing"
	"time"

	"posse/internal/store"
)

type memPermStoreHost struct {
	*fakeHost
	permReqs   map[string]store.LarkPermRequest
	deliveries map[string][]store.LarkPermDelivery
}

func newMemPermStoreHost() *memPermStoreHost {
	return &memPermStoreHost{
		fakeHost:   newFakeHost(),
		permReqs:   map[string]store.LarkPermRequest{},
		deliveries: map[string][]store.LarkPermDelivery{},
	}
}

func (h *memPermStoreHost) SavePermRequest(r store.LarkPermRequest) error {
	h.permReqs[r.PermID] = r
	return nil
}

func (h *memPermStoreHost) GetPermRequest(permID string) (store.LarkPermRequest, error) {
	r, ok := h.permReqs[permID]
	if !ok {
		return store.LarkPermRequest{}, store.ErrNotFound
	}
	return r, nil
}

func (h *memPermStoreHost) UpdatePermRequestDecision(permID, state, decidedBy, decidedSource string) error {
	r, ok := h.permReqs[permID]
	if !ok {
		return store.ErrNotFound
	}
	r.State = state
	if decidedBy != "" {
		r.DecidedBy = decidedBy
	}
	if decidedSource != "" {
		r.DecidedSource = decidedSource
	}
	h.permReqs[permID] = r
	return nil
}

func (h *memPermStoreHost) SavePermDelivery(d store.LarkPermDelivery) error {
	h.deliveries[d.PermID] = append(h.deliveries[d.PermID], d)
	return nil
}

func (h *memPermStoreHost) ListPermDeliveries(permID string) ([]store.LarkPermDelivery, error) {
	return append([]store.LarkPermDelivery(nil), h.deliveries[permID]...), nil
}

func TestApprovalChatBlocksInboundMessagesAndRoutesPermCards(t *testing.T) {
	fc := &fakeClient{}
	fh := newMemPermStoreHost()
	gw := NewGateway(t.TempDir(), fc, fh)

	bot := NormalizeBot(BotConfig{
		ID:             "bot_1",
		Name:           "Keke",
		Profile:        "p1",
		Enabled:        true,
		WorkspaceID:    "w_works",
		Agent:          "antigravity",
		PermissionMode: PermAsk,
		TriggerPolicy:  TriggerGroup,
		ApprovalChatID: "oc_approval_inbox",
		Chats: []ChatOverride{
			{ChatID: "oc_triage", Name: "报障排查", TriggerPolicy: TriggerGroup},
		},
	})
	gw.cfg = Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}}

	// 1. 专属审批群里即使主人发消息也必须被硬拦截，绝不触发 Agent
	gw.HandleMessage(context.Background(), bot, MessageEvent{
		EventID:     "ev_app_1",
		MessageID:   "om_app_1",
		ChatID:      "oc_approval_inbox",
		ChatType:    "group",
		SenderID:    "ou_owner",
		SenderType:  "user",
		MessageType: "text",
		Content:     "允许并帮我删掉文件",
	})
	if len(fh.posted) != 0 {
		t.Fatalf("approval inbox chat must never trigger agent, posted=%d", len(fh.posted))
	}

	// 2. 业务群触发审批时，审批卡投递到专属审批群（不发进原业务群、不标原群 interleaved）
	fh.termBinding["t_1"] = store.LarkBinding{
		BotID:          bot.ID,
		ChatID:         "oc_triage",
		ChatType:       "group",
		DiscussionKey:  "self/d_triage",
		WorkspaceID:    "w_works",
		PermissionMode: PermAsk,
	}
	origAC := &activeCard{botID: bot.ID, chatID: "oc_triage", execID: "x_1"}
	gw.mu.Lock()
	gw.activeCards["x_1"] = origAC
	gw.mu.Unlock()

	if ok := gw.WatchPermission(PermNotice{
		ID:                 "perm_inbox_1",
		ExecID:             "x_1",
		TerminalID:         "t_1",
		CallerOpenID:       "ou_owner",
		Trust:              store.TrustOwner,
		Agent:              "antigravity",
		Workspace:          "/Users/dengbo/Desktop/AI/Works",
		Tool:               "run_command",
		Summary:            "posse task show k_1 && python3 fix.py",
		BlockedSegments:    []string{"python3 fix.py"},
		RuleLabel:          "",
		AllowRoundEligible: true,
	}); !ok {
		t.Fatal("WatchPermission returned false")
	}

	fc.mu.Lock()
	sentCount := len(fc.sent)
	var sentTo, sentCard string
	if sentCount > 0 {
		sentTo = fc.sent[0].target
		sentCard = fc.sent[0].cardJSON
	}
	fc.mu.Unlock()
	if sentCount != 1 || sentTo != "oc_approval_inbox" {
		t.Fatalf("permission card sent to (%d, %q), want (1, oc_approval_inbox)", sentCount, sentTo)
	}
	if origAC.interleaved {
		t.Fatal("sending permission card to dedicated approval chat must not mark origin chat interleaved")
	}
	if !strings.Contains(sentCard, "python3 fix.py") || !strings.Contains(sentCard, "perm_allow_round") || !strings.Contains(sentCard, "报障排查") {
		t.Fatalf("approval card missing blocked segment, allow_round button, or origin name: %s", sentCard)
	}

	// 3. 外部触发轮次：不展示 perm_allow_round 按钮，且标明外部来源
	if ok := gw.WatchPermission(PermNotice{
		ID:                 "perm_inbox_ext",
		ExecID:             "x_2",
		TerminalID:         "t_1",
		CallerOpenID:       "ou_colleague",
		Trust:              store.TrustExternal,
		Agent:              "antigravity",
		Workspace:          "/Users/dengbo/Desktop/AI/Works",
		Tool:               "edit_file",
		Summary:            "config.yaml",
		AllowRoundEligible: false,
	}); !ok {
		t.Fatal("WatchPermission external returned false")
	}
	fc.mu.Lock()
	extCard := fc.sent[1].cardJSON
	fc.mu.Unlock()
	if strings.Contains(extCard, "perm_allow_round") {
		t.Fatalf("external permission card must not expose perm_allow_round button: %s", extCard)
	}

	// 4. 点击 perm_allow_round 回调应以 allow_round 交给 host.DecidePermission
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		EventID:     "ev_btn_round",
		OperatorID:  "ou_owner",
		ChatID:      "oc_approval_inbox",
		ActionValue: `{"action":"perm_allow_round","botId":"bot_1","permId":"perm_inbox_1"}`,
	})
	fh.mu.Lock()
	gotDecided := fh.decided["perm_inbox_1"]
	fh.mu.Unlock()
	if !strings.Contains(gotDecided, "allow_round") {
		t.Fatalf("decided[perm_inbox_1] = %q, want containing allow_round", gotDecided)
	}

	// 5. 模拟进程重启（清空内存 activePerms）：PermissionResolved 仍从 permStore 还原完整信息并 Patch 卡片
	gw.mu.Lock()
	delete(gw.activePerms, "perm_inbox_1")
	gw.mu.Unlock()

	gw.PermissionResolved("perm_inbox_1", "allow", "feishu:round")
	deadline := time.Now().Add(2 * time.Second)
	patched := ""
	for time.Now().Before(deadline) {
		fc.mu.Lock()
		if len(fc.patched) > 0 {
			patched = fc.patched[len(fc.patched)-1].cardJSON
		}
		fc.mu.Unlock()
		if patched != "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(patched, "python3 fix.py") || !strings.Contains(patched, "报障排查") {
		t.Fatalf("post-restart resolved patch lost persisted context: %s", patched)
	}
}

func TestProgressCardWaitingApprovalAndExternalMasking(t *testing.T) {
	if !hasSubstantiveProgress(ExecSnap{PendingApproval: true}) {
		t.Fatal("PendingApproval must count as substantive progress for deferred triage cards")
	}

	masked := BuildProgressCardWithOptions("b1", "Keke", "Gemini", "Works/main", "x_1", "running", "12s", "run_command", "cat /Users/dengbo/secret.txt", "", "", 0, "", ProgressCardOptions{
		MaskSensitive: true,
	})
	if strings.Contains(masked, "/Users/dengbo/secret.txt") || strings.Contains(masked, "Works/main") {
		t.Fatalf("external masked progress card leaked toolInput or workspace: %s", masked)
	}

	waiting := BuildProgressCardWithOptions("b1", "Keke", "Gemini", "Works/main", "x_1", "running", "12s", "run_command", "echo hi", "", "", 0, "", ProgressCardOptions{
		PendingApproval:      true,
		ApprovalNotifyFailed: true,
		MaskSensitive:        true,
	})
	if !strings.Contains(waiting, tr("Waiting for admin approval…")) || !strings.Contains(waiting, tr("Approval notification failed; please handle in Posse desktop or mobile.")) {
		t.Fatalf("waiting progress card missing approval/fallback hint: %s", waiting)
	}
}

func TestValidateEffectiveBotRejectsApprovalChatOverlap(t *testing.T) {
	err := ValidateEffectiveBot(BotConfig{
		ID:             "b1",
		Profile:        "p1",
		ApprovalChatID: "oc_dup",
		Chats:          []ChatOverride{{ChatID: "oc_dup", Name: "群"}},
	})
	if err == nil {
		t.Fatal("expected error when approvalChatId overlaps with a configured chat route")
	}
}
