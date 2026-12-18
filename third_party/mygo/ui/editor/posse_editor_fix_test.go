package editor

import (
	"testing"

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
