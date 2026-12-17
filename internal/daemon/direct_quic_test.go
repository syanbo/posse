package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"posse/internal/desk"
	"posse/internal/mobile"
	"posse/internal/mquic"
	"posse/internal/remote"
	"posse/internal/rpc"
)

func TestDirectQUICEndToEndAndMethodWhitelist(t *testing.T) {
	home := t.TempDir()
	d := &Daemon{cfg: Config{Home: home}}
	d.initDirectQUIC()

	srv := rpc.NewServer()
	d.registerRemote(srv)
	d.registerDesktop(srv)
	d.registerDirect(srv)
	srv.Handle("daemon.stop", func(context.Context, json.RawMessage) (any, error) {
		return map[string]bool{"stopping": true}, nil
	})
	srv.Handle("daemon.handoff", func(context.Context, json.RawMessage) (any, error) {
		return map[string]bool{"ok": true}, nil
	})
	srv.Handle("desk.excludeWindows", d.deskSetExcludeWindows)
	srv.HandleStream("desk.subscribe", d.deskSubscribe)
	srv.HandleStream("desk.watch.open", d.deskWatchOpen)
	srv.HandleStream("terminal.attach", d.terminalAttach)
	d.rpcSrv = srv

	// 申请空闲端口，避免与宿主机正在运行的日常 Posse（6788）冲突。
	probeLN, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := probeLN.Addr().(*net.TCPAddr).Port
	probeLN.Close()

	// 未配对任何手机且未配对桌面端时，Start() 不开启监听；添加桌面配对后自动拉起共享端口监听。
	m, err := mobile.New(home, mobileHost{d}, freePort)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	m.SetQUIC(mobile.QUICOptions{
		DesktopCert:      d.directCert(),
		AllowDesktopPeer: d.directAllowPeer,
		HasDesktopPeers:  d.directHasPeers,
		OnDesktopConn:    d.serveDesktopQUIC,
	})
	d.mobile = m
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	if port := m.QUICPort(); port != 0 {
		t.Fatalf("expected QUIC listener idle with no peers, got port %d", port)
	}

	// 无本机 PeerPID 时 direct.peer.add 必须 Fail-Closed 拒绝
	clientID, err := mquic.NewDesktopIdentity()
	if err != nil {
		t.Fatal(err)
	}
	addParams, _ := json.Marshal(map[string]any{
		"fingerprint": clientID.Fingerprint,
		"label":       "Client Mac",
	})
	if _, err := d.directPeerAddRPC(context.Background(), addParams); err == nil {
		t.Fatal("expected direct.peer.add without PeerPID to fail closed")
	}

	// 本机合法 PeerPID 添加配对节点并自动开启共享端口监听
	localCtx := rpc.WithPeerPID(context.Background(), os.Getpid())
	if _, err := d.directPeerAddRPC(localCtx, addParams); err != nil {
		t.Fatalf("direct.peer.add: %v", err)
	}
	port := m.QUICPort()
	if port == 0 {
		t.Fatal("expected QUIC listener started after direct.peer.add")
	}
	serverFP := d.direct.id.Fingerprint
	addr := fmt.Sprintf("127.0.0.1:%d", port)

	// 1. 未授权客户端即使持有正确服务端指纹也必须被 mTLS 拒绝
	unauthID, err := mquic.NewDesktopIdentity()
	if err != nil {
		t.Fatal(err)
	}
	unauthHost := remote.Host{
		ID:              "h_unauth",
		Name:            "Unauth",
		Transport:       remote.TransportDirect,
		PeerFingerprint: serverFP,
		DirectAddr:      addr,
	}
	unauthCtx, unauthCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer unauthCancel()
	if sess, err := remote.Connect(unauthCtx, unauthHost, remote.Options{DirectIdentity: unauthID}); err == nil {
		sess.Close()
		t.Fatal("expected unauthorized direct QUIC client to be rejected")
	}

	// 2. 已授权客户端经 remote.Connect 自动分派到 ConnectDirect，完成 daemon.info 握手
	authHost := remote.Host{
		ID:              "h_direct",
		Name:            "Direct Mac",
		Transport:       remote.TransportDirect,
		PeerFingerprint: serverFP,
		DirectAddr:      addr,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sess, err := remote.Connect(ctx, authHost, remote.Options{DirectIdentity: clientID})
	if err != nil {
		t.Fatalf("remote.Connect(direct): %v", err)
	}
	t.Cleanup(sess.Close)
	if sess.Info.InstanceID != d.instanceID {
		t.Fatalf("handshake instanceId = %q, want %q", sess.Info.InstanceID, d.instanceID)
	}

	// 3. MF-v2-1：严禁直连流绕过顶层白名单调用危险或本机专属方法
	blockedCalls := []string{"daemon.stop", "daemon.handoff", "desk.excludeWindows", "direct.peer.add", "direct.peer.rm", "direct.peer.list"}
	for _, method := range blockedCalls {
		err := rpc.Call(ctx, sess.Socket, method, map[string]any{}, nil)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("method %q over direct QUIC = %v, want rpc.CodePermissionDenied", method, err)
		}
	}
	if conn, _, err := rpc.Open(ctx, sess.Socket, "desk.subscribe", nil, nil); err == nil {
		conn.Close()
		t.Fatal("expected desk.subscribe over direct QUIC to be rejected")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
			t.Fatalf("desk.subscribe err = %v, want CodePermissionDenied", err)
		}
	}
	// MF-2A-1：免 SSH 直连流调用 terminal.attach 时缺少 DesktopIdentity 必须返回 CodeReadOnly（严禁走旧版裸控回退）
	if conn, _, err := rpc.Open(ctx, sess.Socket, "terminal.attach", terminalAttachParams{Terminal: "t_missing", Cols: 80, Rows: 24}, nil); err == nil {
		conn.Close()
		t.Fatal("expected terminal.attach without desktop identity over direct QUIC to be rejected")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeReadOnly {
			t.Fatalf("terminal.attach without desktop err = %v, want CodeReadOnly", err)
		}
	}

	// 4. 合法并发多流：申请 Concurrent 桌面租约，并发 20 次 desktop.call("direct.identity") 零队头阻塞
	var st rpc.DesktopState
	if err := rpc.Call(ctx, sess.Socket, "desktop.take", rpc.DesktopRequest{
		InstanceID: d.instanceID,
		ClientID:   "client-direct-1",
		Label:      "Client Mac",
		Concurrent: true,
	}, &st); err != nil {
		t.Fatalf("desktop.take: %v", err)
	}
	ident := st.Identity("client-direct-1")

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var info DirectIdentityInfo
			if err := rpc.Call(ctx, sess.Socket, "desktop.call", rpc.DesktopCall{
				Desktop: ident,
				Method:  "direct.identity",
			}, &info); err != nil {
				errs <- err
				return
			}
			if info.Fingerprint != serverFP || info.Port != port {
				errs <- fmt.Errorf("unexpected direct.identity: %+v", info)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatalf("concurrent direct desktop.call failed: %v", e)
	}

	// 5. NH-4 反向控制防环：若本机正在观看对端指纹，仅拦截 desk.watch.open，允许 allowLoop=true 显式确认，
	// 且不阻碍工作台 desktop.call 双向并发访问。
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})
	if err := d.deskSetOutgoingWatch(clientID.Fingerprint, true); err != nil {
		t.Fatal(err)
	}
	// 工作台 RPC 照常可用
	if err := rpc.Call(ctx, sess.Socket, "desktop.call", rpc.DesktopCall{
		Desktop: ident,
		Method:  "daemon.info",
	}, nil); err != nil {
		t.Fatalf("workbench call blocked by outgoing watch: %v", err)
	}
	// desk.watch.open 命中反向防环返回 desk_loop
	watchParams := map[string]any{
		"desktop": ident,
		"width":   1280,
		"height":  720,
	}
	if c, _, err := rpc.Open(ctx, sess.Socket, "desk.watch.open", watchParams, nil); err == nil {
		c.Close()
		t.Fatal("expected reverse desk.watch.open to be rejected with desk_loop")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "desk_loop" {
			t.Fatalf("reverse desk.watch.open err = %v, want code desk_loop", err)
		}
	}
	// 显式 allowLoop: true 放行
	watchParams["allowLoop"] = true
	var ready deskWatchReadyEvent
	wc, _, err := rpc.Open(ctx, sess.Socket, "desk.watch.open", watchParams, &ready)
	if err != nil {
		t.Fatalf("desk.watch.open with allowLoop=true failed: %v", err)
	}
	if ready.WatchID == "" || ready.Port == 0 {
		t.Fatalf("unexpected ready event: %+v", ready)
	}
	_ = wc.Close()
	_ = d.deskSetOutgoingWatch(clientID.Fingerprint, false)

	// 6. 吊销配对节点后立即断开既有直连会话并阻止重连
	rmParams, _ := json.Marshal(map[string]any{"fingerprint": clientID.Fingerprint})
	if _, err := d.directPeerRmRPC(localCtx, rmParams); err != nil {
		t.Fatalf("direct.peer.rm: %v", err)
	}
	select {
	case <-sess.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("expected active direct session to close immediately after direct.peer.rm")
	}
	reconnCtx, reconnCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer reconnCancel()
	if s2, err := remote.Connect(reconnCtx, authHost, remote.Options{DirectIdentity: clientID}); err == nil {
		s2.Close()
		t.Fatal("expected revoked peer reconnect to fail")
	}

	// 7. SF-2A-4：direct.listen.set 开启态持久化到 desktop-peers.json，重启后仍保持可监听
	onRaw, _ := json.Marshal(map[string]any{"enabled": true})
	if _, err := d.directListenSetRPC(localCtx, onRaw); err != nil {
		t.Fatalf("direct.listen.set: %v", err)
	}
	dReload := &Daemon{cfg: Config{Home: home}}
	dReload.initDirectQUIC()
	if !dReload.directHasPeers() {
		t.Fatal("expected persisted listenEnabled=true to survive daemon reload")
	}
}

