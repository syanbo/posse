package mobile

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/flate"
	"golang.org/x/crypto/nacl/secretbox"

	"posse/internal/rpc"
	"posse/internal/snippets"
)

type customHistoryHost struct {
	*fakeHost
	historyFn func(ctx context.Context, method string, params json.RawMessage) (any, error)
}

func (h *customHistoryHost) History(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if h.historyFn != nil {
		return h.historyFn(ctx, method, params)
	}
	return h.fakeHost.History(ctx, method, params)
}

// pacedWire 模拟单向限速的传输（如慢网 QUIC SendStream.Write 同步阻塞），支持双向内存收发与关闭码记录。
type pacedWire struct {
	bytesPerSec int
	inCh        chan wireMsg
	outCh       chan wireMsg

	mu        sync.Mutex
	closed    bool
	closeCode websocket.StatusCode
	closedCh  chan struct{}
}

type wireMsg struct {
	typ websocket.MessageType
	raw []byte
}

func newPacedWire(bytesPerSec int) *pacedWire {
	return &pacedWire{
		bytesPerSec: bytesPerSec,
		inCh:        make(chan wireMsg, 512),
		outCh:       make(chan wireMsg, 512),
		closedCh:    make(chan struct{}),
	}
}

func (w *pacedWire) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	select {
	case m := <-w.inCh:
		return m.typ, m.raw, nil
	case <-w.closedCh:
		return 0, nil, io.EOF
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
}

func (w *pacedWire) Write(ctx context.Context, typ websocket.MessageType, p []byte) error {
	select {
	case <-w.closedCh:
		return io.EOF
	default:
	}
	if w.bytesPerSec > 0 && len(p) > 0 {
		d := time.Duration(len(p)) * time.Second / time.Duration(w.bytesPerSec)
		if d > 0 {
			timer := time.NewTimer(d)
			select {
			case <-timer.C:
			case <-w.closedCh:
				timer.Stop()
				return io.EOF
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	}
	cp := append([]byte(nil), p...)
	select {
	case w.outCh <- wireMsg{typ: typ, raw: cp}:
		return nil
	case <-w.closedCh:
		return io.EOF
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (w *pacedWire) Close(code websocket.StatusCode, _ string) error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		w.closeCode = code
		close(w.closedCh)
	}
	w.mu.Unlock()
	return nil
}

// testWirePeer 在内存 pacedWire 上模拟一台完成 E2EE 握手的手机，支持按 opFrameChunk 重组大帧。
type testWirePeer struct {
	t      *testing.T
	w      *pacedWire
	conn   *conn
	sess   *session // 对端视角：sendKey/recvKey 与服务端对调
	token  string
	mu     sync.Mutex
	nextID int
}

func newPacedConn(t *testing.T, h Host, bytesPerSec int, caps []string) (*Server, *testWirePeer, func()) {
	t.Helper()
	srv, err := New(t.TempDir(), h, 0)
	if err != nil {
		t.Fatal(err)
	}
	d, _, err := srv.pair.pending(false)
	if err != nil {
		t.Fatal(err)
	}
	// 构造互为镜像的 E2EE 会话状态，跳过明文握手直接测 serve() 调度。
	var sendKey, recvKey, sid [32]byte
	rand.Read(sendKey[:])
	rand.Read(recvKey[:])
	rand.Read(sid[:])
	srvSess := &session{recvKey: recvKey, sendKey: sendKey, id: sid}
	cliSess := &session{recvKey: sendKey, sendKey: recvKey, id: sid}

	w := newPacedWire(bytesPerSec)
	ctx, cancel := context.WithCancel(context.Background())
	c := &conn{
		srv:       srv,
		ws:        w,
		ctx:       ctx,
		cancel:    cancel,
		sess:      srvSess,
		deviceID:  d.ID,
		streams:   map[string]context.CancelFunc{},
		streamGen: map[string]uint64{},
		uploads:   map[string]*upload{},
	}
	c.lastRead.Store(time.Now().UnixNano())
	c.setClientCaps("posse-flutter", 1, caps, "zh-Hans")

	done := make(chan struct{})
	go func() {
		defer close(done)
		c.serve()
		c.stopStreams()
		c.dropUploads()
	}()

	peer := &testWirePeer{t: t, w: w, conn: c, sess: cliSess, token: d.Token}
	cleanup := func() {
		cancel()
		w.Close(websocket.StatusNormalClosure, "test done")
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("serve goroutine did not exit")
		}
		srv.Close()
	}
	t.Cleanup(cleanup)
	return srv, peer, cleanup
}

func (p *testWirePeer) sendJSON(method string, params map[string]any) string {
	p.mu.Lock()
	p.nextID++
	id := "req-" + time.Now().Format("150405.000") + "-" + string(rune('a'+(p.nextID%26))) + "-" + string(rune('0'+(p.nextID%10)))
	raw, _ := json.Marshal(map[string]any{
		"id":          id,
		"deviceToken": p.token,
		"method":      method,
		"params":      params,
	})
	frame := p.sealClient(raw, kindText)
	p.mu.Unlock()
	p.w.inCh <- wireMsg{typ: websocket.MessageBinary, raw: frame}
	return id
}

func (p *testWirePeer) sendBinary(plain []byte) {
	p.mu.Lock()
	frame := p.sealClient(plain, kindBinary)
	p.mu.Unlock()
	p.w.inCh <- wireMsg{typ: websocket.MessageBinary, raw: frame}
}

func (p *testWirePeer) sealClient(payload []byte, kind byte) []byte {
	// 客户端方向为 dirMobileToDesktop，复用 session.nonce 算法加密。
	n := p.sess.sendN
	p.sess.sendN++
	nonce := p.sess.nonce(dirMobileToDesktop, kind, n)
	return secretbox.Seal([]byte{kind}, payload, &nonce, &p.sess.sendKey)
}

func (p *testWirePeer) readFrame(timeout time.Duration) (wireKind byte, plain []byte, ok bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case m := <-p.w.outCh:
		kind, payload, err := openDesktopFrame(p.sess, m.raw)
		if err != nil {
			p.t.Fatalf("openDesktopFrame failed: %v", err)
		}
		return kind, payload, true
	case <-timer.C:
		return 0, nil, false
	}
}

