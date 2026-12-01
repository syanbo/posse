package app

import (
	"image"
	"image/draw"
	"math"
	"slices"
	"time"

	"github.com/egoist/mygo/ui"
	"posse/internal/androidmirror"
	"posse/locales"
)

const (
	feedbackAlways = iota
	feedbackRecording
	feedbackOff
)

type androidTouchMark struct {
	point, size image.Point
	extra       []image.Point // 多指（如 Ctrl/Shift 对称双指）时的额外触点
	generation  uint64
	until       time.Time
}

func (s *androidMirrorStream) markAndroidTouches(e androidInput, active map[uint64]androidInput) {
	if e.touch == androidmirror.Cancel || s.feedback.Load() == feedbackOff {
		s.touchMark.Store(nil)
	} else {
		mark := &androidTouchMark{point: e.point, size: e.size, generation: e.generation}
		if len(active) > 1 {
			var pids []uint64
			for pid := range active {
				if pid != e.pointerID {
					pids = append(pids, pid)
				}
			}
			slices.Sort(pids)
			for _, pid := range pids {
				mark.extra = append(mark.extra, active[pid].point)
			}
		}
		if e.touch == androidmirror.Up && len(active) == 0 {
			mark.until = time.Now().Add(220 * time.Millisecond)
		}
		s.touchMark.Store(mark)
	}
	if s.invalidate != nil {
		s.invalidate()
	}
}

func (m *androidTouchMark) visible(generation uint64, now time.Time) bool {
	return m.generation == generation && m.size.X > 0 && m.size.Y > 0 && (m.until.IsZero() || now.Before(m.until))
}
func (m *androidTouchMark) radius() int { return max(4, min(m.size.X, m.size.Y)/48) }

// androidAgentCursor 描述 Agent 执行 tap / swipe 时的动态指针轨迹，滑动加 50ms 视觉延迟对齐视频帧。
type androidAgentCursor struct {
	from, to   image.Point
	size       image.Point
	generation uint64
	startedAt  time.Time
	duration   time.Duration
	until      time.Time
	swipe      bool
}

func (s *androidMirrorStream) setAgentCursorTap(pt, size image.Point, gen uint64) {
	now := time.Now()
	s.agentCursor.Store(&androidAgentCursor{
		from: pt, to: pt, size: size, generation: gen,
		startedAt: now, duration: 160 * time.Millisecond, until: now.Add(1200 * time.Millisecond),
	})
	if s.invalidate != nil {
		s.invalidate()
	}
}

func (s *androidMirrorStream) setAgentCursorSwipe(from, to, size image.Point, gen uint64, duration time.Duration) {
	now := time.Now()
	// 延迟 50ms 启动视觉移动，补偿手机编码到窗口显示的端到端延迟。
	start := now.Add(50 * time.Millisecond)
	s.agentCursor.Store(&androidAgentCursor{
		from: from, to: to, size: size, generation: gen,
		startedAt: start, duration: max(duration, 100*time.Millisecond),
		until: start.Add(max(duration, 100*time.Millisecond) + 900*time.Millisecond),
		swipe: true,
	})
	if s.invalidate != nil {
		s.invalidate()
	}
}

