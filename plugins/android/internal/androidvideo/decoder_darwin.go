package androidvideo

import (
	"fmt"
	"image"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
)

type videoAPI struct {
	format                func(uintptr, int, **byte, *int, int32, *uintptr) int32
	dimensions            func(uintptr) videoSize
	createBlock           func(uintptr, uintptr, int, uintptr, uintptr, int, int, uint32, *uintptr) int32
	replaceBytes          func(*byte, uintptr, int, int) int32
	createSample          func(uintptr, uintptr, uintptr, int, int, uintptr, int, *int, *uintptr) int32
	create                func(uintptr, uintptr, uintptr, uintptr, *[2]uintptr, *uintptr) int32
	invalidate            func(uintptr)
	decode                func(uintptr, uintptr, uint32, uintptr, uintptr) int32
	release               func(uintptr)
	retain                func(uintptr) uintptr
	lock, unlock          func(uintptr, uintptr) int32
	width, height, stride func(uintptr) int
	pixels                func(uintptr) *byte
	pixelType             func(uintptr) uint32
	permute               func(*pixelPlane, *pixelPlane, *[4]byte, uint32) int
	poolPush              func() unsafe.Pointer
	poolPop               func(unsafe.Pointer)

	pixelAttrs, decoderSpec uintptr
	callback                uintptr
}

var (
	decoderHandleSeq atomic.Uintptr
	decoderSlots     sync.Map // uintptr -> *decodeResult
)

type videoSize struct{ Width, Height int32 }
type pixelPlane struct {
	data                  *byte
	height, width, stride int
}

type decodeResult struct {
	pixel  atomic.Uintptr
	status atomic.Int32
}

const bgra = 0x42475241

