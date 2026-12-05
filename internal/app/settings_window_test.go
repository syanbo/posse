package app

import (
	"os"
	"testing"
	"time"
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

func TestSettingsLarkSubpageBackForwardAndCancel(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.lark.loaded = true
	a.openSettingsRoute(settingsRouteLark)
	tt := newTester(a.settingsWindowView, settingsWindowWidth, settingsWindowHeight)
	tt.Frame()

	// 1. 点击「添加机器人」进入子页
	if err := tt.Click("添加机器人"); err != nil {
		t.Fatalf("click add bot: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteLarkBot || !a.lark.editing || !tt.HasText("绑定角色") {
		t.Fatalf("after add bot: route=%q editing=%v", a.settingsRoute(), a.lark.editing)
	}

	// 2. 返回到飞书主页
	a.settingsBack()
	tt.Frame()
	if a.settingsRoute() != settingsRouteLark || a.lark.editing || !tt.HasText("添加机器人") {
		t.Fatalf("after back: route=%q editing=%v", a.settingsRoute(), a.lark.editing)
	}

	// 3. 再前进回到添加机器人子页：必须恢复表单态，不能出现顶栏面包屑配列表正文分裂
	a.settingsForward()
	tt.Frame()
	if a.settingsRoute() != settingsRouteLarkBot || !a.lark.editing || !tt.HasText("绑定角色") || tt.HasText("还没有配置飞书机器人") {
		t.Fatalf("after forward: route=%q editing=%v", a.settingsRoute(), a.lark.editing)
	}

	// 4. 再返回仍可正常回到列表页
	a.settingsBack()
	tt.Frame()
	if a.settingsRoute() != settingsRouteLark || a.lark.editing || !tt.HasText("添加机器人") {
		t.Fatalf("after second back: route=%q editing=%v", a.settingsRoute(), a.lark.editing)
	}

	// 5. 前进后点取消：退出子页并清掉临时前进记录
	a.settingsForward()
	tt.Frame()
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("click cancel: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteLark || a.lark.editing || a.settingsCanForward() {
		t.Fatalf("after cancel: route=%q editing=%v canForward=%v", a.settingsRoute(), a.lark.editing, a.settingsCanForward())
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
		a.navigateSettings(settingsRouteNotify)
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "sw-notify-"+suffix+".png")
		a.navigateSettings(settingsRouteKeys)
		a.state.Keys = map[string][]string{"toggleSidebar": {"Super+j"}}
		savePNG(t, newSettingsPreviewTesterSize(a, dark, settingsWindowWidth, settingsWindowHeight), "sw-keys-"+suffix+".png")
		a.state.Keys = nil
	}
}
