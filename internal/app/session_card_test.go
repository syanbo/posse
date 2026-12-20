package app

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func waitCard(t *testing.T, a *app, tt *ui.Tester, desc string, cond func() bool) {
	t.Helper()
	for range 80 {
		a.runPending()
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s (texts=%v)", desc, tt.Texts())
}

// TestSessionCardToggleShortcutAndButtonKeepsTermView 验证：
// 1. ⇧⌘J（含 termKey / AltScreen 与窗口快捷键）和顶栏按钮在 A 面 PTY ↔ B 面卡片流间切换；
// 2. 切换全程底层 termView 与 terminal.Terminal 不被销毁/重建；
// 3. cardMode 按 terminalID 独立记忆，切到其他标签再切回保留各自状态，且切换不推进全局 rev。
func TestSessionCardToggleShortcutAndButtonKeepsTermView(t *testing.T) {
	now := time.Now()
	sess := history.Session{
		Agent: "claude", ID: "sess-flip", Path: "/tmp/sess-flip.jsonl", Title: "双面翻转测试",
		Cwd: "/work/posse", UpdatedAt: now, Messages: 2,
	}
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			return map[string]any{
				"session": sess,
				"messages": []history.Message{
					{Seq: 0, Role: "user", Text: "帮我检查构建状态", At: now},
					{Seq: 1, Role: "assistant", Text: "构建全部通过。", At: now},
				},
			}, nil
		},
	})
	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{
			ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
			AgentState: &agentState{Status: agent.StatusIdle, SessionID: sess.ID},
		},
		{
			ID: "t2", WorkspaceID: w.ID, Agent: "codex", Title: "Codex", Running: true,
			AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-other"},
		},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	v1, _ := recTerminal(t, a)
	origView := v1
	origTerm := v1.term

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	// 初始为 A 面，a.panes[0] 为 origView
	if a.isCardMode("t1") {
		t.Fatal("expected A-side initially")
	}
	if a.panes[0] != origView || a.panes[0].term != origTerm {
		t.Fatal("initial termView mismatch")
	}
	beforeRev := a.sigs.ensure().Peek()

	// 1. 即使程序处于 AltScreen，termKey 收到 ⇧⌘J 也立即翻到 B 面且不推进全局 rev
	origTerm.Feed([]byte("\x1b[?1049h"))
	if !a.termKey(v1, "t1", ui.Cmd|ui.Shift, ui.KeyJ) {
		t.Fatal("termKey should consume ⇧⌘J")
	}
	waitCard(t, a, tt, "B-side loaded via termKey", func() bool {
		return a.isCardMode("t1") && tt.HasText("构建全部通过。")
	})
	if a.panes[0] != origView || a.panes[0].term != origTerm {
		t.Fatal("flipping to B-side destroyed or replaced termView")
	}
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("termKey flip to B-side bumped global rev: %d -> %d", beforeRev, got)
	}

	// 2. 在 B 面按窗口快捷键 ⇧⌘J 翻回 A 面，仍不销毁 termView 且恢复焦点标记
	beforeRev = a.sigs.ensure().Peek()
	tt.Key(ui.Cmd|ui.Shift, ui.KeyJ)
	settle(tt)
	if a.isCardMode("t1") {
		t.Fatal("⇧⌘J in B-side did not flip back to A-side")
	}
	if a.panes[0] != origView || a.panes[0].term != origTerm {
		t.Fatal("flipping back to A-side destroyed or replaced termView")
	}
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("window ⇧⌘J flip back bumped global rev: %d -> %d", beforeRev, got)
	}

	// 3. 点顶栏切换按钮翻到 B 面，再点 B 面顶栏「返回终端 ⇧⌘J」主按钮回到 A 面
	m := locales.In("zh-Hans")
	if err := tt.Click(a.withKey(m.CardFlipToCards(), "toggleCardView")); err != nil {
		t.Fatalf("click topbar flip button: %v (texts=%v)", err, tt.Texts())
	}
	waitCard(t, a, tt, "B-side loaded via topbar button", func() bool {
		return a.isCardMode("t1") && tt.HasText("帮我检查构建状态")
	})
	if a.panes[0] != origView || a.panes[0].term != origTerm {
		t.Fatal("topbar button flip replaced termView")
	}

	// 切到 t2 后，t1 的 B 面记忆仍保留，t2 默认仍在 A 面
	a.selectKey(w, "t2", true)
	a.markDirty()
	settle(tt)
	if a.isCardMode("t2") {
		t.Fatal("t2 should remain on A-side")
	}
	if !a.cardMode["t1"] {
		t.Fatal("t1 cardMode memory should survive tab switch")
	}

	// 切回 t1 自动恢复 B 面，再点「返回终端 ⇧⌘J」主按钮回到 A 面
	a.selectKey(w, "t1", true)
	a.markDirty()
	waitCard(t, a, tt, "t1 restored to B-side", func() bool {
		return tt.HasText("构建全部通过。")
	})
	if err := tt.Click(a.withKey(m.CardFlipToTerminal(), "toggleCardView")); err != nil {
		t.Fatalf("click back-to-terminal button: %v (texts=%v)", err, tt.Texts())
	}
	settle(tt)
	if a.isCardMode("t1") {
		t.Fatal("back-to-terminal button did not exit B-side")
	}
}

