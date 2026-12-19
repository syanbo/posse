// Package media 列出会话里的图片和视频，桌面的图片面板和手机共用：
//   - 粘贴的：终端里显示成 [Image #N]。Claude 存在会话的图片目录里，Codex 内嵌在会话文件里，
//     Grok、Cursor 存在自己的 assets 目录、会话文件里列出路径；
//   - agent 生成的：Claude、Grok 工具返回的图片（截图、读进来的图片文件），内嵌在会话文件里；
//     Codex 工具返回的内嵌图片，以及 ~/.codex/generated_images/<会话 ID>/ 中没有内嵌副本的图片；
//     Cursor 助手通过 Read / ReadFile 查看且仍在磁盘上的图片文件；
//     Claude、Codex、Grok 工具输出里提到的视频文件（录屏工具返回的路径等），缩略图由 Quick Look 取第一帧。
package media

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"posse/internal/history"
)

// Item.Tag 的取值。
const (
	TagGenerated  = "generated"  // Codex 生成的图片（ig_ 开头）
	TagCodeOutput = "codeOutput" // 代码执行的产出（exec- 开头）
	TagPasted     = "pasted"     // 粘贴的图片，没有序号时
)

// Item 是会话里的一张图片或一个视频。
type Item struct {
	Key   string // 粘贴的和 Codex 的是文件路径，Claude 工具返回的是它在会话文件里的位置，视频是路径加修改时间
	N     int    // 粘贴的图片的序号
	Label string // 文件名、工具名或 #序号；没有可显示的名字时为空，由 Tag 说是哪一类
	Tag   string // TagGenerated、TagCodeOutput、TagPasted：窗口和手机按自己的语言写出这一类的叫法
	At    time.Time
	Path  string             // 磁盘上的图片或视频
	Tool  *history.ToolImage // 工具返回的图片，内容在会话文件 Src 里
	Src   string
	Video bool
}

// Supported 报告能不能列这个 agent 的图片。
func Supported(agent string) bool {
	return agent == "claude" || agent == "codex" || agent == "grok" || agent == "antigravity" || agent == "opencode"
}

// Source 是图片从哪来：磁盘上的文件，或 agent 读的文件、返回它的工具。
func (it Item) Source() string {
	switch {
	case it.Tool == nil:
		return it.Path
	case it.Tool.Path != "":
		return it.Tool.Path
	}
	return it.Tool.Tool
}

// Mime 是图片的类型；视频和认不出的为空。
func (it Item) Mime() string {
	if it.Video {
		return ""
	}
	if it.Tool != nil && it.Tool.Media != "" {
		return it.Tool.Media
	}
	switch strings.ToLower(filepath.Ext(it.Path)) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	}
	return ""
}

// Scanner 增量找一个会话的图片和视频，不是并发安全的。
type Scanner struct {
	agent, sid, transcript string
	dir                    string // Claude 会话的图片目录，找到后不再找
	images                 *history.ImageScanner
	videos                 *history.VideoScanner
	digests                map[string]fileDigest
}

func NewScanner(agent, sid, transcript string) *Scanner {
	return &Scanner{agent: agent, sid: sid, transcript: transcript}
}

// Found 报告找没找到会话文件：没找到时列不出内嵌的图片，不能说成会话里没有图片。
func (s *Scanner) Found() bool {
	return s != nil && s.images != nil
}

// Same 报告 s 是不是这个会话的；会话 ID 和会话文件是 agent 启动后才报上来的，变了要换一个 Scanner。nil 不是任何会话的。
func (s *Scanner) Same(agent, sid, transcript string) bool {
	return s != nil && s.agent == agent && s.sid == sid && s.transcript == transcript
}

