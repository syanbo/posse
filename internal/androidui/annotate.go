package androidui

import (
	"image"
	"image/color"
	"image/draw"
)

const maxAnnotatedNodes = 60

// AnnotateFrame 在截图副本上叠画可交互节点的半透明边界与 [eN] 标号，供视觉模型直接引用短编号。
func AnnotateFrame(src image.Image, obs *Observation) *image.RGBA {
	bounds := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, bounds.Dx(), bounds.Dy()))
	draw.Draw(dst, dst.Bounds(), src, bounds.Min, draw.Src)
	if obs == nil || obs.Width <= 0 || obs.Height <= 0 {
		return dst
	}
	fw, fh := dst.Bounds().Dx(), dst.Bounds().Dy()
	if fw <= 0 || fh <= 0 {
		return dst
	}
	// 方向不一致时不画错位框，直接返回原图。
	if obs.Width != obs.Height && fw != fh && (obs.Width > obs.Height) != (fw > fh) {
		return dst
	}

	sx := float64(fw) / float64(obs.Width)
	sy := float64(fh) / float64(obs.Height)
	borderCol := color.RGBA{R: 255, G: 107, B: 53, A: 225}
	pillBg := color.RGBA{R: 22, G: 22, B: 26, A: 220}
	textCol := color.RGBA{R: 255, G: 255, B: 255, A: 255}

	drawn := 0
	for _, n := range obs.Nodes {
		if drawn >= maxAnnotatedNodes {
			break
		}
		if n.Ref == "" || !shouldAnnotate(n) {
			continue
		}
		r := image.Rect(
			int(float64(n.Bounds.Left)*sx),
			int(float64(n.Bounds.Top)*sy),
			int(float64(n.Bounds.Right)*sx),
			int(float64(n.Bounds.Bottom)*sy),
		).Intersect(dst.Bounds())
		if r.Dx() < 6 || r.Dy() < 6 {
			continue
		}
		drawOutline(dst, r, 2, borderCol)
		drawBadge(dst, r.Min.X, r.Min.Y, n.Ref, pillBg, borderCol, textCol)
		drawn++
	}
	return dst
}

func shouldAnnotate(n Node) bool {
	return n.HasTrait("clickable") || n.HasTrait("editable") || n.HasTrait("checkable") || n.HasTrait("longClickable")
}

func drawOutline(img *image.RGBA, r image.Rectangle, thick int, c color.RGBA) {
	blendRect(img, image.Rect(r.Min.X, r.Min.Y, r.Max.X, r.Min.Y+thick), c)
	blendRect(img, image.Rect(r.Min.X, r.Max.Y-thick, r.Max.X, r.Max.Y), c)
	blendRect(img, image.Rect(r.Min.X, r.Min.Y+thick, r.Min.X+thick, r.Max.Y-thick), c)
	blendRect(img, image.Rect(r.Max.X-thick, r.Min.Y+thick, r.Max.X, r.Max.Y-thick), c)
}

func drawBadge(img *image.RGBA, x, y int, label string, bg, border, fg color.RGBA) {
	const (
		glyphW = 5
		glyphH = 7
		scale  = 2
		gap    = 2
		padX   = 4
		padY   = 3
	)
	charW := glyphW * scale
	textW := len(label)*charW + max(0, len(label)-1)*gap
	pillW := textW + padX*2
	pillH := glyphH*scale + padY*2

	b := img.Bounds()
	px := max(b.Min.X, min(x, b.Max.X-pillW))
	py := max(b.Min.Y, min(y, b.Max.Y-pillH))
	rect := image.Rect(px, py, px+pillW, py+pillH)
	blendRect(img, rect, bg)
	drawOutline(img, rect, 1, border)

	cx := px + padX
	cy := py + padY
	for i := 0; i < len(label); i++ {
		if g, ok := tinyGlyphs[label[i]]; ok {
			for row := 0; row < glyphH; row++ {
				bits := g[row]
				for col := 0; col < glyphW; col++ {
					if bits&(1<<(glyphW-1-col)) != 0 {
						blendRect(img, image.Rect(cx+col*scale, cy+row*scale, cx+(col+1)*scale, cy+(row+1)*scale), fg)
					}
				}
			}
		}
		cx += charW + gap
	}
}

func blendRect(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	r = r.Intersect(img.Bounds())
	if r.Empty() {
		return
	}
	src := &image.Uniform{C: c}
	draw.Draw(img, r, src, image.Point{}, draw.Over)
}

// 内置 5x7 点阵字形（仅含 e 与 0-9），免外部字体依赖且跨平台一致。
var tinyGlyphs = map[byte][7]uint8{
	'e': {0b00000, 0b01110, 0b10001, 0b11111, 0b10000, 0b10001, 0b01110},
	'0': {0b01110, 0b10001, 0b10011, 0b10101, 0b11001, 0b10001, 0b01110},
	'1': {0b00100, 0b01100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110},
	'2': {0b01110, 0b10001, 0b00001, 0b00110, 0b01000, 0b10000, 0b11111},
	'3': {0b11110, 0b00001, 0b00001, 0b01110, 0b00001, 0b00001, 0b11110},
	'4': {0b00010, 0b00110, 0b01010, 0b10010, 0b11111, 0b00010, 0b00010},
	'5': {0b11111, 0b10000, 0b11110, 0b00001, 0b00001, 0b10001, 0b01110},
	'6': {0b01110, 0b10000, 0b11110, 0b10001, 0b10001, 0b10001, 0b01110},
	'7': {0b11111, 0b00001, 0b00010, 0b00100, 0b01000, 0b01000, 0b01000},
	'8': {0b01110, 0b10001, 0b10001, 0b01110, 0b10001, 0b10001, 0b01110},
	'9': {0b01110, 0b10001, 0b10001, 0b01111, 0b00001, 0b00001, 0b01110},
}
