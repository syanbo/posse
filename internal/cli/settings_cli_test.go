package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/agent"
	"posse/internal/daemon"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/internal/snippets"
	"posse/internal/store"
	"posse/internal/tslink"
)

func TestCLIConfigCommands(t *testing.T) {
	var lastConfigSet map[string]any
	home, _ := startMockDaemon(t, map[string]func(json.RawMessage) (any, error){
		"config.set": func(raw json.RawMessage) (any, error) {
			_ = json.Unmarshal(raw, &lastConfigSet)
			return daemon.AgentConfigState{
				Permissions:              agent.PermissionAsk,
				Disabled:                 []string{"grok"},
				Order:                    agent.Known,
				RestoreAll:               true,
				HistoryRecall:            true,
				InlineImages:             false,
				ChatDir:                  agent.DefaultChatDir(),
				DefaultChatDir:           agent.DefaultChatDir(),
				WorktreeDir:              agent.DefaultWorktreeDir(os.TempDir()),
				DefaultWorktreeDir:       agent.DefaultWorktreeDir(os.TempDir()),
				WorkerIdleMinutes:        30,
				DefaultWorkerIdleMinutes: 30,
			}, nil
		},
	})

	// 1. config list / get 默认值
	code, out, errOut := runCLI(t, home, "config", "list", "--json")
	if code != 0 || !strings.Contains(out, `"default-session-view"`) || !strings.Contains(out, `"worktree-dir"`) {
		t.Fatalf("config list failed: code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, errOut = runCLI(t, home, "config", "list", "--scope", "ui")
	if code != 0 || !strings.Contains(out, "default-session-view") || strings.Contains(out, "permissions") {
		t.Fatalf("config list --scope ui failed: code=%d out=%s err=%s", code, out, errOut)
	}

	// 2. ui 层配置写入与重置
	code, out, errOut = runCLI(t, home, "config", "set", "default-session-view", "chat", "--json")
	if code != 0 || !strings.Contains(out, `"chat"`) {
		t.Fatalf("config set default-session-view chat failed: code=%d out=%s err=%s", code, out, errOut)
	}
	code, out, _ = runCLI(t, home, "config", "get", "default-session-view")
	if code != 0 || strings.TrimSpace(out) != "chat" {
		t.Fatalf("config get default-session-view = (%d, %q), want chat", code, out)
	}
	code, _, errOut = runCLI(t, home, "config", "set", "auto-save-idle-sec", "15")
	if code != 0 {
		t.Fatalf("config set auto-save-idle-sec 15 failed: err=%s", errOut)
	}
	code, _, errOut = runCLI(t, home, "config", "set", "close-confirm", "false")
	if code != 0 {
		t.Fatalf("config set close-confirm false failed: err=%s", errOut)
	}
	rawUI, err := readUIStateRaw(home)
	if err != nil {
		t.Fatalf("readUIStateRaw: %v", err)
	}
	if rawUI["defaultSessionView"] != "chat" || rawUI["closeNoConfirm"] != true || rawInt(rawUI, "autoSaveIdleSec") != 15 {
		t.Fatalf("unexpected ui.json contents: %+v", rawUI)
	}

	code, _, errOut = runCLI(t, home, "config", "reset", "default-session-view")
	if code != 0 {
		t.Fatalf("config reset default-session-view failed: err=%s", errOut)
	}
	rawUI, _ = readUIStateRaw(home)
	if _, exists := rawUI["defaultSessionView"]; exists {
		t.Fatalf("expected defaultSessionView deleted after reset, got %+v", rawUI)
	}

	// 3. agent 层配置经由 daemon config.set RPC，且 inline-images 同步 ui.json
	code, _, errOut = runCLI(t, home, "config", "set", "inline-images", "false", "--json")
	if code != 0 {
		t.Fatalf("config set inline-images false failed: err=%s", errOut)
	}
	if lastConfigSet["key"] != "inline-images" || lastConfigSet["value"] != false {
		t.Fatalf("unexpected config.set payload: %+v", lastConfigSet)
	}
	rawUI, _ = readUIStateRaw(home)
	if rawUI["termInlineImagesOff"] != true {
		t.Fatalf("expected termInlineImagesOff=true synced to ui.json, got %+v", rawUI)
	}

	// 4. 参数校验失败
	for _, bad := range [][]string{
		{"config", "get", "nonexistent"},
		{"config", "set", "default-session-view", "invalid"},
		{"config", "set", "auto-save-idle-sec", "7"},
		{"config", "set", "permissions", "root"},
		{"config", "set", "worker-idle-minutes", "-1"},
	} {
		code, _, _ := runCLI(t, home, bad...)
		if code == 0 {
			t.Fatalf("expected non-zero exit for %v", bad)
		}
	}
}

func TestCLISessionSnippetsUsageDiscussionDeskTailscale(t *testing.T) {
	pct := 42
	home, calls := startMockDaemon(t, map[string]func(json.RawMessage) (any, error){
		"session.chat.permission": func(raw json.RawMessage) (any, error) {
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			if p["terminal"] != "t_1" || p["permission"] != "ask" || p["detach"] != true {
				return nil, rpc.Errorf(rpc.CodeBadRequest, "bad params: %+v", p)
			}
			return rpc.SessionChatPermissionResult{Terminal: "t_1", Permission: "ask", Restarted: true, Detached: true}, nil
		},
		"session.chat.context": func(raw json.RawMessage) (any, error) {
			return rpc.SessionChatContextResult{
				Terminal: "t_1", Agent: "claude", Model: "sonnet", Known: true,
				TotalTokens: 42000, MaxTokens: 100000, Percent: &pct,
				Categories: []rpc.SessionChatContextCategory{{ID: "messages", Name: "Messages", Tokens: 30000, Kind: "used"}},
			}, nil
		},
		"session.chat.page": func(raw json.RawMessage) (any, error) {
			return rpc.SessionChatPageResult{
				Terminal: "t_1", Agent: "claude", SessionID: "s_1",
				Messages: []history.ChatMessage{{ID: "m1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "hello"}}}},
			}, nil
		},
		"session.chat.pending": func(raw json.RawMessage) (any, error) {
			return rpc.SessionChatPendingResult{Pending: true}, nil
		},
		"session.chat.send": func(raw json.RawMessage) (any, error) {
			return rpc.SessionChatSendResult{Terminal: "t_1", Sent: true}, nil
		},
		"session.chat.queue.enqueue": func(raw json.RawMessage) (any, error) {
			return rpc.SessionChatQueueResult{
				Terminal: "t_1", ItemID: "q_1",
				Queue: rpc.SessionChatQueueState{Items: []rpc.SessionChatQueueItem{{ID: "q_1", Text: "follow up"}}},
			}, nil
		},
		"session.chat.queue.remove": func(raw json.RawMessage) (any, error) {
			return rpc.SessionChatQueueResult{Terminal: "t_1", ItemID: "q_1"}, nil
		},
		"session.chat.queue.sendNow": func(raw json.RawMessage) (any, error) {
			return rpc.SessionChatQueueResult{Terminal: "t_1", ItemID: "q_1"}, nil
		},
		"session.chat.queue.resume": func(raw json.RawMessage) (any, error) {
			return rpc.SessionChatQueueResult{Terminal: "t_1"}, nil
		},
		"snippets.list": func(raw json.RawMessage) (any, error) {
			return snippets.ListResult{Rev: 1, Items: []snippets.Item{{ID: "sn_1", Title: "Review", Text: "Please review", Pinned: true}}}, nil
		},
		"snippets.save": func(raw json.RawMessage) (any, error) {
			return snippets.MutateResult{Rev: 2, Item: &snippets.Item{ID: "sn_2", Title: "Test", Text: "Run tests"}}, nil
		},
		"snippets.delete": func(raw json.RawMessage) (any, error) {
			return snippets.MutateResult{Rev: 3, Items: []snippets.Item{}}, nil
		},
		"snippets.reorder": func(raw json.RawMessage) (any, error) {
			return snippets.MutateResult{Rev: 4, Items: []snippets.Item{{ID: "sn_1"}, {ID: "sn_2"}}}, nil
		},
		"usage.set": func(raw json.RawMessage) (any, error) {
			return map[string]any{"usages": []any{}, "off": false, "cursorOff": true, "codexOff": false}, nil
		},
		"discussion.permission.decide": func(raw json.RawMessage) (any, error) {
			return map[string]any{"decided": true}, nil
		},
		"discussion.attachments": func(raw json.RawMessage) (any, error) {
			return map[string]any{"dir": "/tmp/att", "items": []any{}}, nil
		},
		"discussion.queue.enqueue": func(raw json.RawMessage) (any, error) {
			return map[string]any{"discussion": "d_1", "queuedDrafts": []store.DiscQueuedMessage{{ID: "dq_1", Body: "later"}}}, nil
		},
		"discussion.queue.recall": func(raw json.RawMessage) (any, error) {
			return map[string]any{"discussion": "d_1", "recalledToken": "tok_1", "queuedDrafts": []any{}}, nil
		},
		"discussion.queue.remove": func(raw json.RawMessage) (any, error) {
			return map[string]any{"discussion": "d_1", "queuedDrafts": []any{}}, nil
		},
		"discussion.queue.sendNow": func(raw json.RawMessage) (any, error) {
			return map[string]any{"discussion": "d_1", "message": discMsg{ID: "m_9", Seq: 9}, "queuedDrafts": []any{}}, nil
		},
		"discussion.queue.resume": func(raw json.RawMessage) (any, error) {
			return map[string]any{"discussion": "d_1", "queuedDrafts": []any{}}, nil
		},
		"desk.stop": func(raw json.RawMessage) (any, error) {
			return map[string]bool{"stopped": true}, nil
		},
		"tailscale.peers": func(raw json.RawMessage) (any, error) {
			return map[string]any{"peers": []tslink.PeerInfo{{
				ID: "p1", HostName: "mac-mini", IP: "100.64.0.2", OS: "macOS", Online: true, SameUser: true,
				Route: tslink.PeerRoute{Kind: tslink.RouteDirect, Addr: "192.168.1.5:41641"},
			}}}, nil
		},
	})

	txtFile := filepath.Join(t.TempDir(), "snip.txt")
	if err := os.WriteFile(txtFile, []byte("Run full tests"), 0o600); err != nil {
		t.Fatal(err)
	}

	okCases := [][]string{
		{"session", "permission", "t_1", "--detach", "--json"},
		{"session", "context", "t_1"},
		{"session", "page", "t_1", "--limit", "10"},
		{"session", "pending", "t_1", "hello"},
		{"session", "send", "t_1", "--text", "hi", "--enter"},
		{"session", "queue", "enqueue", "t_1", "--text", "follow up"},
		{"session", "queue", "remove", "t_1", "q_1"},
		{"session", "queue", "send-now", "t_1", "q_1"},
		{"session", "queue", "resume", "t_1"},
		{"snippets", "list"},
		{"snippets", "save", "--title", "Test", "--text-file", txtFile, "--pinned"},
		{"snippets", "rm", "sn_2"},
		{"snippets", "reorder", "sn_1", "sn_2", "--pinned", "sn_1"},
		{"usage", "set", "--enable", "--grok-cloud", "false", "--codex", "true"},
		{"discussion", "permission", "perm_1", "--allow-round"},
		{"discussion", "attachments", "d_1"},
		{"discussion", "queue", "enqueue", "d_1", "--to", "Bot", "later"},
		{"discussion", "queue", "recall", "d_1", "dq_1"},
		{"discussion", "queue", "rm", "d_1", "dq_1"},
		{"discussion", "queue", "send-now", "d_1", "dq_1"},
		{"discussion", "queue", "resume", "d_1"},
		{"desk", "stop"},
		{"mobile", "tailscale", "peers", "--same-user"},
	}
	for _, argv := range okCases {
		code, out, errOut := runCLI(t, home, argv...)
		if code != 0 {
			t.Fatalf("posse %v failed (code=%d): out=%q err=%q", argv, code, out, errOut)
		}
	}
	if len(*calls) != len(okCases) {
		t.Fatalf("recorded %d RPC calls, want %d", len(*calls), len(okCases))
	}

	// 参数校验错误路径
	badCases := [][]string{
		{"session", "permission", "t_1", "--mode", "skip", "--detach"},
		{"session", "permission", "t_1", "--mode", "readonly"},
		{"usage", "set"},
		{"usage", "set", "--enable", "--disable"},
		{"discussion", "permission", "perm_1"},
		{"discussion", "permission", "perm_1", "--allow", "--deny"},
		{"snippets", "save"},
	}
	for _, argv := range badCases {
		code, _, _ := runCLI(t, home, argv...)
		if code == 0 {
			t.Fatalf("expected non-zero exit for invalid args %v", argv)
		}
	}

	// 跨机 --host 白名单校验
	for _, allowed := range []string{"trace list", "trace forget", "history brief", "history read", "history index", "bot list", "discussion list", "discussion attachments", "snippets list", "profile", "usage set", "direct status", "plugin reload"} {
		if !allowsRemoteHost(allowed) {
			t.Fatalf("expected %q to allow --host", allowed)
		}
	}
	for _, denied := range []string{"config set", "session permission", "session send", "discussion permission", "snippets save", "desk stop"} {
		if allowsRemoteHost(denied) {
			t.Fatalf("expected %q to stay local-only (disallowed for --host)", denied)
		}
	}
}
