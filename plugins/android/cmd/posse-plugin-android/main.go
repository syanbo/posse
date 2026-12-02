// Command posse-plugin-android is Posse's official out-of-process Android Device & Mirror plugin.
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
	"time"

	"posse/internal/deviceui"
	"posse/internal/plugin"
	"posse/plugins/android/internal/androidassets"
	"posse/plugins/android/internal/androiddevice"
	"posse/plugins/android/internal/androidmirror"
	"posse/plugins/android/internal/androidvideo"
)

//go:embed android_guide.md
var androidGuide string

const (
	defaultSHMSlotCapacity = 2048 * 2048 * 4
	androidKeyHome         = 3
	androidKeyBack         = 4
	androidKeyPower        = 26
	androidKeyAppSwitch    = 187
)

type androidSurface struct {
	id        string
	serial    string
	sess      *androidmirror.Session
	dec       *androidvideo.Decoder
	ring      *plugin.SHMRing
	shmGen    uint64
	cancel    context.CancelFunc
	frameMu   sync.RWMutex
	lastFrame *image.RGBA
}

type androidPluginServer struct {
	conn *plugin.Conn

	mu       sync.Mutex
	surfaces map[string]*androidSurface
	nextSeq  uint64
	maxSize  int
	fps      int
	bitrate  float64
	audio    bool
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

	srv := &androidPluginServer{
		conn:     conn,
		surfaces: map[string]*androidSurface{},
		maxSize:  1280,
		fps:      60,
		bitrate:  8,
	}
	srv.registerHandlers()

	if err := conn.SendHello(plugin.HelloMessage{
		ID:           plugin.OfficialAndroid,
		Version:      "0.1.0",
		Capabilities: []string{"device.surface", "cli.rpc"},
	}); err != nil {
		fmt.Fprintf(os.Stderr, "posse-plugin-android: hello failed: %v\n", err)
		os.Exit(1)
	}
	conn.StartLoop()
	<-conn.Done()
	srv.closeAllSurfaces()
}

func (s *androidPluginServer) registerHandlers() {
	s.conn.Handle("plugin.init", s.handleInit)
	s.conn.Handle("plugin.configChanged", s.handleInit)
	s.conn.Handle("plugin.shutdown", s.handleShutdown)
	s.conn.Handle("device.list", s.handleDeviceList)
	s.conn.Handle("device.connect", s.handleDeviceConnect)
	s.conn.Handle("device.pair", s.handleDevicePair)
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
		Settings map[string]any `json:"settings"`
	}
	if len(raw) > 0 && json.Unmarshal(raw, &p) == nil && p.Settings != nil {
		s.mu.Lock()
		if v, ok := p.Settings["maxSize"].(float64); ok && v >= 0 {
			s.maxSize = int(v)
		}
		if v, ok := p.Settings["fps"].(float64); ok && v > 0 {
			s.fps = int(v)
		}
		if v, ok := p.Settings["bitrateMbps"].(float64); ok && v > 0 {
			s.bitrate = v
		}
		if v, ok := p.Settings["audio"].(bool); ok {
			s.audio = v
		}
		s.mu.Unlock()
	}
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) handleShutdown(_ context.Context, _ json.RawMessage) (any, error) {
	s.closeAllSurfaces()
	go func() {
		time.Sleep(20 * time.Millisecond)
		os.Exit(0)
	}()
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) handleDeviceList(ctx context.Context, _ json.RawMessage) (any, error) {
	cli, err := s.bridge()
	if err != nil {
		return map[string]any{"devices": []plugin.DeviceInfo{}}, nil
	}
	list, err := cli.Devices(ctx)
	if err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	out := make([]plugin.DeviceInfo, 0, len(list))
	for _, d := range list {
		kind := "usb"
		if d.Wireless() {
			kind = "wifi"
		}
		state := d.State
		if d.Ready() {
			state = "online"
		}
		out = append(out, plugin.DeviceInfo{
			PluginID:     plugin.OfficialAndroid,
			Platform:     "android",
			ID:           d.ID,
			Name:         d.DisplayName(),
			Model:        d.Name,
			State:        state,
			Kind:         kind,
			Connected:    d.Ready(),
			Controllable: d.Ready(),
			StateKey:     "android-mirror-" + d.ID,
		})
	}
	return map[string]any{"devices": out}, nil
}

func (s *androidPluginServer) handleDeviceConnect(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Addr string `json:"addr"`
	}
	if err := json.Unmarshal(raw, &p); err != nil || strings.TrimSpace(p.Addr) == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "addr required"}
	}
	cli, err := s.bridge()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	if err := cli.Connect(ctx, androidmirror.NormalizeWirelessAddress(p.Addr)); err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	return map[string]bool{"ok": true}, nil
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

