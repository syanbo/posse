package deviceui

import "strings"

// MarkOverlappingOccludedNodes 对扁平或浅层无障碍树中明显被前景浮层/紧凑悬浮输入框遮挡的底层控件打上 "occluded" trait，
// 供模拟器与 USB 真机共用，确保 tap-text / scroll-to 自动降权被遮挡节点。
//   - Pass 1：紧凑单行可编辑输入框（如底部悬浮搜索栏，高度 <= max(240, screenH/6)）遮挡中心点落入其内的底层按钮/列表项；
//     豁免多行大编辑区与输入框内部小图标（如听写、清除按钮）。
//   - Pass 2：靠前的前景浮层按钮压住靠后的同槽位底层按钮（双向重叠 >=65%）；
//     豁免全屏关闭蒙层（>=90%）、Cell/Item 容器、完全内嵌于较大容器的子元素（<85% 面积）及吸底固定按钮。
//   - allIdx 非空时按索引映射把新增的 "occluded" 同步回写至 all；allIdx 为空且 len(all)==len(nodes) 时按同下标同步。
func MarkOverlappingOccludedNodes(nodes []Node, all []Node, allIdx []int, screenW, screenH int) {
	if len(nodes) < 2 {
		return
	}
	isFullScreenBackdrop := func(r Rect) bool {
		if screenW <= 0 || screenH <= 0 {
			return false
		}
		return float64(r.Right-r.Left) >= float64(screenW)*0.9 &&
			float64(r.Bottom-r.Top) >= float64(screenH)*0.9
	}
	rectContainsPoint := func(r Rect, x, y int) bool {
		return x >= r.Left && x <= r.Right && y >= r.Top && y <= r.Bottom
	}

	// 收集可滚动容器边界（同时兼容模拟器 "list" 与真机 "ScrollView"/"Table"/"CollectionView"），
	// 用于防止列表内滚动项反向把列表外固定底栏按钮标为 occluded。
	var listRects []Rect
	scanLists := all
	if len(scanLists) == 0 {
		scanLists = nodes
	}
	for _, n := range scanLists {
		if isScrollableContainerNode(n) && n.Bounds.Valid() {
			listRects = append(listRects, n.Bounds)
		}
	}
	insideAnyList := func(r Rect) bool {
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
			// 豁免输入框内部紧邻的嵌入式小图标按钮（如听写、清除按钮）。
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
			isCellContainerNode(nodes[i]) {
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

	// 同步回写 occluded 到 AllNodes，保证 wait --present trait=occluded 口径一致。
	if len(all) == 0 {
		return
	}
	if len(allIdx) == len(nodes) {
		for i := range nodes {
			if !nodes[i].HasTrait("occluded") {
				continue
			}
			ai := allIdx[i]
			if ai >= 0 && ai < len(all) && !all[ai].HasTrait("occluded") {
				all[ai].Traits = append(all[ai].Traits, "occluded")
			}
		}
		return
	}
	if len(allIdx) == 0 && len(all) == len(nodes) {
		for i := range nodes {
			if nodes[i].HasTrait("occluded") && !all[i].HasTrait("occluded") {
				all[i].Traits = append(all[i].Traits, "occluded")
			}
		}
	}
}

func isScrollableContainerNode(n Node) bool {
	if n.Type == "list" || n.HasTrait("scrollable") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(n.Type)) {
	case "scrollview", "table", "collectionview":
		return true
	default:
		return false
	}
}

func isCellContainerNode(n Node) bool {
	switch strings.ToLower(strings.TrimSpace(n.Type)) {
	case "item", "cell":
		return true
	default:
		return false
	}
}

func overlapRatio(a, b Rect) float64 {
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
