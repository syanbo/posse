package androidmirror

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"time"
	"unicode/utf8"
)

const maxClipboardMessage = 1 << 18

type clipboardState struct {
	mu             sync.Mutex
	reader         *bufio.Reader
	sequence       uint64
	unsynchronized bool
}

func (s *Session) ReadClipboard(ctx context.Context) (string, error) {
	return s.exchangeClipboard(ctx, nil)
}

func (s *Session) SetClipboard(ctx context.Context, text string) error {
	if !utf8.ValidString(text) || len(text) > maxClipboardMessage-14 {
		return errors.New("invalid Android clipboard text")
	}
	value, err := s.exchangeClipboard(ctx, &text)
	if err == nil && value != text {
		return errors.New("Android did not confirm the clipboard text")
	}
	return err
}

// Peek 保留未收全的帧。上一次读超时后，显式写入的带编号回执可以重新划定消息边界。
func (state *clipboardState) next() (string, uint64, error) {
	first, err := state.reader.Peek(1)
	if err != nil {
		return "", 0, err
	}
	switch first[0] {
	case 0:
		header, err := state.reader.Peek(5)
		if err != nil {
			return "", 0, err
		}
		size := binary.BigEndian.Uint32(header[1:])
		if size > maxClipboardMessage-5 {
			return "", 0, errors.New("invalid Android clipboard reply")
		}
		all, err := state.reader.Peek(5 + int(size))
		if err != nil {
			return "", 0, err
		}
		data := string(all[5:])
		_, _ = state.reader.Discard(len(all))
		if !utf8.ValidString(data) {
			return "", 0, errors.New("invalid Android clipboard text")
		}
		return data, 0, nil
	case 1:
		all, err := state.reader.Peek(9)
		if err != nil {
			return "", 0, err
		}
		seq := binary.BigEndian.Uint64(all[1:])
		_, _ = state.reader.Discard(9)
		if seq == 0 {
			return "", 0, errors.New("invalid Android clipboard reply")
		}
		return "", seq, nil
	default:
		return "", 0, errors.New("invalid Android clipboard reply")
	}
}

func (s *Session) exchangeClipboard(ctx context.Context, set *string) (string, error) {
	state := &s.clipboard
	if !state.mu.TryLock() {
		return "", errors.New("another Android clipboard request is in progress")
	}
	defer state.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if state.unsynchronized && set == nil {
		return "", errors.New("reconnect the Android mirror to read the clipboard again")
	}
	if s.control == nil {
		return "", errors.New("Android device is read-only")
	}
	if state.reader == nil {
		state.reader = bufio.NewReaderSize(s.control, maxClipboardMessage)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if err := s.control.SetReadDeadline(deadline); err != nil {
		return "", err
	}
	woke := make(chan struct{})
	wake := context.AfterFunc(ctx, func() { _ = s.control.SetReadDeadline(time.Now()); close(woke) })
	defer func() {
		if !wake() {
			<-woke
		}
		_ = s.control.SetReadDeadline(time.Time{})
	}()
	// GET 的回复没有请求编号，不能把取消后迟到的文字交给下一位使用者。
	state.unsynchronized = true
	if set != nil {
		state.sequence++
		msg := make([]byte, 14+len(*set))
		msg[0] = 9
		binary.BigEndian.PutUint64(msg[1:], state.sequence)
		binary.BigEndian.PutUint32(msg[10:], uint32(len(*set)))
		copy(msg[14:], *set)
		if err := s.write(msg); err != nil {
			return "", err
		}
		for {
			_, seq, err := state.next()
			if err != nil {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				return "", err
			}
			if seq == state.sequence {
				break
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := s.write([]byte{8, 0}); err != nil {
		return "", err
	}
	value, seq, err := state.next()
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("Android returned no clipboard text; reconnect the mirror to retry")
	}
	if seq != 0 {
		return "", errors.New("invalid Android clipboard reply")
	}
	state.unsynchronized = false
	return value, nil
}

// 只为显式启用接收的一方注册 Android 剪贴板监听，默认镜像不会收到剪贴板变化。
func (c Client) OpenClipboardMonitor(ctx context.Context, serial string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if serial == "" {
		return nil, errors.New("select an Android device")
	}
	if err := checkServer(c.ServerPath); err != nil {
		return nil, err
	}
	return c.openStream(ctx, serial, true, "", true, []string{"video=false", "audio=false", "cleanup=false"})
}

// ReadDeviceMessages 持续读取当前主会话 control socket 推送的 scrcpy 设备消息（剪贴板变化/ACK/UHID）。
// 调用方在同一会话上不可再混用同步 ReadClipboard/SetClipboard，以避免竞争同一个 reader。
func (s *Session) ReadDeviceMessages(onClipboard func(text string), onAck func(seq uint64)) error {
	if s.control == nil {
		return errors.New("Android device is read-only")
	}
	r := bufio.NewReaderSize(s.control, maxClipboardMessage)
	for {
		msgType, err := r.ReadByte()
		if err != nil {
			return err
		}
		switch msgType {
		case 0: // DEVICE_MSG_TYPE_CLIPBOARD
			var lenBuf [4]byte
			if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
				return err
			}
			n := binary.BigEndian.Uint32(lenBuf[:])
			if n > maxClipboardMessage-5 {
				return errors.New("invalid Android clipboard reply")
			}
			buf := make([]byte, n)
			if _, err := io.ReadFull(r, buf); err != nil {
				return err
			}
			if utf8.Valid(buf) && onClipboard != nil {
				onClipboard(string(buf))
			}
		case 1: // DEVICE_MSG_TYPE_ACK_CLIPBOARD
			var seqBuf [8]byte
			if _, err := io.ReadFull(r, seqBuf[:]); err != nil {
				return err
			}
			if onAck != nil {
				onAck(binary.BigEndian.Uint64(seqBuf[:]))
			}
		case 2: // DEVICE_MSG_TYPE_UHID_OUTPUT
			var hdr [4]byte
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				return err
			}
			n := int64(binary.BigEndian.Uint16(hdr[2:4]))
			if n > 0 {
				if _, err := io.CopyN(io.Discard, r, n); err != nil {
					return err
				}
			}
		default:
			return errors.New("unknown Android device message type")
		}
	}
}

func (s *Session) NextClipboardText() (string, error) {
	if s.control == nil || s.video != nil {
		return "", errors.New("Android clipboard monitor is unavailable")
	}
	state := &s.clipboard
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.reader == nil {
		state.reader = bufio.NewReaderSize(s.control, maxClipboardMessage)
	}
	text, seq, err := state.next()
	if err == nil && seq != 0 {
		return "", errors.New("invalid Android clipboard reply")
	}
	return text, err
}
