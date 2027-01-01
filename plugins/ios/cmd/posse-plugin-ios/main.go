// Command posse-plugin-ios is Posse's official out-of-process iOS Simulator & Device plugin.
package main

import (
	"bytes"
	"cmp"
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
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"posse/internal/devicemedia"
	"posse/internal/deviceui"
	"posse/internal/plugin"
	"posse/plugins/ios/internal/ioscond"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iosrunner"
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
	id                string
	udid              string
	physical          bool
	encoderName       string
	sess              *iossim.Session
	physCap           *iosdevice.CaptureSession
	physGest          *physicalGestureAgg
	ring              *plugin.SHMRing
	shmGen            uint64
	media             *devicemedia.Media
	ctx               context.Context
	cancel            context.CancelFunc
	recordPath        string
	clipboardMode     string
	clipboardSeq      uint64
	lastClipText      string
	lastClipSentAt    time.Time
	lastViewHintAt    time.Time
	touchFeedback     bool
	busyMessage       string
	busyProgress      float64
	lastLocked        int8 // -1=unknown, 0=unlocked, 1=locked
	lockCheckInFlight atomic.Bool
	stateMu           sync.Mutex
	frameMu           sync.RWMutex
	lastW             int
	lastH             int
	lastFrame         *image.RGBA
	lastNV12          *plugin.NV12Frame
	lastNV12Seq       uint64
	lastRGBASeq       uint64
	frameCount        atomic.Uint64

	tapMu    sync.Mutex
	tapID    string
	frameTap func(*image.RGBA, int64, int64)
	tapEOF   func(string)
}

type iosPluginServer struct {
	conn    *plugin.Conn
	runner  *iosrunner.Manager
	cond    *ioscond.Manager
	hidPool *iossim.HIDPool
	dataDir string

	mu              sync.Mutex
	logOpMu         sync.Mutex
	surfaces        map[string]*iosSurface
	snaps           map[string]*deviceui.SnapshotStore
	logStreams      map[string]logStreamHandle
	simEnv          map[string]simEnvState
	disconnectedUSB map[string]bool
	nextSeq         uint64
	fps             int
	accurate        bool

	recMu     sync.Mutex
	recorders map[string]*iosRecorder
	recByID   map[string]*iosRecorder

	// 测试可注入的底层探测钩子，为空时使用真实 Xcode 工具链与 USB 枚举。
	discoverToolchainFn func() (iossim.Toolchain, error)
	listUSBDevicesFn    func(context.Context) ([]iosdevice.Device, error)
}

func (s *iosPluginServer) discoverSimToolchain() (iossim.Toolchain, error) {
	if s != nil && s.discoverToolchainFn != nil {
		return s.discoverToolchainFn()
	}
	return iossim.DiscoverToolchain("")
}

