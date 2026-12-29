package mobile

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/host"
	"posse/internal/term"
)

func parseTermBin(t *testing.T, raw []byte) (op byte, sid uint32, seq uint64, payload []byte) {
	t.Helper()
	if len(raw) < 16 || raw[0] != 0x74 || raw[1] != 1 {
		t.Fatalf("bad terminal binary frame header: %x", raw[:min(len(raw), 16)])
	}
	op = raw[2]
	sid = binary.LittleEndian.Uint32(raw[4:8])
	hi := binary.LittleEndian.Uint32(raw[8:12])
	lo := binary.LittleEndian.Uint32(raw[12:16])
	seq = (uint64(hi) << 32) | uint64(lo)
	payload = raw[16:]
	return op, sid, seq, payload
}

// 验证波次 3 服务端后台停写与 posse.termresume.v1 增量续接：
// 1) 退后台期间不写出终端增量帧且保留 HoldSize，回前台立即补齐最新快照；
// 2) 重连携带合法 (epoch, seq) 时走增量续接（resumed=true、不发快照重置、仅补发增量字节）；
// 3) 尺寸变更后重连携带旧 seq 自动回退完整快照。
func TestTerminalBackgroundWritePauseAndIncrementalResume(t *testing.T) {
	tm, err := term.Start(term.Options{
		ID:      "t1",
		Dir:     t.TempDir(),
		Command: []string{"/bin/cat"},
		Cols:    120,
		Rows:    40,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tm.Close(time.Second) })
	h := &fakeHost{terms: map[string]*term.Terminal{"t1": tm}, order: []string{"t1"}}
	_, p := newHostPhone(t, h)
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client":       "posse-flutter",
		"version":      1,
		"capabilities": []string{"posse.termresume.v1"},
		"foreground":   true,
	})))

	subID := p.call("terminal.subscribe", map[string]any{
		"terminal": "t1",
		"viewport": map[string]any{"cols": 60, "rows": 20},
	})
	subRes := result(t, p.next(subID))
	sid := uint32(subRes["streamId"].(float64))
	epoch := uint64(subRes["epoch"].(float64))
	if epoch == 0 {
		t.Fatalf("expected non-zero epoch in subscribed frame: %v", subRes)
	}

	// 读取初始快照
	var initSeq uint64
	for {
		raw := <-p.binary
		op, fsid, seq, payload := parseTermBin(t, raw)
		if fsid != sid {
			continue
		}
		if op == opSnapshotStart {
			var meta map[string]any
			if err := json.Unmarshal(payload, &meta); err != nil {
				t.Fatal(err)
			}
			initSeq = seq
		}
		if op == opSnapshotEnd {
			break
		}
	}

	// 1) 切后台：HoldSize 必须保持，期间终端输出不向冻结连接写出
	result(t, p.next(p.call("posse.push.presence", map[string]any{"foreground": false})))
	if !h.terms["t1"].SizeHeld() {
		t.Fatal("terminal HoldSize must remain held while phone is in background")
	}
	if err := h.terms["t1"].Send([]byte("BG_HIDDEN_MARKER\n")); err != nil {
		t.Fatal(err)
	}
	// 等待 PTY 输出完成，确认不会在后台写出任何二进制帧
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !h.terms["t1"].ContainsText("BG_HIDDEN_MARKER") {
		time.Sleep(15 * time.Millisecond)
	}
	select {
	case raw := <-p.binary:
		t.Fatalf("unexpected binary frame written while in background: len=%d", len(raw))
	case <-time.After(150 * time.Millisecond):
	}
	if !h.terms["t1"].SizeHeld() {
		t.Fatal("terminal HoldSize was released while in background")
	}

	// 2) 回前台：立即唤醒并补发包含 BG_HIDDEN_MARKER 的 resync 快照
	result(t, p.next(p.call("posse.push.presence", map[string]any{"foreground": true})))
	var snapBuf bytes.Buffer
	var latestSeq uint64
	gotSnap := false
	for !gotSnap {
		select {
		case raw := <-p.binary:
			op, fsid, seq, payload := parseTermBin(t, raw)
			if fsid != sid {
				continue
			}
			switch op {
			case opSnapshotStart:
				snapBuf.Reset()
				latestSeq = seq
			case opSnapshotChunk:
				snapBuf.Write(payload)
			case opSnapshotEnd:
				gotSnap = true
			case opOutput:
				latestSeq = seq
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for foreground resync snapshot")
		}
	}
	if !bytes.Contains(snapBuf.Bytes(), []byte("BG_HIDDEN_MARKER")) {
		t.Fatalf("resync snapshot missing background output: %q", snapBuf.String())
	}
	if latestSeq <= initSeq {
		t.Fatalf("expected seq to advance after background output: init=%d latest=%d", initSeq, latestSeq)
	}

	// 3) 切后台停写期间产生新输出，随后用先建后断方式携带 (epoch, latestSeq) 续接：
	//    新流先拿到 HoldSize 且未发生尺寸变化，应直接下发增量且不发快照，再退订旧流。
	result(t, p.next(p.call("posse.push.presence", map[string]any{"foreground": false})))
	if err := h.terms["t1"].Send([]byte("DELTA_ONLY_MARKER\n")); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !h.terms["t1"].ContainsText("DELTA_ONLY_MARKER") {
		time.Sleep(15 * time.Millisecond)
	}
	result(t, p.next(p.call("posse.push.presence", map[string]any{"foreground": true})))

	resID := p.call("terminal.subscribe", map[string]any{
		"terminal": "t1",
		"viewport": map[string]any{"cols": 60, "rows": 20},
		"resume":   map[string]any{"epoch": epoch, "seq": latestSeq},
	})
	resFrame := result(t, p.next(resID))
	result(t, p.next(p.call("terminal.unsubscribe", map[string]any{"requestId": subID})))
	if resFrame["resumed"] != true {
		t.Fatalf("expected resumed=true on incremental catch-up, got %v", resFrame)
	}
	resSid := uint32(resFrame["streamId"].(float64))
	var delta bytes.Buffer
	deltaDeadline := time.After(3 * time.Second)
	for !bytes.Contains(delta.Bytes(), []byte("DELTA_ONLY_MARKER")) {
		select {
		case raw := <-p.binary:
			op, fsid, seq, payload := parseTermBin(t, raw)
			if fsid != resSid {
				continue
			}
			if op == opSnapshotStart || op == opSnapshotChunk || op == opSnapshotEnd {
				t.Fatalf("unexpected snapshot frame op=%d during incremental resume", op)
			}
			if op == opOutput {
				delta.Write(payload)
				latestSeq = seq
			}
		case <-deltaDeadline:
			t.Fatalf("timed out waiting for delta output, got %q", delta.String())
		}
	}

	// 4) 终端尺寸变更后携带旧 seq 续接：必须回退完整快照（resumed 不为 true）
	result(t, p.next(p.call("terminal.unsubscribe", map[string]any{"requestId": resID})))
	h.terms["t1"].Resize(90, 30)
	fullID := p.call("terminal.subscribe", map[string]any{
		"terminal": "t1",
		"viewport": map[string]any{"cols": 60, "rows": 20},
		"resume":   map[string]any{"epoch": epoch, "seq": latestSeq},
	})
	fullFrame := result(t, p.next(fullID))
	if fullFrame["resumed"] == true {
		t.Fatalf("expected full snapshot fallback after resize, got %v", fullFrame)
	}
	// 确认至少收到 opSnapshotStart
	fullSid := uint32(fullFrame["streamId"].(float64))
	for {
		select {
		case raw := <-p.binary:
			op, fsid, _, _ := parseTermBin(t, raw)
			if fsid != fullSid {
				continue
			}
			if op == opSnapshotStart {
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for snapshot fallback after resize")
		}
	}
}

func TestPermissionTargetsSkipsStaleLastRead(t *testing.T) {
	oldQuiet := stallQuiet
	stallQuiet = 200 * time.Millisecond
	t.Cleanup(func() { stallQuiet = oldQuiet })

	h := &fakeHost{terms: map[string]*term.Terminal{}}
	srv, p := newHostPhone(t, h)
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client":       "posse-flutter",
		"version":      1,
		"capabilities": []string{"posse.permission.v1"},
		"foreground":   true,
	})))
	c := onlyConn(t, srv)
	c.smu.Lock()
	c.chatWatch = map[string]chatWatch{"chat:1": {gen: 1, reqID: "r1", terminal: "t1"}}
	c.smu.Unlock()

	c.lastRead.Store(time.Now().UnixNano())
	if got := srv.permissionTargets("t1"); len(got) != 1 {
		t.Fatalf("fresh foreground conn should be targeted, got %d", len(got))
	}
	c.lastRead.Store(time.Now().Add(-time.Second).UnixNano())
	if got := srv.permissionTargets("t1"); len(got) != 0 {
		t.Fatalf("stale lastRead conn should be skipped, got %d", len(got))
	}
}

