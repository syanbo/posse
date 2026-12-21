package devicemedia

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// MP4TimeScale 是离线直通 MP4 轨道使用的统一时基（90kHz）。
const MP4TimeScale int32 = 90000

// H264Sample 描述单帧 H.264 AVCC 压缩样本（4 字节长度前缀，不含 SPS/PPS）。
type H264Sample struct {
	AVCC       []byte
	PTSUs      int64 // 相对本段首帧的微秒时间戳（从 0 起）
	DurationUs int64 // 本帧持续时长（微秒，> 0）
	KeyFrame   bool
}

// MuxH264Result 返回离线直通封装后的实际分辨率与轨道统计。
type MuxH264Result struct {
	Width        int
	Height       int
	Frames       int
	DurationMs   int64
	TimeScale    int32
	QuantizedPTS []int64 // 每帧在 MP4 时基下量化后的毫秒时间戳（供 manifest 对齐）
}

type h264Dims struct{ Width, Height int32 }

type passthroughAPI struct {
	*movieAPI
	newH264Format func(uintptr, int, **byte, *int, int32, *uintptr) int32
	dimensions    func(uintptr) h264Dims
	attachments   func(uintptr, uint8) uintptr
	arrayGet      func(uintptr, int) uintptr
	dictSet       func(uintptr, uintptr, uintptr)
	notSyncKey    uintptr
	cfTrue        uintptr
}

var passthroughLibrary = sync.OnceValues(func() (*passthroughAPI, error) {
	base, err := movieLibrary()
	if err != nil {
		return nil, err
	}
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	cm, err := purego.Dlopen("/System/Library/Frameworks/CoreMedia.framework/CoreMedia", purego.RTLD_LAZY|purego.RTLD_LOCAL)
	if err != nil {
		return nil, err
	}
	p := &passthroughAPI{movieAPI: base}
	purego.RegisterLibFunc(&p.newH264Format, cm, "CMVideoFormatDescriptionCreateFromH264ParameterSets")
	purego.RegisterLibFunc(&p.dimensions, cm, "CMVideoFormatDescriptionGetDimensions")
	purego.RegisterLibFunc(&p.attachments, cm, "CMSampleBufferGetSampleAttachmentsArray")
	purego.RegisterLibFunc(&p.arrayGet, cf, "CFArrayGetValueAtIndex")
	purego.RegisterLibFunc(&p.dictSet, cf, "CFDictionarySetValue")

	var lookup func(uintptr, string) *uintptr
	purego.RegisterLibFunc(&lookup, purego.RTLD_DEFAULT, "dlsym")
	notSync := lookup(cm, "kCMSampleAttachmentKey_NotSync")
	cfTrue := lookup(cf, "kCFBooleanTrue")
	if notSync == nil || *notSync == 0 || cfTrue == nil || *cfTrue == 0 {
		return nil, errors.New("CoreMedia H.264 passthrough symbols unavailable")
	}
	p.notSyncKey = *notSync
	p.cfTrue = *cfTrue
	return p, nil
})

func usToMP4Ticks(us int64) int64 {
	if us <= 0 {
		return 0
	}
	return (us*int64(MP4TimeScale) + 500000) / 1000000
}

