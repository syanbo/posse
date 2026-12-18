package androidthrottle

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"posse/plugins/android/internal/androiddevice"
)

const (
	PresetOff     = "off"
	Preset4GWeak  = "4g_weak"
	Preset3G      = "3g"
	Preset2G      = "2g"
	PresetJitter  = "jitter"
	PresetOffline = "offline"
	PresetCustom  = "custom"
)

// Profile 描述单台 Android 设备的弱网模拟参数（带宽单位均为 KB/s，0 表示不限速）。
type Profile struct {
	Preset    string   `json:"preset"`
	DownKBps  int      `json:"downKBps"`
	UpKBps    int      `json:"upKBps"`
	LatencyMs int      `json:"latencyMs"`
	JitterMs  int      `json:"jitterMs"`
	DropPct   int      `json:"dropPct"`
	Offline   bool     `json:"offline"`
	Upstream  string   `json:"upstream,omitempty"`
	Bypass    []string `json:"bypass,omitempty"`
}

// Status 返回当前设备弱网代理的完整运行状态与实时速率。
type Status struct {
	Active      bool     `json:"active"`
	Preset      string   `json:"preset"`
	DownKBps    int      `json:"downKBps"`
	UpKBps      int      `json:"upKBps"`
	LatencyMs   int      `json:"latencyMs"`
	JitterMs    int      `json:"jitterMs"`
	DropPct     int      `json:"dropPct"`
	Offline     bool     `json:"offline"`
	Upstream    string   `json:"upstream,omitempty"`
	Bypass      []string `json:"bypass,omitempty"`
	Port        int      `json:"port,omitempty"`
	DownRateBps int64    `json:"downRateBps"`
	UpRateBps   int64    `json:"upRateBps"`
	ActiveConns int      `json:"activeConns"`
}

// Backup 记录开启弱网前设备原有的全局代理与绕过列表，供关闭、崩溃或拔线重连后恢复。
type Backup struct {
	Port       int    `json:"port"`
	PrevProxy  string `json:"prevProxy"`
	PrevBypass string `json:"prevBypass,omitempty"`
	BypassSet  bool   `json:"bypassSet,omitempty"`
}

// PresetProfile 返回内置弱网预设对应的默认参数。
func PresetProfile(preset string) (Profile, bool) {
	switch strings.ToLower(strings.TrimSpace(preset)) {
	case "", PresetOff:
		return Profile{Preset: PresetOff}, true
	case Preset4GWeak, "4g":
		return Profile{Preset: Preset4GWeak, DownKBps: 500, UpKBps: 200, LatencyMs: 120, JitterMs: 30, DropPct: 1}, true
	case Preset3G:
		return Profile{Preset: Preset3G, DownKBps: 100, UpKBps: 50, LatencyMs: 250, JitterMs: 50, DropPct: 2}, true
	case Preset2G:
		return Profile{Preset: Preset2G, DownKBps: 32, UpKBps: 16, LatencyMs: 500, JitterMs: 120, DropPct: 5}, true
	case PresetJitter:
		return Profile{Preset: PresetJitter, DownKBps: 200, UpKBps: 80, LatencyMs: 450, JitterMs: 350, DropPct: 12}, true
	case PresetOffline:
		return Profile{Preset: PresetOffline, Offline: true}, true
	default:
		return Profile{}, false
	}
}

