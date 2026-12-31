package app

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

type fakeChatServer struct {
	mu           sync.Mutex
	pageHandler  func(rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error)
	pendingFn    func(rpc.SessionChatPendingParams) (bool, error)
	subs         map[chan rpc.SessionChatFrame]struct{}
	subConnected atomic.Int32
	pageCalls    []rpc.SessionChatPageParams
}

func (srv *fakeChatServer) push(fr rpc.SessionChatFrame) {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for ch := range srv.subs {
		select {
		case ch <- fr:
		default:
		}
	}
}

func startFakeChatDaemon(t *testing.T, srv *fakeChatServer) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "posse-chat-test-")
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
		srv.pageCalls = append(srv.pageCalls, p)
		fn := srv.pageHandler
		srv.mu.Unlock()
		if fn == nil {
			return rpc.SessionChatPageResult{Terminal: p.Terminal}, nil
		}
		return fn(p)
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

func mustRawJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func waitCond(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", desc)
}

func TestChatStoreSinceCatchupStreamAndTick(t *testing.T) {
	prevLive := chatLiveMinInterval
	chatLiveMinInterval = 1 * time.Millisecond
	t.Cleanup(func() { chatLiveMinInterval = prevLive })

	ts := time.Now().UnixMilli()
	srv := &fakeChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		if p.Since > 0 {
			return rpc.SessionChatPageResult{
				Terminal:       p.Terminal,
				Agent:          "claude",
				SessionID:      "sess-1",
				TranscriptPath: "/tmp/sess-1.jsonl",
				Messages: []history.ChatMessage{
					{ID: "m3", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "追平消息 m3"}}, Timestamp: &ts, Offset: 150},
				},
				BeforeOffset: p.Since,
				EndOffset:    200,
				HasMore:      true,
			}, nil
		}
		return rpc.SessionChatPageResult{
			Terminal:       p.Terminal,
			Agent:          "claude",
			SessionID:      "sess-1",
			TranscriptPath: "/tmp/sess-1.jsonl",
			Messages: []history.ChatMessage{
				{ID: "m1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "第一问"}}, Timestamp: &ts, Offset: 10},
				{ID: "m2", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "第一答"}}, Timestamp: &ts, Offset: 50},
			},
			BeforeOffset: 10,
			EndOffset:    100,
			HasMore:      true,
		}, nil
	}
	c := startFakeChatDaemon(t, srv)

	store := newChatStore("t1", func() *client.Client { return c })
	var liveChanges atomic.Int32
	store.OnLiveChange = func() { liveChanges.Add(1) }
	t.Cleanup(store.Close)
	store.Start()

	waitCond(t, "initial page loaded and stream connected", func() bool {
		st := store.State()
		return st.Phase == chatPhaseReady && len(st.Messages) == 2 && srv.subConnected.Load() >= 1
	})

	// 推送增量 items、todos、permissions、meta 与 live 草稿
	srv.push(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameItems,
		EndOffset: 120,
		Messages:  []history.ChatMessage{{ID: "m2b", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "流式追加"}}, Timestamp: &ts, Offset: 100}},
	})
	srv.push(rpc.SessionChatFrame{
		Type:  rpc.ChatFrameTodos,
		Todos: []history.TodoItem{{Content: "跑测试", Status: "in_progress"}},
	})
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFrameTasks,
		Tasks: &rpc.SessionChatTasksState{
			RunningCount: 2,
			Items: []rpc.SessionChatTask{
				{ID: "bg-1", Kind: "daemon", Status: "running", Command: "npm run dev"},
			},
		},
	})
	srv.push(rpc.SessionChatFrame{
		Type:        rpc.ChatFramePermissions,
		Permissions: []rpc.SessionChatPerm{{ID: "perm-1", TerminalID: "t1", Tool: "Bash", Summary: "go test"}},
	})
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFrameMeta,
		Meta: &rpc.SessionChatMeta{Agent: "claude", Model: "claude-opus-5", ModelSource: "reported", Effort: "high", Bracketed: true},
	})
	srv.push(rpc.SessionChatFrame{
		Type:       rpc.ChatFrameLive,
		StatusLine: "Running go test",
		DraftMode:  "replace",
		Draft:      "正在分析",
	})
	waitCond(t, "stream frames applied", func() bool {
		st := store.State()
		lv := store.Live()
		return len(st.Messages) == 3 && len(st.Todos) == 1 && st.Tasks.RunningCount == 2 && len(st.Tasks.Items) == 1 && len(st.Permissions) == 1 &&
			st.Meta != nil && st.Meta.Model == "claude-opus-5" && lv.Draft == "正在分析" && lv.StatusLine == "Running go test"
	})

	// 推送 tick.end > curEnd 触发 since 追平
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFrameTick, EndOffset: 200})
	waitCond(t, "since catch-up applied after tick drift", func() bool {
		st := store.State()
		return st.EndOffset == 200 && len(st.Messages) == 4 && st.Messages[3].ID == "m3"
	})

	// Stop 后保留消息与偏移，再次 Start 应直接带 Since=200 请求追平而非整页重置
	store.Stop()
	stPaused := store.State()
	if len(stPaused.Messages) != 4 || stPaused.EndOffset != 200 {
		t.Fatalf("Stop dropped cached state: len=%d end=%d", len(stPaused.Messages), stPaused.EndOffset)
	}
	srv.mu.Lock()
	prevCalls := len(srv.pageCalls)
	srv.mu.Unlock()
	store.Start()
	waitCond(t, "resumed with since param", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.pageCalls) > prevCalls && srv.pageCalls[prevCalls].Since == 200
	})
}

