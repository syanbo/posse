package iossim

import (
	"fmt"
	"math"
	"strings"
	"time"

	"posse/internal/deviceui"
)

const minVisibleSliverPx = 8

// RawAXNode 是从 AXPTranslator 读取的单个 iOS 无障碍节点（逻辑点坐标）。
type RawAXNode struct {
	Role       string
	Subrole    string
	Label      string
	Title      string
	Identifier string
	Value      string
	X, Y, W, H float64
	Enabled    bool
	Focused    bool
	Selected   bool
}

// BuildObservation 将 AXPTranslator 抓取的逻辑点节点列表规范化为物理像素 deviceui.Observation。
func BuildObservation(raw []RawAXNode, width, height int, scale float64, foreground string, source string) *deviceui.Observation {
	if scale <= 0 {
		scale = 1
	}
	if source == "" {
		source = "axp-translator"
	}
	all := make([]deviceui.Node, 0, len(raw))
	meaningful := make([]deviceui.Node, 0, len(raw))
	meaningfulAllIdx := make([]int, 0, len(raw))

	for _, r := range raw {
		typ, traits := mapAXRole(r.Role, r.Subrole)
		isPassword := isSecureAXNode(r.Role, r.Subrole)
		if isPassword {
			typ = "input"
			traits = []string{"clickable", "editable", "password"}
		}
		if r.Role == "AXApplication" && foreground == "" {
			if lbl := strings.TrimSpace(r.Label); lbl != "" {
				foreground = lbl
			}
		}
		if r.W <= 0 || r.H <= 0 {
			continue
		}
		left := int(math.Round(r.X * scale))
		top := int(math.Round(r.Y * scale))
		right := int(math.Round((r.X + r.W) * scale))
		bottom := int(math.Round((r.Y + r.H) * scale))
		if width > 0 && height > 0 {
			left = max(0, min(left, width))
			right = max(0, min(right, width))
			top = max(0, min(top, height))
			bottom = max(0, min(bottom, height))
		}
		bounds := deviceui.Rect{Left: left, Top: top, Right: right, Bottom: bottom}
		if !bounds.Valid() {
			continue
		}
		// 过滤屏幕边缘裁切后不足 8px 的极细露边残条（对 scrollable/list 容器豁免）。
		isScrollable := typ == "list"
		if !isScrollable && (bounds.Right-bounds.Left < minVisibleSliverPx || bounds.Bottom-bounds.Top < minVisibleSliverPx) {
			continue
		}

		label := strings.TrimSpace(r.Label)
		title := strings.TrimSpace(r.Title)
		val := strings.TrimSpace(r.Value)
		ident := strings.TrimSpace(r.Identifier)

		var text string
		if isPassword {
			// 密码框严禁回传明文或掩码值，仅保留占位标签与 password trait。
			if label == val {
				label = ""
			}
		} else {
			text = title
			if text == "" {
				text = val
			}
			if text == "" && label != "" {
				text = label
				label = ""
			}
			if label == text {
				label = ""
			}
		}

		if !r.Enabled {
			traits = append(traits, "disabled")
		}
		if r.Focused {
			traits = append(traits, "focused")
		}
		if r.Selected {
			traits = append(traits, "checked")
		}

		node := deviceui.Node{
			Type:       typ,
			ClassName:  r.Role,
			Text:       text,
			Label:      label,
			ResourceID: ident,
			Package:    foreground,
			Bounds:     bounds,
			Traits:     traits,
		}
		all = append(all, node)
		if isMeaningfulIOSNode(node) {
			meaningful = append(meaningful, node)
			meaningfulAllIdx = append(meaningfulAllIdx, len(all)-1)
		}
	}

	markOverlappingOccludedNodes(meaningful, all, width, height)

	for i := range meaningful {
		meaningful[i].Ref = fmt.Sprintf("e%d", i+1)
		if meaningful[i].HasTrait("occluded") {
			ai := meaningfulAllIdx[i]
			if ai >= 0 && ai < len(all) && !all[ai].HasTrait("occluded") {
				all[ai].Traits = append(all[ai].Traits, "occluded")
			}
		}
	}
	return &deviceui.Observation{
		CapturedAt:        time.Now(),
		Source:            source,
		Width:             width,
		Height:            height,
		ForegroundPackage: foreground,
		Nodes:             meaningful,
		AllNodes:          all,
	}
}

