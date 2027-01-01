package app

import (
	"os"
	"testing"
	"time"

	"posse/locales"
)

func TestSettingsWindowNavigationHistoryAndSearch(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.selected = "w1"
	a.openSettings()
	if !a.settingsOpen() {
		t.Fatal("expected settings window to be marked open")
	}
	if a.settingsRoute() != settingsRouteAbout {
		t.Fatalf("expected default settings route %q, got %q", settingsRouteAbout, a.settingsRoute())
	}
	if a.selected != "w1" {
		t.Fatalf("opening standalone settings changed main window selection to %q", a.selected)
	}

	tt := newTester(a.settingsWindowView, settingsWindowWidth, settingsWindowHeight)
	tt.Frame()

	// 1. 侧栏点击切换分类，并驱动 < | > 历史栈
	if err := tt.Click("外观"); err != nil {
		t.Fatalf("click appearance: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteAppearance || !a.settingsCanBack() || a.settingsCanForward() {
		t.Fatalf("after clicking appearance: route=%q back=%v fwd=%v", a.settingsRoute(), a.settingsCanBack(), a.settingsCanForward())
	}

	if err := tt.Click("终端与编辑器"); err != nil {
		t.Fatalf("click terminal: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteTerminal {
		t.Fatalf("route = %q, want %q", a.settingsRoute(), settingsRouteTerminal)
	}

	// 后退 -> 外观 -> 前进 -> 终端与编辑器
	if err := tt.Click("返回"); err != nil {
		t.Fatalf("click back: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteAppearance || !a.settingsCanForward() {
		t.Fatalf("after back: route=%q fwd=%v", a.settingsRoute(), a.settingsCanForward())
	}
	if err := tt.Click("前进"); err != nil {
		t.Fatalf("click forward: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteTerminal {
		t.Fatalf("after forward: route=%q, want %q", a.settingsRoute(), settingsRouteTerminal)
	}

	// 2. 全局搜索跨分类定位并点击跳转（中英文均可）
	a.settings.search = "privacy"
	a.markDirty()
	tt.Frame()
	if !tt.HasText("隐私屏保") {
		t.Fatalf("expected English keyword search to match 隐私屏保, got %v", tt.Texts())
	}
	if err := tt.Click("隐私屏保"); err != nil {
		t.Fatalf("click search result: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteNotify || a.settings.search != "" {
		t.Fatalf("after search jump: route=%q search=%q", a.settingsRoute(), a.settings.search)
	}

	// 3. 主题三联缩略图实时切换并写回 uiState
	a.navigateSettings(settingsRouteAppearance)
	tt.Frame()
	if err := tt.Click("深色"); err != nil {
		t.Fatalf("click dark scheme thumbnail: %v", err)
	}
	tt.Frame()
	if a.state.Theme != "dark" {
		t.Fatalf("state.Theme = %q, want dark", a.state.Theme)
	}
	if err := tt.Click("浅色"); err != nil {
		t.Fatalf("click light scheme thumbnail: %v", err)
	}
	tt.Frame()
	if a.state.Theme != "light" {
		t.Fatalf("state.Theme = %q, want light", a.state.Theme)
	}

	// 4. 顶部 Posse 服务摘要行可直达服务与更新页
	if err := tt.Click("Posse 服务"); err != nil {
		t.Fatalf("click Posse Service hero row: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteAbout || !a.viewingAbout() {
		t.Fatalf("expected about route and viewingAbout=true, got route=%q", a.settingsRoute())
	}
}

func TestSettingsWindowToggleBehavior(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.toggleSettings()
	if !a.settingsOpen() {
		t.Fatal("first toggle should open settings")
	}
	// 无系统窗口或刚失焦时再点一次，应直接收起，避免闪一下
	a.settings.blurAt = time.Now()
	a.toggleSettings()
	if a.settingsOpen() {
		t.Fatal("second toggle while foreground/just-blurred should close settings")
	}
}

func TestSettingsHasNoLarkAndBotsWindowHostsLarkApps(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.lark.loaded = true
	a.openSettingsRoute(settingsRouteGeneral)
	ttSettings := newTester(a.settingsWindowView, settingsWindowWidth, settingsWindowHeight)
	ttSettings.Frame()
	if ttSettings.HasText("飞书") {
		t.Fatal("settings window should no longer expose Feishu navigation")
	}
	a.settings.search = "飞书"
	ttSettings.Frame()
	if ttSettings.HasText("飞书应用") || ttSettings.HasText("飞书机器人") {
		t.Fatal("settings search should not include Feishu entries")
	}

	// 在 Bots 窗口「飞书」Tab 点「添加应用」进入应用引导，并支持一键切回高级表单（不含重复的个人飞书分身切页）
	a.openRolesWindowToLark("")
	ttBots := newRolesPreviewTesterSize(a, false, rolesWindowWidth, rolesWindowHeight)
	ttBots.Frame()
	if err := ttBots.Click("添加应用"); err != nil {
		t.Fatalf("click add feishu app: %v", err)
	}
	ttBots.Frame()
	if !a.lark.setup.open || !a.lark.setup.botMode {
		t.Fatalf("expected bot setup wizard open: open=%v botMode=%v", a.lark.setup.open, a.lark.setup.botMode)
	}
	if err := ttBots.Click("高级表单"); err != nil {
		t.Fatalf("click advanced form: %v", err)
	}
	ttBots.Frame()
	if !a.lark.editing || !ttBots.HasText("接待机器人") || ttBots.HasText("个人飞书分身") {
		t.Fatalf("after advanced form: editing=%v texts=%v", a.lark.editing, ttBots.Texts())
	}
	if err := ttBots.Click("取消"); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	ttBots.Frame()
	if a.lark.editing {
		t.Fatal("expected editing closed after cancel")
	}
}

func TestPreviewSettingsWindow(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, dark := range []bool{false, true} {
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		a := previewApp(t)
		a.openSettingsRoute(settingsRouteAppearance)
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "sw-appearance-"+suffix+".png")
		a.navigateSettings(settingsRouteTerminal)
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "sw-terminal-"+suffix+".png")
		a.navigateSettings(settingsRouteGeneral)
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "sw-general-"+suffix+".png")
		a.navigateSettings(settingsRouteAgent)
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "sw-agent-"+suffix+".png")
		a.navigateSettings(settingsRoutePlugins)
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "sw-plugins-"+suffix+".png")
		a.navigateSettings(settingsRouteNotify)
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "sw-notify-"+suffix+".png")
		a.navigateSettings(settingsRouteKeys)
		a.state.Keys = map[string][]string{"toggleSidebar": {"Super+j"}}
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "sw-keys-"+suffix+".png")
		a.state.Keys = nil
	}
}

