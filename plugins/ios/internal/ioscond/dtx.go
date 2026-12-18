package ioscond

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"

	"howett.net/plist"
)

func nsArchiveBin(obj any) ([]byte, error) {
	objects := []any{"$null"}
	var uid plist.UID
	objects, uid = nsArchiveVal(obj, objects)
	doc := map[string]any{
		"$version":  100000,
		"$archiver": "NSKeyedArchiver",
		"$top":      map[string]any{"root": uid},
		"$objects":  objects,
	}
	return plist.Marshal(doc, plist.BinaryFormat)
}

func nsArchiveVal(v any, objects []any) ([]any, plist.UID) {
	switch t := v.(type) {
	case string, bool, int, int32, int64, uint64, float64, []byte:
		idx := len(objects)
		objects = append(objects, t)
		return objects, plist.UID(idx)
	case []any:
		arrIdx := len(objects)
		arrDict := map[string]any{}
		objects = append(objects, arrDict)
		clsIdx := len(objects)
		objects = append(objects, map[string]any{
			"$classname": "NSArray",
			"$classes":   []any{"NSArray", "NSObject"},
		})
		arrDict["$class"] = plist.UID(clsIdx)
		refs := make([]plist.UID, len(t))
		for i, item := range t {
			var u plist.UID
			objects, u = nsArchiveVal(item, objects)
			refs[i] = u
		}
		arrDict["NS.objects"] = refs
		return objects, plist.UID(arrIdx)
	case map[string]any:
		dictIdx := len(objects)
		dictObj := map[string]any{}
		objects = append(objects, dictObj)
		clsIdx := len(objects)
		objects = append(objects, map[string]any{
			"$classname": "NSDictionary",
			"$classes":   []any{"NSDictionary", "NSObject"},
		})
		dictObj["$class"] = plist.UID(clsIdx)
		kRefs := make([]plist.UID, 0, len(t))
		vRefs := make([]plist.UID, 0, len(t))
		for k, val := range t {
			var ku, vu plist.UID
			objects, ku = nsArchiveVal(k, objects)
			objects, vu = nsArchiveVal(val, objects)
			kRefs = append(kRefs, ku)
			vRefs = append(vRefs, vu)
		}
		dictObj["NS.keys"] = kRefs
		dictObj["NS.objects"] = vRefs
		return objects, plist.UID(dictIdx)
	default:
		idx := len(objects)
		objects = append(objects, fmt.Sprintf("%v", v))
		return objects, plist.UID(idx)
	}
}

func nsUnarchive(raw []byte) ([]any, error) {
	var parsed any
	if _, err := plist.Unmarshal(raw, &parsed); err != nil {
		return nil, err
	}
	root, ok := parsed.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("nsUnarchive: unexpected root %T", parsed)
	}
	if root["$archiver"] != "NSKeyedArchiver" {
		return []any{parsed}, nil
	}
	top, _ := root["$top"].(map[string]any)
	objects, _ := root["$objects"].([]any)
	if uid, ok := top["root"].(plist.UID); ok {
		v, err := nsResolveUID(uid, objects, 0)
		return []any{v}, err
	}
	out := make([]any, 0, len(top))
	for i := 0; i < len(top); i++ {
		if uid, ok := top[fmt.Sprintf("$%d", i)].(plist.UID); ok {
			v, err := nsResolveUID(uid, objects, 0)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
	}
	return out, nil
}

