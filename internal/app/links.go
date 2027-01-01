package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"posse/internal/errtext"
	"posse/internal/media"
	"posse/locales"
)

// openLink 处理终端里点击的链接。单击弹出链接卡片，Cmd+点击直接打开，Shift+Cmd+点击交给系统；设置里可以
// 让单击和 Cmd+点击反过来（LinkClickOpens），也可以让直接打开和交给系统的按法互换（LinkSwapSystem），见 posseKeys。直接打开：网址在网页标签里打开（不是 http、https 的交给系统），文件在文件标签里
// 打开、跳到 :行（本地网页在网页标签里打开），目录在文件栏中显示（不在当前工作区里的弹卡片）；交给系统：网址用默认浏览器，文件用默认程序，
// 目录在访达中打开。卡片里是全部操作：图片带预览，可以打开、在文件栏或访达中显示、复制路径。
// linkClickPos 记录点击链接瞬间相对终端容器的局部坐标，避免后续切窗、PointerLeave 或远端异步 stat 返回后丢失。
type linkClickPos struct {
	x, y float32
	ok   bool
}

func termClickPos(v *termView) linkClickPos {
	if v == nil {
		return linkClickPos{}
	}
	pt, ok := v.area.Pointer()
	if !ok {
		return linkClickPos{}
	}
	b := v.area.Bounds()
	x, y := pt.X, pt.Y
	if b.W > 0 {
		x = max(0, min(x, b.W))
	}
	if b.H > 0 {
		y = max(0, min(y, b.H))
	}
	return linkClickPos{x: x, y: y, ok: true}
}

func (a *app) openLink(v *termView, link string, mods ui.Modifiers) bool {
	clickPos := termClickPos(v)
	system := mods&ui.Cmd != 0 && mods&ui.Shift != 0
	direct := !system && (mods&ui.Cmd != 0) != a.state.LinkClickOpens
	if a.state.LinkSwapSystem {
		direct, system = system, direct
	}
	a.linkOpenSeq++
	seq := a.linkOpenSeq
	if a.remoteHost() {
		if exact, stripped, strippedLine := remoteLinkCandidates(link, a.linkBase(v)); exact != "" && stripped != "" && exact != stripped {
			r, ws, termID := a.request(), a.termWorkspace(v), v.id
			if r.client == nil {
				return true
			}
			go func() {
				ctx, cancel := context.WithTimeout(a.windowContext(), 5*time.Second)
				defer cancel()
				stats, err := r.fileStats(ctx, []string{exact, stripped})
				if ctx.Err() != nil {
					return
				}
				r.update(func() {
					if seq != a.linkOpenSeq {
						return
					}
					if err != nil {
						a.err = errtext.Text(err)
						return
					}
					if len(stats) < 2 {
						a.err = errtext.Text(errors.New("invalid file stat response"))
						return
					}
					if stats[0].Error != nil {
						a.err = errtext.Text(filePathError(stats[0].Path, stats[0].Error))
						return
					}
					if !stats[0].Stamp.Missing {
						a.openResolvedLink(ws, termID, exact, 0, direct, system, clickPos)
						return
					}
					if stats[1].Error != nil {
						a.err = errtext.Text(filePathError(stats[1].Path, stats[1].Error))
						return
					}
					if !stats[1].Stamp.Missing {
						a.openResolvedLink(ws, termID, stripped, strippedLine, direct, system, clickPos)
					}
				})
			}()
			return true
		}
	}
	path, line, local := a.linkTarget(v, link)
	if !local {
		switch {
		case system:
			return false
		case !direct:
			a.linkCard = &linkCard{url: link, ws: a.termWorkspace(v), term: v.id, x: clickPos.x, y: clickPos.y, placed: clickPos.ok}
			a.markDirty()
			return true
		case isWebURL(link):
			if w := a.termWorkspace(v); w != nil {
				a.openWebFrom(w, link, v.id)
				return true
			}
		}
		return false
	}
	// 悬停时已经挡掉了不存在的文件；这里是点下去前刚好被删的情况
	if path == "" {
		return true
	}
	a.openResolvedLink(a.termWorkspace(v), v.id, path, line, direct, system, clickPos)
	return true
}

func (a *app) openResolvedLink(ws *workspace, termID, path string, line int, direct, system bool, clickPos linkClickPos) {
	card := a.newLinkCard(path, line)
	card.ws, card.term = ws, termID
	if clickPos.ok {
		card.x, card.y, card.placed = clickPos.x, clickPos.y, true
	}
	switch {
	case system && !a.remoteHost():
		a.openPathExternal(card)
	case system:
		a.showLinkCard(card)
	case !direct:
		a.showLinkCard(card)
	case !a.remoteHost() && !card.isDir && isHTML(card.path) && a.openLinkWeb(card):
	case !card.isDir && a.openLinkFile(card):
	case card.isDir && a.revealLinkDir(card):
	default:
		// 没有工作区能放这个文件、目录不在文件栏的树上：弹卡片，不让这一下没反应
		a.showLinkCard(card)
	}
}

// posseKeys 是在 Posse 里直接打开链接的按法，systemKeys 是交给系统的，卡片里写在对应的操作右边。
func (a *app) posseKeys(m locales.Messages) string {
	direct, system := a.linkKeys(m)
	if a.state.LinkSwapSystem {
		return system
	}
	return direct
}

