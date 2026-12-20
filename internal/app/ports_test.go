package app

import (
	"context"
	"net"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/rpc"
	"posse/locales"
)

func TestFormatTurnElapsed(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{-2 * time.Second, "0s"},
		{0, "0s"},
		{900 * time.Millisecond, "0s"},
		{12 * time.Second, "12s"},
		{59 * time.Second, "59s"},
		{60 * time.Second, "1m00s"},
		{84 * time.Second, "1m24s"},
		{59*time.Minute + 59*time.Second, "59m59s"},
		{60 * time.Minute, "1h00m"},
		{2*time.Hour + 5*time.Minute + 33*time.Second, "2h05m"},
	}
	for _, tc := range cases {
		if got := formatTurnElapsed(tc.d); got != tc.want {
			t.Errorf("formatTurnElapsed(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}
}

func TestSessionHasTurnTimer(t *testing.T) {
	now := time.Now().Add(-15 * time.Second)
	if !sessionHasTurnTimer(terminalInfo{
		AgentState:    &agentState{Status: agent.StatusWorking},
		TurnStartedAt: &now,
	}, agent.StatusWorking) {
		t.Fatal("working session with TurnStartedAt should show timer")
	}
	if !sessionHasTurnTimer(terminalInfo{
		AgentState:    &agentState{Status: agent.StatusWaiting},
		TurnStartedAt: &now,
	}, agent.StatusWaiting) {
		t.Fatal("waiting session with TurnStartedAt should show timer")
	}
	if !sessionHasTurnTimer(terminalInfo{
		AgentState:     &agentState{Status: agent.StatusIdle},
		TurnDurationMs: 4200,
	}, "") {
		t.Fatal("idle session with TurnDurationMs >= 1s should show completed duration")
	}
	if sessionHasTurnTimer(terminalInfo{
		AgentState:     &agentState{Status: agent.StatusIdle},
		TurnDurationMs: 400,
	}, "") {
		t.Fatal("idle session with TurnDurationMs < 1s should not show timer")
	}
	if sessionHasTurnTimer(terminalInfo{
		Parked:         true,
		AgentState:     &agentState{Status: agent.StatusIdle},
		TurnDurationMs: 4200,
	}, "") {
		t.Fatal("parked session should not show timer")
	}
}

func TestCollectLocalWorkspacePorts(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	wantPort := uint16(ln.Addr().(*net.TCPAddr).Port)

	ws := []workspace{{
		ID: "ws-1",
		Terminals: []terminalInfo{{
			ID:      "t-1",
			Running: true,
			Pid:     os.Getpid(),
		}},
	}}
	got := collectLocalWorkspacePorts(context.Background(), ws)
	list := got["ws-1"]
	if !slices.ContainsFunc(list, func(p rpc.ListeningPort) bool { return p.Port == wantPort && p.TerminalID == "t-1" }) {
		t.Fatalf("expected port %d in workspace ws-1, got %+v", wantPort, got)
	}
}

func TestSidebarPortsBarAndTurnTimerScopedSignals(t *testing.T) {
	a := &app{
		loaded:   true,
		selected: "ws-1",
		portsByWS: map[string][]rpc.ListeningPort{
			"ws-1": {
				{Port: 3000, PID: 1001, Addr: "127.0.0.1", ProcName: "vite", TerminalID: "t-1"},
				{Port: 5173, PID: 1002, Addr: "127.0.0.1", ProcName: "node", TerminalID: "t-1"},
				{Port: 6790, PID: 1003, Addr: "127.0.0.1", ProcName: "posse", TerminalID: "t-1"},
				{Port: 8080, PID: 1004, Addr: "127.0.0.1", ProcName: "go", TerminalID: "t-1"},
			},
		},
	}
	started := time.Now().Add(-75 * time.Second)
	ws := workspace{
		ID: "ws-1", ProjectID: "p-1", Name: "main", Path: "/tmp/demo", Kind: "main",
		Terminals: []terminalInfo{
			{
				ID: "t-1", WorkspaceID: "ws-1", Agent: "claude", Running: true,
				AgentState:    &agentState{Status: agent.StatusWorking},
				TurnStartedAt: &started,
			},
			{
				ID: "t-2", WorkspaceID: "ws-1", Agent: "codex", Running: true,
				AgentState:     &agentState{Status: agent.StatusIdle},
				TurnDurationMs: 42000,
			},
		},
	}

	var outerBuilds int
	ts := ui.NewTester(func() {
		a.reactive(func() {
			outerBuilds++
			ui.Column().Children(func() {
				a.workspacePortsBar(ws, false)
				a.sessionTurnTrailing(ws.Terminals[0], agent.StatusWorking)
				a.sessionTurnTrailing(ws.Terminals[1], "")
			})
		})
	}, 320, 480)
	defer ts.Close()
	ts.SetLocale("zh-Hans")
	ts.Frame()

	// 1. 验证前 3 个端口胶囊 + 溢出 "+1" 与已完成耗时 "42s" 正确渲染
	for _, want := range []string{":3000", ":5173", ":6790", "+1", "42s"} {
		if _, ok := ts.Find(want); !ok {
			t.Fatalf("expected text %q to be rendered", want)
		}
	}
	if _, ok := ts.Find(":8080"); ok {
		t.Fatal("expected 4th port to be collapsed into overflow badge")
	}

	// 2. 触发局部信号 markTurnTickDirty 与 markPortsDirty 不应重建外层 reactive 子树
	before := outerBuilds
	a.markTurnTickDirty()
	ts.Frame()
	if outerBuilds != before {
		t.Fatalf("markTurnTickDirty rebuilt outer tree: before=%d after=%d", before, outerBuilds)
	}

	a.portsMu.Lock()
	a.portsByWS["ws-1"] = []rpc.ListeningPort{
		{Port: 4000, PID: 2001, Addr: "127.0.0.1", ProcName: "next", TerminalID: "t-1"},
	}
	a.portsMu.Unlock()
	a.markPortsDirty()
	ts.Frame()
	if outerBuilds != before {
		t.Fatalf("markPortsDirty rebuilt outer tree: before=%d after=%d", before, outerBuilds)
	}
	if _, ok := ts.Find(":4000"); !ok {
		t.Fatal("expected updated port :4000 after markPortsDirty")
	}
	if _, ok := ts.Find(":3000"); ok {
		t.Fatal("expected removed port :3000 to disappear after markPortsDirty")
	}
}

func TestSidebarPortCapsuleClickOpensWebTab(t *testing.T) {
	ws := workspace{ID: "ws-1", ProjectID: "p-1", Name: "main", Path: t.TempDir(), Kind: "main"}
	a := &app{
		loaded:     true,
		selected:   "ws-1",
		workspaces: []workspace{ws},
		activeTerm: map[string]string{},
		files:      map[string]*filesView{},
		portsByWS: map[string][]rpc.ListeningPort{
			"ws-1": {{Port: 18765, PID: 4321, Addr: "127.0.0.1", ProcName: "http.server", TerminalID: "t-1"}},
		},
	}

	ts := ui.NewTester(func() {
		a.reactive(func() {
			a.workspacePortsBar(ws, false)
		})
	}, 320, 200)
	defer ts.Close()
	ts.SetLocale("zh-Hans")
	ts.Frame()

	if _, ok := ts.Find(":18765"); !ok {
		t.Fatal("port capsule :18765 not found")
	}
	ts.Click(":18765")
	ts.Frame()

	fv := a.files["ws-1"]
	if fv == nil || fv.cur == nil || fv.cur.web == nil {
		t.Fatalf("clicking port capsule should open built-in web tab, got filesView=%+v", fv)
	}
	if got := fv.cur.web.url; got != "http://localhost:18765" {
		t.Fatalf("expected web tab url http://localhost:18765, got %q", got)
	}
}

func TestPortContextMenuItems(t *testing.T) {
	ws := workspace{ID: "ws-1", Name: "main", Path: t.TempDir()}
	port := rpc.ListeningPort{Port: 3000, PID: 9527, Addr: "127.0.0.1", ProcName: "vite", TerminalID: "t-1"}
	a := &app{loaded: true}

	var labels []string
	ts := ui.NewTester(func() {
		seq := 0
		pm := newPopMenu(&seq, -1)
		a.portContextMenu(pm, ws, port)
		labels = labels[:0]
		for _, it := range pm.items {
			if !it.sep {
				labels = append(labels, it.label)
			}
		}
	}, 200, 120)
	defer ts.Close()
	ts.SetLocale("zh-Hans")
	ts.Frame()

	l := locales.In("zh-Hans")
	for _, want := range []string{
		l.SidebarPortOpenWeb(),
		l.SidebarPortOpenBrowser(),
		l.SidebarPortCopyURL(),
		l.SidebarPortStop("9527"),
	} {
		if !slices.Contains(labels, want) {
			t.Errorf("missing port context menu item %q in %v", want, labels)
		}
	}
}

func TestNavSessionRendersTurnTimers(t *testing.T) {
	started := time.Now().Add(-85 * time.Second)
	ws := workspace{
		ID: "ws-1", ProjectID: "p-1", Name: "main", Path: "/tmp/demo", Kind: "main",
		Terminals: []terminalInfo{
			{
				ID: "t-work", WorkspaceID: "ws-1", Agent: "claude", Title: "Working Session", Running: true,
				AgentState:    &agentState{Status: agent.StatusWorking},
				TurnStartedAt: &started,
			},
			{
				ID: "t-done", WorkspaceID: "ws-1", Agent: "codex", Title: "Done Session", Running: true,
				AgentState:     &agentState{Status: agent.StatusIdle},
				TurnDurationMs: 42000,
			},
			{
				ID: "t-unread", WorkspaceID: "ws-1", Agent: "opencode", Title: "Unread Session", Running: true,
				Unread:         true,
				AgentState:     &agentState{Status: agent.StatusIdle},
				TurnDurationMs: 125000,
			},
		},
	}
	a := &app{
		loaded:     true,
		selected:   "ws-1",
		workspaces: []workspace{ws},
		activeTerm: map[string]string{},
		runningFor: map[string]int{},
	}

	ts := ui.NewTester(func() {
		a.reactive(func() {
			ui.Column().Children(func() {
				for _, term := range ws.Terminals {
					a.navSession(ws, term, false, nil, nil, "", nil, false)
				}
			})
		})
	}, 280, 300)
	defer ts.Close()
	ts.SetLocale("zh-Hans")
	ts.Frame()

	for _, want := range []string{"1m25s", "42s", "2m05s", locales.In("zh-Hans").TermDone()} {
		if _, ok := ts.Find(want); !ok {
			t.Fatalf("expected navSession to render %q", want)
		}
	}
}
