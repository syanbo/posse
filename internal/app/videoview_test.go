//go:build darwin

package app

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"structs"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/files"
	"posse/internal/media"
	"posse/internal/rpc"
	"posse/internal/skills"
)

type testCMTime struct {
	_         structs.HostLayout
	Value     int64
	Timescale int32
	Flags     uint32
	Epoch     int64
}

type testASBD struct {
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

// writeSampleMP4 使用 macOS 原生 AVAssetWriter 生成真实 H.264 .mp4（可选写入静音 AAC 音轨），不依赖外部 ffmpeg。
func writeSampleMP4(t *testing.T, path string, withAudio bool, durationSec int) {
	t.Helper()
	os.Remove(path)

	const (
		w                    = 320
		h                    = 180
		fps                  = 5
		cvPixelFormat32BGRA  = 0x42475241
		kAudioFormatMPEG4AAC = 0x61616320
		kAudioFormatLPCM     = 0x6C70636D
		kLinearPCMFlags      = 12
		sampleRate           = 44100
		chunkSamples         = 1024
		kAssureMemoryNow     = 1
	)
	frames := max(durationSec*fps, 1)

	objcLib, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	_, err = purego.Dlopen("/System/Library/Frameworks/Foundation.framework/Foundation", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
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
	msg, err := purego.Dlsym(objcLib, "objc_msgSend")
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
		poolPush      func() uintptr
		poolPop       func(uintptr)
		cfRelease     func(uintptr)
		cvCreate      func(uintptr, int, int, uint32, uintptr, *uintptr) int32
		cvLock        func(uintptr, uint64) int32
		cvUnlock      func(uintptr, uint64) int32
		cvBaseAddr    func(uintptr) unsafe.Pointer
		cvBPR         func(uintptr) int
		cmAudioDesc   func(uintptr, *testASBD, uintptr, uintptr, uintptr, uintptr, uintptr, *uintptr) int32
		cmBlockCreate func(uintptr, unsafe.Pointer, uintptr, uintptr, uintptr, uintptr, uintptr, uint32, *uintptr) int32
		cmBlockFill   func(byte, uintptr, uintptr, uintptr) int32
		cmAudioSample func(uintptr, uintptr, uintptr, int, testCMTime, uintptr, *uintptr) int32

		send0          func(objc.ID, objc.SEL) objc.ID
		sendVoid       func(objc.ID, objc.SEL)
		sendObj        func(objc.ID, objc.SEL, objc.ID) objc.ID
		sendVoidObj    func(objc.ID, objc.SEL, objc.ID)
		sendObj2       func(objc.ID, objc.SEL, objc.ID, objc.ID) objc.ID
		sendPtr        func(objc.ID, objc.SEL, unsafe.Pointer) objc.ID
		sendBoolRet    func(objc.ID, objc.SEL) bool
		sendIntRet     func(objc.ID, objc.SEL) int
		sendIntArg     func(objc.ID, objc.SEL, int) objc.ID
		sendUint32Arg  func(objc.ID, objc.SEL, uint32) objc.ID
		sendDictN      func(objc.ID, objc.SEL, unsafe.Pointer, unsafe.Pointer, int) objc.ID
		sendVoidCMTime func(objc.ID, objc.SEL, testCMTime)
		sendWriterInit func(objc.ID, objc.SEL, objc.ID, objc.ID, *objc.ID) objc.ID
		sendInputInit  func(objc.ID, objc.SEL, objc.ID, objc.ID) objc.ID
		sendAppendPB   func(objc.ID, objc.SEL, uintptr, testCMTime) bool
		sendAppendSB   func(objc.ID, objc.SEL, uintptr) bool
		sendFinish     func(objc.ID, objc.SEL, objc.Block)
	)
	purego.RegisterLibFunc(&poolPush, objcLib, "objc_autoreleasePoolPush")
	purego.RegisterLibFunc(&poolPop, objcLib, "objc_autoreleasePoolPop")
	purego.RegisterLibFunc(&cfRelease, cf, "CFRelease")
	purego.RegisterLibFunc(&cvCreate, cv, "CVPixelBufferCreate")
	purego.RegisterLibFunc(&cvLock, cv, "CVPixelBufferLockBaseAddress")
	purego.RegisterLibFunc(&cvUnlock, cv, "CVPixelBufferUnlockBaseAddress")
	purego.RegisterLibFunc(&cvBaseAddr, cv, "CVPixelBufferGetBaseAddress")
	purego.RegisterLibFunc(&cvBPR, cv, "CVPixelBufferGetBytesPerRow")
	purego.RegisterLibFunc(&cmAudioDesc, cm, "CMAudioFormatDescriptionCreate")
	purego.RegisterLibFunc(&cmBlockCreate, cm, "CMBlockBufferCreateWithMemoryBlock")
	purego.RegisterLibFunc(&cmBlockFill, cm, "CMBlockBufferFillDataBytes")
	purego.RegisterLibFunc(&cmAudioSample, cm, "CMAudioSampleBufferCreateReadyWithPacketDescriptions")

	purego.RegisterFunc(&send0, msg)
	purego.RegisterFunc(&sendVoid, msg)
	purego.RegisterFunc(&sendObj, msg)
	purego.RegisterFunc(&sendVoidObj, msg)
	purego.RegisterFunc(&sendObj2, msg)
	purego.RegisterFunc(&sendPtr, msg)
	purego.RegisterFunc(&sendBoolRet, msg)
	purego.RegisterFunc(&sendIntRet, msg)
	purego.RegisterFunc(&sendIntArg, msg)
	purego.RegisterFunc(&sendUint32Arg, msg)
	purego.RegisterFunc(&sendDictN, msg)
	purego.RegisterFunc(&sendVoidCMTime, msg)
	purego.RegisterFunc(&sendWriterInit, msg)
	purego.RegisterFunc(&sendInputInit, msg)
	purego.RegisterFunc(&sendAppendPB, msg)
	purego.RegisterFunc(&sendAppendSB, msg)
	purego.RegisterFunc(&sendFinish, msg)

	clsNSURL := objc.ID(objc.GetClass("NSURL"))
	clsNSString := objc.ID(objc.GetClass("NSString"))
	clsNSNumber := objc.ID(objc.GetClass("NSNumber"))
	clsNSDict := objc.ID(objc.GetClass("NSDictionary"))
	clsWriter := objc.ID(objc.GetClass("AVAssetWriter"))
	clsInput := objc.ID(objc.GetClass("AVAssetWriterInput"))
	clsAdaptor := objc.ID(objc.GetClass("AVAssetWriterInputPixelBufferAdaptor"))

	selAlloc := objc.RegisterName("alloc")
	selRelease := objc.RegisterName("release")
	selStringUTF8 := objc.RegisterName("stringWithUTF8String:")
	selNumberInt := objc.RegisterName("numberWithInt:")
	selNumberUint32 := objc.RegisterName("numberWithUnsignedInt:")
	selDictN := objc.RegisterName("dictionaryWithObjects:forKeys:count:")

	nsStr := func(s string) objc.ID {
		b := append([]byte(s), 0)
		id := sendPtr(clsNSString, selStringUTF8, unsafe.Pointer(&b[0]))
		runtime.KeepAlive(b)
		return id
	}

	done := make(chan struct{})
	var writeErr string

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pool := poolPush()
	defer poolPop(pool)

	url := sendObj(clsNSURL, objc.RegisterName("fileURLWithPath:"), nsStr(path))
	var nsErr objc.ID
	writer := sendWriterInit(
		send0(clsWriter, selAlloc),
		objc.RegisterName("initWithURL:fileType:error:"),
		url,
		word(av, "AVFileTypeMPEG4"),
		&nsErr,
	)
	if writer == 0 {
		t.Fatal("AVAssetWriter init failed")
	}
	defer sendVoid(writer, selRelease)

	sKeys := [3]objc.ID{word(av, "AVVideoCodecKey"), word(av, "AVVideoWidthKey"), word(av, "AVVideoHeightKey")}
	sVals := [3]objc.ID{
		word(av, "AVVideoCodecTypeH264"),
		sendIntArg(clsNSNumber, selNumberInt, w),
		sendIntArg(clsNSNumber, selNumberInt, h),
	}
	vSettings := sendDictN(clsNSDict, selDictN, unsafe.Pointer(&sVals[0]), unsafe.Pointer(&sKeys[0]), 3)
	runtime.KeepAlive(sKeys)
	runtime.KeepAlive(sVals)

	vInput := sendInputInit(
		send0(clsInput, selAlloc),
		objc.RegisterName("initWithMediaType:outputSettings:"),
		nsStr("vide"),
		vSettings,
	)
	if vInput == 0 {
		t.Fatal("video AVAssetWriterInput init failed")
	}
	defer sendVoid(vInput, selRelease)

	pKeys := [3]objc.ID{
		word(cv, "kCVPixelBufferPixelFormatTypeKey"),
		word(cv, "kCVPixelBufferWidthKey"),
		word(cv, "kCVPixelBufferHeightKey"),
	}
	pVals := [3]objc.ID{
		sendUint32Arg(clsNSNumber, selNumberUint32, cvPixelFormat32BGRA),
		sendIntArg(clsNSNumber, selNumberInt, w),
		sendIntArg(clsNSNumber, selNumberInt, h),
	}
	pbAttrs := sendDictN(clsNSDict, selDictN, unsafe.Pointer(&pVals[0]), unsafe.Pointer(&pKeys[0]), 3)
	runtime.KeepAlive(pKeys)
	runtime.KeepAlive(pVals)

	adaptor := sendObj2(
		send0(clsAdaptor, selAlloc),
		objc.RegisterName("initWithAssetWriterInput:sourcePixelBufferAttributes:"),
		vInput,
		pbAttrs,
	)
	if adaptor == 0 {
		t.Fatal("AVAssetWriterInputPixelBufferAdaptor init failed")
	}
	defer sendVoid(adaptor, selRelease)

	selAddInput := objc.RegisterName("addInput:")
	sendVoidObj(writer, selAddInput, vInput)

	var aInput objc.ID
	if withAudio {
		aKeys := [4]objc.ID{
			word(avfAudio, "AVFormatIDKey"),
			word(avfAudio, "AVSampleRateKey"),
			word(avfAudio, "AVNumberOfChannelsKey"),
			word(avfAudio, "AVEncoderBitRateKey"),
		}
		aVals := [4]objc.ID{
			sendUint32Arg(clsNSNumber, selNumberUint32, kAudioFormatMPEG4AAC),
			sendIntArg(clsNSNumber, selNumberInt, sampleRate),
			sendIntArg(clsNSNumber, selNumberInt, 1),
			sendIntArg(clsNSNumber, selNumberInt, 64000),
		}
		aSettings := sendDictN(clsNSDict, selDictN, unsafe.Pointer(&aVals[0]), unsafe.Pointer(&aKeys[0]), 4)
		runtime.KeepAlive(aKeys)
		runtime.KeepAlive(aVals)

		aInput = sendInputInit(
			send0(clsInput, selAlloc),
			objc.RegisterName("initWithMediaType:outputSettings:"),
			nsStr("soun"),
			aSettings,
		)
		if aInput == 0 {
			t.Fatal("audio AVAssetWriterInput init failed")
		}
		defer sendVoid(aInput, selRelease)
		sendVoidObj(writer, selAddInput, aInput)
	}

	if !sendBoolRet(writer, objc.RegisterName("startWriting")) {
		t.Fatal("AVAssetWriter startWriting failed")
	}
	sendVoidCMTime(writer, objc.RegisterName("startSessionAtSourceTime:"), testCMTime{Value: 0, Timescale: 1, Flags: 1})

	selReady := objc.RegisterName("isReadyForMoreMediaData")
	selAppendPB := objc.RegisterName("appendPixelBuffer:withPresentationTime:")
	selAppendSB := objc.RegisterName("appendSampleBuffer:")
	selMarkFin := objc.RegisterName("markAsFinished")

	var fmtDesc uintptr
	totalSamples := 0
	if aInput != 0 {
		asbd := testASBD{
			SampleRate:       sampleRate,
			FormatID:         kAudioFormatLPCM,
			FormatFlags:      kLinearPCMFlags,
			BytesPerPacket:   2,
			FramesPerPacket:  1,
			BytesPerFrame:    2,
			ChannelsPerFrame: 1,
			BitsPerChannel:   16,
		}
		if rc := cmAudioDesc(0, &asbd, 0, 0, 0, 0, 0, &fmtDesc); rc != 0 || fmtDesc == 0 {
			t.Fatal("CMAudioFormatDescriptionCreate failed")
		}
		defer cfRelease(fmtDesc)
		totalSamples = max(durationSec*sampleRate, chunkSamples)
	}

	// 音视频轨交错写入，防止多秒合成时填满 AVAssetWriter 的交错缓冲；
	// 优先喂滞后轨，若滞后轨暂未就绪则允许另一条已就绪轨先写，避免 AVAssetWriter 内部缓冲互等死锁。
	vIdx, aWritten := 0, 0
	vDone, aDone := false, aInput == 0
	selStatus := objc.RegisterName("status")
	deadline := time.Now().Add(45 * time.Second)
	for !vDone || !aDone {
		if time.Now().After(deadline) {
			t.Fatalf("AVAssetWriter write timed out (vIdx=%d/%d aWritten=%d/%d status=%d)", vIdx, frames, aWritten, totalSamples, sendIntRet(writer, selStatus))
		}
		if st := sendIntRet(writer, selStatus); st == 3 || st == 4 {
			t.Fatalf("AVAssetWriter aborted with status %d", st)
		}
		vSec := float64(vIdx) / float64(fps)
		aSec := float64(aWritten) / float64(sampleRate)
		vReady := !vDone && sendBoolRet(vInput, selReady)
		aReady := !aDone && sendBoolRet(aInput, selReady)
		progressed := false
		if vReady && (aDone || vSec <= aSec || !aReady) {
			var pb uintptr
			if rc := cvCreate(0, w, h, cvPixelFormat32BGRA, 0, &pb); rc != 0 || pb == 0 {
				t.Fatal("CVPixelBufferCreate failed")
			}
			cvLock(pb, 0)
			base := cvBaseAddr(pb)
			bpr := cvBPR(pb)
			for y := range h {
				row := unsafe.Slice((*byte)(unsafe.Add(base, y*bpr)), w*4)
				for x := 0; x < w*4; x += 4 {
					row[x] = 160
					row[x+1] = 110
					row[x+2] = 60
					row[x+3] = 255
				}
			}
			cvUnlock(pb, 0)
			pts := testCMTime{Value: int64(vIdx), Timescale: fps, Flags: 1}
			ok := sendAppendPB(adaptor, selAppendPB, pb, pts)
			cfRelease(pb)
			if !ok {
				t.Fatal("appendPixelBuffer failed")
			}
			vIdx++
			if vIdx >= frames {
				sendVoid(vInput, selMarkFin)
				vDone = true
			}
			progressed = true
		}
		if aReady && (vDone || aSec <= vSec || !vReady) {
			n := min(chunkSamples, totalSamples-aWritten)
			var block uintptr
			nBytes := uintptr(n * 2)
			if rc := cmBlockCreate(0, nil, nBytes, 0, 0, 0, nBytes, kAssureMemoryNow, &block); rc != 0 || block == 0 {
				t.Fatal("CMBlockBufferCreateWithMemoryBlock failed")
			}
			cmBlockFill(0, block, 0, nBytes)
			var sb uintptr
			pts := testCMTime{Value: int64(aWritten), Timescale: sampleRate, Flags: 1}
			rc := cmAudioSample(0, block, fmtDesc, n, pts, 0, &sb)
			cfRelease(block)
			if rc != 0 || sb == 0 {
				t.Fatal("CMAudioSampleBufferCreateReadyWithPacketDescriptions failed")
			}
			ok := sendAppendSB(aInput, selAppendSB, sb)
			cfRelease(sb)
			if !ok {
				t.Fatal("audio appendSampleBuffer failed")
			}
			aWritten += n
			if aWritten >= totalSamples {
				sendVoid(aInput, selMarkFin)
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
	case <-time.After(20 * time.Second):
		writeErr = "finishWriting timed out"
	}
	if writeErr == "" && sendIntRet(writer, selStatus) != 2 {
		writeErr = "AVAssetWriter did not complete"
	}
	if writeErr != "" {
		t.Fatal(writeErr)
	}
}

func videoWorkspace(t *testing.T, a *app) string {
	t.Helper()
	root := t.TempDir()
	a.workspaces[0].Path = root
	a.workspaces[1].Path = root
	a.indexWorkspaces()
	return root
}

// fakeVideoSession 用于在无窗口 ui.Tester 中按虚拟时钟推进视频进度、产出新帧并模拟播完。
type fakeVideoSession struct {
	now         func() time.Time
	startedAt   time.Time
	lastFrameAt time.Time
	basePos     time.Duration
	rate        float32
	playing     bool
	muted       bool
	posCalls    int
	frameNum    int
	closed      bool
}

func (f *fakeVideoSession) Play(rate float32) {
	if rate <= 0 {
		rate = 1
	}
	f.basePos = f.elapsed()
	f.startedAt = f.now()
	f.rate = rate
	f.playing = true
}

func (f *fakeVideoSession) Pause() {
	f.basePos = f.elapsed()
	f.playing = false
}

func (f *fakeVideoSession) Seek(d time.Duration) {
	f.basePos = d
	f.startedAt = f.now()
}

func (f *fakeVideoSession) SetMuted(muted bool) { f.muted = muted }

func (f *fakeVideoSession) elapsed() time.Duration {
	if !f.playing {
		return f.basePos
	}
	dt := f.now().Sub(f.startedAt)
	if dt < 0 {
		dt = 0
	}
	return f.basePos + time.Duration(float64(dt)*float64(f.rate))
}

func (f *fakeVideoSession) Position(duration time.Duration, wantPlay bool) (time.Duration, bool, bool, bool) {
	f.posCalls++
	pos := f.elapsed()
	if duration > 0 && pos >= duration {
		f.basePos = duration
		f.playing = false
		return duration, false, wantPlay, false
	}
	return pos, f.playing, false, false
}

func (f *fakeVideoSession) ReadFrame(dst *image.RGBA) bool {
	now := f.now()
	if !f.lastFrameAt.IsZero() && now.Equal(f.lastFrameAt) {
		return false
	}
	f.lastFrameAt = now
	f.frameNum++
	if dst == nil || len(dst.Pix) < 4 {
		return false
	}
	v := uint8(f.frameNum % 255)
	dst.Pix[0], dst.Pix[1], dst.Pix[2], dst.Pix[3] = v, 128, 200, 255
	return true
}

func (f *fakeVideoSession) Close() { f.closed = true }

func TestVideoDocLocalControlsAndLifecycle(t *testing.T) {
	a := previewApp(t)
	root := videoWorkspace(t, a)
	mp4 := filepath.Join(root, "demo.mp4")
	other := filepath.Join(root, "notes.txt")
	writeSampleMP4(t, mp4, true, 12)
	if err := os.WriteFile(other, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	w := &a.workspaces[0]
	tt := newTester(a.build, 1200, 760)
	a.openFile(w, mp4, 0, [2]int{})
	v := a.files[w.ID]
	until(t, tt, "video doc", func() bool { return v.cur != nil && v.cur.kind == docVideo })
	tt.Frame()

	d := v.cur
	vp := d.video
	if vp == nil {
		t.Fatal("expected non-nil videoPlayer")
	}
	if vp.wantPlay || vp.pos != 0 {
		t.Fatalf("initial video state wantPlay=%v pos=%v, want paused at 0", vp.wantPlay, vp.pos)
	}
	if !vp.info.HasAudio {
		t.Fatal("expected HasAudio=true")
	}
	if d.imgInfo.w != 320 || d.imgInfo.h != 180 || d.imgInfo.format != "MP4" {
		t.Fatalf("imgInfo = %+v", d.imgInfo)
	}
	if !tt.HasText("320 × 180") || !tt.HasText("0:00 / 0:12") {
		t.Fatal("expected video metadata and time readout")
	}

	// 点击底栏播放/暂停按钮
	if err := tt.Click("播放"); err != nil {
		t.Fatalf("click play: %v", err)
	}
	tt.Frame()
	if !vp.wantPlay {
		t.Fatal("expected wantPlay=true after clicking play")
	}
	if err := tt.Click("暂停"); err != nil {
		t.Fatalf("click pause: %v", err)
	}
	tt.Frame()
	if vp.wantPlay {
		t.Fatal("expected wantPlay=false after clicking pause")
	}

	// 快捷键：Space 播放/暂停，Right/Left 快进快退 5s，M 静音
	tt.Key(0, ui.KeySpace)
	if !vp.wantPlay {
		t.Fatal("Space did not start playback")
	}
	tt.Key(0, ui.KeyRight)
	if vp.pos != 5*time.Second {
		t.Fatalf("KeyRight pos = %v, want 5s", vp.pos)
	}
	tt.Key(0, ui.KeyLeft)
	if vp.pos != 0 {
		t.Fatalf("KeyLeft pos = %v, want 0", vp.pos)
	}
	tt.Key(0, ui.KeyM)
	if !vp.muted {
		t.Fatal("KeyM did not mute video")
	}
	tt.Key(0, ui.KeyM)
	if vp.muted {
		t.Fatal("second KeyM did not unmute video")
	}

	// 进度条拖动/点击定位
	if err := tt.Click("播放进度"); err != nil {
		t.Fatalf("click seek bar: %v", err)
	}
	tt.Frame()
	if vp.pos < 5*time.Second || vp.pos > 7*time.Second {
		t.Fatalf("center seek pos = %v, want ~6s", vp.pos)
	}

	// 倍速菜单
	if err := tt.Click("倍速"); err != nil {
		t.Fatalf("click speed: %v", err)
	}
	tt.Frame()
	if err := tt.Click("1.5×"); err != nil {
		t.Fatalf("choose 1.5x: %v", err)
	}
	tt.Frame()
	if vp.speed != 1.5 {
		t.Fatalf("speed = %v, want 1.5", vp.speed)
	}

	// 循环开关
	if err := tt.Click("循环播放"); err != nil {
		t.Fatalf("click loop: %v", err)
	}
	tt.Frame()
	if !vp.loop {
		t.Fatal("expected loop=true")
	}

	// 切走标签自动暂停
	if !vp.wantPlay {
		vp.togglePlay(false)
	}
	a.openFile(w, other, 0, [2]int{})
	tt.Frame()
	if vp.wantPlay {
		t.Fatal("video kept playing after switching to another file tab")
	}

	// 切回视频播放后再切换到其他 Board，同样自动暂停
	a.openFile(w, mp4, 0, [2]int{})
	tt.Frame()
	vp.togglePlay(false)
	tt.Frame()
	if !vp.wantPlay {
		t.Fatal("expected video playing before switching board")
	}
	a.selected = settingsBoardID
	a.markDirty()
	tt.Frame()
	if vp.wantPlay {
		t.Fatal("video kept playing after switching to settings board")
	}

	// 关闭标签释放视频资源
	a.selected = w.ID
	a.closeDoc(v, d)
	a.markDirty()
	tt.Frame()
	if d.video != nil {
		t.Fatal("closing tab did not release videoPlayer")
	}
}

// 验证真实播放时仅靠 tt.Advance（局部重绘 + 整秒/结尾边界 build）能自动刷新秒数文本并在播完后恢复「播放」按钮。
func TestVideoDocPartialRepaintRefreshAndEnded(t *testing.T) {
	a := previewApp(t)
	root := videoWorkspace(t, a)
	mp4 := filepath.Join(root, "short.mp4")
	writeSampleMP4(t, mp4, false, 2)

	w := &a.workspaces[0]
	var clock func() time.Time
	tt := newTester(func() {
		clock = ui.Current().Now
		a.build()
	}, 1200, 760)
	a.openFile(w, mp4, 0, [2]int{})
	v := a.files[w.ID]
	until(t, tt, "video doc", func() bool { return v.cur != nil && v.cur.kind == docVideo })
	tt.Frame()

	vp := v.cur.video
	vp.info.Duration = 2 * time.Second
	fake := &fakeVideoSession{now: clock}
	vp.session = fake

	if err := tt.Click("播放"); err != nil {
		t.Fatalf("click play: %v", err)
	}
	if !vp.wantPlay || !fake.playing {
		t.Fatalf("expected playing after click: wantPlay=%v fake=%v", vp.wantPlay, fake.playing)
	}

	// 仅推进虚拟时钟跨过 1 秒，验证局部重绘推进进度且时间读数刷新到 0:01 / 0:02
	tt.Advance(1100 * time.Millisecond)
	if vp.pos < time.Second || vp.pos >= 2*time.Second {
		t.Fatalf("pos after 1.1s = %v, want in [1s, 2s)", vp.pos)
	}
	if fake.frameNum == 0 {
		t.Fatal("expected ReadFrame to run during partial repaints")
	}
	if !tt.HasText("0:01 / 0:02") {
		t.Fatal("time text did not refresh to 0:01 / 0:02 after Advance")
	}

	// 继续推进跨过 2 秒结尾，验证自动进入 ended 且按钮恢复为「播放」
	tt.Advance(1100 * time.Millisecond)
	if vp.wantPlay || !vp.ended {
		t.Fatalf("after end: wantPlay=%v ended=%v", vp.wantPlay, vp.ended)
	}
	if !tt.HasText("0:02 / 0:02") {
		t.Fatal("time text did not refresh to 0:02 / 0:02 at end")
	}
	// 验证底栏按钮已恢复为「播放」，可再次点击从头播放
	if err := tt.Click("播放"); err != nil {
		t.Fatalf("play button did not restore after ended: %v", err)
	}
	if !vp.wantPlay || vp.ended || vp.pos >= 100*time.Millisecond {
		t.Fatalf("replay after ended failed: wantPlay=%v ended=%v pos=%v", vp.wantPlay, vp.ended, vp.pos)
	}
}

// 验证分栏打开同一视频时：两视图共享 fileDocument 但各自维护独立的交互状态，
// 同一帧只推进一次会话，关闭一栏不释放视频，关闭最后一栏才释放。
func TestVideoDocSplitViewIsolationAndCleanup(t *testing.T) {
	a := previewApp(t)
	root := videoWorkspace(t, a)
	mp4 := filepath.Join(root, "split.mp4")
	writeSampleMP4(t, mp4, false, 4)

	w := &a.workspaces[0]
	var clock func() time.Time
	tt := newTester(func() {
		clock = ui.Current().Now
		a.build()
	}, 1280, 760)
	a.openFile(w, mp4, 0, [2]int{})
	v := a.files[w.ID]
	until(t, tt, "video doc", func() bool { return v.cur != nil && v.cur.kind == docVideo })
	tt.Frame()

	d1 := v.cur
	a.splitFileTab(w, d1, 0, sideRight)
	tt.Frame()
	if len(v.docs) != 2 {
		t.Fatalf("expected 2 split views, got %d", len(v.docs))
	}
	d2 := v.docs[1]
	if d1.fileDocument != d2.fileDocument {
		t.Fatal("split views should share fileDocument")
	}
	if d1.vv.trackW <= 0 || d2.vv.trackW <= 0 {
		t.Fatalf("expected independent trackW populated on both views: d1=%v d2=%v", d1.vv.trackW, d2.vv.trackW)
	}
	// 改动 d1 私有交互状态不影响 d2
	d1.vv.trackW = 123
	d1.vv.clickPending = true
	if d2.vv.trackW == 123 || d2.vv.clickPending {
		t.Fatalf("d1 view state leaked into d2: d2.vv=%+v", d2.vv)
	}

	// 双分栏同时可见并播放时，同一帧内会话只步进一次（不会因两个窗格重复推进）
	fake := &fakeVideoSession{now: clock}
	d1.video.session = fake
	d1.video.play(false)
	beforeSeq := a.frameSeq
	fake.posCalls = 0
	tt.Frame()
	if frames := int(a.frameSeq - beforeSeq); frames == 0 || fake.posCalls != frames {
		t.Fatalf("split views stepped session %d times across %d build frames, want 1 per frame", fake.posCalls, frames)
	}
	// 局部重绘推进一拍（mygo 1.0 Advance 会额外推进一帧 16ms，4ms+16ms=20ms 恰好跨过一拍 16ms 定时重绘）时，双分栏同样只步进一次会话
	beforePartial := a.frameSeq
	fake.posCalls = 0
	tt.Advance(4 * time.Millisecond)
	if a.frameSeq != beforePartial || fake.posCalls != 1 {
		t.Fatalf("split views stepped session %d times (builds=%d) in one partial repaint tick, want 1 step and 0 builds", fake.posCalls, a.frameSeq-beforePartial)
	}

	// 关闭第一栏，另一栏仍保留视频与播放会话
	a.closeDoc(v, d1)
	tt.Frame()
	if d2.video == nil || fake.closed {
		t.Fatalf("closing first split view released shared video prematurely: video=%v closed=%v", d2.video, fake.closed)
	}

	// 关闭最后一栏后彻底释放视频与会话
	a.closeDoc(v, d2)
	tt.Frame()
	if d2.video != nil || !fake.closed {
		t.Fatalf("closing last view did not release video: video=%v closed=%v", d2.video, fake.closed)
	}
}

func TestVideoDocUnsupportedFallback(t *testing.T) {
	a := previewApp(t)
	root := videoWorkspace(t, a)
	fake := filepath.Join(root, "bad.webm")
	if err := os.WriteFile(fake, []byte("not a valid webm video"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &a.workspaces[0]
	tt := newTester(a.build, 1200, 760)
	a.openFile(w, fake, 0, [2]int{})
	v := a.files[w.ID]
	until(t, tt, "unsupported video", func() bool { return v.cur != nil && v.cur.kind == docError })
	tt.Frame()
	if !tt.HasText("暂不支持在此预览该视频格式") {
		t.Fatal("missing unsupported video message")
	}
	if !tt.HasText("用默认应用打开") {
		t.Fatal("missing open with default app button")
	}
}

func TestTargetVideoDocumentAndCleanup(t *testing.T) {
	tmpSrc := filepath.Join(t.TempDir(), "remote-src.mp4")
	writeSampleMP4(t, tmpSrc, false, 2)
	rawMP4, err := os.ReadFile(tmpSrc)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("success and temp cleanup", func(t *testing.T) {
		a, f, local, _ := remoteFileFixture(t, "target")
		path := filepath.Join(filepath.Dir(local), "clip.mp4")
		st := files.Stamp{Ino: 99, Mode: 0o600, Size: int64(len(rawMP4))}
		f.mu.Lock()
		f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
			switch p.Method {
			case "files.stat":
				return []rpc.FileStatResult{{Path: path, Stamp: st}}, nil
			case "files.resourceVersion":
				return imageResourceVersion(path, rawMP4, st), nil
			case "files.resourceRange":
				var args rpc.FileResourceRangeParams
				if err := json.Unmarshal(p.Params, &args); err != nil {
					return nil, err
				}
				if args.Root != "/" || args.Path != strings.TrimPrefix(path, "/") {
					t.Errorf("wrong target video path: %+v", args)
				}
				return rpc.FileRangeResult{Data: rawMP4, Stamp: st, EOF: true}, nil
			default:
				return nil, errors.New("unexpected method: " + p.Method)
			}
		}
		f.mu.Unlock()

		d := &fileDoc{fileDocument: &fileDocument{path: path, kind: docLoading, started: true}}
		a.loadDoc(d)
		waitFileUpdate(t, a)
		a.runPending()
		if d.kind != docVideo || d.video == nil {
			t.Fatalf("remote video failed: kind=%v err=%q", d.kind, d.err)
		}
		tmpDir := d.video.tempDir
		if tmpDir == "" {
			t.Fatal("expected remote video tempDir")
		}
		if _, err := os.Stat(tmpDir); err != nil {
			t.Fatalf("tempDir missing before close: %v", err)
		}
		d.releaseView()
		if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
			t.Fatalf("tempDir not removed after releaseView: %v", err)
		}
	})

	t.Run("exceeds max size", func(t *testing.T) {
		a, f, local, _ := remoteFileFixture(t, "target")
		path := filepath.Join(filepath.Dir(local), "huge.mp4")
		st := files.Stamp{Ino: 100, Mode: 0o600, Size: files.MaxSize + 1}
		rangeCalled := false
		f.mu.Lock()
		f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
			switch p.Method {
			case "files.stat":
				return []rpc.FileStatResult{{Path: path, Stamp: st}}, nil
			case "files.resourceRange":
				rangeCalled = true
				return nil, errors.New("should not read oversized remote video")
			default:
				return nil, errors.New("unexpected method: " + p.Method)
			}
		}
		f.mu.Unlock()

		d := &fileDoc{fileDocument: &fileDocument{path: path, kind: docLoading, started: true}}
		a.loadDoc(d)
		waitFileUpdate(t, a)
		a.runPending()
		if rangeCalled {
			t.Fatal("ReadResource should be skipped when fileStats reports > MaxSize")
		}
		if d.kind != docTooLarge {
			t.Fatalf("kind = %v, want docTooLarge", d.kind)
		}
	})

	t.Run("reload failure keeps existing video", func(t *testing.T) {
		a, f, local, _ := remoteFileFixture(t, "target")
		path := filepath.Join(filepath.Dir(local), "keep.mp4")
		f.mu.Lock()
		f.desktopCall = func(ctx context.Context, p rpc.DesktopCall) (any, error) {
			return nil, rpc.Errorf(rpc.CodePermissionDenied, "denied")
		}
		f.mu.Unlock()

		vp := newVideoPlayer(media.VideoInfo{Size: image.Pt(320, 180), Frame: image.Pt(320, 180)}, image.NewRGBA(image.Rect(0, 0, 320, 180)), "", "")
		old := files.Stamp{Ino: 7}
		d := &fileDoc{fileDocument: &fileDocument{path: path, kind: docVideo, video: vp, img: vp.bm, seen: old, base: old}}
		a.loadDoc(d)
		waitFileUpdate(t, a)
		a.runPending()
		if d.kind != docVideo || d.video != vp || !d.seen.Same(old) || a.err == "" {
			t.Fatalf("failed remote video reload discarded existing state: kind=%v err=%q", d.kind, a.err)
		}
	})
}

func TestLocalMediaPanelOpensVideoInFileTab(t *testing.T) {
	a := previewApp(t)
	root := videoWorkspace(t, a)
	mp4 := filepath.Join(root, "panel.mp4")
	writeSampleMP4(t, mp4, false, 1)
	w := &a.workspaces[0]
	a.selected = w.ID
	a.state.RightPanel = "images"
	a.openImage(imageItem{Item: media.Item{Path: mp4, Label: "panel.mp4", Video: true}})
	if a.state.RightPanel != "" {
		t.Fatalf("RightPanel = %q, want empty", a.state.RightPanel)
	}
	v := a.files[w.ID]
	if v == nil || v.cur == nil || v.cur.path != mp4 {
		t.Fatalf("expected file tab for %s, got %+v", mp4, v)
	}
}

func TestSkillReaderVideoPreview(t *testing.T) {
	a := previewApp(t)
	skillDir := t.TempDir()
	mp4 := filepath.Join(skillDir, "walkthrough.mp4")
	writeSampleMP4(t, mp4, false, 1)
	sk := skills.Skill{Name: "demo", Dir: skillDir, File: filepath.Join(skillDir, "SKILL.md")}
	a.selected = skillsBoardID
	t.Cleanup(a.skills.reader.close)
	a.selectSkillDocument(sk, mp4)

	tt := newTester(func() {
		a.frameSeq++
		a.runPending()
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			a.skillDocumentView(sk)
		})
		a.pauseHiddenVideos()
	}, 900, 600)
	until(t, tt, "skill video", func() bool {
		return a.skills.reader.doc != nil && a.skills.reader.doc.kind == docVideo
	})
	tt.Frame()
	d := a.skills.reader.doc
	if d.video == nil || !tt.HasText("0:00 / 0:01") {
		t.Fatalf("skill video did not render: kind=%v video=%v", d.kind, d.video)
	}
	a.closeSkillDocument(d.path)
	if d.video != nil {
		t.Fatal("closing skill video tab did not release videoPlayer")
	}
}

func TestPreviewVideoDoc(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("preview directory required")
	}
	for _, dark := range []bool{false, true} {
		a := previewApp(t)
		root := filesWorkspace(t, a)
		mp4 := filepath.Join(root, "posse-sidebar.mp4")
		writeSampleMP4(t, mp4, true, 12)
		w := &a.workspaces[0]
		tt := newPreviewTester(a, dark)
		a.openFile(w, mp4, 0, [2]int{})
		v := a.files[w.ID]
		until(t, tt, "video preview", func() bool { return v.cur != nil && v.cur.kind == docVideo })
		// 让首帧渲染并模拟播放到 0:04、开启循环，便于预览进度条与控制栏视觉效果
		v.cur.video.pos = 4 * time.Second
		v.cur.video.loop = true
		v.poll.at = time.Now().Add(time.Hour)
		// 用 1280×720 画面验证适应窗口缩放与浅色/深色主题下的对比度
		v.cur.imgInfo.w, v.cur.imgInfo.h = 1280, 720
		frame := image.NewRGBA(image.Rect(0, 0, 1280, 720))
		for y := range 720 {
			for x := range 1280 {
				r := uint8(34 + x*120/1280)
				g := uint8(46 + y*90/720)
				b := uint8(74 + (1280-x)*110/1280)
				frame.SetRGBA(x, y, color.RGBA{r, g, b, 255})
			}
		}
		v.cur.video.bm = ui.NewBitmap(frame)
		v.cur.img = v.cur.video.bm
		v.cur.iv.vw = 0
		a.markDirty()
		tt.Frame()
		tt.Frame()
		suffix := map[bool]string{false: "light", true: "dark"}[dark]
		savePNG(t, tt, "video-"+suffix+".png")
	}
}
