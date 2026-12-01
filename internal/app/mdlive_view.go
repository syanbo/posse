package app

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/errtext"
	"posse/internal/mermaid/diagram"
	"posse/locales"
)

// mdLiveMetrics 按当前编辑器字号换算 Markdown 实时编辑器的排版尺度（对齐 GitHub 样式与 mdView）。
type mdLiveMetrics struct {
	size      float32
	monoSize  float32
	smallSize float32
	codePadX  float32
	codePadY  float32
	hangMin   float32
}

func newMDLiveMetrics(size float32) mdLiveMetrics {
	return mdLiveMetrics{
		size:      size,
		monoSize:  size * 0.85,
		smallSize: size * 0.875,
		codePadX:  16 * size / 16,
		codePadY:  12 * size / 16,
		hangMin:   max(size*2.8, 36),
	}
}

func (m mdLiveMetrics) em(px float32) float32 { return px * m.size / 16 }

func (m mdLiveMetrics) headingSize(level int) float32 {
	scales := [6]float32{2, 1.5, 1.25, 1, 0.875, 0.85}
	return m.size * scales[min(max(level-1, 0), 5)]
}

// mdLiveTableLayout 缓存表格折叠态的列宽与逐格排版，用于计算折叠高度并在 DrawOver 绘制。
type mdLiveTableLayout struct {
	cols     int
	colW     []float32
	rowH     []float32
	cells    [][]*ui.TextLayout
	totalW   float32
	totalH   float32
	padX     float32
	padY     float32
	outerPad float32
}

type mdLiveFoldKind uint8

const (
	foldFrontmatter mdLiveFoldKind = iota
	foldTable
	foldMermaid
	foldImage
	foldRule
)

type mdLiveFoldDraw struct {
	kind    mdLiveFoldKind
	first   int
	last    int
	height  float32
	table   *mdLiveTableLayout
	tableBk *mdBlock
	diag    *diagram.Diagram
	img     mdImgEntry
	imgAlt  string
}

type mdLiveCardDraw struct {
	first, last int
	alert       mdLiveAlert
	isCode      bool
	isTable     bool
	isFront     bool
	errMsg      string
}

