package app

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/locales"
)

func newSkillRenameTestTerm(t *testing.T, _ <-chan struct{}) (*terminal.Terminal, *captureTermConn) {
	t.Helper()
	conn := &captureTermConn{done: make(chan struct{}), wrote: make(chan struct{}, 16)}
	light, dark := terminalThemes()
	tm, err := terminal.New(terminal.Options{
		Conn:      conn,
		Font:      terminal.Font{Family: termFontFamily, Size: defaultFontSize},
		Theme:     light,
		DarkTheme: dark,
	})
	if err != nil {
		close(conn.done)
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { tm.Close() })
	t.Cleanup(func() { close(conn.done) })
	tm.Feed([]byte("\x1b[?2004h"))
	return tm, conn
}

func waitConnContains(conn *captureTermConn, sub string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(conn.String(), sub) {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return strings.Contains(conn.String(), sub)
}

func TestSessionAndTermMenuSkillRenamePlacementAndGuards(t *testing.T) {
	m := locales.In("zh-Hans")

	// 校验各 Agent 与历史别名前缀拼接
	for ag, want := range map[string]string{
		"antigravity": "/posse-rename",
		"AGY":         "/posse-rename",
		"claude":      "/posse-rename",
		"grok":        "/posse-rename",
		"cursor":      "/posse-rename",
		"opencode":    "/posse-rename",
		"codex":       "$posse-rename",
		" Codex ":     "$posse-rename",
	} {
		if got := skillRenameCommand(ag); got != want {
			t.Fatalf("skillRenameCommand(%q) = %q, want %q", ag, got, want)
		}
	}

	menuLabels := func(term terminalInfo) []string {
		a := &app{
			workspaces: []workspace{{ID: "w1", Terminals: []terminalInfo{term}}},
		}
		a.indexWorkspaces()
		pm := newPopMenu(new(int), -1)
		a.sessionMenu(m, pm, term, nil)
		labels := make([]string, 0, len(pm.items))
		for _, it := range pm.items {
			labels = append(labels, it.label)
		}
		return labels
	}

	// 1. 运行中的 Antigravity / Claude / Grok / OpenCode 会话：紧跟在「重命名…」下方，文案为「使用 /posse-rename 重命名」
	for _, ag := range []string{"antigravity", "claude", "grok", "opencode"} {
		labels := menuLabels(terminalInfo{ID: "t1", WorkspaceID: "w1", Agent: ag, Running: true})
		renameIdx, skillIdx := -1, -1
		for i, lbl := range labels {
			if lbl == m.TabRename() {
				renameIdx = i
			}
			if lbl == "使用 /posse-rename 重命名" {
				skillIdx = i
			}
		}
		if renameIdx < 0 || skillIdx != renameIdx+1 {
			t.Fatalf("agent=%s labels=%v, want skill rename immediately after TabRename", ag, labels)
		}
	}

	// 2. Codex 会话使用 $posse-rename 前缀
	codexLabels := menuLabels(terminalInfo{ID: "t1", WorkspaceID: "w1", Agent: "codex", Running: true})
	foundCodex := false
	for i, lbl := range codexLabels {
		if lbl == "使用 $posse-rename 重命名" && i > 0 && codexLabels[i-1] == m.TabRename() {
			foundCodex = true
			break
		}
	}
	if !foundCodex {
		t.Fatalf("codex labels=%v, want '使用 $posse-rename 重命名' right after TabRename", codexLabels)
	}

	// 3. 普通 shell（含固定会话退出回 shell 仅留 ExitedAgent）、已退出、休眠、丢失会话不显示技能重命名项
	hiddenCases := []terminalInfo{
		{ID: "t-shell", WorkspaceID: "w1", Agent: "", Running: true},
		{ID: "t-pinned-shell", WorkspaceID: "w1", Agent: "", ExitedAgent: "claude", Pinned: true, Running: true},
		{ID: "t-exited", WorkspaceID: "w1", Agent: "claude", Running: false},
		{ID: "t-parked", WorkspaceID: "w1", Agent: "claude", Running: false, Parked: true},
		{ID: "t-lost", WorkspaceID: "w1", Agent: "claude", Running: true, Lost: true},
	}
	for _, tc := range hiddenCases {
		for _, lbl := range menuLabels(tc) {
			if strings.Contains(lbl, "posse-rename") {
				t.Fatalf("term=%+v should hide skill rename, got labels=%v", tc, menuLabels(tc))
			}
		}
	}

	// 4. 终端内容区右键菜单同样紧跟在「重命名…」下方，终端只读态与远端未持有控制权（viewer）均隐藏
	a := &app{
		workspaces: []workspace{{
			ID:        "w1",
			Terminals: []terminalInfo{{ID: "t1", WorkspaceID: "w1", Agent: "antigravity", Running: true}},
		}},
	}
	a.indexWorkspaces()
	tm, err := terminal.New(terminal.Options{})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { tm.Close() })
	tv := &termView{id: "t1", term: tm}

	snap := a.captureTermMenuState(tv, "t1")
	pm := newPopMenu(new(int), -1)
	a.termMenuWithState(m, pm, tv, snap)
	foundTerm := false
	for i, it := range pm.items {
		if it.label == "使用 /posse-rename 重命名" && i > 0 && pm.items[i-1].label == m.TabRename() {
			foundTerm = true
			break
		}
	}
	if !foundTerm {
		t.Fatalf("termMenuWithState missing skill rename right after TabRename: %+v", pm.items)
	}

	roSnap := snap
	roSnap.readOnly = true
	pmRO := newPopMenu(new(int), -1)
	a.termMenuWithState(m, pmRO, tv, roSnap)
	for _, it := range pmRO.items {
		if strings.Contains(it.label, "posse-rename") {
			t.Fatalf("readOnly termMenuWithState must hide skill rename: %+v", pmRO.items)
		}
	}

	// 5. 远端只读查看态（canWrite == false）：sessionMenu 与 termMenuWithState 均必须隐藏技能重命名项
	viewerApp, _ := requestTestApp(t, "remote-viewer")
	viewerApp.workspaces = []workspace{{
		ID:        "w1",
		Terminals: []terminalInfo{{ID: "t1", WorkspaceID: "w1", Agent: "claude", Running: true}},
	}}
	viewerApp.indexWorkspaces()
	pmViewerSess := newPopMenu(new(int), -1)
	viewerApp.sessionMenu(m, pmViewerSess, viewerApp.workspaces[0].Terminals[0], nil)
	for _, it := range pmViewerSess.items {
		if strings.Contains(it.label, "posse-rename") {
			t.Fatalf("remote viewer sessionMenu must hide skill rename: %+v", pmViewerSess.items)
		}
	}
	viewerSnap := viewerApp.captureTermMenuState(tv, "t1")
	pmViewerTerm := newPopMenu(new(int), -1)
	viewerApp.termMenuWithState(m, pmViewerTerm, tv, viewerSnap)
	for _, it := range pmViewerTerm.items {
		if strings.Contains(it.label, "posse-rename") {
			t.Fatalf("remote viewer termMenuWithState must hide skill rename: %+v", pmViewerTerm.items)
		}
	}
}

