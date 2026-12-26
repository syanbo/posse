package deskclient

import (
	"context"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"posse/internal/desk"
	"posse/internal/deskrelay"
)

// Config 是客户端 UDP 桌面会话的连接与回调参数。
type Config struct {
	Host       string // 远端主机直连 IP/主机名（LAN 或 Tailscale IP）
	Port       int    // 远端 UDP 端口
	TSHost     string // 可选：内置 Tailscale 节点 IP
	TSPort     int    // 可选：内置 Tailscale UDP 端口
	TSListen   func(network, addr string) (net.PacketConn, error)
	Relay      string // 可选：deskrelay UDP 地址
	RelayToken []byte // 可选：deskrelay 令牌
	OnPunch    func(ctx context.Context, publicAddr string) (string, error)
	Secret     []byte
	Nonce      []byte
	OnFrame    func(AssembledFrame)
	OnAudio    func(desk.AudioPacket)
	OnCursor   func(desk.CursorShape)
	OnStats    func(ClientStats)
	OnError    func(error)
}

// ClientStats 是客户端侧的实时链路与解码指标（供观看窗顶栏显示）。
type ClientStats struct {
	RTTMs         int64
	FPS           float64
	DecodedFrames uint64
	LossRate      float64
	Route         string // "direct" | "ts" | "relay" | "connecting"
}

// Session 管理加密 UDP 接收、NACK/Parity 还原、100ms 报告、RTT 计算与必达输入重传队列。
type Session struct {
	cfg      Config
	sealAEAD cipher.AEAD
	openAEAD cipher.AEAD

	conn        net.PacketConn
	tsConn      net.PacketConn
	relayConn   net.PacketConn
	peerAddr    net.Addr
	tsAddr      net.Addr
	relayAddr   net.Addr
	punchAddr   atomic.Pointer[net.UDPAddr]
	punchOnce   sync.Once
	route       string
	lastRouteRx time.Time
	locked      atomic.Bool

	sendMu sync.Mutex
	sendN  uint64
	replay desk.Replay
	mono0  time.Time

	inMu        sync.Mutex
	nextSeq     uint32
	pendingIn   []desk.Event
	lastMove    *desk.Event
	lastInputTx time.Time

	statMu        sync.Mutex
	rttMs         int64
	lastFrameAt   time.Time
	lastGapUs     uint32
	queueBaseNs   int64
	hasQueueBase  bool
	lastQueueUs   uint64
	hasQueue      bool
	decodedFrames uint64
	fpsCount      uint64
	fpsAt         time.Time
	lastFPS       float64
	lastLossRate  float64

	confirmedLTR   atomic.Uint64
	keyReqAt       atomic.Int64
	lastCursorHash atomic.Uint32

	cancel context.CancelFunc
	done   chan struct{}
	closed atomic.Bool
}

