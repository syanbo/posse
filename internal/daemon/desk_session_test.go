package daemon

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/desk"
	"posse/internal/mobile"
)

func deskRequestForDevice(deviceID, name string) mobile.DeskRequest {
	req := deskRequest()
	req.DeviceID = deviceID
	req.Device = name
	return req
}

func waitDeskEvent(t *testing.T, ch <-chan mobile.DeskEvent, match func(mobile.DeskEvent) bool, desc string) mobile.DeskEvent {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev := <-ch:
			if match(ev) {
				return ev
			}
		case <-deadline:
			t.Fatalf("timed out waiting for desk event: %s", desc)
		}
	}
}

// 验证波次 1 核心闭环：
//   - 暂停 + 断链进入 Detached 宽限，不重启子进程、不清空 viewer；
//   - 不同设备无 Force 抢占暂停态会话仍返回 busy；
//   - 错 token / 跨设备 desk.resume 统一返回 session_ended；
//   - 同设备持正确 token desk.resume 原地续接：gen 不推进、attachGen 递增、token 轮换、补推最新 displays/locked、
//     后续事件走新 sink、旧挂接闭包返回 session_ended；
//   - Unsubscribe 后立即收尾清空 viewer。
func TestDeskSessionPauseResumeCrossConnAndStateSnapshot(t *testing.T) {
	var spawns atomic.Int32
	var proc1 *fakeDeskProc
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		spawns.Add(1)
		dsPayload, _ := json.Marshal(desk.Displays{
			Current: 1,
			List:    []desk.Display{{ID: 1, Name: "Built-in", Width: 1920, Height: 1200, Main: true}},
		})
		p := newFakeDeskProc(t, []desk.Frame{
			configFrame(),
			{Kind: desk.KindDisplays, Payload: dsPayload},
			{Kind: desk.KindStatus, Payload: []byte{desk.StatusLocked}},
		}, true)
		proc1 = p
		return p, nil
	})
	_ = proc1

	d := &Daemon{}
	ev1 := make(chan mobile.DeskEvent, 16)
	ctx1, cancel1 := context.WithCancel(context.Background())
	req1 := deskRequestForDevice("dev-1", "iPhone-1")
	ready1, err := d.deskStart(ctx1, req1, func(e mobile.DeskEvent) { ev1 <- e })
	if err != nil {
		t.Fatal(err)
	}
	if ready1.ResumeToken == "" || ready1.Pause == nil || ready1.Unsubscribe == nil {
		t.Fatalf("expected resume token and pause/unsub hooks, got %+v", ready1)
	}
	waitDeskEvent(t, ev1, func(e mobile.DeskEvent) bool { return e.Type == "displays" && e.Current == 1 }, "initial displays")
	waitDeskEvent(t, ev1, func(e mobile.DeskEvent) bool { return e.Type == "state" && e.State == "locked" }, "initial locked")

	d.desk.mu.Lock()
	gen1 := d.desk.gen
	d.desk.mu.Unlock()

	// 1) 进入显式暂停
	paused, graceSec, err := ready1.Pause(true)
	if err != nil || !paused || graceSec != int(deskPauseGrace.Seconds()) {
		t.Fatalf("Pause(true) = (%v, %d, %v)", paused, graceSec, err)
	}

	// 2) 不同设备无 Force 不可抢占暂停态会话（仍报 busy）
	if _, err := d.deskStart(context.Background(), deskRequestForDevice("dev-2", "iPhone-2"), func(mobile.DeskEvent) {}); err == nil || !strings.HasPrefix(err.Error(), "busy:") || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("other device on paused session = %v, want busy (paused)", err)
	}

	// 3) 模拟旧连接断开：进入 Detached 宽限，不重启子进程也不清空 viewer
	cancel1()
	waitDeskEvent(t, ev1, func(e mobile.DeskEvent) bool { return e.Type == "end" }, "old attach end")
	if v, _ := d.deskStatus(); v != "iPhone-1" {
		t.Fatalf("viewer cleared during detached grace: got %q", v)
	}
	if spawns.Load() != 1 {
		t.Fatalf("unexpected respawn on detach: spawns=%d", spawns.Load())
	}

	// 4) 错 token 与跨设备 resume 均统一返回 session_ended
	badReq := mobile.DeskResumeRequest{
		DeviceID: "dev-1", Device: "iPhone-1", Token: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		Secret: req1.Secret, Nonce: req1.Nonce, Codecs: []string{"hevc"},
	}
	if _, err := d.deskResume(context.Background(), badReq, func(mobile.DeskEvent) {}); err == nil || !strings.HasPrefix(err.Error(), "session_ended:") {
		t.Fatalf("wrong token resume = %v, want session_ended", err)
	}
	otherDevReq := mobile.DeskResumeRequest{
		DeviceID: "dev-2", Device: "iPhone-2", Token: ready1.ResumeToken,
		Secret: req1.Secret, Nonce: req1.Nonce, Codecs: []string{"hevc"},
	}
	if _, err := d.deskResume(context.Background(), otherDevReq, func(mobile.DeskEvent) {}); err == nil || !strings.HasPrefix(err.Error(), "session_ended:") {
		t.Fatalf("cross-device resume = %v, want session_ended", err)
	}

	// 5) 同设备持正确 token 续接：gen 不变、attachGen 递增、token 轮换、补推状态快照
	ev2 := make(chan mobile.DeskEvent, 16)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	req2 := deskRequestForDevice("dev-1", "iPhone-1")
	ready2, err := d.deskResume(ctx2, mobile.DeskResumeRequest{
		DeviceID: "dev-1", Device: "iPhone-1", Token: ready1.ResumeToken,
		Secret: req2.Secret, Nonce: req2.Nonce, Codecs: []string{"hevc"},
	}, func(e mobile.DeskEvent) { ev2 <- e })
	if err != nil {
		t.Fatalf("deskResume failed: %v", err)
	}
	if !ready2.Resumed || ready2.ResumeToken == "" || ready2.ResumeToken == ready1.ResumeToken {
		t.Fatalf("expected rotated resume token and resumed=true, got old=%q new=%q resumed=%v", ready1.ResumeToken, ready2.ResumeToken, ready2.Resumed)
	}
	if spawns.Load() != 1 {
		t.Fatalf("deskResume respawned helper: spawns=%d", spawns.Load())
	}
	d.desk.mu.Lock()
	gen2 := d.desk.gen
	attachGen2 := d.desk.session.attachGen
	d.desk.mu.Unlock()
	if gen2 != gen1 {
		t.Fatalf("resume must not advance gen: got %d, want %d", gen2, gen1)
	}
	if attachGen2 != 2 {
		t.Fatalf("attachGen = %d, want 2", attachGen2)
	}

	// 新挂接必须收到补推的 displays 与 locked 状态
	waitDeskEvent(t, ev2, func(e mobile.DeskEvent) bool { return e.Type == "displays" && e.Current == 1 }, "resumed displays snapshot")
	waitDeskEvent(t, ev2, func(e mobile.DeskEvent) bool { return e.Type == "state" && e.State == "locked" }, "resumed locked snapshot")

	// 旧连接闭包必须全部失效返回 session_ended
	if _, _, err := ready1.Pause(false); err == nil || !strings.HasPrefix(err.Error(), "session_ended:") {
		t.Fatalf("stale attach Pause = %v, want session_ended", err)
	}
	if err := ready1.Display(1); err == nil || !strings.HasPrefix(err.Error(), "session_ended:") {
		t.Fatalf("stale attach Display = %v, want session_ended", err)
	}

	// 后续事件必须发到新挂接 sink
	d.deskEmitEvent(gen1, mobile.DeskEvent{Type: "state", State: "unlocked"})
	waitDeskEvent(t, ev2, func(e mobile.DeskEvent) bool { return e.Type == "state" && e.State == "unlocked" }, "unlocked on new sink")

	// 6) 显式 Unsubscribe 立刻关闭会话并清空 viewer
	ready2.Unsubscribe()
	waitDeskEvent(t, ev2, func(e mobile.DeskEvent) bool { return e.Type == "end" }, "final end after unsubscribe")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := d.deskStatus(); v == "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("viewer was not cleared after explicit Unsubscribe")
}