func TestSkillRenameSendsCommandAndEnterLiveBackgroundAndWaitingGuard(t *testing.T) {
	m := locales.In("zh-Hans")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })

	// 1. 当前已挂载的终端：直接通过 termView 粘贴 /posse-rename 并回车提交
	tm1, conn1 := newSkillRenameTestTerm(t, done)
	a := &app{
		selected: "w1",
		workspaces: []workspace{
			{ID: "w1", Terminals: []terminalInfo{{ID: "t1", WorkspaceID: "w1", Agent: "antigravity", Running: true}}},
			{ID: "w2", Terminals: []terminalInfo{{ID: "t2", WorkspaceID: "w2", Agent: "codex", Running: true}}},
		},
		activeTerm: map[string]string{"w1": "t1"},
	}
	a.indexWorkspaces()
	a.panes[0] = &termView{id: "t1", term: tm1, attached: time.Now()}

	pm1 := newPopMenu(new(int), -1)
	a.sessionMenu(m, pm1, a.workspaces[0].Terminals[0], nil)
	seq := 0
	for _, it := range pm1.items {
		if it.label == "使用 /posse-rename 重命名" {
			seq = it.seq
			break
		}
	}
	if seq == 0 {
		t.Fatal("skill rename item not found")
	}
	a.sessionMenu(m, newPopMenu(new(int), seq), a.workspaces[0].Terminals[0], nil)
	if !waitConnContains(conn1, "\x1b[200~/posse-rename\x1b[201~\r", time.Second) {
		t.Fatalf("live terminal bytes = %q, want bracketed /posse-rename followed by CR", conn1.String())
	}

	// 2. 侧栏其他工作区未挂载的 Codex 会话：切换过去、挂入独立的 pendingSkill（不覆盖已有 pendingWebPaste），挂载就绪后发 $posse-rename + CR
	a.pendingWebPaste = &pendingWebPaste{termID: "t-web", text: "keep-web-paste", created: time.Now()}
	a.renameWithSkill(m, a.workspaces[1].Terminals[0])
	if a.selected != "w2" || a.activeTerm["w2"] != "t2" {
		t.Fatalf("expected switch to w2/t2, got selected=%q active=%q", a.selected, a.activeTerm["w2"])
	}
	if a.pendingWebPaste == nil || a.pendingWebPaste.text != "keep-web-paste" {
		t.Fatalf("renameWithSkill clobbered pendingWebPaste: %+v", a.pendingWebPaste)
	}
	if a.pendingSkill == nil || a.pendingSkill.termID != "t2" || a.pendingSkill.cmd != "$posse-rename" {
		t.Fatalf("pendingSkill = %+v, want queued $posse-rename for t2", a.pendingSkill)
	}
	tm2, conn2 := newSkillRenameTestTerm(t, done)
	a.panes[0] = &termView{id: "t2", term: tm2, attached: time.Now()}
	a.flushPendingSkillRename()
	if a.pendingSkill != nil {
		t.Fatal("pendingSkill should be cleared after flush")
	}
	if !waitConnContains(conn2, "\x1b[200~$posse-rename\x1b[201~\r", time.Second) {
		t.Fatalf("background codex terminal bytes = %q, want bracketed $posse-rename followed by CR", conn2.String())
	}

	// 3. 同终端挂起项尚未冲刷时若直接命中已就绪视图重发，必须清理同终端 pendingSkill 防止双发拼接
	tm2b, conn2b := newSkillRenameTestTerm(t, done)
	a.panes[0] = &termView{id: "t2", term: tm2b, conn: nil, painted: true, attached: time.Now()}
	a.pendingSkill = &pendingSkillRename{
		request:  a.request(),
		messages: m,
		termID:   "t2",
		agent:    "codex",
		cmd:      "$posse-rename",
		created:  time.Now(),
	}
	a.renameWithSkill(m, a.workspaces[1].Terminals[0])
	if a.pendingSkill != nil {
		t.Fatalf("direct send must clear same-terminal pendingSkill, got %+v", a.pendingSkill)
	}
	a.flushPendingSkillRename()
	if !waitConnContains(conn2b, "\x1b[200~$posse-rename\x1b[201~\r", time.Second) {
		t.Fatalf("expected single $posse-rename delivery, got %q", conn2b.String())
	}
	if c := strings.Count(conn2b.String(), "$posse-rename"); c != 1 {
		t.Fatalf("expected $posse-rename delivered once, got count=%d raw=%q", c, conn2b.String())
	}

	// 4. 视图换代（viewGeneration 递增）与 closeTargetPreviews 必须丢弃旧 pendingSkill，不借用新身份
	tmGen, connGen := newSkillRenameTestTerm(t, done)
	a.panes[0] = nil
	a.renameWithSkill(m, a.workspaces[1].Terminals[0])
	if a.pendingSkill == nil {
		t.Fatal("expected pendingSkill queued")
	}
	a.viewGeneration.Add(1)
	a.panes[0] = &termView{id: "t2", term: tmGen, painted: true, attached: time.Now()}
	a.flushPendingSkillRename()
	if a.pendingSkill != nil {
		t.Fatal("stale-generation pendingSkill must be dropped")
	}
	if got := connGen.String(); got != "" {
		t.Fatalf("stale-generation pendingSkill must not write bytes, got %q", got)
	}
	a.panes[0] = nil
	a.renameWithSkill(m, a.workspaces[1].Terminals[0])
	a.closeTargetPreviews()
	if a.pendingSkill != nil || a.pendingWebPaste != nil {
		t.Fatalf("closeTargetPreviews must clear pendingSkill and pendingWebPaste: skill=%+v web=%+v", a.pendingSkill, a.pendingWebPaste)
	}

	// 5. 等待确认态（StatusWaiting）与菜单打开期间过期快照拦截
	waitingTerm := terminalInfo{
		ID:          "t1",
		WorkspaceID: "w1",
		Agent:       "claude",
		Running:     true,
		AgentState:  &agentState{Status: agent.StatusWaiting},
	}
	a.err = ""
	a.renameWithSkill(m, waitingTerm)
	if a.err == "" {
		t.Fatal("expected waiting guard error when agent is waiting for input")
	}
	if a.pendingSkill != nil {
		t.Fatalf("must not queue skill rename for waiting agent, got %+v", a.pendingSkill)
	}

	// 菜单打开瞬间捕获的是旧快照（StatusWorking），但点击瞬间实时状态已变为 StatusWaiting 或已跌落回普通 shell
	tmStale, connStale := newSkillRenameTestTerm(t, done)
	a.selected = "w1"
	a.panes[0] = &termView{id: "t1", term: tmStale, painted: true, attached: time.Now()}
	staleWorkingSnap := terminalInfo{
		ID:          "t1",
		WorkspaceID: "w1",
		Agent:       "claude",
		Running:     true,
		AgentState:  &agentState{Status: agent.StatusWorking},
	}
	a.workspaces[0].Terminals[0].AgentState = &agentState{Status: agent.StatusWaiting}
	a.err = ""
	a.renameWithSkill(m, staleWorkingSnap)
	if a.err == "" || connStale.String() != "" {
		t.Fatalf("stale snapshot with live StatusWaiting must block and set error: err=%q bytes=%q", a.err, connStale.String())
	}
	a.workspaces[0].Terminals[0].AgentState = nil
	a.workspaces[0].Terminals[0].Agent = "" // 已退出跌落回普通 shell
	a.err = ""
	a.renameWithSkill(m, staleWorkingSnap)
	if connStale.String() != "" || a.pendingSkill != nil {
		t.Fatalf("stale snapshot after agent dropped to shell must not send anything: bytes=%q pending=%+v", connStale.String(), a.pendingSkill)
	}
}