func nsResolveUID(uid plist.UID, objects []any, depth int) (any, error) {
	if depth > 64 {
		return nil, errors.New("nsUnarchive depth exceeded")
	}
	if uint64(uid) >= uint64(len(objects)) {
		return nil, fmt.Errorf("UID %d out of range", uid)
	}
	obj := objects[uid]
	m, ok := obj.(map[string]any)
	if !ok {
		return obj, nil
	}
	clsName := ""
	if clsUID, ok := m["$class"].(plist.UID); ok && uint64(clsUID) < uint64(len(objects)) {
		if cm, ok := objects[clsUID].(map[string]any); ok {
			clsName, _ = cm["$classname"].(string)
		}
	}
	switch clsName {
	case "NSNull":
		return nil, nil
	case "NSMutableString":
		return m["NS.string"], nil
	case "NSMutableData":
		return m["NS.data"], nil
	case "NSArray", "NSMutableArray", "NSSet", "NSMutableSet":
		rawRefs, _ := m["NS.objects"].([]any)
		res := make([]any, 0, len(rawRefs))
		for _, r := range rawRefs {
			u, ok := r.(plist.UID)
			if !ok {
				res = append(res, r)
				continue
			}
			v, err := nsResolveUID(u, objects, depth+1)
			if err != nil {
				return nil, err
			}
			res = append(res, v)
		}
		return res, nil
	case "NSDictionary", "NSMutableDictionary":
		kRefs, _ := m["NS.keys"].([]any)
		vRefs, _ := m["NS.objects"].([]any)
		res := make(map[string]any, len(kRefs))
		for i := 0; i < len(kRefs) && i < len(vRefs); i++ {
			var kv, vv any
			var err error
			if ku, ok := kRefs[i].(plist.UID); ok {
				kv, err = nsResolveUID(ku, objects, depth+1)
				if err != nil {
					return nil, err
				}
			} else {
				kv = kRefs[i]
			}
			if vu, ok := vRefs[i].(plist.UID); ok {
				vv, err = nsResolveUID(vu, objects, depth+1)
				if err != nil {
					return nil, err
				}
			} else {
				vv = vRefs[i]
			}
			res[fmt.Sprint(kv)] = vv
		}
		return res, nil
	default:
		out := map[string]any{"$class": clsName}
		for k, val := range m {
			if k == "$class" {
				continue
			}
			if u, ok := val.(plist.UID); ok {
				rv, err := nsResolveUID(u, objects, depth+1)
				if err == nil {
					out[k] = rv
					continue
				}
			}
			out[k] = val
		}
		return out, nil
	}
}

const (
	dtxMagic             = uint32(0x795B3D1F)
	dtxMaxMessageBytes   = 32 << 20
	dtxTypeAck           = uint32(0x0)
	dtxTypeMethodInvoke  = uint32(0x2)
	dtxTypeReturnPayload = uint32(0x3)
	dtxTypeError         = uint32(0x4)

	dtxAuxNull      = uint32(0x0A)
	dtxAuxByteArray = uint32(0x02)
	dtxAuxUint32    = uint32(0x03)
)

type dtxMsg struct {
	Fragments         uint16
	FragmentIndex     uint16
	MessageLength     uint32
	Identifier        uint32
	ConversationIndex uint32
	ChannelCode       uint32
	ExpectsReply      bool
	MessageType       uint32
	Payload           []any
	RawFrag           []byte
	parseErr          error
}

type dtxAuxBuilder struct {
	buf bytes.Buffer
}

func (a *dtxAuxBuilder) addUint32(v uint32) {
	_ = binary.Write(&a.buf, binary.LittleEndian, dtxAuxNull)
	_ = binary.Write(&a.buf, binary.LittleEndian, dtxAuxUint32)
	_ = binary.Write(&a.buf, binary.LittleEndian, v)
}

func (a *dtxAuxBuilder) addArchived(v any) error {
	b, err := nsArchiveBin(v)
	if err != nil {
		return err
	}
	_ = binary.Write(&a.buf, binary.LittleEndian, dtxAuxNull)
	_ = binary.Write(&a.buf, binary.LittleEndian, dtxAuxByteArray)
	_ = binary.Write(&a.buf, binary.LittleEndian, uint32(len(b)))
	a.buf.Write(b)
	return nil
}

