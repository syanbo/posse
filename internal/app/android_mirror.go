package app

import (
	"cmp"
	"context"
	"errors"
	"image"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"posse/internal/androidassets"
	"posse/internal/androiddevice"
	"posse/internal/androidmedia"
	"posse/internal/androidmirror"
	"posse/internal/androidui"
	"posse/internal/androidvideo"
	"posse/internal/errtext"
)

var (
	errAndroidNoDevice     = errors.New("no Android device detected")
	errAndroidUnauthorized = errors.New("allow USB debugging on the Android device")
	errAndroidOffline      = errors.New("the selected Android device is offline")
	errAndroidDisconnected = errors.New("the selected Android device is disconnected")
)

func isAndroidAutoReconnectErr(err error) bool {
	return errors.Is(err, errAndroidNoDevice) ||
		errors.Is(err, errAndroidUnauthorized) ||
		errors.Is(err, errAndroidOffline) ||
		errors.Is(err, errAndroidDisconnected)
}

type androidPicture struct {
	image      *image.RGBA
	generation uint64
}

// 同一窗口多次重连时，旧截图也不能和新会话恰好同尺寸就恢复输入。
var androidScreenGeneration = func() *atomic.Uint64 {
	n := new(atomic.Uint64)
	n.Store(uint64(time.Now().UnixMilli()))
	return n
}()

type androidMirrorStream struct {
	clipSync                   androidClipboardSync
	preferences                map[string]androidPreference
	settings                   *androidPreferenceForm
	touchMark                  atomic.Pointer[androidTouchMark]
	agentCursor                atomic.Pointer[androidAgentCursor]
	feedback                   atomic.Int32
	invalidateFn               atomic.Pointer[func()]
	detachedFlag               atomic.Bool
	physSize                   atomic.Pointer[image.Point]
	choosing                   bool
	toolbar                    androidToolbarState
	tools                      androidDeviceTools
	screenMon                  androidScreenMonitor
	preview                    *androidSavedPreview
	previewDragging            bool
	dropBusy                   bool
	qualityDraft               *androidQualityDraft
	quality                    androidQuality
	deviceSession              atomic.Pointer[androidmirror.Session]
	uiDaemon                   atomic.Pointer[androiddevice.HierarchyDaemon]
	uiSnapshots                androidui.SnapshotStore
	media                      atomic.Pointer[androidmedia.Media]
	mediaBusy                  bool
	decoded                    atomic.Uint64
	presented                  uint64
	sampleAt                   time.Time
	lastDecoded, lastPresented uint64
	decodedFPS, presentedFPS   int
	agent                      bool
	agentAction                sync.Mutex
	writerEpoch                atomic.Uint64
	displayedFrame             *androidPicture
	done                       <-chan struct{}
	detachedWin                *androidDetachedWindow
	boundWorkspace             string
	boundTerminal              string
	request                    appRequest
	cancel                     context.CancelFunc
	choices                    chan string
	devices                    []androidmirror.Device
	deviceName                 string
	deviceID                   string
	control, ready             bool
	inputs                     androidInputs
	phone                      androidControlView
	latest                     atomic.Pointer[androidPicture]
	generation                 atomic.Uint64
	shown                      uint64
	bitmap                     *ui.Bitmap
	err                        error
	status                     string
	statusUntil                time.Time
	lastStatusAt               time.Time
	recordStart                time.Time
	recordPath                 string
	recordThumb                *image.RGBA
	drawn                      bool
	idle                       *time.Timer
	seen                       time.Time
}

const (
	androidMirrorIdle     = 3 * time.Second
	androidStatusVisible  = 3 * time.Second
	androidStatusThrottle = 100 * time.Millisecond
)

func (s *androidMirrorStream) setInvalidate(fn func()) {
	if s == nil {
		return
	}
	if fn == nil {
		s.invalidateFn.Store(nil)
		return
	}
	s.invalidateFn.Store(&fn)
}

// triggerInvalidate 可安全在任意后台协程调用，避免与窗口弹出/吸回产生数据竞争。
func (s *androidMirrorStream) triggerInvalidate() {
	if s == nil {
		return
	}
	if p := s.invalidateFn.Load(); p != nil && *p != nil {
		(*p)()
	}
}

func (s *androidMirrorStream) detached() bool {
	return s != nil && s.detachedFlag.Load()
}

func (s *androidMirrorStream) setDetachedWin(slot *androidDetachedWindow) {
	if s == nil {
		return
	}
	s.detachedWin = slot
	s.detachedFlag.Store(slot != nil)
}