var loadVideo = sync.OnceValues(func() (*videoAPI, error) {
	libs := make(map[string]uintptr)
	for _, name := range []string{"CoreFoundation", "CoreMedia", "CoreVideo", "VideoToolbox", "Accelerate"} {
		lib, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if err != nil {
			return nil, errUnavailable
		}
		libs[name] = lib
	}
	cf, cm, cv, vt := libs["CoreFoundation"], libs["CoreMedia"], libs["CoreVideo"], libs["VideoToolbox"]
	var a videoAPI
	purego.RegisterLibFunc(&a.format, cm, "CMVideoFormatDescriptionCreateFromH264ParameterSets")
	purego.RegisterLibFunc(&a.dimensions, cm, "CMVideoFormatDescriptionGetDimensions")
	purego.RegisterLibFunc(&a.createBlock, cm, "CMBlockBufferCreateWithMemoryBlock")
	purego.RegisterLibFunc(&a.replaceBytes, cm, "CMBlockBufferReplaceDataBytes")
	purego.RegisterLibFunc(&a.createSample, cm, "CMSampleBufferCreateReady")
	purego.RegisterLibFunc(&a.create, vt, "VTDecompressionSessionCreate")
	purego.RegisterLibFunc(&a.decode, vt, "VTDecompressionSessionDecodeFrame")
	purego.RegisterLibFunc(&a.invalidate, vt, "VTDecompressionSessionInvalidate")
	purego.RegisterLibFunc(&a.retain, cf, "CFRetain")
	purego.RegisterLibFunc(&a.release, cf, "CFRelease")
	purego.RegisterLibFunc(&a.lock, cv, "CVPixelBufferLockBaseAddress")
	purego.RegisterLibFunc(&a.unlock, cv, "CVPixelBufferUnlockBaseAddress")
	purego.RegisterLibFunc(&a.width, cv, "CVPixelBufferGetWidth")
	purego.RegisterLibFunc(&a.height, cv, "CVPixelBufferGetHeight")
	purego.RegisterLibFunc(&a.stride, cv, "CVPixelBufferGetBytesPerRow")
	purego.RegisterLibFunc(&a.pixels, cv, "CVPixelBufferGetBaseAddress")
	purego.RegisterLibFunc(&a.pixelType, cv, "CVPixelBufferGetPixelFormatType")
	purego.RegisterLibFunc(&a.permute, libs["Accelerate"], "vImagePermuteChannels_ARGB8888")
	purego.RegisterLibFunc(&a.poolPush, purego.RTLD_DEFAULT, "objc_autoreleasePoolPush")
	purego.RegisterLibFunc(&a.poolPop, purego.RTLD_DEFAULT, "objc_autoreleasePoolPop")
	var lookup func(uintptr, string) *uintptr
	var number func(uintptr, int, *int32) uintptr
	var dictionary func(uintptr, *uintptr, *uintptr, int, *uintptr, *uintptr) uintptr
	purego.RegisterLibFunc(&lookup, purego.RTLD_DEFAULT, "dlsym")
	purego.RegisterLibFunc(&number, cf, "CFNumberCreate")
	purego.RegisterLibFunc(&dictionary, cf, "CFDictionaryCreate")
	keys, values := lookup(cf, "kCFTypeDictionaryKeyCallBacks"), lookup(cf, "kCFTypeDictionaryValueCallBacks")
	pixelFormatKey := lookup(cv, "kCVPixelBufferPixelFormatTypeKey")
	hwAccelKey := lookup(vt, "kVTVideoDecoderSpecification_EnableHardwareAcceleratedVideoDecoder")
	cfTrue := lookup(cf, "kCFBooleanTrue")
	if keys == nil || values == nil || pixelFormatKey == nil || hwAccelKey == nil || cfTrue == nil {
		return nil, errUnavailable
	}
	format := int32(bgra)
	formatNum := number(0, 3, &format) // kCFNumberSInt32Type
	if formatNum == 0 {
		return nil, errUnavailable
	}
	defer a.release(formatNum)
	a.pixelAttrs = dictionary(0, pixelFormatKey, &formatNum, 1, keys, values)
	a.decoderSpec = dictionary(0, hwAccelKey, cfTrue, 1, keys, values)
	if a.pixelAttrs == 0 || a.decoderSpec == 0 {
		if a.pixelAttrs != 0 {
			a.release(a.pixelAttrs)
		}
		if a.decoderSpec != 0 {
			a.release(a.decoderSpec)
		}
		return nil, errUnavailable
	}
	// 用会话句柄映射输出槽位，避免向 C 回调暴露栈上指针，覆盖旧帧时及时释放前一个 CVPixelBuffer。
	a.callback = purego.NewCallback(func(handle uintptr, _ uintptr, code int32, _ uint32, pixel uintptr) {
		raw, ok := decoderSlots.Load(handle)
		if !ok {
			return
		}
		out := raw.(*decodeResult)
		out.status.Store(code)
		if pixel != 0 {
			if old := out.pixel.Swap(a.retain(pixel)); old != 0 {
				a.release(old)
			}
		}
	})
	return &a, nil
})

type Decoder struct {
	mu              sync.Mutex
	api             *videoAPI
	sets            parameterSets
	handle          uintptr
	slot            *decodeResult
	session, format uintptr
	closed          bool
}

func NewDecoder() (*Decoder, error) {
	a, err := loadVideo()
	if err != nil {
		return nil, err
	}
	handle := decoderHandleSeq.Add(1)
	slot := &decodeResult{}
	decoderSlots.Store(handle, slot)
	return &Decoder{api: a, handle: handle, slot: slot}, nil
}

func (d *Decoder) reset() {
	if d.session != 0 {
		d.api.invalidate(d.session)
		d.api.release(d.session)
		d.session = 0
	}
	if d.format != 0 {
		d.api.release(d.format)
		d.format = 0
	}
	if d.slot != nil {
		if old := d.slot.pixel.Swap(0); old != 0 {
			d.api.release(old)
		}
	}
}

// Reset 清理当前 VideoToolbox 会话和已缓存 SPS/PPS 参数集，用于分辨率/旋转切换后的安全重建。
func (d *Decoder) Reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer d.api.poolPop(d.api.poolPush())
	d.reset()
	d.sets = parameterSets{}
}

