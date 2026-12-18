package ui

import (
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
)

func TestPosseTextInputUndoTriggersOnChange(t *testing.T) {
	sig := NewSignal("")
	var changes []string
	var sels [][2]int
	var in *TextInputElement
	tt := NewTester(func() {
		in = TextInputBase(sig)
		in.Element.Style(s.Width(200), s.Height(28))
		in.OnChange(func() {
			changes = append(changes, sig.Peek())
			a, b := in.TextSelection()
			sels = append(sels, [2]int{a, b})
		})
	}, 240, 80)
	tt.Frame()
	in.Focus()
	tt.Frame()

	tt.Type("hello")
	tt.Frame()
	if sig.Peek() != "hello" {
		t.Fatalf("after type: sig=%q", sig.Peek())
	}
	beforeUndo := len(changes)
	tt.Key(Cmd, KeyZ)
	tt.Frame()
	if sig.Peek() != "" {
		t.Fatalf("after undo: sig=%q want empty", sig.Peek())
	}
	if len(changes) != beforeUndo+1 || changes[len(changes)-1] != "" {
		t.Fatalf("undo did not trigger OnChange: changes=%v", changes)
	}
	if got := sels[len(sels)-1]; got != [2]int{0, 0} {
		t.Fatalf("selection inside undo OnChange = %v, want [0 0]", got)
	}

	tt.Key(Cmd|Shift, KeyZ)
	tt.Frame()
	if sig.Peek() != "hello" {
		t.Fatalf("after redo: sig=%q want hello", sig.Peek())
	}
	if len(changes) != beforeUndo+2 || changes[len(changes)-1] != "hello" {
		t.Fatalf("redo did not trigger OnChange: changes=%v", changes)
	}
	if got := sels[len(sels)-1]; got != [2]int{5, 5} {
		t.Fatalf("selection inside redo OnChange = %v, want [5 5]", got)
	}
}

func TestPosseTextInputShiftEnterNotSwallowed(t *testing.T) {
	sig := NewSignal("abc")
	submits, shiftEnters := 0, 0
	var in *TextInputElement
	tt := NewTester(func() {
		in = TextInputBase(sig)
		in.Element.Style(s.Width(200), s.Height(28))
		in.OnSubmit(func() { submits++ })
		in.OnShortcut(Shift, KeyEnter, func() { shiftEnters++ })
	}, 240, 80)
	tt.Frame()
	in.Focus()
	tt.Frame()

	tt.Key(0, KeyEnter)
	tt.Frame()
	if submits != 1 || shiftEnters != 0 {
		t.Fatalf("plain Enter: submits=%d shiftEnters=%d, want 1/0", submits, shiftEnters)
	}
	tt.Key(Shift, KeyEnter)
	tt.Frame()
	if submits != 1 || shiftEnters != 1 {
		t.Fatalf("Shift+Enter swallowed by OnSubmit: submits=%d shiftEnters=%d, want 1/1", submits, shiftEnters)
	}
}

func TestPosseTextAreaSpliceSplitFoldedBlockNoPanic(t *testing.T) {
	buf := NewTextBuffer("head\naaa\nbbb\nccc\nddd\neee\ntail")
	var ta *TextAreaElement
	tt := NewTester(func() {
		ta = TextAreaBufferBase(buf)
		ta.Element.Style(s.Width(s.Fill), s.Height(s.Fill))
		ta.TextBlocks([]TextBlock{{First: 1, Last: 5, Height: 48}})
	}, 260, 180)
	tt.Frame()
	ta.Focus()
	tt.Frame()

	// Edit inside middle lines (2..3) of folded block [1..5] via ReplaceText.
	start := len("head\naaa\n")
	end := len("head\naaa\nbbb\nccc")
	ta.ReplaceText(start, end, "X")
	tt.Frame()
	if got := buf.String(); got != "head\naaa\nX\nddd\neee\ntail" {
		t.Fatalf("unexpected text after editing inside folded block: %q", got)
	}
}

