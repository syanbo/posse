package app

import (
	"cmp"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/mermaid/diagram"
	"posse/internal/plugin"
	"posse/internal/term"
	"posse/internal/vt"
	"posse/locales"
)

// 界面的取向和字号、字重、图标、间距、圆角、颜色、层级的规则见 docs/design.md；这里只定义取值，调用处只用名字。

var hover = ui.Animation{Duration: 120 * time.Millisecond}

// iconSize 是图标按钮和侧栏图标的字号，设置页可以换档（iconSizes，记在 ui.json）；
// 标签页里和侧栏行尾的状态小一号（smallIcon），按钮框比图标大 12（buttonBox）。
// 只在界面线程读写：控件函数大多拿不到 app，所以是包级变量。
var iconSize float32 = defaultIconSize

// uiSmooth 是界面文字用不用系统的字体平滑（ui.json 的 uiSmooth）。默认不用：平滑让深色底上的浅色字重一档，
// 参照的 Claude 桌面端是网页，也不平滑。
var uiSmooth bool

const defaultIconSize = 16

var iconSizes = []struct {
	size  float32
	label func(locales.Messages) string
}{{14, locales.Messages.SettingsIconSmall}, {16, locales.Messages.SettingsIconNormal}, {18, locales.Messages.SettingsIconLarge}}

// 图标只用这几档：文字旁的图标和那行字一样大（fsSmall、fsBody）；工具按钮、列表行首是 iconSize，
// 按钮框 buttonBox；列表行内、卡片和浮层里的紧凑按钮是 smallIcon 配 compactBox，标签和文件行里的小按钮是 miniBox；
// agent 色块另有多行列表用的 tileMedium 和大图 tileLarge。
// 文字旁的跟着界面字号，其余跟着设置里的图标大小，不写数字（视频上的播放键这种单独的大图标除外）。
func smallIcon() float32       { return iconSize - 2 }
func memberStackTile() float32 { return iconSize }
func buttonBox() float32       { return iconSize + 12 }
func compactBox() float32      { return iconSize + 8 }

// 全局导航保持窄栏，图标比普通工具按钮大一档。
func navigationWidth() float32             { return sz(41) }
func navigationBox() float32               { return sz(32) }
func navigationIcon() float32              { return iconSize + 4 }
func hostStatusDot() float32               { return sz(10) }
func hostStatusDotInner() float32          { return sz(6) }
func hostStatusDotInset() float32          { return -2 }
func hostStatusDotRing() float32           { return 2 }
func hostStatusDotStroke() float32         { return 1.5 }
func sidebarDefault() float32              { return sz(248) }
func sidebarMin() float32                  { return sz(224) }
func sidebarMax() float32                  { return sz(420) }
func discHeaderMetaMin() float32           { return sz(160) }
func sshAuthWidth() float32                { return sz(420) }
func hostDialogWidth() float32             { return sz(460) }
func hostStatusCardMinWidth() float32      { return sz(216) }
func hostChipNameMax() float32             { return sz(160) }
func devicePanelWidth() float32            { return sz(310) }
func deviceDockDefault() float32           { return sz(360) }
func deviceDockMin() float32               { return sz(280) }
func deviceDockMax() float32               { return sz(560) }
func targetDirectoryWidth() float32        { return sz(520) }
func targetDirectoryHeight() float32       { return sz(260) }
func targetDirectoryFooterHeight() float32 { return sz(30) + 2*focusRing }
func pinnedRowHeight() float32             { return sz(32) }
func historyPreviewHeight() float32        { return sz(32) }
func webDrawerDefault() float32            { return sz(220) }
func webDrawerMin() float32                { return sz(130) }
func webDrawerMax() float32                { return sz(460) }
func webFindInputWidth() float32           { return sz(200) }
func webProgressBarHeight() float32        { return 2 }
func screenSaverPanelWidth() float32       { return sz(480) }
func screenSaverPanelHeight() float32      { return sz(240) }
func screenSaverTopSlotHeight() float32    { return sz(112) }
func screenSaverActionSlotHeight() float32 { return sz(76) }
func screenSaverSlotGap() float32          { return sz(12) }
func screenSaverDotPitch() float32         { return sz(10) }
func screenSaverDotSize() float32          { return sz(7) }
func screenSaverDotRadius() float32        { return sz(1.5) }
func screenSaverDotGlowBlur() float32      { return sz(5) }
func updateDotPitch() float32              { return sz(7) }
func updateDotSize() float32               { return sz(4.5) }
func updateProgressHeadMinHeight() float32 { return sz(20) }
func updateProgressFootMinHeight() float32 { return sz(18) }
func updateDotMatrixHeight() float32 {
	return float32(updateDotRows-1)*updateDotPitch() + updateDotSize()
}

const updateDotRows = 3

// paintScreenSaverDot 按亮度（0..1）绘制屏保点阵的单颗 LED 方点：暗底格、随亮度缩放的柔光、主体与高光核心。
func paintScreenSaverDot(p *ui.Painter, cell ui.Rect, radius, blur, light float32) {
	p.Fill(cell, screenSaverDotOff, radius)
	if light <= 0.004 {
		return
	}
	light = min(light, 1)
	p.Shadow(cell, radius, 0, 0, blur, 0, screenSaverDotGlow.Alpha(light))
	p.Fill(cell, screenSaverDotOn.Alpha(light), radius)
	if light > 0.62 {
		core := (light - 0.62) / 0.38
		p.Fill(cell, screenSaverDotCore.Alpha(core*0.28), radius)
	}
}

// paintUpdateProgressDot 按亮度（0..1）绘制设置页更新进度点阵的单颗圆点（Charging 风格：暗底点阵、双层柔光与亮核）。
func paintUpdateProgressDot(p *ui.Painter, cell ui.Rect, radius, pitch float32, dark bool, accent ui.Color, light float32) {
	floorAlpha := float32(0.14)
	if dark {
		floorAlpha = 0.16
	}
	p.Fill(cell, accent.Alpha(floorAlpha), radius)
	if light <= 0.004 {
		return
	}
	light = min(light, 1)
	if dark {
		p.Shadow(cell, radius, 0, 0, pitch*1.0, 0, accent.Alpha(0.28*light))
		p.Shadow(cell, radius, 0, 0, pitch*0.4, 0, accent.Alpha(0.55*light))
	} else {
		p.Shadow(cell, radius, 0, 0, pitch*0.35, 0, accent.Alpha(0.22*light))
	}
	p.Fill(cell, accent.Alpha(light), radius)
	if light > 0.62 {
		core := (light - 0.62) / 0.38
		if dark {
			p.Fill(cell, white.Alpha(core*0.32), radius)
		} else {
			p.Fill(cell, accent.Mix(black, 0.25).Alpha(core*0.22), radius)
		}
	}
}
func screenSaverInputWidth() float32 { return sz(228) }
func screenSaverPillHeight() float32 { return sz(34) }
func screenSaverSubmitBox() float32  { return sz(22) }
func screenSaverHintHeight() float32 { return sz(20) }
func screenSaverLockIcon() float32   { return sz(20) }

const (
	settingsWindowWidth     = 880
	settingsWindowHeight    = 650
	settingsWindowMinWidth  = 720
	settingsWindowMinHeight = 520
)

func settingsSidebarWidth() float32         { return sz(220) }
func settingsHeaderHeight() float32         { return sz(48) }
func settingsHeroBadgeSize() float32        { return sz(30) }
func settingsServiceDotSize() float32       { return sz(6) }
func settingsSchemeThumbHeight() float32    { return sz(74) }
func settingsSwatchHeight() float32         { return sz(58) }
func settingsRowMinHeight() float32         { return sz(42) }
func settingsPresetHeadHeight() float32     { return sz(18) }
func settingsContentMaxWidth() float32      { return 660 }
func themeEditorModalWidth() float32        { return sz(680) }
func themeEditorBadgeSize() float32         { return sz(32) }
func themeEditorNameHeight() float32        { return sz(34) }
func themeEditorPillHeight() float32        { return sz(30) }
func themeEditorSwatchTopHeight() float32   { return sz(24) }
func themeEditorSwatchInputHeight() float32 { return sz(22) }
func themeEditorPickerPadW() float32        { return sz(186) }
func themeEditorPickerPadH() float32        { return sz(82) }
func themeEditorSliderTrackH() float32      { return sz(8) }
func themeEditorSliderBoxH() float32        { return sz(14) }
func themeEditorPreviewChipSize() float32   { return sz(18) }

// settingsGroupCard 是设置窗口 Grouped Form 的圆角分组容器，用 hairline 细线与底色分层。
func settingsGroupCard(c *ui.Context) ui.Element {
	p := colors(c.Theme())
	return ui.Column(c).Background(p.card).Radius(rCard).Border(hairline, p.line)
}

// settingsServiceHeroRow 渲染设置窗口侧栏顶部「Posse 服务」摘要卡的悬停与选中态：
// 选中态采用强调色淡底 + 极细强调内描边，不借用 mygo Selected() 以免把字色覆成 AccentText。
func settingsServiceHeroRow(c *ui.Context, row ui.Element, selected bool) ui.Element {
	t, p := c.Theme(), colors(c.Theme())
	row.Background(selectedColor(c, row, selected))
	still := c.Preferences().ReduceMotion
	selTarget := float32(0)
	if selected {
		selTarget = 1
	}
	sel := selTarget
	if !still {
		sel = row.AnimateTo("hero-sel", selTarget, hover)
	}
	strokeAlpha := float32(0.24)
	if t.Dark {
		strokeAlpha = 0.34
	}
	strokeCol := t.Accent.Alpha(strokeAlpha * sel)
	idleLine := p.line.Alpha(0.55)
	hovered := row.Hovered()
	return row.DrawOver(func(painter *ui.Painter, r ui.Rect) {
		if sel > 0.01 {
			painter.Stroke(r, strokeCol, rControl, hairline)
		} else if hovered {
			painter.Stroke(r, idleLine, rControl, hairline)
		}
	})
}

// settingsServiceSubColor 返回「Posse 服务」侧栏副标题字色：选中态略提亮，保证在淡强调底上清晰可读。
func settingsServiceSubColor(c *ui.Context, selected bool) ui.Color {
	t := c.Theme()
	if selected {
		return t.Text.Alpha(0.75)
	}
	return t.TextMuted
}

// settingsHistoryPill 是设置窗口顶栏的 < | > 历史导航胶囊。
func settingsHistoryPill(c *ui.Context) ui.Element {
	p := colors(c.Theme())
	h := buttonBox()
	return ui.Row(c).Height(h).Radius(full(h)).Background(p.fill).Border(hairline, p.line).AlignItems(ui.Center).Shrink(0)
}

// settingsSelectRing 给外观缩略图和主题色板卡画选中与悬停交互：
// 参考 Mayoi 的选中手感——悬停微亮描边与轻抬、选中态 2pt 强调描边 + 柔光 + 右上角弹出式圆形勾选徽标（✓）。
func settingsSelectRing(c *ui.Context, e ui.Element, selected bool) ui.Element {
	t, p := c.Theme(), colors(c.Theme())
	still := c.Preferences().ReduceMotion
	hovTarget := float32(0)
	if !selected && e.Hovered() {
		hovTarget = 1
	}
	selTarget := float32(0)
	if selected {
		selTarget = 1
	}
	hov := hovTarget
	sel := selTarget
	if !still {
		hov = e.AnimateTo("ring-hov", hovTarget, hover)
		sel = e.AnimateTo("ring-sel", selTarget, ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut})
	}
	if hov > 0.01 && !selected {
		e.Transform(ui.Translation(0, -1*hov))
	}
	borderCol := p.line.Mix(t.TextMuted.Alpha(0.45), hov)
	accent := t.Accent
	accentText := t.AccentText
	cardBg := p.card
	glowCol := t.Accent.Alpha(0.28 * sel)
	return e.DrawOver(func(painter *ui.Painter, r ui.Rect) {
		if sel > 0.01 {
			painter.Shadow(r, rControl, 0, 0, 8, 0, glowCol)
			// MyGo 的 Painter.Stroke 按 border-box 从外缘向内描边，直接传 r 避免外侧露出底色白边。
			painter.Stroke(r, borderCol.Mix(accent, sel), rControl, hairline+(2-hairline)*sel)
		} else {
			painter.Stroke(r, borderCol, rControl, hairline)
		}
		if sel > 0.05 {
			// 右上角圆形强调色勾选徽标（✓），外圈用 p.card 抠边与描边利落分层，按界面字号等比缩放。
			baseR := sz(7.5)
			rad := baseR * (0.65 + 0.35*sel)
			cx := r.X + r.W - sz(2)
			cy := r.Y + sz(2)
			cutoutR := rad + sz(1.5)
			painter.Fill(ui.Rect{X: cx - cutoutR, Y: cy - cutoutR, W: cutoutR * 2, H: cutoutR * 2}, cardBg, cutoutR)
			painter.Fill(ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}, accent.Alpha(sel), rad)
			var check ui.Path
			s := rad / 7.5
			check.MoveTo(cx-3.1*s, cy+0.1*s)
			check.LineTo(cx-0.8*s, cy+2.4*s)
			check.LineTo(cx+3.4*s, cy-2.1*s)
			painter.StrokePath(&check, 1.6*s, accentText.Alpha(sel))
		}
	})
}

