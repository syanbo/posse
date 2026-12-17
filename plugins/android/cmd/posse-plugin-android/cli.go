package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"posse/internal/deviceui"
	"posse/internal/plugin"
	"posse/plugins/android/internal/androiddevice"
	"posse/plugins/android/internal/androidmirror"
	"posse/plugins/android/internal/androidthrottle"
)

type androidBatchStep struct {
	Action    string `json:"action"`
	Ref       string `json:"ref,omitempty"`
	X         int    `json:"x,omitempty"`
	Y         int    `json:"y,omitempty"`
	X1        int    `json:"x1,omitempty"`
	Y1        int    `json:"y1,omitempty"`
	X2        int    `json:"x2,omitempty"`
	Y2        int    `json:"y2,omitempty"`
	Direction string `json:"direction,omitempty"`
	Duration  int    `json:"durationMs,omitempty"`
	Long      bool   `json:"long,omitempty"`
	Double    bool   `json:"double,omitempty"`
	Text      string `json:"text,omitempty"`
	Clear     bool   `json:"clear,omitempty"`
	Enter     bool   `json:"enter,omitempty"`
	Key       string `json:"key,omitempty"`
	Present   string `json:"present,omitempty"`
	Absent    string `json:"absent,omitempty"`
	TimeoutMs int    `json:"timeoutMs,omitempty"`
	SleepMs   int    `json:"sleepMs,omitempty"`
}

var androidNamedKeys = map[string]int{
	"back":      4,
	"home":      3,
	"recent":    187,
	"recents":   187,
	"enter":     66,
	"return":    66,
	"wake":      224,
	"power":     26,
	"dpadup":    19,
	"up":        19,
	"dpaddown":  20,
	"down":      20,
	"dpadleft":  21,
	"left":      21,
	"dpadright": 22,
	"right":     22,
	"del":       67,
	"backspace": 67,
	"delete":    112,
	"tab":       61,
	"escape":    111,
	"esc":       111,
	"space":     62,
	"volup":     24,
	"voldown":   25,
}

func parseAndroidKeyCode(name string) (int, bool) {
	code, ok := androidNamedKeys[strings.ToLower(strings.TrimSpace(name))]
	return code, ok
}

func (s *androidPluginServer) snapshotStore(serial string) *deviceui.SnapshotStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.snaps[serial]
	if !ok {
		st = &deviceui.SnapshotStore{}
		s.snaps[serial] = st
	}
	return st
}

func (s *androidPluginServer) hierarchyDaemon(cli androidmirror.Client, serial string) *androiddevice.HierarchyDaemon {
	s.mu.Lock()
	defer s.mu.Unlock()
	hd, ok := s.hds[serial]
	if !ok {
		hd = androiddevice.NewHierarchyDaemon(cli, serial)
		s.hds[serial] = hd
	}
	return hd
}

func (s *androidPluginServer) findSurfaceBySerial(serial string) *androidSurface {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, surf := range s.surfaces {
		if surf != nil && surf.serial == serial {
			return surf
		}
	}
	return nil
}

func (s *androidPluginServer) observeAndroid(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, opts deviceui.FilterOptions) (deviceui.FilteredObservation, *deviceui.Observation, error) {
	hd := s.hierarchyDaemon(cli, dev.Serial)
	capRes, err := dev.CaptureHierarchy(ctx, hd)
	if err != nil {
		capRes, err = dev.CaptureHierarchyFallback(ctx)
		if err != nil {
			return deviceui.FilteredObservation{}, nil, err
		}
	}
	protected, _ := dev.ScreenProtected(ctx)
	obs, err := deviceui.ParseXML(capRes.XML, capRes.Width, capRes.Height, capRes.Source, protected)
	if err != nil {
		return deviceui.FilteredObservation{}, nil, err
	}
	if top, err := dev.TopActivity(ctx); err == nil && top.Package != "" {
		obs.ForegroundPackage = top.Package
	}
	s.snapshotStore(dev.Serial).Save(obs, 0)
	filtered, err := deviceui.Filter(obs, opts)
	if err != nil {
		return deviceui.FilteredObservation{}, nil, err
	}
	return filtered, obs, nil
}

func (s *androidPluginServer) resolveAndroidPoint(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, args []string) (pt image.Point, rest []string, err error) {
	if len(args) == 0 {
		return image.Point{}, nil, errors.New("target ref or x y coordinates required")
	}
	if isElementRef(args[0]) {
		store := s.snapshotStore(dev.Serial)
		node, _, rerr := store.ResolveRef(args[0], 0)
		if rerr != nil {
			return image.Point{}, nil, fmt.Errorf("resolve %s: %w (run `posse android observe` first)", args[0], rerr)
		}
		return node.Bounds.Center(), args[1:], nil
	}
	if len(args) < 2 {
		return image.Point{}, nil, errors.New("provide either element ref (e.g. e3) or x y coordinates")
	}
	x, err1 := strconv.Atoi(args[0])
	y, err2 := strconv.Atoi(args[1])
	if err1 != nil || err2 != nil {
		return image.Point{}, nil, fmt.Errorf("invalid coordinates %q %q", args[0], args[1])
	}
	return image.Pt(x, y), args[2:], nil
}

