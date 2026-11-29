package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/rpc"
)

func TestChatDefaultLaunch(t *testing.T) {
	type launch struct {
		Workspace string `json:"workspace"`
		Agent     string `json:"agent"`
		Model     string `json:"model"`
	}
	started := make(chan launch, 8)
	a := previewApp(t)
	a.home = t.TempDir()
	a.c = startLaunchTestServer(t, func(method string, raw json.RawMessage) (any, error) {
		if method == "terminal.create" {
			var p launch
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			started <- p
			return map[string]string{"id": "t-new"}, nil
		}
		return struct{}{}, nil
	})
	w := &a.workspaces[0]
	a.chatDir = w.Path
	*a.sectionsOpen["p3"] = false // 收起下方无标题的 Claude 会话行，避免 tt.Click("Claude") 先命中背景侧栏行
	a.daemon.Agents = []string{"claude", "antigravity"}
	a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog(), "antigravity": {Agent: "antigravity"}}
	a.state.AgentLaunch = map[string]agentLaunchPref{"claude": {Model: "claude-opus-5-5"}}
	tt := newTester(a.build, 1000, 640)
	settle(tt)
	plus := a.withKey("新草稿", "newChat")
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		settle(tt)
	}
	wantLaunch := func(ag, model string) {
		t.Helper()
		until(t, tt, "terminal.create", func() bool { return len(started) > 0 })
		if got := <-started; got != (launch{Workspace: w.ID, Agent: ag, Model: model}) {
			t.Fatalf("terminal.create = %+v, want agent %q, model %q", got, ag, model)
		}
	}
	openMenu := func() {
		t.Helper()
		if err := tt.RightClick(plus); err != nil {
			t.Fatal(err)
		}
		settle(tt)
	}

	click(plus)
	click("Claude")
	model, ok := tt.Find("Sonnet 5.5")
	if !ok {
		t.Fatal("missing model in the right panel")
	}
	click("Sonnet 5.5")
	if got, ok := tt.Find("Sonnet 5.5"); !ok || got.X != model.X {
		t.Fatalf("draft model appeared in the left menu or shifted the model panel: before=%+v after=%+v", model, got)
	}
	if a.state.ChatLaunch.Agent != "" || len(started) != 0 {
		t.Fatal("draft applied before confirmation")
	}
	click("设为默认并启动")
	wantLaunch("claude", "claude-sonnet-5-5")
	until(t, tt, "saved chat default", func() bool {
		return loadUIState(a.home).ChatLaunch.Model == "claude-sonnet-5-5"
	})
	a.state.ChatLaunch = loadUIState(a.home).ChatLaunch
	click(plus)
	wantLaunch("claude", "claude-sonnet-5-5")
	openMenu()
	click("启动 Claude")
	wantLaunch("claude", "claude-opus-5-5")

	openMenu()
	click("草稿默认模型")
	click("Antigravity")
	click("保存")
	if a.state.ChatLaunch.Agent != "antigravity" || !a.state.ChatLaunch.isEmpty() || len(started) != 0 {
		t.Fatalf("editing the default started a session or saved the wrong value: %+v", a.state.ChatLaunch)
	}
	a.state.SidebarHidden = true
	a.openSettings()
	settle(tt)
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	wantLaunch("antigravity", "")

	a.disabled = []string{"antigravity"}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	settle(tt)
	if a.chatPicker == nil || len(started) != 0 {
		t.Fatal("shortcut with unavailable default did not show the menu with the sidebar hidden")
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	settle(tt)
	if !tt.HasText("设为默认并启动") || len(started) != 0 {
		t.Fatal("keyboard selection did not open the model panel")
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if a.chatPicker == nil || tt.HasText("设为默认并启动") {
		t.Fatal("first Escape did not close only the model panel")
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if a.chatPicker != nil || a.state.ChatLaunch.Agent != "antigravity" {
		t.Fatalf("after Escape: picker=%t, default=%+v", a.chatPicker != nil, a.state.ChatLaunch)
	}
}

func TestPreviewChatDefaults(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("preview directory required")
	}
	a := previewApp(t)
	offlineClient(t, a)
	a.chatDir = a.workspaces[0].Path
	*a.sectionsOpen["p3"] = false
	a.daemon.Agents = []string{"claude", "codex", "cursor", "grok", "antigravity", "zcode"}
	a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog()}
	tt := newPreviewTesterSize(a, true, minWindowWidth, minWindowHeight)
	if err := tt.Click(a.withKey("新草稿", "newChat")); err != nil {
		t.Fatal(err)
	}
	settleMenu(tt)
	if err := tt.Click("Claude"); err != nil {
		t.Fatal(err)
	}
	settleMenu(tt)
	savePNG(t, tt, "chat-default-model-dark.png")
	a.openSettings()
	settleMenu(tt)
	savePNG(t, tt, "settings-order-dark.png")
}

