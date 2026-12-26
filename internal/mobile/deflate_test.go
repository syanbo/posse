package mobile

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/flate"
	"golang.org/x/crypto/nacl/box"
	"golang.org/x/crypto/nacl/secretbox"

	"posse/internal/host"
	"posse/internal/term"
)

var updateDeflateGolden = flag.Bool("update-deflate-golden", false, "重新生成 testdata/mobile/deflate_vectors.json")

const testMaxInflatedBytes = 8 << 20

type deflateGoldenFile struct {
	Version    int                   `json:"version"`
	Capability string                `json:"capability"`
	Session    deflateGoldenSession  `json:"session"`
	Valid      []deflateValidVector  `json:"valid"`
	Reject     []deflateRejectVector `json:"reject"`
}

type deflateGoldenSession struct {
	RecvKeyHex string `json:"recv_key_hex"`
	SendKeyHex string `json:"send_key_hex"`
	IDHex      string `json:"id_hex"`
}

type deflateValidVector struct {
	Name           string `json:"name"`
	Dir            byte   `json:"dir"`
	Counter        uint64 `json:"counter"`
	BaseKind       byte   `json:"base_kind"`
	WireKind       byte   `json:"wire_kind"`
	Compressed     bool   `json:"compressed"`
	ForcedCompress bool   `json:"forced_compress,omitempty"`
	PlainB64       string `json:"plain_b64"`
	WirePayloadB64 string `json:"wire_payload_b64"`
	FrameB64       string `json:"frame_b64"`
}

type deflateRejectVector struct {
	Name             string `json:"name"`
	Dir              byte   `json:"dir"`
	Counter          uint64 `json:"counter"`
	DeclaredPlainLen int    `json:"declared_plain_len,omitempty"`
	FrameB64         string `json:"frame_b64"`
	Reason           string `json:"reason"`
	AdvancesRecvN    bool   `json:"advances_recv_n"`
}

func deterministicHighEntropy(n int) []byte {
	out := make([]byte, 0, n)
	var ctr [8]byte
	for i := uint64(0); len(out) < n; i++ {
		binary.BigEndian.PutUint64(ctr[:], i)
		sum := sha256.Sum256(append([]byte("posse-a2-incompressible:"), ctr[:]...))
		out = append(out, sum[:]...)
	}
	return out[:n]
}

func deterministicJSONOfLength(target int) []byte {
	prefix := `{"id":"rpc-edge","ok":true,"result":{"items":["alpha","beta","gamma"],"pad":"`
	suffix := `"}}`
	padLen := target - len(prefix) - len(suffix)
	if padLen < 0 {
		panic("target too small")
	}
	const pattern = "worktree-status-item-"
	var b strings.Builder
	b.Grow(target)
	b.WriteString(prefix)
	for b.Len() < len(prefix)+padLen {
		rem := len(prefix) + padLen - b.Len()
		if rem >= len(pattern) {
			b.WriteString(pattern)
		} else {
			b.WriteString(pattern[:rem])
		}
	}
	b.WriteString(suffix)
	return []byte(b.String())
}

func deterministicANSI48K() []byte {
	const total = 48 << 10
	var b bytes.Buffer
	b.Grow(total)
	for i := 0; b.Len() < total; i++ {
		line := "\x1b[32m+ " + strconv.Itoa(i) + ":\x1b[0m internal/mobile/deflate.go: compress payload before secretbox.Seal\r\n" +
			"\x1b[31m- " + strconv.Itoa(i) + ":\x1b[0m internal/mobile/server.go: send raw plaintext frame over wire\r\n"
		if rem := total - b.Len(); rem < len(line) {
			b.WriteString(line[:rem])
		} else {
			b.WriteString(line)
		}
	}
	return b.Bytes()
}

func inflateRawBoundedGo(comp []byte, limit int) ([]byte, error) {
	if len(comp) == 0 {
		return nil, errors.New("empty deflate stream")
	}
	r := flate.NewReader(bytes.NewReader(comp))
	defer r.Close()
	lr := io.LimitReader(r, int64(limit)+1)
	out, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if len(out) > limit {
		return nil, errors.New("inflated payload exceeds limit")
	}
	return out, nil
}

