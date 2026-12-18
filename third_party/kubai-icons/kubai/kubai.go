// Package kubai is Kubai Icons for MyGo native UI: 3,100+ layered, colour-derived icons that move on hover, drawn by MyGo itself.
//
// Each icon is a function returning a shared *Icon; View shows it in a view, animating on hover:
//
//	ui.Row().Style(style.Gap(8)).Children(func() {
//		kubai.Folder().View(kubai.Options{Size: 24, Color: style.Palette.Accent})
//		ui.Text("Documents")
//	})
//
// The icons are generated from kubai087/kubai-icons (MIT) by packages/go/generate.mjs, which renders every icon with upstream's own code at keyframes along its motion. Unused icons are left out of the executable.
package kubai

import (
	"image"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Variant is the look of an icon.
type Variant uint8

const (
	// Color is the default look: the accent at full strength, with white marks.
	Color Variant = iota
	// Soft is the clear look: fills lifted toward white, outlines a step deeper, white marks turned deep.
	Soft
)

// Options says how View shows an icon. The zero value is a 24 DIP icon in the default blue that moves when the pointer is over it.
type Options struct {
	// Size is the side of the icon's canvas in DIPs; 24 when 0. The shadow reaches a little past it.
	Size float32
	// Color is the accent every colour of the icon derives from; DefaultColor when zero. Supports themed style.Color tokens.
	Color style.Color
	// Variant is Color or Soft.
	Variant Variant
	// BadgeColor is the ink of a corner badge's disc; each badge's dark grey when zero.
	BadgeColor style.Color
	// SemanticBadge inks a corner badge in its own meaning's colour, green for add and red for remove, over BadgeColor.
	SemanticBadge bool
	// Hovered plays the hover motion as if the pointer were over the icon.
	Hovered bool
	// HoveredFunc optionally supplies hover state on paint without rebuilding the element.
	HoveredFunc func() bool
	// Still keeps the icon at rest whatever the pointer does; Hovered still moves it.
	Still bool
	// Active is the toggled state of an icon a click toggles (Icon.Tap), such as a saved bookmark. Icons that do not toggle ignore it.
	Active bool
	// NoShadow leaves out the drop shadow.
	NoShadow bool
	// Label names the icon for assistive technology; without one it is a decoration it does not see.
	Label string
}

// Motion is the curve every icon moves along, upstream's 460 ms on cubic-bezier(.22, 1, .36, 1).
// Configure package-level vars (Motion, DefaultColor, CacheMax, BitmapMax) only during startup before rendering.
var Motion = ui.Animation{Duration: 460 * time.Millisecond, Ease: ui.CubicBezier(0.22, 1, 0.36, 1)}

// Icon is one icon. Icon functions return the same *Icon each time; it is safe to use from any goroutine.
type Icon struct {
	name      string
	tone      string
	tap       bool
	templates []template
	tracks    []track

	mu           sync.Mutex
	cache        map[frameKey]*ui.SVG
	fills        map[fillKey]*template
	bitmaps      map[bitmapKey]*ui.Bitmap
	activeMovers int
}

// Name is the icon's upstream id, such as "folder-plus".
func (ic *Icon) Name() string { return ic.name }

// Tap reports whether a click toggles the icon (see Options.Active).
func (ic *Icon) Tap() bool { return ic.tap }

// Tone is the semantic colour of the icon's corner badge as a hex string, or "" when it has none.
func (ic *Icon) Tone() string { return ic.tone }

// Canvas geometry: icons are drawn on a 31-unit canvas whose viewBox is 0 -3 31 31, and rendered with room for the shadow round it, as upstream's standalone SVGs are.
const (
	canvas = 31
	pad    = 2.5
	side   = canvas + 2*pad
)

const svgHead = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-2.5 -5.5 36 36" width="36" height="36" fill="none">`

type frameKey struct {
	p    paint
	v, a uint16
	out  bool
}

// CacheMax bounds cached SVG frames and filled templates per icon.
var CacheMax = 32

func newFrameKey(p paint, v, a float64, out bool) frameKey {
	return frameKey{p: p, v: uint16(v*1024 + 0.5), a: uint16(a*1024 + 0.5), out: out}
}

// frame renders the icon at hover progress v and toggle progress a, both 0 to 1, on its way out (back to rest) or in.
func (ic *Icon) frame(p paint, v, a float64, out bool) *ui.SVG {
	k := newFrameKey(p, v, a, out)
	ic.mu.Lock()
	s := ic.cache[k]
	ic.mu.Unlock()
	if s != nil {
		return s
	}
	s = ui.MustParseSVG([]byte(svgHead + whole(ic.markup(p, k)) + "</svg>"))
	ic.mu.Lock()
	if ic.cache == nil || len(ic.cache) >= CacheMax {
		ic.cache = make(map[frameKey]*ui.SVG)
	}
	ic.cache[k] = s
	ic.mu.Unlock()
	return s
}

// markup writes the markup of the pose k names, layer markers included.
func (ic *Icon) markup(p paint, k frameKey) string {
	v, a := float64(k.v)/1024, float64(k.a)/1024
	ps := ic.pose(v, 0, k.out)
	if ic.tap && a > 0 {
		pa := ic.pose(v, 1, k.out)
		switch {
		case a >= 1:
			ps = pa
		case pa.t == ps.t:
			ps = pose{t: ps.t, slots: lerp(ps.slots, pa.slots, a)}
		case a >= 0.5:
			ps = pa
		}
	}
	return ic.filled(p, ps.t).render(ps.slots)
}

// A layerSVG is one layer of a pose (see layer), drawn on its own.
type layerSVG struct {
	svg    *ui.SVG
	shadow bool
}

// layers returns the non-empty layers of a pose, in drawing order, each a document with the pose's definitions.
func (ic *Icon) layers(p paint, k frameKey) []layerSVG {
	defs, ls := splitLayers(ic.markup(p, k))
	out := make([]layerSVG, 0, len(ls))
	for _, l := range ls {
		if l.body == "" {
			continue
		}
		out = append(out, layerSVG{ui.MustParseSVG([]byte(svgHead + defs + l.body + "</svg>")), l.shadow})
	}
	return out
}

type bitmapKey struct {
	frameKey
	px     int
	shadow bool
}

// BitmapMax bounds the bitmaps an icon keeps (lowered from upstream 96 to protect Metal phys_footprint).
var BitmapMax = 16

// cached returns the bitmap of k if the icon keeps it.
func (ic *Icon) cached(k bitmapKey) *ui.Bitmap {
	ic.mu.Lock()
	defer ic.mu.Unlock()
	return ic.bitmaps[k]
}

// Drawing new bitmaps is the work a switch of colour, look or size brings to every icon on screen at once. budget spreads it over frames keyed by the painter's frame timestamp (pt.Now()) so both real windows and virtual-clock tests behave deterministically.
var budget struct {
	mu       sync.Mutex
	frameNow time.Time
	spent    time.Duration
}

// budgetPerFrame is how long one frame may spend rasterising bitmaps before deferring remaining animated icons.
var budgetPerFrame = 8 * time.Millisecond

func overBudget(frameNow time.Time) bool {
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if !frameNow.Equal(budget.frameNow) {
		budget.frameNow, budget.spent = frameNow, 0
	}
	return budget.spent >= budgetPerFrame
}

func spend(frameNow time.Time, d time.Duration) {
	budget.mu.Lock()
	if !frameNow.Equal(budget.frameNow) {
		budget.frameNow, budget.spent = frameNow, 0
	}
	budget.spent += d
	budget.mu.Unlock()
}

// bitmap returns the icon drawn at a moment of its motion, px device pixels square for the padded box, with its drop shadow unless shadow is false. As upstream, the shadow is cast by the parts it marks, each part's shadow falling under that part and over what is drawn before it: the layers of the pose are drawn one by one, a shadowed layer over its own shadow. Drawing an icon as one bitmap, rather than an SVG over a blurred one, keeps a screen of icons to one texture each, with no offscreen pass a frame per icon.
func (ic *Icon) bitmap(p paint, v, a float64, out bool, px int, shadow bool) *ui.Bitmap {
	k := bitmapKey{newFrameKey(p, v, a, out), px, shadow}
	ic.mu.Lock()
	b := ic.bitmaps[k]
	ic.mu.Unlock()
	if b != nil {
		return b
	}
	var img *image.RGBA
	if shadow {
		// Upstream's shadow: the part's silhouette moved down 2 units and blurred by 2, in a light tint of the accent at 21% opacity.
		u := float64(px) / side
		c := parseHex(tint("#8AB6FF", p.c))
		img = image.NewRGBA(image.Rect(0, 0, px, px))
		for _, l := range ic.layers(p, k.frameKey) {
			li := l.svg.Image(px, px, nil)
			if l.shadow {
				shadowOnto(img, li, c, 2*u, 2*u, 0.21)
			}
			over(img, li)
		}
	} else {
		img = ic.frame(p, v, a, out).Image(px, px, nil)
	}
	b = ui.NewBitmap(img)
	ic.mu.Lock()
	if ic.bitmaps == nil || len(ic.bitmaps) >= BitmapMax {
		ic.bitmaps = make(map[bitmapKey]*ui.Bitmap)
	}
	ic.bitmaps[k] = b
	ic.mu.Unlock()
	return b
}

// filled returns template t with its colours resolved for p. Colour tokens sit wholly in the text between numbers, so each piece is filled on its own.
func (ic *Icon) filled(p paint, t int) *template {
	k := fillKey{p, t}
	ic.mu.Lock()
	defer ic.mu.Unlock()
	if f := ic.fills[k]; f != nil {
		return f
	}
	src := &ic.templates[t]
	f := &template{Text: make([]string, len(src.Text)), Refs: src.Refs}
	for i, s := range src.Text {
		f.Text[i] = p.fill(s)
	}
	if ic.fills == nil || len(ic.fills) >= CacheMax {
		ic.fills = make(map[fillKey]*template)
	}
	ic.fills[k] = f
	return f
}

type fillKey struct {
	p paint
	t int
}

// pose finds the track of the toggle state, preferring the one that plays back to rest when out.
func (ic *Icon) pose(v float64, active float64, out bool) pose {
	var pick *track
	for i := range ic.tracks {
		tr := &ic.tracks[i]
		if tr.Active != (active >= 1) {
			continue
		}
		if pick == nil || tr.Out == out {
			pick = tr
		}
	}
	return pick.at(v)
}

func (ic *Icon) paint(o Options, theme *ui.Theme) paint {
	accent := o.Color
	if !accent.IsSet() {
		accent = DefaultColor
	} else if theme != nil && accent.Themed() {
		accent = theme.Resolve(accent)
	}
	badge := ""
	switch {
	case o.SemanticBadge && ic.tone != "":
		badge = ic.tone
	case o.BadgeColor.IsSet():
		bc := o.BadgeColor
		if theme != nil && bc.Themed() {
			bc = theme.Resolve(bc)
		}
		badge = hexOf(bc)
	}
	return newPaint(colorRGB(accent), o.Variant == Soft, badge)
}

func hexOf(c style.Color) string { return colorRGB(c).hex() }

// SVG returns the icon as an SVG in its own colours, at rest or at the end of its hover, without the shadow (MyGo does not draw SVG filters): for ui.Image, a menu or a tray icon. Its viewBox has room for the shadow round the 31-unit canvas, so the artwork fills about 86% of it.
func (ic *Icon) SVG(o Options, hovered bool) *ui.SVG {
	v := 0.0
	if hovered {
		v = 1
	}
	a := 0.0
	if o.Active {
		a = 1
	}
	var theme *ui.Theme
	if o.Color.Themed() || o.BadgeColor.Themed() {
		if ui.InWindow() {
			theme = ui.Current().Theme()
		}
		if theme == nil {
			theme = ui.LightTheme()
		}
	}
	return ic.frame(ic.paint(o, theme), v, a, false)
}

func (ic *Icon) beginMover() {
	ic.mu.Lock()
	ic.activeMovers++
	ic.mu.Unlock()
}

func (ic *Icon) endMover() {
	ic.mu.Lock()
	if ic.activeMovers > 0 {
		ic.activeMovers--
	}
	shouldPrune := ic.activeMovers == 0
	if shouldPrune {
		ic.pruneTransientLocked()
	}
	ic.mu.Unlock()
}

// View shows the icon, o.Size DIPs square, moving on hover (MyGo v1 API).
func (ic *Icon) View(o Options) ui.Element {
	size := o.Size
	if size <= 0 {
		size = 24
	}
	box := ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Role(ui.RoleImage)
	if o.Label != "" {
		box = box.Label(o.Label)
	}
	var hover motion
	var active *motion
	if ic.tap {
		active = &motion{}
	}
	var last *ui.Bitmap
	inited := false
	inMover := false
	ui.OnCleanup(func() {
		if inMover {
			inMover = false
			ic.endMover()
		}
		last = nil
	})
	return box.Draw(func(pt *ui.Painter, r ui.Rect) {
		now := pt.Now()
		still := pt.ReduceMotion()
		var hovered bool
		switch {
		case o.Hovered:
			hovered = true
		case o.HoveredFunc != nil:
			hovered = o.HoveredFunc()
		case !o.Still:
			hovered = pt.Hovered()
		}
		if !inited {
			inited = true
			hover = newMotion(b2f(hovered), now)
			if active != nil {
				*active = newMotion(b2f(o.Active), now)
			}
		} else {
			hover.toward(b2f(hovered), now, still)
			if active != nil {
				active.toward(b2f(o.Active), now, still)
			}
		}
		p := ic.paint(o, pt.Theme())
		moving := ic.draw(pt, r, p, &hover, active, !hovered, !o.NoShadow, &last)
		if moving && !inMover {
			inMover = true
			ic.beginMover()
		} else if !moving && inMover {
			inMover = false
			// 动画抵达终态后释放中间帧位图与 SVG，防止 Metal 纹理常驻推高 phys_footprint。
			ic.endMover()
		}
	})
}

// motionSteps is how many steps a motion's frames take from rest to the end of the hover: under a pixel apart even at 112 DIPs, and few enough for an icon's bitmaps to hold every step of the frames a motion shows (bitmapMax).
const motionSteps = 64

// motion is a value going along Motion to 0 or 1, rest or the end of the hover, which the painter reads at the time of the frame it paints. A moving icon so asks only to be painted again (Painter.AnimationFrame), not for the view to be built again as an animated value of the view does: an icon playing costs a frame of its own drawing, however much else the window holds. A new target on the way takes over from where the value is, over the whole curve, as ui.Element.AnimateTo does.
type motion struct {
	from, to float64
	start    time.Time
}

func newMotion(to float32, now time.Time) motion {
	return motion{from: float64(to), to: float64(to), start: now}
}

// toward heads for to from where the value is now; still, as when the system asks for less motion, puts it there at once.
func (m *motion) toward(to float32, now time.Time, still bool) {
	switch t := float64(to); {
	case still:
		m.from, m.to, m.start = t, t, now
	case t != m.to:
		m.from, m.to, m.start = m.at(now), t, now
	}
}

// at returns the value at now, and moving whether it is still on its way.
func (m *motion) at(now time.Time) float64 {
	v, _ := m.moving(now)
	return v
}

func (m *motion) moving(now time.Time) (float64, bool) {
	if m.from == m.to || Motion.Duration <= 0 {
		return m.to, false
	}
	t := float32(now.Sub(m.start)) / float32(Motion.Duration)
	if t >= 1 {
		return m.to, false
	}
	ease := Motion.Ease
	if ease == nil {
		ease = ui.EaseOut
	}
	return m.from + (m.to-m.from)*float64(ease(max(t, 0))), true
}

// draw paints the icon's bitmap over the box it is given, the padded square round it where the shadow falls, at the display's resolution, and reports whether animation is still in progress.
func (ic *Icon) draw(pt *ui.Painter, r ui.Rect, p paint, hover, active *motion, out, shadow bool, last **ui.Bitmap) bool {
	now := pt.Now()
	v, moving := hover.moving(now)
	a := 0.0
	if active != nil {
		var on bool
		a, on = active.moving(now)
		moving = moving || on
	}
	if moving {
		pt.AnimationFrame()
		// The frames of a motion come in steps of motionSteps, so that a motion playing again finds the bitmaps it drew the time before.
		v, a = math.Round(v*motionSteps)/motionSteps, math.Round(a*motionSteps)/motionSteps
	}
	unit := r.W / canvas
	full := side * unit
	px := int(math.Ceil(float64(full * pt.Scale())))
	dst := ui.Rect{X: r.X - pad*unit, Y: r.Y - pad*unit, W: full, H: full}
	b := ic.cached(bitmapKey{newFrameKey(p, v, a, out), px, shadow})
	if b == nil {
		// 首帧静息态尚无兜底位图时绝不跳过光栅化，防止离屏或高负载首帧空白。
		if (*last != nil || moving) && overBudget(now) {
			if *last != nil {
				pt.Image(*last, dst, ui.Contain)
			}
			pt.RepaintAfter(time.Millisecond)
			return true
		}
		start := time.Now()
		b = ic.bitmap(p, v, a, out, px, shadow)
		spend(now, time.Since(start))
	}
	*last = b
	pt.Image(b, dst, ui.Contain)
	return moving
}

func b2f(b bool) float32 {
	if b {
		return 1
	}
	return 0
}

// String returns the icon's name.
func (ic *Icon) String() string { return "kubai." + strconv.Quote(ic.name) }

func (ic *Icon) pruneTransientLocked() {
	for k := range ic.bitmaps {
		if (k.v > 0 && k.v < 1024) || (k.a > 0 && k.a < 1024) {
			delete(ic.bitmaps, k)
		}
	}
	for k := range ic.cache {
		if (k.v > 0 && k.v < 1024) || (k.a > 0 && k.a < 1024) {
			delete(ic.cache, k)
		}
	}
}

// PruneTransient drops intermediate animation bitmaps (0 < v < 1 or 0 < a < 1), keeping only resting/hovered end frames.
func (ic *Icon) PruneTransient() {
	ic.mu.Lock()
	ic.pruneTransientLocked()
	ic.mu.Unlock()
}

// TransientCount returns the number of intermediate animation bitmaps currently cached on this icon.
func (ic *Icon) TransientCount() int {
	ic.mu.Lock()
	defer ic.mu.Unlock()
	n := 0
	for k := range ic.bitmaps {
		if (k.v > 0 && k.v < 1024) || (k.a > 0 && k.a < 1024) {
			n++
		}
	}
	return n
}

// CacheStats returns the number of cached bitmaps and parsed SVGs on this icon (for benchmark diagnostics).
func (ic *Icon) CacheStats() (bitmaps, svgs int) {
	ic.mu.Lock()
	defer ic.mu.Unlock()
	return len(ic.bitmaps), len(ic.cache)
}
