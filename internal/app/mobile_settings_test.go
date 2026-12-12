package app

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/rpc"
)

func TestSettingsWindowMobileNavigationAndLifecycle(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	a.selected = "w1"

	// 1. 左侧全局导航栏不再有独立的「手机」磁贴
	mainTT := newPreviewTester(a, true)
	if _, ok := mainTT.Find("手机"); ok {
		t.Fatal("mobile tile should be removed from global navigation")
	}

	// 2. openMobile 直接打开设置窗口的手机页，不改变主窗口工作区选中状态
	a.openMobile()
	if !a.settingsOpen() || a.settingsRoute() != settingsRouteMobile {
		t.Fatalf("openMobile: open=%v route=%q", a.settingsOpen(), a.settingsRoute())
	}
	if a.selected != "w1" {
		t.Fatalf("openMobile changed main selection to %q", a.selected)
	}
	if !a.mobile.shown {
		t.Fatal("expected mobile.shown=true when opening mobile settings route")
	}

	tt := newTester(a.settingsWindowView, settingsWindowWidth, settingsWindowHeight)
	tt.Frame()
	if !tt.HasText("配对新手机") || !tt.HasText("已配对的手机") {
		t.Fatalf("mobile settings page missing expected cards: %v", tt.Texts())
	}

	// 3. 离开手机页应释放 shown 与二维码位图
	img, err := qrImage("posse://pair?code=test")
	if err != nil {
		t.Fatal(err)
	}
	a.mobile.qr = ui.NewBitmap(img)
	if err := tt.Click("通用"); err != nil {
		t.Fatalf("click general tab: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteGeneral {
		t.Fatalf("route = %q, want %q", a.settingsRoute(), settingsRouteGeneral)
	}
	if a.mobile.shown || a.mobile.qr != nil {
		t.Fatalf("leaving mobile route kept shown=%v qr=%v", a.mobile.shown, a.mobile.qr != nil)
	}

	// 4. 设置全局搜索可搜到 Tailscale 并跳回手机页
	a.settings.search = "Tailscale"
	a.markDirty()
	tt.Frame()
	if !tt.HasText("内置 Tailscale") {
		t.Fatalf("expected Tailscale search match, got %v", tt.Texts())
	}
	if err := tt.Click("内置 Tailscale"); err != nil {
		t.Fatalf("click Tailscale search hit: %v", err)
	}
	tt.Frame()
	if a.settingsRoute() != settingsRouteMobile || !a.mobile.shown {
		t.Fatalf("after search jump: route=%q shown=%v", a.settingsRoute(), a.mobile.shown)
	}

	// 5. 关闭设置窗口应重置 mobile.shown
	a.closeSettingsWindow()
	if a.mobile.shown {
		t.Fatal("closing settings window left mobile.shown=true")
	}
}

func TestMobileStatusChipAndPopover(t *testing.T) {
	var stopCalls atomic.Int32
	_, c := startFakeDaemon(t, map[string]rpc.Handler{
		"desk.stop": func(ctx context.Context, raw json.RawMessage) (any, error) {
			stopCalls.Add(1)
			return map[string]any{}, nil
		},
	})

	a := previewApp(t)
	a.home = ""
	a.c = c
	a.loaded = true
	a.daemon.MobileOnline = nil
	a.daemon.DeskViewer = ""

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Spacer()
				a.statusBar(nil)
			})
		})
	}, 900, 360)

	// 1. 无手机在线且无人看桌面：底栏完全隐藏
	tt.Frame()
	if _, ok := tt.Find("iPhone 16 Pro 正连着"); ok {
		t.Fatal("mobile status chip rendered while no phone is online")
	}

	// 2. 单台手机在线：显示设备名，点开浮窗再点「配对与管理…」打开设置-手机页
	a.daemon.MobileOnline = []string{"iPhone 16 Pro"}
	a.markDirty()
	tt.Frame()
	if !tt.HasText("iPhone 16 Pro") {
		t.Fatalf("expected single online phone name in status bar, got %v", tt.Texts())
	}
	if err := tt.Click("iPhone 16 Pro 正连着"); err != nil {
		t.Fatalf("click mobile status chip: %v", err)
	}
	tt.Frame()
	if !a.mobile.statusPopOpen || !tt.HasText("已连接") || !tt.HasText("配对与管理…") {
		t.Fatalf("mobile status popover did not open properly: open=%v texts=%v", a.mobile.statusPopOpen, tt.Texts())
	}
	if err := tt.Click("配对与管理…"); err != nil {
		t.Fatalf("click manage mobile: %v", err)
	}
	tt.Frame()
	if a.mobile.statusPopOpen || !a.settingsOpen() || a.settingsRoute() != settingsRouteMobile {
		t.Fatalf("manage action failed: pop=%v settingsOpen=%v route=%q", a.mobile.statusPopOpen, a.settingsOpen(), a.settingsRoute())
	}

	// 3. 多台手机在线：底栏显示台数，浮窗列出全部设备
	a.daemon.MobileOnline = []string{"iPhone 16 Pro", "iPad Pro"}
	a.markDirty()
	tt.Frame()
	if !tt.HasText("2 台手机") {
		t.Fatalf("expected multi-phone count label, got %v", tt.Texts())
	}
	if err := tt.Click("iPhone 16 Pro、iPad Pro 正连着"); err != nil {
		t.Fatalf("click multi-phone chip: %v", err)
	}
	tt.Frame()
	if !tt.HasText("iPhone 16 Pro") || !tt.HasText("iPad Pro") {
		t.Fatalf("popover missing connected phone names: %v", tt.Texts())
	}
	a.mobile.statusPopOpen = false

	// 4. 正在看桌面：底栏升级高亮文案，浮窗点「停止」触发 desk.stop
	a.daemon.DeskViewer = "iPhone 16 Pro"
	a.markDirty()
	tt.Frame()
	if !tt.HasText("iPhone 16 Pro 正在看桌面") {
		t.Fatalf("expected desk viewing chip label, got %v", tt.Texts())
	}
	if err := tt.Click("iPhone 16 Pro 正在看这台电脑的桌面"); err != nil {
		t.Fatalf("click desk viewing chip: %v", err)
	}
	tt.Frame()
	if err := tt.Click("停止"); err != nil {
		t.Fatalf("click stop desk viewing: %v", err)
	}
	tt.Frame()
	deadline := time.Now().Add(2 * time.Second)
	for stopCalls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if stopCalls.Load() != 1 {
		t.Fatalf("desk.stop calls = %d, want 1", stopCalls.Load())
	}
}