func (s *androidMirrorStream) drawTouchFeedback(c *ui.Context, img ui.Element, gen uint64, w, h int) {
	var mark *androidTouchMark
	mode := s.feedback.Load()
	if mode != feedbackOff {
		show := mode == feedbackAlways
		if mode == feedbackRecording {
			if media := s.media.Load(); media != nil {
				_, show = media.Status()
			}
		}
		if show {
			if m := s.touchMark.Load(); m != nil && m.visible(gen, time.Now()) && m.size == image.Pt(w, h) {
				mark = m
				if !m.until.IsZero() {
					c.After(time.Until(m.until))
				}
			}
		}
	}
	var cursor *androidAgentCursor
	if s.agent {
		if cur := s.agentCursor.Load(); cur != nil && cur.generation == gen && cur.size == image.Pt(w, h) && time.Now().Before(cur.until) {
			cursor = cur
			if time.Now().Before(cur.startedAt.Add(cur.duration)) {
				c.After(16 * time.Millisecond)
			} else {
				c.After(time.Until(cur.until))
			}
		}
	}
	if mark == nil && cursor == nil {
		return
	}
	t := c.Theme()
	pal := colors(t)
	img.DrawOver(func(p *ui.Painter, r ui.Rect) {
		scale := min(r.W/float32(w), r.H/float32(h))
		ox := r.X + (r.W-float32(w)*scale)/2
		oy := r.Y + (r.H-float32(h)*scale)/2
		if mark != nil {
			radius := float32(mark.radius()) * scale
			drawDot := func(pt image.Point, fill, stroke ui.Color) {
				x := ox + float32(pt.X)*scale
				y := oy + float32(pt.Y)*scale
				bounds := ui.Rect{X: x - radius, Y: y - radius, W: 2 * radius, H: 2 * radius}
				p.Fill(bounds, fill, radius)
				p.Stroke(bounds, stroke, radius, max(scale, radius/5))
			}
			if len(mark.extra) == 0 {
				drawDot(mark.point, pal.scrim, white)
			} else {
				// 双指手势时用不同品牌色环清晰区分两根触点。
				drawDot(mark.point, soft(t, t.Accent), t.Accent)
				for _, pt := range mark.extra {
					drawDot(pt, soft(t, pal.sky), pal.sky)
				}
			}
		}
		if cursor != nil {
			wall := time.Now()
			progress := float64(0)
			if wall.After(cursor.startedAt) && cursor.duration > 0 {
				progress = min(1, float64(wall.Sub(cursor.startedAt))/float64(cursor.duration))
			}
			// 缓入缓出插值
			eased := progress * progress * (3 - 2*progress)
			cx := ox + (float32(cursor.from.X)+float32(cursor.to.X-cursor.from.X)*float32(eased))*scale
			cy := oy + (float32(cursor.from.Y)+float32(cursor.to.Y-cursor.from.Y)*float32(eased))*scale
			pressed := wall.Before(cursor.startedAt.Add(cursor.duration))
			if cursor.swipe {
				// 画起点到当前位置的轨迹引导点，清晰标出滑动方向。
				sx := ox + float32(cursor.from.X)*scale
				sy := oy + float32(cursor.from.Y)*scale
				steps := 12
				for i := 0; i <= steps; i++ {
					frac := float32(i) / float32(steps)
					dx := sx + (cx-sx)*frac
					dy := sy + (cy-sy)*frac
					dotR := max(2, float32(3)*scale)
					p.Fill(ui.Rect{X: dx - dotR, Y: dy - dotR, W: 2 * dotR, H: 2 * dotR}, soft(t, t.Accent), dotR)
				}
			}
			rOuter := max(8, float32(min(w, h)/38)*scale)
			if pressed {
				rOuter *= 0.88
			}
			// 外圈白描边 + 陶土强调色实心光标 + 呼吸环
			outer := ui.Rect{X: cx - rOuter, Y: cy - rOuter, W: 2 * rOuter, H: 2 * rOuter}
			if pressed {
				ring := rOuter * 1.45
				p.Stroke(ui.Rect{X: cx - ring, Y: cy - ring, W: 2 * ring, H: 2 * ring}, pal.honey, ring, max(1.5, scale))
			}
			p.Fill(outer, t.Accent, rOuter)
			p.Stroke(outer, white, rOuter, max(1.5, float32(math.Round(float64(rOuter/4)))))
		}
	})
}

// 编码线程与窗口共享解码图像；录制标记只落在录屏的副本上。
func (m *androidTouchMark) recordFrame(src *image.RGBA) *image.RGBA {
	b := src.Bounds()
	if b.Size() != m.size {
		return src
	}
	out := image.NewRGBA(b)
	draw.Draw(out, b, src, b.Min, draw.Src)
	r := m.radius()
	inner := (r - max(1, r/5)) * (r - max(1, r/5))
	stampDot := func(pt image.Point) {
		for y := max(0, pt.Y-r); y <= min(b.Dy()-1, pt.Y+r); y++ {
			for x := max(0, pt.X-r); x <= min(b.Dx()-1, pt.X+r); x++ {
				dx, dy := x-pt.X, y-pt.Y
				d := dx*dx + dy*dy
				if d > r*r {
					continue
				}
				i := out.PixOffset(b.Min.X+x, b.Min.Y+y)
				for j := range 3 {
					if d >= inner {
						out.Pix[i+j] = 255
					} else {
						out.Pix[i+j] = uint8(int(out.Pix[i+j]) * 5 / 8)
					}
				}
			}
		}
	}
	stampDot(m.point)
	for _, pt := range m.extra {
		stampDot(pt)
	}
	return out
}

func (a *app) androidTouchFeedbackMenu(m *popMenu, s *androidMirrorStream, l locales.Messages, enabled bool) {
	m.Submenu(l.AndroidToolsTouches(), func(menu *popMenu) {
		for index, label := range []string{l.AndroidFeedbackAlways(), l.AndroidFeedbackRecord(), l.AndroidFeedbackOff()} {
			if menu.Item(label).Checked(int(s.feedback.Load()) == index).Chosen() {
				pref := a.state.AndroidMirrors[s.deviceID]
				pref.Feedback = &index
				a.saveAndroidPreference(s.deviceID, pref)
				s.feedback.Store(int32(index))
				s.touchMark.Store(nil)
			}
		}
		menu.Separator()
		if menu.Item(l.AndroidFeedbackSystem()).Disabled(!enabled).Chosen() {
			a.openDeviceTool(s, "touch")
		}
	})
}