func inflateRawTest(t *testing.T, comp []byte) []byte {
	t.Helper()
	r := flate.NewReader(bytes.NewReader(comp))
	defer r.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("inflate failed: %v", err)
	}
	return out
}

func openDesktopFrame(s *session, raw []byte) (byte, []byte, error) {
	if len(raw) < 1+secretbox.Overhead {
		return 0, nil, errors.New("short frame")
	}
	wireKind := raw[0]
	nonce := s.nonce(dirDesktopToMobile, wireKind, s.recvN)
	plain, ok := secretbox.Open(nil, raw[1:], &nonce, &s.recvKey)
	if !ok {
		return 0, nil, errors.New("decrypt failed")
	}
	s.recvN++
	if (wireKind & kindFlagDeflate) != 0 {
		r := flate.NewReader(bytes.NewReader(plain))
		out, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			return 0, nil, err
		}
		return wireKind & 0x7f, out, nil
	}
	return wireKind, plain, nil
}

// TestChunkedSlowWriteDoesNotStarvePing 验证在 160 KB/s 慢网发送 ~200 KB 不可压缩大 JSON 期间，
// 并发连续 6 次 runtime.ping 每次都能在片间插队快速返回，且读循环不冻结、不误触发 stallQuiet。
func TestChunkedSlowWriteDoesNotStarvePing(t *testing.T) {
	oldStallWrite, oldStallQuiet := stallWrite, stallQuiet
	stallWrite, stallQuiet = 200*time.Millisecond, 600*time.Millisecond
	t.Cleanup(func() { stallWrite, stallQuiet = oldStallWrite, oldStallQuiet })

	// 160 KB 随机 base64（不可压缩），压缩尝试净省不足，最终约 213 KB 按 16 KB 切成 14 片；
	// 限速 160 KB/s 时整包约 1.35s，每片仅 ~100ms，ping 可稳插在片间返回。
	rnd := make([]byte, 160<<10)
	rand.Read(rnd)
	bigPayload := base64.StdEncoding.EncodeToString(rnd)

	h := &customHistoryHost{
		fakeHost: &fakeHost{},
		historyFn: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return map[string]any{"sessions": []any{map[string]any{"blob": bigPayload}}}, nil
		},
	}
	_, peer, _ := newPacedConn(t, h, 160<<10, []string{"posse.history.v1", deflateCap, chunkCap})

	histID := peer.sendJSON("history.list", map[string]any{})

	var (
		chunkCount  int
		pingReplies int
		activeID    uint32
		activeFlags byte
		activeTotal uint32
		assembled   bytes.Buffer
		histDone    bool
	)

	// 收到第一片 opFrameChunk 后立刻并发连发 6 次 runtime.ping，校验它们在历史大包写完前就插队回来。
	pingsSent := false
	pingIDs := map[string]time.Time{}
	var maxPingRTT time.Duration

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) && (!histDone || pingReplies < 6) {
		kind, plain, ok := peer.readFrame(3 * time.Second)
		if !ok {
			t.Fatalf("timed out waiting frame (chunks=%d pings=%d histDone=%v)", chunkCount, pingReplies, histDone)
		}
		if kind == kindBinary && isFrameChunkFrame(plain) {
			flags := plain[3]
			msgID := binary.LittleEndian.Uint32(plain[4:8])
			totalLen := binary.LittleEndian.Uint32(plain[8:12])
			body := plain[frameChunkHeader:]
			if len(body) > frameChunkSize {
				t.Fatalf("chunk body %d exceeds frameChunkSize %d", len(body), frameChunkSize)
			}
			if activeID == 0 {
				activeID, activeFlags, activeTotal = msgID, flags&^chunkFlagFinal, totalLen
			} else if msgID != activeID || (flags&^chunkFlagFinal) != activeFlags || totalLen != activeTotal {
				t.Fatalf("inconsistent chunk header: got (%d,%x,%d) want (%d,%x,%d)", msgID, flags, totalLen, activeID, activeFlags, activeTotal)
			}
			assembled.Write(body)
			chunkCount++
			if !pingsSent {
				pingsSent = true
				go func() {
					for range 6 {
						id := peer.sendJSON("runtime.ping", map[string]any{})
						peer.mu.Lock()
						pingIDs[id] = time.Now()
						peer.mu.Unlock()
						time.Sleep(60 * time.Millisecond)
					}
				}()
			}
			if (flags & chunkFlagFinal) != 0 {
				if uint32(assembled.Len()) != activeTotal {
					t.Fatalf("assembled len %d != total %d", assembled.Len(), activeTotal)
				}
				raw := assembled.Bytes()
				if (flags & chunkFlagDeflate) != 0 {
					raw = inflateRawTest(t, raw)
				}
				var msg map[string]any
				if err := json.Unmarshal(raw, &msg); err != nil {
					t.Fatalf("unmarshal assembled json: %v", err)
				}
				if msg["id"] != histID || msg["ok"] != true {
					t.Fatalf("unexpected assembled history reply: %v", msg["id"])
				}
				histDone = true
			}
			continue
		}
		if kind == kindText {
			var msg map[string]any
			if err := json.Unmarshal(plain, &msg); err != nil {
				t.Fatalf("unmarshal json: %v", err)
			}
			id, _ := msg["id"].(string)
			peer.mu.Lock()
			sentAt, isPing := pingIDs[id]
			peer.mu.Unlock()
			if isPing {
				rtt := time.Since(sentAt)
				if rtt > maxPingRTT {
					maxPingRTT = rtt
				}
				pingReplies++
				if histDone && pingReplies == 1 {
					t.Fatal("first ping waited until after entire history.list finished")
				}
			}
		}
	}
	if !histDone || pingReplies != 6 {
		t.Fatalf("incomplete: histDone=%v pingReplies=%d chunks=%d", histDone, pingReplies, chunkCount)
	}
	if chunkCount < 10 {
		t.Fatalf("expected >= 10 chunks for 213KB payload, got %d", chunkCount)
	}
	if maxPingRTT > 600*time.Millisecond {
		t.Fatalf("max ping RTT %v exceeded 600ms (starved by chunked write)", maxPingRTT)
	}
}

