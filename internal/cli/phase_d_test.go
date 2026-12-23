package cli

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"

	"posse/internal/remote"
	"posse/internal/rpc"
)

func TestPhaseDRemoteDirectAddAndAppWebCLI(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "posse-phase-d-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	// 1. remote add --transport direct 不要求 SSH target，且保留所有直连字段
	fp := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	code, out, errOut := runCLI(t, home, "remote", "add", "MacMini",
		"--transport", "direct",
		"--fingerprint", fp,
		"--direct-addr", "192.168.1.88:7443",
		"--tailscale-ip", "100.64.0.88",
		"--json")
	if code != 0 {
		t.Fatalf("remote add direct failed (%d): out=%s err=%s", code, out, errOut)
	}
	h, err := remote.Find(home, "MacMini")
	if err != nil {
		t.Fatal(err)
	}
	if h.Transport != remote.TransportDirect || h.PeerFingerprint != fp || h.DirectAddr != "192.168.1.88:7443" || h.TailscaleIP != "100.64.0.88" {
		t.Fatalf("direct host fields mismatch: %+v", h)
	}

	// 2. remote wake 对无 WoL MAC 的主机报错而非静默成功
	if code, _, _ := runCLI(t, home, "remote", "wake", "MacMini"); code == 0 {
		t.Fatal("expected remote wake without cached MAC to fail")
	}

	// 3. 模拟 app.sock 验证 web close / web focus / app select CLI
	appSock := rpc.AppCtlSocket(home)
	ln, err := net.Listen("unix", appSock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})
	srv := rpc.NewServer()
	srv.Handle("web.close", func(_ context.Context, raw json.RawMessage) (any, error) {
		return map[string]any{"closed": 2, "workspace": "w_1"}, nil
	})
	srv.Handle("web.focus", func(_ context.Context, raw json.RawMessage) (any, error) {
		return webTab{Tab: 2, URL: "https://example.com", Current: true}, nil
	})
	srv.Handle("app.select", func(_ context.Context, raw json.RawMessage) (any, error) {
		return map[string]any{"workspace": "w_1", "terminal": "t_1", "panel": "changes"}, nil
	})
	go srv.Serve(ctx, ln)

	for _, args := range [][]string{
		{"web", "close", "--tab", "2", "--workspace", "w_1", "--json"},
		{"web", "focus", "--tab", "2", "--workspace", "w_1", "--json"},
		{"app", "select", "--workspace", "w_1", "--terminal", "t_1", "--panel", "changes", "--json"},
	} {
		code, out, errOut := runCLI(t, home, args...)
		if code != 0 {
			t.Fatalf("args %v failed (%d): out=%s err=%s", args, code, out, errOut)
		}
		var env map[string]any
		if err := json.Unmarshal([]byte(out), &env); err != nil || env["ok"] != true {
			t.Fatalf("args %v invalid json: %s", args, out)
		}
	}
	if code, _, _ := runCLI(t, home, "app", "select"); code == 0 {
		t.Fatal("expected app select with no flags to fail")
	}
	_ = filepath.Join(home, "hosts.json")
}
