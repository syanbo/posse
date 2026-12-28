package mobile

import (
	"context"
	"crypto/tls"
	"errors"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/quic-go/quic-go"

	"posse/internal/deskrelay"
	"posse/internal/mquic"
)

// relayKeepalive 是向中转重发登记的间隔。家用路由器的 UDP 映射常见 30 秒就回收。
const relayKeepalive = 10 * time.Second

// TSProvider 向手机服务提供可选的内置 Tailscale（tsnet）节点监听能力。
type TSProvider interface {
	IP() string
	Generation() uint64
	ListenPacket(port int) (net.PacketConn, error)
	ListenTCP(port int) (net.Listener, error)
}

// QUICOptions 由常驻进程给。Relay 每次用到时调用（读 desk.json，改了不用重启），返回中转地址和登记用的密钥；
// ListenOut 开绑在物理网卡上的 socket，绕开接管默认路由的代理，为空或失败时照系统路由走；
// Tailscale 提供可选的内置 Tailscale 节点，在同端口同时开放 QUIC 与首次扫码用的 WebSocket；
// DesktopCert / AllowDesktopPeer / HasDesktopPeers / OnDesktopConn 用于在共享 UDP 端口上经 ALPN 分流
// Mac-to-Mac 免 SSH 多流 mTLS QUIC（posse-desktop/1），不影响手机单流协议（posse-mobile/1）。
type QUICOptions struct {
	Relay            func() deskrelay.Config
	ListenOut        func() (*net.UDPConn, error)
	Tailscale        TSProvider
	DesktopCert      *tls.Certificate
	AllowDesktopPeer func(fingerprint string) bool
	HasDesktopPeers  func() bool
	OnDesktopConn    func(qc *quic.Conn)
}

// quicState 是手机服务的 QUIC 这一侧：局域网上和 WebSocket 同一个端口号的 UDP，
// 加上可选的内置 Tailscale 监听（QUIC + TCP WS），以及每台手机一个登记在中转上的出口 socket。
type quicState struct {
	mu       sync.Mutex
	opts     QUICOptions
	tls      *tls.Config
	resetKey *quic.StatelessResetKey
	port     int
	closed   bool
	lan      *quic.Transport

	tsTr      *quic.Transport
	tsLN      net.Listener
	tsIP      string
	tsGen     uint64
	tsRetry   *time.Timer
	tsCloseWg sync.WaitGroup

	// 中转按令牌配对两端、一个令牌只记一台手机的地址，所以每台手机（设备 ID）各用一个令牌和 socket，
	// 共用一个时两台手机会互相抢走对方的包。第一次调 posse.quic 时开，解除配对、换了中转地址或密钥时关
	relayAt       deskrelay.Config
	relays        map[string]*relayPath
	retiredRelays []time.Time // 已关闭但中转服务端尚在 2 分钟空闲回收窗口内的估算占位，防止短期高频签发打满 16 上限
	relayCooldown time.Duration
	maxRelaySlots int
}

const (
	defaultRelayCooldown = 2*time.Minute + 5*time.Second
	defaultMaxRelaySlots = 12
)

var errRelayCapacity = errors.New("too many recent pairing attempts; wait a moment and try again")

type relayPath struct {
	token []byte
	rc    *mquic.RelayConn
	tr    *quic.Transport
}

func (p *relayPath) close() {
	p.tr.Close()
	p.rc.Close()
}

// SetQUIC 在 Start 之前调用。不调用时只有局域网 QUIC。
func (s *Server) SetQUIC(o QUICOptions) {
	s.q.mu.Lock()
	s.q.opts = o
	s.q.mu.Unlock()
}

func (q *quicState) quicConfigLocked(ts bool) *quic.Config {
	if q.opts.DesktopCert != nil && q.opts.AllowDesktopPeer != nil {
		if ts {
			return mquic.DesktopTSConfig()
		}
		return mquic.DesktopConfig()
	}
	if ts {
		return mquic.MobileTSConfig()
	}
	return mquic.MobileConfig()
}

