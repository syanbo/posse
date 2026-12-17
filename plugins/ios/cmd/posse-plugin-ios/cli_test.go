package main

import (
	"slices"
	"testing"

	"posse/internal/deviceui"
	"posse/plugins/ios/internal/iossim"
)

func TestIOSCLIHelpers(t *testing.T) {
	if !isIOSElementRef("e1") || !isIOSElementRef("E99") || isIOSElementRef("e") || isIOSElementRef("12") {
		t.Fatal("isIOSElementRef mismatch")
	}
	x1, y1, x2, y2, ok := iosSwipeCoords("left", 1000, 2000)
	if !ok || x1 <= x2 || y1 != 1000 || y2 != 1000 {
		t.Fatalf("iosSwipeCoords(left) = (%d,%d)->(%d,%d) ok=%v", x1, y1, x2, y2, ok)
	}
	cond, err := parseIOSWaitCondition("label=Settings,type=Button")
	if err != nil || cond.Label != "Settings" || cond.Type != "Button" {
		t.Fatalf("parseIOSWaitCondition = %+v, %v", cond, err)
	}
	udid, useOCR, query, limit := parseObserveArgs([]string{"-u", "ABC", "--ocr", "-q", "Login", "--limit", "25"})
	if udid != "ABC" || !useOCR || query != "Login" || limit != 25 {
		t.Fatalf("parseObserveArgs = %q %v %q %d", udid, useOCR, query, limit)
	}
	srv := &iosPluginServer{snaps: map[string]*deviceui.SnapshotStore{}}
	obs := &deviceui.Observation{
		Width: 393, Height: 852,
		Nodes: []deviceui.Node{{Ref: "e1", Text: "Go", Bounds: deviceui.Rect{Left: 100, Top: 200, Right: 200, Bottom: 260}}},
	}
	srv.snapshotStore("U1").Save(obs, 0)
	pt, w, h, _, err := srv.resolveIOSPoint("U1", []string{"e1"})
	if err != nil || pt.X != 150 || pt.Y != 230 || w != 393 || h != 852 {
		t.Fatalf("resolveIOSPoint(e1) = %v %dx%d err=%v", pt, w, h, err)
	}
}

func TestMapHostModsToIOSHID(t *testing.T) {
	if got := mapHostModsToIOSHID(hostModCtrl); !slices.Equal(got, []uint32{hidLeftGUI}) {
		t.Fatalf("Ctrl -> %v, want [%x]", got, hidLeftGUI)
	}
	if got := mapHostModsToIOSHID(hostModCtrl | hostModShift); !slices.Equal(got, []uint32{hidLeftGUI, iossim.HIDKeyLeftShift}) {
		t.Fatalf("Ctrl+Shift -> %v, want [%x %x]", got, hidLeftGUI, iossim.HIDKeyLeftShift)
	}
	if got := mapHostModsToIOSHID(0); len(got) != 0 {
		t.Fatalf("no mods -> %v", got)
	}
}

func TestMergeAXAndOCRObservationAndTextMatch(t *testing.T) {
	ax := &deviceui.Observation{
		Source: "axp-translator",
		Width:  393, Height: 852,
		Nodes: []deviceui.Node{
			{Ref: "e1", Text: "Login", Bounds: deviceui.Rect{Left: 50, Top: 100, Right: 200, Bottom: 150}},
		},
	}
	ocrObs := &deviceui.Observation{
		Source: "ocr",
		Width:  393, Height: 852,
		Nodes: []deviceui.Node{
			// 重叠在 Login 内部，应被去重
			{Ref: "e1", Text: "Login", Bounds: deviceui.Rect{Left: 80, Top: 110, Right: 160, Bottom: 140}},
			// 不重叠的 Canvas 按钮，应保留并编号为 e2
			{Ref: "e2", Text: "Continue", Bounds: deviceui.Rect{Left: 50, Top: 400, Right: 250, Bottom: 460}},
		},
	}
	merged := mergeAXAndOCRObservation(ax, ocrObs)
	if merged.Source != "axp-translator+ocr" || len(merged.Nodes) != 2 || merged.Nodes[1].Ref != "e2" || merged.Nodes[1].Text != "Continue" {
		t.Fatalf("unexpected merged observation: %+v", merged)
	}
	// AllNodes 必须同步包含融合的 OCR 节点，否则 wait --present / --absent 会失准
	if !deviceui.CheckPresent(merged, []deviceui.Condition{{Text: "Continue"}}) {
		t.Fatal("CheckPresent did not find merged OCR node in AllNodes")
	}
	if abs, ok := deviceui.CheckAbsent(merged, []deviceui.Condition{{Text: "Continue"}}); abs || !ok {
		t.Fatalf("CheckAbsent falsely reported merged OCR node absent: abs=%v ok=%v", abs, ok)
	}
	matches := findTextMatchNodes(merged, "continue")
	if len(matches) != 1 || matches[0].Ref != "e2" {
		t.Fatalf("findTextMatchNodes(continue) = %+v", matches)
	}
}

func TestParseDeviceAndPosArgs(t *testing.T) {
	u, pos := parseDeviceAndPosArgs([]string{"./build/Demo.app"}, 2)
	if u != "" || !slices.Equal(pos, []string{"./build/Demo.app"}) {
		t.Fatalf("single arg = (%q, %v)", u, pos)
	}
	u, pos = parseDeviceAndPosArgs([]string{"B5FE03A4-8473-4725-87ED-3A03895C5F9E", "./build/Demo.app"}, 2)
	if u != "B5FE03A4-8473-4725-87ED-3A03895C5F9E" || !slices.Equal(pos, []string{"./build/Demo.app"}) {
		t.Fatalf("legacy udid arg = (%q, %v)", u, pos)
	}
	u, pos = parseDeviceAndPosArgs([]string{"-u", "SIM1", "com.example.app", "--flag"}, 2)
	if u != "SIM1" || !slices.Equal(pos, []string{"com.example.app", "--flag"}) {
		t.Fatalf("-u flag = (%q, %v)", u, pos)
	}
}
