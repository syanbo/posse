package app

import (
	"bytes"
	"fmt"
	"image"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"posse/internal/errtext"
	"posse/internal/media"
	"posse/locales"
)

// imagesView 是右侧"图片"面板的状态：当前会话里 agent 生成的图片、视频和粘贴过的图片，怎么找见 media 包。
//
// 截图解码后一张十几 MB，所以只留缩到面板宽度的缩略图，悬停放大时才解码那一张。
type imagesView struct {
	term    string
	target  *targetImages
	scanner *media.Scanner
	pasted  []imageItem
	made    []imageItem // agent 生成的，新的在前，最多 maxMadeImages 张
	madeAll int         // agent 生成的一共几张
	found   bool        // 找到了会话文件；没找到时内嵌的图片列不出来，不能说没有图片
	// round 标记正在进行的这一轮扫描：面板关掉再打开后终端 ID 一样，靠它认出上一轮的结果
	round      *byte
	poll       panelPoll
	failed     map[string]bool // 解码失败的图片，不再重试
	tab        int             // 顶部的分段：0 是 agent 生成的，1 是粘贴的
	tabSet     bool            // 用户点过分段；没点过时按有没有图片自动选
	menuActive bool            // 菜单在独立浮层中，按下菜单不能被当作面板外点击
	menuOpen   int             // 当前处于打开态的右键菜单计数

	hover              string // 悬停的图片的 key
	big                *ui.Bitmap
	bigAnim            *animPlayer // 悬停的是动图：big 是它的位图
	bigInfo            imageInfo   // 原图像素、格式与文件大小，悬停预览底部显示
	bigKey             string
	bigBusy            bool
	previewAnimatedKey string // 已播过入场动画的悬停预览图 key，避免同图刷新重播淡入
}

type imageItem struct {
	media.Item
	thumb *ui.Bitmap
}

const (
	imagesRefresh     = 3 * time.Second
	thumbWidth        = 512  // 2 倍屏下正好是面板宽度
	bigWidth          = 1920 // 动图与视频悬停放大的解码宽度，避免多帧内存暴涨
	imagePreviewMetaW = 200  // 超窄长图与小图悬停时，底栏元信息的最小可读宽度
	thumbMaxH         = 240  // 缩略图最高显示多少
	// maxMadeImages 是面板里最多列几张 agent 生成的图片：用手机、浏览器的会话动辄几百张截图，缩略图都留着太占内存
	maxMadeImages = 40
	// thumbFlushEvery 是做缩略图时多久交给界面一批：一张约 20～50 ms，每张都重建界面太频繁
	thumbFlushEvery = 150 * time.Millisecond
)

func wrapItems(items []media.Item) []imageItem {
	out := make([]imageItem, len(items))
	for i, it := range items {
		out[i].Item = it
	}
	return out
}

