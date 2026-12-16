package ui

import (
	"unicode/utf8"

	"github.com/egoist/mygo/internal/text"
)

// TextObject is an inline placeholder object (TextRange.ObjectWidth > 0)
// laid out inside a paragraph, in content coordinates. (Posse)
type TextObject struct {
	Index int
	Rect  Rect
}

// TextLines is where a text area laid out the lines of its text, and how
// far it scrolled them, as TrackLines tells it: for an app that paints
// beside them, line numbers by the first row of each line where the text
// wraps, or marks on runs of a line. The lines are the text's, between
// newlines; a line the area wraps takes several rows.
//
// The area lays out only the lines in view, and those around them: the
// heights of the others are estimated until it shows them, as the scroll
// bar's are.
type TextLines struct {
	// Origin is where the area's first line starts in the area's box,
	// inside its border and padding, before the text scrolls.
	Origin Point
	// ScrollX and ScrollY are how far the area scrolled its text: line i
	// shows at Origin.Y + Top(i) - ScrollY in the area's box.
	ScrollX, ScrollY float32
	// ContentW is the content box's width in DIPs. (Posse)
	contentW float32
	// visFirst, visLast and ready mirror the area's last draw. (Posse)
	visFirst, visLast int
	ready             bool

	ed *textEdit
	// geo is the area's count of changes of its lines' places, which
	// tells a TextLines from the one before it.
	geo uint64
}

// TrackLines returns where the text area lays out the lines of its text
// and how far it scrolled them, as they were in the window's last frame:
// it changes after a frame that moved them, as the text, the width or
// the scroll change. A gutter of line numbers beside the area:
//
//	lines := area.TrackLines()
//	gutter := ui.Box().Style(s.Width(40), s.Overflow(s.Clip))
//	gutter.Draw(func(p *ui.Painter, r ui.Rect) {
//		l := lines.Get()
//		for i := l.At(l.ScrollY); i < l.Count(); i++ {
//			y := r.Y + l.Origin.Y + l.Top(i) - l.ScrollY
//			if y > r.Y+r.H {
//				break
//			}
//			p.Text(p.ShapeText(strconv.Itoa(i+1), numbers, 0), r.X+4, y, s.Palette.TextMuted)
//		}
//	})
//	ui.Effect(func() { lines.Get(); gutter.Repaint() })
func (t *TextAreaElement) TrackLines() Reader[TextLines] {
	ed := t.ed
	if ed.tracked != nil {
		return ed.tracked
	}
	if !ed.alive() {
		return NewSignal(TextLines{})
	}
	e := ed.e
	ed.tracked = NewSignal(ed.textLines())
	v, _ := e.lineTracks.(*lineTracks)
	if v == nil {
		v = &lineTracks{}
		e.lineTracks = v
		e.afterFrame(func() { e.checkLines(v) })
	}
	v.list = append(v.list, ed)
	return ed.tracked
}

// lineTracks are the window's text areas telling where their lines are
// (TrackLines).
type lineTracks struct {
	list []*textEdit
}

// textLines returns where the area's lines are now.
func (ed *textEdit) textLines() TextLines {
	l, t, _, _ := ed.e.style(ed.id).edges()
	return TextLines{
		Origin:   Point{l, t},
		ScrollX:  ed.scrollX,
		ScrollY:  ed.scrollY,
		contentW: ed.viewW,
		visFirst: ed.visFirst,
		visLast:  ed.visLast,
		ready:    ed.laidOnce,
		ed:       ed,
		geo:      ed.geo,
	}
}

// checkLines tells the text areas tracking their lines where they are,
// after a frame that moved them.
func (e *engine) checkLines(v *lineTracks) {
	n, live := len(v.list), 0
	for i := range n {
		ed := v.list[i]
		if e.n(ed.id).flags&flagRemoved != 0 || e.x(ed.id).widget != ed {
			continue
		}
		v.list[live] = ed
		live++
		if l := ed.textLines(); l != ed.tracked.Peek() {
			e.handle(func() { ed.tracked.Set(l) })
		}
	}
	v.list = compact(v.list, n, live)
}

// unlaidLine is how far apart the lines of no text area are.
const unlaidLine = 18

// Count returns how many lines the text has.
func (l TextLines) Count() int {
	if l.ed == nil {
		return 0
	}
	return len(l.ed.paras)
}

// Top returns the top of line i, from the top of the first line, before
// the area scrolls: Top(Count()) is the height of the text.
func (l TextLines) Top(i int) float32 {
	if l.ed == nil {
		return float32(i) * unlaidLine // a line apart
	}
	return l.ed.paraTop(max(0, min(i, len(l.ed.paras))))
}

// Height returns the height of the text: the top of the line after the
// last.
func (l TextLines) Height() float32 { return l.Top(l.Count()) }

// At returns the line at y, as Top measures it: the first for y above
// it, the last for y past the end.
func (l TextLines) At(y float32) int {
	if l.ed == nil {
		return max(0, min(int(y/unlaidLine), l.Count()-1))
	}
	return l.ed.paraAt(max(y, 0))
}

// Rows returns where the rows of line i start, in runes from the start of
// the line: [0] for a line on one row. It lays the line out if the area
// has not, which measures its height.
func (l TextLines) Rows(i int) []int { return l.AppendRows(nil, i) }

