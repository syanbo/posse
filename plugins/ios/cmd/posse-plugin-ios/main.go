// Command posse-plugin-ios is Posse's official out-of-process iOS Simulator & Device plugin.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"posse/internal/devicemedia"
	"posse/internal/deviceui"
	"posse/internal/plugin"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iossim"
)

//go:embed ios_guide.md
var iosGuide string

const (
	defaultSHMSlotCapacity = 2048 * 2048 * 4

	// 对应 third_party/mygo/internal/platform/surface.go 的 Modifiers 位掩码。
	hostModShift uint32 = 1 << 0
	hostModCtrl  uint32 = 1 << 1
	hostModAlt   uint32 = 1 << 2
	hostModSuper uint32 = 1 << 3

	hidLeftGUI uint32 = 0xE3
	hidLeftAlt uint32 = 0xE2
)

type iosSurface struct {
	id             string
	udid           string
	physical       bool
	encoderName    string
	sess           *iossim.Session
	physCap        *iosdevice.CaptureSession
	ring           *plugin.SHMRing
	shmGen         uint64
	media          *devicemedia.Media
	ctx            context.Context
	cancel         context.CancelFunc
	recordPath     string
	clipboardMode  string
	clipboardSeq   uint64
	lastClipText   string
	lastClipSentAt time.Time
	lastViewHintAt time.Time
	stateMu        sync.Mutex
	scrollMu       sync.Mutex
	scrollGen      uint64
	frameMu        sync.RWMutex
	lastW          int
	lastH          int
	lastFrame      *image.RGBA
	frameCount     atomic.Uint64
}

type iosPluginServer struct {
	conn *plugin.Conn

	mu         sync.Mutex
	logOpMu    sync.Mutex
	surfaces   map[string]*iosSurface
	snaps      map[string]*deviceui.SnapshotStore
	logStreams map[string]logStreamHandle
	simEnv     map[string]simEnvState
	nextSeq    uint64
	fps        int
	accurate   bool
}

func (s *iosPluginServer) isOCRAccurate() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.accurate
}

func main() {
	fdStr := os.Getenv("POSSE_PLUGIN_FD")
	fdNum, err := strconv.Atoi(fdStr)
	if err != nil || fdNum < 3 {
		fmt.Fprintf(os.Stderr, "posse-plugin-ios: expected POSSE_PLUGIN_FD >= 3, got %q\n", fdStr)
		os.Exit(2)
	}
	f := os.NewFile(uintptr(fdNum), "posse-plugin-fd")
	rawConn, err := net.FileConn(f)
	_ = f.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "posse-plugin-ios: attach fd %d: %v\n", fdNum, err)
		os.Exit(2)
	}

	conn := plugin.NewConn(rawConn)
	plugin.StartParentWatchdog(conn)

	srv := &iosPluginServer{
		conn:       conn,
		surfaces:   map[string]*iosSurface{},
		snaps:      map[string]*deviceui.SnapshotStore{},
		logStreams: map[string]logStreamHandle{},
		simEnv:     map[string]simEnvState{},
		fps:        60,
		accurate:   true,
	}
	srv.registerHandlers()

	if err := conn.SendHello(plugin.HelloMessage{
		ID:           plugin.OfficialIOS,
		Version:      "0.1.0",
		Capabilities: []string{"device.surface", "cli.rpc"},
	}); err != nil {
		fmt.Fprintf(os.Stderr, "posse-plugin-ios: hello failed: %v\n", err)
		os.Exit(1)
	}
	conn.StartLoop()
	stopCh := make(chan struct{})
	done := make(chan struct{})
	go func() {
		<-conn.Done()
		srv.closeAllSurfaces()
		srv.stopAllLogStreams()
		close(stopCh)
		stopMainRunLoop()
		close(done)
	}()
	runMainRunLoop(stopCh)
	<-done
}

func (s *iosPluginServer) registerHandlers() {
	s.conn.Handle("plugin.init", s.handleInit)
	s.conn.Handle("plugin.configChanged", s.handleInit)
	s.conn.Handle("plugin.shutdown", s.handleShutdown)
	s.conn.Handle("device.list", s.handleDeviceList)
	s.conn.Handle("device.boot", s.handleDeviceBoot)
	s.conn.Handle("device.shutdown", s.handleDeviceShutdown)
	s.conn.Handle("device.tool", s.handleDeviceTool)
	s.conn.Handle("surface.open", s.handleSurfaceOpen)
	s.conn.Handle("surface.close", s.handleSurfaceClose)
	s.conn.Handle("surface.input", s.handleSurfaceInput)
	s.conn.Handle("surface.toolbarAction", s.handleToolbarAction)
	s.conn.Handle("cli.exec", s.handleCLIExec)

	s.conn.OnEvent(func(event string, _ json.RawMessage) {
		if event == "surface.stopAllStreams" {
			s.closeAllSurfaces()
			s.stopAllLogStreams()
		}
	})
}