// markdownLiveView 渲染可编辑的 Markdown 实时预览视图（纯文本为单一真源，光标处展开源码）。
func (a *app) markdownLiveView(c *ui.Context, w *workspace, d *fileDoc, scope ui.Element) {
	t := c.Theme()
	p := colors(t)
	m := L(c)
	d.syncLiveFromEditor()
	doc := d.ensureLiveDoc()
	if doc == nil {
		return
	}

	lv := &d.mdLive
	f := &d.find
	f.shortcuts(c, a, scope)

	mt := newMDLiveMetrics(a.mdSize())
	imgs := a.docImages(d, w.Path)
	edTheme := editor.DefaultTheme(t)

	// 依据外层容器宽度居中版心（最大 820 按字号缩放），左右至少留出 hangMin 给标题 # 悬挂。
	wrap := ui.Box(c).Grow(1)
	boxW := wrap.Bounds().W
	if boxW > 0 {
		lv.boxW = boxW
	} else if lv.boxW > 0 {
		boxW = lv.boxW
	}
	maxBody := 820 * mt.size / defaultEditorFontSize
	padX := mt.hangMin
	if boxW > 0 {
		padX = max(float32(math.Floor(float64((boxW-maxBody)/2))), mt.hangMin)
	}
	contentW := max(min(boxW-2*padX, maxBody), 240)
	if boxW <= 0 {
		contentW = maxBody
	}

	// 先构建 TextAreaBufferBase，拿到本帧焦点与选区，再叠加 TextRanges / TextGaps / TextBlocks。
	wrap.Children(func() {
		el := ui.TextAreaBufferBase(c.Key("mdlive:"+d.path), d.liveBuf).
			Fill().
			FontSize(mt.size).
			LineHeight(1.5).
			Padding(20, padX, 32, padX).
			TrackLines(&lv.lines).
			TrackScroll(&d.mdScroll).
			Ref(&lv.ref).
			FocusRing(false)

		// 元素首次构建或切回重建时若滚动位置仍在顶部，把光标置回文首，避免 TextAreaBuffer 默认落在文末把页面滚离顶部。
		if !lv.lines.Ready() && d.mdScroll.Y == 0 {
			el.SetTextSelection(0, 0)
		}

		// 若本帧 TextArea 内容因输入发生变化，立刻同步回 editor.Buffer 并重解析，避免样式滞后一帧。
		if d.syncEditorFromLive() {
			doc = d.ensureLiveDoc()
		}

		// 点击交互：先处理任务复选框原地翻转（复用上一帧绘制的复选框区，走 ReplaceText 保留撤销栈也不闪烁展开源码）；
		// ⌘+点击链接记下坐标，待本帧维持未展开排版后用精确行宽校验再跳转。
		var (
			cmdClick   bool
			cmdClickCX float32
		)
		if el.Clicked() {
			px, py, _ := el.PointerPosition()
			ox, oy, _ := lv.lines.ContentOrigin()
			cx := px - ox
			cy := py - oy + lv.lines.Scroll()
			if handleLiveCheckboxClick(d, doc, lv, cx, cy, el) {
				if d.syncEditorFromLive() {
					doc = d.ensureLiveDoc()
				}
			} else if el.ClickModifiers()&ui.Cmd != 0 {
				cmdClick = true
				cmdClickCX = cx
			}
		}

		focused := el.Focused()
		selStart, selEnd := el.TextSelection()
		// 鼠标按下期间和 ⌘+点击当帧沿用按下前的焦点/选区，避免语法标记突然展开把正文推偏造成误选或行宽失真。
		if el.Pressed() || cmdClick {
			focused = lv.idleFocus
			selStart, selEnd = lv.idleSel[0], lv.idleSel[1]
		} else {
			lv.idleFocus = focused
			lv.idleSel = [2]int{selStart, selEnd}
		}
		selLineStart, selLineEnd := -1, -1
		if focused && len(doc.lines) > 0 {
			selLineStart = doc.lineAtRune(selStart)
			selLineEnd = doc.lineAtRune(selEnd)
		}

		// 查找栏匹配（⌘F）：只要查找栏打开且有当前命中，即使焦点停在查找输入框里也保持该命中所在折叠块/链接展开高亮。
		f.begin()
		if f.open && f.query != "" {
			lv.updateFindHits(d.liveBuf, f.query)
			f.total = len(lv.findHits)
		} else {
			lv.findHits = lv.findHits[:0]
		}
		f.end()

		findActive := false
		var findHit [2]int
		findLineStart, findLineEnd := -1, -1
		if f.open && f.query != "" && f.n > 0 && f.cur < len(lv.findHits) && len(doc.lines) > 0 {
			findHit = lv.findHits[f.cur]
			findActive = true
			findLineStart = doc.lineAtRune(findHit[0])
			findLineEnd = doc.lineAtRune(max(findHit[0], findHit[1]-1))
			if f.scroll {
				f.scroll = false
				el.SetTextSelection(findHit[0], findHit[1])
				selStart, selEnd = findHit[0], findHit[1]
				selLineStart, selLineEnd = findLineStart, findLineEnd
			}
		}

		lineActive := func(li int) bool {
			if focused && li >= selLineStart && li <= selLineEnd {
				return true
			}
			return findActive && li >= findLineStart && li <= findLineEnd
		}
		blockActive := func(first, last int) bool {
			if focused && selLineEnd >= first && selLineStart <= last {
				return true
			}
			return findActive && findLineEnd >= first && findLineStart <= last
		}
		inlineActive := func(in mdLiveInline) bool {
			if focused && selEnd >= in.start && selStart <= in.end {
				return true
			}
			return findActive && findHit[1] >= in.start && findHit[0] <= in.end
		}

		var (
			ranges []ui.TextRange
			gaps   []ui.TextGap
			blocks []ui.TextBlock
			folds  []mdLiveFoldDraw
			cards  []mdLiveCardDraw
		)

		// 1. YAML Frontmatter
		if doc.fmEndLine >= 0 {
			if !blockActive(0, doc.fmEndLine) {
				fmH := measureFrontmatterHeight(doc.fmFields, mt)
				blocks = append(blocks, ui.TextBlock{First: 0, Last: doc.fmEndLine, Height: fmH})
				folds = append(folds, mdLiveFoldDraw{kind: foldFrontmatter, first: 0, last: doc.fmEndLine, height: fmH})
			} else {
				cards = append(cards, mdLiveCardDraw{first: 0, last: doc.fmEndLine, isFront: true})
				for li := 0; li <= doc.fmEndLine; li++ {
					l := doc.lines[li]
					col := t.TextMuted
					if li == 0 || li == doc.fmEndLine {
						col = p.faint
					}
					if l.runeEnd > l.runeStart {
						ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Font: monoFont, Size: mt.monoSize, Color: col})
					}
					g := ui.TextGap{Line: li, Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45}
					if li == 0 {
						g.Before = mt.codePadY
					}
					if li == doc.fmEndLine {
						g.After = mt.codePadY + mt.em(8)
					}
					gaps = append(gaps, g)
				}
			}
		}

		// 2. 围栏代码块与 Mermaid 图表
		for fi := range doc.fences {
			fc := &doc.fences[fi]
			active := blockActive(fc.startLine, fc.endLine)
			if fc.isMermaid {
				diag := diagramOf(c, fc.code)
				if !active && diag != nil && diag.Err == "" {
					dw, dh := diag.Size()
					pad := mt.em(16)
					availW := max(contentW-2*pad, 120)
					scale := float32(1)
					if dw > availW && dw > 0 {
						scale = availW / dw
					}
					totalH := float32(math.Ceil(float64(dh*scale))) + 2*pad + mt.em(8)
					blocks = append(blocks, ui.TextBlock{First: fc.startLine, Last: fc.endLine, Height: totalH})
					folds = append(folds, mdLiveFoldDraw{kind: foldMermaid, first: fc.startLine, last: fc.endLine, height: totalH, diag: diag})
					continue
				}
				errMsg := ""
				if diag != nil && diag.Err != "" {
					errMsg = m.MarkdownDiagramFailed(errtext.Message(diag.Err))
				}
				cards = append(cards, mdLiveCardDraw{first: fc.startLine, last: fc.endLine, isCode: true, errMsg: errMsg})
				appendCodeFenceStyle(doc, fc, true, errMsg != "", mt, t, p, edTheme, &ranges, &gaps, &blocks)
				continue
			}
			cards = append(cards, mdLiveCardDraw{first: fc.startLine, last: fc.endLine, isCode: true})
			appendCodeFenceStyle(doc, fc, active, false, mt, t, p, edTheme, &ranges, &gaps, &blocks)
		}

		// 3. GFM 表格（非焦点折叠为圆角对齐表；焦点时同卡片切等宽源码，| 淡色、表头加粗）
		textGen := ui.TextGeneration()
		for ti := range doc.tables {
			tbl := &doc.tables[ti]
			if !blockActive(tbl.startLine, tbl.endLine) {
				if tbl.cached == nil || tbl.cacheW != contentW || tbl.cacheSize != mt.size || tbl.cacheDark != t.Dark || tbl.cacheGen != textGen {
					tbl.cached = layoutLiveTable(t, &tbl.block, contentW, mt)
					tbl.cacheW, tbl.cacheSize, tbl.cacheDark, tbl.cacheGen = contentW, mt.size, t.Dark, textGen
				}
				tl := tbl.cached
				blocks = append(blocks, ui.TextBlock{First: tbl.startLine, Last: tbl.endLine, Height: tl.totalH})
				folds = append(folds, mdLiveFoldDraw{kind: foldTable, first: tbl.startLine, last: tbl.endLine, height: tl.totalH, table: tl, tableBk: &tbl.block})
				continue
			}
			cards = append(cards, mdLiveCardDraw{first: tbl.startLine, last: tbl.endLine, isTable: true})
			for li := tbl.startLine; li <= tbl.endLine; li++ {
				l := doc.lines[li]
				g := ui.TextGap{Line: li, Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45}
				if li == tbl.startLine {
					g.Before = mt.codePadY
				}
				if li == tbl.endLine {
					g.After = mt.codePadY + mt.em(8)
				}
				gaps = append(gaps, g)
				if l.runeEnd <= l.runeStart {
					continue
				}
				base := ui.TextRange{Start: l.runeStart, End: l.runeEnd, Font: monoFont, Size: mt.monoSize}
				switch li {
				case tbl.startLine:
					base.Weight = fwBold
				case tbl.startLine + 1:
					base.Color = p.faint
				}
				ranges = append(ranges, base)
				if li != tbl.startLine+1 {
					// 淡化竖线分隔符 |，保持表头与数据可读性
					off := l.runeStart
					for _, r := range l.text {
						if r == '|' {
							ranges = append(ranges, ui.TextRange{Start: off, End: off + 1, Color: p.faint, Weight: fwBody})
						}
						off++
					}
				}
			}
		}

		// 4. 独立图片行
		for ii := range doc.images {
			im := doc.images[ii]
			entry := imgs.get(c, im.img.src)
			if !lineActive(im.line) && (entry.src != nil || !entry.done) {
				ih := liveImageHeight(entry, contentW, mt)
				blocks = append(blocks, ui.TextBlock{First: im.line, Last: im.line, Height: ih})
				folds = append(folds, mdLiveFoldDraw{kind: foldImage, first: im.line, last: im.line, height: ih, img: entry, imgAlt: im.img.alt})
				continue
			}
			l := doc.lines[im.line]
			if l.runeEnd > l.runeStart {
				ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Font: monoFont, Size: mt.monoSize, Color: t.TextMuted})
			}
		}

		// 5. 逐行处理标题、分割线、引用/Callout、列表/任务列表与行内语法
		for li := range doc.lines {
			info := doc.info[li]
			l := doc.lines[li]
			switch info.kind {
			case liveLineFrontmatter, liveLineFenceOpen, liveLineFenceBody, liveLineFenceClose, liveLineTable, liveLineImage:
				continue
			case liveLineRule:
				if !lineActive(li) {
					h := mt.em(24)
					blocks = append(blocks, ui.TextBlock{First: li, Last: li, Height: h})
					folds = append(folds, mdLiveFoldDraw{kind: foldRule, first: li, last: li, height: h})
				} else if l.runeEnd > l.runeStart {
					ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Color: p.faint})
					gaps = append(gaps, ui.TextGap{Line: li, Before: mt.em(8), After: mt.em(8)})
				}
				continue
			case liveLineHeading:
				hSize := mt.headingSize(info.headingLevel)
				g := ui.TextGap{Line: li, Before: mt.em(16), After: mt.em(6), LineHeight: 1.25}
				if li == 0 || (doc.fmEndLine >= 0 && li == doc.fmEndLine+1) {
					g.Before = mt.em(4)
				}
				if info.headingLevel <= 2 {
					g.After = mt.em(12)
				}
				if l.runeEnd > l.runeStart {
					r := ui.TextRange{Start: l.runeStart, End: l.runeEnd, Size: hSize, Weight: fwBold}
					if info.headingLevel == 6 {
						r.Color = t.TextMuted
					}
					ranges = append(ranges, r)
				}
				if info.prefixRunes > 0 {
					pEnd := min(l.runeStart+info.prefixRunes, l.runeEnd)
					if !lineActive(li) {
						ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: pEnd, Hidden: true})
					} else {
						// Writer 风格：# 向左悬挂在版心左侧留白，标题正文零横向跳动
						ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: pEnd, Color: p.faint, Weight: fwBody, Size: hSize})
						g.Hang, _ = c.MeasureText(0, ui.Span{Text: info.prefixText, Size: hSize, Weight: fwBody})
					}
				}
				gaps = append(gaps, g)
			case liveLineQuote:
				left := float32(info.quoteDepth) * mt.em(16)
				if info.quoteAlert != alertNone {
					left += mt.em(8)
				}
				g := ui.TextGap{Line: li, Left: left, Right: mt.em(8)}
				if li == 0 || doc.info[li-1].kind != liveLineQuote {
					g.Before = mt.em(6)
				}
				if li+1 >= len(doc.lines) || doc.info[li+1].kind != liveLineQuote {
					g.After = mt.em(6)
				}
				if l.runeEnd > l.runeStart {
					col := t.TextMuted
					if info.quoteAlert != alertNone {
						col = t.Text
						if info.alertHeader {
							col = alertColor(t, info.quoteAlert)
							ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Color: col, Weight: fwBold})
						}
					} else {
						ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Color: col})
					}
				}
				if info.prefixRunes > 0 {
					pEnd := min(l.runeStart+info.prefixRunes, l.runeEnd)
					if !lineActive(li) {
						ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: pEnd, Hidden: true})
					} else {
						ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: pEnd, Color: p.faint})
						g.Hang, _ = c.MeasureText(0, ui.Span{Text: info.prefixText, Size: mt.size})
					}
				}
				gaps = append(gaps, g)
			case liveLineList:
				indentPx := float32(info.listDepth) * mt.em(20)
				gaps = append(gaps, ui.TextGap{Line: li, Left: indentPx, Before: mt.em(2), After: mt.em(2)})
				mStart := l.runeStart
				mEnd := min(l.runeStart+info.listMarker, l.runeEnd)
				if info.taskCheck != 0 {
					// 只要光标没有直接落进 "- [ ] " 标记内部（且不在鼠标按下瞬间），就展示可点击的圆角复选框
					caretInMarker := focused && !el.Pressed() && selStart >= mStart && selStart < mEnd && selEnd <= mEnd
					if !caretInMarker && mEnd > mStart {
						ranges = append(ranges, ui.TextRange{
							Start:         mStart,
							End:           mStart + 1,
							ObjectWidth:   mt.em(22),
							ObjectHeight:  mt.size * 0.85,
							ObjectDescent: mt.size * 0.15,
						})
						if mEnd > mStart+1 {
							ranges = append(ranges, ui.TextRange{Start: mStart + 1, End: mEnd, Hidden: true})
						}
						if info.taskCheck == 2 && l.runeEnd > mEnd {
							ranges = append(ranges, ui.TextRange{Start: mEnd, End: l.runeEnd, Color: t.TextMuted})
						}
					} else if mEnd > mStart {
						ranges = append(ranges, ui.TextRange{Start: mStart, End: mEnd, Color: p.faint, Font: monoFont, Size: mt.monoSize})
					}
				} else if !info.listOrdered {
					if !lineActive(li) && mEnd > mStart {
						ranges = append(ranges, ui.TextRange{
							Start:         mStart,
							End:           mStart + 1,
							ObjectWidth:   mt.em(18),
							ObjectHeight:  mt.size * 0.8,
							ObjectDescent: mt.size * 0.1,
						})
						if mEnd > mStart+1 {
							ranges = append(ranges, ui.TextRange{Start: mStart + 1, End: mEnd, Hidden: true})
						}
					} else if mEnd > mStart {
						ranges = append(ranges, ui.TextRange{Start: mStart, End: mEnd, Color: p.faint})
					}
				} else if mEnd > mStart {
					// 有序列表保留数字序号并次要化着色
					numStart := min(l.runeStart+info.listIndent, mEnd)
					if numStart > mStart {
						ranges = append(ranges, ui.TextRange{Start: mStart, End: numStart, Hidden: true})
					}
					ranges = append(ranges, ui.TextRange{Start: numStart, End: mEnd, Color: t.TextMuted})
				}
			}

			// 行内语法（Span 级精准展开，未命中的同行为渲染态）
			for _, in := range doc.inlines[li] {
				active := inlineActive(in)
				if in.openEnd > in.start {
					if active {
						ranges = append(ranges, ui.TextRange{Start: in.start, End: in.openEnd, Color: p.faint})
					} else {
						ranges = append(ranges, ui.TextRange{Start: in.start, End: in.openEnd, Hidden: true})
					}
				}
				if in.closeStart < in.end {
					if active {
						ranges = append(ranges, ui.TextRange{Start: in.closeStart, End: in.end, Color: p.faint})
					} else {
						ranges = append(ranges, ui.TextRange{Start: in.closeStart, End: in.end, Hidden: true})
					}
				}
				if in.closeStart > in.openEnd {
					r := ui.TextRange{Start: in.openEnd, End: in.closeStart}
					switch in.kind {
					case inlineCode:
						r.Font, r.Size, r.Background, r.Radius = monoFont, mt.monoSize, codeBackground(t), rRow
					case inlineBoldItalic:
						r.Weight, r.Italic = fwBold, true
					case inlineBold:
						r.Weight = fwBold
					case inlineItalic:
						r.Italic = true
					case inlineStrike:
						r.Strikethrough = true
					case inlineLink, inlineWiki, inlineAutoLink:
						r.Color, r.Underline = t.Accent, true
					}
					ranges = append(ranges, r)
				}
			}
		}

		// 查找命中高亮铺底
		if f.open && len(lv.findHits) > 0 {
			for i, hit := range lv.findHits {
				bg := p.mark
				if i == f.cur {
					bg = p.markOn
				}
				ranges = append(ranges, ui.TextRange{Start: hit[0], End: hit[1], Background: bg})
			}
		}

		if len(ranges) > 0 {
			el.TextRanges(ranges...)
		}
		if len(gaps) > 0 {
			el.TextGaps(gaps...)
		}
		if len(blocks) > 0 {
			el.TextBlocks(blocks...)
		}
		if cmdClick {
			a.handleLiveLinkClick(m, w, d, doc, lv, cmdClickCX, el)
		}

		// 智能回车（列表续行）与 Tab 缩进（基于回调当下最新文本，走 TextKey.Replace 支持 ⌘Z 撤销）
		el.OnTextKey(func(k ui.TextKey) bool {
			if k.Mods == 0 && k.Key == ui.KeyEnter {
				s0, s1 := k.Selection()
				if s0 == s1 {
					if from, to, ins, ok := mdLiveContinueListAtText(k.Text(), s0); ok {
						k.Replace(from, to, ins)
						return true
					}
				}
			}
			if k.Key == ui.KeyTab && (k.Mods == 0 || k.Mods == ui.Shift) {
				s0, s1 := k.Selection()
				if s0 == s1 {
					if from, to, ins, nextPos, ok := mdLiveIndentListAtText(k.Text(), s0, k.Mods == ui.Shift); ok {
						k.Replace(from, to, ins)
						k.SetSelection(nextPos, nextPos)
						return true
					}
				}
			}
			return false
		})

		// 背景装饰层（在文字之前画：代码块/表格/Frontmatter 卡片、引用竖条、Callout 底色、H1/H2 底线）
		el.Draw(func(painter *ui.Painter, rect ui.Rect) {
			painter.Clip(rect, 0, func() {
				drawLiveBackgrounds(painter, rect, doc, lv, cards, mt, t, p)
			})
		})

		// 前景覆盖层（在文字之后画：折叠的表格、Mermaid 图、图片、Frontmatter、分割线、复选框与列表圆点）
		el.DrawOver(func(painter *ui.Painter, rect ui.Rect) {
			painter.Clip(rect, 0, func() {
				drawLiveOverlays(painter, rect, doc, lv, folds, mt, t, p)
			})
		})

		f.bar(c, a, scope)
	})
}

