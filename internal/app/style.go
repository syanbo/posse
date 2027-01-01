package app

import (
	"cmp"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/kubai087/kubai-icons/packages/mygo/kubai"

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
func smallIcon() float32  { return iconSize - 2 }
func buttonBox() float32  { return iconSize + 12 }
func compactBox() float32 { return iconSize + 8 }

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
func discMsgAvatarSize() float32           { return sz(20) }
func discCardChipHeight() float32          { return sz(26) }
func discCardNarrowBreak() float32         { return sz(460) }
func discCardDotSize() float32             { return sz(6) }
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
func paintUpdateProgressDot(p *ui.Painter, cell ui.Rect, radius, pitch float32, dark bool, accent style.Color, light float32) {
	accent = p.Theme().Resolve(accent)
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
func settingsGroupCard() ui.Element {
	_, p := curPalette()
	return ui.Column().Style(style.Background(p.card), style.Radius(rCard), style.BorderWidth(hairline), style.BorderColor(p.line))
}

// settingsServiceHeroRow 渲染设置窗口侧栏顶部「Posse 服务」摘要卡的悬停与选中态：
// 选中态采用强调色淡底 + 极细强调内描边，不借用 mygo Selected() 以免把字色覆成 AccentText。
func settingsServiceHeroRow(row ui.Element, selected bool) ui.Element {
	t, p := curPalette()
	strokeAlpha := float32(0.24)
	if t.Dark {
		strokeAlpha = 0.34
	}
	tr := ui.Animate(&ui.Transition{Animation: hover, Colors: true, Shadow: true})
	if selected {
		return row.Style(
			style.Background(p.tint),
			style.Shadow(style.BoxShadow{Spread: hairline, Color: t.Accent.Alpha(strokeAlpha), Inset: true}),
			tr,
		)
	}
	return row.Style(
		style.Background(style.Transparent),
		style.Hover(
			style.Background(p.wash),
			style.Shadow(style.BoxShadow{Spread: hairline, Color: p.line.Alpha(0.55), Inset: true}),
		),
		tr,
	)
}

// settingsServiceSubColor 返回「Posse 服务」侧栏副标题字色：选中态略提亮，保证在淡强调底上清晰可读。
func settingsServiceSubColor(selected bool) style.Color {
	if selected {
		return style.Palette.Text.Alpha(0.75)
	}
	return style.Palette.TextMuted
}

// settingsHistoryPill 是设置窗口顶栏的 < | > 历史导航胶囊。
func settingsHistoryPill() ui.Element {
	_, p := curPalette()
	h := buttonBox()
	return ui.Row().Style(style.Height(h), style.Radius(full(h)), style.Background(p.fill), style.BorderWidth(hairline), style.BorderColor(p.line), style.Align(style.Center), style.NoShrink(true))
}

// hoverProgress 返回跟踪元素悬停态的 0..1 动画值，并在变化时触发重绘。
func hoverProgress(e ui.Element) *ui.Animated {
	hov := ui.NewAnimated(0, hover)
	e.OnHover(func(in bool) {
		if in {
			hov.Set(1)
		} else {
			hov.Set(0)
		}
	})
	ui.Watch(hov.Get, func(_, _ float32) { e.Repaint() })
	return hov
}

// settingsSelectRing 给外观缩略图和主题色板卡画选中与悬停交互：
// 参考 Mayoi 的选中手感——悬停微亮描边与轻抬、选中态 2pt 强调描边 + 柔光 + 右上角弹出式圆形勾选徽标（✓）。
func settingsSelectRing(e ui.Element, selected bool) ui.Element {
	t, p := curPalette()
	accent := t.Accent
	accentText := t.AccentText
	cardBg := p.card
	baseBorder := p.line
	hoverBorder := t.TextMuted.Alpha(0.45)
	var hov *ui.Animated
	if !selected {
		e.Style(
			style.Hover(style.Y(-1)),
			ui.Animate(&ui.Transition{Animation: hover, Pose: true}),
		)
		hov = hoverProgress(e)
	}
	return e.DrawOver(func(painter *ui.Painter, r ui.Rect) {
		if selected {
			painter.Shadow(r, rControl, 0, 0, 8, 0, accent.Alpha(0.28))
			// MyGo 的 Painter.Border 按 border-box 从外缘向内描边，直接传 r 避免外侧露出底色白边。
			painter.Border(r, accent, 2, rControl)
			// 右上角圆形强调色勾选徽标（✓），外圈用 p.card 抠边与描边利落分层，按界面字号等比缩放。
			rad := sz(7.5)
			cx := r.X + r.W - sz(2)
			cy := r.Y + sz(2)
			cutoutR := rad + sz(1.5)
			painter.Fill(ui.Rect{X: cx - cutoutR, Y: cy - cutoutR, W: cutoutR * 2, H: cutoutR * 2}, cardBg, cutoutR)
			painter.Fill(ui.Rect{X: cx - rad, Y: cy - rad, W: rad * 2, H: rad * 2}, accent, rad)
			var check ui.Path
			s := rad / 7.5
			check.MoveTo(cx-3.1*s, cy+0.1*s)
			check.LineTo(cx-0.8*s, cy+2.4*s)
			check.LineTo(cx+3.4*s, cy-2.1*s)
			painter.StrokePath(&check, 1.6*s, accentText)
			return
		}
		painter.Border(r, baseBorder.Mix(hoverBorder, hov.Peek()), hairline, rControl)
	})
}

// paintSchemeThumb 绘制外观设置中「跟随系统 / 浅色 / 深色」的迷你窗口缩略图，
// 使用当前生效的浅/深色主题底色，让用户直观看到切换后的窗口外观。
func paintSchemeThumb(p *ui.Painter, r ui.Rect, mode string, accent style.Color, selected bool) {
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
			tlColors := []style.Color{style.Hex("#FF5F57"), style.Hex("#FEBC2E"), style.Hex("#28C840")}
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
	color style.Color
	label func(locales.Messages) string
}

var themeAccentPresets = []themeAccentPreset{
	{"#D97757", style.Hex("#D97757"), locales.Messages.SettingsThemeAccentTerracotta},
	{"#2F81F7", style.Hex("#2F81F7"), locales.Messages.SettingsThemeAccentBlue},
	{"#238656", style.Hex("#238656"), locales.Messages.SettingsThemeAccentGreen},
	{"#8839EF", style.Hex("#8839EF"), locales.Messages.SettingsThemeAccentPurple},
	{"#D99B26", style.Hex("#D99B26"), locales.Messages.SettingsThemeAccentAmber},
	{"#D9468F", style.Hex("#D9468F"), locales.Messages.SettingsThemeAccentRose},
}

// paintAccentDot 绘制外观设置的强调色圆点按钮，选中时画出同心外环。
func paintAccentDot(p *ui.Painter, r ui.Rect, fill, ring style.Color, selected bool) {
	if selected {
		inset := float32(1)
		p.Border(ui.Rect{X: r.X + inset, Y: r.Y + inset, W: r.W - 2*inset, H: r.H - 2*inset}, ring, 1.5, (r.W-2*inset)/2)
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
func paintThemePickerDot(p *ui.Painter, r ui.Rect, bg, accent, c1, c2, border style.Color) {
	p.Fill(r, bg, rRow)
	p.Border(r, border, hairline, rRow)
	dots := [3]style.Color{accent, c1, c2}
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
func paintThemeSwatch(p *ui.Painter, r ui.Rect, bg, fg, accent style.Color, dots []style.Color, selected bool) {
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
	mw, _ := measureText("~/", style.Of(style.Font(monoFont), style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium))), 0)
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
	pageGap       = 12 // 定时任务、历史等页面的外边距、栏间距与卡片间距一致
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

// deviceScrollMaxHeight 是移动设备浮层列表区的最大高度，避免设备较多时撑满窗口或挤掉底部入口。
func deviceScrollMaxHeight() float32 { return 360 }

// 圆角按角色分五档，嵌套时外圆角 = 内圆角 + 内边距（规则见 docs/design.md）。
const (
	rMicro    = 2   // 极小装饰方块（如停止按钮内核）
	rSmall    = 4   // 小标签、小芯片、勾选框、小按钮
	rRow      = 6   // 列表行、菜单行，放在内边距 6 的容器里的行
	rControl  = 8   // 按钮、输入框、文件标签、侧栏行、面板里的内嵌块
	rCard     = 12  // 卡片、浮层、磁贴、代码块
	rPill     = 999 // 胶囊形悬浮条与按钮全圆角
	rComposer = 16  // 发送输入区
)

// full 是高（或宽）为 h 的圆点、胶囊、圆形按钮的圆角。
func full(h float32) float32 { return h / 2 }

// palette 是在系统主题之外 Posse 自己的颜色。颜色只在这里和 posseTheme、agentIcon 里定义，别处用名字（docs/design.md）。
type palette struct {
	honey        style.Color   // 等你处理
	sage         style.Color   // 本轮完成、新增
	sky          style.Color   // 信息：传入的提交、MCP
	side         style.Color   // 侧栏、窗口底
	canvas       style.Color   // 主区域的底，卡片放在上面
	card         style.Color   // 卡片，和主题的 Background、终端底色一致
	botCard      style.Color   // 飞书群方案 A 机器人回复极轻中性表面卡片
	band         style.Color   // 窗口主区域的顶栏、状态栏及内容区工具条
	raised       style.Color   // 浮层：比卡片再高一层
	code         style.Color   // 代码块的底
	tableHead    style.Color   // Markdown 表格表头行底色（与表体区分）
	inlineCodeFg style.Color   // 行内代码前景色（随当前主题 p.sky 与正文色派生）
	inlineCodeBg style.Color   // 行内代码轻抬升胶囊底色（与下沉代码块区分）
	inlineFileBg style.Color   // 反引号真实文件路径芯片的柔和底色
	line         style.Color   // 分隔线；深色下也是卡片、浮层的内高光
	guide        style.Color   // 侧栏 worker 连线：分隔线叠在侧栏底上的不透明色，相邻两行的线接头处不叠深
	tint         style.Color   // 选中项的底：强调色淡底（soft）
	mark         style.Color   // 搜索命中的底
	markOn       style.Color   // 查找栏当前所在的那个命中
	wash         style.Color   // 悬停的底
	fill         style.Color   // 框里的次级按钮的底
	fillHi       style.Color   // 次级按钮悬停
	faint        style.Color   // 最弱的文字：占位、禁用、不重要的计数
	shadow       style.Color   // 浮层、提示的投影
	scrim        style.Color   // 压在图片、视频上的深色底
	data         []style.Color // 数据色：提交图的线、分支比较的两边、用量的分类；依次取

	gitUntracked style.Color // WebStorm themes/expUI/expUI_{dark,light}Scheme.xml 的 FILESTATUS_UNKNOWN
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
	darkData  = []style.Color{style.Hex("#D97757"), style.Hex("#7AA2F7"), style.Hex("#5FBFA0"), style.Hex("#B36AD9"), style.Hex("#D9A441"), style.Hex("#4BB3B3")}
	lightData = []style.Color{style.Hex("#C15F3C"), style.Hex("#3B6FD9"), style.Hex("#21866A"), style.Hex("#8E4BB8"), style.Hex("#A9771A"), style.Hex("#2B8A8A")}
)

// derive 补上由别的颜色推出来的几项。
func (p palette) derive(t *ui.Theme) palette {
	p.sky = p.data[1]
	p.guide = p.line.Over(p.side)
	p.tint = soft(t, t.Accent)
	p.mark = p.honey.Alpha(0.28)
	p.markOn = p.honey.Alpha(0.65)
	if t != nil && t.Dark {
		if !p.botCard.IsSet() {
			p.botCard = p.card.Mix(p.raised, 0.50)
		}
		p.tableHead = p.card.Mix(t.Text, 0.035)
		p.inlineCodeFg = p.sky.Mix(t.Text, 0.30)
		p.inlineCodeBg = t.Text.Alpha(0.08)
		p.inlineFileBg = p.sky.Alpha(0.14)
	} else {
		if !p.botCard.IsSet() {
			p.botCard = p.card.Mix(p.band, 0.72)
		}
		p.tableHead = p.card.Mix(t.Text, 0.045)
		p.inlineCodeFg = p.sky.Mix(t.Text, 0.15)
		p.inlineCodeBg = t.Text.Alpha(0.06)
		p.inlineFileBg = p.sky.Alpha(0.10)
	}
	return p
}

// discExtCardTone 是飞书卡片 2.0 顶部柔和淡色渐变带与半透明描边语义标签的 6 组命名配色。
type discExtCardTone struct {
	dot       style.Color
	fg        style.Color
	hdrTop    style.Color
	tagBg     style.Color
	tagBorder style.Color
}

// discExternalCardTone 按飞书卡片 2.0 模板语义色（red/orange/yellow/green/blue/purple/grey）返回高对比度轻色板。
func discExternalCardTone(t *ui.Theme, p palette, colorName string) discExtCardTone {
	var base style.Color
	switch strings.ToLower(strings.TrimSpace(colorName)) {
	case "red", "carmine":
		base = t.Danger
	case "orange", "yellow":
		base = p.honey
	case "green", "turquoise":
		base = p.sage
	case "purple", "violet":
		base = dataColor(t, 3)
	case "grey", "gray":
		return discExtCardTone{
			dot:       p.faint,
			fg:        t.TextMuted,
			hdrTop:    p.wash,
			tagBg:     p.wash,
			tagBorder: p.line,
		}
	default:
		base = p.sky
	}
	if t != nil && t.Dark {
		return discExtCardTone{
			dot:       base,
			fg:        base.Mix(t.Text, 0.22),
			hdrTop:    base.Alpha(0.10),
			tagBg:     base.Alpha(0.15),
			tagBorder: base.Alpha(0.28),
		}
	}
	return discExtCardTone{
		dot:       base,
		fg:        base.Mix(t.Text, 0.12),
		hdrTop:    base.Alpha(0.08),
		tagBg:     base.Alpha(0.10),
		tagBorder: base.Alpha(0.22),
	}
}

// paintExtCardHeaderBand 为飞书卡片 2.0 顶部绘制从低透明度语义色到透明的柔和垂直渐变，避免重色闷块。
func paintExtCardHeaderBand(el ui.Element, topColor style.Color) ui.Element {
	return el.Draw(func(pt *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		c := pt.Theme().Resolve(topColor)
		if c.A == 0 {
			return
		}
		pt.FillGradient(r, ui.LinearGradient{From: c, To: c.Alpha(0), Angle: 180}, 0)
	})
}

// paintDashedChipBorder 为飞书卡片 2.0 只读回调胶囊绘制柔和虚线外框。
func paintDashedChipBorder(el ui.Element, t *ui.Theme, p palette) ui.Element {
	col := p.line.Mix(t.TextMuted, 0.28)
	return el.DrawOver(func(pt *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		pt.StrokeDashed(r, col, rRow, 1)
	})
}

// discExtCardSurface 为飞书卡片 2.0 提供带极淡投影的独立容器外观。
func discExtCardSurface(el ui.Element, t *ui.Theme, p palette) ui.Element {
	if t != nil && t.Dark {
		return el.Style(
			style.Radius(rCard),
			style.Background(p.card),
			style.BorderWidth(hairline),
			style.BorderColor(p.line),
			style.Shadow(style.BoxShadow{Y: 2, Blur: 8, Color: p.shadow.Alpha(0.6)}),
			style.Overflow(style.Clip),
		)
	}
	return el.Style(
		style.Radius(rCard),
		style.Background(p.card),
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
		style.Shadow(style.BoxShadow{Y: 1, Blur: 4, Color: p.shadow.Alpha(0.65)}),
		style.Overflow(style.Clip),
	)
}

// soft 是某个语义色的淡底（选中、命中、提醒、出错的底），深色下浓一点才看得出。
func soft(t *ui.Theme, c style.Color) style.Color {
	if t.Dark {
		return c.Alpha(0.2)
	}
	return c.Alpha(0.12)
}

// softBorder 是语义色对应的柔和描边/分隔线，深色下稍浓以保持层次。
func softBorder(t *ui.Theme, c style.Color) style.Color {
	if t.Dark {
		return c.Alpha(0.38)
	}
	return c.Alpha(0.28)
}

// softBubble 是大块人类聊天消息气泡的轻淡底色，避免复用小徽标 20% 浓度的 tint 导致深色下大面积发闷。
func softBubble(t *ui.Theme, c style.Color) style.Color {
	if t.Dark {
		return c.Alpha(0.09)
	}
	return c.Alpha(0.08)
}

// softBubbleBorder 是大块聊天消息气泡的柔和细描边。
func softBubbleBorder(t *ui.Theme, c style.Color) style.Color {
	if t.Dark {
		return c.Alpha(0.18)
	}
	return c.Alpha(0.20)
}

// noticeTextColor 是提示条与状态胶囊里的柔和正文字色，比 TextMuted 清晰但弱于终端正文。
func noticeTextColor() style.Color {
	return style.Palette.Text.Alpha(0.86)
}

// dataColor 是第 i 个数据色，超出或负数时安全循环。
func dataColor(t *ui.Theme, i int) style.Color {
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
	flat := func(c style.Color) style.Color { return c.Over(p.code) }
	return diagram.Style{
		Bg: p.code, Fg: flat(t.Text), Muted: flat(t.TextMuted), Line: flat(t.TextMuted),
		Surface: flat(p.fill), SurfaceAlt: flat(p.fillHi), Border: flat(p.faint), Accent: flat(t.Accent), Danger: flat(t.Danger),
		Mono: monoFont, Weight: fwBody, BoldWeight: fwBold, MonoWeight: fwBody,
	}
}

// white、black 和 qrMuted 是不随主题变的颜色：品牌色块、勾选框里的对勾、二维码的白底及说明文字。
var (
	white                      = style.Hex("#FFFFFF")
	black                      = style.Hex("#000000")
	qrMuted                    = style.Hex("#6B6966")
	screenSaverDotOff          = style.Hex("#17171B")
	screenSaverDotOn           = style.Hex("#D4D4D8")
	screenSaverDotCore         = style.Hex("#FFFFFF")
	screenSaverDotGlow         = style.Hex("#FFFFFF1A")
	screenSaverHintFg          = style.Hex("#71717A")
	screenSaverPillBg          = style.Hex("#161618")
	screenSaverPillBorder      = style.Hex("#2A2A2E")
	screenSaverPillFocusBorder = style.Hex("#45454B")
	screenSaverSubmitReadyBg   = style.Hex("#D4D4D8")
	screenSaverSubmitHoverBg   = style.Hex("#F4F4F5")
	screenSaverErrFg           = style.Hex("#E57373")
	screenSaverErrBorder       = style.Hex("#6E3232")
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
	activeThemes.Store(buildThemeSetWithAccent(nil, nil, ""))
}

func currentThemeSet() *resolvedThemeSet {
	if s := activeThemes.Load(); s != nil {
		return s
	}
	s := buildThemeSetWithAccent(nil, nil, "")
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

func pluginColor(c plugin.RGBA) style.Color {
	return style.RGBA(c.R, c.G, c.B, float32(c.A)/255)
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
	rgb := func(c style.Color) vt.RGB { return vt.RGB{R: c.R, G: c.G, B: c.B} }

	if custom == nil {
		if dark {
			t = ui.DarkTheme()
			t.Background = style.Hex(term.DarkBackground)
			t.Surface, t.SurfaceHover, t.SurfacePressed = style.Hex("#2A2A27"), style.Hex("#31312E"), style.Hex("#383835")
			t.Border = style.Hex("#3A3936")
			t.Text, t.TextMuted = style.Hex(term.DarkForeground), style.Hex("#B4B2AC")
			t.Accent, t.AccentHover, t.AccentPressed = style.Hex("#D97757"), style.Hex("#E38C70"), style.Hex("#C4643F")
			t.AccentText = pluginColor(plugin.DefaultResolvedTheme(true).UI.AccentText)
			t.Selection, t.Focus = style.RGBA(217, 119, 87, 0.35), style.RGBA(217, 119, 87, 0.6)
			p = palette{
				honey: style.Hex("#F2AA2E"), sage: style.Hex("#8DBB92"), gitUntracked: style.Hex("#E88F89"),
				side: style.Hex("#1C1C1B"), canvas: style.Hex("#171716"), card: t.Background, botCard: style.Hex("#252522"), band: style.Hex("#1C1C1B"), raised: style.Hex("#2A2A27"),
				code: style.Hex("#141413"),
				line: style.RGBA(255, 255, 255, 0.08), wash: style.RGBA(255, 255, 255, 0.05),
				fill: style.RGBA(255, 255, 255, 0.09), fillHi: style.RGBA(255, 255, 255, 0.14), faint: style.Hex("#7D7B76"),
				shadow: style.RGBA(0, 0, 0, 0.35), scrim: style.RGBA(0, 0, 0, 0.55),
				data: darkData,
			}
			tt = terminal.DarkTheme()
			for i := range 16 {
				c := style.Hex(term.DarkPalette[i])
				tt.Palette[i] = c
				wc.Palette[i] = rgb(c)
			}
		} else {
			t = ui.LightTheme()
			t.Background = style.Hex(term.LightBackground)
			t.Surface, t.SurfaceHover, t.SurfacePressed = style.Hex("#F3F2EF"), style.Hex("#ECEBE7"), style.Hex("#E4E2DD")
			t.Border = style.Hex("#DCDAD5")
			t.Text, t.TextMuted = style.Hex(term.LightForeground), style.Hex("#6B6966")
			t.Accent, t.AccentHover, t.AccentPressed = style.Hex("#C15F3C"), style.Hex("#AD5333"), style.Hex("#98482B")
			t.Selection, t.Focus = style.RGBA(193, 95, 60, 0.22), style.RGBA(193, 95, 60, 0.5)
			p = palette{
				honey: style.Hex("#B5700E"), sage: style.Hex("#3E8A4C"), gitUntracked: style.Hex("#B23247"),
				side: style.Hex("#F8F7F5"), canvas: style.Hex("#F4F3F0"), card: t.Background, botCard: style.Hex("#FAF9F7"), band: style.Hex("#F8F7F5"), raised: style.Hex("#FFFFFF"),
				code: style.Hex("#F5F4F1"),
				line: style.RGBA(0, 0, 0, 0.08), wash: style.RGBA(0, 0, 0, 0.04),
				fill: style.RGBA(0, 0, 0, 0.06), fillHi: style.RGBA(0, 0, 0, 0.1), faint: style.Hex("#999793"),
				shadow: style.RGBA(0, 0, 0, 0.08), scrim: style.RGBA(0, 0, 0, 0.55),
				data: lightData,
			}
			tt = terminal.LightTheme()
			for i := range 16 {
				c := style.Hex(term.LightPalette[i])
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

		dataSlice := make([]style.Color, len(custom.Palette.Data))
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
var posseThemePairCache struct {
	set      *resolvedThemeSet
	uiSmooth bool
	uiFont   string
	fsBody   float32
	fwBody   int
	fwBold   int
	lt, dt   *ui.Theme
}

// posseThemePair 返回缓存的浅/深色主题指针，仅在主题快照或文字渲染参数变化时重新构造，
// 配合 Context.SetThemes 可避免相同主题重复触发 themeSig，同时保留跟随系统深浅色与 Tester.SetDark 的能力。
func posseThemePair() (light, dark *ui.Theme) {
	s := currentThemeSet()
	if posseThemePairCache.set == s &&
		posseThemePairCache.uiSmooth == uiSmooth &&
		posseThemePairCache.uiFont == uiFontFamily &&
		posseThemePairCache.fsBody == fsBody &&
		posseThemePairCache.fwBody == fwBody &&
		posseThemePairCache.fwBold == fwBold &&
		posseThemePairCache.lt != nil && posseThemePairCache.dt != nil {
		return posseThemePairCache.lt, posseThemePairCache.dt
	}
	lcp := *s.light
	lcp.FlatText, lcp.Font, lcp.FontSize, lcp.FontWeight = !uiSmooth, uiFontFamily, fsBody, fwBody
	dcp := *s.dark
	dcp.FlatText, dcp.Font, dcp.FontSize, dcp.FontWeight = !uiSmooth, uiFontFamily, fsBody, fwBody
	posseThemePairCache.set = s
	posseThemePairCache.uiSmooth = uiSmooth
	posseThemePairCache.uiFont = uiFontFamily
	posseThemePairCache.fsBody = fsBody
	posseThemePairCache.fwBody = fwBody
	posseThemePairCache.fwBold = fwBold
	posseThemePairCache.lt = &lcp
	posseThemePairCache.dt = &dcp
	return posseThemePairCache.lt, posseThemePairCache.dt
}

// applyPosseThemes 将当前 Posse 浅/深色主题对绑定到窗口上下文（保留跟随系统外观能力）。
func applyPosseThemes(c *ui.Context) {
	lt, dt := posseThemePair()
	c.SetThemes(lt, dt)
}

func posseTheme(dark bool) *ui.Theme {
	lt, dt := posseThemePair()
	if dark {
		return dt
	}
	return lt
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
func chromeColors(mat string) (sideBg, bandBg, canvasBg style.Color) {
	c := ui.Current()
	t := c.Theme()
	p := colors(t)
	m := normalizeThemeMaterial(mat)
	if !c.Vibrancy().Get() || m == themeMaterialSolid {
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
func inactivePaneDimColor(t *ui.Theme) style.Color {
	p := colors(t)
	if t.Dark {
		return p.canvas.Alpha(0.28)
	}
	return p.canvas.Alpha(0.32)
}

// activePaneBorderColor 是舒展分栏模式下聚焦窗格的细强调边框色。
func activePaneBorderColor(t *ui.Theme) style.Color {
	return t.Accent.Alpha(0.45)
}

// floatingStatic 应用与 floating 相同的浮层表面样式与默认指针（阻断空白区悬停/点击穿透到底层终端或编辑器），
// 但不挂入场 Keyframes，供自带动画（右侧面板）或外层重建保活的浮层使用。
func floatingStatic(e ui.Element) ui.Element {
	_, p := curPalette()
	e.Style(
		style.Radius(rCard),
		style.Background(p.raised),
		style.Cursor(style.CursorDefault),
	)
	return elevFloat(e)
}

// floatingStaticReactive / floatingReactive / floatingOnceReactive 以响应式样式闭包替代静态 curPalette() 读取，
// 使 AttachTo / DialogBase 浮层在深浅色切换时原地更新底色、描边与投影且不产生未追踪信号读取。
func floatingStaticReactive(e ui.Element) ui.Element {
	c := ui.Current()
	e.Style(
		style.Radius(rCard),
		style.Background(func() style.Color { return colors(currentTheme(c)).raised }),
		style.Cursor(style.CursorDefault),
	)
	return elevFloatReactive(e)
}

func floatingReactive(e ui.Element) ui.Element {
	opacity := ui.Keyframes(popInFrames, ui.KeyframeOptions{NonMotion: true})
	scale := ui.Keyframes(popInScaleFrames)
	return floatingStaticReactive(e).Style(
		ui.LiveOpacity(opacity),
		ui.LivePose(ui.AnimatedPose{Scale: scale}),
	)
}

func floatingOnceReactive(e ui.Element, shown *bool) ui.Element {
	if shown != nil && *shown {
		return floatingStaticReactive(e)
	}
	if shown != nil {
		*shown = true
	}
	return floatingReactive(e)
}

// floating 是浮在内容上面的卡片（链接卡片、图片预览、弹窗等）：顶栏底色、描边和投影，位置由调用方定。
// 深色下不画白框，用 1px 内高光（像边缘接到顶光）配深而散的投影；浅色下是细外环加投影。
// 出现时淡入并从 97% 放大到原大（160ms，只播一次）；自带 LiveOpacity/LivePose 的调用方（右侧面板）
// 或会在打开期间原地重建的浮层应改用 floatingStatic / floatingOnce，避免重复绑定或重播闪透明。
func floating(e ui.Element) ui.Element {
	opacity := ui.Keyframes(popInFrames, ui.KeyframeOptions{NonMotion: true})
	scale := ui.Keyframes(popInScaleFrames)
	return floatingStatic(e).Style(
		ui.LiveOpacity(opacity),
		ui.LivePose(ui.AnimatedPose{Scale: scale}),
	)
}

// floatingOnce 仅在首次显示时播放 floating 入场动画，同一次打开期间若因外层重建重新挂载则走 floatingStatic 保活。
func floatingOnce(e ui.Element, shown *bool) ui.Element {
	if shown != nil && *shown {
		return floatingStatic(e)
	}
	if shown != nil {
		*shown = true
	}
	return floating(e)
}

var (
	popInFrames      = []ui.Keyframe{{At: 0, Value: 0}, {At: 160 * time.Millisecond, Value: 1, Ease: ui.EaseOut}}
	popInScaleFrames = []ui.Keyframe{{At: 0, Value: 0.97}, {At: 160 * time.Millisecond, Value: 1, Ease: ui.EaseOut}}
)

// fieldInput 是放在框里（浮层、对话框、卡片）的单行输入：填充底、不加框，聚焦时描焦点色。
// 所有输入框都是这一种样子（和标签改名输入框一致，不用 mygo 自带的白底灰框 TextInput/TextArea）；
// 返回里面的输入框，调用方直接挂 OnSubmit、OnChange、Placeholder、Focus 等方法。
func fieldInput(value *string, placeholder string) *ui.TextInputElement {
	return fieldBox(ptrSignal(value, nil), value, placeholder, 0, 0, false, nil)
}

// fieldInputSig 是绑定信号的单行输入框，供 1.0 细粒度信号化界面直接使用。
func fieldInputSig(sig *ui.Signal[string], placeholder string) *ui.TextInputElement {
	return fieldBox(sig, nil, placeholder, 0, 0, false, nil)
}

// fieldInputSized 平时 width 宽，一行放不下时最窄缩到 minWidth，让同一行里的标题不被挤得折行。
func fieldInputSized(value *string, placeholder string, width, minWidth float32) *ui.TextInputElement {
	return fieldBox(ptrSignal(value, nil), value, placeholder, width, minWidth, false, nil)
}

// clearableField 是有内容时尾部带清空按钮的 fieldInput（检索框）；点击清空后自动清值、触发 OnChange、
// 归还焦点并依次调用 onClear。
func clearableField(value *string, placeholder string, onClear ...func()) *ui.TextInputElement {
	return fieldBox(ptrSignal(value, nil), value, placeholder, 0, 0, true, nil, onClear...)
}

// searchField 是 clearableField 在 × 后面再放几个常驻的小按钮（检索框的大小写、正则、筛选），trailing 画它们。
func searchField(value *string, placeholder string, trailing func(), onClear ...func()) *ui.TextInputElement {
	return fieldBox(ptrSignal(value, nil), value, placeholder, 0, 0, true, trailing, onClear...)
}

var (
	liveFieldsMu sync.Mutex
	liveFields   = map[*string]*ui.TextInputElement{}
)

func fieldBox(sig *ui.Signal[string], value *string, placeholder string, width, minWidth float32, clearable bool, trailing func(), onClear ...func()) *ui.TextInputElement {
	liveFill := func() style.Color {
		_, pal := curPalette()
		return pal.fill
	}
	attrs := []style.Attr{
		style.Height(sz(30)),
		style.Radius(rControl),
		style.Background(liveFill),
		style.Align(style.Center),
	}
	if clearable {
		// 清空按钮自带留白，右边距收窄，× 和左边的文字离边一样远
		attrs = append(attrs, style.Padding(0, 4, 0, 12), style.Gap(2))
	} else {
		attrs = append(attrs, style.Padding(0, 12))
	}
	if width > 0 {
		attrs = append(attrs, style.Width(width))
		if minWidth < width {
			attrs = append(attrs, style.Shrink(1), style.MinWidth(minWidth))
		} else {
			attrs = append(attrs, style.Shrink(0))
		}
	}
	box := ui.Row().Style(attrs...)
	// 边框算在高度里。聚焦才加上时框会高 2px，包着它的对话框跟着居中，整块跳一下；
	// 先挂焦点样式再构子元素，确保首帧挂载即聚焦时外框立刻带焦点环；边框色走动态绑定以随实时主题预览同步变色。
	box.Style(
		style.BorderWidth(focusRing),
		style.BorderColor(liveFill),
		style.FocusWithin(style.BorderColor(style.Palette.Focus)),
	)
	var in *ui.TextInputElement
	box.Children(func() {
		in = ui.TextInputBase(sig).Placeholder(placeholder)
		if value != nil {
			in.OnChange(func() { *value = sig.Peek() })
		}
		in.Element.Label(placeholder).Style(style.FontSize(fsBody), style.Grow(1), style.Shrink(1), style.MinWidth(0))
		if value != nil {
			// 外层 reactive 重建时先建新输入框再销毁旧输入框；若旧输入框留有选区（如右键「全选」后刷脏），继承到新输入框。
			liveFieldsMu.Lock()
			prev := liveFields[value]
			liveFields[value] = in
			liveFieldsMu.Unlock()
			if prev != nil {
				start, end := prev.TextSelection()
				n := utf8.RuneCountInString(*value)
				if start > n {
					start = n
				}
				if end > n {
					end = n
				}
				in.SetTextSelection(start, end)
			}
			curIn := in
			ui.OnCleanup(func() {
				liveFieldsMu.Lock()
				if liveFields[value] == curIn {
					delete(liveFields, value)
				}
				liveFieldsMu.Unlock()
			})
		}
		if clearable {
			ui.Show(func() bool { return sig.Get() != "" }, func() {
				iconButtonSized(iconClose, L().FieldClear(), compactBox(), smallIcon()).Style(style.NoShrink(true)).OnClick(func() {
					sig.Set("")
					if value != nil {
						*value = ""
					}
					in.SetChanged()
					in.Focus()
					for _, fn := range onClear {
						if fn != nil {
							fn()
						}
					}
				})
			})
		}
		if trailing != nil {
			trailing()
		}
	})
	return in
}

// fieldArea 是多行的 fieldInput，height 是文字区的高度。
func fieldArea(value *string, placeholder string, height float32) *ui.TextAreaElement {
	sig := ptrSignal(value, nil)
	in := fieldAreaSig(sig, placeholder, height)
	if value != nil {
		in.OnChange(func() { *value = sig.Peek() })
	}
	return in
}

// fieldAreaSig 是绑定信号的多行输入框，供 1.0 细粒度信号化界面直接使用。
func fieldAreaSig(sig *ui.Signal[string], placeholder string, height float32) *ui.TextAreaElement {
	liveFill := func() style.Color {
		_, pal := curPalette()
		return pal.fill
	}
	// 内边距放在 TextArea 自身而不是外层 box：这样自带滚动条贴近边框内侧，文字也留出右侧间距不压滚动条。
	box := ui.Column().Style(
		style.Radius(rControl),
		style.Background(liveFill),
		style.BorderWidth(focusRing),
		style.BorderColor(liveFill),
		style.FocusWithin(style.BorderColor(style.Palette.Focus)),
	)
	var in *ui.TextAreaElement
	box.Children(func() {
		in = ui.TextAreaBase(sig).Placeholder(placeholder)
		in.Element.Label(placeholder).Style(
			style.FontSize(fsBody),
			style.Padding(8, 12),
			style.Height(height+16),
			style.Radius(max(rControl-focusRing, 0)),
		)
	})
	return in
}

// fadeEdges 在可滚动列表的上下边各叠一条 24pt 的渐隐，提示那边还有内容；滚到头的那边不画。
// 在绘制时判断，滚动时不必重建界面也跟得上。bg 是列表所在的底色。
func fadeEdges(list ui.Element, s *ui.ScrollState, bg style.Color) ui.Element {
	const (
		h   = 24
		eps = 0.5
	)
	if s != nil {
		// 滚动位置在帧末写回 ScrollState；监听其变化触发重绘，保证渐隐边随滚动实时刷新。
		ui.Watch(func() [2]float32 { return [2]float32{s.Y(), s.MaxY()} }, func(_, _ [2]float32) {
			list.Repaint()
		})
	}
	return list.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if s == nil || s.MaxY() <= eps || r.W <= 0 || r.H <= 0 {
			return
		}
		c := p.Theme().Resolve(bg)
		if s.Y() > eps {
			p.FillGradient(ui.Rect{X: r.X, Y: r.Y, W: r.W, H: h}, ui.LinearGradient{From: c, To: c.Alpha(0), Angle: 180}, 0)
		}
		if s.MaxY()-s.Y() > eps {
			p.FillGradient(ui.Rect{X: r.X, Y: r.Y + r.H - h, W: r.W, H: h}, ui.LinearGradient{From: c.Alpha(0), To: c, Angle: 180}, 0)
		}
	})
}

// fadeHorizontalEdges 在横向滚动条（标签栏等）还有溢出内容的一侧叠一层缓动渐隐，
// 宽度随可滚余量平滑收放，避免标签在左缘或右侧按钮旁被硬截断。
func fadeHorizontalEdges(scroll ui.Element, s *ui.ScrollState, bg style.Color) ui.Element {
	const (
		maxFade = 24
		eps     = 0.5
	)
	if s != nil {
		ui.Watch(func() [2]float32 { return [2]float32{s.X(), s.MaxX()} }, func(_, _ [2]float32) {
			scroll.Repaint()
		})
	}
	return scroll.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if s == nil || s.MaxX() <= eps || r.W <= 0 || r.H <= 0 {
			return
		}
		c := p.Theme().Resolve(bg)
		capW := min(float32(maxFade), r.W/3)
		if x := s.X(); x > eps {
			w := min(capW, x*1.5)
			p.FillGradient(ui.Rect{X: r.X, Y: r.Y, W: w, H: r.H}, ui.LinearGradient{
				Angle: 90,
				Stops: []ui.GradientStop{
					{Color: c, At: 0},
					{Color: c.Alpha(0.62), At: 0.35},
					{Color: c.Alpha(0.2), At: 0.7},
					{Color: c.Alpha(0), At: 1},
				},
			}, 0)
		}
		if rem := s.MaxX() - s.X(); rem > eps {
			w := min(capW, rem*1.5)
			p.FillGradient(ui.Rect{X: r.X + r.W - w, Y: r.Y, W: w, H: r.H}, ui.LinearGradient{
				Angle: 90,
				Stops: []ui.GradientStop{
					{Color: c.Alpha(0), At: 0},
					{Color: c.Alpha(0.2), At: 0.3},
					{Color: c.Alpha(0.62), At: 0.65},
					{Color: c, At: 1},
				},
			}, 0)
		}
	})
}

// fadeIn 从左到右由透明渐变到 bgs 依次叠起来的底色（半透明的底要先垫下面那层），给浮在文字上的按钮做渐隐。
// 先合成一个不透明色再画一层渐变：逐层各画一遍渐变时，中段底层已压暗、上层还没盖回来，会凹出一块暗色。
func fadeIn(p *ui.Painter, r ui.Rect, bgs ...style.Color) {
	if len(bgs) == 0 {
		return
	}
	t := p.Theme()
	bg := t.Resolve(bgs[0])
	for _, c := range bgs[1:] {
		bg = t.Resolve(c).Over(bg)
	}
	p.FillGradient(r, ui.LinearGradient{From: bg.Alpha(0), To: bg, Angle: 90}, 0)
}

// 层级只有三档（docs/design.md），投影和描边都经这几个函数，别处不写 Shadow、InsetShadow。
// 深色下不画白框，用 1px 内高光（像边缘接到顶光）；浅色下是细外环加投影。

// elevCard 是卡片：不描边、不投影，靠和画布（canvas）的明度差分开。留着这个函数，卡片的层级规则只在一处。
func elevCard(e ui.Element) ui.Element { return e }

// elevFloat 是弹出来、盖在内容上面的东西：浮层和提示。只有它带投影，小而淡，够把它从底下分开就行。
func elevFloat(e ui.Element) ui.Element {
	t, p := curPalette()
	if t.Dark {
		return e.Style(style.Shadow(
			style.BoxShadow{Spread: hairline, Color: p.line, Inset: true},
			style.BoxShadow{Y: 6, Blur: 20, Color: p.shadow},
		))
	}
	return e.Style(
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
		style.Shadow(style.BoxShadow{Y: 4, Blur: 16, Color: p.shadow}),
	)
}

// elevFloatReactive 为 DialogBase / AttachTo 等非 Dynamic 浮层提供随主题自动更新的描边与投影，避免静态 curPalette() 未追踪读取。
func elevFloatReactive(e ui.Element) ui.Element {
	c := ui.Current()
	return e.Style(style.Dynamic(func() style.Attr {
		t := currentTheme(c)
		p := colors(t)
		if t != nil && t.Dark {
			return style.Of(
				style.BorderWidth(0),
				style.Shadow(
					style.BoxShadow{Spread: hairline, Color: p.line, Inset: true},
					style.BoxShadow{Y: 6, Blur: 20, Color: p.shadow},
				),
			)
		}
		return style.Of(
			style.BorderWidth(hairline),
			style.BorderColor(p.line),
			style.Shadow(style.BoxShadow{Y: 4, Blur: 16, Color: p.shadow}),
		)
	}))
}

// elevSheet 是从窗口底边升起的面板（Git 日志）：顶边一条线，不投影。
func elevSheet(e ui.Element) ui.Element {
	_, p := curPalette()
	return e.Style(style.BorderWidth(hairline, 0, 0, 0), style.BorderColor(p.line))
}

// elevAIPointerGlow 为投屏画布上的 AI 模拟指针提供强调色光晕投影。
func elevAIPointerGlow(e ui.Element, inner, outer style.Color) ui.Element {
	return e.Style(style.Shadow(
		style.BoxShadow{Blur: 6, Color: inner},
		style.BoxShadow{Blur: 12, Color: outer},
	))
}

// elevDarkFloat / elevDarkDock / elevDarkThumb 为投屏暗色舞台上的悬浮胶囊与滑块提供统一投影。
func elevDarkFloat(e ui.Element) ui.Element {
	return e.Style(style.Shadow(style.BoxShadow{Y: 3, Blur: 10, Color: style.RGBA(0, 0, 0, 0.45)}))
}

func elevDarkDock(e ui.Element) ui.Element {
	return e.Style(style.Shadow(style.BoxShadow{Y: 6, Blur: 18, Color: style.RGBA(0, 0, 0, 0.48)}))
}

func elevDarkThumb(e ui.Element) ui.Element {
	return e.Style(style.Shadow(style.BoxShadow{Y: 1, Blur: 4, Color: style.RGBA(0, 0, 0, 0.45)}))
}

// hline、vline 是兄弟元素之间的分隔线；容器自己的上下左右边界用 BorderWidth(hairline, …)。
// 列表、菜单里两组之间的线左右缩 6、上下留 4（Margin(4, 6)），和列表行的外边距对齐。
func hline() ui.Element {
	return ui.Box().Style(style.Height(hairline), style.NoShrink(true), style.Background(func() style.Color {
		_, pal := curPalette()
		return pal.line
	}))
}

func hlineColor(col style.Color) ui.Element {
	return ui.Box().Style(style.Height(hairline), style.NoShrink(true), style.Background(col))
}

func vline() ui.Element {
	_, p := curPalette()
	return ui.Box().Style(style.Width(hairline), style.NoShrink(true), style.Background(p.line))
}

const (
	// 分隔线悬停展开与收起动画参数：悬停短延迟防鼠标快速划过误闪，离开和按下拖拽零延迟即时响应。
	gripHoverDelay   = 70 * time.Millisecond
	gripExpandTime   = 140 * time.Millisecond
	gripCollapseTime = 110 * time.Millisecond
	gripDragInTime   = 120 * time.Millisecond
	gripBarThick     = float32(2)
)

// gripHighlight 为分隔线拖拽把手提供中心双向展开的高亮动画与统一绘制：
// 悬停经短延迟后从分隔线几何中点向两端展开并同步淡入，附柔和微光；离开立即向中点收回淡出；
// 按下拖拽跳过延迟即时展开，松手后若指针已离开则平滑收回。
type gripHighlight struct {
	grip        ui.Element
	anim        *ui.Animated
	c           *ui.Context
	cancelDelay func()
	hovered     bool
	dragging    bool
}

func newGripHighlight(grip ui.Element, initialDragging bool) *gripHighlight {
	initVal := float32(0)
	if initialDragging {
		initVal = 1
	}
	h := &gripHighlight{
		grip:     grip,
		anim:     ui.NewAnimated(initVal, ui.Animation{Duration: gripExpandTime, Ease: ui.EaseOut}),
		c:        ui.Current(),
		dragging: initialDragging,
	}
	ui.Watch(h.anim.Get, func(_, _ float32) { grip.Repaint() })
	ui.OnCleanup(h.clearDelay)
	return h
}

func (h *gripHighlight) clearDelay() {
	if h.cancelDelay != nil {
		h.cancelDelay()
		h.cancelDelay = nil
	}
}

func (h *gripHighlight) setHovered(in bool) {
	if h.hovered == in {
		return
	}
	h.hovered = in
	h.sync(false)
}

func (h *gripHighlight) setDragging(on bool) {
	if h.dragging == on {
		return
	}
	h.dragging = on
	h.sync(true)
}

func (h *gripHighlight) sync(immediate bool) {
	h.clearDelay()
	if h.dragging {
		h.anim.Animate(1, ui.Animation{Duration: gripDragInTime, Ease: ui.EaseOut})
		h.grip.Repaint()
		return
	}
	if h.hovered {
		// 已经展开或正在展开时无需再等延迟；从静息态悬停时延迟一拍避免鼠标划过误闪。
		if immediate || h.anim.Peek() > 0.01 {
			h.anim.Animate(1, ui.Animation{Duration: gripExpandTime, Ease: ui.EaseOut})
			h.grip.Repaint()
			return
		}
		h.cancelDelay = h.c.After(gripHoverDelay, func() {
			h.cancelDelay = nil
			if h.hovered && !h.dragging {
				h.anim.Animate(1, ui.Animation{Duration: gripExpandTime, Ease: ui.EaseOut})
				h.grip.Repaint()
			}
		})
		return
	}
	h.anim.Animate(0, ui.Animation{Duration: gripCollapseTime, Ease: ui.EaseOut})
	h.grip.Repaint()
}

// paint 按当前展开进度绘制居中分隔线高亮与柔光；vertical 为真画竖条，inset 为两端内缩（如圆角浮窗）。
func (h *gripHighlight) paint(pt *ui.Painter, r ui.Rect, vertical bool, inset float32) {
	p := h.anim.Peek()
	if p <= 0.004 {
		return
	}
	p = min(max(p, 0), 1)
	span := r.W - 2*inset
	if vertical {
		span = r.H - 2*inset
	}
	if span <= 0 {
		return
	}
	t := pt.Theme()
	accent := t.Accent
	thick := gripBarThick
	glowAlpha := float32(0.18)
	if !t.Dark {
		glowAlpha = 0.12
	}
	length := span * p
	var bar ui.Rect
	if vertical {
		midY := r.Y + r.H/2
		bar = ui.Rect{X: r.X + (r.W-thick)/2, Y: midY - length/2, W: thick, H: length}
	} else {
		midX := r.X + r.W/2
		bar = ui.Rect{X: midX - length/2, Y: r.Y + (r.H-thick)/2, W: length, H: thick}
	}
	radius := thick / 2
	pt.Shadow(bar, radius, 0, 0, 3.5, 0, accent.Alpha(glowAlpha*p))
	pt.Fill(bar, accent.Alpha(p), radius)
}

// resizeGrip 是在竖直分隔线（vline）上叠加的拖拽调宽热区：悬停或拖拽中自中点展开高亮竖条，
// 拖动时按窗口 X 增量回调 onDrag，松手或取消时回调 onEnd。
func resizeGrip(key string, onDrag func(dx float32), onEnd func()) ui.Element {
	grip := ui.Box().Key(key).Style(
		style.Position(style.Absolute),
		style.Top(0),
		style.Bottom(0),
		style.Left(-3),
		style.Width(7),
		style.Cursor(style.CursorResizeEW),
	)
	hl := newGripHighlight(grip, false)
	var held bool
	var lastX float32
	grip.OnHover(hl.setHovered)
	grip.OnPointer(func(ev ui.PointerEvent) {
		switch ev.Kind {
		case ui.PointerPress:
			if ev.Button == 0 {
				held = true
				lastX = ev.Window.X
				hl.setDragging(true)
			}
		case ui.PointerMove:
			if held {
				dx := ev.Window.X - lastX
				lastX = ev.Window.X
				if dx != 0 && onDrag != nil {
					onDrag(dx)
				}
			}
		case ui.PointerRelease, ui.PointerCancel:
			if held {
				held = false
				if onEnd != nil {
					onEnd()
				}
				hl.setDragging(false)
			}
		}
	})
	grip.Draw(func(pt *ui.Painter, r ui.Rect) {
		hl.paint(pt, r, true, 0)
	})
	return grip
}

// discComposerSurface 是群聊底部圆角输入卡：深色用 raised 轻抬，浅色用 band 柔底，聚焦时等宽切换焦点色不挤动布局。
func discComposerSurface(box ui.Element, focused bool) {
	t, p := curPalette()
	bg := p.band
	if t.Dark {
		bg = p.raised
	}
	focusRingStyle := style.Of(
		style.BorderColor(style.Palette.Focus),
		style.Shadow(style.BoxShadow{Spread: focusRing - hairline, Color: style.Palette.Focus, Inset: true}),
	)
	if focused {
		box.Style(style.Radius(rComposer), style.Background(bg), style.BorderWidth(hairline), focusRingStyle)
		return
	}
	box.Style(
		style.Radius(rComposer),
		style.Background(bg),
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
		style.FocusWithin(focusRingStyle),
	)
}

// chatComposerCardSurface 是对话视图底部静谧输入卡：浅色纯白轻抬、深色极淡前景铺底；
// 聚焦仅轻微提亮中性描边，不拉高饱和强调色粗框，对齐 Alma / HTML 原型静谧观感。
func chatComposerCardSurface(box ui.Element) {
	t, p := curPalette()
	bg := p.raised
	focusBorder := t.Text.Alpha(0.22)
	if t.Dark {
		bg = t.Text.Alpha(0.04)
		focusBorder = t.Text.Alpha(0.20)
	}
	box.Style(
		style.Radius(rCard),
		style.Background(bg),
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
		style.FocusWithin(style.BorderColor(focusBorder)),
	)
	elevCard(box)
}

// chatPromptBannerSurface 是权限审批与等待交互卡片使用的中性表面：无粗黄竖条与刺眼黄框，与输入卡圆角语言一致。
func chatPromptBannerSurface(box ui.Element) {
	t, _ := curPalette()
	chatPromptBannerSurfaceWith(box, t)
}

func chatPromptBannerSurfaceWith(box ui.Element, t *ui.Theme) {
	p := colors(t)
	box.Style(
		style.Radius(rCard),
		style.Background(p.raised),
		style.BorderWidth(hairline),
		style.BorderColor(p.line),
	)
	elevCard(box)
}

// chatPermOptionRow 是对齐 Alma/HTML PromptBanner 的纵向全宽编号选项行（序号 + 标题 + 副标题说明 + 键盘选中柔底）。
func chatPermOptionRow(num, label, detail, tip string, focused, danger, disabled bool) ui.Element {
	t, _ := curPalette()
	return chatPermOptionRowWith(t, num, label, detail, tip, focused, danger, disabled)
}

func chatPermOptionRowWith(t *ui.Theme, num, label, detail, tip string, focused, danger, disabled bool) ui.Element {
	p := colors(t)
	bg := style.Transparent
	hoverBg := p.wash
	if focused && !disabled {
		bg = p.fill
		hoverBg = p.fillHi
	}
	if disabled {
		hoverBg = bg
	}
	titleCol := style.Palette.Text
	if danger {
		titleCol = style.Palette.Danger
	}
	if disabled {
		titleCol = p.faint
	}
	row := ui.Row().Style(
		style.Width(style.Fill),
		style.MinHeight(sz(28)),
		style.Padding(4, 8),
		style.Gap(8),
		style.Radius(rControl),
		style.Align(style.Center),
		style.Background(bg),
		style.Hover(style.Background(hoverBg)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Disabled(disabled)
	if tip != "" {
		row.Tooltip(tip)
	}
	row.Children(func() {
		if num != "" {
			ui.Text(num).Style(
				style.Width(sz(16)),
				style.FontSize(fsSmall),
				style.Font(monoFont),
				style.FontFeatures("tnum"),
				style.TextColor(p.faint),
				style.TextAlign(style.Center),
				style.NoShrink(true),
			)
		}
		ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			smallText(label, titleCol, style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
			if detail != "" {
				smallText(detail, style.Palette.TextMuted, style.SingleLine(true))
			}
		})
	})
	return pressable(row)
}

// chatDiffAddBg / chatDiffDelBg 是对话工具详情与本轮改动 Diff 行的淡绿/淡红背景色。
func chatDiffAddBg(t *ui.Theme, p palette) style.Color {
	if t != nil && t.Dark {
		return p.sage.Alpha(0.14)
	}
	return p.sage.Alpha(0.11)
}

func chatDiffDelBg(t *ui.Theme, p palette) style.Color {
	if t != nil && t.Dark {
		return p.gitUntracked.Alpha(0.15)
	}
	return p.gitUntracked.Alpha(0.10)
}

// chatSendCircle 是对话输入卡右下角的圆形反色箭头发送钮：有输入时高对比反色，空输入时退为柔和淡底。
func chatSendCircle(label, tip string, disabled bool) ui.Element {
	t, _ := curPalette()
	return chatSendCircleWith(t, label, tip, disabled)
}

func chatSendCircleWith(t *ui.Theme, label, tip string, disabled bool) ui.Element {
	p := colors(t)
	size := sz(24)
	bg := t.Text
	hoverBg := t.Text.Alpha(0.85)
	fg := t.Background
	if disabled {
		bg = p.fill
		hoverBg = p.fill
		fg = p.faint
	}
	btn := ui.Row().Style(
		style.Width(size),
		style.Height(size),
		style.Radius(full(size)),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(bg),
		style.Hover(style.Background(hoverBg)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Tooltip(tip).Disabled(disabled).KeepFocus()
	btn.Children(func() {
		styledIcon(iconArrowUp, fsSmall, fg)
	})
	return pressable(btn)
}

// chatStopCircle 是对话输入卡右下角的红方块停止钮（对齐 agy 交互）：运行态常驻，点击中断生成并暂停排队。
func chatStopCircle(label, tip string, stopping, disabled bool) ui.Element {
	t, _ := curPalette()
	return chatStopCircleWith(t, reduceMotion(ui.Current()), label, tip, stopping, disabled)
}

func chatStopCircleWith(t *ui.Theme, still bool, label, tip string, stopping, disabled bool) ui.Element {
	size := sz(24)
	danger := style.Palette.Danger
	bgAlpha := float32(0.11)
	hoverAlpha := float32(0.20)
	if t != nil && t.Dark {
		bgAlpha = 0.16
		hoverAlpha = 0.26
	}
	bg := danger.Alpha(bgAlpha)
	hoverBg := danger.Alpha(hoverAlpha)
	if disabled {
		hoverBg = bg
	}
	btn := ui.Row().Style(
		style.Width(size),
		style.Height(size),
		style.Radius(full(size)),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(bg),
		style.BorderWidth(hairline),
		style.BorderColor(danger.Alpha(0.35)),
		style.Hover(style.Background(hoverBg)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Tooltip(tip).Disabled(disabled).KeepFocus()
	btn.Children(func() {
		if stopping {
			hexSpinnerWith(still, fsSmall, danger, label)
		} else {
			sq := sz(8)
			ui.Box().Style(
				style.Width(sq),
				style.Height(sq),
				style.Radius(rMicro),
				style.Background(danger),
				style.NoShrink(true),
			)
		}
	})
	return pressable(btn)
}

// 对话共享原语的语义色与透明度变体统一收口在 style.go，避免各视图散落色值字面量。
var (
	chatOverlayBackdrop   = style.RGBA(0, 0, 0, 0.56)
	chatAccentPillBg      = style.Palette.Accent.Alpha(0.14)
	chatAccentPillHoverBg = style.Palette.Accent.Alpha(0.22)
	chatDangerPillBg      = style.Palette.Danger.Alpha(0.12)
	chatDangerPillBorder  = style.Palette.Danger.Alpha(0.30)
	chatDangerPillHoverBg = style.Palette.Danger.Alpha(0.20)
)

func chatTranslucentCard(p palette) style.Color { return p.card.Alpha(0.92) }

func chatTaskEndedDotColor(p palette) style.Color { return p.sage.Alpha(0.65) }

func chatTimelineHighlightColor(c style.Color, alpha float32) style.Color {
	return c.Alpha(max(alpha, 0.45))
}

// chatActionIconButton 是轮次尾注与用户气泡悬停操作栏使用的极简圆形图标按钮。
func chatActionIconButton(ic *ui.SVG, label string, col style.Color) ui.Element {
	t, _ := curPalette()
	return chatActionIconButtonWith(t, ic, label, col)
}

func chatActionIconButtonWith(t *ui.Theme, ic *ui.SVG, label string, col style.Color) ui.Element {
	p := colors(t)
	size := compactBox()
	btn := ui.Row().Style(
		style.Width(size),
		style.Height(size),
		style.Radius(full(size)),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.NoShrink(true),
		style.Background(style.Transparent),
		style.TextColor(col),
		style.Hover(style.Background(p.wash), style.TextColor(style.Palette.Text)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Tooltip(label)
	btn.Children(func() {
		ui.Icon(ic).Style(style.FontSize(fsSmall), style.NoShrink(true))
	})
	return pressable(btn)
}

// chatStepRailPad / chatToolDetailIndent 是步骤时间线竖轨、展开详情与 M5 交互浮层的命名间距与尺寸常量。
const (
	chatStepRailMarginLeft    = 6
	chatStepRailPadLeft       = 12
	chatToolDetailPadLeft     = 24
	chatDiffLineNumWidth      = 44
	chatPermCmdFoldLines      = 12
	chatTimelineTickHeight    = 2
	chatTimelineTickPitch     = 10
	chatTimelineRailPadY      = 4
	chatTimelineRailHitWidth  = 30
	chatTimelinePreviewOffset = 8
	chatTimelineRailTop       = 216
	chatTimelineRailBottom    = 32
	chatTimelinePreviewWidth  = 296
	chatTermPeekWidth         = 640
	chatTermPeekMaxH          = 380
)

// chatTimelineTickAlpha 返回右侧时间线导轨单根刻度线相对主文字色的不透明度：
// 悬停导轨时仅当前刻度亮为主文字色（1.0），其余刻度统一压暗突出波峰；
// 静止态时视口内可见的轮次区间亮为中灰，视口外轮次保持暗灰。
func chatTimelineTickAlpha(dark, hovered, railHovered, inViewport bool) float32 {
	if railHovered {
		if hovered {
			return 1
		}
		if !dark {
			return 0.16
		}
		return 0.18
	}
	if inViewport {
		if !dark {
			return 0.50
		}
		return 0.55
	}
	if !dark {
		return 0.16
	}
	return 0.18
}

// chatTimelineTickColorAlpha 按插值后的不透明度返回时间线刻度绘制色。
func chatTimelineTickColorAlpha(alpha float32) style.Color {
	if alpha >= 0.999 {
		return style.Palette.Text
	}
	if alpha < 0 {
		alpha = 0
	}
	return style.Palette.Text.Alpha(alpha)
}

// chatTimelineTickColor 返回右侧时间线导轨单根刻度线的配色。
func chatTimelineTickColor(dark, hovered, railHovered, inViewport bool) style.Color {
	return chatTimelineTickColorAlpha(chatTimelineTickAlpha(dark, hovered, railHovered, inViewport))
}

// chatTimelinePreviewSurface 应用时间线导轨悬停预览浮卡的沉静表面样式（圆角、柔和抬升底色与浮层投影）。
func chatTimelinePreviewSurface(e ui.Element, animateEnter bool) ui.Element {
	if animateEnter {
		return floating(e)
	}
	return floatingStatic(e)
}

func chatTimelinePreviewSurfaceReactive(e ui.Element, animateEnter bool) ui.Element {
	if animateEnter {
		return floatingReactive(e)
	}
	return floatingStaticReactive(e)
}

var chatCrossfadeFrames = []ui.Keyframe{{At: 0, Value: 0}, {At: 140 * time.Millisecond, Value: 1, Ease: ui.EaseOut}}

// chatPaneFadeIn 为 A/B 面切换挂上轻柔 140ms 淡入过渡，消除生硬硬切。
func chatPaneFadeIn(e ui.Element) ui.Element {
	return e.Style(ui.LiveOpacity(ui.Keyframes(chatCrossfadeFrames, ui.KeyframeOptions{NonMotion: true})))
}

// chatHitBg / chatHitBorder 是历史搜索命中定位与导轨跳转闪 highlight 的轻柔大面积底色与细描边，
// 避免直接复用小徽标 20% 浓度的 soft(t, p.honey) 导致整段回复发黄发闷。
func chatHitBg(t *ui.Theme, p palette) style.Color {
	if t != nil && t.Dark {
		return p.honey.Alpha(0.07)
	}
	return p.honey.Alpha(0.06)
}

func chatHitBorder(t *ui.Theme, p palette) style.Color {
	if t != nil && t.Dark {
		return p.honey.Alpha(0.16)
	}
	return p.honey.Alpha(0.18)
}

// chatFindMatchBg 是对话内 ⌘F 查找当前命中行的柔和提示底色。
func chatFindMatchBg(t *ui.Theme, p palette) style.Color {
	if t != nil && t.Dark {
		return p.honey.Alpha(0.08)
	}
	return p.honey.Alpha(0.07)
}

// chatScrollBottomButton 是对齐 Alma 的紧凑 28pt 圆形/未读数回到底部浮钮。
func chatScrollBottomButton(unread int, working bool, label, tip string) ui.Element {
	_, p := curPalette()
	h := sz(28)
	compact := unread == 0 && !working
	btn := ui.Row().Key("card-jump-latest").Style(
		style.Height(h),
		style.Radius(full(h)),
		style.Background(p.raised),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Hover(style.Background(p.fillHi)),
		hoverColorTransition,
	).Role(ui.RoleButton).Label(label).Tooltip(tip)
	if compact {
		btn.Style(style.Width(h))
	} else {
		btn.Style(style.Padding(0, 8), style.Gap(4))
	}
	pressable(btn)
	elevFloat(btn)
	btn.Children(func() {
		if unread > 0 {
			smallText(fmt.Sprintf("%d", unread), style.Palette.Accent, style.Font(monoFont), style.FontFeatures("tnum"), style.FontWeight(style.Weight(fwMedium)), style.SingleLine(true))
		} else if working {
			dot := sz(6)
			ui.Box().Style(style.Width(dot), style.Height(dot), style.Radius(full(dot)), style.Background(style.Palette.Accent), style.NoShrink(true))
		}
		styledIcon(iconArrowDown, fsSmall, style.Palette.TextMuted)
	})
	return btn
}

// imageOutline 给图片加一层极淡的纯黑/纯白内描边，避免带色偏的中性灰让白底/黑底图边缘显脏。
func imageOutline(radius float32) ui.Element {
	stroke := black.Alpha(0.1)
	if curTheme().Dark {
		stroke = white.Alpha(0.1)
	}
	return ui.Box().Style(style.Position(style.Absolute), style.Top(0), style.Right(0), style.Bottom(0), style.Left(0), style.Radius(radius), style.Shadow(style.BoxShadow{Spread: hairline, Color: stroke, Inset: true})).PassThrough(true)
}

// fieldBorder 画聚焦框。没聚焦时用和底一样的颜色，看着没有框，尺寸却和聚焦时相同。
func fieldBorder(box ui.Element, focused bool, fill, focus style.Color) {
	if focused {
		box.Style(style.BorderWidth(focusRing), style.BorderColor(focus))
		return
	}
	box.Style(
		style.BorderWidth(focusRing),
		style.BorderColor(fill),
		style.FocusWithin(style.BorderColor(focus)),
	)
}

// pendingLabel 是"待处理"三个字：界面上唯一用琥珀色的文字。
func pendingLabel() ui.Element {
	_, p := curPalette()
	return smallText(L().TermPending(), p.honey, style.FontWeight(style.Weight(fwBold)))
}

// doneLabel 是"已完成"三个字，和"待处理"一样是要你看一眼的状态，用强调色。
func doneLabel() ui.Element {
	return smallText(L().TermDone(), style.Palette.Accent, style.FontWeight(style.Weight(fwBold)))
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

// wsIcon 返回工作区在侧栏与标签里的单色图标：草稿是笔与底线，worktree 是分支，主工作区是文件夹。
func (a *app) wsIcon(w *workspace) *ui.SVG {
	if w != nil && (w.ID == chatVirtualID || a.isChat(w.ID)) {
		return iconScratch
	}
	if a.isWorktree(w) {
		return iconBranch
	}
	return iconFolder
}

// markSpans 把 text 按 marks（markRanges 的结果）切成几段，命中的段铺上 mark 底色，其余沿用 base 的样式。
func markSpans(text string, marks [][2]int, base ui.Span, mark style.Color) []ui.Span {
	out := make([]ui.Span, 0, 2*len(marks)+1)
	last := 0
	for _, m := range marks {
		s := base
		s.Text = text[last:m[0]]
		out = append(out, s)
		s.Text = text[m[0]:m[1]]
		s.Style = style.Of(base.Style, style.Background(mark))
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
func card() ui.Element {
	_, p := curPalette()
	return elevCard(ui.Column().Style(style.Background(p.card), style.Radius(rCard)))
}

// emptyCard 是页面没有内容时居中的说明卡片：只靠底色和画布分开，不描边。
func emptyCard() ui.Element {
	_, p := curPalette()
	// 统一空状态卡片的最小宽高与内边距，让历史/定时任务/首次引导间切换时卡片轮廓与顶部图标不跳动。
	return ui.Column().Style(
		style.Background(p.card),
		style.Radius(rCard),
		style.MinWidth(sz(260)),
		style.MaxWidth(440),
		style.MinHeight(sz(192)),
		style.Padding(24),
		style.Gap(12),
	)
}

// mutedText 返回小号次要说明文字（fsSmall + TextMuted），可追加额外样式。
func mutedText(text string, extra ...style.Attr) ui.Element {
	e := ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(style.Palette.TextMuted))
	if len(extra) > 0 {
		e.Style(extra...)
	}
	return e
}

// bodyText 返回正文文字（fsBody），可追加额外样式。
func bodyText(text string, extra ...style.Attr) ui.Element {
	e := ui.Text(text).Style(style.FontSize(fsBody))
	if len(extra) > 0 {
		e.Style(extra...)
	}
	return e
}

// smallText 返回指定字色的小号文字（fsSmall + col），可追加额外样式。
func smallText(text string, col style.Color, extra ...style.Attr) ui.Element {
	e := ui.Text(text).Style(style.FontSize(fsSmall), style.TextColor(col))
	if len(extra) > 0 {
		e.Style(extra...)
	}
	return e
}

// styledIcon 返回固定不压缩的图标元素（FontSize(size) + TextColor(col) + NoShrink），可追加额外样式。
func styledIcon(svg *ui.SVG, size float32, col style.Color, extra ...style.Attr) ui.Element {
	e := ui.Icon(svg).Style(style.FontSize(size), style.TextColor(col), style.NoShrink(true))
	if len(extra) > 0 {
		e.Style(extra...)
	}
	return e
}

// emptyStateKubai 渲染居中空状态列（顶部为 Kubai 拟物分层大图标，悬停带原生微动效）。
func emptyStateKubai(icon *kubai.Icon, title, sub string, action func()) ui.Element {
	var visual func()
	if icon != nil {
		visual = func() { kubaiEmptyIcon(icon, tileLarge(), style.Palette.Accent) }
	}
	return emptyStateVisual(visual, title, sub, action)
}

func emptyStateVisual(visual func(), title, sub string, action func()) ui.Element {
	return ui.Column().Style(style.Grow(1), style.Align(style.Center), style.Justify(style.Center), style.Padding(24, 16), style.Gap(12)).Children(func() {
		if visual != nil {
			visual()
		}
		if sub != "" {
			ui.Column().Style(style.Gap(6), style.Align(style.Center), style.MaxWidth(sz(380))).Children(func() {
				if title != "" {
					titleText(title, fsTitle)
				}
				bodyText(sub, style.TextColor(style.Palette.TextMuted), style.LineHeight(1.5), style.TextAlign(style.Center))
			})
		} else if title != "" {
			titleText(title, fsTitle)
		}
		if action != nil {
			action()
		}
	})
}

// anchoredDialog 是顶偏置锚定的模态对话框（视觉样式与 ui.Dialog 一致，但垂直改为距顶固定比例锚定而非上下居中）：
// 当页签切换或表单分支增删字段导致弹窗高度变化时，顶部标题、Tab 条与搜索框的 Y 坐标保持不动，彻底消除上下跳动。
func anchoredDialog(open *ui.Signal[bool], topRatio float32, fn func(panel ui.Element)) {
	if topRatio <= 0 {
		topRatio = 0.11
	}
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		c := ui.Current()
		backdrop.Style(
			style.Align(style.Center),
			style.Justify(style.Start),
			style.Background(style.RGBA(0, 0, 0, 0.4)),
			style.Dynamic(func() style.Attr {
				wh := c.Size().Get().Height
				top := max(float32(20), min(wh*topRatio, float32(92)))
				return style.Padding(top, 24, 24, 24)
			}),
		)
		panel.Style(
			style.MinWidth(280),
			style.MaxWidth(560),
			style.MaxHeight(style.Percent(100)),
			style.Shrink(1),
			style.MinHeight(0),
			style.Padding(dialogPad),
			style.Gap(12),
			style.Radius(rCard),
			style.Background(style.Palette.Background),
			style.BorderWidth(1),
			style.BorderColor(style.Palette.Border),
			style.Shadow(style.BoxShadow{Y: 12, Blur: 40, Color: style.RGBA(0, 0, 0, 0.25)}),
		)
		fn(panel)
	})
}

// dialogFooter 渲染对话框底部右对齐操作栏（取消按钮 + 主操作闭包，Gap(8)）。
// primary 以闭包传入，确保主按钮在底部行上下文内挂载到同一行。
func dialogFooter(cancelLabel string, onCancel func(), primary func()) ui.Element {
	return ui.Row().Style(style.Gap(8), style.Justify(style.End), style.Padding(8, 0, 0, 0), style.NoShrink(true)).Children(func() {
		if cancelLabel != "" {
			btn := pressable(textButton(cancelLabel))
			if onCancel != nil {
				btn.OnClick(onCancel)
			}
		}
		if primary != nil {
			primary()
		}
	})
}

// titleText 是页面、对话框和卡片的标题，用 fwBold 字重（跟着设置里的字重走）。
func titleText(text string, size float32) ui.Element {
	return ui.Text(text).Style(style.FontSize(size), style.FontWeight(style.Weight(fwBold)))
}

// cardTitle 是卡片里一节的标题。
func cardTitle(title string) ui.Element {
	return titleText(title, fsBody)
}

// band 是主区域顶上的一条栏：页面标题和操作，可以拖动窗口。
func (a *app) band(fn func()) ui.Element {
	_, p := curPalette()
	_, bandBg, _ := chromeColors(a.windowOwner().state.ThemeMaterial)
	return ui.Row().Style(
		style.Height(titleHeight()),
		style.NoShrink(true),
		style.Dynamic(func() style.Attr { return style.Padding(0, 16, 0, 20+a.barInset()) }),
		style.Gap(8), style.Background(bandBg), style.BorderColor(p.line), style.BorderWidth(0, 0, hairline, 0),
	).DragWindow().Children(fn)
}

// selectedBg 给列表里的一行加选中和悬停的底：选中是强调色淡底，不画竖条。
func selectedBg(row ui.Element, selected bool) ui.Element {
	_, p := curPalette()
	if selected {
		return row.Style(style.Background(p.tint), hoverColorTransition)
	}
	return row.Style(style.Background(style.Transparent), style.Hover(style.Background(p.wash)), hoverColorTransition)
}

// selectedFocusBg 为随列表焦点显隐的键盘光标行绑定响应式背景色：
// 借助 list.FocusWithin() 自身的焦点信号仅原地刷新该行底色，不重建列表也不打断外部点击/拖拽。
func selectedFocusBg(row ui.Element, pinned, isCursor bool, list ui.Element) ui.Element {
	if pinned || !isCursor {
		return selectedBg(row, pinned)
	}
	_, p := curPalette()
	return row.Style(style.Background(func() style.Color {
		if list.FocusWithin() {
			return p.tint
		}
		return style.Transparent
	}), style.Hover(style.Background(p.wash)), hoverColorTransition)
}

// selectedColor 返回选中/静息态对应的列表行底色；需要随悬停动画自绘底色时用 selectedColorAnim。
func selectedColor(row ui.Element, selected bool) style.Color {
	_, p := curPalette()
	if selected {
		return p.tint
	}
	return style.Transparent
}

// selectedColorAnim 返回跟踪 row 悬停态的平滑动画底色，供自绘底色的列表行使用。
func selectedColorAnim(row ui.Element, selected bool) *ui.AnimatedColor {
	_, p := curPalette()
	if selected {
		return ui.NewAnimatedColor(p.tint, hover)
	}
	col := ui.NewAnimatedColor(style.Transparent, hover)
	row.OnHover(func(in bool) {
		if in {
			col.Set(p.wash)
		} else {
			col.Set(style.Transparent)
		}
	})
	ui.Watch(col.Get, func(_, _ style.Color) { row.Repaint() })
	return col
}

// tile 是带底色的方形图标，用在卡片标题旁边。
func tile(icon *ui.SVG, size float32, bg, fg style.Color) ui.Element {
	return ui.Box().Style(style.Width(size), style.Height(size), style.Radius(size*0.26), style.Background(bg), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		ui.Icon(icon).Style(style.FontSize(size*0.52), style.TextColor(fg))
	})
}

// agentTile 是 agent 的色块图标。
func agentTile(agent string, size float32) ui.Element {
	return agentIcon(agent, size).Tooltip(agentTitle(agent))
}

const parkedTileOpacity = 0.55

// sessionAgentTile 同 agentTile；parked 时降低底层色块透明度，pinned 时在右上角叠图钉角标，
// lark 时在左下角叠白底官方三色飞书角标，外圈均用所在区域底色抠出细边。
func sessionAgentTile(agent string, size float32, pinned, parked, lark bool, ringBg style.Color) ui.Element {
	return sessionTileWithBadges(size, pinned, parked, lark, ringBg, func() ui.Element {
		return agentTile(agent, size)
	})
}

// sessionTerminalTile 为终端渲染行首/标签图标：绑定全局角色时显示圆形角色头像，否则回退为引擎色块，统一叠加固定/休眠/飞书角标。
func (a *app) sessionTerminalTile(term terminalInfo, iconAgent string, size float32, pinned, parked, lark bool, ringBg style.Color) ui.Element {
	if term.BotID != "" {
		a.ensureRolesLoaded()
		if role := a.findGlobalRole(term.BotID); role != nil {
			tip := role.Name
			if iconAgent != "" {
				tip = role.Name + " · " + agentTitle(iconAgent)
			}
			return sessionTileWithBadges(size, pinned, parked, lark, ringBg, func() ui.Element {
				return a.roleAvatar(*role, size).Tooltip(tip)
			})
		}
	}
	return sessionAgentTile(iconAgent, size, pinned, parked, lark, ringBg)
}

func sessionTileWithBadges(size float32, pinned, parked, lark bool, ringBg style.Color, drawBase func() ui.Element) ui.Element {
	if !pinned && !parked && !lark {
		return drawBase()
	}
	t := curTheme()
	wrap := ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true))
	wrap.Children(func() {
		base := drawBase()
		if parked {
			base.Style(ui.LiveOpacity(parkedTileOpacity))
		}
		if pinned {
			// 右上角精致小圆底角标，外圈用所在区域底色抠出细边，避免与各家品牌色块混在一起。
			badge := min(max(float32(7), size*0.42), float32(16))
			ring := badge + 1.5
			offset := -ring * 0.26
			ui.Box().Style(style.Position(style.Absolute), style.Top(offset), style.Right(offset), style.Width(ring), style.Height(ring), style.Radius(full(ring)), style.Background(ringBg), style.Align(style.Center), style.Justify(style.Center)).PassThrough(true).Children(func() {
				ui.Box().Style(style.Width(badge), style.Height(badge), style.Radius(full(badge)), style.Background(style.Palette.Accent), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					ui.Icon(iconPinBadge).Style(style.FontSize(badge*0.72), style.TextColor(style.Palette.AccentText))
				})
			})
		}
		if lark {
			// 左下角白底官方三色飞书角标，与右上角图钉成对角线排布，且不挤占右侧标题文字间距；浅底上加淡细边保持轮廓清晰。
			larkSize := min(max(float32(8), size*0.5), float32(16))
			larkRing := larkSize + 1.5
			larkOffset := -larkRing * 0.28
			glyph := larkSize * 0.76
			ui.Box().Style(style.Position(style.Absolute), style.Bottom(larkOffset), style.Left(larkOffset), style.Width(larkRing), style.Height(larkRing), style.Radius(full(larkRing)), style.Background(ringBg), style.Align(style.Center), style.Justify(style.Center)).PassThrough(true).Children(func() {
				dot := ui.Box().Style(style.Width(larkSize), style.Height(larkSize), style.Radius(full(larkSize)), style.Background(white), style.Align(style.Center), style.Justify(style.Center))
				if !t.Dark {
					dot.Style(style.Shadow(style.BoxShadow{Spread: hairline, Color: black.Alpha(0.14), Inset: true}))
				}
				dot.Children(func() {
					ui.Image(iconLarkBadge).Fit(ui.Contain).Style(style.Width(glyph), style.Height(glyph))
				})
			})
		}
	})
	return wrap
}

// larkIcon 按官方三色绘制飞书渠道图标，供群聊卡片等位置替代文字标签使用。
func larkIcon(size float32, label string) ui.Element {
	return ui.Image(iconLarkBadge).Fit(ui.Contain).Style(style.Width(size), style.Height(size), style.NoShrink(true)).Label(label).Tooltip(label)
}

// agentIcon 是不带悬停提示的 agentTile，用在旁边已经写着名字或用不着提示的地方。
func agentIcon(agent string, size float32) ui.Element {
	if agent == "codex" {
		// Codex 采用白底配官方紫蓝渐变花瓣彩标，白底在浅色卡片上描一圈细边。
		return ui.Box().Style(
			style.Width(size), style.Height(size), style.Radius(size*0.26),
			style.Background(white), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
			style.Shadow(style.BoxShadow{Spread: hairline, Color: black.Alpha(0.12), Inset: true}),
		).Children(func() {
			if svg := aiBrandSVG("codex", true); svg != nil {
				glyph := size * 0.68
				ui.Image(svg).Fit(ui.Contain).Style(style.Width(glyph), style.Height(glyph))
			} else {
				ui.Icon(iconCodex).Style(style.FontSize(size*0.52), style.TextColor(black))
			}
		})
	}
	icon, bg, fg := iconTerminal, style.Palette.SurfacePressed, style.Palette.Text
	switch agent {
	case "claude":
		icon, bg, fg = iconClaude, style.Hex("#D97757"), white
	case "grok":
		icon, bg, fg = iconGrok, style.Palette.Text, style.Palette.Background
	case "antigravity":
		icon, bg, fg = iconAntigravity, style.Hex("#4285F4"), white
	case "opencode":
		icon, bg, fg = iconOpenCode, style.Hex("#211E1E"), white
	}
	e := tile(icon, size, bg, fg)
	if agent == "opencode" {
		// 深色底在深色卡片上容易融掉，描一圈浅细边
		e.Style(style.Shadow(style.BoxShadow{Spread: hairline, Color: white.Alpha(0.14), Inset: true}))
	}
	return e
}

// cjkLift 把按钮里的文字往上提：中文字形来自苹方回退，在系统字体的行框里偏低，按行框居中看起来下沉约 1pt。
const cjkLift = 1

// softHover 返回语义色淡底按钮的悬停底色（深色主题下略浓）。
func softHover(t *ui.Theme, c style.Color) style.Color {
	if t.Dark {
		return c.Alpha(0.28)
	}
	return c.Alpha(0.18)
}

func accentButtonAttrs(p palette) []style.Attr {
	return []style.Attr{
		style.TextColor(style.Palette.AccentText),
		style.Pressed(style.Background(style.Palette.AccentPressed)),
		style.Disabled(style.Background(p.fill), style.TextColor(p.faint), style.Opacity(1)),
	}
}

type styledButtonSpec struct {
	height, radius, fontSize float32
	pad                      style.Attr
	bg, hoverBg              style.Color
	icon                     *ui.SVG
	iconGap                  float32
	iconColor                style.Color
	textColor                style.Color
	extra                    []style.Attr
}

// styledButton 统一构造 Posse 自绘按钮（常规/紧凑/胶囊/图标/语义变体），保持字号、中文字体抬升与悬停过渡一致。
func styledButton(label string, sp styledButtonSpec) ui.Element {
	attrs := make([]style.Attr, 0, 9+len(sp.extra))
	attrs = append(attrs,
		style.Height(sp.height),
		sp.pad,
		style.Radius(sp.radius),
		style.Background(sp.bg),
	)
	if sp.hoverBg != (style.Color{}) {
		attrs = append(attrs, style.Hover(style.Background(sp.hoverBg)))
	}
	attrs = append(attrs, hoverColorTransition, style.NoShrink(true))
	if sp.icon != nil {
		attrs = append(attrs, style.Gap(sp.iconGap), style.Align(style.Center))
	}
	attrs = append(attrs, sp.extra...)
	b := ui.ButtonBase().Style(attrs...).Label(label)
	b.Children(func() {
		if sp.icon != nil {
			iconCol := sp.iconColor
			if iconCol == (style.Color{}) {
				iconCol = style.Palette.TextMuted
			}
			styledIcon(sp.icon, sp.fontSize, iconCol)
		}
		tAttrs := []style.Attr{
			style.FontSize(sp.fontSize),
			style.FontWeight(style.Weight(fwMedium)),
			style.Margin(0, 0, 2*cjkLift, 0),
			style.SingleLine(true),
		}
		if sp.textColor != (style.Color{}) {
			tAttrs = append(tAttrs, style.TextColor(sp.textColor))
		}
		ui.Text(label).Style(tAttrs...)
	})
	return b
}

// textButton 是次级按钮：无边框的填充底。它常放在卡片、对话框这些有框的容器里，再加框就是框里套框。
func textButton(label string) ui.Element {
	_, p := curPalette()
	return styledButton(label, styledButtonSpec{
		height: sz(28), radius: rControl, fontSize: fsBody, pad: style.Padding(0, 12),
		bg: p.fill, hoverBg: p.fillHi,
	})
}

// accentButton 是主按钮（mygo 的 PrimaryButton），上内边距少 cjkLift、下内边距多 cjkLift；一屏里只放一个。
// 禁用态统一退回中性填充底与弱字色，避免半透明强调色叠在深色底上变成暗底暗字。
func accentButton(label string) ui.Element {
	_, p := curPalette()
	return liftButton(ui.PrimaryButton(label)).Style(
		style.Radius(rControl),
		style.Disabled(style.Background(p.fill), style.TextColor(p.faint), style.Opacity(1)),
		hoverColorTransition,
	)
}

// accentMenuButton 是带右侧下拉箭头的实心主操作菜单按钮（与 accentButton 同高同色，用于收拢同类新建入口）。
func accentMenuButton(label string) ui.Element {
	_, p := curPalette()
	attrs := append([]style.Attr{
		style.Height(sz(28)),
		style.Padding(0, 8, 0, 12),
		style.Gap(4),
		style.Radius(rControl),
		style.Align(style.Center),
		style.Background(style.Palette.Accent),
		style.Hover(style.Background(style.Palette.AccentHover)),
		hoverColorTransition,
		style.NoShrink(true),
	}, accentButtonAttrs(p)...)
	b := ui.ButtonBase().Style(attrs...).Label(label)
	b.Children(func() {
		ui.Text(label).Style(
			style.FontSize(fsBody),
			style.FontWeight(style.Weight(fwMedium)),
			style.Margin(0, 0, 2*cjkLift, 0),
			style.SingleLine(true),
		)
		styledIcon(iconDown, fsSmall, style.Palette.AccentText)
	})
	return b
}

// compactButton 是放在 rCard 卡片或紧凑工具条里的次级按钮（高度 sz(24)、圆角 rRow 与外层 rCard 同心）。
func compactButton(label string) ui.Element {
	_, p := curPalette()
	return styledButton(label, styledButtonSpec{
		height: sz(24), radius: rRow, fontSize: fsSmall, pad: style.Padding(0, 8),
		bg: p.fill, hoverBg: p.fillHi,
	})
}

// compactTintButton 是轻量强调的紧凑按钮（与 compactButton 同高同圆角，tint 淡底配强调色字）。
func compactTintButton(label string) ui.Element {
	t, p := curPalette()
	return styledButton(label, styledButtonSpec{
		height: sz(24), radius: rRow, fontSize: fsSmall, pad: style.Padding(0, 8),
		bg: p.tint, hoverBg: softHover(t, style.Palette.Accent), textColor: style.Palette.Accent,
	})
}

// compactTintPillButton 是嵌在全圆角状态胶囊内的紧凑强调按钮（与外层 sz(36) 胶囊 + 6px 内边距同心）。
func compactTintPillButton(ic *ui.SVG, label string) ui.Element {
	t, p := curPalette()
	h := sz(24)
	pad := style.Padding(0, 12)
	if ic != nil {
		pad = style.Padding(0, 12, 0, 8)
	}
	return styledButton(label, styledButtonSpec{
		height: h, radius: full(h), fontSize: fsSmall, pad: pad,
		icon: ic, iconGap: 4, iconColor: style.Palette.Accent,
		bg: p.tint, hoverBg: softHover(t, style.Palette.Accent), textColor: style.Palette.Accent,
	})
}

// compactDangerButton 是放在卡片里的紧凑危险按钮（用于权限审批「拒绝」等动作，红字配淡红底）。
func compactDangerButton(label string) ui.Element {
	t := curTheme()
	return styledButton(label, styledButtonSpec{
		height: sz(24), radius: rRow, fontSize: fsSmall, pad: style.Padding(0, 8),
		bg: soft(t, style.Palette.Danger), hoverBg: softHover(t, style.Palette.Danger), textColor: style.Palette.Danger,
	})
}

// compactIconButton 是带前置小图标的紧凑按钮（与 compactButton 同高同圆角，用于 "+ 新建" 等顶栏动作）。
func compactIconButton(ic *ui.SVG, label string) ui.Element {
	_, p := curPalette()
	return styledButton(label, styledButtonSpec{
		height: sz(24), radius: rRow, fontSize: fsSmall, pad: style.Padding(0, 8, 0, 6),
		bg: p.fill, hoverBg: p.fillHi, icon: ic, iconGap: 4,
	})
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
func themeEditorBadge() ui.Element {
	s := themeEditorBadgeSize()
	return ui.Box().Style(
		style.Width(s), style.Height(s), style.Radius(rControl),
		style.Background(func() style.Color {
			_, pal := curPalette()
			return pal.tint
		}),
		style.BorderWidth(hairline), style.BorderColor(style.Palette.Accent.Alpha(0.24)),
		style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
	).Children(func() {
		styledIcon(iconPalette, navigationIcon(), style.Palette.Accent)
	})
}

// themeEditorAppearancePill 是主题编辑器顶栏右侧的「浅色主题 / 深色主题」切换胶囊。
func themeEditorAppearancePill(ic *ui.SVG, label string) ui.Element {
	t, p := curPalette()
	h := themeEditorPillHeight()
	bg := p.card
	if t.Dark {
		bg = p.fill
	}
	return styledButton(label, styledButtonSpec{
		height: h, radius: full(h), fontSize: fsSmall, pad: style.Padding(0, 12),
		bg: bg, hoverBg: p.fillHi, icon: ic, iconGap: 6,
		extra: []style.Attr{style.BorderWidth(hairline), style.BorderColor(p.line)},
	})
}

// themeEditorPreviewChip 是内嵌 HSV 选色面板标题行的当前颜色圆角方块预览。
func themeEditorPreviewChip(col plugin.RGBA) ui.Element {
	s := themeEditorPreviewChipSize()
	border := black.Alpha(0.14)
	if curTheme().Dark {
		border = white.Alpha(0.18)
	}
	return ui.Box().Style(style.Width(s), style.Height(s), style.Radius(rRow), style.Background(pluginColor(col)), style.BorderWidth(hairline), style.BorderColor(border), style.NoShrink(true))
}

// themeEditorSliderThumbRadius 返回水平色相/明度滑条圆滑块半径，供绘制与拖拽坐标换算保持一致。
func themeEditorSliderThumbRadius() float32 { return sz(6.5) }

// themeEditorNameBox 为主题编辑器顶部标题输入盒提供常规细框与聚焦柔光描边，避免聚焦时挤动内容。
func themeEditorNameBox(box ui.Element, focused bool) {
	focusStyle := style.Of(
		style.BorderColor(style.Palette.Focus),
		style.Shadow(
			style.BoxShadow{Spread: focusRing - hairline, Color: style.Palette.Focus, Inset: true},
			style.BoxShadow{Blur: 6, Color: style.Palette.Focus.Alpha(0.28)},
		),
	)
	if focused {
		box.Style(style.BorderWidth(hairline), focusStyle)
		return
	}
	box.Style(
		style.BorderWidth(hairline),
		style.BorderColor(func() style.Color {
			_, pal := curPalette()
			return pal.line
		}),
		style.FocusWithin(focusStyle),
	)
}

// themeEditorSwatchCard 用 DrawOver 给主题编辑器单张 22 色卡画零抖动描边：
// 常规 1px 细线，悬停微亮，选中 1.8pt 强调描边+淡辉光，错误态危险红描边。
func themeEditorSwatchCard(card ui.Element, active, invalid bool) {
	t := curTheme()
	baseLine := black.Alpha(0.11)
	if t.Dark {
		baseLine = white.Alpha(0.12)
	}
	hoverBorder := t.TextMuted.Alpha(0.45)
	accent := t.Accent
	danger := t.Danger
	var hov *ui.Animated
	if !active && !invalid {
		hov = hoverProgress(card)
	}
	card.DrawOver(func(painter *ui.Painter, r ui.Rect) {
		switch {
		case invalid:
			painter.Shadow(r, rRow, 0, 0, 5, 0, danger.Alpha(0.28))
			painter.Border(r, danger, 1.8, rRow)
		case active:
			painter.Shadow(r, rRow, 0, 0, 6, 0, accent.Alpha(0.28))
			painter.Border(r, accent, 1.8, rRow)
		default:
			painter.Border(r, baseLine.Mix(hoverBorder, hov.Peek()), hairline, rRow)
		}
	})
}

// themeEditorSwatchDivider 是单张色卡内色块与十六进制区之间的极淡中性细线，
// 即使色块接近底色（如纯黑/纯白）也能保持干净边界。
func themeEditorSwatchDivider() ui.Element {
	col := black.Alpha(0.08)
	if curTheme().Dark {
		col = white.Alpha(0.10)
	}
	return ui.Box().Style(style.Height(hairline), style.NoShrink(true), style.Background(col))
}

// pillButton 是主题编辑器底栏用的 macOS 风格次级全圆角胶囊按钮。
func pillButton(label string) ui.Element {
	_, p := curPalette()
	h := sz(30)
	return styledButton(label, styledButtonSpec{
		height: h, radius: full(h), fontSize: fsBody, pad: style.Padding(0, 16),
		bg: p.fill, hoverBg: p.fillHi,
		extra: []style.Attr{style.BorderWidth(hairline), style.BorderColor(p.line)},
	})
}

// pillGhostButton 是主题编辑器底栏左端轻柔动作按钮（如还原），不抢主按钮视觉重心。
func pillGhostButton(label string, disabled bool) ui.Element {
	_, p := curPalette()
	h := sz(30)
	return styledButton(label, styledButtonSpec{
		height: h, radius: full(h), fontSize: fsBody, pad: style.Padding(0, 16),
		bg: p.fill,
		extra: []style.Attr{
			style.TextColor(style.Palette.TextMuted),
			style.Hover(style.Background(p.fillHi), style.TextColor(style.Palette.Text)),
			style.Disabled(style.Background(p.fill.Alpha(0.65)), style.TextColor(style.Palette.TextMuted.Alpha(0.55)), style.Opacity(1)),
		},
	}).Disabled(disabled)
}

// pillDangerButton 是主题编辑器编辑态用的柔红底高对比删除胶囊按钮。
func pillDangerButton(label string) ui.Element {
	t := curTheme()
	h := sz(30)
	return styledButton(label, styledButtonSpec{
		height: h, radius: full(h), fontSize: fsBody, pad: style.Padding(0, 16),
		bg: soft(t, style.Palette.Danger), hoverBg: softHover(t, style.Palette.Danger), textColor: style.Palette.Danger,
		extra: []style.Attr{style.BorderWidth(hairline), style.BorderColor(style.Palette.Danger.Alpha(0.28))},
	})
}

// pillAccentButton 是主题编辑器底栏唯一的主操作全圆角强调胶囊按钮。
func pillAccentButton(label string) ui.Element {
	_, p := curPalette()
	h := sz(30)
	return styledButton(label, styledButtonSpec{
		height: h, radius: full(h), fontSize: fsBody, pad: style.Padding(0, 16),
		bg: style.Palette.Accent, hoverBg: style.Palette.AccentHover, extra: accentButtonAttrs(p),
	})
}

// paintThemeEditorSVPad 绘制可视化主题编辑器内嵌的 2D 饱和度×明度选色板与带投影采样圆环。
func paintThemeEditorSVPad(p *ui.Painter, r ui.Rect, hue, sat, val float64, border style.Color) {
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
	p.Border(r, border, hairline, rControl)
	cx := r.X + float32(sat)*r.W
	cy := r.Y + float32(1-val)*r.H
	dotR := sz(5.5)
	dotRect := ui.Rect{X: cx - dotR, Y: cy - dotR, W: dotR * 2, H: dotR * 2}
	p.Shadow(dotRect, dotR, 0, 1, 3, 0, black.Alpha(0.35))
	p.Fill(dotRect, pluginColor(themeEditorRGBAFromHSV(hue, sat, val)), dotR)
	p.Border(dotRect, white, 1.8, dotR)
	outer := ui.Rect{X: cx - dotR - 0.5, Y: cy - dotR - 0.5, W: (dotR + 0.5) * 2, H: (dotR + 0.5) * 2}
	p.Border(outer, black.Alpha(0.4), 0.75, dotR+0.5)
}

// paintThemeEditorSliderThumb 在水平滑条中心绘制不裁切的带投影圆滑块。
func paintThemeEditorSliderThumb(p *ui.Painter, r ui.Rect, t float32, fill style.Color) {
	thumbR := themeEditorSliderThumbRadius()
	thumbD := thumbR * 2
	cx := r.X + thumbR + max(0, min(1, t))*(r.W-thumbD)
	cy := r.Y + r.H/2
	thumb := ui.Rect{X: cx - thumbR, Y: cy - thumbR, W: thumbD, H: thumbD}
	p.Shadow(thumb, thumbR, 0, 1, 3, 0, black.Alpha(0.35))
	p.Fill(thumb, fill, thumbR)
	p.Border(thumb, white, 2, thumbR)
	p.Border(ui.Rect{X: thumb.X - 0.5, Y: thumb.Y - 0.5, W: thumb.W + 1, H: thumb.H + 1}, black.Alpha(0.38), 0.75, thumbR+0.5)
}

func paintThemeEditorSliderBar(p *ui.Painter, r ui.Rect, stops []ui.GradientStop, border style.Color, pos float32, thumb style.Color) {
	trackH := themeEditorSliderTrackH()
	track := ui.Rect{X: r.X, Y: r.Y + (r.H-trackH)/2, W: r.W, H: trackH}
	rad := trackH / 2
	p.Clip(track, rad, func() {
		p.FillGradient(track, ui.LinearGradient{Angle: 90, Stops: stops}, 0)
	})
	p.Border(track, border, hairline, rad)
	paintThemeEditorSliderThumb(p, r, pos, thumb)
}

// paintThemeEditorHueBar 绘制 0..360° 彩虹色相滑条（轨道垂直居中，预留上下安全区避免圆滑块裁切）。
func paintThemeEditorHueBar(p *ui.Painter, r ui.Rect, hue float64, border style.Color) {
	stops := []ui.GradientStop{
		{Color: style.Hex("#FF0000"), At: 0.0 / 6.0},
		{Color: style.Hex("#FFFF00"), At: 1.0 / 6.0},
		{Color: style.Hex("#00FF00"), At: 2.0 / 6.0},
		{Color: style.Hex("#00FFFF"), At: 3.0 / 6.0},
		{Color: style.Hex("#0000FF"), At: 4.0 / 6.0},
		{Color: style.Hex("#FF00FF"), At: 5.0 / 6.0},
		{Color: style.Hex("#FF0000"), At: 6.0 / 6.0},
	}
	paintThemeEditorSliderBar(p, r, stops, border, float32(hue/360), pluginColor(themeEditorRGBAFromHSV(hue, 1, 1)))
}

// paintThemeEditorBrightnessBar 绘制 0..100% 明度渐变滑条（从纯黑到当前色相与饱和度的满明度色）。
func paintThemeEditorBrightnessBar(p *ui.Painter, r ui.Rect, hue, sat, val float64, border style.Color) {
	stops := []ui.GradientStop{
		{Color: black, At: 0},
		{Color: pluginColor(themeEditorRGBAFromHSV(hue, sat, 1)), At: 1},
	}
	paintThemeEditorSliderBar(p, r, stops, border, float32(val), pluginColor(themeEditorRGBAFromHSV(hue, sat, val)))
}

// compactAccentButton 是紧凑主按钮，用于执行卡里唯一需要用户拍板的主动作。
func compactAccentButton(label string) ui.Element {
	_, p := curPalette()
	return styledButton(label, styledButtonSpec{
		height: sz(24), radius: rRow, fontSize: fsSmall, pad: style.Padding(0, 8),
		bg: style.Palette.Accent, hoverBg: style.Palette.AccentHover, extra: accentButtonAttrs(p),
	})
}

// discSendButton 是群聊发送/回复按钮，禁用态沿用 accentButton 统一的中性填充底与弱字色。
func discSendButton(label, tip string, disabled bool) ui.Element {
	return pressable(accentButton(label)).Tooltip(tip).Disabled(disabled)
}

func liftButton(b ui.Element) ui.Element {
	t := curTheme()
	h := t.Space(3.5)
	// 锁定与 textButton 相同的高度，避免不同界面字体的自然行高差异导致主按钮与次按钮同行错位。
	return b.Style(style.Height(sz(28)), style.Padding(0, h, 2*cjkLift, h))
}

// segmented 是分段选择：轨道是一层淡底，选中的一段填强调色；通过返回元素的 OnChange 监听选择变化。
func segmented(sel *int, label string, options ...string) ui.Element {
	return segmentedCore(sel, label, nil, 12, nil, options...)
}

// segmentedTight 同 segmented，每段两侧的留白窄一些：面板宽度里要放下四个页签（命令速查）。
func segmentedTight(sel *int, label string, options ...string) ui.Element {
	return segmentedCore(sel, label, nil, 6, nil, options...)
}

// segmentedBadges 是带计数的分段：badges[i] 大于 0 时在第 i 段文字后面画强调色的数（文件栏"改动"的改动文件数）。
func segmentedBadges(sel *int, label string, badges []int, options ...string) ui.Element {
	return segmentedCore(sel, label, badges, 12, nil, options...)
}

// segmentedIcons 是带前置图标的分段选择（用于定时任务、新建工作区等 agent 选择条）。
func segmentedIcons(sel *int, label string, pad float32, leads []func(), options ...string) ui.Element {
	return segmentedCore(sel, label, nil, pad, leads, options...)
}

// segmentedSig 是持久信号版分段选择，供不随正文重建的常驻弹窗 Tab 条使用，保持平滑过渡与焦点连续性。
func segmentedSig(sig *ui.Signal[int], label string, options ...string) ui.Element {
	return segmentedSigCore(sig, nil, label, nil, 12, nil, false, nil, options...)
}

// segmentedSigKeepFocus 同 segmentedSig，但点击任意段时不抢走当前输入框焦点（如全局快速检索弹窗）。
func segmentedSigKeepFocus(sig *ui.Signal[int], label string, options ...string) ui.Element {
	return segmentedSigCore(sig, nil, label, nil, 12, nil, true, nil, options...)
}

// segmentedSigDynamic 支持动态文案（如「设置 *」脏标）同时按 reserveLabels 锁定最小段宽，避免脏态变化引起分段宽抖动。
func segmentedSigDynamic(sig *ui.Signal[int], label string, keepFocus bool, dynamicLabels []func() string, reserveLabels []string) ui.Element {
	return segmentedSigCore(sig, nil, label, nil, 12, nil, keepFocus, dynamicLabels, reserveLabels...)
}

func segmentedCore(sel *int, label string, badges []int, pad float32, leads []func(), options ...string) ui.Element {
	return segmentedSigCore(ptrSignal(sel, nil), sel, label, badges, pad, leads, false, nil, options...)
}

func segmentedSigCore(sig *ui.Signal[int], sel *int, label string, badges []int, pad float32, leads []func(), keepFocus bool, dynamicLabels []func() string, options ...string) ui.Element {
	group := ui.Row().Style(
		style.Padding(2), style.Gap(2), style.Radius(rControl),
		style.Background(func() style.Color {
			_, pal := curPalette()
			return pal.fill
		}),
		style.NoShrink(true),
	).Label(label).Role(ui.RoleRadioGroup)
	if keepFocus {
		// 整条轨道均 KeepFocus，避免误点段间 2px 缝隙或外边距清空搜索框焦点。
		group.KeepFocus()
	} else {
		group.FocusGroup(ui.Horizontal | ui.Vertical)
	}
	count := len(options)
	segs := make([]ui.Element, count)
	selectIdx := func(idx int, moveFocus bool) {
		if idx < 0 || idx >= count {
			return
		}
		if sig.Peek() != idx {
			sig.Set(idx)
			if sel != nil {
				*sel = idx
			}
			group.SetChanged()
		}
		if moveFocus && !keepFocus && segs[idx] != (ui.Element{}) {
			segs[idx].Focus()
		}
	}
	group.Children(func() {
		for i, o := range options {
			i := i
			o := o
			// 按激活态字重（fwMedium）测量最小段宽，防止英文长标签或重字重下切中加粗引起相邻段微幅横移。
			tw, _ := measureText(o, style.Of(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium))), 0)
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
			var dynLabel func() string
			if i < len(dynamicLabels) {
				dynLabel = dynamicLabels[i]
			}
			name := o
			if n > 0 {
				bw, _ := measureText(fmt.Sprint(n), style.Of(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium))), 0)
				tw += max(bw+10, 16) + 5
				name = fmt.Sprintf("%s %d", o, n)
			}
			// 和列表选中项同一种强调色淡底，实心橙只留给主按钮；底色经动态闭包读取当前调色板以跟随实时主题切换。
			seg := ui.Box().Key(fmt.Sprint("seg-", i)).Style(
				style.Height(sz(24)),
				style.Padding(0, pad),
				style.Grow(1),
				style.NoShrink(true),
				style.MinWidth(tw+2*pad+2),
				style.Radius(rRow),
				style.Align(style.Center),
				style.Justify(style.Center),
				style.Cursor(style.CursorPointer),
				style.Background(func() style.Color {
					if sig.Get() == i {
						_, pal := curPalette()
						return pal.tint
					}
					return style.Transparent
				}),
				style.TextColor(style.Palette.TextMuted),
				style.Hover(style.TextColor(style.Palette.Text)),
				style.Checked(style.TextColor(style.Palette.Text)),
				hoverColorTransition,
			).Role(ui.RoleRadio).Checked(func() bool { return sig.Get() == i }).OnClick(func() {
				selectIdx(i, false)
			})
			if dynLabel != nil {
				seg.Label(dynLabel)
			} else {
				seg.Label(name)
			}
			if keepFocus {
				seg.KeepFocus()
			} else {
				seg.Focusable()
				seg.OnShortcut(0, ui.KeyLeft, func() { selectIdx((i+count-1)%count, true) })
				seg.OnShortcut(0, ui.KeyRight, func() { selectIdx((i+1)%count, true) })
				seg.OnShortcut(0, ui.KeyHome, func() { selectIdx(0, true) })
				seg.OnShortcut(0, ui.KeyEnd, func() { selectIdx(count-1, true) })
				seg.OnShortcut(0, ui.KeyEnter, func() { selectIdx(i, false) })
				seg.OnShortcut(0, ui.KeySpace, func() { selectIdx(i, false) })
			}
			segs[i] = seg
			seg.Children(func() {
				ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
					if lead != nil {
						lead()
					}
					var txt ui.Element
					if dynLabel != nil {
						txt = ui.Text(dynLabel)
					} else {
						txt = ui.Text(o)
					}
					txt.Style(
						style.FontSize(fsSmall),
						style.FontWeight(func() style.Weight {
							if sig.Get() == i {
								return style.Weight(fwMedium)
							}
							return style.Weight(fwBody)
						}),
						style.Margin(0, 0, 2*cjkLift, 0),
						style.NoShrink(true),
						style.SingleLine(true),
					)
					if n > 0 {
						ui.Box().Style(style.Height(16), style.MinWidth(16), style.Padding(0, 4), style.Margin(0, 0, 0, 4), style.Radius(full(16)), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true), style.Background(func() style.Color {
							_, pal := curPalette()
							return pal.tint
						})).Children(func() {
							ui.Text(fmt.Sprint(n)).Style(style.FontSize(fsSmall), style.FontWeight(style.Weight(fwMedium)), style.FontFeatures("tnum"), style.TextColor(style.Palette.Accent), style.SingleLine(true))
						})
					}
				})
			})
		}
	})
	return group
}

// metaRow 是标题下面的次要信息，靠间距和图标分开，不用中点串起来；放不下时整项折到下一行。
func metaRow(items ...func()) {
	ui.Row().Style(style.Gap(12), style.Wrap(true)).Children(func() {
		for _, it := range items {
			if it != nil {
				it()
			}
		}
	})
}

// meta 是 metaRow 里的一段文字。
func meta(text string) func() {
	return func() {
		mutedText(text, style.FontFeatures("tnum"), style.MaxLines(1), style.NoShrink(true))
	}
}

// metaMono 是 metaRow 里的路径、分支这类标识符。
func metaMono(icon *ui.SVG, text, tip string) func() {
	return func() {
		ui.Row().Style(style.Gap(4), style.Shrink(1)).Children(func() {
			if icon != nil {
				styledIcon(icon, fsBody, style.Palette.TextMuted)
			}
			e := mutedText(text, style.Font(monoFont), style.MaxLines(1), style.Shrink(1))
			if tip != "" {
				e.Tooltip(tip)
			}
		})
	}
}

// --- 对话底栏模型、思考深度、权限与上下文浮层尺寸与语义色

func chatModelPopoverWidth() float32  { return sz(312) }
func chatModelListMaxH() float32      { return sz(240) }
func chatEffortPopoverWidth() float32 { return sz(196) }
func chatPermPopoverWidth() float32   { return sz(272) }
func ctxPopoverWidth() float32        { return sz(352) }
func ctxListMaxH() float32            { return sz(360) }
func ctxSectionItemsMaxH() float32    { return sz(160) }
func ctxSwatchSize() float32          { return sz(10) }
func ctxSwatchRadius() float32        { return sz(2.5) }
func ctxBarHeight() float32           { return sz(6) }
func ctxTokenColW() float32           { return sz(56) }
func ctxPctColW() float32             { return sz(48) }

// ctxCategoryColor 为上下文构成浮层的分段进度条与图例色块提供明暗双主题语义色。
func ctxCategoryColor(t *ui.Theme, p palette, id, kind string) style.Color {
	dark := t != nil && t.Dark
	switch id {
	case "messages", "cached_input", "summarized_conversation":
		if dark {
			return style.Hex("#3B82F6")
		}
		return style.Hex("#2563EB")
	case "system_tools", "new_input":
		if dark {
			return style.Hex("#E86A33")
		}
		return style.Hex("#C95220")
	case "system_prompt", "output":
		if dark {
			return style.Hex("#10B981")
		}
		return style.Hex("#059669")
	case "mcp_tools", "cache_write":
		if dark {
			return style.Hex("#EAB308")
		}
		return style.Hex("#CA8A04")
	case "reasoning":
		if dark {
			return style.Hex("#A855F7")
		}
		return style.Hex("#7C3AED")
	case "skills", "mcp_instructions", "memory_files", "rules", "custom_agents", "slash_commands":
		if dark {
			return style.Hex("#A1A1AA")
		}
		return style.Hex("#9CA3AF")
	case "autocompact_buffer":
		if dark {
			return style.Hex("#63636B")
		}
		return style.Hex("#B8BDC6")
	case "free_space":
		if dark {
			return style.Hex("#3F3F46")
		}
		return style.Hex("#DCDFE5")
	}
	if kind == "deferred" {
		if dark {
			return style.Hex("#5A5A62")
		}
		return style.Hex("#B0B5BE")
	}
	if kind == "buffer" {
		if dark {
			return style.Hex("#63636B")
		}
		return style.Hex("#B8BDC6")
	}
	if kind == "free" {
		if dark {
			return style.Hex("#3F3F46")
		}
		return style.Hex("#DCDFE5")
	}
	return p.faint
}

// ctxUsageInk 按上下文占用比例返回底栏指示器的柔和语义字色。
func ctxUsageInk(p palette, pct int, hasPct bool) style.Color {
	if hasPct && pct >= 90 {
		return style.Palette.Danger
	}
	if hasPct && pct >= 75 {
		return p.honey
	}
	return p.faint
}

// ctxGaugeColors 返回上下文实时仪表盘图标的底轨、扫过弧、极淡扇面扫影与指针配色，
// 与 ctxUsageInk 阈值保持同源（<75% 柔绿 sage，≥75% honey，≥90% danger）。
func ctxGaugeColors(th *ui.Theme, p palette, pct int, hasPct, active bool) (track, sweep, wedge, needle style.Color) {
	if th == nil {
		th = posseTheme(false)
	}
	textCol := th.Resolve(style.Palette.Text)
	mutedCol := th.Resolve(style.Palette.TextMuted)
	trackAlpha := float32(0.16)
	if th != nil && th.Dark {
		trackAlpha = 0.18
	}
	track = textCol.Alpha(trackAlpha)
	if !hasPct {
		ink := th.Resolve(p.faint)
		if active {
			ink = textCol
		}
		return ink, ink, style.Transparent, ink
	}
	clamped := min(max(pct, 0), 100)
	base := th.Resolve(p.sage)
	sweepAlpha := float32(0.72)
	wedgeAlpha := float32(0.12)
	needle = mutedCol
	switch {
	case clamped >= 90:
		base = th.Resolve(style.Palette.Danger)
		sweepAlpha = 0.92
		wedgeAlpha = 0.18
		needle = base
	case clamped >= 75:
		base = th.Resolve(p.honey)
		sweepAlpha = 0.88
		wedgeAlpha = 0.16
		needle = base
	case active:
		needle = textCol
	}
	return track, base.Alpha(sweepAlpha), base.Alpha(wedgeAlpha), needle
}

// permChipInk 返回权限模式芯片在当前模式下的语义前景色。
func permChipInk(p palette, mode string, active bool) style.Color {
	switch mode {
	case "skip":
		return p.honey
	case "auto":
		return p.sky
	case "readonly":
		return p.faint
	default:
		if active {
			return style.Palette.Text
		}
		return style.Palette.TextMuted
	}
}

type ctxBarSeg struct {
	tokens int
	color  style.Color
}

// ctxSegmentedBar 用圆角胶囊裁剪绘制多段上下文构成条，确保极小非零项也有清晰可见宽度且不错位溢出。
func ctxSegmentedBar(t *ui.Theme, p palette, segs []ctxBarSeg, total int) ui.Element {
	track := ctxCategoryColor(t, p, "free_space", "free")
	h := ctxBarHeight()
	rad := h / 2
	return ui.Box().Key("chat-ctx-bar").Style(
		style.Width(style.Fill),
		style.Height(h),
		style.NoShrink(true),
	).DrawOver(func(painter *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		painter.Fill(r, track, rad)
		if total <= 0 || len(segs) == 0 {
			return
		}
		painter.Clip(r, rad, func() {
			x := r.X
			const minSegW float32 = 2
			const gapW float32 = 1
			for i, seg := range segs {
				if seg.tokens <= 0 {
					continue
				}
				rem := r.X + r.W - x
				if rem <= 0 {
					break
				}
				w := r.W * float32(seg.tokens) / float32(total)
				if w < minSegW {
					w = minSegW
				}
				if w > rem {
					w = rem
				}
				painter.Fill(ui.Rect{X: x, Y: r.Y, W: w, H: r.H}, seg.color, 0)
				x += w
				if i < len(segs)-1 && x < r.X+r.W {
					x += gapW
				}
			}
		})
	})
}

// tableScrollbarThumb 返回宽表格自定义底部横向滚动条滑块在当前淡入淡出透明度下的填充色。
func tableScrollbarThumb(p palette, opacity float32) style.Color {
	return p.faint.Alpha(opacity)
}