func (s *iosPluginServer) listUSBDevices(ctx context.Context) ([]iosdevice.Device, error) {
	if s != nil && s.listUSBDevicesFn != nil {
		return s.listUSBDevicesFn(ctx)
	}
	return iosdevice.NewClient("").ListUSBDevices(ctx)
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
		conn:            conn,
		runner:          iosrunner.NewManager(iosrunner.DefaultDataDir()),
		hidPool:         iossim.NewHIDPool(),
		dataDir:         os.Getenv("POSSE_PLUGIN_DATA"),
		surfaces:        map[string]*iosSurface{},
		snaps:           map[string]*deviceui.SnapshotStore{},
		logStreams:      map[string]logStreamHandle{},
		simEnv:          map[string]simEnvState{},
		disconnectedUSB: map[string]bool{},
		recorders:       map[string]*iosRecorder{},
		recByID:         map[string]*iosRecorder{},
		fps:             60,
		accurate:        true,
	}
	srv.runner.SetOnSessionStarted(srv.onRunnerSessionStarted)
	srv.runner.SetOnSessionStopped(srv.onRunnerSessionStopped)
	srv.cond = ioscond.NewManager(srv.onThrottleChanged)
	srv.initRecordings()
	srv.registerHandlers()

	if err := conn.SendHello(plugin.HelloMessage{
		ID:           plugin.OfficialIOS,
		Version:      "0.2.12",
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
		srv.stopAllRecorders()
		srv.closeAllSurfaces()
		srv.stopAllLogStreams()
		if srv.cond != nil {
			srv.cond.StopAll(context.Background())
		}
		srv.runner.CloseAll()
		srv.hidPool.CloseAll(150 * time.Millisecond)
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
	s.conn.Handle("device.connect", s.handleDeviceConnect)
	s.conn.Handle("device.disconnect", s.handleDeviceDisconnect)
	s.conn.Handle("device.tool", s.handleDeviceTool)
	s.conn.Handle("surface.open", s.handleSurfaceOpen)
	s.conn.Handle("surface.close", s.handleSurfaceClose)
	s.conn.Handle("surface.input", s.handleSurfaceInput)
	s.conn.Handle("surface.toolbarAction", s.handleToolbarAction)
	s.conn.Handle("cli.exec", s.handleCLIExec)

	s.conn.OnEvent(func(event string, _ json.RawMessage) {
		if event == "surface.stopAllStreams" {
			// closeAllSurfaces 会按 onlyIfFromUI=true 仅清理界面开启的弱网，保留 CLI/Agent 正在运行的弱网会话。
			s.closeAllSurfaces()
			s.stopAllLogStreams()
			s.runner.StopAll()
			s.hidPool.EvictIdle()
		}
	})
}

func (s *iosPluginServer) handleInit(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Settings map[string]any `json:"settings"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &p) == nil && p.Settings != nil {
		var hidMode *iossim.HIDTransportMode
		s.mu.Lock()
		if v, ok := p.Settings["captureFps"].(float64); ok && v > 0 {
			s.fps = int(v)
		}
		if v, ok := p.Settings["ocrAccurate"].(bool); ok {
			s.accurate = v
		}
		if v, ok := p.Settings["hidTransport"].(string); ok {
			m := iossim.ParseHIDTransportMode(v)
			hidMode = &m
		}
		s.mu.Unlock()
		if hidMode != nil && s.hidPool != nil {
			s.hidPool.SetMode(*hidMode)
		}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleShutdown(_ context.Context, _ json.RawMessage) (any, error) {
	s.stopAllRecorders()
	s.closeAllSurfaces()
	s.stopAllLogStreams()
	if s.cond != nil {
		s.cond.StopAll(context.Background())
	}
	s.runner.CloseAll()
	s.hidPool.CloseAll(150 * time.Millisecond)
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
		s.pruneDisconnectedUSB(physList)
		for _, d := range physList {
			osVer := d.OSVersion
			if osVer != "" && !strings.HasPrefix(strings.ToLower(osVer), "ios") {
				osVer = "iOS " + osVer
			}
			state := "online"
			connected := true
			var memKB uint64
			if s.isUSBDisconnected(d.UDID) {
				state = "disconnected"
				connected = false
			} else {
				memKB = s.physicalDeviceMemoryKB(ctx, d.UDID)
			}
			devices = append(devices, plugin.DeviceInfo{
				PluginID:     plugin.OfficialIOS,
				Platform:     "ios",
				ID:           d.UDID,
				Name:         d.DisplayName(),
				Model:        d.MarketingName,
				OSVersion:    osVer,
				State:        state,
				Kind:         "usb",
				Connected:    connected,
				Controllable: connected,
				MemoryKB:     memKB,
				StateKey:     "ios-mirror-" + d.UDID,
			})
		}
	}
	// 2. 本机 iOS 模拟器
	if tc, err := iossim.DiscoverToolchain(""); err == nil {
		if sims, err := tc.ListDevices(ctx); err == nil {
			hasBooted := false
			for _, d := range sims {
				if d.Booted() {
					hasBooted = true
					break
				}
			}
			var simMem map[string]uint64
			if hasBooted {
				simMem = collectBootedSimMemoryKB(ctx)
			}
			for _, d := range sims {
				state := "shutdown"
				var memKB uint64
				if d.Booted() {
					state = "booted"
					memKB = simMem[iosdevice.NormalizeUDID(d.UDID)] + s.deviceSurfaceMemoryBytes(d.UDID)/1024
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
					MemoryKB:     memKB,
					StateKey:     "ios-mirror-" + d.UDID,
				})
			}
		}
	}
	return map[string]any{"devices": devices}, nil
}

func (s *iosPluginServer) isUSBDisconnected(udid string) bool {
	norm := iosdevice.NormalizeUDID(udid)
	if norm == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.disconnectedUSB[norm]
}

func (s *iosPluginServer) setUSBDisconnected(udid string, disconnected bool) {
	norm := iosdevice.NormalizeUDID(udid)
	if norm == "" {
		return
	}
	s.mu.Lock()
	if s.disconnectedUSB == nil {
		s.disconnectedUSB = map[string]bool{}
	}
	if disconnected {
		s.disconnectedUSB[norm] = true
	} else {
		delete(s.disconnectedUSB, norm)
	}
	s.mu.Unlock()
}

// pruneDisconnectedUSB 清除已拔出 USB 设备的断开标记，使重新插线后自动恢复在线。
func (s *iosPluginServer) pruneDisconnectedUSB(live []iosdevice.Device) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.disconnectedUSB) == 0 {
		return
	}
	present := make(map[string]struct{}, len(live))
	for _, d := range live {
		if norm := iosdevice.NormalizeUDID(d.UDID); norm != "" {
			present[norm] = struct{}{}
		}
	}
	for norm := range s.disconnectedUSB {
		if _, ok := present[norm]; !ok {
			delete(s.disconnectedUSB, norm)
		}
	}
}

func (s *iosPluginServer) notifyDeviceChanged(deviceID string) {
	if s.conn == nil {
		return
	}
	payload := map[string]string{"pluginId": plugin.OfficialIOS}
	if deviceID != "" {
		payload["deviceId"] = deviceID
	}
	_ = s.conn.Notify("device.changed", payload)
}

// releaseDeviceResources 释放单台 iOS 设备的投屏、录屏、Runner、弱网隧道、日志流、HID 与快照缓存以回收内存。
func (s *iosPluginServer) releaseDeviceResources(udid string) {
	if strings.TrimSpace(udid) == "" {
		return
	}
	s.stopRecorderForDevice(udid, "device_disconnected")

	s.mu.Lock()
	var surfIDs []string
	for id, surf := range s.surfaces {
		if surf != nil && iosdevice.SameUDID(surf.udid, udid) {
			surfIDs = append(surfIDs, id)
		}
	}
	for k := range s.snaps {
		if iosdevice.SameUDID(k, udid) {
			delete(s.snaps, k)
		}
	}
	for k := range s.simEnv {
		if iosdevice.SameUDID(k, udid) {
			delete(s.simEnv, k)
		}
	}
	s.mu.Unlock()

	for _, id := range surfIDs {
		s.closeSurface(id)
	}
	s.stopLogStream(udid)
	if s.cond != nil {
		dctx, dcancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		_, _ = s.cond.Disable(dctx, udid, false)
		dcancel()
	}
	if s.runner != nil {
		s.runner.StopSession(udid)
	}
	if s.hidPool != nil {
		s.hidPool.Evict(udid)
	}
	debug.FreeOSMemory()
}

func (s *iosPluginServer) handleDeviceBoot(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DeviceID string `json:"deviceId"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	tc, err := s.discoverSimToolchain()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	if err := tc.Boot(ctx, p.DeviceID); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	if s.hidPool != nil {
		s.hidPool.Evict(p.DeviceID)
	}
	s.notifyDeviceChanged(p.DeviceID)
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleDeviceShutdown(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DeviceID string `json:"deviceId"`
		UDID     string `json:"udid"`
	}
	_ = json.Unmarshal(raw, &p)
	target := cmp.Or(strings.TrimSpace(p.DeviceID), strings.TrimSpace(p.UDID))
	if target == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	tc, err := s.discoverSimToolchain()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	s.releaseDeviceResources(target)
	if err := tc.Shutdown(ctx, target); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	if s.hidPool != nil {
		s.hidPool.Evict(target)
	}
	s.notifyDeviceChanged(target)
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleDeviceDisconnect(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DeviceID string `json:"deviceId"`
		UDID     string `json:"udid"`
		Addr     string `json:"addr"`
	}
	_ = json.Unmarshal(raw, &p)
	target := cmp.Or(strings.TrimSpace(p.DeviceID), strings.TrimSpace(p.UDID), strings.TrimSpace(p.Addr))
	if target == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	s.releaseDeviceResources(target)
	if phys, ok := s.findPhysicalDevice(ctx, target); ok {
		s.setUSBDisconnected(phys.UDID, true)
	} else if tc, err := s.discoverSimToolchain(); err == nil {
		if sims, serr := tc.ListDevices(ctx); serr == nil {
			for _, sim := range sims {
				if iosdevice.SameUDID(sim.UDID, target) {
					if err := tc.Shutdown(ctx, sim.UDID); err != nil {
						return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
					}
					if s.hidPool != nil {
						s.hidPool.Evict(sim.UDID)
					}
					s.notifyDeviceChanged(sim.UDID)
					return map[string]bool{"ok": true}, nil
				}
			}
		}
		s.setUSBDisconnected(target, true)
	} else {
		s.setUSBDisconnected(target, true)
	}
	s.notifyDeviceChanged(target)
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleDeviceConnect(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DeviceID string `json:"deviceId"`
		UDID     string `json:"udid"`
		Addr     string `json:"addr"`
	}
	_ = json.Unmarshal(raw, &p)
	target := cmp.Or(strings.TrimSpace(p.DeviceID), strings.TrimSpace(p.UDID), strings.TrimSpace(p.Addr))
	if target == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	s.setUSBDisconnected(target, false)
	s.notifyDeviceChanged(target)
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
		s.setUSBDisconnected(phys.UDID, false)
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
		HIDPool:     s.hidPool,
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

	fs := sess.FoldState()
	return plugin.SurfaceOpenResult{
		SessionID:     sid,
		SHMGen:        surf.shmGen,
		Foldable:      fs.Foldable,
		FoldPose:      fs.Pose,
		FoldAngle:     fs.Angle,
		FoldAxis:      fs.Axis,
		ToolbarLayout: "right",
		EncoderName:   "IOSurface",
		ClipboardMode: surf.clipboardMode,
		Toolbar: []plugin.ToolbarItem{
			{ID: "home", Title: "Home", Icon: "home", Group: "nav"},
			{ID: "recent", Title: "App Switcher", Icon: "recent", Group: "nav"},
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
		physGest:      newPhysicalGestureAgg(),
		ring:          ring,
		shmGen:        1,
		ctx:           surfCtx,
		cancel:        surfCancel,
		clipboardMode: "off",
		touchFeedback: true,
		lastLocked:    -1,
	}
	var capRef atomic.Pointer[iosdevice.CaptureSession]
	surf.media = devicemedia.New(surfCtx, func(ctx context.Context) (devicemedia.AudioStream, error) {
		cs := capRef.Load()
		if cs == nil {
			return nil, errors.New("USB iPhone capture session is not ready")
		}
		return cs.OpenAudioReader(ctx)
	})
	// 物理真机优先走原生全分辨率 NV12 管线，仅在不支持 NV12 时回落 RGBA。
	capSess, err := iosdevice.OpenCapture(ctx, iosdevice.CaptureOptions{
		UDID:        phys.UDID,
		DeviceName:  phys.Name,
		MaxLongSide: maxSide,
		OnNV12Frame: func(w, h int, matrix plugin.YUVMatrix, fullRange bool, yPlane []byte, yStride int, uvPlane []byte, uvStride int, ptsUs int64) {
			s.deliverSurfaceNV12Frame(surf, w, h, matrix, fullRange, yPlane, yStride, uvPlane, uvStride, ptsUs*1000)
		},
		OnFrame: func(img *image.RGBA, ptsUs int64) {
			s.deliverSurfaceFrame(surf, img, ptsUs*1000)
		},
	})
	if err != nil {
		surf.physGest.close()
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
	if s.cond != nil && s.cond.Status(phys.UDID).Active {
		go func() {
			select {
			case <-surf.ctx.Done():
				return
			case <-time.After(120 * time.Millisecond):
			}
			// 实时重读当前状态而非推送旧快照，避免开窗瞬间刚关闭/切档的竞态回写。
			if cur := s.cond.Status(phys.UDID); cur.Active {
				s.onThrottleChanged(phys.UDID, cur)
			}
		}()
	}

	return plugin.SurfaceOpenResult{
		SessionID:         sid,
		SHMGen:            surf.shmGen,
		ToolbarLayout:     "right",
		EncoderName:       "CoreMediaIO",
		SupportsAudio:     capSess.HasAudio(),
		SupportsPinch:     true,
		SupportsClipboard: true,
		TouchFeedback:     true,
		AudioVolume:       100,
		DeviceVolume:      -1,
		ClipboardMode:     "off",
		ActionBanner:      s.physicalActionBanner(phys.UDID),
		Toolbar: []plugin.ToolbarItem{
			{ID: "back", Title: "Back", Icon: "back", Group: "nav"},
			{ID: "home", Title: "Home", Icon: "home", Group: "nav"},
			{ID: "recent", Title: "App Switcher", Icon: "recent", Group: "nav"},
			{ID: "screenshot", Title: "Screenshot", Icon: "camera", Group: "primary"},
			{ID: "record", Title: "Record", Icon: "record", Group: "primary"},
			{ID: "audio", Title: "Audio", Icon: "audio", Group: "primary"},
			{ID: "notifications", Title: "Notifications", Icon: "notifications", Group: "primary"},
			{ID: "control_center", Title: "Control Center", Icon: "sliders", Group: "primary"},
			{ID: "fit_window", Title: "Fit Window", Icon: "fit", Group: "primary"},
			{ID: "throttle", Title: "Network Throttle", Icon: "throttle", Group: "primary"},
			{ID: "apps", Title: "Apps", ToolKind: "apps", Group: "overflow"},
			{ID: "logs", Title: "Live Logs", ToolKind: "logs", Group: "overflow"},
			{ID: "files", Title: "Files", ToolKind: "files", Group: "overflow"},
			{ID: "touch_feedback", Title: "Touch Feedback", Group: "overflow"},
			{ID: "runner", Title: "Touch Control (Runner)", ToolKind: "runner", Group: "overflow"},
		},
		Drop: plugin.SurfaceDropSpec{
			Enabled:    true,
			AcceptDirs: true,
		},
	}, nil
}

func (surf *iosSurface) ensureLatestRGBA() *image.RGBA {
	if surf == nil {
		return nil
	}
	surf.frameMu.Lock()
	defer surf.frameMu.Unlock()
	if surf.lastNV12 != nil && (surf.lastFrame == nil || surf.lastRGBASeq != surf.lastNV12Seq) {
		// 录屏与 frameTap 会将 *image.RGBA 指针异步排入编码通道，必须产出不可变新副本，不能原地覆写旧帧像素。
		surf.lastFrame = surf.lastNV12.ToRGBA(nil)
		surf.lastRGBASeq = surf.lastNV12Seq
	}
	return surf.lastFrame
}

func (surf *iosSurface) needsLiveRGBA() bool {
	if surf == nil {
		return false
	}
	if surf.media != nil {
		if _, rec := surf.media.Status(); rec {
			return true
		}
	}
	surf.tapMu.Lock()
	hasTap := surf.frameTap != nil
	surf.tapMu.Unlock()
	return hasTap
}

func (s *iosPluginServer) deliverSurfaceNV12Frame(surf *iosSurface, w, h int, matrix plugin.YUVMatrix, fullRange bool, yPlane []byte, yStride int, uvPlane []byte, uvStride int, nowNs int64) {
	if w <= 0 || h <= 0 {
		return
	}
	seq, werr := surf.ring.WriteNV12(w, h, 0, matrix, fullRange, nowNs, yPlane, yStride, uvPlane, uvStride)
	if werr != nil {
		return
	}
	dstYStride, dstUVStride, yBytes, uvBytes, total := plugin.NV12Layout(w, h)
	ch := (h + 1) / 2

	surf.frameMu.Lock()
	surf.lastW, surf.lastH = w, h
	if surf.lastNV12 == nil {
		surf.lastNV12 = &plugin.NV12Frame{}
	}
	if cap(surf.lastNV12.Data) < total {
		surf.lastNV12.Data = make([]byte, total)
	} else {
		surf.lastNV12.Data = surf.lastNV12.Data[:total]
	}
	if yStride == dstYStride {
		copy(surf.lastNV12.Data[:yBytes], yPlane[:yBytes])
	} else {
		for row := 0; row < h; row++ {
			copy(surf.lastNV12.Data[row*dstYStride:(row+1)*dstYStride], yPlane[row*yStride:row*yStride+dstYStride])
		}
	}
	uvDst := surf.lastNV12.Data[yBytes : yBytes+uvBytes]
	if uvStride == dstUVStride {
		copy(uvDst, uvPlane[:uvBytes])
	} else {
		for row := 0; row < ch; row++ {
			copy(uvDst[row*dstUVStride:(row+1)*dstUVStride], uvPlane[row*uvStride:row*uvStride+dstUVStride])
		}
	}
	surf.lastNV12.Width = w
	surf.lastNV12.Height = h
	surf.lastNV12.YStride = dstYStride
	surf.lastNV12.UVStride = dstUVStride
	surf.lastNV12.Matrix = matrix
	surf.lastNV12.FullRange = fullRange
	surf.lastNV12Seq = seq
	surf.frameMu.Unlock()

	surf.frameCount.Add(1)
	if surf.needsLiveRGBA() {
		if img := surf.ensureLatestRGBA(); img != nil {
			surf.dispatchFrame(img, nowNs/1000, time.Now().UnixNano())
			if surf.media != nil {
				surf.media.Frame(img, nowNs/1000)
			}
		}
	}
	_ = s.conn.Notify("surface.frame", plugin.FrameSignal{
		SessionID: surf.id,
		SHMGen:    surf.shmGen,
		Seq:       seq,
		Width:     w,
		Height:    h,
	})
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
	surf.dispatchFrame(img, nowNs/1000, time.Now().UnixNano())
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
	type telemetrySnap struct {
		valid       bool
		fpsInt      int
		w, h        int
		rec         bool
		recSec      int
		clipSeq     uint64
		foldPose    string
		foldAxis    string
		foldAngle10 int
		throttleKey string
	}
	var lastSnap telemetrySnap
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

			if surf.physical {
				runnerActive := s.runner != nil && s.runner.ActiveSession(surf.udid) != nil
				needCheck := ticks == 1 || (runnerActive && ticks%3 == 0) || (!runnerActive && ((fps == 0 && ticks%4 == 0) || ticks%8 == 0))
				if needCheck {
					s.checkPhysicalLockStateAsync(surf)
				}
			}

			var foldPose, foldAxis string
			var foldAngle10 int
			var foldActive bool
			var foldAngle float64
			if !surf.physical && surf.sess != nil {
				if fs := surf.sess.FoldState(); fs.Foldable {
					foldActive = true
					foldPose = fs.Pose
					foldAxis = fs.Axis
					foldAngle = fs.Angle
					foldAngle10 = int(fs.Angle * 10)
				}
			}
			var throttleSt *plugin.SurfaceThrottleState
			var throttleKey string
			if surf.physical && s.cond != nil {
				throttleSt = surfaceThrottleFromIOSStatus(s.cond.Status(surf.udid))
				if throttleSt != nil && throttleSt.Active {
					throttleKey = fmt.Sprintf("%s:%d:%d:%d", throttleSt.Preset, throttleSt.DownRateBps, throttleSt.UpRateBps, throttleSt.ActiveConns)
				}
			}
			curSnap := telemetrySnap{
				valid:       true,
				fpsInt:      int(fps + 0.5),
				w:           w,
				h:           h,
				rec:         rec,
				recSec:      recSec,
				clipSeq:     clipSeq,
				foldPose:    foldPose,
				foldAxis:    foldAxis,
				foldAngle10: foldAngle10,
				throttleKey: throttleKey,
			}
			// 画面静止且状态无变化时跳过重复 surface.state 推送，避免每秒空唤醒桌面 UI。
			if lastSnap.valid && curSnap == lastSnap && !rec {
				continue
			}
			lastSnap = curSnap

			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.FPS = &fps
				st.Width = w
				st.Height = h
				st.Recording = &rec
				st.RecordingElapsedSec = recSec
				if foldActive {
					f := true
					ang := foldAngle
					st.Foldable = &f
					st.FoldPose = foldPose
					st.FoldAngle = &ang
					st.FoldAxis = foldAxis
				}
				if throttleSt != nil {
					st.Throttle = throttleSt
				}
				if clipSeq > 0 {
					st.ClipboardText = clipText
					st.ClipboardSeq = clipSeq
				}
			})
		}
	}
}

