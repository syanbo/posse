package terminal

import (
	"math"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/internal/l10n"
	"github.com/egoist/mygo/plugins/terminal/internal/vt"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

// View shows the terminal in a window of native UI, and takes its keyboard
// input once it has the focus, which a click gives it. Size it like any
// element, with its Style (s.Width(s.Fill), or s.Grow); its size sets the
// terminal's, in cells of the font. A terminal shows in one view at a
// time.
//
// The view is retained: the program's output, the keys and the pointer
// change the terminal, and the view paints again only the rows that
// changed, the cursor's and those of the selection, the search and the
// link under the pointer. Each row of the grid is an element of its own.
//
// A key goes, in order, to Options.OnKey, to the terminal's keybinds
// (Options.Keybinds, over DefaultKeybinds: Command+C and Command+V copy
// and paste on macOS, as do Control+Shift+C and Control+Shift+V
// elsewhere), and to the program; the keys it leaves go on to the
// window's shortcuts. Other Command keys on macOS never reach the program,
// and go to the app's shortcuts, but for one a performable keybind leaves.
// The Edit menu's roles copy, paste and select all too; its Copy is
// enabled only with a selection, or for Command+C bound as a performable
// copy, which the menu takes on macOS. The wheel scrolls the scrollback unless the program
// takes the mouse, and zooms with Control held (Command on macOS;
// Options.OnZoom). A sideways wheel goes to a program that takes the
// mouse, and otherwise on to the handlers and scroll containers around
// the view, as the terminal has nothing to scroll sideways. Hold Shift to
// select while a program takes the mouse, and Command (Control elsewhere)
// to underline a link and open it on click: a hyperlink (OSC 8), a URL
// printed as text, or a file path with Options.OpenLink. Alt+click
// (Option+click on macOS) on the input of a shell's prompt moves the
// shell's cursor there, when the shell marks its prompt (OSC 133).
func View(t *Terminal) ui.Element {
	c := ui.Current()
	v := t.viewOf(c)
	// What this view asks frames with. A view made again, as its place in
	// the layout changes, takes the same state (viewOf) before the old one
	// is cleaned up: the old one's cleanup must not stop the new one.
	draw := t.draw.Load()
	// A terminal's grid is left to right in a right-to-left interface too:
	// the view places its cells itself.
	root := ui.Box().BaseStyle(style.Overflow(style.Clip)).Label("Terminal")
	v.root = root
	root.Draw(v.paintRoot)
	root.TextClient(v)
	root.OnKey(v.keyDown)
	root.OnFocus(v.focus)
	root.OnPointer(func(ev ui.PointerEvent) {
		v.input(ptrEvent{kind: ev.Kind, x: ev.X, y: ev.Y, button: ev.Button, mods: ev.Mods})
	})
	root.OnPointerMove(func(x, y float32) {
		v.input(ptrEvent{kind: ui.PointerMove, x: x, y: y, button: -1, mods: c.Modifiers()})
	})
	root.OnHover(v.hovered)
	root.OnScroll(v.scroll)
	// A drawn menu can rebuild while it is open. Only the first build
	// after a press can send the click or act on it.
	var menuPress bool
	root.OnMenuPress(func(ui.Point) { menuPress = true })
	root.ContextMenu(func(m *ui.Menu) {
		press := menuPress
		menuPress = false
		v.menu(m, press)
	})
	root.OnFileDrop(func(files []string) {
		if on := t.opts.OnDrop; on == nil || !on(files) {
			t.dropFiles(files)
		}
	})
	root.Children(func() {
		ui.For(v.rowList, func(y int) int { return y }, func(y int) {
			el := ui.Box().BaseStyle(cover).Draw(func(p *ui.Painter, r ui.Rect) { v.drawRow(p, y, r) })
			v.setRow(y, el)
			ui.OnCleanup(func() { v.setRow(y, ui.Element{}) })
		})
		v.overlay = ui.Box().BaseStyle(cover).Draw(v.drawOverlay)
		ui.Dynamic(v.prompt)
	})
	ui.OnCleanup(func() {
		if v.root == root {
			v.resetPointer()
			v.reportHover(hoveredLink{})
		}
		if t.draw.CompareAndSwap(draw, nil) {
			v.stopTimers()
		}
	})
	v.invalidate()
	return root
}

// cover is the style of the rows and the overlay: each covers the view,
// and paints only its part.
var cover = style.Of(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Width(style.Fill), style.Height(style.Fill))

// ptrEvent is a press, move, release or cancel over the view:
// button -1 for a move with none pressed.
type ptrEvent struct {
	kind   ui.PointerEventKind
	x, y   float32
	button int
	mods   ui.Modifiers
}

// pointerShape is the pointer over the grid, as Ghostty shows it: the
// shape the program asked for (OSC 22), the I-beam until it asks; the
// arrow once it takes the mouse, and the I-beam again once it leaves it,
// until it asks for another; and the I-beam while Shift is held over a
// program that takes the mouse, as Shift selects then.
func (v *view) pointerShape(term *vt.Terminal, mods ui.Modifiers) style.CursorShape {
	if v.t.ReadOnly() { // Posse: 查看端的鼠标始终用于选择文字。
		return style.CursorText
	}
	asked := term.MouseShape()
	if tracking := term.MouseTracking(); tracking != v.tracking {
		v.tracking, v.modeOSC, v.modeShape = tracking, asked, shapeText
		if tracking {
			v.modeShape = shapeDefault
		}
	}
	if v.tracking && mods&ui.Shift != 0 {
		return style.CursorText
	}
	shape := asked
	if asked == v.modeOSC {
		shape = v.modeShape
	}
	return cursorOf(shape)
}

// Ghostty's pointer shapes (GhosttyMouseShape), as OSC 22 names them.
const (
	shapeDefault = 0
	shapeText    = 8
)

// cursorOf returns the pointer for a Ghostty pointer shape: the nearest
// one the platform has, or the arrow.
func cursorOf(shape int) style.CursorShape {
	shapes := [...]style.CursorShape{
		style.CursorDefault,      // default
		style.CursorContextMenu,  // context-menu
		style.CursorHelp,         // help
		style.CursorPointer,      // pointer
		style.CursorProgress,     // progress
		style.CursorWait,         // wait
		style.CursorCell,         // cell
		style.CursorCrosshair,    // crosshair
		style.CursorText,         // text
		style.CursorVerticalText, // vertical-text
		style.CursorAlias,        // alias
		style.CursorCopy,         // copy
		style.CursorMove,         // move
		style.CursorNoDrop,       // no-drop
		style.CursorNotAllowed,   // not-allowed
		style.CursorGrab,         // grab
		style.CursorGrabbing,     // grabbing
		style.CursorAllScroll,    // all-scroll
		style.CursorResizeColumn, // col-resize
		style.CursorResizeRow,    // row-resize
		style.CursorResizeN,      // n-resize
		style.CursorResizeE,      // e-resize
		style.CursorResizeS,      // s-resize
		style.CursorResizeW,      // w-resize
		style.CursorResizeNESW,   // ne-resize
		style.CursorResizeNWSE,   // nw-resize
		style.CursorResizeNWSE,   // se-resize
		style.CursorResizeNESW,   // sw-resize
		style.CursorResizeEW,     // ew-resize
		style.CursorResizeNS,     // ns-resize
		style.CursorResizeNESW,   // nesw-resize
		style.CursorResizeNWSE,   // nwse-resize
		style.CursorZoomIn,       // zoom-in
		style.CursorZoomOut,      // zoom-out
	}
	if shape < 0 || shape >= len(shapes) {
		return style.CursorDefault
	}
	return shapes[shape]
}

// viewOf returns the terminal's view state for a view made in c: the
// last view's, its rows' caches kept, or a new one.
func (t *Terminal) viewOf(c *ui.Context) *view {
	v := t.v
	if v == nil {
		v = &view{t: t, painterGen: -1}
		v.shaped.init(4096)
		t.v = v
	}
	v.stopTimers()
	v.resetPointer()
	v.c = c
	v.posts.Store(c)
	v.rows0 = ui.NewSignal(0)
	v.rowEls = v.rowEls[:0]
	v.prompting = ui.NewSignal[*clipboardRequest](nil)
	v.blinkStart = c.Now()
	v.box, v.pscale = ui.Rect{}, 0
	v.lines = v.lines[:0]
	draw := v.invalidate
	t.draw.Store(&draw)
	return v
}

// rowList is the rows of the grid, by their index, for the For that
// makes their elements.
func (v *view) rowList() []int {
	n := v.rows0.Get()
	for len(v.indices) < n {
		v.indices = append(v.indices, len(v.indices))
	}
	return v.indices[:n]
}

// setRow keeps the element of row y, or forgets it.
func (v *view) setRow(y int, el ui.Element) {
	for len(v.rowEls) <= y {
		v.rowEls = append(v.rowEls, ui.Element{})
	}
	v.rowEls[y] = el
}

// view is what the view of a terminal keeps: its elements, and what its
// rows paint. Main thread only.
type view struct {
	// painter is the terminal's CursorPainter, painterGen which of them
	// it is, and painterChanged says it changed since the rows painted.
	painter        CursorPainter
	painterGen     int
	painterChanged bool
	// posts is c, for invalidate, which the reader's goroutine calls.
	posts atomic.Pointer[ui.Context]
	t     *Terminal
	c     *ui.Context
	// root is the view's element, rowEls the elements of its rows, which
	// rows0 counts, and overlay the element painting over them.
	root, overlay ui.Element
	rowEls        []ui.Element
	rows0         *ui.Signal[int]
	indices       []int
	// queued tells that a refresh is posted (invalidate), from any
	// goroutine.
	queued atomic.Bool
	// box and pscale are the view's box and the display's scale as last
	// painted, dark whether the window's theme was dark then.
	box    ui.Rect
	pscale float32
	dark   bool
	// lang is the window's language, for the menu's items.
	lang string

	theme   *Theme
	applied *Theme // the theme the emulator has

	// The grid, in device pixels: the cells, the baseline in a cell, and
	// the origin of the grid relative to the element; scale is device
	// pixels per DIP, and size the element's in DIPs. fitW is the width of
	// a cell at the font's own advance, which glyphs too wide for their
	// cells shrink to, whatever Font.CellWidth makes the cells.
	size                   [2]float32
	font                   fontKey
	baseFont               fontKey // Posse: 查看网格适配窗口时复用原字号度量。
	baseCellW, baseCellH   int
	fonts                  [4]ui.Font
	scale                  float32
	cellW, cellH, baseline int
	fitW                   int
	ox, oy                 int
	cols, rows             int
	wantCols, wantRows     int // Posse: 固定网格时向连接报备窗口期望尺寸，与实际渲染/命中网格 cols/rows 分开。

	colors    vt.Colors
	contrast  float32 // Options.MinimumContrast, as of the last refresh
	cursor    vt.Cursor
	scrollbar vt.Scrollbar
	// barStyle is how the scroll bar looks, the theme's as of the last
	// paint.
	barStyle ui.ScrollbarStyle
	lines    []rowCache
	// rowBuf is what buildRow gathers a row in, kept across rows and
	// frames: while a program writes, every row is rebuilt. (Posse)
	rowBuf rowBuild
	shaped lru
	// spare holds the rows of the refresh before, whose slices the next
	// refresh's rows take (updateRows); taken marks the rows of the last
	// refresh the next has taken, and key, keyStyles and graphemes hold a
	// row's key as it is written (rowKey). moved marks the rows the last
	// refresh made or moved, which paint again.
	spare     []rowCache
	taken     []bool
	moved     []bool
	key       []byte
	keyStyles []uint16
	graphemes []rune
	// shapeKey holds the key of text to shape as it is written (shape).
	shapeKey []byte
	// images are the placements of images that show, and bitmaps their
	// images' (readImages).
	images  []shownImage
	bitmaps map[uint32]*cachedImage
	// virtual are the virtual placements, by their images' ids, which
	// placeholder cells show.
	virtual map[uint32][]virtualImage

	// What the rows and the overlay last painted of what is not in the
	// rows' caches, to paint again what changed: the cursor, the search's
	// matches, the hovered link, the images, and the overlay's state.
	shownCursor  cursorLook
	shownMatches []matchSpan
	shownHover   linkSpan
	reportedLink hoveredLink
	shownImages  []shownImage
	shownVirtual int
	shownOverlay overlayLook

	keys    *vt.KeyEncoder
	mouse   *vt.MouseEncoder
	gesture *vt.Gesture

	// pending is a key that types text, until the text comes; preedit
	// is an input method's composition and its caret.
	pending      *pendingKey
	blockedKeys  map[vt.Key]bool // Posse: 握手前同时按住的键都要等松开后再放行。
	preedit      string
	preeditCaret int

	focused    bool
	blinkStart time.Time
	// blinkOff tells that the blinking cursor is in its hidden half, as
	// of the last refresh.
	blinkOff  bool
	caretCell [2]int // the cursor's cell, for input methods
	// heldAt is when the view saw a synchronized update start, which
	// shows after a second if it does not end.
	heldAt time.Time
	// The timers the view waits on: the cursor's blink, a synchronized
	// update's second, the autoscroll's tick, the search's next step and
	// the overlay scroll bar's fade.
	blinkTimer, holdTimer, tickTimer, searchTimer, barFlashTimer func()
	// Posse: 终端滚动条仅在滚动后短暂闪现并在停留后淡出。
	barFlashUntil time.Time
	barAlpha      float32
	// selecting tells that the primary button selects; reporting that a
	// press went to the program, which gets the release too.
	selecting, reporting bool
	// middleHeld keeps the moves and release of a middle press that pasted.
	middleHeld bool
	// extending keeps a Shift-click drag anchored to the existing selection.
	extending bool
	pointer   [2]float32
	// barHeld tells that the primary button drags the scroll bar, held
	// barGrab DIPs below the thumb's top; overBar that the pointer is over
	// the bar, as of its last move, and barHover as of the last refresh;
	// inView that the pointer is over the terminal, which shows the bar.
	barHeld, overBar, barHover, inView bool
	barGrab                            float32
	// hover is the span to underline. linkPress keeps the press that
	// opened a link until its release.
	hover     linkSpan
	linkPress bool
	// Posse: linkDown is the link a plain press went down on, opened at the
	// release unless the pointer dragged (a selection), and pressAt where.
	linkDown *posseLink
	pressAt  [2]float32
	// pointerAt is the pointer over the grid (pointerShape); tracking whether
	// the program took the mouse as of the last refresh, and modeShape the
	// shape that taking or leaving it showed, while the program's shape
	// (OSC 22) is still modeOSC, the one it had then.
	pointerAt style.CursorShape
	tracking  bool
	modeShape int
	modeOSC   int
	// opening is the link a click asked to open, opened once t.mu is
	// released; openingPath tells it is a file path, which the system
	// does not open.
	opening     string
	openingPath bool
	openingMods ui.Modifiers
	// copying is the selection a release ended with Options.CopyOnSelect,
	// copied once t.mu is released, as opening is.
	copying    string
	scrolled   float32 // vertical scrolling not yet a whole row
	scrolledX  float32 // horizontal, while a program takes the mouse
	zoomed     float32 // wheel with the zoom modifier not yet a notch
	scrollZoom bool    // a touchpad scroll gesture zooms, from how it began
	ticking    bool    // an autoscroll tick is due
	// middlePaste asks input to paste once pointerEvent releases t.mu.
	middlePaste bool

	// reads are the program's reads of the clipboard waiting to be
	// answered; prompting is the one the terminal's own prompt asks
	// about, one at a time.
	reads     []*clipboardRequest
	prompting *ui.Signal[*clipboardRequest]

	// searched is the search's status OnSearch was last told; matches are
	// the cells of the matches the viewport shows, as of the last refresh,
	// found in matchBuf.
	searched SearchStatus
	matches  []matchSpan
	matchBuf []vt.Selection

	// Posse: 视觉选区收紧缓存，选区边距或行软换行状态变化时重算受影响行的缓存。
	selVisual  selectionVisual
	selWraps   []bool
	selWrapBuf []bool

	// built and painted count the rows made from the screen's cells and
	// the rows painted, for the tests' budgets.
	built, painted int
}

// now is the window's time.
func (v *view) now() time.Time {
	if v.c == nil {
		return time.Now()
	}
	return v.c.Now()
}

// invalidate has the view refresh before its next frame, from any
// goroutine: what the program wrote, a key or the pointer changed the
// terminal.
func (v *view) invalidate() {
	c := v.posts.Load()
	if c == nil || !v.queued.CompareAndSwap(false, true) {
		return
	}
	c.Post(v.refresh)
}

// resetPointer drops pointer and hover state tied to a single mounted view,
// whose release or leave event never arrives once its element is removed.
// It does not tell the app (reportHover): a view made again resets as its
// component's body runs, where OnHoverLink must not, and its first update
// reports what is hovered then.
func (v *view) resetPointer() {
	v.selecting, v.extending, v.ticking, v.barHeld, v.linkPress = false, false, false, false, false
	v.reporting = false
	v.linkDown = nil
	v.inView, v.overBar, v.barHover = false, false, false
	v.barFlashUntil, v.barAlpha = time.Time{}, 0
	v.shownHover = linkSpan{}
	v.t.mu.Lock()
	v.setHover("", false, linkSpan{})
	v.t.mu.Unlock()
}

// stopTimers stops what the view waits on.
func (v *view) stopTimers() {
	for _, stop := range []*func(){&v.blinkTimer, &v.holdTimer, &v.tickTimer, &v.searchTimer, &v.barFlashTimer} {
		if *stop != nil {
			(*stop)()
			*stop = nil
		}
	}
}

// after has the view refresh after d, once: in the timer *slot, which a
// later call replaces.
func (v *view) after(slot *func(), d time.Duration) {
	if *slot != nil {
		(*slot)()
	}
	*slot = v.c.After(d, func() {
		*slot = nil
		v.refresh()
	})
}

// cancel stops the timer in slot.
func (v *view) cancel(slot *func()) {
	if *slot != nil {
		(*slot)()
		*slot = nil
	}
}

// focus follows the keyboard focus.
func (v *view) focus(in bool) {
	v.focused = in
	v.blinkStart = v.now()
	if !in {
		// Input methods drop their composition with the focus; the
		// primary button stops selecting.
		v.preedit, v.pending = "", nil
	}
	t := v.t
	t.mu.Lock()
	if !t.passiveQueries.Load() && t.term != nil && t.term.Mode(vt.ModeFocusEvent) { // Posse
		t.in.push(vt.EncodeFocus(in))
	}
	t.mu.Unlock()
	v.invalidate()
}

// hovered follows the pointer in and out of the view, which shows the
// scroll bar.
func (v *view) hovered(in bool) {
	v.inView = in
	if !in {
		v.overBar = false
		v.barHover = false
	}
	v.invalidate()
}

// Posse: 与 ui/scrollbar_flash.go 保持一致的覆盖式滚动条停留与淡出时长。
const (
	barFlashHold = 700 * time.Millisecond
	barFlashFade = 250 * time.Millisecond
)

// flashScrollbar 在滚动终端回滚区后短暂显示覆盖式滚动条。 (Posse)
func (v *view) flashScrollbar() {
	v.barFlashUntil = v.now().Add(barFlashHold)
}

// paintRoot paints the background and the padding, and notices a new
// size, scale or theme, which the grid follows in a refresh.
func (v *view) paintRoot(p *ui.Painter, r ui.Rect) {
	if r != v.box || p.Scale() != v.pscale || p.Theme().Dark != v.dark {
		v.box, v.pscale, v.dark = r, p.Scale(), p.Theme().Dark
		v.invalidate()
	}
	t := v.t
	if v.theme == nil || v.scale == 0 {
		return
	}
	// A transparent terminal still draws a background a program set (OSC
	// 11), as Ghostty shows it.
	if !t.opts.Transparent || v.colors.Background != rgb(v.theme.Background) {
		p.Fill(r, color(v.colors.Background), 0)
	}
	if t.opts.PaddingColor != PaddingBackground {
		ox, oy, cw, ch, _ := v.grid(r)
		v.extendPadding(p, r, ox, oy, cw, ch)
	}
	v.paintCursor(p, CursorUnder, r)
}

// grid returns where the grid starts in the window, the size of a cell
// and the baseline in a cell, in DIPs, for the view's box r.
func (v *view) grid(r ui.Rect) (ox, oy, cw, ch, base float32) {
	s := v.scale
	cw, ch = float32(v.cellW)/s, float32(v.cellH)/s
	// The grid starts at a whole pixel of the display.
	ox = (float32(math.Round(float64(r.X*s))) + float32(v.ox)) / s
	oy = (float32(math.Round(float64(r.Y*s))) + float32(v.oy)) / s
	return ox, oy, cw, ch, float32(v.baseline) / s
}

// refresh brings the view up to date with the terminal: what the program
// wrote, the size of the view, the theme, the cursor, the clipboard's
// traffic; it reads the rows that changed and has their elements paint
// again.
func (v *view) refresh() {
	v.queued.Store(false)
	t := v.t
	if v.c == nil || !v.root.Valid() {
		return
	}
	c := v.c
	v.lang = c.Locale()
	now := c.Now()
	t.mu.Lock()
	// A new CursorPainter, or none, paints every row again: the rows
	// paint the view's own cursor only without one.
	if v.painterGen != t.painterGen {
		v.painter, v.painterGen = t.opts.CursorPainter, t.painterGen
		v.painterChanged = true
	}
	theme := t.opts.Theme
	if v.dark && t.opts.DarkTheme != nil {
		theme = t.opts.DarkTheme
	} else if theme == nil {
		theme = defaultTheme(v.dark)
	}
	themeChanged := v.theme != theme
	v.theme = theme
	if t.term == nil {
		v.release()
		v.reads = nil
		v.prompting.Set(nil)
	} else {
		if v.applied != theme {
			theme.apply(t.term)
			v.applied = theme
			t.themeConn(theme)
		}
		t.schemeChanged(t.curTheme, theme)
		t.curTheme = theme
		v.pointerAt = v.pointerShape(t.term, c.Modifiers())
		v.barHover = v.inView && v.cellW > 0 && v.overScrollbar(v.pointer[0], v.pointer[1])
		if v.barHover || v.barHeld {
			v.pointerAt = style.CursorDefault // the bar's, not the text's
		}
	}
	copied := t.clipOut
	t.clipOut = nil
	reads := t.clipReads
	t.clipReads = nil
	term := t.term
	searching := term != nil && t.find.drive(term)
	searched := t.find.status
	t.mu.Unlock()
	if searched != v.searched {
		v.searched = searched
		if t.opts.OnSearch != nil {
			t.opts.OnSearch(searched)
		}
	}
	if searching {
		// The rest of the scrollback, in the frames to come.
		v.after(&v.searchTimer, time.Millisecond)
	}
	for _, s := range copied {
		c.Clipboard().SetText(s)
		v.copied(s, CopyProgram)
	}
	if term != nil {
		v.reads = append(v.reads, reads...)
		v.answerReads(term)
	}
	if v.pscale > 0 {
		v.update(now, themeChanged || v.painterChanged)
		v.painterChanged = false
	}
	if v.ticking {
		v.after(&v.tickTimer, 40*time.Millisecond)
	} else {
		v.cancel(&v.tickTimer)
	}
}

// cursorLook is what the cursor looks like, as the rows last painted it.
type cursorLook struct {
	cursor       vt.Cursor
	focused, off bool
	preedit      bool
	wide         bool

	theme         *Theme
	colors        vt.Colors
	scale, cw, ch int
}

// overlayLook is what the overlay last painted.
type overlayLook struct {
	preedit                 string
	caret                   int
	cursor                  [2]int
	bar                     vt.Scrollbar
	show, hovered, dragging bool
	barAlpha                uint8
	fg, bg                  vt.RGB
	cellW, cellH            int
}

// update lays the grid out in the view's box, reads what changed of the
// screen and paints again the rows that show it. now is the window's
// time; all paints every row, as after a change of the theme.
func (v *view) update(now time.Time, all bool) {
	t := v.t
	oldFont, oldScale, oldCols, oldRows := v.font, v.scale, v.cols, v.rows
	v.layout(v.box, v.pscale)
	if v.font != oldFont || v.scale != oldScale || v.cols != oldCols || v.rows != oldRows {
		all = true
	}
	t.mu.Lock()
	if t.term == nil {
		t.mu.Unlock()
		v.resetPointer()
		v.reportHover(hoveredLink{})
		v.lines = v.lines[:0]
		v.root.Repaint()
		v.rows0.Set(0)
		return
	}
	size := gridSize{v.wantCols, v.wantRows, v.cellW, v.cellH}
	onResize := t.viewResize(size)
	if v.ticking && v.gesture != nil {
		v.autoscroll()
	}
	// Output can change the target without moving its cells. Use the
	// new grid for both the hit test and the preview's rectangle.
	// Posse: the hand and the underline show over a link whether or not
	// Command is held, and go with the pointer.
	if v.inView {
		v.setHover(v.hoverUnder(v.pointer[0], v.pointer[1]))
	} else {
		v.setHover("", false, linkSpan{})
	}
	hovered := t.hovered
	// Input methods compose where the cursor is now.
	v.caretCell = [2]int{v.cursor.X, v.cursor.Y}
	if t.term.AtBottom() {
		x, y := t.term.Cursor()
		v.caretCell = [2]int{x, y}
	}
	t.rmu.Lock()
	// A synchronized update shows when it ends, or a second after the
	// view saw it start.
	if !t.held {
		v.heldAt = time.Time{}
		v.cancel(&v.holdTimer)
	} else if v.heldAt.IsZero() {
		v.heldAt = now
		v.after(&v.holdTimer, time.Second)
	} else if now.Sub(v.heldAt) >= time.Second {
		t.term.SetMode(vt.ModeSyncOutput, false)
		t.held = false
		v.heldAt = time.Time{}
	}
	held := t.held
	if !held {
		t.rs.BeginUpdate(t.term)
	}
	v.scrollbar = t.term.Scrollbar()
	contrast := t.opts.MinimumContrast
	tc, tr := t.term.Size()
	oldMatches := append(v.shownMatches[:0], v.matches...)
	v.matches, v.matchBuf = t.viewportMatches(v.matches, v.matchBuf, tc, tr)
	var selVis selectionVisual
	var selWraps []bool
	if !held {
		selVis, selWraps = v.captureSelectionVisual(tr) // Posse: 与 RenderState 同帧采集选区收紧参数
		v.readImages(t.term)
	}
	t.mu.Unlock()
	rs := t.rs
	if !held {
		rs.EndUpdate()
	}
	colors := rs.Colors()
	cols, rows := rs.Size()
	// No row of the last refresh is taken when the colors or the number
	// of rows changed: every row is made again.
	prev := v.lines
	if colors != v.colors || contrast != v.contrast || len(prev) != rows || all {
		prev = nil
	}
	selChanged := false
	if !held { // Posse: Mode 2026 冻结帧期间复用与当前 RenderState 同源的选区参数
		selChanged = selVis != v.selVisual || !slices.Equal(selWraps, v.selWraps)
		v.selVisual = selVis
		v.selWraps = append(v.selWraps[:0], selWraps...)
	}
	every := prev == nil || rs.Dirty() == vt.Full || selChanged
	v.colors, v.contrast, v.cursor = colors, contrast, rs.Cursor()
	v.updateRows(rs, prev, every, cols, rows)
	rs.Clean()
	t.rmu.Unlock()
	// Close takes both locks. If the callback closed the terminal, its
	// redraw will clear the view. Don't report a link from the old grid.
	if onResize != nil {
		onResize(size.cols, size.rows)
		t.mu.Lock()
		closed := t.closed
		t.mu.Unlock()
		if closed {
			return
		}
	}

	// The rows' elements: as many as the rows, which paint again where
	// they changed.
	v.rows0.Set(len(v.lines))
	repaint := func(y int) {
		if y >= 0 && y < len(v.rowEls) {
			v.rowEls[y].Repaint()
		}
	}
	if prev == nil {
		for y := range v.lines {
			repaint(y)
		}
		if v.painter != nil {
			v.overlay.Repaint()
		}
	} else {
		for y, m := range v.moved {
			if m {
				repaint(y)
				if v.painter != nil {
					// The text a CursorPainter may draw over (DrawText).
					v.overlay.Repaint()
				}
			}
		}
	}
	// The cursor's rows, the old and the new, when it looks otherwise.
	v.blinkOff = false
	if v.focused && v.cursor.Blinking && v.cursor.Visible && !t.opts.NoBlink {
		since := now.Sub(v.blinkStart)
		v.blinkOff = since%(2*blinkPeriod) >= blinkPeriod
		v.after(&v.blinkTimer, blinkPeriod-since%blinkPeriod)
	} else {
		v.cancel(&v.blinkTimer)
	}
	look := v.cursorLook()
	if look != v.shownCursor {
		repaint(v.shownCursor.cursor.Y)
		repaint(look.cursor.Y)
		v.shownCursor = look
		if v.painter != nil {
			// The CursorPainter's layers.
			v.root.Repaint()
			v.overlay.Repaint()
		}
	}
	// A match ends on the first cell of its last character. Now that the
	// rows are up to date, include the second cell of a wide character.
	for i, m := range v.matches {
		if m.x1+1 < cols && v.wideAt(m.y, m.x1) {
			v.matches[i].x1++
		}
	}
	// The search's matches, the hovered link and the images.
	if !slices.Equal(oldMatches, v.matches) {
		for _, m := range oldMatches {
			repaint(m.y)
		}
		for _, m := range v.matches {
			repaint(m.y)
		}
	}
	v.shownMatches = oldMatches[:0]
	v.reportHover(hovered)
	if v.hover != v.shownHover {
		for _, h := range [2]linkSpan{v.shownHover, v.hover} {
			if h.on() {
				for y := h.row; y < h.row+h.rows; y++ {
					repaint(y)
				}
			}
		}
		v.shownHover = v.hover
	}
	if nv := len(v.virtual); !slices.Equal(v.shownImages, v.images) || nv > 0 || v.shownVirtual > 0 {
		if !slices.Equal(v.shownImages, v.images) || nv != v.shownVirtual || nv > 0 && v.moved != nil {
			for y := range v.lines {
				repaint(y)
			}
		}
		clear(v.shownImages) // Posse: 缩容前清空旧 *ui.Bitmap 指针尾部，避免离屏位图滞留
		v.shownImages = append(v.shownImages[:0], v.images...)
		v.shownVirtual = nv
	}
	// Posse: 终端滚动条默认隐藏；指针移入终端区域、拖拽滑块或系统设为始终显示时可见，
	// 区域外触发滚动或松手离开后短暂停留并淡出。
	var prefs ui.Preferences
	if v.c != nil {
		prefs = v.c.Preferences()
	}
	barShown := v.inView || v.barHeld || prefs.AlwaysShowScrollbars
	v.barAlpha = 0
	if barShown {
		v.barAlpha = 1
		v.cancel(&v.barFlashTimer)
	} else if !v.barFlashUntil.IsZero() && v.scrollbar.Total > v.scrollbar.Len {
		switch {
		case now.Before(v.barFlashUntil):
			v.barAlpha = 1
			v.after(&v.barFlashTimer, v.barFlashUntil.Sub(now))
		case !prefs.ReduceMotion && now.Before(v.barFlashUntil.Add(barFlashFade)):
			v.barAlpha = max(0, 1-float32(now.Sub(v.barFlashUntil))/float32(barFlashFade))
			v.after(&v.barFlashTimer, 16*time.Millisecond)
		default:
			v.barFlashUntil = time.Time{}
			v.cancel(&v.barFlashTimer)
		}
	} else {
		v.barFlashUntil = time.Time{}
		v.cancel(&v.barFlashTimer)
	}
	ol := overlayLook{
		preedit: v.preedit, caret: v.preeditCaret, cursor: [2]int{v.cursor.X, v.cursor.Y}, bar: v.scrollbar,
		show: barShown, hovered: v.barHover, dragging: v.barHeld, barAlpha: uint8(v.barAlpha*255 + 0.5),
		fg: v.colors.Foreground, bg: v.colors.Background, cellW: v.cellW, cellH: v.cellH,
	}
	if !v.focused {
		ol.preedit = ""
	}
	if ol != v.shownOverlay || all {
		v.shownOverlay = ol
		v.overlay.Repaint()
	}
	if all || prev == nil {
		v.root.Repaint()
	}
}

// cursorLook returns what the cursor looks like now.
func (v *view) cursorLook() cursorLook {
	cu := v.cursor
	if !cu.Visible || !cu.InView {
		// A hidden cursor looks the same wherever it is: its row paints
		// once, as it hides.
		return cursorLook{cursor: vt.Cursor{Y: -1}}
	}
	l := cursorLook{cursor: cu, focused: v.focused, off: v.blinkOff, preedit: v.preedit != "", theme: v.theme, colors: v.colors,
		scale: int(v.scale * 64), cw: v.cellW, ch: v.cellH}
	x := cu.X
	if cu.WideTail && x > 0 {
		x--
	}
	l.wide = v.wideAt(cu.Y, x)
	return l
}

type pendingKey struct {
	key       vt.Key
	unshifted rune
	mods      ui.Modifiers
	repeat    bool
	// taken: Options.OnKey took the key, whose text and release are
	// dropped.
	taken bool
	// sent: the key went as Alt (Option as Alt on macOS), and the text
	// macOS still types or composes for it is dropped; its release goes
	// as any key's.
	sent bool
	// command: a key with Command held that a performable binding left
	// went to the program, which hears its release too.
	command bool
}

const blinkPeriod = 600 * time.Millisecond

// answerReads answers the program's reads of the clipboard as the frame
// builds, in order, since an OSC 52 reply doesn't tell which read it
// answers: reads allowed are served from the clipboard, which only the
// main thread reads; a read the app is asked about, through
// Options.OnClipboardRequest or the terminal's own prompt, holds back
// those after it.
func (v *view) answerReads(term *vt.Terminal) {
	for len(v.reads) > 0 && v.answerRead(term, v.reads[0]) {
		if v.prompting.Peek() == v.reads[0] {
			v.prompting.Set(nil)
		}
		v.reads = slices.Delete(v.reads, 0, 1)
	}
}

// answerRead answers r if it can this frame, and reports whether it did.
func (v *view) answerRead(term *vt.Terminal, r *clipboardRequest) bool {
	t := v.t
	if a := v.readAnswer(r); a != 0 {
		v.finishRead(term, r, a == 1)
		return true
	}
	if !r.ask {
		v.finishRead(term, r, true)
		return true
	}
	if on := t.opts.OnClipboardRequest; on != nil {
		if !r.asked {
			r.text, r.asked = v.c.Clipboard().Text(), true
			on(ClipboardRequest{
				Mimes:   slices.Clone(r.mimes),
				List:    r.list,
				Primary: r.primary,
				Text:    r.text,
				req:     r,
			})
			if a := v.readAnswer(r); a != 0 {
				v.finishRead(term, r, a == 1)
				return true
			}
		}
		return false
	}
	// The terminal's own prompt, which asks until it is answered
	// (finishPrompt).
	if v.prompting.Peek() != r {
		r.text = v.c.Clipboard().Text()
		v.prompting.Set(r)
	}
	return false
}

// prompt shows the terminal's own prompt about a read of the clipboard,
// while one asks: Escape denies it.
func (v *view) prompt() {
	r := v.prompting.Get()
	if r == nil {
		return
	}
	tx := l10n.In(v.c.Locale())
	open := ui.NewSignal(true)
	ui.Watch(open.Get, func(o, _ bool) {
		if !o {
			v.finishPrompt(r, false)
		}
	})
	ui.AlertDialog(open, tx.ClipboardRead(), v.readMessage(r),
		ui.AlertButton{Label: tx.ClipboardReadDeny(), OnClick: func() { v.finishPrompt(r, false) }},
		ui.AlertButton{Label: tx.ClipboardReadAllow(), OnClick: func() { v.finishPrompt(r, true) }})
}

// finishPrompt answers the read the prompt asks about, as its user did.
func (v *view) finishPrompt(r *clipboardRequest, allow bool) {
	if v.prompting.Peek() != r {
		return
	}
	v.t.mu.Lock()
	if r.answer == 0 {
		r.answer = 2
		if allow {
			r.answer = 1
		}
	}
	v.t.mu.Unlock()
	v.prompting.Set(nil)
	v.invalidate()
}

// readAnswer returns 1 when the app allowed the read, 2 when it denied
// it, and 0 while the read waits; Allow and Deny may run on any
// goroutine, so t.mu guards it.
func (v *view) readAnswer(r *clipboardRequest) int8 {
	v.t.mu.Lock()
	defer v.t.mu.Unlock()
	return r.answer
}

// finishRead answers a read with what the clipboard holds of what the
// program asked for, read here on the main thread, or with its refusal.
func (v *view) finishRead(term *vt.Terminal, r *clipboardRequest, allow bool) {
	if term == nil {
		return
	}
	if !allow {
		v.answer(term, r, false, nil, nil)
		return
	}
	formats := []transfer.Format{transfer.Text}
	for _, mime := range r.mimes {
		if f := transfer.Format(mime); !slices.Contains(formats, f) {
			formats = append(formats, f)
		}
	}
	d := v.c.Clipboard().Data(formats...)
	contents := make(map[string][]byte, len(r.mimes)+1)
	for _, mime := range r.mimes {
		if b := readFormat(d, mime); len(b) > 0 {
			contents[mime] = b
		}
	}
	// The text too, whatever was asked for: an OSC 52 read asks for
	// text/plain alone, and the binding serves the protocol it came by.
	if b := readFormat(d, string(transfer.Text)); len(b) > 0 {
		if _, ok := contents["text/plain"]; !ok {
			contents["text/plain"] = b
		}
	}
	var available []string
	for _, f := range v.c.Clipboard().Formats() {
		if m := offerMIME(f); m != "" && !slices.Contains(available, m) {
			available = append(available, m)
		}
	}
	v.answer(term, r, true, contents, available)
}

// answer writes the answer of a read under t.mu, as the reader goroutine
// writes what the program's output answers, so that the answer doesn't
// come between a paste's reply and the flag that says it is one
// (Terminal.replying). A terminal closed since says nothing.
func (v *view) answer(term *vt.Terminal, r *clipboardRequest, allow bool, contents map[string][]byte, available []string) {
	t := v.t
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == term && !t.closed {
		term.AnswerClipboard(r.deferred, allow, contents, available)
	}
}

// readMessage is what the terminal's prompt says a read asks for: the
// text it would read as one line, the types it asked for when the
// clipboard holds no text, or that the clipboard is empty.
func (v *view) readMessage(r *clipboardRequest) string {
	if r.text != "" {
		return previewText(r.text)
	}
	if len(r.mimes) > 0 {
		return strings.Join(r.mimes, " ")
	}
	return l10n.In(v.lang).ClipboardReadEmpty()
}

// previewText is text as one line of at most 200 runes.
func previewText(text string) string {
	one := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', '\t':
			return ' '
		}
		return r
	}, text)
	if r := []rune(one); len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return one
}

