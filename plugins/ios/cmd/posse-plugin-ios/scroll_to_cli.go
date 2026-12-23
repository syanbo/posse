package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"strconv"
	"strings"
	"time"

	"posse/internal/deviceui"
	"posse/plugins/ios/internal/iosdevice"
	"posse/plugins/ios/internal/iosrunner"
	"posse/plugins/ios/internal/iossim"
)

const (
	defaultScrollToMaxScrolls = 8
	maxScrollToMaxScrolls     = 25
)

type scrollToOptions struct {
	UDID       string
	Query      string
	Condition  *deviceui.Condition
	Direction  string // 内容浏览方向：down（默认）、up、left、right
	MaxScrolls int
	Tap        bool
	Index      int
	UseOCR     bool
	SkipOCR    bool
	NoObserve  bool
	Settle     settleSpec
}

func parseScrollToArgs(args []string) (scrollToOptions, error) {
	opts := scrollToOptions{
		Direction:  "down",
		MaxScrolls: defaultScrollToMaxScrolls,
	}
	var pos []string
	for i := 0; i < len(args); i++ {
		if sp, ok, err := parseSettleSpec(args, &i); ok {
			if err != nil {
				return opts, err
			}
			opts.Settle = sp
			continue
		}
		switch args[i] {
		case "-u", "--udid":
			if i+1 >= len(args) {
				return opts, errors.New("--udid requires a value")
			}
			i++
			opts.UDID = args[i]
		case "--direction", "--dir", "--toward":
			if i+1 >= len(args) {
				return opts, errors.New("--direction requires one of down|up|left|right")
			}
			i++
			d, err := normalizeScrollToDirection(args[i])
			if err != nil {
				return opts, err
			}
			opts.Direction = d
		case "--max-scrolls":
			if i+1 >= len(args) {
				return opts, errors.New("--max-scrolls requires a positive integer")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 || n > maxScrollToMaxScrolls {
				return opts, fmt.Errorf("invalid --max-scrolls %q (use 0..%d)", args[i], maxScrollToMaxScrolls)
			}
			opts.MaxScrolls = n
		case "--tap":
			opts.Tap = true
		case "--index":
			if i+1 >= len(args) {
				return opts, errors.New("--index requires a non-negative integer")
			}
			i++
			n, err := strconv.Atoi(args[i])
			if err != nil || n < 0 {
				return opts, fmt.Errorf("invalid --index %q", args[i])
			}
			opts.Index = n
		case "--ocr":
			opts.UseOCR = true
		case "--no-observe":
			opts.NoObserve = true
		default:
			if strings.HasPrefix(args[i], "-") {
				return opts, fmt.Errorf("unknown scroll-to flag %q", args[i])
			}
			pos = append(pos, args[i])
		}
	}
	if len(pos) == 0 {
		return opts, errors.New("usage: posse ios scroll-to <text|condition> [-u UDID] [--direction down|up|left|right] [--max-scrolls 8] [--tap] [--index 0] [--ocr]")
	}
	rawTarget := strings.TrimSpace(strings.Join(pos, " "))
	if looksLikeConditionSpec(rawTarget) {
		cond, err := parseIOSWaitCondition(rawTarget)
		if err != nil {
			return opts, err
		}
		opts.Condition = &cond
		opts.Query = rawTarget
	} else {
		opts.Query = rawTarget
	}
	return opts, nil
}

func looksLikeConditionSpec(spec string) bool {
	for _, prefix := range []string{"text=", "label=", "id=", "type=", "trait="} {
		if strings.HasPrefix(spec, prefix) {
			return true
		}
	}
	return false
}

func normalizeScrollToDirection(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "down", "end":
		return "down", nil
	case "up", "start":
		return "up", nil
	case "right":
		return "right", nil
	case "left":
		return "left", nil
	default:
		return "", fmt.Errorf("invalid scroll direction %q (use down|up|left|right)", raw)
	}
}

// scrollToFingerDirection 返回内容浏览方向对应的手指滑动方向（供回显与拖动坐标计算）。
func scrollToFingerDirection(dir string) string {
	switch dir {
	case "down":
		return "up"
	case "up":
		return "down"
	case "right":
		return "left"
	case "left":
		return "right"
	default:
		return "up"
	}
}

