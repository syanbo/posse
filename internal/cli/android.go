package cli

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"posse/internal/androidassets"
	"posse/internal/androiddevice"
	"posse/internal/androidmirror"
	"posse/internal/androidui"
	"posse/internal/rpc"
	"posse/internal/skills"
)

//go:embed android_guide.md
var androidGuide string

var androidRefRe = regexp.MustCompile(`^e[1-9]\d*$`)

type androidFlags struct {
	fs      *flag.FlagSet
	serial  *string
	timeout *time.Duration
}

func newAndroidFlags(name string, timeout time.Duration) *androidFlags {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	return &androidFlags{
		fs:      fs,
		serial:  fs.String("s", "", ""),
		timeout: fs.Duration("timeout", timeout, ""),
	}
}

func (f *androidFlags) params(action string, extra map[string]any) map[string]any {
	p := map[string]any{"action": action}
	if ws := os.Getenv("POSSE_WORKSPACE_ID"); ws != "" {
		p["workspace"] = ws
	}
	if term := caller(); term != "" {
		p["terminal"] = term
	}
	if *f.serial != "" {
		p["device"] = *f.serial
	}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

func (e *env) androidAppTimeout(base time.Duration, allowApprovalWait bool) time.Duration {
	if base <= 0 {
		base = 15 * time.Second
	}
	if allowApprovalWait {
		return base + 35*time.Second
	}
	return base
}

func (e *env) callAndroidCtl(timeout time.Duration, params, out any) error {
	err := e.callApp(timeout, "android.ctl", params, out)
	if err == nil {
		return nil
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case codeNoWindow:
			return &rpc.Error{Code: codeNoWindow, Message: "the Posse window is not open; interactive Android actions require the Posse window"}
		case rpc.CodeTimeout:
			if strings.Contains(re.Message, "web page") {
				return rpc.Errorf(rpc.CodeTimeout, "no answer from the Posse window within %s", timeout)
			}
		}
	}
	return err
}

// resolveHeadlessDevice 为不依赖投屏窗口的 ADB 开发命令解析目标设备序列号：
// 优先采用 -s；否则尝试向窗口查询当前终端绑定的设备；再退回到唯一就绪的本地设备。
func (e *env) resolveHeadlessDevice(ctx context.Context, explicit string) (androiddevice.Device, androidmirror.Client, error) {
	adb, server, err := androidassets.Paths()
	if err != nil {
		return androiddevice.Device{}, androidmirror.Client{}, err
	}
	client := androidmirror.Client{ADBPath: adb, ServerPath: server}
	serial := strings.TrimSpace(explicit)
	if serial == "" {
		var st struct {
			BoundDevice string `json:"boundDevice"`
		}
		p := map[string]any{"action": "status"}
		if term := caller(); term != "" {
			p["terminal"] = term
		}
		if err := e.callApp(400*time.Millisecond, "android.ctl", p, &st); err == nil && st.BoundDevice != "" {
			serial = st.BoundDevice
		}
	}
	if serial == "" {
		devs, err := client.Devices(ctx)
		if err != nil {
			return androiddevice.Device{}, client, err
		}
		var ready []androidmirror.Device
		for _, d := range devs {
			if d.Ready() {
				ready = append(ready, d)
			}
		}
		switch len(ready) {
		case 0:
			return androiddevice.Device{}, client, rpc.Errorf(rpc.CodeNotFound, "no ready Android device detected")
		case 1:
			serial = ready[0].ID
		default:
			return androiddevice.Device{}, client, rpc.Errorf(rpc.CodeBadRequest, "multiple Android devices are connected; pass -s <serial>")
		}
	}
	return androiddevice.Device{Bridge: client, Serial: serial}, client, nil
}

func signalContext(timeout time.Duration) (context.Context, context.CancelFunc) {
	base, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	if timeout > 0 {
		ctx, cancel := context.WithTimeout(base, timeout)
		return ctx, func() {
			cancel()
			stop()
		}
	}
	return base, stop
}

