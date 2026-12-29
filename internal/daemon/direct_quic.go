package daemon

import (
	"bufio"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go"

	"posse/internal/mobile"
	"posse/internal/mquic"
	"posse/internal/remote"
	"posse/internal/rpc"
	"posse/internal/tslink"
)

// DesktopPeer 描述一台已配对允许免 SSH 多流 QUIC 直连（posse-desktop/1）的桌面端节点。
type DesktopPeer struct {
	Fingerprint string    `json:"fingerprint"` // 64 位小写 hex Ed25519 公钥指纹
	Label       string    `json:"label,omitempty"`
	AddedAt     time.Time `json:"addedAt"`
}

// DirectIdentityInfo 是 direct.identity RPC 的返回快照（仅含公开指纹与监听地址，不含私钥）。
type DirectIdentityInfo struct {
	Fingerprint   string   `json:"fingerprint"`
	Port          int      `json:"port"`
	Hosts         []string `json:"hosts,omitempty"`
	TSHost        string   `json:"tsHost,omitempty"`
	Listening     bool     `json:"listening"`
	ListenEnabled bool     `json:"listenEnabled"`
	Advertising   bool     `json:"advertising"`
	Peers         int      `json:"peers"`
}

type desktopPeersFile struct {
	Version       int           `json:"version"`
	ListenEnabled bool          `json:"listenEnabled,omitempty"`
	Peers         []DesktopPeer `json:"peers"`
}

type directQUICState struct {
	mu            sync.Mutex
	id            *mquic.DesktopIdentity
	peers         map[string]DesktopPeer
	listenEnabled bool
	conns         map[*quic.Conn]string // conn -> peer fingerprint，便于解除配对或关停时立刻断开
	mdnsAdv       remote.MDNSAdvertiser // 按需开启的局域网 mDNS 广播（默认关闭，到期自动注销）
	mdnsTimer     *time.Timer
	closed        bool
}

type directPeerContextKey struct{}

func withDirectPeerFingerprint(ctx context.Context, fp string) context.Context {
	return context.WithValue(ctx, directPeerContextKey{}, fp)
}

func directPeerFingerprint(ctx context.Context) (string, bool) {
	fp, ok := ctx.Value(directPeerContextKey{}).(string)
	return fp, ok && fp != ""
}

// deskDirectAllowMethod 实施 MF-v2-1 顶层方法白名单门禁：
// 远端免 SSH 多流 QUIC（posse-desktop/1）严禁直通本机全量 rpc.Server，
// 非流式仅放行握手与 desktop 租约/代理入口（业务读写全走 desktop.call + rpc.DesktopMethod），
// 流式仅放行受鉴权的 terminal.attach、session.chat.subscribe、desk.watch.open、desk.watch.drop 与 desk.watch.pull。
func deskDirectAllowMethod(method string, stream bool) bool {
	if stream {
		switch method {
		case "terminal.attach", "session.chat.subscribe", "desk.watch.open", "desk.watch.drop", "desk.watch.pull":
			return true
		default:
			return false
		}
	}
	switch method {
	case "daemon.info",
		"desktop.status", "desktop.take", "desktop.heartbeat", "desktop.release",
		"desktop.call", "desktop.operation", "desktop.operation.cancel", "desktop.operations":
		return true
	default:
		return false
	}
}

func (d *Daemon) desktopPeersPath() string {
	return filepath.Join(d.cfg.Home, "desktop-peers.json")
}

// initDirectQUIC 初始化本机 Ed25519 mTLS 身份并载入已配对桌面节点列表。
func (d *Daemon) initDirectQUIC() {
	id, err := mquic.LoadOrCreateDesktopIdentity(d.cfg.Home)
	if err != nil {
		log.Printf("direct quic: load identity: %v", err)
		return
	}
	peers := map[string]DesktopPeer{}
	listenEnabled := false
	if d.cfg.Home != "" {
		if b, err := os.ReadFile(d.desktopPeersPath()); err == nil {
			var f desktopPeersFile
			if err := json.Unmarshal(b, &f); err == nil && f.Version == 1 {
				listenEnabled = f.ListenEnabled
				for _, p := range f.Peers {
					fp := strings.ToLower(strings.TrimSpace(p.Fingerprint))
					if mquic.ValidFingerprint(fp) {
						p.Fingerprint = fp
						peers[fp] = p
					}
				}
			}
		}
	}
	d.direct.mu.Lock()
	d.direct.id = id
	d.direct.peers = peers
	d.direct.listenEnabled = listenEnabled
	if d.direct.conns == nil {
		d.direct.conns = map[*quic.Conn]string{}
	}
	d.direct.mu.Unlock()
}

