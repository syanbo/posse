package ui

import (
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
)

// TestTextRangeHiddenAndStyle verifies that Hidden collapses syntax markers
// to zero width while preserving rune indices, and overlapping rich ranges
// merge with last-writer-wins per attribute. (Posse)
func TestTextRangeHiddenAndStyle(t *testing.T) {
	raw := NewSignal("hello **bold** world")
	hide := NewSignal(false)
	var lines Reader[TextLines]
	tt := NewTester(func() {
		el := TextArea(raw)
		el.Style(s.Width(s.Fill), s.Height(s.Fill))
		lines = el.TrackLines()
		el.TextRanges(func() []TextRange {
			if !hide.Get() {
				return nil
			}
			return []TextRange{
				{Start: 6, End: 8, Hidden: true},
				{Start: 8, End: 12, Weight: 700, Color: s.Hex("#FF0000")},
				{Start: 12, End: 14, Hidden: true},
			}
		})
	}, 400, 200)
	tt.Frame()
	fullW := lines.Peek().ParaRect(0).W

	hide.Set(true)
	tt.Frame()
	hiddenW := lines.Peek().ParaRect(0).W
	if !(hiddenW < fullW-4) {
		t.Fatalf("Hidden markers did not shrink width: full=%v hidden=%v", fullW, hiddenW)
	}
	// Hidden runs must not appear as inline placeholder objects.
	if objs := lines.Peek().LineObjects(0); len(objs) != 0 {
		t.Fatalf("LineObjects returned %d items for hidden spans, want 0", len(objs))
	}

	// Overlapping ranges merge per attribute: later color overrides earlier,
	// while earlier italic/weight remain intact.
	tr := &textRanges{
		ranges: []TextRange{
			{Start: 0, End: 10, Color: s.Hex("#111111"), Weight: 700, Italic: true},
			{Start: 4, End: 8, Color: s.Hex("#222222"), Underline: true},
		},
	}
	tr.sortRanges()
	if len(tr.ranges) != 3 {
		t.Fatalf("got %d merged ranges, want 3: %+v", len(tr.ranges), tr.ranges)
	}
	mid := tr.ranges[1]
	if mid.Start != 4 || mid.End != 8 || mid.Color != s.Hex("#222222") || mid.Weight != 700 || !mid.Italic || !mid.Underline {
		t.Fatalf("unexpected merged middle range: %+v", mid)
	}
}

// TestTextGapsAndHang verifies Before/After spacing, Left inset, and Hang
// negative x-offset on TextArea paragraphs. (Posse)
func TestTextGapsAndHang(t *testing.T) {
	txt := NewSignal("# Heading\nBody line\nThird line")
	useGap := NewSignal(false)
	var lines Reader[TextLines]
	tt := NewTester(func() {
		el := TextArea(txt)
		el.Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16, 40))
		lines = el.TrackLines()
		el.TextGaps(func() []TextGap {
			if !useGap.Get() {
				return nil
			}
			return []TextGap{
				{Line: 0, Before: 20, After: 10, Hang: 18},
				{Line: 1, Left: 24},
			}
		})
	}, 500, 300)
	tt.Frame()
	baseH0 := lines.Peek().LineHeight(0)
	baseTop1 := lines.Peek().Top(1)

	useGap.Set(true)
	tt.Frame()
	l := lines.Peek()
	gapH0 := l.LineHeight(0)
	if gapH0 < baseH0+29 || gapH0 > baseH0+31 {
		t.Fatalf("line 0 height with Before=20 After=10: got %v, want ~%v", gapH0, baseH0+30)
	}
	if top1 := l.Top(1); top1 < baseTop1+29 {
		t.Fatalf("line 1 top did not shift by gap: base=%v got=%v", baseTop1, top1)
	}
	r0 := l.ParaRect(0)
	if r0.X != -18 || r0.Y != 20 {
		t.Fatalf("ParaRect(0) = %+v, want X=-18 Y=20", r0)
	}
	r1 := l.ParaRect(1)
	if r1.X != 24 {
		t.Fatalf("ParaRect(1).X = %v, want 24", r1.X)
	}
}