func TestSettingsWindowPreservesScrollAcrossRefresh(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.openSettingsRoute(settingsRouteAbout)

	// 视口略低于正文高度，确保「Posse 服务」页可纵向滚动
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 280)
	tt.Frame()

	// 向下滚动 Posse 服务页，验证 MaxY > 0 且确实滚到了下方
	a.settings.bodyScroll.state.ScrollTo(0, 180)
	settle(tt)
	beforeY := a.settings.bodyScroll.state.Y()
	if beforeY < 40 {
		t.Fatalf("expected settings service page to scroll down, got Y=%g (MaxY=%g)", beforeY, a.settings.bodyScroll.state.MaxY())
	}

	// 模拟升级进度回调或主窗口后台事件多次触发 markDirty / markSettingsDirty
	for range 3 {
		a.markDirty()
		settle(tt)
		a.markSettingsDirty()
		settle(tt)
	}
	afterY := a.settings.bodyScroll.state.Y()
	if afterY < beforeY-2 {
		t.Fatalf("settings page jumped back toward top after refresh: before=%g after=%g", beforeY, afterY)
	}

	// 切换到其他设置分类时，新页面应从顶部开始
	a.navigateSettings(settingsRouteGeneral)
	settle(tt)
	if y := a.settings.bodyScroll.state.Y(); y != 0 {
		t.Fatalf("switching settings route should reset scroll to top, got Y=%g", y)
	}
}

