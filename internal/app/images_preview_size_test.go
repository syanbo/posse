package app

import (
	"bytes"
	"image"
	"image/png"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"posse/internal/media"
)

func TestImagePreviewWidthBalancedWideAndTall(t *testing.T) {
	// 1440×860 视口下，1920×1080 按 2 倍图折算为 960×540，高图按视口高度 80% 封顶
	wideW := imagePreviewWidth(1920, 1080, 1920, 1440, 860, hoverPreviewMeta)
	if wideW < 959 || wideW > 960.5 {
		t.Fatalf("wide image preview width = %.1f, want 960", wideW)
	}
	tallW := imagePreviewWidth(1000, 1800, 1000, 1440, 860, hoverPreviewMeta)
	tallH := tallW * 1800 / 1000
	wantTallCardH := float32(860) * hoverPreviewMaxHeightRatio
	if tallH+16+hoverPreviewMeta > wantTallCardH+0.5 || tallH+16+hoverPreviewMeta < wantTallCardH-1 {
		t.Fatalf("tall image preview card height %.1f, want ~%.1f (80%% of 860)", tallH+16+hoverPreviewMeta, wantTallCardH)
	}
	if tallW > 500.5 {
		t.Fatalf("tall image preview width = %.1f, should not exceed 500 (origW/2)", tallW)
	}
	// 4000×4000 方图在宽窗下不再被 960 截断，按视口高度 80% 渲染，超大屏下最高不超过 2000×2000pt
	sqW := imagePreviewWidth(4000, 4000, 4000, 2200, 1300, hoverPreviewMeta)
	wantSqH := float32(1300)*hoverPreviewMaxHeightRatio - 16 - hoverPreviewMeta
	if sqW < wantSqH-1 || sqW > wantSqH+0.5 {
		t.Fatalf("4000x4000 preview width in 2200x1300 = %.1f, want ~%.1f", sqW, wantSqH)
	}
	hugeW := imagePreviewWidth(4000, 4000, 6000, 3000, 2800, 0)
	if hugeW < hoverPreviewMaxDim-0.5 || hugeW > hoverPreviewMaxDim+0.5 {
		t.Fatalf("6000x6000 preview width in 3000x2800 = %.1f, want 2000", hugeW)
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

// 右侧图片面板悬停高图（如 922×2000 解码位图）时，预览图按等比高度渲染，底栏元信息完整留在视口内。
func TestImagePreviewViewRespectsFittedHeight(t *testing.T) {
	a := previewApp(t)
	bm := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 922, 2000)))
	a.images.hover = "k1"
	a.images.bigKey = "k1"
	a.images.big = bm
	a.images.bigInfo = imageInfo{w: 1179, h: 2556, format: "png", bytes: 420 * 1024}

	tt := newTester(func() {
		body := ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
		body.Children(func() {
			ui.DynamicOn(a.sigs.hoverPreviewSig().Get, func(uint64) {
				a.imagePreview(body)
			})
		})
	}, 1200, 800)
	tt.Frame()
	a.markHoverPreviewDirty()
	tt.Frame()

	meta := imageMetaText(a.images.bigInfo)
	r, ok := tt.Find(meta)
	if !ok {
		t.Fatalf("image panel preview missing meta text %q; texts=%v", meta, tt.Texts())
	}
	if r.Y <= 0 || r.Y+r.H > 800 {
		t.Fatalf("image panel preview meta overflowed viewport (raw bitmap height leaked): meta rect=%+v", r)
	}
}

// 右侧图片面板列表里的竖屏长图缩略图（如 512×1110 位图）必须按 thumbMaxH（240pt）封顶高度，不能沿用位图原始像素高度留出大片空白。
func TestImagesPanelThumbRespectsFittedHeight(t *testing.T) {
	a := previewApp(t)
	bm := ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 512, 1110)))
	cur := &terminalInfo{ID: "t1", Agent: "claude"}
	a.images.term = cur.ID
	a.images.poll.at = time.Now()
	a.images.found = true
	a.images.madeAll = 1
	a.images.made = []imageItem{{
		Item:  media.Item{Key: "k1", Label: "tall.png", Path: "/tmp/tall.png"},
		thumb: bm,
	}}

	tt := newTester(func() {
		ui.Box().Style(style.Width(panelWidth), style.Height(800)).Children(func() {
			a.imagesPanel(cur)
		})
	}, panelWidth, 800)
	tt.Frame()
	tt.Frame()

	r, ok := tt.Find("tall.png")
	if !ok {
		t.Fatalf("images panel missing label %q; texts=%v", "tall.png", tt.Texts())
	}
	// 头部 + 分段约 90pt，缩略图上限 240pt，文件名标签应在 400pt 以内；若漏传 Height 会被撑到 > 1100pt。
	if r.Y <= 0 || r.Y+r.H > 450 {
		t.Fatalf("images panel thumb height leaked raw bitmap height: label rect=%+v", r)
	}
}
