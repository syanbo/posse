// Package mobile 是常驻进程里给 Posse 手机客户端的服务：配对、E2EE v2、RPC 和终端输出流，
// 手机上看到的"电脑"就是这台电脑上的 posse 常驻进程。握手、方法名和帧格式沿用 Orca 手机协议
// （整理自 stablyai/orca 的 mobile/ 和 src/shared/），Orca 自己的手机 App 已不再兼容。
package mobile

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"math"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"posse/internal/agent"
	"posse/internal/errtext"
	"posse/internal/mquic"
	"posse/internal/projicon"
	"posse/internal/rpc"
)

// DefaultPort 避开 Orca 的 6768：两边可以同时开着。
const DefaultPort = 6788

// Server 是给手机的 WebSocket 服务，挂在常驻进程里。
type Server struct {
	host  Host
	home  string
	pair  *pairing
	port  int
	epoch string // 本次启动的发布纪元：手机按它判断标签快照的新旧

	mu      sync.Mutex
	ln      net.Listener
	srv     *http.Server
	conns   map[*conn]struct{}
	tabs    map[string]*tabState // 工作区 ID → 标签快照的版本
	nextSID uint32

	permMu sync.Mutex
	perms  map[string]*permWait

	q quicState

	media     mediaCache
	tools     toolsCache
	repos     repoCache
	treeList  treeListCache
	icons     projicon.Cache
	sendDedup agent.SendDeduper

	hostInFlight atomic.Int32

	unauthConns    atomic.Int32
	maxUnauthConns int // 测试可覆盖；<= 0 时使用 defaultMaxUnauthConns

	closing             atomic.Bool
	disableDeflate      atomic.Bool // 测试与灰度回退开关：为 true 时不发送压缩帧
	ticketStop          chan struct{}
	ticketSweepOnce     sync.Once
	ticketStopOnce      sync.Once
	sweepWg             sync.WaitGroup
	ticketSweepInterval time.Duration
	ticketTTL           time.Duration
	localEndpoints      func() []string
}

// ErrInvalidPairOptions 表示调用方传入了不被允许的配对选项组合（如仅传 includeQuic 而不启用 dedicated）。
var ErrInvalidPairOptions = errors.New("includeQuic requires dedicated pairing ticket")

func (s *Server) localAddrs() []string {
	if s.localEndpoints != nil {
		return s.localEndpoints()
	}
	return LocalEndpoints()
}

// RelayPlaceholderEndpoint 用于无局域网/Tailscale IP 但外网中转或内置 TS QUIC 就绪时的占位主地址，不泄露中转域名与令牌。
const RelayPlaceholderEndpoint = "posse://relay"

const (
	ticketSweepInterval   = time.Minute
	pairRelayAckTimeout   = 2 * time.Second
	preAuthReadLimit      = 64 << 10 // 认证前单帧读上限，E2EE 握手消息仅数百字节
	postAuthReadLimit     = 4 << 20  // 认证后单帧读上限，兼容图片等分块上传
	defaultMaxUnauthConns = 32       // 未认证连接并发上限，防止恶意探测耗尽握手资源
)

// PairOptions 控制 mobile.pair 的配对行为。
type PairOptions struct {
	Rotate      bool
	Address     string
	Dedicated   bool
	IncludeQuic bool
}

// PairInfo 是给界面和 CLI 显示的配对信息。
type PairInfo struct {
	URL        string    `json:"url"` // posse://pair?code=…，二维码内容
	Code       string    `json:"code"`
	Endpoint   string    `json:"endpoint"`
	Endpoints  []string  `json:"endpoints,omitempty"`
	Locals     []string  `json:"locals,omitempty"` // 本机（目标主机）检测到的 Tailscale / 局域网地址
	PublicKey  string    `json:"publicKey,omitempty"`
	Quic       *QUICInfo `json:"quic,omitempty"`
	QuicError  string    `json:"quicError,omitempty"`
	RelayError string    `json:"relayError,omitempty"`
}

func New(home string, host Host, port int) (*Server, error) {
	p, err := openPairing(home)
	if err != nil {
		return nil, err
	}
	if port == 0 {
		port = DefaultPort
	}
	return &Server{host: host, home: home, pair: p, port: port, epoch: "posse:" + newUUID(),
		conns: map[*conn]struct{}{}, tabs: map[string]*tabState{}, ticketStop: make(chan struct{})}, nil
}

// DropTerminalSendDedup 清理指定终端的短期发送去重缓存。
func (s *Server) DropTerminalSendDedup(terminalID string) {
	if s == nil {
		return
	}
	s.sendDedup.DropTerminal(terminalID)
}

// Start 在拿到锁后先刷新磁盘最终配对状态并清扫过期票据；有正式设备或未过期独立票据时开始监听。
func (s *Server) Start() error {
	if s.closing.Load() {
		return nil
	}
	s.mu.Lock()
	alreadyListening := s.ln != nil
	s.mu.Unlock()
	if !alreadyListening {
		if err := s.pair.reload(); err != nil {
			log.Printf("mobile: reload pairing state: %v", err)
		}
	}
	if expired := s.pair.pruneExpiredDedicated(time.Now()); len(expired) > 0 {
		s.dropRelays(expired)
	}
	if strings.TrimSpace(s.home) != "" {
		pruneExpiredUploads(filepath.Join(s.home, uploadSubdirName), time.Now(), uploadRetention)
	}
	s.startTicketSweeper()
	hasDesktop := false
	s.q.mu.Lock()
	if s.q.opts.HasDesktopPeers != nil {
		hasDesktop = s.q.opts.HasDesktopPeers()
	}
	s.q.mu.Unlock()
	if !s.pair.paired() && !s.pair.hasActiveDedicated(time.Now()) && !hasDesktop {
		return nil
	}
	return s.listen()
}

// EnsureDesktopListening 在新增桌面直连配对节点或开启被控直连时按需拉起共享端口监听。
func (s *Server) EnsureDesktopListening() error {
	if s.closing.Load() {
		return errPairingClosed
	}
	return s.listen()
}

func (s *Server) startTicketSweeper() {
	s.mu.Lock()
	if s.closing.Load() {
		s.mu.Unlock()
		return
	}
	s.ticketSweepOnce.Do(func() {
		interval := s.ticketSweepInterval
		if interval <= 0 {
			interval = ticketSweepInterval
		}
		s.sweepWg.Add(1)
		go func() {
			defer s.sweepWg.Done()
			t := time.NewTicker(interval)
			defer t.Stop()
			lastUploadPrune := time.Now()
			for {
				select {
				case <-s.ticketStop:
					return
				case now := <-t.C:
					if s.closing.Load() {
						return
					}
					if expired := s.pair.pruneExpiredDedicated(now); len(expired) > 0 {
						s.dropRelays(expired)
					}
					if strings.TrimSpace(s.home) != "" && now.Sub(lastUploadPrune) >= uploadPruneInterval {
						lastUploadPrune = now
						pruneExpiredUploads(filepath.Join(s.home, uploadSubdirName), now, uploadRetention)
					}
				}
			}
		}()
	})
	s.mu.Unlock()
}

