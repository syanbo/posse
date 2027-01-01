package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"posse/internal/agent"
	"posse/internal/files"
	"posse/internal/history"
	"posse/internal/media"
	"posse/internal/rpc"
)

const (
	chatImageDefaultMaxPx     = 1200
	chatImageHardMaxPx        = 2560
	chatImageMaxResponseBytes = 2 << 20
	chatImageMaxRefLen        = 8192

	// 对齐 docs/postmortems/006：拦截超大像素炸弹与极宽/极高图。
	chatImageMaxPixels = 50_000_000
	chatImageMaxSide   = 50_000
	chatImageBigPixels = 16_000_000

	chatImageCacheMaxEntries = 16
	chatImageCacheMaxBytes   = 16 << 20
	chatImageDecodeSlots     = 2
	chatImageKeyFile         = "chat-image.key"
)

type chatImageCacheEntry struct {
	res  rpc.SessionChatImageResult
	size int64
	used uint64
}

// chatImageState 管理会话图片的持久化 HMAC 密钥、轻量预览缓存与并发解码信号量，
// 与 d.media.gate 解耦，避免长耗时视频扫描阻塞对话图片拉取。
type chatImageState struct {
	semOnce sync.Once
	sem     chan struct{}

	keyMu   sync.Mutex
	keyHome string
	keySet  bool
	refKey  [32]byte

	mu    sync.Mutex
	cache map[string]chatImageCacheEntry
	bytes int64
	clock uint64
	loads atomic.Int64 // 仅记录未命中缓存的真实读盘/解码次数，供单测校验
}

func (s *chatImageState) initSem() {
	s.semOnce.Do(func() { s.sem = make(chan struct{}, chatImageDecodeSlots) })
}

// key 加载或原子创建 $POSSE_HOME/chat-image.key（0600），使 daemon handoff/重启后旧句柄持续有效。
func (s *chatImageState) key(home string) [32]byte {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if s.keySet && s.keyHome == home {
		return s.refKey
	}
	var k [32]byte
	if home != "" {
		path := filepath.Join(home, chatImageKeyFile)
		if b, err := os.ReadFile(path); err == nil && len(b) == len(k) {
			copy(k[:], b)
		} else {
			_, _ = rand.Read(k[:])
			if os.MkdirAll(home, 0o700) == nil {
				if f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
					_, werr := f.Write(k[:])
					if cerr := f.Close(); werr != nil || cerr != nil {
						_ = os.Remove(path)
					}
				} else if errors.Is(err, os.ErrExist) {
					if b, err := os.ReadFile(path); err == nil && len(b) == len(k) {
						copy(k[:], b)
					}
				}
			}
		}
	} else {
		_, _ = rand.Read(k[:])
	}
	s.refKey, s.keyHome, s.keySet = k, home, true
	return s.refKey
}

func (s *chatImageState) clear() {
	s.mu.Lock()
	clear(s.cache)
	s.bytes = 0
	s.mu.Unlock()
}

func (s *chatImageState) get(key string) (rpc.SessionChatImageResult, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.cache[key]
	if !ok {
		return rpc.SessionChatImageResult{}, false
	}
	s.clock++
	e.used = s.clock
	s.cache[key] = e
	return e.res, true
}

func (s *chatImageState) put(key string, res rpc.SessionChatImageResult) {
	sz := int64(len(res.Data))
	if sz <= 0 || sz > chatImageCacheMaxBytes {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil {
		s.cache = make(map[string]chatImageCacheEntry, chatImageCacheMaxEntries)
	}
	if prev, ok := s.cache[key]; ok {
		s.bytes -= prev.size
		delete(s.cache, key)
	}
	for (len(s.cache) >= chatImageCacheMaxEntries || s.bytes+sz > chatImageCacheMaxBytes) && len(s.cache) > 0 {
		var oldestKey string
		var oldestUsed uint64 = ^uint64(0)
		for k, v := range s.cache {
			if v.used < oldestUsed {
				oldestUsed, oldestKey = v.used, k
			}
		}
		if oldestKey == "" {
			break
		}
		s.bytes -= s.cache[oldestKey].size
		delete(s.cache, oldestKey)
	}
	s.clock++
	s.cache[key] = chatImageCacheEntry{res: res, size: sz, used: s.clock}
	s.bytes += sz
}

type chatImageRefPayload struct {
	V   int    `json:"v"`
	K   string `json:"k"` // "embed" | "disk"
	S   string `json:"s,omitempty"`
	P   string `json:"p"`
	Off int64  `json:"off,omitempty"`
	Idx int    `json:"idx,omitempty"`
	Sc  string `json:"sc,omitempty"`
	LH  string `json:"lh,omitempty"`
}

// chatQueueHandlePayload 使用独立 HMAC 域前缀签发手机端排队附件句柄，
// 与会话历史图片句柄（posse.chat-image.v1）密码学隔离，杜绝历史消息冒充排队句柄。
type chatQueueHandlePayload struct {
	V int    `json:"v"`
	K string `json:"k"` // 固定为 "queue"
	T string `json:"t"` // 绑定的活跃终端 ID
	S string `json:"s"` // 绑定的会话 ID（允许为空，验权时严格相等比对）
	P string `json:"p"` // 宿主机附件绝对路径
}

func chatImageHMAC(key [32]byte, payload []byte) []byte {
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte("posse.chat-image.v1\x00"))
	mac.Write(payload)
	return mac.Sum(nil)
}

