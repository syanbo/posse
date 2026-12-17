package desk

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// WoLMagicPacketSize 是标准 Wake-on-LAN 魔术包固定长度（6 字节 0xFF + 16 次 6 字节 MAC）。
const WoLMagicPacketSize = 102

// WoLPort 是标准 Wake-on-LAN UDP 端口（Discard / UDP 9）。
const WoLPort = 9

// WoLLANInfo 描述本机一块可用于收发 Wake-on-LAN 的物理局域网网卡信息。
type WoLLANInfo struct {
	Interface string `json:"interface"`
	MAC       string `json:"mac"`
	IP        string `json:"ip"`
	Subnet    string `json:"subnet"`
	Broadcast string `json:"broadcast"`
}

// BuildMagicPacket 仅凭 6 字节以太网 MAC 构造严格的 102 字节 WoL 魔术包，拒绝全零或全广播 MAC。
func BuildMagicPacket(mac net.HardwareAddr) ([WoLMagicPacketSize]byte, error) {
	var pkt [WoLMagicPacketSize]byte
	if len(mac) != 6 {
		return pkt, errors.New("wol: MAC address must be 6 bytes")
	}
	allZero, allFF := true, true
	for _, b := range mac {
		if b != 0x00 {
			allZero = false
		}
		if b != 0xff {
			allFF = false
		}
	}
	if allZero || allFF {
		return pkt, errors.New("wol: invalid zero or broadcast MAC address")
	}
	for i := 0; i < 6; i++ {
		pkt[i] = 0xff
	}
	for rep := 0; rep < 16; rep++ {
		copy(pkt[6+rep*6:], mac)
	}
	return pkt, nil
}

// ParseWoLMAC 校验并解析 6 字节 MAC 字符串。
func ParseWoLMAC(s string) (net.HardwareAddr, error) {
	mac, err := net.ParseMAC(strings.TrimSpace(s))
	if err != nil || len(mac) != 6 {
		return nil, errors.New("wol: invalid 6-byte MAC address")
	}
	if _, err := BuildMagicPacket(mac); err != nil {
		return nil, err
	}
	return mac, nil
}

var wolVirtualPrefixes = []string{
	"utun", "awdl", "llw", "bridge", "lo", "gif", "stf", "anpi", "ap", "p2p",
	"vmnet", "vmenet", "docker", "br-", "veth", "tailscale", "wg", "tun", "tap",
	"virbr", "cni", "flannel", "cali", "podman", "zt", "ham",
}

// IsVirtualInterfaceName 判断网卡名是否属于隧道、点对点、虚拟网桥或容器虚拟接口。
func IsVirtualInterfaceName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return true
	}
	for _, p := range wolVirtualPrefixes {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

func isTailscaleCGNAT(ip4 net.IP) bool {
	return len(ip4) == 4 && ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127
}

// ValidWoLSubnet 校验 IPv4 物理子网（掩码 >= /16 且 <= /30，非回环/链路本地/Tailscale CGNAT），
// 并返回规范化子网 CIDR 与定向子网广播地址（绝不返回裸 255.255.255.255）。
func ValidWoLSubnet(ipNet *net.IPNet) (subnetCIDR string, broadcast net.IP, ok bool) {
	if ipNet == nil {
		return "", nil, false
	}
	ip4 := ipNet.IP.To4()
	if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() || ip4.IsMulticast() || ip4.IsUnspecified() || isTailscaleCGNAT(ip4) {
		return "", nil, false
	}
	ones, bits := ipNet.Mask.Size()
	if bits != 32 || ones < 16 || ones > 30 {
		return "", nil, false
	}
	mask := ipNet.Mask
	if len(mask) == 16 {
		mask = mask[12:16]
	}
	if len(mask) != 4 {
		return "", nil, false
	}
	netIP := make(net.IP, 4)
	bcast := make(net.IP, 4)
	for i := 0; i < 4; i++ {
		netIP[i] = ip4[i] & mask[i]
		bcast[i] = ip4[i] | ^mask[i]
	}
	if bcast.Equal(net.IPv4bcast) {
		return "", nil, false
	}
	return fmt.Sprintf("%s/%d", netIP.String(), ones), bcast, true
}

// LocalPhysicalLANInfos 枚举本机可用于 Wake-on-LAN 的物理 IPv4 局域网接口（排除全部虚拟/隧道接口与过宽子网）。
func LocalPhysicalLANInfos() ([]WoLLANInfo, error) {
	ifcs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	return filterPhysicalLANInfos(ifcs, func(ifc *net.Interface) ([]net.Addr, error) {
		return ifc.Addrs()
	}), nil
}

func filterPhysicalLANInfos(ifcs []net.Interface, addrsFn func(*net.Interface) ([]net.Addr, error)) []WoLLANInfo {
	var out []WoLLANInfo
	for i := range ifcs {
		ifc := &ifcs[i]
		if IsVirtualInterfaceName(ifc.Name) {
			continue
		}
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagBroadcast == 0 {
			continue
		}
		if ifc.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		if _, err := BuildMagicPacket(ifc.HardwareAddr); err != nil {
			continue
		}
		addrs, err := addrsFn(ifc)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			subnet, bcast, valid := ValidWoLSubnet(ipNet)
			if !valid {
				continue
			}
			out = append(out, WoLLANInfo{
				Interface: ifc.Name,
				MAC:       strings.ToLower(ifc.HardwareAddr.String()),
				IP:        ipNet.IP.To4().String(),
				Subnet:    subnet,
				Broadcast: bcast.String(),
			})
			break
		}
	}
	return out
}

