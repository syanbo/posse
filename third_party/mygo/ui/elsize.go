package ui

// sizeWatches are the window's elements telling their size (Element.Size).
type sizeWatches struct {
	list []*sizeWatch
	// of is the live watch of each element, which asking again returns.
	of map[nodeID]*sizeWatch
	// moved is the engine's count as the list was last looked through:
	// frames that moved no box leave every size as it was.
	moved uint32
	first bool
}

type sizeWatch struct {
	id      nodeID
	gen     uint32
	size    *Signal[Size]
	settled bool // Posse: true once the watch has received its first non-zero size
}

// Size returns the size of the element's box, in DIPs, as the window's
// last frame laid it out, before any pose scales it: zero until the
// element was laid out. It changes after the frame that resized it, as a
// chart chooses how many ticks fit its width, or a panel says how wide it
// is:
//
//	size := panel.Size()
//	ui.Text(func() string { return fmt.Sprintf("%.0f wide", size.Get().Width) })
//
// Asked again, as a binding asks each time it runs, it returns the same
// reader, which tells what the last frame laid out.
//
// LayoutBounds reads the box once, in a handler.
func (el Element) Size() Reader[Size] {
	id := el.node()
	if id == 0 {
		return NewSignal(Size{})
	}
	e := el.c.e
	v, _ := e.sizes.(*sizeWatches)
	if v == nil {
		v = &sizeWatches{}
		e.sizes = v
		e.afterFrame(func() { e.checkSizes(v) })
	}
	gen := e.n(id).gen
	if w := v.of[id]; w != nil && w.gen == gen {
		return w.size
	}
	w := &sizeWatch{id: id, gen: gen, size: NewSignal(Size{})}
	v.list = append(v.list, w)
	if v.of == nil {
		v.of = map[nodeID]*sizeWatch{}
	}
	v.of[id] = w
	v.first = true
	return w.size
}

// checkSizes tells the elements their sizes, after a frame that moved
// boxes, and reports whether any watched size changed and whether any
// newly-mounted watch received its first real size.
func (e *engine) checkSizes(v *sizeWatches) (changed, snap bool) {
	if !v.first && v.moved == e.moved {
		return false, false
	}
	v.first, v.moved = false, e.moved
	// What a handler makes as it hears appends to the list, after those
	// looked through, which keeps them.
	n, live := len(v.list), 0
	type sizeUpdate struct {
		w     *sizeWatch
		s     Size
		first bool
	}
	var updates []sizeUpdate
	hasFirst, hasResize := false, false
	for i := range n {
		w := v.list[i]
		nd := e.n(w.id)
		if nd.gen != w.gen || nd.flags&flagRemoved != 0 {
			if v.of[w.id] == w {
				delete(v.of, w.id)
			}
			continue
		}
		v.list[live] = w
		live++
		prev := w.size.Peek()
		if s := (Size{nd.w, nd.h}); s != prev {
			first := !w.settled
			if s != (Size{}) {
				w.settled = true
			}
			updates = append(updates, sizeUpdate{w: w, s: s, first: first})
			if first {
				hasFirst = true
			} else {
				hasResize = true
			}
		}
	}
	v.list = compact(v.list, n, live)
	if len(updates) == 0 {
		return false, false
	}
	if hasFirst {
		// Posse: snapping newly-mounted elements from unlaid 0×0 to their first
		// laid-out size before paint avoids spurious transitions from zero.
		e.handle(func() {
			saved := e.instant
			e.instant = true
			defer func() { e.instant = saved }()
			for _, u := range updates {
				if u.first {
					u.w.size.Set(u.s)
				}
			}
		})
	}
	if hasResize {
		e.handle(func() {
			for _, u := range updates {
				if !u.first {
					u.w.size.Set(u.s)
				}
			}
		})
	}
	return true, hasFirst
}

// settleSizes delivers laid-out Element.Size updates before painting and
// re-runs layout up to 2 passes so newly mounted and resized elements
// depending on Element.Size converge on the very first frame without flashing. (Posse)
func (e *engine) settleSizes(frameResized bool) {
	v, _ := e.sizes.(*sizeWatches)
	if v == nil {
		return
	}
	for range 2 {
		changed, snap := e.checkSizes(v)
		if !changed || e.closing {
			return
		}
		savedInstant := e.instant
		savedFrameResized := e.frameResized
		if snap {
			e.instant = true
		}
		if frameResized {
			e.frameResized = true
		}
		e.layout()
		e.instant = savedInstant
		e.frameResized = savedFrameResized
		if e.closing {
			return
		}
	}
}
