package app

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
)

// imageInfo 是文件标签里图片的原始信息，顶栏显示。
type imageInfo struct {
	w, h   int
	format string
	bytes  int64
	alpha  bool // 有透明像素：铺棋盘格才看得出
}

// imageMetaText 是图片的原图像素、格式和文件大小，文件标签顶栏和终端悬停预览共用。
func imageMetaText(info imageInfo) string {
	s := fmt.Sprintf("%d × %d", info.w, info.h)
	if info.format != "" {
		s += "  " + strings.ToUpper(info.format)
	}
	if info.bytes > 0 {
		s += "  " + byteSize(int(info.bytes))
	}
	return s
}

// imageView 是图片预览的缩放和位置。zoom 按原图算：1 是原图一个像素对屏幕一个物理像素，0 是适应窗口。
// cx、cy 是视口中心对着的位图像素，适应窗口时不用。vw、vh、dpr 记着上一次画的视口，输入按它换算。
type imageView struct {
	zoom         float32
	cx, cy       float32
	vw, vh, dpr  float32
	drag         bool
	lastX, lastY float32
	checkerW     int // checker 是按视口大小做的棋盘格位图，一格一个像素，拉伸成 checkerTile 见方的格子
	checkerH     int
	checkerDark  bool
	checker      *ui.Bitmap
	svgRaster    *ui.Bitmap // SVG 预览按当前目标物理尺寸和配色缓存的栅格位图
	svgDoc       *ui.SVG
	svgW, svgH   int
	svgDark      bool
	svgCurColor  color.NRGBA
}

const (
	imageMaxPixels   = 24 << 20 // 再大的图等比缩到这么多像素：一张图最多占 96 MB
	svgMaxRasterSide = 2048     // SVG 预览单边最大物理栅格像素，高倍放大时防内存暴涨和越过绘制上限
	imagePad         = 16       // 适应窗口时四周留的空
	checkerTile      = 8
	zoomMin          = 0.02
	zoomMax          = 16
)

// ensureSVG 按编辑器缓冲区版本号懒解析 SVG 源码，避免每帧重复解析 XML。
// 灯箱等无编辑器缓冲区的场景在构造 fileDoc 时已预先解析并置 svgParsed=true，此处直接复用结果。
func (d *fileDoc) ensureSVG() (pic *ui.SVG, errMsg string, unsup []string) {
	if d == nil {
		return nil, "", nil
	}
	if d.ed.Buffer == nil {
		if d.svgParsed {
			return d.svgPic, d.svgErr, d.svgUnsup
		}
		return nil, "", nil
	}
	ver := d.ed.Buffer.Version()
	if d.svgParsed && d.svgVer == ver {
		return d.svgPic, d.svgErr, d.svgUnsup
	}
	raw := []byte(d.ed.Buffer.String())
	d.svgVer, d.svgParsed, d.svgBytes = ver, true, int64(len(raw))
	s, err := ui.ParseSVG(raw)
	if err != nil {
		d.svgPic, d.svgErr, d.svgUnsup = nil, errtext.Text(err), nil
		return nil, d.svgErr, nil
	}
	w, h := s.Size()
	if w <= 0 || h <= 0 {
		d.svgPic, d.svgErr, d.svgUnsup = nil, "", nil
		return nil, "", nil
	}
	d.svgPic, d.svgErr, d.svgUnsup = s, "", s.Unsupported()
	return d.svgPic, "", d.svgUnsup
}

// svgBitmap 将矢量 SVG 按目标物理像素与明暗主题栅格化并缓存，拖拽平移时直接复用位图。
func (v *imageView) svgBitmap(s *ui.SVG, dstW, dstH, dpr float32, dark bool, cur color.NRGBA) *ui.Bitmap {
	if s == nil || dstW <= 0 || dstH <= 0 {
		return nil
	}
	scale := max(dpr, 1)
	pw := max(int(math.Round(float64(dstW*scale))), 1)
	ph := max(int(math.Round(float64(dstH*scale))), 1)
	if m := max(pw, ph); m > svgMaxRasterSide {
		ratio := float64(svgMaxRasterSide) / float64(m)
		pw = max(int(math.Round(float64(pw)*ratio)), 1)
		ph = max(int(math.Round(float64(ph)*ratio)), 1)
	}
	if v.svgRaster != nil && v.svgDoc == s && v.svgW == pw && v.svgH == ph && v.svgDark == dark && v.svgCurColor == cur {
		return v.svgRaster
	}
	img := s.WithDark(dark).Image(pw, ph, cur)
	v.svgRaster = ui.NewBitmap(img)
	v.svgDoc, v.svgW, v.svgH, v.svgDark, v.svgCurColor = s, pw, ph, dark, cur
	return v.svgRaster
}