func TestSettingsDefaultSessionViewInAgentPageAndSearch(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.openSettingsRoute(settingsRouteAppearance)
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 1200)
	settle(tt)

	// 1. 「外观」页不再包含默认会话视图开关
	if tt.HasText("默认会话视图") {
		t.Fatal("appearance page should no longer contain DefaultSessionView")
	}

	// 2. 全局搜索中英文关键词均可命中并跳转至 Agent 设置页
	for _, q := range []string{"默认会话", "对话", "default session view"} {
		a.navigateSettings(settingsRouteGeneral)
		a.settings.search = q
		a.markSettingsDirty()
		settle(tt)
		if !tt.HasText("默认会话视图") {
			t.Fatalf("settings search %q missed 默认会话视图: %v", q, tt.Texts())
		}
		if err := tt.Click("默认会话视图"); err != nil {
			t.Fatalf("click search result for %q: %v", q, err)
		}
		settle(tt)
		if a.settingsRoute() != settingsRouteAgent || a.settings.search != "" {
			t.Fatalf("after clicking %q hit: route=%q search=%q", q, a.settingsRoute(), a.settings.search)
		}
	}

	// 3. 在 Agent 页切换「对话」↔「终端」（含连点同一项幂等），实时写入状态并推进 cardModeSig
	beforeSig := a.sigs.cardModeSig().Peek()
	if err := tt.Click("对话"); err != nil {
		t.Fatalf("click 对话: %v", err)
	}
	settle(tt)
	if a.state.DefaultSessionView != sessionViewChat {
		t.Fatalf("DefaultSessionView = %q, want %q", a.state.DefaultSessionView, sessionViewChat)
	}
	afterChatSig := a.sigs.cardModeSig().Peek()
	if afterChatSig <= beforeSig {
		t.Fatalf("switching DefaultSessionView to chat did not bump cardModeSig: %d -> %d", beforeSig, afterChatSig)
	}

	// 连点已选中的「对话」应幂等，不重复推进 cardModeSig
	if err := tt.Click("对话"); err != nil {
		t.Fatalf("second click 对话: %v", err)
	}
	settle(tt)
	if got := a.sigs.cardModeSig().Peek(); got != afterChatSig {
		t.Fatalf("re-clicking active 对话 bumped cardModeSig: %d -> %d", afterChatSig, got)
	}

	if err := tt.Click("终端"); err != nil {
		t.Fatalf("click 终端: %v", err)
	}
	settle(tt)
	if a.state.DefaultSessionView != sessionViewTerminal {
		t.Fatalf("DefaultSessionView = %q, want %q", a.state.DefaultSessionView, sessionViewTerminal)
	}
	if got := a.sigs.cardModeSig().Peek(); got <= afterChatSig {
		t.Fatalf("switching DefaultSessionView to terminal did not bump cardModeSig: %d -> %d", afterChatSig, got)
	}
}

func TestSettingsSearchCatalogCoversAllCardsAndKeywords(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.openSettingsRoute(settingsRouteAbout)
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 1200)
	settle(tt)
	m := locales.In("zh-Hans")

	cases := []struct {
		query     string
		wantTitle string
		wantRoute string
	}{
		{"worktree", m.WorktreeDirTitle(), settingsRouteGeneral},
		{"目录", m.WorktreeDirTitle(), settingsRouteGeneral},
		{"会话与关闭行为", m.SettingsRestoreTitle(), settingsRouteGeneral},
		{"stop-slop", m.SettingsStyleTitle(), settingsRouteProfile},
		{"口吻", m.SettingsStyleTitle(), settingsRouteProfile},
		{"ghostty", m.SettingsThemeTitle(), settingsRouteAppearance},
		{"Geist", m.SettingsInterfaceTitle(), settingsRouteAppearance},
		{"粗体", m.SettingsInterfaceTitle(), settingsRouteAppearance},
		{"侧栏项目", m.SettingsWindowLayoutTitle(), settingsRouteAppearance},
		{"侧栏工作区", m.SettingsWindowLayoutTitle(), settingsRouteAppearance},
		{"单击直接打开", m.SettingsTerminalInteractionTitle(), settingsRouteTerminal},
		{"互换", m.SettingsTerminalInteractionTitle(), settingsRouteTerminal},
		{"默认会话视图", m.SettingsDefaultSessionViewLabel(), settingsRouteAgent},
		{"antigravity", m.UsageTitle(), settingsRouteAgent},
		{"quic", m.DirectCardTitle(), settingsRouteMobile},
		{"直连", m.DirectCardTitle(), settingsRouteMobile},
		{"指纹", m.DirectCardTitle(), settingsRouteMobile},
		{"时钟", m.ScreenSaverTitle(), settingsRouteNotify},
	}

	for _, tc := range cases {
		a.navigateSettings(settingsRouteAbout)
		a.settings.search = tc.query
		a.markSettingsDirty()
		settle(tt)
		if !tt.HasText(tc.wantTitle) {
			t.Fatalf("search %q missed %q; texts=%v", tc.query, tc.wantTitle, tt.Texts())
		}
		if err := tt.Click(tc.wantTitle); err != nil {
			t.Fatalf("click hit %q for query %q: %v", tc.wantTitle, tc.query, err)
		}
		settle(tt)
		if a.settingsRoute() != tc.wantRoute {
			t.Fatalf("search %q -> %q routed to %q, want %q", tc.query, tc.wantTitle, a.settingsRoute(), tc.wantRoute)
		}
	}
}
