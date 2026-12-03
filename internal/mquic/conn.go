package mquic

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/quic-go/quic-go"

	"posse/internal/deskrelay"
)

// relayEvery 是手机向中转重发登记的间隔：换网络后最多这么久中转就认得新地址。
const relayEvery = 5 * time.Second

// CloseError 是对方发来关闭帧后 Read 返回的错误。
type CloseError struct {
	Code   uint16
	Reason string
}

func (e *CloseError) Error() string {
	return fmt.Sprintf("mquic: closed by peer (%d %s)", e.Code, e.Reason)
}

// Conn 是一条连接上的那条流，按消息读写。读只能有一个调用方；写可以并发，按到达顺序整条写出。
type Conn struct {
	qc *quic.Conn
	st *quic.Stream
	r  *bufio.Reader

	// ReadLimit 是读一条消息的上限，默认 MaxMessage
	ReadLimit int

	wmu     sync.Mutex
	closing atomic.Bool

	// 拨号的一方自己开的 socket，连接结束时关掉
	tr *quic.Transport
	pc net.PacketConn

	once sync.Once
}

func newConn(qc *quic.Conn, st *quic.Stream) *Conn {
	return &Conn{qc: qc, st: st, r: bufio.NewReaderSize(st, 64<<10), ReadLimit: MaxMessage}
}

// Accept 等手机开流。
func Accept(ctx context.Context, qc *quic.Conn) (*Conn, error) {
	st, err := qc.AcceptStream(ctx)
	if err != nil {
		return nil, err
	}
	return newConn(qc, st), nil
}

// Dial 连到 addr。relayToken 不为空时 addr 是中转：先登记、等到回执再握手，中转不通时很快失败。
func Dial(ctx context.Context, addr string, relayToken []byte) (*Conn, error) {
	raddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	udp, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, err
	}
	var pc net.PacketConn = udp
	if len(relayToken) > 0 {
		relay := NewRelayConn(udp, raddr, deskrelay.RolePhone, relayToken, nil, relayEvery)
		pc = relay
		if err := waitAck(ctx, relay); err != nil {
			pc.Close()
			return nil, err
		}
	}
	return dialOver(ctx, pc, raddr)
}

// DialOver 在调用方提供的 PacketConn 上拨 QUIC 并开双向流（例如 tsnet 的 ListenPacket）。
// cfg 为 nil 时使用 Config()；连接结束或拨号失败时都会关闭 pc。
func DialOver(ctx context.Context, pc net.PacketConn, raddr net.Addr, cfg *quic.Config) (*Conn, error) {
	if cfg == nil {
		cfg = Config()
	}
	tr := &quic.Transport{Conn: pc}
	fail := func(err error) (*Conn, error) {
		tr.Close()
		pc.Close()
		return nil, err
	}
	qc, err := tr.Dial(ctx, raddr, ClientTLS(), cfg)
	if err != nil {
		return fail(err)
	}
	st, err := qc.OpenStreamSync(ctx)
	if err != nil {
		qc.CloseWithError(0, "")
		return fail(err)
	}
	c := newConn(qc, st)
	c.tr, c.pc = tr, pc
	go func() {
		<-qc.Context().Done()
		c.release()
	}()
	return c, nil
}

// dialOver 在 pc 上拨 QUIC、开流。连接结束时关掉 pc，失败时也关。
func dialOver(ctx context.Context, pc net.PacketConn, raddr *net.UDPAddr) (*Conn, error) {
	return DialOver(ctx, pc, raddr, Config())
}

// Prepared 是手机打洞用的新 socket，已经向中转问出了它在公网上的地址（Public），
// 交给 Mac 后由 Dial 向 Mac 的公网地址打洞并拨号。
type Prepared struct {
	rc     *RelayConn
	Public netip.AddrPort
}

// Prepare 开一个 socket，经 relay 探测它的公网地址。
func Prepare(ctx context.Context, relay string) (*Prepared, error) {
	raddr, err := net.ResolveUDPAddr("udp4", relay)
	if err != nil {
		return nil, err
	}
	udp, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return nil, err
	}
	rc := NewProbeConn(udp, raddr)
	pub, err := rc.Public(ctx, false)
	if err != nil {
		rc.Close()
		return nil, err
	}
	return &Prepared{rc: rc, Public: pub}, nil
}

// Dial 向 peer（Mac 中转出口的公网地址）连发打洞包，同时拨 QUIC。Mac 那边同时在向 Public 打洞，
// 两边的 NAT 都开了口子后握手才过得去；打不通时 ctx 到期失败。之后 socket 归返回的连接。
func (p *Prepared) Dial(ctx context.Context, peer string) (*Conn, error) {
	paddr, err := net.ResolveUDPAddr("udp4", peer)
	if err != nil {
		p.rc.Close()
		return nil, err
	}
	go p.rc.PunchTo(paddr, PunchFor)
	return dialOver(ctx, p.rc, paddr)
}

// Close 放弃这个 socket（没调 Dial 时）。
func (p *Prepared) Close() { p.rc.Close() }

// PunchFor 是两边打洞包连发多久：比手机打洞拨号的时限长一点。
const PunchFor = 4 * time.Second