// markOverlappingOccludedNodes 对扁平无障碍树中明显被前景浮层/紧凑悬浮输入框遮挡的底层按钮打上 "occluded" trait：
//   - 场景 1（Phase 0 实测）：底部紧凑悬浮搜索框（AXSearchField/单行 editable 输入栏）覆盖在其后方滚过的列表行上；
//     多行大编辑区（高度 > 屏高 1/6）不参与全向遮挡标记，避免误伤悬浮工具条或 @mention 候选行。
//   - 场景 2（Phase 0 实测）：搜索建议浮层与底层同名/同槽位列表行高度重合（双向重叠 >=65%）；
//     豁免全屏关闭蒙层（>=90%）、AXCell/AXRow 容器、卡片内部子元素（完全内嵌且面积 <85%）及吸底悬浮固定按钮，
//     避免把前景吸底主按钮或卡片标题反向标成 occluded。
func markOverlappingOccludedNodes(nodes []deviceui.Node, all []deviceui.Node, screenW, screenH int) {
	if len(nodes) < 2 {
		return
	}
	isFullScreenBackdrop := func(r deviceui.Rect) bool {
		if screenW <= 0 || screenH <= 0 {
			return false
		}
		return float64(r.Right-r.Left) >= float64(screenW)*0.9 &&
			float64(r.Bottom-r.Top) >= float64(screenH)*0.9
	}
	rectContainsPoint := func(r deviceui.Rect, x, y int) bool {
		return x >= r.Left && x <= r.Right && y >= r.Top && y <= r.Bottom
	}
	// 收集 list 容器边界，用于防止列表内部滚动项反向把列表外固定底栏按钮标为 occluded。
	var listRects []deviceui.Rect
	for _, n := range all {
		if (n.Type == "list" || n.HasTrait("scrollable")) && n.Bounds.Valid() {
			listRects = append(listRects, n.Bounds)
		}
	}
	insideAnyList := func(r deviceui.Rect) bool {
		c := r.Center()
		for _, lr := range listRects {
			if rectContainsPoint(lr, c.X, c.Y) {
				return true
			}
		}
		return false
	}

	// 1. 紧凑悬浮可编辑输入框（如底部悬浮搜索栏）遮挡中心点落入其内的底层按钮/列表项。
	maxCompactInputH := 240
	if screenH > 0 {
		maxCompactInputH = max(maxCompactInputH, screenH/6)
	}
	for i := range nodes {
		if !nodes[i].HasTrait("editable") || isFullScreenBackdrop(nodes[i].Bounds) {
			continue
		}
		r := nodes[i].Bounds
		inW, inH := r.Right-r.Left, r.Bottom-r.Top
		if inH > maxCompactInputH {
			continue
		}
		for j := range nodes {
			if i == j || nodes[j].HasTrait("editable") || nodes[j].HasTrait("occluded") {
				continue
			}
			// 豁免输入框内部紧邻的嵌入式小图标按钮（如听写、清除按钮，面积明显小于输入框）。
			jr := nodes[j].Bounds
			jW, jH := jr.Right-jr.Left, jr.Bottom-jr.Top
			if jW < inW/2 && jH <= inH+20 {
				continue
			}
			c := jr.Center()
			if rectContainsPoint(r, c.X, c.Y) {
				nodes[j].Traits = append(nodes[j].Traits, "occluded")
			}
		}
	}

	// 2. 靠前的前景浮层按钮压住靠后的同槽位底层按钮（双向高重合，且排除容器/子元素与吸底按钮反向误判）。
	for i := range nodes {
		if isFullScreenBackdrop(nodes[i].Bounds) ||
			!nodes[i].HasTrait("clickable") ||
			nodes[i].HasTrait("editable") ||
			nodes[i].HasTrait("occluded") ||
			nodes[i].Type == "item" {
			continue
		}
		ri := nodes[i].Bounds
		areaI := float64((ri.Right - ri.Left) * (ri.Bottom - ri.Top))
		iInList := len(listRects) > 0 && insideAnyList(ri)
		for j := i + 1; j < len(nodes); j++ {
			if nodes[j].HasTrait("occluded") || nodes[j].HasTrait("editable") || isFullScreenBackdrop(nodes[j].Bounds) {
				continue
			}
			rj := nodes[j].Bounds
			// 列表内元素不得反向把列表外固定控件（如吸底主按钮）标成遮挡。
			if iInList && !insideAnyList(rj) {
				continue
			}
			// 豁免完全嵌在较大可点击卡片/容器内部的子元素（行尾图标、卡片标题或内部主按钮）。
			areaJ := float64((rj.Right - rj.Left) * (rj.Bottom - rj.Top))
			if areaI > 0 && areaJ < areaI*0.85 &&
				rj.Left >= ri.Left-4 && rj.Right <= ri.Right+4 &&
				rj.Top >= ri.Top-4 && rj.Bottom <= ri.Bottom+4 {
				continue
			}
			// 防止列表靠上滚动行（ri.Top < rj.Top）反向把下方吸底悬浮按钮（rj 延伸更低）标成 occluded。
			if screenH > 0 && rj.Bottom >= screenH*75/100 && ri.Top < rj.Top-4 && rj.Bottom > ri.Bottom+4 &&
				!strings.EqualFold(strings.TrimSpace(nodes[i].Text), strings.TrimSpace(nodes[j].Text)) {
				continue
			}
			// 仅当两节点同槽位高度重合（双向重叠均 >=65%）且后者中心被前者覆盖时标记遮挡。
			if rectContainsPoint(ri, rj.Center().X, rj.Center().Y) &&
				overlapRatio(ri, rj) >= 0.65 &&
				overlapRatio(rj, ri) >= 0.65 {
				nodes[j].Traits = append(nodes[j].Traits, "occluded")
			}
		}
	}
}

