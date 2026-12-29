package lark

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFakeSetupCLI(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "fake-lark-cli.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseTeamProfileSnippet(t *testing.T) {
	snip, err := ParseTeamProfileSnippet(`{
		"kind": "posse-lark-profile-v1",
		"profileName": "team-ash",
		"displayName": "Team ASH",
		"appId": "cli_team_123",
		"brand": "feishu",
		"identity": "user"
	}`)
	if err != nil {
		t.Fatalf("ParseTeamProfileSnippet: %v", err)
	}
	if snip.ProfileName != "team-ash" || snip.AppID != "cli_team_123" || snip.Brand != "feishu" {
		t.Fatalf("unexpected snippet: %+v", snip)
	}

	// 严禁包含密钥字段
	for _, bad := range []string{
		`{"profileName":"p","appId":"cli_1","appSecret":"sec_xxx"}`,
		`{"profileName":"p","appId":"cli_1","secret":"sec_xxx"}`,
		`{"profileName":"p","appId":"cli_1","client_secret":"sec_xxx"}`,
		`{"profileName":"-bad","appId":"cli_1"}`,
		`{"profileName":"ok","appId":"-bad"}`,
	} {
		if _, err := ParseTeamProfileSnippet(bad); err == nil {
			t.Fatalf("expected error for invalid snippet %s", bad)
		}
	}
}

func TestRequiredUserScopesSingleSource(t *testing.T) {
	if !slices.Contains(RequiredUserScopes, "offline_access") {
		t.Fatal("RequiredUserScopes must include offline_access")
	}
	if !slices.Contains(RequiredUserScopes, "im:message.send_as_user") {
		t.Fatal("RequiredUserScopes must include im:message.send_as_user")
	}
	if slices.Contains(RequiredUserScopes, "search:message") {
		t.Fatal("RequiredUserScopes should not include unused search:message")
	}
}

