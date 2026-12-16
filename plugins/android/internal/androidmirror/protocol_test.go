package androidmirror

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net"
	"testing"
)

func wire(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStreamRotationAndPackets(t *testing.T) {
	// 4.1 的尺寸帧没有 payload；紧随其后的 SPS/PPS 仍有独立的帧头。
	stream := wire(t, "80000000000002d0000005004000000000000000000000050000000167200000000000001e0000000500000001658000000100000500000002d0")
	v := videoReader{reader: bytes.NewReader(stream)}
	for i, want := range []Packet{{Width: 720, Height: 1280}, {Width: 720, Height: 1280, Config: true, Data: wire(t, "0000000167")}, {Width: 720, Height: 1280, PTS: 30, KeyFrame: true, Data: wire(t, "0000000165")}, {Width: 1280, Height: 720}} {
		p, err := v.next()
		if err != nil || p.Width != want.Width || p.Height != want.Height || p.KeyFrame != want.KeyFrame || p.Config != want.Config || p.PTS != want.PTS || !bytes.Equal(p.Data, want.Data) {
			t.Fatalf("packet %d = %+v, %v", i, p, err)
		}
	}
	for _, s := range []string{"800000000000000000000500", "000000000000000000000000", "0000000000000000ffffffff", "000000000000000000000005aa"} {
		v := videoReader{reader: bytes.NewReader(wire(t, s)), width: 720, height: 1280}
		if _, err := v.next(); err == nil {
			t.Fatalf("accepted %s", s)
		}
	}
}

func TestControlMessages(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := Session{control: client, ctx: ctx, cancel: cancel}
	for _, tc := range []struct {
		send func() error
		hex  string
	}{
		{func() error { return s.Touch(Down, 100, 200, 720, 1280) }, "0200fffffffffffffffe00000064000000c802d00500ffff0000000000000000"},
		{func() error { return s.Touch(Move, 100, 200, 720, 1280) }, "0202fffffffffffffffe00000064000000c802d00500ffff0000000000000000"},
		{func() error { return s.Touch(Up, 100, 200, 720, 1280) }, "0201fffffffffffffffe00000064000000c802d0050000000000000000000000"},
		{func() error { return s.Touch(Cancel, 100, 200, 720, 1280) }, "0203fffffffffffffffe00000064000000c802d0050000000000000000000000"},
		{func() error { return s.Scroll(100, 200, 720, 1280, 2, -1) }, "0300000064000000c802d005001000f80000000000"},
		{func() error { return s.Notifications(true) }, "05"},
		{func() error { return s.Notifications(false) }, "07"},
		{func() error { return s.DisplayPower(false) }, "0a00"},
		{func() error { return s.DisplayPower(true) }, "0a01"},
		{func() error { return s.Rotate() }, "0b"},
		{func() error { return s.Wake() }, "0000000000e000000000000000000001000000e00000000000000000"},
		{func() error { return s.WakeDisplay() }, "0a010000000000e000000000000000000001000000e00000000000000000"},
		{func() error { return s.Text("hi") }, "01000000026869"},
		{func() error { return s.TouchPointer(2, Down, 100, 200, 720, 1280) }, "0200000000000000000200000064000000c802d00500ffff0000000000000000"},
		{func() error { return s.TouchPointer(2, Up, 100, 200, 720, 1280) }, "0201000000000000000200000064000000c802d0050000000000000000000000"},
		{func() error { return s.Paste("\u4f60\u597d") }, "0900000000000000000100000006e4bda0e5a5bd"},
	} {
		want := wire(t, tc.hex)
		msg := make([]byte, len(want))
		done := make(chan error, 1)
		go func() { done <- tc.send() }()
		if _, err := io.ReadFull(server, msg); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil || !bytes.Equal(msg, want) {
			t.Fatalf("message = %x, %v; want %x", msg, err, want)
		}
	}
	if err := s.Touch(Down, 720, 0, 720, 1280); err == nil {
		t.Fatal("accepted out-of-bounds touch")
	}
	cancel()
	if err := s.Wake(); err != context.Canceled {
		t.Fatalf("queued key after cancellation: %v", err)
	}
}

func TestReadDeviceMessagesClipboardAndAck(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := Session{control: client, ctx: ctx, cancel: cancel}

	go func() {
		// type 0 clipboard "hello" + type 1 ack seq=42 + type 2 uhid(len=2)
		_, _ = server.Write([]byte{0, 0, 0, 0, 5, 'h', 'e', 'l', 'l', 'o'})
		_, _ = server.Write([]byte{1, 0, 0, 0, 0, 0, 0, 0, 42})
		_, _ = server.Write([]byte{2, 0, 1, 0, 2, 0xaa, 0xbb})
		_ = server.Close()
	}()

	var gotClip string
	var gotAck uint64
	_ = s.ReadDeviceMessages(func(text string) { gotClip = text }, func(seq uint64) { gotAck = seq })
	if gotClip != "hello" || gotAck != 42 {
		t.Fatalf("got clip=%q ack=%d; want hello, 42", gotClip, gotAck)
	}
}
