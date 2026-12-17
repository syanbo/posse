package remote

import (
	"strings"
	"testing"

	"posse/internal/mquic"
)

func TestHostDirectValidationEqualAndConnHash(t *testing.T) {
	id, err := mquic.NewDesktopIdentity()
	if err != nil {
		t.Fatal(err)
	}
	// 纯 SSH 主机 ConnHash 与既有行为一致，且不受 WoL 缓存字段影响 SameConnection
	sshHost := Host{
		ID:     "h_ssh",
		Name:   "Mini",
		Target: "ddt@172.31.10.6",
		Port:   22,
	}
	if err := sshHost.Validate(); err != nil {
		t.Fatalf("sshHost.Validate: %v", err)
	}
	sshWithWoL := sshHost
	sshWithWoL.WoLMAC = "aa:bb:cc:dd:ee:ff"
	sshWithWoL.WoLSubnet = "172.31.10.0/24"
	if err := sshWithWoL.Validate(); err != nil {
		t.Fatalf("sshWithWoL.Validate: %v", err)
	}
	if !sshHost.SameConnection(sshWithWoL) {
		t.Fatal("WoL metadata change should not invalidate SameConnection")
	}
	if sshHost.Equal(sshWithWoL) {
		t.Fatal("Host.Equal must distinguish WoL metadata fields")
	}
	if sshHost.ConnHash() != sshWithWoL.ConnHash() {
		t.Fatal("SSH ConnHash must remain stable when only WoL metadata is cached")
	}

	// 直连主机无需 Target，必须具备合法指纹与至少一个直连地址
	directHost := Host{
		ID:              "h_direct",
		Name:            "Studio",
		Transport:       TransportDirect,
		PeerFingerprint: id.Fingerprint,
		DirectAddr:      "192.168.1.20:6788",
		TailscaleIP:     "100.64.0.10",
	}
	if err := directHost.Validate(); err != nil {
		t.Fatalf("directHost.Validate: %v", err)
	}
	if !directHost.Equal(directHost) {
		t.Fatal("directHost should equal itself")
	}
	changedFP := directHost
	changedFP.PeerFingerprint = strings.Repeat("a", 64)
	if directHost.SameConnection(changedFP) {
		t.Fatal("different fingerprint must not match SameConnection")
	}
	if directHost.ConnHash() == changedFP.ConnHash() {
		t.Fatal("different fingerprint must change ConnHash")
	}

	// 校验各类非法配置
	badCases := []struct {
		name string
		h    Host
	}{
		{"bad transport", Host{Name: "x", Target: "a", Transport: "udp"}},
		{"direct missing fp", Host{Name: "x", Transport: TransportDirect, DirectAddr: "127.0.0.1:6788"}},
		{"direct bad fp", Host{Name: "x", Transport: TransportDirect, PeerFingerprint: "not-hex", DirectAddr: "127.0.0.1:6788"}},
		{"direct missing addr", Host{Name: "x", Transport: TransportDirect, PeerFingerprint: id.Fingerprint}},
		{"bad direct addr", Host{Name: "x", Transport: TransportDirect, PeerFingerprint: id.Fingerprint, DirectAddr: "127.0.0.1"}},
		{"bad ts ip", Host{Name: "x", Transport: TransportDirect, PeerFingerprint: id.Fingerprint, TailscaleIP: "not-an-ip"}},
		{"bad wol mac", Host{Name: "x", Target: "a", WoLMAC: "zz:zz"}},
		{"bad wol subnet", Host{Name: "x", Target: "a", WoLSubnet: "192.168.1.1"}},
	}
	for _, tc := range badCases {
		if err := tc.h.Validate(); err == nil {
			t.Fatalf("case %q: expected validation error", tc.name)
		}
	}
}
