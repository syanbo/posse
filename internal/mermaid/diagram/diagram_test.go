package diagram

import (
	"fmt"
	"math"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func testStyle() Style {
	return Style{
		Bg: s.Hex("#141413"), Fg: s.Hex("#ECEAE4"), Muted: s.Hex("#9A978F"), Line: s.Hex("#9A978F"),
		Surface: s.Hex("#222220"), SurfaceAlt: s.Hex("#2C2C29"), Border: s.Hex("#5A5853"), Accent: s.Hex("#D97757"),
		Danger: s.Hex("#EF4444"), Mono: "monospace", Weight: 400, BoldWeight: 600, MonoWeight: 400,
	}
}

func TestRenderTiles(t *testing.T) {
	var b strings.Builder
	b.WriteString("flowchart TD\n")
	for i := range 30 {
		fmt.Fprintf(&b, "N%d[Step %d<br/>more] --> N%d\n", i, i, i+1)
	}
	d := Render(b.String(), testStyle())
	if d.Err != "" {
		t.Fatal(d.Err)
	}
	if d.h <= tileSide || len(d.tiles) < 2 {
		t.Fatalf("%vx%v in %d tiles", d.w, d.h, len(d.tiles))
	}
	area := float32(0)
	for _, tile := range d.tiles {
		w, h := tile.svg.Size()
		if tile.w > tileSide || tile.h > tileSide || w != tile.w || h != tile.h {
			t.Errorf("tile at %v,%v is %vx%v, its SVG %vx%v", tile.x, tile.y, tile.w, tile.h, w, h)
		}
		if tile.x+tile.w > d.w+0.01 || tile.y+tile.h > d.h+0.01 {
			t.Errorf("tile at %v,%v %vx%v past %vx%v", tile.x, tile.y, tile.w, tile.h, d.w, d.h)
		}
		area += tile.w * tile.h
	}
	if math.Abs(float64(area-d.w*d.h)) > 1 {
		t.Errorf("tiles cover %v of %v", area, d.w*d.h)
	}
	if small := Render("flowchart LR\nA --> B", testStyle()); len(small.tiles) != 1 || small.tiles[0].svg != small.svg {
		t.Errorf("a small diagram in %d tiles", len(small.tiles))
	}
}

// 大量字号撑爆字体缓存触发释放后，按同一缩放再画 Mermaid 图不得崩溃。
// mygo v0.9.1 起 Tester 使用独立 text.System（与 ui.ShapeText 的 Shared 隔离以支持并行测试），
// 同时 v0.8.0 起保留中的 TextLayout 字体不再被提前释放；这里在 Tester 与 Shared 两侧都制造超上限字号后再画验证不崩。
func TestDrawAfterFontsReleased(t *testing.T) {
	d := Render("flowchart LR\nA[常驻进程] --> B[终端]", testStyle())
	if d.Err != "" {
		t.Fatal(d.Err)
	}
	w, h := d.Size()
	flood := ui.NewSignal(false)
	var box ui.Element
	tt := ui.NewTester(func() {
		box = ui.Box().Style(s.Width(w), s.Height(h)).Draw(d.Draw)
		ui.Show(flood, func() {
			for i := range 600 {
				ui.Text("x").Style(s.FontSize(8 + float32(i)*0.1))
			}
		})
	}, 800, 600)
	tt.Frame()
	flood.Set(true)
	tt.Frame()
	flood.Set(false)
	for i := range 600 {
		ui.ShapeText("x", s.FontSize(8+float32(i)*0.1), 0)
	}
	box.Repaint()
	tt.Frame()
	tt.Frame()
}