func appendCodeFenceStyle(
	doc *mdLiveDoc,
	fc *mdLiveFence,
	active, showErrPad bool,
	mt mdLiveMetrics,
	t *ui.Theme,
	p palette,
	edTheme *editor.Theme,
	ranges *[]ui.TextRange,
	gaps *[]ui.TextGap,
	blocks *[]ui.TextBlock,
) {
	hasClose := fc.endLine > fc.startLine && doc.info[fc.endLine].kind == liveLineFenceClose
	bodyEnd := fc.endLine
	if hasClose {
		bodyEnd = fc.endLine - 1
	}
	topPad := mt.codePadY
	if showErrPad {
		topPad += mt.smallSize*1.5 + mt.em(4)
	}
	if !active {
		*blocks = append(*blocks, ui.TextBlock{First: fc.startLine, Last: fc.startLine, Height: topPad})
		if hasClose {
			*blocks = append(*blocks, ui.TextBlock{First: fc.endLine, Last: fc.endLine, Height: mt.codePadY})
		}
	} else {
		openLine := doc.lines[fc.startLine]
		if openLine.runeEnd > openLine.runeStart {
			*ranges = append(*ranges, ui.TextRange{Start: openLine.runeStart, End: openLine.runeEnd, Font: monoFont, Size: mt.monoSize, Color: p.faint})
			if fc.lang != "" {
				if idx := strings.Index(openLine.text, fc.lang); idx >= 0 {
					ls := openLine.runeStart + utf8.RuneCountInString(openLine.text[:idx])
					le := ls + utf8.RuneCountInString(fc.lang)
					*ranges = append(*ranges, ui.TextRange{Start: ls, End: le, Color: t.Accent})
				}
			}
		}
		openGap := ui.TextGap{Line: fc.startLine, Before: topPad - mt.em(4), Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45}
		if !hasClose && bodyEnd == fc.startLine {
			openGap.After = mt.codePadY
		}
		*gaps = append(*gaps, openGap)
		if hasClose {
			closeLine := doc.lines[fc.endLine]
			if closeLine.runeEnd > closeLine.runeStart {
				*ranges = append(*ranges, ui.TextRange{Start: closeLine.runeStart, End: closeLine.runeEnd, Font: monoFont, Size: mt.monoSize, Color: p.faint})
			}
			*gaps = append(*gaps, ui.TextGap{Line: fc.endLine, After: mt.codePadY, Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45})
		}
	}
	for li := fc.startLine + 1; li <= bodyEnd; li++ {
		l := doc.lines[li]
		g := ui.TextGap{Line: li, Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45}
		if !hasClose && li == bodyEnd {
			g.After = mt.codePadY
		}
		*gaps = append(*gaps, g)
		if l.runeEnd > l.runeStart {
			*ranges = append(*ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Font: monoFont, Size: mt.monoSize})
			tokIdx := li - (fc.startLine + 1)
			if tokIdx >= 0 && tokIdx < len(fc.tokens) {
				for _, tok := range fc.tokens[tokIdx] {
					if col := edTheme.TokenColor(tok.kind); col.A > 0 {
						*ranges = append(*ranges, ui.TextRange{Start: l.runeStart + tok.start, End: l.runeStart + tok.end, Color: col})
					}
				}
			}
		}
	}
}

