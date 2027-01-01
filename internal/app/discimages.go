package app

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"syscall"
	"time"

	"posse/internal/errtext"
	"posse/internal/media"
	"posse/locales"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// 消息里的图片等比放进 320×320 的框，不放大小图（Element 324、Rocket.Chat 360 一类的做法）
	discThumbBox = 320
	// 缩略图按 2 倍屏的框算像素上限
	discThumbPixels = 2 * discThumbBox * 2 * discThumbBox
	// 解码要先把整张原图解出来：原图超过这个像素数、文件超过这个大小就不解，显示成文件标签。
	// 一张 24M 像素的图解出来约 96 MB，同时最多解两张
	discThumbMaxSource = 24 << 20
	mediaMaxFileBytes  = 50 << 20
	discThumbMaxBytes  = mediaMaxFileBytes
	// 最多留几张解好的缩略图：看不见的先被挤掉，滚回来再解（尺寸留着，占位块和原来一样大）
	discThumbKeep = 24
	discThumbBusy = 2 // 同时在后台解几张
	// 看得见的范围上下各多算这么多：快要滚进来的先解
	discThumbMargin = 400
)

type discThumb struct {
	bm     *ui.Bitmap
	w, h   float32 // 显示尺寸（点），解过一次就记下，被挤掉后还在
	failed bool    // 解不开或太大：按文件标签显示，不再重试
	busy   bool
	used   int64
}

// discThumbs 是讨论里图片附件的缩略图，按文件的绝对路径记。
type discThumbs struct {
	m    map[string]*discThumb
	tick int64
	busy int
	ver  uint64 // 缩略图解码完成/失败或进入视口命中缓存时递增，供 discStructHash 感知变化
	// wanted 是这一帧已经要了几张（消息区每帧开头清零）：超过 discThumbKeep 的不再要，
	// 看得见的比缓存多时不会互相挤掉、一直重解
	wanted            int
	wantedResetQueued bool
}

func (v *discThumbs) failed(path string) bool {
	th := v.m[path]
	return th != nil && th.failed
}

// discThumb 返回 path 的缩略图和显示尺寸（没解过时为 0）；want 为真（看得见）且还没解时在后台解，解好后重画。
func (a *app) discThumb(path string, want bool) (*ui.Bitmap, float32, float32) {
	v := &a.discThumbs
	if v.m == nil {
		v.m = map[string]*discThumb{}
	}
	if want {
		if v.wanted >= discThumbKeep {
			want = false
		} else {
			v.wanted++
		}
	}
	th := v.m[path]
	if th != nil && want {
		v.tick++
		th.used = v.tick
	}
	if th != nil && (th.bm != nil || th.busy || th.failed) || !want || v.busy >= discThumbBusy {
		if th == nil {
			return nil, 0, 0
		}
		return th.bm, th.w, th.h
	}
	if th == nil {
		v.tick++
		th = &discThumb{used: v.tick}
		v.m[path] = th
	}
	th.busy = true
	v.busy++
	go func() {
		img, err := decodeDiscThumb(path)
		a.updateScoped(a.markDiscDirty, func() {
			v := &a.discThumbs
			v.busy--
			v.ver++
			v.wanted = 0
			th.busy = false
			if err != nil {
				th.failed = true
				return
			}
			th.set(img)
			v.evict()
		})
	}()
	return nil, th.w, th.h
}

// set 放进解好的图，记下显示尺寸：解出来的是 2 倍像素，原图比框小时按它一半的点数显示，不放大。
func (th *discThumb) set(img *image.RGBA) {
	th.bm = ui.NewBitmap(img)
	w, h := float32(img.Bounds().Dx())/2, float32(img.Bounds().Dy())/2
	if k := min(float32(discThumbBox)/max(w, 1), float32(discThumbBox)/max(h, 1)); k < 1 {
		w, h = w*k, h*k
	}
	th.w, th.h = max(w, 24), max(h, 24)
}

// decodeDiscThumb 先只读文件头看尺寸，原图太大就不解，再解码并缩到缩略图的像素上限。
func decodeDiscThumb(path string) (*image.RGBA, error) {
	if err := checkDiscSource(path); err != nil {
		return nil, err
	}
	pi, err := media.DecodePreview(path, discThumbPixels)
	if err != nil {
		return nil, err
	}
	return pi.Img, nil
}

