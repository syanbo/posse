package main

import (
	"testing"

	"posse/internal/deviceui"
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
