package editor

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestPosseDiffSplitResetAndUnmountCleanup(t *testing.T) {
	// 1. Setting Split syncs SplitPercent, and clearing Split back to 0 resets SplitPercent.
	d := DiffState{
		Layout: DiffSplit,
		Old:    NewBuffer("old\n" + strings.Repeat("same\n", 5)),
		New:    NewBuffer("new\n" + strings.Repeat("same\n", 5)),
		Split:  0.7,
	}
	show := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Show(show, func() {
			DiffView(&d).Style(style.Size(style.Fill, style.Fill))
		})
	}, 600, 300)
	tt.Frame()
	tt.Frame()

	if d.SplitPercent != 70 {
		t.Fatalf("after Split=0.7: SplitPercent=%v want 70", d.SplitPercent)
	}
	wBefore := d.split.widths(d.split.width)
	if wBefore[0] <= wBefore[1] {
		t.Fatalf("expected left side wider at Split=0.7, got widths=%v", wBefore)
	}

	// Reset Split back to 0: SplitPercent must clear and sides return to equal widths.
	d.Split = 0
	d.shareWidth()
	if d.SplitPercent != 0 {
		t.Fatalf("after Split=0 reset: SplitPercent=%v want 0", d.SplitPercent)
	}
	if d.split.grow != [2]float32{1, 1} {
		t.Fatalf("after Split=0 reset: grow=%v want [1 1]", d.split.grow)
	}

	// Direct SplitPercent usage when Split remains 0 must not be clobbered.
	d.SplitPercent = 35
	d.shareWidth()
	if d.SplitPercent != 35 {
		t.Fatalf("direct SplitPercent clobbered: got %v want 35", d.SplitPercent)
	}

	// Reset back to 50/50, drag divider to ~0.7 and release: old divider position must no longer drag.
	d.SplitPercent = 0
	d.root.Relayout()
	tt.Frame()
	tt.Frame()

	tt.Press(ui.Point{X: 300, Y: 150}, 0)
	tt.MoveTo(ui.Point{X: 320, Y: 150})
	tt.Frame()
	tt.MoveTo(ui.Point{X: 420, Y: 150})
	tt.Frame()
	if !d.SplitDragging || d.Split < 0.65 || d.Split > 0.75 {
		t.Fatalf("expected SplitDragging and split~0.7, got dragging=%v split=%v", d.SplitDragging, d.Split)
	}
	tt.Release(ui.Point{X: 420, Y: 150})
	tt.Frame()
	tt.Frame()
	if d.SplitDragging || d.Split < 0.65 {
		t.Fatalf("after release: dragging=%v split=%v", d.SplitDragging, d.Split)
	}
	tt.Press(ui.Point{X: 300, Y: 150}, 0)
	tt.MoveTo(ui.Point{X: 200, Y: 150})
	tt.Frame()
	if d.SplitDragging {
		t.Fatal("old divider position still drags")
	}
	tt.Release(ui.Point{X: 200, Y: 150})

	// Start dragging at the new divider position, then unmount mid-drag; OnCleanup must clear SplitDragging.
	tt.Press(ui.Point{X: 420, Y: 150}, 0)
	tt.MoveTo(ui.Point{X: 380, Y: 150})
	tt.Frame()
	if !d.SplitDragging {
		t.Fatal("expected SplitDragging to be true during divider drag")
	}

	show.Set(false)
	tt.Frame()
	if d.SplitDragging {
		t.Fatal("SplitDragging remained true after DiffView unmounted mid-drag")
	}
}
