//go:build darwin

package rpc

import (
	"net"

	"golang.org/x/sys/unix"
)

func unixConnPeerPID(uc *net.UnixConn) int {
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0
	}
	var pid int
	_ = raw.Control(func(fd uintptr) {
		if v, gerr := unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID); gerr == nil && v > 0 {
			pid = v
		}
	})
	return pid
}
