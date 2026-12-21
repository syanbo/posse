package ui

import (
	"math"

	"github.com/egoist/mygo/internal/reactive"
	"github.com/egoist/mygo/style"
)

// ScrollState is where a scroll container shows its content, kept by the
// app (TrackScroll): its reads are reactive, so that a binding or an
// effect reading Y follows the user scrolling, and the app scrolls it
// with ScrollTo. A state outlives the container: bound to another, as a
// page shown again, it scrolls it to where the last one was.
//
//	feed := ui.NewScrollState()
//	ui.ScrollView().TrackScroll(feed).Children(posts)
//	ui.Show(func() bool { return feed.Y() > 200 }, backToTop)
type ScrollState struct {
	place     *reactive.Signal[scrollPlace]
	scrolling *reactive.Signal[bool]
	// el is the container it is bound to, if any.
	el Element
	// want is a ScrollTo for the container's next layout, as a says.
	want        bool
	wantAt      [2]float32
	wantA       []Animation
	wantRestore bool // Posse: TrackScroll 跨重建恢复原位置，静默回填不闪现滚动条
	// row is the row of a virtual list at the top of its view, and
	// how far into it, as the last frame showed it: bound to a list
	// again, the state shows that row there (wantRow), as the offset
	// alone, estimated over rows not measured, would not.
	row     rowPlace
	wantRow bool
	// Posse: List.ScrollTo 在单帧重建前调用时经 ScrollState 接力给新 List，
	// 避免事件回调先调 ScrollTo 再重建时丢失滚动目标。
	pendingRow      int
	pendingRowSet   bool
	pendingRowAlign style.Alignment
	pendingRowAnim  []Animation
}

// rowPlace is where a virtual list shows its rows: row i at the top of
// its view, off DIPs into it.
type rowPlace struct {
	i   int
	off float64
	ok  bool
}

// rowPlacer is a virtual list, which tells and takes where it shows its
// rows by row (rowPlace).
type rowPlacer interface {
	rowPlace() (i int, off float64)
	setRowPlace(i int, off float64)
	seedRowPlace(i int, off float64)
	bindScrollState(s *ScrollState)
	glideToRow(i int, align style.Alignment, a []Animation)
	rowTakenOver() bool
	resetRowTakenOver()
}

// scrollPlace is where a container scrolls, as ScrollState reads it.
type scrollPlace struct{ x, y, maxX, maxY float32 }

// NewScrollState returns the state of a container scrolled to its start.
func NewScrollState() *ScrollState {
	return &ScrollState{place: reactive.NewSignal(scrollPlace{}), scrolling: reactive.NewSignal(false)}
}

// ensure initializes a zero-value ScrollState on first use. (Posse)
func (s *ScrollState) ensure() {
	if s.place == nil {
		s.place = reactive.NewSignal(scrollPlace{})
	}
	if s.scrolling == nil {
		s.scrolling = reactive.NewSignal(false)
	}
}

// X and Y return how far the content is scrolled from its start, in
// DIPs, as the last frame showed it: right to left (Direction), X is how
// far it is scrolled right from its start at the right. A List's Y is as
// far down as the heights of its rows known put its view.
func (s *ScrollState) X() float32 { s.ensure(); return s.place.Get().x }

// Y returns how far the content is scrolled down from its top.
func (s *ScrollState) Y() float32 { s.ensure(); return s.place.Get().y }

// PeekY returns how far the content is scrolled down from its top without
// subscribing the caller to scroll updates. (Posse)
func (s *ScrollState) PeekY() float32 { s.ensure(); return s.place.Peek().y }

// MaxX and MaxY return as far as X and Y go, as the content was laid
// out: Y is MaxY at the end.
func (s *ScrollState) MaxX() float32 { s.ensure(); return s.place.Get().maxX }

// MaxY returns as far as Y goes.
func (s *ScrollState) MaxY() float32 { s.ensure(); return s.place.Get().maxY }

// Scrolling reports whether a ScrollTo with an Animation is on its way.
func (s *ScrollState) Scrolling() bool { s.ensure(); return s.scrolling.Get() }

