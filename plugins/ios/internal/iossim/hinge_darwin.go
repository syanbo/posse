//go:build darwin

package iossim

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

const ioCFSerializeToBinary uint32 = 1

type hingeSerializeAPI struct {
	ioCFSerialize   func(uintptr, uint32) uintptr
	cfDataGetLength func(uintptr) int64
	cfDataGetPtr    func(uintptr) unsafe.Pointer
	cfRelease       func(uintptr)
	clsMutableDict  objc.Class
	clsNumber       objc.Class
}

var loadHingeSerializeAPI = sync.OnceValues(func() (*hingeSerializeAPI, error) {
	iokit, err := purego.Dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("dlopen IOKit: %w", err)
	}
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, fmt.Errorf("dlopen CoreFoundation: %w", err)
	}
	bind := func(h uintptr, fptr any, name string) error {
		sym, derr := purego.Dlsym(h, name)
		if derr != nil {
			return fmt.Errorf("dlsym %s: %w", name, derr)
		}
		purego.RegisterFunc(fptr, sym)
		return nil
	}
	api := &hingeSerializeAPI{
		clsMutableDict: objc.GetClass("NSMutableDictionary"),
		clsNumber:      objc.GetClass("NSNumber"),
	}
	if api.clsMutableDict == 0 || api.clsNumber == 0 {
		return nil, errors.New("Foundation NSMutableDictionary/NSNumber unavailable")
	}
	if err := bind(iokit, &api.ioCFSerialize, "IOCFSerialize"); err != nil {
		return nil, err
	}
	if err := bind(cf, &api.cfDataGetLength, "CFDataGetLength"); err != nil {
		return nil, err
	}
	if err := bind(cf, &api.cfDataGetPtr, "CFDataGetBytePtr"); err != nil {
		return nil, err
	}
	if err := bind(cf, &api.cfRelease, "CFRelease"); err != nil {
		return nil, err
	}
	return api, nil
})

// serializeVirtualControlPayload 使用 Apple IOCFSerialize 编码虚拟传感器 4 键控制字典（铰链角度 / 折叠屏朝向共用）。
func serializeVirtualControlPayload(sim *simAPI, source, controlType string, val objc.ID) ([]byte, error) {
	hapi, err := loadHingeSerializeAPI()
	if err != nil {
		return nil, err
	}
	var out []byte
	var serErr error
	sim.withPool(func() {
		dict := objc.Send[objc.ID](objc.ID(hapi.clsMutableDict), objc.RegisterName("dictionaryWithCapacity:"), 4)
		if dict == 0 {
			serErr = errors.New("failed to allocate NSMutableDictionary")
			return
		}
		selSet := objc.RegisterName("setObject:forKey:")
		objc.Send[uintptr](dict, selSet, sim.nsString("com.apple.Virtualization.VirtualMachines"), sim.nsString("provider"))
		objc.Send[uintptr](dict, selSet, sim.nsString(source), sim.nsString("source"))
		objc.Send[uintptr](dict, selSet, sim.nsString(controlType), sim.nsString("type"))
		objc.Send[uintptr](dict, selSet, val, sim.nsString("value"))

		cfData := hapi.ioCFSerialize(uintptr(dict), ioCFSerializeToBinary)
		if cfData == 0 {
			serErr = errors.New("IOCFSerialize returned nil")
			return
		}
		defer hapi.cfRelease(cfData)
		n := hapi.cfDataGetLength(cfData)
		if n <= 0 {
			serErr = errors.New("IOCFSerialize returned empty data")
			return
		}
		ptr := hapi.cfDataGetPtr(cfData)
		if ptr == nil {
			serErr = errors.New("CFDataGetBytePtr returned nil")
			return
		}
		out = make([]byte, int(n))
		copy(out, unsafe.Slice((*byte)(ptr), int(n)))
	})
	return out, serErr
}

