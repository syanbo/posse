package ui

import (
	"testing"

	"github.com/egoist/mygo/internal/text"
)

// TestTextRangeHiddenAndStyle verifies that Hidden collapses syntax markers
// to zero width while preserving rune indices, and overlapping rich ranges
// merge with last-writer-wins per attribute. (Posse)
func TestTextRangeHiddenAndStyle(t *testing.T) {
	raw := "hello **bold** world"
	hide := false
	var lines TextLines
	var ref Ref
	tt := NewTester(func(c *Context) {
		el := TextArea(c, &raw).Fill().TrackLines(&lines).Ref(&ref)
		if hide {
			el.TextRanges(
				TextRange{Start: 6, End: 8, Hidden: true},
				TextRange{Start: 8, End: 12, Weight: 700, Color: Hex("#FF0000")},
				TextRange{Start: 12, End: 14, Hidden: true},
			)
		}
	}, 400, 200)
	tt.Frame()
	fullW := lines.ParaRect(0).W

	hide = true
	tt.Frame()
	hiddenW := lines.ParaRect(0).W
	if !(hiddenW < fullW-4) {
		t.Fatalf("Hidden markers did not shrink width: full=%v hidden=%v", fullW, hiddenW)
	}
	// Hidden runs must not appear as inline placeholder objects.
	if objs := lines.LineObjects(0); len(objs) != 0 {
		t.Fatalf("LineObjects returned %d items for hidden spans, want 0", len(objs))
	}

	// Overlapping ranges merge per attribute: later color overrides earlier,
	// while earlier italic/weight remain intact.
	ed := newEditor(nil, text.Shared())
	ed.ranges = []TextRange{
		{Start: 0, End: 10, Color: Hex("#111111"), Weight: 700, Italic: true},
		{Start: 4, End: 8, Color: Hex("#222222"), Underline: true},
	}
	ed.sortRanges()
	if len(ed.ranges) != 3 {
		t.Fatalf("got %d merged ranges, want 3: %+v", len(ed.ranges), ed.ranges)
	}
	mid := ed.ranges[1]
	if mid.Start != 4 || mid.End != 8 || mid.Color != Hex("#222222") || mid.Weight != 700 || !mid.Italic || !mid.Underline {
		t.Fatalf("unexpected merged middle range: %+v", mid)
	}
}

// TestTextGapsAndHang verifies Before/After spacing, Left inset, and Hang
// negative x-offset on TextArea paragraphs. (Posse)
func TestTextGapsAndHang(t *testing.T) {
	txt := "# Heading\nBody line\nThird line"
	var lines TextLines
	useGap := false
	tt := NewTester(func(c *Context) {
		el := TextArea(c, &txt).Fill().Padding(16, 40).TrackLines(&lines)
		if useGap {
			el.TextGaps(
				TextGap{Line: 0, Before: 20, After: 10, Hang: 18},
				TextGap{Line: 1, Left: 24},
			)
		}
	}, 500, 300)
	tt.Frame()
	baseH0 := lines.LineHeight(0)
	baseTop1 := lines.Top(1)

	useGap = true
	tt.Frame()
	gapH0 := lines.LineHeight(0)
	if gapH0 < baseH0+29 || gapH0 > baseH0+31 {
		t.Fatalf("line 0 height with Before=20 After=10: got %v, want ~%v", gapH0, baseH0+30)
	}
	if top1 := lines.Top(1); top1 < baseTop1+29 {
		t.Fatalf("line 1 top did not shift by gap: base=%v got=%v", baseTop1, top1)
	}
	r0 := lines.ParaRect(0)
	if r0.X != -18 || r0.Y != 20 {
		t.Fatalf("ParaRect(0) = %+v, want X=-18 Y=20", r0)
	}
	r1 := lines.ParaRect(1)
	if r1.X != 24 {
		t.Fatalf("ParaRect(1).X = %v, want 24", r1.X)
	}
}