// TestSessionCardTranscriptFoldRefreshAndScroll 验证：
//  1. B 面渲染用户消息、默认折叠的思考与工具调用组、Markdown 正文与代码块；
//  2. 点击工具调用组展开/收起及切换「显示工具调用」仅推 cardViewSig，全局 rev 零增长；
//  3. 后台增量刷新到达新回复时保留用户展开态、复用已解析 Markdown 与同会话图片缓存、不重建外层窗口，
//     且用户手动上滚回看旧消息时保持阅读位置不跳底。
func TestSessionCardTranscriptFoldRefreshAndScroll(t *testing.T) {
	prevPoll := cardPollInterval
	cardPollInterval = 80 * time.Millisecond
	t.Cleanup(func() { cardPollInterval = prevPoll })

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "diagram.png"), historyImagePNG(t, 8, 6), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sess := history.Session{
		Agent: "claude", ID: "sess-live", Path: filepath.Join(root, "sess-live.jsonl"),
		Title: "实时卡片流", Cwd: root, UpdatedAt: now, Messages: 5,
	}

	var mu sync.Mutex
	msgs := []history.Message{
		{Seq: 0, Role: "user", Text: "请排查渲染问题", At: now},
		{Seq: 1, Role: "reasoning", Text: "先检查局部信号与滚动锚点", At: now},
		{Seq: 2, Role: "tool", Text: "grep -rn cardViewSig internal/app", At: now},
		{Seq: 3, Role: "tool", Text: "go test ./internal/app", At: now},
		{Seq: 4, Role: "assistant", Text: "已定位原因：\n\n```go\nfunc ok() bool { return true }\n```\n\n![示意图](diagram.png)", At: now},
	}
	for i := 5; i < 20; i++ {
		msgs = append(msgs, history.Message{
			Seq:  i,
			Role: "assistant",
			Text: "历史段落内容，用于撑高列表以便验证滚动位置不被后台刷新抢占。",
			At:   now,
		})
	}
	var calls atomic.Int32
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			calls.Add(1)
			mu.Lock()
			snap := append([]history.Message(nil), msgs...)
			s := sess
			s.Messages = len(snap)
			mu.Unlock()
			return map[string]any{
				"session":  s,
				"messages": snap,
			}, nil
		},
	})
	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = false
	started := now.Add(-12 * time.Second)
	w := &a.workspaces[0]
	w.Path = root
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		TurnStartedAt: &started,
		AgentState:    &agentState{Status: agent.StatusWorking, SessionID: sess.ID, TranscriptPath: sess.Path},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	a.setCardMode("t1", true)
	waitCard(t, a, tt, "initial B-side transcript", func() bool {
		cv := a.cardViews["t1"]
		return cv != nil && cv.detail != nil && len(cv.detail.Messages) == 20
	})
	cv := a.cardViews["t1"]
	m := locales.In("zh-Hans")

	// 顶部展示工作中状态与工具开关
	if !tt.HasText(m.CardStatusWorking()) {
		t.Fatalf("expected working status in header, texts=%v", tt.Texts())
	}

	// 滚到顶部，让用户提问、折叠工具调用组与代码块进入视野
	cv.scroll.ScrollTo(0, 0)
	settle(tt)
	waitCard(t, a, tt, "top messages visible", func() bool {
		return tt.HasText("请排查渲染问题") && tt.HasText(m.HistoryToolCalls(2)) && tt.HasText("func ok() bool { return true }")
	})
	if tt.HasText("grep -rn cardViewSig internal/app") {
		t.Fatal("tool run should be collapsed by default")
	}

	// 点击展开工具调用组：展开正常且全局 rev 零增长
	beforeRev := a.sigs.ensure().Peek()
	beforeCard := a.sigs.cardViewSig().Peek()
	if err := tt.Click(m.HistoryToolCalls(2)); err != nil {
		t.Fatalf("click tool fold button: %v", err)
	}
	settle(tt)
	if !cv.detail.opened[2] {
		t.Fatal("tool fold state should be opened")
	}
	if !tt.HasText("grep -rn cardViewSig internal/app") {
		t.Fatalf("expanded tool content missing, texts=%v", tt.Texts())
	}
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("clicking fold button bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.cardViewSig().Peek(); got <= beforeCard {
		t.Fatalf("clicking fold button did not bump cardViewSig: %d -> %d", beforeCard, got)
	}

	// 切换「显示工具调用」复选框同样仅推进局部 cardViewSig，不触发全局 rev 增长
	beforeRev = a.sigs.ensure().Peek()
	beforeCard = a.sigs.cardViewSig().Peek()
	if err := tt.Click(m.HistoryShowToolCalls()); err != nil {
		t.Fatalf("click show tool calls checkbox: %v", err)
	}
	settle(tt)
	if !cv.tools {
		t.Fatal("show tool calls checkbox did not enable tools")
	}
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("toggling show tool calls bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.cardViewSig().Peek(); got <= beforeCard {
		t.Fatalf("toggling show tool calls did not bump cardViewSig: %d -> %d", beforeCard, got)
	}
	// 恢复关闭工具全显，验证单独展开的组仍保持展开态
	if err := tt.Click(m.HistoryShowToolCalls()); err != nil {
		t.Fatalf("uncheck show tool calls checkbox: %v", err)
	}
	settle(tt)
	if cv.tools || !cv.detail.opened[2] {
		t.Fatalf("expected tools=false and opened[2]=true, got tools=%v opened=%v", cv.tools, cv.detail.opened[2])
	}

	// 等图片加载完成，记下滚动位置与解析缓存指针
	if cv.detail.imgs == nil {
		t.Fatal("expected markdown image loader on detail")
	}
	waitHistoryImage(t, cv.detail.imgs, "diagram.png")
	origImgs := cv.detail.imgs
	origBlocks := cv.detail.md[4]
	if len(origBlocks) == 0 {
		t.Fatal("expected parsed markdown blocks cached for seq 4")
	}
	// 用户手动停留在顶部附近（未贴底）
	cv.scroll.ScrollTo(0, 20)
	settle(tt)
	savedY := ui.Untrack(func() float32 { return cv.scroll.Y() })
	if cv.listEl == nil || cv.listEl.AtEnd() {
		t.Fatalf("expected user scrolled away from bottom, y=%v maxY=%v", savedY, ui.Untrack(func() float32 { return cv.scroll.MaxY() }))
	}

	// 后台新增一条助手消息，触发节流增量刷新
	beforeRev = a.sigs.ensure().Peek()
	beforeCard = a.sigs.cardViewSig().Peek()
	mu.Lock()
	msgs = append(msgs, history.Message{
		Seq:  20,
		Role: "assistant",
		Text: "最新增量回复：验证局部信号刷新。",
		At:   time.Now(),
	})
	mu.Unlock()
	tt.Advance(cardPollInterval + 20*time.Millisecond)
	waitCard(t, a, tt, "incremental message fetched", func() bool {
		return cv.detail != nil && len(cv.detail.Messages) == 21
	})
	settle(tt)

	// 验证：全局 rev 未变、cardViewSig 推进、折叠态保留、图片加载器与未变 Markdown 复用、阅读位置未被拉到底部
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("background transcript refresh bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.cardViewSig().Peek(); got <= beforeCard {
		t.Fatalf("background transcript refresh did not bump cardViewSig: %d -> %d", beforeCard, got)
	}
	if !cv.detail.opened[2] {
		t.Fatal("incremental refresh reset user's expanded tool fold state")
	}
	if cv.detail.imgs != origImgs {
		t.Fatal("incremental refresh on same session unnecessarily recreated image loader")
	}
	if len(cv.detail.md[4]) != len(origBlocks) {
		t.Fatal("incremental refresh dropped cached markdown blocks for unchanged message")
	}
	afterY := ui.Untrack(func() float32 { return cv.scroll.Y() })
	if afterY > savedY+40 {
		t.Fatalf("incremental refresh yanked scrolled-up user to bottom: before=%v after=%v", savedY, afterY)
	}
	if !tt.HasText(m.CardJumpLatest()) {
		t.Fatalf("expected floating jump-to-latest button while scrolled up, texts=%v", tt.Texts())
	}

	// 点击「回到底部」恢复贴底跟随并看到最新增量回复
	if err := tt.Click(m.CardJumpLatest()); err != nil {
		t.Fatalf("click jump-to-latest: %v", err)
	}
	waitCard(t, a, tt, "jumped to latest message", func() bool {
		return tt.HasText("最新增量回复：验证局部信号刷新。")
	})
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "session_card.go") {
			t.Fatalf("unexpected untracked signal read in session_card.go: %s", loc)
		}
	}
}

