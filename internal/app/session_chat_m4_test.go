package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func TestChatTranscriptModelStepsPairingDiffAndTurnSummary(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 11, 30, 0, 0, time.UTC)
	ts := func(sec int) *int64 {
		v := t0.Add(time.Duration(sec) * time.Second).UnixMilli()
		return &v
	}

	st := &chatStoreState{
		Messages: []history.ChatMessage{
			{
				ID:        "u1",
				Role:      "user",
				Timestamp: ts(0),
				Blocks:    []history.ChatBlock{{Type: "text", Text: "请把卡片改轻量"}},
			},
			{
				ID:        "a1",
				Role:      "assistant",
				Timestamp: ts(6),
				Blocks: []history.ChatBlock{
					{Type: "reasoning", Text: "先检查 `session_card.go` 的工具渲染逻辑。"},
					{
						Type:   "tool-call",
						CallID: "c1",
						Name:   "Read",
						Input:  json.RawMessage(`{"file_path":"internal/app/session_card.go"}`),
					},
					{
						Type:   "tool-result",
						CallID: "c1",
						Output: "package app\n// ok",
					},
					{
						Type:   "tool-call",
						CallID: "c2",
						Name:   "Edit",
						Input:  json.RawMessage(`{"file_path":"internal/app/session_card.go","old_string":"old1\nold2","new_string":"old1\nnew2\nnew3"}`),
					},
					{
						Type:   "tool-result",
						CallID: "c2",
						Output: "edited",
					},
					{
						Type:   "tool-call",
						CallID: "c3",
						Name:   "Bash",
						Input:  json.RawMessage(`{"command":"go test ./internal/app"}`),
					},
					{
						Type:   "tool-result",
						CallID: "c3",
						Output: "PASS",
					},
				},
			},
			{
				ID:        "a2",
				Role:      "assistant",
				Timestamp: ts(24),
				Blocks:    []history.ChatBlock{{Type: "text", Text: "已完成工具行和尾注整理。"}},
			},
		},
	}

	model := buildChatTranscriptModel(st, false)
	if len(model.Nodes) != 3 {
		t.Fatalf("len(Nodes) = %d, want 3 (user + unified steps + assistant)", len(model.Nodes))
	}
	if !model.Nodes[1].IsSteps || model.Nodes[1].Group == nil {
		t.Fatalf("node[1] should be unified step group, got %+v", model.Nodes[1])
	}
	g := model.Nodes[1].Group
	// 1 reasoning + 3 paired tools (tool-result 已并入对应 tool-call，不再重复占行)
	if len(g.Items) != 4 {
		t.Fatalf("len(step items) = %d, want 4", len(g.Items))
	}
	if g.Items[1].Output != "package app\n// ok" || !g.Items[1].Done {
		t.Fatalf("c1 tool-result did not pair onto Read step: %+v", g.Items[1])
	}
	if g.Span != 24*time.Second {
		t.Fatalf("group span = %v, want 24s", g.Span)
	}

	m := locales.In("zh-Hans")
	summary := formatChatStepsSummary(m, g, false)
	if !strings.Contains(summary, "思考了 6s") || !strings.Contains(summary, "运行 1 条命令") || !strings.Contains(summary, "编辑 1 个文件") || !strings.Contains(summary, "读取 1 个文件") {
		t.Fatalf("unexpected semantic step summary: %q", summary)
	}

	end, ok := model.TurnEnds["a2"]
	if !ok {
		t.Fatalf("missing turn end for a2: %+v", model.TurnEnds)
	}
	if end.Worked != 24*time.Second {
		t.Fatalf("turn worked = %v, want 24s", end.Worked)
	}
	if len(end.Files) != 1 || end.Files[0].Path != "internal/app/session_card.go" || end.Files[0].Add != 2 || end.Files[0].Del != 1 {
		t.Fatalf("unexpected changed files: %+v", end.Files)
	}
}

func TestChatApplyPatchChangeCollector(t *testing.T) {
	patch := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: internal/app/style.go",
		"@@",
		" keep",
		"-oldLine",
		"+newLineA",
		"+newLineB",
		"*** End Patch",
	}, "\n")
	raw, _ := json.Marshal(map[string]any{"input": patch})
	var col chatChangeCollector
	col.addTool(chatStepItem{ToolName: "apply_patch", InputRaw: string(raw)})
	if len(col.files) != 1 || col.files[0].Path != "internal/app/style.go" || col.files[0].Add != 2 || col.files[0].Del != 1 {
		t.Fatalf("apply_patch collector = %+v", col.files)
	}
}

