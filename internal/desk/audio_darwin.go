//go:build darwin

package desk

import (
	"errors"
	"fmt"
	"math"
	"structs"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"
)

const (
	kAudioFormatLinearPCM            uint32 = 0x6c70636d // 'lpcm'
	kAudioFormatOpus                 uint32 = 0x6f707573 // 'opus'
	kAudioFormatFlagIsFloat          uint32 = 1 << 0
	kAudioFormatFlagIsPacked         uint32 = 1 << 3
	kAudioFormatFlagIsNonInterleaved uint32 = 1 << 5
	kAudioConverterEncodeBitRate     uint32 = 0x62726174 // 'brat'
	audioEncoderBitrate              uint32 = 128000
	audioPCMFrameBytes                      = AudioFrameSamples * 2 * 4 // 960 * 2 * float32 = 7680B
	// errAudioNeedMoreData 用于在单次 FillComplexBuffer 喂完本帧后中断拉取，避免返回 0 让 AudioConverter 永久进入 EOF。
	errAudioNeedMoreData int32 = 0x6d6f7265
)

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

type audioBuffer struct {
	_              structs.HostLayout
	NumberChannels uint32
	DataByteSize   uint32
	Data           unsafe.Pointer
}

type audioBufferList1 struct {
	_             structs.HostLayout
	NumberBuffers uint32
	Buffers       [1]audioBuffer
}

type audioBufferList2 struct {
	_             structs.HostLayout
	NumberBuffers uint32
	Buffers       [2]audioBuffer
}

type audioStreamPacketDescription struct {
	_                      structs.HostLayout
	StartOffset            int64
	VariableFramesInPacket uint32
	DataByteSize           uint32
}

type audioEncAPI struct {
	once sync.Once
	err  error

	convNew         func(*audioStreamBasicDescription, *audioStreamBasicDescription, *uintptr) int32
	convDispose     func(uintptr) int32
	convSetProp     func(uintptr, uint32, uint32, unsafe.Pointer) int32
	convFillComplex func(uintptr, uintptr, uintptr, *uint32, *audioBufferList1, *audioStreamPacketDescription) int32

	cmGetFormatDesc func(uintptr) uintptr
	cmAudioASBD     func(uintptr) uintptr
	cmGetABL        func(uintptr, *uintptr, *audioBufferList2, uintptr, uintptr, uintptr, uint32, *uintptr) int32
	cfRelease       func(uintptr)

	calloc func(uintptr, uintptr) unsafe.Pointer
	free   func(unsafe.Pointer)
	memcpy func(unsafe.Pointer, uintptr, uintptr) uintptr

	inputCB uintptr
}

var (
	audAPI       audioEncAPI
	audEncMu     sync.Mutex
	audEncByID   = map[uintptr]*OpusEncoder{}
	audEncNextID atomic.Uintptr
)

