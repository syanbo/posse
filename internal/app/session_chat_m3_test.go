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

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

type fakeM3ChatServer struct {
	mu           sync.Mutex
	pageHandler  func(rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error)
	sendHandler  func(rpc.SessionChatSendParams) (rpc.SessionChatSendResult, error)
	pendingFn    func(rpc.SessionChatPendingParams) (bool, error)
	decideFn     func(permID, behavior string) (rpc.PermissionDecideResult, error)
	opStatusFn   func(rpc.DesktopOperationRef) (rpc.DesktopOperation, error)
	extra        map[string]func(json.RawMessage) (any, error)
	subs         map[chan rpc.SessionChatFrame]struct{}
	subConnected atomic.Int32
	sentReqs     []rpc.SessionChatSendParams
	decideCalls  []struct{ id, behavior string }
}

func (srv *fakeM3ChatServer) push(fr rpc.SessionChatFrame) {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for ch := range srv.subs {
		select {
		case ch <- fr:
		default:
		}
	}
}

func startFakeM3ChatDaemon(t *testing.T, srv *fakeM3ChatServer) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "posse-m3-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")

	s := rpc.NewServer()
	s.Handle("session.chat.page", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p rpc.SessionChatPageParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		srv.mu.Lock()
		fn := srv.pageHandler
		srv.mu.Unlock()
		if fn == nil {
			return rpc.SessionChatPageResult{Terminal: p.Terminal}, nil
		}
		return fn(p)
	})
	s.Handle("session.chat.send", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p rpc.SessionChatSendParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		srv.mu.Lock()
		srv.sentReqs = append(srv.sentReqs, p)
		fn := srv.sendHandler
		srv.mu.Unlock()
		if fn != nil {
			return fn(p)
		}
		return rpc.SessionChatSendResult{Terminal: p.Terminal, Sent: true, SessionID: p.ExpectedSessionID}, nil
	})
	s.Handle("session.chat.pending", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p rpc.SessionChatPendingParams
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		srv.mu.Lock()
		fn := srv.pendingFn
		srv.mu.Unlock()
		ok := false
		if fn != nil {
			var err error
			ok, err = fn(p)
			if err != nil {
				return nil, err
			}
		}
		return rpc.SessionChatPendingResult{Pending: ok}, nil
	})
	s.Handle("permission.decide", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			PermID   string `json:"permId"`
			Behavior string `json:"behavior"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		srv.mu.Lock()
		srv.decideCalls = append(srv.decideCalls, struct{ id, behavior string }{p.PermID, p.Behavior})
		fn := srv.decideFn
		srv.mu.Unlock()
		if fn != nil {
			return fn(p.PermID, p.Behavior)
		}
		return rpc.PermissionDecideResult{Decided: true}, nil
	})
	s.Handle("desktop.operation", func(ctx context.Context, raw json.RawMessage) (any, error) {
		var p struct {
			Operation rpc.DesktopOperationRef `json:"operation"`
		}
		if err := rpc.Decode(raw, &p); err != nil {
			return nil, err
		}
		srv.mu.Lock()
		fn := srv.opStatusFn
		srv.mu.Unlock()
		if fn != nil {
			return fn(p.Operation)
		}
		return rpc.DesktopOperation{DesktopOperationRef: p.Operation, State: "done"}, nil
	})
	s.HandleStream("session.chat.subscribe", func(ctx context.Context, raw json.RawMessage, conn net.Conn, r *bufio.Reader) error {
		var p rpc.SessionChatSubscribeParams
		_ = rpc.Decode(raw, &p)
		ch := make(chan rpc.SessionChatFrame, 32)
		srv.mu.Lock()
		if srv.subs == nil {
			srv.subs = map[chan rpc.SessionChatFrame]struct{}{}
		}
		srv.subs[ch] = struct{}{}
		srv.mu.Unlock()
		defer func() {
			srv.mu.Lock()
			delete(srv.subs, ch)
			srv.mu.Unlock()
		}()
		srv.subConnected.Add(1)
		initLine, _ := json.Marshal(rpc.Response{Result: mustRawJSON(rpc.SessionChatSubscribeInit{
			Subscribed: true,
			Terminal:   p.Terminal,
			Agent:      "claude",
			SessionID:  p.SessionID,
		})})
		if _, err := conn.Write(append(initLine, '\n')); err != nil {
			return err
		}
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			var buf [1]byte
			_, _ = r.Read(buf[:])
		}()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-closed:
				return nil
			case fr := <-ch:
				b, _ := json.Marshal(fr)
				if _, err := conn.Write(append(b, '\n')); err != nil {
					return err
				}
			}
		}
	})
	for method, fn := range srv.extra {
		h := fn
		s.Handle(method, func(_ context.Context, raw json.RawMessage) (any, error) {
			return h(raw)
		})
	}

	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = s.Serve(ctx, ln) }()
	return &client.Client{Socket: sock}
}

func TestSessionChatM3ComposerSendInterruptStopDraftAndMultilineGuard(t *testing.T) {
	prevLinger := chatSentLinger
	chatSentLinger = 60 * time.Millisecond
	t.Cleanup(func() { chatSentLinger = prevLinger })

	ts := time.Now().UnixMilli()
	srv := &fakeM3ChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:  p.Terminal,
			Agent:     "claude",
			SessionID: "sess-m3-send",
			Messages: []history.ChatMessage{
				{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "第一轮提问"}}, Timestamp: &ts, Offset: 10},
				{ID: "a1", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "第一轮回答"}}, Timestamp: &ts, Offset: 30},
			},
			BeforeOffset: 10,
			EndOffset:    60,
		}, nil
	}
	srv.pendingFn = func(p rpc.SessionChatPendingParams) (bool, error) {
		return strings.Contains(p.Text, "stuck-prompt"), nil
	}
	c := startFakeM3ChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-m3-send"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 820)
	settle(tt)

	a.setCardMode("t1", true)
	waitCard(t, a, tt, "M3 chat view loaded", func() bool {
		_, hasSend := tt.Find(locales.In("zh-Hans").ChatComposerSend())
		return tt.HasText("第一轮回答") && hasSend
	})
	waitCond(t, "M3 subscriber connected", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.subs) > 0
	})
	cv := a.cardViews["t1"]
	m := locales.In("zh-Hans")

	// 1. 草稿输入防抖保存不推全局 rev 或 cardViewSig
	beforeRev := a.sigs.ensure().Peek()
	beforeCard := a.sigs.cardViewSig().Peek()
	cv.comp.text = "未发出的草稿"
	cv.comp.textSig.Set("未发出的草稿")
	cv.bumpComp()
	a.saveChatDraftNow("t1", "未发出的草稿")
	settle(tt)
	if a.state.ChatDrafts["t1"] != "未发出的草稿" {
		t.Fatalf("ChatDrafts[t1] = %q, want 未发出的草稿", a.state.ChatDrafts["t1"])
	}
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("composer typing bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.cardViewSig().Peek(); got != beforeCard {
		t.Fatalf("composer typing bumped cardViewSig: %d -> %d", beforeCard, got)
	}

	// 2. 点击「发送」发起乐观发送 -> RPC 带 ExpectedSessionID + RequestID -> 清空草稿
	if err := tt.Click(m.ChatComposerSend()); err != nil {
		t.Fatalf("click send button: %v", err)
	}
	waitCard(t, a, tt, "optimistic send submitted", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.sentReqs) == 1 && !cv.comp.sending
	})
	srv.mu.Lock()
	req0 := srv.sentReqs[0]
	srv.mu.Unlock()
	if req0.Text != "未发出的草稿" || !req0.Enter || req0.StopFirst || req0.ExpectedSessionID != "sess-m3-send" || req0.RequestID == "" {
		t.Fatalf("unexpected send params: %+v", req0)
	}
	if a.state.ChatDrafts["t1"] != "" {
		t.Fatalf("draft not cleared after send: %q", a.state.ChatDrafts["t1"])
	}

	// 3. 当终端未开启括号粘贴（Bracketed=false）时，多行消息必须前置拦下并提示
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFrameMeta,
		Meta: &rpc.SessionChatMeta{Agent: "claude", Model: "claude-opus-5", ModelSource: "reported", Bracketed: false},
	})
	waitCond(t, "meta bracketed=false applied", func() bool {
		st := cv.store.State()
		return st.Meta != nil && !st.Meta.Bracketed
	})
	cv.comp.text = "第一行\n第二行"
	cv.comp.textSig.Set("第一行\n第二行")
	cv.bumpComp()
	a.sendChatComposer("t1", cv, false)
	settle(tt)
	if !tt.HasText(m.ChatComposerMultilineNoBracket()) {
		t.Fatalf("expected multiline guard warning, texts=%v", tt.Texts())
	}
	srv.mu.Lock()
	sentCount := len(srv.sentReqs)
	srv.mu.Unlock()
	if sentCount != 1 {
		t.Fatalf("multiline send without bracketed paste should be rejected locally, got %d requests", sentCount)
	}

	// 4. Agent 工作中：流尾展示行内「正在处理」，底栏右下角展示红方块停止钮，点击下发 Escape；⌘Enter / stopFirst 下发 StopFirst=true
	w.Terminals[0].AgentState.Status = agent.StatusWorking
	a.markDirty()
	cv.comp.text = "打断改做另一件事"
	cv.comp.textSig.Set("打断改做另一件事")
	cv.bumpComp()
	waitCard(t, a, tt, "inline processing and bottom-right stop visible", func() bool {
		_, stopOK := tt.Find(m.ChatComposerStop())
		return stopOK && tt.HasText(m.ChatStatusProcessing())
	})
	if err := tt.Click(m.ChatComposerStop()); err != nil {
		t.Fatalf("click stop button: %v", err)
	}
	waitCard(t, a, tt, "stop Escape sent", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.sentReqs) == 2 && len(srv.sentReqs[1].Keys) == 1 && srv.sentReqs[1].Keys[0] == "Escape"
	})
	a.sendChatComposer("t1", cv, true)
	waitCard(t, a, tt, "stopFirst send dispatched", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return !cv.comp.sending && len(srv.sentReqs) == 3 && srv.sentReqs[2].StopFirst && srv.sentReqs[2].Text == "打断改做另一件事"
	})

	// 5. Unconfirmed 滞留气泡展示「补发回车」按钮，点击下发 Keys=["Enter"]
	cv.comp.text = "stuck-prompt"
	cv.comp.textSig.Set("stuck-prompt")
	cv.bumpComp()
	a.sendChatComposer("t1", cv, false)
	waitCard(t, a, tt, "unconfirmed resend enter button visible", func() bool {
		return tt.HasText(m.CardUnconfirmedSend()) && tt.HasText(m.ChatResendEnter())
	})
	if err := tt.Click(m.ChatResendEnter()); err != nil {
		t.Fatalf("click resend enter: %v", err)
	}
	waitCard(t, a, tt, "resend enter sent", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		last := srv.sentReqs[len(srv.sentReqs)-1]
		return len(last.Keys) == 1 && last.Keys[0] == "Enter"
	})

	// 6. 终端关闭时清理持久化草稿
	a.saveChatDraftNow("t1", "待清理草稿")
	a.apply(a.projects, []workspace{{ID: w.ID, ProjectID: w.ProjectID, Name: w.Name, Path: w.Path, Kind: w.Kind}})
	if len(a.state.ChatDrafts) != 0 {
		t.Fatalf("closed terminal leaked ChatDrafts: %+v", a.state.ChatDrafts)
	}
}

func TestSessionChatM3OverlaysSlashModelChipTimelineAndSettings(t *testing.T) {
	ts := time.Now().UnixMilli()
	srv := &fakeM3ChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:  p.Terminal,
			Agent:     "claude",
			SessionID: "sess-m3-ov",
			Messages: []history.ChatMessage{
				{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "第一轮问题预览"}}, Timestamp: &ts, Offset: 10},
				{ID: "a1", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "第一轮答复"}}, Timestamp: &ts, Offset: 30},
				{ID: "u2", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "第二轮问题预览"}}, Timestamp: &ts, Offset: 50},
				{ID: "a2", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "第二轮答复"}}, Timestamp: &ts, Offset: 70},
			},
			BeforeOffset: 10,
			EndOffset:    100,
		}, nil
	}
	srv.decideFn = func(permID, behavior string) (rpc.PermissionDecideResult, error) {
		if permID == "perm-raced" {
			return rpc.PermissionDecideResult{
				Decided:  false,
				Resolved: &rpc.SessionPermResolved{ID: permID, Behavior: "allow", Source: "phone"},
			}, nil
		}
		return rpc.PermissionDecideResult{Decided: true}, nil
	}
	c := startFakeM3ChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusWaiting, Message: "等待终端确认", SessionID: "sess-m3-ov"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	v1, _ := recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1280, 840)
	settle(tt)

	a.setCardMode("t1", true)
	m := locales.In("zh-Hans")
	waitCard(t, a, tt, "M3 overlays base loaded", func() bool {
		_, hasFlipBack := tt.Find(a.withKey(m.CardFlipToTerminal(), "toggleCardView"))
		return tt.HasText("第二轮答复") && hasFlipBack
	})
	waitCond(t, "M3 overlay subscriber connected", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.subs) > 0
	})
	cv := a.cardViews["t1"]

	// 1. Todo 条默认收起成单行进度胶囊，点击展开详情，全部完成后自动折起
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFrameTodos,
		Todos: []history.TodoItem{
			{Content: "写单测", Status: "completed"},
			{Content: "跑验收", Status: "in_progress", ActiveForm: "正在跑验收"},
		},
	})
	waitCard(t, a, tt, "todo bar visible collapsed by default", func() bool {
		return cv.todoCollapsed && tt.HasText("1/2") && tt.HasText("正在跑验收") && !tt.HasText("写单测")
	})
	if err := tt.Click(m.ChatTodoProgress(1, 2)); err != nil {
		t.Fatalf("expand todo bar: %v", err)
	}
	waitCard(t, a, tt, "todo bar expanded", func() bool {
		return !cv.todoCollapsed && tt.HasText("写单测")
	})
	// 全部任务完成后自动收起
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFrameTodos,
		Todos: []history.TodoItem{
			{Content: "写单测", Status: "completed"},
			{Content: "跑验收", Status: "completed"},
		},
	})
	waitCard(t, a, tt, "todo bar auto collapsed when all done", func() bool {
		return cv.todoCollapsed && tt.HasText(m.ChatTodoAllDone()) && tt.HasText("2/2")
	})

	// 2. 权限审批卡：验证 allow_round 与 allow_session 正交门控、Workspace 展示、压制非 hook 等待卡、多挂起时他端裁决回显与空 Behavior 本地化
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFramePermissions,
		Permissions: []rpc.SessionChatPerm{
			{
				ID:                 "perm-round-ok",
				TerminalID:         "t1",
				Agent:              "claude",
				Tool:               "Bash",
				Workspace:          "/work/posse-wt",
				Summary:            "go test ./internal/app",
				FullCommand:        "go test -v ./internal/app -run TestSessionChatM3",
				BlockedSegments:    []string{"go test ./internal/app"},
				RuleLabel:          "Bash(go test:*)",
				AllowRoundEligible: true,
			},
			{
				ID:                 "perm-raced",
				TerminalID:         "t1",
				Agent:              "claude",
				Tool:               "Bash",
				Summary:            "rm -rf /tmp/x",
				BlockedSegments:    []string{"rm -rf"},
				RuleLabel:          "",
				AllowRoundEligible: false,
			},
		},
	})
	waitCard(t, a, tt, "permission cards rendered", func() bool {
		return tt.HasText(m.ChatPermTitle("Bash")) &&
			tt.HasText("/work/posse-wt") &&
			tt.HasText(m.ChatPermAllowRound()) &&
			tt.HasText(m.DiscPermAllowSession()) &&
			tt.HasText(m.ChatPermBlockedWarning("rm -rf")) &&
			!tt.HasText(m.CardHandleInTerminal())
	})
	if err := tt.Click(m.ChatPermShowCommand()); err != nil {
		t.Fatalf("expand full command: %v", err)
	}
	waitCard(t, a, tt, "full command shown", func() bool {
		return tt.HasText("go test -v ./internal/app -run TestSessionChatM3")
	})
	// 点击「本轮允许」必须下发 allow_round（不能越权发 allow_session）
	if err := tt.Click(m.ChatPermAllowRound()); err != nil {
		t.Fatalf("click allow round: %v", err)
	}
	waitCard(t, a, tt, "allow_round sent", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.decideCalls) == 1 && srv.decideCalls[0].id == "perm-round-ok" && srv.decideCalls[0].behavior == "allow_round"
	})
	// 仍有其他挂起权限时，被手机抢先裁决的 perm-raced 仍必须立即展示他端已决回显（不能被 k.count>0 屏蔽）
	a.decideChatPermission("t1", cv, "perm-raced", "allow")
	wantPhoneFeedback := m.ChatPermResolvedElsewhere(m.ChatPermResolvedAllowed(), "phone")
	waitCard(t, a, tt, "resolved elsewhere feedback shown while another perm pending", func() bool {
		return tt.HasText(wantPhoneFeedback)
	})
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFramePermissions, Permissions: nil})

	// 3. 交互式模型/思考深度/上下文芯片
	pct := 42
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFrameMeta,
		Meta: &rpc.SessionChatMeta{
			Agent:       "claude",
			Model:       "claude-opus-5",
			ModelSource: "reported",
			Effort:      "high",
			Permission:  agent.PermissionAsk,
			Context:     &rpc.SessionChatContext{Known: true, Used: 84000, Window: 200000, Percent: &pct},
			Bracketed:   true,
		},
	})
	waitCard(t, a, tt, "model, effort, permission and context chips visible", func() bool {
		return tt.HasText("claude-opus-5") && tt.HasText(m.LaunchEffortHigh()) && tt.HasText(m.ChatPermAsk()) && tt.HasText("84K")
	})

	// 4. 斜杠命令补全弹层
	cv.comp.text = "/comp"
	cv.comp.textSig.Set("/comp")
	cv.bumpComp()
	waitCard(t, a, tt, "slash popover opened", func() bool {
		return tt.HasText(m.ChatSlashTitle()) && tt.HasText("/compact")
	})
	if err := tt.Click("/compact"); err != nil {
		t.Fatalf("click slash item /compact: %v", err)
	}
	settle(tt)
	if !strings.HasPrefix(cv.comp.text, "/compact") {
		t.Fatalf("slash completion did not insert /compact, got %q", cv.comp.text)
	}

	// 5. 右侧轮次导轨存在且点击第 1 轮触发跳达与高亮
	turn1Label := m.ChatTimelineTurnLabel(1, "第一轮问题预览")
	if _, ok := tt.Find(turn1Label); !ok {
		t.Fatalf("turn timeline rail dot 1 missing, texts=%v", tt.Texts())
	}
	if err := tt.Click(turn1Label); err != nil {
		t.Fatalf("click timeline dot 1: %v", err)
	}
	settle(tt)
	if cv.flashMsgID != "u1" {
		t.Fatalf("clicking turn 1 did not set flashMsgID=u1, got %q", cv.flashMsgID)
	}

	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "session_card.go") ||
			strings.Contains(loc, "session_chat_composer.go") ||
			strings.Contains(loc, "session_chat_controls.go") ||
			strings.Contains(loc, "session_chat_overlays.go") {
			t.Fatalf("unexpected untracked signal read: %s", loc)
		}
	}

	// 6. 点击右侧会话胶囊第一颗翻转按钮一键切回 A 面且不销毁底层 termView
	if err := tt.Click(a.withKey(m.CardFlipToTerminal(), "toggleCardView")); err != nil {
		t.Fatalf("click right rail back-to-terminal button: %v", err)
	}
	settle(tt)
	if a.isCardMode("t1") {
		t.Fatal("card-flip back-to-terminal button did not switch back to terminal")
	}
	if a.panes[0] != v1 {
		t.Fatal("card-flip back-to-terminal button recreated termView")
	}

	// 7. 设置页「默认会话视图」分段控件切换 DefaultSessionView
	a.openSettingsRoute(settingsRouteAppearance)
	stTT := newTester(a.settingsWindowView, settingsWindowWidth, 1200)
	stTT.Frame()
	if !stTT.HasText(m.SettingsDefaultSessionViewLabel()) {
		t.Fatalf("settings page missing default session view label")
	}
	if err := stTT.Click(m.CardViewTabChat()); err != nil {
		t.Fatalf("click default session view Chat in settings: %v", err)
	}
	if a.state.DefaultSessionView != sessionViewChat {
		t.Fatalf("DefaultSessionView = %q, want %q", a.state.DefaultSessionView, sessionViewChat)
	}
}

// TestSessionChatM3ReviewRegressions 回归验证 M3 Carbon 审查检出的全部 P0/P1/P2 修复：
// 1. P0-2：buildChatPayload 多张 shellSafe 图片以空格分隔不粘连，!bracketed 单行带图用空格连接；
// 2. P1-2：图文乐观发送可与含 image-ref 的落盘消息对账并保留 ShownAs，UpdateSendPayload 同步远端路径；
// 3. P1-3：Esc 关闭斜杠补全后编辑文本自动重开补全；
// 4. P1-5：formatPermResolvedFeedback 正确处理空 Behavior（desktop/timeout/cancelled）与 :round/:session 后缀；
// 5. P2-1 & P2-5：pauseCardView 保留 Todo 折叠态；纯斜杠命令跳过乐观气泡。
func TestSessionChatM3ReviewRegressions(t *testing.T) {
	// P0-2: 多图路径显式空格分隔 + 非括号粘贴单行不产生换行
	atts := []chatAttachment{
		{Path: "/tmp/posse-paste-1.png", IsImage: true, OnTarget: true},
		{Path: "/tmp/posse-paste-2.png", IsImage: true, OnTarget: true},
	}
	gotBracketed := buildChatPayload("对比这两张图", atts, []string{atts[0].Path, atts[1].Path}, true)
	if gotBracketed != "/tmp/posse-paste-1.png /tmp/posse-paste-2.png\n对比这两张图" {
		t.Fatalf("buildChatPayload(bracketed) = %q", gotBracketed)
	}
	gotNoBracket := buildChatPayload("单行说明", atts, []string{atts[0].Path, atts[1].Path}, false)
	if strings.Contains(gotNoBracket, "\n") || gotNoBracket != "/tmp/posse-paste-1.png /tmp/posse-paste-2.png 单行说明" {
		t.Fatalf("buildChatPayload(!bracketed) = %q", gotNoBracket)
	}

	// P1-5: 权限终态文案全分支验证（不含空括号与裸枚举）
	m := locales.In("zh-Hans")
	if got := formatPermResolvedFeedback(m, &rpc.SessionPermResolved{Behavior: "", Source: "desktop"}); got != m.ChatPermResolvedHandledInTerminal() {
		t.Fatalf("desktop empty behavior = %q, want %q", got, m.ChatPermResolvedHandledInTerminal())
	}
	if got := formatPermResolvedFeedback(m, &rpc.SessionPermResolved{Behavior: "", Source: "timeout"}); got != m.ChatPermResolvedTimedOut() {
		t.Fatalf("timeout empty behavior = %q, want %q", got, m.ChatPermResolvedTimedOut())
	}
	if got := formatPermResolvedFeedback(m, &rpc.SessionPermResolved{Behavior: "allow", Source: "phone:round"}); got != m.ChatPermResolvedElsewhere(m.ChatPermResolvedAllowedRound(), "phone") {
		t.Fatalf("phone:round = %q", got)
	}
	if got := formatPermResolvedFeedback(m, &rpc.SessionPermResolved{Behavior: "allow", Source: "lark:session"}); got != m.ChatPermResolvedElsewhere(m.ChatPermResolvedAllowedSession(), "lark") {
		t.Fatalf("lark:session = %q", got)
	}
	if got := formatPermResolvedFeedback(m, &rpc.SessionPermResolved{Behavior: "deny", Source: "cancelled"}); got != m.ChatPermResolvedCancelled() {
		t.Fatalf("cancelled = %q", got)
	}

	// P1-2 & P2-1 & P2-5: 图文对账、UpdateSendPayload、pauseCardView 保留 todoCollapsed、斜杠命令跳过乐观气泡
	ts := time.Now().UnixMilli()
	srv := &fakeM3ChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:     p.Terminal,
			Agent:        "claude",
			SessionID:    "sess-reg-m3",
			Messages:     []history.ChatMessage{{ID: "m0", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "就绪"}}, Timestamp: &ts, Offset: 10}},
			BeforeOffset: 10,
			EndOffset:    40,
		}, nil
	}
	c := startFakeM3ChatDaemon(t, srv)
	store := newChatStore("t1", func() *client.Client { return c })
	t.Cleanup(store.Close)
	store.Start()
	waitCond(t, "m3 regression store ready", func() bool {
		return store.State().Phase == chatPhaseReady && srv.subConnected.Load() >= 1
	})

	imgSendID := store.SendWithAttachments("/tmp/local-img.png\n看这张图", "看这张图", "req-img", []string{"/tmp/local-img.png"})
	store.UpdateSendPayload(imgSendID, "/remote/paste-img.png\n看这张图")
	if st := store.State(); len(st.Sending) != 1 || st.Sending[0].Text != "/remote/paste-img.png\n看这张图" {
		t.Fatalf("UpdateSendPayload did not update sending payload: %+v", st.Sending)
	}
	srv.push(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameItems,
		EndOffset: 90,
		Messages: []history.ChatMessage{{
			ID:        "real-img-u1",
			Role:      "user",
			Blocks:    []history.ChatBlock{{Type: "image-ref", Path: "/remote/paste-img.png"}, {Type: "text", Text: "看这张图"}},
			Timestamp: &ts,
			Offset:    50,
		}},
	})
	waitCond(t, "image optimistic bubble reconciled with image-ref message", func() bool {
		st := store.State()
		return len(st.Sending) == 0 && st.ShownAs("real-img-u1") == imgSendID
	})

	// P1-1 & P2-1 & P2-5: 合并恢复失败正文、切标签保留 todoCollapsed、纯斜杠命令不插入乐观气泡
	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-reg-m3"},
	}}
	a.indexWorkspaces()
	cv := a.ensureCardView("t1")
	cv.store = store
	cv.todoCollapsed = true
	cv.todoLastSig = 12345
	a.pauseCardView("t1")
	if !cv.todoCollapsed || cv.todoLastSig != 12345 {
		t.Fatalf("pauseCardView reset todoCollapsed=%v sig=%d", cv.todoCollapsed, cv.todoLastSig)
	}

	// P2-5: 发送 /compact 不得向 store.Sending 插入乐观气泡
	cv.comp.text = "/compact"
	cv.comp.textSig.Set("/compact")
	a.sendChatComposer("t1", cv, false)
	waitCond(t, "slash command sent via RPC", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.sentReqs) == 1 && srv.sentReqs[0].Text == "/compact"
	})
	if st := store.State(); len(st.Sending) != 0 {
		t.Fatalf("slash command should not create optimistic sending bubble, got %+v", st.Sending)
	}

	// P1-1: 在途失败且用户已敲入新字时合并恢复正文不丢稿
	cv.comp.text = "新写的一句"
	cv.comp.textSig.Set("新写的一句")
	a.finishChatSendError(a.request(), "t1", cv, store, "", "前序失败消息", nil, nil, rpc.Errorf(rpc.CodeInternal, "boom"))
	a.runPending()
	if cv.comp.text != "前序失败消息\n新写的一句" {
		t.Fatalf("finishChatSendError lost draft on concurrent edit: got %q", cv.comp.text)
	}

	// QA P1-2: Grok 终端点击停止或按 Esc 必须下发 Ctrl-C（而非 Escape）
	w.Terminals[0].Agent = "grok"
	w.Terminals[0].AgentState.Status = agent.StatusWorking
	store.mu.Lock()
	store.state.Agent = "grok"
	store.mu.Unlock()
	a.stopChatGeneration("t1", cv)
	waitCond(t, "grok stop Ctrl-C sent", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.sentReqs) == 2 && len(srv.sentReqs[1].Keys) == 1 && srv.sentReqs[1].Keys[0] == "Ctrl-C"
	})
}

func TestChatGrokStrReplaceAndWriteDiffAndChangedFiles(t *testing.T) {
	ts := time.Date(2026, 12, 30, 20, 0, 0, 0, time.UTC).UnixMilli()
	msgs := []history.ChatMessage{
		{ID: "u1", Role: "user", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "修改目标文件"}}},
		{
			ID: "a1", Role: "assistant", Timestamp: &ts,
			Blocks: []history.ChatBlock{
				{
					Type:   "tool-call",
					Name:   "StrReplace",
					CallID: "call-sr-1",
					Input:  json.RawMessage(`{"path":"/repo/edit-target.txt","old_string":"qa line two","new_string":"qa line two edited"}`),
				},
				{
					Type:   "tool-call",
					Name:   "Write",
					CallID: "call-w-1",
					Input:  json.RawMessage(`{"path":"/repo/new-file.txt","contents":"line a\nline b\n"}`),
				},
			},
		},
		{
			ID: "t1", Role: "tool", Timestamp: &ts,
			Blocks: []history.ChatBlock{
				{Type: "tool-result", CallID: "call-sr-1", Output: "ok"},
				{Type: "tool-result", CallID: "call-w-1", Output: "ok"},
			},
		},
		{ID: "a2", Role: "assistant", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "done-edit"}}},
	}

	if got := chatToolCategory("StrReplace"); got != "edit" {
		t.Fatalf("chatToolCategory(StrReplace) = %q, want edit", got)
	}
	if got := chatToolCategory("run_terminal_command"); got != "command" {
		t.Fatalf("chatToolCategory(run_terminal_command) = %q, want command", got)
	}

	model := buildChatTranscriptModel(&chatStoreState{Messages: msgs}, false)
	var end *chatTurnEnd
	for _, te := range model.TurnEnds {
		cp := te
		end = &cp
		break
	}
	if end == nil {
		t.Fatalf("expected turn end with changed files, got TurnEnds=%d", len(model.TurnEnds))
	}
	if len(end.Files) != 2 {
		t.Fatalf("expected 2 changed files (StrReplace + Write contents), got %+v", end.Files)
	}
	if end.Files[0].Path != "/repo/edit-target.txt" || end.Files[0].Add != 1 || end.Files[0].Del != 1 {
		t.Fatalf("unexpected StrReplace diff stats: %+v", end.Files[0])
	}
	if end.Files[1].Path != "/repo/new-file.txt" || end.Files[1].Add != 2 || end.Files[1].Del != 0 {
		t.Fatalf("unexpected Grok Write contents stats: %+v", end.Files[1])
	}

	// 渲染展开态 StrReplace 与 Write：必须显示 diff 增删行，而非退化为原始 old_string/new_string 键值表
	a := previewApp(t)
	cv := &sessionCardView{
		termID:     "t-grok",
		opened:     map[string]bool{},
		toolOpened: map[string]bool{},
	}
	for _, node := range model.Nodes {
		if node.IsSteps && node.Group != nil {
			cv.opened[node.Group.ID] = true
			for _, it := range node.Group.Items {
				cv.toolOpened[it.ID] = true
			}
		}
	}
	tt := newTester(func() {
		a.reactive(func() {
			for _, node := range model.Nodes {
				if node.IsSteps && node.Group != nil {
					a.renderChatStepGroup("t-grok", cv, node.Group, false, false)
				}
			}
		})
	}, 900, 600)
	settle(tt)
	if tt.HasText("old_string") || tt.HasText("new_string") || tt.HasText("contents") {
		t.Fatalf("StrReplace/Write fell back to raw KV box instead of diff box, texts=%v", tt.Texts())
	}
	if !tt.HasText("qa line two") || !tt.HasText("qa line two edited") || !tt.HasText("line a") {
		t.Fatalf("StrReplace/Write diff box missing expected lines, texts=%v", tt.Texts())
	}

	// Grok agent-transcripts 格式不落盘 tool-result：有后续步骤/回复时必须汇总改动文件卡，运行中尾部未收口编辑不得提前计入
	grokNoResultMsgs := []history.ChatMessage{
		{ID: "gu1", Role: "user", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "edit"}}},
		{ID: "ga1", Role: "assistant", Timestamp: &ts, Blocks: []history.ChatBlock{{
			Type:   "tool-call",
			Name:   "StrReplace",
			CallID: "call-nr-1",
			Input:  json.RawMessage(`{"path":"/repo/edit-target.txt","old_string":"qa line two","new_string":"qa line two edited"}`),
		}}},
		{ID: "ga2", Role: "assistant", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "done-edit"}}},
	}
	noResModel := buildChatTranscriptModel(&chatStoreState{Agent: "grok", Messages: grokNoResultMsgs}, false)
	noResEnd, ok := noResModel.TurnEnds["ga2"]
	if !ok || len(noResEnd.Files) != 1 || noResEnd.Files[0].Path != "/repo/edit-target.txt" || noResEnd.Files[0].Add != 1 || noResEnd.Files[0].Del != 1 {
		t.Fatalf("Grok no-tool-result transcript missing changed files: ok=%v end=%+v", ok, noResEnd)
	}
	inFlightModel := buildChatTranscriptModel(&chatStoreState{Agent: "grok", Messages: grokNoResultMsgs[:2]}, true)
	if len(inFlightModel.TurnEnds) != 0 {
		t.Fatalf("in-flight Grok StrReplace must not flush TurnEnds prematurely: %+v", inFlightModel.TurnEnds)
	}
}
