package app

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"posse/internal/client"
	"posse/internal/rpc"
)

func startAppTestRPC(t *testing.T, srv *rpc.Server) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "posse-conc-")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		os.RemoveAll(dir)
		t.Fatal(err)
	}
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
		os.RemoveAll(dir)
	})
	return socket
}

func TestHostSessionConcurrentMultiClient(t *testing.T) {
	var mu sync.Mutex
	var nextEpoch uint64 = 1
	sessions := map[string]uint64{}
	var released []string

	srv := rpc.NewServer()
	srv.Handle("desktop.status", func(context.Context, json.RawMessage) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		return rpc.DesktopState{InstanceID: "inst-c", Epoch: 1, Concurrent: true}, nil
	})
	srv.Handle("desktop.take", func(_ context.Context, raw json.RawMessage) (any, error) {
		var req rpc.DesktopRequest
		if err := rpc.Decode(raw, &req); err != nil {
			return nil, err
		}
		if !req.Concurrent {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "expected concurrent take")
		}
		mu.Lock()
		defer mu.Unlock()
		nextEpoch++
		sessions[req.ClientID] = nextEpoch
		return rpc.DesktopState{
			InstanceID: "inst-c",
			Epoch:      nextEpoch,
			Owner:      req.ClientID,
			Label:      req.Label,
			Concurrent: true,
		}, nil
	})
	srv.Handle("desktop.heartbeat", func(_ context.Context, raw json.RawMessage) (any, error) {
		var id rpc.DesktopIdentity
		if err := rpc.Decode(raw, &id); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		ep, ok := sessions[id.ClientID]
		if !ok || ep != id.Epoch {
			return nil, rpc.Errorf(rpc.CodeReadOnly, "not held")
		}
		return rpc.DesktopState{InstanceID: "inst-c", Epoch: ep, Owner: id.ClientID, Concurrent: true}, nil
	})
	srv.Handle("desktop.release", func(_ context.Context, raw json.RawMessage) (any, error) {
		var id rpc.DesktopIdentity
		if err := rpc.Decode(raw, &id); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		delete(sessions, id.ClientID)
		released = append(released, id.ClientID)
		return rpc.DesktopState{InstanceID: "inst-c", Epoch: 1, Concurrent: true}, nil
	})
	socket := startAppTestRPC(t, srv)

	ctx := context.Background()
	localBase := &client.Client{Socket: socket}
	remoteBase := &client.Client{Socket: socket, Remote: true}

	hLocal := newHostSession(localHostID, "Mac mini")
	hRemote := newHostSession("office", "MacBook Pro")

	if err := hLocal.connect(ctx, localBase); err != nil {
		t.Fatalf("local connect: %v", err)
	}
	if err := hRemote.connectRemoteAt(ctx, remoteBase, hRemote.snapshot().Generation); err != nil {
		t.Fatalf("remote connect: %v", err)
	}
	if !hLocal.snapshot().Controlled || !hRemote.snapshot().Controlled {
		t.Fatalf("expected both local and remote controlled: local=%v remote=%v", hLocal.snapshot().Controlled, hRemote.snapshot().Controlled)
	}
	if err := hLocal.refresh(ctx); err != nil || !hLocal.snapshot().Controlled {
		t.Fatalf("local refresh: err=%v controlled=%v", err, hLocal.snapshot().Controlled)
	}
	if err := hRemote.refresh(ctx); err != nil || !hRemote.snapshot().Controlled {
		t.Fatalf("remote refresh: err=%v controlled=%v", err, hRemote.snapshot().Controlled)
	}

	// 断开本机后，远端心跳与控制仍正常保留
	lease := hLocal.detach()
	_ = lease.release(ctx)
	if err := hRemote.refresh(ctx); err != nil || !hRemote.snapshot().Controlled {
		t.Fatalf("remote should remain controlled after local release: err=%v controlled=%v", err, hRemote.snapshot().Controlled)
	}
	if len(released) != 1 || released[0] != hLocal.controllerID {
		t.Fatalf("released = %v, want [%s]", released, hLocal.controllerID)
	}
}

