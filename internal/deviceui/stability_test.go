package deviceui

import "testing"

func TestObservationStableAndSignature(t *testing.T) {
	base := &Observation{
		ForegroundPackage: "设置",
		Width:             1206,
		Height:            2622,
		Nodes: []Node{
			{Type: "text", ClassName: "AXStaticText", Text: "18:20", Bounds: Rect{Left: 50, Top: 20, Right: 150, Bottom: 60}},
			{Type: "button", Text: "删除", Bounds: Rect{Left: 100, Top: 300, Right: 300, Bottom: 400}, Traits: []string{"clickable"}},
			{Type: "button", Text: "删除", Bounds: Rect{Left: 100, Top: 500, Right: 300, Bottom: 600}, Traits: []string{"clickable"}},
			{Type: "button", Text: "通用", Bounds: Rect{Left: 48, Top: 880, Right: 1158, Bottom: 1036}, Traits: []string{"clickable"}},
		},
	}

	// 1. 仅时钟变化 + 3px 微抖动：应判定稳定且签名一致
	jittered := &Observation{
		ForegroundPackage: "设置",
		Width:             1206,
		Height:            2622,
		Nodes: []Node{
			{Type: "text", ClassName: "AXStaticText", Text: "18:21", Bounds: Rect{Left: 50, Top: 20, Right: 150, Bottom: 60}},
			{Type: "button", Text: "删除", Bounds: Rect{Left: 102, Top: 301, Right: 302, Bottom: 401}, Traits: []string{"clickable"}},
			{Type: "button", Text: "删除", Bounds: Rect{Left: 101, Top: 502, Right: 301, Bottom: 602}, Traits: []string{"clickable"}},
			{Type: "button", Text: "通用", Bounds: Rect{Left: 48, Top: 882, Right: 1158, Bottom: 1038}, Traits: []string{"clickable"}},
		},
	}
	if !ObservationStable(base, jittered, DefaultStabilityTolerancePx) {
		t.Fatal("expected clock change + 3px jitter to be stable")
	}
	if ObservationSignature(base) != ObservationSignature(jittered) {
		t.Fatal("expected volatile clock change to keep signature identical")
	}

	// 2. 列表滚动漂移 40px：应判定不稳定且签名变化
	scrolled := &Observation{
		ForegroundPackage: "设置",
		Width:             1206,
		Height:            2622,
		Nodes: []Node{
			{Type: "button", Text: "删除", Bounds: Rect{Left: 100, Top: 260, Right: 300, Bottom: 360}, Traits: []string{"clickable"}},
			{Type: "button", Text: "删除", Bounds: Rect{Left: 100, Top: 460, Right: 300, Bottom: 560}, Traits: []string{"clickable"}},
			{Type: "button", Text: "通用", Bounds: Rect{Left: 48, Top: 840, Right: 1158, Bottom: 996}, Traits: []string{"clickable"}},
		},
	}
	if ObservationStable(base, scrolled, DefaultStabilityTolerancePx) {
		t.Fatal("expected 40px scroll drift to be unstable")
	}
	if ObservationSignature(base) == ObservationSignature(scrolled) {
		t.Fatal("expected 40px scroll drift to change signature")
	}

	// 3. 加载指示器识别
	loading := &Observation{
		Nodes: []Node{
			{Type: "view", ClassName: "AXBusyIndicator", Bounds: Rect{Left: 500, Top: 2000, Right: 560, Bottom: 2060}},
		},
	}
	if !IsLoadingIndicator(loading) {
		t.Fatal("expected AXBusyIndicator to be detected as loading indicator")
	}
	if !IsLoadingIndicator(&Observation{Nodes: []Node{{Type: "text", Text: "In progress"}}}) {
		t.Fatal("expected UIKit 'In progress' label to be detected as loading indicator")
	}
	if !IsLoadingIndicator(&Observation{Nodes: []Node{{Type: "text", Text: "正在载入"}}}) {
		t.Fatal("expected Chinese '正在载入' label to be detected as loading indicator")
	}
	if IsLoadingIndicator(base) {
		t.Fatal("normal screen should not be detected as loading indicator")
	}

	// 4. 状态型 trait 变化（checked/focused）必须改变 ObservationSignature，确保开关/焦点切换立即可见
	toggled := &Observation{
		ForegroundPackage: "设置",
		Width:             1206,
		Height:            2622,
		Nodes: []Node{
			{Type: "button", Text: "删除", Bounds: Rect{Left: 100, Top: 300, Right: 300, Bottom: 400}, Traits: []string{"clickable"}},
			{Type: "button", Text: "删除", Bounds: Rect{Left: 100, Top: 500, Right: 300, Bottom: 600}, Traits: []string{"clickable"}},
			{Type: "button", Text: "通用", Bounds: Rect{Left: 48, Top: 880, Right: 1158, Bottom: 1036}, Traits: []string{"clickable", "checked"}},
		},
	}
	if ObservationSignature(base) == ObservationSignature(toggled) {
		t.Fatal("expected checked trait toggle to change ObservationSignature")
	}
}