func (lv *mdLiveView) updateFindHits(buf *ui.TextBuffer, query string) {
	ver := buf.Version()
	if lv.findQuery == query && lv.findVer == ver {
		return
	}
	lv.findQuery, lv.findVer = query, ver
	lv.findHits = lv.findHits[:0]
	qRunes := []rune(query)
	if len(qRunes) == 0 {
		return
	}
	for i, r := range qRunes {
		qRunes[i] = unicode.ToLower(r)
	}
	srcRunes := []rune(buf.String())
	n, m := len(srcRunes), len(qRunes)
	if m > n {
		return
	}
	for i := 0; i <= n-m; {
		matched := true
		for j := range m {
			if unicode.ToLower(srcRunes[i+j]) != qRunes[j] {
				matched = false
				break
			}
		}
		if matched {
			lv.findHits = append(lv.findHits, [2]int{i, i + m})
			i += m
		} else {
			i++
		}
	}
}

func handleLiveCheckboxClick(d *fileDoc, doc *mdLiveDoc, lv *mdLiveView, cx, cy float32, el ui.Element) bool {
	for _, hit := range lv.checkboxes {
		r := hit.rect
		if cx < r.X-4 || cx > r.X+r.W+4 || cy < r.Y-4 || cy > r.Y+r.H+4 {
			continue
		}
		li := hit.line
		if li < 0 || li >= len(doc.info) {
			continue
		}
		info := doc.info[li]
		if info.kind != liveLineList || info.taskCheck == 0 {
			continue
		}
		next := "x"
		if info.taskCheck == 2 {
			next = " "
		}
		// 经 ReplaceText 做可撤销修改，保留 ⌘Z 撤销栈；随后把光标落到文字起点，避免点击复选框展开 "- [x] " 源码。
		el.ReplaceText(info.taskRune, info.taskRune+1, next)
		after := doc.lines[li].runeStart + info.listMarker
		el.SetTextSelection(after, after)
		return true
	}
	return false
}

