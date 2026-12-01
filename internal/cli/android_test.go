package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"

	"posse/internal/rpc"
)

func androidTestEnv(t *testing.T, handler func(context.Context, json.RawMessage) (any, error)) (*env, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	// macOS unix socket 路径限长 104 字节，使用短临时目录避免 t.TempDir() 过长。
	home, err := os.MkdirTemp("/tmp", "posse-and-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	ln, err := net.Listen("unix", rpc.AppCtlSocket(home))
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer()
	srv.Handle("android.ctl", handler)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		ln.Close()
		<-done
	})
	var out, errOut bytes.Buffer
	return &env{home: home, out: &out, errOut: &errOut}, &out, &errOut
}

func TestAndroidGuideAndSkill(t *testing.T) {
	var out bytes.Buffer
	e := &env{out: &out, errOut: &bytes.Buffer{}}
	if err := cmdAndroidGuide(e, []string{"--skill"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "name: posse-android") || !strings.Contains(out.String(), "posse android observe") {
		t.Fatalf("unexpected guide --skill output:\n%s", out.String())
	}
}

func TestParseWaitCondition(t *testing.T) {
	c, err := parseWaitCondition("保存")
	if err != nil || c.Text != "保存" {
		t.Fatalf("unexpected shorthand condition: %+v err=%v", c, err)
	}
	c, err = parseWaitCondition("text=WLAN,id=title,trait=clickable")
	if err != nil || c.Text != "WLAN" || c.ID != "title" || c.Trait != "clickable" {
		t.Fatalf("unexpected structured condition: %+v err=%v", c, err)
	}
	c, err = parseWaitCondition("text=Hello, World,id=btn_ok")
	if err != nil || c.Text != "Hello, World" || c.ID != "btn_ok" {
		t.Fatalf("expected comma inside value to be preserved: %+v err=%v", c, err)
	}
	if _, err := parseWaitCondition("bogus=1"); err == nil {
		t.Fatal("expected error for unknown condition key")
	}
}

func TestAndroidCLITapFlagConflictAndScreenshotWrite(t *testing.T) {
	e, out, _ := androidTestEnv(t, func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		if m["action"] == "screenshot" {
			return map[string]any{
				"data":      []byte{0xff, 0xd8, 0xff, 0xd9},
				"mimeType":  "image/jpeg",
				"width":     500,
				"height":    1000,
				"annotated": true,
			}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	if err := cmdAndroidTap(e, []string{"--long", "--double", "e1"}); err == nil || !strings.Contains(err.Error(), "cannot use both") {
		t.Fatalf("expected conflict error for --long --double, got %v", err)
	}
	outPath := t.TempDir() + "/nested/shot.jpg"
	if err := cmdAndroidScreenshot(e, []string{"--annotate", "-o", outPath}); err != nil {
		t.Fatalf("screenshot failed: %v", err)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("expected CLI to write screenshot file: %v", err)
	}
	if !bytes.Equal(got, []byte{0xff, 0xd8, 0xff, 0xd9}) {
		t.Fatalf("unexpected screenshot bytes: %x", got)
	}
	if !strings.Contains(out.String(), outPath) || !strings.Contains(out.String(), "annotated)") {
		t.Fatalf("unexpected screenshot stdout: %s", out.String())
	}
}

func TestAndroidCLIObserveTapFillWait(t *testing.T) {
	t.Setenv("POSSE_WORKSPACE_ID", "w1")
	t.Setenv("POSSE_TERMINAL_ID", "t1")

	var gotActions []map[string]any
	e, out, _ := androidTestEnv(t, func(_ context.Context, raw json.RawMessage) (any, error) {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		gotActions = append(gotActions, m)
		switch m["action"] {
		case "observe":
			return map[string]any{"text": "snapshot=s1\n[e1] Button text=\"OK\"\n"}, nil
		case "tap":
			return map[string]any{"ok": true, "text": "snapshot=s2\n[e1] TextView text=\"Done\"\n"}, nil
		case "fill":
			return map[string]any{"ok": true}, nil
		case "wait":
			return nil, rpc.Errorf(rpc.CodeTimeout, "timed out")
		default:
			return map[string]any{"ok": true}, nil
		}
	})

	if err := cmdAndroidObserve(e, []string{"--query", "OK", "--limit", "5"}); err != nil {
		t.Fatalf("observe failed: %v", err)
	}
	if !strings.Contains(out.String(), `[e1] Button text="OK"`) {
		t.Fatalf("unexpected observe stdout: %s", out.String())
	}
	out.Reset()

	if err := cmdAndroidTap(e, []string{"e1"}); err != nil {
		t.Fatalf("tap failed: %v", err)
	}
	if !strings.Contains(out.String(), `text="Done"`) {
		t.Fatalf("expected post-action observe output, got: %s", out.String())
	}
	out.Reset()

	if err := cmdAndroidFill(e, []string{"e1", "你好", "--enter", "--no-observe"}); err != nil {
		t.Fatalf("fill failed: %v", err)
	}
	if strings.TrimSpace(out.String()) != "ok" {
		t.Fatalf("expected ok, got %q", out.String())
	}

	err := cmdAndroidWait(e, []string{"--present", "text=Ready", "--timeout", "1s"})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodeTimeout {
		t.Fatalf("expected rpc timeout error, got %v", err)
	}

	// 验证 env 透传了 workspace 与 terminal，且 fill 带了 enter=true / observe=false
	if len(gotActions) != 4 {
		t.Fatalf("expected 4 calls, got %d", len(gotActions))
	}
	if gotActions[1]["ref"] != "e1" || gotActions[1]["terminal"] != "t1" {
		t.Fatalf("unexpected tap params: %+v", gotActions[1])
	}
	if gotActions[2]["text"] != "你好" || gotActions[2]["enter"] != true || gotActions[2]["observe"] != false {
		t.Fatalf("unexpected fill params: %+v", gotActions[2])
	}
	_ = os.Stderr
}
