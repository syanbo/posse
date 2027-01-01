package ui

import (
	"math"
	"slices"
	"time"
)

const (
	// ScrollbarFadeIn is how long an overlay scroll bar takes to fade in. (Posse)
	ScrollbarFadeIn = 120 * time.Millisecond
	// ScrollbarHoverFadeOut is how long an overlay scroll bar takes to fade
	// out after the pointer leaves its track strip. (Posse)
	ScrollbarHoverFadeOut = 200 * time.Millisecond
	// ScrollbarFlashHold is how long an overlay scroll bar stays visible after
	// scrolling, and ScrollbarFlashFadeOut how long it takes to fade out. (Posse)
	ScrollbarFlashHold    = 700 * time.Millisecond
	ScrollbarFlashFadeOut = 250 * time.Millisecond

	barFlashHold = ScrollbarFlashHold
	barFlashFade = ScrollbarFlashFadeOut
)

func easeOutQuad(t float32) float32 {
	if t <= 0 {
		return 0
	}
	if t >= 1 {
		return 1
	}
	u := 1 - t
	return 1 - u*u
}

// ScrollbarFade drives smooth fade-in, scroll-hold, and fade-out opacity (0..1)
// for overlay scroll bars across ui containers, editors, terminals, and custom
// scrollable surfaces. Mid-transition reversals resume smoothly from the current
// opacity without jumping. (Posse)
type ScrollbarFade struct {
	alpha     float32
	from      float32
	to        float32
	start     time.Time
	dur       time.Duration
	holdUntil time.Time
}

// Opacity evaluates the scroll bar opacity at now without mutating state.
func (f *ScrollbarFade) Opacity(now time.Time, reduceMotion bool) float32 {
	if f.dur <= 0 || f.start.IsZero() {
		return f.alpha
	}
	if reduceMotion {
		return f.to
	}
	if !now.After(f.start) {
		return f.from
	}
	t := float32(now.Sub(f.start)) / float32(f.dur)
	if t >= 1 {
		return f.to
	}
	return f.from + (f.to-f.from)*easeOutQuad(t)
}

// SetImmediate snaps opacity to alpha (0..1) and cancels any running fade or hold.
func (f *ScrollbarFade) SetImmediate(alpha float32) {
	if alpha < 0 {
		alpha = 0
	} else if alpha > 1 {
		alpha = 1
	}
	f.alpha = alpha
	f.from = alpha
	f.to = alpha
	f.start = time.Time{}
	f.dur = 0
	f.holdUntil = time.Time{}
}

// startFade begins fading from the current opacity to target, scaling duration
// proportionally to remaining distance so interrupted transitions keep steady speed.
func (f *ScrollbarFade) startFade(to float32, now time.Time, baseDur time.Duration, reduceMotion bool) {
	cur := f.Opacity(now, reduceMotion)
	if f.dur > 0 && f.to == to {
		return
	}
	if cur == to {
		f.alpha, f.from, f.to = to, to, to
		f.start, f.dur = time.Time{}, 0
		return
	}
	if reduceMotion || baseDur <= 0 {
		f.alpha, f.from, f.to = to, to, to
		f.start, f.dur = time.Time{}, 0
		return
	}
	scaled := time.Duration(math.Round(float64(baseDur) * math.Abs(float64(to-cur))))
	if scaled < time.Millisecond {
		scaled = time.Millisecond
	}
	f.alpha = cur
	f.from = cur
	f.to = to
	f.start = now
	f.dur = scaled
}

// Flash shows the scroll bar for ScrollbarFlashHold starting at now, fading in
// smoothly from the current opacity when not already fully visible.
func (f *ScrollbarFade) Flash(now time.Time, reduceMotion bool) {
	f.holdUntil = now.Add(ScrollbarFlashHold)
	f.startFade(1, now, ScrollbarFadeIn, reduceMotion)
}

