// Package diagram 用 mygo 画 internal/mermaid 排好的图：形状交给 mygo 的 SVG（大图切块），文字用窗口的字体排字。
package diagram

import (
	"bytes"
	"fmt"
	imgcolor "image/color"
	"math"
	"regexp"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/mermaid"
)

// Style 是图的配色和文字的字体。
type Style struct {
	Bg, Fg, Muted, Line, Surface, SurfaceAlt, Border, Accent, Danger s.Color
	// Sans 为空是窗口的字体；Mono 是标签里代码的字体。
	Sans, Mono                     string
	Weight, BoldWeight, MonoWeight int
}

func color(c s.Color) mermaid.Color { return mermaid.Color{R: c.R, G: c.G, B: c.B, A: c.A} }

func (st Style) colors() mermaid.Style {
	return mermaid.Style{
		Bg: color(st.Bg), Fg: color(st.Fg), Muted: color(st.Muted), Line: color(st.Line), Surface: color(st.Surface),
		SurfaceAlt: color(st.SurfaceAlt), Border: color(st.Border), Accent: color(st.Accent), Danger: color(st.Danger),
	}
}

// font 是样式位对应的字体。
func (st Style) font(size float32, style int) ui.Font {
	f := ui.Font{Family: st.Sans, Size: size, Weight: st.Weight}
	if style&mermaid.Bold != 0 {
		f.Weight = st.BoldWeight
	}
	f.Italic = style&mermaid.Italic != 0
	if style&mermaid.Mono != 0 {
		f.Family, f.Weight = st.Mono, st.MonoWeight
	}
	if style&(mermaid.Sub|mermaid.Sup) != 0 {
		f.Size *= mermaid.Smaller
	}
	return f
}

func fontAttr(f ui.Font) s.Attr {
	attrs := make([]s.Attr, 0, 4)
	if f.Family != "" {
		attrs = append(attrs, s.Font(f.Family))
	}
	if f.Size > 0 {
		attrs = append(attrs, s.FontSize(f.Size))
	}
	if f.Weight > 0 {
		attrs = append(attrs, s.FontWeight(s.Weight(f.Weight)))
	}
	if f.Italic {
		attrs = append(attrs, s.Italic(true))
	}
	return s.Of(attrs...)
}

func (st Style) measurer() mermaid.Measurer {
	return mermaid.Measurer{
		Key: fmt.Sprint(st.Sans, "|", st.Mono, "|", st.Weight, "|", st.BoldWeight, "|", st.MonoWeight),
		Width: func(text string, size float32, style int) float32 {
			return ui.ShapeText(text, fontAttr(st.font(size, style)), 0).Width
		},
	}
}

// Diagram 是画好的图：形状是 SVG，文字是一串标签。
type Diagram struct {
	// tiles 是切开的形状：mygo 画不了超过 4096 像素的 SVG。
	svg    *ui.SVG
	tiles  []tile
	w, h   float32
	labels []label
	// Err 是画不出来的原因，为空表示画好了。
	Err string
	// shaped 是按上次绘制的缩放排好的标签，只在界面线程上用；gen 是排的时候文本系统的代数，
	// 变了说明字体被整批释放过，这些排版不能再画。
	shaped []func(*ui.Painter, float32, float32, s.Color)
	scale  float32
	gen    uint64
	// tileRasters 仅在高倍放大导致单块 SVG 物理尺寸超过 mygo 4096 上限时按需缓存栅格位图。
	tileRasters []tileRaster
}

type tileRaster struct {
	bm   *ui.Bitmap
	w, h int
}

const maxHighZoomTileSide = 2048

// label 是一段同样式的文字：基线起点在图的 x, y，绕它转 angle 度；base 是排字后顶边到基线的距离。
type label struct {
	text  string
	font  ui.Font
	x, y  float32
	base  float32
	angle float32
	color s.Color
}

// tile 是形状里 x, y, w×h 的那一块。
type tile struct {
	svg        *ui.SVG
	x, y, w, h float32
}

// tileSide 是一块的最长边（DIP）：2 倍屏上放大到 2 倍是 4 倍，仍在 4096 像素以内。
const tileSide = 1024

// Render 按 st 画出 source 的图。任何协程都能调，同一时间只画一张。
func Render(source string, st Style) *Diagram {
	l, err := mermaid.Render(source, st.colors(), st.measurer())
	if err != nil {
		return &Diagram{Err: err.Error()}
	}
	svg, err := ui.ParseSVG(l.Shapes)
	if err != nil {
		return &Diagram{Err: err.Error()}
	}
	d := &Diagram{svg: svg, w: l.W, h: l.H}
	if d.tiles, err = tiles(l.Shapes, svg, d.w, d.h); err != nil {
		return &Diagram{Err: err.Error()}
	}
	for _, lb := range l.Labels {
		f := st.font(lb.Size, lb.Style)
		h := ui.ShapeText(lb.Text, fontAttr(f), 0).Height
		m := f.Metrics()
		// 行高里除去上下伸部，剩下的上下各一半，基线在上面那一半加上伸部处
		base := (h-m.Ascent-m.Descent)/2 + m.Ascent
		c := lb.Color
		d.labels = append(d.labels, label{text: lb.Text, font: f, x: lb.X, y: lb.Y, base: base, angle: lb.Angle,
			color: s.RGBA(c.R, c.G, c.B, float32(c.A)/255)})
	}
	return d
}

// Size 是图的原始尺寸（DIP）。
func (d *Diagram) Size() (float32, float32) { return d.w, d.h }

