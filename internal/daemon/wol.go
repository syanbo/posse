package daemon

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync"
	"time"

	"posse/internal/desk"
	"posse/internal/rpc"
)

const (
	wolMinInterval  = time.Second
	wolMaxPerMinute = 10
)

type wolState struct {
	mu      sync.Mutex
	history []time.Time
	now     func() time.Time
	send    func(mac, subnetHint string) (desk.WoLLANInfo, error)
	info    func() ([]desk.WoLLANInfo, error)
}

func (w *wolState) allow() bool {
	nowFn := w.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	w.mu.Lock()
	defer w.mu.Unlock()
	cutoff := now.Add(-time.Minute)
	keep := w.history[:0]
	for _, ts := range w.history {
		if ts.After(cutoff) {
			keep = append(keep, ts)
		}
	}
	w.history = keep
	if len(w.history) > 0 && now.Sub(w.history[len(w.history)-1]) < wolMinInterval {
		return false
	}
	if len(w.history) >= wolMaxPerMinute {
		return false
	}
	w.history = append(w.history, now)
	return true
}

// WoLRelayResult 是 wol.relay RPC 的成功返回快照。
type WoLRelayResult struct {
	Sent      bool   `json:"sent"`
	Interface string `json:"interface"`
	Subnet    string `json:"subnet"`
	Broadcast string `json:"broadcast"`
}

func (d *Daemon) registerWoL(srv *rpc.Server) {
	srv.Handle("wol.info", d.wolInfoRPC)
	srv.Handle("wol.relay", d.wolRelayRPC)
}

// wolInfoRPC 返回本机物理网卡的 MAC、IP、子网 CIDR 与定向广播地址，供远端主机缓存以便离线唤醒。
func (d *Daemon) wolInfoRPC(_ context.Context, _ json.RawMessage) (any, error) {
	infoFn := d.wol.info
	if infoFn == nil {
		infoFn = desk.LocalPhysicalLANInfos
	}
	infos, err := infoFn()
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeInternal, "enumerate LAN interfaces: %v", err)
	}
	if infos == nil {
		infos = []desk.WoLLANInfo{}
	}
	return map[string]any{"interfaces": infos}, nil
}

// wolRelayRPC 受写鉴权与限流保护的跨网段 Wake-on-LAN 中继接口：
// 仅接收 6 字节 MAC（及可选子网提示），由服务端自行构造 102 字节魔术包并绑定物理网卡定向子网广播，
// 严禁任意载荷、虚拟接口或裸 255.255.255.255 广播。
func (d *Daemon) wolRelayRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "wol.relay"); err != nil {
		return nil, err
	}
	var p struct {
		MAC    string `json:"mac"`
		Subnet string `json:"subnet,omitempty"`
	}
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, err
	}
	// NH-2A-3：先校验 MAC 与子网参数合法性再扣减限流令牌，避免误输参数耗尽合法唤醒配额。
	if _, err := desk.ParseWoLMAC(p.MAC); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	if hint := strings.TrimSpace(p.Subnet); hint != "" {
		_, ipNet, err := net.ParseCIDR(hint)
		if err != nil {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "wol: invalid subnet CIDR")
		}
		if _, _, valid := desk.ValidWoLSubnet(ipNet); !valid {
			return nil, rpc.Errorf(rpc.CodeBadRequest, "wol: subnet must be a valid IPv4 subnet with prefix /16../30")
		}
	}
	if !d.wol.allow() {
		return nil, rpc.Errorf(rpc.CodeBusy, "wol.relay rate limit exceeded; retry shortly")
	}
	sendFn := d.wol.send
	if sendFn == nil {
		sendFn = desk.SendWoL
	}
	target, err := sendFn(p.MAC, p.Subnet)
	if err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "%v", err)
	}
	return WoLRelayResult{
		Sent:      true,
		Interface: target.Interface,
		Subnet:    target.Subnet,
		Broadcast: target.Broadcast,
	}, nil
}