// TestSessionCardCleanupOnExitAndClose 验证退出 B 面、切主机与关闭终端时清理轮询定时器与图片缓存。
func TestSessionCardCleanupOnExitAndClose(t *testing.T) {
	prevPoll := cardPollInterval
	cardPollInterval = 100 * time.Millisecond
	t.Cleanup(func() { cardPollInterval = prevPoll })

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "shot.png"), historyImagePNG(t, 6, 4), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	sess := history.Session{
		Agent: "claude", ID: "sess-clean", Path: filepath.Join(root, "sess-clean.jsonl"),
		Cwd: root, UpdatedAt: now, Messages: 1,
	}
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			return map[string]any{
				"session":  sess,
				"messages": []history.Message{{Seq: 0, Role: "assistant", Text: "![shot](shot.png)", At: now}},
			}, nil
		},
	})
	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusWorking, SessionID: sess.ID},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	a.setCardMode("t1", true)
	waitCard(t, a, tt, "B-side loaded with image", func() bool {
		cv := a.cardViews["t1"]
		return cv != nil && cv.detail != nil && cv.detail.imgs != nil
	})
	if a.cardOpen.Load() != 1 {
		t.Fatalf("cardOpen = %d, want 1", a.cardOpen.Load())
	}
	if p, ok := a.statusParams().(map[string]any); !ok || p["history"] != true {
		t.Fatalf("statusParams while B-side visible = %#v, want history=true", a.statusParams())
	}
	cv := a.cardViews["t1"]
	if !cv.polling || cv.pollStop == nil {
		t.Fatal("expected active poll timer while B-side is visible")
	}
	imgs := cv.detail.imgs
	waitHistoryImage(t, imgs, "shot.png")

	// 1. 退出 B 面：停止轮询、释放图片与详情、cardOpen 归零
	a.setCardMode("t1", false)
	settle(tt)
	if a.cardOpen.Load() != 0 {
		t.Fatalf("cardOpen after exit = %d, want 0", a.cardOpen.Load())
	}
	if cv.polling || cv.pollStop != nil || cv.detail != nil {
		t.Fatalf("exit B-side leaked state: polling=%v pollStop=%v detail=%v", cv.polling, cv.pollStop != nil, cv.detail != nil)
	}
	if imgs.ctx.Err() == nil {
		t.Fatal("exit B-side did not close image cache loader")
	}

	// 2. 重新打开 B 面后模拟终端关闭（apply 移除该终端）：彻底清理 cardMode 与 cardViews
	a.setCardMode("t1", true)
	waitCard(t, a, tt, "B-side reopened", func() bool {
		return a.cardViews["t1"] != nil && a.cardViews["t1"].detail != nil
	})
	imgs2 := a.cardViews["t1"].detail.imgs
	a.apply(a.projects, []workspace{{ID: w.ID, ProjectID: w.ProjectID, Name: w.Name, Path: w.Path, Kind: w.Kind}})
	settle(tt)
	if a.cardMode["t1"] || a.cardViews["t1"] != nil {
		t.Fatalf("closed terminal left card state behind: mode=%v view=%v", a.cardMode["t1"], a.cardViews["t1"] != nil)
	}
	if imgs2 != nil && imgs2.ctx.Err() == nil {
		t.Fatal("closed terminal did not close image cache loader")
	}
	if a.cardOpen.Load() != 0 {
		t.Fatalf("cardOpen after terminal close = %d, want 0", a.cardOpen.Load())
	}
}