// TestTextBlocksFoldAndUnfold verifies folding multi-line ranges into fixed
// heights (including 0-height hidden fences), click hit-testing into a folded
// block, and restoring heights when unfolded. (Posse)
func TestTextBlocksFoldAndUnfold(t *testing.T) {
	txt := NewSignal("intro\n```mermaid\ngraph LR\nA-->B\n```\nafter")
	fold := NewSignal(true)
	var lines Reader[TextLines]
	var el *TextAreaElement
	tt := NewTester(func() {
		el = TextArea(txt)
		el.Style(s.Width(s.Fill), s.Height(s.Fill))
		lines = el.TrackLines()
		el.TextBlocks(func() []TextBlock {
			if !fold.Get() {
				return nil
			}
			return []TextBlock{{First: 1, Last: 4, Height: 120}}
		})
	}, 500, 400)
	tt.Frame()
	l := lines.Peek()
	top1 := l.Top(1)
	top5 := l.Top(5)
	if h := top5 - top1; h < 119.5 || h > 120.5 {
		t.Fatalf("folded block height = %v, want 120 (top1=%v top5=%v)", h, top1, top5)
	}
	// Trailing lines of a folded block must have 0 height, not estimated height.
	if l.Top(2) != top5 || l.Top(4) != top5 {
		t.Fatalf("folded trailing lines shifted top: top2=%v top4=%v top5=%v", l.Top(2), l.Top(4), top5)
	}
	// Clicking inside the folded block puts the caret at the first line of the block.
	ox, oy, _ := l.ContentOrigin()
	tt.ClickAt(Point{ox + 40, oy + top1 + 60})
	selStart, _ := el.TextSelection()
	wantStart := len("intro\n")
	if selStart != wantStart {
		t.Fatalf("click inside folded block gave caret %d, want %d", selStart, wantStart)
	}

	// Unfolding restores normal multi-line height.
	fold.Set(false)
	tt.Frame()
	l = lines.Peek()
	unfoldedH := l.Top(5) - l.Top(1)
	if unfoldedH <= 0 || unfoldedH == 120 {
		t.Fatalf("unfolded block height = %v, expected real 4-line height", unfoldedH)
	}
}

// TestTextBlockZeroHeight verifies 0-height blocks (hidden code fences) do not
// fall back to estimated line heights. (Posse)
func TestTextBlockZeroHeight(t *testing.T) {
	txt := NewSignal("```go\nfmt.Println(1)\n```")
	var lines Reader[TextLines]
	tt := NewTester(func() {
		el := TextArea(txt)
		el.Style(s.Width(s.Fill), s.Height(s.Fill))
		lines = el.TrackLines()
		el.TextBlocks([]TextBlock{
			{First: 0, Last: 0, Height: 0},
			{First: 2, Last: 2, Height: 0},
		})
	}, 500, 300)
	tt.Frame()
	l := lines.Peek()
	if l.Top(1) != 0 {
		t.Fatalf("line 1 top after 0-height line 0 = %v, want 0", l.Top(1))
	}
	if l.LineHeight(2) != 0 {
		t.Fatalf("0-height line 2 height = %v, want 0", l.LineHeight(2))
	}
}

// TestTextRangeInlineObject verifies inline placeholder objects are reported by
// TextLines.LineObjects with non-zero width and accurate rune offsets. (Posse)
func TestTextRangeInlineObject(t *testing.T) {
	txt := NewSignal("- [ ] task")
	var lines Reader[TextLines]
	tt := NewTester(func() {
		el := TextArea(txt)
		el.Style(s.Width(s.Fill), s.Height(s.Fill))
		lines = el.TrackLines()
		el.TextRanges([]TextRange{
			{Start: 0, End: 1, ObjectWidth: 18, ObjectHeight: 14, ObjectDescent: 2},
			{Start: 1, End: 6, Hidden: true},
		})
	}, 400, 200)
	tt.Frame()
	objs := lines.Peek().LineObjects(0)
	if len(objs) != 1 {
		t.Fatalf("LineObjects = %d, want 1", len(objs))
	}
	if objs[0].Index != 0 || objs[0].Rect.W != 18 {
		t.Fatalf("unexpected inline object: %+v", objs[0])
	}
}

