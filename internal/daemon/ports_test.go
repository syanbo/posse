package daemon

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func TestNoteStatusTurnTiming(t *testing.T) {
	s := &session{}
	timing := func() (time.Time, int64) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.turnStartedAt, s.turnDurationMs
	}

	// 1. 进入 working 开始计时
	s.noteStatus(agent.StatusIdle, agent.StatusWorking)
	started, dur := timing()
	if started.IsZero() {
		t.Fatal("expected turnStartedAt to be recorded on entering working")
	}
	if dur != 0 {
		t.Fatalf("expected turnDurationMs=0 while working, got %d", dur)
	}

	// 2. working -> waiting -> working 视为同一轮，不重置起点
	time.Sleep(5 * time.Millisecond)
	s.noteStatus(agent.StatusWorking, agent.StatusWaiting)
	if got, _ := timing(); !got.Equal(started) {
		t.Fatalf("working->waiting should keep turnStartedAt: got %v want %v", got, started)
	}
	s.noteStatus(agent.StatusWaiting, agent.StatusWorking)
	if got, _ := timing(); !got.Equal(started) {
		t.Fatalf("waiting->working should keep turnStartedAt: got %v want %v", got, started)
	}

	// 3. working -> idle 冻结耗时并清空起点
	time.Sleep(10 * time.Millisecond)
	s.noteStatus(agent.StatusWorking, agent.StatusIdle)
	started, dur = timing()
	if !started.IsZero() {
		t.Fatalf("expected turnStartedAt cleared on idle, got %v", started)
	}
	if dur < 10 {
		t.Fatalf("expected turnDurationMs >= 10ms, got %d", dur)
	}

	// 4. 重复 idle 不抹掉上一轮耗时
	s.noteStatus(agent.StatusIdle, agent.StatusIdle)
	if _, got := timing(); got != dur {
		t.Fatalf("idle->idle should keep turnDurationMs=%d, got %d", dur, got)
	}

	// 5. 退出清空全部计时
	s.noteStatus(agent.StatusIdle, agent.StatusExited)
	started, dur = timing()
	if !started.IsZero() || dur != 0 {
		t.Fatalf("expected timing cleared on exit, got start=%v dur=%d", started, dur)
	}
}

func TestTurnTimingTerminalInfoAndHandoff(t *testing.T) {
	d, w := newTestDaemon(t)
	s, err := d.launchTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "claude", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(time.Second)

	d.setAgent(s, host.AgentState{Status: agent.StatusWorking, At: time.Now()})
	info := d.terminalInfo(s)
	if info.TurnStartedAt == nil || info.TurnStartedAt.IsZero() {
		t.Fatalf("expected TurnStartedAt while working, got %+v", info)
	}
	if info.TurnDurationMs != 0 {
		t.Fatalf("expected TurnDurationMs=0 while working, got %d", info.TurnDurationMs)
	}

	time.Sleep(15 * time.Millisecond)
	d.setAgent(s, host.AgentState{Status: agent.StatusIdle, At: time.Now()})
	info = d.terminalInfo(s)
	if info.TurnStartedAt != nil {
		t.Fatalf("expected TurnStartedAt=nil when idle, got %v", info.TurnStartedAt)
	}
	if info.TurnDurationMs < 15 {
		t.Fatalf("expected TurnDurationMs >= 15ms when idle, got %d", info.TurnDurationMs)
	}
}

func TestCollectDaemonPortsAndDedupe(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	wantPort := uint16(ln.Addr().(*net.TCPAddr).Port)

	res := collectDaemonPorts(context.Background(), []portTermSnap{
		{id: "t1", workspaceID: "ws1", pid: os.Getpid()},
	})
	if len(res.Workspaces) != 1 || res.Workspaces[0].WorkspaceID != "ws1" {
		t.Fatalf("unexpected workspaces: %+v", res)
	}
	idx := slices.IndexFunc(res.Workspaces[0].Ports, func(p rpc.ListeningPort) bool { return p.Port == wantPort })
	if idx < 0 {
		t.Fatalf("expected port %d in %+v", wantPort, res.Workspaces[0].Ports)
	}
	if got := res.Workspaces[0].Ports[idx]; got.TerminalID != "t1" || got.PID != os.Getpid() {
		t.Fatalf("unexpected port meta: %+v", got)
	}
}