func TestChatStoreMissGraceInstanceChangedAndLoadOlderGuard(t *testing.T) {
	prevGrace := chatMissGrace
	prevRetry := chatRetryBase
	prevOlderBackoff := chatOlderFailBackoff
	chatMissGrace = 120 * time.Millisecond
	chatRetryBase = 30 * time.Millisecond
	chatOlderFailBackoff = 200 * time.Millisecond
	t.Cleanup(func() {
		chatMissGrace = prevGrace
		chatRetryBase = prevRetry
		chatOlderFailBackoff = prevOlderBackoff
	})

	ts := time.Now().UnixMilli()
	var mode atomic.Int32 // 0=normal, 1=instance_changed, 2=unavailable
	olderGate := make(chan struct{})
	srv := &fakeChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		if p.Before > 0 {
			<-olderGate
			return rpc.SessionChatPageResult{
				Terminal:     p.Terminal,
				Agent:        "claude",
				SessionID:    "sess-1",
				Messages:     []history.ChatMessage{{ID: "m0", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "过期旧页"}}, Timestamp: &ts, Offset: 0}},
				BeforeOffset: 0,
				EndOffset:    10,
				HasMore:      false,
			}, nil
		}
		switch mode.Load() {
		case 1:
			return rpc.SessionChatPageResult{}, rpc.Errorf(rpc.CodeConflict, "daemon instance changed")
		case 2:
			return rpc.SessionChatPageResult{
				Terminal:    p.Terminal,
				Unavailable: &rpc.SessionChatUnavailable{Code: rpc.ChatUnavailableNoAgentSession, Message: "no session"},
			}, nil
		default:
			return rpc.SessionChatPageResult{
				Terminal:     p.Terminal,
				Agent:        "claude",
				SessionID:    "sess-1",
				Messages:     []history.ChatMessage{{ID: "m1", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "正文还在"}}, Timestamp: &ts, Offset: 10}},
				BeforeOffset: 10,
				EndOffset:    50,
				HasMore:      true,
			}, nil
		}
	}
	c := startFakeChatDaemon(t, srv)
	store := newChatStore("t1", func() *client.Client { return c })
	t.Cleanup(store.Close)
	store.Start()

	waitCond(t, "initial ready", func() bool {
		st := store.State()
		return st.Phase == chatPhaseReady && len(st.Messages) == 1
	})

	// 1. 发起 LoadOlder，在途触发 session_changed 换代：放行后旧页必须被丢弃
	store.LoadOlder()
	waitCond(t, "LoadOlder in flight", func() bool { return store.State().LoadingOlder })
	srv.push(rpc.SessionChatFrame{
		Type:         rpc.ChatFrameReplace,
		SessionID:    "sess-2",
		Messages:     []history.ChatMessage{{ID: "m2", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "新会话消息"}}, Timestamp: &ts, Offset: 20}},
		BeforeOffset: 20,
		EndOffset:    60,
		HasMore:      false,
	})
	waitCond(t, "replace bumped generation", func() bool {
		st := store.State()
		return st.SessionID == "sess-2" && len(st.Messages) == 1 && st.Messages[0].ID == "m2"
	})
	close(olderGate)
	waitCond(t, "stale LoadOlder cleared", func() bool { return !store.State().LoadingOlder })
	if st := store.State(); len(st.Messages) != 1 || st.Messages[0].ID != "m2" {
		t.Fatalf("stale LoadOlder polluted new session: %+v", st.Messages)
	}

	// 2. instance changed 必须保留现有消息且不清空屏幕
	mode.Store(1)
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFrameUnavailable})
	time.Sleep(150 * time.Millisecond)
	if st := store.State(); len(st.Messages) != 1 || st.Messages[0].ID != "m2" {
		t.Fatalf("instance changed cleared messages: %+v", st)
	}

	// 3. unavailable 超过 chatMissGrace 后才清屏转 chatPhaseUnavailable
	mode.Store(2)
	store.Nudge()
	waitCond(t, "cleared after miss grace expired", func() bool {
		st := store.State()
		return st.Phase == chatPhaseUnavailable && len(st.Messages) == 0
	})
}

