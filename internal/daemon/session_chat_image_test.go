package daemon

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"posse/internal/agent"
	"posse/internal/files"
	"posse/internal/history"
	"posse/internal/host"
	"posse/internal/rpc"
	"posse/internal/store"
)

func makeTestPNG(t *testing.T, w, h int, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func makeNoisyPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	_, _ = rand.Read(img.Pix)
	for i := 3; i < len(img.Pix); i += 4 {
		img.Pix[i] = 0xff
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode noisy: %v", err)
	}
	return buf.Bytes()
}

// makeMinimalPNGHeader 构造仅含 PNG 签名与 IHDR 块的合法头字节（用于测试 DecodeConfig 拦截像素炸弹，不分配真实像素缓冲）。
func makeMinimalPNGHeader(w, h uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], w)
	binary.BigEndian.PutUint32(ihdr[4:8], h)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ihdr)))
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])
	crc := crc32.NewIEEE()
	crc.Write([]byte("IHDR"))
	crc.Write(ihdr[:])
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	buf.Write(crcBuf[:])
	return buf.Bytes()
}

func writeZstTranscript(t *testing.T, path string, content []byte) {
	t.Helper()
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatalf("zstd writer: %v", err)
	}
	defer enc.Close()
	if err := os.WriteFile(path, enc.EncodeAll(content, nil), 0o600); err != nil {
		t.Fatalf("write zst: %v", err)
	}
}

func makeClaudeImageLine(t *testing.T, uuid, text string, pngData []byte) string {
	t.Helper()
	b64 := base64.StdEncoding.EncodeToString(pngData)
	rec := map[string]any{
		"type":      "user",
		"uuid":      uuid,
		"timestamp": "2026-12-30T10:00:00Z",
		"message": map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": text},
				map[string]any{
					"type": "image",
					"source": map[string]any{
						"type":       "base64",
						"media_type": "image/png",
						"data":       b64,
					},
				},
			},
		},
	}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func TestSessionChatImageAllowlistsAndFeatures(t *testing.T) {
	w, ok := rpc.DesktopMethod("session.chat.image")
	if w || !ok {
		t.Fatalf("DesktopMethod(session.chat.image) = (%v, %v), want (false, true)", w, ok)
	}
	if _, allowed := hostCallAllowed("session.chat.image"); allowed {
		t.Fatal("hostCallAllowed(session.chat.image) = true, want false")
	}
	if deskDirectAllowMethod("session.chat.image", false) || deskDirectAllowMethod("session.chat.image", true) {
		t.Fatal("deskDirectAllowMethod must reject top-level session.chat.image")
	}
	for _, tc := range [][2]string{{"darwin", "full"}, {"darwin", "headless"}, {"linux", "headless"}} {
		if !slices.Contains(rpc.RemoteFeatures(tc[0], tc[1]), "session.chat.image.v1") {
			t.Fatalf("RemoteFeatures(%s, %s) missing session.chat.image.v1", tc[0], tc[1])
		}
	}
}

