//go:build !darwin && !linux

package desk

import (
	"errors"
	"net"
)

func sendWoLPacket(*net.Interface, net.IP, []byte) error {
	return errors.New("wol: unsupported platform")
}