// readBoundedMediaFile 非阻塞打开普通文件，先按 Stat 检查上限再以 io.LimitReader 读取，防止超大文件撑爆内存。
func readBoundedMediaFile(path string, maxBytes int64) ([]byte, int64, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, errors.New("not a regular file")
	}
	if st.Size() > maxBytes {
		return nil, st.Size(), errImageTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, st.Size(), err
	}
	if int64(len(b)) > maxBytes {
		return nil, int64(len(b)), errImageTooLarge
	}
	return b, st.Size(), nil
}

// readBoundedImageFile 在读入整文件前先校验文件大小、总像素与单边上限，且单次读盘完成避免重复读取。
func readBoundedImageFile(path string, maxBytes, maxPixels int64, maxSide int) ([]byte, imageInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, imageInfo{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, imageInfo{}, err
	}
	if !st.Mode().IsRegular() {
		return nil, imageInfo{}, errors.New("not a regular file")
	}
	if st.Size() > maxBytes {
		return nil, imageInfo{bytes: st.Size()}, errImageTooLarge
	}
	info := imageInfo{bytes: st.Size()}
	if cfg, format, cfgErr := image.DecodeConfig(f); cfgErr == nil {
		info.w, info.h, info.format = cfg.Width, cfg.Height, format
		if int64(cfg.Width)*int64(cfg.Height) > maxPixels || (maxSide > 0 && (cfg.Width > maxSide || cfg.Height > maxSide)) {
			return nil, info, imageTooLarge{cfg.Width, cfg.Height}
		}
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, info, err
	}
	b, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, info, err
	}
	if int64(len(b)) > maxBytes {
		return nil, info, errImageTooLarge
	}
	return b, info, nil
}

// checkDiscSource 只读文件头：文件或原图像素超过上限就报 errImageTooLarge。解码要先把整张原图解出来，
// 缩略图和大图都先过这一关。
func checkDiscSource(path string) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if st.Size() > discThumbMaxBytes {
		return errImageTooLarge
	}
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return err
	}
	if int64(cfg.Width)*int64(cfg.Height) > discThumbMaxSource || cfg.Width > docImageMaxSide || cfg.Height > docImageMaxSide {
		return errImageTooLarge
	}
	return nil
}

var errImageTooLarge = errors.New("image too large to preview")

// evict 挤掉最久没看见的缩略图，留下 discThumbKeep 张；尺寸留着，滚回来时占位块不跳。
func (v *discThumbs) evict() {
	for {
		n, oldest, key := 0, int64(0), ""
		for k, th := range v.m {
			if th.bm == nil {
				continue
			}
			n++
			if key == "" || th.used < oldest {
				oldest, key = th.used, k
			}
		}
		if n <= discThumbKeep {
			return
		}
		v.m[key].bm = nil
	}
}