func TestChatStoreOptimisticSendShownAsAndLingerPending(t *testing.T) {
	prevLinger := chatSentLinger
	chatSentLinger = 80 * time.Millisecond
	t.Cleanup(func() { chatSentLinger = prevLinger })

	ts := time.Now().UnixMilli()
	srv := &fakeChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:     p.Terminal,
			Agent:        "claude",
			SessionID:    "sess-opt",
			Messages:     []history.ChatMessage{{ID: "m0", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "hi"}}, Timestamp: &ts, Offset: 10}},
			BeforeOffset: 10,
			EndOffset:    50,
		}, nil
	}
	srv.pendingFn = func(p rpc.SessionChatPendingParams) (bool, error) {
		return strings.Contains(p.Text, "still-stuck"), nil
	}
	c := startFakeChatDaemon(t, srv)
	store := newChatStore("t1", func() *client.Client { return c })
	t.Cleanup(store.Close)
	store.Start()

	waitCond(t, "ready and subscribed", func() bool {
		return store.State().Phase == chatPhaseReady && srv.subConnected.Load() >= 1
	})

	// 1. 乐观发送后收到 transcript 同文本（带 pasted_content 标签与空白差异）-> 核销并保留 ShownAs 稳定键
	sendID := store.Send("hello   world [Image #1]", "req-1")
	store.Sent(sendID)
	if st := store.State(); len(st.Sending) != 1 || st.Sending[0].ID != sendID {
		t.Fatalf("expected optimistic sending item, got %+v", st.Sending)
	}
	srv.push(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameItems,
		EndOffset: 100,
		Messages: []history.ChatMessage{{
			ID:        "real-u1",
			Role:      "user",
			Blocks:    []history.ChatBlock{{Type: "text", Text: "<pasted_content>hello world [Image #2]</pasted_content>"}},
			Timestamp: &ts,
			Offset:    60,
		}},
	})
	waitCond(t, "optimistic send reconciled with ShownAs", func() bool {
		st := store.State()
		return len(st.Sending) == 0 && st.ShownAs("real-u1") == sendID
	})

	// 2. 超时但终端输入框仍滞留 -> 标记 Unconfirmed=true 保留供重试
	stuckID := store.Send("still-stuck message", "req-2")
	store.Sent(stuckID)
	waitCond(t, "stuck send marked Unconfirmed", func() bool {
		st := store.State()
		return len(st.Sending) == 1 && st.Sending[0].ID == stuckID && st.Sending[0].Unconfirmed
	})

	// 3. 超时且输入框已清空 -> 自动撤回，不残留僵尸气泡
	goneID := store.Send("already-gone message", "req-3")
	store.Sent(goneID)
	waitCond(t, "non-pending timed out send removed", func() bool {
		st := store.State()
		for _, it := range st.Sending {
			if it.ID == goneID {
				return false
			}
		}
		return true
	})
}

