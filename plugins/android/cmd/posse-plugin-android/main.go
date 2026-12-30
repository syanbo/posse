// Command posse-plugin-android is Posse's official out-of-process Android Device & Mirror plugin.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"posse/internal/deviceui"
	"posse/internal/plugin"
	"posse/plugins/android/internal/androidassets"
	"posse/plugins/android/internal/androiddevice"
	"posse/plugins/android/internal/androidmirror"
	"posse/plugins/android/internal/androidruntime"
	"posse/plugins/android/internal/androidthrottle"
)

//go:embed android_guide.md
var androidGuide string

const (
	defaultSHMSlotCapacity = 36 << 20 // 36 MiB 单槽，覆盖原生 2K/4K 屏及折叠屏展开态
	androidKeyHome         = 3
	androidKeyBack         = 4
	androidKeyPower        = 26
	androidKeyAppSwitch    = 187
	androidKeyPaste        = 279
)

type throttleStoreAdapter struct {
	store *androidruntime.Store
}

func (a throttleStoreAdapter) SaveThrottleBackup(managedID string, bk androidthrottle.Backup) error {
	return a.store.SaveThrottleBackup(managedID, bk.Port, bk.PrevProxy, bk.PrevBypass, bk.BypassSet)
}

func (a throttleStoreAdapter) GetThrottleBackup(managedID string) (androidthrottle.Backup, bool) {
	bk, ok := a.store.GetThrottleBackup(managedID)
	return androidthrottle.Backup{
		Port:       bk.Port,
		PrevProxy:  bk.PrevProxy,
		PrevBypass: bk.PrevBypass,
		BypassSet:  bk.BypassSet,
	}, ok
}

func (a throttleStoreAdapter) ClearThrottleBackup(managedID string) error {
	return a.store.ClearThrottleBackup(managedID)
}

type androidPluginServer struct {
	conn     *plugin.Conn
	rt       *androidruntime.Runtime
	throttle *androidthrottle.Manager
	dataDir  string

	mu       sync.Mutex
	surfaces map[string]*androidSurface
	snaps    map[string]*deviceui.SnapshotStore
	hds      map[string]*androiddevice.HierarchyDaemon
	nextSeq  uint64
	maxSize  int
	fps      int
	bitrate  float64
	audio    bool

	recMu     sync.Mutex
	recorders map[string]*androidRecorder
	recByID   map[string]*androidRecorder
}

func newAndroidPluginServer(conn *plugin.Conn, dataDir string) *androidPluginServer {
	srv := &androidPluginServer{
		conn:      conn,
		dataDir:   dataDir,
		surfaces:  map[string]*androidSurface{},
		snaps:     map[string]*deviceui.SnapshotStore{},
		hds:       map[string]*androiddevice.HierarchyDaemon{},
		recorders: map[string]*androidRecorder{},
		recByID:   map[string]*androidRecorder{},
		maxSize:   0,
		fps:       0,
		bitrate:   8,
	}
	srv.rt = androidruntime.NewRuntime(dataDir, srv.bridge, func() {
		if srv.conn != nil {
			_ = srv.conn.Notify("device.changed", map[string]string{"pluginId": plugin.OfficialAndroid})
		}
	})
	srv.throttle = androidthrottle.NewManager(throttleStoreAdapter{store: srv.rt.Store})
	def := srv.rt.Store.Defaults()
	srv.maxSize, srv.fps, srv.bitrate, srv.audio = def.MaxSize, def.FPS, def.BitrateMbps, def.Audio
	srv.initRecordings()
	return srv
}