func TestSessionChatM4StepTimelineTurnFooterWorkingBarAndTabToggle(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 11, 30, 0, 0, time.UTC)
	ts := func(sec int) *int64 {
		v := t0.Add(time.Duration(sec) * time.Second).UnixMilli()
		return &v
	}

	wsDir := t.TempDir()
	sampleFile := filepath.Join(wsDir, "demo.go")
	if err := os.WriteFile(sampleFile, []byte("package demo\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := &fakeM3ChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:  p.Terminal,
			Agent:     "claude",
			SessionID: "sess-m4-ui",
			Messages: []history.ChatMessage{
				{ID: "u1", Role: "user", Timestamp: ts(0), Blocks: []history.ChatBlock{{Type: "text", Text: "改下 demo.go"}}},
				{
					ID:        "a1",
					Role:      "assistant",
					Timestamp: ts(5),
					Blocks: []history.ChatBlock{
						{Type: "reasoning", Text: "核对 **demo.go** 签名"},
						{Type: "tool-call", CallID: "c1", Name: "Edit", Input: json.RawMessage(`{"file_path":"demo.go","old_string":"func A() {}","new_string":"func A() int {\n\treturn 1\n}"}`)},
						{Type: "tool-result", CallID: "c1", Output: "ok"},
					},
				},
				{ID: "a2", Role: "assistant", Timestamp: ts(22), Blocks: []history.ChatBlock{{Type: "text", Text: "已更新 demo.go 返回值。"}}},
			},
			BeforeOffset: 10,
			EndOffset:    120,
		}, nil
	}
	c := startFakeM3ChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = wsDir
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true,
		AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-m4-ui"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1280, 840)
	settle(tt)

	m := locales.In("zh-Hans")
	// 1. A 面右侧会话胶囊第一颗展示翻转入口，点击直接进入 B 面
	flipToCardLabel := a.withKey(m.CardFlipToCards(), "toggleCardView")
	if _, ok := tt.Find(flipToCardLabel); !ok {
		t.Fatalf("expected right sessionButtons card-flip button in terminal view")
	}
	if err := tt.Click(flipToCardLabel); err != nil {
		t.Fatalf("click card-flip button: %v", err)
	}
	waitCard(t, a, tt, "M4 chat view loaded", func() bool {
		return tt.HasText("已更新 demo.go 返回值。") && tt.HasText("+3") && tt.HasText("−1") && tt.HasText(m.ChatWorkedFor("22s"))
	})

	// 2. 步骤组默认折叠为语义摘要；点击展开看到单行 Edit 工具；点击 Edit 看到红绿 Diff
	stepSummary := m.ChatStepsThoughtFor("5s") + " · " + m.ChatStepsEditedFile(1)
	if !tt.HasText(stepSummary) {
		t.Fatalf("missing semantic step summary %q, texts=%v", stepSummary, tt.Texts())
	}
	if err := tt.Click(stepSummary); err != nil {
		t.Fatalf("expand step group: %v", err)
	}
	waitCard(t, a, tt, "step group expanded showing flat Edit row", func() bool {
		return tt.HasText("Edit") && tt.HasText("demo.go")
	})
	if err := tt.Click("Edit"); err != nil {
		t.Fatalf("expand Edit tool detail: %v", err)
	}
	waitCard(t, a, tt, "Edit tool diff shown", func() bool {
		return tt.HasText("+ func A() int {") && tt.HasText("- func A() {}")
	})

	// 3. 点击轮次底部「改动文件」（+3 −1）展开改动文件卡片，再点击文件名展开单文件 Diff
	if err := tt.Click(m.ChatChangedFiles()); err != nil {
		t.Fatalf("click changed files stat: %v", err)
	}
	waitCard(t, a, tt, "changed files card expanded", func() bool {
		cv := a.cardViews["t1"]
		return cv != nil && cv.changedOpen["a2"]
	})

	// 4. 点击引用按钮插入 Cite 条到 Composer，发送时自动拼成 Markdown 引用前缀
	cv := a.cardViews["t1"]
	a.addChatQuote("t1", cv, "已更新 demo.go 返回值。")
	settle(tt)
	if len(cv.comp.cites) != 1 {
		t.Fatalf("expected 1 cite in composer, got %v", cv.comp.cites)
	}
	cv.comp.text = "再补个注释"
	cv.comp.textSig.Set("再补个注释")
	cv.bumpComp()
	a.sendChatComposer("t1", cv, false)
	waitCard(t, a, tt, "quoted message sent", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.sentReqs) == 1
	})
	srv.mu.Lock()
	sentText := srv.sentReqs[0].Text
	srv.mu.Unlock()
	if !strings.HasPrefix(sentText, "> 已更新 demo.go 返回值。\n\n再补个注释") {
		t.Fatalf("quoted send payload = %q", sentText)
	}
	if len(cv.comp.cites) != 0 {
		t.Fatalf("cites not cleared after send: %v", cv.comp.cites)
	}

	// 5. 对话流末尾行内处理态展示实时状态行，右下角展示红方块停止按钮
	w.Terminals[0].AgentState.Status = agent.StatusWorking
	a.markDirty()
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFrameLive, StatusLine: "正在运行 go test"})
	waitCard(t, a, tt, "inline working live status and stop visible", func() bool {
		_, stopOK := tt.Find(m.ChatComposerStop())
		return stopOK && tt.HasText(m.ChatStatusProcessing()+" · 正在运行 go test")
	})

	// 6. 零 Untracked 信号读取
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "session_card.go") ||
			strings.Contains(loc, "session_chat_steps.go") ||
			strings.Contains(loc, "session_chat_composer.go") ||
			strings.Contains(loc, "session_chat_overlays.go") {
			t.Fatalf("unexpected untracked signal read: %s", loc)
		}
	}
}

