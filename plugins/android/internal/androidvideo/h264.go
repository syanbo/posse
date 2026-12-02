package androidvideo

import (
	"bytes"
	"encoding/binary"
	"errors"
)

var (
	errInvalidPacket = errors.New("invalid Android H.264 packet")
	errUnavailable   = errors.New("Android video decoding is unavailable")
	errClosed        = errors.New("Android video decoder is closed")
)

type parameterSets struct {
	sps, pps []byte
}

var startCode = []byte{0, 0, 1}

// MediaCodec 按帧输出 Annex B，配置可独占一包，也可与关键帧同包。
// CoreMedia 单独保存参数集，其余 NAL 要改用四字节长度前缀。
func (s *parameterSets) unpack(packet []byte) (sample []byte, changed bool, err error) {
	pos := bytes.Index(packet, startCode)
	if pos < 0 || len(bytes.Trim(packet[:pos], "\x00")) != 0 {
		return nil, false, errInvalidPacket
	}
	var hasPicture bool
	for pos >= 0 {
		packet = packet[pos+len(startCode):]
		pos = bytes.Index(packet, startCode)
		nal := packet
		if pos >= 0 {
			nal = packet[:pos]
		}
		nal = bytes.TrimRight(nal, "\x00")
		if len(nal) == 0 || nal[0]&0x80 != 0 {
			return nil, false, errInvalidPacket
		}
		typ := nal[0] & 0x1f
		switch typ {
		case 7, 8:
			target := &s.sps
			if typ == 8 {
				target = &s.pps
			}
			if !bytes.Equal(*target, nal) {
				*target = bytes.Clone(nal)
				changed = true
			}
		default:
			if typ >= 1 && typ <= 5 {
				hasPicture = true
			}
			sample = binary.BigEndian.AppendUint32(sample, uint32(len(nal)))
			sample = append(sample, nal...)
		}
	}
	if !hasPicture {
		sample = nil
	}
	return sample, changed, nil
}