// serializeHingePayload 使用 Apple IOCFSerialize 将 4 键铰链控制字典编码为二进制载荷。
func serializeHingePayload(sim *simAPI, angleDeg float64) ([]byte, error) {
	hapi, err := loadHingeSerializeAPI()
	if err != nil {
		return nil, err
	}
	deg := ClampHingeAngle(angleDeg)
	var out []byte
	var serErr error
	sim.withPool(func() {
		num := objc.Send[objc.ID](objc.ID(hapi.clsNumber), objc.RegisterName("numberWithDouble:"), deg)
		out, serErr = serializeVirtualControlPayload(sim, "hinge-slider-control", "range", num)
	})
	return out, serErr
}

// serializeOrientationPayload 使用 Apple IOCFSerialize 编码 iPhone Duo 朝向控制字典（orientation-picker-control）。
func serializeOrientationPayload(sim *simAPI, value string) ([]byte, error) {
	var out []byte
	var serErr error
	sim.withPool(func() {
		out, serErr = serializeVirtualControlPayload(sim, "orientation-picker-control", "enum", sim.nsString(value))
	})
	return out, serErr
}

// FoldState 返回当前会话的折叠屏状态（非折叠设备 Foldable=false）。
func (s *Session) FoldState() FoldState {
	if s == nil {
		return FoldState{}
	}
	s.mu.Lock()
	displays := append([]DisplayInfo(nil), s.displays...)
	active := s.active
	angle := s.foldAngle
	tracked := s.foldAngleSet
	s.mu.Unlock()
	return ComputeFoldState(displays, active, angle, tracked)
}

// ensureVendorDefinedSender 获取支持 VendorDefined 的 DTUHID 主通道（不走 Legacy Indigo）。
// 若当前会话被显式配置为 Legacy Indigo，会临时建立一条短生命周期 DTUHID 连接并在发送后关闭。
func (s *Session) ensureVendorDefinedSender(ctx context.Context) (vendorDefinedSender, func(), error) {
	// 优先复用常驻主通道（已激活虚拟服务，零冷启动等待）。
	s.hidMu.Lock()
	if s.hidLease != nil && s.hidLease.Valid() {
		if vs, ok := s.hidLease.PrimarySender().(vendorDefinedSender); ok && s.hidLease.PrimarySender().Healthy() {
			s.hidMu.Unlock()
			return vs, nil, nil
		}
	}
	if s.ownedPrimary != nil && s.ownedPrimary.Healthy() {
		if vs, ok := s.ownedPrimary.(vendorDefinedSender); ok {
			s.hidMu.Unlock()
			return vs, nil, nil
		}
	}
	s.hidMu.Unlock()

	if _, _, err := s.ensureHIDSender(ctx, s.ActiveDisplayInfo()); err == nil {
		s.hidMu.Lock()
		var freshlyOpened vendorDefinedSender
		if s.hidLease != nil && s.hidLease.Valid() {
			if vs, ok := s.hidLease.PrimarySender().(vendorDefinedSender); ok && s.hidLease.PrimarySender().Healthy() {
				freshlyOpened = vs
			}
		}
		if freshlyOpened == nil && s.ownedPrimary != nil && s.ownedPrimary.Healthy() {
			if vs, ok := s.ownedPrimary.(vendorDefinedSender); ok {
				freshlyOpened = vs
			}
		}
		s.hidMu.Unlock()
		if freshlyOpened != nil {
			// 新建 dtuhidd 通道后等待 backboardd 完成 avpCustom 虚拟服务绑定，避免首条铰链事件丢弃。
			_ = sleepWithCtx(ctx, 220*time.Millisecond)
			return freshlyOpened, nil, nil
		}
	}

	// 回退：当前处于 Legacy Indigo 模式时，按需建立一次 DTUHID 连接并等待 backboardd 挂载虚拟服务。
	dev := s.retainSimDev()
	if dev == 0 {
		return nil, nil, errors.New("simulator session is closed")
	}
	defer s.api.withPool(func() {
		objc.Send[uintptr](dev, objc.RegisterName("release"))
	})
	tr, err := openDTUHIDTransport(ctx, s.api, dev)
	if err != nil {
		return nil, nil, fmt.Errorf("open dtuhid for hinge: %w", err)
	}
	_ = sleepWithCtx(ctx, 220*time.Millisecond)
	cleanup := func() {
		_ = sleepWithCtx(context.Background(), 220*time.Millisecond)
		_ = tr.Close()
	}
	return tr, cleanup, nil
}