func (s *iosPluginServer) setSurfaceBusy(surf *iosSurface, msg string, progress float64) {
	if surf == nil {
		return
	}
	surf.stateMu.Lock()
	surf.busyMessage = msg
	surf.busyProgress = progress
	surf.stateMu.Unlock()
	s.pushSurfaceState(surf, nil)
}

func (s *iosPluginServer) clearSurfaceBusy(surf *iosSurface) {
	if surf == nil {
		return
	}
	surf.stateMu.Lock()
	surf.busyMessage = ""
	surf.busyProgress = 0
	surf.stateMu.Unlock()
}

func (s *iosPluginServer) pushSurfaceState(surf *iosSurface, fill func(*plugin.SurfaceState)) {
	if surf == nil || s.conn == nil {
		return
	}
	surf.stateMu.Lock()
	clipMode := surf.clipboardMode
	busyMsg := surf.busyMessage
	busyProg := surf.busyProgress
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
		BusyMessage:   busyMsg,
		BusyProgress:  busyProg,
	}
	if fill != nil {
		fill(&st)
	}
	_ = s.conn.Notify("surface.state", st)
}

func (s *iosPluginServer) notifyCursor(cur plugin.SurfaceCursor) {
	if cur.SessionID == "" {
		return
	}
	if surf := s.getSurface(cur.SessionID); surf != nil && surf.media != nil {
		surf.media.SetCursor(devicemedia.CursorOverlay{
			Kind:       cur.Kind,
			X1:         cur.X1,
			Y1:         cur.Y1,
			X2:         cur.X2,
			Y2:         cur.Y2,
			Width:      cur.Width,
			Height:     cur.Height,
			DurationMs: cur.DurationMs,
		})
	}
	if s.conn == nil {
		return
	}
	_ = s.conn.Notify("surface.cursor", cur)
}