func buildDeflateGoldenFile() (deflateGoldenFile, error) {
	sess := &session{
		recvKey: rep32(0x11),
		sendKey: rep32(0x22),
		id:      rep32(0x33),
	}
	sealDesktop := func(counter uint64, wireKind byte, payload []byte) []byte {
		s := *sess
		s.sendN = counter
		return s.seal(payload, wireKind)
	}
	sealMobile := func(counter uint64, wireKind byte, payload []byte) []byte {
		nonce := sess.nonce(dirMobileToDesktop, wireKind, counter)
		return secretbox.Seal([]byte{wireKind}, payload, &nonce, &sess.recvKey)
	}

	b64enc := base64.StdEncoding.EncodeToString

	// 1. empty_deflate_text（0 B 明文强制压成 0300，校验空负载与 nonce 绑定）
	emptyComp, err := deflateRaw(nil)
	if err != nil {
		return deflateGoldenFile{}, err
	}
	// 2. json_below_1024b（1,023 B 刚好低于阈值）
	json1023 := deterministicJSONOfLength(1023)
	// 3. json_edge_1024b（1,024 B 边界触发压缩）
	json1024 := deterministicJSONOfLength(1024)
	// 4. json_edge_1087b（1,087 B 对齐实测样本 D8）
	json1087 := deterministicJSONOfLength(1087)
	// 5. json_zh_markdown_utf8（中文、emoji、转义引号与 Markdown 代码块）
	zhMsg := map[string]any{
		"id": "rpc-zh",
		"ok": true,
		"result": map[string]any{
			"title": "压缩通道验收 🚀✅🎉",
			"quote": `她说："raw deflate 与 UTF-8 多字节必须逐字节无损"`,
			"body": strings.Repeat(
				"### 终端输出与讨论记录\n```go\nfunc prepareDesktopFrame(plain []byte) {}\n```\n中文说明：跳过 opBlobChunk，保留 17 字节帧开销。\n",
				12,
			),
		},
	}
	zhJSON, err := json.Marshal(zhMsg)
	if err != nil {
		return deflateGoldenFile{}, err
	}
	// 6. binary_term_48k_ansi（16 B streamFrame + 48 KiB ANSI SGR diff）
	term48k := streamFrame(opSnapshotChunk, 7, 42, deterministicANSI48K())
	// 7. incompressible_1050b_fallback（1,050 B 高熵不可压缩字节自动回退 0x01）
	incomp1050 := deterministicHighEntropy(1050)
	// 8. op_blob_chunk_forced_skip（8 B bulkFrame(opBlobChunk) + 2,048 B 全零强制跳过）
	blobZero := bulkFrame(opBlobChunk, 9, make([]byte, 2048))

	makeValid := func(name string, counter uint64, baseKind byte, plain []byte) deflateValidVector {
		wireKind, wirePayload := prepareDesktopFrame(plain, baseKind, true)
		return deflateValidVector{
			Name:           name,
			Dir:            dirDesktopToMobile,
			Counter:        counter,
			BaseKind:       baseKind,
			WireKind:       wireKind,
			Compressed:     (wireKind & kindFlagDeflate) != 0,
			PlainB64:       b64enc(plain),
			WirePayloadB64: b64enc(wirePayload),
			FrameB64:       b64enc(sealDesktop(counter, wireKind, wirePayload)),
		}
	}

	valid := []deflateValidVector{
		{
			Name:           "empty_deflate_text",
			Dir:            dirDesktopToMobile,
			Counter:        0,
			BaseKind:       kindText,
			WireKind:       kindText | kindFlagDeflate,
			Compressed:     true,
			ForcedCompress: true,
			PlainB64:       "",
			WirePayloadB64: b64enc(emptyComp),
			FrameB64:       b64enc(sealDesktop(0, kindText|kindFlagDeflate, emptyComp)),
		},
		makeValid("json_below_1024b", 1, kindText, json1023),
		makeValid("json_edge_1024b", 2, kindText, json1024),
		makeValid("json_edge_1087b", 3, kindText, json1087),
		makeValid("json_zh_markdown_utf8", 4, kindText, zhJSON),
		makeValid("binary_term_48k_ansi", 5, kindBinary, term48k),
		makeValid("incompressible_1050b_fallback", 6, kindBinary, incomp1050),
		makeValid("op_blob_chunk_forced_skip", 7, kindBinary, blobZero),
	}

	// 拒收向量 1：tampered_deflate_flag_rejected（合法 0x00 帧篡改首字节为 0x80）
	tampered := sealDesktop(100, kindText, []byte(`{"id":"rpc-tamper","ok":true}`))
	tampered[0] = kindText | kindFlagDeflate

	// 拒收向量 2：corrupt_deflate_payload（合法 AEAD 0x80 帧，内部为非法 RFC 1951 保留块类型 BTYPE=11）。
	// 注：Dart dart:io 的 ZLibInflateFilter / RawZLibFilter 在 EOF 时不暴露 Z_STREAM_END，仅对 Z_DATA_ERROR 抛错；
	// 传输截断完整性由外层 XSalsa20-Poly1305 AEAD 与服务端 w.Close() 保证，故此处测试双端必拒的非法块类型。
	corruptDeflate := []byte{0x07, 0x00, 0x00, 0x00}
	corruptFrame := sealDesktop(101, kindText|kindFlagDeflate, corruptDeflate)

	// 拒收向量 3：inflate_bomb_over_8mib（10 MiB 全零压缩流，压后约 10 KiB，展开超 8 MiB 上限）
	const bombPlainLen = 10 << 20
	bombComp, err := deflateRaw(make([]byte, bombPlainLen))
	if err != nil {
		return deflateGoldenFile{}, err
	}
	bombFrame := sealDesktop(102, kindText|kindFlagDeflate, bombComp)

	// 拒收向量 4：mobile_to_desktop_deflate_rejected（手机 → 电脑方向非法携带 0x80）
	m2dComp, err := deflateRaw(json1024)
	if err != nil {
		return deflateGoldenFile{}, err
	}
	m2dFrame := sealMobile(103, kindText|kindFlagDeflate, m2dComp)

	reject := []deflateRejectVector{
		{
			Name:          "tampered_deflate_flag_rejected",
			Dir:           dirDesktopToMobile,
			Counter:       100,
			FrameB64:      b64enc(tampered),
			Reason:        "aead_failed",
			AdvancesRecvN: false,
		},
		{
			Name:          "corrupt_deflate_payload",
			Dir:           dirDesktopToMobile,
			Counter:       101,
			FrameB64:      b64enc(corruptFrame),
			Reason:        "corrupt_deflate",
			AdvancesRecvN: true,
		},
		{
			Name:             "inflate_bomb_over_8mib",
			Dir:              dirDesktopToMobile,
			Counter:          102,
			DeclaredPlainLen: bombPlainLen,
			FrameB64:         b64enc(bombFrame),
			Reason:           "inflate_limit",
			AdvancesRecvN:    true,
		},
		{
			Name:          "mobile_to_desktop_deflate_rejected",
			Dir:           dirMobileToDesktop,
			Counter:       103,
			FrameB64:      b64enc(m2dFrame),
			Reason:        "direction_rejected",
			AdvancesRecvN: false,
		},
	}

	return deflateGoldenFile{
		Version:    1,
		Capability: deflateCap,
		Session: deflateGoldenSession{
			RecvKeyHex: hex.EncodeToString(sess.recvKey[:]),
			SendKeyHex: hex.EncodeToString(sess.sendKey[:]),
			IDHex:      hex.EncodeToString(sess.id[:]),
		},
		Valid:  valid,
		Reject: reject,
	}, nil
}

