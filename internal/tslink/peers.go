package tslink

import (
	"context"
	"net/netip"
	"sort"
	"strings"
	"time"

	"tailscale.com/ipn/ipnstate"
)

// PeerInfo 描述同一 Tailnet 中可被发现的候选节点摘要（供添加主机发现列表展示）。
type PeerInfo struct {
	ID       string    `json:"id"`
	HostName string    `json:"hostName"`
	DNSName  string    `json:"dnsName,omitempty"`
	OS       string    `json:"os,omitempty"`
	IP       string    `json:"ip"`
	IPs      []string  `json:"ips,omitempty"`
	Online   bool      `json:"online"`
	SameUser bool      `json:"sameUser"`
	Route    PeerRoute `json:"route"`
	LastSeen time.Time `json:"lastSeen,omitempty"`
}

// Peers 读取当前内置 Tailscale 节点所见的 Tailnet 对端列表（不改裁剪标签，复用 LocalClient.Status）。
// 返回结果按「同账号优先 → 在线优先 → 主机名 → IP」稳定排序，且严格区分 RouteUnknown 与 RouteDERP。
func (n *Node) Peers(ctx context.Context) ([]PeerInfo, error) {
	n.mu.Lock()
	lc := n.lc
	running := n.status.State == StateRunning
	n.mu.Unlock()
	if lc == nil || !running {
		return nil, ErrNotRunning
	}
	st, err := lc.Status(ctx)
	if err != nil {
		return nil, err
	}
	return PeersFromStatus(st), nil
}

// PeersFromStatus 从 ipnstate.Status 提取并排序 Tailnet 候选节点列表。
// 优先标记同 UserID 节点（SameUser=true），绝不把仅有预设 home DERP 区域的空闲节点误标为 RouteDERP。
func PeersFromStatus(st *ipnstate.Status) []PeerInfo {
	if st == nil || len(st.Peer) == 0 {
		return nil
	}
	var selfUserID int64
	if st.Self != nil {
		selfUserID = int64(st.Self.UserID)
	}
	out := make([]PeerInfo, 0, len(st.Peer))
	for _, p := range st.Peer {
		if p == nil || len(p.TailscaleIPs) == 0 {
			continue
		}
		var primary netip.Addr
		ips := make([]string, 0, len(p.TailscaleIPs))
		for _, raw := range p.TailscaleIPs {
			ip := raw.Unmap()
			if !ip.IsValid() {
				continue
			}
			ips = append(ips, ip.String())
			if !primary.IsValid() || (!primary.Is4() && ip.Is4()) {
				primary = ip
			}
		}
		if !primary.IsValid() {
			continue
		}
		route := classifyPeerStatusRoute(p)
		hostName := strings.TrimSpace(p.HostName)
		dnsName := strings.TrimSuffix(strings.TrimSpace(p.DNSName), ".")
		if hostName == "" && dnsName != "" {
			hostName, _, _ = strings.Cut(dnsName, ".")
		}
		id := string(p.ID)
		if id == "" {
			id = primary.String()
		}
		out = append(out, PeerInfo{
			ID:       id,
			HostName: hostName,
			DNSName:  dnsName,
			OS:       strings.TrimSpace(p.OS),
			IP:       primary.String(),
			IPs:      ips,
			Online:   p.Online,
			SameUser: selfUserID != 0 && int64(p.UserID) == selfUserID,
			Route:    route,
			LastSeen: p.LastSeen,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SameUser != out[j].SameUser {
			return out[i].SameUser
		}
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		ni, nj := strings.ToLower(out[i].HostName), strings.ToLower(out[j].HostName)
		if ni != nj {
			return ni < nj
		}
		return out[i].IP < out[j].IP
	})
	return out
}

func classifyPeerStatusRoute(p *ipnstate.PeerStatus) PeerRoute {
	if p == nil {
		return PeerRoute{Kind: RouteUnknown}
	}
	relay := strings.TrimSpace(p.Relay)
	if cur := strings.TrimSpace(p.CurAddr); cur != "" {
		return PeerRoute{Kind: RouteDirect, Addr: cur, Relay: relay}
	}
	if pr := strings.TrimSpace(p.PeerRelay); pr != "" {
		return PeerRoute{Kind: RoutePeerRelay, PeerRelay: pr, Relay: relay}
	}
	if p.Active && relay != "" {
		return PeerRoute{Kind: RouteDERP, Relay: relay}
	}
	return PeerRoute{Kind: RouteUnknown, Relay: relay}
}
