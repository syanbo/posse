package app

import (
	"context"
	"image"
	"testing"

	"posse/internal/androidmirror"
)

func TestAndroidInputQueueCoalescesOnlyMoves(t *testing.T) {
	q := newAndroidInputs()
	for i, k := range []androidmirror.TouchAction{androidmirror.Down, androidmirror.Move, androidmirror.Move, androidmirror.Up} {
		q.add(androidInput{kind: androidTouch, touch: k, point: image.Pt(i, 0)})
	}
	for _, x := range []int{0, 2, 3} {
		v, ok := q.pop()
		if !ok || v.point.X != x {
			t.Fatalf("input %d = %+v", x, v)
		}
	}
	if _, ok := q.pop(); ok {
		t.Fatal("unexpected input")
	}
}

type androidTestWriter struct {
	touches []int
	finish  context.CancelFunc
}

func (w *androidTestWriter) Touch(_ androidmirror.TouchAction, x, _, _, _ int) error {
	w.touches = append(w.touches, x)
	w.finish()
	return nil
}
func (*androidTestWriter) TouchPointer(uint64, androidmirror.TouchAction, int, int, int, int) error {
	return nil
}
func (*androidTestWriter) Scroll(_, _, _, _ int, _, _ float64) error { return nil }
func (*androidTestWriter) Key(int) error                             { return nil }
func (*androidTestWriter) Text(string) error                         { return nil }
func (*androidTestWriter) WakeDisplay() error                        { return nil }
func (*androidTestWriter) Paste(string) error                        { return nil }

func TestAndroidInputRejectsStaleOrientationAndLease(t *testing.T) {
	for _, revoked := range []bool{false, true} {
		a := &app{}
		ctx, cancel := context.WithCancel(t.Context())
		s := testAndroidStream(a, &fileDoc{}, cancel)
		s.generation.Store(2)
		s.inputs.add(androidInput{kind: androidTouch, generation: 1, point: image.Pt(10, 0)})
		s.inputs.add(androidInput{kind: androidTouch, generation: 2, point: image.Pt(20, 0)})
		if revoked {
			a.viewGeneration.Add(1)
		}
		w := &androidTestWriter{finish: cancel}
		err := s.writeInputs(ctx, w)
		cancel()
		s.idle.Stop()
		if err != context.Canceled || revoked && len(w.touches) != 0 || !revoked && (len(w.touches) != 1 || w.touches[0] != 20) {
			t.Fatalf("revoked=%v touches=%v err=%v", revoked, w.touches, err)
		}
	}
}

func (*androidTestWriter) Notifications(bool) error { return nil }
func (*androidTestWriter) DisplayPower(bool) error  { return nil }
func (*androidTestWriter) Rotate() error            { return nil }
