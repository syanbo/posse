package ui

import (
	"runtime"
	"slices"
	"testing"
	"weak"

	s "github.com/egoist/mygo/style"
)

// TestPrunedStatesCollected verifies that retired nodes' nodeExt structs are
// released when a large list shrinks, leaving no stale engine references. (Posse)
func TestPrunedStatesCollected(t *testing.T) {
	makeItems := func(n int) []int {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out
	}
	items := NewSignalFunc(makeItems(3000), slices.Equal)
	tt := NewTester(func() {
		ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			Column().Children(func() {
				For(items, func(v int) int { return v }, func(v int) {
					Box().Style(s.Height(20)).OnClick(func() {})
				})
			})
		})
	}, 300, 400)
	tt.Frame()

	var marked []weak.Pointer[nodeExt]
	for _, x := range tt.e.ext {
		if x != nil {
			marked = append(marked, weak.Make(x))
		}
	}
	if len(marked) < 3000 {
		t.Fatalf("ext count=%d, want at least 3000", len(marked))
	}

	items.Set(makeItems(10))
	tt.Frame()
	tt.Frame()
	runtime.GC()
	runtime.GC()

	kept := map[*nodeExt]bool{}
	for _, x := range tt.e.ext {
		if x != nil {
			kept[x] = true
		}
	}
	alive := 0
	for _, w := range marked {
		if x := w.Value(); x != nil && !kept[x] {
			alive++
		}
	}
	if alive > 0 {
		t.Fatalf("%d of %d pruned nodeExt still reachable after list shrank", alive, len(marked))
	}
}