func (s *iosPluginServer) notifyIOSPointCursor(udid, kind string, x, y, w, h, durationMs int) {
	surf := s.findSurfaceByUDID(udid)
	if surf == nil || w <= 0 || h <= 0 {
		return
	}
	s.notifyCursor(plugin.SurfaceCursor{
		SessionID:  surf.id,
		Kind:       kind,
		X1:         x,
		Y1:         y,
		Width:      w,
		Height:     h,
		DurationMs: durationMs,
	})
}

func (s *iosPluginServer) notifyIOSSwipeCursor(udid string, x1, y1, x2, y2, w, h, durationMs int) {
	surf := s.findSurfaceByUDID(udid)
	if surf == nil || w <= 0 || h <= 0 {
		return
	}
	s.notifyCursor(plugin.SurfaceCursor{
		SessionID:  surf.id,
		Kind:       "swipe",
		X1:         x1,
		Y1:         y1,
		X2:         x2,
		Y2:         y2,
		Width:      w,
		Height:     h,
		DurationMs: durationMs,
	})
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
	if in.Kind == "clear_cursor" {
		if surf.media != nil {
			surf.media.SetCursor(devicemedia.CursorOverlay{Kind: "clear"})
		}
		return map[string]bool{"ok": true}, nil
	}
	if surf.media != nil {
		switch in.Kind {
		case "touch":
			if in.Action == "down" {
				surf.media.SetCursor(devicemedia.CursorOverlay{Kind: "clear"})
			}
			surf.stateMu.Lock()
			tf := surf.touchFeedback
			surf.stateMu.Unlock()
			w, h := in.Width, in.Height
			if w <= 0 || h <= 0 {
				surf.frameMu.RLock()
				w, h = surf.lastW, surf.lastH
				surf.frameMu.RUnlock()
			}
			surf.media.SetTouch(devicemedia.TouchOverlay{
				PointerID: max(1, in.PointerID),
				Action:    in.Action,
				X:         in.X,
				Y:         in.Y,
				Width:     w,
				Height:    h,
				Enabled:   tf,
			})
		case "scroll", "key", "text":
			surf.media.SetCursor(devicemedia.CursorOverlay{Kind: "clear"})
		}
	}
	if surf.physical {
		return s.handlePhysicalSurfaceInput(ctx, surf, in)
	}

	switch in.Kind {
	case "touch":
		var act iossim.TouchAction
		switch in.Action {
		case "down":
			act = iossim.TouchDown
		case "up", "cancel":
			act = iossim.TouchUp
		default:
			act = iossim.TouchMove
		}
		if err := surf.sess.HandlePointerTouch(in.PointerID, act, in.X, in.Y, in.Width, in.Height); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}

	case "scroll":
		surf.sess.ScrollAt(iossim.ScrollInput{
			X:        in.X,
			Y:        in.Y,
			Width:    in.Width,
			Height:   in.Height,
			DeltaX:   in.DeltaX,
			DeltaY:   in.DeltaY,
			Precise:  in.Precise,
			Momentum: in.Momentum,
			Phase:    in.Phase,
		})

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
			s.setSurfaceBusy(surf, fmt.Sprintf("Installing %s…", filepath.Base(p)), -1)
			err := tc.Install(ctx, surf.udid, p)
			s.clearSurfaceBusy(surf)
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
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
		return s.handleAudioAction(ctx, surf, p.Payload)
	}
	if p.ActionID == "touch_feedback" && surf.physical {
		var body struct {
			Local *bool `json:"local,omitempty"`
		}
		_ = json.Unmarshal(p.Payload, &body)
		if body.Local != nil {
			local := *body.Local
			surf.stateMu.Lock()
			surf.touchFeedback = local
			surf.stateMu.Unlock()
			if !local && surf.media != nil {
				surf.media.SetTouch(devicemedia.TouchOverlay{Enabled: false})
			}
			s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
				st.TouchFeedback = &local
			})
		}
		return map[string]bool{"ok": true}, nil
	}
	if p.ActionID == "screenshot" {
		img := surf.ensureLatestRGBA()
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
		return s.handlePhysicalToolbarAction(ctx, surf, p.ActionID, p.Payload)
	}
	tc, _ := iossim.DiscoverToolchain("")
	switch p.ActionID {
	case "home":
		return map[string]bool{"ok": true}, surf.sess.Button(iossim.ButtonHome)
	case "recent":
		return map[string]bool{"ok": true}, surf.sess.AppSwitcher()
	case "lock":
		return map[string]bool{"ok": true}, surf.sess.Button(iossim.ButtonLock)
	case "volume_up":
		return map[string]bool{"ok": true}, surf.sess.Button(iossim.ButtonVolumeUp)
	case "volume_down":
		return map[string]bool{"ok": true}, surf.sess.Button(iossim.ButtonVolumeDown)
	case "rotate":
		if surf.sess.FoldState().Foldable {
			if _, err := surf.sess.RotateFoldable(ctx, "right"); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		} else if err := tc.Rotate(ctx, surf.udid, "right"); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		// 旋转后主动刷新方向并重推当前帧（Home 屏等锁竖屏界面不会触发 IOSurface 重绘，
		// 须立即按物理设备方向重绘画面，同时补刷两次以承接折叠屏旋转与过渡动画结束后的界面方向）。
		s.hidPool.InvalidateDisplay(surf.udid)
		surf.sess.RefreshDisplays()
		s.pushFoldState(surf, surf.sess.FoldState())
		go func() {
			for _, delay := range []time.Duration{240 * time.Millisecond, 420 * time.Millisecond} {
				select {
				case <-surf.ctx.Done():
					return
				case <-time.After(delay):
					surf.sess.RefreshDisplays()
					s.pushFoldState(surf, surf.sess.FoldState())
				}
			}
		}()
		return map[string]bool{"ok": true}, nil
	case "fold_pose":
		var body struct {
			Pose  string   `json:"pose,omitempty"`
			Angle *float64 `json:"angle,omitempty"`
		}
		if len(p.Payload) > 0 {
			_ = json.Unmarshal(p.Payload, &body)
		}
		var deg float64
		if body.Angle != nil {
			deg = iossim.ClampHingeAngle(*body.Angle)
		} else if a, ok := iossim.AngleForFoldPose(body.Pose); ok {
			deg = a
		} else {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "fold_pose requires pose (closed|half|open) or angle (0..180)"}
		}
		fs, err := surf.sess.SetHingeAngle(ctx, deg)
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
		s.pushFoldState(surf, fs)
		go func() {
			for _, delay := range []time.Duration{400 * time.Millisecond, 950 * time.Millisecond} {
				select {
				case <-surf.ctx.Done():
					return
				case <-time.After(delay):
					s.pushFoldState(surf, surf.sess.FoldState())
				}
			}
		}()
		return map[string]any{"ok": true, "fold": fs}, nil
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

