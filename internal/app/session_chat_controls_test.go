package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
	if _, hasDetach := ttL.Find(m.ChatPermDetachAction()); hasDetach {
		t.Fatal("non-detachable locked session must not render detach button")
	}

	// 可脱离的只读定时任务终端：点开只读芯片应看到「解除只读并继续」，经二次确认后发出 detach=true, permission=ask。
	var detachCalls []rpc.SessionChatPermissionParams
	detachExtra := map[string]func(json.RawMessage) (any, error){
		"session.chat.permission": func(raw json.RawMessage) (any, error) {
			var p rpc.SessionChatPermissionParams
			_ = rpc.Decode(raw, &p)
			mu.Lock()
			detachCalls = append(detachCalls, p)
			mu.Unlock()
			return rpc.SessionChatPermissionResult{Terminal: p.Terminal, Permission: p.Permission, Restarted: true, Detached: true}, nil
		},
	}
	schedMeta := &rpc.SessionChatMeta{
		Agent:                "claude",
		SessionID:            "sid-sched-1",
		Permission:           agent.PermissionReadOnly,
		PermissionLocked:     true,
		PermissionLockReason: "schedule",
		CanDetachToWritable:  true,
		Bracketed:            true,
	}
	aD, cvD, _ := setupFooterControlsApp(t, "claude", agent.StatusIdle, schedMeta, detachExtra)
	ttD := newTester(func() {
		renderFooterForTest(aD, cvD)()
		aD.confirmDialog()
	}, 960, 720)
	settle(ttD)
	if err := ttD.Click(m.ChatPermTip(m.ChatPermReadOnly())); err != nil {
		t.Fatalf("click detachable readonly perm chip: %v", err)
	}
	settle(ttD)
	if err := ttD.Click(m.ChatPermDetachAction()); err != nil {
		t.Fatalf("click detach readonly button: %v (texts=%v)", err, ttD.Texts())
	}
	settle(ttD)
	if !ttD.HasText(m.ChatPermDetachConfirmTitle()) {
		t.Fatalf("expected detach confirm dialog, texts=%v", ttD.Texts())
	}
	if err := ttD.Click(m.ChatPermDetachAction()); err != nil {
		t.Fatalf("confirm detach readonly: %v (texts=%v)", err, ttD.Texts())
	}
	waitCard(t, aD, ttD, "detach session.chat.permission called", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(detachCalls) == 1 && detachCalls[0].Terminal == "t1" && detachCalls[0].Permission == agent.PermissionAsk && detachCalls[0].Detach
	})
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
				a.chatInlineWorkingRow(c, "t1", cv)
			})
		})
	}, 960, 480)
	settle(tt)

	if !tt.HasText(m.ChatTodoAllDone()) || !tt.HasText(m.ChatStatusProcessing()) {
		t.Fatalf("expected todo bar and inline working row visible, texts=%v", tt.Texts())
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

	// 2. 悬停在「正在处理」状态文案和左侧状态星号上，都不应弹出重复 Tooltip。
	workText := m.ChatStatusProcessing()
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

func TestChatInlineWorkingHidesUnderLiveStepGroupWithHandoff(t *testing.T) {
	a, cv, _ := setupFooterControlsApp(t, "antigravity", agent.StatusWorking, &rpc.SessionChatMeta{
		Agent:  "antigravity",
		Status: agent.StatusWorking,
	}, nil)
	cv.store.mu.Lock()
	cv.store.state.Messages = []history.ChatMessage{
		{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "核查一下"}}},
	}
	cv.store.mu.Unlock()
	m := locales.In("zh-Hans")

	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			c := ui.Current()
			a.sigs.cardViewSig().Get()
			rows := a.buildChatStoreRows("t1", cv, currentTheme(c), c.Locale())
			ui.Column().Style(style.Width(style.Fill), style.Padding(16), style.Gap(12)).Children(func() {
				for _, r := range rows {
					a.renderChatStoreRow("t1", cv, r)
				}
			})
		})
	}, 960, 480)
	settle(tt)

	// 1. 首条步骤尚未落盘时，展示行内「正在处理」。
	if !tt.HasText(m.ChatStatusProcessing()) {
		t.Fatalf("expected inline processing row before steps arrive, texts=%v", tt.Texts())
	}
	if !cv.workingHandoff.inlineVisible {
		t.Fatal("expected workingHandoff.inlineVisible = true while processing row is shown")
	}

	// 2. 首条思考步骤落盘：隐藏下方重复的「正在处理」行，并触发一次向「思考中」的过渡动画。
	cv.store.mu.Lock()
	cv.store.state.Messages = append(cv.store.state.Messages, history.ChatMessage{
		ID:   "a1",
		Role: "assistant",
		Blocks: []history.ChatBlock{
			{Type: "reasoning", Text: "正在分析调用链"},
		},
	})
	cv.store.state.AppendCount++
	cv.store.mu.Unlock()
	a.markCardViewDirty()
	tt.Frame()

	rows := a.buildChatStoreRows("t1", cv, &ui.Theme{}, "zh-Hans")
	for _, r := range rows {
		if r.kind == cardRowWorking {
			t.Fatalf("expected duplicate cardRowWorking hidden under live step group, rows=%+v", rows)
		}
	}
	if len(rows) == 0 || rows[len(rows)-1].kind != cardRowStepGroup || !rows[len(rows)-1].working {
		t.Fatalf("expected trailing live step group, rows=%+v", rows)
	}
	stepID := rows[len(rows)-1].id
	if cv.workingHandoff.groupID != stepID {
		t.Fatalf("workingHandoff.groupID = %q, want %q", cv.workingHandoff.groupID, stepID)
	}
	if !tt.HasText(m.ChatStepsThinking()) {
		t.Fatalf("expected thinking label visible during handoff, texts=%v", tt.Texts())
	}

	// 3. 过渡动画结束后，幽灵「正在处理」退场，同一步骤组再追加工具调用也不重播过渡。
	pass(tt, chatWorkingHandoffDur+60*time.Millisecond)
	settle(tt)
	if cv.workingHandoff.groupID != "" {
		t.Fatalf("expected workingHandoff cleared after settle, got %q", cv.workingHandoff.groupID)
	}
	if tt.HasText(m.ChatStatusProcessing()) {
		t.Fatalf("expected duplicate processing text gone after handoff, texts=%v", tt.Texts())
	}

	cv.store.mu.Lock()
	cv.store.state.Messages[1].Blocks = append(cv.store.state.Messages[1].Blocks,
		history.ChatBlock{Type: "tool-call", CallID: "c1", Name: "read_file", Input: json.RawMessage(`{"Path":"a.go"}`)},
		history.ChatBlock{Type: "tool-result", CallID: "c1", Output: "ok"},
	)
	cv.store.state.AppendCount++
	cv.store.mu.Unlock()
	a.markCardViewDirty()
	settle(tt)
	if cv.workingHandoff.groupID != "" {
		t.Fatalf("handoff should not replay for same step group %q", stepID)
	}

	// 4. 带有额外实时 StatusLine 时，由运行中步骤组表头经 chatLiveSig 原地展示而不重复加 cardRowWorking；
	//    但正在停止（stopping=true）时保留行内停止状态行不隐藏。
	cv.store.mu.Lock()
	cv.store.live.StatusLine = "正在运行 go test"
	cv.store.mu.Unlock()
	a.sigs.chatLiveSig().Set(a.sigs.chatLiveSig().Peek() + 1)
	settle(tt)
	rowsWithLive := a.buildChatStoreRows("t1", cv, &ui.Theme{}, "zh-Hans")
	if rowsWithLive[len(rowsWithLive)-1].kind != cardRowStepGroup {
		t.Fatalf("expected live StatusLine rendered inside step group without duplicate cardRowWorking, rows=%+v", rowsWithLive)
	}
	if !tt.HasText("· 正在运行 go test") {
		t.Fatalf("expected live StatusLine shown inside live step-head, texts=%v", tt.Texts())
	}
	cv.store.mu.Lock()
	cv.store.live.StatusLine = ""
	cv.store.mu.Unlock()
	a.sigs.chatLiveSig().Set(a.sigs.chatLiveSig().Peek() + 1)
	settle(tt)

	cv.comp.stopping = true
	rowsStopping := a.buildChatStoreRows("t1", cv, &ui.Theme{}, "zh-Hans")
	if rowsStopping[len(rowsStopping)-1].kind != cardRowWorking {
		t.Fatalf("expected cardRowWorking visible while stopping")
	}
	cv.comp.stopping = false

	// 5. 助手正文已输出且底部后台任务条正在展示运行中任务时，不再在回复下方叠一行重复「正在处理」；
	//    但隐藏后台任务条或用户发出新提问时恢复展示。
	cv.store.set(func(st *chatStoreState) {
		st.Messages = append(st.Messages, history.ChatMessage{
			ID:   "a2",
			Role: "assistant",
			Blocks: []history.ChatBlock{
				{Type: "text", Text: "ok internal/app/style.go"},
			},
		})
		st.Tasks = rpc.SessionChatTasksState{
			RunningCount: 1,
			Items: []rpc.SessionChatTask{
				{ID: "bg-sleep", Kind: "shell", Status: "running", Command: "sleep 25"},
			},
		}
	})
	rowsBG := a.buildChatStoreRows("t1", cv, &ui.Theme{}, "zh-Hans")
	if rowsBG[len(rowsBG)-1].kind == cardRowWorking {
		t.Fatalf("expected cardRowWorking hidden when assistant reply is at tail and tasks bar is visible, rows=%+v", rowsBG)
	}
	cv.bgTasksDismissedSig = chatTasksFingerprint(cv.store.State().Tasks)
	rowsDismissed := a.buildChatStoreRows("t1", cv, &ui.Theme{}, "zh-Hans")
	if rowsDismissed[len(rowsDismissed)-1].kind != cardRowWorking {
		t.Fatalf("expected cardRowWorking restored after dismissing tasks bar, rows=%+v", rowsDismissed)
	}
	cv.bgTasksDismissedSig = 0
	cv.store.set(func(st *chatStoreState) {
		st.Messages = append(st.Messages, history.ChatMessage{
			ID:   "u2",
			Role: "user",
			Blocks: []history.ChatBlock{
				{Type: "text", Text: "下一轮新问题"},
			},
		})
	})
	rowsNewTurn := a.buildChatStoreRows("t1", cv, &ui.Theme{}, "zh-Hans")
	if rowsNewTurn[len(rowsNewTurn)-1].kind != cardRowWorking {
		t.Fatalf("expected cardRowWorking visible for new user prompt even when background task is running, rows=%+v", rowsNewTurn)
	}
}

