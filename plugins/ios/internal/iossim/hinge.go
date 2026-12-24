package iossim

import (
	"math"
	"strings"
)

const (
	FoldPoseClosed = "closed"
	FoldPoseHalf   = "half"
	FoldPoseOpen   = "open"

	FoldAxisVertical   = "vertical"
	FoldAxisHorizontal = "horizontal"

	// HingeUsagePage / HingeUsage 对应 Xcode 27+ iPhone Duo (V68) 虚拟传感器 HID 通道。
	HingeUsagePage uint16 = 0xFF61
	HingeUsage     uint16 = 0x5B
	HingeVersion   uint32 = 0

	hingeClosedMaxDeg = 25.0
	hingeHalfMaxDeg   = 154.0
)

// foldOrientOrder 为 iPhone Duo 虚拟传感器（orientation-picker-control）的顺时针物理朝向顺序。
var foldOrientOrder = [4]string{
	"portrait",
	"landscape-right",
	"pud",
	"landscape-left",
}

// FoldOrientIndexFromDisplay 根据当前活跃屏及其渲染方向反推 0..3 物理朝向索引。
func FoldOrientIndexFromDisplay(disp DisplayInfo) int {
	rot := strings.ToLower(strings.TrimSpace(disp.RenderOrientation()))
	var idx int
	switch rot {
	case "rot90":
		idx = 1
	case "rot180":
		idx = 2
	case "rot270":
		idx = 3
	default:
		idx = 0
	}
	// 内屏原生方向与物理竖屏相差 90°（portrait 对应 rot90）。
	if !disp.Primary {
		idx = (idx + 3) % 4
	}
	return idx
}

// FoldOrientationValue 将通用方向名转为 orientation-picker-control 的枚举值。
func FoldOrientationValue(orient string) (int, string, bool) {
	switch strings.ToLower(strings.TrimSpace(orient)) {
	case "portrait", "p":
		return 0, foldOrientOrder[0], true
	case "landscaperight", "landscape-right", "lr":
		return 1, foldOrientOrder[1], true
	case "portraitupsidedown", "portrait-upside-down", "portrait_upside_down", "upside-down", "pu", "pud":
		return 2, foldOrientOrder[2], true
	case "landscapeleft", "landscape-left", "ll":
		return 3, foldOrientOrder[3], true
	default:
		return 0, "", false
	}
}

// StepFoldOrientation 按方向步进 90°（外屏合盖时跳过系统忽略的倒置态 pud，确保每次点击均有视觉旋转）。
func StepFoldOrientation(curIdx int, dir string, skipUpsideDown bool) (int, string, bool) {
	delta := 0
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "right", "r", "cw", "clockwise":
		delta = 1
	case "left", "l", "ccw", "counterclockwise":
		delta = 3
	default:
		return 0, "", false
	}
	next := ((curIdx % 4) + 4 + delta) % 4
	if skipUpsideDown && next == 2 {
		next = (next + delta) % 4
	}
	return next, foldOrientOrder[next], true
}

// FoldState 描述折叠屏模拟器当前的物理姿态与折轴方向。
type FoldState struct {
	Foldable bool    `json:"foldable"`
	Pose     string  `json:"pose,omitempty"`  // "closed" | "half" | "open"
	Angle    float64 `json:"angle"`           // 0..180 度
	Axis     string  `json:"axis,omitempty"`  // "vertical" | "horizontal"
	Inner    bool    `json:"inner,omitempty"` // 当前亮屏是否为内屏
}

// ClampHingeAngle 将输入角度裁剪到 [0, 180] 度；非法浮点值回落为 0。
func ClampHingeAngle(deg float64) float64 {
	if math.IsNaN(deg) || math.IsInf(deg, 0) || deg < 0 {
		return 0
	}
	if deg > 180 {
		return 180
	}
	return deg
}

// FoldPoseFromAngle 按铰链开合角度归类为 closed / half / open。
func FoldPoseFromAngle(deg float64) string {
	d := ClampHingeAngle(deg)
	if d < hingeClosedMaxDeg {
		return FoldPoseClosed
	}
	if d <= hingeHalfMaxDeg {
		return FoldPoseHalf
	}
	return FoldPoseOpen
}

// AngleForFoldPose 将姿态预设名映射为目标铰链角度（对齐 Claude 桌面端 BY: closed=0, halfOpen=130, open=180）。
func AngleForFoldPose(pose string) (float64, bool) {
	switch strings.ToLower(strings.TrimSpace(pose)) {
	case "closed", "close", "fold", "folded", "cover", "outer":
		return 0, true
	case "half", "half_open", "half-open", "halfopen", "partial", "laptop", "book":
		return 130, true
	case "open", "unfold", "unfolded", "flat", "inner":
		return 180, true
	default:
		return 0, false
	}
}

// FoldAxisForDisplay 根据当前活跃屏及其渲染方向推导折轴方向（竖折/横折）。
// iPhone Duo 外屏竖持（rot0/rot180）时铰链脊在垂直侧；内屏默认横展（rot90/rot270）时折轴同样竖直。
func FoldAxisForDisplay(disp DisplayInfo) string {
	rot := strings.ToLower(strings.TrimSpace(disp.RenderOrientation()))
	rotated90 := rot == "rot90" || rot == "rot270"
	if disp.Primary {
		if rotated90 {
			return FoldAxisHorizontal
		}
		return FoldAxisVertical
	}
	if rotated90 {
		return FoldAxisVertical
	}
	return FoldAxisHorizontal
}

// ComputeFoldState 结合屏幕列表、当前活跃屏与已知铰链角度生成一致的折叠状态。
// 当外部切屏导致亮屏面板与本地记录角度矛盾时，以实际活跃屏为准回正角度。
func ComputeFoldState(displays []DisplayInfo, active DisplayInfo, trackedAngle float64, angleTracked bool) FoldState {
	if !IsFoldableDisplays(displays) {
		return FoldState{}
	}
	if active.DisplayID == 0 {
		active, _ = ActiveDisplay(displays)
	}
	inner := active.DisplayID != 0 && !active.Primary
	deg := ClampHingeAngle(trackedAngle)
	if !angleTracked {
		if inner {
			deg = 180
		} else {
			deg = 0
		}
	} else {
		if inner && deg < hingeClosedMaxDeg {
			deg = 180
		} else if !inner && deg >= hingeClosedMaxDeg {
			deg = 0
		}
	}
	return FoldState{
		Foldable: true,
		Pose:     FoldPoseFromAngle(deg),
		Angle:    deg,
		Axis:     FoldAxisForDisplay(active),
		Inner:    inner,
	}
}
