package app

import (
	"context"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/daemon"
	"posse/internal/history"
	"posse/locales"
)

// TestSessionCardRealDaemonE2E 在完全隔离的临时目录里拉起真实 daemon.Run、真实 PTY、真实 SQLite history.Index
// 与真实 *client.Conn，端到端验收 A/B 面双面翻转、切标签握手解锁、真实 JSONL 增量刷新、折叠展开与 PTY 追问闭环。
func TestSessionCardRealDaemonE2E(t *testing.T) {
	prevPoll := cardPollInterval
	prevHandshake := cardHandshakePollInterval
	prevDelay := cardSubmitEnterDelay
	cardPollInterval = 80 * time.Millisecond
	cardHandshakePollInterval = 20 * time.Millisecond
	cardSubmitEnterDelay = 30 * time.Millisecond
	t.Cleanup(func() {
		cardPollInterval = prevPoll
		cardHandshakePollInterval = prevHandshake
		cardSubmitEnterDelay = prevDelay
	})

	// macOS Unix socket 路径受 104 字节限制，在 /tmp 建短路径隔离目录（绝不触碰 ~/.posse）
	baseDir, err := os.MkdirTemp("/tmp", "posse-card-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(baseDir) })

	home := filepath.Join(baseDir, "h")
	histHome := filepath.Join(baseDir, "hist")
	projDir := filepath.Join(baseDir, "proj")
	for _, dir := range []string{home, histHome, projDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// 写入一份真实的 Codex JSONL 会话文件（含用户提问、思考、连续 2 次工具调用、Markdown + 代码块回复）
	sessID := "e2e-card-sess-001"
	sessPath := filepath.Join(histHome, ".codex", "sessions", "2026", "12", "20", "rollout-2026-12-20T16-00-00-"+sessID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(sessPath), 0o700); err != nil {
		t.Fatal(err)
	}
	initialJSONL := strings.Join([]string{
		`{"timestamp":"2026-12-20T08:00:00Z","type":"session_meta","payload":{"id":"` + sessID + `","cwd":"` + projDir + `","source":"cli"}}`,
		`{"timestamp":"2026-12-20T08:00:01Z","type":"turn_context","payload":{"cwd":"` + projDir + `","model":"gpt-6.2-sol"}}`,
		`{"timestamp":"2026-12-20T08:00:02Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"请分析 session_card 渲染性能并给出结论"}]}}`,
		`{"timestamp":"2026-12-20T08:00:03Z","type":"event_msg","payload":{"type":"agent_reasoning","text":"先检查局部信号粒度与 ui.List 行复用键"}}`,
		`{"timestamp":"2026-12-20T08:00:04Z","type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"command\":[\"bash\",\"-lc\",\"go test ./internal/app -run TestSessionCard\"]}"}}`,
		`{"timestamp":"2026-12-20T08:00:05Z","type":"response_item","payload":{"type":"function_call_output","output":"{\"output\":\"PASS ok posse/internal/app\"}"}}`,
		`{"timestamp":"2026-12-20T08:00:06Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"已完成分析，局部信号与列表复用均已达标：\n\n` + "```" + `go\nfunc flipCardMode(ok bool) bool { return ok }\n` + "```" + `"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sessPath, []byte(initialJSONL), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. 拉起真实 daemon.Run
	dctx, dcancel := context.WithCancel(context.Background())
	daemonDone := make(chan error, 1)
	go func() {
		daemonDone <- daemon.Run(dctx, daemon.Config{
			Home:         home,
			Scrollback:   1 << 20,
			HistoryRoots: &history.Roots{Home: histHome},
		})
	}()
	t.Cleanup(func() {
		dcancel()
		select {
		case <-daemonDone:
		case <-time.After(5 * time.Second):
		}
	})

	sock := daemon.SocketPath(home)
	c := &client.Client{Socket: sock}
	readyDeadline := time.Now().Add(10 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		var st daemonStatus
		err := c.Call(ctx, "daemon.status", nil, &st)
		cancel()
		if err == nil {
			break
		}
		if time.Now().After(readyDeadline) {
			t.Fatalf("real daemon did not start in time: %v", err)
		}
		time.Sleep(30 * time.Millisecond)
	}

	// 2. 通过真实 RPC 添加项目并创建 1 个 Agent PTY（运行 /bin/cat 回显输入以验证 PTY 追问投递）与 1 个纯 shell PTY
	rpcCtx, rpcCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer rpcCancel()
	if err := c.Call(rpcCtx, "project.add", map[string]any{"path": projDir, "name": "card-e2e"}, nil); err != nil {
		t.Fatalf("project.add failed: %v", err)
	}
	var initWS []workspace
	if err := c.Call(rpcCtx, "workspace.list", nil, &initWS); err != nil || len(initWS) == 0 {
		t.Fatalf("workspace.list after project.add failed: %v (len=%d)", err, len(initWS))
	}
	wsID := initWS[0].ID
	var agentTerm terminalInfo
	if err := c.Call(rpcCtx, "terminal.create", map[string]any{
		"workspace": wsID,
		"command":   []string{"/bin/cat"},
		"cols":      100,
		"rows":      32,
	}, &agentTerm); err != nil {
		t.Fatalf("create agent PTY failed: %v", err)
	}
	var shellTerm terminalInfo
	if err := c.Call(rpcCtx, "terminal.create", map[string]any{
		"workspace": wsID,
		"command":   []string{"/bin/cat"},
		"cols":      100,
		"rows":      32,
	}, &shellTerm); err != nil {
		t.Fatalf("create shell PTY failed: %v", err)
	}
	// 通过真实 hook.event 上报 Agent 会话绑定（模拟 Codex SessionStart + Stop）
	if err := c.Call(rpcCtx, "hook.event", map[string]any{
		"terminalId": agentTerm.ID,
		"agent":      "codex",
		"event":      "SessionStart",
		"payload":    map[string]any{"session_id": sessID},
	}, nil); err != nil {
		t.Fatalf("hook.event SessionStart failed: %v", err)
	}
	if err := c.Call(rpcCtx, "hook.event", map[string]any{
		"terminalId": agentTerm.ID,
		"agent":      "codex",
		"event":      "Stop",
		"payload":    map[string]any{"session_id": sessID},
	}, nil); err != nil {
		t.Fatalf("hook.event Stop failed: %v", err)
	}
	// 触发一次真实历史索引，确保 SQLite 索引已包含初始会话
	if err := c.Call(rpcCtx, "history.index", nil, nil); err != nil {
		t.Fatalf("history.index failed: %v", err)
	}

	syncFromDaemon := func(a *app) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var ps []project
		var ws []workspace
		var st daemonStatus
		if err := c.Call(ctx, "project.list", nil, &ps); err != nil {
			t.Fatalf("project.list: %v", err)
		}
		if err := c.Call(ctx, "workspace.list", nil, &ws); err != nil {
			t.Fatalf("workspace.list: %v", err)
		}
		if err := c.Call(ctx, "daemon.status", a.statusParams(), &st); err != nil {
			t.Fatalf("daemon.status: %v", err)
		}
		a.daemon = st
		a.apply(ps, ws)
		a.markDirty()
	}

	a := &app{
		c:            c,
		activeTerm:   map[string]string{},
		sectionsOpen: map[string]*bool{},
		lastStatus:   map[string]string{},
		fontSize:     defaultFontSize,
		editorSize:   defaultEditorFontSize,
		state:        uiState{NotifyOff: true, BadgeOff: true},
	}
	a.roles.loaded = true
	a.lark.loaded = true
	syncFromDaemon(a)
	w := a.workspace(wsID)
	if w == nil || len(w.Terminals) != 2 {
		t.Fatalf("expected 2 terminals in real workspace, got %+v", w)
	}
	a.selected = w.ID
	a.activeTerm[w.ID] = shellTerm.ID
	origAgentPID := 0
	for _, ti := range w.Terminals {
		if ti.ID == agentTerm.ID {
			origAgentPID = ti.Pid
		}
	}
	if origAgentPID <= 0 {
		t.Fatalf("expected live PTY pid for agentTerm, got %d", origAgentPID)
	}

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1280, 800)
	settle(tt)

	m := locales.In("zh-Hans")
	// 3. 纯 shell 终端验证：顶栏翻转按钮禁用，按 ⇧⌘J 停留在 A 面
	if _, ok := tt.Find(m.CardFlipShellDisabled()); !ok {
		t.Fatalf("expected disabled flip button on pure shell tab, texts=%v", tt.Texts())
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyJ)
	settle(tt)
	if a.isCardMode(shellTerm.ID) {
		t.Fatal("pure shell terminal must not flip to card mode")
	}

	// 4. 切到真实 Agent 终端并按 ⇧⌘J 翻到 B 面，验证真实 SQLite 索引的 Markdown + 折叠工具渲染
	a.selectKey(w, agentTerm.ID, true)
	a.markDirty()
	settle(tt)
	origView := a.panes[0]
	if origView == nil || origView.id != agentTerm.ID || origView.conn == nil {
		t.Fatalf("expected real attached termView for agentTerm, got %+v", origView)
	}
	shotDir := os.Getenv("POSSE_CARD_E2E_SHOTS")
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "01_a_side_pty.png"))
	}

	tt.Key(ui.Cmd|ui.Shift, ui.KeyJ)
	waitCard(t, a, tt, "real daemon B-side loaded", func() bool {
		return a.isCardMode(agentTerm.ID) &&
			tt.HasText("请分析 session_card 渲染性能并给出结论") &&
			tt.HasText("func flipCardMode(ok bool) bool { return ok }") &&
			tt.HasText(m.HistoryToolCalls(2))
	})
	if a.panes[0] != origView {
		t.Fatal("flipping to B-side recreated real termView")
	}
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "02_b_side_collapsed.png"))
	}

	// 5. 切到纯 shell 再切回 B 面：验证真实 *client.Conn 主动握手快速解除只读态（回归 P0-1）
	a.selectKey(w, shellTerm.ID, true)
	a.markDirty()
	settle(tt)
	a.selectKey(w, agentTerm.ID, true)
	a.markDirty()
	t0 := time.Now()
	waitCard(t, a, tt, "real conn unlocked after returning to B-side", func() bool {
		tt.Advance(25 * time.Millisecond)
		tv := a.paneViewByTermID(agentTerm.ID)
		return tv != nil && tv.term != nil && !tv.term.ReadOnly() && tt.HasText("func flipCardMode(ok bool) bool { return ok }")
	})
	if d := time.Since(t0); d >= 900*time.Millisecond {
		t.Fatalf("real daemon B-side handshake waited too long: %v", d)
	}

	// 6. 向真实 JSONL 文件追加新一轮助手消息并推进真实索引，验证增量刷新保留旧行点击折叠能力（回归 P0-2）
	appendLine := `{"timestamp":"2026-12-20T08:01:00Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"真实磁盘增量消息：E2E 自动刷新验证通过。"}]}}` + "\n"
	f, err := os.OpenFile(sessPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(appendLine); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	// 读取追加前的真实服务端 HistoryGen，再通知真实 daemon 增量索引并等待新代次落盘
	var curSt daemonStatus
	if err := c.Call(rpcCtx, "daemon.status", a.statusParams(), &curSt); err != nil {
		t.Fatalf("daemon.status before second index failed: %v", err)
	}
	beforeGen := curSt.HistoryGen
	if err := c.Call(rpcCtx, "history.index", nil, nil); err != nil {
		t.Fatalf("second history.index failed: %v", err)
	}
	for range 80 {
		var st daemonStatus
		if err := c.Call(rpcCtx, "daemon.status", a.statusParams(), &st); err == nil && st.HistoryGen > beforeGen {
			a.daemon.HistoryGen = st.HistoryGen
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if a.daemon.HistoryGen <= beforeGen {
		t.Fatalf("daemon HistoryGen did not advance after second history.index: before=%d got=%d", beforeGen, a.daemon.HistoryGen)
	}
	beforeRev := a.sigs.ensure().Peek()
	tt.Advance(cardPollInterval + 30*time.Millisecond)
	waitCard(t, a, tt, "incremental JSONL message synced to B-side", func() bool {
		return tt.HasText("真实磁盘增量消息：E2E 自动刷新验证通过。")
	})
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("real incremental refresh bumped global rev: %d -> %d", beforeRev, got)
	}

	// 在增量刷新之后点击旧工具调用折叠条，验证能展开且显示真实工具命令
	if err := tt.Click(m.HistoryToolCalls(2)); err != nil {
		t.Fatalf("click tool fold button after real refresh: %v", err)
	}
	waitCard(t, a, tt, "tool calls expanded after real refresh", func() bool {
		return tt.HasText("go test ./internal/app -run TestSessionCard")
	})
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "04_b_side_expanded_light.png"))
		tt.SetDark(true)
		settle(tt)
		saveCardPNG(t, tt, filepath.Join(shotDir, "03_b_side_expanded_dark.png"))
	}

	// 7. 模拟真实 waiting 审批/提问态（真实 hook 协程在服务端挂起等待用户处理）：
	// 验证琥珀色等待提示条、底部快捷追问投递到真实 PTY（/bin/cat 回显）以及一键切回终端。
	go func() {
		err := c.Call(dctx, "hook.event", map[string]any{
			"terminalId": agentTerm.ID,
			"agent":      "codex",
			"event":      "PreToolUse",
			"payload": map[string]any{
				"session_id": sessID,
				"tool_name":  "request_user_input",
				"tool_input": map[string]any{
					"questions": []map[string]any{{"question": "Allow Bash(go test ./internal/app)?"}},
				},
			},
		}, nil)
		if err != nil && dctx.Err() == nil {
			t.Logf("PreToolUse hook returned err=%v", err)
		}
	}()
	for range 20 {
		syncFromDaemon(a)
		if _, ti := a.findTerminal(agentTerm.ID); ti != nil && ti.AgentState != nil && ti.AgentState.Status == agent.StatusWaiting {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, ti := a.findTerminal(agentTerm.ID); ti == nil || ti.AgentState == nil || ti.AgentState.Status != agent.StatusWaiting {
		t.Fatalf("expected agentTerm waiting after PreToolUse hook, got %+v", ti)
	}
	waitCard(t, a, tt, "real waiting banner displayed", func() bool {
		return tt.HasText("request_user_input") && tt.HasText(m.CardHandleInTerminal()) && tt.HasText(m.TermPending())
	})
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "05_b_side_waiting_banner.png"))
	}

	// 从 B 面底部输入框发出真实追问并验证真实 PTY 收到文本 + 回车，且底层进程 PID 未变
	cv := a.cardViews[agentTerm.ID]
	cv.draftSig.Set("posse-card-e2e-ping")
	cv.draft = "posse-card-e2e-ping"
	tt.Frame()
	if err := tt.Click(m.CardSend()); err != nil {
		t.Fatalf("click B-side send: %v", err)
	}
	tt.Advance(cardSubmitEnterDelay + 30*time.Millisecond)
	var readOut struct {
		Lines []string `json:"lines"`
	}
	echoDeadline := time.Now().Add(3 * time.Second)
	for {
		if err := c.Call(rpcCtx, "terminal.read", map[string]any{"terminal": agentTerm.ID, "lines": 50}, &readOut); err == nil &&
			strings.Contains(strings.Join(readOut.Lines, "\n"), "posse-card-e2e-ping") {
			break
		}
		if time.Now().After(echoDeadline) {
			t.Fatalf("real PTY did not echo follow-up input, got %q", strings.Join(readOut.Lines, "\n"))
		}
		time.Sleep(30 * time.Millisecond)
	}

	// 8. 点「切回终端处理」返回 A 面：确认底层进程 PID 完全未变且资源计数归零
	if err := tt.Click(m.CardHandleInTerminal()); err != nil {
		t.Fatalf("click handle-in-terminal: %v", err)
	}
	settle(tt)
	if a.isCardMode(agentTerm.ID) {
		t.Fatal("failed to exit B-side via handle-in-terminal")
	}
	if a.cardOpen.Load() != 0 {
		t.Fatalf("cardOpen after exiting B-side = %d, want 0", a.cardOpen.Load())
	}
	syncFromDaemon(a)
	curPID := 0
	for _, ti := range a.workspace(w.ID).Terminals {
		if ti.ID == agentTerm.ID {
			curPID = ti.Pid
			if ti.AgentState == nil || ti.AgentState.Status != agent.StatusWaiting {
				// 允许状态保持或已推进，只要终端仍运行且 PID 不变
			}
			if !ti.Running {
				t.Fatal("agent terminal stopped running after A/B flips")
			}
		}
	}
	if curPID != origAgentPID {
		t.Fatalf("agent PTY process restarted during A/B flips: pid %d -> %d", origAgentPID, curPID)
	}
}

func saveCardPNG(t *testing.T, tt *ui.Tester, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatal(err)
	}
}