// discImage 画一张图片附件：没解好时是同样大小的占位块，只解码看得见（含上下一段预取）的。
// 点了在窗口里看大图，右键见 discImageMenu。
func (a *app) discImage(key, abs string) {
	c := ui.Current()
	_, p := curPalette()
	bm, w, h := a.discThumb(abs, false)
	if w == 0 {
		w, h = float32(discThumbBox)*0.6, float32(discThumbBox)*0.45
	}
	box := ui.Box().Key(key).Style(s.Width(w), s.Height(h), s.Radius(rControl), s.Background(p.fill), s.NoShrink(true)).Role(ui.RoleButton).Label(filepath.Base(abs))
	box.Children(func() {
		if bm != nil {
			ui.Image(bm).Fit(ui.Contain).Style(s.Width(w), s.Height(h), s.Radius(rControl))
		}
		// 截图常是和消息底色一样的白底或黑底，用纯黑/纯白 10% 细边稳固边界
		imageOutline(rControl)
	})
	// 1.0 保留式下新建节点构建期 Bounds 恒为 0：改为在首帧布局完成（Size 信号）及滚入视口（DrawOver）时按需触发一次解码，
	// 彻底消除 30ms 定时 markDirty 死循环。
	checked := false
	retried := false
	var checkVisible func()
	checkVisible = func() {
		if bm != nil || checked {
			return
		}
		r, view := box.Bounds(), a.disc.view
		if r.W <= 0 {
			return
		}
		if view.H <= 0 {
			// 外层消息列表的 box.Size() 监听可能排在本节点之后，同帧补检一次即可拿到真实视口。
			if !retried && c != nil {
				retried = true
				c.Post(checkVisible)
			}
			return
		}
		if r.Y+r.H >= view.Y-discThumbMargin && r.Y <= view.Y+view.H+discThumbMargin {
			if c != nil && !a.discThumbs.wantedResetQueued {
				a.discThumbs.wantedResetQueued = true
				c.Post(func() {
					a.discThumbs.wanted = 0
					a.discThumbs.wantedResetQueued = false
				})
			}
			nextBM, nextW, nextH := a.discThumb(abs, true)
			// 仅在已命中缓存/失败或成功占用解码槽位入队后才置 checked=true；
			// 因并发上限 discThumbBusy 或单帧配额暂未入队时保持 checked=false，待槽位释放后接力解码。
			if th := a.discThumbs.m[abs]; th != nil && (th.bm != nil || th.busy || th.failed) {
				checked = true
			}
			if nextBM != nil && (nextBM != bm || nextW != w || nextH != h) {
				a.discThumbs.ver++
				a.markDiscDirty()
			}
		}
	}
	sizeSig := box.Size()
	ui.Watch(sizeSig.Get, func(sz ui.Size, _ ui.Size) {
		if sz.Width > 0 {
			checkVisible()
		}
	})
	lastThumbVer := a.discThumbs.ver
	ui.Watch(a.sigs.discSig().Get, func(_, _ uint64) {
		if bm != nil || checked {
			return
		}
		curVer := a.discThumbs.ver
		if curVer == lastThumbVer {
			return
		}
		lastThumbVer = curVer
		checkVisible()
	})
	box.DrawOver(func(_ *ui.Painter, r ui.Rect) {
		if bm != nil || checked || r.W <= 0 {
			return
		}
		view := a.disc.view
		if view.H > 0 && r.Y+r.H >= view.Y-discThumbMargin && r.Y <= view.Y+view.H+discThumbMargin && c != nil {
			c.Post(checkVisible)
		}
	})
	box.OnClick(func() { a.openDiscImage(abs); a.markDirty() })
	a.discImageMenu(box, abs)
}

// discImageMenu 是讨论里图片的右键菜单（缩略图和大图共用）：复制图片、存储为、在访达中显示、用预览打开、复制路径。
func (a *app) discImageMenu(el ui.Element, abs string) {
	m := L()
	contextMenu(el, func(pm *popMenu) {
		if pm.Item(m.ImagesCopyImage()).Icon(iconCopy).Chosen() {
			a.copyImage(m, imageItem{Item: media.Item{Path: abs}})
		}
		if pm.Item(m.ImagesSaveAs()).Icon(iconSave).Chosen() {
			a.saveImageAs(m, abs)
		}
		menuRevealItem(pm, abs)
		if pm.Item(m.ImagesOpenInPreview()).Chosen() {
			go exec.Command("open", "-a", "Preview", abs).Run()
		}
		menuCopyItem(pm, m.CommonCopyPath(), abs)
	})
}

// saveImageAs 让用户选位置，把附件复制一份过去；默认放在下载目录、用附件原来的名字。
func (a *app) saveImageAs(m locales.Messages, abs string) {
	name := filepath.Base(abs)
	def := name
	if home, err := os.UserHomeDir(); err == nil {
		def = filepath.Join(home, "Downloads", name)
	}
	d := a.disc.d
	a.inDialog(func() []string {
		dst, err := saveDialog(mygo.SaveDialogOptions{Parent: a.win, Title: m.ImagesSaveAs(), DefaultPath: def, CreateDirectories: true})
		if err != nil || dst == "" {
			return nil
		}
		return []string{dst}
	}, func(got []string) {
		// 对话框开着时讨论被切走、删掉（附件跟着删）：不再存
		if len(got) == 0 || got[0] == abs || a.disc.d != d {
			return
		}
		if _, err := os.Stat(abs); err != nil {
			return
		}
		go func() {
			err := copyFileTo(abs, got[0])
			a.update(func() {
				if err != nil {
					a.err = errtext.Text(err)
				}
			})
		}()
	})
}

