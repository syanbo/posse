package ocr

import (
	"image"
	"testing"
)

func TestVisionBoxToRect(t *testing.T) {
	// Vision 原点在左下角：(0.1, 0.8, 0.5, 0.1) 对应顶部 y=[0.1, 0.2]
	got := visionBoxToRect(0.1, 0.8, 0.5, 0.1, 1000, 2000)
	want := image.Rect(100, 200, 600, 400)
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestToObservation(t *testing.T) {
	obs := ToObservation([]Box{
		{Text: "  Settings ", Confidence: 0.98, Bounds: image.Rect(10, 20, 110, 60)},
		{Text: "", Bounds: image.Rect(0, 0, 10, 10)},
	}, 400, 800, "")
	if obs.Source != "vision-ocr" || len(obs.Nodes) != 1 {
		t.Fatalf("unexpected observation: %+v", obs)
	}
	if obs.Nodes[0].Ref != "e1" || obs.Nodes[0].Text != "Settings" || !obs.Nodes[0].HasTrait("ocr") {
		t.Fatalf("unexpected node: %+v", obs.Nodes[0])
	}
}