// 同设备直接重调 deskStart（先建后断 / 热切换连接）应原地续接，不冷重启子进程，旧挂接收到 migrated。
func TestDeskSessionSameDeviceSubscribeReattachesInPlace(t *testing.T) {
	var spawns atomic.Int32
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		spawns.Add(1)
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})
	d := &Daemon{}
	ev1 := make(chan mobile.DeskEvent, 8)
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	if _, err := d.deskStart(ctx1, deskRequestForDevice("dev-same", "iPhone"), func(e mobile.DeskEvent) { ev1 <- e }); err != nil {
		t.Fatal(err)
	}

	ev2 := make(chan mobile.DeskEvent, 8)
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ready2, err := d.deskStart(ctx2, deskRequestForDevice("dev-same", "iPhone"), func(e mobile.DeskEvent) { ev2 <- e })
	if err != nil {
		t.Fatalf("same-device re-subscribe failed: %v", err)
	}
	if !ready2.Resumed {
		t.Fatal("expected Resumed=true on same-device in-place reattach")
	}
	if spawns.Load() != 1 {
		t.Fatalf("same-device re-subscribe respawned helper: spawns=%d", spawns.Load())
	}
	waitDeskEvent(t, ev1, func(e mobile.DeskEvent) bool { return e.Type == "end" && e.Reason == "migrated" }, "old attach migrated")

	ready2.Unsubscribe()
	waitDeskEvent(t, ev2, func(e mobile.DeskEvent) bool { return e.Type == "end" }, "end after unsub")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := d.deskStatus(); v == "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("viewer not cleared after same-device unsubscribe")
}

