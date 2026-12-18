package devicemedia

import (
	"errors"
	"fmt"
	"image"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"golang.org/x/sys/unix"
)

func moveNewMovie(src, dst string) error {
	return unix.RenameatxNp(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_EXCL)
}

type cmTime struct {
	Value int64
	Scale int32
	Flags uint32
	Epoch int64
}

func stamp(v int64, timescale int32) cmTime { return cmTime{v, timescale, 1, 0} }

type timing struct{ Duration, PTS, DTS cmTime }
type audioFormat struct {
	Rate                                                                           float64
	Format, Flags, PacketBytes, PacketFrames, FrameBytes, Channels, Bits, Reserved uint32
}
type plane struct {
	data         *byte
	h, w, stride int
}

type movieAPI struct {
	av           uintptr
	lookup       func(uintptr, string) *objc.ID
	push         func() unsafe.Pointer
	pop          func(unsafe.Pointer)
	release      func(uintptr)
	appendPixel  func(objc.ID, objc.SEL, uintptr, cmTime) bool
	setTime      func(objc.ID, objc.SEL, cmTime)
	flag         func(objc.ID, objc.SEL) bool
	addSample    func(objc.ID, objc.SEL, uintptr) bool
	newPixel     func(uintptr, int, int, uint32, uintptr, *uintptr) int32
	lock, unlock func(uintptr, uintptr) int32
	pixels       func(uintptr) *byte
	stride       func(uintptr) int
	permute      func(*plane, *plane, *[4]byte, uint32) int
	newFormat    func(uintptr, *audioFormat, int, uintptr, int, uintptr, uintptr, *uintptr) int32
	newBlock     func(uintptr, uintptr, int, uintptr, uintptr, int, int, uint32, *uintptr) int32
	copyBlock    func(*byte, uintptr, int, int) int32
	newSample    func(uintptr, uintptr, uintptr, int, int, *timing, int, *int, *uintptr) int32
}

var movieLibrary = sync.OnceValues(func() (*movieAPI, error) {
	libs := make(map[string]uintptr)
	for _, name := range []string{"AVFoundation", "CoreFoundation", "CoreVideo", "CoreMedia", "Accelerate"} {
		l, err := purego.Dlopen("/System/Library/Frameworks/"+name+".framework/"+name, purego.RTLD_LAZY|purego.RTLD_LOCAL)
		if err != nil {
			return nil, err
		}
		libs[name] = l
	}
	a := &movieAPI{av: libs["AVFoundation"]}
	msg, err := purego.Dlsym(purego.RTLD_DEFAULT, "objc_msgSend")
	if err != nil {
		return nil, err
	}
	purego.RegisterFunc(&a.appendPixel, msg)
	purego.RegisterFunc(&a.setTime, msg)
	purego.RegisterFunc(&a.flag, msg)
	purego.RegisterFunc(&a.addSample, msg)
	purego.RegisterLibFunc(&a.push, purego.RTLD_DEFAULT, "objc_autoreleasePoolPush")
	purego.RegisterLibFunc(&a.pop, purego.RTLD_DEFAULT, "objc_autoreleasePoolPop")
	purego.RegisterLibFunc(&a.lookup, purego.RTLD_DEFAULT, "dlsym")
	purego.RegisterLibFunc(&a.release, libs["CoreFoundation"], "CFRelease")
	cv, cm := libs["CoreVideo"], libs["CoreMedia"]
	purego.RegisterLibFunc(&a.newPixel, cv, "CVPixelBufferCreate")
	purego.RegisterLibFunc(&a.lock, cv, "CVPixelBufferLockBaseAddress")
	purego.RegisterLibFunc(&a.unlock, cv, "CVPixelBufferUnlockBaseAddress")
	purego.RegisterLibFunc(&a.pixels, cv, "CVPixelBufferGetBaseAddress")
	purego.RegisterLibFunc(&a.stride, cv, "CVPixelBufferGetBytesPerRow")
	purego.RegisterLibFunc(&a.permute, libs["Accelerate"], "vImagePermuteChannels_ARGB8888")
	purego.RegisterLibFunc(&a.newFormat, cm, "CMAudioFormatDescriptionCreate")
	purego.RegisterLibFunc(&a.newBlock, cm, "CMBlockBufferCreateWithMemoryBlock")
	purego.RegisterLibFunc(&a.copyBlock, cm, "CMBlockBufferReplaceDataBytes")
	purego.RegisterLibFunc(&a.newSample, cm, "CMSampleBufferCreateReady")
	return a, nil
})

