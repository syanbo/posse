package iossim

import (
	"math"
	"strconv"
	"strings"
	"unicode"
)

// AlertResult 描述模拟器或真机弹窗查询与操作结果（字段与 iosrunner.AlertResult 对齐）。
type AlertResult struct {
	Present bool     `json:"present"`
	Title   string   `json:"title,omitempty"`
	Buttons []string `json:"buttons,omitempty"`
	Tapped  string   `json:"tapped,omitempty"`
}

type alertButtonCandidate struct {
	Label      string
	X, Y, W, H float64
}

func isValidAlertAction(act string) bool {
	switch strings.ToLower(strings.TrimSpace(act)) {
	case "", "buttons", "list", "status", "accept", "ok", "allow", "dismiss", "cancel", "deny", "tap":
		return true
	default:
		return false
	}
}

func isQueryAlertAction(act string) bool {
	switch strings.ToLower(strings.TrimSpace(act)) {
	case "", "buttons", "list", "status":
		return true
	default:
		return false
	}
}

// hasWordMatch 对英文短词做按词边界匹配，避免 "ok" 命中 "Book"/"TikTok"/"Token" 等误判。
func hasWordMatch(lowerLabel, kw string) bool {
	if lowerLabel == kw {
		return true
	}
	idx := 0
	for {
		pos := strings.Index(lowerLabel[idx:], kw)
		if pos < 0 {
			return false
		}
		start := idx + pos
		end := start + len(kw)
		leftOK := start == 0 || !isASCIIWordRune(rune(lowerLabel[start-1]))
		rightOK := end == len(lowerLabel) || !isASCIIWordRune(rune(lowerLabel[end]))
		if leftOK && rightOK {
			return true
		}
		idx = start + 1
	}
}

func isASCIIWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\''
}

func isAlertKeywordLabel(label string) bool {
	lb := strings.ToLower(strings.TrimSpace(label))
	if lb == "" {
		return false
	}
	// 中文单字“好”仅允许整词匹配，避免命中“偏好设置”/“好友”/“你好”。
	if lb == "好" {
		return true
	}
	for _, kw := range []string{
		"允许", "不允许", "使用 app 时允许", "使用app时允许", "允许一次",
		"取消", "确定", "好的", "继续", "删除", "还原", "抹掉", "关闭", "重试", "暂不", "以后再说", "去设置",
	} {
		if lb == kw || strings.Contains(lb, kw) {
			return true
		}
	}
	for _, kw := range []string{
		"allow", "don't allow", "dont allow", "ok", "cancel", "delete",
		"reset", "continue", "dismiss", "not now", "deny", "confirm", "retry", "erase", "trust", "no", "yes",
	} {
		if hasWordMatch(lb, kw) {
			return true
		}
	}
	return false
}

func isDismissKeywordLabel(label string) bool {
	lb := strings.ToLower(strings.TrimSpace(label))
	for _, kw := range []string{"不允许", "以后", "取消", "拒绝", "关闭", "暂不"} {
		if lb == kw || strings.Contains(lb, kw) {
			return true
		}
	}
	for _, kw := range []string{"don't allow", "dont allow", "not now", "cancel", "deny", "no", "close", "dismiss"} {
		if hasWordMatch(lb, kw) {
			return true
		}
	}
	return false
}

// looksLikeAlertLayout 结合词边界弹窗关键词与 UIAlertController / ActionSheet 几何布局约束，
// 防止把普通登录页、设置子页、锁屏手电筒/相机或图标稀少的桌面屏误判为弹窗。
func looksLikeAlertLayout(btns []alertButtonCandidate, logW, logH float64, hasDismissScrim bool, fromSpringBoard bool) bool {
	if len(btns) == 0 || len(btns) > 6 {
		return false
	}

	hasKeyword := false
	hasDismiss := false
	minLeft, maxRight := math.MaxFloat64, 0.0
	minTop, maxBottom := math.MaxFloat64, 0.0
	maxBtnW := 0.0

	for _, b := range btns {
		if isAlertKeywordLabel(b.Label) {
			hasKeyword = true
		}
		if isDismissKeywordLabel(b.Label) {
			hasDismiss = true
		}
		if b.X < minLeft {
			minLeft = b.X
		}
		if b.X+b.W > maxRight {
			maxRight = b.X + b.W
		}
		if b.Y < minTop {
			minTop = b.Y
		}
		if b.Y+b.H > maxBottom {
			maxBottom = b.Y + b.H
		}
		if b.W > maxBtnW {
			maxBtnW = b.W
		}
	}

	if !hasKeyword {
		return false
	}
	if logW <= 0 || logH <= 0 {
		return hasDismiss || len(btns) <= 3
	}

	groupW := maxRight - minLeft
	groupH := maxBottom - minTop

	// 排除锁屏手电筒/相机或桌面小图标（约 50~64pt 宽），同时兼容横屏 iPhone 与 iPad 上固定 270pt 宽的双按钮并排 UIAlertController（单按钮约 135pt）。
	if maxBtnW < min(90.0, logW*0.24) {
		return false
	}

	// 1. 居中 UIAlertController：按钮群集中在屏幕中段紧凑卡片内，不贴满左右边缘且不跨越全屏高度。
	marginLeft := minLeft
	marginRight := logW - maxRight
	centeredAlert := marginLeft >= logW*0.05 && marginRight >= logW*0.05 &&
		groupW <= logW*0.90 &&
		minTop >= logH*0.18 && maxBottom <= logH*0.85 &&
		groupH <= logH*0.50
	if centeredAlert {
		return true
	}

	// 2. 底部 UIActionSheet：按钮宽且紧凑堆叠于屏幕下半部，且存在取消按钮或全屏关闭蒙层。
	bottomSheet := minTop >= logH*0.40 &&
		groupH <= logH*0.58 &&
		maxBtnW >= logW*0.55 &&
		(hasDismissScrim || hasDismiss)
	if bottomSheet {
		return true
	}

	// SpringBoard 独立弹窗在极少数横屏/分屏下可能稍偏宽，但仍要求紧凑且存在明显拒绝/取消或居中特征。
	if fromSpringBoard && groupH <= logH*0.48 && minTop >= logH*0.15 && maxBottom <= logH*0.90 && hasDismiss {
		return true
	}
	return false
}