// release frees what the view made of the library, once the terminal is
// closed.
func (v *view) release() {
	if v.keys != nil {
		v.keys.Free()
		v.keys = nil
	}
	if v.mouse != nil {
		v.mouse.Free()
		v.mouse = nil
	}
	if v.gesture != nil {
		v.gesture.Free(nil)
		v.gesture = nil
	}
	// Posse: 终端关闭后同步清空视图缓存的位图、排版字形 LRU 与行快照，避免随视图引用滞留。
	clear(v.bitmaps)
	v.bitmaps = nil
	clear(v.images)
	v.images = nil
	clear(v.shownImages)
	v.shownImages = nil
	clear(v.virtual)
	v.virtual = nil
	v.shaped.clear()
	v.lines = nil
	v.spare = nil
}

// caret returns where input methods compose: the cursor's cell.
func (v *view) caret() ui.Rect {
	if v.scale == 0 {
		return ui.Rect{}
	}
	cw, ch := float32(v.cellW)/v.scale, float32(v.cellH)/v.scale
	x := float32(v.ox)/v.scale + float32(v.caretCell[0])*cw
	y := float32(v.oy)/v.scale + float32(v.caretCell[1])*ch
	return ui.Rect{X: x, Y: y, W: cw, H: ch}
}

// menu is the terminal's context menu: none while a secondary click
// does something else (Options.RightClick), or goes to a program that
// takes the mouse. press says a secondary press opened it: a drawn menu
// rebuilt while it shows, as for another language, only lists its items.
func (v *view) menu(m *ui.Menu, press bool) {
	t := v.t
	t.mu.Lock()
	action := RightClickContextMenu
	tracking := false
	if press {
		action = t.opts.RightClick
		tracking = t.term != nil && !t.ReadOnly() && t.term.MouseTracking() && v.c.Modifiers()&ui.Shift == 0 // Posse: 查看端鼠标不转发给远端程序
	}
	text, selected, alt := "", false, false
	if t.term != nil && !tracking && action == RightClickContextMenu {
		text, selected = t.selectionText() // Posse
		alt = t.term.AltScreen()
	}
	t.mu.Unlock()
	if tracking {
		// The press and its release are the program's.
		x, y := v.pointer[0], v.pointer[1]
		v.input(ptrEvent{kind: ui.PointerPress, x: x, y: y, button: 1, mods: v.c.Modifiers()})
		v.input(ptrEvent{kind: ui.PointerRelease, x: x, y: y, button: 1, mods: v.c.Modifiers()})
		return
	}
	if fn := t.opts.ContextMenu; fn != nil { // Posse: the app draws its own menu.
		var x, y float32
		if v.inView {
			x, y = v.root.LocalToWindow(v.pointer[0], v.pointer[1])
		} else {
			b := v.root.Bounds()
			x, y = b.X, b.Y+min(b.H, 32)
		}
		fn(x, y)
		return
	}
	if action != RightClickContextMenu {
		v.rightClicked(action)
		return
	}
	v.editMenu(m, text, selected)
	m.Separator()
	// Clear clears as ⌘K does, as Ghostty's: clearing the scrollback
	// alone would change nothing on the screen.
	v.menuItem(m, l10n.In(v.c.Locale()).ClearTerminal(), ActionClearScreen).Disabled(alt || t.ReadOnly()).OnClick(func() { v.clearScreen() })
}