func isElementRef(s string) bool {
	if len(s) < 2 || (s[0] != 'e' && s[0] != 'E') {
		return false
	}
	_, err := strconv.Atoi(s[1:])
	return err == nil
}

func (s *androidPluginServer) androidDisplaySize(ctx context.Context, dev androiddevice.Device) (int, int) {
	if sz, ok := s.snapshotStore(dev.Serial).PhysicalSize(0); ok && sz.X > 0 && sz.Y > 0 {
		return sz.X, sz.Y
	}
	if w, h, err := dev.DisplaySize(ctx); err == nil && w > 0 && h > 0 {
		return w, h
	}
	return 1080, 2400
}

func directionSwipeCoords(dir string, w, h int) (x1, y1, x2, y2 int, ok bool) {
	cx, cy := w/2, h/2
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "up":
		return cx, h * 3 / 4, cx, h / 4, true
	case "down":
		return cx, h / 4, cx, h * 3 / 4, true
	case "left":
		return w * 4 / 5, cy, w / 5, cy, true
	case "right":
		return w / 5, cy, w * 4 / 5, cy, true
	default:
		return 0, 0, 0, 0, false
	}
}

func (s *androidPluginServer) mapPhysicalToSurface(ctx context.Context, dev androiddevice.Device, surf *androidSurface, x, y int) (sx, sy, sw, sh int, ok bool) {
	if surf == nil || surf.sess == nil {
		return 0, 0, 0, 0, false
	}
	surf.frameMu.RLock()
	fw, fh := surf.frameW, surf.frameH
	surf.frameMu.RUnlock()
	if fw <= 0 || fh <= 0 {
		return 0, 0, 0, 0, false
	}
	pw, ph := s.androidDisplaySize(ctx, dev)
	if pw <= 0 || ph <= 0 {
		return 0, 0, 0, 0, false
	}
	// 方向不一致时退回物理坐标 ADB 输入，避免横竖屏切换瞬间点偏。
	if (pw > ph) != (fw > fh) {
		return 0, 0, 0, 0, false
	}
	sx = max(0, min(fw-1, (x*fw)/pw))
	sy = max(0, min(fh-1, (y*fh)/ph))
	return sx, sy, fw, fh, true
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (s *androidPluginServer) performAndroidTap(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, pt image.Point, longPress, doubleTap bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if surf := s.findSurfaceBySerial(dev.Serial); surf != nil {
		if sx, sy, sw, sh, ok := s.mapPhysicalToSurface(ctx, dev, surf, pt.X, pt.Y); ok {
			if err := ctx.Err(); err != nil {
				return err
			}
			s.notifyCursor(plugin.SurfaceCursor{SessionID: surf.id, Kind: "tap", X1: sx, Y1: sy, Width: sw, Height: sh})
			tapOnce := func(hold time.Duration) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				if err := surf.sess.Touch(androidmirror.Down, sx, sy, sw, sh); err != nil {
					return err
				}
				if err := sleepCtx(ctx, hold); err != nil {
					_ = surf.sess.Touch(androidmirror.Cancel, sx, sy, sw, sh)
					return err
				}
				return surf.sess.Touch(androidmirror.Up, sx, sy, sw, sh)
			}
			if longPress {
				return tapOnce(650 * time.Millisecond)
			}
			if doubleTap {
				if err := tapOnce(35 * time.Millisecond); err != nil {
					return err
				}
				if err := sleepCtx(ctx, 80*time.Millisecond); err != nil {
					return err
				}
				return tapOnce(35 * time.Millisecond)
			}
			return tapOnce(35 * time.Millisecond)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if longPress {
		_, err := cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "swipe",
			strconv.Itoa(pt.X), strconv.Itoa(pt.Y), strconv.Itoa(pt.X), strconv.Itoa(pt.Y), "650")
		return err
	}
	if doubleTap {
		if _, err := cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "tap", strconv.Itoa(pt.X), strconv.Itoa(pt.Y)); err != nil {
			return err
		}
		if err := sleepCtx(ctx, 80*time.Millisecond); err != nil {
			return err
		}
		_, err := cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "tap", strconv.Itoa(pt.X), strconv.Itoa(pt.Y))
		return err
	}
	_, err := cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "tap", strconv.Itoa(pt.X), strconv.Itoa(pt.Y))
	return err
}

