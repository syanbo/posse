//go:build darwin

package iossim

import (
	"context"
	"sync"
	"testing"
	"time"
)

type recordingHIDSender struct {
	fakeHIDSender
	mu      sync.Mutex
	actions []TouchAction
}

func (r *recordingHIDSender) Touch(action TouchAction, _ digitizerOwner, _ NormPoint, _ *NormPoint, _ DisplayInfo) error {
	r.mu.Lock()
	r.actions = append(r.actions, action)
	r.mu.Unlock()
	return nil
}

func TestSessionCloseReleasesActiveScrollAndDrag(t *testing.T) {
	rec := &recordingHIDSender{}
	rec.kind = HIDTransportDTUHID
	rec.healthy.Store(true)

	pool := newHIDPoolWithOpeners(func(_ context.Context, _ Toolchain, _ string, _ HIDTransportMode) (hidSender, hidSender, HIDStatus, error) {
		return rec, nil, HIDStatus{Transport: HIDTransportDTUHID}, nil
	}, nil, 90*time.Second, 3*time.Second, time.Now)
	defer pool.CloseAll(time.Second)

	udid := "AAAAAAAA-BBBB-CCCC-DDDD-EEEEEEEEEEEE"
	s := &Session{
		udid:    udid,
		hidPool: pool,
		active: DisplayInfo{
			DisplayID:   1,
			Width:       1170,
			Height:      2532,
			Scale:       3,
			Primary:     true,
			Orientation: "rot0",
		},
	}

	// 启动精准滚轮并越过死区，确保手指处于按下态
	s.ScrollAt(ScrollInput{X: 200, Y: 400, Width: 390, Height: 844, Precise: true, Phase: "began"})
	s.ScrollAt(ScrollInput{X: 200, Y: 400, Width: 390, Height: 844, DeltaY: -30, Precise: true, Phase: "changed"})

	// 在滚轮尚未 ended 时直接关闭 Session（P1-5 回归）
	if err := s.Close(); err != nil {
		t.Fatalf("Session.Close: %v", err)
	}

	rec.mu.Lock()
	acts := append([]TouchAction(nil), rec.actions...)
	rec.mu.Unlock()
	if len(acts) < 3 || acts[0] != TouchDown || acts[len(acts)-1] != TouchUp {
		t.Fatalf("Close must emit TouchUp for active scroll before marking closed, got actions=%+v", acts)
	}
	if rec.releaseActCnt.Load() == 0 {
		t.Fatal("Close must invoke sender.ReleaseActive()")
	}
	if rec.flushCnt.Load() == 0 {
		t.Fatal("Close must invoke sender.Flush()")
	}

	// 验证关闭后 arbiter 已释放，CLI 可立即拿权
	l, err := pool.Acquire(context.Background(), Toolchain{}, udid)
	if err != nil {
		t.Fatalf("Acquire after close: %v", err)
	}
	defer l.Release()
	if ep, prev, ok := l.Arbiter().Claim(context.Background(), ownerCLI, 0); !ok || prev != ownerNone {
		t.Fatalf("arbiter must be ownerNone after Session.Close, got ok=%v prev=%v", ok, prev)
	} else {
		l.Arbiter().ReleaseEpoch(ownerCLI, ep)
	}
}