// SelectWoLInterface 根据可选 subnetHint 从物理网卡列表中挑选匹配的发包网卡。
func SelectWoLInterface(infos []WoLLANInfo, subnetHint string) (WoLLANInfo, error) {
	if len(infos) == 0 {
		return WoLLANInfo{}, errors.New("wol: no eligible physical IPv4 interface found")
	}
	hint := strings.TrimSpace(subnetHint)
	if hint != "" {
		_, hintNet, err := net.ParseCIDR(hint)
		if err != nil {
			return WoLLANInfo{}, errors.New("wol: invalid subnet hint CIDR")
		}
		hintCIDR, _, valid := ValidWoLSubnet(hintNet)
		if !valid {
			return WoLLANInfo{}, errors.New("wol: subnet hint must be a valid IPv4 subnet with prefix /16../30")
		}
		for _, info := range infos {
			if info.Subnet == hintCIDR {
				return info, nil
			}
			if ip := net.ParseIP(info.IP); ip != nil && hintNet.Contains(ip) {
				return info, nil
			}
		}
		return WoLLANInfo{}, fmt.Errorf("wol: no physical interface on subnet %s", hintCIDR)
	}
	// 无子网提示时优先挑选 en* / eth* 物理网卡
	for _, info := range infos {
		if strings.HasPrefix(info.Interface, "en") || strings.HasPrefix(info.Interface, "eth") {
			return info, nil
		}
	}
	return infos[0], nil
}

// SendWoL 按物理网卡定向子网广播发送标准 102 字节 WoL 魔术包（绑定物理接口，绝不发往裸 255.255.255.255）。
func SendWoL(macStr, subnetHint string) (WoLLANInfo, error) {
	mac, err := ParseWoLMAC(macStr)
	if err != nil {
		return WoLLANInfo{}, err
	}
	pkt, err := BuildMagicPacket(mac)
	if err != nil {
		return WoLLANInfo{}, err
	}
	infos, err := LocalPhysicalLANInfos()
	if err != nil {
		return WoLLANInfo{}, err
	}
	target, err := SelectWoLInterface(infos, subnetHint)
	if err != nil {
		return WoLLANInfo{}, err
	}
	localIP := net.ParseIP(target.IP).To4()
	if localIP == nil {
		return WoLLANInfo{}, errors.New("wol: invalid local IPv4 address")
	}
	bcastIP := net.ParseIP(target.Broadcast).To4()
	if bcastIP == nil || bcastIP.Equal(net.IPv4bcast) {
		return WoLLANInfo{}, errors.New("wol: invalid directed subnet broadcast address")
	}
	ifc, err := net.InterfaceByName(target.Interface)
	if err != nil {
		return WoLLANInfo{}, err
	}
	if err := sendWoLPacket(ifc, localIP, bcastIP, pkt[:]); err != nil {
		return WoLLANInfo{}, err
	}
	return target, nil
}