func (s *Server) statelessResetKeyLocked() *quic.StatelessResetKey {
	if s.q.resetKey == nil {
		var seed []byte
		if s.pair != nil {
			seed = s.pair.priv[:]
		}
		s.q.resetKey = mquic.DeriveStatelessResetKey(seed)
	}
	return s.q.resetKey
}

// startQUIC 在 WebSocket 监听上之后调用（调用方持有 s.mu）。开不了只记日志：手机还能走 WebSocket。
// 宿主 UDP 监听失败时不跳过内置 Tailscale 的独立 UDP/TCP 监听。
func (s *Server) startQUIC(port int, httpSrv *http.Server) {
	q := &s.q
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.port != 0 {
		return
	}
	q.port = port
	cfg, err := mquic.ServerTLS()
	if err != nil {
		log.Printf("mobile: quic: %v", err)
	} else {
		if q.opts.DesktopCert != nil && q.opts.AllowDesktopPeer != nil && len(cfg.Certificates) > 0 {
			cfg = mquic.SharedServerTLS(cfg.Certificates[0], q.opts.DesktopCert, q.opts.AllowDesktopPeer)
		}
		q.tls = cfg
		pc, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
		if err != nil {
			log.Printf("mobile: quic: listen on udp %d: %v", port, err)
		} else {
			tr := &quic.Transport{Conn: pc, StatelessResetKey: s.statelessResetKeyLocked()}
			ln, err := tr.Listen(q.tls, q.quicConfigLocked(false))
			if err != nil {
				tr.Close()
				pc.Close()
				log.Printf("mobile: quic: %v", err)
			} else {
				q.lan = tr
				go s.acceptQUIC(ln, nil)
				log.Printf("mobile: quic listening on %s", pc.LocalAddr())
			}
		}
		s.openRelaysLocked()
	}
	s.syncTailscaleLocked(httpSrv)
}

// markClosing 在 Server.Close 开始时立即置上关闭标记，阻止关停期间的回调再打开新的 TS 监听。
func (s *Server) markClosing() {
	s.q.mu.Lock()
	s.q.closed = true
	s.q.mu.Unlock()
}

// TailscaleChanged 在内置 Tailscale 状态变为运行/拿到新 IP 或停止后调用，同步同端口监听。
func (s *Server) TailscaleChanged() {
	s.mu.Lock()
	httpSrv := s.srv
	s.mu.Unlock()
	s.q.mu.Lock()
	defer s.q.mu.Unlock()
	if s.q.closed || s.q.port <= 0 {
		return
	}
	s.syncTailscaleLocked(httpSrv)
}

func (s *Server) closeTailscaleLocked() {
	q := &s.q
	if q.tsRetry != nil {
		q.tsRetry.Stop()
		q.tsRetry = nil
	}
	if q.tsTr != nil {
		q.tsTr.Close()
		if q.tsTr.Conn != nil {
			q.tsTr.Conn.Close()
		}
		q.tsTr = nil
	}
	if q.tsLN != nil {
		q.tsLN.Close()
		q.tsLN = nil
	}
	q.tsIP = ""
	q.tsGen = 0
}

// tsRetryDelay 是 TS 监听局部失败或异常退出后的补开延迟，测试可调小。
var tsRetryDelay = 3 * time.Second

func (s *Server) scheduleTailscaleRetryLocked() {
	q := &s.q
	if q.closed || q.tsRetry != nil {
		return
	}
	q.tsRetry = time.AfterFunc(tsRetryDelay, func() {
		s.q.mu.Lock()
		q.tsRetry = nil
		closed := q.closed
		s.q.mu.Unlock()
		if !closed {
			s.TailscaleChanged()
		}
	})
}

