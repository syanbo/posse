package app

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/procmem"
	"posse/internal/rpc"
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
