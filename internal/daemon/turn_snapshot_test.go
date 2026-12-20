package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func initDaemonSnapGitRepo(t *testing.T, dir string) {
	t.Helper()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_TRACE2_EVENT=0", "LC_ALL=C")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init", "-b", "main")
	runGit("config", "user.email", "test@posse.local")
	runGit("config", "user.name", "Posse Test")
	if err := os.WriteFile(filepath.Join(dir, "app.txt"), []byte("v0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "-A")
	runGit("commit", "-m", "init")
}

func TestTurnSnapshotDesktopMethodsRegistered(t *testing.T) {
	if w, ok := rpc.DesktopMethod("terminal.turnSnapshots"); !ok || w {
		t.Fatalf("terminal.turnSnapshots DesktopMethod = (write=%v, ok=%v), want (false, true)", w, ok)
	}
	for _, m := range []string{"terminal.turnUndo", "terminal.turnRedo"} {
		if w, ok := rpc.DesktopMethod(m); !ok || !w {
			t.Fatalf("%s DesktopMethod = (write=%v, ok=%v), want (true, true)", m, w, ok)
		}
	}
}

func newTestDaemonGitWorkspace(t *testing.T, withGit bool) (*Daemon, store.Workspace) {
	t.Helper()
	d, w := newTestDaemon(t)
	repoDir := t.TempDir()
	if withGit {
		initDaemonSnapGitRepo(t, repoDir)
	}
	w.Path = repoDir
	return d, w
}

func TestTurnSnapshotLifecycleMultiTurnUndoRedoAndConflict(t *testing.T) {
	d, w := newTestDaemonGitWorkspace(t, true)

	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(time.Second)

	ctx := context.Background()

	// 1. 无改动轮次不入栈
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if info := d.terminalInfo(s); info.CanUndoTurn || info.CanRedoTurn || info.LastTurnFiles != 0 {
		t.Fatalf("no-op turn should not push snapshot: %+v", info)
	}

	// 2. 第 1 轮有效改动（修改 app.txt + 新增 extra.txt）
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "extra.txt"), []byte("created\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if info := d.terminalInfo(s); !info.CanUndoTurn || info.CanRedoTurn || info.LastTurnFiles != 2 {
		t.Fatalf("after turn 1 terminalInfo = %+v, want CanUndoTurn=true LastTurnFiles=2", info)
	}

	// 3. 第 2 轮有效改动（仅修改 app.txt）
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}

	// 查询 snapshots 列表
	snapsRaw, _ := json.Marshal(rpc.TerminalTurnSnapshotsParams{Terminal: s.ID})
	snapsAny, err := d.terminalTurnSnapshots(ctx, snapsRaw)
	if err != nil {
		t.Fatalf("terminalTurnSnapshots: %v", err)
	}
	snaps := snapsAny.(rpc.TerminalTurnSnapshotsResult)
	if len(snaps.Undo) != 2 || len(snaps.Redo) != 0 {
		t.Fatalf("unexpected snapshots counts: undo=%d redo=%d", len(snaps.Undo), len(snaps.Redo))
	}
	if snaps.Undo[0].FileCount != 2 || snaps.Undo[1].FileCount != 1 {
		t.Fatalf("unexpected file counts: %+v", snaps.Undo)
	}

	// 4. Undo 第 2 轮：应回到 v1 且保留 extra.txt
	undoRaw, _ := json.Marshal(rpc.TerminalTurnRestoreParams{Terminal: s.ID})
	undoAny, err := d.terminalTurnUndo(ctx, undoRaw)
	if err != nil {
		t.Fatalf("undo turn 2: %v", err)
	}
	undoRes := undoAny.(rpc.TerminalTurnRestoreResult)
	if !undoRes.CanUndoTurn || !undoRes.CanRedoTurn || undoRes.LastTurnFiles != 2 || undoRes.RedoTurnFiles != 1 {
		t.Fatalf("unexpected undo result: %+v", undoRes)
	}
	gotApp, _ := os.ReadFile(filepath.Join(w.Path, "app.txt"))
	if string(gotApp) != "v1\n" {
		t.Fatalf("app.txt after undo turn 2 = %q, want v1", string(gotApp))
	}

	// 5. 手工修改工作区，验证 !force 冲突拦截与结构化 Data
	if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte("manual-edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = d.terminalTurnUndo(ctx, undoRaw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
		t.Fatalf("expected rpc.CodeConflict on manual edit, got %v", err)
	}
	var conflictData rpc.TurnSnapshotConflictData
	if err := json.Unmarshal(re.Data, &conflictData); err != nil || len(conflictData.Files) != 1 || conflictData.Files[0].Path != "app.txt" {
		t.Fatalf("unexpected conflict data: raw=%s parsed=%+v err=%v", string(re.Data), conflictData, err)
	}
	gotApp, _ = os.ReadFile(filepath.Join(w.Path, "app.txt"))
	if string(gotApp) != "manual-edit\n" {
		t.Fatalf("conflict must not overwrite manual edit, got %q", string(gotApp))
	}

	// 6. force=true 强制撤回第 1 轮，回到 v0 并移除 extra.txt
	forceUndoRaw, _ := json.Marshal(rpc.TerminalTurnRestoreParams{Terminal: s.ID, Force: true})
	undoAny, err = d.terminalTurnUndo(ctx, forceUndoRaw)
	if err != nil {
		t.Fatalf("force undo turn 1: %v", err)
	}
	undoRes = undoAny.(rpc.TerminalTurnRestoreResult)
	if undoRes.CanUndoTurn || !undoRes.CanRedoTurn || undoRes.RedoTurnFiles != 2 {
		t.Fatalf("unexpected force undo result: %+v", undoRes)
	}
	gotApp, _ = os.ReadFile(filepath.Join(w.Path, "app.txt"))
	if string(gotApp) != "v0\n" {
		t.Fatalf("app.txt after force undo = %q, want v0", string(gotApp))
	}
	if _, err := os.Stat(filepath.Join(w.Path, "extra.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("extra.txt should be deleted after undoing turn 1, err=%v", err)
	}

	// 7. Redo 第 1 轮
	redoRaw, _ := json.Marshal(rpc.TerminalTurnRestoreParams{Terminal: s.ID})
	redoAny, err := d.terminalTurnRedo(ctx, redoRaw)
	if err != nil {
		t.Fatalf("redo turn 1: %v", err)
	}
	redoRes := redoAny.(rpc.TerminalTurnRestoreResult)
	if !redoRes.CanUndoTurn || !redoRes.CanRedoTurn || redoRes.LastTurnFiles != 2 || redoRes.RedoTurnFiles != 1 {
		t.Fatalf("unexpected redo result: %+v", redoRes)
	}
	gotApp, _ = os.ReadFile(filepath.Join(w.Path, "app.txt"))
	if string(gotApp) != "v1\n" {
		t.Fatalf("app.txt after redo = %q, want v1", string(gotApp))
	}

	// 8. 新一轮产生真实改动时清空 redo 栈
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte("v3-branch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if info := d.terminalInfo(s); !info.CanUndoTurn || info.CanRedoTurn {
		t.Fatalf("new turn with changes must clear redo stack: %+v", info)
	}
}

