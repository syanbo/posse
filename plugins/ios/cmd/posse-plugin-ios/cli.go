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
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	ocr "posse/internal/deviceocr"
	"posse/internal/deviceui"
	"posse/internal/plugin"
	"posse/plugins/ios/internal/ioscond"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iossim"
)

type iosBatchStep struct {
	Action        string `json:"action"`
	Ref           string `json:"ref,omitempty"`
	Where         string `json:"where,omitempty"`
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
	Query         string `json:"query,omitempty"`
	MaxScrolls    int    `json:"maxScrolls,omitempty"`
	Tap           bool   `json:"tap,omitempty"`
	Clear         bool   `json:"clear,omitempty"`
	Enter         bool   `json:"enter,omitempty"`
	Key           string `json:"key,omitempty"`
	Present       string `json:"present,omitempty"`
	Absent        string `json:"absent,omitempty"`
	TimeoutMs     int    `json:"timeoutMs,omitempty"`
	Settle        string `json:"settle,omitempty"`
	SettleMs      int    `json:"settleMs,omitempty"`
	SleepMs       int    `json:"sleepMs,omitempty"`
}

type iosDeviceCapabilities struct {
	Level               string            `json:"level,omitempty"` // "L1" / "L2" / "simulator"
	SupportsTouch       bool              `json:"supportsTouch"`
	SupportsUI          bool              `json:"supportsUI"`
	SupportsOCR         bool              `json:"supportsOCR"`
	SupportsPinch       bool              `json:"supportsPinch"`
	SupportsThrottle    bool              `json:"supportsThrottle"`
	SupportsSimControls bool              `json:"supportsSimControls"`
	SupportsRecord      bool              `json:"supportsRecord"`
	RunnerActive        bool              `json:"runnerActive,omitempty"`
	RunnerStarting      bool              `json:"runnerStarting,omitempty"`
	UnavailableReasons  map[string]string `json:"unavailableReasons,omitempty"`
}

type iosActionSelectOpts struct {
	Condition     deviceui.Condition
	Strict        bool
	Index         int
	HasIndex      bool
	AllowDisabled bool
	IfTag         string
	NoVerify      bool
	Timeout       time.Duration
	ExpectPresent string
	ExpectAbsent  string
	ExpectTimeout time.Duration
}

const iosRefVerifyFreshWindow = 500 * time.Millisecond

func hasIOSCondition(c deviceui.Condition) bool {
	return c.Text != "" || c.Label != "" || c.ID != "" || c.Type != "" || c.Trait != ""
}

func attachIOSSelectMeta(payload map[string]any, sel *deviceui.SelectResult) {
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

func (s *iosPluginServer) deriveIOSCapabilities(kind, udid string, booted bool) iosDeviceCapabilities {
	if kind == "usb" {
		active := s.runner != nil && s.runner.ActiveSession(udid) != nil
		starting := s.runner != nil && s.runner.IsStarting(udid)
		level := "L1"
		if active {
			level = "L2"
		}
		caps := iosDeviceCapabilities{
			Level:               level,
			SupportsTouch:       active,
			SupportsUI:          active,
			SupportsOCR:         true,
			SupportsPinch:       active,
			SupportsThrottle:    true,
			SupportsSimControls: false,
			SupportsRecord:      true,
			RunnerActive:        active,
			RunnerStarting:      starting,
			UnavailableReasons: map[string]string{
				"sim": "simulator_only",
			},
		}
		if !active {
			reason := "l2_runner_inactive"
			if starting {
				reason = "l2_runner_starting"
			}
			caps.UnavailableReasons["touch"] = reason
			caps.UnavailableReasons["ui"] = reason
			caps.UnavailableReasons["pinch"] = reason
		}
		return caps
	}
	caps := iosDeviceCapabilities{
		Level:               "simulator",
		SupportsTouch:       booted,
		SupportsUI:          booted,
		SupportsOCR:         booted,
		SupportsPinch:       false,
		SupportsThrottle:    false,
		SupportsSimControls: booted,
		SupportsRecord:      booted,
		UnavailableReasons: map[string]string{
			"pinch":    "physical_only",
			"throttle": "physical_only",
		},
	}
	if !booted {
		caps.UnavailableReasons["touch"] = "simulator_shutdown"
		caps.UnavailableReasons["ui"] = "simulator_shutdown"
		caps.UnavailableReasons["sim"] = "simulator_shutdown"
		caps.UnavailableReasons["record"] = "simulator_shutdown"
	}
	return caps
}

func (s *iosPluginServer) resolveIOSSelectorOpts(ctx context.Context, observeFn func() (*deviceui.Observation, error), opts deviceui.SelectOptions, timeout time.Duration) (deviceui.SelectResult, *deviceui.Observation, error) {
	if err := opts.Condition.Validate(); err != nil {
		return deviceui.SelectResult{}, nil, deviceui.NewActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, err.Error())
	}
	if opts.Index < 0 {
		opts.Index = 0
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for {
		obs, err := observeFn()
		if err == nil && obs != nil {
			res, serr := deviceui.Select(obs, opts)
			if serr == nil {
				return res, obs, nil
			}
			lastErr = serr
			var ae *deviceui.ActionError
			if errors.As(serr, &ae) {
				if ae.Code != deviceui.ErrCodeElementNotFound && ae.Code != deviceui.ErrCodeAmbiguousSelector {
					return deviceui.SelectResult{}, obs, serr
				}
			}
		} else if ctx.Err() != nil {
			return deviceui.SelectResult{}, nil, ctx.Err()
		} else if err != nil {
			lastErr = err
		}
		if timeout <= 0 || time.Now().After(deadline) {
			if lastErr != nil {
				return deviceui.SelectResult{}, nil, lastErr
			}
			return deviceui.SelectResult{}, nil, deviceui.NewActionError(deviceui.ErrCodeElementNotFound, deviceui.PhasePreflight, deviceui.EffectNone, fmt.Sprintf("no UI element matched selector (index=%d)", opts.Index))
		}
		if err := sleepCtx(ctx, 250*time.Millisecond); err != nil {
			return deviceui.SelectResult{}, nil, err
		}
	}
}

func (s *iosPluginServer) verifyIOSRefAndTag(ctx context.Context, udid, ref, ifTag string, noVerify bool, observeFn func() (*deviceui.Observation, error)) (deviceui.Node, image.Point, int, int, error) {
	store := s.snapshotStore(udid)
	node, sz, err := store.ResolveRef(ref, 0)
	if err != nil {
		return deviceui.Node{}, image.Point{}, 0, 0, deviceui.WrapActionError(deviceui.ErrCodeElementNotFound, deviceui.PhasePreflight, deviceui.EffectNone, err)
	}
	lastObs := store.Last(0)
	needFresh := ifTag != "" || (!noVerify && (lastObs == nil || time.Since(lastObs.CapturedAt) > iosRefVerifyFreshWindow))
	if !needFresh {
		return node, node.Bounds.Center(), sz.X, sz.Y, nil
	}
	curObs, oerr := observeFn()
	if oerr != nil {
		return deviceui.Node{}, image.Point{}, 0, 0, oerr
	}
	if err := deviceui.ValidateIfTag(curObs, ifTag); err != nil {
		return deviceui.Node{}, image.Point{}, 0, 0, err
	}
	if !noVerify {
		verified, verr := deviceui.VerifyRefTarget(node, curObs, deviceui.DefaultStabilityTolerancePx)
		if verr != nil {
			return deviceui.Node{}, image.Point{}, 0, 0, verr
		}
		return verified, verified.Bounds.Center(), curObs.Width, curObs.Height, nil
	}
	return node, node.Bounds.Center(), sz.X, sz.Y, nil
}

func waitIOSExpect(ctx context.Context, observeFn func() (deviceui.FilteredObservation, *deviceui.Observation, error), presentSpec, absentSpec string, timeout time.Duration) (deviceui.FilteredObservation, error) {
	spec := presentSpec
	wantPresent := true
	if spec == "" {
		spec = absentSpec
		wantPresent = false
	}
	cond, err := parseIOSWaitCondition(spec)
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
		f, obs, err := observeFn()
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

func (s *iosPluginServer) snapshotStore(udid string) *deviceui.SnapshotStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.snaps[udid]
	if !ok {
		st = &deviceui.SnapshotStore{}
		s.snaps[udid] = st
	}
	return st
}

func (s *iosPluginServer) findSurfaceByUDID(udid string) *iosSurface {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, surf := range s.surfaces {
		if surf != nil && iosdevice.SameUDID(surf.udid, udid) {
			return surf
		}
	}
	return nil
}

// resolveSimulatorPhysicalSize 按物理屏幕分辨率返回 (w, h)，与 observe 坐标空间保持一致；
// 绝不优先使用被 MaxLongSide 缩放过的投屏推流帧尺寸 surf.lastW/lastH，避免坐标模式点击偏飞。
func (s *iosPluginServer) resolveSimulatorPhysicalSize(udid string, sess *iossim.Session, surf *iosSurface) (int, int) {
	if sz, ok := s.snapshotStore(udid).PhysicalSize(0); ok && sz.X > 0 && sz.Y > 0 {
		return sz.X, sz.Y
	}
	if sess != nil {
		disp := sess.ActiveDisplayInfo()
		if w, h := disp.OrientedWidth(), disp.OrientedHeight(); w > 0 && h > 0 {
			return w, h
		}
		if disp.Width > 0 && disp.Height > 0 {
			return disp.Width, disp.Height
		}
	}
	if surf != nil {
		surf.frameMu.RLock()
		w, h := surf.lastW, surf.lastH
		surf.frameMu.RUnlock()
		if w > 0 && h > 0 {
			return w, h
		}
	}
	return 1179, 2556
}

// withIOSSession 优先复用已打开的投屏会话；无头模式下以无帧模式打开轻量会话并复用 HIDPool 长连接（不注册 IOSurface 回调）。
func (s *iosPluginServer) withIOSSession(ctx context.Context, tc iossim.Toolchain, udid string, fn func(*iossim.Session, int, int) error) error {
	if surf := s.findSurfaceByUDID(udid); surf != nil && surf.sess != nil {
		w, h := s.resolveSimulatorPhysicalSize(udid, surf.sess, surf)
		return fn(surf.sess, w, h)
	}
	sess, err := iossim.OpenSession(ctx, tc, udid, iossim.SessionOptions{
		MaxLongSide: 1280,
		HIDPool:     s.hidPool,
	})
	if err != nil {
		return err
	}
	defer sess.Close()
	w, h := s.resolveSimulatorPhysicalSize(udid, sess, nil)
	return fn(sess, w, h)
}

func (s *iosPluginServer) observeIOS(ctx context.Context, tc iossim.Toolchain, udid string, useOCR bool, opts deviceui.FilterOptions) (deviceui.FilteredObservation, *deviceui.Observation, error) {
	return s.observeIOSWithPrivacy(ctx, tc, udid, useOCR, false, opts)
}

// hasFocusedPasswordFieldNow 快速检查当前设备 AX 树中是否存在聚焦中的密码输入框（支持有/无 GUI 投屏会话）。
func (s *iosPluginServer) hasFocusedPasswordFieldNow(ctx context.Context, tc iossim.Toolchain, udid string) (*deviceui.Observation, bool, error) {
	var axObs *deviceui.Observation
	var err error
	if surf := s.findSurfaceByUDID(udid); surf != nil && surf.sess != nil {
		axObs, err = surf.sess.Observe(ctx)
	} else {
		axObs, err = iossim.ObserveHeadlessWithPool(ctx, tc, udid, s.hidPool)
	}
	if err != nil {
		return nil, false, err
	}
	if axObs == nil {
		return nil, false, errors.New("accessibility tree unavailable")
	}
	return axObs, iossim.HasFocusedPasswordField(axObs), nil
}

// observeIOSWithPrivacy 执行无障碍树与 Vision OCR 采集：
// 1) 当 skipOCR 为 true、无障碍树中存在聚焦中的密码框、或快照残缺（Partial）时，强制熔断 OCR 防止明文密码泄露；
// 2) 当未显式指定 --ocr 且完整无障碍树节点稀少（如 Flutter/Unity/自绘 Canvas）时，自动融合 OCR 补齐可点击文字。
func (s *iosPluginServer) observeIOSWithPrivacy(ctx context.Context, tc iossim.Toolchain, udid string, useOCR, skipOCR bool, opts deviceui.FilterOptions) (deviceui.FilteredObservation, *deviceui.Observation, error) {
	accurate := s.isOCRAccurate()
	observeAX := func() (*deviceui.Observation, error) {
		if surf := s.findSurfaceByUDID(udid); surf != nil && surf.sess != nil {
			return surf.sess.Observe(ctx)
		}
		return iossim.ObserveHeadlessWithPool(ctx, tc, udid, s.hidPool)
	}
	captureOCR := func() (*deviceui.Observation, error) {
		tmpDir, err := os.MkdirTemp(os.TempDir(), "posse-ios-ocr-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmpDir)
		tmpPath := filepath.Join(tmpDir, "ocr.png")
		if err := tc.Screenshot(ctx, udid, tmpPath); err != nil {
			return nil, err
		}
		f, err := os.Open(tmpPath)
		if err != nil {
			return nil, err
		}
		cfg, _, derr := image.DecodeConfig(f)
		f.Close()
		if derr != nil {
			return nil, derr
		}
		boxes, err := ocr.RecognizeFile(ctx, tmpPath, ocr.Options{Accurate: accurate})
		if err != nil {
			return nil, err
		}
		return ocr.ToObservation(boxes, cfg.Width, cfg.Height, "ocr"), nil
	}
	return s.observeIOSWithPrivacyUsing(udid, useOCR, skipOCR, opts, observeAX, captureOCR)
}

func (s *iosPluginServer) observeIOSWithPrivacyUsing(
	udid string,
	useOCR, skipOCR bool,
	opts deviceui.FilterOptions,
	observeAX func() (*deviceui.Observation, error),
	captureOCR func() (*deviceui.Observation, error),
) (deviceui.FilteredObservation, *deviceui.Observation, error) {
	var obs *deviceui.Observation
	var err error
	if useOCR {
		// 即使显式传了 --ocr，如果检测到聚焦密码框（含无头 CLI）或刚向密码框填充过，仍强制熔断 OCR；
		// 无障碍树探测失败或返回 Partial 快照时 fail-closed 拒绝 OCR，避免未知焦点下泄露明文密码。
		if skipOCR {
			return deviceui.FilteredObservation{}, nil, errors.New("OCR suppressed for password input")
		}
		axObs, axErr := observeAX()
		if axErr != nil || axObs == nil || axObs.Partial {
			ae := deviceui.NewActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, "OCR blocked: accessibility tree is unavailable or partial, cannot verify password field state")
			ae.Retryable = true
			ae.Reason = "accessibility_unavailable"
			return deviceui.FilteredObservation{}, nil, ae
		}
		if iossim.HasFocusedPasswordField(axObs) {
			obs = axObs
		}
		if obs == nil {
			obs, err = captureOCR()
			if err != nil {
				return deviceui.FilteredObservation{}, nil, err
			}
		}
	} else {
		obs, err = observeAX()
		if err != nil {
			return deviceui.FilteredObservation{}, nil, err
		}
		if obs == nil {
			return deviceui.FilteredObservation{}, nil, errors.New("accessibility tree unavailable")
		}
		// 无障碍树残缺（Partial=true）时无法确认不存在隐藏的密码输入框，禁止对未验证画面跑全屏无脱敏 OCR。
		if !skipOCR && !obs.Partial && !iossim.HasFocusedPasswordField(obs) && len(obs.Nodes) < 3 {
			if ocrObs, oerr := captureOCR(); oerr == nil && ocrObs != nil && len(ocrObs.Nodes) > 0 {
				obs = mergeAXAndOCRObservation(obs, ocrObs)
			}
		}
	}
	if !obs.Partial {
		s.snapshotStore(udid).Save(obs, 0)
	}
	filtered, err := deviceui.Filter(obs, opts)
	if err != nil {
		return deviceui.FilteredObservation{}, nil, err
	}
	return filtered, obs, nil
}

// verifyFocusedPasswordForFill 评估无障碍快照以判断当前焦点是否为密码框；
// 当无障碍树采集报错、为空或残缺（Partial=true）时 fail-closed 拒绝写入，防止密码框状态未知时走明文路径。
func verifyFocusedPasswordForFill(axObs *deviceui.Observation, focusedPW bool, axErr error) (bool, error) {
	if axErr != nil || axObs == nil || axObs.Partial {
		return false, newFillAccessibilityUnavailableError()
	}
	return focusedPW, nil
}

func (s *iosPluginServer) checkSimulatorFocusedPasswordForFill(ctx context.Context, tc iossim.Toolchain, udid string) (bool, error) {
	axObs, focusedPW, axErr := s.hasFocusedPasswordFieldNow(ctx, tc, udid)
	return verifyFocusedPasswordForFill(axObs, focusedPW, axErr)
}

const defaultScreenshotTimeout = 30 * time.Second

type screenshotOptions struct {
	UDID     string
	OutPath  string
	Annotate bool
	UseOCR   bool
	Timeout  time.Duration
}

func parseScreenshotArgs(args []string) (screenshotOptions, error) {
	var opts screenshotOptions
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-u" || arg == "--udid":
			if i+1 >= len(args) {
				return opts, errors.New("--udid requires a value")
			}
			i++
			opts.UDID = args[i]
		case strings.HasPrefix(arg, "-u="):
			opts.UDID = strings.TrimPrefix(arg, "-u=")
		case strings.HasPrefix(arg, "--udid="):
			opts.UDID = strings.TrimPrefix(arg, "--udid=")
		case arg == "-o" || arg == "--out":
			if i+1 >= len(args) {
				return opts, errors.New("--out requires a path")
			}
			i++
			opts.OutPath = args[i]
		case strings.HasPrefix(arg, "-o="):
			opts.OutPath = strings.TrimPrefix(arg, "-o=")
		case strings.HasPrefix(arg, "--out="):
			opts.OutPath = strings.TrimPrefix(arg, "--out=")
		case arg == "--annotate":
			opts.Annotate = true
		case arg == "--ocr":
			opts.UseOCR = true
		case arg == "--timeout":
			if i+1 >= len(args) {
				return opts, errors.New("--timeout requires a duration value (e.g. 8s)")
			}
			i++
			d, err := time.ParseDuration(strings.TrimSpace(args[i]))
			if err != nil || d <= 0 {
				return opts, fmt.Errorf("invalid --timeout %q (use a positive duration like 8s)", args[i])
			}
			opts.Timeout = d
		case strings.HasPrefix(arg, "--timeout="):
			raw := strings.TrimSpace(strings.TrimPrefix(arg, "--timeout="))
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 {
				return opts, fmt.Errorf("invalid --timeout %q (use a positive duration like 8s)", raw)
			}
			opts.Timeout = d
		}
	}
	return opts, nil
}

