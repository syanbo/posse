package mobile

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/nacl/box"

	"posse/internal/mquic"
)

func waitUnauthCount(t *testing.T, srv *Server, want int32) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if srv.unauthConns.Load() == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("unauthConns = %d, want %d", srv.unauthConns.Load(), want)
}

func TestWSOriginHardening(t *testing.T) {
	srv := newQUICServer(t)
	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	offer := parseTestOffer(t, info)
	port := srv.Port()

	// 1. 凡非空 Origin（跨站、null、同源 Host DNS rebinding、空白字符）一律 403 拒绝
	rejected := []struct {
		name    string
		origins []string
	}{
		{"cross_site", []string{"https://evil.example"}},
		{"null_origin", []string{"null"}},
		{"same_host_http", []string{fmt.Sprintf("http://127.0.0.1:%d", port)}},
		{"same_host_https", []string{fmt.Sprintf("https://127.0.0.1:%d", port)}},
		{"same_host_ws", []string{fmt.Sprintf("ws://127.0.0.1:%d", port)}},
		{"padded_origin", []string{" https://evil.example "}},
		{"multi_header_non_empty", []string{"", "https://evil.example"}},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			hdr := http.Header{}
			for _, o := range tc.origins {
				hdr.Add("Origin", o)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			ws, resp, err := websocket.Dial(ctx, offer.Endpoint, &websocket.DialOptions{HTTPHeader: hdr})
			if err == nil {
				ws.CloseNow()
				t.Fatalf("origin %v unexpectedly accepted", tc.origins)
			}
			if resp == nil || resp.StatusCode != http.StatusForbidden {
				code := 0
				if resp != nil {
					code = resp.StatusCode
				}
				t.Fatalf("origin %v status = %d (err=%v), want 403", tc.origins, code, err)
			}
		})
	}

	// 2. 空 Origin（不带 Origin 头）正常放行并完成握手与 ping
	p := dialPhone(t, srv, info)
	defer p.ws.CloseNow()
	if r := result(t, p.next(p.call("runtime.ping", map[string]any{}))); len(r) != 0 {
		t.Fatalf("ping result %v", r)
	}

	// 3. 显式空值 Origin 头也视为空 Origin 放行
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hdr := http.Header{"Origin": {""}}
	ws, _, err := websocket.Dial(ctx, offer.Endpoint, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		t.Fatalf("empty Origin header rejected: %v", err)
	}
	ws.SetReadLimit(8 << 20)
	p2 := handshakePhone(t, ws, offer)
	defer p2.ws.CloseNow()
	if r := result(t, p2.next(p2.call("runtime.ping", map[string]any{}))); len(r) != 0 {
		t.Fatalf("ping result %v", r)
	}
	waitUnauthCount(t, srv, 0)
}