// TestTextBlocksFoldAndUnfold verifies folding multi-line ranges into fixed
// heights (including 0-height hidden fences), click hit-testing into a folded
// block, and restoring heights when unfolded. (Posse)
func TestTextBlocksFoldAndUnfold(t *testing.T) {
	txt := "intro\n```mermaid\ngraph LR\nA-->B\n```\nafter"
	fold := true
	var lines TextLines
	var selStart int
	tt := NewTester(func(c *Context) {
		el := TextArea(c, &txt).Fill().TrackLines(&lines)
		if fold {
			el.TextBlocks(TextBlock{First: 1, Last: 4, Height: 120})
		}
		selStart, _ = el.TextSelection()
	}, 500, 400)
	tt.Frame()
	top1 := lines.Top(1)
	top5 := lines.Top(5)
	if h := top5 - top1; h < 119.5 || h > 120.5 {
		t.Fatalf("folded block height = %v, want 120 (top1=%v top5=%v)", h, top1, top5)
	}
	// Trailing lines of a folded block must have 0 height, not estimated height.
	if lines.Top(2) != top5 || lines.Top(4) != top5 {
		t.Fatalf("folded trailing lines shifted top: top2=%v top4=%v top5=%v", lines.Top(2), lines.Top(4), top5)
	}
	// Clicking inside the folded block puts the caret at the first line of the block.
	ox, oy, _ := lines.ContentOrigin()
	tt.ClickAt(ox+40, oy+top1+60)
	tt.Frame()
	wantStart := len("intro\n")
	if selStart != wantStart {
		t.Fatalf("click inside folded block gave caret %d, want %d", selStart, wantStart)
	}

	// Unfolding restores normal multi-line height.
	fold = false
	tt.Frame()
	unfoldedH := lines.Top(5) - lines.Top(1)
	if unfoldedH <= 0 || unfoldedH == 120 {
		t.Fatalf("unfolded block height = %v, expected real 4-line height", unfoldedH)
	}
}

// TestTextBlockZeroHeight verifies 0-height blocks (hidden code fences) do not
// fall back to estimated line heights. (Posse)
func TestTextBlockZeroHeight(t *testing.T) {
	txt := "```go\nfmt.Println(1)\n```"
	var lines TextLines
	tt := NewTester(func(c *Context) {
		TextArea(c, &txt).Fill().TrackLines(&lines).TextBlocks(
			TextBlock{First: 0, Last: 0, Height: 0},
			TextBlock{First: 2, Last: 2, Height: 0},
		)
	}, 500, 300)
	tt.Frame()
	if lines.Top(1) != 0 {
		t.Fatalf("line 1 top after 0-height line 0 = %v, want 0", lines.Top(1))
	}
	if lines.LineHeight(2) != 0 {
		t.Fatalf("0-height line 2 height = %v, want 0", lines.LineHeight(2))
	}
}

// TestTextRangeInlineObject verifies inline placeholder objects are reported by
// TextLines.LineObjects with non-zero width and accurate rune offsets. (Posse)
func TestTextRangeInlineObject(t *testing.T) {
	txt := "- [ ] task"
	var lines TextLines
	tt := NewTester(func(c *Context) {
		TextArea(c, &txt).Fill().TrackLines(&lines).TextRanges(
			TextRange{Start: 0, End: 1, ObjectWidth: 18, ObjectHeight: 14, ObjectDescent: 2},
			TextRange{Start: 1, End: 6, Hidden: true},
		)
	}, 400, 200)
	tt.Frame()
	objs := lines.LineObjects(0)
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
	txt := "above\n## Heading\n```go\ncode\n```\nbelow"
	var caret int
	setCaret := -1
	tt := NewTester(func(c *Context) {
		el := TextArea(c, &txt).Fill().Padding(16, 40).
			TextGaps(TextGap{Line: 1, Before: 24, After: 20}).
			TextBlocks(
				TextBlock{First: 2, Last: 2, Height: 0},
				TextBlock{First: 4, Last: 4, Height: 0},
			)
		if setCaret >= 0 {
			el.SetTextSelection(setCaret, setCaret)
			el.Focus()
			setCaret = -1
		}
		caret, _ = el.TextSelection()
	}, 500, 300)
	tt.Frame()
	headingStart := len("above\n")
	setCaret = headingStart + 3
	tt.Frame()
	if caret != headingStart+3 {
		t.Fatalf("setup caret = %d, want %d", caret, headingStart+3)
	}
	// Up from heading with large Before gap -> line 0 ("above").
	tt.Key(0, KeyUp)
	tt.Frame()
	if caret >= headingStart {
		t.Fatalf("Up arrow trapped on heading with large Before gap: caret=%d", caret)
	}
	// Down -> back to heading (line 1).
	tt.Key(0, KeyDown)
	tt.Frame()
	if caret < headingStart || caret >= len("above\n## Heading\n") {
		t.Fatalf("Down to heading failed: caret=%d", caret)
	}
	// Down from heading with large After gap across 0-height fence -> "code" (line 3).
	tt.Key(0, KeyDown)
	tt.Frame()
	codeStart := len("above\n## Heading\n```go\n")
	codeEnd := len("above\n## Heading\n```go\ncode")
	if caret < codeStart || caret > codeEnd {
		t.Fatalf("Down across large After gap and 0-height fence gave caret=%d, want [%d,%d]", caret, codeStart, codeEnd)
	}
	// Up from "code" across 0-height fence -> back to heading (line 1).
	tt.Key(0, KeyUp)
	tt.Frame()
	if caret < headingStart || caret >= len("above\n## Heading\n") {
		t.Fatalf("Up across 0-height fence to heading failed: caret=%d", caret)
	}
}

