package ioscond

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	coreDeviceProxyService = "com.apple.internal.devicecompute.CoreDeviceProxy"
	dtServiceHubName       = "com.apple.instruments.dtservicehub"
	conditionInducerChan   = "com.apple.instruments.server.services.ConditionInducer"
)

type tunnelParams struct {
	Type             string `json:"type"`
	ServerAddress    string `json:"serverAddress"`
	ServerRSDPort    uint16 `json:"serverRSDPort"`
	ClientParameters struct {
		Address string `json:"address"`
		Netmask string `json:"netmask"`
		Mtu     int    `json:"mtu"`
	} `json:"clientParameters"`
}

// exchangeCDTunnel 与设备侧 CoreDeviceProxy 交换 CDTunnel JSON 握手参数，获取隧道双端 IPv6 与动态 RSD 端口。
func exchangeCDTunnel(c net.Conn) (tunnelParams, error) {
	req, err := json.Marshal(map[string]any{
		"type": "clientHandshakeRequest",
		"mtu":  1280,
	})
	if err != nil {
		return tunnelParams{}, err
	}
	buf := make([]byte, 8+2+len(req))
	copy(buf[:8], "CDTunnel")
	binary.BigEndian.PutUint16(buf[8:10], uint16(len(req)))
	copy(buf[10:], req)
	if _, err := c.Write(buf); err != nil {
		return tunnelParams{}, fmt.Errorf("write CDTunnel handshake: %w", err)
	}

	var hdr [10]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil {
		return tunnelParams{}, fmt.Errorf("read CDTunnel header: %w", err)
	}
	if string(hdr[:8]) != "CDTunnel" {
		return tunnelParams{}, fmt.Errorf("unexpected CDTunnel magic %q", hdr[:8])
	}
	bodyLen := binary.BigEndian.Uint16(hdr[8:10])
	raw := make([]byte, bodyLen)
	if _, err := io.ReadFull(c, raw); err != nil {
		return tunnelParams{}, fmt.Errorf("read CDTunnel body: %w", err)
	}
	var params tunnelParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return tunnelParams{}, fmt.Errorf("parse CDTunnel response: %w", err)
	}
	if params.ServerAddress == "" || params.ServerRSDPort == 0 || params.ClientParameters.Address == "" {
		return tunnelParams{}, fmt.Errorf("incomplete CDTunnel parameters: %s", string(raw))
	}
	return params, nil
}

const (
	tcpFIN = 0x01
	tcpSYN = 0x02
	tcpRST = 0x04
	tcpPSH = 0x08
	tcpACK = 0x10
)

// uv6Stack 是跑在可靠 USB CoreDeviceProxy 字节流上的轻量用户态 IPv6/TCP 栈：
// 免 sudo、免创建系统 utun，仅服务点对点设备隧道中的 RSD 与 DTX 短/长连接。
type uv6Stack struct {
	rawConn  net.Conn
	localIP  [16]byte
	remoteIP [16]byte
	mtu      int

	writeMu  sync.Mutex
	mu       sync.Mutex
	flows    map[uint16]*uv6Conn
	nextPort atomic.Uint32
	closed   bool
	closeErr error
}

func newUV6Stack(rawConn net.Conn, localIPStr, remoteIPStr string, mtu int) (*uv6Stack, error) {
	lip := net.ParseIP(localIPStr).To16()
	rip := net.ParseIP(remoteIPStr).To16()
	if lip == nil || rip == nil {
		return nil, fmt.Errorf("invalid IPv6 tunnel endpoints: local=%q remote=%q", localIPStr, remoteIPStr)
	}
	if mtu < 576 {
		mtu = 1280
	}
	s := &uv6Stack{
		rawConn: rawConn,
		mtu:     mtu,
		flows:   make(map[uint16]*uv6Conn),
	}
	copy(s.localIP[:], lip)
	copy(s.remoteIP[:], rip)
	s.nextPort.Store(42000)
	go s.readLoop()
	return s, nil
}

func (s *uv6Stack) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	if s.closeErr == nil {
		s.closeErr = errors.New("tunnel closed")
	}
	flows := make([]*uv6Conn, 0, len(s.flows))
	for _, f := range s.flows {
		flows = append(flows, f)
	}
	s.flows = nil
	closeErr := s.closeErr
	s.mu.Unlock()
	for _, f := range flows {
		f.fail(closeErr)
	}
	return s.rawConn.Close()
}