func (s *androidMirrorStream) streamCurrent(a *app) bool {
	if s == nil {
		return false
	}
	// 本机弹出独立窗口独立于主窗远端主机切换与 viewGeneration，切到远端主机时不断流。
	if s.detached() && s.request.host == nil {
		return true
	}
	return s.request.current()
}

func (s *androidMirrorStream) streamCanWrite() bool {
	if s == nil {
		return false
	}
	if s.detached() && s.request.host == nil {
		return true
	}
	return s.request.canWrite()
}

func (s *androidMirrorStream) hostWindow(a *app) *mygo.Window {
	if s != nil && s.detachedWin != nil {
		return s.detachedWin.win
	}
	return a.windowOwner().win
}

func (s *androidMirrorStream) visible(a *app) bool {
	if s == nil {
		return false
	}
	if s.detachedWin != nil {
		return s.detachedWin.shown && (s.detachedWin.win == nil || !mygo.App.IsHidden())
	}
	owner := a.windowOwner()
	return !a.remoteHost() && (owner.win == nil || owner.windowShown() && !mygo.App.IsHidden())
}

func (s *androidMirrorStream) focused(a *app) bool {
	if s == nil {
		return false
	}
	w := s.hostWindow(a)
	return w == nil || w.IsFocused()
}

func (s *androidMirrorStream) notify(a *app) {
	if s == nil {
		return
	}
	if p := s.invalidateFn.Load(); p != nil && *p != nil {
		(*p)()
		return
	}
	if w := s.hostWindow(a); w != nil {
		w.Invalidate()
	}
}

func (s *androidMirrorStream) setStatus(text string) {
	if s == nil {
		return
	}
	now := time.Now()
	s.status = text
	s.statusUntil = now.Add(androidStatusVisible)
	s.lastStatusAt = now
	s.triggerInvalidate()
}

func (s *androidMirrorStream) setStatusThrottled(text string) {
	if s == nil {
		return
	}
	if time.Since(s.lastStatusAt) < androidStatusThrottle {
		return
	}
	s.setStatus(text)
}

func (a *app) isAndroidStreamActive(s *androidMirrorStream) bool {
	if s == nil {
		return false
	}
	owner := a.windowOwner()
	if owner.androidMirror == s {
		return true
	}
	for _, slot := range owner.androidWindows {
		if slot.stream == s {
			return true
		}
	}
	return false
}

func (a *app) allAndroidStreams() []*androidMirrorStream {
	owner := a.windowOwner()
	out := make([]*androidMirrorStream, 0, 1+len(owner.androidWindows))
	if owner.androidMirror != nil {
		out = append(out, owner.androidMirror)
	}
	for _, slot := range owner.androidWindows {
		if slot.stream != nil {
			out = append(out, slot.stream)
		}
	}
	return out
}

func (a *app) findAndroidStreamByDevice(id string) *androidMirrorStream {
	if id == "" {
		return nil
	}
	for _, s := range a.allAndroidStreams() {
		if s.deviceID == id {
			return s
		}
	}
	return nil
}

func (a *app) findAndroidStreamByTerminal(termID string) *androidMirrorStream {
	if termID == "" {
		return nil
	}
	var fallback *androidMirrorStream
	for _, s := range a.allAndroidStreams() {
		if s.boundTerminal != termID {
			continue
		}
		if s.agent {
			return s
		}
		if fallback == nil {
			fallback = s
		}
	}
	return fallback
}

func (a *app) updateAndroid(s *androidMirrorStream, fn func()) {
	owner := a.windowOwner()
	owner.update(func() {
		fn()
		if s != nil && s.detachedWin != nil && s.detachedWin.win != nil {
			s.detachedWin.win.Invalidate()
		}
	})
}

func (a *app) releaseAndroidStream(s *androidMirrorStream) {
	if s == nil {
		return
	}
	owner := a.windowOwner()
	s.tools.close()
	s.clipSync.stop()
	s.toolbar.close(owner, s)
	if d := s.uiDaemon.Swap(nil); d != nil {
		// 异步回收 DEX 守护与远端临时文件，避免阻塞 UI 主线程。
		owner.androidStreams.Go(func() { _ = d.Close() })
	}
	s.uiSnapshots.Clear()
	if s.cancel != nil {
		s.cancel()
	}
	s.displayedFrame = nil
	s.preview = nil
	s.previewDragging = false
	s.dropBusy = false
	if s.idle != nil {
		s.idle.Stop()
	}
	s.bitmap = nil
	s.latest.Store(nil)
}

