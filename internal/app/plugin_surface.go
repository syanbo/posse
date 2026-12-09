package app

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/plugin"
	"posse/locales"
)

const pluginCapturePreviewDuration = 6 * time.Second

// pluginSurfaceBuffer 是窗口侧用于对接 L3 SHM 帧环的 Go 堆双缓冲适配器：
// 持住 SHM readingSlot 期间将像素拷贝到自有 Go 堆 *image.RGBA 并立即释放槽位，
// 确保传给 mygo ui.Bitmap.Update 的像素永远不指向 mmap 虚拟地址，彻底杜绝异步渲染撕裂与 munmap SIGSEGV。
type pluginSurfaceBuffer struct {
	mu      sync.Mutex
	bufs    [2]*image.RGBA
	next    int
	lastSeq uint64
}

// CopyFromSHM 从匿名共享内存帧环拷贝最新一帧到窗口自有 Go 堆缓冲，返回可直接喂给 ui.Bitmap.Update 的图像。
func (b *pluginSurfaceBuffer) CopyFromSHM(ring *plugin.SHMRing) (*image.RGBA, plugin.FrameMeta, bool, error) {
	if ring == nil {
		return nil, plugin.FrameMeta{}, false, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	slot := b.next
	img, meta, ok, err := ring.CopyLatest(b.bufs[slot], b.lastSeq)
	if err != nil || !ok {
		return nil, meta, ok, err
	}
	b.bufs[slot] = img
	b.next = (slot + 1) % len(b.bufs)
	b.lastSeq = meta.Seq
	return img, meta, true, nil
}

type pluginDeviceState struct {
	mu          sync.RWMutex
	devices     []plugin.DeviceInfo
	popOpen     bool
	refreshing  bool
	bootingID   string
	err         string
	docked      *pluginSurfaceSession
	detached    []*pluginDetachedWindow
	dockDrag    rightPanelDrag
	lastRefresh time.Time
	wireless    *pluginWirelessDialog
	tool        *pluginToolState
}

type pluginDetachedWindow struct {
	win        *mygo.Window
	shown      bool
	focused    bool
	closing    bool
	hiddenBySS bool
	sess       *pluginSurfaceSession
}

type pluginCapturePreview struct {
	path      string
	name      string
	thumb     *ui.Bitmap
	pngBytes  []byte
	isVideo   bool
	remaining time.Duration
	lastTick  time.Time
}

type surfaceGestureMode uint8

const (
	surfaceGestureSingle surfaceGestureMode = iota
	surfaceGesturePinch
	surfaceGestureTilt
)

type surfaceGestureState struct {
	down  bool
	mode  surfaceGestureMode
	last  image.Point
	size  image.Point
	box   ui.Rect
	epoch uint64
}

type pluginSurfaceSession struct {
	pluginID   string
	platform   string
	deviceID   string
	deviceName string
	stateKey   string

	mu          sync.Mutex
	sessionID   string
	conn        net.Conn
	ring        *plugin.SHMRing
	cancel      context.CancelFunc
	closed      bool
	result      plugin.SurfaceOpenResult
	loading     bool
	err         string
	status      string
	statusUntil time.Time

	buf             pluginSurfaceBuffer
	bitmap          *ui.Bitmap
	lastFrame       *image.RGBA
	frameW, frameH  int
	drawn           bool
	detachedWin     *pluginDetachedWindow
	pinned          bool
	audioOn         bool
	recording       bool
	screenRef       ui.Ref
	screenFocused   bool
	draft           string
	dropHot         bool
	dropZone        string
	gesture         surfaceGestureState
	preview         *pluginCapturePreview
	previewDragging bool
}

func (s *pluginSurfaceSession) detached() bool {
	return s != nil && s.detachedWin != nil
}

func (s *pluginSurfaceSession) invalidate(owner *app) {
	if s == nil {
		return
	}
	if s.detachedWin != nil && s.detachedWin.win != nil {
		s.detachedWin.win.Invalidate()
		return
	}
	if owner != nil && owner.win != nil {
		owner.win.Invalidate()
	}
}

func (s *pluginSurfaceSession) setStatus(msg string) {
	s.status = msg
	s.statusUntil = time.Now().Add(3 * time.Second)
}

func (s *pluginSurfaceSession) closeResources() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	cancel := s.cancel
	conn := s.conn
	ring := s.ring
	s.cancel = nil
	s.conn = nil
	s.ring = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		_ = conn.Close()
	}
	if ring != nil {
		_ = ring.Close()
	}
}

// pullFrame 仅在主线程调用，确保 CopyFromSHM 的双缓冲切换与 ui.Bitmap.Update / Paint 完全串行无竞态。
func (s *pluginSurfaceSession) pullFrame() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	ring := s.ring
	s.mu.Unlock()
	if ring == nil {
		return false
	}
	img, meta, ok, err := s.buf.CopyFromSHM(ring)
	if err != nil || !ok || img == nil {
		return false
	}
	s.lastFrame = img
	s.frameW = meta.Width
	s.frameH = meta.Height
	if s.bitmap == nil {
		s.bitmap = ui.NewBitmap(img)
	} else {
		s.bitmap.Update(img)
	}
	return true
}

func (a *app) pluginDevices() *pluginDeviceState {
	return &a.windowOwner().pluginDev
}

func (a *app) deviceDockWidth() float32 {
	owner := a.windowOwner()
	if owner.pluginDev.dockDrag.start != 0 {
		return owner.pluginDev.dockDrag.width
	}
	w := owner.state.SurfaceDockWidth
	if w <= 0 {
		w = owner.state.AndroidDockWidth
	}
	if w <= 0 {
		return deviceDockDefault()
	}
	return min(max(w, deviceDockMin()), deviceDockMax())
}

func (a *app) allPluginSurfaces() []*pluginSurfaceSession {
	owner := a.windowOwner()
	st := &owner.pluginDev
	var out []*pluginSurfaceSession
	if st.docked != nil {
		out = append(out, st.docked)
	}
	for _, slot := range st.detached {
		if slot != nil && slot.sess != nil {
			out = append(out, slot.sess)
		}
	}
	return out
}

func (a *app) findPluginSurfaceByDevice(pluginID, deviceID string) *pluginSurfaceSession {
	for _, s := range a.allPluginSurfaces() {
		if s.pluginID == pluginID && s.deviceID == deviceID {
			return s
		}
	}
	return nil
}

func (a *app) invalidatePluginDeviceWindows() {
	owner := a.windowOwner()
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.win != nil {
			slot.win.Invalidate()
		}
	}
}

// onPluginSurfaceFrame 在 plugin.subscribe 读协程中被调用，仅通知对应窗口重绘，
// 实际像素拷贝与 ui.Bitmap.Update 在主线程下一帧完成，自动合并丢帧且零竞态。
func (a *app) onPluginSurfaceFrame(sig plugin.FrameSignal) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	st.mu.RLock()
	var target *pluginSurfaceSession
	if st.docked != nil {
		st.docked.mu.Lock()
		match := st.docked.sessionID == sig.SessionID
		st.docked.mu.Unlock()
		if match {
			target = st.docked
		}
	}
	if target == nil {
		for _, slot := range st.detached {
			if slot != nil && slot.sess != nil {
				slot.sess.mu.Lock()
				match := slot.sess.sessionID == sig.SessionID
				slot.sess.mu.Unlock()
				if match {
					target = slot.sess
					break
				}
			}
		}
	}
	st.mu.RUnlock()
	if target != nil {
		target.invalidate(owner)
	}
}

