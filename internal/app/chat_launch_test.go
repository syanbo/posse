package app

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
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
	a.daemon.Agents = []string{"claude", "antigravity"}
	a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog(), "antigravity": {Agent: "antigravity"}}
	a.state.AgentLaunch = map[string]agentLaunchPref{"claude": {Model: "claude-opus-5-5"}}
	tt := newTester(a.build, 1000, 640)
	settle(tt)
	plus := a.withKey("新聊天", "newChat")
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
	click("聊天默认模型")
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
	a.daemon.Agents = []string{"claude", "codex", "cursor", "grok", "antigravity", "zcode"}
	a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog()}
	tt := newPreviewTesterSize(a, true, minWindowWidth, minWindowHeight)
	if err := tt.Click(a.withKey("新聊天", "newChat")); err != nil {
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
