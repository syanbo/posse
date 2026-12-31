package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	_ "golang.org/x/image/webp"

	"github.com/egoist/mygo/netproxy"
	"github.com/egoist/mygo/ui"

	"posse/internal/media"
)

// mdImages 载入文件预览与对话流里的图片，按地址缓存在打开的视图上，受有界 LRU 约束，关掉标签即释放。
// 相对路径按文档所在目录找，/ 开头的找不到时按工作区根目录找（GitHub 上 / 指仓库根目录）；
// http(s) 的图片照 GitHub 下载；data: 地址直接解。
type mdImages struct {
	dir, root string
	// 远端文档或会话图片用回调接管来源，避免同名路径或 ~/ 被解释成本机文件。
	readLocal func(string) ([]byte, string, error)
	request   appRequest
	version   uint64
	// 可选每实例像素与 LRU 预算覆盖；为 0 时使用包级默认值。
	maxPixels     int
	maxBitmaps    int
	maxPixelBytes int64

	ctx           context.Context
	cancel        context.CancelFunc
	mu            sync.Mutex
	m             map[string]*mdImgEntry
	clock         uint64
	activeBitmaps int
	pixelBytes    int64
	rev           *ui.Signal[uint64]
	closed        chan struct{} // 文档关掉时关闭：排队等下载名额的图不再发请求
	closeOnce     sync.Once
}

// errMDClosed 是文档关掉了、没去下载的图。不会显示：文档已经不在了。
var errMDClosed = errors.New("document closed")

func (l *mdImages) close() {
	l.closeOnce.Do(func() {
		l.cancel()
		close(l.closed)
		l.mu.Lock()
		hadBitmaps := l.activeBitmaps > 0 || l.pixelBytes > 0
		for _, e := range l.m {
			e.src = nil
			e.pixBytes = 0
		}
		l.activeBitmaps = 0
		l.pixelBytes = 0
		l.mu.Unlock()
		if hadBitmaps {
			time.AfterFunc(time.Second, debug.FreeOSMemory)
		}
	})
}

type mdImgEntry struct {
	src       ui.ImageSource
	w, h      float32 // 原图尺寸（LRU 逐出位图后保留，避免重入视口时骨架高度跳动）
	fileBytes int64
	format    string
	absPath   string
	err       error
	done      bool
	loading   bool
	evicted   bool
	mounted   int // 当前在屏挂载引用计数，> 0 时绝不逐出以杜绝共享 rev 死循环
	used      uint64
	pixBytes  int64
}

// 解出的位图最多这么多像素，超过的等比缩小：README 的截图常有 2400 宽，预览版心只有 820。
const mdMaxPixels = 4 << 20

// 对话视图与 Markdown 预览有界位图 LRU 默认预算（对照 docs/postmortems/006）。
const (
	mdImageMaxBitmaps    = 48
	mdImageMaxPixelBytes = 96 << 20
)

// 远程图片的大小上限和超时。
const (
	mdMaxDownload = 20 << 20
	mdFetchTime   = 20 * time.Second
)

var errSVGText = errors.New("svg with text")

var mdHTTP = &http.Client{Timeout: mdFetchTime, Transport: netproxy.Transport()}
var mdTargetHTTP = targetImageHTTP()

// mdFetchSlots 是同时下载的远程图片数：一篇文档里几十张徽章、截图时不一起发请求、一起占着内存（每张最多 mdMaxDownload）。
// 排队不算进超时，拿到名额才开始计时
const mdFetchSlots = 4

var mdFetching = make(chan struct{}, mdFetchSlots)

func newMDImages(dir, root string) *mdImages {
	ctx, cancel := context.WithCancel(context.Background())
	return &mdImages{dir: dir, root: root, ctx: ctx, cancel: cancel, m: map[string]*mdImgEntry{}, rev: ui.NewSignal(uint64(0)), closed: make(chan struct{})}
}