// refreshPluginDevices 从本机 possed 聚合所有已启用设备插件的在线与离线设备列表。
func (a *app) refreshPluginDevices() {
	owner := a.windowOwner()
	if owner.c == nil || owner.c.Remote || !owner.hasDeviceProviderPlugin() {
		return
	}
	st := &owner.pluginDev
	if st.refreshing {
		return
	}
	st.refreshing = true
	st.err = ""
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		var res struct {
			Devices []plugin.DeviceInfo `json:"devices"`
		}
		err := c.Call(ctx, "plugin.devices", nil, &res)
		owner.runOnMain(func() {
			st.refreshing = false
			st.lastRefresh = time.Now()
			if err != nil {
				st.err = errtext.Text(err)
				return
			}
			st.err = ""
			st.devices = sortPluginDevices(res.Devices)
		})
	}()
}

func sortPluginDevices(in []plugin.DeviceInfo) []plugin.DeviceInfo {
	out := slices.Clone(in)
	slices.SortFunc(out, func(a, b plugin.DeviceInfo) int {
		if c := cmp.Compare(a.Platform, b.Platform); c != 0 {
			return c
		}
		if a.Connected != b.Connected {
			if a.Connected {
				return -1
			}
			return 1
		}
		if c := cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

func readyPluginDevices(in []plugin.DeviceInfo) []plugin.DeviceInfo {
	var out []plugin.DeviceInfo
	for _, d := range in {
		if d.Connected && d.Controllable {
			out = append(out, d)
		}
	}
	return out
}

func (a *app) bootPluginDevice(dev plugin.DeviceInfo) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if st.bootingID != "" {
		return
	}
	st.bootingID = dev.ID
	st.err = ""
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		payload, _ := json.Marshal(map[string]string{"deviceId": dev.ID})
		err := c.Call(ctx, "plugin.deviceAction", map[string]any{
			"pluginId": dev.PluginID,
			"method":   "device.boot",
			"payload":  json.RawMessage(payload),
		}, nil)
		owner.runOnMain(func() {
			st.bootingID = ""
			if err != nil {
				st.err = errtext.Text(err)
				return
			}
			owner.refreshPluginDevices()
		})
	}()
}

// openPluginSurface 打开或聚焦指定设备的 L3 画布会话，建立 plugin.surfaceOpen 流并经 SCM_RIGHTS 接收匿名 SHM FD。
func (a *app) openPluginSurface(dev plugin.DeviceInfo) {
	owner := a.windowOwner()
	if owner.c == nil || owner.c.Remote {
		return
	}
	if existing := owner.findPluginSurfaceByDevice(dev.PluginID, dev.ID); existing != nil {
		if existing.detachedWin != nil && existing.detachedWin.win != nil {
			if !owner.screenSaverBlocking() {
				existing.detachedWin.hiddenBySS = false
				existing.detachedWin.win.Show()
				existing.detachedWin.win.Focus()
			} else if !existing.detachedWin.win.IsVisible() || existing.detachedWin.win.IsMinimized() {
				existing.detachedWin.hiddenBySS = true
			}
		} else if owner.win != nil {
			owner.win.Invalidate()
		}
		return
	}

	st := &owner.pluginDev
	if st.docked != nil {
		owner.closePluginSurface(st.docked)
	}

	stateKey := dev.StateKey
	if stateKey == "" {
		stateKey = fmt.Sprintf("%s-mirror-%s", cmp.Or(dev.Platform, "device"), dev.ID)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sess := &pluginSurfaceSession{
		pluginID:   dev.PluginID,
		platform:   dev.Platform,
		deviceID:   dev.ID,
		deviceName: cmp.Or(dev.Name, dev.ID),
		stateKey:   stateKey,
		cancel:     cancel,
		loading:    true,
	}
	st.mu.Lock()
	st.docked = sess
	st.mu.Unlock()
	if owner.win != nil {
		owner.win.Invalidate()
	}

	owner.connectPluginSurface(ctx, sess)
}

func (a *app) reconnectPluginSurface(sess *pluginSurfaceSession) {
	if sess == nil {
		return
	}
	owner := a.windowOwner()
	sess.mu.Lock()
	oldCancel := sess.cancel
	oldConn := sess.conn
	oldRing := sess.ring
	sess.cancel = nil
	sess.conn = nil
	sess.ring = nil
	sess.sessionID = ""
	sess.closed = false
	sess.loading = true
	sess.err = ""
	ctx, cancel := context.WithCancel(context.Background())
	sess.cancel = cancel
	sess.mu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}
	if oldConn != nil {
		_ = oldConn.Close()
	}
	if oldRing != nil {
		_ = oldRing.Close()
	}
	sess.buf = pluginSurfaceBuffer{}
	sess.invalidate(owner)
	owner.connectPluginSurface(ctx, sess)
}

func (a *app) connectPluginSurface(ctx context.Context, sess *pluginSurfaceSession) {
	owner := a.windowOwner()
	c := owner.baseClient()
	go func() {
		openCtx, openCancel := context.WithTimeout(ctx, 25*time.Second)
		var res plugin.SurfaceOpenResult
		conn, _, err := c.Open(openCtx, "plugin.surfaceOpen", plugin.SurfaceOpenParams{
			PluginID: sess.pluginID,
			DeviceID: sess.deviceID,
		}, &res)
		openCancel()
		if err != nil {
			owner.runOnMain(func() {
				sess.mu.Lock()
				if !sess.closed {
					sess.loading = false
					sess.err = errtext.Text(err)
				}
				sess.mu.Unlock()
				sess.invalidate(owner)
			})
			return
		}
		uc, ok := conn.(*net.UnixConn)
		if !ok {
			_ = conn.Close()
			owner.runOnMain(func() {
				sess.mu.Lock()
				sess.loading = false
				sess.err = "surface stream is not a local unix socket"
				sess.mu.Unlock()
				sess.invalidate(owner)
			})
			return
		}
		// 发送 1 字节就绪确认后再接收 SCM_RIGHTS 匿名 SHM FD，避免与 JSON 行粘包。
		if _, err := uc.Write([]byte{'R'}); err != nil {
			_ = conn.Close()
			owner.runOnMain(func() {
				sess.mu.Lock()
				if !sess.closed {
					sess.loading = false
					sess.err = errtext.Text(err)
				}
				sess.mu.Unlock()
				sess.invalidate(owner)
			})
			return
		}
		_ = uc.SetReadDeadline(time.Now().Add(5 * time.Second))
		shmFile, err := plugin.RecvFD(uc, "posse-shm")
		_ = uc.SetReadDeadline(time.Time{})
		if err != nil {
			_ = conn.Close()
			owner.runOnMain(func() {
				sess.mu.Lock()
				if !sess.closed {
					sess.loading = false
					sess.err = errtext.Text(err)
				}
				sess.mu.Unlock()
				sess.invalidate(owner)
			})
			return
		}
		ring, err := plugin.OpenSHMRingFromFile(shmFile)
		if err != nil {
			_ = shmFile.Close()
			_ = conn.Close()
			owner.runOnMain(func() {
				sess.mu.Lock()
				if !sess.closed {
					sess.loading = false
					sess.err = errtext.Text(err)
				}
				sess.mu.Unlock()
				sess.invalidate(owner)
			})
			return
		}

		sess.mu.Lock()
		if sess.closed || ctx.Err() != nil {
			sess.mu.Unlock()
			_ = ring.Close()
			_ = conn.Close()
			return
		}
		sess.sessionID = res.SessionID
		sess.conn = conn
		sess.ring = ring
		sess.result = res
		sess.loading = false
		sess.err = ""
		sess.mu.Unlock()

		owner.runOnMain(func() {
			sess.invalidate(owner)
		})

		// 监听流对端断开（插件崩溃或 daemon 停止），及时在界面反馈。
		buf := make([]byte, 16)
		_, readErr := conn.Read(buf)
		if readErr != nil && ctx.Err() == nil {
			owner.runOnMain(func() {
				sess.mu.Lock()
				if !sess.closed && sess.conn == conn {
					sess.err = errtext.Text(readErr)
				}
				sess.mu.Unlock()
				sess.invalidate(owner)
			})
		}
	}()
}

func (a *app) closePluginSurface(sess *pluginSurfaceSession) {
	if sess == nil {
		return
	}
	owner := a.windowOwner()
	st := &owner.pluginDev
	st.mu.Lock()
	wasDocked := st.docked == sess
	if wasDocked {
		st.docked = nil
	}
	var detachedSlot *pluginDetachedWindow
	for _, slot := range st.detached {
		if slot != nil && slot.sess == sess {
			detachedSlot = slot
			slot.sess = nil
			break
		}
	}
	if detachedSlot != nil {
		st.detached = slices.DeleteFunc(st.detached, func(x *pluginDetachedWindow) bool { return x == detachedSlot })
	}
	st.mu.Unlock()

	sess.detachedWin = nil
	sess.closeResources()
	if detachedSlot != nil && detachedSlot.win != nil && !detachedSlot.closing {
		detachedSlot.closing = true
		detachedSlot.win.Close()
	}
	if wasDocked {
		owner.restoreMainTermFocus()
	}
	if owner.win != nil {
		owner.win.Invalidate()
	}
}

// restoreMainTermFocus 在停靠设备面板关闭或拆出后，若主窗口当前焦点格正停留在终端上，交回终端键盘焦点。
func (a *app) restoreMainTermFocus() {
	if a.screenSaverBlocking() {
		return
	}
	d := a.displayed()
	if d == nil || d.renaming != "" {
		return
	}
	w := d.workspace(d.selected)
	if w == nil || d.filesActive(w) || d.parkedPreviewFocused(w) {
		return
	}
	if d.pane >= 0 && d.pane < len(d.panes) && d.panes[d.pane] != nil {
		d.focusTerm = true
	}
}

func (a *app) closeDockedPluginSurface() {
	owner := a.windowOwner()
	if owner.pluginDev.docked != nil {
		owner.closePluginSurface(owner.pluginDev.docked)
	}
}

func (a *app) closeAllPluginSurfaces() {
	owner := a.windowOwner()
	for _, sess := range owner.allPluginSurfaces() {
		owner.closePluginSurface(sess)
	}
}

func (a *app) cancelPluginSurfacePointers() {
	owner := a.windowOwner()
	for _, s := range owner.allPluginSurfaces() {
		owner.cancelSurfaceGesture(s)
	}
}

func (a *app) cancelSurfaceGesture(s *pluginSurfaceSession) {
	if s == nil || !s.gesture.down {
		return
	}
	g := s.gesture
	s.gesture = surfaceGestureState{}
	a.sendSurfaceTouch(s, "cancel", g.last, g.size, g.mode)
}

func (a *app) detachPluginSurface(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if s == nil || s.detached() || st.docked != s {
		return
	}
	slot := &pluginDetachedWindow{shown: true, sess: s}
	st.mu.Lock()
	st.docked = nil
	st.detached = append(st.detached, slot)
	st.mu.Unlock()
	s.detachedWin = slot
	owner.restoreMainTermFocus()

	if owner.win != nil {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:                cmp.Or(s.deviceName, s.deviceID, appL().DeviceGroupTitle()),
			Width:                400,
			Height:               760,
			MinWidth:             300,
			MinHeight:            420,
			Hidden:               true,
			StateKey:             s.stateKey,
			TitleBarStyle:        mygo.TitleBarHidden,
			TrafficLightPosition: &mygo.Point{X: trafficLightX, Y: 13},
			Content:              ui.View(func(c *ui.Context) { owner.pluginDetachedView(c, slot) }),
		})
		slot.win = win
		win.OnShow(func() {
			slot.shown = true
			win.Invalidate()
		})
		win.OnRestore(func() {
			slot.shown = true
			win.Invalidate()
		})
		win.OnFocus(func() {
			slot.focused = true
			owner.refreshMenu()
		})
		win.OnBlur(func() {
			slot.focused = false
			owner.cancelSurfaceGesture(slot.sess)
			owner.refreshMenu()
		})
		win.OnHide(func() { slot.shown = false })
		win.OnMinimize(func() { slot.shown = false })
		win.OnClosed(func() {
			slot.closing = true
			slot.shown = false
			slot.hiddenBySS = false
			if slot.sess != nil {
				owner.closePluginSurface(slot.sess)
			}
		})
		if !owner.screenSaverBlocking() {
			slot.hiddenBySS = false
			win.Show()
			win.Focus()
		} else {
			slot.shown = false
			slot.hiddenBySS = true
		}
	}
	if owner.win != nil {
		owner.win.Invalidate()
	}
}