func TestPosseTextAreaVerticalUpNoDeadlockOnWrappedLine(t *testing.T) {
	// Line 0 wraps onto 2+ visual lines; visual line 0 is slightly narrower than
	// visual line 1 so pressing Up from end of visual line 1 hits Upstream affinity.
	text := "top\naaaa bbbb cccc dddd eeee ffff\nbottom"
	buf := NewTextBuffer(text)
	var ta *TextAreaElement
	tt := NewTester(func() {
		ta = TextAreaBufferBase(buf)
		ta.Element.Style(s.Width(130), s.Height(160), s.FontSize(14))
	}, 160, 180)
	tt.Frame()
	ta.Focus()
	tt.Frame()

	// Place caret near end of paragraph 2 ("bottom") and press Up repeatedly.
	ta.SetTextSelection(len(text), len(text))
	tt.Frame()
	for i := 0; i < 8; i++ {
		tt.Key(0, KeyUp)
		tt.Frame()
	}
	a, _ := ta.TextSelection()
	if a >= len("top\n") {
		t.Fatalf("Up arrow deadlocked on wrapped paragraph: caret stuck at %d (want < %d)", a, len("top\n"))
	}
}

func TestPosseTextAreaLoadPreservesScroll(t *testing.T) {
	lines := make([]string, 80)
	for i := range lines {
		lines[i] = "line content for scroll preservation"
	}
	buf := NewTextBuffer(strings.Join(lines, "\n"))
	var sc ScrollState
	tt := NewTester(func() {
		ta := TextAreaBufferBase(buf)
		ta.Element.Style(s.Width(s.Fill), s.Height(s.Fill)).TrackScroll(&sc)
	}, 280, 120)
	tt.Frame()

	tt.Scroll(Point{X: 100, Y: 60}, 0, 400)
	tt.Frame()
	before := sc.PeekY()
	if before < 100 {
		t.Fatalf("failed to scroll down before reload: y=%v", before)
	}

	// Simulate sibling pane / external buffer edit.
	buf.Set(buf.String() + "\nextra")
	tt.Frame()
	after := sc.PeekY()
	if after < before*0.5 {
		t.Fatalf("TextBuffer update jumped scroll to top: before=%v after=%v", before, after)
	}
}

func TestPosseTextAreaFirstFrameScrollStateRestore(t *testing.T) {
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = "markdown paragraph line with enough content"
	}
	buf := NewTextBuffer(strings.Join(lines, "\n"))
	var sc ScrollState
	show := NewSignal(false)
	var ta *TextAreaElement
	tt := NewTester(func() {
		Dynamic(func() {
			if !show.Get() {
				ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).TrackScroll(&sc).Children(func() {
					Column().Style(s.Height(2400))
				})
				return
			}
			ta = TextAreaBufferBase(buf)
			ta.Element.Style(s.Width(s.Fill), s.Height(s.Fill), s.FontSize(14)).TrackScroll(&sc)
		})
	}, 300, 160)
	tt.Frame()
	sc.ScrollTo(0, 600)
	tt.Frame()
	if y := sc.PeekY(); y < 550 {
		t.Fatalf("pre-scroll failed: y=%v", y)
	}

	// Switch into Fill-sized TextArea sharing sc: first frame must not clamp against 1-DIP lines.
	show.Set(true)
	tt.Frame()
	if ta == nil {
		t.Fatal("TextArea was not mounted after show.Set(true)")
	}
	if y := sc.PeekY(); y < 450 {
		t.Fatalf("first-frame TextArea restore jumped toward top: y=%v (want ~600)", y)
	}
}

func TestPosseDynamicRebuildCarryWithAutoFocus(t *testing.T) {
	sig := NewSignal("abcdef")
	rev := NewSignal(0)
	var in *TextInputElement
	tt := NewTester(func() {
		Dynamic(func() {
			rev.Get()
			in = TextInputBase(sig)
			in.Element.Style(s.Width(200), s.Height(28)).AutoFocus()
		})
	}, 240, 80)
	tt.Frame()
	in.SetTextSelection(2, 2)
	tt.Frame()
	tt.Type("X")
	tt.Frame()
	if sig.Peek() != "abXcdef" {
		t.Fatalf("typed text=%q", sig.Peek())
	}

	// Rebuild Dynamic while child unconditionally calls AutoFocus().
	rev.Set(1)
	tt.Frame()
	a, b := in.TextSelection()
	if a != 3 || b != 3 {
		t.Fatalf("caret lost across Dynamic rebuild with AutoFocus: got (%d,%d), want (3,3)", a, b)
	}
	// Undo history must also survive the rebuild.
	tt.Key(Cmd, KeyZ)
	tt.Frame()
	if sig.Peek() != "abcdef" {
		t.Fatalf("undo history lost across Dynamic rebuild with AutoFocus: got %q, want abcdef", sig.Peek())
	}
}