func (s *iosPluginServer) pushFoldState(surf *iosSurface, fs iossim.FoldState) {
	if surf == nil || !fs.Foldable {
		return
	}
	f := true
	ang := fs.Angle
	s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
		st.Foldable = &f
		st.FoldPose = fs.Pose
		st.FoldAngle = &ang
		st.FoldAxis = fs.Axis
	})
}

func (s *iosPluginServer) checkPhysicalLockStateAsync(surf *iosSurface) {
	if surf == nil || !surf.physical || !surf.lockCheckInFlight.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer surf.lockCheckInFlight.Store(false)
		var locked bool
		var err error
		if sess := s.runner.ActiveSession(surf.udid); sess != nil && sess.Client != nil {
			lctx, lcancel := context.WithTimeout(surf.ctx, 800*time.Millisecond)
			locked, err = sess.Client.Locked(lctx)
			lcancel()
		} else {
			lctx, lcancel := context.WithTimeout(surf.ctx, 1800*time.Millisecond)
			ls, lerr := iosdevice.NewClient("").QueryLockState(lctx, surf.udid)
			lcancel()
			locked = ls.PasscodeRequired
			err = lerr
		}
		if err != nil || surf.ctx.Err() != nil {
			return
		}
		next := int8(0)
		if locked {
			next = 1
		}
		surf.stateMu.Lock()
		prev := surf.lastLocked
		surf.lastLocked = next
		surf.stateMu.Unlock()
		if prev == next {
			return
		}
		stateStr := "normal"
		if locked {
			stateStr = "locked"
		}
		s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
			st.ScreenState = stateStr
		})
	}()
}