// TestSessionCardQuickSendAndWaitingBanner 验证：
// 1. waiting 审批态展示等待提示条与「切回终端处理」按钮，点击后立即回到 A 面；
// 2. 底部快捷输入栏发送追问经 PTY 通道粘贴并提交回车，清空草稿且不销毁 termView。
func TestSessionCardQuickSendAndWaitingBanner(t *testing.T) {
	prevDelay := cardSubmitEnterDelay
	cardSubmitEnterDelay = 0
	t.Cleanup(func() { cardSubmitEnterDelay = prevDelay })

	now := time.Now()
	sess := history.Session{Agent: "claude", ID: "sess-send", Path: "/tmp/sess-send.jsonl", UpdatedAt: now, Messages: 1}
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			return map[string]any{
				"session":  sess,
				"messages": []history.Message{{Seq: 0, Role: "assistant", Text: "请确认是否执行迁移", At: now}},
			}, nil
		},
	})
	a := previewApp(t)
	a.c = c
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusWaiting, Message: "Allow Bash(go test ./...)?", SessionID: sess.ID},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	v1, conn := recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	a.setCardMode("t1", true)
	m := locales.In("zh-Hans")
	waitCard(t, a, tt, "waiting banner visible", func() bool {
		return tt.HasText("Allow Bash(go test ./...)?") && tt.HasText(m.CardHandleInTerminal())
	})

	// 通过底部快捷输入框续发追问：经现有 PTY 通道投递文本与回车
	cv := a.cardViews["t1"]
	cv.draftSig.Set("继续跑完整测试")
	cv.draft = "继续跑完整测试"
	tt.Frame()
	if err := tt.Click(m.CardSend()); err != nil {
		t.Fatalf("click send button: %v (texts=%v)", err, tt.Texts())
	}
	settle(tt)
	var received strings.Builder
	deadline := time.After(2 * time.Second)
	for !strings.Contains(received.String(), "\r") {
		select {
		case b := <-conn.in:
			received.Write(b)
		case <-deadline:
			t.Fatalf("timed out waiting for PTY send, got %q", received.String())
		}
	}
	if !strings.Contains(received.String(), "继续跑完整测试") || !strings.HasSuffix(received.String(), "\r") {
		t.Fatalf("unexpected PTY payload: %q", received.String())
	}
	if cv.draft != "" || cv.draftSig.Peek() != "" {
		t.Fatalf("draft not cleared after send: %q / %q", cv.draft, cv.draftSig.Peek())
	}
	if a.panes[0] != v1 {
		t.Fatal("quick send replaced termView")
	}

	// 点击「切回终端处理」立即翻回 A 面 PTY
	if err := tt.Click(m.CardHandleInTerminal()); err != nil {
		t.Fatalf("click handle-in-terminal: %v", err)
	}
	settle(tt)
	if a.isCardMode("t1") {
		t.Fatal("handle-in-terminal did not return to A-side")
	}
}

// TestSessionCardEmptyAndShellDegradation 验证边界降级：
// 1. 纯 shell 终端（Agent == ""）无法进入卡片视图，顶栏按钮禁用，⇧⌘J 保持 A 面；
// 2. 尚无 SessionID 的 Agent 终端进入 B 面后展示等待首轮对话提示，后续产生 SessionID 时自动同步出卡片流；
// 3. 远端场景通过 history.show RPC 拉取，不直读远端本地路径。
func TestSessionCardEmptyAndShellDegradation(t *testing.T) {
	prevPoll := cardPollInterval
	cardPollInterval = 80 * time.Millisecond
	t.Cleanup(func() { cardPollInterval = prevPoll })

	now := time.Now()
	var ready atomic.Bool
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			if !ready.Load() {
				return nil, rpc.Errorf(rpc.CodeNotFound, "session not found")
			}
			return map[string]any{
				"session":  history.Session{Agent: "codex", ID: "sess-first", Path: "/remote/sess-first.jsonl", UpdatedAt: now, Messages: 1},
				"messages": []history.Message{{Seq: 0, Role: "assistant", Text: "首轮回复已同步", At: now}},
			}, nil
		},
	})
	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{ID: "sh1", WorkspaceID: w.ID, Agent: "", Title: "zsh", Running: true},
		{ID: "ag1", WorkspaceID: w.ID, Agent: "codex", Title: "Codex", Running: true, AgentState: &agentState{Status: agent.StatusIdle}},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "sh1"
	vSh, _ := recTerminal(t, a)
	vSh.id = "sh1"

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	// 1. 纯 shell 终端：按 ⇧⌘J 不进入 B 面，顶栏禁用提示可见
	m := locales.In("zh-Hans")
	if _, ok := tt.Find(m.CardFlipShellDisabled()); !ok {
		t.Fatalf("expected disabled shell flip button, texts=%v", tt.Texts())
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyJ)
	settle(tt)
	if a.isCardMode("sh1") {
		t.Fatal("plain shell terminal must not enter card mode")
	}

	// 2. 切到尚无 SessionID 的 Agent 终端，按 ⇧⌘J 进入 B 面展示等待首轮对话提示
	a.selectKey(w, "ag1", true)
	vAg, _ := recTerminal(t, a)
	vAg.id = "ag1"
	a.markDirty()
	settle(tt)

	tt.Key(ui.Cmd|ui.Shift, ui.KeyJ)
	waitCard(t, a, tt, "waiting first turn empty state", func() bool {
		return a.isCardMode("ag1") && tt.HasText(m.CardWaitingSessionTitle())
	})

	// 3. 当 Agent 首轮对话产生 SessionID 后，B 面自动同步出结构化卡片流
	ready.Store(true)
	w.Terminals[1].AgentState = &agentState{Status: agent.StatusWorking, SessionID: "sess-first", TranscriptPath: "/remote/sess-first.jsonl"}
	a.markDirty()
	tt.Advance(cardPollInterval + 20*time.Millisecond)
	waitCard(t, a, tt, "first turn card synced", func() bool {
		return tt.HasText("首轮回复已同步")
	})

	// 返回终端毫无阻碍
	tt.Key(ui.Cmd|ui.Shift, ui.KeyJ)
	settle(tt)
	if a.isCardMode("ag1") {
		t.Fatal("failed to flip back to terminal from agent session")
	}
}

