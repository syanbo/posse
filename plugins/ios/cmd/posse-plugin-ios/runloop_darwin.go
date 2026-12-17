//go:build darwin

package main

import (
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

func init() {
	// CoreMediaIO iOSScreenCapture.plugin 将 Mach/CFRunLoop 源注册在主线程 M0 与主队列上，
	// 必须在包初始化阶段锁定 M0 并在 main() 中常驻运行主 RunLoop。
	runtime.LockOSThread()
}

type mainRunLoopAPI struct {
	getMain         func() uintptr
	runInMode       func(uintptr, float64, bool) int32
	stop            func(uintptr)
	timerCreate     func(uintptr, float64, float64, uint64, int, uintptr, unsafe.Pointer) uintptr
	addTimer        func(uintptr, uintptr, uintptr)
	timerInvalidate func(uintptr)
	cfRelease       func(uintptr)
	defaultMode     uintptr
	commonModes     uintptr
	noopTimerCB     uintptr
}

var (
	mainRLOnce sync.Once
	mainRL     *mainRunLoopAPI
)

func loadMainRunLoopAPI() *mainRunLoopAPI {
	mainRLOnce.Do(func() {
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if err != nil {
			return
		}
		var dlsym func(uintptr, string) *uintptr
		purego.RegisterLibFunc(&dlsym, purego.RTLD_DEFAULT, "dlsym")
		api := &mainRunLoopAPI{}
		purego.RegisterLibFunc(&api.getMain, cf, "CFRunLoopGetMain")
		purego.RegisterLibFunc(&api.runInMode, cf, "CFRunLoopRunInMode")
		purego.RegisterLibFunc(&api.stop, cf, "CFRunLoopStop")
		purego.RegisterLibFunc(&api.timerCreate, cf, "CFRunLoopTimerCreate")
		purego.RegisterLibFunc(&api.addTimer, cf, "CFRunLoopAddTimer")
		purego.RegisterLibFunc(&api.timerInvalidate, cf, "CFRunLoopTimerInvalidate")
		purego.RegisterLibFunc(&api.cfRelease, cf, "CFRelease")
		if p := dlsym(cf, "kCFRunLoopDefaultMode"); p != nil && *p != 0 {
			api.defaultMode = *p
		}
		if p := dlsym(cf, "kCFRunLoopCommonModes"); p != nil && *p != 0 {
			api.commonModes = *p
		}
		api.noopTimerCB = purego.NewCallback(func(_ uintptr, _ unsafe.Pointer) {})
		mainRL = api
	})
	return mainRL
}

// runMainRunLoop 在主线程 M0 上常驻运行主 CFRunLoop（同时驱动 kCFRunLoopCommonModes 与主 GCD 队列），直到 stopCh 关闭。
func runMainRunLoop(stopCh <-chan struct{}) {
	api := loadMainRunLoopAPI()
	if api == nil || api.getMain == nil || api.runInMode == nil || api.defaultMode == 0 {
		<-stopCh
		return
	}
	rl := api.getMain()
	var keepAliveTimer uintptr
	if rl != 0 && api.commonModes != 0 && api.timerCreate != nil {
		// 挂载远未来保活定时器，避免主 RunLoop 初始无源时立即返回空转 CPU。
		keepAliveTimer = api.timerCreate(0, 1e10, 1e10, 0, 0, api.noopTimerCB, nil)
		if keepAliveTimer != 0 {
			api.addTimer(rl, keepAliveTimer, api.commonModes)
		}
	}
	defer func() {
		if keepAliveTimer != 0 {
			api.timerInvalidate(keepAliveTimer)
			api.cfRelease(keepAliveTimer)
		}
	}()
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		api.runInMode(api.defaultMode, 0.5, false)
	}
}

func stopMainRunLoop() {
	api := loadMainRunLoopAPI()
	if api == nil || api.getMain == nil || api.stop == nil {
		return
	}
	if rl := api.getMain(); rl != 0 {
		api.stop(rl)
	}
}
