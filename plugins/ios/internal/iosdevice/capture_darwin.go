//go:build darwin

package iosdevice

import (
	"context"
	"errors"
	"fmt"
	"image"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"posse/internal/devicemedia"
	"posse/internal/plugin"
)

const (
	cvPixFmtBGRA      = 0x42475241 // kCVPixelFormatType_32BGRA
	cvPixFmtNV12Full  = 0x34323066 // kCVPixelFormatType_420YpCbCr8BiPlanarFullRange ('420f')
	cvPixFmtNV12Video = 0x34323076 // kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange ('420v')
)

type cmioPropertyAddress struct {
	Selector uint32
	Scope    uint32
	Element  uint32
}

type vImagePlane struct {
	data         *byte
	h, w, stride int
}

type avCaptureAPI struct {
	av   uintptr
	cv   uintptr
	cm   uintptr
	cmio uintptr

	lookup  func(uintptr, string) *objc.ID
	push    func() unsafe.Pointer
	pop     func(unsafe.Pointer)
	release func(uintptr)
	cfEqual func(objc.ID, objc.ID) bool

	cmioSetProp func(uint32, *cmioPropertyAddress, uint32, unsafe.Pointer, uint32, unsafe.Pointer) int32
	primeDAL    func()

	dispatchQueueCreate func(string, uintptr) uintptr
	dispatchSyncF       func(uintptr, unsafe.Pointer, uintptr)
	dispatchRelease     func(uintptr)

	sbGetImageBuf func(uintptr) uintptr
	sbGetDataBuf  func(uintptr) uintptr
	bbGetDataLen  func(uintptr) int
	bbCopyBytes   func(uintptr, int, int, *byte) int32

	pbLock           func(uintptr, uint64) int32
	pbUnlock         func(uintptr, uint64) int32
	pbWidth          func(uintptr) int
	pbHeight         func(uintptr) int
	pbStride         func(uintptr) int
	pbAddress        func(uintptr) *byte
	pbPixelFormat    func(uintptr) uint32
	pbPlaneCount     func(uintptr) int
	pbWidthOfPlane   func(uintptr, int) int
	pbHeightOfPlane  func(uintptr, int) int
	pbStrideOfPlane  func(uintptr, int) int
	pbAddressOfPlane func(uintptr, int) *byte
	bufGetAttachment func(uintptr, objc.ID, uintptr) objc.ID

	ycbcrMatrixKey  objc.ID
	ycbcrMatrix601  objc.ID
	ycbcrMatrix709  objc.ID
	ycbcrMatrix2020 objc.ID

	permute func(*vImagePlane, *vImagePlane, *[4]byte, uint32) int
	scale   func(*vImagePlane, *vImagePlane, unsafe.Pointer, uint32) int

	delegateCls objc.Class
	noopDrainCB uintptr

	cmioMu      sync.Mutex
	cmioEnabled bool
}

var (
	avAPIOnce sync.Once
	avAPIInst *avCaptureAPI
	avAPIErr  error

	activeCaptures sync.Map // map[objc.ID]*CaptureSession
)

