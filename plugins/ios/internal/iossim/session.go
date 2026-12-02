package iossim

import (
	"image"
)

// TouchAction 表示单指或多指触控阶段。
type TouchAction uint8

const (
	TouchDown TouchAction = iota
	TouchMove
	TouchUp
)

// SessionOptions 配置模拟器原生会话参数。
type SessionOptions struct {
	MaxLongSide int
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
