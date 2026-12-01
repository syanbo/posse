package app

import (
	"context"
	"image"
	"sync/atomic"
	"time"

	"posse/internal/androidassets"
	"posse/internal/androiddevice"
	"posse/internal/androidmirror"
)

type androidScreenState int32

const (
	screenNormal androidScreenState = iota
	screenOff
	screenWaking
	screenProtected
)

type androidScreenMonitor struct {
	state         atomic.Int32
	probeToken    atomic.Uint64
	lastSampleAt  time.Time
	darkSince     time.Time
	nonDarkStreak int
	probedDark    bool
	zeroFPSStreak int
	probing       atomic.Bool
}

func (m *androidScreenMonitor) current() androidScreenState {
	return androidScreenState(m.state.Load())
}

func (m *androidScreenMonitor) set(st androidScreenState) {
	m.state.Store(int32(st))
}

// isNearBlackFrame 按 16x16 网格抽样像素亮度，判定帧是否近黑（息屏黑帧或 FLAG_SECURE）。
func isNearBlackFrame(img *image.RGBA) bool {
	if img == nil {
		return false
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return false
	}
	const grid = 16
	var darkCount, totalCount int
	var sumLuma int
	for gy := 0; gy < grid; gy++ {
		y := b.Min.Y + (gy*h)/grid
		for gx := 0; gx < grid; gx++ {
			x := b.Min.X + (gx*w)/grid
			i := img.PixOffset(x, y)
			r, g, bl := int(img.Pix[i]), int(img.Pix[i+1]), int(img.Pix[i+2])
			luma := (299*r + 587*g + 114*bl) / 1000
			if luma <= 18 {
				darkCount++
			}
			sumLuma += luma
			totalCount++
		}
	}
	if totalCount == 0 {
		return false
	}
	return darkCount*10 >= totalCount*9 && sumLuma/totalCount <= 18
}

func (a *app) observeAndroidFrame(s *androidMirrorStream, frame *image.RGBA, now time.Time) {
	mon := &s.screenMon
	if now.Sub(mon.lastSampleAt) < 500*time.Millisecond {
		if mon.current() == screenWaking && !isNearBlackFrame(frame) {
			mon.set(screenNormal)
			if s.invalidate != nil {
				s.invalidate()
			}
		}
		return
	}
	mon.lastSampleAt = now
	if isNearBlackFrame(frame) {
		mon.nonDarkStreak = 0
		if mon.darkSince.IsZero() {
			mon.darkSince = now
		}
		if !mon.probedDark && now.Sub(mon.darkSince) >= 2*time.Second {
			mon.probedDark = true
			a.probeAndroidScreenState(s, true)
		}
		return
	}
	mon.darkSince = time.Time{}
	mon.probedDark = false
	mon.nonDarkStreak++
	st := mon.current()
	if st == screenWaking || (st != screenNormal && mon.nonDarkStreak >= 2) {
		mon.set(screenNormal)
		if s.invalidate != nil {
			s.invalidate()
		}
	}
}

func (a *app) tickAndroidScreenIdle(s *androidMirrorStream) {
	if s == nil || !s.ready || s.err != nil || s.deviceID == "" {
		return
	}
	mon := &s.screenMon
	if s.decodedFPS > 0 || s.presentedFPS > 0 {
		mon.zeroFPSStreak = 0
		if mon.current() == screenWaking {
			mon.set(screenNormal)
		}
		return
	}
	mon.zeroFPSStreak++
	if mon.zeroFPSStreak >= 3 && mon.current() == screenNormal {
		mon.zeroFPSStreak = 0
		a.probeAndroidScreenState(s, false)
	}
}

func (a *app) probeAndroidScreenState(s *androidMirrorStream, checkProtected bool) {
	if s == nil || s.deviceID == "" || !s.screenMon.probing.CompareAndSwap(false, true) {
		return
	}
	token := s.screenMon.probeToken.Add(1)
	serial := s.deviceID
	done := s.done
	go func() {
		defer s.screenMon.probing.Store(false)
		adb, _, err := androidassets.Paths()
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if done != nil {
			go func() {
				select {
				case <-done:
					cancel()
				case <-ctx.Done():
				}
			}()
		}
		dev := androiddevice.Device{Bridge: androidmirror.Client{ADBPath: adb}, Serial: serial}
		power, err := dev.DisplayPower(ctx)
		if err != nil || ctx.Err() != nil {
			return
		}
		next := screenNormal
		switch power {
		case androiddevice.DisplayOff:
			next = screenOff
		default:
			if checkProtected {
				if protected, err := dev.ScreenProtected(ctx); err == nil && protected {
					next = screenProtected
				}
			}
		}
		a.update(func() {
			if a.androidMirror != s || s.screenMon.probeToken.Load() != token {
				return
			}
			if next != screenNormal || s.screenMon.current() == screenOff || s.screenMon.current() == screenWaking {
				s.screenMon.set(next)
			}
		})
	}()
}

func (a *app) wakeAndroidScreen(s *androidMirrorStream) {
	if s == nil {
		return
	}
	if a.enqueueAndroidInput(s, androidInput{kind: androidWakeDisplay}) {
		s.screenMon.probeToken.Add(1)
		s.screenMon.set(screenWaking)
		s.toolbar.displayOff = false
		s.setStatus(appL().AndroidScreenWaking())
	}
}
