package lark

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/store"
)

type quotaHost struct {
	*fakeHost
	quotaErr   error
	quotaCalls int
}

func (h *quotaHost) CheckAndRecordExternalQuota(botID, callerOpenID string, maxConcurrent, rateLimitPerHour int) error {
	h.quotaCalls++
	return h.quotaErr
}

func TestEffectiveForP2PIsolatesOwnerAndExternalDM(t *testing.T) {
	bot := NormalizeBot(BotConfig{
		ID:            "b1",
		Profile:       "p1",
		DiscussionKey: "shared/disc_should_not_leak",
		OwnerDM: &OwnerDMConfig{
			TargetBotID: "role_owner",
			WorkspaceID: "w_owner",
		},
		ExternalDM: &ExternalDMConfig{
			Policy:           ExternalDMAllowlist,
			AllowedUsers:     []string{"ou_alice"},
			TargetBotID:      "role_ext",
			WorkspaceID:      "w_ext",
			MaxPermission:    PermReadOnly,
			MaxConcurrent:    1,
			RateLimitPerHour: 5,
		},
	})

	// 主人命中 ownerDm
	effOwner, ok, isExt := bot.EffectiveForP2P("ou_owner", "ou_owner")
	if !ok || isExt || effOwner.TargetBotID != "role_owner" || effOwner.WorkspaceID != "w_owner" {
		t.Fatalf("owner p2p = (%+v, ok=%v, isExt=%v)", effOwner, ok, isExt)
	}

	// 白名单同事命中 externalDm：独立角色/工作区、清空固定讨论、权限上限 readonly
	effAlice, ok, isExt := bot.EffectiveForP2P("ou_alice", "ou_owner")
	if !ok || !isExt || effAlice.TargetBotID != "role_ext" || effAlice.WorkspaceID != "w_ext" || effAlice.DiscussionKey != "" || effAlice.EffectiveMaxPerm != PermReadOnly {
		t.Fatalf("alice external p2p = (%+v, ok=%v, isExt=%v)", effAlice, ok, isExt)
	}

	// 非白名单同事直接拒绝
	if _, ok, _ := bot.EffectiveForP2P("ou_bob", "ou_owner"); ok {
		t.Fatal("non-allowlisted colleague must be denied in externalDm")
	}
}

func TestGatewayExternalDMQuotaLimitRepliesNoticeAndBlocksDispatch(t *testing.T) {
	fc := &fakeClient{}
	fh := &quotaHost{
		fakeHost: newFakeHost(),
		quotaErr: errors.New("external DM hourly rate limit reached (2/2)"),
	}
	gw := NewGateway(t.TempDir(), fc, fh)
	bot := NormalizeBot(BotConfig{
		ID:      "b1",
		Name:    "Keke",
		Profile: "p1",
		Enabled: true,
		OwnerDM: &OwnerDMConfig{TargetBotID: "role_owner", WorkspaceID: "w_owner"},
		ExternalDM: &ExternalDMConfig{
			Policy:           ExternalDMAllowlist,
			AllowedUsers:     []string{"ou_alice"},
			TargetBotID:      "role_ext",
			WorkspaceID:      "w_ext",
			MaxPermission:    PermReadOnly,
			MaxConcurrent:    1,
			RateLimitPerHour: 2,
		},
	})
	gw.cfg = Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}}

	gw.HandleMessage(context.Background(), bot, MessageEvent{
		EventID:     "ev_ext_q1",
		MessageID:   "om_ext_q1",
		ChatID:      "oc_alice_dm",
		ChatType:    "p2p",
		SenderID:    "ou_alice",
		SenderType:  "user",
		MessageType: "text",
		Content:     "查一下日志",
	})

	if fh.quotaCalls != 1 {
		t.Fatalf("quotaCalls = %d, want 1", fh.quotaCalls)
	}
	if len(fh.posted) != 0 {
		t.Fatalf("quota exceeded must not dispatch message, posted=%d", len(fh.posted))
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if len(fc.sent) == 0 || !strings.Contains(fc.sent[0].cardJSON, "rate limit") {
		t.Fatalf("expected rate-limit notice card, got %+v", fc.sent)
	}
}

