package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"strconv"
	"strings"
	"time"

	ocr "posse/internal/deviceocr"
	"posse/internal/deviceui"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iosrunner"
)

// outcomeUnknownError 表示写请求已发往真机但在途被中断，调用方不得自动重试。
type outcomeUnknownError struct {
	err error
}

func (e *outcomeUnknownError) Error() string {
	return e.err.Error() + " (outcome_unknown=true, retry_safe=false)"
}
func (e *outcomeUnknownError) Unwrap() error { return e.err }

func wrapPhysicalWriteErr(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil || strings.Contains(strings.ToLower(err.Error()), "canceled") {
		return &outcomeUnknownError{err: err}
	}
	return err
}

func (s *iosPluginServer) ensurePhysicalRunner(ctx context.Context, dev iosdevice.Device) (*iosrunner.Session, error) {
	if s.runner == nil {
		return nil, errors.New("Posse Runner manager is unavailable")
	}
	return s.runner.EnsureSession(ctx, dev.UDID, nil)
}

func (s *iosPluginServer) physicalFrameDimensions(udid string, sess *iosrunner.Session) (int, int) {
	if surf := s.findSurfaceByUDID(udid); surf != nil {
		surf.frameMu.RLock()
		w, h := surf.lastW, surf.lastH
		surf.frameMu.RUnlock()
		if w > 0 && h > 0 {
			return w, h
		}
	}
	if sz, ok := s.snapshotStore(udid).PhysicalSize(0); ok && sz.X > 0 && sz.Y > 0 {
		return sz.X, sz.Y
	}
	if sess != nil {
		if sw, sh, scale := sess.ScreenSize(); sw > 0 && sh > 0 {
			if scale <= 0 {
				scale = 3
			}
			return int(sw * scale), int(sh * scale)
		}
	}
	return 1179, 2556
}

func physPixelToLogical(pt image.Point, w, h int, sess *iosrunner.Session) (float64, float64) {
	return canvasToLogical(float64(pt.X), float64(pt.Y), w, h, sess)
}

// observePhysicalIOS 通过自研 PosseIOSRunner 读取真机 AX 树，并在非密码框聚焦时按需融合 Vision OCR。
func (s *iosPluginServer) observePhysicalIOS(ctx context.Context, dev iosdevice.Device, useOCR bool, opts deviceui.FilterOptions) (deviceui.FilteredObservation, *deviceui.Observation, bool, error) {
	return s.observePhysicalIOSWithPrivacy(ctx, dev, useOCR, false, opts)
}

func (s *iosPluginServer) observePhysicalIOSWithPrivacy(ctx context.Context, dev iosdevice.Device, useOCR, skipOCR bool, opts deviceui.FilterOptions) (deviceui.FilteredObservation, *deviceui.Observation, bool, error) {
	sess, err := s.ensurePhysicalRunner(ctx, dev)
	if err != nil {
		return deviceui.FilteredObservation{}, nil, false, err
	}
	sess.Touch()

	resp, err := sess.Client.Observe(ctx, "", 24, 400)
	if err != nil {
		return deviceui.FilteredObservation{}, nil, false, err
	}
	if resp.RootFrame.W > 0 && resp.RootFrame.H > 0 {
		sess.UpdateScreen(resp.RootFrame.W, resp.RootFrame.H, resp.Scale)
	}
	physW, physH := 0, 0
	if surf := s.findSurfaceByUDID(dev.UDID); surf != nil {
		surf.frameMu.RLock()
		physW, physH = surf.lastW, surf.lastH
		surf.frameMu.RUnlock()
	}
	obs := iosrunner.ToDeviceUIObservation(resp, physW, physH)

	// 密码框 OCR 熔断：聚焦 SecureTextField、刚填充过密码框或快照截断（Partial）时绝不截屏或跑 OCR。
	if !skipOCR && !resp.Partial && !resp.HasFocusedSecureField && (useOCR || len(obs.Nodes) < 4) {
		if frame, ferr := s.capturePhysicalFrame(ctx, dev); ferr == nil && frame != nil {
			if boxes, oerr := ocr.RecognizeImage(ctx, frame, ocr.Options{Accurate: s.isOCRAccurate()}); oerr == nil && len(boxes) > 0 {
				fb := frame.Bounds()
				scaled := ocr.ScaleBoxes(boxes, fb.Dx(), fb.Dy(), obs.Width, obs.Height)
				ocrObs := ocr.ToObservation(scaled, obs.Width, obs.Height, "vision-ocr")
				if useOCR {
					ocrObs.ForegroundPackage = resp.Bundle
					obs = ocrObs
				} else {
					obs = mergeAXAndOCRObservation(obs, ocrObs)
				}
			}
		}
	}

	// 部分降级快照（partial=true）不覆盖稳定 ref 索引，避免后续 tap eN 命中错位节点。
	if !resp.Partial {
		s.snapshotStore(dev.UDID).Save(obs, 0)
	}
	f, err := deviceui.Filter(obs, opts)
	if err != nil {
		return deviceui.FilteredObservation{}, nil, resp.Partial, err
	}
	return f, obs, resp.Partial, nil
}