func (s *uv6Stack) sendTCP(srcPort, dstPort uint16, seq, ack uint32, flags byte, window uint16, options, payload []byte) error {
	hdrLen := 20 + len(options)
	tcpLen := hdrLen + len(payload)
	pkt := make([]byte, 40+tcpLen)

	// IPv6 固定头（40 字节）
	pkt[0] = 0x60
	binary.BigEndian.PutUint16(pkt[4:6], uint16(tcpLen))
	pkt[6] = 6  // Next Header = TCP
	pkt[7] = 64 // Hop Limit
	copy(pkt[8:24], s.localIP[:])
	copy(pkt[24:40], s.remoteIP[:])

	// TCP 头与载荷
	tcp := pkt[40:]
	binary.BigEndian.PutUint16(tcp[0:2], srcPort)
	binary.BigEndian.PutUint16(tcp[2:4], dstPort)
	binary.BigEndian.PutUint32(tcp[4:8], seq)
	binary.BigEndian.PutUint32(tcp[8:12], ack)
	tcp[12] = byte((hdrLen / 4) << 4)
	tcp[13] = flags
	binary.BigEndian.PutUint16(tcp[14:16], window)
	copy(tcp[20:], options)
	copy(tcp[hdrLen:], payload)

	csum := tcpIPv6Checksum(s.localIP[:], s.remoteIP[:], tcp)
	binary.BigEndian.PutUint16(tcp[16:18], csum)

	s.writeMu.Lock()
	_, err := s.rawConn.Write(pkt)
	s.writeMu.Unlock()
	return err
}

func tcpIPv6Checksum(srcIP, dstIP, tcp []byte) uint16 {
	var sum uint32
	addWords := func(b []byte) {
		for i := 0; i+1 < len(b); i += 2 {
			sum += uint32(b[i])<<8 | uint32(b[i+1])
		}
		if len(b)%2 == 1 {
			sum += uint32(b[len(b)-1]) << 8
		}
	}
	addWords(srcIP)
	addWords(dstIP)
	var pseudoLen [8]byte
	binary.BigEndian.PutUint32(pseudoLen[0:4], uint32(len(tcp)))
	pseudoLen[7] = 6
	addWords(pseudoLen[:])
	addWords(tcp)
	for sum > 0xffff {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}

func (s *uv6Stack) readLoop() {
	br := bufio.NewReaderSize(s.rawConn, 64*1024)
	hdr := make([]byte, 40)
	buf := make([]byte, 65536)
	for {
		if _, err := io.ReadFull(br, hdr); err != nil {
			s.mu.Lock()
			s.closeErr = err
			s.mu.Unlock()
			_ = s.Close()
			return
		}
		if hdr[0]>>4 != 6 {
			s.mu.Lock()
			s.closeErr = fmt.Errorf("unexpected IP version %d on tunnel", hdr[0]>>4)
			s.mu.Unlock()
			_ = s.Close()
			return
		}
		payloadLen := int(binary.BigEndian.Uint16(hdr[4:6]))
		if payloadLen > len(buf) {
			buf = make([]byte, payloadLen)
		}
		payload := buf[:payloadLen]
		if _, err := io.ReadFull(br, payload); err != nil {
			s.mu.Lock()
			s.closeErr = err
			s.mu.Unlock()
			_ = s.Close()
			return
		}
		// 忽略 ICMPv6 等非 TCP 报文
		if hdr[6] != 6 || payloadLen < 20 {
			continue
		}
		srcPort := binary.BigEndian.Uint16(payload[0:2])
		dstPort := binary.BigEndian.Uint16(payload[2:4])
		seq := binary.BigEndian.Uint32(payload[4:8])
		ack := binary.BigEndian.Uint32(payload[8:12])
		dataOff := int(payload[12]>>4) * 4
		flags := payload[13]
		window := binary.BigEndian.Uint16(payload[14:16])
		if dataOff < 20 || dataOff > payloadLen {
			continue
		}
		opts := payload[20:dataOff]
		data := append([]byte(nil), payload[dataOff:]...)

		s.mu.Lock()
		c := s.flows[dstPort]
		s.mu.Unlock()
		if c == nil || c.dstPort != srcPort {
			continue
		}
		c.handleSegment(seq, ack, flags, window, opts, data)
	}
}

type uv6Conn struct {
	stack   *uv6Stack
	srcPort uint16
	dstPort uint16

	mu         sync.Mutex
	writeMu    sync.Mutex
	readCond   *sync.Cond
	writeCond  *sync.Cond
	synDone    chan error
	state      int // 0=synSent, 1=established, 2=closed
	sndNxt     uint32
	sndUna     uint32
	rcvNxt     uint32
	peerWnd    uint32
	mss        int
	recvBuf    bytes.Buffer
	ooo        map[uint32][]byte
	finPending bool
	finSeq     uint32
	peerClosed bool
	err        error
}

func (s *uv6Stack) Dial(ctx context.Context, dstPort uint16) (*uv6Conn, error) {
	var isnBytes [4]byte
	_, _ = rand.Read(isnBytes[:])
	isn := binary.BigEndian.Uint32(isnBytes[:])

	srcPort := uint16(s.nextPort.Add(1))
	localMSS := s.mtu - 60
	if localMSS < 536 {
		localMSS = 536
	}
	if localMSS > 1400 {
		localMSS = 1400
	}

	c := &uv6Conn{
		stack:   s,
		srcPort: srcPort,
		dstPort: dstPort,
		synDone: make(chan error, 1),
		sndNxt:  isn + 1,
		sndUna:  isn,
		peerWnd: 16384,
		mss:     localMSS,
		ooo:     make(map[uint32][]byte),
	}
	c.readCond = sync.NewCond(&c.mu)
	c.writeCond = sync.NewCond(&c.mu)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("tunnel closed")
	}
	s.flows[srcPort] = c
	s.mu.Unlock()

	mssOpt := []byte{0x02, 0x04, byte(localMSS >> 8), byte(localMSS)}
	if err := s.sendTCP(srcPort, dstPort, isn, 0, tcpSYN, 65535, mssOpt, nil); err != nil {
		s.removeFlow(srcPort)
		return nil, err
	}

	select {
	case err := <-c.synDone:
		if err != nil {
			s.removeFlow(srcPort)
			return nil, err
		}
		return c, nil
	case <-ctx.Done():
		s.removeFlow(srcPort)
		return nil, ctx.Err()
	}
}

