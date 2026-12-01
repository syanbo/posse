package app

import (
	"context"
	"errors"
	"image"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/androidmirror"
)

func testAndroidStream(a *app, cancel context.CancelFunc) *androidMirrorStream {
	return &androidMirrorStream{request: a.request(), cancel: cancel, inputs: newAndroidInputs(), idle: time.AfterFunc(time.Hour, func() {})}
}

func TestAndroidGlobalDockAndMultiDeviceWindows(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	w := a.workspace(a.selected)
	w.Path = t.TempDir()
	a.androidDev.started = true
	a.androidDev.devices = []androidmirror.Device{
		{ID: "dev1", Name: "Phone One", State: "device", Transport: androidmirror.TransportUSB},
		{ID: "dev2", Name: "Phone Two", State: "device", Transport: androidmirror.TransportWiFi},
	}
	tt := newPreviewTester(a, false)
	t.Cleanup(a.stopAllAndroidMirrors)

	// 1. 首台设备默认在最右侧全局停靠栏打开，不侵入工作区文件标签与分栏树。
	a.openAndroidDevice("dev1", w.ID, w.Terminals[0].ID)
	s1 := a.androidMirror
	if s1 == nil || s1.deviceID != "dev1" || s1.boundTerminal != w.Terminals[0].ID || len(a.files[w.ID].docs) != 0 {
		t.Fatalf("first device did not open in global right dock: stream=%+v docs=%d", s1, len(a.files[w.ID].docs))
	}
	s1.ready, s1.control = true, true
	s1.latest.Store(&androidPicture{image: image.NewRGBA(image.Rect(0, 0, 30, 60))})
	tt.Frame()
	if s1.bitmap == nil || !s1.drawn || len(a.cols) != 1 {
		t.Fatalf("docked mirror did not render cleanly: bitmap=%v drawn=%v cols=%d", s1.bitmap != nil, s1.drawn, len(a.cols))
	}

	// 2. 切换工作区和切换标签时，最右侧全局停靠栏不断流、不消失。
	a.selected = "w3"
	tt.Frame()
	if a.androidMirror != s1 || !s1.drawn || s1.bitmap == nil {
		t.Fatal("switching workspace stopped or hid the global right dock")
	}

	// 3. 已停靠一台时再打开第二台设备，自动进入独立窗口槽位，两台并发。
	a.openAndroidDevice("dev2", "w3", "")
	if len(a.androidWindows) != 1 || a.androidWindows[0].stream == nil || a.androidWindows[0].stream.deviceID != "dev2" {
		t.Fatalf("second device did not open in detached window: %+v", a.androidWindows)
	}
	s2 := a.androidWindows[0].stream
	s2.ready, s2.control = true, true

	// 4. 独立窗口吸回主窗最右侧时，与原停靠设备无损互换槽位，两路均不断流。
	a.dockAndroidStream(s2)
	if a.androidMirror != s2 || s2.detached() || len(a.androidWindows) != 1 || a.androidWindows[0].stream != s1 || !s1.detached() {
		t.Fatalf("dock swap failed: docked=%v detached=%+v", a.androidMirror, a.androidWindows)
	}
	select {
	case <-s1.done:
		t.Fatal("swapping closed stream 1")
	case <-s2.done:
		t.Fatal("swapping closed stream 2")
	default:
	}

	// 5. 关闭独立窗只释放那一台，不影响停靠栏里的另一台；弹出再吸回零断流。
	a.stopAndroidStream(s1)
	if len(a.androidWindows) != 0 || a.androidMirror != s2 {
		t.Fatalf("closing detached stream affected docked stream: docked=%v wins=%d", a.androidMirror, len(a.androidWindows))
	}
	a.detachAndroidStream(s2)
	if a.androidMirror != nil || len(a.androidWindows) != 1 || a.androidWindows[0].stream != s2 || !s2.detached() {
		t.Fatal("detach did not move stream without stopping")
	}
	a.dockAndroidStream(s2)
	if a.androidMirror != s2 || len(a.androidWindows) != 0 || s2.detached() {
		t.Fatal("dock back did not restore stream without stopping")
	}
	select {
	case <-s2.done:
		t.Fatal("detach/dock canceled active stream")
	default:
	}

	// 6. 远端主机视图不能打开本机 Android 设备。
	a2, _ := columnsApp()
	a2.viewID = "remote"
	a2.openAndroidDevice("dev1", "w1", "t1")
	if a2.androidMirror != nil || len(a2.androidWindows) != 0 {
		t.Fatal("remote host opened local Android device")
	}
}

