package ui

import (
	"testing"

	s "github.com/egoist/mygo/style"
)

// TestPosseMultiWindowContextRestoration verifies that when Window A writes a
// shared signal while Window A's context is active, reactive computations and
// bindings belonging to Window B enter Window B's own context and restore
// Window A's context on exit. (Posse)
func TestPosseMultiWindowContextRestoration(t *testing.T) {
	shared := NewSignal(0)
	showSig := NewSignal(false)

	var ctxA, ctxB *Context
	var afterSetCtx *Context

	var (
		dynCtx, dynOnKeyCtx, dynOnFnCtx *Context
		dynDark                         bool
		showCondCtx, showBodyCtx        *Context
		watchCompCtx, watchApplyCtx     *Context
		memoCtx, memoFuncCtx            *Context
		bindTextCtx                     *Context
		styleEvalCtx, styleWhenCtx      *Context
		styleDynCtx, followCtx          *Context
		followDark                      bool
	)

	// Window A uses the Light theme and mutates the shared signals from its own click handler.
	winA := NewTester(func() {
		ctxA = Current()
		ctxA.SetTheme(LightTheme())
		Box().Style(s.Width(100), s.Height(40)).OnClick(func() {
			shared.Set(shared.Peek() + 1)
			showSig.Set(!showSig.Peek())
			afterSetCtx = Current()
		})
	}, 200, 100)

	// Window B uses the Dark theme and subscribes to the shared signals via every reactive path.
	winB := NewTester(func() {
		ctxB = Current()
		ctxB.SetTheme(DarkTheme())

		m := NewMemo(func() int {
			v := shared.Get()
			memoCtx = Current()
			return v
		})
		mf := NewMemoFunc(func() []int {
			v := shared.Get()
			memoFuncCtx = Current()
			return []int{v}
		}, nil)

		Watch(func() int {
			v := shared.Get()
			watchCompCtx = Current()
			return v
		}, func(_, _ int) {
			watchApplyCtx = Current()
		})

		follow(func() {
			_ = shared.Get()
			_ = m.Get()
			_ = mf.Get()
			followCtx = Current()
			followDark = Current().Theme().Dark
		})

		Dynamic(func() {
			_ = shared.Get()
			dynCtx = Current()
			dynDark = Current().Theme().Dark
			Box()
		})

		DynamicOn(func() int {
			v := shared.Get()
			dynOnKeyCtx = Current()
			return v
		}, func(int) {
			dynOnFnCtx = Current()
			Box()
		})

		Show(func() bool {
			on := showSig.Get()
			showCondCtx = Current()
			return on
		}, func() {
			showBodyCtx = Current()
			Box()
		}, func() {
			showBodyCtx = Current()
			Box()
		})

		Text(func() string {
			_ = shared.Get()
			bindTextCtx = Current()
			return "ok"
		})

		Box().Style(
			s.Opacity(func() float32 {
				_ = shared.Get()
				styleEvalCtx = Current()
				return 1
			}),
			s.When(func() bool {
				on := showSig.Get()
				styleWhenCtx = Current()
				return on
			}, s.Width(20)),
			s.Dynamic(func() s.Attr {
				_ = shared.Get()
				styleDynCtx = Current()
				if Current().Theme().Dark {
					return s.Height(20)
				}
				return s.Height(10)
			}),
		)
	}, 200, 100)

	winA.Frame()
	winB.Frame()

	if ctxA == nil || ctxB == nil || ctxA == ctxB {
		t.Fatalf("expected two distinct window contexts: ctxA=%p ctxB=%p", ctxA, ctxB)
	}
	if ctxA.Theme().Dark || !ctxB.Theme().Dark {
		t.Fatalf("unexpected initial themes: A.Dark=%v B.Dark=%v", ctxA.Theme().Dark, ctxB.Theme().Dark)
	}

	// Reset recorded contexts before triggering shared signals from inside Window A.
	dynCtx, dynOnKeyCtx, dynOnFnCtx = nil, nil, nil
	dynDark, followDark = false, false
	showCondCtx, showBodyCtx = nil, nil
	watchCompCtx, watchApplyCtx = nil, nil
	memoCtx, memoFuncCtx = nil, nil
	bindTextCtx = nil
	styleEvalCtx, styleWhenCtx, styleDynCtx, followCtx = nil, nil, nil, nil
	afterSetCtx = nil

	// Clicking inside Window A runs its handler with top == ctxA (!= &outside).
	winA.ClickAt(Point{50, 20})
	winA.Frame()
	winB.Frame()

	if afterSetCtx != ctxA {
		t.Fatalf("Window A handler context corrupted after signal writes: got %p want %p", afterSetCtx, ctxA)
	}

	checks := []struct {
		name string
		got  *Context
	}{
		{"Dynamic", dynCtx},
		{"DynamicOn.key", dynOnKeyCtx},
		{"DynamicOn.fn", dynOnFnCtx},
		{"Show.cond", showCondCtx},
		{"Show.body", showBodyCtx},
		{"Watch.compute", watchCompCtx},
		{"Watch.apply", watchApplyCtx},
		{"NewMemo", memoCtx},
		{"NewMemoFunc", memoFuncCtx},
		{"bindValue(Text)", bindTextCtx},
		{"style.BindEval", styleEvalCtx},
		{"style.BindWhen", styleWhenCtx},
		{"style.BindDynamic", styleDynCtx},
		{"follow", followCtx},
	}
	for _, tc := range checks {
		if tc.got != ctxB {
			t.Errorf("%s saw context %p, want Window B (%p; Window A is %p)", tc.name, tc.got, ctxB, ctxA)
		}
	}
	if !dynDark {
		t.Error("Window B Dynamic read light theme (Window A) instead of dark theme (Window B)")
	}
	if !followDark {
		t.Error("Window B follow read light theme (Window A) instead of dark theme (Window B)")
	}
}