func TestPreAuthAndPostAuthReadLimitWS(t *testing.T) {
	srv := newQUICServer(t)
	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	offer := parseTestOffer(t, info)

	// 1. 认证前 hello 阶段发送超限帧（> 64 KiB）被服务端断开
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, offer.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	oversized := make([]byte, preAuthReadLimit+1024)
	for i := range oversized {
		oversized[i] = 'a'
	}
	_ = ws.Write(ctx, websocket.MessageText, oversized)
	if _, _, err := ws.Read(ctx); err == nil {
		ws.CloseNow()
		t.Fatal("oversized pre-auth hello frame was not rejected")
	}
	ws.CloseNow()
	waitUnauthCount(t, srv, 0)

	// 2. 认证前 auth 阶段发送超限帧（> 64 KiB）同样被服务端断开
	ws2, _, err := websocket.Dial(ctx, offer.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	cpub, _, _ := box.GenerateKey(rand.Reader)
	var cn [32]byte
	rand.Read(cn[:])
	hb, _ := json.Marshal(map[string]any{
		"type": "e2ee_hello", "v": 2, "clientPublicKeyB64": b64(*cpub), "clientNonceB64": b64(cn),
		"capabilities": map[string]any{"framing": []int{framingBinary}, "payloadKinds": []string{"text", "binary"}},
		"context":      map[string]any{"protocol": "orca-mobile-e2ee", "initiator": "mobile", "responder": "desktop", "transport": "direct"},
	})
	if err := ws2.Write(ctx, websocket.MessageText, hb); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ws2.Read(ctx); err != nil {
		t.Fatal(err)
	}
	_ = ws2.Write(ctx, websocket.MessageBinary, oversized)
	if _, _, err := ws2.Read(ctx); err == nil {
		ws2.CloseNow()
		t.Fatal("oversized pre-auth auth frame was not rejected")
	}
	ws2.CloseNow()
	waitUnauthCount(t, srv, 0)

	// 3. 完成认证后，发送 1 MiB 帧可以正常处理并返回响应
	p := dialPhone(t, srv, info)
	defer p.ws.CloseNow()
	bigPad := strings.Repeat("x", 1<<20)
	if r := result(t, p.next(p.call("runtime.ping", map[string]any{"pad": bigPad}))); len(r) != 0 {
		t.Fatalf("post-auth 1 MiB ping failed: %v", r)
	}
	waitUnauthCount(t, srv, 0)
}

func TestPreAuthAndPostAuthReadLimitQUIC(t *testing.T) {
	srv := newQUICServer(t)
	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	offer := parseTestOffer(t, info)
	quicAddr := "127.0.0.1:" + strconv.Itoa(srv.QUICPort())

	// 1. QUIC 认证前发送超限帧（> 64 KiB）被服务端断开
	w := dialQUIC(t, quicAddr, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	oversized := make([]byte, preAuthReadLimit+1024)
	for i := range oversized {
		oversized[i] = 'q'
	}
	_ = w.Write(ctx, websocket.MessageText, oversized)
	if _, _, err := w.Read(ctx); err == nil {
		w.CloseNow()
		t.Fatal("oversized pre-auth QUIC frame was not rejected")
	}
	w.CloseNow()
	waitUnauthCount(t, srv, 0)

	// 2. QUIC 认证通过后，发送 1 MiB 帧正常处理
	p := handshakePhone(t, dialQUIC(t, quicAddr, nil), offer)
	defer p.ws.CloseNow()
	bigPad := strings.Repeat("y", 1<<20)
	if r := result(t, p.next(p.call("runtime.ping", map[string]any{"pad": bigPad}))); len(r) != 0 {
		t.Fatalf("post-auth QUIC 1 MiB ping failed: %v", r)
	}
	waitUnauthCount(t, srv, 0)
}

func TestUnauthConnLimitAndRecovery(t *testing.T) {
	srv := newQUICServer(t)
	srv.maxUnauthConns = 2
	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	offer := parseTestOffer(t, info)
	quicAddr := "127.0.0.1:" + strconv.Itoa(srv.QUICPort())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. 占满 2 个未认证连接槽位（连上但不发 hello）
	ws1, _, err := websocket.Dial(ctx, offer.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws1.CloseNow()
	ws2, _, err := websocket.Dial(ctx, offer.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws2.CloseNow()
	waitUnauthCount(t, srv, 2)

	// 2. 超过未认证并发上限时，WS 立即返回 503，QUIC 也被立即拒绝
	ws3, resp, err := websocket.Dial(ctx, offer.Endpoint, nil)
	if err == nil {
		ws3.CloseNow()
		t.Fatal("3rd unauth WS connection should be rejected")
	}
	if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("3rd unauth WS status = %d (err=%v), want 503", code, err)
	}

	// QUIC 同样共享未认证上限，超限时服务端立即关闭连接
	qCtx, qCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer qCancel()
	if qw, err := dialQUICAllowErr(qCtx, quicAddr); err == nil {
		defer qw.CloseNow()
		if _, _, rerr := qw.Read(qCtx); rerr == nil {
			t.Fatal("3rd unauth QUIC connection should be rejected")
		}
	}

	// 3. 第 1 条连接完成认证后立即释放未认证槽位（即使它仍在线），新连接立刻恢复可接入
	ws1.SetReadLimit(8 << 20)
	p1 := handshakePhone(t, ws1, offer)
	defer p1.ws.CloseNow()
	waitUnauthCount(t, srv, 1)

	p3 := dialPhone(t, srv, info)
	defer p3.ws.CloseNow()
	if r := result(t, p3.next(p3.call("runtime.ping", map[string]any{}))); len(r) != 0 {
		t.Fatalf("recovered connection ping failed: %v", r)
	}
	waitUnauthCount(t, srv, 1)

	// 4. 关闭第 2 条未认证连接后，未认证计数归 0，QUIC 也可正常接入
	ws2.CloseNow()
	waitUnauthCount(t, srv, 0)

	pq := handshakePhone(t, dialQUIC(t, quicAddr, nil), offer)
	defer pq.ws.CloseNow()
	if r := result(t, pq.next(pq.call("runtime.ping", map[string]any{}))); len(r) != 0 {
		t.Fatalf("recovered QUIC ping failed: %v", r)
	}
	waitUnauthCount(t, srv, 0)
}

func dialQUICAllowErr(ctx context.Context, addr string) (*testQUICWire, error) {
	c, err := mquic.Dial(ctx, addr, nil)
	if err != nil {
		return nil, err
	}
	return &testQUICWire{quicWire{c: c}}, nil
}