// ScrollTo scrolls the container to (x, y) from its start, as X and Y
// read, once it is laid out: at once, or, given an Animation, smoothly,
// as Element.ScrollTo does. math.MaxFloat32 is the end. A state not
// bound yet scrolls the container TrackScroll binds it to.
//
//	log.ScrollTo(0, math.MaxFloat32, ui.Smooth) // to the latest line
func (s *ScrollState) ScrollTo(x, y float32, a ...Animation) {
	if math.IsNaN(float64(x)) || math.IsNaN(float64(y)) {
		panic("ui: ScrollTo to NaN")
	}
	s.ensure()
	s.want, s.wantAt, s.wantA, s.wantRow, s.wantRestore = true, [2]float32{x, y}, a, false, false
	s.pendingRowSet, s.pendingRowAnim = false, nil
	if id := s.el.node(); id != 0 {
		s.el.c.e.mark(id, dirtyPaint)
	}
}

// TrackScroll keeps where the element, a scroll container (ScrollView, a
// List, a GridView), shows its content in s: s reads where the user
// scrolled it, and its ScrollTo scrolls it. Bound to a state already
// scrolled, the container starts where the state is, as a page shown
// again does where it was left.
func (el Element) TrackScroll(s *ScrollState) Element {
	id := el.node()
	if id == 0 || s == nil {
		return el
	}
	s.ensure()
	e := el.c.e
	s.el = el
	if rp, ok := e.x(id).virt.(rowPlacer); ok {
		rp.bindScrollState(s)
		if !s.want {
			if p := s.place.Peek(); p.x != 0 || p.y != 0 {
				s.want, s.wantAt, s.wantA = true, [2]float32{p.x, p.y}, nil
				s.wantRow = s.row.ok
				s.wantRestore = true
				// Posse: clear stale appScrolled from an earlier bind cycle while
				// preserving any pending ScrollTo/glide (want >= 0 || land != nil).
				rp.resetRowTakenOver()
			}
			if s.row.ok {
				// Posse: 同步预填上次锚点行，使同帧紧随其后的 List.ScrollTo(i, 0)
				// 相对原视口做最小滚动，而非从第 0 行起算。
				rp.seedRowPlace(s.row.i, s.row.off)
			}
		}
		if s.pendingRowSet {
			row, align, anim := s.pendingRow, s.pendingRowAlign, s.pendingRowAnim
			s.pendingRowSet, s.pendingRowAnim = false, nil
			rp.glideToRow(row, align, anim)
		}
	} else if !s.want {
		if p := s.place.Peek(); p.x != 0 || p.y != 0 {
			s.want, s.wantAt, s.wantA = true, [2]float32{p.x, p.y}, nil
			s.wantRow = s.row.ok
			s.wantRestore = true
		}
	}
	t, _ := e.tracks.(*scrollTracks)
	if t == nil {
		t = &scrollTracks{e: e}
		e.tracks = t
	}
	t.states = append(t.states, s)
	e.mark(id, dirtyPaint)
	return el
}

// scrollSyncer is what the frame calls of the ScrollStates bound in a
// window, nil until TrackScroll.
type scrollSyncer interface {
	sync(presented bool)
}

// scrollTracks are the ScrollStates bound to containers of a window.
type scrollTracks struct {
	e      *engine
	states []*ScrollState
}

// sync scrolls the containers of the states bound in this window as
// their ScrollTo asked, once laid out, and writes where they are into
// the states once the frame is presented.
func (t *scrollTracks) sync(presented bool) {
	e := t.e
	kept := t.states[:0]
	for _, s := range t.states {
		id := s.el.node()
		if id == 0 || s.el.c.e != e {
			if id == 0 && s.el.c != nil && s.el.c.e == e {
				// Its container went: the state, which may outlive the
				// window, holds it no more (#3373).
				s.el = Element{}
			}
			continue
		}
		dup := false
		for _, k := range kept {
			dup = dup || k == s
		}
		if !dup {
			kept = append(kept, s)
		}
		if presented {
			s.write(e, id)
		} else if s.want {
			s.apply(e, id)
		}
	}
	clear(t.states[len(kept):])
	t.states = kept
}