func (a *app) dockPluginSurface(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	st := &owner.pluginDev
	if s == nil || !s.detached() {
		return
	}
	slot := s.detachedWin
	prevDocked := st.docked
	if prevDocked != nil && prevDocked != s {
		st.mu.Lock()
		slot.sess = prevDocked
		prevDocked.detachedWin = slot
		s.detachedWin = nil
		st.docked = s
		st.mu.Unlock()
		if slot.win != nil {
			slot.win.SetTitle(cmp.Or(prevDocked.deviceName, prevDocked.deviceID, appL().DeviceGroupTitle()))
			slot.win.Invalidate()
		}
		if owner.win != nil {
			owner.win.Invalidate()
			if !owner.screenSaverBlocking() {
				owner.win.Show()
				owner.win.Focus()
			}
		}
		return
	}
	st.mu.Lock()
	slot.sess = nil
	s.detachedWin = nil
	st.docked = s
	st.detached = slices.DeleteFunc(st.detached, func(x *pluginDetachedWindow) bool { return x == slot })
	st.mu.Unlock()
	if slot.win != nil && !slot.closing {
		slot.closing = true
		slot.win.Close()
	}
	if owner.win != nil {
		owner.win.Invalidate()
		if !owner.screenSaverBlocking() {
			owner.win.Show()
			owner.win.Focus()
		}
	}
}

