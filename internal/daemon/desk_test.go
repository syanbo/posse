package daemon

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"posse/internal/desk"
	"posse/internal/mobile"
	"posse/internal/rpc"
)

// fakeDeskProc 照子进程的样子：先写 first 里的帧，再按 video 为真每 20ms 写一帧视频；控制管道读到 EOF 就退出。
type fakeDeskProc struct {
	fr    *os.File
	cw    *os.File
	extra chan desk.Frame
	done  chan struct{}
}

func (p *fakeDeskProc) send(f desk.Frame) { p.extra <- f }

func newFakeDeskProc(t *testing.T, first []desk.Frame, video bool) *fakeDeskProc {
	t.Helper()
	fr, fw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cr, cw, err := os.Pipe()
	if err != nil {
		_ = fr.Close()
		_ = fw.Close()
		t.Fatal(err)
	}
	p := &fakeDeskProc{fr: fr, cw: cw, extra: make(chan desk.Frame, 8), done: make(chan struct{})}
	stop := make(chan struct{})
	go func() {
		defer cr.Close()
		io.Copy(io.Discard, cr)
		close(stop)
	}()
	t.Cleanup(func() {
		_ = cw.Close()
		_ = fr.Close()
		<-p.done
	})
	go func() {
		defer func() {
			fw.Close()
			<-stop
			close(p.done)
		}()
		for _, f := range first {
			if desk.WriteFrame(fw, f) != nil {
				return
			}
		}
		if !video {
			return
		}
		for n := uint64(1); ; n++ {
			select {
			case <-stop:
				return
			case f := <-p.extra:
				if desk.WriteFrame(fw, f) != nil {
					return
				}
				continue
			case <-time.After(20 * time.Millisecond):
			}
			f := desk.Frame{Kind: desk.KindVideo, Keyframe: n == 1, Number: n, CaptureUnixNano: time.Now().UnixNano(),
				Payload: []byte{0, 0, 0, 1, 0x40, 0x01, 1, 2, 3}}
			if desk.WriteFrame(fw, f) != nil {
				return
			}
		}
	}()
	return p
}

func (p *fakeDeskProc) Frames() io.ReadCloser   { return p.fr }
func (p *fakeDeskProc) Control() io.WriteCloser { return p.cw }
func (p *fakeDeskProc) Wait() error {
	<-p.done
	return nil
}
func (p *fakeDeskProc) Kill() error { return p.cw.Close() }

func configFrame() desk.Frame {
	return desk.Frame{Kind: desk.KindConfig, Payload: desk.MarshalConfig(desk.Config{Codec: desk.CodecHEVC, Width: 1920, Height: 1246})}
}

func deskRequest() mobile.DeskRequest {
	secret := make([]byte, 64)
	nonce := make([]byte, 16)
	rand.Read(secret)
	rand.Read(nonce)
	return mobile.DeskRequest{Device: "iPhone", Secret: secret, Nonce: nonce, LongEdge: 2556, Codecs: []string{"hevc"}}
}

func withDeskSpawn(t *testing.T, fn func(args []string) (deskProc, error)) {
	old := deskSpawn
	deskSpawn = fn
	t.Cleanup(func() { deskSpawn = old })
}

