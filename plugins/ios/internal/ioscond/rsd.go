package ioscond

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/http2"
)

const (
	h2DefaultWindow = 65535
	h2RecvWindow    = 1048576
	h2MaxFrame      = 16384
	h2MaxReadFrame  = 1 << 20
)

type h2Conn struct {
	closer       io.Closer
	framer       *http2.Framer
	readMu       sync.Mutex
	writeMu      sync.Mutex
	mu           sync.Mutex
	streams      map[uint32]*h2StreamBuf
	nextStreamID uint32
}

type h2StreamBuf struct {
	buf   bytes.Buffer
	eof   bool
	reset bool
}

func newH2Conn(rw io.ReadWriteCloser) (*h2Conn, error) {
	framer := http2.NewFramer(rw, rw)
	framer.SetMaxReadFrameSize(h2MaxReadFrame)
	if _, err := rw.Write([]byte("PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n")); err != nil {
		return nil, err
	}
	if err := framer.WriteSettings(
		http2.Setting{ID: http2.SettingMaxConcurrentStreams, Val: 100},
		http2.Setting{ID: http2.SettingInitialWindowSize, Val: h2RecvWindow},
		http2.Setting{ID: http2.SettingMaxFrameSize, Val: h2MaxReadFrame},
	); err != nil {
		return nil, err
	}
	if err := framer.WriteWindowUpdate(0, h2RecvWindow-h2DefaultWindow); err != nil {
		return nil, err
	}
	f, err := framer.ReadFrame()
	if err != nil {
		return nil, fmt.Errorf("http2 initial frame: %w", err)
	}
	if f.Header().Type == http2.FrameSettings {
		sf := f.(*http2.SettingsFrame)
		if !sf.IsAck() {
			if err := framer.WriteSettingsAck(); err != nil {
				return nil, err
			}
		}
	}
	return &h2Conn{
		closer:       rw,
		framer:       framer,
		streams:      make(map[uint32]*h2StreamBuf),
		nextStreamID: 1,
	}, nil
}

func (h *h2Conn) Close() error { return h.closer.Close() }

type h2Stream struct {
	h  *h2Conn
	id uint32
}

func (h *h2Conn) openStream() (*h2Stream, error) {
	h.mu.Lock()
	id := h.nextStreamID
	h.nextStreamID += 2
	h.streams[id] = &h2StreamBuf{}
	h.mu.Unlock()

	h.writeMu.Lock()
	err := h.framer.WriteHeaders(http2.HeadersFrameParam{
		StreamID:   id,
		EndHeaders: true,
	})
	h.writeMu.Unlock()
	if err != nil {
		return nil, err
	}
	return &h2Stream{h: h, id: id}, nil
}

func (h *h2Conn) pumpOne(ready func() bool) error {
	h.readMu.Lock()
	defer h.readMu.Unlock()
	if ready() {
		return nil
	}
	f, err := h.framer.ReadFrame()
	if err != nil {
		return err
	}
	switch f.Header().Type {
	case http2.FrameData:
		d := f.(*http2.DataFrame)
		data := d.Data()
		h.mu.Lock()
		if st, ok := h.streams[d.StreamID]; ok {
			st.buf.Write(data)
			if d.StreamEnded() {
				st.eof = true
			}
		}
		h.mu.Unlock()
		if n := uint32(len(data)); n > 0 {
			h.writeMu.Lock()
			_ = h.framer.WriteWindowUpdate(0, n)
			if !d.StreamEnded() {
				_ = h.framer.WriteWindowUpdate(d.StreamID, n)
			}
			h.writeMu.Unlock()
		}
	case http2.FrameHeaders:
		hf := f.(*http2.HeadersFrame)
		if hf.StreamEnded() {
			h.mu.Lock()
			if st, ok := h.streams[hf.StreamID]; ok {
				st.eof = true
			}
			h.mu.Unlock()
		}
	case http2.FrameSettings:
		sf := f.(*http2.SettingsFrame)
		if !sf.IsAck() {
			h.writeMu.Lock()
			err = h.framer.WriteSettingsAck()
			h.writeMu.Unlock()
			return err
		}
	case http2.FrameGoAway:
		return errors.New("http2 GOAWAY")
	case http2.FrameRSTStream:
		r := f.(*http2.RSTStreamFrame)
		h.mu.Lock()
		if st, ok := h.streams[r.StreamID]; ok {
			st.reset = true
		}
		h.mu.Unlock()
	}
	return nil
}