func TestChatM4ReviewRegressions(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	ts := func(sec int) *int64 {
		v := t0.Add(time.Duration(sec) * time.Second).UnixMilli()
		return &v
	}

	// 1. P1-1: 跨页孤儿 CallID 不误配当前挂起工具；无 CallID 并发工具 FIFO 配对；未配对 Edit 不计入改动；纯工具轮次不丢尾注
	st := &chatStoreState{
		Messages: []history.ChatMessage{
			{ID: "u1", Role: "user", Timestamp: ts(0), Blocks: []history.ChatBlock{{Type: "text", Text: "检查并发与纯工具轮"}}},
			{
				ID:        "a1",
				Role:      "assistant",
				Timestamp: ts(3),
				Blocks: []history.ChatBlock{
					{Type: "tool-call", CallID: "c2", Name: "Edit", Input: json.RawMessage(`{"file_path":"pending.go","old_string":"a","new_string":"b"}`)},
					{Type: "tool-result", CallID: "c1-prev-page", Output: "stale prev-page result"},
					{Type: "tool-call", Name: "Bash", Input: json.RawMessage(`{"command":"echo A"}`)},
					{Type: "tool-call", Name: "Bash", Input: json.RawMessage(`{"command":"echo B"}`)},
					{Type: "tool-result", Output: "out A"},
					{Type: "tool-result", Output: "out B"},
					{Type: "tool-call", CallID: "c3", Name: "Edit", Input: json.RawMessage(`{"file_path":"done.go","old_string":"x","new_string":"y"}`)},
					{Type: "tool-result", CallID: "c3", Output: "applied"},
				},
			},
		},
	}
	// 运行/等待态下：c2 仍未配对（Done=false），不计入改动；无 CallID 工具 FIFO 配对；轮次不提前封口
	activeModel := buildChatTranscriptModel(st, true)
	if len(activeModel.TurnEnds) != 0 {
		t.Fatalf("active/waiting turn must not prematurely flush TurnEnds, got %+v", activeModel.TurnEnds)
	}
	var g *chatStepGroup
	for _, n := range activeModel.Nodes {
		if n.IsSteps {
			g = n.Group
			break
		}
	}
	if g == nil || len(g.Items) != 5 {
		t.Fatalf("expected 5 items (c2, orphan c1, bashA, bashB, c3), got %+v", g)
	}
	if g.Items[0].Done || g.Items[0].Paired || g.Items[0].Output != "" {
		t.Fatalf("cross-page CallID c1-prev-page corrupted pending c2: %+v", g.Items[0])
	}
	if g.Items[2].Output != "out A" || g.Items[3].Output != "out B" {
		t.Fatalf("empty-CallID FIFO pairing failed: [2]=%q [3]=%q", g.Items[2].Output, g.Items[3].Output)
	}

	// 轮次结束后：纯工具轮次在步骤组末尾产出 TurnEnd，且仅计入已配对的 done.go（不含未配对的 pending.go）
	settledModel := buildChatTranscriptModel(st, false)
	end, ok := settledModel.TurnEnds[g.ID]
	if !ok {
		t.Fatalf("tool-only turn lost TurnEnd on step group %q: %+v", g.ID, settledModel.TurnEnds)
	}
	if len(end.Files) != 1 || end.Files[0].Path != "done.go" {
		t.Fatalf("expected only paired done.go in TurnEnd.Files, got %+v", end.Files)
	}

	// 2. P1-2 & P1-7: Edit 片段不把相对行号当文件行号；apply_patch 解析 @@ +newStart 与空行删除；大 Edit 剥离公共前后缀后精准计数
	var col chatChangeCollector
	col.addDiff("internal/app/foo.go", "l1\nl2\nl3", "l1\nl2-new\nl3", 0)
	if col.files[0].FirstLine != 0 {
		t.Fatalf("Edit fragment without explicit line must keep FirstLine=0, got %d", col.files[0].FirstLine)
	}
	patch := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: internal/app/bar.go",
		"@@ -40,3 +42,2 @@",
		" keep",
		"-",
		"*** End Patch",
	}, "\n")
	rawPatch, _ := json.Marshal(map[string]any{"input": patch})
	var pcol chatChangeCollector
	pcol.addTool(chatStepItem{ToolName: "apply_patch", InputRaw: string(rawPatch)})
	if len(pcol.files) != 1 || pcol.files[0].FirstLine != 42 || pcol.files[0].Del != 1 || len(pcol.files[0].Hunks) != 1 || len(pcol.files[0].Hunks[0].Lines) != 2 {
		t.Fatalf("apply_patch @@ line and empty-line hunk = %+v", pcol.files)
	}

	var bigOld, bigNew []string
	for i := range 220 {
		line := "line-" + string(rune('a'+(i%26))) + "-" + time.Duration(i).String()
		bigOld = append(bigOld, line)
		if i == 110 {
			bigNew = append(bigNew, line+"-changed")
		} else {
			bigNew = append(bigNew, line)
		}
	}
	res := computeChatLineDiff(strings.Join(bigOld, "\n"), strings.Join(bigNew, "\n"))
	if res.Add != 1 || res.Del != 1 {
		t.Fatalf("440-line edit with 1 changed line should report +1/-1, got +%d/-%d", res.Add, res.Del)
	}

	// 3. P1-3: InputRaw 变化必须改变 chatStepGroupFingerprint
	g1 := &chatStepGroup{ID: "g", Items: []chatStepItem{{ID: "k1", Kind: "tool", ToolName: "Edit", Summary: "a.go", InputRaw: `{"file_path":"a.go","new_string":"1"}`}}}
	g2 := &chatStepGroup{ID: "g", Items: []chatStepItem{{ID: "k1", Kind: "tool", ToolName: "Edit", Summary: "a.go", InputRaw: `{"file_path":"a.go","new_string":"2"}`}}}
	if chatStepGroupFingerprint(g1) == chatStepGroupFingerprint(g2) {
		t.Fatal("chatStepGroupFingerprint must change when InputRaw changes with identical Summary")
	}

	// 4. P1-2: resolveChatFilePath 优先使用终端子目录 t.Dir
	a := previewApp(t)
	wsDir := t.TempDir()
	subDir := filepath.Join(wsDir, "mobile")
	a.workspaces[0].Path = wsDir
	a.workspaces[0].Terminals = []terminalInfo{{ID: "t-sub", WorkspaceID: a.workspaces[0].ID, Agent: "claude", Dir: subDir}}
	a.indexWorkspaces()
	if got := a.resolveChatFilePath("t-sub", "lib/main.dart"); got != filepath.Join(subDir, "lib/main.dart") {
		t.Fatalf("resolveChatFilePath should prefer t.Dir, got %q", got)
	}
}
