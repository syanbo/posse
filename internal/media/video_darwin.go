//go:build darwin

package media

import (
	"errors"
	"image"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"structs"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// ErrUnsupportedVideo 表示文件不是受支持的视频或不包含可解码的视频轨。
var ErrUnsupportedVideo = errors.New("unsupported video format")

// VideoInfo 是视频探测得到的基础元数据。
type VideoInfo struct {
	Size     image.Point   // 应用旋转矩阵后的真实显示宽高
	Frame    image.Point   // 解码输出帧宽高（超限时等比缩小并对齐偶数且 >=2）
	Duration time.Duration // 总时长
	Format   string        // 容器格式名（如 "MP4"、"MOV"、"M4V"）
	HasAudio bool          // 是否包含音轨
}

// cmTime 对齐 CoreMedia 的 CMTime（24 字节，Flags 最低位表示有效）。
type cmTime struct {
	_         structs.HostLayout
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

const (
	cmTimeValid            = 1 << 0
	cmTimePositiveInfinity = 1 << 2
	cmTimeNegativeInfinity = 1 << 3
	cmTimeIndefinite       = 1 << 4

	cvPixelFormat32BGRA    = 0x42475241
	cvPixelBufferReadOnly  = 1
	avPlayerActionPause    = 1
	avPlayerItemStatusFail = 2
	avPlayerItemReady      = 1
)

var (
	cmTimeZero   = cmTime{Value: 0, Timescale: 1, Flags: cmTimeValid}
	cmTimePosInf = cmTime{Value: 0, Timescale: 1, Flags: cmTimeValid | cmTimePositiveInfinity}
)

func cmTimeFromDuration(d time.Duration) cmTime {
	if d <= 0 {
		return cmTimeZero
	}
	return cmTime{Value: d.Microseconds(), Timescale: 1_000_000, Flags: cmTimeValid}
}

func cmTimeToDuration(t cmTime) time.Duration {
	if t.Flags&cmTimeValid == 0 || t.Flags&(cmTimePositiveInfinity|cmTimeNegativeInfinity|cmTimeIndefinite) != 0 || t.Timescale <= 0 {
		return 0
	}
	sec := float64(t.Value) / float64(t.Timescale)
	if sec <= 0 || math.IsNaN(sec) || math.IsInf(sec, 0) {
		return 0
	}
	return time.Duration(math.Round(sec * float64(time.Second)))
}

var videoAPI struct {
	once sync.Once
	ok   bool

	// Objective-C 类
	clsNSURL       objc.ID
	clsNSString    objc.ID
	clsNSNumber    objc.ID
	clsNSDict      objc.ID
	clsAVURLAsset  objc.ID
	clsAVImgGen    objc.ID
	clsAVItem      objc.ID
	clsAVOutput    objc.ID
	clsAVPlayer    objc.ID
	clsAVVideoComp objc.ID

	// 常用 selector
	selAlloc              objc.SEL
	selRelease            objc.SEL
	selRetain             objc.SEL
	selFileURL            objc.SEL
	selStringUTF8         objc.SEL
	selNumberBool         objc.SEL
	selNumberUint32       objc.SEL
	selNumberInt          objc.SEL
	selDictObjKey         objc.SEL
	selDictObjsKeysCount  objc.SEL
	selURLAsset           objc.SEL
	selTracksWithType     objc.SEL
	selCount              objc.SEL
	selDuration           objc.SEL
	selImgGenWithAsset    objc.SEL
	selSetAppliesTrans    objc.SEL
	selSetTolBefore       objc.SEL
	selSetTolAfter        objc.SEL
	selCopyCGImage        objc.SEL
	selItemWithAsset      objc.SEL
	selVideoCompForAsset  objc.SEL
	selSetVideoComp       objc.SEL
	selInitWithPBAttrs    objc.SEL
	selAddOutput          objc.SEL
	selRemoveOutput       objc.SEL
	selPlayerWithItem     objc.SEL
	selSetActionAtEnd     objc.SEL
	selRespondsToSel      objc.SEL
	selPlayAtRate         objc.SEL
	selSetRate            objc.SEL
	selRate               objc.SEL
	selPause              objc.SEL
	selCancelPendingSeeks objc.SEL
	selSeekToTime         objc.SEL
	selSetMuted           objc.SEL
	selIsMuted            objc.SEL
	selStatus             objc.SEL
	selCurrentTime        objc.SEL
	selHasNewPB           objc.SEL
	selCopyPB             objc.SEL
	selReplaceItem        objc.SEL

	// objc_msgSend 分型绑定
	send0           func(objc.ID, objc.SEL) objc.ID
	sendVoid        func(objc.ID, objc.SEL)
	sendObj         func(objc.ID, objc.SEL, objc.ID) objc.ID
	sendVoidObj     func(objc.ID, objc.SEL, objc.ID)
	sendObj2        func(objc.ID, objc.SEL, objc.ID, objc.ID) objc.ID
	sendPtr         func(objc.ID, objc.SEL, unsafe.Pointer) objc.ID
	sendBoolRet     func(objc.ID, objc.SEL) bool
	sendIntRet      func(objc.ID, objc.SEL) int
	sendFloatRet    func(objc.ID, objc.SEL) float32
	sendBoolArg     func(objc.ID, objc.SEL, int) objc.ID
	sendVoidBool    func(objc.ID, objc.SEL, int)
	sendIntArg      func(objc.ID, objc.SEL, int) objc.ID
	sendUint32Arg   func(objc.ID, objc.SEL, uint32) objc.ID
	sendVoidInt     func(objc.ID, objc.SEL, int)
	sendVoidFloat   func(objc.ID, objc.SEL, float32)
	sendResponds    func(objc.ID, objc.SEL, objc.SEL) bool
	sendDictN       func(objc.ID, objc.SEL, unsafe.Pointer, unsafe.Pointer, int) objc.ID
	sendCMTimeRet   func(objc.ID, objc.SEL) cmTime
	sendVoidCMTime  func(objc.ID, objc.SEL, cmTime)
	sendCopyCGImage func(objc.ID, objc.SEL, cmTime, *cmTime, *objc.ID) uintptr
	sendSeek        func(objc.ID, objc.SEL, cmTime, cmTime, cmTime, uintptr)
	sendHasNewPB    func(objc.ID, objc.SEL, cmTime) bool
	sendCopyPB      func(objc.ID, objc.SEL, cmTime, *cmTime) uintptr

	// 常量符号
	keyPreferPrecise objc.ID
	keyPBFormat      objc.ID
	keyPBWidth       objc.ID
	keyPBHeight      objc.ID

	// C 接口
	poolPush       func() uintptr
	poolPop        func(uintptr)
	cfRelease      func(uintptr)
	cgImageWidth   func(uintptr) int
	cgImageHeight  func(uintptr) int
	cgImageRelease func(uintptr)
	cgBitmapCreate func(unsafe.Pointer, int, int, int, int, uintptr, uint32) uintptr
	cgSetBlend     func(uintptr, int32)
	cgSetQuality   func(uintptr, int32)
	cgDrawImage    func(uintptr, cgRect, uintptr)
	cgCtxRelease   func(uintptr)
	srgb           uintptr

	cvLock     func(uintptr, uint64) int32
	cvUnlock   func(uintptr, uint64) int32
	cvBaseAddr func(uintptr) unsafe.Pointer
	cvBPR      func(uintptr) int
	cvWidth    func(uintptr) int
	cvHeight   func(uintptr) int
}

func loadVideoAPI() bool {
	videoAPI.once.Do(func() {
		if unsafe.Sizeof(cmTime{}) != 24 {
			return
		}
		objcLib, err1 := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		cf, err2 := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		cg, err3 := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		cv, err4 := purego.Dlopen("/System/Library/Frameworks/CoreVideo.framework/CoreVideo", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		_, err5 := purego.Dlopen("/System/Library/Frameworks/CoreMedia.framework/CoreMedia", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		_, err6 := purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		av, err7 := purego.Dlopen("/System/Library/Frameworks/AVFoundation.framework/AVFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil || err6 != nil || err7 != nil {
			return
		}
		msg, err := purego.Dlsym(objcLib, "objc_msgSend")
		if err != nil {
			return
		}
		msgStret := msg
		if runtime.GOARCH == "amd64" {
			if s, err := purego.Dlsym(objcLib, "objc_msgSend_stret"); err == nil {
				msgStret = s
			} else {
				return
			}
		}

		v := &videoAPI
		word := func(lib uintptr, name string) uintptr {
			p, err := purego.Dlsym(lib, name)
			if err != nil {
				return 0
			}
			return **(**uintptr)(unsafe.Pointer(&p))
		}

		purego.RegisterLibFunc(&v.poolPush, objcLib, "objc_autoreleasePoolPush")
		purego.RegisterLibFunc(&v.poolPop, objcLib, "objc_autoreleasePoolPop")
		purego.RegisterLibFunc(&v.cfRelease, cf, "CFRelease")
		purego.RegisterLibFunc(&v.cgImageWidth, cg, "CGImageGetWidth")
		purego.RegisterLibFunc(&v.cgImageHeight, cg, "CGImageGetHeight")
		purego.RegisterLibFunc(&v.cgImageRelease, cg, "CGImageRelease")
		purego.RegisterLibFunc(&v.cgBitmapCreate, cg, "CGBitmapContextCreate")
		purego.RegisterLibFunc(&v.cgSetBlend, cg, "CGContextSetBlendMode")
		purego.RegisterLibFunc(&v.cgSetQuality, cg, "CGContextSetInterpolationQuality")
		purego.RegisterLibFunc(&v.cgDrawImage, cg, "CGContextDrawImage")
		purego.RegisterLibFunc(&v.cgCtxRelease, cg, "CGContextRelease")
		var createSpace func(uintptr) uintptr
		purego.RegisterLibFunc(&createSpace, cg, "CGColorSpaceCreateWithName")
		v.srgb = createSpace(word(cg, "kCGColorSpaceSRGB"))

		purego.RegisterLibFunc(&v.cvLock, cv, "CVPixelBufferLockBaseAddress")
		purego.RegisterLibFunc(&v.cvUnlock, cv, "CVPixelBufferUnlockBaseAddress")
		purego.RegisterLibFunc(&v.cvBaseAddr, cv, "CVPixelBufferGetBaseAddress")
		purego.RegisterLibFunc(&v.cvBPR, cv, "CVPixelBufferGetBytesPerRow")
		purego.RegisterLibFunc(&v.cvWidth, cv, "CVPixelBufferGetWidth")
		purego.RegisterLibFunc(&v.cvHeight, cv, "CVPixelBufferGetHeight")

		purego.RegisterFunc(&v.send0, msg)
		purego.RegisterFunc(&v.sendVoid, msg)
		purego.RegisterFunc(&v.sendObj, msg)
		purego.RegisterFunc(&v.sendVoidObj, msg)
		purego.RegisterFunc(&v.sendObj2, msg)
		purego.RegisterFunc(&v.sendPtr, msg)
		purego.RegisterFunc(&v.sendBoolRet, msg)
		purego.RegisterFunc(&v.sendIntRet, msg)
		purego.RegisterFunc(&v.sendFloatRet, msg)
		purego.RegisterFunc(&v.sendBoolArg, msg)
		purego.RegisterFunc(&v.sendVoidBool, msg)
		purego.RegisterFunc(&v.sendIntArg, msg)
		purego.RegisterFunc(&v.sendUint32Arg, msg)
		purego.RegisterFunc(&v.sendVoidInt, msg)
		purego.RegisterFunc(&v.sendVoidFloat, msg)
		purego.RegisterFunc(&v.sendResponds, msg)
		purego.RegisterFunc(&v.sendDictN, msg)
		purego.RegisterFunc(&v.sendCMTimeRet, msgStret)
		purego.RegisterFunc(&v.sendVoidCMTime, msg)
		purego.RegisterFunc(&v.sendCopyCGImage, msg)
		purego.RegisterFunc(&v.sendSeek, msg)
		purego.RegisterFunc(&v.sendHasNewPB, msg)
		purego.RegisterFunc(&v.sendCopyPB, msg)

		v.clsNSURL = objc.ID(objc.GetClass("NSURL"))
		v.clsNSString = objc.ID(objc.GetClass("NSString"))
		v.clsNSNumber = objc.ID(objc.GetClass("NSNumber"))
		v.clsNSDict = objc.ID(objc.GetClass("NSDictionary"))
		v.clsAVURLAsset = objc.ID(objc.GetClass("AVURLAsset"))
		v.clsAVImgGen = objc.ID(objc.GetClass("AVAssetImageGenerator"))
		v.clsAVItem = objc.ID(objc.GetClass("AVPlayerItem"))
		v.clsAVOutput = objc.ID(objc.GetClass("AVPlayerItemVideoOutput"))
		v.clsAVPlayer = objc.ID(objc.GetClass("AVPlayer"))
		v.clsAVVideoComp = objc.ID(objc.GetClass("AVVideoComposition"))

		v.selAlloc = objc.RegisterName("alloc")
		v.selRelease = objc.RegisterName("release")
		v.selRetain = objc.RegisterName("retain")
		v.selFileURL = objc.RegisterName("fileURLWithPath:")
		v.selStringUTF8 = objc.RegisterName("stringWithUTF8String:")
		v.selNumberBool = objc.RegisterName("numberWithBool:")
		v.selNumberUint32 = objc.RegisterName("numberWithUnsignedInt:")
		v.selNumberInt = objc.RegisterName("numberWithInt:")
		v.selDictObjKey = objc.RegisterName("dictionaryWithObject:forKey:")
		v.selDictObjsKeysCount = objc.RegisterName("dictionaryWithObjects:forKeys:count:")
		v.selURLAsset = objc.RegisterName("URLAssetWithURL:options:")
		v.selTracksWithType = objc.RegisterName("tracksWithMediaType:")
		v.selCount = objc.RegisterName("count")
		v.selDuration = objc.RegisterName("duration")
		v.selImgGenWithAsset = objc.RegisterName("assetImageGeneratorWithAsset:")
		v.selSetAppliesTrans = objc.RegisterName("setAppliesPreferredTrackTransform:")
		v.selSetTolBefore = objc.RegisterName("setRequestedTimeToleranceBefore:")
		v.selSetTolAfter = objc.RegisterName("setRequestedTimeToleranceAfter:")
		v.selCopyCGImage = objc.RegisterName("copyCGImageAtTime:actualTime:error:")
		v.selItemWithAsset = objc.RegisterName("playerItemWithAsset:")
		v.selVideoCompForAsset = objc.RegisterName("videoCompositionWithPropertiesOfAsset:")
		v.selSetVideoComp = objc.RegisterName("setVideoComposition:")
		v.selInitWithPBAttrs = objc.RegisterName("initWithPixelBufferAttributes:")
		v.selAddOutput = objc.RegisterName("addOutput:")
		v.selRemoveOutput = objc.RegisterName("removeOutput:")
		v.selPlayerWithItem = objc.RegisterName("playerWithPlayerItem:")
		v.selSetActionAtEnd = objc.RegisterName("setActionAtItemEnd:")
		v.selRespondsToSel = objc.RegisterName("respondsToSelector:")
		v.selPlayAtRate = objc.RegisterName("playImmediatelyAtRate:")
		v.selSetRate = objc.RegisterName("setRate:")
		v.selRate = objc.RegisterName("rate")
		v.selPause = objc.RegisterName("pause")
		v.selCancelPendingSeeks = objc.RegisterName("cancelPendingSeeks")
		v.selSeekToTime = objc.RegisterName("seekToTime:toleranceBefore:toleranceAfter:completionHandler:")
		v.selSetMuted = objc.RegisterName("setMuted:")
		v.selIsMuted = objc.RegisterName("isMuted")
		v.selStatus = objc.RegisterName("status")
		v.selCurrentTime = objc.RegisterName("currentTime")
		v.selHasNewPB = objc.RegisterName("hasNewPixelBufferForItemTime:")
		v.selCopyPB = objc.RegisterName("copyPixelBufferForItemTime:itemTimeForDisplay:")
		v.selReplaceItem = objc.RegisterName("replaceCurrentItemWithPlayerItem:")

		v.keyPreferPrecise = objc.ID(word(av, "AVURLAssetPreferPreciseDurationAndTimingKey"))
		v.keyPBFormat = objc.ID(word(cv, "kCVPixelBufferPixelFormatTypeKey"))
		v.keyPBWidth = objc.ID(word(cv, "kCVPixelBufferWidthKey"))
		v.keyPBHeight = objc.ID(word(cv, "kCVPixelBufferHeightKey"))

		v.ok = v.srgb != 0 &&
			v.clsNSURL != 0 && v.clsAVURLAsset != 0 && v.clsAVImgGen != 0 &&
			v.clsAVItem != 0 && v.clsAVOutput != 0 && v.clsAVPlayer != 0 &&
			v.keyPBFormat != 0 && v.keyPBWidth != 0 && v.keyPBHeight != 0
	})
	return videoAPI.ok
}

// videoPool 绑定当前 OS 线程并维护自动释放池，确保后台协程调用 Objective-C 不泄漏、不跨线程 pop。
func videoPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p := videoAPI.poolPush()
	defer videoAPI.poolPop(p)
	fn()
}

func nsString(s string) objc.ID {
	b := append([]byte(s), 0)
	id := videoAPI.sendPtr(videoAPI.clsNSString, videoAPI.selStringUTF8, unsafe.Pointer(&b[0]))
	runtime.KeepAlive(b)
	return id
}

func openURLAsset(path string) objc.ID {
	v := &videoAPI
	url := v.sendObj(v.clsNSURL, v.selFileURL, nsString(path))
	if url == 0 {
		return 0
	}
	var opts objc.ID
	if v.keyPreferPrecise != 0 {
		yes := v.sendBoolArg(v.clsNSNumber, v.selNumberBool, 1)
		opts = v.sendObj2(v.clsNSDict, v.selDictObjKey, yes, v.keyPreferPrecise)
	}
	return v.sendObj2(v.clsAVURLAsset, v.selURLAsset, url, opts)
}

func fitVideoFrame(w, h, maxPixels int) image.Point {
	fw, fh := w, h
	if maxPixels > 0 && int64(w)*int64(h) > int64(maxPixels) {
		k := math.Sqrt(float64(maxPixels) / (float64(w) * float64(h)))
		fw = int(float64(w) * k)
		fh = int(float64(h) * k)
		fw &^= 1
		fh &^= 1
	}
	if fw < 2 {
		fw = 2
	}
	if fh < 2 {
		fh = 2
	}
	return image.Pt(fw, fh)
}

func videoFormat(path string) string {
	return strings.ToUpper(strings.TrimPrefix(filepath.Ext(path), "."))
}

func drawVideoRGBA(img uintptr, dst *image.RGBA) error {
	v := &videoAPI
	w, h := dst.Rect.Dx(), dst.Rect.Dy()
	if w <= 0 || h <= 0 || dst.Stride != 4*w {
		return errors.New("bad frame buffer")
	}
	ctx := v.cgBitmapCreate(unsafe.Pointer(&dst.Pix[0]), w, h, 8, dst.Stride, v.srgb, cgPremulLast)
	if ctx == 0 {
		return errors.New("CGBitmapContextCreate failed")
	}
	v.cgSetBlend(ctx, cgBlendCopy)
	v.cgSetQuality(ctx, cgQualityHigh)
	v.cgDrawImage(ctx, cgRect{W: float64(w), H: float64(h)}, img)
	v.cgCtxRelease(ctx)
	runtime.KeepAlive(dst)
	return nil
}

// ProbeVideo 探测本地视频文件的真实显示尺寸、时长、音轨状态并同步取出首帧图像。
// 可在任意后台协程安全调用，不依赖主线程 CFRunLoop。
func ProbeVideo(path string, maxPixels int) (VideoInfo, *image.RGBA, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return VideoInfo{}, nil, err
	}
	if fi.IsDir() {
		return VideoInfo{}, nil, &os.PathError{Op: "open", Path: path, Err: syscall.EISDIR}
	}
	if !loadVideoAPI() {
		return VideoInfo{}, nil, ErrUnsupportedVideo
	}
	var info VideoInfo
	var first *image.RGBA
	var probeErr error
	videoPool(func() {
		v := &videoAPI
		asset := openURLAsset(path)
		if asset == 0 {
			probeErr = ErrUnsupportedVideo
			return
		}
		videoTracks := v.sendObj(asset, v.selTracksWithType, nsString("vide"))
		if videoTracks == 0 || v.sendIntRet(videoTracks, v.selCount) == 0 {
			probeErr = ErrUnsupportedVideo
			return
		}
		audioTracks := v.sendObj(asset, v.selTracksWithType, nsString("soun"))
		hasAudio := audioTracks != 0 && v.sendIntRet(audioTracks, v.selCount) > 0
		dur := cmTimeToDuration(v.sendCMTimeRet(asset, v.selDuration))

		gen := v.sendObj(v.clsAVImgGen, v.selImgGenWithAsset, asset)
		if gen == 0 {
			probeErr = ErrUnsupportedVideo
			return
		}
		v.sendVoidBool(gen, v.selSetAppliesTrans, 1)
		v.sendVoidCMTime(gen, v.selSetTolBefore, cmTimePosInf)
		v.sendVoidCMTime(gen, v.selSetTolAfter, cmTimePosInf)

		var nsErr objc.ID
		cgImg := v.sendCopyCGImage(gen, v.selCopyCGImage, cmTimeZero, nil, &nsErr)
		if cgImg == 0 {
			probeErr = ErrUnsupportedVideo
			return
		}
		defer v.cgImageRelease(cgImg)

		w, h := v.cgImageWidth(cgImg), v.cgImageHeight(cgImg)
		if w <= 0 || h <= 0 {
			probeErr = ErrUnsupportedVideo
			return
		}
		frame := fitVideoFrame(w, h, maxPixels)
		dst := image.NewRGBA(image.Rectangle{Max: frame})
		if err := drawVideoRGBA(cgImg, dst); err != nil {
			probeErr = ErrUnsupportedVideo
			return
		}
		info = VideoInfo{
			Size:     image.Pt(w, h),
			Frame:    frame,
			Duration: dur,
			Format:   videoFormat(path),
			HasAudio: hasAudio,
		}
		first = dst
	})
	if probeErr != nil {
		return VideoInfo{}, nil, probeErr
	}
	return info, first, nil
}

// VideoSession 封装 AVPlayer 与 AVPlayerItemVideoOutput，用于在窗口主线程驱动视频播放、拖动与取帧。
type VideoSession struct {
	player    objc.ID
	item      objc.ID
	output    objc.ID
	frameSize image.Point
	muted     bool
	closed    bool
}

// OpenVideoSession 创建视频播放会话；frameSize 指定解码输出帧尺寸。
func OpenVideoSession(path string, frameSize image.Point) (*VideoSession, error) {
	if !loadVideoAPI() {
		return nil, ErrUnsupportedVideo
	}
	if frameSize.X < 2 || frameSize.Y < 2 {
		return nil, ErrUnsupportedVideo
	}
	var s *VideoSession
	var openErr error
	videoPool(func() {
		v := &videoAPI
		asset := openURLAsset(path)
		if asset == 0 {
			openErr = ErrUnsupportedVideo
			return
		}
		item := v.sendObj(v.clsAVItem, v.selItemWithAsset, asset)
		if item == 0 {
			openErr = ErrUnsupportedVideo
			return
		}
		if v.clsAVVideoComp != 0 {
			if comp := v.sendObj(v.clsAVVideoComp, v.selVideoCompForAsset, asset); comp != 0 {
				v.sendVoidObj(item, v.selSetVideoComp, comp)
			}
		}
		keys := [3]objc.ID{v.keyPBFormat, v.keyPBWidth, v.keyPBHeight}
		vals := [3]objc.ID{
			v.sendUint32Arg(v.clsNSNumber, v.selNumberUint32, cvPixelFormat32BGRA),
			v.sendIntArg(v.clsNSNumber, v.selNumberInt, frameSize.X),
			v.sendIntArg(v.clsNSNumber, v.selNumberInt, frameSize.Y),
		}
		attrs := v.sendDictN(v.clsNSDict, v.selDictObjsKeysCount, unsafe.Pointer(&vals[0]), unsafe.Pointer(&keys[0]), 3)
		runtime.KeepAlive(keys)
		runtime.KeepAlive(vals)
		rawOut := v.send0(v.clsAVOutput, v.selAlloc)
		output := v.sendObj(rawOut, v.selInitWithPBAttrs, attrs)
		if output == 0 {
			openErr = ErrUnsupportedVideo
			return
		}
		v.sendVoidObj(item, v.selAddOutput, output)

		player := v.sendObj(v.clsAVPlayer, v.selPlayerWithItem, item)
		if player == 0 {
			v.sendVoidObj(item, v.selRemoveOutput, output)
			v.sendVoid(output, v.selRelease)
			openErr = ErrUnsupportedVideo
			return
		}
		v.sendVoidInt(player, v.selSetActionAtEnd, avPlayerActionPause)
		// player、item 为 autorelease 对象需 retain，output 由 alloc/init 持有。
		v.send0(player, v.selRetain)
		v.send0(item, v.selRetain)

		s = &VideoSession{
			player:    player,
			item:      item,
			output:    output,
			frameSize: frameSize,
		}
	})
	if openErr != nil {
		return nil, openErr
	}
	return s, nil
}

// Play 以指定倍速开始或恢复播放。
func (s *VideoSession) Play(rate float32) {
	if s == nil || s.closed || s.player == 0 {
		return
	}
	if rate <= 0 {
		rate = 1
	}
	videoPool(func() {
		v := &videoAPI
		if v.sendResponds(s.player, v.selRespondsToSel, v.selPlayAtRate) {
			v.sendVoidFloat(s.player, v.selPlayAtRate, rate)
		} else {
			v.sendVoidFloat(s.player, v.selSetRate, rate)
		}
	})
}

// Pause 暂停播放。
func (s *VideoSession) Pause() {
	if s == nil || s.closed || s.player == 0 {
		return
	}
	videoPool(func() {
		videoAPI.sendVoid(s.player, videoAPI.selPause)
	})
}

// Seek 精确跳转到目标时刻。
func (s *VideoSession) Seek(d time.Duration) {
	if s == nil || s.closed || s.item == 0 {
		return
	}
	t := cmTimeFromDuration(d)
	videoPool(func() {
		v := &videoAPI
		v.sendVoid(s.item, v.selCancelPendingSeeks)
		v.sendSeek(s.item, v.selSeekToTime, t, cmTimeZero, cmTimeZero, 0)
	})
}

// SetMuted 设置是否静音。
func (s *VideoSession) SetMuted(muted bool) {
	if s == nil || s.closed || s.player == 0 {
		return
	}
	s.muted = muted
	val := 0
	if muted {
		val = 1
	}
	videoPool(func() {
		videoAPI.sendVoidBool(s.player, videoAPI.selSetMuted, val)
	})
}

// Muted 返回当前静音状态。
func (s *VideoSession) Muted() bool {
	if s == nil || s.closed || s.player == 0 {
		return false
	}
	var out bool
	videoPool(func() {
		out = videoAPI.sendBoolRet(s.player, videoAPI.selIsMuted)
	})
	s.muted = out
	return out
}

// Position 查询当前播放时刻、实际播放态、是否已播完与是否出错。
func (s *VideoSession) Position(duration time.Duration, wantPlay bool) (pos time.Duration, playing, ended, failed bool) {
	if s == nil || s.closed || s.player == 0 || s.item == 0 {
		return 0, false, false, false
	}
	videoPool(func() {
		v := &videoAPI
		status := v.sendIntRet(s.item, v.selStatus)
		if status == avPlayerItemStatusFail {
			failed = true
			return
		}
		pos = cmTimeToDuration(v.sendCMTimeRet(s.item, v.selCurrentTime))
		if duration > 0 && pos > duration {
			pos = duration
		}
		rate := v.sendFloatRet(s.player, v.selRate)
		playing = rate > 0
		if status == avPlayerItemReady && wantPlay && rate == 0 && duration > 0 && pos >= duration-50*time.Millisecond {
			ended = true
		}
	})
	return pos, playing, ended, failed
}

// ReadFrame 在有新视频帧就绪时把当前帧解码像素写入 dst（RGBA）并返回 true。
func (s *VideoSession) ReadFrame(dst *image.RGBA) bool {
	if s == nil || s.closed || s.item == 0 || s.output == 0 || dst == nil {
		return false
	}
	dstW, dstH := dst.Rect.Dx(), dst.Rect.Dy()
	if dstW <= 0 || dstH <= 0 || dst.Stride < dstW*4 {
		return false
	}
	updated := false
	videoPool(func() {
		v := &videoAPI
		t := v.sendCMTimeRet(s.item, v.selCurrentTime)
		if !v.sendHasNewPB(s.output, v.selHasNewPB, t) {
			return
		}
		pb := v.sendCopyPB(s.output, v.selCopyPB, t, nil)
		if pb == 0 {
			return
		}
		defer v.cfRelease(pb)
		if v.cvLock(pb, cvPixelBufferReadOnly) != 0 {
			return
		}
		defer v.cvUnlock(pb, cvPixelBufferReadOnly)
		base := v.cvBaseAddr(pb)
		w, h, bpr := v.cvWidth(pb), v.cvHeight(pb), v.cvBPR(pb)
		if base == nil || w <= 0 || h <= 0 || bpr < w*4 {
			return
		}
		if w == dstW && h == dstH {
			for y := range h {
				src := unsafe.Slice((*byte)(unsafe.Add(base, y*bpr)), w*4)
				row := dst.Pix[y*dst.Stride : y*dst.Stride+w*4]
				for x := 0; x < w*4; x += 4 {
					row[x] = src[x+2]
					row[x+1] = src[x+1]
					row[x+2] = src[x]
					row[x+3] = src[x+3]
				}
			}
		} else {
			for y := range dstH {
				sy := y * h / dstH
				src := unsafe.Slice((*byte)(unsafe.Add(base, sy*bpr)), w*4)
				row := dst.Pix[y*dst.Stride : y*dst.Stride+dstW*4]
				for x := range dstW {
					sx := (x * w / dstW) * 4
					dx := x * 4
					row[dx] = src[sx+2]
					row[dx+1] = src[sx+1]
					row[dx+2] = src[sx]
					row[dx+3] = src[sx+3]
				}
			}
		}
		runtime.KeepAlive(dst)
		updated = true
	})
	return updated
}

// Close 停止播放并释放 AVPlayer 相关原生对象。可重复调用。
func (s *VideoSession) Close() {
	if s == nil || s.closed {
		return
	}
	s.closed = true
	player, item, output := s.player, s.item, s.output
	s.player, s.item, s.output = 0, 0, 0
	videoPool(func() {
		v := &videoAPI
		if player != 0 {
			v.sendVoid(player, v.selPause)
		}
		if item != 0 {
			v.sendVoid(item, v.selCancelPendingSeeks)
			if output != 0 {
				v.sendVoidObj(item, v.selRemoveOutput, output)
			}
		}
		if player != 0 {
			v.sendVoidObj(player, v.selReplaceItem, 0)
			v.sendVoid(player, v.selRelease)
		}
		if item != 0 {
			v.sendVoid(item, v.selRelease)
		}
		if output != 0 {
			v.sendVoid(output, v.selRelease)
		}
	})
}
