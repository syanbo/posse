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
	"time"

	"posse/internal/deviceui"
	"posse/internal/plugin"
	"posse/plugins/ios/internal/iossim"
	"posse/plugins/ios/internal/ocr"
)

//go:embed ios_guide.md
var iosGuide string

const defaultSHMSlotCapacity = 2048 * 2048 * 4

type iosSurface struct {
	id        string
	udid      string
	sess      *iossim.Session
	ring      *plugin.SHMRing
	shmGen    uint64
	scrollMu  sync.Mutex
	scrollGen uint64
	frameMu   sync.RWMutex
	lastW     int
	lastH     int
	lastFrame *image.RGBA
}

type iosPluginServer struct {
	conn *plugin.Conn

	mu       sync.Mutex
	surfaces map[string]*iosSurface
	nextSeq  uint64
	fps      int
	accurate bool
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
		conn:     conn,
		surfaces: map[string]*iosSurface{},
		fps:      60,
		accurate: true,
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
	<-conn.Done()
	srv.closeAllSurfaces()
}

func (s *iosPluginServer) registerHandlers() {
	s.conn.Handle("plugin.init", s.handleInit)
	s.conn.Handle("plugin.configChanged", s.handleInit)
	s.conn.Handle("plugin.shutdown", s.handleShutdown)
	s.conn.Handle("device.list", s.handleDeviceList)
	s.conn.Handle("device.boot", s.handleDeviceBoot)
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
	go func() {
		time.Sleep(20 * time.Millisecond)
		os.Exit(0)
	}()
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleDeviceList(ctx context.Context, _ json.RawMessage) (any, error) {
	tc, err := iossim.DiscoverToolchain("")
	if err != nil {
		return map[string]any{"devices": []plugin.DeviceInfo{}}, nil
	}
	sims, err := tc.ListDevices(ctx)
	if err != nil {
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	devices := make([]plugin.DeviceInfo, 0, len(sims))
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

func (s *iosPluginServer) handleSurfaceOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var p plugin.SurfaceOpenParams
	if err := json.Unmarshal(raw, &p); err != nil || p.DeviceID == "" {
		return nil, &plugin.RPCError{Code: "bad_request", Message: "deviceId required"}
	}
	tc, err := iossim.DiscoverToolchain("")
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

	surf := &iosSurface{
		id:     sid,
		udid:   p.DeviceID,
		ring:   ring,
		shmGen: 1,
	}

	sess, err := iossim.OpenSession(ctx, tc, p.DeviceID, iossim.SessionOptions{
		MaxLongSide: maxSide,
		OnFrame: func(img *image.RGBA, _ iossim.DisplayInfo) {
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
			seq, werr := ring.WriteRGBA(w, h, 0, time.Now().UnixNano(), img.Pix)
			if werr != nil {
				return
			}
			_ = s.conn.Notify("surface.frame", plugin.FrameSignal{
				SessionID: sid,
				SHMGen:    surf.shmGen,
				Seq:       seq,
				Width:     w,
				Height:    h,
			})
		},
	})
	if err != nil {
		_ = ring.Close()
		return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
	}
	surf.sess = sess

	s.mu.Lock()
	s.surfaces[sid] = surf
	s.mu.Unlock()

	return plugin.SurfaceOpenResult{
		SessionID: sid,
		SHMGen:    surf.shmGen,
		Toolbar: []plugin.ToolbarItem{
			{ID: "home", Title: "Home", Icon: "home", Group: "primary"},
			{ID: "lock", Title: "Lock", Icon: "lock", Group: "primary"},
			{ID: "rotate", Title: "Rotate", Icon: "rotate", Group: "primary"},
			{ID: "screenshot", Title: "Screenshot", Icon: "camera", Group: "primary"},
			{ID: "shake", Title: "Shake", Group: "overflow"},
			{ID: "biometrics.match", Title: "Biometrics Match", Group: "overflow"},
			{ID: "biometrics.fail", Title: "Biometrics Fail", Group: "overflow"},
		},
		Drop: plugin.SurfaceDropSpec{
			Enabled:    true,
			AcceptDirs: true,
		},
		SupportsPinch:     true,
		SupportsClipboard: true,
	}, nil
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
	if surf == nil || surf.sess == nil {
		return nil, &plugin.RPCError{Code: "not_found", Message: "surface session not found"}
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

	case "key":
		usage := mapKeyNameToHID(in.Key)
		if usage == 0 {
			return map[string]bool{"ok": true}, nil
		}
		if err := surf.sess.Key(usage); err != nil {
			return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
		}

	case "drop":
		tc, err := iossim.DiscoverToolchain("")
		if err != nil {
			return nil, &plugin.RPCError{Code: "unavailable", Message: err.Error()}
		}
		for _, p := range in.Paths {
			if strings.HasSuffix(strings.ToLower(p), ".app") {
				if err := tc.Install(ctx, surf.udid, p); err != nil {
					return nil, &plugin.RPCError{Code: "internal", Message: err.Error()}
				}
			}
		}
	}
	return map[string]bool{"ok": true}, nil
}

func (s *iosPluginServer) handleToolbarAction(ctx context.Context, raw json.RawMessage) (any, error) {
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
	default:
		return nil, &plugin.RPCError{Code: "bad_request", Message: fmt.Sprintf("unknown action %q", p.ActionID)}
	}
}

func (s *iosPluginServer) handleCLIExec(ctx context.Context, raw json.RawMessage) (any, error) {
	var p struct {
		Args []string `json:"args"`
		JSON bool     `json:"json"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &plugin.RPCError{Code: "bad_request", Message: err.Error()}
	}
	var outBuf, errBuf bytes.Buffer
	code := s.runIOSCLI(ctx, p.Args, p.JSON, &outBuf, &errBuf)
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
		return iossim.Device{}, fmt.Errorf("iOS simulator %q not found", want)
	}
	if len(booted) == 0 {
		return iossim.Device{}, errors.New("no booted iOS simulator found")
	}
	return booted[0], nil
}

func (s *iosPluginServer) runIOSCLI(ctx context.Context, args []string, asJSON bool, out, errOut *bytes.Buffer) int {
	var clean []string
	for _, a := range args {
		if a == "--json" {
			asJSON = true
			continue
		}
		clean = append(clean, a)
	}
	if len(clean) == 0 || clean[0] == "-h" || clean[0] == "--help" || clean[0] == "help" {
		fmt.Fprintln(out, "Usage: posse ios <guide|devices|observe|screenshot|boot|shutdown|install|launch|stop|open-url|sim|logs> [options]")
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
		fmt.Fprintf(errOut, "posse ios %s: %v\n", sub, err)
		return 1
	}

	if sub == "guide" {
		if len(rest) > 0 && rest[0] == "--skill" {
			fmt.Fprint(out, "---\nname: posse-ios\ndescription: \"Inspect, debug, and control local iOS simulators with posse ios.\"\n---\n\nBefore running any `posse ios` command, run `posse ios guide`.\n")
			return 0
		}
		fmt.Fprint(out, iosGuide)
		return 0
	}

	tc, err := iossim.DiscoverToolchain("")
	if err != nil {
		return fail(err)
	}

	switch sub {
	case "devices":
		sims, err := tc.ListDevices(ctx)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"devices": sims}, func() {
			for _, d := range sims {
				fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", d.UDID, d.Name, d.Runtime, d.State)
			}
		})

	case "boot":
		if len(rest) == 0 {
			return fail(errors.New("usage: posse ios boot <udid>"))
		}
		if err := tc.Boot(ctx, rest[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]string{"udid": rest[0], "state": "Booted"}, func() {
			fmt.Fprintf(out, "Booted simulator %s\n", rest[0])
		})

	case "shutdown":
		if len(rest) == 0 {
			return fail(errors.New("usage: posse ios shutdown <udid>"))
		}
		if err := tc.Shutdown(ctx, rest[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]string{"udid": rest[0], "state": "Shutdown"}, func() {
			fmt.Fprintf(out, "Shut down simulator %s\n", rest[0])
		})

	case "install":
		if len(rest) < 2 {
			return fail(errors.New("usage: posse ios install <udid> <app-path>"))
		}
		if err := tc.Install(ctx, rest[0], rest[1]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"installed": true}, func() {
			fmt.Fprintf(out, "Installed %s on %s\n", rest[1], rest[0])
		})

	case "launch":
		if len(rest) < 2 {
			return fail(errors.New("usage: posse ios launch <udid> <bundle-id>"))
		}
		pid, err := tc.Launch(ctx, rest[0], rest[1], rest[2:]...)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]string{"pid": pid}, func() {
			fmt.Fprintf(out, "Launched %s (%s)\n", rest[1], pid)
		})

	case "stop":
		if len(rest) < 2 {
			return fail(errors.New("usage: posse ios stop <udid> <bundle-id>"))
		}
		if err := tc.Terminate(ctx, rest[0], rest[1]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"stopped": true}, func() {
			fmt.Fprintf(out, "Stopped %s on %s\n", rest[1], rest[0])
		})

	case "open-url":
		if len(rest) < 2 {
			return fail(errors.New("usage: posse ios open-url <udid> <url>"))
		}
		if err := tc.OpenURL(ctx, rest[0], rest[1]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"opened": true}, func() {
			fmt.Fprintf(out, "Opened %s on %s\n", rest[1], rest[0])
		})

	case "observe":
		udid, useOCR, query := parseObserveArgs(rest)
		dev, err := resolveBootedSimulator(ctx, tc, udid)
		if err != nil {
			return fail(err)
		}
		var obs *deviceui.Observation
		if useOCR {
			tmpPath := filepath.Join(os.TempDir(), fmt.Sprintf("posse-ios-ocr-%d.png", time.Now().UnixNano()))
			defer os.Remove(tmpPath)
			if err := tc.Screenshot(ctx, dev.UDID, tmpPath); err != nil {
				return fail(err)
			}
			f, err := os.Open(tmpPath)
			if err != nil {
				return fail(err)
			}
			cfg, _, derr := image.DecodeConfig(f)
			f.Close()
			if derr != nil {
				return fail(derr)
			}
			boxes, err := ocr.RecognizeFile(ctx, tmpPath, ocr.Options{Accurate: s.accurate})
			if err != nil {
				return fail(err)
			}
			obs = ocr.ToObservation(boxes, cfg.Width, cfg.Height, "ocr")
		} else {
			obs, err = iossim.ObserveHeadless(ctx, tc, dev.UDID)
			if err != nil {
				return fail(err)
			}
		}
		filtered, err := deviceui.Filter(obs, deviceui.FilterOptions{Query: query})
		if err != nil {
			return fail(err)
		}
		return emit(filtered, func() {
			fmt.Fprint(out, deviceui.FormatText(filtered))
		})

	case "screenshot":
		udid, outPath := parseScreenshotArgs(rest)
		dev, err := resolveBootedSimulator(ctx, tc, udid)
		if err != nil {
			return fail(err)
		}
		if outPath == "" {
			outPath = filepath.Join(os.TempDir(), fmt.Sprintf("posse-ios-%d.png", time.Now().UnixMilli()))
		}
		if err := tc.Screenshot(ctx, dev.UDID, outPath); err != nil {
			return fail(err)
		}
		return emit(map[string]string{"udid": dev.UDID, "path": outPath}, func() {
			fmt.Fprintln(out, outPath)
		})

	case "logs":
		udid, _ := parseScreenshotArgs(rest)
		dev, err := resolveBootedSimulator(ctx, tc, udid)
		if err != nil {
			return fail(err)
		}
		logs, err := tc.ReadLogs(ctx, dev.UDID, "1m", "", 100)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]string{"udid": dev.UDID, "logs": logs}, func() {
			fmt.Fprintln(out, logs)
		})

	default:
		return fail(fmt.Errorf("unknown subcommand %q (run `posse ios guide`)", sub))
	}
}

func parseObserveArgs(args []string) (udid string, useOCR bool, query string) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--ocr":
			useOCR = true
		case "-u", "--udid":
			if i+1 < len(args) {
				i++
				udid = args[i]
			}
		case "-q", "--query":
			if i+1 < len(args) {
				i++
				query = args[i]
			}
		}
	}
	return udid, useOCR, query
}

func parseScreenshotArgs(args []string) (udid, outPath string) {
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-u", "--udid":
			if i+1 < len(args) {
				i++
				udid = args[i]
			}
		case "-o", "--out":
			if i+1 < len(args) {
				i++
				outPath = args[i]
			}
		}
	}
	return udid, outPath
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
		if surf.sess != nil {
			_ = surf.sess.Close()
		}
		if surf.ring != nil {
			_ = surf.ring.Close()
		}
	}
}