func cmdAndroid(e *env, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(e.out, androidGuide)
		return nil
	}
	return fmt.Errorf("unknown command %q; see posse android guide", "android "+args[0])
}

func cmdAndroidGuide(e *env, args []string) error {
	fs := flag.NewFlagSet("android guide", flag.ContinueOnError)
	asSkill := fs.Bool("skill", false, "")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if *asSkill {
		fmt.Fprint(e.out, skills.AndroidFrontmatter())
	}
	fmt.Fprint(e.out, androidGuide)
	return nil
}

func cmdAndroidDevices(e *env, args []string) error {
	f := newAndroidFlags("android devices", 10*time.Second)
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	var statusResp struct {
		Devices []struct {
			ID            string `json:"id"`
			Name          string `json:"name"`
			State         string `json:"state"`
			BoundTerminal string `json:"boundTerminal,omitempty"`
			AgentAllowed  bool   `json:"agentAllowed,omitempty"`
			Open          bool   `json:"open,omitempty"`
		} `json:"devices"`
		BoundDevice string `json:"boundDevice,omitempty"`
	}
	var raw json.RawMessage
	if err := e.callApp(1500*time.Millisecond, "android.ctl", f.params("status", nil), &raw); err == nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, &statusResp)
		if len(statusResp.Devices) > 0 {
			return e.emit(raw, func() {
				for _, d := range statusResp.Devices {
					mark := " "
					if d.ID == statusResp.BoundDevice {
						mark = "*"
					}
					extra := ""
					if d.AgentAllowed {
						extra = " [agent]"
					} else if d.Open {
						extra = " [open]"
					}
					fmt.Fprintf(e.out, "%s %s\t%s\t%s%s\n", mark, d.ID, d.State, d.Name, extra)
				}
			})
		}
	}
	// 窗口未开或尚未枚举完成时直接查内置 ADB。
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	adb, server, err := androidassets.Paths()
	if err != nil {
		return err
	}
	devs, err := (androidmirror.Client{ADBPath: adb, ServerPath: server}).Devices(ctx)
	if err != nil {
		return err
	}
	return e.emit(map[string]any{"devices": devs}, func() {
		if len(devs) == 0 {
			fmt.Fprintln(e.out, "no Android devices connected")
			return
		}
		for _, d := range devs {
			name := d.Name
			if name == "" {
				name = d.ID
			}
			fmt.Fprintf(e.out, "  %s\t%s\t%s\n", d.ID, d.State, name)
		}
	})
}