func (s *androidPluginServer) performAndroidSwipe(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, x1, y1, x2, y2, ms int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ms < 50 || ms > 3000 {
		ms = 300
	}
	if surf := s.findSurfaceBySerial(dev.Serial); surf != nil {
		sx1, sy1, sw, sh, ok1 := s.mapPhysicalToSurface(ctx, dev, surf, x1, y1)
		sx2, sy2, _, _, ok2 := s.mapPhysicalToSurface(ctx, dev, surf, x2, y2)
		if ok1 && ok2 {
			if err := ctx.Err(); err != nil {
				return err
			}
			s.notifyCursor(plugin.SurfaceCursor{SessionID: surf.id, Kind: "swipe", X1: sx1, Y1: sy1, X2: sx2, Y2: sy2, Width: sw, Height: sh, DurationMs: ms})
			if err := surf.sess.Touch(androidmirror.Down, sx1, sy1, sw, sh); err != nil {
				return err
			}
			steps := max(4, min(24, ms/16))
			stepDur := time.Duration(ms/steps) * time.Millisecond
			for i := 1; i <= steps; i++ {
				if err := sleepCtx(ctx, stepDur); err != nil {
					_ = surf.sess.Touch(androidmirror.Cancel, sx1, sy1, sw, sh)
					return err
				}
				cx := sx1 + ((sx2 - sx1) * i / steps)
				cy := sy1 + ((sy2 - sy1) * i / steps)
				if err := surf.sess.Touch(androidmirror.Move, cx, cy, sw, sh); err != nil {
					return err
				}
			}
			if err := ctx.Err(); err != nil {
				_ = surf.sess.Touch(androidmirror.Cancel, sx2, sy2, sw, sh)
				return err
			}
			return surf.sess.Touch(androidmirror.Up, sx2, sy2, sw, sh)
		}
	}
	_, err := cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "swipe",
		strconv.Itoa(x1), strconv.Itoa(y1), strconv.Itoa(x2), strconv.Itoa(y2), strconv.Itoa(ms))
	return err
}

func (s *androidPluginServer) performAndroidKey(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, keyName string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	code, ok := parseAndroidKeyCode(keyName)
	if !ok {
		return fmt.Errorf("unknown Android key %q", keyName)
	}
	if code == 224 {
		return s.wakeAndroidDevice(ctx, cli, dev.Serial, s.findSurfaceBySerial(dev.Serial))
	}
	if surf := s.findSurfaceBySerial(dev.Serial); surf != nil && surf.sess != nil {
		if err := surf.sess.Key(code); err == nil {
			return nil
		}
	}
	_, err := cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "keyevent", strconv.Itoa(code))
	return err
}

func (s *androidPluginServer) performAndroidFill(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, target *image.Point, text string, clearFirst, pressEnter bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if target != nil {
		if err := s.performAndroidTap(ctx, cli, dev, *target, false, false); err != nil {
			return err
		}
		if err := sleepCtx(ctx, 150*time.Millisecond); err != nil {
			return err
		}
	}
	if clearFirst {
		if err := ctx.Err(); err != nil {
			return err
		}
		// Ctrl+A + Backspace 清空焦点输入框
		_, _ = cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "keycombination", "113", "29")
		_, _ = cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "keyevent", "67")
		if err := sleepCtx(ctx, 80*time.Millisecond); err != nil {
			return err
		}
	}
	if text != "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		if surf := s.findSurfaceBySerial(dev.Serial); surf != nil && surf.sess != nil {
			if err := s.pasteTextToSurface(surf, text, true); err != nil {
				return err
			}
		} else {
			// 未开投屏会话时，若为可打印 ASCII 直接 input text，非 ASCII 打开短暂控制会话粘贴 UTF-8。
			if isSimpleASCII(text) {
				escaped := escapeADBInputText(text)
				if _, err := cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "text", escaped); err != nil {
					return err
				}
			} else {
				sess, err := cli.Open(ctx, dev.Serial, true)
				if err != nil {
					return err
				}
				perr := sess.Paste(text)
				sess.Close()
				if perr != nil {
					return perr
				}
			}
		}
	}
	if pressEnter {
		if err := sleepCtx(ctx, 60*time.Millisecond); err != nil {
			return err
		}
		return s.performAndroidKey(ctx, cli, dev, "enter")
	}
	return nil
}

func isSimpleASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

func escapeADBInputText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ':
			b.WriteString("%s")
		case '\\', '"', '\'', '&', ';', '(', ')', '<', '>', '|', '*', '?', '~', '$', '`':
			b.WriteByte('\\')
			b.WriteByte(s[i])
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func parseWaitCondition(spec string) (deviceui.Condition, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return deviceui.Condition{}, errors.New("empty wait condition")
	}
	if !strings.Contains(spec, "=") {
		return deviceui.Condition{Text: spec}, nil
	}
	var c deviceui.Condition
	for _, part := range strings.Split(spec, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.TrimSpace(v)
		switch k {
		case "text":
			c.Text = v
		case "label":
			c.Label = v
		case "id":
			c.ID = v
		case "type":
			c.Type = v
		case "trait":
			c.Trait = v
		}
	}
	if err := c.Validate(); err != nil {
		return deviceui.Condition{}, err
	}
	return c, nil
}