type captureEnsureHost struct {
	*fakeHost
	mu       sync.Mutex
	ensured  []BotConfig
	permReqs map[string]store.LarkPermRequest
}

func (h *captureEnsureHost) EnsureDiscussion(bot BotConfig, chatID, chatType, titleHint string, isOwner bool) (store.LarkBinding, error) {
	h.mu.Lock()
	h.ensured = append(h.ensured, bot)
	h.mu.Unlock()
	return h.fakeHost.EnsureDiscussion(bot, chatID, chatType, titleHint, isOwner)
}

func (h *captureEnsureHost) SavePermRequest(r store.LarkPermRequest) error {
	h.mu.Lock()
	if h.permReqs == nil {
		h.permReqs = map[string]store.LarkPermRequest{}
	}
	h.permReqs[r.PermID] = r
	h.mu.Unlock()
	return nil
}

func (h *captureEnsureHost) GetPermRequest(permID string) (store.LarkPermRequest, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.permReqs[permID]
	if !ok {
		return store.LarkPermRequest{}, store.ErrNotFound
	}
	return r, nil
}

func (h *captureEnsureHost) UpdatePermRequestDecision(permID, state, decidedBy, decidedSource string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if r, ok := h.permReqs[permID]; ok {
		r.State = state
		r.DecidedBy = decidedBy
		r.DecidedSource = decidedSource
		h.permReqs[permID] = r
	}
	return nil
}

func (h *captureEnsureHost) SavePermDelivery(store.LarkPermDelivery) error { return nil }
func (h *captureEnsureHost) ListPermDeliveries(string) ([]store.LarkPermDelivery, error) {
	return nil, nil
}

func TestDebouncedExternalDMRoutesViaExternalDMNotOwner(t *testing.T) {
	for _, tc := range []struct {
		name          string
		triggerPolicy string
	}{
		{name: "trigger_self_does_not_drop_external_dm", triggerPolicy: TriggerSelf},
		{name: "trigger_group_does_not_escalate_to_owner_role", triggerPolicy: TriggerGroup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := &fakeClient{}
			fh := &captureEnsureHost{fakeHost: newFakeHost()}
			gw := NewGateway(t.TempDir(), fc, fh)
			gw.debounceWindow = 15 * time.Millisecond
			gw.parentCtx = context.Background()

			bot := NormalizeBot(BotConfig{
				ID:            "b1",
				Name:          "Keke",
				Profile:       "p1",
				Enabled:       true,
				TriggerPolicy: tc.triggerPolicy,
				OwnerDM:       &OwnerDMConfig{TargetBotID: "role_owner_skip", WorkspaceID: "w_owner"},
				ExternalDM: &ExternalDMConfig{
					Policy:        ExternalDMAllowlist,
					AllowedUsers:  []string{"ou_alice"},
					TargetBotID:   "role_ext_ro",
					WorkspaceID:   "w_ext",
					MaxPermission: PermReadOnly,
				},
			})
			gw.cfg = Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}}

			gw.HandleMessage(context.Background(), bot, MessageEvent{
				EventID:     "ev_deb_" + tc.name,
				MessageID:   "om_deb_" + tc.name,
				ChatID:      "oc_alice_dm",
				ChatType:    "p2p",
				SenderID:    "ou_alice",
				SenderType:  "user",
				MessageType: "text",
				Content:     "查一下日志",
			})

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				fh.mu.Lock()
				n := len(fh.ensured)
				fh.mu.Unlock()
				if n > 0 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			fh.mu.Lock()
			defer fh.mu.Unlock()
			if len(fh.ensured) != 1 {
				t.Fatalf("expected debounced external DM to dispatch once, got %d", len(fh.ensured))
			}
			got := fh.ensured[0]
			if got.TargetBotID != "role_ext_ro" || got.WorkspaceID != "w_ext" || got.EffectiveMaxPerm != PermReadOnly {
				t.Fatalf("debounced external DM escalated/mismatched bot: TargetBotID=%q WorkspaceID=%q MaxPerm=%q",
					got.TargetBotID, got.WorkspaceID, got.EffectiveMaxPerm)
			}
		})
	}
}

