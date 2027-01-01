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
	tt.MoveTo(rAgy.Center())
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
	tt.MoveTo(rCli.Center())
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
	ttMem := newTester(func() { b.memoryPanel() }, 420, 420)
	settle(ttMem)
	rProc, ok := ttMem.Find("agy")
	if !ok {
		t.Fatalf("remote memory panel missing agy: %v", ttMem.Texts())
	}
	ttMem.MoveTo(rProc.Center())
	ttMem.Frame()
	pass(ttMem, 700*time.Millisecond)
	ttMem.Frame()
	if !ttMem.HasText(procPath) {
		t.Fatalf("remote memory panel missing path tooltip %q, texts=%v", procPath, ttMem.Texts())
	}

	// 2. 主机详情页资源明细同样支持悬停显示完整路径。
	a.openHostDetails(h)
	// 取消 openHostDetails 触发的假客户端后台探测，避免其错误回调覆盖下面注入的快照
	a.cancelHostDetails()
	a.hostDlg.detail.memSeq++
	a.hostDlg.detail.loadingMem = false
	a.hostDlg.detail.memErr = ""
	a.hostDlg.detail.liveKey = detailLiveKey(h.ID, b)
	a.hostDlg.detail.mem = &res
	a.hostDlg.detail.memExpanded = map[string]bool{"t1": true}
	ttDlg := newTester(func() { a.hostDialog() }, 760, 900)
	settle(ttDlg)
	rDlg, ok := ttDlg.Find("agy")
	if !ok {
		t.Fatalf("host details dialog missing agy proc row: %v", ttDlg.Texts())
	}
	ttDlg.MoveTo(rDlg.Center())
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
	tt.RightClickAt(rRow.Center())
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
	tt.RightClickAt(rRow.Center())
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
	rV, ok := ttViewer.Find("MemPopoverOnlyRow")
	if !ok {
		t.Fatalf("MemPopoverOnlyRow not found in viewer memory popover: %v", ttViewer.Texts())
	}
	ttViewer.RightClickAt(rV.Center())
	ttViewer.Frame()
	if ttViewer.HasText(m.TabQuickRestart()) {
		t.Fatal("viewer mode must not expose quick restart menu in memory popover")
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

func TestSkipSelfOnlyMemoryPollBreaksTrimOscillation(t *testing.T) {
	a := previewApp(t)
	base := &pollResult{
		running:  0,
		daemonKB: 48 << 10,
		selfKB:   246 << 10,
		termKB:   0,
		daemonMB: mb(48 << 10),
		selfMB:   mb(246 << 10),
		termMB:   mb(0),
		totalMB:  mb((48 + 246) << 10),
		projects: []project{{ID: "p1", Name: "Posse"}},
	}
	cloneWithSelf := func(running int, daemonKB, selfKB, termKB int64) *pollResult {
		c := *base
		c.running = running
		c.daemonKB, c.selfKB, c.termKB = daemonKB, selfKB, termKB
		c.daemonMB = mb(daemonKB)
		c.selfMB = mb(selfKB)
		c.termMB = mb(termKB)
		c.totalMB = mb(daemonKB + selfKB + termKB)
		return &c
	}

	// 1. 无终端空闲满 Metal trimAfter（2s）释放 78MB 显存导致 selfMB 下降：必须跳过刷脏，阻断 3s 自激震荡。
	trimmed := cloneWithSelf(0, 48<<10, 168<<10, 0)
	if !a.skipSelfOnlyMemoryPoll(base, trimmed, false) {
		t.Fatal("idle selfMB drop after GPU trim should be skipped")
	}

	// 2. 无终端空闲态仅有微小上升（< 16MB 迟滞阈值）：跳过，避免重置 trim 计时器。
	smallRise := cloneWithSelf(0, 48<<10, 250<<10, 0)
	if !a.skipSelfOnlyMemoryPoll(base, smallRise, false) {
		t.Fatal("small idle selfMB rise below hysteresis should be skipped")
	}

	// 3. 无终端但发生显著内存增长（>= 16MB，如连续翻页/加载大图）：允许刷新。
	bigRise := cloneWithSelf(0, 48<<10, 270<<10, 0)
	if a.skipSelfOnlyMemoryPoll(base, bigRise, false) {
		t.Fatal("large selfMB rise above hysteresis should refresh")
	}

	// 4. 有后台运行终端（running > 0）时：selfMB 下降同样跳过（防止看讨论/文件时震荡），但上升实时刷新。
	activeBase := cloneWithSelf(1, 48<<10, 280<<10, 120<<10)
	activeDrop := cloneWithSelf(1, 48<<10, 202<<10, 120<<10)
	if !a.skipSelfOnlyMemoryPoll(activeBase, activeDrop, false) {
		t.Fatal("selfMB-only drop with background terminal should be skipped")
	}
	activeRise := cloneWithSelf(1, 48<<10, 282<<10, 120<<10)
	if a.skipSelfOnlyMemoryPoll(activeBase, activeRise, false) {
		t.Fatal("selfMB rise with running terminal should refresh immediately")
	}

	// 5. 非 selfMB 变化（daemonMB / termMB / running）绝不跳过。
	daemonChanged := cloneWithSelf(0, 50<<10, 168<<10, 0)
	if a.skipSelfOnlyMemoryPoll(base, daemonChanged, false) {
		t.Fatal("daemonMB change must not be skipped")
	}
	termChanged := cloneWithSelf(1, 48<<10, 202<<10, 130<<10)
	if a.skipSelfOnlyMemoryPoll(activeBase, termChanged, false) {
		t.Fatal("termMB change must not be skipped")
	}
	runningChanged := cloneWithSelf(1, 48<<10, 168<<10, 0)
	if a.skipSelfOnlyMemoryPoll(base, runningChanged, false) {
		t.Fatal("running count change must not be skipped")
	}

	// 6. 打开内存浮窗或悬停底栏内存芯片时：即使仅 selfMB 下降也实时刷新。
	a.memOpen.Add(1)
	if a.skipSelfOnlyMemoryPoll(base, trimmed, false) {
		t.Fatal("open memory popover must refresh selfMB drops immediately")
	}
	a.memOpen.Add(-1)

	a.memHover.Add(1)
	if a.skipSelfOnlyMemoryPoll(base, trimmed, false) {
		t.Fatal("hovered memory button must refresh selfMB drops immediately")
	}
	a.memHover.Add(-1)

	// 7. 远端主机视图底栏不展示本机 selfMB：浮窗关闭时即便悬停底栏芯片也忽略本机 selfMB 变化，仅打开浮窗时放行。
	if !a.skipSelfOnlyMemoryPoll(base, bigRise, true) {
		t.Fatal("remote host view with closed popover should skip local selfMB change")
	}
	a.memHover.Add(1)
	if !a.skipSelfOnlyMemoryPoll(base, trimmed, true) || !a.skipSelfOnlyMemoryPoll(base, bigRise, true) {
		t.Fatal("remote host view with hover only (popover closed) must still skip local selfMB change")
	}
	a.memHover.Add(-1)
	a.memOpen.Add(1)
	if a.skipSelfOnlyMemoryPoll(base, bigRise, true) {
		t.Fatal("remote host view with open popover should refresh local selfMB")
	}
	a.memOpen.Add(-1)
}

func TestMemoryButtonHoverAndPopoverTrackInspectCounters(t *testing.T) {
	a := previewApp(t)
	a.loaded = true
	a.selfKB = 128 << 10
	a.daemon.FootprintKB = 48 << 10
	a.mem.poll.at = time.Now().Add(time.Hour)
	a.mem.rows = []memWorkspace{}

	tt := newTester(func() { a.statusBarView() }, 960, 520)
	tt.Frame()

	if a.memHover.Load() != 0 || a.memOpen.Load() != 0 {
		t.Fatalf("initial counters = (hover=%d, open=%d), want (0, 0)", a.memHover.Load(), a.memOpen.Load())
	}

	memLabel := mb(a.memoryTotalKB())
	btn, ok := tt.Find(memLabel)
	if !ok {
		t.Fatalf("memory button %q not found in %v", memLabel, tt.Texts())
	}

	// 悬停进入/离开精确维护 memHover 计数。
	tt.MoveTo(btn.Center())
	tt.Frame()
	if got := a.memHover.Load(); got != 1 {
		t.Fatalf("memHover after hover enter = %d, want 1", got)
	}
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	tt.Frame()
	if got := a.memHover.Load(); got != 0 {
		t.Fatalf("memHover after hover leave = %d, want 0", got)
	}

	// 指针保持在底栏内存芯片上点击展开浮窗（触发 DynamicOn 重建）：memHover 必须仍精确保持 1，移出后归 0。
	tt.MoveTo(btn.Center())
	tt.Frame()
	if got := a.memHover.Load(); got != 1 {
		t.Fatalf("memHover before click-open = %d, want 1", got)
	}
	tt.ClickAt(btn.Center())
	settle(tt)
	if !a.mem.open || a.memOpen.Load() != 1 {
		t.Fatalf("after opening popover: open=%v memOpen=%d, want true / 1", a.mem.open, a.memOpen.Load())
	}
	if got := a.memHover.Load(); got != 1 {
		t.Fatalf("memHover after click-open rebuild = %d, want 1", got)
	}
	tt.MoveTo(ui.Point{X: 10, Y: 10})
	tt.Frame()
	if got := a.memHover.Load(); got != 0 {
		t.Fatalf("memHover after moving away from open button = %d, want 0", got)
	}

	tt.ClickAt(btn.Center())
	settle(tt)
	if a.mem.open || a.memOpen.Load() != 0 {
		t.Fatalf("after closing popover: open=%v memOpen=%d, want false / 0", a.mem.open, a.memOpen.Load())
	}
}

func TestRefreshRequestSkipsSelfDropAndRefreshesWhenPopoverOpen(t *testing.T) {
	f, c := newHostControlFixture(t)
	c.Remote = false
	h := newHostSession("local-selfmb-trim-poll", "local")
	if err := h.connect(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	a := &app{c: c, host: h}
	takeRequestTestControl(t, a)
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, call rpc.DesktopCall) (any, error) {
		switch call.Method {
		case "project.list":
			return []project{}, nil
		case "daemon.status":
			return daemonStatus{Version: "0.1.99", FootprintKB: 48 << 10, Running: 0}, nil
		case "workspace.list":
			return []workspace{}, nil
		case "task.list":
			return []taskInfo{}, nil
		case "schedule.list":
			return []scheduleInfo{}, nil
		}
		return nil, nil
	}
	f.mu.Unlock()

	// 首轮轮询建立基线。
	a.refreshRequest(a.request())
	a.runPending()
	if a.lastPoll == nil {
		t.Fatal("expected lastPoll after initial refreshRequest")
	}

	// 模拟刚完成活跃绘制时的未 trim 高水位（+256MB，确保 >=1GB 时也必然跨越 mb() 的 0.1GB 展示档位），
	// 下一次轮询读到较低的实时 selfKB 应被判定为 trim 回落而跳过，不推进 memSig 且保留高水位。
	highSelf := a.lastPoll.selfKB + (256 << 10)
	a.lastPoll.selfKB = highSelf
	a.lastPoll.selfMB = mb(highSelf)
	a.lastPoll.totalMB = mb(a.lastPoll.daemonKB + highSelf + a.lastPoll.termKB)
	a.setSelfKB(highSelf)

	beforeMemSig := a.sigs.memSig().Peek()
	beforeRev := a.sigs.ensure().Peek()
	a.refreshRequest(a.request())
	a.runPending()
	if got := a.sigs.memSig().Peek(); got != beforeMemSig {
		t.Fatalf("idle selfMB drop bumped memSig: %d -> %d", beforeMemSig, got)
	}
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("idle selfMB drop bumped global rev: %d -> %d", beforeRev, got)
	}
	if a.lastPoll.selfKB != highSelf {
		t.Fatalf("skipped poll overwrote lastPoll.selfKB: got %d want %d", a.lastPoll.selfKB, highSelf)
	}

	// 打开内存浮窗后再次轮询：必须立即推进 memSig 并同步真实 selfKB。
	a.memOpen.Add(1)
	defer a.memOpen.Add(-1)
	a.refreshRequest(a.request())
	a.runPending()
	if got := a.sigs.memSig().Peek(); got != beforeMemSig+1 {
		t.Fatalf("open popover poll did not bump memSig: %d -> %d", beforeMemSig, got)
	}
	if a.selfKB >= highSelf {
		t.Fatalf("open popover poll did not refresh selfKB: got %d still >= %d", a.selfKB, highSelf)
	}
}