// TestSessionCardRemoteHostRPC 验证远端 SSH 主机复用 history.show RPC 拉取卡片流，
// 不直读远端路径，且在切换主机（closeTargetPreviews）时停止轮询并释放图片缓存。
func TestSessionCardRemoteHostRPC(t *testing.T) {
	a, f := requestTestApp(t, "host")
	a.loaded = true
	a.roles.loaded = true
	a.lark.loaded = true
	a.activeTerm = map[string]string{}
	a.sectionsOpen = map[string]*bool{}
	a.lastStatus = map[string]string{}
	a.fontSize = defaultFontSize
	a.editorSize = defaultEditorFontSize
	now := time.Now()
	remotePath := "/remote/only/nonexistent/session.jsonl"
	sess := history.Session{
		Agent: "codex", ID: "remote-sess-1", Path: remotePath, Cwd: "/remote/only/project",
		Title: "远端会话卡片", UpdatedAt: now, Messages: 1,
	}
	var rpcCalls atomic.Int32
	f.mu.Lock()
	f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
		if p.Method == "history.show" {
			rpcCalls.Add(1)
			return historyDetail{
				Session:  sess,
				Messages: []history.Message{{Seq: 0, Role: "assistant", Text: "来自远端主机的卡片内容", At: now}},
			}, nil
		}
		return nil, nil
	}
	f.mu.Unlock()

	a.projects = []project{{ID: "p1", Name: "Remote"}}
	a.workspaces = []workspace{{
		ID: "w1", ProjectID: "p1", Name: "main", Kind: "main", Path: "/remote/only/project",
		Terminals: []terminalInfo{{
			ID: "rt1", WorkspaceID: "w1", Agent: "codex", Title: "Codex", Running: true,
			AgentState: &agentState{Status: agent.StatusIdle, SessionID: sess.ID, TranscriptPath: remotePath},
		}},
	}}
	a.indexWorkspaces()
	a.selected = "w1"
	a.activeTerm["w1"] = "rt1"
	v, _ := recTerminal(t, a)
	v.id = "rt1"

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	a.setCardMode("rt1", true)
	waitCard(t, a, tt, "remote card stream loaded via RPC", func() bool {
		return rpcCalls.Load() >= 1 && tt.HasText("来自远端主机的卡片内容")
	})

	// 切换主机调用 closeTargetPreviews：停止轮询并清理详情缓存
	cv := a.cardViews["rt1"]
	a.closeTargetPreviews()
	if cv.detail != nil {
		t.Fatalf("closeTargetPreviews did not release remote card detail: detail=%v", cv.detail != nil)
	}
	if cv.mounted != 1 {
		t.Fatalf("closeTargetPreviews clobbered mounted count: got %d, want 1", cv.mounted)
	}
}