// Normalize 校验并规整弱网参数。
func (p Profile) Normalize() (Profile, error) {
	p.Preset = strings.ToLower(strings.TrimSpace(p.Preset))
	if p.Preset == "" {
		if p.Offline {
			p.Preset = PresetOffline
		} else if p.DownKBps == 0 && p.UpKBps == 0 && p.LatencyMs == 0 && p.JitterMs == 0 && p.DropPct == 0 && strings.TrimSpace(p.Upstream) == "" {
			p.Preset = PresetOff
		} else {
			p.Preset = PresetCustom
		}
	}
	if p.Preset == PresetOff {
		return Profile{Preset: PresetOff}, nil
	}
	if p.Preset != PresetCustom {
		base, ok := PresetProfile(p.Preset)
		if !ok {
			return Profile{}, fmt.Errorf("unknown throttle preset %q", p.Preset)
		}
		// 若调用方同时传了上游代理或域名旁路，保留它们；其余使用预设值（除非显式覆盖）。
		upstream := strings.TrimSpace(p.Upstream)
		bypass := p.Bypass
		if p.DownKBps == 0 && p.UpKBps == 0 && p.LatencyMs == 0 && p.JitterMs == 0 && p.DropPct == 0 && !p.Offline {
			p = base
		} else {
			p.Preset = base.Preset
		}
		p.Upstream = upstream
		p.Bypass = bypass
	}
	if p.DownKBps < 0 || p.UpKBps < 0 || p.LatencyMs < 0 || p.JitterMs < 0 {
		return Profile{}, errors.New("throttle values must be non-negative")
	}
	if p.DownKBps > 1_000_000 {
		p.DownKBps = 1_000_000
	}
	if p.UpKBps > 1_000_000 {
		p.UpKBps = 1_000_000
	}
	if p.LatencyMs > 30_000 {
		p.LatencyMs = 30_000
	}
	if p.JitterMs > 30_000 {
		p.JitterMs = 30_000
	}
	if p.DropPct < 0 {
		p.DropPct = 0
	}
	if p.DropPct > 100 {
		p.DropPct = 100
	}
	p.Upstream = strings.TrimSpace(p.Upstream)
	if p.Upstream != "" {
		p.Upstream = strings.TrimPrefix(strings.TrimPrefix(p.Upstream, "http://"), "https://")
		p.Upstream = strings.TrimSuffix(p.Upstream, "/")
		host, portStr, err := net.SplitHostPort(p.Upstream)
		if err != nil || host == "" {
			return Profile{}, errors.New("upstream proxy must be host:port")
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port < 1 || port > 65535 {
			return Profile{}, errors.New("upstream proxy port must be between 1 and 65535")
		}
	}
	bypass, err := normalizeBypassList(p.Bypass)
	if err != nil {
		return Profile{}, err
	}
	p.Bypass = bypass
	return p, nil
}

func normalizeBypassList(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	var out []string
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			item := strings.ToLower(strings.TrimSpace(part))
			if item == "" {
				continue
			}
			if !validBypassPattern(item) {
				return nil, fmt.Errorf("invalid bypass host pattern %q", item)
			}
			if _, ok := seen[item]; ok {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	return out, nil
}

func validBypassPattern(item string) bool {
	if len(item) == 0 || len(item) > 253 || strings.Contains(item, "..") {
		return false
	}
	if _, _, err := net.ParseCIDR(item); err == nil {
		return true
	}
	if net.ParseIP(item) != nil {
		return true
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(item, "*."), ".")
	if trimmed == "" || strings.HasPrefix(trimmed, ".") || strings.HasSuffix(trimmed, ".") {
		return false
	}
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			continue
		}
		return false
	}
	return true
}

func hostMatchesBypass(target string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	host := strings.TrimSpace(target)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if host == "" {
		return false
	}
	ip := net.ParseIP(host)
	for _, pat := range patterns {
		if ip != nil {
			if _, cidr, err := net.ParseCIDR(pat); err == nil && cidr.Contains(ip) {
				return true
			}
			if patIP := net.ParseIP(pat); patIP != nil && patIP.Equal(ip) {
				return true
			}
		}
		if host == pat {
			return true
		}
		if suffix, ok := strings.CutPrefix(pat, "*."); ok {
			if host == suffix || strings.HasSuffix(host, "."+suffix) {
				return true
			}
		}
		if suffix, ok := strings.CutPrefix(pat, "."); ok {
			if host == suffix || strings.HasSuffix(host, "."+suffix) {
				return true
			}
		}
	}
	return false
}

// tokenBucket 是按动态速率工作的纯 Go 字节令牌桶，通过预约未来时刻保证单连接与多并发连接总吞吐贴合配置速率。
type tokenBucket struct {
	mu       sync.Mutex
	tokens   float64
	lastTick time.Time
	lastKbps int
}

func (b *tokenBucket) onRateChange(newKbps int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if newKbps <= 0 {
		b.lastTick = time.Time{}
		b.tokens = 0
		b.lastKbps = 0
		return
	}
	now := time.Now()
	// 热更新调高带宽时，按比例缩放尚未消耗完的旧低速预约时间，避免切高速后仍被旧债务阻塞。
	if b.lastKbps > 0 && newKbps > b.lastKbps && b.lastTick.After(now) {
		remain := b.lastTick.Sub(now)
		scaled := time.Duration(float64(remain) * float64(b.lastKbps) / float64(newKbps))
		b.lastTick = now.Add(scaled)
	}
	b.lastKbps = newKbps
}