func (a *app) systemKeys(m locales.Messages) string {
	direct, system := a.linkKeys(m)
	if a.state.LinkSwapSystem {
		return direct
	}
	return system
}

// linkKeys 是不互换时直接打开和交给系统的按法。
func (a *app) linkKeys(m locales.Messages) (direct, system string) {
	if a.state.LinkClickOpens {
		return m.LinksClick(), m.LinksShiftCmdClick()
	}
	return m.LinksCmdClick(), m.LinksShiftCmdClick()
}

// fileFragLine 是 file:// 链接 fragment 里的行号锚点，如 #L305、#L305-L307、#L305C4-L307C8。
var fileFragLine = regexp.MustCompile(`^[Ll](\d+)(?:[Cc]\d+)?(?:-[Ll]?\d+(?:[Cc]\d+)?)?$`)

func parseFileFragmentLine(fragment string) int {
	m := fileFragLine.FindStringSubmatch(fragment)
	if len(m) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// linkLine 提取路径末尾或 file:// fragment（#L行 / #L行-L行）里的起始行号，没有是 0。
// file:// 路径本体里的 :数字 是文件名的一部分，不当行号。
func linkLine(link string) int {
	s := strings.TrimSpace(link)
	if len(s) >= len("file://") && strings.EqualFold(s[:len("file://")], "file://") {
		u, err := url.Parse(s)
		if err != nil {
			return 0
		}
		return parseFileFragmentLine(u.Fragment)
	}
	m := linePos.FindStringSubmatch(s)
	if len(m) < 3 {
		return 0
	}
	raw := m[1]
	if raw == "" {
		raw = m[2]
	}
	n, _ := strconv.Atoi(raw)
	return n
}

// openLinkFile 在链接所在终端的工作区的文件标签里打开链接指向的文件，文件属于别的工作区也一样：
// 就在正看着的会话旁边预览，不切走。代价是文件栏的树、⌘P 和跳到定义按这个工作区算，
// 别的工作区（比如 worktree）里的文件跳到定义会跳到这里的同名文件。工作区不在了返回 false。
func (a *app) openLinkFile(card *linkCard) bool {
	w := a.cardWorkspace(card)
	if w == nil {
		return false
	}
	a.openFileFrom(w, card.path, card.line, [2]int{}, card.term)
	return true
}

// openLinkWeb 在链接所在终端的工作区的网页标签里打开本地网页（agent 生成的报告这类），工作区不在了返回 false。
func (a *app) openLinkWeb(card *linkCard) bool {
	w := a.cardWorkspace(card)
	if w == nil {
		return false
	}
	a.openWebFrom(w, fileURL(card.path), card.term)
	return true
}

// cardWorkspace 是卡片所在终端的工作区，按 ID 现查：卡片开着时轮询可能已经换掉了工作区列表，
// 卡片里记的那份可能过时（删掉了、换了目录）。
func (a *app) cardWorkspace(card *linkCard) *workspace {
	if card.ws == nil {
		return nil
	}
	return a.workspace(card.ws.ID)
}

// revealLinkDir 在文件栏中显示链接指向的目录；文件栏是终端所在工作区的树，不在里面的返回 false。
func (a *app) revealLinkDir(card *linkCard) bool {
	w := a.cardWorkspace(card)
	if w == nil || !inDir(card.path, w.Path) {
		return false
	}
	a.revealInFiles(w, card.path)
	return true
}

// openPathExternal 交给系统：目录在访达中打开，文件用默认程序打开。
func (a *app) openPathExternal(card *linkCard) {
	if err := mygo.Shell.OpenPath(card.path); err != nil {
		a.err = errtext.Text(err)
	}
}

// termWorkspace 是终端所在的工作区，找不到时是选中的工作区。
func (a *app) termWorkspace(v *termView) *workspace {
	if w, t := a.findTerminal(v.id); t != nil && w != nil {
		return w
	}
	return a.workspace(a.selected)
}

// linkPath 是链接指向的本地文件：file:// 链接取路径，网址返回 ok=false，路径按终端目录解析，不存在返回空。
func (a *app) linkPath(v *termView, link string) (path string, local bool) {
	path, _, local = a.linkTarget(v, link)
	return path, local
}

// linkTarget 一次解析链接的路径与行号，避免本机存在带 :行 或 #L 后缀的真实文件名时被误截断，
// 也避免带编码井号（%23）的标准 file:// URI 丢失独立 fragment 行号。
func (a *app) linkTarget(v *termView, link string) (path string, line int, local bool) {
	if a.remoteHost() {
		if len(link) >= len("file://") && strings.EqualFold(link[:len("file://")], "file://") {
			p, l := parseRemoteFileURL(link)
			return p, l, true
		}
		if strings.Contains(link, "://") || strings.HasPrefix(link, "mailto:") {
			return "", 0, false
		}
		return resolveRemoteLinkPath(link, a.linkBase(v)), linkLine(link), true
	}
	if m := imageTagRe.FindStringSubmatch(link); m != nil {
		return a.pastedImage(v, m[1]), 0, true
	}
	if len(link) >= len("file://") && strings.EqualFold(link[:len("file://")], "file://") {
		p, l := parseFileURL(link)
		return p, l, true
	}
	if strings.Contains(link, "://") || strings.HasPrefix(link, "mailto:") {
		return "", 0, false
	}
	if p, l := resolveLinkPathLine(link, a.linkBase(v)); p != "" {
		return p, l, true
	}
	return a.viewedImage(v, link), 0, true
}

// imageTagRe 是 agent 输入框里粘贴的图片占位（终端插件认出的 [Image #N]）。发出去以后 Claude 把它输出成 OSC 8 链接，那时走 file://。
var imageTagRe = regexp.MustCompile(`^\[Image #(\d+)\]$`)

// pastedImage 是终端里 Claude 会话粘贴的第 n 张图：Claude 粘贴时就存进会话的图片目录（N.png 这样），还没发送也在。
// 别家的输入框里的图不知道存在哪，返回空，占位就不当链接。
func (a *app) pastedImage(v *termView, n string) string {
	_, ti := a.findTerminal(v.id)
	if ti == nil || ti.Agent != "claude" || ti.AgentState == nil {
		return ""
	}
	dir := media.ClaudeImageDir(ti.AgentState.SessionID, ti.AgentState.TranscriptPath)
	if dir == "" {
		return ""
	}
	for _, ext := range []string{".png", ".jpg", ".jpeg"} {
		p := filepath.Join(dir, n+ext)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

// parseFileURL 解析 file:// 链接指向的存在文件及独立 fragment 里的行号。
// 先按标准 URI 解码路径（此时 %23 解成 # 属于文件名，独立 #L 行号仍保留）；
// 找不到或解析失败时按原文兜底（未编码的 # 属于文件名，不按锚点解析行号）。
func parseFileURL(link string) (string, int) {
	if u, err := url.Parse(link); err == nil {
		if _, err := os.Stat(u.Path); err == nil {
			return u.Path, parseFileFragmentLine(u.Fragment)
		}
	}
	raw := link[len("file://"):]
	if i := strings.IndexByte(raw, '/'); i >= 0 {
		raw = raw[i:] // 去掉主机名（file://localhost/…）
		if _, err := os.Stat(raw); err == nil {
			return raw, 0
		}
	}
	return "", 0
}

// linkUsable 告诉终端一个链接能不能打开：网址都能，文件链接和路径要文件还在。
// 不能打开的不显示下划线，点了也没反应。悬停时每帧都会问，结果缓存一会儿。
func (a *app) linkUsable(v *termView, link string) bool {
	// 按终端分开记：相对路径按各自的目录找，[Image #N] 是各自会话的图
	key := v.id + "\x00" + link
	if c, ok := a.linkChecks[key]; ok && time.Since(c.at) < linkCheckTTL {
		return c.ok
	}
	path, local := a.linkPath(v, link)
	ok := !local || path != ""
	if a.linkChecks == nil || len(a.linkChecks) > 256 {
		a.linkChecks = map[string]linkCheck{}
	}
	a.linkChecks[key] = linkCheck{ok: ok, at: time.Now()}
	return ok
}

type linkCheck struct {
	ok    bool
	isDir bool
	at    time.Time
}

const linkCheckTTL = 2 * time.Second

// linkBase 是相对路径的起点：shell 报告的当前目录（OSC 7），没有就用终端启动时的目录，再没有用工作区目录。
// 终端的 LinkUsable 回调持着终端的锁调用它，所以只用每帧取好的 v.dir，不碰 v.term。
func (a *app) linkBase(v *termView) string {
	if v.dir != "" {
		return v.dir
	}
	w, t := a.findTerminal(v.id)
	switch {
	case t == nil:
		return ""
	case t.Dir != "":
		return t.Dir
	}
	return w.Path
}

// linePos 是路径末尾的 :行、:行:列、:行-行、:行:列-行:列，或 #L行 / #L行-L行。
var linePos = regexp.MustCompile(`(?::(\d+)(?::\d+)?(?:-\d+(?::\d+)?)?|#[Ll](\d+)(?:[Cc]\d+)?(?:-[Ll]?\d+(?:[Cc]\d+)?)?)$`)

// resolveLinkPathLine 先按完整原文查找磁盘文件（避免命中真实带 :行 或 #L 后缀的文件名），
// 找不到再剥离行号后缀查找并返回对应的起始行号。
func resolveLinkPathLine(link, base string) (string, int) {
	s := strings.TrimSpace(link)
	if p := statLocalPath(s, base); p != "" {
		return p, 0
	}
	stripped := linePos.ReplaceAllString(s, "")
	if stripped == s {
		return "", 0
	}
	if p := statLocalPath(stripped, base); p != "" {
		return p, linkLine(s)
	}
	return "", 0
}

func statLocalPath(p, base string) string {
	if p == "" {
		return ""
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if homeDir == "" {
			return ""
		}
		p = filepath.Join(homeDir, p[1:])
	} else if !filepath.IsAbs(p) {
		if base == "" {
			return ""
		}
		p = filepath.Join(base, p)
	}
	p = filepath.Clean(p)
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

func parseRemoteFileURL(link string) (string, int) {
	if u, err := url.Parse(link); err == nil && filepath.IsAbs(u.Path) && !strings.ContainsRune(u.Path, 0) {
		return u.Path, parseFileFragmentLine(u.Fragment)
	}
	raw := link[len("file://"):]
	if i := strings.IndexByte(raw, '/'); i >= 0 {
		raw = raw[i:]
		if filepath.IsAbs(raw) && !strings.ContainsRune(raw, 0) {
			return raw, 0
		}
	}
	return "", 0
}

// resolveRemoteLinkPath 不在本机访问同名文件，只解析带明确路径特征的目标路径。
func resolveRemoteLinkPath(link, base string) string {
	exact, stripped, _ := remoteLinkCandidates(link, base)
	if stripped != "" {
		return stripped
	}
	return exact
}

// remoteLinkCandidates 给出远端纯文本路径的完整原文路径与剥离行号后缀后的候选路径（不碰本机磁盘）。
func remoteLinkCandidates(link, base string) (exact, stripped string, line int) {
	s := strings.TrimSpace(link)
	if s == "" || strings.Contains(s, "://") || strings.HasPrefix(s, "mailto:") {
		return "", "", 0
	}
	exact = resolveRemotePathRaw(s, base)
	noSuffix := linePos.ReplaceAllString(s, "")
	if noSuffix != s {
		stripped = resolveRemotePathRaw(noSuffix, base)
		line = linkLine(s)
	}
	return exact, stripped, line
}

func resolveRemotePathRaw(p, base string) string {
	if p == "" || p == "~" || strings.HasPrefix(p, "~/") || strings.ContainsRune(p, 0) {
		return ""
	}
	if !filepath.IsAbs(p) {
		if base == "" || (!strings.Contains(p, "/") && filepath.Ext(p) == "") {
			return ""
		}
		p = filepath.Join(base, p)
	}
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) || p == "/" {
		return ""
	}
	return p
}

// linkCard 是点击网址、文件链接或路径后弹出的卡片，出现在点击的位置。
type linkCard struct {
	url     string     // 网址的卡片只有它，path 为空
	ws      *workspace // 链接所在终端的工作区：网址在它的网页标签里打开，不在任何工作区里的文件在它的文件标签里打开
	path    string
	line    int // 路径带的 :行，在文件标签中打开时跳过去
	isDir   bool
	x, y    float32 // 相对终端区域；placed 前还没取
	placed  bool
	preview ui.ImageSource // 图片或 SVG 的预览
	// 图片预览的高度上限（按卡片弹出那一边剩下的空间算）、这一帧画出的高度，
	// 和卡片里预览以外部分的高（上一帧量出来的），以及上次量到的终端区域尺寸
	previewMaxH, previewH, chromeH float32
	areaW, areaH                   float32
	term                           string // 点的是哪个终端里的链接：分栏时卡片只画在那一栏
	animated                       bool   // 本次打开已播过入场动画，布局回读或刷脏重建不再重播
}

const (
	linkPreviewWidth   = 640     // 2 倍屏下 320pt
	linkPreviewMaxPx   = 1400    // 高的上限，显示时还会按终端高度再压
	svgPreviewMaxBytes = 4 << 20 // 悬停与链接卡片预览读取 SVG 的大小上限
)

func isImagePath(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
		return true
	}
	return false
}

func previewImageEl(src ui.ImageSource) *ui.ImageElement {
	switch s := src.(type) {
	case *ui.SVG:
		return ui.Image(s)
	case *ui.Bitmap:
		return ui.Image(s)
	default:
		return ui.Image(func() ui.ImageSource { return src })
	}
}

func isPreviewableImagePath(p string) bool {
	return isImagePath(p) || isSVG(p)
}

// parseSVGPreviewFile 以非阻塞方式读取普通 SVG 文件并解析矢量图与尺寸信息，供悬停预览和链接卡片共用。
func parseSVGPreviewFile(path string) (*ui.SVG, imageInfo, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, imageInfo{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, imageInfo{}, err
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > svgPreviewMaxBytes {
		return nil, imageInfo{}, errors.New("svg preview skipped")
	}
	raw, err := io.ReadAll(io.LimitReader(f, svgPreviewMaxBytes+1))
	if err != nil {
		return nil, imageInfo{}, err
	}
	if int64(len(raw)) > svgPreviewMaxBytes {
		return nil, imageInfo{}, errors.New("svg too large")
	}
	s, err := ui.ParseSVG(raw)
	if err != nil {
		return nil, imageInfo{}, err
	}
	sw, sh := s.Size()
	if sw <= 0 || sh <= 0 {
		return nil, imageInfo{}, errors.New("svg has no size")
	}
	info := imageInfo{
		w:      int(math.Round(float64(sw))),
		h:      int(math.Round(float64(sh))),
		format: "svg",
		bytes:  st.Size(),
		alpha:  true,
	}
	return s, info, nil
}

func (a *app) newLinkCard(path string, line int) *linkCard {
	if a.remoteHost() {
		return &linkCard{path: path, line: line}
	}
	fi, _ := os.Stat(path)
	return &linkCard{path: path, line: line, isDir: fi != nil && fi.IsDir()}
}

// decodeLocalLinkPreviewImage 在读入前按 50MB / 24MP / 单边上限拦截，再从已读字节缩放解码，避免重复读盘和内存峰值。
func decodeLocalLinkPreviewImage(path string, maxW, maxH int) (*image.RGBA, imageInfo, error) {
	b, info, err := readBoundedImageFile(path, mediaMaxFileBytes, discThumbMaxSource, docImageMaxSide)
	if err != nil {
		return nil, info, err
	}
	pi, err := media.FittedPreviewBytes(b, maxW, maxH)
	if err != nil {
		return nil, info, err
	}
	if info.w <= 0 {
		info.w = pi.Size.X
	}
	if info.h <= 0 {
		info.h = pi.Size.Y
	}
	if info.format == "" {
		info.format = pi.Format
	}
	info.alpha = !pi.Img.Opaque()
	return pi.Img, info, nil
}

func (a *app) showLinkCard(card *linkCard) {
	path := card.path
	a.linkCard = card
	a.markDirty()
	if !a.remoteHost() && !card.isDir && isPreviewableImagePath(path) {
		go func() {
			var (
				src ui.ImageSource
				err error
			)
			if isSVG(path) {
				src, _, err = parseSVGPreviewFile(path)
			} else {
				var img *image.RGBA
				img, _, err = decodeLocalLinkPreviewImage(path, linkPreviewWidth, linkPreviewMaxPx)
				if err == nil {
					src = ui.NewBitmap(img)
				}
			}
			if err != nil {
				return
			}
			a.update(func() {
				if a.linkCard == card {
					card.preview = src
				}
			})
		}()
	}
}

// linkCardView 画链接卡片。area 是终端区域，卡片按它定位；点卡片外面或按 Esc 关闭。
func (a *app) linkCardView(area ui.Element, termID string) {
	card := a.linkCard
	if card == nil || card.term != "" && card.term != termID {
		return
	}
	const width = 340
	b := area.Bounds()
	if b.W <= 0 && card.areaW > 0 {
		b.W = card.areaW
	}
	if b.H <= 0 && card.areaH > 0 {
		b.H = card.areaH
	}
	if !card.placed {
		if pt, ok := area.Pointer(); ok {
			x, y := pt.X, pt.Y
			if b.W > 0 {
				x = max(0, min(x, b.W))
			}
			if b.H > 0 {
				y = max(0, min(y, b.H))
			}
			card.x, card.y = x, y
		}
		card.placed = true
	}
	x := card.x + 4
	if b.W > 0 {
		x = max(8, min(x, b.W-width-8))
	}
	el := floatingOnce(ui.Column().Style(style.Position(style.Absolute), style.Left(x), style.Width(width), style.Padding(6), style.Gap(2)), &card.animated)
	// 往空间大的一边弹：往上时卡片的下边贴着点击处上方，卡片多高都对得上；往下时顶边贴着点击处下方。
	// 图片预览压到那一边放得下整张卡片，下面的按钮不被挤出窗口
	const upGap, downGap, edge = 10, 14, 8
	up, down := card.y-upGap-edge, b.H-card.y-downGap-edge
	if b.H > 0 && up > down {
		el.Style(style.Bottom(max(edge, b.H-card.y+upGap)))
	} else {
		el.Style(style.Top(card.y + downGap))
	}
	if h := el.Bounds().H; h > 0 {
		card.chromeH = h - card.previewH
	}
	card.previewMaxH = 0
	if b.H > 0 {
		chrome := card.chromeH
		if chrome <= 0 {
			chrome = 220 // 还没量过：路径两行加四项操作的高
		}
		card.previewMaxH = max(80, max(up, down)-chrome)
	}
	card.previewH = 0
	if card.url != "" {
		el.Children(func() { a.urlCardItems(card) })
	} else {
		el.Children(func() { a.pathCardItems(card, width) })
	}
	// 首帧布局完成后回读终端区和卡片真实高度，触发下一帧按实测尺寸贴边与压图。
	el.DrawOver(func(_ *ui.Painter, r ui.Rect) {
		ab := area.Bounds()
		changed := false
		if ab.W > 0 && math.Abs(float64(ab.W-card.areaW)) > 1 {
			card.areaW = ab.W
			changed = true
		}
		if ab.H > 0 && math.Abs(float64(ab.H-card.areaH)) > 1 {
			card.areaH = ab.H
			changed = true
		}
		if r.H > 0 {
			chrome := r.H - card.previewH
			if chrome > 0 && math.Abs(float64(chrome-card.chromeH)) > 1 {
				card.chromeH = chrome
				changed = true
			}
		}
		if changed && a.linkCard == card {
			if c := a.sigs.postCtx.Load(); c != nil {
				c.Post(a.markDirty)
			}
		}
	})
	el.OnPressOutside(func() {
		if a.linkCard == card {
			a.linkCard = nil
			a.markDirty()
		}
	})
	ui.Shortcut(0, ui.KeyEscape, func() {
		if a.linkCard == card {
			a.linkCard = nil
			a.markDirty()
		}
	})
}

// urlCardItems 是网址卡片的内容：网址和复制按钮，在网页标签里打开（直接打开的按法做这一步）、
// 用浏览器打开（交给系统的按法）。
func (a *app) urlCardItems(card *linkCard) {
	c := ui.Current()
	a.linkCardHead(card.url, card.url, L().LinksCopyLink())
	hline().Style(style.Margin(4, 6))
	// 按 ID 现查：工作区删了就没有「在 Posse 里打开」
	w := a.cardWorkspace(card)
	web := isWebURL(card.url) && w != nil
	if web {
		linkCardItem(iconGlobe, L().LinksOpenInPosse(), a.posseKeys(L()), func() {
			a.openWebFrom(w, card.url, card.term)
			a.linkCard = nil
			a.markDirty()
		})
		a.reuseWebLink(w, card.url, card.term)
	}
	// 不是 http、https 的网址两种按法都交给系统，写在 Posse 里打开的那个
	label, keys := L().CommonOpen(), a.posseKeys(L())
	if web {
		label, keys = L().LinksOpenInBrowser(), a.systemKeys(L())
	}
	linkCardItem(iconOpen, label, keys, func() {
		c.OpenURL(card.url)
		a.linkCard = nil
		a.markDirty()
	})
}

func (a *app) reuseWebLink(w *workspace, link, sourceKey string) {
	if d := a.reusableWebTab(w, 0); d != nil {
		linkCardItem(iconForward, L().LinksOpenInCurrentWebTab(), "", func() {
			a.reuseWebTabFrom(w, d, link, sourceKey, true)
			a.linkCard = nil
			a.markDirty()
		})
	}
}

// linkCardHead 是链接卡片顶上的一行：显示 text（最多两行），后面的复制按钮复制 value。
func (a *app) linkCardHead(text, value, label string) {
	c := ui.Current()
	ui.Row().Style(style.Padding(2, 2, 0, 8), style.Gap(4), style.Align(style.Center)).Children(func() {
		// 长网址、路径里的连续片段不能撑大文字的最小宽度，挤走复制按钮。
		ui.Text(text).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.MaxLines(2), style.Grow(1), style.Shrink(1), style.MinWidth(0)).Selectable()
		iconButton(iconCopy, label).OnClick(func() {
			c.WriteClipboard(value)
			a.linkCard = nil
			a.markDirty()
		})
	})
}

// pathCardItems 是文件链接和路径卡片的内容。
func (a *app) pathCardItems(card *linkCard, width float32) {
	head := shortPath(card.path)
	if card.line > 0 {
		head = fmt.Sprintf("%s:%d", head, card.line)
	}
	a.linkCardHead(head, card.path, L().CommonCopyPath())
	if card.preview != nil {
		// 高图按 linkCardView 算的上限压低，竖图居中
		iw, ih := ui.ImageSize(card.preview)
		maxH := card.previewMaxH
		if maxH <= 0 {
			maxH = 240
		}
		w, h := fitSize(iw, ih, width-12, maxH)
		card.previewH = h + 2 + 4 + 2 // 上下外边距和列的间隔
		ui.Row().Style(style.Justify(style.Center), style.Margin(2, 0, 4, 0)).Children(func() {
			previewImageEl(card.preview).Style(style.Width(w), style.Height(h), style.Radius(rRow), style.TextColor(style.Palette.Text))
		})
	}
	hline().Style(style.Margin(4, 6))
	// 最常用的在最上面：在 Posse 里打开。网页直接打开的是渲染出来的页面，源码在文件标签里看
	fileKeys := a.posseKeys(L())
	if w := a.cardWorkspace(card); !a.remoteHost() && !card.isDir && isHTML(card.path) && w != nil {
		linkCardItem(iconGlobe, L().LinksOpenInPosse(), fileKeys, func() {
			a.openLinkWeb(card)
			a.linkCard = nil
			a.markDirty()
		})
		a.reuseWebLink(w, fileURL(card.path), card.term)
		fileKeys = ""
	}
	if !card.isDir {
		linkCardItem(iconFile, L().LinksOpenInFileTab(), fileKeys, func() {
			a.openLinkFile(card)
			a.linkCard = nil
			a.markDirty()
		})
	}
	// 文件栏显示的是当前工作区的树，只有它里面的路径能选中
	revealKeys := ""
	if card.isDir {
		revealKeys = a.posseKeys(L())
	}
	if w := a.workspace(a.selected); w != nil && inDir(card.path, w.Path) {
		linkCardItem(iconPanelRight, L().CommonRevealInFilesPanel(), revealKeys, func() {
			a.revealInFiles(w, card.path)
			a.linkCard = nil
			a.markDirty()
		})
	}
	if a.remoteHost() {
		return
	}
	openIcon, openLabel := iconOpen, L().CommonOpen()
	if card.isDir {
		// 在访达里的动作都用文件夹图标
		openIcon, openLabel = iconFolder, L().CommonOpenInFinder()
	} else if isImagePath(card.path) {
		openLabel = L().LinksOpenInPreview()
	}
	linkCardItem(openIcon, openLabel, a.systemKeys(L()), func() {
		a.openPathExternal(card)
		a.linkCard = nil
		a.markDirty()
	})
	if !card.isDir {
		linkCardItem(iconFolder, L().CommonRevealInFinder(), "", func() {
			mygo.Shell.ShowItemInFolder(card.path)
			a.linkCard = nil
			a.markDirty()
		})
	}
}

// linkCardItem 是链接卡片里的一行操作，keys 写在右边，点击时触发 onClick。
func linkCardItem(icon *ui.SVG, label, keys string, onClick func()) {
	c := ui.Current()
	t := currentTheme(c)
	row := ui.Row().Key(label).Style(
		style.Height(sz(30)),
		style.Padding(0, 8),
		style.Gap(8),
		style.Radius(rRow),
		style.Align(style.Center),
		style.Background(style.Transparent),
		style.Hover(style.Background(colors(t).wash)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label)
	row.Children(func() {
		ui.Icon(icon).Style(style.FontSize(fsBody), style.TextColor(style.Palette.TextMuted))
		ui.Text(label).Style(style.FontSize(fsBody), style.Grow(1))
		if keys != "" {
			ui.Text(keys).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
		}
	})
	row.OnClick(onClick)
}

// 鼠标停在终端里的图片链接上（Claude 的 [Image #N]、打印出来的图片路径）时，在指针旁边浮出预览。
const (
	hoverPreviewMaxDim         = 2000                   // 按 2 倍图（@2x）折算的最大逻辑宽高（对应 4000×4000 物理像素）
	hoverPreviewMaxHeightRatio = 0.8                    // 悬停预览卡片最高不超过终端/内容区域高度的 80%
	hoverPreviewMaxPx          = 2 * hoverPreviewMaxDim // 4000：2 倍屏高清解码上限，保留 4000×4000 原像素且避免超长图撑爆纹理
	hoverPreviewKeep           = 2                      // 最多留几张解码好的预览，换终端时全部放掉
	hoverPreviewMeta           = 20                     // 图下面尺寸那一行：间距 4 加一行小字
)

// onHoverLink 是终端的悬停回调：持着终端的锁调用，只记下状态、在后台解码，不碰终端。
func (a *app) onHoverLink(v *termView, link string) {
	prevImage, prevTerm := a.hoverImage, a.hoverTerm
	a.hoverImage = ""
	if link == "" {
		if prevImage != "" {
			a.markHoverPreviewDirty()
		}
		return
	}
	path, local := a.linkPath(v, link)
	if !local || path == "" || !isPreviewableImagePath(path) {
		if prevImage != "" {
			a.markHoverPreviewDirty()
		}
		return
	}
	a.hoverImage, a.hoverTerm = path, v.id
	if a.hoverImage != prevImage || a.hoverTerm != prevTerm {
		a.markHoverPreviewDirty()
	}
	if a.previews[path] != nil || a.previewLoading[path] {
		return
	}
	if a.previewLoading == nil {
		a.previewLoading = map[string]bool{}
	}
	a.previewLoading[path] = true
	go func() {
		var (
			src  ui.ImageSource
			info imageInfo
			err  error
		)
		if isSVG(path) {
			src, info, err = parseSVGPreviewFile(path)
		} else {
			var img *image.RGBA
			img, info, err = decodeLocalLinkPreviewImage(path, hoverPreviewMaxPx, hoverPreviewMaxPx)
			if err == nil {
				src = ui.NewBitmap(img)
			}
		}
		a.updateScoped(a.markHoverPreviewDirty, func() {
			delete(a.previewLoading, path)
			if err != nil {
				return
			}
			if a.previews == nil || len(a.previews) >= hoverPreviewKeep {
				a.previews = map[string]ui.ImageSource{}
				a.hoverInfo = map[string]imageInfo{}
			}
			a.previews[path] = src
			if info.w > 0 {
				if a.hoverInfo == nil {
					a.hoverInfo = map[string]imageInfo{}
				}
				a.hoverInfo[path] = info
			}
		})
	}()
}

// hoverPreviewView 画悬停预览，位置和大小见 placeHoverPreview。弹出链接卡片时让位给卡片。
func (a *app) hoverPreviewView(area ui.Element, termID string) {
	src := a.previews[a.hoverImage]
	if a.hoverImage == "" || src == nil || a.linkCard != nil || a.hoverTerm != termID {
		if a.hoverTerm == "" || a.hoverTerm == termID || a.hoverImage == "" || a.linkCard != nil {
			a.hoverPreviewAnimated = ""
		}
		return
	}
	b := area.Bounds()
	pt, ok := area.Pointer()
	if !ok || pt.X < 0 || pt.Y < 0 || pt.X > b.W || pt.Y > b.H {
		a.hoverPreviewAnimated = ""
		return
	}
	x, y := pt.X, pt.Y
	iw, ih := ui.ImageSize(src)
	info := a.hoverInfo[a.hoverImage]
	origW, origH := iw, ih
	if info.w > 0 && info.h > 0 {
		origW, origH = float32(info.w), float32(info.h)
		if info.format == "svg" {
			// SVG 尺寸已是逻辑 DIP，按 @2x 换算传入 placeHoverPreview，使默认悬停按 1:1 逻辑尺寸显示。
			origW, origH = origW*2, origH*2
		}
	}
	extra := float32(0)
	if info.w > 0 {
		extra = hoverPreviewMeta
	}
	layout := placeHoverPreview(b.W, b.H, x, y, origW, origH, extra)
	if layout.imgW <= 0 || layout.imgH <= 0 {
		a.hoverPreviewAnimated = ""
		return
	}
	cardW := layout.rect.W - 2*hoverPreviewPad
	box := ui.Box().Style(style.Position(style.Absolute), style.Left(layout.rect.X), style.Top(layout.rect.Y), style.Padding(hoverPreviewPad)).IgnoreInput(true)
	if a.hoverPreviewAnimated == a.hoverImage {
		floatingStatic(box)
	} else {
		a.hoverPreviewAnimated = a.hoverImage
		floating(box)
	}
	box.Children(func() {
		ui.Column().Style(style.Gap(4), style.Width(cardW), style.Align(style.Center)).Children(func() {
			previewImageEl(src).Style(style.Width(layout.imgW), style.Height(layout.imgH), style.Radius(rRow), style.TextColor(style.Palette.Text))
			if info.w > 0 {
				ui.Text(imageMetaText(info)).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
			}
		})
	})
}

// imageFileInfo 读原图的像素和文件大小，不把整张图再解一遍；非阻塞打开并核对普通文件，避免命中 FIFO 时阻塞。
func imageFileInfo(path string) imageInfo {
	var info imageInfo
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return info
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return info
	}
	info.bytes = st.Size()
	cfg, format, err := image.DecodeConfig(f)
	if err != nil {
		return info
	}
	info.w, info.h, info.format = cfg.Width, cfg.Height, format
	return info
}

const hoverPreviewPad = 6

type hoverPreviewLayout struct {
	rect ui.Rect
	imgW float32
	imgH float32
}

// placeHoverPreview 算悬停预览外框的位置和大小（相对终端区域 bw×bh，指针在 x,y，图片原图 iw×ih）。
// 指针下方、上方、右边、左边四处各按剩下的空间等比缩放，取图最大的一处；一样大时按这个顺序，横图照旧在上下。
// 预览不能盖住指针：盖住了指针就不在链接上，预览会来回闪。
// 按 2 倍图（@2x）渲染，图片逻辑宽高不超过 min(原图/2, 2000)（小图不放大），且预览卡片总高度不超过终端高度的 80%。
// 有底部尺寸行（extra > 0）时，外框保留最小可读宽度，图片本身仍按 imgW 居中不拉伸。
func placeHoverPreview(bw, bh, x, y, iw, ih, extra float32) hoverPreviewLayout {
	const edge, below, above, side = 8, 20, 14, 12
	pad := float32(2 * hoverPreviewPad)
	maxW := min(iw/2, float32(hoverPreviewMaxDim))
	maxH := min(ih/2, float32(hoverPreviewMaxDim))
	cardWidth := func(imgW, limitW float32) float32 {
		if extra <= 0 {
			return imgW
		}
		return max(imgW, min(limitW, imagePreviewMetaW))
	}
	if bw <= 0 || bh <= 0 {
		// 还没排版出尺寸：照旧放在指针右下
		w, h := fitSize(iw, ih, maxW, maxH)
		cw := w
		if extra > 0 {
			cw = max(w, imagePreviewMetaW)
		}
		return hoverPreviewLayout{
			rect: ui.Rect{X: x + side, Y: y + below, W: cw + pad, H: h + pad + extra},
			imgW: w,
			imgH: h,
		}
	}
	clamp := func(v, size, limit float32) float32 { return max(edge, min(v, limit-size-edge)) }
	fullW, fullH := bw-2*edge-pad, bh-2*edge-pad
	capH := min(fullH, max(bh*hoverPreviewMaxHeightRatio-pad, extra+40))
	var best hoverPreviewLayout
	var bestArea float32
	try := func(dirAvailW, availH float32, at func(w, h float32) (float32, float32)) {
		availH = min(availH, capH)
		w, h := fitSize(iw, ih, min(maxW, dirAvailW), min(maxH, availH-extra))
		if w <= 0 || h <= 0 || w*h <= bestArea {
			return
		}
		bestArea = w * h
		boxW := cardWidth(w, dirAvailW) + pad
		boxH := h + pad + extra
		px, py := at(boxW, boxH)
		best = hoverPreviewLayout{
			rect: ui.Rect{X: px, Y: py, W: boxW, H: boxH},
			imgW: w,
			imgH: h,
		}
	}
	try(fullW, bh-(y+below)-edge-pad, func(w, h float32) (float32, float32) { return clamp(x+side, w, bw), y + below })
	try(fullW, y-above-edge-pad, func(w, h float32) (float32, float32) { return clamp(x+side, w, bw), y - above - h })
	try(bw-(x+side)-edge-pad, fullH, func(w, h float32) (float32, float32) { return x + side, clamp(y-h/2, h, bh) })
	try(x-side-edge-pad, fullH, func(w, h float32) (float32, float32) { return x - side - w, clamp(y-h/2, h, bh) })
	if bestArea == 0 {
		// 终端小到哪边都放不下：贴着左上角，至少看得见
		limW := max(fullW, 40)
		limH := max(min(fullH, bh*hoverPreviewMaxHeightRatio-pad)-extra, 40)
		w, h := fitSize(iw, ih, min(limW, maxW), min(limH, maxH))
		cw := cardWidth(w, limW)
		return hoverPreviewLayout{
			rect: ui.Rect{X: edge, Y: edge, W: cw + pad, H: h + pad + extra},
			imgW: w,
			imgH: h,
		}
	}
	return best
}

// fitSize 把 w×h 等比缩放到正好放进 maxW×maxH（小图也放大到放满）。
func fitSize(w, h, maxW, maxH float32) (float32, float32) {
	if w <= 0 || h <= 0 || maxW <= 0 || maxH <= 0 {
		return 0, 0
	}
	s := min(maxW/w, maxH/h)
	return w * s, h * s
}
