package app

import (
	"cmp"
	"fmt"
	"image"
	"math"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/plugin"
	"posse/locales"
)

const (
	// 对齐 Claude 桌面端 iPhone Duo 迟滞切换阈值（Gh = {inner: 53, cover: 47}）与预设角（BY = {0, 130, 180}）。
	foldSwitchInnerDeg = 53.0
	foldSwitchCoverDeg = 47.0
	foldPresetClosed   = 0.0
	foldPresetHalf     = 130.0
	foldPresetOpen     = 180.0
	foldCoverMaxAjar   = 22.0
	foldHandoffProg    = 0.50
	foldEdgeDeg        = 88.0
)

func clampFoldAngle(angle float64) float64 {
	if math.IsNaN(angle) || math.IsInf(angle, 0) || angle < 0 {
		return 0
	}
	if angle > 180 {
		return 180
	}
	return angle
}

// foldNextSide 按 Claude 迟滞区间（47°/53°）判定当前处于外屏侧还是内屏侧，避免在临界角反复抖动切换。
func foldNextSide(curSide string, angle float64) string {
	a := clampFoldAngle(angle)
	if curSide == "cover" {
		if a >= foldSwitchInnerDeg {
			return "inner"
		}
		return "cover"
	}
	if a <= foldSwitchCoverDeg {
		return "cover"
	}
	return "inner"
}

func foldPoseForAngle(angle float64) string {
	a := clampFoldAngle(angle)
	switch {
	case a <= foldSwitchCoverDeg:
		return "closed"
	case a >= 155:
		return "open"
	default:
		return "half"
	}
}

func foldPoseForSideAndAngle(side string, angle float64) string {
	if side == "cover" {
		return "closed"
	}
	if clampFoldAngle(angle) >= 155 {
		return "open"
	}
	return "half"
}

func foldPoseIcon(axis, pose string) *ui.SVG {
	if axis == "horizontal" {
		switch pose {
		case "closed":
			return iconFoldClosedH
		case "half":
			return iconFoldHalfH
		default:
			return iconFoldOpenH
		}
	}
	switch pose {
	case "closed":
		return iconFoldClosedV
	case "half":
		return iconFoldHalfV
	default:
		return iconFoldOpenV
	}
}

func surfaceDisplayBadge(m locales.Messages, s *pluginSurfaceSession, fallback string) (string, bool) {
	if s == nil || !s.foldable {
		return fallback, false
	}
	switch cmp.Or(s.foldPose, foldPoseForSideAndAngle(s.foldSide, s.foldAngle)) {
	case "closed":
		return m.DeviceFoldBadgeOuter(), false
	case "half":
		return m.DeviceFoldBadgeHalf(int(math.Round(clampFoldAngle(s.foldAngle)))), true
	case "open":
		return m.DeviceFoldBadgeInner(), false
	default:
		return fallback, false
	}
}

