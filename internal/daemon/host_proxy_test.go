package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/remote"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestHostCallProxyAllowlistSecurityAndReuse(t *testing.T) {
	d, w := newTestDaemon(t)
	ctx := context.Background()

	// 在 hosts.json 中登记一台远端主机
	savedHost, err := remote.Put(d.cfg.Home, remote.Host{
		Name:   "Studio",
		Target: "studio.local",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 启动一个模拟远端 daemon socket，只接受 desktop.take / desktop.release / desktop.call
	remDir, err := os.MkdirTemp("/tmp", "posse-rem-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(remDir) })
	remSock := filepath.Join(remDir, "possed.sock")
	ln, err := net.Listen("unix", remSock)
	if err != nil {
		t.Fatal(err)
	}
	rctx, rcancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		rcancel()
		ln.Close()
		d.hostProxy.Close()
	})

	var connectCount atomic.Int32
	var seenSeqs []uint64
	var sawCallerInRemote atomic.Bool
	srv := rpc.NewServer()
	srv.Handle("desktop.take", func(_ context.Context, raw json.RawMessage) (any, error) {
		var req rpc.DesktopRequest
		_ = json.Unmarshal(raw, &req)
		if !req.Concurrent {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "expected Concurrent=true")
		}
		return rpc.DesktopState{InstanceID: "rem_inst_1", Epoch: 7, Owner: req.ClientID, Concurrent: true}, nil
	})
	srv.Handle("desktop.release", func(_ context.Context, _ json.RawMessage) (any, error) {
		return map[string]bool{"released": true}, nil
	})
	srv.Handle("desktop.call", func(_ context.Context, raw json.RawMessage) (any, error) {
		var dc rpc.DesktopCall
		_ = json.Unmarshal(raw, &dc)
		if dc.Sequence > 0 {
			seenSeqs = append(seenSeqs, dc.Sequence)
		}
		var pm map[string]any
		if len(dc.Params) > 0 {
			_ = json.Unmarshal(dc.Params, &pm)
			if _, has := pm["caller"]; has {
				sawCallerInRemote.Store(true)
			}
		}
		switch dc.Method {
		case "daemon.status":
			return map[string]any{"version": "0.1.96", "home": "/remote/home", "terminals": 2}, nil
		case "history.search":
			return map[string]any{"hits": []any{}}, nil
		case "terminal.rename":
			return map[string]any{"id": pm["terminal"], "name": pm["name"]}, nil
		case "terminal.close":
			return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "remote write outcome unknown")
		default:
			return nil, rpc.Errorf(rpc.CodeUnknown, "method %q is not available through the desktop connection", dc.Method)
		}
	})
	go srv.Serve(rctx, ln)

	d.hostProxy.connectFn = func(_ context.Context, h remote.Host, _ remote.Options) (*remote.Session, error) {
		connectCount.Add(1)
		return &remote.Session{
			Host:   h,
			Socket: remSock,
			Info: rpc.RemoteInfo{
				InstanceID:   "rem_inst_1",
				Capabilities: []string{"rpc.v1", "desktop.control.v1"},
				Features:     []string{"desktop.concurrent.v1"},
			},
		}, nil
	}

	// 1. 只读方法放行，并复用连接（连续两次只建连一次）
	for i := 0; i < 2; i++ {
		raw, _ := json.Marshal(map[string]any{
			"host":   savedHost.Name,
			"method": "daemon.status",
			"params": map[string]any{"caller": "t_local_leak"},
		})
		res, err := d.hostCall(ctx, raw)
		if err != nil {
			t.Fatalf("hostCall daemon.status #%d: %v", i, err)
		}
		if len(res.(json.RawMessage)) == 0 {
			t.Fatal("empty daemon.status result")
		}
	}
	if connectCount.Load() != 1 {
		t.Fatalf("expected connection pool reuse (connectCount=1), got %d", connectCount.Load())
	}
	if sawCallerInRemote.Load() {
		t.Fatal("local caller field leaked into remote desktop.call params")
	}

	// 2. 非白名单及敏感/本机方法返回 method_not_remote
	for _, blocked := range []string{"discussion.post", "bot.save", "mobile.pair", "workspace.current", "wol.relay", "desk.watch.display"} {
		raw, _ := json.Marshal(map[string]any{"host": savedHost.Name, "method": blocked})
		_, err := d.hostCall(ctx, raw)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeMethodNotRemote {
			t.Fatalf("blocked method %q = %v, want method_not_remote", blocked, err)
		}
	}

	// 3. 只读终端子进程发起远端写操作在本机即被拒绝
	roRes, err := d.roleSave(ctx, roleStage1JSON(t, roleSaveParams{
		Name:       "RO Remote Guard",
		Agent:      "claude",
		Permission: store.BotPermReadOnly,
	}))
	if err != nil {
		t.Fatal(err)
	}
	roRole := roRes.(roleSaveResult).Bot
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{BotID: roRole.ID})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	writeRaw, _ := json.Marshal(map[string]any{
		"host":   savedHost.Name,
		"method": "terminal.rename",
		"params": map[string]any{"terminal": "t_rem", "name": "Renamed"},
	})
	_, err = d.hostCall(rpc.WithPeerPID(ctx, s.Pid()), writeRaw)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("readonly peer remote write = %v, want permission_denied", err)
	}

	// 4. 普通调用者发起远端写操作成功，并携带单调递增 Sequence
	if _, err := d.hostCall(ctx, writeRaw); err != nil {
		t.Fatalf("human remote write failed: %v", err)
	}
	if len(seenSeqs) != 1 || seenSeqs[0] != 1 {
		t.Fatalf("expected sequence [1], got %v", seenSeqs)
	}

	// 5. 写操作遇到 outcome_unknown 原样返回，不重试
	unkRaw, _ := json.Marshal(map[string]any{
		"host":   savedHost.Name,
		"method": "terminal.close",
		"params": map[string]any{"terminal": "t_rem"},
	})
	_, err = d.hostCall(ctx, unkRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodeOutcomeUnknown {
		t.Fatalf("expected outcome_unknown, got %v", err)
	}
	if len(seenSeqs) != 2 {
		t.Fatalf("outcome_unknown must not auto-retry (seenSeqs=%v)", seenSeqs)
	}

	// 6. history.* 跨机调用必须遵守本机 authorizeTerminalHistoryAccess 门禁，且独立角色终端（非只读）不得跨机读写历史或执行远端写操作
	askRoleRes, err := d.roleSave(ctx, roleStage1JSON(t, roleSaveParams{
		Name:       "Ask Role Remote Guard",
		Agent:      "claude",
		Permission: store.BotPermAsk,
	}))
	if err != nil {
		t.Fatal(err)
	}
	askRole := askRoleRes.(roleSaveResult).Bot
	d.handoff.startMu.RLock()
	roleSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{BotID: askRole.ID})
	personalSess, err2 := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil || err2 != nil {
		t.Fatalf("launch terminals: %v / %v", err, err2)
	}
	t.Cleanup(func() { d.closeSessions([]*session{roleSess, personalSess}, time.Second) })

	histRemoteRaw, _ := json.Marshal(map[string]any{
		"host":   savedHost.Name,
		"method": "history.search",
		"params": map[string]any{"query": "secret"},
	})
	// HistoryRecall 默认关闭时，个人终端经 --host 读取远端 history.* 须被拦截
	_, err = d.hostCall(rpc.WithPeerPID(ctx, personalSess.Pid()), histRemoteRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("personal peer remote history.search with recall off = %v, want permission_denied", err)
	}
	// 开启 HistoryRecall 后，个人终端可调远端只读 history.search，但独立角色终端仍不得调远端 history.* 或远端写接口
	if err := agent.SetHistoryRecall(d.cfg.Home, true); err != nil {
		t.Fatal(err)
	}
	if _, err := d.hostCall(rpc.WithPeerPID(ctx, personalSess.Pid()), histRemoteRaw); err != nil {
		t.Fatalf("personal peer remote history.search with recall on failed: %v", err)
	}
	_, err = d.hostCall(rpc.WithPeerPID(ctx, roleSess.Pid()), histRemoteRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("role peer remote history.search = %v, want permission_denied", err)
	}
	_, err = d.hostCall(rpc.WithPeerPID(ctx, roleSess.Pid()), writeRaw)
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("role peer remote write = %v, want permission_denied", err)
	}
}