func dtxEncode(id, convIdx, ch uint32, expectsReply bool, msgType uint32, payloadBytes, auxBytes []byte) []byte {
	auxLen := len(auxBytes)
	auxWithHdr := 0
	if auxLen > 0 {
		auxWithHdr = 16 + auxLen
	}
	msgLen := uint32(16 + auxWithHdr + len(payloadBytes))
	out := make([]byte, 32+msgLen)

	binary.BigEndian.PutUint32(out[0:4], dtxMagic)
	binary.LittleEndian.PutUint32(out[4:8], 32)
	binary.LittleEndian.PutUint16(out[8:10], 0)
	binary.LittleEndian.PutUint16(out[10:12], 1)
	binary.LittleEndian.PutUint32(out[12:16], msgLen)
	binary.LittleEndian.PutUint32(out[16:20], id)
	binary.LittleEndian.PutUint32(out[20:24], convIdx)
	binary.LittleEndian.PutUint32(out[24:28], ch)
	if expectsReply {
		binary.LittleEndian.PutUint32(out[28:32], 1)
	}

	binary.LittleEndian.PutUint32(out[32:36], msgType)
	binary.LittleEndian.PutUint32(out[36:40], uint32(auxWithHdr))
	binary.LittleEndian.PutUint32(out[40:44], uint32(auxWithHdr+len(payloadBytes)))
	binary.LittleEndian.PutUint32(out[44:48], 0)

	if auxLen > 0 {
		binary.LittleEndian.PutUint32(out[48:52], 496)
		binary.LittleEndian.PutUint32(out[56:60], uint32(auxLen))
		copy(out[64:64+auxLen], auxBytes)
		copy(out[64+auxLen:], payloadBytes)
	} else {
		copy(out[48:], payloadBytes)
	}
	return out
}

func dtxBuildAck(m dtxMsg) []byte {
	out := make([]byte, 48)
	binary.BigEndian.PutUint32(out[0:4], dtxMagic)
	binary.LittleEndian.PutUint32(out[4:8], 32)
	binary.LittleEndian.PutUint16(out[8:10], 0)
	binary.LittleEndian.PutUint16(out[10:12], 1)
	binary.LittleEndian.PutUint32(out[12:16], 16)
	binary.LittleEndian.PutUint32(out[16:20], m.Identifier)
	binary.LittleEndian.PutUint32(out[20:24], m.ConversationIndex+1)
	binary.LittleEndian.PutUint32(out[24:28], m.ChannelCode)
	binary.LittleEndian.PutUint32(out[32:36], dtxTypeAck)
	return out
}

func dtxReadOne(r io.Reader) (dtxMsg, error) {
	var hdr [32]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return dtxMsg{}, err
	}
	if binary.BigEndian.Uint32(hdr[0:4]) != dtxMagic {
		return dtxMsg{}, fmt.Errorf("bad dtx magic 0x%x", hdr[0:4])
	}
	m := dtxMsg{
		FragmentIndex:     binary.LittleEndian.Uint16(hdr[8:10]),
		Fragments:         binary.LittleEndian.Uint16(hdr[10:12]),
		MessageLength:     binary.LittleEndian.Uint32(hdr[12:16]),
		Identifier:        binary.LittleEndian.Uint32(hdr[16:20]),
		ConversationIndex: binary.LittleEndian.Uint32(hdr[20:24]),
		ChannelCode:       binary.LittleEndian.Uint32(hdr[24:28]),
		ExpectsReply:      binary.LittleEndian.Uint32(hdr[28:32]) == 1,
	}
	if m.MessageLength > dtxMaxMessageBytes {
		return dtxMsg{}, fmt.Errorf("dtx message length %d exceeds limit", m.MessageLength)
	}
	if m.Fragments > 1 {
		if m.FragmentIndex == 0 {
			m.RawFrag = append([]byte(nil), hdr[:]...)
			return m, nil
		}
		body := make([]byte, m.MessageLength)
		if _, err := io.ReadFull(r, body); err != nil {
			return dtxMsg{}, err
		}
		m.RawFrag = body
		return m, nil
	}
	body := make([]byte, m.MessageLength)
	if _, err := io.ReadFull(r, body); err != nil {
		return dtxMsg{}, err
	}
	if err := dtxParseBody(&m, body); err != nil {
		return dtxMsg{}, err
	}
	return m, nil
}