// EditMenu adds the items of the terminal's context menu that edit, Copy,
// Paste and Select All, to a menu of the app's outside the terminal, as a
// tab's menu: they act on this terminal, and show the keys bound to their
// actions. Copy is disabled while nothing is selected, and Paste once the
// program ended (Done). Call it in the menu's build function.
func (t *Terminal) EditMenu(m *ui.Menu) {
	t.mu.Lock()
	text, selected := "", false
	if t.term != nil {
		text, selected = t.selectionText()
	}
	t.mu.Unlock()
	v := &view{t: t, c: ui.Current()}
	v.editMenu(m, text, selected)
}

// editMenu adds Copy, Paste and Select All, which copy text when
// selected.
func (v *view) editMenu(m *ui.Menu, text string, selected bool) {
	tx := l10n.In(v.c.Locale())
	v.menuItem(m, tx.Copy(), ActionCopy).Disabled(!selected || text == "").OnClick(func() {
		v.c.Clipboard().SetText(text)
		v.copied(text, CopyUser)
	})
	ended := false
	select {
	case <-v.t.done:
		ended = true
	default:
	}
	v.menuItem(m, tx.Paste(), ActionPaste).Disabled(ended || v.t.ReadOnly()).OnClick(func() { v.paste() })
	v.menuItem(m, tx.SelectAll(), ActionSelectAll).OnClick(v.selectAll)
}

