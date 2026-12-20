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

func TestTurnSnapshotGuardsActiveTurnHandoffReadOnlySeqAndWriteCoord(t *testing.T) {
	d, w := newTestDaemonGitWorkspace(t, true)
	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(time.Second)

	ctx := context.Background()

	// 先完成第 1 轮有效改动
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	info1 := d.terminalInfo(s)
	if !info1.CanUndoTurn || info1.UndoTurnSeq == 0 {
		t.Fatalf("expected UndoTurnSeq > 0, got %+v", info1)
	}

	// 1. Agent 处于 working 状态时拒绝撤回，返回 CodeBusy 且不改磁盘
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(rpc.TerminalTurnRestoreParams{Terminal: s.ID, Seq: info1.UndoTurnSeq})
	_, err = d.terminalTurnUndo(ctx, raw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeBusy {
		t.Fatalf("undo while working = %v, want CodeBusy", err)
	}
	// 回到 idle（无改动），第 1 轮快照仍完好
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}

	// 2. 只读桌面上下文拒绝撤回
	roCtx := context.WithValue(ctx, desktopCallContext{}, desktopRequestContext{readOnly: true})
	_, err = d.terminalTurnUndo(roCtx, raw)
	if !errors.As(err, &re) || re.Code != rpc.CodeReadOnly {
		t.Fatalf("undo with readOnly desktop context = %v, want CodeReadOnly", err)
	}

	// 3. 过期 Seq 即使 Force=true 也被拒绝，不误覆其他轮次
	staleRaw, _ := json.Marshal(rpc.TerminalTurnRestoreParams{Terminal: s.ID, Seq: info1.UndoTurnSeq + 99, Force: true})
	_, err = d.terminalTurnUndo(ctx, staleRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodeConflict {
		t.Fatalf("undo with stale seq = %v, want CodeConflict", err)
	}
	if len(re.Data) != 0 {
		t.Fatalf("stale seq conflict must not carry worktree_modified data, got %s", string(re.Data))
	}

	// 4. 工作区写路径锁（writecoord）互斥：外部持锁时 undo 等待直至释放或超时
	release, err := d.lockWritePaths(ctx, []string{w.Path})
	if err != nil {
		t.Fatal(err)
	}
	shortCtx, shortCancel := context.WithTimeout(ctx, 80*time.Millisecond)
	_, err = d.terminalTurnUndo(shortCtx, raw)
	shortCancel()
	if err == nil {
		release()
		t.Fatal("expected undo to block while workspace path write lock is held")
	}
	release()

	// 5. 热交接阻塞期（blockHandoff）拒绝撤回
	if err := d.desktop.blockHandoff(); err != nil {
		t.Fatal(err)
	}
	_, err = d.terminalTurnUndo(ctx, raw)
	d.desktop.unblock()
	if !errors.As(err, &re) || re.Code != rpc.CodeBusy {
		t.Fatalf("undo during handoff block = %v, want CodeBusy", err)
	}
}

func TestTurnSnapshotActiveTurnSurvivesHandoffAndSubrepoDir(t *testing.T) {
	ctx := context.Background()

	// 场景 A：working 中途热交接，新 daemon 进入 idle 后仍能完成本轮快照捕获
	d, w := newTestDaemonGitWorkspace(t, true)
	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(time.Second)

	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte("during-handoff\n"), 0o644); err != nil {
		t.Fatal(err)
	}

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

	d2.setAgent(s2, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s2.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if info := d2.terminalInfo(s2); !info.CanUndoTurn || info.LastTurnFiles != 1 {
		t.Fatalf("active turn across handoff should produce snapshot on idle: %+v", info)
	}

	// 场景 B：多仓库文件夹工作区（根非 Git，子目录 subrepo 为 Git，经 agyDir/saved.cwd 定位）
	d3, w3 := newTestDaemonGitWorkspace(t, false)
	subRepo := filepath.Join(w3.Path, "subrepo")
	if err := os.MkdirAll(subRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	initDaemonSnapGitRepo(t, subRepo)
	s3, err := d3.launchTerminal(w3, []string{"/bin/sh", "-c", "exec sleep 30"}, "antigravity", 80, 24, store.Terminal{Cwd: w3.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close(time.Second)

	s3.mu.Lock()
	s3.agyDir = subRepo
	s3.mu.Unlock()

	d3.setAgent(s3, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s3.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subRepo, "app.txt"), []byte("sub-v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d3.setAgent(s3, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s3.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if info := d3.terminalInfo(s3); !info.CanUndoTurn || info.LastTurnFiles != 1 {
		t.Fatalf("multi-repo workspace should capture subrepo via live dir: %+v", info)
	}
	undoRaw, _ := json.Marshal(rpc.TerminalTurnRestoreParams{Terminal: s3.ID})
	if _, err := d3.terminalTurnUndo(ctx, undoRaw); err != nil {
		t.Fatalf("undo in subrepo failed: %v", err)
	}
	got, _ := os.ReadFile(filepath.Join(subRepo, "app.txt"))
	if string(got) != "v0\n" {
		t.Fatalf("subrepo app.txt = %q, want v0", string(got))
	}
}

func TestTurnSnapshotActiveSelfUndoCurrentAndPreviousTurn(t *testing.T) {
	d, w := newTestDaemonGitWorkspace(t, true)
	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(time.Second)

	ctx := context.Background()

	// 1. 先完成 Turn 1：app.txt v0 -> v1
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	t1Seq := d.terminalInfo(s).UndoTurnSeq

	// 2. 开启 Turn 2（working），Agent 在本轮中改坏了文件
	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "app.txt"), []byte("v2-broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Path, "broken.txt"), []byte("oops\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// terminal.turnSnapshots 应暴露 ActiveTurn 与 2 个已改文件
	snapsRaw, _ := json.Marshal(rpc.TerminalTurnSnapshotsParams{Terminal: s.ID})
	snapsAny, err := d.terminalTurnSnapshots(ctx, snapsRaw)
	if err != nil {
		t.Fatal(err)
	}
	snaps := snapsAny.(rpc.TerminalTurnSnapshotsResult)
	if snaps.ActiveTurn == nil || snaps.ActiveTurn.FileCount != 2 {
		t.Fatalf("expected ActiveTurn with 2 files, got %+v", snaps.ActiveTurn)
	}

	// 3. 桌面通道绝不能通过 AllowActiveSelf / Current 绕过运行中保护
	deskCtx := context.WithValue(ctx, desktopCallContext{}, desktopRequestContext{readOnly: false})
	curRaw, _ := json.Marshal(rpc.TerminalTurnRestoreParams{Terminal: s.ID, Current: true, AllowActiveSelf: true})
	_, err = d.terminalTurnUndo(deskCtx, curRaw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeBusy {
		t.Fatalf("desktop context must ignore AllowActiveSelf/Current, got %v", err)
	}

	// 4. 本终端 Agent 执行 undo --current：精准回到 Turn 2 开始前（v1），移除 broken.txt，且把放弃的尝试压入 redo 栈
	resAny, err := d.terminalTurnUndo(ctx, curRaw)
	if err != nil {
		t.Fatalf("undo --current failed: %v", err)
	}
	res := resAny.(rpc.TerminalTurnRestoreResult)
	if !res.CanUndoTurn || !res.CanRedoTurn || res.Snapshot.FileCount != 2 {
		t.Fatalf("unexpected undo --current result: %+v", res)
	}
	got, _ := os.ReadFile(filepath.Join(w.Path, "app.txt"))
	if string(got) != "v1\n" {
		t.Fatalf("app.txt after undo --current = %q, want v1", string(got))
	}
	if _, err := os.Stat(filepath.Join(w.Path, "broken.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("broken.txt should be deleted after undo --current, err=%v", err)
	}

	// 5. Agent 在同一活跃轮次中再执行 undo（撤回 Turn 1）：同步推进 pending.Before 至 v0，
	//    本轮直接结束进入 idle 时不会产生重复快照也不会抹掉 redo 栈
	prevRaw, _ := json.Marshal(rpc.TerminalTurnRestoreParams{Terminal: s.ID, Seq: t1Seq, AllowActiveSelf: true})
	resAny, err = d.terminalTurnUndo(ctx, prevRaw)
	if err != nil {
		t.Fatalf("active self undo previous turn failed: %v", err)
	}
	res = resAny.(rpc.TerminalTurnRestoreResult)
	if res.CanUndoTurn || !res.CanRedoTurn {
		t.Fatalf("unexpected active self undo result: %+v", res)
	}
	got, _ = os.ReadFile(filepath.Join(w.Path, "app.txt"))
	if string(got) != "v0\n" {
		t.Fatalf("app.txt after active self undo = %q, want v0", string(got))
	}

	// 结束 Turn 2（无后续改动）：应保持 CanUndoTurn=false 且 CanRedoTurn=true（redo 栈完好）
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	if err := s.waitTurnSnapshots(ctx); err != nil {
		t.Fatal(err)
	}
	finalInfo := d.terminalInfo(s)
	if finalInfo.CanUndoTurn || !finalInfo.CanRedoTurn {
		t.Fatalf("idle after active self undo should keep redo stack intact and not push duplicate snapshot: %+v", finalInfo)
	}
}
