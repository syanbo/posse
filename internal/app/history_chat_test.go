package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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

	// 1. 不再渲染「显示工具调用」复选框，且 C1 融合顶栏包含 ⓘ / 🔍 / ···、底部停靠卡包含「恢复命令」与「继续对话」
	if tt.HasText("显示工具调用") {
		t.Fatalf("removed Show Tool Calls checkbox should not render, texts=%v", tt.Texts())
	}
	if !tt.HasText(m.HistoryResumeCmdShort()) || !tt.HasText(m.HistoryContinueInPosse()) {
		t.Fatalf("expected C1 bottom dock buttons (%q, %q), texts=%v", m.HistoryResumeCmdShort(), m.HistoryContinueInPosse(), tt.Texts())
	}
	// 点击 ⓘ 展开会话信息浮卡，核对模型、分支、消息数与上下文展示，再点一次关闭
	if err := tt.Click(m.HistorySessionInfo()); err != nil {
		t.Fatalf("click session info button: %v (texts=%v)", err, tt.Texts())
	}
	settle(tt)
	if !a.history.infoOpen || !tt.HasText("feat/session-refactor") || !tt.HasText(m.HistoryInfoUpdated()) {
		t.Fatalf("expected session info popover content, open=%v texts=%v", a.history.infoOpen, tt.Texts())
	}
	if err := tt.Click(m.HistorySessionInfo()); err != nil {
		t.Fatalf("close session info button: %v", err)
	}
	settle(tt)
	// 点击顶栏 🔍 打开页内查找栏，再点一次收起
	findTip := m.HistoryFindInSession(a.keyText("editor.find"))
	if err := tt.Click(findTip); err != nil {
		t.Fatalf("click top find button %q: %v", findTip, err)
	}
	settle(tt)
	if !d.chatView.findOpen {
		t.Fatal("clicking top find button did not open in-session find bar")
	}
	if err := tt.Click(findTip); err != nil {
		t.Fatalf("toggle top find button closed: %v", err)
	}
	settle(tt)
	if d.chatView.findOpen {
		t.Fatal("second click on top find button did not close in-session find bar")
	}
	// 点击 ··· 溢出菜单，核对复制恢复命令、复制交接与移到废纸篓收纳在菜单内
	if err := tt.Click(m.HistoryMoreActions()); err != nil {
		t.Fatalf("click more actions menu: %v", err)
	}
	settle(tt)
	if !tt.HasText(m.HistoryCopyResumeCommand()) || !tt.HasText(m.HistoryCopyHandoff()) || !tt.HasText(m.CommonMoveToTrash()) {
		t.Fatalf("expected overflow menu items, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)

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
			tt.HasText(m.HistoryWakeAndContinue()) && tt.HasText("已完成三处只读历史视图迁移")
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

	// 验证零 Untracked 信号读取（含 M8 新增的 history_chrome.go）
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "history_chat.go") ||
			strings.Contains(loc, "history_chrome.go") ||
			strings.Contains(loc, "session_card.go") ||
			strings.Contains(loc, "session_chat_steps.go") ||
			strings.Contains(loc, "session_chat_overlays.go") ||
			strings.Contains(loc, "session_chat_m5.go") {
			t.Fatalf("unexpected untracked signal read in M7/M8 history chat: %s", loc)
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
	placed, infoOpen := false, false
	tt := newTester(func() {
		a.renderSessionDetail(d, scroll, &placed, -1, "", 1, &infoOpen, nil, nil)
	}, 960, 640)
	settle(tt)
	if !tt.HasText("旧服务端提问") || !tt.HasText("旧服务端回退正文") {
		t.Fatalf("expected legacy fallback transcript when ChatMessages is empty, texts=%v", tt.Texts())
	}
	if d.chatView != nil {
		t.Fatal("legacy fallback should not instantiate chatView")
	}
	m := appL()
	// 旧版回退无 chatView：应隐藏 🔍 页内查找按钮，保留 ⓘ、··· 与底部停靠卡
	if _, ok := tt.Find(m.HistoryFindInSession(a.keyText("editor.find"))); ok {
		t.Fatal("legacy fallback without ChatMessages should hide in-session find button")
	}
	if _, ok := tt.Find(m.HistorySessionInfo()); !ok {
		t.Fatal("legacy fallback should keep session info button")
	}
	if _, ok := tt.Find(m.HistoryMoreActions()); !ok {
		t.Fatal("legacy fallback should keep overflow menu button")
	}
	if !tt.HasText(m.HistoryContinueInPosse()) || !tt.HasText(m.HistoryResumeCmdShort()) {
		t.Fatalf("legacy fallback should render bottom resume dock, texts=%v", tt.Texts())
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

	// P0-1: 后台 15s 重载：内容未变原地保留旧页、查找栏和手动折叠态；内容增长时合并保留早期前缀与折叠态
	a := previewApp(t)
	cv := d.ensureChatView(a, ui.NewScrollState())
	cv.opened = map[string]bool{"g1": true}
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
	if len(d.ChatMessages) != 2 || d.Terminal != "t_live" || !d.chatView.findOpen || !d.chatView.opened["g1"] {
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
	if !gcv.opened["g1"] || !gcv.findOpen || gcv.findQuery != "sharedtoken" {
		t.Fatalf("mergeReloadFrom lost chatView state: opened=%+v find=(%v,%q)", gcv.opened, gcv.findOpen, gcv.findQuery)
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

func TestHistoryChromeM8CarbonReviewRegressions(t *testing.T) {
	m := locales.In("zh-Hans")
	now := time.Now()

	// 1. P1-2: 超长分支名在 ⓘ 详情浮卡内严格不越界、不压盖左侧「分支」标签；且展开 ⓘ 浮卡零 UntrackedRead
	t.Run("long branch info popover bounds and zero untracked", func(t *testing.T) {
		a := previewApp(t)
		longBranch := "feat/m8-history-c1-header-and-bottom-resume-dock-very-long-unbroken-branch-name-2026"
		tsNow := now.UnixMilli()
		d := &historyDetail{
			Session: history.Session{
				Agent:     "antigravity",
				ID:        "br-1",
				Path:      "/tmp/br-1.jsonl",
				Title:     "长分支名测试",
				Model:     "gemini-4-neon-xhigh-experimental-preview-long-id",
				Cwd:       "/Users/dengbo/Desktop/AI/Apps/posse",
				Branch:    longBranch,
				UpdatedAt: now,
				Messages:  12,
			},
			ChatMessages: []history.ChatMessage{
				{ID: "u1", Role: "user", Timestamp: &tsNow, Blocks: []history.ChatBlock{{Type: "text", Text: "检查长分支名"}}},
			},
		}
		infoOpen := false
		scroll := ui.NewScrollState()
		placed := false
		tt := newTester(func() {
			a.runPending()
			a.reactive(func() {
				a.renderSessionDetail(d, scroll, &placed, -1, "", 1, &infoOpen, nil, nil)
			})
		}, 960, 640)
		settle(tt)
		if err := tt.Click(m.HistorySessionInfo()); err != nil {
			t.Fatalf("open session info popover: %v", err)
		}
		settle(tt)
		if !infoOpen {
			t.Fatal("expected infoOpen true after clicking session info")
		}
		lblRect, okLbl := tt.Find(m.HistoryInfoBranch())
		valRect, okVal := tt.Find(longBranch)
		if !okLbl || !okVal {
			t.Fatalf("missing branch row in popover: okLbl=%v okVal=%v texts=%v", okLbl, okVal, tt.Texts())
		}
		if valRect.X < lblRect.X+lblRect.W {
			t.Fatalf("long branch value overlapped label: label=%+v value=%+v", lblRect, valRect)
		}
		if valRect.W > sz(284) {
			t.Fatalf("long branch value exceeded 284pt popover width: value=%+v", valRect)
		}
		// 点击「恢复命令」验证 1.5s 复制反馈且零 UntrackedRead
		if err := tt.Click(m.HistoryResumeCmdShort()); err != nil {
			t.Fatalf("click resume cmd button: %v", err)
		}
		settle(tt)
		if !tt.HasText(m.ChatActionCopied()) {
			t.Fatalf("expected copied feedback label %q after clicking resume cmd, texts=%v", m.ChatActionCopied(), tt.Texts())
		}
		tt.Advance(1600 * time.Millisecond)
		settle(tt)
		if !tt.HasText(m.HistoryResumeCmdShort()) {
			t.Fatalf("expected resume cmd label restored after 1.5s, texts=%v", tt.Texts())
		}
		for _, loc := range tt.Untracked() {
			if strings.Contains(loc, "history_chrome.go") {
				t.Fatalf("unexpected untracked signal read in history_chrome.go: %s", loc)
			}
		}
	})

	// 2. P1-3: 工作区历史标签切离后 infoOpen 自动复位，切回不幽灵重弹
	t.Run("workspace history tab resets infoOpen on tab switch", func(t *testing.T) {
		a := previewApp(t)
		w := &a.workspaces[0]
		a.selected = w.ID
		sess := history.Session{
			Agent: "codex", ID: "tab-pop", Path: "/tmp/tab-pop.jsonl",
			Title: "切标签复位浮卡", Cwd: w.Path, UpdatedAt: now, Messages: 2,
		}
		doc := newHistoryDoc(historyDocPath(sess), sess, -1, "", a.daemon.HistoryGen, false)
		doc.hist.loading = false
		doc.hist.detail = &historyDetail{
			Session:  sess,
			Messages: []history.Message{{Seq: 0, Role: "assistant", Text: "标签正文", At: now}},
		}
		v := a.showFiles(w)
		v.insertDoc(doc)
		v.cur = doc
		a.selectKey(w, docKey(doc), true)

		tt := newTester(func() {
			a.runPending()
			a.build()
		}, 1100, 700)
		settle(tt)
		if err := tt.Click(m.HistorySessionInfo()); err != nil {
			t.Fatalf("open info popover on workspace history tab: %v (texts=%v)", err, tt.Texts())
		}
		settle(tt)
		if !doc.hist.infoOpen {
			t.Fatal("expected doc.hist.infoOpen true")
		}
		// 切到该工作区的终端标签，再切回该历史标签
		a.selectKey(w, w.Terminals[0].ID, true)
		a.markDirty()
		settle(tt)
		if doc.hist.infoOpen {
			t.Fatal("switching away from workspace history tab did not reset doc.hist.infoOpen")
		}
		a.selectKey(w, docKey(doc), true)
		a.markDirty()
		settle(tt)
		if doc.hist.infoOpen {
			t.Fatal("returning to workspace history tab ghost-reopened info popover")
		}
	})

	// 3. P1-4: 运行中终端隐藏删除项；终端退出后停靠卡立即降级为「继续对话」而非卡死在无效的「切到正在运行的终端」
	t.Run("running terminal hides trash and falls back on terminal exit", func(t *testing.T) {
		a := previewApp(t)
		w := &a.workspaces[0]
		liveID := w.Terminals[0].ID
		w.Terminals[0].Running = true
		w.Terminals[0].Parked = false
		a.indexWorkspaces()
		d := &historyDetail{
			Session:  history.Session{Agent: "codex", ID: "run-1", Path: "/tmp/run-1.jsonl", Title: "运行中会话", Cwd: w.Path, UpdatedAt: now, Messages: 4},
			Messages: []history.Message{{Seq: 0, Role: "assistant", Text: "正在运行", At: now}},
			Terminal: liveID,
		}
		infoOpen, placed := false, false
		scroll := ui.NewScrollState()
		tt := newTester(func() {
			a.reactive(func() {
				a.renderSessionDetail(d, scroll, &placed, -1, "", 1, &infoOpen, nil, nil)
			})
		}, 900, 600)
		settle(tt)
		if !tt.HasText(m.HistorySwitchToTerminal()) {
			t.Fatalf("expected Switch to Running Terminal while terminal is live, texts=%v", tt.Texts())
		}
		if err := tt.Click(m.HistoryMoreActions()); err != nil {
			t.Fatalf("open overflow menu while running: %v", err)
		}
		settle(tt)
		if tt.HasText(m.CommonMoveToTrash()) || tt.HasText(m.CommonDelete()) {
			t.Fatalf("running session overflow menu must hide trash/delete, texts=%v", tt.Texts())
		}
		tt.Key(0, ui.KeyEscape)
		settle(tt)

		// 模拟该运行中终端退出（Running=false）
		w.Terminals[0].Running = false
		a.markDirty()
		settle(tt)
		if tt.HasText(m.HistorySwitchToTerminal()) {
			t.Fatalf("exited terminal must not remain stuck on Switch to Running Terminal, texts=%v", tt.Texts())
		}
		if !tt.HasText(m.HistoryContinueInPosse()) {
			t.Fatalf("exited terminal must fall back to Continue Chat, texts=%v", tt.Texts())
		}
	})

	// 4. P2-4 + QA 回归：Cursor IDE 会话（真实 Agent="grok" 且 IsCursorIDEChat）与未知 Agent / 远端只读空 detail 休眠预览门控，
	//    同时校验 ⓘ 详情浮卡的上下文行不重复出现「上下文」标签（有/无 window 两种口径）。
	t.Run("cursor IDE and parked pin feature gates", func(t *testing.T) {
		a := previewApp(t)
		cursorPath := filepath.Join(t.TempDir(), "Cursor", "User", "globalStorage", "composer", "composer-1")
		if !history.IsCursorIDEChat(cursorPath) {
			t.Fatalf("test path %q should satisfy IsCursorIDEChat", cursorPath)
		}
		d := &historyDetail{
			Session: history.Session{
				Agent: "grok", ID: "composer-1", Path: cursorPath,
				Title: "Cursor IDE 对话", Cwd: a.workspaces[0].Path, UpdatedAt: now, Messages: 3,
			},
			Context:  &history.Context{Used: 94998, Window: 0},
			Messages: []history.Message{{Seq: 0, Role: "assistant", Text: "Cursor 回复", At: now}},
		}
		infoOpen, placed := false, false
		scroll := ui.NewScrollState()
		tt := newTester(func() {
			a.reactive(func() {
				a.renderSessionDetail(d, scroll, &placed, -1, "", 1, &infoOpen, nil, nil)
			})
		}, 900, 600)
		settle(tt)
		for _, forbidden := range []string{m.HistoryResumeCmdShort(), m.HistoryContinueInPosse(), m.HistoryDockResumeHint()} {
			if tt.HasText(forbidden) {
				t.Fatalf("Cursor IDE session should hide %q in dock, texts=%v", forbidden, tt.Texts())
			}
		}
		if err := tt.Click(m.HistoryMoreActions()); err != nil {
			t.Fatalf("open Cursor IDE overflow menu: %v", err)
		}
		settle(tt)
		// Cursor IDE 支持从 state.vscdb 直接删除（显示「删除」而非「移到废纸篓」），但隐藏恢复命令。
		if tt.HasText(m.HistoryCopyResumeCommand()) || tt.HasText(m.CommonMoveToTrash()) || !tt.HasText(m.CommonDelete()) || !tt.HasText(m.HistoryCopyHandoff()) {
			t.Fatalf("unexpected Cursor IDE overflow menu items: %v", tt.Texts())
		}

		// ⓘ 浮卡上下文行：无 window 时展示纯数值（如 "94,998 token"），不重复带「上下文」前缀
		infoOpen = true
		a.markDirty()
		settle(tt)
		wantTokens := historyInfoContextText(m, d.Context)
		if wantTokens == "" || strings.Contains(wantTokens, m.HistoryInfoContext()) {
			t.Fatalf("historyInfoContextText kept duplicate label: %q", wantTokens)
		}
		if !slices.Contains(tt.Texts(), wantTokens) || slices.Contains(tt.Texts(), m.HistoryContextTokens(94998)) {
			t.Fatalf("info popover token-only context row duplicated label or missing value: want=%q texts=%v", wantTokens, tt.Texts())
		}
		// 有 window 时展示纯百分比（如 "19%"），不重复带「上下文」前缀
		d.Context = &history.Context{Used: 38000, Window: 200000}
		a.markDirty()
		settle(tt)
		if !slices.Contains(tt.Texts(), "19%") || slices.Contains(tt.Texts(), m.HistoryContext(19)) {
			t.Fatalf("info popover percent context row duplicated label or missing value: texts=%v", tt.Texts())
		}
		infoOpen = false

		// 未知 Agent 的只读历史：底栏与溢出菜单均不展示恢复与删除项
		unknownD := &historyDetail{
			Session: history.Session{
				Agent: "unknown-agent", ID: "u-1", Path: filepath.Join(t.TempDir(), "u-1.jsonl"),
				Title: "未知来源会话", Cwd: a.workspaces[0].Path, UpdatedAt: now, Messages: 2,
			},
			Messages: []history.Message{{Seq: 0, Role: "assistant", Text: "回复", At: now}},
		}
		ttUnk := newTester(func() {
			a.reactive(func() {
				a.renderSessionDetail(unknownD, ui.NewScrollState(), new(bool), -1, "", 1, new(bool), nil, nil)
			})
		}, 900, 600)
		settle(ttUnk)
		if err := ttUnk.Click(m.HistoryMoreActions()); err != nil {
			t.Fatalf("open unknown-agent overflow menu: %v", err)
		}
		settle(ttUnk)
		if ttUnk.HasText(m.CommonDelete()) || ttUnk.HasText(m.CommonMoveToTrash()) || ttUnk.HasText(m.HistoryCopyResumeCommand()) {
			t.Fatalf("unknown-agent session should hide destructive/resume items, texts=%v", ttUnk.Texts())
		}

		// 远端只读 viewer 且 detail==nil 的休眠预览：不渲染空 ··· 菜单，也不显示唤醒/取消固定
		ra, _ := requestTestApp(t, "remote-1")
		ra.remoteInfo = &rpc.RemoteInfo{} // 无 terminal.pin.v1
		rw := &workspace{ID: "w-rem", Path: "/remote/repo", Terminals: []terminalInfo{
			{ID: "tp-rem", WorkspaceID: "w-rem", Agent: "codex", Pinned: true, Parked: true, Dir: "/remote/repo"},
		}}
		ra.workspaces = []workspace{*rw}
		ra.selected = rw.ID
		ra.parkedPreview = parkedPreviewView{wsID: rw.ID, termID: "tp-rem"}
		ttRem := newTester(func() {
			ra.reactive(func() {
				ra.parkedSessionPreview(&ra.workspaces[0], ra.workspaces[0].Terminals[0])
			})
		}, 900, 600)
		settle(ttRem)
		if ttRem.HasText(m.HistoryWakeAndContinue()) || ttRem.HasText(m.TabUnpin()) {
			t.Fatalf("remote viewer parked preview exposed write buttons: %v", ttRem.Texts())
		}
		if _, ok := ttRem.Find(m.HistoryMoreActions()); ok {
			t.Fatal("remote viewer parked preview with nil detail must not render empty overflow menu button")
		}
	})
}