// 验证 Detached 宽限到期自动关闭，以及撤销设备（deskRevoke）立刻终止暂停中的会话。
func TestDeskSessionGraceExpiryAndRevoke(t *testing.T) {
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})

	d := &Daemon{}
	d.desk.detachGrace = 60 * time.Millisecond
	ctx1, cancel1 := context.WithCancel(context.Background())
	if _, err := d.deskStart(ctx1, deskRequestForDevice("dev-exp", "iPhone"), func(mobile.DeskEvent) {}); err != nil {
		t.Fatal(err)
	}
	cancel1()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := d.deskStatus(); v == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if v, _ := d.deskStatus(); v != "" {
		t.Fatalf("viewer still active after detach grace expiry: %q", v)
	}

	// 再启一轮会话进入暂停，撤销设备后必须立刻关闭
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	ready2, err := d.deskStart(ctx2, deskRequestForDevice("dev-rev", "iPhone"), func(mobile.DeskEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ready2.Pause(true); err != nil {
		t.Fatal(err)
	}
	d.deskRevoke([]string{"dev-rev"})

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := d.deskStatus(); v == "" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if v, _ := d.deskStatus(); v != "" {
		t.Fatalf("viewer still active after deskRevoke: %q", v)
	}
	req := deskRequestForDevice("dev-rev", "iPhone")
	if _, err := d.deskResume(context.Background(), mobile.DeskResumeRequest{
		DeviceID: "dev-rev", Device: "iPhone", Token: ready2.ResumeToken,
		Secret: req.Secret, Nonce: req.Nonce,
	}, func(mobile.DeskEvent) {}); err == nil || !strings.HasPrefix(err.Error(), "session_ended:") {
		t.Fatalf("resume after revoke = %v, want session_ended", err)
	}
}

// 无 DeviceID（例如 Mac-to-Mac desk.watch）不发放 resumeToken 且断链即关，不可被 desk.resume。
func TestDeskWatchEmptyDeviceIDCannotResume(t *testing.T) {
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})
	d := &Daemon{}
	ctx, cancel := context.WithCancel(context.Background())
	ready, err := d.deskStart(ctx, deskRequest(), func(mobile.DeskEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	if ready.ResumeToken != "" || ready.Pause != nil {
		t.Fatalf("empty DeviceID must not expose resume/pause hooks: %+v", ready)
	}
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := d.deskStatus(); v == "" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("empty DeviceID session did not close immediately on ctx cancel")
}

// AST 锁序守卫（参考复盘 009/011/012）：
// 禁止在持有 d.desk.mu 期间获取 takeoverMu、写阻塞控制管道或调用异步事件出口/广播/防休眠。
func TestDeskLockOrderASTGuard(t *testing.T) {
	fset := token.NewFileSet()
	files := []string{"desk.go", "desk_session.go"}
	forbidden := []string{
		"takeoverMu.Lock",
		"castCtrlMu.Lock",
		"desk.WriteControl",
		"SetPaused",
		"SetPausedAt",
		"Detach",
		"DetachAt",
		"Attach",
		"AttachAt",
		"sink.send",
		"closeWithEnd",
		"deskBroadcast",
		"deskAwake",
		"pushDeskStateSnapshot",
	}
	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkBlockLockGuard(t, fset, name, fn.Name.Name, fn.Body.List, forbidden)
		}
	}
}

