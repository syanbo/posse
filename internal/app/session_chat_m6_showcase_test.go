package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

// TestSessionChatM6ShowcaseShots 验证与 HTML 原型同场景的完整 B 面渲染，并在设置 POSSE_M6_SHOWCASE_DIR 时
// 导出暗色步骤+Diff、浅色纵向审批卡+TodoBar、暗色 WorkingBar+改动文件+⌘F 查找三组高清验收图。
func TestSessionChatM6ShowcaseShots(t *testing.T) {
	t0 := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC)
	ts := func(sec int) *int64 {
		v := t0.Add(time.Duration(sec) * time.Second).UnixMilli()
		return &v
	}

	wsDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(wsDir, "session_card.go"), []byte("package app\n"), 0o644)

	srv := &fakeM3ChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:  p.Terminal,
			Agent:     "codex",
			SessionID: "sess-m6-showcase",
			Messages: []history.ChatMessage{
				{
					ID:        "u1",
					Role:      "user",
					Timestamp: ts(0),
					Blocks:    []history.ChatBlock{{Type: "text", Text: "分析 session_card 渲染性能，并把工具调用改成单行步骤时间线，顺便把整轮改文件统计加到回复底部。"}},
				},
				{
					ID:        "a1",
					Role:      "assistant",
					Timestamp: ts(6),
					Blocks: []history.ChatBlock{
						{Type: "reasoning", Text: "先检查 `session_card.go` 的工具渲染与列表行复用键，再按 Alma 结构收口步骤轨道。"},
						{Type: "tool-call", CallID: "c1", Name: "Read", Input: json.RawMessage(`{"file_path":"internal/app/session_card.go"}`)},
						{Type: "tool-result", CallID: "c1", Output: "package app\n// ok"},
						{Type: "tool-call", CallID: "c2", Name: "Edit", Input: json.RawMessage(`{"file_path":"internal/app/session_card.go","old_string":"case \"tool\":\n\tcard := ui.Column().Style(style.Background(p.code), style.BorderWidth(hairline))\n\tui.Text(it.text).Style(style.Font(monoFont), style.MaxLines(6))","new_string":"case \"tool\":\n\trow := ui.Row().Style(style.Height(sz(26)), style.Padding(0, 6), style.Gap(6))\n\ta.renderChatStepTool(cv, item)"}`)},
						{Type: "tool-result", CallID: "c2", Output: "edited"},
						{Type: "tool-call", CallID: "c3", Name: "Bash", Input: json.RawMessage(`{"command":["bash","-lc","go test -race -p 1 ./internal/app -run TestSessionCard"]}`)},
						{Type: "tool-result", CallID: "c3", Output: "PASS\nok  \tposse/internal/app\t3.41s"},
					},
				},
				{
					ID:        "a2",
					Role:      "assistant",
					Timestamp: ts(24),
					Blocks:    []history.ChatBlock{{Type: "text", Text: "已把 [internal/app/session_card.go](session_card.go:1) 的工具渲染与 `session_chat_composer.go` 的输入停靠区整理完毕：\n\n```go\nfunc groupStepItems(items []chatStepItem) *chatStepGroup {\n\treturn &chatStepGroup{Items: items}\n}\n```\n\n点击下方 `+2 −2 ›` 可展开本轮改动文件清单并直达编辑器。"}},
				},
				{
					ID:        "u2",
					Role:      "user",
					Timestamp: ts(40),
					Blocks:    []history.ChatBlock{{Type: "text", Text: "顺便跑一遍 Dev 验收并核对深浅色对比度。"}},
				},
				{
					ID:        "a3",
					Role:      "assistant",
					Timestamp: ts(58),
					Blocks: []history.ChatBlock{
						{Type: "tool-call", CallID: "c4", Name: "Bash", Input: json.RawMessage(`{"command":"go tool mygo vet && go tool mygo i18n check"}`)},
						{Type: "tool-result", CallID: "c4", Output: "3535 messages in en, zh-Hans"},
						{Type: "text", Text: "已在独立 `~/.posse-dev` 环境跑完深浅色与流式验证，无 `go vet` 与 i18n 报错。"},
					},
				},
			},
			BeforeOffset: 10,
			EndOffset:    400,
			HasMore:      true,
		}, nil
	}
	c := startFakeM3ChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.DefaultSessionView = sessionViewChat
	a.state.SessionButtonsHidden = false
	w := &a.workspaces[0]
	w.Name = "posse"
	w.Path = wsDir
	w.Terminals = []terminalInfo{
		{
			ID: "t1", WorkspaceID: w.ID, Agent: "codex", Title: "Codex", Running: true, Dir: wsDir,
			AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-m6-showcase"},
		},
		{ID: "t2", WorkspaceID: w.ID, Title: "终端", Running: true, Dir: wsDir},
	}
	a.tasks = nil
	a.indexTasks()
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1360, 840)
	tt.SetDark(true)
	settle(tt)

	m := locales.In("zh-Hans")
	waitCard(t, a, tt, "M6 showcase loaded", func() bool {
		return tt.HasText("已在独立") && tt.HasText("+2") && tt.HasText(m.ChatWorkedFor("24s"))
	})

	pct := 21
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFrameMeta,
		Meta: &rpc.SessionChatMeta{
			Agent:       "codex",
			Model:       "GPT-5.3-Codex",
			ModelSource: "reported",
			Effort:      "high",
			Context:     &rpc.SessionChatContext{Known: true, Used: 42000, Window: 200000, Percent: &pct},
			Bracketed:   true,
		},
	})
	waitCard(t, a, tt, "meta chip rendered", func() bool {
		return tt.HasText("GPT-5.3-Codex") && tt.HasText(m.LaunchEffortHigh()) && tt.HasText("42K")
	})

	cv := a.cardViews["t1"]
	if cv == nil || cv.chatModel == nil {
		t.Fatal("missing chatView or chatModel")
	}
	// 场景 1：暗色展开首轮步骤组 + Edit 红绿 Diff + 比例细线导轨 + 静谧紧凑输入卡
	for id, g := range cv.chatModel.Groups {
		if len(g.Items) >= 4 {
			if cv.opened == nil {
				cv.opened = map[string]bool{}
			}
			cv.opened[id] = true
			if cv.toolOpened == nil {
				cv.toolOpened = map[string]bool{}
			}
			for _, it := range g.Items {
				if it.ToolName == "Edit" {
					cv.toolOpened[it.ID] = true
				}
			}
		}
	}
	a.markCardViewDirty()
	settle(tt)
	if !tt.HasText("go test -race -p 1 ./internal/app -run TestSessionCard") {
		t.Fatalf("expected stripped bash -lc command summary, texts=%v", tt.Texts())
	}
	shotDir := os.Getenv("POSSE_M6_SHOWCASE_DIR")
	if shotDir != "" {
		if cv.listEl != nil && cv.listEl.Valid() {
			cv.listEl.ScrollTo(1, 0)
			settle(tt)
		}
		saveCardPNG(t, tt, filepath.Join(shotDir, "01_m6_dark_steps_diff.png"))
	}

	// 场景 2：浅色 TodoBar + Alma 同款中性纵向编号权限审批 PromptBanner
	tt.SetDark(false)
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFrameTodos,
		Todos: []history.TodoItem{
			{Content: "移除正文顶部的悬空胶囊", Status: "completed"},
			{Content: "配对 tool-call 与 tool-result 步骤组", Status: "completed"},
			{Content: "补齐 Edit 红绿行号 Diff 与轮次改动统计", Status: "completed"},
			{Content: "比对深浅色模式下步骤轨道与审批卡对比度", Status: "in_progress", ActiveForm: "正在比对深浅色模式下步骤轨道对比度"},
			{Content: "在 ~/.posse-dev 跑完真机验收", Status: "pending"},
		},
	})
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFramePermissions,
		Permissions: []rpc.SessionChatPerm{{
			ID:                 "perm-showcase",
			Tool:               "Bash",
			Workspace:          "~/Desktop/AI/Apps/posse",
			Summary:            "export GOPROXY=https://goproxy.cn,direct\n. scripts/ts-tags.sh && posse_apply_ts_tags\nenv -u GIT_TRACE2_EVENT -u GIT_TRACE2_ENV_VARS go test -race -p 1 ./internal/app",
			FullCommand:        "export GOPROXY=https://goproxy.cn,direct\n. scripts/ts-tags.sh && posse_apply_ts_tags\nenv -u GIT_TRACE2_EVENT -u GIT_TRACE2_ENV_VARS go test -race -p 1 ./internal/app -run TestSessionChat",
			AllowRoundEligible: true,
			RuleLabel:          "Bash: go test *",
		}},
	})
	waitCard(t, a, tt, "light vertical PromptBanner and TodoBar rendered", func() bool {
		return tt.HasText("3/5") && tt.HasText(m.ChatPermAllowDetail()) && tt.HasText(m.ChatPermAllowRoundDetail()) && tt.HasText(m.ChatPermDenyDetail())
	})
	if shotDir != "" {
		saveCardPNG(t, tt, filepath.Join(shotDir, "02_m6_light_perm_todo.png"))
	}

	// 场景 3：暗色 WorkingBar + TodoBar + 展开改动文件卡 + ⌘F 查找栏 + 离底未读圆形钮
	tt.SetDark(true)
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFramePermissions, Permissions: nil})
	w.Terminals[0].AgentState.Status = agent.StatusWorking
	a.markDirty()
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFrameLive, StatusLine: "Bash go tool mygo vet && go tool mygo i18n check"})
	if cv.changedOpen == nil {
		cv.changedOpen = map[string]bool{}
	}
	cv.changedOpen["a2"] = true
	cv.atEndSig.Set(false)
	cv.unreadAway = 2
	cv.unreadAwaySig.Set(2)
	cv.findQuery = "session_card"
	a.openChatFind(cv)
	a.recomputeChatFind(cv, true, false)
	cv.bumpFind()
	a.markCardViewDirty()
	waitCard(t, a, tt, "working bar and find bar rendered", func() bool {
		return tt.HasText("Bash go tool mygo vet && go tool mygo i18n check") && tt.HasText(m.ChatComposerStop()) && tt.HasText("1/3")
	})
	if shotDir != "" {
		tt.Advance(200 * time.Millisecond)
		settle(tt)
		saveCardPNG(t, tt, filepath.Join(shotDir, "03_m6_dark_working_find.png"))
	}
	assertNoChatUntracked(t, tt)
}

