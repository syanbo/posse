package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/procmem"
	"posse/internal/rpc"
	"posse/locales"
)

func TestMemoryPanelProcFullPathTooltip(t *testing.T) {
	a := previewApp(t)
	w := a.workspaces[0]
	const (
		agyPath = "/Users/dev/.local/bin/agy"
		cliPath = "/Users/dev/.npm/_npx/3d5f8a21/node_modules/@demo/tool/dist/cli.js"
	)
	a.mem = memView{
		open:     true,
		poll:     panelPoll{at: time.Now().Add(time.Hour)},
		terms:    1460 << 10,
		expanded: map[string]bool{"t1": true},
		rows: []memWorkspace{{
			id:    w.ID,
			label: displayName(&w),
			kb:    1460 << 10,
			terms: []memTerminal{{
				term: w.Terminals[0],
				kb:   1460 << 10,
				procs: []memProc{
					{name: "agy", path: agyPath, kb: 900 << 10, n: 1},
					{name: "cli", path: cliPath, kb: 500 << 10, n: 1},
					{name: "unknown", path: "", kb: 60 << 10, n: 1},
				},
			}},
		}},
	}

	tt := newPreviewTester(a, false)
	settle(tt)

	// 悬停在 agy 进程行上，达到 tooltip 延迟后显示完整路径。
	rAgy, ok := tt.Find("agy")
	if !ok {
		t.Fatalf("agy row not found in %v", tt.Texts())
	}
	tt.Move(rAgy.X+rAgy.W/2, rAgy.Y+rAgy.H/2)
	tt.Frame()
	pass(tt, 700*time.Millisecond)
	tt.Frame()
	if !tt.HasText(agyPath) {
		t.Fatalf("expected full path tooltip %q when hovering agy, texts=%v", agyPath, tt.Texts())
	}

	// 移动到下一行 cli 时，提示切换为 cli 脚本的完整路径。
	rCli, ok := tt.Find("cli")
	if !ok {
		t.Fatalf("cli row not found in %v", tt.Texts())
	}
	tt.Move(rCli.X+rCli.W/2, rCli.Y+rCli.H/2)
	tt.Frame()
	if !tt.HasText(cliPath) || tt.HasText(agyPath) {
		t.Fatalf("expected tooltip to switch to %q, texts=%v", cliPath, tt.Texts())
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "memory-proc-tooltip.png")
	}
}

func TestRemoteMemoryAndHostDetailsProcPathTooltip(t *testing.T) {
	_, a, b := hostViewsFixture(t)
	h := remoteTestHost("remote")
	h.Name = "bwh"
	h.Target = "surgeadmin@bwh.example"
	writeHostMenuConfig(t, a, h)
	a.loadHostMenu()
	a.views.activate(h.ID)
	b.host.current = hostSnapshot{HostID: h.ID, Connected: true, Controlled: true, Client: &client.Client{Remote: true, Platform: "linux"}}

	const procPath = "/usr/local/bin/agy"
	res := rpc.DaemonMemoryResult{
		TotalKB: 120 * 1024,
		Workspaces: []rpc.DaemonMemoryWorkspace{{
			ID: "w1", Label: "ai/main", KB: 120 * 1024,
			Terminals: []rpc.DaemonMemoryTerminal{{
				ID: "t1", Title: "Session 1", Agent: "antigravity", KB: 120 * 1024,
				Procs: []rpc.DaemonMemoryProc{{Name: "agy", Path: procPath, KB: 100 * 1024, Count: 1}},
			}},
		}},
	}

	// 1. 远端底栏内存浮窗保留 Path 并支持悬停显示。
	b.mem.rows = remoteMemoryRows(res)
	b.mem.terms = res.TotalKB
	b.mem.expanded = map[string]bool{"t1": true}
	if len(b.mem.rows) != 1 || len(b.mem.rows[0].terms[0].procs) != 1 || b.mem.rows[0].terms[0].procs[0].path != procPath {
		t.Fatalf("remoteMemoryRows did not preserve proc path: %+v", b.mem.rows)
	}
	ttMem := newTester(func(c *ui.Context) { b.memoryPanel(c) }, 420, 420)
	settle(ttMem)
	rProc, ok := ttMem.Find("agy")
	if !ok {
		t.Fatalf("remote memory panel missing agy: %v", ttMem.Texts())
	}
	ttMem.Move(rProc.X+rProc.W/2, rProc.Y+rProc.H/2)
	ttMem.Frame()
	pass(ttMem, 700*time.Millisecond)
	ttMem.Frame()
	if !ttMem.HasText(procPath) {
		t.Fatalf("remote memory panel missing path tooltip %q, texts=%v", procPath, ttMem.Texts())
	}

	// 2. 主机详情页资源明细同样支持悬停显示完整路径。
	a.openHostDetails(h)
	a.hostDlg.detail.liveKey = detailLiveKey(h.ID, b)
	a.hostDlg.detail.mem = &res
	a.hostDlg.detail.memExpanded = map[string]bool{"t1": true}
	ttDlg := newTester(func(c *ui.Context) { a.hostDialog(c) }, 760, 900)
	settle(ttDlg)
	rDlg, ok := ttDlg.Find("agy")
	if !ok {
		t.Fatalf("host details dialog missing agy proc row: %v", ttDlg.Texts())
	}
	ttDlg.Move(rDlg.X+rDlg.W/2, rDlg.Y+rDlg.H/2)
	ttDlg.Frame()
	pass(ttDlg, 700*time.Millisecond)
	ttDlg.Frame()
	if !ttDlg.HasText(procPath) {
		t.Fatalf("host details dialog missing path tooltip %q, texts=%v", procPath, ttDlg.Texts())
	}
}