func TestValidateEffectiveBotRejectsAskExternalDMWithoutApprovalChatAndOwnerDMTarget(t *testing.T) {
	askNoInbox := BotConfig{
		ID:      "b1",
		Profile: "p1",
		OwnerDM: &OwnerDMConfig{TargetBotID: "r_own", WorkspaceID: "w_own"},
		ExternalDM: &ExternalDMConfig{
			Policy:        ExternalDMAllowlist,
			AllowedUsers:  []string{"ou_alice"},
			TargetBotID:   "r_ext",
			WorkspaceID:   "w_ext",
			MaxPermission: PermAsk,
		},
	}
	if err := ValidateEffectiveBot(askNoInbox); err == nil {
		t.Fatal("expected ValidateEffectiveBot to reject externalDm maxPermission=ask without approvalChatId")
	}

	ownerDMTarget := BotConfig{
		ID:       "b1",
		Profile:  "p1",
		Approval: &ApprovalConfig{Target: ApprovalTargetOwnerDM},
	}
	if err := ValidateEffectiveBot(ownerDMTarget); err == nil {
		t.Fatal("expected ValidateEffectiveBot to reject unsupported approval.target=owner_dm")
	}
}

func TestExternalExecResultCardHidesWorkspaceAndRecordsPermDecidedBy(t *testing.T) {
	fc := &fakeClient{}
	fh := &captureEnsureHost{fakeHost: newFakeHost()}
	fh.bindings["b1/oc_alice_dm"] = store.LarkBinding{
		ID: "lb_1", BotID: "b1", ChatID: "oc_alice_dm", ChatType: "p2p",
		DiscussionKey: "disc_alice", MemberID: "m_1", WorkspaceID: "w_secret",
		Agent: "claude", PermissionMode: PermAsk, Active: true, IsOwner: false,
	}
	fh.termBinding["t_alice"] = fh.bindings["b1/oc_alice_dm"]
	fh.execSnaps["x_ext_1"] = ExecSnap{
		ID: "x_ext_1", Discussion: "disc_alice", Agent: "claude",
		Workspace: "SecretRepo/main", IsExternal: true, State: "done",
	}

	gw := NewGateway(t.TempDir(), fc, fh)
	bot := NormalizeBot(BotConfig{
		ID:             "b1",
		Name:           "Keke",
		Profile:        "p1",
		Enabled:        true,
		ApprovalChatID: "oc_approval_inbox",
	})
	gw.cfg = Config{OwnerOpenID: "ou_owner", Bots: []BotConfig{bot}}

	// 1. 外部单聊审批卡来源显示外部单聊 + 发起人，且主人点击审批后持久化 decided_by
	if ok := gw.WatchPermission(PermNotice{
		ID: "perm_ext_1", TerminalID: "t_alice", ExecID: "x_ext_1",
		CallerOpenID: "ou_alice", Trust: store.TrustExternal,
		Agent: "claude", Tool: "Bash", Summary: "go test ./...",
	}); !ok {
		t.Fatal("WatchPermission returned false")
	}
	fc.mu.Lock()
	if len(fc.sent) == 0 || !strings.Contains(fc.sent[0].cardJSON, "ou_alice") {
		t.Fatalf("external DM approval card should show caller open_id, got %+v", fc.sent)
	}
	fc.mu.Unlock()

	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		OperatorID:  "ou_owner",
		ChatID:      "oc_approval_inbox",
		ActionValue: `{"action":"perm_allow","botId":"b1","permId":"perm_ext_1"}`,
	})
	gw.PermissionResolved("perm_ext_1", "allow", "feishu")
	pr, err := fh.GetPermRequest("perm_ext_1")
	if err != nil || pr.DecidedBy != "ou_owner" {
		t.Fatalf("expected decided_by=ou_owner, got %+v err=%v", pr, err)
	}

	// 2. 外部轮次结果卡隐藏工作区名称 SecretRepo/main
	gw.OnExecFinishedWithCard("disc_alice", "x_ext_1", "done", "all good", "")
	fc.mu.Lock()
	defer fc.mu.Unlock()
	last := fc.sent[len(fc.sent)-1]
	if strings.Contains(last.cardJSON, "SecretRepo/main") {
		t.Fatalf("external result card leaked workspace name: %s", last.cardJSON)
	}
}