func TestDeflateGoldenVectors(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "mobile", "deflate_vectors.json")
	want, err := buildDeflateGoldenFile()
	if err != nil {
		t.Fatal(err)
	}
	wantBytes, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	wantBytes = append(wantBytes, '\n')

	if *updateDeflateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, wantBytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if !bytes.Equal(raw, wantBytes) {
		t.Fatalf("deflate_vectors.json 与当前 Go 实现不一致（如需更新请带 -update-deflate-golden）")
	}

	var doc deflateGoldenFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	decodeKey := func(h string) [32]byte {
		b, err := hex.DecodeString(h)
		if err != nil || len(b) != 32 {
			t.Fatalf("bad key hex %q", h)
		}
		var out [32]byte
		copy(out[:], b)
		return out
	}
	baseSess := session{
		recvKey: decodeKey(doc.Session.RecvKeyHex),
		sendKey: decodeKey(doc.Session.SendKeyHex),
		id:      decodeKey(doc.Session.IDHex),
	}

	for _, tc := range doc.Valid {
		t.Run("valid/"+tc.Name, func(t *testing.T) {
			plain, err := base64.StdEncoding.DecodeString(tc.PlainB64)
			if err != nil {
				t.Fatal(err)
			}
			wirePayload, err := base64.StdEncoding.DecodeString(tc.WirePayloadB64)
			if err != nil {
				t.Fatal(err)
			}
			frame, err := base64.StdEncoding.DecodeString(tc.FrameB64)
			if err != nil {
				t.Fatal(err)
			}
			if tc.ForcedCompress {
				comp, err := deflateRaw(plain)
				if err != nil {
					t.Fatal(err)
				}
				if hex.EncodeToString(comp) != "0300" {
					t.Fatalf("empty deflate = %x, want 0300", comp)
				}
				if !bytes.Equal(comp, wirePayload) {
					t.Fatal("forced compress payload mismatch")
				}
			} else {
				gotKind, gotPayload := prepareDesktopFrame(plain, tc.BaseKind, true)
				if gotKind != tc.WireKind {
					t.Fatalf("wire kind = 0x%02x, want 0x%02x", gotKind, tc.WireKind)
				}
				if !bytes.Equal(gotPayload, wirePayload) {
					t.Fatal("prepared wire payload mismatch")
				}
			}
			s := baseSess
			s.sendN = tc.Counter
			gotFrame := s.seal(wirePayload, tc.WireKind)
			if !bytes.Equal(gotFrame, frame) {
				t.Fatal("sealed frame mismatch")
			}
			// 手机侧验签并解压校验无损往返
			nonce := baseSess.nonce(dirDesktopToMobile, frame[0], tc.Counter)
			opened, ok := secretbox.Open(nil, frame[1:], &nonce, &baseSess.sendKey)
			if !ok {
				t.Fatal("phone AEAD open failed")
			}
			if tc.Compressed {
				inflated, err := inflateRawBoundedGo(opened, testMaxInflatedBytes)
				if err != nil {
					t.Fatalf("inflate failed: %v", err)
				}
				if !bytes.Equal(inflated, plain) {
					t.Fatal("inflated payload differs from plain")
				}
			} else if !bytes.Equal(opened, plain) {
				t.Fatal("uncompressed payload differs from plain")
			}
		})
	}

	for _, tc := range doc.Reject {
		t.Run("reject/"+tc.Name, func(t *testing.T) {
			frame, err := base64.StdEncoding.DecodeString(tc.FrameB64)
			if err != nil {
				t.Fatal(err)
			}
			switch tc.Reason {
			case "aead_failed":
				nonce := baseSess.nonce(dirDesktopToMobile, frame[0], tc.Counter)
				if _, ok := secretbox.Open(nil, frame[1:], &nonce, &baseSess.sendKey); ok {
					t.Fatal("tampered deflate flag unexpectedly passed AEAD")
				}
			case "corrupt_deflate", "inflate_limit":
				nonce := baseSess.nonce(dirDesktopToMobile, frame[0], tc.Counter)
				opened, ok := secretbox.Open(nil, frame[1:], &nonce, &baseSess.sendKey)
				if !ok {
					t.Fatalf("AEAD open failed for %s", tc.Name)
				}
				if _, err := inflateRawBoundedGo(opened, testMaxInflatedBytes); err == nil {
					t.Fatalf("expected inflate failure for %s", tc.Name)
				}
			case "direction_rejected":
				s := baseSess
				s.recvN = tc.Counter
				if _, _, err := s.openMessage(websocket.MessageBinary, frame); !errors.Is(err, errFrame) {
					t.Fatalf("openMessage err = %v, want errFrame", err)
				}
				if s.recvN != tc.Counter {
					t.Fatalf("recvN moved from %d to %d", tc.Counter, s.recvN)
				}
			default:
				t.Fatalf("unknown reject reason %q", tc.Reason)
			}
		})
	}
}

// deflatePhone 支持接收压缩帧并记录每条原始 wire kind（用于验证协商前后及回退开关行为）。
type deflatePhone struct {
	t          *testing.T
	ws         phoneWire
	sess       *session
	token      string
	n          int
	binary     chan []byte
	resp       chan map[string]any
	held       []map[string]any
	mu         sync.Mutex
	wireFrames [][]byte
	readDone   chan struct{}
}

