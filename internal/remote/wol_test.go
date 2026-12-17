package remote

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/desk"
	"posse/internal/rpc"
)

type testDesktopCaller struct {
	socket  string
	desktop rpc.DesktopIdentity
	seq     uint64
}

func (c *testDesktopCaller) Call(ctx context.Context, method string, params, out any) error {
	raw, _ := json.Marshal(params)
	c.seq++
	return rpc.Call(ctx, c.socket, "desktop.call", rpc.DesktopCall{
		Desktop:  c.desktop,
		Sequence: c.seq,
		Method:   method,
		Params:   raw,
	}, out)
}

func TestWakeHostDirectAndRelayAndRefresh(t *testing.T) {
	origInfos := wolLocalInfosFn
	origSend := wolSendLocalFn
	t.Cleanup(func() {
		wolLocalInfosFn = origInfos
		wolSendLocalFn = origSend
	})

	var localSent string
	wolLocalInfosFn = func() ([]desk.WoLLANInfo, error) {
		return []desk.WoLLANInfo{{
			Interface: "en0",
			MAC:       "10:20:30:40:50:60",
			IP:        "192.168.1.5",
			Subnet:    "192.168.1.0/24",
			Broadcast: "192.168.1.255",
		}}, nil
	}
	wolSendLocalFn = func(mac, subnetHint string) (desk.WoLLANInfo, error) {
		localSent = mac + "@" + subnetHint
		return desk.WoLLANInfo{
			Interface: "en0",
			Subnet:    "192.168.1.0/24",
			Broadcast: "192.168.1.255",
		}, nil
	}

	// 1. 同网段优先本机直发
	sameSubnetHost := Host{
		ID:        "h_local",
		Name:      "Home Mac",
		Target:    "home.local",
		WoLMAC:    "aa:bb:cc:dd:ee:01",
		WoLSubnet: "192.168.1.0/24",
	}
	res, err := WakeHost(context.Background(), sameSubnetHost, nil)
	if err != nil {
		t.Fatalf("same-subnet WakeHost: %v", err)
	}
	if res.Via != "direct" || localSent != "aa:bb:cc:dd:ee:01@192.168.1.0/24" {
		t.Fatalf("unexpected direct WakeResult: %+v (sent=%q)", res, localSent)
	}

	// 2. 跨网段经在线中继节点调用 desktop.call -> wol.relay & wol.info 刷新缓存
	sockDir, err := os.MkdirTemp("/tmp", "posse-wol-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "r.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer()
	var relayedMAC, relayedSubnet string
	srv.Handle("desktop.call", func(_ context.Context, raw json.RawMessage) (any, error) {
		var call rpc.DesktopCall
		if err := rpc.Decode(raw, &call); err != nil {
			return nil, err
		}
		switch call.Method {
		case "wol.relay":
			var p struct {
				MAC    string `json:"mac"`
				Subnet string `json:"subnet"`
			}
			_ = json.Unmarshal(call.Params, &p)
			relayedMAC, relayedSubnet = p.MAC, p.Subnet
			return map[string]any{
				"sent":      true,
				"interface": "eth0",
				"subnet":    "172.31.10.0/24",
				"broadcast": "172.31.10.255",
			}, nil
		case "wol.info":
			return map[string]any{
				"interfaces": []desk.WoLLANInfo{{
					Interface: "en0",
					MAC:       "aa:bb:cc:dd:ee:99",
					IP:        "172.31.10.6",
					Subnet:    "172.31.10.0/24",
					Broadcast: "172.31.10.255",
				}},
			}, nil
		default:
			return nil, rpc.Errorf(rpc.CodeUnknown, "unexpected method %s", call.Method)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go srv.Serve(ctx, ln)
	time.Sleep(20 * time.Millisecond)

	caller := &testDesktopCaller{
		socket:  sock,
		desktop: rpc.DesktopIdentity{ClientID: "c1", InstanceID: "i1", Epoch: 1},
	}

	officeHost := Host{
		ID:        "h_office",
		Name:      "M2-Packer",
		Target:    "ddt@172.31.10.6",
		WoLMAC:    "aa:bb:cc:dd:ee:02",
		WoLSubnet: "172.31.10.0/24",
	}
	res2, err := WakeHost(ctx, officeHost, caller)
	if err != nil {
		t.Fatalf("cross-subnet relay WakeHost: %v", err)
	}
	if res2.Via != "relay" || relayedMAC != "aa:bb:cc:dd:ee:02" || relayedSubnet != "172.31.10.0/24" || res2.Broadcast != "172.31.10.255" {
		t.Fatalf("unexpected relay WakeResult: %+v (mac=%q subnet=%q)", res2, relayedMAC, relayedSubnet)
	}

	// 3. RefreshHostWoLInfo 写入 hosts.json 且不改变 SSH 连接 ConnHash
	home := t.TempDir()
	saved, err := Put(home, Host{Name: "M2-Packer", Target: "ddt@172.31.10.6"})
	if err != nil {
		t.Fatal(err)
	}
	origHash := saved.ConnHash()
	updated, err := RefreshHostWoLInfo(ctx, home, saved.ID, caller)
	if err != nil {
		t.Fatalf("RefreshHostWoLInfo: %v", err)
	}
	if updated.WoLMAC != "aa:bb:cc:dd:ee:99" || updated.WoLSubnet != "172.31.10.0/24" {
		t.Fatalf("updated WoL fields = (%q, %q)", updated.WoLMAC, updated.WoLSubnet)
	}
	if updated.ConnHash() != origHash {
		t.Fatal("RefreshHostWoLInfo unexpectedly changed Host.ConnHash()")
	}
}
