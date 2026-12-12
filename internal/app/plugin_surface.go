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
	"github.com/egoist/mygo/style"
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
	screenRef       ui.Element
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
		owner.invalidateWin(s.detachedWin.win)
		return
	}
	if owner != nil {
		owner.invalidateWin(owner.win)
	}
}

// repaint 仅重绘已挂载画布位图与窗口，避免 60fps SHM 推帧触发视图树重建。
func (s *pluginSurfaceSession) repaint(owner *app) {
	if s == nil {
		return
	}
	if s.screenRef != (ui.Element{}) {
		s.screenRef.Repaint()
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
	owner.markDirty()
	for _, slot := range owner.pluginDev.detached {
		if slot != nil && slot.win != nil {
			owner.invalidateWin(slot.win)
		}
	}
}

// onPluginSurfaceFrame 在 plugin.subscribe 读协程中被调用，将最新帧拉取与位图更新调度回主线程，
// 首帧到位时触发保留式视图切换，后续高频帧仅局部重绘不重建控件树。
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
		t := target
		owner.runOnMain(func() {
			hadBitmap := t.bitmap != nil
			if t.pullFrame() {
				if !hadBitmap {
					t.invalidate(owner)
				} else {
					t.repaint(owner)
				}
			}
		})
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
				owner.markDirty()
				return
			}
			st.err = ""
			st.devices = sortPluginDevices(res.Devices)
			owner.markDirty()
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
				owner.markDirty()
				return
			}
			owner.refreshPluginDevices()
			owner.markDirty()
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
		} else {
			owner.invalidateWin(owner.win)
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
	owner.invalidateWin(owner.win)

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
	owner.invalidateWin(owner.win)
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
			Content:              ui.View(func() { owner.pluginDetachedView(slot) }),
		})
		slot.win = win
		win.OnShow(func() {
			slot.shown = true
			owner.invalidateWin(win)
		})
		win.OnRestore(func() {
			slot.shown = true
			owner.invalidateWin(win)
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
	owner.invalidateWin(owner.win)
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
			owner.invalidateWin(slot.win)
		}
		owner.invalidateWin(owner.win)
		if owner.win != nil && !owner.screenSaverBlocking() {
			owner.win.Show()
			owner.win.Focus()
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
	owner.invalidateWin(owner.win)
	if owner.win != nil && !owner.screenSaverBlocking() {
		owner.win.Show()
		owner.win.Focus()
	}
}

func (a *app) pluginDetachedView(slot *pluginDetachedWindow) {
	c := ui.Current()
	owner := a.windowOwner()
	c.SetTheme(posseTheme(currentTheme(c).Dark))
	c.PresentMenus(a.presentMenu)
	ui.DynamicOn(func() *pluginSurfaceSession {
		owner.sigs.track()
		if slot == nil {
			return nil
		}
		return slot.sess
	}, func(sess *pluginSurfaceSession) {
		if sess == nil {
			return
		}
		a.pluginSurfaceView(sess)
	})
	a.sysMenuView()
	a.pluginDeviceDialogs()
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
func (a *app) pluginDeviceChip(w *workspace) {
	c := ui.Current()
	if a.remoteHost() || a.remoteOffline() || !a.hasDeviceProviderPlugin() {
		return
	}
	owner := a.windowOwner()
	st := &owner.pluginDev
	if st.lastRefresh.IsZero() && !st.refreshing && owner.c != nil {
		owner.refreshPluginDevices()
	}
	pal, m := colors(currentTheme(c)), L()
	ready := readyPluginDevices(st.devices)
	mirroring := len(owner.allPluginSurfaces()) > 0

	iconColor := style.Palette.TextMuted
	textColor := style.Palette.TextMuted
	switch {
	case st.err != "" && len(st.devices) == 0:
		iconColor = style.Palette.Danger
	case mirroring:
		iconColor = style.Palette.Accent
		textColor = style.Palette.Text
	case len(ready) == 0:
		iconColor = pal.faint
	}

	tip := m.DevicePopoverTitle()
	b := ui.Row().Key("device-chip").Style(
		style.Height(sz(24)),
		style.Padding(0, chipPad),
		style.Gap(6),
		style.Radius(rRow),
		style.Align(style.Center),
		style.NoShrink(true),
		style.Background(style.Transparent),
		style.Hover(style.Background(pal.wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(tip).Tooltip(tip)
	if st.popOpen {
		b.Style(style.Background(pal.wash))
	}
	b.Children(func() {
		ui.Icon(iconPhone).Style(style.FontSize(fsBody), style.TextColor(iconColor), style.NoShrink(true))
		switch {
		case len(ready) == 1:
			ui.Text(cmp.Or(ready[0].Name, ready[0].ID)).Style(style.FontSize(fsSmall), style.TextColor(textColor), style.SingleLine(true), style.Ellipsis("…"), style.MaxWidth(hostChipNameMax()))
		case len(ready) > 1:
			ui.Text(m.DeviceChipCount(len(ready))).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(textColor), style.SingleLine(true))
		}
	})
	popSig := owner.dialogOpenSig(&st.popOpen)
	b.OnClick(func() {
		st.popOpen = !st.popOpen
		if st.popOpen {
			owner.refreshPluginDevices()
		}
		owner.markDirty()
	})
	ui.Popover(b, popSig, func(_ ui.Element) {
		owner.reactive(func() {
			owner.pluginDevicesPopover(w)
		})
	})
}

func (a *app) pluginDevicesPopover(_ *workspace) {
	c := ui.Current()
	pal, m := colors(c.Theme()), L()
	owner := a.windowOwner()
	st := &owner.pluginDev

	ui.Column().Style(style.Width(devicePanelWidth()), style.Gap(8), style.Padding(8, 8, 6, 8)).Children(func() {
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			titleText(m.DevicePopoverTitle(), fsTitle).Style(style.Grow(1))
			iconButtonSized(iconRefresh, m.DeviceRefresh(), compactBox(), smallIcon()).Key("device-pop-refresh").Disabled(st.refreshing).OnClick(func() {
				if !st.refreshing {
					owner.refreshPluginDevices()
					owner.markDirty()
				}
			})
		})
		if st.err != "" && len(st.devices) == 0 {
			ui.Text(st.err).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
		} else if len(st.devices) == 0 {
			ui.Text(m.DeviceEmpty()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.Padding(4, 2))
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
				ui.Text(label).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.TextColor(style.Palette.TextMuted), style.Padding(4, 4, 2, 4))
				ui.Column().Style(style.Gap(2)).Children(func() {
					for _, dev := range grouped[plat] {
						d := dev
						sess := owner.findPluginSurfaceByDevice(d.PluginID, d.ID)
						active := sess != nil && sess.err == ""
						row := ui.Row().Key("pdev-"+d.PluginID+"-"+d.ID).Style(style.Width(style.Fill), style.Padding(6, 8), style.Gap(8), style.Radius(rRow), style.Align(style.Center)).
							Role(ui.RoleButton).Label(cmp.Or(d.Name, d.ID)).Tooltip(d.ID)
						switch {
						case active:
							row.Style(style.Background(pal.tint), hoverColorTransition)
						case d.Connected:
							row.Style(style.Background(style.Transparent), style.Hover(style.Background(pal.wash)), hoverColorTransition)
						}

						row.Children(func() {
							dotColor := pal.faint
							switch d.State {
							case "online", "booted":
								dotColor = pal.sage
							case "unauthorized":
								dotColor = pal.honey
							}
							ui.Box().Style(style.Width(6), style.Height(6), style.Radius(full(6)), style.Background(dotColor), style.NoShrink(true))
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								ui.Text(cmp.Or(d.Name, d.ID)).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Ellipsis("…"))
								meta := cmp.Or(d.OSVersion, d.Kind, d.State)
								ui.Text(meta).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Ellipsis("…"))
							})
							if d.State == "shutdown" && d.Platform == "ios" {
								textButton(m.DeviceBoot()).Key("pdev-boot-" + d.ID).Disabled(st.bootingID != "").OnClick(func() {
									owner.bootPluginDevice(d)
									owner.markDirty()
								})
							} else if d.Kind == "wifi" {
								iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Key("pdev-disc-" + d.ID).OnClick(func() {
									owner.disconnectWirelessDevice(d)
									owner.markDirty()
								})
							}
						})
						if d.Connected {
							row.OnClick(func() {
								st.popOpen = false
								owner.openPluginSurface(d)
								owner.markDirty()
							})
						}
					}
				})
			}
		}
		if owner.hasAndroidPlugin() {
			hline()
			wlRow := ui.Row().Key("device-wireless-open").Style(
				style.Width(style.Fill),
				style.Padding(6, 8),
				style.Gap(6),
				style.Radius(rRow),
				style.Align(style.Center),
				style.Background(style.Transparent),
				style.Hover(style.Background(pal.wash)),
				hoverColorTransition,
			).Role(ui.RoleButton).Label(m.DeviceWirelessBtn())
			wlRow.Children(func() {
				ui.Icon(iconWifi).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				ui.Text(m.DeviceWirelessBtn()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text))
			})
			wlRow.OnClick(func() {
				owner.openPluginWirelessDialog()
			})
		}
	})
}