func TestTerminalKillPortValidation(t *testing.T) {
	d := &Daemon{}
	badRaw, _ := json.Marshal(rpc.TerminalKillPortParams{Terminal: "", PID: 0})
	if _, err := d.terminalKillPort(context.Background(), badRaw); err == nil {
		t.Fatal("expected error for invalid params")
	}
	missingRaw, _ := json.Marshal(rpc.TerminalKillPortParams{Terminal: "missing", PID: 12345})
	if _, err := d.terminalKillPort(context.Background(), missingRaw); err == nil {
		t.Fatal("expected error for missing terminal")
	}
}

func TestTerminalKillPortEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	d, w := newTestDaemon(t)
	// 用子进程（非 exec）拉起监听服务，保留根 sh 作为终端根进程以便校验根 shell 保护与子树定位。
	s, err := d.launchTerminal(w, []string{
		"/bin/sh", "-c",
		"python3 -c 'import socket,time; s=socket.socket(); s.bind((\"127.0.0.1\",0)); s.listen(1); time.sleep(30)' & wait",
	}, "", 80, 24, store.Terminal{Cwd: w.Path})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(time.Second)

	// 1. 等待 daemon.ports 发现该子进程监听端口
	var found rpc.ListeningPort
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		d.ports.invalidate()
		rawRes, err := d.daemonPorts(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		res := rawRes.(rpc.DaemonPortsResult)
		for _, wp := range res.Workspaces {
			if wp.WorkspaceID != w.ID {
				continue
			}
			for _, lp := range wp.Ports {
				if lp.TerminalID == s.ID && lp.Port > 0 && lp.PID != s.Pid() {
					found = lp
					break
				}
			}
		}
		if found.Port > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if found.Port == 0 {
		t.Fatal("daemon.ports did not detect child python3 listening port in time")
	}

	// 2. 拒绝停止根 shell
	rootRaw, _ := json.Marshal(rpc.TerminalKillPortParams{Terminal: s.ID, PID: s.Pid(), Port: found.Port})
	if _, err := d.terminalKillPort(context.Background(), rootRaw); err == nil || !strings.Contains(err.Error(), "cannot stop terminal root shell") {
		t.Fatalf("expected root shell protection error, got %v", err)
	}

	// 3. 拒绝停止终端进程树之外的 PID
	otherRaw, _ := json.Marshal(rpc.TerminalKillPortParams{Terminal: s.ID, PID: os.Getpid(), Port: found.Port})
	if _, err := d.terminalKillPort(context.Background(), otherRaw); err == nil || !strings.Contains(err.Error(), "listening process not found in terminal") {
		t.Fatalf("expected foreign PID protection error, got %v", err)
	}

	// 4. 传错端口号时不误杀
	wrongPortRaw, _ := json.Marshal(rpc.TerminalKillPortParams{Terminal: s.ID, PID: found.PID, Port: found.Port + 1})
	resWrong, err := d.terminalKillPort(context.Background(), wrongPortRaw)
	if err != nil {
		t.Fatalf("unexpected error on wrong port check: %v", err)
	}
	if resWrong.(rpc.TerminalKillPortResult).Killed {
		t.Fatal("expected Killed=false when port does not match")
	}

	// 5. 传入真实 PID 与端口 -> 终止成功，且后续扫描端口消失
	okRaw, _ := json.Marshal(rpc.TerminalKillPortParams{Terminal: s.ID, PID: found.PID, Port: found.Port})
	resOK, err := d.terminalKillPort(context.Background(), okRaw)
	if err != nil {
		t.Fatalf("terminal.killPort failed: %v", err)
	}
	if !resOK.(rpc.TerminalKillPortResult).Killed {
		t.Fatal("expected Killed=true")
	}

	goneDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(goneDeadline) {
		d.ports.invalidate()
		rawRes, _ := d.daemonPorts(context.Background(), nil)
		res := rawRes.(rpc.DaemonPortsResult)
		stillThere := false
		for _, wp := range res.Workspaces {
			for _, lp := range wp.Ports {
				if lp.Port == found.Port && lp.PID == found.PID {
					stillThere = true
				}
			}
		}
		if !stillThere {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("port %d (pid %d) still present after killPort", found.Port, found.PID)
}
