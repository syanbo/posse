//go:build darwin

package deskclient

import (
	"encoding/binary"
	"math"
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