// pluginSessionDeviceButton 在终端右上角会话工具条提供一键打开在线设备的入口。
func (a *app) pluginSessionDeviceButton(_ *terminalInfo) {
	c := ui.Current()
	if a.remoteHost() || !a.hasDeviceProviderPlugin() {
		return
	}
	owner := a.windowOwner()
	ready := readyPluginDevices(owner.pluginDev.devices)
	if len(ready) == 0 {
		return
	}
	t := currentTheme(c)
	b := quietIconButton(iconPhone, L().DeviceGroupTitle(), buttonBox(), iconSize).Key("session-device-btn")
	if len(owner.allPluginSurfaces()) > 0 {
		b.Style(style.Background(colors(t).tint))
	}
	if len(ready) == 1 {
		b.OnClick(func() {
			owner.openPluginSurface(ready[0])
		})
		return
	}
	menuButton(b, func(pm *popMenu) {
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
func (a *app) pluginSurfaceDock() {
	c := ui.Current()
	owner := a.windowOwner()
	s := owner.pluginDev.docked
	if s == nil || a.remoteHost() {
		return
	}
	ui.Row().Key("device-dock").Style(
		style.Width(func() float32 {
			owner.sigs.track()
			return owner.deviceDockWidth()
		}),
		style.NoShrink(true),
		style.Height(style.Fill),
		style.Align(style.Stretch),
	).Children(func() {
		vline()
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(colors(currentTheme(c)).canvas)).Children(func() {
			owner.pluginSurfaceView(s)
		})
	})
}

func (a *app) pluginSurfaceGrip() {
	owner := a.windowOwner()
	if owner.pluginDev.docked == nil || a.remoteHost() {
		owner.pluginDev.dockDrag = rightPanelDrag{}
		return
	}
	drag := &owner.pluginDev.dockDrag
	grip := ui.Box().Key("device-dock-grip").Style(
		style.Position(style.Absolute),
		style.Top(0),
		style.Bottom(0),
		style.Right(func() float32 {
			owner.sigs.track()
			return owner.deviceDockWidth() - splitGripWidth/2
		}),
		style.Width(splitGripWidth),
		style.Cursor(style.CursorResizeEW),
	).KeepFocus()
	grip.OnPointer(func(ev ui.PointerEvent) {
		if ev.Button != 0 {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			width := owner.deviceDockWidth()
			*drag = rightPanelDrag{start: width, width: width, grabX: ev.Window.X}
		case ui.PointerMove:
			if drag.start == 0 {
				return
			}
			drag.width = min(max(drag.start-(ev.Window.X-drag.grabX), deviceDockMin()), deviceDockMax())
			owner.markDirty()
		case ui.PointerRelease, ui.PointerCancel:
			if drag.start == 0 {
				return
			}
			w := min(max(drag.start-(ev.Window.X-drag.grabX), deviceDockMin()), deviceDockMax())
			owner.state.SurfaceDockWidth = w
			owner.saveState()
			*drag = rightPanelDrag{}
			owner.markDirty()
		}
	})
}

func (a *app) pluginSurfaceView(s *pluginSurfaceSession) {
	c := ui.Current()
	owner := a.windowOwner()
	m := L()
	t := currentTheme(c)
	pal := colors(t)
	s.drawn = true
	s.pullFrame()

	ui.Column().Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0)).Children(func() {
		// 顶栏
		owner.reactive(func() {
			s.mu.Lock()
			res := s.result
			s.mu.Unlock()
			tb := c.TitleBar().Get()
			leftPad := float32(pageGap)
			if s.detached() && tb.Left > 0 {
				leftPad = tb.Left + titleGap
			}
			ui.Row().Style(style.NoShrink(true), style.Width(style.Fill), style.Height(titleHeight()), style.Padding(0, iconBarPad(), 0, leftPad), style.Gap(6), style.Align(style.Center), style.Background(pal.band)).DragWindow().Children(func() {
				ui.Icon(iconPhone).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
				ui.Text(cmp.Or(s.deviceName, s.deviceID, m.DeviceGroupTitle())).Style(style.FontSize(fsBody), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true), style.Ellipsis("…"), style.Shrink(1), style.MinWidth(0))
				if res.DisplayBadge != "" {
					ui.Box().Style(style.Padding(2, 6), style.Radius(rSmall), style.Background(pal.fill), style.NoShrink(true)).Children(func() {
						ui.Text(res.DisplayBadge).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
					})
				}
				ui.Box().Style(style.Grow(1), style.MinWidth(0))
				if s.detached() {
					pin := iconButtonSized(iconPin, m.DevicePin(), compactBox(), smallIcon()).Key("dev-pin")
					if s.pinned {
						pin.Style(style.Background(pal.tint))
					}
					pin.OnClick(func() {
						if s.detachedWin != nil && s.detachedWin.win != nil {
							s.pinned = !s.pinned
							s.detachedWin.win.SetAlwaysOnTop(s.pinned)
							owner.markDirty()
						}
					})
					iconButtonSized(iconPanelRight, m.DeviceDock(), compactBox(), smallIcon()).Key("dev-dock-btn").OnClick(func() {
						owner.dockPluginSurface(s)
					})
				} else {
					iconButtonSized(iconOpen, m.DeviceDetach(), compactBox(), smallIcon()).Key("dev-detach-btn").OnClick(func() {
						owner.detachPluginSurface(s)
					})
					iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Key("dev-close-btn").OnClick(func() {
						owner.closePluginSurface(s)
					})
				}
			})
		})
		hline()

		// 中央画布区（按状态分流，画布就绪后保持节点稳定不随高频帧重建）
		ui.Box().Style(style.Grow(1), style.Width(style.Fill), style.MinHeight(0), style.Background(pal.canvas)).Children(func() {
			type canvasPhase struct {
				phase   int // 0=connecting, 1=error, 2=canvas
				errText string
				sid     string
			}
			ui.DynamicOn(func() canvasPhase {
				owner.sigs.track()
				s.pullFrame()
				s.mu.Lock()
				loading := s.loading
				errText := s.err
				sid := s.sessionID
				s.mu.Unlock()
				switch {
				case errText != "":
					return canvasPhase{phase: 1, errText: errText}
				case loading || s.bitmap == nil:
					return canvasPhase{phase: 0, sid: sid}
				default:
					return canvasPhase{phase: 2, sid: sid}
				}
			}, func(cp canvasPhase) {
				switch cp.phase {
				case 1:
					ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Padding(cardPad), style.Gap(pageGap)).Children(func() {
						ui.Icon(iconPhone).Style(style.FontSize(tileMedium()), style.TextColor(style.Palette.TextMuted))
						ui.Text(cp.errText).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Danger))
						textButton(m.CommonRetry()).Key("dev-retry").OnClick(func() {
							owner.reconnectPluginSurface(s)
						})
					})
				case 0:
					ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
						ui.Text(m.DeviceConnecting()).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
					})
					if cp.sid != "" {
						var cancel func()
						var poll func()
						poll = func() {
							if s.pullFrame() {
								s.invalidate(owner)
								return
							}
							cancel = afterUI(80*time.Millisecond, poll)
						}
						cancel = afterUI(80*time.Millisecond, poll)
						ui.OnCleanup(func() {
							if cancel != nil {
								cancel()
							}
						})
					}
				default:
					s.mu.Lock()
					res := s.result
					s.mu.Unlock()
					owner.drawPluginSurfaceCanvas(s, res)
				}
			})

			owner.reactive(func() {
				if s.status != "" && time.Now().Before(s.statusUntil) {
					floating(ui.Box().Style(style.Position(style.Absolute), style.Top(8), style.Left(pageGap), style.Padding(4, 8))).Children(func() {
						ui.Text(s.status).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.SingleLine(true))
					})
					ui.OnCleanup(c.After(250*time.Millisecond, owner.markDirty))
				}
			})
			ui.DynamicOn(func() *pluginCapturePreview {
				owner.sigs.track()
				return s.preview
			}, func(pv *pluginCapturePreview) {
				if pv != nil {
					owner.drawPluginCapturePreview(s)
				}
			})
		})

		// 底部审批条
		owner.reactive(func() {
			owner.pluginApprovalBar(s.pluginID, s.deviceID)
		})

		// 底部工具条与快捷文本输入
		ui.DynamicOn(func() string {
			owner.sigs.track()
			s.mu.Lock()
			ok := s.err == "" && !s.loading && s.sessionID != ""
			sid := s.sessionID
			s.mu.Unlock()
			if !ok {
				return ""
			}
			return sid
		}, func(sid string) {
			if sid == "" {
				return
			}
			s.mu.Lock()
			res := s.result
			s.mu.Unlock()
			hline()
			owner.drawPluginSurfaceToolbar(s, res)
		})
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

