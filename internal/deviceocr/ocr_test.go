package deviceocr

import (
	"context"
	"image"
	"runtime"
	"testing"
)

func TestVisionBoxToRect(t *testing.T) {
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

func TestUTF16SubstringRangesAndProportionalFallback(t *testing.T) {
	line := "Agree to Terms and Privacy Policy"
	rgs := utf16SubstringRanges(line, "privacy")
	if len(rgs) != 1 || rgs[0][0] != 19 || rgs[0][1] != 7 {
		t.Fatalf("ascii range = %v, want [[19 7]]", rgs)
	}
	sub := proportionalSubRect(image.Rect(100, 200, 430, 240), rgs[0][0], rgs[0][1], uint64(len(line)))
	if sub.Min.X <= 250 || sub.Max.X >= 400 || sub.Min.Y != 200 || sub.Max.Y != 240 {
		t.Fatalf("unexpected proportional subrect: %v", sub)
	}
}

func TestRecognizeImageRepeatedCallsDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" || !Available() {
		t.Skip("Vision OCR requires darwin")
	}
	img := image.NewRGBA(image.Rect(0, 0, 200, 100))
	for i := 1; i <= 3; i++ {
		if _, err := RecognizeImage(context.Background(), img, Options{Accurate: true}); err != nil {
			t.Fatalf("RecognizeImage call %d failed: %v", i, err)
		}
	}
}
