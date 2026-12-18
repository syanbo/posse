package androidthrottle

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestProfileNormalizeAndPresets(t *testing.T) {
	p, err := (Profile{Preset: "3g", Upstream: "http://127.0.0.1:8888/"}).Normalize()
	if err != nil {
		t.Fatalf("Normalize(3g): %v", err)
	}
	if p.Preset != Preset3G || p.DownKBps != 100 || p.UpKBps != 50 || p.LatencyMs != 250 || p.Upstream != "127.0.0.1:8888" {
		t.Fatalf("unexpected 3g profile: %+v", p)
	}

	if _, err := (Profile{Preset: "bogus"}).Normalize(); err == nil {
		t.Fatalf("expected error for unknown preset")
	}
	if _, err := (Profile{Preset: PresetCustom, DownKBps: 100, Upstream: "badhost"}).Normalize(); err == nil {
		t.Fatalf("expected error for invalid upstream proxy")
	}
	// 单独传 upstream 时应归为 custom，不可误判为 off
	upOnly, err := (Profile{Upstream: "127.0.0.1:8888"}).Normalize()
	if err != nil {
		t.Fatalf("Normalize(upstream only): %v", err)
	}
	if upOnly.Preset != PresetCustom || upOnly.Upstream != "127.0.0.1:8888" {
		t.Fatalf("expected custom profile for upstream-only, got %+v", upOnly)
	}
}

func TestProxyServerHTTPThrottlingAndConnectTunnel(t *testing.T) {
	// 1. 构造 32 KB 测试 HTTP 响应，验证 64 KB/s + 60ms 延迟下限速生效
	payload := bytes.Repeat([]byte("A"), 32*1024)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	srv, err := NewProxyServer(Profile{
		Preset:    PresetCustom,
		DownKBps:  64,
		LatencyMs: 60,
	})
	if err != nil {
		t.Fatalf("NewProxyServer: %v", err)
	}
	defer srv.Close()

	proxyURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", srv.Port()))
	cli := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}

	start := time.Now()
	resp, err := cli.Get(upstream.URL)
	if err != nil {
		t.Fatalf("GET via throttle proxy: %v", err)
	}
	got, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	elapsed := time.Since(start)
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch: got %d bytes, want %d", len(got), len(payload))
	}
	// 32 KB @ 64 KB/s (burst ~9.6KB) + 60ms latency ≈ 350ms+
	if elapsed < 250*time.Millisecond {
		t.Fatalf("expected throttled HTTP transfer >= 250ms, got %v", elapsed)
	}

	// 2. 验证 CONNECT 隧道转发（HTTPS/WebSocket 路径）
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	go func() {
		c, err := echoLn.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = io.Copy(c, c)
	}()

	// 热更新为高速无延迟，验证即时生效
	if err := srv.SetProfile(Profile{Preset: PresetCustom, DownKBps: 10000, UpKBps: 10000}); err != nil {
		t.Fatalf("SetProfile: %v", err)
	}
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", srv.Port()), 2*time.Second)
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", echoLn.Addr().String(), echoLn.Addr().String())
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	if err != nil || !strings.Contains(line, "200") {
		t.Fatalf("CONNECT response failed: line=%q err=%v", line, err)
	}
	for {
		hdr, err := br.ReadString('\n')
		if err != nil || hdr == "\r\n" {
			break
		}
	}
	if _, err := conn.Write([]byte("ping-tunnel")); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, len("ping-tunnel"))
	if _, err := io.ReadFull(br, reply); err != nil {
		t.Fatalf("read tunnel echo: %v", err)
	}
	if string(reply) != "ping-tunnel" {
		t.Fatalf("unexpected tunnel echo %q", string(reply))
	}
}