func Start(ctx context.Context, cfg Config) (*Session, error) {
	if len(cfg.Secret) == 0 || len(cfg.Nonce) == 0 {
		return nil, errors.New("deskclient: secret and nonce are required")
	}
	toMobile, toMac, err := desk.DeriveKeys(cfg.Secret, cfg.Nonce)
	if err != nil {
		return nil, err
	}
	openAEAD, err := desk.NewAEAD(toMobile)
	if err != nil {
		return nil, err
	}
	sealAEAD, err := desk.NewAEAD(toMac)
	if err != nil {
		return nil, err
	}

	var conn net.PacketConn
	var peerAddr net.Addr
	route := "connecting"
	if cfg.Host != "" && cfg.Port > 0 {
		addr, err := net.ResolveUDPAddr("udp", net.JoinHostPort(cfg.Host, itoa(cfg.Port)))
		if err == nil {
			c, err := net.ListenPacket("udp", ":0")
			if err == nil {
				conn = c
				peerAddr = addr
				route = "direct"
			}
		}
	}

	var tsConn net.PacketConn
	var tsAddr net.Addr
	if cfg.TSHost != "" && cfg.TSPort > 0 && (cfg.TSListen != nil || cfg.TSHost != cfg.Host) {
		if a, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(cfg.TSHost, itoa(cfg.TSPort))); err == nil {
			listenTS := cfg.TSListen
			if listenTS == nil {
				listenTS = net.ListenPacket
			}
			if c, err := listenTS("udp4", ":0"); err == nil {
				tsConn = c
				tsAddr = a
				if conn == nil {
					route = "ts"
				}
			}
		}
	}

	var relayConn net.PacketConn
	var relayAddr net.Addr
	if cfg.Relay != "" && len(cfg.RelayToken) == deskrelay.TokenLen {
		if a, err := net.ResolveUDPAddr("udp4", cfg.Relay); err == nil {
			var c net.PacketConn
			// 非环回中转优先绑定物理网卡绕开 Surge/Clash 等系统代理（MF-6），失败再回退普通 UDP socket
			if a.IP != nil && !a.IP.IsLoopback() {
				if phys, err := desk.ListenPhysical(); err == nil {
					c = phys
				}
			}
			if c == nil {
				c, _ = net.ListenPacket("udp4", ":0")
			}
			if c != nil {
				relayConn = c
				relayAddr = a
				if conn == nil && tsConn == nil {
					route = "relay"
				}
			}
		}
	}

	if conn == nil && tsConn == nil && relayConn == nil {
		return nil, errors.New("deskclient: no reachable UDP route to host")
	}
	if err := ctx.Err(); err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		if tsConn != nil {
			_ = tsConn.Close()
		}
		if relayConn != nil {
			_ = relayConn.Close()
		}
		return nil, err
	}

	runCtx, cancel := context.WithCancel(ctx)
	s := &Session{
		cfg:       cfg,
		sealAEAD:  sealAEAD,
		openAEAD:  openAEAD,
		conn:      conn,
		tsConn:    tsConn,
		relayConn: relayConn,
		peerAddr:  peerAddr,
		tsAddr:    tsAddr,
		relayAddr: relayAddr,
		route:     route,
		mono0:     time.Now(),
		fpsAt:     time.Now(),
		cancel:    cancel,
		done:      make(chan struct{}),
	}

	go s.run(runCtx)
	return s, nil
}

// ConfirmDecodedLTR 仅在 VTDecompressionSession 输出回调确认 status == noErr 后调用（MF-2），
// 推进发送给主机的 ackFrame，确保 LTR 参考链绝不被损坏帧污染。
func (s *Session) ConfirmDecodedLTR(frameNo uint64) {
	if frameNo == 0 {
		return
	}
	for {
		cur := s.confirmedLTR.Load()
		if frameNo <= cur {
			return
		}
		if s.confirmedLTR.CompareAndSwap(cur, frameNo) {
			return
		}
	}
}

// RequestKeyframe 带冷却节流向主机请求关键帧（例如解码器 flush 或首次起播时）。
func (s *Session) RequestKeyframe() {
	now := time.Now().UnixNano()
	prev := s.keyReqAt.Load()
	if now-prev < int64(250*time.Millisecond) {
		return
	}
	if !s.keyReqAt.CompareAndSwap(prev, now) {
		return
	}
	_ = s.sendPacket(desk.PacketKeyframe, nil)
}

func (s *Session) Close() {
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	s.cancel()
	if s.conn != nil {
		_ = s.conn.Close()
	}
	if s.tsConn != nil {
		_ = s.tsConn.Close()
	}
	if s.relayConn != nil {
		_ = s.relayConn.Close()
	}
	<-s.done
	s.inMu.Lock()
	clear(s.pendingIn)
	s.pendingIn = nil
	s.lastMove = nil
	s.inMu.Unlock()
}

func (s *Session) Stats() ClientStats {
	s.statMu.Lock()
	defer s.statMu.Unlock()
	route := s.route
	if route == "punch" {
		route = "direct"
	}
	return ClientStats{
		RTTMs:         s.rttMs,
		FPS:           s.lastFPS,
		DecodedFrames: s.decodedFrames,
		LossRate:      s.lastLossRate,
		Route:         route,
	}
}