// syncTailscaleLocked 在持有 q.mu 时按当前内置 Tailscale 的 (IP, Generation) 独立管理 UDP QUIC 和 TCP WS 监听。
// 一路失败不影响另一路，且在后续 TailscaleChanged、Pair/quicInfo 调用或退避定时器触发时自动补开；
// 监听异常退出时主动释放底层 Transport/PacketConn/Listener，防止端口或 netstack 登记泄漏。
func (s *Server) syncTailscaleLocked(httpSrv *http.Server) {
	q := &s.q
	if q.closed {
		return
	}
	ts := q.opts.Tailscale
	ip := ""
	var gen uint64
	if ts != nil {
		ip = strings.TrimSpace(ts.IP())
		gen = ts.Generation()
	}
	if ip == "" || q.port <= 0 {
		s.closeTailscaleLocked()
		return
	}
	if q.tsIP != ip || q.tsGen != gen {
		s.closeTailscaleLocked()
		q.tsIP = ip
		q.tsGen = gen
	}

	needRetry := false

	// 1. 独立启动/恢复 TS UDP QUIC 监听
	if q.tsTr == nil && q.tls != nil {
		pc, err := ts.ListenPacket(q.port)
		if err != nil {
			log.Printf("mobile: tailscale quic listen on %s:%d: %v", ip, q.port, err)
			needRetry = true
		} else {
			tr := &quic.Transport{Conn: pc, StatelessResetKey: s.statelessResetKeyLocked()}
			ln, err := tr.Listen(q.tls, q.quicConfigLocked(true))
			if err != nil {
				tr.Close()
				pc.Close()
				log.Printf("mobile: tailscale quic serve: %v", err)
				needRetry = true
			} else {
				q.tsTr = tr
				q.tsCloseWg.Add(1)
				go func(tr *quic.Transport, pc net.PacketConn, ln *quic.Listener) {
					defer s.q.tsCloseWg.Done()
					s.acceptQUIC(ln, nil)
					s.q.mu.Lock()
					mine := s.q.tsTr == tr
					if mine {
						s.q.tsTr = nil
					}
					s.q.mu.Unlock()
					// quic.Transport 遇到不可恢复错误时不会关闭外部 PacketConn，先释放完毕再安排重试与结束关闭等待
					tr.Close()
					pc.Close()
					if mine {
						s.q.mu.Lock()
						if !s.q.closed && s.q.tsIP != "" && s.q.tsTr == nil {
							s.scheduleTailscaleRetryLocked()
						}
						s.q.mu.Unlock()
					}
				}(tr, pc, ln)
				log.Printf("mobile: tailscale quic listening on %s:%d", ip, q.port)
			}
		}
	}

	// 2. 独立启动/恢复 TS TCP WebSocket 监听（供官方 Tailscale 手机首次扫码）
	if q.tsLN == nil && httpSrv != nil {
		tcpLN, err := ts.ListenTCP(q.port)
		if err != nil {
			log.Printf("mobile: tailscale tcp listen on %s:%d: %v", ip, q.port, err)
			needRetry = true
		} else {
			q.tsLN = tcpLN
			q.tsCloseWg.Add(1)
			go func(ln net.Listener) {
				defer s.q.tsCloseWg.Done()
				_ = httpSrv.Serve(ln)
				s.q.mu.Lock()
				mine := s.q.tsLN == ln
				if mine {
					s.q.tsLN = nil
				}
				s.q.mu.Unlock()
				ln.Close()
				if mine {
					s.q.mu.Lock()
					if !s.q.closed && s.q.tsIP != "" && s.q.tsLN == nil {
						s.scheduleTailscaleRetryLocked()
					}
					s.q.mu.Unlock()
				}
			}(tcpLN)
			log.Printf("mobile: tailscale ws listening on %s:%d", ip, q.port)
		}
	}

	if needRetry {
		s.scheduleTailscaleRetryLocked()
	} else if q.tsRetry != nil && q.tsTr != nil && q.tsLN != nil {
		// 只有两路都已恢复时才取消共享重试定时器，避免仅补 UDP 的调用误取消待重试的 TCP
		q.tsRetry.Stop()
		q.tsRetry = nil
	}
}

func prependUniqueHost(ip string, locals []string) []string {
	if ip == "" || !IsTailscale(ip) {
		return locals
	}
	out := make([]string, 0, 1+len(locals))
	out = append(out, ip)
	for _, h := range locals {
		if h != ip {
			out = append(out, h)
		}
	}
	return out
}