// pollImages 在主线程调用：换了终端就重来，到点了在后台找图片、给新图片做缩略图。
func (a *app) pollImages(cur *terminalInfo) {
	if a.remoteHost() {
		a.pollTargetImages(cur)
		return
	}
	v := &a.images
	if v.term != cur.ID {
		*v = imagesView{term: cur.ID}
	}
	if !media.Supported(cur.Agent) || !v.poll.dueCallback(a.uiContext(), imagesRefresh, func() {
		if a.state.RightPanel == panelImages {
			a.markRightPanelDirty()
		}
	}) {
		return
	}
	var sid, transcript string
	if cur.AgentState != nil {
		sid, transcript = cur.AgentState.SessionID, cur.AgentState.TranscriptPath
	}
	id, scanner := cur.ID, v.scanner
	if !scanner.Same(cur.Agent, sid, transcript) {
		scanner = media.NewScanner(cur.Agent, sid, transcript)
	}
	have := map[string]*ui.Bitmap{}
	for _, it := range slices.Concat(v.pasted, v.made) {
		have[it.Key] = it.thumb
	}
	skip := maps.Clone(v.failed)
	// 标记必须占实际内存，零大小对象可能共用地址，无法隔离扫描轮次。
	round := new(byte)
	v.round = round
	go func() {
		p, m := scanner.Scan()
		all, found := len(m), scanner.Found()
		pasted, made := wrapItems(p), wrapItems(m[:min(len(m), maxMadeImages)])
		for _, items := range [][]imageItem{pasted, made} {
			for i := range items {
				items[i].thumb = have[items[i].Key]
			}
		}
		// 先交出列表，缩略图在后面分批补上：几十张截图全解完要一两秒，不能一直显示"正在读取"
		a.update(func() {
			v := &a.images
			if v.term != id || v.round != round {
				return
			}
			v.scanner, v.pasted, v.made, v.madeAll, v.found = scanner, pasted, made, all, found
			// 没点过分段时，生成的为空、粘贴的有就看粘贴的
			if !v.tabSet {
				v.tab = 0
				if len(made) == 0 && len(pasted) > 0 {
					v.tab = 1
				}
			}
			v.poll.at = time.Now()
		})
		// 按面板上的顺序做：当前分段的在前，最新的在最上面
		order := slices.Concat(made, pasted)
		if len(made) == 0 {
			order = slices.Concat(pasted, made)
		}
		thumbs := map[string]*image.RGBA{}
		var failed []string
		flush := func(last bool) {
			got, bad := thumbs, failed
			thumbs, failed = map[string]*image.RGBA{}, nil
			a.update(func() {
				v := &a.images
				if v.term != id || v.round != round {
					return
				}
				for _, items := range [][]imageItem{v.pasted, v.made} {
					for i := range items {
						if img := got[items[i].Key]; img != nil && items[i].thumb == nil {
							items[i].thumb = ui.NewBitmap(img)
						}
					}
				}
				for _, k := range bad {
					v.markFailed(k)
				}
				if last {
					v.poll.done()
				}
			})
		}
		started, sentFirst := time.Now(), false
		for _, it := range order {
			if it.thumb != nil || skip[it.Key] {
				continue
			}
			if img, err := media.Decode(it.Item, thumbWidth); err == nil {
				thumbs[it.Key] = img
			} else {
				failed = append(failed, it.Key)
			}
			// 最上面那张做好就先交，其余的攒一批再交
			if len(thumbs)+len(failed) == 1 && !sentFirst || time.Since(started) >= thumbFlushEvery {
				sentFirst = true
				flush(false)
				started = time.Now()
			}
		}
		flush(true)
	}()
}

func (v *imagesView) markFailed(key string) {
	if v.failed == nil {
		v.failed = map[string]bool{}
	}
	v.failed[key] = true
}

// loadBig 在后台解码悬停的那张图的放大版，只留这一张。
func (a *app) loadBig(it imageItem) {
	if a.remoteHost() {
		a.loadTargetBig(it)
		return
	}
	v := &a.images
	if v.bigKey == it.Key || v.bigBusy || v.failed[it.Key] {
		return
	}
	v.bigBusy = true
	id := v.term
	go func() {
		anim, img, info, err := decodeBig(it.Item)
		a.updateScoped(a.markHoverPreviewDirty, func() {
			v := &a.images
			if v.term != id {
				return
			}
			v.bigBusy = false
			if err != nil {
				v.markFailed(it.Key)
				return
			}
			v.big, v.bigAnim, v.bigInfo, v.bigKey = ui.NewBitmap(img), anim, info, it.Key
			if anim != nil {
				v.big = anim.bm
			}
		})
	}()
}

// imageBytesInfo 从原始图片字节读取像素尺寸、格式与文件大小。
func imageBytesInfo(data []byte) imageInfo {
	var info imageInfo
	if len(data) == 0 {
		return info
	}
	info.bytes = int64(len(data))
	if cfg, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil {
		info.w, info.h, info.format = cfg.Width, cfg.Height, format
	}
	return info
}