func (a *app) drawPluginSurfaceCanvas(s *pluginSurfaceSession, res plugin.SurfaceOpenResult) {
	c := ui.Current()
	owner := a.windowOwner()
	pal := colors(currentTheme(c))
	screen := ui.Box().Key("dev-screen-"+s.deviceID).Style(style.Width(style.Fill), style.Height(style.Fill)).Ref(&s.screenRef).Focusable()
	screen.OnFocus(func(on bool) {
		s.screenFocused = on
		owner.refreshMenu()
	})
	dropHotSig := ui.NewSignal(s.dropHot)
	if res.Drop.Enabled {
		dropOpts := transfer.DropOptions{
			Formats:    []transfer.Format{transfer.FileList, transfer.URIList},
			Operations: transfer.Copy,
		}
		screen.OnDataDragOver(func(_ transfer.Offer, over bool) {
			s.dropHot = over
			dropHotSig.Set(over)
		})
		screen.OnDataDrop(dropOpts, func(drop transfer.Drop) {
			s.dropHot = false
			dropHotSig.Set(false)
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
		})
	}

	screen.Children(func() {
		ui.Image(s.bitmap).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill))
		ui.Show(func() bool { return dropHotSig.Get() && res.Drop.Enabled }, func() {
			ui.Column().Style(style.Position(style.Absolute), style.Width(style.Fill), style.Height(style.Fill), style.Background(pal.scrim), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).Children(func() {
				if res.Drop.DualZones {
					ui.Text(cmp.Or(res.Drop.TopZoneLabel, "Photos")+" / "+cmp.Or(res.Drop.BottomZoneLabel, "Downloads")).Style(style.FontSize(fsBody), style.TextColor(white))
				}
			})
		})
	})

	currentSize := func() image.Point {
		if s.frameW > 0 && s.frameH > 0 {
			return image.Pt(s.frameW, s.frameH)
		}
		return image.Pt(res.Width, res.Height)
	}

	// 处理画布快捷键
	owner.bindShortcutIn(screen, "deviceBack", func() { owner.invokeSurfaceAction(s, "back") })
	owner.bindShortcutIn(screen, "deviceHome", func() { owner.invokeSurfaceAction(s, "home") })
	owner.bindShortcutIn(screen, "deviceRecent", func() { owner.invokeSurfaceAction(s, "recent") })
	owner.bindShortcutIn(screen, "deviceCapture", func() { owner.invokeSurfaceAction(s, "screenshot") })
	owner.bindShortcutIn(screen, "deviceReconnect", func() { owner.reconnectPluginSurface(s) })

	screen.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 && !(ev.Button == 1 && ev.Mods&ui.Ctrl != 0) {
				return
			}
			box := s.screenRef.Bounds()
			size := currentSize()
			pt, inside := surfacePixel(box, size, ev.X, ev.Y)
			if !inside {
				return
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
		case ui.PointerMove:
			if !s.gesture.down {
				return
			}
			pt, _ := surfacePixel(s.gesture.box, s.gesture.size, ev.X, ev.Y)
			s.gesture.last = pt
			owner.sendSurfaceTouch(s, "move", pt, s.gesture.size, s.gesture.mode)
		case ui.PointerRelease:
			if !s.gesture.down {
				return
			}
			pt, _ := surfacePixel(s.gesture.box, s.gesture.size, ev.X, ev.Y)
			mode := s.gesture.mode
			szPt := s.gesture.size
			s.gesture = surfaceGestureState{}
			owner.sendSurfaceTouch(s, "up", pt, szPt, mode)
		case ui.PointerCancel:
			owner.cancelSurfaceGesture(s)
		}
	})
	screen.OnScroll(func(ev ui.ScrollEvent) bool {
		if ev.Momentum {
			return true
		}
		box := s.screenRef.Bounds()
		size := currentSize()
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
	})
	screen.OnKey(func(ev ui.KeyEvent) bool {
		if keyName := surfaceKeyName(ev.Key); keyName != "" {
			owner.sendSurfaceInput(s, plugin.SurfaceInput{
				Kind: "key",
				Key:  keyName,
				Mods: uint32(ev.Mods),
			})
			return true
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

func (a *app) drawPluginSurfaceToolbar(s *pluginSurfaceSession, res plugin.SurfaceOpenResult) {
	c := ui.Current()
	owner := a.windowOwner()
	m := L()
	pal := colors(currentTheme(c))

	var primary, overflow []plugin.ToolbarItem
	for _, it := range res.Toolbar {
		if it.Group == "overflow" {
			overflow = append(overflow, it)
		} else {
			primary = append(primary, it)
		}
	}

	ui.Column().Style(style.NoShrink(true), style.Width(style.Fill), style.Background(pal.band), style.Padding(6, 8), style.Gap(6)).Children(func() {
		owner.reactive(func() {
			ui.Row().Style(style.Width(style.Fill), style.Gap(4), style.Align(style.Center)).Children(func() {
				for _, item := range primary {
					it := item
					glyph := surfaceToolbarIcon(s, it)
					label := surfaceToolbarLabel(m, it)
					btn := iconButtonSized(glyph, label, compactBox(), smallIcon()).Key("dev-tb-" + it.ID).Disabled(it.Disabled)
					active := it.Active || (it.ID == "audio" && s.audioOn) || (it.ID == "record" && s.recording)
					if active {
						btn.Style(style.Background(pal.tint))
					}
					btn.OnClick(func() {
						owner.invokeSurfaceAction(s, it.ID)
					})
				}
				ui.Box().Style(style.Grow(1), style.MinWidth(0))
				if len(overflow) > 0 {
					more := iconButtonSized(iconMore, m.DiscMore(), compactBox(), smallIcon()).Key("dev-tb-more")
					menuButton(more, func(pm *popMenu) {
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
		})

		draftSig := ptrSignal(&s.draft, nil)
		in := ui.TextInput(draftSig).Placeholder(m.DeviceInputPlaceholder())
		in.Element.Key("dev-text-"+s.deviceID).Style(style.Width(style.Fill), style.Height(sz(28)))
		in.OnSubmit(func() {
			text := strings.TrimSpace(draftSig.Peek())
			draftSig.Set("")
			s.draft = ""
			if text != "" {
				owner.sendSurfaceInput(s, plugin.SurfaceInput{
					Kind: "text",
					Text: text,
				})
			}
		})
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
		if it.TitleZh != "" && isChineseLocale() {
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

func (a *app) drawPluginCapturePreview(s *pluginSurfaceSession) {
	c := ui.Current()
	owner := a.windowOwner()
	pv := s.preview
	if pv == nil {
		return
	}
	m := L()
	t := currentTheme(c)
	pal := colors(t)
	card := ui.Row().Key("device-preview-card").Style(style.Position(style.Absolute), style.Left(pageGap), style.Bottom(pageGap), style.Padding(8), style.Gap(8), style.Radius(rCard), style.Background(pal.raised), style.Align(style.Center))
	elevFloat(card)
	hovered, dragging := false, false
	card.OnHover(func(in bool) { hovered = in })
	card.OnDragging(func(d bool) { dragging = d })
	card.Drag(pathDrag{hostID: a.viewID, path: pv.path}).DragDataFrom(func() transfer.Data {
		s.previewDragging = true
		return pluginCaptureDragData(pv)
	}, transfer.DragOptions{
		Done: func(transfer.Result) {
			s.previewDragging = false
			s.invalidate(owner)
		},
	})
	card.Children(func() {
		if pv.thumb != nil {
			thumbBox := ui.Box().Key("dev-pv-open").Style(style.Width(sz(44)), style.Height(sz(56)), style.Radius(rSmall), style.Background(pal.canvas), style.Align(style.Center), style.Justify(style.Center)).
				Role(ui.RoleButton).Label(m.DeviceCaptureSaved())
			thumbBox.Children(func() {
				ui.Image(pv.thumb).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill))
			})
			thumbBox.OnClick(func() {
				go func(target string) { _ = exec.Command("open", "--", target).Run() }(pv.path)
			})
		}
		ui.Column().Style(style.Gap(4), style.MaxWidth(sz(180))).Children(func() {
			title := m.DeviceCaptureSaved()
			if pv.isVideo {
				title = m.DeviceRecordingSaved()
			}
			ui.Text(title).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.MaxLines(1))
			ui.Text(pv.name).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.MaxLines(1))
			ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
				if len(pv.pngBytes) > 0 {
					iconButtonSized(iconPaste, m.CommonCopy(), compactBox(), smallIcon()).Key("dev-pv-copy").OnClick(func() {
						if err := mygo.Clipboard.Write(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pv.pngBytes)))); err != nil {
							a.err = errtext.Text(err)
							owner.markDirty()
						}
					})
				}
				iconButtonSized(iconFolder, m.CommonRevealInFinder(), compactBox(), smallIcon()).Key("dev-pv-reveal").OnClick(func() {
					go func(target string) { _ = exec.Command("open", "-R", "--", target).Run() }(pv.path)
				})
				iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Key("dev-pv-close").OnClick(func() {
					s.preview = nil
					s.invalidate(owner)
				})
			})
		})
	})
	pv.lastTick = c.Now()
	var cancel func()
	var tick func()
	tick = func() {
		if s.preview != pv {
			return
		}
		now := c.Now()
		if !hovered && !dragging && !s.previewDragging {
			if !pv.lastTick.IsZero() && now.After(pv.lastTick) {
				pv.remaining -= now.Sub(pv.lastTick)
			}
			if pv.remaining <= 0 {
				s.preview = nil
				s.invalidate(owner)
				return
			}
		}
		pv.lastTick = now
		cancel = afterUI(min(pv.remaining, 250*time.Millisecond), tick)
	}
	cancel = afterUI(min(pv.remaining, 250*time.Millisecond), tick)
	ui.OnCleanup(func() {
		if cancel != nil {
			cancel()
		}
	})
}

// pluginApprovalBar 渲染统一设备画布底部的轻审批条（允许本次 / 本会话允许 / 拒绝）。
func (a *app) pluginApprovalBar(pluginID, deviceID string) {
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
	m := L()

	floating(ui.Row().Key("plugin-appr:"+req.ID).Style(style.Padding(8, 12), style.Gap(8), style.Align(style.Center))).Children(func() {
		ui.Text(m.DeviceApprovalPrompt(req.Summary)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1))
		pressable(accentButton(m.DeviceApprovalAllowOnce())).Style(style.NoShrink(true)).OnClick(func() {
			owner.decidePluginApproval(req.ID, plugin.ApproveOnce)
		})
		if req.TerminalID != "" {
			pressable(textButton(m.DeviceApprovalAllowSession())).Style(style.NoShrink(true)).OnClick(func() {
				owner.decidePluginApproval(req.ID, plugin.ApproveSession)
			})
		}
		pressable(textButton(m.DeviceApprovalDeny())).Style(style.NoShrink(true)).OnClick(func() {
			owner.decidePluginApproval(req.ID, plugin.ApproveDeny)
		})
	})
}
