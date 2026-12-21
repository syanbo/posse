package devicemedia

import (
	"image"
	"image/color"
	"path/filepath"
	"testing"
)

func solidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func TestLosslessMP4WriterAndReadMP4FramesRoundTrip(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "ios-lossless.mp4")
	w, err := OpenLosslessMP4(dst, image.Pt(128, 96))
	if err != nil {
		t.Fatalf("OpenLosslessMP4: %v", err)
	}
	colors := []color.RGBA{
		{R: 230, G: 20, B: 20, A: 255},
		{R: 20, G: 220, B: 20, A: 255},
		{R: 20, G: 20, B: 230, A: 255},
		{R: 230, G: 230, B: 20, A: 255},
	}
	for i, c := range colors {
		if _, err := w.AppendRGBA(solidRGBA(128, 96, c), int64(i)*33333); err != nil {
			w.Cancel()
			t.Fatalf("AppendRGBA frame %d: %v", i, err)
		}
	}
	res, err := w.Finish(200000)
	if err != nil {
		t.Fatalf("Finish: %v", err)
	}
	if res.Width != 128 || res.Height != 96 || res.Frames != 4 || res.DurationMs < 199 {
		t.Fatalf("unexpected finish result: %+v", res)
	}

	// 只抽取第 1 和第 3 帧，验证 1:1 帧序号对齐与色彩正确
	got := map[int]*image.RGBA{}
	err = ReadMP4Frames(dst, map[int]bool{1: true, 3: true}, func(frameNum int, img *image.RGBA) error {
		got[frameNum] = img
		return nil
	})
	if err != nil {
		t.Fatalf("ReadMP4Frames: %v", err)
	}
	if len(got) != 2 || got[1] == nil || got[3] == nil {
		t.Fatalf("expected frames 1 and 3, got keys=%v", got)
	}
	if got[1].Bounds().Size() != image.Pt(128, 96) {
		t.Fatalf("unexpected decoded size %v", got[1].Bounds().Size())
	}
	p1 := got[1].RGBAAt(64, 48)
	p3 := got[3].RGBAAt(64, 48)
	if p1.R < 180 || p1.G > 60 || p1.B > 60 {
		t.Fatalf("frame 1 expected red, got %+v", p1)
	}
	if p3.B < 180 || p3.R > 60 || p3.G > 60 {
		t.Fatalf("frame 3 expected blue, got %+v", p3)
	}
}