func TestAndroidMirrorRetryAndPlaceholders(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		device   string
		tracked  []androidmirror.Device
		started  bool
		wantText string
	}{
		{
			name:     "offline",
			err:      errAndroidOffline,
			wantText: "设备已离线",
		},
		{
			name:     "unauthorized",
			err:      errAndroidUnauthorized,
			wantText: "等待手机授权",
		},
		{
			name:     "disconnected",
			err:      errors.New("EOF"),
			device:   "25113PN0EC",
			started:  true,
			wantText: "25113PN0EC 已断开",
		},
		{
			name:     "live-unauthorized-override",
			err:      errors.New("EOF"),
			device:   "25113PN0EC",
			started:  true,
			tracked:  []androidmirror.Device{{ID: "25113PN0EC", Name: "25113PN0EC", State: "unauthorized", Transport: androidmirror.TransportUSB}},
			wantText: "等待手机授权",
		},
		{
			name:     "no-device",
			err:      errAndroidNoDevice,
			wantText: "未检测到 Android 设备",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{}
			a.androidDev.started = tc.started
			a.androidDev.devices = tc.tracked
			ctx, cancel := context.WithCancel(context.Background())
			s := testAndroidStream(a, cancel)
			s.deviceID, s.deviceName = tc.device, tc.device
			s.err = tc.err
			a.androidMirror = s
			t.Cleanup(a.stopAllAndroidMirrors)
			tt := newTester(func(c *ui.Context) { a.androidStreamView(c, a.androidMirror) }, 500, 350)
			tt.Frame()
			if !tt.HasText(tc.wantText) {
				t.Fatalf("missing placeholder text %q", tc.wantText)
			}
			if !tt.HasText("无线连接 / 配对…") {
				t.Fatal("missing wireless connect button in placeholder")
			}
			if err := tt.Click("重试"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			if ctx.Err() == nil || a.androidMirror == s {
				t.Fatal("retry did not replace the failed stream")
			}
		})
	}
}