func (s *iosPluginServer) requireOrStartPhysicalRunner(surf *iosSurface) (*iosrunner.Session, bool, error) {
	if s.runner == nil || surf == nil {
		return nil, false, &plugin.RPCError{Code: "unavailable", Message: "Posse Runner manager is unavailable"}
	}
	if sess := s.runner.ActiveSession(surf.udid); sess != nil {
		sess.Touch()
		return sess, false, nil
	}
	cfg, _ := iosrunner.LoadConfig(s.runnerDataDir())
	if strings.TrimSpace(cfg.TeamID) != "" {
		s.triggerRunnerColdStart(surf)
		return nil, true, nil
	}
	return nil, false, &plugin.RPCError{Code: "unavailable", Message: "configure an Apple signing team in Runner Setup first"}
}

func surfaceThrottleFromIOSStatus(st ioscond.Status) *plugin.SurfaceThrottleState {
	lat := st.LatencyMs
	if lat == 0 && st.DNSDelayMs > 0 {
		lat = st.DNSDelayMs
	}
	return &plugin.SurfaceThrottleState{
		Active:    st.Active,
		Preset:    st.Preset,
		DownKBps:  st.DownKBps,
		UpKBps:    st.UpKBps,
		LatencyMs: lat,
		DropPct:   st.DropPct,
		Offline:   st.Offline,
	}
}

