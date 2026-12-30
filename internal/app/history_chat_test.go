package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func sampleM7HistoryChat(t0 time.Time) (older []history.ChatMessage, tail []history.ChatMessage, flat []history.Message) {
	ts := func(sec int) *int64 {
		v := t0.Add(time.Duration(sec) * time.Second).UnixMilli()
		return &v
	}
	older = []history.ChatMessage{
		{
			ID:        "h-u0",
			Role:      "user",
			Timestamp: ts(-120),
			Blocks:    []history.ChatBlock{{Type: "text", Text: "更早一轮：确认构建环境与 Go 版本。"}},
		},
		{
			ID:        "h-a0",
			Role:      "assistant",
			Timestamp: ts(-105),
			Blocks:    []history.ChatBlock{{Type: "text", Text: "已确认环境为 Go 1.27.4，可以开始排查历史视图渲染。"}},
		},
	}
	tail = []history.ChatMessage{
		{
			ID:        "h-u1",
			Role:      "user",
			Timestamp: ts(0),
			Blocks:    []history.ChatBlock{{Type: "text", Text: "把历史详情页、工作区历史标签和休眠预览都同步到新版步骤时间线与红绿 Diff。"}},
		},
		{
			ID:        "h-a1",
			Role:      "assistant",
			Timestamp: ts(6),
			Blocks: []history.ChatBlock{
				{Type: "reasoning", Text: "三处历史视图都汇聚在 `renderTranscript`，统一复用 `buildChatTranscriptModel` 即可零分叉。"},
				{Type: "tool-call", CallID: "hc1", Name: "Read", Input: json.RawMessage(`{"file_path":"internal/app/history.go"}`)},
				{Type: "tool-result", CallID: "hc1", Output: "package app\n// renderTranscript"},
				{Type: "tool-call", CallID: "hc2", Name: "Edit", Input: json.RawMessage(`{"file_path":"internal/app/history.go","old_string":"a.thinkRun(d, it.tools, expanded)\na.toolRun(d, it.tools, expanded)","new_string":"if len(d.ChatMessages) > 0 {\n\ta.renderHistoryChatTranscript(pane, d, tools, scroll, placed, hitSeq, query, imageReq)\n\treturn\n}"}`)},
				{Type: "tool-result", CallID: "hc2", Output: "edited"},
				{Type: "tool-call", CallID: "hc3", Name: "Agent", Input: json.RawMessage(`{"description":"检查休眠预览与子会话跳转","prompt":"check parked preview"}`)},
				{Type: "tool-result", CallID: "hc3", Output: "subagent child-sub-1 finished cleanly"},
				{Type: "tool-call", CallID: "hc4", Name: "Bash", Input: json.RawMessage(`{"command":["bash","-lc","go test -race -p 1 ./internal/app -run TestHistory"]}`)},
				{Type: "tool-result", CallID: "hc4", Output: "PASS\nok  \tposse/internal/app\t4.12s"},
			},
		},
		{
			ID:        "h-a2",
			Role:      "assistant",
			Timestamp: ts(26),
			Blocks:    []history.ChatBlock{{Type: "text", Text: "已完成三处只读历史视图迁移，可点击 [internal/app/history.go](history.go:1) 直达编辑器，并支持搜索关键词命中定位 `renderHistoryChatTranscript`。"}},
		},
		{
			ID:        "h-u2",
			Role:      "user",
			Timestamp: ts(45),
			Blocks:    []history.ChatBlock{{Type: "text", Text: "确认只读历史页不展示引用按钮，且保留打开子会话入口。"}},
		},
		{
			ID:        "h-a3",
			Role:      "assistant",
			Timestamp: ts(64),
			Blocks: []history.ChatBlock{
				{Type: "tool-call", CallID: "hc5", Name: "Bash", Input: json.RawMessage(`{"command":"go vet ./... && go tool mygo vet"}`)},
				{Type: "tool-result", CallID: "hc5", Output: "ok"},
				{Type: "text", Text: "已核验：只读历史页隐藏引用按钮、保留复制与耗时尾注，并在步骤组旁展示子会话跳转按钮。"},
			},
		},
	}
	flat = []history.Message{
		{Seq: 0, Role: "user", At: t0, Text: "把历史详情页、工作区历史标签和休眠预览都同步到新版步骤时间线与红绿 Diff。"},
		{Seq: 1, Role: "tool", At: t0.Add(6 * time.Second), Text: "Agent child-sub-1", Child: "child-sub-1", ChildPath: "/tmp/child-sub-1.jsonl"},
		{Seq: 2, Role: "assistant", At: t0.Add(26 * time.Second), Text: "已完成三处只读历史视图迁移，可点击 internal/app/history.go 直达编辑器，并支持搜索关键词命中定位 renderHistoryChatTranscript。"},
		{Seq: 3, Role: "user", At: t0.Add(45 * time.Second), Text: "确认只读历史页不展示引用按钮，且保留打开子会话入口。"},
		{Seq: 4, Role: "assistant", At: t0.Add(64 * time.Second), Text: "已核验：只读历史页隐藏引用按钮、保留复制与耗时尾注，并在步骤组旁展示子会话跳转按钮。"},
	}
	return older, tail, flat
}

