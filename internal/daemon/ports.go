package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"syscall"
	"time"

	"posse/internal/procmem"
	"posse/internal/rpc"
)

const (
	daemonPortsCacheTTL   = 2 * time.Second
	daemonPortsTimeout    = 3 * time.Second
	daemonPortsProcBudget = 2048
)

type daemonPortsState struct {
	mu       sync.Mutex
	cache    rpc.DaemonPortsResult
	cacheAt  time.Time
	inFlight *daemonPortsCall
}

type daemonPortsCall struct {
	done chan struct{}
	res  rpc.DaemonPortsResult
	err  error
}

type portTermSnap struct {
	id          string
	workspaceID string
	pid         int
}

func (s *daemonPortsState) invalidate() {
	s.mu.Lock()
	s.cacheAt = time.Time{}
	s.mu.Unlock()
}

// daemonPorts 在锁外按有界进程预算扫描各工作区运行中终端监听的本地 TCP 端口，
// 供远端桌面和本机按需查询；内置 2 秒短缓存与单飞合并避免并发压垮系统调用。
func (d *Daemon) daemonPorts(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.queryDaemonPorts(ctx)
}

func (d *Daemon) queryDaemonPorts(ctx context.Context) (rpc.DaemonPortsResult, error) {
	d.ports.mu.Lock()
	if !d.ports.cacheAt.IsZero() && time.Since(d.ports.cacheAt) < daemonPortsCacheTTL {
		res := cloneDaemonPortsResult(d.ports.cache)
		d.ports.mu.Unlock()
		return res, nil
	}
	if call := d.ports.inFlight; call != nil {
		d.ports.mu.Unlock()
		select {
		case <-call.done:
			if call.err != nil {
				return rpc.DaemonPortsResult{}, call.err
			}
			return cloneDaemonPortsResult(call.res), nil
		case <-ctx.Done():
			return rpc.DaemonPortsResult{}, ctx.Err()
		}
	}
	call := &daemonPortsCall{done: make(chan struct{})}
	d.ports.inFlight = call
	d.ports.mu.Unlock()

	d.mu.Lock()
	snaps := make([]portTermSnap, 0, len(d.terms))
	for _, s := range d.terms {
		if !s.Running() {
			continue
		}
		pid := s.Pid()
		if pid <= 0 {
			continue
		}
		snaps = append(snaps, portTermSnap{
			id:          s.ID,
			workspaceID: s.WorkspaceID,
			pid:         pid,
		})
	}
	d.mu.Unlock()

	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), daemonPortsTimeout)
	res := collectDaemonPorts(qctx, snaps)
	cancel()

	d.ports.mu.Lock()
	call.res = res
	close(call.done)
	d.ports.inFlight = nil
	d.ports.cache = cloneDaemonPortsResult(res)
	d.ports.cacheAt = time.Now()
	d.ports.mu.Unlock()
	return res, nil
}

func collectDaemonPorts(ctx context.Context, snaps []portTermSnap) rpc.DaemonPortsResult {
	budget := daemonPortsProcBudget
	truncated := false
	byWS := make(map[string]map[uint16]rpc.ListeningPort)

	for _, snap := range snaps {
		if ctx.Err() != nil || budget <= 0 {
			truncated = true
			break
		}
		ports, trunc := procmem.TreeListeningPortsBounded(ctx, snap.pid, &budget)
		if trunc {
			truncated = true
		}
		if len(ports) == 0 {
			continue
		}
		for _, p := range ports {
			if procmem.IsInternalAgentPort(p) {
				continue
			}
			wm := byWS[snap.workspaceID]
			if wm == nil {
				wm = make(map[uint16]rpc.ListeningPort, len(ports))
				byWS[snap.workspaceID] = wm
			}
			if _, exists := wm[p.Port]; !exists {
				wm[p.Port] = rpc.ListeningPort{
					Port:       p.Port,
					PID:        p.PID,
					Addr:       p.Addr,
					ProcName:   p.ProcName,
					TerminalID: snap.id,
				}
			}
		}
	}

	out := rpc.DaemonPortsResult{Truncated: truncated}
	if len(byWS) == 0 {
		return out
	}
	wsIDs := make([]string, 0, len(byWS))
	for wsID := range byWS {
		wsIDs = append(wsIDs, wsID)
	}
	slices.Sort(wsIDs)
	out.Workspaces = make([]rpc.WorkspacePorts, 0, len(wsIDs))
	for _, wsID := range wsIDs {
		wm := byWS[wsID]
		list := make([]rpc.ListeningPort, 0, len(wm))
		for _, p := range wm {
			list = append(list, p)
		}
		slices.SortFunc(list, func(a, b rpc.ListeningPort) int {
			if c := cmp.Compare(a.Port, b.Port); c != 0 {
				return c
			}
			return cmp.Compare(a.PID, b.PID)
		})
		out.Workspaces = append(out.Workspaces, rpc.WorkspacePorts{
			WorkspaceID: wsID,
			Ports:       list,
		})
	}
	return out
}

func cloneDaemonPortsResult(in rpc.DaemonPortsResult) rpc.DaemonPortsResult {
	out := rpc.DaemonPortsResult{Truncated: in.Truncated}
	if len(in.Workspaces) == 0 {
		return out
	}
	out.Workspaces = make([]rpc.WorkspacePorts, len(in.Workspaces))
	for i, w := range in.Workspaces {
		out.Workspaces[i] = rpc.WorkspacePorts{
			WorkspaceID: w.WorkspaceID,
			Ports:       slices.Clone(w.Ports),
		}
	}
	return out
}

// terminalKillPort 安全停止受管终端子进程树中正在监听某端口的进程：
// 必须核验目标 PID 归属该终端的子进程树且不是根 shell，防止误杀无关进程。
func (d *Daemon) terminalKillPort(ctx context.Context, raw json.RawMessage) (any, error) {
	var p rpc.TerminalKillPortParams
	if err := rpc.Decode(raw, &p); err != nil {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid terminal.killPort parameters")
	}
	if p.Terminal == "" || p.PID <= 0 {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "invalid terminal.killPort parameters")
	}
	s := d.liveSession(p.Terminal)
	if s == nil || !s.Running() {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal not found: %s", p.Terminal)
	}
	rootPID := s.Pid()
	if rootPID <= 0 {
		return nil, rpc.Errorf(rpc.CodeNotFound, "terminal not found: %s", p.Terminal)
	}
	if p.PID == rootPID {
		return nil, rpc.Errorf(rpc.CodeBadRequest, "cannot stop terminal root shell")
	}
	if !procmem.TreeContainsPID(rootPID, p.PID) {
		return nil, rpc.Errorf(rpc.CodeNotFound, "listening process not found in terminal")
	}
	if p.Port > 0 {
		ports := procmem.ListeningPorts(p.PID)
		if !slices.ContainsFunc(ports, func(lp procmem.ListeningPort) bool { return lp.Port == p.Port }) {
			d.ports.invalidate()
			return rpc.TerminalKillPortResult{Killed: false}, nil
		}
	}
	killed, err := terminatePID(ctx, p.PID)
	d.ports.invalidate()
	if err != nil {
		return nil, err
	}
	return rpc.TerminalKillPortResult{Killed: killed}, nil
}

func terminatePID(ctx context.Context, pid int) (bool, error) {
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		return false, err
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			break
		}
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true, nil
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return false, err
	}
	return true, nil
}
