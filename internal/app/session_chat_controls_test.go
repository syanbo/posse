package app

import (
	"encoding/json"
	"sync"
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

func setupFooterControlsApp(t *testing.T, ag string, status string, meta *rpc.SessionChatMeta, extra map[string]func(json.RawMessage) (any, error)) (*app, *sessionCardView, *fakeM3ChatServer) {
	t.Helper()
	srv := &fakeM3ChatServer{extra: extra}
	cli := startFakeM3ChatDaemon(t, srv)
	a := previewApp(t)
	a.c = cli
	a.roles.loaded = true
	a.lark.loaded = true
	a.modelCatalogs = map[string]agent.ModelList{
		"claude": {
			Agent:        "claude",
			DefaultModel: "claude-sonnet-4-6",
			Models: []agent.ModelOption{
				{ID: "claude-opus-4-6", Label: "Opus 4.6", Description: "Most capable", Efforts: []string{"low", "medium", "high", "max"}},
				{ID: "claude-sonnet-4-6", Label: "Sonnet 4.6", Description: "Balanced", Efforts: []string{"low", "medium", "high"}},
			},
		},
		"codex": {
			Agent:        "codex",
			DefaultModel: "gpt-5.4",
			Models: []agent.ModelOption{
				{ID: "gpt-5.4", Label: "GPT-5.4", Efforts: []string{"low", "medium", "high", "xhigh"}},
				{ID: "gpt-5.3", Label: "GPT-5.3", Efforts: []string{"low", "medium", "high"}},
			},
		},
	}
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: ag, Running: true,
		AgentState: &agentState{Status: status, SessionID: "sid-1"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"

	a.cardViews = map[string]*sessionCardView{}
	store := newChatStore("t1", func() *client.Client { return cli })
	store.mu.Lock()
	store.state = chatStoreState{
		Phase:     chatPhaseReady,
		Agent:     ag,
		SessionID: "sid-1",
		Meta:      meta,
	}
	store.mu.Unlock()
	cv := &sessionCardView{termID: "t1", store: store}
	cv.initComposer("")
	a.cardViews["t1"] = cv
	return a, cv, srv
}

func renderFooterForTest(a *app, cv *sessionCardView) func() {
	return func() {
		a.runPending()
		a.reactive(func() {
			ui.Column().Children(func() {
				// 顶部留足空间，让 SideTop 浮层在 960×720 画布内完整展开不被顶边裁切。
				ui.Box().Style(style.Height(620))
				a.chatComposerFooterBar(ui.Current(), "t1", cv)
			})
		})
	}
}

func TestChatFooterModelAndEffortPickers(t *testing.T) {
	m := locales.In("zh-Hans")
	meta := &rpc.SessionChatMeta{
		Agent:      "claude",
		SessionID:  "sid-1",
		Model:      "claude-sonnet-4-6",
		Effort:     "medium",
		Permission: agent.PermissionAsk,
		Bracketed:  true,
	}
	a, cv, srv := setupFooterControlsApp(t, "claude", agent.StatusIdle, meta, nil)

	tt := newTester(renderFooterForTest(a, cv), 960, 720)
	settle(tt)

	// 1. 打开模型浮层、选中 Opus 4.6，必须发 /model claude-opus-4-6 并立即乐观显示 Opus 4.6
	if err := tt.Click("Sonnet 4.6"); err != nil {
		t.Fatalf("click model chip: %v (texts=%v)", err, tt.Texts())
	}
	settle(tt)
	if !tt.HasText("Opus 4.6") {
		t.Fatalf("expected Opus 4.6 inside model popover, texts=%v", tt.Texts())
	}
	if err := tt.Click("Opus 4.6"); err != nil {
		t.Fatalf("click Opus 4.6: %v", err)
	}
	waitCard(t, a, tt, "claude /model sent", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.sentReqs) == 1 && srv.sentReqs[0].Text == "/model claude-opus-4-6" && srv.sentReqs[0].Enter
	})
	settle(tt)
	if !tt.HasText("Opus 4.6") {
		t.Fatalf("expected optimistic label Opus 4.6, texts=%v", tt.Texts())
	}

	// 2. 打开思考深度浮层并选择高（high），必须发 /effort high
	effortChipLabel := m.ChatEffortSection() + ": " + m.LaunchEffortMedium()
	if err := tt.Click(effortChipLabel); err != nil {
		t.Fatalf("click effort chip %q: %v (texts=%v)", effortChipLabel, err, tt.Texts())
	}
	settle(tt)
	if err := tt.Click(m.LaunchEffortHigh()); err != nil {
		t.Fatalf("click effort high: %v (texts=%v)", err, tt.Texts())
	}
	waitCard(t, a, tt, "claude /effort sent", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.sentReqs) == 2 && srv.sentReqs[1].Text == "/effort high"
	})

	// 3. Codex 合并命令：切思考深度 xhigh 必须发 /model gpt-5.4 --reasoning=xhigh
	codexMeta := &rpc.SessionChatMeta{
		Agent:      "codex",
		SessionID:  "sid-1",
		Model:      "gpt-5.4",
		Effort:     "medium",
		Permission: agent.PermissionSkip,
		Bracketed:  true,
	}
	a2, cv2, srv2 := setupFooterControlsApp(t, "codex", agent.StatusIdle, codexMeta, nil)
	tt2 := newTester(renderFooterForTest(a2, cv2), 960, 720)
	settle(tt2)
	if err := tt2.Click(effortChipLabel); err != nil {
		t.Fatalf("click codex effort chip: %v (texts=%v)", err, tt2.Texts())
	}
	settle(tt2)
	if err := tt2.Click(m.LaunchEffortXHigh()); err != nil {
		t.Fatalf("click codex xhigh: %v (texts=%v)", err, tt2.Texts())
	}
	waitCard(t, a2, tt2, "codex combined /model --reasoning sent", func() bool {
		srv2.mu.Lock()
		defer srv2.mu.Unlock()
		return len(srv2.sentReqs) == 1 && srv2.sentReqs[0].Text == "/model gpt-5.4 --reasoning=xhigh"
	})
}