// deterministicScrollSegment 根据内容浏览方向与安全区域计算 50% 跨度确定性拖动起止点，
// 自动避开左右返回手势（15%）与顶部/底部系统手势（20%），防止误触发下拉刷新或系统手势。
func deterministicScrollSegment(obs *deviceui.Observation, w, h int, dir string) (x1, y1, x2, y2 int) {
	if obs != nil && obs.Width > 0 && obs.Height > 0 {
		w, h = obs.Width, obs.Height
	}
	left, top, right, bottom := 0, 0, w, h
	// 若存在明确的 scrollable/list 容器且面积足够大，优先限定在该容器内部拖动（兼容底部列表与分栏布局）。
	if obs != nil {
		bestArea := 0
		for _, n := range obs.AllNodes {
			if n.Type == "list" || n.HasTrait("scrollable") {
				r := n.Bounds
				area := (r.Right - r.Left) * (r.Bottom - r.Top)
				if area > bestArea && (r.Right-r.Left) >= w/3 && (r.Bottom-r.Top) >= h/4 {
					bestArea = area
					left, top, right, bottom = r.Left, r.Top, r.Right, r.Bottom
				}
			}
		}
	}
	cw := right - left
	ch := bottom - top
	cx := left + cw/2
	cy := top + ch/2
	// 安全边界基于目标容器自身内缩 15%，仅以外层真实屏幕系统手势区（顶 12%、底 90% Home 条、左右 8% 侧滑返回）兜底钳制，
	// 绝不在底部半屏 Sheet 或侧边分栏中跳回全屏中心导致拖出容器外。
	screenSafeTop := int(math.Round(float64(h) * 0.12))
	screenSafeBottom := int(math.Round(float64(h) * 0.90))
	screenSafeLeft := int(math.Round(float64(w) * 0.08))
	screenSafeRight := int(math.Round(float64(w) * 0.92))

	safeTop := max(top+ch*15/100, screenSafeTop)
	safeBottom := min(bottom-ch*15/100, screenSafeBottom)
	if safeBottom <= safeTop+32 {
		safeTop = max(top+16, 0)
		safeBottom = min(bottom-16, h)
	}
	spanY := (safeBottom - safeTop) * 65 / 100
	midY := (safeTop + safeBottom) / 2

	safeLeft := max(left+cw*15/100, screenSafeLeft)
	safeRight := min(right-cw*15/100, screenSafeRight)
	if safeRight <= safeLeft+32 {
		safeLeft = max(left+16, 0)
		safeRight = min(right-16, w)
	}
	spanX := (safeRight - safeLeft) * 65 / 100
	midX := (safeLeft + safeRight) / 2

	switch dir {
	case "up":
		// 向上看更早内容：手指从上往下轻拖（起点避开顶部防止误触下拉刷新）。
		return cx, midY - spanY/2, cx, midY + spanY/2
	case "right":
		return midX + spanX/2, cy, midX - spanX/2, cy
	case "left":
		return midX - spanX/2, cy, midX + spanX/2, cy
	default: // "down"
		return cx, midY + spanY/2, cx, midY - spanY/2
	}
}

func matchScrollToNodes(obs *deviceui.Observation, opts scrollToOptions) []deviceui.Node {
	if obs == nil {
		return nil
	}
	var raw []deviceui.Node
	if opts.Condition != nil {
		for _, n := range obs.Nodes {
			if opts.Condition.Matches(n, obs.ForegroundPackage) {
				raw = append(raw, n)
			}
		}
		raw = rankTextMatchNodes(raw)
	} else {
		raw = findTextMatchNodes(obs, opts.Query)
	}
	// 过滤真机 UITableView 在视口之外预加载的离屏单元格（中心点超出 [0, Width]×[0, Height]），
	// 确保 scroll-to 先将其滚入可见区域再返回或点击。
	if obs.Width <= 0 || obs.Height <= 0 || len(raw) == 0 {
		return raw
	}
	visible := make([]deviceui.Node, 0, len(raw))
	for _, n := range raw {
		c := n.Bounds.Center()
		if c.X >= 0 && c.X <= obs.Width && c.Y >= 0 && c.Y <= obs.Height {
			visible = append(visible, n)
		}
	}
	return visible
}

type scrollToResult struct {
	Found           bool                  `json:"found"`
	Tapped          bool                  `json:"tapped,omitempty"`
	Scrolls         int                   `json:"scrolls"`
	Direction       string                `json:"direction"`
	FingerDirection string                `json:"fingerDirection"`
	Method          string                `json:"method,omitempty"`
	Partial         bool                  `json:"partial,omitempty"`
	Target          *deviceui.Node        `json:"target,omitempty"`
	Settle          *deviceui.SettleStats `json:"settle,omitempty"`
	Observation     any                   `json:"observation,omitempty"`
	Reason          string                `json:"reason,omitempty"`
	PreTapSig       string                `json:"-"`
}