func TestSkillRenameInWindowAsyncEnterAndStateRaceGuards(t *testing.T) {
	m := locales.In("zh-Hans")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })

	// 1. ui.InWindow() == true 下：粘贴立即发出，120ms 前不发 CR，满 120ms 后发出 CR
	tm1, conn1 := newSkillRenameTestTerm(t, done)
	a := &app{
		selected: "w1",
		workspaces: []workspace{{
			ID:        "w1",
			Terminals: []terminalInfo{{ID: "t1", WorkspaceID: "w1", Agent: "claude", Running: true, RunGen: 1}},
		}},
		activeTerm: map[string]string{"w1": "t1"},
	}
	a.indexWorkspaces()
	a.panes[0] = &termView{id: "t1", term: tm1, runGen: 1, painted: true, attached: time.Now()}

	var trigger func()
	tt := newTester(func() {
		ui.Button("trigger-skill-rename").OnClick(func() {
			if trigger != nil {
				fn := trigger
				trigger = nil
				fn()
			}
		})
	}, 400, 300)
	tt.Frame()
	runInWindow := func(fn func()) {
		trigger = fn
		if err := tt.Click("trigger-skill-rename"); err != nil {
			t.Fatalf("click trigger: %v", err)
		}
	}
	runInWindow(func() {
		a.renameWithSkill(m, a.workspaces[0].Terminals[0])
	})
	if !waitConnContains(conn1, "\x1b[200~/posse-rename\x1b[201~", time.Second) {
		t.Fatalf("expected immediate paste in window, got %q", conn1.String())
	}
	// Claude 斜杠命令按策略需等待 300ms：140ms 时不得提前发送 CR，满 300ms 后再提交。
	tt.Advance(140 * time.Millisecond)
	tt.Frame()
	if strings.Contains(conn1.String(), "\r") {
		t.Fatalf("CR sent too early before claude 300ms slash delay elapsed: %q", conn1.String())
	}
	tt.Advance(180 * time.Millisecond)
	tt.Frame()
	if !waitConnContains(conn1, "\x1b[200~/posse-rename\x1b[201~\r", time.Second) {
		t.Fatalf("expected CR after claude 300ms timer fired, got %q", conn1.String())
	}

	// 2. 延迟窗口内 Agent 进入 StatusWaiting：到期不得补发 CR，并写入等待确认提示
	tmWait, connWait := newSkillRenameTestTerm(t, done)
	a.panes[0] = &termView{id: "t1", term: tmWait, runGen: 1, painted: true, attached: time.Now()}
	a.err = ""
	runInWindow(func() {
		a.renameWithSkill(m, a.workspaces[0].Terminals[0])
	})
	if !waitConnContains(connWait, "\x1b[200~/posse-rename\x1b[201~", time.Second) {
		t.Fatalf("expected initial paste, got %q", connWait.String())
	}
	tt.Advance(50 * time.Millisecond)
	a.workspaces[0].Terminals[0].AgentState = &agentState{Status: agent.StatusWaiting}
	tt.Advance(280 * time.Millisecond)
	tt.Frame()
	if strings.Contains(connWait.String(), "\r") {
		t.Fatalf("must not send CR after agent entered StatusWaiting during delay window: %q", connWait.String())
	}
	if a.err == "" {
		t.Fatal("expected waiting error notice when delayed enter was aborted due to StatusWaiting")
	}

	// 3. 延迟窗口内 Agent 退出跌落回普通 shell（Agent == ""）：到期绝不向 shell 补发 CR
	a.workspaces[0].Terminals[0].AgentState = nil
	a.workspaces[0].Terminals[0].Agent = "claude"
	tmShell, connShell := newSkillRenameTestTerm(t, done)
	a.panes[0] = &termView{id: "t1", term: tmShell, runGen: 1, painted: true, attached: time.Now()}
	runInWindow(func() {
		a.renameWithSkill(m, a.workspaces[0].Terminals[0])
	})
	if !waitConnContains(connShell, "\x1b[200~/posse-rename\x1b[201~", time.Second) {
		t.Fatalf("expected initial paste, got %q", connShell.String())
	}
	tt.Advance(50 * time.Millisecond)
	a.workspaces[0].Terminals[0].Agent = ""
	tt.Advance(280 * time.Millisecond)
	tt.Frame()
	if strings.Contains(connShell.String(), "\r") {
		t.Fatalf("must not send CR into shell after agent exited during delay window: %q", connShell.String())
	}

	// 4. pendingSkill 等待挂载期间目标终端变为 StatusWaiting 或退回普通 shell：flush 时取消且不发任何字节
	a.workspaces[0].Terminals[0].Agent = "codex"
	a.panes[0] = nil
	a.renameWithSkill(m, a.workspaces[0].Terminals[0])
	if a.pendingSkill == nil {
		t.Fatal("expected pendingSkill queued")
	}
	tmFlushWait, connFlushWait := newSkillRenameTestTerm(t, done)
	a.panes[0] = &termView{id: "t1", term: tmFlushWait, runGen: 1, painted: true, attached: time.Now()}
	a.workspaces[0].Terminals[0].AgentState = &agentState{Status: agent.StatusWaiting}
	a.err = ""
	a.flushPendingSkillRename()
	if a.pendingSkill != nil || connFlushWait.String() != "" || a.err == "" {
		t.Fatalf("pending flush into StatusWaiting must abort with error: pending=%+v bytes=%q err=%q", a.pendingSkill, connFlushWait.String(), a.err)
	}
}

