package app

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

func toolbarTestView(t *testing.T, width, height int) (*app, *androidMirrorStream, *ui.Tester) {
	t.Helper()
	a := &app{}
	ctx, cancel := context.WithCancel(t.Context())
	s := testAndroidStream(a, &fileDoc{}, cancel)
	s.ready, s.control, s.deviceName, s.done = true, true, "Test phone", ctx.Done()
	f := image.NewRGBA(image.Rect(0, 0, 96, 160))
	f.SetRGBA(1, 1, color.RGBA{20, 40, 80, 255})
	s.generation.Store(1)
	s.latest.Store(&androidPicture{image: f, generation: 1})
	a.androidMirror = s
	t.Cleanup(a.stopAndroidMirror)
	tt := newTester(func(c *ui.Context) {
		a.runPending()
		ui.Column(c).Fill().Children(func() { a.androidMirrorView(c, s.doc) })
	}, width, height)
	tt.SetScale(2)
	tt.Frame()
	return a, s, tt
}

func TestAndroidToolbarOriginalAndKeys(t *testing.T) {
	a, s, tt := toolbarTestView(t, 430, 580)
	const screen = "Android 真机画面"
	fit, ok := tt.Find(screen)
	if !ok || fit.W < 200 || fit.H < 200 {
		t.Fatalf("screen in fit mode = %+v", fit)
	}
	if err := tt.Click("按原始像素显示"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	r, ok := tt.Find(screen)
	if !ok || r.W != 48 || r.H != 80 {
		t.Fatalf("96×160 screen at 2x = %+v", r)
	}
	tt.ClickAt(r.X+r.W/2, r.Y+r.H/2)
	for i := 0; i < 2; i++ {
		e, ok := s.inputs.pop()
		if !ok || e.kind != androidTouch || e.point != image.Pt(48, 80) {
			t.Fatalf("original-size touch = %+v", e)
		}
	}
	if !s.toolbar.menuFocus || a.androidAwareWebAccel("webHardReload") != "" {
		t.Fatal("native web menu still owns Android record shortcut")
	}
	tt.Key(ui.Ctrl, ui.KeyB)
	if e, ok := s.inputs.pop(); !ok || e.kind != androidKey || e.key != 4 {
		t.Fatalf("shortcut = %+v", e)
	}
	if err := tt.Click("缩放至适应分栏"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got, _ := tt.Find(screen); got != fit {
		t.Fatalf("fit after restoring = %+v; want %+v", got, fit)
	}
}

func TestAndroidToolbarSaveDisplayedFrame(t *testing.T) {
	_, s, tt := toolbarTestView(t, 430, 580)
	dir := t.TempDir()
	oldDir := androidScreenshotDir
	androidScreenshotDir = func() string { return dir }
	t.Cleanup(func() { androidScreenshotDir = oldDir })
	if err := tt.Click("保存设备截图"); err != nil {
		t.Fatal(err)
	}
	s.latest.Store(&androidPicture{image: image.NewRGBA(image.Rect(0, 0, 1, 1)), generation: 2})
	s.generation.Store(2)
	var location string
	for deadline := time.Now().Add(2 * time.Second); ; {
		tt.Frame()
		if matches, _ := filepath.Glob(filepath.Join(dir, "Android-*.png")); len(matches) == 1 {
			location = matches[0]
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("screenshot was not saved directly")
		}
		time.Sleep(time.Millisecond)
	}
	f, err := os.Open(location)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	im, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	if im.Bounds().Size() != image.Pt(96, 160) || color.RGBAModel.Convert(im.At(1, 1)) != (color.RGBA{20, 40, 80, 255}) {
		t.Fatal("PNG does not contain the frame displayed when clicked")
	}
	// 截图保存后应弹出左下角 6 秒缩略图浮卡，并同时提供文件 URL 与 PNG 拖出数据。
	tt.Frame()
	if s.preview == nil || s.preview.path != location {
		t.Fatalf("missing saved screenshot preview card: %+v", s.preview)
	}
	drag := androidPreviewDragData(s.preview)
	if b, err := drag.Read(transfer.FileList); err != nil || len(b) == 0 {
		t.Fatalf("preview drag data missing FileList: %v", err)
	}
	if b, err := drag.Read(transfer.PNG); err != nil || len(b) == 0 {
		t.Fatalf("preview drag data missing PNG: %v", err)
	}
}

func TestAndroidToolbarShortPane(t *testing.T) {
	_, _, tt := toolbarTestView(t, 270, 245)
	screen, ok := tt.Find("Android 真机画面")
	if !ok || screen.W < 150 || screen.H < 100 {
		t.Fatalf("short-pane screen = %+v", screen)
	}
	b, ok := tt.Find("主屏幕")
	if !ok {
		t.Fatal("missing toolbar")
	}
	tt.Scroll(b.X+b.W/2, b.Y+b.H/2, 0, 800)
	tt.Frame()
	if err := tt.Click("更多设备操作"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("安装应用…") {
		t.Fatal("short-pane toolbar cannot open More after scrolling")
	}
}

func TestAndroidToolbarOnlyFocusedPaneGetsKeys(t *testing.T) {
	a, s, _ := toolbarTestView(t, 430, 580)
	var draft string
	tt := newTester(func(c *ui.Context) {
		ui.Row(c).Fill().Children(func() {
			ui.TextInput(c.Key("outside"), &draft).Label("Other session").Width(100)
			ui.Column(c).Grow(1).FillHeight().Children(func() { a.androidMirrorView(c, s.doc) })
		})
	}, 620, 580)
	tt.Frame()
	if err := tt.Click("Android 真机画面"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, ok := s.inputs.pop(); !ok {
			t.Fatal("missing test touch")
		}
	}
	tt.Key(ui.Ctrl, ui.KeyB)
	if e, ok := s.inputs.pop(); !ok || e.key != 4 || !s.toolbar.menuFocus {
		t.Fatal("Android shortcut inactive in the focused mirror")
	}
	if err := tt.Click("Other session"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Key(ui.Ctrl, ui.KeyB)
	if e, ok := s.inputs.pop(); ok || s.toolbar.menuFocus || a.androidAwareWebAccel("webHardReload") != a.accel("webHardReload") {
		t.Fatalf("inactive mirror kept shortcut: %+v", e)
	}
}

func TestAndroidToolbarOriginalPanning(t *testing.T) {
	_, s, tt := toolbarTestView(t, 430, 580)
	s.latest.Store(&androidPicture{image: image.NewRGBA(image.Rect(0, 0, 1200, 1800)), generation: 1})
	tt.Frame()
	if err := tt.Click("按原始像素显示"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	r, _ := tt.Find("Android 真机画面")
	px, py := r.X+80, r.Y+80
	sample := func() image.Point {
		tt.ClickAt(px, py)
		down, ok := s.inputs.pop()
		up, released := s.inputs.pop()
		if !ok || !released || down.point != up.point {
			t.Fatalf("touch = %+v, %+v", down, up)
		}
		return down.point
	}
	if got := sample(); got != image.Pt(160, 160) {
		t.Fatalf("touch before pan = %v", got)
	}
	tt.ScrollWith(ui.Alt, px, py, 45, 78)
	if e, ok := s.inputs.pop(); ok {
		t.Fatalf("panning sent phone input: %+v", e)
	}
	if got := sample(); got != image.Pt(250, 316) {
		t.Fatalf("touch after pan = %v", got)
	}
}
