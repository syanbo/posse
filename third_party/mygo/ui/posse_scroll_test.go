package ui

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/internal/platform"
	s "github.com/egoist/mygo/style"
)

// followLog is a log that follows its end: rows of 40 DIPs in a 400 DIP
// window, at its end to start with.
func followLog(t *testing.T, rows *Signal[[]int], st *ScrollState) *Tester {
	t.Helper()
	tt := NewTester(func() {
		ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).TrackScroll(st).Children(func() {
			Column().Children(func() {
				For(rows, func(v int) int { return v }, func(v int) {
					Box().Style(s.Height(40))
				})
			})
		})
		Effect(func() {
			rows.Get()
			if st.Y() >= st.MaxY() {
				st.ScrollTo(0, math.MaxFloat32)
			}
		})
	}, 300, 400)
	st.ScrollTo(0, math.MaxFloat32)
	tt.Frame()
	tt.Frame()
	if want := float32(len(rows.Peek())*40 - 400); st.MaxY() != want || st.Y() != st.MaxY() {
		t.Fatalf("not at the end: Y=%v MaxY=%v want %v", st.Y(), st.MaxY(), want)
	}
	return tt
}

func makeRows(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

// The app asking for the end where the content already is does not take
// over from a wheel notch on its way up, even in the frame of the notch,
// when it has not moved yet. (Posse)
func TestWheelFromFollowedEnd(t *testing.T) {
	rows, st := NewSignalFunc(makeRows(50), slices.Equal), NewScrollState()
	tt := followLog(t, rows, st)
	end := st.MaxY()
	// Wheel notch arrives before the frame; app re-asks for the end in the same tick.
	tt.send(platform.SurfaceEvent{Kind: platform.PointerScroll, X: 150, Y: 200, DY: -120})
	st.ScrollTo(0, math.MaxFloat32)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	if st.Y() != end-120 {
		t.Fatalf("wheel notch from the end: Y=%v want %v", st.Y(), end-120)
	}
}

// Content growing in the frame of such a notch still takes the offset to
// the new end, from which the notch goes on. (Posse)
func TestWheelFromFollowedEndGrows(t *testing.T) {
	rows, st := NewSignalFunc(makeRows(50), slices.Equal), NewScrollState()
	tt := NewTester(func() {
		ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).FollowEnd().TrackScroll(st).Children(func() {
			Column().Children(func() {
				For(rows, func(v int) int { return v }, func(v int) {
					Box().Style(s.Height(40))
				})
			})
		})
	}, 300, 400)
	tt.Frame()
	tt.Frame()
	if want := float32(50*40 - 400); st.MaxY() != want || st.Y() != want {
		t.Fatalf("not at the end: Y=%v MaxY=%v want %v", st.Y(), st.MaxY(), want)
	}
	// Wheel notch and content growth occur before the same frame.
	tt.send(platform.SurfaceEvent{Kind: platform.PointerScroll, X: 150, Y: 200, DY: -120})
	rows.Set(makeRows(60))
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	if want := float32(60*40-400) - 120; st.Y() != want {
		t.Fatalf("notch after growing: Y=%v want %v", st.Y(), want)
	}
}

// The app setting another offset still takes over from the wheel.
func TestAppTakesOverFromWheel(t *testing.T) {
	rows, st := NewSignalFunc(makeRows(50), slices.Equal), NewScrollState()
	tt := followLog(t, rows, st)
	tt.Wheel(Point{150, 200}, 0, -120, false, 0)
	st.ScrollTo(0, 0)
	tt.Frame()
	tt.Advance(time.Second)
	tt.Frame()
	if st.Y() != 0 {
		t.Fatalf("app's offset during a wheel notch: Y=%v want 0", st.Y())
	}
}
