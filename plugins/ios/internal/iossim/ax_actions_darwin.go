//go:build darwin

package iossim

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/objc"
	"posse/internal/deviceui"
)

// LastFrameTime 返回投屏会话最近一次收到 IOSurface 帧回调的时间（未收到则返回零值）。
func (s *Session) LastFrameTime() time.Time {
	if s == nil {
		return time.Time{}
	}
	ns := s.lastFrameNs.Load()
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns)
}

// WaitVisualQuiet 等待 IOSurface 连续 quietWindow 无新帧回调（视觉静止），最长等待 maxWait。
// 投屏已打开时直接复用现有帧回调时间戳；无帧会话下临时挂接零解码轻量帧计数回调并在返回前彻底排空卸载。
func (s *Session) WaitVisualQuiet(ctx context.Context, quietWindow, maxWait time.Duration) bool {
	if s == nil || s.closedAtomic.Load() || maxWait <= 0 {
		return true
	}
	if quietWindow <= 0 {
		quietWindow = 120 * time.Millisecond
	}
	s.mu.Lock()
	hasPorts := len(s.ports) > 0
	s.mu.Unlock()
	if hasPorts {
		return waitTimestampQuiet(ctx, &s.lastFrameNs, quietWindow, maxWait)
	}
	simDev := s.retainSimDev()
	if simDev == 0 {
		return true
	}
	defer s.api.withPool(func() {
		objc.Send[uintptr](simDev, objc.RegisterName("release"))
	})
	return waitSimDevVisualQuiet(ctx, s.api, simDev, quietWindow, maxWait)
}

// WaitVisualQuietHeadless 在无投屏会话时，为指定模拟器挂接临时零解码 IOSurface 帧计数回调等待动画静默。
func WaitVisualQuietHeadless(ctx context.Context, tc Toolchain, udid string, quietWindow, maxWait time.Duration) bool {
	if maxWait <= 0 {
		return true
	}
	if quietWindow <= 0 {
		quietWindow = 120 * time.Millisecond
	}
	api, err := loadSimAPI()
	if err != nil {
		return false
	}
	var simDev objc.ID
	var findErr error
	api.withPool(func() {
		simDev, _, findErr = api.findSimDeviceCached(tc.DeveloperDir, udid)
	})
	if findErr != nil || simDev == 0 {
		return false
	}
	defer api.withPool(func() {
		objc.Send[uintptr](simDev, objc.RegisterName("release"))
	})
	return waitSimDevVisualQuiet(ctx, api, simDev, quietWindow, maxWait)
}