func dtxParseBody(m *dtxMsg, body []byte) error {
	// Apple DTX 允许 MessageLength == 0 的空响应/ACK 帧（仅含 32 字节帧头）。
	if len(body) == 0 {
		m.MessageType = dtxTypeAck
		return nil
	}
	if len(body) < 16 {
		return fmt.Errorf("dtx body too short: %d", len(body))
	}
	m.MessageType = binary.LittleEndian.Uint32(body[0:4])
	auxLen := binary.LittleEndian.Uint32(body[4:8])
	totalPayloadLen := binary.LittleEndian.Uint32(body[8:12])
	if totalPayloadLen > auxLen && uint64(16)+uint64(totalPayloadLen) <= uint64(len(body)) {
		pbytes := body[16+auxLen : 16+totalPayloadLen]
		if m.MessageType != 1 && m.MessageType != 0x0707 {
			vals, err := nsUnarchive(pbytes)
			if err != nil {
				return fmt.Errorf("nsUnarchive payload: %w", err)
			}
			m.Payload = vals
		}
	}
	return nil
}

type dtxFragKey struct {
	ch   uint32
	id   uint32
	conv uint32
}

type dtxClient struct {
	conn    io.ReadWriteCloser
	writeMu sync.Mutex

	mu        sync.Mutex
	nextID    uint32
	waiters   map[uint64]chan dtxMsg
	frags     map[dtxFragKey]*dtxFragState
	err       error
	closed    chan struct{}
	closeOnce sync.Once
}

type dtxFragState struct {
	expected     uint16
	received     int
	totalBytes   int
	expectsReply bool
	parts        [][]byte
}

func newDTXClient(conn io.ReadWriteCloser) *dtxClient {
	c := &dtxClient{
		conn:    conn,
		nextID:  1,
		waiters: make(map[uint64]chan dtxMsg),
		frags:   make(map[dtxFragKey]*dtxFragState),
		closed:  make(chan struct{}),
	}
	go c.readLoop()
	return c
}

func (c *dtxClient) Closed() <-chan struct{} { return c.closed }

func (c *dtxClient) Close() error {
	return c.conn.Close()
}

func (c *dtxClient) markClosed(err error) {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.err = err
		for k, ch := range c.waiters {
			close(ch)
			delete(c.waiters, k)
		}
		c.frags = nil
		c.mu.Unlock()
		close(c.closed)
	})
}

func (c *dtxClient) sendRaw(b []byte) error {
	c.writeMu.Lock()
	_, err := c.conn.Write(b)
	c.writeMu.Unlock()
	return err
}

func (c *dtxClient) readLoop() {
	br := bufio.NewReaderSize(c.conn, 64*1024)
	for {
		m, err := dtxReadOne(br)
		if err != nil {
			c.markClosed(err)
			return
		}
		key := (uint64(m.ChannelCode) << 32) | uint64(m.Identifier)
		if m.Fragments > 1 {
			fkey := dtxFragKey{ch: m.ChannelCode, id: m.Identifier, conv: m.ConversationIndex}
			c.mu.Lock()
			if m.FragmentIndex == 0 {
				if len(c.frags) < 64 {
					c.frags[fkey] = &dtxFragState{
						expected:     m.Fragments,
						expectsReply: m.ExpectsReply,
						parts:        make([][]byte, m.Fragments-1),
					}
				}
				c.mu.Unlock()
				continue
			}
			fs := c.frags[fkey]
			if fs == nil || m.Fragments != fs.expected || int(m.FragmentIndex)-1 >= len(fs.parts) {
				c.mu.Unlock()
				continue
			}
			idx := int(m.FragmentIndex) - 1
			if fs.parts[idx] == nil {
				if fs.totalBytes+len(m.RawFrag) > dtxMaxMessageBytes {
					delete(c.frags, fkey)
					c.mu.Unlock()
					if m.ConversationIndex > 0 {
						m.parseErr = fmt.Errorf("dtx reassembled payload exceeds %d bytes", dtxMaxMessageBytes)
						c.deliverWaiter(key, m)
					}
					continue
				}
				fs.parts[idx] = m.RawFrag
				fs.received++
				fs.totalBytes += len(m.RawFrag)
			}
			if fs.received < len(fs.parts) {
				c.mu.Unlock()
				continue
			}
			delete(c.frags, fkey)
			m.ExpectsReply = m.ExpectsReply || fs.expectsReply
			c.mu.Unlock()
			var assembled bytes.Buffer
			assembled.Grow(fs.totalBytes)
			for _, pt := range fs.parts {
				assembled.Write(pt)
			}
			if err := dtxParseBody(&m, assembled.Bytes()); err != nil {
				if m.ConversationIndex > 0 {
					m.parseErr = err
					c.deliverWaiter(key, m)
				}
				continue
			}
		}

		if m.ConversationIndex > 0 {
			c.deliverWaiter(key, m)
			continue
		}
		if m.ExpectsReply {
			_ = c.sendRaw(dtxBuildAck(m))
		}
	}
}