func (s *Server) listen() error {
	s.mu.Lock()
	if s.closing.Load() {
		s.mu.Unlock()
		return errPairingClosed
	}
	if s.ln != nil {
		s.mu.Unlock()
		return nil
	}
	ln, err := net.Listen("tcp", ":"+strconv.Itoa(s.port))
	if err != nil {
		s.mu.Unlock()
		return fmt.Errorf("mobile: listen on port %d: %w", s.port, err)
	}
	s.ln = ln
	s.srv = &http.Server{Handler: http.HandlerFunc(s.serveWS), ReadHeaderTimeout: 10 * time.Second}
	go s.srv.Serve(ln)
	log.Printf("mobile: listening on %s", ln.Addr())
	s.startQUIC(ln.Addr().(*net.TCPAddr).Port, s.srv)
	s.mu.Unlock()
	s.startTicketSweeper()
	return nil
}

// Port 是实际监听的端口（测试里用 0 让系统分配）。
func (s *Server) Port() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln == nil {
		return s.port
	}
	return s.ln.Addr().(*net.TCPAddr).Port
}

func (s *Server) Close() {
	// 关停伊始立即拒绝新请求与磁盘写入、停止票据清扫并在锁外等清扫协程彻底退出，再关端口与连接。
	s.mu.Lock()
	s.closing.Store(true)
	s.mu.Unlock()
	if s.pair != nil {
		s.pair.close()
	}
	s.ticketStopOnce.Do(func() {
		if s.ticketStop != nil {
			close(s.ticketStop)
		}
	})
	s.sweepWg.Wait()
	s.markClosing()
	s.mu.Lock()
	srv := s.srv
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
	var ws []*conn
	for _, c := range conns {
		// QUIC 连接当场关：后面关 Transport 只在本地销毁连接、不通知手机；交接、重启时新进程紧接着
		// 听同一个端口，手机也收不到端口不可达，要等测延迟连续超时（十几秒）才发现断了
		if q, ok := c.ws.(*quicWire); ok {
			q.c.CloseNow()
			continue
		}
		ws = append(ws, c)
	}
	closeConns(ws, websocket.StatusGoingAway, "host shutting down")
	s.closeQUIC()
}

// closeConns 一起关这些连接：先走关闭握手（连着的手机收到关闭原因），closeWait 还没回的是断了网的，
// 直接关底层连接。不能用 CloseNow：websocket 库见已经在关就去等那次握手，照样 5 秒。
// 断开后再等 closeGrace 让关闭的协程收尾；还没收完的不再等，底层连接已经关了，它们读写出错就返回。
func closeConns(cs []*conn, code websocket.StatusCode, reason string) {
	if len(cs) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, c := range cs {
		wg.Go(func() { c.ws.Close(code, reason) })
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return
	case <-time.After(closeWait):
	}
	for _, c := range cs {
		if c.abort != nil {
			c.abort()
		}
		if c.cancel != nil {
			c.cancel()
		}
	}
	select {
	case <-done:
	case <-time.After(closeGrace):
	}
}

// closeWait 是退出时等手机回关闭握手的时间：连着的手机（局域网、经中转）几十到几百毫秒就回，
// 过了还没回的是断了网的，不再等（常驻进程退出、交接都在等这一步）
var closeWait = time.Second

// closeGrace 是直接断开之后还等关闭的协程多久。
const closeGrace = 300 * time.Millisecond

// Pair 返回配对码（必要时开始监听）。rotate 时作废还没用过的旧码。
// addr 为空时自动选 Tailscale 或局域网地址，写法见 ResolveEndpoint。
// 主 endpoint 是选中的这条地址，手机按公钥加主地址认电脑；endpoints 再加上本机其余可达地址，给手机并发握手。
func (s *Server) Pair(rotate bool, addr string) (PairInfo, error) {
	return s.PairWithOptions(context.Background(), PairOptions{Rotate: rotate, Address: addr})
}

// PairWithOptions 支持独立配对票据（Dedicated）与预签发 QUIC/中转路由（IncludeQuic）。
func (s *Server) PairWithOptions(ctx context.Context, opts PairOptions) (PairInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return PairInfo{}, err
	}
	if s.closing.Load() {
		return PairInfo{}, errPairingClosed
	}
	if opts.IncludeQuic && !opts.Dedicated {
		return PairInfo{}, ErrInvalidPairOptions
	}
	if err := s.listen(); err != nil {
		return PairInfo{}, err
	}
	// 若之前内置 TS TCP 监听局部失败或异常退出，重新取配对码时主动补开
	s.TailscaleChanged()
	port := s.Port()
	var primary string
	if opts.Address != "" {
		ep, err := ResolveEndpoint(opts.Address, port)
		if err != nil {
			return PairInfo{}, err
		}
		primary = ep
	}
	// 选了地址就只写这一个：手机会同时连配对码里的所有地址、谁先连上用谁，
	// 再带上 Tailscale、局域网的话，选的局域网或自定义地址总被抢先的那个挤掉
	var extras []string
	for _, host := range s.pairEndpoints() {
		if primary != "" {
			break
		}
		ep, err := ResolveEndpoint(host, port)
		if err != nil {
			continue
		}
		extras = append(extras, ep)
	}
	if primary == "" && len(extras) > 0 {
		primary = extras[0]
	}
	if primary == "" && !opts.IncludeQuic {
		return PairInfo{}, errors.New("no LAN or Tailscale address found; connect to a network first")
	}

	var d Device
	var err error
	if opts.Dedicated {
		// 先在内存预留候选票据，不淘汰既有票据、不写盘；待路线与中转确认通过后再原子提交。
		d, err = s.pair.prepareDedicated(time.Now(), s.ticketTTL)
		if err != nil {
			return PairInfo{}, err
		}
		defer s.pair.abortDedicated(d.ID)
	} else {
		var oldID string
		d, oldID, err = s.pair.pending(opts.Rotate)
		if err != nil {
			return PairInfo{}, err
		}
		if oldID != "" {
			s.dropRelays([]string{oldID})
		}
	}

	rollbackTicket := func(rp *relayPath) {
		if opts.Dedicated {
			s.pair.abortDedicated(d.ID)
		}
		s.dropRelayIfSame(d.ID, rp)
	}

	var quicPtr *QUICInfo
	var quicErrStr, relayErrStr string
	var boundRelay *relayPath
	if opts.IncludeQuic {
		qinfo, rp, qerr, rerr := s.pairQUICInfo(ctx, d.ID)
		boundRelay = rp
		if rerr != nil {
			relayErrStr = relayErrorMessage(rerr)
		}
		if qerr != nil {
			quicErrStr = plainRPCErrorMessage(qerr)
		} else if len(qinfo.Hosts) > 0 || qinfo.TSHost != "" || (qinfo.Relay != "" && len(qinfo.RelayToken) > 0) {
			quicPtr = &qinfo
		}
	}

	// 锁外等待后复核取消、关停与至少一条可用路线，确认成功后再提交独立票据并淘汰超限旧票据。
	if cerr := ctx.Err(); cerr != nil {
		rollbackTicket(boundRelay)
		return PairInfo{}, cerr
	}
	if s.closing.Load() {
		rollbackTicket(boundRelay)
		return PairInfo{}, errPairingClosed
	}

	var eps []string
	if primary != "" {
		eps = uniqueEndpoints(primary, extras)
	} else {
		hasExternal := quicPtr != nil && (quicPtr.TSHost != "" || (quicPtr.Relay != "" && len(quicPtr.RelayToken) > 0))
		if !hasExternal {
			rollbackTicket(boundRelay)
			if relayErrStr != "" {
				return PairInfo{}, errors.New(relayErrStr)
			}
			return PairInfo{}, errors.New("no LAN or Tailscale address found; connect to a network first")
		}
		primary = RelayPlaceholderEndpoint
	}

	if opts.Dedicated {
		expired, cerr := s.pair.commitDedicated(d.ID, time.Now())
		if cerr != nil {
			s.dropRelayIfSame(d.ID, boundRelay)
			return PairInfo{}, cerr
		}
		if len(expired) > 0 {
			s.dropRelays(expired)
		}
	}

	code := offerCode(primary, eps, d.Token, s.pair.pub, d.ID)
	return PairInfo{
		URL:        "posse://pair?code=" + code,
		Code:       code,
		Endpoint:   primary,
		Endpoints:  eps,
		Locals:     s.localAddrs(),
		PublicKey:  b64(s.pair.pub),
		Quic:       quicPtr,
		QuicError:  quicErrStr,
		RelayError: relayErrStr,
	}, nil
}