func (a *app) pluginDetachedView(c *ui.Context, slot *pluginDetachedWindow) {
	c.SetTheme(posseTheme(c.Theme().Dark))
	c.PresentMenus(a.presentMenu)
	if slot == nil || slot.sess == nil {
		return
	}
	a.pluginSurfaceView(c, slot.sess)
	a.sysMenuView(c)
	a.pluginDeviceDialogs(c)
}

// deviceAwareWebAccel 在设备画布或独立设备窗聚焦时让出 ⌘R/⌘⇧R，避免菜单快捷键抢走设备重连/录屏。
func (a *app) deviceAwareWebAccel(id string) string {
	owner := a.windowOwner()
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.focused {
			return ""
		}
	}
	if owner.pluginDev.docked != nil && owner.pluginDev.docked.screenFocused {
		return ""
	}
	return a.accel(id)
}

// pluginDeviceChip 画在底部状态栏右侧，仅在本机模式且已装启用至少一个设备插件时出现。
func (a *app) pluginDeviceChip(c *ui.Context, w *workspace) {
	if a.remoteHost() || a.remoteOffline() || !a.hasDeviceProviderPlugin() {
		return
	}
	owner := a.windowOwner()
	st := &owner.pluginDev
	if st.lastRefresh.IsZero() && !st.refreshing && owner.c != nil {
		owner.refreshPluginDevices()
	}
	t, pal, m := c.Theme(), colors(c.Theme()), L(c)
	ready := readyPluginDevices(st.devices)
	mirroring := len(owner.allPluginSurfaces()) > 0

	iconColor := t.TextMuted
	textColor := t.TextMuted
	switch {
	case st.err != "" && len(st.devices) == 0:
		iconColor = t.Danger
	case mirroring:
		iconColor = t.Accent
		textColor = t.Text
	case len(ready) == 0:
		iconColor = pal.faint
	}

	tip := m.DevicePopoverTitle()
	b := ui.Row(c.Key("device-chip")).Height(sz(24)).Padding(0, chipPad).Gap(6).Radius(rRow).AlignItems(ui.Center).
		Shrink(0).Role(ui.RoleButton).Label(tip).Tooltip(tip)
	bg := ui.Transparent
	if st.popOpen || b.Hovered() {
		bg = pal.wash
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Icon(c, iconPhone).FontSize(fsBody).TextColor(iconColor).Shrink(0)
		switch {
		case len(ready) == 1:
			ui.Text(c, cmp.Or(ready[0].Name, ready[0].ID)).FontSize(fsSmall).TextColor(textColor).SingleLine().Ellipsis("…").MaxWidth(hostChipNameMax())
		case len(ready) > 1:
			ui.Text(c, m.DeviceChipCount(len(ready))).FontSize(fsSmall).FontFeatures("tnum").TextColor(textColor).SingleLine()
		}
	})
	if b.Clicked() {
		st.popOpen = !st.popOpen
		if st.popOpen {
			owner.refreshPluginDevices()
		}
	}
	ui.Popover(c, b, &st.popOpen, func() {
		owner.pluginDevicesPopover(c, w)
	})
}

func (a *app) pluginDevicesPopover(c *ui.Context, _ *workspace) {
	t, pal, m := c.Theme(), colors(c.Theme()), L(c)
	owner := a.windowOwner()
	st := &owner.pluginDev

	ui.Column(c).Width(devicePanelWidth()).Gap(8).Padding(8, 8, 6, 8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			titleText(c, m.DevicePopoverTitle(), fsTitle).Grow(1)
			refresh := iconButtonSized(c.Key("device-refresh"), iconRefresh, m.DeviceRefresh(), compactBox(), smallIcon()).Disabled(st.refreshing)
			if refresh.Clicked() && !st.refreshing {
				owner.refreshPluginDevices()
			}
		})
		if st.err != "" && len(st.devices) == 0 {
			ui.Text(c, st.err).FontSize(fsSmall).TextColor(t.Danger).Wrap()
		} else if len(st.devices) == 0 {
			ui.Text(c, m.DeviceEmpty()).FontSize(fsSmall).TextColor(t.TextMuted).Padding(4, 2).Wrap()
		} else {
			// 按平台分组展示（Android / iOS / 其他）
			var platforms []string
			grouped := map[string][]plugin.DeviceInfo{}
			for _, d := range st.devices {
				plat := cmp.Or(d.Platform, "device")
				if _, ok := grouped[plat]; !ok {
					platforms = append(platforms, plat)
				}
				grouped[plat] = append(grouped[plat], d)
			}
			for _, plat := range platforms {
				label := strings.ToUpper(plat)
				if plat == "android" {
					label = "Android"
				} else if plat == "ios" {
					label = "iOS"
				}
				ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.TextMuted).Padding(4, 4, 2, 4)
				ui.Column(c).Gap(2).Children(func() {
					for _, d := range grouped[plat] {
						sess := owner.findPluginSurfaceByDevice(d.PluginID, d.ID)
						active := sess != nil && sess.err == ""
						row := ui.Row(c.Key("pdev-"+d.PluginID+"-"+d.ID)).FillWidth().Padding(6, 8).Gap(8).Radius(rRow).AlignItems(ui.Center).
							Role(ui.RoleButton).Label(cmp.Or(d.Name, d.ID)).Tooltip(d.ID)
						bg := ui.Transparent
						if active {
							bg = pal.tint
						} else if row.Hovered() && d.Connected {
							bg = pal.wash
						}
						row.Background(row.AnimateColor("bg", bg, hover))

						actionClicked := false
						row.Children(func() {
							dotColor := pal.faint
							switch d.State {
							case "online", "booted":
								dotColor = pal.sage
							case "unauthorized":
								dotColor = pal.honey
							}
							ui.Box(c).Size(6, 6).Radius(full(6)).Background(dotColor).Shrink(0)
							ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
								ui.Text(c, cmp.Or(d.Name, d.ID)).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Ellipsis("…")
								meta := cmp.Or(d.OSVersion, d.Kind, d.State)
								ui.Text(c, meta).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine().Ellipsis("…")
							})
							if d.State == "shutdown" && d.Platform == "ios" {
								btn := textButton(c.Key("boot-"+d.ID), m.DeviceBoot()).Disabled(st.bootingID != "")
								if btn.Clicked() {
									actionClicked = true
									owner.bootPluginDevice(d)
								}
							} else if d.Kind == "wifi" {
								if iconButtonSized(c.Key("disc-"+d.ID), iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
									actionClicked = true
									owner.disconnectWirelessDevice(d)
								}
							}
						})
						if row.Clicked() && !actionClicked && d.Connected {
							st.popOpen = false
							owner.openPluginSurface(d)
						}
					}
				})
			}
		}
		if owner.hasAndroidPlugin() {
			hline(c)
			wlRow := ui.Row(c.Key("device-wireless-open")).FillWidth().Padding(6, 8).Gap(6).Radius(rRow).AlignItems(ui.Center).
				Role(ui.RoleButton).Label(m.DeviceWirelessBtn())
			if wlRow.Hovered() {
				wlRow.Background(pal.wash)
			}
			wlRow.Children(func() {
				ui.Icon(c, iconWifi).FontSize(fsBody).TextColor(t.TextMuted).Shrink(0)
				ui.Text(c, m.DeviceWirelessBtn()).FontSize(fsSmall).TextColor(t.Text)
			})
			if wlRow.Clicked() {
				owner.openPluginWirelessDialog()
			}
		}
	})
}