func checkBlockLockGuard(t *testing.T, fset *token.FileSet, file, fnName string, stmts []ast.Stmt, forbidden []string) {
	t.Helper()
	held := false
	for _, st := range stmts {
		// 先检查内部匿名函数，独立跟踪锁状态
		ast.Inspect(st, func(n ast.Node) bool {
			if fl, ok := n.(*ast.FuncLit); ok && fl.Body != nil {
				checkBlockLockGuard(t, fset, file, fnName+".func", fl.Body.List, forbidden)
				return false
			}
			return true
		})
		if isDeskMuLock(st) {
			held = true
			continue
		}
		if isDeskMuUnlock(st) {
			held = false
			continue
		}
		if held {
			// 在持锁分支内部若显式释放锁再返回（如提前 return），跳过解锁后的语句
			if ifStmt, ok := st.(*ast.IfStmt); ok {
				checkHeldIf(t, fset, file, fnName, ifStmt, forbidden)
				continue
			}
			scanForbiddenCalls(t, fset, file, fnName, st, forbidden)
		}
	}
}

func checkHeldIf(t *testing.T, fset *token.FileSet, file, fnName string, ifStmt *ast.IfStmt, forbidden []string) {
	t.Helper()
	if ifStmt.Init != nil {
		scanForbiddenCalls(t, fset, file, fnName, ifStmt.Init, forbidden)
	}
	scanForbiddenCalls(t, fset, file, fnName, ifStmt.Cond, forbidden)
	branchHeld := true
	for _, st := range ifStmt.Body.List {
		if isDeskMuUnlock(st) {
			branchHeld = false
			continue
		}
		if isDeskMuLock(st) {
			branchHeld = true
			continue
		}
		if branchHeld {
			if inner, ok := st.(*ast.IfStmt); ok {
				checkHeldIf(t, fset, file, fnName, inner, forbidden)
				continue
			}
			scanForbiddenCalls(t, fset, file, fnName, st, forbidden)
		}
	}
	if ifStmt.Else != nil {
		switch e := ifStmt.Else.(type) {
		case *ast.BlockStmt:
			elseHeld := true
			for _, st := range e.List {
				if isDeskMuUnlock(st) {
					elseHeld = false
					continue
				}
				if isDeskMuLock(st) {
					elseHeld = true
					continue
				}
				if elseHeld {
					scanForbiddenCalls(t, fset, file, fnName, st, forbidden)
				}
			}
		case *ast.IfStmt:
			checkHeldIf(t, fset, file, fnName, e, forbidden)
		}
	}
}

