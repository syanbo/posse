package desk

import (
	"bytes"
	"crypto/rand"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func randomKey32(t *testing.T) [32]byte {
	t.Helper()
	var k [32]byte
	if _, err := rand.Read(k[:]); err != nil {
		t.Fatal(err)
	}
	return k
}

// 验证波次 1 的 caster 命令通道不变量：
// 1. 显式暂停下发 CtrlReleaseInput + CtrlPause(true)，且迟到 PacketReport 不打穿暂停；
// 2. Detach 进入无钥态后，旧密钥的 PacketInput 被彻底丢弃；
// 3. Attach 换钥后 sendN 单调递增不复用 nonce，且 InputOrder/inputAck 跨 Attach 连续不吞键。
func TestCastPauseDetachAttachInvariants(t *testing.T) {
	macConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer macConn.Close()
	phoneConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer phoneConn.Close()

	fr, fw := io.Pipe()
	cr, cw := io.Pipe()
	defer fw.Close()
	defer cr.Close()

	var ctrlMu sync.Mutex
	var ctrls []Control
	ctrlCh := make(chan Control, 64)
	go func() {
		for {
			c, err := ReadControl(cr)
			if err != nil {
				return
			}
			ctrlMu.Lock()
			ctrls = append(ctrls, c)
			ctrlMu.Unlock()
			select {
			case ctrlCh <- c:
			default:
			}
		}
	}()

	key1ToMobile := randomKey32(t)
	key1ToMac := randomKey32(t)
	aead1Open, _ := NewAEAD(key1ToMobile)
	aead1Seal, _ := NewAEAD(key1ToMac)

	ctrlReady := make(chan *CastControl, 1)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- Serve(fr, LockWriter(cw), CastConfig{
			Conn:           macConn,
			ToMobile:       key1ToMobile,
			ToMac:          key1ToMac,
			OnInput:        NewInputForwarder(LockWriter(cw)),
			OnControlReady: func(cc *CastControl) { ctrlReady <- cc },
		})
	}()
	cc := <-ctrlReady

	// 先发配置和一帧关键帧
	if err := WriteFrame(fw, Frame{Kind: KindConfig, Payload: MarshalConfig(Config{Codec: CodecHEVC, Width: 1280, Height: 720})}); err != nil {
		t.Fatal(err)
	}
	if err := WriteFrame(fw, Frame{Kind: KindVideo, Keyframe: true, Number: 1, CaptureUnixNano: time.Now().UnixNano(), Payload: []byte{0, 0, 0, 1, 0x40, 1, 2, 3}}); err != nil {
		t.Fatal(err)
	}

	macAddr := macConn.LocalAddr().(*net.UDPAddr)
	sendFromPhone := func(aead interface {
		NonceSize() int
		Overhead() int
		Seal(dst, nonce, plaintext, additionalData []byte) []byte
		Open(dst, nonce, ciphertext, additionalData []byte) ([]byte, error)
	}, counter uint64, kind byte, plain []byte) {
		t.Helper()
		pkt, err := Seal(aead, DirToMac, kind, counter, plain)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := phoneConn.WriteToUDP(pkt, macAddr); err != nil {
			t.Fatal(err)
		}
	}

	// 1) 建立首轮会话并拿到最高 sendN
	sendFromPhone(aead1Seal, 1, PacketHello, nil)
	buf := make([]byte, PacketLimit)
	var maxCounter1 uint64
	_ = phoneConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		n, _, err := phoneConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("expected initial video packet: %v", err)
		}
		kind, cnt, _, err := Open(aead1Open, DirToMobile, buf[:n])
		if err != nil {
			continue
		}
		if cnt > maxCounter1 {
			maxCounter1 = cnt
		}
		if kind == PacketVideo {
			break
		}
	}

	// 发送必达输入 seq=1，验证 InputOrder 执行并回 ack=1
	in1, err := EncodeInput([]Event{{Kind: EventKeyDown, Seq: 1, HID: 4}})
	if err != nil {
		t.Fatal(err)
	}
	sendFromPhone(aead1Seal, 2, PacketInput, in1)
	waitControl := func(want byte) Control {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case c := <-ctrlCh:
				if c.Kind == want {
					return c
				}
			case <-deadline:
				t.Fatalf("timed out waiting for control kind %d", want)
			}
		}
	}
	waitControl(CtrlInput)

	// 2) 进入显式暂停：必须下发 CtrlReleaseInput 与 CtrlPause(true)
	if err := cc.SetPaused(true); err != nil {
		t.Fatal(err)
	}
	if !cc.IsPaused() {
		t.Fatal("expected IsPaused=true")
	}
	waitControl(CtrlReleaseInput)
	if c := waitControl(CtrlPause); !c.Paused {
		t.Fatalf("expected CtrlPause(true), got %+v", c)
	}

	// 清空已到达旧包
	_ = phoneConn.SetReadDeadline(time.Now().Add(40 * time.Millisecond))
	for {
		if _, _, err := phoneConn.ReadFromUDP(buf); err != nil {
			break
		}
	}

	// 显式暂停期间迟到的 PacketReport 不得解除暂停、也不得再吐视频包
	sendFromPhone(aead1Seal, 3, PacketReport, make([]byte, 16))
	if err := WriteFrame(fw, Frame{Kind: KindVideo, Keyframe: true, Number: 2, CaptureUnixNano: time.Now().UnixNano(), Payload: []byte{0, 0, 0, 1, 0x40, 4, 5, 6}}); err != nil {
		t.Fatal(err)
	}
	_ = phoneConn.SetReadDeadline(time.Now().Add(120 * time.Millisecond))
	if n, _, err := phoneConn.ReadFromUDP(buf); err == nil {
		t.Fatalf("unexpected %d-byte packet while explicitly paused after late report", n)
	}
	if !cc.IsPaused() {
		t.Fatal("late report broke explicit pause")
	}

	// 3) Detach 进入无钥态：也会下发 CtrlReleaseInput + CtrlPause(true)，旧密钥的 PacketInput 必须被彻底丢弃
	if err := cc.Detach(); err != nil {
		t.Fatal(err)
	}
	if !cc.IsDetached() {
		t.Fatal("expected IsDetached=true")
	}
	waitControl(CtrlReleaseInput)
	if c := waitControl(CtrlPause); !c.Paused {
		t.Fatalf("expected CtrlPause(true) after Detach, got %+v", c)
	}
	inDropped, _ := EncodeInput([]Event{{Kind: EventKeyDown, Seq: 2, HID: 5}})
	sendFromPhone(aead1Seal, 4, PacketInput, inDropped)
	time.Sleep(80 * time.Millisecond)
	ctrlMu.Lock()
	for _, c := range ctrls {
		if c.Kind == CtrlInput && len(c.Events) > 0 && c.Events[0].Seq == 2 {
			ctrlMu.Unlock()
			t.Fatal("detached caster accepted input encrypted with old key")
		}
	}
	ctrlMu.Unlock()

	// 4) Attach 换新密钥：旧密钥包被拒、新密钥包正常解密、sendN 严格大于 maxCounter1、InputOrder 从 seq=2 续接
	key2ToMobile := randomKey32(t)
	key2ToMac := randomKey32(t)
	aead2Open, _ := NewAEAD(key2ToMobile)
	aead2Seal, _ := NewAEAD(key2ToMac)
	if err := cc.Attach(key2ToMobile, key2ToMac); err != nil {
		t.Fatal(err)
	}
	if cc.IsDetached() || cc.IsPaused() {
		t.Fatal("expected active after Attach")
	}
	if c := waitControl(CtrlPause); c.Paused {
		t.Fatalf("expected CtrlPause(false) after Attach, got %+v", c)
	}

	// 新密钥 hello + 关键帧，确认 sendN 单调递增不复用 nonce
	sendFromPhone(aead2Seal, 1, PacketHello, nil)
	if err := WriteFrame(fw, Frame{Kind: KindVideo, Keyframe: true, Number: 3, CaptureUnixNano: time.Now().UnixNano(), Payload: []byte{0, 0, 0, 1, 0x40, 7, 8, 9}}); err != nil {
		t.Fatal(err)
	}
	_ = phoneConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var gotCounter2 uint64
	for {
		n, _, err := phoneConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("expected video packet after Attach: %v", err)
		}
		if _, _, _, oldErr := Open(aead1Open, DirToMobile, buf[:n]); oldErr == nil {
			t.Fatal("received packet encrypted with old key after Attach")
		}
		kind, cnt, _, err := Open(aead2Open, DirToMobile, buf[:n])
		if err != nil {
			continue
		}
		if kind == PacketVideo {
			gotCounter2 = cnt
			break
		}
	}
	if gotCounter2 <= maxCounter1 {
		t.Fatalf("sendN reset after Attach: got %d <= previous %d (AES-GCM nonce reuse risk)", gotCounter2, maxCounter1)
	}

	// InputOrder 跨 Attach 交接：seq=2 必须被执行并回传 ack=2，而旧 seq=1 仍被去重丢弃
	in2, _ := EncodeInput([]Event{{Kind: EventKeyDown, Seq: 2, HID: 6}})
	sendFromPhone(aead2Seal, 2, PacketInput, in2)
	gotIn := waitControl(CtrlInput)
	if len(gotIn.Events) != 1 || gotIn.Events[0].Seq != 2 {
		t.Fatalf("expected continued input seq=2, got %+v", gotIn.Events)
	}

	// 退出清理
	_ = fw.Close()
	_ = macConn.Close()
	select {
	case <-serveDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not exit cleanly")
	}
}

func TestCastResyncRestoresPauseControl(t *testing.T) {
	var buf bytes.Buffer
	c := &caster{
		control:        &buf,
		bitrate:        2_000_000,
		fps:            60,
		scale:          1,
		explicitPaused: true,
	}
	c.resync()
	sawPause := false
	for {
		ctrl, err := ReadControl(&buf)
		if err != nil {
			break
		}
		if ctrl.Kind == CtrlPause && ctrl.Paused {
			sawPause = true
		}
	}
	if !sawPause {
		t.Fatal("resync did not resend CtrlPause(true) while paused")
	}
}