func (s *iosPluginServer) executeScrollToSimulator(ctx context.Context, tc iossim.Toolchain, udid string, opts scrollToOptions, existingSess *iossim.Session) (scrollToResult, error) {
	fingerDir := scrollToFingerDirection(opts.Direction)
	res := scrollToResult{
		Direction:       opts.Direction,
		FingerDirection: fingerDir,
	}

	// 复用调用方已打开的会话（如 batch）或当前投屏会话；无头独立执行时在循环外只开一次轻量会话，避免每步重复 OpenSession。
	sess := existingSess
	var ownSess *iossim.Session
	if sess == nil {
		if surf := s.findSurfaceByUDID(udid); surf != nil && surf.sess != nil {
			sess = surf.sess
		} else {
			var serr error
			ownSess, serr = iossim.OpenSession(ctx, tc, udid, iossim.SessionOptions{
				MaxLongSide: 1280,
				HIDPool:     s.hidPool,
			})
			if serr != nil {
				return res, serr
			}
			defer ownSess.Close()
			sess = ownSess
		}
	}

	var prevSig string
	unchanged := 0
	nudgedOccluded := false

	for step := 0; step <= opts.MaxScrolls; step++ {
		filtered, obs, err := s.observeIOSWithPrivacy(ctx, tc, udid, opts.UseOCR && !opts.SkipOCR, opts.SkipOCR, deviceui.FilterOptions{})
		if err != nil {
			return res, err
		}
		matches := matchScrollToNodes(obs, opts)
		if opts.Index >= 0 && opts.Index < len(matches) {
			target := matches[opts.Index]
			// 若命中节点被前景浮层/搜索框遮挡，最多执行一次朝屏幕中心方向的轻幅确定性微调，避免对列表末尾吸底遮挡项空滑死循环。
			if target.HasTrait("occluded") && !nudgedOccluded && step < opts.MaxScrolls {
				nudgedOccluded = true
				nudgeDir := opts.Direction
				if obs.Height > 0 {
					if target.Bounds.Center().Y < obs.Height/2 {
						nudgeDir = "up"
					} else {
						nudgeDir = "down"
					}
				}
				_ = s.performSimDeterministicNudge(ctx, tc, udid, sess, obs, nudgeDir)
				continue
			}
			res.Found = true
			res.Scrolls = step
			res.Target = &target
			if opts.Tap {
				baseSig := deviceui.ObservationSignature(obs)
				res.PreTapSig = baseSig
				pt := target.Bounds.Center()
				w, h := s.resolveSimulatorPhysicalSize(udid, sess, s.findSurfaceByUDID(udid))
				if obs.Width > 0 && obs.Height > 0 {
					w, h = obs.Width, obs.Height
				}
				startNs := time.Now().UnixNano()
				s.notifyIOSPointCursor(udid, "tap", pt.X, pt.Y, w, h, 0)
				if err := performIOSTap(ctx, sess, pt, w, h, false, false); err != nil {
					return res, err
				}
				s.recordActionMarker(udid, "tap", fmt.Sprintf("%d,%d", pt.X, pt.Y), "iossim", startNs, time.Now().UnixNano())
				res.Tapped = true
				if !opts.NoObserve {
					postObs, st := s.autoSettleSimulator(ctx, tc, udid, baseSig, opts.UseOCR && !opts.SkipOCR, opts.SkipOCR, opts.Settle)
					res.Observation = postObs
					res.Settle = &st
				}
			} else {
				res.Observation = filtered
			}
			return res, nil
		}

		curSig := deviceui.ObservationSignature(obs)
		if step > 0 {
			if curSig == prevSig {
				// 疑似触底时若存在加载指示器，先等待分页加载最多 1.5s 再复核。
				if deviceui.IsLoadingIndicator(obs) {
					if err := s.waitLoadingFinishSim(ctx, tc, udid, 1500*time.Millisecond); err == nil {
						if _, obs2, oerr := s.observeIOSWithPrivacy(ctx, tc, udid, opts.UseOCR && !opts.SkipOCR, opts.SkipOCR, deviceui.FilterOptions{}); oerr == nil && obs2 != nil {
							if m2 := matchScrollToNodes(obs2, opts); opts.Index < len(m2) {
								step--
								continue
							}
							curSig = deviceui.ObservationSignature(obs2)
						}
					}
				}
				if curSig == prevSig {
					unchanged++
					if unchanged >= 2 {
						res.Scrolls = step
						res.Reason = "end_reached"
						return res, fmt.Errorf("element %q not found: reached end of scrollable content after %d scrolls (reason=end_reached)", opts.Query, step)
					}
				} else {
					unchanged = 0
				}
			} else {
				unchanged = 0
			}
		}
		prevSig = curSig

		if step == opts.MaxScrolls {
			res.Scrolls = step
			res.Reason = "max_scrolls"
			return res, fmt.Errorf("element %q not found after %d scrolls (reason=max_scrolls)", opts.Query, step)
		}

		// 执行单步滚动：优先使用模拟器原生 AXScroll*ByPage（零惯性、不触发下拉刷新），不可用时回退确定性零速拖动。
		invoked, hasOppositeAxis, perr := sess.ScrollPageAX(ctx, opts.Direction)
		if perr != nil {
			return res, perr
		}
		var hitNativeEnd bool
		if invoked {
			res.Method = "ax_page"
		} else if hasOppositeAxis && res.Method == "ax_page" {
			// 仅当原生 ax_page 曾在该列表上生效且同轴反向动作仍在、目标方向被 iOS 移除时，判定原生列表已触底/触顶；
			// 若 step==0 从未成功过 ax_page（例如混合/横向/WebView 页面），允许回退到 deterministic_drag。
			hitNativeEnd = true
		} else {
			res.Method = "deterministic_drag"
			w, h := s.resolveSimulatorPhysicalSize(udid, sess, s.findSurfaceByUDID(udid))
			if obs != nil && obs.Width > 0 && obs.Height > 0 {
				w, h = obs.Width, obs.Height
			}
			x1, y1, x2, y2 := deterministicScrollSegment(obs, w, h, opts.Direction)
			s.notifyIOSSwipeCursor(udid, x1, y1, x2, y2, w, h, 380)
			if err := sess.DeterministicDragUI(ctx, x1, y1, x2, y2, w, h, 12); err != nil {
				return res, err
			}
		}

		if hitNativeEnd {
			if deviceui.IsLoadingIndicator(obs) {
				_ = s.waitLoadingFinishSim(ctx, tc, udid, 1500*time.Millisecond)
				if _, obs2, oerr := s.observeIOSWithPrivacy(ctx, tc, udid, opts.UseOCR && !opts.SkipOCR, opts.SkipOCR, deviceui.FilterOptions{}); oerr == nil && obs2 != nil {
					if m2 := matchScrollToNodes(obs2, opts); opts.Index < len(m2) {
						continue
					}
					// 分页加载完成后新内容常位于当前视口下方：尝试再次原生翻页或检测签名变化后继续滚动。
					if retried, _, rerr := sess.ScrollPageAX(ctx, opts.Direction); rerr == nil && retried {
						_, _ = s.autoSettleSimulator(ctx, tc, udid, deviceui.ObservationSignature(obs2), false, true, settleSpec{Set: true, Duration: 850 * time.Millisecond})
						continue
					}
					if deviceui.ObservationSignature(obs2) != curSig {
						continue
					}
				}
			}
			res.Scrolls = step
			res.Reason = "end_reached"
			return res, fmt.Errorf("element %q not found: reached end of scrollable list after %d scrolls (reason=end_reached)", opts.Query, step)
		}

		// 等待本步滚动视觉与 AX 停稳再检查下一帧。
		_, _ = s.autoSettleSimulator(ctx, tc, udid, curSig, false, true, settleSpec{Set: true, Duration: 850 * time.Millisecond})
	}
	res.Reason = "max_scrolls"
	return res, fmt.Errorf("element %q not found (reason=max_scrolls)", opts.Query)
}

