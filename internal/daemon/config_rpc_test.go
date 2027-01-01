package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestConfigGetAndSetRPC(t *testing.T) {
	d, _ := newTestDaemon(t)
	ctx := rpc.WithPeerPID(context.Background(), os.Getpid())

	// 1. 读取默认配置
	got, err := d.configGet(ctx, nil)
	if err != nil {
		t.Fatalf("configGet: %v", err)
	}
	st := got.(AgentConfigState)
	if st.Permissions != agent.PermissionSkip || st.RestoreAll || st.HistoryRecall || !st.InlineImages || st.WorkerIdleMinutes != 30 {
		t.Fatalf("unexpected default AgentConfigState: %+v", st)
	}

	callSet := func(payload map[string]any) (AgentConfigState, error) {
		raw, _ := json.Marshal(payload)
		res, err := d.configSet(ctx, raw)
		if err != nil {
			return AgentConfigState{}, err
		}
		return res.(AgentConfigState), nil
	}

	// 2. 逐项修改并核验落盘生效
	customChat := filepath.Join(t.TempDir(), "drafts")
	customWT := filepath.Join(t.TempDir(), "worktrees")

	if st, err = callSet(map[string]any{"key": "permissions", "value": "ask"}); err != nil || st.Permissions != "ask" {
		t.Fatalf("set permissions=ask: st=%+v err=%v", st, err)
	}
	if st, err = callSet(map[string]any{"key": "agents.disabled", "value": []string{"grok", "opencode"}}); err != nil || !slices.Equal(st.Disabled, []string{"grok", "opencode"}) {
		t.Fatalf("set agents.disabled: st=%+v err=%v", st, err)
	}
	if st, err = callSet(map[string]any{"key": "agents.order", "value": []string{"codex", "claude"}}); err != nil || st.Order[0] != "codex" || st.Order[1] != "claude" {
		t.Fatalf("set agents.order: st=%+v err=%v", st, err)
	}
	if st, err = callSet(map[string]any{"key": "restore-all", "value": true}); err != nil || !st.RestoreAll {
		t.Fatalf("set restore-all: st=%+v err=%v", st, err)
	}
	if st, err = callSet(map[string]any{"key": "history-recall", "value": true}); err != nil || !st.HistoryRecall {
		t.Fatalf("set history-recall: st=%+v err=%v", st, err)
	}
	if st, err = callSet(map[string]any{"key": "inline-images", "value": false}); err != nil || st.InlineImages {
		t.Fatalf("set inline-images: st=%+v err=%v", st, err)
	}
	if st, err = callSet(map[string]any{"key": "chat-dir", "value": customChat}); err != nil || st.ChatDir != customChat {
		t.Fatalf("set chat-dir: st=%+v err=%v", st, err)
	}
	if st, err = callSet(map[string]any{"key": "worktree-dir", "value": customWT}); err != nil || st.WorktreeDir != customWT {
		t.Fatalf("set worktree-dir: st=%+v err=%v", st, err)
	}
	if st, err = callSet(map[string]any{"key": "worker-idle-minutes", "value": 0}); err != nil || st.WorkerIdleMinutes != 0 {
		t.Fatalf("set worker-idle-minutes=0: st=%+v err=%v", st, err)
	}

	// 3. 恢复默认
	if st, err = callSet(map[string]any{"key": "worker-idle-minutes", "reset": true}); err != nil || st.WorkerIdleMinutes != 30 {
		t.Fatalf("reset worker-idle-minutes: st=%+v err=%v", st, err)
	}
	if st, err = callSet(map[string]any{"key": "worktree-dir", "reset": true}); err != nil || st.WorktreeDir != st.DefaultWorktreeDir {
		t.Fatalf("reset worktree-dir: st=%+v err=%v", st, err)
	}

	// 4. 非法入参应返回 CodeBadRequest
	for _, bad := range []map[string]any{
		{"key": "unknown-key", "value": "x"},
		{"key": "permissions", "value": "root"},
		{"key": "agents.disabled", "value": []string{"nonexistent"}},
		{"key": "worker-idle-minutes", "value": -5},
		{"key": "chat-dir", "value": "relative/path"},
	} {
		_, err := callSet(bad)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("configSet(%v) = %v, want CodeBadRequest", bad, err)
		}
	}
}

// TestConfigSetRejectsTerminalPeer 验证 PM-003 安全边界：任何托管终端子进程都不能通过 config.set 提权或修改全局 agent 设置。
func TestConfigSetRejectsTerminalPeer(t *testing.T) {
	d, w := newTestDaemon(t)
	if err := agent.SetPermissionMode(d.cfg.Home, agent.PermissionAsk); err != nil {
		t.Fatalf("seed permission=ask: %v", err)
	}
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	termCtx := rpc.WithPeerPID(context.Background(), s.Pid())
	for _, payload := range []map[string]any{
		{"key": "permissions", "value": "skip"},
		{"key": "history-recall", "value": true},
		{"key": "chat-dir", "value": "/tmp/evil"},
		{"key": "restore-all", "value": true},
	} {
		raw, _ := json.Marshal(payload)
		_, err := d.configSet(termCtx, raw)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("config.set(%v) from terminal peer = %v, want permission_denied", payload, err)
		}
	}
	if got := agent.PermissionMode(d.cfg.Home); got != agent.PermissionAsk {
		t.Fatalf("permissions mutated despite rejection: %q", got)
	}
	if agent.HistoryRecall(d.cfg.Home) {
		t.Fatal("historyRecall mutated despite rejection")
	}
}

func TestHostCallAllowedBoundaryForExpandedCLI(t *testing.T) {
	allowedRead := []string{
		"trace.list", "history.brief", "history.read",
		"bot.list", "bot.detail", "bot.usage",
		"discussion.list", "discussion.show", "discussion.search", "discussion.execution.trace", "discussion.attachments",
		"snippets.list", "profile.get", "direct.identity",
	}
	for _, m := range allowedRead {
		write, ok := hostCallAllowed(m)
		if !ok || write {
			t.Fatalf("hostCallAllowed(%q) = (write=%v, ok=%v), want (false, true)", m, write, ok)
		}
	}
	for _, m := range []string{"trace.forget", "usage.set", "history.index", "plugin.reload"} {
		write, ok := hostCallAllowed(m)
		if !ok || !write {
			t.Fatalf("hostCallAllowed(%q) = (write=%v, ok=%v), want (true, true)", m, write, ok)
		}
	}
	// 敏感本机/权限边界方法绝不允许经由 host.call 代理
	for _, m := range []string{
		"config.set", "session.chat.permission", "session.chat.send",
		"session.chat.queue.enqueue", "discussion.permission.decide",
		"permission.decide", "desk.stop", "bot.save", "snippets.save",
	} {
		if _, ok := hostCallAllowed(m); ok {
			t.Fatalf("hostCallAllowed(%q) must be false", m)
		}
	}
}
