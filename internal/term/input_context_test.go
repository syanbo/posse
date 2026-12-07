package term

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestSendContextStopsAtFullPTY(t *testing.T) {
	tm, err := Start(Options{ID: "blocked-input", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", "stty raw -echo; printf READY; exec sleep 30"}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for {
		changed := tm.Changed()
		if tm.ContainsText("READY") {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("terminal did not become ready")
		case <-changed:
		}
	}
	writeCtx, stop := context.WithTimeout(ctx, 100*time.Millisecond)
	defer stop()
	if err := tm.SendContext(writeCtx, bytes.Repeat([]byte("x"), 1<<20)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("full PTY write: %v", err)
	}
	// 已取消的上下文直接返回，不刷新 lastInput。
	before := tm.LastInput()
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if err := tm.SendContext(canceledCtx, []byte("never")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled SendContext: %v", err)
	}
	if !tm.LastInput().Equal(before) {
		t.Fatalf("canceled SendContext updated lastInput: before=%v after=%v", before, tm.LastInput())
	}
	// 不改变 PTY 的共享期限，另一类输入仍可等待；取消等待写入门禁也应及时返回。
	blocked := make(chan error, 1)
	go func() { blocked <- tm.Inject(bytes.Repeat([]byte("y"), 1<<20)) }()
	short, shortCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer shortCancel()
	if err := tm.SendContext(short, []byte("z")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued input: %v", err)
	}
	tm.Close(0)
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("PTY close did not release input writer")
	}
}

func TestWatchSizeReconnectsOnResize(t *testing.T) {
	tm, err := Start(Options{ID: "view-grid", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", "exec sleep 30"}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	_, mobile := tm.Watch()
	defer tm.Detach(mobile)
	_, viewer, c, r := tm.WatchSize()
	defer tm.Detach(viewer)
	if c != 80 || r != 24 || !tm.answer.Load() {
		t.Fatal("viewer changed size or query ownership")
	}
	tm.Resize(120, 24)
	if !viewer.Kicked() {
		t.Fatal("viewer kept parsing the old grid")
	}
	select {
	case _, ok := <-viewer.C:
		if ok {
			t.Fatal("viewer stream still open")
		}
	default:
		t.Fatal("viewer not disconnected")
	}
	select {
	case _, ok := <-mobile.C:
		if !ok {
			t.Fatal("desktop resize disconnected mobile Watch")
		}
	default:
	}
	_, next, c, r := tm.WatchSize()
	defer tm.Detach(next)
	if c != 120 || r != 24 {
		t.Fatalf("new snapshot grid=%dx%d", c, r)
	}
	_, controller := tm.Attach(120, 24)
	if tm.answer.Load() {
		t.Fatal("controller did not take query ownership")
	}
	tm.Detach(controller)
	if !tm.answer.Load() {
		t.Fatal("query ownership did not return to daemon")
	}
}

func TestLargeBracketedPasteFastWrite(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	dir := t.TempDir()
	outPath := filepath.Join(dir, "in.bin")
	// 收到完整的括号粘贴（以 ESC[201~ 结尾）后退出，避免依赖外层超时。
	script := `stty raw -echo; printf READY; python3 -c '
import sys
buf = bytearray()
while not buf.endswith(b"\x1b[201~"):
    chunk = sys.stdin.buffer.read1(8192)
    if not chunk:
        break
    buf.extend(chunk)
open(sys.argv[1], "wb").write(buf)
sys.stdout.write("DONE\n")
sys.stdout.flush()
' ` + "'" + outPath + "'"
	tm, err := Start(Options{ID: "large-paste", Dir: dir, Command: []string{"/bin/sh", "-c", script}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	waitReady := func(text string) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for {
			changed := tm.Changed()
			if tm.ContainsText(text) {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("terminal did not show %q", text)
			case <-changed:
			}
		}
	}
	waitReady("READY")
	payload := append([]byte(bracketedPasteStart), bytes.Repeat([]byte("a"), 128<<10)...)
	payload = append(payload, bracketedPasteEnd...)
	start := time.Now()
	writeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := tm.SendContext(writeCtx, payload); err != nil {
		t.Fatalf("large bracketed paste write failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("large bracketed paste took too long: %v", elapsed)
	}
	waitReady("DONE")
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("received %d bytes, want %d bytes", len(got), len(payload))
	}
}

func TestCancelledBracketedPasteClosesOnNextWrite(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("needs python3")
	}
	dir := t.TempDir()
	goPath := filepath.Join(dir, "go")
	outPath := filepath.Join(dir, "in.bin")
	script := `stty raw -echo; printf READY; while [ ! -f "` + goPath + `" ]; do sleep 0.02; done; python3 -c '
import sys
buf = bytearray()
while not buf.endswith(b"ok\n"):
    chunk = sys.stdin.buffer.read1(8192)
    if not chunk:
        break
    buf.extend(chunk)
open(sys.argv[1], "wb").write(buf)
sys.stdout.write("CLOSED\n")
sys.stdout.flush()
' ` + "'" + outPath + "'"
	tm, err := Start(Options{ID: "cancel-paste", Dir: dir, Command: []string{"/bin/sh", "-c", script}, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)
	waitReady := func(text string) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for {
			changed := tm.Changed()
			if tm.ContainsText(text) {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("terminal did not show %q", text)
			case <-changed:
			}
		}
	}
	waitReady("READY")
	payload := append([]byte(bracketedPasteStart), bytes.Repeat([]byte("p"), 64<<10)...)
	payload = append(payload, bracketedPasteEnd...)
	short, cancelShort := context.WithTimeout(context.Background(), 100*time.Millisecond)
	err = tm.SendContext(short, payload)
	cancelShort()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected timeout on blocked bracketed paste, got %v", err)
	}
	if err := os.WriteFile(goPath, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	nextCtx, cancelNext := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelNext()
	if err := tm.SendContext(nextCtx, []byte("ok\n")); err != nil {
		t.Fatalf("follow-up write failed: %v", err)
	}
	waitReady("CLOSED")
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(got, []byte(bracketedPasteStart)) {
		t.Fatalf("missing paste start in %q", got[:min(len(got), 32)])
	}
	if !bytes.HasSuffix(got, []byte(bracketedPasteEnd+"ok\n")) {
		t.Fatalf("cancelled paste did not emit ESC[201~ before follow-up input, tail=%q", got[max(0, len(got)-32):])
	}
}