// pluginSessionDeviceButton 在终端右上角会话工具条提供一键打开在线设备的入口。
func (a *app) pluginSessionDeviceButton(c *ui.Context, _ *terminalInfo) {
	if a.remoteHost() || !a.hasDeviceProviderPlugin() {
		return
	}
	owner := a.windowOwner()
	ready := readyPluginDevices(owner.pluginDev.devices)
	if len(ready) == 0 {
		return
	}
	t := c.Theme()
	b := quietIconButton(c.Key("session-device"), iconPhone, L(c).DeviceGroupTitle(), buttonBox(), iconSize)
	if len(owner.allPluginSurfaces()) > 0 {
		b.Background(colors(t).tint)
	}
	if len(ready) == 1 {
		if b.Clicked() {
			owner.openPluginSurface(ready[0])
		}
		return
	}
	menuButton(c, b, func(pm *popMenu) {
		for _, d := range ready {
			glyph := iconPhone
			if d.Kind == "wifi" {
				glyph = iconWifi
			}
			checked := owner.findPluginSurfaceByDevice(d.PluginID, d.ID) != nil
			if pm.Item(cmp.Or(d.Name, d.ID)).Icon(glyph).Checked(checked).Chosen() {
				owner.openPluginSurface(d)
			}
		}
	})
}

// pluginSurfaceDock 是贴在主窗口最右侧的通用设备停靠栏，跨工作区/页面切屏不断流。
func (a *app) pluginSurfaceDock(c *ui.Context) {
	owner := a.windowOwner()
	s := owner.pluginDev.docked
	if s == nil || a.remoteHost() {
		return
	}
	width := owner.deviceDockWidth()
	ui.Row(c.Key("device-dock")).Width(width).Shrink(0).FillHeight().AlignItems(ui.Stretch).Children(func() {
		vline(c)
		ui.Column(c).Grow(1).MinWidth(0).FillHeight().Background(colors(c.Theme()).canvas).Children(func() {
			owner.pluginSurfaceView(c, s)
		})
	})
}

func (a *app) pluginSurfaceGrip(c *ui.Context) {
	owner := a.windowOwner()
	if owner.pluginDev.docked == nil || a.remoteHost() {
		owner.pluginDev.dockDrag = rightPanelDrag{}
		return
	}
	width := owner.deviceDockWidth()
	drag := &owner.pluginDev.dockDrag
	grip := ui.Box(c.Key("device-dock-grip")).Absolute().Top(0).Bottom(0).Right(width - splitGripWidth/2).
		Width(splitGripWidth).Cursor(ui.CursorResizeEW).KeepFocus()
	grip.HandleInput(func(ev ui.InputEvent) bool {
		if ev.Button != 0 {
			return false
		}
		switch ev.Kind {
		case ui.InputPointerDown:
			*drag = rightPanelDrag{start: width, width: width, grabX: ev.X}
		case ui.InputPointerMove, ui.InputPointerUp:
			if drag.start == 0 {
				return false
			}
			w := min(max(drag.start-(ev.X-drag.grabX), deviceDockMin()), deviceDockMax())
			drag.width = w
			if ev.Kind == ui.InputPointerUp {
				owner.state.SurfaceDockWidth = w
				owner.saveState()
				*drag = rightPanelDrag{}
			}
		default:
			return false
		}
		return true
	})
}

func (a *app) pluginSurfaceView(c *ui.Context, s *pluginSurfaceSession) {
	owner := a.windowOwner()
	m := L(c)
	t := c.Theme()
	pal := colors(t)
	s.drawn = true
	s.pullFrame()

	s.mu.Lock()
	loading := s.loading
	errText := s.err
	res := s.result
	sid := s.sessionID
	s.mu.Unlock()

	ui.Column(c).Grow(1).FillWidth().MinHeight(0).Children(func() {
		leftPad := float32(pageGap)
		if s.detached() && c.TitleBar().Left > 0 {
			leftPad = c.TitleBar().Left + titleGap
		}
		// 顶栏
		ui.Row(c).Shrink(0).FillWidth().Height(titleHeight(c)).Padding(0, iconBarPad(), 0, leftPad).Gap(6).AlignItems(ui.Center).
			Background(pal.band).DragWindow().Children(func() {
			ui.Icon(c, iconPhone).FontSize(fsBody).TextColor(t.TextMuted).Shrink(0)
			ui.Text(c, cmp.Or(s.deviceName, s.deviceID, m.DeviceGroupTitle())).FontSize(fsBody).FontWeight(fwMedium).SingleLine().Ellipsis("…").Shrink(1).MinWidth(0)
			if res.DisplayBadge != "" {
				ui.Box(c).Padding(2, 6).Radius(rSmall).Background(pal.fill).Shrink(0).Children(func() {
					ui.Text(c, res.DisplayBadge).FontSize(fsSmall).TextColor(t.TextMuted).SingleLine()
				})
			}
			ui.Box(c).Grow(1).MinWidth(0)
			if s.detached() {
				pin := iconButtonSized(c.Key("dev-pin"), iconPin, m.DevicePin(), compactBox(), smallIcon())
				if s.pinned {
					pin.Background(pal.tint)
				}
				if pin.Clicked() && s.detachedWin != nil && s.detachedWin.win != nil {
					s.pinned = !s.pinned
					s.detachedWin.win.SetAlwaysOnTop(s.pinned)
				}
				if iconButtonSized(c.Key("dev-dock"), iconPanelRight, m.DeviceDock(), compactBox(), smallIcon()).Clicked() {
					owner.dockPluginSurface(s)
				}
			} else {
				if iconButtonSized(c.Key("dev-detach"), iconOpen, m.DeviceDetach(), compactBox(), smallIcon()).Clicked() {
					owner.detachPluginSurface(s)
				}
				if iconButtonSized(c.Key("dev-close"), iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
					owner.closePluginSurface(s)
				}
			}
		})
		hline(c)

		// 中央画布区
		ui.Box(c).Grow(1).FillWidth().MinHeight(0).Background(pal.canvas).Children(func() {
			switch {
			case errText != "":
				ui.Column(c).Fill().Center().Padding(cardPad).Gap(pageGap).Children(func() {
					ui.Icon(c, iconPhone).FontSize(tileMedium()).TextColor(t.TextMuted)
					ui.Text(c, errText).FontSize(fsSmall).TextColor(t.Danger).Wrap()
					if textButton(c.Key("dev-retry"), m.CommonRetry()).Clicked() {
						owner.reconnectPluginSurface(s)
					}
				})
			case loading || s.bitmap == nil:
				ui.Column(c).Fill().Center().Gap(8).Children(func() {
					ui.Text(c, m.DeviceConnecting()).FontSize(fsBody).TextColor(t.TextMuted)
				})
				if !loading && sid != "" {
					c.After(80 * time.Millisecond)
				}
			default:
				owner.drawPluginSurfaceCanvas(c, s, res)
			}

			if s.status != "" && time.Now().Before(s.statusUntil) {
				floating(c, ui.Box(c).Absolute().Top(8).Left(pageGap).Padding(4, 8)).Children(func() {
					ui.Text(c, s.status).FontSize(fsSmall).TextColor(t.Text).SingleLine()
				})
				c.After(250 * time.Millisecond)
			}
			owner.drawPluginCapturePreview(c, s)
		})

		// 底部审批条
		owner.pluginApprovalBar(c, s.pluginID, s.deviceID)

		// 底部工具条与快捷文本输入
		if errText == "" && !loading && sid != "" {
			hline(c)
			owner.drawPluginSurfaceToolbar(c, s, res)
		}
	})
}

