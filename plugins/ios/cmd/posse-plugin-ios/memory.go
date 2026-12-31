package main

import (
	"context"
	"strings"

	"posse/internal/procmem"
	"posse/plugins/ios/internal/iosdevice"
)

const coreSimDevicesMarker = "/CoreSimulator/Devices/"

// parseLaunchdSimUDID 从 launchd_sim 的启动参数中提取对应的模拟器 UDID。
func parseLaunchdSimUDID(args []string) string {
	for _, a := range args {
		idx := strings.Index(a, coreSimDevicesMarker)
		if idx < 0 {
			continue
		}
		rest := a[idx+len(coreSimDevicesMarker):]
		if slash := strings.IndexByte(rest, '/'); slash >= 0 {
			rest = rest[:slash]
		}
		rest = strings.TrimSpace(rest)
		if rest != "" {
			return rest
		}
	}
	return ""
}

// collectBootedSimMemoryKB 按归一化 UDID 汇总每台已开机模拟器的 launchd_sim 整棵进程树物理内存占用（KB）。
func collectBootedSimMemoryKB(ctx context.Context) map[string]uint64 {
	pids := procmem.FindByComm(func(comm string) bool { return comm == "launchd_sim" })
	if len(pids) == 0 {
		return nil
	}
	out := make(map[string]uint64, len(pids))
	budget := 4096
	for _, pid := range pids {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		_, args := procmem.ExeArgs(pid)
		udid := iosdevice.NormalizeUDID(parseLaunchdSimUDID(args))
		if udid == "" {
			continue
		}
		bytes, _ := procmem.TreeFootprintBounded(ctx, pid, &budget)
		if bytes > 0 {
			out[udid] += bytes / 1024
		}
	}
	return out
}

func (s *iosPluginServer) deviceSurfaceMemoryBytes(udid string) uint64 {
	if s == nil || strings.TrimSpace(udid) == "" {
		return 0
	}
	s.mu.Lock()
	var matched []*iosSurface
	for _, surf := range s.surfaces {
		if surf != nil && iosdevice.SameUDID(surf.udid, udid) {
			matched = append(matched, surf)
		}
	}
	s.mu.Unlock()

	var total uint64
	for _, surf := range matched {
		if surf.ring != nil {
			total += surf.ring.MappedBytes()
		}
		surf.frameMu.RLock()
		if surf.lastFrame != nil {
			total += uint64(len(surf.lastFrame.Pix))
		}
		if surf.lastNV12 != nil {
			total += surf.lastNV12.CapBytes()
		}
		surf.frameMu.RUnlock()
	}
	return total
}

func (s *iosPluginServer) physicalDeviceMemoryKB(ctx context.Context, udid string) uint64 {
	total := s.deviceSurfaceMemoryBytes(udid)
	if s.runner != nil {
		if sess := s.runner.ActiveSession(udid); sess != nil {
			if pid := sess.PID(); pid > 0 {
				budget := 256
				if b, _ := procmem.TreeFootprintBounded(ctx, pid, &budget); b > 0 {
					total += b
				}
			}
		}
	}
	return total / 1024
}