// decodeBig 解码悬停放大的那张图并返回原图元信息；动图给出播放器，img 是它的第一帧。
// 静图按 2 倍高清边长上限（hoverPreviewMaxPx）等比解码，保留 4000×4000 清晰度同时避免超长竖图撑爆内存；视频不展示缩略图伪装的原图属性。
func decodeBig(it media.Item) (*animPlayer, *image.RGBA, imageInfo, error) {
	if it.Video {
		img, err := media.Decode(it, bigWidth)
		return nil, img, imageInfo{}, err
	}
	var info imageInfo
	if it.Tool == nil && it.Path != "" {
		info = imageFileInfo(it.Path)
	}
	if b, err := media.ReadImage(it); err == nil {
		if info.w == 0 {
			info = imageBytesInfo(b)
		}
		if anim, _, err := newAnimPlayer(b, bigWidth); anim != nil && err == nil {
			return anim, anim.cur, info, nil
		}
		if pi, perr := media.FittedPreviewBytes(b, hoverPreviewMaxPx, hoverPreviewMaxPx); perr == nil {
			if info.w == 0 {
				info.w, info.h, info.format = pi.Size.X, pi.Size.Y, pi.Format
			}
			if info.bytes == 0 {
				info.bytes = int64(len(b))
			}
			return nil, pi.Img, info, nil
		}
	}
	img, err := media.Decode(it, bigWidth)
	if err != nil {
		return nil, nil, info, err
	}
	if info.w == 0 && img != nil {
		b := img.Bounds()
		info.w, info.h = b.Dx(), b.Dy()
	}
	return nil, img, info, nil
}

// hasParentSegment 报告路径里是否包含真正的 ".." 目录段（排除 "a..b.png" 这类普通文件名）。
func hasParentSegment(path string) bool {
	for _, seg := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == filepath.Separator }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// withImagePath 拿到原图或视频的路径后在主线程调用 f。工具返回的图片只在会话文件里，先写到临时目录：
// 读的那个文件之后可能被改掉，打开的是 agent 当时看到的样子。
func (a *app) withImagePath(it imageItem, f func(path string) error) {
	// 此回调的调用者都使用本机路径；目标媒体必须走目标读取或显式下载。
	if a.remoteHost() {
		return
	}
	if it.Tool == nil {
		path := it.Path
		// 路径含父目录段 ".." 时按文件系统解析；若原目标已删则报错终止，绝不回退词法 Clean 打开同名文件
		if hasParentSegment(path) {
			real, err := filepath.EvalSymlinks(path)
			if err != nil {
				a.err = errtext.Text(err)
				return
			}
			path = real
		}
		if err := f(path); err != nil {
			a.err = errtext.Text(err)
		}
		return
	}
	go func() {
		path, err := media.WriteToolImage(it.Item)
		a.update(func() {
			if err == nil {
				err = f(path)
			}
			if err != nil {
				a.err = errtext.Text(err)
			}
		})
	}()
}

// openPreview 用系统的预览打开 path，测试里换掉。
var openPreview = func(path string) error { return exec.Command("open", "-a", "Preview", path).Run() }

// openInPreview 用系统的预览打开图片。open 要等预览接手才退出（预览没开着时要先启动它），在后台等，不卡界面。
func (a *app) openInPreview(it imageItem) {
	a.withImagePath(it, func(path string) error {
		go func() {
			if err := openPreview(path); err != nil {
				a.update(func() { a.err = errtext.Text(err) })
			}
		}()
		return nil
	})
}

// copyImage 把图片放进剪贴板：同一项里既有 PNG 数据（贴进聊天、文档这类认图片的地方）又有文件
// （访达里粘贴得到文件，Posse 的终端里 ⌘V 贴的是路径，agent 当附件）。转 PNG 在后台做，大图要一会儿。
func (a *app) copyImage(m locales.Messages, it imageItem) {
	if a.remoteHost() {
		a.copyTargetImage(m, it)
		return
	}
	a.withImagePath(it, func(path string) error {
		go func() {
			b, err := media.PNGBytes(path)
			a.update(func() {
				if err != nil {
					a.err = m.ImagesCopyFailed(errtext.Text(err))
					return
				}
				files, err := transfer.FileData(path)
				if err != nil {
					a.err = m.ImagesCopyFailed(errtext.Text(err))
					return
				}
				reps := []transfer.Representation{transfer.Bytes(transfer.PNG, b)}
				for _, f := range []transfer.Format{transfer.FileList, transfer.URIList} {
					if fb, err := files.Read(f); err == nil {
						reps = append(reps, transfer.Bytes(f, fb))
					}
				}
				mygo.Clipboard.Write(transfer.New(transfer.NewItem(reps...)))
				a.notify(m.ImagesCopied(), "", nil)
			})
		}()
		return nil
	})
}

