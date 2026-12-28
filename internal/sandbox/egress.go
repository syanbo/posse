package sandbox

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EgressProxy 是运行在宿主机回环 127.0.0.1 随机端口上的只读域名白名单出站代理（Phase 1b，无凭据注入）：
// - 沙箱仅获准连接该专属回环端口，彻底切断直连公网、DNS、Unix socket 与本机其他端口（如 Surge 6152）；
// - 严格校验目标主机精确命中角色 ReadOnlyHosts，通过后再直连或串接宿主机上游代理。
type EgressProxy struct {
	ln            net.Listener
	srv           *http.Server
	allowedHosts  []string
	upstreams     map[ReverseProxyService]*compiledUpstream
	upstreamProxy *url.URL
	dialTimeout   time.Duration
	allowLoopback bool // 仅单测开启，允许隧道目标解析到回环测试服务器
	closeOnce     sync.Once
	mu            sync.Mutex
	activeConns   map[net.Conn]struct{}
}

// EgressConfig 配置本地域名白名单出站代理。
type EgressConfig struct {
	AllowedHosts  []string       // 来自角色策略的只读域名白名单（禁止空表）
	Upstreams     []UpstreamSpec // 可选（Phase 4）：挂在同一专属端口上的 Sentry/GitLab 只读反向代理上游
	UpstreamProxy string         // 可选宿主机上游 HTTP 代理（如 http://127.0.0.1:6152）
	DialTimeout   time.Duration  // 上游建连超时（默认 15s）
	AllowLoopback bool           // 仅测试用：允许连接 127.0.0.1 测试目标
}

// StartEgressProxy 在 127.0.0.1:0 启动域名白名单出站代理。
func StartEgressProxy(cfg EgressConfig) (*EgressProxy, error) {
	hosts := normalizeAllowedHosts(cfg.AllowedHosts)
	upstreams, err := compileUpstreams(cfg.Upstreams, hosts, cfg.AllowLoopback)
	if err != nil {
		return nil, err
	}
	if len(hosts) == 0 && len(upstreams) == 0 {
		return nil, errors.New("egress proxy requires at least one allowed read-only host")
	}
	var upstream *url.URL
	if raw := strings.TrimSpace(cfg.UpstreamProxy); raw != "" {
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("invalid upstream proxy URL %q", raw)
		}
		if u.Scheme == "https" {
			return nil, fmt.Errorf("unsupported https upstream proxy %q (use http://)", raw)
		}
		upstream = u
	}
	dialTimeout := cfg.DialTimeout
	if dialTimeout <= 0 {
		dialTimeout = 15 * time.Second
	}
	// 严格仅监听 IPv4 127.0.0.1 随机端口，与 Seatbelt (remote ip "localhost:<port>") 精确匹配。
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen egress proxy: %w", err)
	}
	p := &EgressProxy{
		ln:            ln,
		allowedHosts:  hosts,
		upstreams:     upstreams,
		upstreamProxy: upstream,
		dialTimeout:   dialTimeout,
		allowLoopback: cfg.AllowLoopback,
		activeConns:   map[net.Conn]struct{}{},
	}
	p.srv = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = p.srv.Serve(ln)
	}()
	return p, nil
}

// Port 返回出站代理监听的本机回环端口。
func (p *EgressProxy) Port() int {
	if p == nil || p.ln == nil {
		return 0
	}
	if addr, ok := p.ln.Addr().(*net.TCPAddr); ok {
		return addr.Port
	}
	return 0
}

// Addr 返回形如 "127.0.0.1:<port>" 的监听地址。
func (p *EgressProxy) Addr() string {
	if p == nil || p.ln == nil {
		return ""
	}
	return p.ln.Addr().String()
}

// Close 停止代理监听并断开所有活跃隧道连接。
func (p *EgressProxy) Close() error {
	if p == nil {
		return nil
	}
	var err error
	p.closeOnce.Do(func() {
		err = p.srv.Close()
		p.mu.Lock()
		for c := range p.activeConns {
			_ = c.Close()
		}
		p.activeConns = nil
		p.mu.Unlock()
	})
	return err
}

func (p *EgressProxy) trackConn(c net.Conn) {
	p.mu.Lock()
	if p.activeConns != nil {
		p.activeConns[c] = struct{}{}
	}
	p.mu.Unlock()
}