// TestUploadAckCoalescingDoesNotOverflowHighQ 验证慢下行期间连续涌入 200 片 opUploadChunk 时，
// opUploadAck 通过 ackWake 合并写出，既不撑爆 highQ 断连，也能收到最终完整累计确认。
func TestUploadAckCoalescingDoesNotOverflowHighQ(t *testing.T) {
	rnd := make([]byte, 96<<10)
	rand.Read(rnd)
	bigPayload := base64.StdEncoding.EncodeToString(rnd)

	h := &customHistoryHost{
		fakeHost: &fakeHost{},
		historyFn: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return map[string]any{"sessions": []any{map[string]any{"blob": bigPayload}}}, nil
		},
	}
	_, peer, _ := newPacedConn(t, h, 200<<10, []string{"posse.history.v1", "posse.bulk.v1", chunkCap})

	const totalChunks = 200
	const chunkBytes = 1024
	startID := peer.sendJSON("clipboard.startImageUpload", map[string]any{"expectedBytes": totalChunks * chunkBytes})

	var uploadBlob uint32
	for {
		kind, plain, ok := peer.readFrame(2 * time.Second)
		if !ok {
			t.Fatal("timed out waiting startImageUpload reply")
		}
		if kind == kindText {
			var m map[string]any
			json.Unmarshal(plain, &m)
			if m["id"] == startID {
				uploadBlob = uint32(m["result"].(map[string]any)["blob"].(float64))
				break
			}
		}
	}

	// 启动慢下行大响应，同时一口气灌入 200 片上传块（超过 highQueueSize=128）。
	peer.sendJSON("history.list", map[string]any{})
	part := bytes.Repeat([]byte{'A'}, chunkBytes)
	for range totalChunks {
		peer.sendBinary(bulkFrame(opUploadChunk, uploadBlob, part))
	}
	pingID := peer.sendJSON("runtime.ping", map[string]any{})

	var (
		lastAck  uint64
		ackCount int
		gotPing  bool
	)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (lastAck < totalChunks*chunkBytes || !gotPing) {
		kind, plain, ok := peer.readFrame(2 * time.Second)
		if !ok {
			t.Fatalf("timed out: lastAck=%d gotPing=%v", lastAck, gotPing)
		}
		if kind == kindBinary {
			if op, id, body, ok := parseBulk(plain); ok && op == opUploadAck && id == uploadBlob && len(body) == 8 {
				n := binary.LittleEndian.Uint64(body)
				if n <= lastAck {
					t.Fatalf("non-monotonic ack: %d <= %d", n, lastAck)
				}
				lastAck = n
				ackCount++
			}
			continue
		}
		if kind == kindText {
			var m map[string]any
			json.Unmarshal(plain, &m)
			if m["id"] == pingID && m["ok"] == true {
				gotPing = true
			}
		}
	}
	if lastAck != totalChunks*chunkBytes || !gotPing {
		t.Fatalf("lastAck=%d want %d, gotPing=%v", lastAck, totalChunks*chunkBytes, gotPing)
	}
	if ackCount >= totalChunks {
		t.Fatalf("expected upload acks to coalesce during slow write, got %d acks for %d chunks", ackCount, totalChunks)
	}
}

