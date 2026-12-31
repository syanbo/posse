package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/history"
	"posse/internal/rpc"
	"posse/locales"
)

func TestChatM5FindMatchesFileLinkParserAndCommandFolding(t *testing.T) {
	// 1. parseChatFileLinkTarget 覆盖相对路径、冒号行号、#L 锚点与 file:// 协议，放行网页链接
	cases := []struct {
		in   string
		path string
		line int
		ok   bool
	}{
		{"internal/app/style.go:42", "internal/app/style.go", 42, true},
		{"internal/app/style.go:42:9", "internal/app/style.go", 42, true},
		{"internal/app/style.go#L18-L25", "internal/app/style.go", 18, true},
		{"file:///tmp/demo.go#L9", "/tmp/demo.go", 9, true},
		{"file://localhost/tmp/demo.go#L9", "/tmp/demo.go", 9, true},
		{"src/a.ts?raw#L10", "src/a.ts", 10, true},
		{"README.md", "README.md", 0, true},
		{"https://example.com/a.go:10", "", 0, false},
		{"mailto:test@example.com", "", 0, false},
		{"MAILTO:test@example.com", "", 0, false},
		{"javascript:alert(1)", "", 0, false},
		{"data:text/html,<h1>x</h1>", "", 0, false},
		{"tel:123456", "", 0, false},
		{"file://remote-host/share/a.go", "", 0, false},
		{"bad\x00name.go", "", 0, false},
		{"#heading", "", 0, false},
	}
	for _, tc := range cases {
		p, ln, ok := parseChatFileLinkTarget(tc.in)
		if ok != tc.ok || p != tc.path || ln != tc.line {
			t.Fatalf("parseChatFileLinkTarget(%q) = (%q, %d, %v), want (%q, %d, %v)", tc.in, p, ln, ok, tc.path, tc.line, tc.ok)
		}
	}

	// 1b. looksLikeChatCodeFilePath 区分反引号路径与命令/ID/参数
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"internal/media/media.go", true},
		{"handler.go:3", true},
		{"Makefile", true},
		{"README.md", true},
		{"k_d895feba", false},
		{"t_8c702d90", false},
		{"chatTasksBar", false},
		{"30 → 27", false},
		{"go test ./...", false},
		{"-race", false},
		{"https://example.com/a.go", false},
	} {
		if got := looksLikeChatCodeFilePath(tc.in); got != tc.want {
			t.Fatalf("looksLikeChatCodeFilePath(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}

	// 2. foldChatCommandLines 超过 12 行默认折叠，展开后完整输出
	lines := make([]string, 16)
	for i := range lines {
		lines[i] = "echo line"
	}
	big := strings.Join(lines, "\n")
	shown, folded := foldChatCommandLines(big, false)
	if folded != 4 || len(strings.Split(shown, "\n")) != 12 {
		t.Fatalf("foldChatCommandLines(false) = (%d lines, folded=%d), want (12, 4)", len(strings.Split(shown, "\n")), folded)
	}
	shownOpen, foldedOpen := foldChatCommandLines(big, true)
	if foldedOpen != 0 || shownOpen != big {
		t.Fatalf("foldChatCommandLines(true) = (folded=%d), want 0", foldedOpen)
	}

	// 3. computeChatFindMatches 覆盖用户、步骤组与助手正文（不区分大小写）
	st := &chatStoreState{
		Messages: []history.ChatMessage{
			{ID: "u1", Role: "user", Blocks: []history.ChatBlock{{Type: "text", Text: "检查 Alpha 模块"}}},
			{ID: "a1", Role: "assistant", Blocks: []history.ChatBlock{
				{Type: "tool-call", CallID: "c1", Name: "Bash", Input: json.RawMessage(`{"command":"grep alpha"}`)},
				{Type: "tool-result", CallID: "c1", Output: "hit alpha"},
				{Type: "text", Text: "已完成 alpha 修复"},
			}},
		},
	}
	model := buildChatTranscriptModel(st, false)
	matches := computeChatFindMatches(model, "ALPHA")
	if len(matches) != 3 {
		t.Fatalf("computeChatFindMatches(ALPHA) = %+v, want 3 matches (user + step + assistant)", matches)
	}

	// 4. extractChatTurnMarkers 计算比例权重与助手回复预览
	t0 := time.Date(2026, 12, 30, 14, 0, 0, 0, time.UTC).UnixMilli()
	t1 := t0 + 15000
	turns := extractChatTurnMarkers([]history.ChatMessage{
		{ID: "u1", Role: "user", Timestamp: &t0, Blocks: []history.ChatBlock{{Type: "text", Text: "短问"}}},
		{ID: "a1", Role: "assistant", Timestamp: &t0, Blocks: []history.ChatBlock{{Type: "text", Text: "短答"}}},
		{ID: "u2", Role: "user", Timestamp: &t1, Blocks: []history.ChatBlock{{Type: "text", Text: "较长的问题描述用于验证比例细线长度计算"}}},
		{ID: "a2", Role: "assistant", Timestamp: &t1, Blocks: []history.ChatBlock{{Type: "text", Text: strings.Repeat("详细回答内容，", 30)}}},
	})
	if len(turns) != 2 {
		t.Fatalf("len(turns) = %d, want 2", len(turns))
	}
	if turns[1].Weight <= turns[0].Weight {
		t.Fatalf("longer turn weight (%v) should exceed shorter turn weight (%v)", turns[1].Weight, turns[0].Weight)
	}
	if turns[0].ReplyPreview != "短答" || !strings.HasPrefix(turns[1].ReplyPreview, "详细回答内容") {
		t.Fatalf("unexpected reply previews: %+v", turns)
	}
}

func TestSessionChatM5PermKeyboardPeekFindHistoryTimelineAndFileLink(t *testing.T) {
	ts := time.Date(2026, 12, 30, 14, 10, 0, 0, time.UTC).UnixMilli()
	wsDir := t.TempDir()
	targetFile := filepath.Join(wsDir, "handler.go")
	if err := os.WriteFile(targetFile, []byte("package demo\n\nfunc Handle() int {\n\treturn 42\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := &fakeM3ChatServer{}
	srv.pageHandler = func(p rpc.SessionChatPageParams) (rpc.SessionChatPageResult, error) {
		return rpc.SessionChatPageResult{
			Terminal:  p.Terminal,
			Agent:     "claude",
			SessionID: "sess-m5",
			Messages: []history.ChatMessage{
				{ID: "u1", Role: "user", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "请定位 Needle 问题"}}},
				{ID: "a1", Role: "assistant", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "已在 [handler.go](handler.go:3) 找到 Needle 根因。"}}},
				{ID: "u2", Role: "user", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "确认一下测试"}}},
				{ID: "a2", Role: "assistant", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "第二处 needle 也已修复。"}}},
			},
			BeforeOffset: 0,
			EndOffset:    200,
		}, nil
	}
	srv.extra = map[string]func(json.RawMessage) (any, error){
		"terminal.read": func(raw json.RawMessage) (any, error) {
			return map[string]any{
				"terminal": "t1",
				"running":  true,
				"lines":    []string{"Claude Code v2.0", "Allow bash command: go test ./... ?", "> 1. Allow   2. Deny", ""},
			}, nil
		},
	}
	c := startFakeM3ChatDaemon(t, srv)

	a := previewApp(t)
	a.c = c
	a.roles.loaded = true
	a.lark.loaded = true
	a.state.SidebarHidden = true
	a.state.DefaultSessionView = sessionViewChat
	w := &a.workspaces[0]
	w.Path = wsDir
	w.Terminals = []terminalInfo{{
		ID: "t1", WorkspaceID: w.ID, Agent: "claude", Title: "Claude", Running: true, Dir: wsDir,
		AgentState: &agentState{Status: agent.StatusIdle, SessionID: "sess-m5"},
	}}
	a.indexWorkspaces()
	a.selected = w.ID
	a.activeTerm[w.ID] = "t1"
	recTerminal(t, a)

	tt := newTester(func() {
		a.runPending()
		a.build()
	}, 1280, 820)
	settle(tt)

	m := locales.In("zh-Hans")
	waitCard(t, a, tt, "M5 chat loaded", func() bool {
		return tt.HasText("请定位 Needle 问题") && tt.HasText("第二处 needle 也已修复。")
	})
	cv := a.cardViews["t1"]
	if cv == nil {
		t.Fatal("missing sessionCardView")
	}

	// 1. 权限审批卡：支持长命令折叠、查看终端实时画面弹窗、键盘 ↑/↓/Enter 与数字键 2 直选 allow_round
	longCmd := strings.Repeat("echo step\n", 15)
	srv.push(rpc.SessionChatFrame{
		Type: rpc.ChatFramePermissions,
		Permissions: []rpc.SessionChatPerm{{
			ID:                 "perm-kbd",
			Tool:               "Bash",
			Summary:            longCmd,
			FullCommand:        longCmd,
			AllowRoundEligible: true,
		}},
	})
	waitCard(t, a, tt, "permission card with keyboard hints visible", func() bool {
		return tt.HasText(m.ChatPermAllowRound()) && tt.HasText(m.ChatPeekTerminal()) && tt.HasText(m.ChatDiffMoreLines(3))
	})

	// 点击「查看终端」打开实时画面速览弹窗并加载 terminal.read 内容
	if err := tt.Click(m.ChatPeekTerminal()); err != nil {
		t.Fatalf("click peek terminal: %v", err)
	}
	waitCard(t, a, tt, "terminal peek screen rendered", func() bool {
		return tt.HasText(m.ChatPeekTerminalTitle()) && tt.HasText("Allow bash command: go test ./... ?")
	})
	// Esc 关闭终端速览弹窗
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if cv.termPeekOpen {
		t.Fatal("Escape did not close terminal peek overlay")
	}

	// P0-1: 非空输入框存在挂起权限卡时，真实按数字键 2 绝不能误触审批
	cv.comp.text = "改第 "
	cv.comp.textSig.Set("改第 ")
	cv.bumpComp()
	settle(tt)
	tt.Key(0, ui.Key2)
	settle(tt)
	srv.mu.Lock()
	accidentalDecides := len(srv.decideCalls)
	srv.mu.Unlock()
	if accidentalDecides != 0 {
		t.Fatalf("non-empty composer must not trigger permission decision on digit 2, got %d calls", accidentalDecides)
	}

	// 清空输入框后聚焦 Composer，通过真实 UI 按键 tt.Key(0, ui.Key2) 触发第 2 项（allow_round）
	cv.comp.text = ""
	cv.comp.textSig.Set("")
	cv.bumpComp()
	if cv.comp.inputEl != nil && cv.comp.inputEl.Valid() {
		cv.comp.inputEl.Focus()
	}
	settle(tt)
	tt.Key(0, ui.Key2)
	waitCard(t, a, tt, "real Key2 dispatched allow_round", func() bool {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		return len(srv.decideCalls) == 1 && srv.decideCalls[0].id == "perm-kbd" && srv.decideCalls[0].behavior == "allow_round"
	})
	srv.push(rpc.SessionChatFrame{Type: rpc.ChatFramePermissions, Permissions: nil})

	// 2. P0-2 & P0-3: B 面内真实 ⌘F 打开查找栏，连续按 Enter 保持焦点不失焦（1/3 -> 2/3 -> 3/3），Esc 关闭后放行 ⇧⌘G
	tt.Key(ui.Cmd, ui.KeyF)
	settle(tt)
	if !cv.findOpen || !a.paneFindActive(w) {
		t.Fatal("Cmd+F should open in-chat find bar and activate paneFindActive")
	}
	tt.Type("needle")
	settle(tt)
	if len(cv.findMatches) != 3 || !tt.HasText("1/3") {
		t.Fatalf("expected 3 matches with status 1/3, got len=%d texts=%v", len(cv.findMatches), tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	settle(tt)
	if cv.findCur != 1 || !tt.HasText("2/3") {
		t.Fatalf("first Enter expected 2/3, got cur=%d", cv.findCur)
	}
	// 连续第二次按 Enter 必须依然保留焦点并跳到 3/3
	tt.Key(0, ui.KeyEnter)
	settle(tt)
	if cv.findCur != 2 || !tt.HasText("3/3") {
		t.Fatalf("second Enter lost focus on find input, got cur=%d", cv.findCur)
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if cv.findOpen || a.paneFindActive(w) {
		t.Fatal("Escape should close find bar and release paneFindActive")
	}

	// 3. P1-3: Composer 发送历史（含 /compact 与未发草稿保留）真实 ↑/↓ 回溯与恢复
	cv.recordChatHistory("第一条历史指令")
	cv.recordChatHistory("/compact")
	if cv.comp.inputEl != nil && cv.comp.inputEl.Valid() {
		cv.comp.inputEl.Focus()
	}
	settle(tt)
	tt.Type("未发草稿")
	settle(tt)
	tt.Key(0, ui.KeyUp)
	settle(tt)
	if cv.comp.text != "/compact" {
		t.Fatalf("Up from single-line draft expected /compact, got %q", cv.comp.text)
	}
	// 回溯到 /compact 后继续按 Up 不被斜杠菜单劫持，正常翻到更早一条
	tt.Key(0, ui.KeyUp)
	settle(tt)
	if cv.comp.text != "第一条历史指令" {
		t.Fatalf("second Up past /compact expected 第一条历史指令, got %q", cv.comp.text)
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyDown)
	settle(tt)
	if cv.comp.text != "未发草稿" {
		t.Fatalf("Down back to bottom expected saved draft 未发草稿, got %q", cv.comp.text)
	}
	cv.comp.text = ""
	cv.comp.textSig.Set("")
	cv.bumpComp()

	// 4. 正文 Markdown 本地文件链接与反引号纯路径解析：存在文件可跳第 3 行，不存在文件与普通 ID 不误亮
	linkFn := a.chatMarkdownFileLink("t1")("handler.go:3")
	if linkFn == nil {
		t.Fatal("expected chatMarkdownFileLink to resolve handler.go:3")
	}
	if deadFn := a.chatMarkdownFileLink("t1")("nonexistent.go:9"); deadFn != nil {
		t.Fatal("expected chatMarkdownFileLink to return nil for missing local file")
	}
	codeResolver := a.chatMarkdownCodeFileLinkFor("t1", cv)
	if codeResolver == nil {
		t.Fatal("expected chatMarkdownCodeFileLinkFor non-nil on local host")
	}
	if abs, fn := codeResolver("handler.go:3"); abs != targetFile || fn == nil {
		t.Fatalf("codeResolver(handler.go:3) = (%q, %v), want (%q, non-nil)", abs, fn != nil, targetFile)
	}
	if abs, fn := codeResolver("nonexistent.go"); abs != "" || fn != nil {
		t.Fatalf("codeResolver(nonexistent.go) = (%q, %v), want empty/nil", abs, fn != nil)
	}
	if abs, fn := codeResolver("t_8c702d90"); abs != "" || fn != nil {
		t.Fatalf("codeResolver(t_8c702d90) = (%q, %v), want empty/nil", abs, fn != nil)
	}
	linkFn()
	fv := a.files[w.ID]
	if fv == nil || fv.cur == nil || fv.cur.path != targetFile || fv.cur.gotoLine != 3 || fv.prevTerm != "t1" {
		t.Fatalf("clicking markdown file link did not open handler.go at line 3 from t1: cur=%+v prevTerm=%q", fv.cur, fv.prevTerm)
	}
	settle(tt)

	// 5. P1-1: 切回 t1 并验证离底未读仅统计真正新增的非自发消息（原地更新同 ID 不误涨）与零 Untracked 信号读取
	a.selectKey(w, "t1", true)
	a.markDirty()
	settle(tt)
	cv.atEndSig.Set(false)
	// 原地更新已有消息 a2 不增加未读
	srv.push(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameItems,
		EndOffset: 220,
		Messages:  []history.ChatMessage{{ID: "a2", Role: "assistant", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "第二处 needle 也已修复（补充）。"}}}},
	})
	waitCard(t, a, tt, "in-place update applied", func() bool {
		return tt.HasText("第二处 needle 也已修复（补充）。")
	})
	if cv.unreadAway != 0 {
		t.Fatalf("in-place update of existing message should not bump unreadAway, got %d", cv.unreadAway)
	}
	// 真正新消息 a3 到达才增加未读 +1
	srv.push(rpc.SessionChatFrame{
		Type:      rpc.ChatFrameItems,
		EndOffset: 260,
		Messages:  []history.ChatMessage{{ID: "a3", Role: "assistant", Timestamp: &ts, Blocks: []history.ChatBlock{{Type: "text", Text: "新增回复 a3"}}}},
	})
	waitCard(t, a, tt, "new incoming message bumps unread badge to 1", func() bool {
		return cv.unreadAway == 1 && tt.HasText("1")
	})

	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "session_card.go") ||
			strings.Contains(loc, "session_chat_steps.go") ||
			strings.Contains(loc, "session_chat_composer.go") ||
			strings.Contains(loc, "session_chat_overlays.go") ||
			strings.Contains(loc, "session_chat_m5.go") {
			t.Fatalf("unexpected untracked signal read: %s", loc)
		}
	}
}