func main() {
	fdStr := os.Getenv("POSSE_PLUGIN_FD")
	fdNum, err := strconv.Atoi(fdStr)
	if err != nil || fdNum < 3 {
		fmt.Fprintf(os.Stderr, "posse-plugin-android: expected POSSE_PLUGIN_FD >= 3, got %q\n", fdStr)
		os.Exit(2)
	}
	f := os.NewFile(uintptr(fdNum), "posse-plugin-fd")
	rawConn, err := net.FileConn(f)
	_ = f.Close()
	if err != nil {
		fmt.Fprintf(os.Stderr, "posse-plugin-android: attach fd %d: %v\n", fdNum, err)
		os.Exit(2)
	}

	conn := plugin.NewConn(rawConn)
	plugin.StartParentWatchdog(conn)

	srv := newAndroidPluginServer(conn, os.Getenv("POSSE_PLUGIN_DATA"))
	srv.registerHandlers()

	if err := conn.SendHello(plugin.HelloMessage{
		ID:           plugin.OfficialAndroid,
		Version:      "0.2.6",
		Capabilities: []string{"device.surface", "cli.rpc"},
	}); err != nil {
		fmt.Fprintf(os.Stderr, "posse-plugin-android: hello failed: %v\n", err)
		os.Exit(1)
	}
	srv.rt.Start()
	conn.StartLoop()
	<-conn.Done()
	srv.rt.Stop()
	srv.stopAllRecorders()
	srv.stopAllThrottles()
	srv.closeAllSurfaces()
}

func (s *androidPluginServer) registerHandlers() {
	s.conn.Handle("plugin.init", s.handleInit)
	s.conn.Handle("plugin.configChanged", s.handleInit)
	s.conn.Handle("plugin.shutdown", s.handleShutdown)
	s.conn.Handle("device.list", s.handleDeviceList)
	s.conn.Handle("device.connect", s.handleDeviceConnect)
	s.conn.Handle("device.pair", s.handleDevicePair)
	s.conn.Handle("device.disconnect", s.handleDeviceDisconnect)
	s.conn.Handle("device.shutdown", s.handleDeviceShutdown)
	s.conn.Handle("device.discover", s.handleDeviceDiscover)
	s.conn.Handle("device.manage", s.handleDeviceManage)
	s.conn.Handle("device.tool", s.handleDeviceTool)
	s.conn.Handle("surface.open", s.handleSurfaceOpen)
	s.conn.Handle("surface.close", s.handleSurfaceClose)
	s.conn.Handle("surface.input", s.handleSurfaceInput)
	s.conn.Handle("surface.toolbarAction", s.handleToolbarAction)
	s.conn.Handle("cli.exec", s.handleCLIExec)

	s.conn.OnEvent(func(event string, _ json.RawMessage) {
		if event == "surface.stopAllStreams" {
			s.closeAllSurfaces()
		}
	})
}

func (s *androidPluginServer) ensureStore() *androidruntime.Store {
	if s.rt != nil && s.rt.Store != nil {
		return s.rt.Store
	}
	s.rt = androidruntime.NewRuntime("", s.bridge, nil)
	return s.rt.Store
}

func (s *androidPluginServer) bridge() (androidmirror.Client, error) {
	adb, server, err := androidassets.Paths()
	if err != nil {
		return androidmirror.Client{}, err
	}
	s.mu.Lock()
	maxSize, fps, bitrate := s.maxSize, s.fps, s.bitrate
	s.mu.Unlock()
	return androidmirror.Client{
		ADBPath:    adb,
		ServerPath: server,
		Video: &androidmirror.VideoOptions{
			MaxSize: maxSize,
			MaxFPS:  fps,
			BitRate: int(bitrate * 1_000_000),
		},
	}, nil
}