func (s *Session) SendMove(x, y uint16) {
	ev := desk.Event{Kind: desk.EventMove, X: x, Y: y}
	s.inMu.Lock()
	s.lastMove = &ev
	s.inMu.Unlock()
	s.flushInput()
}

func (s *Session) SendButton(down bool, button, clicks byte, x, y uint16) {
	kind := desk.EventUp
	if down {
		kind = desk.EventDown
	}
	s.enqueueReliable(desk.Event{Kind: kind, Button: button, Clicks: clicks, X: x, Y: y})
}

func (s *Session) SendScroll(dx, dy int16) {
	s.enqueueReliable(desk.Event{Kind: desk.EventScroll, DX: dx, DY: dy})
}

func (s *Session) SendKey(down bool, hid uint16, mods byte) {
	kind := desk.EventKeyUp
	if down {
		kind = desk.EventKeyDown
	}
	s.enqueueReliable(desk.Event{Kind: kind, HID: hid, Mods: mods})
}

func (s *Session) SendText(text string, mods byte) {
	if text == "" {
		return
	}
	s.enqueueReliable(desk.Event{Kind: desk.EventText, Text: text, Mods: mods})
}

func (s *Session) SendPassword(password string) {
	if password == "" {
		return
	}
	s.enqueueReliable(desk.Event{Kind: desk.EventPassword, Text: password})
}

func (s *Session) SendMagnify(phase byte, x, y uint16, delta int16) {
	s.enqueueReliable(desk.Event{Kind: desk.EventMagnify, Phase: phase, X: x, Y: y, Delta: delta})
}

func (s *Session) enqueueReliable(ev desk.Event) {
	s.inMu.Lock()
	s.nextSeq++
	ev.Seq = s.nextSeq
	s.pendingIn = append(s.pendingIn, ev)
	if len(s.pendingIn) > 64 {
		drop := len(s.pendingIn) - 64
		clear(s.pendingIn[:drop])
		s.pendingIn = append([]desk.Event(nil), s.pendingIn[drop:]...)
	}
	s.inMu.Unlock()
	s.flushInput()
}

func (s *Session) ackInput(ack uint64) {
	s.inMu.Lock()
	kept := s.pendingIn[:0]
	for _, ev := range s.pendingIn {
		if uint64(ev.Seq) > ack {
			kept = append(kept, ev)
		}
	}
	clear(s.pendingIn[len(kept):])
	s.pendingIn = kept
	s.inMu.Unlock()
}

func (s *Session) flushInput() {
	s.inMu.Lock()
	if len(s.pendingIn) == 0 && s.lastMove == nil {
		s.inMu.Unlock()
		return
	}
	batch := make([]desk.Event, 0, len(s.pendingIn)+1)
	batch = append(batch, s.pendingIn...)
	if s.lastMove != nil {
		batch = append(batch, *s.lastMove)
		s.lastMove = nil
	}
	s.lastInputTx = time.Now()
	s.inMu.Unlock()

	plain, err := desk.EncodeInput(batch)
	clear(batch)
	if err != nil {
		return
	}
	defer clear(plain)
	_ = s.sendPacket(desk.PacketInput, plain)
}