// rightClicked does what a secondary click does other than the menu.
func (v *view) rightClicked(a RightClickAction) {
	switch a {
	case RightClickCopy:
		v.copy(true)
	case RightClickCopyOrPaste:
		if !v.copy(true) {
			v.paste()
		}
	case RightClickPaste:
		if !v.t.ReadOnly() {
			v.clearSelection()
			v.paste()
		}
	}
}

// menuItem adds an item of the menu, showing the key bound to its action.
func (v *view) menuItem(m *ui.Menu, label string, a Action) *ui.MenuItem {
	it := m.Item(label)
	if b, ok := v.t.shortcut(a); ok {
		it.Shortcut(b.Mods, b.Key)
	}
	return it
}

// InsertText sends text typed or committed by an input method
// (ui.TextClient).
func (v *view) InsertText(s string, replace bool, from, to int) {
	v.typed(s)
	v.invalidate()
}

// Compose shows what an input method composes over the cursor.
func (v *view) Compose(s string, caret int, replace bool, from, to int) {
	if v.t.ReadOnly() { // Posse: 查看时不显示无法提交的输入法预编辑。
		return
	}
	if p := v.pending; p != nil && p.sent {
		// A dead key's, as ´ of Option-E, after a key sent as Alt.
		return
	}
	v.preedit, v.preeditCaret, v.pending = s, caret, nil
	v.invalidate()
}

// RefusesComposition refuses a dead key's composition, as ´ of Option-E,
// after a key sent as Alt, so that macOS gives it up rather than compose
// the next key with it (ui.TextClient).
func (v *view) RefusesComposition() bool {
	if v.t.ReadOnly() { // Posse
		return true
	}
	p := v.pending
	return p != nil && p.sent
}

// EndComposition drops what an input method composes.
func (v *view) EndComposition() {
	v.preedit = ""
	v.invalidate()
}

// TextInputState tells input methods where the cursor is: they compose
// there.
func (v *view) TextInputState() ui.TextInputState {
	r := v.caret()
	b := v.root.Bounds()
	r.X += b.X
	r.Y += b.Y
	return ui.TextInputState{Caret: r}
}

// PrimarySelectionText returns the terminal's selection for the system PRIMARY.
func (v *view) PrimarySelectionText() string {
	v.t.mu.Lock()
	defer v.t.mu.Unlock()
	if v.t.term == nil {
		return ""
	}
	text, _ := v.t.selectionText() // Posse
	return text
}