// TestTextGapsVerticalNavigation verifies Up/Down arrow keys step cleanly
// across large Before/After TextGaps and folded/zero-height TextBlocks instead
// of getting trapped inside the current paragraph's gap padding. (Posse)
func TestTextGapsVerticalNavigation(t *testing.T) {
	txt := NewSignal("above\n## Heading\n```go\ncode\n```\nbelow")
	var el *TextAreaElement
	tt := NewTester(func() {
		el = TextArea(txt)
		el.Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(16, 40))
		el.TextGaps([]TextGap{{Line: 1, Before: 24, After: 20}}).
			TextBlocks([]TextBlock{
				{First: 2, Last: 2, Height: 0},
				{First: 4, Last: 4, Height: 0},
			})
	}, 500, 300)
	tt.Frame()
	headingStart := len("above\n")
	el.SetTextSelection(headingStart+3, headingStart+3)
	el.Focus()
	tt.Frame()
	caret, _ := el.TextSelection()
	if caret != headingStart+3 {
		t.Fatalf("setup caret = %d, want %d", caret, headingStart+3)
	}
	// Up from heading with large Before gap -> line 0 ("above").
	tt.Key(0, KeyUp)
	tt.Frame()
	caret, _ = el.TextSelection()
	if caret >= headingStart {
		t.Fatalf("Up arrow trapped on heading with large Before gap: caret=%d", caret)
	}
	// Down -> back to heading (line 1).
	tt.Key(0, KeyDown)
	tt.Frame()
	caret, _ = el.TextSelection()
	if caret < headingStart || caret >= len("above\n## Heading\n") {
		t.Fatalf("Down to heading failed: caret=%d", caret)
	}
	// Down from heading with large After gap across 0-height fence -> "code" (line 3).
	tt.Key(0, KeyDown)
	tt.Frame()
	caret, _ = el.TextSelection()
	codeStart := len("above\n## Heading\n```go\n")
	codeEnd := len("above\n## Heading\n```go\ncode")
	if caret < codeStart || caret > codeEnd {
		t.Fatalf("Down across large After gap and 0-height fence gave caret=%d, want [%d,%d]", caret, codeStart, codeEnd)
	}
	// Up from "code" across 0-height fence -> back to heading (line 1).
	tt.Key(0, KeyUp)
	tt.Frame()
	caret, _ = el.TextSelection()
	if caret < headingStart || caret >= len("above\n## Heading\n") {
		t.Fatalf("Up across 0-height fence to heading failed: caret=%d", caret)
	}
}