func TestNewAuthDropsStaleQuietSameDeviceConn(t *testing.T) {
	oldQuiet := stallQuiet
	stallQuiet = 120 * time.Millisecond
	t.Cleanup(func() { stallQuiet = oldQuiet })

	h := &fakeHost{terms: map[string]*term.Terminal{}}
	srv := newTestServer(t, h)
	info, err := srv.Pair(false, "")
	if err != nil {
		t.Fatal(err)
	}
	_ = dialPhone(t, srv, info)
	c1 := onlyConn(t, srv)
	// 将旧连接标记为已安静超过 stallQuiet 且无在途上传
	c1.lastRead.Store(time.Now().Add(-time.Second).UnixNano())

	// 同设备（复用 info）建立第二条连接：服务端认证后必须主动清理旧安静连接
	_ = dialPhone(t, srv, info)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		_, stillThere := srv.conns[c1]
		srv.mu.Unlock()
		if !stillThere {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("stale quiet same-device connection was not closed after new auth")
}

type stubPumpTerm struct {
	host.Terminal
	running atomic.Bool
}

func (s *stubPumpTerm) Running() bool        { return s.running.Load() }
func (s *stubPumpTerm) Size() (int, int)     { return 80, 24 }
func (s *stubPumpTerm) Colors() host.Colors  { return host.Colors{} }
func (s *stubPumpTerm) ImageLimit() uint64   { return 0 }

type stubPumpSub struct {
	ch        chan []byte
	onReceive func([]byte)
}

func (s *stubPumpSub) Output() <-chan []byte { return s.ch }
func (s *stubPumpSub) Received(p []byte) {
	if s.onReceive != nil {
		s.onReceive(p)
	}
}
func (s *stubPumpSub) Kicked() bool { return false }
func (s *stubPumpSub) Close()       {}

func TestPumpBackgroundToggleDoesNotSpinOrWriteWhileBackgrounded(t *testing.T) {
	t.Run("exited terminal stays parked while backgrounded after rapid fg-bg toggle", func(t *testing.T) {
		c := &conn{}
		c.setBackground(true)

		tm := &stubPumpTerm{}
		tm.running.Store(true)
		toggled := make(chan struct{})
		sub := &stubPumpSub{
			ch: make(chan []byte, 2),
			onReceive: func([]byte) {
				// 模拟亮屏/通知触发瞬时前后台切换：关闭旧 fgCh 后立刻回到后台。
				c.setBackground(false)
				c.setBackground(true)
				close(toggled)
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var seq uint64
		resCh := make(chan int, 1)
		go func() {
			resCh <- c.pump(ctx, "req1", 1, &seq, nil, tm, sub, 80, 24, nil, nil)
		}()

		sub.ch <- []byte("hello")
		<-toggled
		tm.running.Store(false)
		close(sub.ch)

		// 仍在后台期间，pump 绝不可击穿停写约束提前返回 pumpExited/pumpResync
		select {
		case got := <-resCh:
			t.Fatalf("pump broke out of background pause while c.background=true (returned %d)", got)
		case <-time.After(80 * time.Millisecond):
		}

		// 真正回到前台后应立即返回 pumpExited
		c.setBackground(false)
		select {
		case got := <-resCh:
			if got != pumpExited {
				t.Fatalf("pump returned %d after returning foreground, want pumpExited (%d)", got, pumpExited)
			}
		case <-time.After(time.Second):
			t.Fatal("pump did not wake up after returning to foreground")
		}
	})

	t.Run("running terminal re-arms fgCh instead of spinning on closed channel", func(t *testing.T) {
		c := &conn{}
		c.setBackground(true)

		tm := &stubPumpTerm{}
		tm.running.Store(true)
		toggled := make(chan struct{})
		sub := &stubPumpSub{
			ch: make(chan []byte, 2),
			onReceive: func([]byte) {
				c.setBackground(false)
				c.setBackground(true)
				close(toggled)
			},
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var seq uint64
		resCh := make(chan int, 1)
		go func() {
			resCh <- c.pump(ctx, "req2", 2, &seq, nil, tm, sub, 80, 24, nil, nil)
		}()

		sub.ch <- []byte("chunk")
		<-toggled

		// 修复后 pump 下一轮迭代重新调 foregroundSignal() 分配新的 c.fgCh 并休眠；
		// 修复前 pump 持有已关闭的旧 fg 通道 100% CPU 空转且永远不会创建新 c.fgCh。
		deadline := time.Now().Add(200 * time.Millisecond)
		armed := false
		for time.Now().Before(deadline) {
			c.viewMu.Lock()
			armed = c.fgCh != nil
			c.viewMu.Unlock()
			if armed {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		<-resCh
		if !armed {
			t.Fatal("pump spun on stale closed fg channel without re-arming c.fgCh")
		}
	})

	t.Run("foreground select closing output right after background stays parked", func(t *testing.T) {
		c := &conn{}
		// 初始在前台：pump 阻塞在前台主 select 中
		tm := &stubPumpTerm{}
		tm.running.Store(true)
		sub := &stubPumpSub{ch: make(chan []byte, 1)}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var seq uint64
		resCh := make(chan int, 1)
		go func() {
			resCh <- c.pump(ctx, "req3", 3, &seq, nil, tm, sub, 80, 24, nil, nil)
		}()
		// 切入后台后立即关闭输出通道（模拟 0..500ms 窗口内终端退出）
		time.Sleep(15 * time.Millisecond)
		c.setBackground(true)
		tm.running.Store(false)
		close(sub.ch)

		select {
		case got := <-resCh:
			t.Fatalf("pump exited foreground select while backgrounded (returned %d)", got)
		case <-time.After(80 * time.Millisecond):
		}

		c.setBackground(false)
		select {
		case got := <-resCh:
			if got != pumpExited {
				t.Fatalf("pump returned %d after returning foreground, want pumpExited (%d)", got, pumpExited)
			}
		case <-time.After(time.Second):
			t.Fatal("pump did not wake up after returning to foreground")
		}
	})

	t.Run("waitForeground survives rapid fg-bg toggle without leaking write", func(t *testing.T) {
		c := &conn{}
		c.setBackground(true)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan bool, 1)
		go func() {
			done <- c.waitForeground(ctx)
		}()
		time.Sleep(15 * time.Millisecond)
		// 瞬时切前台再切回后台：waitForeground 必须继续阻塞
		c.setBackground(false)
		c.setBackground(true)
		select {
		case got := <-done:
			t.Fatalf("waitForeground returned %v while backgrounded", got)
		case <-time.After(60 * time.Millisecond):
		}
		c.setBackground(false)
		select {
		case got := <-done:
			if !got {
				t.Fatal("waitForeground returned false on foreground wake")
			}
		case <-time.After(time.Second):
			t.Fatal("waitForeground did not wake on foreground")
		}
	})
}