func cmdAndroidObserve(e *env, args []string) error {
	f := newAndroidFlags("android observe", 15*time.Second)
	query := f.fs.String("query", "", "")
	limit := f.fs.Int("limit", 0, "")
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	hasQuery := false
	f.fs.Visit(func(fl *flag.Flag) {
		if fl.Name == "query" {
			hasQuery = true
		}
	})
	extra := map[string]any{
		"query":    *query,
		"hasQuery": hasQuery,
		"limit":    *limit,
	}
	var raw json.RawMessage
	err := e.callAndroidCtl(*f.timeout, f.params("observe", extra), &raw)
	if err == nil {
		var r struct {
			Text string `json:"text"`
		}
		_ = json.Unmarshal(raw, &r)
		return e.emit(raw, func() { fmt.Fprint(e.out, r.Text) })
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeNoWindow {
		return err
	}
	// 窗口未打开时无头回退直连内置 ADB 读树。
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, derr := e.resolveHeadlessDevice(ctx, *f.serial)
	if derr != nil {
		return derr
	}
	cap, cerr := dev.CaptureHierarchy(ctx, nil)
	if cerr != nil {
		return cerr
	}
	obs, perr := androidui.ParseXML(cap.XML, cap.Width, cap.Height, cap.Source, false)
	if perr != nil {
		return perr
	}
	obs.SnapshotID = "headless"
	filtered, ferr := androidui.Filter(obs, androidui.FilterOptions{Query: *query, HasQuery: hasQuery, Limit: *limit})
	if ferr != nil {
		return rpc.Errorf(rpc.CodeBadRequest, "%s", ferr.Error())
	}
	txt := androidui.FormatText(filtered)
	return e.emit(map[string]any{
		"text":              txt,
		"width":             obs.Width,
		"height":            obs.Height,
		"foregroundPackage": obs.ForegroundPackage,
		"source":            obs.Source,
		"nodes":             filtered.Nodes,
	}, func() { fmt.Fprint(e.out, txt) })
}

func cmdAndroidScreenshot(e *env, args []string) error {
	f := newAndroidFlags("android screenshot", 15*time.Second)
	outPath := f.fs.String("o", "", "")
	annotate := f.fs.Bool("annotate", false, "")
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	absOut := ""
	if *outPath != "" {
		var err error
		absOut, err = filepath.Abs(*outPath)
		if err != nil {
			return err
		}
	} else {
		absOut = filepath.Join(os.TempDir(), fmt.Sprintf("posse-android-%d.jpg", time.Now().UnixNano()))
	}
	extra := map[string]any{"annotate": *annotate}
	var ctlResp struct {
		Data           []byte `json:"data"`
		MimeType       string `json:"mimeType"`
		Width          int    `json:"width"`
		Height         int    `json:"height"`
		PhysicalWidth  int    `json:"physicalWidth,omitempty"`
		PhysicalHeight int    `json:"physicalHeight,omitempty"`
		Generation     uint64 `json:"generation,omitempty"`
		SnapshotID     string `json:"snapshotId,omitempty"`
		Annotated      bool   `json:"annotated"`
	}
	err := e.callAndroidCtl(*f.timeout, f.params("screenshot", extra), &ctlResp)
	if err == nil {
		if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(absOut, ctlResp.Data, 0o600); err != nil {
			return err
		}
		meta := map[string]any{
			"path":           absOut,
			"mimeType":       ctlResp.MimeType,
			"width":          ctlResp.Width,
			"height":         ctlResp.Height,
			"physicalWidth":  ctlResp.PhysicalWidth,
			"physicalHeight": ctlResp.PhysicalHeight,
			"generation":     ctlResp.Generation,
			"snapshotId":     ctlResp.SnapshotID,
			"annotated":      ctlResp.Annotated,
		}
		return e.emit(meta, func() {
			if ctlResp.Annotated {
				fmt.Fprintf(e.out, "%s (%dx%d annotated)\n", absOut, ctlResp.Width, ctlResp.Height)
			} else {
				fmt.Fprintf(e.out, "%s (%dx%d)\n", absOut, ctlResp.Width, ctlResp.Height)
			}
		})
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeNoWindow {
		return err
	}
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, client, derr := e.resolveHeadlessDevice(ctx, *f.serial)
	if derr != nil {
		return derr
	}
	pngBytes, serr := client.DeviceRaw(ctx, dev.Serial, "exec-out", "screencap", "-p")
	if serr != nil {
		return fmt.Errorf("Android screencap failed: %w", serr)
	}
	img, _, derr := image.Decode(bytes.NewReader(pngBytes))
	if derr != nil {
		return derr
	}
	annotated := false
	if *annotate {
		if cap, cerr := dev.CaptureHierarchy(ctx, nil); cerr == nil {
			if obs, perr := androidui.ParseXML(cap.XML, cap.Width, cap.Height, cap.Source, false); perr == nil {
				img = androidui.AnnotateFrame(img, obs)
				annotated = true
			}
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(absOut), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(absOut, buf.Bytes(), 0o600); err != nil {
		return err
	}
	sz := img.Bounds().Size()
	return e.emit(map[string]any{"path": absOut, "mimeType": "image/jpeg", "width": sz.X, "height": sz.Y, "annotated": annotated}, func() {
		if annotated {
			fmt.Fprintf(e.out, "%s (%dx%d annotated)\n", absOut, sz.X, sz.Y)
		} else {
			fmt.Fprintf(e.out, "%s (%dx%d)\n", absOut, sz.X, sz.Y)
		}
	})
}

func emitAndroidActionResult(e *env, raw json.RawMessage) error {
	var r struct {
		Text         string `json:"text"`
		ObserveError string `json:"observeError"`
	}
	_ = json.Unmarshal(raw, &r)
	return e.emit(raw, func() {
		if r.Text != "" {
			fmt.Fprint(e.out, r.Text)
			return
		}
		fmt.Fprintln(e.out, "ok")
		if r.ObserveError != "" {
			fmt.Fprintf(e.errOut, "observe warning: %s\n", r.ObserveError)
		}
	})
}

func cmdAndroidTap(e *env, args []string) error {
	f := newAndroidFlags("android tap", 15*time.Second)
	longPress := f.fs.Bool("long", false, "")
	doubleTap := f.fs.Bool("double", false, "")
	noObserve := f.fs.Bool("no-observe", false, "")
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if *longPress && *doubleTap {
		return rpc.Errorf(rpc.CodeBadRequest, "tap cannot use both --long and --double")
	}
	observe := !*noObserve
	extra := map[string]any{"long": *longPress, "double": *doubleTap, "observe": observe}
	switch len(rest) {
	case 1:
		if !androidRefRe.MatchString(rest[0]) {
			return rpc.Errorf(rpc.CodeBadRequest, "expected element ref (e.g. e1) or x y coordinates, got %q", rest[0])
		}
		extra["ref"] = rest[0]
	case 2:
		x, err1 := strconv.Atoi(rest[0])
		y, err2 := strconv.Atoi(rest[1])
		if err1 != nil || err2 != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "invalid tap coordinates %q %q", rest[0], rest[1])
		}
		extra["x"], extra["y"] = x, y
	default:
		return errors.New("usage: posse android tap <eN | x y> [--long|--double] [--no-observe]")
	}
	var raw json.RawMessage
	if err := e.callAndroidCtl(e.androidAppTimeout(*f.timeout, true), f.params("tap", extra), &raw); err != nil {
		return err
	}
	return emitAndroidActionResult(e, raw)
}

func cmdAndroidSwipe(e *env, args []string) error {
	f := newAndroidFlags("android swipe", 15*time.Second)
	ms := f.fs.Int("ms", 300, "")
	noObserve := f.fs.Bool("no-observe", false, "")
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	observe := !*noObserve
	extra := map[string]any{"durationMs": *ms, "observe": observe}
	switch len(rest) {
	case 1:
		extra["direction"] = rest[0]
	case 4:
		x1, e1 := strconv.Atoi(rest[0])
		y1, e2 := strconv.Atoi(rest[1])
		x2, e3 := strconv.Atoi(rest[2])
		y2, e4 := strconv.Atoi(rest[3])
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "invalid swipe coordinates")
		}
		extra["x"], extra["y"], extra["endX"], extra["endY"] = x1, y1, x2, y2
	default:
		return errors.New("usage: posse android swipe <x1 y1 x2 y2 | up|down|left|right> [--ms 300] [--no-observe]")
	}
	var raw json.RawMessage
	if err := e.callAndroidCtl(e.androidAppTimeout(*f.timeout, true), f.params("swipe", extra), &raw); err != nil {
		return err
	}
	return emitAndroidActionResult(e, raw)
}

