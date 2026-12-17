//go:build linux

package desk

import (
	"context"
	"errors"
	"net"
	"syscall"
)

func sendWoLPacket(ifc *net.Interface, localIP, bcastIP net.IP, payload []byte) error {
	lcBindDev := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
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
	pc, err := lcBindDev.ListenPacket(context.Background(), "udp4", ":0")
	if err != nil && (errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EACCES)) && localIP != nil {
		// SF-2A-1：非特权 systemd --user 无头节点缺少 CAP_NET_RAW 时，SO_BINDTODEVICE 会返 EPERM；
		// 自动回退为绑定该物理网卡本地源 IP + SO_BROADCAST，同样确保从目标物理接口发往定向子网广播。
		lcSrcIP := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
			var serr error
			err := c.Control(func(fd uintptr) {
				serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
			})
			if err != nil {
				return err
			}
			return serr
		}}
		pc, err = lcSrcIP.ListenPacket(context.Background(), "udp4", net.JoinHostPort(localIP.String(), "0"))
	}
	if err != nil {
		return err
	}
	defer pc.Close()
	_, err = pc.WriteTo(payload, &net.UDPAddr{IP: bcastIP, Port: WoLPort})
	return err
}