func loadAVCaptureAPI() (*avCaptureAPI, error) {
	avAPIOnce.Do(func() {
		libs := map[string]uintptr{}
		for _, name := range []string{"AVFoundation", "CoreFoundation", "CoreMedia", "CoreMediaIO", "CoreVideo", "Accelerate"} {
			l, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_LAZY|purego.RTLD_LOCAL)
			if err != nil {
				avAPIErr = fmt.Errorf("dlopen %s: %w", name, err)
				return
			}
			libs[name] = l
		}
		a := &avCaptureAPI{
			av:   libs["AVFoundation"],
			cv:   libs["CoreVideo"],
			cm:   libs["CoreMedia"],
			cmio: libs["CoreMediaIO"],
		}
		purego.RegisterLibFunc(&a.lookup, purego.RTLD_DEFAULT, "dlsym")
		purego.RegisterLibFunc(&a.push, purego.RTLD_DEFAULT, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&a.pop, purego.RTLD_DEFAULT, "objc_autoreleasePoolPop")
		purego.RegisterLibFunc(&a.release, libs["CoreFoundation"], "CFRelease")
		purego.RegisterLibFunc(&a.cfEqual, libs["CoreFoundation"], "CFEqual")
		purego.RegisterLibFunc(&a.cmioSetProp, libs["CoreMediaIO"], "CMIOObjectSetPropertyData")
		purego.RegisterLibFunc(&a.dispatchQueueCreate, purego.RTLD_DEFAULT, "dispatch_queue_create")
		purego.RegisterLibFunc(&a.dispatchSyncF, purego.RTLD_DEFAULT, "dispatch_sync_f")
		purego.RegisterLibFunc(&a.dispatchRelease, purego.RTLD_DEFAULT, "dispatch_release")

		purego.RegisterLibFunc(&a.sbGetImageBuf, libs["CoreMedia"], "CMSampleBufferGetImageBuffer")
		purego.RegisterLibFunc(&a.sbGetDataBuf, libs["CoreMedia"], "CMSampleBufferGetDataBuffer")
		purego.RegisterLibFunc(&a.bbGetDataLen, libs["CoreMedia"], "CMBlockBufferGetDataLength")
		purego.RegisterLibFunc(&a.bbCopyBytes, libs["CoreMedia"], "CMBlockBufferCopyDataBytes")

		purego.RegisterLibFunc(&a.pbLock, libs["CoreVideo"], "CVPixelBufferLockBaseAddress")
		purego.RegisterLibFunc(&a.pbUnlock, libs["CoreVideo"], "CVPixelBufferUnlockBaseAddress")
		purego.RegisterLibFunc(&a.pbWidth, libs["CoreVideo"], "CVPixelBufferGetWidth")
		purego.RegisterLibFunc(&a.pbHeight, libs["CoreVideo"], "CVPixelBufferGetHeight")
		purego.RegisterLibFunc(&a.pbStride, libs["CoreVideo"], "CVPixelBufferGetBytesPerRow")
		purego.RegisterLibFunc(&a.pbAddress, libs["CoreVideo"], "CVPixelBufferGetBaseAddress")
		purego.RegisterLibFunc(&a.pbPixelFormat, libs["CoreVideo"], "CVPixelBufferGetPixelFormatType")
		purego.RegisterLibFunc(&a.pbPlaneCount, libs["CoreVideo"], "CVPixelBufferGetPlaneCount")
		purego.RegisterLibFunc(&a.pbWidthOfPlane, libs["CoreVideo"], "CVPixelBufferGetWidthOfPlane")
		purego.RegisterLibFunc(&a.pbHeightOfPlane, libs["CoreVideo"], "CVPixelBufferGetHeightOfPlane")
		purego.RegisterLibFunc(&a.pbStrideOfPlane, libs["CoreVideo"], "CVPixelBufferGetBytesPerRowOfPlane")
		purego.RegisterLibFunc(&a.pbAddressOfPlane, libs["CoreVideo"], "CVPixelBufferGetBaseAddressOfPlane")
		purego.RegisterLibFunc(&a.bufGetAttachment, libs["CoreVideo"], "CVBufferGetAttachment")
		a.ycbcrMatrixKey, _ = a.symID(libs["CoreVideo"], "kCVImageBufferYCbCrMatrixKey")
		a.ycbcrMatrix601, _ = a.symID(libs["CoreVideo"], "kCVImageBufferYCbCrMatrix_ITU_R_601_4")
		a.ycbcrMatrix709, _ = a.symID(libs["CoreVideo"], "kCVImageBufferYCbCrMatrix_ITU_R_709_2")
		a.ycbcrMatrix2020, _ = a.symID(libs["CoreVideo"], "kCVImageBufferYCbCrMatrix_ITU_R_2020")
		purego.RegisterLibFunc(&a.permute, libs["Accelerate"], "vImagePermuteChannels_ARGB8888")
		purego.RegisterLibFunc(&a.scale, libs["Accelerate"], "vImageScale_ARGB8888")

		a.noopDrainCB = purego.NewCallback(func(_ unsafe.Pointer) {})

		// 全局仅注册一次 ObjC Delegate 类，每个会话独立 alloc/init 实例并存入 activeCaptures。
		cls, err := objc.RegisterClass(
			"PosseIOSAVDelegate",
			objc.GetClass("NSObject"),
			nil,
			nil,
			[]objc.MethodDef{
				{
					Cmd: objc.RegisterName("captureOutput:didOutputSampleBuffer:fromConnection:"),
					Fn: func(self objc.ID, _cmd objc.SEL, output objc.ID, sampleBuf uintptr, _conn objc.ID) {
						val, ok := activeCaptures.Load(self)
						if !ok {
							return
						}
						cs := val.(*CaptureSession)
						cs.handleSampleBuffer(output, sampleBuf)
					},
				},
			},
		)
		if err != nil {
			avAPIErr = fmt.Errorf("register PosseIOSAVDelegate: %w", err)
			return
		}
		a.delegateCls = cls
		a.primeDAL = func() {
			a.withPool(func() {
				_ = objcClass("AVCaptureDevice").Send(objc.RegisterName("devicesWithMediaType:"), nsStr("muxx"))
			})
		}
		avAPIInst = a
	})
	return avAPIInst, avAPIErr
}

