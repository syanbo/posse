package ui

import (
	"testing"

	"github.com/egoist/mygo/style"
)

func TestPosseStyleTableStateAndJoinCountAsGrowth(t *testing.T) {
	var st styleTable
	before := st.grown
	a := &cstyle{Background: style.RGB(10, 20, 30)}
	b := &cstyle{Background: style.RGB(40, 50, 60)}
	ca := st.canonState(a)
	cb := st.canonState(b)
	if st.grown != before+2 {
		t.Fatalf("expected canonState to increment grown by 2, got %d -> %d", before, st.grown)
	}
	// 相同样式命中缓存不再重复递增。
	_ = st.canonState(&cstyle{Background: style.RGB(10, 20, 30)})
	if st.grown != before+2 {
		t.Fatalf("expected cached canonState not to increment grown, got %d", st.grown)
	}
	_ = st.join(ca, cb)
	if st.grown != before+3 {
		t.Fatalf("expected join to increment grown by 1, got %d -> %d", before+2, st.grown)
	}
}

func TestPosseRecycleClearsKindRunText(t *testing.T) {
	show := NewSignal(true)
	var runID nodeID
	tt := NewTester(func() {
		Show(show, func() {
			RichText(func() {
				el := Text("secret-large-run-text")
				runID = el.id
			})
		})
	}, 400, 200)
	tt.Frame()
	if runID == 0 || tt.e.n(runID).kind != kindRun || tt.e.texts[runID] != "secret-large-run-text" {
		t.Fatalf("expected kindRun text recorded at node %d, got kind=%v text=%q", runID, tt.e.n(runID).kind, tt.e.texts[runID])
	}
	show.Set(false)
	tt.Frame()
	if tt.e.texts[runID] != "" {
		t.Fatalf("expected recycled kindRun e.texts[%d] to be cleared, got %q", runID, tt.e.texts[runID])
	}
	show.Set(true)
	tt.Frame()
}
