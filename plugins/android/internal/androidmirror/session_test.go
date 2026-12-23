package androidmirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func fakeADB(t *testing.T, port int) (Client, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "adb")
	logPath := filepath.Join(dir, "commands")
	t.Setenv("POSSE_TEST_ANDROID_LOG", logPath)
	t.Setenv("POSSE_TEST_ANDROID_PORT", strconv.Itoa(port))
	const script = `#!/bin/sh
set -eu
echo "$*" >> "$POSSE_TEST_ANDROID_LOG"
[ "$1" = -L ]
shift 2
if [ "$1" = devices ]; then
  printf 'List of devices attached\nusb1   device model:Pixel_Test transport_id:5\nusb2\tunauthorized transport_id:7\n'
  exit 0
fi
[ "$1" = -s ] && [ "$2" = usb1 ]
shift 2
case "$1 $2" in
  "push "*) ;;
  "forward tcp:0")
    echo "$3" > "$POSSE_TEST_ANDROID_LOG.sock"
    if [ "${POSSE_TEST_ANDROID_FAIL:-}" = forward ]; then exit 1; fi
    echo "$POSSE_TEST_ANDROID_PORT"
    ;;
  "forward --remove") ;;
  "forward --list")
    printf 'usb2 tcp:7777 localabstract:scrcpy_other\n'
    printf 'usb1 tcp:%s ' "$POSSE_TEST_ANDROID_PORT"
    cat "$POSSE_TEST_ANDROID_LOG.sock"
    ;;
  "shell rm") ;;
  "shell CLASSPATH="*) exec sleep 20 ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return Client{ADBPath: path, ServerPath: filepath.Join(dir, "server"), bridgePort: fakeBridgeVersion(t, "0029")}, logPath
}

func fakeBridgeVersion(t *testing.T, version string) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(time.Second))
			var req [16]byte
			if _, err := io.ReadFull(c, req[:]); err == nil && string(req[:]) == "000chost:version" {
				_, _ = io.WriteString(c, "OKAY0004"+version)
			}
			c.Close()
		}
	}()
	t.Cleanup(func() { ln.Close(); <-done })
	return ln.Addr().(*net.TCPAddr).Port
}

func TestIncompatibleBridgeIsLeftRunning(t *testing.T) {
	c, logPath := fakeADB(t, 6154)
	c.bridgePort = fakeBridgeVersion(t, "002a")
	_, err := c.Devices(context.Background())
	if err == nil {
		t.Fatal("ran bundled adb against an incompatible server")
	}
	if !errors.Is(err, errIncompatibleBridge) || !strings.Contains(err.Error(), "OKAY0004002a") {
		t.Fatalf("expected wrapped errIncompatibleBridge with actual version, got: %v", err)
	}
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ran adb after version mismatch (%v)", err)
	}
}

func TestSessionHandshakeAndCancellation(t *testing.T) {
	for _, control := range []bool{false, true} {
		t.Run(fmt.Sprintf("control=%t", control), func(t *testing.T) {
			ln, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			c, logPath := fakeADB(t, ln.Addr().(*net.TCPAddr).Port)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			devices, err := c.Devices(ctx)
			if err != nil || len(devices) != 2 || devices[0] != (Device{ID: "usb1", Name: "Pixel Test", State: "device", Transport: TransportUSB}) || devices[1].State != "unauthorized" {
				t.Fatalf("devices = %+v, %v", devices, err)
			}
			type peer struct {
				video, control net.Conn
				err            error
			}
			ready := make(chan peer, 1)
			stream := wire(t, "6832363480000000000002d000000500")
			go func() {
				p := peer{}
				p.video, p.err = ln.Accept()
				if p.err == nil {
					_, p.err = p.video.Write([]byte{0})
				}
				if p.err == nil && control {
					p.control, p.err = ln.Accept()
				}
				if p.err == nil {
					_, p.err = p.video.Write(stream)
				}
				ready <- p
			}()
			s, err := c.openVerified(ctx, "usb1", control)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			p := <-ready
			if p.err != nil {
				t.Fatal(p.err)
			}
			defer p.video.Close()
			if control {
				defer p.control.Close()
			}
			first, err := s.Next()
			if err != nil || first.Width != 720 || first.Height != 1280 {
				t.Fatalf("first = %+v, %v", first, err)
			}
			if control {
				if err := s.Key(3); err != nil {
					t.Fatal(err)
				}
				var key [28]byte
				if _, err := io.ReadFull(p.control, key[:]); err != nil || key[5] != 3 || key[19] != 3 || key[15] != 1 {
					t.Fatalf("key = %x, %v", key, err)
				}
				if err := s.Touch(Down, 80, 90, 720, 1280); err != nil {
					t.Fatal(err)
				}
				if _, err := io.CopyN(io.Discard, p.control, 32); err != nil {
					t.Fatal(err)
				}
				if _, err := p.video.Write(wire(t, "8000000000000500000002d0")); err != nil {
					t.Fatal(err)
				}
				if rotated, err := s.Next(); err != nil || rotated.Width != 1280 {
					t.Fatalf("rotation = %+v, %v", rotated, err)
				}
			} else if err := s.Key(3); err == nil {
				t.Fatal("read-only session accepted input")
			}
			ended := make(chan error, 1)
			go func() { _, err := s.Next(); ended <- err }()
			cancel()
			select {
			case err := <-ended:
				if err == nil {
					t.Fatal("read survived cancellation")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("cancel did not close video")
			}
			s.Close()
			if control {
				cancel, err := io.ReadAll(p.control)
				want := wire(t, "0203fffffffffffffffe0000000000000000050002d000000000000000000000")
				if err != nil || !bytes.Equal(cancel, want) {
					t.Fatalf("final cancel = %x, %v", cancel, err)
				}
			}
			commands, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, expected := range []string{"forward tcp:0 localabstract:scrcpy_", "forward --remove tcp:", fmt.Sprintf("power_on=%t", control), "clipboard_autosync=false", "audio=false", fmt.Sprintf("control=%t", control), "video_bit_rate=8000000", "shell rm -f " + s.jar} {
				if !strings.Contains(string(commands), expected) {
					t.Fatalf("missing %q in %s", expected, commands)
				}
			}
			// 默认原画（maxSize=0, maxFPS=0）不应向 scrcpy-server 传 max_size= 或 max_fps=
			for _, unwanted := range []string{"max_size=", "max_fps="} {
				if strings.Contains(string(commands), unwanted) {
					t.Fatalf("unexpected %q in default original args: %s", unwanted, commands)
				}
			}
		})
	}
}

func TestSessionCleansPartialForward(t *testing.T) {
	c, logPath := fakeADB(t, 6154)
	t.Setenv("POSSE_TEST_ANDROID_FAIL", "forward")
	_, err := c.openVerified(context.Background(), "usb1", true)
	if err == nil {
		t.Fatal("accepted forwarding failure")
	}
	commands, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(commands, []byte("forward --remove tcp:6154")) || bytes.Contains(commands, []byte("forward --remove tcp:7777")) || !bytes.Contains(commands, []byte("shell rm -f /data/local/tmp/posse-")) {
		t.Fatalf("cleanup:\n%s", commands)
	}
}

func TestOpenChecksServerBeforeADB(t *testing.T) {
	c, logPath := fakeADB(t, 6154)
	if err := os.WriteFile(c.ServerPath, []byte("unverified server"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Open(context.Background(), "usb1", true); err == nil {
		t.Fatal("accepted unknown server")
	}
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ran adb before checking server (%v)", err)
	}
}

func TestAudioOnlySession(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, logPath := fakeADB(t, ln.Addr().(*net.TCPAddr).Port)
	c.ServerPath = filepath.Join("..", "..", "resources", "darwin", "android", "scrcpy-server")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	stream := wire(t, "00007261770000000000000032000000040080ff7f")
	ready := make(chan net.Conn, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			_, _ = conn.Write(stream)
		}
		ready <- conn
	}()
	s, err := c.OpenAudio(ctx, "usb1")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	peer := <-ready
	defer peer.Close()
	p, err := s.NextAudio()
	if err != nil || p.PTS != 50 || !bytes.Equal(p.Data, []byte{0, 128, 255, 127}) {
		t.Fatalf("PCM packet = %+v, %v", p, err)
	}
	if err := s.Wake(); err == nil {
		t.Fatal("audio session accepted input")
	}
	cmd, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"audio_dup=true", "audio_source=playback", "video=false", "control=false", "power_on=false", "audio_codec=raw"} {
		if !strings.Contains(string(cmd), arg) {
			t.Fatalf("audio server missing %s in %s", arg, cmd)
		}
	}
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func fakeBridgeOn(t *testing.T, network, host string, port int, version string) (net.Listener, func()) {
	t.Helper()
	ln, err := net.Listen(network, net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, nil
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(time.Second))
			var req [16]byte
			if _, err := io.ReadFull(c, req[:]); err == nil && string(req[:]) == "000chost:version" {
				_, _ = io.WriteString(c, "OKAY0004"+version)
			}
			c.Close()
		}
	}()
	return ln, func() { ln.Close(); <-done }
}

func TestEnsureServerAutoStartsOnceOnColdStart(t *testing.T) {
	port := freeLocalPort(t)
	dir := t.TempDir()
	logPath := filepath.Join(dir, "start.log")
	adbPath := filepath.Join(dir, "adb")
	// 模拟 start-server 仅在收到 -L tcp:localhost:<port> start-server 时写日志并启动监听（用 python3 占住 127.0.0.1:<port> 返回协议 0029）。
	script := fmt.Sprintf(`#!/bin/sh