func (s *iosPluginServer) postObservePhysical(ctx context.Context, dev iosdevice.Device, baselineSig string, useOCR, noObserve, suppressOCR bool, settle settleSpec) (any, *deviceui.SettleStats) {
	if noObserve || ctx.Err() != nil {
		return nil, nil
	}
	f, st := s.autoSettlePhysical(ctx, dev, baselineSig, useOCR, suppressOCR, settle)
	return f, &st
}

func iosTapCursorSpec(longPress, doubleTap bool) (string, int) {
	if longPress {
		return "press", 650
	}
	if doubleTap {
		return "double_tap", 0
	}
	return "tap", 0
}

func (s *iosPluginServer) runPhysicalTap(ctx context.Context, dev iosdevice.Device, pos []string, selOpts iosActionSelectOpts, longPress, doubleTap, useOCR, noObserve bool, settle settleSpec, emit func(any, func()) int, fail func(error) int, out *bytes.Buffer) int {
	sess, err := s.ensurePhysicalRunner(ctx, dev)
	if err != nil {
		return fail(err)
	}
	physObsOnly := func() (*deviceui.Observation, error) {
		_, obs, _, oerr := s.observePhysicalIOS(ctx, dev, useOCR, deviceui.FilterOptions{})
		return obs, oerr
	}
	var pt image.Point
	var rw, rh int
	var selRes *deviceui.SelectResult
	if hasIOSCondition(selOpts.Condition) {
		sr, obs, err := s.resolveIOSSelectorOpts(ctx, physObsOnly, deviceui.SelectOptions{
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
		_, vpt, vw, vh, err := s.verifyIOSRefAndTag(ctx, dev.UDID, pos[0], selOpts.IfTag, selOpts.NoVerify, physObsOnly)
		if err != nil {
			return fail(err)
		}
		pt, rw, rh = vpt, vw, vh
	} else {
		if selOpts.IfTag != "" {
			curObs, oerr := physObsOnly()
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
	if rw <= 0 || rh <= 0 {
		rw, rh = s.physicalFrameDimensions(dev.UDID, sess)
	}
	baselineSig := s.baselineObservationSignature(dev.UDID)
	kind, durMs := iosTapCursorSpec(longPress, doubleTap)
	s.notifyIOSPointCursor(dev.UDID, kind, pt.X, pt.Y, rw, rh, durMs)
	lx, ly := physPixelToLogical(pt, rw, rh, sess)
	if longPress {
		err = sess.Client.Press(ctx, lx, ly, 650)
	} else {
		err = sess.Client.Tap(ctx, lx, ly, doubleTap)
	}
	if err != nil {
		return fail(wrapPhysicalWriteErr(ctx, err))
	}
	if selOpts.ExpectPresent != "" || selOpts.ExpectAbsent != "" {
		f, werr := waitIOSExpect(ctx, func() (deviceui.FilteredObservation, *deviceui.Observation, error) {
			f, obs, _, oerr := s.observePhysicalIOS(ctx, dev, useOCR, deviceui.FilterOptions{})
			return f, obs, oerr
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
	obs, settleSt := s.postObservePhysical(ctx, dev, baselineSig, useOCR, noObserve, false, settle)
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
}

func (s *iosPluginServer) runPhysicalTapText(ctx context.Context, dev iosdevice.Device, query string, idx int, longPress, doubleTap, useOCR, noObserve bool, settle settleSpec, emit func(any, func()) int, fail func(error) int, out *bytes.Buffer) int {
	sess, err := s.ensurePhysicalRunner(ctx, dev)
	if err != nil {
		return fail(err)
	}
	effectiveOCR := useOCR
	_, obs1, _, err := s.observePhysicalIOS(ctx, dev, effectiveOCR, deviceui.FilterOptions{})
	if err != nil {
		return fail(err)
	}
	matches := findTextMatchNodes(obs1, query)
	if len(matches) == 0 && !effectiveOCR {
		if _, ocrObs, _, oerr := s.observePhysicalIOS(ctx, dev, true, deviceui.FilterOptions{}); oerr == nil && ocrObs != nil {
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
	pt := matches[idx].Bounds.Center()
	rw, rh := obs1.Width, obs1.Height

	// 双帧防抖核验（100ms 后只读复检）。
	if err := sleepCtx(ctx, 100*time.Millisecond); err != nil {
		return fail(err)
	}
	if !effectiveOCR {
		if obs2, partial2, oerr := s.observePhysicalAXOnly(ctx, dev); oerr == nil && obs2 != nil && !partial2 {
			m2 := findTextMatchNodes(obs2, query)
			if idx < len(m2) {
				pt2 := m2[idx].Bounds.Center()
				if absInt(pt2.X-pt.X) > deviceui.DefaultStabilityTolerancePx || absInt(pt2.Y-pt.Y) > deviceui.DefaultStabilityTolerancePx {
					pt = pt2
					rw, rh = obs2.Width, obs2.Height
				}
			}
		}
	} else if _, obs2, _, oerr := s.observePhysicalIOS(ctx, dev, true, deviceui.FilterOptions{}); oerr == nil && obs2 != nil {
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
	kind, durMs := iosTapCursorSpec(longPress, doubleTap)
	s.notifyIOSPointCursor(dev.UDID, kind, pt.X, pt.Y, rw, rh, durMs)
	lx, ly := physPixelToLogical(pt, rw, rh, sess)
	if longPress {
		err = sess.Client.Press(ctx, lx, ly, 650)
	} else {
		err = sess.Client.Tap(ctx, lx, ly, doubleTap)
	}
	if err != nil {
		return fail(wrapPhysicalWriteErr(ctx, err))
	}
	obs, settleSt := s.postObservePhysical(ctx, dev, baselineSig, useOCR, noObserve, false, settle)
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
}

func (s *iosPluginServer) runPhysicalSwipe(ctx context.Context, dev iosdevice.Device, pos []string, ms int, useOCR, noObserve bool, settle settleSpec, emit func(any, func()) int, fail func(error) int, out *bytes.Buffer) int {
	sess, err := s.ensurePhysicalRunner(ctx, dev)
	if err != nil {
		return fail(err)
	}
	w, h := s.physicalFrameDimensions(dev.UDID, sess)
	var x1, y1, x2, y2 int
	if len(pos) == 1 {
		var ok bool
		x1, y1, x2, y2, ok = iosSwipeCoords(pos[0], w, h)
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
			return fail(errors.New("usage: posse ios swipe <x1 y1 x2 y2 | up|down|left|right> [--ms 300]"))
		}
	} else {
		return fail(errors.New("usage: posse ios swipe <x1 y1 x2 y2 | up|down|left|right> [--ms 300]"))
	}
	baselineSig := s.baselineObservationSignature(dev.UDID)
	s.notifyIOSSwipeCursor(dev.UDID, x1, y1, x2, y2, w, h, ms)
	lx1, ly1 := physPixelToLogical(image.Pt(x1, y1), w, h, sess)
	lx2, ly2 := physPixelToLogical(image.Pt(x2, y2), w, h, sess)
	if err := sess.Client.Swipe(ctx, lx1, ly1, lx2, ly2, ms); err != nil {
		return fail(wrapPhysicalWriteErr(ctx, err))
	}
	obs, settleSt := s.postObservePhysical(ctx, dev, baselineSig, useOCR, noObserve, false, settle)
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
}

func (s *iosPluginServer) runPhysicalFill(ctx context.Context, dev iosdevice.Device, pos []string, selOpts iosActionSelectOpts, clearFirst, pressEnter, useOCR, noObserve bool, settle settleSpec, emit func(any, func()) int, fail func(error) int, out *bytes.Buffer) int {
	sess, err := s.ensurePhysicalRunner(ctx, dev)
	if err != nil {
		return fail(err)
	}
	physObsOnly := func() (*deviceui.Observation, error) {
		_, obs, _, oerr := s.observePhysicalIOS(ctx, dev, useOCR, deviceui.FilterOptions{})
		return obs, oerr
	}
	baselineSig := s.baselineObservationSignature(dev.UDID)
	var target *image.Point
	var rw, rh int
	var text string
	var targetIsPassword bool
	var selRes *deviceui.SelectResult
	switch {
	case hasIOSCondition(selOpts.Condition):
		sr, obs, err := s.resolveIOSSelectorOpts(ctx, physObsOnly, deviceui.SelectOptions{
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
		node, pt, w, h, err := s.verifyIOSRefAndTag(ctx, dev.UDID, pos[0], selOpts.IfTag, selOpts.NoVerify, physObsOnly)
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
			curObs, oerr := physObsOnly()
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
				text = strings.Join(pos[2:], " ")
				break
			}
		}
		text = strings.Join(pos, " ")
	default:
		if selOpts.IfTag != "" {
			curObs, oerr := physObsOnly()
			if oerr != nil {
				return fail(oerr)
			}
			if err := deviceui.ValidateIfTag(curObs, selOpts.IfTag); err != nil {
				return fail(err)
			}
		}
		text = strings.Join(pos, " ")
	}
	req := iosrunner.TypeRequest{
		Text:  text,
		Clear: clearFirst,
		Enter: pressEnter,
	}
	if target != nil {
		if rw <= 0 || rh <= 0 {
			rw, rh = s.physicalFrameDimensions(dev.UDID, sess)
		}
		s.notifyIOSPointCursor(dev.UDID, "tap", target.X, target.Y, rw, rh, 0)
		lx, ly := physPixelToLogical(*target, rw, rh, sess)
		req.X = &lx
		req.Y = &ly
	}
	typeRes, err := sess.Client.Type(ctx, req)
	if err != nil {
		return fail(wrapPhysicalWriteErr(ctx, err))
	}
	if typeRes.FocusedSecure {
		targetIsPassword = true
	}
	obs, settleSt := s.postObservePhysical(ctx, dev, baselineSig, useOCR, noObserve, targetIsPassword, settle)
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
}

func (s *iosPluginServer) runPhysicalKey(ctx context.Context, dev iosdevice.Device, keyName string, useOCR, noObserve bool, settle settleSpec, emit func(any, func()) int, fail func(error) int, out *bytes.Buffer) int {
	sess, err := s.ensurePhysicalRunner(ctx, dev)
	if err != nil {
		return fail(err)
	}
	baselineSig := s.baselineObservationSignature(dev.UDID)
	switch strings.ToLower(strings.TrimSpace(keyName)) {
	case "recent", "app_switcher", "switcher":
		sw, sh := physicalLogicalScreen(s.findSurfaceByUDID(dev.UDID), sess)
		pts := []iosrunner.PathPoint{
			{X: sw * 0.5, Y: sh - 6, TMs: 0},
			{X: sw * 0.5, Y: sh * 0.62, TMs: 240},
			{X: sw * 0.5, Y: sh * 0.62, TMs: 540},
		}
		if err := sess.Client.DragPath(ctx, pts); err != nil {
			return fail(wrapPhysicalWriteErr(ctx, err))
		}
	default:
		if err := sess.Client.Key(ctx, keyName, ""); err != nil {
			return fail(wrapPhysicalWriteErr(ctx, err))
		}
	}
	obs, settleSt := s.postObservePhysical(ctx, dev, baselineSig, useOCR, noObserve, false, settle)
	payload := map[string]any{"key": keyName, "observation": obs}
	if settleSt != nil {
		payload["settle"] = settleSt
	}
	return emit(payload, func() {
		if f, ok := obs.(deviceui.FilteredObservation); ok {
			fmt.Fprint(out, deviceui.FormatText(f))
		} else {
			fmt.Fprintf(out, "Sent key %s\n", keyName)
		}
	})
}

func (s *iosPluginServer) runPhysicalWait(ctx context.Context, dev iosdevice.Device, mode string, cond deviceui.Condition, useOCR bool, timeout, poll time.Duration, emit func(any, func()) int, fail func(error) int, out *bytes.Buffer) int {
	deadline := time.Now().Add(timeout)
	seenPresent := false
	for {
		filtered, obs, _, err := s.observePhysicalIOS(ctx, dev, useOCR, deviceui.FilterOptions{})
		if err == nil && obs != nil {
			switch mode {
			case "present":
				if deviceui.CheckPresent(obs, []deviceui.Condition{cond}) {
					return emit(map[string]any{"matched": true, "observation": filtered}, func() {
						fmt.Fprint(out, deviceui.FormatText(filtered))
					})
				}
			case "absent":
				if abs, ok := deviceui.CheckAbsent(obs, []deviceui.Condition{cond}); ok && abs {
					return emit(map[string]any{"matched": true, "observation": filtered}, func() {
						fmt.Fprint(out, deviceui.FormatText(filtered))
					})
				}
			case "absent_after_present":
				if !seenPresent {
					if deviceui.CheckPresent(obs, []deviceui.Condition{cond}) {
						seenPresent = true
					}
				} else if abs, ok := deviceui.CheckAbsent(obs, []deviceui.Condition{cond}); ok && abs {
					return emit(map[string]any{"matched": true, "observation": filtered}, func() {
						fmt.Fprint(out, deviceui.FormatText(filtered))
					})
				}
			}
		}
		if time.Now().After(deadline) {
			return fail(fmt.Errorf("timed out waiting for %s condition", mode))
		}
		if err := sleepCtx(ctx, poll); err != nil {
			return fail(err)
		}
	}
}

func (s *iosPluginServer) runPhysicalBatch(ctx context.Context, dev iosdevice.Device, steps []iosBatchStep, useOCR, noObserve bool, emit func(any, func()) int, fail func(error) int, out *bytes.Buffer) int {
	sess, err := s.ensurePhysicalRunner(ctx, dev)
	if err != nil {
		return fail(err)
	}
	w, h := s.physicalFrameDimensions(dev.UDID, sess)
	activeBaseSig := s.baselineObservationSignature(dev.UDID)
	postBaseSig := activeBaseSig
	lastStepSettled := false
	anyPasswordFilled := false
	wrote := false
	stepResults := make([]deviceui.BatchStepResult, 0, len(steps))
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
		if overallEffect == deviceui.EffectNone && wrote {
			overallEffect = deviceui.EffectApplied
		}
		isInterrupted := ctx.Err() != nil || strings.Contains(strings.ToLower(err.Error()), "canceled")
		if isInterrupted && (wrote || stepEffect == deviceui.EffectUnknown) {
			code = deviceui.ErrCodeOutcomeUnknown
			overallEffect = deviceui.EffectUnknown
		}
		ae := deviceui.WrapActionError(code, phase, overallEffect, err)
		ae.Message = msg
		if code == deviceui.ErrCodeOutcomeUnknown && !strings.Contains(ae.Message, "outcome_unknown=true") {
			ae.Message += " (outcome_unknown=true, retry_safe=false)"
		}
		ae.WithBatchProgress(stepResults, completed, idx)
		return fail(ae)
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
	physBatchObs := func() (*deviceui.Observation, error) {
		_, obs, _, oerr := s.observePhysicalIOSWithPrivacy(ctx, dev, useOCR && !anyPasswordFilled, anyPasswordFilled, deviceui.FilterOptions{})
		return obs, oerr
	}
	for idx, st := range steps {
		act := strings.ToLower(st.Action)
		if err := ctx.Err(); err != nil {
			return failBatch(idx, act, deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseExecute, deviceui.EffectNone, err)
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
				return failBatch(idx, "tap", deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, cerr)
			}
			if hasIOSCondition(cond) {
				sr, obs, err := s.resolveIOSSelectorOpts(ctx, physBatchObs, deviceui.SelectOptions{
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
				if obs != nil && obs.Width > 0 && obs.Height > 0 {
					tw, th = obs.Width, obs.Height
				}
			} else if st.Ref != "" {
				_, vpt, vw, vh, err := s.verifyIOSRefAndTag(ctx, dev.UDID, st.Ref, st.IfTag, st.NoVerify, physBatchObs)
				if err != nil {
					code := deviceui.ErrCodeElementNotFound
					var ae *deviceui.ActionError
					if errors.As(err, &ae) && ae.Code != "" {
						code = ae.Code
					}
					return failBatch(idx, "tap", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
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
			lx, ly := physPixelToLogical(pt, tw, th, sess)
			wrote = true
			var terr error
			if st.Long {
				terr = sess.Client.Press(ctx, lx, ly, 650)
			} else {
				terr = sess.Client.Tap(ctx, lx, ly, st.Double)
			}
			if terr != nil {
				return failBatch(idx, "tap", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, terr)
			}
			stepEffect = deviceui.EffectApplied
		case "swipe":
			x1, y1, x2, y2 := st.X1, st.Y1, st.X2, st.Y2
			if st.Direction != "" {
				var ok bool
				x1, y1, x2, y2, ok = iosSwipeCoords(st.Direction, w, h)
				if !ok {
					return failBatch(idx, "swipe", deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, fmt.Errorf("unknown direction %q", st.Direction))
				}
			}
			s.notifyIOSSwipeCursor(dev.UDID, x1, y1, x2, y2, w, h, st.Duration)
			lx1, ly1 := physPixelToLogical(image.Pt(x1, y1), w, h, sess)
			lx2, ly2 := physPixelToLogical(image.Pt(x2, y2), w, h, sess)
			wrote = true
			if err := sess.Client.Swipe(ctx, lx1, ly1, lx2, ly2, st.Duration); err != nil {
				return failBatch(idx, "swipe", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
			}
			stepEffect = deviceui.EffectApplied
		case "fill":
			req := iosrunner.TypeRequest{Text: st.Text, Clear: st.Clear, Enter: st.Enter}
			cond, cerr := buildStepCond(st, false)
			if cerr != nil {
				return failBatch(idx, "fill", deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, cerr)
			}
			if hasIOSCondition(cond) {
				sr, obs, err := s.resolveIOSSelectorOpts(ctx, physBatchObs, deviceui.SelectOptions{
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
				if sr.Node.HasTrait("password") {
					anyPasswordFilled = true
				}
				tw, th := w, h
				if obs != nil && obs.Width > 0 && obs.Height > 0 {
					tw, th = obs.Width, obs.Height
				}
				pt := sr.Node.Bounds.Center()
				s.notifyIOSPointCursor(dev.UDID, "tap", pt.X, pt.Y, tw, th, 0)
				lx, ly := physPixelToLogical(pt, tw, th, sess)
				req.X, req.Y = &lx, &ly
			} else if st.Ref != "" {
				node, pt, vw, vh, err := s.verifyIOSRefAndTag(ctx, dev.UDID, st.Ref, st.IfTag, st.NoVerify, physBatchObs)
				if err != nil {
					code := deviceui.ErrCodeElementNotFound
					var ae *deviceui.ActionError
					if errors.As(err, &ae) && ae.Code != "" {
						code = ae.Code
					}
					return failBatch(idx, "fill", code, deviceui.PhasePreflight, deviceui.EffectNone, err)
				}
				if node.HasTrait("password") {
					anyPasswordFilled = true
				}
				tw, th := w, h
				if vw > 0 && vh > 0 {
					tw, th = vw, vh
				}
				s.notifyIOSPointCursor(dev.UDID, "tap", pt.X, pt.Y, tw, th, 0)
				lx, ly := physPixelToLogical(pt, tw, th, sess)
				req.X, req.Y = &lx, &ly
			} else if st.X > 0 || st.Y > 0 {
				pt := image.Pt(st.X, st.Y)
				s.notifyIOSPointCursor(dev.UDID, "tap", pt.X, pt.Y, w, h, 0)
				lx, ly := physPixelToLogical(pt, w, h, sess)
				req.X, req.Y = &lx, &ly
			}
			wrote = true
			typeRes, err := sess.Client.Type(ctx, req)
			if err != nil {
				return failBatch(idx, "fill", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
			}
			if typeRes.FocusedSecure {
				anyPasswordFilled = true
			}
			stepEffect = deviceui.EffectApplied
		case "key":
			wrote = true
			if err := sess.Client.Key(ctx, st.Key, ""); err != nil {
				return failBatch(idx, "key", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, err)
			}
			stepEffect = deviceui.EffectApplied
		case "sleep":
			d := time.Duration(st.SleepMs) * time.Millisecond
			if d > 0 {
				if err := sleepCtx(ctx, min(d, 10*time.Second)); err != nil {
					return failBatch(idx, "sleep", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseExecute, deviceui.EffectNone, err)
				}
			}
		case "wait":
			spec := st.Present
			mode := "present"
			if spec == "" {
				spec = st.Absent
				mode = "absent"
			}
			cond, err := parseIOSWaitCondition(spec)
			if err != nil {
				return failBatch(idx, "wait", deviceui.ErrCodeExecutionFailed, deviceui.PhasePreflight, deviceui.EffectNone, err)
			}
			tout := time.Duration(st.TimeoutMs) * time.Millisecond
			if tout <= 0 {
				tout = 5 * time.Second
			}
			dl := time.Now().Add(tout)
			matched := false
			waitUseOCR := useOCR && !anyPasswordFilled
			for !matched {
				_, obs, _, oerr := s.observePhysicalIOSWithPrivacy(ctx, dev, waitUseOCR, anyPasswordFilled, deviceui.FilterOptions{})
				if oerr == nil && obs != nil {
					if mode == "present" && deviceui.CheckPresent(obs, []deviceui.Condition{cond}) {
						matched = true
						break
					}
					if mode == "absent" {
						if abs, ok := deviceui.CheckAbsent(obs, []deviceui.Condition{cond}); ok && abs {
							matched = true
							break
						}
					}
				}
				if time.Now().After(dl) {
					return failBatch(idx, "wait", deviceui.ErrCodeExpectationTimeout, deviceui.PhaseObserve, deviceui.EffectNone, fmt.Errorf("timed out waiting for %q", spec))
				}
				if err := sleepCtx(ctx, 250*time.Millisecond); err != nil {
					return failBatch(idx, "wait", deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseObserve, deviceui.EffectNone, err)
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
				return failBatch(idx, "scroll_to", deviceui.ErrCodeExecutionFailed, deviceui.PhasePreflight, deviceui.EffectNone, errors.New("query/text/present is required"))
			}
			dir, derr := normalizeScrollToDirection(st.Direction)
			if derr != nil {
				return failBatch(idx, "scroll_to", deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, derr)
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
					return failBatch(idx, "scroll_to", deviceui.ErrCodeExecutionFailed, deviceui.PhasePreflight, deviceui.EffectNone, cerr)
				}
				sopts.Condition = &cond
			}
			wrote = true
			sres, serr := s.executeScrollToPhysical(ctx, dev, sopts)
			if serr != nil {
				return failBatch(idx, "scroll_to", deviceui.ErrCodeExecutionFailed, deviceui.PhaseExecute, deviceui.EffectUnknown, serr)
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
			return failBatch(idx, act, deviceui.ErrCodeUnsupportedOperation, deviceui.PhasePreflight, deviceui.EffectNone, fmt.Errorf("unknown action %q", st.Action))
		}
		stepResults = append(stepResults, deviceui.BatchStepResult{
			Index:  idx,
			Action: act,
			OK:     true,
			Effect: stepEffect,
		})
		switch act {
		case "wait":
			activeBaseSig = s.baselineObservationSignature(dev.UDID)
			postBaseSig = activeBaseSig
		case "tap", "swipe", "fill", "key":
			postBaseSig = stepBaseSig
			activeBaseSig = ""
		}
		if strings.EqualFold(strings.TrimSpace(st.Settle), "auto") {
			_, _ = s.autoSettlePhysical(ctx, dev, stepBaseSig, false, true, settleSpec{})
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
				return fail(ae)
			}
		}
	}
	finalSpec := settleSpec{}
	if lastStepSettled {
		finalSpec = settleSpec{Set: true, Duration: 0}
	}
	obs, settleSt := s.postObservePhysical(ctx, dev, postBaseSig, useOCR, noObserve, anyPasswordFilled, finalSpec)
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
			fmt.Fprintf(out, "Executed %d steps\n", len(steps))
		}
	})
}

func (s *iosPluginServer) runRunnerCLI(ctx context.Context, rest []string, emit func(any, func()) int, fail func(error) int, out *bytes.Buffer) int {
	sub := "status"
	args := rest
	if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
		sub = strings.ToLower(rest[0])
		args = rest[1:]
	}
	var udid, teamID, bundleID, certSHA1 string
	var force bool
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-u", "--udid":
			if i+1 < len(args) {
				i++
				udid = args[i]
			}
		case "--team":
			if i+1 < len(args) {
				i++
				teamID = args[i]
			}
		case "--bundle":
			if i+1 < len(args) {
				i++
				bundleID = args[i]
			}
		case "--cert":
			if i+1 < len(args) {
				i++
				certSHA1 = args[i]
			}
		case "--force", "--rebuild":
			force = true
		}
	}
	dataDir := s.runnerDataDir()
	switch sub {
	case "doctor":
		rep := iosrunner.RunDoctor(ctx, dataDir, udid)
		return emit(rep, func() {
			for _, ch := range rep.Checks {
				tag := "OK  "
				if ch.Status == "warn" {
					tag = "WARN"
				} else if ch.Status == "fail" {
					tag = "FAIL"
				}
				fmt.Fprintf(out, "[%s] %-22s %s\n", tag, ch.Label, ch.Detail)
				if ch.Fix != "" {
					fmt.Fprintf(out, "       fix: %s\n", ch.Fix)
				}
			}
		})

	case "init":
		rep := iosrunner.RunDoctor(ctx, dataDir, udid)
		for _, ch := range rep.Checks {
			if ch.Status == "fail" && ch.ID != "runner_build" {
				msg := fmt.Sprintf("%s: %s", ch.Label, ch.Detail)
				if ch.Fix != "" {
					msg += " — " + ch.Fix
				}
				return fail(errors.New(msg))
			}
		}
		cfg, _ := iosrunner.LoadConfig(dataDir)
		chosenTeam := teamID
		chosenCert := certSHA1
		chosenName := cfg.CertName
		if chosenTeam == "" {
			chosenTeam = cfg.TeamID
		}
		if chosenTeam == "" && len(rep.Teams) > 0 {
			chosenTeam = rep.Teams[0].TeamID
			chosenCert = rep.Teams[0].CertSHA1
			chosenName = rep.Teams[0].Name
		} else if chosenCert == "" {
			for _, t := range rep.Teams {
				if strings.EqualFold(t.TeamID, chosenTeam) {
					chosenCert = t.CertSHA1
					if chosenName == "" {
						chosenName = t.Name
					}
					break
				}
			}
		}
		if err := iosrunner.ValidateTeamID(chosenTeam); err != nil {
			return fail(errors.New("no signing team available; sign in with your Apple ID in Xcode -> Settings -> Accounts"))
		}
		chosenBundle := bundleID
		if chosenBundle == "" {
			if cfg.BundleID != "" && strings.EqualFold(cfg.TeamID, chosenTeam) {
				chosenBundle = cfg.BundleID
			} else {
				chosenBundle = iosrunner.DefaultBundleID(chosenTeam)
			}
		}
		if err := iosrunner.ValidateBundleID(chosenBundle); err != nil {
			return fail(err)
		}
		targetUDID := strings.TrimSpace(rep.DeviceUDID)
		if targetUDID == "" && strings.TrimSpace(udid) != "" {
			if physDev, perr := s.resolvePhysicalIOSDevice(ctx, udid); perr == nil {
				targetUDID = physDev.UDID
			} else if isManualControlError(perr) {
				return fail(perr)
			} else {
				targetUDID = strings.TrimSpace(udid)
			}
		}
		if targetUDID == "" || !isCanonicalIOSDeviceID(targetUDID) {
			if herr := checkAnyIOSHold(ctx); herr != nil {
				return fail(herr)
			}
		} else if herr := checkIOSHold(ctx, targetUDID); herr != nil {
			return fail(herr)
		}
		if err := iosrunner.SaveConfig(dataDir, iosrunner.Config{
			TeamID:   chosenTeam,
			BundleID: chosenBundle,
			CertSHA1: chosenCert,
			CertName: chosenName,
		}); err != nil {
			return fail(err)
		}
		s.syncPhysicalRunnerBanner("")
		buildRes, err := iosrunner.Build(ctx, iosrunner.BuildSpec{
			DataDir:      dataDir,
			UDID:         targetUDID,
			TeamID:       chosenTeam,
			BundleID:     chosenBundle,
			CertSHA1:     chosenCert,
			ForceRebuild: force,
		})
		if err != nil {
			return fail(err)
		}
		reused := s.runner.ActiveSession(targetUDID) != nil
		sess, err := s.runner.EnsureSession(ctx, targetUDID, nil)
		if err != nil {
			return fail(err)
		}
		if reused {
			s.syncPhysicalRunnerBanner(sess.UDID)
		}
		return emit(map[string]any{
			"ok":       true,
			"udid":     sess.UDID,
			"port":     sess.Port,
			"teamId":   chosenTeam,
			"bundleId": chosenBundle,
			"cached":   buildRes.Cached,
		}, func() {
			fmt.Fprintf(out, "Posse Runner initialized & ready on %s (127.0.0.1:%d, team=%s, bundle=%s)\n", sess.UDID, sess.Port, chosenTeam, chosenBundle)
		})

	case "teams", "identities":
		teams, err := iosrunner.ListSigningTeams(ctx)
		if err != nil {
			return fail(err)
		}
		return emit(map[string]any{"teams": teams}, func() {
			if len(teams) == 0 {
				fmt.Fprintln(out, "No Apple signing teams found in Xcode or Keychain (sign in via Xcode -> Settings -> Accounts)")
				return
			}
			for _, t := range teams {
				kind := t.TeamType
				if t.Free {
					kind = "Personal Team (Free)"
				}
				certState := "auto-sign via Xcode"
				if t.HasCert {
					certState = "cert=" + t.CertSHA1
				}
				fmt.Fprintf(out, "%s\t%s\t%s\t%s\n", t.TeamID, t.Name, kind, certState)
			}
		})

	case "status":
		cfg, _ := iosrunner.LoadConfig(dataDir)
		physDev, _ := s.resolvePhysicalIOSDevice(ctx, udid)
		var active *iosrunner.Session
		if physDev.UDID != "" && s.runner != nil {
			active = s.runner.ActiveSession(physDev.UDID)
		}
		res := map[string]any{
			"teamId":   cfg.TeamID,
			"bundleId": cfg.BundleID,
			"certSha1": cfg.CertSHA1,
			"running":  active != nil,
		}
		if active != nil {
			res["udid"] = active.UDID
			res["port"] = active.Port
		}
		return emit(res, func() {
			state := "stopped"
			if active != nil {
				state = fmt.Sprintf("running (port %d)", active.Port)
			}
			fmt.Fprintf(out, "Runner: %s  team=%s  bundle=%s\n", state, cfg.TeamID, cfg.BundleID)
		})

	case "setup":
		if teamID == "" {
			return fail(errors.New("usage: posse ios runner setup --team <TEAM_ID> [--bundle <BUNDLE_ID>] [--cert <SHA1>]"))
		}
		if err := iosrunner.ValidateTeamID(teamID); err != nil {
			return fail(err)
		}
		if bundleID == "" {
			bundleID = iosrunner.DefaultBundleID(teamID)
		}
		if err := iosrunner.ValidateBundleID(bundleID); err != nil {
			return fail(err)
		}
		cfg := iosrunner.Config{TeamID: teamID, BundleID: bundleID, CertSHA1: certSHA1}
		if err := iosrunner.SaveConfig(dataDir, cfg); err != nil {
			return fail(err)
		}
		s.syncPhysicalRunnerBanner("")
		return emit(cfg, func() {
			fmt.Fprintf(out, "Saved Runner signing config: team=%s bundle=%s\n", cfg.TeamID, cfg.BundleID)
		})

	case "build":
		cfg, _ := iosrunner.LoadConfig(dataDir)
		if teamID != "" {
			cfg.TeamID = teamID
		}
		if bundleID != "" {
			cfg.BundleID = bundleID
		}
		if certSHA1 != "" {
			cfg.CertSHA1 = certSHA1
		}
		physDev, perr := s.resolvePhysicalIOSDevice(ctx, udid)
		if isManualControlError(perr) {
			return fail(perr)
		}
		res, err := iosrunner.Build(ctx, iosrunner.BuildSpec{
			DataDir:      dataDir,
			UDID:         physDev.UDID,
			TeamID:       cfg.TeamID,
			BundleID:     cfg.BundleID,
			CertSHA1:     cfg.CertSHA1,
			ForceRebuild: force,
		})
		if err != nil {
			return fail(err)
		}
		return emit(res, func() {
			tag := "built"
			if res.Cached {
				tag = "cached"
			}
			fmt.Fprintf(out, "Runner %s: %s (team=%s bundle=%s)\n", tag, res.XCTestRunPath, res.TeamID, res.BundleID)
		})

	case "start":
		physDev, err := s.resolvePhysicalIOSDevice(ctx, udid)
		if err != nil {
			return fail(err)
		}
		reused := s.runner != nil && s.runner.ActiveSession(physDev.UDID) != nil
		sess, err := s.ensurePhysicalRunner(ctx, physDev)
		if err != nil {
			return fail(err)
		}
		if reused {
			s.syncPhysicalRunnerBanner(sess.UDID)
		}
		return emit(map[string]any{"running": true, "udid": sess.UDID, "port": sess.Port, "teamId": sess.TeamID, "bundleId": sess.BundleID}, func() {
			fmt.Fprintf(out, "Runner ready on %s (127.0.0.1:%d)\n", sess.UDID, sess.Port)
		})

	case "stop":
		wantUDID := strings.TrimSpace(udid)
		if wantUDID == "" {
			// 未指定 -u 时：仅接入 1 台真机则精准停该设备，0 台或多台则停止全部会话（绝不调用 CloseAll 置死 Manager）。
			devs, _ := s.listUSBDevices(ctx)
			if len(devs) == 1 {
				targetUDID := devs[0].UDID
				if herr := checkIOSHold(ctx, targetUDID); herr != nil {
					return fail(herr)
				}
				wasActive := s.runner != nil && s.runner.ActiveSession(targetUDID) != nil
				if s.runner != nil {
					s.runner.StopSession(targetUDID)
				}
				if !wasActive {
					s.syncPhysicalRunnerBanner(targetUDID)
				}
				return emit(map[string]any{"running": false, "udid": targetUDID}, func() {
					fmt.Fprintf(out, "Stopped Posse Runner on %s\n", targetUDID)
				})
			}
			if herr := checkAnyIOSHold(ctx); herr != nil {
				return fail(herr)
			}
			if s.runner != nil {
				s.runner.StopAll()
			}
			s.syncPhysicalRunnerBanner("")
			return emit(map[string]any{"running": false}, func() {
				fmt.Fprintln(out, "Stopped all Posse Runner sessions")
			})
		}
		physDev, err := s.resolvePhysicalIOSDevice(ctx, wantUDID)
		if isManualControlError(err) {
			return fail(err)
		}
		targetUDID := physDev.UDID
		if err != nil {
			// 兼容真机刚拔线后按 UDID 停会话；若是拼错的不存在 UDID 则直接报错，绝不误杀其他真机。
			if s.runner == nil || (s.runner.ActiveSession(wantUDID) == nil && !s.runner.IsStarting(wantUDID)) {
				return fail(err)
			}
			targetUDID = wantUDID
		}
		if herr := checkIOSHold(ctx, targetUDID); herr != nil {
			return fail(herr)
		}
		wasActive := s.runner != nil && s.runner.ActiveSession(targetUDID) != nil
		if s.runner != nil {
			s.runner.StopSession(targetUDID)
		}
		if !wasActive {
			s.syncPhysicalRunnerBanner(targetUDID)
		}
		return emit(map[string]any{"running": false, "udid": targetUDID}, func() {
			fmt.Fprintf(out, "Stopped Posse Runner on %s\n", targetUDID)
		})

	default:
		return fail(fmt.Errorf("unknown runner action %q (use doctor|init|status|teams|setup|build|start|stop)", sub))
	}
}

func emitOutcomeUnknownJSON(err error) (string, bool) {
	var ou *outcomeUnknownError
	if !errors.As(err, &ou) {
		return "", false
	}
	ae := deviceui.NewActionError(deviceui.ErrCodeOutcomeUnknown, deviceui.PhaseExecute, deviceui.EffectUnknown, err.Error())
	return string(deviceui.MarshalErrorJSON(ae)), true
}