func (s *iosPluginServer) handleInit(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Settings map[string]any `json:"settings"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &p) == nil && p.Settings != nil {
		s.mu.Lock()
		if v, ok := p.Settings["captureFps"].(float64); ok && v > 0 {
			s.fps = int(v)
		}
		if v, ok := p.Settings["ocrAccurate"].(bool); ok {
			s.accurate = v
		}
		s.mu.Unlock()
	}
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleShutdown(_ context.Context, _ json.RawMessage) (any, error) {
	s.closeAllSurfaces()
	s.stopAllLogStreams()
	go func() {
		time.Sleep(20 * time.Millisecond)
		os.Exit(0)
	}()
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleDeviceList(ctx context.Context, _ json.RawMessage) (any, error) {
	devices := make([]plugin.DeviceInfo, 0, 8)
	// 1. USB 物理真机优先置顶展示（免签名即可 60fps 观看 + 研发工具箱）
	if physList, err := iosdevice.NewClient("").ListUSBDevices(ctx); err == nil {
		for _, d := range physList {
			osVer := d.OSVersion
			if osVer != "" && !strings.HasPrefix(strings.ToLower(osVer), "ios") {
				osVer = "iOS " + osVer
			}
			devices = append(devices, plugin.DeviceInfo{
				PluginID:     plugin.OfficialIOS,
				Platform:     "ios",
				ID:           d.UDID,
				Name:         d.DisplayName(),
				Model:        d.MarketingName,
				OSVersion:    osVer,
				State:        "online",
				Kind:         "usb",
				Connected:    true,
				Controllable: true,
				StateKey:     "ios-mirror-" + d.UDID,
			})
		}
	}
	// 2. 本机 iOS 模拟器
	if tc, err := iossim.DiscoverToolchain(""); err == nil {
		if sims, err := tc.ListDevices(ctx); err == nil {
			for _, d := range sims {
				state := "shutdown"
				if d.Booted() {
					state = "booted"
				}
				devices = append(devices, plugin.DeviceInfo{
					PluginID:     plugin.OfficialIOS,
					Platform:     "ios",
					ID:           d.UDID,
					Name:         d.DisplayName(),
					OSVersion:    d.Runtime,
					State:        state,
					Kind:         "simulator",
					Connected:    d.Booted(),
					Controllable: d.Booted(),
					StateKey:     "ios-mirror-" + d.UDID,
				})
			}
		}
	}
	return map[string]any{"devices": devices}, nil
}

func (s *iosPluginServer) handleDeviceBoot(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DeviceID string `json:"deviceId"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	tc, err := iossim.DiscoverToolchain("")
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	if err := tc.Boot(ctx, p.DeviceID); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleDeviceShutdown(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DeviceID string `json:"deviceId"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	tc, err := iossim.DiscoverToolchain("")
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	if err := tc.Shutdown(ctx, p.DeviceID); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleSurfaceOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var p plugin.SurfaceOpenParams
	if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	var ring *plugin.SHMRing
	var err error
	if p.SHMPath != "" {
		ring, err = plugin.OpenSHMRingByPath(p.SHMPath)
	} else {
		ring, err = plugin.CreateSHMRing("", defaultSHMSlotCapacity)
	}
	if err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}

	s.mu.Lock()
	s.nextSeq++
	sid := fmt.Sprintf("ios_%d", s.nextSeq)
	maxSide := p.MaxSize
	if maxSide <= 0 {
		maxSide = 1280
	}
	s.mu.Unlock()

	if phys, isPhys := s.findPhysicalDevice(ctx, p.DeviceID); isPhys {
		return s.openPhysicalSurface(ctx, sid, phys, maxSide, ring)
	}

	tc, err := iossim.DiscoverToolchain("")
	if err != nil {
		_ = ring.Close()
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}

	surfCtx, surfCancel := context.WithCancel(context.Background())
	media := devicemedia.New(surfCtx, nil)
	surf := &iosSurface{
		id:            sid,
		udid:          p.DeviceID,
		encoderName:   "IOSurface",
		ring:          ring,
		shmGen:        1,
		media:         media,
		ctx:           surfCtx,
		cancel:        surfCancel,
		clipboardMode: "bidirectional",
	}

	sess, err := iossim.OpenSession(ctx, tc, p.DeviceID, iossim.SessionOptions{
		MaxLongSide: maxSide,
		OnFrame: func(img *image.RGBA, _ iossim.DisplayInfo) {
			s.deliverSurfaceFrame(surf, img, time.Now().UnixNano())
		},
	})
	if err != nil {
		media.Close()
		surfCancel()
		_ = ring.Close()
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	surf.sess = sess

	s.mu.Lock()
	s.surfaces[sid] = surf
	s.mu.Unlock()

	go s.runSurfaceTelemetry(surf)

	return plugin.SurfaceOpenResult{
		SessionID:     sid,
		SHMGen:        surf.shmGen,
		ToolbarLayout: "right",
		EncoderName:   "IOSurface",
		ClipboardMode: surf.clipboardMode,
		Toolbar: []plugin.ToolbarItem{
			{ID: "home", Title: "Home", Icon: "home", Group: "nav"},
			{ID: "screenshot", Title: "Screenshot", Icon: "camera", Group: "primary"},
			{ID: "record", Title: "Record", Icon: "record", Group: "primary"},
			{ID: "lock", Title: "Lock", Icon: "lock", Group: "primary"},
			{ID: "rotate", Title: "Rotate", Icon: "rotate", Group: "primary"},
			{ID: "apps", Title: "Apps", ToolKind: "apps", Group: "overflow"},
			{ID: "logs", Title: "Live Logs", ToolKind: "logs", Group: "overflow"},
			{ID: "sim_env", Title: "Test Environment", ToolKind: "sim_env", Group: "overflow"},
			{ID: "clipboard", Title: "Clipboard", Group: "overflow"},
			{ID: "shake", Title: "Shake", Group: "overflow"},
		},
		Drop: plugin.SurfaceDropSpec{
			Enabled:    true,
			AcceptDirs: true,
		},
		SupportsPinch:     true,
		SupportsClipboard: true,
	}, nil
}

func (s *iosPluginServer) openPhysicalSurface(ctx context.Context, sid string, phys iosdevice.Device, maxSide int, ring *plugin.SHMRing) (plugin.SurfaceOpenResult, error) {
	surfCtx, surfCancel := context.WithCancel(context.Background())
	surf := &iosSurface{
		id:            sid,
		udid:          phys.UDID,
		physical:      true,
		encoderName:   "CoreMediaIO",
		ring:          ring,
		shmGen:        1,
		ctx:           surfCtx,
		cancel:        surfCancel,
		clipboardMode: "off",
	}
	var capRef atomic.Pointer[iosdevice.CaptureSession]
	surf.media = devicemedia.New(surfCtx, func(ctx context.Context) (devicemedia.AudioStream, error) {
		cs := capRef.Load()
		if cs == nil {
			return nil, errors.New("USB iPhone capture session is not ready")
		}
		return cs.OpenAudioReader(ctx)
	})
	capSess, err := iosdevice.OpenCapture(ctx, iosdevice.CaptureOptions{
		UDID:        phys.UDID,
		DeviceName:  phys.Name,
		MaxLongSide: maxSide,
		OnFrame: func(img *image.RGBA, ptsUs int64) {
			s.deliverSurfaceFrame(surf, img, ptsUs*1000)
		},
	})
	if err != nil {
		surf.media.Close()
		surfCancel()
		_ = ring.Close()
		return plugin.SurfaceOpenResult{}, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	capRef.Store(capSess)
	surf.physCap = capSess

	s.mu.Lock()
	s.surfaces[sid] = surf
	s.mu.Unlock()

	go s.runSurfaceTelemetry(surf)

	return plugin.SurfaceOpenResult{
		SessionID:     sid,
		SHMGen:        surf.shmGen,
		ToolbarLayout: "right",
		EncoderName:   "CoreMediaIO",
		SupportsAudio: capSess.HasAudio(),
		AudioVolume:   100,
		ClipboardMode: "off",
		ActionBanner: &plugin.SurfaceBanner{
			Text: "View-only (USB L1)",
			Tone: "info",
		},
		Toolbar: []plugin.ToolbarItem{
			{ID: "screenshot", Title: "Screenshot", Icon: "camera", Group: "primary"},
			{ID: "record", Title: "Record", Icon: "record", Group: "primary"},
			{ID: "audio", Title: "Audio", Icon: "audio", Group: "primary"},
			{ID: "apps", Title: "Apps", ToolKind: "apps", Group: "overflow"},
			{ID: "logs", Title: "Live Logs", ToolKind: "logs", Group: "overflow"},
			{ID: "files", Title: "Files", ToolKind: "files", Group: "overflow"},
		},
		Drop: plugin.SurfaceDropSpec{
			Enabled:    true,
			AcceptDirs: true,
		},
	}, nil
}

func (s *iosPluginServer) deliverSurfaceFrame(surf *iosSurface, img *image.RGBA, nowNs int64) {
	if img == nil {
		return
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return
	}
	surf.frameMu.Lock()
	surf.lastW, surf.lastH = w, h
	surf.lastFrame = img
	surf.frameMu.Unlock()
	surf.frameCount.Add(1)
	if surf.media != nil {
		surf.media.Frame(img, nowNs/1000)
	}
	seq, werr := surf.ring.WriteRGBA(w, h, 0, nowNs, img.Pix)
	if werr != nil {
		return
	}
	_ = s.conn.Notify("surface.frame", plugin.FrameSignal{
		SessionID: surf.id,
		SHMGen:    surf.shmGen,
		Seq:       seq,
		Width:     w,
		Height:    h,
	})
}

func (s *iosPluginServer) runSurfaceTelemetry(surf *iosSurface) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var prevFrames uint64
	var ticks int
	prevTime := time.Now()
	for {
		select {
		case <-surf.ctx.Done():
			return
		case noticeErr := <-surf.media.Notices():
			if noticeErr != nil {
				s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
					st.StatusMessage = noticeErr.Error()
				})
			}
		case now := <-ticker.C:
			ticks++
			curFrames := surf.frameCount.Load()
			dt := now.Sub(prevTime).Seconds()
			var fps float64
			if dt > 0 {
				fps = float64(curFrames-prevFrames) / dt
			}
			prevFrames = curFrames
			prevTime = now

			surf.frameMu.RLock()
			w, h := surf.lastW, surf.lastH
			surf.frameMu.RUnlock()
			_, rec := surf.media.Status()
			recSec := surf.media.RecordingElapsedSec()

			var clipText string
			var clipSeq uint64
			// 在模拟器 bidirectional / receive 模式下每 2 秒低频检查剪贴板变动并同步回 Mac（4s 回声抑制）。
			if !surf.physical && ticks%2 == 0 {
				surf.stateMu.Lock()
				mode := surf.clipboardMode
				sentAt := surf.lastClipSentAt
				prevClip := surf.lastClipText
				surf.stateMu.Unlock()
				if (mode == "bidirectional" || mode == "receive") && (sentAt.IsZero() || now.Sub(sentAt) >= 4*time.Second) {
					if tc, err := iossim.DiscoverToolchain(""); err == nil {
						pctx, pcancel := context.WithTimeout(surf.ctx, 800*time.Millisecond)
						txt, rerr := tc.ReadPasteboard(pctx, surf.udid)
						pcancel()
						if rerr == nil && txt != "" && txt != prevClip {
							surf.stateMu.Lock()
							surf.lastClipText = txt
							surf.clipboardSeq++
							clipText = txt
							clipSeq = surf.clipboardSeq
							surf.stateMu.Unlock()
						}
					}
				}
			}

			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.FPS = &fps
				st.Width = w
				st.Height = h
				st.Recording = &rec
				st.RecordingElapsedSec = recSec
				if clipSeq > 0 {
					st.ClipboardText = clipText
					st.ClipboardSeq = clipSeq
				}
			})
		}
	}
}

func (s *iosPluginServer) pushSurfaceState(surf *iosSurface, fill func(*plugin.SurfaceState)) {
	surf.stateMu.Lock()
	clipMode := surf.clipboardMode
	surf.stateMu.Unlock()
	enc := surf.encoderName
	if enc == "" {
		enc = "IOSurface"
	}
	st := plugin.SurfaceState{
		SessionID:     surf.id,
		Ready:         true,
		EncoderName:   enc,
		ClipboardMode: clipMode,
	}
	if fill != nil {
		fill(&st)
	}
	_ = s.conn.Notify("surface.state", st)
}

func (s *iosPluginServer) handleSurfaceClose(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &p)
	s.closeSurface(p.SessionID)
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleSurfaceInput(ctx context.Context, raw json.RawMessage) (any, error) {
	var in plugin.SurfaceInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	surf := s.getSurface(in.SessionID)
	if surf == nil || (!surf.physical && surf.sess == nil) {
		return nil, &plugin.RPCError{Code: "not_found", Message: "surface session not found"}
	}
	if surf.physical {
		return s.handlePhysicalSurfaceInput(ctx, surf, in)
	}

	switch in.Kind {
	case "touch":
		if in.Action == "down" {
			surf.scrollMu.Lock()
			surf.scrollGen++
			surf.scrollMu.Unlock()
		}
		var act iossim.TouchAction
		switch in.Action {
		case "down":
			act = iossim.TouchDown
		case "up", "cancel":
			act = iossim.TouchUp
		default:
			act = iossim.TouchMove
		}
		if err := surf.sess.Touch(act, in.X, in.Y, in.Width, in.Height); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}

	case "scroll":
		if in.Momentum {
			return map[string]bool{"ok": true}, nil
		}
		surf.scrollMu.Lock()
		surf.scrollGen++
		gen := surf.scrollGen
		surf.scrollMu.Unlock()
		steps := 3
		if in.Precise {
			steps = 2
		}
		dx := int(in.DeltaX * 4)
		dy := int(in.DeltaY * 4)
		go func() {
			x0, y0 := in.X, in.Y
			if x0 <= 0 {
				x0 = in.Width / 2
			}
			if y0 <= 0 {
				y0 = in.Height / 2
			}
			_ = surf.sess.Touch(iossim.TouchDown, x0, y0, in.Width, in.Height)
			for i := 1; i <= steps; i++ {
				surf.scrollMu.Lock()
				stale := surf.scrollGen != gen
				surf.scrollMu.Unlock()
				if stale {
					break
				}
				tx := x0 + dx*i/steps
				ty := y0 + dy*i/steps
				_ = surf.sess.Touch(iossim.TouchMove, tx, ty, in.Width, in.Height)
				time.Sleep(12 * time.Millisecond)
			}
			_ = surf.sess.Touch(iossim.TouchUp, x0+dx, y0+dy, in.Width, in.Height)
		}()

	case "text":
		usedHID, err := surf.sess.TypeTextFast(in.Text)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		if !usedHID {
			if err := surf.sess.PasteText(ctx, in.Text); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		}

	case "paste":
		if in.Text == "" {
			return map[string]bool{"ok": true}, nil
		}
		// 宿主在 Mac 剪贴板变动时会静默发送 Action="sync_only"，此时仅同步剪贴板绝不触发 Cmd+V。
		if in.Action == "sync_only" {
			surf.stateMu.Lock()
			mode := surf.clipboardMode
			surf.stateMu.Unlock()
			if mode != "bidirectional" && mode != "send" {
				return map[string]bool{"ok": true}, nil
			}
			tc, err := iossim.DiscoverToolchain("")
			if err == nil && tc.CopyPasteboard(ctx, surf.udid, in.Text) == nil {
				surf.stateMu.Lock()
				surf.lastClipText = in.Text
				surf.lastClipSentAt = time.Now()
				surf.stateMu.Unlock()
			}
			return map[string]bool{"ok": true}, nil
		}
		if err := surf.sess.PasteText(ctx, in.Text); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		surf.stateMu.Lock()
		surf.lastClipText = in.Text
		surf.lastClipSentAt = time.Now()
		surf.stateMu.Unlock()

	case "key":
		usage := mapKeyNameToHID(in.Key)
		if usage == 0 {
			return map[string]bool{"ok": true}, nil
		}
		mods := mapHostModsToIOSHID(in.Mods)
		if len(mods) > 0 {
			if err := surf.sess.KeyChord(mods, usage); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			// 剪切快捷键（Cmd/Ctrl+X）后主动同步模拟器剪贴板回 Mac。
			if strings.EqualFold(in.Key, "x") && in.Mods&(hostModCtrl|hostModSuper) != 0 {
				go s.pullPasteboardIfReceive(surf)
			}
		} else if err := surf.sess.Key(usage); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}

	case "drop":
		tc, err := iossim.DiscoverToolchain("")
		if err != nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
		}
		var apps, mediaPaths, certs []string
		for _, p := range in.Paths {
			ext := strings.ToLower(filepath.Ext(p))
			switch ext {
			case ".app":
				apps = append(apps, p)
			case ".png", ".jpg", ".jpeg", ".heic", ".gif", ".webp", ".mov", ".mp4", ".m4v", ".vcf":
				mediaPaths = append(mediaPaths, p)
			case ".cer", ".crt", ".pem", ".der":
				certs = append(certs, p)
			}
		}
		if len(apps) == 0 && len(mediaPaths) == 0 && len(certs) == 0 {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "drop a .app bundle, photo/video, or root certificate"}
		}
		for _, p := range apps {
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.BusyMessage = fmt.Sprintf("Installing %s…", filepath.Base(p))
				st.BusyProgress = -1
			})
			err := tc.Install(ctx, surf.udid, p)
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.BusyMessage = ""
				if err == nil {
					st.StatusMessage = fmt.Sprintf("Installed %s", filepath.Base(p))
				}
			})
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		}
		if len(mediaPaths) > 0 {
			if err := tc.AddMedia(ctx, surf.udid, mediaPaths...); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.StatusMessage = fmt.Sprintf("Added %d media item(s) to Photos", len(mediaPaths))
			})
		}
		for _, c := range certs {
			if err := tc.AddRootCert(ctx, surf.udid, c); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.StatusMessage = fmt.Sprintf("Trusted root certificate %s", filepath.Base(c))
			})
		}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleToolbarAction(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string          `json:"sessionId"`
		ActionID  string          `json:"actionId"`
		Payload   json.RawMessage `json:"payload,omitempty"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	surf := s.getSurface(p.SessionID)
	if surf == nil || (!surf.physical && surf.sess == nil) {
		return nil, &plugin.RPCError{Code: "not_found", Message: "surface session not found"}
	}
	if p.ActionID == "record" {
		return s.handleRecordAction(surf)
	}
	if p.ActionID == "audio" {
		return s.handleAudioAction(surf, p.Payload)
	}
	if p.ActionID == "screenshot" {
		surf.frameMu.RLock()
		img := surf.lastFrame
		surf.frameMu.RUnlock()
		if img == nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: "no frame captured yet"}
		}
		homeDir, _ := os.UserHomeDir()
		outDir := filepath.Join(homeDir, "Downloads", "Posse")
		_ = os.MkdirAll(outDir, 0o755)
		outPath := filepath.Join(outDir, fmt.Sprintf("iOS-%s.png", time.Now().Format("20060102-150405")))
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		return plugin.CaptureResult{
			SessionID: surf.id,
			Kind:      "screenshot",
			Path:      outPath,
			Width:     img.Bounds().Dx(),
			Height:    img.Bounds().Dy(),
		}, nil
	}
	if surf.physical {
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("action %q requires Runner L2 on physical iPhone", p.ActionID)}
	}
	tc, _ := iossim.DiscoverToolchain("")
	switch p.ActionID {
	case "home":
		return map[string]bool{"ok": true}, surf.sess.Button(iossim.ButtonHome)
	case "lock":
		return map[string]bool{"ok": true}, surf.sess.Button(iossim.ButtonLock)
	case "rotate":
		return map[string]bool{"ok": true}, tc.Rotate(ctx, surf.udid, "right")
	case "shake":
		return map[string]bool{"ok": true}, tc.Shake(ctx, surf.udid)
	case "biometrics.match":
		return map[string]bool{"ok": true}, tc.Biometrics(ctx, surf.udid, true)
	case "biometrics.fail":
		return map[string]bool{"ok": true}, tc.Biometrics(ctx, surf.udid, false)
	case "clipboard":
		return s.handleClipboardAction(ctx, tc, surf, p.Payload)
	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown action %q", p.ActionID)}
	}
}