func TestProxyServerDropAndOffline(t *testing.T) {
	srv, err := NewProxyServer(Profile{Preset: PresetCustom, DropPct: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	proxyURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", srv.Port()))
	cli := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   time.Second,
	}
	if _, err := cli.Get("http://127.0.0.1:1/test"); err == nil {
		t.Fatalf("expected 100%% drop to fail request")
	}

	// 切换为断网黑洞模式，客户端在超时内无响应
	if err := srv.SetProfile(Profile{Preset: PresetOffline, Offline: true}); err != nil {
		t.Fatal(err)
	}
	cli.Timeout = 150 * time.Millisecond
	start := time.Now()
	_, err = cli.Get("http://127.0.0.1:1/test")
	if err == nil || time.Since(start) < 100*time.Millisecond {
		t.Fatalf("expected offline blackhole to stall until client timeout, err=%v elapsed=%v", err, time.Since(start))
	}
}

type fakeBridge struct {
	mu        sync.Mutex
	proxyVal  string
	reverses  map[string]string
	commands  []string
	onCommand func(ctx context.Context, args []string)
}

func (b *fakeBridge) DeviceCommand(ctx context.Context, _ string, args ...string) (string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if b.onCommand != nil {
		b.onCommand(ctx, args)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	cmd := strings.Join(args, " ")
	b.commands = append(b.commands, cmd)
	if len(args) >= 5 && args[0] == "shell" && args[1] == "settings" && args[2] == "get" && args[3] == "global" && args[4] == "http_proxy" {
		if b.proxyVal == "" {
			return "null\n", nil
		}
		return b.proxyVal + "\n", nil
	}
	if len(args) >= 6 && args[0] == "shell" && args[1] == "settings" && args[2] == "put" && args[3] == "global" && args[4] == "http_proxy" {
		val := evalADBShellValue(ctx, args[5])
		if val == ":0" {
			b.proxyVal = ""
		} else {
			b.proxyVal = val
		}
		return "", nil
	}
	if len(args) >= 3 && args[0] == "reverse" {
		if b.reverses == nil {
			b.reverses = map[string]string{}
		}
		if args[1] == "--remove" {
			delete(b.reverses, args[2])
		} else {
			b.reverses[args[1]] = args[2]
		}
		return "", nil
	}
	return "", nil
}

type fakeBackupStore struct {
	mu   sync.Mutex
	data map[string]Backup
}

func (s *fakeBackupStore) SaveThrottleBackup(id string, bk Backup) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.data == nil {
		s.data = map[string]Backup{}
	}
	s.data[id] = bk
	return nil
}

func (s *fakeBackupStore) GetThrottleBackup(id string) (Backup, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	bk, ok := s.data[id]
	return bk, ok
}

func (s *fakeBackupStore) ClearThrottleBackup(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, id)
	return nil
}

