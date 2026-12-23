package cli

import (
	"encoding/json"
	"os"
	"testing"

	"posse/internal/remote"
	"posse/internal/rpc"
)

func TestPhaseBPermissionCLI(t *testing.T) {
	home, calls := startMockDaemon(t, map[string]func(json.RawMessage) (any, error){
		"permission.list": func(raw json.RawMessage) (any, error) {
			return map[string]any{
				"pending":  []permRequestOut{{ID: "perm_1", TerminalID: "t_1", Agent: "claude", Tool: "Bash", Summary: "ls"}},
				"resolved": []resolvedPermOut{{ID: "perm_0", TerminalID: "t_1", Behavior: "allow", Source: "desktop", Summary: "pwd"}},
			}, nil
		},
		"permission.decide": func(raw json.RawMessage) (any, error) {
			var p struct {
				PermID   string `json:"permId"`
				Behavior string `json:"behavior"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.PermID == "perm_denied" {
				return nil, rpc.Errorf(rpc.CodePermissionDenied, "permission.decide is not available from terminal sessions")
			}
			return map[string]any{"decided": true}, nil
		},
	})

	for _, args := range [][]string{
		{"agent", "permission", "list", "--terminal", "t_1", "--resolved", "--json"},
		{"agent", "permission", "allow", "perm_1", "--json"},
		{"agent", "permission", "allow", "perm_1", "--session", "--json"},
		{"agent", "permission", "deny", "perm_1", "--json"},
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

	// 验证 allow --session 发送 allow_session
	var foundSession bool
	for _, c := range *calls {
		if c.Method == "permission.decide" && c.Params["behavior"] == "allow_session" {
			foundSession = true
		}
	}
	if !foundSession {
		t.Fatalf("expected permission.decide with behavior=allow_session, calls=%+v", *calls)
	}

	// 验证错误路径：deny 不接受 --session，RPC 报错返回非 0，缺参数返回非 0
	for _, bad := range [][]string{
		{"agent", "permission", "allow"},
		{"agent", "permission", "deny"},
		{"agent", "permission", "deny", "perm_1", "--session"},
		{"agent", "permission", "allow", "perm_denied"},
	} {
		if code, _, _ := runCLI(t, home, bad...); code == 0 {
			t.Fatalf("expected non-zero exit for %v", bad)
		}
	}
}

func TestPhaseBRemoteAddIDPreservesExistingFields(t *testing.T) {
	home, err := os.MkdirTemp("/tmp", "posse-remote-id-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })

	seed, err := remote.Put(home, remote.Host{
		Name:            "Studio",
		Target:          "studio.local",
		User:            "alice",
		Port:            2222,
		Transport:       remote.TransportDirect,
		PeerFingerprint: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		DirectAddr:      "192.168.1.50:7443",
		TailscaleIP:     "100.64.0.10",
		WoLMAC:          "aa:bb:cc:dd:ee:ff",
		WoLSubnet:       "192.168.1.0/24",
		Icon:            "mac-studio",
	})
	if err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runCLI(t, home, "remote", "add", "Studio Renamed", "studio2.local", "--id", seed.ID, "--json")
	if code != 0 {
		t.Fatalf("remote add --id failed (%d): out=%s err=%s", code, out, errOut)
	}
	got, err := remote.Find(home, seed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "Studio Renamed" || got.Target != "studio2.local" {
		t.Fatalf("name/target not updated: %+v", got)
	}
	if got.User != "alice" || got.Port != 2222 || got.Transport != remote.TransportDirect ||
		got.PeerFingerprint != seed.PeerFingerprint || got.DirectAddr != seed.DirectAddr ||
		got.TailscaleIP != seed.TailscaleIP || got.WoLMAC != seed.WoLMAC || got.WoLSubnet != seed.WoLSubnet ||
		got.Icon != "mac-studio" {
		t.Fatalf("remote add --id wiped preserved fields: %+v", got)
	}
}