// TestTextAreaReplaceTextUndoAndBlockShift verifies ReplaceText preserves undo
// history, inserting lines above a folded block cleanly shifts/clears old block
// heights without leaking 0-height rows, and TextKey.Selection/Replace/SetSelection
// work inside OnTextKey. (Posse)
func TestTextAreaReplaceTextUndoAndBlockShift(t *testing.T) {
	buf := NewTextBuffer("- [ ] one\n| a |\n| --- |\n| b |\nend")
	fold := NewSignal(true)
	scroll := NewScrollState()
	var lines Reader[TextLines]
	var el *TextAreaElement
	tt := NewTester(func() {
		el = TextAreaBufferBase(buf)
		el.Style(s.Width(s.Fill), s.Height(s.Fill))
		el.TrackScroll(scroll)
		lines = el.TrackLines()
		el.TextBlocks(func() []TextBlock {
			if !fold.Get() {
				return nil
			}
			buf.Edits()
			first := 1
			if buf.LineCount() > 5 {
				first = 2
			}
			return []TextBlock{{First: first, Last: first + 2, Height: 80}}
		})
		el.OnTextKey(func(k TextKey) bool {
			if k.Key == KeyTab && k.Mods == 0 {
				a, b := k.Selection()
				k.Replace(a, b, "  ")
				k.SetSelection(a+2, a+2)
				return true
			}
			return false
		})
	}, 400, 260)
	tt.Frame()

	// 1. ReplaceText mutates buffer and is undoable via Cmd+Z.
	el.ReplaceText(3, 4, "x")
	el.Focus()
	tt.Frame()
	if got := buf.String(); got[:6] != "- [x] " {
		t.Fatalf("ReplaceText did not update TextBuffer: %q", got)
	}
	tt.Key(Cmd, KeyZ)
	tt.Frame()
	if got := buf.String(); got[:6] != "- [ ] " {
		t.Fatalf("Cmd+Z did not undo ReplaceText: %q", got)
	}

	// 1b. TextKey Selection / Replace / SetSelection inside OnTextKey.
	el.SetTextSelection(0, 0)
	tt.Key(0, KeyTab)
	tt.Frame()
	if got := buf.String(); got[:2] != "  " {
		t.Fatalf("OnTextKey Replace did not insert spaces: %q", got[:6])
	}
	if a, b := el.TextSelection(); a != 2 || b != 2 {
		t.Fatalf("OnTextKey SetSelection gave (%d, %d), want (2, 2)", a, b)
	}
	tt.Key(Cmd, KeyZ)
	tt.Frame()

	// 2. Insert a newline before the folded table and then unfold: no stale 0-height lines remain.
	buf.Replace(0, 0, "prefix\n")
	tt.Frame()
	fold.Set(false)
	tt.Frame()
	l := lines.Peek()
	for i := 0; i < l.Count(); i++ {
		if h := l.LineHeight(i); h <= 0 {
			t.Fatalf("stale 0-height line %d after inserting above block and unfolding: h=%v", i, h)
		}
	}
}

// TestTextGapFirstLineHang verifies FirstLineHang offsets only the first visual
// line outward (with matching extra width) while wrapped continuation lines
// stay aligned at Left. (Posse)
func TestTextGapFirstLineHang(t *testing.T) {
	txt := NewSignal("1. This is a long list item that wraps onto a second visual line inside a narrow box.")
	var lines Reader[TextLines]
	tt := NewTester(func() {
		el := TextArea(txt)
		el.Style(s.Width(s.Fill), s.Height(s.Fill))
		lines = el.TrackLines()
		el.TextRanges([]TextRange{
			{Start: 0, End: 1, ObjectWidth: 26, ObjectHeight: 12, ObjectDescent: 2},
			{Start: 1, End: 3, Hidden: true},
		}).TextGaps([]TextGap{{Line: 0, Left: 26, FirstLineHang: 26}})
	}, 240, 140)
	tt.Frame()

	l := lines.Peek()
	objs := l.LineObjects(0)
	if len(objs) != 1 {
		t.Fatalf("LineObjects = %d, want 1", len(objs))
	}
	if objs[0].Rect.X > 1 || objs[0].Rect.X < -1 {
		t.Fatalf("inline marker X = %v, want ~0 (Left 26 - FirstLineHang 26)", objs[0].Rect.X)
	}
	pr := l.ParaRect(0)
	if pr.X < 25 || pr.X > 27 {
		t.Fatalf("ParaRect.X = %v, want ~26", pr.X)
	}
	if pr.H < 30 {
		t.Fatalf("expected wrapped multi-line height > 30, got %v", pr.H)
	}
}