func (s *iosPluginServer) performSimDeterministicNudge(ctx context.Context, tc iossim.Toolchain, udid string, sess *iossim.Session, obs *deviceui.Observation, dir string) error {
	w, h := s.resolveSimulatorPhysicalSize(udid, sess, s.findSurfaceByUDID(udid))
	if obs != nil && obs.Width > 0 && obs.Height > 0 {
		w, h = obs.Width, obs.Height
	}
	x1, y1, x2, y2 := deterministicScrollSegment(obs, w, h, dir)
	// 短幅微调：跨度减半
	mx2 := x1 + (x2-x1)/2
	my2 := y1 + (y2-y1)/2
	if err := sess.DeterministicDragUI(ctx, x1, y1, mx2, my2, w, h, 8); err != nil {
		return err
	}
	_, _ = s.autoSettleSimulator(ctx, tc, udid, deviceui.ObservationSignature(obs), false, true, settleSpec{Set: true, Duration: 450 * time.Millisecond})
	return nil
}

func (s *iosPluginServer) waitLoadingFinishSim(ctx context.Context, tc iossim.Toolchain, udid string, maxWait time.Duration) error {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		if err := sleepCtx(ctx, 250*time.Millisecond); err != nil {
			return err
		}
		obs, err := s.observeIOSAXOnly(ctx, tc, udid)
		if err == nil && obs != nil && !deviceui.IsLoadingIndicator(obs) {
			return nil
		}
	}
	return nil
}