// PointerCursor is the pointer's shape over the view at (x, y): the hand
// over a link, the bar's over the scroll bar, else the program's
// (pointerShape).
func (v *view) PointerCursor(x, y float32) style.CursorShape {
	v.pointer = [2]float32{x, y}
	t := v.t
	mods := v.c.Modifiers()
	t.mu.Lock()
	if t.term == nil || v.cellW == 0 {
		t.mu.Unlock()
		return 0
	}
	link, path, hover := v.hoverUnder(x, y) // Posse
	v.pointerAt = v.pointerShape(t.term, mods)
	over := v.overScrollbar(x, y)
	changed := v.setHover(link, path, hover)
	t.mu.Unlock()
	if changed || over != v.barHover {
		v.barHover = over
		v.invalidate()
	}
	switch {
	case hover.on():
		return style.CursorPointer
	case over || v.barHeld:
		return style.CursorDefault
	}
	return v.pointerAt
}

// Command does what the Edit menu's copy, paste and select all ask
// (ui.TextClient).
func (v *view) Command(name string, run bool) bool {
	switch name {
	case "copy":
		return v.copyCommand(run)
	case "paste", "selectAll":
	default:
		return false
	}
	if run {
		if name == "paste" {
			v.paste()
		} else {
			v.selectAll()
		}
	}
	return true
}

// copyCommand does, or tells whether it would act, the Edit menu's copy.
// It copies a selection, and is disabled without one, as text fields'
// Copy is. On macOS the menu takes Command+C before the view sees it,
// enabled or not, so a copy from Command+C bound as a performable copy
// (Command held) is the key's: it lets go of the selection, and without
// one the key goes to the program (#3049).
func (v *view) copyCommand(run bool) bool {
	key := v.copyKeyPerformable() && v.c.Modifiers() == ui.Super
	if v.selected() {
		if run {
			v.copy(key)
		}
		return true
	}
	if !key {
		// Posse: 终端无原生选区时转发给启用 Kitty 协议的程序（如 Codex）。
		if !run {
			return v.canForwardCopyKey()
		}
		return v.forwardCopyKey()
	}
	if run {
		v.keyDown(ui.KeyEvent{Mods: ui.Super, Key: ui.KeyC})
	}
	return true
}

// input handles the pointer over the view.
func (v *view) input(ev ptrEvent) {
	v.pointerEvent(ev)
	if link := v.opening; link != "" {
		v.opening = ""
		open := v.t.opts.OpenLink
		if click := v.t.opts.LinkClick; click != nil {
			mods := v.openingMods
			open = func(link string) bool { return click(link, mods) }
		}
		if (open == nil || !open(link)) && !v.openingPath {
			v.c.OpenURL(link)
		}
	}
	if text := v.copying; text != "" {
		// Outside pointerEvent's lock, which the clipboard may hold up
		// while another program has it.
		v.copying = ""
		v.c.Clipboard().SetText(text)
		v.copied(text, CopySelect)
	}
	if v.middlePaste {
		v.middlePaste = false
		v.clearSelection()
		v.paste()
	}
	v.invalidate()
}

// goos is the system whose keys keyDown reads; tests read macOS's.
var goos = runtime.GOOS

// keyDown sends a key to the program, or does what it is bound to. A key
// that types text waits for its text, which the input method sends; it
// reports that it did not take the key, so that the system types it.
func (v *view) keyDown(ev ui.KeyEvent) bool {
	defer v.invalidate()
	if ev.Key == ui.KeyUnknown {
		return false // a modifier on its own, or a key of no name
	}
	t := v.t
	if on := t.opts.OnKey; on != nil && on(ev.Mods, ev.Key) {
		k, _ := vtKey(ev.Key)
		v.pending = &pendingKey{key: k, taken: true}
		return true
	}
	mac := goos == "darwin"
	mods, key := ev.Mods, ev.Key
	left := false
	if b, ok := t.binding(mods, key); ok {
		if v.perform(b.Action, b.Performable) || !b.Performable {
			// Its text and release are the binding's too.
			k, _ := vtKey(key)
			v.pending = &pendingKey{key: k, taken: true}
			return true
		}
		// A performable binding that did nothing: the key goes to the
		// program, Command held or not, as in Ghostty.
		left = true
	}
	if mods&ui.Super != 0 && !left {
		return false // the app's shortcuts
	}
	if t.ReadOnly() { // Posse: 握手前按下的键，其迟到文字和松开也不能发出去。
		k, _ := vtKey(key)
		if v.blockedKeys == nil {
			v.blockedKeys = make(map[vt.Key]bool)
		}
		v.blockedKeys[k] = true
		v.pending = &pendingKey{key: k, taken: true}
		return true
	}
	k, unshifted := vtKey(key)
	if k == vt.KeyUnidentified {
		return false
	}
	if mods&ui.Super != 0 {
		// Command types no text: the key goes now, and its release
		// after it.
		v.pending = &pendingKey{key: k, sent: true, command: true}
		action := vt.KeyPress
		if ev.Repeat {
			action = vt.KeyRepeat
		}
		v.sendKey(vt.KeyEvent{Action: action, Key: k, Mods: vtMods(mods), Unshifted: unshifted})
		return true
	}
	altMeta := mods&ui.Alt != 0 && (!mac || t.opts.OptionAsAlt)
	// AltGr types text on Windows, where it is Control and Alt.
	altGr := goos == "windows" && mods&(ui.Ctrl|ui.Alt) == ui.Ctrl|ui.Alt
	if typesText(key) && (mods&(ui.Ctrl|ui.Alt) == 0 || mods&ui.Alt != 0 && !altMeta && mods&ui.Ctrl == 0 || altGr) {
		// The text it types comes next.
		v.pending = &pendingKey{key: k, unshifted: unshifted, mods: mods, repeat: ev.Repeat}
		return false
	}
	v.pending = nil
	text := ""
	if altMeta && typesText(key) && mods&ui.Ctrl == 0 {
		// Alt as Meta: the character, which the encoder prefixes with Esc.
		text = string(unshifted)
		if mods&ui.Shift != 0 {
			text = shiftedText(key, unshifted)
		}
		if mac {
			// interpretKeyEvents still types the key's text, or
			// composes it, after this.
			v.pending = &pendingKey{key: k, sent: true}
		}
	}
	action := vt.KeyPress
	if ev.Repeat {
		action = vt.KeyRepeat
	}
	v.sendKey(vt.KeyEvent{Action: action, Key: k, Mods: vtMods(mods), Text: text, Unshifted: unshifted})
	return true
}

// perform does what a key bound to an action does, and reports whether
// it did something (Keybind.Performable). A performable copy lets go of
// the selection, so that the key's next press reaches the program.
func (v *view) perform(a Action, performable bool) bool {
	switch a {
	case ActionIgnore:
		return true
	case ActionCopy:
		if v.copy(performable) {
			return true
		}
		if !performable { // Posse: 非 performable 复制键无终端选区时转发给程序。
			return v.forwardCopyKey()
		}
		return false
	case ActionPaste:
		return v.paste()
	case ActionSelectAll:
		v.selectAll()
		return true
	case ActionClearScreen:
		return v.clearScreen()
	case ActionIncreaseFontSize:
		v.zoom(Zoom{Steps: 1})
		return true
	case ActionDecreaseFontSize:
		v.zoom(Zoom{Steps: -1})
		return true
	case ActionResetFontSize:
		v.zoom(Zoom{Reset: true})
		return true
	case ActionScrollPageUp, ActionScrollPageDown, ActionScrollToTop, ActionScrollToBottom:
		return v.scrollBack(a)
	}
	return false
}

// zoom zooms, as OnZoom takes it or the terminal does.
func (v *view) zoom(z Zoom) {
	if on := v.t.opts.OnZoom; on != nil && on(z) {
		return
	}
	v.t.zoom(z)
}

// scrollBack scrolls the scrollback as an action does, but for
// full-screen programs, which have none, and reports whether it did.
func (v *view) scrollBack(a Action) bool {
	t := v.t
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil || t.term.AltScreen() {
		return false
	}
	_, rows := t.term.Size()
	page := max(rows-1, 1)
	prev := t.term.Scrollbar().Offset
	switch a {
	case ActionScrollPageUp:
		t.term.ScrollBy(-page)
	case ActionScrollPageDown:
		t.term.ScrollBy(page)
	case ActionScrollToTop:
		t.term.ScrollToTop()
	case ActionScrollToBottom:
		t.term.ScrollToBottom()
	}
	if sb := t.term.Scrollbar(); sb.Total > sb.Len && sb.Offset != prev {
		v.flashScrollbar()
	}
	v.invalidate()
	return true
}

// clearScreen clears as ActionClearScreen does (Terminal.ClearScreen), or
// has Options.OnClear clear, letting go of the selection and scrolling to
// the bottom; it reports whether it cleared. A full-screen program's
// screen, which this would break, is left alone, as in Ghostty, and
// OnClear is not asked.
func (v *view) clearScreen() bool {
	t := v.t
	if t.ReadOnly() { // Posse: 必须在应用的 OnClear 写操作之前截住。
		return false
	}
	t.mu.Lock()
	if t.term == nil || t.term.AltScreen() {
		t.mu.Unlock()
		return false
	}
	t.term.SetSelection(nil)
	t.term.ScrollToBottom()
	t.mu.Unlock()
	if on := t.opts.OnClear; on != nil && on(ClearScreen) {
		v.invalidate()
		return true
	}
	return t.ClearScreen()
}

// KeyReleased reports a key let go of to the program, or sends a key
// that typed no text (ui.TextClient).
func (v *view) KeyReleased(ev ui.KeyEvent) bool {
	if ev.Key == ui.KeyUnknown {
		return false
	}
	k, unshifted := vtKey(ev.Key)
	if v.blockedKeys[k] {
		delete(v.blockedKeys, k)
		if v.pending != nil && v.pending.key == k {
			v.pending = nil
		}
		return true
	}
	if p := v.pending; p != nil && p.taken && p.key == k {
		// The release of a key OnKey or a keybind took, Command held or
		// not.
		v.pending = nil
		return true
	}
	command := false
	if p := v.pending; p != nil && p.sent && p.key == k {
		v.pending = nil // sent as it went down
		command = p.command
	}
	if k == vt.KeyUnidentified || ev.Mods&ui.Super != 0 && !command {
		return false
	}
	if p := v.pending; p != nil && p.key == k {
		v.pending = nil
		// No text came, as for Control, Alt and a letter on Windows,
		// where they may type one: the key alone.
		action := vt.KeyPress
		if p.repeat {
			action = vt.KeyRepeat
		}
		text := ""
		if p.mods&ui.Ctrl == 0 {
			text = string(p.unshifted) // what the key types on a US keyboard
			if p.mods&ui.Shift != 0 {
				text = shiftedText(ev.Key, p.unshifted)
			}
		}
		v.sendKey(vt.KeyEvent{Action: action, Key: p.key, Mods: vtMods(p.mods), Text: text, Unshifted: p.unshifted})
	}
	return v.encodeKey(vt.KeyEvent{Action: vt.KeyRelease, Key: k, Mods: vtMods(ev.Mods), Unshifted: unshifted}, false)
}