func TestAndroidMirrorNewMenuCleanAndReadOnlyChip(t *testing.T) {
	// 1. 只读模式下「+」隐藏，但状态栏 Android 设备芯片可打开仅观看停靠栏。
	a, _ := requestTestApp(t, localHostID)
	a.selected = "local-w"
	a.activeTerm = make(map[string]string)
	a.workspaces = []workspace{{ID: a.selected, Path: t.TempDir()}}
	w := &a.workspaces[0]
	a.files = map[string]*filesView{w.ID: {root: w.Path, wsID: w.ID}}
	a.syncColumns(w)
	a.androidDev.started = true
	a.androidDev.devices = []androidmirror.Device{
		{ID: "25113PN0EC", Name: "25113PN0EC", State: "device", Transport: androidmirror.TransportUSB},
	}
	t.Cleanup(a.stopAllAndroidMirrors)
	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Padding(cardPad).Gap(pageGap).Children(func() {
			a.newTerminalButton(c, w, 0)
			ui.Spacer(c)
			a.androidChip(c, w)
		})
	}, 700, 420)
	tt.Frame()
	if a.request().canWrite() || a.remoteHost() {
		t.Fatal("expected local view-only workspace")
	}
	if _, ok := tt.Find("新建终端"); ok {
		t.Fatal("view-only workspace rendered the + terminal button")
	}
	if err := tt.Click("Android 设备"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("已就绪") || !tt.HasText("USB") {
		t.Fatal("device popover missing ready USB status")
	}
	if err := tt.Click("已就绪"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.androidMirror == nil || a.androidMirror.deviceID != "25113PN0EC" || a.androidMirror.control {
		t.Fatalf("view-only chip failed to open read-only dock: %+v", a.androidMirror)
	}

	// 2. 可写模式下「+」菜单不再包含「Android 真机画面」。
	a2, w2 := columnsApp()
	w2.Path = t.TempDir()
	frame(a2, w2)
	tt2 := newTester(func(c *ui.Context) {
		ui.Box(c).Fill().Padding(cardPad).Children(func() { a2.newTerminalButton(c, w2, 0) })
	}, 700, 420)
	tt2.Frame()
	if err := tt2.Click("新建终端"); err != nil {
		t.Fatal(err)
	}
	tt2.Frame()
	if tt2.HasText("Android 真机画面") {
		t.Fatal("+ menu still contains Android mirror item")
	}
}

func TestAndroidStatusBarChipAndWirelessDialog(t *testing.T) {
	a, w := columnsApp()
	w.Path = t.TempDir()
	frame(a, w)
	a.androidDev.started = true
	a.androidDev.devices = []androidmirror.Device{
		{ID: "192.168.1.9:5555", Name: "Pixel 8", State: "device", Transport: androidmirror.TransportWiFi},
		{ID: "25113PN0EC", Name: "25113PN0EC", State: "unauthorized", Transport: androidmirror.TransportUSB},
	}
	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			ui.Spacer(c)
			a.statusBar(c, w)
		})
		a.androidWirelessDialogFor(c, a.windowOwner().win)
	}, 800, 460)
	tt.Frame()
	if !tt.HasText("2 台") {
		t.Fatal("status bar chip did not show multi-device count")
	}
	if err := tt.Click("Android 设备待授权，请在手机上允许调试"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Pixel 8") || !tt.HasText("Wi-Fi") || !tt.HasText("待授权，请在手机上点按允许") {
		t.Fatal("popover did not show wireless and unauthorized device states")
	}
	if err := tt.Click("无线连接 / 配对…"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("无线连接 Android 设备") || !tt.HasText("IP 地址和端口") {
		t.Fatal("wireless dialog did not open")
	}
	if err := tt.Click("配对新设备"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("6 位配对码") {
		t.Fatal("wireless dialog did not switch to pair mode")
	}
}

func TestAndroidSessionButtonMultiDeviceBinding(t *testing.T) {
	a, w := columnsApp()
	w.Path = t.TempDir()
	w.Terminals[0].Agent = "claude"
	w.Terminals[0].Title = "会话 A"
	w.Terminals[1].Agent = "codex"
	w.Terminals[1].Title = "会话 B"
	frame(a, w)
	t.Cleanup(a.stopAllAndroidMirrors)

	cur := &w.Terminals[0]
	// 无就绪设备时不显示会话快捷手机按钮。
	a.androidDev.devices = []androidmirror.Device{
		{ID: "25113PN0EC", Name: "25113PN0EC", State: "unauthorized", Transport: androidmirror.TransportUSB},
	}
	tt := newTester(func(c *ui.Context) {
		ui.Box(c).Fill().Children(func() { a.sessionButtons(c, cur, true) })
	}, 500, 360)
	tt.Frame()
	if _, ok := tt.Find("为当前会话打开 Android 真机"); ok {
		t.Fatal("session button shown without a ready Android device")
	}

	// 单台就绪设备：一键打开最右侧停靠栏并绑定 t1。
	a.androidDev.devices = []androidmirror.Device{
		{ID: "dev1", Name: "Phone One", State: "device", Transport: androidmirror.TransportUSB},
	}
	tt.Frame()
	if err := tt.Click("为当前会话打开 Android 真机"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.androidMirror == nil || a.androidMirror.deviceID != "dev1" || a.androidMirror.boundTerminal != "t1" {
		t.Fatalf("single-device session click failed: %+v", a.androidMirror)
	}

	// 两台就绪设备：在 t2 点击弹出设备选单，选择第二台自动开独立窗口并绑定 t2，不抢占 t1 的第一台。
	a.androidDev.devices = []androidmirror.Device{
		{ID: "dev1", Name: "Phone One", State: "device", Transport: androidmirror.TransportUSB},
		{ID: "dev2", Name: "Phone Two", State: "device", Transport: androidmirror.TransportWiFi},
	}
	cur = &w.Terminals[1]
	tt.Frame()
	if err := tt.Click("为当前会话打开 Android 真机"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.HasText("Phone Two") {
		t.Fatal("multi-device session menu missing second device")
	}
	if err := tt.Click("Phone Two"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.androidMirror == nil || a.androidMirror.boundTerminal != "t1" {
		t.Fatalf("t1 lost its bound device: %+v", a.androidMirror)
	}
	if len(a.androidWindows) != 1 || a.androidWindows[0].stream.deviceID != "dev2" || a.androidWindows[0].stream.boundTerminal != "t2" {
		t.Fatalf("t2 did not bind second device in detached window: %+v", a.androidWindows)
	}

	// 远端主机模式不显示本机 Android 快捷按钮。
	a.viewID = "remote"
	tt.Frame()
	if _, ok := tt.Find("为当前会话打开 Android 真机"); ok {
		t.Fatal("remote host showed local Android session button")
	}
}

func TestAndroidHotplugLiveChooserAndSorting(t *testing.T) {
	a := &app{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := testAndroidStream(a, cancel)
	s.choosing = true
	s.choices = make(chan string, 1)
	s.devices = []androidmirror.Device{
		{ID: "usb1", Name: "Phone A", State: "device", Transport: androidmirror.TransportUSB},
		{ID: "usb2", Name: "Phone B", State: "device", Transport: androidmirror.TransportUSB},
	}
	a.androidMirror = s

	// 拔掉一台后只剩一台就绪设备，多设备选择自动落到剩余设备。
	a.applyAndroidDevices([]androidmirror.Device{
		{ID: "usb3", Name: "Phone C", State: "offline", Transport: androidmirror.TransportUSB},
		{ID: "usb2", Name: "Phone B", State: "device", Transport: androidmirror.TransportUSB},
		{ID: "usb4", Name: "Phone D", State: "unauthorized", Transport: androidmirror.TransportUSB},
	}, nil)

	if len(a.androidDev.devices) != 3 || !a.androidDev.devices[0].Ready() || !a.androidDev.devices[1].Unauthorized() || !a.androidDev.devices[2].Offline() {
		t.Fatalf("devices not sorted by ready > unauthorized > offline: %+v", a.androidDev.devices)
	}
	select {
	case picked := <-s.choices:
		if picked != "usb2" {
			t.Fatalf("picked = %q, want usb2", picked)
		}
	default:
		t.Fatal("hotplug did not auto-select the sole remaining ready device")
	}
	_ = ctx
}

func TestAndroidDetachedSurvivesViewGenerationAndPinCleanup(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	w := a.workspace(a.selected)
	w.Path = t.TempDir()
	a.androidDev.started = true
	a.androidDev.devices = []androidmirror.Device{
		{ID: "dev1", Name: "Phone One", State: "device", Transport: androidmirror.TransportUSB},
		{ID: "dev2", Name: "Phone Two", State: "device", Transport: androidmirror.TransportUSB},
	}
	t.Cleanup(a.stopAllAndroidMirrors)

	a.openAndroidDevice("dev1", w.ID, w.Terminals[0].ID)
	a.openAndroidDevice("dev2", w.ID, "")
	if len(a.androidWindows) != 1 || a.androidWindows[0].stream == nil {
		t.Fatalf("expected detached window for dev2, got %+v", a.androidWindows)
	}
	det := a.androidWindows[0].stream
	det.ready, det.control = true, true
	det.toolbar.pinChanged = true

	// 主窗口切到远端主机视图递增 viewGeneration 后，本机独立窗口仍应保持有效与可写。
	a.viewGeneration.Add(1)
	if !det.streamCurrent(a) || !det.streamCanWrite() {
		t.Fatalf("detached stream invalidated by main window viewGeneration bump")
	}

	// 关闭置顶的独立窗口应先清 pinChanged，避免误改主窗口 alwaysOnTop。
	a.stopAndroidStream(det)
	if det.toolbar.pinChanged {
		t.Fatal("closing detached stream left pinChanged set")
	}
}

func TestAndroidStopMirrorIfIdleKeepsAgentAlive(t *testing.T) {
	a := &app{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := testAndroidStream(a, cancel)
	s.deviceID = "dev1"
	s.agent = true
	a.androidMirror = s

	// Agent 已授权控制时，隐藏或最小化窗口不得停止停靠流。
	a.stopAndroidMirrorIfIdle()
	if a.androidMirror != s || ctx.Err() != nil {
		t.Fatal("stopAndroidMirrorIfIdle stopped agent-controlled stream")
	}

	// 收回控制权后应正常释放。
	s.agent = false
	a.stopAndroidMirrorIfIdle()
	if a.androidMirror != nil || ctx.Err() == nil {
		t.Fatal("stopAndroidMirrorIfIdle failed to stop idle stream")
	}
}

func TestAndroidChoosingZeroDevicesExitsCleanly(t *testing.T) {
	a := &app{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := testAndroidStream(a, cancel)
	s.choosing = true
	s.choices = make(chan string, 1)
	s.devices = []androidmirror.Device{
		{ID: "usb1", Name: "Phone A", State: "device", Transport: androidmirror.TransportUSB},
		{ID: "usb2", Name: "Phone B", State: "device", Transport: androidmirror.TransportUSB},
	}
	a.androidMirror = s
	t.Cleanup(a.stopAllAndroidMirrors)

	// 全部拔出后不应卡在旧选择列表，而应退出选择态并取消旧流。
	a.applyAndroidDevices(nil, nil)
	if ctx.Err() == nil || s.choosing || !errors.Is(s.err, errAndroidNoDevice) {
		t.Fatalf("choosing stream did not exit cleanly when all devices unplugged: ctxErr=%v choosing=%v err=%v", ctx.Err(), s.choosing, s.err)
	}
}

func TestAndroidDetachDockTriggerInvalidateRace(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	w := a.workspace(a.selected)
	w.Path = t.TempDir()
	a.androidDev.started = true
	a.androidDev.devices = []androidmirror.Device{
		{ID: "dev1", Name: "Phone One", State: "device", Transport: androidmirror.TransportUSB},
	}
	t.Cleanup(a.stopAllAndroidMirrors)

	a.openAndroidDevice("dev1", w.ID, w.Terminals[0].ID)
	s := a.androidMirror
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				s.triggerInvalidate()
				_ = s.detached()
			}
		}
	}()
	for range 20 {
		a.detachAndroidStream(s)
		a.dockAndroidStream(s)
	}
	close(stop)
	<-done
}
