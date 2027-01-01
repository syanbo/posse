package app

import (
	"cmp"
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/history"
)

const (
	// 对话气泡内缩略图像素上限：1200×1200，严守 PM-006 内存红线。
	chatMDMaxPixels            = 1200 * 1200
	chatImagePreviewMaxPx      = 1200
	chatImageLightboxMaxPx     = 2560
	chatImageLightboxMaxPixels = 2560 * 2560

	chatSingleSkeletonW float32 = 240
	chatSingleSkeletonH float32 = 160
	chatSingleMaxW      float32 = 360
	chatSingleMaxH      float32 = 260
	chatGridTileSize    float32 = 112
)

var (
	errChatImageUnsupported = errors.New("remote daemon does not support session.chat.image")
	errChatImageSending     = errors.New("chat image uploading")
)

const (
	chatImgPrefixRef     = "ref:"
	chatImgPrefixERef    = "eref:"
	chatImgPrefixEmbed   = "embed:"
	chatImgPrefixSending = "sending-img:"
	chatImgFieldSep      = "\x1f"
)

// chatImageSpec 是结构化 image-ref 块在列表行快照中的解码视图。
type chatImageSpec struct {
	Ref                string
	Fallback           string
	Embedded           bool
	SendingPlaceholder bool
}

func isChatImageEncoded(raw string) bool {
	return strings.HasPrefix(raw, chatImgPrefixRef) ||
		strings.HasPrefix(raw, chatImgPrefixERef) ||
		strings.HasPrefix(raw, chatImgPrefixEmbed) ||
		strings.HasPrefix(raw, chatImgPrefixSending)
}

// encodeChatImageBlock 将 history.ChatBlock 编码为可值比较的紧凑字符串，保留签名句柄、内嵌标记与回退路径。
func encodeChatImageBlock(b history.ChatBlock) string {
	ref := strings.TrimSpace(b.ImageRef)
	fb := cmp.Or(strings.TrimSpace(b.Path), strings.TrimSpace(b.URL))
	if ref != "" {
		pfx := chatImgPrefixRef
		if b.Embedded != nil {
			pfx = chatImgPrefixERef
		}
		if fb != "" {
			return pfx + ref + chatImgFieldSep + fb
		}
		return pfx + ref
	}
	if b.Embedded != nil {
		return chatImgPrefixEmbed + chatImgFieldSep + fb
	}
	return fb
}

func decodeChatImageItem(raw string) chatImageSpec {
	switch {
	case strings.HasPrefix(raw, chatImgPrefixSending):
		return chatImageSpec{SendingPlaceholder: true}
	case strings.HasPrefix(raw, chatImgPrefixERef):
		ref, fb, _ := strings.Cut(raw[len(chatImgPrefixERef):], chatImgFieldSep)
		return chatImageSpec{Ref: ref, Fallback: fb, Embedded: true}
	case strings.HasPrefix(raw, chatImgPrefixRef):
		ref, fb, _ := strings.Cut(raw[len(chatImgPrefixRef):], chatImgFieldSep)
		return chatImageSpec{Ref: ref, Fallback: fb}
	case strings.HasPrefix(raw, chatImgPrefixEmbed):
		_, fb, _ := strings.Cut(raw[len(chatImgPrefixEmbed):], chatImgFieldSep)
		return chatImageSpec{Fallback: fb, Embedded: true}
	default:
		return chatImageSpec{Fallback: raw}
	}
}

func chatImageLabel(spec chatImageSpec) string {
	if spec.Fallback != "" {
		if base := filepath.Base(spec.Fallback); base != "" && base != "." && base != "/" {
			return base
		}
	}
	return L().MarkdownImage()
}

