package androidthrottle

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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
}

func (b *fakeBridge) DeviceCommand(_ context.Context, _ string, args ...string) (string, error) {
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
		if args[5] == ":0" {
			b.proxyVal = ""
		} else {
			b.proxyVal = args[5]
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
