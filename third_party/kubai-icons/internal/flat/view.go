package flat

import (
	"bytes"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type color = style.Color

var defaultBlue = style.Hex("#5A76F2")

// CacheSVG caches the last parsed *ui.SVG per view instance to avoid re-parsing static frames.
// Configure only during startup before rendering.
var CacheSVG = true

func rgb(c color) (int, int, int) { return int(c.R), int(c.G), int(c.B) }

func hex(c color) string { r, g, b := rgb(c); return fmt.Sprintf("#%02X%02X%02X", r, g, b) }

// Trigger drives one-shot icon animations (such as on click/press) across View rebuilds
// without replaying on unrelated redraws or hover passes.
type Trigger struct {
	mu        sync.Mutex
	seq       uint64
	playedSeq uint64
	player    Player
}

// Fire schedules one full animation cycle from the start on the next paint.
func (t *Trigger) Fire() {
	t.mu.Lock()
	t.seq++
	t.mu.Unlock()
}

func (t *Trigger) frame(ic *Icon, v Variant, sw float64, reduceMotion bool, now time.Time, paint Paint) ([]byte, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.player.s == nil {
		t.player.Set(ic, v, sw, false, true, now)
	}
	if t.seq != t.playedSeq {
		t.playedSeq = t.seq
		if reduceMotion {
			t.player.Set(ic, v, sw, false, true, now)
		} else {
			t.player.Set(ic, v, sw, false, true, now)
			t.player.Set(ic, v, sw, true, false, now)
			// Line icons (including looping ones) disarm immediately so they play exactly one full cycle and rest.
			if t.player.s != nil && t.player.s.at != nil {
				t.player.Set(ic, v, sw, false, false, now)
			}
		}
	} else if reduceMotion && t.player.running {
		t.player.Set(ic, v, sw, false, true, now)
	} else {
		// Ensure variant/stroke width updates take effect cleanly if options changed without a new Fire.
		w := StrokeWidth(sw)
		if t.player.s != ic.scene(v, w) || t.player.width != w {
			t.player.Set(ic, v, sw, false, true, now)
		}
	}
	return t.player.Frame(now, paint)
}

type Options struct {
	Size float32
	// Color is a line icon's lines (black by default) or a two-tone icon's accent (#5A76F2 by default).
	Color style.Color
	// HoverColor optionally overrides Color while hovered (useful for muted sidebar icons that brighten on hover).
	HoverColor style.Color
	// Light is the light tone: a two-tone icon's body, and the light parts of a LineDuo line icon. By default it is mixed toward the active theme background.
	Light style.Color
	// FillColor is the tone a SolidTint line icon fills its areas with. By default it is mixed toward the active theme background.
	FillColor style.Color
	// BadgeColor is the corner badge (a plus, a check, a slash...). By default it takes Color.
	BadgeColor style.Color
	// SemanticBadge inks a line icon's corner badge in its own meaning's color, green for add and red for remove, over BadgeColor.
	SemanticBadge bool
	// Variant is how a line icon is drawn: Outline by default.
	Variant Variant
	// StrokeWidth is a line icon's stroke width: any width above 0, 2 by default.
	StrokeWidth float64
	// Fill is the same as Variant: Fill, kept for older code.
	Fill           bool
	Hovered, Still bool
	HoveredFunc    func() bool
	// Trigger, when non-nil, switches animation from hover-driven to one-shot Trigger.Fire() driven;
	// Hovered/HoveredFunc then only controls HoverColor brightening without playing motion.
	Trigger *Trigger
	Label   string
}

func resolveColor(c style.Color, theme *ui.Theme) style.Color {
	if theme != nil && c.IsSet() && c.Themed() {
		return theme.Resolve(c)
	}
	return c
}

func (o Options) resolved(ic *Icon, theme *ui.Theme) Options {
	if theme == nil {
		if o.Color.Themed() || o.Light.Themed() || o.FillColor.Themed() || o.BadgeColor.Themed() {
			if ui.InWindow() {
				theme = ui.Current().Theme()
			}
			if theme == nil {
				theme = ui.LightTheme()
			}
		} else {
			return o
		}
	}
	o.Color = resolveColor(o.Color, theme)
	o.Light = resolveColor(o.Light, theme)
	o.FillColor = resolveColor(o.FillColor, theme)
	o.BadgeColor = resolveColor(o.BadgeColor, theme)
	// 未显式指定 Light / FillColor 时向当前主题背景混色，避免深色主题下向纯白混色造成明度反转。
	if bg := theme.Resolve(style.Palette.Background); bg.IsSet() {
		isLine := len(ic.scenes) > 0 && ic.scenes[0].V != ""
		ink := o.Color
		if !ink.IsSet() {
			if isLine {
				ink = theme.Resolve(style.Palette.Text)
			} else {
				ink = defaultBlue
			}
		}
		if !o.Light.IsSet() {
			if isLine {
				o.Light = ink.Mix(bg, 0.58)
			} else {
				o.Light = ink.Mix(bg, 0.60)
			}
		}
		if isLine && !o.FillColor.IsSet() {
			o.FillColor = ink.Mix(bg, 0.80)
		}
	}
	return o
}

func (ic *Icon) SVG(o Options, hovered bool) *ui.SVG {
	var p Player
	p.Set(ic, o.variant(), o.StrokeWidth, hovered, true, time.Time{})
	if hovered && o.HoverColor.IsSet() {
		o.Color = o.HoverColor
	}
	var theme *ui.Theme
	if ui.InWindow() {
		theme = ui.Current().Theme()
	}
	if theme == nil && (o.Color.Themed() || o.Light.Themed() || o.FillColor.Themed() || o.BadgeColor.Themed()) {
		theme = ui.LightTheme()
	}
	svg, _ := p.Frame(time.Time{}, ic.paint(o.resolved(ic, theme)))
	return ui.MustParseSVG(svg)
}

func (ic *Icon) View(o Options) ui.Element {
	size := o.Size
	if size <= 0 {
		size = 24
	}
	box := ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Role(ui.RoleImage)
	if o.Label != "" {
		box = box.Label(o.Label)
	}
	var p Player
	var lastRaw []byte
	var lastParsed *ui.SVG
	var animBmp *ui.Bitmap
	var animPx int
	inited := false
	ui.OnCleanup(func() {
		animBmp = nil
		animPx = 0
		lastParsed = nil
		lastRaw = nil
	})
	return box.Draw(func(pt *ui.Painter, r ui.Rect) {
		now := pt.Now()
		var hovered bool
		switch {
		case o.Hovered:
			hovered = true
		case o.HoveredFunc != nil:
			hovered = o.HoveredFunc()
		case !o.Still:
			hovered = pt.Hovered()
		}
		drawOpts := o
		if hovered && o.HoverColor.IsSet() {
			drawOpts.Color = o.HoverColor
		}
		var svg []byte
		var more bool
		if o.Trigger != nil {
			// Ensure scenes are decoded before resolving theme-mixed Light/FillColor.
			ic.scene(o.variant(), StrokeWidth(o.StrokeWidth))
			paint := ic.paint(drawOpts.resolved(ic, pt.Theme()))
			svg, more = o.Trigger.frame(ic, o.variant(), o.StrokeWidth, pt.ReduceMotion(), now, paint)
		} else {
			still := pt.ReduceMotion()
			if !inited {
				// 首帧挂载时直接对齐当前悬停态，避免父视图因 markDirty/切换重建时重播悬停动画。
				inited = true
				still = true
			}
			p.Set(ic, o.variant(), o.StrokeWidth, hovered, still, now)
			paint := ic.paint(drawOpts.resolved(ic, pt.Theme()))
			svg, more = p.Frame(now, paint)
		}
		if more {
			pt.AnimationFrame()
		}
		var parsed *ui.SVG
		if CacheSVG && lastParsed != nil && bytes.Equal(lastRaw, svg) {
			parsed = lastParsed
		} else {
			parsed = ui.MustParseSVG(svg)
			if CacheSVG {
				lastRaw = append(lastRaw[:0], svg...)
				lastParsed = parsed
			}
		}
		if more {
			// 动画帧复用单个每视图 Bitmap 原地覆写，避免每帧新建 *svg.Doc 在闲置窗口滞留过渡 Metal 纹理。
			px := max(int(math.Ceil(float64(max(r.W, r.H)*pt.Scale()))), 1)
			img := parsed.Image(px, px, nil)
			if animBmp != nil && animPx == px {
				animBmp.Update(img)
			} else {
				animBmp = ui.NewBitmap(img)
				animPx = px
			}
			pt.Image(animBmp, r, ui.Contain)
			return
		}
		if animBmp != nil {
			animBmp = nil
			animPx = 0
		}
		pt.Image(parsed, r, ui.Contain)
	})
}
