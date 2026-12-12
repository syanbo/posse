package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	webDevTabConsole = 0
	webDevTabElement = 1
)

type webLogEntry struct {
	Seq   int    `json:"seq"`
	Level string `json:"level"`
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Time  int64  `json:"time"`
}

type webNetEntry struct {
	Seq        int    `json:"seq"`
	Kind       string `json:"kind"`
	Method     string `json:"method"`
	URL        string `json:"url"`
	Status     int    `json:"status"`
	DurationMs int    `json:"durationMs"`
	Preview    string `json:"preview"`
	Error      string `json:"error"`
	Time       int64  `json:"time"`
}

type webRect struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

type webInspectInfo struct {
	Found     bool              `json:"found"`
	Tag       string            `json:"tag"`
	ID        string            `json:"id"`
	Classes   []string          `json:"classes"`
	Selector  string            `json:"selector"`
	Rect      webRect           `json:"rect"`
	HTML      string            `json:"html"`
	Styles    map[string]string `json:"styles"`
	Source    string            `json:"source"`
	CanParent bool              `json:"canParent"`
	CanChild  bool              `json:"canChild"`
	VW        float64           `json:"vw"`
	VH        float64           `json:"vh"`
	VScale    float64           `json:"vScale"`
	VLeft     float64           `json:"vLeft"`
	VTop      float64           `json:"vTop"`
}

// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
type webDevState struct {
	open         bool
	tab          int
	errorsOnly   bool
	resizing     bool
	errCount     int
	lastSeq      int
	seenSeq      int
	navGen       uint64
	statBusy     atomic.Bool
	pullBusy     bool
	lastStatAt   time.Time
	lastPullAt   time.Time
	logs         []webLogEntry
	failedNet    []webNetEntry
	scroll       ui.ScrollState
	elemScroll   ui.ScrollState
	picking      bool
	focusOverlay bool
	pickBusy     bool
	lastPickAt   time.Time
	lastPickX    float32
	lastPickY    float32
	hasLastPick  bool
	hoverInfo    *webInspectInfo
	picked       *webInspectInfo
	pickedPNG    []byte
	sentNotice   string
	sentNoticeAt time.Time
}

func (s *webDevState) resetForNavigation() {
	s.navGen++
	s.errCount = 0
	s.lastSeq = 0
	s.seenSeq = 0
	s.logs = nil
	s.failedNet = nil
	s.hoverInfo = nil
	s.picked = nil
	s.pickedPNG = nil
	s.picking = false
	s.focusOverlay = false
	s.hasLastPick = false
}

func (a *app) webDrawerHeight(avail float32) float32 {
	h := a.state.WebDrawerHeight
	if h <= 0 {
		h = webDrawerDefault()
	}
	hi := webDrawerMax()
	if avail > 0 && avail*0.65 < hi {
		hi = max(webDrawerMin(), avail*0.65)
	}
	return min(max(h, webDrawerMin()), hi)
}

// stopWebInspect 退出原生遮罩拾取并清理页面内暂存的 inspectedEl 引用。
func (a *app) stopWebInspect(wd *webDoc) {
	if wd == nil {
		return
	}
	wasPicking := wd.dev.picking || wd.dev.hoverInfo != nil
	wd.dev.picking = false
	wd.dev.focusOverlay = false
	wd.dev.hasLastPick = false
	wd.dev.hoverInfo = nil
	if wasPicking {
		a.runWebInspectClear(wd)
	}
}

func (a *app) toggleWebDrawer(wd *webDoc) {
	if wd == nil {
		return
	}
	wd.dev.open = !wd.dev.open
	if wd.dev.open {
		a.pullWebDevDelta(wd, true)
	} else {
		a.stopWebInspect(wd)
	}
}

func (a *app) toggleWebInspect(wd *webDoc) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	if wd.dev.picking {
		a.stopWebInspect(wd)
		return
	}
	if !wd.hasCommittedOnce || wd.failed != "" || wd.crashed {
		return
	}
	wd.dev.picking = true
	wd.dev.focusOverlay = true
	wd.dev.hasLastPick = false
	wd.dev.open = true
	wd.dev.tab = webDevTabElement
	wd.dev.hoverInfo = nil
	// 先把键盘焦点从原生 WKWebView 交回宿主 surface，确保 ↑/↓/Esc 能进入遮罩快捷键。
	wd.view.Blur()
}

func (a *app) runWebInspectClear(wd *webDoc) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	wv := wd.view
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = wv.Page().EvalContext(ctx, "window.__posse && window.__posse.inspectClear()")
	}()
}