func cmdAndroidFill(e *env, args []string) error {
	f := newAndroidFlags("android fill", 15*time.Second)
	clearFirst := f.fs.Bool("clear", false, "")
	pressEnter := f.fs.Bool("enter", false, "")
	noObserve := f.fs.Bool("no-observe", false, "")
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	observe := !*noObserve
	extra := map[string]any{"clear": *clearFirst, "enter": *pressEnter, "observe": observe}
	switch len(rest) {
	case 0:
		if !*clearFirst {
			return errors.New("usage: posse android fill [eN | x y] <text> [--clear] [--enter] [--no-observe]")
		}
	case 1:
		if *clearFirst && androidRefRe.MatchString(rest[0]) {
			extra["ref"] = rest[0]
		} else {
			extra["text"] = rest[0]
		}
	case 2:
		if !androidRefRe.MatchString(rest[0]) {
			return rpc.Errorf(rpc.CodeBadRequest, "expected element ref (e.g. e1) before text, got %q", rest[0])
		}
		extra["ref"], extra["text"] = rest[0], rest[1]
	case 3:
		x, e1 := strconv.Atoi(rest[0])
		y, e2 := strconv.Atoi(rest[1])
		if e1 != nil || e2 != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "invalid fill coordinates %q %q", rest[0], rest[1])
		}
		extra["x"], extra["y"], extra["text"] = x, y, rest[2]
	default:
		return errors.New("usage: posse android fill [eN | x y] <text> [--clear] [--enter] [--no-observe]")
	}
	var raw json.RawMessage
	if err := e.callAndroidCtl(e.androidAppTimeout(*f.timeout, true), f.params("fill", extra), &raw); err != nil {
		return err
	}
	return emitAndroidActionResult(e, raw)
}