// Scan 返回粘贴的和 agent 生成的，都是新的在前。
func (s *Scanner) Scan() (pasted, made []Item) {
	switch s.agent {
	case "claude":
		if s.dir == "" {
			s.dir = ClaudeImageDir(s.sid, s.transcript)
		}
		pasted = ListImages(s.dir)
	case "antigravity":
		pasted, made, _ = antigravityMedia(context.Background(), history.TranscriptPath(s.agent, s.sid, s.transcript))
	case "codex":
		made = CodexImages(s.sid)
	}
	// 会话文件要等 agent 写下第一条记录才出现，找不到就下次再找
	if s.images == nil {
		if path := history.TranscriptPath(s.agent, s.sid, s.transcript); path != "" {
			s.images = history.NewImageScanner(s.agent, path)
		}
	}
	if s.images != nil {
		if imgs, err := s.images.Scan(); err == nil {
			if s.agent == "codex" {
				made = s.withoutEmbeddedCopies(made, imgs)
			}
			p, m := SessionItems(s.images.Path(), imgs)
			pasted = append(pasted, p...)
			made = append(made, m...)
		}
	}
	if s.videos == nil {
		if path := history.TranscriptPath(s.agent, s.sid, s.transcript); path != "" {
			s.videos = history.NewVideoScanner(s.agent, path)
		}
	}
	if s.videos != nil {
		if vs, err := s.videos.Scan(); err == nil {
			made = append(made, VideoItems(vs)...)
		}
	}
	if s.agent == "antigravity" {
		pasted, made = uniqueAntigravityMedia(pasted, made)
		slices.SortStableFunc(pasted, func(a, b Item) int { return b.At.Compare(a.At) })
	}
	slices.SortStableFunc(made, func(a, b Item) int { return b.At.Compare(a.At) })
	return pasted, made
}

// 目录图片是内嵌结果的副本时只隐藏目录项；两次工具查看仍各自保留快照。
type fileDigest struct {
	info os.FileInfo
	sum  [sha256.Size]byte
}

func (s *Scanner) withoutEmbeddedCopies(items []Item, images []history.ToolImage) []Item {
	embedded := map[[sha256.Size]byte]bool{}
	for _, im := range images {
		if !im.Pasted && im.Digest != ([sha256.Size]byte{}) {
			embedded[im.Digest] = true
		}
	}
	if len(embedded) == 0 {
		s.digests = nil
		return items
	}
	cache := make(map[string]fileDigest, len(items))
	out := items[:0]
	for _, it := range items {
		d, ok := s.digests[it.Path]
		fi, err := os.Stat(it.Path)
		if err != nil {
			out = append(out, it)
			continue
		}
		if !ok || !os.SameFile(d.info, fi) || d.info.Size() != fi.Size() || !d.info.ModTime().Equal(fi.ModTime()) {
			f, err := os.Open(it.Path)
			if err != nil {
				out = append(out, it)
				continue
			}
			h := sha256.New()
			_, err = io.Copy(h, f)
			f.Close()
			if err != nil {
				out = append(out, it)
				continue
			}
			d = fileDigest{info: fi}
			copy(d.sum[:], h.Sum(nil))
		}
		cache[it.Path] = d
		if !embedded[d.sum] {
			out = append(out, it)
		}
	}
	s.digests = cache
	return out
}

// ClaudeImageDir 找 Claude 会话保存粘贴图片的目录：/private/tmp/claude-<uid>/<项目目录编码>/<会话 ID>/images。
// 项目目录编码和会话文件所在目录同名；拿不到会话文件时按会话 ID 找。
func ClaudeImageDir(sid, transcript string) string {
	if sid == "" || strings.ContainsAny(sid, `/\*?[`) {
		return ""
	}
	isDir := func(p string) bool {
		fi, err := os.Stat(p)
		return err == nil && fi.IsDir()
	}
	roots := []string{fmt.Sprintf("/private/tmp/claude-%d", os.Getuid()), filepath.Join(os.TempDir(), fmt.Sprintf("claude-%d", os.Getuid()))}
	if transcript != "" {
		for _, root := range roots {
			if p := filepath.Join(root, filepath.Base(filepath.Dir(transcript)), sid, "images"); isDir(p) {
				return p
			}
		}
	}
	for _, root := range roots {
		if m, _ := filepath.Glob(filepath.Join(root, "*", sid, "images")); len(m) > 0 {
			return m[0]
		}
	}
	return ""
}

// ListImages 列出目录里以序号命名的图片（1.png、2.jpg…），序号大的（新的）在前。
func ListImages(dir string) []Item {
	entries, _ := os.ReadDir(dir)
	var out []Item
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if e.IsDir() || (ext != ".png" && ext != ".jpg" && ext != ".jpeg") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
		if err != nil {
			continue
		}
		path := filepath.Join(dir, e.Name())
		out = append(out, Item{Key: path, N: n, Label: fmt.Sprintf("#%d", n), Path: path})
	}
	slices.SortFunc(out, func(a, b Item) int { return b.N - a.N })
	return out
}