// pollWebDev 负责轻量同步红点与抽屉日志：
// 1. 抽屉关着时搭 1s 帧仅调极简 window.__posse?.stat()；
// 2. 抽屉开着且 seq 推进时按 <=4Hz 增量拉取 since(seenSeq)，避免重拼 13KB 源码。
func (a *app) pollWebDev(wd *webDoc) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() || wd.url == "" || wd.failed != "" || wd.crashed || wd.firstURL != "" {
		return
	}
	now := time.Now()
	if wd.dev.open {
		if !wd.dev.pullBusy && (wd.dev.lastPullAt.IsZero() || now.Sub(wd.dev.lastPullAt) >= 250*time.Millisecond) {
			a.pullWebDevDelta(wd, false)
		}
		return
	}
	if !wd.dev.statBusy.Load() && (wd.dev.lastStatAt.IsZero() || now.Sub(wd.dev.lastStatAt) >= 3*time.Second) {
		wd.dev.statBusy.Store(true)
		wd.dev.lastStatAt = now
		prevSeq, prevErr, gen := wd.dev.lastSeq, wd.dev.errCount, wd.dev.navGen
		wv := wd.view
		go func() {
			defer wd.dev.statBusy.Store(false)
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			v, err := wv.Page().EvalContext(ctx, "window.__posse ? window.__posse.stat() : null")
			if err != nil || v == nil || a.win == nil {
				return
			}
			m, ok := v.(map[string]any)
			if !ok {
				return
			}
			seq, errs := jsonInt(m["seq"]), jsonInt(m["errors"])
			// 状态未变时不调 win.Update，避免静止看网页或滚动时无谓触发主线程重绘。
			if seq == prevSeq && errs == prevErr {
				return
			}
			a.win.Update(func() {
				if wd.dev.navGen != gen {
					return
				}
				wd.dev.lastSeq = seq
				wd.dev.errCount = errs
			})
		}()
	}
}

func (a *app) pullWebDevDelta(wd *webDoc, force bool) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() || wd.dev.pullBusy {
		return
	}
	wd.dev.pullBusy = true
	wd.dev.lastPullAt = time.Now()
	afterSeq, gen := wd.dev.seenSeq, wd.dev.navGen
	wv := wd.view
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		expr := fmt.Sprintf("window.__posse ? window.__posse.since(%d) : null", afterSeq)
		v, err := wv.Page().EvalContext(ctx, expr)
		// 仅当页面刚跳转尚未有 __posse 时回退注入一次，避免常规轮询重拼脚本。
		if err == nil && v == nil && force {
			expr = fmt.Sprintf("(() => {\n%s\nreturn window.__posse.since(%d)\n})()", webctlJS, afterSeq)
			v, err = wv.Page().EvalContext(ctx, expr)
		}
		var delta struct {
			Seq       int           `json:"seq"`
			Logs      []webLogEntry `json:"logs"`
			FailedNet []webNetEntry `json:"failedNet"`
		}
		if err == nil && v != nil {
			if raw, mErr := json.Marshal(v); mErr == nil {
				_ = json.Unmarshal(raw, &delta)
			}
		}
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			wd.dev.pullBusy = false
			if err != nil || v == nil || wd.dev.navGen != gen {
				return
			}
			// 序号回退说明发生了页面重载，清空本地缓存重新同步。
			if delta.Seq < wd.dev.seenSeq {
				wd.dev.logs = nil
				wd.dev.failedNet = nil
				wd.dev.seenSeq = 0
			}
			if len(delta.Logs) > 0 {
				wd.dev.logs = append(wd.dev.logs, delta.Logs...)
				if len(wd.dev.logs) > 300 {
					wd.dev.logs = wd.dev.logs[len(wd.dev.logs)-300:]
				}
			}
			if len(delta.FailedNet) > 0 {
				wd.dev.failedNet = append(wd.dev.failedNet, delta.FailedNet...)
				if len(wd.dev.failedNet) > 100 {
					wd.dev.failedNet = wd.dev.failedNet[len(wd.dev.failedNet)-100:]
				}
			}
			wd.dev.seenSeq = delta.Seq
			wd.dev.lastSeq = delta.Seq
			errCnt := len(wd.dev.failedNet)
			for _, l := range wd.dev.logs {
				if l.Level == "error" {
					errCnt++
				}
			}
			wd.dev.errCount = errCnt
		})
	}()
}

func (a *app) clearWebDevLogs(wd *webDoc) {
	if wd == nil {
		return
	}
	wd.dev.logs = nil
	wd.dev.failedNet = nil
	wd.dev.errCount = 0
	if wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	wv := wd.view
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = wv.Page().EvalContext(ctx, "window.__posse && window.__posse.clearLogs()")
	}()
}

func jsonInt(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	}
	return 0
}

// --- 原生透明遮罩元素拾取 ---

// webOverlayToCSS 把遮罩内相对 DIP 坐标换算为页面 layout viewport 的 CSS 坐标（兼容页面缩放与捏合缩放）。
func webOverlayToCSS(relX, relY, zoom float64, info *webInspectInfo) (float64, float64) {
	if zoom <= 0 {
		zoom = 1
	}
	vScale, vLeft, vTop := 1.0, 0.0, 0.0
	if info != nil && info.VScale > 0 {
		vScale, vLeft, vTop = info.VScale, info.VLeft, info.VTop
	}
	return vLeft + (relX/zoom)/vScale, vTop + (relY/zoom)/vScale
}