// TestSessionCardRealConnHandshakeUnlocksComposer 回归验证 P0-1：
// 真实 *client.Conn（实现 stateConn）下将 t1 翻到 B 面后切去 t2 再切回 t1（无 terminal.View 触发 Resize），
// 应立即触发握手并在完成后自动解除底部输入框只读态且成功投递追问与回车。
func TestSessionCardRealConnHandshakeUnlocksComposer(t *testing.T) {
	prevHandshake := cardHandshakePollInterval
	prevDelay := cardSubmitEnterDelay
	cardHandshakePollInterval = 20 * time.Millisecond
	cardSubmitEnterDelay = 20 * time.Millisecond
	t.Cleanup(func() {
		cardHandshakePollInterval = prevHandshake
		cardSubmitEnterDelay = prevDelay
	})

	a, f := requestTestApp(t, "local")
	takeRequestTestControl(t, a)
	a.loaded = true
	a.roles.loaded = true
	a.lark.loaded = true
	a.activeTerm = map[string]string{}
	a.sectionsOpen = map[string]*bool{}
	a.lastStatus = map[string]string{}
	a.fontSize = defaultFontSize
	a.editorSize = defaultEditorFontSize

	now := time.Now()
	sess := history.Session{Agent: "claude", ID: "sess-real-conn", Path: "/tmp/real-conn.jsonl", UpdatedAt: now, Messages: 1}
	inputCh := make(chan string, 16)
	var attachCount atomic.Int32
	wsDir := t.TempDir()
	wsList := []workspace{{
		ID: "w1", ProjectID: "p1", Name: "main", Kind: "main", Path: wsDir,
		Terminals: []terminalInfo{
			{ID: "t1", WorkspaceID: "w1", Agent: "claude", Title: "Claude", Running: true, AgentState: &agentState{Status: agent.StatusIdle, SessionID: sess.ID}},
			{ID: "t2", WorkspaceID: "w1", Agent: "codex", Title: "Codex", Running: true, AgentState: &agentState{Status: agent.StatusIdle, SessionID: "s2"}},
		},
	}}
	projList := []project{{ID: "p1", Name: "Posse", Path: wsDir}}

	f.mu.Lock()
	f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
		switch p.Method {
		case "history.show":
			return historyDetail{
				Session:  sess,
				Messages: []history.Message{{Seq: 0, Role: "assistant", Text: "真实连接握手验证", At: now}},
			}, nil
		case "project.list":
			return projList, nil
		case "workspace.list":
			return wsList, nil
		}
		return nil, nil
	}
	f.attach = func(ctx context.Context, raw json.RawMessage, conn net.Conn, reader *bufio.Reader) error {
		attachCount.Add(1)
		rpc.WriteResult(conn, map[string]any{"cols": 100, "rows": 32, "readOnly": false})
		if err := rpc.WriteFrame(conn, rpc.FrameSnapshot, []byte("ready\r\n")); err != nil {
			return err
		}
		for {
			kind, payload, err := rpc.ReadFrame(reader)
			if err != nil {
				return err
			}
			if kind == rpc.FrameInput {
				inputCh <- string(payload)
			}
		}
	}
	f.mu.Unlock()

	a.projects = projList
	a.workspaces = wsList
	a.indexWorkspaces()
	a.selected = "w1"
	a.activeTerm["w1"] = "t1"

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	// 1. t1 翻到 B 面
	a.setCardMode("t1", true)
	waitCard(t, a, tt, "t1 B-side initial load", func() bool { return tt.HasText("真实连接握手验证") })

	// 2. 切到 t2（t1 断开连接），再切回 t1（此时 t1 处于 B 面，新建真实 client.Conn，无 terminal.View 挂载）
	a.selectKey(&a.workspaces[0], "t2", true)
	a.markDirty()
	settle(tt)
	beforeAttach := attachCount.Load()
	a.selectKey(&a.workspaces[0], "t1", true)
	a.markDirty()

	// 应在远小于 1s 内主动握手完成，自动解锁只读态并支持底部发送
	start := time.Now()
	waitCard(t, a, tt, "real client.Conn unlocked on B-side", func() bool {
		tt.Advance(25 * time.Millisecond)
		tv := a.paneViewByTermID("t1")
		return attachCount.Load() > beforeAttach && tv != nil && tv.term != nil && !tv.term.ReadOnly() && tt.HasText("真实连接握手验证")
	})
	if elapsed := time.Since(start); elapsed >= 900*time.Millisecond {
		t.Fatalf("B-side handshake waited too long (%v), expected immediate Resize(0,0) kick", elapsed)
	}
	m := locales.In("zh-Hans")
	if tt.HasText(m.CardInputReadOnly()) {
		t.Fatal("B-side composer stayed in read-only placeholder after handshake completed")
	}
	cv := a.cardViews["t1"]
	cv.draftSig.Set("验证切回后发送")
	cv.draft = "验证切回后发送"
	tt.Frame()
	if err := tt.Click(m.CardSend()); err != nil {
		t.Fatalf("click send after returning to B-side: %v", err)
	}
	var got strings.Builder
	deadline := time.After(2 * time.Second)
	for !strings.Contains(got.String(), "\r") {
		tt.Advance(25 * time.Millisecond)
		select {
		case chunk := <-inputCh:
			got.WriteString(chunk)
		case <-deadline:
			t.Fatalf("timeout waiting for FrameInput after returning to B-side, got %q", got.String())
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
	if !strings.Contains(got.String(), "验证切回后发送") || !strings.HasSuffix(got.String(), "\r") {
		t.Fatalf("unexpected PTY FrameInput: %q", got.String())
	}
}

// TestSessionCardFoldClickWorksAfterIncrementalRefresh 回归验证 P0-2 与 P2-10：
// 1. 首次拉取未点过折叠条 -> 后台增量刷新新增消息 -> 点击旧思考/工具折叠条仍能正常展开与收起；
// 2. 同一终端内切换为全新 SessionID（如 /clear）时自动清空旧折叠态。
func TestSessionCardFoldClickWorksAfterIncrementalRefresh(t *testing.T) {
	prevPoll := cardPollInterval
	cardPollInterval = 60 * time.Millisecond
	t.Cleanup(func() { cardPollInterval = prevPoll })

	now := time.Now()
	var mu sync.Mutex
	curSess := history.Session{Agent: "claude", ID: "sess-a", Path: "/tmp/sess-a.jsonl", UpdatedAt: now}
	msgs := []history.Message{
		{Seq: 0, Role: "user", Text: "第一轮提问", At: now},
		{Seq: 1, Role: "reasoning", Text: "第一轮内部思考内容", At: now},
		{Seq: 2, Role: "tool", Text: "ls -la internal/app", At: now},
		{Seq: 3, Role: "tool", Text: "cat go.mod", At: now},
		{Seq: 4, Role: "assistant", Text: "第一轮回答完毕。", At: now},
	}
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			mu.Lock()
			s := curSess
			snap := append([]history.Message(nil), msgs...)
			s.Messages = len(snap)
			mu.Unlock()
			return map[string]any{"session": s, "messages": snap}, nil
		},
	})

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusWorking, SessionID: "sess-a", TranscriptPath: "/tmp/sess-a.jsonl"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	a.setCardMode("t1", true)
	waitCard(t, a, tt, "initial transcript", func() bool { return tt.HasText("第一轮回答完毕。") })
	cv := a.cardViews["t1"]
	origDetailPtr := cv.detail

	// 先触发一次后台增量消息刷新（此前从未点击过任何折叠条）
	mu.Lock()
	msgs = append(msgs, history.Message{Seq: 5, Role: "assistant", Text: "增量补充段落。", At: time.Now()})
	mu.Unlock()
	tt.Advance(cardPollInterval + 20*time.Millisecond)
	waitCard(t, a, tt, "incremental append applied", func() bool { return tt.HasText("增量补充段落。") })
	if cv.detail != origDetailPtr {
		t.Fatal("incremental refresh replaced *historyDetail pointer instead of updating in place")
	}

	// 现在点击此前已挂载的旧工具调用折叠条与思考折叠条，验证均可正常展开与收起
	m := locales.In("zh-Hans")
	if err := tt.Click(m.HistoryToolCalls(2)); err != nil {
		t.Fatalf("click old tool fold after refresh: %v", err)
	}
	waitCard(t, a, tt, "tool run expanded after refresh", func() bool {
		return cv.detail.opened[2] && tt.HasText("ls -la internal/app")
	})
	if err := tt.Click(m.HistoryRoleReasoning()); err != nil {
		t.Fatalf("click old reasoning fold after refresh: %v", err)
	}
	waitCard(t, a, tt, "reasoning expanded after refresh", func() bool {
		return cv.detail.opened[1] && tt.HasText("第一轮内部思考内容")
	})

	// 再追加一条增量消息后点击收起工具组
	mu.Lock()
	msgs = append(msgs, history.Message{Seq: 6, Role: "assistant", Text: "二次增量。", At: time.Now()})
	mu.Unlock()
	tt.Advance(cardPollInterval + 20*time.Millisecond)
	waitCard(t, a, tt, "second incremental append", func() bool { return tt.HasText("二次增量。") })
	if err := tt.Click(m.HistoryToolCalls(2)); err != nil {
		t.Fatalf("collapse tool fold after second refresh: %v", err)
	}
	waitCard(t, a, tt, "tool run collapsed again", func() bool {
		return !cv.detail.opened[2] && !tt.HasText("ls -la internal/app")
	})

	// 同终端切到全新会话（模拟 /clear）：旧折叠态应清空，不误展开新会话同 Seq 组
	mu.Lock()
	curSess = history.Session{Agent: "claude", ID: "sess-b", Path: "/tmp/sess-b.jsonl", UpdatedAt: time.Now()}
	msgs = []history.Message{
		{Seq: 0, Role: "user", Text: "全新对话", At: time.Now()},
		{Seq: 1, Role: "reasoning", Text: "新会话思考不应继承展开态", At: time.Now()},
		{Seq: 2, Role: "assistant", Text: "新会话首条回复", At: time.Now()},
	}
	mu.Unlock()
	w.Terminals[0].AgentState = &agentState{Status: agent.StatusWorking, SessionID: "sess-b", TranscriptPath: "/tmp/sess-b.jsonl"}
	a.markDirty()
	tt.Advance(cardPollInterval + 20*time.Millisecond)
	waitCard(t, a, tt, "switched to new session", func() bool { return tt.HasText("新会话首条回复") })
	if cv.detail.opened[1] || tt.HasText("新会话思考不应继承展开态") {
		t.Fatal("cross-session switch leaked previous session's opened fold state")
	}
}

