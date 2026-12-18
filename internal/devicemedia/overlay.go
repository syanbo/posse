package devicemedia

import (
	"image"
	"image/color"
	"math"
	"time"
)

const (
	overlayIdleTimeout   = 12 * time.Second
	overlayFadeDur       = 180 * time.Millisecond
	overlayPauseFadeDur  = 240 * time.Millisecond
	overlayRippleDur     = 380 * time.Millisecond
	overlayTouchFadeDur  = 180 * time.Millisecond
	overlayMaxTrailPts   = 12
	overlayLongPressTime = 450 * time.Millisecond
)

// CursorOverlay 描述 AI 模拟鼠标在投屏画幅上的动作（坐标位于 Width×Height 空间）。
type CursorOverlay struct {
	Kind       string // "tap", "double_tap", "press", "swipe", "clear"
	X1, Y1     int
	X2, Y2     int
	Width      int
	Height     int
	DurationMs int
}

// TouchOverlay 描述用户在画布上的触控反馈事件（坐标位于 Width×Height 空间）。
type TouchOverlay struct {
	PointerID int
	Action    string // "down", "move", "up", "cancel"
	X, Y      int
	Width     int
	Height    int
	Enabled   bool
}

type normPt struct {
	x, y float64
}

type touchTrack struct {
	down    bool
	downAt  time.Time
	upAt    time.Time
	nx, ny  float64
	startNX float64
	startNY float64
	maxDist float64
	trail   []normPt
}

type cursorTrack struct {
	active        bool
	kind          string
	startAt       time.Time
	fromNX        float64
	fromNY        float64
	x1NX, y1NY    float64
	x2NX, y2NY    float64
	glideDur      time.Duration
	dragDur       time.Duration
	activeDur     time.Duration
	rippleDelay   time.Duration
	fadingOut     bool
	fadeStart     time.Time
	fadeFromAlpha float64
}

type overlayTracker struct {
	cursor  cursorTrack
	touches map[int]*touchTrack
}

type touchDrawItem struct {
	nx, ny    float64
	alpha     float64
	longPress bool
	trail     []normPt
}

