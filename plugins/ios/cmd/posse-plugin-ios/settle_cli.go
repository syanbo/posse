package main

import (
	"context"
	"errors"
	"fmt"
	"image"
	"sort"
	"strings"
	"time"

	"posse/internal/deviceui"
	"posse/internal/plugin"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iosrunner"
	"posse/plugins/ios/internal/iossim"
)

const (
	defaultSimSettleMax        = 1500 * time.Millisecond
	defaultPhysSettleMax       = 1800 * time.Millisecond
	defaultSimUnchangedMin     = 450 * time.Millisecond
	defaultPhysUnchangedMin    = 650 * time.Millisecond
	defaultPhysTransitionFloor = 350 * time.Millisecond
	defaultSettleInitialWait   = 100 * time.Millisecond
	defaultSettlePollInterval  = 80 * time.Millisecond
	defaultVisualQuietWindow   = 120 * time.Millisecond
	defaultVisualQuietMaxWait  = 550 * time.Millisecond
	maxAllowedSettleDuration   = 5 * time.Second
)

// settleSpec 表示 --settle 的三态语义：
//   - Set=false：默认 Auto-Settle（使用默认上限）；
//   - Set=true, Duration=0：跳过停稳等待，立即抓单帧；
//   - Set=true, Duration>0：将 Duration 作为 Auto-Settle 的最大超时上限（稳了照样提前返回）。
type settleSpec struct {
	Set      bool
	Duration time.Duration
}

func parseSettleSpec(args []string, i *int) (settleSpec, bool, error) {
	arg := args[*i]
	var raw string
	switch {
	case arg == "--settle":
		if *i+1 >= len(args) {
			return settleSpec{}, true, errors.New("--settle requires a duration value (e.g. --settle 300ms, --settle 0, or --settle auto)")
		}
		*i++
		raw = args[*i]
	case strings.HasPrefix(arg, "--settle="):
		raw = strings.TrimPrefix(arg, "--settle=")
	default:
		return settleSpec{}, false, nil
	}
	trimmed := strings.TrimSpace(raw)
	if strings.EqualFold(trimmed, "auto") {
		return settleSpec{Set: false}, true, nil
	}
	if trimmed == "0" {
		return settleSpec{Set: true, Duration: 0}, true, nil
	}
	d, err := time.ParseDuration(trimmed)
	if err != nil || d < 0 {
		return settleSpec{}, true, fmt.Errorf("invalid --settle duration %q (use 0, auto, or a positive duration like 300ms or 1s)", raw)
	}
	return settleSpec{Set: true, Duration: d}, true, nil
}

// baselineObservationSignature 从 snapshotStore 读取动作前基线指纹（零额外采样）。
func (s *iosPluginServer) baselineObservationSignature(udid string) string {
	last := s.snapshotStore(udid).Last(0)
	if last == nil {
		return ""
	}
	return deviceui.ObservationSignature(last)
}

// observeIOSAXOnly 执行纯只读 AX 采样：不触发自动 Vision OCR，不写 snapshotStore，专供 Auto-Settle 轮询使用。
func (s *iosPluginServer) observeIOSAXOnly(ctx context.Context, tc iossim.Toolchain, udid string) (*deviceui.Observation, error) {
	if surf := s.findSurfaceByUDID(udid); surf != nil && surf.sess != nil {
		return surf.sess.Observe(ctx)
	}
	return iossim.ObserveHeadlessWithPool(ctx, tc, udid, s.hidPool)
}