func externalURL(u string) bool {
	if webURL(u) {
		return true
	}
	lower := strings.ToLower(u)
	return strings.HasPrefix(lower, "mailto:") || strings.HasPrefix(lower, "tel:")
}

func (a *app) handleLiveLinkClick(m locales.Messages, w *workspace, d *fileDoc, doc *mdLiveDoc, lv *mdLiveView, cx float32, el ui.Element) {
	s0, s1 := el.TextSelection()
	if s0 != s1 {
		return
	}
	r := s0
	li := doc.lineAtRune(r)
	if li < 0 || li >= len(doc.inlines) {
		return
	}
	// 用未展开态的段落可视化边界过滤左右空白处点击（尤其行尾链接带隐藏后缀时）
	pr := lv.lines.ParaRect(li)
	if cx < pr.X-4 || cx > pr.X+pr.W+4 {
		return
	}
	for _, in := range doc.inlines[li] {
		if r < in.start || r >= in.end {
			continue
		}
		switch in.kind {
		case inlineWiki:
			if in.wikiTarget != "" {
				a.openWiki(m, w, d.path, in.wikiTarget)
			}
			return
		case inlineLink, inlineAutoLink:
			if strings.HasPrefix(in.url, "#") {
				if pos, ok := mdLiveHeadingAnchor(doc, in.url); ok {
					el.SetTextSelection(pos, pos)
				}
				return
			}
			if externalURL(in.url) {
				mygo.Shell.OpenExternal(in.url)
			} else if in.url != "" {
				a.openWiki(m, w, d.path, in.url)
			}
			return
		}
	}
}

