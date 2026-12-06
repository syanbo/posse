//go:build linux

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
		if cred, gerr := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); gerr == nil && cred != nil && cred.Pid > 0 {
			pid = int(cred.Pid)
		}
	})
	return pid
}