// paintSchemeThumb 绘制外观设置中「跟随系统 / 浅色 / 深色」的迷你窗口缩略图，
// 使用当前生效的浅/深色主题底色，让用户直观看到切换后的窗口外观。
func paintSchemeThumb(p *ui.Painter, r ui.Rect, mode string, accent ui.Color, selected bool) {
	s := currentThemeSet()
	// 选中态外圈有 2pt 不透明强调描边，内容裁剪内缩 0.5pt 消除高分屏浅色底在深色背景下的外缘抗锯齿白边。
	clipR, clipRad := r, float32(rControl)
	if selected {
		clipR = ui.Rect{X: r.X + 0.5, Y: r.Y + 0.5, W: r.W - 1, H: r.H - 1}
		clipRad = rControl - 0.5
	}
	drawHalf := func(clip ui.Rect, dark bool) {
		p.Clip(clip, 0, func() {
			bg := s.palLight.canvas
			side := s.palLight.side
			cardBg := s.palLight.card
			bar := s.light.Text.Alpha(0.22)
			line := s.palLight.line
			acc := s.light.Accent
			if dark {
				bg = s.palDark.canvas
				side = s.palDark.side
				cardBg = s.palDark.card
				bar = s.dark.Text.Alpha(0.24)
				line = s.palDark.line
				acc = s.dark.Accent
			}
			if accent.A > 0 {
				acc = accent
			}
			p.Fill(clipR, bg, clipRad)
			sideW := r.W * 0.31
			p.Fill(ui.Rect{X: r.X, Y: r.Y, W: sideW, H: r.H}, side, 0)
			p.Fill(ui.Rect{X: r.X + sideW, Y: r.Y, W: hairline, H: r.H}, line, 0)
			// 迷你红绿灯
			dotR := float32(2.2)
			tlColors := []ui.Color{ui.Hex("#FF5F57"), ui.Hex("#FEBC2E"), ui.Hex("#28C840")}
			for i, col := range tlColors {
				p.Fill(ui.Rect{X: r.X + 6 + float32(i)*6.5, Y: r.Y + 7, W: dotR * 2, H: dotR * 2}, col, dotR)
			}
			// 迷你侧栏行
			for i, w := range []float32{0.62, 0.48, 0.56} {
				p.Fill(ui.Rect{X: r.X + 6, Y: r.Y + 18 + float32(i)*9, W: (sideW - 12) * w, H: 4}, bar, 2)
			}
			// 迷你卡片区
			bx := r.X + sideW + 7
			bw := r.W - sideW - 14
			p.Fill(ui.Rect{X: bx, Y: r.Y + 10, W: bw, H: r.H * 0.42}, cardBg, rSmall)
			p.Fill(ui.Rect{X: bx + 6, Y: r.Y + 16, W: bw * 0.42, H: 4.5}, acc, 2.25)
			p.Fill(ui.Rect{X: bx + 6, Y: r.Y + 25, W: bw * 0.72, H: 3.5}, bar, 1.75)
			p.Fill(ui.Rect{X: bx, Y: r.Y + 10 + r.H*0.42 + 6, W: bw, H: r.H * 0.28}, cardBg, rSmall)
			p.Fill(ui.Rect{X: bx + 6, Y: r.Y + 10 + r.H*0.42 + 12, W: bw * 0.54, H: 3.5}, bar, 1.75)
		})
	}
	p.Clip(clipR, clipRad, func() {
		switch mode {
		case "light":
			drawHalf(clipR, false)
		case "dark":
			drawHalf(clipR, true)
		default:
			splitX := r.X + r.W/2
			drawHalf(ui.Rect{X: clipR.X, Y: clipR.Y, W: splitX - clipR.X, H: clipR.H}, false)
			drawHalf(ui.Rect{X: splitX, Y: clipR.Y, W: clipR.X + clipR.W - splitX, H: clipR.H}, true)
		}
	})
}

// themeAccentPreset 是外观设置里可选的强调色微调预设，全部颜色集中在 style.go 定义。
type themeAccentPreset struct {
	hex   string
	color ui.Color
	label func(locales.Messages) string
}

var themeAccentPresets = []themeAccentPreset{
	{"#D97757", ui.Hex("#D97757"), locales.Messages.SettingsThemeAccentTerracotta},
	{"#2F81F7", ui.Hex("#2F81F7"), locales.Messages.SettingsThemeAccentBlue},
	{"#238656", ui.Hex("#238656"), locales.Messages.SettingsThemeAccentGreen},
	{"#8839EF", ui.Hex("#8839EF"), locales.Messages.SettingsThemeAccentPurple},
	{"#D99B26", ui.Hex("#D99B26"), locales.Messages.SettingsThemeAccentAmber},
	{"#D9468F", ui.Hex("#D9468F"), locales.Messages.SettingsThemeAccentRose},
}

// paintAccentDot 绘制外观设置的强调色圆点按钮，选中时画出同心外环。
func paintAccentDot(p *ui.Painter, r ui.Rect, fill, ring ui.Color, selected bool) {
	if selected {
		inset := float32(1)
		p.Stroke(ui.Rect{X: r.X + inset, Y: r.Y + inset, W: r.W - 2*inset, H: r.H - 2*inset}, ring, (r.W-2*inset)/2, 1.5)
		pad := float32(3.5)
		inner := ui.Rect{X: r.X + pad, Y: r.Y + pad, W: r.W - 2*pad, H: r.H - 2*pad}
		p.Fill(inner, fill, inner.W/2)
		return
	}
	pad := float32(2)
	inner := ui.Rect{X: r.X + pad, Y: r.Y + pad, W: r.W - 2*pad, H: r.H - 2*pad}
	p.Fill(inner, fill, inner.W/2)
}

// paintThemePickerDot 在快捷主题预览面板的行首绘制紧凑迷你色板（底色 + 3 颗主色点）。
func paintThemePickerDot(p *ui.Painter, r ui.Rect, bg, accent, c1, c2, border ui.Color) {
	p.Fill(r, bg, rRow)
	p.Stroke(r, border, rRow, hairline)
	dots := [3]ui.Color{accent, c1, c2}
	dotD := float32(7)
	gap := float32(3)
	totalW := dotD*3 + gap*2
	sx := r.X + (r.W-totalW)/2
	sy := r.Y + (r.H-dotD)/2
	for i, col := range dots {
		p.Fill(ui.Rect{X: sx + float32(i)*(dotD+gap), Y: sy, W: dotD, H: dotD}, col, dotD/2)
	}
}

// paintThemeSwatch 绘制外观设置中的主题色板卡（Aa + ~/ 强调胶囊 + 六色数据点）。
func paintThemeSwatch(p *ui.Painter, r ui.Rect, bg, fg, accent ui.Color, dots []ui.Color, selected bool) {
	fillR, fillRad := r, float32(rControl)
	if selected {
		fillR = ui.Rect{X: r.X + 0.5, Y: r.Y + 0.5, W: r.W - 1, H: r.H - 1}
		fillRad = rControl - 0.5
	}
	p.Fill(fillR, bg, fillRad)
	f := ui.Font{Size: fsBody, Weight: fwBold}
	g := ui.Shape("Aa", f)
	m := f.Metrics()
	p.Glyphs(g, r.X+10, r.Y+10+m.Ascent, fg)

	// 右上角 ~/ 提示符胶囊（微调距右/上边缘，与选中态右上角 ✓ 徽标留出呼吸间隙）
	pillW, pillH := sz(28), sz(16)
	pillR := ui.Rect{X: r.X + r.W - pillW - 11, Y: r.Y + 11, W: pillW, H: pillH}
	p.Fill(pillR, accent.Alpha(0.18), rSmall)
	mf := ui.Font{Family: monoFont, Size: fsSmall, Weight: fwMedium}
	mg := ui.Shape("~/", mf)
	mw, _ := p.MeasureText(0, ui.Span{Text: "~/", Font: monoFont, Size: fsSmall, Weight: fwMedium})
	mm := mf.Metrics()
	p.Glyphs(mg, pillR.X+(pillW-mw)/2, pillR.Y+(pillH-(mm.Ascent+mm.Descent))/2+mm.Ascent, accent)

	// 底部六颗数据色点
	shown := min(len(dots), 6)
	dotD := float32(8)
	gap := float32(4)
	startX := r.X + 10
	dotY := r.Y + r.H - dotD - 10
	for i := range shown {
		p.Fill(ui.Rect{X: startX + float32(i)*(dotD+gap), Y: dotY, W: dotD, H: dotD}, dots[i], dotD/2)
	}
}

// miniBox 是标签、文件行里的小按钮（关闭、继续），放 fsSmall 的图标。
func miniBox() float32 { return iconSize + 4 }

// tileMedium 是多行列表项（历史会话）行首的 agent 色块，tileLarge 是空状态、会话和任务详情页头上的大色块。
func tileMedium() float32 { return iconSize + 12 }
func tileLarge() float32  { return iconSize * 2.75 }

// 界面的字号和字重（设置 › 外观，ui.json 的 uiFontSize、uiWeight、uiBoldWeight），由 setUIType 从正文字号和
// 正文、粗体字重推出：字号相邻两档差 2，差得太少看不出层级；fwMedium 取正文和粗体中间。
// 和 iconSize 一样只在界面线程读写。
var (
	fsSmall float32 // 说明、计数、快捷键、路径、时间；正文里的等宽字也用它，等宽字自身显大
	fsBody  float32 // 正文、列表、按钮、输入框
	fsTitle float32 // 卡片、对话框标题
	fsPage  float32 // 页面标题、空状态
	fsCode  float32 // 作为一行主要内容的等宽字（分支名、版本号）：比正文小一号看起来才一样大

	fwBody, fwMedium, fwBold int
	fwClock                  = 300
)

const (
	defaultUIFontSize = 14
	minUIFontSize     = 12
	maxUIFontSize     = 18
	// rowBase 是行高、按钮高这些尺寸当初对着调的正文字号，sz 照它按比例放大缩小。
	rowBase = 13
)

func init() { setUIType(defaultUIFontSize, 0, 0) }

// setUIType 换界面的字号和字重；weight、bold 为 0 时用默认（同 weightsOf）。
func setUIType(size float32, weight, bold int) {
	fsBody = min(max(cmp.Or(size, defaultUIFontSize), minUIFontSize), maxUIFontSize)
	fsSmall, fsCode, fsTitle, fsPage = typeScale(fsBody)
	fwBody, fwBold = weightsOf(weight, bold)
	fwMedium = int(math.Round(float64(fwBody+fwBold)/200)) * 100
}

// typeScale 由正文字号推出说明文字、等宽字、卡片标题和页面标题的字号；界面和 Markdown 共用这套差值。
func typeScale(body float32) (small, code, title, page float32) {
	return body - 2, body - 1, body + 2, body + 4
}

// sz 是跟着界面字号缩放的尺寸：行、按钮、输入框的高度和文字旁的小图标写成 sz(26)，默认字号下比原来大一点，配得上大一号的字。
func sz(v float32) float32 { return float32(math.Round(float64(v * fsBody / rowBase))) }

// 间距只用 2、4、6、8、12、16、20、24、32 这几档（spaceScale），不跟着字号变。常用的组合：
// 上下叠放的两行字隔 2，一行里几项隔 8；列表行外边距 6、左右内边距 8；卡片内边距 cardPad，浮层菜单 6；
// 树每层缩进 treeIndent。
var spaceScale = []float32{0, 2, 4, 6, 8, 12, 16, 20, 24, 32}

const (
	cardPad       = 16
	pageGap       = 12 // 任务页的外边距、栏间距与卡片间距一致
	treeIndent    = 16
	hairline      = 0.5 // 分隔线的粗细：2 倍屏上一个物理像素，1pt 显粗；对齐时要让出它
	focusRing     = 1   // 聚焦框的粗细：要一眼看得见，不跟着分隔线变细
	dropMarkWidth = 1   // 拖动排序落点线的粗细，画在目标元素内边缘避免首尾行被折叠容器裁成半粗
	guideWidth    = 1   // 侧栏 worker 连线的粗细
	guideRoom     = 3   // 连线拐过来停在状态图形、agent 图标前留的空
	shadowDim     = 0.6 // 侧栏影子行（派到别的工作区的 worker）的不透明度
)