// CodexImages 列出 Codex 会话生成的图片：ig_ 开头的是图像生成工具画的，exec- 开头的是跑代码产出的。新的在前。
func CodexImages(sid string) []Item {
	home, err := os.UserHomeDir()
	if sid == "" || strings.ContainsAny(sid, `/\*?[`) || err != nil {
		return nil
	}
	dir := filepath.Join(home, ".codex", "generated_images", sid)
	entries, _ := os.ReadDir(dir)
	var out []Item
	for _, e := range entries {
		if e.IsDir() || !IsImageFile(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		label, tag := e.Name(), ""
		switch {
		case strings.HasPrefix(label, "ig_"):
			label, tag = "", TagGenerated
		case strings.HasPrefix(label, "exec-"):
			label, tag = "", TagCodeOutput
		}
		path := filepath.Join(dir, e.Name())
		out = append(out, Item{Key: path, Label: label, Tag: tag, At: fi.ModTime(), Path: path})
	}
	slices.SortFunc(out, func(a, b Item) int { return b.At.Compare(a.At) })
	return out
}

// VideoItems 把工具输出里提到、磁盘上还在的视频排成新的在前。Key 带上修改时间：
// 录屏开始时工具就返回了路径，文件还没写完时取不到缩略图，写完后换了 Key 再取。
func VideoItems(videos []history.ToolVideo) []Item {
	var out []Item
	for i := len(videos) - 1; i >= 0; i-- {
		v := videos[i]
		fi, err := os.Stat(v.Path)
		if err != nil || fi.IsDir() {
			continue
		}
		at := v.At
		if at.IsZero() {
			at = fi.ModTime()
		}
		key := fmt.Sprintf("%s@%d", v.Path, fi.ModTime().UnixNano())
		out = append(out, Item{Key: key, Label: filepath.Base(v.Path), At: at, Path: v.Path, Video: true})
	}
	return out
}

func IsImageFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

// SessionItems 把会话文件里找到的图片分成粘贴的和 agent 生成的，都是新的在前：
// 粘贴的标上序号（agent 每次启动序号从 #1 重新数，所以 Key 用位置或文件路径），
// 生成的标上读的文件名或工具名。
func SessionItems(src string, imgs []history.ToolImage) (pasted, made []Item) {
	pasted, made, _ = SessionItemsContext(context.Background(), src, imgs)
	return pasted, made
}

type diskFileKey struct {
	dev uint64
	ino uint64
}

func diskFileIdentity(fi os.FileInfo) (diskFileKey, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return diskFileKey{}, false
	}
	return diskFileKey{dev: uint64(st.Dev), ino: uint64(st.Ino)}, true
}

