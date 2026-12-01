package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestTerminalRestartPreservesIdentityAndResumesSession(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	installFakeAgent(t, "claude")

	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 100, 32, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cur := d.liveSession(s.ID); cur != nil {
			cur.Close(time.Second)
		}
	}()
	oldPID := s.Pid()
	s.SetAgent(host.AgentState{SessionID: "sid-restart-1", Title: "My Session", Status: agent.StatusIdle, At: time.Now()})
	call(t, d.terminalRename, map[string]any{"terminal": s.ID, "name": "Pinned Custom"})
	call(t, d.terminalPin, map[string]any{"terminal": s.ID, "pinned": true})

	raw, _ := json.Marshal(map[string]any{"terminal": s.ID})
	v, err := d.terminalRestart(context.Background(), raw)
	if err != nil {
		t.Fatalf("terminalRestart failed: %v", err)
	}
	info := v.(terminalInfo)
	if info.ID != s.ID || !info.Running || info.RunGen != 2 {
		t.Fatalf("unexpected restarted info: %+v", info)
	}
	if info.Name != "Pinned Custom" || !info.Pinned || info.Agent != "claude" || info.AgentState == nil || info.AgentState.SessionID != "sid-restart-1" {
		t.Fatalf("restart lost metadata: %+v", info)
	}
	if info.Pid == 0 || info.Pid == oldPID {
		t.Fatalf("expected new PID after restart, old=%d new=%d", oldPID, info.Pid)
	}
	cur := d.liveSession(s.ID)
	if cur == nil || cur == s {
		t.Fatalf("expected new live session for %s", s.ID)
	}
	if cols, rows := cur.Size(); cols != 100 || rows != 32 {
		t.Fatalf("restarted size = %dx%d, want 100x32", cols, rows)
	}

	// 验证重启后的终端命令确实携带 --resume 'sid-restart-1' 与重启横幅。
	joined := strings.Join(info.Command, " ")
	if !strings.Contains(joined, "--resume 'sid-restart-1'") {
		t.Fatalf("expected --resume 'sid-restart-1' in restarted command, got %q", joined)
	}
}

func TestTerminalRestartShellDisabledAndParked(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	installFakeAgent(t, "claude")
	d, w := newTestDaemon(t)
	d.launcher = agent.Launcher{Exe: "/bin/true", Home: d.cfg.Home}

	// 1. 普通 shell 原地重启，保留 ID 且递增 RunGen。
	plain, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cur := d.liveSession(plain.ID); cur != nil {
			cur.Close(time.Second)
		}
	}()
	rawPlain, _ := json.Marshal(map[string]any{"terminal": plain.ID})
	vPlain, err := d.terminalRestart(context.Background(), rawPlain)
	if err != nil {
		t.Fatalf("shell restart failed: %v", err)
	}
	if info := vPlain.(terminalInfo); info.ID != plain.ID || info.RunGen != 2 || !info.Running || info.Agent != "" {
		t.Fatalf("unexpected shell restart info: %+v", info)
	}

	// 2. Agent 被禁用时重启失败，且绝不关闭仍在运行的原终端。
	ag, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer ag.Close(time.Second)
	if err := agent.SetEnabled(d.cfg.Home, "claude", false); err != nil {
		t.Fatal(err)
	}
	rawAg, _ := json.Marshal(map[string]any{"terminal": ag.ID})
	if _, err := d.terminalRestart(context.Background(), rawAg); err == nil {
		t.Fatal("expected restart to fail when agent is disabled")
	}
	if !ag.Running() || d.liveSession(ag.ID) != ag {
		t.Fatal("failed restart must leave existing running terminal alive")
	}

	// 3. 已固定休眠（parked）的终端拒绝重启并提示直接打开继续。
	if err := agent.SetEnabled(d.cfg.Home, "claude", true); err != nil {
		t.Fatal(err)
	}
	rawPark, _ := json.Marshal(map[string]any{"terminal": ag.ID})
	if _, err := d.terminalPark(context.Background(), rawPark); err != nil {
		t.Fatalf("terminalPark failed: %v", err)
	}
	_, err = d.terminalRestart(context.Background(), rawAg)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
		t.Fatalf("expected conflict on parked terminal restart, got %v", err)
	}
}