func assertNoChatUntracked(t *testing.T, tt *ui.Tester) {
	t.Helper()
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "session_card.go") ||
			strings.Contains(loc, "session_chat_steps.go") ||
			strings.Contains(loc, "session_chat_composer.go") ||
			strings.Contains(loc, "session_chat_overlays.go") ||
			strings.Contains(loc, "session_chat_m5.go") ||
			strings.Contains(loc, "history_chrome.go") ||
			strings.Contains(loc, "layout.go") {
			t.Fatalf("unexpected untracked signal read: %s", loc)
		}
	}
}

func TestSessionChatM6StripShellWrapperAndEditAck(t *testing.T) {
	wrapperCases := []struct {
		in   string
		want string
	}{
		{`bash -lc "go test ./..."`, `go test ./...`},
		{`/opt/homebrew/bin/bash -lc 'ls -la'`, `ls -la`},
		{`/bin/zsh -l -c "git status"`, `git status`},
		{`sh -c 'echo a' && sh -c 'echo b'`, `'echo a' && sh -c 'echo b'`},
		{`bash -c "cd '/a b'" && echo "done"`, `"cd '/a b'" && echo "done"`},
		{`bash -c "echo \"hi\""`, `echo \"hi\"`},
		{`go test ./...`, `go test ./...`},
	}
	for _, tc := range wrapperCases {
		if got := stripShellWrapper(tc.in); got != tc.want {
			t.Errorf("stripShellWrapper(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if got := stripShellWrapperArgs([]string{"/bin/zsh", "-l", "-c", "go vet ./..."}); got != "go vet ./..." {
		t.Errorf("stripShellWrapperArgs = %q, want %q", got, "go vet ./...")
	}
	// 非命令工具的 pattern 不得被剥壳。
	if got := summarizeChatToolGistFromMap("Grep", map[string]any{"pattern": "bash -lc foo"}, nil); got != "bash -lc foo" {
		t.Errorf("Grep pattern modified: got %q, want %q", got, "bash -lc foo")
	}

	if !isTrivialEditAck("edited") || !isTrivialEditAck("ok") || !isTrivialEditAck("The file internal/app/a.go has been updated successfully.") ||
		!isTrivialEditAck("Success. Updated the following files:\nM internal/app/a.go\nA internal/app/b.go") {
		t.Error("expected trivial edit acks to return true")
	}
	for _, rich := range []string{
		"Edited file.\n<file_diagnostics>\nERROR line 12: undefined: foo\n</file_diagnostics>",
		"PostToolUse hook warning: unused variable x",
		"Warning: partial hunk applied with offset 3",
	} {
		if isTrivialEditAck(rich) {
			t.Errorf("expected rich diagnostic output %q NOT to be hidden", rich)
		}
	}
}

func TestSessionChatM6ShortWindowComposerUnclippedAndFindThemeFocus(t *testing.T) {
	srv := &fakeM3ChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:  p.Terminal,
			Agent:     "codex",
			SessionID: "sess-m6-short",
			Messages: []history.ChatMessage{
				{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "check short height and find focus"}}},
			},
			EndOffset: 10,
		}, nil
	}
	c := startFakeM3ChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.tasks = nil
	a.indexTasks()
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.DefaultSessionView = sessionViewChat
	a.state.SessionButtonsHidden = false
	w := &a.workspaces[0]
	w.Terminals = []terminalInfo{
		{ID: "t1", WorkspaceID: w.ID, Agent: "codex", Title: "Codex", Running: true, Dir: w.Path, AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-m6-short"}},
	}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	// 矮窗（380pt，相当于 840pt 上下分栏的单栏高度）叠加 TodoBar + 4 选项审批卡：Composer 底栏不得被裁切。
	const winH = 380
	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1100, winH)
	tt.SetDark(true)
	settle(tt)

	m := locales.In("zh-Hans")
	waitCard(t, a, tt, "short window loaded", func() bool {
		return tt.HasText("check short height and find focus")
	})

	srv.push(rpc.SessionChatFrame{
		Type:  rpc.ChatFrameTodos,
		Todos: []history.TodoItem{{Content: "step 1", Status: "in_progress"}},
	})
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFramePermissions,
		Permissions: []rpc.SessionChatPerm{{
			ID:                 "perm-short",
			Tool:               "Bash",
			Summary:            "go test ./...",
			AllowRoundEligible: true,
			RuleLabel:          "Bash: go test *",
		}},
	})
	waitCard(t, a, tt, "perm rendered in short window", func() bool {
		return tt.HasText(m.ChatPermTitle("Bash"))
	})

	cv := a.cardViews["t1"]
	if cv == nil || cv.comp.inputEl == nil || !cv.comp.inputEl.Valid() {
		t.Fatal("missing composer input")
	}
	sr, ok := tt.Find(m.ChatComposerEnqueue())
	if !ok {
		sr, ok = tt.Find(m.ChatComposerSend())
	}
	if !ok {
		t.Fatal("missing send/enqueue button")
	}
	if sr.H <= 0 || sr.Y+sr.H > winH {
		t.Fatalf("composer send button clipped in %dpt window: rect=%+v", winH, sr)
	}

	// 主题切换焦点保护：
	// 1) 查找栏持有焦点时切换深浅色，焦点必须保留在查找输入框而不是被后建 Composer 抢走。
	a.openChatFind(cv)
	settle(tt)
	if cv.findInputEl == nil || !cv.findInputEl.Valid() || !cv.findInputEl.Focused() {
		t.Fatal("expected find input focused after openChatFind")
	}
	tt.SetDark(false)
	settle(tt)
	if cv.findInputEl == nil || !cv.findInputEl.Valid() || !cv.findInputEl.Focused() {
		t.Fatalf("find input lost focus after theme toggle (composer focused=%v)", cv.comp.inputEl != nil && cv.comp.inputEl.Focused())
	}

	// 2) 用户点回 Composer 后查找栏仍开着，再切换主题时查找栏不得反向抢回焦点。
	cv.comp.inputEl.Focus()
	settle(tt)
	if !cv.comp.inputEl.Focused() {
		t.Fatal("expected composer focused before second theme toggle")
	}
	tt.SetDark(true)
	settle(tt)
	if cv.findInputEl != nil && cv.findInputEl.Valid() && cv.findInputEl.Focused() {
		t.Fatal("unfocused find bar stole focus during theme toggle")
	}
	if !cv.comp.inputEl.Focused() {
		t.Fatal("composer lost focus during theme toggle while find bar was unfocused")
	}
	// 清空查找栏并校验键盘上下翻选审批项时不会触发 Untracked 读。
	a.closeChatFind(cv)
	settle(tt)
	tt.Key(0, ui.KeyDown)
	settle(tt)
	if cv.permFocusIdx != 1 {
		t.Fatalf("expected permFocusIdx=1 after KeyDown, got %d", cv.permFocusIdx)
	}
	assertNoChatUntracked(t, tt)
}