// unbind lets go of the containers of the window's states, as it closes:
// a state kept beyond the window holds it no more, and keeps where it
// was, for the next container it is bound to (#3373).
func (t *scrollTracks) unbind() {
	for _, s := range t.states {
		if s.el.c != nil && s.el.c.e == t.e {
			s.el = Element{}
		}
	}
	t.states = nil
}

// limits returns how far id scrolls, its offset and how far it goes,
// physical, and whether it scrolls sideways from the right.
func (e *engine) scrollLimits(id nodeID) (x, y, maxX, maxY float32, rtl bool) {
	xe := e.x(id)
	if v := virtualList(xe); v != nil {
		off, total, view := v.bar()
		return 0, float32(off), 0, float32(max(total-view, 0)), false
	}
	if ed, ok := xe.widget.(*textEdit); ok && ed.multi {
		sx, sy, mx, my := ed.scrollStateLimits()
		return sx, sy, mx, my, false
	}
	n := e.n(id)
	return xe.scrollX, xe.scrollY, max(xe.contentW-n.w, 0), max(xe.contentH-n.h, 0), xe.scrollRTL
}

// apply scrolls the container as ScrollTo asked.
func (s *ScrollState) apply(e *engine, id nodeID) {
	if rp, ok := e.x(id).virt.(rowPlacer); ok && s.wantRow && virtualList(e.x(id)) != nil {
		// A list shown again: the row it showed at the top, where it was,
		// unless this list already took over scrolling via ScrollTo/ScrollToEnd/Reveal. (Posse)
		restore := s.wantRestore
		s.want, s.wantA, s.wantRow, s.wantRestore = false, nil, false, false
		if restore && rp.rowTakenOver() {
			return
		}
		rp.setRowPlace(s.row.i, s.row.off)
		e.layout()
		return
	}
	if ed, ok := e.x(id).widget.(*textEdit); ok && ed.multi {
		// Posse: measure paragraphs above wantAt[1] before reading maxY so
		// wrapped Markdown/TextGaps restore does not clamp against 1-line estimates.
		ed.premeasureTo(s.wantAt[1])
	}
	_, _, maxX, maxY, rtl := e.scrollLimits(id)
	x, y := max(0, min(s.wantAt[0], maxX)), max(0, min(s.wantAt[1], maxY))
	if rtl {
		x = maxX - x
	}
	a := s.wantA
	restore := s.wantRestore
	s.want, s.wantA, s.wantRestore = false, nil, false
	if restore && len(a) == 0 {
		// Posse: TrackScroll 跨重建恢复原滚动位置不触发覆盖式滚动条闪现。
		func() {
			prev := e.suppressBarFlash
			e.suppressBarFlash = true
			defer func() { e.suppressBarFlash = prev }()
			e.scrollTo(id, x, y, nil)
		}()
	} else {
		e.scrollTo(id, x, y, a)
	}
	if virtualList(e.x(id)) != nil && len(a) == 0 {
		// Its rows are placed anew where it scrolled to.
		e.layout()
	}
}

func (s *ScrollState) clearPendingRow() {
	if s != nil {
		s.pendingRowSet, s.pendingRowAnim = false, nil
	}
}

// write sets the state to where the container is.
func (s *ScrollState) write(e *engine, id nodeID) {
	x, y, maxX, maxY, rtl := e.scrollLimits(id)
	if rtl {
		x = maxX - x
	}
	if rp, ok := e.ext[id].virt.(rowPlacer); ok {
		s.row.i, s.row.off = rp.rowPlace()
		s.row.ok = true
		if !rp.rowTakenOver() {
			// Posse: 列表当前已无待执行的跳转或补滚动画时清理接力标记，防重建误跳旧行。
			s.clearPendingRow()
		}
	} else {
		s.row = rowPlace{}
	}
	m := e.ext[id].motion
	moving := e.n(id).flags&flagMoving != 0 && m != nil && m.tracks[propScroll] != nil
	reactive.Batch(func() {
		s.place.Set(scrollPlace{x, y, maxX, maxY})
		s.scrolling.Set(moving)
	})
}