func cmdAndroidKey(e *env, args []string) error {
	f := newAndroidFlags("android key", 15*time.Second)
	noObserve := f.fs.Bool("no-observe", false, "")
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("usage: posse android key <back|home|recent|enter|wake|dpadUp|dpadDown|dpadLeft|dpadRight|del|tab|escape> [--no-observe]")
	}
	observe := !*noObserve
	var raw json.RawMessage
	if err := e.callAndroidCtl(e.androidAppTimeout(*f.timeout, true), f.params("key", map[string]any{"key": rest[0], "observe": observe}), &raw); err != nil {
		return err
	}
	return emitAndroidActionResult(e, raw)
}

type repeatableFlag []string

func (r *repeatableFlag) String() string { return strings.Join(*r, ", ") }
func (r *repeatableFlag) Set(v string) error {
	*r = append(*r, v)
	return nil
}

var waitCondKeyRe = regexp.MustCompile(`(?i)(?:^|,)\s*(text|label|id|type|trait)=`)

// parseWaitCondition 支持 "text=Hello, World,id=btn_ok" 或纯文本简写 "保存"。
// 仅在合法的 ",key=" 边界处切分，允许值本身包含逗号。
func parseWaitCondition(spec string) (androidui.Condition, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return androidui.Condition{}, errors.New("empty wait condition")
	}
	locs := waitCondKeyRe.FindAllStringSubmatchIndex(spec, -1)
	if len(locs) == 0 || locs[0][0] != 0 {
		if k, _, ok := strings.Cut(spec, "="); ok && isAlphaKey(strings.TrimSpace(k)) {
			return androidui.Condition{}, fmt.Errorf("unknown wait condition key %q", strings.TrimSpace(k))
		}
		return androidui.Condition{Text: spec}, nil
	}
	var cond androidui.Condition
	for i, loc := range locs {
		key := strings.ToLower(spec[loc[2]:loc[3]])
		valStart := loc[1]
		valEnd := len(spec)
		if i+1 < len(locs) {
			valEnd = locs[i+1][0]
		}
		val := spec[valStart:valEnd]
		switch key {
		case "text":
			cond.Text = val
		case "label":
			cond.Label = val
		case "id":
			cond.ID = val
		case "type":
			cond.Type = val
		case "trait":
			cond.Trait = val
		}
	}
	return cond, cond.Validate()
}