func drawLiveBackgrounds(painter *ui.Painter, rect ui.Rect, doc *mdLiveDoc, lv *mdLiveView, cards []mdLiveCardDraw, mt mdLiveMetrics, t *ui.Theme, p palette) {
	first, last := lv.lines.Visible()
	if first > last {
		return
	}
	ox, oy, cw := lv.lines.ContentOrigin()
	scroll := lv.lines.Scroll()
	baseX := rect.X + ox
	baseY := rect.Y + oy - scroll

	// 1. 代码块 / 展开的表格 / 展开的 Frontmatter 圆角卡片底色
	for _, card := range cards {
		if card.last < first || card.first > last {
			continue
		}
		y0 := baseY + lv.lines.Top(card.first)
		y1 := baseY + lv.lines.Top(card.last+1)
		if card.isFront || card.isTable {
			y1 -= mt.em(8)
		}
		if y1 > y0 {
			box := ui.Rect{X: baseX, Y: y0, W: cw, H: y1 - y0}
			painter.Fill(box, codeBackground(t), rRow)
			if card.isTable {
				painter.Stroke(box, p.line, rRow, hairline)
			}
			if card.errMsg != "" {
				tl := ui.ShapeText(card.errMsg, ui.Font{Size: mt.smallSize}, max(cw-2*mt.codePadX, 80))
				painter.TextLayout(tl, baseX+mt.codePadX, y0+mt.em(6), t.Danger)
			}
		}
	}

	// 2. H1/H2 底部细线与引用块左竖条 / Callout 淡底
	for li := first; li <= last && li < len(doc.info); li++ {
		info := doc.info[li]
		if info.kind == liveLineHeading && info.headingLevel <= 2 {
			pr := lv.lines.ParaRect(li)
			ly := baseY + pr.Y + pr.H + mt.em(6)
			painter.Line(baseX, ly, baseX+cw, ly, hairline, p.line)
		}
	}

	// 连续引用块合并绘制竖条和 Callout 淡底（向前找到完整块起点，避免滚动到中途出现假圆角）
	for li := first; li <= last && li < len(doc.info); {
		if doc.info[li].kind != liveLineQuote {
			li++
			continue
		}
		start := li
		alert := doc.info[li].quoteAlert
		for start > 0 && doc.info[start-1].kind == liveLineQuote && doc.info[start-1].quoteAlert == alert {
			start--
		}
		end := li
		for end+1 < len(doc.info) && doc.info[end+1].kind == liveLineQuote && doc.info[end+1].quoteAlert == alert {
			end++
		}
		y0 := baseY + lv.lines.Top(start) + mt.em(2)
		y1 := baseY + lv.lines.Top(end+1) - mt.em(2)
		if y1 > y0 {
			barW := mt.em(3)
			if alert != alertNone {
				ac := alertColor(t, alert)
				cardRect := ui.Rect{X: baseX, Y: y0, W: cw, H: y1 - y0}
				painter.Fill(cardRect, soft(t, ac), rRow)
				painter.Fill(ui.Rect{X: baseX, Y: y0, W: barW, H: y1 - y0}, ac, full(barW))
			} else {
				for q := max(start, first); q <= min(end, last); q++ {
					qy0 := baseY + lv.lines.Top(q)
					qy1 := baseY + lv.lines.Top(q+1)
					for d := range doc.info[q].quoteDepth {
						bx := baseX + float32(d)*mt.em(16) + mt.em(2)
						painter.Fill(ui.Rect{X: bx, Y: qy0, W: barW, H: qy1 - qy0}, p.line, full(barW))
					}
				}
			}
		}
		li = end + 1
	}
}