func TestCLIClientImportProfileUsesStdinAndNoGlobalStrict(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "calls.log")
	stdinFile := filepath.Join(t.TempDir(), "stdin.log")
	envFile := filepath.Join(t.TempDir(), "env.log")

	bin := writeFakeSetupCLI(t, `
echo "ARGS:$*" >> "`+logFile+`"
echo "OPENCLAW=$OPENCLAW_HOME HERMES=$HERMES_HOME" >> "`+envFile+`"
if [ "$1" = "profile" ] && [ "$2" = "list" ]; then
  echo '[{"name":"keke-bot","appId":"cli_existing_bot","brand":"feishu","active":true}]'
  exit 0
fi
if [ "$1" = "profile" ] && [ "$2" = "add" ]; then
  cat > "`+stdinFile+`"
  echo '{"ok":true}'
  exit 0
fi
if [ "$1" = "config" ] && [ "$2" = "init" ]; then
  cat > "`+stdinFile+`"
  echo '{"ok":true}'
  exit 0
fi
if [ "$1" = "--profile" ] && [ "$3" = "config" ] && [ "$4" = "strict-mode" ]; then
  echo '{"ok":true}'
  exit 0
fi
exit 0
`)

	t.Setenv("OPENCLAW_HOME", "/tmp/should-be-stripped")
	t.Setenv("OPENCLAW_CONFIG_PATH", "/tmp/should-be-stripped-cfg")
	t.Setenv("HERMES_GATEWAY_TOKEN", "should-be-stripped-tok")

	cli := &CLIClient{Bin: bin}
	secret := "sec_super_secret_98765"

	res, err := cli.ImportProfile(context.Background(), ImportProfileParams{
		ProfileName:       "ash-user",
		AppID:             "cli_team_ash",
		AppSecret:         secret,
		Brand:             "feishu",
		Mode:              "add",
		StrictProfileUser: true,
	})
	if err != nil {
		t.Fatalf("ImportProfile add: %v", err)
	}
	if res.Reused || !res.StrictApplied || res.ProfileName != "ash-user" {
		t.Fatalf("unexpected import result: %+v", res)
	}

	callsRaw, _ := os.ReadFile(logFile)
	calls := string(callsRaw)
	if strings.Contains(calls, secret) {
		t.Fatalf("secret leaked into CLI arguments: %s", calls)
	}
	if !strings.Contains(calls, "ARGS:profile add --name ash-user --app-id cli_team_ash --app-secret-stdin --brand feishu --lang zh") {
		t.Fatalf("expected profile add --name without --use, got:\n%s", calls)
	}
	if strings.Contains(calls, "--use") {
		t.Fatalf("profile add must not pass --use: %s", calls)
	}
	if !strings.Contains(calls, "ARGS:--profile ash-user config strict-mode user") {
		t.Fatalf("expected single-profile strict-mode user, got:\n%s", calls)
	}
	if strings.Contains(calls, "--global") {
		t.Fatalf("strict-mode must never pass --global: %s", calls)
	}

	gotStdin, _ := os.ReadFile(stdinFile)
	if strings.TrimSpace(string(gotStdin)) != secret {
		t.Fatalf("expected secret via stdin, got %q", string(gotStdin))
	}

	gotEnv, _ := os.ReadFile(envFile)
	if strings.Contains(string(gotEnv), "/tmp/should-be-stripped") {
		t.Fatalf("OPENCLAW_HOME/HERMES_HOME were not stripped: %s", string(gotEnv))
	}

	// 同 AppID 查重复用，不再重复调用 profile add
	reused, err := cli.ImportProfile(context.Background(), ImportProfileParams{
		ProfileName: "another-name",
		AppID:       "cli_existing_bot",
		Mode:        "add",
	})
	if err != nil {
		t.Fatalf("ImportProfile reuse: %v", err)
	}
	if !reused.Reused || reused.ProfileName != "keke-bot" {
		t.Fatalf("expected reuse of keke-bot, got %+v", reused)
	}

	// 同 AppID 且显式提交新密钥：原地用 config init --name 更新密钥（修正误输 Secret，不静默丢弃）
	updated, err := cli.ImportProfile(context.Background(), ImportProfileParams{
		ProfileName: "another-name",
		AppID:       "cli_existing_bot",
		AppSecret:   "sec_fixed_secret",
		Mode:        "add",
	})
	if err != nil || !updated.Rotated || updated.Reused || updated.ProfileName != "keke-bot" {
		t.Fatalf("ImportProfile add with new secret on existing appID: res=%+v err=%v", updated, err)
	}

	// 同名不同 AppID 必须报冲突，禁止静默覆盖
	if _, err := cli.ImportProfile(context.Background(), ImportProfileParams{
		ProfileName: "keke-bot",
		AppID:       "cli_different_app",
		AppSecret:   secret,
		Mode:        "add",
	}); err == nil || !strings.Contains(err.Error(), "already exists for a different app") {
		t.Fatalf("expected profile name conflict error, got %v", err)
	}

	// rotate 模式使用 config init --name
	rot, err := cli.ImportProfile(context.Background(), ImportProfileParams{
		ProfileName: "keke-bot",
		AppID:       "cli_existing_bot",
		AppSecret:   secret,
		Mode:        "rotate",
	})
	if err != nil || !rot.Rotated {
		t.Fatalf("ImportProfile rotate: res=%+v err=%v", rot, err)
	}
	callsRaw2, _ := os.ReadFile(logFile)
	if !strings.Contains(string(callsRaw2), "ARGS:config init --name keke-bot --app-id cli_existing_bot --app-secret-stdin --brand feishu --lang zh") {
		t.Fatalf("expected config init --name for rotation, got:\n%s", string(callsRaw2))
	}
}

func TestCLIClientImportProfileScrubsSecretFromStderr(t *testing.T) {
	secret := "sec_leak_probe_xyz"
	bin := writeFakeSetupCLI(t, `
if [ "$1" = "profile" ] && [ "$2" = "list" ]; then
  echo '[]'
  exit 0
fi
echo "invalid credential: `+secret+`" >&2
exit 1
`)
	cli := &CLIClient{Bin: bin}
	_, err := cli.ImportProfile(context.Background(), ImportProfileParams{
		ProfileName: "ash",
		AppID:       "cli_123",
		AppSecret:   secret,
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("raw secret leaked in error: %v", err)
	}
	if !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("expected [REDACTED] in error, got: %v", err)
	}
}

