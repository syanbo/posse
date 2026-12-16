package androidmirror

import (
	"encoding/binary"
	"errors"
	"io"
	"math"
	"time"
	"unicode/utf8"
)

// Data 为空的包是编码会话的开始，旋转或重新配置时会再次收到。
type Packet struct {
	Width, Height    int
	Data             []byte
	Config, KeyFrame bool
	PTS              int64
}

type videoReader struct {
	reader        io.Reader
	width, height int
}

func (v *videoReader) next() (Packet, error) {
	var hdr [12]byte
	if _, err := io.ReadFull(v.reader, hdr[:]); err != nil {
		return Packet{}, err
	}
	if hdr[0]&0x80 != 0 {
		w, h := binary.BigEndian.Uint32(hdr[4:]), binary.BigEndian.Uint32(hdr[8:])
		if w == 0 || h == 0 || w > 65535 || h > 65535 {
			return Packet{}, errors.New("invalid Android stream dimensions")
		}
		v.width, v.height = int(w), int(h)
		return Packet{Width: v.width, Height: v.height}, nil
	}
	n := binary.BigEndian.Uint32(hdr[8:])
	if v.width == 0 || n == 0 || n > 16<<20 {
		return Packet{}, errors.New("invalid Android video packet")
	}
	flags := binary.BigEndian.Uint64(hdr[:])
	p := Packet{
		Width: v.width, Height: v.height, Data: make([]byte, n),
		Config: flags&(1<<62) != 0, KeyFrame: flags&(1<<61) != 0,
		PTS: int64(flags & ((1 << 61) - 1)),
	}
	if _, err := io.ReadFull(v.reader, p.Data); err != nil {
		return Packet{}, err
	}
	return p, nil
}

type TouchAction byte

const (
	Down TouchAction = iota
	Up
	Move
	Cancel
)

func position(b []byte, x, y, w, h int) error {
	if w <= 0 || h <= 0 || w > 65535 || h > 65535 || x < 0 || y < 0 || x >= w || y >= h {
		return errors.New("invalid Android touch coordinates")
	}
	binary.BigEndian.PutUint32(b, uint32(x))
	binary.BigEndian.PutUint32(b[4:], uint32(y))
	binary.BigEndian.PutUint16(b[8:], uint16(w))
	binary.BigEndian.PutUint16(b[10:], uint16(h))
	return nil
}

const defaultPointerID uint64 = math.MaxUint64 - 1

func (s *Session) Touch(action TouchAction, x, y, width, height int) error {
	return s.TouchPointer(defaultPointerID, action, x, y, width, height)
}

func (s *Session) TouchPointer(pointerID uint64, action TouchAction, x, y, width, height int) error {
	if action > Cancel {
		return errors.New("invalid Android touch action")
	}
	var msg [32]byte
	msg[0], msg[1] = 2, byte(action)
	binary.BigEndian.PutUint64(msg[2:], pointerID)
	if err := position(msg[10:], x, y, width, height); err != nil {
		return err
	}
	if action == Down || action == Move {
		binary.BigEndian.PutUint16(msg[22:], 65535)
	}
	return s.write(msg[:])
}

func (s *Session) Scroll(x, y, width, height int, horizontal, vertical float64) error {
	var msg [21]byte
	msg[0] = 3
	if err := position(msg[1:], x, y, width, height); err != nil {
		return err
	}
	for i, delta := range []float64{horizontal, vertical} {
		if math.IsNaN(delta) || math.IsInf(delta, 0) {
			return errors.New("invalid Android scroll distance")
		}
		// scrcpy 把 [-16,16] 的滚动量编码为有符号的 16 位定点数。
		v := min(32767, max(-32768, delta*2048))
		binary.BigEndian.PutUint16(msg[13+2*i:], uint16(int16(v)))
	}
	return s.write(msg[:])
}

func (s *Session) Key(code int) error {
	if code <= 0 || uint64(code) > math.MaxInt32 {
		return errors.New("invalid Android key code")
	}
	var msg [28]byte
	binary.BigEndian.PutUint32(msg[2:], uint32(code))
	msg[15] = 1
	binary.BigEndian.PutUint32(msg[16:], uint32(code))
	return s.write(msg[:])
}

// KeyEvent 发送单个按下或抬起按键事件，支持连按计数与 Android MetaState 修饰键位掩码。
func (s *Session) KeyEvent(down bool, code int, repeat uint32, metaState uint32) error {
	if code <= 0 || uint64(code) > math.MaxInt32 {
		return errors.New("invalid Android key code")
	}
	var msg [14]byte
	msg[0] = 0
	if !down {
		msg[1] = 1
	}
	binary.BigEndian.PutUint32(msg[2:], uint32(code))
	binary.BigEndian.PutUint32(msg[6:], repeat)
	binary.BigEndian.PutUint32(msg[10:], metaState)
	return s.write(msg[:])
}