func surfacePixel(box ui.Rect, size image.Point, x, y float32) (image.Point, bool) {
	if size.X <= 0 || size.Y <= 0 || box.W <= 0 || box.H <= 0 {
		return image.Point{}, false
	}
	w, h := float32(size.X), float32(size.Y)
	scale := min(box.W/w, box.H/h)
	dx, dy := (x-(box.W-w*scale)/2)/scale, (y-(box.H-h*scale)/2)/scale
	inside := dx >= 0 && dy >= 0 && dx < w && dy < h
	return image.Pt(max(0, min(int(dx), size.X-1)), max(0, min(int(dy), size.Y-1))), inside
}

func mirrorSurfacePoint(pt, size image.Point, mode surfaceGestureMode) image.Point {
	switch mode {
	case surfaceGesturePinch:
		return image.Pt(max(0, min(size.X-1, size.X-1-pt.X)), max(0, min(size.Y-1, size.Y-1-pt.Y)))
	case surfaceGestureTilt:
		return image.Pt(pt.X, max(0, min(size.Y-1, size.Y-1-pt.Y)))
	default:
		return pt
	}
}

func (a *app) drawPluginSurfaceCanvas(c *ui.Context, s *pluginSurfaceSession, res plugin.SurfaceOpenResult) {
	owner := a.windowOwner()
	pal := colors(c.Theme())
	screen := ui.Box(c.Key("dev-screen-" + s.deviceID)).Fill().Ref(&s.screenRef).Focusable()
	if res.Drop.Enabled {
		dropOpts := transfer.DropOptions{
			Formats:    []transfer.Format{transfer.FileList, transfer.URIList},
			Operations: transfer.Copy,
		}
		_, s.dropHot = ui.DataDragOver(screen, dropOpts)
		if drop, ok := ui.DropData(screen, dropOpts); ok {
			s.dropHot = false
			if paths, err := drop.Data.Files(); err == nil && len(paths) > 0 {
				zone := ""
				if res.Drop.DualZones {
					zone = cmp.Or(s.dropZone, "bottom")
				}
				owner.sendSurfaceInput(s, plugin.SurfaceInput{
					Kind:     "drop",
					Paths:    paths,
					DropZone: zone,
				})
			}
		}
	}

	screen.Children(func() {
		ui.Image(c, s.bitmap).Fill().Fit(ui.Contain)
		if s.dropHot && res.Drop.Enabled {
			ui.Column(c).Absolute().Fill().Background(pal.scrim).Center().Gap(8).Children(func() {
				if res.Drop.DualZones {
					ui.Text(c, cmp.Or(res.Drop.TopZoneLabel, "Photos")+" / "+cmp.Or(res.Drop.BottomZoneLabel, "Downloads")).FontSize(fsBody).TextColor(white)
				}
			})
		}
	})

	box := s.screenRef.Bounds(c)
	s.screenFocused = s.screenRef.Focused(c)
	size := image.Pt(s.frameW, s.frameH)
	if size.X <= 0 || size.Y <= 0 {
		size = image.Pt(res.Width, res.Height)
	}

	// 处理画布快捷键
	if s.screenFocused {
		switch {
		case owner.pressed(c, "deviceBack"):
			owner.invokeSurfaceAction(s, "back")
		case owner.pressed(c, "deviceHome"):
			owner.invokeSurfaceAction(s, "home")
		case owner.pressed(c, "deviceRecent"):
			owner.invokeSurfaceAction(s, "recent")
		case owner.pressed(c, "deviceCapture"):
			owner.invokeSurfaceAction(s, "screenshot")
		case owner.pressed(c, "deviceReconnect"):
			owner.reconnectPluginSurface(s)
		}
	}

	screen.HandleInput(func(ev ui.InputEvent) bool {
		switch ev.Kind {
		case ui.InputPointerDown:
			if ev.Button != 0 && !(ev.Button == 1 && ev.Mods&ui.Ctrl != 0) {
				return false
			}
			pt, inside := surfacePixel(box, size, ev.X, ev.Y)
			if !inside {
				return false
			}
			s.screenRef.Focus()
			owner.reclaimPluginDevice(s.pluginID, s.deviceID)
			mode := surfaceGestureSingle
			if ev.Mods&ui.Ctrl != 0 && res.SupportsPinch {
				mode = surfaceGesturePinch
			} else if ev.Mods&ui.Shift != 0 && res.SupportsTilt {
				mode = surfaceGestureTilt
			}
			s.gesture = surfaceGestureState{down: true, mode: mode, last: pt, size: size, box: box}
			owner.sendSurfaceTouch(s, "down", pt, size, mode)
			return true
		case ui.InputPointerMove:
			if !s.gesture.down {
				return false
			}
			pt, _ := surfacePixel(s.gesture.box, s.gesture.size, ev.X, ev.Y)
			s.gesture.last = pt
			owner.sendSurfaceTouch(s, "move", pt, s.gesture.size, s.gesture.mode)
			return true
		case ui.InputPointerUp:
			if !s.gesture.down {
				return false
			}
			pt, _ := surfacePixel(s.gesture.box, s.gesture.size, ev.X, ev.Y)
			mode := s.gesture.mode
			szPt := s.gesture.size
			s.gesture = surfaceGestureState{}
			owner.sendSurfaceTouch(s, "up", pt, szPt, mode)
			return true
		case ui.InputScroll:
			if ev.Momentum {
				return true
			}
			pt, inside := surfacePixel(box, size, ev.X, ev.Y)
			if !inside {
				pt = image.Pt(size.X/2, size.Y/2)
			}
			owner.sendSurfaceInput(s, plugin.SurfaceInput{
				Kind:     "scroll",
				X:        pt.X,
				Y:        pt.Y,
				Width:    size.X,
				Height:   size.Y,
				DeltaX:   float64(ev.DX),
				DeltaY:   float64(ev.DY),
				Precise:  ev.Precise,
				Momentum: ev.Momentum,
			})
			return true
		case ui.InputKeyDown:
			if keyName := surfaceKeyName(ev.Key); keyName != "" {
				owner.sendSurfaceInput(s, plugin.SurfaceInput{
					Kind: "key",
					Key:  keyName,
					Mods: uint32(ev.Mods),
				})
				return true
			}
		}
		return false
	})
}

