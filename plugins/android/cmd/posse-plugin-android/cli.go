package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"posse/internal/deviceocr"
	"posse/internal/deviceui"
	"posse/internal/plugin"
	"posse/plugins/android/internal/androiddevice"
	"posse/plugins/android/internal/androidmirror"
	"posse/plugins/android/internal/androidthrottle"
)

type androidBatchStep struct {
	Action        string `json:"action"`
	Ref           string `json:"ref,omitempty"`
	Where         string `json:"where,omitempty"`
	Query         string `json:"query,omitempty"`
	Label         string `json:"label,omitempty"`
	ID            string `json:"id,omitempty"`
	Type          string `json:"type,omitempty"`
	Trait         string `json:"trait,omitempty"`
	Index         int    `json:"index,omitempty"`
	HasIndex      bool   `json:"hasIndex,omitempty"`
	Strict        bool   `json:"strict,omitempty"`
	AllowDisabled bool   `json:"allowDisabled,omitempty"`
	IfTag         string `json:"ifTag,omitempty"`
	NoVerify      bool   `json:"noVerify,omitempty"`
	OCR           bool   `json:"ocr,omitempty"`
	X             int    `json:"x,omitempty"`
	Y             int    `json:"y,omitempty"`
	X1            int    `json:"x1,omitempty"`
	Y1            int    `json:"y1,omitempty"`
	X2            int    `json:"x2,omitempty"`
	Y2            int    `json:"y2,omitempty"`
	Direction     string `json:"direction,omitempty"`
	Duration      int    `json:"durationMs,omitempty"`
	Long          bool   `json:"long,omitempty"`
	Double        bool   `json:"double,omitempty"`
	Text          string `json:"text,omitempty"`
	Clear         bool   `json:"clear,omitempty"`
	Enter         bool   `json:"enter,omitempty"`
	Key           string `json:"key,omitempty"`
	Present       string `json:"present,omitempty"`
	Absent        string `json:"absent,omitempty"`
	TimeoutMs     int    `json:"timeoutMs,omitempty"`
	SettleMs      int    `json:"settleMs,omitempty"`
	SleepMs       int    `json:"sleepMs,omitempty"`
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

func (s *androidPluginServer) captureAndroidFrame(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, preferLive bool) (image.Image, error) {
	if preferLive {
		if surf := s.findSurfaceBySerial(dev.Serial); surf != nil {
			surf.frameMu.RLock()
			img := surf.lastFrame
			surf.frameMu.RUnlock()
			if img != nil {
				return img, nil
			}
		}
	}
	raw, err := cli.DeviceRaw(ctx, dev.Serial, "exec-out", "screencap", "-p")
	if err != nil {
		return nil, err
	}
	decoded, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode screencap: %w", err)
	}
	return decoded, nil
}

func (s *androidPluginServer) androidOCRDimensions(ctx context.Context, dev androiddevice.Device, img image.Image) (srcW, srcH, dstW, dstH int) {
	b := img.Bounds()
	srcW, srcH = b.Dx(), b.Dy()
	pw, ph := s.androidDisplaySize(ctx, dev)
	if pw > 0 && ph > 0 {
		if pw != ph && srcW != srcH && (pw > ph) != (srcW > srcH) {
			pw, ph = ph, pw
		}
		return srcW, srcH, pw, ph
	}
	return srcW, srcH, srcW, srcH
}

func imageToRGBA(img image.Image) *image.RGBA {
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	return dst
}

func (s *androidPluginServer) observeAndroidOCR(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, opts deviceui.FilterOptions) (deviceui.FilteredObservation, *deviceui.Observation, error) {
	// 与 iOS 对齐：执行 Vision OCR 前先探查无障碍树；聚焦密码框强制熔断，无障碍树采集失败或截断时 fail-closed 拒绝 OCR。
	axFiltered, axObs, axErr := s.observeAndroid(ctx, cli, dev, opts)
	if axErr != nil || axObs == nil || axObs.Partial {
		ae := deviceui.NewActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, "OCR blocked: accessibility tree is unavailable or partial, cannot verify password field state")
		ae.Retryable = true
		ae.Reason = "accessibility_unavailable"
		return deviceui.FilteredObservation{}, nil, ae
	}
	if deviceui.HasFocusedPasswordField(axObs) {
		return axFiltered, axObs, nil
	}
	img, err := s.captureAndroidFrame(ctx, cli, dev, true)
	if err != nil {
		return deviceui.FilteredObservation{}, nil, err
	}
	boxes, err := deviceocr.RecognizeImage(ctx, imageToRGBA(img), deviceocr.Options{Accurate: true})
	if err != nil {
		return deviceui.FilteredObservation{}, nil, err
	}
	srcW, srcH, dstW, dstH := s.androidOCRDimensions(ctx, dev, img)
	boxes = deviceocr.ScaleBoxes(boxes, srcW, srcH, dstW, dstH)
	obs := deviceocr.ToObservation(boxes, dstW, dstH, "ocr")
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

func hasCondition(c deviceui.Condition) bool {
	return c.Text != "" || c.Label != "" || c.ID != "" || c.Type != "" || c.Trait != ""
}

// matchNodesByCondition 先按精确条件在可交互节点与完整节点中匹配；
// 若未命中且仅按文本/标签定位，则回退到大小写不敏感包含匹配以容忍空白差异。
func matchNodesByCondition(obs *deviceui.Observation, cond deviceui.Condition) []deviceui.Node {
	if obs == nil {
		return nil
	}
	collect := func(nodes []deviceui.Node, fuzzy bool) []deviceui.Node {
		var out []deviceui.Node
		for _, n := range nodes {
			if n.Bounds.Right <= n.Bounds.Left || n.Bounds.Bottom <= n.Bounds.Top {
				continue
			}
			if !fuzzy {
				if cond.Matches(n, obs.ForegroundPackage) {
					out = append(out, n)
				}
				continue
			}
			if cond.ID != "" && n.ResourceID != cond.ID && n.CompactID(obs.ForegroundPackage) != cond.ID {
				continue
			}
			if cond.Type != "" && !strings.EqualFold(n.Type, cond.Type) && !strings.EqualFold(n.ClassName, cond.Type) {
				continue
			}
			if cond.Trait != "" && !n.HasTrait(cond.Trait) {
				continue
			}
			if cond.Text != "" && !strings.Contains(strings.ToLower(strings.TrimSpace(n.Text)), strings.ToLower(strings.TrimSpace(cond.Text))) {
				continue
			}
			if cond.Label != "" && !strings.Contains(strings.ToLower(strings.TrimSpace(n.Label)), strings.ToLower(strings.TrimSpace(cond.Label))) {
				continue
			}
			out = append(out, n)
		}
		return out
	}
	if matches := collect(obs.Nodes, false); len(matches) > 0 {
		return matches
	}
	if matches := collect(obs.AllNodes, false); len(matches) > 0 {
		return matches
	}
	if cond.Text != "" || cond.Label != "" {
		if matches := collect(obs.Nodes, true); len(matches) > 0 {
			return matches
		}
		if matches := collect(obs.AllNodes, true); len(matches) > 0 {
			return matches
		}
	}
	return nil
}

func (s *androidPluginServer) resolveAndroidSelector(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, cond deviceui.Condition, index int, timeout time.Duration) (deviceui.Node, error) {
	res, err := s.resolveAndroidSelectorOpts(ctx, cli, dev, deviceui.SelectOptions{
		Condition: cond,
		Index:     index,
		HasIndex:  index > 0,
	}, timeout)
	if err != nil {
		return deviceui.Node{}, err
	}
	return res.Node, nil
}

func (s *androidPluginServer) resolveAndroidSelectorOpts(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, opts deviceui.SelectOptions, timeout time.Duration) (deviceui.SelectResult, error) {
	if err := opts.Condition.Validate(); err != nil {
		return deviceui.SelectResult{}, deviceui.NewActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, err.Error())
	}
	if opts.Index < 0 {
		opts.Index = 0
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		_, obs, err := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
		if err == nil && obs != nil {
			res, serr := deviceui.Select(obs, opts)
			if serr == nil {
				return res, nil
			}
			lastErr = serr
			var ae *deviceui.ActionError
			if errors.As(serr, &ae) {
				// 乐观锁失配、不完整快照、禁用节点或非法参数无需空等，立即返回。
				if ae.Code != deviceui.ErrCodeElementNotFound && ae.Code != deviceui.ErrCodeAmbiguousSelector {
					return deviceui.SelectResult{}, serr
				}
			}
		} else if ctx.Err() != nil {
			return deviceui.SelectResult{}, ctx.Err()
		} else if err != nil {
			lastErr = err
		}
		if timeout <= 0 || time.Now().After(deadline) {
			if lastErr != nil {
				return deviceui.SelectResult{}, lastErr
			}
			return deviceui.SelectResult{}, deviceui.NewActionError(deviceui.ErrCodeElementNotFound, deviceui.PhasePreflight, deviceui.EffectNone, fmt.Sprintf("no UI element matched selector (index=%d)", opts.Index))
		}
		if err := sleepCtx(ctx, 200*time.Millisecond); err != nil {
			return deviceui.SelectResult{}, err
		}
	}
}