func isAlphaKey(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

func cmdAndroidWait(e *env, args []string) error {
	f := newAndroidFlags("android wait", 10*time.Second)
	var presentSpecs, absentSpecs repeatableFlag
	f.fs.Var(&presentSpecs, "present", "")
	f.fs.Var(&absentSpecs, "absent", "")
	poll := f.fs.Duration("poll", 250*time.Millisecond, "")
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	var present, absent []androidui.Condition
	for _, s := range presentSpecs {
		c, err := parseWaitCondition(s)
		if err != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
		}
		present = append(present, c)
	}
	for _, s := range absentSpecs {
		c, err := parseWaitCondition(s)
		if err != nil {
			return rpc.Errorf(rpc.CodeBadRequest, "%s", err.Error())
		}
		absent = append(absent, c)
	}
	if len(present) == 0 && len(absent) == 0 {
		return errors.New("usage: posse android wait --present <cond> | --absent <cond> [--timeout 10s] [--poll 250ms]")
	}
	extra := map[string]any{
		"present":   present,
		"absent":    absent,
		"timeoutMs": int(f.timeout.Milliseconds()),
		"pollMs":    int(poll.Milliseconds()),
	}
	var raw json.RawMessage
	err := e.callAndroidCtl(*f.timeout+5*time.Second, f.params("wait", extra), &raw)
	if err == nil {
		return emitAndroidActionResult(e, raw)
	}
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeNoWindow {
		return err
	}
	// 窗口未打开时无头轮询内置 ADB UI 树，与 observe/screenshot 保持只读免窗一致。
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, derr := e.resolveHeadlessDevice(ctx, *f.serial)
	if derr != nil {
		return derr
	}
	pollDur := *poll
	if pollDur < 50*time.Millisecond {
		pollDur = 50 * time.Millisecond
	}
	if pollDur > time.Second {
		pollDur = time.Second
	}
	started := time.Now()
	attempts := 0
	var lastErr error
	for {
		attempts++
		cap, cerr := dev.CaptureHierarchy(ctx, nil)
		if cerr == nil {
			obs, perr := androidui.ParseXML(cap.XML, cap.Width, cap.Height, cap.Source, false)
			if perr == nil {
				obs.SnapshotID = "headless"
				lastErr = nil
				presentOK := len(present) == 0 || androidui.CheckPresent(obs, present)
				absentOK := true
				if len(absent) > 0 {
					var readable bool
					absentOK, readable = androidui.CheckAbsent(obs, absent)
					if !readable {
						lastErr = errors.New("Android screen content is unreadable or protected")
					}
				}
				if presentOK && absentOK {
					filtered, _ := androidui.Filter(obs, androidui.FilterOptions{})
					txt := androidui.FormatText(filtered)
					return e.emit(map[string]any{
						"ok":        true,
						"attempts":  attempts,
						"elapsedMs": time.Since(started).Milliseconds(),
						"text":      txt,
					}, func() { fmt.Fprint(e.out, txt) })
				}
			} else {
				lastErr = perr
			}
		} else {
			if ctx.Err() == nil || lastErr == nil {
				lastErr = cerr
			}
		}
		if ctx.Err() != nil {
			if lastErr != nil && !errors.Is(lastErr, context.DeadlineExceeded) {
				return rpc.Errorf(rpc.CodeTimeout, "Android wait timed out (%v)", lastErr)
			}
			return rpc.Errorf(rpc.CodeTimeout, "Android wait condition not met within %s", *f.timeout)
		}
		timer := time.NewTimer(pollDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			if lastErr != nil && !errors.Is(lastErr, context.DeadlineExceeded) {
				return rpc.Errorf(rpc.CodeTimeout, "Android wait timed out (%v)", lastErr)
			}
			return rpc.Errorf(rpc.CodeTimeout, "Android wait condition not met within %s", *f.timeout)
		case <-timer.C:
		}
	}
}

