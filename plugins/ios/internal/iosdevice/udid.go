package iosdevice

import "strings"

// NormalizeUDID 统一对齐 devicectl（带连字符）、CoreMediaIO（无连字符）与 usbmuxd 的设备 UDID。
func NormalizeUDID(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return strings.ToUpper(strings.ReplaceAll(s, "-", ""))
}

// SameUDID 忽略连字符和大小写比对两个设备 UDID。
func SameUDID(a, b string) bool {
	na, nb := NormalizeUDID(a), NormalizeUDID(b)
	return na != "" && na == nb
}
