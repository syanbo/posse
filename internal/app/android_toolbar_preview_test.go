package app

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"posse/internal/androidmedia"
	"posse/internal/androidmirror"
)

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