// observePhysicalAXOnly 执行真机纯只读 AX 采样：不触发自动 Vision OCR，不写 snapshotStore。
// maxDepth 与 cli_physical.go 对齐为 24，避免 iOS 18+ SwiftUI 深层设置页在 16 层被截断为 partial=true。
func (s *iosPluginServer) observePhysicalAXOnly(ctx context.Context, dev iosdevice.Device) (*deviceui.Observation, bool, error) {
	sess, err := s.ensurePhysicalRunner(ctx, dev)
	if err != nil {
		return nil, false, err
	}
	resp, err := sess.Client.Observe(ctx, "", 24, 400)
	if err != nil {
		return nil, false, err
	}
	if resp.RootFrame.W > 0 && resp.RootFrame.H > 0 {
		sess.UpdateScreen(resp.RootFrame.W, resp.RootFrame.H, resp.Scale)
	}
	var physW, physH int
	if surf := s.findSurfaceByUDID(dev.UDID); surf != nil {
		surf.frameMu.RLock()
		physW, physH = surf.lastW, surf.lastH
		surf.frameMu.RUnlock()
	}
	obs := iosrunner.ToDeviceUIObservation(resp, physW, physH)
	return obs, resp.Partial, nil
}

// autoSettleSimulator 在写操作后等待模拟器 UI 树与画面视觉静默收敛，仅在最终稳定帧执行一次 snapshotStore.Save 与按需 OCR。
func (s *iosPluginServer) autoSettleSimulator(ctx context.Context, tc iossim.Toolchain, udid, baselineSig string, useOCR, skipOCR bool, spec settleSpec) (any, deviceui.SettleStats) {
	start := time.Now()
	stats := deviceui.SettleStats{}
	if ctx.Err() != nil {
		return nil, stats
	}

	// --settle 0：跳过停稳等待，立即抓单帧。
	if spec.Set && spec.Duration == 0 {
		f, obs, err := s.observeIOSWithPrivacy(ctx, tc, udid, useOCR && !skipOCR, skipOCR, deviceui.FilterOptions{})
		stats.Samples = 1
		stats.WaitedMs = int(time.Since(start).Milliseconds())
		if err != nil || obs == nil {
			return nil, stats
		}
		stats.Changed = baselineSig == "" || deviceui.ObservationSignature(obs) != baselineSig
		stats.Stable = true
		return f, stats
	}

	maxWait := defaultSimSettleMax
	if spec.Set && spec.Duration > 0 {
		maxWait = min(spec.Duration, maxAllowedSettleDuration)
	}
	deadline := start.Add(maxWait)

	// 复用投屏会话；无头模式下只打开一次轻量 Session（复用 HIDPool 显示器缓存），
	// 避免轮询中反复调用 ObserveHeadless 派生 simctl 子进程与重建 SimDeviceSet（单帧采样从 ~450ms 降至 ~35ms）。
	var sess *iossim.Session
	if surf := s.findSurfaceByUDID(udid); surf != nil && surf.sess != nil {
		sess = surf.sess
	} else if ownSess, serr := iossim.OpenSession(ctx, tc, udid, iossim.SessionOptions{
		MaxLongSide: 1280,
		HIDPool:     s.hidPool,
	}); serr == nil {
		defer ownSess.Close()
		sess = ownSess
	}

	observeAX := func() (*deviceui.Observation, error) {
		if sess != nil {
			return sess.Observe(ctx)
		}
		return s.observeIOSAXOnly(ctx, tc, udid)
	}
	waitVisualQuiet := func(quietWindow, rem time.Duration) bool {
		if sess != nil {
			return sess.WaitVisualQuiet(ctx, quietWindow, rem)
		}
		return s.waitSimulatorVisualQuiet(ctx, tc, udid, quietWindow, rem)
	}

	// 显式 --ocr 模式：轮询不重复跑 OCR，仅用视觉静默等待后再跑一次最终 OCR。
	if useOCR && !skipOCR {
		rem := time.Until(deadline)
		if rem > 0 {
			waitVisualQuiet(defaultVisualQuietWindow, rem)
		}
		f, obs, err := s.observeIOSWithPrivacy(ctx, tc, udid, true, skipOCR, deviceui.FilterOptions{})
		stats.Samples = 1
		stats.WaitedMs = int(time.Since(start).Milliseconds())
		if err != nil || obs == nil {
			return nil, stats
		}
		stats.Changed = baselineSig == "" || deviceui.ObservationSignature(obs) != baselineSig
		stats.Stable = true
		return f, stats
	}

	initWait := min(defaultSettleInitialWait, maxWait)
	if err := sleepCtx(ctx, initWait); err != nil {
		return nil, stats
	}

	minUnchanged := min(defaultSimUnchangedMin, maxWait)
	var prevObs, finalObs *deviceui.Observation
	visualWaited := false
	visualQuiet := false

	for {
		sampleStart := time.Now()
		obs, err := observeAX()
		if err == nil && obs != nil {
			stats.Samples++
			finalObs = obs
			curSig := deviceui.ObservationSignature(obs)
			if baselineSig != "" && curSig != baselineSig {
				stats.Changed = true
			}

			// 检测到结构变化，或无写前基线（首次操作）时，等待一次 IOSurface 视觉静默（覆盖 Core Animation Push/Sheet 转场）。
			// 上限钳制在 defaultVisualQuietMaxWait（550ms），避免滚动条渐隐、闪烁光标或动图吃光整段 settle 预算。
			if (stats.Changed || baselineSig == "") && !visualWaited {
				visualWaited = true
				if rem := min(time.Until(deadline), defaultVisualQuietMaxWait); rem > 40*time.Millisecond {
					visualQuiet = waitVisualQuiet(defaultVisualQuietWindow, rem)
					// 视觉停稳或达到视觉等待上限后补采一帧最新 AX，确保拿到终态树。
					if post, perr := observeAX(); perr == nil && post != nil {
						stats.Samples++
						prevObs = obs
						finalObs = post
						if baselineSig != "" && deviceui.ObservationSignature(post) != baselineSig {
							stats.Changed = true
						}
						// 仅在视觉确实静默（未超时）且前后 AX 树收敛时允许直接单步早退；
						// 若视觉因滚动条渐隐/动图超时，则留给主循环用连续两帧稳定 AX 收敛。
						if visualQuiet && deviceui.ObservationStable(prevObs, finalObs, deviceui.DefaultStabilityTolerancePx) &&
							(len(finalObs.Nodes) > 0 || time.Since(start) >= minUnchanged) {
							stats.Stable = true
							break
						}
						prevObs = finalObs
						if !time.Now().Before(deadline) {
							break
						}
						continue
					}
				}
			}

			// 连续两帧 AX 稳定判断（避免 0 节点空转场帧过早退出；已确认视觉静默后允许合法极简页 1..2 节点正常收敛；
			// 若视觉静默因滚动条淡出/光标闪烁超时，连续两帧 AX 坐标稳定仍允许在预算内正常收敛）。
			if prevObs != nil && deviceui.ObservationStable(prevObs, obs, deviceui.DefaultStabilityTolerancePx) {
				elapsed := time.Since(start)
				nonEmptyReady := len(obs.Nodes) > 2 || (visualQuiet && len(obs.Nodes) > 0) || (elapsed >= minUnchanged && (visualQuiet || len(obs.Nodes) > 0))
				if nonEmptyReady {
					// 若与动作前基线一致，等满最小观察窗防止异步跳转/延迟弹窗过早返回旧页。
					if baselineSig == "" || stats.Changed || elapsed >= minUnchanged {
						stats.Stable = true
						break
					}
				}
			}
			prevObs = obs
		}

		if !time.Now().Before(deadline) {
			break
		}
		// 动态轮询间隔：取基础间隔与上一帧耗时+30ms 中的合理值，避免慢设备高频打满。
		sampleCost := time.Since(sampleStart)
		gap := max(defaultSettlePollInterval, min(sampleCost+30*time.Millisecond, 180*time.Millisecond))
		if rem := time.Until(deadline); gap > rem {
			gap = rem
		}
		if err := sleepCtx(ctx, gap); err != nil {
			break
		}
	}

	stats.WaitedMs = int(time.Since(start).Milliseconds())
	if finalObs == nil {
		return nil, stats
	}
	if baselineSig == "" {
		stats.Changed = true
	}

	// 仅在最终稳定帧执行一次稀疏树 Vision OCR 融合与 snapshotStore.Save；残缺树禁止无脱敏 OCR。
	if !skipOCR && !finalObs.Partial && !iossim.HasFocusedPasswordField(finalObs) && len(finalObs.Nodes) < 3 {
		f, obs, err := s.observeIOSWithPrivacy(ctx, tc, udid, false, skipOCR, deviceui.FilterOptions{})
		if err == nil && obs != nil {
			return f, stats
		}
	}
	if !finalObs.Partial {
		s.snapshotStore(udid).Save(finalObs, 0)
	}
	filtered, err := deviceui.Filter(finalObs, deviceui.FilterOptions{})
	if err != nil {
		return nil, stats
	}
	return filtered, stats
}

