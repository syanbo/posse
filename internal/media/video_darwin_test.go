//go:build darwin

package media

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"runtime"
	"structs"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
)

// audioStreamBasicDescription 对齐 CoreAudio 的 AudioStreamBasicDescription（40 字节）。
type audioStreamBasicDescription struct {
	_                structs.HostLayout
	SampleRate       float64
	FormatID         uint32
	FormatFlags      uint32
	BytesPerPacket   uint32
	FramesPerPacket  uint32
	BytesPerFrame    uint32
	ChannelsPerFrame uint32
	BitsPerChannel   uint32
	Reserved         uint32
}

// writeTestMP4 使用 macOS 原生 AVAssetWriter 动态生成真实 H.264 .mp4（可选写入静音 AAC 音轨），不依赖外部工具。
func writeTestMP4(t *testing.T, path string, w, h, frames, fps int, fill color.RGBA, withAudio bool) {
	t.Helper()
	if !loadVideoAPI() {
		t.Fatal("videoAPI unavailable")
	}
	os.Remove(path)

	av, err := purego.Dlopen("/System/Library/Frameworks/AVFoundation.framework/AVFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	avfAudio, err := purego.Dlopen("/System/Library/Frameworks/AVFAudio.framework/AVFAudio", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		avfAudio = av
	}
	cv, err := purego.Dlopen("/System/Library/Frameworks/CoreVideo.framework/CoreVideo", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	cm, err := purego.Dlopen("/System/Library/Frameworks/CoreMedia.framework/CoreMedia", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	word := func(lib uintptr, name string) objc.ID {
		p, err := purego.Dlsym(lib, name)
		if err != nil {
			t.Fatalf("dlsym %s: %v", name, err)
		}
		return objc.ID(**(**uintptr)(unsafe.Pointer(&p)))
	}
	var (
		cvCreate      func(uintptr, int, int, uint32, uintptr, *uintptr) int32
		cmAudioDesc   func(uintptr, *audioStreamBasicDescription, uintptr, uintptr, uintptr, uintptr, uintptr, *uintptr) int32
		cmBlockCreate func(uintptr, unsafe.Pointer, uintptr, uintptr, uintptr, uintptr, uintptr, uint32, *uintptr) int32
		cmBlockFill   func(byte, uintptr, uintptr, uintptr) int32
		cmAudioSample func(uintptr, uintptr, uintptr, int, cmTime, uintptr, *uintptr) int32
	)
	purego.RegisterLibFunc(&cvCreate, cv, "CVPixelBufferCreate")
	purego.RegisterLibFunc(&cmAudioDesc, cm, "CMAudioFormatDescriptionCreate")
	purego.RegisterLibFunc(&cmBlockCreate, cm, "CMBlockBufferCreateWithMemoryBlock")
	purego.RegisterLibFunc(&cmBlockFill, cm, "CMBlockBufferFillDataBytes")
	purego.RegisterLibFunc(&cmAudioSample, cm, "CMAudioSampleBufferCreateReadyWithPacketDescriptions")

	objcLib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := purego.Dlsym(objcLib, "objc_msgSend")
	if err != nil {
		t.Fatal(err)
	}
	var (
		sendWriterInit func(objc.ID, objc.SEL, objc.ID, objc.ID, *objc.ID) objc.ID
		sendInputInit  func(objc.ID, objc.SEL, objc.ID, objc.ID) objc.ID
		sendAppendPB   func(objc.ID, objc.SEL, uintptr, cmTime) bool
		sendAppendSB   func(objc.ID, objc.SEL, uintptr) bool
		sendFinish     func(objc.ID, objc.SEL, objc.Block)
	)
	purego.RegisterFunc(&sendWriterInit, msg)
	purego.RegisterFunc(&sendInputInit, msg)
	purego.RegisterFunc(&sendAppendPB, msg)
	purego.RegisterFunc(&sendAppendSB, msg)
	purego.RegisterFunc(&sendFinish, msg)

	done := make(chan struct{})
	var writeErr string

	videoPool(func() {
		v := &videoAPI
		clsWriter := objc.ID(objc.GetClass("AVAssetWriter"))
		clsInput := objc.ID(objc.GetClass("AVAssetWriterInput"))
		clsAdaptor := objc.ID(objc.GetClass("AVAssetWriterInputPixelBufferAdaptor"))

		url := v.sendObj(v.clsNSURL, v.selFileURL, nsString(path))
		var nsErr objc.ID
		writer := sendWriterInit(
			v.send0(clsWriter, v.selAlloc),
			objc.RegisterName("initWithURL:fileType:error:"),
			url,
			word(av, "AVFileTypeMPEG4"),
			&nsErr,
		)
		if writer == 0 {
			writeErr = "AVAssetWriter init failed"
			return
		}
		defer v.sendVoid(writer, v.selRelease)

		sKeys := [3]objc.ID{word(av, "AVVideoCodecKey"), word(av, "AVVideoWidthKey"), word(av, "AVVideoHeightKey")}
		sVals := [3]objc.ID{
			word(av, "AVVideoCodecTypeH264"),
			v.sendIntArg(v.clsNSNumber, v.selNumberInt, w),
			v.sendIntArg(v.clsNSNumber, v.selNumberInt, h),
		}
		settings := v.sendDictN(v.clsNSDict, v.selDictObjsKeysCount, unsafe.Pointer(&sVals[0]), unsafe.Pointer(&sKeys[0]), 3)
		runtime.KeepAlive(sKeys)
		runtime.KeepAlive(sVals)

		input := sendInputInit(
			v.send0(clsInput, v.selAlloc),
			objc.RegisterName("initWithMediaType:outputSettings:"),
			nsString("vide"),
			settings,
		)
		if input == 0 {
			writeErr = "AVAssetWriterInput init failed"
			return
		}
		defer v.sendVoid(input, v.selRelease)

		pKeys := [3]objc.ID{v.keyPBFormat, v.keyPBWidth, v.keyPBHeight}
		pVals := [3]objc.ID{
			v.sendUint32Arg(v.clsNSNumber, v.selNumberUint32, cvPixelFormat32BGRA),
			v.sendIntArg(v.clsNSNumber, v.selNumberInt, w),
			v.sendIntArg(v.clsNSNumber, v.selNumberInt, h),
		}
		pbAttrs := v.sendDictN(v.clsNSDict, v.selDictObjsKeysCount, unsafe.Pointer(&pVals[0]), unsafe.Pointer(&pKeys[0]), 3)
		runtime.KeepAlive(pKeys)
		runtime.KeepAlive(pVals)

		adaptor := v.sendObj2(
			v.send0(clsAdaptor, v.selAlloc),
			objc.RegisterName("initWithAssetWriterInput:sourcePixelBufferAttributes:"),
			input,
			pbAttrs,
		)
		if adaptor == 0 {
			writeErr = "AVAssetWriterInputPixelBufferAdaptor init failed"
			return
		}
		defer v.sendVoid(adaptor, v.selRelease)

		selAddInput := objc.RegisterName("addInput:")
		v.sendVoidObj(writer, selAddInput, input)

		var audioInput objc.ID
		if withAudio {
			const (
				kAudioFormatMPEG4AAC = 0x61616320
				sampleRate           = 44100
			)
			aKeys := [4]objc.ID{
				word(avfAudio, "AVFormatIDKey"),
				word(avfAudio, "AVSampleRateKey"),
				word(avfAudio, "AVNumberOfChannelsKey"),
				word(avfAudio, "AVEncoderBitRateKey"),
			}
			aVals := [4]objc.ID{
				v.sendUint32Arg(v.clsNSNumber, v.selNumberUint32, kAudioFormatMPEG4AAC),
				v.sendIntArg(v.clsNSNumber, v.selNumberInt, sampleRate),
				v.sendIntArg(v.clsNSNumber, v.selNumberInt, 1),
				v.sendIntArg(v.clsNSNumber, v.selNumberInt, 64000),
			}
			aSettings := v.sendDictN(v.clsNSDict, v.selDictObjsKeysCount, unsafe.Pointer(&aVals[0]), unsafe.Pointer(&aKeys[0]), 4)
			runtime.KeepAlive(aKeys)
			runtime.KeepAlive(aVals)

			audioInput = sendInputInit(
				v.send0(clsInput, v.selAlloc),
				objc.RegisterName("initWithMediaType:outputSettings:"),
				nsString("soun"),
				aSettings,
			)
			if audioInput == 0 {
				writeErr = "audio AVAssetWriterInput init failed"
				return
			}
			defer v.sendVoid(audioInput, v.selRelease)
			v.sendVoidObj(writer, selAddInput, audioInput)
		}

		if !v.sendBoolRet(writer, objc.RegisterName("startWriting")) {
			writeErr = "AVAssetWriter startWriting failed"
			return
		}
		v.sendVoidCMTime(writer, objc.RegisterName("startSessionAtSourceTime:"), cmTimeZero)

		selReady := objc.RegisterName("isReadyForMoreMediaData")
		selAppend := objc.RegisterName("appendPixelBuffer:withPresentationTime:")
		selAppendSB := objc.RegisterName("appendSampleBuffer:")
		selMarkFin := objc.RegisterName("markAsFinished")

		const (
			kAudioFormatLinearPCM = 0x6C70636D
			kLinearPCMFlags       = 12 // signed integer | packed
			sampleRate            = 44100
			chunkSamples          = 1024
			kAssureMemoryNow      = 1
		)
		var fmtDesc uintptr
		totalSamples := 0
		if audioInput != 0 {
			asbd := audioStreamBasicDescription{
				SampleRate:       sampleRate,
				FormatID:         kAudioFormatLinearPCM,
				FormatFlags:      kLinearPCMFlags,
				BytesPerPacket:   2,
				FramesPerPacket:  1,
				BytesPerFrame:    2,
				ChannelsPerFrame: 1,
				BitsPerChannel:   16,
			}
			if rc := cmAudioDesc(0, &asbd, 0, 0, 0, 0, 0, &fmtDesc); rc != 0 || fmtDesc == 0 {
				writeErr = "CMAudioFormatDescriptionCreate failed"
				return
			}
			defer v.cfRelease(fmtDesc)
			totalSamples = max(frames*sampleRate/fps, chunkSamples)
		}

		// 音视频轨交错写入，避免多秒视频塞满 AVAssetWriter 的交错缓冲导致 isReadyForMoreMediaData 永不就绪。
		vIdx, aWritten := 0, 0
		vDone, aDone := false, audioInput == 0
		deadline := time.Now().Add(15 * time.Second)
		for !vDone || !aDone {
			if time.Now().After(deadline) {
				writeErr = "AVAssetWriter write timed out"
				return
			}
			vSec := float64(vIdx) / float64(fps)
			aSec := float64(aWritten) / float64(sampleRate)
			progressed := false
			if !vDone && (aDone || vSec <= aSec) && v.sendBoolRet(input, selReady) {
				var pb uintptr
				if rc := cvCreate(0, w, h, cvPixelFormat32BGRA, 0, &pb); rc != 0 || pb == 0 {
					writeErr = "CVPixelBufferCreate failed"
					return
				}
				v.cvLock(pb, 0)
				base := v.cvBaseAddr(pb)
				bpr := v.cvBPR(pb)
				for y := range h {
					row := unsafe.Slice((*byte)(unsafe.Add(base, y*bpr)), w*4)
					for x := 0; x < w*4; x += 4 {
						row[x] = fill.B
						row[x+1] = fill.G
						row[x+2] = fill.R
						row[x+3] = fill.A
					}
				}
				v.cvUnlock(pb, 0)
				pts := cmTime{Value: int64(vIdx), Timescale: int32(fps), Flags: cmTimeValid}
				ok := sendAppendPB(adaptor, selAppend, pb, pts)
				v.cfRelease(pb)
				if !ok {
					writeErr = "appendPixelBuffer failed"
					return
				}
				vIdx++
				if vIdx >= frames {
					v.sendVoid(input, selMarkFin)
					vDone = true
				}
				progressed = true
			}
			if !aDone && (vDone || aSec <= vSec) && v.sendBoolRet(audioInput, selReady) {
				n := min(chunkSamples, totalSamples-aWritten)
				var block uintptr
				nBytes := uintptr(n * 2)
				if rc := cmBlockCreate(0, nil, nBytes, 0, 0, 0, nBytes, kAssureMemoryNow, &block); rc != 0 || block == 0 {
					writeErr = "CMBlockBufferCreateWithMemoryBlock failed"
					return
				}
				cmBlockFill(0, block, 0, nBytes)
				var sb uintptr
				pts := cmTime{Value: int64(aWritten), Timescale: sampleRate, Flags: cmTimeValid}
				rc := cmAudioSample(0, block, fmtDesc, n, pts, 0, &sb)
				v.cfRelease(block)
				if rc != 0 || sb == 0 {
					writeErr = "CMAudioSampleBufferCreateReadyWithPacketDescriptions failed"
					return
				}
				ok := sendAppendSB(audioInput, selAppendSB, sb)
				v.cfRelease(sb)
				if !ok {
					writeErr = "audio appendSampleBuffer failed"
					return
				}
				aWritten += n
				if aWritten >= totalSamples {
					v.sendVoid(audioInput, selMarkFin)
					aDone = true
				}
				progressed = true
			}
			if !progressed {
				time.Sleep(time.Millisecond)
			}
		}

		blk := objc.NewBlock(func(objc.Block) { close(done) })
		defer blk.Release()
		sendFinish(writer, objc.RegisterName("finishWritingWithCompletionHandler:"), blk)
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			writeErr = "finishWriting timed out"
			return
		}
		if st := v.sendIntRet(writer, v.selStatus); st != 2 {
			writeErr = "AVAssetWriter did not complete"
		}
	})
	if writeErr != "" {
		t.Fatal(writeErr)
	}
}

// rotateMP490 把 MP4 中视频轨 tkhd 盒子的变换矩阵原地改为顺时针 90° 旋转。
func rotateMP490(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	idx := bytes.Index(raw, []byte("tkhd"))
	if idx < 4 || idx+4 >= len(raw) {
		t.Fatal("tkhd box not found")
	}
	ver := raw[idx+4]
	// box header(4 after 'tkhd') + version/flags(4) + times/trackID/duration + reserved/layer/alt/vol/reserved(16)
	matOff := idx + 4 + 4 + 20 + 16
	if ver == 1 {
		matOff = idx + 4 + 4 + 32 + 16
	}
	if matOff+36 > len(raw) {
		t.Fatal("tkhd matrix out of bounds")
	}
	// 顺时针 90°：a=0, b=1, u=0, c=-1, d=0, v=0, tx=0, ty=0, w=1
	rot := [9]uint32{0, 0x00010000, 0, 0xFFFF0000, 0, 0, 0, 0, 0x40000000}
	for i, val := range rot {
		binary.BigEndian.PutUint32(raw[matOff+i*4:], val)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestProbeVideoLandscapeAndRotated(t *testing.T) {
	dir := t.TempDir()
	land := filepath.Join(dir, "landscape.mp4")
	// 160x90、15fps、18 帧 ≈ 1.2s，纯陶土色便于核对首帧像素
	want := color.RGBA{R: 217, G: 119, B: 87, A: 255}
	writeTestMP4(t, land, 160, 90, 18, 15, want, false)

	info, frame, err := ProbeVideo(land, 4<<20)
	if err != nil {
		t.Fatalf("ProbeVideo(landscape): %v", err)
	}
	if info.Size != image.Pt(160, 90) {
		t.Fatalf("landscape Size = %v, want (160,90)", info.Size)
	}
	if info.Frame != image.Pt(160, 90) {
		t.Fatalf("landscape Frame = %v, want (160,90)", info.Frame)
	}
	if info.Format != "MP4" {
		t.Fatalf("Format = %q, want MP4", info.Format)
	}
	if info.HasAudio {
		t.Fatal("video-only clip reported HasAudio=true")
	}
	if info.Duration < 1000*time.Millisecond || info.Duration > 1500*time.Millisecond {
		t.Fatalf("Duration = %v, want ~1.2s", info.Duration)
	}
	if frame == nil || frame.Bounds().Size() != info.Frame {
		t.Fatalf("frame bounds = %v, want %v", frame.Bounds(), info.Frame)
	}
	got := frame.RGBAAt(80, 45)
	diff := func(a, b uint8) int {
		if a > b {
			return int(a - b)
		}
		return int(b - a)
	}
	if diff(got.R, want.R) > 30 || diff(got.G, want.G) > 30 || diff(got.B, want.B) > 30 || got.A != 255 {
		t.Fatalf("first frame center pixel = %v, want ~%v", got, want)
	}

	// 验证 maxPixels 等比缩小并对齐偶数且 >=2
	scaledInfo, scaledFrame, err := ProbeVideo(land, 4000)
	if err != nil {
		t.Fatalf("ProbeVideo(scaled): %v", err)
	}
	if scaledInfo.Size != image.Pt(160, 90) {
		t.Fatalf("scaled Size = %v, want (160,90)", scaledInfo.Size)
	}
	if scaledInfo.Frame.X*scaledInfo.Frame.Y > 4000 || scaledInfo.Frame.X%2 != 0 || scaledInfo.Frame.Y%2 != 0 || scaledInfo.Frame.X < 2 || scaledInfo.Frame.Y < 2 {
		t.Fatalf("scaled Frame = %v", scaledInfo.Frame)
	}
	if scaledFrame.Bounds().Size() != scaledInfo.Frame {
		t.Fatalf("scaled frame bounds = %v, want %v", scaledFrame.Bounds(), scaledInfo.Frame)
	}

	// 90° 旋转后的竖屏视频：编码 160x90 -> 扶正显示应为 90x160
	port := filepath.Join(dir, "portrait.mp4")
	rotateMP490(t, land, port)
	pInfo, pFrame, err := ProbeVideo(port, 4<<20)
	if err != nil {
		t.Fatalf("ProbeVideo(portrait): %v", err)
	}
	if pInfo.Size != image.Pt(90, 160) || pInfo.Frame != image.Pt(90, 160) {
		t.Fatalf("portrait Size=%v Frame=%v, want (90,160)", pInfo.Size, pInfo.Frame)
	}
	if pFrame.Bounds().Size() != image.Pt(90, 160) {
		t.Fatalf("portrait frame bounds = %v, want (90,160)", pFrame.Bounds())
	}
}

func TestProbeVideoAudioTrack(t *testing.T) {
	out := filepath.Join(t.TempDir(), "with-audio.mp4")
	writeTestMP4(t, out, 128, 72, 10, 10, color.RGBA{R: 51, G: 102, B: 153, A: 255}, true)
	info, _, err := ProbeVideo(out, 4<<20)
	if err != nil {
		t.Fatalf("ProbeVideo(with-audio): %v", err)
	}
	if !info.HasAudio {
		t.Fatal("expected HasAudio=true for video with audio track")
	}
}

func TestProbeVideoErrors(t *testing.T) {
	dir := t.TempDir()
	// 不存在路径保留 os.IsNotExist
	if _, _, err := ProbeVideo(filepath.Join(dir, "missing.mp4"), 4<<20); !os.IsNotExist(err) {
		t.Fatalf("missing path err = %v, want os.IsNotExist", err)
	}
	// 目录报错
	if _, _, err := ProbeVideo(dir, 4<<20); err == nil {
		t.Fatal("directory should fail")
	}
	// 非视频 / 假 .webm 返回 ErrUnsupportedVideo
	fakeWebm := filepath.Join(dir, "fake.webm")
	if err := os.WriteFile(fakeWebm, []byte("not a valid webm stream"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ProbeVideo(fakeWebm, 4<<20); !errors.Is(err, ErrUnsupportedVideo) {
		t.Fatalf("fake webm err = %v, want ErrUnsupportedVideo", err)
	}
}

func TestOpenVideoSessionLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "clip.mp4")
	writeTestMP4(t, path, 160, 90, 15, 15, color.RGBA{R: 80, G: 160, B: 220, A: 255}, false)

	s, err := OpenVideoSession(path, image.Pt(160, 90))
	if err != nil {
		t.Fatalf("OpenVideoSession: %v", err)
	}
	defer s.Close()

	s.SetMuted(true)
	if !s.Muted() {
		t.Fatal("expected Muted()=true after SetMuted(true)")
	}
	s.SetMuted(false)
	if s.Muted() {
		t.Fatal("expected Muted()=false after SetMuted(false)")
	}
	s.Seek(200 * time.Millisecond)
	s.Play(1.25)
	s.Pause()
	_, _, ended, failed := s.Position(time.Second, false)
	if ended || failed {
		t.Fatalf("Position unexpected ended=%v failed=%v", ended, failed)
	}
	// 重复 Close 安全
	s.Close()
	s.Close()
}