func TestRemoteMemoryPollUpdatesOwnerSelfKBAndSkipsHoverOnly(t *testing.T) {
	v, local, remoteApp := hostViewsFixture(t)
	h := remoteTestHost("remote")
	h.Name = "bwh"
	h.Target = "dev@bwh.example"
	writeHostMenuConfig(t, local, h)
	local.loadHostMenu()
	if !v.activate("remote") {
		t.Fatal("failed to activate remote view")
	}

	f, c := newHostControlFixture(t)
	c.Remote = true
	if err := remoteApp.host.connect(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	takeRequestTestControl(t, remoteApp)
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, call rpc.DesktopCall) (any, error) {
		switch call.Method {
		case "project.list":
			return []project{}, nil
		case "daemon.status":
			return daemonStatus{Version: "0.1.99", FootprintKB: 36 << 10, Running: 1}, nil
		case "workspace.list":
			return []workspace{}, nil
		case "task.list":
			return []taskInfo{}, nil
		case "schedule.list":
			return []scheduleInfo{}, nil
		}
		return nil, nil
	}
	f.mu.Unlock()

	// 首轮远端轮询建立基线。
	remoteApp.refreshRequest(remoteApp.request())
	remoteApp.runPending()
	if remoteApp.lastPoll == nil {
		t.Fatal("expected remoteApp.lastPoll after initial poll")
	}

	// 模拟本机旧高水位（+256MB，确保进程 footprint >=1GB 时仍跨越 mb() 的 0.1GB 展示档位）：
	// 浮窗关闭仅悬停远端底栏芯片时，跳过本机 selfMB 变化且不推进 memSig。
	highSelf := remoteApp.lastPoll.selfKB + (256 << 10)
	remoteApp.lastPoll.selfKB = highSelf
	remoteApp.lastPoll.selfMB = mb(highSelf)
	remoteApp.setSelfKB(highSelf)
	local.memHover.Add(1)
	beforeRemoteMem := remoteApp.sigs.memSig().Peek()
	beforeLocalMem := local.sigs.memSig().Peek()
	remoteApp.refreshRequest(remoteApp.request())
	remoteApp.runPending()
	local.memHover.Add(-1)
	if remoteApp.sigs.memSig().Peek() != beforeRemoteMem || local.sigs.memSig().Peek() != beforeLocalMem {
		t.Fatalf("remote hover-only bumped memSig: remote %d->%d local %d->%d",
			beforeRemoteMem, remoteApp.sigs.memSig().Peek(), beforeLocalMem, local.sigs.memSig().Peek())
	}

	// 打开远端内存浮窗（含远端旧 daemon remoteUnsupported 路径）：1s 轮询必须同步更新 local.selfKB 与浮窗读数。
	remoteApp.mem.open = true
	remoteApp.mem.remoteUnsupported = true
	remoteApp.mem.remoteLegacyInstance = remoteApp.host.snapshot().Desktop.InstanceID
	remoteApp.mem.poll.at = time.Now().Add(time.Hour)
	tt := newTester(func() { remoteApp.memoryPanel() }, 420, 420)
	settle(tt)
	if local.memOpen.Load() != 1 {
		t.Fatalf("local.memOpen = %d, want 1 while remote memoryPanel is mounted", local.memOpen.Load())
	}
	if !tt.HasText(mb(highSelf)) {
		t.Fatalf("expected stale high selfMB %q before poll, texts=%v", mb(highSelf), tt.Texts())
	}

	remoteApp.refreshRequest(remoteApp.request())
	remoteApp.runPending()
	tt.Frame()
	if local.selfKB >= highSelf {
		t.Fatalf("remote poll with open popover did not update local.selfKB: got %d still >= %d", local.selfKB, highSelf)
	}
	if local.displayedSelfKB.Load() != local.selfKB {
		t.Fatalf("local.displayedSelfKB = %d, want %d", local.displayedSelfKB.Load(), local.selfKB)
	}
	if !tt.HasText(mb(local.selfKB)) {
		t.Fatalf("remote memoryPanel did not reflect updated local.selfKB %q, texts=%v", mb(local.selfKB), tt.Texts())
	}
}