func (s *iosPluginServer) waitSimulatorVisualQuiet(ctx context.Context, tc iossim.Toolchain, udid string, quietWindow, maxWait time.Duration) bool {
	if surf := s.findSurfaceByUDID(udid); surf != nil && surf.sess != nil {
		return surf.sess.WaitVisualQuiet(ctx, quietWindow, maxWait)
	}
	return iossim.WaitVisualQuietHeadless(ctx, tc, udid, quietWindow, maxWait)
}

// autoSettlePhysical 在真机写操作后执行带基线与 partial 过滤的 Auto-Settle，仅在最终稳定帧入库。
func (s *iosPluginServer) autoSettlePhysical(ctx context.Context, dev iosdevice.Device, baselineSig string, useOCR, suppressOCR bool, spec settleSpec) (any, deviceui.SettleStats) {
	start := time.Now()
	stats := deviceui.SettleStats{}
	if ctx.Err() != nil {
		return nil, stats
	}
	if suppressOCR {
		useOCR = false
	}

	if spec.Set && spec.Duration == 0 {
		f, obs, _, err := s.observePhysicalIOSWithPrivacy(ctx, dev, useOCR, suppressOCR, deviceui.FilterOptions{})
		stats.Samples = 1
		stats.WaitedMs = int(time.Since(start).Milliseconds())
		if err != nil || obs == nil {
			return nil, stats
		}
		stats.Changed = baselineSig == "" || deviceui.ObservationSignature(obs) != baselineSig
		stats.Stable = true
		return f, stats
	}

	maxWait := defaultPhysSettleMax
	if spec.Set && spec.Duration > 0 {
		maxWait = min(spec.Duration, maxAllowedSettleDuration)
	}
	deadline := start.Add(maxWait)

	if useOCR {
		if err := sleepCtx(ctx, min(300*time.Millisecond, maxWait)); err != nil {
			return nil, stats
		}
		f, obs, _, err := s.observePhysicalIOSWithPrivacy(ctx, dev, true, suppressOCR, deviceui.FilterOptions{})
		stats.Samples = 1
		stats.WaitedMs = int(time.Since(start).Milliseconds())
		if err != nil || obs == nil {
			return nil, stats
		}
		stats.Changed = baselineSig == "" || deviceui.ObservationSignature(obs) != baselineSig
		stats.Stable = true
		return f, stats
	}

	if err := sleepCtx(ctx, min(defaultSettleInitialWait, maxWait)); err != nil {
		return nil, stats
	}

	minUnchanged := min(defaultPhysUnchangedMin, maxWait)
	transitionFloor := min(defaultPhysTransitionFloor, maxWait)
	var prevObs, finalObs *deviceui.Observation
	finalPartial := false
	visualWaited := false
	visualQuiet := false
	surf := s.findSurfaceByUDID(dev.UDID)
	hasVisualStream := surf != nil && surf.physical && surf.physCap != nil

	for {
		sampleStart := time.Now()
		obs, partial, err := s.observePhysicalAXOnly(ctx, dev)
		if err == nil && obs != nil {
			stats.Samples++
			// 仅用非 partial 帧参与判稳，避免不完整快照污染判据与 ref 索引。
			if !partial {
				finalObs = obs
				finalPartial = false
				curSig := deviceui.ObservationSignature(obs)
				if baselineSig != "" && curSig != baselineSig {
					stats.Changed = true
				}
				// 真机有投屏流时，在检测到变化或无基线时等待低分像素差分静默（上限 550ms，避免动图/滚动条渐隐耗尽预算）。
				if hasVisualStream && (stats.Changed || baselineSig == "") && !visualWaited {
					visualWaited = true
					if rem := min(time.Until(deadline), defaultVisualQuietMaxWait); rem > 40*time.Millisecond {
						visualQuiet = waitPhysicalSurfaceVisualQuiet(ctx, surf, defaultVisualQuietWindow, rem)
						if post, postPartial, perr := s.observePhysicalAXOnly(ctx, dev); perr == nil && post != nil && !postPartial {
							stats.Samples++
							prevObs = obs
							finalObs = post
							if baselineSig != "" && deviceui.ObservationSignature(post) != baselineSig {
								stats.Changed = true
							}
							if visualQuiet && deviceui.ObservationStable(prevObs, finalObs, deviceui.DefaultStabilityTolerancePx) &&
								(len(finalObs.Nodes) > 0 || time.Since(start) >= minUnchanged) {
								stats.Stable = true
								break
							}
							prevObs = finalObs
							if !time.Now().Before(deadline) {
								break
							}
							continue
						}
					}
				}
				if prevObs != nil && deviceui.ObservationStable(prevObs, obs, deviceui.DefaultStabilityTolerancePx) {
					elapsed := time.Since(start)
					// 无投屏流或视觉因动图/滚动条渐隐超时时，至少满足转场安全下限（350ms）后再允许由连续稳定 AX 收敛。
					transitionReady := (hasVisualStream && visualQuiet) || elapsed >= transitionFloor
					nonEmptyReady := len(obs.Nodes) > 2 || (len(obs.Nodes) > 0 && elapsed >= transitionFloor) || (elapsed >= minUnchanged)
					if transitionReady && nonEmptyReady && (baselineSig == "" || stats.Changed || elapsed >= minUnchanged) {
						stats.Stable = true
						break
					}
				}
				prevObs = obs
			} else if finalObs == nil {
				finalObs = obs
				finalPartial = true
			}
		}

		if !time.Now().Before(deadline) {
			break
		}
		sampleCost := time.Since(sampleStart)
		gap := max(defaultSettlePollInterval, min(sampleCost+40*time.Millisecond, 220*time.Millisecond))
		if rem := time.Until(deadline); gap > rem {
			gap = rem
		}
		if err := sleepCtx(ctx, gap); err != nil {
			break
		}
	}

	stats.WaitedMs = int(time.Since(start).Milliseconds())
	if finalObs == nil {
		return nil, stats
	}
	if baselineSig == "" {
		stats.Changed = true
	}

	// 稀疏树（<4 节点）或需要 OCR 融合时仅对最终完整帧跑一次完整观察；残缺快照禁止跑 OCR。
	if !suppressOCR && !finalPartial && !finalObs.Partial && !iossim.HasFocusedPasswordField(finalObs) && len(finalObs.Nodes) < 4 {
		f, obs, _, err := s.observePhysicalIOSWithPrivacy(ctx, dev, false, suppressOCR, deviceui.FilterOptions{})
		if err == nil && obs != nil {
			return f, stats
		}
	}
	if !finalPartial {
		s.snapshotStore(dev.UDID).Save(finalObs, 0)
	}
	filtered, err := deviceui.Filter(finalObs, deviceui.FilterOptions{})
	if err != nil {
		return nil, stats
	}
	return filtered, stats
}