// ensureScreenCaptureEnabled 先完成 AVCaptureDALDevice 进程级设备列表初始化与 CMIO 变更监听注册，
// 再开启 kCMIOHardwarePropertyAllowScreenCaptureDevices，避免 iOSScreenCaptureAssistant
// 冷启动发布设备与 +[AVCaptureDALDevice _ensureDeviceList] 并发竞态导致永久漏注册；
// 每次失败后允许重试，避免 CoreMediaIO 瞬态错误永久锁死进程内所有后续投屏。
func (a *avCaptureAPI) ensureScreenCaptureEnabled() error {
	a.cmioMu.Lock()
	defer a.cmioMu.Unlock()
	if a.cmioEnabled {
		return nil
	}
	if a.primeDAL != nil {
		a.primeDAL()
	}
	// CMIOHardware.h 定义 kCMIOHardwarePropertyAllowScreenCaptureDevices = 'yes ' (0x79657320)。
	addr := cmioPropertyAddress{
		Selector: 0x79657320,
		Scope:    0x676C6F62, // 'glob' kCMIOObjectPropertyScopeGlobal
		Element:  0,
	}
	allow := uint32(1)
	if st := a.cmioSetProp(1, &addr, 0, nil, 4, unsafe.Pointer(&allow)); st != 0 {
		return fmt.Errorf("enable CoreMediaIO iOS screen capture failed: OSStatus %d", st)
	}
	a.cmioEnabled = true
	return nil
}

// withPool 在锁定当前 OS 线程的前提下包裹单轮同步 ObjC 调用，避免 goroutine 跨线程迁移触发 libobjc AutoreleasePoolPage SIGABRT。
func (a *avCaptureAPI) withPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := a.push()
	defer a.pop(pool)
	fn()
}

func objcClass(name string) objc.ID { return objc.ID(objc.GetClass(name)) }
func nsStr(s string) objc.ID {
	return objcClass("NSString").Send(objc.RegisterName("stringWithUTF8String:"), s)
}
func nsInt(v int) objc.ID {
	return objcClass("NSNumber").Send(objc.RegisterName("numberWithInt:"), int32(v))
}
func nsBool(v bool) objc.ID {
	return objcClass("NSNumber").Send(objc.RegisterName("numberWithBool:"), v)
}
func goNSString(id objc.ID) string {
	if id == 0 {
		return ""
	}
	ptr := objc.Send[*byte](id, objc.RegisterName("UTF8String"))
	if ptr == nil {
		return ""
	}
	var b []byte
	for p := ptr; *p != 0; p = (*byte)(unsafe.Add(unsafe.Pointer(p), 1)) {
		b = append(b, *p)
	}
	return string(b)
}

func (a *avCaptureAPI) symID(lib uintptr, name string) (objc.ID, error) {
	p := a.lookup(lib, name)
	if p == nil || *p == 0 {
		return 0, fmt.Errorf("symbol %s unavailable", name)
	}
	return *p, nil
}

// CaptureSession 持有正在运行的 USB iPhone CoreMediaIO 60fps 画面采集会话，
// 并按需热插拔 48kHz 音频输出（仅在开启声音或带声录屏时挂载，避免常亮 macOS 麦克风指示灯）。
type CaptureSession struct {
	api          *avCaptureAPI
	udid         string
	maxLongSide  int
	onFrame      func(img *image.RGBA, ptsUs int64)
	onNV12Frame  func(w, h int, matrix plugin.YUVMatrix, fullRange bool, yPlane []byte, yStride int, uvPlane []byte, uvStride int, ptsUs int64)
	audioAllowed bool

	// sessionMu 串行化 AVCaptureSession 的音频热插拔与 Close 停流；锁序固定为 sessionMu -> audioMu。
	sessionMu   sync.Mutex
	session     objc.ID
	input       objc.ID
	videoOutput objc.ID
	audioOutput atomic.Uintptr
	delegate    objc.ID
	videoQueue  uintptr
	audioQueue  uintptr

	// 仅在串行 videoQueue 回调线程上访问，避免缩放场景下每帧重复分配整帧 RGBA 缓冲。
	permuteBuf []byte

	audioMu     sync.Mutex
	audioReader *captureAudioReader

	// 单测注入钩子，生产环境为 nil。
	audioAccessFn func(context.Context) error
	audioAttachFn func() error
	audioDetachFn func()

	closed    atomic.Bool
	closeOnce sync.Once
}

// HasAudio 返回当前采集会话是否允许按需启用音频输出。
func (c *CaptureSession) HasAudio() bool {
	return c != nil && c.audioAllowed && !c.closed.Load()
}