// mediaBasis 返回缩放计算使用的基准宽高与 100% 时的像素/DIP 系数。
// 位图按实际像素与原图比例换算；SVG 直接以自身逻辑尺寸作为 100% 基准。
func (d *fileDoc) mediaBasis() (w, h, scale1 float32) {
	if d.svgPreview() {
		if s, _, _ := d.ensureSVG(); s != nil {
			sw, sh := s.Size()
			if sw > 0 && sh > 0 {
				return sw, sh, 1
			}
		}
		return 0, 0, 1
	}
	if d.img == nil {
		return 0, 0, 1
	}
	bw, bh := d.img.Size()
	if bw <= 0 || bh <= 0 {
		return 0, 0, 1
	}
	k := float32(d.imgInfo.w) / float32(bw)
	if k <= 0 {
		k = 1
	}
	return float32(bw), float32(bh), k / max(d.iv.dpr, 1)
}

// imageScale 是基准坐标 1 单位画成多少 DIP。
func (d *fileDoc) imageScale(z float32) float32 {
	_, _, s1 := d.mediaBasis()
	return z * s1
}

// fitZoom 是适应窗口的缩放：整张图放得下，比窗口小的图不放大。
func (d *fileDoc) fitZoom() float32 {
	bw, bh, s1 := d.mediaBasis()
	v := &d.iv
	if bw <= 0 || bh <= 0 || v.vw <= 0 || v.vh <= 0 {
		return 1
	}
	s := min((v.vw-2*imagePad)/bw, (v.vh-2*imagePad)/bh)
	return max(min(s/s1, 1), zoomMin)
}

// curZoom 是现在实际的缩放。
func (d *fileDoc) curZoom() float32 {
	if d.iv.zoom == 0 {
		return d.fitZoom()
	}
	return d.iv.zoom
}

// setZoom 改缩放，视口里 (mx, my) 处的那一点留在原处；z 为 0 回到适应窗口。
func (d *fileDoc) setZoom(z, mx, my float32) {
	v := &d.iv
	if z == 0 {
		v.zoom = 0
		return
	}
	bw, bh, _ := d.mediaBasis()
	if bw <= 0 || bh <= 0 {
		return
	}
	old := d.imageScale(d.curZoom())
	if v.zoom == 0 {
		v.cx, v.cy = bw/2, bh/2
	}
	ix := v.cx + (mx-v.vw/2)/old
	iy := v.cy + (my-v.vh/2)/old
	v.zoom = min(max(z, zoomMin), zoomMax)
	s := d.imageScale(v.zoom)
	v.cx, v.cy = ix-(mx-v.vw/2)/s, iy-(my-v.vh/2)/s
	d.clampImage()
}

// clampImage 让图不被拖出视口：比视口小的方向居中，大的方向边缘不进到视口里面。
func (d *fileDoc) clampImage() {
	v := &d.iv
	bw, bh, _ := d.mediaBasis()
	if bw <= 0 || bh <= 0 {
		return
	}
	s := d.imageScale(d.curZoom())
	clamp := func(c, size, view float32) float32 {
		if size*s <= view {
			return size / 2
		}
		half := view / 2 / s
		return min(max(c, half), size-half)
	}
	v.cx = clamp(v.cx, bw, v.vw)
	v.cy = clamp(v.cy, bh, v.vh)
}

// pannable 报告图比视口大、可以拖动。
func (d *fileDoc) pannable() bool {
	bw, bh, _ := d.mediaBasis()
	if bw <= 0 || bh <= 0 {
		return false
	}
	s := d.imageScale(d.curZoom())
	return bw*s > d.iv.vw+0.5 || bh*s > d.iv.vh+0.5
}

// zoomStep 是 ⌘= ⌘- 和菜单的放大缩小，以视口中心为准。
func (d *fileDoc) zoomStep(in bool) {
	f := float32(1.25)
	if !in {
		f = 1 / f
	}
	d.setZoom(d.curZoom()*f, d.iv.vw/2, d.iv.vh/2)
}