func dialDeflatePhone(t *testing.T, ws phoneWire, offer testOffer) *deflatePhone {
	t.Helper()
	// 复用现有握手流程，只接管后续读循环以同时支持压缩帧并捕获原始帧。
	ctx := context.Background()
	p0 := handshakePhoneRaw(t, ws, offer)
	dp := &deflatePhone{
		t:        t,
		ws:       ws,
		sess:     p0.sess,
		token:    offer.DeviceToken,
		binary:   make(chan []byte, 256),
		resp:     make(chan map[string]any, 256),
		readDone: make(chan struct{}),
	}
	_ = ctx
	go dp.readLoop()
	return dp
}

// handshakePhoneRaw 完成握手但不启动后台 readLoop，便于测试自定义读循环捕获原始帧。
func handshakePhoneRaw(t *testing.T, ws phoneWire, offer testOffer) *phone {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pub, priv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var cn [32]byte
	rand.Read(cn[:])
	hb, _ := json.Marshal(map[string]any{
		"type": "e2ee_hello", "v": 2, "clientPublicKeyB64": b64(*pub), "clientNonceB64": b64(cn),
		"capabilities": map[string]any{"framing": []int{framingBinary}, "payloadKinds": []string{"text", "binary"}},
		"context":      map[string]any{"protocol": "orca-mobile-e2ee", "initiator": "mobile", "responder": "desktop", "transport": "direct"},
	})
	if err := ws.Write(ctx, websocket.MessageText, hb); err != nil {
		t.Fatal(err)
	}
	_, rb, err := ws.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var r ready
	if err := json.Unmarshal(rb, &r); err != nil {
		t.Fatal(err)
	}
	h, ok := parseHello(hb)
	if !ok {
		t.Fatal("parseHello failed")
	}
	hostPub, ok := decode32(r.DesktopPublicKeyB64)
	if !ok {
		t.Fatal("bad desktop pub")
	}
	dn, ok := decode32(r.DesktopNonceB64)
	if !ok {
		t.Fatal("bad desktop nonce")
	}
	var shared [32]byte
	box.Precompute(&shared, &hostPub, priv)
	s := newSession(shared, transcript(h, r), cn, dn)
	p := &phone{t: t, ws: ws, sess: s, token: offer.DeviceToken}
	p.sendRaw(map[string]any{"type": "e2ee_auth", "v": 2, "transcriptHashB64": b64(s.transcriptHash), "deviceToken": offer.DeviceToken})
	_, ab, err := ws.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plain := p.open(ab, kindText)
	if !strings.Contains(string(plain), "e2ee_authenticated") {
		t.Fatalf("auth reply %s", plain)
	}
	return p
}

func (p *deflatePhone) seal(kind byte, b []byte) []byte {
	s := p.sess
	n := s.recvN
	s.recvN++
	nonce := s.nonce(dirMobileToDesktop, kind, n)
	return secretbox.Seal([]byte{kind}, b, &nonce, &s.recvKey)
}

func (p *deflatePhone) call(method string, params any) string {
	p.n++
	id := "rpc-" + strconv.Itoa(p.n)
	b, _ := json.Marshal(map[string]any{"id": id, "deviceToken": p.token, "method": method, "params": params})
	if err := p.ws.Write(context.Background(), websocket.MessageBinary, p.seal(kindText, b)); err != nil {
		p.t.Fatal(err)
	}
	return id
}

func (p *deflatePhone) readLoop() {
	defer close(p.readDone)
	defer close(p.resp)
	for {
		typ, raw, err := p.ws.Read(context.Background())
		if err != nil {
			return
		}
		if typ != websocket.MessageBinary || len(raw) < 1+secretbox.Overhead {
			p.t.Errorf("bad wire frame: typ=%v len=%d", typ, len(raw))
			return
		}
		p.mu.Lock()
		p.wireFrames = append(p.wireFrames, append([]byte(nil), raw...))
		p.mu.Unlock()

		wireKind := raw[0]
		baseKind := wireKind &^ kindFlagDeflate
		nonce := p.sess.nonce(dirDesktopToMobile, wireKind, p.sess.sendN)
		plain, ok := secretbox.Open(nil, raw[1:], &nonce, &p.sess.sendKey)
		if !ok {
			p.t.Errorf("secretbox.Open failed at counter %d kind 0x%02x", p.sess.sendN, wireKind)
			return
		}
		p.sess.sendN++
		if (wireKind & kindFlagDeflate) != 0 {
			plain, err = inflateRawBoundedGo(plain, testMaxInflatedBytes)
			if err != nil {
				p.t.Errorf("inflate failed at counter %d: %v", p.sess.sendN-1, err)
				return
			}
		}
		if baseKind == kindBinary {
			p.binary <- plain
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(plain, &m); err != nil {
			p.t.Errorf("json unmarshal failed: %v", err)
			return
		}
		p.resp <- m
	}
}

func (p *deflatePhone) next(id string) map[string]any {
	for i, m := range p.held {
		if m["id"] == id {
			p.held = append(p.held[:i], p.held[i+1:]...)
			return m
		}
	}
	timeout := time.After(10 * time.Second)
	for {
		select {
		case m, ok := <-p.resp:
			if !ok {
				p.t.Fatalf("connection closed waiting for %s", id)
			}
			if m["id"] == id {
				return m
			}
			p.held = append(p.held, m)
		case <-timeout:
			p.t.Fatalf("timeout waiting for %s", id)
		}
	}
}

func (p *deflatePhone) takeFrames() [][]byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := p.wireFrames
	p.wireFrames = nil
	return out
}

func (p *deflatePhone) close() {
	p.ws.CloseNow()
	<-p.readDone
}