func (s *iosPluginServer) handlePhysicalSurfaceInput(ctx context.Context, surf *iosSurface, in plugin.SurfaceInput) (any, error) {
	switch in.Kind {
	case "drop":
		cli := iosdevice.NewClient("")
		var pkgs []string
		for _, p := range in.Paths {
			ext := strings.ToLower(filepath.Ext(p))
			if ext == ".app" || ext == ".ipa" {
				pkgs = append(pkgs, p)
			}
		}
		if len(pkgs) == 0 {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "drop an .ipa or .app package to install on physical iPhone"}
		}
		for _, p := range pkgs {
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.BusyMessage = fmt.Sprintf("Installing %s…", filepath.Base(p))
				st.BusyProgress = -1
			})
			err := cli.InstallApp(ctx, surf.udid, p)
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.BusyMessage = ""
				if err == nil {
					st.StatusMessage = fmt.Sprintf("Installed %s", filepath.Base(p))
				}
			})
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		}
		return map[string]bool{"ok": true}, nil
	case "touch":
		if in.Action == "down" {
			surf.stateMu.Lock()
			notify := time.Since(surf.lastViewHintAt) >= 3*time.Second
			if notify {
				surf.lastViewHintAt = time.Now()
			}
			surf.stateMu.Unlock()
			if notify {
				s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
					st.StatusMessage = "View-only (USB L1)"
				})
			}
		}
		return map[string]bool{"ok": true}, nil
	default:
		return map[string]bool{"ok": true}, nil
	}
}

