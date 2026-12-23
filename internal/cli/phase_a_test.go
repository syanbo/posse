package cli

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
	"posse/internal/lark"
	"posse/internal/plugin"
	"posse/internal/rpc"
	"posse/internal/store"
)

type recordedCall struct {
	Method string
	Params map[string]any
}

func startMockDaemon(t *testing.T, handlers map[string]func(json.RawMessage) (any, error)) (string, *[]recordedCall) {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "posse-cli-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(home) })
	sock := filepath.Join(home, "possed.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})
	var calls []recordedCall
	srv := rpc.NewServer()
	for method, fn := range handlers {
		m, h := method, fn
		srv.Handle(m, func(_ context.Context, raw json.RawMessage) (any, error) {
			var p map[string]any
			if len(raw) > 0 {
				_ = json.Unmarshal(raw, &p)
			}
			calls = append(calls, recordedCall{Method: m, Params: p})
			return h(raw)
		})
	}
	go srv.Serve(ctx, ln)
	return home, &calls
}

func runCLI(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut strings.Builder
	code := runMainForTest(args, home, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestPhaseASquadAndBotAndDiscussionCommands(t *testing.T) {
	t.Setenv("POSSE_TERMINAL_ID", "t_caller1")
	home, calls := startMockDaemon(t, map[string]func(json.RawMessage) (any, error){
		"squad.list": func(json.RawMessage) (any, error) {
			return map[string]any{"squads": []store.Squad{{ID: "sq_1", Name: "Core", Description: "old desc", Mode: "pipeline", BotIDs: []string{"b_1", "b_2"}, LeadBotID: "b_1", AutoHandoff: true}}}, nil
		},
		"squad.presets": func(json.RawMessage) (any, error) {
			return map[string]any{"added": []store.Squad{{ID: "sq_p", Name: "Delivery"}}, "squads": []store.Squad{{ID: "sq_p", Name: "Delivery"}}}, nil
		},
		"squad.save": func(raw json.RawMessage) (any, error) {
			var p struct {
				ID          string   `json:"id"`
				Name        string   `json:"name"`
				Description string   `json:"description"`
				Mode        string   `json:"mode"`
				BotIDs      []string `json:"roleIds"`
				LeadBotID   string   `json:"leadRoleId"`
				AutoHandoff bool     `json:"autoHandoff"`
				Caller      string   `json:"caller"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.Caller != "t_caller1" {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "missing caller")
			}
			id := p.ID
			if id == "" {
				id = "sq_new"
			}
			return store.Squad{ID: id, Name: p.Name, Description: p.Description, Mode: p.Mode, BotIDs: p.BotIDs, LeadBotID: p.LeadBotID, AutoHandoff: p.AutoHandoff}, nil
		},
		"squad.delete": func(raw json.RawMessage) (any, error) {
			return map[string]string{"deleted": "sq_1"}, nil
		},
		"squad.launch": func(raw json.RawMessage) (any, error) {
			return map[string]any{
				"discussion": store.Discussion{Key: "d_9", Title: "Launch"},
				"members":    []store.Member{{ID: "m_1"}},
			}, nil
		},
		"bot.discover": func(raw json.RawMessage) (any, error) {
			return map[string]any{"dir": "/tmp/ws", "bots": []map[string]any{{"name": "Reviewer", "agent": "claude", "source": ".posse/bots/reviewer.md"}}}, nil
		},
		"bot.generate": func(raw json.RawMessage) (any, error) {
			return map[string]any{"role": store.Bot{ID: "b_gen", Name: "QA", Agent: "codex", Permission: "readonly"}, "generator": "codex"}, nil
		},
		"bot.usage": func(raw json.RawMessage) (any, error) {
			return map[string]any{"botId": "b_1", "discussions": []any{}, "squads": []any{}, "schedules": []any{}, "larkBots": []any{}, "terminals": []any{}}, nil
		},
		"bot.chat.create": func(raw json.RawMessage) (any, error) {
			return map[string]any{"discussion": store.Discussion{Key: "d_c1", Title: "Chat 1"}, "member": store.Member{ID: "m_1"}, "created": true}, nil
		},
		"bot.chat.workspace": func(raw json.RawMessage) (any, error) {
			return map[string]any{"updated": true}, nil
		},
		"bot.chat.config": func(raw json.RawMessage) (any, error) {
			return map[string]any{"updated": true}, nil
		},
		"discussion.show": func(raw json.RawMessage) (any, error) {
			return map[string]any{"discussion": discussionInfo{Key: "d_1", Title: "Old Title", Description: "Old Desc"}}, nil
		},
		"discussion.update": func(raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			if p["title"] != "Old Title" || p["description"] != "New Desc" {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "expected merged title/desc, got %v", p)
			}
			return discussionInfo{Key: "d_1", Title: "Old Title", Description: "New Desc"}, nil
		},
		"discussion.interrupt_prev": func(raw json.RawMessage) (any, error) {
			return discExec{ID: "x_2", State: "queued"}, nil
		},
		"discussion.queue.reorder": func(raw json.RawMessage) (any, error) {
			return map[string]any{"executions": []discExec{{ID: "x_2"}, {ID: "x_1"}}}, nil
		},
		"discussion.execution.trace": func(raw json.RawMessage) (any, error) {
			return store.ExecTrace{ExecID: "x_1", Agent: "claude", EventCount: 5, Finalized: true}, nil
		},
	})

	cases := [][]string{
		{"bot", "squad", "list", "--json"},
		{"bot", "squad", "presets", "--json"},
		{"bot", "squad", "save", "--name", "Alpha", "--mode", "parallel", "--bot", "b_1", "--bot", "b_2", "--json"},
		{"bot", "squad", "save", "--id", "sq_1", "--desc", "updated desc", "--json"},
		{"bot", "squad", "rm", "sq_1", "--json"},
		{"bot", "squad", "launch", "sq_1", "--workspace", "w_1", "--title", "Sprint", "--isolate-worktrees", "--json"},
		{"bot", "discover", "--workspace", "w_1", "--json"},
		{"bot", "generate", "QA engineer", "--locale", "en", "--json"},
		{"bot", "usage", "b_1", "--json"},
		{"bot", "chat", "create", "b_1", "--workspace", "w_1", "--title", "Sub", "--json"},
		{"bot", "chat", "workspace", "d_c1", "w_2", "--json"},
		{"bot", "chat", "config", "d_c1", "--model", "opus", "--effort", "high", "--json"},
		{"discussion", "update", "d_1", "--description", "New Desc", "--json"},
		{"discussion", "interrupt", "x_2", "--prev", "x_1", "--json"},
		{"discussion", "reorder", "d_1", "--member", "m_1", "x_2", "x_1", "--json"},
		{"discussion", "trace", "x_1", "--json"},
	}
	for _, args := range cases {
		code, out, errOut := runCLI(t, home, args...)
		if code != 0 {
			t.Fatalf("args %v failed (code %d): out=%s err=%s", args, code, out, errOut)
		}
		var env map[string]any
		if err := json.Unmarshal([]byte(out), &env); err != nil || env["ok"] != true {
			t.Fatalf("args %v invalid json ok=true: %s", args, out)
		}
	}

	// 验证 squad save --id 合并保留了既有字段
	var foundMerge bool
	for _, c := range *calls {
		if c.Method == "squad.save" && c.Params["id"] == "sq_1" {
			foundMerge = true
			if c.Params["name"] != "Core" || c.Params["description"] != "updated desc" || c.Params["leadRoleId"] != "b_1" {
				t.Fatalf("squad save --id did not merge properly: %+v", c.Params)
			}
		}
	}
	if !foundMerge {
		t.Fatal("expected squad.save --id call")
	}

	// 错误路径：参数不足
	for _, bad := range [][]string{
		{"bot", "squad", "rm"},
		{"bot", "squad", "launch", "sq_1"},
		{"bot", "usage"},
		{"bot", "chat", "config", "d_c1"},
		{"discussion", "update", "d_1"},
		{"discussion", "reorder", "d_1"},
		{"discussion", "trace"},
	} {
		code, _, _ := runCLI(t, home, bad...)
		if code == 0 {
			t.Fatalf("expected non-zero exit for invalid args %v", bad)
		}
	}
}

func TestPhaseATerminalAndMiscCommands(t *testing.T) {
	t.Setenv("POSSE_TERMINAL_ID", "t_self")
	home, _ := startMockDaemon(t, map[string]func(json.RawMessage) (any, error){
		"daemon.memory": func(json.RawMessage) (any, error) {
			return rpc.DaemonMemoryResult{TotalKB: 2048}, nil
		},
		"awake.set": func(json.RawMessage) (any, error) {
			return map[string]any{"mode": "display"}, nil
		},
		"project.reorder": func(json.RawMessage) (any, error) {
			return []projectInfo{{ID: "p_2"}, {ID: "p_1"}}, nil
		},
		"workspace.relocate": func(json.RawMessage) (any, error) {
			return workspaceInfo{ID: "w_1", Label: "p/w", Path: "/tmp/new"}, nil
		},
		"trace.forget": func(json.RawMessage) (any, error) {
			return map[string]int{"forgotten": 2}, nil
		},
		"terminal.rename": func(json.RawMessage) (any, error) {
			return terminalInfo{ID: "t_1"}, nil
		},
		"terminal.pin": func(json.RawMessage) (any, error) {
			return map[string]any{"pinned": true}, nil
		},
		"terminal.park": func(json.RawMessage) (any, error) {
			return map[string]any{"closed": "t_1", "parked": true}, nil
		},
		"terminal.resume": func(json.RawMessage) (any, error) {
			return terminalInfo{ID: "t_1", Running: true}, nil
		},
		"terminal.restart": func(json.RawMessage) (any, error) {
			return terminalInfo{ID: "t_1", Running: true}, nil
		},
		"terminal.clear": func(json.RawMessage) (any, error) {
			return terminalInfo{ID: "t_1", Running: true}, nil
		},
		"terminal.seen": func(json.RawMessage) (any, error) {
			return map[string]any{}, nil
		},
		"terminal.get": func(json.RawMessage) (any, error) {
			return terminalInfo{ID: "t_1", Agent: "claude", Running: true}, nil
		},
		"terminal.cheatsheet": func(raw json.RawMessage) (any, error) {
			var p struct{ Agent string }
			_ = json.Unmarshal(raw, &p)
			if p.Agent != "claude" {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "expected auto-detected agent claude, got %q", p.Agent)
			}
			return cheatsheet.TerminalInfo{Version: "1.0.0"}, nil
		},
		"agent.models": func(json.RawMessage) (any, error) {
			return agent.ModelList{Agent: "claude", Models: []agent.ModelOption{{ID: "claude-opus-5-5", Default: true}}}, nil
		},
		"usage.refresh": func(json.RawMessage) (any, error) {
			return usageStatusOut{}, nil
		},
		"history.trash": func(json.RawMessage) (any, error) {
			return map[string]bool{"trashed": true}, nil
		},
		"lark.status": func(json.RawMessage) (any, error) {
			return map[string]any{"revision": 3, "statuses": []lark.BotStatus{{ID: "lb_1", Running: true}}}, nil
		},
		"lark.bots.list": func(json.RawMessage) (any, error) {
			return map[string]any{"bots": []lark.BotConfig{{ID: "lb_1", Name: "Ops"}}}, nil
		},
		"lark.bots.chat.senders": func(json.RawMessage) (any, error) {
			return lark.ChatSendersResult{Senders: []lark.ChatSender{{ID: "ou_1", Name: "Alice", SenderType: "user"}}}, nil
		},
		"schedule.larkTargets": func(json.RawMessage) (any, error) {
			return []map[string]any{{"botId": "lb_1", "botName": "Ops", "chatId": "oc_1", "label": "Ops / Group"}}, nil
		},
		"schedule.markRead": func(json.RawMessage) (any, error) {
			return map[string]bool{"ok": true}, nil
		},
		"plugin.devices": func(json.RawMessage) (any, error) {
			return map[string]any{"devices": []plugin.DeviceInfo{{PluginID: "ios", Platform: "ios", ID: "sim-1", State: "booted", Kind: "simulator", Name: "iPhone"}}}, nil
		},
		"plugin.deviceAction": func(json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		},
		"plugin.setSettings": func(raw json.RawMessage) (any, error) {
			var p struct {
				ID       string         `json:"id"`
				Settings map[string]any `json:"settings"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.Settings["enabled"] != true || p.Settings["limit"] != float64(5) || p.Settings["keep"] != "yes" {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "unexpected merged settings: %+v", p.Settings)
			}
			return map[string]bool{"ok": true}, nil
		},
	})

	// 创建本地测试插件用于验证 plugin config get / set 的读取合并与类型校验
	plugDir := filepath.Join(home, "plugins", "demo")
	if err := os.MkdirAll(plugDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifestJSON := `{"schemaVersion":1,"id":"demo","name":"Demo","version":"0.1.0","contributes":{"settings":[{"key":"enabled","title":"Enabled","type":"bool","default":false},{"key":"limit","title":"Limit","type":"number","min":1,"max":10},{"key":"keep","title":"Keep","type":"string"}]}}`
	if err := os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	stateJSON := `{"plugins":{"demo":{"enabled":true,"source":"local","settings":{"keep":"yes"}}}}`
	if err := os.WriteFile(filepath.Join(home, "plugins.json"), []byte(stateJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// 验证破坏性终端命令针对自身终端必须显式传 --self
	for _, selfCmd := range [][]string{
		{"terminal", "park", "t_self"},
		{"terminal", "restart", "t_self"},
		{"terminal", "clear", "t_self"},
	} {
		code, _, errOut := runCLI(t, home, selfCmd...)
		if code == 0 || !strings.Contains(errOut, "--self") {
			t.Fatalf("expected --self refusal for %v, got code=%d err=%s", selfCmd, code, errOut)
		}
	}

	cases := [][]string{
		{"daemon", "memory", "--expand", "t_1", "--json"},
		{"daemon", "awake", "display", "--json"},
		{"project", "reorder", "p_2", "p_1", "--json"},
		{"workspace", "relocate", "w_1", "/tmp", "--json"},
		{"trace", "forget", "/tmp/a", "/tmp/b", "--json"},
		{"terminal", "rename", "t_1", "Build", "--json"},
		{"terminal", "rename", "t_1", "--clear", "--json"},
		{"terminal", "pin", "t_1", "--json"},
		{"terminal", "unpin", "t_1", "--if-not-parked", "--json"},
		{"terminal", "park", "t_self", "--self", "--json"},
		{"terminal", "resume", "t_1", "--json"},
		{"terminal", "restart", "t_self", "--self", "--json"},
		{"terminal", "clear", "t_self", "--self", "--json"},
		{"terminal", "seen", "t_1", "--json"},
		{"terminal", "cheatsheet", "t_1", "--json"},
		{"agent", "models", "claude", "--refresh", "--json"},
		{"usage", "refresh", "--agent", "codex", "--no-force", "--json"},
		{"history", "trash", "s_1", "--path", "/tmp/s_1.jsonl", "--json"},
		{"lark", "status", "--json"},
		{"lark", "chat", "senders", "Ops", "oc_1", "--json"},
		{"schedule", "lark-targets", "--json"},
		{"schedule", "mark-read", "sc_1", "--json"},
		{"schedule", "mark-read", "--run", "sr_1", "--unread", "--json"},
		{"plugin", "config", "get", "demo", "--json"},
		{"plugin", "config", "set", "demo", "enabled=true", "limit=5", "--json"},
		{"plugin", "devices", "--json"},
		{"plugin", "device", "ios", "device.boot", "--payload", `{"id":"sim-1"}`, "--json"},
	}
	for _, args := range cases {
		code, out, errOut := runCLI(t, home, args...)
		if code != 0 {
			t.Fatalf("args %v failed (code %d): out=%s err=%s", args, code, out, errOut)
		}
		var env map[string]any
		if err := json.Unmarshal([]byte(out), &env); err != nil || env["ok"] != true {
			t.Fatalf("args %v invalid json ok=true: %s", args, out)
		}
	}

	// 验证 plugin config set 类型越界与非法 action 被本地拒绝
	if code, _, _ := runCLI(t, home, "plugin", "config", "set", "demo", "limit=99"); code == 0 {
		t.Fatal("expected out-of-range plugin setting to fail")
	}
	if code, _, _ := runCLI(t, home, "plugin", "device", "ios", "device.invalid"); code == 0 {
		t.Fatal("expected unsupported device action to fail")
	}
}