func chatQueueHandleHMAC(key [32]byte, payload []byte) []byte {
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte("posse.chat-queue-att.v1\x00"))
	mac.Write(payload)
	return mac.Sum(nil)
}

func (d *Daemon) signChatQueueHandle(terminalID, sessionID, path string) string {
	raw, err := json.Marshal(chatQueueHandlePayload{
		V: 1,
		K: "queue",
		T: strings.TrimSpace(terminalID),
		S: strings.TrimSpace(sessionID),
		P: path,
	})
	if err != nil {
		return ""
	}
	sig := chatQueueHandleHMAC(d.chatImages.key(d.cfg.Home), raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + hex.EncodeToString(sig)
}

func (d *Daemon) verifyChatQueueHandle(handle string) (chatQueueHandlePayload, error) {
	if len(handle) == 0 || len(handle) > chatImageMaxRefLen {
		return chatQueueHandlePayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat queue handle")
	}
	bodyB64, sigHex, ok := strings.Cut(handle, ".")
	if !ok || bodyB64 == "" || len(sigHex) != sha256.Size*2 {
		return chatQueueHandlePayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat queue handle")
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil {
		return chatQueueHandlePayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat queue handle")
	}
	raw, err := base64.RawURLEncoding.DecodeString(bodyB64)
	if err != nil {
		return chatQueueHandlePayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat queue handle")
	}
	if !hmac.Equal(sig, chatQueueHandleHMAC(d.chatImages.key(d.cfg.Home), raw)) {
		return chatQueueHandlePayload{}, rpc.Errorf(rpc.CodeConflict, "chat queue handle expired; reload session")
	}
	var p chatQueueHandlePayload
	if err := json.Unmarshal(raw, &p); err != nil || p.V != 1 || p.K != "queue" || p.T == "" || p.P == "" {
		return chatQueueHandlePayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat queue handle")
	}
	return p, nil
}

func (d *Daemon) signChatImageRef(p chatImageRefPayload) string {
	raw, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	sig := chatImageHMAC(d.chatImages.key(d.cfg.Home), raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + hex.EncodeToString(sig)
}

// verifyChatImageRef 严格执行先验签后解析，避免对未认证载荷做 JSON 解码。
func (d *Daemon) verifyChatImageRef(ref string) (chatImageRefPayload, error) {
	if len(ref) == 0 || len(ref) > chatImageMaxRefLen {
		return chatImageRefPayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat image ref")
	}
	bodyB64, sigHex, ok := strings.Cut(ref, ".")
	if !ok || bodyB64 == "" || len(sigHex) != sha256.Size*2 {
		return chatImageRefPayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat image ref")
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil {
		return chatImageRefPayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat image ref")
	}
	raw, err := base64.RawURLEncoding.DecodeString(bodyB64)
	if err != nil {
		return chatImageRefPayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat image ref")
	}
	if !hmac.Equal(sig, chatImageHMAC(d.chatImages.key(d.cfg.Home), raw)) {
		return chatImageRefPayload{}, rpc.Errorf(rpc.CodeConflict, "chat image ref expired; reload session")
	}
	var p chatImageRefPayload
	if err := json.Unmarshal(raw, &p); err != nil || p.V != 1 || (p.K != "embed" && p.K != "disk") || p.P == "" {
		return chatImageRefPayload{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat image ref")
	}
	return p, nil
}

func (d *Daemon) resolveChatEmbedSourcePath(agent, sessionID, transcriptPath string) string {
	src := strings.TrimSpace(transcriptPath)
	if src == "" {
		src = history.TranscriptPathIn(d.agentDataHome(), agent, sessionID, "")
	}
	if agent == "grok" && src != "" && filepath.Base(src) == "updates.jsonl" {
		chat := filepath.Join(filepath.Dir(src), "chat_history.jsonl")
		if fi, err := os.Stat(chat); err == nil && !fi.IsDir() {
			return chat
		}
	}
	return src
}

// signChatMessages 为会话消息中的 image-ref 签发确定性 HMAC 句柄，保持前端列表行键稳定。
// 强制归一化 agent 并校验在受支持 Agent 白名单且 sessionID 非空，阻断命名空间伪造与大小写别名失配。
func (d *Daemon) signChatMessages(agentName, sessionID, transcriptPath string, msgs []history.ChatMessage) {
	if d == nil || len(msgs) == 0 {
		return
	}
	ag := agent.NormalizeName(agentName)
	sid := strings.TrimSpace(sessionID)
	if ag == "" || sid == "" || !slices.Contains(history.Agents, ag) {
		return
	}
	sessKey := ag + ":" + sid
	embedSrc, resolved := "", false
	for mi := range msgs {
		for bi := range msgs[mi].Blocks {
			b := &msgs[mi].Blocks[bi]
			if b.Type != "image-ref" {
				continue
			}
			if b.Embedded != nil {
				if !resolved {
					embedSrc, resolved = d.resolveChatEmbedSourcePath(ag, sid, transcriptPath), true
				}
				if filepath.IsAbs(embedSrc) {
					b.ImageRef = d.signChatImageRef(chatImageRefPayload{
						V: 1, K: "embed", S: sessKey, P: embedSrc,
						Off: b.Embedded.LineOffset, Idx: b.Embedded.ImageIndex, Sc: b.Embedded.Scope, LH: b.Embedded.LineHash,
					})
				}
				continue
			}
			if p := strings.TrimSpace(b.Path); filepath.IsAbs(p) {
				b.ImageRef = d.signChatImageRef(chatImageRefPayload{V: 1, K: "disk", S: sessKey, P: p})
			}
		}
	}
}

func normalizeChatImageSlashPath(p string) string {
	slash := filepath.ToSlash(filepath.Clean(p))
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		slash = strings.ToLower(slash)
	}
	const dataVol = "/system/volumes/data"
	if lower := strings.ToLower(slash); lower == dataVol {
		return "/"
	} else if strings.HasPrefix(lower, dataVol+"/") {
		slash = slash[len(dataVol):]
	}
	if lower := strings.ToLower(slash); strings.HasPrefix(lower, "/private/") {
		rest := lower[len("/private"):]
		for _, pfx := range []string{"/users/", "/var/", "/etc/", "/tmp/"} {
			if strings.HasPrefix(rest, pfx) {
				return slash[len("/private"):]
			}
		}
	}
	return slash
}

func pathWithinDir(target, dir string) bool {
	if dir == "" {
		return false
	}
	tNorm := normalizeChatImageSlashPath(target)
	match := func(d string) bool {
		dNorm := normalizeChatImageSlashPath(d)
		return tNorm == dNorm || strings.HasPrefix(tNorm, dNorm+"/")
	}
	if match(dir) {
		return true
	}
	realDir, err := filepath.EvalSymlinks(dir)
	return err == nil && realDir != dir && match(realDir)
}

func chatImageSensitivePath(candidate, posseHome string) bool {
	clean := filepath.Clean(candidate)
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, sub := range []string{
			".ssh", ".aws", ".gnupg", ".kube", ".docker", ".azure",
			filepath.Join("Library", "Keychains"), filepath.Join(".config", "gh"), filepath.Join(".config", "gcloud"),
			".git-credentials", ".netrc", ".npmrc", ".pypirc",
		} {
			if pathWithinDir(clean, filepath.Join(home, sub)) {
				return true
			}
		}
	}
	if posseHome != "" && pathWithinDir(clean, posseHome) {
		base := strings.ToLower(filepath.Base(clean))
		for _, pfx := range []string{"history.db", "posse.db", "identity"} {
			if strings.HasPrefix(base, pfx) {
				return true
			}
		}
		if base == "desktop-peers.json" {
			return true
		}
		for _, sfx := range []string{".key", ".pem", ".sqlite", ".sqlite3", ".token", ".secret"} {
			if strings.HasSuffix(base, sfx) {
				return true
			}
		}
	}
	return false
}

// openVerifiedRegularFile 以 O_NOFOLLOW | O_NONBLOCK 打开文件并核验常规文件、SameFile 与 DiskIdentity，
// 堵死路径解析到打开之间的符号链接掉包与 rename TOCTOU 窗口。
func openVerifiedRegularFile(path string, expectFI os.FileInfo) (*os.File, os.FileInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, nil, rpc.Errorf(rpc.CodeConflict, "chat image path changed to symlink")
		}
		return nil, nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		f.Close()
		return nil, nil, rpc.Errorf(rpc.CodeBadRequest, "chat image target is not a regular file")
	}
	if expectFI != nil && (!os.SameFile(expectFI, fi) || mediaDiskIdentity(expectFI) != mediaDiskIdentity(fi)) {
		f.Close()
		return nil, nil, rpc.Errorf(rpc.CodeConflict, "chat image file changed during read")
	}
	return f, fi, nil
}

// encodePreviewRGBA 将已解码 RGBA 预览图编码到 <= maxBytes；透明图落 JPEG 前铺白底防发黑，返回独立切片避免钉住大缓冲。
func encodePreviewRGBA(img *image.RGBA, preferPNG bool, maxBytes int) ([]byte, string, error) {
	var buf bytes.Buffer
	hasAlpha := img != nil && !img.Opaque()
	if preferPNG || hasAlpha {
		if err := png.Encode(&buf, img); err == nil && buf.Len() <= maxBytes {
			return bytes.Clone(buf.Bytes()), "image/png", nil
		}
	}
	opaque := img
	if hasAlpha {
		b := img.Bounds()
		opaque = image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
		draw.Draw(opaque, opaque.Bounds(), image.White, image.Point{}, draw.Src)
		draw.Draw(opaque, opaque.Bounds(), img, b.Min, draw.Over)
	}
	for _, q := range []int{85, 68, 45} {
		buf.Reset()
		if err := jpeg.Encode(&buf, opaque, &jpeg.Options{Quality: q}); err != nil {
			return nil, "", err
		}
		if buf.Len() <= maxBytes {
			return bytes.Clone(buf.Bytes()), "image/jpeg", nil
		}
	}
	cur := opaque
	for range 5 {
		bw, bh := cur.Bounds().Dx(), cur.Bounds().Dy()
		nw, nh := max(bw*3/4, 1), max(bh*3/4, 1)
		if nw == bw && nh == bh {
			break
		}
		dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
		xdraw.BiLinear.Scale(dst, dst.Bounds(), cur, cur.Bounds(), draw.Src, nil)
		cur = dst
		buf.Reset()
		if err := jpeg.Encode(&buf, cur, &jpeg.Options{Quality: 45}); err != nil {
			return nil, "", err
		}
		if buf.Len() <= maxBytes {
			return bytes.Clone(buf.Bytes()), "image/jpeg", nil
		}
	}
	return nil, "", rpc.Errorf(rpc.CodeBadRequest, "chat image preview exceeds response limit")
}

// sessionChatImage 按 daemon 签发句柄按需读取并缩放会话图片（本机、远端与历史回看共用）。
func (d *Daemon) sessionChatImage(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.deskRejectTerminalPeer(ctx, "session.chat.image"); err != nil {
		return nil, err
	}
	if err := d.authorizeTerminalHistoryAccess(ctx); err != nil {
		return nil, err
	}
	if !isDesktopReadOnlyRequest(ctx) {
		_, isDirect := directPeerFingerprint(ctx)
		peerPID, hasPID := rpc.PeerPID(ctx)
		if isDirect || !hasPID || peerPID <= 0 {
			return nil, rpc.Errorf(rpc.CodeReadOnly, "desktop identity is required for non-local session.chat.image")
		}
	}

	p, err := decodeRPC[rpc.SessionChatImageParams](raw)
	if err != nil {
		return nil, err
	}
	ref, err := d.verifyChatImageRef(strings.TrimSpace(p.Ref))
	if err != nil {
		return nil, err
	}
	return d.readChatImageByRef(ctx, ref, p.MaxPx)
}

// readChatImageByRef 执行已验签句柄的路径边界检查、并发解码与缓存复用，供桌面端与手机端共用。
func (d *Daemon) readChatImageByRef(ctx context.Context, ref chatImageRefPayload, maxPx int) (rpc.SessionChatImageResult, error) {
	if err := filePath(ref.P); err != nil {
		return rpc.SessionChatImageResult{}, err
	}
	if chatImageSensitivePath(ref.P, d.cfg.Home) {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "path is not allowed for chat image preview")
	}
	realPath, err := filepath.EvalSymlinks(ref.P)
	if err != nil {
		return rpc.SessionChatImageResult{}, mediaReadError(ctx, err)
	}
	if chatImageSensitivePath(realPath, d.cfg.Home) {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodePermissionDenied, "path is not allowed for chat image preview")
	}
	fi, err := os.Stat(realPath)
	if err != nil {
		return rpc.SessionChatImageResult{}, mediaReadError(ctx, err)
	}
	if !fi.Mode().IsRegular() {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "chat image target is not a regular file")
	}

	maxPx = min(max(maxPx, 0), chatImageHardMaxPx)
	if maxPx == 0 {
		maxPx = chatImageDefaultMaxPx
	}

	cacheSum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%d|%d|%s|%s|%d", realPath, mediaDiskIdentity(fi), ref.K, ref.Off, ref.Idx, ref.Sc, ref.LH, maxPx)))
	cacheKey := hex.EncodeToString(cacheSum[:])
	if cached, ok := d.chatImages.get(cacheKey); ok {
		return cached, ctx.Err()
	}

	d.chatImages.initSem()
	select {
	case d.chatImages.sem <- struct{}{}:
	case <-ctx.Done():
		return rpc.SessionChatImageResult{}, ctx.Err()
	}
	defer func() { <-d.chatImages.sem }()

	if cached, ok := d.chatImages.get(cacheKey); ok {
		return cached, ctx.Err()
	}

	d.chatImages.loads.Add(1)
	f, openedFI, err := openVerifiedRegularFile(realPath, fi)
	if err != nil {
		return rpc.SessionChatImageResult{}, mediaReadError(ctx, err)
	}
	defer f.Close()

	var data []byte
	switch ref.K {
	case "disk":
		if openedFI.Size() > files.MaxSize {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "file exceeds the maximum size of %d bytes", files.MaxSize)
		}
		data, err = history.ReadMediaBytes(ctx, f, files.MaxSize)
	case "embed":
		if ref.Off < 0 || ref.Idx < 0 || ref.Idx > 65536 || ref.LH == "" {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid embedded chat image ref")
		}
		data, err = history.ReadChatImageFileContext(ctx, f, realPath, history.ChatImageEmbed{
			LineOffset: ref.Off, ImageIndex: ref.Idx, LineHash: ref.LH, Scope: ref.Sc,
		}, files.MaxSize)
	default:
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "invalid chat image ref")
	}
	if err != nil {
		if errors.Is(err, history.ErrImageChanged) {
			return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeConflict, "chat image source changed; reload session")
		}
		return rpc.SessionChatImageResult{}, mediaReadError(ctx, err)
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "target is not a supported image")
	}
	switch strings.ToLower(format) {
	case "png", "jpeg", "jpg", "gif", "webp":
	default:
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "unsupported image format")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > chatImageMaxSide || cfg.Height > chatImageMaxSide || int64(cfg.Width)*int64(cfg.Height) > chatImageMaxPixels {
		return rpc.SessionChatImageResult{}, rpc.Errorf(rpc.CodeBadRequest, "image dimensions %dx%d exceed limit", cfg.Width, cfg.Height)
	}

	// 全路径解码并重编码以剥离多义文件尾随字节；PNG 未超 maxPx 时保留无损 PNG（<= 2 MiB）。
	bigSource := int64(cfg.Width)*int64(cfg.Height) > chatImageBigPixels
	pi, perr := media.FittedPreviewBytes(data, maxPx, maxPx)
	data = nil
	if perr != nil {
		return rpc.SessionChatImageResult{}, mediaReadError(ctx, perr)
	}
	preferPNG := strings.EqualFold(format, "png") && cfg.Width <= maxPx && cfg.Height <= maxPx
	outData, outMime, err := encodePreviewRGBA(pi.Img, preferPNG, chatImageMaxResponseBytes)
	pi = media.PreviewImage{}
	if err != nil {
		return rpc.SessionChatImageResult{}, err
	}
	if bigSource {
		debug.FreeOSMemory()
	}

	res := rpc.SessionChatImageResult{Data: outData, Mime: outMime, Width: cfg.Width, Height: cfg.Height}
	d.chatImages.put(cacheKey, res)
	return res, ctx.Err()
}