func (s *iosPluginServer) handleAudioAction(surf *iosSurface, raw json.RawMessage) (any, error) {
	if surf.media == nil || !surf.physical {
		return nil, &plugin.RPCError{Code: "unavailable", Message: "device playback audio capture is unavailable"}
	}
	var body struct {
		Enabled *bool `json:"enabled,omitempty"`
		Volume  *int  `json:"volume,omitempty"`
	}
	_ = json.Unmarshal(raw, &body)
	if body.Volume != nil {
		surf.media.SetVolume(*body.Volume)
	}
	playing, _ := surf.media.Status()
	target := playing
	if body.Enabled != nil {
		target = *body.Enabled
	} else if body.Volume == nil {
		target = !playing
	}
	if body.Enabled != nil || body.Volume == nil {
		if err := surf.media.SetPlayback(target); err != nil {
			errMsg := err.Error()
			off := false
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.AudioOn = &off
				st.AudioError = &errMsg
			})
			return nil, &plugin.RPCError{Code: "internal", Message: errMsg}
		}
	}
	playing, _ = surf.media.Status()
	vol := surf.media.Volume()
	emptyErr := ""
	s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
		st.AudioOn = &playing
		st.AudioVolume = &vol
		st.AudioError = &emptyErr
	})
	return map[string]any{"audio": playing, "volume": vol}, nil
}

