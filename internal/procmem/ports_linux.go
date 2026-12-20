//go:build linux

package procmem

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ListeningPorts 返回单个进程此刻监听中的 TCP 端口。
func ListeningPorts(pid int) []ListeningPort {
	if pid <= 0 {
		return nil
	}
	return listeningPortsForPIDs([]int{pid})
}

func listeningPortsForPIDs(pids []int) []ListeningPort {
	inodeOwner := map[string]int{}
	for _, pid := range pids {
		if pid <= 0 {
			continue
		}
		fdDir := "/proc/" + strconv.Itoa(pid) + "/fd"
		entries, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			target, err := os.Readlink(filepath.Join(fdDir, e.Name()))
			if err != nil {
				continue
			}
			if strings.HasPrefix(target, "socket:[") && strings.HasSuffix(target, "]") {
				inode := target[len("socket:[") : len(target)-1]
				if _, exists := inodeOwner[inode]; !exists {
					inodeOwner[inode] = pid
				}
			}
		}
	}
	if len(inodeOwner) == 0 {
		return nil
	}
	var out []ListeningPort
	if data, err := os.ReadFile("/proc/net/tcp"); err == nil {
		out = append(out, matchProcNetTCP(data, false, inodeOwner)...)
	}
	if data, err := os.ReadFile("/proc/net/tcp6"); err == nil {
		out = append(out, matchProcNetTCP(data, true, inodeOwner)...)
	}
	return out
}
