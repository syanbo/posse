package app

import (
	"image"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/plugin"
	"posse/locales"
)

func TestFoldPoseHelpers(t *testing.T) {
	if got := clampFoldAngle(math.NaN()); got != 0 {
		t.Fatalf("clampFoldAngle(NaN) = %v, want 0", got)
	}
	if got := clampFoldAngle(-10); got != 0 {
		t.Fatalf("clampFoldAngle(-10) = %v, want 0", got)
	}
	if got := clampFoldAngle(240); got != 180 {
		t.Fatalf("clampFoldAngle(240) = %v, want 180", got)
	}
	if got := foldPoseForAngle(0); got != "closed" {
		t.Fatalf("foldPoseForAngle(0) = %q", got)
	}
	if got := foldPoseForAngle(130); got != "half" {
		t.Fatalf("foldPoseForAngle(130) = %q", got)
	}
	if got := foldPoseForAngle(180); got != "open" {
		t.Fatalf("foldPoseForAngle(180) = %q", got)
	}

	// 验证 Claude 迟滞切换区间 Gh = {inner: 53, cover: 47}：
	// 外屏侧需 >= 53° 才翻到内屏；内屏侧需 <= 47° 才合回外屏；48°..52° 保持原侧不抖动。
	if got := foldNextSide("cover", 52.9); got != "cover" {
		t.Fatalf("foldNextSide(cover, 52.9) = %q, want cover", got)
	}
	if got := foldNextSide("cover", 53.0); got != "inner" {
		t.Fatalf("foldNextSide(cover, 53.0) = %q, want inner", got)
	}
	if got := foldNextSide("inner", 47.1); got != "inner" {
		t.Fatalf("foldNextSide(inner, 47.1) = %q, want inner", got)
	}
	if got := foldNextSide("inner", 47.0); got != "cover" {
		t.Fatalf("foldNextSide(inner, 47.0) = %q, want cover", got)
	}
	if got := foldPoseForSideAndAngle("cover", 35); got != "closed" {
		t.Fatalf("foldPoseForSideAndAngle(cover, 35) = %q, want closed", got)
	}
	if got := foldPoseForSideAndAngle("inner", 130); got != "half" {
		t.Fatalf("foldPoseForSideAndAngle(inner, 130) = %q, want half", got)
	}
	if got := foldPoseForSideAndAngle("inner", 180); got != "open" {
		t.Fatalf("foldPoseForSideAndAngle(inner, 180) = %q, want open", got)
	}

	if foldPoseIcon("vertical", "closed") != iconFoldClosedV ||
		foldPoseIcon("vertical", "half") != iconFoldHalfV ||
		foldPoseIcon("vertical", "open") != iconFoldOpenV ||
		foldPoseIcon("horizontal", "closed") != iconFoldClosedH ||
		foldPoseIcon("horizontal", "half") != iconFoldHalfH ||
		foldPoseIcon("horizontal", "open") != iconFoldOpenH {
		t.Fatalf("foldPoseIcon returned unexpected icon mapping")
	}
}

func TestSurfaceDisplayBadge(t *testing.T) {
	zh := locales.In("zh-Hans")
	en := locales.In("en")

	// 非折叠屏原样保留 DisplayBadge，不高亮。
	plain := &pluginSurfaceSession{foldable: false}
	if text, accented := surfaceDisplayBadge(zh, plain, "Simulator"); text != "Simulator" || accented {
		t.Fatalf("plain badge = (%q, %v), want (Simulator, false)", text, accented)
	}

	// 折叠屏按姿态与角度动态切换中文/英文徽章，仅半折态高亮。
	duo := &pluginSurfaceSession{foldable: true, foldSide: "cover", foldPose: "closed", foldAngle: 0}
	if text, accented := surfaceDisplayBadge(zh, duo, "Simulator"); text != "外屏" || accented {
		t.Fatalf("zh closed = (%q, %v)", text, accented)
	}
	if text, accented := surfaceDisplayBadge(en, duo, "Simulator"); text != "Cover" || accented {
		t.Fatalf("en closed = (%q, %v)", text, accented)
	}

	duo.foldSide = "inner"
	duo.foldPose = "half"
	duo.foldAngle = 130
	if text, accented := surfaceDisplayBadge(zh, duo, "Simulator"); text != "半折 130°" || !accented {
		t.Fatalf("zh half = (%q, %v)", text, accented)
	}
	if text, accented := surfaceDisplayBadge(en, duo, "Simulator"); text != "Half 130°" || !accented {
		t.Fatalf("en half = (%q, %v)", text, accented)
	}

	duo.foldPose = "open"
	duo.foldAngle = 180
	if text, accented := surfaceDisplayBadge(zh, duo, "Simulator"); text != "内屏" || accented {
		t.Fatalf("zh open = (%q, %v)", text, accented)
	}
	if text, accented := surfaceDisplayBadge(en, duo, "Simulator"); text != "Inner" || accented {
		t.Fatalf("en open = (%q, %v)", text, accented)
	}
}