func TestCLIClientAuthExactScopesAndPreambleJSON(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "auth.log")
	bin := writeFakeSetupCLI(t, `
echo "ARGS:$*" >> "`+logFile+`"
if [ "$3" = "auth" ] && [ "$4" = "scopes" ]; then
  # 模拟真实 lark-cli snake_case 输出且不含 offline_access（受控制台开关控制），验证交集始终保留 offline_access
  printf 'Querying app scopes...\n\n{"app_id":"cli_1","user_scopes":["im:chat:read","im:message:readonly"]}\n'
  exit 0
fi
if [ "$3" = "auth" ] && [ "$4" = "login" ] && [ "$5" = "--scope" ]; then
  echo '{"verification_uri_complete":"https://open.feishu.cn/auth?code=ABC","user_code":"ABCD-1234","device_code":"dev_999","expires_in":300}'
  exit 0
fi
if [ "$3" = "auth" ] && [ "$4" = "login" ] && [ "$5" = "--device-code" ]; then
  echo '{"ok":true,"refresh_token_issued":true}'
  exit 0
fi
if [ "$3" = "auth" ] && [ "$4" = "status" ]; then
  echo '{"identities":{"user":{"openId":"ou_ash_self_01"}}}'
  exit 0
fi
if [ "$3" = "auth" ] && [ "$4" = "check" ]; then
  # 模拟真实 lark-cli snake_case 缺权限非零退出并经 stderr 返回 error.missing_scopes
  echo '{"ok":false,"error":{"granted_scopes":["offline_access","im:chat:read"],"missing_scopes":["im:resource"]}}' >&2
  exit 1
fi
exit 0
`)
	cli := &CLIClient{Bin: bin}
	start, err := cli.StartUserAuth(context.Background(), "ash", []string{"offline_access", "im:chat:read", "im:resource"})
	if err != nil {
		t.Fatalf("StartUserAuth: %v", err)
	}
	if start.VerificationURL != "https://open.feishu.cn/auth?code=ABC" || start.DeviceCode != "dev_999" {
		t.Fatalf("unexpected start result: %+v", start)
	}
	if !slices.Equal(start.RequestedScopes, []string{"offline_access", "im:chat:read"}) {
		t.Fatalf("expected intersected scopes preserving offline_access, got %v", start.RequestedScopes)
	}
	if !slices.Equal(start.MissingAppScopes, []string{"im:resource"}) {
		t.Fatalf("expected missing app scope im:resource (not offline_access), got %v", start.MissingAppScopes)
	}

	callsRaw, _ := os.ReadFile(logFile)
	if strings.Contains(string(callsRaw), "--domain") {
		t.Fatalf("StartUserAuth must not use --domain all: %s", string(callsRaw))
	}

	comp, err := cli.CompleteUserAuth(context.Background(), "ash", start.DeviceCode)
	if err != nil {
		t.Fatalf("CompleteUserAuth: %v", err)
	}
	if !comp.OK || comp.OwnerOpenID != "ou_ash_self_01" || !comp.RefreshTokenIssued || comp.ScopeCheckErr != "" {
		t.Fatalf("unexpected complete result: %+v", comp)
	}
	if !slices.Equal(comp.MissingScopes, []string{"im:resource"}) {
		t.Fatalf("unexpected missing scopes: %v", comp.MissingScopes)
	}
}

func TestIsUserAuthErrorAndBotTestCardVerification(t *testing.T) {
	if IsUserAuthError(os.ErrPermission) {
		t.Fatal("generic os.ErrPermission must not trigger reauth")
	}
	for _, msg := range []string{"need_user_authorization", "invalid_grant", "code 99991668 token expired", `"code":20004`, "code=20005", "invalid app_secret"} {
		if !IsUserAuthError(&testErr{msg}) {
			t.Fatalf("expected IsUserAuthError(%q) == true", msg)
		}
	}
	for _, msg := range []string{"temporary network timeout", "request failed log_id=2026123020004999", "proxy http://127.0.0.1:20005 refused"} {
		if IsUserAuthError(&testErr{msg}) {
			t.Fatalf("transient/unrelated error %q must not trigger reauth", msg)
		}
	}

	// 验证运行中 Bot 网关发测试卡与主人点击回调闭环（不依赖外部 CLI）
	fc := &fakeBotVerifyClient{}
	gw := NewGateway(t.TempDir(), fc, &noopGatewayHost{})
	bot := BotConfig{
		ID:          "lbot_v1",
		Name:        "Keke",
		Profile:     "keke",
		OwnerOpenID: "ou_owner_v1",
		Enabled:     true,
	}
	gw.Reload(Config{SchemaVersion: CurrentSchemaVersion, Bots: []BotConfig{bot}})
	r := &botRunner{cfg: bot, running: true, msgReady: true, cardReady: true}
	gw.mu.Lock()
	gw.runners[bot.ID] = r
	gw.mu.Unlock()

	msgID, err := gw.SendTestCard(context.Background(), bot.ID)
	if err != nil || msgID != "om_test_card_1" || fc.sentToUser != "ou_owner_v1" {
		t.Fatalf("SendTestCard: msgID=%q to=%q err=%v", msgID, fc.sentToUser, err)
	}

	// 非主人点击忽略
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		OperatorID:  "ou_stranger",
		MessageID:   msgID,
		ActionValue: `{"action":"setup_test_verify","botId":"lbot_v1"}`,
	})
	if statuses := gw.Status(); len(statuses) != 1 || statuses[0].TestCardVerified {
		t.Fatalf("stranger must not verify test card: %+v", statuses)
	}

	// 主人点击后标绿并 Patch 卡片
	gw.HandleCardAction(context.Background(), bot, CardActionEvent{
		OperatorID:  "ou_owner_v1",
		MessageID:   msgID,
		ActionValue: `{"action":"setup_test_verify","botId":"lbot_v1"}`,
	})
	statuses := gw.Status()
	if len(statuses) != 1 || !statuses[0].TestCardVerified || fc.patchedMsgID != msgID {
		t.Fatalf("owner verification failed: statuses=%+v patched=%q", statuses, fc.patchedMsgID)
	}
}

