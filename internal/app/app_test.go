package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func TestMain(m *testing.M) {
	// 单测默认不调起本机 codex/grok CLI，也不扫描宿主机全量历史会话目录，避免后台 skillsWork 拖慢测试或污染断言。
	findCodex = func(string) string { return "" }
	findGrok = func(string) string { return "" }
	skillStats = func(context.Context, history.Roots, string, func(int, int)) (*history.UseStats, error) {
		return &history.UseStats{
			Skills: map[string]*history.SkillStat{},
			MCP:    map[string]*history.SkillStat{},
		}, nil
	}
	os.Exit(m.Run())
}

func TestApplyKeepsSelection(t *testing.T) {
	ps := []project{{ID: "p1", Name: "Apps"}}
	ws := []workspace{{ID: "w_1", ProjectID: "p1", Project: "Apps", Kind: "main"}}
	for sel, want := range map[string]string{
		taskBoardID:    taskBoardID,
		historyBoardID: historyBoardID,
		mobileBoardID:  "w_1",
		"w_1":          "w_1",
		"w_gone":       "w_1",
	} {
		a := &app{sectionsOpen: map[string]*bool{}, lastStatus: map[string]string{}, selected: sel}
		a.apply(ps, ws)
		if a.selected != want {
			t.Errorf("selected %q after refresh = %q, want %q", sel, a.selected, want)
		}
		if !*a.sectionsOpen["p1"] {
			t.Errorf("new section starts collapsed")
		}
	}
}