func TestChatFooterPermissionChipAndLockedState(t *testing.T) {
	m := locales.In("zh-Hans")
	var mu sync.Mutex
	var permCalls []rpc.SessionChatPermissionParams
	extra := map[string]func(json.RawMessage) (any, error){
		"session.chat.permission": func(raw json.RawMessage) (any, error) {
			var p rpc.SessionChatPermissionParams
			_ = rpc.Decode(raw, &p)
			mu.Lock()
			permCalls = append(permCalls, p)
			mu.Unlock()
			return rpc.SessionChatPermissionResult{Terminal: p.Terminal, Permission: p.Permission, Restarted: true}, nil
		},
	}
	meta := &rpc.SessionChatMeta{
		Agent:      "claude",
		SessionID:  "sid-1",
		Model:      "claude-opus-4-6",
		Permission: agent.PermissionAsk,
		Bracketed:  true,
	}
	a, cv, _ := setupFooterControlsApp(t, "claude", agent.StatusIdle, meta, extra)
	tt := newTester(renderFooterForTest(a, cv), 960, 720)
	settle(tt)

	permChipLabel := m.ChatPermTip(m.ChatPermAsk())
	if err := tt.Click(permChipLabel); err != nil {
		t.Fatalf("click perm chip %q: %v (texts=%v)", permChipLabel, err, tt.Texts())
	}
	settle(tt)
	if !tt.HasText(m.ChatPermSkipLong()) {
		t.Fatalf("expected permission popover with skip option, texts=%v", tt.Texts())
	}
	if err := tt.Click(m.ChatPermSkipLong()); err != nil {
		t.Fatalf("click perm skip: %v", err)
	}
	waitCard(t, a, tt, "session.chat.permission called", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(permCalls) == 1 && permCalls[0].Terminal == "t1" && permCalls[0].Permission == agent.PermissionSkip
	})

	// 托管锁定会话（机器人只读）不得展示可切换提权选项
	lockedMeta := &rpc.SessionChatMeta{
		Agent:                "claude",
		SessionID:            "sid-1",
		Model:                "claude-opus-4-6",
		Permission:           agent.PermissionReadOnly,
		PermissionLocked:     true,
		PermissionLockReason: "bot",
		Bracketed:            true,
	}
	aL, cvL, _ := setupFooterControlsApp(t, "claude", agent.StatusIdle, lockedMeta, extra)
	ttL := newTester(renderFooterForTest(aL, cvL), 960, 720)
	settle(ttL)
	if err := ttL.Click(m.ChatPermTip(m.ChatPermReadOnly())); err != nil {
		t.Fatalf("click locked perm chip: %v", err)
	}
	settle(ttL)
	if _, hasSkip := ttL.Find(m.ChatPermSkipLong()); hasSkip {
		t.Fatal("locked bot session must not render switchable permission options")
	}
	if !ttL.HasText(m.ChatPermLockedBot()) {
		t.Fatalf("expected locked bot explanation, texts=%v", ttL.Texts())
	}
}