func klass(n string) objc.ID { return objc.ID(objc.GetClass(n)) }

var sel = objc.RegisterName

func ns(s string) objc.ID  { return klass("NSString").Send(sel("stringWithUTF8String:"), s) }
func number(n int) objc.ID { return klass("NSNumber").Send(sel("numberWithInt:"), int32(n)) }
func (a *movieAPI) settings(items map[string]objc.ID) (objc.ID, error) {
	d := klass("NSMutableDictionary").Send(sel("dictionary"))
	for key, value := range items {
		k := a.lookup(a.av, key)
		if k == nil || *k == 0 || value == 0 {
			return 0, errors.New("device recording format is unavailable")
		}
		d.Send(sel("setObject:forKey:"), value, *k)
	}
	return d, nil
}

type nativeMovie struct {
	*movieAPI
	writer, videoInput, audioInput, adaptor objc.ID
	format                                  uintptr
}

func movieErr(rc int32) error { return fmt.Errorf("device movie encoder error %d", rc) }
func (m *nativeMovie) failure() error {
	e := m.writer.Send(sel("error"))
	if e != 0 {
		return fmt.Errorf("device movie writer error %d", int(e.Send(sel("code"))))
	}
	return errors.New("could not write device recording")
}

func openMovie(path string, size image.Point, withAudio bool) (movieWriter, error) {
	a, err := movieLibrary()
	if err != nil {
		return nil, err
	}
	defer a.pop(a.push())
	m := &nativeMovie{movieAPI: a}
	url := klass("NSURL").Send(sel("fileURLWithPath:"), ns(path))
	fileType := "com.apple.quicktime-movie"
	if strings.EqualFold(filepath.Ext(path), ".mp4") {
		fileType = "public.mpeg-4"
	}
	var nsErr objc.ID
	m.writer = klass("AVAssetWriter").Send(sel("alloc")).Send(sel("initWithURL:fileType:error:"), url, ns(fileType), &nsErr)
	if m.writer == 0 {
		return nil, errors.New("could not create device recording")
	}
	ok := false
	defer func() {
		if !ok {
			m.close()
		}
	}()
	video, err := a.settings(map[string]objc.ID{"AVVideoCodecKey": ns("avc1"), "AVVideoWidthKey": number(size.X), "AVVideoHeightKey": number(size.Y)})
	if err != nil {
		return nil, err
	}
	add := func(media string, settings objc.ID, hint uintptr) (objc.ID, error) {
		in := klass("AVAssetWriterInput").Send(sel("assetWriterInputWithMediaType:outputSettings:sourceFormatHint:"), ns(media), settings, hint)
		if in == 0 || !objc.Send[bool](m.writer, sel("canAddInput:"), in) {
			return 0, m.failure()
		}
		in.Send(sel("setExpectsMediaDataInRealTime:"), true)
		m.writer.Send(sel("addInput:"), in)
		return in, nil
	}
	m.videoInput, err = add("vide", video, 0)
	if err != nil {
		return nil, err
	}
	m.adaptor = klass("AVAssetWriterInputPixelBufferAdaptor").Send(sel("assetWriterInputPixelBufferAdaptorWithAssetWriterInput:sourcePixelBufferAttributes:"), m.videoInput, uintptr(0)).Send(sel("retain"))
	if m.adaptor == 0 {
		return nil, m.failure()
	}
	if withAudio {
		f := audioFormat{Rate: 48000, Format: 0x6c70636d, Flags: 12, PacketBytes: 4, PacketFrames: 1, FrameBytes: 4, Channels: 2, Bits: 16}
		if rc := a.newFormat(0, &f, 0, 0, 0, 0, 0, &m.format); rc != 0 {
			return nil, movieErr(rc)
		}
		settings, err := a.settings(map[string]objc.ID{"AVFormatIDKey": number(0x61616320), "AVSampleRateKey": number(48000), "AVNumberOfChannelsKey": number(2), "AVEncoderBitRateKey": number(128000)})
		if err != nil {
			return nil, err
		}
		m.audioInput, err = add("soun", settings, m.format)
		if err != nil {
			return nil, err
		}
	}
	if !a.flag(m.writer, sel("startWriting")) {
		return nil, m.failure()
	}
	a.setTime(m.writer, sel("startSessionAtSourceTime:"), stamp(0, 1000000))
	ok = true
	return m, nil
}