const hostLandingPad = 24

const (
	discContentInset = 12
	discMessagePadX  = 8
)

const (
	launchPanelPad          = 6
	launchModelGap          = 6
	launchModelPadX         = 6
	launchModelPadY         = 4
	launchModelCheckGap     = 4
	launchModelScrollGutter = 12
)

const (
	usageGroupGap       = 4
	usageGroupTopMargin = 4
	usageLinkGap        = 4
	usageLinkPadV       = 2
	usageLinkPadH       = 6
	usagePanelPadH      = 8
)

// planScrollMaxHeight 是套餐用量浮层列表区的最大高度，避免在最小窗口下把标题栏挤出视口。
func planScrollMaxHeight() float32 { return 360 }

// 圆角按角色分五档，嵌套时外圆角 = 内圆角 + 内边距（规则见 docs/design.md）。
const (
	rSmall    = 4  // 小标签、小芯片、勾选框、小按钮
	rRow      = 6  // 列表行、菜单行，放在内边距 6 的容器里的行
	rControl  = 8  // 按钮、输入框、文件标签、侧栏行、面板里的内嵌块
	rCard     = 12 // 卡片、浮层、磁贴、代码块
	rComposer = 16 // 发送输入区
)

// full 是高（或宽）为 h 的圆点、胶囊、圆形按钮的圆角。
func full(h float32) float32 { return h / 2 }

// palette 是在系统主题之外 Posse 自己的颜色。颜色只在这里和 posseTheme、agentIcon 里定义，别处用名字（docs/design.md）。
type palette struct {
	honey  ui.Color   // 等你处理
	sage   ui.Color   // 本轮完成、新增
	sky    ui.Color   // 信息：传入的提交、MCP
	side   ui.Color   // 侧栏、窗口底
	canvas ui.Color   // 主区域的底，卡片放在上面
	card   ui.Color   // 卡片，和主题的 Background、终端底色一致
	band   ui.Color   // 窗口主区域的顶栏、状态栏及内容区工具条
	raised ui.Color   // 浮层：比卡片再高一层
	code   ui.Color   // 代码块的底
	line   ui.Color   // 分隔线；深色下也是卡片、浮层的内高光
	guide  ui.Color   // 侧栏 worker 连线：分隔线叠在侧栏底上的不透明色，相邻两行的线接头处不叠深
	tint   ui.Color   // 选中项的底：强调色淡底（soft）
	mark   ui.Color   // 搜索命中的底
	markOn ui.Color   // 查找栏当前所在的那个命中
	wash   ui.Color   // 悬停的底
	fill   ui.Color   // 框里的次级按钮的底
	fillHi ui.Color   // 次级按钮悬停
	faint  ui.Color   // 最弱的文字：占位、禁用、不重要的计数
	shadow ui.Color   // 浮层、提示的投影
	scrim  ui.Color   // 压在图片、视频上的深色底
	data   []ui.Color // 数据色：提交图的线、分支比较的两边、用量的分类；依次取

	gitUntracked ui.Color // WebStorm themes/expUI/expUI_{dark,light}Scheme.xml 的 FILESTATUS_UNKNOWN
}

func colors(t *ui.Theme) palette {
	s := currentThemeSet()
	if t != nil && t.Dark {
		return s.palDark
	}
	return s.palLight
}

// 数据色依次是橙、蓝、绿、紫、金、青；浅色底上要深一档才看得清。
var (
	darkData  = []ui.Color{ui.Hex("#D97757"), ui.Hex("#7AA2F7"), ui.Hex("#5FBFA0"), ui.Hex("#B36AD9"), ui.Hex("#D9A441"), ui.Hex("#4BB3B3")}
	lightData = []ui.Color{ui.Hex("#C15F3C"), ui.Hex("#3B6FD9"), ui.Hex("#21866A"), ui.Hex("#8E4BB8"), ui.Hex("#A9771A"), ui.Hex("#2B8A8A")}
)

// derive 补上由别的颜色推出来的几项。
func (p palette) derive(t *ui.Theme) palette {
	p.sky = p.data[1]
	p.guide = p.line.Over(p.side)
	p.tint = soft(t, t.Accent)
	p.mark = p.honey.Alpha(0.28)
	p.markOn = p.honey.Alpha(0.65)
	return p
}

// soft 是某个语义色的淡底（选中、命中、提醒、出错的底），深色下浓一点才看得出。
func soft(t *ui.Theme, c ui.Color) ui.Color {
	if t.Dark {
		return c.Alpha(0.2)
	}
	return c.Alpha(0.12)
}

// dataColor 是第 i 个数据色，超出或负数时安全循环。
func dataColor(t *ui.Theme, i int) ui.Color {
	d := colors(t).data
	idx := i % len(d)
	if idx < 0 {
		idx += len(d)
	}
	return d[idx]
}

// mermaidStyle 是 Markdown 里 Mermaid 图的配色和字体：画在代码块的底上，节点是中性的次级填充，
// 强调色只给 Pele 拿来标重点的地方（关键路径、高亮）。Pele 要不透明的颜色，半透明的都先压到底色上。
func mermaidStyle(t *ui.Theme) diagram.Style {
	p := colors(t)
	flat := func(c ui.Color) ui.Color { return c.Over(p.code) }
	return diagram.Style{
		Bg: p.code, Fg: flat(t.Text), Muted: flat(t.TextMuted), Line: flat(t.TextMuted),
		Surface: flat(p.fill), SurfaceAlt: flat(p.fillHi), Border: flat(p.faint), Accent: flat(t.Accent), Danger: flat(t.Danger),
		Mono: monoFont, Weight: fwBody, BoldWeight: fwBold, MonoWeight: fwBody,
	}
}

// white、black 和 qrMuted 是不随主题变的颜色：品牌色块、勾选框里的对勾、二维码的白底及说明文字。
var (
	white                      = ui.Hex("#FFFFFF")
	black                      = ui.Hex("#000000")
	qrMuted                    = ui.Hex("#6B6966")
	screenSaverClockFg         = ui.Hex("#98989D")
	screenSaverDotOff          = ui.Hex("#17171B")
	screenSaverDotOn           = ui.Hex("#D4D4D8")
	screenSaverDotCore         = ui.Hex("#FFFFFF")
	screenSaverDotGlow         = ui.Hex("#FFFFFF1A")
	screenSaverHintFg          = ui.Hex("#71717A")
	screenSaverPillBg          = ui.Hex("#161618")
	screenSaverPillHoverBg     = ui.Hex("#202024")
	screenSaverPillBorder      = ui.Hex("#2A2A2E")
	screenSaverPillFocusBorder = ui.Hex("#45454B")
	screenSaverSubmitReadyBg   = ui.Hex("#D4D4D8")
	screenSaverSubmitHoverBg   = ui.Hex("#F4F4F5")
	screenSaverErrFg           = ui.Hex("#E57373")
	screenSaverErrBorder       = ui.Hex("#6E3232")
)

// resolvedThemeSet 是主线程渲染与后台轮询协程共享的不可变主题快照（经 atomic.Pointer 无锁读取）。
type resolvedThemeSet struct {
	light, dark         *ui.Theme
	palLight, palDark   palette
	termLight, termDark *terminal.Theme
	edLight, edDark     *editor.Theme
	winLight, winDark   term.Colors
	lightID, darkID     string
}

var activeThemes atomic.Pointer[resolvedThemeSet]

func init() {
	activeThemes.Store(buildThemeSet(nil, nil))
}

func currentThemeSet() *resolvedThemeSet {
	if s := activeThemes.Load(); s != nil {
		return s
	}
	s := buildThemeSet(nil, nil)
	activeThemes.Store(s)
	return s
}

// applyPluginThemeSet 原子切换生效的 L0 浅/深色主题（传 nil 回退对应内置默认主题），可选叠加强调色覆盖。
func applyPluginThemeSet(light, dark *plugin.ResolvedTheme, accentOverride ...string) *resolvedThemeSet {
	var accent string
	if len(accentOverride) > 0 {
		accent = strings.TrimSpace(accentOverride[0])
	}
	s := buildThemeSetWithAccent(light, dark, accent)
	activeThemes.Store(s)
	return s
}

func pluginColor(c plugin.RGBA) ui.Color {
	return ui.Color{R: c.R, G: c.G, B: c.B, A: c.A}
}

func buildThemeSet(customLight, customDark *plugin.ResolvedTheme) *resolvedThemeSet {
	return buildThemeSetWithAccent(customLight, customDark, "")
}

func buildThemeSetWithAccent(customLight, customDark *plugin.ResolvedTheme, accentOverride string) *resolvedThemeSet {
	applyAccent := func(dark bool, base *plugin.ResolvedTheme) *plugin.ResolvedTheme {
		if accentOverride == "" {
			return base
		}
		var cp plugin.ResolvedTheme
		if base != nil {
			cp = *base
		} else {
			cp = plugin.DefaultResolvedTheme(dark)
		}
		if !plugin.ApplyAccentOverride(&cp, accentOverride) {
			return base
		}
		return &cp
	}
	lt, lp, lterm, led, lwin := buildOneTheme(false, applyAccent(false, customLight))
	dt, dp, dterm, ded, dwin := buildOneTheme(true, applyAccent(true, customDark))
	var lid, did string
	if customLight != nil {
		lid = customLight.ID
	}
	if customDark != nil {
		did = customDark.ID
	}
	return &resolvedThemeSet{
		light: lt, dark: dt,
		palLight: lp, palDark: dp,
		termLight: lterm, termDark: dterm,
		edLight: led, edDark: ded,
		winLight: lwin, winDark: dwin,
		lightID: lid, darkID: did,
	}
}