func waitTimestampQuiet(ctx context.Context, lastNs *atomic.Int64, quietWindow, maxWait time.Duration) bool {
	start := time.Now()
	deadline := start.Add(maxWait)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		now := time.Now()
		last := time.Unix(0, lastNs.Load())
		if last.Before(start) {
			last = start
		}
		if now.Sub(last) >= quietWindow {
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

func waitSimDevVisualQuiet(ctx context.Context, api *simAPI, simDev objc.ID, quietWindow, maxWait time.Duration) bool {
	var lastNs atomic.Int64
	lastNs.Store(time.Now().UnixNano())

	qName := append([]byte("posse.iossim.quiet"), 0)
	q := api.queueCreate(unsafe.Pointer(&qName[0]), 0)
	if q == 0 {
		return false
	}

	var ports []registeredPort
	api.withPool(func() {
		ioObj := objc.Send[objc.ID](simDev, objc.RegisterName("io"))
		if ioObj == 0 {
			return
		}
		ioPorts := objc.Send[objc.ID](ioObj, objc.RegisterName("ioPorts"))
		if ioPorts == 0 {
			return
		}
		count := objc.Send[int](ioPorts, objc.RegisterName("count"))
		selAt := objc.RegisterName("objectAtIndex:")
		selPortID := objc.RegisterName("portIdentifier")
		selDesc := objc.RegisterName("descriptor")
		selSurf := objc.RegisterName("framebufferSurface")
		selReg := objc.RegisterName("registerScreenCallbacksWithUUID:callbackQueue:frameCallback:surfacesChangedCallback:propertiesChangedCallback:")

		for i := range count {
			p := objc.Send[objc.ID](ioPorts, selAt, i)
			if p == 0 {
				continue
			}
			if goStr(objc.Send[objc.ID](p, selPortID)) != "com.apple.framebuffer.display" {
				continue
			}
			desc := objc.Send[objc.ID](p, selDesc)
			if desc == 0 || objc.Send[objc.ID](desc, selSurf) == 0 {
				continue
			}
			objc.Send[objc.ID](desc, objc.RegisterName("retain"))
			uuid := objc.Send[objc.ID](objc.ID(api.clsUUID), objc.RegisterName("UUID"))
			objc.Send[objc.ID](uuid, objc.RegisterName("retain"))

			frmBlk := objc.NewBlock(func(_ objc.Block) {
				defer func() { _ = recover() }()
				lastNs.Store(time.Now().UnixNano())
			})
			sfcBlk := objc.NewBlock(func(_ objc.Block, _, _ objc.ID) {
				defer func() { _ = recover() }()
				lastNs.Store(time.Now().UnixNano())
			})
			prpBlk := objc.NewBlock(func(_ objc.Block, _ objc.ID) {
				defer func() { _ = recover() }()
			})
			objc.Send[uintptr](desc, selReg, uuid, q, frmBlk, sfcBlk, prpBlk)
			ports = append(ports, registeredPort{
				desc:     desc,
				uuid:     uuid,
				frmBlock: frmBlk,
				sfcBlock: sfcBlk,
				prpBlock: prpBlk,
			})
		}
	})

	defer func() {
		api.withPool(func() {
			selUnreg := objc.RegisterName("unregisterScreenCallbacksWithUUID:")
			selRel := objc.RegisterName("release")
			for _, rp := range ports {
				if rp.desc != 0 && rp.uuid != 0 {
					objc.Send[uintptr](rp.desc, selUnreg, rp.uuid)
				}
			}
			drainBlk := objc.NewBlock(func(_ objc.Block) {})
			api.queueSync(q, drainBlk)
			drainBlk.Release()
			for _, rp := range ports {
				if rp.desc != 0 {
					objc.Send[uintptr](rp.desc, selRel)
				}
				if rp.uuid != 0 {
					objc.Send[uintptr](rp.uuid, selRel)
				}
				rp.frmBlock.Release()
				rp.sfcBlock.Release()
				rp.prpBlock.Release()
			}
		})
		api.queueRelease(q)
	}()

	if len(ports) == 0 {
		return false
	}
	return waitTimestampQuiet(ctx, &lastNs, quietWindow, maxWait)
}

// ScrollPageAX 通过 AXPTranslator 原生无障碍翻页动作（AXScrollDownByPage / Up / Left / Right）翻动一页。
// 相比坐标滑动：零惯性、不越过目标、不误触发下拉刷新；仅当同轴反向翻页动作仍存在而目标方向被 iOS 移除时，hasOppositeAxisAction 为 true。
func (s *Session) ScrollPageAX(ctx context.Context, direction string) (invoked bool, hasOppositeAxisAction bool, err error) {
	if ctx.Err() != nil {
		return false, false, ctx.Err()
	}
	if s.closedAtomic.Load() {
		return false, false, errors.New("simulator session is closed")
	}
	wantAction, ok := scrollDirectionToAXAction(direction)
	if !ok {
		return false, false, fmt.Errorf("unknown scroll direction %q", direction)
	}
	oppositeAction, _ := oppositeScrollAXAction(direction)
	if s.api.clsAXPTrans == 0 || axBridgeInst == 0 {
		return false, false, nil
	}

	s.mu.Lock()
	disp := s.active
	s.mu.Unlock()

	if err := s.withAXTranslator(func(tr, tokenObj objc.ID) {
		appElem := s.resolveForegroundAXElement(tr, disp, tokenObj)
		if appElem == 0 {
			return
		}

		selResp := objc.RegisterName("respondsToSelector:")
		selActs := objc.RegisterName("accessibilityActionNames")
		selDo := objc.RegisterName("accessibilityPerformAction:")
		selHidden := objc.RegisterName("isAccessibilityHidden")
		selFrame := objc.RegisterName("accessibilityFrame")
		selCh := objc.RegisterName("accessibilityChildren")
		selCnt := objc.RegisterName("count")
		selAt := objc.RegisterName("objectAtIndex:")

		const maxVisitedNodes = 450
		visited := 0
		var bestElem objc.ID
		bestArea := -1.0

		var visit func(e objc.ID, depth int)
		visit = func(e objc.ID, depth int) {
			if e == 0 || depth > 6 || visited >= maxVisitedNodes {
				return
			}
			visited++
			if objc.Send[bool](e, selResp, selHidden) && objc.Send[bool](e, selHidden) {
				return
			}
			var r cgRect
			if objc.Send[bool](e, selResp, selFrame) {
				r = objc.Send[cgRect](e, selFrame)
			}
			visible := r.W > 0 && r.H > 0
			if visible && objc.Send[bool](e, selResp, selActs) {
				arr := objc.Send[objc.ID](e, selActs)
				if arr != 0 {
					acnt := objc.Send[int](arr, selCnt)
					for j := range acnt {
						name := goStr(objc.Send[objc.ID](arr, selAt, j))
						if name == oppositeAction {
							hasOppositeAxisAction = true
						}
						if name == wantAction && objc.Send[bool](e, selResp, selDo) {
							area := r.W * r.H
							if area > bestArea {
								bestArea = area
								bestElem = e
							}
						}
					}
				}
			}
			if objc.Send[bool](e, selResp, selCh) {
				ch := objc.Send[objc.ID](e, selCh)
				if ch != 0 {
					cnt := objc.Send[int](ch, selCnt)
					for i := range cnt {
						if visited >= maxVisitedNodes {
							return
						}
						visit(objc.Send[objc.ID](ch, selAt, i), depth+1)
					}
				}
			}
		}
		visit(appElem, 0)
		if bestElem != 0 {
			objc.Send[uintptr](bestElem, selDo, s.api.nsString(wantAction))
			invoked = true
		}
	}); err != nil {
		return false, false, err
	}
	return invoked, hasOppositeAxisAction, nil
}

// DeterministicDragUI 执行零速抬手的确定性拖动（终点驻留 2 帧消除惯性），供非原生滚动视图的 scroll-to 回退使用。
func (s *Session) DeterministicDragUI(ctx context.Context, x1, y1, x2, y2, w, h, steps int) error {
	if steps < 6 {
		steps = 12
	}
	if err := s.TouchUI(TouchDown, x1, y1, w, h); err != nil {
		return err
	}
	lastX, lastY := x1, y1
	stepDelay := 28 * time.Millisecond
	for i := 1; i <= steps; i++ {
		if err := sleepWithCtx(ctx, stepDelay); err != nil {
			// 中途被取消时必须在当前位置原位抬手，绝不跳到终点产生意外高速 fling。
			_ = s.TouchUI(TouchUp, lastX, lastY, w, h)
			return err
		}
		cx := int(math.Round(float64(x1) + float64(x2-x1)*float64(i)/float64(steps)))
		cy := int(math.Round(float64(y1) + float64(y2-y1)*float64(i)/float64(steps)))
		if err := s.TouchUI(TouchMove, cx, cy, w, h); err != nil {
			_ = s.TouchUI(TouchUp, lastX, lastY, w, h)
			return err
		}
		lastX, lastY = cx, cy
	}
	// 终点零速驻留 2 帧再抬手，杜绝 fling 飞过目标与误触下拉刷新。
	for range 2 {
		if err := sleepWithCtx(ctx, 18*time.Millisecond); err != nil {
			break
		}
		_ = s.TouchUI(TouchMove, lastX, lastY, w, h)
	}
	return s.TouchUI(TouchUp, lastX, lastY, w, h)
}

type simAlertBtn struct {
	label string
	elem  objc.ID
	rect  cgRect
}

// SimAlert 查询或操作模拟器上的系统弹窗（SpringBoard 进程）或应用内弹窗（优先 AXPress 激活，失败回退坐标点击）。
func (s *Session) SimAlert(ctx context.Context, action, label string) (AlertResult, error) {
	if ctx.Err() != nil {
		return AlertResult{}, ctx.Err()
	}
	if s.closedAtomic.Load() {
		return AlertResult{}, errors.New("simulator session is closed")
	}
	act := strings.ToLower(strings.TrimSpace(action))
	if !isValidAlertAction(act) {
		return AlertResult{}, fmt.Errorf("invalid alert action %q (use buttons|accept|dismiss|tap)", action)
	}
	if act == "tap" && strings.TrimSpace(label) == "" {
		return AlertResult{}, errors.New("alert tap requires a button label")
	}
	if s.api.clsAXPTrans == 0 || axBridgeInst == 0 {
		return AlertResult{}, errors.New("AccessibilityPlatformTranslation unavailable")
	}

	s.mu.Lock()
	disp := s.active
	s.mu.Unlock()
	if disp.Width <= 0 || disp.Height <= 0 {
		s.refreshDisplays()
		s.mu.Lock()
		disp = s.active
		s.mu.Unlock()
	}
	scale := disp.Scale
	if scale <= 0 {
		scale = 3
	}
	logW, logH := disp.OrientedLogicalWidth(), disp.OrientedLogicalHeight()
	physW, physH := disp.OrientedWidth(), disp.OrientedHeight()

	sbPID := s.findSpringBoardPID(ctx)

	var (
		res             AlertResult
		tapFallback     *cgRect
		tapFallbackName string
		rootFrame       cgRect
		actionErr       error
	)

	if err := s.withAXTranslator(func(tr, tokenObj objc.ID) {

		collectCandidates := func(root objc.ID, requireNonStatusBar bool) (title string, btns []simAlertBtn, hasDismissScrim bool, rootR cgRect) {
			if root == 0 {
				return "", nil, false, cgRect{}
			}
			selResp := objc.RegisterName("respondsToSelector:")
			selRole := objc.RegisterName("accessibilityRole")
			selLabel := objc.RegisterName("accessibilityLabel")
			selTitle := objc.RegisterName("accessibilityTitle")
			selID := objc.RegisterName("accessibilityIdentifier")
			selFrame := objc.RegisterName("accessibilityFrame")
			selHidden := objc.RegisterName("isAccessibilityHidden")
			selCh := objc.RegisterName("accessibilityChildren")
			selCnt := objc.RegisterName("count")
			selAt := objc.RegisterName("objectAtIndex:")

			if objc.Send[bool](root, selResp, selFrame) {
				rootR = objc.Send[cgRect](root, selFrame)
			}
			effLogW, effLogH := logW, logH
			if effLogW <= 0 && rootR.W > 0 {
				effLogW = rootR.W
			}
			if effLogH <= 0 && rootR.H > 0 {
				effLogH = rootR.H
			}

			const maxVisited = 300
			visited := 0
			var visit func(e objc.ID, d int)
			visit = func(e objc.ID, d int) {
				if e == 0 || d > 8 || len(btns) >= 20 || visited >= maxVisited {
					return
				}
				visited++
				if objc.Send[bool](e, selResp, selHidden) && objc.Send[bool](e, selHidden) {
					return
				}
				role := ""
				if objc.Send[bool](e, selResp, selRole) {
					role = goStr(objc.Send[objc.ID](e, selRole))
				}
				lbl := ""
				if objc.Send[bool](e, selResp, selLabel) {
					lbl = strings.TrimSpace(goStr(objc.Send[objc.ID](e, selLabel)))
				}
				if lbl == "" && objc.Send[bool](e, selResp, selTitle) {
					lbl = strings.TrimSpace(goStr(objc.Send[objc.ID](e, selTitle)))
				}
				ident := ""
				if objc.Send[bool](e, selResp, selID) {
					ident = strings.TrimSpace(goStr(objc.Send[objc.ID](e, selID)))
				}
				var r cgRect
				if objc.Send[bool](e, selResp, selFrame) {
					r = objc.Send[cgRect](e, selFrame)
				}
				if requireNonStatusBar && (ident == "breadcrumb" || (r.Y < 80 && r.H < 45)) {
					// 跳过状态栏与左上角返回面包屑
				} else if role == "AXHeading" || role == "AXStaticText" {
					if title == "" && lbl != "" && r.Y >= 80 {
						title = lbl
					}
				} else if role == "AXButton" && lbl != "" && r.W > 0 && r.H > 0 {
					// 铺满整屏的透明关闭蒙层不计为按钮，但记为 hasDismissScrim 辅助识别弹窗/ActionSheet。
					if effLogW > 0 && effLogH > 0 && r.W >= effLogW*0.9 && r.H >= effLogH*0.9 {
						hasDismissScrim = true
					} else {
						btns = append(btns, simAlertBtn{label: lbl, elem: e, rect: r})
					}
				}
				if objc.Send[bool](e, selResp, selCh) {
					ch := objc.Send[objc.ID](e, selCh)
					if ch != 0 {
						cnt := objc.Send[int](ch, selCnt)
						for i := range cnt {
							if visited >= maxVisited {
								return
							}
							visit(objc.Send[objc.ID](ch, selAt, i), d+1)
						}
					}
				}
			}
			visit(root, 0)
			return title, btns, hasDismissScrim, rootR
		}

		toCandidates := func(btns []simAlertBtn) []alertButtonCandidate {
			out := make([]alertButtonCandidate, len(btns))
			for i, b := range btns {
				out[i] = alertButtonCandidate{Label: b.label, X: b.rect.X, Y: b.rect.Y, W: b.rect.W, H: b.rect.H}
			}
			return out
		}

		// 1. 优先检查 SpringBoard（系统权限/系统级弹窗独立驻留于 SpringBoard 进程），
		// 同样要求满足弹窗词边界与居中/底栏几何约束，杜绝把锁屏或稀疏桌面屏误判为弹窗。
		var title string
		var btns []simAlertBtn
		fgElem := s.resolveForegroundAXElement(tr, disp, tokenObj)
		if sbPID > 0 {
			sbTrans := translationAppObjectForPID(tr, sbPID, tokenObj)
			if sbTrans != 0 {
				sbElem := objc.Send[objc.ID](tr, objc.RegisterName("macPlatformElementFromTranslation:"), sbTrans)
				if sbElem != 0 {
					sbTitle, sbBtns, sbScrim, sbRoot := collectCandidates(sbElem, true)
					effW, effH := logW, logH
					if effW <= 0 {
						effW = sbRoot.W
					}
					if effH <= 0 {
						effH = sbRoot.H
					}
					if looksLikeAlertLayout(toCandidates(sbBtns), effW, effH, sbScrim, true) {
						title, btns, rootFrame = sbTitle, sbBtns, sbRoot
					}
				}
			}
		}

		// 2. 若 SpringBoard 无弹窗，检查当前前台 App 内弹窗（UIAlertController / ActionSheet）。
		if len(btns) == 0 && fgElem != 0 {
			fgTitle, fgBtns, fgScrim, fgRoot := collectCandidates(fgElem, true)
			effW, effH := logW, logH
			if effW <= 0 {
				effW = fgRoot.W
			}
			if effH <= 0 {
				effH = fgRoot.H
			}
			if looksLikeAlertLayout(toCandidates(fgBtns), effW, effH, fgScrim, false) {
				title, btns, rootFrame = fgTitle, fgBtns, fgRoot
			}
		}

		if len(btns) == 0 {
			return
		}
		res.Present = true
		res.Title = title
		res.Buttons = make([]string, len(btns))
		for i, b := range btns {
			res.Buttons[i] = b.label
		}

		if isQueryAlertAction(act) {
			return
		}
		idx := pickAlertButtonIndex(res.Buttons, act, label)
		if idx < 0 || idx >= len(btns) {
			actionErr = fmt.Errorf("alert button not found for action=%q label=%q (available: %s)", act, label, strings.Join(res.Buttons, ", "))
			return
		}
		chosen := btns[idx]
		selResp := objc.RegisterName("respondsToSelector:")
		selPress := objc.RegisterName("accessibilityPerformPress")
		if objc.Send[bool](chosen.elem, selResp, selPress) && objc.Send[bool](chosen.elem, selPress) {
			res.Tapped = chosen.label
			return
		}
		// AXPress 不可用时回退坐标点击（在释放 AX 锁后执行）。
		rCopy := chosen.rect
		tapFallback = &rCopy
		tapFallbackName = chosen.label
	}); err != nil {
		return AlertResult{}, err
	}

	if actionErr != nil {
		return res, actionErr
	}
	if tapFallback != nil {
		if physW <= 0 || physH <= 0 {
			if rootFrame.W > 0 && rootFrame.H > 0 {
				physW = int(math.Round(rootFrame.W * scale))
				physH = int(math.Round(rootFrame.H * scale))
			}
		}
		if physW <= 0 || physH <= 0 {
			return res, fmt.Errorf("cannot tap alert button %q: unknown simulator display size", tapFallbackName)
		}
		cx := int(math.Round((tapFallback.X + tapFallback.W*0.5) * scale))
		cy := int(math.Round((tapFallback.Y + tapFallback.H*0.5) * scale))
		if err := s.TouchUI(TouchDown, cx, cy, physW, physH); err != nil {
			return res, err
		}
		if err := sleepWithCtx(ctx, 35*time.Millisecond); err != nil {
			_ = s.TouchUI(TouchUp, cx, cy, physW, physH)
			return res, err
		}
		if err := s.TouchUI(TouchUp, cx, cy, physW, physH); err != nil {
			return res, err
		}
		res.Tapped = tapFallbackName
	}
	return res, nil
}

func (s *Session) findSpringBoardPID(ctx context.Context) int32 {
	tctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	out, err := s.tc.runSimctl(tctx, nil, "spawn", s.udid, "launchctl", "list")
	if err != nil {
		return 0
	}
	var fallback int32
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		svc := fields[2]
		if svc == "com.apple.SpringBoard" {
			if p, perr := strconv.Atoi(fields[0]); perr == nil && p > 0 {
				return int32(p)
			}
		}
		if fallback == 0 && strings.HasPrefix(svc, "com.apple.SpringBoard.") {
			if p, perr := strconv.Atoi(fields[0]); perr == nil && p > 0 {
				fallback = int32(p)
			}
		}
	}
	return fallback
}

// SimPerform 在模拟器上执行开关切换（toggle）或滑块精确调节（adjust，归一化 0..1）：
//   - toggle：优先尝试命中无障碍开关/按钮调用 AXPress，失败回退物理坐标轻触；
//   - adjust：优先通过 AXPTranslator 定位 AXSlider 并尝试直接写入 AXValue（带读回校验），
//     不支持或未生效时按滑块轨道物理边界执行确定性零速拖动。
func (s *Session) SimPerform(ctx context.Context, action string, x, y, w, h int, targetRect *deviceui.Rect, value *float64) (string, float64, error) {
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if s.closedAtomic.Load() {
		return "", 0, errors.New("simulator session is closed")
	}
	act := strings.ToLower(strings.TrimSpace(action))
	if act != "toggle" && act != "adjust" {
		return "", 0, fmt.Errorf("invalid perform action %q (use toggle|adjust)", action)
	}
	if act == "adjust" {
		if value == nil {
			return "", 0, errors.New("value (0..1) is required for adjust")
		}
		if math.IsNaN(*value) || math.IsInf(*value, 0) {
			return "", 0, fmt.Errorf("invalid adjust value %v (expected finite number in 0..1)", *value)
		}
	}

	s.mu.Lock()
	disp := s.active
	s.mu.Unlock()
	if disp.Width <= 0 || disp.Height <= 0 {
		s.refreshDisplays()
		s.mu.Lock()
		disp = s.active
		s.mu.Unlock()
	}
	scale := disp.Scale
	if scale <= 0 {
		scale = 3
	}
	if w <= 0 || h <= 0 {
		w, h = disp.OrientedWidth(), disp.OrientedHeight()
	}
	lx := float64(x) / scale
	ly := float64(y) / scale

	if act == "toggle" {
		pressed := false
		_ = s.withAXTranslator(func(tr, tokenObj objc.ID) {
			appElem := s.resolveForegroundAXElement(tr, disp, tokenObj)
			if appElem == 0 {
				return
			}
			elem, _ := findAXElementAtPoint(appElem, lx, ly, func(role string) bool {
				return role == "AXSwitch" || role == "AXCheckBox" || role == "AXRadioButton" || role == "AXButton"
			})
			if elem == 0 {
				return
			}
			selResp := objc.RegisterName("respondsToSelector:")
			selPress := objc.RegisterName("accessibilityPerformPress")
			if objc.Send[bool](elem, selResp, selPress) && objc.Send[bool](elem, selPress) {
				pressed = true
			}
		})
		if pressed {
			return "ax_press", 0, nil
		}
		if err := s.TouchUI(TouchDown, x, y, w, h); err != nil {
			return "", 0, err
		}
		if err := sleepWithCtx(ctx, 35*time.Millisecond); err != nil {
			_ = s.TouchUI(TouchUp, x, y, w, h)
			return "", 0, err
		}
		if err := s.TouchUI(TouchUp, x, y, w, h); err != nil {
			return "", 0, err
		}
		return "touch_tap", 0, nil
	}

	// act == "adjust"
	clamped := math.Max(0, math.Min(1, *value))
	var (
		axSetOK    bool
		axStepOK   bool
		finalNorm  = clamped
		curNormPtr *float64
		sliderRect deviceui.Rect
	)
	if targetRect != nil && targetRect.Valid() {
		sliderRect = *targetRect
	}

	_ = s.withAXTranslator(func(tr, tokenObj objc.ID) {
		appElem := s.resolveForegroundAXElement(tr, disp, tokenObj)
		if appElem == 0 {
			return
		}
		elem, r := findAXElementAtPoint(appElem, lx, ly, func(role string) bool {
			return role == "AXSlider"
		})
		if elem == 0 {
			return
		}
		if r.W > 0 && r.H > 0 {
			sliderRect = deviceui.Rect{
				Left:   int(math.Round(r.X * scale)),
				Top:    int(math.Round(r.Y * scale)),
				Right:  int(math.Round((r.X + r.W) * scale)),
				Bottom: int(math.Round((r.Y + r.H) * scale)),
			}
			// 实时 AX 命中滑块后同步当前活跃屏物理宽高，避免旧快照旋转前后的视口尺寸错配。
			if ow, oh := disp.OrientedWidth(), disp.OrientedHeight(); ow > 0 && oh > 0 {
				w, h = ow, oh
			}
		}

		selResp := objc.RegisterName("respondsToSelector:")
		selSetAttr := objc.RegisterName("accessibilitySetValue:forAttribute:")
		selSetVal := objc.RegisterName("setAccessibilityValue:")
		selVal := objc.RegisterName("accessibilityValue")
		selMin := objc.RegisterName("accessibilityMinValue")
		selMax := objc.RegisterName("accessibilityMaxValue")
		selInc := objc.RegisterName("performIncrementAction")
		selDec := objc.RegisterName("performDecrementAction")
		selDoAct := objc.RegisterName("accessibilityPerformAction:")

		// 仅当 min 与 max 均为有效 NSNumber 且 max > min 时成对更新区间，防止半边覆盖除零。
		minV, maxV := 0.0, 1.0
		if objc.Send[bool](elem, selResp, selMin) && objc.Send[bool](elem, selResp, selMax) {
			mv, ok1 := nsNumberFloat64(objc.Send[objc.ID](elem, selMin))
			xv, ok2 := nsNumberFloat64(objc.Send[objc.ID](elem, selMax))
			if ok1 && ok2 && xv > mv {
				minV, maxV = mv, xv
			}
		}

		readSliderNorm := func() (float64, bool) {
			if !objc.Send[bool](elem, selResp, selVal) {
				return 0, false
			}
			return axSliderNormalizedValue(s.api, objc.Send[objc.ID](elem, selVal), minV, maxV)
		}

		curNorm, hasCur := readSliderNorm()
		if hasCur {
			v := curNorm
			curNormPtr = &v
			if math.Abs(curNorm-clamped) <= 0.05 {
				axStepOK = true
				finalNorm = curNorm
				return
			}
		}

		// 策略 1：尝试直接写入 AXValue（仅在确实可写且读回值发生有效位移并逼近目标时采信，避免百分比字符串误判）。
		if clsNum := objc.GetClass("NSNumber"); clsNum != 0 {
			want := minV + (maxV-minV)*clamped
			numObj := objc.Send[objc.ID](objc.ID(clsNum), objc.RegisterName("numberWithDouble:"), want)
			if numObj != 0 {
				if objc.Send[bool](elem, selResp, selSetAttr) {
					objc.Send[uintptr](elem, selSetAttr, numObj, s.api.nsString("AXValue"))
				} else if objc.Send[bool](elem, selResp, selSetVal) {
					objc.Send[uintptr](elem, selSetVal, numObj)
				}
				if got, ok := readSliderNorm(); ok {
					moved := !hasCur || math.Abs(got-curNorm) > 0.02
					if moved && math.Abs(got-clamped) <= 0.06 {
						axSetOK = true
						finalNorm = got
						return
					}
					v := got
					curNormPtr = &v
					curNorm = got
					hasCur = true
				}
			}
		}

		// 策略 2：原生闭环 AXIncrement / AXDecrement 步进（完全免疫侧边图标宽度、Thumb 热区与离散刻度差异）。
		// 注意：AXPMacPlatformElement.performIncrementAction / performDecrementAction / accessibilityPerformAction:
		// 的 ObjC 签名均为 void（v16@0:8 / v24@0:8@16），严禁按 BOOL 读取返回值。
		selActs := objc.RegisterName("accessibilityActionNames")
		selCnt := objc.RegisterName("count")
		selAt := objc.RegisterName("objectAtIndex:")
		hasActionList := false
		hasIncAction := false
		hasDecAction := false
		if objc.Send[bool](elem, selResp, selActs) {
			if acts := objc.Send[objc.ID](elem, selActs); acts != 0 {
				cnt := objc.Send[int](acts, selCnt)
				if cnt > 0 {
					hasActionList = true
				}
				for i := range cnt {
					switch goStr(objc.Send[objc.ID](acts, selAt, i)) {
					case "AXIncrement":
						hasIncAction = true
					case "AXDecrement":
						hasDecAction = true
					}
				}
			}
		}

		stepOnce := func(inc bool) bool {
			if hasActionList {
				if inc {
					if !hasIncAction {
						return false
					}
					if objc.Send[bool](elem, selResp, selDoAct) {
						objc.Send[uintptr](elem, selDoAct, s.api.nsString("AXIncrement"))
						return true
					}
				} else {
					if !hasDecAction {
						return false
					}
					if objc.Send[bool](elem, selResp, selDoAct) {
						objc.Send[uintptr](elem, selDoAct, s.api.nsString("AXDecrement"))
						return true
					}
				}
			}
			if inc {
				if objc.Send[bool](elem, selResp, selInc) {
					objc.Send[uintptr](elem, selInc)
					return true
				}
				if objc.Send[bool](elem, selResp, selDoAct) {
					objc.Send[uintptr](elem, selDoAct, s.api.nsString("AXIncrement"))
					return true
				}
			} else {
				if objc.Send[bool](elem, selResp, selDec) {
					objc.Send[uintptr](elem, selDec)
					return true
				}
				if objc.Send[bool](elem, selResp, selDoAct) {
					objc.Send[uintptr](elem, selDoAct, s.api.nsString("AXDecrement"))
					return true
				}
			}
			return false
		}

		readSliderAfterStep := func(prev float64) (float64, bool) {
			nextNorm, ok := readSliderNorm()
			if ok && math.Abs(nextNorm-prev) >= 0.005 {
				return nextNorm, true
			}
			// 部分系统离散滑块（如「文字大小」DYNAMIC_TYPE_SLIDER）在 AXIncrement/AXDecrement 后异步重排更新文案，
			// 且 AXPMacPlatformElement 可能缓存旧属性，轮询时刷新目标元素并最多等待 5×40ms。
			for range 5 {
				if err := sleepWithCtx(ctx, 40*time.Millisecond); err != nil {
					return nextNorm, false
				}
				if freshApp := s.resolveForegroundAXElement(tr, disp, tokenObj); freshApp != 0 {
					if freshElem, _ := findAXElementAtPoint(freshApp, lx, ly, func(role string) bool {
						return role == "AXSlider"
					}); freshElem != 0 {
						elem = freshElem
					}
				}
				nextNorm, ok = readSliderNorm()
				if ok && math.Abs(nextNorm-prev) >= 0.005 {
					return nextNorm, true
				}
			}
			return nextNorm, false
		}

		if hasCur {
			stepped := false
			for range 16 {
				if ctx.Err() != nil {
					return
				}
				prevNorm := curNorm
				prevDist := math.Abs(prevNorm - clamped)
				if prevDist <= 0.06 {
					axStepOK = true
					finalNorm = prevNorm
					return
				}
				wantInc := prevNorm < clamped
				if !stepOnce(wantInc) {
					break
				}
				nextNorm, moved := readSliderAfterStep(prevNorm)
				if !moved {
					break
				}
				stepped = true
				curNorm = nextNorm
				v := nextNorm
				curNormPtr = &v

				nextDist := math.Abs(nextNorm - clamped)
				if nextDist <= 0.06 {
					axStepOK = true
					finalNorm = nextNorm
					return
				}
				// 离散滑块跨过目标值时比较前后距离，回退到最接近目标的刻度并校核最终误差。
				crossed := (wantInc && nextNorm > clamped) || (!wantInc && nextNorm < clamped)
				if crossed {
					if prevDist < nextDist {
						_ = stepOnce(!wantInc)
						if back, bok := readSliderAfterStep(nextNorm); bok {
							curNorm = back
							v := back
							curNormPtr = &v
						}
					}
					if ctx.Err() != nil {
						return
					}
					if math.Abs(curNorm-clamped) <= 0.12 {
						axStepOK = true
						finalNorm = curNorm
					}
					return
				}
			}
			if ctx.Err() == nil && stepped && math.Abs(curNorm-clamped) <= 0.12 {
				axStepOK = true
				finalNorm = curNorm
				return
			}
		}
	})
	if err := ctx.Err(); err != nil && !axSetOK {
		return "", 0, err
	}
	if axSetOK {
		return "ax_value", finalNorm, nil
	}
	if axStepOK {
		return "ax_step", finalNorm, nil
	}
	if !sliderRect.Valid() || sliderRect.Right-sliderRect.Left < 24 {
		return "", 0, errors.New("no slider found at target coordinate (pass element ref eN or target a visible slider)")
	}
	// 策略 3：自定义/Flutter/WebView 滑块回退确定性轨道拖动（优先从已解析的真实 Thumb 位置起拖，
	// 每次拖动后等待 IOSurface 视觉静默再经 AX 读回，避免 Dynamic Type 重排未完成时读到滞后值触发误纠偏）。
	startX, targetX, cy, clamped := sliderTrackDragPoints(sliderRect.Left, sliderRect.Top, sliderRect.Right, sliderRect.Bottom, curNormPtr, clamped)
	if err := s.DeterministicDragUI(ctx, startX, cy, targetX, cy, w, h, 8); err != nil {
		return "", 0, err
	}
	applied := clamped
	if curNormPtr != nil {
		prevNorm := *curNormPtr
		prevStartX, prevTargetX := startX, targetX
		estTrackW := sliderInitialTrackWidth(sliderRect.Left, sliderRect.Right)
		didFinalDrag := false
		for range 3 {
			if ctx.Err() != nil {
				return "", 0, ctx.Err()
			}
			// 等待松手后的刻度吸附与 Dynamic Type 布局动画视觉静默，再读取真实终态值。
			s.WaitVisualQuiet(ctx, 120*time.Millisecond, 500*time.Millisecond)
			if err := sleepWithCtx(ctx, 40*time.Millisecond); err != nil {
				return "", 0, err
			}
			gotNorm, ok := s.readSliderNormAtPoint(disp, lx, ly)
			if !ok {
				didFinalDrag = false
				break
			}
			applied = gotNorm
			corrStartX, corrTargetX, nextTrackW, need := sliderCorrectiveDrag(sliderRect.Left, sliderRect.Right, prevStartX, prevTargetX, estTrackW, prevNorm, gotNorm, clamped)
			estTrackW = nextTrackW
			if !need {
				didFinalDrag = false
				break
			}
			if err := s.DeterministicDragUI(ctx, corrStartX, cy, corrTargetX, cy, w, h, 8); err != nil {
				return "", 0, err
			}
			didFinalDrag = true
			prevNorm = gotNorm
			prevStartX, prevTargetX = corrStartX, corrTargetX
		}
		if didFinalDrag && ctx.Err() == nil {
			s.WaitVisualQuiet(ctx, 120*time.Millisecond, 400*time.Millisecond)
			if err := sleepWithCtx(ctx, 40*time.Millisecond); err != nil {
				return "", 0, err
			}
			if finalRead, ok := s.readSliderNormAtPoint(disp, lx, ly); ok {
				applied = finalRead
			}
		}
	}
	return "track_drag", applied, nil
}

func (s *Session) readSliderNormAtPoint(disp DisplayInfo, lx, ly float64) (float64, bool) {
	var (
		val float64
		ok  bool
	)
	_ = s.withAXTranslator(func(tr, tokenObj objc.ID) {
		appElem := s.resolveForegroundAXElement(tr, disp, tokenObj)
		if appElem == 0 {
			return
		}
		elem, _ := findAXElementAtPoint(appElem, lx, ly, func(role string) bool {
			return role == "AXSlider"
		})
		if elem == 0 {
			return
		}
		selResp := objc.RegisterName("respondsToSelector:")
		selVal := objc.RegisterName("accessibilityValue")
		selMin := objc.RegisterName("accessibilityMinValue")
		selMax := objc.RegisterName("accessibilityMaxValue")
		minV, maxV := 0.0, 1.0
		if objc.Send[bool](elem, selResp, selMin) && objc.Send[bool](elem, selResp, selMax) {
			mv, ok1 := nsNumberFloat64(objc.Send[objc.ID](elem, selMin))
			xv, ok2 := nsNumberFloat64(objc.Send[objc.ID](elem, selMax))
			if ok1 && ok2 && xv > mv {
				minV, maxV = mv, xv
			}
		}
		if objc.Send[bool](elem, selResp, selVal) {
			val, ok = axSliderNormalizedValue(s.api, objc.Send[objc.ID](elem, selVal), minV, maxV)
		}
	})
	return val, ok
}

func findAXElementAtPoint(root objc.ID, lx, ly float64, matchRole func(string) bool) (objc.ID, cgRect) {
	selResp := objc.RegisterName("respondsToSelector:")
	selRole := objc.RegisterName("accessibilityRole")
	selFrame := objc.RegisterName("accessibilityFrame")
	selHidden := objc.RegisterName("isAccessibilityHidden")
	selCh := objc.RegisterName("accessibilityChildren")
	selCnt := objc.RegisterName("count")
	selAt := objc.RegisterName("objectAtIndex:")

	const (
		padPt      = 12.0
		maxDepth   = 20
		maxVisited = 450
	)
	visited := 0
	var bestElem objc.ID
	var bestRect cgRect
	bestArea := math.MaxFloat64

	var visit func(e objc.ID, d int)
	visit = func(e objc.ID, d int) {
		if e == 0 || d > maxDepth || visited >= maxVisited {
			return
		}
		if objc.Send[bool](e, selResp, selHidden) && objc.Send[bool](e, selHidden) {
			return
		}
		visited++
		role := ""
		if objc.Send[bool](e, selResp, selRole) {
			role = goStr(objc.Send[objc.ID](e, selRole))
		}
		var r cgRect
		if objc.Send[bool](e, selResp, selFrame) {
			r = objc.Send[cgRect](e, selFrame)
		}
		if r.W > 0 && r.H > 0 && matchRole(role) &&
			lx >= r.X-padPt && lx <= r.X+r.W+padPt &&
			ly >= r.Y-padPt && ly <= r.Y+r.H+padPt {
			area := r.W * r.H
			if area < bestArea {
				bestArea = area
				bestElem = e
				bestRect = r
			}
		}
		if objc.Send[bool](e, selResp, selCh) {
			ch := objc.Send[objc.ID](e, selCh)
			if ch != 0 {
				cnt := objc.Send[int](ch, selCnt)
				for i := range cnt {
					if visited >= maxVisited {
						return
					}
					visit(objc.Send[objc.ID](ch, selAt, i), d+1)
				}
			}
		}
	}
	visit(root, 0)
	return bestElem, bestRect
}

// nsNumberFloat64 严格校验 NSNumber 类型后再读取 doubleValue，防止对 "1%" 等 NSString 误调用 doubleValue 产生假阳性。
func nsNumberFloat64(id objc.ID) (float64, bool) {
	if id == 0 {
		return 0, false
	}
	clsNum := objc.GetClass("NSNumber")
	if clsNum == 0 || !objc.Send[bool](id, objc.RegisterName("isKindOfClass:"), objc.ID(clsNum)) {
		return 0, false
	}
	v := objc.Send[float64](id, objc.RegisterName("doubleValue"))
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func axSliderNormalizedValue(api *simAPI, id objc.ID, minV, maxV float64) (float64, bool) {
	if id == 0 {
		return 0, false
	}
	if v, ok := nsNumberFloat64(id); ok {
		if maxV > minV {
			return math.Max(0, math.Min(1, (v-minV)/(maxV-minV))), true
		}
		return math.Max(0, math.Min(1, v)), true
	}
	if api != nil && api.clsString != 0 && objc.Send[bool](id, objc.RegisterName("isKindOfClass:"), objc.ID(api.clsString)) {
		return parseSliderNormalizedValue(goStr(id), minV, maxV)
	}
	return 0, false
}