func (s *uv6Stack) removeFlow(srcPort uint16) {
	s.mu.Lock()
	delete(s.flows, srcPort)
	s.mu.Unlock()
}

func parseMSSOption(opts []byte) int {
	for i := 0; i < len(opts); {
		kind := opts[i]
		if kind == 0 {
			break
		}
		if kind == 1 {
			i++
			continue
		}
		if i+1 >= len(opts) {
			break
		}
		l := int(opts[i+1])
		if l < 2 || i+l > len(opts) {
			break
		}
		if kind == 2 && l == 4 {
			return int(binary.BigEndian.Uint16(opts[i+2 : i+4]))
		}
		i += l
	}
	return 0
}

func (c *uv6Conn) fail(err error) {
	c.mu.Lock()
	if c.err == nil {
		c.err = err
	}
	wasSyn := c.state == 0
	c.state = 2
	c.readCond.Broadcast()
	c.writeCond.Broadcast()
	c.mu.Unlock()
	if wasSyn {
		select {
		case c.synDone <- err:
		default:
		}
	}
}

func (c *uv6Conn) handleSegment(seq, ack uint32, flags byte, window uint16, opts, data []byte) {
	c.mu.Lock()
	if c.state == 2 {
		c.mu.Unlock()
		return
	}
	if flags&tcpRST != 0 {
		c.mu.Unlock()
		c.fail(errors.New("connection reset by peer"))
		return
	}
	if c.state == 0 {
		if flags&(tcpSYN|tcpACK) == (tcpSYN|tcpACK) && ack == c.sndNxt {
			c.rcvNxt = seq + 1
			c.sndUna = ack
			if window > 0 {
				c.peerWnd = uint32(window)
			}
			if pmss := parseMSSOption(opts); pmss >= 536 && pmss < c.mss {
				c.mss = pmss
			}
			c.state = 1
			sndNxt := c.sndNxt
			rcvNxt := c.rcvNxt
			c.mu.Unlock()
			_ = c.stack.sendTCP(c.srcPort, c.dstPort, sndNxt, rcvNxt, tcpACK, 65535, nil, nil)
			select {
			case c.synDone <- nil:
			default:
			}
			return
		}
		c.mu.Unlock()
		return
	}

	if flags&tcpACK != 0 {
		// 仅接受落在 (sndUna, sndNxt] 区间内的合法 ACK，防止超前 ACK 令 sndNxt-sndUna 无符号下溢。
		if int32(ack-c.sndUna) > 0 && int32(ack-c.sndNxt) <= 0 {
			c.sndUna = ack
		}
		c.peerWnd = uint32(window)
		c.writeCond.Broadcast()
	}

	needAck := false
	if len(data) > 0 {
		diff := int32(seq - c.rcvNxt)
		if diff <= 0 {
			// 用 uint32 差值避免 int32(math.MinInt32) 取反溢出导致负数切片 panic。
			back := c.rcvNxt - seq
			if back < uint32(len(data)) {
				c.recvBuf.Write(data[back:])
				c.rcvNxt += uint32(len(data)) - back
				c.drainOOOLocked()
				c.readCond.Broadcast()
			}
		} else if len(c.ooo) < 64 {
			c.ooo[seq] = data
		}
		needAck = true
	}

	if flags&tcpFIN != 0 {
		finPos := seq + uint32(len(data))
		if finPos == c.rcvNxt {
			c.rcvNxt++
			c.finPending = false
			c.peerClosed = true
			c.readCond.Broadcast()
			needAck = true
		} else if int32(finPos-c.rcvNxt) > 0 {
			c.finPending = true
			c.finSeq = finPos
		}
	} else if c.finPending && c.rcvNxt == c.finSeq {
		c.rcvNxt++
		c.finPending = false
		c.peerClosed = true
		c.readCond.Broadcast()
		needAck = true
	}

	sndNxt := c.sndNxt
	rcvNxt := c.rcvNxt
	rcvWnd := c.advertisedWindowLocked()
	c.mu.Unlock()

	if needAck {
		_ = c.stack.sendTCP(c.srcPort, c.dstPort, sndNxt, rcvNxt, tcpACK, rcvWnd, nil, nil)
	}
}