func TestManagerLifecycleAndCrashReconcile(t *testing.T) {
	bridge := &fakeBridge{proxyVal: "10.0.0.2:8888"}
	store := &fakeBackupStore{}
	mgr := NewManager(store)

	// 1. 开启 3G 弱网：验证保存了原有代理 10.0.0.2:8888、建立 reverse、切换手机代理
	st, err := mgr.Apply(context.Background(), bridge, "SER1", "hw-1", Profile{Preset: Preset3G}, false)
	if err != nil {
		t.Fatalf("Apply 3G: %v", err)
	}
	if !st.Active || st.Preset != Preset3G || st.Port <= 0 {
		t.Fatalf("unexpected status: %+v", st)
	}
	if bridge.proxyVal != fmt.Sprintf("127.0.0.1:%d", st.Port) {
		t.Fatalf("device proxy not set to throttle port: got %q", bridge.proxyVal)
	}
	bk, ok := store.GetThrottleBackup("hw-1")
	if !ok || bk.PrevProxy != "10.0.0.2:8888" || bk.Port != st.Port {
		t.Fatalf("unexpected backup: ok=%v bk=%+v", ok, bk)
	}

	// 2. 热更新到 2G：不重建端口、保持原备份
	st2, err := mgr.Apply(context.Background(), bridge, "SER1", "hw-1", Profile{Preset: Preset2G}, false)
	if err != nil {
		t.Fatalf("Apply 2G: %v", err)
	}
	if st2.Port != st.Port || st2.Preset != Preset2G || st2.DownKBps != 32 {
		t.Fatalf("hot update failed: %+v", st2)
	}

	// 3. 关闭弱网：恢复原有代理 10.0.0.2:8888 并清理 reverse 与备份
	if err := mgr.Stop(context.Background(), bridge, "SER1", false); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if bridge.proxyVal != "10.0.0.2:8888" {
		t.Fatalf("expected prev proxy restored, got %q", bridge.proxyVal)
	}
	if _, ok := store.GetThrottleBackup("hw-1"); ok {
		t.Fatalf("expected backup cleared after clean stop")
	}

	// 4. 模拟异常崩溃后重连：手机仍残留 127.0.0.1:43210，ReconcileDevice 自动还原原代理
	bridge.proxyVal = "127.0.0.1:43210"
	_ = store.SaveThrottleBackup("hw-1", Backup{Port: 43210, PrevProxy: "10.0.0.2:8888"})
	mgr.ReconcileDevice(context.Background(), bridge, "SER1", "hw-1")
	if bridge.proxyVal != "10.0.0.2:8888" {
		t.Fatalf("expected ReconcileDevice to restore prev proxy, got %q", bridge.proxyVal)
	}
	if _, ok := store.GetThrottleBackup("hw-1"); ok {
		t.Fatalf("expected backup cleared after reconcile")
	}
}

