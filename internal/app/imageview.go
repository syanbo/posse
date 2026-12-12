package app

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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
}

const (
	imageMaxPixels = 24 << 20 // 再大的图等比缩到这么多像素：一张图最多占 96 MB
	imagePad       = 16       // 适应窗口时四周留的空
	checkerTile    = 8
	zoomMin        = 0.02
	zoomMax        = 16
)

// imageScale 是位图一个像素画成多少 DIP；k 是原图像素和位图像素之比（太大的图解码时缩过）。
func (d *fileDoc) imageScale(z float32) float32 {
	bw, _ := d.img.Size()
	k := float32(d.imgInfo.w) / float32(bw)
	return z * k / max(d.iv.dpr, 1)
}

// fitZoom 是适应窗口的缩放：整张图放得下，比窗口小的图不放大。
func (d *fileDoc) fitZoom() float32 {
	bw, bh := d.img.Size()
	v := &d.iv
	if v.vw <= 0 || v.vh <= 0 {
		return 1
	}
	s1 := d.imageScale(1)
	s := min((v.vw-2*imagePad)/float32(bw), (v.vh-2*imagePad)/float32(bh))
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
	bw, bh := d.img.Size()
	old := d.imageScale(d.curZoom())
	if v.zoom == 0 {
		v.cx, v.cy = float32(bw)/2, float32(bh)/2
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
	bw, bh := d.img.Size()
	s := d.imageScale(d.curZoom())
	clamp := func(c, size, view float32) float32 {
		if size*s <= view {
			return size / 2
		}
		half := view / 2 / s
		return min(max(c, half), size-half)
	}
	v.cx = clamp(v.cx, float32(bw), v.vw)
	v.cy = clamp(v.cy, float32(bh), v.vh)
}

// pannable 报告图比视口大、可以拖动。
func (d *fileDoc) pannable() bool {
	bw, bh := d.img.Size()
	s := d.imageScale(d.curZoom())
	return float32(bw)*s > d.iv.vw+0.5 || float32(bh)*s > d.iv.vh+0.5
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
	c := ui.Current()
	v := &d.iv
	if v.vw == 0 {
		// 第一帧还不知道视口多大，顶栏的缩放比例要等画过一次再算
		// TODO(mygo 1.0): c.AnimationFrame is gone: an animated value (ui.NewAnimated, ui.Spring) or ui.OnFrame asks for frames while it moves; in a Draw, p.RepaintNext()
		c.AnimationFrame()
	}
	box := ui.Box().Key("img:"+d.path).Style(style.Grow(1), style.Overflow(style.ClipY))
	switch {
	case v.drag:
		// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
		box.Cursor(style.CursorGrabbing)
	case d.pannable():
		// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
		box.Cursor(style.CursorGrab)
	default:
		// TODO(mygo 1.0): .Cursor is an attribute now: put s.Cursor(…) in the element's Style, given a signal or a function of the state
		box.Cursor(style.CursorDefault)
	}
	// TODO(mygo 1.0): HandleInput is gone: use OnPointer, OnPointerMove, OnKey, OnScroll and OnTouch
	box.HandleInput(func(ev ui.InputEvent) bool {
		// TODO(mygo 1.0): this ui.InputKind is gone: use OnPointer (ui.PointerEvent), OnPointerMove, OnKey (ui.KeyEvent), OnScroll, OnPinch and OnTouch
		switch ev.Kind {
		case ui.InputScroll:
			if ev.Mods&ui.Cmd != 0 {
				// 触控板一次滑动来很多小步，鼠标滚轮一格 40：按滑过的距离连续缩放
				d.setZoom(d.curZoom()*float32(math.Exp(float64(-ev.DY)*0.005)), ev.X, ev.Y)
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
			return true
		case ui.InputPointerDown:
			if ev.Button != 0 {
				return false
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
				return true
			}
			if d.pannable() {
				if v.zoom == 0 {
					d.setZoom(d.curZoom(), v.vw/2, v.vh/2)
				}
				v.drag, v.lastX, v.lastY = true, ev.X, ev.Y
			}
			return true
		case ui.InputPointerMove:
			if !v.drag {
				return false
			}
			s := d.imageScale(d.curZoom())
			v.cx -= (ev.X - v.lastX) / s
			v.cy -= (ev.Y - v.lastY) / s
			v.lastX, v.lastY = ev.X, ev.Y
			d.clampImage()
			return true
		case ui.InputPointerUp:
			if !v.drag {
				return false
			}
			v.drag = false
			return true
		}
		return false
	})
	checker := d.imgInfo.alpha && !a.state.ImageCheckerOff
	dark := c.Theme().Dark
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		animate(p, d.anim)
		resized := r.W != v.vw || r.H != v.vh
		v.vw, v.vh, v.dpr = r.W, r.H, p.Scale()
		if resized && v.zoom != 0 {
			d.clampImage()
		}
		bw, bh := d.img.Size()
		s := d.imageScale(d.curZoom())
		cx, cy := float32(bw)/2, float32(bh)/2
		if v.zoom != 0 {
			cx, cy = v.cx, v.cy
		}
		dst := ui.Rect{X: r.X + r.W/2 - cx*s, Y: r.Y + r.H/2 - cy*s, W: float32(bw) * s, H: float32(bh) * s}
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
			p.ImageRegion(d.img, ui.Rect{}, dst, ui.ImageOptions{})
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
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if an := d.anim; an != nil {
		ui.Text(L().ImagesFrames(len(an.delays), fmt.Sprintf("%.1f", an.duration().Seconds()))).
			Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.NoShrink(true))
		ic, label := iconPause, L().ImagesPause()
		if !an.playing() {
			ic, label = iconPlay, L().ImagesPlay()
		}
		pressable(iconButtonSized(ic, label, compactBox(), smallIcon())).OnClick(func() {
			an.toggle()
		})
	}
	if info.alpha {
		on := !a.state.ImageCheckerOff
		if toggleIconButton("img-checker", iconChecker, L().ImagesChecker(), on) {
			a.state.ImageCheckerOff = on
			a.saveState()
		}
	}
	a.zoomMenuButton(d)
}

// zoomMenuButton 是图片与视频共用的缩放比例下拉按钮。
func (a *app) zoomMenuButton(d *fileDoc) {
	z := ui.Box().Key("img-zoom").Style(style.Height(sz(22)), style.MinWidth(48), style.Padding(0, 8), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		Role(ui.RoleButton).Label(L().ImagesZoom()).Tooltip(L().ImagesZoomTip(a.keyText("zoomIn"), a.keyText("zoomOut")))
	bg := style.Transparent
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	if z.Hovered() {
		bg = style.Palette.SurfaceHover
	}
	// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
	z.Background(z.AnimateColor("bg", bg, hover))
	z.Children(func() {
		ui.Textf("%d%%", int(math.Round(float64(d.curZoom()*100)))).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.FontFeatures("tnum"))
	})
	menuButton(z, func(m *popMenu) {
		if m.Item(L().ImagesZoomToFit()).Keys(a.keyText("zoomReset")).Checked(d.iv.zoom == 0).Chosen() {
			d.setZoom(0, 0, 0)
		}
		for _, p := range []float32{1, 2} {
			if m.Item(fmt.Sprintf("%d%%", int(p*100))).Checked(d.iv.zoom == p).Chosen() {
				d.setZoom(p, d.iv.vw/2, d.iv.vh/2)
			}
		}
		m.Separator()
		if m.Item(L().ImagesZoomIn()).Keys(a.keyText("zoomIn")).Chosen() {
			d.zoomStep(true)
		}
		if m.Item(L().ImagesZoomOut()).Keys(a.keyText("zoomOut")).Chosen() {
			d.zoomStep(false)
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
	if d := v.cur; d != nil && (d.kind == docImage || d.kind == docVideo) && d.diff == nil && d.comp == nil {
		return d
	}
	return nil
}
