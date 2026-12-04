package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/cliinstall"
	"posse/internal/rpc"
)

func startFakeAppCtl(t *testing.T, home string, handler func(appOpenParams) (any, error)) {
	t.Helper()
	sock := rpc.AppCtlSocket(home)
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	s := rpc.NewServer()
	s.Handle("app.open", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p appOpenParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		return handler(p)
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Serve(ctx, ln)
	}()
	t.Cleanup(func() {
		cancel()
		ln.Close()
		<-done
		os.Remove(sock)
	})
}

func TestOpenRoutingDisambiguation(t *testing.T) {
	dir := t.TempDir()
	// 创建与内置两词命令首词同名的目录（如 mobile）以及普通目录（foo）和带横杠文件（-bar.md）。
	if err := os.Mkdir(filepath.Join(dir, "mobile"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "foo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "-bar.md"), []byte("# hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	home := t.TempDir()
	var got []appOpenParams
	startFakeAppCtl(t, home, func(p appOpenParams) (any, error) {
		got = append(got, p)
		res := appOpenResult{}
		for _, it := range p.Items {
			res.Results = append(res.Results, appOpenItemResult{Path: it.Path, Kind: "project"})
		}
		return res, nil
	})
	t.Setenv("POSSE_HOME", home)

	// 1. 敲错内置两词命令（mobile），即使存在同名 ./mobile 目录也必须报 unknown command，不能误打开项目。
	var out, errBuf bytes.Buffer
	e := &env{home: home, out: &out, errOut: &errBuf}
	_ = e
	if !hasBuiltinPrefix("mobile") || !hasBuiltinPrefix("task") || !hasBuiltinPrefix("server") {
		t.Fatal("expected built-in multi-word prefixes to be detected")
	}
	if hasBuiltinPrefix("foo") {
		t.Fatal("did not expect foo to be a built-in prefix")
	}

	// 验证隐式路径路由对显式路径、-- 和普通相对路径的行为。
	if args, ok := implicitOpenArgs([]string{"."}); !ok || !slices.Equal(args, []string{"."}) {
		t.Fatalf("expected '.' to route to open, got %v %v", args, ok)
	}
	if args, ok := implicitOpenArgs([]string{"./mobile"}); !ok || !slices.Equal(args, []string{"./mobile"}) {
		t.Fatalf("expected './mobile' to route to open, got %v %v", args, ok)
	}
	if args, ok := implicitOpenArgs([]string{"--", "-bar.md"}); !ok || !slices.Equal(args, []string{"--", "-bar.md"}) {
		t.Fatalf("expected '-- -bar.md' to route to open, got %v %v", args, ok)
	}
	if _, ok := existingPathOpenArgs([]string{"foo"}); !ok {
		t.Fatal("expected existing relative dir foo to match existingPathOpenArgs")
	}
	if _, ok := existingPathOpenArgs([]string{"main.go:12:3"}); !ok {
		t.Fatal("expected existing file with :line:col to match existingPathOpenArgs")
	}

	// 2. 通过 Main 实际调用 posse ./mobile、posse main.go:12:3、posse -- -bar.md。
	if code := Main([]string{"./mobile"}); code != 0 {
		t.Fatalf("Main(./mobile) = %d, want 0", code)
	}
	if code := Main([]string{"main.go:12:3"}); code != 0 {
		t.Fatalf("Main(main.go:12:3) = %d, want 0", code)
	}
	if code := Main([]string{"--", "-bar.md"}); code != 0 {
		t.Fatalf("Main(-- -bar.md) = %d, want 0", code)
	}
	// 内置首词 mobile 必须返回退出码 2，且不触发 app.open。
	before := len(got)
	if code := Main([]string{"mobile"}); code != 2 {
		t.Fatalf("Main(mobile) = %d, want 2", code)
	}
	if len(got) != before {
		t.Fatalf("Main(mobile) must not invoke app.open")
	}

	if len(got) != 3 {
		t.Fatalf("expected 3 app.open calls, got %d", len(got))
	}
	wantDir, _ := filepath.EvalSymlinks(filepath.Join(dir, "mobile"))
	gotDir, _ := filepath.EvalSymlinks(got[0].Items[0].Path)
	if gotDir != wantDir {
		t.Fatalf("call 0 path=%q want %q", gotDir, wantDir)
	}
	if got[1].Items[0].Line != 12 || got[1].Items[0].Col != 3 {
		t.Fatalf("call 1 location=%+v, want line=12 col=3", got[1].Items[0])
	}
	if filepath.Base(got[2].Items[0].Path) != "-bar.md" {
		t.Fatalf("call 2 path=%q, want -bar.md", got[2].Items[0].Path)
	}
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "posse-open-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestOpenColdStartLaunchesAndRetries(t *testing.T) {
	home := shortTempDir(t)
	dir := t.TempDir()
	launched := false
	origLaunch := launchAppWindow
	launchAppWindow = func(h string) error {
		launched = true
		if h != home {
			t.Errorf("launch home=%q want %q", h, home)
		}
		// 模拟冷启动拉起窗口后 app.sock 变为可用。
		startFakeAppCtl(t, home, func(p appOpenParams) (any, error) {
			return appOpenResult{Results: []appOpenItemResult{{Path: p.Items[0].Path, Kind: "project", Created: true}}}, nil
		})
		return nil
	}
	t.Cleanup(func() { launchAppWindow = origLaunch })

	var out, errBuf bytes.Buffer
	e := &env{home: home, json: true, out: &out, errOut: &errBuf}
	if err := cmdOpen(e, []string{dir}); err != nil {
		t.Fatalf("cmdOpen cold start failed: %v", err)
	}
	if !launched {
		t.Fatal("expected cold start to launch app window")
	}
	if !strings.Contains(out.String(), `"created":true`) {
		t.Fatalf("unexpected json output: %s", out.String())
	}
}

func TestBuildOpenCommandArgs(t *testing.T) {
	target := cliinstall.LaunchTarget{Bundle: "/Applications/Posse.app"}
	defHome := "/Users/demo/.posse"

	// 默认 home 不传 -n。
	args := buildOpenCommandArgs(target, defHome, defHome)
	if slices.Contains(args, "-n") {
		t.Fatalf("default home must not pass -n: %v", args)
	}
	if !slices.Equal(args, []string{"-a", "/Applications/Posse.app"}) {
		t.Fatalf("unexpected default args: %v", args)
	}

	// 非默认 home 必须传 -n 与 --env POSSE_HOME=...。
	customArgs := buildOpenCommandArgs(target, "/tmp/posse-test", defHome)
	if !slices.Contains(customArgs, "-n") {
		t.Fatalf("custom home must pass -n: %v", customArgs)
	}
	if !slices.Contains(customArgs, "POSSE_HOME=/tmp/posse-test") {
		t.Fatalf("custom home must pass POSSE_HOME env: %v", customArgs)
	}
}