func (l *mdImages) bitmapLimit() (int, int64) {
	maxN := l.maxBitmaps
	if maxN <= 0 {
		maxN = mdImageMaxBitmaps
	}
	maxB := l.maxPixelBytes
	if maxB <= 0 {
		maxB = mdImageMaxPixelBytes
	}
	return maxN, maxB
}

func mdImageSourceBytes(src ui.ImageSource) int64 {
	if bm, ok := src.(*ui.Bitmap); ok && bm != nil {
		bw, bh := bm.Size()
		if bw > 0 && bh > 0 {
			return int64(bw) * int64(bh) * 4
		}
	}
	return 0
}

// pin 标记该图片当前已挂载在视口内，防止 LRU 逐出正在显示的位图触发共享 rev 死循环。
func (l *mdImages) pin(src string) {
	if l == nil || src == "" {
		return
	}
	l.mu.Lock()
	e, ok := l.m[src]
	if !ok {
		e = &mdImgEntry{}
		l.m[src] = e
	}
	e.mounted++
	l.mu.Unlock()
}

// unpin 解除视口挂载引用；条目滑出视口后若超出预算立刻按 LRU 回收离屏位图。
func (l *mdImages) unpin(src string) {
	if l == nil || src == "" {
		return
	}
	l.mu.Lock()
	if e, ok := l.m[src]; ok {
		if e.mounted > 0 {
			e.mounted--
		}
		if e.mounted == 0 {
			l.evictLocked("")
		}
	}
	l.mu.Unlock()
}

func (l *mdImages) evictLocked(keepKey string) {
	maxN, maxB := l.bitmapLimit()
	for (l.activeBitmaps > maxN || l.pixelBytes > maxB) && l.activeBitmaps > 0 {
		var oldest *mdImgEntry
		var oldestUsed uint64 = ^uint64(0)
		for k, e := range l.m {
			// 仅逐出已滑出视口（mounted == 0）且真正占用像素的离屏位图；SVG 与在屏位图不逐出。
			if k == keepKey || e.src == nil || e.mounted > 0 || e.pixBytes <= 0 {
				continue
			}
			if e.used < oldestUsed {
				oldestUsed = e.used
				oldest = e
			}
		}
		if oldest == nil {
			break
		}
		l.pixelBytes -= oldest.pixBytes
		if l.pixelBytes < 0 {
			l.pixelBytes = 0
		}
		oldest.src = nil
		oldest.pixBytes = 0
		oldest.evicted = true
		l.activeBitmaps--
		if l.activeBitmaps < 0 {
			l.activeBitmaps = 0
		}
	}
}

// get 返回图片现在的样子，第一次问或被 LRU 逐出后在后台开始载入，载完重画。
func (l *mdImages) get(src string) mdImgEntry {
	c := ui.Current()
	l.mu.Lock()
	if l.rev == nil {
		l.rev = ui.NewSignal(uint64(0))
	}
	rev := l.rev
	e, ok := l.m[src]
	needLoad := false
	if !ok {
		e = &mdImgEntry{loading: true}
		l.m[src] = e
		needLoad = true
	} else if !e.done && !e.loading {
		// pin() 先于 get() 建立了空占位条目：首次访问立即启动加载。
		e.loading = true
		needLoad = true
	} else if e.evicted && !e.loading {
		// 滚回视口时重新加载位图，但保留已有 w, h 让占位骨架维持原尺寸不跳动。
		e.evicted = false
		e.loading = true
		e.err = nil
		needLoad = true
	} else if e.src != nil {
		l.clock++
		e.used = l.clock
	}
	if needLoad && l.ctx.Err() == nil {
		entry := e
		go func() {
			img, w, h, fBytes, fFmt, fAbs, err := l.loadMeta(src)
			l.mu.Lock()
			if l.ctx.Err() != nil {
				l.mu.Unlock()
				return
			}
			// 扣除旧位图计数（防御重复入驻）
			if entry.src != nil && entry.pixBytes > 0 {
				l.activeBitmaps--
				l.pixelBytes -= entry.pixBytes
				if l.activeBitmaps < 0 {
					l.activeBitmaps = 0
				}
				if l.pixelBytes < 0 {
					l.pixelBytes = 0
				}
			}
			entry.src = img
			if w > 0 && h > 0 {
				entry.w, entry.h = w, h
			}
			if fBytes > 0 {
				entry.fileBytes = fBytes
			}
			if fFmt != "" {
				entry.format = fFmt
			}
			if fAbs != "" {
				entry.absPath = fAbs
			}
			entry.err = err
			entry.done = true
			entry.loading = false
			entry.evicted = false
			entry.pixBytes = mdImageSourceBytes(img)
			if img != nil {
				l.clock++
				entry.used = l.clock
				// 仅真正占用位图像素内存的 *ui.Bitmap 计入 activeBitmaps，SVG 徽章不触发位图逐出。
				if entry.pixBytes > 0 {
					l.activeBitmaps++
					l.pixelBytes += entry.pixBytes
					l.evictLocked(src)
				}
			}
			l.mu.Unlock()
			if c != nil {
				c.Post(func() {
					rev.Update(func(n uint64) uint64 { return n + 1 })
					c.Root().Repaint()
				})
			}
		}()
	}
	out := *e
	l.mu.Unlock()
	rev.Get()
	return out
}