func plainRPCErrorMessage(err error) string {
	var re *rpcError
	if errors.As(err, &re) {
		return re.msg
	}
	return err.Error()
}

func relayErrorMessage(err error) string {
	switch {
	case errors.Is(err, errRelayCapacity):
		return errRelayCapacity.Error()
	case errors.Is(err, mquic.ErrRelayDenied):
		return "relay denied registration"
	case errors.Is(err, mquic.ErrRelayTimeout):
		return "relay did not answer"
	default:
		return "relay is unavailable"
	}
}

// Devices 列出配对过的手机，标出现在连着的。
func (s *Server) Devices() []Device {
	s.mu.Lock()
	online := map[string]bool{}
	for c := range s.conns {
		online[c.deviceID] = true
	}
	s.mu.Unlock()
	return s.pair.devices(online)
}

// RemoveDevice 移除配对并持久化，成功后再断开这台手机现有的连接。
func (s *Server) RemoveDevice(id string) (bool, error) {
	removed, err := s.pair.remove(id)
	if err != nil {
		return false, err
	}
	if len(removed) == 0 {
		return false, nil
	}
	s.dropDevices(removed)
	return true, nil
}

// dropDevices 断开用这些设备 token 连着的连接。
func (s *Server) dropDevices(ids []string) {
	if len(ids) == 0 {
		return
	}
	s.mu.Lock()
	var drop []*conn
	for c := range s.conns {
		if slices.Contains(ids, c.deviceID) {
			drop = append(drop, c)
		}
	}
	s.mu.Unlock()
	// 撤销设备不能让调用方等断网的手机一条 5 秒：一起关、限时，过时的直接断开底层连接
	closeConns(drop, 4001, "Unauthorized")
	s.dropRelays(ids)
	// 同步终止被撤销设备的在保远程桌面会话（含处于暂停/分离宽限的会话），禁止旧会话继续保活。
	if dp, ok := s.host.(DeskResumeProvider); ok {
		dp.DeskRevoke(ids)
	}
}

func (s *Server) maxUnauth() int32 {
	if s.maxUnauthConns > 0 {
		return int32(s.maxUnauthConns)
	}
	return defaultMaxUnauthConns
}

func (s *Server) acquireUnauth() bool {
	limit := s.maxUnauth()
	for {
		cur := s.unauthConns.Load()
		if cur >= limit {
			return false
		}
		if s.unauthConns.CompareAndSwap(cur, cur+1) {
			return true
		}
	}
}

func (s *Server) releaseUnauth() {
	s.unauthConns.Add(-1)
}

func hasOriginHeader(r *http.Request) bool {
	for _, v := range r.Header.Values("Origin") {
		if v != "" {
			return true
		}
	}
	return false
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	// 原生手机客户端从不发 Origin；凡携带非空 Origin 一律拒绝，阻断跨站、null Origin 与同源 DNS rebinding
	if hasOriginHeader(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}
	if !s.acquireUnauth() {
		http.Error(w, "too many unauthenticated connections", http.StatusServiceUnavailable)
		return
	}
	releaseUnauth := sync.OnceFunc(s.releaseUnauth)
	defer releaseUnauth()
	// 不开 permessage-deflate：消息都是密文（分帧 2 是密文的 base64，只有 HuffmanOnly 压得动、约少四分之一；
	// 分帧 3 是原始密文，更压不动），websocket 库写死用 BestSpeed，Go 1.27 的 BestSpeed 遇到这种数据原样存储，开了只白费 CPU
	// 留住接管下来的 TCP 连接：断了网的手机不回关闭帧时直接关它（websocket 库的 CloseNow 在关闭中会去等握手）
	keep := &hijackKeeper{ResponseWriter: w}
	ws, err := websocket.Accept(keep, r, nil)
	if err != nil {
		return
	}
	// 对端没发关闭帧就断开时，websocket 库只返回读错误、不关底层连接，要自己关
	defer ws.CloseNow()
	// 认证前收紧单帧读上限，E2EE 认证通过后再在 serveWire 中放开；
	// websocket.Accept 接管底层连接后不再沿用 r.Context()，生命周期由 serveWire 取消与 Server.Close 管控。
	ws.SetReadLimit(preAuthReadLimit)
	s.serveWire(context.Background(), ws, keep.abort, releaseUnauth)
}

// hijackKeeper 在 websocket.Accept 接管连接时记下底层的 net.Conn。
type hijackKeeper struct {
	http.ResponseWriter
	mu   sync.Mutex
	conn net.Conn
}

