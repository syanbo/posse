package desk

import (
	"bytes"
	"net"
	"testing"
)

func TestBuildMagicPacketAndValidation(t *testing.T) {
	mac, err := ParseWoLMAC("aa:bb:cc:dd:ee:ff")
	if err != nil {
		t.Fatalf("ParseWoLMAC: %v", err)
	}
	pkt, err := BuildMagicPacket(mac)
	if err != nil {
		t.Fatalf("BuildMagicPacket: %v", err)
	}
	if len(pkt) != 102 {
		t.Fatalf("len(pkt) = %d, want 102", len(pkt))
	}
	if !bytes.Equal(pkt[:6], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}) {
		t.Fatalf("magic header = %x, want 6xFF", pkt[:6])
	}
	for rep := 0; rep < 16; rep++ {
		chunk := pkt[6+rep*6 : 12+rep*6]
		if !bytes.Equal(chunk, mac) {
			t.Fatalf("rep %d = %x, want %x", rep, chunk, mac)
		}
	}

	for _, bad := range []string{"", "00:00:00:00:00:00", "ff:ff:ff:ff:ff:ff", "aa:bb:cc", "not-a-mac"} {
		if _, err := ParseWoLMAC(bad); err == nil {
			t.Fatalf("ParseWoLMAC(%q) expected error", bad)
		}
	}
}

func TestWoLInterfaceAndSubnetFiltering(t *testing.T) {
	// 掩码过宽（/8）或 Tailscale CGNAT / 回环 / 链路本地都必须拒绝
	badCIDRs := []string{
		"10.0.0.5/8",
		"100.64.0.10/10",
		"100.100.1.2/24",
		"127.0.0.1/24",
		"169.254.1.2/16",
		"192.168.1.1/31",
		"192.168.1.1/32",
	}
	for _, cidr := range badCIDRs {
		ip, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			t.Fatal(err)
		}
		ipNet.IP = ip
		if _, _, ok := ValidWoLSubnet(ipNet); ok {
			t.Fatalf("ValidWoLSubnet(%q) = true, want false", cidr)
		}
	}

	// /16 与 /24 物理私网应返回精确的定向子网广播地址（绝非 255.255.255.255）
	ip, ipNet, _ := net.ParseCIDR("172.31.10.6/24")
	ipNet.IP = ip
	subnet, bcast, ok := ValidWoLSubnet(ipNet)
	if !ok || subnet != "172.31.10.0/24" || bcast.String() != "172.31.10.255" {
		t.Fatalf("ValidWoLSubnet(172.31.10.6/24) = (%q, %v, %v)", subnet, bcast, ok)
	}

	// 虚拟接口与非广播接口必须过滤，只保留物理 NIC
	ifcs := []net.Interface{
		{Index: 1, Name: "lo0", Flags: net.FlagUp | net.FlagLoopback, HardwareAddr: net.HardwareAddr{1, 2, 3, 4, 5, 6}},
		{Index: 2, Name: "utun3", Flags: net.FlagUp | net.FlagBroadcast, HardwareAddr: net.HardwareAddr{1, 2, 3, 4, 5, 6}},
		{Index: 3, Name: "awdl0", Flags: net.FlagUp | net.FlagBroadcast, HardwareAddr: net.HardwareAddr{1, 2, 3, 4, 5, 6}},
		{Index: 4, Name: "llw0", Flags: net.FlagUp | net.FlagBroadcast, HardwareAddr: net.HardwareAddr{1, 2, 3, 4, 5, 6}},
		{Index: 5, Name: "bridge100", Flags: net.FlagUp | net.FlagBroadcast, HardwareAddr: net.HardwareAddr{1, 2, 3, 4, 5, 6}},
		{Index: 6, Name: "docker0", Flags: net.FlagUp | net.FlagBroadcast, HardwareAddr: net.HardwareAddr{1, 2, 3, 4, 5, 6}},
		{Index: 7, Name: "en0", Flags: net.FlagUp | net.FlagBroadcast, HardwareAddr: net.HardwareAddr{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0x01}},
	}
	addrs := map[string][]net.Addr{
		"utun3":     {&net.IPNet{IP: net.ParseIP("192.168.1.2"), Mask: net.CIDRMask(24, 32)}},
		"awdl0":     {&net.IPNet{IP: net.ParseIP("192.168.1.3"), Mask: net.CIDRMask(24, 32)}},
		"llw0":      {&net.IPNet{IP: net.ParseIP("192.168.1.4"), Mask: net.CIDRMask(24, 32)}},
		"bridge100": {&net.IPNet{IP: net.ParseIP("192.168.64.1"), Mask: net.CIDRMask(24, 32)}},
		"docker0":   {&net.IPNet{IP: net.ParseIP("172.17.0.1"), Mask: net.CIDRMask(16, 32)}},
		"en0":       {&net.IPNet{IP: net.ParseIP("192.168.1.20"), Mask: net.CIDRMask(24, 32)}},
	}
	got := filterPhysicalLANInfos(ifcs, func(ifc *net.Interface) ([]net.Addr, error) {
		return addrs[ifc.Name], nil
	})
	if len(got) != 1 || got[0].Interface != "en0" || got[0].Subnet != "192.168.1.0/24" || got[0].Broadcast != "192.168.1.255" {
		t.Fatalf("filtered physical LAN infos = %+v, want only en0 192.168.1.0/24", got)
	}

	// 子网匹配与拒绝不匹配子网
	if _, err := SelectWoLInterface(got, "192.168.1.0/24"); err != nil {
		t.Fatalf("SelectWoLInterface matching subnet failed: %v", err)
	}
	if _, err := SelectWoLInterface(got, "10.20.0.0/24"); err == nil {
		t.Fatal("expected non-matching subnet hint to fail")
	}
}