func (a *app) stopAndroidStream(s *androidMirrorStream) {
	if s == nil {
		return
	}
	owner := a.windowOwner()
	if owner.androidMirror == s {
		owner.androidMirror = nil
		owner.releaseAndroidStream(s)
		if owner.win != nil {
			owner.win.Invalidate()
		}
		return
	}
	if slot := s.detachedWin; slot != nil {
		slot.stream = nil
		// 独立窗口即将关闭销毁，只清置顶标记，避免 detachedWin 置空后误还原主窗口的置顶状态。
		s.toolbar.pinChanged = false
		owner.androidWindows = slices.DeleteFunc(owner.androidWindows, func(x *androidDetachedWindow) bool {
			return x == slot
		})
		owner.releaseAndroidStream(s)
		s.setDetachedWin(nil)
		if slot.win != nil && !slot.closing {
			slot.closing = true
			slot.win.Close()
		}
		if owner.win != nil {
			owner.win.Invalidate()
		}
		return
	}
	owner.releaseAndroidStream(s)
}

func (a *app) stopAndroidMirror() {
	owner := a.windowOwner()
	if owner.androidMirror != nil {
		owner.stopAndroidStream(owner.androidMirror)
	}
}

func (a *app) stopAndroidMirrorIfIdle() {
	owner := a.windowOwner()
	if owner.androidMirror != nil && !owner.androidMustKeepAlive(owner.androidMirror) {
		owner.stopAndroidStream(owner.androidMirror)
	}
}

func (a *app) stopAllAndroidMirrors() {
	owner := a.windowOwner()
	owner.resolveAndroidAuth(androidAuthDeny)
	owner.stopAndroidMirror()
	for _, slot := range slices.Clone(owner.androidWindows) {
		if slot.stream != nil {
			owner.stopAndroidStream(slot.stream)
		} else if slot.win != nil && !slot.closing {
			slot.closing = true
			slot.win.Close()
		}
	}
	owner.androidWindows = nil
}

func (a *app) finishAndroidMirrors() {
	// 退出钩子在事件循环停止后运行；提前取消窗口上下文，让录屏也能封装完毕。
	a.stopAllAndroidMirrors()
	if a.hosts != nil {
		a.hosts.cancel()
	}
	a.androidStreams.Wait()
}

// androidMustKeepAlive 报告流当前是否处于会话后台操控或录屏中；满足时隐藏/最小化/遮挡均不得停流。
func (a *app) androidMustKeepAlive(s *androidMirrorStream) bool {
	if s == nil {
		return false
	}
	if s.agent {
		return true
	}
	_, recording := a.androidMediaStatus(s)
	return recording
}

func (a *app) androidKeepAliveWhenOccluded(s *androidMirrorStream) bool {
	return a.androidMustKeepAlive(s)
}

func (s *androidMirrorStream) takeLatestFrame() {
	if p := s.latest.Swap(nil); p != nil {
		if s.bitmap == nil {
			s.bitmap = ui.NewBitmap(p.image)
		} else {
			s.bitmap.Update(p.image)
		}
		s.shown = p.generation
		s.displayedFrame = p
		s.presented++
	}
}

// openAndroidDevice 打开或聚焦指定 Android 设备：
// 1. 若该设备已在停靠栏或独立窗口打开，直接前置聚焦并按需换绑终端；
// 2. 若主窗最右侧尚无停靠设备，默认在最右侧全局停靠栏打开；
// 3. 若最右侧已停靠其他设备，自动为新设备打开独立窗口，支持多机并开。
func (a *app) openAndroidDevice(deviceID, wsID, termID string) {
	a.openAndroidDeviceMode(deviceID, wsID, termID, true)
}