func buildOneTheme(dark bool, custom *plugin.ResolvedTheme) (*ui.Theme, palette, *terminal.Theme, *editor.Theme, term.Colors) {
	if custom != nil && (custom.Dark || custom.AlwaysDark) {
		dark = true
	}
	var t *ui.Theme
	var p palette
	var tt *terminal.Theme
	var wc term.Colors
	rgb := func(c ui.Color) vt.RGB { return vt.RGB{R: c.R, G: c.G, B: c.B} }

	if custom == nil {
		if dark {
			t = ui.DarkTheme()
			t.Background = ui.Hex(term.DarkBackground)
			t.Surface, t.SurfaceHover, t.SurfacePressed = ui.Hex("#2A2A27"), ui.Hex("#31312E"), ui.Hex("#383835")
			t.Border = ui.Hex("#3A3936")
			t.Text, t.TextMuted = ui.Hex(term.DarkForeground), ui.Hex("#B4B2AC")
			t.Accent, t.AccentHover, t.AccentPressed = ui.Hex("#D97757"), ui.Hex("#E38C70"), ui.Hex("#C4643F")
			t.AccentText = pluginColor(plugin.DefaultResolvedTheme(true).UI.AccentText)
			t.Selection, t.Focus = ui.RGBA(217, 119, 87, 0.35), ui.RGBA(217, 119, 87, 0.6)
			p = palette{
				honey: ui.Hex("#F2AA2E"), sage: ui.Hex("#8DBB92"), gitUntracked: ui.Hex("#E88F89"),
				side: ui.Hex("#1C1C1B"), canvas: ui.Hex("#171716"), card: t.Background, band: ui.Hex("#1C1C1B"), raised: ui.Hex("#2A2A27"),
				code: ui.Hex("#141413"),
				line: ui.RGBA(255, 255, 255, 0.08), wash: ui.RGBA(255, 255, 255, 0.05),
				fill: ui.RGBA(255, 255, 255, 0.09), fillHi: ui.RGBA(255, 255, 255, 0.14), faint: ui.Hex("#7D7B76"),
				shadow: ui.RGBA(0, 0, 0, 0.35), scrim: ui.RGBA(0, 0, 0, 0.55),
				data: darkData,
			}
			tt = terminal.DarkTheme()
			for i := range 16 {
				c := ui.Hex(term.DarkPalette[i])
				tt.Palette[i] = c
				wc.Palette[i] = rgb(c)
			}
		} else {
			t = ui.LightTheme()
			t.Background = ui.Hex(term.LightBackground)
			t.Surface, t.SurfaceHover, t.SurfacePressed = ui.Hex("#F3F2EF"), ui.Hex("#ECEBE7"), ui.Hex("#E4E2DD")
			t.Border = ui.Hex("#DCDAD5")
			t.Text, t.TextMuted = ui.Hex(term.LightForeground), ui.Hex("#6B6966")
			t.Accent, t.AccentHover, t.AccentPressed = ui.Hex("#C15F3C"), ui.Hex("#AD5333"), ui.Hex("#98482B")
			t.Selection, t.Focus = ui.RGBA(193, 95, 60, 0.22), ui.RGBA(193, 95, 60, 0.5)
			p = palette{
				honey: ui.Hex("#B5700E"), sage: ui.Hex("#3E8A4C"), gitUntracked: ui.Hex("#B23247"),
				side: ui.Hex("#F8F7F5"), canvas: ui.Hex("#F4F3F0"), card: t.Background, band: ui.Hex("#F8F7F5"), raised: ui.Hex("#FFFFFF"),
				code: ui.Hex("#F5F4F1"),
				line: ui.RGBA(0, 0, 0, 0.08), wash: ui.RGBA(0, 0, 0, 0.04),
				fill: ui.RGBA(0, 0, 0, 0.06), fillHi: ui.RGBA(0, 0, 0, 0.1), faint: ui.Hex("#999793"),
				shadow: ui.RGBA(0, 0, 0, 0.08), scrim: ui.RGBA(0, 0, 0, 0.55),
				data: lightData,
			}
			tt = terminal.LightTheme()
			for i := range 16 {
				c := ui.Hex(term.LightPalette[i])
				tt.Palette[i] = c
				wc.Palette[i] = rgb(c)
			}
		}
		tt.Background, tt.Foreground = t.Background, t.Text
		tt.Cursor, tt.CursorText = t.Accent, t.Background
		tt.Selection = t.Selection
		wc.Background, wc.Foreground = rgb(tt.Background), rgb(tt.Foreground)
		wc.Cursor, wc.HasCursor = rgb(tt.Cursor), true
		p = p.derive(t)
		tt.Search, tt.SearchSelected = p.mark, p.markOn
		tt.SearchText, tt.SearchSelectedText = t.Text, t.Text
	} else {
		if dark {
			t = ui.DarkTheme()
			tt = terminal.DarkTheme()
		} else {
			t = ui.LightTheme()
			tt = terminal.LightTheme()
		}
		t.Background = pluginColor(custom.UI.Background)
		t.Surface = pluginColor(custom.UI.Surface)
		t.SurfaceHover = pluginColor(custom.UI.SurfaceHover)
		t.SurfacePressed = pluginColor(custom.UI.SurfacePress)
		t.Border = pluginColor(custom.UI.Border)
		t.Text = pluginColor(custom.UI.Text)
		t.TextMuted = pluginColor(custom.UI.TextMuted)
		t.Accent = pluginColor(custom.UI.Accent)
		t.AccentHover = pluginColor(custom.UI.AccentHover)
		t.AccentPressed = pluginColor(custom.UI.AccentPress)
		if custom.UI.AccentText.A > 0 {
			t.AccentText = pluginColor(custom.UI.AccentText)
		}
		t.Danger = pluginColor(custom.UI.Danger)
		t.Selection = pluginColor(custom.UI.Selection)
		t.Focus = pluginColor(custom.UI.Focus)

		dataSlice := make([]ui.Color, len(custom.Palette.Data))
		for i, dc := range custom.Palette.Data {
			dataSlice[i] = pluginColor(dc)
		}
		p = palette{
			honey: pluginColor(custom.Palette.Honey), sage: pluginColor(custom.Palette.Sage), gitUntracked: pluginColor(custom.Palette.GitUntracked),
			// 外框统一与顶栏/底栏同色，确保插件主题下左右侧栏与上下工具条不出现双色断层。
			side: pluginColor(custom.Palette.Band), canvas: pluginColor(custom.Palette.Canvas), card: pluginColor(custom.Palette.Card),
			band: pluginColor(custom.Palette.Band), raised: pluginColor(custom.Palette.Raised), code: pluginColor(custom.Palette.Code),
			line: pluginColor(custom.Palette.Line), wash: pluginColor(custom.Palette.Wash),
			fill: pluginColor(custom.Palette.Fill), fillHi: pluginColor(custom.Palette.FillHi), faint: pluginColor(custom.Palette.Faint),
			shadow: pluginColor(custom.Palette.Shadow), scrim: pluginColor(custom.Palette.Scrim),
			data: dataSlice,
		}
		p = p.derive(t)

		tt.Background = pluginColor(custom.Terminal.Background)
		tt.Foreground = pluginColor(custom.Terminal.Foreground)
		if custom.Terminal.Cursor.A > 0 {
			tt.Cursor = pluginColor(custom.Terminal.Cursor)
		} else {
			tt.Cursor = t.Accent
		}
		if custom.Terminal.CursorText.A > 0 {
			tt.CursorText = pluginColor(custom.Terminal.CursorText)
		} else {
			tt.CursorText = tt.Background
		}
		if custom.Terminal.Selection.A > 0 {
			tt.Selection = pluginColor(custom.Terminal.Selection)
		} else {
			tt.Selection = t.Selection
		}
		if custom.Terminal.SelectionText.A > 0 {
			tt.SelectionText = pluginColor(custom.Terminal.SelectionText)
		}
		wc.Background, wc.Foreground = rgb(tt.Background), rgb(tt.Foreground)
		wc.Cursor, wc.HasCursor = rgb(tt.Cursor), true
		for i := range 16 {
			c := pluginColor(custom.Terminal.Palette[i])
			tt.Palette[i] = c
			wc.Palette[i] = rgb(c)
		}
		tt.Search, tt.SearchSelected = p.mark, p.markOn
		tt.SearchText = t.Text
		tt.SearchSelectedText = pluginColor(custom.Palette.SearchText)
	}

	t.Radius = rControl
	// 失焦窗口保持主题色：避免多窗（如设备投屏/浮窗）并排时内置控件变灰而自绘侧栏与按钮仍为橙色
	t.InactiveAccent = t.Accent
	// 照 Orca：能点的地方是手形指针，拖动中是抓握的手
	t.PointerCursor = true
	t.FlatText, t.FontSize, t.FontWeight = !uiSmooth, fsBody, fwBody
	ed := buildEditorTheme(t, p, custom)
	return t, p, tt, ed, wc
}

// buildEditorTheme 根据当前窗口主题与可选主题语法色构造代码编辑器与 Diff 主题。
func buildEditorTheme(t *ui.Theme, p palette, custom *plugin.ResolvedTheme) *editor.Theme {
	ct := editor.DefaultTheme(t)
	ct.Background = t.Background
	ct.Text = t.Text
	ct.Cursor = t.Accent
	ct.Selection = t.Selection
	ct.InactiveSelection = t.Selection.Alpha(0.55)
	ct.Match = p.mark
	ct.CurrentMatch = p.markOn
	ct.Error = t.Danger
	ct.Warning = p.honey
	ct.Info = p.sky
	ct.Hint = t.TextMuted
	if custom == nil {
		return ct
	}
	ed := custom.Editor
	setTok := func(k editor.TokenKind, c plugin.RGBA) {
		if c.A > 0 {
			ct.Tokens[k].Color = pluginColor(c)
		}
	}
	setTok(editor.TokenKeyword, ed.Keyword)
	setTok(editor.TokenOperator, ed.Keyword)
	setTok(editor.TokenType, ed.Type)
	setTok(editor.TokenFunction, ed.Function)
	setTok(editor.TokenMeta, ed.Function)
	setTok(editor.TokenProperty, ed.Constant)
	setTok(editor.TokenConstant, ed.Constant)
	setTok(editor.TokenNumber, ed.Constant)
	setTok(editor.TokenAttribute, ed.Constant)
	setTok(editor.TokenString, ed.String)
	setTok(editor.TokenEscape, ed.Constant)
	setTok(editor.TokenRegexp, ed.Tag)
	setTok(editor.TokenTag, ed.Tag)
	setTok(editor.TokenComment, ed.Comment)
	setTok(editor.TokenHeading, ed.Constant)
	setTok(editor.TokenLink, ed.String)
	setTok(editor.TokenCode, ed.String)
	setTok(editor.TokenInserted, ed.Added)
	setTok(editor.TokenDeleted, ed.Deleted)
	setTok(editor.TokenInvalid, ed.Deleted)
	if ed.Added.A > 0 {
		ct.Added = pluginColor(ed.Added)
	}
	if ed.Deleted.A > 0 {
		ct.Deleted = pluginColor(ed.Deleted)
	}
	if ed.Modified.A > 0 {
		ct.Modified = pluginColor(ed.Modified)
	}
	return ct
}

// editorTheme 返回当前生效的深/浅色编辑器主题（含语法高亮与 Diff 增删色）。
func editorTheme(dark bool) *editor.Theme {
	s := currentThemeSet()
	if dark {
		return s.edDark
	}
	return s.edLight
}

// posseTheme 返回当前生效的深/浅色主题拷贝；卡片和终端一个颜色（Background）。
// 返回值拷贝以保证 activeThemes 快照完全不可变。
func posseTheme(dark bool) *ui.Theme {
	s := currentThemeSet()
	src := s.light
	if dark {
		src = s.dark
	}
	cp := *src
	cp.FlatText, cp.FontSize, cp.FontWeight = !uiSmooth, fsBody, fwBody
	return &cp
}

// terminalThemes 让终端底色跟着当前生效的 Posse 主题（含 L0 主题插件），而不是 mygo 默认底色。
func terminalThemes() (light, dark *terminal.Theme) {
	s := currentThemeSet()
	return s.termLight, s.termDark
}

// windowColors 是窗口终端在用的配色（前景、底色、16 色），报给常驻进程。
// 在后台轮询协程里调用，直接无锁读取不可变快照，不与主线程竞争。
func windowColors(dark bool) term.Colors {
	s := currentThemeSet()
	if dark {
		return s.winDark
	}
	return s.winLight
}

const (
	themeMaterialSolid  = ""
	themeMaterialGlass  = "glass"
	themeMaterialNative = "native"

	paneDensityCompact     = ""
	paneDensityComfortable = "comfortable"
)

// normalizeThemeMaterial 归一化窗口背景材质取值，未知值回退为默认纯色。
func normalizeThemeMaterial(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case themeMaterialGlass:
		return themeMaterialGlass
	case themeMaterialNative:
		return themeMaterialNative
	default:
		return themeMaterialSolid
	}
}

// normalizePaneDensity 归一化分栏与终端密度取值，未知值回退为默认紧凑模式。
func normalizePaneDensity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case paneDensityComfortable:
		return paneDensityComfortable
	default:
		return paneDensityCompact
	}
}

// chromeColors 按当前窗口材质与 Vibrancy 能力返回侧栏、工具条与画布背景色：
// 纯色或不支持材质的平台返回 100% 不透明原色；开启玻璃材质时降低外框不透明度以透出底层毛玻璃，
// 卡片、终端与代码编辑器始终保持不透明以确保阅读清晰度。
func chromeColors(c *ui.Context, mat string) (sideBg, bandBg, canvasBg ui.Color) {
	t := c.Theme()
	p := colors(t)
	m := normalizeThemeMaterial(mat)
	if !c.Vibrancy() || m == themeMaterialSolid {
		return p.side, p.band, p.canvas
	}
	switch m {
	case themeMaterialGlass:
		if t.Dark {
			return p.side.Alpha(0.68), p.band.Alpha(0.76), p.canvas.Alpha(0.84)
		}
		return p.side.Alpha(0.66), p.band.Alpha(0.76), p.canvas.Alpha(0.84)
	case themeMaterialNative:
		if t.Dark {
			return p.side.Alpha(0.48), p.band.Alpha(0.68), p.canvas.Alpha(0.82)
		}
		return p.side.Alpha(0.46), p.band.Alpha(0.66), p.canvas.Alpha(0.82)
	default:
		return p.side, p.band, p.canvas
	}
}

// vibrancyTintHex 返回当前主题侧栏底色的 #RRGGBB 字符串，供 Liquid Glass 着色同步。
func vibrancyTintHex(dark bool) string {
	s := currentThemeSet()
	bg := s.palLight.side
	if dark {
		bg = s.palDark.side
	}
	return fmt.Sprintf("#%02X%02X%02X", bg.R, bg.G, bg.B)
}

// inactivePaneDimColor 是分栏时压暗非聚焦窗格的柔和半透明幕布，向当前画布色自然收敛。
func inactivePaneDimColor(t *ui.Theme) ui.Color {
	p := colors(t)
	if t.Dark {
		return p.canvas.Alpha(0.28)
	}
	return p.canvas.Alpha(0.32)
}

// activePaneBorderColor 是舒展分栏模式下聚焦窗格的细强调边框色。
func activePaneBorderColor(t *ui.Theme) ui.Color {
	return t.Accent.Alpha(0.45)
}