func TestSkillRenameParkedPreviewSwitchAndDiscussionSubTab(t *testing.T) {
	m := locales.In("zh-Hans")
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })

	// 1. 同工作区正处于休眠会话预览（parkedPreview 覆盖主区导致 panes[0]==nil）时：
	// 触发技能重命名必须退出 parkedPreview 并切到目标活跃终端，随后挂载就绪可正常冲刷发送
	a := &app{
		selected: "w1",
		workspaces: []workspace{
			{
				ID: "w1",
				Terminals: []terminalInfo{
					{ID: "t1", WorkspaceID: "w1", Agent: "claude", Running: true},
					{ID: "t-parked", WorkspaceID: "w1", Agent: "claude", Pinned: true, Parked: true},
				},
			},
			{
				ID: "w2",
				Terminals: []terminalInfo{
					{ID: "t2", WorkspaceID: "w2", Agent: "codex", Running: true},
				},
			},
		},
		activeTerm: map[string]string{"w1": "t1"},
		parkedPreview: parkedPreviewView{
			wsID:   "w1",
			termID: "t-parked",
			detail: &historyDetail{Session: history.Session{ID: "s-parked", Agent: "claude", Title: "旧会话"}},
		},
	}
	a.indexWorkspaces()
	w1 := &a.workspaces[0]
	a.syncColumns(w1)
	if a.previewingParked(w1) == nil {
		t.Fatal("precondition: expected w1 in parked preview")
	}
	// 休眠预览覆盖单格时 paneIDs 会将第 0 格置空
	idsBefore := a.paneIDs(a.currentTerminal(w1))
	if pi := a.parkedPreviewCol(w1); pi >= 0 && pi < maxColumns {
		idsBefore[pi] = ""
	}
	if idsBefore[0] != "" {
		t.Fatalf("precondition: parked preview should blank pane 0, got %v", idsBefore)
	}
	a.renameWithSkill(m, w1.Terminals[0])
	if a.previewingParked(w1) != nil {
		t.Fatal("renameWithSkill in same workspace must clear blocking parkedPreview via openTerminal")
	}
	a.syncColumns(w1)
	idsAfter := a.paneIDs(a.currentTerminal(w1))
	if idsAfter[0] != "t1" {
		t.Fatalf("after renameWithSkill, pane 0 should mount t1, got %v", idsAfter)
	}
	if a.pendingSkill == nil || a.pendingSkill.termID != "t1" {
		t.Fatalf("expected pendingSkill queued for t1, got %+v", a.pendingSkill)
	}
	tm1, conn1 := newSkillRenameTestTerm(t, done)
	a.panes[0] = &termView{id: "t1", term: tm1, painted: true, attached: time.Now()}
	a.flushPendingSkillRename()
	if !waitConnContains(conn1, "\x1b[200~/posse-rename\x1b[201~\r", time.Second) {
		t.Fatalf("after clearing parkedPreview, terminal bytes = %q, want /posse-rename + CR", conn1.String())
	}

	// 2. 跨工作区切换时应主动失焦原工作区可见的原生 WebView
	fakeWV := &mygo.WebView{}
	a.files = map[string]*filesView{
		"w1": {
			wsID: "w1",
			docs: []*fileDoc{{
				fileDocument: &fileDocument{path: "web:1", started: true},
				web:          &webDoc{id: 1, url: "https://example.com", view: fakeWV},
			}},
		},
	}
	origBlur := blurWebView
	var blurred []*mygo.WebView
	blurWebView = func(wv *mygo.WebView) { blurred = append(blurred, wv) }
	t.Cleanup(func() { blurWebView = origBlur })

	a.panes[0] = nil
	a.renameWithSkill(m, a.workspaces[1].Terminals[0])
	if a.selected != "w2" || len(blurred) != 1 || blurred[0] != fakeWV {
		t.Fatalf("cross-workspace renameWithSkill must blur w1 WebView and switch to w2: selected=%q blurred=%d", a.selected, len(blurred))
	}
	a.pendingSkill = nil

	// 3. 机器人/讨论会话页内嵌后台 worker 终端子 Tab（isHiddenDiscWorker == true，位于 disc.termViews 而非 panes）：
	// 右键菜单触发技能重命名必须留在当前讨论会话页原地投递，不得跳回项目工作区或因 !isOpenTab 丢弃
	roomKey := "fp/d_bot"
	botWorker := terminalInfo{
		ID:           "t_bot_worker",
		WorkspaceID:  "w1",
		DiscussionID: roomKey,
		Agent:        "codex",
		Running:      true,
	}
	a.workspaces[0].Terminals = append(a.workspaces[0].Terminals, botWorker)
	a.indexWorkspaces()
	tmBot, connBot := newSkillRenameTestTerm(t, done)
	tvBot := &termView{id: botWorker.ID, term: tmBot, painted: true, attached: time.Now()}
	a.selected = discTabKey(roomKey)
	a.disc.termViews = map[string]*termView{botWorker.ID: tvBot}
	a.disc.tabStates = map[string]*discTabState{
		roomKey: {
			tabs:   []discSubTab{{key: discTermTabKey(botWorker.ID), termID: botWorker.ID, wsID: "w1"}},
			active: discTermTabKey(botWorker.ID),
		},
	}

	snap := a.captureTermMenuState(tvBot, botWorker.ID)
	pm := newPopMenu(new(int), -1)
	a.termMenuWithState(m, pm, tvBot, snap)
	seq := 0
	for _, it := range pm.items {
		if it.label == "使用 $posse-rename 重命名" {
			seq = it.seq
			break
		}
	}
	if seq == 0 {
		t.Fatalf("discussion sub-tab termMenuWithState missing skill rename: %+v", pm.items)
	}
	a.termMenuWithState(m, newPopMenu(new(int), seq), tvBot, snap)

	if a.selected != discTabKey(roomKey) {
		t.Fatalf("discussion sub-tab skill rename kicked user out of discussion page: selected=%q, want %q", a.selected, discTabKey(roomKey))
	}
	if a.disc.focusTermID != botWorker.ID {
		t.Fatalf("expected disc.focusTermID=%q, got %q", botWorker.ID, a.disc.focusTermID)
	}
	if !waitConnContains(connBot, "\x1b[200~$posse-rename\x1b[201~\r", time.Second) {
		t.Fatalf("discussion sub-tab worker bytes = %q, want bracketed $posse-rename + CR", connBot.String())
	}
}