func (s *androidPluginServer) handleSurfaceOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var p plugin.SurfaceOpenParams
	if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	cli, err := s.bridge()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	if p.MaxSize > 0 {
		cli.Video.MaxSize = p.MaxSize
	}
	if p.FPS > 0 {
		cli.Video.MaxFPS = p.FPS
	}
	if p.Bitrate > 0 {
		cli.Video.BitRate = int(p.Bitrate * 1_000_000)
	}
	dec, err := androidvideo.NewDecoder()
	if err != nil {
		return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
	}
	var ring *plugin.SHMRing
	if p.SHMPath != "" {
		ring, err = plugin.OpenSHMRingByPath(p.SHMPath)
	} else {
		ring, err = plugin.CreateSHMRing("", defaultSHMSlotCapacity)
	}
	if err != nil {
		dec.Close()
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	streamCtx, cancel := context.WithCancel(context.Background())
	// 打开握手期间若 RPC 被取消，联动取消打开；握手完成后由 streamCtx 独立管理视频流生命周期。
	stopCancel := context.AfterFunc(ctx, cancel)
	sess, err := cli.Open(streamCtx, p.DeviceID, true)
	stopCancel()
	if err != nil {
		cancel()
		dec.Close()
		_ = ring.Close()
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}

	s.mu.Lock()
	s.nextSeq++
	sid := fmt.Sprintf("and_%d", s.nextSeq)
	s.mu.Unlock()

	surf := &androidSurface{
		id:     sid,
		serial: p.DeviceID,
		sess:   sess,
		dec:    dec,
		ring:   ring,
		shmGen: 1,
		cancel: cancel,
	}

	go s.pumpVideo(streamCtx, surf)

	s.mu.Lock()
	s.surfaces[sid] = surf
	s.mu.Unlock()

	return plugin.SurfaceOpenResult{
		SessionID: sid,
		SHMGen:    surf.shmGen,
		Toolbar: []plugin.ToolbarItem{
			{ID: "back", Title: "Back", Group: "primary"},
			{ID: "home", Title: "Home", Group: "primary"},
			{ID: "recent", Title: "Recents", Group: "primary"},
			{ID: "power", Title: "Power", Group: "primary"},
			{ID: "screenshot", Title: "Screenshot", Group: "primary"},
			{ID: "prefs", Title: "Mirror Settings", Group: "overflow", ToolKind: "prefs"},
			{ID: "files", Title: "Device Files", Group: "overflow", ToolKind: "files"},
			{ID: "proxy", Title: "Wi-Fi Proxy", Group: "overflow", ToolKind: "proxy"},
			{ID: "hotspot", Title: "Hotspot", Group: "overflow", ToolKind: "hotspot"},
			{ID: "apps", Title: "Apps", Group: "overflow", ToolKind: "apps"},
		},
		Drop: plugin.SurfaceDropSpec{
			Enabled:         true,
			DualZones:       true,
			TopZoneLabel:    "Photos",
			BottomZoneLabel: "Downloads",
		},
		SupportsPinch:     true,
		SupportsTilt:      true,
		SupportsClipboard: true,
		SupportsAudio:     true,
	}, nil
}

func (s *androidPluginServer) pumpVideo(ctx context.Context, surf *androidSurface) {
	defer s.closeSurface(surf.id)
	for ctx.Err() == nil {
		pkt, err := surf.sess.Next()
		if err != nil {
			return
		}
		if len(pkt.Data) == 0 {
			continue
		}
		img, err := surf.dec.Decode(pkt.Data)
		if err != nil || img == nil {
			continue
		}
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		if w <= 0 || h <= 0 {
			continue
		}
		surf.frameMu.Lock()
		surf.lastFrame = img
		surf.frameMu.Unlock()
		seq, werr := surf.ring.WriteRGBA(w, h, 0, time.Now().UnixNano(), img.Pix)
		if werr != nil {
			continue
		}
		_ = s.conn.Notify("surface.frame", plugin.FrameSignal{
			SessionID: surf.id,
			SHMGen:    surf.shmGen,
			Seq:       seq,
			Width:     w,
			Height:    h,
		})
	}
}

