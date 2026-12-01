package desk

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"slices"
	"testing"
	"time"
)

func TestCastStopsWithoutHello(t *testing.T) {
	oldQuiet, oldGone, oldHello := reportQuiet, reportGone, helloWait
	reportQuiet, reportGone = 200*time.Millisecond, 300*time.Millisecond
	helloWait = 400 * time.Millisecond
	t.Cleanup(func() {
		reportQuiet, reportGone, helloWait = oldQuiet, oldGone, oldHello
	})

	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	addr := freeUDP(t)
	start := time.Now()
	err := Cast(pr, io.Discard, addr, 0)
	if !errors.Is(err, ErrNoHello) {
		t.Fatalf("err = %v", err)
	}
	if elapsed := time.Since(start); elapsed < 300*time.Millisecond || elapsed > 2*time.Second {
		t.Fatalf("stopped after %s", elapsed)
	}
}

func TestCastQuietStartsAfterHello(t *testing.T) {
	oldQuiet, oldGone, oldHello := reportQuiet, reportGone, helloWait
	reportQuiet, reportGone = 300*time.Millisecond, 600*time.Millisecond
	helloWait = 5 * time.Second
	t.Cleanup(func() {
		reportQuiet, reportGone, helloWait = oldQuiet, oldGone, oldHello
	})

	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	addr := freeUDP(t)
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- Cast(pr, io.Discard, addr, 0) }()

	select {
	case err := <-done:
		t.Fatalf("stopped before hello: %v after %s", err, time.Since(start))
	case <-time.After(800 * time.Millisecond):
	}

	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_, toMac := TestKeys()
	aead, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	hello, err := Seal(aead, DirToMac, PacketHello, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(hello); err != nil {
		t.Fatal(err)
	}
	helloAt := time.Now()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoReport) {
			t.Fatalf("err = %v", err)
		}
		// 先暂停，到 reportGone 才结束
		sinceHello := time.Since(helloAt)
		if sinceHello < 500*time.Millisecond || sinceHello > 2*time.Second {
			t.Fatalf("report timer %s after hello, total %s", sinceHello, time.Since(start))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("did not stop after hello without reports")
	}
}

