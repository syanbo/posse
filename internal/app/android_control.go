package app

import (
	"context"
	"image"
	"sync"

	"posse/internal/androidmirror"
)

type androidInputKind uint8

const (
	androidTouch androidInputKind = iota
	androidScroll
	androidKey
	androidText
	androidPaste
	androidReset
	androidNotify
	androidDisplay
	androidWakeDisplay
	androidRotate
)

type androidInput struct {
	displayOn    bool
	agentContext context.Context
	agentEpoch   uint64
	receipt      chan error
	kind         androidInputKind
	pointerID    uint64
	touch        androidmirror.TouchAction
	point, size  image.Point
	generation   uint64
	dx, dy       float64
	key          int
	text         string
}

type androidWriter interface {
	Touch(androidmirror.TouchAction, int, int, int, int) error
	TouchPointer(uint64, androidmirror.TouchAction, int, int, int, int) error
	Scroll(int, int, int, int, float64, float64) error
	Key(int) error
	Text(string) error
	Notifications(bool) error
	DisplayPower(bool) error
	WakeDisplay() error
	Rotate() error
	Paste(string) error
}

func (e androidInput) write(w androidWriter) error {
	switch e.kind {
	case androidTouch:
		if e.pointerID != 0 {
			return w.TouchPointer(e.pointerID, e.touch, e.point.X, e.point.Y, e.size.X, e.size.Y)
		}
		return w.Touch(e.touch, e.point.X, e.point.Y, e.size.X, e.size.Y)
	case androidScroll:
		return w.Scroll(e.point.X, e.point.Y, e.size.X, e.size.Y, e.dx, e.dy)
	case androidKey:
		return w.Key(e.key)
	case androidText:
		return w.Text(e.text)
	case androidNotify:
		return w.Notifications(e.displayOn)
	case androidDisplay:
		return w.DisplayPower(e.displayOn)
	case androidWakeDisplay:
		return w.WakeDisplay()
	case androidRotate:
		return w.Rotate()
	default:
		return w.Paste(e.text)
	}
}

const maxAndroidInputQueue = 64

// 只合并相邻且同触点 ID 的移动；满载时优先淘汰滚轮包，不丢按下和松手。
type androidInputs struct {
	mu      sync.Mutex
	pending []androidInput
	wake    chan struct{}
}

func newAndroidInputs() androidInputs { return androidInputs{wake: make(chan struct{}, 1)} }

func (q *androidInputs) add(e androidInput) {
	q.mu.Lock()
	coalesced := false
	if e.kind == androidTouch && e.touch == androidmirror.Move && e.receipt == nil {
		// 反向只扫描到最近一次可靠边界（非 Move），支持双指 Move 原地覆盖且不跨 Down/Up。
		for i := len(q.pending) - 1; i >= 0; i-- {
			prev := q.pending[i]
			if prev.kind != androidTouch || prev.touch != androidmirror.Move || prev.receipt != nil {
				break
			}
			if prev.pointerID == e.pointerID && prev.generation == e.generation && prev.agentEpoch == e.agentEpoch {
				q.pending[i] = e
				coalesced = true
				break
			}
		}
	}
	if !coalesced {
		if len(q.pending) >= maxAndroidInputQueue {
			// 队列过载时优先丢弃可丢弃的滚轮事件，避免阻塞关键按键与触点抬起。
			for i := 0; i < len(q.pending); i++ {
				if q.pending[i].kind == androidScroll && q.pending[i].receipt == nil {
					q.pending = append(q.pending[:i], q.pending[i+1:]...)
					break
				}
			}
		}
		q.pending = append(q.pending, e)
	}
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *androidInputs) pop() (androidInput, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) == 0 {
		return androidInput{}, false
	}
	e := q.pending[0]
	q.pending[0] = androidInput{}
	q.pending = q.pending[1:]
	return e, true
}

func (s *androidMirrorStream) setAgent(on bool) {
	if s.agent == on {
		return
	}
	s.tools.close()
	s.clipSync.stop()
	s.agentCursor.Store(nil)
	s.writerEpoch.Add(1)
	s.agent = on
	s.phone.gesture = androidGesture{}
	s.inputs.add(androidInput{kind: androidReset})
}

func (s *androidMirrorStream) writeInputs(ctx context.Context, w androidWriter) error {
	active := make(map[uint64]androidInput)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.inputs.wake:
		}
		for {
			e, ok := s.inputs.pop()
			if !ok {
				break
			}
			if ctx.Err() != nil || !s.streamCanWrite() {
				e.finish(context.Canceled)
				return context.Canceled
			}
			if e.kind == androidReset {
				s.touchMark.Store(nil)
				for pid, held := range active {
					delete(active, pid)
					release := held
					release.touch = androidmirror.Cancel
					if e.size.X > 0 {
						release.size = e.size
						release.point = image.Point{}
					}
					if err := release.write(w); err != nil {
						return err
					}
				}
				continue
			}
			if e.agentContext != nil && e.agentContext.Err() != nil || e.agentEpoch != s.writerEpoch.Load() || (e.agentContext != nil || e.kind == androidTouch || e.kind == androidScroll) && e.generation != s.generation.Load() {
				e.finish(context.Canceled)
				continue
			}
			err := e.write(w)
			e.finish(err)
			if err != nil {
				return err
			}
			if e.kind == androidTouch {
				if e.touch == androidmirror.Down || e.touch == androidmirror.Move {
					active[e.pointerID] = e
				} else {
					delete(active, e.pointerID)
				}
				s.markAndroidTouches(e, active)
			}
		}
	}
}

func (e androidInput) finish(err error) {
	if e.receipt != nil {
		e.receipt <- err
	}
}

func (a *app) cancelAndroidPointer() {
	for _, s := range a.allAndroidStreams() {
		a.cancelAndroidStreamPointer(s)
	}
}

func (a *app) cancelAndroidStreamPointer(s *androidMirrorStream) {
	if s == nil || s.agent || !s.phone.gesture.down {
		return
	}
	s.phone.gesture = androidGesture{}
	s.writerEpoch.Add(1)
	s.inputs.add(androidInput{kind: androidReset})
}