func (s *Session) run(ctx context.Context) {
	defer close(s.done)

	re := NewReassembler()
	type inbound struct {
		data  []byte
		from  net.Addr
		route string
	}
	pktCh := make(chan inbound, 256)

	readLoop := func(c net.PacketConn, route string) {
		buf := make([]byte, desk.PacketLimit+64)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			cp := make([]byte, n)
			copy(cp, buf[:n])
			select {
			case pktCh <- inbound{data: cp, from: from, route: route}:
			case <-ctx.Done():
				return
			}
		}
	}
	if s.conn != nil {
		go readLoop(s.conn, "direct")
	}
	if s.tsConn != nil {
		go readLoop(s.tsConn, "ts")
	}
	if s.relayConn != nil {
		go readLoop(s.relayConn, "relay")
		_, _ = s.relayConn.WriteTo(deskrelay.Register(deskrelay.RolePhone, s.cfg.RelayToken), s.relayAddr)
		if s.cfg.OnPunch != nil {
			_, _ = s.relayConn.WriteTo(deskrelay.Probe(), s.relayAddr)
		}
	}

	// 启动立即发 hello 并请求首帧关键帧
	_ = s.sendHello()

	reportTick := time.NewTicker(100 * time.Millisecond)
	defer reportTick.Stop()
	nackTick := time.NewTicker(12 * time.Millisecond)
	defer nackTick.Stop()
	helloTick := time.NewTicker(time.Second)
	defer helloTick.Stop()
	relayTick := time.NewTicker(10 * time.Second)
	defer relayTick.Stop()

	gotAnyPacket := false

	for {
		select {
		case <-ctx.Done():
			return
		case in := <-pktCh:
			if in.route == "relay" && deskrelay.IsControl(in.data) {
				if pub, ok := deskrelay.ParseProbeReply(in.data); ok && s.cfg.OnPunch != nil {
					s.startPunch(ctx, pub.String())
				}
				continue
			}
			kind, counter, plain, err := desk.Open(s.openAEAD, desk.DirToMobile, in.data)
			if err != nil {
				continue
			}
			if !s.replay.Accept(counter) {
				continue
			}
			gotAnyPacket = true
			routeIn := in.route
			if routeIn == "relay" && s.relayAddr != nil && in.from != nil && in.from.String() != s.relayAddr.String() {
				if pa := s.punchAddr.Load(); pa != nil && in.from.String() == pa.String() {
					routeIn = "punch"
				}
			}
			now := time.Now()
			s.statMu.Lock()
			// MF-6：按固定优先级 direct(3) > punch(3) > ts(2) > relay(1) 单向升级路由，防止 direct/ts 逐包乒乓，
			// 且处于 relay 时仍保持直连/TS/打洞探测能力。
			if !s.locked.Load() || routeRank(routeIn) > routeRank(s.route) {
				s.route = routeIn
				s.locked.Store(true)
				s.lastRouteRx = now
			} else if routeIn == s.route {
				s.lastRouteRx = now
			}
			s.statMu.Unlock()

			switch kind {
			case desk.PacketVideo:
				frames, needKey := re.PushVideo(plain, now)
				s.emitFrames(frames, now)
				if needKey {
					s.RequestKeyframe()
				}
			case desk.PacketParity:
				frames, needKey := re.PushParity(plain, now)
				s.emitFrames(frames, now)
				if needKey {
					s.RequestKeyframe()
				}
			case desk.PacketTail:
				if len(plain) >= 2 {
					re.PushTail(binary.BigEndian.Uint16(plain[:2]), now)
				}
			case desk.PacketBeat:
				s.handleBeat(plain, now)
			case desk.PacketAudio:
				if s.cfg.OnAudio != nil {
					if pkt, aerr := desk.DecodeAudioPacket(plain); aerr == nil {
						s.cfg.OnAudio(pkt)
					}
				}
			case desk.PacketCursor:
				if s.cfg.OnCursor != nil {
					if shape, cerr := desk.DecodeCursorShape(plain); cerr == nil {
						if shape.Hash == 0 || s.lastCursorHash.Swap(shape.Hash) != shape.Hash {
							s.cfg.OnCursor(shape)
						}
					}
				}
			}

		case <-nackTick.C:
			now := time.Now()
			seqs, frames, needKey := re.CollectNACKs(now)
			s.emitFrames(frames, now)
			if len(seqs) > 0 {
				buf := make([]byte, len(seqs)*2)
				for i, sq := range seqs {
					binary.BigEndian.PutUint16(buf[i*2:], sq)
				}
				_ = s.sendPacket(desk.PacketNack, buf)
			}
			if needKey {
				s.RequestKeyframe()
			}
			// 必达输入超时重传（每 40ms）
			s.inMu.Lock()
			hasPending := len(s.pendingIn) > 0 && time.Since(s.lastInputTx) >= 40*time.Millisecond
			s.inMu.Unlock()
			if hasPending {
				s.flushInput()
			}

		case <-reportTick.C:
			loss, pkts := re.TakeReportCounters()
			s.sendReport(loss, pkts)

		case <-relayTick.C:
			if s.relayConn != nil && s.relayAddr != nil {
				s.statMu.Lock()
				curRoute := s.route
				s.statMu.Unlock()
				if !gotAnyPacket || curRoute == "relay" {
					_, _ = s.relayConn.WriteTo(deskrelay.Register(deskrelay.RolePhone, s.cfg.RelayToken), s.relayAddr)
				}
			}

		case <-helloTick.C:
			s.statMu.Lock()
			curRoute := s.route
			lastRx := s.lastRouteRx
			s.statMu.Unlock()

			// 当前锁定路由连续 2s 无入包时解锁允许回退（应对 Wi-Fi 漫游或直连断流）
			if gotAnyPacket && s.locked.Load() && !lastRx.IsZero() && time.Since(lastRx) >= 2*time.Second {
				s.locked.Store(false)
				_ = s.sendHello()
			} else if !gotAnyPacket {
				_ = s.sendHello()
			} else if curRoute == "relay" {
				// 处于中转时持续探测直连 / Tailscale / NAT 打洞，一旦打通立即无感升级
				s.probeBetterRoutes()
			}
			if s.cfg.OnStats != nil {
				s.cfg.OnStats(s.Stats())
			}
		}
	}
}