// copyFileTo 先写到同目录的临时文件再改名：中途失败不留下半截的文件，也不毁掉被覆盖的那个。
func copyFileTo(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".posse-save-*")
	if err != nil {
		return err
	}
	_, err = io.Copy(tmp, in)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o644)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), dst)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// discViewer 是窗口级近全屏媒体浮层（图片 / 动图 / SVG / 视频，讨论、活跃对话与历史视图共用）：
// 挂在 Domain 1 顶层稳定保留区，仅通过独立 openSig/revSig 刷新，打开与关闭零闪烁，关掉即释放位图与视频会话。
type discViewer struct {
	open       bool
	seq        uint64
	ownerKey   string // 打开该浮层的归属视图标识（如 "term:<id>"），用于分屏切换时避免误关其他分屏正在看的灯箱
	path       string // 非空时为本机文件，底部展示复制/另存/Finder/预览或新标签打开
	label      string
	loading    bool
	err        string
	bm         *ui.Bitmap
	svg        *ui.SVG
	anim       *animPlayer
	video      *videoPlayer
	videoBytes int64
	size       image.Point // 原图像素
	info       imageInfo
	mediaDoc   *fileDoc
	videoDoc   *fileDoc
	openTab    func()
	cancel     context.CancelFunc

	openSig *ui.Signal[bool]
	revSig  *ui.Signal[uint64]
}

// discViewerMaxPixels 是大图解码的像素上限：够铺满 2 倍屏上的大窗口，一张最多约 64 MB
const discViewerMaxPixels = 16 << 20

func (v *discViewer) ensureSigs() (*ui.Signal[bool], *ui.Signal[uint64]) {
	if v.openSig == nil {
		v.openSig = ui.NewSignal(v.open)
	}
	if v.revSig == nil {
		v.revSig = ui.NewSignal(uint64(0))
	}
	return v.openSig, v.revSig
}

func (v *discViewer) bump() {
	if v.revSig != nil {
		v.revSig.Update(func(n uint64) uint64 { return n + 1 })
	}
}

func (v *discViewer) syncMediaDoc() *fileDoc {
	if v.bm == nil && v.svg == nil {
		v.mediaDoc = nil
		return nil
	}
	info := v.info
	if info.w <= 0 && v.size.X > 0 {
		info.w = v.size.X
	}
	if info.h <= 0 && v.size.Y > 0 {
		info.h = v.size.Y
	}
	if v.mediaDoc != nil && v.mediaDoc.img == v.bm && v.mediaDoc.svgPic == v.svg && v.mediaDoc.anim == v.anim {
		v.mediaDoc.imgInfo = info
		return v.mediaDoc
	}
	fd := &fileDocument{
		path:    cmp.Or(v.path, v.label),
		kind:    docImage,
		img:     v.bm,
		anim:    v.anim,
		imgInfo: info,
	}
	isSVGDoc := false
	if v.svg != nil {
		fd.kind = docText
		fd.svgPic = v.svg
		fd.svgParsed = true
		isSVGDoc = true
		if !isSVG(fd.path) {
			fd.path = fd.path + ".svg"
		}
	}
	v.mediaDoc = &fileDoc{fileDocument: fd, preview: isSVGDoc}
	return v.mediaDoc
}

// closeDiscImage 取消在途加载并释放浮层位图与视频会话，仅推进浮层自身信号不触发整窗重建。
func (a *app) closeDiscImage() {
	if a == nil {
		return
	}
	v := &a.discView
	if v.cancel != nil {
		v.cancel()
	}
	if v.video != nil {
		v.video.close()
	}
	hadMedia := v.bm != nil || v.svg != nil || v.video != nil
	openSig, revSig := v.openSig, v.revSig
	*v = discViewer{seq: v.seq + 1, openSig: openSig, revSig: revSig}
	if openSig != nil && openSig.Peek() {
		openSig.Set(false)
	}
	if revSig != nil {
		revSig.Update(func(n uint64) uint64 { return n + 1 })
	}
	if hadMedia {
		time.AfterFunc(time.Second, debug.FreeOSMemory)
	}
}