func TestRemoteMobileStatusPopoverOpensHostMobileTab(t *testing.T) {
	v, a, b := hostViewsFixture(t)
	h := remoteTestHost("remote")
	h.Name = "Office Mac"
	writeHostMenuConfig(t, a, h)
	a.loadHostMenu()
	v.activate("remote")
	b.loaded = true
	b.host.current = hostSnapshot{HostID: "remote", Client: b.c, Connected: true, Controlled: true}
	b.daemon.MobileOnline = []string{"iPhone 16 Pro"}

	tt := newTester(func() {
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Spacer()
			b.statusBar(nil)
		})
	}, 900, 360)
	tt.Frame()
	if err := tt.Click("iPhone 16 Pro 正连着"); err != nil {
		t.Fatalf("click remote mobile chip: %v", err)
	}
	tt.Frame()
	if err := tt.Click("配对与管理…"); err != nil {
		t.Fatalf("click remote manage: %v", err)
	}
	tt.Frame()
	if !a.hostDlg.open || a.hostDlg.tab != hostTabMobile || a.hostDlg.editing.ID != "remote" {
		t.Fatalf("expected remote host mobile dialog tab, got open=%v tab=%d id=%q", a.hostDlg.open, a.hostDlg.tab, a.hostDlg.editing.ID)
	}
}