func (s *androidPluginServer) handleSurfaceClose(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(raw, &p)
	s.closeSurface(p.SessionID)
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) handleSurfaceInput(ctx context.Context, raw json.RawMessage) (any, error) {
	var in plugin.SurfaceInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	surf := s.getSurface(in.SessionID)
	if surf == nil || surf.sess == nil {
		return nil, &plugin.RPCError{Code: "not_found", Message: "surface session not found"}
	}
	switch in.Kind {
	case "touch":
		act := androidmirror.Move
		switch in.Action {
		case "down":
			act = androidmirror.Down
		case "up":
			act = androidmirror.Up
		case "cancel":
			act = androidmirror.Cancel
		}
		if err := surf.sess.TouchPointer(uint64(max(1, in.PointerID)), act, in.X, in.Y, in.Width, in.Height); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case "scroll":
		if err := surf.sess.Scroll(in.X, in.Y, in.Width, in.Height, in.DeltaX, in.DeltaY); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case "text":
		if err := surf.sess.Text(in.Text); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}
	case "drop":
		cli, err := s.bridge()
		if err != nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
		}
		dev := androiddevice.Device{Bridge: cli, Serial: surf.serial}
		var apks, files []string
		for _, path := range in.Paths {
			lower := strings.ToLower(path)
			if strings.HasSuffix(lower, ".apk") || strings.HasSuffix(lower, ".apks") || strings.HasSuffix(lower, ".xapk") {
				apks = append(apks, path)
			} else {
				files = append(files, path)
			}
		}
		if len(apks) > 0 {
			if err := dev.InstallPackages(ctx, apks, nil); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
		}
		if len(files) > 0 {
			remoteDir := "/sdcard/Download"
			if in.DropZone == "top" {
				remoteDir = "/sdcard/Pictures/Posse"
			}
			if err := dev.EnsureDir(ctx, remoteDir); err != nil {
				return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
			}
			for _, f := range files {
				if err := dev.Upload(ctx, f, remoteDir); err != nil {
					return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
				}
			}
		}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *androidPluginServer) handleToolbarAction(_ context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		SessionID string `json:"sessionId"`
		ActionID  string `json:"actionId"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	surf := s.getSurface(p.SessionID)
	if surf == nil || surf.sess == nil {
		return nil, &plugin.RPCError{Code: "not_found", Message: "surface session not found"}
	}
	switch p.ActionID {
	case "back":
		return map[string]bool{"ok": true}, surf.sess.Key(androidKeyBack)
	case "home":
		return map[string]bool{"ok": true}, surf.sess.Key(androidKeyHome)
	case "recent":
		return map[string]bool{"ok": true}, surf.sess.Key(androidKeyAppSwitch)
	case "power":
		return map[string]bool{"ok": true}, surf.sess.Key(androidKeyPower)
	case "screenshot":
		surf.frameMu.RLock()
		img := surf.lastFrame
		surf.frameMu.RUnlock()
		if img == nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: "no frame captured yet"}
		}
		homeDir, _ := os.UserHomeDir()
		outDir := filepath.Join(homeDir, "Downloads", "Posse")
		_ = os.MkdirAll(outDir, 0o755)
		outPath := filepath.Join(outDir, fmt.Sprintf("Android-%s.png", time.Now().Format("20060102-150405")))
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
	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown action %q", p.ActionID)}
	}
}

func (s *androidPluginServer) handleCLIExec(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Args []string `json:"args"`
		JSON bool     `json:"json"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	var outBuf, errBuf bytes.Buffer
	code := s.runAndroidCLI(ctx, p.Args, p.JSON, &outBuf, &errBuf)
	return map[string]any{
		"stdout":   outBuf.String(),
		"stderr":   errBuf.String(),
		"exitCode": code,
	}, nil
}