func (l *mdImages) load(src string) (ui.ImageSource, float32, float32, error) {
	img, w, h, _, _, _, err := l.loadMeta(src)
	return img, w, h, err
}

func (l *mdImages) loadMeta(src string) (ui.ImageSource, float32, float32, int64, string, string, error) {
	data, name, err := l.read(src)
	if err != nil {
		return nil, 0, 0, 0, "", "", err
	}
	maxPx := l.maxPixels
	if maxPx <= 0 {
		maxPx = mdMaxPixels
	}
	img, w, h, err := decodeMDImageLimit(data, name, maxPx)
	if err != nil {
		return nil, 0, 0, 0, "", "", err
	}
	fmtName := ""
	if _, isSVG := img.(*ui.SVG); isSVG {
		fmtName = "svg"
	} else if _, f, cerr := image.DecodeConfig(bytes.NewReader(data)); cerr == nil {
		fmtName = f
	}
	absPath := ""
	if l.readLocal == nil && !webURL(src) && !strings.HasPrefix(src, "data:") {
		if p := l.resolveLocalPath(src); p != "" {
			absPath = p
		}
	}
	return img, w, h, int64(len(data)), fmtName, absPath, nil
}

func (l *mdImages) resolveLocalPath(src string) string {
	p, err := url.PathUnescape(src)
	if err != nil {
		p = src
	}
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		if _, err := os.Stat(p); err == nil {
			return filepath.Clean(p)
		}
		if l.root != "" {
			cand := filepath.Join(l.root, strings.TrimLeft(p, "/"))
			if _, err := os.Stat(cand); err == nil {
				return filepath.Clean(cand)
			}
		}
		return ""
	}
	if l.dir != "" {
		cand := filepath.Join(l.dir, p)
		if _, err := os.Stat(cand); err == nil {
			return filepath.Clean(cand)
		}
	}
	if l.root != "" {
		cand := filepath.Join(l.root, p)
		if _, err := os.Stat(cand); err == nil {
			return filepath.Clean(cand)
		}
	}
	return ""
}