func (k *hijackKeeper) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := k.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijacking not supported")
	}
	c, brw, err := hj.Hijack()
	if err == nil {
		k.mu.Lock()
		k.conn = c
		k.mu.Unlock()
	}
	return c, brw, err
}

// abort 直接关掉底层连接：读写和等着的关闭握手都马上返回。
func (k *hijackKeeper) abort() {
	k.mu.Lock()
	c := k.conn
	k.mu.Unlock()
	if c != nil {
		c.Close()
	}
}

// serveWire 在一条已经连上的传输上握手，然后处理请求直到断开。
// abort 立即断开这条传输的底层连接，没有时为空；onAuthed 在认证通过后立即调用（用于释放未认证并发配额）。
func (s *Server) serveWire(parent context.Context, w wire, abort func(), onAuthed func()) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if rl, ok := w.(interface{ SetReadLimit(int64) }); ok {
		rl.SetReadLimit(preAuthReadLimit)
	}
	c := &conn{srv: s, ws: w, ctx: ctx, cancel: cancel, abort: abort, streams: map[string]context.CancelFunc{}, streamGen: map[string]uint64{}, uploads: map[string]*upload{}}
	c.lastRead.Store(time.Now().UnixNano())
	if err := c.handshake(); err != nil {
		return
	}
	if onAuthed != nil {
		onAuthed()
	}
	if rl, ok := w.(interface{ SetReadLimit(int64) }); ok {
		rl.SetReadLimit(postAuthReadLimit)
	}
	s.mu.Lock()
	s.conns[c] = struct{}{}
	var stale []*conn
	now := time.Now()
	for other := range s.conns {
		if other == c || other.deviceID == "" || other.deviceID != c.deviceID {
			continue
		}
		last := other.lastRead.Load()
		if last <= 0 || now.Sub(time.Unix(0, last)) < stallQuiet {
			continue
		}
		other.smu.Lock()
		busyUpload := len(other.uploads) > 0
		other.smu.Unlock()
		if !busyUpload {
			stale = append(stale, other)
		}
	}
	s.mu.Unlock()
	if len(stale) > 0 {
		go closeConns(stale, websocket.StatusGoingAway, "replaced")
	}
	defer func() {
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		c.stopStreams()
		c.dropUploads()
	}()
	c.serve()
}

// streamID 给终端二进制流编号，整个服务内唯一。
func (s *Server) streamID() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextSID++
	return s.nextSID
}

// wire 是手机连接底下的传输：WebSocket，或 QUIC 上的一条流（quic.go）。
type wire interface {
	Read(ctx context.Context) (websocket.MessageType, []byte, error)
	Write(ctx context.Context, typ websocket.MessageType, p []byte) error
	Close(code websocket.StatusCode, reason string) error
}

// conn 是一条已认证的手机连接。
type conn struct {
	srv *Server
	ws  wire
	ctx context.Context
	// cancel 结束这条连接的 ctx（请求、流跟着停）；abort 直接关掉底层连接（WebSocket 才有）
	cancel   context.CancelFunc
	abort    func()
	sess     *session
	deviceID string // 只记握手身份，名称和安装 ID 按当前配对记录读取。

	wmu sync.Mutex // 握手与未启动 writerLoop 的同步直通写仍由 wmu 串行；连接就绪后由单 writerLoop 独占调用 sess.seal

	highQ         chan outboundItem
	normQ         chan outboundItem
	ackWake       chan struct{}
	asyncSem      chan struct{}
	writerStarted atomic.Bool
	writerDone    chan struct{}
	nextChunkMsg  atomic.Uint32
	writeErrMu    sync.Mutex
	writeErr      error

	smu       sync.Mutex
	streams   map[string]context.CancelFunc // 订阅键 → 停止这个流
	streamGen map[string]uint64
	nextGen   uint64
	uploads   map[string]*upload
	// 待发的上传确认（bulk.go 的 ackUpload）：blob → 已收字节数；acking 时有协程在发
	acks   map[uint32]int
	acking bool

	// 握手之后 runtime.clientCapabilities.update 记在这条连接上。没声明的（旧版客户端）能力为空。
	clientName    string
	clientVersion int
	caps          map[string]struct{}
	// lang 是手机界面的语言，报错和说明按它翻译；没报 locale 的手机是中文
	lang errtext.Lang

	// 这条连接上还开着的对话订阅。键是流的 key，值是它看着的终端。
	chatWatch map[string]chatWatch

	// 前台活跃视图（流键 → 终端与 host.View 释放句柄）。
	// 退后台时释放全部 View 以保证推送和未读角标照常触发，同时保留终端 HoldSize 不变；回前台重新获取。
	viewMu  sync.Mutex
	views   map[string]*connView
	viewSeq uint64
	fgCh    chan struct{} // 后台停写期间等待回前台唤醒的广播通道（受 viewMu 保护）

	// 正在看的桌面（打洞、切屏的入口），这次观看结束时清掉；gen 认出是哪次订阅设的
	desk               *DeskReady
	deskGen            uint64
	deskCtx            context.Context
	deskResolutionBusy bool // 一条连接最多一个等待清晰度更新的协程
	deskShieldBusy     bool // 一条连接最多一个等待隐私黑屏切换的协程

	nextBlob atomic.Uint32 // 大块字段的编号（bulk.go）
	lastRead atomic.Int64  // 最近一次收到手机的帧（UnixNano），判断写卡住时连接还活没活着
	// background 是手机报过 App 切到了后台（posse.push.presence），这时照常推送
	background atomic.Bool

	hostInFlight      atomic.Int32
	hostWriteInFlight atomic.Int32
}

func (c *conn) setClientCaps(client string, version int, names []string, locale string) {
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		if name != "" {
			set[name] = struct{}{}
		}
	}
	c.smu.Lock()
	c.clientName = client
	c.clientVersion = version
	c.caps = set
	c.lang = errtext.LangOf(locale)
	c.smu.Unlock()
}

// language 是这条连接上给人看的文字用的语言：握手之后、手机声明能力之前是中文。
func (c *conn) language() errtext.Lang {
	c.smu.Lock()
	defer c.smu.Unlock()
	if c.lang == "" {
		return errtext.ZH
	}
	return c.lang
}

func (c *conn) hasCapability(name string) bool {
	c.smu.Lock()
	defer c.smu.Unlock()
	_, ok := c.caps[name]
	return ok
}

type connView struct {
	terminal string
	seq      uint64
	release  func()
}