// openImage 是点卡片：本机图片与视频在文件标签里预览，找不到工作区的用默认应用打开。
func (a *app) openImage(it imageItem) {
	if a.remoteHost() {
		a.openTargetImage(it, false)
		return
	}
	a.withImagePath(it, func(path string) error {
		// 和终端里的链接一样，开在正看着的工作区里：放进图片所属的工作区（比如 worktree）就看不见了
		w := a.workspace(a.selected)
		if w == nil {
			return mygo.Shell.OpenPath(path)
		}
		// 文件标签盖住了终端，面板留着会挡住预览
		a.state.RightPanel = ""
		a.saveState()
		a.previewFile(w, path)
		return nil
	})
}

// imageMenu 是卡片的右键菜单。图片指定用系统的"预览"打开：默认应用可能被改成别的编辑器。
func (a *app) imageMenu(card ui.Element, it imageItem) {
	st := menuStateOf(card)
	contextMenu(card, func(m *popMenu) {
		if !it.Video && m.Item(L().ImagesCopyImage()).Icon(iconCopy).Chosen() {
			a.copyImage(L(), it)
		}
		if a.remoteHost() {
			if m.Item(L().FilesOpenCopy()).Chosen() {
				a.openTargetImage(it, true)
			}
			return
		}
		if m.Item(L().CommonRevealInFinder()).Icon(iconFolder).Chosen() {
			a.withImagePath(it, func(path string) error {
				mygo.Shell.ShowItemInFolder(path)
				return nil
			})
		}
		if it.Video {
			if m.Item(L().FilesOpenWithDefaultApp()).Chosen() {
				a.withImagePath(it, mygo.Shell.OpenPath)
			}
		} else if m.Item(L().ImagesOpenInPreview()).Chosen() {
			a.openInPreview(it)
		}
	})
	active := false
	setActive := func(v bool) {
		if v == active {
			return
		}
		active = v
		if v {
			a.images.menuOpen++
		} else if a.images.menuOpen > 0 {
			a.images.menuOpen--
		}
		a.images.menuActive = a.images.menuOpen > 0
	}
	setActive(st.open)
	ui.Watch(st.openGenSig.Get, func(gen, _ uint64) {
		setActive(gen != 0)
	})
	ui.OnCleanup(func() {
		setActive(false)
	})
}

// imagesPanel 是右侧的图片面板：顶部分段切换 agent 生成的和粘贴的（标上 #N）；悬停在左边放大，点击在文件标签里预览，右键在访达中显示或用系统预览打开。
func (a *app) imagesPanel(cur *terminalInfo) ui.Element {
	a.pollImages(cur)
	v := &a.images
	a.imagesDrawn = true
	return a.rightPanel(L().ImagesTitle(), func() {
		if media.Supported(cur.Agent) && !v.poll.at.IsZero() && (len(v.made) > 0 || len(v.pasted) > 0) {
			ui.Row().Style(s.Padding(0, 12, 12, 12), s.NoShrink(true)).Children(func() {
				// 和文件栏的分段一样撑满栏宽
				ui.Column().Style(s.Grow(1)).Children(func() {
					segmentedBadges(&v.tab, L().ImagesSource(), []int{v.madeAll, len(v.pasted)}, L().ImagesGeneratedTab(), L().ImagesPastedTab()).OnChange(func() {
						v.tabSet = true
						v.hover = ""
						a.markRightPanelDirty()
					})
				})
			})
		}
		ui.ScrollView().Key(fmt.Sprint("images-", v.tab)).TrackScroll(a.scrollSlot("images", fmt.Sprint(cur.ID, ":", v.tab))).Style(s.Grow(1)).Children(func() {
			ui.Column().Style(s.Padding(0, 12, 16, 12), s.Gap(12)).Children(func() {
				switch {
				case !media.Supported(cur.Agent):
					usageNote(L().ImagesUnsupported())
					return
				case v.target != nil && v.target.err != nil && len(v.made)+len(v.pasted) == 0:
					usageNote(errtext.Text(v.target.err))
					return
				case v.poll.at.IsZero():
					usageNote(L().CommonLoading())
					return
				case len(v.made) == 0 && len(v.pasted) == 0 && !v.found:
					usageNote(L().ImagesWaiting())
					return
				case len(v.made) == 0 && len(v.pasted) == 0:
					usageNote(L().ImagesNone())
					return
				}
				if v.tab == 0 {
					if len(v.made) == 0 {
						usageNote(L().ImagesNoneGenerated())
						return
					}
					a.imageGroup(v.made)
					if v.madeAll > len(v.made) {
						usageNote(L().ImagesRecentOnly(len(v.made)))
					}
					return
				}
				if len(v.pasted) == 0 {
					usageNote(L().ImagesNonePasted())
					return
				}
				a.imageGroup(v.pasted)
			})
		})
	})
}