// Sync advances f to now given whether the bar is pinned (pointer over its
// edge track) or immediately forced visible (dragging, keep, or AlwaysShowScrollbars).
// It returns the current opacity, whether per-frame animation ticks are needed,
// and an optional single-shot wake delay for the end of a quiet hold period.
func (f *ScrollbarFade) Sync(now time.Time, pinned, immediate, reduceMotion bool) (alpha float32, animating bool, wakeIn time.Duration) {
	if immediate {
		f.SetImmediate(1)
		return 1, false, 0
	}
	if f.dur > 0 && !f.start.IsZero() {
		if reduceMotion || !now.Before(f.start.Add(f.dur)) {
			f.alpha, f.from = f.to, f.to
			f.start, f.dur = time.Time{}, 0
		} else {
			f.alpha = f.Opacity(now, false)
		}
	}
	if pinned {
		if !f.holdUntil.IsZero() && !now.Before(f.holdUntil) {
			f.holdUntil = time.Time{}
		}
		f.startFade(1, now, ScrollbarFadeIn, reduceMotion)
		return f.Opacity(now, reduceMotion), f.dur > 0, 0
	}
	if !f.holdUntil.IsZero() {
		if now.Before(f.holdUntil) {
			f.startFade(1, now, ScrollbarFadeIn, reduceMotion)
			if f.dur > 0 {
				return f.Opacity(now, reduceMotion), true, 0
			}
			return f.alpha, false, f.holdUntil.Sub(now)
		}
		f.holdUntil = time.Time{}
		f.startFade(0, now, ScrollbarFlashFadeOut, reduceMotion)
	} else {
		f.startFade(0, now, ScrollbarHoverFadeOut, reduceMotion)
	}
	return f.Opacity(now, reduceMotion), f.dur > 0, 0
}

// Active reports whether the fade is visible, animating, or holding.
func (f *ScrollbarFade) Active(now time.Time, reduceMotion bool) bool {
	return f.Opacity(now, reduceMotion) > 0 || f.dur > 0 || (!f.holdUntil.IsZero() && now.Before(f.holdUntil))
}

// OverlayScrollbar drives a custom scrollable surface's overlay scroll bar
// fade-in, quiet hold, and fade-out directly on the UI engine's VSync frame
// loop and shared hold timer, eliminating per-widget polling timers. (Posse)
type OverlayScrollbar struct {
	e        *engine
	fade     ScrollbarFade
	pinned   bool
	immed    bool
	enabled  bool
	onChange func()
	active   bool
}

// Attach binds b to c's window engine and invokes onChange when the engine
// advances b's fade opacity. Calling Attach repeatedly on the same Context
// preserves the running fade state.
func (b *OverlayScrollbar) Attach(c *Context, onChange func()) {
	if c == nil {
		b.Detach()
		return
	}
	if b.e != nil && b.e != c.e {
		b.Detach()
	}
	b.e, b.onChange = c.e, onChange
}

// Detach unregisters b from its engine and resets its opacity to 0.
func (b *OverlayScrollbar) Detach() {
	if b.e != nil {
		b.e.unregisterOverlayBar(b)
	}
	b.fade.SetImmediate(0)
	b.e, b.onChange = nil, nil
	b.pinned, b.immed, b.enabled = false, false, false
}

// Snap immediately sets opacity to alpha (0..1) and stops any running fade or hold.
func (b *OverlayScrollbar) Snap(alpha float32) {
	b.fade.SetImmediate(alpha)
	if b.e != nil {
		b.e.unregisterOverlayBar(b)
	}
}

// Flash triggers a scroll flash (fade-in → quiet hold → fade-out).
func (b *OverlayScrollbar) Flash() {
	e := b.e
	if e == nil {
		return
	}
	b.enabled = true
	if e.prefs.AlwaysShowScrollbars || e.touch != nil && e.lastTouch {
		return
	}
	b.fade.Flash(e.barNow(), e.reduceMotion)
	e.registerOverlayBar(b)
	if b.fade.dur > 0 {
		e.barFading = true
		e.wake()
	}
	e.armBarFlash()
}

// Sync updates b's scrollability, edge-hover pin, and immediate-visible state,
// scheduling VSync ticks or the shared hold timer only while needed, and
// returns the current opacity (0..1).
func (b *OverlayScrollbar) Sync(enabled, pinned, immediate bool) float32 {
	b.enabled, b.pinned, b.immed = enabled, pinned, immediate
	if !enabled {
		b.Snap(0)
		return 0
	}
	e := b.e
	if e == nil {
		return b.fade.Opacity(time.Time{}, false)
	}
	if e.touch != nil && e.lastTouch {
		b.Snap(0)
		return 0
	}
	alpha, anim, wakeIn := b.fade.Sync(e.barNow(), pinned, immediate || e.prefs.AlwaysShowScrollbars, e.reduceMotion)
	switch {
	case anim:
		e.registerOverlayBar(b)
		e.barFading = true
		e.wake()
	case wakeIn > 0:
		e.registerOverlayBar(b)
		e.armBarFlash()
	default:
		e.unregisterOverlayBar(b)
	}
	return alpha
}