// TC-D01 + TC-D02 + TC-D04：预览缩放、2 MiB 封顶、原图尺寸返回、读前 LRU 缓存命中（含 .zst）、
// 脱离 d.media.gate 长锁、确定性句柄与重启/改写后的 CodeConflict。
func TestSessionChatImageScalingCacheAndRotation(t *testing.T) {
	d, w := newTestDaemon(t)
	d.instanceID = "inst-img-1"
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	bigPNG := makeTestPNG(t, 2400, 1600, color.RGBA{R: 30, G: 120, B: 210, A: 255})
	noisyPNG := makeNoisyPNG(t, 1800, 1400)
	tpath := filepath.Join(t.TempDir(), "claude.jsonl")
	line1 := makeClaudeImageLine(t, "u1", "[Image #1] big", bigPNG)
	line2 := makeClaudeImageLine(t, "u2", "[Image #1] noisy", noisyPNG)
	if err := os.WriteFile(tpath, []byte(line1+line2), 0o600); err != nil {
		t.Fatal(err)
	}
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-img-1", TranscriptPath: tpath, At: time.Now()})

	guiCtx := rpc.WithPeerPID(context.Background(), os.Getpid())

	fetchPage := func() rpc.SessionChatPageResult {
		t.Helper()
		raw, _ := json.Marshal(rpc.SessionChatPageParams{Terminal: s.ID, Limit: 10})
		out, err := d.sessionChatPage(guiCtx, raw)
		if err != nil {
			t.Fatalf("sessionChatPage: %v", err)
		}
		return out.(rpc.SessionChatPageResult)
	}

	page1 := fetchPage()
	page2 := fetchPage()
	if len(page1.Messages) != 2 {
		t.Fatalf("want 2 messages, got %d", len(page1.Messages))
	}
	var ref1, ref2, ref1Again string
	for _, b := range page1.Messages[0].Blocks {
		if b.Type == "image-ref" {
			ref1 = b.ImageRef
		}
	}
	for _, b := range page1.Messages[1].Blocks {
		if b.Type == "image-ref" {
			ref2 = b.ImageRef
		}
	}
	for _, b := range page2.Messages[0].Blocks {
		if b.Type == "image-ref" {
			ref1Again = b.ImageRef
		}
	}
	if ref1 == "" || ref2 == "" {
		t.Fatalf("missing signed imageRef: ref1=%q ref2=%q", ref1, ref2)
	}
	// TC-D04：同 daemon 生命周期内同消息产出完全相同的确定性 ImageRef。
	if ref1 != ref1Again {
		t.Fatalf("ImageRef not deterministic: %q != %q", ref1, ref1Again)
	}

	// 验证脱离 d.media.gate：占满 d.media.gate 期间 session.chat.image 仍能立刻完成。
	d.media.init()
	d.media.gate <- struct{}{}
	defer func() { <-d.media.gate }()

	callImg := func(ctx context.Context, ref string, maxPx int) (rpc.SessionChatImageResult, error) {
		raw, _ := json.Marshal(rpc.SessionChatImageParams{Ref: ref, MaxPx: maxPx})
		out, err := d.sessionChatImage(ctx, raw)
		if err != nil {
			return rpc.SessionChatImageResult{}, err
		}
		return out.(rpc.SessionChatImageResult), nil
	}

	// TC-D01：maxPx=1200 缩放到 <= 1200 且保留原始 Width=2400, Height=1600。
	res1200, err := callImg(guiCtx, ref1, 1200)
	if err != nil {
		t.Fatalf("sessionChatImage(1200): %v", err)
	}
	if res1200.Width != 2400 || res1200.Height != 1600 {
		t.Fatalf("orig dims = %dx%d, want 2400x1600", res1200.Width, res1200.Height)
	}
	if len(res1200.Data) == 0 || len(res1200.Data) > chatImageMaxResponseBytes {
		t.Fatalf("encoded len = %d, want (0, %d]", len(res1200.Data), chatImageMaxResponseBytes)
	}
	cfg1200, _, err := image.DecodeConfig(bytes.NewReader(res1200.Data))
	if err != nil {
		t.Fatalf("decode scaled 1200: %v", err)
	}
	if cfg1200.Width > 1200 || cfg1200.Height > 1200 {
		t.Fatalf("scaled dims = %dx%d, want max side <= 1200", cfg1200.Width, cfg1200.Height)
	}
	if got := d.chatImages.loads.Load(); got != 1 {
		t.Fatalf("loads after first read = %d, want 1", got)
	}

	// TC-D02：同参二次请求命中读前缓存，loads 不递增。
	res1200Cached, err := callImg(guiCtx, ref1, 1200)
	if err != nil {
		t.Fatalf("sessionChatImage(1200 cached): %v", err)
	}
	if !bytes.Equal(res1200.Data, res1200Cached.Data) {
		t.Fatal("cached image data mismatch")
	}
	if got := d.chatImages.loads.Load(); got != 1 {
		t.Fatalf("loads after cache hit = %d, want 1", got)
	}

	// TC-D01：maxPx=2560 供大图浮层使用；高噪复杂图也严守 <= 2 MiB。
	res2560, err := callImg(guiCtx, ref1, 2560)
	if err != nil {
		t.Fatalf("sessionChatImage(2560): %v", err)
	}
	if len(res2560.Data) > chatImageMaxResponseBytes {
		t.Fatalf("2560 len = %d exceeds 2 MiB", len(res2560.Data))
	}
	resNoisy, err := callImg(guiCtx, ref2, 2560)
	if err != nil {
		t.Fatalf("sessionChatImage(noisy): %v", err)
	}
	if len(resNoisy.Data) == 0 || len(resNoisy.Data) > chatImageMaxResponseBytes {
		t.Fatalf("noisy len = %d, want (0, %d]", len(resNoisy.Data), chatImageMaxResponseBytes)
	}

	// TC-D02：.jsonl.zst 内嵌图同样命中读前 LRU 缓存，二次请求不重解 .zst。
	zstPath := filepath.Join(t.TempDir(), "codex-archived.jsonl.zst")
	codexB64 := base64.StdEncoding.EncodeToString(makeTestPNG(t, 120, 80, color.RGBA{R: 10, G: 200, B: 40, A: 255}))
	zstBody := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + codexB64 + `"},{"type":"input_text","text":"zst img"}]}}` + "\n"
	writeZstTranscript(t, zstPath, []byte(zstBody))
	zstPage, err := history.ReadChatTail("codex", "codex-zst", zstPath, 10, 0)
	if err != nil || len(zstPage.Messages) != 1 {
		t.Fatalf("ReadChatTail zst: page=%+v err=%v", zstPage, err)
	}
	d.signChatMessages("codex", "codex-zst", zstPath, zstPage.Messages)
	var zstRef string
	for _, b := range zstPage.Messages[0].Blocks {
		if b.Type == "image-ref" {
			zstRef = b.ImageRef
		}
	}
	if zstRef == "" {
		t.Fatal("missing zst ImageRef")
	}
	beforeZst := d.chatImages.loads.Load()
	if _, err := callImg(guiCtx, zstRef, 1200); err != nil {
		t.Fatalf("first zst image read: %v", err)
	}
	if _, err := callImg(guiCtx, zstRef, 1200); err != nil {
		t.Fatalf("second zst image read: %v", err)
	}
	if got := d.chatImages.loads.Load() - beforeZst; got != 1 {
		t.Fatalf("zst loads = %d, want 1 (second call must hit pre-read cache)", got)
	}

	// TC-D02：LRU 项数上限与 16 MiB 字节预算淘汰验证。
	var st chatImageState
	for i := 0; i < chatImageCacheMaxEntries+10; i++ {
		st.put("k-"+strconv.Itoa(i), rpc.SessionChatImageResult{Data: []byte("abcd")})
	}
	st.mu.Lock()
	cacheLen := len(st.cache)
	st.mu.Unlock()
	if cacheLen > chatImageCacheMaxEntries {
		t.Fatalf("cacheLen = %d, want <= %d", cacheLen, chatImageCacheMaxEntries)
	}
	var byteSt chatImageState
	bigChunk := make([]byte, 6<<20)
	for i := 0; i < 5; i++ {
		byteSt.put("b-"+strconv.Itoa(i), rpc.SessionChatImageResult{Data: bigChunk})
	}
	byteSt.mu.Lock()
	gotBytes := byteSt.bytes
	gotByteLen := len(byteSt.cache)
	byteSt.mu.Unlock()
	if gotBytes > chatImageCacheMaxBytes || gotByteLen > 2 {
		t.Fatalf("byte budget LRU failed: bytes=%d len=%d, want <= %d", gotBytes, gotByteLen, chatImageCacheMaxBytes)
	}

	// 源文件等长覆写后：旧缓存键因 DiskIdentity 变更失效，重读因 LineHash 不匹配返回 CodeConflict。
	altPNG := makeTestPNG(t, 2400, 1600, color.RGBA{R: 250, G: 20, B: 20, A: 255})
	altLine1 := makeClaudeImageLine(t, "u1", "[Image #1] alt", altPNG)
	if err := os.WriteFile(tpath, []byte(altLine1+line2), 0o600); err != nil {
		t.Fatal(err)
	}
	// 推进 mtime 确保 DiskIdentity 改变
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(tpath, future, future)
	if _, err := callImg(guiCtx, ref1, 1200); err == nil {
		t.Fatal("expected conflict after transcript line rewrite")
	} else {
		desktopErrorCode(t, err, rpc.CodeConflict)
	}

	// TC-D04：持久化 0600 密钥跨 daemon 重启/handoff 保持旧句柄有效；不同 POSSE_HOME 仍拒收并返回 CodeConflict。
	if !chatImageSensitivePath(filepath.Join(d.cfg.Home, chatImageKeyFile), d.cfg.Home) {
		t.Fatal("chat-image.key under POSSE_HOME must be blocked by sensitive path guard")
	}
	dRestarted := &Daemon{cfg: Config{Home: d.cfg.Home}, instanceID: "inst-img-2"}
	if _, err := dRestarted.sessionChatImage(guiCtx, mustJSON(rpc.SessionChatImageParams{Ref: ref2, MaxPx: 1200})); err != nil {
		t.Fatalf("persisted key should keep ref2 valid across daemon restart/handoff: %v", err)
	}
	dOtherHome := &Daemon{cfg: Config{Home: t.TempDir()}, instanceID: "inst-other"}
	if _, err := dOtherHome.sessionChatImage(guiCtx, mustJSON(rpc.SessionChatImageParams{Ref: ref2, MaxPx: 1200})); err == nil {
		t.Fatal("expected conflict from daemon with a different POSSE_HOME key")
	} else {
		desktopErrorCode(t, err, rpc.CodeConflict)
	}
}

