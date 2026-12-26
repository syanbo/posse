package app

import (
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestSinglePaneTerminalTabClickRestoresFocus(t *testing.T) {
	a, w, _ := webReturnTestApp(t)
	a.activeTerm[w.ID] = "t2"

	term, err := terminal.New(terminal.Options{ReadOnly: true})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	t.Cleanup(func() { _ = term.Close() })
	a.panes[0] = &termView{id: "t2", term: term, painted: true}

	origBlur := blurWebView
	var blurred []*mygo.WebView
	blurWebView = func(wv *mygo.WebView) { blurred = append(blurred, wv) }
	t.Cleanup(func() { blurWebView = origBlur })

	tt := newTester(func() {
		a.reactive(func() {
			a.cols = []colView{{id: "p0", active: "t2", tabs: []string{"t1", "t2"}, top: true, left: true, right: true}}
			a.pane = 0
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				a.columnStrip(w, 0)
				ui.Box().Style(s.Height(20)).Focusable().Label("Outside")
				a.termPane(0, &w.Terminals[1])
			})
		})
	}, 900, 480)
	tt.Frame()

	// 先点外部可聚焦元素让终端真正失焦，再在单栏下点当前终端标签：必须通过 selectKey(..., true) 交回焦点。
	a.focusTerm = false
	if err := tt.Click("Outside"); err != nil {
		t.Fatalf("click Outside: %v", err)
	}
	tt.Frame()
	if tt.Focused("Terminal") {
		t.Fatal("Terminal should have lost focus before clicking active terminal tab")
	}
	if err := tt.Click("Codex"); err != nil {
		t.Fatalf("click Codex tab: %v", err)
	}
	tt.Frame()
	tt.Frame()
	if !tt.Focused("Terminal") {
		t.Fatal("clicking active terminal tab in single-pane mode did not restore focus to Terminal")
	}

	// 单栏下从网页标签点击终端标签切回时，也应失焦网页并把焦点交回终端。
	tt.Advance(time.Second)
	_, dWeb := a.openWebTab(w, "https://example.com", true)
	webWV := &mygo.WebView{}
	dWeb.web.view = webWV
	blurred = nil
	a.focusTerm = false
	tt.Frame()
	if err := tt.Click("Codex"); err != nil {
		t.Fatalf("click Codex tab from web tab: %v", err)
	}
	tt.Frame()
	if a.activeTerm[w.ID] != "t2" || len(blurred) != 1 || blurred[0] != webWV {
		t.Fatalf("clicking terminal tab from web tab: active=%q blurred=%d, want t2/1", a.activeTerm[w.ID], len(blurred))
	}
	tt.Frame()
	if !tt.Focused("Terminal") {
		t.Fatal("clicking terminal tab from web tab did not focus Terminal")
	}
}

func TestStatusBarAndTitlebarClickKeepTerminalFocus(t *testing.T) {
	a, w, _ := webReturnTestApp(t)
	a.activeTerm[w.ID] = "t2"
	a.loaded = true

	term, err := terminal.New(terminal.Options{ReadOnly: true})
	if err != nil {
		t.Fatalf("terminal.New: %v", err)
	}
	t.Cleanup(func() { _ = term.Close() })
	a.panes[0] = &termView{id: "t2", term: term, painted: true}

	tt := newTester(func() {
		a.cols = []colView{{id: "p0", active: "t2", tabs: []string{"t2"}, top: true, left: true, right: true}}
		a.pane = 0
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			a.columnStrip(w, 0)
			a.termPane(0, &w.Terminals[1])
			a.statusBar(w)
		})
	}, 900, 480)
	tt.Frame()
	if !tt.Focused("Terminal") {
		t.Fatal("Terminal did not receive initial focus")
	}

	// 模拟切到 iOS 模拟器后，点击顶栏空白拖拽区切回 Posse。
	tt.SetFocused(false)
	tt.SetFocused(true)
	tt.ClickAt(ui.Point{X: 700, Y: 18})
	tt.Frame()
	if !tt.Focused("Terminal") {
		t.Fatal("clicking titlebar drag area cleared Terminal focus")
	}

	// 再模拟失焦后点击底栏状态栏空白处切回 Posse。
	tt.SetFocused(false)
	tt.SetFocused(true)
	tt.ClickAt(ui.Point{X: 450, Y: 468})
	tt.Frame()
	if !tt.Focused("Terminal") {
		t.Fatal("clicking statusBar cleared Terminal focus")
	}
}

func TestPluginSurfaceCloseAndDetachRestoreMainTermFocus(t *testing.T) {
	a, w, _ := webReturnTestApp(t)
	a.activeTerm[w.ID] = "t2"
	a.panes[0] = &termView{id: "t2", painted: true}
	a.pane = 0

	// 关闭停靠设备面板时应恢复主窗口终端焦点。
	docked := &pluginSurfaceSession{pluginID: "ios", deviceID: "sim-1"}
	a.pluginDev.docked = docked
	a.focusTerm = false
	a.closePluginSurface(docked)
	if !a.focusTerm {
		t.Fatal("closing docked plugin surface did not set focusTerm")
	}

	// 拆出停靠设备面板到独立窗时，也应为主窗口预设恢复终端焦点。
	docked2 := &pluginSurfaceSession{pluginID: "ios", deviceID: "sim-2"}
	a.pluginDev.docked = docked2
	a.focusTerm = false
	a.detachPluginSurface(docked2)
	if !a.focusTerm {
		t.Fatal("detaching docked plugin surface did not set focusTerm")
	}
}