func (s *androidPluginServer) runAndroidCLI(ctx context.Context, args []string, asJSON bool, out, errOut *bytes.Buffer) int {
	var clean []string
	for _, a := range args {
		if a == "--json" {
			asJSON = true
			continue
		}
		clean = append(clean, a)
	}
	if len(clean) == 0 || clean[0] == "-h" || clean[0] == "--help" || clean[0] == "help" {
		fmt.Fprintln(out, "Usage: posse android <guide|devices|observe|top|launch|stop|open-url|install|logcat> [options]")
		return 0
	}
	sub := clean[0]
	rest := clean[1:]

	emit := func(v any, human func()) int {
		if asJSON {
			b, _ := json.Marshal(map[string]any{"ok": true, "result": v})
			fmt.Fprintln(out, string(b))
			return 0
		}
		human()
		return 0
	}
	fail := func(err error) int {
		if asJSON {
			b, _ := json.Marshal(map[string]any{"ok": false, "error": map[string]string{"message": err.Error()}})
			fmt.Fprintln(out, string(b))
			return 1
		}
		fmt.Fprintf(errOut, "posse android %s: %v\n", sub, err)
		return 1
	}

	if sub == "guide" {
		if len(rest) > 0 && rest[0] == "--skill" {
			fmt.Fprint(out, "---\nname: posse-android\ndescription: \"Inspect, debug, and control local Android devices with posse android.\"\n---\n\nBefore running any `posse android` command, run `posse android guide`.\n")
			return 0
		}
		fmt.Fprint(out, androidGuide)
		return 0
	}

	cli, err := s.bridge()
	if err != nil {
		return fail(err)
	}

	resolveDevice := func(want string) (androiddevice.Device, error) {
		list, err := cli.Devices(ctx)
		if err != nil {
			return androiddevice.Device{}, err
		}
		for _, d := range list {
			if want != "" && d.ID == want {
				return androiddevice.Device{Bridge: cli, Serial: d.ID}, nil
			}
			if want == "" && d.Ready() {
				return androiddevice.Device{Bridge: cli, Serial: d.ID}, nil
			}
		}
		if want != "" {
			return androiddevice.Device{}, fmt.Errorf("android device %q not found", want)
		}
		return androiddevice.Device{}, errors.New("no ready Android device connected")
	}

	switch sub {
	case "devices":
		list, err := cli.Devices(ctx)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"devices": list}, func() {
			for _, d := range list {
				fmt.Fprintf(out, "%s\t%s\t%s\n", d.ID, d.DisplayName(), d.State)
			}
		})

	case "top":
		dev, err := resolveDevice(parseSerialFlag(rest))
		if err != nil {
			return fail(err)
		}
		info, err := dev.TopActivity(ctx)
		if err != nil {
			return fail(err)
		}
		return emit(info, func() {
			fmt.Fprintf(out, "%s/%s\n", info.Package, info.Activity)
		})

	case "launch":
		serial, pos := splitSerialFlag(rest)
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android launch <pkg|pkg/activity> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := dev.LaunchTarget(ctx, pos[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"launched": true}, func() {
			fmt.Fprintf(out, "Launched %s\n", pos[0])
		})

	case "stop":
		serial, pos := splitSerialFlag(rest)
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android stop <package> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := dev.StopApp(ctx, pos[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"stopped": true}, func() {
			fmt.Fprintf(out, "Stopped %s\n", pos[0])
		})

	case "open-url":
		serial, pos := splitSerialFlag(rest)
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android open-url <uri> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := dev.OpenURL(ctx, pos[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"opened": true}, func() {
			fmt.Fprintf(out, "Opened %s\n", pos[0])
		})

	case "install":
		serial, pos := splitSerialFlag(rest)
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android install <path>... [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		var results []androiddevice.InstallResult
		err = dev.InstallPackages(ctx, pos, func(r androiddevice.InstallResult) {
			results = append(results, r)
		})
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"installed": results}, func() {
			fmt.Fprintf(out, "Installed %d package(s)\n", len(results))
		})

	case "logcat":
		dev, err := resolveDevice(parseSerialFlag(rest))
		if err != nil {
			return fail(err)
		}
		text, err := dev.Logcat(ctx, androiddevice.LogcatOptions{Lines: 100})
		if err != nil {
			return fail(err)
		}
		return emit(map[string]string{"logcat": text}, func() {
			fmt.Fprintln(out, text)
		})

	case "observe":
		serial, _ := splitSerialFlag(rest)
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		hd := androiddevice.NewHierarchyDaemon(cli, dev.Serial)
		defer hd.Close()
		capRes, err := hd.Capture(ctx)
		if err != nil {
			return fail(err)
		}
		obs, err := deviceui.ParseXML(capRes.XML, capRes.Width, capRes.Height, "uiautomator", false)
		if err != nil {
			return fail(err)
		}
		filtered, err := deviceui.Filter(obs, deviceui.FilterOptions{})
		if err != nil {
			return fail(err)
		}
		return emit(filtered, func() {
			fmt.Fprint(out, deviceui.FormatText(filtered))
		})

	default:
		return fail(fmt.Errorf("unknown subcommand %q (run `posse android guide`)", sub))
	}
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

func (s *androidPluginServer) getSurface(id string) *androidSurface {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.surfaces[id]
}

func (s *androidPluginServer) closeSurface(id string) {
	s.mu.Lock()
	surf, ok := s.surfaces[id]
	delete(s.surfaces, id)
	s.mu.Unlock()
	if !ok || surf == nil {
		return
	}
	if surf.cancel != nil {
		surf.cancel()
	}
	if surf.sess != nil {
		surf.sess.Close()
	}
	if surf.dec != nil {
		surf.dec.Close()
	}
	if surf.ring != nil {
		_ = surf.ring.Close()
	}
}

func (s *androidPluginServer) closeAllSurfaces() {
	s.mu.Lock()
	list := make([]*androidSurface, 0, len(s.surfaces))
	for id, surf := range s.surfaces {
		list = append(list, surf)
		delete(s.surfaces, id)
	}
	s.mu.Unlock()
	for _, surf := range list {
		if surf.cancel != nil {
			surf.cancel()
		}
		if surf.sess != nil {
			surf.sess.Close()
		}
		if surf.dec != nil {
			surf.dec.Close()
		}
		if surf.ring != nil {
			_ = surf.ring.Close()
		}
	}
}
