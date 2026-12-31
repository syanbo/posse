package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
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
	discThumbMaxBytes  = 50 << 20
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

// checkDiscSource 只读文件头：文件或原图像素超过上限就报 errImageTooLarge。解码要先把整张原图解出来，
// 缩略图和大图都先过这一关。
func checkDiscSource(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return err
	} else if st.Size() > discThumbMaxBytes {
		return errImageTooLarge
	}
	cfg, _, err := image.DecodeConfig(f)
	if err != nil {
		return err
	}
	if int64(cfg.Width)*int64(cfg.Height) > discThumbMaxSource {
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

// discViewer 是窗口级居中大图预览浮层（讨论、活跃对话与历史视图共用）：Esc 或点击外部关闭并立刻释放位图。
type discViewer struct {
	open    bool
	seq     uint64
	path    string // 非空时为讨论区本机文件，底部展示复制/另存/Finder/预览操作
	label   string
	loading bool
	err     string
	bm      *ui.Bitmap
	svg     *ui.SVG
	size    image.Point // 原图像素
	cancel  context.CancelFunc
}

// discViewerMaxPixels 是大图解码的像素上限：够铺满 2 倍屏上的大窗口，一张最多约 64 MB
const discViewerMaxPixels = 16 << 20

// closeDiscImage 取消在途大图加载并释放浮层位图引用，延迟归还堆内存。
func (a *app) closeDiscImage() {
	if a == nil {
		return
	}
	v := &a.discView
	if v.cancel != nil {
		v.cancel()
	}
	hadMedia := v.bm != nil || v.svg != nil
	a.discView = discViewer{seq: v.seq + 1}
	if hadMedia {
		time.AfterFunc(time.Second, debug.FreeOSMemory)
	}
}

// openDiscImage 打开讨论区本地大图，在后台按原图解码（超过上限才缩小）；解不开的用系统默认程序打开。
func (a *app) openDiscImage(abs string) {
	a.closeDiscImage()
	seq := a.discView.seq + 1
	a.discView = discViewer{open: true, seq: seq, path: abs}
	a.markDirty()
	go func() {
		pi, err := decodeDiscFull(abs)
		a.update(func() {
			v := &a.discView
			if v.seq != seq || v.path != abs || !v.open {
				return
			}
			if err != nil {
				a.closeDiscImage()
				mygo.Shell.OpenPath(abs)
				return
			}
			v.bm, v.size = ui.NewBitmap(pi.Img), pi.Size
		})
	}()
}

// openAsyncImage 用统一的大图预览浮层异步展示对话/历史视图的按需解码图片。
func (a *app) openAsyncImage(label string, r appRequest, load func(context.Context) (ui.ImageSource, image.Point, error)) {
	if a == nil || !r.current() {
		return
	}
	a.closeDiscImage()
	ctx, cancel := context.WithTimeout(a.windowContext(), 30*time.Second)
	seq := a.discView.seq + 1
	a.discView = discViewer{open: true, seq: seq, label: label, loading: true, cancel: cancel}
	a.markDirty()
	go func() {
		defer cancel()
		src, size, err := load(ctx)
		r.update(func() {
			v := &a.discView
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
				v.bm = img
			case *ui.SVG:
				v.svg = img
			default:
				v.err = L().ChatImageUnavailable()
				return
			}
			v.size = size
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

// discImageDialog 画居中大图浮层：原图按 2 倍屏点数显示，放不下等比缩到窗口内，关掉即释放位图。
func (a *app) discImageDialog() {
	c := ui.Current()
	v := &a.discView
	if !v.open {
		if v.bm != nil || v.svg != nil || v.path != "" || v.cancel != nil {
			a.closeDiscImage()
		}
		return
	}
	_, p := curPalette()
	m := L()
	abs := v.path
	label := cmp.Or(v.label, m.MarkdownImage())
	if abs != "" {
		label = filepath.Base(abs)
	}
	openSig := ptrSignal(&v.open, func() {
		if !v.open {
			a.closeDiscImage()
		}
		a.markDirty()
	})
	ui.Dialog(openSig, func(panel ui.Element) {
		panel.Style(s.Padding(12), s.Gap(8))
		ui.Dynamic(func() {
			winSz := c.Size().Get()
			maxW, maxH := max(winSz.Width-96, 160), max(winSz.Height-96-sz(28)-8-24, 120)
			w, h := float32(discThumbBox), float32(discThumbBox)*0.75
			if v.size.X > 0 && v.size.Y > 0 {
				w, h = float32(v.size.X)/2, float32(v.size.Y)/2
				if abs == "" && w < 120 && h < 120 {
					w, h = float32(v.size.X), float32(v.size.Y)
				}
			}
			if k := min(maxW/max(w, 1), maxH/max(h, 1)); k < 1 {
				w, h = w*k, h*k
			}
			if abs == "" {
				w, h = max(w, min(48, maxW)), max(h, min(48, maxH))
			}
			img := ui.Box().Key("disc-view").Style(s.Width(w), s.Height(h), s.Radius(rSmall), s.Background(p.fill), s.Align(s.Center), s.Justify(s.Center)).Label(label)
			img.Children(func() {
				switch {
				case v.bm != nil:
					ui.Image(v.bm).Fit(ui.Contain).Style(s.Width(w), s.Height(h), s.Radius(rSmall))
				case v.svg != nil:
					ui.Image(v.svg).Fit(ui.Contain).Style(s.Width(w), s.Height(h), s.Radius(rSmall))
				case v.loading:
					posseLoader(tileLarge(), s.Palette.Accent, reduceMotion(c))
				case v.err != "":
					mutedText(v.err, s.Padding(12, 16))
				}
			})
			if abs != "" {
				a.discImageMenu(img, abs)
			}
			ui.Row().Style(s.Gap(6), s.Align(s.Center), s.Width(max(w, 280))).Children(func() {
				mutedText(label, s.SingleLine(true), s.Shrink(1))
				if v.size.X > 0 && v.size.Y > 0 {
					smallText(fmt.Sprintf("%d × %d", v.size.X, v.size.Y), p.faint, s.FontFeatures("tnum"), s.NoShrink(true), s.Margin(0, 0, 0, 4))
				}
				ui.Spacer()
				if abs != "" {
					iconButton(iconCopy, m.ImagesCopyImage()).OnClick(func() { a.copyImage(m, imageItem{Item: media.Item{Path: abs}}) })
					iconButton(iconSave, m.ImagesSaveAs()).OnClick(func() { a.saveImageAs(m, abs) })
					iconButton(iconFolder, m.CommonRevealInFinder()).OnClick(func() { mygo.Shell.ShowItemInFolder(abs) })
					iconButton(iconOpen, m.ImagesOpenInPreview()).OnClick(func() { go exec.Command("open", "-a", "Preview", abs).Run() })
				} else {
					iconButtonSized(iconClose, m.CommonClose(), compactBox(), smallIcon()).Key("chat-image-lightbox-close").OnClick(func() {
						a.closeDiscImage()
						a.markDirty()
					})
				}
			})
		})
	})
}