// TestScrollStatePeekYNoDynamicRebuild verifies ScrollState.PeekY reads the
// current offset without subscribing an enclosing Dynamic to scroll updates. (Posse)
func TestScrollStatePeekYNoDynamicRebuild(t *testing.T) {
	buf := NewTextBuffer(strings.Repeat("line\n", 40))
	var sc ScrollState
	builds := 0
	tt := NewTester(func() {
		Dynamic(func() {
			builds++
			el := TextAreaBufferBase(buf)
			el.Style(s.Width(s.Fill), s.Height(s.Fill)).TrackScroll(&sc)
			if sc.PeekY() == 0 {
				el.SetTextSelection(0, 0)
			}
		})
	}, 260, 120)
	tt.Frame()
	tt.Scroll(Point{X: 120, Y: 60}, 0, 80)
	tt.Frame()
	tt.Frame()
	if builds != 1 {
		t.Fatalf("Dynamic rebuilt on scroll when using PeekY: builds=%d, want 1", builds)
	}
	if sc.PeekY() <= 0 {
		t.Fatalf("PeekY = %v, want > 0 after scroll", sc.PeekY())
	}
}

// TestTextLinesLiveReadyOnFirstDrawOver verifies TextLines.Live reflects the
// just-painted layout inside DrawOver on the very first frame without waiting
// for the after-frame TrackLines sync. (Posse)
func TestTextLinesLiveReadyOnFirstDrawOver(t *testing.T) {
	buf := NewTextBuffer("- first item\n- second item\n")
	var firstReady bool
	var firstLo, firstHi int
	draws := 0
	tt := NewTester(func() {
		el := TextAreaBufferBase(buf)
		el.Style(s.Width(s.Fill), s.Height(s.Fill))
		lines := el.TrackLines()
		el.Element.DrawOver(func(_ *Painter, _ Rect) {
			draws++
			if draws == 1 {
				live := lines.Peek().Live()
				firstReady = live.Ready()
				firstLo, firstHi = live.Visible()
			}
		})
	}, 260, 140)
	tt.Frame()
	if !firstReady || firstHi < firstLo {
		t.Fatalf("first DrawOver Live() = (ready=%v, vis=%d..%d), want ready=true and non-empty visible range", firstReady, firstLo, firstHi)
	}
}

// TestTextAreaDrawUnderReadyOnFirstFrame verifies TextAreaElement.DrawUnder runs
// on the very first frame after layout/visible-line resolution and before DrawOver. (Posse)
func TestTextAreaDrawUnderReadyOnFirstFrame(t *testing.T) {
	buf := NewTextBuffer("# heading\n\n```go\nprintln(1)\n```\n")
	var order []string
	var underReady bool
	var underLo, underHi int
	var underCW float32
	tt := NewTester(func() {
		el := TextAreaBufferBase(buf)
		el.Style(s.Width(s.Fill), s.Height(s.Fill), s.Padding(12, 20))
		lines := el.TrackLines()
		el.DrawUnder(func(_ *Painter, _ Rect) {
			if len(order) == 0 {
				live := lines.Peek().Live()
				underReady = live.Ready()
				underLo, underHi = live.Visible()
				_, _, underCW = live.ContentOrigin()
			}
			order = append(order, "under")
		})
		el.Element.DrawOver(func(_ *Painter, _ Rect) {
			order = append(order, "over")
		})
	}, 260, 140)
	tt.Frame()
	if !underReady || underHi < underLo || underCW <= 0 {
		t.Fatalf("first DrawUnder Live() = (ready=%v, vis=%d..%d, cw=%v), want ready=true, non-empty visible range and cw>0", underReady, underLo, underHi, underCW)
	}
	if len(order) < 2 || order[0] != "under" || order[1] != "over" {
		t.Fatalf("paint order = %v, want [under over ...]", order)
	}
}