// floating 是浮在内容上面的卡片（右侧面板、链接卡片、图片预览）：顶栏底色、描边和投影，位置由调用方定。
// 深色下不画白框，用 1px 内高光（像边缘接到顶光）配深而散的投影；浅色下是细外环加投影。
// 出现时淡入并从 97% 放大到原大（160ms，只播一次，之后不再请求帧）；自己带动画的调用方（右侧面板）
// 之后再设 Opacity、Transform 会盖掉这里的。
func floating(c *ui.Context, e ui.Element) ui.Element {
	k := e.Keyframes("pop-in", popInFrames)
	e.Radius(rCard).Background(colors(c.Theme()).raised).Opacity(k).Scale(0.97+0.03*k, 0.97+0.03*k)
	return elevFloat(c, e)
}

var popInFrames = []ui.Keyframe{{At: 0, Value: 0}, {At: 160 * time.Millisecond, Value: 1, Ease: ui.EaseOut}}

// fieldInput 是放在框里（浮层、对话框、卡片）的单行输入：填充底、不加框，聚焦时描焦点色。
// 返回里面的输入框，调用方照常问 Submitted、Changed、Shortcut。
func fieldInput(c *ui.Context, value *string, placeholder string) ui.Element {
	return fieldInputWidth(c, value, placeholder, 0)
}

// fieldInputWidth 是定宽的 fieldInput，放在一行里用；width 为 0 时随父容器。
// 所有输入框都是这一种样子（填充底、不画框，聚焦时一圈强调色），和标签改名的输入框一致，
// 不用 mygo 自带的 TextInput、TextArea（白底灰框、聚焦时整条强调色框）。
func fieldInputWidth(c *ui.Context, value *string, placeholder string, width float32) ui.Element {
	return fieldInputSized(c, value, placeholder, width, width)
}

// fieldInputSized 平时 width 宽，一行放不下时最窄缩到 minWidth，让同一行里的标题不被挤得折行。
func fieldInputSized(c *ui.Context, value *string, placeholder string, width, minWidth float32) ui.Element {
	in, _ := fieldBox(c, value, placeholder, width, minWidth, false, nil)
	return in
}

// clearableField 是有内容时尾部带清空按钮的 fieldInput（检索框）；cleared 报告这一帧点了清空，
// 值已经清掉、焦点放回输入框，调用方照按 Esc 清空那样处理。
func clearableField(c *ui.Context, value *string, placeholder string) (in ui.Element, cleared bool) {
	return fieldBox(c, value, placeholder, 0, 0, true, nil)
}

// searchField 是 clearableField 在 × 后面再放几个常驻的小按钮（检索框的大小写、正则、筛选），trailing 画它们。
func searchField(c *ui.Context, value *string, placeholder string, trailing func()) (in ui.Element, cleared bool) {
	return fieldBox(c, value, placeholder, 0, 0, true, trailing)
}

func fieldBox(c *ui.Context, value *string, placeholder string, width, minWidth float32, clearable bool, trailing func()) (ui.Element, bool) {
	t := c.Theme()
	box := ui.Row(c).Height(sz(30)).Padding(0, 12).Radius(rControl).Background(colors(t).fill).AlignItems(ui.Center)
	if clearable {
		// 清空按钮自带留白，右边距收窄，× 和左边的文字离边一样远
		box.Padding(0, 4, 0, 12).Gap(2)
	}
	if width > 0 {
		box.Width(width)
		if minWidth < width {
			box.Shrink(1).MinWidth(minWidth)
		} else {
			box.Shrink(0)
		}
	}
	var in ui.Element
	cleared := false
	box.Children(func() {
		in = ui.TextInputBase(c, value).Placeholder(placeholder).Label(placeholder).FontSize(fsBody).Grow(1).Shrink(1).MinWidth(0)
		if clearable && *value != "" && iconButtonSized(c.Key("field-clear"), iconClose, L(c).FieldClear(), compactBox(), smallIcon()).Shrink(0).Clicked() {
			*value = ""
			cleared = true
			in.Focus()
		}
		if trailing != nil {
			trailing()
		}
	})
	// 边框算在高度里。聚焦才加上时框会高 2px，包着它的对话框跟着居中，整块跳一下。
	fieldBorder(box, in.Focused(), colors(t).fill, t.Focus)
	return in, cleared
}

// fieldArea 是多行的 fieldInput，height 是文字区的高度。
func fieldArea(c *ui.Context, value *string, placeholder string, height float32) ui.Element {
	t := c.Theme()
	box := ui.Column(c).Padding(8, 12).Radius(rControl).Background(colors(t).fill)
	var in ui.Element
	box.Children(func() {
		in = ui.TextAreaBase(c, value).Placeholder(placeholder).Label(placeholder).FontSize(fsBody).Height(height)
	})
	fieldBorder(box, in.Focused(), colors(t).fill, t.Focus)
	return in
}

// fadeEdges 在可滚动列表的上下边各叠一条 24pt 的渐隐，提示那边还有内容；滚到头的那边不画。
// 在绘制时判断，滚动时不必重建界面也跟得上。bg 是列表所在的底色。
func fadeEdges(list ui.Element, s *ui.ListState, bg ui.Color) ui.Element {
	const h = 24
	return list.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if first, last := s.Visible(); last >= 0 && first > 0 {
			p.FillGradient(ui.Rect{X: r.X, Y: r.Y, W: r.W, H: h}, ui.LinearGradient{From: bg, To: bg.Alpha(0), Angle: 180}, 0)
		}
		if first, last := s.Visible(); last >= first && !s.AtEnd() {
			p.FillGradient(ui.Rect{X: r.X, Y: r.Y + r.H - h, W: r.W, H: h}, ui.LinearGradient{From: bg.Alpha(0), To: bg, Angle: 180}, 0)
		}
	})
}

// fadeHorizontalEdges 在横向滚动条（标签栏等）还有溢出内容的一侧叠一层缓动渐隐，
// 宽度随可滚余量平滑收放，避免标签在左缘或右侧按钮旁被硬截断。
func fadeHorizontalEdges(scroll ui.Element, s *ui.ScrollState, bg ui.Color) ui.Element {
	const (
		maxFade = 24
		eps     = 0.5
	)
	return scroll.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if s == nil || s.MaxX <= eps || r.W <= 0 || r.H <= 0 {
			return
		}
		capW := min(float32(maxFade), r.W/3)
		if s.X > eps {
			w := min(capW, s.X*1.5)
			p.FillGradient(ui.Rect{X: r.X, Y: r.Y, W: w, H: r.H}, ui.LinearGradient{
				Angle: 90,
				Stops: []ui.GradientStop{
					{Color: bg, At: 0},
					{Color: bg.Alpha(0.62), At: 0.35},
					{Color: bg.Alpha(0.2), At: 0.7},
					{Color: bg.Alpha(0), At: 1},
				},
			}, 0)
		}
		if rem := s.MaxX - s.X; rem > eps {
			w := min(capW, rem*1.5)
			p.FillGradient(ui.Rect{X: r.X + r.W - w, Y: r.Y, W: w, H: r.H}, ui.LinearGradient{
				Angle: 90,
				Stops: []ui.GradientStop{
					{Color: bg.Alpha(0), At: 0},
					{Color: bg.Alpha(0.2), At: 0.3},
					{Color: bg.Alpha(0.62), At: 0.65},
					{Color: bg, At: 1},
				},
			}, 0)
		}
	})
}

// fadeIn 从左到右由透明渐变到 bgs 依次叠起来的底色（半透明的底要先垫下面那层），给浮在文字上的按钮做渐隐。
// 先合成一个不透明色再画一层渐变：逐层各画一遍渐变时，中段底层已压暗、上层还没盖回来，会凹出一块暗色。
func fadeIn(p *ui.Painter, r ui.Rect, bgs ...ui.Color) {
	if len(bgs) == 0 {
		return
	}
	bg := bgs[0]
	for _, c := range bgs[1:] {
		bg = c.Over(bg)
	}
	p.FillGradient(r, ui.LinearGradient{From: bg.Alpha(0), To: bg, Angle: 90}, 0)
}

// 层级只有三档（docs/design.md），投影和描边都经这几个函数，别处不写 Shadow、InsetShadow。
// 深色下不画白框，用 1px 内高光（像边缘接到顶光）；浅色下是细外环加投影。

// elevCard 是卡片：不描边、不投影，靠和画布（canvas）的明度差分开。留着这个函数，卡片的层级规则只在一处。
func elevCard(c *ui.Context, e ui.Element) ui.Element { return e }

// elevFloat 是弹出来、盖在内容上面的东西：浮层和提示。只有它带投影，小而淡，够把它从底下分开就行。
func elevFloat(c *ui.Context, e ui.Element) ui.Element {
	p := colors(c.Theme())
	if c.Theme().Dark {
		return e.InsetShadow(0, 0, 0, hairline, p.line).Shadow(0, 6, 20, 0, p.shadow)
	}
	return e.Border(hairline, p.line).Shadow(0, 4, 16, 0, p.shadow)
}

// elevSheet 是从窗口底边升起的面板（Git 日志）：顶边一条线，不投影。
func elevSheet(c *ui.Context, e ui.Element) ui.Element {
	return e.BorderWidth(hairline, 0, 0, 0).BorderColor(colors(c.Theme()).line)
}

// hline、vline 是兄弟元素之间的分隔线；容器自己的上下左右边界用 BorderWidth(hairline, …)。
// 列表、菜单里两组之间的线左右缩 6、上下留 4（Margin(4, 6)），和列表行的外边距对齐。
func hline(c *ui.Context) ui.Element {
	return ui.Box(c).Height(hairline).Shrink(0).Background(colors(c.Theme()).line)
}

func vline(c *ui.Context) ui.Element {
	return ui.Box(c).Width(hairline).Shrink(0).Background(colors(c.Theme()).line)
}

// composer 是一体的输入区：圆角框里是输入，右下角是发送按钮，sendMessage 的键（⌘↩）也能发送；聚焦时描边换成焦点色。
// 它自己就是框，外面不再套卡片。返回这一帧是否要发送（内容不为空）。
func (a *app) composer(c *ui.Context, value *string, placeholder, verb string, multiline bool) bool {
	t := c.Theme()
	box := ui.Column(c).Radius(rComposer).Background(colors(t).card).Padding(12, 12, 12, 16).Gap(6)
	sent := false
	var in ui.Element
	box.Children(func() {
		if multiline {
			in = ui.TextAreaBase(c, value).Placeholder(placeholder).Label(placeholder).Height(sz(64)).FontSize(fsBody)
		} else {
			in = ui.TextInputBase(c, value).Placeholder(placeholder).Label(placeholder).FontSize(fsBody).Padding(4, 0)
			sent = in.Submitted()
			// 单行输入框自己不用 ↑↓，没人接时会落到页面上（任务页拿它换任务）：在框里打字时按到不该换走页面
			in.Shortcut(0, ui.KeyUp)
			in.Shortcut(0, ui.KeyDown)
		}
		// 中文输入法拼字时的回车是确认拼写，不是发送
		sent = (sent || a.pressedIn(in, "sendMessage")) && !in.Composing()
		ui.Row(c).Justify(ui.End).Children(func() {
			empty := strings.TrimSpace(*value) == ""
			if discSendButton(c, verb, a.withKey(verb, "sendMessage"), empty).Clicked() && !empty {
				sent = true
			}
		})
	})
	composerFocus(c, box, in.Focused())
	return sent && strings.TrimSpace(*value) != ""
}

// composerFocus 画独立发送框的聚焦描边。
func composerFocus(c *ui.Context, box ui.Element, focused bool) {
	t := c.Theme()
	if focused {
		// 外框和平时一样宽（不挤动内容），再往里描一圈，合起来是 focusRing
		box.Border(hairline, t.Focus).InsetShadow(0, 0, 0, focusRing-hairline, t.Focus)
	} else {
		// 平时画一圈和底同色、看不见的框，和聚焦时一样大
		elevCard(c, box).Border(hairline, colors(t).card)
	}
}

// discComposerSurface 是群聊底部圆角输入卡：深色用 raised 轻抬，浅色用 band 柔底，聚焦时等宽切换焦点色不挤动布局。
func discComposerSurface(c *ui.Context, box ui.Element, focused bool) {
	t, p := c.Theme(), colors(c.Theme())
	bg := p.band
	if t.Dark {
		bg = p.raised
	}
	box.Radius(rComposer).Background(bg)
	if focused {
		box.Border(hairline, t.Focus).InsetShadow(0, 0, 0, focusRing-hairline, t.Focus)
	} else {
		box.Border(hairline, p.line)
	}
}