func TestPluginSurfaceFoldStateEchoSuppressionAndAxisLock(t *testing.T) {
	sess := &pluginSurfaceSession{
		sessionID: "s-duo",
		foldable:  true,
		foldSide:  "inner",
		foldPose:  "half",
		foldAngle: 130,
		foldAxis:  "horizontal",
	}
	sess.ensureFoldAngleSig().Set(130)
	sess.ensureFoldSideSig().Set("inner")
	sess.ensureFoldAxisSig().Set("horizontal")
	sess.foldMu.Lock()
	sess.foldDraggingUntil = time.Now().Add(500 * time.Millisecond)
	sess.foldMu.Unlock()

	a := &app{mainUpdate: func(fn func()) { fn() }}
	a.pluginDev.docked = sess

	// 折叠保护期内，延迟的旧角度和瞬态错轴遥测都必须被拦截，杜绝折叠中途错轴乱飞。
	foldable := true
	staleAngle := 0.0
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID: "s-duo",
		Foldable:  &foldable,
		FoldPose:  "closed",
		FoldAngle: &staleAngle,
		FoldAxis:  "vertical",
	})
	if sess.foldAxis != "horizontal" {
		t.Fatalf("transient FoldAxis overwrote locked axis during guard: got %q, want horizontal", sess.foldAxis)
	}
	if sess.foldAngle != 130 || sess.foldPose != "half" || sess.foldSide != "inner" {
		t.Fatalf("stale telemetry overwrote active fold: side=%q pose=%q angle=%v", sess.foldSide, sess.foldPose, sess.foldAngle)
	}

	// 保护期结束后远端权威状态与新折轴正常同步。
	sess.foldMu.Lock()
	sess.foldDraggingUntil = time.Now().Add(-time.Second)
	sess.foldMu.Unlock()
	openAngle := 180.0
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID: "s-duo",
		FoldPose:  "open",
		FoldAngle: &openAngle,
		FoldAxis:  "vertical",
	})
	if sess.foldPose != "open" || sess.foldAngle != 180 || sess.foldAxis != "vertical" || sess.foldSide != "inner" {
		t.Fatalf("post-guard telemetry not synced: side=%q pose=%q angle=%v axis=%q", sess.foldSide, sess.foldPose, sess.foldAngle, sess.foldAxis)
	}
	if got := sess.ensureFoldAngleSig().Peek(); got != 180 {
		t.Fatalf("foldAngleSig = %v, want 180", got)
	}

	// 外屏微启态（foldSide=="cover", angle=30°）收到远端静默 closed/0° 回传时，保留当前微启角不突然回弹。
	sess.foldSide = "cover"
	sess.foldPose = "closed"
	sess.foldAngle = 30
	sess.ensureFoldSideSig().Set("cover")
	sess.ensureFoldAngleSig().Set(30)
	zero := 0.0
	a.onPluginSurfaceState(plugin.SurfaceState{
		SessionID: "s-duo",
		FoldPose:  "closed",
		FoldAngle: &zero,
		FoldAxis:  "vertical",
	})
	if sess.foldAngle != 30 || sess.foldSide != "cover" {
		t.Fatalf("cover ajar angle was yanked by idle closed/0 telemetry: side=%q angle=%v", sess.foldSide, sess.foldAngle)
	}
}