func TestTokenBucketAccuracySingleAndConcurrent(t *testing.T) {
	// 单连接 48 KB @ 64 KB/s（burst ≈ 9.6 KB -> 需约 600ms）；若旧实现双倍超速仅需 ~300ms
	payload := bytes.Repeat([]byte("X"), 48*1024)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(payload)))
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	srv, err := NewProxyServer(Profile{Preset: PresetCustom, DownKBps: 64})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	proxyURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", srv.Port()))
	cli := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}

	start := time.Now()
	resp, err := cli.Get(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || len(got) != len(payload) {
		t.Fatalf("single conn read failed: len=%d err=%v", len(got), err)
	}
	singleElapsed := time.Since(start)
	if singleElapsed < 480*time.Millisecond {
		t.Fatalf("single conn rate inflated: 48KB @ 64KB/s took only %v", singleElapsed)
	}

	// 4 并发连接各下 16 KB（共 64 KB @ 64 KB/s，总耗时应约 850ms+，不会因并发膨胀）
	chunk16 := bytes.Repeat([]byte("Y"), 16*1024)
	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(chunk16)))
		_, _ = w.Write(chunk16)
	}))
	defer up2.Close()

	srv2, err := NewProxyServer(Profile{Preset: PresetCustom, DownKBps: 64})
	if err != nil {
		t.Fatal(err)
	}
	defer srv2.Close()

	proxyURL2, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", srv2.Port()))
	cli2 := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL2), MaxConnsPerHost: 8},
		Timeout:   5 * time.Second,
	}

	start2 := time.Now()
	var wg sync.WaitGroup
	errCh := make(chan error, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := cli2.Get(up2.URL)
			if err != nil {
				errCh <- err
				return
			}
			b, rerr := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if rerr != nil || len(b) != len(chunk16) {
				errCh <- fmt.Errorf("got %d bytes, err=%v", len(b), rerr)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	multiElapsed := time.Since(start2)
	if multiElapsed < 700*time.Millisecond {
		t.Fatalf("concurrent rate inflated: 4x16KB @ 64KB/s took only %v", multiElapsed)
	}
}

func TestProxyServerUpstreamConnectHalfCloseAndHTTP502Close(t *testing.T) {
	// 1. 模拟上游 HTTP CONNECT 代理，验证客户端半关闭写端后隧道能干净收尾且 ActiveConns 归零
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				data, _ := io.ReadAll(conn)
				_, _ = conn.Write(data)
			}(c)
		}
	}()

	upProxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upProxyLn.Close()
	go func() {
		for {
			c, err := upProxyLn.Accept()
			if err != nil {
				return
			}
			go func(client net.Conn) {
				defer client.Close()
				br := bufio.NewReader(client)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				dst, err := net.DialTimeout("tcp", req.Host, 2*time.Second)
				if err != nil {
					return
				}
				defer dst.Close()
				_, _ = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					_, _ = io.Copy(dst, br)
					if tc, ok := dst.(*net.TCPConn); ok {
						_ = tc.CloseWrite()
					}
				}()
				go func() {
					defer wg.Done()
					_, _ = io.Copy(client, dst)
					if tc, ok := client.(*net.TCPConn); ok {
						_ = tc.CloseWrite()
					}
				}()
				wg.Wait()
			}(c)
		}
	}()

	srv, err := NewProxyServer(Profile{Upstream: upProxyLn.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", srv.Port()), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", echoLn.Addr().String(), echoLn.Addr().String())
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("upstream CONNECT failed: resp=%v err=%v", resp, err)
	}
	_, _ = conn.Write([]byte("half-close-payload"))
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	got, err := io.ReadAll(br)
	_ = conn.Close()
	if err != nil || string(got) != "half-close-payload" {
		t.Fatalf("expected echoed half-close payload, got %q err=%v", string(got), err)
	}
	deadline := time.Now().Add(time.Second)
	for srv.Status().ActiveConns != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := srv.Status().ActiveConns; got != 0 {
		t.Fatalf("expected ActiveConns == 0 after half-close, got %d", got)
	}

	// 2. HTTP Keep-Alive POST 命中 502 后必须关闭连接，不能把未读 Body 当成下一条请求继续解析
	srvDirect, err := NewProxyServer(Profile{Preset: PresetCustom, DownKBps: 1000})
	if err != nil {
		t.Fatal(err)
	}
	defer srvDirect.Close()

	rawConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", srvDirect.Port()), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close()
	_, _ = io.WriteString(rawConn, "POST http://127.0.0.1:1/unreachable HTTP/1.1\r\nHost: 127.0.0.1:1\r\nContent-Length: 10\r\n\r\n0123456789")
	_ = rawConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	rawBr := bufio.NewReader(rawConn)
	r502, err := http.ReadResponse(rawBr, nil)
	if err != nil {
		t.Fatalf("expected 502 response, got err=%v", err)
	}
	_ = r502.Body.Close()
	if r502.StatusCode != http.StatusBadGateway || !r502.Close {
		t.Fatalf("expected 502 with Connection: close, got status=%d close=%v", r502.StatusCode, r502.Close)
	}
	if _, err := rawBr.ReadByte(); err == nil {
		t.Fatalf("expected proxy to close connection after 502")
	}
}