// Opacity returns b's current rendered opacity (0..1) without mutating state.
func (b *OverlayScrollbar) Opacity() float32 {
	if !b.enabled {
		return 0
	}
	e := b.e
	if e == nil {
		return b.fade.Opacity(time.Time{}, false)
	}
	if e.touch != nil && e.lastTouch {
		return 0
	}
	if b.immed || e.prefs.AlwaysShowScrollbars {
		return 1
	}
	return b.fade.Opacity(e.barNow(), e.reduceMotion)
}

// Active reports whether b is currently registered on the engine for animation or hold.
func (b *OverlayScrollbar) Active() bool { return b.active }

func (e *engine) registerOverlayBar(b *OverlayScrollbar) {
	if b.active {
		return
	}
	b.active = true
	e.overlayBars = append(e.overlayBars, b)
}

func (e *engine) unregisterOverlayBar(b *OverlayScrollbar) {
	if !b.active {
		return
	}
	b.active = false
	if i := slices.Index(e.overlayBars, b); i >= 0 {
		e.overlayBars = slices.Delete(e.overlayBars, i, i+1)
	}
	if len(e.barFlashes) == 0 && len(e.overlayBars) == 0 {
		if e.barFlashStop != nil {
			e.barFlashStop()
			e.barFlashStop = nil
		}
		e.barFading = false
	}
}

// barFlash tracks an overlay scroll bar's fade-in, scroll hold, and fade-out state.
type barFlash struct {
	id   nodeID
	gen  uint32
	fade ScrollbarFade
}

// barFlashBlocked reports whether id's scroll bars cannot animate: hidden on
// all axes or kept visible permanently.
func barFlashBlocked(xe *nodeExt) bool {
	if xe == nil {
		return true
	}
	b := xe.bars
	return b != nil && (b.hide&barHideAll != 0 || b.hide&(barHideX|barHideY) == barHideX|barHideY || b.keep)
}

func (e *engine) barNow() time.Time {
	if e.inFrame && !e.now.IsZero() {
		return e.now
	}
	return e.clock()
}

func (e *engine) ensureBarFlash(id nodeID) *barFlash {
	gen := e.n(id).gen
	for i := range e.barFlashes {
		if e.barFlashes[i].id == id && e.barFlashes[i].gen == gen {
			return &e.barFlashes[i]
		}
	}
	e.barFlashes = append(e.barFlashes, barFlash{id: id, gen: gen})
	return &e.barFlashes[len(e.barFlashes)-1]
}

// barsImmediate reports whether id's scroll bars are forced immediately full-opacity
// (kept, desktop AlwaysShowScrollbars, or currently dragged).
func (e *engine) barsImmediate(id nodeID, xe *nodeExt) bool {
	if e.touch != nil && e.lastTouch {
		return false
	}
	if xe != nil {
		if b := xe.bars; b != nil {
			if b.hide&barHideAll != 0 {
				return false
			}
			if b.keep {
				return true
			}
		}
	}
	if e.prefs.AlwaysShowScrollbars {
		return true
	}
	return e.barDrag.id != 0 && e.inside(e.barDrag.id, id)
}

// barsPinned reports whether the pointer is hovering id's scrollbar track strip.
func (e *engine) barsPinned(id nodeID, xe *nodeExt) bool {
	if e.touch != nil && e.lastTouch {
		return false
	}
	if xe != nil {
		if b := xe.bars; b != nil && b.hide&barHideAll != 0 {
			return false
		}
	}
	return e.barOver == id && e.barOverAxis != 0
}

// flashBars shows the overlay scroll bars of id with a smooth fade-in, holding
// for ScrollbarFlashHold after scrolling and then fading out. Continuous scrolls
// update the deadline in place with zero allocations.
func (e *engine) flashBars(id nodeID) {
	if e.suppressBarFlash || e.barDrag.id == id || e.prefs.AlwaysShowScrollbars || e.touch != nil && e.lastTouch {
		return
	}
	if barFlashBlocked(e.ext[id]) {
		return
	}
	n := e.n(id)
	if n.flags&flagRemoved != 0 {
		return
	}
	now := e.barNow()
	f := e.ensureBarFlash(id)
	f.fade.Flash(now, e.reduceMotion)
	e.mark(id, dirtyPaint)
	if f.fade.dur > 0 {
		e.barFading = true
	}
	e.armBarFlash()
}