func (d *Daemon) directCert() *tls.Certificate {
	d.direct.mu.Lock()
	defer d.direct.mu.Unlock()
	if d.direct.id == nil {
		return nil
	}
	cert := d.direct.id.Cert
	return &cert
}

// directAllowPeer 使用恒定时间比较核验对端 Ed25519 指纹是否属于已配对桌面节点。
func (d *Daemon) directAllowPeer(fp string) bool {
	fp = strings.ToLower(strings.TrimSpace(fp))
	if !mquic.ValidFingerprint(fp) {
		return false
	}
	fpBytes := []byte(fp)
	d.direct.mu.Lock()
	defer d.direct.mu.Unlock()
	for allowed := range d.direct.peers {
		if subtle.ConstantTimeCompare([]byte(allowed), fpBytes) == 1 {
			return true
		}
	}
	return false
}

func (d *Daemon) directHasPeers() bool {
	d.direct.mu.Lock()
	defer d.direct.mu.Unlock()
	return len(d.direct.peers) > 0 || d.direct.listenEnabled
}

func (d *Daemon) saveDesktopPeersLocked() error {
	if d.cfg.Home == "" {
		return nil
	}
	list := make([]DesktopPeer, 0, len(d.direct.peers))
	for _, p := range d.direct.peers {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Fingerprint < list[j].Fingerprint })
	data, err := json.MarshalIndent(desktopPeersFile{
		Version:       1,
		ListenEnabled: d.direct.listenEnabled,
		Peers:         list,
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(d.cfg.Home, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(d.cfg.Home, ".desktop-peers-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, d.desktopPeersPath()); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// serveDesktopQUIC 接管完成 posse-desktop/1 mTLS 握手的连接，将每条双向 QUIC 流并行路由至带白名单门禁的 rpc.Server。
func (d *Daemon) serveDesktopQUIC(qc *quic.Conn) {
	defer qc.CloseWithError(0, "")
	fp, err := mquic.PeerFingerprint(qc)
	if err != nil || !d.directAllowPeer(fp) {
		qc.CloseWithError(1, "unauthorized desktop peer")
		return
	}
	d.direct.mu.Lock()
	if d.direct.closed {
		d.direct.mu.Unlock()
		qc.CloseWithError(0, "host shutting down")
		return
	}
	// SF-2A-2：持锁登记连接时在同一临界区复核 peers，关闭与 direct.peer.rm 之间的 TOCTOU 吊销逃逸窗口。
	if _, stillAllowed := d.direct.peers[fp]; !stillAllowed {
		d.direct.mu.Unlock()
		qc.CloseWithError(1, "peer revoked")
		return
	}
	if d.direct.conns == nil {
		d.direct.conns = map[*quic.Conn]string{}
	}
	d.direct.conns[qc] = fp
	d.direct.mu.Unlock()
	defer func() {
		d.direct.mu.Lock()
		delete(d.direct.conns, qc)
		d.direct.mu.Unlock()
	}()

	baseCtx := withDirectPeerFingerprint(d.daemonCtx(), fp)
	for {
		st, err := qc.AcceptStream(qc.Context())
		if err != nil {
			return
		}
		srv := d.rpcSrv
		if srv == nil {
			st.CancelRead(0)
			_ = st.Close()
			continue
		}
		go srv.ServeConnWithFilter(baseCtx, mquic.StreamConn(qc, st), deskDirectAllowMethod)
	}
}

// closeDirectQUIC 在 daemon 关闭前主动向所有在线桌面直连对端发关闭帧并停掉按需 mDNS，避免对端空等空闲超时。
func (d *Daemon) closeDirectQUIC() {
	d.direct.mu.Lock()
	d.direct.closed = true
	conns := make([]*quic.Conn, 0, len(d.direct.conns))
	for qc := range d.direct.conns {
		conns = append(conns, qc)
	}
	d.direct.conns = nil
	adv := d.direct.mdnsAdv
	d.direct.mdnsAdv = nil
	if d.direct.mdnsTimer != nil {
		d.direct.mdnsTimer.Stop()
		d.direct.mdnsTimer = nil
	}
	d.direct.mu.Unlock()
	if adv != nil {
		_ = adv.Close()
	}
	for _, qc := range conns {
		qc.CloseWithError(0, "host shutting down")
	}
}

func (d *Daemon) registerDirect(srv *rpc.Server) {
	srv.Handle("direct.identity", d.directIdentityRPC)
	srv.Handle("direct.peer.add", d.directPeerAddRPC)
	srv.Handle("direct.peer.list", d.directPeerListRPC)
	srv.Handle("direct.peer.rm", d.directPeerRmRPC)
	srv.Handle("direct.listen.set", d.directListenSetRPC)
	srv.Handle("direct.mdns.advertise", d.directMDNSAdvertiseRPC)
	srv.Handle("direct.mdns.browse", d.directMDNSBrowseRPC)
	srv.HandleStream("direct.ts.udp", d.directTSUDPRPC)
	srv.Handle("desk.outgoingWatch.set", d.deskOutgoingWatchSetRPC)
}

func (d *Daemon) directIdentityRPC(_ context.Context, _ json.RawMessage) (any, error) {
	d.direct.mu.Lock()
	id := d.direct.id
	peers := len(d.direct.peers)
	listenEnabled := d.direct.listenEnabled
	advertising := d.direct.mdnsAdv != nil
	d.direct.mu.Unlock()
	if id == nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "desktop direct identity is not initialized")
	}
	port := 0
	if d.mobile != nil {
		port = d.mobile.QUICPort()
	}
	var tsHost string
	if d.ts != nil && d.ts.IsRunning() {
		if ip, ok := d.ts.IPv4(); ok {
			tsHost = ip.String()
		}
	}
	var hosts []string
	if port > 0 {
		hosts = mobile.LocalEndpoints()
	}
	return DirectIdentityInfo{
		Fingerprint:   id.Fingerprint,
		Port:          port,
		Hosts:         hosts,
		TSHost:        tsHost,
		Listening:     port > 0,
		ListenEnabled: listenEnabled,
		Advertising:   advertising,
		Peers:         peers,
	}, nil
}

func (d *Daemon) directPeerAddRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.allowLocalAdmin(ctx, "direct.peer.add"); err != nil {
		return nil, err
	}
	var p struct {
		Fingerprint string `json:"fingerprint"`
		Label       string `json:"label,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	fp := strings.ToLower(strings.TrimSpace(p.Fingerprint))
	if !mquic.ValidFingerprint(fp) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid Ed25519 fingerprint (expected 64 hex chars)")
	}
	label := strings.TrimSpace(p.Label)
	if len(label) > 128 {
		label = label[:128]
	}
	peer := DesktopPeer{
		Fingerprint: fp,
		Label:       label,
		AddedAt:     time.Now().UTC(),
	}
	d.direct.mu.Lock()
	if d.direct.peers == nil {
		d.direct.peers = map[string]DesktopPeer{}
	}
	d.direct.peers[fp] = peer
	err := d.saveDesktopPeersLocked()
	d.direct.mu.Unlock()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save desktop peers: %v", err)
	}
	if d.mobile != nil {
		if lerr := d.mobile.EnsureDesktopListening(); lerr != nil {
			log.Printf("direct quic: ensure listening: %v", lerr)
		}
	}
	return peer, nil
}

func (d *Daemon) directPeerListRPC(ctx context.Context, _ json.RawMessage) (any, error) {
	if err := d.allowLocalAdmin(ctx, "direct.peer.list"); err != nil {
		return nil, err
	}
	d.direct.mu.Lock()
	list := make([]DesktopPeer, 0, len(d.direct.peers))
	for _, p := range d.direct.peers {
		list = append(list, p)
	}
	d.direct.mu.Unlock()
	sort.Slice(list, func(i, j int) bool { return list[i].Fingerprint < list[j].Fingerprint })
	return map[string]any{"peers": list}, nil
}

func (d *Daemon) directPeerRmRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.allowLocalAdmin(ctx, "direct.peer.rm"); err != nil {
		return nil, err
	}
	var p struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	fp := strings.ToLower(strings.TrimSpace(p.Fingerprint))
	if !mquic.ValidFingerprint(fp) {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid Ed25519 fingerprint")
	}
	d.direct.mu.Lock()
	if _, ok := d.direct.peers[fp]; !ok {
		d.direct.mu.Unlock()
		return nil, rpc.Errorf(rpc.CodeNotFound, "desktop peer %s not found", fp[:12])
	}
	delete(d.direct.peers, fp)
	err := d.saveDesktopPeersLocked()
	// 吊销立刻生效：主动断开该指纹对应的现有直连 QUIC 会话。
	var revoke []*quic.Conn
	for qc, peerFP := range d.direct.conns {
		if peerFP == fp {
			revoke = append(revoke, qc)
		}
	}
	d.direct.mu.Unlock()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save desktop peers: %v", err)
	}
	for _, qc := range revoke {
		qc.CloseWithError(1, "peer revoked")
	}
	return map[string]any{"removed": fp}, nil
}

func (d *Daemon) directListenSetRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.allowLocalAdmin(ctx, "direct.listen.set"); err != nil {
		return nil, err
	}
	var p struct {
		Enabled bool `json:"enabled"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	d.direct.mu.Lock()
	d.direct.listenEnabled = p.Enabled
	saveErr := d.saveDesktopPeersLocked()
	d.direct.mu.Unlock()
	if saveErr != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "save direct listen state: %v", saveErr)
	}
	if p.Enabled && d.mobile != nil {
		if err := d.mobile.EnsureDesktopListening(); err != nil {
			return nil, rpc.Errorf(rpc.CodeInternal, "start direct listener: %v", err)
		}
	}
	return d.directIdentityRPC(ctx, nil)
}