// 未声明 posse.deflate.v1 的旧手机连新电脑：所有 JSON 与二进制帧保持 0x00/0x01，且逐字节与未压缩 seal 一致。
func TestDeflateOldPhoneByteIdentical(t *testing.T) {
	dir := t.TempDir()
	bigText := strings.Repeat("old-phone-compat-line-with-compressible-text\n", 400)
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(bigText), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, err := New(t.TempDir(), &fakeHost{dir: dir, terms: map[string]*term.Terminal{}}, -1)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	t.Cleanup(srv.Close)
	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	offer := parseTestOffer(t, info)
	ws, _, err := websocket.Dial(context.Background(), offer.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(8 << 20)
	p := dialDeflatePhone(t, ws, offer)
	defer p.close()

	// 声明不包含 posse.deflate.v1 的能力集（模拟旧手机）
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.bulk.v1"},
	})))
	p.takeFrames()

	// 记下当前接收计数，校验下一个大 JSON 响应逐字节等于未压缩 seal
	startN := p.sess.sendN
	reply := p.next(p.call("files.read", map[string]any{"worktree": "id:p1::w1", "relativePath": "big.txt"}))
	res := result(t, reply)
	if got, _ := res["content"].(string); got != bigText {
		t.Fatalf("content mismatch: got %d bytes, want %d", len(got), len(bigText))
	}
	frames := p.takeFrames()
	if len(frames) == 0 {
		t.Fatal("expected at least one wire frame")
	}
	for i, f := range frames {
		if (f[0] & kindFlagDeflate) != 0 {
			t.Fatalf("old phone received compressed frame %d with kind 0x%02x", i, f[0])
		}
	}
	// 将收到的回复帧解出明文并用原始 kindText 重封，必须逐字节相等
	raw := frames[len(frames)-1]
	if raw[0] != kindText {
		t.Fatalf("last frame kind = 0x%02x, want 0x00", raw[0])
	}
	counter := startN + uint64(len(frames)-1)
	nonce := p.sess.nonce(dirDesktopToMobile, kindText, counter)
	plain, ok := secretbox.Open(nil, raw[1:], &nonce, &p.sess.sendKey)
	if !ok {
		t.Fatal("open failed")
	}
	resealed := secretbox.Seal([]byte{kindText}, plain, &nonce, &p.sess.sendKey)
	if !bytes.Equal(raw, resealed) {
		t.Fatal("wire frame is not byte-identical to uncompressed seal")
	}
}

// 双新连接（同时覆盖 WebSocket 与 QUIC）：大 JSON 走 0x80，大终端快照走 0x81，小控制帧保持 0x00/0x01。
func TestDeflateNewPhoneWSAndQUIC(t *testing.T) {
	dir := t.TempDir()
	bigText := strings.Repeat("compressible-rpc-response-payload-for-ws-and-quic\n", 500)
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte(bigText), 0o644); err != nil {
		t.Fatal(err)
	}

	// 启动一个真实终端写入 >48 KiB 可压缩 ANSI 输出，用于验证 opSnapshotChunk 的 0x81 压缩帧。
	tm, err := term.Start(term.Options{
		ID:      "t1",
		Dir:     dir,
		Command: []string{"/bin/sh", "-c", "i=0; while [ $i -lt 900 ]; do printf '\\033[32m+ line %04d: posse deflate terminal snapshot\\033[0m\\n' $i; i=$((i+1)); done; sleep 30"},
		Cols:    80,
		Rows:    24,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tm.Close(time.Second) })
	ht := host.Wrap(tm)
	// 等终端快照攒够 >16 KiB
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		snap, sub := ht.Watch()
		sub.Close()
		if len(snap) >= 16<<10 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	srv, err := New(t.TempDir(), &fakeHost{dir: dir, terms: map[string]*term.Terminal{"t1": tm}, order: []string{"t1"}}, -1)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	t.Cleanup(srv.Close)
	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	offer := parseTestOffer(t, info)

	// 先经 WS 获取 QUIC 端口
	wsBootstrap := dialPhone(t, srv, info)
	qinfo := quicInfoOf(t, wsBootstrap)
	wsBootstrap.ws.CloseNow()

	for _, transport := range []string{"ws", "quic"} {
		t.Run(transport, func(t *testing.T) {
			var w phoneWire
			if transport == "ws" {
				ws, _, err := websocket.Dial(context.Background(), offer.Endpoint, nil)
				if err != nil {
					t.Fatal(err)
				}
				ws.SetReadLimit(8 << 20)
				w = ws
			} else {
				w = dialQUIC(t, "127.0.0.1:"+strconv.Itoa(qinfo.Port), nil)
			}
			p := dialDeflatePhone(t, w, offer)
			defer p.close()

			// 声明能力前：大 JSON 保持未压缩 0x00
			p.takeFrames()
			resBefore := result(t, p.next(p.call("files.read", map[string]any{"worktree": "id:p1::w1", "relativePath": "notes.txt"})))
			if resBefore["content"] != bigText {
				t.Fatal("content before cap mismatch")
			}
			for _, f := range p.takeFrames() {
				if f[0] != kindText {
					t.Fatalf("before cap: got wire kind 0x%02x, want 0x00", f[0])
				}
			}

			// 声明 posse.deflate.v1
			result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
				"client": "posse-flutter", "version": 1, "capabilities": []string{deflateCap},
			})))
			p.takeFrames()

			// 1) 小控制帧 runtime.ping 保持 0x00
			result(t, p.next(p.call("runtime.ping", map[string]any{})))
			pingFrames := p.takeFrames()
			if len(pingFrames) != 1 || pingFrames[0][0] != kindText {
				t.Fatalf("ping frames: count=%d kind=0x%02x, want 0x00", len(pingFrames), pingFrames[0][0])
			}

			// 2) 大 JSON 响应使用 0x80，且线上体积远小于明文
			resAfter := result(t, p.next(p.call("files.read", map[string]any{"worktree": "id:p1::w1", "relativePath": "notes.txt"})))
			if resAfter["content"] != bigText {
				t.Fatal("content after cap mismatch")
			}
			rpcFrames := p.takeFrames()
			if len(rpcFrames) != 1 || rpcFrames[0][0] != kindText|kindFlagDeflate {
				t.Fatalf("large JSON frames: count=%d kind=0x%02x, want 0x80", len(rpcFrames), rpcFrames[0][0])
			}
			if len(rpcFrames[0]) >= len(bigText)/4 {
				t.Fatalf("expected strong compression: wire=%d plain=%d", len(rpcFrames[0]), len(bigText))
			}

			// 3) 订阅终端快照：opSnapshotChunk 走 0x81，opSnapshotEnd 小帧走 0x01
			subID := p.call("terminal.subscribe", map[string]any{"terminal": "t1"})
			_ = p.next(subID) // subscribed
			var gotSnap bytes.Buffer
			for {
				select {
				case bin := <-p.binary:
					if len(bin) < 16 || bin[0] != 0x74 {
						continue
					}
					op := bin[2]
					if op == opSnapshotChunk {
						gotSnap.Write(bin[16:])
					}
					if op == opSnapshotEnd {
						goto snapDone
					}
				case <-time.After(5 * time.Second):
					t.Fatal("timeout waiting for terminal snapshot")
				}
			}
		snapDone:
			if !strings.Contains(gotSnap.String(), "posse deflate terminal snapshot") {
				t.Fatalf("terminal snapshot missing expected output (%d bytes)", gotSnap.Len())
			}
			snapFrames := p.takeFrames()
			sawCompressedBin := false
			sawUncompressedBin := false
			for _, f := range snapFrames {
				if f[0] == kindBinary|kindFlagDeflate {
					sawCompressedBin = true
				}
				if f[0] == kindBinary {
					sawUncompressedBin = true
				}
			}
			if !sawCompressedBin {
				t.Fatal("expected at least one 0x81 compressed binary terminal snapshot frame")
			}
			if !sawUncompressedBin {
				t.Fatal("expected small terminal control frames (e.g. opSnapshotEnd) to stay 0x01")
			}
		})
	}
}