// OpenCapture 打开目标 USB iPhone 的 CoreMediaIO 实时画面与音频流（免签名 L1 通道）。
func OpenCapture(ctx context.Context, opts CaptureOptions) (*CaptureSession, error) {
	a, err := loadAVCaptureAPI()
	if err != nil {
		return nil, err
	}
	// 1. 仅对 .video（不可传 .muxed）查询/申请相机权限；TCC 弹窗由系统展示给用户，绝不绕过。
	// 音频输出与麦克风权限延迟到 OpenAudioReader 按需触发，避免仅投屏看画面时亮起 macOS 麦克风橙色指示灯。
	if err := ensureVideoPermission(ctx, a); err != nil {
		return nil, err
	}

	// 2. 在权限通过后先预热 AVCaptureDALDevice 监听、再开启 CoreMediaIO iOS 屏幕采集开关，
	// 避免冷启动 iOSScreenCaptureAssistant 发布设备与 _ensureDeviceList 并发竞态。
	if err := a.ensureScreenCaptureEnabled(); err != nil {
		return nil, err
	}

	// 3. 轮询等待 CoreMediaIO DAL（由主线程 M0 CFRunLoop 驱动）注册 USB iOS 屏幕采集设备。
	// 返回的 dev 已由 discoverIOSMuxedDevice 显式 retain，须由后续装配段释放。
	dev, err := discoverIOSMuxedDevice(ctx, a, opts.UDID, opts.DeviceName)
	if err != nil {
		return nil, err
	}

	var cs *CaptureSession
	var setupErr error
	a.withPool(func() {
		defer dev.Send(objc.RegisterName("release"))

		var nsErr objc.ID
		input := objcClass("AVCaptureDeviceInput").Send(objc.RegisterName("deviceInputWithDevice:error:"), dev, &nsErr)
		if input == 0 {
			setupErr = errors.New("could not open USB iPhone capture input")
			return
		}
		input.Send(objc.RegisterName("retain"))

		session := objcClass("AVCaptureSession").Send(objc.RegisterName("alloc")).Send(objc.RegisterName("init"))
		if session == 0 {
			input.Send(objc.RegisterName("release"))
			setupErr = errors.New("could not initialize AVCaptureSession")
			return
		}

		ok := false
		var videoOut, delegate objc.ID
		var videoQueue uintptr
		defer func() {
			if !ok {
				if delegate != 0 {
					activeCaptures.Delete(delegate)
					delegate.Send(objc.RegisterName("release"))
				}
				if videoOut != 0 {
					videoOut.Send(objc.RegisterName("release"))
				}
				if videoQueue != 0 {
					a.dispatchRelease(videoQueue)
				}
				session.Send(objc.RegisterName("release"))
				input.Send(objc.RegisterName("release"))
			}
		}()

		session.Send(objc.RegisterName("beginConfiguration"))
		if !objc.Send[bool](session, objc.RegisterName("canAddInput:"), input) {
			session.Send(objc.RegisterName("commitConfiguration"))
			setupErr = errors.New("cannot attach USB iPhone capture input to session")
			return
		}
		session.Send(objc.RegisterName("addInput:"), input)

		// 显式配置 32BGRA 视频输出，确保像素布局与 BGRA->RGBA 快速通道严格一致。
		videoOut = objcClass("AVCaptureVideoDataOutput").Send(objc.RegisterName("alloc")).Send(objc.RegisterName("init"))
		if videoOut == 0 {
			session.Send(objc.RegisterName("commitConfiguration"))
			setupErr = errors.New("could not create AVCaptureVideoDataOutput")
			return
		}
		pixKey, kerr := a.symID(a.cv, "kCVPixelBufferPixelFormatTypeKey")
		if kerr != nil {
			session.Send(objc.RegisterName("commitConfiguration"))
			setupErr = kerr
			return
		}
		// 调用方启用原生 NV12 时优先请求 420f/420v，免去 AVFoundation 转 BGRA 与 CPU 重排缩放；否则使用 32BGRA。
		wantPixFmt := cvPixFmtBGRA
		if opts.OnNV12Frame != nil {
			wantPixFmt = pickCaptureNV12Format(videoOut)
		}
		vSettings := objcClass("NSMutableDictionary").Send(objc.RegisterName("dictionary"))
		vSettings.Send(objc.RegisterName("setObject:forKey:"), nsInt(wantPixFmt), pixKey)
		videoOut.Send(objc.RegisterName("setVideoSettings:"), vSettings)
		videoOut.Send(objc.RegisterName("setAlwaysDiscardsLateVideoFrames:"), true)
		if !objc.Send[bool](session, objc.RegisterName("canAddOutput:"), videoOut) {
			session.Send(objc.RegisterName("commitConfiguration"))
			setupErr = errors.New("cannot attach video output to capture session")
			return
		}
		session.Send(objc.RegisterName("addOutput:"), videoOut)

		videoQueue = a.dispatchQueueCreate("app.posse.ios.capture.video", 0)
		if videoQueue == 0 {
			session.Send(objc.RegisterName("commitConfiguration"))
			setupErr = errors.New("could not create video capture dispatch queue")
			return
		}
		delegate = objc.ID(a.delegateCls).Send(objc.RegisterName("alloc")).Send(objc.RegisterName("init"))
		if delegate == 0 {
			session.Send(objc.RegisterName("commitConfiguration"))
			setupErr = errors.New("could not create capture delegate")
			return
		}

		cs = &CaptureSession{
			api:          a,
			udid:         opts.UDID,
			maxLongSide:  opts.MaxLongSide,
			onFrame:      opts.OnFrame,
			onNV12Frame:  opts.OnNV12Frame,
			audioAllowed: !opts.DisableAudio,
			session:      session,
			input:        input,
			videoOutput:  videoOut,
			delegate:     delegate,
			videoQueue:   videoQueue,
		}
		activeCaptures.Store(delegate, cs)
		videoOut.Send(objc.RegisterName("setSampleBufferDelegate:queue:"), delegate, videoQueue)
		session.Send(objc.RegisterName("commitConfiguration"))
		session.Send(objc.RegisterName("startRunning"))
		ok = true
	})
	if setupErr != nil {
		return nil, setupErr
	}
	return cs, nil
}