// AppendRows appends where the rows of line i start to dst, as Rows.
func (l TextLines) AppendRows(dst []int, i int) []int {
	ed := l.ed
	if ed == nil || i < 0 || i >= len(ed.paras) || ed.width < 0 {
		return append(dst, 0)
	}
	lay := ed.layoutOf(i)
	if len(lay.Lines) == 0 {
		return append(dst, 0)
	}
	// The composition of an input method, n runes at k, is the
	// layout's, not the text's.
	k, n := 0, 0
	if ed.composing != "" && i == ed.paraOf(ed.caret) {
		k, n = ed.caret-ed.start(i), utf8.RuneCountInString(ed.composing)
	}
	for _, line := range lay.Lines {
		at := line.Start
		if n > 0 && at > k {
			at = max(k, at-n)
		}
		dst = append(dst, at)
	}
	return dst
}

// Visible returns the first and last paragraph indices laid out in the last
// frame (inclusive), or (0, -1) before layout. (Posse)
func (l TextLines) Visible() (first, last int) {
	if l.ed == nil || !l.ready || len(l.ed.paras) == 0 || l.visLast < l.visFirst {
		return 0, -1
	}
	return l.visFirst, min(l.visLast, len(l.ed.paras)-1)
}

// Ready reports whether the TextArea tracked by l has completed at least one
// layout/paint pass. (Posse)
func (l TextLines) Ready() bool {
	return l.ed != nil && l.ready
}

// Live returns the text area's current layout snapshot at this point in the
// frame without waiting for the after-frame TrackLines sync, for Draw/DrawOver
// overlays that paint against the area's live scroll and visible lines. (Posse)
func (l TextLines) Live() TextLines {
	if l.ed == nil || !l.ed.alive() {
		return l
	}
	return l.ed.textLines()
}

// Scroll returns the area's vertical scroll offset in DIPs. (Posse)
func (l TextLines) Scroll() float32 {
	return l.ScrollY
}

// ContentOrigin returns the content box's top-left offset relative to the
// TextArea element, and the content width in DIPs. (Posse)
func (l TextLines) ContentOrigin() (x, y, w float32) {
	if l.ed == nil {
		return 0, 0, 0
	}
	return l.Origin.X, l.Origin.Y, l.contentW
}

// LineHeight returns the laid-out height of paragraph i (including TextGap or
// TextBlock). (Posse)
func (l TextLines) LineHeight(i int) float32 {
	if l.ed == nil || i < 0 || i >= len(l.ed.paras) {
		return unlaidLine
	}
	return l.ed.paraTop(i+1) - l.ed.paraTop(i)
}

// ParaRect returns the text box of paragraph i in content coordinates (after
// TextGap insets and Hang offset, excluding Before/After vertical gaps). (Posse)
func (l TextLines) ParaRect(i int) Rect {
	ed := l.ed
	if ed == nil || i < 0 || i >= len(ed.paras) {
		return Rect{}
	}
	top := ed.paraTop(i)
	if blk, ok := ed.blockOf(i); ok {
		h := float32(0)
		if i == blk.First {
			h = blk.Height
		}
		return Rect{X: 0, Y: top, W: l.contentW, H: h}
	}
	gap := ed.gapAt(i)
	lay := ed.layoutOf(i)
	return Rect{
		X: gap.Left - gap.Hang,
		Y: top + gap.Before,
		W: lay.Width,
		H: lay.Height,
	}
}

// LineObjects returns inline placeholder objects (TextRange.ObjectWidth > 0)
// laid out in paragraph i, in content coordinates with rune offsets relative
// to the start of the paragraph. (Posse)
func (l TextLines) LineObjects(i int) []TextObject {
	ed := l.ed
	if ed == nil || i < 0 || i >= len(ed.paras) {
		return nil
	}
	if _, blocked := ed.blockOf(i); blocked {
		return nil
	}
	lay := ed.layoutOf(i)
	gap := ed.gapAt(i)
	px := gap.Left - gap.Hang
	py := ed.paraTop(i) + gap.Before
	k, n := 0, 0
	if ed.composing != "" && i == ed.paraOf(ed.caret) {
		k, n = ed.caret-ed.start(i), utf8.RuneCountInString(ed.composing)
	}
	var out []TextObject
	var spans []text.Span
	for _, line := range lay.Lines {
		for _, g := range line.Glyphs {
			if !g.Object || g.Advance <= 0 {
				continue
			}
			if spans == nil {
				spans = text.DecodeSpans(lay.Params.Spans)
			}
			h, d := objectMetrics(spans, g.Cluster)
			idx := g.Cluster
			if n > 0 && idx > k {
				idx = max(k, idx-n)
			}
			out = append(out, TextObject{
				Index: idx,
				Rect:  Rect{X: px + g.X, Y: py + line.Baseline - h, W: g.Advance, H: h + d},
			})
		}
	}
	return out
}

func objectMetrics(spans []text.Span, i int) (h, d float32) {
	for _, sp := range spans {
		if i < sp.End {
			return sp.ObjectHeight + sp.BaselineShift, sp.ObjectDescent - sp.BaselineShift
		}
	}
	return 0, 0
}

// IndexAt returns the rune offset closest to content-relative coordinates
// (x, y), where y is before scroll (same coordinate space as Top). (Posse)
func (l TextLines) IndexAt(x, y float32) int {
	if l.ed == nil {
		return 0
	}
	return l.ed.indexAt(x, y)
}
