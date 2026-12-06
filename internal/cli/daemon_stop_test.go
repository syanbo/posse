package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/daemon"
	"posse/internal/rpc"
)

// TestCmdDaemonStopWithoutDaemonStatus 验证 daemon.status 不可用（如数据库阻塞）时，cmdDaemonStop 仅凭 daemon.info 即可停止常驻进程。
func TestCmdDaemonStopWithoutDaemonStatus(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-stop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := daemon.SocketPath(home)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := rpc.NewServer()
	var statusCalled atomic.Int32
	srv.Handle("daemon.status", func(context.Context, json.RawMessage) (any, error) {
		statusCalled.Add(1)
		return nil, rpc.Errorf(rpc.CodeInternal, "posse.db is blocked")
	})
	srv.Handle("daemon.info", func(context.Context, json.RawMessage) (any, error) {
		return rpc.RemoteInfo{
			Protocol:   rpc.RemoteProtocol,
			InstanceID: "test-inst",
			Home:       home,
			// Pid 留 0 同时覆盖新客户端连接旧常驻进程时从 possed.pid 兜底或按 socket 消失判停
		}, nil
	})
	srv.Handle("daemon.stop", func(context.Context, json.RawMessage) (any, error) {
		time.AfterFunc(30*time.Millisecond, cancel)
		return map[string]bool{"stopping": true}, nil
	})

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	var out, errOut bytes.Buffer
	e := &env{home: home, socket: sock, out: &out, errOut: &errOut}
	if err := cmdDaemonStop(e, nil); err != nil {
		t.Fatalf("cmdDaemonStop failed: %v", err)
	}
	if statusCalled.Load() != 0 {
		t.Fatalf("expected daemon.status not to be called, called %d times", statusCalled.Load())
	}
	if !strings.Contains(out.String(), "daemon stopped") {
		t.Fatalf("unexpected output: %q", out.String())
	}
}

// TestProbeRunningDaemonPidFallback 验证 daemon.info 返回 pid 与无 pid 时读取 possed.pid 回退均正常。
func TestProbeRunningDaemonPidFallback(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "posse-probe-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := daemon.SocketPath(home)
	if err := os.WriteFile(filepath.Join(home, "possed.pid"), []byte(strconv.Itoa(43210)), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var reportedPid atomic.Int64
	srv := rpc.NewServer()
	srv.Handle("daemon.info", func(context.Context, json.RawMessage) (any, error) {
		return rpc.RemoteInfo{
			Protocol:   rpc.RemoteProtocol,
			InstanceID: "inst",
			Pid:        int(reportedPid.Load()),
			Home:       home,
		}, nil
	})
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	e := &env{home: home, socket: sock, out: &bytes.Buffer{}, errOut: &bytes.Buffer{}}

	// 1. 旧版 daemon.info 无 pid 字段时回退读取 possed.pid
	pid, gotHome, err := e.probeRunningDaemon()
	if err != nil || pid != 43210 || gotHome != home {
		t.Fatalf("fallback probe = (%d, %q, %v), want (43210, %q, nil)", pid, gotHome, err, home)
	}

	// 2. 新版 daemon.info 直接返回 pid 时优先采用实时 pid
	reportedPid.Store(54321)
	pid, gotHome, err = e.probeRunningDaemon()
	if err != nil || pid != 54321 || gotHome != home {
		t.Fatalf("direct probe = (%d, %q, %v), want (54321, %q, nil)", pid, gotHome, err, home)
	}
}