func TestTurnSnapshotBoundedStack(t *testing.T) {
	d, w := newTestDaemonGitWorkspace(t, true)

	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(time.Second)

	ctx := context.Background()
	for i := 1; i <= maxTurnSnapshots+2; i++ {
		d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
		if err := s.waitTurnSnapshots(ctx); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte(fmt.Sprintf("v%d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
		if err := s.waitTurnSnapshots(ctx); err != nil {
			t.Fatal(err)
		}
	}

	raw, _ := json.Marshal(rpc.TerminalTurnSnapshotsParams{Terminal: s.ID})
	resAny, err := d.terminalTurnSnapshots(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	res := resAny.(rpc.TerminalTurnSnapshotsResult)
	if len(res.Undo) != maxTurnSnapshots {
		t.Fatalf("undo stack length = %d, want capped at %d", len(res.Undo), maxTurnSnapshots)
	}
}

func TestTurnSnapshotNonGitDirSkipped(t *testing.T) {
	d, w := newTestDaemonGitWorkspace(t, false)
	// 不初始化 git 仓库，保持普通临时目录
	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(time.Second)

	ctx := context.Background()
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "plain.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if info := d.terminalInfo(s); info.CanUndoTurn || info.CanRedoTurn {
		t.Fatalf("non-git workspace should silently skip snapshots: %+v", info)
	}
}

func TestTurnSnapshotPreservedAcrossHandoff(t *testing.T) {
	d, w := newTestDaemonGitWorkspace(t, true)

	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(time.Second)

	ctx := context.Background()
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte("before-handoff\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}

	// 模拟无损热交接序列化 + 接管
	ht, ptyFile, err := pauseForHandoff(s)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(handoffBatch{Version: handoffVersion, Terms: []handoffTerm{ht}})
	if err != nil {
		t.Fatal(err)
	}
	var batch handoffBatch
	if err := json.Unmarshal(data, &batch); err != nil {
		t.Fatal(err)
	}
	d2, _ := newTestDaemon(t)
	if err := d2.adopt(&incoming{batch: batch, ptys: []*os.File{ptyFile}}); err != nil {
		t.Fatal(err)
	}
	s2 := d2.terms[s.ID]
	s2.Resume()
	d.mu.Lock()
	delete(d.terms, s.ID)
	d.mu.Unlock()
	defer s2.Close(time.Second)

	if info := d2.terminalInfo(s2); !info.CanUndoTurn || info.LastTurnFiles != 1 {
		t.Fatalf("handoff dropped turn snapshot summary: %+v", info)
	}

	// 在交接后的新 daemon 中直接执行 Undo
	undoRaw, _ := json.Marshal(rpc.TerminalTurnRestoreParams{Terminal: s2.ID})
	if _, err := d2.terminalTurnUndo(ctx, undoRaw); err != nil {
		t.Fatalf("undo after handoff failed: %v", err)
	}
	gotApp, _ := os.ReadFile(filepath.Join(w.Path, "app.txt"))
	if string(gotApp) != "v0\n" {
		t.Fatalf("app.txt after post-handoff undo = %q, want v0", string(gotApp))
	}
}