// watchView 登记这条连接正在看的终端：仅在前台持有 host.View，退后台时由 setBackground 释放。
func (c *conn) watchView(key, terminalID string) {
	if terminalID == "" {
		c.unwatchView(key)
		return
	}
	c.viewMu.Lock()
	if cur := c.views[key]; cur != nil && cur.terminal == terminalID {
		c.viewMu.Unlock()
		return
	}
	var oldRelease func()
	if cur := c.views[key]; cur != nil {
		oldRelease = cur.release
	}
	if c.views == nil {
		c.views = map[string]*connView{}
	}
	c.viewSeq++
	seq := c.viewSeq
	c.views[key] = &connView{terminal: terminalID, seq: seq}
	acquire := !c.background.Load()
	c.viewMu.Unlock()

	if oldRelease != nil {
		oldRelease()
	}
	if !acquire {
		return
	}
	rel := c.srv.host.View(terminalID)
	c.viewMu.Lock()
	if cur := c.views[key]; cur != nil && cur.seq == seq && !c.background.Load() {
		cur.release = rel
		c.viewMu.Unlock()
		return
	}
	c.viewMu.Unlock()
	if rel != nil {
		rel()
	}
}

func (c *conn) unwatchView(key string) {
	c.viewMu.Lock()
	cur := c.views[key]
	if cur != nil {
		delete(c.views, key)
	}
	c.viewMu.Unlock()
	if cur != nil && cur.release != nil {
		cur.release()
	}
}

var closedSignal = func() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}()

// foregroundSignal 在连接处于后台时返回待关闭通道，切回前台瞬间关闭以唤醒后台停写的终端与聊天流。
func (c *conn) foregroundSignal() <-chan struct{} {
	c.viewMu.Lock()
	defer c.viewMu.Unlock()
	if !c.background.Load() {
		return closedSignal
	}
	if c.fgCh == nil {
		c.fgCh = make(chan struct{})
	}
	return c.fgCh
}

// waitForeground 在连接处于后台时循环等待切回前台或流取消；返回 false 表示 ctx 已取消。
func (c *conn) waitForeground(ctx contextDone) bool {
	for c.background.Load() {
		fg := c.foregroundSignal()
		select {
		case <-ctx.Done():
			return false
		case <-fg:
		}
	}
	select {
	case <-ctx.Done():
		return false
	default:
		return true
	}
}

// setBackground 原子更新前后台标记并同步前台 View 租约（不释放终端 HoldSize）。
func (c *conn) setBackground(bg bool) {
	c.viewMu.Lock()
	c.background.Store(bg)
	if bg {
		var toRelease []func()
		for _, v := range c.views {
			if v.release != nil {
				toRelease = append(toRelease, v.release)
				v.release = nil
			}
		}
		c.viewMu.Unlock()
		for _, rel := range toRelease {
			rel()
		}
		return
	}
	if c.fgCh != nil {
		close(c.fgCh)
		c.fgCh = nil
	}
	type want struct {
		key      string
		terminal string
		seq      uint64
	}
	var toAcquire []want
	for key, v := range c.views {
		if v.release != nil {
			continue
		}
		c.viewSeq++
		v.seq = c.viewSeq
		toAcquire = append(toAcquire, want{key: key, terminal: v.terminal, seq: v.seq})
	}
	c.viewMu.Unlock()
	for _, w := range toAcquire {
		rel := c.srv.host.View(w.terminal)
		c.viewMu.Lock()
		if cur := c.views[w.key]; cur != nil && cur.seq == w.seq && !c.background.Load() {
			cur.release = rel
			c.viewMu.Unlock()
			continue
		}
		c.viewMu.Unlock()
		if rel != nil {
			rel()
		}
	}
}

func (c *conn) handshake() error {
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	typ, raw, err := c.ws.Read(ctx)
	if err != nil {
		return err
	}
	h, ok := parseHello(raw)
	if typ != websocket.MessageText || !ok {
		c.ws.Close(4001, "Unauthorized")
		return errors.New("bad hello")
	}
	rd, sess := accept(h, &c.srv.pair.pub, &c.srv.pair.priv)
	c.sess = sess
	b, _ := json.Marshal(rd)
	if err := c.ws.Write(ctx, websocket.MessageText, b); err != nil {
		return err
	}
	typ, raw, err = c.ws.Read(ctx)
	if err != nil {
		return err
	}
	var auth struct {
		Type              string `json:"type"`
		V                 int    `json:"v"`
		TranscriptHashB64 string `json:"transcriptHashB64"`
		DeviceToken       string `json:"deviceToken"`
	}
	kind, plain, err := sess.openMessage(typ, raw)
	th := b64(sess.transcriptHash)
	if kind != kindText || err != nil || json.Unmarshal(plain, &auth) != nil ||
		auth.Type != "e2ee_auth" || auth.V != 2 || auth.TranscriptHashB64 != th {
		c.ws.Close(4001, "Unauthorized")
		return errors.New("bad auth")
	}
	d, ok := c.srv.pair.auth(auth.DeviceToken)
	if !ok {
		c.sendJSON(map[string]any{"type": "e2ee_error", "error": map[string]string{"code": "unauthorized"}})
		c.ws.Close(4001, "Unauthorized")
		return errors.New("unknown device")
	}
	c.deviceID = d.ID
	return c.sendJSON(map[string]any{"type": "e2ee_authenticated", "v": 2, "transcriptHashB64": th})
}

const (
	highQueueSize        = 128
	normQueueSize        = 16
	maxAsyncInFlight     = 32
	maxFramePayloadBytes = 8 << 20
	failSyncTimeout      = 2 * time.Second
)

type sendPriority uint8

const (
	prioNormal sendPriority = iota
	prioHigh
)

func (p sendPriority) String() string {
	if p == prioHigh {
		return "high"
	}
	return "normal"
}

type outboundItem struct {
	kind       byte
	payload    []byte
	origBytes  int
	chunked    bool
	origKind   byte
	prio       sendPriority
	enqueuedAt time.Time
	done       chan error // 必须为 cap>=1 缓冲通道或 nil（fire-and-forget）
}

var (
	errHighQueueFull = errors.New("mobile: high-priority send queue full")
	errConnClosed    = errors.New("mobile: connection closed")
)

func (c *conn) startWriter() {
	if c.writerStarted.Swap(true) {
		return
	}
	c.highQ = make(chan outboundItem, highQueueSize)
	c.normQ = make(chan outboundItem, normQueueSize)
	c.ackWake = make(chan struct{}, 1)
	c.asyncSem = make(chan struct{}, maxAsyncInFlight)
	c.writerDone = make(chan struct{})
	go c.writerLoop()
}

func (c *conn) stopWriter() {
	if !c.writerStarted.Load() {
		return
	}
	if c.cancel != nil {
		c.cancel()
	}
	<-c.writerDone
}

