package iossim

import (
	"math"
	"testing"
)

func TestBuildObservationSliverDropAndListExempt(t *testing.T) {
	raw := []RawAXNode{
		// 边缘裁切后高度仅 5px（<8px），应丢弃
		{Role: "AXButton", Label: "SliverRow", X: 16, Y: 872.5, W: 360, H: 1.5, Enabled: true},
		// 正常按钮，保留
		{Role: "AXButton", Label: "NormalRow", X: 16, Y: 200, W: 360, H: 44, Enabled: true},
		// 列表容器即使贴边极窄也应豁免（仍在 AllNodes 中）
		{Role: "AXScrollArea", Label: "MainList", X: 0, Y: 872.5, W: 402, H: 1.5, Enabled: true},
	}
	obs := BuildObservation(raw, 1206, 2622, 3, "Settings", "axp-translator")
	if len(obs.Nodes) != 2 {
		t.Fatalf("expected 2 meaningful nodes (NormalRow + MainList), got %d: %+v", len(obs.Nodes), obs.Nodes)
	}
	if obs.Nodes[0].Text != "NormalRow" || obs.Nodes[1].Text != "MainList" {
		t.Fatalf("unexpected nodes: %+v", obs.Nodes)
	}
}

func TestBuildObservationOccludedFloatingSearchBarAndOverlay(t *testing.T) {
	raw := []RawAXNode{
		// 1. 搜索建议浮层排在前部，直接盖住下方底层同名列表项
		{Role: "AXButton", Label: "通用", X: 16, Y: 300, W: 370, H: 48, Enabled: true},
		// 2. 底层被浮层压住的同名项
		{Role: "AXButton", Label: "通用", X: 16, Y: 302, W: 370, H: 48, Enabled: true},
		// 3. 滚到底部悬浮搜索栏后方的列表项（应标 occluded）
		{Role: "AXButton", Label: "隐私与安全性", X: 16, Y: 785, W: 370, H: 48, Enabled: true},
		// 4. 底部悬浮搜索栏（AXTextField + subrole AXSearchField）
		{Role: "AXTextField", Subrole: "AXSearchField", Label: "搜索", X: 16, Y: 780, W: 370, H: 52, Enabled: true},
		// 5. 搜索栏内部嵌入式听写图标（小按钮，不应误标 occluded）
		{Role: "AXButton", Label: "听写", X: 344, Y: 790, W: 32, H: 32, Enabled: true},
		// 6. 全屏关闭蒙层（>=90% 屏），绝不能误标其他合法按钮
		{Role: "AXButton", Label: "关闭关联菜单", X: 0, Y: 0, W: 402, H: 874, Enabled: true},
		// 7. 正常可见菜单按钮（在全屏蒙层之后，不应被全屏蒙层误标 occluded）
		{Role: "AXButton", Label: "复制链接", X: 40, Y: 500, W: 280, H: 44, Enabled: true},
		// 8. 可点击列表行 + 其内部行尾小图标按钮（嵌入式子按钮不应误标 occluded）
		{Role: "AXButton", Label: "Wi-Fi 行", X: 16, Y: 400, W: 370, H: 48, Enabled: true},
		{Role: "AXButton", Label: "更多信息", X: 344, Y: 408, W: 32, H: 32, Enabled: true},
	}

	obs := BuildObservation(raw, 1206, 2622, 3, "Settings", "axp-translator")
	byLabel := func(want string) []bool {
		var out []bool
		for _, n := range obs.Nodes {
			if n.Text == want || n.Label == want {
				out = append(out, n.HasTrait("occluded"))
			}
		}
		return out
	}

	if got := byLabel("通用"); len(got) != 2 || got[0] || !got[1] {
		t.Fatalf("expected foreground 通用 visible and background 通用 occluded, got %v", got)
	}
	if got := byLabel("隐私与安全性"); len(got) != 1 || !got[0] {
		t.Fatalf("expected row behind floating search bar to be occluded, got %v", got)
	}
	if got := byLabel("听写"); len(got) != 1 || got[0] {
		t.Fatalf("embedded dictate button inside search bar must NOT be occluded, got %v", got)
	}
	if got := byLabel("复制链接"); len(got) != 1 || got[0] {
		t.Fatalf("button under full-screen dismiss backdrop must NOT be occluded, got %v", got)
	}
	if got := byLabel("更多信息"); len(got) != 1 || got[0] {
		t.Fatalf("embedded trailing accessory button inside cell must NOT be occluded, got %v", got)
	}
	// 验证 AllNodes 同步了 occluded trait（供 wait --present trait=occluded 使用）
	foundOccludedInAll := false
	for _, n := range obs.AllNodes {
		if n.Text == "隐私与安全性" && n.HasTrait("occluded") {
			foundOccludedInAll = true
		}
	}
	if !foundOccludedInAll {
		t.Fatal("expected occluded trait to be synced back to obs.AllNodes")
	}
}