func TestChatMultiWorkspacePickerAndRunningFilterClear(t *testing.T) {
	// 1. 草稿项目下有多个工作区时，按 ⇧⌘N 仍能通过顶栏锚点弹出默认模型选择器。
	a := previewApp(t)
	offlineClient(t, a)
	w := a.workspaces[1] // p2: /Users/x/Chat
	a.chatDir = w.Path
	a.workspaces = append(a.workspaces, workspace{
		ID: "w2-extra", ProjectID: w.ProjectID, Name: "feat-extra", Kind: "worktree", Project: w.Project, Label: "Chat/feat-extra", Path: "/Users/x/Chat-extra",
	})
	a.indexWorkspaces()
	a.daemon.Agents = []string{"claude", "codex"}
	tt := newTester(a.build, 1000, 640)
	settle(tt)
	if a.scratchPinned() {
		t.Fatal("multi-workspace drafts project should not be pinned at top")
	}
	tt.Key(ui.Cmd|ui.Shift, ui.KeyN)
	settle(tt)
	if a.chatPicker == nil || !tt.HasText("Codex") {
		t.Fatalf("multi-workspace drafts shortcut did not render picker: picker=%v", a.chatPicker != nil)
	}

	// 2. 开启「只看运行中」后移除全部项目，筛选按钮仍保留以切回项目视图并恢复草稿入口。
	b := previewApp(t)
	offlineClient(t, b)
	b.projects, b.workspaces = nil, nil
	b.indexWorkspaces()
	b.state.SidebarGroup = sidebarByStatus
	tb := newTester(b.build, 1000, 640)
	settle(tb)
	if err := tb.Click("只看运行中的会话"); err != nil {
		t.Fatalf("running filter toggle disappeared with zero projects: %v", err)
	}
	settle(tb)
	if b.state.SidebarGroup == sidebarByStatus {
		t.Fatal("clicking running filter did not return to projects view")
	}
	if _, ok := tb.Find("草稿"); !ok {
		t.Fatal("drafts row did not reappear after clearing running filter")
	}
}

func TestChatVirtualSurvivesRefreshAndMultiWorkspaceMenu(t *testing.T) {
	// 1. 已有普通项目、尚未建草稿时，单击「草稿」打开虚拟启动页；轮询刷新不能把它切回普通项目，且不显示「打开文件」提示。
	a := previewApp(t)
	offlineClient(t, a)
	dir := filepath.Join(t.TempDir(), "Drafts")
	a.daemon.Chat = &rpc.ChatLocation{Path: dir}
	a.loaded = true
	a.selected = chatVirtualID
	a.apply(a.projects, a.workspaces)
	if a.selected != chatVirtualID {
		t.Fatalf("apply switched virtual drafts selection to %q", a.selected)
	}
	tt := newTester(a.build, 1000, 640)
	settle(tt)
	if tt.HasText("打开文件") {
		t.Fatal("virtual drafts empty page should not show quick-open file hint")
	}

	// 2. 草稿项目含多个工作区时，右键项目头应仍提供「草稿默认模型」。
	b := previewApp(t)
	offlineClient(t, b)
	chatDir := filepath.Join(t.TempDir(), "DraftsMulti")
	b.daemon.Chat = &rpc.ChatLocation{Path: chatDir, WorkspaceID: "w-chat-1"}
	b.projects = []project{{ID: "p-chat", Name: "草稿", Path: chatDir}}
	b.workspaces = []workspace{
		{ID: "w-chat-1", ProjectID: "p-chat", Project: "草稿", Name: "main", Kind: "main", Path: chatDir},
		{ID: "w-chat-2", ProjectID: "p-chat", Project: "草稿", Name: "feat", Kind: "worktree", Path: filepath.Join(chatDir, "feat")},
	}
	b.indexWorkspaces()
	tb := newTester(b.build, 1000, 640)
	settle(tb)
	if err := tb.RightClick("草稿"); err != nil {
		t.Fatalf("right click multi-workspace drafts project: %v", err)
	}
	settle(tb)
	if !tb.HasText("草稿默认模型") {
		t.Fatal("multi-workspace drafts project header menu missing ChatDefaultModel")
	}
}