func TestChatFooterContextPopoverBreakdownExpandAndCompact(t *testing.T) {
	m := locales.In("zh-Hans")
	pct := 62
	f42 := 42.1
	f66 := 6.6
	f165 := 16.5
	f217 := 21.7
	extra := map[string]func(json.RawMessage) (any, error){
		"session.chat.context": func(raw json.RawMessage) (any, error) {
			return rpc.SessionChatContextResult{
				Terminal:             "t1",
				Agent:                "claude",
				SessionID:            "sid-1",
				Known:                true,
				Detailed:             true,
				TotalTokens:          123100,
				MaxTokens:            200000,
				Percent:              &pct,
				AutoCompactEnabled:   true,
				AutoCompactThreshold: 166500,
				AutoCompactRemaining: 43400,
				Categories: []rpc.SessionChatContextCategory{
					{ID: "messages", Name: "Messages", Tokens: 84200, Percent: &f42, Kind: "used"},
					{ID: "system_tools", Name: "System tools", Tokens: 13200, Percent: &f66, Kind: "used"},
					{ID: "autocompact_buffer", Name: "Autocompact buffer", Tokens: 33000, Percent: &f165, Kind: "buffer"},
					{ID: "free_space", Name: "Free space", Tokens: 43400, Percent: &f217, Kind: "free"},
					{ID: "mcp_tools_deferred", Name: "MCP tools (deferred)", Tokens: 66600, Percent: nil, Kind: "deferred"},
				},
				Sections: []rpc.SessionChatContextSection{
					{
						ID: "mcp_tools", Name: "MCP tools", Count: 22, Tokens: 8700,
						Items: []rpc.SessionChatContextItem{{Name: "mcp__github__list_issues", Tokens: 4500}},
					},
					{
						ID: "skills", Name: "Skills", Count: 72, Tokens: 2000,
						Items: []rpc.SessionChatContextItem{{Name: "posse-verify", Tokens: 120}},
					},
				},
			}, nil
		},
	}
	meta := &rpc.SessionChatMeta{
		Agent:      "claude",
		SessionID:  "sid-1",
		Model:      "claude-opus-4-6",
		Permission: agent.PermissionAsk,
		Context:    &rpc.SessionChatContext{Known: true, Used: 123100, Window: 200000, Percent: &pct},
		Bracketed:  true,
	}
	a, cv, srv := setupFooterControlsApp(t, "claude", agent.StatusIdle, meta, extra)
	tt := newTester(renderFooterForTest(a, cv), 960, 720)
	settle(tt)

	ctxBtnLabel := m.ChatModelContextUsage("123.1K", "200K", 62)

	// 1. 点击上下文用量芯片打开浮层
	if err := tt.Click(ctxBtnLabel); err != nil {
		t.Fatalf("click chat-ctx-meter %q: %v (texts=%v)", ctxBtnLabel, err, tt.Texts())
	}
	waitCard(t, a, tt, "context breakdown loaded", func() bool {
		return tt.HasText("123.1K / 200K") && tt.HasText("42.1%")
	})
	if !tt.HasText("—") || !tt.HasText(m.ChatContextCatMCPTools()) || !tt.HasText(m.ChatContextCatSkills()) || !tt.HasText(m.ChatContextUntilCompact("43.4K")) {
		t.Fatalf("context popover missing expected breakdown elements, texts=%v", tt.Texts())
	}

	// 2. 点击折叠行展开 MCP tools 明细项，再点一次收起
	if tt.HasText("mcp__github__list_issues") {
		t.Fatal("mcp tool item should be collapsed initially")
	}
	if err := tt.Click(m.ChatContextCatMCPTools()); err != nil {
		t.Fatalf("click mcp_tools section: %v", err)
	}
	settle(tt)
	if !tt.HasText("mcp__github__list_issues") {
		t.Fatalf("expected expanded mcp tool item, texts=%v", tt.Texts())
	}
	if err := tt.Click(m.ChatContextCatMCPTools()); err != nil {
		t.Fatalf("collapse mcp_tools section: %v", err)
	}
	settle(tt)
	if tt.HasText("mcp__github__list_issues") {
		t.Fatal("expected mcp tool item to collapse again")
	}

	// 3. 点击「压缩会话」必须发送 /compact 并在响应返回后关闭浮层
	if err := tt.Click(m.ChatContextCompactSession()); err != nil {
		t.Fatalf("click compact session: %v", err)
	}
	waitCard(t, a, tt, "/compact sent and popover closed", func() bool {
		srv.mu.Lock()
		sent := len(srv.sentReqs) == 1 && srv.sentReqs[0].Text == "/compact" && srv.sentReqs[0].Enter
		srv.mu.Unlock()
		return sent && cv.comp.openPop == chatPopNone && !tt.HasText("42.1%")
	})

	// 4. 再次点击触发器打开后，再点一次触发器本身应收起（避免 OnPressOutside 与 OnClick 互相打架）
	if err := tt.Click(ctxBtnLabel); err != nil {
		t.Fatalf("reopen context popover: %v", err)
	}
	waitCard(t, a, tt, "context popover reopened", func() bool {
		return tt.HasText("42.1%")
	})
	if err := tt.Click(ctxBtnLabel); err != nil {
		t.Fatalf("toggle-close context popover via anchor: %v", err)
	}
	settle(tt)
	if tt.HasText("42.1%") || cv.comp.openPop != chatPopNone {
		t.Fatalf("clicking context chip while popover is open must close it cleanly (openPop=%v)", cv.comp.openPop)
	}

	// 5. 跨浮层单次点击切换：打开模型浮层后直接点上下文芯片，一次点击切换到上下文浮层
	if err := tt.Click("Opus 4.6"); err != nil {
		t.Fatalf("open model popover: %v", err)
	}
	settle(tt)
	if !tt.HasText(m.ChatSwitchModelInTerminal()) {
		t.Fatal("expected model popover open")
	}
	if err := tt.Click(ctxBtnLabel); err != nil {
		t.Fatalf("cross-switch to context popover: %v", err)
	}
	waitCard(t, a, tt, "cross-switched to context popover", func() bool {
		return tt.HasText("42.1%") && !tt.HasText(m.ChatSwitchModelInTerminal())
	})
}