// typed sends text typed or committed by an input method.
func (v *view) typed(text string) {
	v.preedit = ""
	p := v.pending
	v.pending = nil
	if p != nil && (p.taken || p.sent) {
		v.pending = p // Posse: 文字事件不结束按键，继续吞掉对应的松开。
		return
	}
	// Posse: OnText may take the text; the key's release goes with it.
	if on := v.t.opts.OnText; on != nil && on(text) {
		if p != nil {
			p.taken = true
			v.pending = p
		}
		return
	}
	if p == nil {
		// Text without a key: of an input method, or every key typing
		// text on Linux.
		r, size := utf8.DecodeRuneInString(text)
		if size != len(text) || r == utf8.RuneError {
			v.sendText(text)
			return
		}
		k, unshifted, shift := keyOfRune(r)
		mods := ui.Modifiers(0)
		if shift {
			mods = ui.Shift
		}
		p = &pendingKey{key: k, unshifted: unshifted, mods: mods}
	}
	if utf8.RuneCountInString(text) > 1 {
		v.sendText(text)
		return
	}
	mods := p.mods
	if goos == "windows" && mods&(ui.Ctrl|ui.Alt) == ui.Ctrl|ui.Alt {
		// AltGr made the character: the encoder would make a Control
		// sequence of it with Control held, consumed or not (#1203).
		mods &^= ui.Ctrl | ui.Alt
	}
	var consumed vt.Mods
	r, _ := utf8.DecodeRuneInString(text)
	if r != p.unshifted {
		// Shift or Option made the character.
		consumed = vtMods(mods & (ui.Shift | ui.Alt))
	}
	action := vt.KeyPress
	if p.repeat {
		action = vt.KeyRepeat
	}
	v.sendKey(vt.KeyEvent{Action: action, Key: p.key, Mods: vtMods(mods), Consumed: consumed, Text: text, Unshifted: p.unshifted})
}

// sendKey sends a key, scrolling to the bottom and clearing the selection
// as Ghostty does when it sends something.
func (v *view) sendKey(k vt.KeyEvent) {
	if v.encodeKey(k, true) {
		v.blinkStart = v.now()
	}
}

func (v *view) encodeKey(k vt.KeyEvent, press bool) bool {
	t := v.t
	if t.ReadOnly() { // Posse: 不因无效输入清掉选区或跳回底部。
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return false
	}
	var b []byte
	if t.input.on {
		b = encodeWin32Key(k)
	} else {
		if v.keys == nil {
			var err error
			if v.keys, err = vt.NewKeyEncoder(); err != nil {
				return false
			}
		}
		v.keys.Sync(t.term, t.opts.OptionAsAlt)
		b = v.keys.Encode(k)
	}
	if len(b) == 0 {
		b = controlKey(k)
	}
	if len(b) == 0 {
		return false
	}
	if k.Action != vt.KeyRelease {
		t.markUserInput()
	}
	t.in.push(append([]byte(nil), b...))
	if press {
		t.term.ScrollToBottom()
		t.term.SetSelection(nil)
	}
	return true
}

// controlKeys are the Control keys Ghostty's legacy encoding leaves to
// fixterms' CSI u, which it makes of a key's text only: these keys come
// without text, as Control keys do, and it sends nothing for them. xterm
// and most terminals send their C0 controls, which shells and editors
// read: Ctrl+I is Tab, Ctrl+M Enter and Ctrl+[ Esc.
var controlKeys = map[vt.Key]string{vt.KeyI: "\t", vt.KeyM: "\r", vt.KeyBracketLeft: "\x1b"}

// controlKey returns the C0 control of a Control key the encoder sent
// nothing for, as other Control keys send theirs (Ctrl+C is ^C). The
// Kitty keyboard protocol encodes these keys itself, so they never come
// here with it.
func controlKey(k vt.KeyEvent) []byte {
	c, ok := controlKeys[k.Key]
	if !ok || k.Action == vt.KeyRelease || k.Mods != vt.ModCtrl || k.Text != "" {
		return nil
	}
	return []byte(c)
}

// sendText sends text that is no key, as of an input method.
func (v *view) sendText(text string) {
	t := v.t
	if t.ReadOnly() { // Posse: 保留查看位置与选区。
		return
	}
	t.mu.Lock()
	if t.term != nil {
		t.term.ScrollToBottom()
		t.term.SetSelection(nil)
	}
	t.mu.Unlock()
	t.markUserInput()
	t.Send([]byte(text))
	v.blinkStart = v.now()
}

// selected reports whether there is a selection to copy.
func (v *view) selected() bool {
	t := v.t
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return false
	}
	text, ok := t.term.SelectionText()
	return ok && text != ""
}

// copyKeyPerformable reports whether the Edit menu's Copy key on macOS,
// Command+C, is bound to a performable copy.
func (v *view) copyKeyPerformable() bool {
	b, ok := v.t.binding(ui.Super, ui.KeyC)
	return goos == "darwin" && ok && b.Action == ActionCopy && b.Performable
}

// copy copies the selection, letting go of it with clear, and reports
// whether there was one.
func (v *view) copy(clear bool) bool {
	t := v.t
	t.mu.Lock()
	text, ok := "", false
	if t.term != nil {
		if text, ok = t.selectionText(); ok && text != "" && clear { // Posse
			t.term.SetSelection(nil)
		}
	}
	t.mu.Unlock()
	if !ok || text == "" {
		return false
	}
	v.c.Clipboard().SetText(text)
	v.copied(text, CopyUser)
	if clear {
		v.invalidate()
	}
	return true
}

// copied tells Options.OnCopy of text the terminal wrote to the
// clipboard.
func (v *view) copied(text string, by CopySource) {
	if on := v.t.opts.OnCopy; on != nil {
		on(text, by)
	}
}

// paste pastes the clipboard and reports whether it held anything. It
// reads, on the main thread, as the paste starts, every format for
// Options.OnPaste, those the program can read for one that reads the
// clipboard itself (mode 5522), and else only the text, so that pasting
// into a shell converts no image for nothing. The program's read comes
// later, from the terminal's goroutine, where the clipboard cannot be
// read: it reads what was read here.
func (v *view) paste() bool {
	t := v.t
	if t.ReadOnly() { // Posse: 不读取剪贴板，也不触发应用的图片上传回调。
		return false
	}
	held := v.c.Clipboard().Formats()
	if len(held) == 0 {
		return false
	}
	var d transfer.Data
	switch {
	case t.opts.OnPaste != nil:
		d = v.c.Clipboard().Data()
		if t.opts.OnPaste(d) {
			return true
		}
	case t.readsClipboard():
		var formats []transfer.Format
		for _, f := range held {
			if offerMIME(f) != "" {
				formats = append(formats, f)
			}
		}
		d = v.c.Clipboard().Data(formats...)
	default:
		d = v.c.Clipboard().Data(transfer.Text)
	}
	t.pasteData(d, held)
	return true
}

// clearSelection lets go of the selection.
func (v *view) clearSelection() {
	t := v.t
	t.mu.Lock()
	if t.term != nil {
		t.term.SetSelection(nil)
	}
	t.mu.Unlock()
	v.invalidate()
}

func (v *view) selectAll() {
	t := v.t
	t.mu.Lock()
	text := ""
	if t.term != nil {
		if s, ok := t.term.SelectAll(); ok {
			t.term.SetSelection(&s)
			if t.opts.CopyOnSelect == CopyOnSelectClipboard {
				text, _ = t.selectionText() // Posse
			}
		}
	}
	t.mu.Unlock()
	if text != "" {
		// Outside the lock, which the clipboard may hold up while
		// another program has it.
		v.c.Clipboard().SetText(text)
		v.copied(text, CopySelect)
	}
	t.redraw()
}

// cellAt returns the cell under a point of the element, in DIPs, within
// the grid.
func (v *view) cellAt(x, y float32) (col, row int) {
	if v.cellW == 0 {
		return 0, 0
	}
	col = int(math.Floor(float64((x*v.scale - float32(v.ox)) / float32(v.cellW))))
	row = int(math.Floor(float64((y*v.scale - float32(v.oy)) / float32(v.cellH))))
	return max(0, min(col, v.cols-1)), max(0, min(row, v.rows-1))
}

// pointerEvent reports the pointer to the program that takes the mouse, or
// selects.
func (v *view) pointerEvent(ev ptrEvent) bool {
	t := v.t
	v.pointer = [2]float32{ev.x, ev.y}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil || v.cellW == 0 {
		return false
	}
	if ev.kind == ui.PointerCancel {
		// The system took the press: what it did ends.
		v.selecting, v.extending, v.ticking, v.barHeld, v.linkPress = false, false, false, false, false
		v.reporting, v.middleHeld = false, false
		v.linkDown = nil
		return true
	}
	if v.middleHeld && ev.button == 2 {
		// Keep the drag and release even if the application starts
		// tracking the mouse or Shift is released during the press.
		v.middleHeld = ev.kind == ui.PointerMove
		if ev.kind != ui.PointerPress {
			return true
		}
	}
	if v.linkPress {
		// The press opened a link: its moves and its release are no one
		// else's.
		v.linkPress = ev.kind != ui.PointerRelease && ev.kind != ui.PointerCancel
		return true
	}
	if v.scrollbarEvent(ev) {
		return true
	}
	// Posse: over a link, Command held or not, a hand and an underline.
	link, path, hover := v.hoverUnder(ev.x, ev.y)
	if v.setHover(link, path, hover) {
		v.invalidate()
	}
	// Command over a link: a click opens it, before a program that takes
	// the mouse sees it. Posse: the link is the one under the pointer,
	// found once.
	if ev.mods&ui.Cmd == 0 {
		link = ""
	}
	if link != "" && ev.kind == ui.PointerPress && ev.button == 0 {
		v.opening, v.openingPath, v.openingMods, v.linkPress = link, path, ev.mods, true
		return true
	}
	tracking := !t.ReadOnly() && t.term.MouseTracking() && ev.mods&ui.Shift == 0 // Posse: 查看无需按 Shift 也能选字。
	// Posse: a plain click on a link opens it too, at the release; a press
	// that drags further than a few DIPs selects as ever.
	if p := v.linkDown; p != nil {
		switch ev.kind {
		case ui.PointerMove:
			if math.Hypot(float64(ev.x-v.pressAt[0]), float64(ev.y-v.pressAt[1])) > 4 {
				v.linkDown = nil
			}
		case ui.PointerRelease:
			v.linkDown = nil
			if ev.button == 0 {
				v.opening, v.openingPath, v.openingMods = p.link, p.path, 0
				if v.selecting {
					v.selecting, v.ticking = false, false
					t.term.SetSelection(nil)
				}
				return true
			}
		}
	}
	if t.hovered.link != "" && ev.kind == ui.PointerPress && ev.button == 0 && ev.mods&(ui.Shift|ui.Alt|ui.Ctrl) == 0 {
		v.linkDown, v.pressAt = &posseLink{t.hovered.link, t.hovered.path}, [2]float32{ev.x, ev.y}
		// The program that takes the mouse does not get a press on a link:
		// it starts a selection here, so a drag selects even then; its
		// moves and release follow the selection, not the program.
		tracking = false
	}
	if tracking && !v.selecting || v.reporting {
		return v.report(ev)
	}
	if ev.kind == ui.PointerPress && ev.button == 2 && t.opts.MiddleClickPaste {
		v.middleHeld, v.middlePaste = true, true
		return true
	}
	if v.gesture == nil {
		g, err := vt.NewGesture(uint64(500*time.Millisecond), 5*float64(v.scale))
		if err != nil {
			return false
		}
		v.gesture = g
	}
	col, row := v.cellAt(ev.x, ev.y)
	px, py := float64(ev.x*v.scale), float64(ev.y*v.scale)
	switch ev.kind {
	case ui.PointerPress:
		if ev.button != 0 {
			return false // the context menu
		}
		if ev.mods&ui.Alt != 0 && v.clickToMove(col, row) {
			return true
		}
		ref, ok := t.term.CellAt(col, row)
		if !ok {
			return false
		}
		v.selecting = true
		v.extending = ev.mods&ui.Shift != 0 && t.term.ExtendSelection(ref)
		if v.extending {
			v.gesture.Reset(t.term)
			return true
		}
		if s, ok := v.gesture.Press(t.term, ref, px, py, uint64(v.now().UnixNano())); ok {
			t.term.SetSelection(&s)
		} else {
			t.term.SetSelection(nil)
		}
		return true
	case ui.PointerMove:
		if !v.selecting {
			return false
		}
		ref, ok := t.term.CellAt(col, row)
		if !ok {
			return true
		}
		if v.extending {
			t.term.ExtendSelection(ref)
			v.ticking = v.selectionScrollDirection() != 0
			return true
		}
		if s, ok := v.gesture.Drag(t.term, ref, px, py, v.geometry(), ev.mods&ui.Alt != 0); ok {
			t.term.SetSelection(&s)
		}
		v.ticking = v.gesture.Autoscroll(t.term) != 0
		return true
	case ui.PointerRelease:
		if !v.selecting || ev.button != 0 {
			return false
		}
		v.selecting, v.ticking = false, false
		ref, ok := t.term.CellAt(col, row)
		if v.extending {
			v.extending = false
		} else if ok {
			v.gesture.Release(t.term, &ref)
		} else {
			v.gesture.Release(t.term, nil)
		}
		if t.opts.CopyOnSelect == CopyOnSelectClipboard {
			if text, ok := t.selectionText(); ok { // Posse
				v.copying = text
			}
		}
		return true
	}
	return false
}