// directMDNSAdvertiseRPC 按需启停局域网匿名 mDNS 广播（默认关闭，仅在配对窗口期开启并在 TTL 到期后自动关闭）。
func (d *Daemon) directMDNSAdvertiseRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.allowLocalAdmin(ctx, "direct.mdns.advertise"); err != nil {
		return nil, err
	}
	var p struct {
		Enabled bool `json:"enabled"`
		TTLSec  int  `json:"ttlSec,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if !p.Enabled {
		d.direct.mu.Lock()
		adv := d.direct.mdnsAdv
		d.direct.mdnsAdv = nil
		if d.direct.mdnsTimer != nil {
			d.direct.mdnsTimer.Stop()
			d.direct.mdnsTimer = nil
		}
		d.direct.mu.Unlock()
		if adv != nil {
			_ = adv.Close()
		}
		return map[string]any{"advertising": false}, nil
	}
	if d.mobile == nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "mobile/quic server unavailable")
	}
	if err := d.mobile.EnsureDesktopListening(); err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "start direct listener: %v", err)
	}
	port := d.mobile.QUICPort()
	if port <= 0 {
		return nil, rpc.Errorf(rpc.CodeInternal, "direct QUIC port unavailable")
	}
	ttl := time.Duration(p.TTLSec) * time.Second
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	if ttl > 5*time.Minute {
		ttl = 5 * time.Minute
	}
	adv, err := remote.StartMDNSAdvertiser(port, "")
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
	d.direct.mu.Lock()
	if d.direct.closed {
		d.direct.mu.Unlock()
		_ = adv.Close()
		return nil, rpc.Errorf(rpc.CodeRestarting, "daemon is shutting down")
	}
	prev := d.direct.mdnsAdv
	if d.direct.mdnsTimer != nil {
		d.direct.mdnsTimer.Stop()
	}
	d.direct.mdnsAdv = adv
	d.direct.mdnsTimer = time.AfterFunc(ttl, func() {
		d.direct.mu.Lock()
		var toClose remote.MDNSAdvertiser
		if d.direct.mdnsAdv == adv {
			toClose = adv
			d.direct.mdnsAdv = nil
			d.direct.mdnsTimer = nil
		}
		d.direct.mu.Unlock()
		if toClose != nil {
			_ = toClose.Close()
		}
	})
	d.direct.mu.Unlock()
	if prev != nil {
		_ = prev.Close()
	}
	return map[string]any{
		"advertising": true,
		"anonId":      adv.AnonID(),
		"port":        port,
		"ttlSec":      int(ttl.Seconds()),
	}, nil
}

// directMDNSBrowseRPC 在有界超时内扫描局域网按需开启的 _posse-desk._udp 匿名服务。
func (d *Daemon) directMDNSBrowseRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.allowLocalAdmin(ctx, "direct.mdns.browse"); err != nil {
		return nil, err
	}
	var p struct {
		TimeoutMs int `json:"timeoutMs,omitempty"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
	}
	timeout := time.Duration(p.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	if timeout < 300*time.Millisecond {
		timeout = 300 * time.Millisecond
	}
	if timeout > 5*time.Second {
		timeout = 5 * time.Second
	}
	bctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	services, err := remote.BrowseMDNS(bctx)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "%v", err)
	}
	if services == nil {
		services = []remote.MDNSService{}
	}
	return map[string]any{"services": services}, nil
}