func (s *iosPluginServer) executeScrollToPhysical(ctx context.Context, dev iosdevice.Device, opts scrollToOptions) (scrollToResult, error) {
	fingerDir := scrollToFingerDirection(opts.Direction)
	res := scrollToResult{
		Direction:       opts.Direction,
		FingerDirection: fingerDir,
		Method:          "deterministic_drag",
	}
	sess, err := s.ensurePhysicalRunner(ctx, dev)
	if err != nil {
		return res, err
	}

	var prevSig string
	unchanged := 0

	for step := 0; step <= opts.MaxScrolls; step++ {
		filtered, obs, partial, err := s.observePhysicalIOSWithPrivacy(ctx, dev, opts.UseOCR && !opts.SkipOCR, opts.SkipOCR, deviceui.FilterOptions{})
		if err != nil {
			return res, err
		}
		matches := matchScrollToNodes(obs, opts)
		if opts.Index >= 0 && opts.Index < len(matches) {
			// 若命中帧是 partial 快照且不立即点击，补采一次完整帧以确保 snapshotStore 入库供下一步 tap eN 使用。
			if partial && !opts.Tap {
				if sleepCtx(ctx, 120*time.Millisecond) == nil {
					if f2, obs2, p2, err2 := s.observePhysicalIOSWithPrivacy(ctx, dev, opts.UseOCR && !opts.SkipOCR, opts.SkipOCR, deviceui.FilterOptions{}); err2 == nil && obs2 != nil && !p2 {
						if m2 := matchScrollToNodes(obs2, opts); opts.Index < len(m2) {
							filtered, obs, partial, matches = f2, obs2, p2, m2
						}
					}
				}
			}
			target := matches[opts.Index]
			res.Found = true
			res.Scrolls = step
			res.Partial = partial
			res.Target = &target
			if opts.Tap {
				baseSig := deviceui.ObservationSignature(obs)
				res.PreTapSig = baseSig
				pt := target.Bounds.Center()
				rw, rh := obs.Width, obs.Height
				if rw <= 0 || rh <= 0 {
					rw, rh = s.physicalFrameDimensions(dev.UDID, sess)
				}
				s.notifyIOSPointCursor(dev.UDID, "tap", pt.X, pt.Y, rw, rh, 0)
				lx, ly := physPixelToLogical(pt, rw, rh, sess)
				if err := sess.Client.Tap(ctx, lx, ly, false); err != nil {
					return res, wrapPhysicalWriteErr(ctx, err)
				}
				res.Tapped = true
				if !opts.NoObserve {
					postObs, st := s.autoSettlePhysical(ctx, dev, baseSig, opts.UseOCR && !opts.SkipOCR, opts.SkipOCR, opts.Settle)
					res.Observation = postObs
					res.Settle = &st
				}
			} else {
				res.Observation = filtered
			}
			return res, nil
		}

		curSig := deviceui.ObservationSignature(obs)
		if step > 0 {
			if curSig == prevSig {
				if deviceui.IsLoadingIndicator(obs) {
					deadline := time.Now().Add(1500 * time.Millisecond)
					for time.Now().Before(deadline) {
						if err := sleepCtx(ctx, 250*time.Millisecond); err != nil {
							break
						}
						if obsL, _, lerr := s.observePhysicalAXOnly(ctx, dev); lerr == nil && obsL != nil && !deviceui.IsLoadingIndicator(obsL) {
							break
						}
					}
					if _, obs2, _, oerr := s.observePhysicalIOSWithPrivacy(ctx, dev, opts.UseOCR && !opts.SkipOCR, opts.SkipOCR, deviceui.FilterOptions{}); oerr == nil && obs2 != nil {
						if m2 := matchScrollToNodes(obs2, opts); opts.Index < len(m2) {
							step--
							continue
						}
						curSig = deviceui.ObservationSignature(obs2)
					}
				}
				if curSig == prevSig {
					unchanged++
					if unchanged >= 2 {
						res.Scrolls = step
						res.Reason = "end_reached"
						return res, fmt.Errorf("element %q not found: reached end of scrollable content after %d scrolls (reason=end_reached)", opts.Query, step)
					}
				} else {
					unchanged = 0
				}
			} else {
				unchanged = 0
			}
		}
		prevSig = curSig

		if step == opts.MaxScrolls {
			res.Scrolls = step
			res.Reason = "max_scrolls"
			return res, fmt.Errorf("element %q not found after %d scrolls (reason=max_scrolls)", opts.Query, step)
		}

		rw, rh := obs.Width, obs.Height
		if rw <= 0 || rh <= 0 {
			rw, rh = s.physicalFrameDimensions(dev.UDID, sess)
		}
		x1, y1, x2, y2 := deterministicScrollSegment(obs, rw, rh, opts.Direction)
		s.notifyIOSSwipeCursor(dev.UDID, x1, y1, x2, y2, rw, rh, 500)
		lx1, ly1 := physPixelToLogical(image.Pt(x1, y1), rw, rh, sess)
		lx2, ly2 := physPixelToLogical(image.Pt(x2, y2), rw, rh, sess)
		pts := buildDeterministicDragPath(lx1, ly1, lx2, ly2, 10, 420)
		if err := sess.Client.DragPath(ctx, pts); err != nil {
			res.Scrolls = step
			return res, wrapPhysicalWriteErr(ctx, err)
		}
		_, _ = s.autoSettlePhysical(ctx, dev, curSig, false, true, settleSpec{Set: true, Duration: 750 * time.Millisecond})
	}
	res.Reason = "max_scrolls"
	return res, fmt.Errorf("element %q not found (reason=max_scrolls)", opts.Query)
}