func (b *tokenBucket) wait(ctx context.Context, bytes int, kbps int) error {
	if kbps <= 0 || bytes <= 0 {
		return nil
	}
	rate := float64(kbps) * 1024.0
	burst := max(rate*0.15, 2048)
	need := float64(bytes)

	b.mu.Lock()
	now := time.Now()
	if b.lastTick.IsZero() {
		b.lastTick = now
		b.tokens = burst
		b.lastKbps = kbps
	} else {
		if b.lastKbps > 0 && kbps > b.lastKbps && b.lastTick.After(now) {
			remain := b.lastTick.Sub(now)
			scaled := time.Duration(float64(remain) * float64(b.lastKbps) / float64(kbps))
			b.lastTick = now.Add(scaled)
		}
		b.lastKbps = kbps
		if now.After(b.lastTick) {
			elapsed := now.Sub(b.lastTick).Seconds()
			b.tokens = min(burst, b.tokens+elapsed*rate)
			b.lastTick = now
		}
	}
	if b.tokens >= need {
		b.tokens -= need
		b.mu.Unlock()
		return nil
	}
	deficit := need - b.tokens
	b.tokens = 0
	waitFrom := b.lastTick
	if now.After(waitFrom) {
		waitFrom = now
	}
	dur := time.Duration(deficit / rate * float64(time.Second))
	if dur < time.Millisecond {
		dur = time.Millisecond
	}
	readyAt := waitFrom.Add(dur)
	b.lastTick = readyAt
	waitDur := readyAt.Sub(now)
	b.mu.Unlock()

	if waitDur <= 0 {
		return nil
	}
	timer := time.NewTimer(waitDur)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// ProxyServer 是运行在 127.0.0.1 随机端口的 HTTP / HTTPS CONNECT 弱网代理。
type ProxyServer struct {
	ln     net.Listener
	port   int
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.RWMutex
	profile Profile

	downBucket tokenBucket
	upBucket   tokenBucket

	connsMu sync.Mutex
	conns   map[net.Conn]struct{}

	downBytes atomic.Int64
	upBytes   atomic.Int64

	rateMu      sync.Mutex
	lastRateAt  time.Time
	lastDown    int64
	lastUp      int64
	downRateBps int64
	upRateBps   int64
	activeConns atomic.Int64
	httpClient  *http.Client
	closeOnce   sync.Once
}

// NewProxyServer 在本机回环地址启动弱网代理。
func NewProxyServer(profile Profile) (*ProxyServer, error) {
	norm, err := profile.Normalize()
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &ProxyServer{
		ln:         ln,
		port:       ln.Addr().(*net.TCPAddr).Port,
		ctx:        ctx,
		cancel:     cancel,
		profile:    norm,
		conns:      map[net.Conn]struct{}{},
		lastRateAt: time.Now(),
		httpClient: &http.Client{
			Transport: &http.Transport{
				Proxy:              nil,
				DialContext:        (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
				ForceAttemptHTTP2:  false,
				MaxIdleConns:       32,
				IdleConnTimeout:    30 * time.Second,
				DisableCompression: true,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	go s.acceptLoop()
	return s, nil
}

func (s *ProxyServer) Port() int { return s.port }

func (s *ProxyServer) Profile() Profile {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.profile
}

// SetProfile 支持运行中热更新限速与延迟参数，无需重设手机代理。
func (s *ProxyServer) SetProfile(profile Profile) error {
	norm, err := profile.Normalize()
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.profile = norm
	s.mu.Unlock()
	s.downBucket.onRateChange(norm.DownKBps)
	s.upBucket.onRateChange(norm.UpKBps)
	return nil
}

// Status 返回当前代理配置及最近窗口计算出的瞬时吞吐。
func (s *ProxyServer) Status() Status {
	p := s.Profile()
	now := time.Now()
	curDown := s.downBytes.Load()
	curUp := s.upBytes.Load()

	s.rateMu.Lock()
	dt := now.Sub(s.lastRateAt).Seconds()
	if dt >= 0.4 {
		s.downRateBps = int64(float64(curDown-s.lastDown) / dt)
		s.upRateBps = int64(float64(curUp-s.lastUp) / dt)
		if s.downRateBps < 0 {
			s.downRateBps = 0
		}
		if s.upRateBps < 0 {
			s.upRateBps = 0
		}
		s.lastDown = curDown
		s.lastUp = curUp
		s.lastRateAt = now
	}
	downRate := s.downRateBps
	upRate := s.upRateBps
	s.rateMu.Unlock()

	return Status{
		Active:      p.Preset != PresetOff,
		Preset:      p.Preset,
		DownKBps:    p.DownKBps,
		UpKBps:      p.UpKBps,
		LatencyMs:   p.LatencyMs,
		JitterMs:    p.JitterMs,
		DropPct:     p.DropPct,
		Offline:     p.Offline,
		Upstream:    p.Upstream,
		Bypass:      append([]string(nil), p.Bypass...),
		Port:        s.port,
		DownRateBps: downRate,
		UpRateBps:   upRate,
		ActiveConns: int(s.activeConns.Load()),
	}
}

func (s *ProxyServer) Close() {
	s.closeOnce.Do(func() {
		s.cancel()
		_ = s.ln.Close()
		s.connsMu.Lock()
		for c := range s.conns {
			_ = c.Close()
		}
		clear(s.conns)
		s.connsMu.Unlock()
		if tr, ok := s.httpClient.Transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	})
}

func (s *ProxyServer) trackConn(c net.Conn) {
	s.connsMu.Lock()
	if s.ctx.Err() != nil {
		s.connsMu.Unlock()
		_ = c.Close()
		return
	}
	s.conns[c] = struct{}{}
	s.connsMu.Unlock()
}

func (s *ProxyServer) untrackConn(c net.Conn) {
	s.connsMu.Lock()
	delete(s.conns, c)
	s.connsMu.Unlock()
}

func (s *ProxyServer) acceptLoop() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.trackConn(conn)
		go s.serveConn(conn)
	}
}

func (s *ProxyServer) applyDelay(ctx context.Context, p Profile) error {
	delayMs := p.LatencyMs
	if p.JitterMs > 0 {
		delta := rand.IntN(2*p.JitterMs+1) - p.JitterMs
		delayMs += delta
	}
	if delayMs <= 0 {
		return nil
	}
	t := time.NewTimer(time.Duration(delayMs) * time.Millisecond)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func shouldDrop(dropPct int) bool {
	if dropPct <= 0 {
		return false
	}
	if dropPct >= 100 {
		return true
	}
	return rand.IntN(100) < dropPct
}

func (s *ProxyServer) serveConn(client net.Conn) {
	s.activeConns.Add(1)
	defer func() {
		s.activeConns.Add(-1)
		s.untrackConn(client)
		_ = client.Close()
	}()

	br := bufio.NewReader(client)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}

	p := s.Profile()
	targetHost := req.Host
	if targetHost == "" && req.URL != nil {
		targetHost = req.URL.Host
	}
	bypassed := hostMatchesBypass(targetHost, p.Bypass)
	if !bypassed {
		// 断网黑洞模式：保持连接挂起直到客户端超时或弱网关闭，用于验证超时与重试态。
		if p.Offline {
			s.holdBlackhole(client)
			return
		}
		if shouldDrop(p.DropPct) {
			return
		}
		if err := s.applyDelay(s.ctx, p); err != nil {
			return
		}
	}

	if req.Method == http.MethodConnect {
		s.handleConnect(client, br, req.Host, bypassed)
		return
	}
	s.handleHTTP(client, br, req)
}

func (s *ProxyServer) holdBlackhole(client net.Conn) {
	// 监听对端关闭或服务停止，避免黑洞模式积累僵尸连接。
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 64)
		for {
			if _, err := client.Read(buf); err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			if !s.Profile().Offline {
				return
			}
		}
	}
}

func (s *ProxyServer) dialTarget(target string) (net.Conn, error) {
	p := s.Profile()
	dialer := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	if p.Upstream != "" {
		upConn, err := dialer.DialContext(s.ctx, "tcp", p.Upstream)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(upConn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
		upBr := bufio.NewReader(upConn)
		resp, err := http.ReadResponse(upBr, &http.Request{Method: http.MethodConnect})
		if err != nil {
			_ = upConn.Close()
			return nil, err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			_ = upConn.Close()
			return nil, fmt.Errorf("upstream proxy CONNECT failed: %s", resp.Status)
		}
		return &bufferedConn{Conn: upConn, r: upBr}, nil
	}
	return dialer.DialContext(s.ctx, "tcp", target)
}

type closeWriter interface {
	CloseWrite() error
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (bc *bufferedConn) Read(p []byte) (int, error) {
	return bc.r.Read(p)
}

func (bc *bufferedConn) CloseWrite() error {
	if cw, ok := bc.Conn.(closeWriter); ok {
		return cw.CloseWrite()
	}
	return nil
}

func (s *ProxyServer) handleConnect(client net.Conn, clientReader *bufio.Reader, target string, bypassed bool) {
	if !strings.Contains(target, ":") {
		target += ":443"
	}
	remote, err := s.dialTarget(target)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
		return
	}
	s.trackConn(remote)
	defer func() {
		s.untrackConn(remote)
		_ = remote.Close()
	}()

	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}

	copyFn := func(dst io.Writer, src io.Reader, down bool) error {
		if bypassed {
			_, err := io.Copy(dst, src)
			return err
		}
		return s.throttledCopy(dst, src, down)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	// 上行：手机 -> 目标服务器
	go func() {
		defer wg.Done()
		if err := copyFn(remote, clientReader, false); err != nil {
			_ = remote.Close()
			_ = client.Close()
			return
		}
		if cw, ok := remote.(closeWriter); ok {
			_ = cw.CloseWrite()
		} else {
			_ = remote.Close()
		}
	}()
	// 下行：目标服务器 -> 手机
	go func() {
		defer wg.Done()
		if err := copyFn(client, remote, true); err != nil {
			_ = client.Close()
			_ = remote.Close()
			return
		}
		if cw, ok := client.(closeWriter); ok {
			_ = cw.CloseWrite()
		} else {
			_ = client.Close()
		}
	}()
	wg.Wait()
}

func (s *ProxyServer) handleHTTP(client net.Conn, br *bufio.Reader, req *http.Request) {
	first := true
	for {
		p := s.Profile()
		targetHost := req.Host
		if targetHost == "" && req.URL != nil {
			targetHost = req.URL.Host
		}
		bypassed := hostMatchesBypass(targetHost, p.Bypass)
		if !bypassed {
			if p.Offline {
				s.holdBlackhole(client)
				return
			}
			if !first {
				if shouldDrop(p.DropPct) {
					return
				}
				if err := s.applyDelay(s.ctx, p); err != nil {
					return
				}
			}
		}
		first = false
		var keepAlive bool
		if p.Upstream != "" {
			keepAlive = s.forwardHTTPViaUpstream(client, req, p.Upstream, bypassed)
		} else {
			keepAlive = s.forwardHTTPDirect(client, req, bypassed)
		}
		if !keepAlive || req.Close {
			return
		}
		var err error
		req, err = http.ReadRequest(br)
		if err != nil {
			return
		}
	}
}

func (s *ProxyServer) forwardHTTPDirect(client net.Conn, req *http.Request, bypassed bool) bool {
	outReq := req.Clone(s.ctx)
	outReq.RequestURI = ""
	if outReq.URL.Scheme == "" {
		outReq.URL.Scheme = "http"
	}
	if outReq.URL.Host == "" {
		outReq.URL.Host = req.Host
	}
	outReq.Header.Del("Proxy-Connection")
	if !bypassed && outReq.Body != nil {
		outReq.Body = &throttledReadCloser{
			ReadCloser: outReq.Body,
			server:     s,
			down:       false,
		}
	}
	resp, err := s.httpClient.Do(outReq)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
		return false
	}
	defer resp.Body.Close()

	if !bypassed {
		resp.Body = &throttledReadCloser{
			ReadCloser: resp.Body,
			server:     s,
			down:       true,
		}
	}
	if err := resp.Write(client); err != nil {
		return false
	}
	return !req.Close && !resp.Close
}

func (s *ProxyServer) forwardHTTPViaUpstream(client net.Conn, req *http.Request, upstream string, bypassed bool) bool {
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	upConn, err := dialer.DialContext(s.ctx, "tcp", upstream)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
		return false
	}
	s.trackConn(upConn)
	defer func() {
		s.untrackConn(upConn)
		_ = upConn.Close()
	}()
	if !bypassed && req.Body != nil {
		req.Body = &throttledReadCloser{
			ReadCloser: req.Body,
			server:     s,
			down:       false,
		}
	}
	if err := req.WriteProxy(upConn); err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
		return false
	}
	resp, err := http.ReadResponse(bufio.NewReader(upConn), req)
	if err != nil {
		_, _ = io.WriteString(client, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
		return false
	}
	defer resp.Body.Close()
	if !bypassed {
		resp.Body = &throttledReadCloser{
			ReadCloser: resp.Body,
			server:     s,
			down:       true,
		}
	}
	if err := resp.Write(client); err != nil {
		return false
	}
	return !req.Close && !resp.Close
}