// waitPhysicalSurfaceVisualQuiet 通过采样真机投屏帧的 16x16 量化像素指纹判断画面是否已静止 quietWindow。
func waitPhysicalSurfaceVisualQuiet(ctx context.Context, surf *iosSurface, quietWindow, maxWait time.Duration) bool {
	if surf == nil || maxWait <= 0 {
		return false
	}
	if quietWindow <= 0 {
		quietWindow = defaultVisualQuietWindow
	}
	sample := func() (uint64, bool) {
		surf.frameMu.RLock()
		defer surf.frameMu.RUnlock()
		if surf.lastNV12 != nil && surf.lastNV12.Width > 0 && surf.lastNV12.Height > 0 {
			return nv12SampleHash(surf.lastNV12), true
		}
		if surf.lastFrame != nil {
			return frameSampleHash(surf.lastFrame), true
		}
		return 0, false
	}
	prevHash, ok := sample()
	if !ok {
		return false
	}
	lastChange := time.Now()
	deadline := lastChange.Add(maxWait)
	ticker := time.NewTicker(30 * time.Millisecond)
	defer ticker.Stop()
	for {
		now := time.Now()
		h, ok := sample()
		if ok && h != prevHash {
			prevHash = h
			lastChange = now
		}
		if now.Sub(lastChange) >= quietWindow {
			return true
		}
		if !now.Before(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func frameSampleHash(img *image.RGBA) uint64 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return 0
	}
	const grid = 16
	// FNV-1a 64-bit，像素 RGB 右移 4 位量化以容忍视频编码轻微噪点。
	var hash uint64 = 14695981039346656037
	for gy := range grid {
		y := b.Min.Y + (gy*h)/grid + h/(grid*2)
		if y >= b.Max.Y {
			y = b.Max.Y - 1
		}
		for gx := range grid {
			x := b.Min.X + (gx*w)/grid + w/(grid*2)
			if x >= b.Max.X {
				x = b.Max.X - 1
			}
			off := img.PixOffset(x, y)
			if off+2 >= len(img.Pix) {
				continue
			}
			r := img.Pix[off] >> 4
			g := img.Pix[off+1] >> 4
			bl := img.Pix[off+2] >> 4
			hash ^= uint64(r)<<8 | uint64(g)<<4 | uint64(bl)
			hash *= 1099511628211
		}
	}
	return hash
}

func nv12SampleHash(f *plugin.NV12Frame) uint64 {
	if f == nil || f.Width <= 0 || f.Height <= 0 {
		return 0
	}
	yPlane := f.YPlane()
	uvPlane := f.UVPlane()
	if len(yPlane) == 0 || len(uvPlane) == 0 {
		return 0
	}
	const grid = 16
	var hash uint64 = 14695981039346656037
	for gy := range grid {
		y := (gy*f.Height)/grid + f.Height/(grid*2)
		if y >= f.Height {
			y = f.Height - 1
		}
		uvRow := (y / 2) * f.UVStride
		yRow := y * f.YStride
		for gx := range grid {
			x := (gx*f.Width)/grid + f.Width/(grid*2)
			if x >= f.Width {
				x = f.Width - 1
			}
			yOff := yRow + x
			uvOff := uvRow + (x/2)*2
			if yOff >= len(yPlane) || uvOff+1 >= len(uvPlane) {
				continue
			}
			yv := yPlane[yOff] >> 4
			cb := uvPlane[uvOff] >> 4
			cr := uvPlane[uvOff+1] >> 4
			hash ^= uint64(yv)<<8 | uint64(cb)<<4 | uint64(cr)
			hash *= 1099511628211
		}
	}
	return hash
}

// rankTextMatchNodes 对同名匹配结果做稳定排序：未遮挡 > 被遮挡，可用 > disabled。
func rankTextMatchNodes(nodes []deviceui.Node) []deviceui.Node {
	if len(nodes) <= 1 {
		return nodes
	}
	score := func(n deviceui.Node) int {
		s := 0
		if n.HasTrait("occluded") {
			s += 2
		}
		if n.HasTrait("disabled") {
			s += 1
		}
		return s
	}
	out := append([]deviceui.Node(nil), nodes...)
	sort.SliceStable(out, func(i, j int) bool {
		return score(out[i]) < score(out[j])
	})
	return out
}
