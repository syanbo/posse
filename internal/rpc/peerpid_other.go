//go:build !darwin && !linux

package rpc

import "net"

func unixConnPeerPID(_ *net.UnixConn) int { return 0 }