func (c *conn) recordedWriteErr() error {
	c.writeErrMu.Lock()
	err := c.writeErr
	c.writeErrMu.Unlock()
	if err != nil {
		return err
	}
	if c.ctx != nil && c.ctx.Err() != nil {
		return c.ctx.Err()
	}
	return errConnClosed
}

func (c *conn) failWriter(err error) {
	if err == nil {
		err = errConnClosed
	}
	c.writeErrMu.Lock()
	if c.writeErr == nil {
		c.writeErr = err
	} else {
		err = c.writeErr
	}
	c.writeErrMu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
	for {
		select {
		case it := <-c.highQ:
			if it.done != nil {
				it.done <- err
			}
		case it := <-c.normQ:
			if it.done != nil {
				it.done <- err
			}
		default:
			return
		}
	}
}

func (c *conn) drainAcks() error {
	acks := c.takePendingAcks()
	for _, a := range acks {
		if err := c.writeOne(kindBinary, uploadAckFrame(a.blob, a.got)); err != nil {
			return err
		}
	}
	return nil
}

func (c *conn) drainHigh() error {
	for {
		if err := c.drainAcks(); err != nil {
			return err
		}
		select {
		case it := <-c.highQ:
			err := c.writeItem(it)
			if it.done != nil {
				it.done <- err
			}
			if err != nil {
				return err
			}
		default:
			return nil
		}
	}
}

func (c *conn) writerLoop() {
	defer close(c.writerDone)
	for {
		if err := c.drainHigh(); err != nil {
			c.failWriter(err)
			return
		}
		select {
		case <-c.ctx.Done():
			c.failWriter(c.ctx.Err())
			return
		case <-c.ackWake:
			if err := c.drainHigh(); err != nil {
				c.failWriter(err)
				return
			}
		case it := <-c.highQ:
			err := c.writeItem(it)
			if it.done != nil {
				it.done <- err
			}
			if err != nil {
				c.failWriter(err)
				return
			}
		case it := <-c.normQ:
			// 高优帧若同时就绪，先排空 highQ 与 ack 再开始写普通帧
			if err := c.drainHigh(); err != nil {
				if it.done != nil {
					it.done <- err
				}
				c.failWriter(err)
				return
			}
			err := c.writeItem(it)
			if it.done != nil {
				it.done <- err
			}
			if err != nil {
				c.failWriter(err)
				return
			}
		}
	}
}

func (c *conn) writeItem(it outboundItem) error {
	start := time.Now()
	wait := start.Sub(it.enqueuedAt)
	if !it.chunked {
		err := c.writeOne(it.kind, it.payload)
		took := time.Since(start)
		if wait > time.Second || took > time.Second {
			log.Printf("mobile: send %d bytes (1 chunk, prio=%s) queued %v, wrote in %v",
				it.origBytes, it.prio, wait.Round(time.Millisecond), took.Round(time.Millisecond))
		}
		return err
	}

	msgID := c.nextChunkMsg.Add(1)
	totalLen := len(it.payload)
	var baseFlags byte
	if (it.origKind & kindFlagDeflate) != 0 {
		baseFlags |= chunkFlagDeflate
	}
	if (it.origKind & 0x7f) == kindBinary {
		baseFlags |= chunkFlagBinary
	}
	chunks := 0
	for off := 0; off < totalLen; off += frameChunkSize {
		end := min(off+frameChunkSize, totalLen)
		flags := baseFlags
		if end == totalLen {
			flags |= chunkFlagFinal
		}
		frame := frameChunkFrame(flags, msgID, uint32(totalLen), it.payload[off:end])
		if err := c.writeOne(kindBinary, frame); err != nil {
			return err
		}
		chunks++
		if end < totalLen {
			// 每写完一片 16 KB 立即排空高优队列与合并上传确认，避免大包饿死心跳与交互
			if err := c.drainHigh(); err != nil {
				return err
			}
		}
	}
	took := time.Since(start)
	if wait > time.Second || took > time.Second {
		log.Printf("mobile: send %d bytes (%d chunks, prio=%s) queued %v, wrote in %v",
			it.origBytes, chunks, it.prio, wait.Round(time.Millisecond), took.Round(time.Millisecond))
	}
	return nil
}

// writeOne 在单 writerLoop 内加密并写出单个底层帧（复用写超时与 stall watchdog）。
func (c *conn) writeOne(kind byte, payload []byte) error {
	frame := c.sess.seal(payload, kind)
	return c.writeFramed(websocket.MessageBinary, frame)
}

func (c *conn) writeFramed(typ websocket.MessageType, frame []byte) error {
	got := time.Now()
	ctx, cancel := context.WithTimeout(c.ctx, writeTimeout(len(frame)))
	defer cancel()
	// 先建好再启动：回调里要用 watch
	var watch *time.Timer
	watch = time.AfterFunc(time.Duration(math.MaxInt64), func() {
		// 写完了（ctx 随函数返回取消）就不再看：Stop 和这里同时进行时，下面的 Reset 会让它一直醒下去
		if ctx.Err() != nil {
			return
		}
		limit := stallQuiet
		if c.background.Load() {
			limit = stallQuietBackground
		}
		if quiet := time.Since(time.Unix(0, c.lastRead.Load())); quiet >= limit {
			log.Printf("mobile: write blocked for %v and nothing from the phone for %v, dropping the connection",
				time.Since(got).Round(time.Millisecond), quiet.Round(time.Second))
			cancel()
			return
		}
		watch.Reset(time.Second)
	})
	watch.Reset(stallWrite)
	err := c.ws.Write(ctx, typ, frame)
	watch.Stop()
	return err
}

func (c *conn) shouldChunk(kind byte, payload []byte) bool {
	if len(payload) <= frameChunkThreshold || len(payload) > maxFramePayloadBytes {
		return false
	}
	if !c.hasCapability(chunkCap) {
		return false
	}
	if (kind&0x7f) == kindBinary && (isBlobChunkFrame(payload) || isFrameChunkFrame(payload)) {
		return false
	}
	return true
}

func (c *conn) exceedsMaxFrame(payload []byte, chunked bool) bool {
	if chunked {
		return len(payload) > maxFramePayloadBytes
	}
	if _, isQUIC := c.ws.(*quicWire); isQUIC {
		return len(payload)+17 > mquic.MaxMessage
	}
	if c.hasCapability(chunkCap) {
		return len(payload) > maxFramePayloadBytes
	}
	return false
}