// webRectToOverlay 把元素 layout viewport 矩形换算为遮罩内相对 DIP 坐标。
func webRectToOverlay(rect webRect, zoom float64, info *webInspectInfo) ui.Rect {
	if zoom <= 0 {
		zoom = 1
	}
	vScale, vLeft, vTop := 1.0, 0.0, 0.0
	if info != nil && info.VScale > 0 {
		vScale, vLeft, vTop = info.VScale, info.VLeft, info.VTop
	}
	scale := zoom * vScale
	return ui.Rect{
		X: float32((rect.X - vLeft) * scale),
		Y: float32((rect.Y - vTop) * scale),
		W: float32(rect.W * scale),
		H: float32(rect.H * scale),
	}
}

// webInspectOverlay 盖在 WebView 上方接收指针，避免 DOM 遮罩被 <dialog> top-layer 压住或进入页面截图。
func (a *app) webInspectOverlay(wd *webDoc) {
	c := ui.Current()
	t := c.Theme()
	ov := ui.Box().Key("web-inspect-overlay").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0), style.Cursor(style.CursorCrosshair)).Focusable()
	if wd.dev.focusOverlay {
		// TODO(mygo 1.0): .Focus() gives the focus once and returns nothing in 1.0 (called every frame, it kept it): in a view, .AutoFocus(); from a handler, el.Focus()
		ov.Focus()
		wd.dev.focusOverlay = false
	}
	b := ov.Bounds()
	zoom := wd.effectiveZoom()
	if zoom <= 0 {
		zoom = 1
	}
	// TODO(mygo 1.0): PointerPosition is gone: .OnPointerMove(func(x, y float32) { … }), or X and Y of .OnPointer's ui.PointerEvent
	if px, py, ok := ov.PointerPosition(); ok && b.W > 0 && b.H > 0 {
		// 仅在指针真实移动时重查，避免 250ms 轮询帧覆盖 ↑/↓ 切出的父子元素。
		moved := !wd.dev.hasLastPick || math.Abs(float64(px-wd.dev.lastPickX)) >= 1 || math.Abs(float64(py-wd.dev.lastPickY)) >= 1
		if moved && !wd.dev.pickBusy && (wd.dev.lastPickAt.IsZero() || time.Since(wd.dev.lastPickAt) >= 33*time.Millisecond) {
			wd.dev.lastPickX, wd.dev.lastPickY, wd.dev.hasLastPick = px, py, true
			cssX, cssY := webOverlayToCSS(float64(px-b.X), float64(py-b.Y), zoom, wd.dev.hoverInfo)
			a.queryWebInspectAt(wd, cssX, cssY, false)
		}
	}
	ov.OnClick(func() {
		if wd.dev.hoverInfo != nil && wd.dev.hoverInfo.Found {
			a.commitWebInspectCurrent(wd)
		} else if px, py, ok := ov.PointerPosition(); ok {
			cssX, cssY := webOverlayToCSS(float64(px-b.X), float64(py-b.Y), zoom, wd.dev.hoverInfo)
			a.commitWebInspectAt(wd, cssX, cssY)
		}
	})
	// TODO(mygo 1.0): an element's shortcuts are .OnShortcut(mods, key, fn) in 1.0, or .OnKey(func(ev ui.KeyEvent) bool { … }) returning whether it took the key; window-wide, ui.Shortcut(mods, key, fn)
	if ov.Shortcut(0, ui.KeyEscape) {
		a.stopWebInspect(wd)
	}
	if ov.Shortcut(0, ui.KeyUp) {
		a.stepWebInspect(wd, -1, false)
	}
	if ov.Shortcut(0, ui.KeyDown) {
		a.stepWebInspect(wd, 1, false)
	}
	if info := wd.dev.hoverInfo; info != nil && info.Found && info.Rect.W > 0 && info.Rect.H > 0 {
		rel := webRectToOverlay(info.Rect, zoom, info)
		accent := style.Palette.Accent
		fill := soft(t, style.Palette.Accent)
		ov.Draw(func(pt *ui.Painter, r ui.Rect) {
			hr := ui.Rect{X: r.X + rel.X, Y: r.Y + rel.Y, W: rel.W, H: rel.H}
			pt.Fill(hr, fill, 0)
			pt.Fill(ui.Rect{X: hr.X, Y: hr.Y, W: hr.W, H: 1.5}, accent, 0)
			pt.Fill(ui.Rect{X: hr.X, Y: hr.Y + hr.H - 1.5, W: hr.W, H: 1.5}, accent, 0)
			pt.Fill(ui.Rect{X: hr.X, Y: hr.Y, W: 1.5, H: hr.H}, accent, 0)
			pt.Fill(ui.Rect{X: hr.X + hr.W - 1.5, Y: hr.Y, W: 1.5, H: hr.H}, accent, 0)
		})
	}
}

func decodeInspectInfo(v any) *webInspectInfo {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var info webInspectInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return nil
	}
	return &info
}

func (a *app) queryWebInspectAt(wd *webDoc, cssX, cssY float64, full bool) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	wd.dev.pickBusy = true
	wd.dev.lastPickAt = time.Now()
	wv := wd.view
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		expr := fmt.Sprintf("window.__posse ? window.__posse.inspectAt(%f, %f, %t) : null", cssX, cssY, full)
		v, err := wv.Page().EvalContext(ctx, expr)
		info := decodeInspectInfo(v)
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			wd.dev.pickBusy = false
			if err == nil && info != nil && wd.dev.picking {
				wd.dev.hoverInfo = info
			}
		})
	}()
}