// imageOutline 给图片加一层极淡的纯黑/纯白内描边，避免带色偏的中性灰让白底/黑底图边缘显脏。
func imageOutline(c *ui.Context, radius float32) ui.Element {
	stroke := black.Alpha(0.1)
	if c.Theme().Dark {
		stroke = white.Alpha(0.1)
	}
	return ui.Box(c).Absolute().Top(0).Right(0).Bottom(0).Left(0).Radius(radius).
		InsetShadow(0, 0, 0, hairline, stroke).PassThrough()
}

// unreadBadge 是侧栏与列表里统一的未读数字胶囊（等宽数字、强调色淡底，随字号撑开高度防大字裁切）。
func unreadBadge(c *ui.Context, n int) ui.Element {
	t := c.Theme()
	h := max(float32(16), sz(16))
	return ui.Box(c).MinHeight(h).MinWidth(h).Padding(0, 4).Radius(full(h)).Center().Shrink(0).
		Background(colors(t).tint).Children(func() {
		ui.Text(c, fmt.Sprint(n)).FontSize(fsSmall).FontWeight(fwMedium).FontFeatures("tnum").TextColor(t.Accent).SingleLine()
	})
}

// fieldBorder 画聚焦框。没聚焦时用和底一样的颜色，看着没有框，尺寸却和聚焦时相同。
func fieldBorder(box ui.Element, focused bool, fill, focus ui.Color) {
	color := fill
	if focused {
		color = focus
	}
	box.Border(focusRing, color)
}

// pendingLabel 是"待处理"三个字：界面上唯一用琥珀色的文字。
func pendingLabel(c *ui.Context) ui.Element {
	return ui.Text(c, L(c).TermPending()).FontSize(fsSmall).FontWeight(fwBold).TextColor(colors(c.Theme()).honey)
}

// doneLabel 是"已完成"三个字，和"待处理"一样是要你看一眼的状态，用强调色。
func doneLabel(c *ui.Context) ui.Element {
	return ui.Text(c, L(c).TermDone()).FontSize(fsSmall).FontWeight(fwBold).TextColor(c.Theme().Accent)
}

// isWorktree 报告工作区是不是 git worktree：posse 建的（worktree），或者从别处加进来的（attach 记成 folder，
// 但目录不是项目目录）。
func (a *app) isWorktree(w *workspace) bool {
	if w.Kind == "worktree" {
		return true
	}
	if w.Kind != "folder" {
		return false
	}
	ws := a.byProject[w.ProjectID]
	return len(ws) > 0 && ws[0].Kind == "main" && filepath.Clean(ws[0].Path) != filepath.Clean(w.Path)
}

// wsIcon 是侧栏、空工作区页里工作区的图标：草稿用写字笔，worktree（含加进来的）是分支，其余是文件夹。
func (a *app) wsIcon(w *workspace) *ui.SVG {
	if w != nil && (w.ID == chatVirtualID || a.isChat(w.ID)) {
		return iconScratch
	}
	if a.isWorktree(w) {
		return iconBranch
	}
	return iconFolder
}

// workspaceIcon 是工作区的图标：worktree 是分支，其余是文件夹。
func workspaceIcon(kind string) *ui.SVG {
	if kind == "worktree" {
		return iconBranch
	}
	return iconFolder
}

// markSpans 把 text 按 marks（markRanges 的结果）切成几段，命中的段铺上 mark 底色，其余沿用 base 的样式。
func markSpans(text string, marks [][2]int, base ui.Span, mark ui.Color) []ui.Span {
	out := make([]ui.Span, 0, 2*len(marks)+1)
	last := 0
	for _, m := range marks {
		s := base
		s.Text = text[last:m[0]]
		out = append(out, s)
		s.Text, s.Background = text[m[0]:m[1]], mark
		out = append(out, s)
		last = m[1]
	}
	base.Text = text[last:]
	return append(out, base)
}

// homeDir 是用户主目录，显示路径时每帧都要用，只取一次。
var homeDir, _ = os.UserHomeDir()

func shortPath(p string) string {
	if homeDir != "" && (p == homeDir || strings.HasPrefix(p, homeDir+"/")) {
		return "~" + p[len(homeDir):]
	}
	return p
}

// card 是放在画布上的一块内容。
func card(c *ui.Context) ui.Element {
	p := colors(c.Theme())
	return elevCard(c, ui.Column(c).Background(p.card).Radius(rCard))
}

// emptyCard 是页面没有内容时居中的说明卡片：只靠底色和画布分开，不描边。
func emptyCard(c *ui.Context) ui.Element {
	return ui.Column(c).Background(colors(c.Theme()).card).Radius(rCard)
}

// titleText 是页面、对话框和卡片的标题，用 fwBold 字重（跟着设置里的字重走）。
func titleText(c *ui.Context, text string, size float32) ui.Element {
	return ui.Text(c, text).FontSize(size).FontWeight(fwBold)
}

// cardTitle 是卡片里一节的标题。
func cardTitle(c *ui.Context, title string) ui.Element {
	return titleText(c, title, fsBody)
}

// band 是主区域顶上的一条栏：页面标题和操作，可以拖动窗口。
func (a *app) band(c *ui.Context, fn func()) ui.Element {
	p := colors(c.Theme())
	_, bandBg, _ := chromeColors(c, a.windowOwner().state.ThemeMaterial)
	return ui.Row(c).Height(titleHeight(c)).Shrink(0).Padding(0, 16, 0, 20+a.barInset(c)).Gap(8).Background(bandBg).
		BorderWidth(0, 0, hairline, 0).BorderColor(p.line).DragWindow().Children(fn)
}

// selectedBg 给列表里的一行加选中和悬停的底：选中是强调色淡底，不画竖条。
func selectedBg(c *ui.Context, row ui.Element, selected bool) ui.Element {
	return row.Background(selectedColor(c, row, selected))
}

// selectedColor 是 selectedBg 这一帧的底色（含动画），给要自己画底色的行用。
func selectedColor(c *ui.Context, row ui.Element, selected bool) ui.Color {
	p := colors(c.Theme())
	bg := ui.Transparent
	switch {
	case selected:
		bg = p.tint
	case row.Hovered():
		bg = p.wash
	}
	return row.AnimateColor("bg", bg, hover)
}

// sidebarCardColor 是侧栏群聊列表项的动态底色与对应不透明抠边色：
// 与侧栏项目、会话及归档项一致——静息透明无底色、悬停 wash、选中强调色淡底 tint。
func sidebarCardColor(c *ui.Context, row ui.Element, selected bool) (bg, ring ui.Color) {
	p := colors(c.Theme())
	bg = selectedColor(c, row, selected)
	return bg, bg.Over(p.side)
}

// memberAvatarStack 画 Orca 风格的叠放成员/角色头像组（图标尺寸与侧栏会话 iconSize 一致，最多展示 4 个，外圈抠边，超出显示 +N）。
func (a *app) memberAvatarStack(c *ui.Context, members []discMemberBrief, total int, ringBg ui.Color) {
	t, p := c.Theme(), colors(c.Theme())
	if len(members) == 0 {
		ui.Icon(c, iconDiscussion).FontSize(fsSmall).TextColor(p.faint).Shrink(0)
		return
	}
	const maxShown = 4
	shown := min(len(members), maxShown)
	tileSz := memberStackTile()
	ringPad := float32(1.5)
	outer := tileSz + 2*ringPad
	step := tileSz - 4
	stackW := outer + float32(shown-1)*step
	overflow := max(total, len(members)) - shown

	ui.Row(c).Gap(4).AlignItems(ui.Center).Shrink(0).Children(func() {
		ui.Box(c).Size(stackW, outer).Shrink(0).Children(func() {
			for i := range shown {
				mb := members[i]
				// 绑定全局角色或无引擎时画圆形角色头像与圆形外圈抠边；普通成员保留 Agent 色块
				useRole := mb.RoleID != "" || mb.Agent == ""
				outerRadius := outer * 0.3
				if useRole {
					outerRadius = full(outer)
				}
				// 按顺序向右错开叠放，外圈用 ringBg 抠边，头像紧挨也不糊成一团
				ui.Box(c.Key(fmt.Sprint("ms-", i, "-", mb.ID))).Absolute().Top(0).Left(float32(i)*step).
					Size(outer, outer).Radius(outerRadius).Background(ringBg).Center().Children(func() {
					if useRole {
						a.roleAvatarView(c, nil, mb.Avatar, mb.Name, mb.Color, tileSz, &ringBg)
					} else {
						agentIcon(c, mb.Agent, tileSz)
					}
				})
			}
		})
		if overflow > 0 {
			ui.Box(c).Height(tileSz).MinWidth(tileSz).Padding(0, 4).Radius(full(tileSz)).Background(p.fill).Center().Shrink(0).Children(func() {
				ui.Text(c, fmt.Sprintf("+%d", overflow)).FontSize(fsSmall).FontFeatures("tnum").TextColor(t.TextMuted).SingleLine()
			})
		}
	})
}

// tile 是带底色的方形图标，用在卡片标题旁边。
func tile(c *ui.Context, icon *ui.SVG, size float32, bg, fg ui.Color) ui.Element {
	return ui.Box(c).Size(size, size).Radius(size * 0.26).Background(bg).Center().Shrink(0).Children(func() {
		ui.Icon(c, icon).FontSize(size * 0.52).TextColor(fg)
	})
}

// agentTile 是 agent 的色块图标。
func agentTile(c *ui.Context, agent string, size float32) ui.Element {
	return agentIcon(c, agent, size).Tooltip(agentTitle(agent))
}

const parkedTileOpacity = 0.55

// sessionAgentTile 同 agentTile；parked 时降低底层色块透明度，pinned 时在右上角叠图钉角标，
// lark 时在左下角叠白底官方三色飞书角标，外圈均用所在区域底色抠出细边。
func sessionAgentTile(c *ui.Context, agent string, size float32, pinned, parked, lark bool, ringBg ui.Color) ui.Element {
	return sessionTileWithBadges(c, size, pinned, parked, lark, ringBg, func() ui.Element {
		return agentTile(c, agent, size)
	})
}

// sessionTerminalTile 为终端渲染行首/标签图标：绑定全局角色时显示圆形角色头像，否则回退为引擎色块，统一叠加固定/休眠/飞书角标。
func (a *app) sessionTerminalTile(c *ui.Context, term terminalInfo, iconAgent string, size float32, pinned, parked, lark bool, ringBg ui.Color) ui.Element {
	if term.RoleID != "" {
		a.ensureRolesLoaded()
		if role := a.findGlobalRole(term.RoleID); role != nil {
			tip := role.Name
			if iconAgent != "" {
				tip = role.Name + " · " + agentTitle(iconAgent)
			}
			return sessionTileWithBadges(c, size, pinned, parked, lark, ringBg, func() ui.Element {
				return a.roleAvatar(c, *role, size).Tooltip(tip)
			})
		}
	}
	return sessionAgentTile(c, iconAgent, size, pinned, parked, lark, ringBg)
}

func sessionTileWithBadges(c *ui.Context, size float32, pinned, parked, lark bool, ringBg ui.Color, drawBase func() ui.Element) ui.Element {
	if !pinned && !parked && !lark {
		return drawBase()
	}
	t := c.Theme()
	wrap := ui.Box(c).Size(size, size).Shrink(0)
	wrap.Children(func() {
		base := drawBase()
		if parked {
			base.Opacity(parkedTileOpacity)
		}
		if pinned {
			// 右上角精致小圆底角标，外圈用所在区域底色抠出细边，避免与各家品牌色块混在一起。
			badge := min(max(float32(7), size*0.42), float32(16))
			ring := badge + 1.5
			offset := -ring * 0.26
			ui.Box(c).Absolute().Top(offset).Right(offset).Size(ring, ring).Radius(full(ring)).Background(ringBg).Center().PassThrough().Children(func() {
				ui.Box(c).Size(badge, badge).Radius(full(badge)).Background(t.Accent).Center().Children(func() {
					ui.Icon(c, iconPinBadge).FontSize(badge * 0.72).TextColor(t.AccentText)
				})
			})
		}
		if lark {
			// 左下角白底官方三色飞书角标，与右上角图钉成对角线排布，且不挤占右侧标题文字间距；浅底上加淡细边保持轮廓清晰。
			larkSize := min(max(float32(8), size*0.5), float32(16))
			larkRing := larkSize + 1.5
			larkOffset := -larkRing * 0.28
			glyph := larkSize * 0.76
			ui.Box(c).Absolute().Bottom(larkOffset).Left(larkOffset).Size(larkRing, larkRing).Radius(full(larkRing)).Background(ringBg).Center().PassThrough().Children(func() {
				dot := ui.Box(c).Size(larkSize, larkSize).Radius(full(larkSize)).Background(white).Center()
				if !t.Dark {
					dot.InsetShadow(0, 0, 0, hairline, black.Alpha(0.14))
				}
				dot.Children(func() {
					ui.Image(c, iconLarkBadge).Size(glyph, glyph).Fit(ui.Contain)
				})
			})
		}
	})
	return wrap
}