func TestBuildObservationNoFalseOccludedForStickyBarCardAndRichEditor(t *testing.T) {
	raw := []RawAXNode{
		// 1. 滚到底部吸底按钮后方的列表行（排在前面）与前景吸底主按钮（排在后面，延伸更低）
		{Role: "AXButton", Label: "商品规格", X: 16, Y: 770, W: 370, H: 48, Enabled: true},
		{Role: "AXButton", Label: "立即购买", X: 16, Y: 785, W: 370, H: 54, Enabled: true},
		// 2. 卡片按钮及其内部占 50% 面积的主标题/子按钮
		{Role: "AXButton", Label: "订单卡片", X: 16, Y: 180, W: 370, H: 120, Enabled: true},
		{Role: "AXButton", Label: "查看详情", X: 40, Y: 220, W: 280, H: 60, Enabled: true},
		// 3. 占屏高 60% 的多行富文本编辑器 + 浮在其上方的 @mention 候选行（不得被大编辑区标为 occluded）
		{Role: "AXTextArea", Label: "正文编辑器", X: 0, Y: 120, W: 402, H: 520, Enabled: true},
		{Role: "AXButton", Label: "@Alice", X: 16, Y: 260, W: 340, H: 44, Enabled: true},
	}
	obs := BuildObservation(raw, 1206, 2622, 3, "Shop", "axp-translator")
	for _, wantVisible := range []string{"立即购买", "查看详情", "@Alice"} {
		found := false
		for _, n := range obs.Nodes {
			if n.Text == wantVisible {
				found = true
				if n.HasTrait("occluded") {
					t.Fatalf("legitimate foreground node %q must NOT be marked occluded", wantVisible)
				}
			}
		}
		if !found {
			t.Fatalf("expected foreground node %q in obs.Nodes, got %+v", wantVisible, obs.Nodes)
		}
	}
}

func TestLooksLikeAlertLayoutAndWordBoundaries(t *testing.T) {
	const logW, logH = 402.0, 874.0

	// 1. 真实居中系统权限弹窗 -> true
	permAlert := []alertButtonCandidate{
		{Label: "使用 App 时允许", X: 66, Y: 430, W: 270, H: 44},
		{Label: "允许一次", X: 66, Y: 474, W: 270, H: 44},
		{Label: "不允许", X: 66, Y: 518, W: 270, H: 44},
	}
	if !looksLikeAlertLayout(permAlert, logW, logH, false, true) {
		t.Fatal("expected centered SpringBoard permission alert to match")
	}

	// 1b. 横屏 iPhone / iPad 上 270pt 宽双按钮并排 UIAlertController（单按钮 135pt）-> true
	landscapeAlert := []alertButtonCandidate{
		{Label: "Cancel", X: 302, Y: 210, W: 135, H: 44},
		{Label: "Allow", X: 437, Y: 210, W: 135, H: 44},
	}
	if !looksLikeAlertLayout(landscapeAlert, 874, 402, false, true) {
		t.Fatal("expected landscape side-by-side 2-button alert to match")
	}

	// 2. 真实底部 ActionSheet -> true
	sheet := []alertButtonCandidate{
		{Label: "删除照片", X: 12, Y: 720, W: 378, H: 56},
		{Label: "取消", X: 12, Y: 786, W: 378, H: 56},
	}
	if !looksLikeAlertLayout(sheet, logW, logH, true, false) {
		t.Fatal("expected bottom ActionSheet to match")
	}

	// 3. 普通登录页（无弹窗关键词）-> false
	loginPage := []alertButtonCandidate{
		{Label: "登录", X: 40, Y: 420, W: 322, H: 48},
		{Label: "注册账号", X: 40, Y: 488, W: 322, H: 48},
	}
	if looksLikeAlertLayout(loginPage, logW, logH, false, false) {
		t.Fatal("ordinary login page must NOT be detected as alert")
	}

	// 4. 含 "Book"/"TikTok"/"偏好设置"/"好友" 的普通页面（词边界防护）-> false
	wordTrap := []alertButtonCandidate{
		{Label: "Facebook", X: 66, Y: 400, W: 270, H: 44},
		{Label: "TikTok", X: 66, Y: 450, W: 270, H: 44},
		{Label: "偏好设置", X: 66, Y: 500, W: 270, H: 44},
	}
	if looksLikeAlertLayout(wordTrap, logW, logH, false, false) {
		t.Fatal("substring false-positive words (Book/TikTok/偏好设置) must NOT match alert")
	}

	// 5. 锁屏手电筒 + 相机（底部角落极窄图标）-> false
	lockScreen := []alertButtonCandidate{
		{Label: "手电筒", X: 46, Y: 760, W: 50, H: 50},
		{Label: "相机", X: 306, Y: 760, W: 50, H: 50},
	}
	if looksLikeAlertLayout(lockScreen, logW, logH, false, true) {
		t.Fatal("Lock Screen flashlight/camera buttons must NOT match alert")
	}

	// 6. 校验同轴反向翻页动作映射与 alert action 校验
	if opp, ok := oppositeScrollAXAction("down"); !ok || opp != "AXScrollUpByPage" {
		t.Fatalf("opposite(down) = (%q, %v)", opp, ok)
	}
	if opp, ok := oppositeScrollAXAction("right"); !ok || opp != "AXScrollLeftByPage" {
		t.Fatalf("opposite(right) = (%q, %v)", opp, ok)
	}
	if isValidAlertAction("foo") || !isValidAlertAction("dismiss") {
		t.Fatal("isValidAlertAction mismatch")
	}
}

