//go:build !unix

package iosrunner

import (
	"errors"
	"net"
)

var errStaleIdleConn = errors.New("stale idle runner connection closed by peer")

func wrapPeekableConn(c net.Conn) net.Conn { return c }
