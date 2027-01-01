package editor

import (
	"fmt"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestPosseEditorEditMenuCommandsRepaintAndNotify(t *testing.T) {
	st := State{Buffer: NewBuffer("hello world")}
	verEvents := 0
	var el ui.Element
	tt := ui.NewTester(func() {
		el = View(&st).Style(s.Width(s.Fill), s.Height(s.Fill))
		first := true
		ui.Watch(st.Version, func(_, _ uint64) {
			if first {
				first = false
				return
			}
			verEvents++
		})
	}, 400, 200)
	tt.Frame()
	el.Focus()
	tt.Frame()

	tt.Command("selectAll")
	tt.Frame()
	sels := st.Selections()
	if len(sels) != 1 || sels[0].Start() != 0 || sels[0].End() != len("hello world") {
		t.Fatalf("selectAll selection = %+v", sels)
	}

	tt.Command("cut")
	tt.Frame()
	if st.Buffer.String() != "" {
		t.Fatalf("after cut buffer = %q, want empty", st.Buffer.String())
	}
	if verEvents == 0 {
		t.Fatal("cut via SurfaceCommand did not notify State.Version watcher")
	}

	prevEvents := verEvents
	tt.Command("paste")
	tt.Frame()
	if st.Buffer.String() != "hello world" {
		t.Fatalf("after paste buffer = %q, want hello world", st.Buffer.String())
	}
	if verEvents == prevEvents {
		t.Fatal("paste via SurfaceCommand did not notify State.Version watcher")
	}

	tt.Command("undo")
	tt.Frame()
	if st.Buffer.String() != "" {
		t.Fatalf("after undo buffer = %q, want empty", st.Buffer.String())
	}
	tt.Command("redo")
	tt.Frame()
	if st.Buffer.String() != "hello world" {
		t.Fatalf("after redo buffer = %q, want hello world", st.Buffer.String())
	}
}

func TestPosseEditorFindBarKeysDoNotEditCode(t *testing.T) {
	orig := "alpha beta\nalpha gamma\n"
	st := State{Buffer: NewBuffer(orig)}
	var el ui.Element
	tt := ui.NewTester(func() {
		el = View(&st).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 600, 300)
	tt.Frame()
	el.Focus()
	tt.Frame()

	// Open find+replace bar.
	st.Run(FindReplace)
	tt.Frame()
	tt.Type("alpha")
	tt.Frame()

	// Tab, Up, Down inside find bar must NOT edit the code buffer.
	tt.Key(0, ui.KeyUp)
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if st.Buffer.String() != orig {
		t.Fatalf("keys in find bar leaked into code buffer: got %q, want %q", st.Buffer.String(), orig)
	}

	// Verify Shift+Enter (previous match) and custom FindNext binding in query input.
	st.ed.parts.queryIn.Focus()
	tt.Frame()
	curBefore := st.ed.find.current
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Frame()
	if st.ed.find.current == curBefore {
		t.Fatalf("Shift+Enter in query input did not step to previous match: current=%d", st.ed.find.current)
	}
	// Verify Alt+Enter selects all matches (2 carets) and closes the find bar.
	tt.Key(ui.Alt, ui.KeyEnter)
	tt.Frame()
	if len(st.Selections()) != 2 {
		t.Fatalf("Alt+Enter in query input selections=%d, want 2", len(st.Selections()))
	}

	// Re-open find+replace bar to test ReplaceAll (Cmd+Enter).
	st.Run(FindReplace)
	tt.Frame()
	if st.ed.parts.replaceIn == nil {
		t.Fatal("replace input not mounted")
	}
	st.ed.parts.replaceIn.Focus()
	tt.Frame()
	tt.Type("OMEGA")
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyEnter)
	tt.Frame()
	want := "OMEGA beta\nOMEGA gamma\n"
	if st.Buffer.String() != want {
		t.Fatalf("Cmd+Enter in replace input got %q, want %q", st.Buffer.String(), want)
	}
}

func TestPosseEditorFindBarCustomBindingsAndOnTextKeyPreserved(t *testing.T) {
	customKeyCalls := 0
	st := State{
		Buffer:   NewBuffer("foo 1\nfoo 2\nfoo 3\n"),
		Bindings: []Binding{{Mods: ui.Alt, Key: ui.KeyN, Command: FindNext}},
		RenderFindBar: func(bar ui.Element, f *FindBar) {
			in := ui.TextInput(f.Query()).OnTextKey(func(k ui.TextKey) bool {
				if k.Key == ui.KeyUp {
					customKeyCalls++
					return true
				}
				return false
			})
			f.QueryInput(in)
		},
	}
	var el ui.Element
	tt := ui.NewTester(func() {
		el = View(&st).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 500, 260)
	tt.Frame()
	el.Focus()
	tt.Frame()

	st.Run(Find)
	tt.Frame()
	tt.Type("foo")
	tt.Frame()

	// Custom OnTextKey on QueryInput must not be overwritten.
	tt.Key(0, ui.KeyUp)
	tt.Frame()
	if customKeyCalls != 1 {
		t.Fatalf("custom OnTextKey on QueryInput overwritten: calls=%d, want 1", customKeyCalls)
	}

	// Custom FindNext binding (Alt+N) must work while find bar has focus.
	cur0 := st.ed.find.current
	tt.Key(ui.Alt, ui.KeyN)
	tt.Frame()
	if st.ed.find.current == cur0 {
		t.Fatalf("custom FindNext binding in find bar did not advance match: current=%d", st.ed.find.current)
	}
}

func TestPosseEditorDetachResetsFocusAndRestoresCaretBlink(t *testing.T) {
	st := State{Buffer: NewBuffer("abc")}
	rev := ui.NewSignal(0)
	var el ui.Element
	tt := ui.NewTester(func() {
		ui.Dynamic(func() {
			rev.Get()
			el = View(&st).Style(s.Width(s.Fill), s.Height(s.Fill))
		})
	}, 320, 160)
	tt.Frame()
	el.Focus()
	tt.Frame()
	if !st.ed.focused {
		t.Fatal("editor should be focused")
	}
	// Simulate blink-off phase right before remount.
	st.ed.caretsOn = false

	rev.Set(1)
	tt.Frame()
	el.Focus()
	tt.Frame()
	if !st.ed.focused || !st.ed.caretsOn {
		t.Fatalf("after detach+remount+focus: focused=%v caretsOn=%v, want true/true", st.ed.focused, st.ed.caretsOn)
	}
}

func TestPosseEditorIMEUnmarkAndPointerDown(t *testing.T) {
	st := State{Buffer: NewBuffer("abcdef")}
	var el ui.Element
	tt := ui.NewTester(func() {
		el = View(&st).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 400, 200)
	tt.Frame()
	el.Focus()
	tt.Frame()

	st.ed.SetMarkedText(nil, "ni", ui.TextInputRange{Start: 2, End: 2})
	tt.Frame()
	if _, ok := st.ed.MarkedRange(); !ok {
		t.Fatal("expected active marked range during IME composition")
	}

	// Clicking inside the editor must end active composition.
	tt.ClickAt(ui.Point{X: 120, Y: 10})
	tt.Frame()
	if _, ok := st.ed.MarkedRange(); ok {
		t.Fatal("pointer click did not end active IME composition")
	}
}

func TestPosseEditorIMEUndoReadOnlyAndEmptyStack(t *testing.T) {
	// 1. Read-only editor: undo returns false without mutating snippet/marked state.
	ro := State{Buffer: NewBuffer("readonly"), ReadOnly: true}
	var elRO ui.Element
	ttRO := ui.NewTester(func() {
		elRO = View(&ro).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 320, 160)
	ttRO.Frame()
	elRO.Focus()
	ttRO.Frame()
	ro.ed.markedActive = true
	if ro.ed.undo(false) {
		t.Fatal("undo on read-only editor returned true")
	}
	if !ro.ed.markedActive {
		t.Fatal("undo on read-only editor mutated markedActive")
	}

	// 2. Writable editor with empty undo stack: undo during IME clears MarkedRange via UnmarkText.
	st := State{Buffer: NewBuffer("abc")}
	var el ui.Element
	tt := ui.NewTester(func() {
		el = View(&st).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 320, 160)
	tt.Frame()
	el.Focus()
	tt.Frame()
	st.ed.SetMarkedText(nil, "ni", ui.TextInputRange{Start: 2, End: 2})
	tt.Frame()
	if _, ok := st.ed.MarkedRange(); !ok {
		t.Fatal("expected active marked range before undo")
	}
	st.ed.undo(false)
	tt.Frame()
	if _, ok := st.ed.MarkedRange(); ok {
		t.Fatal("undo on empty stack did not clear active IME marked range")
	}
}

// TestPosseEditorAndDiffScrollbarFade 验证编辑器与并排 Diff 覆盖式滚动条 Mode B 淡入淡出、拖拽、ReduceMotion 与卸载清理。 (Posse)
func TestPosseEditorAndDiffScrollbarFade(t *testing.T) {
	var oldSB, newSB strings.Builder
	for i := range 100 {
		fmt.Fprintf(&oldSB, "line %03d: %s\n", i, strings.Repeat("abcdef ", 16))
		if i%10 == 0 {
			fmt.Fprintf(&newSB, "changed %03d: %s\n", i, strings.Repeat("abcdef ", 16))
		} else {
			fmt.Fprintf(&newSB, "line %03d: %s\n", i, strings.Repeat("abcdef ", 16))
		}
	}
	st := State{Buffer: NewBuffer(oldSB.String())}
	tt := ui.NewTester(func() {
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			View(&st).Style(s.Width(320), s.Height(200))
			ui.Box().Style(s.Grow(1), s.Height(s.Fill))
		})
	}, 420, 220)
	tt.Frame()
	tt.Frame()
	ed := &st.ed

	// 内容区悬停隐藏，轨道热区悬停淡入、离开淡出并注销引擎动画。
	tt.MoveTo(ui.Point{X: 140, Y: 100})
	tt.Frame()
	if ed.barAlpha != 0 || ed.barFade.Active() {
		t.Fatalf("interior hover: alpha=%v active=%v", ed.barAlpha, ed.barFade.Active())
	}
	tt.MoveTo(ui.Point{X: 315, Y: 100})
	tt.Advance(40 * time.Millisecond)
	if ed.region != regionVScroll || ed.barAlpha <= 0 || ed.barAlpha >= 1 {
		t.Fatalf("track hover fade-in: region=%v alpha=%v", ed.region, ed.barAlpha)
	}
	tt.Advance(ui.ScrollbarFadeIn)
	if ed.barAlpha < 0.99 || ed.barFade.Active() {
		t.Fatalf("track hover settled: alpha=%v active=%v", ed.barAlpha, ed.barFade.Active())
	}
	tt.MoveTo(ui.Point{X: 140, Y: 100})
	tt.Advance(ui.ScrollbarHoverFadeOut + 40*time.Millisecond)
	if ed.barAlpha != 0 || ed.barFade.Active() {
		t.Fatalf("track leave settled: alpha=%v active=%v", ed.barAlpha, ed.barFade.Active())
	}

	// 滚轮淡入停留淡出；拖拽立即置 1.0 且松手停留淡出；ReduceMotion 单帧瞬切。
	tt.Wheel(ui.Point{X: 140, Y: 100}, 0, 120, false, 0)
	tt.Advance(40 * time.Millisecond)
	if ed.barAlpha <= 0 || ed.barAlpha >= 1 {
		t.Fatalf("wheel fade-in: alpha=%v", ed.barAlpha)
	}
	tt.Advance(ui.ScrollbarFadeIn + ui.ScrollbarFlashHold + ui.ScrollbarFlashFadeOut + 50*time.Millisecond)
	if ed.barAlpha != 0 || ed.barFade.Active() {
		t.Fatalf("wheel fade-out: alpha=%v active=%v", ed.barAlpha, ed.barFade.Active())
	}
	tt.MoveTo(ui.Point{X: 315, Y: 40})
	tt.Frame()
	tt.Press(ui.Point{X: 315, Y: 40}, 0)
	tt.MoveTo(ui.Point{X: 315, Y: 120})
	tt.Frame()
	if !ed.scrollbar.active || ed.barAlpha < 0.99 {
		t.Fatalf("drag snap: active=%v alpha=%v", ed.scrollbar.active, ed.barAlpha)
	}
	tt.MoveTo(ui.Point{X: 380, Y: 120})
	tt.Release(ui.Point{X: 380, Y: 120})
	tt.Advance(ui.ScrollbarFlashHold + ui.ScrollbarFlashFadeOut + 50*time.Millisecond)
	if ed.barAlpha != 0 || ed.barFade.Active() {
		t.Fatalf("drag release fade-out: alpha=%v active=%v", ed.barAlpha, ed.barFade.Active())
	}
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.MoveTo(ui.Point{X: 315, Y: 100})
	tt.Frame()
	if ed.barAlpha != 1 || ed.barFade.Active() {
		t.Fatalf("ReduceMotion hover: alpha=%v active=%v", ed.barAlpha, ed.barFade.Active())
	}

	// 并排 Diff：滚轮滚左侧带动右侧滚动条淡入，中途卸载清理引擎注册且零 Untracked 读取。
	d := DiffState{Layout: DiffSplit, Old: NewBuffer(oldSB.String()), New: NewBuffer(newSB.String())}
	show := ui.NewSignal(true)
	ttDiff := ui.NewTester(func() {
		ui.Show(show, func() { DiffView(&d).Style(s.Size(s.Fill, s.Fill)) })
	}, 640, 260)
	ttDiff.Frame()
	ttDiff.Frame()
	right := d.viewerOf(DiffNew)
	ttDiff.Wheel(ui.Point{X: 120, Y: 120}, 0, 140, false, 0)
	ttDiff.Advance(40 * time.Millisecond)
	if right.barAlpha <= 0 || right.barAlpha >= 1 {
		t.Fatalf("split diff sync fade-in: alpha=%v", right.barAlpha)
	}
	show.Set(false)
	ttDiff.Frame()
	if right.barFade.Active() || len(tt.Untracked()) != 0 || len(ttDiff.Untracked()) != 0 {
		t.Fatalf("detach/untracked: active=%v u1=%v u2=%v", right.barFade.Active(), tt.Untracked(), ttDiff.Untracked())
	}
}