// closeDiscImageOwnedBy 仅在当前打开的灯箱归属指定视图（如某个对话卡片）时关闭，避免分屏切换误关另一分屏灯箱。
func (a *app) closeDiscImageOwnedBy(ownerKey string) {
	if a == nil || ownerKey == "" || !a.discView.open || a.discView.ownerKey != ownerKey {
		return
	}
	a.closeDiscImage()
}

// openDiscImage 打开讨论区本地大图，在后台按原图解码（超过上限才缩小）；解不开的用系统默认程序打开。
func (a *app) openDiscImage(abs string) {
	a.openLocalMediaLightbox(abs, nil)
}

// openLocalMediaLightbox 用近全屏浮层打开本机图片、动图、SVG 或视频，不新开 Tab、不触发整窗闪烁。
func (a *app) openLocalMediaLightbox(abs string, openTab func()) {
	if a == nil || abs == "" {
		return
	}
	a.closeDiscImage()
	v := &a.discView
	openSig, revSig := v.ensureSigs()
	_, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	seq := v.seq + 1
	*v = discViewer{
		open:    true,
		seq:     seq,
		path:    abs,
		label:   filepath.Base(abs),
		loading: true,
		openTab: openTab,
		cancel:  cancel,
		openSig: openSig,
		revSig:  revSig,
	}
	openSig.Set(true)
	v.bump()

	if isVideoPath(abs) {
		go func() {
			defer cancel()
			st, err := os.Stat(abs)
			if err != nil {
				a.updateScoped(v.bump, func() {
					if v.seq != seq || !v.open {
						return
					}
					v.loading, v.cancel, v.err = false, nil, errtext.Text(err)
				})
				return
			}
			info, first, err := media.ProbeVideo(abs, videoMaxPixels)
			a.updateScoped(v.bump, func() {
				if v.seq != seq || !v.open {
					return
				}
				v.loading, v.cancel = false, nil
				if err != nil {
					if errors.Is(err, media.ErrUnsupportedVideo) {
						v.err = L().FilesVideoUnsupported()
					} else {
						v.err = errtext.Text(err)
					}
					return
				}
				vp := newVideoPlayer(info, first, abs, "")
				v.video = vp
				v.videoBytes = st.Size()
				v.size = info.Size
				v.videoDoc = &fileDoc{fileDocument: &fileDocument{
					path:  abs,
					kind:  docVideo,
					video: vp,
					img:   vp.bm,
				}, focus: true}
			})
		}()
		return
	}

	if isSVG(abs) {
		go func() {
			defer cancel()
			raw, _, err := readBoundedMediaFile(abs, mediaMaxFileBytes)
			if err != nil {
				a.updateScoped(v.bump, func() {
					if v.seq != seq || !v.open {
						return
					}
					v.loading, v.cancel, v.err = false, nil, errtext.Text(err)
				})
				return
			}
			svgDoc, err := ui.ParseSVG(raw)
			a.updateScoped(v.bump, func() {
				if v.seq != seq || !v.open {
					return
				}
				v.loading, v.cancel = false, nil
				if err != nil {
					v.err = errtext.Text(err)
					return
				}
				sw, sh := svgDoc.Size()
				v.svg = svgDoc
				v.size = image.Pt(int(math.Round(float64(sw))), int(math.Round(float64(sh))))
				v.info = imageInfo{w: v.size.X, h: v.size.Y, format: "svg", bytes: int64(len(raw)), alpha: true}
			})
		}()
		return
	}

	go func() {
		defer cancel()
		b, info, err := readBoundedImageFile(abs, mediaMaxFileBytes, discThumbMaxSource, docImageMaxSide)
		if err == nil {
			if anim, _, aerr := newAnimPlayer(b, 1600); anim != nil && aerr == nil {
				if info.w == 0 || info.h == 0 {
					info.w, info.h = anim.cur.Bounds().Dx(), anim.cur.Bounds().Dy()
				}
				info.alpha = !anim.cur.Opaque()
				a.updateScoped(v.bump, func() {
					if v.seq != seq || v.path != abs || !v.open {
						return
					}
					v.loading, v.cancel = false, nil
					v.anim, v.bm, v.size, v.info = anim, anim.bm, image.Pt(info.w, info.h), info
				})
				return
			}
		}
		var pi media.PreviewImage
		if err == nil {
			pi, err = media.DecodeLargePreviewBytes(b, discViewerMaxPixels, imageBigPixels)
			if err == nil && pi.Size.X*pi.Size.Y > imageBigPixels {
				debug.FreeOSMemory()
			}
		}
		a.updateScoped(v.bump, func() {
			if v.seq != seq || v.path != abs || !v.open {
				return
			}
			v.loading, v.cancel = false, nil
			if err != nil {
				if openTab == nil {
					a.closeDiscImage()
					mygo.Shell.OpenPath(abs)
					return
				}
				v.err = errtext.Text(err)
				return
			}
			if info.w == 0 {
				info.w = pi.Size.X
			}
			if info.h == 0 {
				info.h = pi.Size.Y
			}
			if info.format == "" {
				info.format = pi.Format
			}
			info.alpha = !pi.Img.Opaque()
			bm := ui.NewBitmap(pi.Img)
			bm.Pixelated()
			v.bm, v.size, v.info = bm, pi.Size, info
		})
	}()
}