func (c *conn) enqueueNormal(kind byte, payload []byte, origBytes int) error {
	chunked := c.shouldChunk(kind, payload)
	if !c.writerStarted.Load() {
		// 握手阶段与未启动 writerLoop 的直调单测走同步直通路径
		return c.write(func() (websocket.MessageType, []byte) {
			return websocket.MessageBinary, c.sess.seal(payload, kind)
		})
	}
	done := make(chan error, 1)
	it := outboundItem{
		kind:       kind,
		payload:    payload,
		origBytes:  origBytes,
		chunked:    chunked,
		origKind:   kind,
		prio:       prioNormal,
		enqueuedAt: time.Now(),
		done:       done,
	}
	select {
	case c.normQ <- it:
	case <-c.writerDone:
		return c.recordedWriteErr()
	case <-c.ctx.Done():
		return c.recordedWriteErr()
	}
	select {
	case err := <-done:
		return err
	case <-c.writerDone:
		select {
		case err := <-done:
			return err
		default:
			return c.recordedWriteErr()
		}
	case <-c.ctx.Done():
		return c.recordedWriteErr()
	}
}

func (c *conn) enqueueHigh(kind byte, payload []byte, origBytes int, wait bool) error {
	if !c.writerStarted.Load() {
		return c.write(func() (websocket.MessageType, []byte) {
			return websocket.MessageBinary, c.sess.seal(payload, kind)
		})
	}
	var done chan error
	if wait {
		done = make(chan error, 1)
	}
	it := outboundItem{
		kind:       kind,
		payload:    payload,
		origBytes:  origBytes,
		prio:       prioHigh,
		enqueuedAt: time.Now(),
		done:       done,
	}
	select {
	case <-c.writerDone:
		return c.recordedWriteErr()
	default:
	}
	select {
	case c.highQ <- it:
	default:
		// 高优队列写满说明连接彻底失能，主动断连让手机重连
		if c.cancel != nil {
			c.cancel()
		}
		return errHighQueueFull
	}
	if !wait {
		return nil
	}
	timer := time.NewTimer(failSyncTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-c.writerDone:
		select {
		case err := <-done:
			return err
		default:
			return c.recordedWriteErr()
		}
	case <-timer.C:
		return context.DeadlineExceeded
	}
}

// sendJSON 加密一条 JSON 消息发给手机（固定走 normQ 保序与背压）；压缩在发送队列外执行。
func (c *conn) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	kind, payload := c.prepareFrame(b, kindText)
	return c.enqueueNormal(kind, payload, len(b))
}

func (c *conn) sendJSONHigh(v any, wait bool) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	kind, payload := c.prepareFrame(b, kindText)
	return c.enqueueHigh(kind, payload, len(b), wait)
}

func (c *conn) sendBinary(p []byte) error {
	kind, payload := c.prepareFrame(p, kindBinary)
	return c.enqueueNormal(kind, payload, len(p))
}

// sendBinaryRaw 以未压缩二进制帧发送（如已压缩媒体 opBlobChunk），跳过 deflate 尝试。
func (c *conn) sendBinaryRaw(p []byte) error {
	return c.enqueueNormal(kindBinary, p, len(p))
}

// write 在发送锁里加密（计数器和发送顺序必须一致）并写出，供握手阶段与直调单测使用。
func (c *conn) write(seal func() (websocket.MessageType, []byte)) error {
	asked := time.Now()
	c.wmu.Lock()
	defer c.wmu.Unlock()
	got := time.Now()
	typ, frame := seal()
	err := c.writeFramed(typ, frame)
	wait, took := got.Sub(asked), time.Since(got)
	if wait > time.Second || took > time.Second {
		log.Printf("mobile: send %d bytes waited %v for the lock, wrote in %v", len(frame), wait.Round(time.Millisecond), took.Round(time.Millisecond))
	}
	return err
}

// writeTimeout 是发一条消息最多等多久：至少 15 秒，大消息再按每秒 64 KB 的最低速度加。
// 写超时时 websocket 库会关掉整条连接（手机上所有终端跟着掉线），一张大图、一段视频在
// 慢的线路上（跨境隧道晚高峰）发得久一点不该把连接拖断。
func writeTimeout(n int) time.Duration {
	return 15*time.Second + time.Duration(n/(64<<10))*time.Second
}

// 一条消息写了 stallWrite 还没写完、手机也有 stallQuiet 没发任何东西来，就当连接已经死了（手机被挂起、
// 换了网络），马上断开让它重连，不等到 writeTimeout：发送是串行的，卡住的这条后面所有消息都在等。
// 只看写得久会误伤慢线路：经隧道的 TCP 积着大块数据时，小消息也要写几秒。活着的手机不会安静这么久：
// 活着的手机不会安静这么久：前台每 5 秒 ping 一次，后台保活放宽到 stallQuietBackground
var (
	stallWrite           = 3 * time.Second
	stallQuiet           = 10 * time.Second
	stallQuietBackground = 25 * time.Second
)

type request struct {
	ID          string          `json:"id"`
	DeviceToken string          `json:"deviceToken"`
	Method      string          `json:"method"`
	Params      json.RawMessage `json:"params"`
}

func (c *conn) reply(id string, result any) error {
	b, err := json.Marshal(map[string]any{"id": id, "ok": true, "result": result})
	if err != nil {
		return err
	}
	kind, payload := c.prepareFrame(b, kindText)
	chunked := c.shouldChunk(kind, payload)
	if c.exceedsMaxFrame(payload, chunked) {
		return c.fail(id, "response_too_large", "response exceeds maximum frame size")
	}
	return c.enqueueNormal(kind, payload, len(b))
}

// replyHigh 用于读循环内无跨帧顺序依赖且恒定极小的控制回复（ping、按键回执、审批确认等），非阻塞入 highQ。
func (c *conn) replyHigh(id string, result any) error {
	return c.sendJSONHigh(map[string]any{"id": id, "ok": true, "result": result}, false)
}

// async 在有界并发配额内起 goroutine 处理耗时或需走 normQ 的请求，避免阻塞读循环且防慢网无界起协程。
func (c *conn) async(id string, run func() error) error {
	return c.asyncOr(id, run, nil)
}

// asyncOr 与 async 相同，但在并发配额已满拒绝请求时先调用 onBusy 释放调用方已接管的资源，避免句柄或配额泄漏。
func (c *conn) asyncOr(id string, run func() error, onBusy func()) error {
	if c.asyncSem != nil {
		select {
		case c.asyncSem <- struct{}{}:
		default:
			if onBusy != nil {
				onBusy()
			}
			return c.failHigh(id, "busy", "too many concurrent requests")
		}
	}
	go func() {
		if c.asyncSem != nil {
			defer func() { <-c.asyncSem }()
		}
		start := time.Now()
		if err := run(); err != nil {
			c.replyOrFail(id, nil, err)
		}
		if d := time.Since(start); d > 2*time.Second {
			log.Printf("mobile: request %s took %v (off the read loop)", id, d.Round(time.Millisecond))
		}
	}()
	return nil
}

