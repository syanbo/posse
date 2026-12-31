package daemon

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"posse/internal/cheatsheet"
	"posse/internal/history"
	"posse/internal/rpc"
)

func TestDesktopAntigravityCheatsheetReadsTargetSkills(t *testing.T) {
	d, w := newTestDaemon(t)
	d.cfg.HistoryRoots = &history.Roots{Home: t.TempDir()}
	extra := t.TempDir()
	file := filepath.Join(extra, ".agents", "skills", "target-agy", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("---\nname: target-agy\ndescription: Remote skill\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "cat"}, "antigravity", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.agyDir, s.agyDirs = w.Path, []string{extra}
	s.mu.Unlock()
	socket := desktopServer(t, d)
	params, err := json.Marshal(map[string]string{"terminal": s.ID, "agent": "antigravity"})
	if err != nil {
		t.Fatal(err)
	}
	var got cheatsheet.TerminalInfo
	if err := rpc.Call(t.Context(), socket, "desktop.call", rpc.DesktopCall{
		Desktop: rpc.DesktopIdentity{ClientID: "viewer", InstanceID: d.instanceID},
		Method:  "terminal.cheatsheet",
		Params:  params,
	}, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Skills) != 1 || got.Skills[0].Name != "target-agy" {
		t.Fatalf("target skills = %+v", got.Skills)
	}
}

func TestTerminalCheatsheetNormalizesAgentAlias(t *testing.T) {
	d, w := newTestDaemon(t)
	d.cfg.HistoryRoots = &history.Roots{Home: t.TempDir()}
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "cat"}, "antigravity", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.terminalCheatsheetInfo(t.Context(), s.ID, "agy"); err != nil {
		t.Fatalf("alias agy should match antigravity terminal: %v", err)
	}
	if _, err := d.terminalCheatsheetInfo(t.Context(), s.ID, " Antigravity "); err != nil {
		t.Fatalf("mixed-case Antigravity should match antigravity terminal: %v", err)
	}
	assertCode := func(err error, want string) {
		t.Helper()
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != want {
			t.Fatalf("err = %v, want rpc code %q", err, want)
		}
	}
	if _, err := d.terminalCheatsheetInfo(t.Context(), s.ID, ""); err == nil {
		t.Fatal("empty agent without autoAgent should return conflict error")
	} else {
		assertCode(err, rpc.CodeConflict)
	}
	if _, err := d.terminalCheatsheetInfo(t.Context(), s.ID, "claude"); err == nil {
		t.Fatal("mismatched agent should return conflict error")
	} else {
		assertCode(err, rpc.CodeConflict)
	}

	// autoAgent=true 经 RPC 路由自动识别运行中终端的 agent，且不会唤醒不存在/非运行终端。
	rawAuto, _ := json.Marshal(map[string]any{"terminal": s.ID, "autoAgent": true})
	if _, err := d.terminalCheatsheet(t.Context(), rawAuto); err != nil {
		t.Fatalf("autoAgent on running agent terminal failed: %v", err)
	}
	rawMissing, _ := json.Marshal(map[string]any{"terminal": "t_missing", "autoAgent": true})
	if _, err := d.terminalCheatsheet(t.Context(), rawMissing); err == nil {
		t.Fatal("autoAgent on missing terminal should fail")
	} else {
		assertCode(err, rpc.CodeNotFound)
	}

	shellTerm, err := d.startTerminal(w, []string{"/bin/sh", "-c", "cat"}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	rawShell, _ := json.Marshal(map[string]any{"terminal": shellTerm.ID, "autoAgent": true})
	if _, err := d.terminalCheatsheet(t.Context(), rawShell); err == nil {
		t.Fatal("autoAgent on non-agent shell terminal should return bad_request")
	} else {
		assertCode(err, rpc.CodeBadRequest)
	}
}
