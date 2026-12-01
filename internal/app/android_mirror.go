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
	"posse/internal/androidmedia"
	"posse/internal/androidmirror"
	"posse/internal/androidvideo"
	"posse/internal/errtext"
)

const androidMirrorPath = "android:screen"

func (a *app) openAndroidMirror(w *workspace, pane int) {
	if w == nil || a.remoteHost() || pane < 0 || pane >= len(a.cols) {
		return
	}
	terminal := ""
	for _, t := range w.Terminals {
		if t.ID == a.cols[pane].active && a.isOpenTab(t) {
			terminal = t.ID
			break
		}
	}
	v := a.filesFor(w)
	for _, d := range v.docs {
		if d.android {
			if terminal != "" && d.androidTerminal != terminal {
				if s := a.androidMirror; s != nil && s.doc == d {
					s.setAgent(false)
				}
				d.androidTerminal = terminal
			}
			if i := a.colOf(docKey(d)); i >= 0 {
				if i == a.parkedPreviewCol(w) {
					a.clearParkedPreview()
				}
				a.focusColumn(w, i, false)
			}
			a.selectKey(w, docKey(d), true)
			return
		}
	}
	a.focusColumn(w, pane, false)
	old := a.currentKey(w)
	d := &fileDoc{fileDocument: &fileDocument{path: androidMirrorPath, started: true, readOnly: true}, android: true, androidTerminal: terminal, androidWorkspace: w.ID}
	v.insertDoc(d)
	if len(a.cols[pane].tabs) > 0 && a.canSplitFile(pane, sideRight) {
		a.selectKey(w, old, false)
		a.moveTab(w, docKey(d), pane, sideRight)
	} else {
		if pane == a.parkedPreviewCol(w) {
			a.clearParkedPreview()
		}
		a.selectKey(w, docKey(d), true)
	}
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
	invalidate                 func()
	toolbar                    androidToolbarState
	tools                      androidDeviceTools
	screenMon                  androidScreenMonitor
	preview                    *androidSavedPreview
	previewDragging            bool
	dropBusy                   bool
	qualityDraft               *androidQualityDraft
	quality                    androidQuality
	deviceSession              atomic.Pointer[androidmirror.Session]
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
	doc                        *fileDoc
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

func (s *androidMirrorStream) setStatus(text string) {
	if s == nil {
		return
	}
	now := time.Now()
	s.status = text
	s.statusUntil = now.Add(androidStatusVisible)
	s.lastStatusAt = now
	if s.invalidate != nil {
		s.invalidate()
	}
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

func (a *app) finishAndroidMirrors() {
	// 退出钩子在事件循环停止后运行；提前取消窗口上下文，让已关闭分栏的录屏也能封装完毕。
	if a.hosts != nil {
		a.hosts.cancel()
	}
	a.androidStreams.Wait()
}

func (a *app) androidKeepAliveWhenOccluded(s *androidMirrorStream) bool {
	if s == nil || !s.drawn || (a.win != nil && (!a.windowShown() || mygo.App.IsHidden())) {
		return false
	}
	if s.agent {
		return true
	}
	_, recording := a.androidMediaStatus(s)
	return recording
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

func (a *app) stopAndroidMirror() {
	s := a.androidMirror
	if s == nil {
		return
	}
	a.androidMirror = nil
	s.tools.close()
	s.clipSync.stop()
	s.toolbar.close(a)
	s.cancel()
	s.displayedFrame = nil
	s.preview = nil
	s.previewDragging = false
	s.dropBusy = false
	s.idle.Stop()
	s.bitmap = nil
	s.latest.Store(nil)
}

func (a *app) startAndroidMirror(d *fileDoc, id string, control bool) *androidMirrorStream {
	if id == "" {
		id = d.androidDevice
	}
	var toolbar androidToolbarState
	var prevBitmap *ui.Bitmap
	var prevFrame *androidPicture
	if previous := a.androidMirror; previous != nil && previous.doc == d && previous.deviceID == id {
		toolbar.originalSize, toolbar.pixelScale = previous.toolbar.originalSize, previous.toolbar.pixelScale
		toolbar.previousPin, toolbar.pinChanged = previous.toolbar.previousPin, previous.toolbar.pinChanged
		// 同一分栏只重建 USB 连接，保留上一帧垫底避免重连骤黑闪屏，置顶仍属于这个分栏。
		prevBitmap = previous.bitmap
		prevFrame = previous.displayedFrame
		previous.toolbar.pinChanged = false
	}
	a.stopAndroidMirror()
	ctx, cancel := context.WithCancel(a.windowContext())
	s := &androidMirrorStream{toolbar: toolbar, doc: d, request: a.request(), cancel: cancel, done: ctx.Done(), deviceID: id, choices: make(chan string, 1), seen: time.Now(), preferences: a.state.AndroidMirrors, invalidate: a.win.Invalidate, control: control, inputs: newAndroidInputs(), bitmap: prevBitmap, displayedFrame: prevFrame}
	s.idle = time.AfterFunc(androidMirrorIdle, func() {
		a.update(func() {
			if a.androidMirror == s && time.Since(s.seen) >= androidMirrorIdle {
				if a.androidKeepAliveWhenOccluded(s) {
					s.idle.Reset(androidMirrorIdle)
					return
				}
				a.stopAndroidMirror()
			}
		})
	})
	a.androidMirror = s
	a.windowOwner().androidStreams.Go(func() {
		defer cancel()
		err := a.streamAndroid(ctx, s, id)
		if err != nil && ctx.Err() == nil {
			a.update(func() {
				if a.androidMirror == s {
					s.err, s.ready, s.bitmap = err, false, nil
					s.toolbar.setMenuFocus(a, false)
					s.displayedFrame = nil
					s.latest.Store(nil)
					s.phone = androidControlView{}
				}
			})
		}
	})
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
	var available []androidmirror.Device
	for _, device := range devices {
		if device.State == "device" {
			available = append(available, device)
		}
	}
	if len(available) == 0 {
		return errors.New("connect an Android device via USB and allow USB debugging")
	}
	if id == "" && len(available) == 1 {
		id = available[0].ID
	}
	if id == "" {
		a.update(func() {
			if a.androidMirror == s {
				s.devices = available
			}
		})
		select {
		case <-ctx.Done():
			return ctx.Err()
		case id = <-s.choices:
		}
	}
	idx := slices.IndexFunc(available, func(d androidmirror.Device) bool { return d.ID == id })
	if idx < 0 {
		return errors.New("the selected Android device is offline")
	}
	device := available[idx]
	prefs := resolveAndroidPreference(s.preferences, id)
	client.Video = prefs.quality().options()
	s.feedback.Store(int32(*prefs.Feedback))
	a.update(func() {
		if a.androidMirror == s {
			s.deviceName = cmp.Or(device.Name, id)
			s.deviceID = id
			s.doc.androidDevice = id
			s.doc.androidDeviceName = s.deviceName
			s.devices = nil
			s.quality = prefs.quality()
		}
	})
	session, err := client.Open(ctx, id, s.control)
	if err != nil {
		return err
	}
	defer session.Close()
	s.deviceSession.Store(session)
	defer s.deviceSession.Store(nil)
	media := androidmedia.New(ctx, client, id)
	media.SetVolume(*prefs.Volume)
	s.media.Store(media)
	defer func() {
		s.media.Store(nil)
		if err := media.Close(); err != nil {
			a.update(func() { a.err = errtext.Text(err) })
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
					a.update(func() {
						if a.androidMirror == s {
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
	a.update(func() {
		if a.androidMirror == s {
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
				a.win.Invalidate()
			}
		}
	}
}

func (a *app) androidMirrorView(c *ui.Context, d *fileDoc) {
	s := a.androidMirror
	visible := a.win == nil || a.windowShown() && !mygo.App.IsHidden()
	if !visible {
		return
	}
	if s != nil && (s.doc != d || !s.request.current()) {
		a.stopAndroidMirror()
		s = nil
	}
	if s == nil && a.win != nil {
		s = a.startAndroidMirror(d, "", a.request().canWrite())
	}
	if s != nil {
		s.drawn, s.seen = true, time.Now()
		s.idle.Reset(androidMirrorIdle)
		c.After(androidMirrorIdle / 2)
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
		return
	}
	ui.Text(c, L(c).AndroidMirrorWaiting()).FontSize(fsBody)
}
