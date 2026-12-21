package devicemedia

import (
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// LosslessMP4Writer 是面向离线/诊断录屏的零丢帧 RGBA -> H.264 MP4 写入器。
// 与实时 GUI 录屏不同，expectsMediaDataInRealTime=NO 且在背压时等待编码器就绪，绝不静默丢帧。
type LosslessMP4Writer struct {
	api        *movieAPI
	dstPath    string
	tmpDir     string
	stagePath  string
	size       image.Point
	writer     objc.ID
	videoInput objc.ID
	adaptor    objc.ID
	lastPTS90k int64
	frames     int
	quantized  []int64
	closed     bool
}

// OpenLosslessMP4 创建针对固定尺寸的零丢帧 MP4 写入器（90kHz 时基，原子落盘）。
func OpenLosslessMP4(dstPath string, size image.Point) (*LosslessMP4Writer, error) {
	if dstPath == "" || size.X <= 0 || size.Y <= 0 {
		return nil, errors.New("invalid lossless MP4 destination or size")
	}
	a, err := movieLibrary()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(dstPath), ".posse-lossless-")
	if err != nil {
		return nil, err
	}
	stage := filepath.Join(tmpDir, "out.mp4")

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer a.pop(a.push())

	url := klass("NSURL").Send(sel("fileURLWithPath:"), ns(stage))
	var nsErr objc.ID
	writer := klass("AVAssetWriter").Send(sel("alloc")).Send(sel("initWithURL:fileType:error:"), url, ns("public.mpeg-4"), &nsErr)
	if writer == 0 {
		_ = os.RemoveAll(tmpDir)
		return nil, errors.New("could not create lossless MP4 writer")
	}
	ok := false
	w := &LosslessMP4Writer{
		api:        a,
		dstPath:    dstPath,
		tmpDir:     tmpDir,
		stagePath:  stage,
		size:       size,
		writer:     writer,
		lastPTS90k: -1,
	}
	defer func() {
		if !ok {
			w.Cancel()
		}
	}()

	videoSettings, err := a.settings(map[string]objc.ID{
		"AVVideoCodecKey":  ns("avc1"),
		"AVVideoWidthKey":  number(size.X),
		"AVVideoHeightKey": number(size.Y),
	})
	if err != nil {
		return nil, err
	}
	in := klass("AVAssetWriterInput").Send(sel("assetWriterInputWithMediaType:outputSettings:sourceFormatHint:"), ns("vide"), videoSettings, uintptr(0))
	if in == 0 || !objc.Send[bool](writer, sel("canAddInput:"), in) {
		return nil, w.writerErr()
	}
	in.Send(sel("setExpectsMediaDataInRealTime:"), false)
	in.Send(sel("setMediaTimeScale:"), MP4TimeScale)
	writer.Send(sel("addInput:"), in)
	w.videoInput = in

	adaptor := klass("AVAssetWriterInputPixelBufferAdaptor").Send(
		sel("assetWriterInputPixelBufferAdaptorWithAssetWriterInput:sourcePixelBufferAttributes:"),
		in, uintptr(0),
	).Send(sel("retain"))
	if adaptor == 0 {
		return nil, w.writerErr()
	}
	w.adaptor = adaptor

	if !a.flag(writer, sel("startWriting")) {
		return nil, w.writerErr()
	}
	a.setTime(writer, sel("startSessionAtSourceTime:"), stamp(0, MP4TimeScale))
	ok = true
	return w, nil
}

func (w *LosslessMP4Writer) writerErr() error {
	if w.writer != 0 {
		if e := w.writer.Send(sel("error")); e != 0 {
			return fmt.Errorf("lossless MP4 writer error %d", int(e.Send(sel("code"))))
		}
	}
	return errors.New("lossless MP4 writer failed")
}