func (m *nativeMovie) video(img *image.RGBA, t int64) error {
	defer m.pop(m.push())
	if t == 0 {
		if err := m.waitForVideo(); err != nil {
			return err
		}
	}
	if !m.flag(m.videoInput, sel("isReadyForMoreMediaData")) {
		if m.writer.Send(sel("status")) == 1 {
			return nil
		}
		return m.failure()
	}
	w, h := img.Rect.Dx(), img.Rect.Dy()
	var pixel uintptr
	if rc := m.newPixel(0, w, h, 0x42475241, 0, &pixel); rc != 0 {
		return movieErr(rc)
	}
	defer m.release(pixel)
	if rc := m.lock(pixel, 0); rc != 0 {
		return movieErr(rc)
	}
	src, dst := plane{&img.Pix[0], h, w, img.Stride}, plane{m.pixels(pixel), h, w, m.stride(pixel)}
	rc := m.permute(&src, &dst, &[4]byte{2, 1, 0, 3}, 0)
	_ = m.unlock(pixel, 0)
	runtime.KeepAlive(img)
	if rc != 0 {
		return movieErr(int32(rc))
	}
	if !m.appendPixel(m.adaptor, sel("appendPixelBuffer:withPresentationTime:"), pixel, stamp(t, 1000000)) {
		return m.failure()
	}
	return nil
}

func (m *nativeMovie) audio(p []byte, t int64) error {
	if len(p) == 0 || m.audioInput == 0 {
		return nil
	}
	defer m.pop(m.push())
	if !m.flag(m.audioInput, sel("isReadyForMoreMediaData")) {
		if m.writer.Send(sel("status")) == 1 {
			return nil
		}
		return m.failure()
	}
	var block, sb uintptr
	if rc := m.newBlock(0, 0, len(p), 0, 0, 0, len(p), 0, &block); rc != 0 {
		return movieErr(rc)
	}
	defer m.release(block)
	if rc := m.copyBlock(&p[0], block, 0, len(p)); rc != 0 {
		return movieErr(rc)
	}
	i := timing{Duration: stamp(1, 48000), PTS: stamp(t, 1000000)}
	bytes := 4
	if rc := m.newSample(0, block, m.format, len(p)/4, 1, &i, 1, &bytes, &sb); rc != 0 {
		return movieErr(rc)
	}
	defer m.release(sb)
	if !m.addSample(m.audioInput, sel("appendSampleBuffer:"), sb) {
		return m.failure()
	}
	return nil
}

func (m *nativeMovie) finish(last *image.RGBA, t int64) error {
	defer m.pop(m.push())
	if m.audioInput != 0 {
		m.audioInput.Send(sel("markAsFinished"))
	}
	// 静止屏幕没有新帧时，用末帧覆盖到点击停止的时刻。
	if err := m.waitForVideo(); err != nil {
		return err
	}
	if err := m.video(last, t); err != nil {
		return err
	}
	m.setTime(m.writer, sel("endSessionAtSourceTime:"), stamp(t+1, 1000000))
	m.videoInput.Send(sel("markAsFinished"))
	done := make(chan struct{})
	block := objc.NewBlock(func(objc.Block) { close(done) })
	m.writer.Send(sel("finishWritingWithCompletionHandler:"), uintptr(block))
	block.Release()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		return m.failure()
	}
	if m.writer.Send(sel("status")) != 2 {
		return m.failure()
	}
	return nil
}

func (m *nativeMovie) waitForVideo() error {
	deadline := time.Now().Add(2 * time.Second)
	for !m.flag(m.videoInput, sel("isReadyForMoreMediaData")) {
		if time.Now().After(deadline) || m.writer.Send(sel("status")) != 1 {
			return m.failure()
		}
		time.Sleep(2 * time.Millisecond)
	}
	return nil
}

func (m *nativeMovie) close() {
	defer m.pop(m.push())
	if m.writer != 0 {
		if m.writer.Send(sel("status")) == 1 {
			m.writer.Send(sel("cancelWriting"))
		}
		m.writer.Send(sel("release"))
	}
	if m.adaptor != 0 {
		m.adaptor.Send(sel("release"))
	}
	if m.format != 0 {
		m.release(m.format)
	}
}