// pickAlertButtonIndex 按 action（accept / dismiss / tap）和可选 label 从弹窗按钮列表中选择目标下标。
func pickAlertButtonIndex(buttons []string, action, label string) int {
	if len(buttons) == 0 {
		return -1
	}
	wantLabel := strings.TrimSpace(label)
	if wantLabel != "" {
		for i, b := range buttons {
			if strings.EqualFold(strings.TrimSpace(b), wantLabel) {
				return i
			}
		}
		low := strings.ToLower(wantLabel)
		for i, b := range buttons {
			if strings.Contains(strings.ToLower(b), low) {
				return i
			}
		}
		return -1
	}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "accept", "ok", "allow":
		for _, kw := range []string{"允许", "确定", "继续", "信任", "好"} {
			for i, b := range buttons {
				lb := strings.TrimSpace(b)
				if kw == "好" {
					if lb == "好" || lb == "好的" {
						return i
					}
					continue
				}
				if lb == kw || (strings.Contains(lb, kw) && !strings.Contains(lb, "不")) {
					return i
				}
			}
		}
		for _, kw := range []string{"allow", "ok", "continue", "confirm", "trust", "yes"} {
			for i, b := range buttons {
				lb := strings.ToLower(strings.TrimSpace(b))
				if hasWordMatch(lb, kw) && !strings.Contains(lb, "don't") && !strings.Contains(lb, "dont") {
					return i
				}
			}
		}
		return len(buttons) - 1
	case "dismiss", "cancel", "deny":
		for _, kw := range []string{"不允许", "以后", "取消", "拒绝", "关闭", "暂不"} {
			for i, b := range buttons {
				lb := strings.TrimSpace(b)
				if lb == kw || strings.Contains(lb, kw) {
					return i
				}
			}
		}
		for _, kw := range []string{"don't allow", "dont allow", "not now", "cancel", "deny", "no", "close", "dismiss"} {
			for i, b := range buttons {
				lb := strings.ToLower(strings.TrimSpace(b))
				if hasWordMatch(lb, kw) {
					return i
				}
			}
		}
		return 0
	default:
		return -1
	}
}

// scrollDirectionToAXAction 将内容浏览方向（down/up/left/right）映射为 AXPTranslator 原生翻页动作名。
func scrollDirectionToAXAction(dir string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "", "down":
		return "AXScrollDownByPage", true
	case "up":
		return "AXScrollUpByPage", true
	case "right":
		return "AXScrollRightByPage", true
	case "left":
		return "AXScrollLeftByPage", true
	default:
		return "", false
	}
}

// oppositeScrollAXAction 返回同轴反向的原生翻页动作名，避免跨轴容器（横向轮播 vs 纵向列表）误判触底。
func oppositeScrollAXAction(dir string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(dir)) {
	case "", "down":
		return "AXScrollUpByPage", true
	case "up":
		return "AXScrollDownByPage", true
	case "right":
		return "AXScrollLeftByPage", true
	case "left":
		return "AXScrollRightByPage", true
	default:
		return "", false
	}
}