const refVerifyFreshWindow = 500 * time.Millisecond

// verifyAndroidRefAndTag 在基于旧 ref 或指定 --if-tag 发起写操作前执行目标节点与页面指纹复核。
func (s *androidPluginServer) verifyAndroidRefAndTag(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, ref string, ifTag string, noVerify bool) (image.Point, error) {
	store := s.snapshotStore(dev.Serial)
	node, _, err := store.ResolveRef(ref, 0)
	if err != nil {
		return image.Point{}, deviceui.WrapActionError(deviceui.ErrCodeElementNotFound, deviceui.PhasePreflight, deviceui.EffectNone, err)
	}
	lastObs := store.Last(0)
	needFresh := ifTag != "" || (!noVerify && (lastObs == nil || time.Since(lastObs.CapturedAt) > refVerifyFreshWindow))
	if !needFresh {
		return node.Bounds.Center(), nil
	}
	_, curObs, oerr := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
	if oerr != nil {
		return image.Point{}, oerr
	}
	if err := deviceui.ValidateIfTag(curObs, ifTag); err != nil {
		return image.Point{}, err
	}
	if !noVerify {
		verified, verr := deviceui.VerifyRefTarget(node, curObs, deviceui.DefaultStabilityTolerancePx)
		if verr != nil {
			return image.Point{}, verr
		}
		return verified.Bounds.Center(), nil
	}
	return node.Bounds.Center(), nil
}

type androidDeviceCapabilities struct {
	IsEmulator         bool              `json:"isEmulator"`
	SupportsTouch      bool              `json:"supportsTouch"`
	SupportsUI         bool              `json:"supportsUI"`
	SupportsOCR        bool              `json:"supportsOCR"`
	SupportsRecord     bool              `json:"supportsRecord"`
	SupportsThrottle   bool              `json:"supportsThrottle"`
	SupportsLogcat     bool              `json:"supportsLogcat"`
	UnavailableReasons map[string]string `json:"unavailableReasons,omitempty"`
}

func deriveAndroidCapabilities(d androidmirror.Device) androidDeviceCapabilities {
	ready := d.Ready()
	isEmu := strings.HasPrefix(d.ID, "emulator-")
	caps := androidDeviceCapabilities{
		IsEmulator:       isEmu,
		SupportsTouch:    ready,
		SupportsUI:       ready,
		SupportsOCR:      ready,
		SupportsRecord:   ready,
		SupportsThrottle: ready,
		SupportsLogcat:   ready,
	}
	if !ready {
		reason := "device_" + strings.ToLower(strings.TrimSpace(d.State))
		if reason == "device_" {
			reason = "device_not_ready"
		}
		caps.UnavailableReasons = map[string]string{
			"touch":    reason,
			"ui":       reason,
			"record":   reason,
			"throttle": reason,
			"logcat":   reason,
		}
	}
	return caps
}

func (s *androidPluginServer) waitAndroidExpect(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, presentSpec, absentSpec string, timeout time.Duration) (deviceui.FilteredObservation, error) {
	spec := presentSpec
	wantPresent := true
	if spec == "" {
		spec = absentSpec
		wantPresent = false
	}
	cond, err := parseWaitCondition(spec)
	if err != nil {
		return deviceui.FilteredObservation{}, deviceui.WrapActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, err)
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	deadline := time.Now().Add(timeout)
	for {
		if err := ctx.Err(); err != nil {
			return deviceui.FilteredObservation{}, err
		}
		f, obs, err := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
		if err != nil && ctx.Err() != nil {
			return deviceui.FilteredObservation{}, ctx.Err()
		}
		if err == nil && obs != nil {
			if wantPresent && deviceui.CheckPresent(obs, []deviceui.Condition{cond}) {
				return f, nil
			}
			if !wantPresent {
				if abs, ok := deviceui.CheckAbsent(obs, []deviceui.Condition{cond}); abs && ok {
					return f, nil
				}
			}
		}
		if time.Now().After(deadline) {
			return deviceui.FilteredObservation{}, deviceui.NewActionError(deviceui.ErrCodeExpectationTimeout, deviceui.PhaseObserve, deviceui.EffectApplied, fmt.Sprintf("tap applied, but timed out waiting for %q", spec))
		}
		if err := sleepCtx(ctx, 250*time.Millisecond); err != nil {
			return deviceui.FilteredObservation{}, err
		}
	}
}

func attachSelectMeta(payload map[string]any, sel *deviceui.SelectResult) {
	if sel == nil {
		return
	}
	if sel.Ambiguous {
		payload["ambiguous"] = true
		payload["candidates"] = sel.CandidateCount
		if len(sel.CandidateRefs) > 0 {
			payload["candidateRefs"] = sel.CandidateRefs
		}
	}
	if len(sel.Warnings) > 0 {
		payload["warnings"] = sel.Warnings
	}
}

func isShortMatchText(full, query string) bool {
	fullLen := len([]rune(strings.TrimSpace(full)))
	qLen := len([]rune(strings.TrimSpace(query)))
	return qLen > 0 && fullLen <= qLen*2+4
}

func (s *androidPluginServer) resolveAndroidTapText(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, query string, index int, forceOCR bool) (pt image.Point, source, matchedText string, err error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return image.Point{}, "", "", errors.New("tap-text requires a non-empty text query")
	}
	if index < 0 {
		index = 0
	}
	// 无论是否传 --ocr，先探测无障碍树，既支撑 UI 树优先命中，也用于检测聚焦密码框以熔断 Vision OCR 防明文泄露。
	_, obs, oerr := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
	if !forceOCR && oerr == nil && obs != nil {
		lowQ := strings.ToLower(query)
		var candidates []deviceui.Node
		scan := func(nodes []deviceui.Node) {
			for _, n := range nodes {
				if n.Bounds.Right <= n.Bounds.Left || n.Bounds.Bottom <= n.Bounds.Top {
					continue
				}
				skipText := slices.Contains(n.Traits, "password") && slices.Contains(n.Traits, "focused")
				var hit string
				if !skipText && n.Text != "" && strings.Contains(strings.ToLower(n.Text), lowQ) {
					hit = n.Text
				} else if n.Label != "" && strings.Contains(strings.ToLower(n.Label), lowQ) {
					hit = n.Label
				}
				// 若命中超长富文本段落（如含 ClickableSpan 链接的协议声明），跳过整框点击并转入 Vision OCR 精确定位子串。
				if hit != "" && isShortMatchText(hit, query) {
					candidates = append(candidates, n)
				}
			}
		}
		scan(obs.Nodes)
		if len(candidates) == 0 {
			scan(obs.AllNodes)
		}
		if index < len(candidates) {
			n := candidates[index]
			txt := n.Text
			if txt == "" || (slices.Contains(n.Traits, "password") && slices.Contains(n.Traits, "focused")) {
				txt = n.Label
			}
			return n.Bounds.Center(), "ui", txt, nil
		}
	}

	if obs != nil && deviceui.HasFocusedPasswordField(obs) {
		ae := deviceui.NewActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, "OCR is disabled while a password field is focused")
		ae.Retryable = false
		ae.Reason = "password_field_focused"
		return image.Point{}, "", "", ae
	}
	if oerr != nil || obs == nil || obs.Partial {
		ae := deviceui.NewActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, "OCR blocked: accessibility tree is unavailable or partial, cannot verify password field state")
		ae.Retryable = true
		ae.Reason = "accessibility_unavailable"
		return image.Point{}, "", "", ae
	}

	findOCR := func() ([]deviceocr.Box, error) {
		img, ferr := s.captureAndroidFrame(ctx, cli, dev, true)
		if ferr != nil {
			return nil, ferr
		}
		boxes, oerr := deviceocr.FindTextBoxes(ctx, imageToRGBA(img), query, deviceocr.Options{Accurate: true})
		if oerr != nil {
			return nil, oerr
		}
		srcW, srcH, dstW, dstH := s.androidOCRDimensions(ctx, dev, img)
		return deviceocr.ScaleBoxes(boxes, srcW, srcH, dstW, dstH), nil
	}
	boxes, err := findOCR()
	if err != nil {
		return image.Point{}, "", "", err
	}
	if index >= len(boxes) {
		return image.Point{}, "", "", fmt.Errorf("text %q not found on screen via OCR (found %d match(es))", query, len(boxes))
	}
	pick := boxes[index]
	center := image.Pt((pick.Bounds.Min.X+pick.Bounds.Max.X)/2, (pick.Bounds.Min.Y+pick.Bounds.Max.Y)/2)
	// 二次稳帧复核前必须重查无障碍焦点，避免 120ms 窗口内焦点切入密码框触发二次 OCR 泄露明文。
	if err := sleepCtx(ctx, 120*time.Millisecond); err == nil {
		_, obs2, oerr2 := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
		if obs2 != nil && deviceui.HasFocusedPasswordField(obs2) {
			ae := deviceui.NewActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, "OCR is disabled while a password field is focused")
			ae.Retryable = false
			ae.Reason = "password_field_focused"
			return image.Point{}, "", "", ae
		}
		if oerr2 == nil && obs2 != nil && !obs2.Partial {
			if boxes2, err2 := findOCR(); err2 == nil && index < len(boxes2) {
				p2 := boxes2[index]
				c2 := image.Pt((p2.Bounds.Min.X+p2.Bounds.Max.X)/2, (p2.Bounds.Min.Y+p2.Bounds.Max.Y)/2)
				dx, dy := c2.X-center.X, c2.Y-center.Y
				if dx < 0 {
					dx = -dx
				}
				if dy < 0 {
					dy = -dy
				}
				if dx > 24 || dy > 24 {
					center = c2
					pick = p2
				}
			}
		}
	}
	return center, "ocr", pick.Text, nil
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
	if surf == nil || surf.currentSession() == nil {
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
	// wm size 常固定返回竖屏尺寸；若横竖屏方向与视频流相反且目标坐标落在旋转后的物理画幅内，自动对齐方向。
	if (pw > ph) != (fw > fh) {
		if pw != ph && fw != fh && x >= 0 && y >= 0 && x <= ph && y <= pw {
			pw, ph = ph, pw
		} else {
			return 0, 0, 0, 0, false
		}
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
	startNs := time.Now().UnixNano()
	via := "adb-input"
	detail := fmt.Sprintf("%d,%d", pt.X, pt.Y)
	if longPress {
		detail += " long"
	} else if doubleTap {
		detail += " double"
	}
	var retErr error
	defer func() {
		if retErr == nil {
			s.recordActionMarker(dev.Serial, "tap", detail, via, startNs, time.Now().UnixNano())
		}
	}()
	if surf := s.findSurfaceBySerial(dev.Serial); surf != nil {
		if sx, sy, sw, sh, ok := s.mapPhysicalToSurface(ctx, dev, surf, pt.X, pt.Y); ok {
			via = "scrcpy"
			if err := ctx.Err(); err != nil {
				retErr = err
				return err
			}
			kind := "tap"
			durMs := 0
			if longPress {
				kind = "press"
				durMs = 650
			} else if doubleTap {
				kind = "double_tap"
			}
			s.notifyCursor(plugin.SurfaceCursor{SessionID: surf.id, Kind: kind, X1: sx, Y1: sy, Width: sw, Height: sh, DurationMs: durMs})
			tapOnce := func(hold time.Duration) error {
				if err := ctx.Err(); err != nil {
					return err
				}
				sess := surf.currentSession()
				if sess == nil {
					return errors.New("surface session closed")
				}
				if err := sess.Touch(androidmirror.Down, sx, sy, sw, sh); err != nil {
					return err
				}
				if err := sleepCtx(ctx, hold); err != nil {
					_ = sess.Touch(androidmirror.Cancel, sx, sy, sw, sh)
					return err
				}
				return sess.Touch(androidmirror.Up, sx, sy, sw, sh)
			}
			if longPress {
				retErr = tapOnce(650 * time.Millisecond)
				return retErr
			}
			if doubleTap {
				if err := tapOnce(35 * time.Millisecond); err != nil {
					retErr = err
					return err
				}
				if err := sleepCtx(ctx, 80*time.Millisecond); err != nil {
					retErr = err
					return err
				}
				retErr = tapOnce(35 * time.Millisecond)
				return retErr
			}
			retErr = tapOnce(35 * time.Millisecond)
			return retErr
		}
	}
	if err := ctx.Err(); err != nil {
		retErr = err
		return err
	}
	if longPress {
		_, retErr = cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "swipe",
			strconv.Itoa(pt.X), strconv.Itoa(pt.Y), strconv.Itoa(pt.X), strconv.Itoa(pt.Y), "650")
		return retErr
	}
	if doubleTap {
		if _, err := cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "tap", strconv.Itoa(pt.X), strconv.Itoa(pt.Y)); err != nil {
			retErr = err
			return err
		}
		if err := sleepCtx(ctx, 80*time.Millisecond); err != nil {
			retErr = err
			return err
		}
		_, retErr = cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "tap", strconv.Itoa(pt.X), strconv.Itoa(pt.Y))
		return retErr
	}
	_, retErr = cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "tap", strconv.Itoa(pt.X), strconv.Itoa(pt.Y))
	return retErr
}