func TestSessionChatMarkdownLinkFollowsTerminalLinkCardSetting(t *testing.T) {
	a, cv, _ := setupFooterControlsApp(t, "antigravity", agent.StatusIdle, &rpc.SessionChatMeta{
		Agent: "antigravity",
	}, nil)
	w := a.workspace(a.selected)
	w.Path = t.TempDir()
	targetFile := filepath.Join(w.Path, "demo.go")
	if err := os.WriteFile(targetFile, []byte("package demo\nfunc A() {}\nfunc B() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.setCardMode("t1", true)
	m := locales.In("zh-Hans")

	tt := newTester(func() {
		a.runPending()
		box := ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16))
		cv.paneEl = box
		box.Children(func() {
			mdView{
				size:         14,
				fileLink:     a.chatMarkdownFileLinkFor("t1", cv),
				codeFileLink: a.chatMarkdownCodeFileLinkFor("t1", cv),
				webLink:      a.chatMarkdownWebLinkFor("t1", cv),
			}.page(parseMarkdown("查看 [demo.go](demo.go:3) 与 [官网](https://example.com)。"))
			a.reactive(func() {
				a.linkCardView(box, "t1")
			})
		})
	}, 960, 480)
	settle(tt)

	// 1. 默认（LinkClickOpens=false）单击文件链接弹出 linkCard 操作浮卡，而不是直接跳走。
	if err := tt.Click("demo.go"); err != nil {
		t.Fatalf("click demo.go: %v", err)
	}
	settle(tt)
	if a.linkCard == nil || a.linkCard.path != targetFile || a.linkCard.line != 3 {
		t.Fatalf("expected linkCard for demo.go:3, got %+v", a.linkCard)
	}
	if !tt.HasText(m.LinksOpenInFileTab()) {
		t.Fatalf("expected linkCard action %q visible, texts=%v", m.LinksOpenInFileTab(), tt.Texts())
	}

	// 关闭浮卡后，Cmd+点击直接按设定在文件标签中打开到第 3 行。
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if a.linkCard != nil {
		t.Fatalf("expected Escape to dismiss linkCard, got %+v", a.linkCard)
	}
	tt.HoldModifiers(ui.Cmd)
	if err := tt.Click("demo.go"); err != nil {
		t.Fatalf("cmd+click demo.go: %v", err)
	}
	tt.HoldModifiers(0)
	settle(tt)
	fv := a.files[w.ID]
	if fv == nil || fv.cur == nil || fv.cur.path != targetFile || fv.cur.gotoLine != 3 {
		t.Fatalf("cmd+click did not open demo.go:3 directly: fv=%+v", fv)
	}

	// 2. 默认单击网页链接同样弹出 linkCard（url 模式）。
	if err := tt.Click("官网"); err != nil {
		t.Fatalf("click web link: %v", err)
	}
	settle(tt)
	if a.linkCard == nil || a.linkCard.url != "https://example.com" {
		t.Fatalf("expected url linkCard for https://example.com, got %+v", a.linkCard)
	}
}