func scanForbiddenCalls(t *testing.T, fset *token.FileSet, file, fnName string, node ast.Node, forbidden []string) {
	t.Helper()
	ast.Inspect(node, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := callName(call.Fun)
		for _, bad := range forbidden {
			if name == bad || strings.HasSuffix(name, "."+bad) {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d (%s): forbidden call %q while holding d.desk.mu", file, pos.Line, fnName, name)
			}
		}
		return true
	})
}

func isDeskMuLock(st ast.Stmt) bool {
	expr, ok := st.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := expr.X.(*ast.CallExpr)
	return ok && callName(call.Fun) == "d.desk.mu.Lock"
}

func isDeskMuUnlock(st ast.Stmt) bool {
	expr, ok := st.(*ast.ExprStmt)
	if !ok {
		return false
	}
	call, ok := expr.X.(*ast.CallExpr)
	return ok && callName(call.Fun) == "d.desk.mu.Unlock"
}

// 验证旧连接断链（deskWatchAttach Detach）与同设备快速 deskResume / Pause 并发交错时，
// 代次守卫确保新连接始终保持 attached 且非 detached/paused，不会出现黑屏死锁。
func TestDeskSessionStaleDetachDoesNotClobberResumedAttach(t *testing.T) {
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})
	d := &Daemon{}
	ctx1, cancel1 := context.WithCancel(context.Background())
	req1 := deskRequestForDevice("dev-race", "iPhone")
	ready1, err := d.deskStart(ctx1, req1, func(mobile.DeskEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	token := ready1.ResumeToken
	curCancel := cancel1
	var curReady mobile.DeskReady = ready1

	// 连续 8 轮并发执行旧连接取消与新连接 deskResume，确保从未留下 detached/paused 黑屏态
	for i := 0; i < 8; i++ {
		nextCtx, nextCancel := context.WithCancel(context.Background())
		reqN := deskRequestForDevice("dev-race", "iPhone")
		doneCancel := make(chan struct{})
		go func(c context.CancelFunc) {
			c()
			close(doneCancel)
		}(curCancel)
		resumed, rerr := d.deskResume(nextCtx, mobile.DeskResumeRequest{
			DeviceID: "dev-race", Device: "iPhone", Token: token,
			Secret: reqN.Secret, Nonce: reqN.Nonce, Codecs: []string{"hevc"},
		}, func(mobile.DeskEvent) {})
		<-doneCancel
		if rerr != nil {
			nextCancel()
			t.Fatalf("round %d deskResume failed: %v", i, rerr)
		}
		token = resumed.ResumeToken
		curCancel = nextCancel
		curReady = resumed

		// 等待旧 watchAttach 退出后验证 caster 仍处于活跃非分离态
		time.Sleep(15 * time.Millisecond)
		d.desk.mu.Lock()
		s := d.desk.session
		cc := s.castCtrl
		attached := s.attached
		paused := s.paused
		d.desk.mu.Unlock()
		if !attached || paused || cc == nil || cc.IsDetached() || cc.IsPaused() {
			t.Fatalf("round %d session clobbered by stale detach: attached=%v paused=%v ccDetached=%v ccPaused=%v",
				i, attached, paused, cc != nil && cc.IsDetached(), cc != nil && cc.IsPaused())
		}
	}

	curReady.Unsubscribe()
	curCancel()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if v, _ := d.deskStatus(); v == "" {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("viewer not cleared after stress resume/unsubscribe")
}

func callName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		p := callName(e.X)
		if p == "" {
			return e.Sel.Name
		}
		return p + "." + e.Sel.Name
	}
	return ""
}