// TestOversizedReplyReturnsErrorWithoutDroppingConn 验证超过 8 MiB 的未压缩大响应不会发超限 opFrameChunk 炸断连接，
// 而是回 response_too_large 错误帧，后续 runtime.ping 照常通信。
func TestOversizedReplyReturnsErrorWithoutDroppingConn(t *testing.T) {
	// 8.5 MiB 随机不可压缩数据（跳过 deflate 且超过 maxFramePayloadBytes=8MiB）
	rnd := make([]byte, (6<<20)+(512<<10))
	rand.Read(rnd)
	overPayload := base64.StdEncoding.EncodeToString(rnd) // ~8.67 MiB

	h := &customHistoryHost{
		fakeHost: &fakeHost{},
		historyFn: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return map[string]any{"huge": overPayload}, nil
		},
	}
	_, peer, _ := newPacedConn(t, h, 0, []string{"posse.history.v1", deflateCap, chunkCap})

	bigID := peer.sendJSON("history.list", map[string]any{})
	kind, plain, ok := peer.readFrame(5 * time.Second)
	if !ok || kind != kindText {
		t.Fatalf("expected error json frame, got ok=%v kind=%d", ok, kind)
	}
	var m map[string]any
	if err := json.Unmarshal(plain, &m); err != nil {
		t.Fatal(err)
	}
	if m["id"] != bigID || m["ok"] != false {
		t.Fatalf("expected ok=false for oversized reply, got %v", m)
	}
	errObj, _ := m["error"].(map[string]any)
	if errObj["code"] != "response_too_large" {
		t.Fatalf("error code = %v, want response_too_large", errObj["code"])
	}

	// 连接仍保持存活
	pingID := peer.sendJSON("runtime.ping", map[string]any{})
	kind, plain, ok = peer.readFrame(2 * time.Second)
	if !ok || kind != kindText {
		t.Fatalf("ping failed after oversized reply: ok=%v kind=%d", ok, kind)
	}
	m = nil
	json.Unmarshal(plain, &m)
	if m["id"] != pingID || m["ok"] != true {
		t.Fatalf("unexpected ping reply: %v", m)
	}
}