// TC-D03：多段拼接历史（partPaths）同偏移处含不同内嵌图，签发句柄分别绑定各自分片不串片。
func TestSessionChatImageMultiPartHistoryNoCrossContamination(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.instanceID = "inst-mp"
	dir := t.TempDir()

	redPNG := makeTestPNG(t, 32, 32, color.RGBA{R: 240, G: 10, B: 10, A: 255})
	bluePNG := makeTestPNG(t, 32, 32, color.RGBA{R: 10, G: 20, B: 240, A: 255})
	part0 := filepath.Join(dir, "part0.jsonl")
	part1 := filepath.Join(dir, "part1.jsonl")
	l0 := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(redPNG) + `"},{"type":"input_text","text":"from part 0"}]}}` + "\n"
	l1 := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(bluePNG) + `"},{"type":"input_text","text":"from part 1"}]}}` + "\n"
	if err := os.WriteFile(part0, []byte(l0), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part1, []byte(l1), 0o600); err != nil {
		t.Fatal(err)
	}

	sess := history.Session{
		ID:    "codex-multi-1",
		Agent: "codex",
		Path:  part1,
		Parts: []string{part0, part1},
	}
	page, err := d.readHistoryChatPage(context.Background(), nil, sess, 20, 0, history.ChatPageBudget{})
	if err != nil {
		t.Fatalf("readHistoryChatPage: %v", err)
	}
	if len(page.Messages) != 2 {
		t.Fatalf("want 2 messages across 2 parts, got %d", len(page.Messages))
	}

	guiCtx := rpc.WithPeerPID(context.Background(), os.Getpid())
	expectColor := func(msg history.ChatMessage, wantR, wantB uint8) {
		t.Helper()
		var ref string
		for _, b := range msg.Blocks {
			if b.Type == "image-ref" {
				ref = b.ImageRef
			}
		}
		if ref == "" {
			t.Fatalf("missing ImageRef on message %s", msg.ID)
		}
		raw, _ := json.Marshal(rpc.SessionChatImageParams{Ref: ref, MaxPx: 1200})
		out, err := d.sessionChatImage(guiCtx, raw)
		if err != nil {
			t.Fatalf("sessionChatImage(%s): %v", msg.ID, err)
		}
		res := out.(rpc.SessionChatImageResult)
		img, _, err := image.Decode(bytes.NewReader(res.Data))
		if err != nil {
			t.Fatalf("decode(%s): %v", msg.ID, err)
		}
		r, _, b, _ := img.At(10, 10).RGBA()
		gotR, gotB := uint8(r>>8), uint8(b>>8)
		if absDiff(gotR, wantR) > 10 || absDiff(gotB, wantB) > 10 {
			t.Fatalf("msg %s pixel=(R:%d,B:%d), want approx (R:%d,B:%d)", msg.ID, gotR, gotB, wantR, wantB)
		}
	}
	expectColor(page.Messages[0], 240, 10)
	expectColor(page.Messages[1], 10, 240)
}

