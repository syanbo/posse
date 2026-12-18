package kubai_test

import (
	"image"
	"image/color"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/kubai087/kubai-icons/packages/mygo/kubai"
	"github.com/kubai087/kubai-icons/packages/mygo/line"
)

func hasNonBgPixel(img *image.RGBA, bg color.RGBA) bool {
	if img == nil {
		return false
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y += 2 {
		for x := b.Min.X; x < b.Max.X; x += 2 {
			c := img.RGBAAt(x, y)
			if c != bg && c.A > 0 {
				return true
			}
		}
	}
	return false
}

func TestMyGoV1AutoPruneAfterHoverMotion(t *testing.T) {
	ic := kubai.CalendarDaysCheck()
	ic.PruneTransient()
	var hovered bool
	var iconEl ui.Element
	bg := style.Hex("#FFFFFF")

	tt := ui.NewTesterWith(func() {
		ui.Box().Style(style.Width(120), style.Height(120), style.Background(bg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			iconEl = ic.View(kubai.Options{
				Size:        48,
				Color:       style.Palette.Accent,
				HoveredFunc: func() bool { return hovered },
			})
		})
	}, 120, 120, ui.TesterOptions{
		Now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	})
	defer tt.Close()

	tt.SetScale(2)
	tt.Advance(20 * time.Millisecond)
	if !hasNonBgPixel(tt.Image(), color.RGBA{255, 255, 255, 255}) {
		t.Fatal("expected icon pixels to be drawn on first resting frame")
	}

	// 触发悬停并推进到动画中途（~180ms），应产生中间帧位图且无需任何 time.Sleep。
	hovered = true
	iconEl.Repaint()
	for range 4 {
		tt.Advance(45 * time.Millisecond)
	}
	if mid := ic.TransientCount(); mid == 0 {
		t.Fatal("expected intermediate animation bitmaps during hover motion")
	}

	// 继续推进直到 460ms 动画结束，自动清理应将所有中间帧归零。
	for range 12 {
		tt.Advance(45 * time.Millisecond)
	}
	if end := ic.TransientCount(); end != 0 {
		t.Fatalf("expected all transient bitmaps pruned after motion, got %d", end)
	}
}

func TestMyGoV1UnmountMidMotionPrunesTransient(t *testing.T) {
	ic := kubai.BotSparkle()
	ic.PruneTransient()
	show := ui.NewSignal(true)
	var hovered bool
	var iconEl ui.Element

	tt := ui.NewTesterWith(func() {
		ui.DynamicOn(func() bool { return show.Get() }, func(visible bool) {
			if !visible {
				return
			}
			ui.Box().Style(style.Width(120), style.Height(120), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				iconEl = ic.View(kubai.Options{
					Size:        48,
					Color:       style.Palette.Accent,
					HoveredFunc: func() bool { return hovered },
				})
			})
		})
	}, 120, 120, ui.TesterOptions{
		Now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	})
	defer tt.Close()

	tt.SetScale(2)
	tt.Advance(20 * time.Millisecond)

	hovered = true
	iconEl.Repaint()
	for range 4 {
		tt.Advance(45 * time.Millisecond)
	}
	if ic.TransientCount() == 0 {
		t.Fatal("expected transient bitmaps mid-motion")
	}

	// 动画未结束即卸载组件，OnCleanup 应立即释放中间帧。
	show.Set(false)
	tt.Frame()
	if end := ic.TransientCount(); end != 0 {
		t.Fatalf("expected transient bitmaps pruned on mid-motion unmount, got %d", end)
	}
}

func TestLineDuoDarkThemeAndMountedHoveredNoReplay(t *testing.T) {
	// 1. 深色主题下 LineDuo 次层色不应比主描边更亮（防止向 #FFFFFF 混色明度反转）。
	darkBg := style.Hex("#20201E")
	ink := style.Hex("#B4B2AC") // 最大通道 180
	tt := ui.NewTesterWith(func() {
		th := *ui.DarkTheme()
		th.Dark = true
		th.Background = darkBg
		th.Text = style.Hex("#ECEBE8")
		th.TextMuted = ink
		ui.Current().SetTheme(&th)
		ui.Box().Style(style.Width(64), style.Height(64), style.Background(darkBg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			line.Settings().View(line.Options{
				Size:        24,
				Color:       style.Palette.TextMuted,
				Variant:     line.LineDuo,
				StrokeWidth: 1.6,
				Still:       true,
			})
		})
	}, 64, 64, ui.TesterOptions{
		Dark: true,
		Now:  time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	})
	defer tt.Close()

	tt.SetScale(2)
	tt.Advance(20 * time.Millisecond)
	img := tt.Image()
	if !hasNonBgPixel(img, color.RGBA{0x20, 0x20, 0x1E, 0xFF}) {
		t.Fatal("expected dark LineDuo icon pixels to be drawn")
	}
	// 所有绘制像素亮度不应明显高于主描边 #B4B2AC (R=180)，若向纯白混色会出现 ~224 的高亮像素。
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			c := img.RGBAAt(x, y)
			if int(c.R) > 192 || int(c.G) > 192 || int(c.B) > 192 {
				t.Fatalf("unexpected over-bright pixel %+v in dark LineDuo icon (inverted mix toward white)", c)
			}
		}
	}

	// 2. 挂载时已处于悬停态（模拟父视图重建），首帧应直接落在终态而不触发重播动画。
	tt2 := ui.NewTesterWith(func() {
		ui.Box().Style(style.Width(64), style.Height(64), style.Background(style.Hex("#FFFFFF")), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			line.Bell().View(line.Options{
				Size:        24,
				Color:       style.Palette.Accent,
				Variant:     line.LineDuo,
				StrokeWidth: 1.6,
				HoveredFunc: func() bool { return true },
				Still:       true,
			})
		})
	}, 64, 64, ui.TesterOptions{
		Now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	})
	defer tt2.Close()

	tt2.SetScale(2)
	tt2.Advance(20 * time.Millisecond)
	img0 := tt2.Image()
	tt2.Advance(120 * time.Millisecond)
	img1 := tt2.Image()
	if string(img0.Pix) != string(img1.Pix) {
		t.Fatal("expected mounted-hovered flat icon to stay steady without replaying motion")
	}
}