func (c *CaptureSession) ensureAudioAccess(ctx context.Context) error {
	if c.audioAccessFn != nil {
		return c.audioAccessFn(ctx)
	}
	if c.api == nil {
		return errors.New("USB iPhone audio capture is unavailable")
	}
	status, granted, err := requestAVPermission(ctx, c.api, "soun", 30*time.Second)
	if err != nil {
		if errors.Is(err, errPermissionTimeout) {
			return errors.New("timed out waiting for microphone permission approval")
		}
		return err
	}
	if status == 1 || status == 2 || (status == 0 && !granted) {
		return errors.New("USB iPhone audio capture is unavailable; grant Microphone access to PossePluginIOS.app in System Settings")
	}
	return nil
}

func (c *CaptureSession) attachAudioLocked() error {
	if c.audioAttachFn != nil {
		return c.audioAttachFn()
	}
	if c.audioOutput.Load() != 0 {
		return nil
	}
	if c.api == nil || c.session == 0 || c.delegate == 0 {
		return errors.New("USB iPhone capture session is not ready")
	}
	var attachErr error
	c.api.withPool(func() {
		audioOut := objcClass("AVCaptureAudioDataOutput").Send(objc.RegisterName("alloc")).Send(objc.RegisterName("init"))
		if audioOut == 0 {
			attachErr = errors.New("could not create AVCaptureAudioDataOutput")
			return
		}
		aSettings, serr := buildAudioOutputSettings(c.api)
		if serr != nil {
			audioOut.Send(objc.RegisterName("release"))
			attachErr = serr
			return
		}
		audioOut.Send(objc.RegisterName("setAudioSettings:"), aSettings)

		audioQueue := c.api.dispatchQueueCreate("app.posse.ios.capture.audio", 0)
		if audioQueue == 0 {
			audioOut.Send(objc.RegisterName("release"))
			attachErr = errors.New("could not create audio capture dispatch queue")
			return
		}

		c.session.Send(objc.RegisterName("beginConfiguration"))
		if !objc.Send[bool](c.session, objc.RegisterName("canAddOutput:"), audioOut) {
			c.session.Send(objc.RegisterName("commitConfiguration"))
			c.api.dispatchRelease(audioQueue)
			audioOut.Send(objc.RegisterName("release"))
			attachErr = errors.New("cannot attach audio output to USB iPhone capture session")
			return
		}
		c.session.Send(objc.RegisterName("addOutput:"), audioOut)
		// 先发布 audioOutput 再挂 delegate，确保首帧音频到达 audioQueue 时就能匹配到输出对象。
		c.audioQueue = audioQueue
		c.audioOutput.Store(uintptr(audioOut))
		audioOut.Send(objc.RegisterName("setSampleBufferDelegate:queue:"), c.delegate, audioQueue)
		c.session.Send(objc.RegisterName("commitConfiguration"))
	})
	return attachErr
}

func (c *CaptureSession) detachAudioLocked() {
	if c.audioDetachFn != nil {
		c.audioDetachFn()
		return
	}
	audioOut := objc.ID(c.audioOutput.Swap(0))
	audioQueue := c.audioQueue
	c.audioQueue = 0
	if audioOut == 0 && audioQueue == 0 {
		return
	}
	if c.api == nil {
		return
	}
	c.api.withPool(func() {
		if audioOut != 0 {
			audioOut.Send(objc.RegisterName("setSampleBufferDelegate:queue:"), objc.ID(0), uintptr(0))
		}
		if audioQueue != 0 && c.api.noopDrainCB != 0 {
			c.api.dispatchSyncF(audioQueue, nil, c.api.noopDrainCB)
		}
		if audioOut != 0 && c.session != 0 {
			c.session.Send(objc.RegisterName("beginConfiguration"))
			c.session.Send(objc.RegisterName("removeOutput:"), audioOut)
			c.session.Send(objc.RegisterName("commitConfiguration"))
		}
		if audioOut != 0 {
			audioOut.Send(objc.RegisterName("release"))
		}
		if audioQueue != 0 {
			c.api.dispatchRelease(audioQueue)
		}
	})
}

var errPermissionTimeout = errors.New("timed out waiting for permission approval")