func TestDeskWatchAndStop(t *testing.T) {
	var gotArgs []string
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		gotArgs = args
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})
	d := &Daemon{}
	events := make(chan mobile.DeskEvent, 4)
	req := deskRequest()
	ready, err := d.deskStart(context.Background(), req, func(e mobile.DeskEvent) { events <- e })
	if err != nil {
		t.Fatal(err)
	}
	if ready.Codec != "hevc" || ready.Port == 0 {
		t.Fatalf("ready %+v", ready)
	}
	if strings.Join(gotArgs, " ") != "--quiet --long-edge 1920 --resolution 0" {
		t.Fatalf("helper args %q", gotArgs)
	}
	if viewer, _ := d.deskStatus(); viewer != "iPhone" {
		t.Fatalf("viewer %q", viewer)
	}
	if _, err := d.deskStart(context.Background(), deskRequest(), func(mobile.DeskEvent) {}); err == nil || !strings.HasPrefix(err.Error(), "busy:") {
		t.Fatalf("second viewer: %v", err)
	}

	// 手机：hello 之后收到加密的视频包
	toMobile, toMac, err := desk.DeriveKeys(req.Secret, req.Nonce)
	if err != nil {
		t.Fatal(err)
	}
	sealer, _ := desk.NewAEAD(toMac)
	opener, _ := desk.NewAEAD(toMobile)
	conn, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: ready.Port})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	hello, _ := desk.Seal(sealer, desk.DirToMac, desk.PacketHello, 1, nil)
	conn.Write(hello)
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, desk.PacketLimit)
	gotVideo := false
	for !gotVideo {
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatalf("no video: %v", err)
		}
		kind, _, _, err := desk.Open(opener, desk.DirToMobile, buf[:n])
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		gotVideo = kind == desk.PacketVideo
	}

	if _, err := d.deskStop(context.Background(), json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		if e.Type != "end" || e.Reason != "stopped" {
			t.Fatalf("event %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no end after desk.stop")
	}
	if viewer, _ := d.deskStatus(); viewer != "" {
		t.Fatalf("viewer after stop %q", viewer)
	}
}

func TestDeskUnsubscribe(t *testing.T) {
	withDeskSpawn(t, func([]string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})
	d := &Daemon{}
	ctx, cancel := context.WithCancel(context.Background())
	events := make(chan mobile.DeskEvent, 4)
	if _, err := d.deskStart(ctx, deskRequest(), func(e mobile.DeskEvent) { events <- e }); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case e := <-events:
		if e.Reason != "unsubscribed" {
			t.Fatalf("event %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no end after unsubscribe")
	}
}

func TestDeskRefusals(t *testing.T) {
	status := func(code byte) desk.Frame {
		return desk.Frame{Kind: desk.KindStatus, Payload: []byte{code}}
	}
	for _, tc := range []struct {
		first []desk.Frame
		code  string
	}{
		{[]desk.Frame{status(desk.StatusNoScreen)}, "permission_screen:"},
		{nil, "capture_failed:"},
	} {
		withDeskSpawn(t, func([]string) (deskProc, error) {
			return newFakeDeskProc(t, tc.first, false), nil
		})
		d := &Daemon{}
		_, err := d.deskStart(context.Background(), deskRequest(), func(mobile.DeskEvent) {})
		if err == nil || !strings.HasPrefix(err.Error(), tc.code) {
			t.Fatalf("want %s got %v", tc.code, err)
		}
		viewer, missing := d.deskStatus()
		if viewer != "" {
			t.Fatalf("viewer left behind after %s", tc.code)
		}
		if tc.code == "permission_screen:" && (len(missing) != 1 || missing[0] != "screen") {
			t.Fatalf("missing %v", missing)
		}
	}
	if _, err := deskCodec([]string{"av1"}); err == nil {
		t.Fatal("accepted a codec the Mac cannot send")
	}
}

