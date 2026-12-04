package ui

import "github.com/egoist/mygo/internal/text"

// TextLines is where a text area laid out the lines of its text, kept in
// the app's state with TrackLines, for an app that paints beside them: line
// numbers by the first row of each line where the text wraps, or marks on
// runs of a line. The lines are the text's, between newlines; a line the
// area wraps takes several rows.
//
// The area lays out only the lines in view, and those around them: the
// heights of the others are estimated until it shows them, as the scroll
// bar's are. Between a frame's build and its layout the lines are the last
// frame's, in the area's last width; in Draw and DrawOver, this frame's.
type TextLines struct {
	ed *editor
}

// TrackLines keeps in l where the text area lays out its lines.
func (e *node) TrackLines(l *TextLines) *node {
	if l != nil {
		l.ed = e.st.editor
	}
	return e
}

// area returns the text area, synced with its text, or nil before it was
// first laid out.
func (l *TextLines) area() *area {
	if l == nil || l.ed == nil || l.ed.area == nil || l.ed.area.line.Height <= 0 {
		return nil
	}
	a, b := l.ed.area, &l.ed.buf
	if a.version != b.version || len(a.hs.measured) != len(b.paras)+1 {
		a.sync(l.ed, b, a.params)
	}
	return a
}

// Count returns how many lines the text has.
func (l *TextLines) Count() int {
	if l == nil || l.ed == nil {
		return 0
	}
	return len(l.ed.buf.paras)
}

// Top returns the top of line i in the area's content, from the top of its
// first line: below the padding, and before the area scrolls.
func (l *TextLines) Top(i int) float32 {
	a := l.area()
	if a == nil {
		return float32(i) * l.lineHeight()
	}
	return float32(a.hs.top(max(0, min(i, len(l.ed.buf.paras)))))
}

// Height returns the height of the text: the top of the line after the
// last.
func (l *TextLines) Height() float32 { return l.Top(l.Count()) }

// At returns the line at y in the content, as Top measures it: the first
// for y above it, the last for y past the end.
func (l *TextLines) At(y float32) int {
	a := l.area()
	if a == nil {
		return max(0, min(int(y/l.lineHeight()), l.Count()-1))
	}
	return a.hs.at(float64(max(y, 0)))
}

// Rows returns where the rows of line i start, in runes from the start of
// the line: [0] for a line on one row. It lays the line out if the area has
// not, which measures its height.
func (l *TextLines) Rows(i int) []int {
	return l.AppendRows(nil, i)
}

// AppendRows appends where the rows of line i start to dst, as Rows.
func (l *TextLines) AppendRows(dst []int, i int) []int {
	a := l.area()
	if a == nil || i < 0 || i >= len(l.ed.buf.paras) {
		return append(dst, 0)
	}
	lay := a.paraLayout(l.ed, i)
	if len(lay.Lines) == 0 {
		return append(dst, 0)
	}
	for _, line := range lay.Lines {
		dst = append(dst, a.global(l.ed, i, line.Start)-l.ed.buf.start(i))
	}
	return dst
}

func (l *TextLines) lineHeight() float32 {
	if l == nil || l.ed == nil {
		return 18
	}
	return l.ed.lineHeight()
}

// Visible returns the first and last paragraph indices laid out in the last
// frame (inclusive), or (0, -1) before layout. (Posse)
func (l *TextLines) Visible() (first, last int) {
	a := l.area()
	if a == nil || len(l.ed.buf.paras) == 0 {
		return 0, -1
	}
	return a.first, min(a.last, len(l.ed.buf.paras)-1)
}

// Ready reports whether the TextArea tracked by l has completed at least one
// layout pass (false right after the element state is freshly created). (Posse)
func (l *TextLines) Ready() bool {
	return l.area() != nil
}

// Scroll returns the area's vertical scroll offset in DIPs. (Posse)
func (l *TextLines) Scroll() float32 {
	a := l.area()
	if a == nil {
		return 0
	}
	return float32(a.scroll)
}

// ContentOrigin returns the content box's top-left offset relative to the
// TextArea element, and the content width in DIPs. (Posse)
func (l *TextLines) ContentOrigin() (x, y, w float32) {
	if l == nil || l.ed == nil {
		return 0, 0, 0
	}
	return l.ed.originX, l.ed.originY, l.ed.contentW
}

// LineHeight returns the laid-out height of paragraph i (including TextGap or
// TextBlock). (Posse)
func (l *TextLines) LineHeight(i int) float32 {
	a := l.area()
	if a == nil || i < 0 || i >= len(l.ed.buf.paras) {
		return l.lineHeight()
	}
	return float32(a.hs.top(i+1) - a.hs.top(i))
}

// ParaRect returns the text box of paragraph i in content coordinates (after
// TextGap insets and Hang offset, excluding Before/After vertical gaps). (Posse)
func (l *TextLines) ParaRect(i int) Rect {
	a := l.area()
	if a == nil || i < 0 || i >= len(l.ed.buf.paras) {
		return Rect{}
	}
	top := float32(a.hs.top(i))
	if blk, ok := l.ed.blockOf(i); ok {
		h := float32(0)
		if i == blk.First {
			h = blk.Height
		}
		return Rect{X: 0, Y: top, W: l.ed.contentW, H: h}
	}
	gap := l.ed.gapAt(i)
	lay := a.paraLayout(l.ed, i)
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
func (l *TextLines) LineObjects(i int) []TextObject {
	a := l.area()
	if a == nil || i < 0 || i >= len(l.ed.buf.paras) {
		return nil
	}
	if _, blocked := l.ed.blockOf(i); blocked {
		return nil
	}
	lay := a.paraLayout(l.ed, i)
	gap := l.ed.gapAt(i)
	px := gap.Left - gap.Hang
	py := float32(a.hs.top(i)) + gap.Before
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
			out = append(out, TextObject{
				Index: a.global(l.ed, i, g.Cluster) - l.ed.buf.start(i),
				Rect:  Rect{X: px + g.X, Y: py + line.Baseline - h, W: g.Advance, H: h + d},
			})
		}
	}
	return out
}

// IndexAt returns the rune offset closest to content-relative coordinates
// (x, y), where y is before scroll (same coordinate space as Top). (Posse)
func (l *TextLines) IndexAt(x, y float32) int {
	a := l.area()
	if a == nil {
		return 0
	}
	return a.indexAt(l.ed, x, float64(y))
}