// read 取图片的内容，name 是判断格式用的文件名或 Content-Type。
func (l *mdImages) read(src string) ([]byte, string, error) {
	if l.readLocal != nil && isChatImageEncoded(src) {
		return l.readLocal(src)
	}
	switch {
	case strings.HasPrefix(src, "data:"):
		head, body, ok := strings.Cut(src[len("data:"):], ",")
		if !ok {
			return nil, "", errors.New("bad data url")
		}
		if strings.HasSuffix(head, ";base64") {
			b, err := base64.StdEncoding.DecodeString(body)
			return b, head, err
		}
		s, err := url.PathUnescape(body)
		return []byte(s), head, err
	case webURL(src):
		if l.request.app != nil && localImageURL(src) {
			return nil, "", targetFileError("files.httpResource")
		}
		// 排队时文档关了就不下了，让出位置；已经在下载的照常下完
		select {
		case mdFetching <- struct{}{}:
		case <-l.closed:
			return nil, "", errMDClosed
		}
		defer func() { <-mdFetching }()
		select {
		case <-l.closed:
			return nil, "", errMDClosed
		default:
		}
		client := mdHTTP
		if l.request.app != nil {
			client = mdTargetHTTP
		}
		resp, err := client.Get(src)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, "", fmt.Errorf("http %d", resp.StatusCode)
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, mdMaxDownload+1))
		if err == nil && len(b) > mdMaxDownload {
			err = errors.New("image too large")
		}
		return b, resp.Header.Get("Content-Type") + " " + resp.Request.URL.Path, err
	case strings.Contains(src, "://") && !strings.HasPrefix(src, "file://"):
		return nil, "", errors.New("unsupported image url")
	}
	if l.readLocal != nil {
		return l.readLocal(src)
	}
	p := strings.TrimPrefix(strings.TrimPrefix(src, "file://"), "file:")
	// GitHub 上常写 x.png?raw=true，本地文件不带这些
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if u, err := url.PathUnescape(p); err == nil {
		p = u
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	cands := []string{p}
	if !filepath.IsAbs(p) {
		cands = []string{filepath.Join(l.dir, filepath.FromSlash(p))}
	} else if l.root != "" {
		cands = append(cands, filepath.Join(l.root, filepath.FromSlash(p)))
	}
	var err error
	for _, path := range cands {
		var st os.FileInfo
		if st, err = os.Stat(path); err == nil {
			if st.Size() > mdMaxDownload {
				return nil, "", errors.New("image too large")
			}
			b, err := os.ReadFile(path)
			return b, path, err
		}
	}
	return nil, "", err
}

// decodeMDImage 解码图片：SVG 交给 mygo 画（它不画文字，带文字的 SVG 如徽章当解不开，显示说明文字），其余解成位图。
func decodeMDImage(data []byte, name string) (ui.ImageSource, float32, float32, error) {
	return decodeMDImageLimit(data, name, mdMaxPixels)
}

// decodeMDImageLimit 在解码前先做 PM-006 像素与单边上限校验，大图走面积平均缩图并延迟归还堆内存。
func decodeMDImageLimit(data []byte, name string, maxPixels int) (ui.ImageSource, float32, float32, error) {
	head := data[:min(len(data), 1024)]
	if strings.Contains(strings.ToLower(name), "svg") || bytes.Contains(head, []byte("<svg")) {
		if bytes.Contains(data, []byte("<text")) {
			return nil, 0, 0, errSVGText
		}
		s, err := ui.ParseSVG(data)
		if err != nil {
			return nil, 0, 0, err
		}
		w, h := s.Size()
		return s, w, h, nil
	}
	var bigSource bool
	if cfg, _, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		if cfg.Width <= 0 || cfg.Height <= 0 {
			return nil, 0, 0, errors.New("invalid image dimensions")
		}
		pixels := int64(cfg.Width) * int64(cfg.Height)
		if pixels > docImageMaxPixels || cfg.Width > docImageMaxSide || cfg.Height > docImageMaxSide {
			return nil, 0, 0, imageTooLarge{cfg.Width, cfg.Height}
		}
		bigSource = pixels > imageBigPixels
	}
	if maxPixels <= 0 {
		maxPixels = mdMaxPixels
	}
	pi, err := media.DecodeLargePreviewBytes(data, maxPixels, imageBigPixels)
	if err != nil {
		return nil, 0, 0, err
	}
	// ImageIO 回退格式（如 HEIC/带 tRNS 的 PNG）可能跳过 DecodeConfig，解码后补检真实原图尺寸。
	if !bigSource && int64(pi.Size.X)*int64(pi.Size.Y) > imageBigPixels {
		bigSource = true
	}
	if bigSource {
		time.AfterFunc(time.Second, debug.FreeOSMemory)
	}
	return ui.NewBitmap(pi.Img), float32(pi.Size.X), float32(pi.Size.Y), nil
}