func (s *iosPluginServer) onThrottleChanged(udid string, st ioscond.Status) {
	surf := s.findSurfaceByUDID(udid)
	if surf == nil || !surf.physical {
		return
	}
	s.pushSurfaceState(surf, func(ss *plugin.SurfaceState) {
		ss.Throttle = surfaceThrottleFromIOSStatus(st)
	})
}

func (s *iosPluginServer) handlePhysicalToolbarAction(ctx context.Context, surf *iosSurface, actionID string, payload json.RawMessage) (any, error) {
	// 弱网模拟走 USB ConditionInducer（L1 免签名），必须在 requireOrStartPhysicalRunner 之前处理。
	if actionID == "throttle" {
		if s.cond == nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: "iOS network throttle is unavailable"}
		}
		var body struct {
			Action string `json:"action"` // "status" | "set" | "off"
			Preset string `json:"preset"`
		}
		_ = json.Unmarshal(payload, &body)
		switch strings.ToLower(strings.TrimSpace(body.Action)) {
		case "", "status":
			return map[string]any{"throttle": s.cond.Status(surf.udid)}, nil
		case "off":
			st, err := s.cond.Disable(ctx, surf.udid, false)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]any{"ok": true, "throttle": st}, nil
		case "set":
			st, err := s.cond.Enable(ctx, surf.udid, body.Preset, true)
			if err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			return map[string]any{"ok": true, "throttle": st}, nil
		default:
			return nil, &plugin.RPCError{Code: "bad_request", Message: "unknown throttle action"}
		}
	}
	if actionID == "activate_runner" {
		sess, _, err := s.requireOrStartPhysicalRunner(surf)
		if err != nil {
			return nil, err
		}
		if sess != nil {
			s.syncPhysicalRunnerBanner(surf.udid)
		}
		return map[string]bool{"ok": true}, nil
	}
	sess, starting, err := s.requireOrStartPhysicalRunner(surf)
	if err != nil {
		return nil, err
	}
	if starting {
		return map[string]bool{"ok": true}, nil
	}
	sw, sh := physicalLogicalScreen(surf, sess)
	runAction := func(fn func(context.Context) error) (any, error) {
		rerr := surf.physGest.runSync(ctx, func() error {
			preemptExternalRunnerIfNeeded(ctx, sess)
			rctx, rcancel := desktopRunnerCtx(ctx, 4*time.Second, surf, sess)
			defer rcancel()
			return fn(rctx)
		})
		if rerr != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: rerr.Error()}
		}
		return map[string]bool{"ok": true}, nil
	}
	switch actionID {
	case "home":
		return runAction(func(rctx context.Context) error {
			return sess.Client.Key(rctx, "home", "")
		})

	case "back":
		// iOS 交互式左缘右滑返回手势。
		return runAction(func(rctx context.Context) error {
			return sess.Client.Swipe(rctx, 2, sh*0.5, sw*0.58, sh*0.5, 220)
		})

	case "recent":
		// 全面屏底部上滑并停顿 300ms 唤出多任务切换器。
		pts := []iosrunner.PathPoint{
			{X: sw * 0.5, Y: sh - 6, TMs: 0},
			{X: sw * 0.5, Y: sh * 0.62, TMs: 240},
			{X: sw * 0.5, Y: sh * 0.62, TMs: 540},
		}
		return runAction(func(rctx context.Context) error {
			return sess.Client.DragPath(rctx, pts)
		})

	case "notifications":
		var d struct {
			Action string `json:"action"`
		}
		_ = json.Unmarshal(payload, &d)
		return runAction(func(rctx context.Context) error {
			if d.Action == "collapse" {
				return sess.Client.Swipe(rctx, sw*0.5, sh-10, sw*0.5, sh*0.25, 220)
			}
			return sess.Client.Swipe(rctx, sw*0.25, 4, sw*0.25, sh*0.72, 260)
		})

	case "control_center":
		return runAction(func(rctx context.Context) error {
			return sess.Client.Swipe(rctx, sw*0.88, 4, sw*0.88, sh*0.48, 240)
		})

	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unsupported physical iPhone action %q", actionID)}
	}
}