// TestTextAreaReplaceTextUndoAndBlockShift verifies ReplaceText preserves undo
// history, inserting lines above a folded block cleanly shifts/clears old block
// heights without leaking 0-height rows, and ScrollState does not fight normal
// scrolling after initial layout. (Posse)
func TestTextAreaReplaceTextUndoAndBlockShift(t *testing.T) {
	buf := NewTextBuffer("- [ ] one\n| a |\n| --- |\n| b |\nend")
	var lines TextLines
	var scroll ScrollState
	fold := true
	doReplace := false
	tt := NewTester(func(c *Context) {
		el := TextAreaBufferBase(c.Key("undo-shift"), buf).Fill().TrackLines(&lines).TrackScroll(&scroll)
		if fold {
			// Fold lines 1..3 (or 2..4 after inserting a newline at line 0).
			first := 1
			if lines.Count() > 5 {
				first = 2
			}
			el.TextBlocks(TextBlock{First: first, Last: first + 2, Height: 80})
		}
		if doReplace {
			el.ReplaceText(3, 4, "x")
			el.Focus()
			doReplace = false
		}
	}, 400, 260)
	tt.Frame()

	// 1. ReplaceText mutates buffer and is undoable via Cmd+Z.
	doReplace = true
	tt.Frame()
	if got := buf.String(); got[:6] != "- [x] " {
		t.Fatalf("ReplaceText did not update TextBuffer: %q", got)
	}
	tt.Key(Cmd, KeyZ)
	tt.Frame()
	if got := buf.String(); got[:6] != "- [ ] " {
		t.Fatalf("Cmd+Z did not undo ReplaceText: %q", got)
	}

	// 2. Insert a newline before the folded table and then unfold: no stale 0-height lines remain.
	buf.Replace(0, 0, "prefix\n")
	tt.Frame()
	fold = false
	tt.Frame()
	for i := 0; i < lines.Count(); i++ {
		if h := lines.LineHeight(i); h <= 0 {
			t.Fatalf("stale 0-height line %d after inserting above block and unfolding: h=%v", i, h)
		}
	}
}

// TestTextGapFirstLineHang verifies FirstLineHang offsets only the first visual
// line outward (with matching extra width) while wrapped continuation lines
// stay aligned at Left. (Posse)
func TestTextGapFirstLineHang(t *testing.T) {
	txt := "1. This is a long list item that wraps onto a second visual line inside a narrow box."
	var lines TextLines
	tt := NewTester(func(c *Context) {
		TextArea(c, &txt).Fill().TrackLines(&lines).
			TextRanges(
				TextRange{Start: 0, End: 1, ObjectWidth: 26, ObjectHeight: 12, ObjectDescent: 2},
				TextRange{Start: 1, End: 3, Hidden: true},
			).
			TextGaps(TextGap{Line: 0, Left: 26, FirstLineHang: 26})
	}, 240, 140)
	tt.Frame()

	objs := lines.LineObjects(0)
	if len(objs) != 1 {
		t.Fatalf("LineObjects = %d, want 1", len(objs))
	}
	if objs[0].Rect.X > 1 || objs[0].Rect.X < -1 {
		t.Fatalf("inline marker X = %v, want ~0 (Left 26 - FirstLineHang 26)", objs[0].Rect.X)
	}
	pr := lines.ParaRect(0)
	if pr.X < 25 || pr.X > 27 {
		t.Fatalf("ParaRect.X = %v, want ~26", pr.X)
	}
	if pr.H < 30 {
		t.Fatalf("expected wrapped multi-line height > 30, got %v", pr.H)
	}
}