func (s *androidPluginServer) performAndroidSwipe(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, x1, y1, x2, y2, ms int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ms < 50 || ms > 3000 {
		ms = 300
	}
	startNs := time.Now().UnixNano()
	via := "adb-input"
	detail := fmt.Sprintf("%d,%d->%d,%d (%dms)", x1, y1, x2, y2, ms)
	var retErr error
	defer func() {
		if retErr == nil {
			s.recordActionMarker(dev.Serial, "swipe", detail, via, startNs, time.Now().UnixNano())
		}
	}()
	if surf := s.findSurfaceBySerial(dev.Serial); surf != nil {
		sx1, sy1, sw, sh, ok1 := s.mapPhysicalToSurface(ctx, dev, surf, x1, y1)
		sx2, sy2, _, _, ok2 := s.mapPhysicalToSurface(ctx, dev, surf, x2, y2)
		if ok1 && ok2 {
			via = "scrcpy"
			if err := ctx.Err(); err != nil {
				retErr = err
				return err
			}
			sess := surf.currentSession()
			if sess == nil {
				retErr = errors.New("surface session closed")
				return retErr
			}
			s.notifyCursor(plugin.SurfaceCursor{SessionID: surf.id, Kind: "swipe", X1: sx1, Y1: sy1, X2: sx2, Y2: sy2, Width: sw, Height: sh, DurationMs: ms})
			if err := sess.Touch(androidmirror.Down, sx1, sy1, sw, sh); err != nil {
				retErr = err
				return err
			}
			steps := max(4, min(24, ms/16))
			stepDur := time.Duration(ms/steps) * time.Millisecond
			for i := 1; i <= steps; i++ {
				if err := sleepCtx(ctx, stepDur); err != nil {
					_ = sess.Touch(androidmirror.Cancel, sx1, sy1, sw, sh)
					retErr = err
					return err
				}
				cx := sx1 + ((sx2 - sx1) * i / steps)
				cy := sy1 + ((sy2 - sy1) * i / steps)
				if err := sess.Touch(androidmirror.Move, cx, cy, sw, sh); err != nil {
					retErr = err
					return err
				}
			}
			if err := ctx.Err(); err != nil {
				_ = sess.Touch(androidmirror.Cancel, sx2, sy2, sw, sh)
				retErr = err
				return err
			}
			retErr = sess.Touch(androidmirror.Up, sx2, sy2, sw, sh)
			return retErr
		}
	}
	_, retErr = cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "swipe",
		strconv.Itoa(x1), strconv.Itoa(y1), strconv.Itoa(x2), strconv.Itoa(y2), strconv.Itoa(ms))
	return retErr
}