func cmdAndroidBatch(e *env, args []string) error {
	f := newAndroidFlags("android batch", 60*time.Second)
	noObserve := f.fs.Bool("no-observe", false, "")
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 256*1024))
	if err != nil {
		return err
	}
	var steps json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(data), &steps); err != nil {
		return rpc.Errorf(rpc.CodeBadRequest, "batch expects a JSON array of steps on stdin: %v", err)
	}
	observe := !*noObserve
	var raw json.RawMessage
	if err := e.callAndroidCtl(e.androidAppTimeout(*f.timeout, true), f.params("batch", map[string]any{"steps": steps, "observe": observe}), &raw); err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && len(re.Data) > 0 && !e.json {
			var partial struct {
				Completed int    `json:"completed"`
				Total     int    `json:"total"`
				Text      string `json:"text"`
			}
			if json.Unmarshal(re.Data, &partial) == nil {
				fmt.Fprintf(e.errOut, "batch completed %d/%d steps before error\n", partial.Completed, partial.Total)
				if partial.Text != "" {
					fmt.Fprint(e.out, partial.Text)
				}
			}
		}
		return err
	}
	return emitAndroidActionResult(e, raw)
}

func cmdAndroidInstall(e *env, args []string) error {
	f := newAndroidFlags("android install", 120*time.Second)
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return errors.New("usage: posse android install <apk|apks|xapk|dir>...")
	}
	var paths []string
	for _, r := range rest {
		absPath, err := filepath.Abs(r)
		if err != nil {
			return err
		}
		paths = append(paths, absPath)
	}
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, err := e.resolveHeadlessDevice(ctx, *f.serial)
	if err != nil {
		return err
	}
	var results []androiddevice.InstallResult
	var firstErr error
	if err := dev.InstallPackages(ctx, paths, func(res androiddevice.InstallResult) {
		results = append(results, res)
		if firstErr == nil && res.Err != nil {
			firstErr = res.Err
		} else if firstErr == nil && res.DataErr != nil {
			firstErr = res.DataErr
		}
	}); err != nil {
		return err
	}
	if firstErr != nil {
		return firstErr
	}
	return e.emit(map[string]any{"ok": true, "serial": dev.Serial, "results": results}, func() {
		for _, r := range results {
			label := r.Package
			if label == "" && len(r.Files) > 0 {
				label = filepath.Base(r.Files[0])
			}
			fmt.Fprintf(e.out, "installed %s on %s\n", label, dev.Serial)
		}
	})
}

func cmdAndroidLaunch(e *env, args []string) error {
	f := newAndroidFlags("android launch", 20*time.Second)
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("usage: posse android launch <package | package/activity>")
	}
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, err := e.resolveHeadlessDevice(ctx, *f.serial)
	if err != nil {
		return err
	}
	if err := dev.LaunchTarget(ctx, rest[0]); err != nil {
		return err
	}
	return e.emit(map[string]any{"ok": true, "serial": dev.Serial, "target": rest[0]}, func() {
		fmt.Fprintf(e.out, "launched %s on %s\n", rest[0], dev.Serial)
	})
}

func cmdAndroidStop(e *env, args []string) error {
	f := newAndroidFlags("android stop", 15*time.Second)
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("usage: posse android stop <package>")
	}
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, err := e.resolveHeadlessDevice(ctx, *f.serial)
	if err != nil {
		return err
	}
	if err := dev.StopApp(ctx, rest[0]); err != nil {
		return err
	}
	return e.emit(map[string]any{"ok": true, "serial": dev.Serial, "package": rest[0]}, func() {
		fmt.Fprintf(e.out, "stopped %s on %s\n", rest[0], dev.Serial)
	})
}