func TestSessionChatInlineCodeEmbeddedDirAndFilePaths(t *testing.T) {
	a, cv, _ := setupFooterControlsApp(t, "antigravity", agent.StatusIdle, &rpc.SessionChatMeta{
		Agent: "antigravity",
	}, nil)
	w := a.workspace(a.selected)
	w.Path = t.TempDir()
	appDir := filepath.Join(w.Path, "internal", "app")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	goFile := filepath.Join(appDir, "markdown.go")
	if err := os.WriteFile(goFile, []byte("package app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.setCardMode("t1", true)
	m := locales.In("zh-Hans")

	tt := newTester(func() {
		a.runPending()
		box := ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(16))
		cv.paneEl = box
		box.Children(func() {
			mdView{
				size:         14,
				fileLink:     a.chatMarkdownFileLinkFor("t1", cv),
				codeFileLink: a.chatMarkdownCodeFileLinkFor("t1", cv),
				pathIsDir:    a.chatMarkdownPathIsDirFor("t1", cv),
				webLink:      a.chatMarkdownWebLinkFor("t1", cv),
			}.page(parseMarkdown("已通过：`go vet ./internal/app/...`、`go test ./internal/app/markdown.go` 与 `TestNoLiteralType` / `/` 。"))
			a.reactive(func() {
				a.linkCardView(box, "t1")
			})
		})
	}, 960, 480)
	settle(tt)

	// 1. 命令内嵌目录 `./internal/app/...` 拆出可点击目录芯片 `./internal/app/`，单击弹出目录操作卡（在文件栏中显示）。
	if err := tt.Click("./internal/app/"); err != nil {
		t.Fatalf("click embedded dir chip ./internal/app/: %v (texts=%v)", err, tt.Texts())
	}
	settle(tt)
	if a.linkCard == nil || a.linkCard.path != appDir || !a.linkCard.isDir {
		t.Fatalf("expected directory linkCard for %q, got %+v", appDir, a.linkCard)
	}
	if !tt.HasText(m.CommonRevealInFilesPanel()) {
		t.Fatalf("expected directory linkCard action %q, texts=%v", m.CommonRevealInFilesPanel(), tt.Texts())
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)

	// 2. 命令内嵌文件 `./internal/app/markdown.go` 同样可点击弹出文件操作卡。
	if err := tt.Click("./internal/app/markdown.go"); err != nil {
		t.Fatalf("click embedded file chip ./internal/app/markdown.go: %v", err)
	}
	settle(tt)
	if a.linkCard == nil || a.linkCard.path != goFile || a.linkCard.isDir {
		t.Fatalf("expected file linkCard for %q, got %+v", goFile, a.linkCard)
	}

	// 3. 裸根目录 `/` 与普通标识符不得被误识别为路径芯片。
	codeResolver := a.chatMarkdownCodeFileLinkFor("t1", cv)
	if p, fn := codeResolver("/"); p != "" || fn != nil {
		t.Fatalf("bare root / must not resolve to path chip: p=%q fn=%v", p, fn != nil)
	}
	if p, fn := codeResolver("TestNoLiteralType"); p != "" || fn != nil {
		t.Fatalf("plain identifier must not resolve to path chip: p=%q fn=%v", p, fn != nil)
	}

	// 4. 参数很多的长命令（超过 16 个非路径 token）不能提前耗尽候选预算，末尾的 `./internal/app/...` 仍应拆出目录芯片。
	longCmd := "env -u A -u B -u C -u D -u E -u F -u G -u H -u I -u J go test -count=1 ./internal/app/..."
	mvLong := mdView{
		codeFileLink: codeResolver,
		pathIsDir:    a.chatMarkdownPathIsDirFor("t1", cv),
	}
	parts, links, okLong := mvLong.splitInlineCodePaths(mdInline{text: longCmd, style: mdMono})
	foundDir := false
	for i, pt := range parts {
		if links[i].iconPath == appDir && links[i].isDir && pt.text == "./internal/app/" {
			foundDir = true
			break
		}
	}
	if !okLong || !foundDir {
		t.Fatalf("long command failed to resolve trailing dir chip: ok=%v parts=%+v links=%+v", okLong, parts, links)
	}

	// 5. 只读历史等回退路径点击目录芯片时，必须在文件栏定位目录而不是错建指向目录的 fileDoc 标签页。
	a.openChangedChatFileFor("", nil, appDir, 0)
	fvDir := a.files[w.ID]
	if fvDir == nil || fvDir.reveal != appDir {
		t.Fatalf("directory fallback click should reveal %q in files sidebar, got fv=%+v", appDir, fvDir)
	}
	if fvDir.cur != nil && fvDir.cur.path == appDir {
		t.Fatalf("directory click must not open directory as fileDoc tab: fv.cur=%+v", fvDir.cur)
	}

	// 6. Agent 运行中打开 linkCard 后，按 Esc 必须优先关闭 linkCard 而不是打断/停止正在运行的 Agent。
	a.setCardMode("t1", true)
	cv.store.set(func(st *chatStoreState) {
		st.Meta.Status = agent.StatusWorking
	})
	a.linkCard = &linkCard{term: "t1", path: goFile, isDir: false}
	if !a.cardPaneKey(w.ID, "t1", cv.paneEl, ui.KeyEvent{Key: ui.KeyEscape}) {
		t.Fatal("cardPaneKey(Esc) should consume Escape to dismiss linkCard")
	}
	if a.linkCard != nil {
		t.Fatalf("linkCard should be nil after Escape, got %+v", a.linkCard)
	}
	if cv.comp.stopping {
		t.Fatal("Escape while linkCard is open must not trigger stopChatGeneration")
	}
}