// MuxH264MP4 将同一参数集的一段 H.264 AVCC 样本离线直通封装为标准 .mp4（零重编码、零背压丢帧）。
func MuxH264MP4(dstPath string, sps, pps []byte, samples []H264Sample) (MuxH264Result, error) {
	if dstPath == "" || len(sps) == 0 || len(pps) == 0 || len(samples) == 0 {
		return MuxH264Result{}, errors.New("invalid H.264 passthrough mux input")
	}
	a, err := passthroughLibrary()
	if err != nil {
		return MuxH264Result{}, err
	}
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return MuxH264Result{}, err
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(dstPath), ".posse-mux-")
	if err != nil {
		return MuxH264Result{}, err
	}
	defer os.RemoveAll(tmpDir)
	stage := filepath.Join(tmpDir, "out.mp4")

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer a.pop(a.push())

	sets := [2]*byte{&sps[0], &pps[0]}
	sizes := [2]int{len(sps), len(pps)}
	var fmtDesc uintptr
	if rc := a.newH264Format(0, len(sets), &sets[0], &sizes[0], 4, &fmtDesc); rc != 0 || fmtDesc == 0 {
		return MuxH264Result{}, fmt.Errorf("create H.264 format description: %d", rc)
	}
	defer a.release(fmtDesc)
	runtime.KeepAlive(sps)
	runtime.KeepAlive(pps)

	dims := a.dimensions(fmtDesc)
	if dims.Width <= 0 || dims.Height <= 0 || dims.Width > 8192 || dims.Height > 8192 {
		return MuxH264Result{}, fmt.Errorf("invalid H.264 dimensions %dx%d", dims.Width, dims.Height)
	}

	url := klass("NSURL").Send(sel("fileURLWithPath:"), ns(stage))
	var nsErr objc.ID
	writer := klass("AVAssetWriter").Send(sel("alloc")).Send(sel("initWithURL:fileType:error:"), url, ns("public.mpeg-4"), &nsErr)
	if writer == 0 {
		return MuxH264Result{}, errors.New("could not create MP4 asset writer")
	}
	completed := false
	defer func() {
		if !completed && writer.Send(sel("status")) == 1 {
			writer.Send(sel("cancelWriting"))
		}
		writer.Send(sel("release"))
	}()

	writerErr := func() error {
		e := writer.Send(sel("error"))
		if e != 0 {
			return fmt.Errorf("MP4 writer error %d", int(e.Send(sel("code"))))
		}
		return errors.New("MP4 asset writer failed")
	}

	// outputSettings 传 0 (nil) 走直通封装；addInput 前先判 canAddInput 杜绝 ObjC 异常。
	videoIn := klass("AVAssetWriterInput").Send(
		sel("assetWriterInputWithMediaType:outputSettings:sourceFormatHint:"),
		ns("vide"), objc.ID(0), fmtDesc,
	)
	if videoIn == 0 || !objc.Send[bool](writer, sel("canAddInput:"), videoIn) {
		return MuxH264Result{}, writerErr()
	}
	videoIn.Send(sel("setExpectsMediaDataInRealTime:"), false)
	videoIn.Send(sel("setMediaTimeScale:"), MP4TimeScale)
	writer.Send(sel("addInput:"), videoIn)

	if !a.flag(writer, sel("startWriting")) {
		return MuxH264Result{}, writerErr()
	}
	a.setTime(writer, sel("startSessionAtSourceTime:"), stamp(0, MP4TimeScale))

	waitReady := func() error {
		deadline := time.Now().Add(10 * time.Second)
		for !a.flag(videoIn, sel("isReadyForMoreMediaData")) {
			if writer.Send(sel("status")) != 1 {
				return writerErr()
			}
			if time.Now().After(deadline) {
				return errors.New("MP4 writer readiness timed out")
			}
			time.Sleep(time.Millisecond)
		}
		return nil
	}

	quantizedMs := make([]int64, 0, len(samples))
	var lastPTS int64 = -1
	var endPTS int64
	written := 0
	for i, s := range samples {
		if len(s.AVCC) == 0 {
			continue
		}
		if err := waitReady(); err != nil {
			return MuxH264Result{}, err
		}
		ptsTicks := usToMP4Ticks(s.PTSUs)
		if i == 0 {
			ptsTicks = 0
		} else if ptsTicks <= lastPTS {
			ptsTicks = lastPTS + 1
		}
		durTicks := usToMP4Ticks(s.DurationUs)
		if durTicks <= 0 {
			durTicks = 1
		}
		if err := a.appendH264Sample(videoIn, fmtDesc, s.AVCC, ptsTicks, durTicks, s.KeyFrame); err != nil {
			return MuxH264Result{}, err
		}
		lastPTS = ptsTicks
		endPTS = ptsTicks + durTicks
		quantizedMs = append(quantizedMs, (ptsTicks*1000+int64(MP4TimeScale)/2)/int64(MP4TimeScale))
		written++
	}
	if written == 0 {
		return MuxH264Result{}, errors.New("no valid H.264 video frames to mux")
	}
	if endPTS <= lastPTS {
		endPTS = lastPTS + 1
	}

	a.setTime(writer, sel("endSessionAtSourceTime:"), stamp(endPTS, MP4TimeScale))
	videoIn.Send(sel("markAsFinished"))

	done := make(chan struct{})
	block := objc.NewBlock(func(objc.Block) { close(done) })
	writer.Send(sel("finishWritingWithCompletionHandler:"), uintptr(block))
	block.Release()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		return MuxH264Result{}, writerErr()
	}
	if writer.Send(sel("status")) != 2 {
		return MuxH264Result{}, writerErr()
	}
	completed = true

	if err := os.Rename(stage, dstPath); err != nil {
		return MuxH264Result{}, err
	}
	return MuxH264Result{
		Width:        int(dims.Width),
		Height:       int(dims.Height),
		Frames:       written,
		DurationMs:   (endPTS*1000 + int64(MP4TimeScale)/2) / int64(MP4TimeScale),
		TimeScale:    MP4TimeScale,
		QuantizedPTS: quantizedMs,
	}, nil
}

func (a *passthroughAPI) appendH264Sample(videoIn objc.ID, fmtDesc uintptr, avcc []byte, ptsTicks, durTicks int64, isKey bool) error {
	defer a.pop(a.push())
	n := len(avcc)
	var block, sb uintptr
	if rc := a.newBlock(0, 0, n, 0, 0, 0, n, 0, &block); rc != 0 {
		return movieErr(rc)
	}
	defer a.release(block)
	if rc := a.copyBlock(&avcc[0], block, 0, n); rc != 0 {
		return movieErr(rc)
	}
	runtime.KeepAlive(avcc)

	pts := stamp(ptsTicks, MP4TimeScale)
	ti := timing{
		Duration: stamp(durTicks, MP4TimeScale),
		PTS:      pts,
		DTS:      pts,
	}
	sampleSize := n
	if rc := a.newSample(0, block, fmtDesc, 1, 1, &ti, 1, &sampleSize, &sb); rc != 0 {
		return movieErr(rc)
	}
	defer a.release(sb)

	if !isKey {
		// 非关键帧显式标记 NotSync，让 MP4 生成准确的 stss 同步样本表，避免播放器拖动花屏。
		if arr := a.attachments(sb, 1); arr != 0 {
			if dict := a.arrayGet(arr, 0); dict != 0 {
				a.dictSet(dict, a.notSyncKey, a.cfTrue)
			}
		}
	}
	if !a.addSample(videoIn, sel("appendSampleBuffer:"), sb) {
		return errors.New("append H.264 sample buffer failed")
	}
	return nil
}
