package tslink

import (
	"net/netip"
	"testing"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

func TestPeersFromStatusSortingSameUserAndRoute(t *testing.T) {
	kSameOnline := key.NewNode().Public()
	kSameOffline := key.NewNode().Public()
	kOtherOnline := key.NewNode().Public()
	kIdleWithRelay := key.NewNode().Public()

	st := &ipnstate.Status{
		Self: &ipnstate.PeerStatus{
			UserID: tailcfg.UserID(1001),
		},
		Peer: map[key.NodePublic]*ipnstate.PeerStatus{
			kOtherOnline: {
				ID:           "p-other",
				HostName:     "a-colleague-mac",
				DNSName:      "a-colleague-mac.tailnet.ts.net.",
				OS:           "macOS",
				UserID:       tailcfg.UserID(2002),
				Online:       true,
				TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.9")},
				CurAddr:      "192.168.1.9:41641",
				Active:       true,
			},
			kSameOffline: {
				ID:           "p-same-off",
				HostName:     "mac-studio",
				OS:           "macOS",
				UserID:       tailcfg.UserID(1001),
				Online:       false,
				TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.20")},
				Relay:        "hkg",
				Active:       false,
			},
			kSameOnline: {
				ID:           "p-same-on",
				HostName:     "m2-packer",
				DNSName:      "m2-packer.tailnet.ts.net.",
				OS:           "macOS",
				UserID:       tailcfg.UserID(1001),
				Online:       true,
				TailscaleIPs: []netip.Addr{netip.MustParseAddr("fd7a:115c:a1e0::1"), netip.MustParseAddr("100.64.0.10")},
				CurAddr:      "172.31.10.6:41641",
				Relay:        "hkg",
				Active:       true,
			},
			kIdleWithRelay: {
				ID:           "p-same-idle",
				HostName:     "z-build-box",
				OS:           "linux",
				UserID:       tailcfg.UserID(1001),
				Online:       true,
				TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.30")},
				Relay:        "sin",
				Active:       false,
			},
		},
	}

	peers := PeersFromStatus(st)
	if len(peers) != 4 {
		t.Fatalf("len(peers) = %d, want 4", len(peers))
	}
	// 排序应为：同账号在线（按主机名） -> 同账号离线 -> 异账号在线
	wantOrder := []string{"p-same-on", "p-same-idle", "p-same-off", "p-other"}
	for i, want := range wantOrder {
		if peers[i].ID != want {
			t.Fatalf("peers[%d].ID = %q, want %q (all=%+v)", i, peers[i].ID, want, peers)
		}
	}
	// 首选 IPv4，去掉 DNSName 末尾点号
	if peers[0].IP != "100.64.0.10" || peers[0].DNSName != "m2-packer.tailnet.ts.net" || !peers[0].SameUser || peers[0].Route.Kind != RouteDirect {
		t.Fatalf("unexpected peer[0]: %+v", peers[0])
	}
	// 仅预填 home DERP 且 Active=false 的在线空闲节点必须保持 RouteUnknown，不得误标为 RouteDERP
	if peers[1].Route.Kind != RouteUnknown || peers[1].Route.IsDERP() {
		t.Fatalf("idle peer route = %+v, want RouteUnknown (not DERP)", peers[1].Route)
	}
	if peers[3].SameUser {
		t.Fatalf("other user peer unexpectedly marked SameUser=true: %+v", peers[3])
	}
}