func (d *Decoder) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer d.api.poolPop(d.api.poolPush())
	d.reset()
	decoderSlots.Delete(d.handle)
	d.closed = true
}

func decoderError(code int32) error {
	return fmt.Errorf("Android H.264 decoder error %d", code)
}

func (d *Decoder) configure() error {
	s := &d.sets
	sets := [2]*byte{&s.sps[0], &s.pps[0]}
	sizes := [2]int{len(s.sps), len(s.pps)}
	if rc := d.api.format(0, len(sets), &sets[0], &sizes[0], 4, &d.format); rc != 0 {
		return decoderError(rc)
	}
	size := d.api.dimensions(d.format)
	if !validSize(int(size.Width), int(size.Height)) {
		d.reset()
		return errInvalidPacket
	}
	cb := [2]uintptr{d.api.callback, d.handle}
	if rc := d.api.create(0, d.format, d.api.decoderSpec, d.api.pixelAttrs, &cb, &d.session); rc != 0 {
		d.reset()
		return decoderError(rc)
	}
	return nil
}

func validSize(w, h int) bool { return w > 0 && h > 0 && w <= 8192 && h <= 8192 && w*h <= 4096*2304 }

func (d *Decoder) Decode(packet []byte) (*image.RGBA, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, errClosed
	}
	if len(packet) > 16<<20 {
		return nil, errInvalidPacket
	}
	sample, changed, err := d.sets.unpack(packet)
	if err != nil {
		return nil, err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer d.api.poolPop(d.api.poolPush())
	if changed {
		d.reset()
	}
	if len(sample) == 0 {
		return nil, nil
	}
	if d.session == 0 {
		if len(d.sets.sps) == 0 || len(d.sets.pps) == 0 {
			return nil, errInvalidPacket
		}
		if err := d.configure(); err != nil {
			return nil, err
		}
	}
	a := d.api
	length := len(sample)
	var block, buffer uintptr
	if rc := a.createBlock(0, 0, length, 0, 0, 0, length, 0, &block); rc != 0 {
		return nil, decoderError(rc)
	}
	defer a.release(block)
	if rc := a.replaceBytes(&sample[0], block, 0, length); rc != 0 {
		return nil, decoderError(rc)
	}
	if rc := a.createSample(0, block, d.format, 1, 0, 0, 1, &length, &buffer); rc != 0 {
		return nil, decoderError(rc)
	}
	defer a.release(buffer)
	d.slot.status.Store(0)
	if old := d.slot.pixel.Swap(0); old != 0 {
		a.release(old)
	}
	// 两个解码标记均为零时，VideoToolbox 保证回调在本次调用返回前已完成。
	rc := a.decode(d.session, buffer, 0, 0, 0)
	pixel := d.slot.pixel.Swap(0)
	if pixel != 0 {
		defer a.release(pixel)
	}
	if rc != 0 {
		return nil, decoderError(rc)
	}
	if rc := d.slot.status.Load(); rc != 0 {
		return nil, decoderError(rc)
	}
	if pixel == 0 {
		return nil, nil
	}
	return a.copyPixels(pixel)
}

func (a *videoAPI) copyPixels(pixel uintptr) (*image.RGBA, error) {
	if rc := a.lock(pixel, 1); rc != 0 {
		return nil, decoderError(rc)
	}
	defer a.unlock(pixel, 1)
	w, h, stride := a.width(pixel), a.height(pixel), a.stride(pixel)
	base := a.pixels(pixel)
	if !validSize(w, h) || a.pixelType(pixel) != bgra || base == nil || stride < 4*w || stride > 8192*8 {
		return nil, errInvalidPacket
	}
	frame := image.NewRGBA(image.Rect(0, 0, w, h))
	src := pixelPlane{base, h, w, stride}
	dst := pixelPlane{&frame.Pix[0], h, w, frame.Stride}
	if rc := a.permute(&src, &dst, &[4]byte{2, 1, 0, 3}, 0); rc != 0 {
		return nil, decoderError(int32(rc))
	}
	return frame, nil
}