// buildDeterministicDragPath 构造带终点零速驻留的真机 DragPath 轨迹，避免松手惯性滑过目标。
func buildDeterministicDragPath(x1, y1, x2, y2 float64, steps, moveMs int) []iosrunner.PathPoint {
	if steps < 4 {
		steps = 10
	}
	if moveMs < 100 {
		moveMs = 420
	}
	pts := make([]iosrunner.PathPoint, 0, steps+3)
	for i := 0; i <= steps; i++ {
		f := float64(i) / float64(steps)
		pts = append(pts, iosrunner.PathPoint{
			X:   x1 + (x2-x1)*f,
			Y:   y1 + (y2-y1)*f,
			TMs: i * moveMs / steps,
		})
	}
	// 终点驻留 2 帧消除惯性速度。
	pts = append(pts,
		iosrunner.PathPoint{X: x2, Y: y2, TMs: moveMs + 40},
		iosrunner.PathPoint{X: x2, Y: y2, TMs: moveMs + 80},
	)
	return pts
}

func (s *iosPluginServer) runScrollToCLI(ctx context.Context, tc iossim.Toolchain, requireSimToolchain func() bool, tcErr error, rest []string, emit func(any, func()) int, fail func(error) int, out *bytes.Buffer) int {
	opts, err := parseScrollToArgs(rest)
	if err != nil {
		return fail(err)
	}
	anyDev, err := s.resolveAnyIOSDevice(ctx, opts.UDID)
	if err != nil {
		return fail(err)
	}
	var res scrollToResult
	if anyDev.Physical {
		res, err = s.executeScrollToPhysical(ctx, anyDev.PhysDev, opts)
	} else {
		if !requireSimToolchain() {
			return fail(tcErr)
		}
		res, err = s.executeScrollToSimulator(ctx, tc, anyDev.SimDev.UDID, opts, nil)
	}
	if err != nil {
		return fail(err)
	}
	return emit(res, func() {
		if f, ok := res.Observation.(deviceui.FilteredObservation); ok {
			fmt.Fprint(out, deviceui.FormatText(f))
			return
		}
		fmt.Fprintf(out, "Found %q after %d scroll(s) (direction=%s, finger=%s, method=%s)\n",
			opts.Query, res.Scrolls, res.Direction, res.FingerDirection, res.Method)
	})
}