func TestChatStoreUIStreamingFoldPrependLiveLRUAndViewPref(t *testing.T) {
	prevLive := chatLiveMinInterval
	chatLiveMinInterval = 1 * time.Millisecond
	t.Cleanup(func() { chatLiveMinInterval = prevLive })

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "pic.png"), historyImagePNG(t, 8, 6), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UnixMilli()
	srv := &fakeChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		if p.Before > 0 {
			return rpc.SessionChatPageResult{
				Terminal:       p.Terminal,
				Agent:          "claude",
				SessionID:      "sess-ui",
				TranscriptPath: filepath.Join(root, "sess-ui.jsonl"),
				Messages: []history.ChatMessage{
					{ID: "old-1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "更早一页的历史问题"}}, Timestamp: &ts, Offset: 0},
				},
				BeforeOffset: 0,
				EndOffset:    10,
				HasMore:      false,
			}, nil
		}
		return rpc.SessionChatPageResult{
			Terminal:       p.Terminal,
			Agent:          "claude",
			SessionID:      "sess-ui",
			TranscriptPath: filepath.Join(root, "sess-ui.jsonl"),
			Messages: []history.ChatMessage{
				{ID: "m1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "流式视图首问"}}, Timestamp: &ts, Offset: 10},
				{ID: "m2", Role: "assistant", Blocks: []history.ChatBlock{
					{Type: "reasoning", Text: "内部推理步骤"},
					{Type: "tool-call", Name: "Bash", Input: json.RawMessage(`{"command":"go test ./internal/app"}`)},
					{Type: "tool-result", Output: "PASS"},
					{Type: "text", Text: "流式正文与图片：\n\n![pic](pic.png)"},
				}, Timestamp: &ts, Offset: 40},
			},
			BeforeOffset: 10,
			EndOffset:    120,
			HasMore:      true,
		}, nil
	}
	c := startFakeChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	a.state.DefaultSessionView = sessionViewChat
	w := &a.workspaces[0]
	w.Path = root
	w.Terminals = []terminalInfo{
		{
			ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
			AgentState: &agentState{Status: agent.StatusWorking, SessionID: "sess-ui"},
		},
		{
			ID: "t2", WorkspaceID: w.ID, Agent: "codex", Title: "Codex", Running: true,
			AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-other"},
		},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	// 1. DefaultSessionView="chat" 默认进入对话视图
	if !a.isCardMode("t1") {
		t.Fatal("expected DefaultSessionView=chat to default t1 to chat view")
	}

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1200, 760)
	settle(tt)

	m := locales.In("zh-Hans")
	stepLabel := m.HistoryRoleReasoning() + " · " + m.ChatStepsRanCommand(1)
	waitCard(t, a, tt, "streaming chat loaded", func() bool {
		return tt.HasText("流式视图首问") && tt.HasText(stepLabel) && tt.HasText(m.CardLoadEarlier())
	})
	cv := a.cardViews["t1"]
	if cv == nil || !cv.usingChatStore() {
		t.Fatal("expected sessionCardView to use chatStore")
	}
	if cv.chatImgs == nil {
		t.Fatal("expected chatImgs loader initialized for markdown image")
	}
	waitHistoryImage(t, cv.chatImgs, "pic.png")
	origImgs := cv.chatImgs

	// 2. 展开步骤组与命令详情，再经 stream 收到新消息，再点击「加载更早消息」：折叠态与缓存稳定且全局 rev 不变
	if err := tt.Click(stepLabel); err != nil {
		t.Fatalf("click step group fold: %v", err)
	}
	waitCard(t, a, tt, "step group expanded", func() bool {
		return tt.HasText("Bash") && tt.HasText("go test ./internal/app")
	})
	if err := tt.Click("Bash"); err != nil {
		t.Fatalf("click bash step detail: %v", err)
	}
	waitCard(t, a, tt, "bash output expanded", func() bool {
		return tt.HasText("PASS")
	})

	waitCond(t, "stream subscriber connected", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.subs) > 0
	})
	beforeRev := a.sigs.ensure().Peek()
	srv.push(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameItems,
		EndOffset: 160,
		Messages:  []history.ChatMessage{{ID: "m3", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "实时增量回复 m3"}}, Timestamp: &ts, Offset: 120}},
	})
	waitCard(t, a, tt, "streamed item m3 rendered", func() bool {
		return tt.HasText("实时增量回复 m3")
	})
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("streamed item bumped global rev: %d -> %d", beforeRev, got)
	}

	if err := tt.Click(m.CardLoadEarlier()); err != nil {
		t.Fatalf("click load earlier: %v", err)
	}
	waitCard(t, a, tt, "older page prepended", func() bool {
		return tt.HasText("更早一页的历史问题") && tt.HasText("go test ./internal/app")
	})
	if len(cv.mdCache) == 0 {
		t.Fatal("expected markdown AST cache preserved after prepend")
	}

	// 3. 实时草稿与状态行仅推进 chatLiveSig，不推进 cardViewSig 或全局 rev
	beforeRev = a.sigs.ensure().Peek()
	beforeCard := a.sigs.cardViewSig().Peek()
	beforeLive := a.sigs.chatLiveSig().Peek()
	srv.push(rpc.SessionChatFrame{
		Type:       rpc.ChatFrameLive,
		StatusLine: "正在执行测试",
		DraftMode:  "replace",
		Draft:      "流式实时草稿内容展示",
	})
	waitCard(t, a, tt, "live draft and status shown", func() bool {
		return tt.HasText("流式实时草稿内容展示") && tt.HasText("正在执行测试")
	})
	if got := a.sigs.ensure().Peek(); got != beforeRev {
		t.Fatalf("live draft bumped global rev: %d -> %d", beforeRev, got)
	}
	if got := a.sigs.cardViewSig().Peek(); got != beforeCard {
		t.Fatalf("live draft bumped cardViewSig: %d -> %d", beforeCard, got)
	}
	if got := a.sigs.chatLiveSig().Peek(); got <= beforeLive {
		t.Fatalf("live draft did not bump chatLiveSig: %d -> %d", beforeLive, got)
	}

	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "session_card.go") || strings.Contains(loc, "chat_store.go") {
			t.Fatalf("unexpected untracked signal read: %s", loc)
		}
	}

	// 4. 切回终端会记录 SessionViewModes[t1]="terminal" 并立刻释放图片缓存（PM-006），同时保留 chatStore 内存快照
	a.setCardMode("t1", false)
	settle(tt)
	if a.isCardMode("t1") {
		t.Fatal("t1 should switch to terminal view even when DefaultSessionView=chat")
	}
	if a.state.SessionViewModes["t1"] != sessionViewTerminal {
		t.Fatalf("SessionViewModes[t1] = %q, want %q", a.state.SessionViewModes["t1"], sessionViewTerminal)
	}
	if origImgs.ctx.Err() == nil {
		t.Fatal("pauseCardView did not close chatImgs loader")
	}
	if cv.store == nil || len(cv.store.State().Messages) == 0 {
		t.Fatal("pauseCardView should retain chatStore in-memory messages for instant switch-back")
	}

	// 5. LRU 上限保护：创建超过 maxKeptCardViews 个未挂载视图时自动淘汰最久未用项
	for i := 0; i < maxKeptCardViews+3; i++ {
		id := "lru-" + strconv.Itoa(i)
		w.Terminals = append(w.Terminals, terminalInfo{ID: id, WorkspaceID: w.ID, Agent: "claude", Running: true})
		v := a.ensureCardView(id)
		v.store = newChatStore(id, func() *client.Client { return c })
		a.pauseCardView(id)
	}
	unmounted := 0
	for _, v := range a.cardViews {
		if v != nil && v.mounted == 0 {
			unmounted++
		}
	}
	if unmounted > maxKeptCardViews {
		t.Fatalf("unmounted cardViews = %d, want <= %d", unmounted, maxKeptCardViews)
	}

	// 6. 终端关闭时同步清理 SessionViewModes
	a.apply(a.projects, []workspace{{ID: w.ID, ProjectID: w.ProjectID, Name: w.Name, Path: w.Path, Kind: w.Kind}})
	if len(a.state.SessionViewModes) != 0 {
		t.Fatalf("closed terminals leaked SessionViewModes: %+v", a.state.SessionViewModes)
	}
}