func TestChatWorkingBarAndTodoNoRedundantTooltip(t *testing.T) {
	a, cv, _ := setupFooterControlsApp(t, "claude", agent.StatusWorking, &rpc.SessionChatMeta{
		Agent:      "claude",
		Model:      "claude-opus-4-6",
		Permission: agent.PermissionAsk,
	}, nil)
	const todoText = "定义模型切换与会话协议"
	cv.workTickSig = ui.NewSignal(int64(0))
	cv.store.mu.Lock()
	cv.store.state.Todos = []history.TodoItem{
		{Content: todoText, Status: "completed"},
	}
	cv.store.mu.Unlock()
	m := locales.In("zh-Hans")

	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			c := ui.Current()
			ui.Column().Style(style.Width(style.Fill), style.Padding(24), style.Gap(8)).Children(func() {
				a.chatTodoBar(c, "t1", cv)
				a.chatWorkingBar(c, "t1", cv)
			})
		})
	}, 960, 480)
	settle(tt)

	if !tt.HasText(m.ChatTodoAllDone()) || !tt.HasText(m.CardStatusWorking()) {
		t.Fatalf("expected todo bar and working bar visible, texts=%v", tt.Texts())
	}
	if err := tt.Click(m.ChatTodoAllDone()); err != nil {
		t.Fatalf("expand todo bar: %v", err)
	}
	settle(tt)
	if !tt.HasText(todoText) {
		t.Fatalf("expected expanded todo item %q visible, texts=%v", todoText, tt.Texts())
	}

	countText := func(want string) int {
		n := 0
		for _, s := range tt.Texts() {
			if s == want {
				n++
			}
		}
		return n
	}

	// 1. 悬停在任务列表条目正文与右侧空白处，不应弹出重复的白色 Tooltip。
	baseTodo := countText(todoText)
	rTodo, ok := tt.Find(todoText)
	if !ok {
		t.Fatalf("todo item not found in %v", tt.Texts())
	}
	tt.MoveTo(rTodo.Center())
	tt.Frame()
	pass(tt, 700*time.Millisecond)
	tt.Frame()
	if got := countText(todoText); got != baseTodo {
		t.Fatalf("hovering todo item spawned redundant tooltip: count=%d want=%d texts=%v", got, baseTodo, tt.Texts())
	}

	// 2. 悬停在「工作中」状态文案和左侧状态星号上，都不应弹出重复的「工作中」Tooltip。
	workText := m.CardStatusWorking()
	baseWork := countText(workText)
	rWork, ok := tt.Find(workText)
	if !ok {
		t.Fatalf("working text not found in %v", tt.Texts())
	}
	tt.MoveTo(rWork.Center())
	tt.Frame()
	pass(tt, 700*time.Millisecond)
	tt.Frame()
	if got := countText(workText); got != baseWork {
		t.Fatalf("hovering working text spawned redundant tooltip: count=%d want=%d texts=%v", got, baseWork, tt.Texts())
	}
	// 探测文案左侧的状态图标位置（statusGlyphElement 也不再附带 Tooltip）
	iconPt := rWork.Center()
	iconPt.X = rWork.X - 12
	tt.MoveTo(iconPt)
	tt.Frame()
	pass(tt, 700*time.Millisecond)
	tt.Frame()
	if got := countText(workText); got != baseWork {
		t.Fatalf("hovering working status icon spawned redundant tooltip: count=%d want=%d texts=%v", got, baseWork, tt.Texts())
	}
}