// TestChunkFallbackForLegacyClientWithoutCap 验证未声明 posse.chunk.v1 的旧客户端仍收到单帧完整响应。
func TestChunkFallbackForLegacyClientWithoutCap(t *testing.T) {
	rnd := make([]byte, 40<<10)
	rand.Read(rnd)
	payload := base64.StdEncoding.EncodeToString(rnd) // ~53 KB > 24 KB

	h := &customHistoryHost{
		fakeHost: &fakeHost{},
		historyFn: func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return map[string]any{"blob": payload}, nil
		},
	}
	_, peer, _ := newPacedConn(t, h, 0, []string{"posse.history.v1"})

	reqID := peer.sendJSON("history.list", map[string]any{})
	kind, plain, ok := peer.readFrame(2 * time.Second)
	if !ok || kind != kindText {
		t.Fatalf("legacy client expected single kindText frame, got ok=%v kind=%d", ok, kind)
	}
	var m map[string]any
	if err := json.Unmarshal(plain, &m); err != nil {
		t.Fatal(err)
	}
	if m["id"] != reqID || m["ok"] != true {
		t.Fatalf("unexpected reply: %v", m)
	}
}

// TestBinaryLargeFrameChunkInterleaving 验证不可压缩 48 KB 二进制帧（如终端快照）能走 opFrameChunk (flagBinary=1)
// 与高优控制帧交错发送，重组后逐字节一致。
func TestBinaryLargeFrameChunkInterleaving(t *testing.T) {
	rnd := make([]byte, 48<<10)
	rand.Read(rnd)

	h := &fakeHost{}
	_, peer, _ := newPacedConn(t, h, 0, []string{chunkCap})

	// 另开直接构造的 conn 验证 sendBinary 切分 opFrameChunk + flagBinary。
	srv, err := New(t.TempDir(), h, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	var sendKey, recvKey, sid [32]byte
	rand.Read(sendKey[:])
	rand.Read(recvKey[:])
	rand.Read(sid[:])
	w := newPacedWire(0)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &conn{srv: srv, ws: w, ctx: ctx, cancel: cancel, sess: &session{recvKey: recvKey, sendKey: sendKey, id: sid}}
	c.lastRead.Store(time.Now().UnixNano())
	c.setClientCaps("posse-flutter", 1, []string{chunkCap}, "zh-Hans")
	c.startWriter()
	defer c.stopWriter()

	cliSess := &session{recvKey: sendKey, sendKey: recvKey, id: sid}
	_ = peer

	if err := c.sendBinary(rnd); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	chunks := 0
	for {
		m := <-w.outCh
		kind, plain, err := openDesktopFrame(cliSess, m.raw)
		if err != nil {
			t.Fatal(err)
		}
		if kind != kindBinary || !isFrameChunkFrame(plain) {
			t.Fatalf("expected opFrameChunk binary frame, got kind=%d len=%d", kind, len(plain))
		}
		flags := plain[3]
		if (flags & chunkFlagBinary) == 0 {
			t.Fatalf("expected chunkFlagBinary set, got flags=%x", flags)
		}
		got.Write(plain[frameChunkHeader:])
		chunks++
		if (flags & chunkFlagFinal) != 0 {
			break
		}
	}
	if chunks != 3 || !bytes.Equal(got.Bytes(), rnd) {
		t.Fatalf("chunks=%d len=%d want 3 / %d", chunks, got.Len(), len(rnd))
	}
}

// TestBulkReplyNeverOvertakesBlobChunks 验证 replyBulk 的尾 JSON（< 1 KB）严格排在所有 opBlobChunk 之后送达。
func TestBulkReplyNeverOvertakesBlobChunks(t *testing.T) {
	dir := t.TempDir()
	data := make([]byte, 4*bulkChunk+77)
	rand.Read(data)
	if err := os.WriteFile(filepath.Join(dir, "clip.bin"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	h := &fakeHost{dir: dir}
	_, peer, _ := newPacedConn(t, h, 300<<10, []string{"posse.bulk.v1", chunkCap})

	reqID := peer.sendJSON("files.readRange", map[string]any{
		"worktree": "id:p1::w1", "relativePath": "clip.bin", "offset": 0, "limit": len(data),
	})
	blobChunks := 0
	var got bytes.Buffer
	for {
		kind, plain, ok := peer.readFrame(3 * time.Second)
		if !ok {
			t.Fatal("timed out waiting bulk frames")
		}
		if kind == kindBinary {
			if op, _, body, ok := parseBulk(plain); ok && op == opBlobChunk {
				blobChunks++
				got.Write(body)
				continue
			}
		}
		if kind == kindText {
			var m map[string]any
			json.Unmarshal(plain, &m)
			if m["id"] == reqID {
				if blobChunks != 5 || !bytes.Equal(got.Bytes(), data) {
					t.Fatalf("reply arrived before all blobs: chunks=%d bytes=%d/%d", blobChunks, got.Len(), len(data))
				}
				return
			}
		}
	}
}

// TestUnauthorizedFailDeliveredBeforeClose4001 验证设备令牌撤销后 4001 报错帧必须在 Close(4001) 前写出。
func TestUnauthorizedFailDeliveredBeforeClose4001(t *testing.T) {
	h := &fakeHost{}
	srv, peer, _ := newPacedConn(t, h, 0, []string{chunkCap})

	// 先认证成为正式设备再撤销，确保随后请求触发 4001 Unauthorized 路径
	dev, ok := srv.pair.auth(peer.token)
	if !ok {
		t.Fatal("failed to activate device token")
	}
	if _, err := srv.RemoveDevice(dev.ID); err != nil {
		t.Fatal(err)
	}
	reqID := peer.sendJSON("runtime.ping", map[string]any{})

	kind, plain, ok := peer.readFrame(2 * time.Second)
	if !ok || kind != kindText {
		t.Fatalf("expected unauthorized error frame before close, got ok=%v kind=%d", ok, kind)
	}
	var m map[string]any
	json.Unmarshal(plain, &m)
	if m["id"] != reqID || m["ok"] != false {
		t.Fatalf("unexpected frame: %v", m)
	}
	errObj, _ := m["error"].(map[string]any)
	if errObj["code"] != "unauthorized" {
		t.Fatalf("code = %v, want unauthorized", errObj["code"])
	}
	// 确认连接随后被以 4001 关闭
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		peer.w.mu.Lock()
		closed, code := peer.w.closed, peer.w.closeCode
		peer.w.mu.Unlock()
		if closed {
			if code != 4001 {
				t.Fatalf("close code = %d, want 4001", code)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("wire was not closed after unauthorized error")
}

// TestWriterFailureWakesBlockedNormalSenders 验证底层写报错时排队的 normQ 发送方全部立即返回错误，不泄漏协程。
func TestWriterFailureWakesBlockedNormalSenders(t *testing.T) {
	w := newPacedWire(0)
	var sendKey, recvKey, sid [32]byte
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &conn{ws: w, ctx: ctx, cancel: cancel, sess: &session{recvKey: recvKey, sendKey: sendKey, id: sid}}
	c.lastRead.Store(time.Now().UnixNano())
	c.startWriter()

	// 先关闭 wire 制造写错误
	w.Close(websocket.StatusInternalError, "broken")

	var wg sync.WaitGroup
	var failed atomic.Int32
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.sendJSON(map[string]any{"x": 1}); err != nil {
				failed.Add(1)
			}
		}()
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked senders were not woken after writer failure")
	}
	if failed.Load() != 8 {
		t.Fatalf("failed = %d, want 8", failed.Load())
	}
	c.stopWriter()
}

type snippetsAndHostInfoHost struct {
	*fakeHost
	snippetsFn func(locale string) snippets.ListResult
	hostInfoFn func(ctx context.Context) (HostInfo, error)
}

func (h *snippetsAndHostInfoHost) SnippetsRev() int64 { return 1 }
func (h *snippetsAndHostInfoHost) SnippetsList(locale string) snippets.ListResult {
	if h.snippetsFn != nil {
		return h.snippetsFn(locale)
	}
	return snippets.ListResult{Rev: 1}
}
func (h *snippetsAndHostInfoHost) SnippetsSave(locale, id, title, text string, pinned bool) (snippets.MutateResult, error) {
	return snippets.MutateResult{}, nil
}
func (h *snippetsAndHostInfoHost) SnippetsDelete(locale, id string) (snippets.MutateResult, error) {
	return snippets.MutateResult{}, nil
}
func (h *snippetsAndHostInfoHost) SnippetsReorder(locale string, ids, pinnedIDs []string, hasPinned bool) (snippets.MutateResult, error) {
	return snippets.MutateResult{}, nil
}
func (h *snippetsAndHostInfoHost) HostInfo(ctx context.Context) (HostInfo, error) {
	if h.hostInfoFn != nil {
		return h.hostInfoFn(ctx)
	}
	return HostInfo{Version: "test"}, nil
}
func (h *snippetsAndHostInfoHost) HostMemory(ctx context.Context, expanded []string) (rpc.DaemonMemoryResult, error) {
	return rpc.DaemonMemoryResult{}, nil
}
func (h *snippetsAndHostInfoHost) SetHostAutostart(ctx context.Context, enabled bool) (rpc.AutostartStatus, error) {
	return rpc.AutostartStatus{}, nil
}

// TestReadLoopNotBlockedBySnippetsOrSyncFailsWhenNormQFull 回归 P0-1：
// normQ 已满阻塞期间，发送 snippets.list 及同步校验报错请求，读循环不卡死，runtime.ping 仍可经 highQ 快速返回。
func TestReadLoopNotBlockedBySnippetsOrSyncFailsWhenNormQFull(t *testing.T) {
	snippetsEntered := make(chan struct{}, 1)
	snippetsRelease := make(chan struct{})
	defer close(snippetsRelease)

	h := &snippetsAndHostInfoHost{
		fakeHost: &fakeHost{},
		snippetsFn: func(locale string) snippets.ListResult {
			select {
			case snippetsEntered <- struct{}{}:
			default:
			}
			<-snippetsRelease
			return snippets.ListResult{Rev: 2}
		},
	}
	// 128 KB/s 写速 + 20 个 32 KiB 正常帧（每个切成 2 片，每片 ~125ms），既把 normQ(16) 塞满，
	// 又保证片间每 125ms 即可排空 highQ 返回高优控制帧。
	_, peer, _ := newPacedConn(t, h, 128<<10, []string{
		"posse.snippets.v1",
		"posse.media.v1",
		"posse.tools.v1",
		"posse.cheatsheet.v1",
		deflateCap,
		chunkCap,
	})

	// 先完成一次 ping 往返，确保 serve() 已执行 startWriter() 初始化 normQ/highQ。
	initPing := peer.sendJSON("runtime.ping", map[string]any{})
	if _, p, ok := peer.readFrame(2 * time.Second); !ok {
		t.Fatal("initial ping timed out")
	} else {
		var m map[string]any
		json.Unmarshal(p, &m)
		if m["id"] != initPing || m["ok"] != true {
			t.Fatalf("unexpected initial ping reply: %v", m)
		}
	}

	// 往 normQ 灌满 20 个 32 KiB 普通响应占用 writerLoop 与 normQ(16)
	filler := bytes.Repeat([]byte{'X'}, 32<<10)
	for range 20 {
		go func() {
			_ = peer.conn.enqueueNormal(kindText, filler, len(filler))
		}()
	}
	// 等 normQ 接近满
	time.Sleep(50 * time.Millisecond)

	// 依次发送慢 snippets.list 以及同步参数校验失败的 media / tools / cheatsheet
	peer.sendJSON("snippets.list", map[string]any{})
	mediaErrID := peer.sendJSON("session.media", map[string]any{"agent": "invalid"})
	toolsErrID := peer.sendJSON("session.tools", map[string]any{"agent": "invalid"})
	cheatErrID := peer.sendJSON("terminal.cheatsheet", map[string]any{"agent": ""})
	pingID := peer.sendJSON("runtime.ping", map[string]any{})

	want := map[string]bool{
		mediaErrID: false,
		toolsErrID: false,
		cheatErrID: false,
		pingID:     false,
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		kind, plain, ok := peer.readFrame(1500 * time.Millisecond)
		if !ok {
			t.Fatalf("read loop blocked waiting on normQ, remaining=%v", want)
		}
		if kind != kindText {
			continue
		}
		var m map[string]any
		if json.Unmarshal(plain, &m) != nil {
			continue
		}
		if id, _ := m["id"].(string); id != "" {
			if _, tracked := want[id]; tracked {
				want[id] = true
			}
		}
		allDone := true
		for _, done := range want {
			if !done {
				allDone = false
				break
			}
		}
		if allDone {
			return
		}
	}
	t.Fatalf("did not receive all high-priority responses in time: %v", want)
}

// TestAsyncBusyDoesNotLeakHostSlotsOrUploadFile 回归 P0-2：
// asyncSem 满载回 busy 时，不泄漏 Server.hostInFlight 槽位，且被拒的 commitImageUpload 会同步清理 .part 临时文件。
func TestAsyncBusyDoesNotLeakHostSlotsOrUploadFile(t *testing.T) {
	h := &snippetsAndHostInfoHost{fakeHost: &fakeHost{}}
	srv, peer, _ := newPacedConn(t, h, 0, []string{"posse.host.v1", "posse.bulk.v1", chunkCap})
	c := peer.conn

	// 1. 先准备一个真实的二进制分片上传，在磁盘上落地 .part 临时文件
	beginID := peer.sendJSON("clipboard.startImageUpload", map[string]any{"expectedBytes": 16})
	_, plain, ok := peer.readFrame(2 * time.Second)
	if !ok {
		t.Fatal("startImageUpload timed out")
	}
	var beginResp map[string]any
	json.Unmarshal(plain, &beginResp)
	if beginResp["id"] != beginID || beginResp["ok"] != true {
		t.Fatalf("startImageUpload failed: %v", beginResp)
	}
	resMap := beginResp["result"].(map[string]any)
	uploadID := resMap["uploadId"].(string)
	blobID := uint32(resMap["blob"].(float64))
	peer.sendBinary(bulkFrame(opUploadChunk, blobID, bytes.Repeat([]byte{'B'}, 16)))

	// 等待服务器写完上传块并回 ACK，确保 .part 文件已创建
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		kind, p, ok := peer.readFrame(2 * time.Second)
		if !ok {
			t.Fatal("upload ack timed out")
		}
		if kind == kindBinary {
			if op, id, _, ok := parseBulk(p); ok && op == opUploadAck && id == blobID {
				break
			}
		}
	}

	// 记录当前 .part 文件路径
	c.smu.Lock()
	u := c.uploads[uploadID]
	var partPath string
	if u != nil && u.file != nil {
		partPath = u.file.Name()
	}
	c.smu.Unlock()
	if partPath == "" {
		t.Fatal("expected upload .part file to be created")
	}
	if _, err := os.Stat(partPath); err != nil {
		t.Fatalf("expected .part file on disk: %v", err)
	}

	// 2. 占满全部 32 个 c.asyncSem 槽位
	for range maxAsyncInFlight {
		c.asyncSem <- struct{}{}
	}

	// 连续发 5 次 posse.host.info（超过 hostGlobalConcurrency=4）与 1 次 commitImageUpload，全部应返回 busy
	busyIDs := make(map[string]bool)
	for range 5 {
		busyIDs[peer.sendJSON("posse.host.info", map[string]any{})] = false
	}
	commitID := peer.sendJSON("clipboard.commitImageUpload", map[string]any{"uploadId": uploadID})
	busyIDs[commitID] = false

	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		kind, p, ok := peer.readFrame(2 * time.Second)
		if !ok {
			t.Fatalf("timed out waiting for busy replies: %v", busyIDs)
		}
		if kind != kindText {
			continue
		}
		var m map[string]any
		json.Unmarshal(p, &m)
		id, _ := m["id"].(string)
		if _, tracked := busyIDs[id]; !tracked {
			continue
		}
		errObj, _ := m["error"].(map[string]any)
		if m["ok"] != false || errObj["code"] != "busy" {
			t.Fatalf("expected busy for %s, got %v", id, m)
		}
		busyIDs[id] = true
		done := true
		for _, v := range busyIDs {
			if !v {
				done = false
				break
			}
		}
		if done {
			break
		}
	}

	// 校验：全局 host 槽位未泄漏，.part 临时文件已被清理
	if got := srv.hostInFlight.Load(); got != 0 {
		t.Fatalf("srv.hostInFlight = %d, want 0 (leaked!)", got)
	}
	if _, err := os.Stat(partPath); !os.IsNotExist(err) {
		t.Fatalf("expected rejected upload .part file %s to be removed, stat err=%v", partPath, err)
	}

	// 3. 释放 asyncSem 后，posse.host.info 应立刻恢复正常成功
	for range maxAsyncInFlight {
		<-c.asyncSem
	}
	okID := peer.sendJSON("posse.host.info", map[string]any{})
	_, p, ok := peer.readFrame(2 * time.Second)
	if !ok {
		t.Fatal("host.info after releasing asyncSem timed out")
	}
	var okResp map[string]any
	json.Unmarshal(p, &okResp)
	if okResp["id"] != okID || okResp["ok"] != true {
		t.Fatalf("expected host.info to succeed after release, got %v", okResp)
	}
}
