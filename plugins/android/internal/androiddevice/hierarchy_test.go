package androiddevice

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
)

type fakeBridge struct {
	fn func(ctx context.Context, serial string, args ...string) (string, error)
}

func (f fakeBridge) DeviceCommand(ctx context.Context, serial string, args ...string) (string, error) {
	return f.fn(ctx, serial, args...)
}

func TestReadHierarchyResponse(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?><hierarchy rotation="0"><node text="Hi" bounds="[0,0][100,50]"/></hierarchy>`
	raw := fmt.Sprintf("some noise line\nOK %d 1080 2400 0\n%s\n", len(xml), xml)
	got, broken, err := readHierarchyResponse(bufio.NewReader(strings.NewReader(raw)))
	if err != nil || broken {
		t.Fatalf("unexpected error=%v broken=%v", err, broken)
	}
	if got.Width != 1080 || got.Height != 2400 || got.Rotation != 0 || got.Source != "uiautomation" {
		t.Fatalf("unexpected metadata: %+v", got)
	}
	if string(got.XML) != xml {
		t.Fatalf("xml mismatch: %q", string(got.XML))
	}

	_, broken, err = readHierarchyResponse(bufio.NewReader(strings.NewReader("ERR busy another UiAutomation service is connected\n")))
	if !errors.Is(err, ErrUIAutomationBusy) || broken {
		t.Fatalf("expected ErrUIAutomationBusy (broken=false), got err=%v broken=%v", err, broken)
	}
}

func TestHierarchyDaemonRestartAndCleanup(t *testing.T) {
	var starts atomic.Int32
	var cleaned atomic.Value
	xml := `<?xml version="1.0"?><hierarchy><node text="OK" bounds="[0,0][10,10]"/></hierarchy>`

	h := NewHierarchyDaemon(nil, "serial1")
	h.startProc = func(ctx context.Context) (*daemonProc, string, error) {
		n := starts.Add(1)
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		go func() {
			defer outW.Close()
			sc := bufio.NewScanner(inR)
			for sc.Scan() {
				if n == 1 {
					// 模拟首次进程异常断开，触发自动重启重试。
					return
				}
				fmt.Fprintf(outW, "OK %d 1080 2400 0\n%s\n", len(xml), xml)
			}
		}()
		return &daemonProc{
			stdin:  inW,
			stdout: bufio.NewReader(outR),
			kill:   func() error { _ = inR.Close(); return outW.Close() },
		}, "/data/local/tmp/posse-ui-test.dex", nil
	}
	h.cleanFile = func(ctx context.Context, remotePath string) {
		cleaned.Store(remotePath)
	}

	got, err := h.Capture(context.Background())
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if starts.Load() != 2 {
		t.Fatalf("expected 2 starts (auto-restart), got %d", starts.Load())
	}
	if string(got.XML) != xml {
		t.Fatalf("unexpected xml: %s", string(got.XML))
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if cleaned.Load() != "/data/local/tmp/posse-ui-test.dex" {
		t.Fatalf("remote dex not cleaned: %v", cleaned.Load())
	}
}

func TestCaptureHierarchyBusyDoesNotFallback(t *testing.T) {
	fallbackCalled := false
	d := Device{
		Serial: "s1",
		Bridge: fakeBridge{fn: func(ctx context.Context, serial string, args ...string) (string, error) {
			fallbackCalled = true
			return "", errors.New("should not call fallback")
		}},
	}
	h := NewHierarchyDaemon(nil, "s1")
	h.startProc = func(ctx context.Context) (*daemonProc, string, error) {
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		go func() {
			defer outW.Close()
			sc := bufio.NewScanner(inR)
			for sc.Scan() {
				_, _ = io.WriteString(outW, "ERR busy another UiAutomation service is connected\n")
			}
		}()
		return &daemonProc{
			stdin:  inW,
			stdout: bufio.NewReader(outR),
			kill:   func() error { _ = inR.Close(); return outW.Close() },
		}, "", nil
	}
	defer h.Close()

	_, err := d.CaptureHierarchy(context.Background(), h)
	if !errors.Is(err, ErrUIAutomationBusy) {
		t.Fatalf("expected ErrUIAutomationBusy, got %v", err)
	}
	if fallbackCalled {
		t.Fatalf("fallback must not run on ErrUIAutomationBusy")
	}
}

func TestCaptureHierarchyFallback(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?><hierarchy><node text="Settings" bounds="[0,0][100,50]"/></hierarchy>`
	calls := 0
	d := Device{
		Serial: "s1",
		Bridge: fakeBridge{fn: func(ctx context.Context, serial string, args ...string) (string, error) {
			if len(args) > 0 && args[0] == "exec-out" {
				calls++
				if calls == 1 {
					return "ERROR: null root node returned by UiTestAutomationBridge.", nil
				}
				return "UI hierchary dumped to: /dev/tty\n" + xml, nil
			}
			return "en-rUS-land-xhdpi\nPhysical size: 1080x2400\nOverride size: 1200x2670\n", nil
		}},
	}
	got, err := d.CaptureHierarchyFallback(context.Background())
	if err != nil {
		t.Fatalf("CaptureHierarchyFallback failed: %v", err)
	}
	if got.Width != 2670 || got.Height != 1200 || got.Source != "adb_uiautomator" {
		t.Fatalf("unexpected fallback capture: %+v", got)
	}
	if !bytes.Equal(got.XML, []byte(xml)) {
		t.Fatalf("xml mismatch: %q", string(got.XML))
	}
}

func TestEmbeddedHelperDEXABI(t *testing.T) {
	if !bytes.Contains(deviceHelper, []byte("posse-ui-hierarchy-v2")) {
		t.Fatal("embedded classes.dex is missing posse-ui-hierarchy-v2 ABI marker; rebuild with hotspothelper/build.sh")
	}
}