set -eu
echo "$*" >> %q
if [ "$1" = "-L" ] && [ "$2" = "tcp:localhost:%d" ] && [ "$3" = "start-server" ]; then
  python3 -c '
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", %d))
s.listen(16)
s.settimeout(5)
try:
    while True:
        c, _ = s.accept()
        req = c.recv(16)
        if req == b"000chost:version":
            c.sendall(b"OKAY00040029")
        c.close()
except Exception:
    pass
' >/dev/null 2>&1 &
  echo $! > %q
  for i in 1 2 3 4 5 6 7 8 9 10; do
    if nc -z 127.0.0.1 %d 2>/dev/null; then exit 0; fi
    sleep 0.05
  done
  exit 0
fi
if [ "$1" = "-L" ] && [ "$2" = "tcp:127.0.0.1:%d" ] && [ "$3" = "devices" ]; then
  printf 'List of devices attached\nusb1\tdevice model:Huawei_Test\n'
  exit 0
fi
exit 1
`, logPath, port, port, filepath.Join(dir, "srv.pid"), port, port)
	if err := os.WriteFile(adbPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if raw, err := os.ReadFile(filepath.Join(dir, "srv.pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	cli := Client{ADBPath: adbPath, bridgePort: port}
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			devs, err := cli.Devices(context.Background())
			if err != nil {
				errs <- err
				return
			}
			if len(devs) != 1 || devs[0].ID != "usb1" {
				errs <- fmt.Errorf("unexpected devices: %+v", devs)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	rawLog, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	startCount := 0
	for _, l := range lines {
		if strings.Contains(l, "start-server") {
			startCount++
			if !strings.Contains(l, fmt.Sprintf("-L tcp:localhost:%d start-server", port)) {
				t.Fatalf("unexpected start-server args: %q", l)
			}
		}
	}
	if startCount != 1 {
		t.Fatalf("expected start-server to run exactly once across concurrent calls, got %d:\n%s", startCount, rawLog)
	}
}

func TestEnsureServerRejectsIPv6OnlyAndIncompatibleBridges(t *testing.T) {
	port := freeLocalPort(t)
	ln, stop := fakeBridgeOn(t, "tcp6", "::1", port, "0029")
	if ln == nil {
		t.Skip("IPv6 loopback ::1 unavailable on this host")
	}
	defer stop()

	dir := t.TempDir()
	logPath := filepath.Join(dir, "adb.log")
	adbPath := filepath.Join(dir, "adb")
	_ = os.WriteFile(adbPath, []byte("#!/bin/sh\necho ran >> "+logPath+"\n"), 0o700)
	cli := Client{ADBPath: adbPath, bridgePort: port}
	if _, err := cli.Devices(context.Background()); err == nil {
		t.Fatal("expected IPv6-only bridge to fail instead of spawning a second server")
	}
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("adb should not have been invoked when ::1 bridge is active")
	}
}

func TestADBNoStartDoesNotLaunchServer(t *testing.T) {
	port := freeLocalPort(t)
	dir := t.TempDir()
	logPath := filepath.Join(dir, "adb.log")
	adbPath := filepath.Join(dir, "adb")
	_ = os.WriteFile(adbPath, []byte("#!/bin/sh\necho ran >> "+logPath+"\n"), 0o700)
	cli := Client{ADBPath: adbPath, bridgePort: port}
	if _, err := cli.adbNoStart(context.Background(), "forward", "--list"); err == nil {
		t.Fatal("expected adbNoStart to fail when bridge is stopped")
	}
	if _, err := os.Stat(logPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("adbNoStart should not invoke adb when server is not running")
	}
}
