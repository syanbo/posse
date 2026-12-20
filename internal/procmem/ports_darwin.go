//go:build darwin

package procmem

import (
	"encoding/binary"
	"net/netip"
	"unsafe"
)

// macOS <sys/proc_info.h> 中 struct socket_fdinfo（792 字节）的稳定内核 ABI 偏移：
// 通过 proc_pidinfo(PROC_PIDLISTFDS) + proc_pidfdinfo(PROC_PIDFDSOCKETINFO) 零子进程读取监听中的 TCP 端口。
const (
	fdTypeSocket        = 2 // PROX_FDTYPE_SOCKET
	fdSocketInfo        = 3 // PROC_PIDFDSOCKETINFO
	socketFDInfoSize    = 792
	sockFamilyOffset    = 184 // psi.soi_family
	sockKindOffset      = 256 // psi.soi_kind
	tcpLocalPortOffset  = 268 // psi.soi_proto.pri_tcp.tcpsi_ini.insi_lport (network byte order in low 16 bits)
	tcpVFlagOffset      = 288 // psi.soi_proto.pri_tcp.tcpsi_ini.insi_vflag
	tcpLocalAddr6Offset = 312 // psi.soi_proto.pri_tcp.tcpsi_ini.insi_laddr.ina_6 (16 bytes)
	tcpLocalAddr4Offset = 324 // psi.soi_proto.pri_tcp.tcpsi_ini.insi_laddr.ina_46.i46a_addr4 (4 bytes)
	tcpStateOffset      = 344 // psi.soi_proto.pri_tcp.tcpsi_state

	afInet      = 2  // AF_INET
	afInet6     = 30 // AF_INET6
	sockInfoTCP = 2  // SOCKINFO_TCP
	tsiListen   = 1  // TSI_S_LISTEN
	iniIPv4     = 1  // INI_IPV4
	iniIPv6     = 2  // INI_IPV6
)

// ListeningPorts 返回单个进程此刻监听中的 TCP 端口；进程不存在或无权限时返回 nil。
func ListeningPorts(pid int) []ListeningPort {
	load()
	if pidinfo == nil || fdinfo == nil || pid <= 0 {
		return nil
	}
	n := pidinfo(int32(pid), pidListFDs, 0, nil, 0)
	if n <= 0 {
		return nil
	}
	buf := make([]byte, int(n)+32*8)
	n = pidinfo(int32(pid), pidListFDs, 0, unsafe.Pointer(&buf[0]), int32(len(buf)))
	if n <= 0 {
		return nil
	}
	var out []ListeningPort
	var info [socketFDInfoSize]byte
	for i := 0; i+8 <= int(n); i += 8 {
		fd := int32(binary.LittleEndian.Uint32(buf[i:]))
		if binary.LittleEndian.Uint32(buf[i+4:]) != fdTypeSocket {
			continue
		}
		if fdinfo(int32(pid), fd, fdSocketInfo, unsafe.Pointer(&info[0]), int32(len(info))) < tcpStateOffset+4 {
			continue
		}
		if lp, ok := parseDarwinSocketFDInfo(pid, info[:]); ok {
			out = append(out, lp)
		}
	}
	return out
}

func listeningPortsForPIDs(pids []int) []ListeningPort {
	var out []ListeningPort
	for _, pid := range pids {
		out = append(out, ListeningPorts(pid)...)
	}
	return out
}

func parseDarwinSocketFDInfo(pid int, info []byte) (ListeningPort, bool) {
	if len(info) < tcpStateOffset+4 {
		return ListeningPort{}, false
	}
	family := int32(binary.LittleEndian.Uint32(info[sockFamilyOffset:]))
	if family != afInet && family != afInet6 {
		return ListeningPort{}, false
	}
	kind := int32(binary.LittleEndian.Uint32(info[sockKindOffset:]))
	if kind != sockInfoTCP {
		return ListeningPort{}, false
	}
	state := int32(binary.LittleEndian.Uint32(info[tcpStateOffset:]))
	if state != tsiListen {
		return ListeningPort{}, false
	}
	port := binary.BigEndian.Uint16(info[tcpLocalPortOffset : tcpLocalPortOffset+2])
	if port == 0 {
		return ListeningPort{}, false
	}
	vflag := info[tcpVFlagOffset]
	var addr string
	switch {
	case family == afInet || (vflag&iniIPv4 != 0 && vflag&iniIPv6 == 0):
		var a4 [4]byte
		copy(a4[:], info[tcpLocalAddr4Offset:tcpLocalAddr4Offset+4])
		addr = netip.AddrFrom4(a4).String()
	default:
		var a6 [16]byte
		copy(a6[:], info[tcpLocalAddr6Offset:tcpLocalAddr6Offset+16])
		ip := netip.AddrFrom16(a6)
		if ip.Is4In6() {
			ip = ip.Unmap()
		}
		addr = ip.String()
	}
	return ListeningPort{Port: port, PID: pid, Addr: addr}, true
}