func (s *androidPluginServer) performAndroidKey(ctx context.Context, cli androidmirror.Client, dev androiddevice.Device, keyName string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	code, ok := parseAndroidKeyCode(keyName)
	if !ok {
		return fmt.Errorf("unknown Android key %q", keyName)
	}
	startNs := time.Now().UnixNano()
	via := "adb-input"
	var retErr error
	defer func() {
		if retErr == nil {
			s.recordActionMarker(dev.Serial, "key", keyName, via, startNs, time.Now().UnixNano())
		}
	}()
	if code == 224 {
		if s.findSurfaceBySerial(dev.Serial) != nil {
			via = "scrcpy"
		}
		retErr = s.wakeAndroidDevice(ctx, cli, dev.Serial, s.findSurfaceBySerial(dev.Serial))
		return retErr
	}
	if surf := s.findSurfaceBySerial(dev.Serial); surf != nil {
		if sess := surf.currentSession(); sess != nil {
			if err := sess.Key(code); err == nil {
				via = "scrcpy"
				return nil
			}
		}
	}
	_, retErr = cli.DeviceCommand(ctx, dev.Serial, "shell", "input", "keyevent", strconv.Itoa(code))
	return retErr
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
		if surf := s.findSurfaceBySerial(dev.Serial); surf != nil && surf.currentSession() != nil {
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
	img, err := s.captureAndroidFrame(ctx, cli, dev, true)
	if err != nil {
		return "", 0, 0, err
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

// resolveLocalPath 按调用方 cwd 解析相对本地路径，避免落入插件安装目录。
func resolveLocalPath(cwd, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	if filepath.IsAbs(p) || strings.TrimSpace(cwd) == "" {
		return p
	}
	return filepath.Join(cwd, p)
}

func (s *androidPluginServer) runAndroidCLI(ctx context.Context, args []string, asJSON bool, stdin, cwd string, out, errOut *bytes.Buffer) int {
	return s.runAndroidCLIWithHold(ctx, args, asJSON, stdin, cwd, false, nil, out, errOut)
}

func (s *androidPluginServer) runAndroidCLIWithHold(ctx context.Context, args []string, asJSON bool, stdin, cwd string, mutating bool, heldDevices []string, out, errOut *bytes.Buffer) int {
	var clean []string
	for _, a := range args {
		if a == "--json" {
			asJSON = true
			continue
		}
		clean = append(clean, a)
	}
	if len(clean) == 0 || clean[0] == "-h" || clean[0] == "--help" || clean[0] == "help" {
		fmt.Fprintln(out, "Usage: posse android <guide|devices|connect|pair|disconnect|observe|screenshot|record|tap|tap-text|swipe|fill|key|unlock|wait|batch|install|launch|stop|clear-data|uninstall|open-url|top|logcat|dumpsys|prop|info|network|crashes|rotate|throttle|push|pull|ls|mkdir|rm|mv|find|read> [options]")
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
			fmt.Fprintln(out, string(deviceui.MarshalErrorJSON(err)))
			return 1
		}
		fmt.Fprintf(errOut, "posse android %s: %s\n", sub, deviceui.FormatActionErrorText(err))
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

	checkHold := func(serial string) error {
		if !mutating || len(heldDevices) == 0 || serial == "" {
			return nil
		}
		if slices.Contains(heldDevices, serial) {
			ae := deviceui.NewActionError(deviceui.ErrCodeManualControl, deviceui.PhasePreflight, deviceui.EffectNone, "device is held for manual control; release control on the device canvas to resume")
			ae.Retryable = false
			ae.Reason = "manual_control"
			return ae
		}
		return nil
	}

	resolveDevice := func(want string) (androiddevice.Device, error) {
		list, err := cli.Devices(ctx)
		if err != nil {
			return androiddevice.Device{}, err
		}
		for _, d := range list {
			if want != "" && d.ID == want {
				if herr := checkHold(d.ID); herr != nil {
					return androiddevice.Device{}, herr
				}
				return androiddevice.Device{Bridge: cli, Serial: d.ID}, nil
			}
			if want == "" && d.Ready() && (s.rt == nil || !s.rt.IsDisconnected(d.ID)) {
				if herr := checkHold(d.ID); herr != nil {
					return androiddevice.Device{}, herr
				}
				return androiddevice.Device{Bridge: cli, Serial: d.ID}, nil
			}
		}
		if want != "" {
			return androiddevice.Device{}, fmt.Errorf("android device %q not found", want)
		}
		return androiddevice.Device{}, errors.New("no ready Android device connected")
	}

	postObserve := func(dev androiddevice.Device, noObserve bool, settle time.Duration) any {
		if noObserve || ctx.Err() != nil {
			return nil
		}
		waitDur := 180 * time.Millisecond
		if settle > 0 {
			waitDur = min(settle, 5*time.Second)
		}
		if err := sleepCtx(ctx, waitDur); err != nil {
			return nil
		}
		f, obs, err := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
		if err != nil || obs == nil {
			return nil
		}
		// 切 Tab 或路由转场瞬间常只剩底栏寥寥数个节点，自动补等一拍重抓避免返回半截空帧。
		appNodes := 0
		for _, n := range obs.Nodes {
			if n.Package != "com.android.systemui" {
				appNodes++
			}
		}
		if (settle == 0 && appNodes <= 5) || !deviceui.HasReadableForegroundContent(obs) {
			if err := sleepCtx(ctx, 260*time.Millisecond); err == nil {
				if f2, obs2, err2 := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{}); err2 == nil && obs2 != nil {
					if len(obs2.Nodes) >= len(obs.Nodes) {
						return f2
					}
				}
			}
		}
		return f
	}

	switch sub {
	case "devices":
		list, err := cli.Devices(ctx)
		if err != nil {
			return fail(err)
		}
		type devRow struct {
			androidmirror.Device
			Capabilities androidDeviceCapabilities `json:"capabilities"`
		}
		rows := make([]devRow, 0, len(list))
		for _, d := range list {
			rows = append(rows, devRow{
				Device:       d,
				Capabilities: deriveAndroidCapabilities(d),
			})
		}
		return emit(map[string]any{"devices": rows}, func() {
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
		target := strings.TrimSpace(rest[0])
		s.releaseDeviceResources(ctx, target)
		if err := cli.Disconnect(ctx, target); err != nil {
			return fail(err)
		}
		s.notifyDeviceChanged(target)
		return emit(map[string]any{"disconnected": true, "address": target}, func() {
			fmt.Fprintf(out, "Disconnected %s\n", target)
		})

	case "observe":
		var serial, query string
		var useOCR bool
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
			case "--ocr":
				useOCR = true
			}
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		var filtered deviceui.FilteredObservation
		if useOCR {
			filtered, _, err = s.observeAndroidOCR(ctx, cli, dev, deviceui.FilterOptions{Query: query, Limit: limit})
		} else {
			filtered, _, err = s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{Query: query, Limit: limit})
		}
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
		if outPath != "" {
			outPath = resolveLocalPath(cwd, outPath)
		}
		saved, w, h, err := s.captureAndroidScreenshot(ctx, cli, dev, outPath, annotate)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"path": saved, "width": w, "height": h, "annotated": annotate}, func() {
			fmt.Fprintln(out, saved)
		})

	case "record":
		var serial, outPath, outDir, format string
		var duration, maxDur time.Duration
		var fromSpec, toSpec string
		var onlyChanged, includePreRoll bool
		var threshold, scale float64
		var maxFrames int
		var pos []string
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
			case "--out-dir", "--frames-dir":
				if i+1 < len(rest) {
					i++
					outDir = rest[i]
				}
			case "--duration", "-d":
				if i+1 < len(rest) {
					i++
					d, derr := time.ParseDuration(rest[i])
					if derr != nil || d <= 0 {
						return fail(fmt.Errorf("invalid --duration %q", rest[i]))
					}
					duration = d
				}
			case "--max-duration":
				if i+1 < len(rest) {
					i++
					d, derr := time.ParseDuration(rest[i])
					if derr != nil || d <= 0 {
						return fail(fmt.Errorf("invalid --max-duration %q", rest[i]))
					}
					maxDur = d
				}
			case "--from":
				if i+1 < len(rest) {
					i++
					fromSpec = rest[i]
				}
			case "--to":
				if i+1 < len(rest) {
					i++
					toSpec = rest[i]
				}
			case "--only-changed":
				onlyChanged = true
			case "--include-preroll":
				includePreRoll = true
			case "--threshold":
				if i+1 < len(rest) {
					i++
					threshold, _ = strconv.ParseFloat(rest[i], 64)
				}
			case "--format":
				if i+1 < len(rest) {
					i++
					format = rest[i]
				}
			case "--scale":
				if i+1 < len(rest) {
					i++
					scale, _ = strconv.ParseFloat(rest[i], 64)
				}
			case "--max":
				if i+1 < len(rest) {
					i++
					maxFrames, _ = strconv.Atoi(rest[i])
				}
			default:
				pos = append(pos, rest[i])
			}
		}
		if outPath != "" {
			outPath = resolveLocalPath(cwd, outPath)
		}
		if outDir != "" {
			outDir = resolveLocalPath(cwd, outDir)
		}
		action := ""
		if len(pos) > 0 {
			action = strings.ToLower(strings.TrimSpace(pos[0]))
		}
		switch {
		case action == "start":
			dev, err := resolveDevice(serial)
			if err != nil {
				return fail(err)
			}
			rc, err := s.startRecording(ctx, cli, dev.Serial, outPath, maxDur)
			if err != nil {
				return fail(err)
			}
			return emit(rc, func() {
				fmt.Fprintf(out, "Recording started: %s -> %s (reusedMirror=%v, gopCache=%v)\n", rc.ID, rc.OutPath, rc.ReusedMirror, rc.UsedGOPCache)
			})
		case action == "stop":
			recID := ""
			if len(pos) > 1 {
				recID = strings.TrimSpace(pos[1])
			}
			targetSerial := serial
			if recID == "" && targetSerial == "" {
				if dev, err := resolveDevice(""); err == nil {
					targetSerial = dev.Serial
				}
			}
			rc, err := s.stopRecording(context.WithoutCancel(ctx), recID, targetSerial, "stopped")
			if err != nil {
				return fail(err)
			}
			return emit(rc, func() {
				fmt.Fprintf(out, "Saved %s (%d frames, %dms, %d segments, frames.json: %s)\n",
					rc.OutPath, rc.FrameCount, rc.DurationMs, rc.Segments, rc.FramesJSONPath)
				for _, w := range rc.Warnings {
					fmt.Fprintf(errOut, "warning: %s\n", w)
				}
			})
		case action == "status":
			recID := ""
			if len(pos) > 1 {
				recID = strings.TrimSpace(pos[1])
			}
			list, err := s.recordingStatus(recID, serial)
			if err != nil {
				return fail(err)
			}
			return emit(map[string]any{"recordings": list}, func() {
				if len(list) == 0 {
					fmt.Fprintln(out, "No active recording.")
					return
				}
				for _, rc := range list {
					fmt.Fprintf(out, "%s\t%s\t%s\t%dms\t%s\n", rc.ID, rc.Serial, rc.State, rc.DurationMs, rc.OutPath)
				}
			})
		case action == "frames":
			if len(pos) < 2 {
				return fail(errors.New("usage: posse android record frames <recordingId> [--from 1.2s] [--to 2.0s] [--out-dir DIR] [--only-changed] [--format jpg|png] [--scale 0.5] [--max 120]"))
			}
			recID := strings.TrimSpace(pos[1])
			opts := exportFramesOptions{
				OutDir:         outDir,
				OnlyChanged:    onlyChanged,
				DiffThreshold:  threshold,
				Format:         format,
				Scale:          scale,
				MaxFrames:      maxFrames,
				IncludePreRoll: includePreRoll,
			}
			if fromSpec != "" {
				v, perr := parseTimeOffsetMs(fromSpec)
				if perr != nil {
					return fail(perr)
				}
				opts.FromMs = &v
			}
			if toSpec != "" {
				v, perr := parseTimeOffsetMs(toSpec)
				if perr != nil {
					return fail(perr)
				}
				opts.ToMs = &v
			}
			res, err := s.exportRecordingFrames(recID, opts)
			if err != nil {
				return fail(err)
			}
			return emit(res, func() {
				fmt.Fprintf(out, "Exported %d frame(s) -> %s\n", res.Count, res.OutDir)
				for _, f := range res.Frames {
					fmt.Fprintf(out, "  #%d host=%+dms pts=%dms delta=%.1fms diff=%.3f %s\n",
						f.Index, f.HostRelMs, f.PTSRelMs, f.DeltaMs, f.DiffRatio, f.File)
				}
				if res.Truncated {
					fmt.Fprintf(errOut, "[truncated at --max limit; narrow --from/--to or raise --max]\n")
				}
			})
		case action == "" && duration > 0:
			if duration > hardRecordMaxDur {
				duration = hardRecordMaxDur
			}
			dev, err := resolveDevice(serial)
			if err != nil {
				return fail(err)
			}
			capMax := maxDur
			if capMax < duration+5*time.Second {
				capMax = min(hardRecordMaxDur, duration+5*time.Second)
			}
			started, err := s.startRecording(ctx, cli, dev.Serial, outPath, capMax)
			if err != nil {
				return fail(err)
			}
			reason := "duration"
			if serr := sleepCtx(ctx, duration); serr != nil {
				reason = "canceled"
			}
			// 即便 Ctrl-C/断连，仍用 WithoutCancel 完成落盘与回执保存，不丢现场。
			rc, err := s.stopRecording(context.WithoutCancel(ctx), started.ID, dev.Serial, reason)
			if err != nil {
				return fail(err)
			}
			return emit(rc, func() {
				fmt.Fprintf(out, "Saved %s (%d frames, %dms, %d segments, id=%s, frames.json: %s)\n",
					rc.OutPath, rc.FrameCount, rc.DurationMs, rc.Segments, rc.ID, rc.FramesJSONPath)
				for _, w := range rc.Warnings {
					fmt.Fprintf(errOut, "warning: %s\n", w)
				}
			})
		default:
			return fail(errors.New("usage: posse android record <start|stop [id]|status [id]|frames <id>|--duration 4s> [options]"))
		}

	case "tap":
		var serial, whereSpec, ifTag, expectPresent, expectAbsent string
		var cond deviceui.Condition
		var index int
		var hasIndex bool
		var timeout, settle, expectTimeout time.Duration
		var longPress, doubleTap, noObserve, strict, allowDisabled, noVerify bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--where":
				if i+1 < len(rest) {
					i++
					whereSpec = rest[i]
				}
			case "--text":
				if i+1 < len(rest) {
					i++
					cond.Text = rest[i]
				}
			case "--label":
				if i+1 < len(rest) {
					i++
					cond.Label = rest[i]
				}
			case "--id":
				if i+1 < len(rest) {
					i++
					cond.ID = rest[i]
				}
			case "--type":
				if i+1 < len(rest) {
					i++
					cond.Type = rest[i]
				}
			case "--trait":
				if i+1 < len(rest) {
					i++
					cond.Trait = rest[i]
				}
			case "--index":
				if i+1 < len(rest) {
					i++
					index, _ = strconv.Atoi(rest[i])
					hasIndex = true
				}
			case "--strict":
				strict = true
			case "--allow-disabled":
				allowDisabled = true
			case "--if-tag":
				if i+1 < len(rest) {
					i++
					ifTag = rest[i]
				}
			case "--no-verify":
				noVerify = true
			case "--expect-present":
				if i+1 < len(rest) {
					i++
					expectPresent = rest[i]
				}
			case "--expect-absent":
				if i+1 < len(rest) {
					i++
					expectAbsent = rest[i]
				}
			case "--expect-timeout":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						expectTimeout = d
					}
				}
			case "--timeout":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						timeout = d
					}
				}
			case "--settle":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						settle = d
					}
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
		if expectPresent != "" && expectAbsent != "" {
			return fail(deviceui.NewActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, "specify either --expect-present or --expect-absent, not both"))
		}
		if expectPresent != "" {
			if _, err := parseWaitCondition(expectPresent); err != nil {
				return fail(deviceui.WrapActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, err))
			}
		}
		if expectAbsent != "" {
			if _, err := parseWaitCondition(expectAbsent); err != nil {
				return fail(deviceui.WrapActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, err))
			}
		}
		if whereSpec != "" {
			parsed, err := parseWaitCondition(whereSpec)
			if err != nil {
				return fail(err)
			}
			if cond.Text == "" {
				cond.Text = parsed.Text
			}
			if cond.Label == "" {
				cond.Label = parsed.Label
			}
			if cond.ID == "" {
				cond.ID = parsed.ID
			}
			if cond.Type == "" {
				cond.Type = parsed.Type
			}
			if cond.Trait == "" {
				cond.Trait = parsed.Trait
			}
		}
		if !hasCondition(cond) && len(pos) == 1 && !isElementRef(pos[0]) && strings.Contains(pos[0], "=") {
			parsed, err := parseWaitCondition(pos[0])
			if err != nil {
				return fail(err)
			}
			cond = parsed
			pos = nil
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		var pt image.Point
		var selRes *deviceui.SelectResult
		if hasCondition(cond) {
			sr, err := s.resolveAndroidSelectorOpts(ctx, cli, dev, deviceui.SelectOptions{
				Condition:     cond,
				Strict:        strict,
				Index:         index,
				HasIndex:      hasIndex,
				AllowDisabled: allowDisabled,
				IfTag:         ifTag,
			}, timeout)
			if err != nil {
				return fail(err)
			}
			selRes = &sr
			pt = sr.Node.Bounds.Center()
		} else if len(pos) > 0 && isElementRef(pos[0]) {
			pt, err = s.verifyAndroidRefAndTag(ctx, cli, dev, pos[0], ifTag, noVerify)
			if err != nil {
				return fail(err)
			}
		} else {
			if ifTag != "" {
				_, curObs, oerr := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
				if oerr != nil {
					return fail(oerr)
				}
				if err := deviceui.ValidateIfTag(curObs, ifTag); err != nil {
					return fail(err)
				}
			}
			pt, _, err = s.resolveAndroidPoint(ctx, cli, dev, pos)
			if err != nil {
				return fail(err)
			}
		}
		if err := s.performAndroidTap(ctx, cli, dev, pt, longPress, doubleTap); err != nil {
			return fail(err)
		}
		if expectPresent != "" || expectAbsent != "" {
			f, werr := s.waitAndroidExpect(ctx, cli, dev, expectPresent, expectAbsent, expectTimeout)
			if werr != nil {
				ae := deviceui.NormalizeError(werr)
				ae.WithBatchProgress([]deviceui.BatchStepResult{
					{Index: 0, Action: "tap", OK: true, Effect: deviceui.EffectApplied},
					{Index: 1, Action: "wait", OK: false, Effect: deviceui.EffectNone, Error: werr.Error()},
				}, 1, 1)
				return fail(ae)
			}
			payload := map[string]any{"tapped": true, "matched": true, "x": pt.X, "y": pt.Y, "observation": f}
			attachSelectMeta(payload, selRes)
			return emit(payload, func() {
				fmt.Fprint(out, deviceui.FormatText(f))
			})
		}
		obs := postObserve(dev, noObserve, settle)
		payload := map[string]any{"tapped": true, "x": pt.X, "y": pt.Y, "observation": obs}
		attachSelectMeta(payload, selRes)
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Tapped %d,%d\n", pt.X, pt.Y)
			}
		})

	case "tap-text":
		var serial string
		var index int
		var settle time.Duration
		var forceOCR, longPress, doubleTap, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--index":
				if i+1 < len(rest) {
					i++
					index, _ = strconv.Atoi(rest[i])
				}
			case "--ocr":
				forceOCR = true
			case "--long":
				longPress = true
			case "--double":
				doubleTap = true
			case "--settle":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						settle = d
					}
				}
			case "--no-observe":
				noObserve = true
			default:
				pos = append(pos, rest[i])
			}
		}
		query := strings.TrimSpace(strings.Join(pos, " "))
		if query == "" {
			return fail(errors.New("usage: posse android tap-text <text> [--index N] [--ocr] [--long|--double] [--settle 300ms] [--no-observe]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		pt, source, matchedText, err := s.resolveAndroidTapText(ctx, cli, dev, query, index, forceOCR)
		if err != nil {
			return fail(err)
		}
		if err := s.performAndroidTap(ctx, cli, dev, pt, longPress, doubleTap); err != nil {
			return fail(err)
		}
		obs := postObserve(dev, noObserve, settle)
		return emit(map[string]any{
			"tapped":      true,
			"x":           pt.X,
			"y":           pt.Y,
			"source":      source,
			"matchedText": matchedText,
			"observation": obs,
		}, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Tapped %q via %s at %d,%d\n", matchedText, source, pt.X, pt.Y)
			}
		})

	case "swipe":
		var serial string
		ms := 300
		var settle time.Duration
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
			case "--settle":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						settle = d
					}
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
		obs := postObserve(dev, noObserve, settle)
		return emit(map[string]any{"swiped": true, "observation": obs}, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Swiped %d,%d -> %d,%d\n", x1, y1, x2, y2)
			}
		})

	case "fill":
		var serial, whereSpec, ifTag string
		var cond deviceui.Condition
		var index int
		var hasIndex bool
		var timeout, settle time.Duration
		var clearFirst, pressEnter, noObserve, strict, allowDisabled, noVerify bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--where":
				if i+1 < len(rest) {
					i++
					whereSpec = rest[i]
				}
			case "--label":
				if i+1 < len(rest) {
					i++
					cond.Label = rest[i]
				}
			case "--id":
				if i+1 < len(rest) {
					i++
					cond.ID = rest[i]
				}
			case "--type":
				if i+1 < len(rest) {
					i++
					cond.Type = rest[i]
				}
			case "--trait":
				if i+1 < len(rest) {
					i++
					cond.Trait = rest[i]
				}
			case "--index":
				if i+1 < len(rest) {
					i++
					index, _ = strconv.Atoi(rest[i])
					hasIndex = true
				}
			case "--strict":
				strict = true
			case "--allow-disabled":
				allowDisabled = true
			case "--if-tag":
				if i+1 < len(rest) {
					i++
					ifTag = rest[i]
				}
			case "--no-verify":
				noVerify = true
			case "--timeout":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						timeout = d
					}
				}
			case "--settle":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						settle = d
					}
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
		if whereSpec != "" {
			parsed, err := parseWaitCondition(whereSpec)
			if err != nil {
				return fail(err)
			}
			if cond.Text == "" {
				cond.Text = parsed.Text
			}
			if cond.Label == "" {
				cond.Label = parsed.Label
			}
			if cond.ID == "" {
				cond.ID = parsed.ID
			}
			if cond.Type == "" {
				cond.Type = parsed.Type
			}
			if cond.Trait == "" {
				cond.Trait = parsed.Trait
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android fill [eN | x y | --id/--label/--type/--where] <text> [--clear] [--enter]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		var target *image.Point
		var text string
		var selRes *deviceui.SelectResult
		switch {
		case hasCondition(cond):
			sr, err := s.resolveAndroidSelectorOpts(ctx, cli, dev, deviceui.SelectOptions{
				Condition:     cond,
				Strict:        strict,
				Index:         index,
				HasIndex:      hasIndex,
				AllowDisabled: allowDisabled,
				IfTag:         ifTag,
			}, timeout)
			if err != nil {
				return fail(err)
			}
			selRes = &sr
			pt := sr.Node.Bounds.Center()
			target = &pt
			text = strings.Join(pos, " ")
		case len(pos) >= 2 && isElementRef(pos[0]):
			pt, err := s.verifyAndroidRefAndTag(ctx, cli, dev, pos[0], ifTag, noVerify)
			if err != nil {
				return fail(err)
			}
			target = &pt
			text = strings.Join(pos[1:], " ")
		case len(pos) >= 3:
			if ifTag != "" {
				_, curObs, oerr := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
				if oerr != nil {
					return fail(oerr)
				}
				if err := deviceui.ValidateIfTag(curObs, ifTag); err != nil {
					return fail(err)
				}
			}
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
			if ifTag != "" {
				_, curObs, oerr := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
				if oerr != nil {
					return fail(oerr)
				}
				if err := deviceui.ValidateIfTag(curObs, ifTag); err != nil {
					return fail(err)
				}
			}
			text = strings.Join(pos, " ")
		}
		if err := s.performAndroidFill(ctx, cli, dev, target, text, clearFirst, pressEnter); err != nil {
			return fail(err)
		}
		obs := postObserve(dev, noObserve, settle)
		payload := map[string]any{"filled": true, "observation": obs}
		attachSelectMeta(payload, selRes)
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintln(out, "Filled text")
			}
		})

	case "key":
		var serial string
		var settle time.Duration
		var noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--settle":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						settle = d
					}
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
		obs := postObserve(dev, noObserve, settle)
		return emit(map[string]any{"key": pos[0], "observation": obs}, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Sent key %s\n", pos[0])
			}
		})

	case "unlock":
		dev, err := resolveDevice(parseSerialFlag(rest))
		if err != nil {
			return fail(err)
		}
		res, err := dev.Unlock(ctx)
		if err != nil {
			return fail(err)
		}
		return emit(res, func() {
			if res.StillLocked {
				fmt.Fprintln(out, "Screen awake, but device is still locked (PIN/pattern/biometric required)")
			} else {
				fmt.Fprintln(out, "Unlocked device")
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
		var settle time.Duration
		var noObserve bool
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--settle":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						settle = d
					}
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
		buildStepCond := func(st androidBatchStep, includeText bool) (deviceui.Condition, error) {
			var c deviceui.Condition
			if st.Where != "" {
				parsed, err := parseWaitCondition(st.Where)
				if err != nil {
					return c, err
				}
				c = parsed
			}
			if includeText && st.Text != "" {
				c.Text = st.Text
			}
			if st.Label != "" {
				c.Label = st.Label
			}
			if st.ID != "" {
				c.ID = st.ID
			}
			if st.Type != "" {
				c.Type = st.Type
			}
			if st.Trait != "" {
				c.Trait = st.Trait
			}
			return c, nil
		}
		stepResults := make([]deviceui.BatchStepResult, 0, len(steps))
		wroteAny := false
		failBatch := func(idx int, act, code, phase, stepEffect string, err error) int {
			msg := fmt.Sprintf("step %d (%s): %v", idx, act, err)
			if act == "" {
				msg = fmt.Sprintf("step %d: %v", idx, err)
			}
			completed := len(stepResults)
			stepResults = append(stepResults, deviceui.BatchStepResult{
				Index:  idx,
				Action: act,
				OK:     false,
				Effect: stepEffect,
				Error:  err.Error(),
			})
			overallEffect := stepEffect
			if overallEffect == deviceui.EffectNone && wroteAny {
				overallEffect = deviceui.EffectApplied
			}
			if ctx.Err() != nil && (wroteAny || stepEffect == deviceui.EffectUnknown) {
				code = deviceui.ErrCodeOutcomeUnknown
				overallEffect = deviceui.EffectUnknown
			}
			ae := deviceui.WrapActionError(code, phase, overallEffect, err)
			var orig *deviceui.ActionError
			if errors.As(err, &orig) {
				if orig.Reason != "" {
					ae.Reason = orig.Reason
				}
				if !wroteAny && code != deviceui.ErrCodeOutcomeUnknown {
					ae.Retryable = orig.Retryable
				}
			}
			ae.Message = msg
			ae.WithBatchProgress(stepResults, completed, idx)
			return fail(ae)
		}
		for idx, st := range steps {
			act := strings.ToLower(st.Action)
			if err := ctx.Err(); err != nil {
				return failBatch(idx, act, deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseExecute, deviceui.EffectNone, err)
			}
			stepEffect := deviceui.EffectNone
			switch act {
			case "tap":
				var pt image.Point
				cond, cerr := buildStepCond(st, true)
				if cerr != nil {
					return failBatch(idx, "tap", deviceui.ErrCodeExecutionFailed, deviceui.PhasePreflight, deviceui.EffectNone, cerr)
				}
				if hasCondition(cond) {
					sr, err := s.resolveAndroidSelectorOpts(ctx, cli, dev, deviceui.SelectOptions{
						Condition:     cond,
						Strict:        st.Strict,
						Index:         st.Index,
						HasIndex:      st.HasIndex || st.Index > 0,
						AllowDisabled: st.AllowDisabled,
						IfTag:         st.IfTag,
					}, time.Duration(st.TimeoutMs)*time.Millisecond)
					if err != nil {
						code := deviceui.ErrCodeElementNotFound
						var ae *deviceui.ActionError
						if errors.As(err, &ae) && ae.Code != "" {
							code = ae.Code
						}
						return failBatch(idx, "tap", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
					}
					pt = sr.Node.Bounds.Center()
				} else if st.Ref != "" {
					vpt, err := s.verifyAndroidRefAndTag(ctx, cli, dev, st.Ref, st.IfTag, st.NoVerify)
					if err != nil {
						code := deviceui.ErrCodeElementNotFound
						var ae *deviceui.ActionError
						if errors.As(err, &ae) && ae.Code != "" {
							code = ae.Code
						}
						return failBatch(idx, "tap", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
					}
					pt = vpt
				} else {
					pt = image.Pt(st.X, st.Y)
				}
				if err := s.performAndroidTap(ctx, cli, dev, pt, st.Long, st.Double); err != nil {
					return failBatch(idx, "tap", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
				}
				wroteAny = true
				stepEffect = deviceui.EffectApplied
			case "tap-text", "tap_text":
				q := strings.TrimSpace(st.Query)
				if q == "" {
					q = strings.TrimSpace(st.Text)
				}
				pt, _, _, err := s.resolveAndroidTapText(ctx, cli, dev, q, st.Index, st.OCR)
				if err != nil {
					code := deviceui.ErrCodeElementNotFound
					var ae *deviceui.ActionError
					if errors.As(err, &ae) && ae.Code != "" {
						code = ae.Code
					}
					return failBatch(idx, "tap-text", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
				}
				if err := s.performAndroidTap(ctx, cli, dev, pt, st.Long, st.Double); err != nil {
					return failBatch(idx, "tap-text", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
				}
				wroteAny = true
				stepEffect = deviceui.EffectApplied
			case "swipe":
				x1, y1, x2, y2 := st.X1, st.Y1, st.X2, st.Y2
				if st.Direction != "" {
					w, h := s.androidDisplaySize(ctx, dev)
					var ok bool
					x1, y1, x2, y2, ok = directionSwipeCoords(st.Direction, w, h)
					if !ok {
						return failBatch(idx, "swipe", deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, fmt.Errorf("unknown direction %q", st.Direction))
					}
				}
				if err := s.performAndroidSwipe(ctx, cli, dev, x1, y1, x2, y2, st.Duration); err != nil {
					return failBatch(idx, "swipe", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
				}
				wroteAny = true
				stepEffect = deviceui.EffectApplied
			case "fill":
				var target *image.Point
				cond, cerr := buildStepCond(st, false)
				if cerr != nil {
					return failBatch(idx, "fill", deviceui.ErrCodeExecutionFailed, deviceui.PhasePreflight, deviceui.EffectNone, cerr)
				}
				if hasCondition(cond) {
					sr, err := s.resolveAndroidSelectorOpts(ctx, cli, dev, deviceui.SelectOptions{
						Condition:     cond,
						Strict:        st.Strict,
						Index:         st.Index,
						HasIndex:      st.HasIndex || st.Index > 0,
						AllowDisabled: st.AllowDisabled,
						IfTag:         st.IfTag,
					}, time.Duration(st.TimeoutMs)*time.Millisecond)
					if err != nil {
						code := deviceui.ErrCodeElementNotFound
						var ae *deviceui.ActionError
						if errors.As(err, &ae) && ae.Code != "" {
							code = ae.Code
						}
						return failBatch(idx, "fill", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
					}
					pt := sr.Node.Bounds.Center()
					target = &pt
				} else if st.Ref != "" {
					vpt, err := s.verifyAndroidRefAndTag(ctx, cli, dev, st.Ref, st.IfTag, st.NoVerify)
					if err != nil {
						code := deviceui.ErrCodeElementNotFound
						var ae *deviceui.ActionError
						if errors.As(err, &ae) && ae.Code != "" {
							code = ae.Code
						}
						return failBatch(idx, "fill", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
					}
					pt := vpt
					target = &pt
				} else if st.X > 0 || st.Y > 0 {
					pt := image.Pt(st.X, st.Y)
					target = &pt
				}
				if err := s.performAndroidFill(ctx, cli, dev, target, st.Text, st.Clear, st.Enter); err != nil {
					return failBatch(idx, "fill", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
				}
				wroteAny = true
				stepEffect = deviceui.EffectApplied
			case "key":
				if err := s.performAndroidKey(ctx, cli, dev, st.Key); err != nil {
					return failBatch(idx, "key", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
				}
				wroteAny = true
				stepEffect = deviceui.EffectApplied
			case "sleep":
				d := time.Duration(st.SleepMs) * time.Millisecond
				if d > 0 {
					if err := sleepCtx(ctx, min(d, 10*time.Second)); err != nil {
						return failBatch(idx, "sleep", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseExecute, deviceui.EffectNone, err)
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
					return failBatch(idx, "wait", deviceui.ErrCodeExecutionFailed, deviceui.PhasePreflight, deviceui.EffectNone, err)
				}
				deadline := time.Now().Add(timeout)
				for {
					if err := ctx.Err(); err != nil {
						return failBatch(idx, "wait", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectNone, err)
					}
					_, obs, err := s.observeAndroid(ctx, cli, dev, deviceui.FilterOptions{})
					if err != nil && ctx.Err() != nil {
						return failBatch(idx, "wait", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectNone, ctx.Err())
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
						return failBatch(idx, "wait", deviceui.ErrCodeExpectationTimeout, deviceui.PhaseObserve, deviceui.EffectNone, fmt.Errorf("timed out waiting for %q", spec))
					}
					if err := sleepCtx(ctx, 250*time.Millisecond); err != nil {
						return failBatch(idx, "wait", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectNone, err)
					}
				}
			default:
				return failBatch(idx, act, deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, fmt.Errorf("unknown action %q", st.Action))
			}
			stepResults = append(stepResults, deviceui.BatchStepResult{
				Index:  idx,
				Action: act,
				OK:     true,
				Effect: stepEffect,
			})
			if st.SettleMs > 0 {
				if err := sleepCtx(ctx, min(time.Duration(st.SettleMs)*time.Millisecond, 5*time.Second)); err != nil {
					ae := deviceui.WrapActionError(deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectUnknown, err)
					c := len(stepResults)
					ae.Steps = stepResults
					ae.CompletedSteps = &c
					return fail(ae)
				}
			}
		}
		if err := ctx.Err(); err != nil {
			ae := deviceui.WrapActionError(deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectUnknown, err)
			c := len(stepResults)
			ae.Steps = stepResults
			ae.CompletedSteps = &c
			return fail(ae)
		}
		obs := postObserve(dev, noObserve, settle)
		return emit(map[string]any{
			"steps":          stepResults,
			"completedSteps": len(stepResults),
			"observation":    obs,
		}, func() {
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
		localSrc := resolveLocalPath(cwd, pos[0])
		if err := dev.EnsureDir(ctx, pos[1]); err != nil {
			return fail(err)
		}
		if err := dev.Upload(ctx, localSrc, pos[1]); err != nil {
			return fail(err)
		}
		return emit(map[string]any{"pushed": true, "source": localSrc, "dir": pos[1]}, func() {
			fmt.Fprintf(out, "Pushed %s -> %s\n", localSrc, pos[1])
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
		dst := resolveLocalPath(cwd, pos[1])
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
		var serial string
		var noWait bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--no-wait":
				noWait = true
			default:
				pos = append(pos, rest[i])
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android launch [--no-wait] <pkg|pkg/activity> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		startNs := time.Now().UnixNano()
		if err := dev.LaunchTargetWithOptions(ctx, pos[0], noWait); err != nil {
			return fail(err)
		}
		s.recordActionMarker(dev.Serial, "launch", pos[0], "adb-am", startNs, time.Now().UnixNano())
		return emit(map[string]any{"launched": true, "noWait": noWait}, func() {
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
		startNs := time.Now().UnixNano()
		if err := dev.StopApp(ctx, pos[0]); err != nil {
			return fail(err)
		}
		s.recordActionMarker(dev.Serial, "stop", pos[0], "adb-am", startNs, time.Now().UnixNano())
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
		startNs := time.Now().UnixNano()
		if err := dev.OpenURL(ctx, pos[0]); err != nil {
			return fail(err)
		}
		s.recordActionMarker(dev.Serial, "open-url", pos[0], "adb-am", startNs, time.Now().UnixNano())
		return emit(map[string]bool{"opened": true}, func() {
			fmt.Fprintf(out, "Opened %s\n", pos[0])
		})

	case "install":
		var serial string
		var skipMatching bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch {
			case (rest[i] == "-s" || rest[i] == "--serial") && i+1 < len(rest):
				i++
				serial = rest[i]
			case strings.HasPrefix(rest[i], "-s="):
				serial = strings.TrimPrefix(rest[i], "-s=")
			case strings.HasPrefix(rest[i], "--serial="):
				serial = strings.TrimPrefix(rest[i], "--serial=")
			case rest[i] == "--skip-matching":
				skipMatching = true
			default:
				pos = append(pos, rest[i])
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android install [--skip-matching] <path>... [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		paths := make([]string, len(pos))
		for i, p := range pos {
			paths[i] = resolveLocalPath(cwd, p)
		}
		var results []androiddevice.InstallResult
		err = dev.InstallPackagesWithOptions(ctx, paths, androiddevice.InstallOptions{SkipMatching: skipMatching}, func(r androiddevice.InstallResult) {
			results = append(results, r)
		})
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"installed": results}, func() {
			skipped := 0
			for _, r := range results {
				if r.Skipped {
					skipped++
				}
			}
			if skipped > 0 {
				fmt.Fprintf(out, "Installed %d package(s) (%d skipped as matching APK)\n", len(results)-skipped, skipped)
			} else {
				fmt.Fprintf(out, "Installed %d package(s)\n", len(results))
			}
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

	case "dumpsys":
		var serial, grepPat string
		var tailLines, maxBytes int
		var useRegex bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--grep":
				if i+1 < len(rest) {
					i++
					grepPat = rest[i]
				}
			case "--regex", "-E":
				useRegex = true
			case "--tail", "-n":
				if i+1 < len(rest) {
					i++
					tailLines, _ = strconv.Atoi(rest[i])
				}
			case "--max-bytes":
				if i+1 < len(rest) {
					i++
					maxBytes, _ = strconv.Atoi(rest[i])
				}
			default:
				pos = append(pos, rest[i])
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android dumpsys <window|display|input|power|battery|SurfaceFlinger|gfxinfo|activity|meminfo|package> [args...] [--grep PAT] [--regex] [--tail N] [--max-bytes N] [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		res, err := dev.Dumpsys(ctx, pos[0], pos[1:], androiddevice.DumpsysOptions{
			Grep:      grepPat,
			Regex:     useRegex,
			TailLines: tailLines,
			MaxBytes:  maxBytes,
		})
		if err != nil {
			return fail(err)
		}
		return emit(res, func() {
			_, _ = out.WriteString(res.Content)
			if !strings.HasSuffix(res.Content, "\n") && res.Content != "" {
				fmt.Fprintln(out)
			}
			if res.Truncated {
				fmt.Fprintf(errOut, "\n[truncated: showing %d bytes — use --grep <pat>, --tail N, or --max-bytes N]\n", res.ShownBytes)
			}
		})

	case "prop":
		var serial, prefix string
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--prefix":
				if i+1 < len(rest) {
					i++
					prefix = rest[i]
				}
			default:
				pos = append(pos, rest[i])
			}
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if len(pos) > 0 && prefix == "" {
			val, err := dev.PropValue(ctx, pos[0])
			if err != nil {
				return fail(err)
			}
			return emit(map[string]string{"key": pos[0], "value": val}, func() {
				fmt.Fprintln(out, val)
			})
		}
		props, err := dev.Props(ctx, prefix)
		if err != nil {
			return fail(err)
		}
		keys := make([]string, 0, len(props))
		for k := range props {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		return emit(map[string]any{"prefix": prefix, "props": props}, func() {
			for _, k := range keys {
				fmt.Fprintf(out, "%s=%s\n", k, props[k])
			}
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
			var qa []string
			if info.ScreenOn != nil {
				qa = append(qa, fmt.Sprintf("ScreenOn: %t", *info.ScreenOn))
			}
			if info.Locked != nil {
				qa = append(qa, fmt.Sprintf("Locked: %t", *info.Locked))
			}
			if info.DarkMode != nil {
				qa = append(qa, fmt.Sprintf("DarkMode: %t", *info.DarkMode))
			}
			if len(qa) > 0 {
				fmt.Fprintln(out, strings.Join(qa, "  "))
			}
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
			var cell []string
			if netInfo.CellularData != nil {
				cell = append(cell, fmt.Sprintf("CellularData: %t", *netInfo.CellularData))
			}
			if netInfo.SIMState != "" {
				cell = append(cell, fmt.Sprintf("SIM: %s", netInfo.SIMState))
			}
			if netInfo.Operator != "" {
				cell = append(cell, fmt.Sprintf("Operator: %s", netInfo.Operator))
			}
			if len(cell) > 0 {
				fmt.Fprintln(out, strings.Join(cell, "  "))
			}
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

	case "ls":
		var serial string
		var longFmt bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "-l", "--long":
				longFmt = true
			default:
				pos = append(pos, rest[i])
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android ls [-l] <remote-dir> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		entries, err := dev.FilesRich(ctx, pos[0])
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"dir": pos[0], "entries": entries}, func() {
			for _, e := range entries {
				if longFmt {
					kind := "f"
					if e.Directory {
						kind = "d"
					}
					ts := "-"
					if e.ModTime > 0 {
						ts = time.Unix(e.ModTime, 0).Format("2006-01-02 15:04:05")
					}
					fmt.Fprintf(out, "%s\t%d\t%s\t%s\n", kind, e.Size, ts, e.Name)
				} else if e.Directory {
					fmt.Fprintf(out, "%s/\n", e.Name)
				} else {
					fmt.Fprintln(out, e.Name)
				}
			}
		})

	case "find":
		var serial string
		var longFmt bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "-l", "--long":
				longFmt = true
			default:
				pos = append(pos, rest[i])
			}
		}
		if len(pos) < 2 {
			return fail(errors.New("usage: posse android find [-l] <remote-root> <query> [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		if longFmt {
			entries, err := dev.FindFilesRich(ctx, pos[0], pos[1])
			if err != nil {
				return fail(err)
			}
			paths := make([]string, 0, len(entries))
			for _, e := range entries {
				paths = append(paths, e.Path)
			}
			return emit(map[string]any{"paths": paths, "entries": entries}, func() {
				for _, e := range entries {
					kind := "f"
					if e.Directory {
						kind = "d"
					}
					ts := "-"
					if e.ModTime > 0 {
						ts = time.Unix(e.ModTime, 0).Format("2006-01-02 15:04:05")
					}
					fmt.Fprintf(out, "%s\t%d\t%s\t%s\n", kind, e.Size, ts, e.Path)
				}
			})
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
		var serial, grepPat string
		var tailLines, maxBytes int
		var useRegex bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-s", "--serial":
				if i+1 < len(rest) {
					i++
					serial = rest[i]
				}
			case "--tail", "-n":
				if i+1 < len(rest) {
					i++
					tailLines, _ = strconv.Atoi(rest[i])
				}
			case "--grep":
				if i+1 < len(rest) {
					i++
					grepPat = rest[i]
				}
			case "--regex", "-E":
				useRegex = true
			case "--max-bytes":
				if i+1 < len(rest) {
					i++
					maxBytes, _ = strconv.Atoi(rest[i])
				}
			default:
				pos = append(pos, rest[i])
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse android read <remote-file> [--tail N] [--grep PAT] [--regex] [--max-bytes N] [-s SERIAL]"))
		}
		dev, err := resolveDevice(serial)
		if err != nil {
			return fail(err)
		}
		res, err := dev.ReadFile(ctx, pos[0], androiddevice.ReadFileOptions{
			TailLines: tailLines,
			Grep:      grepPat,
			Regex:     useRegex,
			MaxBytes:  maxBytes,
		})
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{
			"content":    string(res.Content),
			"shownBytes": res.ShownBytes,
			"totalBytes": res.TotalBytes,
			"truncated":  res.Truncated,
		}, func() {
			_, _ = out.Write(res.Content)
			if res.Truncated {
				if res.TotalBytes >= 0 {
					fmt.Fprintf(errOut, "\n[truncated: showing %d of %d bytes — use --tail N, --grep <pat>, or --max-bytes N]\n", res.ShownBytes, res.TotalBytes)
				} else {
					fmt.Fprintf(errOut, "\n[truncated: showing %d bytes — use --tail N, --grep <pat>, or --max-bytes N]\n", res.ShownBytes)
				}
			}
		})

	case "rotate":
		dev, err := resolveDevice(parseSerialFlag(rest))
		if err != nil {
			return fail(err)
		}
		if surf := s.findSurfaceBySerial(dev.Serial); surf != nil {
			if sess := surf.currentSession(); sess != nil {
				if err := sess.Rotate(); err != nil {
					return fail(err)
				}
			} else {
				return fail(errors.New("open the Android mirror first to rotate via scrcpy"))
			}
		} else {
			return fail(errors.New("open the Android mirror first to rotate via scrcpy"))
		}
		return emit(map[string]bool{"rotated": true}, func() {
			fmt.Fprintln(out, "Rotated device")
		})

	case "throttle":
		var serial, preset, upstream string
		var bypass []string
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
			case "--bypass":
				if i+1 < len(rest) {
					i++
					if strings.TrimSpace(rest[i]) != "" {
						bypass = append(bypass, rest[i])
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
		if !hasCustom && upstream == "" && len(bypass) == 0 && (preset == "" || preset == "status") {
			st := s.throttle.Status(dev.Serial)
			return emit(st, func() {
				if !st.Active {
					fmt.Fprintln(out, "Throttle: off")
					return
				}
				extra := ""
				if len(st.Bypass) > 0 {
					extra = " bypass=" + strings.Join(st.Bypass, ",")
				}
				fmt.Fprintf(out, "Throttle: %s (down=%d KB/s up=%d KB/s latency=%dms jitter=%dms drop=%d%% offline=%v conns=%d%s)\n",
					st.Preset, st.DownKBps, st.UpKBps, st.LatencyMs, st.JitterMs, st.DropPct, st.Offline, st.ActiveConns, extra)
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
			Bypass:    bypass,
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
			extra := ""
			if len(st.Bypass) > 0 {
				extra = " bypass=" + strings.Join(st.Bypass, ",")
			}
			fmt.Fprintf(out, "Throttle active: %s (down=%d KB/s up=%d KB/s latency=%dms jitter=%dms drop=%d%%%s)\n",
				st.Preset, st.DownKBps, st.UpKBps, st.LatencyMs, st.JitterMs, st.DropPct, extra)
			fmt.Fprintln(out, "Note: uses Android global http_proxy; anti-proxy SDKs (e.g. one-tap auth 600005) may still reject while throttle is active.")
		})

	default:
		return fail(fmt.Errorf("unknown subcommand %q (run `posse android guide`)", sub))
	}
}