func (s *androidPluginServer) captureAndroidScreenshot(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, outPath string, annotate bool) (string, int, int, error) {
	var img image.Image
	if surf := s.findSurfaceBySerial(dev.Serial); surf != nil {
		surf.frameMu.RLock()
		if surf.lastFrame != nil {
			img = surf.lastFrame
		}
		surf.frameMu.RUnlock()
	}
	if img == nil {
		raw, err := cli.DeviceRaw(ctx, dev.Serial, "exec-out", "screencap", "-p")
		if err != nil {
			return "", 0, 0, err
		}
		decoded, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return "", 0, 0, fmt.Errorf("decode screencap: %w", err)
		}
		img = decoded
	}
	if annotate {
		_, obs, err := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
		if err == nil && obs != nil {
			img = deviceui.AnnotateFrame(img, obs)
		}
	}
	if outPath == "" {
		outPath = filepath.Join(os.TempDir(), fmt.Sprintf("posse-android-%d.jpg", time.Now().UnixMilli()))
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return "", 0, 0, err
	}
	var buf bytes.Buffer
	if strings.HasSuffix(strings.ToLower(outPath), ".png") {
		if err := png.Encode(&buf, img); err != nil {
			return "", 0, 0, err
		}
	} else {
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
			return "", 0, 0, err
		}
	}
	if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
		return "", 0, 0, err
	}
	b := img.Bounds()
	return outPath, b.Dx(), b.Dy(), nil
}

