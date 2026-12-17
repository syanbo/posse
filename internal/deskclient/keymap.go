package deskclient

import (
	"math"

	"posse/internal/desk"
)

// NormalizeVideoPoint 将视图内以左上角为原点的坐标 (x, y) 按视频宽高比扣除黑边（ResizeAspect）
// 归一化到 0..65535；当点位于黑边区域时夹紧到画面边缘并报告 inside=false。
func NormalizeVideoPoint(x, y, viewW, viewH, videoW, videoH float64) (nx, ny uint16, inside bool) {
	if viewW <= 0 || viewH <= 0 {
		return 0, 0, false
	}
	rx, ry, rw, rh := 0.0, 0.0, viewW, viewH
	if videoW > 0 && videoH > 0 {
		scale := math.Min(viewW/videoW, viewH/videoH)
		rw = videoW * scale
		rh = videoH * scale
		rx = (viewW - rw) / 2
		ry = (viewH - rh) / 2
	}
	if rw <= 0 || rh <= 0 {
		return 0, 0, false
	}
	u := (x - rx) / rw
	v := (y - ry) / rh
	inside = u >= 0 && u <= 1 && v >= 0 && v <= 1
	if u < 0 {
		u = 0
	} else if u > 1 {
		u = 1
	}
	if v < 0 {
		v = 0
	} else if v > 1 {
		v = 1
	}
	return uint16(math.Round(u * 65535)), uint16(math.Round(v * 65535)), inside
}

// NSEventFlagsToDeskMods 将 AppKit NSEventModifierFlags / CGEventFlags 转为 HID 8bit 左右修饰键掩码。
func NSEventFlagsToDeskMods(flags uint64) byte {
	var m byte
	const (
		nsShift   = 1 << 17
		nsControl = 1 << 18
		nsOption  = 1 << 19
		nsCommand = 1 << 20

		devLCtrl  = 0x0001
		devLShift = 0x0002
		devRShift = 0x0004
		devLCmd   = 0x0008
		devRCmd   = 0x0010
		devLAlt   = 0x0020
		devRAlt   = 0x0040
		devRCtrl  = 0x2000
	)
	if flags&nsControl != 0 {
		if flags&devRCtrl != 0 {
			m |= desk.ModRCtrl
		}
		if flags&devLCtrl != 0 || flags&devRCtrl == 0 {
			m |= desk.ModLCtrl
		}
	}
	if flags&nsShift != 0 {
		if flags&devRShift != 0 {
			m |= desk.ModRShift
		}
		if flags&devLShift != 0 || flags&devRShift == 0 {
			m |= desk.ModLShift
		}
	}
	if flags&nsOption != 0 {
		if flags&devRAlt != 0 {
			m |= desk.ModRAlt
		}
		if flags&devLAlt != 0 || flags&devRAlt == 0 {
			m |= desk.ModLAlt
		}
	}
	if flags&nsCommand != 0 {
		if flags&devRCmd != 0 {
			m |= desk.ModRGUI
		}
		if flags&devLCmd != 0 || flags&devRCmd == 0 {
			m |= desk.ModLGUI
		}
	}
	return m
}

// MacKeyCodeToHID 将 macOS Carbon/AppKit 虚拟键码映射为 USB HID Keyboard Page (0x07) 用法码。
func MacKeyCodeToHID(vk uint16) (uint16, bool) {
	h, ok := macVKToHID[vk]
	return h, ok
}

var macVKToHID = map[uint16]uint16{
	0x00: 0x04, // A
	0x0B: 0x05, // B
	0x08: 0x06, // C
	0x02: 0x07, // D
	0x0E: 0x08, // E
	0x03: 0x09, // F
	0x05: 0x0A, // G
	0x04: 0x0B, // H
	0x22: 0x0C, // I
	0x26: 0x0D, // J
	0x28: 0x0E, // K
	0x25: 0x0F, // L
	0x2E: 0x10, // M
	0x2D: 0x11, // N
	0x1F: 0x12, // O
	0x23: 0x13, // P
	0x0C: 0x14, // Q
	0x0F: 0x15, // R
	0x01: 0x16, // S
	0x11: 0x17, // T
	0x20: 0x18, // U
	0x09: 0x19, // V
	0x0D: 0x1A, // W
	0x07: 0x1B, // X
	0x10: 0x1C, // Y
	0x06: 0x1D, // Z

	0x12: 0x1E, // 1
	0x13: 0x1F, // 2
	0x14: 0x20, // 3
	0x15: 0x21, // 4
	0x17: 0x22, // 5
	0x16: 0x23, // 6
	0x1A: 0x24, // 7
	0x1C: 0x25, // 8
	0x19: 0x26, // 9
	0x1D: 0x27, // 0

	0x24: 0x28, // Return
	0x35: 0x29, // Escape
	0x33: 0x2A, // Backspace (Delete)
	0x30: 0x2B, // Tab
	0x31: 0x2C, // Space
	0x1B: 0x2D, // -
	0x18: 0x2E, // =
	0x21: 0x2F, // [
	0x1E: 0x30, // ]
	0x2A: 0x31, // \
	0x29: 0x33, // ;
	0x27: 0x34, // '
	0x32: 0x35, // `
	0x2B: 0x36, // ,
	0x2F: 0x37, // .
	0x2C: 0x38, // /
	0x39: 0x39, // CapsLock

	0x7A: 0x3A, // F1
	0x78: 0x3B, // F2
	0x63: 0x3C, // F3
	0x76: 0x3D, // F4
	0x60: 0x3E, // F5
	0x61: 0x3F, // F6
	0x62: 0x40, // F7
	0x64: 0x41, // F8
	0x65: 0x42, // F9
	0x6D: 0x43, // F10
	0x67: 0x44, // F11
	0x6F: 0x45, // F12

	0x73: 0x4A, // Home
	0x74: 0x4B, // PageUp
	0x75: 0x4C, // ForwardDelete
	0x77: 0x4D, // End
	0x79: 0x4E, // PageDown
	0x7C: 0x4F, // RightArrow
	0x7B: 0x50, // LeftArrow
	0x7D: 0x51, // DownArrow
	0x7E: 0x52, // UpArrow

	// 修饰键
	0x3B: 0xE0, // Left Control
	0x38: 0xE1, // Left Shift
	0x3A: 0xE2, // Left Option/Alt
	0x37: 0xE3, // Left Command/GUI
	0x3E: 0xE4, // Right Control
	0x3C: 0xE5, // Right Shift
	0x3D: 0xE6, // Right Option/Alt
	0x36: 0xE7, // Right Command/GUI

	// 小键盘
	0x47: 0x53, // Keypad Clear / NumLock
	0x4B: 0x54, // Keypad /
	0x43: 0x55, // Keypad *
	0x4E: 0x56, // Keypad -
	0x45: 0x57, // Keypad +
	0x4C: 0x58, // Keypad Enter
	0x53: 0x59, // Keypad 1
	0x54: 0x5A, // Keypad 2
	0x55: 0x5B, // Keypad 3
	0x56: 0x5C, // Keypad 4
	0x57: 0x5D, // Keypad 5
	0x58: 0x5E, // Keypad 6
	0x59: 0x5F, // Keypad 7
	0x5B: 0x60, // Keypad 8
	0x5C: 0x61, // Keypad 9
	0x52: 0x62, // Keypad 0
	0x41: 0x63, // Keypad .
	0x51: 0x67, // Keypad =
	0x0A: 0x64, // ISO Section
}
