package deskclient

import (
	"bytes"
	"context"
	"io"
	"net"
	"testing"
	"time"

	"posse/internal/desk"
)

// TestWave2BAudioAndCursorOverEncryptedUDP 验证 KindAudio/KindCursor 经 desk.Serve 加密 UDP 下发并被 deskclient.Session 正确解包回调。
func TestWave2BAudioAndCursorOverEncryptedUDP(t *testing.T) {
	srvConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := srvConn.LocalAddr().(*net.UDPAddr).Port

	secret := []byte("0123456789abcdef0123456789abcdef")
	nonce := []byte("fedcba9876543210")
	toMobile, toMac, err := desk.DeriveKeys(secret, nonce)
	if err != nil {
		t.Fatal(err)
	}

	framesR, framesW := io.Pipe()
	ctrlR, ctrlW := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, ctrlR) }()

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- desk.Serve(framesR, ctrlW, desk.CastConfig{
			Conn:     srvConn,
			ToMobile: toMobile,
			ToMac:    toMac,
		})
	}()
	t.Cleanup(func() {
		_ = framesW.Close()
		_ = ctrlW.Close()
		_ = srvConn.Close()
		select {
		case <-serveDone:
		case <-time.After(3 * time.Second):
			t.Error("desk.Serve did not exit on cleanup")
		}
	})

	gotAudio := make(chan desk.AudioPacket, 4)
	gotCursor := make(chan desk.CursorShape, 4)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	sess, err := Start(ctx, Config{
		Host:   "127.0.0.1",
		Port:   port,
		Secret: secret,
		Nonce:  nonce,
		OnAudio: func(p desk.AudioPacket) {
			gotAudio <- p
		},
		OnCursor: func(s desk.CursorShape) {
			gotCursor <- s
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(sess.Close)

	// 先发配置帧建立会话，再下发标准 I-Beam 光标与 Opus 音频包
	if err := desk.WriteFrame(framesW, desk.Frame{
		Kind:    desk.KindConfig,
		Payload: desk.MarshalConfig(desk.Config{Codec: desk.CodecH264, Width: 1920, Height: 1080}),
	}); err != nil {
		t.Fatal(err)
	}
	wantCursor := desk.CursorShape{Kind: desk.CursorKindStandard, StdID: desk.CursorStdIBeam, Scale: 1, Hash: 0xabcdef01}
	curWire, err := desk.EncodeCursorShape(wantCursor)
	if err != nil {
		t.Fatal(err)
	}
	if err := desk.WriteFrame(framesW, desk.Frame{Kind: desk.KindCursor, Payload: curWire}); err != nil {
		t.Fatal(err)
	}

	// 等 hello 完成握手后再发一帧音频确保不丢首包
	select {
	case c := <-gotCursor:
		if c.Kind != wantCursor.Kind || c.StdID != wantCursor.StdID || c.Hash != wantCursor.Hash {
			t.Fatalf("cursor = %+v, want %+v", c, wantCursor)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for cursor packet over UDP")
	}

	wantOpus := []byte{0xf8, 0xff, 0xfe, 1, 2, 3, 4, 5}
	audWire, err := desk.EncodeAudioPacket(desk.AudioPacket{
		Codec:       desk.AudioCodecOpus,
		Channels:    desk.AudioChannels,
		SampleRate:  desk.AudioSampleRate,
		Seq:         7,
		TimestampMs: 140,
		Payload:     wantOpus,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := desk.WriteFrame(framesW, desk.Frame{Kind: desk.KindAudio, Payload: audWire}); err != nil {
		t.Fatal(err)
	}

	select {
	case a := <-gotAudio:
		if a.Codec != desk.AudioCodecOpus || a.Seq != 7 || a.TimestampMs != 140 || !bytes.Equal(a.Payload, wantOpus) {
			t.Fatalf("audio = %+v, want seq=7 payload=%x", a, wantOpus)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for audio packet over UDP")
	}
}