func TestSliderTrackDragPoints(t *testing.T) {
	// 1. 百分比与数值解析（防止 "1%" 被误解析为 1.0）
	if v, ok := parseSliderNormalizedValue("1%", 0, 1); !ok || v < 0.009 || v > 0.011 {
		t.Fatalf("parseSliderNormalizedValue(1%%) = (%v, %v), want ~0.01", v, ok)
	}
	if v, ok := parseSliderNormalizedValue("100%", 0, 1); !ok || v != 1.0 {
		t.Fatalf("parseSliderNormalizedValue(100%%) = (%v, %v), want 1.0", v, ok)
	}
	if v, ok := parseSliderNormalizedValue("50", 0, 100); !ok || v != 0.5 {
		t.Fatalf("parseSliderNormalizedValue(50 in 0..100) = (%v, %v), want 0.5", v, ok)
	}
	if _, ok := parseSliderNormalizedValue("NaN", 0, 1); ok {
		t.Fatal("parseSliderNormalizedValue must reject NaN")
	}

	// 2. 已知当前 Thumb 在右端 100% 时，调至 0.15 必须从右端起拖而非 50% 中点
	curRight := 1.0
	sx, tx, cy, clamped := sliderTrackDragPoints(48, 1800, 1158, 1980, &curRight, 0.15)
	if clamped != 0.15 || cy != 1890 || sx < 950 || sx > 1050 || tx >= sx {
		t.Fatalf("1.0->0.15 drag should start near right thumb: (%d->%d, y=%d, clamped=%v)", sx, tx, cy, clamped)
	}

	// 3. 未知当前值时回退轨道中点并保留侧边图标内缩
	sx2, tx2, cy2, clamped2 := sliderTrackDragPoints(48, 1800, 1158, 1980, nil, 1.5)
	if clamped2 != 1.0 || cy2 != 1890 || tx2 > 1050 || sx2 >= tx2 {
		t.Fatalf("nil->1.5 clamped drag = (%d->%d, y=%d, clamped=%v)", sx2, tx2, cy2, clamped2)
	}

	// 4. 起止点相近时自动微偏起拖点以触发 UISlider tracking
	curMid := 0.5
	sx3, tx3, _, clamped3 := sliderTrackDragPoints(48, 1800, 1158, 1980, &curMid, 0.5)
	if clamped3 != 0.5 || sx3 == tx3 {
		t.Fatalf("0.5->0.5 drag should nudge startX away from targetX: (%d->%d)", sx3, tx3)
	}

	// 5. 闭环自校准纠偏：0.83->0.15 首次拖到 0.00（撞左端）应标定轨道宽并向右纠偏；
	// 0.00->0.50 过冲到 0.67 应按实测轨道宽反算真实 Thumb（约 706px）向左拖回 603px，而非从旧抬手点 603 抓空。
	initW := sliderInitialTrackWidth(48, 1158)
	cs1, ct1, tw1, ok1 := sliderCorrectiveDrag(48, 1158, 870, 320, initW, 0.83, 0.00, 0.15)
	if !ok1 || ct1 <= cs1 || cs1 < 250 || cs1 > 300 || ct1-cs1 < 70 || ct1-cs1 > 130 || tw1 < 640 || tw1 > 680 {
		t.Fatalf("0.00->0.15 corrective drag unexpected: (%d->%d, tw=%.1f, ok=%v)", cs1, ct1, tw1, ok1)
	}
	cs2, ct2, tw2, ok2 := sliderCorrectiveDrag(48, 1158, 198, 603, initW, 0.00, 0.67, 0.50)
	if !ok2 || cs2 < 690 || cs2 > 720 || ct2 < 595 || ct2 > 610 || tw2 < 590 || tw2 > 620 {
		t.Fatalf("0.67->0.50 corrective drag unexpected: (%d->%d, tw=%.1f, ok=%v)", cs2, ct2, tw2, ok2)
	}
	// 抓空未移动时，轨道宽必须继续向内收缩而非变宽。
	csMiss, _, twMiss, okMiss := sliderCorrectiveDrag(48, 1158, 220, 320, tw1, 0.00, 0.00, 0.15)
	if !okMiss || twMiss >= tw1 || csMiss <= cs1 {
		t.Fatalf("missed-thumb retry should shrink trackW inward: prev=(%d, tw=%.1f) next=(%d, tw=%.1f, ok=%v)", cs1, tw1, csMiss, twMiss, okMiss)
	}
	if _, _, _, ok3 := sliderCorrectiveDrag(48, 1158, 603, 870, initW, 0.50, 0.83, 0.85); ok3 {
		t.Fatal("0.83 vs 0.85 is already within 0.09 tolerance and should not trigger corrective drag")
	}

	// 6. 物理离散滑块仿真：在多种真实有效轨道宽（480..940px，7 档 0%/17%/33%/50%/67%/83%/100%，Thumb 热区半径 66px）
	// 下完整仿真 50% -> 0.85(83%) -> 0.15(17%) -> 0.50(50%)，验证闭环 3 步内 100% 精准收敛。
	ticks := []float64{0.0, 0.17, 0.33, 0.50, 0.67, 0.83, 1.0}
	snapTick := func(v float64) float64 {
		best := ticks[0]
		bestD := math.Abs(v - best)
		for _, tk := range ticks[1:] {
			if d := math.Abs(v - tk); d < bestD {
				best = tk
				bestD = d
			}
		}
		return best
	}
	for _, realTrackW := range []float64{480, 520, 560, 605, 666, 740, 810, 880, 940} {
		center := 603.0
		cur := 0.50
		simulateDrag := func(sx, tx int) {
			thumbX := center + (cur-0.5)*realTrackW
			// 仅当起拖点命中 Thumb 热区（半径 66px）时 UISlider 才接管相对拖动。
			if math.Abs(float64(sx)-thumbX) > 66 {
				return
			}
			newThumbX := thumbX + float64(tx-sx)
			raw := (newThumbX-center)/realTrackW + 0.5
			if raw < 0 {
				raw = 0
			} else if raw > 1 {
				raw = 1
			}
			cur = snapTick(raw)
		}
		seq := []struct {
			target float64
			want   float64
		}{
			{0.85, 0.83},
			{0.15, 0.17},
			{0.50, 0.50},
		}
		for _, step := range seq {
			prevNorm := cur
			sx, tx, _, clamped := sliderTrackDragPoints(48, 1963, 1158, 2203, &prevNorm, step.target)
			simulateDrag(sx, tx)
			estW := sliderInitialTrackWidth(48, 1158)
			pStart, pEnd := sx, tx
			for range 3 {
				cs, ct, nextW, need := sliderCorrectiveDrag(48, 1158, pStart, pEnd, estW, prevNorm, cur, clamped)
				estW = nextW
				if !need {
					break
				}
				prevNorm = cur
				simulateDrag(cs, ct)
				pStart, pEnd = cs, ct
			}
			if cur != step.want {
				t.Fatalf("realTrackW=%.0f target=%.2f landed on %.2f, want %.2f", realTrackW, step.target, cur, step.want)
			}
		}
	}
}

