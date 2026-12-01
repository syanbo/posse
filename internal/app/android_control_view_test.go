package app

import (
	"context"
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"posse/internal/androidmirror"
)

func TestAndroidLiveTouch(t *testing.T) {
	p := androidScreen{box: ui.Rect{W: 600, H: 400}, size: image.Pt(100, 200), generation: 1}
	if _, inside := p.pixel(198, 100); inside {
		t.Fatal("letterbox accepts touches")
	}
	var g androidGesture
	for _, v := range []struct {
		k    ui.InputKind
		x    float32
		want androidmirror.TouchAction
		px   int
	}{{ui.InputPointerDown, 300, androidmirror.Down, 50}, {ui.InputPointerMove, 330, androidmirror.Move, 65}, {ui.InputPointerUp, 550, androidmirror.Up, 99}} {
		got, ok := g.pointer(p, ui.InputEvent{Kind: v.k, X: v.x, Y: 200}, true)
		if !ok || got.touch != v.want || got.point.X != v.px {
			t.Fatalf("event %v = %+v", v, got)
		}
	}
	g.pointer(p, ui.InputEvent{Kind: ui.InputPointerDown, X: 300, Y: 200}, true)
	if e, ok := g.pointer(p, ui.InputEvent{Kind: ui.InputPointerUp}, false); !ok || e.touch != androidmirror.Cancel {
		t.Fatal("losing focus did not cancel touch")
	}
}

func TestAndroidScreenControls(t *testing.T) {
	for _, viewer := range []bool{false, true} {
		a := &app{}
		if viewer {
			a, _ = requestTestApp(t, localHostID)
		}
		ctx, cancel := context.WithCancel(t.Context())
		s := testAndroidStream(a, &fileDoc{}, cancel)
		s.ready, s.control, s.deviceName = true, !viewer, "Phone"
		s.bitmap = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 100, 200)))
		a.androidMirror = s
		tt := newTester(func(c *ui.Context) { ui.Column(c).Fill().Children(func() { a.androidMirrorView(c, s.doc) }) }, 520, 500)
		tt.Frame()
		tt.Frame()
		r, ok := tt.Find("Android 真机画面")
		if !ok || r.H < 100 {
			t.Fatalf("missing phone screen: %+v", r)
		}
		x, y := r.X+r.W/2, r.Y+r.H/2
		tt.Press(x, y)
		down, hasDown := s.inputs.pop()
		tt.Release(x, y)
		up, hasUp := s.inputs.pop()
		if viewer {
			if hasDown || hasUp || tt.HasText("亮屏") {
				t.Fatal("viewer can control phone")
			}
		} else {
			if !hasDown || !hasUp || down.touch != androidmirror.Down || up.touch != androidmirror.Up || down.point != image.Pt(50, 100) {
				t.Fatal("touch was not sent immediately")
			}
			if err := tt.Click("主屏幕"); err != nil {
				t.Fatal(err)
			}
			if e, ok := s.inputs.pop(); !ok || e.key != 3 {
				t.Fatal("missing home key")
			}
			// 聚焦画布直接按 ⌘V 粘贴文本到手机。
			oldClip := androidClipboardText
			androidClipboardText = func() string { return "剪贴板文本" }
			t.Cleanup(func() { androidClipboardText = oldClip })
			tt.ClickAt(x, y)
			_, _ = s.inputs.pop()
			_, _ = s.inputs.pop()
			tt.Key(ui.Cmd, ui.KeyV)
			tt.Frame()
			if e, ok := s.inputs.pop(); !ok || e.kind != androidPaste || e.text != "剪贴板文本" {
				t.Fatalf("missing Cmd+V paste: %+v", e)
			}
			// 点击底部键盘图标按需展开文字输入条并发送。
			if err := tt.Click("输入文字"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if err := tt.Click("输入要发送到手机的文字"); err != nil {
				t.Fatal(err)
			}
			tt.Type("你好")
			tt.Key(0, ui.KeyEnter)
			tt.Frame()
			if e, ok := s.inputs.pop(); !ok || e.kind != androidPaste || e.text != "你好" {
				t.Fatal("missing paste")
			}
		}
		a.viewGeneration.Add(1)
		tt.Frame()
		if ctx.Err() == nil || a.androidMirror != nil {
			t.Fatal("view switch kept old session")
		}
		cancel()
	}
}

func TestAndroidAgentGrantDisabledWhenTerminalDeleted(t *testing.T) {
	a := &app{}
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	doc := &fileDoc{fileDocument: &fileDocument{path: androidMirrorPath}, android: true, androidTerminal: "deleted-term"}
	s := testAndroidStream(a, doc, cancel)
	s.ready, s.control, s.deviceName = true, true, "Phone"
	s.bitmap = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 100, 200)))
	a.androidMirror = s
	tt := newTester(func(c *ui.Context) { ui.Column(c).Fill().Children(func() { a.androidMirrorView(c, doc) }) }, 520, 500)
	tt.Frame()
	if err := tt.Click("交给会话操作"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.agent {
		t.Fatal("granted control to a deleted terminal")
	}
	// 已授权后终端被删除时，仍允许点"我来操作"收回。
	s.agent = true
	tt.Frame()
	if err := tt.Click("我来操作"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.agent {
		t.Fatal("could not reclaim control after bound terminal was deleted")
	}
}

func TestAndroidCanvasClickReclaimsAgentControl(t *testing.T) {
	a, s := androidAgentFixture()
	s.bitmap = ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 100, 200)))
	s.deviceName = "Phone"
	s.idle = time.AfterFunc(time.Hour, func() {})
	t.Cleanup(func() { s.idle.Stop() })
	tt := newTester(func(c *ui.Context) { ui.Column(c).Fill().Children(func() { a.androidMirrorView(c, s.doc) }) }, 520, 500)
	tt.Frame()
	tt.Frame()
	r, ok := tt.Find("Android 真机画面")
	if !ok {
		t.Fatal("missing phone screen")
	}
	tt.Press(r.X+r.W/2, r.Y+r.H/2)
	if s.agent {
		t.Fatal("clicking canvas did not reclaim agent control")
	}
	first, ok1 := s.inputs.pop()
	second, ok2 := s.inputs.pop()
	if !ok1 || first.kind != androidReset || !ok2 || second.kind != androidTouch || second.touch != androidmirror.Down {
		t.Fatalf("handoff sequence = (%+v, %v), (%+v, %v)", first, ok1, second, ok2)
	}
}

func TestAndroidPinchGestureAndNearBlack(t *testing.T) {
	p := androidScreen{box: ui.Rect{W: 400, H: 400}, size: image.Pt(100, 200), generation: 1}
	var g androidGesture
	ev := g.pointerEvents(p, ui.InputEvent{Kind: ui.InputPointerDown, X: 120, Y: 100, Mods: ui.Ctrl}, true)
	if len(ev) != 2 || ev[0].pointerID != 1 || ev[1].pointerID != 2 || ev[1].point.X != 99-ev[0].point.X || ev[1].point.Y != 199-ev[0].point.Y {
		t.Fatalf("Ctrl+click did not mirror second pointer: %+v", ev)
	}
	dark := image.NewRGBA(image.Rect(0, 0, 64, 64))
	if !isNearBlackFrame(dark) {
		t.Fatal("pure black frame not detected as near-black")
	}
	bright := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for i := range bright.Pix {
		bright.Pix[i] = 200
	}
	if isNearBlackFrame(bright) {
		t.Fatal("bright frame falsely detected as near-black")
	}
}