func TestCastReportResetsQuiet(t *testing.T) {
	oldQuiet, oldGone, oldHello := reportQuiet, reportGone, helloWait
	reportQuiet, reportGone = 300*time.Millisecond, 500*time.Millisecond
	helloWait = 3 * time.Second
	t.Cleanup(func() {
		reportQuiet, reportGone, helloWait = oldQuiet, oldGone, oldHello
	})

	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	addr := freeUDP(t)
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- Cast(pr, io.Discard, addr, 0) }()
	time.Sleep(30 * time.Millisecond)

	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_, toMac := TestKeys()
	aead, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	hello, err := Seal(aead, DirToMac, PacketHello, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write(hello); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 36)
	binary.BigEndian.PutUint32(body[12:16], 100)
	var n uint64 = 1
	until := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(until) {
		n++
		pkt, err := Seal(aead, DirToMac, PacketReport, n, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(pkt); err != nil {
			t.Fatal(err)
		}
		time.Sleep(40 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("stopped while reports were flowing: %v after %s", err, time.Since(start))
	default:
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoReport) {
			t.Fatalf("err = %v", err)
		}
		if time.Since(start) < 1500*time.Millisecond {
			t.Fatalf("quiet timer did not reset, stopped after %s", time.Since(start))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not stop after reports ended")
	}
}

// hello 丢了、报告照常到：按报告续命，不在 helloWait 到点时按没有 hello 断开。
func TestCastReportWithoutHello(t *testing.T) {
	oldQuiet, oldGone, oldHello := reportQuiet, reportGone, helloWait
	reportQuiet, reportGone = 300*time.Millisecond, 500*time.Millisecond
	helloWait = 400 * time.Millisecond
	t.Cleanup(func() {
		reportQuiet, reportGone, helloWait = oldQuiet, oldGone, oldHello
	})

	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	addr := freeUDP(t)
	done := make(chan error, 1)
	go func() { done <- Cast(pr, io.Discard, addr, 0) }()
	time.Sleep(30 * time.Millisecond)

	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_, toMac := TestKeys()
	aead, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 36)
	binary.BigEndian.PutUint32(body[12:16], 100)
	var n uint64
	until := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(until) {
		n++
		pkt, err := Seal(aead, DirToMac, PacketReport, n, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(pkt); err != nil {
			t.Fatal(err)
		}
		time.Sleep(40 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("stopped while reports were flowing: %v", err)
	default:
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoReport) {
			t.Fatalf("err = %v, want the report timeout once reports stop", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("did not stop after reports ended")
	}
}

// 断流超过 reportQuiet 先暂停：不结束，报告回来就接着发，请一个关键帧、码率减半
func TestCastPausesAndResumes(t *testing.T) {
	oldQuiet, oldGone, oldHello := reportQuiet, reportGone, helloWait
	reportQuiet, reportGone = 200*time.Millisecond, 3*time.Second
	helloWait = 3 * time.Second
	t.Cleanup(func() {
		reportQuiet, reportGone, helloWait = oldQuiet, oldGone, oldHello
	})

	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	ctrlR, ctrlW := io.Pipe()
	controls := make(chan Control, 16)
	go func() {
		for {
			c, err := ReadControl(ctrlR)
			if err != nil {
				return
			}
			controls <- c
		}
	}()
	addr := freeUDP(t)
	done := make(chan error, 1)
	go func() { done <- Cast(pr, ctrlW, addr, 0) }()
	time.Sleep(30 * time.Millisecond)
	conn, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	_, toMac := TestKeys()
	aead, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	var n uint64
	send := func(kind byte, body []byte) {
		n++
		pkt, err := Seal(aead, DirToMac, kind, n, body)
		if err != nil {
			t.Fatal(err)
		}
		conn.Write(pkt)
	}
	send(PacketHello, nil)
	// 断 1 秒：超过 reportQuiet，没到 reportGone
	time.Sleep(time.Second)
	select {
	case err := <-done:
		t.Fatalf("stopped during a short outage: %v", err)
	default:
	}
	body := make([]byte, 36)
	binary.BigEndian.PutUint32(body[12:16], 100)
	send(PacketReport, body)
	var key, bitrate bool
	deadline := time.After(2 * time.Second)
	for !key || !bitrate {
		select {
		case c := <-controls:
			key = key || c.Kind == CtrlKeyframe
			bitrate = bitrate || (c.Kind == CtrlBitrate && c.Bitrate < PictureBitrate(1920, 1080))
		case <-deadline:
			t.Fatalf("after resuming: keyframe %v, lower bitrate %v", key, bitrate)
		}
	}
	select {
	case err := <-done:
		t.Fatalf("stopped after resuming: %v", err)
	default:
	}
}

func TestAbortedSendDoesNotSkipSequence(t *testing.T) {
	toMobile, _ := TestKeys()
	seal, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	sink, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })
	c := &caster{conn: conn, sealAEAD: seal, peer: sink.LocalAddr()}
	t.Cleanup(func() { c.stop(nil) })
	payload := append([]byte{0, 0, 0, 1}, bytes.Repeat([]byte{0x11}, 30000)...)
	frame := Frame{Kind: KindVideo, Number: 1, Payload: payload}
	pkts := Packetize(frame, 0, CodecHEVC)
	if len(pkts) < 8 {
		t.Fatalf("packets %d", len(pkts))
	}
	done := make(chan struct{})
	go func() {
		c.sendFrame(pkts, true, 0, 0, 6_000_000, time.Time{})
		close(done)
	}()
	time.Sleep(4 * time.Millisecond)
	c.mu.Lock()
	c.sendGen++
	c.mu.Unlock()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("aborted send did not return")
	}
	c.mu.Lock()
	seq := c.seq
	c.mu.Unlock()
	if seq == 0 || int(seq) >= len(pkts) {
		t.Fatalf("seq=%d packets=%d", seq, len(pkts))
	}
	_ = sink.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	buf := make([]byte, 2048)
	var got []uint16
	for {
		n, _, err := sink.ReadFrom(buf)
		if err != nil {
			break
		}
		kind, _, plain, err := Open(seal, DirToMobile, buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		if kind == PacketTail {
			continue
		}
		if len(plain) < 21 {
			t.Fatalf("short video packet %d", len(plain))
		}
		got = append(got, binary.BigEndian.Uint16(plain[19:21]))
	}
	if len(got) != int(seq) {
		t.Fatalf("received %d, seq advanced %d", len(got), seq)
	}
	for i, s := range got {
		if s != uint16(i) {
			t.Fatalf("seq[%d]=%d", i, s)
		}
	}
}

func TestPeerFollowsHelloAndReport(t *testing.T) {
	toMobile, toMac := TestKeys()
	sealMobile, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	sealMac, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &caster{
		conn: conn, sealAEAD: sealMobile, openAEAD: sealMac,
		stopped: make(chan struct{}), quietDeadline: time.Now().Add(time.Minute),
		bitrate: 2_000_000, codec: CodecHEVC,
	}
	c.rate.reset(time.Now(), c.bitrate, rateCeil)
	go c.recv()
	t.Cleanup(func() { c.stop(nil) })

	mac := conn.LocalAddr().String()
	a := dialUDP(t, mac)
	b := dialUDP(t, mac)
	hello, err := Seal(sealMac, DirToMac, PacketHello, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Write(hello); err != nil {
		t.Fatal(err)
	}
	if !waitPeer(c, a.LocalAddr().String()) {
		t.Fatalf("peer after hello = %v", c.currentPeer())
	}
	body := make([]byte, 36)
	binary.BigEndian.PutUint32(body[12:16], 10)
	report, err := Seal(sealMac, DirToMac, PacketReport, 2, body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Write(report); err != nil {
		t.Fatal(err)
	}
	if !waitPeer(c, b.LocalAddr().String()) {
		t.Fatalf("peer after report = %v, want %s", c.currentPeer(), b.LocalAddr())
	}
	other := dialUDP(t, mac)
	if _, err := other.Write([]byte("not a packet")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := c.currentPeer().String(); got != b.LocalAddr().String() {
		t.Fatalf("undecryptable packet moved the peer to %s", got)
	}
	if err := c.send(PacketBeat, []byte("ping")); err != nil {
		t.Fatal(err)
	}
	_ = b.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 1500)
	n, err := b.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	kind, _, plain, err := Open(sealMobile, DirToMobile, buf[:n])
	if err != nil || kind != PacketBeat || string(plain) != "ping" {
		t.Fatalf("video path = %d %q %v", kind, plain, err)
	}
}

func freeUDP(t *testing.T) string {
	t.Helper()
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.LocalAddr().String()
	ln.Close()
	return addr
}

func dialUDP(t *testing.T, addr string) *net.UDPConn {
	t.Helper()
	c, err := net.Dial("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c.(*net.UDPConn)
}

func waitPeer(c *caster, want string) bool {
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if p := c.currentPeer(); p != nil && p.String() == want {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// 慢链路上一帧按码率的 1.5 倍摊开发，不一口气冲进去
func TestFramesArePacedToTheBitrate(t *testing.T) {
	toMobile, _ := TestKeys()
	seal, _ := NewAEAD(toMobile)
	conn, _ := net.ListenPacket("udp", "127.0.0.1:0")
	t.Cleanup(func() { conn.Close() })
	sink, _ := net.ListenPacket("udp", "127.0.0.1:0")
	t.Cleanup(func() { sink.Close() })
	c := &caster{conn: conn, sealAEAD: seal, peer: sink.LocalAddr()}
	t.Cleanup(func() { c.stop(nil) })
	frame := Frame{Kind: KindVideo, Number: 1, Keyframe: true, Payload: append([]byte{0, 0, 0, 1}, bytes.Repeat([]byte{0x22}, 12000)...)}
	pkts := Packetize(frame, 0, CodecHEVC)
	start := time.Now()
	c.sendFrame(pkts, true, 0, 0, 600_000, time.Time{})
	// 12 KB 多一点按 600 kbps 要 160ms 以上
	if d := time.Since(start); d < 120*time.Millisecond || d > time.Second {
		t.Fatalf("sent in %s", d)
	}
}

// 正在发的时候来的帧排队，不丢；积压超过一秒的量才丢普通帧、要关键帧；关键帧在路上时不再要
func TestQueueKeepsFramesUntilTheBudget(t *testing.T) {
	ctrlR, ctrlW := io.Pipe()
	controls := make(chan Control, 16)
	go func() {
		for {
			c, err := ReadControl(ctrlR)
			if err != nil {
				return
			}
			controls <- c
		}
	}()
	c := &caster{control: ctrlW, peer: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9}, bitrate: rateFloor}
	c.busy, c.sendingKey = true, true // 一个关键帧正在发
	small := Frame{Kind: KindVideo, Payload: make([]byte, 2000)}
	for range 5 {
		c.submit(small)
	}
	c.mu.Lock()
	queued, dropped, wait := len(c.queue), c.dropped, c.waitKey
	c.mu.Unlock()
	if queued != 5 || dropped != 0 || wait {
		t.Fatalf("queued %d dropped %d waitKey %v", queued, dropped, wait)
	}
	// 600 kbps 一秒是 75 KB：再来一个 80 KB 的普通帧就超了
	c.submit(Frame{Kind: KindVideo, Payload: make([]byte, 80_000)})
	c.mu.Lock()
	queued, wait = len(c.queue), c.waitKey
	c.mu.Unlock()
	if queued != 0 || !wait {
		t.Fatalf("over budget: queued %d waitKey %v", queued, wait)
	}
	// 关键帧还在发：这次不要，排到之后再要
	select {
	case got := <-controls:
		t.Fatalf("asked for a keyframe while one was sending: %+v", got)
	case <-time.After(100 * time.Millisecond):
	}
	c.mu.Lock()
	armed := c.keyArmed
	c.busy, c.sendingKey = false, false
	c.mu.Unlock()
	if !armed {
		t.Fatal("the request was not kept for later")
	}
	select {
	case got := <-controls:
		if got.Kind != CtrlKeyframe {
			t.Fatalf("control %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("no keyframe after the one in flight finished")
	}
}

// 码率压到最低一档：帧率降到 10、长边减半（15 帧起就减半）；子进程按半尺寸重报配置时码率照旧，不按新画面重新起步
func TestLowestStepHalvesThePicture(t *testing.T) {
	ctrlR, ctrlW := io.Pipe()
	controls := make(chan Control, 16)
	go func() {
		for {
			c, err := ReadControl(ctrlR)
			if err != nil {
				return
			}
			controls <- c
		}
	}()
	framesR, framesW := io.Pipe()
	c := &caster{control: ctrlW, fps: 60, stopped: make(chan struct{})}
	go c.readFrames(framesR)
	WriteFrame(framesW, Frame{Kind: KindConfig, Payload: MarshalConfig(Config{Codec: CodecHEVC, Width: 1920, Height: 1246})})
	full := PictureBitrate(1920, 1246)
	waitFor := func(want func(Control) bool, what string) Control {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case got := <-controls:
				if want(got) {
					return got
				}
			case <-deadline:
				t.Fatalf("no %s", what)
			}
		}
	}
	time.Sleep(50 * time.Millisecond)
	c.mu.Lock()
	if c.bitrate != full || c.fullBit != full {
		t.Fatalf("start bitrate %d full %d", c.bitrate, c.fullBit)
	}
	c.bitrate = rateFloor
	c.mu.Unlock()
	c.applyFPS(rateFloor)
	waitFor(func(x Control) bool { return x.Kind == CtrlFPS && x.FPS == 10 }, "fps 10")
	waitFor(func(x Control) bool { return x.Kind == CtrlScale && x.Scale == 2 }, "scale 1/2")

	WriteFrame(framesW, Frame{Kind: KindConfig, Payload: MarshalConfig(Config{Codec: CodecHEVC, Width: 960, Height: 622, FullWidth: 1920, FullHeight: 1246})})
	got := waitFor(func(x Control) bool { return x.Kind == CtrlBitrate }, "bitrate after rescale")
	if got.Bitrate != rateFloor {
		t.Fatalf("bitrate after rescale %d", got.Bitrate)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bitrate != rateFloor || c.fullBit != full {
		t.Fatalf("rescale reset the rate: bitrate %d full %d", c.bitrate, c.fullBit)
	}
	framesW.Close()
}

// 手机点名的包用新计数器原样补发；不在缓存里的不补；超过这一秒的额度不补
func TestNackResendsRememberedPackets(t *testing.T) {
	toMobile, _ := TestKeys()
	seal, _ := NewAEAD(toMobile)
	conn, _ := net.ListenPacket("udp", "127.0.0.1:0")
	t.Cleanup(func() { conn.Close() })
	sink, _ := net.ListenPacket("udp", "127.0.0.1:0")
	t.Cleanup(func() { sink.Close() })
	c := &caster{conn: conn, sealAEAD: seal, peer: sink.LocalAddr(), bitrate: 4_000_000}
	t.Cleanup(func() { c.stop(nil) })
	frame := Frame{Kind: KindVideo, Number: 1, Payload: append([]byte{0, 0, 0, 1}, bytes.Repeat([]byte{0x33}, 6000)...)}
	pkts := Packetize(frame, 100, CodecHEVC)
	c.sendFrame(pkts, false, 0, 100, 50_000_000, time.Time{})
	read := func() (counters []uint64, seqs []uint16) {
		_ = sink.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		buf := make([]byte, 2048)
		for {
			n, _, err := sink.ReadFrom(buf)
			if err != nil {
				return
			}
			kind, counter, plain, err := Open(seal, DirToMobile, buf[:n])
			if err != nil {
				t.Fatalf("err %v", err)
			}
			if kind == PacketTail || kind == PacketParity {
				continue
			}
			if kind != PacketVideo {
				t.Fatalf("kind %d", kind)
			}
			counters = append(counters, counter)
			seqs = append(seqs, binary.BigEndian.Uint16(plain[19:21]))
		}
	}
	first, _ := read()
	nack := []byte{0, 102, 0, 101, 0x30, 0x39} // 102、101，和一个没发过的 12345
	c.resend(nack)
	counters, seqs := read()
	if len(seqs) != 2 || seqs[0] != 102 || seqs[1] != 101 {
		t.Fatalf("resent %v", seqs)
	}
	if counters[0] <= first[len(first)-1] {
		t.Fatalf("resend reused counter %d", counters[0])
	}
	// 额度是发送节奏的四分之一：4 Mbps 时 1.5 Mbit，一个包 9.6 kbit，最多再补 150 个左右
	for range 200 {
		c.resend([]byte{0, 101})
	}
	_, more := read()
	if len(more) < 100 || len(more) > 160 {
		t.Fatalf("resent %d past the budget", len(more))
	}
}

// 关键帧按节奏摊开时，后面的帧在 Mac 这边多等的那份不算网络排队
func TestOwnDelayIsTheExcessOverTheFloor(t *testing.T) {
	c := &caster{}
	now := time.Unix(1_700_000_000, 0)
	for i := range 20 {
		c.noteOwn(now.Add(time.Duration(i)*100*time.Millisecond), 10*time.Millisecond)
	}
	at := now.Add(2 * time.Second)
	for i := range 5 {
		c.noteOwn(at.Add(time.Duration(i)*20*time.Millisecond), 310*time.Millisecond)
	}
	if d := c.ownDelay(at.Add(100 * time.Millisecond)); d != 300*time.Millisecond {
		t.Fatalf("own delay %s", d)
	}
	if d := c.ownDelay(at.Add(2 * time.Second)); d != 0 {
		t.Fatalf("stale samples still count: %s", d)
	}
	// 10 秒前的样本不再算基线
	c.noteOwn(at.Add(20*time.Second), 50*time.Millisecond)
	if len(c.own) != 1 {
		t.Fatalf("kept %d old samples", len(c.own))
	}
}

// 手机的 hello 之前编出来的帧攒着，hello 一到就从关键帧起发出去：画面不动时不会再有新帧
func TestFramesBeforeHelloWaitForThePeer(t *testing.T) {
	c := &caster{control: io.Discard, bitrate: rateFloor}
	c.busy, c.sendingKey = true, true // 不真发，只看排队
	c.submit(Frame{Kind: KindVideo, Number: 1, Payload: make([]byte, 100)})
	c.submit(Frame{Kind: KindVideo, Number: 2, Keyframe: true, Payload: make([]byte, 100)})
	c.submit(Frame{Kind: KindVideo, Number: 3, Payload: make([]byte, 100)})
	c.mu.Lock()
	queued, early := len(c.queue), len(c.early)
	c.mu.Unlock()
	if queued != 0 || early != 2 {
		t.Fatalf("before hello: queued %d early %d", queued, early)
	}
	c.notePeer(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 9})
	c.sendEarly()
	c.submit(Frame{Kind: KindVideo, Number: 4, Payload: make([]byte, 100)})
	c.mu.Lock()
	var got []uint64
	for _, f := range c.queue {
		got = append(got, f.Number)
	}
	c.mu.Unlock()
	if !slices.Equal(got, []uint64{2, 3, 4}) {
		t.Fatalf("after hello queued %v", got)
	}
}

// 常驻进程重新拉起子进程后，码率、帧率上限和长边除数按这边记着的补发给新子进程
func TestRestartedHelperGetsTheCurrentSettings(t *testing.T) {
	ctrlR, ctrlW := io.Pipe()
	got := make(chan Control, 8)
	go func() {
		for {
			c, err := ReadControl(ctrlR)
			if err != nil {
				return
			}
			got <- c
		}
	}()
	c := &caster{control: ctrlW, bitrate: 900_000, fps: 15, scale: 2, stopped: make(chan struct{})}
	pr, pw := io.Pipe()
	go c.readFrames(pr)
	if err := WriteFrame(pw, Frame{Kind: KindStatus, Payload: []byte{StatusRestarted}}); err != nil {
		t.Fatal(err)
	}
	want := []Control{{Kind: CtrlBitrate, Bitrate: 900_000}, {Kind: CtrlFPS, FPS: 15}, {Kind: CtrlResolution, Scale: 2}}
	for _, w := range want {
		select {
		case x := <-got:
			if x.Kind != w.Kind || x.Bitrate != w.Bitrate || x.FPS != w.FPS || x.Scale != w.Scale {
				t.Fatalf("got %+v, want %+v", x, w)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no %+v", w)
		}
	}
	pw.Close()
	ctrlW.Close()
}

// 每个子进程启动时报一次锁屏状态，锁屏、解锁只在变了时转给手机：
// 解锁那一刻子进程重启时，新子进程报的没锁把手机从锁屏放出来；没锁时启动、重启都不报
func TestLockStateForwardedOnChange(t *testing.T) {
	locked := Frame{Kind: KindStatus, Payload: []byte{StatusLocked}}
	unlocked := Frame{Kind: KindStatus, Payload: []byte{StatusUnlocked}}
	restarted := Frame{Kind: KindStatus, Payload: []byte{StatusRestarted}}
	config := Frame{Kind: KindConfig, Payload: MarshalConfig(Config{Codec: CodecHEVC, Width: 1920, Height: 1080, FullWidth: 1920, FullHeight: 1080})}
	for _, tc := range []struct {
		name   string
		frames []Frame
		want   []byte
	}{
		{"unlock restarts the helper", []Frame{locked, config, restarted, unlocked, config}, []byte{StatusLocked, StatusUnlocked}},
		{"restart while locked", []Frame{locked, config, restarted, locked, config}, []byte{StatusLocked}},
		{"restart while unlocked", []Frame{unlocked, config, restarted, unlocked, config}, nil},
		{"lock and unlock while watching", []Frame{unlocked, config, locked, unlocked, locked}, []byte{StatusLocked, StatusUnlocked, StatusLocked}},
	} {
		statuses := make(chan byte, 8)
		c := &caster{control: io.Discard, fps: 60, stopped: make(chan struct{}), onStatus: func(b byte) { statuses <- b }}
		framesR, framesW := io.Pipe()
		done := make(chan struct{})
		go func() { c.readFrames(framesR); close(done) }()
		for _, f := range tc.frames {
			WriteFrame(framesW, f)
		}
		framesW.Close()
		<-done
		close(statuses)
		var got []byte
		for b := range statuses {
			got = append(got, b)
		}
		if !bytes.Equal(got, tc.want) {
			t.Errorf("%s: statuses %v, want %v", tc.name, got, tc.want)
		}
	}
}

// 画面配置比手机的 hello 先到：先按中转起步，第一次认出直连换成直连的起始码率；
// 之后换线路只改上限，降下来的码率不跳回去
func TestPathSetsStartBitrate(t *testing.T) {
	var control bytes.Buffer
	c := &caster{control: &control, fps: 60, codec: CodecHEVC}
	c.fullW, c.fullH = 1920, 1246
	c.haveConfig = true
	c.fullBit = PictureBitrate(1920, 1246)
	c.bitrate = c.fullBit
	c.rate.reset(time.Now(), c.bitrate, relayCeil)

	c.setPath(true, true)
	if want := DirectBitrate(1920, 1246); c.bitrate != want || c.rate.maxBit != rateCeil {
		t.Fatalf("direct: bitrate %d ceiling %d, want %d %d", c.bitrate, c.rate.maxBit, want, rateCeil)
	}
	if ctl, err := ReadControl(&control); err != nil || ctl.Kind != CtrlBitrate || ctl.Bitrate != c.bitrate {
		t.Fatalf("control %+v %v", ctl, err)
	}
	c.setPath(false, false)
	if c.bitrate != relayCeil || c.rate.maxBit != relayCeil || c.rate.bitrate != relayCeil {
		t.Fatalf("relay: bitrate %d ceiling %d", c.bitrate, c.rate.maxBit)
	}
	// 拥堵降到 2 Mbps 后打洞成直连：只放开上限
	c.bitrate, c.rate.bitrate = 2_000_000, 2_000_000
	c.setPath(true, false)
	if c.bitrate != 2_000_000 || c.rate.maxBit != rateCeil {
		t.Fatalf("punched: bitrate %d ceiling %d", c.bitrate, c.rate.maxBit)
	}
}

func TestReportBeatRTTEchoAndLegacyCompat(t *testing.T) {
	toMobile, toMac := TestKeys()
	sealMobile, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	sealMac, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &caster{
		conn: conn, sealAEAD: sealMobile, openAEAD: sealMac,
		stopped: make(chan struct{}), quietDeadline: time.Now().Add(time.Minute),
		bitrate: 4_000_000, codec: CodecHEVC,
	}
	c.rate.reset(time.Now(), c.bitrate, rateCeil)
	go c.recv()
	t.Cleanup(func() { c.stop(nil) })

	phone := dialUDP(t, conn.LocalAddr().String())
	var seq uint64
	send := func(kind byte, body []byte) {
		t.Helper()
		seq++
		pkt, err := Seal(sealMac, DirToMac, kind, seq, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := phone.Write(pkt); err != nil {
			t.Fatal(err)
		}
	}
	readBeat := func(wait time.Duration) ([]byte, bool) {
		t.Helper()
		_ = phone.SetReadDeadline(time.Now().Add(wait))
		buf := make([]byte, 1500)
		n, err := phone.Read(buf)
		if err != nil {
			return nil, false
		}
		kind, _, plain, err := Open(sealMobile, DirToMobile, buf[:n])
		if err != nil || kind != PacketBeat {
			t.Fatalf("kind=%d err=%v", kind, err)
		}
		return plain, true
	}

	// 旧版 36 字节 report 不触发主动回显 beat，且 sendBeat 维持 16 字节格式
	legacy := make([]byte, 36)
	binary.BigEndian.PutUint32(legacy[12:16], 10)
	send(PacketReport, legacy)
	if !waitPeer(c, phone.LocalAddr().String()) {
		t.Fatal("peer not learned from legacy report")
	}
	if _, ok := readBeat(50 * time.Millisecond); ok {
		t.Fatal("legacy 36B report triggered unsolicited beat")
	}
	c.sendBeat()
	plain, ok := readBeat(200 * time.Millisecond)
	if !ok || len(plain) != 16 {
		t.Fatalf("legacy beat len=%d ok=%v, want 16", len(plain), ok)
	}

	// 新版 44 字节 report 首次到达立即回显 28 字节 beat（含 echoMonoUs 与 holdUs）
	rep1 := make([]byte, 44)
	binary.BigEndian.PutUint32(rep1[12:16], 20)
	binary.BigEndian.PutUint64(rep1[36:44], 123_456_789)
	send(PacketReport, rep1)
	plain, ok = readBeat(200 * time.Millisecond)
	if !ok || len(plain) != 28 {
		t.Fatalf("first echo beat len=%d ok=%v, want 28", len(plain), ok)
	}
	if got := binary.BigEndian.Uint64(plain[16:24]); got != 123_456_789 {
		t.Fatalf("echoMonoUs=%d, want 123456789", got)
	}
	if hold := binary.BigEndian.Uint32(plain[24:28]); hold > 50_000 {
		t.Fatalf("initial holdUs=%d too large", hold)
	}

	// 200ms 内再次收到带单调时钟的 report 不重复触发主动 beat
	rep2 := make([]byte, 44)
	binary.BigEndian.PutUint32(rep2[12:16], 20)
	binary.BigEndian.PutUint64(rep2[36:44], 123_556_789)
	send(PacketReport, rep2)
	if _, ok := readBeat(60 * time.Millisecond); ok {
		t.Fatal("second report within 200ms triggered extra beat")
	}

	// 超过 200ms 后再发 report 立即回显新的 clientMonoUs
	time.Sleep(160 * time.Millisecond)
	rep3 := make([]byte, 44)
	binary.BigEndian.PutUint32(rep3[12:16], 20)
	binary.BigEndian.PutUint64(rep3[36:44], 123_756_789)
	send(PacketReport, rep3)
	plain, ok = readBeat(200 * time.Millisecond)
	if !ok || len(plain) != 28 {
		t.Fatalf("periodic echo beat len=%d ok=%v, want 28", len(plain), ok)
	}
	if got := binary.BigEndian.Uint64(plain[16:24]); got != 123_756_789 {
		t.Fatalf("echoMonoUs=%d, want 123756789", got)
	}
}

func TestPacketTailFiresAndCleansUpOnStop(t *testing.T) {
	toMobile, _ := TestKeys()
	seal, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	sink, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })

	c := &caster{conn: conn, sealAEAD: seal, peer: sink.LocalAddr(), bitrate: 8_000_000, stopped: make(chan struct{})}
	t.Cleanup(func() { c.stop(nil) })
	frame := Frame{Kind: KindVideo, Number: 1, Payload: append([]byte{0, 0, 0, 1}, bytes.Repeat([]byte{0x44}, 4000)...)}
	pkts := Packetize(frame, 500, CodecHEVC)
	c.sendFrame(pkts, false, 0, 500, 50_000_000, time.Time{})
	wantSeq := uint16(500 + len(pkts))
	wantTail := wantSeq - 1

	_ = sink.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	buf := make([]byte, 2048)
	var tailSeq uint16
	var sawTail bool
	videoCount := 0
	for {
		n, _, err := sink.ReadFrom(buf)
		if err != nil {
			break
		}
		kind, _, plain, err := Open(seal, DirToMobile, buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		switch kind {
		case PacketVideo:
			videoCount++
		case PacketTail:
			if len(plain) != 2 {
				t.Fatalf("tail len=%d, want 2", len(plain))
			}
			tailSeq = binary.BigEndian.Uint16(plain)
			sawTail = true
		}
	}
	if videoCount != len(pkts) || !sawTail || tailSeq != wantTail {
		t.Fatalf("video=%d/%d sawTail=%v tailSeq=%d want=%d", videoCount, len(pkts), sawTail, tailSeq, wantTail)
	}
	c.mu.Lock()
	gotSeq := c.seq
	c.mu.Unlock()
	if gotSeq != wantSeq {
		t.Fatalf("tail modified seq: got=%d want=%d", gotSeq, wantSeq)
	}
	// PacketTail 不覆盖 hist 重传槽，最后一个视频包仍可补发
	var nack [2]byte
	binary.BigEndian.PutUint16(nack[:], wantTail)
	c.resend(nack[:])
	_ = sink.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	n, _, err := sink.ReadFrom(buf)
	if err != nil {
		t.Fatalf("resend after tail failed: %v", err)
	}
	kind, _, plain, err := Open(seal, DirToMobile, buf[:n])
	if err != nil || kind != PacketVideo || binary.BigEndian.Uint16(plain[19:21]) != wantTail {
		t.Fatalf("resent kind=%d seq=%d err=%v", kind, binary.BigEndian.Uint16(plain[19:21]), err)
	}

	// stop 后定时器和回调均安全清理，不会再发送尾包
	conn2, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sink2, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink2.Close() })
	c2 := &caster{conn: conn2, sealAEAD: seal, peer: sink2.LocalAddr(), bitrate: 8_000_000, stopped: make(chan struct{})}
	c2.sendFrame(pkts, false, 0, 10, 50_000_000, time.Time{})
	c2.stop(nil)
	c2.mu.Lock()
	timerAfterStop := c2.tailTimer
	c2.mu.Unlock()
	if timerAfterStop != nil {
		t.Fatal("tailTimer was not cleared on stop")
	}
	_ = sink2.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
	for {
		n, _, err := sink2.ReadFrom(buf)
		if err != nil {
			break
		}
		kind, _, _, err := Open(seal, DirToMobile, buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		if kind == PacketTail {
			t.Fatal("PacketTail sent after stop")
		}
	}
}

func TestMicroBurstPacing(t *testing.T) {
	toMobile, _ := TestKeys()
	seal, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	sink, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })

	c := &caster{conn: conn, sealAEAD: seal, peer: sink.LocalAddr(), stopped: make(chan struct{})}
	t.Cleanup(func() { c.stop(nil) })

	// 小于 3ms 微突发预算（24 Mbps * 3ms = 9 KB）的普通 P 帧应免 Sleep 直接发完
	smallFrame := Frame{Kind: KindVideo, Number: 1, Payload: append([]byte{0, 0, 0, 1}, bytes.Repeat([]byte{0x55}, 6000)...)}
	smallPkts := Packetize(smallFrame, 0, CodecHEVC)
	start := time.Now()
	c.sendFrame(smallPkts, false, 0, 0, 24_000_000, time.Time{})
	if d := time.Since(start); d > 10*time.Millisecond {
		t.Fatalf("small P-frame took %s, expected micro-burst without sleep", d)
	}

	// 超出微突发预算（2 Mbps * 3ms = 750 B）的普通大帧仍按超出比特平滑摊开发送
	largeFrame := Frame{Kind: KindVideo, Number: 2, Payload: append([]byte{0, 0, 0, 1}, bytes.Repeat([]byte{0x66}, 30000)...)}
	largePkts := Packetize(largeFrame, 100, CodecHEVC)
	start = time.Now()
	c.sendFrame(largePkts, false, 0, 100, 2_000_000, time.Time{})
	if d := time.Since(start); d < 80*time.Millisecond || d > 500*time.Millisecond {
		t.Fatalf("large P-frame paced in %s, expected ~120ms", d)
	}
}

func TestPureMoveSuppressesBeatWhileReliableSendsBeat(t *testing.T) {
	movePlain, err := EncodeInput([]Event{{Kind: EventMove, X: 100, Y: 200}})
	if err != nil {
		t.Fatal(err)
	}
	downPlain, err := EncodeInput([]Event{{Kind: EventDown, Seq: 1, Button: ButtonLeft, Clicks: 1, X: 100, Y: 200}})
	if err != nil {
		t.Fatal(err)
	}
	if InputHasReliable(movePlain) {
		t.Fatal("pure EventMove reported as reliable")
	}
	if InputHasReliable([]byte{0xff}) {
		t.Fatal("malformed input reported as reliable")
	}
	if !InputHasReliable(downPlain) {
		t.Fatal("EventDown not reported as reliable")
	}

	toMobile, toMac := TestKeys()
	sealMobile, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	sealMac, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var ctrl bytes.Buffer
	c := &caster{
		conn: conn, sealAEAD: sealMobile, openAEAD: sealMac,
		onInput: NewInputForwarder(&ctrl),
		stopped: make(chan struct{}), quietDeadline: time.Now().Add(time.Minute),
		bitrate: 4_000_000, codec: CodecHEVC,
	}
	c.rate.reset(time.Now(), c.bitrate, rateCeil)
	go c.recv()
	t.Cleanup(func() { c.stop(nil) })

	phone := dialUDP(t, conn.LocalAddr().String())
	var seq uint64
	send := func(kind byte, body []byte) {
		t.Helper()
		seq++
		pkt, err := Seal(sealMac, DirToMac, kind, seq, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := phone.Write(pkt); err != nil {
			t.Fatal(err)
		}
	}
	readBeat := func(wait time.Duration) (uint64, bool) {
		t.Helper()
		_ = phone.SetReadDeadline(time.Now().Add(wait))
		buf := make([]byte, 1500)
		n, err := phone.Read(buf)
		if err != nil {
			return 0, false
		}
		kind, _, plain, err := Open(sealMobile, DirToMobile, buf[:n])
		if err != nil || kind != PacketBeat || len(plain) < 16 {
			t.Fatalf("kind=%d len=%d err=%v", kind, len(plain), err)
		}
		return binary.BigEndian.Uint64(plain[8:16]), true
	}

	send(PacketHello, nil)
	if !waitPeer(c, phone.LocalAddr().String()) {
		t.Fatal("peer not set")
	}

	// 纯 EventMove 不触发 PacketBeat
	send(PacketInput, movePlain)
	if ack, ok := readBeat(80 * time.Millisecond); ok {
		t.Fatalf("pure EventMove triggered beat ack=%d", ack)
	}

	// 含必达事件正常触发 PacketBeat 并回传 ack=1
	send(PacketInput, downPlain)
	ack, ok := readBeat(200 * time.Millisecond)
	if !ok || ack != 1 {
		t.Fatalf("reliable EventDown beat ok=%v ack=%d, want 1", ok, ack)
	}

	// 重传已确认的必达事件仍会回发 PacketBeat（保证手机能收到确认停止重传）
	send(PacketInput, downPlain)
	ack, ok = readBeat(200 * time.Millisecond)
	if !ok || ack != 1 {
		t.Fatalf("retransmitted EventDown beat ok=%v ack=%d, want 1", ok, ack)
	}

	// 再发纯 EventMove 仍不触发 PacketBeat
	send(PacketInput, movePlain)
	if ack, ok := readBeat(80 * time.Millisecond); ok {
		t.Fatalf("second pure EventMove triggered beat ack=%d", ack)
	}
}

func recoverSingleFromParity(t *testing.T, parity []byte, received map[uint16][]byte) (uint16, []byte) {
	t.Helper()
	if len(parity) < parityHeaderSize {
		t.Fatalf("short parity %d", len(parity))
	}
	baseSeq := binary.BigEndian.Uint16(parity[0:2])
	count := int(parity[2])
	lenXor := binary.BigEndian.Uint16(parity[4:6])
	bodyXor := parity[6:]
	var missSeq uint16
	missCount := 0
	for i := range count {
		s := baseSeq + uint16(i)
		if _, ok := received[s]; !ok {
			missSeq = s
			missCount++
		}
	}
	if missCount != 1 {
		t.Fatalf("missCount=%d want 1", missCount)
	}
	for i := range count {
		s := baseSeq + uint16(i)
		if s == missSeq {
			continue
		}
		lenXor ^= uint16(len(received[s]))
	}
	recLen := int(lenXor)
	if recLen < 29 || recLen > len(bodyXor) {
		t.Fatalf("bad recLen=%d bodyXor=%d", recLen, len(bodyXor))
	}
	rec := append([]byte(nil), bodyXor[:recLen]...)
	for i := range count {
		s := baseSeq + uint16(i)
		if s == missSeq {
			continue
		}
		p := received[s]
		for j := range min(len(p), recLen) {
			rec[j] ^= p[j]
		}
	}
	return missSeq, rec
}

func TestParityRecoveryAndBitrateGate(t *testing.T) {
	toMobile, _ := TestKeys()
	seal, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	sink, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })

	// 16 包帧（>= 3 Mbps）应按 8+8 均分两块发出 2 个 PacketParity，单包（含尾包）丢失均可 0-RTT 原样还原
	c := &caster{conn: conn, sealAEAD: seal, peer: sink.LocalAddr(), bitrate: 8_000_000, stopped: make(chan struct{})}
	t.Cleanup(func() { c.stop(nil) })
	frame := Frame{Kind: KindVideo, Number: 11, LTR: true, Recovery: true, Payload: append([]byte{0, 0, 0, 1}, bytes.Repeat([]byte{0x26, 0x01, 0xab}, 6000)...)}
	pkts := Packetize(frame, 1000, CodecHEVC)
	if len(pkts) < 12 || len(pkts) > 20 {
		t.Fatalf("unexpected pkts=%d", len(pkts))
	}
	// 验证 MTU 余量：视频包明文 + 6B 奇偶头 + 25B AEAD <= PacketLimit
	for i, p := range pkts {
		if len(p)+parityHeaderSize+25 > PacketLimit {
			t.Fatalf("pkt[%d] len=%d exceeds parity MTU budget", i, len(p))
		}
		if p[0]&0x06 != 0x06 {
			t.Fatalf("pkt[%d] flags=%#x, want LTR|Recovery", i, p[0])
		}
	}
	c.sendFrame(pkts, false, 0, 1000, 80_000_000, time.Time{})

	_ = sink.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	buf := make([]byte, 2048)
	videos := map[uint16][]byte{}
	var parities [][]byte
	for {
		n, _, err := sink.ReadFrom(buf)
		if err != nil {
			break
		}
		kind, _, plain, err := Open(seal, DirToMobile, buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		switch kind {
		case PacketVideo:
			videos[binary.BigEndian.Uint16(plain[19:21])] = append([]byte(nil), plain...)
		case PacketParity:
			parities = append(parities, append([]byte(nil), plain...))
		}
	}
	if len(videos) != len(pkts) || len(parities) != 2 {
		t.Fatalf("videos=%d/%d parities=%d, want 2", len(videos), len(pkts), len(parities))
	}
	// 块 1 丢中间包，0-RTT 还原核验
	dropMid := uint16(1003)
	partial1 := make(map[uint16][]byte, len(videos)-1)
	for k, v := range videos {
		if k != dropMid {
			partial1[k] = v
		}
	}
	gotSeq, gotPlain := recoverSingleFromParity(t, parities[0], partial1)
	if gotSeq != dropMid || !bytes.Equal(gotPlain, videos[dropMid]) {
		t.Fatalf("mid recovery mismatch seq=%d", gotSeq)
	}
	// 块 2 丢最后一包（带 RTP Marker 的尾包），0-RTT 还原核验
	dropTail := uint16(1000 + len(pkts) - 1)
	partial2 := make(map[uint16][]byte, len(videos)-1)
	for k, v := range videos {
		if k != dropTail {
			partial2[k] = v
		}
	}
	gotSeq, gotPlain = recoverSingleFromParity(t, parities[1], partial2)
	if gotSeq != dropTail || !bytes.Equal(gotPlain, videos[dropTail]) || gotPlain[18]&0x80 == 0 {
		t.Fatalf("tail recovery mismatch seq=%d", gotSeq)
	}

	// < 3 Mbps 弱网档自动停发 PacketParity
	cLow := &caster{conn: conn, sealAEAD: seal, peer: sink.LocalAddr(), bitrate: 800_000, stopped: make(chan struct{})}
	t.Cleanup(func() { cLow.stop(nil) })
	cLow.sendFrame(pkts[:4], false, 0, 2000, 80_000_000, time.Time{})
	_ = sink.SetReadDeadline(time.Now().Add(60 * time.Millisecond))
	for {
		n, _, err := sink.ReadFrom(buf)
		if err != nil {
			break
		}
		kind, _, _, err := Open(seal, DirToMobile, buf[:n])
		if err != nil {
			t.Fatal(err)
		}
		if kind == PacketParity {
			t.Fatal("PacketParity sent below 3 Mbps threshold")
		}
	}
}

func TestPreferLTRRefreshCooldownAndAckFrame(t *testing.T) {
	toMobile, toMac := TestKeys()
	sealMobile, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	sealMac, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctrlR, ctrlW := io.Pipe()
	controls := make(chan Control, 16)
	go func() {
		for {
			ctl, err := ReadControl(ctrlR)
			if err != nil {
				return
			}
			controls <- ctl
		}
	}()
	c := &caster{
		conn: conn, sealAEAD: sealMobile, openAEAD: sealMac, control: ctrlW,
		stopped: make(chan struct{}), quietDeadline: time.Now().Add(time.Minute),
		bitrate: 8_000_000, codec: CodecHEVC, latestFrame: 100,
	}
	c.rate.reset(time.Now(), c.bitrate, rateCeil)
	go c.recv()
	t.Cleanup(func() {
		c.stop(nil)
		ctrlW.Close()
	})

	phone := dialUDP(t, conn.LocalAddr().String())
	var seq uint64
	send := func(kind byte, body []byte) {
		t.Helper()
		seq++
		pkt, err := Seal(sealMac, DirToMac, kind, seq, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := phone.Write(pkt); err != nil {
			t.Fatal(err)
		}
	}
	nextCtrl := func(wait time.Duration) (Control, bool) {
		t.Helper()
		select {
		case ctl := <-controls:
			return ctl, true
		case <-time.After(wait):
			return Control{}, false
		}
	}

	// 旧版 44B report 不发 CtrlAckFrame；新版 52B report 携带 lastGoodFrame 转发 CtrlAckFrame 且单调去重
	rep44 := make([]byte, 44)
	binary.BigEndian.PutUint32(rep44[12:16], 10)
	binary.BigEndian.PutUint64(rep44[36:44], 1000)
	send(PacketReport, rep44)
	if !waitPeer(c, phone.LocalAddr().String()) {
		t.Fatal("peer not learned")
	}
	if ctl, ok := nextCtrl(50 * time.Millisecond); ok {
		t.Fatalf("44B report emitted unexpected control %+v", ctl)
	}

	rep52 := make([]byte, 52)
	binary.BigEndian.PutUint32(rep52[12:16], 10)
	binary.BigEndian.PutUint64(rep52[36:44], 2000)
	binary.BigEndian.PutUint64(rep52[44:52], 77)
	send(PacketReport, rep52)
	ctl, ok := nextCtrl(200 * time.Millisecond)
	if !ok || ctl.Kind != CtrlAckFrame || ctl.Frame != 77 {
		t.Fatalf("got control %+v ok=%v, want CtrlAckFrame(77)", ctl, ok)
	}
	// 相同帧号不重复转发
	send(PacketReport, rep52)
	if ctl, ok := nextCtrl(40 * time.Millisecond); ok {
		t.Fatalf("duplicate ack frame emitted %+v", ctl)
	}

	// PacketKeyframe([1]) 走 askRefresh（35ms 冷却、不置 waitKey），空载荷走 askKey（CtrlKeyframe）
	send(PacketKeyframe, []byte{1})
	ctl, ok = nextCtrl(200 * time.Millisecond)
	if !ok || ctl.Kind != CtrlLTRRefresh {
		t.Fatalf("preferLTR got %+v ok=%v, want CtrlLTRRefresh", ctl, ok)
	}
	// 35ms 内重复 preferLTR 被冷却拦住
	send(PacketKeyframe, []byte{1})
	if ctl, ok := nextCtrl(20 * time.Millisecond); ok {
		t.Fatalf("preferLTR within cooldown emitted %+v", ctl)
	}
	// 超过 35ms 冷却后再次 preferLTR 放行
	time.Sleep(25 * time.Millisecond)
	send(PacketKeyframe, []byte{1})
	ctl, ok = nextCtrl(200 * time.Millisecond)
	if !ok || ctl.Kind != CtrlLTRRefresh {
		t.Fatalf("second preferLTR got %+v ok=%v, want CtrlLTRRefresh", ctl, ok)
	}
	// 空载荷 PacketKeyframe 仍走强制 IDR（不受 askRefresh 冷却影响）
	send(PacketKeyframe, nil)
	ctl, ok = nextCtrl(200 * time.Millisecond)
	if !ok || ctl.Kind != CtrlKeyframe {
		t.Fatalf("empty keyframe got %+v ok=%v, want CtrlKeyframe", ctl, ok)
	}
}

func TestRestartResetsLTRFrameAndBlocksStaleAck(t *testing.T) {
	toMobile, toMac := TestKeys()
	sealMobile, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	sealMac, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctrlR, ctrlW := io.Pipe()
	controls := make(chan Control, 32)
	go func() {
		for {
			ctl, err := ReadControl(ctrlR)
			if err != nil {
				return
			}
			controls <- ctl
		}
	}()
	framesR, framesW := io.Pipe()
	c := &caster{
		conn: conn, sealAEAD: sealMobile, openAEAD: sealMac, control: ctrlW,
		stopped: make(chan struct{}), quietDeadline: time.Now().Add(time.Minute),
		bitrate: 8_000_000, fps: 60, scale: 1, codec: CodecHEVC,
	}
	c.rate.reset(time.Now(), c.bitrate, rateCeil)
	go c.recv()
	readDone := make(chan struct{})
	go func() {
		_ = c.readFrames(framesR)
		close(readDone)
	}()
	t.Cleanup(func() {
		c.stop(nil)
		framesW.Close()
		<-readDone
		ctrlW.Close()
	})

	phone := dialUDP(t, conn.LocalAddr().String())
	var seq uint64
	send := func(kind byte, body []byte) {
		t.Helper()
		seq++
		pkt, err := Seal(sealMac, DirToMac, kind, seq, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := phone.Write(pkt); err != nil {
			t.Fatal(err)
		}
	}
	sendReport := func(monoUs, ackFrame uint64) {
		t.Helper()
		rep := make([]byte, 52)
		binary.BigEndian.PutUint32(rep[12:16], 10)
		binary.BigEndian.PutUint64(rep[36:44], monoUs)
		binary.BigEndian.PutUint64(rep[44:52], ackFrame)
		send(PacketReport, rep)
	}
	nextAck := func(wait time.Duration) (uint64, bool) {
		t.Helper()
		deadline := time.After(wait)
		for {
			select {
			case ctl := <-controls:
				if ctl.Kind == CtrlAckFrame {
					return ctl.Frame, true
				}
			case <-deadline:
				return 0, false
			}
		}
	}
	waitLatest := func(want uint64) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			c.mu.Lock()
			got := c.latestFrame
			c.mu.Unlock()
			if got == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("latestFrame did not reach %d", want)
	}

	send(PacketHello, nil)
	if !waitPeer(c, phone.LocalAddr().String()) {
		t.Fatal("peer not learned")
	}

	// 旧子进程提交高帧号 7200，手机确认后正常下发 CtrlAckFrame(7200)
	sampleNAL := []byte{0, 0, 0, 1, 0x26, 0x01, 0xaa, 0xbb}
	if err := WriteFrame(framesW, Frame{Kind: KindVideo, Number: 7200, Keyframe: true, LTR: true, Payload: sampleNAL}); err != nil {
		t.Fatal(err)
	}
	waitLatest(7200)
	sendReport(1000, 7200)
	if got, ok := nextAck(200 * time.Millisecond); !ok || got != 7200 {
		t.Fatalf("initial ack ok=%v frame=%d, want 7200", ok, got)
	}

	// 子进程重启注入 StatusRestarted：resync 清零 ackedFrame/latestFrame/lastRefresh
	c.mu.Lock()
	c.lastRefresh = time.Now()
	c.mu.Unlock()
	if err := WriteFrame(framesW, Frame{Kind: KindStatus, Payload: []byte{StatusRestarted}}); err != nil {
		t.Fatal(err)
	}
	waitLatest(0)
	c.mu.Lock()
	ackedAfterRestart := c.ackedFrame
	refreshZero := c.lastRefresh.IsZero()
	c.mu.Unlock()
	if ackedAfterRestart != 0 || !refreshZero {
		t.Fatalf("after restart ackedFrame=%d refreshZero=%v, want 0 true", ackedAfterRestart, refreshZero)
	}

	// 重启后新帧到达前，旧高帧号残余报告被拦截
	sendReport(2000, 7200)
	if got, ok := nextAck(60 * time.Millisecond); ok {
		t.Fatalf("stale ack before new frame leaked: %d", got)
	}

	// 新子进程帧号从 1 重计：旧高帧号 7200 仍被拦截，新小帧号 1 正常下发 CtrlAckFrame(1)
	if err := WriteFrame(framesW, Frame{Kind: KindVideo, Number: 1, Keyframe: true, LTR: true, Payload: sampleNAL}); err != nil {
		t.Fatal(err)
	}
	waitLatest(1)
	sendReport(3000, 7200)
	if got, ok := nextAck(60 * time.Millisecond); ok {
		t.Fatalf("stale ack after new frame 1 leaked: %d", got)
	}
	sendReport(4000, 1)
	if got, ok := nextAck(200 * time.Millisecond); !ok || got != 1 {
		t.Fatalf("new frame 1 ack ok=%v frame=%d, want 1", ok, got)
	}

	// 后续新帧号递增 2 继续正常确认
	if err := WriteFrame(framesW, Frame{Kind: KindVideo, Number: 2, LTR: true, Payload: sampleNAL}); err != nil {
		t.Fatal(err)
	}
	waitLatest(2)
	sendReport(5000, 2)
	if got, ok := nextAck(200 * time.Millisecond); !ok || got != 2 {
		t.Fatalf("new frame 2 ack ok=%v frame=%d, want 2", ok, got)
	}
}

func TestPreferLTRRefreshRTTEstAndCompat(t *testing.T) {
	toMobile, toMac := TestKeys()
	sealMobile, err := NewAEAD(toMobile)
	if err != nil {
		t.Fatal(err)
	}
	sealMac, err := NewAEAD(toMac)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctrlR, ctrlW := io.Pipe()
	controls := make(chan Control, 16)
	go func() {
		for {
			ctl, err := ReadControl(ctrlR)
			if err != nil {
				return
			}
			controls <- ctl
		}
	}()
	c := &caster{
		conn: conn, sealAEAD: sealMobile, openAEAD: sealMac, control: ctrlW,
		stopped: make(chan struct{}), quietDeadline: time.Now().Add(time.Minute),
		bitrate: 8_000_000, codec: CodecHEVC,
	}
	c.rate.reset(time.Now(), c.bitrate, rateCeil)
	go c.recv()
	t.Cleanup(func() {
		c.stop(nil)
		ctrlW.Close()
	})

	phone := dialUDP(t, conn.LocalAddr().String())
	var seq uint64
	send := func(kind byte, body []byte) {
		t.Helper()
		seq++
		pkt, err := Seal(sealMac, DirToMac, kind, seq, body)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := phone.Write(pkt); err != nil {
			t.Fatal(err)
		}
	}
	nextCtrl := func(wait time.Duration) (Control, bool) {
		t.Helper()
		select {
		case ctl := <-controls:
			return ctl, true
		case <-time.After(wait):
			return Control{}, false
		}
	}

	// 向后兼容 1 字节 [1]：不改 rttEst，沿用默认 35ms refreshGap
	send(PacketKeyframe, []byte{1})
	ctl, ok := nextCtrl(200 * time.Millisecond)
	if !ok || ctl.Kind != CtrlLTRRefresh {
		t.Fatalf("legacy 1B preferLTR got %+v ok=%v, want CtrlLTRRefresh", ctl, ok)
	}
	c.mu.Lock()
	gotRTT := c.rttEst
	c.mu.Unlock()
	if gotRTT != 0 {
		t.Fatalf("legacy 1B changed rttEst=%s, want 0", gotRTT)
	}
	time.Sleep(45 * time.Millisecond)
	send(PacketKeyframe, []byte{1})
	ctl, ok = nextCtrl(200 * time.Millisecond)
	if !ok || ctl.Kind != CtrlLTRRefresh {
		t.Fatalf("second legacy 1B preferLTR got %+v ok=%v, want CtrlLTRRefresh", ctl, ok)
	}

	// 等满 160ms 后发 3 字节 [1, hi, lo] 携带 150ms RTT，更新 rttEst 并立即放行一次
	time.Sleep(160 * time.Millisecond)
	send(PacketKeyframe, []byte{1, 0x00, 0x96})
	ctl, ok = nextCtrl(200 * time.Millisecond)
	if !ok || ctl.Kind != CtrlLTRRefresh {
		t.Fatalf("3B 150ms preferLTR got %+v ok=%v, want CtrlLTRRefresh", ctl, ok)
	}
	c.mu.Lock()
	gotRTT = c.rttEst
	c.mu.Unlock()
	if gotRTT != 150*time.Millisecond {
		t.Fatalf("rttEst=%s, want 150ms", gotRTT)
	}

	// 60ms 后（超过 35ms 默认冷却，但仍在 150ms RTT 冷却内）应被拦下
	time.Sleep(60 * time.Millisecond)
	send(PacketKeyframe, []byte{1, 0x00, 0x96})
	if ctl, ok := nextCtrl(40 * time.Millisecond); ok {
		t.Fatalf("preferLTR within 150ms RTT cooldown emitted %+v", ctl)
	}

	// 超过 150ms 冷却后再次发 150ms RTT 请求，放行
	time.Sleep(70 * time.Millisecond)
	send(PacketKeyframe, []byte{1, 0x00, 0x96})
	ctl, ok = nextCtrl(200 * time.Millisecond)
	if !ok || ctl.Kind != CtrlLTRRefresh {
		t.Fatalf("preferLTR after 150ms RTT cooldown got %+v ok=%v, want CtrlLTRRefresh", ctl, ok)
	}

	// 发送 1000ms RTT（超上限），验证 rttEst 限幅至 500ms 且新冷却立即拦住紧邻请求
	send(PacketKeyframe, []byte{1, 0x03, 0xe8})
	if ctl, ok := nextCtrl(50 * time.Millisecond); ok {
		t.Fatalf("clamped 500ms RTT cooldown leaked %+v", ctl)
	}
	c.mu.Lock()
	gotRTT = c.rttEst
	c.mu.Unlock()
	if gotRTT != 500*time.Millisecond {
		t.Fatalf("clamped rttEst=%s, want 500ms", gotRTT)
	}

	// 发送队列积压（>= 2 帧）时跳过 CtrlLTRRefresh，避免叠加大恢复帧加剧排队
	c.mu.Lock()
	c.lastRefresh = time.Time{}
	c.rttEst = 0
	c.queue = []Frame{{Number: 1}, {Number: 2}}
	c.mu.Unlock()
	send(PacketKeyframe, []byte{1})
	if ctl, ok := nextCtrl(50 * time.Millisecond); ok {
		t.Fatalf("queued>=2 leaked %+v", ctl)
	}
	c.mu.Lock()
	c.queue = nil
	c.mu.Unlock()
	send(PacketKeyframe, []byte{1})
	ctl, ok = nextCtrl(200 * time.Millisecond)
	if !ok || ctl.Kind != CtrlLTRRefresh {
		t.Fatalf("after queue drain got %+v ok=%v, want CtrlLTRRefresh", ctl, ok)
	}
}
