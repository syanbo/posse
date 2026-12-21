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

// SplitAnnexB 解析单包 Annex B 码流：提取 SPS/PPS，判断是否为 IDR 关键帧，
// 并将图像/辅助 NAL 转为 4 字节大端长度前缀（AVCC）供直通封装或解码器使用。
// 若包中仅含配置/非图像 NAL，则 avcc 返回 nil。
func SplitAnnexB(packet []byte) (avcc, sps, pps []byte, isKey bool, err error) {
	pos := bytes.Index(packet, startCode)
	if pos < 0 || len(bytes.Trim(packet[:pos], "\x00")) != 0 {
		return nil, nil, nil, false, errInvalidPacket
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
			return nil, nil, nil, false, errInvalidPacket
		}
		typ := nal[0] & 0x1f
		switch typ {
		case 7:
			sps = bytes.Clone(nal)
		case 8:
			pps = bytes.Clone(nal)
		default:
			if typ == 5 {
				isKey = true
			}
			if typ >= 1 && typ <= 5 {
				hasPicture = true
			}
			avcc = binary.BigEndian.AppendUint32(avcc, uint32(len(nal)))
			avcc = append(avcc, nal...)
		}
	}
	if !hasPicture {
		avcc = nil
		isKey = false
	}
	return avcc, sps, pps, isKey, nil
}

// MediaCodec 按帧输出 Annex B，配置可独占一包，也可与关键帧同包。
// CoreMedia 单独保存参数集，其余 NAL 要改用四字节长度前缀。
func (s *parameterSets) unpack(packet []byte) (sample []byte, changed bool, err error) {
	avcc, sps, pps, _, err := SplitAnnexB(packet)
	if err != nil {
		return nil, false, err
	}
	if len(sps) > 0 && !bytes.Equal(s.sps, sps) {
		s.sps = sps
		changed = true
	}
	if len(pps) > 0 && !bytes.Equal(s.pps, pps) {
		s.pps = pps
		changed = true
	}
	return avcc, changed, nil
}