func (a *app) openAndroidDeviceMode(deviceID, wsID, termID string, rebind bool) {
	if a.remoteHost() {
		return
	}
	owner := a.windowOwner()
	if deviceID == "" {
		if ready := readyAndroidDevices(a.androidDevices().devices); len(ready) == 1 {
			deviceID = ready[0].ID
		}
	}
	if existing := a.findAndroidStreamByDevice(deviceID); existing != nil {
		if rebind && termID != "" && existing.boundTerminal != termID {
			existing.setAgent(false)
			existing.boundTerminal = termID
			existing.boundWorkspace = wsID
		}
		if existing.err != nil && owner.win != nil {
			a.restartAndroidStream(existing, existing.deviceID, a.request().canWrite())
		} else {
			existing.notify(a)
		}
		if existing.detachedWin != nil && existing.detachedWin.win != nil {
			existing.detachedWin.win.Show()
			existing.detachedWin.win.Focus()
		}
		return
	}
	if deviceID == "" && owner.androidMirror != nil {
		if rebind && termID != "" && owner.androidMirror.boundTerminal != termID {
			owner.androidMirror.setAgent(false)
			owner.androidMirror.boundTerminal = termID
			owner.androidMirror.boundWorkspace = wsID
		}
		if owner.androidMirror.err != nil && owner.win != nil {
			a.restartAndroidStream(owner.androidMirror, "", a.request().canWrite())
		}
		owner.androidMirror.notify(a)
		return
	}
	control := a.request().canWrite()
	// 若最右侧停靠栏当前停在未选设备/无设备报错占位，直接复用该停靠栏而非另开独立窗。
	if owner.androidMirror == nil || owner.androidMirror.deviceID == "" {
		a.startAndroidStream(nil, deviceID, control, wsID, termID)
		return
	}
	hintTitle := deviceID
	if dev, ok := a.findTrackedAndroidDevice(deviceID); ok {
		hintTitle = dev.DisplayName()
	}
	slot := owner.openDetachedAndroidSlot(nil, deviceID, hintTitle)
	s := a.startAndroidStream(slot, deviceID, control, wsID, termID)
	if slot.win != nil {
		slot.win.SetTitle(cmp.Or(s.deviceName, s.deviceID, appL().AndroidMirrorTitle()))
		slot.win.Show()
		slot.win.Focus()
	}
}

func (a *app) restartAndroidStream(s *androidMirrorStream, id string, control bool) *androidMirrorStream {
	if s == nil {
		return nil
	}
	return a.startAndroidStream(s.detachedWin, id, control, s.boundWorkspace, s.boundTerminal)
}

func (a *app) startAndroidStream(slot *androidDetachedWindow, id string, control bool, wsID, termID string) *androidMirrorStream {
	owner := a.windowOwner()
	var previous *androidMirrorStream
	if slot != nil {
		previous = slot.stream
	} else {
		previous = owner.androidMirror
	}
	var toolbar androidToolbarState
	var prevBitmap *ui.Bitmap
	var prevFrame *androidPicture
	if previous != nil && previous.deviceID == id && id != "" {
		toolbar.originalSize, toolbar.pixelScale = previous.toolbar.originalSize, previous.toolbar.pixelScale
		toolbar.previousPin, toolbar.pinChanged = previous.toolbar.previousPin, previous.toolbar.pinChanged
		// 同一槽位只重建设备连接，保留上一帧垫底避免重连骤黑闪屏，置顶仍属于这个窗口。
		prevBitmap = previous.bitmap
		prevFrame = previous.displayedFrame
		previous.toolbar.pinChanged = false
	}
	if previous != nil {
		if slot != nil {
			slot.stream = nil
		} else {
			owner.androidMirror = nil
		}
		owner.releaseAndroidStream(previous)
	}
	deviceName := ""
	if dev, ok := a.findTrackedAndroidDevice(id); ok {
		deviceName = dev.DisplayName()
	} else if previous != nil && previous.deviceID == id {
		deviceName = previous.deviceName
	}
	var inv func()
	if slot != nil && slot.win != nil {
		inv = slot.win.Invalidate
	} else if owner.win != nil {
		inv = owner.win.Invalidate
	}
	ctx, cancel := context.WithCancel(owner.windowContext())
	s := &androidMirrorStream{
		toolbar:        toolbar,
		detachedWin:    slot,
		boundWorkspace: wsID,
		boundTerminal:  termID,
		request:        a.request(),
		cancel:         cancel,
		done:           ctx.Done(),
		deviceID:       id,
		deviceName:     deviceName,
		choices:        make(chan string, 1),
		seen:           time.Now(),
		preferences:    owner.state.AndroidMirrors,
		control:        control,
		inputs:         newAndroidInputs(),
		bitmap:         prevBitmap,
		displayedFrame: prevFrame,
	}
	s.detachedFlag.Store(slot != nil)
	s.setInvalidate(inv)
	s.idle = time.AfterFunc(androidMirrorIdle, func() {
		if s.detached() {
			return
		}
		owner.updateAndroid(s, func() {
			if !owner.isAndroidStreamActive(s) || s.detached() {
				return
			}
			if time.Since(s.seen) >= androidMirrorIdle {
				if owner.androidKeepAliveWhenOccluded(s) {
					s.idle.Reset(androidMirrorIdle)
					return
				}
				owner.stopAndroidStream(s)
			}
		})
	})
	if slot != nil {
		s.idle.Stop()
	}
	if slot != nil {
		slot.stream = s
		if slot.win != nil {
			slot.win.SetTitle(cmp.Or(s.deviceName, s.deviceID, appL().AndroidMirrorTitle()))
			slot.win.Invalidate()
		}
	} else {
		owner.androidMirror = s
		if owner.win != nil {
			owner.win.Invalidate()
		}
	}
	if owner.win != nil {
		owner.androidStreams.Go(func() {
			defer cancel()
			err := owner.streamAndroid(ctx, s, id)
			if err != nil && ctx.Err() == nil {
				owner.updateAndroid(s, func() {
					if owner.isAndroidStreamActive(s) {
						s.err, s.ready, s.bitmap = err, false, nil
						s.toolbar.setMenuFocus(owner, false)
						s.displayedFrame = nil
						s.latest.Store(nil)
						s.phone = androidControlView{}
					}
				})
			}
		})
	}
	return s
}