// openInlineImageLightbox 直接用已解码的 Markdown 内嵌图源唤起近全屏缩放浮层。
func (a *app) openInlineImageLightbox(src ui.ImageSource, label string, info imageInfo, absPath string, openTab func()) {
	if a == nil || src == nil {
		return
	}
	if absPath != "" && (isImagePath(absPath) || isSVG(absPath)) {
		a.openLocalMediaLightbox(absPath, openTab)
		return
	}
	a.closeDiscImage()
	v := &a.discView
	openSig, revSig := v.ensureSigs()
	seq := v.seq + 1
	next := discViewer{
		open:    true,
		seq:     seq,
		label:   label,
		size:    image.Pt(info.w, info.h),
		info:    info,
		openTab: openTab,
		openSig: openSig,
		revSig:  revSig,
	}
	switch img := src.(type) {
	case *ui.Bitmap:
		next.bm = img
	case *ui.SVG:
		next.svg = img
		next.info.alpha = true
	default:
		return
	}
	*v = next
	openSig.Set(true)
	v.bump()
}

// openAsyncImage 用统一的大图预览浮层异步展示对话/历史视图的按需解码图片。
func (a *app) openAsyncImage(label string, r appRequest, load func(context.Context) (ui.ImageSource, image.Point, error)) {
	a.openAsyncImageMeta(label, r, func(ctx context.Context) (ui.ImageSource, imageInfo, error) {
		src, sz, err := load(ctx)
		return src, imageInfo{w: sz.X, h: sz.Y}, err
	})
}

func (a *app) openAsyncImageMeta(label string, r appRequest, load func(context.Context) (ui.ImageSource, imageInfo, error)) {
	if a == nil || !r.current() {
		return
	}
	a.closeDiscImage()
	v := &a.discView
	openSig, revSig := v.ensureSigs()
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	seq := v.seq + 1
	*v = discViewer{
		open:    true,
		seq:     seq,
		label:   label,
		loading: true,
		cancel:  cancel,
		openSig: openSig,
		revSig:  revSig,
	}
	openSig.Set(true)
	v.bump()
	go func() {
		defer cancel()
		src, info, err := load(ctx)
		r.updateScoped(v.bump, func() {
			if !v.open || v.seq != seq {
				return
			}
			v.loading, v.cancel = false, nil
			if err != nil {
				if errors.Is(err, errChatImageUnsupported) {
					v.err = L().ChatImageRemoteUpgrade()
				} else {
					v.err = errtext.Text(err)
				}
				return
			}
			switch img := src.(type) {
			case *ui.Bitmap:
				img.Pixelated()
				v.bm = img
			case *ui.SVG:
				v.svg = img
				info.alpha = true
			default:
				v.err = L().ChatImageUnavailable()
				return
			}
			v.size = image.Pt(info.w, info.h)
			v.info = info
		})
	}()
}