func surfaceKeyName(k ui.Key) string {
	switch k {
	case ui.KeyEnter:
		return "enter"
	case ui.KeyEscape:
		return "escape"
	case ui.KeyBackspace:
		return "backspace"
	case ui.KeyDelete:
		return "delete"
	case ui.KeyTab:
		return "tab"
	case ui.KeyUp:
		return "up"
	case ui.KeyDown:
		return "down"
	case ui.KeyLeft:
		return "left"
	case ui.KeyRight:
		return "right"
	case ui.KeySpace:
		return "space"
	default:
		return ""
	}
}

func (a *app) drawPluginSurfaceToolbar(c *ui.Context, s *pluginSurfaceSession, res plugin.SurfaceOpenResult) {
	owner := a.windowOwner()
	m := L(c)
	pal := colors(c.Theme())

	var primary, overflow []plugin.ToolbarItem
	for _, it := range res.Toolbar {
		if it.Group == "overflow" {
			overflow = append(overflow, it)
		} else {
			primary = append(primary, it)
		}
	}

	ui.Column(c).Shrink(0).FillWidth().Background(pal.band).Padding(6, 8).Gap(6).Children(func() {
		ui.Row(c).FillWidth().Gap(4).AlignItems(ui.Center).Children(func() {
			for _, it := range primary {
				glyph := surfaceToolbarIcon(s, it)
				label := surfaceToolbarLabel(m, it)
				btn := iconButtonSized(c.Key("tb-"+it.ID), glyph, label, compactBox(), smallIcon()).Disabled(it.Disabled)
				active := it.Active || (it.ID == "audio" && s.audioOn) || (it.ID == "record" && s.recording)
				if active {
					btn.Background(pal.tint)
				}
				if btn.Clicked() {
					owner.invokeSurfaceAction(s, it.ID)
				}
			}
			ui.Box(c).Grow(1).MinWidth(0)
			if len(overflow) > 0 {
				more := iconButtonSized(c.Key("tb-more"), iconMore, m.DiscMore(), compactBox(), smallIcon())
				menuButton(c, more, func(pm *popMenu) {
					for _, it := range overflow {
						if pm.Item(surfaceToolbarLabel(m, it)).Disabled(it.Disabled).Chosen() {
							if it.ToolKind != "" {
								owner.openPluginToolDialog(s, it.ToolKind)
							} else {
								owner.invokeSurfaceAction(s, it.ID)
							}
						}
					}
				})
			}
		})

		in := ui.TextInput(c.Key("dev-text-"+s.deviceID), &s.draft).Placeholder(m.DeviceInputPlaceholder()).FillWidth().Height(sz(28))
		if in.Submitted() {
			text := strings.TrimSpace(s.draft)
			s.draft = ""
			if text != "" {
				owner.sendSurfaceInput(s, plugin.SurfaceInput{
					Kind: "text",
					Text: text,
				})
			}
		}
	})
}

func surfaceToolbarIcon(s *pluginSurfaceSession, it plugin.ToolbarItem) *ui.SVG {
	switch it.ID {
	case "back":
		return iconBack
	case "home":
		return iconHome
	case "recent":
		return iconPane
	case "audio":
		if s != nil && s.audioOn {
			return iconVolume
		}
		return iconMute
	case "record":
		if s != nil && s.recording {
			return iconPause
		}
		return iconPlay
	case "screenshot":
		return iconImage
	case "rotate":
		return iconLoop
	case "lock", "power":
		return iconBolt
	default:
		return iconPhone
	}
}

func surfaceToolbarLabel(m locales.Messages, it plugin.ToolbarItem) string {
	switch it.ID {
	case "back":
		return m.DeviceControlBack()
	case "home":
		return m.DeviceControlHome()
	case "recent":
		return m.DeviceControlRecent()
	case "audio":
		return m.DeviceAudio()
	case "record":
		return m.DeviceRecord()
	case "screenshot":
		return m.DeviceControlScreenshot()
	case "prefs":
		return m.DeviceToolPrefs()
	case "files":
		return m.DeviceToolFiles()
	case "proxy":
		return m.DeviceToolProxy()
	case "hotspot":
		return m.DeviceToolHotspot()
	case "apps":
		return m.DeviceToolApps()
	default:
		if it.TitleZh != "" && isChineseLocale(nil) {
			return it.TitleZh
		}
		return cmp.Or(it.Title, it.ID)
	}
}

func (a *app) sendSurfaceTouch(s *pluginSurfaceSession, action string, pt, size image.Point, mode surfaceGestureMode) {
	if mode == surfaceGestureSingle {
		a.sendSurfaceInput(s, plugin.SurfaceInput{
			Kind:      "touch",
			Action:    action,
			PointerID: 1,
			X:         pt.X,
			Y:         pt.Y,
			Width:     size.X,
			Height:    size.Y,
		})
		return
	}
	second := mirrorSurfacePoint(pt, size, mode)
	a.sendSurfaceInput(s, plugin.SurfaceInput{
		Kind:      "touch",
		Action:    action,
		PointerID: 1,
		X:         pt.X,
		Y:         pt.Y,
		Width:     size.X,
		Height:    size.Y,
	})
	a.sendSurfaceInput(s, plugin.SurfaceInput{
		Kind:      "touch",
		Action:    action,
		PointerID: 2,
		X:         second.X,
		Y:         second.Y,
		Width:     size.X,
		Height:    size.Y,
	})
}

func (a *app) sendSurfaceInput(s *pluginSurfaceSession, in plugin.SurfaceInput) {
	if s == nil {
		return
	}
	s.mu.Lock()
	sid := s.sessionID
	pid := s.pluginID
	s.mu.Unlock()
	if sid == "" {
		return
	}
	in.SessionID = sid
	c := a.windowOwner().baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Call(ctx, "plugin.surfaceInput", map[string]any{
			"pluginId": pid,
			"input":    in,
		}, nil)
	}()
}

func (a *app) invokeSurfaceAction(s *pluginSurfaceSession, actionID string) {
	if s == nil {
		return
	}
	owner := a.windowOwner()
	s.mu.Lock()
	sid := s.sessionID
	pid := s.pluginID
	s.mu.Unlock()
	if sid == "" {
		return
	}
	c := owner.baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var raw json.RawMessage
		err := c.Call(ctx, "plugin.surfaceAction", map[string]any{
			"pluginId":  pid,
			"sessionId": sid,
			"actionId":  actionID,
		}, &raw)
		owner.runOnMain(func() {
			if err != nil {
				s.setStatus(errtext.Text(err))
				s.invalidate(owner)
				return
			}
			var toggleRes struct {
				Audio     *bool `json:"audio"`
				Recording *bool `json:"recording"`
			}
			if json.Unmarshal(raw, &toggleRes) == nil {
				if toggleRes.Audio != nil {
					s.audioOn = *toggleRes.Audio
				}
				if toggleRes.Recording != nil {
					s.recording = *toggleRes.Recording
				}
			}
			var capRes plugin.CaptureResult
			if json.Unmarshal(raw, &capRes) == nil && capRes.Path != "" {
				if capRes.Kind == "recording" {
					s.recording = false
				}
				owner.showPluginCapturePreview(s, capRes)
			}
			s.invalidate(owner)
		})
	}()
}