func (s *h2Stream) Read(p []byte) (int, error) {
	for {
		s.h.mu.Lock()
		st := s.h.streams[s.id]
		if st.buf.Len() >= len(p) || (st.eof && st.buf.Len() > 0) {
			n, err := st.buf.Read(p)
			s.h.mu.Unlock()
			return n, err
		}
		if st.reset {
			s.h.mu.Unlock()
			return 0, fmt.Errorf("http2 stream %d reset", s.id)
		}
		if st.eof {
			s.h.mu.Unlock()
			return 0, io.EOF
		}
		s.h.mu.Unlock()
		if err := s.h.pumpOne(func() bool {
			s.h.mu.Lock()
			defer s.h.mu.Unlock()
			st := s.h.streams[s.id]
			return st.reset || st.eof || st.buf.Len() >= len(p)
		}); err != nil {
			return 0, err
		}
	}
}

func (s *h2Stream) Write(p []byte) (int, error) {
	written := 0
	for written < len(p) {
		n := min(len(p)-written, h2MaxFrame)
		s.h.writeMu.Lock()
		err := s.h.framer.WriteData(s.id, false, p[written:written+n])
		s.h.writeMu.Unlock()
		if err != nil {
			return written, err
		}
		written += n
	}
	return written, nil
}

const (
	xpcWrapperMagic = uint32(0x29b00b92)
	xpcObjectMagic  = uint32(0x42133742)
	xpcBodyVersion  = uint32(0x00000005)

	xpcFlagAlwaysSet     = uint32(0x00000001)
	xpcFlagInitHandshake = uint32(0x00400000)

	xpcNullType         = uint32(0x00001000)
	xpcBoolType         = uint32(0x00002000)
	xpcInt64Type        = uint32(0x00003000)
	xpcUint64Type       = uint32(0x00004000)
	xpcDoubleType       = uint32(0x00005000)
	xpcDateType         = uint32(0x00007000)
	xpcDataType         = uint32(0x00008000)
	xpcStringType       = uint32(0x00009000)
	xpcUUIDType         = uint32(0x0000a000)
	xpcArrayType        = uint32(0x0000e000)
	xpcDictionaryType   = uint32(0x0000f000)
	xpcFileTransferType = uint32(0x0001a000)
)

func xpcPad(l int) int { return (4 - (l % 4)) % 4 }

func xpcEncodeMsg(w io.Writer, flags uint32, id uint64, body map[string]any) error {
	if body == nil {
		var hdr [24]byte
		binary.LittleEndian.PutUint32(hdr[0:4], xpcWrapperMagic)
		binary.LittleEndian.PutUint32(hdr[4:8], flags)
		binary.LittleEndian.PutUint64(hdr[8:16], 0)
		binary.LittleEndian.PutUint64(hdr[16:24], id)
		_, err := w.Write(hdr[:])
		return err
	}
	var payload bytes.Buffer
	if err := xpcEncodeDict(&payload, body); err != nil {
		return err
	}
	var hdr [32]byte
	binary.LittleEndian.PutUint32(hdr[0:4], xpcWrapperMagic)
	binary.LittleEndian.PutUint32(hdr[4:8], flags)
	binary.LittleEndian.PutUint64(hdr[8:16], uint64(payload.Len()+8))
	binary.LittleEndian.PutUint64(hdr[16:24], id)
	binary.LittleEndian.PutUint32(hdr[24:28], xpcObjectMagic)
	binary.LittleEndian.PutUint32(hdr[28:32], xpcBodyVersion)
	out := append(hdr[:], payload.Bytes()...)
	_, err := w.Write(out)
	return err
}

func xpcEncodeDict(w *bytes.Buffer, m map[string]any) error {
	var inner bytes.Buffer
	_ = binary.Write(&inner, binary.LittleEndian, uint32(len(m)))
	for k, v := range m {
		keyLen := len(k) + 1
		inner.WriteString(k)
		inner.WriteByte(0)
		inner.Write(make([]byte, xpcPad(keyLen)))
		if err := xpcEncodeObj(&inner, v); err != nil {
			return err
		}
	}
	_ = binary.Write(w, binary.LittleEndian, xpcDictionaryType)
	_ = binary.Write(w, binary.LittleEndian, uint32(inner.Len()))
	w.Write(inner.Bytes())
	return nil
}

