package mobile

import (
	"testing"
	"time"

	"posse/internal/agent"
)

// 输入框发来的多行或多字符文本在目标 Agent 开启括号粘贴时按一次粘贴送入：
// 既不让多行被第一个换行拆半，也避免单行多字符触发 Codex PasteBurst 把后续回车吞成换行；
// 单字符（如确认菜单的 y / 1）保留裸写；普通 shell/vim 单行保持原字节序列不变。
func TestPasteText(t *testing.T) {
	for _, c := range []struct {
		agent     string
		text      string
		bracketed bool
		want      string
	}{
		{"codex", "y", true, "y"},
		{"codex", "好", true, "好"},
		{"codex", "\x1b[A", true, "\x1b[A"},
		{"codex", "一行", true, "\x1b[200~一行\x1b[201~"},
		{"codex", "/status", true, "\x1b[200~/status\x1b[201~"},
		{"codex", "第一行\n第二行", true, "\x1b[200~第一行\n第二行\x1b[201~"},
		{"codex", "a\r\nb", true, "\x1b[200~a\r\nb\x1b[201~"},
		// 不能借文字里的结束标记提前结束粘贴
		{"codex", "a\n\x1b[201~rm -rf x\n", true, "\x1b[200~a\nrm -rf x\n\x1b[201~"},
		{"codex", "一行", false, "一行"},
		{"codex", "第一行\n第二行", false, "第一行\n第二行"},
		// 普通 shell / vim 单行保持原字节不变
		{"", "ls -la", true, "ls -la"},
		{"", ":wq", true, ":wq"},
		{"", "第一行\n第二行", true, "\x1b[200~第一行\n第二行\x1b[201~"},
	} {
		if got := string(agent.EncodeSendText(c.agent, c.text, c.bracketed)); got != c.want {
			t.Errorf("EncodeSendText(%q, %q, %v) = %q, want %q", c.agent, c.text, c.bracketed, got, c.want)
		}
	}
}

// 工作区名和桌面侧栏一样：项目目录是项目名，posse 建的 worktree 是工作区名，加进来的 worktree 是当前分支
func TestDisplayName(t *testing.T) {
	st := State{Projects: []Project{{ID: "p1", Name: "demo"}}}
	for _, c := range []struct {
		w    Workspace
		want string
	}{
		{Workspace{ProjectID: "p1", Kind: "main", Name: "main", Branch: "dev"}, "demo"},
		{Workspace{ProjectID: "p1", Kind: "worktree", Name: "login", Branch: "feat/login"}, "login"},
		{Workspace{ProjectID: "p1", Kind: "folder", Name: "实验", Branch: "dev"}, "实验"},
		{Workspace{ProjectID: "p1", Kind: "folder", Name: "demo", Branch: "fix", Attached: true, Shown: "fix"}, "fix"},
		{Workspace{ProjectID: "p1", Kind: "folder", Name: "demo", Branch: "1a2b3c4d", Attached: true}, "demo"},
	} {
		if got := displayName(st, c.w); got != c.want {
			t.Errorf("displayName(%+v) = %q, want %q", c.w, got, c.want)
		}
	}
}

func TestPosseStatus(t *testing.T) {
	cases := []struct {
		t    Terminal
		want string
	}{
		{Terminal{Running: true, Status: "starting"}, "starting"},
		{Terminal{Running: true, Status: "working"}, "working"},
		{Terminal{Running: true, Status: "idle"}, "idle"},
		{Terminal{Running: true, Status: "idle", Unread: true}, "unread"},
		// 等任务比没看要紧，和桌面一样
		{Terminal{Running: true, Status: "idle", Unread: true, Tasks: true}, "tasks"},
		{Terminal{Running: true, Status: "working", Tasks: true}, "tasks"},
		{Terminal{Lost: true}, "lost"},
		{Terminal{Status: "idle"}, ""},
		{Terminal{Running: true}, ""},
	}
	for _, c := range cases {
		if got := posseStatus(c.t); got != c.want {
			t.Errorf("posseStatus(%+v) = %q, want %q", c.t, got, c.want)
		}
	}
	// Orca 的 App 只看 state：等任务时照旧是 working
	row := agentRow(Terminal{Running: true, Status: "working", Tasks: true}, time.Now())
	if row["state"] != "working" || row["posseStatus"] != "tasks" {
		t.Fatalf("row = %v / %v", row["state"], row["posseStatus"])
	}
}