// TestElementSizeSettlesBeforeFirstPaint verifies Element.Size delivers the
// laid-out size and re-runs layout before the very first frame is painted so
// size-dependent styles never flash a 0×0 frame. (Posse)
func TestElementSizeSettlesBeforeFirstPaint(t *testing.T) {
	var firstPaintedPad float32 = -1
	var firstPaintedW float32 = -1
	_ = NewTester(func() {
		wrap := Box().Style(s.Width(s.Fill), s.Height(s.Fill))
		ws := wrap.Size()
		wrap.Children(func() {
			child := Box().Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.PaddingX(func() float32 {
					w := ws.Get().Width
					if w > 100 {
						return (w - 100) / 2
					}
					return 0
				}),
			)
			child.Draw(func(_ *Painter, r Rect) {
				if firstPaintedW < 0 {
					firstPaintedW = r.W
					firstPaintedPad = ws.Peek().Width
				}
			})
		})
	}, 300, 120)
	// First paint happened inside NewTester's initial Frame().
	if firstPaintedW != 300 || firstPaintedPad != 300 {
		t.Fatalf("first painted size = (w=%v, ws=%v), want (300, 300) on frame 1", firstPaintedW, firstPaintedPad)
	}
	// Resize must also settle in the same frame before paint.
	var lastPaintedPad float32
	tt2 := NewTester(func() {
		wrap := Box().Style(s.Width(s.Fill), s.Height(s.Fill))
		ws := wrap.Size()
		wrap.Children(func() {
			child := Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.PaddingX(func() float32 {
				return ws.Get().Width / 4
			}))
			child.Draw(func(_ *Painter, _ Rect) {
				lastPaintedPad = ws.Peek().Width / 4
			})
		})
	}, 200, 100)
	if lastPaintedPad != 50 {
		t.Fatalf("initial pad = %v, want 50", lastPaintedPad)
	}
	tt2.Resize(400, 100)
	if lastPaintedPad != 100 {
		t.Fatalf("resized first-frame pad = %v, want 100", lastPaintedPad)
	}
}

// TestDynamicCarryBeforeFocusNotification verifies rebuilding a focused
// TextArea via Dynamic carries its caret/selection before firing OnFocus. (Posse)
func TestDynamicCarryBeforeFocusNotification(t *testing.T) {
	buf := NewTextBuffer("alpha\nbeta\ngamma\n")
	rev := NewSignal(0)
	var seenOnFocus [2]int
	var ta *TextAreaElement
	tt := NewTester(func() {
		Dynamic(func() {
			rev.Get()
			ta = TextAreaBufferBase(buf)
			ta.Key("carry-focus").Style(s.Width(s.Fill), s.Height(s.Fill))
			ta.Element.OnFocus(func(on bool) {
				if on {
					s0, s1 := ta.TextSelection()
					seenOnFocus = [2]int{s0, s1}
				}
			})
		})
	}, 260, 140)
	tt.Frame()
	ta.Element.Focus()
	ta.SetTextSelection(7, 7)
	tt.Frame()

	seenOnFocus = [2]int{-1, -1}
	rev.Set(1)
	tt.Frame()
	if seenOnFocus != [2]int{7, 7} {
		t.Fatalf("OnFocus saw selection %v after Dynamic rebuild, want [7 7]", seenOnFocus)
	}
}

// TestElementOnScrollFallthroughToTextArea verifies Element.OnScroll chains to
// a TextArea's built-in scrollBy when the callback returns false, and consumes
// the scroll when it returns true. (Posse)
func TestElementOnScrollFallthroughToTextArea(t *testing.T) {
	buf := NewTextBuffer(strings.Repeat("line\n", 40))
	var sc ScrollState
	consume := false
	tt := NewTester(func() {
		el := TextAreaBufferBase(buf)
		el.Style(s.Width(s.Fill), s.Height(s.Fill)).TrackScroll(&sc)
		el.Element.OnScroll(func(ev ScrollEvent) bool {
			return consume
		})
	}, 260, 120)
	tt.Frame()

	// Returning false must fall through to TextArea.scrollBy.
	tt.Scroll(Point{X: 120, Y: 60}, 0, 80)
	tt.Frame()
	y1 := sc.PeekY()
	if y1 <= 0 {
		t.Fatalf("OnScroll returning false did not fall through to TextArea.scrollBy: y=%v", y1)
	}

	// Returning true must consume the scroll without moving TextArea.
	consume = true
	tt.Scroll(Point{X: 120, Y: 60}, 0, 80)
	tt.Frame()
	if y2 := sc.PeekY(); y2 != y1 {
		t.Fatalf("OnScroll returning true still scrolled TextArea: y %v -> %v", y1, y2)
	}
}
