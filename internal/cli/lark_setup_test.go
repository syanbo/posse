package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/lark"
	"posse/internal/rpc"
)

func TestCmdLarkSetupRejectsAppSecretFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	e := &env{out: &out, errOut: &errOut}
	err := cmdLarkSetup(e, []string{"--app-id", "cli_1", "--app-secret", "should-fail"})
	if err == nil {
		t.Fatal("expected flag parse error for forbidden --app-secret flag")
	}
}

func TestCmdLarkDoctorAndSetupNoAuthWithSnippetAndStdin(t *testing.T) {
	// macOS unix socket 路径上限 104 字节，使用短临时目录避免 t.TempDir 路径过长触发 bind EINVAL。
	dir, err := os.MkdirTemp("/tmp", "posse-lsetup-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	srv := rpc.NewServer()

	var gotImport lark.ImportProfileParams
	srv.Handle("lark.setup.doctor", func(_ context.Context, _ json.RawMessage) (any, error) {
		return lark.SetupDoctorResult{
			NodeReady:      true,
			NodeVersion:    "v22.22.0",
			LarkCLIReady:   true,
			LarkCLIVersion: "lark-cli version 1.0.102",
			StyleStatus:    lark.StyleStatus{StylePath: "/tmp/chat-style.md"},
		}, nil
	})
	srv.Handle("lark.setup.importProfile", func(_ context.Context, raw json.RawMessage) (any, error) {
		_ = json.Unmarshal(raw, &gotImport)
		return lark.ImportProfileResult{
			ProfileName:   gotImport.ProfileName,
			AppID:         gotImport.AppID,
			Brand:         "feishu",
			StrictApplied: gotImport.StrictProfileUser,
		}, nil
	})
	srv.HandleStream("lark.setup.auth", func(_ context.Context, _ json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
		rpc.WriteResult(conn, lark.AuthStartResult{
			Profile:         "team-ash",
			VerificationURL: "https://open.feishu.cn/auth?code=CLI",
			UserCode:        "CLI-8888",
			DeviceCode:      "dev_cli",
			ExpiresIn:       180,
		})
		enc := json.NewEncoder(conn)
		_ = enc.Encode(map[string]any{
			"kind": "done",
			"result": lark.AuthCompleteResult{
				OK:                 true,
				Profile:            "team-ash",
				OwnerOpenID:        "ou_cli_owner",
				RefreshTokenIssued: true,
				GrantedScopes:      lark.RequiredUserScopes,
			},
		})
		return nil
	})

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()

	// 1. lark doctor
	var out, errOut bytes.Buffer
	e := &env{home: dir, socket: sock, out: &out, errOut: &errOut}
	if err := cmdLarkDoctor(e, nil); err != nil {
		t.Fatalf("cmdLarkDoctor: %v", err)
	}
	if !strings.Contains(out.String(), "lark-cli:  ok") {
		t.Fatalf("unexpected doctor output:\n%s", out.String())
	}

	// 2. lark setup --snippet <file> + stdin secret + auth stream
	snipFile := filepath.Join(dir, "snippet.json")
	if err := os.WriteFile(snipFile, []byte(`{"kind":"posse-lark-profile-v1","profileName":"team-ash","appId":"cli_team_99"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rPipe, wPipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = wPipe.WriteString("sec_from_pipe_123\n")
	_ = wPipe.Close()
	origStdin := os.Stdin
	os.Stdin = rPipe
	defer func() { os.Stdin = origStdin; _ = rPipe.Close() }()

	out.Reset()
	errOut.Reset()
	if err := cmdLarkSetup(e, []string{"--snippet", snipFile, "--strict-user", "--no-qr"}); err != nil {
		t.Fatalf("cmdLarkSetup: %v", err)
	}
	if gotImport.ProfileName != "team-ash" || gotImport.AppID != "cli_team_99" || gotImport.AppSecret != "sec_from_pipe_123" || !gotImport.StrictProfileUser {
		t.Fatalf("unexpected import payload: %+v", gotImport)
	}
	if !strings.Contains(out.String(), "Open in browser: https://open.feishu.cn/auth?code=CLI") ||
		!strings.Contains(out.String(), "Owner Open ID: ou_cli_owner") {
		t.Fatalf("unexpected setup output:\n%s", out.String())
	}
}

func TestCmdLarkSetupFailsClosedOnScopeErrorAndMissingScopes(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-lsetup-fc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	srv := rpc.NewServer()

	var authRes lark.AuthCompleteResult
	srv.Handle("lark.setup.importProfile", func(_ context.Context, _ json.RawMessage) (any, error) {
		return lark.ImportProfileResult{ProfileName: "team-ash", AppID: "cli_team_99", Brand: "feishu"}, nil
	})
	srv.HandleStream("lark.setup.auth", func(_ context.Context, _ json.RawMessage, conn net.Conn, _ *bufio.Reader) error {
		rpc.WriteResult(conn, lark.AuthStartResult{
			Profile:         "team-ash",
			VerificationURL: "https://open.feishu.cn/auth?code=FC",
			UserCode:        "FC-1111",
		})
		_ = json.NewEncoder(conn).Encode(map[string]any{
			"kind":   "done",
			"result": authRes,
		})
		return nil
	})

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()

	runWithStdin := func(res lark.AuthCompleteResult) (string, string, error) {
		authRes = res
		rPipe, wPipe, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = wPipe.WriteString("sec_fc_123\n")
		_ = wPipe.Close()
		origStdin := os.Stdin
		os.Stdin = rPipe
		defer func() { os.Stdin = origStdin; _ = rPipe.Close() }()

		var out, errOut bytes.Buffer
		e := &env{home: dir, socket: sock, out: &out, errOut: &errOut}
		err = cmdLarkSetup(e, []string{"--profile", "team-ash", "--app-id", "cli_team_99", "--no-qr"})
		return out.String(), errOut.String(), err
	}

	// 1. ScopeCheckErr 非空时必须返回非零错误（Fail-Closed）
	_, errOut, err := runWithStdin(lark.AuthCompleteResult{
		OK:            true,
		Profile:       "team-ash",
		ScopeCheckErr: "auth check command failed",
	})
	if err == nil || !strings.Contains(err.Error(), "scope verification failed") {
		t.Fatalf("expected non-zero error on ScopeCheckErr, got err=%v errOut=%s", err, errOut)
	}

	// 2. MissingScopes 非空时必须返回非零错误
	_, errOut, err = runWithStdin(lark.AuthCompleteResult{
		OK:            true,
		Profile:       "team-ash",
		MissingScopes: []string{"im:message:send_as_bot"},
	})
	if err == nil || !strings.Contains(err.Error(), "missing required user scopes") {
		t.Fatalf("expected non-zero error on MissingScopes, got err=%v errOut=%s", err, errOut)
	}

	// 3. 缺 refresh_token 时给出告警（但不阻断已完成授权）
	_, errOut, err = runWithStdin(lark.AuthCompleteResult{
		OK:                 true,
		Profile:            "team-ash",
		GrantedScopes:      lark.RequiredUserScopes,
		RefreshTokenIssued: false,
	})
	if err != nil {
		t.Fatalf("unexpected error when scopes complete without refresh_token: %v", err)
	}
	if !strings.Contains(errOut, "refresh_token was not issued") {
		t.Fatalf("expected refresh_token warning in stderr, got: %s", errOut)
	}
}

func TestCmdLarkTestCardCallsRPC(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-lcard-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	srv := rpc.NewServer()

	var gotBotID string
	srv.Handle("lark.bots.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"bots": []lark.BotConfig{{ID: "lbot_keke", Name: "Keke", Profile: "keke"}},
		}, nil
	})
	srv.Handle("lark.bots.testCard", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			BotID string `json:"botId"`
		}
		_ = json.Unmarshal(raw, &p)
		gotBotID = p.BotID
		return map[string]any{"sent": true, "messageId": "om_card_99"}, nil
	})

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()

	var out, errOut bytes.Buffer
	e := &env{home: dir, socket: sock, out: &out, errOut: &errOut}
	if err := cmdLarkTestCard(e, []string{"Keke"}); err != nil {
		t.Fatalf("cmdLarkTestCard: %v", err)
	}
	if gotBotID != "lbot_keke" {
		t.Fatalf("got botId=%q, want lbot_keke", gotBotID)
	}
	if !strings.Contains(out.String(), "om_card_99") {
		t.Fatalf("expected messageId in output, got:\n%s", out.String())
	}
}

func TestCmdLarkStylePhase3Subcommands(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-lstyle-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "p.sock")
	srv := rpc.NewServer()

	srv.Handle("lark.bots.list", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"bots": []lark.BotConfig{{ID: "lbot_ash", Name: "ASH", Profile: "ash", IdentityMode: lark.IdentityUser}},
		}, nil
	})
	srv.Handle("lark.style.initSkeleton", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]any{
			"path":    "/tmp/chat-style.md",
			"created": true,
			"status":  lark.StyleStatus{StylePath: "/tmp/chat-style.md", StyleExists: true},
		}, nil
	})
	srv.Handle("lark.style.installStopSlop", func(_ context.Context, _ json.RawMessage) (any, error) {
		return lark.InstallStopSlopResult{
			Tag:        "v1.28.2",
			BinaryPath: "/tmp/stop-slop",
			Version:    "stop-slop 1.28.2",
			SHA256:     "abc123",
		}, nil
	})
	srv.Handle("lark.style.sample", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p lark.StyleSampleParams
		_ = json.Unmarshal(raw, &p)
		return lark.StyleSampleResult{
			BotID:              p.BotID,
			Profile:            "ash",
			StylePath:          "/tmp/chat-style.md",
			ExcludedProxyCount: 2,
			ScannedChats:       1,
			Samples: []lark.StyleSamplePair{
				{ID: "s1", Scene: "group", PeerText: "能切环境了吗", MyReply: "先别切"},
			},
		}, nil
	})

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = srv.Serve(ctx, ln) }()

	var out, errOut bytes.Buffer
	e := &env{home: dir, socket: sock, out: &out, errOut: &errOut}

	if err := cmdLarkStyleInit(e, nil); err != nil || !strings.Contains(out.String(), "created empty chat style skeleton") {
		t.Fatalf("cmdLarkStyleInit: err=%v out=%s", err, out.String())
	}
	out.Reset()
	if err := cmdLarkStyleInstallChecker(e, nil); err != nil || !strings.Contains(out.String(), "verified sha256: abc123") {
		t.Fatalf("cmdLarkStyleInstallChecker: err=%v out=%s", err, out.String())
	}
	out.Reset()
	if err := cmdLarkStyleSample(e, []string{"ASH", "--prompt"}); err != nil || !strings.Contains(out.String(), "<style_samples>") {
		t.Fatalf("cmdLarkStyleSample --prompt: err=%v out=%s", err, out.String())
	}
}