func TestPickAlertButtonIndexAndScrollActionMapping(t *testing.T) {
	btns := []string{"不允许", "使用 App 时允许", "允许一次"}
	if idx := pickAlertButtonIndex(btns, "accept", ""); idx != 1 {
		t.Fatalf("accept index = %d, want 1", idx)
	}
	if idx := pickAlertButtonIndex(btns, "dismiss", ""); idx != 0 {
		t.Fatalf("dismiss index = %d, want 0", idx)
	}
	if idx := pickAlertButtonIndex(btns, "tap", "允许一次"); idx != 2 {
		t.Fatalf("tap exact index = %d, want 2", idx)
	}
	if idx := pickAlertButtonIndex([]string{"Cancel", "Delete"}, "accept", ""); idx != 1 {
		t.Fatalf("en accept index = %d, want 1", idx)
	}
	if idx := pickAlertButtonIndex([]string{"Cancel", "Delete"}, "dismiss", ""); idx != 0 {
		t.Fatalf("en dismiss index = %d, want 0", idx)
	}

	if act, ok := scrollDirectionToAXAction("down"); !ok || act != "AXScrollDownByPage" {
		t.Fatalf("down -> (%q, %v)", act, ok)
	}
	if act, ok := scrollDirectionToAXAction("up"); !ok || act != "AXScrollUpByPage" {
		t.Fatalf("up -> (%q, %v)", act, ok)
	}
	if _, ok := scrollDirectionToAXAction("diagonal"); ok {
		t.Fatal("expected invalid direction to return ok=false")
	}
}