// pairEndpoints 仅在 TS TCP WS 确实正在监听时才把内置 Tailscale IP 放入配对码首选列表。
func (s *Server) pairEndpoints() []string {
	s.q.mu.Lock()
	tsIP := ""
	if s.q.tsLN != nil {
		tsIP = s.q.tsIP
	}
	s.q.mu.Unlock()
	return prependUniqueHost(tsIP, s.localAddrs())
}

// openRelaysLocked 给拿过令牌的手机都开好中转出口：常驻进程重启、交接后，或改了中转设置，
// 不在局域网的手机要靠它们连回来，等不到手机先调 posse.quic。调用时持有 q.mu。
func (s *Server) openRelaysLocked() {
	if s.q.closed {
		return
	}
	s.syncRelayLocked()
	for _, id := range s.pair.relayDevices() {
		s.relayLocked(id)
	}
}

// RelayChanged 在改了 desk.json 的中转设置后调用，按新设置重开中转出口。
func (s *Server) RelayChanged() {
	s.q.mu.Lock()
	defer s.q.mu.Unlock()
	if s.q.tls != nil {
		s.openRelaysLocked()
	}
}

func (s *Server) pruneRetiredRelaysLocked(now time.Time) {
	q := &s.q
	if len(q.retiredRelays) == 0 {
		return
	}
	cooldown := q.relayCooldown
	if cooldown <= 0 {
		cooldown = defaultRelayCooldown
	}
	cutoff := now.Add(-cooldown)
	keep := q.retiredRelays[:0]
	for _, ts := range q.retiredRelays {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	q.retiredRelays = keep
}

func (s *Server) relaySlotLimitLocked() int {
	if s.q.maxRelaySlots > 0 {
		return s.q.maxRelaySlots
	}
	return defaultMaxRelaySlots
}

// syncRelayLocked 重读中转设置，变了就关掉所有中转出口。调用时持有 q.mu。
func (s *Server) syncRelayLocked() deskrelay.Config {
	q := &s.q
	var cfg deskrelay.Config
	if q.opts.Relay != nil {
		cfg = q.opts.Relay()
	}
	if cfg != q.relayAt {
		now := time.Now()
		for _, p := range q.relays {
			p.close()
			if q.relayAt.Relay != "" && q.relayAt.Relay == cfg.Relay {
				q.retiredRelays = append(q.retiredRelays, now)
			}
		}
		if q.relayAt.Relay != cfg.Relay {
			q.retiredRelays = nil
		}
		q.relays, q.relayAt = nil, cfg
	}
	return cfg
}

// relayLocked 返回这台手机的中转出口，没有就开一个。没配中转或开不了时为 nil，开不了的下次再试。
// 调用时持有 q.mu。
func (s *Server) relayLocked(device string) *relayPath {
	rp, _ := s.relayLockedWithErr(device, false)
	return rp
}

// relayLockedWithErr 在 checkCap 为真时结合中转 2 分钟冷却估算名额做有界准入，避免高频签发撞满中转 16 上限。
func (s *Server) relayLockedWithErr(device string, checkCap bool) (*relayPath, error) {
	q := &s.q
	if q.closed {
		return nil, nil
	}
	cfg := s.syncRelayLocked()
	addr := cfg.Relay
	if addr == "" || q.tls == nil {
		return nil, nil
	}
	if p := q.relays[device]; p != nil {
		return p, nil
	}
	if checkCap {
		now := time.Now()
		s.pruneRetiredRelaysLocked(now)
		if len(q.relays)+len(q.retiredRelays) >= s.relaySlotLimitLocked() {
			return nil, errRelayCapacity
		}
	}
	token := s.pair.relayToken(device)
	if token == nil {
		return nil, errors.New("relay is unavailable")
	}
	raddr, err := net.ResolveUDPAddr("udp4", addr)
	if err != nil {
		log.Printf("mobile: quic relay %s: %v", addr, err)
		return nil, errors.New("relay is unavailable")
	}
	var out *net.UDPConn
	if q.opts.ListenOut != nil {
		if out, err = q.opts.ListenOut(); err != nil {
			log.Printf("mobile: quic: no physical interface for relay, using system route: %v", err)
		}
	}
	if out == nil {
		if out, err = net.ListenUDP("udp4", nil); err != nil {
			log.Printf("mobile: quic relay: %v", err)
			return nil, errors.New("relay is unavailable")
		}
	}
	rc := mquic.NewRelayConn(out, raddr, deskrelay.RoleMac, token, cfg.Credential(), relayKeepalive)
	var lastPunch atomic.Int64
	rc.OnPeerPunch = func(from *net.UDPAddr) {
		// 手机连发几十个，只记每次打洞的第一个
		if now := time.Now().UnixNano(); now-lastPunch.Swap(now) > int64(10*time.Second) {
			log.Printf("mobile: punch: packet from phone %s reached the mac", from)
		}
	}
	tr := &quic.Transport{Conn: rc, StatelessResetKey: s.statelessResetKeyLocked()}
	ln, err := tr.Listen(q.tls, q.quicConfigLocked(false))
	if err != nil {
		rc.Close()
		log.Printf("mobile: quic relay: %v", err)
		return nil, errors.New("relay is unavailable")
	}
	p := &relayPath{token: token, rc: rc, tr: tr}
	if q.relays == nil {
		q.relays = map[string]*relayPath{}
	}
	q.relays[device] = p
	go s.acceptQUIC(ln, raddr)
	log.Printf("mobile: quic registered at relay %s (%d phones)", addr, len(q.relays))
	return p, nil
}

// dropRelays 关掉这些设备的中转出口（解除配对、并进同一台手机的旧 token、票据淘汰/过期）。
func (s *Server) dropRelays(ids []string) {
	q := &s.q
	q.mu.Lock()
	defer q.mu.Unlock()
	now := time.Now()
	s.pruneRetiredRelaysLocked(now)
	for _, id := range ids {
		if p := q.relays[id]; p != nil {
			p.close()
			delete(q.relays, id)
			q.retiredRelays = append(q.retiredRelays, now)
		}
	}
}

// dropRelayIfSame 仅当当前登记的出口仍为本次等待关联的同一实例时关闭，避免误杀期间经 RelayChanged 重建的新出口。
func (s *Server) dropRelayIfSame(id string, target *relayPath) {
	if target == nil {
		return
	}
	q := &s.q
	q.mu.Lock()
	defer q.mu.Unlock()
	if cur := q.relays[id]; cur == target {
		now := time.Now()
		s.pruneRetiredRelaysLocked(now)
		cur.close()
		delete(q.relays, id)
		q.retiredRelays = append(q.retiredRelays, now)
	}
}

func (s *Server) closeQUIC() {
	q := &s.q
	q.mu.Lock()
	q.closed = true
	s.closeTailscaleLocked()
	if q.lan != nil {
		q.lan.Close()
		q.lan.Conn.Close()
		q.lan = nil
	}
	for _, p := range q.relays {
		p.close()
	}
	q.relays, q.relayAt = nil, deskrelay.Config{}
	q.mu.Unlock()
	// 等待异常退出协程把外部 TS PacketConn / Listener 释放完毕，保证 Close 返回后端口已释放
	q.tsCloseWg.Wait()
}

// acceptQUIC 接受连接。relay 不为空时这是中转出口：从中转来的是经中转，别的地址是打洞直连。
func (s *Server) acceptQUIC(ln *quic.Listener, relay *net.UDPAddr) {
	for {
		qc, err := ln.Accept(context.Background())
		if err != nil {
			return
		}
		via := "lan"
		if relay != nil {
			via = "direct (punched)"
			if a, ok := qc.RemoteAddr().(*net.UDPAddr); ok && a.IP.Equal(relay.IP) && a.Port == relay.Port {
				via = "relay"
			}
		}
		if qc.ConnectionState().TLS.NegotiatedProtocol == mquic.DesktopALPN {
			s.q.mu.Lock()
			onDesktop := s.q.opts.OnDesktopConn
			s.q.mu.Unlock()
			if onDesktop == nil {
				qc.CloseWithError(0, "desktop quic disabled")
				continue
			}
			log.Printf("mobile: desktop quic connection from %s via %s", qc.RemoteAddr(), via)
			go onDesktop(qc)
			continue
		}
		if !s.acquireUnauth() {
			qc.CloseWithError(4029, "too many unauthenticated connections")
			continue
		}
		log.Printf("mobile: quic connection from %s via %s", qc.RemoteAddr(), via)
		go s.serveQUIC(qc)
	}
}

// QUICPort 返回当前实际监听中的 QUIC UDP 端口（LAN 或内置 Tailscale），未监听返回 0。
func (s *Server) QUICPort() int {
	q := &s.q
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return 0
	}
	if q.lan != nil {
		if a, ok := q.lan.Conn.LocalAddr().(*net.UDPAddr); ok {
			return a.Port
		}
	}
	if q.tsTr != nil {
		return q.port
	}
	return 0
}