// barHoverChanged updates id's fade target when the pointer enters or leaves
// its scrollbar track strip (macOS-style edge hover reveal). (Posse)
func (e *engine) barHoverChanged(id nodeID, over bool) {
	if id == 0 || int(id) >= len(e.nodes) || e.n(id).flags&flagRemoved != 0 {
		return
	}
	xe := e.ext[id]
	if e.prefs.AlwaysShowScrollbars || e.touch != nil && e.lastTouch || barFlashBlocked(xe) {
		e.mark(id, dirtyPaint)
		return
	}
	now := e.barNow()
	f := e.ensureBarFlash(id)
	alpha, anim, wakeIn := f.fade.Sync(now, over, e.barsImmediate(id, xe), e.reduceMotion)
	e.mark(id, dirtyPaint)
	if anim {
		e.barFading = true
	}
	if wakeIn > 0 {
		e.armBarFlash()
	} else if alpha <= 0 && !anim && !over {
		e.clearBarFlash(id)
	}
}

// barDragSnap snaps id's scrollbar opacity to 1 immediately when dragging starts.
func (e *engine) barDragSnap(id nodeID) {
	if id == 0 || int(id) >= len(e.nodes) || e.n(id).flags&flagRemoved != 0 {
		return
	}
	if e.prefs.AlwaysShowScrollbars || barFlashBlocked(e.ext[id]) {
		return
	}
	f := e.ensureBarFlash(id)
	f.fade.SetImmediate(1)
}

// armBarFlash schedules the single hold timer for the earliest pending
// overlay scroll bar flash that is quietly holding at full opacity.
func (e *engine) armBarFlash() {
	if e.barFlashStop != nil {
		e.barFlashStop()
		e.barFlashStop = nil
	}
	now := e.clock()
	var earliest time.Time
	for _, f := range e.barFlashes {
		if !f.fade.holdUntil.IsZero() && now.Before(f.fade.holdUntil) && (earliest.IsZero() || f.fade.holdUntil.Before(earliest)) {
			earliest = f.fade.holdUntil
		}
	}
	for _, b := range e.overlayBars {
		if !b.fade.holdUntil.IsZero() && now.Before(b.fade.holdUntil) && (earliest.IsZero() || b.fade.holdUntil.Before(earliest)) {
			earliest = b.fade.holdUntil
		}
	}
	if earliest.IsZero() {
		return
	}
	e.barFlashStop = e.schedule(max(earliest.Sub(now), 0), e.wakeBarFlashes)
}

// wakeBarFlashes runs when the earliest overlay scroll bar hold ends,
// starting fade-out (or hiding immediately under ReduceMotion).
func (e *engine) wakeBarFlashes() {
	e.barFlashStop = nil
	if e.prefs.AlwaysShowScrollbars || e.touch != nil && e.lastTouch {
		e.clearBarFlash(0)
		return
	}
	now := e.clock()
	kept := e.barFlashes[:0]
	var earliest time.Time
	for _, f := range e.barFlashes {
		if !e.alive(f.id, f.gen) {
			continue
		}
		xe := e.ext[f.id]
		if barFlashBlocked(xe) {
			continue
		}
		pinned := e.barsPinned(f.id, xe)
		immediate := e.barsImmediate(f.id, xe)
		alpha, anim, wakeIn := f.fade.Sync(now, pinned, immediate, e.reduceMotion)
		if anim {
			e.barFading = true
			e.mark(f.id, dirtyPaint)
		} else if alpha <= 0 {
			e.mark(f.id, dirtyPaint)
			continue
		}
		if wakeIn > 0 {
			at := now.Add(wakeIn)
			if earliest.IsZero() || at.Before(earliest) {
				earliest = at
			}
		}
		kept = append(kept, f)
	}
	e.barFlashes = kept

	notify := e.stepOverlayBars(now, &earliest)

	if !earliest.IsZero() {
		e.barFlashStop = e.schedule(max(earliest.Sub(now), 0), e.wakeBarFlashes)
	}
	if e.barFading {
		e.wake()
	}
	for _, fn := range notify {
		fn()
	}
}

func (e *engine) stepOverlayBars(now time.Time, earliest *time.Time) []func() {
	var notify []func()
	kept := e.overlayBars[:0]
	for _, b := range e.overlayBars {
		if !b.enabled {
			b.active = false
			continue
		}
		prev := b.fade.alpha
		alpha, anim, wakeIn := b.fade.Sync(now, b.pinned, b.immed, e.reduceMotion)
		if anim {
			e.barFading = true
		}
		if (anim || alpha != prev) && b.onChange != nil {
			notify = append(notify, b.onChange)
		}
		if wakeIn > 0 {
			at := now.Add(wakeIn)
			if earliest.IsZero() || at.Before(*earliest) {
				*earliest = at
			}
		}
		if anim || wakeIn > 0 {
			kept = append(kept, b)
		} else {
			b.active = false
		}
	}
	clear(e.overlayBars[len(kept):])
	e.overlayBars = kept
	return notify
}