type overlaySnapshot struct {
	visible  bool
	nextWake time.Duration

	hasPointer  bool
	ptrNX       float64
	ptrNY       float64
	ptrScale    float64
	ptrRotDeg   float64
	ptrAlpha    float64
	hasRipple   bool
	ripNX       float64
	ripNY       float64
	ripProgress float64

	touches []touchDrawItem
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func easeOutCubic(t float64) float64 {
	t = clamp01(t)
	u := 1 - t
	return 1 - u*u*u
}

func easeInOutQuad(t float64) float64 {
	t = clamp01(t)
	if t < 0.5 {
		return 2 * t * t
	}
	u := -2*t + 2
	return 1 - u*u/2
}

func lerp(a, b, t float64) float64 {
	return a + (b-a)*t
}

func (o *overlayTracker) setCursor(ev CursorOverlay, now time.Time) {
	if ev.Kind == "clear" {
		if !o.cursor.active || o.cursor.fadingOut {
			return
		}
		cur := o.evalCursor(now)
		if !cur.hasPointer || cur.ptrAlpha <= 0.01 {
			o.cursor = cursorTrack{}
			return
		}
		o.cursor.fromNX = cur.ptrNX
		o.cursor.fromNY = cur.ptrNY
		o.cursor.x1NX = cur.ptrNX
		o.cursor.y1NY = cur.ptrNY
		o.cursor.x2NX = cur.ptrNX
		o.cursor.y2NY = cur.ptrNY
		o.cursor.fadingOut = true
		o.cursor.fadeStart = now
		o.cursor.fadeFromAlpha = cur.ptrAlpha
		return
	}
	if ev.Width <= 0 || ev.Height <= 0 {
		return
	}
	nx1 := clamp01(float64(ev.X1) / float64(ev.Width))
	ny1 := clamp01(float64(ev.Y1) / float64(ev.Height))
	nx2 := nx1
	ny2 := ny1
	if ev.Kind == "swipe" {
		nx2 = clamp01(float64(ev.X2) / float64(ev.Width))
		ny2 = clamp01(float64(ev.Y2) / float64(ev.Height))
	}

	fromNX, fromNY := 0.5, 0.55
	if o.cursor.active {
		prev := o.evalCursor(now)
		if prev.hasPointer {
			fromNX, fromNY = prev.ptrNX, prev.ptrNY
		}
	}
	// 估算等效画布距离（以 420dp 参考尺寸换算），与宿主滑移时长保持一致。
	dist := math.Hypot((nx1-fromNX)*420, (ny1-fromNY)*750)
	glideDur := time.Duration(min(220, max(90, int(dist*0.42)))) * time.Millisecond

	dragDur := time.Duration(0)
	activeDur := 650 * time.Millisecond
	rippleDelay := glideDur
	switch ev.Kind {
	case "swipe":
		ms := ev.DurationMs
		if ms <= 0 {
			ms = 280
		}
		dragDur = time.Duration(max(160, min(ms, 1500))) * time.Millisecond
		glideDur = min(glideDur, 130*time.Millisecond)
		rippleDelay = glideDur
		activeDur = glideDur + 40*time.Millisecond + dragDur + 450*time.Millisecond
	case "press":
		ms := ev.DurationMs
		if ms <= 0 {
			ms = 650
		}
		dragDur = time.Duration(max(350, min(ms, 1500))) * time.Millisecond
		activeDur = glideDur + dragDur + 450*time.Millisecond
	case "double_tap":
		activeDur = 800 * time.Millisecond
	}

	o.cursor = cursorTrack{
		active:      true,
		kind:        ev.Kind,
		startAt:     now,
		fromNX:      fromNX,
		fromNY:      fromNY,
		x1NX:        nx1,
		y1NY:        ny1,
		x2NX:        nx2,
		y2NY:        ny2,
		glideDur:    glideDur,
		dragDur:     dragDur,
		activeDur:   activeDur,
		rippleDelay: rippleDelay,
	}
}

func (o *overlayTracker) setTouch(ev TouchOverlay, now time.Time) {
	if !ev.Enabled {
		clear(o.touches)
		return
	}
	if ev.Width <= 0 || ev.Height <= 0 {
		return
	}
	if o.touches == nil {
		o.touches = make(map[int]*touchTrack, 2)
	}
	pid := max(1, ev.PointerID)
	nx := clamp01(float64(ev.X) / float64(ev.Width))
	ny := clamp01(float64(ev.Y) / float64(ev.Height))
	switch ev.Action {
	case "down":
		o.touches[pid] = &touchTrack{
			down:    true,
			downAt:  now,
			nx:      nx,
			ny:      ny,
			startNX: nx,
			startNY: ny,
			trail:   []normPt{{nx, ny}},
		}
	case "move":
		tr := o.touches[pid]
		if tr == nil || !tr.down {
			return
		}
		tr.nx, tr.ny = nx, ny
		d := math.Hypot((nx-tr.startNX)*float64(ev.Width), (ny-tr.startNY)*float64(ev.Height))
		if d > tr.maxDist {
			tr.maxDist = d
		}
		if len(tr.trail) == 0 || math.Hypot((nx-tr.trail[len(tr.trail)-1].x)*400, (ny-tr.trail[len(tr.trail)-1].y)*700) >= 6 {
			tr.trail = append(tr.trail, normPt{nx, ny})
			if len(tr.trail) > overlayMaxTrailPts {
				tr.trail = tr.trail[len(tr.trail)-overlayMaxTrailPts:]
			}
		}
	case "up":
		tr := o.touches[pid]
		if tr == nil {
			return
		}
		tr.down = false
		tr.nx, tr.ny = nx, ny
		tr.upAt = now
	case "cancel":
		delete(o.touches, pid)
	}
}

func (o *overlayTracker) clearAll(now time.Time) {
	o.setCursor(CursorOverlay{Kind: "clear"}, now)
	clear(o.touches)
}

func (o *overlayTracker) evalCursor(now time.Time) overlaySnapshot {
	var snap overlaySnapshot
	c := &o.cursor
	if !c.active {
		return snap
	}
	if c.fadingOut {
		elapsed := now.Sub(c.fadeStart)
		if elapsed >= overlayFadeDur {
			return snap
		}
		alpha := c.fadeFromAlpha * (1 - easeOutCubic(float64(elapsed)/float64(overlayFadeDur)))
		snap.visible = true
		snap.nextWake = 33 * time.Millisecond
		snap.hasPointer = true
		snap.ptrNX = c.x1NX
		snap.ptrNY = c.y1NY
		snap.ptrScale = 1
		snap.ptrAlpha = alpha
		return snap
	}

	elapsed := now.Sub(c.startAt)
	if elapsed < 0 {
		elapsed = 0
	}
	idleEnd := c.activeDur + overlayIdleTimeout
	if elapsed >= idleEnd+overlayFadeDur {
		return snap
	}

	snap.visible = true
	snap.hasPointer = true
	snap.ptrScale = 1

	// 透明度：入场 0->1，动作结束后过渡到 0.52 半透明驻留，12s 无新动作后淡出。
	switch {
	case elapsed < overlayFadeDur:
		snap.ptrAlpha = easeOutCubic(float64(elapsed) / float64(overlayFadeDur))
		snap.nextWake = 33 * time.Millisecond
	case elapsed < c.activeDur:
		snap.ptrAlpha = 1
		snap.nextWake = 33 * time.Millisecond
	case elapsed < c.activeDur+overlayPauseFadeDur:
		t := easeInOutQuad(float64(elapsed-c.activeDur) / float64(overlayPauseFadeDur))
		snap.ptrAlpha = lerp(1, 0.52, t)
		snap.nextWake = 33 * time.Millisecond
	case elapsed < idleEnd:
		snap.ptrAlpha = 0.52
		snap.nextWake = max(33*time.Millisecond, idleEnd-elapsed)
	default:
		t := easeOutCubic(float64(elapsed-idleEnd) / float64(overlayFadeDur))
		snap.ptrAlpha = lerp(0.52, 0, t)
		snap.nextWake = 33 * time.Millisecond
	}

	// 位置与按压缩放曲线（对齐宿主 drawSurfaceAIPointerOverlay）。
	switch c.kind {
	case "swipe":
		reachAt := c.glideDur
		holdEnd := reachAt + 40*time.Millisecond
		dragEnd := holdEnd + c.dragDur
		switch {
		case elapsed < reachAt && reachAt > 0:
			t := easeOutCubic(float64(elapsed) / float64(reachAt))
			snap.ptrNX = lerp(c.fromNX, c.x1NX, t)
			snap.ptrNY = lerp(c.fromNY, c.y1NY, t)
		case elapsed < holdEnd:
			snap.ptrNX, snap.ptrNY = c.x1NX, c.y1NY
			t := easeOutCubic(float64(elapsed-reachAt) / float64(40*time.Millisecond))
			snap.ptrScale = lerp(1, 0.88, t)
		case elapsed < dragEnd && c.dragDur > 0:
			t := clamp01(float64(elapsed-holdEnd) / float64(c.dragDur))
			snap.ptrNX = lerp(c.x1NX, c.x2NX, t)
			snap.ptrNY = lerp(c.y1NY, c.y2NY, t)
			snap.ptrScale = 0.88
		default:
			snap.ptrNX, snap.ptrNY = c.x2NX, c.y2NY
			if elapsed < dragEnd+110*time.Millisecond {
				t := easeOutCubic(float64(elapsed-dragEnd) / float64(110*time.Millisecond))
				snap.ptrScale = lerp(0.88, 1, t)
			}
		}
	case "press":
		if elapsed < c.glideDur && c.glideDur > 0 {
			t := easeOutCubic(float64(elapsed) / float64(c.glideDur))
			snap.ptrNX = lerp(c.fromNX, c.x1NX, t)
			snap.ptrNY = lerp(c.fromNY, c.y1NY, t)
		} else {
			snap.ptrNX, snap.ptrNY = c.x1NX, c.y1NY
			dt := elapsed - c.glideDur
			switch {
			case dt < 70*time.Millisecond:
				snap.ptrScale = lerp(1, 0.84, easeOutCubic(float64(dt)/float64(70*time.Millisecond)))
			case dt < c.dragDur:
				snap.ptrScale = 0.84
			case dt < c.dragDur+120*time.Millisecond:
				snap.ptrScale = lerp(0.84, 1, easeOutCubic(float64(dt-c.dragDur)/float64(120*time.Millisecond)))
			}
		}
	case "double_tap":
		if elapsed < c.glideDur && c.glideDur > 0 {
			t := easeOutCubic(float64(elapsed) / float64(c.glideDur))
			snap.ptrNX = lerp(c.fromNX, c.x1NX, t)
			snap.ptrNY = lerp(c.fromNY, c.y1NY, t)
		} else {
			snap.ptrNX, snap.ptrNY = c.x1NX, c.y1NY
			dt := elapsed - c.glideDur
			switch {
			case dt < 55*time.Millisecond:
				snap.ptrScale = lerp(1, 0.86, easeOutCubic(float64(dt)/float64(55*time.Millisecond)))
			case dt < 120*time.Millisecond:
				snap.ptrScale = lerp(0.86, 1, easeOutCubic(float64(dt-55*time.Millisecond)/float64(65*time.Millisecond)))
			case dt < 185*time.Millisecond:
				snap.ptrScale = lerp(1, 0.86, easeOutCubic(float64(dt-120*time.Millisecond)/float64(65*time.Millisecond)))
			case dt < 260*time.Millisecond:
				snap.ptrScale = lerp(0.86, 1, easeOutCubic(float64(dt-185*time.Millisecond)/float64(75*time.Millisecond)))
			}
		}
	default: // "tap"
		if elapsed < c.glideDur && c.glideDur > 0 {
			t := easeOutCubic(float64(elapsed) / float64(c.glideDur))
			snap.ptrNX = lerp(c.fromNX, c.x1NX, t)
			snap.ptrNY = lerp(c.fromNY, c.y1NY, t)
		} else {
			snap.ptrNX, snap.ptrNY = c.x1NX, c.y1NY
			dt := elapsed - c.glideDur
			switch {
			case dt < 70*time.Millisecond:
				snap.ptrScale = lerp(1, 0.86, easeOutCubic(float64(dt)/float64(70*time.Millisecond)))
			case dt < 170*time.Millisecond:
				snap.ptrScale = lerp(0.86, 1, easeOutCubic(float64(dt-70*time.Millisecond)/float64(100*time.Millisecond)))
			}
		}
	}

	// 活跃态轻柔摆动（±8°），进入驻留态后摆正。
	if elapsed < 1020*time.Millisecond && elapsed < c.activeDur {
		switch {
		case elapsed < 220*time.Millisecond:
			snap.ptrRotDeg = lerp(0, 8, easeInOutQuad(float64(elapsed)/float64(220*time.Millisecond)))
		case elapsed < 640*time.Millisecond:
			snap.ptrRotDeg = lerp(8, -8, easeInOutQuad(float64(elapsed-220*time.Millisecond)/float64(420*time.Millisecond)))
		default:
			snap.ptrRotDeg = lerp(-8, 0, easeInOutQuad(float64(elapsed-640*time.Millisecond)/float64(380*time.Millisecond)))
		}
		snap.nextWake = 33 * time.Millisecond
	}

	// 点击波纹扩散（380ms）。
	if elapsed >= c.rippleDelay && elapsed < c.rippleDelay+overlayRippleDur {
		snap.hasRipple = true
		snap.ripNX = c.x1NX
		snap.ripNY = c.y1NY
		snap.ripProgress = clamp01(float64(elapsed-c.rippleDelay) / float64(overlayRippleDur))
		snap.nextWake = 33 * time.Millisecond
	}

	return snap
}

func (o *overlayTracker) snapshot(now time.Time) overlaySnapshot {
	snap := o.evalCursor(now)
	if o.cursor.active && !snap.hasPointer {
		o.cursor = cursorTrack{}
	}
	for pid, tr := range o.touches {
		if tr == nil {
			delete(o.touches, pid)
			continue
		}
		if tr.down {
			item := touchDrawItem{
				nx:        tr.nx,
				ny:        tr.ny,
				alpha:     1,
				longPress: len(o.touches) == 1 && now.Sub(tr.downAt) >= overlayLongPressTime && tr.maxDist <= 10,
			}
			if len(o.touches) == 1 && len(tr.trail) >= 2 {
				item.trail = append([]normPt(nil), tr.trail[:len(tr.trail)-1]...)
			}
			snap.touches = append(snap.touches, item)
			snap.visible = true
			// 按住静止时无需 30fps 重绘，但在长按阈值到来前预约一次唤醒以切换放大圆环。
			if len(o.touches) == 1 && !item.longPress && tr.maxDist <= 10 {
				if rem := overlayLongPressTime - now.Sub(tr.downAt); rem > 0 {
					if snap.nextWake == 0 || rem < snap.nextWake {
						snap.nextWake = max(33*time.Millisecond, rem)
					}
				}
			}
			continue
		}
		sinceUp := now.Sub(tr.upAt)
		if sinceUp >= overlayTouchFadeDur {
			delete(o.touches, pid)
			continue
		}
		alpha := 1 - easeOutCubic(float64(sinceUp)/float64(overlayTouchFadeDur))
		snap.touches = append(snap.touches, touchDrawItem{
			nx:    tr.nx,
			ny:    tr.ny,
			alpha: alpha,
		})
		snap.visible = true
		snap.nextWake = 33 * time.Millisecond
	}
	return snap
}

// draw 将当前叠加层抗锯齿合成到目标帧的 contentRect 区域内（不修改原始输入帧）。
func (s overlaySnapshot) draw(dst *image.RGBA, contentRect image.Rectangle) {
	if !s.visible || dst == nil || contentRect.Empty() {
		return
	}
	cw := float64(contentRect.Dx())
	ch := float64(contentRect.Dy())
	ox := float64(contentRect.Min.X)
	oy := float64(contentRect.Min.Y)
	dp := math.Min(cw, ch) / 390.0
	if dp < 0.85 {
		dp = 0.85
	} else if dp > 2.6 {
		dp = 2.6
	}

	accent := color.RGBA{R: 59, G: 130, B: 246, A: 255}
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	shadow := color.RGBA{R: 15, G: 23, B: 42, A: 255}

	// 1. 用户本地触控圆环与拖曳尾迹
	for _, tr := range s.touches {
		for i, tp := range tr.trail {
			tx := ox + tp.x*cw
			ty := oy + tp.y*ch
			ratio := float64(i+1) / float64(len(tr.trail)+1)
			dr := (2.5 + ratio*2.5) * dp
			blendDisk(dst, tx, ty, dr, accent, 0.24*tr.alpha*ratio)
			blendRing(dst, tx, ty, dr, max(1.0, 1.0*dp), accent, 0.80*tr.alpha*ratio)
		}
		cx := ox + tr.nx*cw
		cy := oy + tr.ny*ch
		r := 12.0 * dp
		bw := 2.0 * dp
		if tr.longPress {
			r = 17.0 * dp
			bw = 2.5 * dp
		}
		blendDisk(dst, cx, cy, r, accent, 0.22*tr.alpha)
		blendRing(dst, cx, cy, r, bw, accent, 0.92*tr.alpha)
	}

	// 2. AI 点击波纹
	if s.hasRipple {
		rx := ox + s.ripNX*cw
		ry := oy + s.ripNY*ch
		p := easeOutCubic(s.ripProgress)
		rad := lerp(7.0, 26.0, p) * dp
		alpha := lerp(0.72, 0, p)
		blendDisk(dst, rx, ry, rad, accent, 0.20*alpha)
		blendRing(dst, rx, ry, rad, max(1.5, 2.0*dp), accent, alpha)
	}

	// 3. AI 模拟鼠标指针（圆角倾斜箭头，针尖位于 24x24 坐标系的 (4.14, 4.14)）
	if s.hasPointer && s.ptrAlpha > 0.01 {
		tipX := ox + s.ptrNX*cw
		tipY := oy + s.ptrNY*ch
		drawAIPointer(dst, tipX, tipY, dp*s.ptrScale, s.ptrRotDeg, s.ptrAlpha, accent, white, shadow)
	}
}

func blendPixel(dst *image.RGBA, x, y int, c color.RGBA, a float64) {
	if a <= 0.002 {
		return
	}
	if a > 1 {
		a = 1
	}
	i := dst.PixOffset(x, y)
	inv := 1 - a
	dst.Pix[i] = uint8(float64(c.R)*a + float64(dst.Pix[i])*inv + 0.5)
	dst.Pix[i+1] = uint8(float64(c.G)*a + float64(dst.Pix[i+1])*inv + 0.5)
	dst.Pix[i+2] = uint8(float64(c.B)*a + float64(dst.Pix[i+2])*inv + 0.5)
	dst.Pix[i+3] = 255
}

func blendDisk(dst *image.RGBA, cx, cy, r float64, c color.RGBA, alpha float64) {
	if alpha <= 0.002 || r <= 0 {
		return
	}
	b := dst.Bounds()
	x0 := max(b.Min.X, int(math.Floor(cx-r-1)))
	x1 := min(b.Max.X-1, int(math.Ceil(cx+r+1)))
	y0 := max(b.Min.Y, int(math.Floor(cy-r-1)))
	y1 := min(b.Max.Y-1, int(math.Ceil(cy+r+1)))
	for y := y0; y <= y1; y++ {
		dy := float64(y) + 0.5 - cy
		for x := x0; x <= x1; x++ {
			dx := float64(x) + 0.5 - cx
			d := math.Hypot(dx, dy)
			cov := clamp01(r + 0.5 - d)
			if cov > 0 {
				blendPixel(dst, x, y, c, alpha*cov)
			}
		}
	}
}

func blendRing(dst *image.RGBA, cx, cy, r, width float64, c color.RGBA, alpha float64) {
	if alpha <= 0.002 || r <= 0 || width <= 0 {
		return
	}
	half := width * 0.5
	outer := r + half
	inner := max(0, r-half)
	b := dst.Bounds()
	x0 := max(b.Min.X, int(math.Floor(cx-outer-1)))
	x1 := min(b.Max.X-1, int(math.Ceil(cx+outer+1)))
	y0 := max(b.Min.Y, int(math.Floor(cy-outer-1)))
	y1 := min(b.Max.Y-1, int(math.Ceil(cy+outer+1)))
	for y := y0; y <= y1; y++ {
		dy := float64(y) + 0.5 - cy
		for x := x0; x <= x1; x++ {
			dx := float64(x) + 0.5 - cx
			d := math.Hypot(dx, dy)
			cov := clamp01(outer+0.5-d) * clamp01(d-(inner-0.5))
			if cov > 0 {
				blendPixel(dst, x, y, c, alpha*cov)
			}
		}
	}
}

// pointerPoly 以针尖 (4.14, 4.14) 为原点定义 24x24 坐标系内的倾斜指针轮廓（逆时针四顶点）。
var pointerPoly = [4][2]float64{
	{0, 0},
	{5.91, 15.61},
	{8.46, 10.21},
	{15.61, 5.91},
}

func pointerSignedDist(px, py float64) float64 {
	// 计算点到四条边的最小距离，并用奇偶射线法判断点是否在多边形内部。
	minDist2 := math.Inf(1)
	inside := false
	for i := 0; i < 4; i++ {
		j := (i + 3) % 4
		ax, ay := pointerPoly[j][0], pointerPoly[j][1]
		bx, by := pointerPoly[i][0], pointerPoly[i][1]
		ex, ey := bx-ax, by-ay
		wx, wy := px-ax, py-ay
		denom := ex*ex + ey*ey
		t := 0.0
		if denom > 0 {
			t = clamp01((wx*ex + wy*ey) / denom)
		}
		dx, dy := wx-ex*t, wy-ey*t
		if d2 := dx*dx + dy*dy; d2 < minDist2 {
			minDist2 = d2
		}
		if ((ay > py) != (by > py)) && (px < (bx-ax)*(py-ay)/(by-ay)+ax) {
			inside = !inside
		}
	}
	d := math.Sqrt(minDist2)
	if inside {
		return -d
	}
	return d
}

func drawAIPointer(dst *image.RGBA, tipX, tipY, scale, rotDeg, alpha float64, fillCol, strokeCol, shadowCol color.RGBA) {
	if scale <= 0.1 || alpha <= 0.01 {
		return
	}
	rad := -rotDeg * math.Pi / 180.0
	cosR, sinR := math.Cos(rad), math.Sin(rad)
	invScale := 1.0 / scale
	// 指针总宽约 22dp（含圆角、描边与阴影扩散）。
	extent := 24.0 * scale
	b := dst.Bounds()
	x0 := max(b.Min.X, int(math.Floor(tipX-6*scale)))
	x1 := min(b.Max.X-1, int(math.Ceil(tipX+extent)))
	y0 := max(b.Min.Y, int(math.Floor(tipY-6*scale)))
	y1 := min(b.Max.Y-1, int(math.Ceil(tipY+extent)))

	const cornerR = 0.72 // 24x24 坐标系圆角膨胀半径
	strokeHalf := 0.65   // 描边半宽（24x24 坐标系）
	aa := invScale * 0.75

	for y := y0; y <= y1; y++ {
		ry := float64(y) + 0.5 - tipY
		for x := x0; x <= x1; x++ {
			rx := float64(x) + 0.5 - tipX
			// 先计算偏移阴影（下方 1.6dp）
			srx, sry := rx, ry-1.6*scale
			slx := (srx*cosR - sry*sinR) * invScale
			sly := (srx*sinR + sry*cosR) * invScale
			ssd := pointerSignedDist(slx, sly) - cornerR
			if ssd < 2.8 {
				sh := clamp01(1 - max(0, ssd)/2.8)
				sh = sh * sh
				blendPixel(dst, x, y, shadowCol, 0.24*alpha*sh)
				blendPixel(dst, x, y, fillCol, 0.18*alpha*sh)
			}

			// 指针本体与白色轮廓
			lx := (rx*cosR - ry*sinR) * invScale
			ly := (rx*sinR + ry*cosR) * invScale
			sd := pointerSignedDist(lx, ly) - cornerR
			if sd > strokeHalf+aa {
				continue
			}
			fillCov := clamp01((aa - sd) / (2 * aa))
			if fillCov > 0 {
				blendPixel(dst, x, y, fillCol, 0.86*alpha*fillCov)
			}
			strokeCov := clamp01((strokeHalf + aa - math.Abs(sd)) / (2 * aa))
			if strokeCov > 0 {
				blendPixel(dst, x, y, strokeCol, 0.98*alpha*strokeCov)
			}
		}
	}
}