func TestDeskReverseLoopSelfInstance(t *testing.T) {
	d := &Daemon{instanceID: "inst-self"}
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	d.desktop.mu.Lock()
	d.desktop.initLocked()
	d.desktop.owner = "cli-1"
	d.desktop.expires = time.Now().Add(time.Minute)
	ep := d.desktop.epoch
	d.desktop.mu.Unlock()

	raw, _ := json.Marshal(deskWatchOpenParams{
		Desktop:          &rpc.DesktopIdentity{ClientID: "cli-1", InstanceID: "inst-self", Epoch: ep},
		Width:            1280,
		Height:           720,
		CallerInstanceID: "inst-self",
	})
	err := d.deskWatchOpen(context.Background(), raw, c1, bufio.NewReader(c1))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "desk_loop" {
		t.Fatalf("self-loop deskWatchOpen err = %v, want desk_loop", err)
	}
}

func TestDirectTSUDPProxyGuards(t *testing.T) {
	d := &Daemon{}
	c1, c2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()

	// 非本机上下文（缺少 PeerPID）必须被拦截
	rawValid, _ := json.Marshal(map[string]any{"target": "100.64.0.10:6788"})
	err := d.directTSUDPRPC(context.Background(), rawValid, c1, bufio.NewReader(c1))
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != rpc.CodePermissionDenied {
		t.Fatalf("non-local direct.ts.udp err = %v, want permission_denied", err)
	}

	localCtx := rpc.WithPeerPID(context.Background(), os.Getpid())
	// 非 Tailscale CGNAT 地址必须拒绝，防止被滥用为任意 UDP 转发器
	for _, badTarget := range []string{"192.168.1.5:6788", "127.0.0.1:6788", "8.8.8.8:53", "100.64.0.10:0", "invalid"} {
		rawBad, _ := json.Marshal(map[string]any{"target": badTarget})
		err := d.directTSUDPRPC(localCtx, rawBad, c1, bufio.NewReader(c1))
		if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("target %q err = %v, want bad_request", badTarget, err)
		}
	}

	// 内置 tslink 未启动时返回 CodeNotFound，供调用方回退 OS UDP
	err = d.directTSUDPRPC(localCtx, rawValid, c1, bufio.NewReader(c1))
	if !errors.As(err, &re) || re.Code != rpc.CodeNotFound {
		t.Fatalf("tslink stopped err = %v, want not_found", err)
	}
}