func absDiff(a, b uint8) uint8 {
	if a > b {
		return a - b
	}
	return b - a
}

// TC-S01：托管终端（含孤儿进程）拦截 + desktop.call 拦截 + QUIC 无身份与过期 InstanceID 拦截。
func TestSessionChatImageSecurityPeerAndQUICGuards(t *testing.T) {
	d, w := newTestDaemon(t)
	d.instanceID = "inst-sec"
	d.handoff.startMu.RLock()
	// 启动终端并派生一个过继给 PID 1 但保留同一 PTY SID 的孤儿进程，验证 PM-016/PM-018 孤儿拦截。
	s, err := d.launchTerminalLocked(w, []string{"/bin/sh", "-c", `(/bin/sh -c 'sleep 15 >/dev/null 2>&1 & echo "ORPHAN=$!"'); exec /bin/cat`}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	imgFile := filepath.Join(t.TempDir(), "ok.png")
	if err := os.WriteFile(imgFile, makeTestPNG(t, 16, 16, color.RGBA{R: 1, G: 2, B: 3, A: 255}), 0o600); err != nil {
		t.Fatal(err)
	}
	validRef := d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", S: "claude:s1", P: imgFile})
	rawReq, _ := json.Marshal(rpc.SessionChatImageParams{Ref: validRef, MaxPx: 1200})

	// 1. 托管终端主进程 peer 直接调用被拒。
	termCtx := rpc.WithPeerPID(context.Background(), s.Pid())
	if _, err := d.sessionChatImage(termCtx, rawReq); err == nil {
		t.Fatal("expected permission_denied for managed terminal peer")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	// 2. 脱离父链孤儿进程（同 PTY SID）调用同样被拒。
	var orphanPID int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && orphanPID == 0 {
		for _, line := range s.Screen() {
			if idx := strings.Index(line, "ORPHAN="); idx >= 0 {
				fields := strings.Fields(line[idx+len("ORPHAN="):])
				if len(fields) > 0 {
					if pid, convErr := strconv.Atoi(fields[0]); convErr == nil && pid > 0 {
						orphanPID = pid
						break
					}
				}
			}
		}
		if orphanPID == 0 {
			time.Sleep(30 * time.Millisecond)
		}
	}
	if orphanPID <= 0 {
		t.Fatalf("failed to capture reparented orphan PID from terminal screen: %q", strings.Join(s.Screen(), "\n"))
	}
	t.Cleanup(func() { _ = syscall.Kill(orphanPID, syscall.SIGKILL) })
	orphanCtx := rpc.WithPeerPID(context.Background(), orphanPID)
	if _, err := d.sessionChatImage(orphanCtx, rawReq); err == nil {
		t.Fatal("expected permission_denied for reparented orphan process with terminal PTY SID")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	// 2b. trust=external 的受限外部终端同样必须被拒。
	d.handoff.startMu.RLock()
	extSess, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{BotID: "bot-ext"})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch external terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{extSess}, time.Second) })
	extCtx := rpc.WithPeerPID(context.Background(), extSess.Pid())
	if _, err := d.sessionChatImage(extCtx, rawReq); err == nil {
		t.Fatal("expected permission_denied for external bot terminal peer")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}

	// 3. QUIC 直连未带 DesktopIdentity 或无 PeerPID 裸调用被拒（CodeReadOnly）。
	quicCtx := withDirectPeerFingerprint(context.Background(), "deadbeef")
	if _, err := d.sessionChatImage(quicCtx, rawReq); err == nil {
		t.Fatal("expected read_only for direct QUIC without desktop identity")
	} else {
		desktopErrorCode(t, err, rpc.CodeReadOnly)
	}
	if _, err := d.sessionChatImage(context.Background(), rawReq); err == nil {
		t.Fatal("expected read_only for bare context without PeerPID or desktop identity")
	} else {
		desktopErrorCode(t, err, rpc.CodeReadOnly)
	}

	// 4. 经 desktop.call 使用合法 DesktopIdentity 成功；过期 InstanceID 返回 CodeConflict；托管终端调 desktop.call 返回 CodePermissionDenied。
	sock, deskID := startSessionChatServer(t, d)
	// 注册 session.chat.image 到独立测试服务端验证完整 desktop.call 链路。
	srv := rpc.NewServer()
	d.registerDesktop(srv)
	srv.Handle("session.chat.image", d.sessionChatImage)
	_ = sock

	badCallRaw, _ := json.Marshal(rpc.DesktopCall{
		Desktop: rpc.DesktopIdentity{ClientID: deskID.ClientID, InstanceID: "stale-inst", Epoch: deskID.Epoch},
		Method:  "session.chat.image",
		Params:  rawReq,
	})
	if _, err := d.desktopCall(srv, context.Background(), badCallRaw); err == nil {
		t.Fatal("expected conflict for stale InstanceID in desktop.call")
	} else {
		desktopErrorCode(t, err, rpc.CodeConflict)
	}

	goodCallRaw, _ := json.Marshal(rpc.DesktopCall{
		Desktop: deskID,
		Method:  "session.chat.image",
		Params:  rawReq,
	})
	if _, err := d.desktopCall(srv, termCtx, goodCallRaw); err == nil {
		t.Fatal("expected permission_denied when terminal peer calls desktop.call")
	} else {
		desktopErrorCode(t, err, rpc.CodePermissionDenied)
	}
	out, err := d.desktopCall(srv, quicCtx, goodCallRaw)
	if err != nil {
		t.Fatalf("desktop.call session.chat.image with valid identity: %v", err)
	}
	if res := out.(rpc.SessionChatImageResult); res.Width != 16 || res.Height != 16 {
		t.Fatalf("desktop.call result dims = %dx%d, want 16x16", res.Width, res.Height)
	}
}