func TestManagerApplyReconcileMutexAndCanceledStopRestore(t *testing.T) {
	// 1. Apply 执行 adb reverse 期间并发触发 ReconcileDevice，必须串行互斥，不能误删备份或撤销刚设置的代理
	inReverse := make(chan struct{})
	releaseReverse := make(chan struct{})
	bridge := &fakeBridge{
		proxyVal: "10.0.0.9:8888",
		onCommand: func(_ context.Context, args []string) {
			if len(args) >= 2 && args[0] == "reverse" && args[1] != "--remove" {
				select {
				case <-inReverse:
				default:
					close(inReverse)
				}
				<-releaseReverse
			}
		},
	}
	store := &fakeBackupStore{}
	mgr := NewManager(store)

	applyDone := make(chan struct{})
	var applied Status
	var applyErr error
	go func() {
		defer close(applyDone)
		applied, applyErr = mgr.Apply(context.Background(), bridge, "SER-RACE", "hw-race", Profile{Preset: Preset3G}, false)
	}()

	<-inReverse
	reconcileDone := make(chan struct{})
	go func() {
		defer close(reconcileDone)
		mgr.ReconcileDevice(context.Background(), bridge, "SER-RACE", "hw-race")
	}()
	// 给 ReconcileDevice 一点时间确保已阻塞在 opMu 上，随后放行 Apply
	time.Sleep(30 * time.Millisecond)
	close(releaseReverse)
	<-applyDone
	<-reconcileDone

	if applyErr != nil || !applied.Active {
		t.Fatalf("Apply failed: status=%+v err=%v", applied, applyErr)
	}
	if got := bridge.proxyVal; got != fmt.Sprintf("127.0.0.1:%d", applied.Port) {
		t.Fatalf("ReconcileDevice clobbered active device proxy: got %q", got)
	}
	if bk, ok := store.GetThrottleBackup("hw-race"); !ok || bk.Port != applied.Port || bk.PrevProxy != "10.0.0.9:8888" {
		t.Fatalf("ReconcileDevice clobbered active backup: ok=%v bk=%+v", ok, bk)
	}

	// 2. Stop 在调用方 ctx 已取消时，仍必须用独立超时上下文还原手机全局代理，不能留下死代理
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := mgr.Stop(canceledCtx, bridge, "SER-RACE", false); err != nil {
		t.Fatalf("Stop with canceled ctx should still restore device proxy, got err=%v", err)
	}
	if bridge.proxyVal != "10.0.0.9:8888" {
		t.Fatalf("expected original proxy restored despite canceled ctx, got %q", bridge.proxyVal)
	}
	if _, ok := store.GetThrottleBackup("hw-race"); ok {
		t.Fatalf("expected backup cleared after Stop")
	}
}