func (c *uv6Conn) advertisedWindowLocked() uint16 {
	const maxBuf = 256 * 1024
	avail := maxBuf - c.recvBuf.Len()
	if avail <= 0 {
		return 0
	}
	if avail > 65535 {
		return 65535
	}
	return uint16(avail)
}

func (c *uv6Conn) drainOOOLocked() {
	for {
		progressed := false
		for k, seg := range c.ooo {
			if int32(k-c.rcvNxt) > 0 {
				continue
			}
			delete(c.ooo, k)
			back := c.rcvNxt - k
			if back < uint32(len(seg)) {
				c.recvBuf.Write(seg[back:])
				c.rcvNxt += uint32(len(seg)) - back
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	if c.finPending && c.rcvNxt == c.finSeq {
		c.rcvNxt++
		c.finPending = false
		c.peerClosed = true
	}
}

func (c *uv6Conn) Read(p []byte) (int, error) {
	c.mu.Lock()
	for c.recvBuf.Len() == 0 {
		if c.err != nil {
			err := c.err
			c.mu.Unlock()
			return 0, err
		}
		if c.peerClosed || c.state == 2 {
			c.mu.Unlock()
			return 0, io.EOF
		}
		c.readCond.Wait()
	}
	wasZero := c.advertisedWindowLocked() == 0
	n, err := c.recvBuf.Read(p)
	newWnd := c.advertisedWindowLocked()
	sndNxt := c.sndNxt
	rcvNxt := c.rcvNxt
	open := c.state == 1
	c.mu.Unlock()
	if wasZero && newWnd > 0 && open {
		_ = c.stack.sendTCP(c.srcPort, c.dstPort, sndNxt, rcvNxt, tcpACK, newWnd, nil, nil)
	}
	return n, err
}

func (c *uv6Conn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	total := 0
	for len(p) > 0 {
		c.mu.Lock()
		for {
			if c.err != nil {
				err := c.err
				c.mu.Unlock()
				return total, err
			}
			if c.state == 2 {
				c.mu.Unlock()
				return total, io.ErrClosedPipe
			}
			inFlight := c.sndNxt - c.sndUna
			if c.peerWnd > inFlight {
				break
			}
			// 对端零窗口等待期间定时唤醒并发送空 ACK 探测窗口更新，避免永久死锁。
			sndNxt := c.sndNxt
			rcvNxt := c.rcvNxt
			rcvWnd := c.advertisedWindowLocked()
			timer := time.AfterFunc(250*time.Millisecond, func() {
				c.mu.Lock()
				c.writeCond.Broadcast()
				c.mu.Unlock()
			})
			c.writeCond.Wait()
			if !timer.Stop() && c.state == 1 && c.peerWnd == 0 {
				c.mu.Unlock()
				_ = c.stack.sendTCP(c.srcPort, c.dstPort, sndNxt, rcvNxt, tcpACK, rcvWnd, nil, nil)
				c.mu.Lock()
			}
		}
		inFlight := c.sndNxt - c.sndUna
		avail := int(c.peerWnd - inFlight)
		n := min(len(p), c.mss, avail)
		seq := c.sndNxt
		ack := c.rcvNxt
		rcvWnd := c.advertisedWindowLocked()
		c.sndNxt += uint32(n)
		chunk := p[:n]
		c.mu.Unlock()

		if err := c.stack.sendTCP(c.srcPort, c.dstPort, seq, ack, tcpPSH|tcpACK, rcvWnd, nil, chunk); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}

func (c *uv6Conn) Close() error {
	c.mu.Lock()
	if c.state == 2 {
		c.mu.Unlock()
		return nil
	}
	sndNxt := c.sndNxt
	rcvNxt := c.rcvNxt
	c.sndNxt++
	c.state = 2
	c.readCond.Broadcast()
	c.writeCond.Broadcast()
	c.mu.Unlock()

	_ = c.stack.sendTCP(c.srcPort, c.dstPort, sndNxt, rcvNxt, tcpFIN|tcpACK, 65535, nil, nil)
	c.stack.removeFlow(c.srcPort)
	return nil
}