// 声明 posse.deflate.v1 + posse.bulk.v1 时，opBlobChunk 强制跳过压缩（即使内容全零高度可压）。
func TestDeflateSkipsOpBlobChunk(t *testing.T) {
	dir := t.TempDir()
	zeros := make([]byte, 2*bulkChunk) // 128 KiB 全零，若未跳过会被压到几百字节
	if err := os.WriteFile(filepath.Join(dir, "zeros.bin"), zeros, 0o644); err != nil {
		t.Fatal(err)
	}
	bigText := strings.Repeat("verify-deflate-is-active-on-this-connection\n", 200)
	if err := os.WriteFile(filepath.Join(dir, "text.txt"), []byte(bigText), 0o644); err != nil {
		t.Fatal(err)
	}

	srv, err := New(t.TempDir(), &fakeHost{dir: dir, terms: map[string]*term.Terminal{}}, -1)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	t.Cleanup(srv.Close)
	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	offer := parseTestOffer(t, info)
	ws, _, err := websocket.Dial(context.Background(), offer.Endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(8 << 20)
	p := dialDeflatePhone(t, ws, offer)
	defer p.close()

	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.bulk.v1", deflateCap},
	})))
	p.takeFrames()

	// 先确认本连接上普通大 JSON 确实走了 0x80
	result(t, p.next(p.call("files.read", map[string]any{"worktree": "id:p1::w1", "relativePath": "text.txt"})))
	textFrames := p.takeFrames()
	if len(textFrames) != 1 || textFrames[0][0] != kindText|kindFlagDeflate {
		t.Fatalf("expected 0x80 for large JSON, got count=%d kind=0x%02x", len(textFrames), textFrames[0][0])
	}

	// 读取 128 KiB 全零文件：所有 opBlobChunk 必须保持 0x01 未压缩
	part := result(t, p.next(p.call("files.readRange", map[string]any{
		"worktree": "id:p1::w1", "relativePath": "zeros.bin", "offset": 0, "limit": len(zeros),
	})))
	blobID := uint32(part["blobs"].(map[string]any)["content"].(float64))
	var reassembled []byte
	chunks := 0
	for len(p.binary) > 0 {
		op, id, payload, ok := parseBulk(<-p.binary)
		if !ok || op != opBlobChunk || id != blobID {
			t.Fatalf("unexpected bulk frame: ok=%v op=%d id=%d", ok, op, id)
		}
		reassembled = append(reassembled, payload...)
		chunks++
	}
	if chunks != 2 || !bytes.Equal(reassembled, zeros) {
		t.Fatalf("blob mismatch: chunks=%d len=%d", chunks, len(reassembled))
	}
	for i, f := range p.takeFrames() {
		if f[0] == kindBinary|kindFlagDeflate {
			t.Fatalf("opBlobChunk frame %d was compressed (0x81)", i)
		}
	}
}