func TestHistoryChatUIThreeEntryPointsAndInteractions(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 14, 30, 0, 0, time.UTC)
	olderMsgs, tailMsgs, flatMsgs := sampleM7HistoryChat(t0)

	wsDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(wsDir, "history.go"), []byte("package app\n"), 0o644)

	mainSess := history.Session{
		Agent:     "codex",
		ID:        "sess-m7-hist",
		Path:      filepath.Join(wsDir, "sess-m7-hist.jsonl"),
		Title:     "历史页同步新版步骤时间线与 Diff",
		Cwd:       wsDir,
		Branch:    "feat/session-refactor",
		Model:     "gpt-5.3-codex",
		UpdatedAt: t0.Add(64 * time.Second),
		Messages:  7,
	}
	childSess := history.Session{
		Agent:     "codex",
		ID:        "child-sub-1",
		Path:      "/tmp/child-sub-1.jsonl",
		Title:     "子会话：休眠预览核查",
		Cwd:       wsDir,
		UpdatedAt: t0.Add(20 * time.Second),
		Messages:  2,
	}

	var loadOlderCalls atomic.Int32
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"history.list": func(ctx context.Context, raw json.RawMessage) (any, error) {
			return map[string]any{
				"sessions": []history.Session{mainSess},
				"status": historyStatus{
					Sessions: 1,
					Messages: 7,
					ByAgent:  map[string]int{"codex": 1},
				},
			}, nil
		},
		"history.show": func(ctx context.Context, raw json.RawMessage) (any, error) {
			var p struct {
				Session    string `json:"session"`
				Path       string `json:"path"`
				Chat       bool   `json:"chat"`
				ChatBefore int64  `json:"chatBefore"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.Session == childSess.ID || p.Path == childSess.Path {
				ts := t0.Add(20 * time.Second).UnixMilli()
				return map[string]any{
					"session":  childSess,
					"messages": []history.Message{{Seq: 0, Role: "assistant", Text: "子会话结构化正文已就绪。", At: t0.Add(20 * time.Second)}},
					"chatMessages": []history.ChatMessage{{
						ID:        "c-a1",
						Role:      "assistant",
						Timestamp: &ts,
						Blocks:    []history.ChatBlock{{Type: "text", Text: "子会话结构化正文已就绪。"}},
					}},
				}, nil
			}
			if p.Chat && p.ChatBefore > 0 {
				loadOlderCalls.Add(1)
				return map[string]any{
					"session":          mainSess,
					"chatMessages":     olderMsgs,
					"chatBeforeOffset": int64(0),
					"chatEndOffset":    int64(100),
					"chatHasMore":      false,
				}, nil
			}
			return map[string]any{
				"session":          mainSess,
				"messages":         flatMsgs,
				"chatMessages":     tailMsgs,
				"chatBeforeOffset": int64(120),
				"chatEndOffset":    int64(600),
				"chatHasMore":      true,
				"context":          &history.Context{Used: 38000, Window: 200000},
			}, nil
		},
	})

	a := previewApp(t)
	a.c = c
	a.tasks = nil
	a.indexTasks()
	a.roles.loaded = true
	a.lark.loaded = true
	w := &a.workspaces[0]
	w.Name = "posse"
	w.Path = wsDir
	w.Terminals = []terminalInfo{
		{
			ID: "t_parked", WorkspaceID: w.ID, Agent: "codex", Title: "休眠中的历史同步会话",
			Pinned: true, Parked: true, Dir: wsDir,
			AgentState: &agentState{Status: agent.StatusIdle, SessionID: mainSess.ID},
		},
		{ID: "t_shell", WorkspaceID: w.ID, Title: "终端", Running: true, Dir: wsDir},
	}
	a.indexWorkspaces()
	a.activeTerm[w.ID] = "t_shell"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1360, 840)
	tt.SetDark(true)
	m := locales.In("zh-Hans")

	// === 1. 全局历史页（含搜索命中定位、步骤组展开、红绿 Diff、改动文件卡、打开子会话、加载更早消息、⌘F） ===
	a.selected = historyBoardID
	a.setHistoryVisible(true)
	a.history.resQuery = "renderHistoryChatTranscript"
	a.selectSession(mainSess, 2)
	settle(tt)

	waitCard(t, a, tt, "global history structured chat loaded", func() bool {
		return tt.HasText("已核验：只读历史页隐藏引用按钮") && tt.HasText("+4") && tt.HasText("−2") && tt.HasText(m.HistoryOpenSubagent())
	})
	d := a.history.detail
	if d == nil || d.chatView == nil {
		t.Fatal("expected historyDetail.chatView initialized")
	}
	if d.chatView.historyHitRowID == "" {
		t.Fatal("expected search hitSeq=2 mapped to historyHitRowID")
	}
	// 只读历史视图不得出现引用按钮（iconReply / ChatActionQuote）
	if _, ok := tt.Find(m.ChatActionQuote()); ok {
		t.Fatal("read-only history view should not render Quote button")
	}

	// 展开首轮步骤组 + Edit Diff，确认红绿 Diff 与剥壳命令正常显示
	for id, g := range d.chatView.chatModel.Groups {
		if len(g.Items) >= 4 {
			if d.chatView.opened == nil {
				d.chatView.opened = map[string]bool{}
			}
			d.chatView.opened[id] = true
			if d.chatView.toolOpened == nil {
				d.chatView.toolOpened = map[string]bool{}
			}
			for _, it := range g.Items {
				if it.ToolName == "Edit" {
					d.chatView.toolOpened[it.ID] = true
				}
			}
		}
	}
	d.chatView.notifyDirty(a)
	settle(tt)
	if !tt.HasText("go test -race -p 1 ./internal/app -run TestHistory") {
		t.Fatalf("expected stripped bash command in history step group, texts=%v", tt.Texts())
	}

	shotDir := os.Getenv("POSSE_M7_SHOWCASE_DIR")
	if shotDir != "" {
		if d.chatView.listEl != nil && d.chatView.listEl.Valid() {
			d.chatView.listEl.ScrollTo(1, style.Start)
			settle(tt)
		}
		saveCardPNG(t, tt, filepath.Join(shotDir, "01_m7_global_history_dark.png"))
	}

	// 切换浅色 + 展开本轮改动文件卡 + 打开页内 ⌘F 查找栏
	tt.SetDark(false)
	if d.chatView.changedOpen == nil {
		d.chatView.changedOpen = map[string]bool{}
	}
	d.chatView.changedOpen["h-a2"] = true
	d.chatView.findQuery = "history.go"
	a.openChatFind(d.chatView)
	a.recomputeChatFind(d.chatView, true, false)
	d.chatView.bumpFind()
	d.chatView.notifyDirty(a)
	waitCard(t, a, tt, "history light find bar and changed files", func() bool {
		return tt.HasText("1/2") || tt.HasText("1/3")
	})
	if shotDir != "" {
		tt.Advance(200 * time.Millisecond)
		settle(tt)
		saveCardPNG(t, tt, filepath.Join(shotDir, "02_m7_global_history_light.png"))
	}
	a.closeChatFind(d.chatView)
	tt.SetDark(true)
	settle(tt)

	// 点击顶部「加载更早消息」验证历史旧页前插与翻页状态更新
	if d.chatView.listEl != nil && d.chatView.listEl.Valid() {
		d.chatView.listEl.ScrollTo(0, style.Start)
		settle(tt)
	}
	if err := tt.Click(m.CardLoadEarlier()); err != nil {
		t.Fatalf("click load earlier in history: %v (texts=%v)", err, tt.Texts())
	}
	waitCard(t, a, tt, "older history messages prepended", func() bool {
		return loadOlderCalls.Load() == 1 && tt.HasText("更早一轮：确认构建环境与 Go 版本。") && !d.ChatHasMore
	})

	// 勾选「显示工具调用」一键展开所有步骤组
	a.history.tools = true
	a.markDirty()
	settle(tt)
	if !tt.HasText("go vet ./... && go tool mygo vet") {
		t.Fatalf("expected HistoryShowToolCalls=true to expand all step groups, texts=%v", tt.Texts())
	}

	// === 2. 工作区历史标签（含子会话跳转） ===
	a.setHistoryVisible(false)
	a.selected = w.ID
	a.openHistoryTab(w, mainSess, nil, "", true)
	settle(tt)
	waitCard(t, a, tt, "workspace history tab structured chat loaded", func() bool {
		return tt.HasText("已完成三处只读历史视图迁移") && tt.HasText(m.HistoryOpenSubagent())
	})
	if curDoc := a.filesFor(w).cur; curDoc != nil && curDoc.hist != nil && curDoc.hist.detail != nil && curDoc.hist.detail.chatView != nil {
		hcv := curDoc.hist.detail.chatView
		for id, g := range hcv.chatModel.Groups {
			if len(g.Items) >= 4 {
				if hcv.opened == nil {
					hcv.opened = map[string]bool{}
				}
				hcv.opened[id] = true
				if hcv.toolOpened == nil {
					hcv.toolOpened = map[string]bool{}
				}
				for _, it := range g.Items {
					if it.ToolName == "Edit" {
						hcv.toolOpened[it.ID] = true
					}
				}
			}
		}
		hcv.notifyDirty(a)
		settle(tt)
		if shotDir != "" {
			if hcv.listEl != nil && hcv.listEl.Valid() {
				hcv.listEl.ScrollTo(1, style.Start)
				settle(tt)
			}
			saveCardPNG(t, tt, filepath.Join(shotDir, "03_m7_workspace_history_tab_dark.png"))
		}
	}
	// 点击「打开子会话」应在工作区历史标签直接打开子会话的新版对话流
	if err := tt.Click(m.HistoryOpenSubagent()); err != nil {
		t.Fatalf("click open subagent in workspace history tab: %v", err)
	}
	waitCard(t, a, tt, "child subagent session opened in workspace tab", func() bool {
		return tt.HasText("子会话结构化正文已就绪。")
	})

	// === 3. 休眠固定会话预览 ===
	a.previewParked(w.ID, w.Terminals[0])
	settle(tt)
	waitCard(t, a, tt, "parked session preview structured chat loaded", func() bool {
		return a.parkedPreview.detail != nil && a.parkedPreview.detail.chatView != nil &&
			tt.HasText(m.HistoryContinueInPosse()) && tt.HasText("已完成三处只读历史视图迁移")
	})
	pcv := a.parkedPreview.detail.chatView
	for id, g := range pcv.chatModel.Groups {
		if len(g.Items) >= 4 {
			if pcv.opened == nil {
				pcv.opened = map[string]bool{}
			}
			pcv.opened[id] = true
			if pcv.toolOpened == nil {
				pcv.toolOpened = map[string]bool{}
			}
			for _, it := range g.Items {
				if it.ToolName == "Edit" {
					pcv.toolOpened[it.ID] = true
				}
			}
		}
	}
	pcv.notifyDirty(a)
	settle(tt)
	if shotDir != "" {
		if pcv.listEl != nil && pcv.listEl.Valid() {
			pcv.listEl.ScrollTo(1, style.Start)
			settle(tt)
		}
		saveCardPNG(t, tt, filepath.Join(shotDir, "04_m7_parked_preview_dark.png"))
	}

	// 验证零 Untracked 信号读取
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "history_chat.go") ||
			strings.Contains(loc, "session_card.go") ||
			strings.Contains(loc, "session_chat_steps.go") ||
			strings.Contains(loc, "session_chat_overlays.go") ||
			strings.Contains(loc, "session_chat_m5.go") {
			t.Fatalf("unexpected untracked signal read in M7 history chat: %s", loc)
		}
	}
}

func TestHistoryChatLegacyFallbackWhenNoChatMessages(t *testing.T) {
	a := previewApp(t)
	now := time.Now()
	d := &historyDetail{
		Session: history.Session{Agent: "claude", ID: "old-1", Path: "/tmp/old-1.jsonl", Title: "旧服务端会话", UpdatedAt: now, Messages: 2},
		Messages: []history.Message{
			{Seq: 0, Role: "user", Text: "旧服务端提问", At: now},
			{Seq: 1, Role: "assistant", Text: "旧服务端回退正文", At: now},
		},
	}
	scroll := ui.NewScrollState()
	tools, placed := false, false
	tt := newTester(func() {
		a.renderSessionDetail(d, &tools, scroll, &placed, -1, "", 1, nil, nil)
	}, 960, 640)
	settle(tt)
	if !tt.HasText("旧服务端提问") || !tt.HasText("旧服务端回退正文") {
		t.Fatalf("expected legacy fallback transcript when ChatMessages is empty, texts=%v", tt.Texts())
	}
	if d.chatView != nil {
		t.Fatal("legacy fallback should not instantiate chatView")
	}
}

func TestHistoryChatM7CarbonReviewRegressions(t *testing.T) {
	// P1-1: NUL 字节不得触发 markRanges 死循环
	if got := markRanges("hello panic world", []string{"", "panic", ""}); len(got) != 1 {
		t.Fatalf("markRanges with empty words = %+v, want 1 match", got)
	}
	if got := queryWords("panic\x00\x00foo"); len(got) != 1 || got[0] != "panicfoo" {
		t.Fatalf("queryWords NUL strip = %+v", got)
	}

	t0 := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	ts := func(sec int) *int64 {
		v := t0.Add(time.Duration(sec) * time.Second).UnixMilli()
		return &v
	}

	// P1-2 & P1-5: 长会话未加载早期子会话落入 unmatchedSubagents；早期搜索命中不误高亮尾页同词消息
	d := &historyDetail{
		Session: history.Session{Agent: "codex", ID: "long-1", Path: "/tmp/long-1.jsonl", UpdatedAt: t0},
		Messages: []history.Message{
			{Seq: 0, Role: "tool", At: t0.Add(-2 * time.Hour), Text: "Agent old-sub", Child: "old-sub-id", ChildPath: "/tmp/old-sub.jsonl"},
			{Seq: 1, Role: "assistant", At: t0.Add(-2 * time.Hour), Text: "早期段落提到 sharedtoken 的根因"},
		},
		ChatMessages: []history.ChatMessage{
			{ID: "u1", Role: "user", Timestamp: ts(0), Blocks: []history.ChatBlock{{Type: "text", Text: "尾页提问"}}},
			{ID: "a1", Role: "assistant", Timestamp: ts(5), Blocks: []history.ChatBlock{
				{Type: "tool-call", CallID: "c1", Name: "Read", Input: json.RawMessage(`{"file_path":"a.go"}`)},
				{Type: "tool-result", CallID: "c1", Output: "ok"},
				{Type: "text", Text: "尾页回复也出现 sharedtoken 但不是早期命中"},
			}},
		},
		ChatBefore:  500,
		ChatEnd:     900,
		ChatHasMore: true,
	}
	st := chatStoreState{Messages: d.ChatMessages}
	model := buildChatTranscriptModel(&st, false)
	mapped, unmatched := mapHistorySubagents(d, model)
	if len(mapped) != 0 || len(unmatched) != 1 || unmatched[0].Child != "old-sub-id" {
		t.Fatalf("early unloaded subagent mis-attached: mapped=%+v unmatched=%+v", mapped, unmatched)
	}
	if hitID := resolveHistoryHitRow(d, model, 1, []string{"sharedtoken"}); hitID != "" {
		t.Fatalf("early hit outside loaded tail should not mis-highlight tail row %q", hitID)
	}

	// P0-1: 后台 15s 重载：内容未变原地保留旧页、查找栏和 tools=true 手动折叠态；内容增长时合并保留早期前缀与折叠态
	a := previewApp(t)
	cv := d.ensureChatView(a, ui.NewScrollState())
	cv.defaultExpandSteps = true
	cv.defaultExpandInited = true
	cv.opened = map[string]bool{"g1": false}
	cv.findOpen = true
	cv.findQuery = "sharedtoken"

	sameReload := &historyDetail{
		Session:      d.Session,
		Messages:     d.Messages,
		ChatMessages: d.ChatMessages[1:], // 模拟 15s 轮询只拉回尾页
		ChatEnd:      d.ChatEnd,
		Terminal:     "t_live",
	}
	if !d.applyReload(sameReload) {
		t.Fatal("expected unchanged reload to update in place")
	}
	if len(d.ChatMessages) != 2 || d.Terminal != "t_live" || !d.chatView.findOpen || d.chatView.opened["g1"] != false {
		t.Fatalf("in-place reload corrupted state: msgs=%d term=%q findOpen=%v opened=%+v", len(d.ChatMessages), d.Terminal, d.chatView.findOpen, d.chatView.opened)
	}

	grown := &historyDetail{
		Session:  history.Session{Agent: "codex", ID: "long-1", Path: "/tmp/long-1.jsonl", UpdatedAt: t0.Add(time.Minute)},
		Messages: append(d.Messages, history.Message{Seq: 2, Role: "assistant", At: t0.Add(time.Minute), Text: "新增消息"}),
		ChatMessages: []history.ChatMessage{
			d.ChatMessages[1],
			{ID: "a2", Role: "assistant", Timestamp: ts(60), Blocks: []history.ChatBlock{{Type: "text", Text: "新增消息"}}},
		},
		ChatBefore:  700,
		ChatEnd:     1100,
		ChatHasMore: true,
	}
	grown.mergeReloadFrom(d)
	if len(grown.ChatMessages) != 3 || grown.ChatMessages[0].ID != "u1" || grown.ChatBefore != 500 {
		t.Fatalf("mergeReloadFrom lost prepended earlier messages: len=%d first=%q before=%d", len(grown.ChatMessages), grown.ChatMessages[0].ID, grown.ChatBefore)
	}
	gcv := grown.ensureChatView(a, ui.NewScrollState())
	if !gcv.defaultExpandInited || !gcv.defaultExpandSteps || gcv.opened["g1"] != false || !gcv.findOpen || gcv.findQuery != "sharedtoken" {
		t.Fatalf("mergeReloadFrom lost chatView state: defaultExpand=(%v,%v) opened=%+v find=(%v,%q)", gcv.defaultExpandInited, gcv.defaultExpandSteps, gcv.opened, gcv.findOpen, gcv.findQuery)
	}

	// P1-4: 休眠预览与工作区历史标签直接按 ⌘F 即刻聚焦查找输入框，且 paneFindActive 返回 true
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{ID: "tp1", WorkspaceID: w.ID, Agent: "codex", Title: "休眠会话", Pinned: true, Parked: true, Dir: w.Path, AgentState: &agentState{Status: agent.StatusIdle, SessionID: "long-1"}},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.parkedPreview = parkedPreviewView{
		wsID:     w.ID,
		termID:   "tp1",
		detail:   grown,
		messages: ui.NewScrollState(),
	}
	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1100, 720)
	settle(tt)
	tt.Key(ui.Cmd, ui.KeyF)
	settle(tt)
	if grown.chatView == nil || !grown.chatView.findOpen {
		t.Fatal("expected Cmd+F to open find bar immediately in parked preview")
	}
	if grown.chatView.findInputEl == nil || !grown.chatView.findInputEl.Valid() || !grown.chatView.findInputEl.Focused() {
		t.Fatal("expected Cmd+F in parked preview to focus find input")
	}
	if !a.paneFindActive(w) {
		t.Fatal("expected paneFindActive(w) true while parked preview find bar is open")
	}

	// 真机验出：无工具名的孤立 tool-result（如 <SYSTEM_MESSAGE>）不得把原始正文漏进步骤组折叠标题行。
	m := locales.In("zh-Hans")
	sysGrp := &chatStepGroup{
		Items: []chatStepItem{
			{Kind: "tool", ToolName: "Read", Summary: "a.go"},
			{Kind: "tool", ToolName: "", Summary: "The following is a <SYSTEM_MESSAGE> not actually sent by the user."},
		},
	}
	if sum := formatChatStepsSummary(m, sysGrp, false); strings.Contains(sum, "SYSTEM_MESSAGE") || !strings.Contains(sum, m.ChatStepsOther(1)) {
		t.Fatalf("nameless tool-result leaked summary into step group header: %q", sum)
	}
}
