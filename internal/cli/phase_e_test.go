package cli

import (
	"encoding/json"
	"testing"
)

func TestPhaseEGlobalHostRouting(t *testing.T) {
	home, calls := startMockDaemon(t, map[string]func(json.RawMessage) (any, error){
		"host.call": func(raw json.RawMessage) (any, error) {
			var p struct {
				Host   string          `json:"host"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
			}
			_ = json.Unmarshal(raw, &p)
			switch p.Method {
			case "daemon.status":
				return map[string]any{"version": "0.1.96", "home": "/remote", "pid": 99, "terminals": 1, "running": 1}, nil
			case "project.list":
				return []projectInfo{{ID: "p_rem", Name: "remote-proj", Kind: "git", Path: "/remote/proj"}}, nil
			default:
				return map[string]any{"host": p.Host, "method": p.Method}, nil
			}
		},
	})

	// 1. --host <name> 与 --host=<name> 均路由至本机 daemon 的 host.call
	for _, args := range [][]string{
		{"--host", "studio", "daemon", "status", "--json"},
		{"--host=studio", "project", "list", "--json"},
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
	if len(*calls) != 2 || (*calls)[0].Method != "host.call" || (*calls)[0].Params["method"] != "daemon.status" ||
		(*calls)[1].Method != "host.call" || (*calls)[1].Params["method"] != "project.list" {
		t.Fatalf("unexpected host.call forwarding: %+v", *calls)
	}

	// 2. 本机专属命令（web / app / config / agent permission / workspace current / discussion 写操作 / mobile pair）直接拒绝 --host
	for _, bad := range [][]string{
		{"--host", "studio", "web", "list"},
		{"--host", "studio", "app", "select", "--workspace", "w_1"},
		{"--host", "studio", "config", "set", "permissions", "ask"},
		{"--host", "studio", "agent", "permission", "list"},
		{"--host", "studio", "workspace", "current"},
		{"--host", "studio", "discussion", "post", "d_1", "hi"},
		{"--host", "studio", "mobile", "pair"},
	} {
		if code, _, _ := runCLI(t, home, bad...); code == 0 {
			t.Fatalf("expected --host rejection for local-only command %v", bad)
		}
	}
}
