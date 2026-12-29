package deviceui

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
)

// DefaultStabilityTolerancePx 是判定连续两帧 UI 树坐标已停稳的默认像素容差（约 2pt @3x）。
const DefaultStabilityTolerancePx = 6

// SettleStats 记录写操作后 Auto-Settle 的收敛结果，供 CLI JSON 输出和 Agent 判断动作是否生效。
type SettleStats struct {
	Changed  bool `json:"changed"`
	Stable   bool `json:"stable"`
	WaitedMs int  `json:"waitedMs"`
	Samples  int  `json:"samples"`
}

var reVolatileClock = regexp.MustCompile(`^\d{1,2}:\d{2}(:\d{2})?(\s?[APap][Mm])?$`)

func isVolatileNode(n Node) bool {
	cls := strings.ToLower(strings.TrimSpace(n.ClassName))
	typ := strings.ToLower(strings.TrimSpace(n.Type))
	if cls == "axbusyindicator" || cls == "axprogressindicator" ||
		typ == "activityindicator" || typ == "progressindicator" {
		return true
	}
	// 状态栏时间等纯时钟静态文本会按分钟/秒跳变，不应阻断稳定性判定。
	if !n.HasTrait("clickable") && !n.HasTrait("editable") {
		txt := strings.TrimSpace(n.Text)
		if txt == "" {
			txt = strings.TrimSpace(n.Label)
		}
		if txt != "" && reVolatileClock.MatchString(txt) {
			return true
		}
	}
	return false
}

// IsLoadingIndicator 判断当前页面是否包含加载指示器或典型“加载中”提示，供 scroll-to 避免在分页加载时误判触底。
func IsLoadingIndicator(obs *Observation) bool {
	if obs == nil {
		return false
	}
	check := func(nodes []Node) bool {
		for _, n := range nodes {
			cls := strings.ToLower(strings.TrimSpace(n.ClassName))
			typ := strings.ToLower(strings.TrimSpace(n.Type))
			if cls == "axbusyindicator" || cls == "axprogressindicator" ||
				typ == "activityindicator" || typ == "progressindicator" {
				return true
			}
			if !n.HasTrait("clickable") && !n.HasTrait("editable") {
				s := strings.ToLower(strings.TrimSpace(n.Text + " " + n.Label))
				if strings.Contains(s, "loading") || strings.Contains(s, "in progress") ||
					strings.Contains(s, "加载中") || strings.Contains(s, "正在加载") || strings.Contains(s, "正在载入") {
					return true
				}
			}
		}
		return false
	}
	if len(obs.AllNodes) > 0 {
		return check(obs.AllNodes)
	}
	return check(obs.Nodes)
}

func nodeIdentityKey(n Node) string {
	return n.Type + "\x1f" + n.Text + "\x1f" + n.Label + "\x1f" + n.ResourceID
}

func nodeStateBits(n Node) uint8 {
	var bits uint8
	if n.HasTrait("checked") {
		bits |= 1 << 0
	}
	if n.HasTrait("selected") {
		bits |= 1 << 1
	}
	if n.HasTrait("focused") {
		bits |= 1 << 2
	}
	if n.HasTrait("disabled") {
		bits |= 1 << 3
	}
	if n.HasTrait("occluded") {
		bits |= 1 << 4
	}
	return bits
}

// HasOCRSource 判断观察结果是否混入 Vision OCR（OCR 存在帧间抖动，不作为整页乐观锁基线）。
func HasOCRSource(obs *Observation) bool {
	if obs == nil {
		return false
	}
	if strings.Contains(strings.ToLower(obs.Source), "ocr") {
		return true
	}
	for _, n := range obs.Nodes {
		if n.HasTrait("ocr") {
			return true
		}
	}
	return false
}

// ContentTag 对全量非易变、非 OCR 节点生成 16 位小写 hex 页面内容指纹（保留精确坐标，列表滚动后必变）。
// 独立于 ObservationSignature，避免改动画布 Auto-Settle 与 scroll-to 触底判定语义。
func ContentTag(obs *Observation) string {
	if obs == nil || obs.Partial || HasOCRSource(obs) {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "pkg=%s;sz=%dx%d;", obs.ForegroundPackage, obs.Width, obs.Height)
	for _, n := range obs.Nodes {
		if isVolatileNode(n) || n.HasTrait("ocr") {
			continue
		}
		fmt.Fprintf(h, "%s#%x@%d,%d,%d,%d;",
			nodeIdentityKey(n),
			nodeStateBits(n),
			n.Bounds.Left, n.Bounds.Top, n.Bounds.Right, n.Bounds.Bottom,
		)
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:8])
}

// ObservationSignature 生成忽略易变动态节点后的页面稳定指纹（坐标按 8px 量化并纳入关键状态 trait），
// 用于写前/写后基线比对与 scroll-to 触底检测。
func ObservationSignature(obs *Observation) string {
	if obs == nil {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "pkg=%s;sz=%dx%d;", obs.ForegroundPackage, obs.Width, obs.Height)
	for _, n := range obs.Nodes {
		if isVolatileNode(n) {
			continue
		}
		fmt.Fprintf(&b, "%s#%x@%d,%d,%d,%d;",
			nodeIdentityKey(n),
			nodeStateBits(n),
			n.Bounds.Left/8, n.Bounds.Top/8, n.Bounds.Right/8, n.Bounds.Bottom/8,
		)
	}
	return b.String()
}

// ObservationStable 比较连续两次观测是否已收敛稳定：
//   - 要求前台包名与屏幕尺寸一致；
//   - 忽略状态栏时钟与加载指示器；
//   - 按 (Type, Text, Label, ResourceID) 做有序多重集合配对，
//     要求至少 95% 的核心节点匹配且坐标偏移均在 tolPx 以内。
func ObservationStable(prev, cur *Observation, tolPx int) bool {
	if prev == nil || cur == nil {
		return false
	}
	if prev.ForegroundPackage != cur.ForegroundPackage || prev.Width != cur.Width || prev.Height != cur.Height {
		return false
	}
	if tolPx < 0 {
		tolPx = DefaultStabilityTolerancePx
	}

	prevNodes := filterNonVolatile(prev.Nodes)
	curNodes := filterNonVolatile(cur.Nodes)
	total := max(len(prevNodes), len(curNodes))
	if total == 0 {
		return true
	}

	buckets := make(map[string][]Rect, len(prevNodes))
	for _, n := range prevNodes {
		k := nodeIdentityKey(n)
		buckets[k] = append(buckets[k], n.Bounds)
	}

	matched := 0
	for _, n := range curNodes {
		k := nodeIdentityKey(n)
		list := buckets[k]
		if len(list) == 0 {
			continue
		}
		b0 := list[0]
		buckets[k] = list[1:]
		if rectWithinTolerance(b0, n.Bounds, tolPx) {
			matched++
		}
	}
	return float64(matched)/float64(total) >= 0.95
}

func filterNonVolatile(nodes []Node) []Node {
	out := make([]Node, 0, len(nodes))
	for _, n := range nodes {
		if !isVolatileNode(n) {
			out = append(out, n)
		}
	}
	return out
}

func rectWithinTolerance(a, b Rect, tol int) bool {
	return absDelta(a.Left, b.Left) <= tol &&
		absDelta(a.Top, b.Top) <= tol &&
		absDelta(a.Right, b.Right) <= tol &&
		absDelta(a.Bottom, b.Bottom) <= tol
}

func absDelta(a, b int) int {
	if a >= b {
		return a - b
	}
	return b - a
}