func (a *app) streamAndroid(ctx context.Context, s *androidMirrorStream, id string) error {
	adb, server, err := androidassets.Paths()
	if err != nil {
		return err
	}
	client := androidmirror.Client{ADBPath: adb, ServerPath: server}
	devices, err := client.Devices(ctx)
	if err != nil {
		return err
	}
	a.updateAndroid(s, func() {
		st := a.androidDevices()
		if len(st.devices) == 0 && len(devices) > 0 {
			st.devices = sortAndroidDevices(devices)
		}
	})
	var available []androidmirror.Device
	var hasUnauthorized, hasOffline bool
	for _, device := range devices {
		switch {
		case device.Ready():
			available = append(available, device)
		case device.Unauthorized():
			hasUnauthorized = true
		case device.Offline():
			hasOffline = true
		}
	}
	if id != "" {
		idx := slices.IndexFunc(devices, func(d androidmirror.Device) bool { return d.ID == id })
		if idx < 0 {
			return errAndroidDisconnected
		}
		switch {
		case devices[idx].Unauthorized():
			return errAndroidUnauthorized
		case devices[idx].Offline():
			return errAndroidOffline
		case !devices[idx].Ready():
			return errAndroidOffline
		}
	} else {
		if len(available) == 0 {
			switch {
			case hasUnauthorized:
				return errAndroidUnauthorized
			case hasOffline:
				return errAndroidOffline
			default:
				return errAndroidNoDevice
			}
		}
		if len(available) == 1 {
			id = available[0].ID
		} else {
			a.updateAndroid(s, func() {
				if a.isAndroidStreamActive(s) {
					s.choosing = true
					s.devices = available
				}
			})
			select {
			case <-ctx.Done():
				return ctx.Err()
			case id = <-s.choices:
			}
			a.updateAndroid(s, func() {
				if a.isAndroidStreamActive(s) {
					s.choosing = false
				}
			})
		}
	}
	idx := slices.IndexFunc(available, func(d androidmirror.Device) bool { return d.ID == id })
	if idx < 0 {
		// 选机过程中目标可能已拔线或离线，再核对一次实时状态给出准确提示。
		if fresh, ferr := client.Devices(ctx); ferr == nil {
			if fi := slices.IndexFunc(fresh, func(d androidmirror.Device) bool { return d.ID == id }); fi >= 0 {
				if fresh[fi].Ready() {
					available = append(available, fresh[fi])
					idx = len(available) - 1
				} else if fresh[fi].Unauthorized() {
					return errAndroidUnauthorized
				} else {
					return errAndroidOffline
				}
			}
		}
		if idx < 0 {
			return errAndroidDisconnected
		}
	}
	device := available[idx]
	prefs := resolveAndroidPreference(s.preferences, id)
	client.Video = prefs.quality().options()
	s.feedback.Store(int32(*prefs.Feedback))
	a.updateAndroid(s, func() {
		if a.isAndroidStreamActive(s) {
			s.deviceName = device.DisplayName()
			s.deviceID = id
			s.devices = nil
			s.quality = prefs.quality()
			if s.detachedWin != nil && s.detachedWin.win != nil {
				s.detachedWin.win.SetTitle(s.deviceName)
			}
		}
	})
	session, err := client.Open(ctx, id, s.control)
	if err != nil {
		return err
	}
	defer session.Close()
	s.deviceSession.Store(session)
	defer s.deviceSession.Store(nil)
	uiDaemon := androiddevice.NewHierarchyDaemon(client, id)
	s.uiDaemon.Store(uiDaemon)
	defer func() {
		if d := s.uiDaemon.Swap(nil); d != nil {
			_ = d.Close()
		}
	}()
	media := androidmedia.New(ctx, client, id)
	media.SetVolume(*prefs.Volume)
	s.media.Store(media)
	defer func() {
		s.media.Store(nil)
		if err := media.Close(); err != nil {
			a.updateAndroid(s, func() { a.err = errtext.Text(err) })
		}
	}()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case err, ok := <-media.Notices():
				if !ok {
					return
				}
				if err != nil {
					a.updateAndroid(s, func() {
						if a.isAndroidStreamActive(s) {
							a.err = errtext.Text(err)
						}
					})
				}
			}
		}
	}()
	decoder, err := androidvideo.NewDecoder()
	if err != nil {
		return err
	}
	defer decoder.Close()
	a.updateAndroid(s, func() {
		if a.isAndroidStreamActive(s) {
			s.ready = true
			a.setAndroidClipboardMode(s, *prefs.Clipboard)
			if *prefs.Audio && !*prefs.Mute {
				a.runAndroidMedia(s, func(m *androidmedia.Media) error { return m.SetPlayback(true) })
			}
		}
	})
	writeCtx, stopWrites := context.WithCancel(ctx)
	defer stopWrites()
	writeErr := make(chan error, 1)
	if s.control {
		go func() {
			err := s.writeInputs(writeCtx, session)
			writeErr <- err
			if err != nil {
				session.Close()
			}
		}()
	}
	for {
		p, err := session.Next()
		if err != nil {
			select {
			case reason := <-writeErr:
				if reason != nil {
					return reason
				}
			default:
			}
			return err
		}
		if len(p.Data) == 0 {
			s.generation.Store(androidScreenGeneration.Add(1))
			s.uiSnapshots.Clear()
			s.physSize.Store(nil)
			if s.control {
				s.inputs.add(androidInput{kind: androidReset, size: image.Pt(p.Width, p.Height)})
			}
			continue
		}
		frame, err := decoder.Decode(p.Data)
		if err != nil {
			return err
		}
		if frame != nil && ctx.Err() == nil {
			a.observeAndroidFrame(s, frame, time.Now())
			recordFrame := frame
			if mark := s.touchMark.Load(); mark != nil && s.feedback.Load() != feedbackOff {
				if _, rec := media.Status(); rec && mark.visible(s.generation.Load(), time.Now()) {
					recordFrame = mark.recordFrame(frame)
				}
			}
			media.Frame(recordFrame, p.PTS)
			s.decoded.Add(1)
			if s.latest.Swap(&androidPicture{image: frame, generation: s.generation.Load()}) == nil {
				s.triggerInvalidate()
			}
		}
	}
}