// KeyWithMeta 发送带修饰键的完整按键按下与抬起序列。
func (s *Session) KeyWithMeta(code int, metaState uint32) error {
	if code <= 0 || uint64(code) > math.MaxInt32 {
		return errors.New("invalid Android key code")
	}
	var msg [28]byte
	msg[0] = 0
	msg[1] = 0
	binary.BigEndian.PutUint32(msg[2:], uint32(code))
	binary.BigEndian.PutUint32(msg[10:], metaState)
	msg[14] = 0
	msg[15] = 1
	binary.BigEndian.PutUint32(msg[16:], uint32(code))
	binary.BigEndian.PutUint32(msg[24:], metaState)
	return s.write(msg[:])
}

// RequestClipboard 主动请求设备发送当前剪贴板文本（copyKey: 0=无, 1=先复制, 2=先剪切）。
func (s *Session) RequestClipboard(copyKey byte) error {
	if copyKey > 2 {
		return errors.New("invalid Android clipboard copy key")
	}
	return s.write([]byte{8, copyKey})
}

// WriteClipboard 向设备写入文本剪贴板，paste=true 时紧接着在当前焦点执行粘贴。
func (s *Session) WriteClipboard(seq uint64, text string, paste bool) error {
	if !utf8.ValidString(text) || len(text) > (1<<18)-14 {
		return errors.New("invalid Android clipboard text")
	}
	msg := make([]byte, 14+len(text))
	msg[0] = 9
	binary.BigEndian.PutUint64(msg[1:], seq)
	if paste {
		msg[9] = 1
	}
	binary.BigEndian.PutUint32(msg[10:], uint32(len(text)))
	copy(msg[14:], text)
	return s.write(msg)
}

// ResetVideo 请求 scrcpy-server 重新初始化视频编码流并发送关键帧。
func (s *Session) ResetVideo() error {
	return s.write([]byte{17})
}

func (s *Session) Wake() error { return s.Key(224) }

// WakeDisplay 同时恢复 scrcpy 软关屏并发送物理唤醒键，覆盖软息屏与系统休眠。
func (s *Session) WakeDisplay() error {
	if err := s.DisplayPower(true); err != nil {
		return err
	}
	return s.Key(224)
}

// Text 走 scrcpy INJECT_TEXT（仅适合 ASCII 可打印文本，非 ASCII 应走 Paste）。
func (s *Session) Text(text string) error {
	if text == "" || len(text) > 300 || !utf8.ValidString(text) {
		return errors.New("invalid Android text input")
	}
	msg := make([]byte, 5+len(text))
	msg[0] = 1
	binary.BigEndian.PutUint32(msg[1:], uint32(len(text)))
	copy(msg[5:], text)
	return s.write(msg)
}

func (s *Session) Paste(text string) error {
	if !utf8.ValidString(text) || len(text) > (1<<18)-14 {
		return errors.New("invalid Android clipboard text")
	}
	msg := make([]byte, 14+len(text))
	msg[0], msg[9] = 9, 1
	binary.BigEndian.PutUint32(msg[10:], uint32(len(text)))
	copy(msg[14:], text)
	return s.write(msg)
}

func (s *Session) write(msg []byte) error {
	if s.control == nil {
		return errors.New("Android device is read-only")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if err := s.control.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	n, err := s.control.Write(msg)
	if err == nil && n != len(msg) {
		err = io.ErrShortWrite
	}
	if err != nil {
		// 半条指令会破坏后续分帧，结束此次会话后才能重连。
		clear(s.lastTouches)
		s.cancel()
	} else if msg[0] == 2 && len(msg) == 32 {
		pid := binary.BigEndian.Uint64(msg[2:10])
		if TouchAction(msg[1]) == Down || TouchAction(msg[1]) == Move {
			if s.lastTouches == nil {
				s.lastTouches = make(map[uint64][32]byte)
			}
			var saved [32]byte
			copy(saved[:], msg)
			s.lastTouches[pid] = saved
		} else {
			delete(s.lastTouches, pid)
		}
	}
	return err
}

func (s *Session) closeControl() bool {
	// 缩短正在写的旧请求的期限，关窗时不等待整个输入超时。
	_ = s.control.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	defer s.control.Close()
	if len(s.lastTouches) == 0 {
		return false
	}
	sent := false
	size := s.videoSize.Load()
	for pid, m := range s.lastTouches {
		delete(s.lastTouches, pid)
		m[1] = byte(Cancel)
		binary.BigEndian.PutUint16(m[22:], 0)
		if size != 0 && size != binary.BigEndian.Uint32(m[18:]) {
			// 旋转后手机会忽略尺寸不匹配的触控消息。
			clear(m[10:18])
			binary.BigEndian.PutUint32(m[18:], size)
		}
		_ = s.control.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
		n, err := s.control.Write(m[:])
		if n == len(m) && err == nil {
			sent = true
		}
	}
	return sent
}