func requestAVPermission(ctx context.Context, a *avCaptureAPI, mediaType string, timeout time.Duration) (int, bool, error) {
	var status int
	a.withPool(func() {
		status = int(objcClass("AVCaptureDevice").Send(objc.RegisterName("authorizationStatusForMediaType:"), nsStr(mediaType)))
	})
	if status != 0 {
		return status, status == 3, nil
	}
	ch := make(chan bool, 1)
	block := objc.NewBlock(func(_ objc.Block, granted bool) {
		select {
		case ch <- granted:
		default:
		}
	})
	a.withPool(func() {
		objcClass("AVCaptureDevice").Send(objc.RegisterName("requestAccessForMediaType:completionHandler:"), nsStr(mediaType), uintptr(block))
	})
	select {
	case granted := <-ch:
		block.Release()
		return 0, granted, nil
	case <-ctx.Done():
		// 延后到系统完成回调后再释放 block，避免用户稍后点击授权弹窗时触发悬空回调。
		go func() {
			<-ch
			block.Release()
		}()
		return 0, false, ctx.Err()
	case <-time.After(timeout):
		go func() {
			<-ch
			block.Release()
		}()
		return 0, false, errPermissionTimeout
	}
}

func ensureVideoPermission(ctx context.Context, a *avCaptureAPI) error {
	status, granted, err := requestAVPermission(ctx, a, "vide", 60*time.Second)
	if err != nil {
		if errors.Is(err, errPermissionTimeout) {
			return errors.New("timed out waiting for camera permission approval")
		}
		return err
	}
	if status == 1 || status == 2 {
		return errors.New("camera permission denied; grant Camera access to PossePluginIOS.app in System Settings")
	}
	if status == 0 && !granted {
		return errors.New("camera permission is required to capture USB iPhone screen")
	}
	return nil
}

func discoverIOSMuxedDevice(ctx context.Context, a *avCaptureAPI, udid, deviceName string) (objc.ID, error) {
	var (
		usbCount   = -1
		extraNames []string
	)
	if muxList, merr := ListMuxUSBDevices(ctx); merr == nil {
		usbCount = len(muxList)
		if strings.TrimSpace(udid) != "" {
			for _, md := range muxList {
				if SameUDID(md.SerialNumber, udid) {
					if alt := queryLockdownUnauthDeviceName(ctx, md.DeviceID); alt != "" {
						extraNames = append(extraNames, alt)
					}
					break
				}
			}
		}
	}

	deadline := time.Now().Add(2500 * time.Millisecond)
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		var found objc.ID
		a.withPool(func() {
			arr := objcClass("AVCaptureDevice").Send(objc.RegisterName("devicesWithMediaType:"), nsStr("muxx"))
			if arr == 0 {
				return
			}
			cnt := objc.Send[int](arr, objc.RegisterName("count"))
			if cnt <= 0 {
				return
			}
			ids := make([]objc.ID, 0, cnt)
			cands := make([]muxedCandidate, 0, cnt)
			for i := range cnt {
				d := objc.Send[objc.ID](arr, objc.RegisterName("objectAtIndex:"), i)
				if d == 0 {
					continue
				}
				ids = append(ids, d)
				cands = append(cands, muxedCandidate{
					uniqueID: goNSString(d.Send(objc.RegisterName("uniqueID"))),
					name:     goNSString(d.Send(objc.RegisterName("localizedName"))),
					modelID:  goNSString(d.Send(objc.RegisterName("modelID"))),
				})
			}
			if idx, ok := selectIOSMuxedCandidateWithHint(cands, udid, deviceName, extraNames, usbCount); ok {
				// retain 后再离开当前 autorelease pool，由调用方负责 release。
				ids[idx].Send(objc.RegisterName("retain"))
				found = ids[idx]
			}
		})
		if found != 0 {
			return found, nil
		}
		if time.Now().After(deadline) {
			return 0, errors.New("USB iPhone screen capture device not found; unlock the iPhone and trust this Mac")
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(80 * time.Millisecond):
		}
	}
}

func buildAudioOutputSettings(a *avCaptureAPI) (objc.ID, error) {
	d := objcClass("NSMutableDictionary").Send(objc.RegisterName("dictionary"))
	entries := []struct {
		sym string
		val objc.ID
	}{
		{"AVFormatIDKey", nsInt(0x6c70636d)}, // 'lpcm'
		{"AVSampleRateKey", nsInt(48000)},
		{"AVNumberOfChannelsKey", nsInt(2)},
		{"AVLinearPCMBitDepthKey", nsInt(16)},
		{"AVLinearPCMIsFloatKey", nsBool(false)},
		{"AVLinearPCMIsBigEndianKey", nsBool(false)},
		{"AVLinearPCMIsNonInterleaved", nsBool(false)},
	}
	for _, e := range entries {
		k, err := a.symID(a.av, e.sym)
		if err != nil {
			return 0, err
		}
		d.Send(objc.RegisterName("setObject:forKey:"), e.val, k)
	}
	return d, nil
}

