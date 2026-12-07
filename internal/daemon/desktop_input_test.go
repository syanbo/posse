package daemon

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/rpc"
)

func TestDesktopBlockedInputAllowsTakeoverAndStop(t *testing.T) {
	d, w := newTestDaemon(t)
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec sleep 30"}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "non-reading terminal ready", func() bool { return s.ContainsText("READY") })
	socket := desktopServer(t, d)
	a := desktopTakeTest(t, d, "A")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, reader, err := rpc.Open(ctx, socket, "terminal.attach", terminalAttachParams{Terminal: s.ID, Desktop: &a}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, _, err := rpc.ReadFrame(reader); err != nil {
		t.Fatal(err)
	}
	if err := rpc.WriteFrame(conn, rpc.FrameInput, bytes.Repeat([]byte("x"), 1<<20)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "desktop input accepted", func() bool { return !s.LastInput().IsZero() })
	done := make(chan error, 1)
	go func() {
		var state rpc.DesktopState
		if err := rpc.Call(ctx, socket, "desktop.status", nil, &state); err != nil {
			done <- err
			return
		}
		done <- rpc.Call(ctx, socket, "desktop.take", rpc.DesktopRequest{ClientID: "B", InstanceID: state.InstanceID, Epoch: state.Epoch}, nil)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		s.Close(0)
		t.Fatal("blocked PTY prevented takeover")
	}
	stopped := make(chan struct{})
	go func() { d.closeAll(); close(stopped) }()
	select {
	case <-stopped:
	case <-ctx.Done():
		s.Close(0)
		t.Fatal("blocked PTY prevented normal stop")
	}
	if s.Running() {
		t.Fatal("normal stop left the terminal running")
	}
}

func TestDesktopLargeSlowPasteCompletesWithoutTruncation(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	d, w := newTestDaemon(t)
	outPath := filepath.Join(t.TempDir(), "pasted.bin")
	// 故意延迟 450ms（超过旧的 250ms 超时）再开始读 stdin，模拟 agy CLI 处理大粘贴时的短暂停顿。
	script := `stty raw -echo; printf READY; sleep 0.45; python3 -c '
import sys
buf = bytearray()
while not buf.endswith(b"\x1b[201~AFTER"):
    chunk = sys.stdin.buffer.read1(8192)
    if not chunk:
        break
    buf.extend(chunk)
open(sys.argv[1], "wb").write(buf)
sys.stdout.write("PASTE_OK\n")
sys.stdout.flush()
' ` + "'" + outPath + "'"
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", script}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "slow terminal ready", func() bool { return s.ContainsText("READY") })
	socket := desktopServer(t, d)
	a := desktopTakeTest(t, d, "A")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, reader, err := rpc.Open(ctx, socket, "terminal.attach", terminalAttachParams{Terminal: s.ID, Desktop: &a}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, _, err := rpc.ReadFrame(reader); err != nil {
		t.Fatal(err)
	}
	paste := append([]byte("\x1b[200~"), bytes.Repeat([]byte("z"), 100<<10)...)
	paste = append(paste, "\x1b[201~"...)
	if err := rpc.WriteFrame(conn, rpc.FrameInput, paste); err != nil {
		t.Fatal(err)
	}
	if err := rpc.WriteFrame(conn, rpc.FrameInput, []byte("AFTER")); err != nil {
		t.Fatal(err)
	}
	// 大粘贴在写 PTY 期间不能锁住 desktop.status。
	statusCtx, cancelStatus := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancelStatus()
	var st rpc.DesktopState
	if err := rpc.Call(statusCtx, socket, "desktop.status", nil, &st); err != nil {
		t.Fatalf("desktop.status blocked during slow paste: %v", err)
	}
	waitFor(t, "slow paste completed", func() bool { return s.ContainsText("PASTE_OK") })
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	want := append(append([]byte(nil), paste...), "AFTER"...)
	if !bytes.Equal(got, want) {
		t.Fatalf("pasted bytes=%d, want %d", len(got), len(want))
	}
}

func TestDesktopDisconnectedBlockedInputReleasesGate(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	d, w := newTestDaemon(t)
	dir := t.TempDir()
	goPath := filepath.Join(dir, "go")
	script := `stty raw -echo; printf READY; while [ ! -f "` + goPath + `" ]; do sleep 0.02; done; python3 -c '
import sys
buf = bytearray()
while not buf.endswith(b"RECOVERED\n"):
    chunk = sys.stdin.buffer.read1(8192)
    if not chunk:
        break
    buf.extend(chunk)
sys.stdout.write("RECOVERED_OK\n")
sys.stdout.flush()
'`
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", script}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "gated terminal ready", func() bool { return s.ContainsText("READY") })
	socket := desktopServer(t, d)
	a := desktopTakeTest(t, d, "A")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, reader, err := rpc.Open(ctx, socket, "terminal.attach", terminalAttachParams{Terminal: s.ID, Desktop: &a}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := rpc.ReadFrame(reader); err != nil {
		t.Fatal(err)
	}
	if err := rpc.WriteFrame(conn, rpc.FrameInput, bytes.Repeat([]byte("x"), 1<<20)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "blocked write entered PTY", func() bool { return !s.LastInput().IsZero() })
	// 客户端断开连接后，被阻塞的写入应在收尾窗口后取消，释放 PTY 写入门禁。
	conn.Close()
	if err := os.WriteFile(goPath, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	conn2, reader2, err := rpc.Open(ctx, socket, "terminal.attach", terminalAttachParams{Terminal: s.ID, Desktop: &a}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.Close()
	if _, _, err := rpc.ReadFrame(reader2); err != nil {
		t.Fatal(err)
	}
	if err := rpc.WriteFrame(conn2, rpc.FrameInput, []byte("RECOVERED\n")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "second attach recovered after disconnect", func() bool { return s.ContainsText("RECOVERED_OK") })
}