// 点侧栏「定时任务」回到总览，不留在上次打开的条目里；↑↓ 换选中的定时任务。
func TestScheduleHome(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	list, _ := sampleSchedules()
	a.sched.list = list
	a.sched.sel = list[1].ID
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	if err := tt.Click("定时任务"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.selected != taskBoardID || !a.sched.home || a.sched.sel != "" {
		t.Fatalf("after sidebar: selected %q home %v sel %q", a.selected, a.sched.home, a.sched.sel)
	}
	tt.Frame()
	if a.sched.sel != "" || !a.sched.home {
		t.Fatalf("overview reselected %q home %v", a.sched.sel, a.sched.home)
	}
	if _, ok := tt.Find("在左侧选一个定时任务"); !ok {
		t.Fatal("schedule overview hint missing")
	}

	// ↑↓ 换选中的定时任务：总览里下键选第一个，到头不动
	key := func(k ui.Key) {
		tt.Key(0, k)
		tt.Frame()
	}
	key(ui.KeyDown)
	if a.sched.home || a.sched.sel != a.sched.list[0].ID {
		t.Fatalf("↓ from overview: home %v sel %q", a.sched.home, a.sched.sel)
	}
	key(ui.KeyDown)
	if a.sched.sel != a.sched.list[1].ID {
		t.Fatalf("↓: sel %q want %q", a.sched.sel, a.sched.list[1].ID)
	}
	key(ui.KeyUp)
	key(ui.KeyUp)
	if a.sched.sel != a.sched.list[0].ID {
		t.Fatalf("↑ past the top: sel %q", a.sched.sel)
	}
	// 开着对话框或确认框时：方向键不换选中的定时任务
	for _, block := range []func(on bool){
		func(on bool) { a.sched.editing = on },
		func(on bool) { a.confirming = on },
	} {
		block(true)
		key(ui.KeyDown)
		block(false)
		tt.Frame()
		tt.Frame()
		if a.sched.sel != a.sched.list[0].ID {
			t.Fatalf("↓ changed schedule to %q while modal open", a.sched.sel)
		}
	}
	key(ui.KeyDown)
	if a.sched.sel != a.sched.list[1].ID {
		t.Fatalf("↓ after unblocking: sel %q", a.sched.sel)
	}
}

// worker 终端右上角的按钮：agent 派发的回到派发方的会话，定时任务的回到对应定时任务详情。
func TestWorkerReturnsToOwner(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	list, _ := sampleSchedules()
	a.sched.list = list
	// t6 是 t1 派发的 k1 的 worker
	a.activeTerm["w1"] = "t6"
	a.panes[0].id = "t6"
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	if err := tt.Click("返回派发方"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.selected != "w1" || a.activeTerm["w1"] != "t1" {
		t.Fatalf("return to dispatcher: selected %q term %q", a.selected, a.activeTerm["w1"])
	}

	// 定时任务 worker：回到对应定时任务详情
	a.tasks[0].Coordinator = ""
	a.tasks[0].ScheduleID = list[0].ID
	a.indexTasks()
	a.activeTerm["w1"] = "t6"
	tt.Frame()
	if _, ok := tt.Find("返回派发方"); ok {
		t.Fatal("schedule worker should not offer a dispatcher")
	}
	if err := tt.Click("定时任务"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.selected != taskBoardID {
		t.Fatalf("return to schedule: selected %q", a.selected)
	}
}

func TestRevealOpensSection(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	// 刚启动时分组都展开，会话都看得见
	a.selected, a.sectionsOpen = "", map[string]*bool{}
	a.apply(a.projects, a.workspaces)
	newTester(a.build, 1200, 760).Frame()
	for id, open := range a.sectionsOpen {
		if !*open {
			t.Fatalf("section %s collapsed after launch", id)
		}
	}
	// 只有主工作区的项目：定位到文件时项目行就看得见，不用展开；定位到会话（shell 也在侧栏里）才展开
	*a.sectionsOpen["p1"] = false
	a.selected, a.revealSel = "w1", true
	a.showFiles(a.workspace("w1"))
	newTester(a.build, 1200, 760).Frame()
	if *a.sectionsOpen["p1"] {
		t.Fatal("revealing the project row opened it")
	}
	a.activeTerm["w1"], a.revealSel = "t3", true
	newTester(a.build, 1200, 760).Frame()
	if !*a.sectionsOpen["p1"] {
		t.Fatal("revealing a session did not open its project")
	}
	// 最后再切到没有终端的 w8（会断开接入的终端）。w8 是 Works（p6）下面的工作区，收起时定位要展开，Skill（p5）不受影响
	*a.sectionsOpen["p6"], *a.sectionsOpen["p5"] = false, false
	a.selected, a.revealSel = "w8", true
	newTester(a.build, 1200, 760).Frame()
	if !*a.sectionsOpen["p6"] || *a.sectionsOpen["p5"] || a.revealSel {
		t.Fatalf("after reveal: p6=%v p5=%v revealSel=%v", *a.sectionsOpen["p6"], *a.sectionsOpen["p5"], a.revealSel)
	}
	// 用户收起分组后，不定位就不再自动展开
	*a.sectionsOpen["p6"] = false
	newTester(a.build, 1200, 760).Frame()
	if *a.sectionsOpen["p6"] {
		t.Fatal("section reopened without reveal")
	}
}

// offlineClient 让界面换终端时去接入一个不存在的常驻进程：接入失败，但不会因为没有客户端崩溃。
func offlineClient(t *testing.T, a *app) {
	a.c = &client.Client{Socket: filepath.Join(t.TempDir(), "none.sock")}
}

func TestShortModel(t *testing.T) {
	for id, want := range map[string]string{
		"claude-opus-5-5":            "Opus 5.5",
		"claude-sonnet-4-5-20250929": "Sonnet 4.5",
		"claude-3-5-sonnet-20241022": "Sonnet 3.5",
		"claude-fable-5-1":           "Fable 5.1",
		"gpt-6-astra":                "GPT-6 Astra",
		"gpt-5.1-codex":              "GPT-5.1 Codex",
		"o3":                         "o3",
		"grok-4.7-build":             "Grok 4.7",
		"grok-code-fast-1":           "Grok Code Fast 1",
	} {
		if got := shortModel(id); got != want {
			t.Errorf("shortModel(%q) = %q, want %q", id, got, want)
		}
	}
}

// setHome 在测试期间换掉缓存的主目录。换之前、换回之前都等技能页的后台扫描读完它。
func setHome(t *testing.T, home string) {
	skillsWork.Wait()
	old := homeDir
	homeDir = home
	t.Cleanup(func() { skillsWork.Wait(); homeDir = old })
}

// 常驻进程不在时 socket 连不上，轮询据此才去拉起它。
func TestIsDialError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err := rpc.Call(ctx, filepath.Join(t.TempDir(), "possed.sock"), "project.list", nil, nil)
	if !isDialError(err) {
		t.Fatalf("missing socket: %v is not a dial error", err)
	}
	if isDialError(context.DeadlineExceeded) {
		t.Fatal("timeout counted as dial error")
	}
}

// 常驻进程没报装了哪些时全列；报了就只列这些，一个都没装时为空。
func TestAgentChoices(t *testing.T) {
	a := &app{}
	if got := a.agentChoices(); !slices.Equal(got, agent.FallbackAgents()) {
		t.Fatalf("unknown: %v", got)
	}
	a.daemon.Agents = []string{"codex"}
	if got := a.newAgentChoices(); !slices.Equal(got, []string{"", "codex"}) {
		t.Fatalf("codex only: %v", got)
	}
	a.daemon.Agents = []string{"zcode", "codex", "unknown"}
	if got := a.agentChoices(); !slices.Equal(got, []string{"codex"}) {
		t.Fatalf("mixed-version filter: %v", got)
	}
	if agentCanConfigureModel("zcode") {
		t.Fatal("retired agent should not allow model config")
	}
	a.daemon.Agents = []string{"zcode"}
	if got := a.agentChoices(); len(got) != 0 {
		t.Fatalf("only unsupported agents should be empty, not fallback: %v", got)
	}
	a.daemon.Agents = []string{}
	if got := a.agentChoices(); len(got) != 0 {
		t.Fatalf("none: %v", got)
	}

	// 默认顺序 antigravity 在第一位，且支持按设置自定义顺序重排并持久化
	a2 := &app{home: t.TempDir()}
	if got := a2.agentChoices(); len(got) == 0 || got[0] != "antigravity" {
		t.Fatalf("default agentChoices = %v, want antigravity first", got)
	}
	a2.daemon.Agents = []string{"antigravity", "claude", "codex", "grok", "opencode"}
	a2.setAgentOrder([]string{"codex", "antigravity", "claude", "grok", "opencode"})
	if got := a2.agentChoices(); !slices.Equal(got, []string{"codex", "antigravity", "claude", "grok", "opencode"}) {
		t.Fatalf("reordered agentChoices = %v", got)
	}
	if saved := agent.Order(a2.home); !slices.Equal(saved, []string{"codex", "antigravity", "claude", "grok", "opencode"}) {
		t.Fatalf("persisted agent.Order = %v", saved)
	}
}

// 引用变了要重读的 diff：HEAD、分支名会随 fetch 移动，提交哈希不会。
func TestDiffFixedRevs(t *testing.T) {
	h := "0123456789abcdef0123456789abcdef01234567"
	for _, c := range []struct {
		s    diffSpec
		want bool
	}{
		{diffSpec{oldRev: h + "^", newRev: h}, true},
		{diffSpec{oldRev: h + "~2", newRev: h}, true},
		{diffSpec{oldRev: "", newRev: h}, true},
		{diffSpec{oldRev: h}, true},
		{diffSpec{oldRev: "HEAD"}, false},
		{diffSpec{oldRev: "origin/main"}, false},
		{diffSpec{oldRev: h, newRev: "feature"}, false},
		{diffSpec{oldRev: "abc1234", newRev: h}, false},
	} {
		if got := c.s.fixedRevs(); got != c.want {
			t.Errorf("%+v fixedRevs = %v, want %v", c.s, got, c.want)
		}
	}
}

func TestVersionLabel(t *testing.T) {
	local := time.Local
	time.Local = time.FixedZone("CST", 8*3600)
	defer func() { time.Local = local }()
	for build, want := range map[string]string{
		"":                              "0.1.0",
		"663c0c7":                       "0.1.0（663c0c7）",
		"663c0c7 2026-10-18T05:18:04Z":  "0.1.0（663c0c7，10-18 13:18 构建）",
		"663c0c7+ 2026-10-18T05:18:04Z": "0.1.0（663c0c7，有未提交改动，10-18 13:18 构建）",
		" 2026-10-18T05:18:04Z":         "0.1.0（10-18 13:18 构建）",
	} {
		if got := versionLabel(locales.In("zh-Hans"), "0.1.0", build); got != want {
			t.Errorf("versionLabel(%q) = %q, want %q", build, got, want)
		}
	}
}

// 侧栏：任务的 worker 排在派发它的会话下面；派发方在等任务时状态是"等待任务"，自己在干别的时照常。
func TestSidebarTaskTree(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	var order []string
	for _, n := range a.navOrder {
		if n.ws == "w1" && n.term != "" {
			order = append(order, n.term)
		}
	}
	// t6 是 t1 派发的 worker，排在 t1 后面、t2 前面
	if i := slices.Index(order, "t1"); i < 0 || i+1 >= len(order) || order[i+1] != "t6" {
		t.Fatalf("sidebar order %v", order)
	}
	t1 := a.workspaces[0].Terminals[0]
	t1.AgentState = &agentState{Status: "working"}
	if got := a.sessionStatus(t1); got != "working" {
		t.Fatalf("working coordinator: %q", got)
	}
	t1.WaitingTasks = true
	if got := a.sessionStatus(t1); got != statusTasks {
		t.Fatalf("waiting coordinator: %q", got)
	}
	t1.WaitingTasks, t1.AgentState = false, &agentState{Status: "idle"}
	if got := a.sessionStatus(t1); got != statusTasks {
		t.Fatalf("idle coordinator with running tasks: %q", got)
	}

	// 正在看 t1 时再单击它的行，收起它的 worker：t6 不再列出，行尾写 +1；t6 等你处理时 t1 这一行显示待处理
	clickT1 := func() {
		t.Helper()
		r, ok := tt.Find("重写 posse 界面")
		if !ok || r.X > 300 {
			t.Fatalf("t1 row not found in the sidebar: %v %v", r, ok)
		}
		tt.ClickAt(r.Center())
		tt.Frame()
	}
	a.selected, a.activeTerm["w1"] = "w1", "t1"
	a.markDirty()
	tt.Frame()
	if _, ok := tt.Find("收起 1 个任务 worker"); ok {
		t.Fatal("the worker group should have no arrow button")
	}
	clickT1()
	terms := func() (out []string) {
		for _, n := range a.navOrder {
			if n.ws == "w1" && n.term != "" {
				out = append(out, n.term)
			}
		}
		return out
	}
	if got := terms(); slices.Contains(got, "t6") || !slices.Contains(got, "t1") {
		t.Fatalf("folded order %v", got)
	}
	if _, ok := tt.Find("+1"); !ok {
		t.Fatal("folded coordinator should show +1")
	}
	ws := &a.workspaces[0]
	t6 := slices.IndexFunc(ws.Terminals, func(x terminalInfo) bool { return x.ID == "t6" })
	ws.Terminals[t6].AgentState = &agentState{Status: "waiting"}
	tt.Frame()
	if r, ok := tt.Find("待处理"); !ok || r.X > 300 {
		t.Fatalf("folded coordinator should surface the worker's pending state: %v %v", r, ok)
	}
	// 收起时当前会话是 t6：t1 这一行算选中
	a.selected, a.activeTerm["w1"] = "w1", "t6"
	tt.Frame()
	if a.navCur < 0 || a.navOrder[a.navCur].term != "t1" {
		t.Fatalf("selection should land on the folded coordinator, got %+v", a.navOrder[a.navCur])
	}
	// 没在看 t1 时单击：切到 t1，顺便展开
	clickT1()
	if a.activeTerm["w1"] != "t1" {
		t.Fatalf("click should switch to t1, got %q", a.activeTerm["w1"])
	}
	if got := terms(); !slices.Contains(got, "t6") {
		t.Fatalf("expanded order %v", got)
	}
}

// 会话按钮收起成右边缘的把手，点把手展开；状态记进 ui.json。
func TestSessionButtonsFold(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	tt := newTester(a.build, 1200, 760)
	settle(tt)
	if _, ok := tt.Find("这个会话里生成和粘贴的图片"); !ok {
		t.Fatal("session buttons missing")
	}
	if err := tt.Click("收起会话按钮"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if !a.state.SessionButtonsHidden {
		t.Fatal("fold not saved")
	}
	if _, ok := tt.Find("这个会话里生成和粘贴的图片"); ok {
		t.Fatal("buttons still shown after folding")
	}
	if err := tt.Click("展开会话按钮"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if a.state.SessionButtonsHidden {
		t.Fatal("handle should unfold")
	}
	if _, ok := tt.Find("这个会话里生成和粘贴的图片"); !ok {
		t.Fatal("buttons missing after unfolding")
	}
}

// 收回尺寸失败时保留手机尺寸提示，不能把点击误当作目标已经完成调整；
// 同时校验状态胶囊紧贴终端左上角（不把按钮推到宽屏最右端）并在窄窗口下不溢出。
func TestPhoneSizedBar(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	a.workspaces[0].Terminals[0].PhoneSized = true
	a.selected, a.activeTerm["w1"] = "w1", a.workspaces[0].Terminals[0].ID
	tt := newTester(a.build, 1200, 760)
	settle(tt)
	msgRect, ok := tt.Find("手机正在看这个终端，按手机屏幕排版")
	if !ok {
		t.Fatalf("bar missing: %v", tt.Texts())
	}
	btnRect, ok := tt.Find("改回电脑尺寸")
	if !ok {
		t.Fatalf("reclaim button missing: %v", tt.Texts())
	}
	// 紧凑胶囊应让操作按钮紧邻提示文案右侧，不再拉远到窗口最右端
	if gap := btnRect.X - (msgRect.X + msgRect.W); gap < 0 || gap > 80 {
		t.Fatalf("reclaim button too far from notice text: gap=%.1f (msg=%+v btn=%+v)", gap, msgRect, btnRect)
	}
	tt.MoveTo(btnRect.Center())
	tt.Frame()
	if got := tt.Cursor(); got != style.CursorPointer {
		t.Fatalf("reclaim button cursor = %v, want CursorPointer", got)
	}
	if err := tt.Click("改回电脑尺寸"); err != nil {
		t.Fatal(err)
	}
	if a.err == "" {
		awaitHostUpdate(t, a)
	}
	settle(tt)
	if a.err == "" {
		t.Fatal("failed reclaim did not report an error")
	}
	if !a.workspaces[0].Terminals[0].PhoneSized || !tt.HasText("手机正在看这个终端，按手机屏幕排版") {
		t.Fatal("failed reclaim hid the phone size state")
	}
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		render := func(name string, dark bool, w, h int, setup func(*app)) {
			p := previewApp(t)
			offlineClient(t, p)
			p.selected, p.activeTerm["w1"] = "w1", p.workspaces[0].Terminals[0].ID
			setup(p)
			pt := newPreviewTesterSize(p, dark, w, h)
			settle(pt)
			savePNG(t, pt, name)
		}
		render("phone-sized-dark.png", true, 1280, 760, func(p *app) {
			p.workspaces[0].Terminals[0].PhoneSized = true
		})
		render("phone-sized-light.png", false, 1280, 760, func(p *app) {
			p.workspaces[0].Terminals[0].PhoneSized = true
		})
		render("phone-sized-narrow.png", true, 680, 760, func(p *app) {
			p.workspaces[0].Terminals[0].PhoneSized = true
		})
		render("phone-sized-comfortable.png", true, 1280, 760, func(p *app) {
			p.state.PaneDensity = paneDensityComfortable
			p.workspaces[0].Terminals[0].PhoneSized = true
		})
		render("missing-bar-dark.png", true, 1280, 760, func(p *app) {
			p.workspaces[0].Missing = true
		})
	}
}

func TestLaunchColumns(t *testing.T) {
	for _, tc := range []struct {
		n     int
		width float32
		want  int
	}{
		{5, 600, 5}, // 放得下就一行
		{5, 400, 3}, // 一行最多 3 个：分成 3+2
		{5, 300, 2}, // 一行最多 2 个：2+2+1
		{5, 50, 1},  // 比一格还窄也至少一列
		{4, 250, 2}, // 一行最多 2 个：2+2
	} {
		if got := launchColumns(tc.n, tc.width, 96); got != tc.want {
			t.Errorf("launchColumns(%d, %v) = %d, want %d", tc.n, tc.width, got, tc.want)
		}
	}
}