func TestMemBreakdownPopulatesFullPath(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "/bin/sleep 30 & wait")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Process.Kill()
	var kids []int
	for range 50 {
		if kids = procmem.Children(cmd.Process.Pid); len(kids) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer func() {
		for _, k := range kids {
			_ = exec.Command("kill", "-KILL", strconv.Itoa(k)).Run()
		}
	}()
	if len(kids) == 0 {
		t.Fatal("child process did not start")
	}
	procs := memBreakdown(cmd.Process.Pid)
	var foundSleep bool
	for _, p := range procs {
		if p.name == "sleep" {
			foundSleep = true
			if !strings.HasSuffix(p.path, "/bin/sleep") {
				t.Fatalf("sleep path = %q, want suffix /bin/sleep", p.path)
			}
		}
	}
	if !foundSleep {
		t.Fatalf("sleep not found in memBreakdown: %+v", procs)
	}
}

func TestMemoryPopoverContextMenuRestartAndClose(t *testing.T) {
	a := previewApp(t)
	reqApp, f := requestTestApp(t, "local-mem-ctx")
	takeRequestTestControl(t, reqApp)
	a.host = reqApp.host
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"terminal.pin.v1", "terminal.restart.v1"}}

	w := &a.workspaces[0]
	a.indexWorkspaces()
	popTerm := w.Terminals[0]
	popTerm.Name = "MemPopoverOnlyRow"
	a.mem = memView{
		open: true,
		poll: panelPoll{at: time.Now().Add(time.Hour)},
		rows: []memWorkspace{{
			id:    w.ID,
			label: displayName(w),
			kb:    820 << 10,
			terms: []memTerminal{{term: popTerm, kb: 820 << 10}},
		}},
		terms: 820 << 10,
	}

	restartedID := make(chan string, 1)
	wsID, wsLabel := w.ID, displayName(w)
	projects := slices.Clone(a.projects)
	workspaces := slices.Clone(a.workspaces)
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, call rpc.DesktopCall) (any, error) {
		switch call.Method {
		case "terminal.restart":
			var p struct {
				Terminal string `json:"terminal"`
			}
			_ = json.Unmarshal(call.Params, &p)
			select {
			case restartedID <- p.Terminal:
			default:
			}
			tInfo := popTerm
			tInfo.RunGen = 2
			return tInfo, nil
		case "project.list":
			return projects, nil
		case "workspace.list":
			return workspaces, nil
		case "daemon.memory":
			// 快速重启完成后会重置 mem.poll.at；若下一帧立即触发远端内存刷新，须返回同一会话避免把测试行清空。
			return rpc.DaemonMemoryResult{
				TotalKB: 820 << 10,
				Workspaces: []rpc.DaemonMemoryWorkspace{{
					ID:    wsID,
					Label: wsLabel,
					KB:    820 << 10,
					Terminals: []rpc.DaemonMemoryTerminal{{
						ID:    popTerm.ID,
						Title: popTerm.Name,
						Agent: popTerm.Agent,
						KB:    820 << 10,
					}},
				}},
			}, nil
		}
		return nil, nil
	}
	f.mu.Unlock()

	m := locales.In("zh-Hans")
	tt := newPreviewTester(a, false)
	settle(tt)

	// 在 Popover 内右键点击会话行，弹出菜单含「快速重启会话」和「关闭」。
	rRow, ok := tt.Find("MemPopoverOnlyRow")
	if !ok {
		t.Fatalf("memory popover missing session row: %v", tt.Texts())
	}
	tt.RightClickAt(rRow.X+rRow.W/2, rRow.Y+rRow.H/2)
	tt.Frame()
	if !tt.HasText(m.TabQuickRestart()) || !tt.HasText(m.CommonClose()) {
		t.Fatalf("memory popover context menu missing items: %v", tt.Texts())
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		pass(tt, 200*time.Millisecond)
		tt.Frame()
		savePNG(t, tt, "memory-context-menu.png")
	}

	// 点击「快速重启会话」：外层 Popover 不得在按下时误关，确实触发 terminal.restart 且刷新内存轮询。
	if err := tt.Click(m.TabQuickRestart()); err != nil {
		t.Fatalf("click quick restart failed: %v", err)
	}
	tt.Frame()
	select {
	case got := <-restartedID:
		if got != w.Terminals[0].ID {
			t.Fatalf("restarted terminal = %q, want %q", got, w.Terminals[0].ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for terminal.restart RPC from memory popover")
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.runPending()
		if !a.restarting[w.Terminals[0].ID] {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !a.mem.open {
		t.Fatal("memory popover should remain open after quick restart")
	}
	if a.mem.poll.at.After(time.Now().Add(time.Minute)) {
		t.Fatalf("memory poll should reset after quick restart, got %v", a.mem.poll.at)
	}

	// 再次右键点击「关闭」：对运行中会话弹出关闭确认框并收起内存浮窗。
	a.mem.poll.at = time.Now().Add(time.Hour)
	tt.Frame()
	rRow, ok = tt.Find("MemPopoverOnlyRow")
	if !ok {
		t.Fatalf("memory popover missing session row for close: %v", tt.Texts())
	}
	tt.RightClickAt(rRow.X+rRow.W/2, rRow.Y+rRow.H/2)
	tt.Frame()
	if err := tt.Click(m.CommonClose()); err != nil {
		t.Fatalf("click close in memory popover menu failed: %v", err)
	}
	tt.Frame()
	if !a.confirming {
		t.Fatal("expected close confirmation dialog when closing running session from memory popover")
	}
	if a.mem.open {
		t.Fatal("memory popover should close when close confirmation modal opens")
	}

	// 只读查看模式下内存浮窗不弹出写操作菜单。
	a.confirming = false
	viewerApp, _ := requestTestApp(t, "remote-viewer-mem")
	a.host = viewerApp.host
	a.mem.open = true
	a.mem.poll.at = time.Now().Add(time.Hour)
	ttViewer := newPreviewTester(a, false)
	settle(ttViewer)
	if rV, ok := ttViewer.Find("MemPopoverOnlyRow"); ok {
		ttViewer.RightClickAt(rV.X+rV.W/2, rV.Y+rV.H/2)
		ttViewer.Frame()
		if ttViewer.HasText(m.TabQuickRestart()) {
			t.Fatal("viewer mode must not expose quick restart menu in memory popover")
		}
	}
}

func TestTabMenuQuickRestartAndLegacyFeatureGate(t *testing.T) {
	a := previewApp(t)
	reqApp, f := requestTestApp(t, "tab-restart")
	takeRequestTestControl(t, reqApp)
	a.host = reqApp.host
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"terminal.pin.v1", "terminal.restart.v1"}}

	w := &a.workspaces[0]
	w.Terminals[0].Name = "TabRestartTarget"
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = w.Terminals[0].ID

	restartedID := make(chan string, 1)
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, call rpc.DesktopCall) (any, error) {
		if call.Method == "terminal.restart" {
			var p struct {
				Terminal string `json:"terminal"`
			}
			_ = json.Unmarshal(call.Params, &p)
			select {
			case restartedID <- p.Terminal:
			default:
			}
			return w.Terminals[0], nil
		}
		return nil, nil
	}
	f.mu.Unlock()

	m := locales.In("zh-Hans")
	tt := newPreviewTester(a, false)
	settle(tt)

	// 在项目会话 Tab 上右键应看到「快速重启会话」并触发 terminal.restart。
	if err := tt.RightClick("TabRestartTarget"); err != nil {
		t.Fatalf("right click session tab failed: %v", err)
	}
	tt.Frame()
	if !tt.HasText(m.TabQuickRestart()) {
		t.Fatalf("tab context menu missing %q: %v", m.TabQuickRestart(), tt.Texts())
	}
	if err := tt.Click(m.TabQuickRestart()); err != nil {
		t.Fatalf("click tab quick restart failed: %v", err)
	}
	tt.Frame()
	select {
	case got := <-restartedID:
		if got != w.Terminals[0].ID {
			t.Fatalf("tab restarted terminal = %q, want %q", got, w.Terminals[0].ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for terminal.restart RPC from session tab")
	}

	// 连接不支持 terminal.restart.v1 的旧远端常驻进程时，隐藏「快速重启会话」。
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"terminal.pin.v1"}}
	pm := newPopMenu(new(int), -1)
	a.tabMenu(m, pm, w, w.Terminals[0])
	for _, it := range pm.items {
		if it.label == m.TabQuickRestart() {
			t.Fatalf("legacy daemon without terminal.restart.v1 must hide %q", m.TabQuickRestart())
		}
	}

	// 已固定休眠的会话不提供「快速重启会话」。
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"terminal.pin.v1", "terminal.restart.v1"}}
	parked := w.Terminals[0]
	parked.Parked = true
	pmParked := newPopMenu(new(int), -1)
	a.sessionMenu(m, pmParked, parked, nil)
	for _, it := range pmParked.items {
		if it.label == m.TabQuickRestart() {
			t.Fatalf("parked session must not expose %q", m.TabQuickRestart())
		}
	}
}