func TestPosseTextAreaWrappedGapsFirstFrameScrollStateRestore(t *testing.T) {
	// 30 long wrapped paragraphs with TextGaps: unmeasured 1-line height is
	// ~30*18 = 540 DIP, far smaller than targetY = 1200 DIP, while true wrapped
	// height with gaps exceeds 2000 DIP. First-frame restore must pre-measure
	// instead of clamping targetY against the unmeasured height.
	paras := make([]string, 30)
	gaps := make([]TextGap, 30)
	for i := range paras {
		paras[i] = "long wrapped markdown paragraph with many words so it wraps across multiple visual lines in a narrow viewport"
		gaps[i] = TextGap{Line: i, Before: 14, After: 10}
	}
	buf := NewTextBuffer(strings.Join(paras, "\n"))
	var sc ScrollState
	show := NewSignal(false)
	var ta *TextAreaElement
	tt := NewTester(func() {
		Dynamic(func() {
			if !show.Get() {
				ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).TrackScroll(&sc).Children(func() {
					Column().Style(s.Height(3000))
				})
				return
			}
			ta = TextAreaBufferBase(buf)
			ta.TextGaps(gaps)
			ta.Element.Style(s.Width(s.Fill), s.Height(s.Fill), s.FontSize(14)).TrackScroll(&sc)
		})
	}, 200, 160)
	tt.Frame()
	sc.ScrollTo(0, 1200)
	tt.Frame()
	if y := sc.PeekY(); y < 1150 {
		t.Fatalf("pre-scroll failed: y=%v", y)
	}

	show.Set(true)
	tt.Frame()
	if ta == nil {
		t.Fatal("TextArea was not mounted after show.Set(true)")
	}
	gotY := sc.PeekY()
	if gotY < 1150 || gotY > 1250 {
		t.Fatalf("wrapped+gaps first-frame restore clamped or drifted: y=%v (want ~1200)", gotY)
	}
	// Verify the actual top paragraph rendered around y=1200 is near the middle, not paragraph 29.
	if ta.ed.top == 0 || ta.ed.top >= 28 {
		t.Fatalf("wrapped+gaps first-frame restore landed on wrong paragraph: top=%d", ta.ed.top)
	}
}

func TestPosseTextAreaIndexForPointDuringComposition(t *testing.T) {
	// Paragraph 0: "p0\n" (3 runes)
	// Paragraph 1: "abcdef\n" (starts at rune 3; caret at rune 6 = "abc|def")
	// Paragraph 2: "after" (starts at doc rune 10; with composing "XYZ" -> virtual rune 13)
	buf := NewTextBuffer("p0\nabcdef\nafter")
	var ta *TextAreaElement
	tt := NewTester(func() {
		ta = TextAreaBufferBase(buf)
		ta.TextGaps([]TextGap{
			{Line: 1, Before: 12, Left: 10},
			{Line: 2, Before: 16},
		})
		ta.Element.Style(s.Width(280), s.Height(200), s.FontSize(14))
	}, 300, 220)
	tt.Frame()
	ta.Focus()
	ta.SetTextSelection(6, 6)
	tt.Frame()

	ta.ed.SetMarkedText(nil, "XYZ", TextInputRange{Start: 3, End: 3})
	tt.Frame()

	// Helper to hit-test the center of a virtual UTF-16 range via BoundsForRange -> IndexForPoint.
	hitAt := func(vUnit int) int {
		b, _, ok := ta.ed.BoundsForRange(TextInputRange{Start: vUnit, End: vUnit + 1})
		if !ok {
			t.Fatalf("BoundsForRange(%d) failed", vUnit)
		}
		got, ok := ta.ed.IndexForPoint(Point{X: b.X + b.W*0.25, Y: b.Y + b.H*0.5})
		if !ok {
			t.Fatalf("IndexForPoint(%d) failed", vUnit)
		}
		return got
	}

	// Before composing in para 1: 'a' is virtual 3.
	if got := hitAt(3); got != 3 {
		t.Fatalf("before composing in para 1: got %d, want 3", got)
	}
	// Inside composing in para 1: 'Y' is virtual 7 ("p0\nabcX|YZdef").
	if got := hitAt(7); got != 7 {
		t.Fatalf("inside composing in para 1: got %d, want 7", got)
	}
	// After composing in para 1: 'e' is virtual 10 ("p0\nabcXYZd|ef").
	if got := hitAt(10); got != 10 {
		t.Fatalf("after composing in para 1: got %d, want 10", got)
	}
	// Next paragraph (para 2): 'a' in "after" is virtual 13.
	if got := hitAt(13); got != 13 {
		t.Fatalf("next paragraph after composing: got %d, want 13", got)
	}
}