// 工作区全是还没恢复的终端时，手机也要知道去拉会话列表；在跑的个数照旧只数在跑的
func TestWorktreeRowCountsLost(t *testing.T) {
	w := Workspace{ID: "w", ProjectID: "p", Terminals: []Terminal{{ID: "a", Lost: true}, {ID: "b", Lost: true}}}
	row := worktreeRow(State{}, w, time.Now())
	if row["liveTerminalCount"] != 0 || row["posseTerminalCount"] != 2 {
		t.Fatalf("live = %v, posse = %v", row["liveTerminalCount"], row["posseTerminalCount"])
	}
}

// agent 退出回 shell 时标题保持不变，快照版本仍应递增以便手机去掉 launchAgent 并更新图标。
func TestSessionTabsVersionChangesWhenAgentExitsWithSameTitle(t *testing.T) {
	srv := &Server{tabs: map[string]*tabState{}}
	w := Workspace{ID: "w1", ProjectID: "p1", Terminals: []Terminal{
		{ID: "t1", Title: "Step 1 审查", Agent: "codex", Running: true},
	}}
	v1 := srv.sessionTabs(State{}, w)["snapshotVersion"].(int)
	w.Terminals[0].Agent = ""
	res := srv.sessionTabs(State{}, w)
	v2 := res["snapshotVersion"].(int)
	if v2 == v1 {
		t.Fatalf("snapshotVersion did not change on agent exit: v1=%d v2=%d", v1, v2)
	}
	tabs := res["tabs"].([]map[string]any)
	if tabs[0]["title"] != "Step 1 审查" || tabs[0]["launchAgent"] != nil {
		t.Fatalf("tab after exit = %+v", tabs[0])
	}
}

// 飞书来源标记随标签快照传给手机，状态切换时刷新快照版本。
func TestSessionTabsLarkFlagAndVersion(t *testing.T) {
	srv := &Server{tabs: map[string]*tabState{}}
	w := Workspace{ID: "w1", ProjectID: "p1", Terminals: []Terminal{
		{ID: "t1", Title: "群讨论", Agent: "antigravity", Running: true},
	}}
	res1 := srv.sessionTabs(State{}, w)
	v1 := res1["snapshotVersion"].(int)
	if res1["tabs"].([]map[string]any)[0]["lark"] != nil {
		t.Fatalf("plain tab should omit lark: %+v", res1["tabs"])
	}

	w.Terminals[0].Lark = true
	res2 := srv.sessionTabs(State{}, w)
	v2 := res2["snapshotVersion"].(int)
	if v2 == v1 {
		t.Fatalf("snapshotVersion did not change when lark flipped: v1=%d v2=%d", v1, v2)
	}
	if res2["tabs"].([]map[string]any)[0]["lark"] != true {
		t.Fatalf("lark tab missing lark=true: %+v", res2["tabs"])
	}
}

// 派发方终端 ID 随标签快照透出，派发关系建立或清除时递增快照版本。
func TestSessionTabsCoordinatorIdAndVersion(t *testing.T) {
	srv := &Server{tabs: map[string]*tabState{}}
	w := Workspace{ID: "w1", ProjectID: "p1", Terminals: []Terminal{
		{ID: "t1", Title: "主会话", Agent: "antigravity", Running: true},
		{ID: "t2", Title: "排查死锁", Agent: "claude", Running: true},
	}}
	res1 := srv.sessionTabs(State{}, w)
	v1 := res1["snapshotVersion"].(int)
	if res1["tabs"].([]map[string]any)[1]["coordinatorId"] != nil {
		t.Fatalf("plain tab should omit coordinatorId: %+v", res1["tabs"])
	}

	w.Terminals[1].Coordinator = "t1"
	res2 := srv.sessionTabs(State{}, w)
	v2 := res2["snapshotVersion"].(int)
	if v2 == v1 {
		t.Fatalf("snapshotVersion did not change when coordinatorId set: v1=%d v2=%d", v1, v2)
	}
	if res2["tabs"].([]map[string]any)[1]["coordinatorId"] != "t1" {
		t.Fatalf("worker tab missing coordinatorId=t1: %+v", res2["tabs"])
	}
}