func drawLiveOverlays(painter *ui.Painter, rect ui.Rect, doc *mdLiveDoc, lv *mdLiveView, folds []mdLiveFoldDraw, mt mdLiveMetrics, t *ui.Theme, p palette) {
	first, last := lv.lines.Visible()
	if first > last {
		return
	}
	ox, oy, cw := lv.lines.ContentOrigin()
	scroll := lv.lines.Scroll()
	baseX := rect.X + ox
	baseY := rect.Y + oy - scroll

	// 1. 折叠块绘制（Frontmatter、表格、Mermaid、图片、分割线）
	for _, fd := range folds {
		if fd.last < first || fd.first > last {
			continue
		}
		y := baseY + lv.lines.Top(fd.first)
		box := ui.Rect{X: baseX, Y: y, W: cw, H: fd.height}
		switch fd.kind {
		case foldRule:
			mid := y + fd.height/2
			painter.Fill(ui.Rect{X: baseX, Y: mid - mt.em(1.5), W: cw, H: mt.em(3)}, p.line, full(mt.em(3)))
		case foldFrontmatter:
			drawLiveFrontmatter(painter, box, doc.fmFields, mt, t, p)
		case foldTable:
			if fd.table != nil && fd.tableBk != nil {
				drawLiveTable(painter, box, fd.table, fd.tableBk, t, p)
			}
		case foldMermaid:
			if fd.diag != nil {
				drawLiveMermaid(painter, box, fd.diag, mt, t)
			}
		case foldImage:
			drawLiveImage(painter, box, fd.img, fd.imgAlt, mt, t, p)
		}
	}

	// 2. 列表圆点与任务复选框（经 LineObjects 精确对齐基线，并记录本帧实际绘制区供下一帧点击命中）
	lv.checkboxes = lv.checkboxes[:0]
	for li := first; li <= last && li < len(doc.info); li++ {
		info := doc.info[li]
		if info.kind != liveLineList {
			continue
		}
		objs := lv.lines.LineObjects(li)
		if len(objs) == 0 {
			continue
		}
		r := objs[0].Rect
		wx, wy := baseX+r.X, baseY+r.Y
		if info.taskCheck != 0 {
			side := mt.em(14)
			cbContent := ui.Rect{X: r.X + (r.W-side)/2 - mt.em(2), Y: r.Y + (r.H-side)/2, W: side, H: side}
			lv.checkboxes = append(lv.checkboxes, mdLiveCheckboxHit{line: li, rect: cbContent})
			cb := ui.Rect{X: baseX + cbContent.X, Y: baseY + cbContent.Y, W: side, H: side}
			if info.taskCheck == 2 {
				painter.Fill(cb, t.Accent, rSmall)
				// 勾选对勾
				x1, y1 := cb.X+side*0.23, cb.Y+side*0.52
				x2, y2 := cb.X+side*0.43, cb.Y+side*0.72
				x3, y3 := cb.X+side*0.78, cb.Y+side*0.29
				painter.Line(x1, y1, x2, y2, 1.3, white)
				painter.Line(x2, y2, x3, y3, 1.3, white)
			} else {
				painter.Stroke(cb, t.TextMuted, rSmall, 1.2)
			}
		} else if !info.listOrdered {
			d := mt.size * 0.3
			dot := ui.Rect{X: wx + r.W/2 - d/2 - mt.em(2), Y: wy + (r.H-d)/2, W: d, H: d}
			switch min(info.listDepth, 2) {
			case 0:
				painter.Fill(dot, t.TextMuted, d/2)
			case 1:
				painter.Stroke(dot, t.TextMuted, d/2, 1.2)
			default:
				painter.Fill(dot, t.TextMuted, 0)
			}
		}
	}
}

func measureFrontmatterHeight(fields []mdField, mt mdLiveMetrics) float32 {
	rowH := mt.smallSize*1.5 + mt.em(4)
	return float32(len(fields))*rowH + mt.em(20) + mt.em(10)
}

func drawLiveFrontmatter(painter *ui.Painter, box ui.Rect, fields []mdField, mt mdLiveMetrics, t *ui.Theme, p palette) {
	pad := mt.em(10)
	card := ui.Rect{X: box.X, Y: box.Y, W: box.W, H: box.H - mt.em(10)}
	painter.Fill(card, codeBackground(t), rRow)
	painter.Stroke(card, p.line, rRow, hairline)
	keyW := min(mt.em(140), card.W*0.3)
	rowH := mt.smallSize*1.5 + mt.em(4)
	y := card.Y + pad
	for _, f := range fields {
		indent := float32(f.depth) * mt.em(12)
		kt := ui.ShapeText(f.key, ui.Font{Size: mt.smallSize}, max(keyW-indent-mt.em(8), 24))
		painter.TextLayout(kt, card.X+pad+indent, y, t.TextMuted)
		if f.value != "" {
			vt := ui.ShapeText(f.value, ui.Font{Size: mt.smallSize}, max(card.W-keyW-2*pad, 40))
			painter.TextLayout(vt, card.X+pad+keyW, y, t.Text)
		}
		y += rowH
	}
}

func layoutLiveTable(t *ui.Theme, b *mdBlock, availW float32, mt mdLiveMetrics) *mdLiveTableLayout {
	cols := 0
	for _, row := range b.rows {
		cols = max(cols, len(row))
	}
	if cols == 0 {
		return &mdLiveTableLayout{totalH: mt.em(24)}
	}
	padX := mt.em(12)
	padY := mt.em(6)
	outerPad := mt.em(8)
	colW := make([]float32, cols)
	minCol := mt.em(56)
	if availW > 0 && float32(cols)*minCol > availW {
		minCol = max(float32(math.Floor(float64(availW/float32(cols)))), 12)
	}
	for ri, row := range b.rows {
		for ci := range cols {
			var cell []mdInline
			if ci < len(row) {
				cell = row[ci]
			}
			spans := liveCellSpans(t, cell, ri == 0, mt)
			l := ui.ShapeRichText(spans, ui.Font{Size: mt.size, LineHeight: 1.45}, 0)
			lw, _ := l.Size()
			colW[ci] = max(colW[ci], lw+2*padX)
		}
	}
	sumW := float32(0)
	for ci := range cols {
		colW[ci] = max(colW[ci], minCol)
		sumW += colW[ci]
	}
	if sumW > availW && availW > 0 {
		scale := availW / sumW
		sumW = 0
		for ci := range cols {
			colW[ci] = max(float32(math.Floor(float64(colW[ci]*scale))), minCol)
			sumW += colW[ci]
		}
		if sumW > availW {
			fix := availW / sumW
			sumW = 0
			for ci := range cols {
				colW[ci] = max(float32(math.Floor(float64(colW[ci]*fix))), 1)
				sumW += colW[ci]
			}
		}
	}
	cells := make([][]*ui.TextLayout, len(b.rows))
	rowH := make([]float32, len(b.rows))
	totalH := outerPad
	for ri, row := range b.rows {
		cells[ri] = make([]*ui.TextLayout, cols)
		maxH := mt.size * 1.45
		for ci := range cols {
			var cell []mdInline
			if ci < len(row) {
				cell = row[ci]
			}
			spans := liveCellSpans(t, cell, ri == 0, mt)
			cellPad := min(padX, colW[ci]/4)
			tl := ui.ShapeRichText(spans, ui.Font{Size: mt.size, LineHeight: 1.45}, max(colW[ci]-2*cellPad, 8))
			cells[ri][ci] = tl
			_, lh := tl.Size()
			maxH = max(maxH, lh)
		}
		rowH[ri] = maxH + 2*padY
		totalH += rowH[ri]
	}
	totalH += outerPad
	return &mdLiveTableLayout{
		cols:     cols,
		colW:     colW,
		rowH:     rowH,
		cells:    cells,
		totalW:   min(sumW, availW),
		totalH:   totalH,
		padX:     padX,
		padY:     padY,
		outerPad: outerPad,
	}
}

