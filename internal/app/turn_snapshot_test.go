package app

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/client"
	"posse/internal/rpc"
	"posse/locales"
)

func TestTurnSnapshotMenuVisibilityAndLabels(t *testing.T) {
	m := locales.In("zh-Hans")

	a := &app{}
	w := workspace{ID: "ws-1", Path: "/tmp/ws"}
	noSnap := terminalInfo{ID: "t-none", WorkspaceID: w.ID, Running: true, Agent: "claude"}
	withUndo1 := terminalInfo{ID: "t-u1", WorkspaceID: w.ID, Running: true, Agent: "claude", CanUndoTurn: true, LastTurnFiles: 1}
	withBoth := terminalInfo{
		ID: "t-both", WorkspaceID: w.ID, Running: true, Agent: "claude",
		CanUndoTurn: true, LastTurnFiles: 3,
		CanRedoTurn: true, RedoTurnFiles: 2,
	}
	parked := terminalInfo{
		ID: "t-parked", WorkspaceID: w.ID, Parked: true, Pinned: true, Agent: "claude",
		CanUndoTurn: true, LastTurnFiles: 2,
	}

	collectLabels := func(appInst *app, term terminalInfo) ([]string, map[string]bool) {
		pm := newPopMenu(new(int), -1)
		appInst.sessionMenu(m, pm, term, nil)
		labels := make([]string, 0, len(pm.items))
		disabled := map[string]bool{}
		for _, it := range pm.items {
			if it.label != "" {
				labels = append(labels, it.label)
				disabled[it.label] = it.disabled
			}
		}
		return labels, disabled
	}

	// 1. 无快照时隐藏入口
	labels, _ := collectLabels(a, noSnap)
	for _, lbl := range labels {
		if strings.Contains(lbl, "撤回") || strings.Contains(lbl, "重做") {
			t.Fatalf("expected no turn snapshot items for clean terminal, got %v", labels)
		}
	}

	// 2. 单文件撤回文案
	labels, _ = collectLabels(a, withUndo1)
	if !containsLabel(labels, m.TurnUndoOneFile()) {
		t.Fatalf("expected %q in menu, got %v", m.TurnUndoOneFile(), labels)
	}

	// 3. 多文件撤回与重做同时展示
	labels, disabled := collectLabels(a, withBoth)
	wantUndo := m.TurnUndoFiles("3")
	wantRedo := m.TurnRedoFiles("2")
	if !containsLabel(labels, wantUndo) || !containsLabel(labels, wantRedo) {
		t.Fatalf("expected %q and %q in menu, got %v", wantUndo, wantRedo, labels)
	}
	if disabled[wantUndo] || disabled[wantRedo] {
		t.Fatalf("expected undo/redo enabled when idle, got %v", disabled)
	}

	// 4. 进行中时置灰防重入
	a.turnRestoring = map[string]bool{"t-both": true}
	_, disabled = collectLabels(a, withBoth)
	if !disabled[wantUndo] || !disabled[wantRedo] {
		t.Fatalf("expected undo/redo disabled while restoring, got %v", disabled)
	}
	a.turnRestoring = nil

	// 5. 休眠会话不展示入口
	labels, _ = collectLabels(a, parked)
	if containsLabel(labels, m.TurnUndoFiles("2")) {
		t.Fatalf("parked session must not expose turn undo, got %v", labels)
	}

	// 6. 远端只读查看态隐藏写操作入口
	viewer, _ := requestTestApp(t, "remote-viewer")
	labels, _ = collectLabels(viewer, withBoth)
	if containsLabel(labels, wantUndo) || containsLabel(labels, wantRedo) {
		t.Fatalf("read-only viewer must hide turn undo/redo, got %v", labels)
	}
}