// clearBarFlash drops the overlay scroll state of id (or all of them when
// id is 0) and cancels the hold timer once none remain.
func (e *engine) clearBarFlash(id nodeID) {
	for i := len(e.barFlashes) - 1; i >= 0; i-- {
		if id == 0 || e.barFlashes[i].id == id {
			e.barFlashes = slices.Delete(e.barFlashes, i, i+1)
		}
	}
	if id == 0 {
		for _, b := range e.overlayBars {
			b.active = false
		}
		clear(e.overlayBars)
		e.overlayBars = e.overlayBars[:0]
	}
	if len(e.barFlashes) == 0 && len(e.overlayBars) == 0 {
		if e.barFlashStop != nil {
			e.barFlashStop()
			e.barFlashStop = nil
		}
		e.barFading = false
	}
}

// tickBarFlashes advances all active overlay scroll bar fades to now: silent
// during a quiet hold (the hold timer wakes the frame when fading starts),
// repainting each frame only while fading in or out, and dropping settled
// hidden entries so idle windows do zero work.
func (e *engine) tickBarFlashes(now time.Time) {
	e.barFading = false
	if len(e.barFlashes) == 0 && len(e.overlayBars) == 0 {
		return
	}
	if e.prefs.AlwaysShowScrollbars || e.touch != nil && e.lastTouch {
		e.clearBarFlash(0)
		return
	}
	kept := e.barFlashes[:0]
	var earliest time.Time
	for _, f := range e.barFlashes {
		if !e.alive(f.id, f.gen) {
			continue
		}
		xe := e.ext[f.id]
		if barFlashBlocked(xe) {
			continue
		}
		prev := f.fade.alpha
		pinned := e.barsPinned(f.id, xe)
		immediate := e.barsImmediate(f.id, xe)
		alpha, anim, wakeIn := f.fade.Sync(now, pinned, immediate, e.reduceMotion)
		if anim || alpha != prev {
			e.mark(f.id, dirtyPaint)
		}
		if anim {
			e.barFading = true
		}
		if wakeIn > 0 {
			at := now.Add(wakeIn)
			if earliest.IsZero() || at.Before(earliest) {
				earliest = at
			}
		}
		// Keep entries that are still visible, animating, pinned, or holding.
		if alpha > 0 || anim || pinned || wakeIn > 0 {
			kept = append(kept, f)
		}
	}
	e.barFlashes = kept

	notify := e.stepOverlayBars(now, &earliest)

	if earliest.IsZero() {
		if e.barFlashStop != nil {
			e.barFlashStop()
			e.barFlashStop = nil
		}
	} else if e.barFlashStop == nil {
		e.barFlashStop = e.schedule(max(earliest.Sub(now), 0), e.wakeBarFlashes)
	}
	for _, fn := range notify {
		fn()
	}
}

// barFlashAlpha returns the animated opacity (0..1) of id's overlay scroll bar.
func (e *engine) barFlashAlpha(id nodeID) float32 {
	if len(e.barFlashes) == 0 {
		return 0
	}
	gen := e.n(id).gen
	now := e.barNow()
	for i := range e.barFlashes {
		f := &e.barFlashes[i]
		if f.id != id || f.gen != gen {
			continue
		}
		return f.fade.Opacity(now, e.reduceMotion)
	}
	return 0
}

// barFadeActive reports whether id currently has an active overlay scroll bar
// (visible, animating in/out, or holding after scroll).
func (e *engine) barFadeActive(id nodeID) bool {
	if len(e.barFlashes) == 0 {
		return false
	}
	gen := e.n(id).gen
	now := e.barNow()
	for i := range e.barFlashes {
		f := &e.barFlashes[i]
		if f.id != id || f.gen != gen {
			continue
		}
		return f.fade.Active(now, e.reduceMotion)
	}
	return false
}

// barAlpha returns the effective rendered opacity (0..1) of id's overlay scroll bar.
func (e *engine) barAlpha(id nodeID, xe *nodeExt) float32 {
	if e.touch != nil && e.lastTouch {
		return 0
	}
	if xe != nil {
		if b := xe.bars; b != nil && b.hide&barHideAll != 0 {
			return 0
		}
	}
	if e.barsImmediate(id, xe) {
		return 1
	}
	if a := e.barFlashAlpha(id); a > 0 {
		return a
	}
	return 0
}