// TC-S02 + TC-S03：篡改句柄、符号链接到敏感路径、非图片明文伪装、FIFO 命名管道、目录、超大文件与像素炸弹防御。
func TestSessionChatImageSecurityPayloadSymlinkFIFOAndPixelBomb(t *testing.T) {
	d, _ := newTestDaemon(t)
	d.instanceID = "inst-sec2"
	guiCtx := rpc.WithPeerPID(context.Background(), os.Getpid())

	callImg := func(ref string) error {
		raw, _ := json.Marshal(rpc.SessionChatImageParams{Ref: ref, MaxPx: 1200})
		_, err := d.sessionChatImage(guiCtx, raw)
		return err
	}

	// 1. 篡改句柄与畸形句柄：先验签后解析（即使载荷不是合法 JSON，只要签名不符也直接返 CodeConflict）。
	okFile := filepath.Join(t.TempDir(), "a.png")
	_ = os.WriteFile(okFile, makeTestPNG(t, 8, 8, color.RGBA{R: 9, G: 9, B: 9, A: 255}), 0o600)
	validRef := d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", S: "claude:s1", P: okFile})
	tamperedSig := validRef[:len(validRef)-1] + map[bool]string{true: "0", false: "1"}[validRef[len(validRef)-1] != '0']
	desktopErrorCode(t, callImg(tamperedSig), rpc.CodeConflict)

	forgedPayload, _ := json.Marshal(chatImageRefPayload{V: 1, K: "disk", P: "/etc/passwd"})
	_, sigHex, _ := strings.Cut(validRef, ".")
	forgedRef := base64.RawURLEncoding.EncodeToString(forgedPayload) + "." + sigHex
	desktopErrorCode(t, callImg(forgedRef), rpc.CodeConflict)
	badJSONRef := base64.RawURLEncoding.EncodeToString([]byte("not-json-at-all")) + "." + sigHex
	desktopErrorCode(t, callImg(badJSONRef), rpc.CodeConflict)
	desktopErrorCode(t, callImg(""), rpc.CodeBadRequest)
	desktopErrorCode(t, callImg("not-a-ref"), rpc.CodeBadRequest)

	// 2. 敏感目录判定单测（含 macOS 大小写变体、APFS Firmlink 与新增凭证目录）。
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		cases := []string{
			filepath.Join(home, ".ssh", "id_rsa"),
			filepath.Join(home, ".aws", "credentials"),
			filepath.Join(home, ".gnupg", "secring.gpg"),
			filepath.Join(home, ".config", "gcloud", "credentials.db"),
			filepath.Join(home, ".azure", "accessTokens.json"),
		}
		if runtime.GOOS == "darwin" {
			cases = append(cases,
				filepath.Join(home, ".SSH", "qr.png"),
				filepath.Join("/System/Volumes/Data", home, ".ssh", "qr.png"),
				filepath.Join("/private", home, ".ssh", "qr.png"),
			)
		}
		for _, p := range cases {
			if !chatImageSensitivePath(p, d.cfg.Home) {
				t.Fatalf("chatImageSensitivePath(%q) = false, want true", p)
			}
		}
	}
	histDB := filepath.Join(d.cfg.Home, "history.db")
	_ = os.WriteFile(histDB, []byte("secret-sqlite"), 0o600)
	symPath := filepath.Join(t.TempDir(), "swap.png")
	if err := os.Symlink(histDB, symPath); err != nil {
		t.Fatal(err)
	}
	symRef := d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", P: symPath})
	desktopErrorCode(t, callImg(symRef), rpc.CodePermissionDenied)

	// 2b. P0-4 TOCTOU 防护：openVerifiedRegularFile 拒绝符号链接（O_NOFOLLOW）及被原子替换的同路径文件（CodeConflict）。
	if _, _, err := openVerifiedRegularFile(symPath, nil); err == nil {
		t.Fatal("openVerifiedRegularFile must reject symlink via O_NOFOLLOW")
	} else {
		desktopErrorCode(t, err, rpc.CodeConflict)
	}
	toctouDir := t.TempDir()
	origFile := filepath.Join(toctouDir, "orig.png")
	_ = os.WriteFile(origFile, makeTestPNG(t, 8, 8, color.RGBA{R: 1, G: 2, B: 3, A: 255}), 0o600)
	origFI, err := os.Stat(origFile)
	if err != nil {
		t.Fatal(err)
	}
	swapTmp := filepath.Join(toctouDir, "swap.tmp")
	_ = os.WriteFile(swapTmp, makeTestPNG(t, 8, 8, color.RGBA{R: 9, G: 8, B: 7, A: 255}), 0o600)
	if err := os.Rename(swapTmp, origFile); err != nil {
		t.Fatal(err)
	}
	if _, _, err := openVerifiedRegularFile(origFile, origFI); err == nil {
		t.Fatal("openVerifiedRegularFile must reject replaced file after Stat")
	} else {
		desktopErrorCode(t, err, rpc.CodeConflict)
	}

	// 2c. P1-3 多态尾随明文剥离：合法 PNG 末尾拼接明文秘密，经重编码输出绝不得包含尾随明文。
	polyPath := filepath.Join(t.TempDir(), "polyglot.png")
	secretMarker := []byte("TOP-SECRET-TRAILING-PAYLOAD-12345")
	polyBytes := append(makeTestPNG(t, 24, 24, color.RGBA{R: 40, G: 80, B: 120, A: 255}), secretMarker...)
	_ = os.WriteFile(polyPath, polyBytes, 0o600)
	polyRef := d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", P: polyPath})
	rawPoly, _ := json.Marshal(rpc.SessionChatImageParams{Ref: polyRef, MaxPx: 1200})
	polyOut, err := d.sessionChatImage(guiCtx, rawPoly)
	if err != nil {
		t.Fatalf("polyglot valid png should re-encode cleanly: %v", err)
	}
	if bytes.Contains(polyOut.(rpc.SessionChatImageResult).Data, secretMarker) {
		t.Fatal("re-encoded image leaked trailing polyglot bytes")
	}

	// 3. 明文文本伪装为 .png 必须在 DecodeConfig 阶段被拒，绝不返回明文。
	fakePNG := filepath.Join(t.TempDir(), "secret.png")
	_ = os.WriteFile(fakePNG, []byte("root:x:0:0:root:/root:/bin/sh\n"), 0o600)
	fakeRef := d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", P: fakePNG})
	desktopErrorCode(t, callImg(fakeRef), rpc.CodeBadRequest)

	// 4. 目录与 FIFO 命名管道：立即拒绝且不阻塞 goroutine。
	dirPath := t.TempDir()
	dirRef := d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", P: dirPath})
	desktopErrorCode(t, callImg(dirRef), rpc.CodeBadRequest)

	fifoPath := filepath.Join(t.TempDir(), "trap.png")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}
	fifoRef := d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", P: fifoPath})
	done := make(chan error, 1)
	go func() { done <- callImg(fifoRef) }()
	select {
	case err := <-done:
		desktopErrorCode(t, err, rpc.CodeBadRequest)
	case <-time.After(2 * time.Second):
		t.Fatal("sessionChatImage blocked on FIFO named pipe")
	}

	// 5. TC-S03：像素炸弹（30000x30000 超 50M 像素，60000x10 超 50k 单边）与超大文件（> files.MaxSize）拦截。
	for _, tc := range []struct {
		name string
		w, h uint32
	}{
		{"area_bomb", 30000, 30000},
		{"wide_bomb", 60000, 10},
		{"tall_bomb", 10, 60000},
	} {
		p := filepath.Join(t.TempDir(), tc.name+".png")
		_ = os.WriteFile(p, makeMinimalPNGHeader(tc.w, tc.h), 0o600)
		ref := d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", P: p})
		desktopErrorCode(t, callImg(ref), rpc.CodeBadRequest)
	}

	oversizedPath := filepath.Join(t.TempDir(), "huge.png")
	f, err := os.Create(oversizedPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(files.MaxSize + 1024); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	overRef := d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", P: oversizedPath})
	if err := callImg(overRef); err == nil {
		t.Fatal("expected error for oversized image file")
	}
}