func (a *audioEncAPI) load() error {
	a.once.Do(func() {
		at, err := purego.Dlopen("/System/Library/Frameworks/AudioToolbox.framework/AudioToolbox", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		cm, err := purego.Dlopen("/System/Library/Frameworks/CoreMedia.framework/CoreMedia", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		cf, err := purego.Dlopen("/System/Library/Frameworks/CoreFoundation.framework/CoreFoundation", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}
		sysLib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_GLOBAL|purego.RTLD_NOW)
		if err != nil {
			a.err = err
			return
		}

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
		reg(&a.convNew, at, "AudioConverterNew")
		reg(&a.convDispose, at, "AudioConverterDispose")
		reg(&a.convSetProp, at, "AudioConverterSetProperty")
		reg(&a.convFillComplex, at, "AudioConverterFillComplexBuffer")
		reg(&a.cmGetFormatDesc, cm, "CMSampleBufferGetFormatDescription")
		reg(&a.cmAudioASBD, cm, "CMAudioFormatDescriptionGetStreamBasicDescription")
		reg(&a.cmGetABL, cm, "CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer")
		reg(&a.cfRelease, cf, "CFRelease")
		reg(&a.calloc, sysLib, "calloc")
		reg(&a.free, sysLib, "free")
		reg(&a.memcpy, sysLib, "memcpy")

		if a.err == nil {
			a.inputCB = purego.NewCallback(opusEncoderInputCallback)
		}
	})
	return a.err
}

// opusEncoderInputCallback 进程级复用一次注册，向 AudioConverterFillComplexBuffer 喂入 960 帧交错 Float32 PCM。
func opusEncoderInputCallback(_ uintptr, ioNumPackets *uint32, ioData *audioBufferList1, _ *unsafe.Pointer, userData uintptr) int32 {
	audEncMu.Lock()
	enc := audEncByID[userData]
	audEncMu.Unlock()
	if enc == nil || !enc.feedReady {
		*ioNumPackets = 0
		ioData.Buffers[0].DataByteSize = 0
		ioData.Buffers[0].Data = nil
		return errAudioNeedMoreData
	}
	enc.feedReady = false
	*ioNumPackets = AudioFrameSamples
	ioData.NumberBuffers = 1
	ioData.Buffers[0].NumberChannels = uint32(AudioChannels)
	ioData.Buffers[0].DataByteSize = audioPCMFrameBytes
	ioData.Buffers[0].Data = enc.cInBuf
	return 0
}

// OpusEncoder 使用 macOS 原生 AudioToolbox 将 48kHz 立体声 Float32 PCM 零依赖编码为 20ms Opus 包。
type OpusEncoder struct {
	mu        sync.Mutex
	id        uintptr
	conv      uintptr
	cInBuf    unsafe.Pointer
	cOutBuf   unsafe.Pointer
	feedReady bool
	fifo      []float32
	seq       uint16
	closed    bool
}

func NewOpusEncoder() (*OpusEncoder, error) {
	if err := audAPI.load(); err != nil {
		return nil, err
	}
	inDesc := audioStreamBasicDescription{
		SampleRate:       float64(AudioSampleRate),
		FormatID:         kAudioFormatLinearPCM,
		FormatFlags:      kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked,
		BytesPerPacket:   8,
		FramesPerPacket:  1,
		BytesPerFrame:    8,
		ChannelsPerFrame: uint32(AudioChannels),
		BitsPerChannel:   32,
	}
	outDesc := audioStreamBasicDescription{
		SampleRate:       float64(AudioSampleRate),
		FormatID:         kAudioFormatOpus,
		FormatFlags:      0,
		BytesPerPacket:   0,
		FramesPerPacket:  AudioFrameSamples,
		BytesPerFrame:    0,
		ChannelsPerFrame: uint32(AudioChannels),
		BitsPerChannel:   0,
	}
	var conv uintptr
	if st := audAPI.convNew(&inDesc, &outDesc, &conv); st != 0 || conv == 0 {
		return nil, fmt.Errorf("desk: AudioConverterNew(opus) failed (%d)", st)
	}
	br := audioEncoderBitrate
	_ = audAPI.convSetProp(conv, kAudioConverterEncodeBitRate, 4, unsafe.Pointer(&br))

	cIn := audAPI.calloc(1, audioPCMFrameBytes)
	cOut := audAPI.calloc(1, AudioMaxPayloadBytes)
	if cIn == nil || cOut == nil {
		if cIn != nil {
			audAPI.free(cIn)
		}
		if cOut != nil {
			audAPI.free(cOut)
		}
		audAPI.convDispose(conv)
		return nil, errors.New("desk: audio buffer allocation failed")
	}

	id := audEncNextID.Add(1)
	enc := &OpusEncoder{
		id:      id,
		conv:    conv,
		cInBuf:  cIn,
		cOutBuf: cOut,
		fifo:    make([]float32, 0, AudioFrameSamples*int(AudioChannels)*4),
	}
	audEncMu.Lock()
	audEncByID[id] = enc
	audEncMu.Unlock()
	return enc, nil
}

// PushInterleaved 喂入交错 Float32 立体声样本，凑满 20ms（960 帧）即编出 Opus 包。
func (e *OpusEncoder) PushInterleaved(samples []float32) [][]byte {
	if len(samples) == 0 {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.conv == 0 {
		return nil
	}
	e.fifo = append(e.fifo, samples...)
	// 防止极端阻塞时堆积超过 200ms 延迟
	const maxFIFO = AudioFrameSamples * int(AudioChannels) * 10
	if len(e.fifo) > maxFIFO {
		e.fifo = append(e.fifo[:0], e.fifo[len(e.fifo)-maxFIFO:]...)
	}

	const frameFloats = AudioFrameSamples * int(AudioChannels)
	var out [][]byte
	for len(e.fifo) >= frameFloats {
		chunk := e.fifo[:frameFloats]
		audAPI.memcpy(e.cInBuf, uintptr(unsafe.Pointer(&chunk[0])), audioPCMFrameBytes)
		e.fifo = append(e.fifo[:0], e.fifo[frameFloats:]...)

		e.feedReady = true
		numPackets := uint32(1)
		abl := audioBufferList1{
			NumberBuffers: 1,
			Buffers: [1]audioBuffer{{
				NumberChannels: uint32(AudioChannels),
				DataByteSize:   AudioMaxPayloadBytes,
				Data:           e.cOutBuf,
			}},
		}
		var pktDesc audioStreamPacketDescription
		st := audAPI.convFillComplex(e.conv, audAPI.inputCB, e.id, &numPackets, &abl, &pktDesc)
		if (st == 0 || st == errAudioNeedMoreData) && numPackets > 0 && pktDesc.DataByteSize > 0 &&
			pktDesc.StartOffset >= 0 && pktDesc.StartOffset+int64(pktDesc.DataByteSize) <= AudioMaxPayloadBytes {
			n := int(pktDesc.DataByteSize)
			pkt := make([]byte, n)
			audAPI.memcpy(unsafe.Pointer(&pkt[0]), uintptr(e.cOutBuf)+uintptr(pktDesc.StartOffset), uintptr(n))
			out = append(out, pkt)
		}
	}
	return out
}

// PushSampleBuffer 从 ScreenCaptureKit 输出的音频 CMSampleBuffer 提取 PCM（兼容 Planar 与 Interleaved Float32）并编码为 Opus。
func (e *OpusEncoder) PushSampleBuffer(sample uintptr) [][]byte {
	if sample == 0 || audAPI.load() != nil {
		return nil
	}
	fmtDesc := audAPI.cmGetFormatDesc(sample)
	if fmtDesc == 0 {
		return nil
	}
	asbdPtr := audAPI.cmAudioASBD(fmtDesc)
	if asbdPtr == 0 {
		return nil
	}
	var asbd audioStreamBasicDescription
	audAPI.memcpy(unsafe.Pointer(&asbd), asbdPtr, unsafe.Sizeof(asbd))
	if asbd.FormatID != kAudioFormatLinearPCM || asbd.FormatFlags&kAudioFormatFlagIsFloat == 0 || asbd.BitsPerChannel != 32 {
		return nil
	}
	if math.Abs(asbd.SampleRate-float64(AudioSampleRate)) > 1 {
		return nil
	}

	var abl audioBufferList2
	var blockBuf uintptr
	st := audAPI.cmGetABL(sample, nil, &abl, unsafe.Sizeof(abl), 0, 0, 0, &blockBuf)
	if blockBuf != 0 {
		defer audAPI.cfRelease(blockBuf)
	}
	if st != 0 || abl.NumberBuffers == 0 {
		return nil
	}

	nonInterleaved := asbd.FormatFlags&kAudioFormatFlagIsNonInterleaved != 0
	if nonInterleaved && abl.NumberBuffers >= 2 {
		b0, b1 := abl.Buffers[0], abl.Buffers[1]
		if b0.Data == nil || b1.Data == nil || b0.DataByteSize < 4 || b1.DataByteSize < 4 {
			return nil
		}
		frames := min(int(b0.DataByteSize), int(b1.DataByteSize)) / 4
		left := make([]float32, frames)
		right := make([]float32, frames)
		audAPI.memcpy(unsafe.Pointer(&left[0]), uintptr(b0.Data), uintptr(frames*4))
		audAPI.memcpy(unsafe.Pointer(&right[0]), uintptr(b1.Data), uintptr(frames*4))
		inter := make([]float32, frames*2)
		for i := range frames {
			inter[i*2] = left[i]
			inter[i*2+1] = right[i]
		}
		return e.PushInterleaved(inter)
	}
	b0 := abl.Buffers[0]
	if b0.Data == nil || b0.DataByteSize < 4 {
		return nil
	}
	if asbd.ChannelsPerFrame == 1 {
		frames := int(b0.DataByteSize) / 4
		mono := make([]float32, frames)
		audAPI.memcpy(unsafe.Pointer(&mono[0]), uintptr(b0.Data), uintptr(frames*4))
		inter := make([]float32, frames*2)
		for i, v := range mono {
			inter[i*2] = v
			inter[i*2+1] = v
		}
		return e.PushInterleaved(inter)
	}
	if asbd.ChannelsPerFrame != uint32(AudioChannels) {
		return nil
	}
	floats := int(b0.DataByteSize) / 4
	inter := make([]float32, floats)
	audAPI.memcpy(unsafe.Pointer(&inter[0]), uintptr(b0.Data), uintptr(floats*4))
	return e.PushInterleaved(inter)
}

func (e *OpusEncoder) NextSeq() uint16 {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
	return e.seq
}

// Reset 清空尚未凑满一帧的 PCM 残留缓冲，防止暂停恢复后拼接旧样本产生音频跳变。
func (e *OpusEncoder) Reset() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.fifo = e.fifo[:0]
	e.feedReady = false
	e.mu.Unlock()
}

func (e *OpusEncoder) Close() {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return
	}
	e.closed = true
	id := e.id
	conv := e.conv
	cIn := e.cInBuf
	cOut := e.cOutBuf
	e.conv = 0
	e.cInBuf = nil
	e.cOutBuf = nil
	e.fifo = nil
	e.mu.Unlock()

	audEncMu.Lock()
	delete(audEncByID, id)
	audEncMu.Unlock()
	if conv != 0 {
		_ = audAPI.convDispose(conv)
	}
	if cIn != nil {
		audAPI.free(cIn)
	}
	if cOut != nil {
		audAPI.free(cOut)
	}
}