// TestSessionCardGenerationChangeTransientErrorAndSelfHeal 回归验证 P1-3 与 P1-4：
// 1. 首次拉取在途发生 viewGeneration 换代时不卡死 loading；
// 2. keepView 瞬时报错时不提前推进 historyGen，下一轮询自动补拉；
// 3. B 面保持挂载时触发 closeTargetPreviews（如远端接管控制）后能自动自愈重载。
func TestSessionCardGenerationChangeTransientErrorAndSelfHeal(t *testing.T) {
	prevPoll := cardPollInterval
	cardPollInterval = 60 * time.Millisecond
	t.Cleanup(func() { cardPollInterval = prevPoll })

	now := time.Now()
	sess := history.Session{Agent: "claude", ID: "sess-heal", Path: "/tmp/heal.jsonl", UpdatedAt: now}
	gate := make(chan struct{})
	var stage atomic.Int32 // 0=阻塞等待换代, 1=返回首条, 2=瞬时失败, 3=返回第二条
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			switch stage.Load() {
			case 0:
				select {
				case <-gate:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return map[string]any{"session": sess, "messages": []history.Message{{Seq: 0, Role: "assistant", Text: "过期请求结果", At: now}}}, nil
			case 1:
				return map[string]any{"session": sess, "messages": []history.Message{{Seq: 0, Role: "assistant", Text: "第一版内容", At: now}}}, nil
			case 2:
				return nil, rpc.Errorf(rpc.CodeInternal, "temporary failure")
			default:
				return map[string]any{"session": sess, "messages": []history.Message{
					{Seq: 0, Role: "assistant", Text: "第一版内容", At: now},
					{Seq: 1, Role: "assistant", Text: "重试补拉成功", At: now},
				}}, nil
			}
		},
	})
	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusIdle, SessionID: sess.ID},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	// 1. 首次加载在途发生 viewGeneration 换代：放行后 cv.loading 必须复位而非卡死转圈
	a.setCardMode("t1", true)
	tt.Frame()
	cv := a.cardViews["t1"]
	if !cv.loading {
		t.Fatal("expected initial fetch in flight")
	}
	a.viewGeneration.Add(1)
	close(gate)
	waitCard(t, a, tt, "loading cleared after generation bump", func() bool { return !cv.loading })

	// 2. 正常加载第一版内容，随后 HistoryGen 递增且首次 keepView RPC 瞬时失败 -> 下次轮询应自动补拉
	stage.Store(1)
	a.daemon.HistoryGen = 10
	a.markDirty()
	waitCard(t, a, tt, "first version loaded", func() bool { return tt.HasText("第一版内容") })

	stage.Store(2)
	a.daemon.HistoryGen = 11
	a.markDirty()
	waitCard(t, a, tt, "transient failure finished", func() bool { return cv.cancel == nil })
	if cv.historyGen == 11 {
		t.Fatal("failed keepView RPC must not advance cv.historyGen")
	}
	stage.Store(3)
	tt.Advance(cardPollInterval + 20*time.Millisecond)
	waitCard(t, a, tt, "retried and fetched second version", func() bool { return tt.HasText("重试补拉成功") })

	// 3. 在屏挂载状态下触发 closeTargetPreviews（模拟远端接管控制）：自动自愈重拉恢复卡片流
	a.closeTargetPreviews()
	if cv.mounted != 1 {
		t.Fatalf("expected cv.mounted=1 after closeTargetPreviews, got %d", cv.mounted)
	}
	tt.Advance(cardPollInterval + 20*time.Millisecond)
	waitCard(t, a, tt, "self-healed after closeTargetPreviews", func() bool { return tt.HasText("重试补拉成功") })
}