// commitWebInspectCurrent 确认当前悬停或经 ↑/↓ 调整后的节点并采集完整信息与截图。
func (a *app) commitWebInspectCurrent(wd *webDoc) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	wd.dev.picking = false
	wd.dev.focusOverlay = false
	wd.dev.hasLastPick = false
	wd.dev.hoverInfo = nil
	wd.dev.open = true
	wd.dev.tab = webDevTabElement
	wv := wd.view
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		v, err := wv.Page().EvalContext(ctx, "window.__posse ? window.__posse.inspectCurrent() : null")
		info := decodeInspectInfo(v)
		if err != nil || info == nil || !info.Found {
			return
		}
		var cropped []byte
		if fullPNG, cErr := wv.CapturePage(); cErr == nil && len(fullPNG) > 0 {
			cropped = cropElementPNG(fullPNG, info.Rect, info.VW, info.VH, info.VScale, info.VLeft, info.VTop)
		}
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			wd.dev.picked = info
			wd.dev.pickedPNG = cropped
		})
	}()
}

func (a *app) commitWebInspectAt(wd *webDoc, cssX, cssY float64) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	wd.dev.picking = false
	wd.dev.focusOverlay = false
	wd.dev.hasLastPick = false
	wd.dev.hoverInfo = nil
	wd.dev.open = true
	wd.dev.tab = webDevTabElement
	wv := wd.view
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		expr := fmt.Sprintf("(() => {\n%s\nreturn window.__posse.inspectAt(%f, %f, true)\n})()", webctlJS, cssX, cssY)
		v, err := wv.Page().EvalContext(ctx, expr)
		info := decodeInspectInfo(v)
		if err != nil || info == nil || !info.Found {
			return
		}
		var cropped []byte
		if fullPNG, cErr := wv.CapturePage(); cErr == nil && len(fullPNG) > 0 {
			cropped = cropElementPNG(fullPNG, info.Rect, info.VW, info.VH, info.VScale, info.VLeft, info.VTop)
		}
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			wd.dev.picked = info
			wd.dev.pickedPNG = cropped
		})
	}()
}

func (a *app) stepWebInspect(wd *webDoc, dir int, capture bool) {
	if wd == nil || wd.view == nil || wd.view.IsDestroyed() {
		return
	}
	wv := wd.view
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		expr := fmt.Sprintf("window.__posse ? window.__posse.inspectStep(%d, true) : null", dir)
		v, err := wv.Page().EvalContext(ctx, expr)
		info := decodeInspectInfo(v)
		if err != nil || info == nil || !info.Found {
			return
		}
		var cropped []byte
		if capture {
			if fullPNG, cErr := wv.CapturePage(); cErr == nil && len(fullPNG) > 0 {
				cropped = cropElementPNG(fullPNG, info.Rect, info.VW, info.VH, info.VScale, info.VLeft, info.VTop)
			}
		}
		if a.win == nil {
			return
		}
		a.win.Update(func() {
			if wd.dev.picking {
				wd.dev.hoverInfo = info
			} else {
				wd.dev.picked = info
				if len(cropped) > 0 {
					wd.dev.pickedPNG = cropped
				}
			}
		})
	}()
}

// cropElementPNG 按实际截图宽度与视口宽度的比例裁剪元素局部 PNG，不依赖 devicePixelRatio，
// 避免在页面缩放或 PinchZoom 下坐标错位。
func cropElementPNG(fullPNG []byte, r webRect, vw, vh, vScale, vLeft, vTop float64) []byte {
	if len(fullPNG) == 0 || r.W <= 0 || r.H <= 0 || vw <= 0 || vh <= 0 {
		return nil
	}
	img, err := png.Decode(bytes.NewReader(fullPNG))
	if err != nil {
		return nil
	}
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil
	}
	if vScale <= 0 {
		vScale = 1
	}
	// visualViewport 缩放时，可见视口实际覆盖 vw/vScale 宽度的布局坐标。
	scaleX := float64(b.Dx()) / (vw / vScale)
	scaleY := float64(b.Dy()) / (vh / vScale)
	const padCSS = 8.0
	x0 := int(math.Floor((r.X - vLeft - padCSS) * scaleX))
	y0 := int(math.Floor((r.Y - vTop - padCSS) * scaleY))
	x1 := int(math.Ceil((r.X - vLeft + r.W + padCSS) * scaleX))
	y1 := int(math.Ceil((r.Y - vTop + r.H + padCSS) * scaleY))
	crop := image.Rect(x0+b.Min.X, y0+b.Min.Y, x1+b.Min.X, y1+b.Min.Y).Intersect(b)
	if crop.Dx() < 2 || crop.Dy() < 2 {
		return nil
	}
	type subImager interface {
		SubImage(r image.Rectangle) image.Image
	}
	si, ok := img.(subImager)
	if !ok {
		return nil
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, si.SubImage(crop)); err != nil {
		return nil
	}
	return buf.Bytes()
}