func (s *iosPluginServer) handleAudioAction(ctx context.Context, surf *iosSurface, raw json.RawMessage) (any, error) {
	if surf.media == nil || !surf.physical {
		return nil, &plugin.RPCError{Code: "unavailable", Message: "device playback audio capture is unavailable"}
	}
	var body struct {
		Enabled *bool `json:"enabled,omitempty"`
		Volume  *int  `json:"volume,omitempty"`
		Step    int   `json:"step,omitempty"`
	}
	_ = json.Unmarshal(raw, &body)
	if body.Step != 0 {
		sess, starting, err := s.requireOrStartPhysicalRunner(surf)
		if err != nil {
			return nil, err
		}
		if starting {
			return map[string]bool{"ok": true}, nil
		}
		key := "volumeDown"
		if body.Step > 0 {
			key = "volumeUp"
		}
		rerr := surf.physGest.runSync(ctx, func() error {
			rctx, rcancel := context.WithTimeout(ctx, 3*time.Second)
			defer rcancel()
			_, _ = sess.Client.Cancel(rctx)
			return sess.Client.Key(rctx, key, "")
		})
		if rerr != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: rerr.Error()}
		}
		return map[string]bool{"ok": true}, nil
	}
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

func iosGUIRecordTxID(surfaceID string) string {
	return "gui-rec:" + surfaceID
}

func (s *iosPluginServer) handleRecordAction(surf *iosSurface) (any, error) {
	_, recording := surf.media.Status()
	if recording {
		surf.stateMu.Lock()
		outPath := surf.recordPath
		surf.recordPath = ""
		surf.stateMu.Unlock()
		err := surf.media.StopRecording()
		s.conn.EndTransaction(iosGUIRecordTxID(surf.id))
		rec := false
		s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
			st.Recording = &rec
			st.RecordingElapsedSec = 0
		})
		if err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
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
	if img := surf.ensureLatestRGBA(); img != nil {
		surf.media.Frame(img, time.Now().UnixMicro())
	}
	if err := surf.media.StartRecording(outPath); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	surf.stateMu.Lock()
	surf.recordPath = outPath
	surf.stateMu.Unlock()
	s.conn.BeginTransaction(iosGUIRecordTxID(surf.id), "recording")
	rec := true
	s.pushSurfaceState(surf, func(st *plugin.SurfaceState) {
		st.Recording = &rec
		st.RecordingElapsedSec = 0
	})
	return map[string]any{"recording": true}, nil
}

func (s *iosPluginServer) markSimPasteboardEcho(udid, text string) {
	surf := s.findSurfaceByUDID(udid)
	if surf == nil || surf.physical {
		return
	}
	surf.stateMu.Lock()
	surf.lastClipText = text
	surf.lastClipSentAt = time.Now()
	surf.stateMu.Unlock()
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
		Args        []string `json:"args"`
		JSON        bool     `json:"json"`
		Stdin       string   `json:"stdin,omitempty"`
		Cwd         string   `json:"cwd,omitempty"`
		Mutating    bool     `json:"mutating,omitempty"`
		HeldDevices []string `json:"heldDevices,omitempty"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	ctx = withIOSHoldPolicy(ctx, p.Mutating, p.HeldDevices)
	var outBuf, errBuf bytes.Buffer
	code := s.runIOSCLI(ctx, p.Args, p.JSON, p.Stdin, p.Cwd, &outBuf, &errBuf)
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
		if want != "" && (iosdevice.SameUDID(d.UDID, want) || strings.EqualFold(d.Name, want)) {
			if herr := checkIOSHold(ctx, d.UDID); herr != nil {
				return iossim.Device{}, herr
			}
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
					return iossim.Device{}, fmt.Errorf("this command is only supported on iOS simulators; %q is a USB physical iPhone", p.DisplayName())
				}
			}
		}
		return iossim.Device{}, fmt.Errorf("iOS simulator %q not found", want)
	}
	if len(booted) == 0 {
		if devs, perr := iosdevice.NewClient("").ListUSBDevices(ctx); perr == nil && len(devs) > 0 {
			return iossim.Device{}, errors.New("no booted iOS simulator found (this command is simulator-only)")
		}
		return iossim.Device{}, errors.New("no booted iOS simulator found")
	}
	if herr := checkIOSHold(ctx, booted[0].UDID); herr != nil {
		return iossim.Device{}, herr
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
	surf.closeFrameTap("mirror_closed")
	s.conn.EndTransaction(iosGUIRecordTxID(surf.id))
	surf.cancel()
	s.stopLogStream(surf.udid)
	if surf.physGest != nil {
		surf.physGest.close()
	}
	if surf.physical && s.cond != nil {
		// 关闭投屏时仅自动恢复由界面开启的弱网，避免误关 CLI/Agent 正在执行的弱网测试；使用有界超时防拔线卡住关窗。
		dctx, dcancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		_, _ = s.cond.Disable(dctx, surf.udid, true)
		dcancel()
	}
	if surf.physical && s.runner != nil {
		s.runner.StopSession(surf.udid)
	}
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
	surf.frameMu.Lock()
	surf.lastFrame = nil
	surf.lastNV12 = nil
	surf.lastNV12Seq = 0
	surf.lastRGBASeq = 0
	surf.frameMu.Unlock()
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
		surf.closeFrameTap("mirror_closed")
		s.conn.EndTransaction(iosGUIRecordTxID(surf.id))
		surf.cancel()
		if surf.physical && s.cond != nil {
			dctx, dcancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
			_, _ = s.cond.Disable(dctx, surf.udid, true)
			dcancel()
		}
		if surf.physGest != nil {
			surf.physGest.close()
		}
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