func (c *CaptureSession) handleSampleBuffer(output objc.ID, sampleBuf uintptr) {
	if c.closed.Load() || sampleBuf == 0 {
		return
	}
	pool := c.api.push()
	defer c.api.pop(pool)

	nowUs := time.Now().UnixMicro()
	switch output {
	case c.videoOutput:
		c.handleVideoSample(sampleBuf, nowUs)
	default:
		if audioOut := objc.ID(c.audioOutput.Load()); audioOut != 0 && output == audioOut {
			c.handleAudioSample(sampleBuf, nowUs)
		}
	}
}

func pickCaptureNV12Format(videoOut objc.ID) int {
	if videoOut == 0 {
		return cvPixFmtBGRA
	}
	arr := videoOut.Send(objc.RegisterName("availableVideoCVPixelFormatTypes"))
	if arr == 0 {
		return cvPixFmtNV12Full
	}
	cnt := objc.Send[int](arr, objc.RegisterName("count"))
	hasVideo := false
	for i := range cnt {
		num := objc.Send[objc.ID](arr, objc.RegisterName("objectAtIndex:"), i)
		if num == 0 {
			continue
		}
		fmtVal := objc.Send[uint32](num, objc.RegisterName("unsignedIntValue"))
		if fmtVal == cvPixFmtNV12Full {
			return cvPixFmtNV12Full
		}
		if fmtVal == cvPixFmtNV12Video {
			hasVideo = true
		}
	}
	if hasVideo {
		return cvPixFmtNV12Video
	}
	return cvPixFmtBGRA
}

func (a *avCaptureAPI) detectYUVMatrix(pb uintptr) plugin.YUVMatrix {
	if a == nil || a.bufGetAttachment == nil || a.ycbcrMatrixKey == 0 {
		return plugin.YUVMatrixBT709
	}
	att := a.bufGetAttachment(pb, a.ycbcrMatrixKey, 0)
	if att == 0 {
		return plugin.YUVMatrixBT709
	}
	match := func(target objc.ID) bool {
		if target == 0 {
			return false
		}
		return att == target || (a.cfEqual != nil && a.cfEqual(att, target))
	}
	switch {
	case match(a.ycbcrMatrix601):
		return plugin.YUVMatrixBT601
	case match(a.ycbcrMatrix2020):
		return plugin.YUVMatrixBT2020
	default:
		return plugin.YUVMatrixBT709
	}
}

func (c *CaptureSession) handleVideoSample(sampleBuf uintptr, ptsUs int64) {
	if c.onNV12Frame == nil && c.onFrame == nil {
		return
	}
	pb := c.api.sbGetImageBuf(sampleBuf)
	if pb == 0 {
		return
	}
	if rc := c.api.pbLock(pb, 1); rc != 0 { // kCVPixelBufferLock_ReadOnly = 1
		return
	}
	if c.onNV12Frame != nil && c.api.pbPlaneCount(pb) >= 2 {
		pixFmt := c.api.pbPixelFormat(pb)
		if pixFmt == cvPixFmtNV12Full || pixFmt == cvPixFmtNV12Video {
			w := c.api.pbWidthOfPlane(pb, 0)
			h := c.api.pbHeightOfPlane(pb, 0)
			yStride := c.api.pbStrideOfPlane(pb, 0)
			yBase := c.api.pbAddressOfPlane(pb, 0)
			uvH := c.api.pbHeightOfPlane(pb, 1)
			uvStride := c.api.pbStrideOfPlane(pb, 1)
			uvBase := c.api.pbAddressOfPlane(pb, 1)
			if w > 0 && h > 0 && yStride >= w && yBase != nil && uvH > 0 && uvStride >= 2*((w+1)/2) && uvBase != nil {
				matrix := c.api.detectYUVMatrix(pb)
				fullRange := pixFmt == cvPixFmtNV12Full
				ySlice := unsafe.Slice(yBase, yStride*h)
				uvSlice := unsafe.Slice(uvBase, uvStride*uvH)
				c.onNV12Frame(w, h, matrix, fullRange, ySlice, yStride, uvSlice, uvStride, ptsUs)
				_ = c.api.pbUnlock(pb, 1)
				return
			}
		}
	}
	if c.onFrame == nil {
		_ = c.api.pbUnlock(pb, 1)
		return
	}
	w := c.api.pbWidth(pb)
	h := c.api.pbHeight(pb)
	stride := c.api.pbStride(pb)
	base := c.api.pbAddress(pb)
	if w <= 0 || h <= 0 || base == nil {
		_ = c.api.pbUnlock(pb, 1)
		return
	}

	needScale := c.maxLongSide > 0 && max(w, h) > c.maxLongSide
	if !needScale {
		full := image.NewRGBA(image.Rect(0, 0, w, h))
		src := vImagePlane{data: base, h: h, w: w, stride: stride}
		dst := vImagePlane{data: &full.Pix[0], h: h, w: w, stride: full.Stride}
		rc := c.api.permute(&src, &dst, &[4]byte{2, 1, 0, 3}, 0)
		_ = c.api.pbUnlock(pb, 1)
		runtime.KeepAlive(full)
		if rc != 0 {
			return
		}
		c.onFrame(full, ptsUs)
		return
	}

	// 需要缩放时先直接在 BGRA 平面上缩放到目标尺寸，再对小图做通道重排（处理像素量减少 75%）。
	tw, th := scaleToLongSide(w, h, c.maxLongSide)
	scaledSize := tw * th * 4
	if cap(c.permuteBuf) < scaledSize {
		c.permuteBuf = make([]byte, scaledSize)
	}
	buf := c.permuteBuf[:scaledSize]
	src := vImagePlane{data: base, h: h, w: w, stride: stride}
	mid := vImagePlane{data: &buf[0], h: th, w: tw, stride: tw * 4}
	scaleRC := c.api.scale(&src, &mid, nil, 0)
	_ = c.api.pbUnlock(pb, 1)

	scaled := image.NewRGBA(image.Rect(0, 0, tw, th))
	if scaleRC == 0 {
		dst := vImagePlane{data: &scaled.Pix[0], h: th, w: tw, stride: scaled.Stride}
		rc := c.api.permute(&mid, &dst, &[4]byte{2, 1, 0, 3}, 0)
		runtime.KeepAlive(buf)
		runtime.KeepAlive(scaled)
		if rc != 0 {
			return
		}
	} else {
		runtime.KeepAlive(buf)
		return
	}
	c.onFrame(scaled, ptsUs)
}