// --- 安全发送到终端（Agent 闭环）---

type webTermTarget struct {
	info  terminalInfo
	view  *termView
	label string
}

// resolveWebTermTarget 查找工作区里最合适的可写终端：
// 网页在文件标签下 currentTerminal() 返回 nil，因此优先用分栏里可见的终端，其次 prevTerm，再兜底工作区首个打开的终端。
func (a *app) resolveWebTermTarget(w *workspace) *webTermTarget {
	if w == nil || !a.request().canWrite() {
		return nil
	}
	paneFor := func(id string) *termView {
		for _, tv := range a.panes {
			if tv != nil && tv.id == id && tv.term != nil && a.live(tv) {
				return tv
			}
		}
		return nil
	}
	tryID := func(id string) *webTermTarget {
		if id == "" || id == filesTabID {
			return nil
		}
		for i := range w.Terminals {
			ti := w.Terminals[i]
			if ti.ID != id || !a.isOpenTab(ti) || ti.Lost || ti.Parked {
				continue
			}
			tv := paneFor(ti.ID)
			if tv != nil && tv.term.ReadOnly() {
				continue
			}
			label := ti.Name
			if label == "" {
				label = ti.Agent
			}
			if label == "" {
				label = ti.ID
			}
			return &webTermTarget{info: ti, view: tv, label: label}
		}
		return nil
	}
	// 分栏时优先用其它分栏当前可见的终端。
	if w.ID == a.selected {
		for _, col := range a.cols {
			if col.active != "" && col.active != filesTabID {
				if t := tryID(col.active); t != nil {
					return t
				}
			}
		}
	}
	if v := a.files[w.ID]; v != nil {
		if t := tryID(v.prevTerm); t != nil {
			return t
		}
	}
	for i := range w.Terminals {
		if t := tryID(w.Terminals[i].ID); t != nil {
			return t
		}
	}
	return nil
}

type pendingWebPaste struct {
	termID  string
	label   string
	text    string
	imgPNG  []byte
	wd      *webDoc
	created time.Time
}

func setWebSentNotice(wd *webDoc, label string) {
	if wd == nil {
		return
	}
	wd.dev.sentNotice = appL().WebSendSent(label)
	wd.dev.sentNoticeAt = time.Now()
}

// deliverWebPasteToView 通过已接入的 termView 粘贴清洗后的文本与可选截图（不自动回车）。
// 仅当图片实际落盘粘贴完成后才更新 sentNotice。
func (a *app) deliverWebPasteToView(tv *termView, clean string, imgPNG []byte, wd *webDoc, label string) bool {
	if !a.live(tv) || tv.term == nil || tv.term.ReadOnly() || !a.request().mayWrite() {
		return false
	}
	if !tv.term.BracketedPaste() && strings.Contains(clean, "\n") {
		clean = flattenTerminalLine(clean)
	}
	if clean != "" {
		tv.term.Paste(clean)
	}
	if len(imgPNG) > 0 {
		if clean != "" {
			tv.term.Paste(" ")
		}
		a.pasteImageDone(tv, imgPNG, func() {
			setWebSentNotice(wd, label)
		})
	} else if clean != "" {
		setWebSentNotice(wd, label)
	}
	a.focusTerm = true
	return true
}

// flushPendingWebPaste 在非分栏切回目标终端并完成接入握手后，统一经 termView.Paste/pasteImage 投递待粘贴内容。
func (a *app) flushPendingWebPaste() {
	c := ui.Current()
	p := a.pendingWebPaste
	if p == nil {
		return
	}
	if time.Since(p.created) > 10*time.Second || !a.request().canWrite() {
		a.pendingWebPaste = nil
		return
	}
	if _, ti := a.findTerminal(p.termID); ti == nil || !a.isOpenTab(*ti) || ti.Lost || ti.Parked {
		a.pendingWebPaste = nil
		return
	}
	for _, tv := range a.panes {
		if tv != nil && tv.id == p.termID && a.live(tv) && tv.term != nil {
			// 有远端连接时等握手解除只读且首帧快照进入终端（拿到真实 BracketedPaste 模式）再粘贴。
			ready := !tv.term.ReadOnly() && (tv.conn == nil || tv.painted || time.Since(tv.attached) >= 300*time.Millisecond)
			if ready {
				a.pendingWebPaste = nil
				a.deliverWebPasteToView(tv, p.text, p.imgPNG, p.wd, p.label)
				return
			}
		}
	}
	if c != nil {
		// TODO(mygo 1.0): c.After(d) asked for a frame later; c.After(d, fn) runs fn then (returning a cancel func): change state in fn
		c.After(50 * time.Millisecond)
	}
}