type testErr struct{ s string }

func (e *testErr) Error() string { return e.s }

type fakeBotVerifyClient struct {
	fakeClient
	sentToUser   string
	patchedMsgID string
}

func (f *fakeBotVerifyClient) SendCardToUser(_ context.Context, _, userOpenID, _ string) (string, error) {
	f.sentToUser = userOpenID
	return "om_test_card_1", nil
}
func (f *fakeBotVerifyClient) PatchCard(_ context.Context, _, cardMsgID, _ string) error {
	f.patchedMsgID = cardMsgID
	return nil
}

type noopGatewayHost struct{ fakeHost }

func TestEnsureStyleProfileSkeleton(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "chat-style.md")
	gotPath, created, err := EnsureStyleProfileSkeleton(path, "")
	if err != nil || !created || gotPath != path {
		t.Fatalf("first create: path=%q created=%v err=%v", gotPath, created, err)
	}
	// 再次调用不覆盖已有内容
	if err := os.WriteFile(path, []byte("custom-content"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, created2, err := EnsureStyleProfileSkeleton(path, "should-not-overwrite")
	if err != nil || created2 {
		t.Fatalf("second create should be noop: created=%v err=%v", created2, err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "custom-content" {
		t.Fatalf("existing style file was overwritten: %q", string(raw))
	}
}

func TestGatewayOwnerOpenIDIsolatedPerBotProfile(t *testing.T) {
	gw := NewGateway(t.TempDir(), nil, nil)
	ashBot := BotConfig{
		ID:           "lbot_ash",
		Name:         "ASH",
		Profile:      "ash",
		IdentityMode: IdentityUser,
		OwnerOpenID:  "ou_ash_ns_111",
		Enabled:      true,
	}
	kekeBot := BotConfig{
		ID:          "lbot_keke",
		Name:        "Keke",
		Profile:     "keke",
		OwnerOpenID: "ou_keke_ns_222",
		Enabled:     true,
	}
	legacyBot := BotConfig{
		ID:      "lbot_legacy",
		Name:    "Legacy",
		Profile: "legacy",
		Enabled: true,
	}
	gw.Reload(Config{
		SchemaVersion: CurrentSchemaVersion,
		OwnerOpenID:   "ou_ash_ns_111",
		Bots:          []BotConfig{ashBot, kekeBot, legacyBot},
	})

	if got := gw.ownerOpenIDForBot(ashBot); got != "ou_ash_ns_111" {
		t.Fatalf("ash owner = %q, want ou_ash_ns_111", got)
	}
	if got := gw.ownerOpenIDForBot(kekeBot); got != "ou_keke_ns_222" {
		t.Fatalf("keke owner = %q, want ou_keke_ns_222", got)
	}
	// 全局 OwnerOpenID 已被 ashBot（不同 profile）占用时，未授权的新 profile 连接不得错误回落复用（P2-5）。
	if got := gw.ownerOpenIDForBot(legacyBot); got != "" {
		t.Fatalf("legacy owner should not inherit another profile's global open_id, got %q", got)
	}
	// 仅单 profile 旧配置且无其他 profile 占用全局 OwnerOpenID 时仍保持向后兼容回落。
	gwLegacy := NewGateway(t.TempDir(), nil, nil)
	gwLegacy.Reload(Config{
		SchemaVersion: CurrentSchemaVersion,
		OwnerOpenID:   "ou_legacy_global",
		Bots:          []BotConfig{legacyBot},
	})
	if got := gwLegacy.ownerOpenIDForBot(legacyBot); got != "ou_legacy_global" {
		t.Fatalf("standalone legacy owner fallback = %q, want ou_legacy_global", got)
	}
}