// larkIcon 按官方三色绘制飞书渠道图标，供群聊卡片等位置替代文字标签使用。
func larkIcon(c *ui.Context, size float32, label string) ui.Element {
	return ui.Image(c, iconLarkBadge).Size(size, size).Fit(ui.Contain).Shrink(0).Label(label).Tooltip(label)
}

// agentIcon 是不带悬停提示的 agentTile，用在旁边已经写着名字或用不着提示的地方。
func agentIcon(c *ui.Context, agent string, size float32) ui.Element {
	t := c.Theme()
	icon, bg, fg := iconTerminal, t.SurfacePressed, t.Text
	switch agent {
	case "claude":
		icon, bg, fg = iconClaude, ui.Hex("#D97757"), white
	case "codex":
		icon, bg, fg = iconCodex, white, black // ChatGPT 应用图标的白底黑标
	case "grok":
		icon, bg, fg = iconGrok, t.Text, t.Background
	case "antigravity":
		icon, bg, fg = iconAntigravity, ui.Hex("#4285F4"), white
	}
	e := tile(c, icon, size, bg, fg)
	if agent == "codex" {
		// 白底在浅色卡片上会融掉，描一圈细边
		e.InsetShadow(0, 0, 0, hairline, black.Alpha(0.12))
	}
	return e
}

// cjkLift 把按钮里的文字往上提：中文字形来自苹方回退，在系统字体的行框里偏低，按行框居中看起来下沉约 1pt。
const cjkLift = 1

