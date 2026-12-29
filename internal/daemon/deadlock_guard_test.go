package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/internal/store"
)

// TestRenderContextAndStartMuLockOrderGuards 静态校验：
// 1. renderContext 及其包内调用链均为无 *Daemon 接收者的纯函数，且不执行 os/net/exec/syscall 调用；
// 2. 持有 handoff.startMu（Lock/RLock）期间禁止调用 lockTerminal / closeSession / closeSessions / destroyTerminal。
func TestRenderContextAndStartMuLockOrderGuards(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	pkgFuncs := map[string]*ast.FuncDecl{}
	var allDecls []*ast.FuncDecl
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			allDecls = append(allDecls, fn)
			if fn.Recv == nil {
				pkgFuncs[fn.Name.Name] = fn
			}
		}
	}

	for _, mustPure := range []string{"renderContext", "appendMentionedCollaborators"} {
		if _, ok := pkgFuncs[mustPure]; !ok {
			t.Fatalf("%s must be a receiver-less pure function (not a *Daemon method)", mustPure)
		}
	}

	forbiddenIO := map[string]bool{"os": true, "net": true, "exec": true, "syscall": true}
	visited := map[string]bool{}
	var checkPure func(name string)
	checkPure = func(name string) {
		if visited[name] {
			return
		}
		visited[name] = true
		fn, ok := pkgFuncs[name]
		if !ok || fn.Body == nil {
			return
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				if _, exists := pkgFuncs[fun.Name]; exists {
					checkPure(fun.Name)
				}
			case *ast.SelectorExpr:
				if id, ok := fun.X.(*ast.Ident); ok && forbiddenIO[id.Name] {
					pos := fset.Position(fun.Pos())
					t.Errorf("%s:%d: %s calls %s.%s inside transaction render path",
						filepath.Base(pos.Filename), pos.Line, name, id.Name, fun.Sel.Name)
				}
			}
			return true
		})
	}
	checkPure("renderContext")

	termLockCallers := map[string]bool{
		"lockTerminal":    true,
		"closeSession":    true,
		"closeSessions":   true,
		"destroyTerminal": true,
	}
	for _, fn := range allDecls {
		if fn.Body == nil {
			continue
		}
		held := false
		deferred := false
		for _, stmt := range fn.Body.List {
			if ds, ok := stmt.(*ast.DeferStmt); ok && isStartMuUnlockCall(ds.Call) {
				if held {
					deferred = true
				}
				continue
			}
			// 先看当前语句是否释放 startMu（非分支顶层语句）
			if es, ok := stmt.(*ast.ExprStmt); ok && isStartMuUnlockCall(es.X) && !deferred {
				held = false
				continue
			}
			if es, ok := stmt.(*ast.ExprStmt); ok && isStartMuLockCall(es.X) {
				held = true
				continue
			}
			if !held {
				continue
			}
			checkStmtUnderStartMu(t, fset, fn.Name.Name, stmt, deferred, termLockCallers)
		}
	}
}

func checkStmtUnderStartMu(t *testing.T, fset *token.FileSet, fnName string, stmt ast.Stmt, deferred bool, forbidden map[string]bool) {
	t.Helper()
	if block, ok := stmt.(*ast.BlockStmt); ok {
		localHeld := true
		for _, sub := range block.List {
			if es, ok := sub.(*ast.ExprStmt); ok && isStartMuUnlockCall(es.X) && !deferred {
				localHeld = false
				continue
			}
			if localHeld {
				checkStmtUnderStartMu(t, fset, fnName, sub, deferred, forbidden)
			}
		}
		return
	}
	if ifs, ok := stmt.(*ast.IfStmt); ok {
		if ifs.Init != nil {
			checkStmtUnderStartMu(t, fset, fnName, ifs.Init, deferred, forbidden)
		}
		if ifs.Body != nil {
			checkStmtUnderStartMu(t, fset, fnName, ifs.Body, deferred, forbidden)
		}
		if ifs.Else != nil {
			checkStmtUnderStartMu(t, fset, fnName, ifs.Else, deferred, forbidden)
		}
		return
	}
	ast.Inspect(stmt, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && forbidden[sel.Sel.Name] {
			pos := fset.Position(sel.Pos())
			t.Errorf("%s:%d: %s calls %s while holding startMu (violates lockTerminal -> startMu lock order)",
				filepath.Base(pos.Filename), pos.Line, fnName, sel.Sel.Name)
		}
		return true
	})
}

func isStartMuLockCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Lock" && sel.Sel.Name != "RLock") {
		return false
	}
	sub, ok := sel.X.(*ast.SelectorExpr)
	return ok && sub.Sel.Name == "startMu"
}

func isStartMuUnlockCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (sel.Sel.Name != "Unlock" && sel.Sel.Name != "RUnlock") {
		return false
	}
	sub, ok := sel.X.(*ast.SelectorExpr)
	return ok && sub.Sel.Name == "startMu"
}

// TestStartMuAndTermLockNoDeadlock 并发验证 restartTerminal（持 lockTerminal 取 startMu）
// 与 startRound 绑定失败（放 startMu 后 closeSession）、closeAll（放 startMu 后 closeSessions）无 AB-BA 死锁、无孤立终端。
func TestStartMuAndTermLockNoDeadlock(t *testing.T) {
	t.Run("startRound_bind_failure_vs_restartTerminal", func(t *testing.T) {
		d, w, disc := newDiscDaemon(t)
		ctx := context.Background()

		// 准备一个真实 shell 终端供并发 restartTerminal 持续持 lockTerminal -> startMu.RLock
		target, err := d.startTerminal(w, []string{"/bin/sh", "-c", "sleep 30"}, "", 80, 24)
		if err != nil {
			t.Fatalf("startTerminal: %v", err)
		}
		t.Cleanup(func() { d.closeSession(d.liveSession(target.ID), 100*time.Millisecond) })

		member := addMember(t, d, disc, "WorkerA", "claude")

		// 自定义讨论 worker 启动器：启动真实终端后在 BindWorker 前把轮次改成 stopped，稳定触发 bindErr != nil 回收分支
		var currentExecID string
		var execMu sync.Mutex
		d.disc.launch = func(ws store.Workspace, name string, m agent.Model, prompt string, env ...string) (*session, error) {
			s, err := d.launchTerminalLocked(ws, []string{"/bin/sh", "-c", "sleep 30"}, "", 80, 24, store.Terminal{}, env...)
			if err != nil {
				return nil, err
			}
			execMu.Lock()
			xid := currentExecID
			execMu.Unlock()
			if xid != "" {
				// 让随后 BindWorker 返回 ErrStaleRound，触发孤立终端关闭路径
				_ = d.store.StartFailed(xid, "simulated cancel", false)
			}
			return s, nil
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := 0; i < 8; i++ {
				_, _ = d.restartTerminal(ctx, target.ID, 80, 24, 50*time.Millisecond)
			}
		}()

		for i := 0; i < 8; i++ {
			now := time.Now()
			_, xs, _, err := d.store.PostMessageMulti(store.PostInput{
				Discussion: disc.Key,
				Body:       "round",
				Target:     member.ID,
				Targets:    []string{member.ID},
				ClientID:   store.NewID("c_"),
				At:         now,
			})
			if err != nil || len(xs) != 1 {
				t.Fatalf("PostMessageMulti: %v", err)
			}
			execMu.Lock()
			currentExecID = xs[0].ID
			execMu.Unlock()
			d.startRound(member, xs[0])
			// 解除 start failed 导致的 paused，继续下一轮并发冲击
			_ = d.store.SetMemberPaused(member.ID, "")
		}

		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("deadlock detected between restartTerminal and startRound")
		}

		// 除 target 自身外不应残留任何孤立 worker 会话
		live := d.sessionsIn(w.ID)
		for _, s := range live {
			if s.ID != target.ID {
				t.Fatalf("leaked orphan worker session %s after BindWorker failure", s.ID)
			}
		}
	})

	t.Run("closeAll_vs_restartTerminal", func(t *testing.T) {
		d, w := newTestDaemon(t)
		ctx := context.Background()
		s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "sleep 30"}, "", 80, 24)
		if err != nil {
			t.Fatalf("startTerminal: %v", err)
		}

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 6; i++ {
				_, _ = d.restartTerminal(ctx, s.ID, 80, 24, 50*time.Millisecond)
			}
		}()
		go func() {
			defer wg.Done()
			time.Sleep(10 * time.Millisecond)
			d.closeAll()
		}()

		finished := make(chan struct{})
		go func() {
			wg.Wait()
			close(finished)
		}()
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Fatal("deadlock detected between restartTerminal and closeAll")
		}
		if rem := d.sessionsIn(""); len(rem) != 0 {
			t.Fatalf("expected all sessions closed after closeAll, got %d", len(rem))
		}
	})
}