func overlapRatio(a, b deviceui.Rect) float64 {
	left := max(a.Left, b.Left)
	top := max(a.Top, b.Top)
	right := min(a.Right, b.Right)
	bottom := min(a.Bottom, b.Bottom)
	if right <= left || bottom <= top {
		return 0
	}
	inter := float64((right - left) * (bottom - top))
	areaB := float64((b.Right - b.Left) * (b.Bottom - b.Top))
	if areaB <= 0 {
		return 0
	}
	return inter / areaB
}

func isSecureAXNode(role, subrole string) bool {
	if role == "AXSecureTextField" || subrole == "AXSecureTextField" {
		return true
	}
	return strings.Contains(strings.ToLower(subrole), "securetextfield")
}

// HasFocusedPasswordField 判断当前无障碍树中是否存在聚焦中的密码输入框，用于熔断 Vision OCR 防明文泄露。
func HasFocusedPasswordField(obs *deviceui.Observation) bool {
	if obs == nil {
		return false
	}
	for _, n := range obs.AllNodes {
		if n.HasTrait("password") && n.HasTrait("focused") {
			return true
		}
	}
	for _, n := range obs.Nodes {
		if n.HasTrait("password") && n.HasTrait("focused") {
			return true
		}
	}
	return false
}

func mapAXRole(role, subrole string) (string, []string) {
	if strings.EqualFold(subrole, "AXSearchField") {
		return "input", []string{"clickable", "editable"}
	}
	switch role {
	case "AXButton", "AXMenuButton", "AXPopUpButton":
		return "button", []string{"clickable"}
	case "AXTextField", "AXTextArea", "AXSearchField", "AXComboBox":
		return "input", []string{"clickable", "editable"}
	case "AXCheckBox", "AXRadioButton", "AXSwitch":
		return "switch", []string{"clickable", "checkable"}
	case "AXLink":
		return "link", []string{"clickable"}
	case "AXTab", "AXRadioGroup":
		return "tab", []string{"clickable"}
	case "AXSlider":
		return "slider", []string{"clickable"}
	case "AXStaticText", "AXHeading":
		return "text", nil
	case "AXImage":
		return "image", nil
	case "AXScrollArea", "AXList", "AXTable", "AXOutline", "AXCollection":
		return "list", []string{"scrollable"}
	case "AXCell", "AXRow":
		return "item", []string{"clickable"}
	default:
		return "view", nil
	}
}

func isMeaningfulIOSNode(n deviceui.Node) bool {
	if n.ClassName == "AXApplication" || n.ClassName == "AXWindow" {
		return false
	}
	if n.Text != "" || n.Label != "" {
		return true
	}
	if n.HasTrait("editable") {
		return true
	}
	if n.HasTrait("clickable") && n.ResourceID != "" {
		return true
	}
	return false
}