// directTSUDPRPC 为本机 GUI 进程提供受限的内置 Tailscale（tsnet）UDP 数据报转发桥（SF-2A-R2）：
// 仅限本机 Unix Socket 非终端进程调用，且仅允许目标地址为 Tailscale CGNAT IPv4（100.64.0.0/10），
// 使未安装系统 Tailscale.app、仅开启 Posse 内置用户态 tslink 的控端 Mac 也能免 SSH 直连 Tailnet 节点。
func (d *Daemon) directTSUDPRPC(ctx context.Context, raw json.RawMessage, conn net.Conn, br *bufio.Reader) error {
	if err := d.allowLocalAdmin(ctx, "direct.ts.udp"); err != nil {
		return err
	}
	var p struct {
		Target string `json:"target"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return err
	}
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(p.Target))
	if err != nil || !tslink.IsTailscaleIPString(host) {
		return rpc.Errorf(rpc.CodeBadRequest, "target must be a valid Tailscale IPv4 host:port")
	}
	portNum, err := strconv.Atoi(portStr)
	if err != nil || portNum < 1 || portNum > 65535 {
		return rpc.Errorf(rpc.CodeBadRequest, "invalid target port")
	}
	targetAddr, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(host, portStr))
	if err != nil {
		return rpc.Errorf(rpc.CodeBadRequest, "invalid target address: %v", err)
	}
	d.tsMu.Lock()
	node := d.ts
	d.tsMu.Unlock()
	if node == nil || !node.IsRunning() {
		return rpc.Errorf(rpc.CodeNotFound, "embedded Tailscale is not running")
	}
	pc, err := node.ListenPacket(0)
	if err != nil {
		return rpc.Errorf(rpc.CodeInternal, "tslink udp listen: %v", err)
	}
	defer pc.Close()

	rpc.WriteResult(conn, map[string]any{"ok": true, "local": pc.LocalAddr().String()})

	reader := br
	if reader == nil {
		reader = bufio.NewReader(conn)
	}
	done := make(chan struct{})
	var closeOnce sync.Once
	stopAll := func() {
		closeOnce.Do(func() {
			close(done)
			_ = pc.Close()
			_ = conn.Close()
		})
	}
	defer stopAll()
	go func() {
		select {
		case <-ctx.Done():
			stopAll()
		case <-done:
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	// 本地 Unix 流 -> tsnet UDP（每帧 2 字节大端长度 + UDP 载荷）
	go func() {
		defer wg.Done()
		defer stopAll()
		var hdr [2]byte
		buf := make([]byte, 65535)
		for {
			if _, err := io.ReadFull(reader, hdr[:]); err != nil {
				return
			}
			n := int(binary.BigEndian.Uint16(hdr[:]))
			if n == 0 {
				continue
			}
			if _, err := io.ReadFull(reader, buf[:n]); err != nil {
				return
			}
			if _, err := pc.WriteTo(buf[:n], targetAddr); err != nil {
				return
			}
		}
	}()
	// tsnet UDP -> 本地 Unix 流
	go func() {
		defer wg.Done()
		defer stopAll()
		buf := make([]byte, 2+65535)
		for {
			n, from, err := pc.ReadFrom(buf[2:])
			if err != nil {
				return
			}
			if u, ok := from.(*net.UDPAddr); ok && (!u.IP.Equal(targetAddr.IP) || u.Port != targetAddr.Port) {
				continue
			}
			if n == 0 || n > 65535 {
				continue
			}
			binary.BigEndian.PutUint16(buf[:2], uint16(n))
			if _, err := conn.Write(buf[:2+n]); err != nil {
				return
			}
		}
	}()
	wg.Wait()
	return nil
}

// deskCheckReverseLoop 实现 NH-4 反向控制防环：
// 仅拦截远程桌面画面观看（desk.watch.open）形成 A→B→A 无限套娃，绝不阻碍工作台终端或文件双向并发访问；
// 若调用方显式传入 allowLoop=true（二次确认后）或带本机环回窗口排除列表则放行。
func (d *Daemon) deskCheckReverseLoop(callerInstanceID, callerFingerprint string, excludeWindows []uint32, allowLoop bool) error {
	if allowLoop {
		return nil
	}
	if callerInstanceID != "" && d.instanceID != "" && callerInstanceID == d.instanceID && len(excludeWindows) == 0 {
		return rpc.Errorf("desk_loop", "reverse desktop watch loop detected; confirm with allowLoop")
	}
	fp := strings.ToLower(strings.TrimSpace(callerFingerprint))
	d.desk.mu.Lock()
	defer d.desk.mu.Unlock()
	if len(d.desk.outgoingWatchPeers) == 0 {
		return nil
	}
	if callerInstanceID != "" && d.desk.outgoingWatchPeers[callerInstanceID] > 0 {
		return rpc.Errorf("desk_loop", "reverse desktop watch loop detected; confirm with allowLoop")
	}
	if fp != "" && d.desk.outgoingWatchPeers[fp] > 0 {
		return rpc.Errorf("desk_loop", "reverse desktop watch loop detected; confirm with allowLoop")
	}
	return nil
}

// deskSetOutgoingWatch 登记或解除本机正在主动观看的远端主机标识（instanceID / fingerprint），供 NH-4 防环检查使用。
func (d *Daemon) deskSetOutgoingWatch(peerKey string, active bool) error {
	key := strings.TrimSpace(peerKey)
	if key == "" {
		return errors.New("peer key required")
	}
	if mquic.ValidFingerprint(strings.ToLower(key)) {
		key = strings.ToLower(key)
	}
	d.desk.mu.Lock()
	defer d.desk.mu.Unlock()
	if d.desk.outgoingWatchPeers == nil {
		d.desk.outgoingWatchPeers = map[string]int{}
	}
	if active {
		d.desk.outgoingWatchPeers[key]++
	} else {
		if cur := d.desk.outgoingWatchPeers[key]; cur <= 1 {
			delete(d.desk.outgoingWatchPeers, key)
		} else {
			d.desk.outgoingWatchPeers[key] = cur - 1
		}
	}
	return nil
}

func (d *Daemon) deskOutgoingWatchSetRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.allowLocalAdmin(ctx, "desk.outgoingWatch.set"); err != nil {
		return nil, err
	}
	var p struct {
		PeerKey string `json:"peerKey"`
		Active  bool   `json:"active"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	if err := d.deskSetOutgoingWatch(p.PeerKey, p.Active); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	return map[string]any{"ok": true}, nil
}