func (c *CaptureSession) handleAudioSample(sampleBuf uintptr, ptsUs int64) {
	c.audioMu.Lock()
	reader := c.audioReader
	c.audioMu.Unlock()
	if reader == nil {
		return
	}
	bb := c.api.sbGetDataBuf(sampleBuf)
	if bb == 0 {
		return
	}
	n := c.api.bbGetDataLen(bb)
	if n <= 0 || n > 1<<20 {
		return
	}
	pcm := make([]byte, n)
	if rc := c.api.bbCopyBytes(bb, 0, n, &pcm[0]); rc != 0 {
		return
	}
	reader.push(devicemedia.AudioPacket{Data: pcm, PTS: ptsUs})
}

func scaleToLongSide(w, h, maxLong int) (int, int) {
	if maxLong <= 0 || max(w, h) <= maxLong {
		return w, h
	}
	if h >= w {
		nh := maxLong
		nw := max(2, w*maxLong/h)
		return nw &^ 1, nh &^ 1
	}
	nw := maxLong
	nh := max(2, h*maxLong/w)
	return nw &^ 1, nh &^ 1
}

// Close 按严格防 UAF 顺序停流：先摘 delegate -> dispatch_sync 排空音视频队列 -> stopRunning -> 删 map 键 -> release。
func (c *CaptureSession) Close() error {
	if c == nil {
		return nil
	}
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		c.audioMu.Lock()
		reader := c.audioReader
		c.audioReader = nil
		c.audioMu.Unlock()
		if reader != nil {
			_ = reader.Close()
		}

		c.sessionMu.Lock()
		defer c.sessionMu.Unlock()

		if c.audioDetachFn != nil && reader != nil {
			c.audioDetachFn()
		}
		if c.api == nil {
			return
		}
		audioOut := objc.ID(c.audioOutput.Swap(0))
		audioQueue := c.audioQueue
		c.audioQueue = 0

		c.api.withPool(func() {
			if c.videoOutput != 0 {
				c.videoOutput.Send(objc.RegisterName("setSampleBufferDelegate:queue:"), objc.ID(0), uintptr(0))
			}
			if audioOut != 0 {
				audioOut.Send(objc.RegisterName("setSampleBufferDelegate:queue:"), objc.ID(0), uintptr(0))
			}
			if c.videoQueue != 0 && c.api.noopDrainCB != 0 {
				c.api.dispatchSyncF(c.videoQueue, nil, c.api.noopDrainCB)
			}
			if audioQueue != 0 && c.api.noopDrainCB != 0 {
				c.api.dispatchSyncF(audioQueue, nil, c.api.noopDrainCB)
			}
			if c.session != 0 {
				c.session.Send(objc.RegisterName("stopRunning"))
			}
			if c.delegate != 0 {
				activeCaptures.Delete(c.delegate)
				c.delegate.Send(objc.RegisterName("release"))
				c.delegate = 0
			}
			if c.videoOutput != 0 {
				c.videoOutput.Send(objc.RegisterName("release"))
				c.videoOutput = 0
			}
			if audioOut != 0 {
				audioOut.Send(objc.RegisterName("release"))
			}
			if c.input != 0 {
				c.input.Send(objc.RegisterName("release"))
				c.input = 0
			}
			if c.session != 0 {
				c.session.Send(objc.RegisterName("release"))
				c.session = 0
			}
			if c.videoQueue != 0 {
				c.api.dispatchRelease(c.videoQueue)
				c.videoQueue = 0
			}
			if audioQueue != 0 {
				c.api.dispatchRelease(audioQueue)
			}
		})
	})
	return nil
}
