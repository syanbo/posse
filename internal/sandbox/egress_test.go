package sandbox

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAllowedEgressTargetValidation(t *testing.T) {
	hosts := []string{"s4.lygou.cc", "sentry.corp.laoyuegou.com", "cdn.example.com:8443"}

	good := []struct {
		raw      string
		defHTTP  bool
		wantHost string
		wantPort string
	}{
		{"s4.lygou.cc:443", false, "s4.lygou.cc", "443"},
		{"S4.LYGOU.CC:80", false, "s4.lygou.cc", "80"},
		{"s4.lygou.cc", true, "s4.lygou.cc", "80"},
		{"cdn.example.com:8443", false, "cdn.example.com", "8443"},
	}
	for _, tc := range good {
		h, p, ok := AllowedEgressTarget(tc.raw, hosts, tc.defHTTP)
		if !ok || h != tc.wantHost || p != tc.wantPort {
			t.Errorf("AllowedEgressTarget(%q) = (%q,%q,%v), want (%q,%q,true)", tc.raw, h, p, ok, tc.wantHost, tc.wantPort)
		}
	}

	bad := []string{
		"",
		"example.com:443",
		"s4.lygou.cc.evil.com:443",
		"evil.s4.lygou.cc:443",
		"s4.lygou.cc.:443",
		"s4.lygou.cc:8080",
		"cdn.example.com:443",
		"s4.lygou.cc@evil.com:443",
		"127.0.0.1:443",
		"[::1]:443",
		"169.254.169.254:80",
		"0x7f000001:80",
		"2130706433:80",
		"0177.0.0.1:80",
		"s4.lygou.cc:0",
		"s4.lygou.cc:70000",
	}
	for _, raw := range bad {
		if h, p, ok := AllowedEgressTarget(raw, hosts, true); ok {
			t.Errorf("expected AllowedEgressTarget(%q) blocked, got (%q,%q)", raw, h, p)
		}
	}
}

func TestEgressProxyUpstreamChainingAndAllowlistEnforcement(t *testing.T) {
	// 1. 启动一个本地目标 HTTP/TLS 服务
	targetSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Origin", "ok")
		_, _ = io.WriteString(w, "hello-from-allowed-origin")
	}))
	defer targetSrv.Close()
	targetAddr := strings.TrimPrefix(targetSrv.URL, "https://")

	// 2. 启动一个模拟宿主机上游代理（类似 Surge 127.0.0.1:6152），将 CONNECT allowed.test:443 转发给 targetSrv
	upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "connect only", http.StatusMethodNotAllowed)
			return
		}
		if r.Host != "allowed.test:443" {
			http.Error(w, "unexpected upstream host "+r.Host, http.StatusBadGateway)
			return
		}
		up, err := net.Dial("tcp", targetAddr)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		hj := w.(http.Hijacker)
		cc, brw, err := hj.Hijack()
		if err != nil {
			up.Close()
			return
		}
		defer cc.Close()
		defer up.Close()
		_, _ = cc.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() {
			if brw.Reader.Buffered() > 0 {
				_, _ = io.CopyN(up, brw.Reader, int64(brw.Reader.Buffered()))
			}
			_, _ = io.Copy(up, cc)
		}()
		_, _ = io.Copy(cc, up)
	}))
	defer upstreamSrv.Close()

	// 3. 启动 Posse EgressProxy，只放行 allowed.test，串接 upstreamSrv
	eg, err := StartEgressProxy(EgressConfig{
		AllowedHosts:  []string{"allowed.test"},
		UpstreamProxy: upstreamSrv.URL,
	})
	if err != nil {
		t.Fatalf("StartEgressProxy: %v", err)
	}
	defer eg.Close()

	proxyURL, _ := url.Parse("http://" + eg.Addr())
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // 测试自签名 httptest 证书
		},
	}

	// 允许域名：经 EgressProxy -> upstreamSrv -> targetSrv 返回 200
	resp, err := client.Get("https://allowed.test/asset.gif")
	if err != nil {
		t.Fatalf("allowed host request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "hello-from-allowed-origin" {
		t.Fatalf("allowed host response = (%d, %q), want (200, hello-from-allowed-origin)", resp.StatusCode, string(body))
	}

	// 非白名单域名：CONNECT 必须返回 403 Forbidden（绝不转发到 upstreamSrv）
	conn, err := net.Dial("tcp", eg.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = fmt.Fprintf(conn, "CONNECT evil.example.com:443 HTTP/1.1\r\nHost: evil.example.com:443\r\n\r\n")
	cResp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	cResp.Body.Close()
	if cResp.StatusCode != http.StatusForbidden {
		t.Fatalf("blocked CONNECT status = %d, want 403", cResp.StatusCode)
	}

	// 明文 POST 写请求即使目标在白名单内也必须返回 405
	postReq, _ := http.NewRequest(http.MethodPost, "http://allowed.test/mutate", strings.NewReader("x=1"))
	postResp, err := (&http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)}}).Do(postReq)
	if err != nil {
		t.Fatal(err)
	}
	postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("plaintext POST status = %d, want 405", postResp.StatusCode)
	}
}