func (p *EgressProxy) untrackConn(c net.Conn) {
	p.mu.Lock()
	delete(p.activeConns, c)
	p.mu.Unlock()
}

func (p *EgressProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	if r.URL != nil && (r.URL.Scheme == "" || (strings.EqualFold(r.URL.Scheme, "http") && r.URL.Host == p.Addr())) {
		p.handleReverseProxy(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *EgressProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	host, port, ok := AllowedEgressTarget(r.Host, p.allowedHosts, false)
	if !ok {
		http.Error(w, "blocked by Posse sandbox egress allowlist", http.StatusForbidden)
		return
	}
	target := net.JoinHostPort(host, port)
	upConn, err := p.dialTarget(r.Context(), host, port)
	if err != nil {
		http.Error(w, "egress dial failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = upConn.Close()
		http.Error(w, "hijacking unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, bufRW, err := hj.Hijack()
	if err != nil {
		_ = upConn.Close()
		return
	}
	p.trackConn(clientConn)
	p.trackConn(upConn)
	defer func() {
		p.untrackConn(clientConn)
		p.untrackConn(upConn)
		_ = clientConn.Close()
		_ = upConn.Close()
	}()

	if _, err := clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	_ = target
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if bufRW.Reader.Buffered() > 0 {
			_, _ = io.CopyN(upConn, bufRW.Reader, int64(bufRW.Reader.Buffered()))
		}
		_, _ = io.Copy(upConn, clientConn)
		if tc, ok := upConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, upConn)
		if tc, ok := clientConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	wg.Wait()
}

func (p *EgressProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	// 明文 HTTP 代理仅允许 GET / HEAD，防止借明文代理做状态修改写请求。
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "only GET and HEAD are allowed over plaintext egress proxy", http.StatusMethodNotAllowed)
		return
	}
	if r.URL == nil || !strings.EqualFold(r.URL.Scheme, "http") || r.URL.User != nil || r.URL.Host == "" {
		http.Error(w, "invalid proxy target URL", http.StatusBadRequest)
		return
	}
	host, port, ok := AllowedEgressTarget(r.URL.Host, p.allowedHosts, true)
	if !ok {
		http.Error(w, "blocked by Posse sandbox egress allowlist", http.StatusForbidden)
		return
	}
	outURL := *r.URL
	outURL.Scheme = "http"
	outURL.Host = net.JoinHostPort(host, port)
	outURL.User = nil

	outReq, err := http.NewRequestWithContext(r.Context(), r.Method, outURL.String(), nil)
	if err != nil {
		http.Error(w, "build upstream request failed", http.StatusBadRequest)
		return
	}
	for k, vals := range r.Header {
		switch strings.ToLower(k) {
		case "proxy-connection", "proxy-authorization", "proxy-authenticate", "connection", "keep-alive", "te", "trailer", "transfer-encoding", "upgrade":
			continue
		}
		for _, v := range vals {
			outReq.Header.Add(k, v)
		}
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return p.dialTarget(ctx, host, port)
		},
		DisableKeepAlives: true,
	}
	defer tr.CloseIdleConnections()
	// 永不自动跟随 3xx 重定向，交回客户端并由客户端重新经白名单校验新目标。
	client := &http.Client{
		Transport: tr,
		Timeout:   p.dialTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(outReq)
	if err != nil {
		http.Error(w, "egress request failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, vals := range resp.Header {
		switch strings.ToLower(k) {
		case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
			continue
		}
		for _, v := range vals {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *EgressProxy) dialTarget(ctx context.Context, host, port string) (net.Conn, error) {
	if p.upstreamProxy != nil {
		return p.dialViaUpstreamProxy(ctx, host, port)
	}
	return p.dialDirectSafe(ctx, host, port)
}

func (p *EgressProxy) dialDirectSafe(ctx context.Context, host, port string) (net.Conn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, p.dialTimeout)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(dialCtx, host)
	if err != nil || len(addrs) == 0 {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	var allowedIPs []net.IP
	for _, a := range addrs {
		if !p.isAllowedResolvedIP(a.IP) {
			return nil, fmt.Errorf("resolved IP %s for %s is forbidden", a.IP.String(), host)
		}
		allowedIPs = append(allowedIPs, a.IP)
	}
	var lastErr error
	d := net.Dialer{Timeout: p.dialTimeout}
	for _, ip := range allowedIPs {
		conn, err := d.DialContext(dialCtx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func (p *EgressProxy) isAllowedResolvedIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return p.allowLoopback
	}
	if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	return true
}

func (p *EgressProxy) dialViaUpstreamProxy(ctx context.Context, host, port string) (net.Conn, error) {
	proxyAddr := p.upstreamProxy.Host
	if _, _, err := net.SplitHostPort(proxyAddr); err != nil {
		proxyAddr = net.JoinHostPort(proxyAddr, "80")
	}
	d := net.Dialer{Timeout: p.dialTimeout}
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("dial upstream proxy %s: %w", proxyAddr, err)
	}
	_ = conn.SetDeadline(time.Now().Add(p.dialTimeout))
	target := net.JoinHostPort(host, port)
	var req strings.Builder
	fmt.Fprintf(&req, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", target, target)
	if p.upstreamProxy.User != nil {
		user := p.upstreamProxy.User.Username()
		pass, _ := p.upstreamProxy.User.Password()
		cred := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
		fmt.Fprintf(&req, "Proxy-Authorization: Basic %s\r\n", cred)
	}
	req.WriteString("\r\n")
	if _, err := conn.Write([]byte(req.String())); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("upstream proxy CONNECT response: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("upstream proxy rejected CONNECT %s: %s", target, resp.Status)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// AllowedEgressTarget 严格校验代理请求目标是否精确命中角色只读域名白名单。
// 拒绝 IP 字面量、userinfo、尾随点、非法端口、以及未显式放行的非标准端口。
func AllowedEgressTarget(rawHostPort string, allowedHosts []string, defaultHTTPPort bool) (string, string, bool) {
	s := strings.TrimSpace(rawHostPort)
	if s == "" || strings.ContainsAny(s, " \t\r\n/@\\?#") {
		return "", "", false
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		if !defaultHTTPPort || strings.Contains(s, ":") {
			return "", "", false
		}
		host, port = s, "80"
	}
	host = strings.ToLower(strings.TrimSpace(host))
	port = strings.TrimSpace(port)
	if !isStrictDomainName(host) || !isValidTCPPort(port) {
		return "", "", false
	}
	for _, entry := range allowedHosts {
		e := strings.ToLower(strings.TrimSpace(entry))
		if e == "" {
			continue
		}
		if eh, ep, hasPort := strings.Cut(e, ":"); hasPort {
			if host == eh && port == ep {
				return host, port, true
			}
		} else {
			if host == e && (port == "443" || port == "80") {
				return host, port, true
			}
		}
	}
	return "", "", false
}

func normalizeAllowedHosts(raw []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, h := range raw {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if eh, ep, hasPort := strings.Cut(h, ":"); hasPort {
			if !isStrictDomainName(eh) || !isValidTCPPort(ep) {
				continue
			}
		} else if !isStrictDomainName(h) {
			continue
		}
		if !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	return out
}

func isStrictDomainName(host string) bool {
	if host == "" || len(host) > 253 || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return false
	}
	if net.ParseIP(host) != nil {
		return false
	}
	labels := strings.Split(host, ".")
	// 拒绝单标签数字/十六进制 IP 伪装（如 2130706433、0x7f000001、0177.0.0.1）
	last := labels[len(labels)-1]
	allDigits := true
	for i := 0; i < len(last); i++ {
		if last[i] < '0' || last[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits || strings.HasPrefix(last, "0x") {
		return false
	}
	for _, lb := range labels {
		if lb == "" || len(lb) > 63 || lb[0] == '-' || lb[len(lb)-1] == '-' {
			return false
		}
		for i := 0; i < len(lb); i++ {
			c := lb[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return false
			}
		}
	}
	return true
}

func isValidTCPPort(raw string) bool {
	if raw == "" || len(raw) > 5 {
		return false
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < '0' || raw[i] > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(raw)
	return err == nil && n >= 1 && n <= 65535
}

// DetectHostUpstreamProxy 从宿主机外层环境变量提取可用的 HTTP 上游代理（供出站网关串接）。
func DetectHostUpstreamProxy(environ []string) string {
	vals := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		vals[k] = strings.TrimSpace(v)
	}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if v := vals[k]; v != "" {
			if u, err := url.Parse(v); err == nil && u.Scheme == "http" && u.Host != "" {
				return v
			}
		}
	}
	return ""
}