// P0-3 + P2-3 + P1-8：验证 encodePreviewRGBA 不钉死大 Buffer 底层数组、透明回落铺白底、
// 缩小回退循环直接缩内存 RGBA 收敛，以及 session.chat.subscribe 实时帧句柄签发。
func TestSessionChatImageEncodeFallbackAndSubscribeSigning(t *testing.T) {
	// 1. 构造含透明像素的高噪图，强制触发 PNG 超限 -> 铺白底 JPEG -> 内存缩小回退循环。
	img := image.NewRGBA(image.Rect(0, 0, 640, 480))
	_, _ = rand.Read(img.Pix)
	// 左上角置为完全透明，检查回落 JPEG 后变为纯白而非纯黑。
	for y := 0; y < 32; y++ {
		for x := 0; x < 32; x++ {
			img.SetRGBA(x, y, color.RGBA{0, 0, 0, 0})
		}
	}
	const tightLimit = 24 << 10
	out, mime, err := encodePreviewRGBA(img, true, tightLimit)
	if err != nil {
		t.Fatalf("encodePreviewRGBA tight fallback: %v", err)
	}
	if mime != "image/jpeg" || len(out) == 0 || len(out) > tightLimit {
		t.Fatalf("fallback output mime=%q len=%d want image/jpeg <= %d", mime, len(out), tightLimit)
	}
	// 验证已 bytes.Clone，不存在超大 Buffer 容量残留。
	if cap(out) > len(out)*2 {
		t.Fatalf("encoded slice retained oversized buffer cap=%d len=%d", cap(out), len(out))
	}
	decoded, _, err := image.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode fallback jpeg: %v", err)
	}
	r, g, b, _ := decoded.At(2, 2).RGBA()
	if uint8(r>>8) < 220 || uint8(g>>8) < 220 || uint8(b>>8) < 220 {
		t.Fatalf("transparent corner did not blend onto white: RGB=(%d,%d,%d)", uint8(r>>8), uint8(g>>8), uint8(b>>8))
	}

	// 2. 验证 session.chat.subscribe 推送的 Snapshot 与 Appended 帧均签发了可回读的 ImageRef。
	d, w := newTestDaemon(t)
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatalf("launch stub terminal: %v", err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	tpath := filepath.Join(t.TempDir(), "sub-img.jsonl")
	l1 := makeClaudeImageLine(t, "u-sub-1", "首图", makeTestPNG(t, 20, 20, color.RGBA{R: 10, G: 180, B: 60, A: 255}))
	if err := os.WriteFile(tpath, []byte(l1), 0o600); err != nil {
		t.Fatal(err)
	}
	s.SetAgent(host.AgentState{Status: agent.StatusIdle, SessionID: "sid-sub-img", TranscriptPath: tpath, At: time.Now()})

	sock, deskID := startSessionChatServer(t, d)
	ctx := context.Background()
	var init rpc.SessionChatSubscribeInit
	// From=0 触发首帧 ChatFrameSnapshot（KindSnapshot），随后追加 l2 触发 ChatFrameItems（KindAppended）。
	conn, br, err := rpc.Open(ctx, sock, "session.chat.subscribe", rpc.SessionChatSubscribeParams{
		Terminal:  s.ID,
		From:      0,
		SessionID: "sid-sub-img",
		Desktop:   &deskID,
	}, &init)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer conn.Close()

	readItemsRef := func(wantType, wantMsgID string) string {
		t.Helper()
		for i := 0; i < 16; i++ {
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			line, err := br.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read frame for %s: %v", wantMsgID, err)
			}
			var fr rpc.SessionChatFrame
			if json.Unmarshal(line, &fr) == nil && fr.Type == wantType {
				for _, m := range fr.Messages {
					if m.ID != wantMsgID {
						continue
					}
					for _, b := range m.Blocks {
						if b.Type == "image-ref" && b.ImageRef != "" {
							return b.ImageRef
						}
					}
				}
			}
		}
		t.Fatalf("did not receive signed image-ref %s frame for %s on subscribe stream", wantType, wantMsgID)
		return ""
	}
	var _ *bufio.Reader = br

	snapRef := readItemsRef(rpc.ChatFrameSnapshot, "u-sub-1")
	// 追加第二条带图消息验证 Appended 帧也带签名句柄。
	l2 := makeClaudeImageLine(t, "u-sub-2", "追图", makeTestPNG(t, 24, 16, color.RGBA{R: 200, G: 40, B: 120, A: 255}))
	f, err := os.OpenFile(tpath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(l2)
	f.Close()
	appRef := readItemsRef(rpc.ChatFrameItems, "u-sub-2")

	guiCtx := rpc.WithPeerPID(context.Background(), os.Getpid())
	for _, tc := range []struct {
		ref  string
		w, h int
	}{{snapRef, 20, 20}, {appRef, 24, 16}} {
		raw, _ := json.Marshal(rpc.SessionChatImageParams{Ref: tc.ref, MaxPx: 1200})
		out, err := d.sessionChatImage(guiCtx, raw)
		if err != nil {
			t.Fatalf("sessionChatImage(sub ref): %v", err)
		}
		res := out.(rpc.SessionChatImageResult)
		if res.Width != tc.w || res.Height != tc.h {
			t.Fatalf("sub ref dims = %dx%d, want %dx%d", res.Width, res.Height, tc.w, tc.h)
		}
	}
}