func (s *Session) emitFrames(frames []AssembledFrame, now time.Time) {
	for _, f := range frames {
		s.recordFrameTiming(f.CaptureUnixNano, now)
		if s.cfg.OnFrame != nil {
			s.cfg.OnFrame(f)
		}
	}
}

func (s *Session) recordFrameTiming(capNs int64, now time.Time) {
	s.statMu.Lock()
	defer s.statMu.Unlock()
	if !s.lastFrameAt.IsZero() {
		if gap := now.Sub(s.lastFrameAt); gap > 0 && gap < time.Second {
			s.lastGapUs = uint32(gap / time.Microsecond)
		}
	}
	s.lastFrameAt = now
	if capNs > 0 {
		diff := now.UnixNano() - capNs
		if !s.hasQueueBase || diff < s.queueBaseNs {
			s.queueBaseNs = diff
			s.hasQueueBase = true
		}
		if q := diff - s.queueBaseNs; q >= 0 {
			s.lastQueueUs = uint64(q / int64(time.Microsecond))
			s.hasQueue = true
		}
	}
	s.decodedFrames++
	s.fpsCount++
	if dt := now.Sub(s.fpsAt); dt >= time.Second {
		s.lastFPS = float64(s.fpsCount) / dt.Seconds()
		s.fpsCount = 0
		s.fpsAt = now
	}
}

func (s *Session) handleBeat(plain []byte, now time.Time) {
	if len(plain) < 16 {
		return
	}
	ack := binary.BigEndian.Uint64(plain[8:16])
	s.ackInput(ack)
	if len(plain) >= 28 {
		echoMonoUs := binary.BigEndian.Uint64(plain[16:24])
		holdUs := binary.BigEndian.Uint32(plain[24:28])
		nowUs := uint64(now.Sub(s.mono0) / time.Microsecond)
		if echoMonoUs > 0 && nowUs >= echoMonoUs {
			rttUs := nowUs - echoMonoUs
			if rttUs > uint64(holdUs) {
				rttUs -= uint64(holdUs)
			}
			s.statMu.Lock()
			s.rttMs = int64(rttUs / 1000)
			s.statMu.Unlock()
		}
	}
}

func routeRank(r string) int {
	switch r {
	case "direct", "punch":
		return 3
	case "ts":
		return 2
	case "relay":
		return 1
	default:
		return 0
	}
}