const phoneWaitAckRetry = 300 * time.Millisecond

// waitAck 等中转回执。Transport 还没开始读 socket，自己读；前 1.5s 内每 300ms 补发一次登记包对抗首包丢包。
func waitAck(ctx context.Context, r *RelayConn) error {
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return ErrRelayTimeout
		}
		return err
	}
	deadline := time.Now().Add(1500 * time.Millisecond)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}

	var dlMu sync.Mutex
	var cancelled bool
	afterDone := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(afterDone)
		dlMu.Lock()
		cancelled = true
		r.conn.SetReadDeadline(time.Now())
		dlMu.Unlock()
	})
	defer func() {
		// 先等取消回调彻底退出再清除读期限，避免回调在清零之后再写回过期时间。
		if !stop() {
			<-afterDone
		}
		dlMu.Lock()
		r.conn.SetReadDeadline(time.Time{})
		dlMu.Unlock()
	}()

	buf := make([]byte, 64)
	nextRetry := time.Now().Add(phoneWaitAckRetry)
	for {
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return ErrRelayTimeout
			}
			return err
		}
		now := time.Now()
		if !now.Before(deadline) {
			return ErrRelayTimeout
		}
		step := nextRetry
		if deadline.Before(step) {
			step = deadline
		}
		dlMu.Lock()
		if cancelled {
			dlMu.Unlock()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ErrRelayTimeout
			}
			return ctx.Err()
		}
		r.conn.SetReadDeadline(step)
		dlMu.Unlock()

		n, addr, err := r.conn.ReadFromUDP(buf)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				if errors.Is(cerr, context.DeadlineExceeded) {
					return ErrRelayTimeout
				}
				return cerr
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if !time.Now().Before(deadline) {
					return ErrRelayTimeout
				}
				if _, werr := r.conn.WriteToUDP(r.reg(), r.relay); werr != nil {
					return werr
				}
				nextRetry = time.Now().Add(phoneWaitAckRetry)
				continue
			}
			return err
		}
		if addr.Port != r.relay.Port || !addr.IP.Equal(r.relay.IP) {
			continue
		}
		if deskrelay.IsAck(buf[:n], deskrelay.RolePhone) {
			return nil
		}
		if deskrelay.IsDenied(buf[:n], deskrelay.RolePhone) {
			return ErrRelayDenied
		}
	}
}

// Read 读一条消息。对方发来关闭帧时关掉连接，返回 *CloseError。
func (c *Conn) Read() (byte, []byte, error) {
	typ, p, err := ReadMessage(c.r, c.ReadLimit)
	if err != nil {
		return 0, nil, err
	}
	if typ == Close {
		code, reason, _ := ParseClose(p)
		c.qc.CloseWithError(quic.ApplicationErrorCode(code), reason)
		return 0, nil, &CloseError{Code: code, Reason: reason}
	}
	return typ, p, nil
}

// ErrClosing 是 Close 之后再写。
var ErrClosing = errors.New("mquic: closing")

func (c *Conn) Write(typ byte, p []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closing.Load() {
		return ErrClosing
	}
	return WriteMessage(c.st, typ, p)
}

// Closing 是已经调过 Close。
func (c *Conn) Closing() bool { return c.closing.Load() }

func (c *Conn) SetReadDeadline(t time.Time) error  { return c.st.SetReadDeadline(t) }
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.st.SetWriteDeadline(t) }

// Context 在连接断开时结束。
func (c *Conn) Context() context.Context { return c.qc.Context() }

func (c *Conn) RemoteAddr() net.Addr { return c.qc.RemoteAddr() }

// RTTStats 返回 QUIC 传输层维护的 RTT 统计（RFC 9002 SmoothedRTT / LatestRTT / MinRTT）。
// 连接尚未拿到有效样本或已无效时 ok 为 false。
func (c *Conn) RTTStats() (smoothed, latest, min time.Duration, ok bool) {
	if c == nil || c.qc == nil {
		return 0, 0, 0, false
	}
	st := c.qc.ConnectionStats()
	if st.SmoothedRTT <= 0 {
		return 0, 0, 0, false
	}
	return st.SmoothedRTT, st.LatestRTT, st.MinRTT, true
}

// Close 排在正在写的那条后面发关闭帧、关流，等对方关连接（最多 2 秒）再自己关。不阻塞；
// 之后的 Write 返回 ErrClosing。
func (c *Conn) Close(code uint16, reason string) {
	if c.closing.Swap(true) {
		return
	}
	go func() {
		c.wmu.Lock()
		c.st.SetWriteDeadline(time.Now().Add(2 * time.Second))
		WriteMessage(c.st, Close, CloseFrame(code, reason))
		c.st.Close()
		c.wmu.Unlock()
		select {
		case <-c.qc.Context().Done():
		case <-time.After(2 * time.Second):
		}
		c.qc.CloseWithError(quic.ApplicationErrorCode(code), reason)
	}()
}

// CloseNow 直接断开，不等还没发出去的数据。
func (c *Conn) CloseNow() {
	c.qc.CloseWithError(0, "")
}

func (c *Conn) release() {
	c.once.Do(func() {
		if c.tr != nil {
			c.tr.Close()
			c.pc.Close()
		}
	})
}
