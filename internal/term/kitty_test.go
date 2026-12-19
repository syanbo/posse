package term

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"
)

func makeTestPNG(t *testing.T, w, h int) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetNRGBA(x, y, color.NRGBA{R: 0x20, G: 0x80, B: 0xe0, A: 0xff})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestKittyDaemonQueryAndHandoff(t *testing.T) {
	pngB64 := makeTestPNG(t, 8, 8)
	// 用真实 PTY 测试：程序发出 a=q（t=d/f=24、t=d/f=100、t=f），常驻进程内核直接应答；
	// 随后上传普通放置与虚拟放置图片，验证快照与热交接往返后图片与放置仍存在。
	script := fmt.Sprintf(`python3 -c '
import os, sys, termios, tty, select, time
fd = sys.stdin.fileno()
old = termios.tcgetattr(fd)
tty.setraw(fd)
try:
    def ask(seq):
        os.write(1, seq.encode())
        buf = b""
        deadline = time.time() + 2.0
        while time.time() < deadline:
            r, _, _ = select.select([fd], [], [], 0.1)
            if r:
                buf += os.read(fd, 4096)
                if b"\x1b\\" in buf:
                    break
        return buf
    r1 = ask("\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\")
    r2 = ask("\x1b_Gi=32,a=q,t=d,f=100;%s\x1b\\")
    r3 = ask("\x1b_Gi=33,s=1,v=1,a=q,t=f,f=32;L3RtcC94\x1b\\")
    ok1 = b"i=31;OK" in r1
    ok2 = b"i=32;OK" in r2
    ok3 = (b"EINVAL" in r3) or (b"ENOTSUP" in r3)
    os.write(1, f"PROBE:{ok1}:{ok2}:{ok3}\r\n".encode())
    os.write(1, ("\x1b_Ga=T,t=d,f=100,i=10,p=2,c=2,r=2,C=1,q=2;%s\x1b\\\r\n").encode())
    os.write(1, ("\x1b_Ga=T,U=1,t=d,f=100,i=20,p=4,c=2,r=2,q=2;%s\x1b\\").encode())
    os.write(1, ("\x1b[38;5;20;58;5;4m\U0010EEEE\u0305\u0305\x1b[0m\r\nREADY\r\n").encode())
    time.sleep(30)
finally:
    termios.tcsetattr(fd, termios.TCSADRAIN, old)
'`, pngB64, pngB64, pngB64)

	tm, err := Start(Options{ID: "t_kitty", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)

	waitFor(t, "probe and images ready", func() bool { return tm.ContainsText("READY") })
	if !tm.ContainsText("PROBE:True:True:True") {
		t.Fatalf("unexpected kitty probe output:\n%s", strings.Join(tm.Screen(), "\n"))
	}

	st, f, err := tm.Pause()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(st.Snapshot, []byte("a=t,f=100,i=10")) || !bytes.Contains(st.Snapshot, []byte("a=p,U=1,i=20,p=4")) {
		t.Fatalf("pause snapshot missing kitty graphics: len=%d", len(st.Snapshot))
	}

	nt, err := Adopt(Options{}, st, f)
	if err != nil {
		t.Fatal(err)
	}
	defer nt.Close(time.Second)
	nt.Resume()

	snap, sub := nt.Watch()
	defer nt.Detach(sub)
	s := string(snap)
	if !strings.Contains(s, "a=t,f=100,i=10") || !strings.Contains(s, "a=p,i=10,p=2") {
		t.Fatalf("adopted watch snapshot lost normal placement")
	}
	if !strings.Contains(s, "a=t,f=100,i=20") || !strings.Contains(s, "a=p,U=1,i=20,p=4") {
		t.Fatalf("adopted watch snapshot lost virtual placement")
	}

	// Clear（⌘K）应彻底清掉普通放置与虚拟放置，后续快照不再携带残留图片。
	if err := nt.Clear(false); err != nil {
		t.Fatal(err)
	}
	snapAfterClear, sub2 := nt.Watch()
	defer nt.Detach(sub2)
	if bytes.Contains(snapAfterClear, []byte("a=t,f=100")) || bytes.Contains(snapAfterClear, []byte("a=p,")) {
		t.Fatalf("clear left kitty graphics in snapshot")
	}
}

func TestKittyDisableLimitAndNonTypingReply(t *testing.T) {
	if !isNonTypingInput([]byte("\x1b_Gi=31;OK\x1b\\")) {
		t.Fatal("kitty OK reply should be non-typing input")
	}
	if !isNonTypingInput([]byte("\x1b[I\x1b_Gi=31;EINVAL:bad\x1b\\")) {
		t.Fatal("focus + kitty reply should be non-typing input")
	}
	if isNonTypingInput([]byte("\x1b_Gi=31;OK\x1b\\a")) {
		t.Fatal("kitty reply followed by typing must not be non-typing")
	}

	zero := uint64(0)
	script := `python3 -c '
import os, sys, termios, tty, select, time
fd = sys.stdin.fileno()
old = termios.tcgetattr(fd)
tty.setraw(fd)
try:
    os.write(1, b"\x1b_Gi=31,s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\")
    buf = b""
    deadline = time.time() + 1.0
    while time.time() < deadline:
        r, _, _ = select.select([fd], [], [], 0.1)
        if r:
            buf += os.read(fd, 4096)
            if b"\x1b\\" in buf:
                break
    os.write(1, (f"REPLY:{len(buf)}:{b\"OK\" in buf}\r\n").encode())
    time.sleep(30)
finally:
    termios.tcsetattr(fd, termios.TCSADRAIN, old)
'`
	tm, err := Start(Options{ID: "t_kitty_off", Dir: t.TempDir(), Command: []string{"/bin/sh", "-c", script}, ImageLimit: &zero})
	if err != nil {
		t.Fatal(err)
	}
	defer tm.Close(time.Second)

	waitFor(t, "disabled probe reply", func() bool { return tm.ContainsText("REPLY:") })
	if tm.ContainsText(":True") {
		t.Fatalf("disabled image limit answered OK:\n%s", strings.Join(tm.Screen(), "\n"))
	}
	if tm.ImageLimit() != 0 {
		t.Fatalf("ImageLimit() = %d, want 0", tm.ImageLimit())
	}
	tm.SetImageLimit(DefaultKittyImageLimit)
	if tm.ImageLimit() != DefaultKittyImageLimit {
		t.Fatalf("ImageLimit() after enable = %d, want %d", tm.ImageLimit(), DefaultKittyImageLimit)
	}
}