func (s *iosPluginServer) handleRecordAction(surf *iosSurface) (any, error) {
	_, recording := surf.media.Status()
	if recording {
		surf.stateMu.Lock()
		outPath := surf.recordPath
		surf.recordPath = ""
		surf.stateMu.Unlock()
		if err := surf.media.StopRecording(); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		rec := false
		s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
			st.Recording = &rec
			st.RecordingElapsedSec = 0
		})
		surf.frameMu.RLock()
		w, h := surf.lastW, surf.lastH
		surf.frameMu.RUnlock()
		return plugin.CaptureResult{
			SessionID: surf.id,
			Kind:      "recording",
			Path:      outPath,
			Width:     w,
			Height:    h,
		}, nil
	}

	homeDir, _ := os.UserHomeDir()
	outDir := filepath.Join(homeDir, "Downloads", "Posse")
	_ = os.MkdirAll(outDir, 0o755)
	outPath := filepath.Join(outDir, fmt.Sprintf("iOS-%s.mov", time.Now().Format("20060102-150405")))
	if err := surf.media.StartRecording(outPath); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	surf.stateMu.Lock()
	surf.recordPath = outPath
	surf.stateMu.Unlock()
	rec := true
	s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
		st.Recording = &rec
		st.RecordingElapsedSec = 0
	})
	return map[string]any{"recording": true}, nil
}

