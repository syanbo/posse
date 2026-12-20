package procmem

import (
	"cmp"
	"context"
	"net/netip"
	"slices"
	"strings"
)

// ListeningPort 描述进程树内某个进程监听中的 TCP 端口。
type ListeningPort struct {
	Port     uint16 `json:"port"`
	PID      int    `json:"pid"`
	Addr     string `json:"addr"`
	ProcName string `json:"procName,omitempty"`
}

// TreePIDsBounded 在 ctx 与预算内遍历 pid 及其全部子孙进程 PID（按发现顺序去重）。
func TreePIDsBounded(ctx context.Context, pid int, budget *int) (pids []int, truncated bool) {
	if pid <= 0 {
		return nil, false
	}
	seen := map[int]bool{}
	stack := []int{pid}
	for len(stack) > 0 {
		if ctx != nil && ctx.Err() != nil {
			return pids, true
		}
		if budget != nil && *budget <= 0 {
			return pids, true
		}
		p := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if seen[p] {
			continue
		}
		seen[p] = true
		if budget != nil {
			*budget--
		}
		pids = append(pids, p)
		stack = append(stack, Children(p)...)
	}
	return pids, false
}

// TreeContainsPID 判断 targetPID 是否等于 rootPID 或属于其当前存活子孙进程树。
func TreeContainsPID(rootPID, targetPID int) bool {
	if rootPID <= 0 || targetPID <= 0 {
		return false
	}
	if rootPID == targetPID {
		return true
	}
	budget := 2048
	pids, _ := TreePIDsBounded(context.Background(), rootPID, &budget)
	return slices.Contains(pids, targetPID)
}

// TreeListeningPorts 返回 pid 及其子孙进程当前监听中的 TCP 端口（按端口号去重升序）。
func TreeListeningPorts(pid int) []ListeningPort {
	ports, _ := TreeListeningPortsBounded(context.Background(), pid, nil)
	return ports
}

// TreeListeningPortsBounded 在 ctx 与全局进程访问预算内收集 pid 进程树监听中的 TCP 端口。
func TreeListeningPortsBounded(ctx context.Context, pid int, budget *int) ([]ListeningPort, bool) {
	pids, truncated := TreePIDsBounded(ctx, pid, budget)
	if len(pids) == 0 {
		return nil, truncated
	}
	raw := listeningPortsForPIDs(pids)
	return dedupeListeningPorts(raw), truncated
}

// dedupeListeningPorts 按端口号去重并升序排列；同端口优先保留本机回环地址，仅对保留项补全进程短名。
func dedupeListeningPorts(raw []ListeningPort) []ListeningPort {
	if len(raw) == 0 {
		return nil
	}
	byPort := make(map[uint16]ListeningPort, len(raw))
	for _, p := range raw {
		if p.Port == 0 {
			continue
		}
		prev, ok := byPort[p.Port]
		if !ok || (isLoopbackAddr(p.Addr) && !isLoopbackAddr(prev.Addr)) {
			byPort[p.Port] = p
		}
	}
	if len(byPort) == 0 {
		return nil
	}
	out := make([]ListeningPort, 0, len(byPort))
	for _, p := range byPort {
		if p.ProcName == "" && p.PID > 0 {
			p.ProcName = portProcName(p.PID)
		}
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b ListeningPort) int {
		if c := cmp.Compare(a.Port, b.Port); c != 0 {
			return c
		}
		return cmp.Compare(a.PID, b.PID)
	})
	return out
}

// portProcName 为监听端口进程提取干净短名：避免将 `python3 -c '<多行脚本>'` 之类内联代码误当作进程名。
func portProcName(pid int) string {
	exe, args := ExeArgs(pid)
	name, _ := NameAndPath(exe, args, "")
	if cleanPortProcName(name) {
		return TruncateName(name, 48)
	}
	return TruncateName(SafeExeName(exe), 48)
}

func cleanPortProcName(name string) bool {
	if name == "" || len(name) > 48 {
		return false
	}
	return !strings.ContainsAny(name, " \t\r\n'\"()[]{};<>|\\=")
}

// IsInternalAgentPort 判断是否为编码 Agent / 语言服务自身绑定的临时高端口（IANA 49152-65535），
// 侧栏端口胶囊跳过这类内部 RPC 端口，避免刷屏与误杀 Agent 自身进程。
func IsInternalAgentPort(p ListeningPort) bool {
	if p.Port < 49152 {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(p.ProcName))
	switch name {
	case "claude", "codex", "opencode", "grok", "agy", "antigravity":
		return true
	}
	return strings.HasPrefix(name, "language_server")
}

func isLoopbackAddr(addr string) bool {
	if addr == "" {
		return false
	}
	ip, err := netip.ParseAddr(addr)
	return err == nil && ip.IsLoopback()
}