// 机器人/讨论后台 worker 终端未固定时不进入手机端项目工作区计数与会话列表，固定后仍保留。
func TestDiscussionWorkerHiddenUnlessPinned(t *testing.T) {
	srv := &Server{tabs: map[string]*tabState{}}
	w := Workspace{ID: "w1", ProjectID: "p1", Terminals: []Terminal{
		{ID: "t_regular", Title: "普通会话", Agent: "claude", Running: true},
		{ID: "t_bot_bg", Title: "机器人后台", Agent: "codex", Running: true, DiscussionID: "d_1"},
		{ID: "t_bot_pin", Title: "已固定机器人", Agent: "codex", Running: true, DiscussionID: "d_2", Pinned: true},
	}}
	row := worktreeRow(State{}, w, time.Now())
	if row["liveTerminalCount"] != 2 || row["posseTerminalCount"] != 2 {
		t.Fatalf("counts = live:%v posse:%v, want 2/2", row["liveTerminalCount"], row["posseTerminalCount"])
	}
	res := srv.sessionTabs(State{}, w)
	tabs := res["tabs"].([]map[string]any)
	if len(tabs) != 2 {
		t.Fatalf("tabs len = %d, want 2: %+v", len(tabs), tabs)
	}
	for _, tab := range tabs {
		if tab["terminal"] == "t_bot_bg" {
			t.Fatalf("unpinned discussion worker leaked into sessionTabs: %+v", tabs)
		}
	}
}

// 运行前未报状态的续接会话透出 sessionId，未恢复(lost)会话走 lostSessionId 防旧版手机误判 eligible，
// 退回普通 shell 的终端不泄露旧 sessionId；customName 与 taskId 变更时递增快照版本。
func TestSessionTabsSessionIDCustomNameAndTaskID(t *testing.T) {
	srv := &Server{tabs: map[string]*tabState{}}
	w := Workspace{ID: "w1", ProjectID: "p1", Terminals: []Terminal{
		{ID: "t_live", Title: "Codex", Agent: "codex", Running: true, SessionID: "sid-live"},
		{ID: "t_lost", Title: "Lost Claude", Agent: "claude", Lost: true, SessionID: "sid-lost"},
		{ID: "t_shell", Title: "Exited Shell", Agent: "", Running: true, SessionID: "sid-stale"},
	}}
	res1 := srv.sessionTabs(State{}, w)
	v1 := res1["snapshotVersion"].(int)
	tabs1 := res1["tabs"].([]map[string]any)
	if tabs1[0]["sessionId"] != "sid-live" {
		t.Fatalf("live(no-status) tab missing sessionId: %+v", tabs1[0])
	}
	if tabs1[1]["lostSessionId"] != "sid-lost" || tabs1[1]["sessionId"] != nil {
		t.Fatalf("lost tab must emit lostSessionId only (got %+v)", tabs1[1])
	}
	if tabs1[2]["sessionId"] != nil || tabs1[2]["lostSessionId"] != nil {
		t.Fatalf("exited shell tab must not leak stale sessionId: %+v", tabs1[2])
	}
	if tabs1[0]["customName"] != nil || tabs1[0]["taskId"] != nil {
		t.Fatalf("expected customName/taskId omitted when empty: %+v", tabs1[0])
	}

	w.Terminals[0].CustomName = "My Tab"
	w.Terminals[0].Title = "My Tab"
	res2 := srv.sessionTabs(State{}, w)
	v2 := res2["snapshotVersion"].(int)
	if v2 == v1 {
		t.Fatalf("snapshotVersion did not change on customName set: v1=%d v2=%d", v1, v2)
	}
	if res2["tabs"].([]map[string]any)[0]["customName"] != "My Tab" {
		t.Fatalf("customName not emitted: %+v", res2["tabs"])
	}

	w.Terminals[0].TaskID = "k_12345"
	res3 := srv.sessionTabs(State{}, w)
	v3 := res3["snapshotVersion"].(int)
	if v3 == v2 {
		t.Fatalf("snapshotVersion did not change on taskId set: v2=%d v3=%d", v2, v3)
	}
	if res3["tabs"].([]map[string]any)[0]["taskId"] != "k_12345" {
		t.Fatalf("taskId not emitted: %+v", res3["tabs"])
	}

	w.Terminals[0].BotID = "bot_1"
	w.Terminals[0].ScheduleID = "sc_1"
	w.Terminals[0].TaskTitle = "[Schedule] Nightly"
	res4 := srv.sessionTabs(State{}, w)
	v4 := res4["snapshotVersion"].(int)
	if v4 == v3 {
		t.Fatalf("snapshotVersion did not change on botId/scheduleId/taskTitle set: v3=%d v4=%d", v3, v4)
	}
	tab4 := res4["tabs"].([]map[string]any)[0]
	if tab4["botId"] != "bot_1" || tab4["scheduleId"] != "sc_1" || tab4["taskTitle"] != "[Schedule] Nightly" {
		t.Fatalf("botId/scheduleId/taskTitle not emitted: %+v", tab4)
	}
}