// SessionItemsContext 支持取消检查，供目标媒体扫描在逐项 Stat 磁盘文件时响应取消。
func SessionItemsContext(ctx context.Context, src string, imgs []history.ToolImage) (pasted, made []Item, err error) {
	pastedKeys := map[diskFileKey]bool{}
	seenKeys := map[diskFileKey]bool{}
	var pastedFallback, seenFallback []os.FileInfo
	pastedPaths := map[string]bool{}
	seenPaths := map[string]bool{}
	for _, im := range imgs {
		if !im.Pasted || !im.OnDisk || im.Path == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		pastedPaths[im.Path] = true
		if fi, statErr := os.Stat(im.Path); statErr == nil && fi.Mode().IsRegular() {
			if k, ok := diskFileIdentity(fi); ok {
				pastedKeys[k] = true
			} else {
				pastedFallback = append(pastedFallback, fi)
			}
		}
	}
	sameAsAny := func(infos []os.FileInfo, fi os.FileInfo) bool {
		for _, other := range infos {
			if os.SameFile(other, fi) {
				return true
			}
		}
		return false
	}
	for i := len(imgs) - 1; i >= 0; i-- {
		im := imgs[i]
		it := Item{Key: fmt.Sprintf("%s:%d:%d", src, im.Offset, im.Index), At: im.At, Tool: &im, Src: src}
		if im.Digest != ([sha256.Size]byte{}) {
			// 相同偏移换了内容时，桌面缩略图和手机缓存都必须重新读取。
			it.Key += fmt.Sprintf(":%x", im.Digest)
		}
		if im.OnDisk {
			it.Key, it.Path, it.Tool, it.Src = im.Path, im.Path, nil, ""
		}
		if im.Pasted {
			it.N, it.Tag = im.N, TagPasted
			if im.N > 0 {
				it.Tag = ""
				it.Label = fmt.Sprintf("#%d", im.N)
			}
			pasted = append(pasted, it)
			continue
		}
		if im.OnDisk {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			// 保留原始路径不做词法 Clean，按真实文件身份去重（含符号链接别名），只放行普通文件避免 FIFO 阻塞
			if pastedPaths[im.Path] || seenPaths[im.Path] {
				continue
			}
			fi, statErr := os.Stat(im.Path)
			if statErr != nil || !fi.Mode().IsRegular() {
				continue
			}
			if k, ok := diskFileIdentity(fi); ok {
				if pastedKeys[k] || seenKeys[k] {
					continue
				}
				seenKeys[k] = true
			} else {
				if sameAsAny(pastedFallback, fi) || sameAsAny(seenFallback, fi) {
					continue
				}
				seenFallback = append(seenFallback, fi)
			}
			seenPaths[im.Path] = true
			it.Path = im.Path
			it.At = fi.ModTime()
			it.Key = fmt.Sprintf("%s@%d", im.Path, fi.ModTime().UnixNano())
		}
		it.Label = im.Tool
		if im.Path != "" {
			it.Label = filepath.Base(im.Path)
		} else if j := strings.LastIndex(it.Label, "__"); j >= 0 {
			// mcp__iphone-use__phone_screenshot 只写工具名
			it.Label = it.Label[j+2:]
		}
		made = append(made, it)
	}
	return pasted, made, ctx.Err()
}

// readRegularFile 非阻塞打开并核对为普通文件后再读取，避免命中命名管道（FIFO）时卡死缩略图或预览队列。
func readRegularFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return io.ReadAll(f)
}

// ScaledImage 解码图片并缩到最宽 width 像素；本来就更小的不放大。
func ScaledImage(path string, width int) (*image.RGBA, error) {
	b, err := readRegularFile(path)
	if err != nil {
		return nil, err
	}
	img, _, err := decodeScaled(b, width)
	return img, err
}

// FittedImage 解码图片并等比缩到宽不超过 maxW、高不超过 maxH 像素；本来就更小的不放大。
// 悬浮预览用它，长截图按宽缩完还有上万像素高，只缩宽会白占几十 MB。
func FittedImage(path string, maxW, maxH int) (*image.RGBA, error) {
	b, err := readRegularFile(path)
	if err != nil {
		return nil, err
	}
	img, _, err := decodeFit(b, maxW, maxH)
	return img, err
}

// ScaledImageBytes 是 ScaledImage 读内存里的图片，顺带返回原始尺寸。
func ScaledImageBytes(b []byte, width int) (*image.RGBA, image.Point, error) {
	return decodeScaled(b, width)
}

// PNGBytes 读图片文件，返回 PNG 编码的内容（剪贴板的图片只认 PNG）：本来就是 PNG 的原样返回，
// 别的格式（JPEG、WebP、GIF 取第一帧）按原分辨率解码后重新编码。
func PNGBytes(path string) ([]byte, error) {
	b, err := readRegularFile(path)
	if err != nil {
		return nil, err
	}
	return PNGData(b)
}

// PNGData 把目标资源的原始字节转成剪贴板图片，不借用本机同名路径。
func PNGData(b []byte) ([]byte, error) {
	if bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")) {
		return b, nil
	}
	img, _, err := decodeAny(b)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := png.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// PreviewImage 是 DecodePreview 解出的图片。
type PreviewImage struct {
	Img    *image.RGBA
	Size   image.Point // 原始尺寸
	Format string      // image.Decode 认出的格式，如 png、jpeg
}

// DecodePreview 解码文件标签里预览的图片：按原分辨率，超过 maxPixels 个像素才等比缩小，放大看细节时还是原来的像素。
func DecodePreview(path string, maxPixels int) (PreviewImage, error) {
	b, err := readRegularFile(path)
	if err != nil {
		return PreviewImage{}, err
	}
	return DecodePreviewBytes(b, maxPixels)
}