func (s *androidPluginServer) runAndroidCLI(ctx context.Context, args []string, asJSON bool, stdin string, out, errOut *bytes.Buffer) int {
	var clean []string
	for _, a := range args {
		if a == "--json" {
			asJSON = true
			continue
		}
		clean = append(clean, a)
	}
	if len(clean) == 0 || clean[0] == "-h" || clean[0] == "--help" || clean[0] == "help" {
		fmt.Fprintln(out, "Usage: posse android <guide|devices|connect|pair|disconnect|observe|screenshot|tap|swipe|fill|key|wait|batch|install|launch|stop|clear-data|uninstall|open-url|top|logcat|info|network|crashes|rotate|throttle|push|pull|mkdir|rm|mv|find|read> [options]")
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

	postObserve := func(dev androiddevice.Device, noObserve bool) any {
		if noObserve || ctx.Err() != nil {
			return nil
		}
		if err := sleepCtx(ctx, 180*time.Millisecond); err != nil {
			return nil
		}
		if f, _, err := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{}); err == nil {
			return f
		}
		return nil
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

	case "connect":
		if len(rest) == 0 {
			return fail(errors.New("usage: posse android connect <host:port>"))
		}
		addr := androidmirror.NormalizeWirelessAddress(rest[0])
		if err := cli.Connect(ctx, addr); err != nil {
			return fail(err)
		}
		return emit(map[string]any{"connected": true, "address": addr}, func() {
			fmt.Fprintf(out, "Connected %s\n", addr)
		})

	case "pair":
		if len(rest) < 2 {
			return fail(errors.New("usage: posse android pair <host:port> <code>"))
		}
		addr := androidmirror.NormalizeWirelessAddress(rest[0])
		if err := cli.Pair(ctx, addr, rest[1]); err != nil {
			return fail(err)
		}
		return emit(map[string]any{"paired": true, "address": addr}, func() {
			fmt.Fprintf(out, "Paired %s\n", addr)
		})

	case "disconnect":
		if len(rest) == 0 {
			return fail(errors.New("usage: posse android disconnect <host:port>"))
		}
		if err := cli.Disconnect(ctx, rest[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]any{"disconnected": true, "address": rest[0]}, func() {
			fmt.Fprintf(out, "Disconnected %s\n", rest[0])
		})

	case "observe":
		var serial, query string
		limit := 0
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "-q", "--query":
				if i+1 < len(rest) {
					i++
					query = rest[i]
				}
			case "--limit":
				if i+1 < len(rest) {
					i++
					limit, _ = strconv.Atoi(rest[i])
				}
			}
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		filtered, _, err := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{Query: query, Limit: limit})
		if err != nil {
			return fail(err)
		}
		return emit(filtered, func() {
			fmt.Fprint(out, deviceui.FormatText(filtered))
		})

	case "screenshot":
		var serial, outPath string
		var annotate bool
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "-o", "--out":
				if i+1 < len(rest) {
					i++
					outPath = rest[i]
				}
			case "--annotate":
				annotate = true
			}
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		saved, w, h, err := s.captureAndroidScreenshot(ctx, cli, dev, outPath, annotate)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"path": saved, "width": w, "height": h, "annotated": annotate}, func() {
			fmt.Fprintln(out, saved)
		})

	case "tap":
		var serial string
		var longPress, doubleTap, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--long":
				longPress = true
			case "--double":
				doubleTap = true
			case "--no-observe":
				noObserve = true
			default:
				pos = append(pos, rest[i])
			}
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		pt, _, err := s.resolveAndroidPoint(ctx, cli, dev, pos)
		if err != nil {
			return fail(err)
		}
		if err := s.performAndroidTap(ctx, cli, dev, pt, longPress, doubleTap); err != nil {
			return fail(err)
		}
		obs := postObserve(dev, noObserve)
		return emit(map[string]any{"tapped": true, "x": pt.X, "y": pt.Y, "observation": obs}, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Tapped %d,%d\n", pt.X, pt.Y)
			}
		})

	case "swipe":
		var serial string
		ms := 300
		var noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--ms":
				if i+1 < len(rest) {
					i++
					ms, _ = strconv.Atoi(rest[i])
				}
			case "--no-observe":
				noObserve = true
			default:
				pos = append(pos, rest[i])
			}
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		var x1, y1, x2, y2 int
		if len(pos) == 1 {
			w, h := s.androidDisplaySize(ctx, dev)
			var ok bool
			x1, y1, x2, y2, ok = directionSwipeCoords(pos[0], w, h)
			if !ok {
				return fail(fmt.Errorf("unknown swipe direction %q (use up|down|left|right)", pos[0]))
			}
		} else if len(pos) >= 4 {
			var e1, e2, e3, e4 error
			x1, e1 = strconv.Atoi(pos[0])
			y1, e2 = strconv.Atoi(pos[1])
			x2, e3 = strconv.Atoi(pos[2])
			y2, e4 = strconv.Atoi(pos[3])
			if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
				return fail(errors.New("usage: posse android swipe <x1 y1 x2 y2 | up|down|left|right> [--ms 300]"))
			}
		} else {
			return fail(errors.New("usage: posse android swipe <x1 y1 x2 y2 | up|down|left|right> [--ms 300]"))
		}
		if err := s.performAndroidSwipe(ctx, cli, dev, x1, y1, x2, y2, ms); err != nil {
			return fail(err)
		}
		obs := postObserve(dev, noObserve)
		return emit(map[string]any{"swiped": true, "observation": obs}, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Swiped %d,%d -> %d,%d\n", x1, y1, x2, y2)
			}
		})

	case "fill":
		var serial string
		var clearFirst, pressEnter, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--clear":
				clearFirst = true
			case "--enter":
				pressEnter = true
			case "--no-observe":
				noObserve = true
			default:
				pos = append(pos, rest[i])
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android fill [eN | x y] <text> [--clear] [--enter]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		var target *image.Point
		var text string
		switch {
		case len(pos) >= 2 && isElementRef(pos[0]):
			pt, rem, err := s.resolveAndroidPoint(ctx, cli, dev, pos[:1])
			if err != nil {
				return fail(err)
			}
			_ = rem
			target = &pt
			text = strings.Join(pos[1:], " ")
		case len(pos) >= 3:
			if x, err1 := strconv.Atoi(pos[0]); err1 == nil {
				if y, err2 := strconv.Atoi(pos[1]); err2 == nil {
					pt := image.Pt(x, y)
					target = &pt
					text = strings.Join(pos[2:], " ")
					break
				}
			}
			text = strings.Join(pos, " ")
		default:
			text = strings.Join(pos, " ")
		}
		if err := s.performAndroidFill(ctx, cli, dev, target, text, clearFirst, pressEnter); err != nil {
			return fail(err)
		}
		obs := postObserve(dev, noObserve)
		return emit(map[string]any{"filled": true, "observation": obs}, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintln(out, "Filled text")
			}
		})

	case "key":
		var serial string
		var noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--no-observe":
				noObserve = true
			default:
				pos = append(pos, rest[i])
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android key <back|home|recent|enter|wake|power|dpadUp|dpadDown|dpadLeft|dpadRight|del|tab|escape>"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := s.performAndroidKey(ctx, cli, dev, pos[0]); err != nil {
			return fail(err)
		}
		obs := postObserve(dev, noObserve)
		return emit(map[string]any{"key": pos[0], "observation": obs}, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Sent key %s\n", pos[0])
			}
		})

	case "wait":
		var serial, presentSpec, absentSpec string
		timeout := 10 * time.Second
		poll := 250 * time.Millisecond
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--present":
				if i+1 < len(rest) {
					i++
					presentSpec = rest[i]
				}
			case "--absent":
				if i+1 < len(rest) {
					i++
					absentSpec = rest[i]
				}
			case "--timeout":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						timeout = d
					}
				}
			case "--poll":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d >= 50*time.Millisecond {
						poll = d
					}
				}
			}
		}
		if (presentSpec == "" && absentSpec == "") || (presentSpec != "" && absentSpec != "") {
			return fail(errors.New("specify exactly one of --present or --absent"))
		}
		wantPresent := presentSpec != ""
		spec := presentSpec
		if !wantPresent {
			spec = absentSpec
		}
		cond, err := parseWaitCondition(spec)
		if err != nil {
			return fail(err)
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		deadline := time.Now().Add(timeout)
		for {
			filtered, obs, err := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
			if err == nil && obs != nil {
				if wantPresent && deviceui.CheckPresent(obs, []deviceui.Condition{cond}) {
					return emit(map[string]any{"matched": true, "observation": filtered}, func() {
						fmt.Fprint(out, deviceui.FormatText(filtered))
					})
				}
				if !wantPresent {
					if absent, readable := deviceui.CheckAbsent(obs, []deviceui.Condition{cond}); absent && readable {
						return emit(map[string]any{"matched": true, "observation": filtered}, func() {
							fmt.Fprint(out, deviceui.FormatText(filtered))
						})
					}
				}
			}
			if time.Now().After(deadline) {
				return fail(fmt.Errorf("timed out waiting for condition %q", spec))
			}
			select {
			case <-ctx.Done():
				return fail(ctx.Err())
			case <-time.After(poll):
			}
		}

	case "batch":
		var serial, rawJSON string
		var noObserve bool
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--no-observe":
				noObserve = true
			case "--steps":
				if i+1 < len(rest) {
					i++
					rawJSON = rest[i]
				}
			default:
				if rawJSON == "" {
					rawJSON = rest[i]
				}
			}
		}
		if strings.TrimSpace(rawJSON) == "" {
			rawJSON = stdin
		}
		var steps []androidBatchStep
		if err := json.Unmarshal([]byte(rawJSON), &steps); err != nil || len(steps) == 0 {
			return fail(errors.New("provide a non-empty JSON array of steps via stdin or argument"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		for idx, st := range steps {
			if err := ctx.Err(); err != nil {
				return fail(err)
			}
			switch strings.ToLower(st.Action) {
			case "tap":
				var pt image.Point
				if st.Ref != "" {
					node, _, err := s.snapshotStore(dev.Serial).ResolveRef(st.Ref, 0)
					if err != nil {
						return fail(fmt.Errorf("step %d (%s): %w", idx, st.Action, err))
					}
					pt = node.Bounds.Center()
				} else {
					pt = image.Pt(st.X, st.Y)
				}
				if err := s.performAndroidTap(ctx, cli, dev, pt, st.Long, st.Double); err != nil {
					return fail(fmt.Errorf("step %d (tap): %w", idx, err))
				}
			case "swipe":
				x1, y1, x2, y2 := st.X1, st.Y1, st.X2, st.Y2
				if st.Direction != "" {
					w, h := s.androidDisplaySize(ctx, dev)
					var ok bool
					x1, y1, x2, y2, ok = directionSwipeCoords(st.Direction, w, h)
					if !ok {
						return fail(fmt.Errorf("step %d (swipe): unknown direction %q", idx, st.Direction))
					}
				}
				if err := s.performAndroidSwipe(ctx, cli, dev, x1, y1, x2, y2, st.Duration); err != nil {
					return fail(fmt.Errorf("step %d (swipe): %w", idx, err))
				}
			case "fill":
				var target *image.Point
				if st.Ref != "" {
					node, _, err := s.snapshotStore(dev.Serial).ResolveRef(st.Ref, 0)
					if err != nil {
						return fail(fmt.Errorf("step %d (fill): %w", idx, err))
					}
					pt := node.Bounds.Center()
					target = &pt
				} else if st.X > 0 || st.Y > 0 {
					pt := image.Pt(st.X, st.Y)
					target = &pt
				}
				if err := s.performAndroidFill(ctx, cli, dev, target, st.Text, st.Clear, st.Enter); err != nil {
					return fail(fmt.Errorf("step %d (fill): %w", idx, err))
				}
			case "key":
				if err := s.performAndroidKey(ctx, cli, dev, st.Key); err != nil {
					return fail(fmt.Errorf("step %d (key): %w", idx, err))
				}
			case "sleep":
				d := time.Duration(st.SleepMs) * time.Millisecond
				if d > 0 {
					if err := sleepCtx(ctx, min(d, 10*time.Second)); err != nil {
						return fail(err)
					}
				}
			case "wait":
				timeout := time.Duration(st.TimeoutMs) * time.Millisecond
				if timeout <= 0 {
					timeout = 10 * time.Second
				}
				spec := st.Present
				wantPresent := true
				if spec == "" {
					spec = st.Absent
					wantPresent = false
				}
				cond, err := parseWaitCondition(spec)
				if err != nil {
					return fail(fmt.Errorf("step %d (wait): %w", idx, err))
				}
				deadline := time.Now().Add(timeout)
				for {
					if err := ctx.Err(); err != nil {
						return fail(err)
					}
					_, obs, err := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
					if err != nil && ctx.Err() != nil {
						return fail(ctx.Err())
					}
					if err == nil && obs != nil {
						if wantPresent && deviceui.CheckPresent(obs, []deviceui.Condition{cond}) {
							break
						}
						if !wantPresent {
							if abs, ok := deviceui.CheckAbsent(obs, []deviceui.Condition{cond}); abs && ok {
								break
							}
						}
					}
					if time.Now().After(deadline) {
						return fail(fmt.Errorf("step %d (wait): timed out waiting for %q", idx, spec))
					}
					if err := sleepCtx(ctx, 250*time.Millisecond); err != nil {
						return fail(err)
					}
				}
			default:
				return fail(fmt.Errorf("step %d: unknown action %q", idx, st.Action))
			}
		}
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		obs := postObserve(dev, noObserve)
		return emit(map[string]any{"steps": len(steps), "observation": obs}, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Executed %d step(s)\n", len(steps))
			}
		})

	case "push":
		serial, pos := splitSerialFlag(rest)
		if len(pos) < 2 {
			return fail(errors.New("usage: posse android push <local-file> <remote-dir> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := dev.EnsureDir(ctx, pos[1]); err != nil {
			return fail(err)
		}
		if err := dev.Upload(ctx, pos[0], pos[1]); err != nil {
			return fail(err)
		}
		return emit(map[string]any{"pushed": true, "source": pos[0], "dir": pos[1]}, func() {
			fmt.Fprintf(out, "Pushed %s -> %s\n", pos[0], pos[1])
		})

	case "pull":
		serial, pos := splitSerialFlag(rest)
		if len(pos) < 2 {
			return fail(errors.New("usage: posse android pull <remote-file> <local-dir> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		dst := pos[1]
		if st, err := os.Stat(dst); err == nil && st.IsDir() {
			dst = filepath.Join(dst, filepath.Base(pos[0]))
		}
		if err := dev.Download(ctx, pos[0], dst); err != nil {
			return fail(err)
		}
		return emit(map[string]any{"pulled": true, "source": pos[0], "destination": dst}, func() {
			fmt.Fprintf(out, "Pulled %s -> %s\n", pos[0], dst)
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
		var serial string
		opts := androiddevice.LogcatOptions{Lines: 100}
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--pkg":
				if i+1 < len(rest) {
					i++
					opts.Package = rest[i]
				}
			case "--level":
				if i+1 < len(rest) {
					i++
					opts.Level = rest[i]
				}
			case "--tag":
				if i+1 < len(rest) {
					i++
					opts.Tag = rest[i]
				}
			case "--lines":
				if i+1 < len(rest) {
					i++
					opts.Lines, _ = strconv.Atoi(rest[i])
				}
			case "--since":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						opts.Since = d
					}
				}
			case "--clear":
				opts.Clear = true
			}
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		text, err := dev.Logcat(ctx, opts)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]string{"logcat": text}, func() {
			fmt.Fprintln(out, text)
		})

	case "info":
		dev, err := resolveDevice(parseSerialFlag(rest))
		if err != nil {
			return fail(err)
		}
		info, err := dev.Details(ctx)
		if err != nil {
			return fail(err)
		}
		return emit(info, func() {
			fmt.Fprintf(out, "%s %s (Android %s, SDK %s, %s)\nScreen: %dx%d  Battery: %d%% (%s)\n",
				info.Manufacturer, info.Model, info.OSVersion, info.SDKVersion, info.ABI,
				info.ScreenWidth, info.ScreenHeight, info.BatteryLevel, info.BatteryStatus)
		})

	case "network":
		dev, err := resolveDevice(parseSerialFlag(rest))
		if err != nil {
			return fail(err)
		}
		netInfo, err := dev.NetworkStatus(ctx)
		if err != nil {
			return fail(err)
		}
		return emit(netInfo, func() {
			fmt.Fprintf(out, "SSID: %s  IPv4: %s  Proxy: %s:%s  Airplane: %t\n",
				netInfo.SSID, netInfo.IPv4, netInfo.ProxyHost, netInfo.ProxyPort, netInfo.Airplane)
		})

	case "crashes":
		serial, pos := splitSerialFlag(rest)
		lines := 120
		if len(pos) > 0 {
			if n, err := strconv.Atoi(pos[0]); err == nil && n > 0 {
				lines = n
			}
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		text, err := dev.Crashes(ctx, lines)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]string{"crashes": text}, func() {
			fmt.Fprintln(out, text)
		})

	case "clear-data":
		serial, pos := splitSerialFlag(rest)
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android clear-data <package> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := dev.ClearAppData(ctx, pos[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"cleared": true}, func() {
			fmt.Fprintf(out, "Cleared app data for %s\n", pos[0])
		})

	case "uninstall":
		serial, pos := splitSerialFlag(rest)
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android uninstall <package> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := dev.UninstallApp(ctx, pos[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"uninstalled": true}, func() {
			fmt.Fprintf(out, "Uninstalled %s\n", pos[0])
		})

	case "mkdir":
		serial, pos := splitSerialFlag(rest)
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android mkdir <remote-dir> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := dev.Mkdir(ctx, pos[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"ok": true}, func() {
			fmt.Fprintf(out, "Created %s\n", pos[0])
		})

	case "rm":
		serial, pos := splitSerialFlag(rest)
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android rm <remote-path> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := dev.RemovePath(ctx, pos[0]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"removed": true}, func() {
			fmt.Fprintf(out, "Removed %s\n", pos[0])
		})

	case "mv":
		serial, pos := splitSerialFlag(rest)
		if len(pos) < 2 {
			return fail(errors.New("usage: posse android mv <src> <dst> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if err := dev.RenamePath(ctx, pos[0], pos[1]); err != nil {
			return fail(err)
		}
		return emit(map[string]bool{"moved": true}, func() {
			fmt.Fprintf(out, "Moved %s -> %s\n", pos[0], pos[1])
		})

	case "find":
		serial, pos := splitSerialFlag(rest)
		if len(pos) < 2 {
			return fail(errors.New("usage: posse android find <remote-root> <query> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		matches, err := dev.FindFiles(ctx, pos[0], pos[1])
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"paths": matches}, func() {
			for _, m := range matches {
				fmt.Fprintln(out, m)
			}
		})

	case "read":
		serial, pos := splitSerialFlag(rest)
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android read <remote-file> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		data, err := dev.ReadFileHead(ctx, pos[0], 64*1024)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]string{"content": string(data)}, func() {
			_, _ = out.Write(data)
		})

	case "rotate":
		dev, err := resolveDevice(parseSerialFlag(rest))
		if err != nil {
			return fail(err)
		}
		if surf := s.findSurfaceBySerial(dev.Serial); surf != nil && surf.sess != nil {
			if err := surf.sess.Rotate(); err != nil {
				return fail(err)
			}
		} else {
			return fail(errors.New("open the Android mirror first to rotate via scrcpy"))
		}
		return emit(map[string]bool{"rotated": true}, func() {
			fmt.Fprintln(out, "Rotated device")
		})

	case "throttle":
		var serial, preset, upstream string
		var downKBps, upKBps, latencyMs, jitterMs, dropPct int
		var offline, hasCustom bool
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--down":
				if i+1 < len(rest) {
					i++
					downKBps, _ = strconv.Atoi(rest[i])
					hasCustom = true
				}
			case "--up":
				if i+1 < len(rest) {
					i++
					upKBps, _ = strconv.Atoi(rest[i])
					hasCustom = true
				}
			case "--latency", "--rtt":
				if i+1 < len(rest) {
					i++
					latencyMs, _ = strconv.Atoi(rest[i])
					hasCustom = true
				}
			case "--jitter":
				if i+1 < len(rest) {
					i++
					jitterMs, _ = strconv.Atoi(rest[i])
					hasCustom = true
				}
			case "--drop":
				if i+1 < len(rest) {
					i++
					dropPct, _ = strconv.Atoi(rest[i])
					hasCustom = true
				}
			case "--upstream":
				if i+1 < len(rest) {
					i++
					upstream = rest[i]
					if strings.TrimSpace(upstream) != "" {
						hasCustom = true
					}
				}
			case "--offline":
				offline = true
				hasCustom = true
			default:
				if preset == "" && !strings.HasPrefix(rest[i], "-") {
					preset = strings.ToLower(strings.TrimSpace(rest[i]))
				}
			}
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if s.throttle == nil {
			return fail(errors.New("network throttle unavailable"))
		}
		if !hasCustom && upstream == "" && (preset == "" || preset == "status") {
			st := s.throttle.Status(dev.Serial)
			return emit(st, func() {
				if !st.Active {
					fmt.Fprintln(out, "Throttle: off")
					return
				}
				fmt.Fprintf(out, "Throttle: %s (down=%d KB/s up=%d KB/s latency=%dms jitter=%dms drop=%d%% offline=%v conns=%d)\n",
					st.Preset, st.DownKBps, st.UpKBps, st.LatencyMs, st.JitterMs, st.DropPct, st.Offline, st.ActiveConns)
			})
		}
		if preset == "" && hasCustom {
			preset = androidthrottle.PresetCustom
		}
		managedID := ""
		if s.rt != nil {
			managedID = s.rt.ManagedIDForSerial(dev.Serial)
		}
		st, err := s.throttle.Apply(ctx, cli, dev.Serial, managedID, androidthrottle.Profile{
			Preset:    preset,
			DownKBps:  downKBps,
			UpKBps:    upKBps,
			LatencyMs: latencyMs,
			JitterMs:  jitterMs,
			DropPct:   dropPct,
			Offline:   offline,
			Upstream:  upstream,
		}, true)
		if err != nil {
			return fail(err)
		}
		if surf := s.findSurfaceBySerial(dev.Serial); surf != nil {
			s.notifyState(plugin.SurfaceState{SessionID: surf.id, Ready: true, Throttle: surfaceThrottleFromStatus(st)})
		}
		return emit(st, func() {
			if !st.Active {
				fmt.Fprintln(out, "Throttle disabled; restored device proxy")
				return
			}
			fmt.Fprintf(out, "Throttle active: %s (down=%d KB/s up=%d KB/s latency=%dms jitter=%dms drop=%d%%)\n",
				st.Preset, st.DownKBps, st.UpKBps, st.LatencyMs, st.JitterMs, st.DropPct)
		})

	default:
		return fail(fmt.Errorf("unknown subcommand %q (run `posse android guide`)", sub))
	}
}
