package androidmirror

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func clipSession(t *testing.T) (*Session, net.Conn) {
	t.Helper()
	pc, phone := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); pc.Close(); phone.Close() })
	phone.SetDeadline(time.Now().Add(3 * time.Second))
	return &Session{control: pc, ctx: ctx, cancel: cancel}, phone
}
func clipText(value string) []byte {
	b := make([]byte, 5+len(value))
	binary.BigEndian.PutUint32(b[1:], uint32(len(value)))
	copy(b[5:], value)
	return b
}
func fakeClipGet(phone net.Conn, reply string) error {
	var b [2]byte
	if _, err := io.ReadFull(phone, b[:]); err != nil {
		return err
	}
	if b != [2]byte{8, 0} {
		return errors.New("unexpected clipboard read message")
	}
	_, err := phone.Write(clipText(reply))
	return err
}
func fakeClipSet(phone net.Conn, want, old, readback string) error {
	var b [14]byte
	if _, err := io.ReadFull(phone, b[:]); err != nil {
		return err
	}
	seq := binary.BigEndian.Uint64(b[1:])
	if b[0] != 9 || seq == 0 || b[9] != 0 || int(binary.BigEndian.Uint32(b[10:])) != len(want) {
		return errors.New("unexpected clipboard write or paste")
	}
	value := make([]byte, len(want))
	if _, err := io.ReadFull(phone, value); err != nil {
		return err
	}
	if !bytes.Equal(value, []byte(want)) {
		return errors.New("incorrect clipboard write")
	}
	if old != "" {
		if _, err := phone.Write(clipText(old)); err != nil {
			return err
		}
	}
	ack := append([]byte{1}, b[1:9]...)
	if _, err := phone.Write(ack); err != nil {
		return err
	}
	return fakeClipGet(phone, readback)
}
func TestAndroidClipboardReadAndWrite(t *testing.T) {
	s, phone := clipSession(t)
	done := make(chan error, 1)
	go func() {
		if err := fakeClipGet(phone, "from-device"); err != nil {
			done <- err
			return
		}
		done <- fakeClipSet(phone, "new 🐈", "", "new 🐈")
	}()
	got, err := s.ReadClipboard(t.Context())
	if err != nil || got != "from-device" {
		t.Fatal("clipboard read failed", err)
	}
	if err := s.SetClipboard(t.Context(), "new 🐈"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAndroidClipboardLateReadAndReadback(t *testing.T) {
	s, phone := clipSession(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		var get [2]byte
		if _, err := io.ReadFull(phone, get[:]); err != nil || get != [2]byte{8, 0} {
			done <- fmt.Errorf("bad GET: %v", err)
			return
		}
		if _, err := phone.Write(clipText("late")[:3]); err != nil {
			done <- err
			return
		}
		cancel()
		var header [14]byte
		if _, err := io.ReadFull(phone, header[:]); err != nil {
			done <- err
			return
		}
		body := make([]byte, binary.BigEndian.Uint32(header[10:]))
		if _, err := io.ReadFull(phone, body); err != nil {
			done <- err
			return
		}
		if header[0] != 9 {
			done <- errors.New("wrong SET")
			return
		}
		reply := append(clipText("late")[3:], append([]byte{1}, header[1:9]...)...)
		if _, err := phone.Write(reply); err != nil {
			done <- err
			return
		}
		done <- fakeClipGet(phone, "unchanged")
	}()
	if _, err := s.ReadClipboard(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read = %v", err)
	}
	if _, err := s.ReadClipboard(t.Context()); err == nil {
		t.Fatal("unsequenced late reply consumed")
	}
	if err := s.SetClipboard(t.Context(), "different"); err == nil {
		t.Fatal("ack without content readback treated as success")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestAndroidSetClipboardCancelDuringAckMapsToContextErr(t *testing.T) {
	s, phone := clipSession(t)
	go func() {
		// 读取 SET 请求但不回 ACK，模拟对端卡住。
		_, _ = io.Copy(io.Discard, phone)
	}()
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()
	if err := s.SetClipboard(ctx, "pending"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled set during ack = %v, want context.Canceled", err)
	}
}

func TestAndroidClipboardMonitorUsesSingleControlSocket(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, logPath := fakeADB(t, ln.Addr().(*net.TCPAddr).Port)
	c.ServerPath = filepath.Join("..", "..", "resources", "darwin", "android", "scrcpy-server")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	peers := make(chan net.Conn, 1)
	go func() {
		p, e := ln.Accept()
		if e != nil {
			return
		}
		_, _ = p.Write(append([]byte{0}, clipText("changed")...))
		peers <- p
	}()
	s, err := c.OpenClipboardMonitor(ctx, "usb1")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := <-peers
	defer p.Close()
	value, err := s.NextClipboardText()
	if err != nil || value != "changed" {
		t.Fatal("unexpected clipboard notification", err)
	}
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(log, []byte("clipboard_autosync=true")) || !bytes.Contains(log, []byte("video=false audio=false")) {
		t.Fatal("monitor enabled unrelated services")
	}
	stopped := make(chan struct{})
	go func() { s.NextClipboardText(); close(stopped) }()
	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("monitor did not stop on revocation")
	}
}