// 验证环境变量（POSSE_DISABLE_MOBILE_DEFLATE=1 / POSSE_MOBILE_DEFLATE=0）与 Server.disableDeflate 回退开关。
func TestDeflateRollbackSwitches(t *testing.T) {
	dir := t.TempDir()
	bigText := strings.Repeat("rollback-switch-verification-payload-line\n", 200)
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(bigText), 0o644); err != nil {
		t.Fatal(err)
	}

	runCheck := func(t *testing.T, srv *Server, wantCompressed bool) {
		t.Helper()
		info, err := srv.Pair(false, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		offer := parseTestOffer(t, info)
		ws, _, err := websocket.Dial(context.Background(), offer.Endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		ws.SetReadLimit(8 << 20)
		p := dialDeflatePhone(t, ws, offer)
		defer p.close()

		result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
			"client": "posse-flutter", "version": 1, "capabilities": []string{deflateCap},
		})))
		p.takeFrames()

		res := result(t, p.next(p.call("files.read", map[string]any{"worktree": "id:p1::w1", "relativePath": "big.txt"})))
		if res["content"] != bigText {
			t.Fatal("content mismatch")
		}
		frames := p.takeFrames()
		if len(frames) != 1 {
			t.Fatalf("got %d frames, want 1", len(frames))
		}
		gotCompressed := (frames[0][0] & kindFlagDeflate) != 0
		if gotCompressed != wantCompressed {
			t.Fatalf("wire kind = 0x%02x (compressed=%v), want compressed=%v", frames[0][0], gotCompressed, wantCompressed)
		}
	}

	t.Run("env_POSSE_DISABLE_MOBILE_DEFLATE=1", func(t *testing.T) {
		t.Setenv("POSSE_DISABLE_MOBILE_DEFLATE", "1")
		srv, err := New(t.TempDir(), &fakeHost{dir: dir, terms: map[string]*term.Terminal{}}, -1)
		if err != nil {
			t.Fatal(err)
		}
		srv.port = 0
		t.Cleanup(srv.Close)
		runCheck(t, srv, false)
	})

	t.Run("env_POSSE_MOBILE_DEFLATE=0", func(t *testing.T) {
		t.Setenv("POSSE_MOBILE_DEFLATE", "0")
		srv, err := New(t.TempDir(), &fakeHost{dir: dir, terms: map[string]*term.Terminal{}}, -1)
		if err != nil {
			t.Fatal(err)
		}
		srv.port = 0
		t.Cleanup(srv.Close)
		runCheck(t, srv, false)
	})

	t.Run("server_disableDeflate_toggle", func(t *testing.T) {
		srv, err := New(t.TempDir(), &fakeHost{dir: dir, terms: map[string]*term.Terminal{}}, -1)
		if err != nil {
			t.Fatal(err)
		}
		srv.port = 0
		t.Cleanup(srv.Close)
		srv.disableDeflate.Store(true)
		runCheck(t, srv, false)
		srv.disableDeflate.Store(false)
		runCheck(t, srv, true)
	})
}

// 并发压力测试：多 goroutine 同时走 sendJSON/sendBinary 验证池化 writer 与锁外压缩无数据竞争。
func TestDeflateConcurrentSendRaceFree(t *testing.T) {
	var sentMu sync.Mutex
	var sentFrames [][]byte
	w := &captureWire{onWrite: func(p []byte) {
		sentMu.Lock()
		sentFrames = append(sentFrames, append([]byte(nil), p...))
		sentMu.Unlock()
	}}
	sess := &session{recvKey: rep32(1), sendKey: rep32(2), id: rep32(3)}
	c := &conn{
		ws:   w,
		ctx:  context.Background(),
		sess: sess,
		caps: map[string]struct{}{deflateCap: {}},
	}

	const workers = 8
	const perWorker = 10
	bigStr := strings.Repeat("concurrent-deflate-frame-payload-", 120)
	var wg sync.WaitGroup
	for g := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range perWorker {
				if (id+i)%2 == 0 {
					if err := c.sendJSON(map[string]any{"g": id, "i": i, "data": bigStr}); err != nil {
						t.Errorf("sendJSON: %v", err)
					}
				} else {
					if err := c.sendBinary(streamFrame(opOutput, uint32(id), uint64(i), []byte(bigStr))); err != nil {
						t.Errorf("sendBinary: %v", err)
					}
				}
			}
		}(g)
	}
	wg.Wait()

	if len(sentFrames) != workers*perWorker {
		t.Fatalf("sent %d frames, want %d", len(sentFrames), workers*perWorker)
	}
	// 按顺序用手机侧解密解压所有帧，验证计数器严格单调且每帧无损还原。
	for i, f := range sentFrames {
		wireKind := f[0]
		if (wireKind & kindFlagDeflate) == 0 {
			t.Fatalf("frame %d expected compressed kind, got 0x%02x", i, wireKind)
		}
		nonce := sess.nonce(dirDesktopToMobile, wireKind, uint64(i))
		opened, ok := secretbox.Open(nil, f[1:], &nonce, &sess.sendKey)
		if !ok {
			t.Fatalf("frame %d open failed", i)
		}
		plain, err := inflateRawBoundedGo(opened, testMaxInflatedBytes)
		if err != nil {
			t.Fatalf("frame %d inflate failed: %v", i, err)
		}
		if !bytes.Contains(plain, []byte("concurrent-deflate-frame-payload-")) {
			t.Fatalf("frame %d content corrupted", i)
		}
	}
}

