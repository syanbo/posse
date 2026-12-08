package app

import (
	"bytes"
	"image"
	"image/png"
	"testing"
)

func TestImagePreviewWidthBalancedWideAndTall(t *testing.T) {
	// 1440×860 视口下，1920×1080 按 2 倍图折算为 960×540，高图按高适配
	wideW := imagePreviewWidth(1920, 1080, 1920, 1440, 860, hoverPreviewMeta)
	if wideW < 959 || wideW > 960.5 {
		t.Fatalf("wide image preview width = %.1f, want 960", wideW)
	}
	tallW := imagePreviewWidth(1000, 1800, 1000, 1440, 860, hoverPreviewMeta)
	tallH := tallW * 1800 / 1000
	if tallH > 860-32-hoverPreviewMeta+0.5 {
		t.Fatalf("tall image preview height %.1f overflows available height", tallH)
	}
	if tallW > 500.5 {
		t.Fatalf("tall image preview width = %.1f, should not exceed 500 (origW/2)", tallW)
	}
	// 按 2 倍图折算：750×200 预览宽度不超过 375pt，小图 200×200 不超过 100pt，不强行放大
	bannerW := imagePreviewWidth(750, 200, 750, 1440, 860, hoverPreviewMeta)
	if bannerW < 374.5 || bannerW > 375.5 {
		t.Fatalf("750x200 image preview width = %.1f, want 375", bannerW)
	}
	smallW := imagePreviewWidth(200, 200, 200, 1440, 860, hoverPreviewMeta)
	if smallW < 99.5 || smallW > 100.5 {
		t.Fatalf("200x200 image preview width = %.1f, want 100", smallW)
	}
	// 无原图信息（如视频）时按解码宽度的一半兜底
	videoW := imagePreviewWidth(750, 420, 0, 1440, 860, 0)
	if videoW < 374.5 || videoW > 375.5 {
		t.Fatalf("750x420 video preview width = %.1f, want 375", videoW)
	}
	// 窄窗下不超出左侧可用宽度；空间不足 80pt 时隐藏预览返回 0
	narrowW := imagePreviewWidth(1920, 1080, 1920, 900, 700, hoverPreviewMeta)
	maxAvail := float32(900 - 8 - (8 + panelWidth + 8) - 16)
	if narrowW > maxAvail+0.5 || narrowW <= 0 {
		t.Fatalf("narrow window width %.1f out of range (0, %.1f]", narrowW, maxAvail)
	}
	if tiny := imagePreviewWidth(1920, 1080, 1920, 360, 700, hoverPreviewMeta); tiny != 0 {
		t.Fatalf("too-narrow content area should hide preview (0), got %.1f", tiny)
	}
}

func TestImageBytesInfo(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 320, 180))); err != nil {
		t.Fatal(err)
	}
	info := imageBytesInfo(buf.Bytes())
	if info.w != 320 || info.h != 180 || info.format != "png" || info.bytes != int64(buf.Len()) {
		t.Fatalf("unexpected imageBytesInfo: %+v", info)
	}
	if got := imageMetaText(info); got == "" {
		t.Fatalf("expected non-empty imageMetaText")
	}
}