// 看的过程中打开辅助功能：先推 no_accessibility，再推 accessibility，缺失授权里去掉它
func TestDeskAccessibilityGranted(t *testing.T) {
	status := func(code byte) desk.Frame {
		return desk.Frame{Kind: desk.KindStatus, Payload: []byte{code}}
	}
	var proc *fakeDeskProc
	withDeskSpawn(t, func([]string) (deskProc, error) {
		// 分阶段推送，避免两条背靠背状态帧被 deskAttachSink 的最新状态合并语义覆盖。
		proc = newFakeDeskProc(t, []desk.Frame{configFrame(), status(desk.StatusNoAccessibility)}, true)
		return proc, nil
	})
	d := &Daemon{}
	events := make(chan mobile.DeskEvent, 4)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := d.deskStart(ctx, deskRequest(), func(e mobile.DeskEvent) { events <- e }); err != nil {
		t.Fatal(err)
	}
	waitState := func(want string) {
		t.Helper()
		select {
		case e := <-events:
			if e.State != want {
				t.Fatalf("got state %q, want %q", e.State, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("timed out waiting for state %q", want)
		}
	}
	waitState("no_accessibility")
	if _, missing := d.deskStatus(); !slices.Equal(missing, []string{"accessibility"}) {
		t.Fatalf("missing %v, want [accessibility]", missing)
	}
	proc.send(status(desk.StatusAccessibility))
	waitState("accessibility")
	if _, missing := d.deskStatus(); len(missing) != 0 {
		t.Fatalf("missing %v", missing)
	}
}

// teeControl 把写给子进程的控制消息另记一份。
type teeControl struct {
	io.WriteCloser
	mu  sync.Mutex
	log []byte
}

func (c *teeControl) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.log = append(c.log, p...)
	c.mu.Unlock()
	return c.WriteCloser.Write(p)
}

// fpsSeen 是到现在为止告诉子进程的帧率上限，依次排着。
func (c *teeControl) fpsSeen(t *testing.T) []uint32 {
	t.Helper()
	c.mu.Lock()
	r := strings.NewReader(string(c.log))
	c.mu.Unlock()
	var out []uint32
	for r.Len() > 0 {
		m, err := desk.ReadControl(r)
		if err != nil {
			t.Fatal(err)
		}
		if m.Kind == desk.CtrlFPS {
			out = append(out, m.FPS)
		}
	}
	return out
}

type teeDeskProc struct {
	*fakeDeskProc
	ctl *teeControl
}

func (p teeDeskProc) Control() io.WriteCloser { return p.ctl }

// 订阅带的手选帧率在第一帧配置后告诉子进程，观看中经 ready.FPS 改；看完了再改回错误
func TestDeskPinnedFPS(t *testing.T) {
	var ctl *teeControl
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		p := newFakeDeskProc(t, []desk.Frame{configFrame()}, true)
		ctl = &teeControl{WriteCloser: p.cw}
		return teeDeskProc{p, ctl}, nil
	})
	d := &Daemon{}
	req := deskRequest()
	req.FPS = 15
	ready, err := d.deskStart(context.Background(), req, func(mobile.DeskEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	waitFPS := func(want []uint32) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			got := ctl.fpsSeen(t)
			if slices.Equal(got, want) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("fps sent %v, want %v", got, want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitFPS([]uint32{15})
	if err := ready.FPS(30); err != nil {
		t.Fatal(err)
	}
	waitFPS([]uint32{15, 30})
	if err := ready.FPS(0); err != nil {
		t.Fatal(err)
	}
	waitFPS([]uint32{15, 30, 60})
	if _, err := d.deskStop(context.Background(), json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if viewer, _ := d.deskStatus(); viewer == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("still watching")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := ready.FPS(30); err == nil {
		t.Fatal("chose a frame rate after the watch ended")
	}
}

func (c *teeControl) excludeWindowsSeen(t *testing.T) [][]uint32 {
	t.Helper()
	c.mu.Lock()
	r := strings.NewReader(string(c.log))
	c.mu.Unlock()
	var out [][]uint32
	for r.Len() > 0 {
		m, err := desk.ReadControl(r)
		if err != nil {
			t.Fatal(err)
		}
		if m.Kind == desk.CtrlExcludeWindows {
			out = append(out, m.Windows)
		}
	}
	return out
}

// 屏保窗口 ID 在观看前已上报时随 --exclude-window 启动参数下发，观看中变化实时下发 CtrlExcludeWindows。
func TestDeskExcludeWindows(t *testing.T) {
	var spawnedArgs []string
	var ctl *teeControl
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		spawnedArgs = slices.Clone(args)
		p := newFakeDeskProc(t, []desk.Frame{configFrame()}, true)
		ctl = &teeControl{WriteCloser: p.cw}
		return teeDeskProc{p, ctl}, nil
	})
	d := &Daemon{}
	localCtx := rpc.WithPeerPID(context.Background(), os.Getpid())
	// MF-v2-1：无本机 PeerPID 时一律 Fail-Closed 拒绝（防非 Unix Socket 远端连接绕过）
	if _, err := d.deskSetExcludeWindows(context.Background(), json.RawMessage(`{"windows":[501]}`)); err == nil {
		t.Fatal("expected desk.excludeWindows without PeerPID to fail closed")
	}
	if _, err := d.deskSetExcludeWindows(localCtx, json.RawMessage(`{"windows":[502,501,502,0]}`)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := d.deskStart(ctx, deskRequest(), func(mobile.DeskEvent) {}); err != nil {
		t.Fatal(err)
	}
	var gotFlagWins []string
	for i := 0; i+1 < len(spawnedArgs); i++ {
		if spawnedArgs[i] == "--exclude-window" {
			gotFlagWins = append(gotFlagWins, spawnedArgs[i+1])
		}
	}
	if !slices.Equal(gotFlagWins, []string{"501", "502"}) {
		t.Fatalf("spawned --exclude-window = %v, want [501 502]", gotFlagWins)
	}
	// 相同列表不重复下发，变化时经 CtrlExcludeWindows 实时下发
	d.deskUpdateExcludeWindows([]uint32{501, 502})
	if seen := ctl.excludeWindowsSeen(t); len(seen) != 0 {
		t.Fatalf("unexpected duplicate exclude control: %v", seen)
	}
	if _, err := d.deskSetExcludeWindows(localCtx, json.RawMessage(`{"windows":[601]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.deskSetExcludeWindows(localCtx, json.RawMessage(`{"windows":[]}`)); err != nil {
		t.Fatal(err)
	}
	seen := ctl.excludeWindowsSeen(t)
	if len(seen) != 2 || !slices.Equal(seen[0], []uint32{601}) || len(seen[1]) != 0 {
		t.Fatalf("exclude controls = %v, want [[601] []]", seen)
	}
	// 拒绝经 desktop.call 转发的远端调用与超限输入
	remoteCtx := context.WithValue(localCtx, desktopCallContext{}, desktopRequestContext{})
	if _, err := d.deskSetExcludeWindows(remoteCtx, json.RawMessage(`{"windows":[701]}`)); err == nil {
		t.Fatal("expected remote desk.excludeWindows to be rejected")
	}
	tooMany := make([]uint32, desk.MaxExcludeWindows+1)
	for i := range tooMany {
		tooMany[i] = uint32(i + 1)
	}
	rawTooMany, _ := json.Marshal(map[string]any{"windows": tooMany})
	if _, err := d.deskSetExcludeWindows(localCtx, rawTooMany); err == nil {
		t.Fatal("expected > MaxExcludeWindows to be rejected")
	}
}

// desk.subscribe 仅限本机调用，并在手机发起系统密码解锁时先推 unlock_attempt、等 CtrlExcludeWindows 落管道后再下发 CtrlInput。
func TestDeskSubscribeAndRemoteUnlockOrder(t *testing.T) {
	d := &Daemon{}
	localCtx := rpc.WithPeerPID(context.Background(), os.Getpid())
	remoteCtx := context.WithValue(localCtx, desktopCallContext{}, desktopRequestContext{})
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	if err := d.deskSubscribe(context.Background(), nil, c1, bufio.NewReader(c1)); err == nil {
		t.Fatal("expected desk.subscribe without PeerPID to fail closed")
	}
	if err := d.deskSubscribe(remoteCtx, nil, c1, bufio.NewReader(c1)); err == nil {
		t.Fatal("expected remote desk.subscribe to be rejected")
	}

	var ctl *teeControl
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		p := newFakeDeskProc(t, []desk.Frame{
			{Kind: desk.KindStatus, Payload: []byte{desk.StatusLocked}},
			configFrame(),
		}, true)
		ctl = &teeControl{WriteCloser: p.cw}
		return teeDeskProc{p, ctl}, nil
	})

	srvConn, cliConn := net.Pipe()
	defer srvConn.Close()
	defer cliConn.Close()
	subCtx, subCancel := context.WithCancel(localCtx)
	defer subCancel()
	go func() {
		_ = d.deskSubscribe(subCtx, nil, srvConn, bufio.NewReader(srvConn))
	}()

	r := bufio.NewReader(cliConn)
	// 先读 RPC 订阅确认行，再读初始快照
	ackLine, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read ack: %v", err)
	}
	if !strings.Contains(string(ackLine), `"subscribed":true`) {
		t.Fatalf("unexpected subscribe ack: %s", ackLine)
	}
	snapLine, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	var snap deskLocalEvent
	if err := json.Unmarshal(snapLine, &snap); err != nil || snap.Event != "snapshot" || snap.Viewer != "" {
		t.Fatalf("unexpected snapshot: %s (%v)", snapLine, err)
	}

	watchCtx, watchCancel := context.WithCancel(context.Background())
	defer watchCancel()
	if _, err := d.deskStart(watchCtx, deskRequest(), func(mobile.DeskEvent) {}); err != nil {
		t.Fatal(err)
	}

	readEvent := func(want string) deskLocalEvent {
		t.Helper()
		_ = cliConn.SetReadDeadline(time.Now().Add(3 * time.Second))
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				t.Fatalf("wait event %q: %v", want, err)
			}
			var ev deskLocalEvent
			if err := json.Unmarshal(line, &ev); err != nil {
				t.Fatalf("unmarshal event: %v", err)
			}
			if ev.Event == want {
				return ev
			}
		}
	}

	// 首个 viewer 事件即准确携带 head 中的锁屏态（Locked: true）与递增 Seq
	viewerEv := readEvent("viewer")
	if !viewerEv.Locked || viewerEv.Viewer != "iPhone" || viewerEv.Seq == 0 {
		t.Fatalf("initial viewer event = %+v, want locked=true viewer=iPhone seq>0", viewerEv)
	}

	// 模拟本机 GUI 在收到 unlock_attempt 后立即上报遮罩窗口 ID
	gotAttempt := make(chan deskLocalEvent, 1)
	go func() {
		ev := readEvent("unlock_attempt")
		gotAttempt <- ev
		_, _ = d.deskSetExcludeWindows(localCtx, json.RawMessage(`{"windows":[801,802]}`))
	}()

	// 通过带钩子的前向器注入一条密码事件，验证控制管道中 CtrlExcludeWindows 严格早于 CtrlInput
	plain, err := desk.EncodeInput([]desk.Event{{Kind: desk.EventPassword, Seq: 1, Text: "secret"}})
	if err != nil {
		t.Fatal(err)
	}
	d.desk.mu.Lock()
	ctrlWriter := d.desk.control
	d.desk.mu.Unlock()
	fwd := desk.NewInputForwarderWithHook(ctrlWriter, d.deskOnInputEvents)
	fwd(plain)

	select {
	case ev := <-gotAttempt:
		if !ev.Locked || ev.Viewer != "iPhone" || ev.Seq <= viewerEv.Seq {
			t.Fatalf("unlock_attempt = %+v, want locked=true viewer=iPhone seq>%d", ev, viewerEv.Seq)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for unlock_attempt")
	}

	ctl.mu.Lock()
	cr := strings.NewReader(string(ctl.log))
	ctl.mu.Unlock()
	var kinds []byte
	for cr.Len() > 0 {
		m, err := desk.ReadControl(cr)
		if err != nil {
			t.Fatal(err)
		}
		if m.Kind == desk.CtrlExcludeWindows || m.Kind == desk.CtrlInput {
			kinds = append(kinds, m.Kind)
		}
	}
	if len(kinds) < 2 || kinds[0] != desk.CtrlExcludeWindows || kinds[1] != desk.CtrlInput {
		t.Fatalf("control pipe order = %v, want CtrlExcludeWindows(%d) before CtrlInput(%d)", kinds, desk.CtrlExcludeWindows, desk.CtrlInput)
	}

	watchCancel()
	endEv := readEvent("viewer")
	if endEv.Viewer != "" || endEv.Locked || endEv.Seq <= viewerEv.Seq {
		t.Fatalf("end viewer event = %+v, want empty viewer & unlocked & monotonic seq", endEv)
	}

	// 最后一个订阅者断开时应自动清空残留的 excludeWindows，防止 Posse.app 崩溃后阻塞下次预垫
	subCancel()
	_ = cliConn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for len(d.deskExcludeWindows()) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("expected excludeWindows cleared after last subscriber closed, still %v", d.deskExcludeWindows())
		}
		time.Sleep(10 * time.Millisecond)
	}

	// GUI 未回传 excludeWindows 时，deskOnInputEvents 在超时后正常放行不死锁
	oldWait := deskRemoteUnlockWait
	deskRemoteUnlockWait = 30 * time.Millisecond
	t.Cleanup(func() { deskRemoteUnlockWait = oldWait })
	sub2 := &deskSubscriber{ch: make(chan deskLocalEvent, 4)}
	d.desk.mu.Lock()
	d.desk.subs[sub2] = struct{}{}
	d.desk.locked = true
	d.desk.mu.Unlock()
	start := time.Now()
	d.deskOnInputEvents([]desk.Event{{Kind: desk.EventPassword, Seq: 2, Text: "x"}})
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("deskOnInputEvents waited too long without exclude ack: %v", elapsed)
	}
	d.desk.mu.Lock()
	delete(d.desk.subs, sub2)
	d.desk.mu.Unlock()
}

// 手机看桌面期间，Mac 开关屏幕保护（excludeWindows 非空/清空）应实时推送 shielded/unshielded，
// 且手机通过 DeskReady.Shield 远程切换时会广播 shield_on/shield_off 并等待本机 GUI 确认。
func TestDeskShieldStateAndToggle(t *testing.T) {
	d := &Daemon{}
	localCtx := rpc.WithPeerPID(context.Background(), os.Getpid())

	withDeskSpawn(t, func(args []string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})

	events := make(chan mobile.DeskEvent, 8)
	watchCtx, watchCancel := context.WithCancel(context.Background())
	defer watchCancel()
	ready, err := d.deskStart(watchCtx, deskRequest(), func(ev mobile.DeskEvent) {
		events <- ev
	})
	if err != nil {
		t.Fatal(err)
	}
	if ready.Shield == nil || ready.Shielded {
		t.Fatalf("ready shield = (fn=%v, shielded=%v), want (non-nil, false)", ready.Shield != nil, ready.Shielded)
	}

	// 无本机桌面端订阅时，远程切换应快速返回 unavailable
	if _, err := ready.Shield(context.Background(), true); err == nil {
		t.Fatal("expected unavailable error when no local GUI subscriber")
	}

	// 接入本机桌面端订阅者，响应 shield_on / shield_off 并回报 excludeWindows
	srvConn, cliConn := net.Pipe()
	defer srvConn.Close()
	defer cliConn.Close()
	subCtx, subCancel := context.WithCancel(localCtx)
	defer subCancel()
	go func() {
		_ = d.deskSubscribe(subCtx, nil, srvConn, bufio.NewReader(srvConn))
	}()
	r := bufio.NewReader(cliConn)
	if _, err := r.ReadBytes('\n'); err != nil {
		t.Fatalf("read ack: %v", err)
	}
	if _, err := r.ReadBytes('\n'); err != nil {
		t.Fatalf("read snapshot: %v", err)
	}

	rejectNext := false
	rejectReason := ""
	var rejectMu sync.Mutex
	gotEvents := make(chan string, 4)
	go func() {
		for {
			line, err := r.ReadBytes('\n')
			if err != nil {
				return
			}
			var ev deskLocalEvent
			if json.Unmarshal(line, &ev) != nil {
				continue
			}
			switch ev.Event {
			case "shield_on":
				gotEvents <- ev.Event
				rejectMu.Lock()
				reject := rejectNext
				reason := rejectReason
				rejectNext = false
				rejectReason = ""
				rejectMu.Unlock()
				if reject {
					payload := map[string]any{"windows": []uint32{}, "ackSeq": ev.Seq}
					if reason != "" {
						payload["ackReason"] = reason
					}
					raw, _ := json.Marshal(payload)
					_, _ = d.deskSetExcludeWindows(localCtx, raw)
				} else {
					raw, _ := json.Marshal(map[string]any{"windows": []uint32{901}, "ackSeq": ev.Seq})
					_, _ = d.deskSetExcludeWindows(localCtx, raw)
				}
			case "shield_off":
				gotEvents <- ev.Event
				raw, _ := json.Marshal(map[string]any{"windows": []uint32{}, "ackSeq": ev.Seq})
				_, _ = d.deskSetExcludeWindows(localCtx, raw)
			}
		}
	}()

	waitState := func(want string) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case ev := <-events:
				if ev.Type == "state" && ev.State == want {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for desk state %q", want)
			}
		}
	}

	// 开启保护
	on, err := ready.Shield(context.Background(), true)
	if err != nil || !on {
		t.Fatalf("Shield(true) = (%v, %v), want (true, nil)", on, err)
	}
	if ev := <-gotEvents; ev != "shield_on" {
		t.Fatalf("local event = %q, want shield_on", ev)
	}
	waitState("shielded")

	// 已开启再次开启：幂等直接返回 true，不重复下发事件
	on, err = ready.Shield(context.Background(), true)
	if err != nil || !on {
		t.Fatalf("idempotent Shield(true) = (%v, %v), want (true, nil)", on, err)
	}

	// 关闭保护
	on, err = ready.Shield(context.Background(), false)
	if err != nil || on {
		t.Fatalf("Shield(false) = (%v, %v), want (false, nil)", on, err)
	}
	if ev := <-gotEvents; ev != "shield_off" {
		t.Fatalf("local event = %q, want shield_off", ev)
	}
	waitState("unshielded")

	// GUI 因锁屏/弹窗拒绝切换并回报 ackSeq：应立刻返回 unavailable，不卡满 3 秒超时
	rejectMu.Lock()
	rejectNext = true
	rejectMu.Unlock()
	start := time.Now()
	on, err = ready.Shield(context.Background(), true)
	if err == nil || on {
		t.Fatalf("rejected Shield(true) = (%v, %v), want (false, error)", on, err)
	}
	if ev := <-gotEvents; ev != "shield_on" {
		t.Fatalf("local event = %q, want shield_on", ev)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("rejected Shield(true) took too long: %v", elapsed)
	}

	// GUI 因未设置密码拒绝开启并回报 ackReason=password_required：应返回明确错误码
	rejectMu.Lock()
	rejectNext = true
	rejectReason = "password_required"
	rejectMu.Unlock()
	on, err = ready.Shield(context.Background(), true)
	if on || err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("password_required Shield(true) = (%v, %v), want password error", on, err)
	}
	if ev := <-gotEvents; ev != "shield_on" {
		t.Fatalf("local event = %q, want shield_on", ev)
	}

	// P2-1 回归：跨 Daemon 重启残留的越界旧 ackSeq（大于当前 d.desk.seq）必须被忽略，不得污染后续回执
	staleRaw, _ := json.Marshal(map[string]any{"windows": []uint32{}, "ackSeq": uint64(9999), "ackReason": "password_required"})
	if _, err := d.deskSetExcludeWindows(localCtx, staleRaw); err != nil {
		t.Fatalf("stale ackSeq call failed: %v", err)
	}
	d.desk.mu.Lock()
	gotAckSeq, gotAckReason := d.desk.excludeAckSeq, d.desk.excludeAckReason
	d.desk.mu.Unlock()
	if gotAckSeq >= 9999 {
		t.Fatalf("out-of-range ackSeq must be ignored, got excludeAckSeq=%d reason=%q", gotAckSeq, gotAckReason)
	}

	// 并发切换 excludeWindows：最终推送给观看端的保护态必须收敛到实际状态
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(v int) {
			defer wg.Done()
			if v%2 == 0 {
				d.deskUpdateExcludeWindows([]uint32{901})
			} else {
				d.deskUpdateExcludeWindows(nil)
			}
		}(i)
	}
	wg.Wait()
	// 先确保进入一次可观测的 shielded 态再落回 nil，避免 6 协程合并后 notifiedShielded 全程为 false 导致合法跳过重复 unshielded 推送。
	d.deskUpdateExcludeWindows([]uint32{901})
	d.deskUpdateExcludeWindows(nil)
	lastState := ""
	deadline := time.After(time.Second)
	for {
		d.desk.mu.Lock()
		settledFalse := !d.desk.notifiedShielded && len(d.desk.excludeWindows) == 0
		d.desk.mu.Unlock()
		if lastState == "unshielded" || (lastState == "" && settledFalse) {
			break
		}
		select {
		case ev := <-events:
			if ev.Type == "state" && (ev.State == "shielded" || ev.State == "unshielded") {
				lastState = ev.State
			}
		case <-deadline:
			t.Fatalf("final pushed shield state = %q, want unshielded", lastState)
		}
	}
	// 再等短暂窗口确认没有乱序滞后的 shielded 覆盖最终 unshielded
	quiet := time.NewTimer(30 * time.Millisecond)
	defer quiet.Stop()
	for {
		select {
		case ev := <-events:
			if ev.Type == "state" && (ev.State == "shielded" || ev.State == "unshielded") {
				lastState = ev.State
			}
		case <-quiet.C:
			if lastState == "shielded" {
				t.Fatalf("final pushed shield state = %q, want unshielded", lastState)
			}
			return
		}
	}
}

type slowExitDeskProc struct {
	*fakeDeskProc
	releaseExit chan struct{}
}

func (p *slowExitDeskProc) Wait() error {
	<-p.releaseExit
	return p.fakeDeskProc.Wait()
}

// 旧会话已被取消、子进程仍在收尾时，紧随其后的新订阅必须等待收尾并成功启动，不得误报 busy。
func TestDeskStartWaitsForCancelingSessionInsteadOfBusy(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		base := newFakeDeskProc(t, []desk.Frame{configFrame()}, false)
		if n == 1 {
			return &slowExitDeskProc{fakeDeskProc: base, releaseExit: release}, nil
		}
		return base, nil
	})
	d := &Daemon{}
	ctx1, cancel1 := context.WithCancel(context.Background())
	if _, err := d.deskStart(ctx1, deskRequest(), func(mobile.DeskEvent) {}); err != nil {
		t.Fatal(err)
	}
	// 活跃期间无 Force 仍应报 busy
	if _, err := d.deskStart(context.Background(), deskRequest(), func(mobile.DeskEvent) {}); err == nil || !strings.HasPrefix(err.Error(), "busy:") {
		t.Fatalf("active session should return busy, got %v", err)
	}

	cancel1()
	go func() {
		time.Sleep(80 * time.Millisecond)
		close(release)
	}()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	if _, err := d.deskStart(ctx2, deskRequest(), func(mobile.DeskEvent) {}); err != nil {
		t.Fatalf("restart during cleanup returned error: %v", err)
	}
}

// 旧会话的 end 通知阻塞（模拟半开连接写卡住）时，doneCh 必须先释放，不拖死后续新启动。
func TestDeskStartNotBlockedBySlowEndNotify(t *testing.T) {
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, false), nil
	})
	d := &Daemon{}
	blockEnd := make(chan struct{})
	defer close(blockEnd)
	endEntered := make(chan struct{})

	ctx1, cancel1 := context.WithCancel(context.Background())
	if _, err := d.deskStart(ctx1, deskRequest(), func(ev mobile.DeskEvent) {
		if ev.Type == "end" {
			close(endEntered)
			<-blockEnd
		}
	}); err != nil {
		t.Fatal(err)
	}

	cancel1()
	select {
	case <-endEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for end notify")
	}

	start := time.Now()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	if _, err := d.deskStart(ctx2, deskRequest(), func(mobile.DeskEvent) {}); err != nil {
		t.Fatalf("deskStart while old end notify is blocked: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("deskStart waited too long (%v) on slow end notify", elapsed)
	}
}