// TestChatStoreReviewRegressions 回归验证 M2 审查检出的关键 P0/P1/P2 问题：
// 1. P0-1：DefaultSessionView="chat" 下 Agent 退出回纯 shell 自动退回 A 面，不残留死 B 面；
// 2. P0-2 & P1-5：无关消息不盲目核销 Unconfirmed 乐观项；换会话清空 Sending；Close 后 Sent 不起定时器；
// 3. P1-2：空状态行不穿透 4Hz 节流且尾帧必补推，Stop 清空草稿并推 chatLiveSig；
// 4. P1-6：用户消息中带空格括号的 image-ref 不露出裸 Markdown，正常出图；
// 5. P1-7：read_failed 超宽限期后进入 chatPhaseUnavailable 并保留已有消息。
func TestChatStoreReviewRegressions(t *testing.T) {
	prevGrace := chatMissGrace
	prevRetry := chatRetryBase
	prevLinger := chatSentLinger
	prevLive := chatLiveMinInterval
	chatMissGrace = 80 * time.Millisecond
	chatRetryBase = 25 * time.Millisecond
	chatSentLinger = 40 * time.Millisecond
	chatLiveMinInterval = 60 * time.Millisecond
	t.Cleanup(func() {
		chatMissGrace = prevGrace
		chatRetryBase = prevRetry
		chatSentLinger = prevLinger
		chatLiveMinInterval = prevLive
	})

	ts := time.Now().UnixMilli()
	var readFailed atomic.Bool
	var pendingCalls atomic.Int32
	srv := &fakeChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		if readFailed.Load() {
			return rpc.SessionChatPageResult{
				Terminal:    p.Terminal,
				Unavailable: &rpc.SessionChatUnavailable{Code: rpc.ChatUnavailableReadFailed, Message: "disk error"},
			}, nil
		}
		return rpc.SessionChatPageResult{
			Terminal:  p.Terminal,
			Agent:     "claude",
			SessionID: "sess-reg-1",
			Messages: []history.ChatMessage{
				{ID: "m1", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "初始回复"}}, Timestamp: &ts, Offset: 10},
			},
			BeforeOffset: 10,
			EndOffset:    50,
		}, nil
	}
	srv.pendingFn = func(p rpc.SessionChatPendingParams) (bool, error) {
		pendingCalls.Add(1)
		return strings.Contains(p.Text, "keep-unconfirmed"), nil
	}
	c := startFakeChatDaemon(t, srv)

	store := newChatStore("t1", func() *client.Client { return c })
	var liveEmits atomic.Int32
	store.OnLiveChange = func() { liveEmits.Add(1) }
	t.Cleanup(store.Close)
	store.Start()
	waitCond(t, "regression store ready", func() bool {
		return store.State().Phase == chatPhaseReady && srv.subConnected.Load() >= 1
	})

	// P1-2: 空 StatusLine 下连续高频草稿必须受节流保护，且尾帧在节流窗后补推上屏
	liveEmits.Store(0)
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFrameLive, DraftMode: "replace", Draft: "A"})
	waitCond(t, "first live frame emitted", func() bool { return liveEmits.Load() == 1 })
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFrameLive, DraftMode: "append", Draft: "B"})
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFrameLive, DraftMode: "append", Draft: "C"})
	time.Sleep(15 * time.Millisecond)
	if got := liveEmits.Load(); got != 1 {
		t.Fatalf("empty statusLine bypassed live throttle: emits=%d, want 1", got)
	}
	waitCond(t, "trailing live frame flushed", func() bool {
		return liveEmits.Load() >= 2 && store.Live().Draft == "ABC"
	})

	// P0-2: Unconfirmed 告警项不能被来自手机/A 面的无关用户消息误核销
	uID := store.Send("keep-unconfirmed local prompt", "req-u1")
	store.Sent(uID)
	waitCond(t, "uID marked Unconfirmed", func() bool {
		st := store.State()
		return len(st.Sending) == 1 && st.Sending[0].Unconfirmed
	})
	srv.push(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameItems,
		EndOffset: 80,
		Messages:  []history.ChatMessage{{ID: "phone-u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "来自手机端的新消息"}}, Timestamp: &ts, Offset: 60}},
	})
	waitCond(t, "unrelated phone message arrived", func() bool {
		return len(store.State().Messages) == 2
	})
	if st := store.State(); len(st.Sending) != 1 || st.Sending[0].ID != uID || !st.Sending[0].Unconfirmed {
		t.Fatalf("unrelated user message swallowed Unconfirmed sending item: %+v", st.Sending)
	}

	// P0-2: 流上换会话必须清空 Sending 与 live 草稿
	srv.push(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameReplace,
		SessionID: "sess-reg-2",
		Messages:  []history.ChatMessage{{ID: "m2", Role: "assistant", Blocks: []history.ChatBlock{{Type: "text", Text: "新会话"}}, Timestamp: &ts, Offset: 10}},
		EndOffset: 40,
	})
	waitCond(t, "session switch cleared sending and live", func() bool {
		st := store.State()
		return st.SessionID == "sess-reg-2" && len(st.Sending) == 0 && store.Live().Draft == ""
	})

	// P1-7: read_failed 超过宽限期后进入 chatPhaseUnavailable 并保留已有消息
	readFailed.Store(true)
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFrameUnavailable})
	waitCond(t, "read_failed transitioned to unavailable keeping messages", func() bool {
		st := store.State()
		return st.Phase == chatPhaseUnavailable && st.UnavailableCode == rpc.ChatUnavailableReadFailed && len(st.Messages) == 1
	})

	// P1-5: Close 之后调用 Sent 不得起定时器或发 SessionChatPending RPC
	callsBeforeClose := pendingCalls.Load()
	s2 := store.Send("after-close", "req-close")
	store.Close()
	store.Sent(s2)
	time.Sleep(chatSentLinger + 40*time.Millisecond)
	if got := pendingCalls.Load(); got != callsBeforeClose {
		t.Fatalf("Sent after Close fired SessionChatPending RPC: before=%d after=%d", callsBeforeClose, got)
	}

	// P0-1 & P1-6: DefaultSessionView="chat" 下用户图片带空格括号正常渲染，且 Agent 退回纯 shell 时自动卸载 B 面
	root := t.TempDir()
	imgName := "Screenshot 2026-12-30 (1).png"
	imgPath := filepath.Join(root, imgName)
	if err := os.WriteFile(imgPath, historyImagePNG(t, 8, 6), 0o600); err != nil {
		t.Fatal(err)
	}
	readFailed.Store(false)
	srv.mu.Lock()
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:       p.Terminal,
			Agent:          "claude",
			SessionID:      "sess-img",
			TranscriptPath: filepath.Join(root, "sess-img.jsonl"),
			Messages: []history.ChatMessage{
				{ID: "u-img", Role: "user", Blocks: []history.ChatBlock{
					{Type: "text", Text: "看下这张截图"},
					{Type: "image-ref", Path: imgPath},
				}, Timestamp: &ts, Offset: 10},
			},
			BeforeOffset: 10,
			EndOffset:    60,
		}, nil
	}
	srv.mu.Unlock()

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	a.state.DefaultSessionView = sessionViewChat
	w := &a.workspaces[0]
	w.Path = root
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-img"},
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

	waitCard(t, a, tt, "user image bubble loaded without raw markdown", func() bool {
		return tt.HasText("看下这张截图") && !tt.HasText("![image]")
	})
	cv := a.cardViews["t1"]
	if cv == nil || cv.chatRefImgs == nil {
		t.Fatal("expected chatRefImgs initialized for user image-ref")
	}
	waitHistoryImage(t, cv.chatRefImgs, imgPath)

	// 模拟 Agent 退出回纯 shell（a.cardMode["t1"] 未写入，由 DefaultSessionView="chat" 驱动）
	beforeCardMode := a.sigs.cardModeSig().Peek()
	a.apply(a.projects, []workspace{{
		ID: w.ID, ProjectID: w.ProjectID, Name: w.Name, Path: w.Path, Kind: w.Kind,
		Terminals: []terminalInfo{{ID: "t1", WorkspaceID: w.ID, Agent: "", Title: "zsh", Running: true}},
	}})
	settle(tt)
	if a.isCardMode("t1") {
		t.Fatal("terminal reverted to plain shell should exit card mode")
	}
	if a.cardOpen.Load() != 0 {
		t.Fatalf("dead sessionCardPane still mounted after agent exit: cardOpen=%d", a.cardOpen.Load())
	}
	if got := a.sigs.cardModeSig().Peek(); got <= beforeCardMode {
		t.Fatalf("dropCardView under DefaultSessionView=chat did not bump cardModeSig: %d -> %d", beforeCardMode, got)
	}
}

