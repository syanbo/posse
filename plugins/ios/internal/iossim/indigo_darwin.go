//go:build darwin

package iossim

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego/objc"
)

// indigoTransport 封装基于 SimulatorKit.SimDeviceLegacyHIDClient 的旧版 Indigo HID 通道（含 60Hz 快路径）。
type indigoTransport struct {
	api        *simAPI
	hid        objc.ID
	mu         sync.Mutex
	closed     atomic.Bool
	lastMoveAt time.Time
	lastErr    string
}

func openIndigoTransport(api *simAPI, tc Toolchain, simDev objc.ID) (*indigoTransport, error) {
	if simDev == 0 {
		return nil, errors.New("indigo: nil SimDevice")
	}
	if tc.SimulatorKitPath == "" {
		return nil, errors.New("indigo: SimulatorKit path is empty")
	}
	if err := api.ensureSimulatorKit(tc.SimulatorKitPath); err != nil {
		return nil, err
	}
	if api.clsHID == 0 {
		return nil, errors.New("indigo: SimDeviceLegacyHIDClient unavailable")
	}
	var hid objc.ID
	var nsErr objc.ID
	api.withPool(func() {
		alloc := objc.Send[objc.ID](objc.ID(api.clsHID), objc.RegisterName("alloc"))
		hid = objc.Send[objc.ID](alloc, objc.RegisterName("initWithDevice:error:"), simDev, unsafe.Pointer(&nsErr))
	})
	if hid == 0 {
		return nil, fmt.Errorf("indigo initWithDevice failed: %s", errString(nsErr))
	}
	return &indigoTransport{api: api, hid: hid}, nil
}

// openLegacyIndigoForDevice 供非主屏按需懒建 Legacy Indigo 备胎，单屏设备绝不提前加载 SimulatorKit。
func openLegacyIndigoForDevice(tc Toolchain, udid string) (hidSender, error) {
	api, err := loadSimAPI()
	if err != nil {
		return nil, err
	}
	var simDev objc.ID
	var findErr error
	api.withPool(func() {
		simDev, _, findErr = api.findSimDevice(tc.DeveloperDir, udid)
	})
	if findErr != nil {
		return nil, findErr
	}
	defer api.withPool(func() {
		if simDev != 0 {
			objc.Send[uintptr](simDev, objc.RegisterName("release"))
		}
	})
	return openIndigoTransport(api, tc, simDev)
}

func (tr *indigoTransport) Kind() HIDTransportKind { return HIDTransportIndigo }

func (tr *indigoTransport) Healthy() bool {
	return !tr.closed.Load()
}

func (tr *indigoTransport) LastError() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.lastErr
}

func (tr *indigoTransport) retainHID() objc.ID {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.closed.Load() || tr.hid == 0 {
		return 0
	}
	objc.Send[objc.ID](tr.hid, objc.RegisterName("retain"))
	return tr.hid
}

func (tr *indigoTransport) Touch(action TouchAction, _ digitizerOwner, p1 NormPoint, p2 *NormPoint, disp DisplayInfo) error {
	if tr.closed.Load() {
		return errors.New("indigo transport is closed")
	}
	if tr.api.mkMouse == nil {
		return errors.New("simulator HID client unavailable")
	}
	tr.mu.Lock()
	if tr.closed.Load() || tr.hid == 0 {
		tr.mu.Unlock()
		return errors.New("simulator HID client unavailable")
	}
	useFast := p2 == nil && tr.api.fastTouch.ready
	if !useFast && action == TouchMove && time.Since(tr.lastMoveAt) < 17*time.Millisecond {
		tr.mu.Unlock()
		return nil
	}
	if action == TouchMove {
		tr.lastMoveAt = time.Now()
	} else {
		tr.lastMoveAt = time.Time{}
	}
	hid := tr.hid
	objc.Send[objc.ID](hid, objc.RegisterName("retain"))
	tr.mu.Unlock()

	logW, logH := disp.LogicalWidth(), disp.LogicalHeight()
	if logW <= 0 || logH <= 0 {
		// p1/p2 已按视口归一化到 [0..1]，DisplayInfo 缺失时按单位画布直传避免跨机型比例偏差。
		logW, logH = 1, 1
	}
	c1 := cgPoint{X: clampNorm(p1.X) * logW, Y: clampNorm(p1.Y) * logH}
	var c2Ptr *cgPoint
	if p2 != nil {
		c2 := cgPoint{X: clampNorm(p2.X) * logW, Y: clampNorm(p2.Y) * logH}
		c2Ptr = &c2
	}

	var evType uint32
	switch action {
	case TouchDown:
		evType = 1
	case TouchUp:
		evType = 2
	default:
		evType = 6
	}
	target := indigoTargetForDisplay(disp.DisplayID)

	tr.api.withPool(func() {
		defer objc.Send[uintptr](hid, objc.RegisterName("release"))
		var msg unsafe.Pointer
		if useFast {
			msg = tr.api.buildFastTouchMessage(action, clampNorm(p1.X), clampNorm(p1.Y), target)
		}
		if msg == nil {
			msg = tr.api.mkMouse(&c1, c2Ptr, target, evType, 0, logW, logH)
		}
		if msg == nil {
			return
		}
		objc.Send[uintptr](
			hid,
			objc.RegisterName("sendWithMessage:freeWhenDone:completionQueue:completion:"),
			uintptr(msg), true, uintptr(0), uintptr(0),
		)
	})
	return nil
}

func (tr *indigoTransport) ReleaseActive() error { return nil }