// TestSessionCardDelayedEnterSurvivesTabSwitchAndCancelsOnClose 回归验证 P1-5：
// 发送追问后 120ms 内切去别的标签仍完整发出提交回车 \r；若终端被关闭则取消而不发回车。
func TestSessionCardDelayedEnterSurvivesTabSwitchAndCancelsOnClose(t *testing.T) {
	prevDelay := cardSubmitEnterDelay
	cardSubmitEnterDelay = 40 * time.Millisecond
	t.Cleanup(func() { cardSubmitEnterDelay = prevDelay })

	a := previewApp(t)
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{
		{ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true, AgentState: &agentState{Status: agent.StatusIdle}},
		{ID: "t2", WorkspaceID: w.ID, Agent: "codex", Title: "Codex", Running: true, AgentState: &agentState{Status: agent.StatusIdle}},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	v1, conn1 := recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	a.setCardMode("t1", true)
	tt.Frame()
	cv := a.cardViews["t1"]
	cv.draftSig.Set("快切标签别丢回车")
	cv.draft = "快切标签别丢回车"
	if !a.sendCardMessage("t1") {
		t.Fatal("sendCardMessage failed")
	}
	// 立刻切到 t2，触发 ensurePanes 将 v1 从 a.panes 移出
	a.selectKey(w, "t2", true)
	a.ensurePanes([maxColumns]string{"t2"})
	if a.panes[0] == v1 {
		t.Fatal("expected v1 detached after switching to t2")
	}
	// 推进定时器超过 40ms，验证 v1 仍收到提交回车 \r
	tt.Advance(cardSubmitEnterDelay + 20*time.Millisecond)
	var got strings.Builder
	deadline := time.After(2 * time.Second)
	for !strings.Contains(got.String(), "\r") {
		select {
		case b := <-conn1.in:
			got.Write(b)
		case <-deadline:
			t.Fatalf("delayed Enter dropped after tab switch, got %q", got.String())
		}
	}
	if !strings.Contains(got.String(), "快切标签别丢回车") || !strings.HasSuffix(got.String(), "\r") {
		t.Fatalf("unexpected PTY payload after tab switch: %q", got.String())
	}

	// 场景 2：发送后立刻关闭终端（dropCardView），待发回车必须取消，不向已关终端发 \r
	v1b, conn1b := recTerminal(t, a)
	v1b.id = "t1"
	a.selectKey(w, "t1", true)
	a.setCardMode("t1", true)
	tt.Frame()
	cv = a.cardViews["t1"]
	cv.draftSig.Set("关终端取消回车")
	cv.draft = "关终端取消回车"
	if !a.sendCardMessage("t1") {
		t.Fatal("second sendCardMessage failed")
	}
	// 读走立即发出的 Paste 文本，再立刻关闭终端
	_ = sent(t, conn1b)
	a.dropCardView("t1")
	tt.Advance(cardSubmitEnterDelay + 50*time.Millisecond)
	select {
	case extra := <-conn1b.in:
		t.Fatalf("expected no Enter after dropCardView, got %q", string(extra))
	case <-time.After(80 * time.Millisecond):
	}
}

// TestSessionCardSplitPaneFocusShortcutsAndZoom 回归验证 P1-6、P1-7 与 P2-8：
// 1. 双分栏（左 A 面、右 B 面）：⌘] 切到右格 B 面后消费 a.focusTerm，右格按 ⌘[ 可切回左格 A 面；
// 2. 焦点在 B 面时 ⌘+ 缩放的是 editorSize（Markdown 字号）而非终端 fontSize，且同步刷新卡片流；
// 3. 纯 shell 终端下 termKey 收到 ⇧⌘J 返回 false 不吞键。
func TestSessionCardSplitPaneFocusShortcutsAndZoom(t *testing.T) {
	now := time.Now()
	sess := history.Session{Agent: "codex", ID: "sess-split", Path: "/tmp/split.jsonl", UpdatedAt: now, Messages: 1}
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			return map[string]any{
				"session":  sess,
				"messages": []history.Message{{Seq: 0, Role: "assistant", Text: "右格 B 面内容", At: now}},
			}, nil
		},
	})
	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{
		{ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true, AgentState: &agentState{Status: agent.StatusIdle}},
		{ID: "t2", WorkspaceID: w.ID, Agent: "codex", Title: "Codex", Running: true, AgentState: &agentState{Status: agent.StatusIdle, SessionID: sess.ID}},
		{ID: "sh", WorkspaceID: w.ID, Agent: "", Title: "zsh", Running: true},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	a.state.Panes = map[string]layoutState{
		w.ID: {
			Focus: "p1",
			Root: paneNode{
				Split: splitH,
				Kids: []paneNode{
					{ID: "p1", Tabs: []string{"t1", "sh"}, Active: "t1"},
					{ID: "p2", Tabs: []string{"t2"}, Active: "t2"},
				},
			},
		},
	}
	v1, _ := recTerminal(t, a)
	v1.id = "t1"
	v2, _ := recTerminal(t, a)
	v2.id = "t2"
	a.panes[0], a.panes[1] = v1, v2

	// 纯 shell 终端下 termKey 不吞 ⇧⌘J
	if a.termKey(v1, "sh", ui.Cmd|ui.Shift, ui.KeyJ) {
		t.Fatal("termKey must return false for ⇧⌘J on a plain shell terminal")
	}

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1280, 760)
	settle(tt)

	// 右格 t2 切到 B 面，左格 t1 保持 A 面
	a.setCardMode("t2", true)
	waitCard(t, a, tt, "right pane B-side loaded", func() bool { return tt.HasText("右格 B 面内容") })

	// 在左格按 ⌘] 切往右格 B 面：pane 切到 1，且 a.focusTerm 被 B 面消费清零
	if !a.termKey(v1, "t1", ui.Cmd, ui.KeyBracketRight) {
		t.Fatal("⌘] in left pane should switch column")
	}
	a.markDirty()
	settle(tt)
	if a.pane != 1 {
		t.Fatalf("expected focus pane=1 (right B-side), got %d", a.pane)
	}
	if a.focusTerm {
		t.Fatal("switching into B-side pane left a.focusTerm dangling true")
	}

	// 焦点在右格 B 面时，按 ⌘+ 应放大 editorSize（不改终端 fontSize）并推进 cardViewSig
	origTermFont := a.fontSize
	origEdFont := a.editorSize
	beforeCardSig := a.sigs.cardViewSig().Peek()
	tt.Key(ui.Cmd, ui.KeyEqual)
	settle(tt)
	if a.fontSize != origTermFont {
		t.Fatalf("zooming in B-side changed terminal fontSize: %v -> %v", origTermFont, a.fontSize)
	}
	if a.editorSize <= origEdFont {
		t.Fatalf("zooming in B-side did not increase editorSize: %v -> %v", origEdFont, a.editorSize)
	}
	if a.sigs.cardViewSig().Peek() <= beforeCardSig {
		t.Fatal("zooming editorSize did not bump cardViewSig")
	}

	// 焦点在右格 B 面时，按 ⌘[ 应能切回左格 A 面
	tt.Key(ui.Cmd, ui.KeyBracketLeft)
	settle(tt)
	if a.pane != 0 {
		t.Fatalf("⌘[ inside B-side pane did not switch back to pane 0, got %d", a.pane)
	}
}
