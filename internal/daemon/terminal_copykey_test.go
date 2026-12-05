package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/host"
	"posse/internal/rpc"
)

type copyKeyStubTerm struct {
	host.Terminal
	running bool
	onSend  func(data []byte) error
}

func (t *copyKeyStubTerm) Running() bool { return t.running }
func (t *copyKeyStubTerm) ExitCode() int { return 0 }

func (t *copyKeyStubTerm) SendContext(_ context.Context, data []byte) error {
	if t.onSend != nil {
		return t.onSend(data)
	}
	return nil
}

func newCopyKeyTestDaemon(t *testing.T, stub *copyKeyStubTerm) *Daemon {
	t.Helper()
	d := &Daemon{
		instanceID:       "copykey-test",
		terms:            map[string]*session{"t1": {ID: "t1", Terminal: stub}},
		clipPollInterval: 2 * time.Millisecond,
	}
	t.Cleanup(d.desktop.shutdown)
	return d
}

func TestTerminalCopyKeyDeltaAndPrivacy(t *testing.T) {
	t.Run("unchanged changeCount never reads existing clipboard", func(t *testing.T) {
		var sent []byte
		var readCalls atomic.Int32
		stub := &copyKeyStubTerm{
			running: true,
			onSend: func(data []byte) error {
				sent = append([]byte(nil), data...)
				return nil
			},
		}
		d := newCopyKeyTestDaemon(t, stub)
		d.clipChangeCount = func() (int64, bool) { return 42, true }
		d.clipText = func(int) (string, bool) {
			readCalls.Add(1)
			return "secret-previous-clipboard", true
		}
		raw, _ := json.Marshal(terminalCopyKeyParams{Terminal: "t1", Data: "\x1b[99;9u", WaitMs: 25})
		resAny, err := d.terminalCopyKey(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		res := resAny.(terminalCopyKeyResult)
		if string(sent) != "\x1b[99;9u" {
			t.Fatalf("sent = %q, want %q", sent, "\x1b[99;9u")
		}
		if res.Changed || res.Text != "" {
			t.Fatalf("got %+v, want unchanged empty result", res)
		}
		if readCalls.Load() != 0 {
			t.Fatalf("clipboardText called %d times when changeCount unchanged", readCalls.Load())
		}
	})

	t.Run("changeCount increment after send returns new text and handles clear-before-set race", func(t *testing.T) {
		var mu sync.Mutex
		count := int64(83)
		text := "old-secret"
		beforeRecorded := false
		stub := &copyKeyStubTerm{
			running: true,
			onSend: func(data []byte) error {
				if !beforeRecorded {
					t.Error("clipboard changeCount was not sampled before SendContext")
				}
				if string(data) != "\x1b[99;9u" {
					t.Errorf("sent %q, want %q", data, "\x1b[99;9u")
				}
				// 模拟程序先 clearContents（版本号递增但文本暂空），片刻后再写入最终文本
				go func() {
					time.Sleep(4 * time.Millisecond)
					mu.Lock()
					count = 84
					text = ""
					mu.Unlock()
					time.Sleep(6 * time.Millisecond)
					mu.Lock()
					text = "烧录示例"
					mu.Unlock()
				}()
				return nil
			},
		}
		d := newCopyKeyTestDaemon(t, stub)
		d.clipChangeCount = func() (int64, bool) {
			mu.Lock()
			defer mu.Unlock()
			beforeRecorded = true
			return count, true
		}
		d.clipText = func(int) (string, bool) {
			mu.Lock()
			defer mu.Unlock()
			return text, text != ""
		}
		raw, _ := json.Marshal(terminalCopyKeyParams{Terminal: "t1", Data: "\x1b[99;9u", WaitMs: 200})
		resAny, err := d.terminalCopyKey(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		res := resAny.(terminalCopyKeyResult)
		if !res.Changed || res.Text != "烧录示例" {
			t.Fatalf("got %+v, want changed text %q", res, "烧录示例")
		}
	})

	t.Run("unsupported platform sends key and returns immediately", func(t *testing.T) {
		var sent string
		stub := &copyKeyStubTerm{
			running: true,
			onSend: func(data []byte) error {
				sent = string(data)
				return nil
			},
		}
		d := newCopyKeyTestDaemon(t, stub)
		d.clipChangeCount = func() (int64, bool) { return 0, false }
		raw, _ := json.Marshal(terminalCopyKeyParams{Terminal: "t1", Data: "\x1b[99;9u", WaitMs: 500})
		start := time.Now()
		resAny, err := d.terminalCopyKey(context.Background(), raw)
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
			t.Fatalf("unsupported platform waited %s", elapsed)
		}
		res := resAny.(terminalCopyKeyResult)
		if sent != "\x1b[99;9u" || res.Changed || res.Text != "" {
			t.Fatalf("sent=%q res=%+v", sent, res)
		}
	})

	t.Run("validation rejects empty or oversized data and exited terminal", func(t *testing.T) {
		stub := &copyKeyStubTerm{running: true}
		d := newCopyKeyTestDaemon(t, stub)
		for _, data := range []string{"", strings.Repeat("a", copyKeyMaxDataBytes+1)} {
			raw, _ := json.Marshal(terminalCopyKeyParams{Terminal: "t1", Data: data})
			_, err := d.terminalCopyKey(context.Background(), raw)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
				t.Fatalf("data len %d: err=%v, want bad_request", len(data), err)
			}
		}
		stub.running = false
		raw, _ := json.Marshal(terminalCopyKeyParams{Terminal: "t1", Data: "\x1b[99;9u"})
		if _, err := d.terminalCopyKey(context.Background(), raw); err == nil {
			t.Fatal("expected error for exited terminal")
		}
	})
}