func (s *Session) startPunch(ctx context.Context, publicAddr string) {
	s.punchOnce.Do(func() {
		go func() {
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			peerPub, err := s.cfg.OnPunch(pctx, publicAddr)
			if err != nil || peerPub == "" {
				return
			}
			addr, err := net.ResolveUDPAddr("udp4", peerPub)
			if err != nil {
				return
			}
			s.punchAddr.Store(addr)
			if s.relayConn != nil {
				for range 3 {
					_, _ = s.relayConn.WriteTo(deskrelay.Punch(), addr)
				}
			}
			s.probeBetterRoutes()
		}()
	})
}

func (s *Session) probeBetterRoutes() {
	s.sendMu.Lock()
	s.sendN++
	n := s.sendN
	s.sendMu.Unlock()
	pkt, err := desk.Seal(s.sealAEAD, desk.DirToMac, desk.PacketHello, n, nil)
	if err != nil {
		return
	}
	if s.conn != nil && s.peerAddr != nil {
		_, _ = s.conn.WriteTo(pkt, s.peerAddr)
	}
	if s.tsConn != nil && s.tsAddr != nil {
		_, _ = s.tsConn.WriteTo(pkt, s.tsAddr)
	}
	if pa := s.punchAddr.Load(); pa != nil && s.relayConn != nil {
		_, _ = s.relayConn.WriteTo(pkt, pa)
	}
}

func (s *Session) sendHello() error {
	return s.sendPacket(desk.PacketHello, nil)
}

func (s *Session) sendReport(loss, pkts uint32) {
	var b [52]byte
	now := time.Now()
	s.statMu.Lock()
	gapUs := s.lastGapUs
	queueUs := s.lastQueueUs
	hasQ := s.hasQueue
	if total := uint64(loss) + uint64(pkts); total > 0 {
		s.lastLossRate = float64(loss) / float64(total)
	}
	s.statMu.Unlock()

	binary.BigEndian.PutUint64(b[0:8], uint64(now.UnixNano()))
	binary.BigEndian.PutUint32(b[8:12], loss)
	binary.BigEndian.PutUint32(b[12:16], pkts)
	binary.BigEndian.PutUint64(b[16:24], queueUs)
	if hasQ {
		binary.BigEndian.PutUint64(b[24:32], 1)
	}
	binary.BigEndian.PutUint32(b[32:36], gapUs)
	monoUs := uint64(now.Sub(s.mono0) / time.Microsecond)
	if monoUs == 0 {
		monoUs = 1
	}
	binary.BigEndian.PutUint64(b[36:44], monoUs)
	binary.BigEndian.PutUint64(b[44:52], s.confirmedLTR.Load())
	_ = s.sendPacket(desk.PacketReport, b[:])
}

func (s *Session) sendPacket(kind byte, plain []byte) error {
	s.sendMu.Lock()
	s.sendN++
	n := s.sendN
	s.sendMu.Unlock()

	pkt, err := desk.Seal(s.sealAEAD, desk.DirToMac, kind, n, plain)
	if err != nil {
		return err
	}
	s.statMu.Lock()
	curRoute := s.route
	locked := s.locked.Load()
	s.statMu.Unlock()

	var lastErr error
	if s.conn != nil && s.peerAddr != nil && (!locked || curRoute == "direct") {
		if _, err := s.conn.WriteTo(pkt, s.peerAddr); err != nil {
			lastErr = err
		}
	}
	if s.tsConn != nil && s.tsAddr != nil && (!locked || curRoute == "ts") {
		if _, err := s.tsConn.WriteTo(pkt, s.tsAddr); err != nil {
			lastErr = err
		}
	}
	if s.relayConn != nil && s.relayAddr != nil && (!locked || curRoute == "relay") {
		if _, err := s.relayConn.WriteTo(pkt, s.relayAddr); err != nil {
			lastErr = err
		}
	}
	if pa := s.punchAddr.Load(); pa != nil && s.relayConn != nil && (!locked || curRoute == "punch") {
		if _, err := s.relayConn.WriteTo(pkt, pa); err != nil {
			lastErr = err
		}
	}
	return lastErr
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