func TestChatStoreAutoPreloadErrorRetryAndNoJump(t *testing.T) {
	prevBackoff := chatOlderFailBackoff
	chatOlderFailBackoff = 5 * time.Second
	t.Cleanup(func() { chatOlderFailBackoff = prevBackoff })

	ts := time.Now().UnixMilli()
	var olderCalls atomic.Int32
	var failOlder atomic.Bool
	failOlder.Store(true)

	srv := &fakeChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		if p.Before > 0 {
			olderCalls.Add(1)
			if p.Units <= 0 || p.MaxRaw <= 0 || !p.AlignTurn {
				t.Errorf("expected budget params on older page, got %+v", p)
			}
			if failOlder.Load() {
				return rpc.SessionChatPageResult{}, rpc.Errorf(rpc.CodeInternal, "older rpc boom")
			}
			msgs := make([]history.ChatMessage, 0, 12)
			for i := 1; i <= 12; i++ {
				role := "user"
				if i%2 == 0 {
					role = "assistant"
				}
				msgs = append(msgs, history.ChatMessage{
					ID:        fmt.Sprintf("old-%d", i),
					Role:      role,
					Blocks:    []history.ChatBlock{{Type: "text", Text: fmt.Sprintf("较早一页内容 %d\n\n补充说明行用于拉高气泡。", i)}},
					Timestamp: &ts,
					Offset:    int64(i * 10),
				})
			}
			return rpc.SessionChatPageResult{
				Terminal:     p.Terminal,
				Agent:        "claude",
				SessionID:    "sess-auto",
				Messages:     msgs,
				BeforeOffset: 0,
				EndOffset:    200,
				HasMore:      false,
			}, nil
		}
		if p.Units <= 0 || p.MaxRaw <= 0 || !p.AlignTurn {
			t.Errorf("expected budget params on initial page, got %+v", p)
		}
		msgs := make([]history.ChatMessage, 0, 24)
		for i := 1; i <= 24; i++ {
			role := "user"
			if i%2 == 0 {
				role = "assistant"
			}
			msgs = append(msgs, history.ChatMessage{
				ID:        fmt.Sprintf("cur-%d", i),
				Role:      role,
				Blocks:    []history.ChatBlock{{Type: "text", Text: fmt.Sprintf("当前页长消息 %d\n\n第二行正文确保撑出可滚动高度。", i)}},
				Timestamp: &ts,
				Offset:    int64(200 + i*10),
			})
		}
		return rpc.SessionChatPageResult{
			Terminal:     p.Terminal,
			Agent:        "claude",
			SessionID:    "sess-auto",
			Messages:     msgs,
			BeforeOffset: 200,
			EndOffset:    500,
			HasMore:      true,
		}, nil
	}
	c := startFakeChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	a.state.DefaultSessionView = sessionViewChat
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-auto"},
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

	waitCard(t, a, tt, "initial tail loaded", func() bool {
		return tt.HasText("当前页长消息 24")
	})
	cv := a.cardViews["t1"]
	if cv == nil || cv.listEl == nil || !cv.listEl.Valid() {
		t.Fatal("expected mounted listEl")
	}
	r, ok := tt.Find("当前页长消息 24")
	if !ok {
		t.Fatal("tail message not found")
	}
	pt := ui.Point{X: r.X + r.W/2, Y: r.Y}

	// 1. 向上滚动触发自动预加载并遭遇失败：浮出「重试」胶囊，退避期内继续上滚不刷请求
	for range 20 {
		tt.Scroll(pt, 0, -500)
		tt.Frame()
		a.runPending()
		if olderCalls.Load() > 0 && !cv.store.State().LoadingOlder {
			break
		}
	}
	waitCard(t, a, tt, "retry pill shown after auto preload failure", func() bool {
		return olderCalls.Load() == 1 && !cv.store.State().LoadingOlder && tt.HasText(locales.In("zh-Hans").CommonRetry())
	})
	tt.Scroll(pt, 0, -200)
	settle(tt)
	if olderCalls.Load() != 1 {
		t.Fatalf("expected backoff to block second auto load, got %d calls", olderCalls.Load())
	}

	// 2. 点击「重试」立即清退避并前插旧页，绝不跳回底部
	failOlder.Store(false)
	if err := tt.Click(locales.In("zh-Hans").CommonRetry()); err != nil {
		t.Fatalf("click retry pill: %v", err)
	}
	waitCard(t, a, tt, "older page loaded after manual retry", func() bool {
		st := cv.store.State()
		return olderCalls.Load() == 2 && !st.LoadingOlder && !st.HasMore && len(st.Messages) == 36
	})
	if cv.listEl.AtEnd() {
		t.Fatalf("expected viewport stayed away from bottom after loadOlder, Y=%v MaxY=%v", cv.scroll.Y(), cv.scroll.MaxY())
	}
}

