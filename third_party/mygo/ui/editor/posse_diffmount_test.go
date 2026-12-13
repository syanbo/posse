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

	// Reset back to 50/50 and start dragging the divider, then unmount mid-drag.
	d.SplitPercent = 0
	d.root.Relayout()
	tt.Frame()
	tt.Frame()

	tt.Press(ui.Point{X: 300, Y: 150}, 0)
	tt.MoveTo(ui.Point{X: 340, Y: 150})
	tt.Frame()
	if !d.SplitDragging {
		t.Fatal("expected SplitDragging to be true during divider drag")
	}

	// Unmount the DiffView while still dragging; OnCleanup must clear SplitDragging.
	show.Set(false)
	tt.Frame()
	if d.SplitDragging {
		t.Fatal("SplitDragging remained true after DiffView unmounted mid-drag")
	}
}