func containsLabel(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func TestTurnSnapshotConflictConfirmAndForceRestore(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-turn-ui-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var undoCalls []rpc.TerminalTurnRestoreParams
	var redoCalls []rpc.TerminalTurnRestoreParams

	srv := rpc.NewServer()
	srv.Handle("terminal.turnUndo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.TerminalTurnRestoreParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		undoCalls = append(undoCalls, p)
		mu.Unlock()
		if !p.Force {
			data, _ := json.Marshal(rpc.TurnSnapshotConflictData{
				Files: []rpc.TurnSnapshotFile{
					{Path: "main.go", Status: "M"},
					{Path: "notes.txt", Status: "A"},
				},
			})
			return nil, &rpc.Error{
				Code:    rpc.CodeConflict,
				Message: "worktree was modified after the last turn (2 file(s)); force restore will overwrite your manual edits",
				Data:    data,
			}
		}
		return rpc.TerminalTurnRestoreResult{
			Terminal: p.Terminal,
			Snapshot: rpc.TurnSnapshot{
				Seq:       1,
				Dir:       dir,
				FileCount: 2,
				Files: []rpc.TurnSnapshotFile{
					{Path: "main.go", Status: "M"},
					{Path: "extra.go", Status: "A"},
				},
			},
			Files: []rpc.TurnSnapshotFile{
				{Path: "main.go", Status: "M"},
				{Path: "extra.go", Status: "A"},
			},
			CanUndoTurn:   false,
			CanRedoTurn:   true,
			LastTurnFiles: 0,
			RedoTurnFiles: 2,
		}, nil
	})
	srv.Handle("terminal.turnRedo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.TerminalTurnRestoreParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		redoCalls = append(redoCalls, p)
		mu.Unlock()
		return rpc.TerminalTurnRestoreResult{
			Terminal: p.Terminal,
			Snapshot: rpc.TurnSnapshot{
				Seq:       1,
				Dir:       dir,
				FileCount: 2,
			},
			CanUndoTurn:   true,
			CanRedoTurn:   false,
			LastTurnFiles: 2,
			RedoTurnFiles: 0,
		}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	a := &app{
		c: &client.Client{Socket: sock},
		workspaces: []workspace{{
			ID:   "ws-1",
			Path: dir,
			Terminals: []terminalInfo{{
				ID:            "t-1",
				WorkspaceID:   "ws-1",
				Running:       true,
				Agent:         "claude",
				CanUndoTurn:   true,
				LastTurnFiles: 2,
			}},
		}},
	}
	waitUntil := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s (err=%q)", desc, a.err)
	}

	term := a.workspaces[0].Terminals[0]
	// 1. 初次撤回触发冲突弹窗，不覆盖也不置错
	a.runTurnRestore(term, false, false)
	waitUntil("conflict dialog", func() bool { return a.confirming })

	if a.confirmVerb != L().TurnForceRestore() {
		t.Fatalf("confirmVerb = %q, want %q", a.confirmVerb, L().TurnForceRestore())
	}
	if !strings.Contains(a.confirmBody, "main.go") || !strings.Contains(a.confirmBody, "notes.txt") {
		t.Fatalf("confirmBody should list conflicting files, got %q", a.confirmBody)
	}
	confirmDo := a.confirmDo
	a.confirming = false

	// 2. 用户点击「强制恢复」，携带 force=true 再次发起 RPC 并成功
	confirmDo()
	waitUntil("force undo completion", func() bool {
		return !a.turnRestoring[term.ID] && a.workspaces[0].Terminals[0].CanRedoTurn
	})

	mu.Lock()
	if len(undoCalls) != 2 || undoCalls[0].Force || !undoCalls[1].Force {
		mu.Unlock()
		t.Fatalf("unexpected undo calls: %+v", undoCalls)
	}
	mu.Unlock()

	gotTerm := a.workspaces[0].Terminals[0]
	if a.err != "" {
		t.Fatalf("unexpected error after force undo: %q", a.err)
	}
	if gotTerm.CanUndoTurn || !gotTerm.CanRedoTurn || gotTerm.RedoTurnFiles != 2 {
		t.Fatalf("terminal state not updated after undo: %+v", gotTerm)
	}
	if len(a.toasts) != 1 {
		t.Fatalf("expected 1 toast after undo, got %d", len(a.toasts))
	}

	// 3. 执行重做（terminal.turnRedo）并验证状态恢复
	a.runTurnRestore(gotTerm, true, false)
	waitUntil("redo completion", func() bool {
		return !a.turnRestoring[gotTerm.ID] && a.workspaces[0].Terminals[0].CanUndoTurn
	})

	mu.Lock()
	if len(redoCalls) != 1 || redoCalls[0].Force {
		mu.Unlock()
		t.Fatalf("unexpected redo calls: %+v", redoCalls)
	}
	mu.Unlock()

	gotTerm = a.workspaces[0].Terminals[0]
	if !gotTerm.CanUndoTurn || gotTerm.CanRedoTurn || gotTerm.LastTurnFiles != 2 {
		t.Fatalf("terminal state not updated after redo: %+v", gotTerm)
	}
	if len(a.toasts) != 2 {
		t.Fatalf("expected 2 toasts after redo, got %d", len(a.toasts))
	}
}