func (tr *indigoTransport) Button(ctx context.Context, kind ButtonKind, count int) error {
	if count <= 0 {
		count = 1
	}
	src, err := buttonSourceCode(kind)
	if err != nil {
		return err
	}
	if tr.closed.Load() {
		return errors.New("indigo transport is closed")
	}
	if tr.api.mkButton == nil {
		return errors.New("simulator HID client unavailable")
	}
	hid := tr.retainHID()
	if hid == 0 {
		return errors.New("simulator HID client unavailable")
	}
	var waitErr error
	tr.api.withPool(func() {
		defer objc.Send[uintptr](hid, objc.RegisterName("release"))
		sel := objc.RegisterName("sendWithMessage:freeWhenDone:completionQueue:completion:")
		for i := range count {
			if i > 0 {
				if err := sleepWithCtx(ctx, 60*time.Millisecond); err != nil {
					waitErr = err
					return
				}
			}
			if m1 := tr.api.mkButton(src, 1, 0x32); m1 != 0 {
				objc.Send[uintptr](hid, sel, m1, true, uintptr(0), uintptr(0))
			}
			werr := sleepWithCtx(ctx, 35*time.Millisecond)
			if m2 := tr.api.mkButton(src, 2, 0x32); m2 != 0 {
				objc.Send[uintptr](hid, sel, m2, true, uintptr(0), uintptr(0))
			}
			if werr != nil {
				waitErr = werr
				return
			}
		}
	})
	return waitErr
}

func (tr *indigoTransport) KeyChord(ctx context.Context, mods []uint32, usage uint32) error {
	if tr.closed.Load() {
		return errors.New("indigo transport is closed")
	}
	if tr.api.mkKey == nil {
		return errors.New("simulator HID client unavailable")
	}
	hid := tr.retainHID()
	if hid == 0 {
		return errors.New("simulator HID client unavailable")
	}
	var waitErr error
	tr.api.withPool(func() {
		defer objc.Send[uintptr](hid, objc.RegisterName("release"))
		sel := objc.RegisterName("sendWithMessage:freeWhenDone:completionQueue:completion:")
		send := func(code, op uint32) {
			if m := tr.api.mkKey(code, op); m != 0 {
				objc.Send[uintptr](hid, sel, m, true, uintptr(0), uintptr(0))
			}
		}
		pressed := make([]uint32, 0, len(mods)+1)
		releaseAll := func() {
			for i := len(pressed) - 1; i >= 0; i-- {
				send(pressed[i], 2)
				if i > 0 {
					time.Sleep(15 * time.Millisecond)
				}
			}
		}
		for _, m := range mods {
			send(m, 1)
			pressed = append(pressed, m)
			if err := sleepWithCtx(ctx, 15*time.Millisecond); err != nil {
				waitErr = err
				releaseAll()
				return
			}
		}
		send(usage, 1)
		pressed = append(pressed, usage)
		waitErr = sleepWithCtx(ctx, 25*time.Millisecond)
		releaseAll()
	})
	return waitErr
}

func (tr *indigoTransport) Flush() error { return nil }

func (tr *indigoTransport) Close() error {
	if tr.closed.Swap(true) {
		return nil
	}
	tr.mu.Lock()
	hid := tr.hid
	tr.hid = 0
	tr.mu.Unlock()
	if hid != 0 {
		tr.api.withPool(func() {
			objc.Send[uintptr](hid, objc.RegisterName("release"))
		})
	}
	return nil
}

// openHIDTransport 按能力探测协商模拟器 HID 通道：
//   - mode=indigo：仅开 Legacy Indigo；
//   - mode=dtuhid：仅开 DTUHID XPC，失败直接报错；
//   - mode=auto：优先探测 DTUHID（lookup + _4sim + barrier 探活），不可用时按设备粘滞回退 Legacy Indigo 并记录原因；
//     单屏设备不预建 Legacy 备胎，遇到非主屏时由 HIDPool 按需懒建。
func openHIDTransport(ctx context.Context, tc Toolchain, udid string, mode HIDTransportMode) (hidSender, hidSender, HIDStatus, error) {
	api, err := loadSimAPI()
	if err != nil {
		return nil, nil, HIDStatus{}, err
	}
	var simDev objc.ID
	var findErr error
	api.withPool(func() {
		simDev, _, findErr = api.findSimDevice(tc.DeveloperDir, udid)
	})
	if findErr != nil {
		return nil, nil, HIDStatus{}, findErr
	}
	defer api.withPool(func() {
		if simDev != 0 {
			objc.Send[uintptr](simDev, objc.RegisterName("release"))
		}
	})

	st := HIDStatus{CoreSimulatorVersion: tc.CoreSimulatorVersion}
	switch mode {
	case HIDModeIndigo:
		ind, ierr := openIndigoTransport(api, tc, simDev)
		if ierr != nil {
			st.LastError = ierr.Error()
			return nil, nil, st, ierr
		}
		st.Transport = HIDTransportIndigo
		return ind, nil, st, nil

	case HIDModeDTUHID:
		dtu, derr := openDTUHIDTransport(ctx, api, simDev)
		if derr != nil {
			st.LastError = derr.Error()
			return nil, nil, st, derr
		}
		st.Transport = HIDTransportDTUHID
		return dtu, nil, st, nil

	default: // HIDModeAuto: 能力探测驱动
		dtu, derr := openDTUHIDTransport(ctx, api, simDev)
		if derr == nil {
			st.Transport = HIDTransportDTUHID
			return dtu, nil, st, nil
		}
		st.FallbackReason = derr.Error()
		ind, ierr := openIndigoTransport(api, tc, simDev)
		if ierr != nil {
			st.LastError = fmt.Sprintf("dtuhid: %v; indigo: %v", derr, ierr)
			return nil, nil, st, fmt.Errorf("open simulator HID failed (dtuhid: %v; indigo: %w)", derr, ierr)
		}
		st.Transport = HIDTransportIndigo
		return ind, nil, st, nil
	}
}