func xpcEncodeObj(w *bytes.Buffer, v any) error {
	switch t := v.(type) {
	case nil:
		_ = binary.Write(w, binary.LittleEndian, xpcNullType)
	case bool:
		_ = binary.Write(w, binary.LittleEndian, xpcBoolType)
		if t {
			w.Write([]byte{1, 0, 0, 0})
		} else {
			w.Write([]byte{0, 0, 0, 0})
		}
	case int64:
		_ = binary.Write(w, binary.LittleEndian, xpcInt64Type)
		_ = binary.Write(w, binary.LittleEndian, t)
	case uint64:
		_ = binary.Write(w, binary.LittleEndian, xpcUint64Type)
		_ = binary.Write(w, binary.LittleEndian, t)
	case string:
		l := len(t) + 1
		_ = binary.Write(w, binary.LittleEndian, xpcStringType)
		_ = binary.Write(w, binary.LittleEndian, uint32(l))
		w.WriteString(t)
		w.WriteByte(0)
		w.Write(make([]byte, xpcPad(l)))
	case uuid.UUID:
		_ = binary.Write(w, binary.LittleEndian, xpcUUIDType)
		w.Write(t[:])
	case map[string]any:
		return xpcEncodeDict(w, t)
	default:
		return fmt.Errorf("xpc encode unsupported %T", v)
	}
	return nil
}

func xpcDecodeMsg(r io.Reader) (uint32, map[string]any, error) {
	var hdr [24]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	magic := binary.LittleEndian.Uint32(hdr[0:4])
	if magic != xpcWrapperMagic {
		return 0, nil, fmt.Errorf("bad xpc magic 0x%x", magic)
	}
	flags := binary.LittleEndian.Uint32(hdr[4:8])
	bodyLen := binary.LittleEndian.Uint64(hdr[8:16])
	if bodyLen == 0 {
		return flags, nil, nil
	}
	if bodyLen < 8 || bodyLen > 16<<20 {
		return 0, nil, fmt.Errorf("bad xpc body length %d", bodyLen)
	}
	raw := make([]byte, bodyLen)
	if _, err := io.ReadFull(r, raw); err != nil {
		return 0, nil, err
	}
	if binary.LittleEndian.Uint32(raw[0:4]) != xpcObjectMagic {
		return 0, nil, fmt.Errorf("bad xpc object magic 0x%x", binary.LittleEndian.Uint32(raw[0:4]))
	}
	if binary.LittleEndian.Uint32(raw[4:8]) != xpcBodyVersion {
		return 0, nil, fmt.Errorf("bad xpc version %d", binary.LittleEndian.Uint32(raw[4:8]))
	}
	obj, err := xpcDecodeObj(bytes.NewReader(raw[8:]), 0)
	if err != nil {
		return 0, nil, err
	}
	m, _ := obj.(map[string]any)
	return flags, m, nil
}