func TestProjectOrderServerAuthoritativeAndLocalMigration(t *testing.T) {
	// 1. 服务端已有 SortOrder 时，远端窗口直接采用服务端顺序，不被本地空 ProjectOrder 覆盖
	a := newHostApp(&client.Client{Remote: true}, "")
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"project.order.v1"}}
	a.state = uiState{ProjectOrder: []string{"p_a", "p_b", "p_c"}}
	ps := []project{
		{ID: "p_c", Name: "gamma", SortOrder: 1},
		{ID: "p_b", Name: "beta", SortOrder: 2},
		{ID: "p_a", Name: "alpha", SortOrder: 3},
	}
	a.apply(ps, nil)
	if len(a.projects) != 3 || a.projects[0].ID != "p_c" || a.projects[1].ID != "p_b" || a.projects[2].ID != "p_a" {
		t.Fatalf("server order was overridden: %+v", a.projects)
	}

	// 2. 本机旧 ui.json 有 ProjectOrder 且服务端 SortOrder 全为 0 时，一次性迁移到服务端
	var mu sync.Mutex
	var migrated []string
	done := make(chan struct{}, 1)
	srv := rpc.NewServer()
	srv.Handle("project.reorder", func(_ context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Projects []string `json:"projects"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		mu.Lock()
		migrated = p.Projects
		mu.Unlock()
		select {
		case done <- struct{}{}:
		default:
		}
		return []any{}, nil
	})
	socket := startAppTestRPC(t, srv)

	localApp := newHostApp(&client.Client{Socket: socket}, "")
	localApp.state = uiState{ProjectOrder: []string{"p_b", "p_a"}}
	localApp.mainUpdate = func(fn func()) { fn() }
	localApp.apply([]project{{ID: "p_a", Name: "alpha"}, {ID: "p_b", Name: "beta"}}, nil)
	<-done
	mu.Lock()
	got := append([]string(nil), migrated...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "p_b" || got[1] != "p_a" {
		t.Fatalf("migrated order = %v, want [p_b p_a]", got)
	}
	if !localApp.projectOrderMigrated {
		t.Fatal("expected projectOrderMigrated to be set")
	}
}

func TestCopyWindowPreferencesIncludesInterfaceSwitches(t *testing.T) {
	src := uiState{
		ProjectMetaHidden:   true,
		WorkspaceMetaHidden: true,
		FilesPanelShared:    true,
	}
	var dst uiState
	copyWindowPreferences(&dst, src)
	if !dst.ProjectMetaHidden || !dst.WorkspaceMetaHidden || !dst.FilesPanelShared {
		t.Fatalf("missing interface switches in copyWindowPreferences: %+v", dst)
	}
}

func TestTerminalSizeHeldDetectsOtherDesktop(t *testing.T) {
	h := newHostSession("office", "MacBook Pro")
	h.current = hostSnapshot{
		HostID:     "office",
		Connected:  true,
		Controlled: true,
		Client:     (&client.Client{Remote: true}).WithDesktop(rpc.DesktopIdentity{ClientID: "desk-mbp", InstanceID: "i", Epoch: 2}),
	}
	a := &app{host: h}

	// 另一台电脑占尺寸 -> 显示 desktop 占用与主机名
	kind, label, held := a.terminalSizeHeld(0, &terminalInfo{
		ID:             "t1",
		SizeOwnerKind:  "desktop",
		SizeOwnerID:    "desk-mini",
		SizeOwnerLabel: "Mac mini",
	})
	if !held || kind != "desktop" || label != "Mac mini" {
		t.Fatalf("other desktop: kind=%q label=%q held=%v", kind, label, held)
	}

	// 本端自己占尺寸 -> 不显示提示条
	_, _, heldSelf := a.terminalSizeHeld(0, &terminalInfo{
		ID:             "t1",
		SizeOwnerKind:  "desktop",
		SizeOwnerID:    "desk-mbp",
		SizeOwnerLabel: "MacBook Pro",
	})
	if heldSelf {
		t.Fatal("self size owner should not be reported as held")
	}

	// 只读查看态 -> 不显示尺寸收回提示条（隐藏写入口）
	h.current.Controlled = false
	if _, _, heldRO := a.terminalSizeHeld(0, &terminalInfo{
		ID:             "t1",
		SizeOwnerKind:  "desktop",
		SizeOwnerID:    "desk-mini",
		SizeOwnerLabel: "Mac mini",
	}); heldRO {
		t.Fatal("read-only viewer must not show size reclaim bar")
	}
}

func TestSupportsTargetFeatureSurvivesYieldOnSameInstance(t *testing.T) {
	h := newHostSession("office", "MacBook Pro")
	h.current = hostSnapshot{
		HostID:     "office",
		Generation: 2,
		Connected:  true,
		Controlled: true,
		Client:     (&client.Client{Remote: true}).WithDesktop(rpc.DesktopIdentity{ClientID: "desk-mbp", InstanceID: "inst-1", Epoch: 2}),
		Desktop:    rpc.DesktopState{InstanceID: "inst-1", Epoch: 2, Owner: "desk-mbp"},
	}
	h.generation = 2
	h.base = &client.Client{Remote: true}
	a := newHostApp(&client.Client{Remote: true}, "")
	a.host = h
	a.remoteInfo = &rpc.RemoteInfo{InstanceID: "inst-1", Features: []string{"project.order.v1", "terminal.pin.v1"}}
	a.remoteInfoGen = 2

	if !a.supportsProjectOrder() {
		t.Fatal("expected project.order.v1 supported before yield")
	}
	_ = h.yield(h.snapshot())
	if !a.supportsProjectOrder() || !a.supportsPin() {
		t.Fatal("expected remote features to remain valid after yield on same daemon instance")
	}
}

func TestProjectOrderSilentMigrationNoErrorOnUnknown(t *testing.T) {
	srv := rpc.NewServer()
	srv.Handle("project.reorder", func(context.Context, json.RawMessage) (any, error) {
		return nil, rpc.Errorf(rpc.CodeUnknown, "unknown method")
	})
	socket := startAppTestRPC(t, srv)

	a := newHostApp(&client.Client{Socket: socket}, "")
	a.daemon.Pid = 1001
	a.state = uiState{ProjectOrder: []string{"p_b", "p_a"}}

	a.apply([]project{{ID: "p_a", Name: "alpha"}, {ID: "p_b", Name: "beta"}}, nil)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if !a.useServerProjectOrder() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if a.err != "" {
		t.Fatalf("silent migration on old daemon must not set a.err, got %q", a.err)
	}
	if a.useServerProjectOrder() {
		t.Fatal("expected fallback to local project order for old daemon pid=1001")
	}
	// daemon 升级重启换了 PID 后自动恢复服务端排序能力
	a.daemon.Pid = 2002
	if !a.useServerProjectOrder() {
		t.Fatal("expected server project order re-enabled after daemon restart")
	}
}
