//go:build darwin

package app

import (
	"sync"

	"github.com/ebitengine/purego"
)

var (
	lockScreenOnce sync.Once
	lockScreenFn   func() int32

	sessionLockOnce      sync.Once
	sessionDictFn        func() uintptr
	cfDictGetValueFn     func(uintptr, uintptr) uintptr
	cfStrCreateFn        func(uintptr, *byte, uint32) uintptr
	cfReleaseFn          func(uintptr)
	cfGetTypeIDFn        func(uintptr) uintptr
	cfBooleanGetTypeIDFn func() uintptr
	cfBooleanGetValueFn  func(uintptr) bool
)

// lockSystemScreen 调用 macOS login.framework 的 SACLockScreenImmediate 立即锁回系统锁屏。
// 先通过 Dlsym 探测私有符号避免缺失时 panic，并校验返回值 == 0 供上层 Fail-Closed 兜底。
func lockSystemScreen() bool {
	lockScreenOnce.Do(func() {
		h, err := purego.Dlopen("/System/Library/PrivateFrameworks/login.framework/Versions/A/login", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if err != nil {
			return
		}
		sym, err := purego.Dlsym(h, "SACLockScreenImmediate")
		if err != nil {
			return
		}
		purego.RegisterFunc(&lockScreenFn, sym)
	})
	if lockScreenFn == nil {
		return false
	}
	return lockScreenFn() == 0
}

// isSystemScreenLocked 通过 CGSessionCopyCurrentDictionary 当场查询 macOS 当前是否处于系统锁屏，
// 用于 Posse.app 在系统已锁屏状态下冷启动时同步初始 systemLocked。
func isSystemScreenLocked() bool {
	sessionLockOnce.Do(func() {
		cg, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if err != nil {
			return
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if err != nil {
			return
		}
		symDict, err1 := purego.Dlsym(cg, "CGSessionCopyCurrentDictionary")
		symGet, err2 := purego.Dlsym(cf, "CFDictionaryGetValue")
		symStr, err3 := purego.Dlsym(cf, "CFStringCreateWithCString")
		symRel, err4 := purego.Dlsym(cf, "CFRelease")
		symType, err5 := purego.Dlsym(cf, "CFGetTypeID")
		symBoolType, err6 := purego.Dlsym(cf, "CFBooleanGetTypeID")
		symBoolVal, err7 := purego.Dlsym(cf, "CFBooleanGetValue")
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil || err7 != nil {
			return
		}
		purego.RegisterFunc(&sessionDictFn, symDict)
		purego.RegisterFunc(&cfDictGetValueFn, symGet)
		purego.RegisterFunc(&cfStrCreateFn, symStr)
		purego.RegisterFunc(&cfReleaseFn, symRel)
		purego.RegisterFunc(&cfGetTypeIDFn, symType)
		purego.RegisterFunc(&cfBooleanGetTypeIDFn, symBoolType)
		purego.RegisterFunc(&cfBooleanGetValueFn, symBoolVal)
	})
	if sessionDictFn == nil || cfDictGetValueFn == nil || cfStrCreateFn == nil || cfReleaseFn == nil ||
		cfGetTypeIDFn == nil || cfBooleanGetTypeIDFn == nil || cfBooleanGetValueFn == nil {
		return false
	}
	dict := sessionDictFn()
	if dict == 0 {
		return false
	}
	defer cfReleaseFn(dict)
	// kCFStringEncodingUTF8 = 0x08000100
	keyBytes := append([]byte("CGSSessionScreenIsLocked"), 0)
	key := cfStrCreateFn(0, &keyBytes[0], 0x08000100)
	if key == 0 {
		return false
	}
	defer cfReleaseFn(key)
	val := cfDictGetValueFn(dict, key)
	if val == 0 || cfGetTypeIDFn(val) != cfBooleanGetTypeIDFn() {
		return false
	}
	return cfBooleanGetValueFn(val)
}