func TestTerminalCopyKeyDesktopAccessControl(t *testing.T) {
	d, w := newTestDaemon(t)
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "cat"}, "", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	var count atomic.Int64
	count.Store(10)
	d.clipPollInterval = 2 * time.Millisecond
	d.clipChangeCount = func() (int64, bool) { return count.Load(), true }
	d.clipText = func(int) (string, bool) { return "copied-over-rpc", true }
	socket := desktopServer(t, d)

	owner := desktopTakeTest(t, d, "owner")
	viewer := desktopTestCall(t, d.desktopStatus, nil).Identity("viewer")

	params, _ := json.Marshal(terminalCopyKeyParams{Terminal: s.ID, Data: "\x1b[99;9u", WaitMs: 30})
	// 只读端不能调用写操作 terminal.copyKey
	var res terminalCopyKeyResult
	err = rpc.Call(context.Background(), socket, "desktop.call", rpc.DesktopCall{
		Desktop:  viewer,
		Sequence: 1,
		Method:   "terminal.copyKey",
		Params:   params,
	}, &res)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeReadOnly {
		t.Fatalf("viewer desktop.call err = %v, want read_only", err)
	}

	// 写入端调用允许执行并在剪贴板更新后返回文本（含超过 256 KiB 通用回执上限的大段文本），且不落入 desktop.operation 缓存
	largeText := strings.Repeat("烧录示例-0123456789\n", 12000)
	d.clipText = func(int) (string, bool) { return largeText, true }
	go func() {
		time.Sleep(8 * time.Millisecond)
		count.Add(1)
	}()
	if err := rpc.Call(context.Background(), socket, "desktop.call", rpc.DesktopCall{
		Desktop:  owner,
		Sequence: 1,
		Method:   "terminal.copyKey",
		Params:   params,
	}, &res); err != nil {
		t.Fatal(err)
	}
	if !res.Changed || res.Text != largeText {
		t.Fatalf("got changed=%v len=%d, want len=%d", res.Changed, len(res.Text), len(largeText))
	}
	var op rpc.DesktopOperation
	if err := rpc.Call(context.Background(), socket, "desktop.operation", rpc.DesktopOperationRef{
		Desktop:  owner,
		Sequence: 1,
	}, &op); err != nil {
		t.Fatal(err)
	}
	if len(op.Result) != 0 {
		t.Fatalf("clipboard text leaked into cached desktop.operation result (%d bytes)", len(op.Result))
	}
}