func (s *iosPluginServer) pullPasteboardIfReceive(surf *iosSurface) {
	surf.stateMu.Lock()
	mode := surf.clipboardMode
	surf.stateMu.Unlock()
	if mode != "bidirectional" && mode != "receive" {
		return
	}
	select {
	case <-surf.ctx.Done():
		return
	case <-time.After(140 * time.Millisecond):
	}
	tc, err := iossim.DiscoverToolchain("")
	if err != nil {
		return
	}
	pctx, pcancel := context.WithTimeout(surf.ctx, 1200*time.Millisecond)
	defer pcancel()
	text, err := tc.ReadPasteboard(pctx, surf.udid)
	if err != nil || text == "" {
		return
	}
	surf.stateMu.Lock()
	if text == surf.lastClipText {
		surf.stateMu.Unlock()
		return
	}
	surf.lastClipText = text
	surf.clipboardSeq++
	seq := surf.clipboardSeq
	surf.stateMu.Unlock()
	s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
		st.ClipboardText = text
		st.ClipboardSeq = seq
	})
}

func (s *iosPluginServer) handleClipboardAction(ctx context.Context, tc iossim.Toolchain, surf *iosSurface, raw json.RawMessage) (any, error) {
	var d struct {
		Action string `json:"action"`
		Mode   string `json:"mode"`
	}
	_ = json.Unmarshal(raw, &d)
	switch d.Action {
	case "set_mode":
		switch d.Mode {
		case "bidirectional", "send", "receive", "off":
			surf.stateMu.Lock()
			surf.clipboardMode = d.Mode
			surf.stateMu.Unlock()
			s.pushSurfaceState(surf, nil)
		}
		return map[string]bool{"ok": true}, nil
	case "copy":
		// 发送 iOS Cmd+C 后拉回模拟器剪贴板到 Mac。
		_ = surf.sess.KeyChord([]uint32{hidLeftGUI}, 0x06) // Cmd+C
		time.Sleep(120 * time.Millisecond)
		fallthrough
	case "pull":
		text, err := tc.ReadPasteboard(ctx, surf.udid)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		surf.stateMu.Lock()
		surf.lastClipText = text
		surf.clipboardSeq++
		seq := surf.clipboardSeq
		surf.stateMu.Unlock()
		s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
			st.ClipboardText = text
			st.ClipboardSeq = seq
		})
		return map[string]any{"ok": true, "text": text}, nil
	default:
		return map[string]bool{"ok": true}, nil
	}
}