// decodeDiscFull 解大图：缩略图还没解完时也能点开，所以这里同样先查原图大小。
func decodeDiscFull(path string) (media.PreviewImage, error) {
	if err := checkDiscSource(path); err != nil {
		return media.PreviewImage{}, err
	}
	return media.DecodePreview(path, discViewerMaxPixels)
}

func imageBytesMeta(data []byte, name string, w, h int) imageInfo {
	info := imageInfo{w: w, h: h, bytes: int64(len(data))}
	if cfg, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		if info.w <= 0 {
			info.w = cfg.Width
		}
		if info.h <= 0 {
			info.h = cfg.Height
		}
		info.format = format
	} else if isSVG(name) {
		info.format = "svg"
		info.alpha = true
	}
	return info
}

// discImageDialog 渲染窗口级近全屏媒体浮层（92% × 90%，非独立 Tab）：
// 支持图片/动图/SVG 缩放平移与原图元信息，以及原生视频播放；由独立 openSig/revSig 驱动，杜绝整窗闪烁。
func (a *app) discImageDialog() {
	c := ui.Current()
	v := &a.discView
	openSig, revSig := v.ensureSigs()
	// 若外部测试或调用方在窗口挂载后直接改写 a.discView.open，经 Watch 的 apply 回调同步回 openSig（不违反 mygo vet 禁止视图体写信号约束）。
	ui.Watch(a.sigs.track, func(_, _ uint64) {
		if v.openSig == nil {
			v.openSig = openSig
		}
		if v.revSig == nil {
			v.revSig = revSig
		}
		if openSig.Peek() != v.open {
			openSig.Set(v.open)
		}
	})
	ui.Watch(openSig.Get, func(open, prev bool) {
		if prev && !open && v.open {
			a.closeDiscImage()
		}
	})

	chatMediaOverlayShell(chatMediaOverlayShellConfig{
		OpenSig:     openSig,
		BackdropKey: "disc-media-backdrop",
		PanelKey:    "disc-media-panel",
		Body: func() {
			type mediaKey struct {
				rev    uint64
				theme  *ui.Theme
				locale string
				winW   int
				winH   int
			}
			ui.DynamicOn(func() mediaKey {
				winSz := c.Size().Get()
				return mediaKey{
					rev:    revSig.Get(),
					theme:  currentTheme(c),
					locale: clockLocale(c.Locale(), c.Region().Get().HourCycle),
					winW:   int(math.Round(float64(winSz.Width))),
					winH:   int(math.Round(float64(winSz.Height))),
				}
			}, func(k mediaKey) {
				if !v.open {
					return
				}
				t, p := k.theme, colors(k.theme)
				m := locales.In(k.locale)
				abs := v.path
				label := cmp.Or(v.label, m.MarkdownImage())
				if abs != "" {
					label = filepath.Base(abs)
				}

				doc := v.syncMediaDoc()
				isVideo := v.video != nil && v.videoDoc != nil

				var zoomCtrl *chatMediaZoomControls
				if doc != nil {
					pct := 100
					if z := doc.curZoom(); z > 0 {
						pct = max(int(math.Round(float64(z*100))), 1)
					}
					zoomCtrl = &chatMediaZoomControls{
						Percent:      pct,
						ZoomOutKey:   "disc-zoom-out",
						ZoomInKey:    "disc-zoom-in",
						ZoomResetKey: "disc-zoom-reset",
						OnZoomOut:    func() { doc.zoomStep(false); v.bump() },
						OnZoomIn:     func() { doc.zoomStep(true); v.bump() },
						OnZoomReset:  func() { doc.setZoom(0, 0, 0); v.bump() },
					}
				}

				var topExtra func()
				if v.openTab != nil {
					openTabFn := v.openTab
					topExtra = func() {
						pressable(iconButtonSized(iconOpen, m.ChatLightboxOpenInTab(), compactBox(), smallIcon())).Key("disc-open-tab").OnClick(func() {
							a.closeDiscImage()
							openTabFn()
						})
						ui.Box().Style(s.Width(hairline), s.Height(14), s.Margin(0, 4), s.Background(p.line))
					}
				}

				bottomOff := float32(12)
				if isVideo {
					bottomOff = sz(36) + 12
				}
				meta := ""
				if isVideo {
					meta = videoMetaText(v.video.info, abs, v.videoBytes)
				} else if doc != nil && (doc.imgInfo.w > 0 && doc.imgInfo.h > 0) {
					meta = imageMetaText(doc.imgInfo)
				} else if v.size.X > 0 && v.size.Y > 0 {
					meta = fmt.Sprintf("%d × %d", v.size.X, v.size.Y)
				}

				chatMediaOverlayChrome(chatMediaOverlayChromeConfig{
					StageKey:           "disc-view",
					StageLabel:         label,
					CloseKey:           "chat-image-lightbox-close",
					WinW:               k.winW,
					WinH:               k.winH,
					Theme:              k.theme,
					Msg:                &m,
					Zoom:               zoomCtrl,
					BindKeyAction:      a.bindScopedShortcut,
					TopRightExtra:      topExtra,
					OnClose:            func() { a.closeDiscImage() },
					FooterBottomOffset: bottomOff,
					OnStage: func(stage ui.Element) {
						if abs != "" && !isVideo {
							a.discImageMenu(stage, abs)
						}
					},
					Canvas: func(_, _ float32) {
						switch {
						case isVideo:
							ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
								a.videoDocViewWith(v.videoDoc, v.bump)
							})
						case doc != nil && v.svg != nil:
							cur := t.Text
							curNRGBA := color.NRGBA{R: cur.R, G: cur.G, B: cur.B, A: cur.A}
							svgDoc := v.svg
							a.mediaCanvasViewWith(doc, "disc-svg-canvas", true, v.bump, func(pt *ui.Painter, dst ui.Rect, dark bool) {
								if bm := doc.iv.svgBitmap(svgDoc, dst.W, dst.H, pt.Scale(), dark, curNRGBA); bm != nil {
									pt.ImageRegion(bm, ui.Rect{}, dst, ui.ImageOptions{})
								}
							})
						case doc != nil && v.bm != nil:
							a.mediaCanvasViewWith(doc, "disc-img-canvas", doc.imgInfo.alpha, v.bump, func(pt *ui.Painter, dst ui.Rect, _ bool) {
								animate(pt, doc.anim)
								pt.ImageRegion(doc.img, ui.Rect{}, dst, ui.ImageOptions{})
							})
						case v.loading:
							ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
								posseLoader(tileLarge(), s.Palette.Accent, reduceMotion(c))
							})
						case v.err != "":
							ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Padding(24)).Children(func() {
								mutedText(v.err, s.Padding(12, 16))
							})
						}
					},
					FooterPill: func() {
						mutedText(label, s.SingleLine(true), s.Shrink(1), s.MinWidth(0))
						if meta != "" {
							smallText(meta, p.faint, s.FontFeatures("tnum"), s.SingleLine(true), s.NoShrink(true))
						}
						if abs != "" && !isVideo {
							ui.Box().Style(s.Width(hairline), s.Height(14), s.Background(p.line))
							pressable(iconButtonSized(iconCopy, m.ImagesCopyImage(), compactBox(), smallIcon())).OnClick(func() {
								a.copyImage(m, imageItem{Item: media.Item{Path: abs}})
							})
							pressable(iconButtonSized(iconSave, m.ImagesSaveAs(), compactBox(), smallIcon())).OnClick(func() {
								a.saveImageAs(m, abs)
							})
							pressable(iconButtonSized(iconFolder, m.CommonRevealInFinder(), compactBox(), smallIcon())).OnClick(func() {
								mygo.Shell.ShowItemInFolder(abs)
							})
							pressable(iconButtonSized(iconOpen, m.ImagesOpenInPreview(), compactBox(), smallIcon())).OnClick(func() {
								go exec.Command("open", "-a", "Preview", abs).Run()
							})
						}
					},
				})
			})
		},
	})
}