// sendWebContextToTerminal 将清洗后的文本（及可选元素截图）粘贴到目标终端输入框（绝不自动回车）。
// 目标终端未运行 AI agent 时先弹确认框；非分栏场景下切回目标终端待接入就绪后统一走 termView 粘贴通道，不调被 desktop.call 拦截的 terminal.send。
func (a *app) sendWebContextToTerminal(w *workspace, wd *webDoc, rawText string, imgPNG []byte) {
	target := a.resolveWebTermTarget(w)
	if target == nil {
		a.err = appL().WebSendNoTerm()
		return
	}
	doPaste := func() {
		t := a.resolveWebTermTarget(w)
		if t == nil {
			return
		}
		clean := sanitizeForTerminal(rawText)
		if clean == "" && len(imgPNG) == 0 {
			return
		}
		if t.view != nil && a.deliverWebPasteToView(t.view, clean, imgPNG, wd, t.label) {
			return
		}
		a.pendingWebPaste = &pendingWebPaste{
			termID:  t.info.ID,
			label:   t.label,
			text:    clean,
			imgPNG:  bytes.Clone(imgPNG),
			wd:      wd,
			created: time.Now(),
		}
		a.selectKey(w, t.info.ID, true)
	}
	if target.info.Agent == "" {
		a.confirm(
			appL().WebSendConfirmShellTitle(),
			appL().WebSendConfirmShellBody(target.label),
			appL().WebSendConfirmPaste(),
			func() { a.update(doPaste) },
		)
		return
	}
	doPaste()
}

func formatElementForAgent(pageURL string, info *webInspectInfo) string {
	if info == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("[Web Element] ")
	b.WriteString(pageURL)
	b.WriteByte('\n')
	b.WriteString("Selector: ")
	b.WriteString(info.Selector)
	if info.Source != "" {
		b.WriteString(" | Source: ")
		b.WriteString(info.Source)
	}
	b.WriteString(fmt.Sprintf(" | Box: %.0fx%.0f\n", info.Rect.W, info.Rect.H))
	if len(info.Styles) > 0 {
		keys := make([]string, 0, len(info.Styles))
		for k := range info.Styles {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+": "+info.Styles[k])
		}
		b.WriteString("Styles: ")
		b.WriteString(strings.Join(parts, "; "))
		b.WriteByte('\n')
	}
	if info.HTML != "" {
		b.WriteString("HTML:\n")
		b.WriteString(info.HTML)
	}
	return b.String()
}

func formatErrorsForAgent(pageURL string, logs []webLogEntry, nets []webNetEntry) string {
	var b strings.Builder
	b.WriteString("[Web Errors] ")
	b.WriteString(pageURL)
	for _, l := range logs {
		if l.Level != "error" {
			continue
		}
		b.WriteString("\n- [console.error] ")
		b.WriteString(l.Text)
	}
	for _, n := range nets {
		b.WriteString("\n- [")
		b.WriteString(n.Kind)
		b.WriteByte(' ')
		b.WriteString(n.Method)
		if n.Status > 0 {
			b.WriteByte(' ')
			b.WriteString(strconv.Itoa(n.Status))
		}
		b.WriteString("] ")
		b.WriteString(n.URL)
		if n.Error != "" {
			b.WriteString(" — ")
			b.WriteString(n.Error)
		}
		if n.Preview != "" {
			b.WriteString("\n  ")
			b.WriteString(n.Preview)
		}
	}
	return b.String()
}

// --- 底部 MyGo 原生开发者抽屉视图 ---