func (s *iosPluginServer) handleCLIExec(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Args  []string `json:"args"`
		JSON  bool     `json:"json"`
		Stdin string   `json:"stdin,omitempty"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	var outBuf, errBuf bytes.Buffer
	code := s.runIOSCLI(ctx, p.Args, p.JSON, p.Stdin, &outBuf, &errBuf)
	return map[string]any{
		"stdout":   outBuf.String(),
		"stderr":   errBuf.String(),
		"exitCode": code,
	}, nil
}

func resolveBootedSimulator(ctx context.Context, tc iossim.Toolchain, want string) (iossim.Device, error) {
	sims, err := tc.ListDevices(ctx)
	if err != nil {
		return iossim.Device{}, err
	}
	var booted []iossim.Device
	for _, d := range sims {
		if want != "" && (d.UDID == want || strings.EqualFold(d.Name, want)) {
			return d, nil
		}
		if d.Booted() {
			booted = append(booted, d)
		}
	}
	if want != "" {
		if devs, perr := iosdevice.NewClient("").ListUSBDevices(ctx); perr == nil {
			for _, p := range devs {
				if iosdevice.SameUDID(p.UDID, want) || strings.EqualFold(p.Name, want) || strings.EqualFold(p.DisplayName(), want) {
					return iossim.Device{}, fmt.Errorf("USB physical iPhone %q is currently view-only (L1); interactive UI commands require a simulator or M3 Runner", p.DisplayName())
				}
			}
		}
		return iossim.Device{}, fmt.Errorf("iOS simulator %q not found", want)
	}
	if len(booted) == 0 {
		if devs, perr := iosdevice.NewClient("").ListUSBDevices(ctx); perr == nil && len(devs) > 0 {
			return iossim.Device{}, errors.New("no booted iOS simulator found; connected USB iPhone is currently view-only (L1) and supports devices/apps/install/launch/stop/logs/crashes/pull/screenshot")
		}
		return iossim.Device{}, errors.New("no booted iOS simulator found")
	}
	return booted[0], nil
}

// mapHostModsToIOSHID 将宿主的 Ctrl/Cmd 编辑快捷键统一映射为 iOS Cmd (LeftGUI 0xE3)。
func mapHostModsToIOSHID(mods uint32) []uint32 {
	if mods == 0 {
		return nil
	}
	var out []uint32
	if mods&(hostModCtrl|hostModSuper) != 0 {
		out = append(out, hidLeftGUI)
	}
	if mods&hostModShift != 0 {
		out = append(out, iossim.HIDKeyLeftShift)
	}
	if mods&hostModAlt != 0 {
		out = append(out, hidLeftAlt)
	}
	return out
}

func mapKeyNameToHID(k string) uint32 {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case "enter", "return":
		return iossim.HIDKeyEnter
	case "escape", "esc":
		return iossim.HIDKeyEscape
	case "backspace", "del", "delete":
		return iossim.HIDKeyBackspace
	case "tab":
		return iossim.HIDKeyTab
	case "space":
		return iossim.HIDKeySpace
	case "left", "dpadleft":
		return iossim.HIDKeyLeftArrow
	case "right", "dpadright":
		return iossim.HIDKeyRightArrow
	case "up", "dpadup":
		return iossim.HIDKeyUpArrow
	case "down", "dpaddown":
		return iossim.HIDKeyDownArrow
	default:
		if len(k) == 1 {
			if u, _, ok := iossim.LookupASCIIHID(rune(k[0])); ok {
				return u
			}
		}
		return 0
	}
}

func (s *iosPluginServer) getSurface(id string) *iosSurface {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.surfaces[id]
}

func (s *iosPluginServer) closeSurface(id string) {
	s.mu.Lock()
	surf, ok := s.surfaces[id]
	delete(s.surfaces, id)
	s.mu.Unlock()
	if !ok || surf == nil {
		return
	}
	surf.cancel()
	s.stopLogStream(surf.udid)
	if surf.media != nil {
		_ = surf.media.Close()
	}
	if surf.physCap != nil {
		_ = surf.physCap.Close()
	}
	if surf.sess != nil {
		_ = surf.sess.Close()
	}
	if surf.ring != nil {
		_ = surf.ring.Close()
	}
}

func (s *iosPluginServer) closeAllSurfaces() {
	s.mu.Lock()
	list := make([]*iosSurface, 0, len(s.surfaces))
	for id, surf := range s.surfaces {
		list = append(list, surf)
		delete(s.surfaces, id)
	}
	s.mu.Unlock()
	for _, surf := range list {
		surf.cancel()
		if surf.media != nil {
			_ = surf.media.Close()
		}
		if surf.physCap != nil {
			_ = surf.physCap.Close()
		}
		if surf.sess != nil {
			_ = surf.sess.Close()
		}
		if surf.ring != nil {
			_ = surf.ring.Close()
		}
	}
}