func (a *app) imageDocView(d *fileDoc) {
	a.mediaCanvasView(d, "img:"+d.path, d.imgInfo.alpha, func(p *ui.Painter, dst ui.Rect, _ bool) {
		animate(p, d.anim)
		p.ImageRegion(d.img, ui.Rect{}, dst, ui.ImageOptions{})
	})
}

// svgDocView 以与图片查看一致的缩放、平移与棋盘格体验渲染 SVG；解析失败时提示并支持一键切回源码。
func (a *app) svgDocView(v *filesView, d *fileDoc) {
	s, errMsg, unsup := d.ensureSVG()
	if s == nil {
		msg := L().FilesSVGNoSize()
		if errMsg != "" {
			msg = L().FilesSVGInvalid(errMsg)
		}
		ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Padding(16), style.Gap(12)).Children(func() {
			bodyText(msg, style.TextColor(style.Palette.TextMuted))
			pressable(textButton(L().FilesViewSource())).Key("svg-view-source").OnClick(func() {
				d.preview = false
				a.markDirty()
			})
		})
		return
	}
	cur := curTheme().Text
	curNRGBA := color.NRGBA{R: cur.R, G: cur.G, B: cur.B, A: cur.A}
	drawCanvas := func() {
		a.mediaCanvasView(d, "svg:"+d.path, true, func(p *ui.Painter, dst ui.Rect, dark bool) {
			if bm := d.iv.svgBitmap(s, dst.W, dst.H, p.Scale(), dark, curNRGBA); bm != nil {
				p.ImageRegion(bm, ui.Rect{}, dst, ui.ImageOptions{})
			}
		})
	}
	if len(unsup) == 0 {
		drawCanvas()
		return
	}
	_, pal := curPalette()
	ui.Column().Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		ui.Row().Style(style.NoShrink(true), style.Padding(6, 16), style.Background(pal.wash), style.BorderColor(pal.line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
			smallText(L().FilesSVGUnsupported(strings.Join(unsup, ", ")), style.Palette.TextMuted)
		})
		drawCanvas()
	})
}

func (a *app) mediaCanvasView(d *fileDoc, key string, alpha bool, draw func(p *ui.Painter, dst ui.Rect, dark bool)) {
	a.mediaCanvasViewWith(d, key, alpha, a.markDirty, draw)
}