type throttledReadCloser struct {
	io.ReadCloser
	server *ProxyServer
	down   bool
}

func (r *throttledReadCloser) Read(p []byte) (int, error) {
	if len(p) > 4096 {
		p = p[:4096]
	}
	n, err := r.ReadCloser.Read(p)
	if n > 0 {
		if werr := r.server.paceBytes(n, r.down); werr != nil {
			return n, werr
		}
	}
	return n, err
}

func (s *ProxyServer) paceBytes(n int, down bool) error {
	p := s.Profile()
	if p.Offline {
		// 切到断网黑洞时阻塞直到恢复或断开
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return s.ctx.Err()
			case <-ticker.C:
				if !s.Profile().Offline {
					return nil
				}
			}
		}
	}
	if down {
		s.downBytes.Add(int64(n))
		return s.downBucket.wait(s.ctx, n, p.DownKBps)
	}
	s.upBytes.Add(int64(n))
	return s.upBucket.wait(s.ctx, n, p.UpKBps)
}

func (s *ProxyServer) throttledCopy(dst io.Writer, src io.Reader, down bool) error {
	buf := make([]byte, 4096)
	for {
		n, rerr := src.Read(buf)
		if n > 0 {
			if err := s.paceBytes(n, down); err != nil {
				return err
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
}

// BackupStore 用于持久化开启弱网前设备原有代理，防止插件异常退出或突然拔线留下残留。
type BackupStore interface {
	SaveThrottleBackup(managedID string, backup Backup) error
	GetThrottleBackup(managedID string) (Backup, bool)
	ClearThrottleBackup(managedID string) error
}

type activeDevice struct {
	serial         string
	managedID      string
	server         *ProxyServer
	prevProxy      string
	prevBypass     string
	bypassModified bool
	fromCLI        bool
}

// Manager 管理每台已连接 Android 设备的独立弱网代理实例与 adb reverse 生命周期。
type Manager struct {
	opMu    sync.Mutex
	mu      sync.Mutex
	devices map[string]*activeDevice
	store   BackupStore
}

func NewManager(store BackupStore) *Manager {
	return &Manager{
		devices: map[string]*activeDevice{},
		store:   store,
	}
}

func readDeviceGlobalProxy(ctx context.Context, bridge androiddevice.Bridge, serial string) (string, error) {
	out, err := bridge.DeviceCommand(ctx, serial, "shell", "settings", "get", "global", "http_proxy")
	if err != nil {
		return "", err
	}
	val := strings.TrimSpace(out)
	if val == "" || val == "null" || val == ":0" {
		return "", nil
	}
	return val, nil
}

// adb shell 会将参数按空格拼接后交由设备端 /system/bin/sh 解析，动态值必须做 POSIX 单引号转义。
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func writeDeviceGlobalProxy(ctx context.Context, bridge androiddevice.Bridge, serial, value string) error {
	target := strings.TrimSpace(value)
	if target == "" {
		target = ":0"
	}
	_, err := bridge.DeviceCommand(ctx, serial, "shell", "settings", "put", "global", "http_proxy", shellQuote(target))
	return err
}

func readDeviceGlobalBypass(ctx context.Context, bridge androiddevice.Bridge, serial string) (string, error) {
	out, err := bridge.DeviceCommand(ctx, serial, "shell", "settings", "get", "global", "global_http_proxy_exclusion_list")
	if err != nil {
		return "", err
	}
	val := strings.TrimSpace(out)
	if val == "" || strings.EqualFold(val, "null") {
		return "", nil
	}
	return val, nil
}

func writeDeviceGlobalBypass(ctx context.Context, bridge androiddevice.Bridge, serial, value string) error {
	target := strings.TrimSpace(value)
	if target == "" {
		_, err := bridge.DeviceCommand(ctx, serial, "shell", "settings", "delete", "global", "global_http_proxy_exclusion_list")
		return err
	}
	_, err := bridge.DeviceCommand(ctx, serial, "shell", "settings", "put", "global", "global_http_proxy_exclusion_list", shellQuote(target))
	return err
}

// Apply 开启或热更新指定设备的弱网限速；若 preset 为 off 则关闭并恢复手机原代理。
func (m *Manager) Apply(ctx context.Context, bridge androiddevice.Bridge, serial, managedID string, profile Profile, fromCLI bool) (Status, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	norm, err := profile.Normalize()
	if err != nil {
		return Status{}, err
	}
	if norm.Preset == PresetOff {
		err := m.stopLocked(ctx, bridge, serial, false)
		return Status{Active: false, Preset: PresetOff}, err
	}

	m.mu.Lock()
	existing := m.devices[serial]
	m.mu.Unlock()
	if existing != nil {
		if len(norm.Bypass) > 0 {
			if !existing.bypassModified {
				prevBypass, berr := readDeviceGlobalBypass(ctx, bridge, serial)
				if berr != nil {
					return Status{}, fmt.Errorf("read device proxy bypass: %w", berr)
				}
				existing.prevBypass = prevBypass
				existing.bypassModified = true
				if m.store != nil && existing.managedID != "" {
					_ = m.store.SaveThrottleBackup(existing.managedID, Backup{
						Port:       existing.server.Port(),
						PrevProxy:  existing.prevProxy,
						PrevBypass: existing.prevBypass,
						BypassSet:  true,
					})
				}
			}
			if werr := writeDeviceGlobalBypass(ctx, bridge, serial, strings.Join(norm.Bypass, ",")); werr != nil {
				return Status{}, fmt.Errorf("apply device proxy bypass failed: %w", werr)
			}
		} else if existing.bypassModified {
			if werr := writeDeviceGlobalBypass(ctx, bridge, serial, existing.prevBypass); werr != nil {
				return Status{}, fmt.Errorf("restore device proxy bypass failed: %w", werr)
			}
			existing.bypassModified = false
			if m.store != nil && existing.managedID != "" {
				_ = m.store.SaveThrottleBackup(existing.managedID, Backup{
					Port:      existing.server.Port(),
					PrevProxy: existing.prevProxy,
				})
			}
		}
		if err := existing.server.SetProfile(norm); err != nil {
			return Status{}, err
		}
		m.mu.Lock()
		if existing == m.devices[serial] && fromCLI {
			existing.fromCLI = true
		}
		m.mu.Unlock()
		return existing.server.Status(), nil
	}

	prevProxy, err := readDeviceGlobalProxy(ctx, bridge, serial)
	if err != nil {
		return Status{}, fmt.Errorf("read device proxy: %w", err)
	}
	var prevBypass string
	bypassModified := len(norm.Bypass) > 0
	var inheritedBackup Backup
	hasInheritedBackup := false
	// 若之前意外残留了旧的 127.0.0.1 弱网代理，继承持久化原始备份并在后续失败时保底保留该备份。
	if m.store != nil && managedID != "" {
		if bk, ok := m.store.GetThrottleBackup(managedID); ok && prevProxy == fmt.Sprintf("127.0.0.1:%d", bk.Port) {
			inheritedBackup = bk
			hasInheritedBackup = true
			prevProxy = bk.PrevProxy
			if bk.BypassSet {
				prevBypass = bk.PrevBypass
				bypassModified = true
			}
		}
	}
	if len(norm.Bypass) > 0 && !(hasInheritedBackup && inheritedBackup.BypassSet) {
		prevBypass, err = readDeviceGlobalBypass(ctx, bridge, serial)
		if err != nil {
			return Status{}, fmt.Errorf("read device proxy bypass: %w", err)
		}
	}

	rollbackBackup := func() {
		if m.store == nil || managedID == "" {
			return
		}
		if hasInheritedBackup {
			_ = m.store.SaveThrottleBackup(managedID, inheritedBackup)
			return
		}
		_ = m.store.ClearThrottleBackup(managedID)
	}

	srv, err := NewProxyServer(norm)
	if err != nil {
		return Status{}, err
	}
	port := srv.Port()
	if m.store != nil && managedID != "" {
		_ = m.store.SaveThrottleBackup(managedID, Backup{
			Port:       port,
			PrevProxy:  prevProxy,
			PrevBypass: prevBypass,
			BypassSet:  bypassModified,
		})
	}
	if _, err := bridge.DeviceCommand(ctx, serial, "reverse", fmt.Sprintf("tcp:%d", port), fmt.Sprintf("tcp:%d", port)); err != nil {
		srv.Close()
		rollbackBackup()
		return Status{}, fmt.Errorf("adb reverse failed: %w", err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	if err := writeDeviceGlobalProxy(ctx, bridge, serial, addr); err != nil {
		_, _ = bridge.DeviceCommand(ctx, serial, "reverse", "--remove", fmt.Sprintf("tcp:%d", port))
		srv.Close()
		rollbackBackup()
		return Status{}, fmt.Errorf("apply device proxy failed: %w", err)
	}
	if len(norm.Bypass) > 0 {
		if err := writeDeviceGlobalBypass(ctx, bridge, serial, strings.Join(norm.Bypass, ",")); err != nil {
			restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			errRestore := writeDeviceGlobalProxy(restoreCtx, bridge, serial, prevProxy)
			_, _ = bridge.DeviceCommand(restoreCtx, serial, "reverse", "--remove", fmt.Sprintf("tcp:%d", port))
			cancel()
			srv.Close()
			if errRestore == nil {
				rollbackBackup()
			}
			return Status{}, fmt.Errorf("apply device proxy bypass failed: %w", err)
		}
	} else if bypassModified {
		if err := writeDeviceGlobalBypass(ctx, bridge, serial, prevBypass); err == nil {
			bypassModified = false
			if m.store != nil && managedID != "" {
				_ = m.store.SaveThrottleBackup(managedID, Backup{
					Port:      port,
					PrevProxy: prevProxy,
				})
			}
		}
	}

	m.mu.Lock()
	if prev := m.devices[serial]; prev != nil {
		prev.server.Close()
	}
	m.devices[serial] = &activeDevice{
		serial:         serial,
		managedID:      managedID,
		server:         srv,
		prevProxy:      prevProxy,
		prevBypass:     prevBypass,
		bypassModified: bypassModified,
		fromCLI:        fromCLI,
	}
	m.mu.Unlock()
	return srv.Status(), nil
}

// Stop 关闭单台设备的弱网模拟并恢复其原代理与 adb reverse。
// onlyIfNotCLI 为 true 时，仅停止由 UI 开启的弱网（避免关闭投屏误停 CLI 自动化测试开启的弱网）。
func (m *Manager) Stop(ctx context.Context, bridge androiddevice.Bridge, serial string, onlyIfNotCLI bool) error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.stopLocked(ctx, bridge, serial, onlyIfNotCLI)
}

func (m *Manager) stopLocked(ctx context.Context, bridge androiddevice.Bridge, serial string, onlyIfNotCLI bool) error {
	m.mu.Lock()
	dev := m.devices[serial]
	if dev == nil || (onlyIfNotCLI && dev.fromCLI) {
		m.mu.Unlock()
		return nil
	}
	delete(m.devices, serial)
	m.mu.Unlock()

	dev.server.Close()
	if bridge == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// 一旦已摘除本地代理，即使调用方 ctx 被取消（例如人工接管或超时）也必须完整还原手机全局代理，避免设备断网。
	restoreCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	errProxy := writeDeviceGlobalProxy(restoreCtx, bridge, serial, dev.prevProxy)
	var errBypass error
	if dev.bypassModified {
		errBypass = writeDeviceGlobalBypass(restoreCtx, bridge, serial, dev.prevBypass)
	}
	_, _ = bridge.DeviceCommand(restoreCtx, serial, "reverse", "--remove", fmt.Sprintf("tcp:%d", dev.server.Port()))
	restoreErr := errors.Join(errProxy, errBypass)
	if restoreErr == nil && m.store != nil && dev.managedID != "" {
		_ = m.store.ClearThrottleBackup(dev.managedID)
	}
	return restoreErr
}

// StopAll 在插件退出时还原所有活跃弱网设备。
func (m *Manager) StopAll(ctx context.Context, bridge androiddevice.Bridge) {
	m.mu.Lock()
	serials := make([]string, 0, len(m.devices))
	for serial := range m.devices {
		serials = append(serials, serial)
	}
	m.mu.Unlock()
	for _, serial := range serials {
		_ = m.Stop(ctx, bridge, serial, false)
	}
}

// ReconcileDevice 在设备上线时自动检测并清理上次异常退出/拔线残留的弱网代理。
func (m *Manager) ReconcileDevice(ctx context.Context, bridge androiddevice.Bridge, serial, managedID string) {
	if bridge == nil || serial == "" || managedID == "" || m.store == nil {
		return
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	m.mu.Lock()
	_, active := m.devices[serial]
	m.mu.Unlock()
	if active {
		return
	}
	bk, ok := m.store.GetThrottleBackup(managedID)
	if !ok || bk.Port <= 0 {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cur, err := readDeviceGlobalProxy(checkCtx, bridge, serial)
	if err != nil {
		return
	}
	if cur == fmt.Sprintf("127.0.0.1:%d", bk.Port) {
		errProxy := writeDeviceGlobalProxy(checkCtx, bridge, serial, bk.PrevProxy)
		var errBypass error
		if bk.BypassSet {
			errBypass = writeDeviceGlobalBypass(checkCtx, bridge, serial, bk.PrevBypass)
		}
		if errProxy == nil && errBypass == nil {
			_, _ = bridge.DeviceCommand(checkCtx, serial, "reverse", "--remove", fmt.Sprintf("tcp:%d", bk.Port))
			_ = m.store.ClearThrottleBackup(managedID)
		}
		return
	}
	if bk.BypassSet {
		// 代理已被人工改走但仍有未清理的旁路备份时，尝试先还原旁路再清理备份。
		if err := writeDeviceGlobalBypass(checkCtx, bridge, serial, bk.PrevBypass); err != nil {
			return
		}
	}
	// 手机代理已不是上次残留值，安全清理过期备份
	_ = m.store.ClearThrottleBackup(managedID)
}

// Status 返回指定设备的弱网状态。
func (m *Manager) Status(serial string) Status {
	m.mu.Lock()
	dev := m.devices[serial]
	m.mu.Unlock()
	if dev == nil {
		return Status{Active: false, Preset: PresetOff}
	}
	return dev.server.Status()
}