// stripChatPastePaths 剥离 Posse 注入到终端的独立 posse-paste-* 临时路径（兼容反斜杠转义空格与引号），保留其余行原样缩进。
func stripChatPastePaths(text string) string {
	if !strings.Contains(text, "posse-paste-") {
		return strings.TrimSpace(text)
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if !strings.Contains(line, "posse-paste-") {
			out = append(out, line)
			continue
		}
		var kept []string
		for i := 0; i < len(line); {
			for i < len(line) && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r') {
				i++
			}
			if i >= len(line) {
				break
			}
			start := i
			var quote byte
			var unesc strings.Builder
			for i < len(line) {
				ch := line[i]
				if quote != 0 {
					if ch == '\\' && quote == '"' && i+1 < len(line) {
						i++
						unesc.WriteByte(line[i])
					} else if ch == quote {
						quote = 0
					} else {
						unesc.WriteByte(ch)
					}
					i++
					continue
				}
				if ch == ' ' || ch == '\t' || ch == '\r' {
					break
				}
				if ch == '\'' || ch == '"' {
					quote = ch
					i++
					continue
				}
				if ch == '\\' && i+1 < len(line) {
					i++
					unesc.WriteByte(line[i])
					i++
					continue
				}
				unesc.WriteByte(ch)
				i++
			}
			u := unesc.String()
			if !(strings.HasPrefix(u, "/") && strings.HasPrefix(filepath.Base(u), "posse-paste-")) {
				kept = append(kept, line[start:i])
			}
		}
		if len(kept) > 0 {
			out = append(out, strings.Join(kept, " "))
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// chatUserDisplayText 计算带图用户气泡展示正文：剥离临时粘贴路径，纯图消息隐藏 [Image #N] 占位，图文混排保留正文。
func chatUserDisplayText(text string, hasImages bool) string {
	s := strings.TrimSpace(text)
	if !hasImages || s == "" {
		return s
	}
	s = stripChatPastePaths(s)
	if s == "" || strings.TrimSpace(chatImageTagRe.ReplaceAllString(s, "")) == "" {
		return ""
	}
	return s
}

func (a *app) chatImageRoot(termID string, cv *sessionCardView) string {
	if cv == nil {
		return ""
	}
	if cv.historyDetail != nil {
		root := cv.historyBaseDir()
		if !filepath.IsAbs(root) && filepath.IsAbs(cv.historyDetail.Session.Path) {
			root = filepath.Dir(cv.historyDetail.Session.Path)
		}
		if filepath.IsAbs(root) {
			return root
		}
		return ""
	}
	if w, _ := a.findTerminal(termID); w != nil && filepath.IsAbs(w.Path) {
		return w.Path
	}
	if cv.store != nil {
		if tp := cv.store.State().TranscriptPath; filepath.IsAbs(tp) {
			return filepath.Dir(tp)
		}
	}
	return ""
}

// fetchChatImageBytes 统一拉取会话图片字节（气泡缩略图 maxPx=1200 与大图浮层 maxPx=2560 共用）。
func fetchChatImageBytes(ctx context.Context, r appRequest, root string, supports bool, spec chatImageSpec, maxPx int) (data []byte, name string, origW, origH int, err error) {
	if ctx.Err() != nil || !r.current() {
		return nil, "", 0, 0, context.Canceled
	}
	readDisk := func(fallback string) ([]byte, string, error) {
		if fallback == "" {
			return nil, "", errChatImageUnsupported
		}
		tmp := newMDImages(root, root)
		stop := context.AfterFunc(ctx, tmp.close)
		defer func() { stop(); tmp.close() }()
		if r.targetFiles() {
			if root == "" {
				return nil, "", errChatImageUnsupported
			}
			tmp.request = r
			return tmp.readTargetImage(fallback)
		}
		p := fallback
		if !filepath.IsAbs(p) {
			if root == "" {
				return nil, "", errors.New("image path is relative without root")
			}
			rel, rerr := targetImagePath(root, root, p)
			if rerr != nil {
				return nil, "", rerr
			}
			p = root + "/" + rel
		}
		b, n, rerr := tmp.read((&url.URL{Scheme: "file", Path: p}).String())
		if ctx.Err() != nil || !r.current() {
			return nil, "", context.Canceled
		}
		return b, n, rerr
	}

	if spec.Ref != "" {
		if supports && r.client != nil {
			res, rerr := r.client.SessionChatImage(ctx, spec.Ref, maxPx)
			if rerr != nil || ctx.Err() != nil || !r.current() {
				if rerr == nil {
					rerr = context.Canceled
				}
				return nil, "", 0, 0, rerr
			}
			return res.Data, res.Mime, res.Width, res.Height, nil
		}
		if spec.Fallback != "" && !spec.Embedded {
			b, n, rerr := readDisk(spec.Fallback)
			return b, n, 0, 0, rerr
		}
		return nil, "", 0, 0, errChatImageUnsupported
	}
	if spec.Embedded && spec.Fallback == "" {
		return nil, "", 0, 0, errChatImageUnsupported
	}
	b, n, rerr := readDisk(spec.Fallback)
	return b, n, 0, 0, rerr
}

// chatImageRefLoader 返回结构化 image-ref 附件的独立图片加载器（与 Markdown chatImgs 隔离）：
// 优先通过持久化密钥签发的句柄走 session.chat.image(maxPx=1200)，兼容本机、远端、三处历史视图及 daemon handoff。
func (a *app) chatImageRefLoader(termID string, cv *sessionCardView) *mdImages {
	if cv == nil {
		return nil
	}
	r := a.request()
	if !r.current() {
		return nil
	}
	root := a.chatImageRoot(termID, cv)
	supports := a.supportsTargetFeature("session.chat.image.v1")
	if cv.chatRefImgs != nil && cv.chatRefImgRoot == root && cv.chatRefImgReq.current() && cv.chatRefImgSupports == supports {
		return cv.chatRefImgs
	}
	cv.closeChatRefImages()

	l := newMDImages(root, root)
	l.maxPixels = chatMDMaxPixels
	l.request = r
	l.readLocal = func(src string) ([]byte, string, error) {
		spec := decodeChatImageItem(src)
		if spec.SendingPlaceholder {
			return nil, "", errChatImageSending
		}
		if spec.Ref != "" && supports && r.client != nil {
			select {
			case mdFetching <- struct{}{}:
			case <-l.ctx.Done():
				return nil, "", errMDClosed
			}
			defer func() { <-mdFetching }()
		}
		ctx, cancel := context.WithTimeout(l.ctx, mdFetchTime)
		defer cancel()
		data, name, _, _, err := fetchChatImageBytes(ctx, r, root, supports, spec, chatImagePreviewMaxPx)
		return data, name, err
	}

	cv.chatRefImgs, cv.chatRefImgRoot, cv.chatRefImgReq, cv.chatRefImgSupports = l, root, r, supports
	return l
}

// chatSingleBoxSize 计算单图展示尺寸（120px 以上按 2x 逻辑点平滑收敛至 maxW×maxH，极窄分栏与极端比例均不撑破气泡）。
func chatSingleBoxSize(origW, origH, maxW, maxH float32) (float32, float32) {
	if origW <= 0 || origH <= 0 {
		return min(chatSingleSkeletonW, maxW), min(chatSingleSkeletonH, maxH)
	}
	w, h := origW, origH
	if origW > 120 || origH > 120 {
		w, h = origW/2, origH/2
	}
	if k := min(maxW/max(w, 1), maxH/max(h, 1)); k < 1 {
		w, h = w*k, h*k
	}
	return max(w, min(48, maxW)), max(h, min(48, maxH))
}

type chatImgSlotKey struct {
	src    ui.ImageSource
	w, h   float32
	done   bool
	unsup  bool
	hasErr bool
}

func chatImageSlot(imgs *mdImages, raw string, spec chatImageSpec, render func(chatImgSlotKey)) {
	if imgs == nil || spec.SendingPlaceholder {
		render(chatImgSlotKey{done: imgs == nil && !spec.SendingPlaceholder, hasErr: imgs == nil && !spec.SendingPlaceholder})
		return
	}
	imgs.pin(raw)
	ui.OnCleanup(func() { imgs.unpin(raw) })
	ui.DynamicOn(func() chatImgSlotKey {
		e := imgs.get(raw)
		return chatImgSlotKey{
			src:    e.src,
			w:      e.w,
			h:      e.h,
			done:   e.done,
			unsup:  errors.Is(e.err, errChatImageUnsupported),
			hasErr: e.err != nil && !errors.Is(e.err, errChatImageSending),
		}
	}, render)
}

// renderChatImageRefs 渲染结构化 image-ref：单图等比占位，多图（≥ 2）渲染 112×112 等大方格附 #N 角标，点击均弹出统一大图浮层。
func (a *app) renderChatImageRefs(termID string, cv *sessionCardView, joined string, inUserBubble bool) {
	if joined == "" {
		return
	}
	var items []string
	for _, p := range strings.Split(joined, "\x00") {
		if strings.TrimSpace(p) != "" {
			items = append(items, p)
		}
	}
	if len(items) == 0 {
		return
	}
	imgs := a.chatImageRefLoader(termID, cv)
	if len(items) == 1 {
		a.renderChatSingleImage(termID, cv, imgs, items[0], inUserBubble)
		return
	}
	ui.Row().Style(style.Gap(6), style.Wrap(true), style.MaxWidth(style.Percent(100))).Children(func() {
		for idx, raw := range items {
			a.renderChatGridImage(termID, cv, imgs, raw, idx+1)
		}
	})
}

func (a *app) renderChatSingleImage(termID string, cv *sessionCardView, imgs *mdImages, raw string, inUserBubble bool) {
	spec := decodeChatImageItem(raw)
	label := chatImageLabel(spec)
	maxW, maxH := chatSingleMaxW, chatSingleMaxH
	if inUserBubble {
		if lim := a.transcriptWidth()*0.76 - 24; lim > 0 {
			maxW = min(maxW, max(120, lim))
		}
	} else {
		maxW, maxH = min(480, max(160, a.transcriptWidth()-24)), 320
	}

	chatImageSlot(imgs, raw, spec, func(k chatImgSlotKey) {
		_, pal := curPalette()
		m := L()
		switch {
		case spec.SendingPlaceholder:
			ui.Box().Style(
				style.Width(min(chatSingleSkeletonW, maxW)), style.Height(min(chatSingleSkeletonH, maxH)),
				style.MaxWidth(style.Percent(100)), style.Radius(rControl), style.Background(pal.fill),
				style.Align(style.Center), style.Justify(style.Center),
			).Children(func() { posseLoader(smallIcon(), pal.faint, reduceMotion(ui.Current())) })
		case k.src != nil:
			bw, bh := chatSingleBoxSize(k.w, k.h, maxW, maxH)
			ui.Box().Style(
				style.Width(bw), style.Height(bh), style.MaxWidth(style.Percent(100)), style.Shrink(1),
				style.Radius(rControl), style.Overflow(style.Clip), style.Background(pal.fill), style.Cursor(style.CursorPointer),
			).Label(label).Tooltip(label).OnClick(func() {
				a.openChatImageLightbox(termID, cv, spec, label)
			}).Children(func() {
				chatUIImage(k.src).Fit(ui.Contain).Style(style.Width(style.Percent(100)), style.Height(style.Percent(100)), style.Radius(rControl))
			})
		case k.done && k.hasErr:
			msg := m.ChatImageUnavailable()
			if k.unsup {
				msg = m.ChatImageRemoteUpgrade()
			}
			el := ui.Row().Style(
				style.Padding(8, 12), style.Gap(6), style.Radius(rControl), style.Background(pal.fill),
				style.Align(style.Center), style.MaxWidth(style.Percent(100)), style.Shrink(1),
			).Children(func() {
				ui.Icon(iconImage).Style(style.FontSize(smallIcon()), style.TextColor(pal.faint), style.NoShrink(true))
				smallText(msg, pal.faint, style.SingleLine(true), style.Shrink(1))
			})
			if spec.Fallback != "" {
				el.Tooltip(spec.Fallback)
			}
		default:
			bw, bh := chatSingleBoxSize(k.w, k.h, maxW, maxH)
			ui.Box().Style(
				style.Width(bw), style.Height(bh), style.MaxWidth(style.Percent(100)),
				style.Radius(rControl), style.Background(pal.fill), style.Align(style.Center), style.Justify(style.Center),
			).Label(label).Children(func() {
				ui.Icon(iconImage).Style(style.FontSize(iconSize), style.TextColor(pal.faint))
			})
		}
	})
}

func (a *app) renderChatGridImage(termID string, cv *sessionCardView, imgs *mdImages, raw string, num int) {
	spec := decodeChatImageItem(raw)
	label := chatImageLabel(spec)
	badgeText := "#" + strconv.Itoa(num)

	chatImageSlot(imgs, raw, spec, func(k chatImgSlotKey) {
		_, pal := curPalette()
		m := L()
		renderBadge := func() {
			ui.Box().Style(
				style.Position(style.Absolute), style.Top(4), style.Left(4), style.Padding(2, 6),
				style.Radius(rSmall), style.Background(pal.raised), style.BorderWidth(hairline), style.BorderColor(pal.line),
			).Children(func() {
				ui.Text(badgeText).Style(style.FontSize(fsSmall), style.FontFeatures("tnum"), style.TextColor(style.Palette.Text))
			})
		}
		tile := ui.Box().Style(
			style.Width(chatGridTileSize), style.Height(chatGridTileSize), style.Radius(rControl),
			style.Overflow(style.Clip), style.Background(pal.fill),
			style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
		).Label(label)
		switch {
		case spec.SendingPlaceholder:
			tile.Children(func() { posseLoader(smallIcon(), pal.faint, reduceMotion(ui.Current())); renderBadge() })
		case k.src != nil:
			tile.Style(style.Cursor(style.CursorPointer)).Tooltip(label).OnClick(func() {
				a.openChatImageLightbox(termID, cv, spec, label)
			}).Children(func() {
				chatUIImage(k.src).Fit(ui.Cover).Style(style.Width(chatGridTileSize), style.Height(chatGridTileSize), style.Radius(rControl))
				renderBadge()
			})
		case k.done && k.hasErr:
			tip := m.ChatImageUnavailable()
			if k.unsup {
				tip = m.ChatImageRemoteUpgrade()
			}
			tile.Tooltip(tip).Children(func() {
				ui.Column().Style(style.Align(style.Center), style.Gap(4), style.Padding(8, 8)).Children(func() {
					ui.Icon(iconImage).Style(style.FontSize(iconSize), style.TextColor(pal.faint))
					smallText(tip, pal.faint, style.SingleLine(true), style.MaxWidth(chatGridTileSize-16))
				})
				renderBadge()
			})
		default:
			tile.Children(func() { ui.Icon(iconImage).Style(style.FontSize(iconSize), style.TextColor(pal.faint)); renderBadge() })
		}
	})
}

func chatUIImage(src ui.ImageSource) *ui.ImageElement {
	switch s := src.(type) {
	case *ui.Bitmap:
		return ui.Image(s)
	case *ui.SVG:
		return ui.Image(s)
	default:
		return ui.Image(func() ui.ImageSource { return src })
	}
}

// openChatImageLightbox 复用窗口级 discImageDialog 浮层，经 session.chat.image(maxPx=2560) 或本地路径按需解码展示。
func (a *app) openChatImageLightbox(termID string, cv *sessionCardView, spec chatImageSpec, label string) {
	if a == nil || spec.SendingPlaceholder {
		return
	}
	r := a.request()
	root := a.chatImageRoot(termID, cv)
	supports := a.supportsTargetFeature("session.chat.image.v1")
	a.openAsyncImageMeta(label, r, func(ctx context.Context) (ui.ImageSource, imageInfo, error) {
		data, name, origW, origH, err := fetchChatImageBytes(ctx, r, root, supports, spec, chatImageLightboxMaxPx)
		if err != nil {
			return nil, imageInfo{}, err
		}
		imgSrc, decW, decH, err := decodeMDImageLimit(data, name, chatImageLightboxMaxPixels)
		if err != nil {
			return nil, imageInfo{}, err
		}
		if origW <= 0 {
			origW = int(decW)
		}
		if origH <= 0 {
			origH = int(decH)
		}
		info := imageBytesMeta(data, name, origW, origH)
		return imgSrc, info, nil
	})
	if termID != "" && a.discView.open {
		a.discView.ownerKey = "term:" + termID
	}
}