// replyOrFail 回结果或错误：rpcError 带上它的错误码，文件不存在报 not_found。
func (c *conn) replyOrFail(id string, res any, err error) {
	if err == nil {
		c.reply(id, res)
		return
	}
	var re *rpcError
	var de *rpc.Error
	switch {
	case errors.As(err, &de):
		if len(de.Data) > 0 {
			c.failData(id, de.Code, de.Message, de.Data)
		} else {
			c.fail(id, de.Code, de.Message)
		}
	case errors.As(err, &re):
		c.fail(id, re.code, re.msg)
	case errors.Is(err, fs.ErrNotExist):
		c.fail(id, "not_found", errtext.TextIn(c.language(), err))
	default:
		c.fail(id, "internal_error", errtext.TextIn(c.language(), err))
	}
}

func (c *conn) stream(id string, result any) error {
	b, err := json.Marshal(map[string]any{"id": id, "ok": true, "streaming": true, "result": result})
	if err != nil {
		return err
	}
	kind, payload := c.prepareFrame(b, kindText)
	chunked := c.shouldChunk(kind, payload)
	if c.exceedsMaxFrame(payload, chunked) {
		log.Printf("mobile: dropping oversized stream frame for %s (%d bytes)", id, len(payload))
		return nil
	}
	return c.enqueueNormal(kind, payload, len(b))
}

func (c *conn) failPayload(id, code, msg string, data any) map[string]any {
	msg = errtext.MessageIn(c.language(), msg)
	detail := map[string]any{"code": code, "message": msg}
	if data != nil {
		detail["data"] = data
	}
	return map[string]any{"id": id, "ok": false, "error": detail}
}

// fail 回一个失败的应答（走 normQ）：错误码照旧给程序判断，说明按这条连接的语言给人看。
func (c *conn) fail(id, code, msg string) error {
	return c.failData(id, code, msg, nil)
}

func (c *conn) failData(id, code, msg string, data any) error {
	return c.sendJSON(c.failPayload(id, code, msg, data))
}

// failHigh 在读循环中非阻塞发送轻量错误应答（入 highQ），不让参数校验错卡住读循环。
func (c *conn) failHigh(id, code, msg string) error {
	return c.sendJSONHigh(c.failPayload(id, code, msg, nil), false)
}

// failSync 在关连前走 highQ 同步等待错误帧写出（最多 failSyncTimeout），避免关闭帧抢跑丢弃报错原因。
func (c *conn) failSync(id, code, msg string) error {
	return c.sendJSONHigh(c.failPayload(id, code, msg, nil), true)
}

func (c *conn) serve() {
	c.startWriter()
	defer c.stopWriter()
	bad := 0
	for {
		typ, raw, err := c.ws.Read(c.ctx)
		if err != nil {
			return
		}
		c.lastRead.Store(time.Now().UnixNano())
		kind, plain, err := c.sess.openMessage(typ, raw)
		if kind == kindBinary {
			// 手机的二进制帧只有上传的分段（bulk.go），别的解开只为让计数器前进
			if err != nil {
				return
			}
			if op, blob, payload, ok := parseBulk(plain); ok && op == opUploadChunk {
				c.uploadChunk(blob, payload)
			}
			continue
		}
		if err != nil {
			// 计数器对不上之后的帧都解不开，连续失败就断开让手机重连
			if bad++; bad >= 5 {
				c.ws.Close(4003, "Decrypt failed")
				return
			}
			continue
		}
		bad = 0
		var req request
		if json.Unmarshal(plain, &req) != nil || req.ID == "" {
			continue
		}
		if !c.srv.pair.valid(req.DeviceToken) {
			c.failSync(req.ID, "unauthorized", "device is no longer paired")
			c.ws.Close(4001, "Unauthorized")
			return
		}
		start := time.Now()
		err = c.dispatch(req)
		// 同一连接的请求在这里排队处理：一个卡住，后面的全部超时（手机上一直"电脑没有回应"）
		if d := time.Since(start); d > 2*time.Second {
			log.Printf("mobile: %s took %v", req.Method, d.Round(time.Millisecond))
		}
		if err != nil {
			var re *rpcError
			if errors.As(err, &re) {
				c.failHigh(req.ID, re.code, re.msg)
			} else {
				c.failHigh(req.ID, "internal_error", errtext.TextIn(c.language(), err))
			}
		}
	}
}

type rpcError struct{ code, msg string }

func (e *rpcError) Error() string { return e.code + ": " + e.msg }

func errorf(code, format string, a ...any) error {
	return &rpcError{code, fmt.Sprintf(format, a...)}
}

// startStream 登记一个流，返回它的 context；同 ID 的旧流先停掉。
func (c *conn) startStream(id string) context.Context {
	ctx, _ := c.startKeyedStream(id)
	return ctx
}

// startKeyedStream 用 key 登记取消。同 key 的新订阅替换旧订阅。
// gen 用来让退出的旧流不要删掉已经换上的新流。
func (c *conn) startKeyedStream(key string) (context.Context, uint64) {
	ctx, cancel := context.WithCancel(c.ctx)
	c.smu.Lock()
	if old := c.streams[key]; old != nil {
		old()
	}
	c.nextGen++
	gen := c.nextGen
	c.streams[key] = cancel
	c.streamGen[key] = gen
	c.smu.Unlock()
	return ctx, gen
}

func (c *conn) stopStream(id string) bool {
	c.smu.Lock()
	cancel := c.streams[id]
	delete(c.streams, id)
	delete(c.streamGen, id)
	c.smu.Unlock()
	if cancel != nil {
		cancel()
	}
	return cancel != nil
}

// stopStreamsPrefix 停掉某个前缀下的全部流。prefix 为空则全部停掉。
func (c *conn) stopStreamsPrefix(prefix string) {
	c.smu.Lock()
	var cancels []context.CancelFunc
	for id, cancel := range c.streams {
		if prefix == "" || strings.HasPrefix(id, prefix) {
			cancels = append(cancels, cancel)
			delete(c.streams, id)
			delete(c.streamGen, id)
		}
	}
	c.smu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (c *conn) endStream(id string) {
	c.smu.Lock()
	delete(c.streams, id)
	delete(c.streamGen, id)
	c.smu.Unlock()
}

func (c *conn) endStreamGen(id string, gen uint64) {
	c.smu.Lock()
	if c.streamGen[id] == gen {
		delete(c.streams, id)
		delete(c.streamGen, id)
	}
	c.smu.Unlock()
}

func (c *conn) stopStreams() {
	c.smu.Lock()
	for id, cancel := range c.streams {
		cancel()
		delete(c.streams, id)
		delete(c.streamGen, id)
	}
	c.smu.Unlock()
}