// parseSliderNormalizedValue 解析 iOS AXSlider 暴露的文本值（如 "50%" / "100%" / "0.75"）为归一化 [0..1] 浮点值。
func parseSliderNormalizedValue(raw string, minV, maxV float64) (float64, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if strings.HasSuffix(s, "%") {
		numStr := strings.TrimSpace(strings.TrimSuffix(s, "%"))
		v, err := strconv.ParseFloat(numStr, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false
		}
		return math.Max(0, math.Min(1, v/100.0)), true
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	if maxV > minV {
		return math.Max(0, math.Min(1, (v-minV)/(maxV-minV))), true
	}
	return math.Max(0, math.Min(1, v)), true
}

// sliderInitialTrackWidth 估算滑块初始有效轨道宽度（扣除侧边小/大 A、亮暗太阳等图标内缩）。
func sliderInitialTrackWidth(left, right int) float64 {
	w := right - left
	if w < 24 {
		return 0
	}
	inset := max(12, min(w*14/100, 150))
	if w <= inset*2+12 {
		inset = max(4, w/6)
	}
	trackW := float64(w - inset*2)
	if trackW < 12 {
		return float64(w)
	}
	return trackW
}

// sliderTrackDragPoints 根据滑块物理边界、可选当前归一化值（优先从真实 Thumb 位置起拖）与目标值（0..1）
// 计算确定性轨道拖动的起止物理像素点，并留足侧边图标（如小/大 A、龟/兔）内缩宽度。
func sliderTrackDragPoints(left, top, right, bottom int, currentNorm *float64, targetNorm float64) (startX, targetX, cy int, clamped float64) {
	clamped = math.Max(0, math.Min(1, targetNorm))
	w := right - left
	inset := max(12, min(w*14/100, 150))
	if w <= inset*2+12 {
		inset = max(4, w/6)
	}
	trackStart := left + inset
	trackEnd := right - inset
	if trackEnd < trackStart {
		trackStart, trackEnd = left, right
	}
	targetX = trackStart + int(math.Round(float64(trackEnd-trackStart)*clamped))
	cy = (top + bottom) / 2
	if currentNorm != nil && !math.IsNaN(*currentNorm) && !math.IsInf(*currentNorm, 0) {
		cur := math.Max(0, math.Min(1, *currentNorm))
		startX = trackStart + int(math.Round(float64(trackEnd-trackStart)*cur))
	} else {
		startX = (trackStart + trackEnd) / 2
	}
	if int(math.Abs(float64(targetX-startX))) < 6 {
		if targetX-12 >= trackStart {
			startX = targetX - 12
		} else if targetX+12 <= trackEnd {
			startX = targetX + 12
		}
	}
	return startX, targetX, cy, clamped
}

// sliderCorrectiveDrag 在轨道拖动后根据实测滑块位移自校准有效轨道宽度并计算下一次闭环纠偏拖动：
//   - 未撞端且有位移：用实测 movedPx/movedNorm 直接标定有效轨道宽度，并按中心对称模型反算真实 Thumb 坐标，
//     避免首拖起手偏置导致抬手点与真实 Thumb 脱节而二次抓空；
//   - 撞到 0%/100% 端点：实测 movedPx/movedNorm 为上界，向内收缩 15% 以免起拖点落在外侧图标区；
//   - 未移动（抓空 Thumb）：继续向中心收缩有效轨道宽（×0.78），逐步逼近真实 Thumb 热区。
func sliderCorrectiveDrag(left, right, prevStartX, prevTargetX int, prevTrackW, prevNorm, gotNorm, targetNorm float64) (startX, targetX int, nextTrackW float64, ok bool) {
	if math.Abs(gotNorm-targetNorm) <= 0.09 {
		return 0, 0, prevTrackW, false
	}
	w := right - left
	if w < 24 {
		return 0, 0, prevTrackW, false
	}
	pxPerUnit := prevTrackW
	if pxPerUnit <= 0 || math.IsNaN(pxPerUnit) || math.IsInf(pxPerUnit, 0) {
		pxPerUnit = sliderInitialTrackWidth(left, right)
	}
	minTrackW := float64(w) * 0.35
	maxTrackW := float64(w) * 0.96
	movedNorm := math.Abs(gotNorm - prevNorm)
	movedPx := math.Abs(float64(prevTargetX - prevStartX))

	switch {
	case movedNorm >= 0.05 && movedPx >= 24:
		// 用实测位移比 movedPx/movedNorm 标定有效轨道宽（撞端离散吸附时该比值可能略偏宽或略偏窄，
		// 若下一次纠偏抓空则由 default 分支按步长向内收缩定位真实 Thumb 热区）。
		pxPerUnit = math.Max(minTrackW, math.Min(maxTrackW, movedPx/movedNorm))
	default:
		// 抓空未移动：轨道宽估算偏大导致起拖点落在侧边图标区，向中心收缩继续探测 Thumb。
		pxPerUnit = math.Max(minTrackW, math.Min(float64(w)*0.90, pxPerUnit*0.78))
	}

	center := float64(left+right) / 2.0
	curX := center + (gotNorm-0.5)*pxPerUnit
	newTargetX := center + (targetNorm-0.5)*pxPerUnit

	minX := float64(left + 12)
	maxX := float64(right - 12)
	curX = math.Max(minX, math.Min(maxX, curX))
	newTargetX = math.Max(minX, math.Min(maxX, newTargetX))
	startX = int(math.Round(curX))
	targetX = int(math.Round(newTargetX))
	if int(math.Abs(float64(targetX-startX))) < 6 {
		return 0, 0, pxPerUnit, false
	}
	return startX, targetX, pxPerUnit, true
}
