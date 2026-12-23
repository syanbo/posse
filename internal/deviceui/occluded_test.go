package deviceui

import "testing"

func TestMarkOverlappingOccludedNodesSharedRules(t *testing.T) {
	// 场景 1：浮层同名行 + 底部悬浮搜索框遮挡底层列表项（不误标嵌入式听写图标），且同步回写 AllNodes。
	nodes := []Node{
		{Type: "Table", Bounds: Rect{Left: 0, Top: 120, Right: 1179, Bottom: 2200}},
		{Type: "Button", Text: "通用", Bounds: Rect{Left: 48, Top: 900, Right: 1131, Bottom: 1044}, Traits: []string{"clickable"}},
		{Type: "Button", Text: "通用", Bounds: Rect{Left: 48, Top: 906, Right: 1131, Bottom: 1050}, Traits: []string{"clickable"}},
		{Type: "Button", Text: "屏幕时间", Bounds: Rect{Left: 48, Top: 2220, Right: 1131, Bottom: 2364}, Traits: []string{"clickable"}},
		{Type: "SearchField", Text: "搜索", Bounds: Rect{Left: 84, Top: 2240, Right: 1095, Bottom: 2340}, Traits: []string{"clickable", "editable"}},
		{Type: "Button", Text: "听写", Bounds: Rect{Left: 1000, Top: 2254, Right: 1066, Bottom: 2320}, Traits: []string{"clickable"}},
	}
	all := append([]Node(nil), nodes...)
	MarkOverlappingOccludedNodes(nodes, all, nil, 1179, 2556)

	if nodes[1].HasTrait("occluded") || !nodes[2].HasTrait("occluded") {
		t.Fatalf("expected overlay 通用 visible and background 通用 occluded: [1]=%v [2]=%v", nodes[1].Traits, nodes[2].Traits)
	}
	if !nodes[3].HasTrait("occluded") || !all[3].HasTrait("occluded") {
		t.Fatalf("expected 屏幕时间 behind floating SearchField occluded in both Nodes and AllNodes: node=%v all=%v", nodes[3].Traits, all[3].Traits)
	}
	if nodes[5].HasTrait("occluded") {
		t.Fatalf("embedded Dictate button must NOT be occluded: %v", nodes[5].Traits)
	}

	// 场景 2：Table 内部靠底滚动行 vs Table 外部前景吸底主按钮，绝不得反向把吸底主按钮标成 occluded。
	shopNodes := []Node{
		{Type: "Table", Bounds: Rect{Left: 0, Top: 120, Right: 1179, Bottom: 2200}},
		{Type: "Button", Text: "商品规格", Bounds: Rect{Left: 48, Top: 2120, Right: 1131, Bottom: 2260}, Traits: []string{"clickable"}},
		{Type: "Button", Text: "立即购买", Bounds: Rect{Left: 48, Top: 2210, Right: 1131, Bottom: 2360}, Traits: []string{"clickable"}},
	}
	MarkOverlappingOccludedNodes(shopNodes, shopNodes, nil, 1179, 2556)
	if shopNodes[2].HasTrait("occluded") {
		t.Fatalf("sticky bottom CTA outside Table must NOT be occluded: %v", shopNodes[2].Traits)
	}

	// 场景 3：allIdx 映射回写（len(all) > len(nodes)）与 Traits 截断隔离（不产生重复 occluded 或跨数组别名污染）。
	all3 := []Node{
		{Type: "Table", Bounds: Rect{Left: 0, Top: 120, Right: 1179, Bottom: 2200}},
		{Type: "Button", Text: "隐私与安全性", Bounds: Rect{Left: 48, Top: 2220, Right: 1131, Bottom: 2364}, Traits: []string{"clickable"}},
		{Type: "SearchField", Text: "搜索", Bounds: Rect{Left: 84, Top: 2240, Right: 1095, Bottom: 2340}, Traits: []string{"clickable", "editable"}},
	}
	nodes3 := []Node{all3[1], all3[2]}
	allIdx3 := []int{1, 2}
	MarkOverlappingOccludedNodes(nodes3, all3, allIdx3, 1179, 2556)
	if !nodes3[0].HasTrait("occluded") || !all3[1].HasTrait("occluded") {
		t.Fatalf("expected allIdx mapping to sync occluded back to all3[1]: node=%v all=%v", nodes3[0].Traits, all3[1].Traits)
	}
	occCount := 0
	for _, tr := range all3[1].Traits {
		if tr == "occluded" {
			occCount++
		}
	}
	if occCount != 1 {
		t.Fatalf("expected exactly 1 occluded trait in all3[1], got %d: %v", occCount, all3[1].Traits)
	}
}