// mediaLabel 是缩略图下的名字：没有名字的一类按界面语言写出叫法。
func mediaLabel(m locales.Messages, it media.Item) string {
	switch it.Tag {
	case media.TagGenerated:
		return m.ImagesGenerated()
	case media.TagCodeOutput:
		return m.ImagesCodeOutput()
	case media.TagPasted:
		return m.ImagesPasted()
	}
	return it.Label
}

// imageGroup 是图片面板当前分段的缩略图卡片，数目在分段上。
func (a *app) imageGroup(items []imageItem) {
	v := &a.images
	for _, it := range items {
		item := it
		label := L().ImagesImageLabel(mediaLabel(L(), item.Item))
		if item.Video {
			label = L().ImagesVideoLabel(mediaLabel(L(), item.Item))
		}
		card := ui.Column().Key(item.Key).Style(s.Gap(6), s.Padding(6), s.Radius(rCard)).Role(ui.RoleButton).Label(label)
		selectedBg(card, false)
		card.Children(func() {
			if item.thumb != nil {
				// 竖的截图按比例缩到限高，居中放，不让一张占满整栏
				w, h := item.thumb.Size()
				dw := float32(244)
				dh := dw * float32(h) / float32(max(w, 1))
				if dh > thumbMaxH {
					dw = dw * thumbMaxH / dh
					dh = thumbMaxH
				}
				ui.Row().Style(s.Justify(s.Center)).Children(func() {
					ui.Box().Children(func() {
						ui.Image(item.thumb).Style(s.Width(dw), s.Height(dh), s.Radius(rRow))
						if item.Video {
							playBadge()
						}
					})
				})
			} else {
				ui.Box().Style(s.Height(120), s.Radius(rRow), s.Background(s.Palette.Surface)).Children(func() {
					if item.Video {
						playBadge()
					}
				})
			}
			ui.Row().Style(s.Gap(8), s.Padding(0, 2), s.Align(s.Center)).Children(func() {
				mutedText(mediaLabel(L(), item.Item), s.FontFeatures("tnum"), s.SingleLine(true), s.Shrink(1)).Tooltip(item.Source())
				if !item.At.IsZero() {
					ui.Spacer()
					mutedText(commitTime(L(), item.At), s.FontFeatures("tnum"), s.NoShrink(true))
				}
			})
		})
		card.OnHover(func(in bool) {
			if in {
				if v.hover != item.Key {
					v.hover = item.Key
					a.loadBig(item)
					a.markHoverPreviewDirty()
				}
			} else if v.hover == item.Key {
				v.hover = ""
				a.markHoverPreviewDirty()
			}
		})
		card.OnClick(func() {
			a.openImage(item)
			a.markDirty()
		})
		// 滑入途中不能拖：卡片在不动的指针下面移动，mygo 会把这一下点击当成拖动（同 dragPath）
		if a.panelShown >= 1 && !a.remoteHost() {
			card.Drag(pathDrag{image: &item})
		}
		a.imageMenu(card, item)
	}
}

