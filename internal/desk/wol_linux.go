//go:build linux

package desk

import (
	"context"
	"net"
	"syscall"
)

func sendWoLPacket(ifc *net.Interface, bcastIP net.IP, payload []byte) error {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			if serr = syscall.SetsockoptString(int(fd), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, ifc.Name); serr != nil {
				return
			}
			serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
		})
		if err != nil {
			return err
		}
		return serr
	}}
	pc, err := lc.ListenPacket(context.Background(), "udp4", ":0")
	if err != nil {
		return err
	}
	defer pc.Close()
	_, err = pc.WriteTo(payload, &net.UDPAddr{IP: bcastIP, Port: WoLPort})
	return err
}