func TestThrottleBypassNormalizationPassthroughAndRestore(t *testing.T) {
	// 1. 域名旁路规范化与匹配
	p, err := (Profile{
		Preset: Preset3G,
		Bypass: []string{"*.aliyuncs.com, auth.demo.local", "AUTH.DEMO.LOCAL", "10.0.0.0/8"},
	}).Normalize()
	if err != nil {
		t.Fatalf("Normalize bypass err=%v", err)
	}
	if len(p.Bypass) != 3 || p.Bypass[0] != "*.aliyuncs.com" || p.Bypass[1] != "auth.demo.local" || p.Bypass[2] != "10.0.0.0/8" {
		t.Fatalf("unexpected normalized bypass: %#v", p.Bypass)
	}
	if _, err := (Profile{Preset: Preset3G, Bypass: []string{"bad;host"}}).Normalize(); err == nil {
		t.Fatal("expected invalid bypass pattern to fail")
	}
	if !hostMatchesBypass("dypnsapi.aliyuncs.com:443", p.Bypass) || !hostMatchesBypass("10.1.2.3:80", p.Bypass) || hostMatchesBypass("api.example.com:443", p.Bypass) {
		t.Fatal("hostMatchesBypass mismatch")
	}

	// 2. 命中 bypass 的主机在 DropPct=100 + 高延迟下依然直通零延迟
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("bypass-ok"))
	}))
	defer backend.Close()
	srv, err := NewProxyServer(Profile{
		Preset:    PresetCustom,
		LatencyMs: 5000,
		DropPct:   100,
		Bypass:    []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	proxyURL, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", srv.Port()))
	cli := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   2 * time.Second,
	}
	resp, err := cli.Get(backend.URL)
	if err != nil {
		t.Fatalf("bypassed host failed through proxy: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "bypass-ok" {
		t.Fatalf("unexpected bypassed body %q", string(body))
	}

	// 3. 设备级 global_http_proxy_exclusion_list 经真实 /bin/sh -c 还原 adb shell 拼接语义，验证通配符、空格与元字符安全备份与还原
	var cmds []string
	var curProxy, curBypass string
	curBypass = "*.corp.local, localhost; echo should_not_exec"
	bridge := fakeBridgeFunc(func(ctx context.Context, serial string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		cmds = append(cmds, joined)
		switch {
		case strings.Contains(joined, "settings get global http_proxy"):
			if curProxy == "" {
				return "null\n", nil
			}
			return curProxy + "\n", nil
		case strings.Contains(joined, "settings put global http_proxy"):
			curProxy = evalADBShellPut(t, ctx, args[1:])
			return "", nil
		case strings.Contains(joined, "settings get global global_http_proxy_exclusion_list"):
			if curBypass == "" {
				return "null\n", nil
			}
			return curBypass + "\n", nil
		case strings.Contains(joined, "settings put global global_http_proxy_exclusion_list"):
			curBypass = evalADBShellPut(t, ctx, args[1:])
			return "", nil
		case strings.Contains(joined, "settings delete global global_http_proxy_exclusion_list"):
			curBypass = ""
			return "", nil
		default:
			return "", nil
		}
	})
	store := &fakeBackupStore{}
	mgr := NewManager(store)
	st, err := mgr.Apply(context.Background(), bridge, "SER-BYPASS", "hw-bypass", Profile{
		Preset: Preset3G,
		Bypass: []string{"*.aliyuncs.com", "localhost"},
	}, true)
	if err != nil || !st.Active || len(st.Bypass) != 2 {
		t.Fatalf("Apply with bypass = %+v, err=%v", st, err)
	}
	if curBypass != "*.aliyuncs.com,localhost" {
		t.Fatalf("device exclusion list = %q", curBypass)
	}
	if err := mgr.Stop(context.Background(), bridge, "SER-BYPASS", false); err != nil {
		t.Fatalf("Stop err=%v", err)
	}
	if curBypass != "*.corp.local, localhost; echo should_not_exec" {
		t.Fatalf("expected original exclusion list restored verbatim, got %q (cmds=%v)", curBypass, cmds)
	}

	// 4. 读取原 bypass 失败时必须中止 Apply；继承崩溃备份后 reverse 失败时必须保留原崩溃备份而非清空
	errStore := &fakeBackupStore{}
	origBk := Backup{Port: 41234, PrevProxy: "10.0.0.8:8888", PrevBypass: "corp.orig", BypassSet: true}
	_ = errStore.SaveThrottleBackup("hw-crash", origBk)
	failBridge := fakeBridgeFunc(func(ctx context.Context, serial string, args ...string) (string, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "settings get global http_proxy"):
			return "127.0.0.1:41234\n", nil
		case strings.HasPrefix(joined, "reverse"):
			return "", errors.New("usb reset")
		default:
			return "", nil
		}
	})
	if _, err := NewManager(errStore).Apply(context.Background(), failBridge, "SER-CRASH", "hw-crash", Profile{Preset: Preset3G}, true); err == nil {
		t.Fatal("expected Apply to fail on adb reverse error")
	}
	if got, ok := errStore.GetThrottleBackup("hw-crash"); !ok || got != origBk {
		t.Fatalf("inherited crash backup was clobbered on rollback: ok=%v got=%+v want=%+v", ok, got, origBk)
	}
}

func evalADBShellValue(ctx context.Context, rawArg string) string {
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", "printf '%s' "+rawArg).Output()
	if err != nil {
		return rawArg
	}
	return string(out)
}

func evalADBShellPut(t *testing.T, ctx context.Context, shellArgs []string) string {
	t.Helper()
	// 用真实 /bin/sh -c 模拟 adb shell 空格拼接解析：若未正确引号转义，通配符展开/空格拆词/分号注入将改变参数数量或输出。
	script := `settings() { [ "$#" -eq 4 ] || { echo "BAD_ARGC:$#" >&2; exit 9; }; printf '%s' "$4"; }; ` + strings.Join(shellArgs, " ")
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("adb shell quoting failed for %q: %v (%s)", strings.Join(shellArgs, " "), err, string(out))
	}
	return string(out)
}

type fakeBridgeFunc func(context.Context, string, ...string) (string, error)

func (f fakeBridgeFunc) DeviceCommand(ctx context.Context, serial string, args ...string) (string, error) {
	return f(ctx, serial, args...)
}
