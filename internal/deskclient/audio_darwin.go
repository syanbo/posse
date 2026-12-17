//go:build darwin

package deskclient

import (
	"errors"
	"fmt"
	"structs"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/ebitengine/purego"

	"posse/internal/desk"
)

const (
	kAudioFormatLinearPCM     uint32 = 0x6c70636d // 'lpcm'
	kAudioFormatOpus          uint32 = 0x6f707573 // 'opus'
	kAudioFormatFlagIsFloat   uint32 = 1 << 0
	kAudioFormatFlagIsPacked  uint32 = 1 << 3
	kAudioQueueParamVolume    uint32 = 1
	audioDecPCMFrameBytes            = desk.AudioFrameSamples * 2 * 4 // 7680B
	audioQueueBufCount               = 4
	audioQueueMaxJitterFrames        = 6
	// errAudioNeedMoreData 避免 AudioConverter 在单帧喂完后误判 EOF 锁死后续解码。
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

type audioStreamPacketDescription struct {
	_                      structs.HostLayout
	StartOffset            int64
	VariableFramesInPacket uint32
	DataByteSize           uint32
}

type audioQueueBuffer struct {
	_                         structs.HostLayout
	AudioDataBytesCapacity    uint32
	AudioData                 unsafe.Pointer
	AudioDataByteSize         uint32
	UserData                  unsafe.Pointer
	PacketDescriptionCapacity uint32
	PacketDescriptions        unsafe.Pointer
	PacketDescriptionCount    uint32
}

type audioDecAPI struct {
	once sync.Once
	err  error

	convNew         func(*audioStreamBasicDescription, *audioStreamBasicDescription, *uintptr) int32
	convDispose     func(uintptr) int32
	convFillComplex func(uintptr, uintptr, uintptr, *uint32, *audioBufferList1, *audioStreamPacketDescription) int32

	aqNewOutput func(*audioStreamBasicDescription, uintptr, uintptr, uintptr, uintptr, uint32, *uintptr) int32
	aqAllocBuf  func(uintptr, uint32, *unsafe.Pointer) int32
	aqEnqueue   func(uintptr, unsafe.Pointer, uint32, unsafe.Pointer) int32
	aqStart     func(uintptr, unsafe.Pointer) int32
	aqStop      func(uintptr, bool) int32
	aqDispose   func(uintptr, bool) int32
	aqSetParam  func(uintptr, uint32, float32) int32

	calloc func(uintptr, uintptr) unsafe.Pointer
	free   func(unsafe.Pointer)
	memcpy func(unsafe.Pointer, uintptr, uintptr) uintptr
	memset func(unsafe.Pointer, int32, uintptr) unsafe.Pointer

	decInputCB uintptr
	aqOutCB    uintptr
}

var (
	audDecAPI     audioDecAPI
	audDecMu      sync.Mutex
	audDecByID    = map[uintptr]*OpusDecoder{}
	audDecNextID  atomic.Uintptr
	audPlayMu     sync.Mutex
	audPlayByID   = map[uintptr]*AudioPlayer{}
	audPlayNextID atomic.Uintptr
)

func (a *audioDecAPI) load() error {
	a.once.Do(func() {
		at, err := purego.Dlopen("/System/Library/Frameworks/AudioToolbox.framework/AudioToolbox", purego.RTLD_GLOBAL|purego.RTLD_NOW)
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
		reg(&a.convFillComplex, at, "AudioConverterFillComplexBuffer")
		reg(&a.aqNewOutput, at, "AudioQueueNewOutput")
		reg(&a.aqAllocBuf, at, "AudioQueueAllocateBuffer")
		reg(&a.aqEnqueue, at, "AudioQueueEnqueueBuffer")
		reg(&a.aqStart, at, "AudioQueueStart")
		reg(&a.aqStop, at, "AudioQueueStop")
		reg(&a.aqDispose, at, "AudioQueueDispose")
		reg(&a.aqSetParam, at, "AudioQueueSetParameter")
		reg(&a.calloc, sysLib, "calloc")
		reg(&a.free, sysLib, "free")
		reg(&a.memcpy, sysLib, "memcpy")
		reg(&a.memset, sysLib, "memset")

		if a.err == nil {
			a.decInputCB = purego.NewCallback(opusDecoderInputCallback)
			a.aqOutCB = purego.NewCallback(audioQueueOutputCallback)
		}
	})
	return a.err
}

// opusDecoderInputCallback 使用固定存活的 C 内存 pktDesc 喂入单帧 Opus 压缩包。
func opusDecoderInputCallback(_ uintptr, ioNumPackets *uint32, ioData *audioBufferList1, outPktDesc *unsafe.Pointer, userData uintptr) int32 {
	audDecMu.Lock()
	dec := audDecByID[userData]
	audDecMu.Unlock()
	if dec == nil || !dec.feedReady || dec.feedLen == 0 {
		*ioNumPackets = 0
		ioData.Buffers[0].DataByteSize = 0
		ioData.Buffers[0].Data = nil
		return errAudioNeedMoreData
	}
	dec.feedReady = false
	*ioNumPackets = 1
	ioData.NumberBuffers = 1
	ioData.Buffers[0].NumberChannels = uint32(desk.AudioChannels)
	ioData.Buffers[0].DataByteSize = uint32(dec.feedLen)
	ioData.Buffers[0].Data = dec.cInBuf
	if outPktDesc != nil && dec.cPktDesc != nil {
		pd := (*audioStreamPacketDescription)(dec.cPktDesc)
		pd.StartOffset = 0
		pd.VariableFramesInPacket = 0
		pd.DataByteSize = uint32(dec.feedLen)
		*outPktDesc = dec.cPktDesc
	}
	return 0
}

// OpusDecoder 使用 macOS 原生 AudioToolbox 将 20ms Opus 包解码为 48kHz 立体声交错 Float32 PCM。
type OpusDecoder struct {
	mu        sync.Mutex
	id        uintptr
	conv      uintptr
	cInBuf    unsafe.Pointer
	cOutBuf   unsafe.Pointer
	cPktDesc  unsafe.Pointer
	feedReady bool
	feedLen   int
	closed    bool
}

func NewOpusDecoder() (*OpusDecoder, error) {
	if err := audDecAPI.load(); err != nil {
		return nil, err
	}
	inDesc := audioStreamBasicDescription{
		SampleRate:       float64(desk.AudioSampleRate),
		FormatID:         kAudioFormatOpus,
		FormatFlags:      0,
		BytesPerPacket:   0,
		FramesPerPacket:  desk.AudioFrameSamples,
		BytesPerFrame:    0,
		ChannelsPerFrame: uint32(desk.AudioChannels),
		BitsPerChannel:   0,
	}
	outDesc := audioStreamBasicDescription{
		SampleRate:       float64(desk.AudioSampleRate),
		FormatID:         kAudioFormatLinearPCM,
		FormatFlags:      kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked,
		BytesPerPacket:   8,
		FramesPerPacket:  1,
		BytesPerFrame:    8,
		ChannelsPerFrame: uint32(desk.AudioChannels),
		BitsPerChannel:   32,
	}
	var conv uintptr
	if st := audDecAPI.convNew(&inDesc, &outDesc, &conv); st != 0 || conv == 0 {
		return nil, fmt.Errorf("deskclient: AudioConverterNew(opus->pcm) failed (%d)", st)
	}
	cIn := audDecAPI.calloc(1, desk.AudioMaxPayloadBytes)
	cOut := audDecAPI.calloc(1, audioDecPCMFrameBytes)
	cPD := audDecAPI.calloc(1, unsafe.Sizeof(audioStreamPacketDescription{}))
	if cIn == nil || cOut == nil || cPD == nil {
		if cIn != nil {
			audDecAPI.free(cIn)
		}
		if cOut != nil {
			audDecAPI.free(cOut)
		}
		if cPD != nil {
			audDecAPI.free(cPD)
		}
		audDecAPI.convDispose(conv)
		return nil, errors.New("deskclient: audio decoder buffer allocation failed")
	}

	id := audDecNextID.Add(1)
	dec := &OpusDecoder{
		id:       id,
		conv:     conv,
		cInBuf:   cIn,
		cOutBuf:  cOut,
		cPktDesc: cPD,
	}
	audDecMu.Lock()
	audDecByID[id] = dec
	audDecMu.Unlock()
	return dec, nil
}

// Decode 解码一帧 20ms Opus 负载，返回 7680 字节（960 帧立体声 Float32）PCM。
func (d *OpusDecoder) Decode(opus []byte) ([]byte, bool) {
	if len(opus) == 0 || len(opus) > desk.AudioMaxPayloadBytes {
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.conv == 0 {
		return nil, false
	}
	audDecAPI.memcpy(d.cInBuf, uintptr(unsafe.Pointer(&opus[0])), uintptr(len(opus)))
	d.feedLen = len(opus)
	d.feedReady = true

	outFrames := uint32(desk.AudioFrameSamples)
	abl := audioBufferList1{
		NumberBuffers: 1,
		Buffers: [1]audioBuffer{{
			NumberChannels: uint32(desk.AudioChannels),
			DataByteSize:   audioDecPCMFrameBytes,
			Data:           d.cOutBuf,
		}},
	}
	st := audDecAPI.convFillComplex(d.conv, audDecAPI.decInputCB, d.id, &outFrames, &abl, nil)
	if (st != 0 && st != errAudioNeedMoreData) || outFrames == 0 || abl.Buffers[0].DataByteSize == 0 {
		return nil, false
	}
	n := int(abl.Buffers[0].DataByteSize)
	if n > audioDecPCMFrameBytes {
		n = audioDecPCMFrameBytes
	}
	pcm := make([]byte, n)
	audDecAPI.memcpy(unsafe.Pointer(&pcm[0]), uintptr(d.cOutBuf), uintptr(n))
	return pcm, true
}

func (d *OpusDecoder) Close() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	id := d.id
	conv := d.conv
	cIn, cOut, cPD := d.cInBuf, d.cOutBuf, d.cPktDesc
	d.conv = 0
	d.cInBuf, d.cOutBuf, d.cPktDesc = nil, nil, nil
	d.mu.Unlock()

	audDecMu.Lock()
	delete(audDecByID, id)
	audDecMu.Unlock()
	if conv != 0 {
		_ = audDecAPI.convDispose(conv)
	}
	if cIn != nil {
		audDecAPI.free(cIn)
	}
	if cOut != nil {
		audDecAPI.free(cOut)
	}
	if cPD != nil {
		audDecAPI.free(cPD)
	}
}

// AudioPlayer 解码并低延迟播放远端 Opus 系统音频（原生 AudioToolbox AudioQueue，零第三方依赖）。
type AudioPlayer struct {
	id     uintptr
	dec    *OpusDecoder
	qMu    sync.RWMutex // 保护 queue 使用期与 Close() 的安全回收边界（严禁持写锁调 AudioQueueStop）
	queue  uintptr
	muted  atomic.Bool
	closed atomic.Bool

	mu      sync.Mutex
	ring    [][]byte
	lastSeq uint16
	hasSeq  bool
}

func audioQueueOutputCallback(userData, queue uintptr, bufPtr unsafe.Pointer) {
	if bufPtr == nil {
		return
	}
	audPlayMu.Lock()
	p := audPlayByID[userData]
	audPlayMu.Unlock()
	// 先无锁快速判断 closed：AudioQueueStop(q, true) 期间同步退回缓冲时会进入此回调，
	// 必须零锁直接返回以彻底规避与 Close() 的死锁。
	if p == nil || p.closed.Load() {
		return
	}
	p.qMu.RLock()
	defer p.qMu.RUnlock()
	if p.closed.Load() || p.queue == 0 || p.queue != queue {
		return
	}
	buf := (*audioQueueBuffer)(bufPtr)
	if buf.AudioData == nil {
		return
	}
	capBytes := int(buf.AudioDataBytesCapacity)
	if capBytes > audioDecPCMFrameBytes {
		capBytes = audioDecPCMFrameBytes
	}

	var frame []byte
	p.mu.Lock()
	if len(p.ring) > 0 {
		frame = p.ring[0]
		copy(p.ring, p.ring[1:])
		p.ring[len(p.ring)-1] = nil
		p.ring = p.ring[:len(p.ring)-1]
	}
	p.mu.Unlock()

	if len(frame) > 0 && !p.muted.Load() {
		n := min(len(frame), capBytes)
		audDecAPI.memcpy(buf.AudioData, uintptr(unsafe.Pointer(&frame[0])), uintptr(n))
		buf.AudioDataByteSize = uint32(n)
	} else {
		audDecAPI.memset(buf.AudioData, 0, uintptr(capBytes))
		buf.AudioDataByteSize = uint32(capBytes)
	}
	_ = audDecAPI.aqEnqueue(p.queue, bufPtr, 0, nil)
}

func NewAudioPlayer() (*AudioPlayer, error) {
	dec, err := NewOpusDecoder()
	if err != nil {
		return nil, err
	}
	pcmDesc := audioStreamBasicDescription{
		SampleRate:       float64(desk.AudioSampleRate),
		FormatID:         kAudioFormatLinearPCM,
		FormatFlags:      kAudioFormatFlagIsFloat | kAudioFormatFlagIsPacked,
		BytesPerPacket:   8,
		FramesPerPacket:  1,
		BytesPerFrame:    8,
		ChannelsPerFrame: uint32(desk.AudioChannels),
		BitsPerChannel:   32,
	}
	id := audPlayNextID.Add(1)
	p := &AudioPlayer{
		id:   id,
		dec:  dec,
		ring: make([][]byte, 0, audioQueueMaxJitterFrames),
	}
	audPlayMu.Lock()
	audPlayByID[id] = p
	audPlayMu.Unlock()

	var q uintptr
	if st := audDecAPI.aqNewOutput(&pcmDesc, audDecAPI.aqOutCB, id, 0, 0, 0, &q); st != 0 || q == 0 {
		audPlayMu.Lock()
		delete(audPlayByID, id)
		audPlayMu.Unlock()
		dec.Close()
		return nil, fmt.Errorf("deskclient: AudioQueueNewOutput failed (%d)", st)
	}
	p.qMu.Lock()
	p.queue = q
	p.qMu.Unlock()

	// 预填 4 个 20ms 静音缓冲并启动，保证低延迟且无起播爆音
	for range audioQueueBufCount {
		var bufPtr unsafe.Pointer
		if st := audDecAPI.aqAllocBuf(q, audioDecPCMFrameBytes, &bufPtr); st != 0 || bufPtr == nil {
			p.Close()
			return nil, fmt.Errorf("deskclient: AudioQueueAllocateBuffer failed (%d)", st)
		}
		buf := (*audioQueueBuffer)(bufPtr)
		audDecAPI.memset(buf.AudioData, 0, audioDecPCMFrameBytes)
		buf.AudioDataByteSize = audioDecPCMFrameBytes
		_ = audDecAPI.aqEnqueue(q, bufPtr, 0, nil)
	}
	if st := audDecAPI.aqStart(q, nil); st != 0 {
		p.Close()
		return nil, fmt.Errorf("deskclient: AudioQueueStart failed (%d)", st)
	}
	return p, nil
}

func (p *AudioPlayer) FeedPacket(pkt desk.AudioPacket) {
	if p == nil || p.closed.Load() || p.muted.Load() || pkt.Codec != desk.AudioCodecOpus {
		return
	}
	// SF-4：过滤 UDP 窗口内乱序迟到的旧音频包，防止倒序送入有状态 Opus 解码器产生爆音。
	p.mu.Lock()
	if p.closed.Load() {
		p.mu.Unlock()
		return
	}
	if p.hasSeq && int16(pkt.Seq-p.lastSeq) <= 0 {
		p.mu.Unlock()
		return
	}
	p.lastSeq = pkt.Seq
	p.hasSeq = true
	p.mu.Unlock()

	pcm, ok := p.dec.Decode(pkt.Payload)
	if !ok || len(pcm) == 0 {
		return
	}
	p.mu.Lock()
	if p.closed.Load() {
		p.mu.Unlock()
		return
	}
	if len(p.ring) >= audioQueueMaxJitterFrames {
		// 丢弃最旧帧保持实时低延迟
		copy(p.ring, p.ring[1:])
		p.ring[len(p.ring)-1] = pcm
	} else {
		p.ring = append(p.ring, pcm)
	}
	p.mu.Unlock()
}

func (p *AudioPlayer) SetMuted(muted bool) {
	if p == nil || p.closed.Load() {
		return
	}
	p.muted.Store(muted)
	vol := float32(1.0)
	if muted {
		vol = 0.0
		p.mu.Lock()
		clear(p.ring)
		p.ring = p.ring[:0]
		p.hasSeq = false
		p.mu.Unlock()
	}
	p.qMu.RLock()
	defer p.qMu.RUnlock()
	if !p.closed.Load() && p.queue != 0 {
		_ = audDecAPI.aqSetParam(p.queue, kAudioQueueParamVolume, vol)
	}
}

func (p *AudioPlayer) Muted() bool {
	if p == nil {
		return true
	}
	return p.muted.Load()
}

func (p *AudioPlayer) Close() {
	if p == nil || !p.closed.CompareAndSwap(false, true) {
		return
	}
	// MF-1：先等所有已越过 closed 初检的在途回调/SetMuted 退出 qMu 读锁，取出并清零 p.queue 后释放写锁，
	// 再调用同步 AudioQueueStop/Dispose，避免持写锁触发同步退回回调死锁及悬垂 AudioQueueRef UAF。
	p.qMu.Lock()
	q := p.queue
	p.queue = 0
	p.qMu.Unlock()
	if q != 0 {
		_ = audDecAPI.aqStop(q, true)
		_ = audDecAPI.aqDispose(q, true)
	}
	audPlayMu.Lock()
	delete(audPlayByID, p.id)
	audPlayMu.Unlock()
	p.mu.Lock()
	clear(p.ring)
	p.ring = nil
	p.mu.Unlock()
	if p.dec != nil {
		p.dec.Close()
	}
}