// rgbaMeanLuma 通过 16×24 网格采样（< 3μs）计算画面平均亮度（0..255），供唤醒淡入偏暗帧检测使用。
func rgbaMeanLuma(img *image.RGBA) float64 {
	if img == nil {
		return 0
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 4 || h < 4 || len(img.Pix) == 0 {
		return 0
	}
	const rows, cols = 16, 24
	var sum float64
	var count int
	for gy := 1; gy <= rows; gy++ {
		y := (h * gy) / (rows + 1)
		row := y * img.Stride
		for gx := 1; gx <= cols; gx++ {
			x := (w * gx) / (cols + 1)
			off := row + x*4
			if off+2 >= len(img.Pix) {
				continue
			}
			sum += (float64(img.Pix[off]) + float64(img.Pix[off+1]) + float64(img.Pix[off+2])) / 3.0
			count++
		}
	}
	if count == 0 {
		return 0
	}
	return sum / float64(count)
}

// isNearlyBlackRGBA 检测熄屏/唤醒初期的全黑帧，避免覆盖已缓存的清晰内屏或外屏画面。
func isNearlyBlackRGBA(img *image.RGBA) bool {
	if img == nil {
		return true
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 4 || h < 4 || len(img.Pix) == 0 {
		return true
	}
	const grid = 12
	for gy := 1; gy <= grid; gy++ {
		y := (h * gy) / (grid + 1)
		row := y * img.Stride
		for gx := 1; gx <= grid; gx++ {
			x := (w * gx) / (grid + 1)
			off := row + x*4
			if off+2 >= len(img.Pix) {
				continue
			}
			if img.Pix[off] >= 10 || img.Pix[off+1] >= 10 || img.Pix[off+2] >= 10 {
				return false
			}
		}
	}
	return true
}

// rgbaHalfLumas 按当前折轴分别采样 A/B 两个半页的 16×24 均值亮度，用于检测跨屏唤醒淡入与单半屏变暗帧。
func rgbaHalfLumas(img *image.RGBA, axis string) (float64, float64) {
	if img == nil {
		return 0, 0
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 8 || h < 8 || len(img.Pix) == 0 {
		return 0, 0
	}
	sampleBox := func(x0, y0, x1, y1 int) float64 {
		const rows, cols = 16, 24
		bw, bh := x1-x0, y1-y0
		if bw < 2 || bh < 2 {
			return 0
		}
		var sum float64
		var count int
		for gy := 1; gy <= rows; gy++ {
			y := y0 + (bh*gy)/(rows+1)
			row := y * img.Stride
			for gx := 1; gx <= cols; gx++ {
				x := x0 + (bw*gx)/(cols+1)
				off := row + x*4
				if off+2 >= len(img.Pix) {
					continue
				}
				sum += (float64(img.Pix[off]) + float64(img.Pix[off+1]) + float64(img.Pix[off+2])) / 3.0
				count++
			}
		}
		if count == 0 {
			return 0
		}
		return sum / float64(count)
	}
	if axis == "horizontal" {
		mid := h / 2
		return sampleBox(0, 0, w, mid), sampleBox(0, mid, w, h)
	}
	mid := w / 2
	return sampleBox(0, 0, mid, h), sampleBox(mid, 0, w, h)
}

// isFoldWakeDimFrame 判断新到达帧是否属于熄屏全黑帧或跨屏唤醒背光淡入期的偏暗过渡帧（< 缓存稳态亮度的 98.5%）。
// 深色界面在背光淡入倒数第二帧（白字暗 10%）时整屏均值亮度约 96%–97.5%，跳过后再切入 99.5%+ 稳态帧可彻底消除暗闪。
func isFoldWakeDimFrame(img *image.RGBA, cachedLuma float64, inWakeFade bool) bool {
	if isNearlyBlackRGBA(img) {
		return true
	}
	if inWakeFade && cachedLuma >= 6 {
		return rgbaMeanLuma(img) < cachedLuma*0.985
	}
	return false
}

// rgbaHalfSharpness 通过 16×48 密集水平扫描线梯度均值（< 8μs）量化内屏左右/上下两半页的边缘清晰度，
// 避免稀疏采样恰好落在深色列表空白行间，稳定拦截进入 130° 半折时 iOS 左半屏高斯模糊过渡帧。
func rgbaHalfSharpness(img *image.RGBA, axis string) (float64, float64) {
	if img == nil {
		return 0, 0
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 16 || h < 16 || len(img.Pix) == 0 {
		return 0, 0
	}
	sampleGrad := func(x0, y0, x1, y1 int) float64 {
		const rows, cols, dx = 16, 48, 4
		bw, bh := x1-x0, y1-y0
		if bw <= dx+2 || bh < 4 {
			return 0
		}
		var sum float64
		var count int
		for gy := 1; gy <= rows; gy++ {
			y := y0 + (bh*gy)/(rows+1)
			row := y * img.Stride
			for gx := 1; gx <= cols; gx++ {
				x := x0 + (bw*gx)/(cols+1)
				if x+dx >= x1 {
					continue
				}
				o1 := row + x*4
				o2 := row + (x+dx)*4
				if o2+2 >= len(img.Pix) {
					continue
				}
				dr := float64(img.Pix[o1]) - float64(img.Pix[o2])
				dg := float64(img.Pix[o1+1]) - float64(img.Pix[o2+1])
				db := float64(img.Pix[o1+2]) - float64(img.Pix[o2+2])
				sum += (math.Abs(dr) + math.Abs(dg) + math.Abs(db)) / 3.0
				count++
			}
		}
		if count == 0 {
			return 0
		}
		return sum / float64(count)
	}
	if axis == "horizontal" {
		mid := h / 2
		return sampleGrad(0, 0, w, mid), sampleGrad(0, mid, w, h)
	}
	mid := w / 2
	return sampleGrad(0, 0, mid, h), sampleGrad(mid, 0, w, h)
}

// isFoldInnerTransitionArtifact 同时过滤内屏熄屏全黑帧、背光淡入偏暗帧（< 98.5%）与半折/唤醒期高斯模糊过渡帧（清晰度 < 90%）。
func isFoldInnerTransitionArtifact(img *image.RGBA, axis string, cachedA, cachedB, sharpA, sharpB float64, inWakeFade bool) bool {
	if isNearlyBlackRGBA(img) {
		return true
	}
	if !inWakeFade {
		return false
	}
	if cachedA >= 6 || cachedB >= 6 {
		la, lb := rgbaHalfLumas(img, axis)
		if cachedA >= 6 && cachedB >= 6 {
			if (la+lb) < (cachedA+cachedB)*0.985 || la < cachedA*0.985 || lb < cachedB*0.985 {
				return true
			}
		} else if (la+lb)/2 < max(cachedA, cachedB)*0.985 {
			return true
		}
	}
	if sharpA >= 0.5 || sharpB >= 0.5 {
		sa, sb := rgbaHalfSharpness(img, axis)
		if sharpA >= 0.5 && sa < sharpA*0.90 {
			return true
		}
		if sharpB >= 0.5 && sb < sharpB*0.90 {
			return true
		}
	}
	return false
}

func foldSmoothstep(t float32) float32 {
	x := min(max(t, 0), 1)
	return x * x * (3 - 2*x)
}

// foldPerspective 对齐 Claude 桌面端真实 3D 镜头视角（130° 半折时外缘相对中线 V 型张开约 +3.0%），
// 消除近距广角透视导致的边角外扩畸变。
func foldPerspective(span float32) float32 {
	if span <= 0 {
		return 4350
	}
	clamped := min(max(span, 473), 841)
	return 4350 * span / clamped
}

// foldScreenDimOpacity 1:1 复刻 Claude GLSL 着色器自发光屏幕视角衰减：
// smoothstep(0.0, 0.6, cos(deg))——折角 ≤ 53°（覆盖完整 180° 展开与 130° 半折态）保持 0% 压暗、
// 左右两半屏严格等亮无断崖，仅在翻盖接近 88° 侧立交接段柔和变暗。
func foldScreenDimOpacity(deg float32) float32 {
	a := math.Abs(float64(deg))
	if a >= 90 {
		return 0.42
	}
	facing := float32(math.Cos(a * math.Pi / 180))
	if facing >= 0.60 {
		return 0
	}
	return (1 - foldSmoothstep(facing/0.60)) * 0.42
}

// foldTitaniumWallDepth 按当前半页折角计算露出的 3D 钛合金外侧壁投影厚度：
// 180° 平展时为 0（仅见正面 2.5pt 钛金窄框），130° 半折（24.63°）时露出约 4.6pt 立体侧壁，
// 与正面金属环叠加成 ~7pt（14px Retina）实心钛金机身质感，1:1 对齐 Claude nativeDuoBody。
func foldTitaniumWallDepth(deg float32) float32 {
	a := min(max(math.Abs(float64(deg)), 0), 88)
	if a < 0.2 {
		return 0
	}
	return min(float32(math.Sin(a*math.Pi/180))*11.0, 5.5)
}

// foldRecedeScale 1:1 复刻 Claude 桌面端折叠退深缩放（u8 = qs / (qs + 0.00289 * w * |turnDeg|)），
// 使书本折合时外缘绝不外扩触碰底栏。
func foldRecedeScale(turnDeg, span float32) float32 {
	q := foldPerspective(span)
	d := q + 0.00289*span*float32(math.Abs(float64(turnDeg)))
	if d <= 0 {
		return 1
	}
	return q / d
}

// foldInnerBendDeg 复刻 Claude 桌面端内屏对称折角比例：
// 180° 精确平滑归 0（无 179.26° 折点突变），130°(半折)=24.63°，53°≈62.6°。
func foldInnerBendDeg(angle float32) float32 {
	a := min(max(angle, 0), 180)
	t := ((180 - a) / 2) * 0.9852
	return min(max(t, 0), 70)
}

// foldCoverAjarDeg 计算外屏合盖态（0°..47°）微启倾角（0°..22°），超过 47° 钳制于 22° 以无缝衔接翻盖起势。
func foldCoverAjarDeg(angle float32) float32 {
	a := min(max(angle, 0), float32(foldSwitchCoverDeg))
	return float32(foldCoverMaxAjar) * (a / float32(foldSwitchCoverDeg))
}

// foldCoverFlipDeg 返回外屏盖板在 [0, 0.5) 翻折段绕铰链脊线的 3D 翻角（ajar -> 88°），始终严格单调且永不触发 90° 奇异点。
func foldCoverFlipDeg(flipProg, bendAngle float32) float32 {
	u := min(max(flipProg/foldHandoffProg, 0), 1)
	ajar := foldCoverAjarDeg(bendAngle)
	return ajar + (foldEdgeDeg-ajar)*u
}

// foldInnerSwingDeg 返回内屏活动半页在 [0.5, 1.0] 展开段绕中心折轴的 3D 翻角（88° -> a4(bendAngle)）。
func foldInnerSwingDeg(flipProg, bendAngle float32) float32 {
	q := min(max((flipProg-foldHandoffProg)/(1-foldHandoffProg), 0), 1)
	bend := foldInnerBendDeg(bendAngle)
	return bend + (foldEdgeDeg-bend)*(1-q)
}

// foldInnerStationaryDeg 返回内屏固定半页的 3D 倾角：翻盖阶段（p < 0.5）保持 0° 平贴，过 0.5 后平滑随 q 折至 a4(bendAngle)。
func foldInnerStationaryDeg(flipProg, bendAngle float32) float32 {
	if flipProg <= foldHandoffProg {
		return 0
	}
	q := (flipProg - foldHandoffProg) / (1 - foldHandoffProg)
	return foldInnerBendDeg(bendAngle) * foldSmoothstep(q)
}

// foldStationaryOpacity 控制外屏下方固定内屏半页的显现时机：合盖静止态严格为 0 杜绝双层边框，盖板抬离 10° 后柔和显现。
func foldStationaryOpacity(flipProg float32) float32 {
	if flipProg <= 0.06 {
		return 0
	}
	if flipProg >= 0.18 {
		return 1
	}
	return foldSmoothstep((flipProg - 0.06) / 0.12)
}

// scheduleSurfaceFoldAngle 乐观更新桌面端折叠状态，并将外屏区（0°..47°）映射为模拟器 0°、
// 内屏区（53°..180°）映射为真实角度；跨面板切换时立即下发 DTUHID，同侧拖动按 45ms 节流合并。
func (a *app) scheduleSurfaceFoldAngle(s *pluginSurfaceSession, angle float64, immediate bool) {
	if s == nil {
		return
	}
	owner := a.windowOwner()
	clamped := clampFoldAngle(angle)
	prevSide := cmp.Or(s.foldSide, func() string {
		if s.foldInner {
			return "inner"
		}
		return "cover"
	}())
	prevAngle := s.foldAngle
	nextSide := foldNextSide(prevSide, clamped)
	sideChanged := nextSide != prevSide
	angleChanged := math.Abs(clamped-prevAngle) >= 0.05
	nextPose := foldPoseForSideAndAngle(nextSide, clamped)

	s.foldAngle = clamped
	s.foldSide = nextSide
	s.foldPose = nextPose
	// 跨屏或点击预设（含进入 130° 半折）都开启短暂过渡帧保护，过滤 iOS 唤醒淡入与左半屏瞬态模糊暗帧。
	if sideChanged || (immediate && angleChanged) {
		s.foldFlipAt = time.Now()
	}

	if sig := s.ensureFoldSideSig(); sig.Peek() != nextSide {
		sig.Set(nextSide)
	}
	if sig := s.ensureFoldAngleSig(); math.Abs(sig.Peek()-clamped) >= 0.25 {
		sig.Set(clamped)
	}
	if sig := s.ensureFoldPoseSig(); sig.Peek() != nextPose {
		sig.Set(nextPose)
	}
	pct := int(math.Round(clamped / 180 * 100))
	if sig := s.ensureFoldPctSig(); sig.Peek() != pct {
		sig.Set(pct)
	}
	if immediate {
		s.setFoldVisualAngle(clamped, "preset")
		s.triggerFoldShelfPeek(owner)
	} else {
		s.setFoldVisualAngle(clamped, "drag")
	}

	// 重复点击当前已落定的预设按钮仅轻探出滑块抽屉，不重复延长回声保护期或重发相同角度。
	if !sideChanged && !angleChanged && s.foldLastSentValid {
		return
	}

	// 外屏微启区（0°..47°）保持模拟器在 0° 外屏态，防止模拟器提前在 25° 切屏与界面迟滞区冲突。
	simAngle := clamped
	if nextSide == "cover" {
		simAngle = 0
	}

	// 跨面板翻盖或一键预设时设置 2.2s 回声保护期，锁定折轴方向与角度免受唤醒过渡帧污染。
	echoGuard := 1200 * time.Millisecond
	if immediate || sideChanged {
		echoGuard = 2200 * time.Millisecond
	}
	s.foldMu.Lock()
	s.pendingFoldAngle = simAngle
	s.foldDraggingUntil = time.Now().Add(echoGuard)
	flushNow := immediate || sideChanged
	skipNoop := !immediate && !sideChanged && nextSide == "cover" && s.foldLastSentValid && s.foldLastSentAngle == 0
	if skipNoop {
		if s.foldTimer != nil {
			s.foldTimer.Stop()
			s.foldTimer = nil
		}
		s.foldMu.Unlock()
		return
	}
	if flushNow {
		if s.foldTimer != nil {
			s.foldTimer.Stop()
			s.foldTimer = nil
		}
		s.foldLastSentAngle = simAngle
		s.foldLastSentValid = true
		s.foldMu.Unlock()
		owner.invokeSurfaceActionWithPayload(s, "fold_pose", map[string]any{"angle": simAngle})
		return
	}
	if s.foldTimer != nil {
		s.foldMu.Unlock()
		return
	}
	s.foldTimer = time.AfterFunc(45*time.Millisecond, func() {
		s.foldMu.Lock()
		v := s.pendingFoldAngle
		s.foldTimer = nil
		s.foldLastSentAngle = v
		s.foldLastSentValid = true
		s.foldMu.Unlock()
		owner.invokeSurfaceActionWithPayload(s, "fold_pose", map[string]any{"angle": v})
	})
	s.foldMu.Unlock()
}

func (a *app) nudgeSurfaceFoldAngle(s *pluginSurfaceSession, ev ui.ScrollEvent) bool {
	if s == nil || s.disconnected || s.loading || s.err != "" {
		return true
	}
	if ev.Momentum {
		return true
	}
	delta := ev.DY
	if math.Abs(float64(ev.DX)) > math.Abs(float64(ev.DY)) {
		delta = ev.DX
	}
	if delta == 0 {
		return true
	}
	step := 5.0
	if delta < 0 {
		step = -5.0
	}
	next := clampFoldAngle(math.Round((s.foldAngle+step)/5) * 5)
	if next != s.foldAngle {
		a.scheduleSurfaceFoldAngle(s, next, false)
	}
	return true
}

// foldStageSize 直接按当前窗口尺寸实时推导折叠屏舞台宽高，消除首帧/缩放读取旧 stageRef.Bounds() 的滞后。
func (a *app) foldStageSize(s *pluginSurfaceSession) (float32, float32) {
	owner := a.windowOwner()
	s.mu.Lock()
	isRightRail := s.result.ToolbarLayout == "right"
	s.mu.Unlock()
	if ui.InWindow() {
		ws := ui.Current().Size().Get()
		w := ws.Width
		h := ws.Height - titleHeight() - 1 - deviceStatusBarHeight()
		if !s.detached() {
			owner.sigs.layoutSig().Get()
			w = owner.deviceDockWidth() - 1
			if b := s.stageRef.Bounds(); b.H > 0 {
				h = b.H
			}
		}
		if isRightRail {
			w -= deviceRightRailWidth() + 1
		}
		if w > 0 && h > 0 {
			return max(w, 120), max(h, 120)
		}
	}
	if b := s.stageRef.Bounds(); b.W > 0 && b.H > 0 {
		return b.W, b.H
	}
	return 640, 560
}

// drawFoldPoseDock 1:1 复刻 Claude 桌面端 iPhone Duo 的三按钮底部胶囊与无缝滑出式粗胶囊滑块（data-hinge-shelf）：
//   - 底部保留「合盖 (0°) / 半折 (130°) / 展开 (180°)」3 颗方向联动按钮；
//   - 悬停任意按钮、拖动滑块或点击预设后 1s 展示窗内，上方等宽深色滑块抽屉顺滑滑出，离开后 400ms 顺滑收回；
//   - 内部为深灰粗轨道 + 左侧浅灰填充 + 纯白竖胶囊滑块；悬停时气泡对齐对应按钮，拖动时百分比实时跟随白块。
func (a *app) drawFoldPoseDock(s *pluginSurfaceSession) {
	owner := a.windowOwner()
	m := L()
	ui.DynamicOn(func() bool {
		s.trackState()
		return s.foldable
	}, func(foldable bool) {
		if !foldable {
			return
		}
		hoverSig := s.ensureFoldHoverSig()
		peekSig := s.ensureFoldPeekSig()
		hoverBtnSig := s.ensureFoldHoverBtnSig()
		dragSig := s.ensureFoldSliderDragSig()
		poseSig := s.ensureFoldPoseSig()
		axisSig := s.ensureFoldAxisSig()
		pctSig := s.ensureFoldPctSig()

		// 点击预设按钮时白块与机身翻盖保持同节奏滑行；拖动时 1:1 紧跟指针零延迟。
		thumbAnim := ui.Animation{Duration: 420 * time.Millisecond, Ease: ui.CubicBezier(0.30, 0.06, 0.20, 1.0)}
		thumbAngle := ui.NewAnimated(float32(clampFoldAngle(s.foldAngle)), thumbAnim)
		var lastSeq uint64
		ui.Watch(s.ensureFoldTargetSig().Get, func(ev, _ foldAngleTarget) {
			if ev.seq == 0 || ev.seq == lastSeq {
				return
			}
			lastSeq = ev.seq
			target := float32(clampFoldAngle(ev.angle))
			if ev.mode == "jump" || ev.mode == "drag" {
				thumbAngle.Jump(target)
			} else {
				thumbAngle.Animate(target, thumbAnim)
			}
		})

		shelfOpen := func() bool {
			return hoverSig.Get() || dragSig.Get() || peekSig.Get()
		}
		shelfAnim := ui.NewAnimated(0, ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut})
		ui.Watch(shelfOpen, func(open, _ bool) {
			if open {
				shelfAnim.Animate(1, ui.Animation{Duration: 180 * time.Millisecond, Ease: ui.EaseOut})
			} else {
				shelfAnim.Animate(0, ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseIn})
			}
		})

		dockBg := style.RGB(24, 24, 26)
		dockBorder := style.RGBA(255, 255, 255, 0.14)
		btnHover := style.RGBA(255, 255, 255, 0.08)
		btnActive := style.RGBA(255, 255, 255, 0.16)
		iconMuted := style.RGBA(235, 235, 240, 0.72)
		trackBg := style.RGB(48, 48, 52)
		trackFill := style.RGB(132, 132, 138)
		badgeBg := style.RGB(42, 42, 46)

		btnW := sz(32)
		btnH := sz(30)
		btnGap := sz(4)
		pillPad := sz(4)
		joinPad := sz(2)
		trackW := btnW*3 + btnGap*2
		pillW := trackW + pillPad*2
		pillH := btnH + pillPad*2
		dockSpanW := pillW + sz(56)
		trackH := sz(18)
		drawerH := trackH + pillPad + joinPad + 1
		thumbW := sz(16)
		thumbH := sz(18)
		pillR := sz(11)
		trackR := sz(6)
		thumbR := sz(5)
		var zeroR float32

		applyTrackX := func(localX float32) {
			usable := max(trackW-thumbW, 1)
			frac := min(max((localX-thumbW/2)/usable, 0), 1)
			deg := float64(frac) * 180.0
			if math.Abs(deg-s.foldAngle) >= 0.05 {
				owner.scheduleSurfaceFoldAngle(s, deg, false)
			}
		}

		dock := ui.Column().Key("fold-claude-dock").Style(
			style.Position(style.Absolute),
			style.Bottom(sz(10)),
			style.Left(func() float32 {
				sw, _ := owner.foldStageSize(s)
				if sw <= dockSpanW+8 {
					return 4
				}
				return (sw - dockSpanW) / 2
			}),
			style.Width(dockSpanW),
			style.Align(style.Center),
		)

		dock.Children(func() {
			// 1. 顶部浮动文字 / 百分比气泡
			ui.Dynamic(func() {
				dragging := dragSig.Get()
				hoveredBtn := hoverBtnSig.Get()
				if !dragging && hoveredBtn == "" {
					return
				}
				var label string
				if dragging {
					label = fmt.Sprintf("%d%%", pctSig.Get())
				} else {
					switch hoveredBtn {
					case "closed":
						label = m.DeviceFoldClosed()
					case "half":
						label = m.DeviceFoldHalf()
					case "open":
						label = m.DeviceFoldOpen()
					}
				}
				if label == "" {
					return
				}
				ui.Box().Key("fold-floating-badge").Style(
					style.Margin(0, 0, sz(5), 0),
					style.Padding(3, 8),
					style.Radius(rRow),
					style.Background(badgeBg),
					style.BorderWidth(hairline),
					style.BorderColor(dockBorder),
					style.Shadow(style.BoxShadow{Y: 3, Blur: 10, Color: style.RGBA(0, 0, 0, 0.45)}),
					ui.LivePose(func() style.Transform {
						if dragging {
							frac := min(max(thumbAngle.Get()/180, 0), 1)
							return style.Transform{X: (frac - 0.5) * (trackW - thumbW)}
						}
						switch hoveredBtn {
						case "closed":
							return style.Transform{X: -(btnW + btnGap)}
						case "open":
							return style.Transform{X: btnW + btnGap}
						default:
							return style.Transform{}
						}
					}),
				).IgnoreInput(true).Children(func() {
					smallText(label, white, style.FontFeatures("tnum"), style.SingleLine(true))
				})
			})

			// 2+3. 底部一体化三层叠层外壳（对齐 Claude data-hinge-shelf）：
			//   - 层 1：底部胶囊底壳（圆角、边框、内边距恒定不变，彻底消除抽屉收起瞬间的 2px 跳变和横线闪烁）；
			//   - 层 2：上方滑块抽屉（向下延伸 pillR 无缝覆盖底壳上圆角与顶边框，随 shelfAnim 纯 GPU 滑入滑出）；
			//   - 层 3：顶层三按钮行（始终位于最上层且 Y 坐标恒定，绝不被抽屉遮挡或抖动）。
			ui.Box().Key("fold-dock-shell").Style(
				style.Width(pillW),
				style.Height(drawerH+pillH),
			).Children(func() {
				// 层 1：恒定底部三按钮胶囊底壳
				ui.Box().Key("fold-pose-pill-bg").Style(
					style.Position(style.Absolute),
					style.Left(0),
					style.Right(0),
					style.Bottom(0),
					style.Height(pillH),
					style.Radius(pillR),
					style.Background(dockBg),
					style.BorderWidth(1),
					style.BorderColor(dockBorder),
					style.Shadow(style.BoxShadow{Y: 6, Blur: 18, Color: style.RGBA(0, 0, 0, 0.48)}),
				).IgnoreInput(true)

				// 层 2：无缝滑出式滑块抽屉（延伸 pillR 覆盖底部胶囊顶边，收起时不拦截点击）
				shelfClipH := drawerH + pillR
				ui.Box().Key("fold-slider-clip").Style(
					style.Position(style.Absolute),
					style.Left(0),
					style.Right(0),
					style.Top(0),
					style.Height(shelfClipH),
					style.Overflow(style.Clip),
				).IgnoreInput(func() bool {
					return !shelfOpen()
				}).Children(func() {
					drawer := ui.Box().Key("fold-slider-drawer").Style(
						style.Width(pillW),
						style.Height(shelfClipH),
						style.Padding(pillPad, pillPad, joinPad+pillR, pillPad),
						style.Radius(pillR, pillR, zeroR, zeroR),
						style.Background(dockBg),
						style.BorderWidth(1, 1, 0, 1),
						style.BorderColor(dockBorder),
						ui.LivePose(func() style.Transform {
							p := shelfAnim.Get()
							return style.Transform{Y: (1 - p) * (shelfClipH + 2)}
						}),
						ui.LiveOpacity(func() float32 {
							return min(max(shelfAnim.Get()*1.8, 0), 1)
						}),
					)
					drawer.OnHover(func(in bool) {
						s.setFoldHoverPart(owner, "slider", in)
					})
					drawer.OnScroll(func(ev ui.ScrollEvent) bool {
						return owner.nudgeSurfaceFoldAngle(s, ev)
					})
					drawer.Children(func() {
						track := ui.Box().Key("fold-slider-track").Style(
							style.Width(trackW),
							style.Height(trackH),
							style.Radius(trackR),
							style.Background(trackBg),
							style.Overflow(style.Clip),
							style.Cursor(style.CursorPointer),
						).Ref(&s.foldTrackRef).Role(ui.RoleSlider).Label(m.DeviceFoldAngle())
						track.OnPointer(func(ev ui.PointerEvent) {
							if s.disconnected || s.loading || s.err != "" || ev.Button != 0 {
								return
							}
							switch ev.Kind {
							case ui.PointerPress:
								dragSig.Set(true)
								applyTrackX(ev.X)
							case ui.PointerMove:
								if dragSig.Peek() {
									applyTrackX(ev.X)
								}
							case ui.PointerRelease, ui.PointerCancel:
								if dragSig.Peek() {
									applyTrackX(ev.X)
									dragSig.Set(false)
									s.setFoldHoverPart(owner, "slider", s.foldSliderHovered)
								}
							}
						})
						track.Children(func() {
							ui.Box().Key("fold-slider-fill").Style(
								style.Position(style.Absolute),
								style.Left(0),
								style.Top(0),
								style.Width(trackW),
								style.Height(trackH),
								style.Background(trackFill),
								ui.LivePose(func() style.Transform {
									frac := min(max(thumbAngle.Get()/180, 0), 1)
									fillEnd := frac*(trackW-thumbW) + thumbW/2
									return style.Transform{X: fillEnd - trackW}
								}),
							).IgnoreInput(true)
							ui.Box().Key("fold-slider-thumb").Style(
								style.Position(style.Absolute),
								style.Left(0),
								style.Top(0),
								style.Width(thumbW),
								style.Height(thumbH),
								style.Radius(thumbR),
								style.Background(white),
								style.Shadow(style.BoxShadow{Y: 1, Blur: 4, Color: style.RGBA(0, 0, 0, 0.45)}),
								ui.LivePose(func() style.Transform {
									frac := min(max(thumbAngle.Get()/180, 0), 1)
									return style.Transform{X: frac * (trackW - thumbW)}
								}),
							).IgnoreInput(true)
						})
					})
				})

				// 层 3：顶层三按钮交互行（合盖 / 半折 / 展开，恒定位置零跳动）
				pill := ui.Row().Key("fold-pose-pill").Style(
					style.Position(style.Absolute),
					style.Left(0),
					style.Right(0),
					style.Bottom(0),
					style.Height(pillH),
					style.Padding(pillPad),
					style.Gap(btnGap),
					style.Align(style.Center),
					style.Justify(style.Center),
				)
				pill.OnHover(func(in bool) {
					s.setFoldHoverPart(owner, "pill", in)
					if !in {
						hoverBtnSig.Set("")
					}
				})
				pill.OnScroll(func(ev ui.ScrollEvent) bool {
					return owner.nudgeSurfaceFoldAngle(s, ev)
				})
				pill.Children(func() {
					type poseOption struct {
						id    string
						label string
						angle float64
					}
					opts := []poseOption{
						{"closed", m.DeviceFoldClosed(), foldPresetClosed},
						{"half", m.DeviceFoldHalf(), foldPresetHalf},
						{"open", m.DeviceFoldOpen(), foldPresetOpen},
					}
					for _, opt := range opts {
						o := opt
						btn := ui.Box().Key("fold-btn-"+o.id).Style(
							style.Width(btnW),
							style.Height(btnH),
							style.Radius(rRow),
							style.Align(style.Center),
							style.Justify(style.Center),
							style.Background(func() style.Color {
								if poseSig.Get() == o.id {
									return btnActive
								}
								return style.Transparent
							}),
							style.Hover(style.Background(btnHover)),
							hoverColorTransition,
						).Role(ui.RoleButton).Label(o.label).
							Disabled(func() bool {
								s.trackState()
								return s.disconnected || s.loading || s.err != ""
							})
						btn.OnHover(func(in bool) {
							if in {
								hoverBtnSig.Set(o.id)
							} else if hoverBtnSig.Peek() == o.id {
								hoverBtnSig.Set("")
							}
						})
						btn.Children(func() {
							type iconState struct {
								axis   string
								active bool
							}
							ui.DynamicOn(func() iconState {
								return iconState{
									axis:   axisSig.Get(),
									active: poseSig.Get() == o.id,
								}
							}, func(st iconState) {
								fg := iconMuted
								if st.active {
									fg = white
								}
								styledIcon(foldPoseIcon(st.axis, o.id), sz(16), fg)
							})
						})
						btn.OnClick(func() {
							owner.scheduleSurfaceFoldAngle(s, o.angle, true)
						})
					}
				})
			})
		})
	})
}

// drawFoldableBookCanvas 实现确定性的三态刚体折叠引擎（纯 Metal SDF 片元着色器，零 Overflow(Clip) CPU 遮罩）：
//   - 状态 A（内屏态 flipProg=1）：对称双半页书本（180°..53° 按 Claude a4 折角 + 3280px 透视 + u8 退深）；
//   - 状态 B（外屏态 flipProg=0）：单一居中外屏机身（含非对称外圆角 + 齐平金属铰链脊线，下层内屏完全隐藏零重影）；
//     在 0°..47° 内拖滑块时外屏绕脊线轻柔微启 0°..22°，不误切模拟器屏幕；
//   - 状态 C（原子翻盖 flipProg: 0 ↔ 1，520ms）：
//   - p ∈ [0, 0.5)：外屏盖板绕中心脊线翻至 88° 侧立面，下方固定内屏半页在盖板抬离后柔和显现；
//   - p = 0.5：88° 原子交接（零 90° 奇异点、零 ScaleX:-1 镜像补丁、零双层重影边框）；
//   - p ∈ [0.5, 1.0]：内屏活动半页由 88° 展平至 a4(bendAngle)，整机同步平移居中。
func (a *app) drawFoldableBookCanvas(
	s *pluginSurfaceSession,
	_ plugin.SurfaceOpenResult,
	bendAngle, flipProg, animScale, animRotZ, animRotX, animRotY, animOp *ui.Animated,
	originX, originY *ui.Signal[float32],
) {
	owner := a.windowOwner()
	axisSig := s.ensureFoldAxisSig()
	innerReadySig := s.ensureFoldInnerReadySig()
	coverReadySig := s.ensureFoldCoverReadySig()

	ui.Box().Key("fold-stage-wrap-"+s.deviceID).Style(
		style.Width(style.Fill),
		style.Height(style.Fill),
	).Children(func() {
		ui.DynamicOn(func() string {
			return cmp.Or(axisSig.Get(), "vertical")
		}, func(axis string) {
			refSize := image.Pt(1280, 900)
			if axis == "horizontal" {
				refSize = image.Pt(900, 1280)
			}
			calcBook := func() (float32, float32, float32, float32) {
				sw, sh := owner.foldStageSize(s)
				ox, oy, fw, fh, _ := surfaceFittedRectForFold(ui.Rect{W: sw, H: sh}, refSize, true, axis)
				return ox, oy, max(fw, 40), max(fh, 40)
			}

			// 按 Claude duoFrames 真实硬件比例计算钛金外框、纯黑 OLED 内黑边与大 R 角：
			// 内屏圆角占短边 8.2%（~33pt），纯黑黑边占 2.4%（~9.5pt），外钛金框 2.5pt，外圆角 ~45pt。
			_, _, initFW, initFH := calcBook()
			shortSide := min(initFW, initFH)
			var bezelRing float32 = 2.5
			bezelBlack := min(max(shortSide*0.024, sz(7)), sz(10))
			bezelPad := bezelRing + bezelBlack
			innerR := min(max(shortSide*0.082, sz(18)), sz(34))
			glassR := innerR + bezelBlack
			outerR := glassR + bezelRing
			spineR := sz(10)
			coverSpineGlassR := max(spineR-bezelRing, sz(6))
			coverSpineInnerR := sz(4)
			coverSpinePad := bezelBlack + 3
			hwBtnR := full(4)
			var zeroR float32
			var zeroPad float32
			notchW := float32(3.5)
			notchH := bezelRing + 0.5
			stageBg := foldStageBgColor()
			titaniumRim := style.RGB(98, 98, 102)
			titaniumWall := style.RGB(84, 84, 88)
			oledBlack := style.RGB(0, 0, 0)
			spineBg := style.RGB(112, 112, 118)
			hwBtnBg := style.RGB(108, 108, 114)
			hwBtnHover := style.RGB(156, 156, 164)
			hwBtnActive := style.RGB(196, 196, 206)
			m := L()
			sideSig := s.ensureFoldSideSig()

			// drawHardwareButtons 在折叠屏真实硬件侧边框上渲染可点击的音量+ / 音量- / 电源侧键，
			// 位置与比例严格按 Claude duoFrames 规格随横竖朝向与开合态同步贴合机身，
			// 并在 130° 半折露出 3D 钛金侧壁时同步外移贴附外墙不埋没。
			drawHardwareButtons := func(layerPrefix string, forCover bool, wallDepthFn func() float32) {
				isDisabled := func() bool {
					s.trackState()
					return s.disconnected || s.loading || s.err != ""
				}
				ignoreWhenInactive := func() bool {
					if forCover {
						return sideSig.Get() != "cover"
					}
					return sideSig.Get() != "inner"
				}
				// edge: "top" | "right" | "left"，from/length 为占所属半页边长的比例。
				addButton := func(id, actionID, label, edge string, from, length float32) {
					pressedSig := ui.NewSignal(false)
					hoveredSig := ui.NewSignal(false)
					btn := ui.Box().Key(layerPrefix + "-hw-" + id).Role(ui.RoleButton).Label(label).Tooltip(label).
						Disabled(isDisabled).
						IgnoreInput(ignoreWhenInactive)
					var pillPos []style.Attr
					var pillRadius style.Attr
					var pressDx, pressDy float32
					var followWallX, followWallY bool
					switch edge {
					case "top":
						btn.Style(
							style.Position(style.Absolute),
							style.Top(-9),
							style.Height(13),
							style.Left(func() float32 {
								_, _, fw, _ := calcBook()
								span := fw + bezelPad*2
								if axis == "vertical" {
									span = fw/2 + bezelPad
								}
								return span * from
							}),
							style.Width(func() float32 {
								_, _, fw, _ := calcBook()
								span := fw + bezelPad*2
								if axis == "vertical" {
									span = fw/2 + bezelPad
								}
								return max(span*length, sz(16))
							}),
							style.Cursor(style.CursorPointer),
						)
						pillPos = []style.Attr{style.Left(0), style.Right(0), style.Bottom(4), style.Height(4)}
						pillRadius = style.Radius(hwBtnR, hwBtnR, zeroR, zeroR)
						pressDy = 1.5
						followWallY = axis == "horizontal"
					case "right":
						btn.Style(
							style.Position(style.Absolute),
							style.Right(-9),
							style.Width(13),
							style.Top(func() float32 {
								_, _, _, fh := calcBook()
								return (fh + bezelPad*2) * from
							}),
							style.Height(func() float32 {
								_, _, _, fh := calcBook()
								return max((fh+bezelPad*2)*length, sz(22))
							}),
							style.Cursor(style.CursorPointer),
						)
						pillPos = []style.Attr{style.Top(0), style.Bottom(0), style.Left(4), style.Width(4)}
						pillRadius = style.Radius(zeroR, hwBtnR, hwBtnR, zeroR)
						pressDx = -1.5
						followWallX = axis == "vertical"
					case "left":
						btn.Style(
							style.Position(style.Absolute),
							style.Left(-9),
							style.Width(13),
							style.Top(func() float32 {
								_, _, _, fh := calcBook()
								return (fh/2 + bezelPad) * from
							}),
							style.Height(func() float32 {
								_, _, _, fh := calcBook()
								return max((fh/2+bezelPad)*length, sz(16))
							}),
							style.Cursor(style.CursorPointer),
						)
						pillPos = []style.Attr{style.Top(0), style.Bottom(0), style.Right(4), style.Width(4)}
						pillRadius = style.Radius(hwBtnR, zeroR, zeroR, hwBtnR)
						pressDx = 1.5
					}
					btn.OnHover(func(in bool) {
						hoveredSig.Set(in)
						if !in {
							pressedSig.Set(false)
						}
					})
					btn.OnPointer(func(ev ui.PointerEvent) {
						if ev.Button != 0 || isDisabled() {
							return
						}
						switch ev.Kind {
						case ui.PointerPress:
							pressedSig.Set(true)
						case ui.PointerRelease, ui.PointerCancel:
							pressedSig.Set(false)
						}
					})
					btn.OnClick(func() {
						if !isDisabled() {
							owner.invokeSurfaceAction(s, actionID)
						}
					})
					btn.Children(func() {
						attrs := append([]style.Attr{
							style.Position(style.Absolute),
							pillRadius,
							style.Background(func() style.Color {
								if pressedSig.Get() {
									return hwBtnActive
								}
								if hoveredSig.Get() {
									return hwBtnHover
								}
								return hwBtnBg
							}),
							ui.LivePose(func() style.Transform {
								var dx, dy float32
								if wallDepthFn != nil {
									w := wallDepthFn()
									if followWallX {
										dx += w
									}
									if followWallY {
										dy -= w
									}
								}
								if pressedSig.Get() {
									dx += pressDx
									dy += pressDy
								}
								return style.Transform{X: dx, Y: dy}
							}),
						}, pillPos...)
						ui.Box().Style(attrs...).IgnoreInput(true)
					})
				}

				if axis == "horizontal" {
					// 横折（笔记本态）：左缘为音量+ / 音量-，顶缘偏左为电源键（与外屏横持一一对应）。
					addButton("vol-up", "volume_up", m.DeviceControlVolumeUp(), "left", 0.254, 0.132)
					addButton("vol-down", "volume_down", m.DeviceControlVolumeDown(), "left", 0.418, 0.128)
					addButton("power", "lock", m.DeviceControlPower(), "top", 0.286, 0.156)
					return
				}
				// 竖折（书本态）：右半页顶缘为音量- / 音量+，右缘偏上为电源键（与 Claude duoFrames 1:1 对齐）。
				addButton("vol-down", "volume_down", m.DeviceControlVolumeDown(), "top", 0.454, 0.128)
				addButton("vol-up", "volume_up", m.DeviceControlVolumeUp(), "top", 0.614, 0.132)
				addButton("power", "lock", m.DeviceControlPower(), "right", 0.286, 0.156)
			}

			// 整机根容器：仅负责合盖/展开中心平移动画、长焦退深缩放 u8 与 90° 旋转动画。
			deviceRoot := ui.Box().Key("fold-device-root-"+axis).Style(
				style.Position(style.Absolute),
				style.Left(func() float32 {
					ox, _, _, _ := calcBook()
					return ox - bezelPad
				}),
				style.Top(func() float32 {
					_, oy, _, _ := calcBook()
					return oy - bezelPad
				}),
				style.Width(func() float32 {
					_, _, fw, _ := calcBook()
					return fw + bezelPad*2
				}),
				style.Height(func() float32 {
					_, _, _, fh := calcBook()
					return fh + bezelPad*2
				}),
				ui.LivePose(func() style.Transform {
					_, _, fw, fh := calcBook()
					p := min(max(flipProg.Get(), 0), 1)
					ang := bendAngle.Get()
					shiftFrac := float32(math.Pow(float64(1-p), 1.5))
					var sx, sy, span float32
					if axis == "horizontal" {
						// 横折外屏位于上半页 [0, fh/2]，合盖时整机下移 +fh/4 落定舞台正中。
						sy = (fh / 4) * shiftFrac
						span = fh
					} else {
						// 竖折外屏位于右半页 [fw/2, fw]，合盖时整机左移 -fw/4 落定舞台正中。
						sx = -(fw / 4) * shiftFrac
						span = fw
					}
					var recede float32
					if p >= foldHandoffProg {
						q := (p - foldHandoffProg) / (1 - foldHandoffProg)
						bend := foldInnerBendDeg(ang)
						recede = 1 - (1-foldRecedeScale(bend, span))*foldSmoothstep(q)
					} else {
						recede = foldRecedeScale(foldCoverAjarDeg(ang)*(1-p/foldHandoffProg), span)
					}
					rx := animRotX.Get()
					ry := animRotY.Get()
					rz := animRotZ.Get()
					sc := animScale.Get() * recede
					var persp float32
					if rx != 0 || ry != 0 {
						persp = foldPerspective(span)
					}
					return style.Transform{
						X:           sx,
						Y:           sy,
						Scale:       sc,
						Rotate:      rz,
						RotateX:     rx,
						RotateY:     ry,
						Perspective: persp,
						OriginX:     style.Frac(originX.Get()),
						OriginY:     style.Frac(originY.Get()),
					}
				}),
				ui.LiveOpacity(animOp),
			)

			// 通用光学阴影闭包：完全按当前 3D 翻角计算，零额外纹理或模糊滤镜。
			stationaryOp := func() float32 {
				return foldStationaryOpacity(flipProg.Get())
			}
			swingOp := func() float32 {
				if flipProg.Get() >= foldHandoffProg {
					return 1
				}
				return 0
			}
			coverOp := func() float32 {
				if flipProg.Get() < foldHandoffProg {
					return 1
				}
				return 0
			}
			// 固定半页遮挡/视角衰减：盖板抬起阶段投射柔和遮挡阴影；展开与半折态严格走 Claude 自发光曲线（≤53° 零压暗）。
			stationaryShadeOp := func() float32 {
				p := flipProg.Get()
				if p < foldHandoffProg {
					u := min(max(p/foldHandoffProg, 0), 1)
					return (1 - u) * 0.34
				}
				return foldScreenDimOpacity(foldInnerStationaryDeg(p, bendAngle.Get()))
			}
			// 活动半页（内屏左/下叶）：严格走 Claude 自发光衰减曲线，180°/130° 零压暗、88° 侧立交接时自然变暗。
			swingShadeOp := func() float32 {
				p := flipProg.Get()
				if p < foldHandoffProg {
					return 0
				}
				return foldScreenDimOpacity(foldInnerSwingDeg(p, bendAngle.Get()))
			}
			// 外屏盖板：合盖与微启态（0°..47°）零压暗，翻至 88° 侧立时柔和变暗至 0.42。
			coverShadeOp := func() float32 {
				p := flipProg.Get()
				if p >= foldHandoffProg {
					return 0
				}
				return foldScreenDimOpacity(foldCoverFlipDeg(p, bendAngle.Get()))
			}
			stationaryWallDepth := func() float32 {
				return foldTitaniumWallDepth(foldInnerStationaryDeg(flipProg.Get(), bendAngle.Get()))
			}
			swingWallDepth := func() float32 {
				return foldTitaniumWallDepth(foldInnerSwingDeg(flipProg.Get(), bendAngle.Get()))
			}

			drawHalfImage := func(halfIdx int, rTL, rTR, rBR, rBL float32) {
				ui.DynamicOn(func() bool {
					return innerReadySig.Get() && s.foldSplitAxis == axis
				}, func(ready bool) {
					if !ready {
						return
					}
					bmp := s.foldBmpA
					if halfIdx == 1 {
						bmp = s.foldBmpB
					}
					if bmp != nil {
						ui.Image(bmp).Fit(ui.FillBox).Style(
							style.Width(style.Fill),
							style.Height(style.Fill),
							style.Radius(rTL, rTR, rBR, rBL),
						)
					}
				})
			}

			drawCoverImage := func(rTL, rTR, rBR, rBL float32) {
				ui.DynamicOn(func() bool {
					return coverReadySig.Get() && s.foldCoverAxis == axis
				}, func(ready bool) {
					if !ready || s.foldCoverBmp == nil {
						return
					}
					ui.Image(s.foldCoverBmp).Fit(ui.FillBox).Style(
						style.Width(style.Fill),
						style.Height(style.Fill),
						style.Radius(rTL, rTR, rBR, rBL),
					)
				})
			}

			deviceRoot.Children(func() {
				if axis == "horizontal" {
					// 横折（笔记本形态）：
					//   - 层 1：内屏上半页 [0, halfH]（固定侧，绕底边中轴 OriginY=1 向观察者折 RotateX(-deg)）
					//   - 层 2：内屏下半页 [halfH, fullH]（活动侧，p >= 0.5 时由 RotateX(+88°) 展平至 +bend）
					//   - 层 3：独立外屏机身 [0, halfH]（顶外圆角 + 底齐平金属脊线，p < 0.5 时由 -ajar 翻至 -88°）
					// 1. 内屏上半页（固定侧）
					ui.Box().Key("fold-h-inner-top").Style(
						style.Position(style.Absolute),
						style.Left(0),
						style.Top(0),
						style.Right(0),
						style.Height(func() float32 {
							_, _, _, fh := calcBook()
							return fh/2 + bezelPad
						}),
						ui.LivePose(func() style.Transform {
							_, _, _, fh := calcBook()
							tilt := foldInnerStationaryDeg(flipProg.Get(), bendAngle.Get())
							var persp float32
							if tilt > 0.005 {
								persp = foldPerspective(fh)
							} else {
								tilt = 0
							}
							return style.Transform{
								RotateX:     -tilt,
								Perspective: persp,
								OriginX:     style.Frac(0.5),
								OriginY:     style.Frac(1),
							}
						}),
						ui.LiveOpacity(stationaryOp),
					).Children(func() {
						// 3D 钛合金外侧壁背板（随折角上移露出机身厚度）
						ui.Box().Style(
							style.Position(style.Absolute),
							style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
							style.Radius(outerR, outerR, zeroR, zeroR),
							style.Background(titaniumWall),
							ui.LivePose(func() style.Transform {
								return style.Transform{Y: -stationaryWallDepth()}
							}),
						).IgnoreInput(true)
						// 正面钛合金外环 + 纯黑 OLED 屏幕黑边
						ui.Box().Style(
							style.Position(style.Absolute),
							style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
							style.Padding(bezelRing, bezelRing, zeroPad, bezelRing),
							style.Radius(outerR, outerR, zeroR, zeroR),
							style.Background(titaniumRim),
						).IgnoreInput(true).Children(func() {
							ui.Box().Style(
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Padding(bezelBlack, bezelBlack, zeroPad, bezelBlack),
								style.Radius(glassR, glassR, zeroR, zeroR),
								style.Background(oledBlack),
							).IgnoreInput(true).Children(func() {
								ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Ref(&s.foldRefA).IgnoreInput(true).Children(func() {
									drawHalfImage(0, innerR, innerR, zeroR, zeroR)
									ui.Box().Style(
										style.Position(style.Absolute),
										style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
										style.Radius(innerR, innerR, zeroR, zeroR),
										style.Background(oledBlack),
										ui.LiveOpacity(stationaryShadeOp),
									).IgnoreInput(true)
								})
							})
						})
						// 折轴两端微小金属铰链缺口（仅切开外圈钛金环，对齐 Claude foldTab）
						ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Bottom(0), style.Width(notchH), style.Height(notchW), style.Background(stageBg)).IgnoreInput(true)
						ui.Box().Style(style.Position(style.Absolute), style.Right(0), style.Bottom(0), style.Width(notchH), style.Height(notchW), style.Background(stageBg)).IgnoreInput(true)
						drawHardwareButtons("fold-h-inner", false, stationaryWallDepth)
					})

					// 2. 内屏下半页（活动侧，p >= 0.5 可见）
					ui.Box().Key("fold-h-inner-bot").Style(
						style.Position(style.Absolute),
						style.Left(0),
						style.Top(func() float32 {
							_, _, _, fh := calcBook()
							return fh/2 + bezelPad
						}),
						style.Right(0),
						style.Height(func() float32 {
							_, _, _, fh := calcBook()
							return fh/2 + bezelPad
						}),
						ui.LivePose(func() style.Transform {
							_, _, _, fh := calcBook()
							deg := foldInnerSwingDeg(flipProg.Get(), bendAngle.Get())
							var persp float32
							if deg > 0.005 {
								persp = foldPerspective(fh)
							} else {
								deg = 0
							}
							return style.Transform{
								RotateX:     deg,
								Perspective: persp,
								OriginX:     style.Frac(0.5),
								OriginY:     style.Frac(0),
							}
						}),
						ui.LiveOpacity(swingOp),
					).Children(func() {
						ui.Box().Style(
							style.Position(style.Absolute),
							style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
							style.Radius(zeroR, zeroR, outerR, outerR),
							style.Background(titaniumWall),
							ui.LivePose(func() style.Transform {
								return style.Transform{Y: swingWallDepth()}
							}),
						).IgnoreInput(true)
						ui.Box().Style(
							style.Position(style.Absolute),
							style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
							style.Padding(zeroPad, bezelRing, bezelRing, bezelRing),
							style.Radius(zeroR, zeroR, outerR, outerR),
							style.Background(titaniumRim),
						).IgnoreInput(true).Children(func() {
							ui.Box().Style(
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Padding(zeroPad, bezelBlack, bezelBlack, bezelBlack),
								style.Radius(zeroR, zeroR, glassR, glassR),
								style.Background(oledBlack),
							).IgnoreInput(true).Children(func() {
								ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Ref(&s.foldRefB).IgnoreInput(true).Children(func() {
									drawHalfImage(1, zeroR, zeroR, innerR, innerR)
									ui.Box().Style(
										style.Position(style.Absolute),
										style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
										style.Radius(zeroR, zeroR, innerR, innerR),
										style.Background(oledBlack),
										ui.LiveOpacity(swingShadeOp),
									).IgnoreInput(true)
								})
							})
						})
						ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Width(notchH), style.Height(notchW), style.Background(stageBg)).IgnoreInput(true)
						ui.Box().Style(style.Position(style.Absolute), style.Right(0), style.Top(0), style.Width(notchH), style.Height(notchW), style.Background(stageBg)).IgnoreInput(true)
					})

					// 3. 独立外屏机身（p < 0.5 可见，顶外圆角 + 底齐平金属脊线）
					ui.Box().Key("fold-h-cover").Style(
						style.Position(style.Absolute),
						style.Left(0),
						style.Top(0),
						style.Right(0),
						style.Height(func() float32 {
							_, _, _, fh := calcBook()
							return fh/2 + bezelPad
						}),
						ui.LivePose(func() style.Transform {
							_, _, _, fh := calcBook()
							deg := foldCoverFlipDeg(flipProg.Get(), bendAngle.Get())
							var persp float32
							if deg > 0.005 {
								persp = foldPerspective(fh)
							} else {
								deg = 0
							}
							return style.Transform{
								RotateX:     -deg,
								Perspective: persp,
								OriginX:     style.Frac(0.5),
								OriginY:     style.Frac(1),
							}
						}),
						ui.LiveOpacity(coverOp),
					).Children(func() {
						ui.Box().Style(
							style.Position(style.Absolute),
							style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
							style.Padding(bezelRing),
							style.Radius(outerR, outerR, spineR, spineR),
							style.Background(titaniumRim),
						).IgnoreInput(true).Children(func() {
							ui.Box().Style(
								style.Width(style.Fill),
								style.Height(style.Fill),
								style.Padding(bezelBlack, bezelBlack, coverSpinePad, bezelBlack),
								style.Radius(glassR, glassR, coverSpineGlassR, coverSpineGlassR),
								style.Background(oledBlack),
							).IgnoreInput(true).Children(func() {
								ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Ref(&s.foldCoverRef).IgnoreInput(true).Children(func() {
									drawCoverImage(innerR, innerR, coverSpineInnerR, coverSpineInnerR)
									ui.Box().Style(
										style.Position(style.Absolute),
										style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
										style.Radius(innerR, innerR, coverSpineInnerR, coverSpineInnerR),
										style.Background(oledBlack),
										ui.LiveOpacity(coverShadeOp),
									).IgnoreInput(true)
								})
							})
						})
						ui.Box().Key("fold-h-cover-spine").Style(
							style.Position(style.Absolute),
							style.Left(spineR),
							style.Right(spineR),
							style.Bottom(0),
							style.Height(4),
							style.Radius(full(4)),
							style.Background(spineBg),
						).IgnoreInput(true)
						drawHardwareButtons("fold-h-cover", true, nil)
					})
					return
				}

				// 竖折（书本形态）：
				//   - 层 1：内屏右半页 [halfW, fullW]（固定侧，绕左中轴 OriginX=0 向观察者折 RotateY(-deg)）
				//   - 层 2：内屏左半页 [0, halfW]（活动侧，p >= 0.5 时由 RotateY(+88°) 展平至 +bend）
				//   - 层 3：独立外屏机身 [halfW, fullW]（右外圆角 + 左齐平金属脊线，p < 0.5 时由 -ajar 翻至 -88°）
				// 1. 内屏右半页（固定侧）
				ui.Box().Key("fold-v-inner-right").Style(
					style.Position(style.Absolute),
					style.Left(func() float32 {
						_, _, fw, _ := calcBook()
						return fw/2 + bezelPad
					}),
					style.Top(0),
					style.Bottom(0),
					style.Width(func() float32 {
						_, _, fw, _ := calcBook()
						return fw/2 + bezelPad
					}),
					ui.LivePose(func() style.Transform {
						_, _, fw, _ := calcBook()
						tilt := foldInnerStationaryDeg(flipProg.Get(), bendAngle.Get())
						var persp float32
						if tilt > 0.005 {
							persp = foldPerspective(fw)
						} else {
							tilt = 0
						}
						return style.Transform{
							RotateY:     -tilt,
							Perspective: persp,
							OriginX:     style.Frac(0),
							OriginY:     style.Frac(0.5),
						}
					}),
					ui.LiveOpacity(stationaryOp),
				).Children(func() {
					// 3D 钛合金外侧壁背板（半折时向右露出圆角立体金属厚度，对齐 Claude nativeDuoBody）
					ui.Box().Style(
						style.Position(style.Absolute),
						style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
						style.Radius(zeroR, outerR, outerR, zeroR),
						style.Background(titaniumWall),
						ui.LivePose(func() style.Transform {
							return style.Transform{X: stationaryWallDepth()}
						}),
					).IgnoreInput(true)
					// 正面钛合金外环 + 纯黑 OLED 屏幕黑边
					ui.Box().Style(
						style.Position(style.Absolute),
						style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
						style.Padding(bezelRing, bezelRing, bezelRing, zeroPad),
						style.Radius(zeroR, outerR, outerR, zeroR),
						style.Background(titaniumRim),
					).IgnoreInput(true).Children(func() {
						ui.Box().Style(
							style.Width(style.Fill),
							style.Height(style.Fill),
							style.Padding(bezelBlack, bezelBlack, bezelBlack, zeroPad),
							style.Radius(zeroR, glassR, glassR, zeroR),
							style.Background(oledBlack),
						).IgnoreInput(true).Children(func() {
							ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Ref(&s.foldRefB).IgnoreInput(true).Children(func() {
								drawHalfImage(1, zeroR, innerR, innerR, zeroR)
								ui.Box().Style(
									style.Position(style.Absolute),
									style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
									style.Radius(zeroR, innerR, innerR, zeroR),
									style.Background(oledBlack),
									ui.LiveOpacity(stationaryShadeOp),
								).IgnoreInput(true)
							})
						})
					})
					// 折轴上下端微小铰链缺口（仅切开外圈钛金环，对齐 Claude foldTab）
					ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Top(0), style.Width(notchW), style.Height(notchH), style.Background(stageBg)).IgnoreInput(true)
					ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Bottom(0), style.Width(notchW), style.Height(notchH), style.Background(stageBg)).IgnoreInput(true)
					drawHardwareButtons("fold-v-inner", false, stationaryWallDepth)
				})

				// 2. 内屏左半页（活动侧，p >= 0.5 可见）
				ui.Box().Key("fold-v-inner-left").Style(
					style.Position(style.Absolute),
					style.Left(0),
					style.Top(0),
					style.Bottom(0),
					style.Width(func() float32 {
						_, _, fw, _ := calcBook()
						return fw/2 + bezelPad
					}),
					ui.LivePose(func() style.Transform {
						_, _, fw, _ := calcBook()
						deg := foldInnerSwingDeg(flipProg.Get(), bendAngle.Get())
						var persp float32
						if deg > 0.005 {
							persp = foldPerspective(fw)
						} else {
							deg = 0
						}
						return style.Transform{
							RotateY:     deg,
							Perspective: persp,
							OriginX:     style.Frac(1),
							OriginY:     style.Frac(0.5),
						}
					}),
					ui.LiveOpacity(swingOp),
				).Children(func() {
					ui.Box().Style(
						style.Position(style.Absolute),
						style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
						style.Radius(outerR, zeroR, zeroR, outerR),
						style.Background(titaniumWall),
						ui.LivePose(func() style.Transform {
							return style.Transform{X: -swingWallDepth()}
						}),
					).IgnoreInput(true)
					ui.Box().Style(
						style.Position(style.Absolute),
						style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
						style.Padding(bezelRing, zeroPad, bezelRing, bezelRing),
						style.Radius(outerR, zeroR, zeroR, outerR),
						style.Background(titaniumRim),
					).IgnoreInput(true).Children(func() {
						ui.Box().Style(
							style.Width(style.Fill),
							style.Height(style.Fill),
							style.Padding(bezelBlack, zeroPad, bezelBlack, bezelBlack),
							style.Radius(glassR, zeroR, zeroR, glassR),
							style.Background(oledBlack),
						).IgnoreInput(true).Children(func() {
							ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Ref(&s.foldRefA).IgnoreInput(true).Children(func() {
								drawHalfImage(0, innerR, zeroR, zeroR, innerR)
								ui.Box().Style(
									style.Position(style.Absolute),
									style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
									style.Radius(innerR, zeroR, zeroR, innerR),
									style.Background(oledBlack),
									ui.LiveOpacity(swingShadeOp),
								).IgnoreInput(true)
							})
						})
					})
					ui.Box().Style(style.Position(style.Absolute), style.Right(0), style.Top(0), style.Width(notchW), style.Height(notchH), style.Background(stageBg)).IgnoreInput(true)
					ui.Box().Style(style.Position(style.Absolute), style.Right(0), style.Bottom(0), style.Width(notchW), style.Height(notchH), style.Background(stageBg)).IgnoreInput(true)
				})

				// 3. 独立外屏机身（p < 0.5 可见，左齐平金属脊线 + 右外圆角，与 Claude 01-closed-cover 1:1 一致）
				ui.Box().Key("fold-v-cover").Style(
					style.Position(style.Absolute),
					style.Left(func() float32 {
						_, _, fw, _ := calcBook()
						return fw/2 + bezelPad
					}),
					style.Top(0),
					style.Bottom(0),
					style.Width(func() float32 {
						_, _, fw, _ := calcBook()
						return fw/2 + bezelPad
					}),
					ui.LivePose(func() style.Transform {
						_, _, fw, _ := calcBook()
						deg := foldCoverFlipDeg(flipProg.Get(), bendAngle.Get())
						var persp float32
						if deg > 0.005 {
							persp = foldPerspective(fw)
						} else {
							deg = 0
						}
						return style.Transform{
							RotateY:     -deg,
							Perspective: persp,
							OriginX:     style.Frac(0),
							OriginY:     style.Frac(0.5),
						}
					}),
					ui.LiveOpacity(coverOp),
				).Children(func() {
					ui.Box().Style(
						style.Position(style.Absolute),
						style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
						style.Padding(bezelRing),
						style.Radius(spineR, outerR, outerR, spineR),
						style.Background(titaniumRim),
					).IgnoreInput(true).Children(func() {
						ui.Box().Style(
							style.Width(style.Fill),
							style.Height(style.Fill),
							style.Padding(bezelBlack, bezelBlack, bezelBlack, coverSpinePad),
							style.Radius(coverSpineGlassR, glassR, glassR, coverSpineGlassR),
							style.Background(oledBlack),
						).IgnoreInput(true).Children(func() {
							ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Ref(&s.foldCoverRef).IgnoreInput(true).Children(func() {
								drawCoverImage(coverSpineInnerR, innerR, innerR, coverSpineInnerR)
								ui.Box().Style(
									style.Position(style.Absolute),
									style.Left(0), style.Top(0), style.Right(0), style.Bottom(0),
									style.Radius(coverSpineInnerR, innerR, innerR, coverSpineInnerR),
									style.Background(oledBlack),
									ui.LiveOpacity(coverShadeOp),
								).IgnoreInput(true)
							})
						})
					})
					ui.Box().Key("fold-v-cover-spine").Style(
						style.Position(style.Absolute),
						style.Left(0),
						style.Top(spineR),
						style.Bottom(spineR),
						style.Width(4),
						style.Radius(full(4)),
						style.Background(spineBg),
					).IgnoreInput(true)
					drawHardwareButtons("fold-v-cover", true, nil)
				})
			})
		})
	})
}
