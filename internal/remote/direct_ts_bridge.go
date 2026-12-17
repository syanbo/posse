package remote

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"path/filepath"
	"sync"
	"time"

	"posse/internal/rpc"
)

// OpenLocalTSPacketConn 通过本机 possed 的 direct.ts.udp 流式代理打开内置用户态 Tailscale（tsnet）UDP 通道，
// 让 GUI 进程在不安装系统级 Tailscale.app 的情况下也能经内置 tslink 直连 100.64.x.x 节点（SF-2A-R2 / SF-2A-F1）。
func OpenLocalTSPacketConn(ctx context.Context, localHome, target string) (net.PacketConn, error) {
	if localHome == "" {
		return nil, errors.New("local home required")
	}
	targetAddr, err := net.ResolveUDPAddr("udp4", target)
	if err != nil {
		return nil, err
	}
	sock := filepath.Join(localHome, "possed.sock")
	var ack struct {
		OK    bool   `json:"ok"`
		Local string `json:"local"`
	}
	conn, br, err := rpc.Open(ctx, sock, "direct.ts.udp", map[string]any{"target": target}, &ack)
	if err != nil {
		return nil, err
	}
	localAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
	if ack.Local != "" {
		if parsed, perr := net.ResolveUDPAddr("udp", ack.Local); perr == nil {
			localAddr = parsed
		}
	}
	return &tsProxyPacketConn{
		conn:   conn,
		r:      br,
		local:  localAddr,
		remote: targetAddr,
	}, nil
}

type tsProxyPacketConn struct {
	conn   net.Conn
	r      *bufio.Reader
	local  *net.UDPAddr
	remote *net.UDPAddr

	rmu sync.Mutex
	wmu sync.Mutex
}

func (c *tsProxyPacketConn) ReadFrom(p []byte) (int, net.Addr, error) {
	c.rmu.Lock()
	defer c.rmu.Unlock()
	var hdr [2]byte
	if _, err := io.ReadFull(c.r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := int(binary.BigEndian.Uint16(hdr[:]))
	if n == 0 {
		return 0, c.remote, nil
	}
	if n <= len(p) {
		if _, err := io.ReadFull(c.r, p[:n]); err != nil {
			return 0, nil, err
		}
		return n, c.remote, nil
	}
	tmp := make([]byte, n)
	if _, err := io.ReadFull(c.r, tmp); err != nil {
		return 0, nil, err
	}
	copied := copy(p, tmp)
	return copied, c.remote, nil
}

func (c *tsProxyPacketConn) WriteTo(p []byte, _ net.Addr) (int, error) {
	if len(p) > 65535 {
		return 0, errors.New("udp payload exceeds 65535 bytes")
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	frame := make([]byte, 2+len(p))
	binary.BigEndian.PutUint16(frame[:2], uint16(len(p)))
	copy(frame[2:], p)
	if _, err := c.conn.Write(frame); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (c *tsProxyPacketConn) Close() error                       { return c.conn.Close() }
func (c *tsProxyPacketConn) LocalAddr() net.Addr                { return c.local }
func (c *tsProxyPacketConn) SetDeadline(t time.Time) error      { return c.conn.SetDeadline(t) }
func (c *tsProxyPacketConn) SetReadDeadline(t time.Time) error  { return c.conn.SetReadDeadline(t) }
func (c *tsProxyPacketConn) SetWriteDeadline(t time.Time) error { return c.conn.SetWriteDeadline(t) }