func (s *androidPluginServer) handleInit(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		DataDir  string         `json:"dataDir"`
		Settings map[string]any `json:"settings"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &p) == nil {
		if p.Settings != nil {
			store := s.ensureStore()
			prefs := store.Defaults()
			prevMax, prevFPS, prevBr := prefs.MaxSize, prefs.FPS, prefs.BitrateMbps
			changed := false
			explicitPreset := false
			videoParamGiven := false
			if v, ok := p.Settings["qualityPreset"].(string); ok && v != "" {
				prefs.QualityPreset = v
				explicitPreset = true
				changed = true
			}
			if v, ok := p.Settings["maxSize"].(float64); ok && v >= 0 {
				prefs.MaxSize = int(v)
				videoParamGiven = true
				changed = true
			}
			if v, ok := p.Settings["fps"].(float64); ok && v >= 0 {
				prefs.FPS = int(v)
				videoParamGiven = true
				changed = true
			}
			if v, ok := p.Settings["bitrateMbps"].(float64); ok && v > 0 {
				prefs.BitrateMbps = v
				videoParamGiven = true
				changed = true
			}
			if v, ok := p.Settings["audio"].(bool); ok {
				prefs.Audio = v
				changed = true
			}
			if v, ok := p.Settings["clipboardMode"].(string); ok && v != "" {
				prefs.ClipboardMode = v
				changed = true
			}
			if changed {
				// 宿主插件设置页只修改了 maxSize/fps/bitrateMbps 而未显式指定预设时，切为 custom 避免被 NormalizePrefs 回写覆盖。
				if videoParamGiven && !explicitPreset {
					if ms, f, br, ok := androidruntime.PresetValues(prefs.QualityPreset); !ok || ms != prefs.MaxSize || f != prefs.FPS || br != prefs.BitrateMbps {
						prefs.QualityPreset = androidruntime.PresetCustom
					}
				}
				prefs = androidruntime.NormalizePrefs(prefs)
				_ = store.SetDefaults(prefs)
				s.mu.Lock()
				s.maxSize = prefs.MaxSize
				s.fps = prefs.FPS
				s.bitrate = prefs.BitrateMbps
				s.audio = prefs.Audio
				activeSurfs := make([]string, 0, len(s.surfaces))
				for id := range s.surfaces {
					activeSurfs = append(activeSurfs, id)
				}
				s.mu.Unlock()
				if prefs.MaxSize != prevMax || prefs.FPS != prevFPS || prefs.BitrateMbps != prevBr {
					for _, sid := range activeSurfs {
						s.notifyState(plugin.SurfaceState{
							SessionID:             sid,
							Ready:                 true,
							SettingsNeedReconnect: boolPtr(true),
						})
					}
				}
			}
		}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) stopAllThrottles() {
	if s.throttle == nil {
		return
	}
	cli, err := s.bridge()
	if err != nil {
		s.throttle.StopAll(context.Background(), nil)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.throttle.StopAll(ctx, cli)
}

func (s *androidPluginServer) handleShutdown(_ context.Context, _ json.RawMessage) (any, error) {
	if s.rt != nil {
		s.rt.Stop()
	}
	s.stopAllRecorders()
	s.stopAllThrottles()
	s.closeAllSurfaces()
	go func() {
		time.Sleep(20 * time.Millisecond)
		os.Exit(0)
	}()
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) handleDeviceList(ctx context.Context, _ json.RawMessage) (any, error) {
	if s.rt == nil {
		return map[string]any{"devices": []plugin.DeviceInfo{}}, nil
	}
	list, err := s.rt.ListDevices(ctx)
	if err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	hasEmulator := false
	for _, d := range list {
		if d.Connected && d.Kind == "emulator" {
			hasEmulator = true
			break
		}
	}
	var emuMem map[string]uint64
	if hasEmulator {
		emuMem = collectEmulatorMemoryKB(ctx)
	}
	for i := range list {
		if list[i].Connected {
			list[i].MemoryKB = s.deviceMemoryKB(ctx, list[i].ID, emuMem)
		}
	}
	// 设备上线时异步检查并还原因拔线/异常退出残留的弱网代理
	if s.throttle != nil {
		if cli, berr := s.bridge(); berr == nil {
			for _, d := range list {
				if d.Connected && d.Controllable && d.ManagedID != "" {
					if _, hasBk := s.ensureStore().GetThrottleBackup(d.ManagedID); hasBk {
						serial, mid := d.ID, d.ManagedID
						go s.throttle.ReconcileDevice(context.Background(), cli, serial, mid)
					}
				}
			}
		}
	}
	return map[string]any{"devices": list}, nil
}

func (s *androidPluginServer) handleDeviceConnect(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Addr     string `json:"addr"`
		DeviceID string `json:"deviceId"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "addr or deviceId required"}
	}
	devID := strings.TrimSpace(p.DeviceID)
	if devID != "" && s.rt != nil && s.rt.IsDisconnected(devID) {
		s.rt.SetDisconnected(devID, false)
		s.notifyDeviceChanged(devID)
		return map[string]any{"ok": true, "deviceId": devID}, nil
	}
	addrRaw := strings.TrimSpace(p.Addr)
	if addrRaw == "" && devID != "" && androidmirror.IsWirelessSerial(devID) {
		addrRaw = devID
	}
	if addrRaw == "" {
		if devID != "" {
			if s.rt != nil {
				s.rt.SetDisconnected(devID, false)
			}
			s.notifyDeviceChanged(devID)
			return map[string]any{"ok": true, "deviceId": devID}, nil
		}
		return nil, &plugin.RPCError{Code: "bad_request", Message: "addr required"}
	}
	cli, err := s.bridge()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	addr := androidmirror.NormalizeWirelessAddress(addrRaw)
	if err := cli.Connect(ctx, addr); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	if s.rt != nil {
		s.rt.SetDisconnected(addr, false)
	}
	managedID := ""
	if s.rt != nil {
		managedID = s.rt.ManagedIDForSerial(addr)
	}
	_ = s.ensureStore().RecordWireless(addr, managedID, "")
	s.notifyDeviceChanged(addr)
	return map[string]any{"ok": true, "addr": addr}, nil
}

