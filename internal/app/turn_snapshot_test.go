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

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/rpc"
	"posse/locales"
)

func TestTurnSnapshotMenuVisibilityAndLabels(t *testing.T) {
	m := locales.In("zh-Hans")

	a := &app{}
	w := workspace{ID: "ws-1", Path: "/tmp/ws"}
	noSnap := terminalInfo{ID: "t-none", WorkspaceID: w.ID, Running: true, Agent: "claude"}
	withUndo1 := terminalInfo{ID: "t-u1", WorkspaceID: w.ID, Running: true, Agent: "claude", CanUndoTurn: true, LastTurnFiles: 1, UndoTurnSeq: 1}
	withBoth := terminalInfo{
		ID: "t-both", WorkspaceID: w.ID, Running: true, Agent: "claude",
		CanUndoTurn: true, LastTurnFiles: 3, UndoTurnSeq: 3,
		CanRedoTurn: true, RedoTurnFiles: 2, RedoTurnSeq: 4,
	}
	workingTerm := withBoth
	workingTerm.AgentState = &agentState{Status: agent.StatusWorking}
	waitingTerm := withBoth
	waitingTerm.AgentState = &agentState{Status: agent.StatusWaiting}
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

	// 4. Agent 运行中（working / waiting）时置灰防撕裂工作区
	_, disabled = collectLabels(a, workingTerm)
	if !disabled[wantUndo] || !disabled[wantRedo] {
		t.Fatalf("expected undo/redo disabled while agent working, got %v", disabled)
	}
	_, disabled = collectLabels(a, waitingTerm)
	if !disabled[wantUndo] || !disabled[wantRedo] {
		t.Fatalf("expected undo/redo disabled while agent waiting, got %v", disabled)
	}

	// 5. 恢复进行中时置灰防重入
	a.turnRestoring = map[string]bool{"t-both": true}
	_, disabled = collectLabels(a, withBoth)
	if !disabled[wantUndo] || !disabled[wantRedo] {
		t.Fatalf("expected undo/redo disabled while restoring, got %v", disabled)
	}
	a.turnRestoring = nil

	// 6. 休眠会话不展示入口
	labels, _ = collectLabels(a, parked)
	if containsLabel(labels, m.TurnUndoFiles("2")) {
		t.Fatalf("parked session must not expose turn undo, got %v", labels)
	}

	// 7. 远端只读查看态隐藏写操作入口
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

func TestTurnSnapshotTermMenuTwoPassStability(t *testing.T) {
	m := locales.In("zh-Hans")
	a := &app{
		workspaces: []workspace{{
			ID:   "ws-1",
			Path: "/tmp/ws",
			Terminals: []terminalInfo{{
				ID:          "t-1",
				WorkspaceID: "ws-1",
				Running:     true,
				Agent:       "claude",
				CanUndoTurn: false,
			}},
		}},
	}
	tm, err := terminal.New(terminal.Options{})
	if err != nil {
		t.Fatal(err)
	}
	tv := &termView{id: "t-1", term: tm}
	defer tm.Close()

	// 打开菜单瞬间固定快照（此时 CanUndoTurn == false）
	snap := a.captureTermMenuState(tv, "t-1")

	// Pass 1：收集菜单项并找到「重命名」的序号
	pass1 := newPopMenu(new(int), -1)
	a.termMenuWithState(m, pass1, tv, snap)
	renameIdx := 0
	for _, it := range pass1.items {
		if it.label == m.TabRename() {
			renameIdx = it.seq
			break
		}
	}
	if renameIdx == 0 {
		t.Fatalf("rename item not found in pass 1: %+v", pass1.items)
	}

	// 模拟后台轮询在用户点击前把 CanUndoTurn 改为 true
	a.workspaces[0].Terminals[0].CanUndoTurn = true
	a.workspaces[0].Terminals[0].LastTurnFiles = 3
	a.workspaces[0].Terminals[0].UndoTurnSeq = 7

	// Pass 2：点击「重命名」，绝不能漂移成触发撤回
	pass2 := newPopMenu(new(int), renameIdx)
	a.termMenuWithState(m, pass2, tv, snap)
	if a.renaming != "t-1" {
		t.Fatalf("expected Pass 2 to trigger rename on t-1, got renaming=%q", a.renaming)
	}
	if a.turnRestoring["t-1"] {
		t.Fatal("Pass 2 must not drift into triggering turnUndo")
	}
}

func TestTurnSnapshotConflictConfirmSeqAndForceRestore(t *testing.T) {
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
		if p.Seq == 999 {
			// 非 worktree_modified 冲突（如栈顶序号已变），客户端不应弹强制覆盖框
			return nil, rpc.Errorf(rpc.CodeConflict, "turn snapshot changed; refresh and try again")
		}
		if !p.Force {
			data, _ := json.Marshal(rpc.TurnSnapshotConflictData{
				Kind: rpc.TurnConflictWorktreeModified,
				Seq:  p.Seq,
				Files: []rpc.TurnSnapshotFile{
					{Path: "main.go", Status: "M"},
					{Path: "notes.txt", Status: "A"},
				},
			})
			return nil, &rpc.Error{
				Code:    rpc.CodeConflict,
				Message: "worktree was modified after the last turn (2 file(s))",
				Data:    data,
			}
		}
		return rpc.TerminalTurnRestoreResult{
			Terminal: p.Terminal,
			Snapshot: rpc.TurnSnapshot{
				Seq:       p.Seq,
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
			RedoTurnSeq:   p.Seq,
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
				Seq:       p.Seq,
				Dir:       dir,
				FileCount: 2,
			},
			CanUndoTurn:   true,
			CanRedoTurn:   false,
			LastTurnFiles: 2,
			RedoTurnFiles: 0,
			UndoTurnSeq:   p.Seq,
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
				UndoTurnSeq:   5,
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
	// 1. 过期 Seq 冲突不弹强制恢复框，直接设置错误信息
	a.runTurnRestore(term, false, false, 999)
	waitUntil("stale seq error", func() bool { return !a.turnRestoring[term.ID] && a.err != "" })
	if a.confirming {
		t.Fatal("stale seq conflict must not open force-restore confirmation dialog")
	}
	a.err = ""

	// 2. 初次撤回触发 worktree_modified 冲突弹窗，正文含文件列表且无首尾重复
	a.runTurnRestore(term, false, false, term.UndoTurnSeq)
	waitUntil("conflict dialog", func() bool { return a.confirming })

	if a.confirmVerb != L().TurnForceRestore() {
		t.Fatalf("confirmVerb = %q, want %q", a.confirmVerb, L().TurnForceRestore())
	}
	if !strings.Contains(a.confirmBody, "main.go") || !strings.Contains(a.confirmBody, "notes.txt") {
		t.Fatalf("confirmBody should list conflicting files, got %q", a.confirmBody)
	}
	if strings.Count(a.confirmBody, "强制恢复") > 1 || strings.Count(strings.ToLower(a.confirmBody), "overwrite") > 1 {
		t.Fatalf("confirmBody should not repeat overwrite warning: %q", a.confirmBody)
	}
	confirmDo := a.confirmDo
	a.confirming = false

	// 3. 用户点击「强制恢复」，携带 force=true 与原 Seq=5 再次发起 RPC 并成功
	confirmDo()
	waitUntil("force undo completion", func() bool {
		return !a.turnRestoring[term.ID] && a.workspaces[0].Terminals[0].CanRedoTurn
	})

	mu.Lock()
	if len(undoCalls) != 3 || undoCalls[1].Force || undoCalls[1].Seq != 5 || !undoCalls[2].Force || undoCalls[2].Seq != 5 {
		mu.Unlock()
		t.Fatalf("unexpected undo calls: %+v", undoCalls)
	}
	mu.Unlock()

	gotTerm := a.workspaces[0].Terminals[0]
	if a.err != "" {
		t.Fatalf("unexpected error after force undo: %q", a.err)
	}
	if gotTerm.CanUndoTurn || !gotTerm.CanRedoTurn || gotTerm.RedoTurnFiles != 2 || gotTerm.RedoTurnSeq != 5 {
		t.Fatalf("terminal state not updated after undo: %+v", gotTerm)
	}
	if len(a.toasts) != 1 {
		t.Fatalf("expected 1 toast after undo, got %d", len(a.toasts))
	}

	// 4. 执行重做（terminal.turnRedo）并验证 Seq=5 透传与状态恢复
	a.runTurnRestore(gotTerm, true, false, gotTerm.RedoTurnSeq)
	waitUntil("redo completion", func() bool {
		return !a.turnRestoring[gotTerm.ID] && a.workspaces[0].Terminals[0].CanUndoTurn
	})

	mu.Lock()
	if len(redoCalls) != 1 || redoCalls[0].Force || redoCalls[0].Seq != 5 {
		mu.Unlock()
		t.Fatalf("unexpected redo calls: %+v", redoCalls)
	}
	mu.Unlock()

	gotTerm = a.workspaces[0].Terminals[0]
	if !gotTerm.CanUndoTurn || gotTerm.CanRedoTurn || gotTerm.LastTurnFiles != 2 || gotTerm.UndoTurnSeq != 5 {
		t.Fatalf("terminal state not updated after redo: %+v", gotTerm)
	}
	if len(a.toasts) != 2 {
		t.Fatalf("expected 2 toasts after redo, got %d", len(a.toasts))
	}
}

func TestTurnSnapshotClearsRestoringOnGenerationSwitch(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-turn-gen-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := rpc.NewServer()
	srv.Handle("terminal.turnUndo", func(_ context.Context, _ json.RawMessage) (any, error) {
		entered <- struct{}{}
		<-release
		return rpc.TerminalTurnRestoreResult{Terminal: "t-gen"}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	a := &app{
		c: &client.Client{Socket: sock},
		workspaces: []workspace{{
			ID: "ws-1", Path: dir,
			Terminals: []terminalInfo{{ID: "t-gen", WorkspaceID: "ws-1", Running: true, CanUndoTurn: true, LastTurnFiles: 1, UndoTurnSeq: 1}},
		}},
	}
	a.runTurnRestore(a.workspaces[0].Terminals[0], false, false, 1)
	<-entered
	// 模拟请求在途期间切换主机/视图换代（q.current() 变 false）
	a.viewGeneration.Add(1)
	close(release)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if !a.turnRestoring["t-gen"] {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("a.turnRestoring[t-gen] remained stuck after viewGeneration change")
}

func TestTurnSnapshotConfirmDialogUIRenderAndClick(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-turn-dlg-*")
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
	var calls []rpc.TerminalTurnRestoreParams
	srv := rpc.NewServer()
	srv.Handle("terminal.turnUndo", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p rpc.TerminalTurnRestoreParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		calls = append(calls, p)
		mu.Unlock()
		if !p.Force {
			data, _ := json.Marshal(rpc.TurnSnapshotConflictData{
				Kind:  rpc.TurnConflictWorktreeModified,
				Seq:   p.Seq,
				Files: []rpc.TurnSnapshotFile{{Path: "app.go", Status: "M"}},
			})
			return nil, &rpc.Error{
				Code:    rpc.CodeConflict,
				Message: "worktree was modified after the last turn (1 file(s))",
				Data:    data,
			}
		}
		return rpc.TerminalTurnRestoreResult{
			Terminal:      p.Terminal,
			Snapshot:      rpc.TurnSnapshot{Seq: p.Seq, Dir: dir, FileCount: 1},
			CanUndoTurn:   false,
			CanRedoTurn:   true,
			RedoTurnFiles: 1,
			RedoTurnSeq:   p.Seq,
		}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)

	a := &app{
		c: &client.Client{Socket: sock},
		workspaces: []workspace{{
			ID: "ws-1", Path: dir,
			Terminals: []terminalInfo{{
				ID: "t-dlg", WorkspaceID: "ws-1", Running: true, Agent: "claude",
				CanUndoTurn: true, LastTurnFiles: 1, UndoTurnSeq: 11,
			}},
		}},
	}

	ts := ui.NewTester(func() {
		a.confirmDialog()
	}, 640, 480)
	defer ts.Close()
	ts.SetLocale("zh-Hans")
	ts.Frame()

	waitFrame := func(desc string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			ts.Frame()
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", desc)
	}

	m := locales.In("zh-Hans")
	term := a.workspaces[0].Terminals[0]

	// 1. 触发冲突弹窗并真实渲染按钮与冲突文件
	a.runTurnRestore(term, false, false, term.UndoTurnSeq)
	waitFrame("conflict dialog rendered", func() bool {
		_, okTitle := ts.Find(m.TurnUndoConflictTitle())
		_, okBtn := ts.Find(m.TurnForceRestore())
		return okTitle && okBtn
	})

	// 2. 点击「取消」：关闭弹窗且不发起二次 RPC
	if err := ts.Click(m.CommonCancel()); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	waitFrame("dialog dismissed", func() bool { return !a.confirming })
	mu.Lock()
	if len(calls) != 1 {
		mu.Unlock()
		t.Fatalf("cancel should not send second RPC, got %+v", calls)
	}
	mu.Unlock()

	// 3. 再次触发冲突弹窗并点击「强制恢复」：携带 force=true 与 Seq=11 成功完成
	a.runTurnRestore(term, false, false, term.UndoTurnSeq)
	waitFrame("conflict dialog reopened", func() bool {
		_, okBtn := ts.Find(m.TurnForceRestore())
		return okBtn
	})
	if err := ts.Click(m.TurnForceRestore()); err != nil {
		t.Fatalf("click force restore: %v", err)
	}
	waitFrame("force restore finished", func() bool {
		return !a.confirming && !a.turnRestoring[term.ID] && a.workspaces[0].Terminals[0].CanRedoTurn
	})

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 3 || !calls[2].Force || calls[2].Seq != 11 {
		t.Fatalf("expected 3rd call with force=true seq=11, got %+v", calls)
	}
}