// CloneView 返回共享只读图形与标签的独立视图副本，隔离排字与高倍瓦片缓存，
// 防止放大弹窗与正文小图共享同一实例时来回覆写 d.scale 触发每帧重复排字。
func (d *Diagram) CloneView() *Diagram {
	if d == nil {
		return nil
	}
	return &Diagram{
		svg:    d.svg,
		tiles:  d.tiles,
		w:      d.w,
		h:      d.h,
		labels: d.labels,
		Err:    d.Err,
	}
}

func (d *Diagram) tileBitmap(idx int, svg *ui.SVG, tw, th float32) *ui.Bitmap {
	if svg == nil || tw <= 0 || th <= 0 {
		return nil
	}
	// 按瓦片固有浮点宽高计算固定高倍栅格尺寸，避免连续双指缩放时物理像素 ±1 取整抖动触发重复重绘。
	maxSide := max(float64(tw), float64(th))
	ratio := float64(maxHighZoomTileSide) / maxSide
	rw := max(int(math.Round(float64(tw)*ratio)), 1)
	rh := max(int(math.Round(float64(th)*ratio)), 1)
	if len(d.tileRasters) < len(d.tiles) {
		d.tileRasters = make([]tileRaster, len(d.tiles))
	}
	cur := &d.tileRasters[idx]
	if cur.bm != nil && cur.w == rw && cur.h == rh {
		return cur.bm
	}
	img := svg.Image(rw, rh, imgcolor.NRGBA{A: 255})
	if img == nil {
		return nil
	}
	cur.bm, cur.w, cur.h = ui.NewBitmap(img), rw, rh
	return cur.bm
}

// Draw 把图画进 r，按 r 的宽度等比缩放；标签按显示的大小重新排字，放大了也清楚。
func (d *Diagram) Draw(pt *ui.Painter, r ui.Rect) {
	if d.svg == nil || d.w <= 0 || r.W <= 0 {
		return
	}
	scale := r.W / d.w
	dpr := max(pt.Scale(), 1)
	for i, t := range d.tiles {
		// 每块画到下一块的起点，接缝处不留缝
		x0, y0 := r.X+t.x*scale, r.Y+t.y*scale
		dst := ui.Rect{X: x0, Y: y0, W: r.X + (t.x+t.w)*scale - x0, H: r.Y + (t.y+t.h)*scale - y0}
		pw := int(math.Round(float64(dst.W * dpr)))
		ph := int(math.Round(float64(dst.H * dpr)))
		if pw >= 4096 || ph >= 4096 {
			if bm := d.tileBitmap(i, t.svg, t.w, t.h); bm != nil {
				pt.Image(bm, dst, ui.FillBox)
			}
			continue
		}
		pt.Image(t.svg, dst, ui.FillBox)
	}
	if size, gen := float32(math.Round(float64(scale)*100)/100), ui.TextGeneration(); size != d.scale || gen != d.gen || len(d.shaped) != len(d.labels) {
		d.scale, d.gen, d.shaped = size, gen, make([]func(*ui.Painter, float32, float32, s.Color), len(d.labels))
		for i, l := range d.labels {
			f := l.font
			f.Size *= max(size, 0.01)
			lay := ui.ShapeText(l.text, fontAttr(f), 0)
			d.shaped[i] = func(p *ui.Painter, x, y float32, col s.Color) {
				p.Text(lay, x, y, col)
			}
		}
	}
	for i, l := range d.labels {
		x, y := r.X+l.x*scale, r.Y+l.y*scale
		if l.angle == 0 {
			d.shaped[i](pt, x, y-l.base*scale, l.color)
			continue
		}
		pt.Transform(ui.Rotation(l.angle).Around(x, y), func() { d.shaped[i](pt, x, y-l.base*scale, l.color) })
	}
}

// tiles 把 w×h 的形状（s 是整张）切成边长不超过 tileSide 的块。
func tiles(shapes []byte, s *ui.SVG, w, h float32) ([]tile, error) {
	if w <= tileSide && h <= tileSide {
		return []tile{{svg: s, w: w, h: h}}, nil
	}
	open := bytes.Index(shapes, []byte("<svg"))
	end := bytes.IndexByte(shapes[max(open, 0):], '>')
	if open < 0 || end < 0 {
		return []tile{{svg: s, w: w, h: h}}, nil
	}
	end += open
	root := string(shapes[open:end])
	vx, vy, vw, vh := float32(0), float32(0), w, h
	if m := svgViewBox.FindStringSubmatch(root); m != nil {
		if f := strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ' ' }); len(f) == 4 {
			var n [4]float32
			ok := true
			for i, v := range f {
				x, err := strconv.ParseFloat(v, 32)
				n[i], ok = float32(x), ok && err == nil
			}
			if ok && n[2] > 0 && n[3] > 0 {
				vx, vy, vw, vh = n[0], n[1], n[2], n[3]
			}
		}
	}
	root = svgSizeAttr.ReplaceAllString(root, "")
	var out []tile
	for y := float32(0); y < h; y += tileSide {
		for x := float32(0); x < w; x += tileSide {
			tw, th := min(tileSide, w-x), min(tileSide, h-y)
			var b bytes.Buffer
			b.Write(shapes[:open])
			fmt.Fprintf(&b, `%s viewBox="%g %g %g %g" width="%g" height="%g"`, root,
				vx+x*vw/w, vy+y*vh/h, tw*vw/w, th*vh/h, tw, th)
			b.Write(shapes[end:])
			t, err := ui.ParseSVG(b.Bytes())
			if err != nil {
				return nil, err
			}
			out = append(out, tile{svg: t, x: x, y: y, w: tw, h: th})
		}
	}
	return out, nil
}

var (
	svgViewBox  = regexp.MustCompile(`\sviewBox="([^"]*)"`)
	svgSizeAttr = regexp.MustCompile(`\s(viewBox|width|height|preserveAspectRatio)="[^"]*"`)
)