func (s *androidPluginServer) handleDevicePair(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Addr string `json:"addr"`
		Code string `json:"code"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Addr) == "" || strings.TrimSpace(p.Code) == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "addr and code required"}
	}
	cli, err := s.bridge()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	if err := cli.Pair(ctx, androidmirror.NormalizeWirelessAddress(p.Addr), strings.TrimSpace(p.Code)); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) handleDeviceDiscover(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		IncludeQR bool `json:"includeQr"`
	}
	_ = json.Unmarshal(raw, &p)
	services := androidruntime.DiscoverWireless(ctx, 2200*time.Millisecond)
	res := map[string]any{
		"services": services,
		"history":  s.ensureStore().WirelessHistory(),
	}
	if p.IncludeQR {
		res["qr"] = androidruntime.GeneratePairingQR()
	}
	return res, nil
}

func (s *androidPluginServer) handleDeviceManage(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Action    string `json:"action"` // "alias", "delete_device", "delete_history"
		ManagedID string `json:"managedId"`
		Alias     string `json:"alias"`
		Addr      string `json:"addr"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || p.Action == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "action required"}
	}
	store := s.ensureStore()
	switch p.Action {
	case "alias":
		if p.ManagedID == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "managedId required"}
		}
		if err := store.SetAlias(p.ManagedID, p.Alias); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case "delete_device":
		if p.ManagedID == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "managedId required"}
		}
		if err := store.DeleteDevice(p.ManagedID); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case "delete_history":
		if p.Addr == "" {
			return nil, &plugin.RPCError{Code: "bad_request", Message: "addr required"}
		}
		if err := store.RemoveWirelessHistory(p.Addr); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown manage action %q", p.Action)}
	}
	if s.conn != nil {
		_ = s.conn.Notify("device.changed", map[string]string{"pluginId": plugin.OfficialAndroid})
	}
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) handleCLIExec(ctx context.Context, raw json.RawMessage) (any, error) {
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
	var outBuf, errBuf bytes.Buffer
	code := s.runAndroidCLIWithHold(ctx, p.Args, p.JSON, p.Stdin, p.Cwd, p.Mutating, p.HeldDevices, &outBuf, &errBuf)
	return map[string]any{
		"stdout":   outBuf.String(),
		"stderr":   errBuf.String(),
		"exitCode": code,
	}, nil
}

func parseSerialFlag(args []string) string {
	s, _ := splitSerialFlag(args)
	return s
}

func splitSerialFlag(args []string) (serial string, pos []string) {
	for i := 0; i < len(args); i++ {
		if (args[i] == "-s" || args[i] == "--serial") && i+1 < len(args) {
			i++
			serial = args[i]
			continue
		}
		pos = append(pos, args[i])
	}
	return serial, pos
}