func TestChatLiveStepGroupDefaultsCollapsed(t *testing.T) {
	a, cv, _ := setupFooterControlsApp(t, "antigravity", agent.StatusWorking, &rpc.SessionChatMeta{
		Agent:  "antigravity",
		Status: agent.StatusWorking,
	}, nil)
	cv.store.mu.Lock()
	cv.store.state.Messages = []history.ChatMessage{
		{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "补齐真机截图"}}},
		{ID: "a1", Role: "assistant", Blocks: []history.ChatBlock{
			{Type: "tool-call", CallID: "c1", Name: "read_file", Input: json.RawMessage(`{"Path":"/tmp/secret_probe.go"}`)},
			{Type: "tool-result", CallID: "c1", Output: "ok"},
		}},
	}
	cv.store.mu.Unlock()
	st := cv.store.State()
	cv.chatModel = buildChatTranscriptModel(&st, true)
	var grp *chatStepGroup
	for _, n := range cv.chatModel.Nodes {
		if n.IsSteps {
			grp = n.Group
			break
		}
	}
	if grp == nil {
		t.Fatal("expected live step group")
	}

	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			a.sigs.cardViewSig().Get()
			a.renderChatStepGroup("t1", cv, grp, true, false)
		})
	}, 960, 480)
	settle(tt)

	// 运行中的步骤组默认保持收起，不自动展开工具调用明细行。
	if tt.HasText("/tmp/secret_probe.go") {
		t.Fatalf("live step group should default collapsed, texts=%v", tt.Texts())
	}
	// 用户手动点击摘要行后才展开明细。
	label := formatChatStepsSummary(locales.In("zh-Hans"), grp, true)
	if err := tt.Click(label); err != nil {
		t.Fatalf("click step summary %q: %v", label, err)
	}
	settle(tt)
	if !tt.HasText("/tmp/secret_probe.go") {
		t.Fatalf("expected expanded tool detail after click, texts=%v", tt.Texts())
	}
}

func TestFormatTokenUpperMillionPrecision(t *testing.T) {
	cases := []struct {
		in   int
		want string
	}{
		{999, "999"},
		{21_304, "21.3K"},
		{1_000_000, "1M"},
		{1_027_272, "1.03M"},
		{1_048_576, "1.05M"},
		{1_200_000, "1.2M"},
		{10_400_000, "10M"},
	}
	for _, tc := range cases {
		if got := formatTokenUpper(tc.in); got != tc.want {
			t.Fatalf("formatTokenUpper(%d) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
