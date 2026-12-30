package main

import (
	"context"
	"strconv"
	"strings"

	"posse/internal/procmem"
)

// parseAndroidEmulatorSerial 从 qemu-system-* 启动参数中的 -port / -ports 解析出 emulator-<port>。
func parseAndroidEmulatorSerial(args []string) string {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-port":
			if i+1 < len(args) {
				if p, err := strconv.Atoi(strings.TrimSpace(args[i+1])); err == nil && p > 0 {
					return "emulator-" + strconv.Itoa(p)
				}
			}
		case "-ports":
			if i+1 < len(args) {
				first, _, _ := strings.Cut(strings.TrimSpace(args[i+1]), ",")
				if p, err := strconv.Atoi(strings.TrimSpace(first)); err == nil && p > 0 {
					return "emulator-" + strconv.Itoa(p)
				}
			}
		}
	}
	return ""
}

// collectEmulatorMemoryKB 统计本机运行中的 Android 模拟器（qemu-system-*）进程树物理内存占用（KB）。
func collectEmulatorMemoryKB(ctx context.Context) map[string]uint64 {
	pids := procmem.FindByComm(func(comm string) bool {
		return strings.HasPrefix(comm, "qemu-system")
	})
	if len(pids) == 0 {
		return nil
	}
	out := make(map[string]uint64, len(pids))
	budget := 512
	for _, pid := range pids {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		_, args := procmem.ExeArgs(pid)
		serial := parseAndroidEmulatorSerial(args)
		if serial == "" {
			continue
		}
		bytes, _ := procmem.TreeFootprintBounded(ctx, pid, &budget)
		if bytes > 0 {
			out[serial] += bytes / 1024
		}
	}
	return out
}

func (s *androidPluginServer) deviceMemoryKB(ctx context.Context, serial string, emuMem map[string]uint64) uint64 {
	if s == nil || strings.TrimSpace(serial) == "" {
		return 0
	}
	var totalBytes uint64
	if emuMem != nil {
		totalBytes += emuMem[serial] * 1024
	}

	s.mu.Lock()
	var matched []*androidSurface
	for _, surf := range s.surfaces {
		if surf != nil && surf.serial == serial {
			matched = append(matched, surf)
		}
	}
	hd := s.hds[serial]
	s.mu.Unlock()

	for _, surf := range matched {
		if surf.ring != nil {
			totalBytes += surf.ring.MappedBytes()
		}
		surf.tapMu.Lock()
		totalBytes += uint64(surf.gopCache.bytes + len(surf.gopCache.latestConfig))
		surf.tapMu.Unlock()
		surf.frameMu.RLock()
		if surf.lastFrame != nil {
			totalBytes += uint64(len(surf.lastFrame.Pix))
		}
		surf.frameMu.RUnlock()
	}
	if hd != nil {
		if pid := hd.PID(); pid > 0 {
			budget := 64
			if b, _ := procmem.TreeFootprintBounded(ctx, pid, &budget); b > 0 {
				totalBytes += b
			}
		}
	}
	return totalBytes / 1024
}