func cmdAndroidOpenURL(e *env, args []string) error {
	f := newAndroidFlags("android open-url", 20*time.Second)
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return errors.New("usage: posse android open-url <uri>")
	}
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, err := e.resolveHeadlessDevice(ctx, *f.serial)
	if err != nil {
		return err
	}
	if err := dev.OpenURL(ctx, rest[0]); err != nil {
		return err
	}
	return e.emit(map[string]any{"ok": true, "serial": dev.Serial, "url": rest[0]}, func() {
		fmt.Fprintf(e.out, "opened %s on %s\n", rest[0], dev.Serial)
	})
}

func cmdAndroidTop(e *env, args []string) error {
	f := newAndroidFlags("android top", 10*time.Second)
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, err := e.resolveHeadlessDevice(ctx, *f.serial)
	if err != nil {
		return err
	}
	info, err := dev.TopActivity(ctx)
	if err != nil {
		return err
	}
	return e.emit(info, func() {
		fmt.Fprintf(e.out, "%s\t%s\n", info.Package, info.Activity)
	})
}

func cmdAndroidLogcat(e *env, args []string) error {
	f := newAndroidFlags("android logcat", 15*time.Second)
	pkg := f.fs.String("pkg", "", "")
	level := f.fs.String("level", "", "")
	tag := f.fs.String("tag", "", "")
	lines := f.fs.Int("lines", 100, "")
	since := f.fs.Duration("since", 0, "")
	clear := f.fs.Bool("clear", false, "")
	if _, err := parse(f.fs, args); err != nil {
		return err
	}
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, err := e.resolveHeadlessDevice(ctx, *f.serial)
	if err != nil {
		return err
	}
	out, err := dev.Logcat(ctx, androiddevice.LogcatOptions{
		Package: *pkg,
		Level:   *level,
		Tag:     *tag,
		Lines:   *lines,
		Since:   *since,
		Clear:   *clear,
	})
	if err != nil {
		return err
	}
	return e.emit(map[string]any{"serial": dev.Serial, "log": out}, func() {
		if *clear {
			fmt.Fprintln(e.out, "cleared logcat buffer")
			return
		}
		fmt.Fprint(e.out, out)
	})
}

func cmdAndroidPush(e *env, args []string) error {
	f := newAndroidFlags("android push", 60*time.Second)
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return errors.New("usage: posse android push <local-file> <remote-dir>")
	}
	absLocal, err := filepath.Abs(rest[0])
	if err != nil {
		return err
	}
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, err := e.resolveHeadlessDevice(ctx, *f.serial)
	if err != nil {
		return err
	}
	remoteDir := path.Clean(rest[1])
	if err := dev.Upload(ctx, absLocal, remoteDir); err != nil {
		return err
	}
	dst := path.Join(remoteDir, filepath.Base(absLocal))
	return e.emit(map[string]any{"ok": true, "serial": dev.Serial, "remote": dst}, func() {
		fmt.Fprintln(e.out, dst)
	})
}

func cmdAndroidPull(e *env, args []string) error {
	f := newAndroidFlags("android pull", 60*time.Second)
	rest, err := parse(f.fs, args)
	if err != nil {
		return err
	}
	if len(rest) != 2 {
		return errors.New("usage: posse android pull <remote-file> <local-file-or-dir>")
	}
	absTarget, err := filepath.Abs(rest[1])
	if err != nil {
		return err
	}
	dst := absTarget
	if info, statErr := os.Stat(absTarget); (statErr == nil && info.IsDir()) || strings.HasSuffix(rest[1], string(os.PathSeparator)) {
		if err := os.MkdirAll(absTarget, 0o755); err != nil {
			return err
		}
		dst = filepath.Join(absTarget, path.Base(rest[0]))
	}
	ctx, cancel := signalContext(*f.timeout)
	defer cancel()
	dev, _, err := e.resolveHeadlessDevice(ctx, *f.serial)
	if err != nil {
		return err
	}
	if err := dev.Download(ctx, rest[0], dst); err != nil {
		return err
	}
	return e.emit(map[string]any{"ok": true, "serial": dev.Serial, "local": dst}, func() {
		fmt.Fprintln(e.out, dst)
	})
}