// 手机 → 电脑方向携带压缩标志（0x80/0x81）或未知标志一律被拒且不推进 recvN，后续合法帧仍可正常解开。
func TestDeflateMobileToDesktopRejected(t *testing.T) {
	s := &session{recvKey: rep32(9), id: rep32(8)}
	sealFromMobile := func(kind byte, n uint64, p []byte) []byte {
		nonce := s.nonce(dirMobileToDesktop, kind, n)
		return secretbox.Seal([]byte{kind}, p, &nonce, &s.recvKey)
	}
	comp, err := deflateRaw(deterministicJSONOfLength(1200))
	if err != nil {
		t.Fatal(err)
	}
	for _, badKind := range []byte{kindText | kindFlagDeflate, kindBinary | kindFlagDeflate, 0x82, 0x40} {
		if _, _, err := s.openMessage(websocket.MessageBinary, sealFromMobile(badKind, 0, comp)); !errors.Is(err, errFrame) {
			t.Fatalf("kind 0x%02x: err=%v, want errFrame", badKind, err)
		}
		if s.recvN != 0 {
			t.Fatalf("kind 0x%02x advanced recvN to %d", badKind, s.recvN)
		}
	}
	kind, plain, err := s.openMessage(websocket.MessageBinary, sealFromMobile(kindText, 0, []byte(`{"ok":true}`)))
	if err != nil || kind != kindText || string(plain) != `{"ok":true}` {
		t.Fatalf("valid frame after rejection failed: kind=%d plain=%q err=%v", kind, plain, err)
	}
}

type captureWire struct {
	onWrite func([]byte)
}

func (w *captureWire) Read(context.Context) (websocket.MessageType, []byte, error) {
	return 0, nil, io.EOF
}

func (w *captureWire) Write(_ context.Context, _ websocket.MessageType, p []byte) error {
	if w.onWrite != nil {
		w.onWrite(p)
	}
	return nil
}

func (w *captureWire) Close(websocket.StatusCode, string) error { return nil }

// 校验明文上界 deflateMaxPlainBytes（8 MiB）：恰好 8 MiB 允许压缩，8 MiB + 1 B 跳过压缩直通，避免触发手机防炸弹断连。
func TestDeflatePlainMaxBound(t *testing.T) {
	exact := make([]byte, deflateMaxPlainBytes)
	wireKind, wirePayload := prepareDesktopFrame(exact, kindText, true)
	if wireKind != kindText|kindFlagDeflate {
		t.Fatalf("exact 8 MiB: wireKind = 0x%02x, want 0x80", wireKind)
	}
	if len(wirePayload) >= len(exact) {
		t.Fatalf("exact 8 MiB not compressed: %d >= %d", len(wirePayload), len(exact))
	}
	inflated, err := inflateRawBoundedGo(wirePayload, testMaxInflatedBytes)
	if err != nil || len(inflated) != len(exact) {
		t.Fatalf("exact 8 MiB round-trip: len=%d err=%v", len(inflated), err)
	}

	over := make([]byte, deflateMaxPlainBytes+1)
	overKind, overPayload := prepareDesktopFrame(over, kindText, true)
	if overKind != kindText {
		t.Fatalf("8 MiB + 1 B: wireKind = 0x%02x, want 0x00", overKind)
	}
	if len(overPayload) != len(over) {
		t.Fatalf("8 MiB + 1 B payload length changed: %d != %d", len(overPayload), len(over))
	}

	// 验证 conn.prepareFrame 对 8 MiB + 1 B 也直接直通不压缩。
	c := &conn{caps: map[string]struct{}{deflateCap: {}}}
	gotKind, gotPayload := c.prepareFrame(over, kindBinary)
	if gotKind != kindBinary || len(gotPayload) != len(over) {
		t.Fatalf("conn.prepareFrame(8 MiB+1): kind=0x%02x len=%d", gotKind, len(gotPayload))
	}
}

// 校验净省门槛 deflateMinGain = 64 B 的精确边界：净省 63 B 回退原文，净省 64 B 启用压缩。
func TestDeflateMinGainBoundary(t *testing.T) {
	incomp := deterministicHighEntropy(1024)
	var plain63, plain64 []byte
	for k := 1; k <= 256 && (plain63 == nil || plain64 == nil); k++ {
		cand := make([]byte, len(incomp)+k)
		copy(cand, incomp)
		for i := len(incomp); i < len(cand); i++ {
			cand[i] = 'A'
		}
		comp, err := deflateRaw(cand)
		if err != nil {
			t.Fatal(err)
		}
		switch len(cand) - len(comp) {
		case deflateMinGain - 1:
			plain63 = cand
		case deflateMinGain:
			plain64 = cand
		}
	}
	if plain63 == nil || plain64 == nil {
		t.Fatalf("failed to construct exact 63/64 gain samples: plain63=%v plain64=%v", plain63 != nil, plain64 != nil)
	}

	k63, p63 := prepareDesktopFrame(plain63, kindText, true)
	if k63 != kindText || !bytes.Equal(p63, plain63) {
		t.Fatalf("gain=63B expected fallback kindText, got 0x%02x len=%d", k63, len(p63))
	}
	k64, p64 := prepareDesktopFrame(plain64, kindText, true)
	if k64 != kindText|kindFlagDeflate || len(plain64)-len(p64) != deflateMinGain {
		t.Fatalf("gain=64B expected compressed 0x80 with gain 64, got 0x%02x gain=%d", k64, len(plain64)-len(p64))
	}
}

// 校验 canTryDeflate 快路径：小帧、超 8 MiB 帧与 opBlobChunk 无需查环境变量或连接锁直接短路。
func TestDeflateFastPath(t *testing.T) {
	if canTryDeflate(make([]byte, deflateMinBytes-1), kindText) {
		t.Fatal("below min bytes should short-circuit")
	}
	if canTryDeflate(make([]byte, deflateMaxPlainBytes+1), kindText) {
		t.Fatal("above max plain bytes should short-circuit")
	}
	if canTryDeflate(bulkFrame(opBlobChunk, 1, make([]byte, 2048)), kindBinary) {
		t.Fatal("opBlobChunk should short-circuit")
	}
	if !canTryDeflate(make([]byte, deflateMinBytes), kindText) {
		t.Fatal("exact min bytes should pass fast path")
	}
	if !canTryDeflate(make([]byte, deflateMaxPlainBytes), kindBinary) {
		t.Fatal("exact max plain bytes should pass fast path")
	}
}