// SetHingeAngle 向折叠屏模拟器注入目标铰链角度（0..180 度），并刷新活跃屏与画面帧。
func (s *Session) SetHingeAngle(ctx context.Context, degrees float64) (FoldState, error) {
	if s == nil || s.closedAtomic.Load() {
		return FoldState{}, errors.New("simulator session is closed")
	}
	deg := ClampHingeAngle(degrees)
	data, err := serializeHingePayload(s.api, deg)
	if err != nil {
		return FoldState{}, fmt.Errorf("serialize hinge payload: %w", err)
	}
	vs, cleanup, err := s.ensureVendorDefinedSender(ctx)
	if err != nil {
		return FoldState{}, err
	}
	if cleanup != nil {
		defer cleanup()
	}
	if err := vs.VendorDefined(HingeUsagePage, HingeUsage, HingeVersion, data); err != nil {
		return FoldState{}, fmt.Errorf("send hinge angle: %w", err)
	}

	s.mu.Lock()
	prevPose := FoldPoseFromAngle(s.foldAngle)
	wasTracked := s.foldAngleSet
	s.foldAngle = deg
	s.foldAngleSet = true
	displays := append([]DisplayInfo(nil), s.displays...)
	active := s.active
	curOrientIdx := FoldOrientIndexFromDisplay(active)
	if s.physicalOrientSet && active.RenderOrientation() == s.lastDisplayRot {
		curOrientIdx = s.physicalOrient
	}
	s.mu.Unlock()

	nextPose := FoldPoseFromAngle(deg)
	crossedPanel := !wasTracked || (prevPose == FoldPoseClosed) != (nextPose == FoldPoseClosed)
	// iPhone Duo 跨内外屏切换时，刚唤醒的另一块屏可能仍滞留在上次的旧朝向（例如内屏竖折 rot90，
	// 合盖后外屏却滞留在上次横屏 rot270），且外屏不支持倒置态（pud）。
	// 跨屏瞬间同步向新屏重申一致的物理朝向（pud 自动归正为 portrait），保证合盖/展开永不错轴。
	targetOrientIdx := curOrientIdx
	if nextPose == FoldPoseClosed && targetOrientIdx == 2 {
		targetOrientIdx = 0
	}
	wantAxis := FoldAxisForDisplay(active)
	if crossedPanel && targetOrientIdx >= 0 && targetOrientIdx < len(foldOrientOrder) {
		if orientData, oerr := serializeOrientationPayload(s.api, foldOrientOrder[targetOrientIdx]); oerr == nil {
			if vs.VendorDefined(HingeUsagePage, HingeUsage, HingeVersion, orientData) == nil {
				s.mu.Lock()
				s.physicalOrient = targetOrientIdx
				s.physicalOrientSet = true
				s.lastDisplayRot = active.RenderOrientation()
				s.mu.Unlock()
			}
		}
	}

	if s.hidPool != nil {
		s.hidPool.InvalidateDisplay(s.udid)
	}

	gen := s.foldRefreshGen.Add(1)
	if crossedPanel {
		// 跨越外屏/内屏边界时系统背光切换需要 150~900ms，按代数合并异步刷新并在新屏亮起后校验折轴对齐。
		s.RefreshDisplays()
		go func() {
			reasserted := false
			for _, delay := range []time.Duration{140 * time.Millisecond, 220 * time.Millisecond, 360 * time.Millisecond, 520 * time.Millisecond} {
				time.Sleep(delay)
				if s.closedAtomic.Load() || s.foldRefreshGen.Load() != gen {
					return
				}
				s.RefreshDisplays()
				if !reasserted && targetOrientIdx >= 0 && targetOrientIdx < len(foldOrientOrder) {
					curAct := s.ActiveDisplayInfo()
					wantInner := nextPose != FoldPoseClosed
					isCurInner := curAct.DisplayID != 0 && !curAct.Primary
					if isCurInner == wantInner && wantAxis != "" && FoldAxisForDisplay(curAct) != wantAxis {
						reasserted = true
						if orientData, oerr := serializeOrientationPayload(s.api, foldOrientOrder[targetOrientIdx]); oerr == nil {
							rctx, rcancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
							if rvs, rcleanup, rerr := s.ensureVendorDefinedSender(rctx); rerr == nil {
								_ = rvs.VendorDefined(HingeUsagePage, HingeUsage, HingeVersion, orientData)
								if rcleanup != nil {
									rcleanup()
								}
								s.mu.Lock()
								s.physicalOrient = targetOrientIdx
								s.physicalOrientSet = true
								s.lastDisplayRot = curAct.RenderOrientation()
								s.mu.Unlock()
							}
							rcancel()
						}
					}
				}
			}
		}()
	}

	if !IsFoldableDisplays(displays) {
		return FoldState{}, nil
	}
	return FoldState{
		Foldable: true,
		Pose:     nextPose,
		Angle:    deg,
		Axis:     FoldAxisForDisplay(active),
		Inner:    nextPose != FoldPoseClosed,
	}, nil
}