func (a *app) mediaCanvasViewWith(d *fileDoc, key string, alpha bool, refresh func(), draw func(p *ui.Painter, dst ui.Rect, dark bool)) {
	c := ui.Current()
	if refresh == nil {
		refresh = a.markDirty
	}
	v := &d.iv
	box := ui.Box().Key(key).Style(style.Grow(1), style.Overflow(style.ClipY))
	switch {
	case v.drag:
		box.Style(style.Cursor(style.CursorGrabbing))
	case d.pannable():
		box.Style(style.Cursor(style.CursorGrab))
	default:
		box.Style(style.Cursor(style.CursorDefault))
	}
	box.OnScroll(func(ev ui.ScrollEvent) bool {
		if ev.Mods&ui.Cmd != 0 {
			// 触控板一次滑动来很多小步，鼠标滚轮一格 40：按滑过的距离连续缩放
			d.setZoom(d.curZoom()*float32(math.Exp(float64(-ev.DY)*0.005)), ev.X, ev.Y)
			refresh()
			return true
		}
		if !d.pannable() {
			return false
		}
		if v.zoom == 0 {
			d.setZoom(d.curZoom(), v.vw/2, v.vh/2)
		}
		s := d.imageScale(v.zoom)
		v.cx += ev.DX / s
		v.cy += ev.DY / s
		d.clampImage()
		box.Repaint()
		return true
	})
	box.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button != 0 {
				return
			}
			if ev.Clicks == 2 {
				fit := d.fitZoom()
				switch {
				case v.zoom == 0 && fit < 0.999:
					d.setZoom(1, ev.X, ev.Y)
				case v.zoom == 0:
					d.setZoom(2, ev.X, ev.Y)
				default:
					d.setZoom(0, 0, 0)
				}
				refresh()
				return
			}
			if d.pannable() {
				if v.zoom == 0 {
					d.setZoom(d.curZoom(), v.vw/2, v.vh/2)
				}
				v.drag, v.lastX, v.lastY = true, ev.X, ev.Y
				refresh()
			}
		case ui.PointerMove:
			if !v.drag {
				return
			}
			s := d.imageScale(d.curZoom())
			v.cx -= (ev.X - v.lastX) / s
			v.cy -= (ev.Y - v.lastY) / s
			v.lastX, v.lastY = ev.X, ev.Y
			d.clampImage()
			box.Repaint()
		case ui.PointerRelease, ui.PointerCancel:
			if !v.drag {
				return
			}
			v.drag = false
			refresh()
		}
	})
	checker := alpha && !a.state.ImageCheckerOff
	dark := c.Theme().Dark
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		wasZero := v.vw == 0
		resized := r.W != v.vw || r.H != v.vh
		v.vw, v.vh, v.dpr = r.W, r.H, p.Scale()
		if wasZero && r.W > 0 {
			// 第一帧拿到视口尺寸后刷新一次顶栏缩放比例
			c.Post(refresh)
		}
		if resized && v.zoom != 0 {
			d.clampImage()
		}
		bw, bh, _ := d.mediaBasis()
		if bw <= 0 || bh <= 0 {
			return
		}
		s := d.imageScale(d.curZoom())
		cx, cy := bw/2, bh/2
		if v.zoom != 0 {
			cx, cy = v.cx, v.cy
		}
		dst := ui.Rect{X: r.X + r.W/2 - cx*s, Y: r.Y + r.H/2 - cy*s, W: bw * s, H: bh * s}
		// Draw 画的东西不受元素的 ClipX、ClipY 约束，放大后要自己裁在视口里
		p.Clip(r, 0, func() {
			if checker {
				cols, rows := int(r.W/checkerTile)+1, int(r.H/checkerTile)+1
				if v.checker == nil || cols != v.checkerW || rows != v.checkerH || dark != v.checkerDark {
					v.checker = checkerBitmap(cols, rows, dark)
					v.checkerW, v.checkerH, v.checkerDark = cols, rows, dark
				}
				p.Clip(intersect(dst, r), 0, func() {
					p.ImageRegion(v.checker, ui.Rect{}, ui.Rect{X: r.X, Y: r.Y, W: float32(cols * checkerTile), H: float32(rows * checkerTile)}, ui.ImageOptions{})
				})
			}
			draw(p, dst, dark)
		})
	})
}

func intersect(a, b ui.Rect) ui.Rect {
	x0, y0 := max(a.X, b.X), max(a.Y, b.Y)
	x1, y1 := min(a.X+a.W, b.X+b.W), min(a.Y+a.H, b.Y+b.H)
	return ui.Rect{X: x0, Y: y0, W: max(x1-x0, 0), H: max(y1-y0, 0)}
}

// checkerBitmap 做 cols×rows 个像素的棋盘格，每个像素是一格，画的时候按像素块拉大。
func checkerBitmap(cols, rows int, dark bool) *ui.Bitmap {
	a, b := color.RGBA{0xFF, 0xFF, 0xFF, 0xFF}, color.RGBA{0xE4, 0xE4, 0xE2, 0xFF}
	if dark {
		a, b = color.RGBA{0x2E, 0x2E, 0x2B, 0xFF}, color.RGBA{0x3A, 0x3A, 0x37, 0xFF}
	}
	img := image.NewRGBA(image.Rect(0, 0, cols, rows))
	for y := range rows {
		for x := range cols {
			if (x+y)%2 == 0 {
				img.SetRGBA(x, y, a)
			} else {
				img.SetRGBA(x, y, b)
			}
		}
	}
	return ui.NewBitmap(img).Pixelated()
}

// checkerCache 是图片 diff 垫的棋盘格位图：一格一个像素，on 色和透明相间，格数、颜色变了才重做。
// 每格单独填充的话，动图每次换帧重画都要填几千个格子。
type checkerCache struct {
	cols, rows int
	on         style.Color
	bm         *ui.Bitmap
}

func (k *checkerCache) get(cols, rows int, on style.Color) *ui.Bitmap {
	if k.bm != nil && k.cols == cols && k.rows == rows && k.on == on {
		return k.bm
	}
	img := image.NewNRGBA(image.Rect(0, 0, cols, rows))
	for y := range rows {
		for x := range cols {
			if (x+y)%2 == 0 {
				img.SetNRGBA(x, y, color.NRGBA{on.R, on.G, on.B, on.A})
			}
		}
	}
	k.cols, k.rows, k.on, k.bm = cols, rows, on, ui.NewBitmap(img).Pixelated()
	return k.bm
}