func TestChatTranscriptDedupsToolEchoOfUserPastedImage(t *testing.T) {
	st := &chatStoreState{
		Messages: []history.ChatMessage{
			{
				ID:   "u1",
				Role: "user",
				Blocks: []history.ChatBlock{
					{Type: "image-ref", Path: "/var/folders/l0/abc/T/posse-paste-3815200156.png"},
					{Type: "text", Text: "这里的上下文 icon 期望补细节"},
				},
			},
			{
				ID:   "a1",
				Role: "assistant",
				Blocks: []history.ChatBlock{
					{Type: "tool-call", CallID: "c1", Name: "read_file", Input: json.RawMessage(`{"Path":"/var/folders/l0/abc/T/posse-paste-3815200156.png"}`)},
					// 模拟 Antigravity 无 CallID 的 FIFO 配对 read_file，其结果媒体为 .tempmediaStorage 拷贝路径。
					{Type: "tool-call", Name: "read_file", Input: json.RawMessage(`{"Path":"/var/folders/l0/abc/T/posse-paste-3815200156.png"}`)},
					{Type: "tool-call", Name: "run_command", Input: json.RawMessage(`{"CommandLine":"capture-shot"}`)},
				},
			},
			{
				ID:   "t1",
				Role: "tool",
				Blocks: []history.ChatBlock{
					{Type: "tool-result", CallID: "c1", Output: "Showing binary file of type image/png"},
					// 同轮 read_file 回传 /private/var/... 规范化后与用户刚发的图一致，不应在步骤组下重复渲染。
					{Type: "image-ref", Path: "/private/var/folders/l0/abc/T/posse-paste-3815200156.png"},
				},
			},
			{
				ID:   "t2",
				Role: "tool",
				Blocks: []history.ChatBlock{
					{Type: "tool-result", Output: "Showing binary file of type image/png"},
					// Antigravity read_file 回传 .tempmediaStorage/media_<hash>.png 副本，路径不同但配对的 read_file 入参就是用户贴图，必须去重。
					{Type: "image-ref", Path: "/Users/demo/.gemini/antigravity-cli/brain/sess/.tempmediaStorage/media_66078eb25ac0e25c.png"},
				},
			},
			{
				ID:   "t3",
				Role: "tool",
				Blocks: []history.ChatBlock{
					{Type: "tool-result", Output: "captured"},
					// 非读取用户原图的工具生成/截取的新图必须照常保留。
					{Type: "image-ref", Path: "/tmp/generated-shot.png"},
				},
			},
		},
	}
	model := buildChatTranscriptModel(st, false)
	var toolImgEntries []chatFlatEntry
	for _, n := range model.Nodes {
		if !n.IsSteps && n.Entry.role != "user" && len(n.Entry.images) > 0 {
			toolImgEntries = append(toolImgEntries, n.Entry)
		}
	}
	if len(toolImgEntries) != 1 || len(toolImgEntries[0].images) != 1 || toolImgEntries[0].images[0] != "/tmp/generated-shot.png" {
		t.Fatalf("expected only non-duplicate tool image, got %+v", toolImgEntries)
	}
}