func TestPluginSurfaceMotionTransitions(t *testing.T) {
	a := &app{mainUpdate: func(fn func()) { fn() }}
	sess := &pluginSurfaceSession{
		sessionID: "s-duo",
		foldable:  true,
		foldSide:  "inner",
		foldPose:  "open",
		foldAngle: 180,
		foldAxis:  "vertical",
		foldInner: true,
		frameW:    1280,
		frameH:    900,
	}

	sess.triggerMotion(a, "rotate_start", "vertical")
	if got := sess.ensureMotionSig().Peek(); got.kind != "rotate_start" {
		t.Fatalf("motion kind = %q, want rotate_start", got.kind)
	}
	sess.frameW, sess.frameH = 900, 1280
	sess.foldAxis = "horizontal"
	sess.onFrameDimensionChanged(a, 1280, 900)
	if got := sess.ensureMotionSig().Peek(); got.kind != "rotate_settled" || got.axis != "horizontal" {
		t.Fatalf("settled motion = %+v, want rotate_settled/horizontal", got)
	}
	sess.stopFoldTimers()
}

func TestFoldThreeStateKinematicsAndStageRect(t *testing.T) {
	// 1. 内屏对称折角 a4(deg)
	if got := foldInnerBendDeg(180); got != 0 {
		t.Fatalf("foldInnerBendDeg(180) = %v, want 0", got)
	}
	if got := foldInnerBendDeg(130); got < 24.5 || got > 24.8 {
		t.Fatalf("foldInnerBendDeg(130) = %v, want ~24.63", got)
	}
	if got := foldInnerBendDeg(53); got < 62.0 || got > 63.3 {
		t.Fatalf("foldInnerBendDeg(53) = %v, want ~62.56", got)
	}

	// 2. 外屏微启角与 88° 原子交接连续性
	if got := foldCoverAjarDeg(0); got != 0 {
		t.Fatalf("foldCoverAjarDeg(0) = %v, want 0", got)
	}
	if got := foldCoverAjarDeg(47); math.Abs(float64(got-foldCoverMaxAjar)) > 0.05 {
		t.Fatalf("foldCoverAjarDeg(47) = %v, want %v", got, foldCoverMaxAjar)
	}
	if got := foldCoverAjarDeg(60); math.Abs(float64(got-foldCoverMaxAjar)) > 0.05 {
		t.Fatalf("foldCoverAjarDeg(60) = %v, want clamped %v", got, foldCoverMaxAjar)
	}
	// p = 0.5 交接点两侧必须精准对齐 88°，且绝不触及 90° 奇异点。
	if got := foldCoverFlipDeg(0.5, 53); math.Abs(float64(got-foldEdgeDeg)) > 0.05 {
		t.Fatalf("foldCoverFlipDeg(0.5, 53) = %v, want %v", got, foldEdgeDeg)
	}
	if got := foldInnerSwingDeg(0.5, 53); math.Abs(float64(got-foldEdgeDeg)) > 0.05 {
		t.Fatalf("foldInnerSwingDeg(0.5, 53) = %v, want %v", got, foldEdgeDeg)
	}
	// p = 1.0 完全展开态：固定侧与活动侧对称落于 a4(bendAngle)。
	if s, w := foldInnerStationaryDeg(1.0, 130), foldInnerSwingDeg(1.0, 130); math.Abs(float64(s-w)) > 0.05 || s < 24.5 || s > 24.8 {
		t.Fatalf("half-open symmetry broken: stationary=%v swing=%v", s, w)
	}
	// 合盖静止态下层固定内屏必须完全不可见（opacity == 0），杜绝双层边框重影。
	if got := foldStationaryOpacity(0); got != 0 {
		t.Fatalf("foldStationaryOpacity(0) = %v, want 0", got)
	}
	if got := foldStationaryOpacity(0.5); got != 1 {
		t.Fatalf("foldStationaryOpacity(0.5) = %v, want 1", got)
	}

	if p := foldPerspective(680); p < 4340 || p > 4360 {
		t.Fatalf("foldPerspective(680) = %v, want 4350", p)
	}
	if sc := foldRecedeScale(25, 680); sc <= 0.96 || sc >= 1 {
		t.Fatalf("foldRecedeScale(25, 680) = %v, want ~0.988", sc)
	}
	// Claude 自发光屏幕在 180°(0°) 与 130°(24.63°) 半折态严格零压暗，仅在逼近 88° 侧立时柔和变暗。
	if op := foldScreenDimOpacity(0); op != 0 {
		t.Fatalf("foldScreenDimOpacity(0) = %v, want 0", op)
	}
	if op := foldScreenDimOpacity(24.63); op != 0 {
		t.Fatalf("foldScreenDimOpacity(24.63) = %v, want 0", op)
	}
	if op := foldScreenDimOpacity(88); op < 0.35 || op > 0.43 {
		t.Fatalf("foldScreenDimOpacity(88) = %v, want ~0.41", op)
	}
	if w := foldTitaniumWallDepth(0); w != 0 {
		t.Fatalf("foldTitaniumWallDepth(0) = %v, want 0", w)
	}
	if w := foldTitaniumWallDepth(24.63); w < 4.2 || w > 5.0 {
		t.Fatalf("foldTitaniumWallDepth(24.63) = %v, want ~4.58", w)
	}

	// 全黑熄屏帧、跨屏背光淡入倒数第二帧（96.8% < 98.5%）及半折左半屏高斯模糊（清晰度 < 90%）检测。
	blackImg := image.NewRGBA(image.Rect(0, 0, 120, 120))
	if !isNearlyBlackRGBA(blackImg) {
		t.Fatalf("expected all-black RGBA to be detected as nearly black")
	}
	darkUI := image.NewRGBA(image.Rect(0, 0, 120, 120))
	for i := 0; i < len(darkUI.Pix); i += 4 {
		darkUI.Pix[i], darkUI.Pix[i+1], darkUI.Pix[i+2], darkUI.Pix[i+3] = 32, 32, 30, 255
	}
	if isNearlyBlackRGBA(darkUI) {
		t.Fatalf("dark-mode UI RGBA falsely flagged as nearly black")
	}
	steadyLuma := rgbaMeanLuma(darkUI)
	dim97 := image.NewRGBA(image.Rect(0, 0, 120, 120))
	for i := 0; i < len(dim97.Pix); i += 4 {
		dim97.Pix[i], dim97.Pix[i+1], dim97.Pix[i+2], dim97.Pix[i+3] = 31, 31, 28, 255
	}
	if !isFoldWakeDimFrame(dim97, steadyLuma, true) {
		t.Fatalf("expected 96.8%% penultimate wake fade-in frame to be skipped during wake window")
	}
	if isFoldWakeDimFrame(dim97, steadyLuma, false) {
		t.Fatalf("dim frame outside wake window should not be skipped")
	}
	if isFoldWakeDimFrame(darkUI, steadyLuma, true) {
		t.Fatalf("full-brightness wake frame should be accepted immediately")
	}
	// 内屏背光淡入 96.8% 帧及左半屏变暗/高斯模糊帧在过渡窗内均应被拦截。
	la, lb := rgbaHalfLumas(darkUI, "vertical")
	if !isFoldInnerTransitionArtifact(dim97, "vertical", la, lb, 0, 0, true) {
		t.Fatalf("expected 96.8%% penultimate inner wake frame to be skipped during transition window")
	}
	leftDim := image.NewRGBA(image.Rect(0, 0, 120, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 120; x++ {
			off := y*leftDim.Stride + x*4
			if x < 60 {
				leftDim.Pix[off], leftDim.Pix[off+1], leftDim.Pix[off+2], leftDim.Pix[off+3] = 21, 21, 22, 255
			} else {
				leftDim.Pix[off], leftDim.Pix[off+1], leftDim.Pix[off+2], leftDim.Pix[off+3] = 32, 32, 30, 255
			}
		}
	}
	if !isFoldInnerTransitionArtifact(leftDim, "vertical", la, lb, 0, 0, true) {
		t.Fatalf("expected dimmed left-half frame to be skipped during transition window")
	}
	// 构造高对比锐利条纹图与等亮度纯色模糊图，验证高斯模糊拦截。
	sharpUI := image.NewRGBA(image.Rect(0, 0, 160, 120))
	blurUI := image.NewRGBA(image.Rect(0, 0, 160, 120))
	for y := 0; y < 120; y++ {
		for x := 0; x < 160; x++ {
			off := y*sharpUI.Stride + x*4
			v := uint8(24)
			if x%6 < 3 {
				v = 180
			}
			sharpUI.Pix[off], sharpUI.Pix[off+1], sharpUI.Pix[off+2], sharpUI.Pix[off+3] = v, v, v, 255
			if x < 80 {
				// 左半屏均值与 sharpUI 相同（~102），但完全平滑模糊（梯度为 0）
				blurUI.Pix[off], blurUI.Pix[off+1], blurUI.Pix[off+2], blurUI.Pix[off+3] = 102, 102, 102, 255
			} else {
				blurUI.Pix[off], blurUI.Pix[off+1], blurUI.Pix[off+2], blurUI.Pix[off+3] = v, v, v, 255
			}
		}
	}
	sla, slb := rgbaHalfLumas(sharpUI, "vertical")
	ssa, ssb := rgbaHalfSharpness(sharpUI, "vertical")
	if !isFoldInnerTransitionArtifact(blurUI, "vertical", sla, slb, ssa, ssb, true) {
		t.Fatalf("expected equal-luma Gaussian-blurred left half to be skipped (sharpness=%v/%v)", ssa, ssb)
	}
	if isFoldInnerTransitionArtifact(sharpUI, "vertical", sla, slb, ssa, ssb, true) {
		t.Fatalf("steady sharp inner frame should be accepted immediately")
	}

	// 3. 内外屏分辨率分类：90° 旋转不翻转 foldInner，跨面板分辨率立刻翻转。
	sess := &pluginSurfaceSession{foldable: true, foldInner: true}
	if !sess.classifyFoldFrame(1280, 900, 0, 0) {
		t.Fatalf("initial inner frame misclassified")
	}
	sess.foldInnerW, sess.foldInnerH = 1280, 900
	if !sess.classifyFoldFrame(900, 1280, 1280, 900) {
		t.Fatalf("rotated inner frame misclassified as cover")
	}
	if sess.classifyFoldFrame(879, 1280, 1280, 900) {
		t.Fatalf("cover frame misclassified as inner")
	}
	sess.foldCoverW, sess.foldCoverH = 879, 1280
	if sess.classifyFoldFrame(1280, 879, 879, 1280) {
		t.Fatalf("rotated cover frame misclassified as inner")
	}

	if got := foldAxisForFrame(true, 1280, 900); got != "vertical" {
		t.Fatalf("inner landscape axis = %q, want vertical", got)
	}
	if got := foldAxisForFrame(true, 900, 1280); got != "horizontal" {
		t.Fatalf("inner portrait axis = %q, want horizontal", got)
	}
	if got := foldAxisForFrame(false, 879, 1280); got != "vertical" {
		t.Fatalf("cover portrait axis = %q, want vertical", got)
	}
	if got := foldAxisForFrame(false, 1280, 879); got != "horizontal" {
		t.Fatalf("cover landscape axis = %q, want horizontal", got)
	}

	box := ui.Rect{W: 800, H: 600}
	ox0, oy0, fw0, fh0, _ := surfaceFittedRect(box, image.Pt(1280, 900), false)
	ox1, oy1, fw1, fh1, _ := surfaceFittedRect(box, image.Pt(1280, 900), true)
	if fw1 >= fw0 || fh1 >= fh0 || ox1 <= ox0 || oy1 <= oy0 {
		t.Fatalf("foldable stage should preserve padding around screen: plain=(%v,%v,%v,%v) fold=(%v,%v,%v,%v)",
			ox0, oy0, fw0, fh0, ox1, oy1, fw1, fh1)
	}
	// 合盖外屏必须精准落在展开内屏居中半幅矩形，保证 0px 跳变。
	cox, coy, cfw, cfh, _ := surfaceFittedRectForFold(box, image.Pt(879, 1280), false, "vertical")
	if math.Abs(float64(cfw-fw1/2)) > 0.5 || math.Abs(float64(cfh-fh1)) > 0.5 || math.Abs(float64(cox-(ox1+fw1/4))) > 0.5 || math.Abs(float64(coy-oy1)) > 0.5 {
		t.Fatalf("cover rect mismatch: cover=(%v,%v,%v,%v) inner=(%v,%v,%v,%v)", cox, coy, cfw, cfh, ox1, oy1, fw1, fh1)
	}
}