func (a *app) androidStreamView(c *ui.Context, s *androidMirrorStream) {
	if s == nil {
		return
	}
	if !s.visible(a) {
		return
	}
	if !s.streamCurrent(a) {
		a.stopAndroidStream(s)
		return
	}
	s.drawn, s.seen = true, time.Now()
	if s.idle != nil && !s.detached() {
		s.idle.Reset(androidMirrorIdle)
		c.After(androidMirrorIdle / 2)
	}
	s.takeLatestFrame()
	now := c.Now()
	elapsed := now.Sub(s.sampleAt)
	if s.sampleAt.IsZero() || elapsed >= time.Second {
		decoded := s.decoded.Load()
		if !s.sampleAt.IsZero() {
			s.decodedFPS = int(math.Round(float64(decoded-s.lastDecoded) / elapsed.Seconds()))
			s.presentedFPS = int(math.Round(float64(s.presented-s.lastPresented) / elapsed.Seconds()))
			a.tickAndroidScreenIdle(s)
		}
		s.lastDecoded, s.lastPresented, s.sampleAt = decoded, s.presented, now
	}
	a.androidControlView(c, s)
	a.androidDeviceDialog(c, s)
	a.androidQualityDialog(c, s)
	a.androidPreferenceDialog(c, s)
}