func xpcDecodeObj(r *bytes.Reader, depth int) (any, error) {
	if depth > 64 {
		return nil, errors.New("xpc decode depth exceeded")
	}
	var t uint32
	if err := binary.Read(r, binary.LittleEndian, &t); err != nil {
		return nil, err
	}
	switch t {
	case xpcNullType:
		return nil, nil
	case xpcBoolType:
		var b [4]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		return b[0] != 0, nil
	case xpcInt64Type:
		var v int64
		return v, binary.Read(r, binary.LittleEndian, &v)
	case xpcUint64Type:
		var v uint64
		return v, binary.Read(r, binary.LittleEndian, &v)
	case xpcDoubleType:
		var v uint64
		if err := binary.Read(r, binary.LittleEndian, &v); err != nil {
			return nil, err
		}
		return math.Float64frombits(v), nil
	case xpcDateType:
		var v int64
		if err := binary.Read(r, binary.LittleEndian, &v); err != nil {
			return nil, err
		}
		return time.Unix(0, v), nil
	case xpcDataType:
		var l uint32
		if err := binary.Read(r, binary.LittleEndian, &l); err != nil {
			return nil, err
		}
		if int(l) > r.Len() {
			return nil, fmt.Errorf("xpc data length %d exceeds remaining %d", l, r.Len())
		}
		b := make([]byte, l)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		_, _ = io.CopyN(io.Discard, r, int64(xpcPad(int(l))))
		return b, nil
	case xpcStringType:
		var l uint32
		if err := binary.Read(r, binary.LittleEndian, &l); err != nil {
			return nil, err
		}
		if int(l) > r.Len() {
			return nil, fmt.Errorf("xpc string length %d exceeds remaining %d", l, r.Len())
		}
		b := make([]byte, l)
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		_, _ = io.CopyN(io.Discard, r, int64(xpcPad(int(l))))
		return strings.TrimRight(string(b), "\x00"), nil
	case xpcUUIDType:
		var b [16]byte
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, err
		}
		return uuid.FromBytes(b[:])
	case xpcArrayType:
		var l, count uint32
		if err := binary.Read(r, binary.LittleEndian, &l); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &count); err != nil {
			return nil, err
		}
		if int64(count) > int64(r.Len()) {
			return nil, fmt.Errorf("xpc array count %d exceeds remaining %d", count, r.Len())
		}
		arr := make([]any, 0, min(int(count), 1024))
		for i := uint32(0); i < count; i++ {
			v, err := xpcDecodeObj(r, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, v)
		}
		return arr, nil
	case xpcDictionaryType:
		var l, count uint32
		if err := binary.Read(r, binary.LittleEndian, &l); err != nil {
			return nil, err
		}
		if err := binary.Read(r, binary.LittleEndian, &count); err != nil {
			return nil, err
		}
		if int64(count) > int64(r.Len()) {
			return nil, fmt.Errorf("xpc dict count %d exceeds remaining %d", count, r.Len())
		}
		m := make(map[string]any, min(int(count), 1024))
		for i := uint32(0); i < count; i++ {
			var kb bytes.Buffer
			for {
				b, err := r.ReadByte()
				if err != nil {
					return nil, err
				}
				if b == 0 {
					break
				}
				kb.WriteByte(b)
			}
			_, _ = io.CopyN(io.Discard, r, int64(xpcPad(kb.Len()+1)))
			v, err := xpcDecodeObj(r, depth+1)
			if err != nil {
				return nil, err
			}
			m[kb.String()] = v
		}
		return m, nil
	case xpcFileTransferType:
		var msgID uint64
		if err := binary.Read(r, binary.LittleEndian, &msgID); err != nil {
			return nil, err
		}
		_, err := xpcDecodeObj(r, depth+1)
		return map[string]any{"fileTransferMsgID": msgID}, err
	default:
		return nil, fmt.Errorf("unknown xpc type 0x%x", t)
	}
}

// rsdHandshake 通过 RemoteXPC/HTTP2 读取 RSD 服务表（不回发 HostHandshake，避免 iOS 27.2+ 端口漂移）。
func rsdHandshake(conn io.ReadWriteCloser) (map[string]uint16, error) {
	h2, err := newH2Conn(conn)
	if err != nil {
		return nil, err
	}
	defer h2.Close()

	cs, err := h2.openStream()
	if err != nil {
		return nil, err
	}
	sc, err := h2.openStream()
	if err != nil {
		return nil, err
	}

	if err := xpcEncodeMsg(cs, xpcFlagAlwaysSet, 0, map[string]any{}); err != nil {
		return nil, err
	}
	if _, _, err := xpcDecodeMsg(cs); err != nil {
		return nil, fmt.Errorf("xpc init step 1: %w", err)
	}
	if err := xpcEncodeMsg(sc, xpcFlagInitHandshake|xpcFlagAlwaysSet, 0, nil); err != nil {
		return nil, err
	}
	if _, _, err := xpcDecodeMsg(sc); err != nil {
		return nil, fmt.Errorf("xpc init step 2: %w", err)
	}
	if err := xpcEncodeMsg(cs, 0x201, 0, nil); err != nil {
		return nil, err
	}
	if _, _, err := xpcDecodeMsg(cs); err != nil {
		return nil, fmt.Errorf("xpc init step 3: %w", err)
	}

	_, m, err := xpcDecodeMsg(cs)
	if err != nil {
		return nil, fmt.Errorf("rsd handshake recv: %w", err)
	}
	if m["MessageType"] != "Handshake" {
		return nil, fmt.Errorf("unexpected RSD message type: %v", m["MessageType"])
	}
	rawServices, _ := m["Services"].(map[string]any)
	services := make(map[string]uint16, len(rawServices))
	for name, entry := range rawServices {
		em, _ := entry.(map[string]any)
		ps, _ := em["Port"].(string)
		if p, err := strconv.Atoi(ps); err == nil && p > 0 && p <= 65535 {
			services[name] = uint16(p)
		}
	}
	return services, nil
}