// playBadge 是盖在视频缩略图或视口正中的播放标记，深色圆底让它在亮暗画面上都看得见。
func playBadge() {
	ui.Box().Style(s.Position(s.Absolute), s.Top(0), s.Right(0), s.Bottom(0), s.Left(0), s.Align(s.Center), s.Justify(s.Center)).IgnoreInput(true).Children(func() {
		ui.Box().Style(s.Width(36), s.Height(36), s.Radius(full(36)), s.Align(s.Center), s.Justify(s.Center), s.Background(func() s.Color { _, p := curPalette(); return p.scrim })).Children(func() {
			styledIcon(iconPlay, sz(22), white)
		})
	})
}

func imagePreviewWidth(imgW, imgH, origW int, bodyW, bodyH, metaH float32) float32 {
	w := float32(max(imgW, 1))
	h := float32(max(imgH, 1))
	maxW := float32(hoverPreviewMaxDim)
	if bodyW > 0 {
		// 左边留 8，右边让开面板（8+panelWidth+8），卡片左右内边距各 8
		availW := bodyW - 8 - (8 + panelWidth + 8) - 16
		if availW < 80 {
			return 0
		}
		maxW = min(maxW, availW)
	}
	refW := float32(origW)
	if refW <= 0 {
		refW = w
	}
	refH := refW * h / w
	// 图片按 2 倍图（@2x）折算自然逻辑尺寸，不强行放大超过原图的一半，且宽高不超过 2000pt
	maxW = min(maxW, refW/2)
	maxH := min(refH/2, float32(hoverPreviewMaxDim))
	if bodyH > 0 {
		// 预览卡片最高不超过内容区高度的 80%（且上下各留至少 8pt），再扣掉卡片上下内边距 16 与底部尺寸行高度
		cardMaxH := min(bodyH-16, bodyH*hoverPreviewMaxHeightRatio)
		maxH = min(maxH, max(cardMaxH-16-metaH, 80))
	}
	dw, _ := fitSize(w, h, maxW, maxH)
	return dw
}

// imagePreview 是悬停时浮在图片面板左边的大图：充分利用左侧可用宽与高，并显示原图像素/格式/文件大小。
func (a *app) imagePreview(body ui.Element) {
	v := &a.images
	if v.hover == "" || v.big == nil || v.bigKey != v.hover {
		v.previewAnimatedKey = ""
		return
	}
	w, h := v.big.Size()
	metaH := float32(0)
	if v.bigInfo.w > 0 {
		metaH = hoverPreviewMeta
	}
	b := body.Bounds()
	dw := imagePreviewWidth(w, h, v.bigInfo.w, b.W, b.H, metaH)
	if dw <= 0 {
		v.previewAnimatedKey = ""
		return
	}
	dh := dw * float32(h) / float32(max(w, 1))
	cardW := dw
	if v.bigInfo.w > 0 {
		availW := float32(hoverPreviewMaxDim)
		if b.W > 0 {
			availW = max(b.W-8-(8+panelWidth+8)-16, dw)
		}
		// 超窄长图按高缩窄时，底栏保留足够宽度以完整展示分辨率/格式/大小
		cardW = max(dw, min(availW, imagePreviewMetaW))
	}
	box := ui.Box().Style(s.Position(s.Absolute), s.Top(8), s.Right(8+panelWidth+8), s.Padding(8)).IgnoreInput(true)
	if v.previewAnimatedKey == v.bigKey {
		floatingStatic(box)
	} else {
		v.previewAnimatedKey = v.bigKey
		floating(box)
	}
	box.Children(func() {
		anim := v.bigAnim
		ui.Column().Style(s.Gap(4), s.Width(cardW), s.Align(s.Center)).Children(func() {
			// 动图在外层的 Draw 里换帧，里面的图片画的就是这一帧
			ui.Box().Draw(func(p *ui.Painter, r ui.Rect) { animate(p, anim) }).Children(func() {
				ui.Image(v.big).Style(s.Width(dw), s.Height(dh), s.Radius(rSmall)) // 外框内边距 8：12 - 8
			})
			if v.bigInfo.w > 0 {
				mutedText(imageMetaText(v.bigInfo), s.SingleLine(true))
			}
		})
	})
}