// TestClaimExecutionPrefetchConcurrentCAS 验证角色记忆与附件预检在事务外并发执行时 CAS 语义严格成立且不死锁。
func TestClaimExecutionPrefetchConcurrentCAS(t *testing.T) {
	d, w, disc := newDiscDaemon(t)
	// 暂停后台自动派发，避免 discKick 提前抢占执行项，确保由本测试的并发 CAS worker 竞争。
	d.disc.waitLock.Store(true)
	ctx := context.Background()

	mem := "- 保持纯函数渲染"
	raw, _ := json.Marshal(botSaveParams{
		Name:       "Reviewer",
		Agent:      "claude",
		Permission: store.BotPermReadOnly,
		Memory:     &mem,
	})
	res, err := d.botSave(ctx, raw)
	if err != nil {
		t.Fatalf("botSave: %v", err)
	}
	saved := res.(botSaveResult).Bot

	now := time.Now()
	member := store.Member{
		ID: "mb_cas", Discussion: disc.Key, Name: saved.Name, Agent: "claude",
		BotID: saved.ID, WorkspaceID: w.ID, WorkspaceLabel: "main",
		Permission: store.BotPermReadOnly, CreatedAt: now,
	}
	if _, _, err := d.store.AddMemberOnce(member, ""); err != nil {
		t.Fatalf("AddMemberOnce: %v", err)
	}

	presentSrc := filepath.Join(t.TempDir(), "present.md")
	missingSrc := filepath.Join(t.TempDir(), "missing.md")
	_ = os.WriteFile(presentSrc, []byte("ok"), 0o600)
	_ = os.WriteFile(missingSrc, []byte("gone"), 0o600)

	postRes := call(t, d.discPost, map[string]any{
		"discussion": disc.Key,
		"body":       "concurrent claim check",
		"target":     member.ID,
		"attachments": []map[string]string{
			{"path": presentSrc},
			{"path": missingSrc},
		},
	}).(discPostResult)
	msg, err := d.store.DiscMessage(postRes.Message.ID)
	if err != nil || len(msg.Attachments) != 2 {
		t.Fatalf("DiscMessage attachments: %v", err)
	}
	missingAbs := filepath.Join(w.Path, msg.Attachments[1].Path)
	_ = os.Remove(missingAbs)

	const workers = 8
	var wg sync.WaitGroup
	var wins int
	var winExec store.Execution
	var mu sync.Mutex

	// 同时并发读写角色长期记忆文件，确认无 roleMemoryMu <-> store 锁序死锁
	stopMem := make(chan struct{})
	var memWG sync.WaitGroup
	memWG.Add(1)
	go func() {
		defer memWG.Done()
		for {
			select {
			case <-stopMem:
				return
			default:
				setRaw, _ := json.Marshal(botMemoryParams{ID: saved.ID, Content: "- 保持纯函数渲染"})
				_, _ = d.botMemorySet(ctx, setRaw)
			}
		}
	}()

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			got, ok, cerr := d.claimExecution(store.ClaimInput{
				Exec:   postRes.Execution.ID,
				TaskID: store.NewID("k_cas_"),
				At:     now,
			})
			if cerr != nil {
				t.Errorf("claimExecution worker %d error: %v", idx, cerr)
				return
			}
			if ok {
				mu.Lock()
				wins++
				winExec = got
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	close(stopMem)
	memWG.Wait()

	if wins != 1 {
		t.Fatalf("expected exactly 1 CAS winner, got %d", wins)
	}
	page, _, err := d.store.ReadContext(winExec.ID, 0, 64<<10)
	if err != nil {
		t.Fatalf("ReadContext: %v", err)
	}
	if !strings.Contains(page.Text, "保持纯函数渲染") {
		t.Fatalf("rendered context missing preloaded role memory:\n%s", page.Text)
	}
	if !strings.Contains(page.Text, missingAbs+" (missing.md, 4 bytes) (missing)") {
		t.Fatalf("rendered context missing prechecked attachment note:\n%s", page.Text)
	}
	presentAbs := filepath.Join(w.Path, msg.Attachments[0].Path)
	if !strings.Contains(page.Text, presentAbs+" (present.md, 2 bytes)\n") {
		t.Fatalf("present attachment unexpectedly marked missing:\n%s", page.Text)
	}
}

// TestWaitResumeReceiptAbortsOnDaemonExit 验证休眠会话恢复等待期间收到常驻进程退出信号时立即中止，不阻塞 15 秒。
func TestWaitResumeReceiptAbortsOnDaemonExit(t *testing.T) {
	d, _ := newTestDaemon(t)
	pending := &pendingResume{
		startPath:   filepath.Join(t.TempDir(), "start"),
		hookArrived: make(chan struct{}),
	}
	exited := make(chan struct{})
	exitPath := filepath.Join(t.TempDir(), "exit")

	errCh := make(chan error, 1)
	go func() {
		errCh <- waitResumeReceipt(context.Background(), d.exitDone(), pending, exitPath, exited, "claude")
	}()

	time.Sleep(25 * time.Millisecond)
	start := time.Now()
	d.markExiting()

	select {
	case err := <-errCh:
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeRestarting {
			t.Fatalf("expected CodeRestarting on daemon exit, got %v", err)
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("waitResumeReceipt took %s to abort after daemon exit", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waitResumeReceipt did not abort on daemon exit")
	}
}

// TestShutdownWatchdogDumpsGoroutinesAndForcesExit 验证退出清理卡死超过 ShutdownTimeout 时转储 goroutine 栈并触发强制退出兜底。
func TestShutdownWatchdogDumpsGoroutinesAndForcesExit(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-wd-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	home := filepath.Join(dir, "home")

	blockCleanup := make(chan struct{})
	forcedCh := make(chan int, 1)
	var forcedCount atomic.Int32

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- Run(ctx, Config{
			Home:            home,
			ShutdownTimeout: 120 * time.Millisecond,
			ShutdownForceExit: func(code int) {
				if forcedCount.Add(1) == 1 {
					forcedCh <- code
				}
			},
			ShutdownHook: func() {
				<-blockCleanup
			},
		})
	}()

	// 等待 socket 就绪后触发退出
	sock := SocketPath(home)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()

	select {
	case code := <-forcedCh:
		if code != 1 {
			t.Fatalf("expected force exit code 1, got %d", code)
		}
	case <-time.After(3 * time.Second):
		close(blockCleanup)
		t.Fatal("shutdown watchdog did not fire within timeout")
	}

	logBytes, err := os.ReadFile(filepath.Join(home, "daemon.log"))
	if err != nil {
		close(blockCleanup)
		t.Fatalf("expected daemon.log with goroutine dump: %v", err)
	}
	logText := string(logBytes)
	if !strings.Contains(logText, "=== goroutine dump (shutdown timeout") || !strings.Contains(logText, "goroutine ") {
		close(blockCleanup)
		t.Fatalf("daemon.log missing readable goroutine dump:\n%s", logText)
	}

	close(blockCleanup)
	select {
	case <-runDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after unblocking ShutdownHook")
	}
}

// TestSIGUSR1DumpsGoroutineStacksAndKeepsServing 验证收到 SIGUSR1 后输出完整可读 goroutine 堆栈且常驻进程继续正常响应 RPC。
func TestSIGUSR1DumpsGoroutineStacksAndKeepsServing(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-usr1-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	home := filepath.Join(dir, "home")

	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- Run(ctx, Config{Home: home})
	}()
	t.Cleanup(func() {
		cancel()
		<-runDone
	})

	sock := SocketPath(home)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatalf("send SIGUSR1: %v", err)
	}

	logPath := filepath.Join(home, "daemon.log")
	var logText string
	waitFor(t, "SIGUSR1 goroutine dump written", func() bool {
		b, err := os.ReadFile(logPath)
		if err != nil {
			return false
		}
		logText = string(b)
		return strings.Contains(logText, "=== goroutine dump (SIGUSR1)") && strings.Contains(logText, "=== end goroutine dump (SIGUSR1) ===")
	})
	if !strings.Contains(logText, "goroutine ") {
		t.Fatalf("expected readable goroutine stack in daemon.log:\n%s", logText)
	}

	// 发送 SIGUSR1 后常驻进程仍正常响应 RPC
	callCtx, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	var info rpc.RemoteInfo
	if err := rpc.Call(callCtx, sock, "daemon.info", nil, &info); err != nil {
		t.Fatalf("daemon.info after SIGUSR1 failed: %v", err)
	}
	if info.Pid != os.Getpid() {
		t.Fatalf("info.Pid = %d, want %d", info.Pid, os.Getpid())
	}
}