func liveCellSpans(t *ui.Theme, cell []mdInline, header bool, mt mdLiveMetrics) []ui.Span {
	if len(cell) == 0 {
		return []ui.Span{{Text: " ", Size: mt.size}}
	}
	out := make([]ui.Span, 0, len(cell))
	for _, in := range cell {
		sp := ui.Span{Text: in.text, Size: mt.size}
		if header || in.style&mdBold != 0 {
			sp.Weight = fwBold
		}
		if in.style&mdItalic != 0 {
			sp.Italic = true
		}
		if in.style&mdStrike != 0 {
			sp.Strikethrough = true
		}
		if in.style&(mdMono|mdKbd) != 0 {
			sp.Font, sp.Size, sp.Background, sp.Radius = monoFont, mt.monoSize, codeBackground(t), rRow
		}
		if in.url != "" {
			sp.Color, sp.Underline = t.Accent, true
		}
		out = append(out, sp)
	}
	return out
}

func drawLiveTable(painter *ui.Painter, box ui.Rect, tl *mdLiveTableLayout, b *mdBlock, t *ui.Theme, p palette) {
	tableRect := ui.Rect{X: box.X, Y: box.Y + tl.outerPad, W: tl.totalW, H: tl.totalH - 2*tl.outerPad}
	painter.Clip(tableRect, rRow, func() {
		y := tableRect.Y
		for ri := range tl.cells {
			h := tl.rowH[ri]
			if ri == 0 || stripe(ri, true) {
				painter.Fill(ui.Rect{X: tableRect.X, Y: y, W: tableRect.W, H: h}, codeBackground(t), 0)
			}
			x := tableRect.X
			for ci := 0; ci < tl.cols; ci++ {
				w := tl.colW[ci]
				cellLayout := tl.cells[ri][ci]
				if cellLayout != nil {
					sw, _ := cellLayout.Size()
					cellPad := min(tl.padX, w/4)
					tx := x + cellPad
					if ci < len(b.align) {
						switch b.align[ci] {
						case ui.Center:
							tx = x + max((w-sw)/2, cellPad)
						case ui.End:
							tx = x + max(w-cellPad-sw, cellPad)
						}
					}
					painter.TextLayout(cellLayout, tx, y+tl.padY, t.Text)
				}
				if ci+1 < tl.cols {
					painter.Line(x+w, y, x+w, y+h, hairline, p.line)
				}
				x += w
			}
			if ri+1 < len(tl.cells) {
				painter.Line(tableRect.X, y+h, tableRect.X+tableRect.W, y+h, hairline, p.line)
			}
			y += h
		}
	})
	painter.Stroke(tableRect, p.line, rRow, hairline)
}

func drawLiveMermaid(painter *ui.Painter, box ui.Rect, diag *diagram.Diagram, mt mdLiveMetrics, t *ui.Theme) {
	pad := mt.em(16)
	card := ui.Rect{X: box.X, Y: box.Y + mt.em(4), W: box.W, H: box.H - mt.em(8)}
	painter.Fill(card, codeBackground(t), rRow)
	dw, dh := diag.Size()
	availW := max(card.W-2*pad, 1)
	availH := max(card.H-2*pad, 1)
	scale := min(float32(1), min(availW/max(dw, 1), availH/max(dh, 1)))
	rw, rh := dw*scale, dh*scale
	dst := ui.Rect{X: card.X + (card.W-rw)/2, Y: card.Y + (card.H-rh)/2, W: rw, H: rh}
	diag.Draw(painter, dst)
}

func liveImageHeight(entry mdImgEntry, availW float32, mt mdLiveMetrics) float32 {
	if entry.src == nil || entry.w <= 0 || entry.h <= 0 {
		return mt.em(48)
	}
	w, h := entry.w, entry.h
	if w > availW && availW > 0 {
		h = h * availW / w
	}
	return min(max(h, mt.em(32)), mt.em(560)) + mt.em(16)
}

func drawLiveImage(painter *ui.Painter, box ui.Rect, entry mdImgEntry, alt string, mt mdLiveMetrics, t *ui.Theme, p palette) {
	pad := mt.em(8)
	if entry.src == nil {
		card := ui.Rect{X: box.X, Y: box.Y + pad, W: box.W, H: box.H - 2*pad}
		painter.Fill(card, codeBackground(t), rRow)
		label := alt
		if label == "" {
			label = "..."
		}
		tl := ui.ShapeText(label, ui.Font{Size: mt.smallSize}, max(card.W-2*mt.em(12), 40))
		_, th := tl.Size()
		painter.TextLayout(tl, card.X+mt.em(12), card.Y+(card.H-th)/2, t.TextMuted)
		return
	}
	availW := box.W
	availH := max(box.H-2*pad, 1)
	w, h := entry.w, entry.h
	if w > availW && w > 0 {
		h = h * availW / w
		w = availW
	}
	if h > availH && h > 0 {
		w = w * availH / h
		h = availH
	}
	dst := ui.Rect{X: box.X, Y: box.Y + pad, W: w, H: h}
	painter.Clip(dst, rRow, func() {
		painter.Image(entry.src, dst, ui.Contain)
	})
	painter.Stroke(dst, p.line, rRow, hairline)
}

func alertColor(t *ui.Theme, kind mdLiveAlert) ui.Color {
	p := colors(t)
	switch kind {
	case alertNote:
		return p.sky
	case alertTip:
		return p.sage
	case alertImportant:
		return t.Accent
	case alertWarning:
		return p.honey
	case alertCaution:
		return t.Danger
	}
	return t.TextMuted
}
