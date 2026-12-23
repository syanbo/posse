package iossim

import (
	"fmt"
	"image"
	"strings"
)

type cgPoint struct{ X, Y float64 }

// TouchAction 表示单指或多指触控阶段。
type TouchAction uint8

const (
	TouchDown TouchAction = iota
	TouchMove
	TouchUp
)

// SessionOptions 配置模拟器原生会话参数。
// 当 OnFrame == nil 时进入无帧模式（不注册 IOSurface 回调、不抓初始帧），供无头 CLI 复用 HIDPool。
type SessionOptions struct {
	MaxLongSide int
	MaxFPS      int // 预览帧率上限：0 默认 60fps（对 120Hz ProMotion 合并尾帧减载），<0 不限帧
	HIDPool     *HIDPool
	OnFrame     func(frame *image.RGBA, disp DisplayInfo)
	OnError     func(err error)
}

// ButtonKind 表示可模拟的硬件按键。
type ButtonKind string

const (
	ButtonHome       ButtonKind = "home"
	ButtonLock       ButtonKind = "lock"
	ButtonSiri       ButtonKind = "siri"
	ButtonSide       ButtonKind = "side"
	ButtonVolumeUp   ButtonKind = "volumeUp"
	ButtonVolumeDown ButtonKind = "volumeDown"
)

// indigoTargetForDisplay 返回指定显示器的 Indigo HID 目标值。
// 多屏设备（如 iPhone Duo）通过 0x40000000 | displayId 寻址具体屏幕。
func indigoTargetForDisplay(displayID uint32) uint32 {
	if displayID == 0 {
		return 0x32
	}
	return 0x40000000 | displayID
}

func mapTouchPoint(x, y, w, h int, logW, logH float64, orientation string) cgPoint {
	nx := max(0, min(1, float64(x)/float64(w)))
	ny := max(0, min(1, float64(y)/float64(h)))
	switch strings.ToLower(strings.TrimSpace(orientation)) {
	case "rot180":
		nx, ny = 1-nx, 1-ny
	case "rot90":
		nx, ny = ny, 1-nx
	case "rot270":
		nx, ny = 1-ny, nx
	}
	return cgPoint{X: nx * logW, Y: ny * logH}
}

func buttonSourceCode(kind ButtonKind) (uint32, error) {
	switch kind {
	case ButtonHome:
		// SimulatorKit 中 Consumer Menu(0x40) 对应 0，Power(0x30) 对应 1，Help/Siri(0x95) 对应 0xbb8。
		return 0, nil
	case ButtonLock:
		return 1, nil
	case ButtonSiri:
		return 0xbb8, nil
	case ButtonSide:
		return 1, nil
	case ButtonVolumeDown:
		return 5, nil
	case ButtonVolumeUp:
		return 6, nil
	default:
		return 0, fmt.Errorf("unsupported simulator button %q", kind)
	}
}

func scaleDims(w, h, maxLong int) (int, int) {
	if maxLong <= 0 || (w <= maxLong && h <= maxLong) {
		return w, h
	}
	if w >= h {
		return maxLong, max(1, (h*maxLong)/w)
	}
	return max(1, (w*maxLong)/h), maxLong
}