// linkSpan is the cells of a link in the viewport, in its first row and
// the rows after it, columns x[i][0] up to x[i][1] of row+i; the zero span
// is no link. Posse: a link a long line wrapped spans its rows, each with
// its own columns, the indent a program broke it onto left out.
type linkSpan struct {
	row, rows int
	x         [linkRows][2]int
}

// linkRows is the most rows a link's span holds; the rest of a longer
// one takes no underline.
const linkRows = 16

func (s linkSpan) on() bool { return s.rows > 0 }

// cells returns the columns of the span in row y, x0 up to x1, which are
// equal outside it. (Posse)
func (s linkSpan) cells(y int) (x0, x1 int) {
	if y < s.row || y >= s.row+s.rows {
		return 0, 0
	}
	return s.x[y-s.row][0], s.x[y-s.row][1]
}

// spanOf returns the span of the cells at places at, row*cols+col, in
// order. (Posse)
func (v *view) spanOf(at []int) linkSpan {
	var s linkSpan
	if len(at) == 0 {
		return s
	}
	s.row = at[0] / v.cols
	for _, p := range at {
		i, x := p/v.cols-s.row, p%v.cols
		if i >= linkRows {
			break
		}
		if i >= s.rows {
			s.rows, s.x[i] = i+1, [2]int{x, x + 1}
		}
		s.x[i] = [2]int{min(s.x[i][0], x), max(s.x[i][1], x+1)}
	}
	return s
}

// HoveredLink returns the link Command (Control elsewhere) is held over
// in the view, which a click opens and which shows underlined, as
// Options.OpenLink takes it; whether it is a file path; and the rectangle
// of its cells in DIPs, relative to the view: around the rows it wraps
// over, for one that does. It returns "" over no link,
// or while no view shows the terminal. An app shows a preview of a link
// with it, over the view: read it in the view function, after View.
func (t *Terminal) HoveredLink() (link string, path bool, at ui.Rect) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.hovered.link, t.hovered.path, t.hovered.at
}

type hoveredLink struct {
	link string
	path bool
	at   ui.Rect
}

// setHover keeps the underline's cells and a snapshot for callers of
// HoveredLink, which can run off the main thread. t.mu is held.
func (v *view) setHover(link string, path bool, span linkSpan) bool {
	h := hoveredLink{link, path, v.linkRect(span)}
	changed := v.hover != span || v.t.hovered != h
	v.hover, v.t.hovered = span, h
	return changed
}

// reportHover calls the app after releasing the terminal's locks.
func (v *view) reportHover(h hoveredLink) {
	if on := v.t.opts.OnHoverLink; on != nil && h.link != v.reportedLink.link {
		v.reportedLink = h
		on(h.link)
	}
}

func (v *view) linkRect(h linkSpan) ui.Rect {
	if !h.on() || v.scale == 0 {
		return ui.Rect{}
	}
	cw, ch := float32(v.cellW)/v.scale, float32(v.cellH)/v.scale
	x0, x1 := h.x[0][0], h.x[0][1]
	for _, x := range h.x[1:h.rows] {
		x0, x1 = min(x0, x[0]), max(x1, x[1])
	}
	return ui.Rect{
		X: float32(v.ox)/v.scale + float32(x0)*cw,
		Y: float32(v.oy)/v.scale + float32(h.row)*ch,
		W: float32(x1-x0) * cw,
		H: float32(h.rows) * ch,
	}
}

// posseLink is a link and whether it is a file path. (Posse)
type posseLink struct {
	link string
	path bool
}

// hoverUnder is the link under (x, y), Command held or not, whether it
// is a file path, and its cells: none while the primary button selects or
// the program has a press, over the scroll bar, or when Options.LinkUsable
// says it cannot open; t.mu is held. (Posse)
func (v *view) hoverUnder(x, y float32) (link string, path bool, at linkSpan) {
	if v.selecting || v.reporting || v.cellW == 0 || v.t.term == nil || v.overScrollbar(x, y) {
		return "", false, linkSpan{}
	}
	link, path, at = v.linkAt(v.cellAt(x, y))
	if f := v.t.opts.LinkUsable; link != "" && f != nil && !f(link) {
		return "", false, linkSpan{}
	}
	return link, path, at
}

// scrollbarStrip is how wide the strip at the right edge is over which the
// scroll bar takes the pointer, in DIPs.
const scrollbarStrip = 12

// overScrollbar reports whether the scroll bar takes the pointer at (x, y):
// over its strip while there is a scrollback, which shows the bar, or
// while it is dragged; t.mu is held.
func (v *view) overScrollbar(x, y float32) bool {
	if v.barHeld {
		return true
	}
	width := v.barStyle.TrackWidth
	if width <= 0 {
		width = scrollbarStrip
	}
	w, h := v.size[0], v.size[1]
	if x < w-width || x >= w || y < 0 || y >= h {
		return false
	}
	sb := v.t.term.Scrollbar()
	return sb.Total > sb.Len
}

// scrollbarEvent drags the scroll bar, and reports whether it took the
// event: a press on the thumb holds it where it is pressed, and one on the
// rest of the strip by its middle, which comes to the pointer; the moves
// until the release scroll the scrollback along. t.mu is held.
func (v *view) scrollbarEvent(ev ptrEvent) bool {
	if over := v.overScrollbar(ev.x, ev.y); over != v.overBar {
		v.overBar = over
		v.invalidate() // the pointer's shape
	}
	switch {
	case v.barHeld && ev.kind == ui.PointerRelease && ev.button == 0:
		v.barHeld = false
		if sb := v.t.term.Scrollbar(); sb.Total > sb.Len {
			v.flashScrollbar()
		}
		v.invalidate()
	case v.barHeld:
		v.dragScrollbar(ev.y)
	case v.overBar && ev.kind == ui.PointerPress && ev.button == 0:
		b := bar(v.t.term.Scrollbar(), ui.Rect{H: v.size[1]})
		b.Style = v.barStyle
		y, h := b.Thumb()
		v.barGrab = h / 2
		if ev.y >= y && ev.y < y+h {
			v.barGrab = ev.y - y
		}
		v.barHeld = true
		v.dragScrollbar(ev.y)
	default:
		return false
	}
	return true
}

// dragScrollbar scrolls the scrollback so that the thumb's top is barGrab
// above y; t.mu is held.
func (v *view) dragScrollbar(y float32) {
	term := v.t.term
	sb := term.Scrollbar()
	if sb.Total <= sb.Len {
		return
	}
	b := bar(sb, ui.Rect{H: v.size[1]})
	b.Style = v.barStyle
	to := int(math.Round(float64(b.OffsetAt(y - v.barGrab))))
	if d := to - int(sb.Offset); d != 0 {
		term.ScrollBy(d)
		v.invalidate()
	}
}

// linkAt is the link at the cell: a hyperlink (OSC 8), a URL printed as
// text, or with Options.OpenLink a file path, or ""; t.mu is held.
//
// Posse: it reads the cell's line across the rows it wrapped into, so a
// link a long line broke shows and opens whole: the rows the terminal
// soft-wrapped, and for a path also those a program broke itself after a
// slash, as Codex does. Such a path that Options.LinkUsable cannot open is
// rather the row's own.
func (v *view) linkAt(col, row int) (link string, path bool, at linkSpan) {
	t := v.t
	if col < 0 || col >= v.cols || row < 0 || row >= v.rows {
		return "", false, linkSpan{}
	}
	r := v.newRows()
	if url := v.hyperlinkAt(col, row); url != "" {
		// The hyperlink's cells are those around the cell with its URL.
		top, bottom := r.line(row, false)
		cell := func(i int) (int, int) { return i % v.cols, i / v.cols }
		a, b := row*v.cols+col, row*v.cols+col+1
		for a > top*v.cols && v.hyperlinkAt(cell(a-1)) == url {
			a--
		}
		for b < (bottom+1)*v.cols && v.hyperlinkAt(cell(b)) == url {
			b++
		}
		cells := make([]int, 0, b-a)
		for i := a; i < b; i++ {
			cells = append(cells, i)
		}
		return url, false, v.spanOf(cells)
	}
	text, cols := r.text(row, false)
	if url, at := v.matchLink(urlPattern, text, cols, col, row); url != "" {
		return url, false, at
	}
	if t.opts.OpenLink == nil && t.opts.LinkClick == nil {
		return "", false, linkSpan{}
	}
	if tag, at := v.matchLink(imageTagPattern, text, cols, col, row); tag != "" {
		return tag, true, at
	}
	if text, cols := r.text(row, true); len(text) > 0 {
		p, at := v.matchLink(pathPattern, text, cols, col, row)
		if usable := t.opts.LinkUsable; p != "" && (at.rows == 1 || usable == nil || usable(p)) {
			return p, true, at
		}
	}
	if p, at := v.matchLink(pathPattern, text, cols, col, row); p != "" {
		return p, true, at
	}
	return "", false, linkSpan{}
}

// rows reads the rows of the viewport for linkAt, each once. (Posse)
type rows struct {
	v     *view
	texts [][]rune
	cols  [][]int
	read  []bool
	wraps []int8 // 0 not read yet, 1 wraps, -1 does not
}

func (v *view) newRows() *rows {
	return &rows{v: v, texts: make([][]rune, v.rows), cols: make([][]int, v.rows), read: make([]bool, v.rows), wraps: make([]int8, v.rows)}
}

// row returns the text of row y, and the column of each of its runes.
func (r *rows) row(y int) ([]rune, []int) {
	if !r.read[y] {
		r.texts[y], r.cols[y] = r.v.t.term.RowText(y)
		r.read[y] = true
	}
	return r.texts[y], r.cols[y]
}

// wrapped reports whether row y soft-wraps into the next.
func (r *rows) wrapped(y int) bool {
	if r.wraps[y] == 0 {
		r.wraps[y] = -1
		if r.v.t.term.RowWrapped(y) {
			r.wraps[y] = 1
		}
	}
	return r.wraps[y] > 0
}

// line returns the first and the last row of the line row is in: the rows
// soft-wrapped, and with broken those broken after a path's slash.
func (r *rows) line(row int, broken bool) (top, bottom int) {
	joins := func(y int) bool {
		return r.wrapped(y) || broken && r.brokenAfter(y)
	}
	top, bottom = row, row
	for top > 0 && joins(top-1) {
		top--
	}
	for bottom < len(r.read)-1 && joins(bottom) {
		bottom++
	}
	return top, bottom
}