func (w *LosslessMP4Writer) waitReady() error {
	deadline := time.Now().Add(10 * time.Second)
	for !w.api.flag(w.videoInput, sel("isReadyForMoreMediaData")) {
		if w.writer.Send(sel("status")) != 1 {
			return w.writerErr()
		}
		if time.Now().After(deadline) {
			return errors.New("lossless MP4 writer readiness timed out")
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

// AppendRGBA 阻塞等待编码器就绪后写入单帧，返回量化后的 MP4 毫秒时间戳。
func (w *LosslessMP4Writer) AppendRGBA(img *image.RGBA, ptsUs int64) (int64, error) {
	if w.closed || img == nil {
		return 0, errors.New("lossless MP4 writer is closed or frame is nil")
	}
	if img.Bounds().Size() != w.size {
		return 0, fmt.Errorf("frame size %v does not match segment size %v", img.Bounds().Size(), w.size)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer w.api.pop(w.api.push())

	if err := w.waitReady(); err != nil {
		return 0, err
	}
	ticks := usToMP4Ticks(ptsUs)
	if w.frames == 0 {
		ticks = 0
	} else if ticks <= w.lastPTS90k {
		ticks = w.lastPTS90k + 1
	}

	b := img.Bounds()
	bw, bh := b.Dx(), b.Dy()
	var pixel uintptr
	if rc := w.api.newPixel(0, bw, bh, 0x42475241, 0, &pixel); rc != 0 {
		return 0, movieErr(rc)
	}
	defer w.api.release(pixel)
	if rc := w.api.lock(pixel, 0); rc != 0 {
		return 0, movieErr(rc)
	}
	src := plane{&img.Pix[0], bh, bw, img.Stride}
	dst := plane{w.api.pixels(pixel), bh, bw, w.api.stride(pixel)}
	rc := w.api.permute(&src, &dst, &[4]byte{2, 1, 0, 3}, 0)
	_ = w.api.unlock(pixel, 0)
	runtime.KeepAlive(img)
	if rc != 0 {
		return 0, movieErr(int32(rc))
	}
	if !w.api.appendPixel(w.adaptor, sel("appendPixelBuffer:withPresentationTime:"), pixel, stamp(ticks, MP4TimeScale)) {
		return 0, w.writerErr()
	}
	w.lastPTS90k = ticks
	w.frames++
	qMs := (ticks*1000 + int64(MP4TimeScale)/2) / int64(MP4TimeScale)
	w.quantized = append(w.quantized, qMs)
	return qMs, nil
}

// Finish 结束会话并原子替换到 dstPath。endUs 为本段总时长（微秒）。
func (w *LosslessMP4Writer) Finish(endUs int64) (MuxH264Result, error) {
	if w.closed {
		return MuxH264Result{}, errors.New("lossless MP4 writer already closed")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer w.api.pop(w.api.push())
	defer w.releaseResources()

	if w.frames == 0 {
		return MuxH264Result{}, errors.New("no frames written to lossless MP4")
	}
	endTicks := max(w.lastPTS90k+1, usToMP4Ticks(endUs))
	w.api.setTime(w.writer, sel("endSessionAtSourceTime:"), stamp(endTicks, MP4TimeScale))
	w.videoInput.Send(sel("markAsFinished"))

	done := make(chan struct{})
	block := objc.NewBlock(func(objc.Block) { close(done) })
	w.writer.Send(sel("finishWritingWithCompletionHandler:"), uintptr(block))
	block.Release()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		return MuxH264Result{}, w.writerErr()
	}
	if w.writer.Send(sel("status")) != 2 {
		return MuxH264Result{}, w.writerErr()
	}
	if err := os.Rename(w.stagePath, w.dstPath); err != nil {
		return MuxH264Result{}, err
	}
	return MuxH264Result{
		Width:        w.size.X,
		Height:       w.size.Y,
		Frames:       w.frames,
		DurationMs:   (endTicks*1000 + int64(MP4TimeScale)/2) / int64(MP4TimeScale),
		TimeScale:    MP4TimeScale,
		QuantizedPTS: w.quantized,
	}, nil
}

func (w *LosslessMP4Writer) Cancel() {
	if w.closed {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer w.api.pop(w.api.push())
	if w.writer != 0 && w.writer.Send(sel("status")) == 1 {
		w.writer.Send(sel("cancelWriting"))
	}
	w.releaseResources()
}

func (w *LosslessMP4Writer) releaseResources() {
	if w.closed {
		return
	}
	w.closed = true
	if w.writer != 0 {
		w.writer.Send(sel("release"))
		w.writer = 0
	}
	if w.adaptor != 0 {
		w.adaptor.Send(sel("release"))
		w.adaptor = 0
	}
	if w.tmpDir != "" {
		_ = os.RemoveAll(w.tmpDir)
		w.tmpDir = ""
	}
}

type readerAPI struct {
	*movieAPI
	cv             uintptr
	pixelFormatKey uintptr
	sampleImageBuf func(uintptr) uintptr
	pixelWidth     func(uintptr) int
	pixelHeight    func(uintptr) int
	copyNextSample func(objc.ID, objc.SEL) uintptr
}

var readerLibrary = sync.OnceValues(func() (*readerAPI, error) {
	base, err := movieLibrary()
	if err != nil {
		return nil, err
	}
	cv, err := purego.Dlopen("/System/Library/Frameworks/CoreVideo.framework/CoreVideo", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	cm, err := purego.Dlopen("/System/Library/Frameworks/CoreMedia.framework/CoreMedia", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	r := &readerAPI{movieAPI: base, cv: cv}
	purego.RegisterLibFunc(&r.sampleImageBuf, cm, "CMSampleBufferGetImageBuffer")
	purego.RegisterLibFunc(&r.pixelWidth, cv, "CVPixelBufferGetWidth")
	purego.RegisterLibFunc(&r.pixelHeight, cv, "CVPixelBufferGetHeight")

	msg, err := purego.Dlsym(purego.RTLD_DEFAULT, "objc_msgSend")
	if err != nil {
		return nil, err
	}
	purego.RegisterFunc(&r.copyNextSample, msg)

	var lookup func(uintptr, string) *uintptr
	purego.RegisterLibFunc(&lookup, purego.RTLD_DEFAULT, "dlsym")
	pKey := lookup(cv, "kCVPixelBufferPixelFormatTypeKey")
	if pKey == nil || *pKey == 0 {
		return nil, errors.New("CoreVideo pixel format key unavailable")
	}
	r.pixelFormatKey = *pKey
	return r, nil
})

// ReadMP4Frames 使用 macOS AVAssetReader 离线硬解 MP4 视频轨，按 1-based 帧序号回调所需帧（免 ffmpeg）。
// wantIdx 为 nil 时回调全部帧；非空时只把命中的帧拷成 *image.RGBA 并回调，命中完毕后提前结束。
func ReadMP4Frames(mp4Path string, wantIdx map[int]bool, onFrame func(frameNum int, img *image.RGBA) error) error {
	if mp4Path == "" || onFrame == nil {
		return errors.New("invalid MP4 read arguments")
	}
	r, err := readerLibrary()
	if err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer r.pop(r.push())

	url := klass("NSURL").Send(sel("fileURLWithPath:"), ns(mp4Path))
	asset := klass("AVURLAsset").Send(sel("URLAssetWithURL:options:"), url, uintptr(0))
	if asset == 0 {
		return fmt.Errorf("could not open MP4 asset %s", mp4Path)
	}
	tracks := asset.Send(sel("tracksWithMediaType:"), ns("vide"))
	if tracks == 0 || tracks.Send(sel("count")) == 0 {
		return errors.New("MP4 contains no video track")
	}
	track := tracks.Send(sel("objectAtIndex:"), uintptr(0))

	var nsErr objc.ID
	reader := klass("AVAssetReader").Send(sel("alloc")).Send(sel("initWithAsset:error:"), asset, &nsErr)
	if reader == 0 {
		return errors.New("could not create AVAssetReader")
	}
	defer func() {
		if reader.Send(sel("status")) == 1 {
			reader.Send(sel("cancelReading"))
		}
		reader.Send(sel("release"))
	}()

	outDict := klass("NSMutableDictionary").Send(sel("dictionary"))
	// kCVPixelFormatType_32BGRA = 0x42475241
	outDict.Send(sel("setObject:forKey:"), number(0x42475241), objc.ID(r.pixelFormatKey))

	trackOut := klass("AVAssetReaderTrackOutput").Send(
		sel("assetReaderTrackOutputWithTrack:outputSettings:"),
		track, outDict,
	)
	if trackOut == 0 || !objc.Send[bool](reader, sel("canAddOutput:"), trackOut) {
		return errors.New("could not attach AVAssetReaderTrackOutput")
	}
	trackOut.Send(sel("setAlwaysCopiesSampleData:"), false)
	reader.Send(sel("addOutput:"), trackOut)

	if !r.flag(reader, sel("startReading")) {
		return errors.New("AVAssetReader failed to start reading")
	}

	remaining := len(wantIdx)
	frameNum := 0
	for {
		pool := r.push()
		sb := r.copyNextSample(trackOut, sel("copyNextSampleBuffer"))
		if sb == 0 {
			r.pop(pool)
			break
		}
		frameNum++
		need := wantIdx == nil || wantIdx[frameNum]
		var cbErr error
		if need {
			if pb := r.sampleImageBuf(sb); pb != 0 {
				img, cerr := r.copyPixelBufferRGBA(pb)
				if cerr != nil {
					cbErr = cerr
				} else {
					cbErr = onFrame(frameNum, img)
				}
			}
		}
		r.release(sb)
		r.pop(pool)
		if cbErr != nil {
			return cbErr
		}
		if wantIdx != nil && need {
			remaining--
			if remaining <= 0 {
				break
			}
		}
	}
	return nil
}

func (r *readerAPI) copyPixelBufferRGBA(pb uintptr) (*image.RGBA, error) {
	if rc := r.lock(pb, 1); rc != 0 {
		return nil, movieErr(rc)
	}
	defer r.unlock(pb, 1)
	w, h, stride := r.pixelWidth(pb), r.pixelHeight(pb), r.stride(pb)
	base := r.pixels(pb)
	if w <= 0 || h <= 0 || base == nil || stride < 4*w {
		return nil, errors.New("invalid decoded CVPixelBuffer")
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	src := plane{base, h, w, stride}
	dst := plane{&img.Pix[0], h, w, img.Stride}
	if rc := r.permute(&src, &dst, &[4]byte{2, 1, 0, 3}, 0); rc != 0 {
		return nil, movieErr(int32(rc))
	}
	runtime.KeepAlive(unsafe.Pointer(base))
	return img, nil
}