// TestSessionChatLockFreeIOGuard 静态校验 session_chat.go（含嵌套闭包与 RLock）持锁期间禁止执行磁盘读、屏幕采样或网络写出（PM-009）。
func TestSessionChatLockFreeIOGuard(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "session_chat.go", nil, 0)
	if err != nil {
		t.Fatalf("parse session_chat.go: %v", err)
	}
	isMuOp := func(expr ast.Expr, methods ...string) bool {
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		matched := false
		for _, m := range methods {
			if sel.Sel.Name == m {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
		if inner, ok := sel.X.(*ast.SelectorExpr); ok && inner.Sel.Name == "mu" {
			return true
		}
		return false
	}
	var checkBlock func(owner string, block *ast.BlockStmt)
	checkBlock = func(owner string, block *ast.BlockStmt) {
		if block == nil {
			return
		}
		held := false
		deferred := false
		for _, stmt := range block.List {
			if ds, ok := stmt.(*ast.DeferStmt); ok && isMuOp(ds.Call, "Unlock", "RUnlock") {
				if held {
					deferred = true
				}
				continue
			}
			if es, ok := stmt.(*ast.ExprStmt); ok && isMuOp(es.X, "Unlock", "RUnlock") && !deferred {
				held = false
				continue
			}
			if es, ok := stmt.(*ast.ExprStmt); ok && isMuOp(es.X, "Lock", "RLock") {
				held = true
				continue
			}
			// 无论外层是否持锁，对嵌套闭包（FuncLit）独立检查其内部锁作用域；
			// 若外层正持锁，则对整条语句（不含新闭包体）禁止触发 I/O。
			ast.Inspect(stmt, func(n ast.Node) bool {
				if fl, ok := n.(*ast.FuncLit); ok {
					checkBlock(owner+"$func", fl.Body)
					return false
				}
				if !held {
					return true
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && (id.Name == "history" || id.Name == "chatfeed") {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d: %s calls %s.%s while holding mu", filepath.Base(pos.Filename), pos.Line, owner, id.Name, sel.Sel.Name)
				}
				if sel.Sel.Name == "Screen" || sel.Sel.Name == "Write" || sel.Sel.Name == "Tick" {
					pos := fset.Position(call.Pos())
					t.Errorf("%s:%d: %s calls .%s while holding mu", filepath.Base(pos.Filename), pos.Line, owner, sel.Sel.Name)
				}
				return true
			})
		}
	}
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		checkBlock(fn.Name.Name, fn.Body)
	}
}