func (c *dtxClient) deliverWaiter(key uint64, m dtxMsg) {
	c.mu.Lock()
	ch := c.waiters[key]
	delete(c.waiters, key)
	c.mu.Unlock()
	if ch != nil {
		ch <- m
	}
}

func (c *dtxClient) call(ctx context.Context, ch uint32, selector string, aux *dtxAuxBuilder) (dtxMsg, error) {
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return dtxMsg{}, err
	}
	id := c.nextID
	c.nextID++
	key := (uint64(ch) << 32) | uint64(id)
	waiter := make(chan dtxMsg, 1)
	c.waiters[key] = waiter
	c.mu.Unlock()

	payload, err := nsArchiveBin(selector)
	if err != nil {
		c.mu.Lock()
		delete(c.waiters, key)
		c.mu.Unlock()
		return dtxMsg{}, err
	}
	var auxBytes []byte
	if aux != nil {
		auxBytes = aux.buf.Bytes()
	}
	pkt := dtxEncode(id, 0, ch, true, dtxTypeMethodInvoke, payload, auxBytes)
	if err := c.sendRaw(pkt); err != nil {
		c.mu.Lock()
		delete(c.waiters, key)
		c.mu.Unlock()
		return dtxMsg{}, err
	}
	select {
	case resp, ok := <-waiter:
		if !ok {
			c.mu.Lock()
			err := c.err
			c.mu.Unlock()
			return dtxMsg{}, fmt.Errorf("dtx closed waiting for %s: %w", selector, err)
		}
		if resp.parseErr != nil {
			return resp, fmt.Errorf("decode dtx reply for %s: %w", selector, resp.parseErr)
		}
		if resp.MessageType == dtxTypeError {
			return resp, fmt.Errorf("dtx error from %s: %s", selector, formatDTXError(resp.Payload))
		}
		return resp, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.waiters, key)
		c.mu.Unlock()
		return dtxMsg{}, fmt.Errorf("timeout waiting for %s: %w", selector, ctx.Err())
	}
}

func (c *dtxClient) requestChannel(ctx context.Context, code uint32, identifier string) error {
	var aux dtxAuxBuilder
	aux.addUint32(code)
	if err := aux.addArchived(identifier); err != nil {
		return err
	}
	_, err := c.call(ctx, 0, "_requestChannelWithCode:identifier:", &aux)
	return err
}

func formatDTXError(payload []any) string {
	if len(payload) == 0 {
		return "unknown error"
	}
	if m, ok := payload[0].(map[string]any); ok {
		if ui, ok := m["NSUserInfo"].(map[string]any); ok {
			if desc, ok := ui["NSLocalizedDescription"].(string); ok && desc != "" {
				return desc
			}
		}
	}
	return fmt.Sprintf("%v", payload[0])
}