func TestShortOpenCloseMemoryPopoverSyncsLastPollBaselineAndLoadGen(t *testing.T) {
	f, c := newHostControlFixture(t)
	c.Remote = false
	h := newHostSession("short-open-close", "local")
	if err := h.connect(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	a := &app{c: c, host: h}
	takeRequestTestControl(t, a)
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, call rpc.DesktopCall) (any, error) {
		switch call.Method {
		case "project.list":
			return []project{}, nil
		case "daemon.status":
			return daemonStatus{Version: "0.1.99", FootprintKB: 48 << 10, Running: 1}, nil
		case "workspace.list":
			return []workspace{}, nil
		case "task.list":
			return []taskInfo{}, nil
		case "schedule.list":
			return []scheduleInfo{}, nil
		}
		return nil, nil
	}
	f.mu.Unlock()

	// 1. 首轮建立基线并构造高水位 lastPoll（模拟历史峰值，之后空闲未更新 lastPoll）。
	a.refreshRequest(a.request())
	a.runPending()
	realSelf := a.lastPoll.selfKB
	highSelf := realSelf + (256 << 10)
	a.lastPoll.selfKB = highSelf
	a.lastPoll.selfMB = mb(highSelf)
	a.lastPoll.totalMB = mb(a.lastPoll.daemonKB + highSelf + a.lastPoll.termKB)
	a.setSelfKB(highSelf)

	// 2. 模拟用户在 1s 轮询到来前短开闭浮窗：loadMemory 将界面 selfKB 刷低至低于当前真实值，随后关闭浮窗。
	lowSelf := realSelf / 2
	if realSelf-lowSelf < (2 << 10) {
		lowSelf = max(int64(1<<10), realSelf-(2<<10))
	}
	a.setSelfKB(lowSelf)
	if a.memOpen.Load() != 0 {
		t.Fatalf("expected closed popover, got memOpen=%d", a.memOpen.Load())
	}

	// 3. 下一轮 1s 轮询读到高于 lowSelf 的真实 footprint：应先用 displayedSelfKB 对齐 lastPoll，
	// 因而不再误判为 <= highSelf 而跳过，必须推进 memSig 并刷新 selfKB。
	beforeMemSig := a.sigs.memSig().Peek()
	a.refreshRequest(a.request())
	a.runPending()
	if got := a.sigs.memSig().Peek(); got != beforeMemSig+1 {
		t.Fatalf("post-short-open-close poll did not bump memSig: %d -> %d", beforeMemSig, got)
	}
	if a.selfKB <= lowSelf {
		t.Fatalf("post-short-open-close poll did not refresh selfKB above %d: got %d", lowSelf, a.selfKB)
	}

	// 4. 本机 loadMemory 在途期间关闭浮窗（cancelMemoryLoad 递增 loadGen 且 m.open=false）：
	// 后台 goroutine 回调不得覆写 selfKB，也不得推进 memSig。
	a.mem.open = true
	a.mem.poll.busy = true
	a.loadMemory()
	a.mem.open = false
	a.cancelMemoryLoad()
	sentinelSelf := int64(777 << 10)
	a.setSelfKB(sentinelSelf)
	beforeCancelMemSig := a.sigs.memSig().Peek()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a.pendingMu.Lock()
		n := len(a.pending)
		a.pendingMu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	a.runPending()
	if got := a.sigs.memSig().Peek(); got != beforeCancelMemSig {
		t.Fatalf("cancelled local loadMemory bumped memSig: %d -> %d", beforeCancelMemSig, got)
	}
	if a.selfKB != sentinelSelf {
		t.Fatalf("cancelled local loadMemory overwrote selfKB: got %d want %d", a.selfKB, sentinelSelf)
	}
}