// textButton 是次级按钮：无边框的填充底。它常放在卡片、对话框这些有框的容器里，再加框就是框里套框。
func textButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Height(sz(28)).Padding(0, 12).Radius(rControl).Label(label).Shrink(0)
	bg := colors(t).fill
	if b.Hovered() {
		bg = colors(t).fillHi
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Text(c, label).FontSize(fsBody).FontWeight(fwMedium).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// accentButton 是主按钮（mygo 的 PrimaryButton），上内边距少 cjkLift、下内边距多 cjkLift；一屏里只放一个。
// 禁用态统一退回中性填充底与弱字色，避免半透明强调色叠在深色底上变成暗底暗字。
func accentButton(c *ui.Context, label string) ui.Element {
	p := colors(c.Theme())
	return liftButton(c, ui.PrimaryButton(c, label)).Radius(rControl).DisabledStyle(p.fill, p.faint)
}

// compactButton 是放在 rCard 卡片或紧凑工具条里的次级按钮（高度 sz(24)、圆角 rRow 与外层 rCard 同心）。
func compactButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Height(sz(24)).Padding(0, 8).Radius(rRow).Label(label).Shrink(0)
	bg := colors(t).fill
	if b.Hovered() {
		bg = colors(t).fillHi
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// compactTintButton 是轻量强调的紧凑按钮（与 compactButton 同高同圆角，tint 淡底配强调色字）。
func compactTintButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	p := colors(t)
	b := ui.ButtonBase(c).Height(sz(24)).Padding(0, 8).Radius(rRow).Label(label).Shrink(0)
	bg := p.tint
	if b.Hovered() {
		if t.Dark {
			bg = t.Accent.Alpha(0.28)
		} else {
			bg = t.Accent.Alpha(0.18)
		}
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.Accent).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// compactDangerButton 是放在卡片里的紧凑危险按钮（用于权限审批「拒绝」等动作，红字配淡红底）。
func compactDangerButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Height(sz(24)).Padding(0, 8).Radius(rRow).Label(label).Shrink(0)
	bg := soft(t, t.Danger)
	if b.Hovered() {
		if t.Dark {
			bg = t.Danger.Alpha(0.28)
		} else {
			bg = t.Danger.Alpha(0.18)
		}
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).TextColor(t.Danger).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// compactIconButton 是带前置小图标的紧凑按钮（与 compactButton 同高同圆角，用于 "+ 新建" 等顶栏动作）。
func compactIconButton(c *ui.Context, ic *ui.SVG, label string) ui.Element {
	t := c.Theme()
	b := ui.ButtonBase(c).Height(sz(24)).Padding(0, 8, 0, 6).Gap(4).Radius(rRow).AlignItems(ui.Center).Label(label).Shrink(0)
	bg := colors(t).fill
	if b.Hovered() {
		bg = colors(t).fillHi
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Icon(c, ic).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// themeEditorRGBAFromHSV 将 HSV（h: 0..360, s: 0..1, v: 0..1）转换为不透明 RGBA。
func themeEditorRGBAFromHSV(h, s, v float64) plugin.RGBA {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	s = max(0, min(1, s))
	v = max(0, min(1, v))
	c := v * s
	x := c * (1 - math.Abs(math.Mod(h/60, 2)-1))
	m := v - c
	var r1, g1, b1 float64
	switch {
	case h < 60:
		r1, g1, b1 = c, x, 0
	case h < 120:
		r1, g1, b1 = x, c, 0
	case h < 180:
		r1, g1, b1 = 0, c, x
	case h < 240:
		r1, g1, b1 = 0, x, c
	case h < 300:
		r1, g1, b1 = x, 0, c
	default:
		r1, g1, b1 = c, 0, x
	}
	toByte := func(f float64) uint8 {
		n := math.Round((f + m) * 255)
		if n <= 0 {
			return 0
		}
		if n >= 255 {
			return 255
		}
		return uint8(n)
	}
	return plugin.RGBA{R: toByte(r1), G: toByte(g1), B: toByte(b1), A: 255}
}

// themeEditorHSVFromRGBA 将 RGBA 转换为 HSV（h: 0..360, s: 0..1, v: 0..1）。
func themeEditorHSVFromRGBA(c plugin.RGBA) (h, s, v float64) {
	r, g, b := float64(c.R)/255, float64(c.G)/255, float64(c.B)/255
	mx := max(r, max(g, b))
	mn := min(r, min(g, b))
	d := mx - mn
	v = mx
	if mx > 0 {
		s = d / mx
	}
	if d == 0 {
		return 0, s, v
	}
	switch mx {
	case r:
		h = 60 * math.Mod((g-b)/d, 6)
	case g:
		h = 60 * ((b-r)/d + 2)
	default:
		h = 60 * ((r-g)/d + 4)
	}
	if h < 0 {
		h += 360
	}
	return h, s, v
}

// themeEditorBadge 是主题编辑器顶栏左上角的调色板圆角徽标容器。
func themeEditorBadge(c *ui.Context) ui.Element {
	t, p := c.Theme(), colors(c.Theme())
	s := themeEditorBadgeSize()
	return ui.Box(c).Size(s, s).Radius(rControl).Background(p.tint).Border(hairline, t.Accent.Alpha(0.24)).Center().Shrink(0).Children(func() {
		ui.Icon(c, iconPalette).FontSize(navigationIcon()).TextColor(t.Accent)
	})
}

// themeEditorAppearancePill 是主题编辑器顶栏右侧的「浅色主题 / 深色主题」切换胶囊。
func themeEditorAppearancePill(c *ui.Context, ic *ui.SVG, label string) ui.Element {
	t, p := c.Theme(), colors(c.Theme())
	h := themeEditorPillHeight()
	pill := ui.ButtonBase(c).Height(h).Padding(0, 12).Gap(6).
		Radius(full(h)).Border(hairline, p.line).AlignItems(ui.Center).Label(label).Shrink(0)
	bg := p.card
	if t.Dark {
		bg = p.fill
	}
	if pill.Hovered() {
		bg = p.fillHi
	}
	pill.Background(pill.AnimateColor("bg", bg, hover))
	pill.Children(func() {
		ui.Icon(c, ic).FontSize(fsSmall).TextColor(t.TextMuted).Shrink(0)
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return pill
}

// themeEditorPreviewChip 是内嵌 HSV 选色面板标题行的当前颜色圆角方块预览。
func themeEditorPreviewChip(c *ui.Context, col plugin.RGBA) ui.Element {
	s := themeEditorPreviewChipSize()
	border := black.Alpha(0.14)
	if c.Theme().Dark {
		border = white.Alpha(0.18)
	}
	return ui.Box(c).Size(s, s).Radius(rRow).Background(pluginColor(col)).Border(hairline, border).Shrink(0)
}

// themeEditorSliderThumbRadius 返回水平色相/明度滑条圆滑块半径，供绘制与拖拽坐标换算保持一致。
func themeEditorSliderThumbRadius() float32 { return sz(6.5) }

// themeEditorNameBox 为主题编辑器顶部标题输入盒提供常规细框与聚焦柔光描边，避免聚焦时挤动内容。
func themeEditorNameBox(c *ui.Context, box ui.Element, focused bool) {
	t, p := c.Theme(), colors(c.Theme())
	if focused {
		box.Border(hairline, t.Focus).InsetShadow(0, 0, 0, focusRing-hairline, t.Focus).Shadow(0, 0, 6, 0, t.Focus.Alpha(0.28))
		return
	}
	box.Border(hairline, p.line)
}

// themeEditorSwatchCard 用 DrawOver 给主题编辑器单张 22 色卡画零抖动描边：
// 常规 1px 细线，悬停微亮，选中 1.8pt 强调描边+淡辉光，错误态危险红描边。
func themeEditorSwatchCard(c *ui.Context, card ui.Element, active, invalid bool) {
	t, p := c.Theme(), colors(c.Theme())
	still := c.Preferences().ReduceMotion
	hovTarget := float32(0)
	if !active && !invalid && card.Hovered() {
		hovTarget = 1
	}
	hov := hovTarget
	if !still {
		hov = card.AnimateTo("sw-hov", hovTarget, hover)
	}
	baseLine := p.line
	if t.Dark {
		baseLine = white.Alpha(0.12)
	} else {
		baseLine = black.Alpha(0.11)
	}
	borderCol := baseLine.Mix(t.TextMuted.Alpha(0.45), hov)
	accent := t.Accent
	danger := t.Danger
	card.DrawOver(func(painter *ui.Painter, r ui.Rect) {
		switch {
		case invalid:
			painter.Shadow(r, rRow, 0, 0, 5, 0, danger.Alpha(0.28))
			painter.Stroke(r, danger, rRow, 1.8)
		case active:
			painter.Shadow(r, rRow, 0, 0, 6, 0, accent.Alpha(0.28))
			painter.Stroke(r, accent, rRow, 1.8)
		default:
			painter.Stroke(r, borderCol, rRow, hairline)
		}
	})
}

// themeEditorSwatchDivider 是单张色卡内色块与十六进制区之间的极淡中性细线，
// 即使色块接近底色（如纯黑/纯白）也能保持干净边界。
func themeEditorSwatchDivider(c *ui.Context) ui.Element {
	col := black.Alpha(0.08)
	if c.Theme().Dark {
		col = white.Alpha(0.10)
	}
	return ui.Box(c).Height(hairline).Shrink(0).Background(col)
}

// pillButton 是主题编辑器底栏用的 macOS 风格次级全圆角胶囊按钮。
func pillButton(c *ui.Context, label string) ui.Element {
	p := colors(c.Theme())
	h := sz(30)
	b := ui.ButtonBase(c).Height(h).Padding(0, 16).Radius(full(h)).Border(hairline, p.line).Label(label).Shrink(0)
	bg := p.fill
	if b.Hovered() {
		bg = p.fillHi
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Text(c, label).FontSize(fsBody).FontWeight(fwMedium).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// pillGhostButton 是主题编辑器底栏左端轻柔动作按钮（如还原），不抢主按钮视觉重心。
func pillGhostButton(c *ui.Context, label string, disabled bool) ui.Element {
	t, p := c.Theme(), colors(c.Theme())
	h := sz(30)
	b := ui.ButtonBase(c).Height(h).Padding(0, 16).Radius(full(h)).Label(label).Disabled(disabled).Shrink(0)
	bg := p.fill
	fg := t.TextMuted
	if !disabled && b.Hovered() {
		bg = p.fillHi
		fg = t.Text
	}
	if disabled {
		bg = p.fill.Alpha(0.65)
		fg = t.TextMuted.Alpha(0.55)
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Text(c, label).FontSize(fsBody).FontWeight(fwMedium).TextColor(fg).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// pillDangerButton 是主题编辑器编辑态用的柔红底高对比删除胶囊按钮。
func pillDangerButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	h := sz(30)
	b := ui.ButtonBase(c).Height(h).Padding(0, 16).Radius(full(h)).Border(hairline, t.Danger.Alpha(0.28)).Label(label).Shrink(0)
	bg := soft(t, t.Danger)
	if b.Hovered() {
		if t.Dark {
			bg = t.Danger.Alpha(0.28)
		} else {
			bg = t.Danger.Alpha(0.18)
		}
	}
	b.Background(b.AnimateColor("bg", bg, hover))
	b.Children(func() {
		ui.Text(c, label).FontSize(fsBody).FontWeight(fwMedium).TextColor(t.Danger).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// pillAccentButton 是主题编辑器底栏唯一的主操作全圆角强调胶囊按钮。
func pillAccentButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	p := colors(t)
	h := sz(30)
	b := ui.ButtonBase(c).Height(h).Padding(0, 16).Radius(full(h)).TextColor(t.AccentText).Label(label).Shrink(0)
	bg := t.Accent
	if b.Pressed() {
		bg = t.AccentPressed
	} else if b.Hovered() {
		bg = t.AccentHover
	}
	b.Background(b.AnimateColor("bg", bg, hover)).DisabledStyle(p.fill, p.faint)
	b.Children(func() {
		ui.Text(c, label).FontSize(fsBody).FontWeight(fwMedium).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// paintThemeEditorSVPad 绘制可视化主题编辑器内嵌的 2D 饱和度×明度选色板与带投影采样圆环。
func paintThemeEditorSVPad(p *ui.Painter, r ui.Rect, hue, sat, val float64, border ui.Color) {
	pure := pluginColor(themeEditorRGBAFromHSV(hue, 1, 1))
	p.Clip(r, rControl, func() {
		p.FillGradient(r, ui.LinearGradient{
			Angle: 90,
			Stops: []ui.GradientStop{
				{Color: white, At: 0},
				{Color: pure, At: 1},
			},
		}, 0)
		p.FillGradient(r, ui.LinearGradient{
			Angle: 180,
			Stops: []ui.GradientStop{
				{Color: black.Alpha(0), At: 0},
				{Color: black, At: 1},
			},
		}, 0)
	})
	p.Stroke(r, border, rControl, hairline)
	cx := r.X + float32(sat)*r.W
	cy := r.Y + float32(1-val)*r.H
	dotR := sz(5.5)
	dotRect := ui.Rect{X: cx - dotR, Y: cy - dotR, W: dotR * 2, H: dotR * 2}
	p.Shadow(dotRect, dotR, 0, 1, 3, 0, black.Alpha(0.35))
	p.Fill(dotRect, pluginColor(themeEditorRGBAFromHSV(hue, sat, val)), dotR)
	p.Stroke(dotRect, white, dotR, 1.8)
	outer := ui.Rect{X: cx - dotR - 0.5, Y: cy - dotR - 0.5, W: (dotR + 0.5) * 2, H: (dotR + 0.5) * 2}
	p.Stroke(outer, black.Alpha(0.4), dotR+0.5, 0.75)
}

// paintThemeEditorSliderThumb 在水平滑条中心绘制不裁切的带投影圆滑块。
func paintThemeEditorSliderThumb(p *ui.Painter, r ui.Rect, t float32, fill ui.Color) {
	thumbR := themeEditorSliderThumbRadius()
	thumbD := thumbR * 2
	cx := r.X + thumbR + max(0, min(1, t))*(r.W-thumbD)
	cy := r.Y + r.H/2
	thumb := ui.Rect{X: cx - thumbR, Y: cy - thumbR, W: thumbD, H: thumbD}
	p.Shadow(thumb, thumbR, 0, 1, 3, 0, black.Alpha(0.35))
	p.Fill(thumb, fill, thumbR)
	p.Stroke(thumb, white, thumbR, 2)
	p.Stroke(ui.Rect{X: thumb.X - 0.5, Y: thumb.Y - 0.5, W: thumb.W + 1, H: thumb.H + 1}, black.Alpha(0.38), thumbR+0.5, 0.75)
}

// paintThemeEditorHueBar 绘制 0..360° 彩虹色相滑条（轨道垂直居中，预留上下安全区避免圆滑块裁切）。
func paintThemeEditorHueBar(p *ui.Painter, r ui.Rect, hue float64, border ui.Color) {
	trackH := themeEditorSliderTrackH()
	track := ui.Rect{X: r.X, Y: r.Y + (r.H-trackH)/2, W: r.W, H: trackH}
	rad := trackH / 2
	p.Clip(track, rad, func() {
		p.FillGradient(track, ui.LinearGradient{
			Angle: 90,
			Stops: []ui.GradientStop{
				{Color: ui.Hex("#FF0000"), At: 0.0 / 6.0},
				{Color: ui.Hex("#FFFF00"), At: 1.0 / 6.0},
				{Color: ui.Hex("#00FF00"), At: 2.0 / 6.0},
				{Color: ui.Hex("#00FFFF"), At: 3.0 / 6.0},
				{Color: ui.Hex("#0000FF"), At: 4.0 / 6.0},
				{Color: ui.Hex("#FF00FF"), At: 5.0 / 6.0},
				{Color: ui.Hex("#FF0000"), At: 6.0 / 6.0},
			},
		}, 0)
	})
	p.Stroke(track, border, rad, hairline)
	paintThemeEditorSliderThumb(p, r, float32(hue/360), pluginColor(themeEditorRGBAFromHSV(hue, 1, 1)))
}

// paintThemeEditorBrightnessBar 绘制 0..100% 明度渐变滑条（从纯黑到当前色相与饱和度的满明度色）。
func paintThemeEditorBrightnessBar(p *ui.Painter, r ui.Rect, hue, sat, val float64, border ui.Color) {
	trackH := themeEditorSliderTrackH()
	track := ui.Rect{X: r.X, Y: r.Y + (r.H-trackH)/2, W: r.W, H: trackH}
	rad := trackH / 2
	bright := pluginColor(themeEditorRGBAFromHSV(hue, sat, 1))
	p.Clip(track, rad, func() {
		p.FillGradient(track, ui.LinearGradient{
			Angle: 90,
			Stops: []ui.GradientStop{
				{Color: black, At: 0},
				{Color: bright, At: 1},
			},
		}, 0)
	})
	p.Stroke(track, border, rad, hairline)
	paintThemeEditorSliderThumb(p, r, float32(val), pluginColor(themeEditorRGBAFromHSV(hue, sat, val)))
}

// compactAccentButton 是紧凑主按钮，用于执行卡里唯一需要用户拍板的主动作。
func compactAccentButton(c *ui.Context, label string) ui.Element {
	t := c.Theme()
	p := colors(t)
	b := ui.ButtonBase(c).Height(sz(24)).Padding(0, 8).Radius(rRow).TextColor(t.AccentText).Label(label).Shrink(0)
	bg := t.Accent
	if b.Pressed() {
		bg = t.AccentPressed
	} else if b.Hovered() {
		bg = t.AccentHover
	}
	b.Background(b.AnimateColor("bg", bg, hover)).DisabledStyle(p.fill, p.faint)
	b.Children(func() {
		ui.Text(c, label).FontSize(fsSmall).FontWeight(fwMedium).Margin(0, 0, 2*cjkLift, 0).SingleLine()
	})
	return b
}

// discSendButton 是群聊发送/回复按钮，禁用态沿用 accentButton 统一的中性填充底与弱字色。
func discSendButton(c *ui.Context, label, tip string, disabled bool) ui.Element {
	return pressable(accentButton(c, label)).Tooltip(tip).Disabled(disabled)
}

func liftButton(c *ui.Context, b ui.Element) ui.Element {
	t := c.Theme()
	v, h := t.Space(1.5), t.Space(3.5) // mygo 按钮的默认内边距
	return b.Padding(v-cjkLift, h, v+cjkLift, h)
}

// segmented 是分段选择：轨道是一层淡底，选中的一段填强调色；返回这一帧是否换了选择。
func segmented(c *ui.Context, sel *int, label string, options ...string) bool {
	return segmentedPad(c, sel, label, nil, 12, options...)
}

// segmentedTight 同 segmented，每段两侧的留白窄一些：面板宽度里要放下四个页签（命令速查）。
func segmentedTight(c *ui.Context, sel *int, label string, options ...string) bool {
	return segmentedPad(c, sel, label, nil, 6, options...)
}

// segmentedBadges 是带计数的分段：badges[i] 大于 0 时在第 i 段文字后面画强调色的数（文件栏"改动"的改动文件数）。
func segmentedBadges(c *ui.Context, sel *int, label string, badges []int, options ...string) bool {
	return segmentedPad(c, sel, label, badges, 12, options...)
}

// segmentedPad 是分段的实现，pad 是每段两侧的留白。
func segmentedPad(c *ui.Context, sel *int, label string, badges []int, pad float32, options ...string) bool {
	return segmentedLeads(c, sel, label, badges, pad, nil, options...)
}

// segmentedIcons 是带前置图标的分段选择（用于定时任务、新建工作区等 agent 选择条）。
func segmentedIcons(c *ui.Context, sel *int, label string, pad float32, leads []func(), options ...string) bool {
	return segmentedLeads(c, sel, label, nil, pad, leads, options...)
}

func segmentedLeads(c *ui.Context, sel *int, label string, badges []int, pad float32, leads []func(), options ...string) bool {
	t := c.Theme()
	p := colors(t)
	changed := false
	ui.Row(c).Padding(2).Gap(2).Radius(rControl).Background(p.fill).Shrink(0).Label(label).Role(ui.RoleRadioGroup).Children(func() {
		for i, o := range options {
			// 被拉宽时（对话框里）各段平分多出来的宽度；Grow 会把起始宽度设成 0，
			// 字长的一段（"只建工作区"）要按字宽给够，不然被截成省略号
			tw, _ := c.MeasureText(0, ui.Span{Text: o, Size: fsSmall})
			var lead func()
			if i < len(leads) {
				lead = leads[i]
			}
			if lead != nil {
				tw += smallIcon() + 4
			}
			n := 0
			if i < len(badges) {
				n = badges[i]
			}
			name := o
			if n > 0 {
				bw, _ := c.MeasureText(0, ui.Span{Text: fmt.Sprint(n), Size: fsSmall})
				tw += max(bw+10, 16) + 5
				name = fmt.Sprintf("%s %d", o, n)
			}
			seg := ui.Box(c.Key(fmt.Sprint("seg-", i))).Height(sz(24)).Padding(0, pad).Grow(1).Shrink(0).MinWidth(tw + 2*pad + 2).Radius(rRow).Center().Label(name).Role(ui.RoleRadio).Checked(i == *sel)
			bg, fg := ui.Transparent, t.TextMuted
			switch {
			case i == *sel:
				// 和列表选中项同一种强调色淡底，实心橙只留给主按钮
				bg, fg = p.tint, t.Text
			case seg.Hovered():
				fg = t.Text
			}
			seg.Background(seg.AnimateColor("bg", bg, hover))
			seg.Children(func() {
				ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
					if lead != nil {
						lead()
					}
					text := ui.Text(c, o).FontSize(fsSmall).TextColor(fg).Margin(0, 0, 2*cjkLift, 0).Shrink(0).SingleLine()
					if i == *sel {
						text.FontWeight(fwMedium)
					}
					if n > 0 {
						ui.Box(c).Height(16).MinWidth(16).Padding(0, 4).Margin(0, 0, 0, 4).Radius(full(16)).Center().Shrink(0).
							Background(colors(t).tint).Children(func() {
							ui.Text(c, fmt.Sprint(n)).FontSize(fsSmall).FontWeight(fwMedium).FontFeatures("tnum").TextColor(t.Accent).SingleLine()
						})
					}
				})
			})
			if seg.Clicked() && i != *sel {
				*sel, changed = i, true
			}
		}
	})
	return changed
}

// metaRow 是标题下面的次要信息，靠间距和图标分开，不用中点串起来；放不下时整项折到下一行。
func metaRow(c *ui.Context, items ...func()) {
	ui.Row(c).Gap(12).Wrap().Children(func() {
		for _, it := range items {
			if it != nil {
				it()
			}
		}
	})
}

// meta 是 metaRow 里的一段文字。
func meta(c *ui.Context, text string) func() {
	return func() {
		ui.Text(c, text).FontSize(fsSmall).FontFeatures("tnum").TextColor(c.Theme().TextMuted).MaxLines(1).Shrink(0)
	}
}

// metaMono 是 metaRow 里的路径、分支这类标识符。
func metaMono(c *ui.Context, icon *ui.SVG, text, tip string) func() {
	return func() {
		t := c.Theme()
		ui.Row(c).Gap(4).Shrink(1).Children(func() {
			if icon != nil {
				ui.Icon(c, icon).FontSize(fsBody).TextColor(t.TextMuted)
			}
			e := ui.Text(c, text).FontSize(fsSmall).Font(monoFont).TextColor(t.TextMuted).MaxLines(1).Shrink(1)
			if tip != "" {
				e.Tooltip(tip)
			}
		})
	}
}
