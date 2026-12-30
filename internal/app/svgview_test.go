package app

import (
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestSVGPreviewZoomCheckerAndSourceToggle(t *testing.T) {
	a := previewApp(t)
	root := t.TempDir()
	a.workspaces[0].Path = root
	svgPath := filepath.Join(root, "logo.svg")
	initialSVG := `<svg xmlns="http://www.w3.org/2000/svg" width="120" height="80" viewBox="0 0 120 80"><circle cx="40" cy="40" r="24" fill="#e76f51"/><path d="M72 24h24v32H72z" fill="currentColor"/></svg>`
	if err := os.WriteFile(svgPath, []byte(initialSVG), 0o644); err != nil {
		t.Fatal(err)
	}

	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	w := &a.workspaces[0]
	a.openFile(w, svgPath, 0, [2]int{})
	v := a.files[w.ID]
	until(t, tt, "svg loaded", func() bool {
		return v != nil && v.cur != nil && v.cur.kind == docText && v.cur.svgPreview()
	})
	settle(tt)

	d := v.cur
	if !tt.HasText("120 × 80  SVG") {
		t.Fatalf("svg bar missing dimensions: %v", tt.Texts())
	}
	if a.frontImage(w) != d {
		t.Fatal("frontImage should recognize active SVG preview for zoom shortcuts")
	}
	if d.iv.svgRaster == nil {
		t.Fatal("svg preview should rasterize into cached bitmap")
	}
	cached := d.iv.svgRaster
	tt.Frame()
	if d.iv.svgRaster != cached {
		t.Fatal("unchanged svg frame should reuse cached bitmap")
	}

	// 缩放与棋盘格开关行为与图片查看保持一致。
	beforeZoom := d.curZoom()
	d.zoomStep(true)
	tt.Frame()
	if d.curZoom() <= beforeZoom {
		t.Fatalf("zoomStep(true) did not increase zoom: before=%v after=%v", beforeZoom, d.curZoom())
	}
	d.setZoom(0, 0, 0)
	tt.Frame()
	if d.iv.zoom != 0 {
		t.Fatalf("setZoom(0) should reset to fit, got %v", d.iv.zoom)
	}
	if err := tt.Click("透明处显示棋盘格"); err != nil {
		t.Fatalf("toggle checker: %v", err)
	}
	tt.Frame()
	if !a.state.ImageCheckerOff {
		t.Fatal("checker toggle should update ImageCheckerOff")
	}

	// 切到源码修改尺寸，再切回预览应按新版本重新解析。
	if err := tt.Click("查看源码"); err != nil {
		t.Fatalf("switch to source: %v", err)
	}
	settle(tt)
	if d.svgPreview() {
		t.Fatal("clicking View Source should leave SVG preview")
	}
	if a.frontImage(w) != nil {
		t.Fatal("frontImage should be nil in SVG source mode")
	}
	updatedSVG := strings.Replace(initialSVG, `width="120" height="80"`, `width="240" height="160"`, 1)
	d.ed.Buffer.Reset(updatedSVG)
	if err := tt.Click("预览"); err != nil {
		t.Fatalf("switch back to preview: %v", err)
	}
	settle(tt)
	if !d.svgPreview() {
		t.Fatal("clicking Preview should re-enter SVG preview")
	}
	if !tt.HasText("240 × 160  SVG") {
		t.Fatalf("svg bar did not refresh updated size: %v", tt.Texts())
	}
}

func TestSVGPreviewErrorsUnsupportedAndRasterCap(t *testing.T) {
	a := previewApp(t)
	root := t.TempDir()
	a.workspaces[0].Path = root
	w := &a.workspaces[0]

	badPath := filepath.Join(root, "bad.svg")
	if err := os.WriteFile(badPath, []byte(`<svg><unclosed`), 0o644); err != nil {
		t.Fatal(err)
	}
	noSizePath := filepath.Join(root, "nosize.svg")
	if err := os.WriteFile(noSizePath, []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="0" height="0"><circle cx="10" cy="10" r="5"/></svg>`), 0o644); err != nil {
		t.Fatal(err)
	}
	filterPath := filepath.Join(root, "filter.svg")
	filterSVG := `<svg xmlns="http://www.w3.org/2000/svg" width="80" height="80"><defs><filter id="f"><feGaussianBlur stdDeviation="2"/></filter></defs><rect width="80" height="80" fill="#3370ff" filter="url(#f)"/></svg>`
	if err := os.WriteFile(filterPath, []byte(filterSVG), 0o644); err != nil {
		t.Fatal(err)
	}

	tt := newTester(a.build, 1200, 760)
	tt.Frame()

	// 1. 非法 XML：给出错误提示并可切到源码。
	a.openFile(w, badPath, 0, [2]int{})
	v := a.files[w.ID]
	until(t, tt, "bad svg", func() bool { return v != nil && v.cur != nil && v.cur.kind == docText && v.cur.path == badPath })
	settle(tt)
	if !tt.HasText("无法渲染这个 SVG") {
		t.Fatalf("bad svg should show parse error: %v", tt.Texts())
	}
	if err := tt.Click("查看源码"); err != nil {
		t.Fatalf("bad svg view source: %v", err)
	}
	settle(tt)
	if v.cur.svgPreview() {
		t.Fatal("bad svg should switch to source mode")
	}

	// 2. 缺少尺寸：给出无尺寸提示。
	a.openFile(w, noSizePath, 0, [2]int{})
	until(t, tt, "nosize svg", func() bool { return v.cur != nil && v.cur.kind == docText && v.cur.path == noSizePath })
	settle(tt)
	if !tt.HasText("这个 SVG 没有声明尺寸或 viewBox") {
		t.Fatalf("nosize svg should show no-size hint: %v", tt.Texts())
	}

	// 3. 含未支持特性（filter）：显示轻量提示条且仍渲染其余图形。
	a.openFile(w, filterPath, 0, [2]int{})
	until(t, tt, "filter svg", func() bool { return v.cur != nil && v.cur.kind == docText && v.cur.path == filterPath })
	settle(tt)
	if !tt.HasText("预览暂不支持部分 SVG 特性") {
		t.Fatalf("filter svg should show unsupported feature banner: %v", tt.Texts())
	}
	if v.cur.iv.svgRaster == nil {
		t.Fatal("filter svg should still render supported geometry")
	}

	// 4. 高倍放大栅格像素上限保护。
	svgPic, err := ui.ParseSVG([]byte(filterSVG))
	if err != nil {
		t.Fatal(err)
	}
	var iv imageView
	bm := iv.svgBitmap(svgPic, 8000, 4000, 2, false, color.NRGBA{A: 255})
	if bm == nil {
		t.Fatal("capped svgBitmap returned nil")
	}
	bw, bh := bm.Size()
	if bw != svgMaxRasterSide || bh != svgMaxRasterSide/2 {
		t.Fatalf("svgBitmap size = %dx%d, want %dx%d", bw, bh, svgMaxRasterSide, svgMaxRasterSide/2)
	}
}

func TestSVGHoverPreviewAndLinkCard(t *testing.T) {
	a := previewApp(t)
	root := t.TempDir()
	a.workspaces[0].Path = root
	svgPath := filepath.Join(root, "badge.svg")
	raw := `<svg xmlns="http://www.w3.org/2000/svg" width="160" height="90"><rect width="160" height="90" rx="12" fill="#e76f51"/></svg>`
	if err := os.WriteFile(svgPath, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(root, "broken.svg")
	if err := os.WriteFile(badPath, []byte(`<svg><broken`), 0o644); err != nil {
		t.Fatal(err)
	}

	tv := &termView{id: "t1", dir: root}
	tt := newTester(func() {
		a.bindWindowCtx(ui.Current())
		a.sigs.track()
		area := ui.Box().Key("term-area").Style(style.Width(style.Fill), style.Height(style.Fill))
		area.Children(func() {
			ui.DynamicOn(a.sigs.hoverPreviewSig().Get, func(uint64) {
				a.hoverPreviewView(area, tv.id)
			})
			a.linkCardView(area, tv.id)
		})
	}, 900, 600)
	tt.Frame()
	tt.MoveTo(ui.Point{X: 120, Y: 120})

	// 1. 悬停合法 SVG 路径：后台解析并显示悬浮预览与尺寸元信息。
	a.onHoverLink(tv, svgPath)
	until(t, tt, "svg hover preview", func() bool {
		return a.previews[svgPath] != nil && a.hoverInfo[svgPath].format == "svg"
	})
	settle(tt)
	if !tt.HasText("160 × 90  SVG") {
		t.Fatalf("hover preview missing SVG metadata: %v", tt.Texts())
	}

	// 2. 悬停非法 SVG 路径：静默失败且清理 loading 标记，不残留报错。
	a.onHoverLink(tv, badPath)
	until(t, tt, "bad svg hover settled", func() bool {
		return !a.previewLoading[badPath]
	})
	if a.previews[badPath] != nil {
		t.Fatal("broken svg should not be cached in previews")
	}

	// 3. 终端链接卡片同样为 SVG 加载顶部预览图。
	card := a.newLinkCard(svgPath, 0)
	card.ws, card.term = &a.workspaces[0], tv.id
	a.showLinkCard(card)
	until(t, tt, "svg link card preview", func() bool {
		return a.linkCard == card && card.preview != nil
	})
	iw, ih := ui.ImageSize(card.preview)
	if iw != 160 || ih != 90 {
		t.Fatalf("link card svg preview size = %vx%v, want 160x90", iw, ih)
	}
}
