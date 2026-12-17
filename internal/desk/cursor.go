package desk

import (
	"encoding/binary"
	"errors"
	"hash/fnv"
)

const (
	cursorWireVersion byte = 1
	cursorHeaderSize       = 16
	// CursorMaxPNGBytes 保证 16B 头 + PNG 载荷可装进单包加密 UDP（PacketLimit 1200 - 25B 封装 = 1175B）。
	CursorMaxPNGBytes = 1150

	CursorKindHidden    byte = 0
	CursorKindStandard  byte = 1
	CursorKindCustomPNG byte = 2

	CursorStdArrow         byte = 1
	CursorStdIBeam         byte = 2
	CursorStdPointingHand  byte = 3
	CursorStdOpenHand      byte = 4
	CursorStdClosedHand    byte = 5
	CursorStdCrosshair     byte = 6
	CursorStdResizeEW      byte = 7
	CursorStdResizeNS      byte = 8
	CursorStdNotAllowed    byte = 9
	CursorStdCopy          byte = 10
	CursorStdContextMenu   byte = 11
	CursorStdIBeamVertical byte = 12
)

var errBadCursor = errors.New("desk: bad cursor packet")

// CursorShape 描述远端 Mac 当前系统光标形态，经 KindCursor / PacketCursor 下发到本地原生渲染。
type CursorShape struct {
	Kind   byte
	StdID  byte
	Scale  byte // 1 或 2（逻辑点到 PNG 像素的倍率）
	Hash   uint32
	HotX   uint16 // 逻辑点坐标
	HotY   uint16
	Width  uint16 // 逻辑点尺寸
	Height uint16
	PNG    []byte
}

func cursorHashBytes(b []byte) uint32 {
	h := fnv.New32a()
	_, _ = h.Write(b)
	v := h.Sum32()
	if v == 0 {
		return 1
	}
	return v
}

// EncodeCursorShape 将 CursorShape 编为紧凑二进制负载（标准形态仅 16 字节）。
func EncodeCursorShape(s CursorShape) ([]byte, error) {
	if s.Kind == CursorKindCustomPNG && len(s.PNG) > CursorMaxPNGBytes {
		return nil, errBadCursor
	}
	scale := s.Scale
	if scale == 0 {
		scale = 1
	}
	out := make([]byte, cursorHeaderSize+len(s.PNG))
	out[0] = cursorWireVersion
	out[1] = s.Kind
	out[2] = s.StdID
	out[3] = scale
	binary.BigEndian.PutUint32(out[4:8], s.Hash)
	binary.BigEndian.PutUint16(out[8:10], s.HotX)
	binary.BigEndian.PutUint16(out[10:12], s.HotY)
	binary.BigEndian.PutUint16(out[12:14], s.Width)
	binary.BigEndian.PutUint16(out[14:16], s.Height)
	if s.Kind == CursorKindCustomPNG && len(s.PNG) > 0 {
		copy(out[cursorHeaderSize:], s.PNG)
	}
	return out, nil
}

// DecodeCursorShape 解码来自 PacketCursor 的二进制光标形态。
func DecodeCursorShape(b []byte) (CursorShape, error) {
	if len(b) < cursorHeaderSize || b[0] != cursorWireVersion {
		return CursorShape{}, errBadCursor
	}
	kind := b[1]
	if kind > CursorKindCustomPNG {
		return CursorShape{}, errBadCursor
	}
	s := CursorShape{
		Kind:   kind,
		StdID:  b[2],
		Scale:  b[3],
		Hash:   binary.BigEndian.Uint32(b[4:8]),
		HotX:   binary.BigEndian.Uint16(b[8:10]),
		HotY:   binary.BigEndian.Uint16(b[10:12]),
		Width:  binary.BigEndian.Uint16(b[12:14]),
		Height: binary.BigEndian.Uint16(b[14:16]),
	}
	if s.Scale == 0 {
		s.Scale = 1
	}
	if kind == CursorKindCustomPNG {
		pngBytes := b[cursorHeaderSize:]
		if len(pngBytes) == 0 || len(pngBytes) > CursorMaxPNGBytes {
			return CursorShape{}, errBadCursor
		}
		s.PNG = append([]byte(nil), pngBytes...)
	}
	return s, nil
}
