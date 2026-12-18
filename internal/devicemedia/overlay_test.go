package devicemedia

import (
	"bytes"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func solidFrame(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func countNonBlackPixels(img *image.RGBA, rect image.Rectangle) int {
	rect = rect.Intersect(img.Bounds())
	n := 0
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if c.R > 10 || c.G > 10 || c.B > 10 {
				n++
			}
		}
	}
	return n
}

func TestOverlayAICursorAndTouchRendering(t *testing.T) {
	var ov overlayTracker
	t0 := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)

	// 1. 触发 AI 点击：滑移完成后针尖应精确落于 (200, 300) 并绘制蓝色指针与白色描边。
	ov.setCursor(CursorOverlay{Kind: "tap", X1: 200, Y1: 300, Width: 400, Height: 800}, t0)
	snap := ov.snapshot(t0.Add(250 * time.Millisecond))
	if !snap.visible || !snap.hasPointer || !snap.hasRipple {
		t.Fatalf("expected active pointer & ripple, got %+v", snap)
	}
	canvas := solidFrame(400, 800, color.RGBA{A: 255})
	snap.draw(canvas, canvas.Bounds())
	if got := countNonBlackPixels(canvas, image.Rect(190, 290, 240, 340)); got < 40 {
		t.Fatalf("expected AI pointer pixels near (200,300), got %d", got)
	}

	// 2. 进入驻留态后透明度收敛到 0.52；12s 空闲 + 淡出后自动消失。
	parked := ov.snapshot(t0.Add(2 * time.Second))
	if !parked.visible || parked.ptrAlpha < 0.50 || parked.ptrAlpha > 0.54 {
		t.Fatalf("expected parked alpha ~0.52, got %+v", parked)
	}
	expired := ov.snapshot(t0.Add(20 * time.Second))
	if expired.visible || expired.hasPointer {
		t.Fatalf("expected AI pointer to auto-clear after idle timeout, got %+v", expired)
	}

	// 3. 本地触控反馈开启时渲染触点圆环与拖曳轨迹，关闭时立即清空。
	ov.setTouch(TouchOverlay{PointerID: 1, Action: "down", X: 100, Y: 200, Width: 400, Height: 800, Enabled: true}, t0)
	ov.setTouch(TouchOverlay{PointerID: 1, Action: "move", X: 140, Y: 260, Width: 400, Height: 800, Enabled: true}, t0.Add(40*time.Millisecond))
	ov.setTouch(TouchOverlay{PointerID: 1, Action: "move", X: 180, Y: 320, Width: 400, Height: 800, Enabled: true}, t0.Add(80*time.Millisecond))
	ts := ov.snapshot(t0.Add(90 * time.Millisecond))
	if !ts.visible || len(ts.touches) != 1 || len(ts.touches[0].trail) == 0 {
		t.Fatalf("expected touch ring and drag trail, got %+v", ts)
	}
	tCanvas := solidFrame(400, 800, color.RGBA{A: 255})
	ts.draw(tCanvas, tCanvas.Bounds())
	if got := countNonBlackPixels(tCanvas, image.Rect(150, 290, 210, 350)); got < 40 {
		t.Fatalf("expected touch ring pixels near (180,320), got %d", got)
	}
	ov.setTouch(TouchOverlay{Enabled: false}, t0.Add(100*time.Millisecond))
	if off := ov.snapshot(t0.Add(110 * time.Millisecond)); off.visible {
		t.Fatalf("expected disabled touch feedback to hide overlay, got %+v", off)
	}
}

func TestRecordingWithStaticScreenOverlaysDoesNotMutateSource(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("AVAssetWriter recording test requires darwin")
	}
	m := New(t.Context(), nil)
	defer m.Close()

	src := solidFrame(160, 288, color.RGBA{R: 12, G: 12, B: 12, A: 255})
	origPix := append([]byte(nil), src.Pix...)
	m.Frame(src, 0)

	outPath := filepath.Join(t.TempDir(), "overlay-static.mp4")
	if err := m.StartRecording(outPath); err != nil {
		t.Fatal(err)
	}
	// 模拟静止画面（0 FPS）下 AI 滑动点击与用户触摸事件，验证合成线程安全且不篡改调用方原始帧。
	m.SetCursor(CursorOverlay{Kind: "tap", X1: 80, Y1: 140, Width: 160, Height: 288})
	time.Sleep(80 * time.Millisecond)
	m.SetTouch(TouchOverlay{PointerID: 1, Action: "down", X: 40, Y: 60, Width: 160, Height: 288, Enabled: true})
	time.Sleep(60 * time.Millisecond)
	m.SetTouch(TouchOverlay{PointerID: 1, Action: "up", X: 40, Y: 60, Width: 160, Height: 288, Enabled: true})
	time.Sleep(40 * time.Millisecond)

	if err := m.StopRecording(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(src.Pix, origPix) {
		t.Fatal("recording overlay mutated caller's source image pixels")
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) < 256 || !bytes.Contains(data[:min(64, len(data))], []byte("mp4")) {
		t.Fatalf("unexpected recorded mp4 output (len=%d)", len(data))
	}
}