func withScreenshotTimeout(ctx context.Context, requested time.Duration) (context.Context, context.CancelFunc) {
	if requested > 0 {
		return context.WithTimeout(ctx, requested)
	}
	return context.WithTimeout(ctx, defaultScreenshotTimeout)
}

// captureSimulatorScreenshot 无论是否 --annotate，均先通过 os.TempDir() 下唯一临时文件调用 tc.Screenshot，
// 再把图像字节落盘到目标路径，避免 simctl 直接写入 ~/Desktop 等 TCC 受保护目录时卡死在 MDItemCreate。
func captureSimulatorScreenshot(
	ctx context.Context,
	tc iossim.Toolchain,
	udid, outPath string,
	annotate bool,
	observeFn func(context.Context) (*deviceui.Observation, error),
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(os.TempDir(), "posse-ios-shot-*")
	if err != nil {
		return fmt.Errorf("create temp screenshot dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	lowerOut := strings.ToLower(outPath)
	wantJPEG := strings.HasSuffix(lowerOut, ".jpg") || strings.HasSuffix(lowerOut, ".jpeg")
	tmpExt := ".png"
	if !annotate && wantJPEG {
		tmpExt = ".jpg"
	}
	tmpPath := filepath.Join(tmpDir, "raw"+tmpExt)
	if err := tc.Screenshot(ctx, udid, tmpPath); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !annotate {
		data, err := os.ReadFile(tmpPath)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return err
		}
		return os.WriteFile(outPath, data, 0o644)
	}

	f, err := os.Open(tmpPath)
	if err != nil {
		return err
	}
	srcImg, _, derr := image.Decode(f)
	f.Close()
	if derr != nil {
		return derr
	}
	if observeFn != nil {
		if obs, oerr := observeFn(ctx); oerr == nil && obs != nil {
			srcImg = deviceui.AnnotateFrame(srcImg, obs)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var buf bytes.Buffer
	if wantJPEG {
		if err := jpeg.Encode(&buf, srcImg, &jpeg.Options{Quality: 85}); err != nil {
			return err
		}
	} else {
		if err := png.Encode(&buf, srcImg); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(outPath, buf.Bytes(), 0o644)
}

// mergeAXAndOCRObservation 在 AX 节点稀少时将不重叠的 OCR 文字节点同时补充进 Nodes 与 AllNodes 并重新编号，
// 确保 wait --present / --absent（遍历 AllNodes）与 observe/tap（遍历 Nodes）口径一致。
func mergeAXAndOCRObservation(ax, ocrObs *deviceui.Observation) *deviceui.Observation {
	if ax == nil {
		return ocrObs
	}
	if ocrObs == nil || len(ocrObs.Nodes) == 0 {
		return ax
	}
	merged := *ax
	merged.Source = ax.Source + "+ocr"
	if merged.Width <= 0 {
		merged.Width = ocrObs.Width
	}
	if merged.Height <= 0 {
		merged.Height = ocrObs.Height
	}
	nodes := make([]deviceui.Node, 0, len(ax.Nodes)+len(ocrObs.Nodes))
	nodes = append(nodes, ax.Nodes...)
	allNodes := make([]deviceui.Node, 0, len(ax.AllNodes)+len(ocrObs.Nodes))
	if len(ax.AllNodes) > 0 {
		allNodes = append(allNodes, ax.AllNodes...)
	} else {
		allNodes = append(allNodes, ax.Nodes...)
	}
	for _, cand := range ocrObs.Nodes {
		c := cand.Bounds.Center()
		dup := false
		for _, exist := range ax.Nodes {
			if c.X >= exist.Bounds.Left && c.X <= exist.Bounds.Right &&
				c.Y >= exist.Bounds.Top && c.Y <= exist.Bounds.Bottom {
				dup = true
				break
			}
		}
		if !dup {
			nodes = append(nodes, cand)
			allNodes = append(allNodes, cand)
		}
	}
	for i := range nodes {
		nodes[i].Ref = fmt.Sprintf("e%d", i+1)
	}
	merged.Nodes = nodes
	merged.AllNodes = allNodes
	return &merged
}

func findTextMatchNodes(obs *deviceui.Observation, query string) []deviceui.Node {
	if obs == nil {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	var exact, partial []deviceui.Node
	for _, n := range obs.Nodes {
		t := strings.ToLower(strings.TrimSpace(n.Text))
		l := strings.ToLower(strings.TrimSpace(n.Label))
		if t == q || l == q {
			exact = append(exact, n)
		} else if (t != "" && strings.Contains(t, q)) || (l != "" && strings.Contains(l, q)) {
			partial = append(partial, n)
		}
	}
	rank := func(list []deviceui.Node) []deviceui.Node {
		screenArea := obs.Width * obs.Height
		score := func(n deviceui.Node) int {
			s := 0
			if n.HasTrait("clickable") {
				s += 100
			}
			if n.HasTrait("occluded") {
				s -= 150
			}
			if n.HasTrait("disabled") {
				s -= 50
			}
			area := (n.Bounds.Right - n.Bounds.Left) * (n.Bounds.Bottom - n.Bounds.Top)
			if screenArea > 0 && area >= screenArea*8/10 {
				s -= 200 // 避免命中铺满全屏的根容器
			}
			return s
		}
		for i := 1; i < len(list); i++ {
			for j := i; j > 0 && score(list[j]) > score(list[j-1]); j-- {
				list[j], list[j-1] = list[j-1], list[j]
			}
		}
		return list
	}
	if len(exact) > 0 {
		return rank(exact)
	}
	return rank(partial)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func isIOSElementRef(s string) bool {
	if len(s) < 2 || (s[0] != 'e' && s[0] != 'E') {
		return false
	}
	_, err := strconv.Atoi(s[1:])
	return err == nil
}

func parseIOSWaitCondition(spec string) (deviceui.Condition, error) {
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

func iosSwipeCoords(dir string, w, h int) (x1, y1, x2, y2 int, ok bool) {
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

func (s *iosPluginServer) resolveIOSPoint(udid string, args []string) (pt image.Point, w, h int, rest []string, err error) {
	if len(args) == 0 {
		return image.Point{}, 0, 0, nil, errors.New("target ref or x y coordinates required")
	}
	store := s.snapshotStore(udid)
	if isIOSElementRef(args[0]) {
		node, sz, rerr := store.ResolveRef(args[0], 0)
		if rerr != nil {
			return image.Point{}, 0, 0, nil, fmt.Errorf("resolve %s: %w (run `posse ios observe` first)", args[0], rerr)
		}
		return node.Bounds.Center(), sz.X, sz.Y, args[1:], nil
	}
	if len(args) < 2 {
		return image.Point{}, 0, 0, nil, errors.New("provide either element ref (e.g. e3) or x y coordinates")
	}
	x, err1 := strconv.Atoi(args[0])
	y, err2 := strconv.Atoi(args[1])
	if err1 != nil || err2 != nil {
		return image.Point{}, 0, 0, nil, fmt.Errorf("invalid coordinates %q %q", args[0], args[1])
	}
	if sz, ok := store.PhysicalSize(0); ok {
		w, h = sz.X, sz.Y
	}
	return image.Pt(x, y), w, h, args[2:], nil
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

func performIOSTap(ctx context.Context, sess *iossim.Session, pt image.Point, w, h int, longPress, doubleTap bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tapOnce := func(hold time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := sess.TouchUI(iossim.TouchDown, pt.X, pt.Y, w, h); err != nil {
			return err
		}
		if err := sleepCtx(ctx, hold); err != nil {
			_ = sess.TouchUI(iossim.TouchUp, pt.X, pt.Y, w, h)
			return err
		}
		return sess.TouchUI(iossim.TouchUp, pt.X, pt.Y, w, h)
	}
	if longPress {
		return tapOnce(650 * time.Millisecond)
	}
	if doubleTap {
		if err := tapOnce(40 * time.Millisecond); err != nil {
			return err
		}
		if err := sleepCtx(ctx, 70*time.Millisecond); err != nil {
			return err
		}
		return tapOnce(40 * time.Millisecond)
	}
	return tapOnce(40 * time.Millisecond)
}

func performIOSSwipe(ctx context.Context, sess *iossim.Session, x1, y1, x2, y2, w, h, ms int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if ms < 50 || ms > 3000 {
		ms = 300
	}
	steps := max(4, ms/16)
	if steps > 40 {
		steps = 40
	}
	stepDelay := time.Duration(ms/steps) * time.Millisecond
	if err := sess.TouchUI(iossim.TouchDown, x1, y1, w, h); err != nil {
		return err
	}
	lastX, lastY := x1, y1
	for i := 1; i <= steps; i++ {
		if err := ctx.Err(); err != nil {
			_ = sess.TouchUI(iossim.TouchUp, lastX, lastY, w, h)
			return err
		}
		tx := x1 + (x2-x1)*i/steps
		ty := y1 + (y2-y1)*i/steps
		if err := sess.TouchUI(iossim.TouchMove, tx, ty, w, h); err != nil {
			return err
		}
		lastX, lastY = tx, ty
		if err := sleepCtx(ctx, stepDelay); err != nil {
			_ = sess.TouchUI(iossim.TouchUp, lastX, lastY, w, h)
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		_ = sess.TouchUI(iossim.TouchUp, lastX, lastY, w, h)
		return err
	}
	return sess.TouchUI(iossim.TouchUp, x2, y2, w, h)
}

func performIOSKey(ctx context.Context, sess *iossim.Session, keyName string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch strings.ToLower(strings.TrimSpace(keyName)) {
	case "home":
		return sess.Button(iossim.ButtonHome)
	case "recent", "app_switcher", "switcher":
		return sess.AppSwitcher()
	case "lock", "power":
		return sess.Button(iossim.ButtonLock)
	case "volume_up", "volumeup", "volup":
		return sess.Button(iossim.ButtonVolumeUp)
	case "volume_down", "volumedown", "voldown":
		return sess.Button(iossim.ButtonVolumeDown)
	default:
		usage := mapKeyNameToHID(keyName)
		if usage == 0 {
			return fmt.Errorf("unknown iOS key %q", keyName)
		}
		return sess.Key(usage)
	}
}

func (s *iosPluginServer) runIOSCLI(ctx context.Context, args []string, asJSON bool, stdin, cwd string, out, errOut *bytes.Buffer) int {
	var clean []string
	for _, a := range args {
		if a == "--json" {
			asJSON = true
			continue
		}
		clean = append(clean, a)
	}
	if len(clean) == 0 || clean[0] == "-h" || clean[0] == "--help" || clean[0] == "help" {
		fmt.Fprintln(out, "Usage: posse ios <guide|devices|apps|runner|open|observe|screenshot|record|tap|tap-text|scroll-to|swipe|drag|pinch|fill|key|alert|perform|wait|batch|boot|shutdown|install|uninstall|launch|stop|open-url|sim|throttle|logs|crashes|pull> [options]")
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
			if raw, ok := emitOutcomeUnknownJSON(err); ok {
				fmt.Fprintln(out, raw)
				return 1
			}
			fmt.Fprintln(out, string(deviceui.MarshalErrorJSON(err)))
			return 1
		}
		fmt.Fprintf(errOut, "posse ios %s: %s\n", sub, deviceui.FormatActionErrorText(err))
		return 1
	}

	if sub == "guide" {
		if len(rest) > 0 && rest[0] == "--skill" {
			fmt.Fprint(out, "---\nname: posse-ios\ndescription: \"Inspect, debug, and control local iOS simulators and USB physical iPhones with posse ios (auto-settling tap/scroll-to/fill/alert/perform/batch, crashes, launch --env/--restart, recording).\"\n---\n\nBefore running any `posse ios` command, run `posse ios guide`.\n")
			return 0
		}
		fmt.Fprint(out, iosGuide)
		return 0
	}

	tc, tcErr := s.discoverSimToolchain()
	requireSimToolchain := func() bool {
		return tcErr == nil
	}

	postObserveSafe := func(udid, baselineSig string, useOCR, noObserve, skipOCR bool, settle settleSpec) (any, *deviceui.SettleStats) {
		if noObserve || ctx.Err() != nil {
			return nil, nil
		}
		f, st := s.autoSettleSimulator(ctx, tc, udid, baselineSig, useOCR, skipOCR, settle)
		return f, &st
	}

	postObserve := func(udid, baselineSig string, useOCR, noObserve bool, settle settleSpec) (any, *deviceui.SettleStats) {
		return postObserveSafe(udid, baselineSig, useOCR, noObserve, false, settle)
	}

	switch sub {
	case "devices":
		physList, _ := iosdevice.NewClient("").ListUSBDevices(ctx)
		var sims []iossim.Device
		var tcSummary *iossim.ToolchainSummary
		if requireSimToolchain() {
			sims, _ = tc.ListDevices(ctx)
			if asJSON {
				sum := tc.InspectSummary(ctx)
				tcSummary = &sum
			}
		}
		type devRow struct {
			UDID              string                  `json:"udid"`
			Name              string                  `json:"name"`
			Runtime           string                  `json:"runtime"`
			State             string                  `json:"state"`
			Kind              string                  `json:"kind"`
			HIDTransport      iossim.HIDTransportKind `json:"hidTransport,omitempty"`
			HIDFallbackReason string                  `json:"hidFallbackReason,omitempty"`
			LastHIDError      string                  `json:"lastHidError,omitempty"`
			Capabilities      iosDeviceCapabilities   `json:"capabilities"`
		}
		rows := make([]devRow, 0, len(physList)+len(sims))
		for _, d := range physList {
			rt := d.OSVersion
			if rt != "" && !strings.HasPrefix(strings.ToLower(rt), "ios") {
				rt = "iOS " + rt
			}
			rows = append(rows, devRow{
				UDID:         d.UDID,
				Name:         d.DisplayName(),
				Runtime:      rt,
				State:        "Online",
				Kind:         "usb",
				Capabilities: s.deriveIOSCapabilities("usb", d.UDID, true),
			})
		}
		for _, d := range sims {
			row := devRow{
				UDID:         d.UDID,
				Name:         d.Name,
				Runtime:      d.Runtime,
				State:        d.State,
				Kind:         "simulator",
				Capabilities: s.deriveIOSCapabilities("simulator", d.UDID, d.Booted()),
			}
			if s.hidPool != nil {
				st := s.hidPool.Status(d.UDID)
				row.HIDTransport = st.Transport
				row.HIDFallbackReason = st.FallbackReason
				row.LastHIDError = st.LastError
			}
			rows = append(rows, row)
		}
		payload := map[string]any{"devices": rows}
		if tcSummary != nil {
			payload["toolchain"] = tcSummary
		}
		return emit(payload, func() {
			for _, d := range rows {
				fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\n", d.UDID, d.Name, d.Runtime, d.State, d.Kind)
			}
		})

	case "open", "show":
		var udid string
		var useGUI bool
		for i := 0; i < len(rest); i++ {
			switch {
			case rest[i] == "-u" || rest[i] == "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case strings.HasPrefix(rest[i], "-u="):
				udid = strings.TrimPrefix(rest[i], "-u=")
			case strings.HasPrefix(rest[i], "--udid="):
				udid = strings.TrimPrefix(rest[i], "--udid=")
			case rest[i] == "--gui":
				useGUI = true
			default:
				if udid == "" && !strings.HasPrefix(rest[i], "-") {
					udid = rest[i]
				}
			}
		}
		dev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		kind := "simulator"
		if dev.Physical {
			kind = "usb"
		} else {
			if !requireSimToolchain() {
				return fail(tcErr)
			}
			if !dev.SimDev.Booted() {
				if err := tc.Boot(ctx, dev.UDID); err != nil {
					return fail(err)
				}
				s.hidPool.Evict(dev.UDID)
				// 冷启动模拟器后等待显示端口就绪并通知宿主刷新设备列表，避免 surface.open 立刻撞上未就绪的 framebuffer。
				readyDeadline := time.Now().Add(8 * time.Second)
				for time.Now().Before(readyDeadline) {
					if disps, derr := tc.ListDisplays(ctx, dev.UDID); derr == nil && len(disps) > 0 {
						break
					}
					if err := sleepCtx(ctx, 250*time.Millisecond); err != nil {
						return fail(err)
					}
				}
				if s.conn != nil {
					_ = s.conn.Notify("device.changed", map[string]string{"deviceId": dev.UDID})
				}
			}
		}
		if useGUI {
			if dev.Physical {
				return fail(errors.New("--gui is only supported for simulators; omit --gui to open USB iPhone in Posse"))
			}
			cmd := exec.CommandContext(ctx, "open", "-a", "Simulator", "--args", "-CurrentDeviceUDID", dev.UDID)
			if outBytes, err := cmd.CombinedOutput(); err != nil {
				return fail(fmt.Errorf("open Simulator.app: %v (%s)", err, strings.TrimSpace(string(outBytes))))
			}
			return emit(map[string]any{"opened": true, "mode": "simulator-app", "udid": dev.UDID, "name": dev.Name, "kind": kind}, func() {
				fmt.Fprintf(out, "Opened %s (%s) in Simulator.app\n", dev.Name, dev.UDID)
			})
		}
		notified := false
		if s.conn != nil {
			if err := s.conn.Notify("surface.present", plugin.SurfacePresentEvent{
				DeviceID: dev.UDID,
				Name:     dev.Name,
				Platform: "ios",
				Kind:     kind,
			}); err != nil {
				return fail(fmt.Errorf("notify Posse to open surface: %w", err))
			}
			notified = true
		}
		opened := s.findSurfaceByUDID(dev.UDID) != nil
		for i := 0; !opened && i < 20; i++ {
			if err := sleepCtx(ctx, 100*time.Millisecond); err != nil {
				return fail(err)
			}
			opened = s.findSurfaceByUDID(dev.UDID) != nil
		}
		return emit(map[string]any{"opened": opened, "notified": notified, "mode": "posse", "udid": dev.UDID, "name": dev.Name, "kind": kind}, func() {
			if opened {
				fmt.Fprintf(out, "Opened %s (%s) in Posse\n", dev.Name, dev.UDID)
			} else {
				fmt.Fprintf(out, "Requested Posse to open %s (%s) (if the Posse window is not running, pass --gui to open Simulator.app)\n", dev.Name, dev.UDID)
			}
		})

	case "apps":
		udid, _ := parseDeviceAndPosArgs(rest, 1)
		dev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if dev.Physical {
			apps, err := iosdevice.NewClient("").ListApps(ctx, dev.UDID)
			if err != nil {
				return fail(err)
			}
			return emit(map[string]any{"udid": dev.UDID, "kind": "usb", "apps": apps}, func() {
				for _, a := range apps {
					scope := "user"
					if a.System {
						scope = "system"
					}
					fmt.Fprintf(out, "%s\t%s\t%s\tcontainer=%v\n", a.BundleID, a.Name, scope, a.ContainerAccessible)
				}
			})
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		apps, err := tc.ListApps(ctx, dev.UDID)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"udid": dev.UDID, "kind": "simulator", "apps": apps}, func() {
			for _, a := range apps {
				fmt.Fprintf(out, "%s\t%s\t%s\n", a.BundleID, a.Name, a.Type)
			}
		})

	case "boot":
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		if len(rest) == 0 {
			return fail(errors.New("usage: posse ios boot <udid>"))
		}
		target := strings.TrimSpace(rest[0])
		if err := checkSimTargetHold(ctx, tc, target, false); err != nil {
			return fail(err)
		}
		if err := tc.Boot(ctx, target); err != nil {
			return fail(err)
		}
		if s.hidPool != nil {
			s.hidPool.Evict(target)
		}
		s.notifyDeviceChanged(target)
		return emit(map[string]string{"udid": target, "state": "Booted"}, func() {
			fmt.Fprintf(out, "Booted simulator %s\n", target)
		})

	case "shutdown":
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		if len(rest) == 0 {
			return fail(errors.New("usage: posse ios shutdown <udid>"))
		}
		target := strings.TrimSpace(rest[0])
		if err := checkSimTargetHold(ctx, tc, target, true); err != nil {
			return fail(err)
		}
		s.releaseDeviceResources(target)
		if err := tc.Shutdown(ctx, target); err != nil {
			return fail(err)
		}
		if s.hidPool != nil {
			s.hidPool.Evict(target)
		}
		s.notifyDeviceChanged(target)
		return emit(map[string]string{"udid": target, "state": "Shutdown"}, func() {
			fmt.Fprintf(out, "Shut down simulator %s\n", target)
		})

	case "install":
		udid, pos := parseDeviceAndPosArgs(rest, 2)
		if len(pos) < 1 {
			return fail(errors.New("usage: posse ios install [udid] <app-or-ipa-path> [-u UDID]"))
		}
		pkgPath := resolveIOSLocalPath(cwd, pos[0])
		dev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if dev.Physical {
			if err := iosdevice.NewClient("").InstallApp(ctx, dev.UDID, pkgPath); err != nil {
				return fail(err)
			}
		} else {
			if !requireSimToolchain() {
				return fail(tcErr)
			}
			if err := tc.Install(ctx, dev.UDID, pkgPath); err != nil {
				return fail(err)
			}
		}
		return emit(map[string]any{"installed": true, "udid": dev.UDID}, func() {
			fmt.Fprintf(out, "Installed %s on %s\n", pkgPath, dev.UDID)
		})

	case "uninstall":
		udid, pos := parseDeviceAndPosArgs(rest, 2)
		if len(pos) < 1 {
			return fail(errors.New("usage: posse ios uninstall [udid] <bundle-id> [-u UDID]"))
		}
		dev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if dev.Physical {
			if err := iosdevice.NewClient("").UninstallApp(ctx, dev.UDID, pos[0]); err != nil {
				return fail(err)
			}
		} else {
			if !requireSimToolchain() {
				return fail(tcErr)
			}
			if err := tc.Uninstall(ctx, dev.UDID, pos[0]); err != nil {
				return fail(err)
			}
		}
		return emit(map[string]any{"uninstalled": true, "udid": dev.UDID}, func() {
			fmt.Fprintf(out, "Uninstalled %s from %s\n", pos[0], dev.UDID)
		})

	case "runner":
		return s.runRunnerCLI(ctx, rest, emit, fail, out)

	case "launch":
		lopts, err := parseLaunchArgs(rest)
		if err != nil {
			return fail(err)
		}
		if lopts.BundleID == "" {
			return fail(errors.New("usage: posse ios launch [udid] <bundle-id> [--restart] [--env K=V]... [-u UDID] [-- args...]"))
		}
		dev, err := s.resolveAnyIOSDevice(ctx, lopts.UDID)
		if err != nil {
			return fail(err)
		}
		startNs := time.Now().UnixNano()
		via := "simctl"
		var pid string
		if dev.Physical {
			via = "devicectl"
			pid, err = iosdevice.NewClient("").LaunchAppWithOptions(ctx, dev.UDID, lopts.BundleID, iosdevice.LaunchOptions{
				Args:      lopts.Args,
				Env:       lopts.Env,
				Terminate: lopts.Restart,
			})
			// App Store 等非开发签名包 devicectl launch 可能失败，仅在未指定 --env/--restart 时降级用 Runner activate，避免静默丢弃环境变量或重启语义。
			if err != nil && !lopts.Restart && len(lopts.Env) == 0 && s.runner != nil {
				if sess := s.runner.ActiveSession(dev.UDID); sess != nil {
					if aerr := sess.Client.Activate(ctx, lopts.BundleID); aerr == nil {
						via = "runner"
						err = nil
					}
				}
			}
		} else {
			if !requireSimToolchain() {
				return fail(tcErr)
			}
			pid, err = tc.LaunchWithOptions(ctx, dev.UDID, lopts.BundleID, iossim.LaunchOptions{
				Args:      lopts.Args,
				Env:       lopts.Env,
				Terminate: lopts.Restart,
			})
		}
		if err != nil {
			return fail(err)
		}
		s.recordActionMarker(dev.UDID, "launch", lopts.BundleID, via, startNs, time.Now().UnixNano())
		res := map[string]any{"pid": pid, "udid": dev.UDID, "bundleId": lopts.BundleID}
		if lopts.Restart {
			res["restarted"] = true
		}
		if len(lopts.Env) > 0 {
			res["env"] = lopts.Env
		}
		return emit(res, func() {
			fmt.Fprintf(out, "Launched %s (%s)\n", lopts.BundleID, pid)
		})

	case "stop":
		udid, pos := parseDeviceAndPosArgs(rest, 2)
		if len(pos) < 1 {
			return fail(errors.New("usage: posse ios stop [udid] <bundle-id> [-u UDID]"))
		}
		dev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		startNs := time.Now().UnixNano()
		via := "simctl"
		if dev.Physical {
			via = "devicectl"
			err = iosdevice.NewClient("").TerminateApp(ctx, dev.UDID, pos[0])
		} else {
			if !requireSimToolchain() {
				return fail(tcErr)
			}
			err = tc.Terminate(ctx, dev.UDID, pos[0])
		}
		if err != nil {
			return fail(err)
		}
		s.recordActionMarker(dev.UDID, "stop", pos[0], via, startNs, time.Now().UnixNano())
		return emit(map[string]any{"stopped": true, "udid": dev.UDID}, func() {
			fmt.Fprintf(out, "Stopped %s on %s\n", pos[0], dev.UDID)
		})

	case "open-url":
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		udid, pos := parseDeviceAndPosArgs(rest, 2)
		if len(pos) < 1 {
			return fail(errors.New("usage: posse ios open-url [udid] <url> [-u UDID]"))
		}
		dev, err := resolveBootedSimulator(ctx, tc, udid)
		if err != nil {
			return fail(err)
		}
		startNs := time.Now().UnixNano()
		if err := tc.OpenURL(ctx, dev.UDID, pos[0]); err != nil {
			return fail(err)
		}
		s.recordActionMarker(dev.UDID, "open-url", pos[0], "simctl", startNs, time.Now().UnixNano())
		return emit(map[string]any{"opened": true, "udid": dev.UDID}, func() {
			fmt.Fprintf(out, "Opened %s on %s\n", pos[0], dev.UDID)
		})

	case "observe":
		udid, useOCR, query, limit := parseObserveArgs(rest)
		dev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if dev.Physical {
			filtered, _, partial, err := s.observePhysicalIOS(ctx, dev.PhysDev, useOCR, deviceui.FilterOptions{Query: query, Limit: limit})
			if err != nil {
				return fail(err)
			}
			if partial {
				return emit(map[string]any{"partial": true, "observation": filtered}, func() {
					fmt.Fprint(out, deviceui.FormatText(filtered))
				})
			}
			return emit(filtered, func() {
				fmt.Fprint(out, deviceui.FormatText(filtered))
			})
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		filtered, _, err := s.observeIOS(ctx, tc, dev.UDID, useOCR, deviceui.FilterOptions{Query: query, Limit: limit})
		if err != nil {
			return fail(err)
		}
		return emit(filtered, func() {
			fmt.Fprint(out, deviceui.FormatText(filtered))
		})

	case "screenshot":
		sopts, perr := parseScreenshotArgs(rest)
		if perr != nil {
			return fail(perr)
		}
		shotCtx, cancel := withScreenshotTimeout(ctx, sopts.Timeout)
		defer cancel()

		dev, err := s.resolveAnyIOSDevice(shotCtx, sopts.UDID)
		if err != nil {
			return fail(err)
		}
		outPath := sopts.OutPath
		if outPath == "" {
			outPath = filepath.Join(os.TempDir(), fmt.Sprintf("posse-ios-%d.png", time.Now().UnixMilli()))
		} else {
			outPath = resolveIOSLocalPath(cwd, outPath)
		}
		if dev.Physical {
			img, err := s.capturePhysicalFrame(shotCtx, dev.PhysDev)
			if err != nil {
				return fail(err)
			}
			var outImg image.Image = img
			if sopts.Annotate {
				if _, obs, _, oerr := s.observePhysicalIOS(shotCtx, dev.PhysDev, sopts.UseOCR, deviceui.FilterOptions{}); oerr == nil && obs != nil {
					outImg = deviceui.AnnotateFrame(img, obs)
				}
			}
			if err := shotCtx.Err(); err != nil {
				return fail(err)
			}
			var buf bytes.Buffer
			if strings.HasSuffix(strings.ToLower(outPath), ".jpg") || strings.HasSuffix(strings.ToLower(outPath), ".jpeg") {
				if err := jpeg.Encode(&buf, outImg, &jpeg.Options{Quality: 85}); err != nil {
					return fail(err)
				}
			} else {
				if err := png.Encode(&buf, outImg); err != nil {
					return fail(err)
				}
			}
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				return fail(err)
			}
			if err := os.WriteFile(outPath, buf.Bytes(), 0o644); err != nil {
				return fail(err)
			}
			return emit(map[string]any{"udid": dev.UDID, "path": outPath, "annotated": sopts.Annotate}, func() {
				fmt.Fprintln(out, outPath)
			})
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		var obsFn func(context.Context) (*deviceui.Observation, error)
		if sopts.Annotate {
			obsFn = func(octx context.Context) (*deviceui.Observation, error) {
				_, obs, oerr := s.observeIOS(octx, tc, dev.UDID, sopts.UseOCR, deviceui.FilterOptions{})
				return obs, oerr
			}
		}
		if err := captureSimulatorScreenshot(shotCtx, tc, dev.UDID, outPath, sopts.Annotate, obsFn); err != nil {
			return fail(err)
		}
		return emit(map[string]any{"udid": dev.UDID, "path": outPath, "annotated": sopts.Annotate}, func() {
			fmt.Fprintln(out, outPath)
		})

	case "scroll-to", "scroll_to":
		return s.runScrollToCLI(ctx, tc, requireSimToolchain, tcErr, rest, emit, fail, out)

	case "tap-text":
		var udid string
		var settle settleSpec
		var longPress, doubleTap, useOCR, noObserve bool
		idx := 0
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--index":
				if i+1 < len(rest) {
					i++
					idx, _ = strconv.Atoi(rest[i])
				}
			case "--long":
				longPress = true
			case "--double":
				doubleTap = true
			case "--ocr":
				useOCR = true
			case "--no-observe":
				noObserve = true
			default:
				if sp, ok, perr := parseSettleSpec(rest, &i); ok {
					if perr != nil {
						return fail(perr)
					}
					settle = sp
					continue
				}
				pos = append(pos, rest[i])
			}
		}
		query := strings.TrimSpace(strings.Join(pos, " "))
		if query == "" {
			return fail(errors.New("usage: posse ios tap-text <text> [-u UDID] [--index N] [--ocr] [--long] [--double]"))
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if anyDev.Physical {
			return s.runPhysicalTapText(ctx, anyDev.PhysDev, query, idx, longPress, doubleTap, useOCR, noObserve, settle, emit, fail, out)
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		dev := anyDev.SimDev
		effectiveOCR := useOCR
		_, obs1, err := s.observeIOS(ctx, tc, dev.UDID, effectiveOCR, deviceui.FilterOptions{})
		if err != nil {
			return fail(err)
		}
		matches := findTextMatchNodes(obs1, query)
		if len(matches) == 0 && !effectiveOCR && !obs1.Partial && !iossim.HasFocusedPasswordField(obs1) {
			if _, ocrObs, oerr := s.observeIOS(ctx, tc, dev.UDID, true, deviceui.FilterOptions{}); oerr == nil {
				obs1 = ocrObs
				matches = findTextMatchNodes(obs1, query)
				if len(matches) > 0 {
					effectiveOCR = true
				}
			}
		}
		if idx < 0 || idx >= len(matches) {
			return fail(fmt.Errorf("no element matching %q found", query))
		}
		targetNode := matches[idx]
		pt := targetNode.Bounds.Center()
		rw, rh := obs1.Width, obs1.Height

		// 双帧防抖核验：100ms 后只读复检坐标收敛，避免动画中途点偏。
		if err := sleepCtx(ctx, 100*time.Millisecond); err != nil {
			return fail(err)
		}
		if !effectiveOCR {
			if obs2, oerr := s.observeIOSAXOnly(ctx, tc, dev.UDID); oerr == nil && obs2 != nil {
				m2 := findTextMatchNodes(obs2, query)
				if idx < len(m2) {
					pt2 := m2[idx].Bounds.Center()
					if absInt(pt2.X-pt.X) > deviceui.DefaultStabilityTolerancePx || absInt(pt2.Y-pt.Y) > deviceui.DefaultStabilityTolerancePx {
						pt = pt2
						rw, rh = obs2.Width, obs2.Height
					}
				}
			}
		} else if _, obs2, oerr := s.observeIOS(ctx, tc, dev.UDID, true, deviceui.FilterOptions{}); oerr == nil && obs2 != nil {
			m2 := findTextMatchNodes(obs2, query)
			if idx < len(m2) {
				pt2 := m2[idx].Bounds.Center()
				if absInt(pt2.X-pt.X) > 24 || absInt(pt2.Y-pt.Y) > 24 {
					pt = pt2
					rw, rh = obs2.Width, obs2.Height
				}
			}
		}

		baselineSig := deviceui.ObservationSignature(obs1)
		startNs := time.Now().UnixNano()
		if err := s.withIOSSession(ctx, tc, dev.UDID, func(sess *iossim.Session, w, h int) error {
			if rw > 0 && rh > 0 {
				w, h = rw, rh
			}
			kind, durMs := iosTapCursorSpec(longPress, doubleTap)
			s.notifyIOSPointCursor(dev.UDID, kind, pt.X, pt.Y, w, h, durMs)
			return performIOSTap(ctx, sess, pt, w, h, longPress, doubleTap)
		}); err != nil {
			return fail(err)
		}
		s.recordActionMarker(dev.UDID, "tap", fmt.Sprintf("%d,%d", pt.X, pt.Y), "iossim", startNs, time.Now().UnixNano())
		obs, settleSt := postObserve(dev.UDID, baselineSig, useOCR, noObserve, settle)
		payload := map[string]any{"tapped": true, "query": query, "x": pt.X, "y": pt.Y, "observation": obs}
		if settleSt != nil {
			payload["settle"] = settleSt
		}
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Tapped %q at %d,%d\n", query, pt.X, pt.Y)
			}
		})

	case "record":
		var udid, outPath, outDir, format string
		var duration, maxDur time.Duration
		var fromSpec, toSpec string
		var onlyChanged bool
		var threshold, scale float64
		var maxFrames int
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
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
			outPath = resolveIOSLocalPath(cwd, outPath)
		}
		if outDir != "" {
			outDir = resolveIOSLocalPath(cwd, outDir)
		}
		action := ""
		if len(pos) > 0 {
			action = strings.ToLower(strings.TrimSpace(pos[0]))
		}
		switch {
		case action == "start":
			dev, err := s.resolveAnyIOSDevice(ctx, udid)
			if err != nil {
				return fail(err)
			}
			_ = requireSimToolchain()
			rc, err := s.startRecording(ctx, dev, tc, tcErr, outPath, maxDur)
			if err != nil {
				return fail(err)
			}
			return emit(rc, func() {
				fmt.Fprintf(out, "Recording started: %s -> %s (kind=%s, reusedMirror=%v)\n", rc.ID, rc.OutPath, rc.Kind, rc.ReusedMirror)
			})
		case action == "stop":
			recID := ""
			if len(pos) > 1 {
				recID = strings.TrimSpace(pos[1])
			}
			targetUDID := udid
			if recID == "" && targetUDID == "" {
				if dev, err := s.resolveAnyIOSDevice(ctx, ""); err == nil {
					targetUDID = dev.UDID
				}
			}
			rc, err := s.stopRecording(context.WithoutCancel(ctx), recID, targetUDID, "stopped")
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
			list, err := s.recordingStatus(recID, udid)
			if err != nil {
				return fail(err)
			}
			return emit(map[string]any{"recordings": list}, func() {
				if len(list) == 0 {
					fmt.Fprintln(out, "No active recording.")
					return
				}
				for _, rc := range list {
					fmt.Fprintf(out, "%s\t%s\t%s\t%dms\t%s\n", rc.ID, rc.UDID, rc.State, rc.DurationMs, rc.OutPath)
				}
			})
		case action == "frames":
			if len(pos) < 2 {
				return fail(errors.New("usage: posse ios record frames <recordingId> [--from 1.2s] [--to 2.0s] [--out-dir DIR] [--only-changed] [--format jpg|png] [--scale 0.5] [--max 120]"))
			}
			recID := strings.TrimSpace(pos[1])
			opts := iosExportFramesOptions{
				OutDir:        outDir,
				OnlyChanged:   onlyChanged,
				DiffThreshold: threshold,
				Format:        format,
				Scale:         scale,
				MaxFrames:     maxFrames,
			}
			if fromSpec != "" {
				v, perr := parseIOSTimeOffsetMs(fromSpec)
				if perr != nil {
					return fail(perr)
				}
				opts.FromMs = &v
			}
			if toSpec != "" {
				v, perr := parseIOSTimeOffsetMs(toSpec)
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
			if duration > iosHardRecordMaxDur {
				duration = iosHardRecordMaxDur
			}
			dev, err := s.resolveAnyIOSDevice(ctx, udid)
			if err != nil {
				return fail(err)
			}
			_ = requireSimToolchain()
			capMax := maxDur
			if capMax < duration+5*time.Second {
				capMax = min(iosHardRecordMaxDur, duration+5*time.Second)
			}
			started, err := s.startRecording(ctx, dev, tc, tcErr, outPath, capMax)
			if err != nil {
				return fail(err)
			}
			reason := "duration"
			timer := time.NewTimer(duration)
			select {
			case <-ctx.Done():
				timer.Stop()
				reason = "canceled"
			case <-timer.C:
			}
			rc, err := s.stopRecording(context.WithoutCancel(ctx), started.ID, dev.UDID, reason)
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
			return fail(errors.New("usage: posse ios record <start|stop [id]|status [id]|frames <id>|--duration 4s> [options]"))
		}

	case "tap":
		var udid, whereSpec string
		var settle settleSpec
		var selOpts iosActionSelectOpts
		var longPress, doubleTap, useOCR, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--where":
				if i+1 < len(rest) {
					i++
					whereSpec = rest[i]
				}
			case "--text":
				if i+1 < len(rest) {
					i++
					selOpts.Condition.Text = rest[i]
				}
			case "--label":
				if i+1 < len(rest) {
					i++
					selOpts.Condition.Label = rest[i]
				}
			case "--id":
				if i+1 < len(rest) {
					i++
					selOpts.Condition.ID = rest[i]
				}
			case "--type":
				if i+1 < len(rest) {
					i++
					selOpts.Condition.Type = rest[i]
				}
			case "--trait":
				if i+1 < len(rest) {
					i++
					selOpts.Condition.Trait = rest[i]
				}
			case "--index":
				if i+1 < len(rest) {
					i++
					selOpts.Index, _ = strconv.Atoi(rest[i])
					selOpts.HasIndex = true
				}
			case "--strict":
				selOpts.Strict = true
			case "--allow-disabled":
				selOpts.AllowDisabled = true
			case "--if-tag":
				if i+1 < len(rest) {
					i++
					selOpts.IfTag = rest[i]
				}
			case "--no-verify":
				selOpts.NoVerify = true
			case "--timeout":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						selOpts.Timeout = d
					}
				}
			case "--expect-present":
				if i+1 < len(rest) {
					i++
					selOpts.ExpectPresent = rest[i]
				}
			case "--expect-absent":
				if i+1 < len(rest) {
					i++
					selOpts.ExpectAbsent = rest[i]
				}
			case "--expect-timeout":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						selOpts.ExpectTimeout = d
					}
				}
			case "--long":
				longPress = true
			case "--double":
				doubleTap = true
			case "--ocr":
				useOCR = true
			case "--no-observe":
				noObserve = true
			default:
				if sp, ok, perr := parseSettleSpec(rest, &i); ok {
					if perr != nil {
						return fail(perr)
					}
					settle = sp
					continue
				}
				pos = append(pos, rest[i])
			}
		}
		if selOpts.ExpectPresent != "" && selOpts.ExpectAbsent != "" {
			return fail(deviceui.NewActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, "specify either --expect-present or --expect-absent, not both"))
		}
		if selOpts.ExpectPresent != "" {
			if _, err := parseIOSWaitCondition(selOpts.ExpectPresent); err != nil {
				return fail(deviceui.WrapActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, err))
			}
		}
		if selOpts.ExpectAbsent != "" {
			if _, err := parseIOSWaitCondition(selOpts.ExpectAbsent); err != nil {
				return fail(deviceui.WrapActionError(deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, err))
			}
		}
		if whereSpec != "" {
			parsed, err := parseIOSWaitCondition(whereSpec)
			if err != nil {
				return fail(err)
			}
			if selOpts.Condition.Text == "" {
				selOpts.Condition.Text = parsed.Text
			}
			if selOpts.Condition.Label == "" {
				selOpts.Condition.Label = parsed.Label
			}
			if selOpts.Condition.ID == "" {
				selOpts.Condition.ID = parsed.ID
			}
			if selOpts.Condition.Type == "" {
				selOpts.Condition.Type = parsed.Type
			}
			if selOpts.Condition.Trait == "" {
				selOpts.Condition.Trait = parsed.Trait
			}
		}
		if !hasIOSCondition(selOpts.Condition) && len(pos) == 1 && !isIOSElementRef(pos[0]) && strings.Contains(pos[0], "=") {
			parsed, err := parseIOSWaitCondition(pos[0])
			if err != nil {
				return fail(err)
			}
			selOpts.Condition = parsed
			pos = nil
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if anyDev.Physical {
			return s.runPhysicalTap(ctx, anyDev.PhysDev, pos, selOpts, longPress, doubleTap, useOCR, noObserve, settle, emit, fail, out)
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		dev := anyDev.SimDev
		simObsOnly := func() (*deviceui.Observation, error) {
			_, obs, oerr := s.observeIOS(ctx, tc, dev.UDID, useOCR, deviceui.FilterOptions{})
			return obs, oerr
		}
		var pt image.Point
		var rw, rh int
		var selRes *deviceui.SelectResult
		if hasIOSCondition(selOpts.Condition) {
			sr, obs, err := s.resolveIOSSelectorOpts(ctx, simObsOnly, deviceui.SelectOptions{
				Condition:     selOpts.Condition,
				Strict:        selOpts.Strict,
				Index:         selOpts.Index,
				HasIndex:      selOpts.HasIndex,
				AllowDisabled: selOpts.AllowDisabled,
				IfTag:         selOpts.IfTag,
			}, selOpts.Timeout)
			if err != nil {
				return fail(err)
			}
			selRes = &sr
			pt = sr.Node.Bounds.Center()
			if obs != nil {
				rw, rh = obs.Width, obs.Height
			}
		} else if len(pos) > 0 && isIOSElementRef(pos[0]) {
			_, vpt, vw, vh, err := s.verifyIOSRefAndTag(ctx, dev.UDID, pos[0], selOpts.IfTag, selOpts.NoVerify, simObsOnly)
			if err != nil {
				return fail(err)
			}
			pt, rw, rh = vpt, vw, vh
		} else {
			if selOpts.IfTag != "" {
				curObs, oerr := simObsOnly()
				if oerr != nil {
					return fail(oerr)
				}
				if err := deviceui.ValidateIfTag(curObs, selOpts.IfTag); err != nil {
					return fail(err)
				}
			}
			pt, rw, rh, _, err = s.resolveIOSPoint(dev.UDID, pos)
			if err != nil {
				return fail(err)
			}
		}
		baselineSig := s.baselineObservationSignature(dev.UDID)
		startNs := time.Now().UnixNano()
		if err := s.withIOSSession(ctx, tc, dev.UDID, func(sess *iossim.Session, w, h int) error {
			if rw > 0 && rh > 0 {
				w, h = rw, rh
			}
			kind, durMs := iosTapCursorSpec(longPress, doubleTap)
			s.notifyIOSPointCursor(dev.UDID, kind, pt.X, pt.Y, w, h, durMs)
			return performIOSTap(ctx, sess, pt, w, h, longPress, doubleTap)
		}); err != nil {
			return fail(err)
		}
		s.recordActionMarker(dev.UDID, "tap", fmt.Sprintf("%d,%d", pt.X, pt.Y), "iossim", startNs, time.Now().UnixNano())
		if selOpts.ExpectPresent != "" || selOpts.ExpectAbsent != "" {
			f, werr := waitIOSExpect(ctx, func() (deviceui.FilteredObservation, *deviceui.Observation, error) {
				return s.observeIOS(ctx, tc, dev.UDID, useOCR, deviceui.FilterOptions{})
			}, selOpts.ExpectPresent, selOpts.ExpectAbsent, selOpts.ExpectTimeout)
			if werr != nil {
				ae := deviceui.NormalizeError(werr)
				ae.WithBatchProgress([]deviceui.BatchStepResult{
					{Index: 0, Action: "tap", OK: true, Effect: deviceui.EffectApplied},
					{Index: 1, Action: "wait", OK: false, Effect: deviceui.EffectNone, Error: werr.Error()},
				}, 1, 1)
				return fail(ae)
			}
			payload := map[string]any{"tapped": true, "matched": true, "x": pt.X, "y": pt.Y, "observation": f}
			attachIOSSelectMeta(payload, selRes)
			return emit(payload, func() {
				fmt.Fprint(out, deviceui.FormatText(f))
			})
		}
		obs, settleSt := postObserve(dev.UDID, baselineSig, useOCR, noObserve, settle)
		payload := map[string]any{"tapped": true, "x": pt.X, "y": pt.Y, "observation": obs}
		attachIOSSelectMeta(payload, selRes)
		if settleSt != nil {
			payload["settle"] = settleSt
		}
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Tapped %d,%d\n", pt.X, pt.Y)
			}
		})

	case "swipe":
		var udid string
		ms := 300
		var settle settleSpec
		var useOCR, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--ms":
				if i+1 < len(rest) {
					i++
					ms, _ = strconv.Atoi(rest[i])
				}
			case "--ocr":
				useOCR = true
			case "--no-observe":
				noObserve = true
			default:
				if sp, ok, perr := parseSettleSpec(rest, &i); ok {
					if perr != nil {
						return fail(perr)
					}
					settle = sp
					continue
				}
				pos = append(pos, rest[i])
			}
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if anyDev.Physical {
			return s.runPhysicalSwipe(ctx, anyDev.PhysDev, pos, ms, useOCR, noObserve, settle, emit, fail, out)
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		dev := anyDev.SimDev
		baselineSig := s.baselineObservationSignature(dev.UDID)
		if err := s.withIOSSession(ctx, tc, dev.UDID, func(sess *iossim.Session, w, h int) error {
			var x1, y1, x2, y2 int
			if len(pos) == 1 {
				var ok bool
				x1, y1, x2, y2, ok = iosSwipeCoords(pos[0], w, h)
				if !ok {
					return fmt.Errorf("unknown swipe direction %q (use up|down|left|right)", pos[0])
				}
			} else if len(pos) >= 4 {
				var e1, e2, e3, e4 error
				x1, e1 = strconv.Atoi(pos[0])
				y1, e2 = strconv.Atoi(pos[1])
				x2, e3 = strconv.Atoi(pos[2])
				y2, e4 = strconv.Atoi(pos[3])
				if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
					return errors.New("usage: posse ios swipe <x1 y1 x2 y2 | up|down|left|right> [--ms 300]")
				}
			} else {
				return errors.New("usage: posse ios swipe <x1 y1 x2 y2 | up|down|left|right> [--ms 300]")
			}
			s.notifyIOSSwipeCursor(dev.UDID, x1, y1, x2, y2, w, h, ms)
			return performIOSSwipe(ctx, sess, x1, y1, x2, y2, w, h, ms)
		}); err != nil {
			return fail(err)
		}
		obs, settleSt := postObserve(dev.UDID, baselineSig, useOCR, noObserve, settle)
		payload := map[string]any{"swiped": true, "observation": obs}
		if settleSt != nil {
			payload["settle"] = settleSt
		}
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintln(out, "Swiped")
			}
		})

	case "drag":
		var udid string
		ms := 400
		var settle settleSpec
		var useOCR, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--ms":
				if i+1 < len(rest) {
					i++
					ms, _ = strconv.Atoi(rest[i])
				}
			case "--ocr":
				useOCR = true
			case "--no-observe":
				noObserve = true
			default:
				if sp, ok, perr := parseSettleSpec(rest, &i); ok {
					if perr != nil {
						return fail(perr)
					}
					settle = sp
					continue
				}
				pos = append(pos, rest[i])
			}
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if anyDev.Physical {
			return s.runPhysicalSwipe(ctx, anyDev.PhysDev, pos, ms, useOCR, noObserve, settle, emit, fail, out)
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		if len(pos) < 4 {
			return fail(errors.New("usage: posse ios drag <x1 y1 x2 y2> [--ms 400] [-u UDID]"))
		}
		x1, e1 := strconv.Atoi(pos[0])
		y1, e2 := strconv.Atoi(pos[1])
		x2, e3 := strconv.Atoi(pos[2])
		y2, e4 := strconv.Atoi(pos[3])
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
			return fail(errors.New("usage: posse ios drag <x1 y1 x2 y2> [--ms 400] [-u UDID]"))
		}
		baselineSig := s.baselineObservationSignature(anyDev.UDID)
		if err := s.withIOSSession(ctx, tc, anyDev.UDID, func(sess *iossim.Session, w, h int) error {
			s.notifyIOSSwipeCursor(anyDev.UDID, x1, y1, x2, y2, w, h, ms)
			return performIOSSwipe(ctx, sess, x1, y1, x2, y2, w, h, ms)
		}); err != nil {
			return fail(err)
		}
		obs, settleSt := postObserve(anyDev.UDID, baselineSig, useOCR, noObserve, settle)
		payload := map[string]any{"dragged": true, "observation": obs}
		if settleSt != nil {
			payload["settle"] = settleSt
		}
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintln(out, "Dragged")
			}
		})

	case "pinch":
		var udid string
		ms := 300
		var settle settleSpec
		var useOCR, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--ms":
				if i+1 < len(rest) {
					i++
					ms, _ = strconv.Atoi(rest[i])
				}
			case "--ocr":
				useOCR = true
			case "--no-observe":
				noObserve = true
			default:
				if sp, ok, perr := parseSettleSpec(rest, &i); ok {
					if perr != nil {
						return fail(perr)
					}
					settle = sp
					continue
				}
				pos = append(pos, rest[i])
			}
		}
		if len(pos) < 1 {
			return fail(errors.New("usage: posse ios pinch <scale> [cx cy] [--ms 300] [-u UDID]"))
		}
		scale, serr := strconv.ParseFloat(pos[0], 64)
		if serr != nil || scale <= 0 {
			return fail(errors.New("scale must be a positive number (e.g. 1.8 or 0.5)"))
		}
		physDev, err := s.resolvePhysicalIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		sess, err := s.ensurePhysicalRunner(ctx, physDev)
		if err != nil {
			return fail(err)
		}
		w, h := s.physicalFrameDimensions(physDev.UDID, sess)
		cx, cy := w/2, h/2
		if len(pos) >= 3 {
			if x, e1 := strconv.Atoi(pos[1]); e1 == nil {
				cx = x
			}
			if y, e2 := strconv.Atoi(pos[2]); e2 == nil {
				cy = y
			}
		}
		baselineSig := s.baselineObservationSignature(physDev.UDID)
		lcx, lcy := physPixelToLogical(image.Pt(cx, cy), w, h, sess)
		if err := sess.Client.Pinch(ctx, lcx, lcy, scale, ms); err != nil {
			return fail(wrapPhysicalWriteErr(ctx, err))
		}
		obs, settleSt := s.postObservePhysical(ctx, physDev, baselineSig, useOCR, noObserve, false, settle)
		payload := map[string]any{"pinched": true, "scale": scale, "observation": obs}
		if settleSt != nil {
			payload["settle"] = settleSt
		}
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Pinched scale=%.2f\n", scale)
			}
		})

	case "alert":
		var udid, label string
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--label":
				if i+1 < len(rest) {
					i++
					label = rest[i]
				}
			default:
				pos = append(pos, rest[i])
			}
		}
		act := "buttons"
		if len(pos) > 0 {
			act = pos[0]
		}
		if label == "" && len(pos) > 1 {
			label = strings.Join(pos[1:], " ")
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if !anyDev.Physical {
			if !requireSimToolchain() {
				return fail(tcErr)
			}
			var res iossim.AlertResult
			if err := s.withIOSSession(ctx, tc, anyDev.UDID, func(sess *iossim.Session, _, _ int) error {
				var aerr error
				res, aerr = sess.SimAlert(ctx, act, label)
				return aerr
			}); err != nil {
				return fail(err)
			}
			return emit(res, func() {
				if !res.Present {
					fmt.Fprintln(out, "No active alert")
					return
				}
				if res.Tapped != "" {
					fmt.Fprintf(out, "Tapped alert button %q\n", res.Tapped)
					return
				}
				fmt.Fprintf(out, "Alert %q buttons: %s\n", res.Title, strings.Join(res.Buttons, ", "))
			})
		}
		sess, err := s.ensurePhysicalRunner(ctx, anyDev.PhysDev)
		if err != nil {
			return fail(err)
		}
		res, err := sess.Client.Alert(ctx, act, label)
		if err != nil {
			return fail(wrapPhysicalWriteErr(ctx, err))
		}
		return emit(res, func() {
			if !res.Present {
				fmt.Fprintln(out, "No active alert")
				return
			}
			if res.Tapped != "" {
				fmt.Fprintf(out, "Tapped alert button %q\n", res.Tapped)
				return
			}
			fmt.Fprintf(out, "Alert %q buttons: %s\n", res.Title, strings.Join(res.Buttons, ", "))
		})

	case "perform":
		var udid string
		var valPtr *float64
		var settle settleSpec
		var useOCR, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 >= len(rest) {
					return fail(errors.New("--udid requires a value"))
				}
				i++
				udid = rest[i]
			case "--value":
				if i+1 >= len(rest) {
					return fail(errors.New("--value requires a numeric value in 0..1"))
				}
				i++
				v, verr := strconv.ParseFloat(rest[i], 64)
				if verr != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					return fail(fmt.Errorf("invalid --value %q (expected finite number in 0..1)", rest[i]))
				}
				valPtr = &v
			case "--ocr":
				useOCR = true
			case "--no-observe":
				noObserve = true
			default:
				if sp, ok, perr := parseSettleSpec(rest, &i); ok {
					if perr != nil {
						return fail(perr)
					}
					settle = sp
					continue
				}
				pos = append(pos, rest[i])
			}
		}
		if len(pos) < 2 {
			return fail(errors.New("usage: posse ios perform <toggle|adjust> <eN | x y> [--value 0..1] [-u UDID]"))
		}
		act := strings.ToLower(strings.TrimSpace(pos[0]))
		if act != "toggle" && act != "adjust" {
			return fail(fmt.Errorf("invalid perform action %q (use toggle|adjust)", pos[0]))
		}
		if act == "adjust" && valPtr == nil {
			return fail(errors.New("value (0..1) is required for adjust (pass --value 0..1)"))
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		var targetRect *deviceui.Rect
		if isIOSElementRef(pos[1]) {
			if node, _, rerr := s.snapshotStore(anyDev.UDID).ResolveRef(pos[1], 0); rerr == nil && node.Bounds.Valid() {
				r := node.Bounds
				targetRect = &r
			}
		}
		pt, rw, rh, _, err := s.resolveIOSPoint(anyDev.UDID, pos[1:])
		if err != nil {
			return fail(err)
		}
		baselineSig := s.baselineObservationSignature(anyDev.UDID)
		if !anyDev.Physical {
			if !requireSimToolchain() {
				return fail(tcErr)
			}
			var method string
			var appliedVal float64
			startNs := time.Now().UnixNano()
			if err := s.withIOSSession(ctx, tc, anyDev.UDID, func(sess *iossim.Session, w, h int) error {
				if rw > 0 && rh > 0 {
					w, h = rw, rh
				}
				s.notifyIOSPointCursor(anyDev.UDID, "tap", pt.X, pt.Y, w, h, 0)
				var perr error
				method, appliedVal, perr = sess.SimPerform(ctx, act, pt.X, pt.Y, w, h, targetRect, valPtr)
				return perr
			}); err != nil {
				return fail(err)
			}
			s.recordActionMarker(anyDev.UDID, "perform", fmt.Sprintf("%s:%s", act, method), "iossim", startNs, time.Now().UnixNano())
			obs, settleSt := postObserve(anyDev.UDID, baselineSig, useOCR, noObserve, settle)
			payload := map[string]any{"performed": act, "method": method, "x": pt.X, "y": pt.Y, "observation": obs}
			if act == "adjust" {
				payload["value"] = appliedVal
			}
			if settleSt != nil {
				payload["settle"] = settleSt
			}
			return emit(payload, func() {
				if f, ok := obs.(deviceui.FilteredObservation); ok {
					fmt.Fprint(out, deviceui.FormatText(f))
				} else {
					fmt.Fprintf(out, "Performed %s (%s) at %d,%d\n", act, method, pt.X, pt.Y)
				}
			})
		}
		sess, err := s.ensurePhysicalRunner(ctx, anyDev.PhysDev)
		if err != nil {
			return fail(err)
		}
		if rw <= 0 || rh <= 0 {
			rw, rh = s.physicalFrameDimensions(anyDev.PhysDev.UDID, sess)
		}
		lx, ly := physPixelToLogical(pt, rw, rh, sess)
		if err := sess.Client.Perform(ctx, lx, ly, act, valPtr, ""); err != nil {
			return fail(wrapPhysicalWriteErr(ctx, err))
		}
		obs, settleSt := s.postObservePhysical(ctx, anyDev.PhysDev, baselineSig, useOCR, noObserve, false, settle)
		payload := map[string]any{"performed": act, "x": pt.X, "y": pt.Y, "observation": obs}
		if act == "adjust" && valPtr != nil {
			payload["value"] = max(0.0, min(1.0, *valPtr))
		}
		if settleSt != nil {
			payload["settle"] = settleSt
		}
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Performed %s at %d,%d\n", act, pt.X, pt.Y)
			}
		})

	case "fill":
		var udid, whereSpec string
		var settle settleSpec
		var selOpts iosActionSelectOpts
		var clearFirst, pressEnter, useOCR, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--where":
				if i+1 < len(rest) {
					i++
					whereSpec = rest[i]
				}
			case "--label":
				if i+1 < len(rest) {
					i++
					selOpts.Condition.Label = rest[i]
				}
			case "--id":
				if i+1 < len(rest) {
					i++
					selOpts.Condition.ID = rest[i]
				}
			case "--type":
				if i+1 < len(rest) {
					i++
					selOpts.Condition.Type = rest[i]
				}
			case "--trait":
				if i+1 < len(rest) {
					i++
					selOpts.Condition.Trait = rest[i]
				}
			case "--index":
				if i+1 < len(rest) {
					i++
					selOpts.Index, _ = strconv.Atoi(rest[i])
					selOpts.HasIndex = true
				}
			case "--strict":
				selOpts.Strict = true
			case "--allow-disabled":
				selOpts.AllowDisabled = true
			case "--if-tag":
				if i+1 < len(rest) {
					i++
					selOpts.IfTag = rest[i]
				}
			case "--no-verify":
				selOpts.NoVerify = true
			case "--timeout":
				if i+1 < len(rest) {
					i++
					if d, err := time.ParseDuration(rest[i]); err == nil && d > 0 {
						selOpts.Timeout = d
					}
				}
			case "--clear":
				clearFirst = true
			case "--enter":
				pressEnter = true
			case "--ocr":
				useOCR = true
			case "--no-observe":
				noObserve = true
			default:
				if sp, ok, perr := parseSettleSpec(rest, &i); ok {
					if perr != nil {
						return fail(perr)
					}
					settle = sp
					continue
				}
				pos = append(pos, rest[i])
			}
		}
		if whereSpec != "" {
			parsed, err := parseIOSWaitCondition(whereSpec)
			if err != nil {
				return fail(err)
			}
			if selOpts.Condition.Text == "" {
				selOpts.Condition.Text = parsed.Text
			}
			if selOpts.Condition.Label == "" {
				selOpts.Condition.Label = parsed.Label
			}
			if selOpts.Condition.ID == "" {
				selOpts.Condition.ID = parsed.ID
			}
			if selOpts.Condition.Type == "" {
				selOpts.Condition.Type = parsed.Type
			}
			if selOpts.Condition.Trait == "" {
				selOpts.Condition.Trait = parsed.Trait
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse ios fill [eN | x y | --id/--label/--type/--where] <text> [--clear] [--enter]"))
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if anyDev.Physical {
			return s.runPhysicalFill(ctx, anyDev.PhysDev, pos, selOpts, clearFirst, pressEnter, useOCR, noObserve, settle, emit, fail, out)
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		dev := anyDev.SimDev
		simObsOnly := func() (*deviceui.Observation, error) {
			_, obs, oerr := s.observeIOS(ctx, tc, dev.UDID, useOCR, deviceui.FilterOptions{})
			return obs, oerr
		}
		baselineSig := s.baselineObservationSignature(dev.UDID)
		var target *image.Point
		var rw, rh int
		var text string
		var targetIsPassword, targetByCoord bool
		var selRes *deviceui.SelectResult
		switch {
		case hasIOSCondition(selOpts.Condition):
			sr, obs, err := s.resolveIOSSelectorOpts(ctx, simObsOnly, deviceui.SelectOptions{
				Condition:     selOpts.Condition,
				Strict:        selOpts.Strict,
				Index:         selOpts.Index,
				HasIndex:      selOpts.HasIndex,
				AllowDisabled: selOpts.AllowDisabled,
				IfTag:         selOpts.IfTag,
			}, selOpts.Timeout)
			if err != nil {
				return fail(err)
			}
			selRes = &sr
			if sr.Node.HasTrait("password") {
				targetIsPassword = true
			}
			pt := sr.Node.Bounds.Center()
			target = &pt
			if obs != nil {
				rw, rh = obs.Width, obs.Height
			}
			text = strings.Join(pos, " ")
		case len(pos) >= 2 && isIOSElementRef(pos[0]):
			node, pt, w, h, err := s.verifyIOSRefAndTag(ctx, dev.UDID, pos[0], selOpts.IfTag, selOpts.NoVerify, simObsOnly)
			if err != nil {
				return fail(err)
			}
			if node.HasTrait("password") {
				targetIsPassword = true
			}
			target = &pt
			rw, rh = w, h
			text = strings.Join(pos[1:], " ")
		case len(pos) >= 3:
			if selOpts.IfTag != "" {
				curObs, oerr := simObsOnly()
				if oerr != nil {
					return fail(oerr)
				}
				if err := deviceui.ValidateIfTag(curObs, selOpts.IfTag); err != nil {
					return fail(err)
				}
			}
			if x, err1 := strconv.Atoi(pos[0]); err1 == nil {
				if y, err2 := strconv.Atoi(pos[1]); err2 == nil {
					pt := image.Pt(x, y)
					target = &pt
					targetByCoord = true
					text = strings.Join(pos[2:], " ")
					break
				}
			}
			text = strings.Join(pos, " ")
		default:
			if selOpts.IfTag != "" {
				curObs, oerr := simObsOnly()
				if oerr != nil {
					return fail(oerr)
				}
				if err := deviceui.ValidateIfTag(curObs, selOpts.IfTag); err != nil {
					return fail(err)
				}
			}
			text = strings.Join(pos, " ")
		}
		if !targetIsPassword && target == nil {
			focusedPW, ferr := s.checkSimulatorFocusedPasswordForFill(ctx, tc, dev.UDID)
			if ferr != nil {
				return fail(ferr)
			}
			if focusedPW {
				targetIsPassword = true
			}
		}
		if err := s.withIOSSession(ctx, tc, dev.UDID, func(sess *iossim.Session, w, h int) error {
			if rw > 0 && rh > 0 {
				w, h = rw, rh
			}
			if target != nil {
				s.notifyIOSPointCursor(dev.UDID, "tap", target.X, target.Y, w, h, 0)
			}
			filledPW, ferr := performIOSFillVerified(ctx, sess, simFillOptions{
				Target:        target,
				Width:         w,
				Height:        h,
				Text:          text,
				ClearFirst:    clearFirst,
				PressEnter:    pressEnter,
				IsPassword:    targetIsPassword,
				TargetByCoord: targetByCoord,
				OnPasteboardWrite: func(txt string) {
					s.markSimPasteboardEcho(dev.UDID, txt)
				},
			})
			if filledPW {
				targetIsPassword = true
			}
			return ferr
		}); err != nil {
			return fail(err)
		}
		obs, settleSt := postObserveSafe(dev.UDID, baselineSig, useOCR, noObserve, targetIsPassword, settle)
		payload := map[string]any{"filled": true, "observation": obs}
		attachIOSSelectMeta(payload, selRes)
		if settleSt != nil {
			payload["settle"] = settleSt
		}
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintln(out, "Filled text")
			}
		})

	case "key":
		var udid string
		var settle settleSpec
		var useOCR, noObserve bool
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--ocr":
				useOCR = true
			case "--no-observe":
				noObserve = true
			default:
				if sp, ok, perr := parseSettleSpec(rest, &i); ok {
					if perr != nil {
						return fail(perr)
					}
					settle = sp
					continue
				}
				pos = append(pos, rest[i])
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse ios key <home|recent|lock|enter|escape|backspace|tab|space|up|down|left|right>"))
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if anyDev.Physical {
			return s.runPhysicalKey(ctx, anyDev.PhysDev, pos[0], useOCR, noObserve, settle, emit, fail, out)
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		dev := anyDev.SimDev
		baselineSig := s.baselineObservationSignature(dev.UDID)
		startNs := time.Now().UnixNano()
		if err := s.withIOSSession(ctx, tc, dev.UDID, func(sess *iossim.Session, _, _ int) error {
			return performIOSKey(ctx, sess, pos[0])
		}); err != nil {
			return fail(err)
		}
		s.recordActionMarker(dev.UDID, "key", pos[0], "iossim", startNs, time.Now().UnixNano())
		obs, settleSt := postObserve(dev.UDID, baselineSig, useOCR, noObserve, settle)
		payload := map[string]any{"key": pos[0], "observation": obs}
		if settleSt != nil {
			payload["settle"] = settleSt
		}
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Sent key %s\n", pos[0])
			}
		})

	case "wait":
		var udid, presentSpec, absentSpec, absentAfterSpec string
		var useOCR bool
		timeout := 10 * time.Second
		poll := 300 * time.Millisecond
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--ocr":
				useOCR = true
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
			case "--absent-after-present":
				if i+1 < len(rest) {
					i++
					absentAfterSpec = rest[i]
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
		specCount := 0
		if presentSpec != "" {
			specCount++
		}
		if absentSpec != "" {
			specCount++
		}
		if absentAfterSpec != "" {
			specCount++
		}
		if specCount != 1 {
			return fail(errors.New("specify exactly one of --present, --absent, or --absent-after-present"))
		}
		mode := "present"
		spec := presentSpec
		if absentSpec != "" {
			mode = "absent"
			spec = absentSpec
		} else if absentAfterSpec != "" {
			mode = "absent_after_present"
			spec = absentAfterSpec
		}
		cond, err := parseIOSWaitCondition(spec)
		if err != nil {
			return fail(err)
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if anyDev.Physical {
			return s.runPhysicalWait(ctx, anyDev.PhysDev, mode, cond, useOCR, timeout, poll, emit, fail, out)
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		dev := anyDev.SimDev
		deadline := time.Now().Add(timeout)
		seenPresent := false
		for {
			filtered, obs, err := s.observeIOS(ctx, tc, dev.UDID, useOCR, deviceui.FilterOptions{})
			if err == nil && obs != nil {
				switch mode {
				case "present":
					if deviceui.CheckPresent(obs, []deviceui.Condition{cond}) {
						return emit(map[string]any{"matched": true, "observation": filtered}, func() {
							fmt.Fprint(out, deviceui.FormatText(filtered))
						})
					}
				case "absent":
					if abs, ok := deviceui.CheckAbsent(obs, []deviceui.Condition{cond}); abs && ok {
						return emit(map[string]any{"matched": true, "observation": filtered}, func() {
							fmt.Fprint(out, deviceui.FormatText(filtered))
						})
					}
				case "absent_after_present":
					if !seenPresent {
						if deviceui.CheckPresent(obs, []deviceui.Condition{cond}) {
							seenPresent = true
						}
					} else if abs, ok := deviceui.CheckAbsent(obs, []deviceui.Condition{cond}); abs && ok {
						return emit(map[string]any{"matched": true, "seenPresent": true, "observation": filtered}, func() {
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
		var udid, rawJSON string
		var useOCR, noObserve bool
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "--ocr":
				useOCR = true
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
		var steps []iosBatchStep
		if err := json.Unmarshal([]byte(rawJSON), &steps); err != nil || len(steps) == 0 {
			return fail(errors.New("provide a non-empty JSON array of steps via stdin or argument"))
		}
		anyDev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if anyDev.Physical {
			return s.runPhysicalBatch(ctx, anyDev.PhysDev, steps, useOCR, noObserve, emit, fail, out)
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		dev := anyDev.SimDev
		activeBaseSig := s.baselineObservationSignature(dev.UDID)
		postBaseSig := activeBaseSig
		lastStepSettled := false
		anyPasswordFilled := false
		stepResults := make([]deviceui.BatchStepResult, 0, len(steps))
		wroteAny := false
		makeBatchErr := func(idx int, act, code, phase, stepEffect string, err error) error {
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
			var origAE *deviceui.ActionError
			if errors.As(err, &origAE) {
				if origAE.Reason != "" {
					ae.Reason = origAE.Reason
				}
				ae.Retryable = origAE.Retryable
			}
			ae.Message = msg
			ae.WithBatchProgress(stepResults, completed, idx)
			return ae
		}
		buildStepCond := func(st iosBatchStep, includeText bool) (deviceui.Condition, error) {
			var c deviceui.Condition
			if st.Where != "" {
				parsed, err := parseIOSWaitCondition(st.Where)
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
		simBatchObs := func() (*deviceui.Observation, error) {
			_, obs, oerr := s.observeIOSWithPrivacy(ctx, tc, dev.UDID, useOCR && !anyPasswordFilled, anyPasswordFilled, deviceui.FilterOptions{})
			return obs, oerr
		}
		if err := s.withIOSSession(ctx, tc, dev.UDID, func(sess *iossim.Session, w, h int) error {
			for idx, st := range steps {
				act := strings.ToLower(st.Action)
				if err := ctx.Err(); err != nil {
					return makeBatchErr(idx, act, deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseExecute, deviceui.EffectNone, err)
				}
				stepBaseSig := activeBaseSig
				lastStepSettled = false
				stepEffect := deviceui.EffectNone
				switch act {
				case "tap":
					var pt image.Point
					tw, th := w, h
					cond, cerr := buildStepCond(st, true)
					if cerr != nil {
						return makeBatchErr(idx, "tap", deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, cerr)
					}
					if hasIOSCondition(cond) {
						sr, obs, err := s.resolveIOSSelectorOpts(ctx, simBatchObs, deviceui.SelectOptions{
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
							return makeBatchErr(idx, "tap", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
						}
						pt = sr.Node.Bounds.Center()
						if obs != nil && obs.Width > 0 && obs.Height > 0 {
							tw, th = obs.Width, obs.Height
						}
					} else if st.Ref != "" {
						_, vpt, vw, vh, err := s.verifyIOSRefAndTag(ctx, dev.UDID, st.Ref, st.IfTag, st.NoVerify, simBatchObs)
						if err != nil {
							code := deviceui.ErrCodeElementNotFound
							var ae *deviceui.ActionError
							if errors.As(err, &ae) && ae.Code != "" {
								code = ae.Code
							}
							return makeBatchErr(idx, "tap", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
						}
						pt = vpt
						if vw > 0 && vh > 0 {
							tw, th = vw, vh
						}
					} else {
						pt = image.Pt(st.X, st.Y)
					}
					kind, durMs := "tap", 0
					if st.Long {
						kind, durMs = "press", 650
					} else if st.Double {
						kind = "double_tap"
					}
					s.notifyIOSPointCursor(dev.UDID, kind, pt.X, pt.Y, tw, th, durMs)
					if err := performIOSTap(ctx, sess, pt, tw, th, st.Long, st.Double); err != nil {
						return makeBatchErr(idx, "tap", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
					}
					wroteAny = true
					stepEffect = deviceui.EffectApplied
				case "swipe":
					x1, y1, x2, y2 := st.X1, st.Y1, st.X2, st.Y2
					if st.Direction != "" {
						var ok bool
						x1, y1, x2, y2, ok = iosSwipeCoords(st.Direction, w, h)
						if !ok {
							return makeBatchErr(idx, "swipe", deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, fmt.Errorf("unknown direction %q", st.Direction))
						}
					}
					s.notifyIOSSwipeCursor(dev.UDID, x1, y1, x2, y2, w, h, st.Duration)
					if err := performIOSSwipe(ctx, sess, x1, y1, x2, y2, w, h, st.Duration); err != nil {
						return makeBatchErr(idx, "swipe", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
					}
					wroteAny = true
					stepEffect = deviceui.EffectApplied
				case "fill":
					var target *image.Point
					tw, th := w, h
					stepPassword := false
					stepByCoord := false
					cond, cerr := buildStepCond(st, false)
					if cerr != nil {
						return makeBatchErr(idx, "fill", deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, cerr)
					}
					if hasIOSCondition(cond) {
						sr, obs, err := s.resolveIOSSelectorOpts(ctx, simBatchObs, deviceui.SelectOptions{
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
							return makeBatchErr(idx, "fill", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
						}
						if sr.Node.HasTrait("password") {
							anyPasswordFilled = true
							stepPassword = true
						}
						pt := sr.Node.Bounds.Center()
						target = &pt
						if obs != nil && obs.Width > 0 && obs.Height > 0 {
							tw, th = obs.Width, obs.Height
						}
					} else if st.Ref != "" {
						node, vpt, vw, vh, err := s.verifyIOSRefAndTag(ctx, dev.UDID, st.Ref, st.IfTag, st.NoVerify, simBatchObs)
						if err != nil {
							code := deviceui.ErrCodeElementNotFound
							var ae *deviceui.ActionError
							if errors.As(err, &ae) && ae.Code != "" {
								code = ae.Code
							}
							return makeBatchErr(idx, "fill", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
						}
						if node.HasTrait("password") {
							anyPasswordFilled = true
							stepPassword = true
						}
						target = &vpt
						if vw > 0 && vh > 0 {
							tw, th = vw, vh
						}
					} else {
						if st.X > 0 || st.Y > 0 {
							pt := image.Pt(st.X, st.Y)
							target = &pt
							stepByCoord = true
						}
						if target == nil && !stepPassword {
							focusedPW, ferr := s.checkSimulatorFocusedPasswordForFill(ctx, tc, dev.UDID)
							if ferr != nil {
								code := deviceui.ErrCodeUnsupportedOperation
								var origAE *deviceui.ActionError
								if errors.As(ferr, &origAE) && origAE.Code != "" {
									code = origAE.Code
								}
								return makeBatchErr(idx, "fill", code, deviceui.PhasePreflight, deviceui.EffectNone, ferr)
							}
							if focusedPW {
								anyPasswordFilled = true
								stepPassword = true
							}
						}
					}
					if target != nil {
						s.notifyIOSPointCursor(dev.UDID, "tap", target.X, target.Y, tw, th, 0)
					}
					filledPW, ferr := performIOSFillVerified(ctx, sess, simFillOptions{
						Target:        target,
						Width:         tw,
						Height:        th,
						Text:          st.Text,
						ClearFirst:    st.Clear,
						PressEnter:    st.Enter,
						IsPassword:    stepPassword,
						TargetByCoord: stepByCoord,
						OnPasteboardWrite: func(txt string) {
							s.markSimPasteboardEcho(dev.UDID, txt)
						},
					})
					if filledPW {
						anyPasswordFilled = true
					}
					if ferr != nil {
						code, phase, effect := deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown
						var origAE *deviceui.ActionError
						if errors.As(ferr, &origAE) {
							if origAE.Code != "" {
								code = origAE.Code
							}
							if origAE.Phase != "" {
								phase = origAE.Phase
							}
							if origAE.Effect != "" {
								effect = origAE.Effect
							}
						}
						return makeBatchErr(idx, "fill", code, phase, effect, ferr)
					}
					wroteAny = true
					stepEffect = deviceui.EffectApplied
				case "key":
					if err := performIOSKey(ctx, sess, st.Key); err != nil {
						return makeBatchErr(idx, "key", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
					}
					wroteAny = true
					stepEffect = deviceui.EffectApplied
				case "sleep":
					d := time.Duration(st.SleepMs) * time.Millisecond
					if d > 0 {
						if err := sleepCtx(ctx, min(d, 10*time.Second)); err != nil {
							return makeBatchErr(idx, "sleep", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseExecute, deviceui.EffectNone, err)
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
					cond, err := parseIOSWaitCondition(spec)
					if err != nil {
						return makeBatchErr(idx, "wait", deviceui.ErrCodeExecutionFailed, deviceui.PhasePreflight, deviceui.EffectNone, err)
					}
					deadline := time.Now().Add(timeout)
					for {
						if err := ctx.Err(); err != nil {
							return makeBatchErr(idx, "wait", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectNone, err)
						}
						_, obs, err := s.observeIOSWithPrivacy(ctx, tc, dev.UDID, useOCR && !anyPasswordFilled, anyPasswordFilled, deviceui.FilterOptions{})
						if err != nil && ctx.Err() != nil {
							return makeBatchErr(idx, "wait", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectNone, ctx.Err())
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
							return makeBatchErr(idx, "wait", deviceui.ErrCodeExpectationTimeout, deviceui.PhaseObserve, deviceui.EffectNone, fmt.Errorf("timed out waiting for %q", spec))
						}
						if err := sleepCtx(ctx, 300*time.Millisecond); err != nil {
							return makeBatchErr(idx, "wait", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectNone, err)
						}
					}
				case "scroll_to", "scroll-to":
					q := strings.TrimSpace(st.Query)
					if q == "" {
						q = strings.TrimSpace(st.Text)
					}
					if q == "" {
						q = strings.TrimSpace(st.Present)
					}
					if q == "" {
						return makeBatchErr(idx, "scroll_to", deviceui.ErrCodeExecutionFailed, deviceui.PhasePreflight, deviceui.EffectNone, errors.New("query/text/present is required"))
					}
					dir, derr := normalizeScrollToDirection(st.Direction)
					if derr != nil {
						return makeBatchErr(idx, "scroll_to", deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, derr)
					}
					maxS := st.MaxScrolls
					if maxS <= 0 {
						maxS = defaultScrollToMaxScrolls
					}
					sopts := scrollToOptions{
						UDID:       dev.UDID,
						Query:      q,
						Direction:  dir,
						MaxScrolls: min(maxS, maxScrollToMaxScrolls),
						Tap:        st.Tap,
						UseOCR:     useOCR && !anyPasswordFilled,
						SkipOCR:    anyPasswordFilled,
						NoObserve:  true,
					}
					if looksLikeConditionSpec(q) {
						cond, cerr := parseIOSWaitCondition(q)
						if cerr != nil {
							return makeBatchErr(idx, "scroll_to", deviceui.ErrCodeExecutionFailed, deviceui.PhasePreflight, deviceui.EffectNone, cerr)
						}
						sopts.Condition = &cond
					}
					wroteAny = true
					sres, serr := s.executeScrollToSimulator(ctx, tc, dev.UDID, sopts, sess)
					if serr != nil {
						return makeBatchErr(idx, "scroll_to", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, serr)
					}
					stepEffect = deviceui.EffectApplied
					if sopts.Tap {
						activeBaseSig = sres.PreTapSig
						postBaseSig = sres.PreTapSig
					} else {
						activeBaseSig = s.baselineObservationSignature(dev.UDID)
						postBaseSig = activeBaseSig
					}
				default:
					return makeBatchErr(idx, act, deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, fmt.Errorf("unknown action %q", st.Action))
				}
				stepResults = append(stepResults, deviceui.BatchStepResult{
					Index:  idx,
					Action: act,
					OK:     true,
					Effect: stepEffect,
				})
				// 未刷新 snapshotStore 的写操作会令后续步骤基线失效，但保留本步写前 stepBaseSig 给末尾 postObserve 使用。
				switch act {
				case "wait":
					activeBaseSig = s.baselineObservationSignature(dev.UDID)
					postBaseSig = activeBaseSig
				case "tap", "swipe", "fill", "key":
					postBaseSig = stepBaseSig
					activeBaseSig = ""
				}
				if strings.EqualFold(strings.TrimSpace(st.Settle), "auto") {
					_, _ = s.autoSettleSimulator(ctx, tc, dev.UDID, stepBaseSig, false, true, settleSpec{})
					activeBaseSig = s.baselineObservationSignature(dev.UDID)
					postBaseSig = activeBaseSig
					lastStepSettled = true
				} else if st.SettleMs > 0 {
					settleDur := time.Duration(min(st.SettleMs, 5000)) * time.Millisecond
					if err := sleepCtx(ctx, settleDur); err != nil {
						ae := deviceui.WrapActionError(deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectUnknown, err)
						c := len(stepResults)
						ae.Steps = stepResults
						ae.CompletedSteps = &c
						return ae
					}
				}
			}
			return nil
		}); err != nil {
			return fail(err)
		}
		if err := ctx.Err(); err != nil {
			ae := deviceui.WrapActionError(deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectUnknown, err)
			c := len(stepResults)
			ae.Steps = stepResults
			ae.CompletedSteps = &c
			return fail(ae)
		}
		finalSpec := settleSpec{}
		if lastStepSettled {
			finalSpec = settleSpec{Set: true, Duration: 0}
		}
		obs, settleSt := postObserveSafe(dev.UDID, postBaseSig, useOCR, noObserve, anyPasswordFilled, finalSpec)
		payload := map[string]any{
			"steps":          stepResults,
			"completedSteps": len(stepResults),
			"observation":    obs,
		}
		if settleSt != nil {
			payload["settle"] = settleSt
		}
		return emit(payload, func() {
			if f, ok := obs.(deviceui.FilteredObservation); ok {
				fmt.Fprint(out, deviceui.FormatText(f))
			} else {
				fmt.Fprintf(out, "Executed %d step(s)\n", len(steps))
			}
		})

	case "sim":
		var udid string
		var pos []string
		for i := 0; i < len(rest); i++ {
			if (rest[i] == "-u" || rest[i] == "--udid") && i+1 < len(rest) {
				i++
				udid = rest[i]
				continue
			}
			pos = append(pos, rest[i])
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse ios sim <rotate|pose|shake|biometrics|appearance|location|privacy|status-bar|cert|addmedia|container> [args...] [-u UDID]"))
		}
		dev, err := resolveBootedSimulator(ctx, tc, udid)
		if err != nil {
			return fail(err)
		}
		switch pos[0] {
		case "rotate":
			dir := "right"
			if len(pos) > 1 {
				dir = pos[1]
			}
			if surf := s.findSurfaceByUDID(dev.UDID); surf != nil && surf.sess != nil {
				if surf.sess.FoldState().Foldable {
					if _, err := surf.sess.RotateFoldable(ctx, dir); err != nil {
						return fail(err)
					}
					time.Sleep(320 * time.Millisecond)
				} else if err := tc.Rotate(ctx, dev.UDID, dir); err != nil {
					return fail(err)
				}
				s.hidPool.InvalidateDisplay(dev.UDID)
				surf.sess.RefreshDisplays()
				s.pushFoldState(surf, surf.sess.FoldState())
			} else {
				displays, _ := tc.ListDisplays(ctx, dev.UDID)
				if iossim.IsFoldableDisplays(displays) {
					if _, _, err := iossim.RotateFoldableHeadless(ctx, tc, dev.UDID, s.hidPool, dir); err != nil {
						return fail(err)
					}
				} else if err := tc.Rotate(ctx, dev.UDID, dir); err != nil {
					return fail(err)
				}
				s.hidPool.InvalidateDisplay(dev.UDID)
			}
		case "pose":
			if len(pos) == 1 {
				displays, derr := tc.ListDisplays(ctx, dev.UDID)
				if derr != nil {
					return fail(derr)
				}
				act, _ := iossim.ActiveDisplay(displays)
				var fs iossim.FoldState
				if surf := s.findSurfaceByUDID(dev.UDID); surf != nil && surf.sess != nil {
					fs = surf.sess.FoldState()
				} else {
					fs = iossim.ComputeFoldState(displays, act, 0, false)
				}
				return emit(map[string]any{
					"udid":    dev.UDID,
					"fold":    fs,
					"display": act,
				}, func() {
					if !fs.Foldable {
						fmt.Fprintf(out, "not foldable (display=%s %dx%d)\n", act.Name, act.Width, act.Height)
						return
					}
					fmt.Fprintf(out, "pose=%s angle=%.0f axis=%s display=%s (%dx%d)\n", fs.Pose, fs.Angle, fs.Axis, act.Name, act.Width, act.Height)
				})
			}
			var deg float64
			if pos[1] == "angle" {
				if len(pos) < 3 {
					return fail(errors.New("usage: posse ios sim pose <closed|half|open|angle N> [-u UDID]"))
				}
				v, perr := strconv.ParseFloat(pos[2], 64)
				if perr != nil {
					return fail(fmt.Errorf("invalid hinge angle %q: %w", pos[2], perr))
				}
				deg = iossim.ClampHingeAngle(v)
			} else if a, okPose := iossim.AngleForFoldPose(pos[1]); okPose {
				deg = a
			} else if v, perr := strconv.ParseFloat(pos[1], 64); perr == nil {
				deg = iossim.ClampHingeAngle(v)
			} else {
				return fail(errors.New("usage: posse ios sim pose <closed|half|open|angle N> [-u UDID]"))
			}

			var fs iossim.FoldState
			var act iossim.DisplayInfo
			if surf := s.findSurfaceByUDID(dev.UDID); surf != nil && surf.sess != nil {
				var serr error
				fs, serr = surf.sess.SetHingeAngle(ctx, deg)
				if serr != nil {
					return fail(serr)
				}
				s.pushFoldState(surf, fs)
				time.Sleep(650 * time.Millisecond)
				surf.sess.RefreshDisplays()
				act = surf.sess.ActiveDisplayInfo()
				fs = surf.sess.FoldState()
				s.pushFoldState(surf, fs)
			} else {
				var herr error
				fs, act, herr = iossim.SetHingeAngleHeadless(ctx, tc, dev.UDID, s.hidPool, deg)
				if herr != nil {
					return fail(herr)
				}
			}
			return emit(map[string]any{
				"udid":    dev.UDID,
				"fold":    fs,
				"display": act,
			}, func() {
				fmt.Fprintf(out, "pose=%s angle=%.0f axis=%s display=%s (%dx%d)\n", fs.Pose, fs.Angle, fs.Axis, act.Name, act.Width, act.Height)
			})
		case "shake":
			if err := tc.Shake(ctx, dev.UDID); err != nil {
				return fail(err)
			}
		case "biometrics":
			if len(pos) > 1 && (pos[1] == "enroll" || pos[1] == "unenroll") {
				if err := tc.BiometricsEnroll(ctx, dev.UDID, pos[1] == "enroll"); err != nil {
					return fail(err)
				}
			} else {
				match := len(pos) < 2 || pos[1] != "fail"
				if err := tc.Biometrics(ctx, dev.UDID, match); err != nil {
					return fail(err)
				}
			}
		case "appearance":
			if len(pos) < 2 {
				return fail(errors.New("usage: posse ios sim appearance <light|dark>"))
			}
			if err := tc.SetAppearance(ctx, dev.UDID, pos[1]); err != nil {
				return fail(err)
			}
		case "location":
			if len(pos) >= 2 && pos[1] == "clear" {
				if err := tc.ClearLocation(ctx, dev.UDID); err != nil {
					return fail(err)
				}
			} else if len(pos) >= 3 {
				lat, e1 := strconv.ParseFloat(pos[1], 64)
				lon, e2 := strconv.ParseFloat(pos[2], 64)
				if e1 != nil || e2 != nil {
					return fail(errors.New("usage: posse ios sim location <lat> <lon> | clear"))
				}
				if err := tc.SetLocation(ctx, dev.UDID, lat, lon); err != nil {
					return fail(err)
				}
			} else {
				return fail(errors.New("usage: posse ios sim location <lat> <lon> | clear"))
			}
		case "privacy":
			if len(pos) < 3 {
				return fail(errors.New("usage: posse ios sim privacy <grant|revoke|reset> <service> [bundle-id]"))
			}
			bundle := ""
			if len(pos) >= 4 {
				bundle = pos[3]
			}
			if err := tc.Privacy(ctx, dev.UDID, pos[1], pos[2], bundle); err != nil {
				return fail(err)
			}
		case "status-bar":
			if len(pos) >= 2 && pos[1] == "clear" {
				if err := tc.StatusBarClear(ctx, dev.UDID); err != nil {
					return fail(err)
				}
			} else {
				if err := tc.StatusBarOverride(ctx, dev.UDID,
					"--time", "9:41",
					"--batteryState", "charged",
					"--batteryLevel", "100",
					"--wifiBars", "3",
					"--cellularBars", "4",
				); err != nil {
					return fail(err)
				}
			}
		case "cert":
			if len(pos) < 2 {
				return fail(errors.New("usage: posse ios sim cert <root-cert-path>"))
			}
			if err := tc.AddRootCert(ctx, dev.UDID, pos[1]); err != nil {
				return fail(err)
			}
		case "addmedia":
			if len(pos) < 2 {
				return fail(errors.New("usage: posse ios sim addmedia <path...>"))
			}
			if err := tc.AddMedia(ctx, dev.UDID, pos[1:]...); err != nil {
				return fail(err)
			}
		case "container":
			if len(pos) < 2 {
				return fail(errors.New("usage: posse ios sim container <bundle-id> [data|app|groups]"))
			}
			kind := "data"
			if len(pos) >= 3 {
				kind = pos[2]
			}
			dir, err := tc.AppContainer(ctx, dev.UDID, pos[1], kind)
			if err != nil {
				return fail(err)
			}
			return emit(map[string]any{"udid": dev.UDID, "bundleId": pos[1], "container": kind, "path": dir}, func() {
				fmt.Fprintln(out, dir)
			})
		default:
			return fail(fmt.Errorf("unknown sim action %q", pos[0]))
		}
		return emit(map[string]any{"ok": true, "action": pos[0]}, func() {
			fmt.Fprintf(out, "Simulator %s: %s ok\n", dev.UDID, pos[0])
		})

	case "throttle":
		if s.cond == nil {
			return fail(errors.New("iOS network throttle is unavailable"))
		}
		var udid string
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch {
			case rest[i] == "-h" || rest[i] == "--help":
				fmt.Fprintln(out, "Usage: posse ios throttle <status|list|off|4g_weak|3g|edge|2g|jitter|dns|offline|SlowNetwork...> [-u UDID]")
				return 0
			case rest[i] == "-u" || rest[i] == "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case strings.HasPrefix(rest[i], "-u="):
				udid = strings.TrimPrefix(rest[i], "-u=")
			case strings.HasPrefix(rest[i], "--udid="):
				udid = strings.TrimPrefix(rest[i], "--udid=")
			default:
				pos = append(pos, rest[i])
			}
		}
		physDev, err := s.resolvePhysicalIOSDevice(ctx, udid)
		if err != nil {
			// 若用户传入了模拟器 UDID 或仅存在模拟器，给出明确的设备边界提示。
			if requireSimToolchain() {
				if sims, serr := tc.ListDevices(ctx); serr == nil {
					for _, sim := range sims {
						if udid != "" && (strings.EqualFold(sim.UDID, udid) || strings.EqualFold(sim.Name, udid)) {
							return fail(fmt.Errorf("network throttle uses iOS ConditionInducer and is only supported on USB physical iPhones; %q is a simulator", sim.DisplayName()))
						}
					}
					if udid == "" && len(sims) > 0 {
						return fail(errors.New("network throttle uses iOS ConditionInducer and is only supported on USB physical iPhones (no USB physical iPhone connected)"))
					}
				}
			}
			return fail(err)
		}

		action := "status"
		target := ""
		if len(pos) > 0 {
			switch strings.ToLower(strings.TrimSpace(pos[0])) {
			case "status":
				action = "status"
			case "list", "ls", "presets", "profiles":
				action = "list"
			case "off", "none", "disable", "disabled", "stop", "reset":
				action = "off"
			case "set":
				if len(pos) < 2 {
					return fail(errors.New("usage: posse ios throttle <status|list|off|4g_weak|3g|edge|2g|jitter|dns|offline|SlowNetwork...> [-u UDID]"))
				}
				action = "set"
				target = pos[1]
			default:
				action = "set"
				target = pos[0]
			}
		}

		switch action {
		case "list":
			conds, err := s.cond.List(ctx, physDev.UDID)
			if err != nil {
				return fail(err)
			}
			var netCond *ioscond.ConditionType
			for i := range conds {
				if conds[i].Identifier == ioscond.SlowNetworkConditionID {
					netCond = &conds[i]
					break
				}
			}
			presets := ioscond.BuiltinPresets()
			payload := map[string]any{
				"udid":      physDev.UDID,
				"presets":   presets,
				"active":    netCond != nil && netCond.IsActive,
				"condition": netCond,
			}
			if netCond != nil && netCond.ActiveProfile != "" {
				payload["activeProfile"] = netCond.ActiveProfile
			}
			return emit(payload, func() {
				fmt.Fprintln(out, "Built-in presets:")
				for _, p := range presets {
					spec := formatIOSThrottleSpec(ioscond.Status{
						Active:     true,
						Preset:     p.ID,
						DownKBps:   p.DownKBps,
						UpKBps:     p.UpKBps,
						LatencyMs:  p.LatencyMs,
						DropPct:    p.DropPct,
						DNSDelayMs: p.DNSDelayMs,
						Offline:    p.Offline,
					})
					fmt.Fprintf(out, "  %-10s -> %-28s (%s)\n", p.ID, p.ProfileID, spec)
				}
				if netCond != nil {
					fmt.Fprintf(out, "\nDevice %s profiles (active=%v", netCond.Identifier, netCond.IsActive)
					if netCond.ActiveProfile != "" {
						fmt.Fprintf(out, ", activeProfile=%s", netCond.ActiveProfile)
					}
					fmt.Fprintln(out, "):")
					for _, prof := range netCond.Profiles {
						mark := " "
						if netCond.IsActive && strings.EqualFold(netCond.ActiveProfile, prof.Identifier) {
							mark = "*"
						}
						fmt.Fprintf(out, " %s %-30s %s\n", mark, prof.Identifier, prof.Name)
					}
				}
			})

		case "status":
			st := s.cond.Status(physDev.UDID)
			if !st.Active {
				// 进程内无活跃记录时同步查一次设备实时状态，识别外部（如 Xcode）开启的弱网；查询失败时明确报错。
				conds, lerr := s.cond.List(ctx, physDev.UDID)
				if lerr != nil {
					return fail(lerr)
				}
				for _, ct := range conds {
					if ct.Identifier == ioscond.SlowNetworkConditionID && ct.IsActive {
						st.Active = true
						st.ProfileID = ct.ActiveProfile
						st.Preset = ct.ActiveProfile
						for _, prof := range ct.Profiles {
							if strings.EqualFold(prof.Identifier, ct.ActiveProfile) {
								st.ProfileName = prof.Name
								break
							}
						}
						break
					}
				}
			}
			return emit(map[string]any{"udid": physDev.UDID, "throttle": st}, func() {
				if !st.Active {
					fmt.Fprintln(out, "Throttle: off")
					return
				}
				fmt.Fprintf(out, "Throttle: %s (profile=%s, %s)\n", st.Preset, st.ProfileID, formatIOSThrottleSpec(st))
			})

		case "off":
			st, err := s.cond.Disable(ctx, physDev.UDID, false)
			if err != nil {
				return fail(err)
			}
			return emit(map[string]any{"udid": physDev.UDID, "throttle": st}, func() {
				fmt.Fprintln(out, "Throttle disabled; iOS network restored")
			})

		default: // "set"
			st, err := s.cond.Enable(ctx, physDev.UDID, target, false)
			if err != nil {
				return fail(err)
			}
			return emit(map[string]any{"udid": physDev.UDID, "throttle": st}, func() {
				if !st.Active {
					fmt.Fprintln(out, "Throttle disabled; iOS network restored")
					return
				}
				fmt.Fprintf(out, "Throttle active: %s (profile=%s, %s)\n", st.Preset, st.ProfileID, formatIOSThrottleSpec(st))
				fmt.Fprintln(out, "Note: kernel-level iOS ConditionInducer (affects this iPhone's TCP/UDP/DNS/QUIC only; auto-restores on off or USB disconnect).")
			})
		}

	case "logs":
		var udid, proc string
		lines := 100
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "-p", "--process":
				if i+1 < len(rest) {
					i++
					proc = rest[i]
				}
			case "--lines":
				if i+1 < len(rest) {
					i++
					if n, err := strconv.Atoi(rest[i]); err == nil && n > 0 {
						lines = n
					}
				}
			}
		}
		dev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		if dev.Physical {
			entries, err := iosdevice.ReadSyslogSnapshot(ctx, dev.UDID, proc, 1500*time.Millisecond, lines)
			if err != nil {
				return fail(err)
			}
			var sb strings.Builder
			for _, e := range entries {
				fmt.Fprintf(&sb, "%s [%s] %s\n", e.Time, e.Process, e.Message)
			}
			return emit(map[string]any{"udid": dev.UDID, "entries": entries, "logs": sb.String()}, func() {
				fmt.Fprint(out, sb.String())
			})
		}
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		pred := ""
		if strings.TrimSpace(proc) != "" {
			escaped := strings.ReplaceAll(strings.TrimSpace(proc), `\`, `\\`)
			escaped = strings.ReplaceAll(escaped, `"`, `\"`)
			pred = fmt.Sprintf(`process CONTAINS[cd] "%s"`, escaped)
		}
		logs, err := tc.ReadLogs(ctx, dev.UDID, "1m", pred, lines)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]string{"udid": dev.UDID, "logs": logs}, func() {
			fmt.Fprintln(out, logs)
		})

	case "crashes":
		opts, err := parseCrashArgs(rest)
		if err != nil {
			return fail(err)
		}
		dev, err := s.resolveAnyIOSDevice(ctx, opts.UDID)
		if err != nil {
			return fail(err)
		}
		if !dev.Physical {
			listOpts := iossim.CrashListOptions{
				Process:        opts.Process,
				Since:          opts.Since,
				Limit:          opts.Limit,
				IncludeRetired: opts.IncludeRetired,
			}
			readOpts := iossim.CrashReadOptions{
				MaxFrames:  opts.Frames,
				AllThreads: opts.AllThreads,
				IncludeRaw: opts.Raw,
			}
			if opts.Latest || (opts.Target != "" && !strings.EqualFold(opts.Target, "Retired")) {
				target := opts.Target
				if opts.Latest && target == "" {
					target = "latest"
				}
				rep, err := iossim.ResolveSimulatorCrash(dev.UDID, target, listOpts, readOpts)
				if err != nil {
					return fail(err)
				}
				return emit(map[string]any{"udid": dev.UDID, "kind": "simulator", "crash": rep}, func() {
					fmt.Fprintln(out, iossim.FormatCrashReport(rep))
				})
			}
			if strings.EqualFold(opts.Target, "Retired") {
				listOpts.IncludeRetired = true
			}
			items, err := iossim.ListSimulatorCrashes(dev.UDID, listOpts)
			if err != nil {
				return fail(err)
			}
			return emit(map[string]any{"udid": dev.UDID, "kind": "simulator", "crashes": items}, func() {
				fmt.Fprintln(out, iossim.FormatCrashList(items))
			})
		}

		// USB 物理真机：保留原有列表输出，并新增 --latest / 单文件堆栈解析支持。
		cli := iosdevice.NewClient("")
		if opts.Latest || isCrashFileTarget(opts.Target) {
			relPath := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(opts.Target), "/crashes/"), "crashes/")
			if opts.Latest || relPath == "" {
				files, err := cli.ListDomainFiles(ctx, dev.UDID, "systemCrashLogs", "", "")
				if err != nil {
					return fail(err)
				}
				relPath, err = pickLatestPhysicalCrash(files, opts.Process)
				if err != nil {
					return fail(err)
				}
			}
			tmpDir, err := os.MkdirTemp("", "posse-ios-crash-*")
			if err != nil {
				return fail(err)
			}
			defer os.RemoveAll(tmpDir)
			localFile := filepath.Join(tmpDir, filepath.Base(relPath))
			if err := cli.CopyFromDomain(ctx, dev.UDID, "systemCrashLogs", "", relPath, localFile); err != nil {
				return fail(err)
			}
			rep, err := iossim.ReadCrashReport(localFile, iossim.CrashReadOptions{
				MaxFrames:  opts.Frames,
				AllThreads: opts.AllThreads,
				IncludeRaw: opts.Raw,
			})
			if err != nil {
				return fail(err)
			}
			rep.VirtualPath = "/crashes/" + strings.TrimLeft(relPath, "/")
			rep.Path = rep.VirtualPath
			return emit(map[string]any{"udid": dev.UDID, "kind": "usb", "crash": rep}, func() {
				fmt.Fprintln(out, iossim.FormatCrashReport(rep))
			})
		}
		files, err := cli.ListDomainFiles(ctx, dev.UDID, "systemCrashLogs", "", opts.Target)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"udid": dev.UDID, "files": files}, func() {
			for _, f := range files {
				typ := "file"
				if f.IsDir {
					typ = "dir"
				}
				fmt.Fprintf(out, "%s\t%d\t/crashes/%s\n", typ, f.Size, f.Path)
			}
		})

	case "pull":
		var udid, outPath string
		var pos []string
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case "-u", "--udid":
				if i+1 < len(rest) {
					i++
					udid = rest[i]
				}
			case "-o", "--out":
				if i+1 < len(rest) {
					i++
					outPath = rest[i]
				}
			default:
				pos = append(pos, rest[i])
			}
		}
		if len(pos) == 0 {
			return fail(errors.New("usage: posse ios pull [-u UDID] </crashes/... | /containers/<bundleId>/...> [-o dest]"))
		}
		dev, err := s.resolveAnyIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		kind, domainType, domainID, rel, err := parsePhysicalVirtualPath(pos[0])
		if err != nil || kind != "domain" || rel == "" {
			return fail(errors.New("remote path must be under /crashes/... or /containers/<bundleId>/..."))
		}
		if outPath == "" {
			homeDir, _ := os.UserHomeDir()
			outDir := filepath.Join(homeDir, "Downloads", "Posse")
			_ = os.MkdirAll(outDir, 0o755)
			outPath = uniqueLocalDownloadPath(outDir, filepath.Base(rel))
		} else {
			outPath = resolveIOSLocalPath(cwd, outPath)
		}
		if !dev.Physical {
			if domainType != "systemCrashLogs" {
				return fail(errors.New("simulator pull only supports /crashes/... (use `posse ios sim container <bundleId>` for app containers)"))
			}
			rep, err := iossim.ResolveSimulatorCrash(dev.UDID, pos[0], iossim.CrashListOptions{IncludeRetired: true}, iossim.CrashReadOptions{MaxFrames: 1})
			if err != nil {
				return fail(err)
			}
			if err := copyLocalFile(rep.Path, outPath); err != nil {
				return fail(err)
			}
			return emit(map[string]any{"udid": dev.UDID, "source": pos[0], "destination": outPath}, func() {
				fmt.Fprintln(out, outPath)
			})
		}
		if err := iosdevice.NewClient("").CopyFromDomain(ctx, dev.UDID, domainType, domainID, rel, outPath); err != nil {
			return fail(err)
		}
		return emit(map[string]any{"udid": dev.UDID, "source": pos[0], "destination": outPath}, func() {
			fmt.Fprintln(out, outPath)
		})

	default:
		return fail(fmt.Errorf("unknown subcommand %q (run `posse ios guide`)", sub))
	}
}

func (s *iosPluginServer) capturePhysicalFrame(ctx context.Context, dev iosdevice.Device) (*image.RGBA, error) {
	if surf := s.findSurfaceByUDID(dev.UDID); surf != nil {
		// 画布刚打开尚未出首帧时短暂等待现有流首帧，避免再开第二路 CoreMediaIO 争抢独占采集输入。
		deadline := time.Now().Add(2 * time.Second)
		for {
			if img := surf.ensureLatestRGBA(); img != nil {
				return img, nil
			}
			if time.Now().After(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-surf.ctx.Done():
				goto openStandalone
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
openStandalone:
	ch := make(chan *image.RGBA, 1)
	capSess, err := iosdevice.OpenCapture(ctx, iosdevice.CaptureOptions{
		UDID:         dev.UDID,
		DeviceName:   dev.Name,
		DisableAudio: true,
		OnFrame: func(img *image.RGBA, _ int64) {
			select {
			case ch <- img:
			default:
			}
		},
	})
	if err != nil {
		return nil, err
	}
	defer capSess.Close()
	select {
	case img := <-ch:
		return img, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(4 * time.Second):
		return nil, errors.New("timed out waiting for USB iPhone video frame")
	}
}

func parseObserveArgs(args []string) (udid string, useOCR bool, query string, limit int) {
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
		case "--limit":
			if i+1 < len(args) {
				i++
				limit, _ = strconv.Atoi(args[i])
			}
		}
	}
	return udid, useOCR, query, limit
}

// looksLikeUDID 判断参数是否形似模拟器 UUID（36 位）、8-16 位连字符真机 UDID 或 24/40 位纯十六进制真机 UDID。
func looksLikeUDID(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s, "/:\\. \t\r\n") {
		return false
	}
	isHex := func(str string) bool {
		if str == "" {
			return false
		}
		for i := 0; i < len(str); i++ {
			c := str[i]
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
		return true
	}
	switch len(s) {
	case 24, 40:
		return isHex(s)
	case 25:
		return s[8] == '-' && isHex(s[:8]) && isHex(s[9:])
	case 36:
		return s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-' &&
			isHex(s[:8]) && isHex(s[9:13]) && isHex(s[14:18]) && isHex(s[19:23]) && isHex(s[24:])
	default:
		return false
	}
}

func parseDeviceAndPosArgs(args []string, legacyMinWithUDID int) (udid string, pos []string) {
	for i := 0; i < len(args); i++ {
		if (args[i] == "-u" || args[i] == "--udid") && i+1 < len(args) {
			i++
			udid = args[i]
			continue
		}
		if strings.HasPrefix(args[i], "-u=") {
			udid = strings.TrimPrefix(args[i], "-u=")
			continue
		}
		if strings.HasPrefix(args[i], "--udid=") {
			udid = strings.TrimPrefix(args[i], "--udid=")
			continue
		}
		pos = append(pos, args[i])
	}
	// 兼容旧式 `<udid> <arg>` 位置写法：仅当未传 -u 且首个位置参数形似 UDID 时提取为 udid。
	if udid == "" && len(pos) >= legacyMinWithUDID && looksLikeUDID(pos[0]) {
		udid = pos[0]
		pos = pos[1:]
	}
	return udid, pos
}

func parseSettleArg(args []string, i *int) (time.Duration, bool, error) {
	sp, ok, err := parseSettleSpec(args, i)
	return sp.Duration, ok, err
}

func formatIOSThrottleSpec(st ioscond.Status) string {
	if st.Offline {
		return "100% packet loss / offline"
	}
	if st.DNSDelayMs > 0 && st.DownKBps == 0 && st.UpKBps == 0 {
		return fmt.Sprintf("DNS +%dms", st.DNSDelayMs)
	}
	parts := make([]string, 0, 4)
	if st.DownKBps > 0 {
		parts = append(parts, fmt.Sprintf("down=%d KB/s", st.DownKBps))
	}
	if st.UpKBps > 0 {
		parts = append(parts, fmt.Sprintf("up=%d KB/s", st.UpKBps))
	}
	if st.LatencyMs > 0 {
		parts = append(parts, fmt.Sprintf("latency=%dms", st.LatencyMs))
	}
	if st.DropPct > 0 {
		parts = append(parts, fmt.Sprintf("loss=%d%%", st.DropPct))
	}
	if st.DNSDelayMs > 0 {
		parts = append(parts, fmt.Sprintf("dns=+%dms", st.DNSDelayMs))
	}
	if len(parts) == 0 {
		if st.ProfileName != "" {
			return st.ProfileName
		}
		return st.ProfileID
	}
	return strings.Join(parts, " ")
}
