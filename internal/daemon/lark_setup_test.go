package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"posse/internal/lark"
	"posse/internal/rpc"
	"posse/internal/store"
)

type fakeSetupLarkClient struct {
	profiles       []lark.ProfileInfo
	ownerByProfile map[string]string
	importCalled   []lark.ImportProfileParams
	authStartRes   lark.AuthStartResult
	authCompleteFn func(ctx context.Context, profile, deviceCode string) (lark.AuthCompleteResult, error)
	userMembersErr error
	userRecentMsgs []lark.FetchedMessage
	botInfoCalled  int
	botMembersCall int
}

func (f *fakeSetupLarkClient) Profiles(context.Context) ([]lark.ProfileInfo, error) {
	return f.profiles, nil
}
func (f *fakeSetupLarkClient) OwnerOpenID(_ context.Context, profile string) (string, error) {
	if f.ownerByProfile != nil {
		return f.ownerByProfile[profile], nil
	}
	return "", nil
}
func (f *fakeSetupLarkClient) Consume(ctx context.Context, _, _ string, _ func(), _ func([]byte)) error {
	<-ctx.Done()
	return nil
}
func (f *fakeSetupLarkClient) SendCard(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (f *fakeSetupLarkClient) ReplyCard(context.Context, string, string, bool, string) (string, error) {
	return "", nil
}
func (f *fakeSetupLarkClient) ReplyText(context.Context, string, string, bool, string) (string, error) {
	return "", nil
}
func (f *fakeSetupLarkClient) PatchCard(context.Context, string, string, string) error { return nil }
func (f *fakeSetupLarkClient) SendFile(context.Context, string, string, string) error  { return nil }
func (f *fakeSetupLarkClient) DownloadResource(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}
func (f *fakeSetupLarkClient) BotIdentity(context.Context, string) (lark.BotIdentity, error) {
	f.botInfoCalled++
	return lark.BotIdentity{}, errors.New("bot identity must not be called in user mode")
}
func (f *fakeSetupLarkClient) ListChatMembers(context.Context, string, string) ([]lark.ChatSender, error) {
	f.botMembersCall++
	return nil, errors.New("bot members must not be called in user mode")
}
func (f *fakeSetupLarkClient) ListUserChats(context.Context, string) (lark.ChatListResult, error) {
	return lark.ChatListResult{}, nil
}
func (f *fakeSetupLarkClient) ListChatMessagesAsUser(context.Context, string, string, time.Time, int) ([]lark.FetchedMessage, bool, error) {
	return nil, false, nil
}
func (f *fakeSetupLarkClient) ListRecentMessagesAsUser(context.Context, string, string, int) ([]lark.FetchedMessage, error) {
	return f.userRecentMsgs, nil
}
func (f *fakeSetupLarkClient) ListChatMembersAsUser(context.Context, string, string) ([]lark.ChatSender, error) {
	if f.userMembersErr != nil {
		return nil, f.userMembersErr
	}
	return nil, nil
}
func (f *fakeSetupLarkClient) GetMessageAsUser(context.Context, string, string, string) (lark.FetchedMessage, error) {
	return lark.FetchedMessage{}, nil
}
func (f *fakeSetupLarkClient) DownloadResourceAsUser(context.Context, string, string, string, string, string) (string, error) {
	return "", nil
}
func (f *fakeSetupLarkClient) ReplyTextAsUser(context.Context, string, string, bool, string) (string, error) {
	return "", nil
}
func (f *fakeSetupLarkClient) SendTextAsUser(context.Context, string, string, string) (string, error) {
	return "", nil
}
func (f *fakeSetupLarkClient) AddReactionAsUser(context.Context, string, string, string) error {
	return nil
}

// SetupClient implementation
func (f *fakeSetupLarkClient) InspectCLI(context.Context) (string, string, bool) {
	return "/usr/local/bin/lark-cli", "lark-cli version 1.0.102", true
}
func (f *fakeSetupLarkClient) AppUserScopes(context.Context, string) ([]string, error) {
	return append([]string(nil), lark.RequiredUserScopes...), nil
}
func (f *fakeSetupLarkClient) CheckUserScopes(context.Context, string, []string) ([]string, []string, error) {
	return append([]string(nil), lark.RequiredUserScopes...), nil, nil
}
func (f *fakeSetupLarkClient) ImportProfile(_ context.Context, p lark.ImportProfileParams) (lark.ImportProfileResult, error) {
	f.importCalled = append(f.importCalled, p)
	return lark.ImportProfileResult{
		ProfileName:   p.ProfileName,
		AppID:         p.AppID,
		Brand:         "feishu",
		StrictApplied: p.StrictProfileUser,
	}, nil
}
func (f *fakeSetupLarkClient) StartUserAuth(_ context.Context, profile string, _ []string) (lark.AuthStartResult, error) {
	res := f.authStartRes
	res.Profile = profile
	return res, nil
}
func (f *fakeSetupLarkClient) CompleteUserAuth(ctx context.Context, profile, deviceCode string) (lark.AuthCompleteResult, error) {
	if f.authCompleteFn != nil {
		return f.authCompleteFn(ctx, profile, deviceCode)
	}
	return lark.AuthCompleteResult{
		OK:                 true,
		Profile:            profile,
		OwnerOpenID:        "ou_ash_resolved",
		RefreshTokenIssued: true,
		GrantedScopes:      append([]string(nil), lark.RequiredUserScopes...),
	}, nil
}

func TestValidateEffectiveLarkBotBlocksCodexExternalReadOnlyAndAuto(t *testing.T) {
	d, _ := newTestDaemon(t)
	fc := &fakeSetupLarkClient{ownerByProfile: map[string]string{"ash": "ou_ash", "keke": "ou_keke"}}
	d.lark.client = fc

	codexRO, err := d.store.SaveBot(store.Bot{Name: "Codex RO", Agent: "codex", Permission: store.BotPermReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	codexAskHost, err := d.store.SaveBot(store.Bot{Name: "Codex Ask Host", Agent: "codex", Permission: store.BotPermAsk})
	if err != nil {
		t.Fatal(err)
	}
	codexAskWS, err := d.store.SaveBot(store.Bot{Name: "Codex Ask WS", Agent: "codex", Permission: store.BotPermAsk, Sandbox: lark.SandboxWorkspace})
	if err != nil {
		t.Fatal(err)
	}
	codexSkip, err := d.store.SaveBot(store.Bot{Name: "Codex Skip", Agent: "codex", Permission: store.BotPermSkip, Sandbox: lark.SandboxWorkspace})
	if err != nil {
		t.Fatal(err)
	}
	claudeRO, err := d.store.SaveBot(store.Bot{Name: "Claude RO", Agent: "claude", Permission: store.BotPermReadOnly})
	if err != nil {
		t.Fatal(err)
	}

	saveBot := func(bot lark.BotConfig) error {
		raw, _ := json.Marshal(map[string]any{"bot": bot})
		_, err := d.larkBotSave(context.Background(), raw)
		return err
	}

	// 1. User 模式 + Codex readonly -> 拒绝
	if err := saveBot(lark.BotConfig{
		ID:           "lbot_u1",
		Profile:      "ash",
		IdentityMode: lark.IdentityUser,
		Chats: []lark.ChatOverride{{
			ChatID:      "oc_u1",
			Name:        "FE",
			TargetBotID: codexRO.ID,
		}},
	}); err == nil || !strings.Contains(err.Error(), "codex does not support external read-only mode") {
		t.Fatalf("expected codex external readonly rejection, got %v", err)
	}

	// 2. User 模式 + Codex ask (host 沙箱) -> 拒绝（P0-2）
	if err := saveBot(lark.BotConfig{
		ID:           "lbot_u2_host",
		Profile:      "ash",
		IdentityMode: lark.IdentityUser,
		Chats: []lark.ChatOverride{{
			ChatID:       "oc_u2_host",
			Name:         "FE",
			TargetBotID:  codexAskHost.ID,
			OutboundMode: lark.OutboundDraft,
		}},
	}); err == nil || !strings.Contains(err.Error(), "require ask permission with workspace sandbox") {
		t.Fatalf("expected codex host sandbox rejection, got %v", err)
	}

	// 3. User 模式 + Codex skip -> 拒绝（P0-2）
	if err := saveBot(lark.BotConfig{
		ID:           "lbot_u2_skip",
		Profile:      "ash",
		IdentityMode: lark.IdentityUser,
		Chats: []lark.ChatOverride{{
			ChatID:       "oc_u2_skip",
			Name:         "FE",
			TargetBotID:  codexSkip.ID,
			OutboundMode: lark.OutboundDraft,
		}},
	}); err == nil || !strings.Contains(err.Error(), "require ask permission with workspace sandbox") {
		t.Fatalf("expected codex skip rejection, got %v", err)
	}

	// 4. User 模式 + Codex ask+workspace + auto 出站 -> 拒绝
	if err := saveBot(lark.BotConfig{
		ID:           "lbot_u2",
		Profile:      "ash",
		IdentityMode: lark.IdentityUser,
		Chats: []lark.ChatOverride{{
			ChatID:       "oc_u2",
			Name:         "FE",
			TargetBotID:  codexAskWS.ID,
			OutboundMode: lark.OutboundAuto,
		}},
	}); err == nil || !strings.Contains(err.Error(), "require draft outbound mode") {
		t.Fatalf("expected codex auto outbound rejection, got %v", err)
	}

	// 5. User 模式 + Codex ask+workspace + draft 出站 -> 放行
	if err := saveBot(lark.BotConfig{
		ID:           "lbot_u3",
		Profile:      "ash",
		IdentityMode: lark.IdentityUser,
		Chats: []lark.ChatOverride{{
			ChatID:       "oc_u3",
			Name:         "FE",
			TargetBotID:  codexAskWS.ID,
			OutboundMode: lark.OutboundDraft,
		}},
	}); err != nil {
		t.Fatalf("expected codex ask+workspace+draft user route to succeed, got %v", err)
	}

	// 6. 经 bot.save 修改已绑定的全局角色企图绕过 validateEffectiveLarkBot -> 拒绝（P0-2）
	editRoleRaw, _ := json.Marshal(map[string]any{
		"id":         codexAskWS.ID,
		"name":       codexAskWS.Name,
		"agent":      "codex",
		"permission": store.BotPermReadOnly,
	})
	if _, err := d.botSave(context.Background(), editRoleRaw); err == nil || !strings.Contains(err.Error(), "codex does not support external read-only mode") {
		t.Fatalf("expected bot.save bypass attempt to be rejected, got %v", err)
	}

	// 7. User 模式 + Claude readonly + draft -> 放行
	if err := saveBot(lark.BotConfig{
		ID:           "lbot_u4",
		Profile:      "ash",
		IdentityMode: lark.IdentityUser,
		Chats: []lark.ChatOverride{{
			ChatID:       "oc_u4",
			Name:         "FE",
			TargetBotID:  claudeRO.ID,
			OutboundMode: lark.OutboundDraft,
		}},
	}); err != nil {
		t.Fatalf("expected claude readonly user route to succeed, got %v", err)
	}

	// 5. Bot 模式非 self 群（TriggerGroup）+ Codex readonly -> 拒绝
	if err := saveBot(lark.BotConfig{
		ID:      "lbot_b1",
		Profile: "keke",
		Chats: []lark.ChatOverride{{
			ChatID:        "oc_b1",
			Name:          "Public",
			TargetBotID:   codexRO.ID,
			TriggerPolicy: lark.TriggerGroup,
		}},
	}); err == nil || !strings.Contains(err.Error(), "codex does not support external read-only mode") {
		t.Fatalf("expected bot non-self group codex readonly rejection, got %v", err)
	}

	// 6. Bot 模式仅主人群（TriggerSelf）+ Codex readonly -> 放行
	if err := saveBot(lark.BotConfig{
		ID:      "lbot_b2",
		Profile: "keke",
		Chats: []lark.ChatOverride{{
			ChatID:        "oc_b2",
			Name:          "OwnerOnly",
			TargetBotID:   codexRO.ID,
			TriggerPolicy: lark.TriggerSelf,
		}},
	}); err != nil {
		t.Fatalf("expected owner-only bot group with codex readonly to succeed, got %v", err)
	}
}

func TestLarkBotSavePreservesPerConnectionOwnerOpenID(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.lark.client = &fakeSetupLarkClient{
		ownerByProfile: map[string]string{
			"keke": "ou_keke_owner",
			"ash":  "ou_ash_owner",
		},
	}

	// 先保存 Bot 连接：写全局 owner 和 bot 自身 owner
	raw1, _ := json.Marshal(map[string]any{
		"ownerOpenId": "ou_keke_owner",
		"bot": lark.BotConfig{
			ID:      "lbot_keke",
			Profile: "keke",
			Enabled: true,
		},
	})
	if _, err := d.larkBotSave(context.Background(), raw1); err != nil {
		t.Fatalf("save keke bot: %v", err)
	}

	// 再保存共享 User 连接（即使前端带上全局 owner 也不应覆盖全局或污染 ash 自己的命名空间 owner）
	raw2, _ := json.Marshal(map[string]any{
		"ownerOpenId": "ou_should_not_override_global",
		"bot": lark.BotConfig{
			ID:           "lbot_ash",
			Profile:      "ash",
			IdentityMode: lark.IdentityUser,
			Enabled:      true,
		},
	})
	if _, err := d.larkBotSave(context.Background(), raw2); err != nil {
		t.Fatalf("save ash bot: %v", err)
	}

	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OwnerOpenID != "ou_keke_owner" {
		t.Fatalf("global OwnerOpenID = %q, want ou_keke_owner", cfg.OwnerOpenID)
	}
	byID := map[string]lark.BotConfig{}
	for _, b := range cfg.Bots {
		byID[b.ID] = b
	}
	if byID["lbot_keke"].OwnerOpenID != "ou_keke_owner" {
		t.Fatalf("keke OwnerOpenID = %q, want ou_keke_owner", byID["lbot_keke"].OwnerOpenID)
	}
	if byID["lbot_ash"].OwnerOpenID != "ou_ash_owner" {
		t.Fatalf("ash OwnerOpenID = %q, want ou_ash_owner", byID["lbot_ash"].OwnerOpenID)
	}
}

func TestLarkBotChatSendersUserModeNeverFallsBackToBot(t *testing.T) {
	d, _ := newTestDaemon(t)
	fc := &fakeSetupLarkClient{
		ownerByProfile: map[string]string{"ash": "ou_me"},
		userMembersErr: errors.New("missing im:chat.members:read"),
		userRecentMsgs: []lark.FetchedMessage{
			{Sender: lark.FetchedSender{ID: "ou_me", Name: "Me", SenderType: "user"}},
			{Sender: lark.FetchedSender{ID: "ou_peer", Name: "Peer", SenderType: "user"}},
		},
	}
	d.lark.client = fc
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		Bots: []lark.BotConfig{{
			ID:           "lbot_ash",
			Profile:      "ash",
			IdentityMode: lark.IdentityUser,
			OwnerOpenID:  "ou_me",
		}},
	}); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(map[string]any{"botId": "lbot_ash", "chatId": "oc_group_1"})
	resAny, err := d.larkBotChatSenders(context.Background(), raw)
	if err != nil {
		t.Fatalf("larkBotChatSenders user mode: %v", err)
	}
	if fc.botInfoCalled != 0 || fc.botMembersCall != 0 {
		t.Fatalf("user mode must not call bot APIs: botInfo=%d botMembers=%d", fc.botInfoCalled, fc.botMembersCall)
	}
	res := resAny.(lark.ChatSendersResult)
	if len(res.Senders) != 1 || res.Senders[0].ID != "ou_peer" {
		t.Fatalf("expected only non-self peer sender, got %+v", res.Senders)
	}
}

func TestLarkSetupRPCsAndAuthStreamAndSecurityGates(t *testing.T) {
	d, w := newTestDaemon(t)
	fc := &fakeSetupLarkClient{
		profiles: []lark.ProfileInfo{
			{Name: "ash", AppID: "cli_ash_1", Brand: "feishu", Active: true, User: "Peng"},
		},
		ownerByProfile: map[string]string{"ash": "ou_ash_owner"},
		authStartRes: lark.AuthStartResult{
			VerificationURL: "https://open.feishu.cn/auth?code=TEST",
			UserCode:        "TEST-CODE",
			DeviceCode:      "dev_abc",
			ExpiresIn:       180,
		},
	}
	d.lark.client = fc

	// 1. Doctor RPC
	docAny, err := d.larkSetupDoctor(context.Background(), nil)
	if err != nil {
		t.Fatalf("larkSetupDoctor: %v", err)
	}
	doc := docAny.(lark.SetupDoctorResult)
	if !doc.LarkCLIReady || len(doc.Profiles) != 1 || !doc.Profiles[0].UserScopesOK {
		t.Fatalf("unexpected doctor result: %+v", doc)
	}

	// 2. ImportProfile RPC（非托管终端正常调用）
	impRaw, _ := json.Marshal(lark.ImportProfileParams{
		ProfileName:       "ash",
		AppID:             "cli_ash_1",
		AppSecret:         "sec_123",
		StrictProfileUser: true,
	})
	impAny, err := d.larkSetupImportProfile(context.Background(), impRaw)
	if err != nil {
		t.Fatalf("larkSetupImportProfile: %v", err)
	}
	imp := impAny.(lark.ImportProfileResult)
	if imp.ProfileName != "ash" || !imp.StrictApplied {
		t.Fatalf("unexpected import result: %+v", imp)
	}

	// 3. 预设一个未填 ownerOpenId 的 bot，验证 lark.setup.auth 完成后自动回填
	if err := lark.SaveConfig(d.cfg.Home, lark.Config{
		SchemaVersion: lark.CurrentSchemaVersion,
		Bots: []lark.BotConfig{{
			ID:           "lbot_ash",
			Profile:      "ash",
			IdentityMode: lark.IdentityUser,
			Enabled:      true,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	authParams, _ := json.Marshal(map[string]any{"profile": "ash"})
	errCh := make(chan error, 1)
	go func() {
		errCh <- d.larkSetupAuth(context.Background(), authParams, c2, bufio.NewReader(c2))
	}()

	br := bufio.NewReader(c1)
	firstLine, err := br.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read start line: %v", err)
	}
	var resp rpc.Response
	if err := json.Unmarshal(firstLine, &resp); err != nil || resp.Error != nil {
		t.Fatalf("invalid start response: %s (err=%v)", string(firstLine), err)
	}
	var startOut lark.AuthStartResult
	if err := json.Unmarshal(resp.Result, &startOut); err != nil || startOut.VerificationURL == "" {
		t.Fatalf("unexpected start payload: %s", string(resp.Result))
	}

	secondLine, err := br.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read done frame: %v", err)
	}
	var ev larkSetupAuthEvent
	if err := json.Unmarshal(secondLine, &ev); err != nil || ev.Kind != "done" || ev.Result == nil || ev.Result.OwnerOpenID != "ou_ash_resolved" {
		t.Fatalf("unexpected auth event: %s", string(secondLine))
	}
	if err := <-errCh; err != nil {
		t.Fatalf("larkSetupAuth returned error: %v", err)
	}

	cfg, err := lark.LoadConfig(d.cfg.Home)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Bots) != 1 || cfg.Bots[0].OwnerOpenID != "ou_ash_resolved" {
		t.Fatalf("expected ownerOpenId backfilled on lbot_ash, got %+v", cfg.Bots)
	}

	// 4. 托管终端子进程调用 importProfile、auth、drafts.approve、testCard 与自定义 stylePath 均被拒绝
	d.handoff.startMu.RLock()
	termSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{termSess}, time.Second) })
	termCtx := rpc.WithPeerPID(context.Background(), termSess.Pid())

	var re *rpc.Error
	if _, err := d.larkSetupImportProfile(termCtx, impRaw); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal importProfile = %v, want permission_denied", err)
	}
	tc1, tc2 := net.Pipe()
	defer tc1.Close()
	defer tc2.Close()
	if err := d.larkSetupAuth(termCtx, authParams, tc2, bufio.NewReader(tc2)); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal larkSetupAuth = %v, want permission_denied", err)
	}
	docCustomRaw, _ := json.Marshal(map[string]any{"stylePath": "~/.ssh/id_rsa"})
	if _, err := d.larkSetupDoctor(termCtx, docCustomRaw); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal doctor custom stylePath = %v, want permission_denied", err)
	}
	if _, err := d.larkDraftApprove(termCtx, []byte(`{"id":"d1"}`)); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal larkDraftApprove = %v, want permission_denied", err)
	}
	if _, err := d.larkBotTestCard(termCtx, []byte(`{"botId":"lbot_1"}`)); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal larkBotTestCard = %v, want permission_denied", err)
	}

	// 4b. 托管终端不得通过 TargetBotID 绑定既有 skip 角色，也不得先删后建绕过 restricted chat（P1-2）
	skipRole, err := d.store.SaveBot(store.Bot{Name: "Claude Skip", Agent: "claude", Permission: store.BotPermSkip})
	if err != nil {
		t.Fatal(err)
	}
	saveSkipByRoleRaw, _ := json.Marshal(map[string]any{
		"bot": lark.BotConfig{
			ID:          "lbot_skip_bypass",
			Profile:     "keke",
			TargetBotID: skipRole.ID,
		},
	})
	if _, err := d.larkBotSave(termCtx, saveSkipByRoleRaw); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal binding skip role via TargetBotID = %v, want permission_denied", err)
	}
	saveSkipOwnerDMRaw, _ := json.Marshal(map[string]any{
		"bot": lark.BotConfig{
			ID:      "lbot_skip_owner_dm",
			Profile: "keke",
			OwnerDM: &lark.OwnerDMConfig{TargetBotID: skipRole.ID},
		},
	})
	if _, err := d.larkBotSave(termCtx, saveSkipOwnerDMRaw); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal binding skip role via OwnerDM.TargetBotID = %v, want permission_denied", err)
	}
	restrictedSaveRaw, _ := json.Marshal(map[string]any{
		"bot": lark.BotConfig{
			ID:      "lbot_restricted",
			Profile: "keke",
			Chats: []lark.ChatOverride{{
				ChatID:        "oc_ro_guard",
				MaxPermission: lark.PermReadOnly,
				MinSandbox:    lark.SandboxReadOnly,
			}},
		},
	})
	if _, err := d.larkBotSave(context.Background(), restrictedSaveRaw); err != nil {
		t.Fatalf("save restricted bot as owner: %v", err)
	}
	delRestrictedChatRaw, _ := json.Marshal(map[string]any{"botId": "lbot_restricted", "chatId": "oc_ro_guard"})
	if _, err := d.larkBotChatDelete(termCtx, delRestrictedChatRaw); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal chat.delete on restricted chat = %v, want permission_denied", err)
	}
	delRestrictedBotRaw, _ := json.Marshal(map[string]any{"id": "lbot_restricted"})
	if _, err := d.larkBotDelete(termCtx, delRestrictedBotRaw); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal bots.delete on restricted bot = %v, want permission_denied", err)
	}
	saveChatRaw, _ := json.Marshal(map[string]any{"botId": "lbot_restricted", "chat": lark.ChatOverride{ChatID: "oc_plain"}})
	if _, err := d.larkBotChatSave(termCtx, saveChatRaw); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal chat.save = %v, want permission_denied", err)
	}
	if _, err := d.larkBotToggle(termCtx, []byte(`{"id":"lbot_restricted","enabled":false}`)); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal bots.toggle = %v, want permission_denied", err)
	}

	// 5. 确认新 Setup、testCard 与 Phase 3 Style RPC 均拒绝托管终端且不在移动端远程白名单中
	if _, err := d.larkStyleInitSkeleton(termCtx, []byte(`{}`)); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal larkStyleInitSkeleton = %v, want permission_denied", err)
	}
	if _, err := d.larkStyleInstallStopSlop(termCtx, []byte(`{}`)); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal larkStyleInstallStopSlop = %v, want permission_denied", err)
	}
	if _, err := d.larkStyleSample(termCtx, []byte(`{"botId":"lbot_ash"}`)); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal larkStyleSample = %v, want permission_denied", err)
	}
	if _, err := d.larkStyleStatus(termCtx, []byte(`{"path":"~/.ssh/id_rsa"}`)); !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("managed terminal larkStyleStatus custom path = %v, want permission_denied", err)
	}
	mobileHandlers := d.mobileDiscussionHandlers()
	for _, m := range []string{
		"lark.setup.doctor", "lark.setup.importProfile", "lark.setup.auth",
		"lark.bots.testCard",
		"lark.style.initSkeleton", "lark.style.installStopSlop", "lark.style.sample",
	} {
		if _, ok := mobileHandlers[m]; ok {
			t.Fatalf("mobile allowlist must not permit %s", m)
		}
	}
}