func TestSVGResolvesThemedAccent(t *testing.T) {
	// 传主题色令牌 style.Palette.Accent 时，SVG 应解析为非纯黑的强调色。
	s1 := kubai.FolderOpen().SVG(kubai.Options{Color: style.Palette.Accent}, false)
	img1 := s1.Image(48, 48, nil)
	nonBlack := false
	for i := 0; i < len(img1.Pix); i += 4 {
		r, g, b, a := img1.Pix[i], img1.Pix[i+1], img1.Pix[i+2], img1.Pix[i+3]
		if a > 200 && (r > 40 || g > 40 || b > 40) && !(r == g && g == b) {
			nonBlack = true
			break
		}
	}
	if !nonBlack {
		t.Fatal("kubai.Icon.SVG rendered themed Accent as monochrome/black")
	}

	s2 := line.Settings().SVG(line.Options{Color: style.Palette.Accent, Variant: line.LineDuo}, false)
	img2 := s2.Image(48, 48, nil)
	nonBlack = false
	for i := 0; i < len(img2.Pix); i += 4 {
		r, g, b, a := img2.Pix[i], img2.Pix[i+1], img2.Pix[i+2], img2.Pix[i+3]
		if a > 200 && !(r == g && g == b) {
			nonBlack = true
			break
		}
	}
	if !nonBlack {
		t.Fatal("line.Icon.SVG rendered themed Accent as monochrome/black")
	}
}

func TestLineTriggerOneShotAndSurvivesRebuild(t *testing.T) {
	tr := &line.Trigger{}
	rev := ui.NewSignal(0)
	var hovered bool
	var iconEl ui.Element

	tt := ui.NewTesterWith(func() {
		ui.DynamicOn(func() int { return rev.Get() }, func(int) {
			ui.Box().Style(style.Width(64), style.Height(64), style.Background(style.Hex("#FFFFFF")), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				iconEl = line.Laptop().View(line.Options{
					Size:        24,
					Color:       style.Palette.Accent,
					Variant:     line.LineDuo,
					StrokeWidth: 1.6,
					Still:       true,
					HoveredFunc: func() bool { return hovered },
					Trigger:     tr,
				})
			})
		})
	}, 64, 64, ui.TesterOptions{
		Now: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	})
	defer tt.Close()
	tt.SetScale(2)
	tt.Advance(20 * time.Millisecond)

	// 1. 仅悬停不应播放动画（像素跨时间保持静止）。
	hovered = true
	iconEl.Repaint()
	tt.Advance(20 * time.Millisecond)
	hoverFrame0 := append([]byte(nil), tt.Image().Pix...)
	tt.Advance(140 * time.Millisecond)
	hoverFrame1 := tt.Image().Pix
	if string(hoverFrame0) != string(hoverFrame1) {
		t.Fatal("expected hover alone not to animate when Trigger is attached")
	}

	// 2. Fire() 后应播放动画，且中途强制重建 View 仍能无缝续播。
	tr.Fire()
	iconEl.Repaint()
	tt.Advance(60 * time.Millisecond)
	mid0 := append([]byte(nil), tt.Image().Pix...)
	rev.Set(1) // 强制重建 View
	tt.Advance(100 * time.Millisecond)
	mid1 := append([]byte(nil), tt.Image().Pix...)
	if string(mid0) == string(hoverFrame0) && string(mid1) == string(hoverFrame0) {
		t.Fatal("expected Trigger.Fire to animate line.Laptop across View rebuild")
	}

	// 3. 播满周期后彻底静止，再次重建 View 不应重播。
	for range 30 {
		tt.Advance(50 * time.Millisecond)
	}
	rev.Set(2)
	tt.Advance(40 * time.Millisecond)
	settled0 := append([]byte(nil), tt.Image().Pix...)
	tt.Advance(140 * time.Millisecond)
	settled1 := tt.Image().Pix
	if string(settled0) != string(settled1) {
		t.Fatal("expected triggered animation to settle and not replay after subsequent rebuild")
	}
}
