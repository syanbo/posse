//go:build darwin

package deskclient

import (
	"encoding/binary"
	"math"
	"sync"
	"testing"

	"posse/internal/desk"
)

// TestAudioOpusEncodeDecodeRoundTrip 实测 macOS 原生 AudioToolbox 48kHz 立体声 440Hz 正弦波 Opus 编解码闭环。
func TestAudioOpusEncodeDecodeRoundTrip(t *testing.T) {
	enc, err := desk.NewOpusEncoder()
	if err != nil {
		t.Fatalf("NewOpusEncoder: %v", err)
	}
	defer enc.Close()

	dec, err := NewOpusDecoder()
	if err != nil {
		t.Fatalf("NewOpusDecoder: %v", err)
	}
	defer dec.Close()

	// 生成 5 帧（100ms）48kHz 立体声 440Hz 正弦波交错 Float32 PCM
	const totalFrames = desk.AudioFrameSamples * 5
	samples := make([]float32, totalFrames*2)
	for i := range totalFrames {
		v := float32(0.5 * math.Sin(2*math.Pi*440*float64(i)/float64(desk.AudioSampleRate)))
		samples[i*2] = v
		samples[i*2+1] = v
	}

	pkts := enc.PushInterleaved(samples)
	if len(pkts) != 5 {
		t.Fatalf("encoded packets = %d, want 5", len(pkts))
	}

	var maxAbs float32
	for i, opus := range pkts {
		wire, err := desk.EncodeAudioPacket(desk.AudioPacket{
			Codec:       desk.AudioCodecOpus,
			Channels:    desk.AudioChannels,
			SampleRate:  desk.AudioSampleRate,
			Seq:         uint16(i + 1),
			TimestampMs: uint32(i * 20),
			Payload:     opus,
		})
		if err != nil {
			t.Fatalf("EncodeAudioPacket[%d]: %v", i, err)
		}
		decoded, err := desk.DecodeAudioPacket(wire)
		if err != nil {
			t.Fatalf("DecodeAudioPacket[%d]: %v", i, err)
		}
		pcm, ok := dec.Decode(decoded.Payload)
		// Opus 首帧会裁剪 2.5ms pre-skip（约 120 帧 = 960B），后续帧固定输出整 20ms（7680B）
		if !ok || len(pcm) == 0 || len(pcm) > audioDecPCMFrameBytes {
			t.Fatalf("Decode[%d] = (%d bytes, %v), want (1..%d, true)", i, len(pcm), ok, audioDecPCMFrameBytes)
		}
		if i > 0 && len(pcm) != audioDecPCMFrameBytes {
			t.Fatalf("Decode[%d] = %d bytes, want full %d bytes", i, len(pcm), audioDecPCMFrameBytes)
		}
		for off := 0; off+4 <= len(pcm); off += 4 {
			v := math.Float32frombits(binary.LittleEndian.Uint32(pcm[off : off+4]))
			if a := float32(math.Abs(float64(v))); a > maxAbs {
				maxAbs = a
			}
		}
	}
	if maxAbs < 0.25 {
		t.Fatalf("decoded Opus PCM amplitude too low (%.4f), expected ~0.5 for 440Hz sine", maxAbs)
	}
}

// TestAudioPlayerSeqFilterAndConcurrentCloseRace 验证 MF-1（Close/SetMuted/FeedPacket/回调并发无竞态无 UAF）
// 与 SF-4（AudioPacket.Seq 乱序旧包过滤）。
func TestAudioPlayerSeqFilterAndConcurrentCloseRace(t *testing.T) {
	enc, err := desk.NewOpusEncoder()
	if err != nil {
		t.Fatalf("NewOpusEncoder: %v", err)
	}
	defer enc.Close()

	samples := make([]float32, desk.AudioFrameSamples*2*2)
	for i := range desk.AudioFrameSamples * 2 {
		v := float32(0.3 * math.Sin(2*math.Pi*440*float64(i)/float64(desk.AudioSampleRate)))
		samples[i*2] = v
		samples[i*2+1] = v
	}
	pkts := enc.PushInterleaved(samples)
	if len(pkts) < 2 {
		t.Fatalf("expected >=2 encoded packets, got %d", len(pkts))
	}

	p, err := NewAudioPlayer()
	if err != nil {
		t.Skipf("AudioQueue output unavailable in this environment: %v", err)
	}

	// SF-4：先喂 Seq=10，再喂乱序旧包 Seq=9 与重复包 Seq=10，必须被丢弃且 lastSeq 保持 10
	p.FeedPacket(desk.AudioPacket{Codec: desk.AudioCodecOpus, Channels: desk.AudioChannels, SampleRate: desk.AudioSampleRate, Seq: 10, Payload: pkts[0]})
	p.FeedPacket(desk.AudioPacket{Codec: desk.AudioCodecOpus, Channels: desk.AudioChannels, SampleRate: desk.AudioSampleRate, Seq: 9, Payload: pkts[1]})
	p.FeedPacket(desk.AudioPacket{Codec: desk.AudioCodecOpus, Channels: desk.AudioChannels, SampleRate: desk.AudioSampleRate, Seq: 10, Payload: pkts[1]})
	p.mu.Lock()
	gotSeq := p.lastSeq
	p.mu.Unlock()
	if gotSeq != 10 {
		t.Fatalf("lastSeq = %d, want 10 (out-of-order/duplicate packets should be dropped)", gotSeq)
	}

	// MF-1：高并发同时执行 FeedPacket / SetMuted / Close，在 -race 下不得出现数据竞争、死锁或 UAF
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for i := uint16(11); i < 60; i++ {
			p.FeedPacket(desk.AudioPacket{Codec: desk.AudioCodecOpus, Channels: desk.AudioChannels, SampleRate: desk.AudioSampleRate, Seq: i, Payload: pkts[int(i)%len(pkts)]})
		}
	}()
	go func() {
		defer wg.Done()
		for i := range 40 {
			p.SetMuted(i%2 == 0)
		}
	}()
	go func() {
		defer wg.Done()
		p.Close()
	}()
	wg.Wait()
	// 二次 Close 幂等且不残留 ring 数据
	p.Close()
	p.mu.Lock()
	rem := len(p.ring)
	p.mu.Unlock()
	if rem != 0 {
		t.Fatalf("ring not empty after Close: %d", rem)
	}
}
