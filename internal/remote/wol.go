package remote

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"posse/internal/desk"
)

// WoLCaller 抽象指向已连接远端主机的 RPC 调用器（*client.Client 直接满足该接口，自动复用自身单调 DesktopCall 序号避免复用冲突）。
type WoLCaller interface {
	Call(ctx context.Context, method string, params, out any) error
}

// WakeResult 描述一次 Wake-on-LAN 唤醒的发送路径与命中物理网段信息。
type WakeResult struct {
	Via       string `json:"via"` // "direct"（本机同网段直发）或 "relay"（经目标网段在线节点中继）
	Interface string `json:"interface,omitempty"`
	Subnet    string `json:"subnet,omitempty"`
	Broadcast string `json:"broadcast,omitempty"`
}

var (
	wolLocalInfosFn = desk.LocalPhysicalLANInfos
	wolSendLocalFn  = desk.SendWoL
)

// WakeHost 尝试唤醒离线目标主机：
// 1. 若本机物理网卡处于目标主机的 WoLSubnet，优先同网段直发定向子网广播魔术包；
// 2. 否则若提供了处于目标网段的在线中继节点调用器 relay（通常为已持租约的 *client.Client），经受鉴权的 wol.relay RPC 委托对端发送；
// 3. 若未记录子网且无中继，回退尝试本机主物理网卡定向广播。
func WakeHost(ctx context.Context, h Host, relay WoLCaller) (WakeResult, error) {
	mac := strings.TrimSpace(h.WoLMAC)
	if mac == "" {
		return WakeResult{}, errors.New("wol: host has no cached MAC address")
	}
	if _, err := desk.ParseWoLMAC(mac); err != nil {
		return WakeResult{}, err
	}
	subnet := strings.TrimSpace(h.WoLSubnet)

	// 1. 同子网直发优先
	if subnet != "" {
		if infos, err := wolLocalInfosFn(); err == nil {
			if _, matchErr := desk.SelectWoLInterface(infos, subnet); matchErr == nil {
				target, err := wolSendLocalFn(mac, subnet)
				if err == nil {
					return WakeResult{
						Via:       "direct",
						Interface: target.Interface,
						Subnet:    target.Subnet,
						Broadcast: target.Broadcast,
					}, nil
				}
			}
		}
	}

	// 2. 跨网段中继唤醒
	if relay != nil {
		params := map[string]any{"mac": mac}
		if subnet != "" {
			params["subnet"] = subnet
		}
		var res struct {
			Sent      bool   `json:"sent"`
			Interface string `json:"interface"`
			Subnet    string `json:"subnet"`
			Broadcast string `json:"broadcast"`
		}
		if err := relay.Call(ctx, "wol.relay", params, &res); err != nil {
			return WakeResult{}, fmt.Errorf("wol relay failed: %w", err)
		}
		return WakeResult{
			Via:       "relay",
			Interface: res.Interface,
			Subnet:    res.Subnet,
			Broadcast: res.Broadcast,
		}, nil
	}

	// 3. 无子网缓存且无中继时，尝试本机默认物理网卡定向广播
	if subnet == "" {
		target, err := wolSendLocalFn(mac, "")
		if err != nil {
			return WakeResult{}, err
		}
		return WakeResult{
			Via:       "direct",
			Interface: target.Interface,
			Subnet:    target.Subnet,
			Broadcast: target.Broadcast,
		}, nil
	}
	return WakeResult{}, fmt.Errorf("wol: local machine is not on subnet %s and no online relay host is available", subnet)
}

// RefreshHostWoLInfo 从已连接的远端主机读取物理网卡 MAC/子网信息并缓存到 hosts.json（不改变连接哈希）。
func RefreshHostWoLInfo(ctx context.Context, home, hostID string, caller WoLCaller) (Host, error) {
	if caller == nil {
		return Host{}, errors.New("wol: remote caller required")
	}
	var res struct {
		Interfaces []desk.WoLLANInfo `json:"interfaces"`
	}
	if err := caller.Call(ctx, "wol.info", nil, &res); err != nil {
		return Host{}, err
	}
	primary, err := desk.SelectWoLInterface(res.Interfaces, "")
	if err != nil {
		return Host{}, err
	}
	h, err := Find(home, hostID)
	if err != nil {
		return Host{}, err
	}
	h.WoLMAC = primary.MAC
	h.WoLSubnet = primary.Subnet
	return Put(home, h)
}
