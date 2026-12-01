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

	"posse/internal/androidmedia"
	"posse/internal/androidmirror"
)

func toolbarTestView(t *testing.T, width, height int) (*app, *androidMirrorStream, *ui.Tester) {
	t.Helper()
	a := &app{}
	ctx, cancel := context.WithCancel(t.Context())
	s := testAndroidStream(a, cancel)
	s.ready, s.control, s.deviceName, s.done = true, true, "Test phone", ctx.Done()
	f := image.NewRGBA(image.Rect(0, 0, 96, 160))
	f.SetRGBA(1, 1, color.RGBA{20, 40, 80, 255})
	s.generation.Store(1)
	s.latest.Store(&androidPicture{image: f, generation: 1})
	a.androidMirror = s
	t.Cleanup(a.stopAndroidMirror)
	tt := newTester(func(c *ui.Context) {
		a.runPending()
		ui.Column(c).Fill().Children(func() { a.androidStreamView(c, a.androidMirror) })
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
			ui.Column(c).Grow(1).FillHeight().Children(func() { a.androidStreamView(c, s) })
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

func TestPreviewAndroidMirror(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render")
	}
	phone := newTester(func(c *ui.Context) {
		p := colors(c.Theme())
		ui.Column(c).Fill().Background(p.canvas).Padding(cardPad).Gap(pageGap).Children(func() {
			ui.Text(c, "09:41").FontSize(fsSmall).FontWeight(fwMedium)
			ui.Box(c).Height(tileMedium())
			ui.Text(c, "设置").FontSize(tileMedium()).FontWeight(fwMedium)
			ui.Box(c).FillWidth().Padding(cardPad).Background(p.fill).Radius(tileMedium()).Children(func() { ui.Text(c, "搜索设置").TextColor(c.Theme().TextMuted).FontSize(fsBody) })
			ui.Box(c).Height(pageGap)
			for _, row := range []struct {
				title, detail string
				icon          *ui.SVG
				color         ui.Color
			}{
				{"网络和互联网", "Wi-Fi · 测试网络", iconGlobe, p.sky},
				{"已连接的设备", "蓝牙 · USB", iconPhone, p.sage},
				{"应用", "最近打开的应用", iconFolder, p.honey},
				{"通知", "通知记录和勿扰模式", iconBell, p.sky},
				{"电池", "86%", androidPowerIcon, p.sage},
				{"显示", "亮度和屏幕超时", androidFitIcon, p.honey},
			} {
				ui.Row(c).FillWidth().Gap(cardPad).Padding(pageGap, 0).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(tileMedium(), tileMedium()).Background(row.color.Alpha(.18)).Radius(full(tileMedium())).Center().Children(func() { ui.Icon(c, row.icon).Size(iconSize, iconSize).TextColor(row.color) })
					ui.Column(c).Gap(pageGap / 2).Children(func() {
						ui.Text(c, row.title).FontSize(fsBody).FontWeight(fwMedium)
						ui.Text(c, row.detail).FontSize(fsSmall).TextColor(c.Theme().TextMuted)
					})
				})
			}
			ui.Box(c).Grow(1)
			ui.Box(c).AlignSelf(ui.Center).Size(tileLarge(), pageGap/2).Radius(rRow).Background(c.Theme().Text)
		})
	}, 300, 620)
	phone.SetScale(2)
	phone.Frame()
	a := previewApp(t)
	a.selected = "w1"
	w := a.workspace(a.selected)
	w.Path = t.TempDir()
	tt := newPreviewTester(a, false)
	a.androidDev.started = true
	a.androidDev.devices = []androidmirror.Device{
		{ID: "test-only", Name: "Pixel Test", State: "device", Transport: androidmirror.TransportUSB},
		{ID: "192.168.1.25:5555", Name: "Xiaomi 15", State: "device", Transport: androidmirror.TransportWiFi},
		{ID: "25113PN0EC", Name: "25113PN0EC", State: "unauthorized", Transport: androidmirror.TransportUSB},
	}
	ctx, cancel := context.WithCancel(t.Context())
	s := testAndroidStream(a, cancel)
	s.ready, s.control, s.deviceName, s.deviceID, s.done = true, true, "Pixel Test", "test-only", ctx.Done()
	s.boundWorkspace, s.boundTerminal = w.ID, w.Terminals[0].ID
	s.presentedFPS, s.decodedFPS = 60, 60
	s.setStatus("已发送按键")
	s.media.Store(androidmedia.New(ctx, androidmirror.Client{}, "test-only"))
	s.generation.Store(1)
	s.latest.Store(&androidPicture{image: phone.Image(), generation: 1})
	a.androidMirror = s
	t.Cleanup(a.stopAllAndroidMirrors)
	tt.Frame()
	area, ok := tt.Find("Android 真机画面")
	back, okBack := tt.Find("主屏幕")
	if !ok || !okBack || area.W == 0 || back.X < 750 || !s.drawn || len(a.cols) != 1 {
		t.Fatalf("mirror not shown in the global right dock: %+v, %+v, cols=%d", area, back, len(a.cols))
	}
	savePNG(t, tt, "android-mirror.png")
	if err := tt.Click("Android 设备待授权，请在手机上允许调试"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	pass(tt, 200*time.Millisecond)
	savePNG(t, tt, "android-devices-popover.png")
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if err := tt.Click("更多设备操作"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("安装应用…") || !tt.HasText("设备文件…") {
		t.Fatal("More menu missing device actions")
	}
	pass(tt, 250*time.Millisecond)
	savePNG(t, tt, "android-mirror-menu.png")
	tt.Key(0, ui.KeyEscape)
	tt.SetSize(1010, 405)
	tt.Frame()
	r, ok := tt.Find("主屏幕")
	if !ok {
		t.Fatal("missing toolbar in narrow split")
	}
	tt.Scroll(r.X+r.W/2, r.Y+r.H/2, 0, 500)
	pass(tt, 250*time.Millisecond)
	savePNG(t, tt, "android-mirror-short.png")
}