// SetHingeAngleHeadless 供无头 CLI（posse ios sim pose）复用 HIDPool 注入铰链角度，并返回切换后的折叠状态。
func SetHingeAngleHeadless(ctx context.Context, tc Toolchain, udid string, pool *HIDPool, degrees float64) (FoldState, DisplayInfo, error) {
	// 失效单屏快捷缓存，确保 OpenSession 拿到完整的多屏列表以判定是否折叠屏。
	if pool != nil {
		pool.InvalidateDisplay(udid)
	}
	sess, err := OpenSession(ctx, tc, udid, SessionOptions{HIDPool: pool})
	if err != nil {
		return FoldState{}, DisplayInfo{}, err
	}
	defer sess.Close()
	if !IsFoldableDisplays(sess.Displays()) {
		return FoldState{}, sess.ActiveDisplayInfo(), errors.New("this simulator does not support foldable hinge poses")
	}
	deg := ClampHingeAngle(degrees)
	// 若刚新建常驻连接，留出极短窗口让 backboardd 完成虚拟 HID 服务挂载，避免首条事件被丢弃。
	if pool != nil {
		if lease, lerr := pool.Acquire(ctx, tc, udid); lerr == nil {
			lease.Release()
			_ = sleepWithCtx(ctx, 180*time.Millisecond)
		}
	}
	if _, err := sess.SetHingeAngle(ctx, deg); err != nil {
		return FoldState{}, DisplayInfo{}, err
	}
	wantInner := FoldPoseFromAngle(deg) != FoldPoseClosed
	// 同屏调角度立即确认；跨外屏/内屏切换时轮询等待系统背光切换落定（上限 ~1.6s）。
	deadline := time.Now().Add(1600 * time.Millisecond)
	for {
		sess.refreshDisplaysOnce()
		act := sess.ActiveDisplayInfo()
		isInner := act.DisplayID != 0 && !act.Primary
		if isInner == wantInner || time.Now().After(deadline) {
			fs := ComputeFoldState(sess.Displays(), act, deg, true)
			return fs, act, nil
		}
		if err := sleepWithCtx(ctx, 200*time.Millisecond); err != nil {
			fs := ComputeFoldState(sess.Displays(), act, deg, true)
			return fs, act, nil
		}
	}
}