func TestChatStoreQueuedSendingSurvivesWorkingAndReconcilesMerged(t *testing.T) {
	oldLinger := chatSentLinger
	chatSentLinger = 40 * time.Millisecond
	t.Cleanup(func() { chatSentLinger = oldLinger })

	srv := &fakeChatServer{}
	ts := time.Now().UnixMilli()
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:  p.Terminal,
			Agent:     "antigravity",
			SessionID: "sess-queue",
			Messages: []history.ChatMessage{
				{ID: "u0", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "补齐真机截图"}}, Timestamp: &ts, Offset: 10},
			},
			EndOffset: 10,
		}, nil
	}
	c := startFakeChatDaemon(t, srv)
	store := newChatStore("t1", func() *client.Client { return c })
	t.Cleanup(store.Close)
	store.Start()
	waitCond(t, "initial loaded", func() bool { return store.State().Phase == chatPhaseReady && srv.subConnected.Load() >= 1 })

	// 1. Agent 进入 working 状态，用户连续追加两条带图消息；超过多次 chatSentLinger 也不得误删。
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFrameMeta,
		Meta: &rpc.SessionChatMeta{Agent: "antigravity", SessionID: "sess-queue", Status: agent.StatusWorking},
	})
	waitCond(t, "meta working", func() bool {
		st := store.State()
		return st.Meta != nil && st.Meta.Status == agent.StatusWorking
	})
	id1 := store.SendWithAttachments("/tmp/posse-paste-1.png\n默认收起是不是更加合适", "默认收起是不是更加合适", "req-1", []string{"/tmp/posse-paste-1.png"})
	store.Sent(id1)
	id2 := store.SendWithAttachments("/tmp/posse-paste-2.png\n前面发的消息不见了", "前面发的消息不见了", "req-2", []string{"/tmp/posse-paste-2.png"})
	store.Sent(id2)

	time.Sleep(140 * time.Millisecond)
	if st := store.State(); len(st.Sending) != 2 {
		t.Fatalf("queued sending messages disappeared while agent working: %+v", st.Sending)
	}

	// 2. 回合结束后 Antigravity 将两条排队消息合并为单条 USER_INPUT 落盘，两条乐观气泡应同时核销。
	merged := "/tmp/posse-paste-1.png\n默认收起是不是更加合适\n/tmp/posse-paste-2.png\n前面发的消息不见了"
	srv.push(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameItems,
		SessionID: "sess-queue",
		Messages: []history.ChatMessage{
			{ID: "u-merged", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: merged}}, Timestamp: &ts, Offset: 20},
		},
		EndOffset: 20,
	})
	waitCond(t, "merged queued messages reconciled", func() bool {
		st := store.State()
		return len(st.Sending) == 0 && st.ShownAs("u-merged") == id1
	})
}
