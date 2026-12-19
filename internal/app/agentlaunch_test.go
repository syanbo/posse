package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/client"
	"posse/internal/rpc"
	"posse/locales"
)

func boolPtr(v bool) *bool { return &v }

// startLaunchTestServer 启动一个可控的本地 RPC 测试服务，记录收到的调用并按方法返回结果。
func startLaunchTestServer(t *testing.T, handler func(method string, raw json.RawMessage) (any, error)) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "posse-launch-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := rpc.NewServer()
	for _, method := range []string{"agent.models", "terminal.create", "workspace.create", "task.start", "daemon.state"} {
		m := method
		srv.Handle(m, func(_ context.Context, raw json.RawMessage) (any, error) {
			return handler(m, raw)
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Serve(ctx, ln)
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})
	return &client.Client{Socket: sock, Home: dir}
}

func sampleClaudeCatalog() agent.ModelList {
	return agent.ModelList{
		Agent:        "claude",
		Efforts:      []string{"low", "medium", "high", "xhigh", "max"},
		DefaultModel: "claude-opus-5-5",
		SupportsFast: true,
		Models: []agent.ModelOption{
			{ID: "claude-opus-5-5", Label: "Opus 5.5", Aliases: []string{"opus"}, Default: true, Efforts: []string{"low", "medium", "high", "xhigh", "max"}, SupportsFast: true},
			{ID: "claude-sonnet-5-5", Label: "Sonnet 5.5", Aliases: []string{"sonnet"}, Efforts: []string{"low", "medium", "high", "max"}, SupportsFast: false},
			{ID: "claude-haiku-5-5", Label: "Haiku 5.5", Aliases: []string{"haiku"}, SupportsFast: false},
		},
	}
}

func sampleGrokCatalog() agent.ModelList {
	return agent.ModelList{
		Agent:        "grok",
		Source:       "cache",
		DefaultModel: "grok-4.7",
		Efforts:      []string{"low", "medium", "high", "xhigh"},
		SupportsFast: true,
		Models: []agent.ModelOption{
			{ID: "grok-4.7", Label: "Grok 4.7", Default: true, Efforts: []string{"low", "medium", "high", "xhigh"}, SupportsFast: true},
			{ID: "gpt-5.4", Label: "GPT-5.4", Efforts: []string{"low", "high"}, SupportsFast: true},
			{ID: "grok-4.6", Label: "Grok 4.6", Efforts: []string{"low", "high"}, SupportsFast: false},
		},
	}
}

