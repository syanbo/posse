package rpc

import (
	"context"
	"net"
)

type peerPIDKey struct{}

// WithPeerPID 将对端进程 PID 绑定到上下文（生产环境由 Unix Socket 内核凭证提取，单测可直接注入）。
func WithPeerPID(ctx context.Context, pid int) context.Context {
	if pid <= 0 {
		return ctx
	}
	return context.WithValue(ctx, peerPIDKey{}, pid)
}

// PeerPID 返回调用方对端进程 PID；非本机 Unix Socket 或无法提取时返回 0, false。
func PeerPID(ctx context.Context) (int, bool) {
	if ctx == nil {
		return 0, false
	}
	pid, ok := ctx.Value(peerPIDKey{}).(int)
	if !ok || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func peerPIDFromConn(conn net.Conn) int {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0
	}
	return unixConnPeerPID(uc)
}