// brokenAfter reports whether a program broke a path at the end of row y
// onto the next row itself: the row ends, before blanks, in a slash after
// one more in the same word, and the next row holds something.
func (r *rows) brokenAfter(y int) bool {
	if y+1 >= len(r.read) {
		return false
	}
	text, _ := r.row(y)
	word := strings.TrimRight(string(text), " ")
	if k := strings.LastIndexByte(word, ' '); k >= 0 {
		word = word[k+1:]
	}
	if !strings.HasSuffix(word, "/") || !strings.Contains(word[:len(word)-1], "/") {
		return false
	}
	next, _ := r.row(y + 1)
	return strings.TrimSpace(string(next)) != ""
}

// text returns the text of the line row is in, as line joins it, and the
// place of each of its runes, row*cols+col. Rows a program broke itself
// leave out the blanks around the break.
func (r *rows) text(row int, broken bool) (text []rune, at []int) {
	top, bottom := r.line(row, broken)
	n := r.v.cols
	for y := top; y <= bottom; y++ {
		tx, cs := r.row(y)
		a, b := 0, len(tx)
		if broken && y > top && !r.wrapped(y-1) {
			for a < b && tx[a] == ' ' {
				a++
			}
		}
		if broken && y < bottom && !r.wrapped(y) {
			for b > a && tx[b-1] == ' ' {
				b--
			}
		}
		text = append(text, tx[a:b]...)
		for _, x := range cs[a:b] {
			at = append(at, y*n+x)
		}
	}
	return text, at
}

// matchLink returns the match of re in the line text, whose runes are at
// places at, at column col of row, and its cells: none when the cell is
// one of the blanks left out around a break. (Posse)
func (v *view) matchLink(re *regexp.Regexp, text []rune, at []int, col, row int) (string, linkSpan) {
	u, start, end := matchIndex(re, text, at, row*v.cols+col)
	if u == "" {
		return "", linkSpan{}
	}
	s := v.spanOf(at[start:end])
	// Rows past those the span holds take no underline, but open it too.
	if x0, x1 := s.cells(row); row < s.row+linkRows && (col < x0 || col >= x1) {
		return "", linkSpan{}
	}
	return u, s
}

// hyperlinkAt is the URL of the hyperlink (OSC 8) at the cell, or ""; t.mu
// is held.
func (v *view) hyperlinkAt(col, row int) string {
	if ref, ok := v.t.term.CellAt(col, row); ok {
		return v.t.term.Hyperlink(ref)
	}
	return ""
}

// geometry is the grid in pixels, for selection gestures.
func (v *view) geometry() vt.Geometry {
	return vt.Geometry{Columns: v.cols, CellWidth: v.cellW, PadLeft: v.ox, Height: v.oy + v.rows*v.cellH}
}

// autoscroll scrolls a selection dragged past the top or the bottom; t.mu
// is held.
func (v *view) autoscroll() {
	t := v.t
	dir := 0
	if v.extending {
		dir = v.selectionScrollDirection()
	} else {
		dir = v.gesture.Autoscroll(t.term)
	}
	if dir == 0 || !v.selecting {
		v.ticking = false
		return
	}
	prev := t.term.Scrollbar().Offset
	t.term.ScrollBy(dir)
	if sb := t.term.Scrollbar(); sb.Total > sb.Len && sb.Offset != prev {
		v.flashScrollbar()
	}
	col, row := v.cellAt(v.pointer[0], v.pointer[1])
	if v.extending {
		if ref, ok := t.term.CellAt(col, row); ok {
			t.term.ExtendSelection(ref)
		}
		return
	}
	if s, ok := v.gesture.Tick(t.term, col, row, float64(v.pointer[0]*v.scale), float64(v.pointer[1]*v.scale), v.geometry(), false); ok {
		t.term.SetSelection(&s)
	}
}

// selectionScrollDirection follows a Shift-click drag past either edge.
func (v *view) selectionScrollDirection() int {
	y := v.pointer[1] * v.scale
	if y < float32(v.oy) {
		return -1
	}
	if y >= float32(v.oy+v.rows*v.cellH) {
		return 1
	}
	return 0
}

// report reports the pointer to the program; t.mu is held.
func (v *view) report(ev ptrEvent) bool {
	t := v.t
	if v.mouse == nil {
		m, err := vt.NewMouseEncoder()
		if err != nil {
			return false
		}
		v.mouse = m
	}
	button := []int{vt.ButtonLeft, vt.ButtonRight, vt.ButtonMiddle}
	var action vt.MouseAction
	b := vt.ButtonNone
	switch ev.kind {
	case ui.PointerPress:
		action = vt.MousePress
		v.reporting = true
	case ui.PointerRelease:
		action = vt.MouseRelease
		v.reporting = false
	default:
		action = vt.MouseMotion
	}
	if ev.button >= 0 && ev.button < len(button) {
		b = button[ev.button]
	}
	pressed := v.reporting
	v.mouse.Sync(t.term, v.ox*2+v.cols*v.cellW, v.oy*2+v.rows*v.cellH, v.cellW, v.cellH, v.ox, v.oy, pressed)
	out := v.mouse.Encode(action, b, vtMods(ev.mods), ev.x*v.scale, ev.y*v.scale)
	if len(out) > 0 {
		if ev.kind == ui.PointerPress || ev.kind == ui.PointerRelease {
			t.markUserInput()
		}
		t.in.push(append([]byte(nil), out...))
	}
	return ev.kind != ui.PointerMove || len(out) > 0
}

// wheelRows turns dy DIPs of a mouse wheel's notches (scrolling that is
// not Precise) on goos into the rows the terminal scrolls. A notch scrolls
// three rows on macOS and Linux, and on Windows as many as its "lines to
// scroll" setting asks, 3 unless changed, as Windows Terminal does. The
// DIPs are what the backends send: 40 a line on macOS (internal/darwin),
// 50 a step on Linux (internal/linux), and 33 a line of the setting on
// Windows (internal/windows), where a notch sends that many lines.
func wheelRows(dy float32, goos string) float32 {
	switch goos {
	case "windows":
		return dy / 33
	case "linux":
		return dy / 50 * 3
	}
	return dy / 40 * 3
}

// scroll scrolls the scrollback, or reports the wheel to the program.
func (v *view) scroll(ev ui.ScrollEvent) bool {
	defer v.invalidate()
	t := v.t
	if v.cellH == 0 {
		return false
	}
	zooming := ev.Mods&ui.Cmd != 0 && !t.opts.NoWheelZoom // Posse: NoWheelZoom
	if ev.Precise {
		// A touchpad gesture keeps what it began as, even if Command comes
		// down while its momentum still runs.
		if !ev.Momentum {
			v.scrollZoom = zooming
		}
		zooming = v.scrollZoom
	}
	if zooming {
		// Rolling up is a step up. DY is the scroll offset's change, so up
		// comes negative; a wheel's event is a notch, a trackpad's many
		// small moves, which add up to a step by 40.
		if !ev.Precise {
			switch {
			case ev.DY < 0:
				v.zoom(Zoom{Steps: 1})
			case ev.DY > 0:
				v.zoom(Zoom{Steps: -1})
			}
			return true
		}
		v.zoomed -= ev.DY
		if steps := int(v.zoomed / 40); steps != 0 {
			v.zoomed -= float32(steps) * 40
			v.zoom(Zoom{Steps: steps})
		}
		return true
	}
	// A terminal only scrolls vertically. A sideways wheel goes to a program
	// that asked for the mouse, as the wheel's left and right buttons, and
	// otherwise to the handlers around the view, as a trackpad swipe.
	horizontal := ev.DX != 0 && (ev.DY == 0 || (ev.Precise && math.Abs(float64(ev.DX)) > math.Abs(float64(ev.DY))))
	t.mu.Lock()
	tracked := horizontal && t.term != nil && v.wheelTracked(ev.Mods)
	m := t.opts.ScrollMultiplier
	t.mu.Unlock()
	if horizontal && !tracked {
		return false
	}
	ch := float32(v.cellH) / v.scale
	delta := ev.DY
	acc := &v.scrolled
	if horizontal {
		delta = ev.DX
		acc = &v.scrolledX
	}
	*acc += m.rows(delta, ch, ev.Precise, runtime.GOOS) * ch
	rows := int(*acc / ch)
	*acc -= float32(rows) * ch
	if rows == 0 {
		return true
	}
	// OnScroll runs unlocked: it may call the terminal's methods, as Feed.
	// A sideways wheel is the program's, never a scroll of the scrollback.
	if on := t.opts.OnScroll; on != nil && !horizontal && v.wheelScrollsBack(ev.Mods) && on(rows) {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.term == nil {
		return false
	}
	switch {
	case v.wheelTracked(ev.Mods):
		if v.mouse == nil {
			m, err := vt.NewMouseEncoder()
			if err != nil {
				return false
			}
			v.mouse = m
		}
		v.mouse.Sync(t.term, v.ox*2+v.cols*v.cellW, v.oy*2+v.rows*v.cellH, v.cellW, v.cellH, v.ox, v.oy, false)
		button := vt.WheelDown
		switch {
		case horizontal && rows < 0:
			button = vt.WheelLeft
		case horizontal:
			button = vt.WheelRight
		case rows < 0:
			button = vt.WheelUp
		}
		for range abs(rows) {
			if out := v.mouse.Encode(vt.MousePress, button, vtMods(ev.Mods), ev.X*v.scale, ev.Y*v.scale); len(out) > 0 {
				t.in.push(append([]byte(nil), out...))
			}
		}
	case horizontal:
		// The program let go of the mouse since: arrows and the scrollback
		// are only vertical.
		return false
	case v.wheelArrows():
		// Full-screen programs scroll with the arrows (mode 1007).
		if v.keys == nil {
			var err error
			if v.keys, err = vt.NewKeyEncoder(); err != nil {
				return false
			}
		}
		v.keys.Sync(t.term, false)
		key := vt.KeyArrowDown
		if rows < 0 {
			key = vt.KeyArrowUp
		}
		for range abs(rows) {
			t.in.push(append([]byte(nil), v.keys.Encode(vt.KeyEvent{Action: vt.KeyPress, Key: key})...))
		}
	default:
		prev := t.term.Scrollbar().Offset
		t.term.ScrollBy(rows)
		if sb := t.term.Scrollbar(); sb.Total > sb.Len && sb.Offset != prev {
			v.flashScrollbar()
		}
	}
	return true
}

// wheelTracked reports whether the program takes the wheel as the mouse:
// Shift keeps it for the terminal. t.mu held.
func (v *view) wheelTracked(mods ui.Modifiers) bool {
	return !v.t.ReadOnly() && v.t.term.MouseTracking() && mods&ui.Shift == 0 // Posse: 查看只滚本地回滚区。
}

// wheelArrows reports whether a full-screen program takes the wheel as
// arrow keys (alternate scroll, mode 1007). t.mu held.
func (v *view) wheelArrows() bool {
	return !v.t.ReadOnly() && v.t.term.AltScreen() && v.t.term.Mode(vt.ModeAltScroll) // Posse: 不把滚轮转成输入。
}

// wheelScrollsBack reports whether the wheel scrolls the scrollback, no
// program taking it, as Options.OnScroll may then.
func (v *view) wheelScrollsBack(mods ui.Modifiers) bool {
	t := v.t
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.term != nil && !v.wheelTracked(mods) && !v.wheelArrows()
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// shiftedText returns what a key types with Shift on a US keyboard.
func shiftedText(k ui.Key, unshifted rune) string {
	for r, key := range shifted {
		if key == k {
			return string(r)
		}
	}
	if 'a' <= unshifted && unshifted <= 'z' {
		return string(unshifted - 'a' + 'A')
	}
	return string(unshifted)
}