func (a *app) reclaimPluginDevice(pluginID, deviceID string) {
	c := a.windowOwner().baseClient()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = c.Call(ctx, "plugin.reclaim", map[string]string{
			"pluginId": pluginID,
			"deviceId": deviceID,
		}, nil)
	}()
}

func (a *app) showPluginCapturePreview(s *pluginSurfaceSession, capRes plugin.CaptureResult) {
	if s == nil || capRes.Path == "" {
		return
	}
	isVideo := capRes.Kind == "recording"
	var pngBytes []byte
	var thumb *ui.Bitmap
	if !isVideo {
		if data, err := os.ReadFile(capRes.Path); err == nil {
			pngBytes = data
			if img, err := png.Decode(bytes.NewReader(data)); err == nil {
				if rgba, ok := img.(*image.RGBA); ok {
					thumb = ui.NewBitmap(rgba)
				} else if s.lastFrame != nil {
					thumb = ui.NewBitmap(s.lastFrame)
				}
			}
		}
	}
	if thumb == nil && s.lastFrame != nil {
		thumb = ui.NewBitmap(s.lastFrame)
	}
	s.preview = &pluginCapturePreview{
		path:      capRes.Path,
		name:      filepath.Base(capRes.Path),
		thumb:     thumb,
		pngBytes:  pngBytes,
		isVideo:   isVideo,
		remaining: pluginCapturePreviewDuration,
		lastTick:  time.Now(),
	}
	s.invalidate(a.windowOwner())
}

func pluginCaptureDragData(pv *pluginCapturePreview) transfer.Data {
	if pv == nil || pv.path == "" {
		return transfer.Data{}
	}
	var reps []transfer.Representation
	if files, err := transfer.FileData(pv.path); err == nil {
		for _, f := range []transfer.Format{transfer.FileList, transfer.URIList} {
			if b, err := files.Read(f); err == nil && len(b) > 0 {
				reps = append(reps, transfer.Bytes(f, b))
			}
		}
	}
	if len(pv.pngBytes) > 0 {
		reps = append(reps, transfer.Bytes(transfer.PNG, pv.pngBytes))
	}
	if len(reps) == 0 {
		return transfer.TextData(pv.path)
	}
	return transfer.New(transfer.NewItem(reps...))
}

func (a *app) drawPluginCapturePreview(c *ui.Context, s *pluginSurfaceSession) {
	pv := s.preview
	if pv == nil {
		return
	}
	m := L(c)
	t := c.Theme()
	pal := colors(t)
	card := ui.Row(c.Key("device-preview-card")).Absolute().Left(pageGap).Bottom(pageGap).
		Padding(8).Gap(8).Radius(rCard).Background(pal.raised).AlignItems(ui.Center)
	elevFloat(c, card)
	card.Drag(pathDrag{hostID: a.viewID, path: pv.path}).DragDataFrom(func() transfer.Data {
		s.previewDragging = true
		return pluginCaptureDragData(pv)
	}, transfer.DragOptions{
		Done: func(transfer.Result) {
			s.previewDragging = false
			s.invalidate(a.windowOwner())
		},
	})
	card.Children(func() {
		if pv.thumb != nil {
			thumbBox := ui.Box(c.Key("dev-pv-open")).Size(sz(44), sz(56)).Radius(rSmall).Background(pal.canvas).Center().
				Role(ui.RoleButton).Label(m.DeviceCaptureSaved())
			thumbBox.Children(func() {
				ui.Image(c, pv.thumb).Fill().Fit(ui.Contain)
			})
			if thumbBox.Clicked() {
				go func(target string) { _ = exec.Command("open", "--", target).Run() }(pv.path)
			}
		}
		ui.Column(c).Gap(4).MaxWidth(sz(180)).Children(func() {
			title := m.DeviceCaptureSaved()
			if pv.isVideo {
				title = m.DeviceRecordingSaved()
			}
			ui.Text(c, title).FontSize(fsSmall).FontWeight(fwMedium).MaxLines(1)
			ui.Text(c, pv.name).FontSize(fsSmall).TextColor(t.TextMuted).MaxLines(1)
			ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
				if len(pv.pngBytes) > 0 {
					if iconButtonSized(c.Key("dev-pv-copy"), iconPaste, m.CommonCopy(), compactBox(), smallIcon()).Clicked() {
						if err := mygo.Clipboard.Write(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pv.pngBytes)))); err != nil {
							a.err = errtext.Text(err)
						}
					}
				}
				if iconButtonSized(c.Key("dev-pv-reveal"), iconFolder, m.CommonRevealInFinder(), compactBox(), smallIcon()).Clicked() {
					go func(target string) { _ = exec.Command("open", "-R", "--", target).Run() }(pv.path)
				}
				if iconButtonSized(c.Key("dev-pv-close"), iconClose, m.CommonClose(), compactBox(), smallIcon()).Clicked() {
					s.preview = nil
				}
			})
		})
	})
	if s.preview == nil {
		return
	}
	now := c.Now()
	if !card.Hovered() && !card.Dragging() && !s.previewDragging {
		if !pv.lastTick.IsZero() && now.After(pv.lastTick) {
			pv.remaining -= now.Sub(pv.lastTick)
		}
		if pv.remaining <= 0 {
			s.preview = nil
			return
		}
		c.After(min(pv.remaining, 250*time.Millisecond))
	}
	pv.lastTick = now
}

// pluginApprovalBar 渲染统一设备画布底部的轻审批条（允许本次 / 本会话允许 / 拒绝）。
func (a *app) pluginApprovalBar(c *ui.Context, pluginID, deviceID string) {
	owner := a.windowOwner()
	var req *plugin.ApprovalRequest
	for i := range owner.plugins.approvals {
		r := &owner.plugins.approvals[i]
		if (pluginID == "" || r.PluginID == pluginID) && (deviceID == "" || r.DeviceID == deviceID) {
			req = r
			break
		}
	}
	if req == nil {
		return
	}
	m := L(c)
	t := c.Theme()
	floating(c, ui.Row(c.Key("plugin-appr:"+req.ID)).Padding(8, 12).Gap(8).AlignItems(ui.Center)).Children(func() {
		ui.Text(c, m.DeviceApprovalPrompt(req.Summary)).FontSize(fsSmall).TextColor(t.Text).Grow(1).Shrink(1).Wrap()
		if pressable(accentButton(c, m.DeviceApprovalAllowOnce())).Shrink(0).Clicked() {
			owner.decidePluginApproval(req.ID, plugin.ApproveOnce)
		}
		if req.TerminalID != "" {
			if pressable(textButton(c, m.DeviceApprovalAllowSession())).Shrink(0).Clicked() {
				owner.decidePluginApproval(req.ID, plugin.ApproveSession)
			}
		}
		if pressable(textButton(c, m.DeviceApprovalDeny())).Shrink(0).Clicked() {
			owner.decidePluginApproval(req.ID, plugin.ApproveDeny)
		}
	})
}