func (s *Server) serveQUIC(qc *quic.Conn) {
	releaseUnauth := sync.OnceFunc(s.releaseUnauth)
	defer releaseUnauth()
	ctx, cancel := context.WithTimeout(qc.Context(), 10*time.Second)
	c, err := mquic.Accept(ctx, qc)
	cancel()
	if err != nil {
		qc.CloseWithError(0, "")
		return
	}
	// 认证前收紧单帧读上限，E2EE 认证通过后再在 serveWire 中放开
	c.ReadLimit = preAuthReadLimit
	w := &quicWire{c: c}
	s.serveWire(qc.Context(), w, nil, releaseUnauth)
	if !c.Closing() {
		c.CloseNow()
	}
}

// PunchInfo 是 posse.punch 的回复：这台手机的中转出口在公网上的地址，手机向它打洞并拨号。
type PunchInfo struct {
	Addr string `json:"addr"`
}

// punch 是打洞的 Mac 一侧：手机经中转连着时，新开一个 socket 问出自己的公网地址 phone 发来；
// 这边问出这台手机中转出口的公网地址回给它，同时从这个出口向 phone 连发打洞包。出口上本来就有
// QUIC 在听，手机打通后直接拨进来，常驻进程照常接受。
func (s *Server) punch(device, phone string) (PunchInfo, error) {
	peer, err := net.ResolveUDPAddr("udp4", phone)
	if err != nil || peer.IP == nil || peer.Port == 0 {
		return PunchInfo{}, errorf("bad_params", "phone address %q", phone)
	}
	s.q.mu.Lock()
	p := s.relayLocked(device)
	s.q.mu.Unlock()
	if p == nil {
		return PunchInfo{}, errorf("unavailable", "no relay configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	pub, err := p.rc.Public(ctx, true)
	if err != nil {
		log.Printf("mobile: punch: %v", err)
		return PunchInfo{}, errorf("unavailable", "%v", err)
	}
	log.Printf("mobile: punch: phone at %s, mac at %s", peer, pub)
	go p.rc.PunchTo(peer, mquic.PunchFor)
	return PunchInfo{Addr: pub.String()}, nil
}

// QUICInfo 是 posse.quic 的回复：手机按它拨 QUIC。
type QUICInfo struct {
	Port   int      `json:"port"`
	Hosts  []string `json:"hosts"`            // 本机的内置/系统 Tailscale 和局域网地址
	TSHost string   `json:"tsHost,omitempty"` // Mac 内置 Tailscale 节点的 IPv4（运行中时非空）
	Relay  string   `json:"relay,omitempty"`
	// 和 relay 一起给：这台手机向中转登记用，存在 mobile.json 里，重启、交接都不变
	RelayToken []byte `json:"relayToken,omitempty"`
}

func (s *Server) quicInfo(device string) (QUICInfo, error) {
	info, _, err, _ := s.quicInfoWithRelay(device, false)
	return info, err
}

// 换中转会关掉旧出口。尚未交付的票据不在自动恢复列表里，签发方在原时限内确认新出口。
func (s *Server) pairQUICInfo(ctx context.Context, device string) (QUICInfo, *relayPath, error, error) {
	wait, cancel := context.WithTimeout(ctx, pairRelayAckTimeout)
	defer cancel()
	for {
		info, path, quicErr, relayErr := s.quicInfoWithRelay(device, true)
		if path == nil {
			return info, nil, quicErr, relayErr
		}
		err := path.rc.WaitAck(wait)
		if err == nil {
			return info, path, nil, nil
		}
		s.dropRelayIfSame(device, path)
		if errors.Is(err, net.ErrClosed) && wait.Err() == nil && !s.closing.Load() {
			continue
		}
		info.Relay, info.RelayToken = "", nil
		return info, nil, nil, err
	}
}

func (s *Server) quicInfoWithRelay(device string, checkCap bool) (QUICInfo, *relayPath, error, error) {
	q := &s.q
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return QUICInfo{}, nil, errorf("unavailable", "quic is not running"), nil
	}
	// 若 TS UDP 之前局部失败，趁查询时主动补开一次（不触碰 s.mu）
	if q.tsTr == nil && q.opts.Tailscale != nil && q.port > 0 {
		s.syncTailscaleLocked(nil)
	}
	rp, rerr := s.relayLockedWithErr(device, checkCap)
	if q.lan == nil && q.tsTr == nil && rp == nil {
		return QUICInfo{}, nil, errorf("unavailable", "quic is not running"), rerr
	}
	port := 0
	if q.lan != nil {
		port = q.lan.Conn.LocalAddr().(*net.UDPAddr).Port
	} else if q.tsTr != nil {
		port = q.port
	}
	// 仅在 TS UDP QUIC 确实监听中时宣传 tsHost 与内置 TS 地址
	tsIP := ""
	if q.tsTr != nil && IsTailscale(q.tsIP) {
		tsIP = q.tsIP
	}
	var hosts []string
	if q.lan != nil {
		hosts = prependUniqueHost(tsIP, s.localAddrs())
	} else if tsIP != "" {
		hosts = []string{tsIP}
	}
	info := QUICInfo{Port: port, Hosts: hosts, TSHost: tsIP}
	if rp != nil {
		info.Relay = q.relayAt.Relay
		info.RelayToken = rp.token
	}
	return info, rp, nil, rerr
}

// quicWire 让 QUIC 的流满足 wire：ctx 换成读写期限。
type quicWire struct{ c *mquic.Conn }

func deadlineOf(ctx context.Context) time.Time {
	d, _ := ctx.Deadline()
	return d
}

func (w *quicWire) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	w.c.SetReadDeadline(deadlineOf(ctx))
	stop := context.AfterFunc(ctx, func() { w.c.SetReadDeadline(time.Now()) })
	defer stop()
	typ, p, err := w.c.Read()
	if err != nil {
		return 0, nil, err
	}
	switch typ {
	case mquic.Text:
		return websocket.MessageText, p, nil
	case mquic.Binary:
		return websocket.MessageBinary, p, nil
	}
	return 0, nil, errors.New("mobile: unknown quic message type " + strconv.Itoa(int(typ)))
}

func (w *quicWire) Write(ctx context.Context, typ websocket.MessageType, p []byte) error {
	t := mquic.Text
	if typ == websocket.MessageBinary {
		t = mquic.Binary
	}
	w.c.SetWriteDeadline(deadlineOf(ctx))
	stop := context.AfterFunc(ctx, func() { w.c.SetWriteDeadline(time.Now()) })
	defer stop()
	err := w.c.Write(t, p)
	if err != nil && !w.c.Closing() {
		// 和 WebSocket 一样，写失败（超时）整条连接作废，免得后面的帧和加密计数器错开。
		// 已经在关的不动：关闭帧还排着，直接断开会把它和前面那条报错一起丢掉
		w.c.CloseNow()
	}
	return err
}

func (w *quicWire) Close(code websocket.StatusCode, reason string) error {
	w.c.Close(uint16(code), reason)
	return nil
}

func (w *quicWire) SetReadLimit(limit int64) {
	w.c.ReadLimit = int(limit)
}