func (a *app) webDevDrawer(w *workspace, wd *webDoc, availH float32) {
	c := ui.Current()
	t := c.Theme()
	m := L()
	h := a.webDrawerHeight(availH)
	canSend := a.request().canWrite()
	target := a.resolveWebTermTarget(w)

	// TODO(mygo 1.0): .Height(h) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	panel := ui.Column().Key("web-dev-drawer").Style(style.Height(h), style.NoShrink(true), style.Background(colors(t).card), style.BorderColor(colors(t).line), style.BorderWidth(hairline, 0, 0, 0))
	panel.Children(func() {
		// 标题栏：分段切页 + 拾取准星 + 过滤/清空/发给终端 + 关闭。
		// TODO(mygo 1.0): .Background(colors(t).band) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(style.Height(sz(32)), style.NoShrink(true), style.Padding(0, 8), style.Gap(6), style.Align(style.Center), style.Background(colors(t).band), style.BorderColor(colors(t).line), style.BorderWidth(0, 0, hairline, 0)).Children(func() {
			tabChip := func(key, label string, active bool) bool {
				b := ui.Box().Key(key).Style(style.Height(sz(22)), style.Padding(0, 8), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Role(ui.RoleButton)
				bg, fg := style.Transparent, style.Palette.TextMuted
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if active {
					bg, fg = colors(t).tint, style.Palette.Accent
				} else if b.Hovered() {
					bg, fg = style.Palette.SurfaceHover, style.Palette.Text
				}
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				// TODO(mygo 1.0): animations keyed on an element are gone: ui.AnimateColorTo(func() style.Color { … }, a) or ui.NewAnimatedColor, made once (see docs/ui/migration.md#animation)
				b.Background(b.AnimateColor("bg", bg, hover))
				b.Children(func() { ui.Text(label).Style(style.FontSize(fsSmall), style.TextColor(fg)) })
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				return b.Clicked()
			}
			consoleLabel := m.WebDrawerConsole()
			if wd.dev.errCount > 0 {
				consoleLabel += " (" + strconv.Itoa(wd.dev.errCount) + ")"
			}
			if tabChip("wdev-tab-console", consoleLabel, wd.dev.tab == webDevTabConsole) {
				wd.dev.tab = webDevTabConsole
			}
			if tabChip("wdev-tab-elem", m.WebDrawerElement(), wd.dev.tab == webDevTabElement) {
				wd.dev.tab = webDevTabElement
			}
			canInspect := wd.hasCommittedOnce && wd.failed == "" && !wd.crashed
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			pickBtn := iconButton(iconLocate, a.withKey(m.WebInspectPick(), "webInspect"))
			if !canInspect && !wd.dev.picking {
				// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
				pickBtn.Style(ui.LiveOpacity(0.35))
			}
			if wd.dev.picking {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				pickBtn.Background(soft(t, style.Palette.Accent))
			}
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if pickBtn.Clicked() && (canInspect || wd.dev.picking) {
				a.toggleWebInspect(wd)
			}
			ui.Box().Style(style.Grow(1))
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if wd.dev.sentNotice != "" && time.Since(wd.dev.sentNoticeAt) < 3*time.Second {
				// TODO(mygo 1.0): .TextColor(colors(t).sage) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(wd.dev.sentNotice).Style(style.FontSize(fsSmall), style.TextColor(colors(t).sage), style.NoShrink(true))
			}
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if wd.dev.tab == webDevTabConsole {
				if toggleChip(m.WebDrawerErrorsOnly(), m.WebDrawerErrorsOnly(), wd.dev.errorsOnly) {
					wd.dev.errorsOnly = !wd.dev.errorsOnly
				}
				if canSend && wd.dev.errCount > 0 {
					tip := m.WebSendNoTerm()
					if target != nil {
						tip = m.WebSendToTermTip(target.label)
					}
					// TODO(mygo 1.0): .Background(colors(t).tint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					btn := ui.Box().Key("wdev-send-errs").Style(style.Height(sz(22)), style.Padding(0, 8), style.Radius(rSmall), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Background(colors(t).tint)).Role(ui.RoleButton).Tooltip(tip)
					if target == nil {
						// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
						btn.Style(ui.LiveOpacity(0.45))
					}
					btn.Children(func() {
						ui.Text(m.WebSendAllErrors()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.Accent))
					})
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if btn.Clicked() && target != nil {
						a.sendWebContextToTerminal(w, wd, formatErrorsForAgent(wd.url, wd.dev.logs, wd.dev.failedNet), nil)
					}
				}
				// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
				iconButton(iconTrash, m.WebDrawerClear()).OnClick(func() {
					a.clearWebDevLogs(wd)
				})
			}
			// TODO(mygo 1.0): this handler changes wd.dev.open, which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
			// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
			iconButton(iconClose, m.CommonClose()).OnClick(func() {
				wd.dev.open = false
				a.stopWebInspect(wd)
			})
		})

		if wd.dev.tab == webDevTabElement {
			a.webDevElementBody(w, wd, canSend, target)
		} else {
			a.webDevConsoleBody(w, wd, canSend, target)
		}

		// 拖拽顶边调抽屉高度，松手持久化到 ui.json。
		grip := ui.Box().Key("web-dev-grip").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(-3), style.Height(6), style.Cursor(style.CursorResizeNS))
		// TODO(mygo 1.0): Dragged is gone: .OnPointer gets the moves of a press on the element (Kind ui.PointerMove, X and Y in its box) wherever the pointer goes; .Draggable(offset, ui.DraggableOptions{…}) moves it with a *ui.Signal[ui.Point]
		if _, dy, held := grip.Dragged(); held {
			a.state.WebDrawerHeight = a.webDrawerHeight(availH) - dy
			wd.dev.resizing = true
		} else if wd.dev.resizing {
			wd.dev.resizing = false
			a.saveState()
		}
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if grip.Hovered() || wd.dev.resizing {
			accent := style.Palette.Accent
			grip.Draw(func(pt *ui.Painter, r ui.Rect) {
				pt.Fill(ui.Rect{X: r.X, Y: r.Y + r.H/2 - 1, W: r.W, H: 2}, accent, 0)
			})
		}
	})
}

