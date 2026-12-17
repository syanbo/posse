package desk

import (
	"encoding/binary"
	"errors"
)

const (
	audioWireVersion byte   = 1
	audioHeaderSize         = 12
	AudioCodecOpus   byte   = 1
	AudioSampleRate  uint16 = 48000
	AudioChannels    byte   = 2
	// AudioFrameSamples 是 Opus 20ms 帧的每声道采样数（48kHz * 0.02s）。
	AudioFrameSamples = 960
	// AudioMaxPayloadBytes 保证 12B 头 + Opus 负载装入单包加密 UDP（PacketLimit 1200 - 25B = 1175B）。
	AudioMaxPayloadBytes = 1150
)

var errBadAudio = errors.New("desk: bad audio packet")

// AudioPacket 表示一帧 20ms 压缩音频包（经 KindAudio / PacketAudio 单包传输）。
type AudioPacket struct {
	Codec       byte
	Channels    byte
	SampleRate  uint16
	Seq         uint16
	TimestampMs uint32
	Payload     []byte
}

func EncodeAudioPacket(p AudioPacket) ([]byte, error) {
	if len(p.Payload) == 0 || len(p.Payload) > AudioMaxPayloadBytes {
		return nil, errBadAudio
	}
	sr := p.SampleRate
	if sr == 0 {
		sr = AudioSampleRate
	}
	ch := p.Channels
	if ch == 0 {
		ch = AudioChannels
	}
	codec := p.Codec
	if codec == 0 {
		codec = AudioCodecOpus
	}
	out := make([]byte, audioHeaderSize+len(p.Payload))
	out[0] = audioWireVersion
	out[1] = codec
	out[2] = ch
	out[3] = 0
	binary.BigEndian.PutUint16(out[4:6], sr)
	binary.BigEndian.PutUint16(out[6:8], p.Seq)
	binary.BigEndian.PutUint32(out[8:12], p.TimestampMs)
	copy(out[audioHeaderSize:], p.Payload)
	return out, nil
}

func DecodeAudioPacket(b []byte) (AudioPacket, error) {
	if len(b) <= audioHeaderSize || b[0] != audioWireVersion {
		return AudioPacket{}, errBadAudio
	}
	payload := b[audioHeaderSize:]
	if len(payload) > AudioMaxPayloadBytes {
		return AudioPacket{}, errBadAudio
	}
	return AudioPacket{
		Codec:       b[1],
		Channels:    b[2],
		SampleRate:  binary.BigEndian.Uint16(b[4:6]),
		Seq:         binary.BigEndian.Uint16(b[6:8]),
		TimestampMs: binary.BigEndian.Uint32(b[8:12]),
		Payload:     append([]byte(nil), payload...),
	}, nil
}