// RotateFoldable 通过 DTUHID orientation-picker-control 旋转折叠屏模拟器（修复 devicectl orientation rotate 在 iPhone Duo 上不生效的问题）。
func (s *Session) RotateFoldable(ctx context.Context, dir string) (FoldState, error) {
	if s == nil || s.closedAtomic.Load() {
		return FoldState{}, errors.New("simulator session is closed")
	}
	s.mu.Lock()
	active := s.active
	curRot := active.RenderOrientation()
	curIdx := FoldOrientIndexFromDisplay(active)
	if s.physicalOrientSet && curRot == s.lastDisplayRot {
		curIdx = s.physicalOrient
	}
	skipPUD := active.Primary
	s.mu.Unlock()

	nextIdx, val, ok := StepFoldOrientation(curIdx, dir, skipPUD)
	if !ok {
		return FoldState{}, fmt.Errorf("invalid rotation direction %q (use left or right)", dir)
	}
	return s.sendFoldableOrientation(ctx, nextIdx, val)
}

// SetFoldableOrientation 将折叠屏模拟器设为指定物理朝向。
func (s *Session) SetFoldableOrientation(ctx context.Context, orient string) (FoldState, error) {
	if s == nil || s.closedAtomic.Load() {
		return FoldState{}, errors.New("simulator session is closed")
	}
	idx, val, ok := FoldOrientationValue(orient)
	if !ok {
		return FoldState{}, fmt.Errorf("invalid orientation %q", orient)
	}
	return s.sendFoldableOrientation(ctx, idx, val)
}

func (s *Session) sendFoldableOrientation(ctx context.Context, nextIdx int, val string) (FoldState, error) {
	data, err := serializeOrientationPayload(s.api, val)
	if err != nil {
		return FoldState{}, fmt.Errorf("serialize orientation payload: %w", err)
	}
	vs, cleanup, err := s.ensureVendorDefinedSender(ctx)
	if err != nil {
		return FoldState{}, err
	}
	if cleanup != nil {
		defer cleanup()
	}
	if err := vs.VendorDefined(HingeUsagePage, HingeUsage, HingeVersion, data); err != nil {
		return FoldState{}, fmt.Errorf("send foldable orientation: %w", err)
	}

	s.mu.Lock()
	s.physicalOrient = nextIdx
	s.physicalOrientSet = true
	s.lastDisplayRot = s.active.RenderOrientation()
	s.mu.Unlock()

	if s.hidPool != nil {
		s.hidPool.InvalidateDisplay(s.udid)
	}

	gen := s.foldRefreshGen.Add(1)
	go func() {
		for _, delay := range []time.Duration{200 * time.Millisecond, 350 * time.Millisecond} {
			time.Sleep(delay)
			if s.closedAtomic.Load() || s.foldRefreshGen.Load() != gen {
				return
			}
			s.RefreshDisplays()
		}
	}()
	return s.FoldState(), nil
}

// RotateFoldableHeadless 供无头 CLI 旋转折叠屏模拟器，并等待活跃屏方向刷新。
func RotateFoldableHeadless(ctx context.Context, tc Toolchain, udid string, pool *HIDPool, dir string) (FoldState, DisplayInfo, error) {
	if pool != nil {
		pool.InvalidateDisplay(udid)
	}
	sess, err := OpenSession(ctx, tc, udid, SessionOptions{HIDPool: pool})
	if err != nil {
		return FoldState{}, DisplayInfo{}, err
	}
	defer sess.Close()
	if !IsFoldableDisplays(sess.Displays()) {
		return FoldState{}, sess.ActiveDisplayInfo(), errors.New("this simulator does not support foldable orientation")
	}
	prevRot := sess.ActiveDisplayInfo().RenderOrientation()
	if pool != nil {
		if lease, lerr := pool.Acquire(ctx, tc, udid); lerr == nil {
			lease.Release()
			_ = sleepWithCtx(ctx, 180*time.Millisecond)
		}
	}
	if _, err := sess.RotateFoldable(ctx, dir); err != nil {
		return FoldState{}, DisplayInfo{}, err
	}
	deadline := time.Now().Add(1200 * time.Millisecond)
	for {
		sess.refreshDisplaysOnce()
		act := sess.ActiveDisplayInfo()
		if act.RenderOrientation() != prevRot || time.Now().After(deadline) {
			return sess.FoldState(), act, nil
		}
		if err := sleepWithCtx(ctx, 180*time.Millisecond); err != nil {
			return sess.FoldState(), act, nil
		}
	}
}
