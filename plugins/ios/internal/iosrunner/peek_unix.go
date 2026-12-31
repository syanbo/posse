//go:build unix

package iosrunner

import (
	"errors"
	"net"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// errStaleIdleConn 仅在向底层 socket 写出任何字节之前检测到对端已关闭时返回，
// 调用方据此可 100% 安全重拨而不重放任何已发出的写操作。
var errStaleIdleConn = errors.New("stale idle runner connection closed by peer")

const idleProbeThreshold = 500 * time.Millisecond

type peekableConn struct {
	net.Conn
	lastActive atomic.Int64
}

func wrapPeekableConn(c net.Conn) net.Conn {
	if c == nil {
		return nil
	}
	p := &peekableConn{Conn: c}
	p.lastActive.Store(time.Now().UnixNano())
	return p
}

func (p *peekableConn) Read(b []byte) (int, error) {
	n, err := p.Conn.Read(b)
	if n > 0 {
		p.lastActive.Store(time.Now().UnixNano())
	}
	return n, err
}

func (p *peekableConn) Write(b []byte) (int, error) {
	if len(b) > 0 {
		last := p.lastActive.Load()
		if last > 0 && time.Since(time.Unix(0, last)) >= idleProbeThreshold {
			if p.isPeerClosed() {
				_ = p.Conn.Close()
				return 0, errStaleIdleConn
			}
		}
	}
	n, err := p.Conn.Write(b)
	if n > 0 {
		p.lastActive.Store(time.Now().UnixNano())
	}
	return n, err
}

// isPeerClosed 在不消耗缓冲字节的前提下通过 MSG_PEEK|MSG_DONTWAIT 检测对端是否已发送 FIN 或 RST。
func (p *peekableConn) isPeerClosed() bool {
	sc, ok := p.Conn.(syscall.Conn)
	if !ok {
		return false
	}
	rc, err := sc.SyscallConn()
	if err != nil {
		return false
	}
	closed := false
	// 必须使用 rc.Control 而非 rc.Read：Keep-Alive 复用期间 net/http readLoop 已长期持有 fd.readLock，
	// 调用 rc.Read 会在等待 readLock 时与 writeLoop 永久互锁；RawControl 仅增加 fd 引用计数，无锁阻塞风险。
	_ = rc.Control(func(fd uintptr) {
		var scratch [1]byte
		n, _, rerr := unix.Recvfrom(int(fd), scratch[:], unix.MSG_PEEK|unix.MSG_DONTWAIT)
		if rerr == nil && n == 0 {
			closed = true
		} else if rerr != nil && rerr != unix.EAGAIN && rerr != unix.EWOULDBLOCK {
			closed = true
		}
	})
	return closed
}