// imageBar 是图片在文档顶栏右边的部分：尺寸、格式、大小，棋盘格开关，缩放比例（点开选适应窗口、100%、200%）。
func (a *app) imageBar(d *fileDoc) {
	info := d.imgInfo
	ui.Text(imageMetaText(info)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))
	if an := d.anim; an != nil {
		ui.Text(L().ImagesFrames(len(an.delays), fmt.Sprintf("%.1f", an.duration().Seconds()))).
			Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))
		ic, label := iconPause, L().ImagesPause()
		if !an.playing() {
			ic, label = iconPlay, L().ImagesPlay()
		}
		pressable(iconButtonSized(ic, label, compactBox(), smallIcon())).OnClick(func() {
			an.toggle()
			a.markDirty()
		})
	}
	if info.alpha {
		on := !a.state.ImageCheckerOff
		toggleIconBox("img-checker", iconChecker, L().ImagesChecker(), on, compactBox(), fsBody, rRow).OnClick(func() {
			a.state.ImageCheckerOff = on
			a.saveState()
			a.markDirty()
		})
	}
	a.zoomMenuButton(d)
}

// svgBar 是 SVG 预览在文档顶栏右边的部分，与图片查看对齐：尺寸、格式、大小、棋盘格开关和缩放比例。
func (a *app) svgBar(d *fileDoc) {
	s, _, _ := d.ensureSVG()
	if s == nil {
		return
	}
	sw, sh := s.Size()
	info := imageInfo{
		w:      int(math.Round(float64(sw))),
		h:      int(math.Round(float64(sh))),
		format: "svg",
		bytes:  d.svgBytes,
		alpha:  true,
	}
	ui.Text(imageMetaText(info)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))
	on := !a.state.ImageCheckerOff
	toggleIconBox("img-checker", iconChecker, L().ImagesChecker(), on, compactBox(), fsBody, rRow).OnClick(func() {
		a.state.ImageCheckerOff = on
		a.saveState()
		a.markDirty()
	})
	a.zoomMenuButton(d)
}

// zoomMenuButton 是图片与视频共用的缩放比例下拉按钮。
func (a *app) zoomMenuButton(d *fileDoc) {
	z := ui.Box().Key("img-zoom").Style(
		style.Height(sz(22)),
		style.MinWidth(48),
		style.Padding(0, 8),
		style.Radius(rSmall),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Cursor(style.CursorPointer),
		style.Background(style.Transparent),
		style.Hover(style.Background(style.Palette.SurfaceHover)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(L().ImagesZoom()).Tooltip(L().ImagesZoomTip(a.keyText("zoomIn"), a.keyText("zoomOut")))
	z.Children(func() {
		ui.Textf("%d%%", int(math.Round(float64(d.curZoom()*100)))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.FontFeatures("tnum"))
	})
	menuButton(z, func(m *popMenu) {
		if m.Item(L().ImagesZoomToFit()).Keys(a.keyText("zoomReset")).Checked(d.iv.zoom == 0).Chosen() {
			d.setZoom(0, 0, 0)
			a.markDirty()
		}
		for _, p := range []float32{1, 2} {
			if m.Item(fmt.Sprintf("%d%%", int(p*100))).Checked(d.iv.zoom == p).Chosen() {
				d.setZoom(p, d.iv.vw/2, d.iv.vh/2)
				a.markDirty()
			}
		}
		m.Separator()
		if m.Item(L().ImagesZoomIn()).Keys(a.keyText("zoomIn")).Chosen() {
			d.zoomStep(true)
			a.markDirty()
		}
		if m.Item(L().ImagesZoomOut()).Keys(a.keyText("zoomOut")).Chosen() {
			d.zoomStep(false)
			a.markDirty()
		}
	})
}

// frontImage 返回前台的图片或视频文档：工作区选中文件标签或临时预览板、当前文件是图片或视频且未被休眠预览覆盖；没有就是 nil。
func (a *app) frontImage(w *workspace) *fileDoc {
	if a.parkedPreviewFocused(w) {
		return nil
	}
	v := a.activeFilesView(w)
	if v == nil {
		return nil
	}
	if d := v.cur; d != nil && (d.kind == docImage || d.kind == docVideo || d.svgPreview()) && d.diff == nil && d.comp == nil {
		return d
	}
	return nil
}