func TestChatContextGaugeIconRendersAcrossThresholds(t *testing.T) {
	a, _, _ := setupFooterControlsApp(t, "antigravity", agent.StatusIdle, nil, nil)
	tt := newTester(func() {
		a.runPending()
		a.reactive(func() {
			_, pal := curPalette()
			ui.Row().Style(style.Padding(12), style.Gap(8), style.Align(style.Center)).Children(func() {
				chatContextGaugeIcon(iconSize, 0, false, false, pal)
				chatContextGaugeIcon(iconSize, 0, true, false, pal)
				chatContextGaugeIcon(iconSize, 9, true, false, pal)
				chatContextGaugeIcon(iconSize, 50, true, true, pal)
				chatContextGaugeIcon(iconSize, 78, true, false, pal)
				chatContextGaugeIcon(iconSize, 95, true, false, pal)
				chatContextGaugeIcon(iconSize, 100, true, false, pal)
			})
		})
	}, 480, 120)
	settle(tt)
	if u := tt.Untracked(); len(u) != 0 {
		t.Fatalf("chatContextGaugeIcon triggered untracked reactive reads: %v", u)
	}
}

func TestChatTodoAutoHideAndTurnFooterArchive(t *testing.T) {
	prevLinger := chatTodoAllDoneLinger
	chatTodoAllDoneLinger = 60 * time.Millisecond
	t.Cleanup(func() { chatTodoAllDoneLinger = prevLinger })

	a, cv, _ := setupFooterControlsApp(t, "antigravity", agent.StatusWorking, &rpc.SessionChatMeta{
		Agent:  "antigravity",
		Status: agent.StatusWorking,
	}, nil)
	a.setCardMode("t1", true)
	m := locales.In("zh-Hans")

	steps1 := json.RawMessage(`{"steps":[{"title":"写单测","status":"done"},{"title":"跑验收","status":"in_progress"}]}`)
	steps2 := json.RawMessage(`{"steps":[{"title":"写单测","status":"done"},{"title":"跑验收","status":"done"}]}`)
	cv.store.set(func(st *chatStoreState) {
		st.Messages = []history.ChatMessage{
			{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "帮我完成发布前验收"}}},
			{ID: "a1", Role: "assistant", Blocks: []history.ChatBlock{
				{Type: "tool-call", CallID: "s1", Name: "update_steps", Input: steps1},
				{Type: "tool-call", CallID: "s2", Name: "update_steps", Input: steps2},
			}},
			{ID: "t1", Role: "tool", Blocks: []history.ChatBlock{
				{Type: "tool-result", CallID: "s1", Output: "OK"},
				{Type: "tool-result", CallID: "s2", Output: "OK"},
			}},
			{ID: "a2", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "已全部验收通过。"}}},
		}
		st.Todos = []history.TodoItem{
			{Content: "写单测", Status: "completed"},
			{Content: "跑验收", Status: "in_progress", ActiveForm: "正在跑验收"},
		}
	})

	tt := newTester(func() {
		a.bindWindowCtx(ui.Current())
		a.runPending()
		a.reactive(func() {
			c := ui.Current()
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				ui.Box().Style(style.Grow(1), style.MinHeight(0)).Children(func() {
					a.cardTranscriptList(c, "t1", cv)
				})
				a.chatTodoBar(c, "t1", cv)
			})
		})
	}, 960, 620)
	settle(tt)

	// 1. 进行中时，底部停靠条正常展示 1/2。
	if !tt.HasText("正在跑验收") || !tt.HasText("1/2") {
		t.Fatalf("expected active todo bar 1/2, texts=%v", tt.Texts())
	}

	// 2. 全部完成后先折成单行确认「全部任务已完成」，并在 linger 期间展开可暂停自动退场；收起后立即退场隐藏。
	cv.store.set(func(st *chatStoreState) {
		st.Todos = []history.TodoItem{
			{Content: "写单测", Status: "completed"},
			{Content: "跑验收", Status: "completed"},
		}
		st.Meta.Status = agent.StatusIdle
	})
	a.workspace(a.selected).Terminals[0].AgentState.Status = agent.StatusIdle
	a.markCardViewDirty()
	tt.Frame()
	if !tt.HasText(m.ChatTodoAllDone()) {
		t.Fatalf("expected all-done confirmation in bottom bar before linger expires, texts=%v", tt.Texts())
	}

	if err := tt.Click(m.ChatTodoAllDone()); err != nil {
		t.Fatalf("expand bottom todo bar during linger: %v", err)
	}
	settle(tt)
	if cv.todoCollapsed {
		t.Fatal("expected todo bar expanded when user clicked during linger")
	}
	pass(tt, chatTodoAllDoneLinger+50*time.Millisecond)
	settle(tt)
	if !cv.todoAutoHidePending || !tt.HasText(m.ChatTodoAllDone()) {
		t.Fatalf("expected expanded todo bar to stay open while reading: pending=%v texts=%v", cv.todoAutoHidePending, tt.Texts())
	}
	if err := tt.Click(m.ChatTodoAllDone()); err != nil {
		t.Fatalf("collapse bottom todo bar: %v", err)
	}
	pass(tt, 300*time.Millisecond)
	settle(tt)
	if tt.HasText(m.ChatTodoAllDone()) {
		t.Fatalf("expected bottom todo bar auto-hidden after collapsing, texts=%v", tt.Texts())
	}

	// 3. 退场后该轮尾注里保留 2/2 归档胶囊，随时点击可在对话流内原地展开查看清单。
	end, ok := cv.chatModel.TurnEnds["a2"]
	if !ok || len(end.Todos) != 2 || end.Todos[1].Status != "completed" {
		t.Fatalf("expected final turn todos archived on TurnEnds[a2], got ok=%v end=%+v", ok, end)
	}
	if err := tt.Click(m.ChatTodoProgress(2, 2)); err != nil {
		t.Fatalf("click turn footer archived todo pill: %v (texts=%v)", err, tt.Texts())
	}
	settle(tt)
	if !cv.todoOpen["a2"] || !tt.HasText("写单测") || !tt.HasText("跑验收") {
		t.Fatalf("archived turn todo card did not expand in transcript: todoOpen=%v texts=%v", cv.todoOpen, tt.Texts())
	}
	if shotDir := os.Getenv("POSSE_TODO_VERIFY_DIR"); shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "todo-card-expanded-light.png"))
		tt.SetDark(true)
		settle(tt)
		saveCardPNG(t, tt, filepath.Join(shotDir, "todo-card-expanded-dark.png"))
		tt.SetDark(false)
		settle(tt)
	}
	// 点击展开卡片的表头即可收起归档卡片。
	if err := tt.Click(m.ChatTodoTitle()); err != nil {
		t.Fatalf("collapse archived turn todo card via header: %v", err)
	}
	settle(tt)
	if cv.todoOpen["a2"] {
		t.Fatalf("clicking archived turn todo card header did not collapse it")
	}

	// 4. 新清单全部完成后不点开：超过 linger 时长自动触发平滑退场隐藏。
	cv.store.set(func(st *chatStoreState) {
		st.Todos = []history.TodoItem{{Content: "新步骤", Status: "in_progress", ActiveForm: "执行新步骤"}}
	})
	a.markCardViewDirty()
	settle(tt)
	if !tt.HasText("执行新步骤") {
		t.Fatalf("expected new active todo bar visible, texts=%v", tt.Texts())
	}
	cv.store.set(func(st *chatStoreState) {
		st.Todos = []history.TodoItem{{Content: "新步骤", Status: "completed"}}
	})
	a.markCardViewDirty()
	tt.Frame()
	if !tt.HasText(m.ChatTodoAllDone()) {
		t.Fatalf("expected all-done state before linger, texts=%v", tt.Texts())
	}
	pass(tt, chatTodoAllDoneLinger+300*time.Millisecond)
	settle(tt)
	if tt.HasText(m.ChatTodoAllDone()) {
		t.Fatalf("expected bottom todo bar auto-hidden after linger, texts=%v", tt.Texts())
	}

	// 5. 上一轮有未完成清单但进入新一轮用户提问时，旧轮次清单不再停靠在底部。
	cv.resetTodoState()
	cv.store.set(func(st *chatStoreState) {
		st.Messages = append(st.Messages, history.ChatMessage{
			ID: "u2", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "开始下一轮新问题"}},
		})
		st.Todos = []history.TodoItem{
			{Content: "旧步骤", Status: "in_progress", ActiveForm: "旧步骤进行中"},
		}
	})
	a.markCardViewDirty()
	settle(tt)
	if tt.HasText("旧步骤进行中") {
		t.Fatalf("stale todo from previous turn must not dock above composer on newer user turn, texts=%v", tt.Texts())
	}

	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "session_chat_overlays.go") || strings.Contains(loc, "session_card.go") {
			t.Fatalf("todo archive/auto-hide triggered untracked read: %s", loc)
		}
	}
}
