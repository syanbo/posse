//go:build darwin

package deskclient

import (
	"bytes"
	"encoding/binary"
	"errors"
	"runtime"
	"structs"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"posse/internal/desk"
)

func readWord(addr uintptr) uintptr

const (
	pixel420v                 uint32 = 0x34323076 // kCVPixelFormatType_420YpCbCr8BiPlanarVideoRange
	vtDecodeEnableAsync       uint32 = 1 << 0
	vtDecodeDoNotOutputFrame  uint32 = 1 << 1
	avSampleLayerStatusFailed int    = 2
	cmBlockAssureMemoryNow    uint32 = 1 << 0
	cmSampleAttachDisplayNow         = "DisplayImmediately"
)

type cmTime struct {
	_         structs.HostLayout
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

func cmMake(value int64, scale int32) cmTime {
	return cmTime{Value: value, Timescale: scale, Flags: 1}
}

type cmSampleTimingInfo struct {
	_                     structs.HostLayout
	Duration              cmTime
	PresentationTimeStamp cmTime
	DecodeTimeStamp       cmTime
}

type vtOutputCallbackRecord struct {
	_      structs.HostLayout
	Proc   uintptr
	Refcon uintptr
}

type vtDecoderAPI struct {
	once sync.Once
	err  error

	poolPush func() unsafe.Pointer
	poolPop  func(unsafe.Pointer)

	cfRelease  func(uintptr)
	cfRetain   func(uintptr) uintptr
	cfDictGet  func(uintptr, uintptr) uintptr
	cfDictSet  func(uintptr, uintptr, uintptr)
	cfArrayGet func(uintptr, uintptr) uintptr
	cfArrayCnt func(uintptr) uintptr
	cfTrue     uintptr

	cvWidth       func(uintptr) uintptr
	cvHeight      func(uintptr) uintptr
	keyPixFmt     uintptr
	keyIOSurface  uintptr
	keyDisplayNow uintptr

	hevcFmtCreate   func(uintptr, uintptr, *unsafe.Pointer, *uintptr, int32, uintptr, *uintptr) int32
	h264FmtCreate   func(uintptr, uintptr, *unsafe.Pointer, *uintptr, int32, *uintptr) int32
	videoFmtCreate  func(uintptr, uintptr, *uintptr) int32
	blockCreateMem  func(uintptr, unsafe.Pointer, uintptr, uintptr, uintptr, uintptr, uintptr, uint32, *uintptr) int32
	sampleCreateRdy func(uintptr, uintptr, uintptr, uintptr, uintptr, *cmSampleTimingInfo, uintptr, *uintptr, *uintptr) int32
	sampleCreateImg func(uintptr, uintptr, bool, uintptr, uintptr, uintptr, *cmSampleTimingInfo, *uintptr) int32
	sampleAttachArr func(uintptr, bool) uintptr

	vtCreate      func(uintptr, uintptr, uintptr, uintptr, *vtOutputCallbackRecord, *uintptr) int32
	vtSetProp     func(uintptr, uintptr, uintptr) int32
	vtDecode      func(uintptr, uintptr, uint32, uintptr, *uint32) int32
	vtWaitAsync   func(uintptr) int32
	vtInvalidate  func(uintptr)
	keyVTRealTime uintptr

	clsDict   objc.ID
	clsNumber objc.ID
	numU32    func(objc.ID, objc.SEL, uint32) objc.ID
	dictN     func(objc.ID, objc.SEL, unsafe.Pointer, unsafe.Pointer, int) objc.ID
	dictEmpty func(objc.ID, objc.SEL) objc.ID
	enqueue   func(objc.ID, objc.SEL, uintptr)
	layerStat func(objc.ID, objc.SEL) int
	layerFlsh func(objc.ID, objc.SEL)

	callbackPtr uintptr
}

var vtAPI vtDecoderAPI

func (a *vtDecoderAPI) withPool(fn func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p := a.poolPush()
	defer a.poolPop(p)
	fn()
}

func (a *vtDecoderAPI) load() error {
	a.once.Do(func() {
		objcLib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		cv, err := purego.Dlopen("/System/Library/Frameworks/CoreVideo.framework/CoreVideo", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		cm, err := purego.Dlopen("/System/Library/Frameworks/CoreMedia.framework/CoreMedia", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		vt, err := purego.Dlopen("/System/Library/Frameworks/VideoToolbox.framework/VideoToolbox", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		_, _ = purego.Dlopen("/System/Library/Frameworks/AVFoundation.framework/AVFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)

		reg := func(dst any, lib uintptr, name string) {
			if a.err != nil {
				return
			}
			sym, e := purego.Dlsym(lib, name)
			if e != nil {
				a.err = e
				return
			}
			purego.RegisterFunc(dst, sym)
		}
		cfSym := func(lib uintptr, name string) uintptr {
			if a.err != nil {
				return 0
			}
			sym, e := purego.Dlsym(lib, name)
			if e != nil {
				a.err = e
				return 0
			}
			return readWord(sym)
		}

		reg(&a.poolPush, objcLib, "objc_autoreleasePoolPush")
		reg(&a.poolPop, objcLib, "objc_autoreleasePoolPop")
		reg(&a.cfRelease, cf, "CFRelease")
		reg(&a.cfRetain, cf, "CFRetain")
		reg(&a.cfDictGet, cf, "CFDictionaryGetValue")
		reg(&a.cfDictSet, cf, "CFDictionarySetValue")
		reg(&a.cfArrayGet, cf, "CFArrayGetValueAtIndex")
		reg(&a.cfArrayCnt, cf, "CFArrayGetCount")
		a.cfTrue = cfSym(cf, "kCFBooleanTrue")

		reg(&a.cvWidth, cv, "CVPixelBufferGetWidth")
		reg(&a.cvHeight, cv, "CVPixelBufferGetHeight")
		a.keyPixFmt = cfSym(cv, "kCVPixelBufferPixelFormatTypeKey")
		a.keyIOSurface = cfSym(cv, "kCVPixelBufferIOSurfacePropertiesKey")

		reg(&a.hevcFmtCreate, cm, "CMVideoFormatDescriptionCreateFromHEVCParameterSets")
		reg(&a.h264FmtCreate, cm, "CMVideoFormatDescriptionCreateFromH264ParameterSets")
		reg(&a.videoFmtCreate, cm, "CMVideoFormatDescriptionCreateForImageBuffer")
		reg(&a.blockCreateMem, cm, "CMBlockBufferCreateWithMemoryBlock")
		reg(&a.sampleCreateRdy, cm, "CMSampleBufferCreateReady")
		reg(&a.sampleCreateImg, cm, "CMSampleBufferCreateForImageBuffer")
		reg(&a.sampleAttachArr, cm, "CMSampleBufferGetSampleAttachmentsArray")
		a.keyDisplayNow = cfSym(cm, "kCMSampleAttachmentKey_DisplayImmediately")

		reg(&a.vtCreate, vt, "VTDecompressionSessionCreate")
		reg(&a.vtSetProp, vt, "VTSessionSetProperty")
		reg(&a.vtDecode, vt, "VTDecompressionSessionDecodeFrame")
		reg(&a.vtWaitAsync, vt, "VTDecompressionSessionWaitForAsynchronousFrames")
		reg(&a.vtInvalidate, vt, "VTDecompressionSessionInvalidate")
		a.keyVTRealTime = cfSym(vt, "kVTDecompressionPropertyKey_RealTime")

		sendAddr, e := purego.Dlsym(objcLib, "objc_msgSend")
		if e != nil {
			a.err = e
			return
		}
		purego.RegisterFunc(&a.numU32, sendAddr)
		purego.RegisterFunc(&a.dictN, sendAddr)
		purego.RegisterFunc(&a.dictEmpty, sendAddr)
		purego.RegisterFunc(&a.enqueue, sendAddr)
		purego.RegisterFunc(&a.layerStat, sendAddr)
		purego.RegisterFunc(&a.layerFlsh, sendAddr)

		a.clsDict = objc.ID(objc.GetClass("NSDictionary"))
		a.clsNumber = objc.ID(objc.GetClass("NSNumber"))

		// 进程级只注册一次 VTDecompressionOutputCallback（遵守 purego.NewCallback 槽位有限约束）
		a.callbackPtr = purego.NewCallback(vtDecompressionOutputCallback)
	})
	return a.err
}

var (
	vtDecodersMu sync.RWMutex
	vtDecoders   = map[uintptr]*VideoDecoder{}
	vtNextID     atomic.Uintptr
)

// VideoDecoder 用 VideoToolbox VTDecompressionSession 硬解 HEVC/H.264，
// 仅在解码回调确认 status == noErr 后推进 confirmedLTR，再通过 CMSampleBufferCreateForImageBuffer
// 将 420v IOSurface CVPixelBuffer 零拷贝送入 AVSampleBufferDisplayLayer（MF-2）。
type VideoDecoder struct {
	id uintptr

	mu             sync.Mutex
	closed         bool
	codec          byte
	fmtDesc        uintptr
	session        uintptr
	vps, sps, pps  []byte
	displayLayer   objc.ID
	videoW, videoH atomic.Int64

	onDecodedLTR   func(frameNo uint64)
	onSizeChanged  func(w, h int)
	onNeedKeyframe func()

	pendMu sync.Mutex
	pend   map[uintptr]decodeMeta
	seqID  atomic.Uintptr
}

type decodeMeta struct {
	frameNo    uint64
	isLTR      bool
	skipOutput bool
}

func NewVideoDecoder(displayLayer uintptr, onDecodedLTR func(uint64), onSizeChanged func(int, int), onNeedKeyframe func()) (*VideoDecoder, error) {
	if err := vtAPI.load(); err != nil {
		return nil, err
	}
	// 持有独立的 displayLayer 引用计数，确保在 Close() 完成 vtWaitAsync + vtInvalidate 前回调线程绝不会遇到已释放对象（UAF）。
	if displayLayer != 0 && vtAPI.cfRetain != nil {
		vtAPI.cfRetain(displayLayer)
	}
	id := vtNextID.Add(1)
	d := &VideoDecoder{
		id:             id,
		displayLayer:   objc.ID(displayLayer),
		onDecodedLTR:   onDecodedLTR,
		onSizeChanged:  onSizeChanged,
		onNeedKeyframe: onNeedKeyframe,
		pend:           make(map[uintptr]decodeMeta, 64),
	}
	vtDecodersMu.Lock()
	vtDecoders[id] = d
	vtDecodersMu.Unlock()
	return d, nil
}

func (d *VideoDecoder) VideoSize() (int, int) {
	return int(d.videoW.Load()), int(d.videoH.Load())
}

func (d *VideoDecoder) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	sess := d.session
	fmtDesc := d.fmtDesc
	d.session = 0
	d.fmtDesc = 0
	d.mu.Unlock()

	if sess != 0 {
		_ = vtAPI.vtWaitAsync(sess)
		vtAPI.vtInvalidate(sess)
		vtAPI.cfRelease(sess)
	}
	if fmtDesc != 0 {
		vtAPI.cfRelease(fmtDesc)
	}
	vtDecodersMu.Lock()
	delete(vtDecoders, d.id)
	vtDecodersMu.Unlock()
	// 须在 vtWaitAsync + vtInvalidate 彻底排空所有异步回调之后再清空并释放 displayLayer，避免回调竞态读。
	if layer := d.displayLayer; layer != 0 {
		d.displayLayer = 0
		if vtAPI.cfRelease != nil {
			vtAPI.cfRelease(uintptr(layer))
		}
	}
}

func (d *VideoDecoder) Decode(f AssembledFrame) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || len(f.NALs) == 0 {
		return nil
	}
	// 提取参数集并过滤非 VCL 参数集（保留 VCL NAL 拼 AVCC）
	var vcl [][]byte
	paramChanged := false
	if f.Codec == desk.CodecH264 {
		for _, nal := range f.NALs {
			if len(nal) == 0 {
				continue
			}
			switch nal[0] & 0x1f {
			case 7: // SPS
				if !bytes.Equal(d.sps, nal) {
					d.sps = append([]byte(nil), nal...)
					paramChanged = true
				}
			case 8: // PPS
				if !bytes.Equal(d.pps, nal) {
					d.pps = append([]byte(nil), nal...)
					paramChanged = true
				}
			default:
				vcl = append(vcl, nal)
			}
		}
	} else {
		for _, nal := range f.NALs {
			if len(nal) < 2 {
				continue
			}
			switch (nal[0] >> 1) & 0x3f {
			case 32: // VPS
				if !bytes.Equal(d.vps, nal) {
					d.vps = append([]byte(nil), nal...)
					paramChanged = true
				}
			case 33: // SPS
				if !bytes.Equal(d.sps, nal) {
					d.sps = append([]byte(nil), nal...)
					paramChanged = true
				}
			case 34: // PPS
				if !bytes.Equal(d.pps, nal) {
					d.pps = append([]byte(nil), nal...)
					paramChanged = true
				}
			default:
				vcl = append(vcl, nal)
			}
		}
	}

	if d.session == 0 || d.codec != f.Codec || paramChanged {
		if err := d.recreateSessionLocked(f.Codec); err != nil {
			if d.onNeedKeyframe != nil {
				d.onNeedKeyframe()
			}
			return err
		}
	}
	if d.session == 0 || d.fmtDesc == 0 || len(vcl) == 0 {
		return nil
	}

	totalLen := 0
	for _, n := range vcl {
		totalLen += 4 + len(n)
	}
	avcc := make([]byte, totalLen)
	off := 0
	for _, n := range vcl {
		binary.BigEndian.PutUint32(avcc[off:off+4], uint32(len(n)))
		copy(avcc[off+4:], n)
		off += 4 + len(n)
	}

	var block uintptr
	// kCFAllocatorNull = 0 时 CoreMedia 会复制或引用；用 nil blockAllocator + 立即拷贝保证 Go 切片 GC 安全
	var blockBuf uintptr
	if rc := vtAPI.blockCreateMem(0, nil, uintptr(len(avcc)), 0, 0, 0, uintptr(len(avcc)), cmBlockAssureMemoryNow, &blockBuf); rc != 0 || blockBuf == 0 {
		return errors.New("deskclient: CMBlockBufferCreateWithMemoryBlock failed")
	}
	block = blockBuf
	defer vtAPI.cfRelease(block)

	// 写入 AVCC 字节到 CoreMedia 管理的内存块
	if err := replaceBlockBytes(block, avcc); err != nil {
		return err
	}

	timing := cmSampleTimingInfo{
		Duration:              cmMake(1, 60),
		PresentationTimeStamp: cmMake(int64(f.Number), 90_000),
		DecodeTimeStamp:       cmMake(int64(f.Number), 90_000),
	}
	sampleSize := uintptr(len(avcc))
	var sample uintptr
	if rc := vtAPI.sampleCreateRdy(0, block, d.fmtDesc, 1, 1, &timing, 1, &sampleSize, &sample); rc != 0 || sample == 0 {
		return errors.New("deskclient: CMSampleBufferCreateReady failed")
	}
	defer vtAPI.cfRelease(sample)

	token := d.seqID.Add(1)
	d.pendMu.Lock()
	d.pend[token] = decodeMeta{frameNo: f.Number, isLTR: f.LTR, skipOutput: f.SkipOutput}
	d.pendMu.Unlock()

	flags := vtDecodeEnableAsync
	if f.SkipOutput {
		flags |= vtDecodeDoNotOutputFrame
	}
	var outFlags uint32
	if rc := vtAPI.vtDecode(d.session, sample, flags, token, &outFlags); rc != 0 {
		d.pendMu.Lock()
		delete(d.pend, token)
		d.pendMu.Unlock()
		if d.onNeedKeyframe != nil {
			d.onNeedKeyframe()
		}
		return errors.New("deskclient: VTDecompressionSessionDecodeFrame failed")
	}
	return nil
}

func (d *VideoDecoder) recreateSessionLocked(codec byte) error {
	if codec == desk.CodecH264 {
		if len(d.sps) == 0 || len(d.pps) == 0 {
			return nil
		}
	} else {
		if len(d.vps) == 0 || len(d.sps) == 0 || len(d.pps) == 0 {
			return nil
		}
	}

	if d.session != 0 {
		_ = vtAPI.vtWaitAsync(d.session)
		vtAPI.vtInvalidate(d.session)
		vtAPI.cfRelease(d.session)
		d.session = 0
	}
	if d.fmtDesc != 0 {
		vtAPI.cfRelease(d.fmtDesc)
		d.fmtDesc = 0
	}

	var fmtDesc uintptr
	var rc int32
	if codec == desk.CodecH264 {
		ptrs := [2]unsafe.Pointer{unsafe.Pointer(&d.sps[0]), unsafe.Pointer(&d.pps[0])}
		sizes := [2]uintptr{uintptr(len(d.sps)), uintptr(len(d.pps))}
		rc = vtAPI.h264FmtCreate(0, 2, &ptrs[0], &sizes[0], 4, &fmtDesc)
	} else {
		ptrs := [3]unsafe.Pointer{unsafe.Pointer(&d.vps[0]), unsafe.Pointer(&d.sps[0]), unsafe.Pointer(&d.pps[0])}
		sizes := [3]uintptr{uintptr(len(d.vps)), uintptr(len(d.sps)), uintptr(len(d.pps))}
		rc = vtAPI.hevcFmtCreate(0, 3, &ptrs[0], &sizes[0], 4, 0, &fmtDesc)
	}
	if rc != 0 || fmtDesc == 0 {
		return errors.New("deskclient: CMVideoFormatDescriptionCreate failed")
	}

	var sess uintptr
	var createErr error
	vtAPI.withPool(func() {
		pixFmt := vtAPI.numU32(vtAPI.clsNumber, objc.RegisterName("numberWithUnsignedInt:"), pixel420v)
		emptyDict := vtAPI.dictEmpty(vtAPI.clsDict, objc.RegisterName("dictionary"))
		keys := [2]uintptr{vtAPI.keyPixFmt, vtAPI.keyIOSurface}
		vals := [2]uintptr{uintptr(pixFmt), uintptr(emptyDict)}
		attrs := vtAPI.dictN(vtAPI.clsDict, objc.RegisterName("dictionaryWithObjects:forKeys:count:"), unsafe.Pointer(&vals[0]), unsafe.Pointer(&keys[0]), 2)
		cb := vtOutputCallbackRecord{Proc: vtAPI.callbackPtr, Refcon: d.id}
		if rc := vtAPI.vtCreate(0, fmtDesc, 0, uintptr(attrs), &cb, &sess); rc != 0 || sess == 0 {
			createErr = errors.New("deskclient: VTDecompressionSessionCreate failed")
		}
	})
	if createErr != nil {
		vtAPI.cfRelease(fmtDesc)
		return createErr
	}
	if vtAPI.vtSetProp != nil && vtAPI.keyVTRealTime != 0 && vtAPI.cfTrue != 0 {
		_ = vtAPI.vtSetProp(sess, vtAPI.keyVTRealTime, vtAPI.cfTrue)
	}
	d.codec = codec
	d.fmtDesc = fmtDesc
	d.session = sess
	return nil
}

var (
	blockReplaceOnce sync.Once
	blockReplaceFn   func(unsafe.Pointer, uintptr, uintptr, uintptr) int32
)

func replaceBlockBytes(block uintptr, data []byte) error {
	blockReplaceOnce.Do(func() {
		cm, err := purego.Dlopen("/System/Library/Frameworks/CoreMedia.framework/CoreMedia", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			return
		}
		if sym, err := purego.Dlsym(cm, "CMBlockBufferReplaceDataBytes"); err == nil {
			purego.RegisterFunc(&blockReplaceFn, sym)
		}
	})
	if blockReplaceFn == nil || len(data) == 0 {
		return errors.New("deskclient: CMBlockBufferReplaceDataBytes unavailable")
	}
	if rc := blockReplaceFn(unsafe.Pointer(&data[0]), block, 0, uintptr(len(data))); rc != 0 {
		return errors.New("deskclient: CMBlockBufferReplaceDataBytes failed")
	}
	return nil
}

// vtDecompressionOutputCallback 是进程级唯一注册的 VideoToolbox 解码输出回调。
func vtDecompressionOutputCallback(
	decompressionOutputRefCon uintptr,
	sourceFrameRefCon uintptr,
	status int32,
	infoFlags uint32,
	imageBuffer uintptr,
	_ cmTime,
	_ cmTime,
) {
	vtDecodersMu.RLock()
	d := vtDecoders[decompressionOutputRefCon]
	vtDecodersMu.RUnlock()
	if d == nil {
		return
	}
	d.pendMu.Lock()
	meta, ok := d.pend[sourceFrameRefCon]
	delete(d.pend, sourceFrameRefCon)
	d.pendMu.Unlock()

	if status != 0 {
		if d.onNeedKeyframe != nil {
			d.onNeedKeyframe()
		}
		return
	}
	// 仅在 VTDecompressionSession 确认 status == noErr 且该帧是主机标记的 LTR 帧时推进 confirmedLTRFrame，
	// 避免普通 P 帧覆盖帧号导致主机端 e.ltrRing 精确帧号匹配落空。
	if ok && meta.isLTR && meta.frameNo > 0 && d.onDecodedLTR != nil {
		d.onDecodedLTR(meta.frameNo)
	}
	if imageBuffer == 0 || (ok && meta.skipOutput) {
		return
	}

	w := int64(vtAPI.cvWidth(imageBuffer))
	h := int64(vtAPI.cvHeight(imageBuffer))
	if w > 0 && h > 0 {
		prevW := d.videoW.Swap(w)
		prevH := d.videoH.Swap(h)
		if (prevW != w || prevH != h) && d.onSizeChanged != nil {
			d.onSizeChanged(int(w), int(h))
		}
	}

	layer := d.displayLayer
	if layer == 0 {
		return
	}

	// 将 420v IOSurface CVPixelBuffer 包装为 CMSampleBuffer 零拷贝送入 AVSampleBufferDisplayLayer
	var fmtDesc uintptr
	if rc := vtAPI.videoFmtCreate(0, imageBuffer, &fmtDesc); rc != 0 || fmtDesc == 0 {
		return
	}
	defer vtAPI.cfRelease(fmtDesc)

	// Carbon 复审备忘：presentationTimeStamp 须传合法 CMTime（cmMake(0,1)），传 kCMTimeInvalid 返回 -12731。
	timing := cmSampleTimingInfo{
		Duration:              cmMake(1, 60),
		PresentationTimeStamp: cmMake(0, 1),
		DecodeTimeStamp:       cmMake(0, 1),
	}
	var sample uintptr
	if rc := vtAPI.sampleCreateImg(0, imageBuffer, true, 0, 0, fmtDesc, &timing, &sample); rc != 0 || sample == 0 {
		return
	}
	defer vtAPI.cfRelease(sample)

	if arr := vtAPI.sampleAttachArr(sample, true); arr != 0 && vtAPI.cfArrayCnt(arr) > 0 {
		if dict := vtAPI.cfArrayGet(arr, 0); dict != 0 && vtAPI.keyDisplayNow != 0 && vtAPI.cfTrue != 0 {
			vtAPI.cfDictSet(dict, vtAPI.keyDisplayNow, vtAPI.cfTrue)
		}
	}

	vtAPI.withPool(func() {
		if vtAPI.layerStat(layer, objc.RegisterName("status")) == avSampleLayerStatusFailed {
			vtAPI.layerFlsh(layer, objc.RegisterName("flush"))
			if d.onNeedKeyframe != nil {
				d.onNeedKeyframe()
			}
		}
		vtAPI.enqueue(layer, objc.RegisterName("enqueueSampleBuffer:"), sample)
	})
}