func TestAgentLaunchStateCloneRace(t *testing.T) {
	home := t.TempDir()
	a := &app{home: home}
	// 模拟主线程连续改写 AgentLaunch 与触发异步 saveStateFile，验证 cloneAgentLaunch 隔离后台落盘协程与主线程改写（-race 无竞态）
	for i := range 60 {
		f := i%2 == 0
		a.saveAgentPref("claude", agentLaunchPref{
			Model:      "claude-opus-5-5",
			ModelLabel: "Opus 5.5",
			Effort:     "high",
			Fast:       &f,
		})
		if i%3 == 0 {
			a.saveAgentPref("codex", agentLaunchPref{
				Model:  "gpt-5.4",
				Effort: "xhigh",
				Fast:   boolPtr(true),
			})
		} else {
			a.saveAgentPref("codex", agentLaunchPref{})
		}
	}
	// 等待最后一次异步落盘写完再退出，避免 t.TempDir 清理与后台写文件竞态
	wantSeq := uiSaveSeq.Load()
	path := uiStatePath(home)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		uiSave.Lock()
		done := uiSave.written[path] >= wantSeq
		uiSave.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	got := a.agentPref("claude")
	if got.Model != "claude-opus-5-5" || got.Effort != "high" || got.Fast == nil {
		t.Fatalf("saved pref = %+v", got)
	}
	// 清空配置应删除映射并落盘
	a.saveAgentPref("claude", agentLaunchPref{})
	a.saveAgentPref("codex", agentLaunchPref{})
	if len(a.state.AgentLaunch) != 0 {
		t.Fatalf("expected empty AgentLaunch after reset, got %+v", a.state.AgentLaunch)
	}
	wantSeq = uiSaveSeq.Load()
	for time.Now().Before(deadline) {
		uiSave.Lock()
		done := uiSave.written[path] >= wantSeq
		uiSave.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestAgentLaunchGrokFastAndEffortPref(t *testing.T) {
	a := &app{
		modelCatalogs: map[string]agent.ModelList{
			"grok": sampleGrokCatalog(),
		},
	}
	pref := agentLaunchPref{}
	open := true
	tt := newTester(func() {
		ui.Box().Style(s.Width(800), s.Height(600)).Children(func() {
			anchor := ui.Box().Key("anchor").Style(s.Width(120), s.Height(28))
			if open {
				a.agentLaunchOverlay(anchor, agentLaunchPanelOpts{
					key:        "grok-test",
					agent:      "grok",
					pref:       &pref,
					showPrompt: false,
					onEscape:   func() { open = false },
				})
			}
		})
	}, 800, 600)
	tt.Frame()
	if err := tt.Click("GPT-5.4"); err != nil {
		t.Fatalf("click grok model: %v (texts=%v)", err, tt.Texts())
	}
	if err := tt.Click("High"); err != nil {
		t.Fatalf("click high: %v (texts=%v)", err, tt.Texts())
	}
	if err := tt.Click("快速"); err != nil {
		t.Fatalf("click fast: %v (texts=%v)", err, tt.Texts())
	}
	if pref.Model != "gpt-5.4" || pref.Effort != "high" || pref.Fast == nil || !*pref.Fast {
		t.Fatalf("stored Grok pref = %+v", pref)
	}
	// 切到不支持 fast 的模型时自动清掉 Fast
	if err := tt.Click("Grok 4.6"); err != nil {
		t.Fatalf("click grok-4.6: %v (texts=%v)", err, tt.Texts())
	}
	if pref.Model != "grok-4.6" || pref.Fast != nil {
		t.Fatalf("after switching to non-fast model: pref = %+v", pref)
	}
	// 切回 GPT-5.4 + High + Fast，模拟重启冷启动（未拉取模型目录）仍保留完整启动参数
	if err := tt.Click("GPT-5.4"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("快速"); err != nil {
		t.Fatal(err)
	}
	a.modelCatalogs = nil
	lm := a.resolvedPrefModel("grok", pref)
	if lm.Name != "gpt-5.4" || lm.Effort != "high" || lm.Fast == nil || !*lm.Fast {
		t.Fatalf("cold-start Grok LaunchModel = %+v", lm)
	}
}

func TestAgentLaunchMenuDirectAndPanel(t *testing.T) {
	var mu sync.Mutex
	var started []struct {
		Agent  string `json:"agent"`
		Model  string `json:"model"`
		Effort string `json:"effort"`
		Fast   *bool  `json:"fast"`
		Prompt string `json:"prompt"`
	}
	c := startLaunchTestServer(t, func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "agent.models":
			return sampleClaudeCatalog(), nil
		case "terminal.create":
			var p struct {
				Agent  string `json:"agent"`
				Model  string `json:"model"`
				Effort string `json:"effort"`
				Fast   *bool  `json:"fast"`
				Prompt string `json:"prompt"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			started = append(started, p)
			mu.Unlock()
			return map[string]any{"id": "t-new"}, nil
		default:
			return map[string]any{}, nil
		}
	})
	a := previewApp(t)
	a.home = t.TempDir()
	a.c = c
	a.daemon.Agents = []string{"claude", "codex", "antigravity"}
	a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog()}
	a.state.AgentLaunch = map[string]agentLaunchPref{
		"claude": {Model: "claude-opus-5-5", ModelLabel: "Opus 5.5", Effort: "high", Fast: boolPtr(true)},
	}
	w := a.workspaces[0]

	// 1. 直接点击「Claude Code」主行：按记住的配置直接启动（A2）
	tt := newTester(func() {
		ui.Box().Style(s.Width(900), s.Height(600), s.Padding(16)).Children(func() {
			a.newTerminalButton(&w, 0)
		})
	}, 900, 600)
	tt.Frame()
	if err := tt.Click("新建终端"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("Opus 5.5") || !tt.HasText("High") {
		t.Fatalf("expected remembered summary in menu, texts=%v", tt.Texts())
	}
	if err := tt.Click("Claude"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "direct start RPC", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(started) == 1
	})
	mu.Lock()
	got := started[0]
	mu.Unlock()
	if got.Agent != "claude" || got.Model != "claude-opus-5-5" || got.Effort != "high" || got.Fast == nil || !*got.Fast || got.Prompt != "" {
		t.Fatalf("direct start payload = %+v", got)
	}

	// 2. 改右栏草稿时左栏继续显示旧配置，关闭菜单丢弃草稿。
	if err := tt.Click("新建终端"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyRight)
	settleMenu(tt)
	if !tt.HasText("启动终端") {
		t.Fatalf("right panel did not open on KeyRight, texts=%v", tt.Texts())
	}
	left, ok := tt.Find("Claude")
	if !ok {
		t.Fatal("missing menu item")
	}
	// 切到 Sonnet 5.5（不支持快速模式，应自动清掉 Fast）
	if err := tt.Click("Sonnet 5.5"); err != nil {
		t.Fatalf("click Sonnet 5.5: %v", err)
	}
	pref := a.agentPref("claude")
	if pref.Model != "claude-opus-5-5" || pref.Fast == nil || !*pref.Fast {
		t.Fatalf("draft replaced the saved preference: %+v", pref)
	}
	if got, ok := tt.Find("Claude"); !ok || got != left {
		t.Fatalf("menu item moved from %+v to %+v while editing", left, got)
	}
	// 第一下 Esc 只关右栏，不关外层菜单
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("启动终端") {
		t.Fatal("first Esc did not close right panel")
	}
	if !tt.HasText("Claude") {
		t.Fatal("first Esc unexpectedly closed outer menu")
	}
	// 第二下 Esc 关外层菜单
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tt.HasText("Claude") {
		t.Fatal("second Esc did not close outer menu")
	}

	// 3. 带提示词启动
	if err := tt.Click("新建终端"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if !tt.HasText("快速") {
		t.Fatal("reopened menu did not load the last saved model")
	}
	if err := tt.Click("Sonnet 5.5"); err != nil {
		t.Fatal(err)
	}
	a.launchPanel.prompt = "fix tests"
	tt.Frame()
	if err := tt.Click("启动终端"); err != nil {
		t.Fatalf("click start terminal: %v", err)
	}
	until(t, tt, "panel start RPC", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(started) == 2
	})
	mu.Lock()
	got2 := started[1]
	mu.Unlock()
	if got2.Agent != "claude" || got2.Model != "claude-sonnet-5-5" || got2.Effort != "high" || got2.Fast != nil || got2.Prompt != "fix tests" {
		t.Fatalf("panel start payload = %+v", got2)
	}
	if pref := a.agentPref("claude"); pref.Model != "claude-sonnet-5-5" || pref.Fast != nil {
		t.Fatalf("launch did not save the draft: %+v", pref)
	}
	if a.launchPanel.prompt != "" {
		t.Fatalf("prompt should be cleared after launch, got %q", a.launchPanel.prompt)
	}
	wantSeq := uiSaveSeq.Load()
	path := uiStatePath(a.home)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		uiSave.Lock()
		done := uiSave.written[path] >= wantSeq
		uiSave.Unlock()
		if done {
			break
		}
	}
}

func TestAgentLaunchDialogSummaryStaysStable(t *testing.T) {
	a := &app{modelCatalogs: map[string]agent.ModelList{"claude": sampleClaudeCatalog()}}
	pref := agentLaunchPref{Model: "claude-opus-5-5", ModelLabel: "Opus 5.5", Effort: "max", Fast: boolPtr(true)}
	open := false
	label := locales.In("zh-Hans").LaunchConfigureAgent("Claude")
	tt := newTester(func() {
		ui.Box().Style(s.Padding(16), s.Align(s.Start)).Children(func() {
			a.dialogModelChip("test-picker", "claude", &pref, &open)
		})
	}, 900, 600)
	settle(tt)
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	before, ok := tt.Find(label)
	if !ok {
		t.Fatal("missing configuration button")
	}
	if err := tt.Click("Sonnet 5.5"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if after, ok := tt.Find(label); !ok || !open || after != before {
		t.Fatalf("configuration button moved from %+v to %+v while editing", before, after)
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if open || pref.Model != "claude-sonnet-5-5" || !tt.HasText("Sonnet 5.5") {
		t.Fatalf("configuration button did not show the dialog choice after closing: %+v", pref)
	}
}

func TestAgentLaunchModelWrap(t *testing.T) {
	const first = "GPT-6.2-Sol"
	const long = "GPT Experimental Preview with Extended Context and Long-Running Tool Sessions"
	list := agent.ModelList{
		Agent: "codex", DefaultModel: "gpt-6.2-sol",
		Models: []agent.ModelOption{
			{ID: "gpt-6.2-sol", Label: first, Efforts: []string{"low", "medium", "high", "xhigh", "max", "ultra"}, SupportsFast: true},
			{ID: "experimental", Label: long},
			{ID: "gpt-6.2-astra", Label: "GPT-6.2-Astra"},
			{ID: "gpt-6.1-terra", Label: "GPT-6.1 Terra"},
		},
	}
	for i := range 16 {
		id := fmt.Sprintf("gpt-preview-%02d", i)
		list.Models = append(list.Models, agent.ModelOption{ID: id, Label: fmt.Sprintf("GPT Preview %02d", i)})
	}
	a := previewApp(t)
	a.daemon.Agents = []string{"codex"}
	a.modelCatalogs = map[string]agent.ModelList{"codex": list}
	tt := newPreviewTesterSize(a, true, minWindowWidth, minWindowHeight)
	if err := tt.Click("新建终端"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyRight)
	settleMenu(tt)
	find := func(label string) ui.Rect {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing %q in model picker: %v", label, tt.Texts())
		}
		return r
	}
	defaultChip, firstChip, longChip := find("默认"), find(first), find(long)
	if firstChip.Y != defaultChip.Y || firstChip.X <= defaultChip.X || longChip.Y <= firstChip.Y || longChip.H <= firstChip.H {
		t.Fatalf("model layout: default=%+v first=%+v long=%+v", defaultChip, firstChip, longChip)
	}
	if err := tt.Click(first); err != nil {
		t.Fatal(err)
	}
	settleMenu(tt)
	if pref := a.agentPref("codex"); !pref.isEmpty() || find(long) != longChip {
		t.Fatalf("selection moved model chips or saved the draft before launch: pref=%+v", pref)
	}

	refresh := find("刷新")
	barX := refresh.X + refresh.W + launchPanelPad - 4
	barY := firstChip.Y + 10
	tt.MoveTo(ui.Point{X: barX, Y: barY})
	tt.Frame()
	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		savePNG(t, tt, "agent-launch-model-blocks-dark.png")
	}
	tt.Press(ui.Point{X: barX, Y: barY}, 0)
	tt.MoveTo(ui.Point{X: barX, Y: barY + sz(216)})
	tt.Release(ui.Point{X: barX, Y: barY + sz(216)})
	if err := tt.Click("GPT Preview 15"); err != nil {
		t.Fatalf("cannot select last model after dragging the scrollbar: %v", err)
	}

	custom := strings.Repeat("custom-model-id-", 8) + "v1"
	a.launchPanel.query = custom
	a.markDirty()
	tt.Frame()
	customChip := find(locales.In("zh-Hans").LaunchUseCustomModel(custom))
	if customChip.W > longChip.W || customChip.H <= firstChip.H {
		t.Fatalf("long custom model should wrap within the list: %+v", customChip)
	}
	if err := tt.Click("启动终端"); err != nil {
		t.Fatal(err)
	}
	if pref := a.agentPref("codex"); pref.Model != "gpt-preview-15" {
		t.Fatalf("scrolling and selecting the last model did not set the draft: %+v", pref)
	}
}

func TestAgentLaunchViewerReadOnly(t *testing.T) {
	a, f := requestTestApp(t, "remote-viewer")
	var calls atomic.Int32
	f.mu.Lock()
	f.desktopCall = func(context.Context, rpc.DesktopCall) (any, error) {
		calls.Add(1)
		return nil, nil
	}
	f.mu.Unlock()
	a.loaded = true
	a.workspaces = []workspace{{ID: "w1", Name: "Demo", Label: "Demo"}}
	a.selected = "w1"
	w := a.workspaces[0]

	tt := newTester(func() {
		ui.Column().Style(s.Width(800), s.Height(600)).Children(func() {
			a.newTerminalButton(&w, 0)
			a.launchTile(&w, "claude", "Anthropic")
		})
	}, 800, 600)
	tt.Frame()
	if tt.HasText("新建终端") {
		t.Fatal("viewer should not see + new terminal button")
	}
	// 点击启动磁贴在 viewer 模式下不应发任何写请求，也不能弹出配置浮层
	_ = tt.Click("Claude")
	_ = tt.RightClick("Claude")
	tt.Frame()
	a.runPending()
	if calls.Load() != 0 || tt.HasText("启动终端") {
		t.Fatalf("viewer issued %d writes or opened panel", calls.Load())
	}
}

func TestAgentLaunchLegacyRemoteFallback(t *testing.T) {
	// 1. daemon.info 明确不含 models.v1 时静默降级，不发 agent.models
	a, _ := requestTestApp(t, "legacy-info")
	a.remoteInfo = &rpc.RemoteInfo{Features: []string{"autostart.v1", "git.write.v1"}}
	if a.modelsSupported() {
		t.Fatal("expected modelsSupported=false when remoteInfo lacks models.v1")
	}

	// 2. 未带 remoteInfo 但真实调用返回 CodeUnknown 时静默降级且不写 a.err
	a2 := &app{}
	var modelCalls atomic.Int32
	a2.c = startLaunchTestServer(t, func(method string, _ json.RawMessage) (any, error) {
		if method == "agent.models" {
			modelCalls.Add(1)
			return nil, rpc.Errorf(rpc.CodeUnknown, "unknown method agent.models")
		}
		return map[string]any{}, nil
	})
	a2.ensureAgentModels("claude", false)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a2.runPending()
		if a2.modelsUnsupported {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !a2.modelsUnsupported {
		t.Fatal("expected modelsUnsupported=true after CodeUnknown")
	}
	if a2.err != "" {
		t.Fatalf("CodeUnknown must not set global a.err banner, got %q", a2.err)
	}
	if a2.modelsSupported() {
		t.Fatal("expected modelsSupported=false after CodeUnknown")
	}
	// 降级后不再重复调用
	a2.ensureAgentModels("codex", false)
	if modelCalls.Load() != 1 {
		t.Fatalf("expected 1 model call after downgrade, got %d", modelCalls.Load())
	}

	// 3. 主机连接换代后自动清除旧降级标记
	a3, _ := requestTestApp(t, "reconnect-gen")
	a3.syncModelsHostGen()
	a3.modelsUnsupported = true
	a3.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog()}
	a3.host.detach()
	if !a3.modelsSupported() || len(a3.modelCatalogs) != 0 {
		t.Fatalf("expected host generation bump to reset modelsUnsupported and cache")
	}
}

func TestAgentLaunchNewWorkspaceAndDispatch(t *testing.T) {
	var mu sync.Mutex
	var wsCreateParams map[string]any
	c := startLaunchTestServer(t, func(method string, raw json.RawMessage) (any, error) {
		switch method {
		case "agent.models":
			return sampleClaudeCatalog(), nil
		case "workspace.create":
			var p map[string]any
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			wsCreateParams = p
			mu.Unlock()
			return map[string]any{"id": "w-created"}, nil
		default:
			return map[string]any{}, nil
		}
	})

	a := previewApp(t)
	a.home = t.TempDir()
	a.c = c
	a.daemon.Agents = []string{"claude", "codex", "antigravity"}
	a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog()}
	a.state.AgentLaunch = map[string]agentLaunchPref{
		"claude": {Model: "claude-opus-5-5", ModelLabel: "Opus 5.5", Effort: "medium"},
	}

	// 1. 新建工作区：改草稿后点取消不落盘
	a.openNewWorkspace()
	a.newLaunch["claude"] = agentLaunchPref{Model: "claude-sonnet-5-5", ModelLabel: "Sonnet 5.5", Effort: "max"}
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	if err := tt.Click("取消"); err != nil {
		t.Fatal(err)
	}
	if got := a.agentPref("claude"); got.Model != "claude-opus-5-5" || got.Effort != "medium" {
		t.Fatalf("cancel new workspace overwrote global pref: %+v", got)
	}

	// 2. 新建工作区：改草稿后点创建应落盘并随 workspace.create 发送
	a.openNewWorkspace()
	a.newName = "feat-model"
	a.newLaunch["claude"] = agentLaunchPref{Model: "claude-opus-5-5", ModelLabel: "Opus 5.5", Effort: "high", Fast: boolPtr(true)}
	a.markDirty()
	tt.Frame()
	if err := tt.Click("创建工作区"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "workspace.create RPC", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return wsCreateParams != nil
	})
	mu.Lock()
	gotWS := wsCreateParams
	mu.Unlock()
	if gotWS["model"] != "claude-opus-5-5" || gotWS["effort"] != "high" || gotWS["fast"] != true {
		t.Fatalf("workspace.create params = %+v", gotWS)
	}
	if got := a.agentPref("claude"); got.Effort != "high" || got.Fast == nil || !*got.Fast {
		t.Fatalf("create workspace did not persist global pref: %+v", got)
	}
}

func TestLarkModelShortAliasMatch(t *testing.T) {
	list := sampleClaudeCatalog()
	matched := false
	for _, opt := range list.Models {
		if agent.OptionMatchesID(opt, "opus") {
			matched = true
			if opt.ID != "claude-opus-5-5" {
				t.Fatalf("matched %q, want claude-opus-5-5", opt.ID)
			}
		}
	}
	if !matched {
		t.Fatal("short alias opus did not match versioned claude-opus-5-5")
	}
	// 继承父级短别名 haiku 时也应命中无档位模型 claude-haiku-5-5
	var haikuOpt *agent.ModelOption
	for i := range list.Models {
		if agent.OptionMatchesID(list.Models[i], "haiku") {
			haikuOpt = &list.Models[i]
			break
		}
	}
	if haikuOpt == nil || haikuOpt.ID != "claude-haiku-5-5" || len(haikuOpt.Efforts) != 0 {
		t.Fatalf("haiku alias lookup = %+v", haikuOpt)
	}
}

func TestAgentLaunchReviewRegressions(t *testing.T) {
	// 1. P1-1: 左栏持有焦点时（不点右栏），第一下 Esc 仅收起右栏，第二下才关外层菜单
	t.Run("left-focus-layered-esc-and-prompt-reset", func(t *testing.T) {
		a := previewApp(t)
		a.home = t.TempDir()
		a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog()}
		w := a.workspaces[0]
		tt := newTester(func() {
			ui.Box().Style(s.Width(900), s.Height(600), s.Padding(16)).Children(func() {
				a.newTerminalButton(&w, 0)
			})
		}, 900, 600)
		tt.Frame()
		if err := tt.Click("新建终端"); err != nil {
			t.Fatal(err)
		}
		tt.Key(0, ui.KeyDown)
		tt.Key(0, ui.KeyRight)
		tt.Frame()
		if !tt.HasText("启动终端") {
			t.Fatal("right panel did not open")
		}
		// 故意不点击右栏（焦点留在左栏），按一次 Esc 只能关右栏，外层菜单仍在
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if tt.HasText("启动终端") {
			t.Fatal("first Esc did not close right panel while left menu focused")
		}
		if !tt.HasText("Claude") {
			t.Fatal("first Esc unexpectedly closed outer menu while left menu focused")
		}
		// P1-2: 重开同一家 agent 后输入提示词，Esc 关闭再重开，提示词和搜索词必须已清空
		tt.Key(0, ui.KeyRight)
		tt.Frame()
		a.launchPanel.prompt = "abandoned prompt"
		a.launchPanel.query = "haiku"
		tt.Frame()
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		tt.Key(0, ui.KeyRight)
		tt.Frame()
		if a.launchPanel.prompt != "" || a.launchPanel.query != "" {
			t.Fatalf("reopening same agent leaked state: prompt=%q query=%q", a.launchPanel.prompt, a.launchPanel.query)
		}
	})

	// 2. P1-3 + P1-5 + P2-2 + P2-3: 键盘 Tab 完整可达、快速显式 false 保留、无档位模型清空旧档位、搜索回车优先精确匹配
	t.Run("keyboard-explicit-fast-empty-effort-exact-search", func(t *testing.T) {
		a := &app{
			modelCatalogs: map[string]agent.ModelList{
				"claude": {
					Agent:        "claude",
					Efforts:      []string{"low", "medium", "high", "max"},
					DefaultModel: "claude-opus-5-5",
					DefaultFast:  false,
					SupportsFast: true,
					Models: []agent.ModelOption{
						{ID: "claude-opus-5-5", Label: "Opus 5.5", Default: true, Efforts: []string{"low", "medium", "high", "max"}, SupportsFast: true},
						{ID: "claude-sonnet-5-5-extra", Label: "Sonnet 5.5 Extra", Efforts: []string{"low", "high"}, SupportsFast: false},
						{ID: "claude-sonnet-5-5", Label: "Sonnet 5.5", Efforts: []string{"low", "high"}, SupportsFast: false},
						{ID: "claude-haiku-5-5", Label: "Haiku 5.5", SupportsFast: false},
					},
				},
			},
		}
		pref := agentLaunchPref{Model: "claude-opus-5-5", ModelLabel: "Opus 5.5", Effort: "max"}
		open := true
		tt := newTester(func() {
			ui.Box().Style(s.Width(900), s.Height(600)).Children(func() {
				anchor := ui.Box().Key("anchor").Style(s.Width(120), s.Height(28))
				if open {
					a.agentLaunchOverlay(anchor, agentLaunchPanelOpts{
						key:        "kb-test",
						agent:      "claude",
						pref:       &pref,
						showPrompt: true,
						onEscape:   func() { open = false },
					})
				}
			})
		}, 900, 600)
		tt.Frame()

		// P1-5: 显式开 -> 显式关，Fast 必须保留显式 *false（不能坍缩为 nil）
		if err := tt.Click("快速"); err != nil {
			t.Fatal(err)
		}
		if pref.Fast == nil || !*pref.Fast {
			t.Fatalf("after 1st fast click: Fast=%v, want true", pref.Fast)
		}
		if err := tt.Click("快速"); err != nil {
			t.Fatal(err)
		}
		if pref.Fast == nil || *pref.Fast {
			t.Fatalf("after 2nd fast click: Fast=%v, want explicit false (not nil)", pref.Fast)
		}
		if err := tt.Click("恢复默认"); err != nil {
			t.Fatal(err)
		}
		if pref.Fast != nil || pref.Model != "" || pref.Effort != "" {
			t.Fatalf("after reset: pref=%+v, want zero", pref)
		}

		// P2-2: 从带 max 的 Opus 切到无档位的 Haiku，必须清空旧档位
		if err := tt.Click("Opus 5.5"); err != nil {
			t.Fatal(err)
		}
		if err := tt.Click("Max"); err != nil {
			t.Fatal(err)
		}
		if pref.Effort != "max" {
			t.Fatalf("effort = %q, want max", pref.Effort)
		}
		if err := tt.Click("Haiku 5.5"); err != nil {
			t.Fatal(err)
		}
		if pref.Effort != "" {
			t.Fatalf("switching to Haiku left stale effort %q", pref.Effort)
		}

		// P2-3: 搜索精确 ID claude-sonnet-5-5 回车应命中精确项而非排在前面的 claude-sonnet-5-5-extra
		if err := tt.Click("搜索 Claude 模型或输入 ID…"); err != nil {
			t.Fatal(err)
		}
		tt.Type("claude-sonnet-5-5")
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		if pref.Model != "claude-sonnet-5-5" {
			t.Fatalf("exact search enter picked %q, want claude-sonnet-5-5", pref.Model)
		}

		// P1-3: 仅靠键盘 Tab + Space/Enter 可聚焦并操作模型行、快速开关与思考深度芯片
		a.launchPanel.query = "opus"
		a.markDirty()
		tt.Frame()
		if err := tt.Click("搜索 Claude 模型或输入 ID…"); err != nil {
			t.Fatal(err)
		}
		// 焦点顺序：搜索框 -> 清空按钮 -> 刷新按钮 -> Opus 5.5 -> 快速 -> 档位(默认/Low/Med/High/Max)
		var pickedModel, pickedFast, pickedHigh bool
		for range 16 {
			tt.Key(0, ui.KeyTab)
			tt.Frame()
			switch {
			case !pickedModel:
				tt.Key(0, ui.KeyEnter)
				tt.Frame()
				if pref.Model == "claude-opus-5-5" {
					pickedModel = true
				}
			case !pickedFast:
				tt.Key(0, ui.KeySpace)
				tt.Frame()
				if pref.Fast != nil && *pref.Fast {
					pickedFast = true
				}
			case !pickedHigh:
				tt.Key(0, ui.KeySpace)
				tt.Frame()
				if pref.Effort == "high" {
					pickedHigh = true
				}
			}
			if pickedModel && pickedFast && pickedHigh {
				break
			}
		}
		if !pickedModel || !pickedFast || !pickedHigh {
			t.Fatalf("keyboard Tab could not configure model/fast/effort: model=%v fast=%v high=%v pref=%+v", pickedModel, pickedFast, pickedHigh, pref)
		}
	})

	// 3. P1-4: Viewer 模式守卫（newChat 不弹错误条、openNewWorkspace/openDispatch 不弹窗、提交不改记忆）
	t.Run("viewer-no-chat-banner-and-no-pref-mutation", func(t *testing.T) {
		a, _ := requestTestApp(t, "viewer-strict")
		a.loaded = true
		a.home = t.TempDir()
		a.state.AgentLaunch = map[string]agentLaunchPref{
			"claude": {Model: "claude-opus-5-5", ModelLabel: "Opus 5.5"},
		}
		a.openChat(appL(), true)
		if a.err != "" {
			t.Fatalf("viewer openChat set error banner: %q", a.err)
		}
		a.openNewWorkspace()
		if a.creating {
			t.Fatal("viewer was allowed to open newWorkspaceDialog")
		}
		a.openScheduleDialog(nil)
		if a.sched.editing {
			t.Fatal("viewer was allowed to open scheduleDialog")
		}
		// 即使模拟已被提前打开的新建工作区弹窗，viewer 提交也绝不能污染全局记忆
		a.creating = true
		a.newRequest = a.request()
		a.newName = "ws"
		a.newAgent = 1
		a.newLaunch = map[string]agentLaunchPref{"claude": {Model: "claude-sonnet-5-5"}}
		tt := newTester(a.build, 1000, 640)
		tt.Frame()
		if err := tt.Click("创建工作区"); err != nil {
			t.Fatal(err)
		}
		if got := a.agentPref("claude"); got.Model != "claude-opus-5-5" {
			t.Fatalf("viewer newWorkspace submit mutated global pref to %+v", got)
		}
	})

	// 4. P2-4: 空远端能力表视为不支持，断线换代后旧 remoteInfo 不再阻断，但新代次先到达的空能力表立即生效
	t.Run("empty-remote-features-and-reconnect-reset", func(t *testing.T) {
		a, _ := requestTestApp(t, "empty-features")
		a.syncModelsHostGen()
		a.remoteInfo = &rpc.RemoteInfo{Features: []string{}}
		if a.modelsSupported() {
			t.Fatal("expected modelsSupported=false when remoteInfo.Features is explicitly empty")
		}
		a.host.detach()
		if !a.modelsSupported() {
			t.Fatal("stale pre-disconnect remoteInfo kept blocking modelsSupported after generation bump")
		}
		// 模拟再次换代后，新代次的空 remoteInfo 在首次 modelsSupported() 前就已写入：不应被误判为过期
		a.host.detach()
		a.remoteInfo = &rpc.RemoteInfo{Features: []string{}}
		if a.modelsSupported() {
			t.Fatal("fresh post-reconnect empty remoteInfo was mistakenly treated as stale")
		}
	})

	// 5. Round 2 P1-1: 同一工作区两个分栏的「+」按钮先后打开同一家 agent 绝不串提示词
	t.Run("same-workspace-two-panes-no-prompt-leak", func(t *testing.T) {
		a := previewApp(t)
		a.home = t.TempDir()
		a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog()}
		w := a.workspaces[0]
		tt := newTester(func() {
			ui.Row().Style(s.Width(900), s.Height(600), s.Padding(16), s.Gap(32)).Children(func() {
				menuButton(ui.Button("栏一").Key("pane-0"), func(m *popMenu) {
					a.addAgentMenuItems(m, w, 0, true, true, false)
				})
				menuButton(ui.Button("栏二").Key("pane-1"), func(m *popMenu) {
					a.addAgentMenuItems(m, w, 1, true, true, false)
				})
			})
		}, 900, 600)
		tt.Frame()
		// 在 pane-0 打开菜单 -> 展开 Claude -> 填入提示词 -> 点外部关闭
		if err := tt.Click("栏一"); err != nil {
			t.Fatal(err)
		}
		tt.Key(0, ui.KeyDown)
		tt.Key(0, ui.KeyRight)
		tt.Frame()
		if !tt.HasText("启动终端") {
			t.Fatal("pane-0 panel did not open")
		}
		a.launchPanel.prompt = "pane-0 abandoned prompt"
		a.markDirty()
		tt.Frame()
		tt.ClickAt(ui.Point{X: 880, Y: 580})
		tt.Frame()
		if tt.HasText("启动终端") {
			t.Fatal("pane-0 menu did not close on outside click")
		}
		// 在 pane-1 打开菜单 -> 展开 Claude -> 必须拿到全新的空提示词
		if err := tt.Click("栏二"); err != nil {
			t.Fatal(err)
		}
		tt.Key(0, ui.KeyDown)
		tt.Key(0, ui.KeyRight)
		tt.Frame()
		if !tt.HasText("启动终端") {
			t.Fatal("pane-1 panel did not open")
		}
		if a.launchPanel.prompt != "" {
			t.Fatalf("pane-1 inherited pane-0 prompt %q", a.launchPanel.prompt)
		}
	})

	// 6. Round 2 P1-2 + P2-4(alias): 焦点在模型行按 Enter 只选中模型不误触发 onLaunch，精确别名不显示重复自定义项
	t.Run("model-row-enter-no-launch-and-alias-no-custom-dup", func(t *testing.T) {
		a := &app{
			modelCatalogs: map[string]agent.ModelList{
				"claude": {
					Agent:        "claude",
					Efforts:      []string{"low", "high"},
					DefaultModel: "claude-opus-5-5",
					Models: []agent.ModelOption{
						{ID: "claude-opus-5-5", Label: "Opus 5.5", Aliases: []string{"current-opus"}, Default: true, Efforts: []string{"low", "high"}},
						{ID: "claude-sonnet-5-5", Label: "Sonnet 5.5", Efforts: []string{"low", "high"}},
					},
				},
			},
		}
		pref := agentLaunchPref{}
		launches := 0
		tt := newTester(func() {
			ui.Box().Style(s.Width(900), s.Height(600)).Children(func() {
				anchor := ui.Box().Key("anchor").Style(s.Width(120), s.Height(28))
				a.agentLaunchOverlay(anchor, agentLaunchPanelOpts{
					key:        "enter-test",
					agent:      "claude",
					pref:       &pref,
					showPrompt: true,
					onLaunch:   func(agentLaunchPref, string) { launches++ },
				})
			})
		}, 900, 600)
		tt.Frame()
		// 精确别名搜索不应出现「使用自定义模型」
		a.launchPanel.query = "current-opus"
		a.markDirty()
		tt.Frame()
		if tt.HasText("使用自定义模型「current-opus」") {
			t.Fatalf("exact alias search showed duplicate custom model row: texts=%v", tt.Texts())
		}
		// 搜 sonnet -> Tab 到模型行 -> Enter 应选中 claude-sonnet-5-5 且绝不触发 onLaunch
		a.launchPanel.query = "sonnet"
		a.markDirty()
		tt.Frame()
		if err := tt.Click("搜索 Claude 模型或输入 ID…"); err != nil {
			t.Fatal(err)
		}
		for range 8 {
			tt.Key(0, ui.KeyTab)
			tt.Frame()
			tt.Key(0, ui.KeyEnter)
			tt.Frame()
			if pref.Model == "claude-sonnet-5-5" {
				break
			}
		}
		if pref.Model != "claude-sonnet-5-5" || launches != 0 {
			t.Fatalf("model row Enter: model=%q launches=%d (want claude-sonnet-5-5, 0)", pref.Model, launches)
		}
	})

	// 7. Round 2 P2-2: 定时任务弹窗打开期间失去控制权，点击保存静默禁用且不弹错误横幅
	t.Run("schedule-lose-control-while-open-no-banner", func(t *testing.T) {
		a, f := requestTestApp(t, "sched-lose-ctrl")
		var writes atomic.Int32
		f.mu.Lock()
		f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
			if p.Method == "schedule.create" {
				writes.Add(1)
			}
			return nil, nil
		}
		f.mu.Unlock()
		takeRequestTestControl(t, a)
		a.loaded = true
		a.workspaces = []workspace{{ID: "w1", Name: "Demo", Label: "Demo"}}
		a.selected = "w1"
		a.openScheduleDialog(nil)
		a.sched.fName = "daily check"
		a.sched.fPrompt = "run tests"
		// 模拟弹窗开着期间失去控制权（切回 viewer）
		a.host.mu.Lock()
		a.host.current.Controlled = false
		a.host.mu.Unlock()
		tt := newTester(func() {
			ui.Box().Style(s.Width(1000), s.Height(640)).Children(func() { a.scheduleDialog() })
		}, 1000, 640)
		tt.Frame()
		_ = tt.Click("保存并试跑")
		tt.Frame()
		a.runPending()
		if a.err != "" || writes.Load() != 0 {
			t.Fatalf("schedule submit after losing control: err=%q writes=%d", a.err, writes.Load())
		}
	})

	// 8. Round 2 P2-1: 鼠标停在 Agent 行时按 Esc 收起右栏，鼠标不动不会在 160ms 后自动重开
	t.Run("hover-esc-stays-closed-until-pointer-moves", func(t *testing.T) {
		a := previewApp(t)
		a.home = t.TempDir()
		a.modelCatalogs = map[string]agent.ModelList{"claude": sampleClaudeCatalog()}
		w := a.workspaces[0]
		tt := newTester(func() {
			ui.Box().Style(s.Width(900), s.Height(600), s.Padding(16)).Children(func() {
				a.newTerminalButton(&w, 0)
			})
		}, 900, 600)
		tt.Frame()
		if err := tt.Click("新建终端"); err != nil {
			t.Fatal(err)
		}
		r, ok := tt.Find("Claude")
		if !ok {
			t.Fatal("missing Claude menu item bounds")
		}
		tt.MoveTo(ui.Point{X: r.X + 20, Y: r.Y + r.H/2})
		tt.Frame()
		pass(tt, menuPanelOpenDelay+30*time.Millisecond)
		tt.Frame()
		if !tt.HasText("启动终端") {
			t.Fatal("hover did not open Claude right panel")
		}
		// 保持指针停在同一行，按 Esc 收起右栏
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		if tt.HasText("启动终端") {
			t.Fatal("Esc did not close right panel while hovering")
		}
		// 指针未离开该行，等待超过 160ms 也不应自己重开
		pass(tt, menuPanelOpenDelay+50*time.Millisecond)
		tt.Frame()
		if tt.HasText("启动终端") {
			t.Fatal("right panel auto-reopened after Esc while pointer stayed still")
		}
	})

	// 9. Stage 4 P1-1: 默认模型按 catalog.DefaultModel 判定档位与快速能力（Haiku 隐藏且裁切；Grok 默认模型支持档位与快速）
	t.Run("default-model-uses-catalog-default-capabilities", func(t *testing.T) {
		a := previewApp(t)
		a.home = t.TempDir()
		haikuCat := agent.ModelList{
			Agent:        "claude",
			DefaultModel: "claude-haiku-5-5",
			Efforts:      []string{"low", "medium", "high"},
			SupportsFast: true,
			Models: []agent.ModelOption{
				{ID: "claude-opus-5-5", Label: "Opus 5.5", Efforts: []string{"low", "medium", "high"}, SupportsFast: true},
				{ID: "claude-haiku-5-5", Label: "Haiku 5.5", Default: true, Efforts: nil, SupportsFast: false},
			},
		}
		grokCat := sampleGrokCatalog()
		grokCat.DefaultModel = "gpt-5.4"
		a.modelCatalogs = map[string]agent.ModelList{
			"claude": haikuCat,
			"grok":   grokCat,
		}
		// 9a. Claude 默认 Haiku：界面不显示思考深度与快速芯片，即使残留 effort/fast 也会在启动解析时裁掉
		var claudePref agentLaunchPref
		ttHaiku := newTester(func() {
			anchor := ui.Box().Style(s.Width(40), s.Height(20))
			a.agentLaunchOverlay(anchor, agentLaunchPanelOpts{
				key:        "s4-haiku",
				agent:      "claude",
				pref:       &claudePref,
				showPrompt: true,
			})
		}, 900, 600)
		ttHaiku.Frame()
		if ttHaiku.HasText("High") || ttHaiku.HasText("快速") {
			t.Fatal("default Haiku model must not show effort or fast controls")
		}
		if m := a.resolvedPrefModel("claude", agentLaunchPref{Effort: "high", Fast: boolPtr(true)}); !m.IsZero() {
			t.Fatalf("default Haiku should drop unsupported effort/fast on launch, got %+v", m)
		}

		// 9b. Grok 默认 gpt-5.4：界面应显示档位与快速芯片，且开启快速时带出默认模型名
		var grokPref agentLaunchPref
		ttGrok := newTester(func() {
			anchor := ui.Box().Style(s.Width(40), s.Height(20))
			a.agentLaunchOverlay(anchor, agentLaunchPanelOpts{
				key:        "s4-grok",
				agent:      "grok",
				pref:       &grokPref,
				showPrompt: true,
			})
		}, 900, 600)
		ttGrok.Frame()
		if !ttGrok.HasText("High") || !ttGrok.HasText("快速") {
			t.Fatal("default Grok model should show effort and fast controls")
		}
		if m := a.resolvedPrefModel("grok", agentLaunchPref{Effort: "high", Fast: boolPtr(true)}); m.Name != "gpt-5.4" || m.Effort != "high" || m.Fast == nil || !*m.Fast {
			t.Fatalf("default Grok override resolved to %+v, want gpt-5.4 high fast", m)
		}
	})

	// 10. Stage 4 P2-1: 同连接代次内收到宣告 models.v1 的新 daemon.info 后，应解除早先 CodeUnknown 降级
	t.Run("remote-info-refresh-reenables-models", func(t *testing.T) {
		a, _ := requestTestApp(t, "remote-refresh")
		a.syncModelsHostGen()
		a.modelsUnsupported = true
		if a.modelsSupported() {
			t.Fatal("expected modelsSupported=false before updated daemon.info")
		}
		gen := a.host.snapshot().Generation
		a.remoteInfo = &rpc.RemoteInfo{Features: []string{"models.v1"}}
		a.remoteInfoGen = gen
		if !a.modelsSupported() {
			t.Fatal("expected updated daemon.info with models.v1 to clear modelsUnsupported")
		}
		if a.modelsUnsupported {
			t.Fatal("expected modelsUnsupported to be cleared after fresh daemon.info")
		}
	})

	// 11. Stage 4 Round 2 P1-1: 同代次刷新 daemon.info 恢复能力时，恢复前在途的旧 agent.models 回调必须失效且绝不 nil map panic
	t.Run("remote-refresh-invalidates-inflight-model-request", func(t *testing.T) {
		releaseClaude := make(chan struct{})
		claudeStarted := make(chan struct{})
		srvClient := startLaunchTestServer(t, func(method string, raw json.RawMessage) (any, error) {
			if method != "agent.models" {
				return nil, nil
			}
			var p struct {
				Agent string `json:"agent"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.Agent == "codex" {
				return nil, rpc.Errorf(rpc.CodeUnknown, "unknown method agent.models")
			}
			close(claudeStarted)
			<-releaseClaude
			return sampleClaudeCatalog(), nil
		})
		a, _ := requestTestApp(t, "remote-inflight")
		a.host.mu.Lock()
		a.host.current.Client = srvClient
		a.host.mu.Unlock()
		a.syncModelsHostGen()
		a.ensureAgentModels("claude", false)
		<-claudeStarted
		a.ensureAgentModels("codex", false)
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			a.runPending()
			if a.modelsUnsupported {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !a.modelsUnsupported {
			t.Fatal("expected codex CodeUnknown to set modelsUnsupported")
		}
		gen := a.host.snapshot().Generation
		a.remoteInfo = &rpc.RemoteInfo{Features: []string{"models.v1"}}
		a.remoteInfoGen = gen
		if !a.modelsSupported() {
			t.Fatal("expected fresh daemon.info with models.v1 to recover")
		}
		// 放行恢复前发出的 claude 旧请求：不能 nil map panic，也不能把旧结果写进恢复后的缓存
		close(releaseClaude)
		time.Sleep(50 * time.Millisecond)
		a.runPending()
		if len(a.modelCatalogs) != 0 {
			t.Fatalf("stale pre-recovery model callback should be dropped, got %+v", a.modelCatalogs)
		}
	})

	// 12. Grok 默认模型点选档位与快速后正确保留与解析
	t.Run("grok-default-override-and-resolve", func(t *testing.T) {
		a := previewApp(t)
		a.home = t.TempDir()
		grokCat := sampleGrokCatalog()
		grokCat.DefaultModel = "gpt-5.4"
		a.modelCatalogs = map[string]agent.ModelList{"grok": grokCat}
		var saved agentLaunchPref
		tt := newTester(func() {
			anchor := ui.Box().Style(s.Width(40), s.Height(20))
			a.agentLaunchOverlay(anchor, agentLaunchPanelOpts{
				key:        "s4-r2-grok",
				agent:      "grok",
				pref:       &saved,
				showPrompt: true,
			})
		}, 900, 600)
		tt.Frame()
		if err := tt.Click("High"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if err := tt.Click("快速"); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
		if got := a.resolvedPrefModel("grok", saved); got.Name != "gpt-5.4" || got.Effort != "high" || got.Fast == nil || !*got.Fast {
			t.Fatalf("resolved %+v, want gpt-5.4 high fast", got)
		}
	})

	// 13. Stage 4 Round 2 P2-1: FastUnknown 且主机默认开启快速模式时，桌面应保留显式 Fast=false 覆写
	t.Run("fast-unknown-preserves-explicit-fast-off", func(t *testing.T) {
		a := &app{
			modelCatalogs: map[string]agent.ModelList{
				"claude": {
					Agent:        "claude",
					DefaultModel: "claude-custom-5",
					DefaultFast:  true,
					Models: []agent.ModelOption{
						{ID: "claude-custom-5", Label: "Custom 5", Default: true, FastUnknown: true},
					},
				},
			},
		}
		got := a.resolvedPrefModel("claude", agentLaunchPref{Fast: boolPtr(false)})
		if got.Fast == nil || *got.Fast {
			t.Fatalf("expected explicit Fast=false preserved when FastUnknown, got %+v", got)
		}
	})
}

func TestPreviewAgentLaunch(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := map[bool]string{false: "light", true: "dark"}[dark]
		a := previewApp(t)
		a.modelCatalogs = map[string]agent.ModelList{
			"claude": sampleClaudeCatalog(),
			"grok":   sampleGrokCatalog(),
		}
		a.state.AgentLaunch = map[string]agentLaunchPref{
			"claude": {Model: "claude-opus-5-5", ModelLabel: "Opus 5.5", Effort: "high", Fast: boolPtr(true)},
			"grok":   {Model: "gpt-5.4", ModelLabel: "GPT-5.4", Effort: "high", Fast: boolPtr(true)},
		}
		tt := newPreviewTester(a, dark)
		if err := tt.Click("新建终端"); err != nil {
			t.Fatalf("open + menu: %v", err)
		}
		tt.Key(0, ui.KeyDown)
		tt.Key(0, ui.KeyRight)
		pass(tt, 160*time.Millisecond)
		tt.Frame()
		if err := tt.Click("Sonnet 5.5"); err != nil {
			t.Fatal(err)
		}
		settleMenu(tt)
		savePNG(t, tt, "agent-launch-menu-"+suffix+".png")

		// 空工作区磁贴带记忆摘要 + 右键打开配置浮层
		a2 := previewApp(t)
		a2.workspaces[0].Terminals = nil
		a2.selected = a2.workspaces[0].ID
		a2.modelCatalogs = map[string]agent.ModelList{
			"claude": sampleClaudeCatalog(),
			"grok":   sampleGrokCatalog(),
		}
		a2.state.AgentLaunch = map[string]agentLaunchPref{
			"claude": {Model: "claude-opus-5-5", ModelLabel: "Opus 5.5", Effort: "high", Fast: boolPtr(true)},
			"grok":   {Model: "gpt-5.4", ModelLabel: "GPT-5.4", Effort: "high", Fast: boolPtr(true)},
		}
		tt2 := newPreviewTester(a2, dark)
		if err := tt2.RightClick("启动 Claude"); err != nil {
			t.Fatalf("right-click launch tile: %v", err)
		}
		pass(tt2, 160*time.Millisecond)
		tt2.Frame()
		savePNG(t, tt2, "agent-launch-tile-"+suffix+".png")
	}
}

func TestUnifiedModelPickerInDiscussionAndLark(t *testing.T) {
	// 1. 讨论成员弹窗合并 Agent + 模型为统一的 agentModelPicker：
	//    点开级联菜单 -> 悬停展开 Claude 模型浮层 -> 选 Opus 5.5 + High（隐藏快速模式）->
	//    Esc 逐级关闭（先关模型浮层、再关菜单、不关外层成员弹窗）。
	a := previewApp(t)
	a.daemon.Agents = []string{"claude", "antigravity"}
	a.modelCatalogs = map[string]agent.ModelList{
		"claude": sampleClaudeCatalog(),
		"antigravity": {
			Agent:  "antigravity",
			Source: "cli",
			Models: []agent.ModelOption{
				{ID: "gemini-4-neon", Label: "Gemini 4 Neon", Efforts: []string{"low", "medium", "high", "xhigh"}},
				{ID: "gemini-4-carbon", Label: "Gemini 4 Carbon", Efforts: []string{"low", "medium", "high"}},
			},
			Efforts: []string{"low", "medium", "high", "xhigh"},
		},
	}
	a.disc.d = &discDetail{
		key:  "d_1",
		info: discSummary{Key: "d_1", ProjectID: a.projects[0].ID, WorkspaceID: a.workspaces[0].ID},
	}
	a.openMemberForm(a.disc.d, "")
	m := locales.In("zh-Hans")
	tt := newTester(func() { a.memberDialog() }, 920, 720)
	settle(tt)
	if err := tt.Click(m.DiscAgent()); err != nil {
		t.Fatalf("open discussion unified agent+model picker: %v", err)
	}
	settle(tt)
	// 触发按钮本身也显示 "Claude"，用菜单内唯一的 "Antigravity" 定位上方紧邻的 "Claude" 菜单项
	rAgyDisc, ok := tt.Find("Antigravity")
	if !ok {
		t.Fatalf("missing Antigravity menu item in discussion picker: %v", tt.Texts())
	}
	tt.MoveTo(ui.Point{X: rAgyDisc.X + 20, Y: rAgyDisc.Y - rAgyDisc.H/2})
	tt.Frame()
	time.Sleep(menuPanelOpenDelay + 30*time.Millisecond)
	settle(tt)
	if tt.HasText(m.LaunchFast()) {
		t.Fatalf("discussion model picker should hide fast toggle: %v", tt.Texts())
	}
	if err := tt.Click("Opus 5.5"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if err := tt.Click(m.LaunchEffortHigh()); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if a.disc.form.agent != "claude" || a.disc.form.model != "claude-opus-5-5" || a.disc.form.effort != "high" {
		t.Fatalf("discussion form agent/model/effort = %q/%q/%q, want claude/claude-opus-5-5/high", a.disc.form.agent, a.disc.form.model, a.disc.form.effort)
	}
	// 第一次 Esc 只收起右侧模型浮层，菜单与成员弹窗都保留
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if tt.HasText(m.LaunchEffortLabel()) || !tt.HasText("Antigravity") || !a.disc.form.open {
		t.Fatalf("1st Escape should close only model panel: open=%v texts=%v", a.disc.form.open, tt.Texts())
	}
	// 第二次 Esc 关闭级联菜单，外层成员弹窗仍保留
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if tt.HasText("Antigravity") || !a.disc.form.open {
		t.Fatalf("2nd Escape should close menu and keep member modal open: open=%v texts=%v", a.disc.form.open, tt.Texts())
	}

	// 2. 飞书群分身编辑器合并 Agent + 模型为统一的 larkAgentModelRow：
	//    支持三态继承默认 / Agent 默认 / 具体模型与档位，脏标记按显式操作触发。
	a2 := previewApp(t)
	a2.modelCatalogs = a.modelCatalogs
	agVal := "antigravity"
	modelMode, effortMode := 0, 0
	modelText, effortText := "", ""
	modelDirty, effortDirty := false, false
	tt2 := newTester(func() {
		ui.Column().Style(s.Width(560), s.Padding(16)).Children(func() {
			a2.larkAgentModelRow("lark-cf", []string{"claude", "antigravity"}, "antigravity", "gemini-4-neon", "xhigh", true,
				&agVal, &modelMode, &modelText, &modelDirty, &effortMode, &effortText, &effortDirty)
		})
	}, 900, 620)
	settle(tt2)
	if modelDirty || effortDirty {
		t.Fatalf("render mutated dirty flags: modelDirty=%v effortDirty=%v", modelDirty, effortDirty)
	}
	if !tt2.HasText(m.LarkInherit()) {
		t.Fatalf("lark chat picker missing inherit label: %v", tt2.Texts())
	}
	if err := tt2.Click("Antigravity"); err != nil {
		t.Fatalf("open lark unified agent+model picker: %v", err)
	}
	settle(tt2)
	// 触发按钮本身也显示 "Antigravity"，用菜单内唯一的 "Claude" 定位下方紧邻的 "Antigravity" 菜单项
	rClaudeLark, ok := tt2.Find("Claude")
	if !ok {
		t.Fatalf("missing Claude menu item in lark picker: %v", tt2.Texts())
	}
	tt2.MoveTo(ui.Point{X: rClaudeLark.X + 20, Y: rClaudeLark.Y + rClaudeLark.H + rClaudeLark.H/2})
	tt2.Frame()
	time.Sleep(menuPanelOpenDelay + 30*time.Millisecond)
	settle(tt2)
	// 选择 Carbon（不支持父级继承的 xhigh）：自动把继承中的档位切为 Agent 默认并标脏
	if err := tt2.Click("Gemini 4 Carbon"); err != nil {
		t.Fatal(err)
	}
	settle(tt2)
	if agVal != "antigravity" || modelMode != 2 || modelText != "gemini-4-carbon" || !modelDirty {
		t.Fatalf("lark carbon model state unexpected: agent=%q mode=%d text=%q dirty=%v", agVal, modelMode, modelText, modelDirty)
	}
	if effortMode != 1 || effortText != "" || !effortDirty {
		t.Fatalf("lark incompatible inherited xhigh should reset to agent default: mode=%d text=%q dirty=%v", effortMode, effortText, effortDirty)
	}
	// 点击「恢复默认」切回双继承态
	if err := tt2.Click(m.CommonResetToDefault()); err != nil {
		t.Fatal(err)
	}
	settle(tt2)
	if modelMode != 0 || effortMode != 0 || modelText != "" || effortText != "" {
		t.Fatalf("reset to default did not restore inherit state: model=(%d,%q) effort=(%d,%q)", modelMode, modelText, effortMode, effortText)
	}
}

func TestMenuPanelHoverSwitchFromOpenPanel(t *testing.T) {
	// 指针从下方已展开项的浮层（Antigravity）直接移回上方菜单项（Claude）时，
	// 不得被上一帧残留的 st.panelHovered 阻断计时器启动，应在 menuPanelSwitchDelay 后立刻切换。
	a := previewApp(t)
	a.home = t.TempDir()
	a.daemon.Agents = []string{"claude", "antigravity"}
	a.modelCatalogs = map[string]agent.ModelList{
		"claude": sampleClaudeCatalog(),
		"antigravity": {
			Agent:  "antigravity",
			Source: "cli",
			Models: []agent.ModelOption{
				{ID: "gemini-4-neon", Label: "Gemini 4 Neon", Efforts: []string{"low", "high"}},
			},
			Efforts: []string{"low", "high"},
		},
	}
	w := a.workspaces[0]
	tt := newTester(func() {
		ui.Box().Style(s.Width(900), s.Height(600), s.Padding(16)).Children(func() {
			a.newTerminalButton(&w, 0)
		})
	}, 900, 600)
	tt.Frame()
	if err := tt.Click("新建终端"); err != nil {
		t.Fatal(err)
	}
	rAgy, ok := tt.Find("Antigravity")
	if !ok {
		t.Fatal("missing Antigravity menu item")
	}
	tt.MoveTo(ui.Point{X: rAgy.X + 20, Y: rAgy.Y + rAgy.H/2})
	tt.Frame()
	pass(tt, menuPanelOpenDelay+20*time.Millisecond)
	tt.Frame()
	rNeon, ok := tt.Find("Gemini 4 Neon")
	if !ok {
		t.Fatalf("Antigravity panel did not open: %v", tt.Texts())
	}
	// 先把指针移入 Antigravity 面板内，让 st.panelHovered 置 true
	tt.MoveTo(rNeon.Center())
	tt.Frame()
	// 再直接移到排在 Antigravity 之前的 Claude 行，并停止移动
	rClaude, ok := tt.Find("Claude")
	if !ok {
		t.Fatal("missing Claude menu item")
	}
	tt.MoveTo(ui.Point{X: rClaude.X + 20, Y: rClaude.Y + rClaude.H/2})
	tt.Frame()
	pass(tt, menuPanelSwitchDelay+25*time.Millisecond)
	tt.Frame()
	if !tt.HasText("Opus 5.5") {
		t.Fatalf("panel failed to switch from Antigravity to Claude promptly: %v", tt.Texts())
	}
}

func TestRolesWindowModelPickerDoesNotDirtyMainWindow(t *testing.T) {
	a := previewApp(t)
	a.daemon.Agents = []string{"claude", "antigravity"}
	a.modelCatalogs = map[string]agent.ModelList{
		"claude": sampleClaudeCatalog(),
		"antigravity": {
			Agent:  "antigravity",
			Source: "cli",
			Models: []agent.ModelOption{
				{ID: "gemini-4-neon", Label: "Gemini 4 Neon", Efforts: []string{"low", "high"}},
			},
			Efforts: []string{"low", "high"},
		},
	}
	a.roles.loaded = true
	a.rolesWin.selectedBotID = roleDraftID
	a.roles.form = roleFormState{
		seq:     1,
		name:    "Tester",
		agent:   "claude",
		permIdx: 1,
	}
	m := locales.In("zh-Hans")
	tt := newTester(func() {
		a.reactiveOn((*appSignals).rolesSig, func() {
			ui.Column().Style(s.Width(600), s.Padding(16)).Children(func() {
				a.roleEditorBasicFields(m, &a.roles.form)
			})
		})
	}, 960, 720)
	settle(tt)

	mainRevBefore := a.sigs.ensure().Peek()
	rolesRevBefore := a.sigs.rolesSig().Peek()

	// 1. 点击模型选择器展开下拉：不触发主窗口 rev，也不重建角色窗表单
	if err := tt.Click(m.BotsAgentLabel()); err != nil {
		t.Fatalf("open roles model picker: %v", err)
	}
	settle(tt)
	if got := a.sigs.ensure().Peek(); got != mainRevBefore {
		t.Fatalf("opening roles model picker bumped main rev: %d -> %d", mainRevBefore, got)
	}
	if got := a.sigs.rolesSig().Peek(); got != rolesRevBefore {
		t.Fatalf("opening roles model picker unexpectedly bumped rolesSig: %d -> %d", rolesRevBefore, got)
	}

	// 2. 悬停展开模型浮层并选择具体模型：仅推进 rolesSig，不触发主窗口 rev
	rAgy, ok := tt.Find("Antigravity")
	if !ok {
		t.Fatalf("missing Antigravity menu item: %v", tt.Texts())
	}
	tt.MoveTo(ui.Point{X: rAgy.X + 20, Y: rAgy.Y - rAgy.H/2})
	tt.Frame()
	pass(tt, menuPanelOpenDelay+30*time.Millisecond)
	settle(tt)
	if err := tt.Click("Opus 5.5"); err != nil {
		t.Fatalf("select model in roles picker: %v", err)
	}
	settle(tt)
	if a.roles.form.model != "claude-opus-5-5" {
		t.Fatalf("roles form model = %q, want claude-opus-5-5", a.roles.form.model)
	}
	if got := a.sigs.ensure().Peek(); got != mainRevBefore {
		t.Fatalf("selecting model in roles window bumped main rev: %d -> %d", mainRevBefore, got)
	}
	rolesRevAfterModel := a.sigs.rolesSig().Peek()
	if rolesRevAfterModel <= rolesRevBefore {
		t.Fatalf("selecting model in roles window did not bump rolesSig: %d -> %d", rolesRevBefore, rolesRevAfterModel)
	}

	// 3. 直接点击另一 Agent 菜单项（走 it.Chosen -> opts.onDirty）：仅推进 rolesSig，不触发主窗口 rev
	if err := tt.Click("Antigravity"); err != nil {
		t.Fatalf("choose another agent in roles picker: %v", err)
	}
	settle(tt)
	if a.roles.form.agent != "antigravity" {
		t.Fatalf("roles form agent = %q, want antigravity", a.roles.form.agent)
	}
	if got := a.sigs.ensure().Peek(); got != mainRevBefore {
		t.Fatalf("choosing agent in roles window bumped main rev: %d -> %d", mainRevBefore, got)
	}
	if got := a.sigs.rolesSig().Peek(); got <= rolesRevAfterModel {
		t.Fatalf("choosing agent in roles window did not bump rolesSig: %d -> %d", rolesRevAfterModel, got)
	}
}
