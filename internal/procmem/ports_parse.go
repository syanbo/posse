package procmem

import (
	"encoding/hex"
	"net/netip"
	"strconv"
	"strings"
)

// matchProcNetTCP 解析 Linux /proc/net/tcp 或 /proc/net/tcp6 中状态为 0A (LISTEN) 的行，
// 返回命中 inodeOwner 的监听端口列表。放在跨平台文件中以便所有平台单元测试覆盖。
func matchProcNetTCP(data []byte, ipv6 bool, inodeOwner map[string]int) []ListeningPort {
	var out []ListeningPort
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		if i == 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		// st 字段：0A 表示 TCP_LISTEN
		if !strings.EqualFold(fields[3], "0A") {
			continue
		}
		pid, ok := inodeOwner[fields[9]]
		if !ok {
			continue
		}
		addr, port, ok := parseProcNetAddrPort(fields[1], ipv6)
		if !ok || port == 0 {
			continue
		}
		out = append(out, ListeningPort{Port: port, PID: pid, Addr: addr})
	}
	return out
}

func parseProcNetAddrPort(raw string, ipv6 bool) (string, uint16, bool) {
	hexIP, hexPort, ok := strings.Cut(raw, ":")
	if !ok {
		return "", 0, false
	}
	p, err := strconv.ParseUint(hexPort, 16, 16)
	if err != nil {
		return "", 0, false
	}
	b, err := hex.DecodeString(hexIP)
	if err != nil {
		return "", 0, false
	}
	if !ipv6 {
		if len(b) != 4 {
			return "", 0, false
		}
		// Linux /proc/net/tcp 以宿主机小端 32 位打印 IPv4，反转字节序还原标准地址
		ip := netip.AddrFrom4([4]byte{b[3], b[2], b[1], b[0]})
		return ip.String(), uint16(p), true
	}
	if len(b) != 16 {
		return "", 0, false
	}
	var a6 [16]byte
	for w := 0; w < 16; w += 4 {
		a6[w], a6[w+1], a6[w+2], a6[w+3] = b[w+3], b[w+2], b[w+1], b[w]
	}
	ip := netip.AddrFrom16(a6)
	if ip.Is4In6() {
		ip = ip.Unmap()
	}
	return ip.String(), uint16(p), true
}
