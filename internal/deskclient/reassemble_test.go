package deskclient

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"posse/internal/desk"
)

func TestReassemblerHEVCFragmentAndParityRecovery(t *testing.T) {
	// 构造一个包含 VPS/SPS/PPS 和大 IDR NAL（跨多个 RTP 包）的 Annex B 帧
	nalVPS := []byte{0x40, 0x01, 0x0c, 0x01}
	nalSPS := []byte{0x42, 0x01, 0x01, 0x01}
	nalPPS := []byte{0x44, 0x01, 0xc1, 0x72}
	nalIDR := make([]byte, 4200)
	nalIDR[0], nalIDR[1] = 0x26, 0x01 // HEVC IDR_W_RADL (type 19)
	for i := 2; i < len(nalIDR); i++ {
		nalIDR[i] = byte(i * 31)
	}
	var annex []byte
	for _, nal := range [][]byte{nalVPS, nalSPS, nalPPS, nalIDR} {
		annex = append(annex, 0, 0, 0, 1)
		annex = append(annex, nal...)
	}

	frame := desk.Frame{Kind: desk.KindVideo, Keyframe: true, LTR: true, Number: 7, CaptureUnixNano: 123456, Payload: annex}
	pkts := desk.Packetize(frame, 100, desk.CodecHEVC)
	if len(pkts) < 5 {
		t.Fatalf("expected fragmented packets, got %d", len(pkts))
	}
	parity := desk.BuildParity(100, pkts)

	r := NewReassembler()
	now := time.Now()
	var out []AssembledFrame
	// 故意丢掉中间第 2 个包，然后喂 Parity 做 0-RTT 单包还原！
	for i, p := range pkts {
		if i == 2 {
			continue
		}
		fs, _ := r.PushVideo(p, now)
		out = append(out, fs...)
	}
	if len(out) != 0 {
		t.Fatalf("frame assembled despite missing packet: %+v", out)
	}
	fs, _ := r.PushParity(parity, now)
	out = append(out, fs...)
	if len(out) != 1 {
		t.Fatalf("expected 1 recovered frame after parity, got %d", len(out))
	}
	got := out[0]
	if got.Number != 7 || !got.Keyframe || !got.LTR || len(got.NALs) != 4 {
		t.Fatalf("unexpected frame metadata: %+v (nals=%d)", got, len(got.NALs))
	}
	if !bytes.Equal(got.NALs[3], nalIDR) {
		t.Fatal("recovered IDR NAL bytes mismatch")
	}
}

func TestSessionLoopbackWithDeskServe(t *testing.T) {
	srvConn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srvConn.Close()
	port := srvConn.LocalAddr().(*net.UDPAddr).Port

	secret := []byte("0123456789abcdef0123456789abcdef")
	nonce := []byte("fedcba9876543210")
	toMobile, toMac, err := desk.DeriveKeys(secret, nonce)
	if err != nil {
		t.Fatal(err)
	}

	pr, pw := net.Pipe()
	defer pr.Close()
	defer pw.Close()

	// 写入一帧配置 + 一帧 H.264 关键帧
	go func() {
		_ = desk.WriteFrame(pw, desk.Frame{
			Kind:    desk.KindConfig,
			Payload: desk.MarshalConfig(desk.Config{Codec: desk.CodecH264, Width: 1920, Height: 1080, FullWidth: 1920, FullHeight: 1080}),
		})
		h264 := []byte{0, 0, 0, 1, 0x67, 0x64, 0x00, 0x28, 0, 0, 0, 1, 0x68, 0xee, 0x3c, 0x80, 0, 0, 0, 1, 0x65, 0x88, 0x84, 0x21}
		for i := uint64(1); i <= 3; i++ {
			_ = desk.WriteFrame(pw, desk.Frame{Kind: desk.KindVideo, Keyframe: i == 1, Number: i, CaptureUnixNano: time.Now().UnixNano(), Payload: h264})
			time.Sleep(15 * time.Millisecond)
		}
		time.Sleep(500 * time.Millisecond)
		pw.Close()
	}()

	gotInput := make(chan []desk.Event, 4)
	go func() {
		_ = desk.Serve(pr, io.Discard, desk.CastConfig{
			Conn:     srvConn,
			ToMobile: toMobile,
			ToMac:    toMac,
			OnInput: func(plain []byte) uint64 {
				evs, err := desk.DecodeInput(plain)
				if err == nil && len(evs) > 0 {
					gotInput <- evs
					return uint64(evs[len(evs)-1].Seq)
				}
				return 0
			},
		})
	}()

	gotFrame := make(chan AssembledFrame, 8)
	sess, err := Start(context.Background(), Config{
		Host:   "127.0.0.1",
		Port:   port,
		Secret: secret,
		Nonce:  nonce,
		OnFrame: func(f AssembledFrame) {
			gotFrame <- f
		},
	})
	if err != nil {
		t.Fatalf("deskclient.Start: %v", err)
	}
	defer sess.Close()

	select {
	case f := <-gotFrame:
		if f.Codec != desk.CodecH264 || !f.Keyframe || len(f.NALs) != 3 {
			t.Fatalf("unexpected received frame: %+v", f)
		}
		sess.ConfirmDecodedLTR(f.Number)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for loopback video frame")
	}

	sess.SendButton(true, desk.ButtonMiddle, 1, 1000, 2000)
	select {
	case evs := <-gotInput:
		if evs[0].Kind != desk.EventDown || evs[0].Button != desk.ButtonMiddle {
			t.Fatalf("unexpected input received by server: %+v", evs)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for input event on server")
	}
}

func TestReassemblerRequestsKeyframeOnWindowJumpAndDroppedPFrame(t *testing.T) {
	r := NewReassembler()
	now := time.Now()
	makePkt := func(seq uint16, frameNo uint64, flags byte, nal []byte) []byte {
		var b []byte
		b = append(b, flags)
		b = binary.BigEndian.AppendUint64(b, frameNo)
		b = binary.BigEndian.AppendUint64(b, uint64(now.UnixNano()))
		// RTP 12B: v=2, marker=1|pt=96 (H264), seq, ts, ssrc
		b = append(b, 0x80, 0x80|rtpPayloadH264)
		b = binary.BigEndian.AppendUint16(b, seq)
		b = binary.BigEndian.AppendUint32(b, uint32(frameNo))
		b = binary.BigEndian.AppendUint32(b, 1)
		b = append(b, nal...)
		return b
	}
	// 首包即普通 P 帧（非关键帧/非恢复帧）：r.needKey=true 应触发 needKey 返回 true
	frames, needKey := r.PushVideo(makePkt(1, 1, 0x08, []byte{0x41, 0x01, 0x02}), now)
	if len(frames) != 0 || !needKey {
		t.Fatalf("initial P frame: frames=%d needKey=%v, want 0, true", len(frames), needKey)
	}
	// 收到关键帧后清零 needKey
	frames, needKey = r.PushVideo(makePkt(2, 2, 0x01|0x08, []byte{0x65, 0x01, 0x02}), now)
	if len(frames) != 1 || needKey {
		t.Fatalf("keyframe: frames=%d needKey=%v, want 1, false", len(frames), needKey)
	}
	// 跨窗口大跳跃（seqDiff >= recvWindowSlots）应置 needKey 并返回 needKey=true
	_, needKey = r.PushVideo(makePkt(2+recvWindowSlots+5, 99, 0x08, []byte{0x41, 0x03, 0x04}), now)
	if !needKey {
		t.Fatal("expected needKey=true after large sequence jump")
	}
}
