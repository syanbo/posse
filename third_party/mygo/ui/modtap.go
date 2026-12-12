package ui

import "time"

// modTap tells a modifier key tapped on its own, pressed and let go with no
// other key or pointer press between, and counts two taps of the same one in
// a row, as an IDE opens its search on Shift tapped twice. (Posse)
type modTap struct {
	down    Modifiers // the one modifier held alone now, 0 when this press counts no more
	downAt  time.Time
	last    Modifiers // the modifier of the tap before, waiting for a second
	lastAt  time.Time
	double  Modifiers
	doubles uint64
}

const (
	modTapHold = 350 * time.Millisecond // longest a tap holds the key
	modTapGap  = 450 * time.Millisecond // longest between the two taps
)

func (e *engine) modTapChange(prev, mods Modifiers) {
	t := &e.modTap
	now := e.clock()
	switch {
	case prev == 0 && mods != 0 && mods&(mods-1) == 0:
		t.down, t.downAt = mods, now
	case mods == 0 && t.down != 0 && prev == t.down && now.Sub(t.downAt) <= modTapHold:
		if t.last == t.down && now.Sub(t.lastAt) <= modTapGap {
			t.double, t.doubles, t.last = t.down, t.doubles+1, 0
			e.changed(e.doubleTapSig)
		} else {
			t.last, t.lastAt = t.down, now
		}
		t.down = 0
	default:
		t.down, t.last = 0, 0
	}
}

// modTapCancel forgets the taps so far: a key or a pointer press came between.
func (e *engine) modTapCancel() { e.modTap.down, e.modTap.last = 0, 0 }

// DoubleTap returns the modifier tapped twice on its own last, and how many
// such double taps there have been. Reading it in a binding, memo or effect
// runs it again when a new double tap occurs. (Posse)
func (c *Context) DoubleTap() (Modifiers, uint64) {
	readWindowValue(&c.e.doubleTapSig)
	return c.e.modTap.double, c.e.modTap.doubles
}