// DecodePreviewBytes 是 DecodePreview 解内存里的图片。
func DecodePreviewBytes(data []byte, maxPixels int) (PreviewImage, error) {
	return decodePreview(data, maxPixels, 0)
}

// DecodeLargePreviewBytes 和 DecodePreviewBytes 一样，只是原图超过 areaAbove 像素、又要缩小时改用面积平均
// （areaScale）：CatmullRom 的中间缓冲是「目标宽 × 原图高」每格 32 字节，4800 万像素的照片缩一半要 1 GB 多。
func DecodeLargePreviewBytes(data []byte, maxPixels, areaAbove int) (PreviewImage, error) {
	return decodePreview(data, maxPixels, areaAbove)
}

// decodePreview 解码并缩到 maxPixels 以内；areaAbove 为 0 时一律用 CatmullRom。
func decodePreview(data []byte, maxPixels, areaAbove int) (PreviewImage, error) {
	src, format, err := decodeAny(data)
	if err != nil {
		return PreviewImage{}, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if n := w * h; n > maxPixels {
		k := math.Sqrt(float64(maxPixels) / float64(n))
		w, h = max(int(float64(w)*k), 1), max(int(float64(h)*k), 1)
	}
	if rgba, ok := src.(*image.RGBA); ok && w == b.Dx() && h == b.Dy() && b.Min == (image.Point{}) && rgba.Stride == 4*w {
		// 宽高都不用缩、解出来已经是 RGBA（不透明的 PNG）：照拷一份逐字节相同，直接用，省一张原图大小的内存。
		// 极窄的图宽缩不动、只有高要缩时不算（下面照旧按宽没变拷贝）
		return PreviewImage{Img: rgba, Size: b.Size(), Format: format}, nil
	}
	if areaAbove > 0 && b.Dx()*b.Dy() > areaAbove && (w != b.Dx() || h != b.Dy()) {
		return PreviewImage{Img: areaScale(src, w, h), Size: b.Size(), Format: format}, nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if w == b.Dx() {
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	} else {
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	}
	return PreviewImage{Img: dst, Size: b.Size(), Format: format}, nil
}

// decodeAny 先用 Go 解码，解不开再交给系统的 ImageIO：浏览器、预览能显示的不合规图片 Go 会拒绝，
// 比如带 tRNS 的 RGBA PNG（规范不允许，libpng 只警告后忽略）。两边都解不开报 Go 的错。
func decodeAny(data []byte) (image.Image, string, error) {
	img, format, err := image.Decode(bytes.NewReader(data))
	if err == nil {
		return img, format, nil
	}
	if img, format, err2 := decodeSystem(data); err2 == nil {
		return img, format, nil
	}
	return nil, "", err
}

// FittedPreviewBytes 解码内存里的图片并等比缩到宽不超过 maxW、高不超过 maxH 像素（本来更小不放大），同时返回原图尺寸与格式。
func FittedPreviewBytes(data []byte, maxW, maxH int) (PreviewImage, error) {
	return decodeFitPreview(data, maxW, maxH)
}

func decodeScaled(data []byte, width int) (*image.RGBA, image.Point, error) {
	return decodeFit(data, width, 0)
}

// decodeFit 缩到宽不超过 maxW、高不超过 maxH（0 是不限高）。
func decodeFit(data []byte, maxW, maxH int) (*image.RGBA, image.Point, error) {
	pi, err := decodeFitPreview(data, maxW, maxH)
	return pi.Img, pi.Size, err
}

func decodeFitPreview(data []byte, maxW, maxH int) (PreviewImage, error) {
	src, format, err := decodeAny(data)
	if err != nil {
		return PreviewImage{}, err
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if maxW > 0 && w > maxW {
		h = max(h*maxW/w, 1)
		w = maxW
	}
	if maxH > 0 && h > maxH {
		w = max(w*maxH/h, 1)
		h = maxH
	}
	if rgba, ok := src.(*image.RGBA); ok && w == b.Dx() && h == b.Dy() && b.Min == (image.Point{}) && rgba.Stride == 4*w {
		return PreviewImage{Img: rgba, Size: b.Size(), Format: format}, nil
	}
	if b.Dx()*b.Dy() > 24<<20 && (w != b.Dx() || h != b.Dy()) {
		return PreviewImage{Img: areaScale(src, w, h), Size: b.Size(), Format: format}, nil
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if w == b.Dx() && h == b.Dy() {
		draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	} else {
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	}
	return PreviewImage{Img: dst, Size: b.Size(), Format: format}, nil
}

// Decode 解码一张图片（视频取第一帧）并缩到最宽 width 像素。
func Decode(it Item, width int) (*image.RGBA, error) {
	if it.Video {
		thumb, err := VideoThumb(it)
		if err != nil {
			return nil, err
		}
		return ScaledImage(thumb, width)
	}
	if it.Tool == nil {
		return ScaledImage(it.Path, width)
	}
	b, err := ReadImage(it)
	if err != nil {
		return nil, err
	}
	img, _, err := ScaledImageBytes(b, width)
	return img, err
}

// ReadImage 读图片的原始内容：磁盘上的文件，或从会话文件里取出工具返回的那张（是 agent 当时看到的样子）。
func ReadImage(it Item) ([]byte, error) {
	if it.Video {
		return nil, errors.New("not an image")
	}
	if it.Tool == nil {
		return readRegularFile(it.Path)
	}
	return history.ReadToolImage(it.Src, *it.Tool)
}

// videoThumbWidth 是 Quick Look 取缩略图的尺寸，够桌面悬停放大用。
const videoThumbWidth = 1120

// VideoThumb 用 Quick Look 取视频的缩略图（第一帧），存在临时目录里，同一个 Key 只取一次。
func VideoThumb(it Item) (string, error) {
	dir := filepath.Join(os.TempDir(), "posse-video-thumbs")
	sum := sha1.Sum([]byte(it.Key))
	out := filepath.Join(dir, fmt.Sprintf("%x.png", sum[:8]))
	if _, err := os.Stat(out); err == nil {
		return out, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(dir, "ql-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	path := it.Path
	if err := exec.CommandContext(ctx, "/usr/bin/qlmanage", "-t", "-s", strconv.Itoa(videoThumbWidth), "-o", tmp, path).Run(); err != nil {
		return "", err
	}
	// qlmanage 取不到缩略图时退出码也是 0，只是不出文件
	if err := os.Rename(filepath.Join(tmp, filepath.Base(path)+".png"), out); err != nil {
		return "", err
	}
	return out, nil
}

// WriteToolImage 把编码在会话产物里的图片写到临时目录，返回写出的路径。
func WriteToolImage(it Item) (string, error) {
	b, err := ReadImage(it)
	if err != nil {
		return "", err
	}
	ext := ".png"
	switch it.Mime() {
	case "image/jpeg":
		ext = ".jpg"
	case "image/gif":
		ext = ".gif"
	case "image/webp":
		ext = ".webp"
	}
	dir := filepath.Join(os.TempDir(), "posse-images")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := strings.TrimPrefix(it.Label, "#")
	if ext2 := filepath.Ext(name); ext2 != "" {
		name = strings.TrimSuffix(name, ext2)
	}
	sum := sha1.Sum([]byte(it.Key))
	path := filepath.Join(dir, fmt.Sprintf("%s-%x%s", name, sum[:4], ext))
	return path, os.WriteFile(path, b, 0o600)
}

// maybeAnimated 看文件头猜是不是动图，不是的不用交给 ImageIO 数帧：
// PNG 要在 IDAT 之前有 acTL，WebP 要有 VP8X 的动画标志，GIF 一律算可能是。
func maybeAnimated(b []byte) bool {
	switch {
	case bytes.HasPrefix(b, []byte("GIF8")):
		return true
	case len(b) > 20 && bytes.HasPrefix(b, []byte("RIFF")) && string(b[8:16]) == "WEBPVP8X":
		return b[20]&0x02 != 0
	case bytes.HasPrefix(b, []byte("\x89PNG\r\n\x1a\n")):
		for i := 8; i+8 <= len(b); {
			n := int(binary.BigEndian.Uint32(b[i:]))
			switch string(b[i+4 : i+8]) {
			case "acTL":
				return true
			case "IDAT":
				return false
			}
			if n < 0 || n > len(b) {
				return false
			}
			i += 12 + n
		}
	}
	return false
}