func (a *app) webDevConsoleBody(w *workspace, wd *webDoc, canSend bool, target *webTermTarget) {
	c := ui.Current()
	t := c.Theme()
	m := L()
	type row struct {
		seq   int
		isErr bool
		badge string
		text  string
		extra string
	}
	var rows []row
	for _, l := range wd.dev.logs {
		isErr := l.Level == "error"
		if wd.dev.errorsOnly && !isErr {
			continue
		}
		rows = append(rows, row{seq: l.Seq, isErr: isErr, badge: l.Level, text: l.Text})
	}
	for _, n := range wd.dev.failedNet {
		badge := n.Method
		if n.Status > 0 {
			badge += " " + strconv.Itoa(n.Status)
		} else {
			badge += " ERR"
		}
		text := n.URL
		if n.Error != "" {
			text += " — " + n.Error
		}
		rows = append(rows, row{seq: n.Seq, isErr: true, badge: badge, text: text, extra: n.Preview})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].seq < rows[j].seq })
	if len(rows) == 0 {
		ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Padding(16)).Children(func() {
			ui.Text(m.WebDrawerEmpty()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		})
		return
	}
	ui.ScrollView().Key("wdev-console-scroll").TrackScroll(&wd.dev.scroll).Style(style.Grow(1), style.Padding(4, 8), style.Gap(2)).Children(func() {
		for _, r := range rows {
			fg := style.Palette.Text
			badgeColor := style.Palette.TextMuted
			if r.isErr {
				fg = style.Palette.Danger
				badgeColor = style.Palette.Danger
			} else if r.badge == "warn" {
				badgeColor = colors(t).honey
			}
			line := ui.Row().Key("wdev-row-"+strconv.Itoa(r.seq)).Style(style.Padding(4, 6), style.Radius(rSmall), style.Gap(8), style.Align(style.Start))
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			if line.Hovered() {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				line.Background(style.Palette.SurfaceHover)
			}
			line.Children(func() {
				ui.Text(r.badge).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(badgeColor), style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.Shrink(1), style.Gap(2)).Children(func() {
					ui.Text(r.text).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(fg)).Selectable()
					if r.extra != "" {
						ui.Text(r.extra).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted)).Selectable()
					}
				})
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if canSend && target != nil && line.Hovered() {
					tip := m.WebSendToTermTip(target.label)
					// TODO(mygo 1.0): iconButton no longer takes a context: give the key to the element it makes with .Key
					iconButton(iconTerminal, tip).OnClick(func() {
						payload := fmt.Sprintf("[Web %s] %s\n%s", r.badge, wd.url, r.text)
						if r.extra != "" {
							payload += "\n" + r.extra
						}
						a.sendWebContextToTerminal(w, wd, payload, nil)
					})
				}
			})
		}
	})
}

func (a *app) webDevElementBody(w *workspace, wd *webDoc, canSend bool, target *webTermTarget) {
	c := ui.Current()
	t := c.Theme()
	m := L()
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if wd.dev.picking {
		ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Padding(16), style.Gap(6)).Children(func() {
			ui.Text(m.WebInspectHint()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
		})
		return
	}
	info := wd.dev.picked
	// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
	if info == nil || !info.Found {
		ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Padding(16), style.Gap(8)).Children(func() {
			ui.Text(m.WebInspectEmpty()).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
			canInspect := wd.hasCommittedOnce && wd.failed == "" && !wd.crashed
			btn := pressable(textButton(m.WebInspectPick()))
			if !canInspect {
				// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
				btn.Style(ui.LiveOpacity(0.45))
			}
			// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
			if btn.Clicked() && canInspect {
				a.toggleWebInspect(wd)
			}
		})
		return
	}
	ui.ScrollView().Key("wdev-elem-scroll").TrackScroll(&wd.dev.elemScroll).Style(style.Grow(1), style.Padding(8, 12), style.Gap(8)).Children(func() {
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.Text(info.Selector).Style(style.FontSize(fsCode), style.Font(monoFont), style.TextColor(style.Palette.Text), style.Grow(1), style.Shrink(1)).Selectable()
			ui.Textf("%.0f×%.0f", info.Rect.W, info.Rect.H).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted), style.NoShrink(true))
			if info.CanParent {
				pressable(textButton(m.WebInspectParent())).OnClick(func() {
					a.stepWebInspect(wd, -1, true)
				})
			}
			if info.CanChild {
				pressable(textButton(m.WebInspectChild())).OnClick(func() {
					a.stepWebInspect(wd, 1, true)
				})
			}
			if canSend {
				tip := m.WebSendNoTerm()
				if target != nil {
					tip = m.WebSendToTermTip(target.label)
				}
				btn := pressable(accentButton(m.WebSendToTerm())).Tooltip(tip)
				if target == nil {
					// TODO(mygo 1.0): .Opacity is an attribute now: put s.Opacity(…) in the element's Style, given a signal or a function of the state
					btn.Style(ui.LiveOpacity(0.45))
				}
				// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
				if btn.Clicked() && target != nil {
					a.sendWebContextToTerminal(w, wd, formatElementForAgent(wd.url, info), wd.dev.pickedPNG)
				}
			}
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if info.Source != "" {
			ui.Text(info.Source).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.Accent)).Selectable()
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(info.Styles) > 0 {
			keys := make([]string, 0, len(info.Styles))
			for k := range info.Styles {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			ui.Row().Style(style.Gap(12), style.Wrap(true)).Children(func() {
				for _, k := range keys {
					ui.Text(k+": "+info.Styles[k]).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.TextMuted)).Selectable()
				}
			})
		}
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if info.HTML != "" {
			// TODO(mygo 1.0): .Background(colors(t).code) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(style.Padding(8), style.Radius(rRow), style.Background(colors(t).code)).Children(func() {
				ui.Text(info.HTML).Style(style.FontSize(fsSmall), style.Font(monoFont), style.TextColor(style.Palette.Text)).Selectable()
			})
		}
	})
}
