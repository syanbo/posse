//go:build darwin

package iossim

import (
	"encoding/binary"
	"math"
	"time"
	"unsafe"
)

// indigoTouchTemplate 保存启动时经官方 IndigoHIDMessageForMouseNSEvent 样本校准出的单指报文模板。
// 仅当 msgh_size、归一化坐标偏移和 target 偏移全部唯一命中时激活；任何 Xcode ABI 变更都会自动回退官方符号。
type indigoTouchTemplate struct {
	ready     bool
	size      int
	xOff      int
	yOff      int
	targetOff int
	down      []byte
	move      []byte
	up        []byte
}

func (a *simAPI) calibrateFastTouch() {
	if a.mkMouse == nil || a.cCalloc == nil || a.cFree == nil {
		return
	}
	// 用两组精确二进制无损浮点坐标（0.25/0.75 与 0.625/0.375）和不同 target 校准字节偏移。
	pA := cgPoint{X: 25, Y: 75}
	pB := cgPoint{X: 62.5, Y: 37.5}
	const (
		w, h    = 100.0, 100.0
		targetA = uint32(0x40000000)
		targetB = uint32(0x40000001)
	)
	copyAndFree := func(ptr unsafe.Pointer) []byte {
		if ptr == nil {
			return nil
		}
		defer a.cFree(ptr)
		// mach_msg_header_t: [0..3] msgh_bits, [4..7] msgh_size
		hdr := unsafe.Slice((*byte)(ptr), 8)
		sz := int(binary.LittleEndian.Uint32(hdr[4:8]))
		if sz < 64 || sz > 4096 {
			return nil
		}
		buf := make([]byte, sz)
		copy(buf, unsafe.Slice((*byte)(ptr), sz))
		return buf
	}

	downA := copyAndFree(a.mkMouse(&pA, nil, targetA, 1, 0, w, h))
	time.Sleep(22 * time.Millisecond)
	moveA := copyAndFree(a.mkMouse(&pA, nil, targetA, 6, 0, w, h))
	upA := copyAndFree(a.mkMouse(&pA, nil, targetA, 2, 0, w, h))
	downB := copyAndFree(a.mkMouse(&pB, nil, targetB, 1, 0, w, h))
	if len(downA) == 0 || len(moveA) != len(downA) || len(upA) != len(downA) || len(downB) != len(downA) {
		return
	}

	xOff, okX := findFloat64Offset(downA, downB, 0.25, 0.625)
	yOff, okY := findFloat64Offset(downA, downB, 0.75, 0.375)
	tOff, okT := findUint32Offset(downA, downB, targetA, targetB)
	if !okX || !okY || !okT || xOff == yOff {
		return
	}

	a.fastTouch = indigoTouchTemplate{
		ready:     true,
		size:      len(downA),
		xOff:      xOff,
		yOff:      yOff,
		targetOff: tOff,
		down:      downA,
		move:      moveA,
		up:        upA,
	}
}

func findFloat64Offset(a, b []byte, wantA, wantB float64) (int, bool) {
	bitsA := math.Float64bits(wantA)
	bitsB := math.Float64bits(wantB)
	found := -1
	for off := 8; off+8 <= len(a); off += 4 {
		va := binary.LittleEndian.Uint64(a[off : off+8])
		vb := binary.LittleEndian.Uint64(b[off : off+8])
		if va == bitsA && vb == bitsB {
			if found >= 0 {
				return 0, false // 多处命中时不冒险猜测，回退官方符号
			}
			found = off
		}
	}
	return found, found >= 0
}

func findUint32Offset(a, b []byte, wantA, wantB uint32) (int, bool) {
	found := -1
	for off := 8; off+4 <= len(a); off += 4 {
		va := binary.LittleEndian.Uint32(a[off : off+4])
		vb := binary.LittleEndian.Uint32(b[off : off+4])
		if va == wantA && vb == wantB {
			if found >= 0 {
				return 0, false
			}
			found = off
		}
	}
	return found, found >= 0
}

// buildFastTouchMessage 使用 libSystem calloc 分配原始 IndigoMessage（交由 sendWithMessage:freeWhenDone:true 释放）。
func (a *simAPI) buildFastTouchMessage(action TouchAction, xRatio, yRatio float64, target uint32) unsafe.Pointer {
	ft := a.fastTouch
	if !ft.ready || a.cCalloc == nil {
		return nil
	}
	var tmpl []byte
	switch action {
	case TouchDown:
		tmpl = ft.down
	case TouchMove:
		tmpl = ft.move
	case TouchUp:
		tmpl = ft.up
	default:
		return nil
	}
	ptr := a.cCalloc(1, uintptr(ft.size))
	if ptr == nil {
		return nil
	}
	dst := unsafe.Slice((*byte)(ptr), ft.size)
	copy(dst, tmpl)
	binary.LittleEndian.PutUint64(dst[ft.xOff:ft.xOff+8], math.Float64bits(xRatio))
	binary.LittleEndian.PutUint64(dst[ft.yOff:ft.yOff+8], math.Float64bits(yRatio))
	binary.LittleEndian.PutUint32(dst[ft.targetOff:ft.targetOff+4], target)
	return ptr
}

// TypeTextFast 若 text 为纯可映射 ASCII，直接走低延迟 USB HID 键码输入（不污染剪贴板）；
// 否则返回 usedHID=false，由调用方回退到粘贴板 + Cmd+V。
func (s *Session) TypeTextFast(text string) (usedHID bool, err error) {
	if !IsFastASCIIText(text) {
		return false, nil
	}
	for _, r := range text {
		usage, shift, ok := LookupASCIIHID(r)
		if !ok {
			return false, nil
		}
		var mods []uint32
		if shift {
			mods = []uint32{HIDKeyLeftShift}
		}
		if err := s.KeyChord(mods, usage); err != nil {
			return true, err
		}
	}
	return true, nil
}
