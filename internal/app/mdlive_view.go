package app

import (
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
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
	listColW  float32
}

const mdMinPadX float32 = 24

func newMDLiveMetrics(size float32) mdLiveMetrics {
	small, _, _, _ := typeScale(size)
	m := mdLiveMetrics{
		size:      size,
		monoSize:  size * 0.85,
		smallSize: small,
	}
	m.codePadX = m.gapEm(16)
	m.codePadY = m.gapEm(16)
	m.listColW = m.gapEm(32)
	return m
}

func (m mdLiveMetrics) em(px float32) float32    { return px * m.size / 16 }
func (m mdLiveMetrics) gapEm(px float32) float32 { return float32(math.Round(float64(m.em(px)))) }

func (m mdLiveMetrics) headingSize(level int) float32 {
	scales := [6]float32{2, 1.5, 1.25, 1, 0.875, 0.85}
	return m.size * scales[min(max(level-1, 0), 5)]
}

// mdLiveBlockGap 对齐 mdView.page 的块间距规则：标题上与分割线上下 24em，其余 16em。
func mdLiveBlockGap(mt mdLiveMetrics, prev, next mdLiveKind) float32 {
	if next == liveLineHeading || next == liveLineRule || prev == liveLineRule {
		return mt.gapEm(24)
	}
	return mt.gapEm(16)
}

// liveTopGap 计算紧邻前一个非空块（无空行分隔）时，当前块起始行应补足的上方块间距。
func liveTopGap(doc *mdLiveDoc, li int, mt mdLiveMetrics) float32 {
	if li <= 0 || li >= len(doc.info) {
		return 0
	}
	prev := doc.info[li-1]
	if prev.kind == liveLineNormal && prev.blank {
		return 0
	}
	cur := doc.info[li]
	switch cur.kind {
	case liveLineHeading, liveLineRule, liveLineFenceOpen, liveLineImage:
		return mdLiveBlockGap(mt, prev.kind, cur.kind)
	case liveLineTable:
		if prev.kind != liveLineTable || prev.tableIdx != cur.tableIdx {
			return mdLiveBlockGap(mt, prev.kind, cur.kind)
		}
	case liveLineQuote:
		if prev.kind != liveLineQuote || prev.quoteAlert != cur.quoteAlert {
			return mdLiveBlockGap(mt, prev.kind, cur.kind)
		}
	case liveLineList:
		if prev.kind != liveLineList || (prev.listDepth == cur.listDepth && prev.listOrdered != cur.listOrdered) {
			return mdLiveBlockGap(mt, prev.kind, cur.kind)
		}
	case liveLineNormal:
		if !cur.blank && prev.kind != liveLineNormal {
			return mdLiveBlockGap(mt, prev.kind, cur.kind)
		}
	}
	return 0
}

// mdLiveText 是缓存的排版文本句柄（避免在业务包直接引用 mygo internal/text.Layout）。
type mdLiveText struct {
	w, h  float32
	paint func(p *ui.Painter, x, y float32, c s.Color)
}

func shapeMDLiveText(text string, attr s.Attr, width float32) *mdLiveText {
	l := ui.ShapeText(text, withUIFont(attr), width)
	return &mdLiveText{
		w: l.Width,
		h: l.Height,
		paint: func(p *ui.Painter, x, y float32, c s.Color) {
			p.Text(l, x, y, c)
		},
	}
}

func shapeMDLiveRichText(spans []ui.Span, attr s.Attr, width float32) *mdLiveText {
	l := ui.ShapeRichText(spans, withUIFont(attr), width)
	return &mdLiveText{
		w: l.Width,
		h: l.Height,
		paint: func(p *ui.Painter, x, y float32, c s.Color) {
			p.TextSpans(l, spans, x, y, c)
		},
	}
}

// mdLiveFMLayout 缓存 Frontmatter 折叠态逐行排版结果，与 mdView 的属性列表保持一致。
type mdLiveFMLayout struct {
	keyW   float32
	colGap float32
	rows   []mdLiveFMRow
	totalH float32
}

type mdLiveFMRow struct {
	indent float32
	y      float32
	key    *mdLiveText
	val    *mdLiveText
}

// mdLiveTableLayout 缓存表格折叠态的列宽与逐格排版，用于计算折叠高度并在 DrawOver 绘制。
type mdLiveTableLayout struct {
	cols       int
	colW       []float32
	rowH       []float32
	cells      [][]*mdLiveText
	totalW     float32
	totalH     float32
	padX       float32
	padY       float32
	wide       bool
	scrollBarH float32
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
	kind     mdLiveFoldKind
	first    int
	last     int
	height   float32
	topGap   float32
	fm       *mdLiveFMLayout
	table    *mdLiveTableLayout
	tableBk  *mdBlock
	tableIdx int
	diag     *diagram.Diagram
	img      mdImgEntry
	imgAlt   string
}

type mdLiveCardDraw struct {
	first, last int
	topGap      float32
	isCode      bool
	isTable     bool
	isFront     bool
	errMsg      string
}

// markdownLiveView 渲染可编辑的 Markdown 实时预览视图（纯文本为单一真源，光标处展开源码）。
func (a *app) markdownLiveView(w *workspace, d *fileDoc, scope ui.Element) {
	c := ui.Current()
	a.markdownLiveViewWith(w, d, scope, c.Theme(), L(), func() bool { return a.docFocusPane })
}

// markdownLiveViewWith 允许调用方在 ui.DynamicOn 隔离槽中传入已跟踪的主题与语言，
// 避免在非跟踪构建体里触发 UntrackedRead，同时将查找栏与快捷键隔离在局部响应式槽内。
func (a *app) markdownLiveViewWith(w *workspace, d *fileDoc, scope ui.Element, t *ui.Theme, m locales.Messages, isFocusedPane func() bool) {
	c := ui.Current()
	p := colors(t)
	d.syncLiveFromEditor()
	doc := d.ensureLiveDoc()
	if doc == nil {
		return
	}

	lv := &d.mdLive
	f := &d.find

	mt := newMDLiveMetrics(a.mdSize())
	wsPathOf := func() string {
		if w != nil {
			return w.Path
		}
		return ""
	}
	edTheme := editorTheme(t.Dark)

	// 依据外层容器宽度居中版心（最大 820 按字号缩放），最小左右留白与预览模式同为 24。
	wrap := ui.Box().Style(s.Grow(1), s.MinHeight(0)).Focusable().FocusRing(false).OnFocusLeave(func() {
		a.autoSaveDocOnBlur(d)
	})
	wrapSize := wrap.Size()
	// 查找快捷键挂在 wrap（随视图卸载释放，不向持久外层 scope 链式叠加）与独立窗口级 DynamicOn 槽内。
	wrap.OnKey(func(k ui.KeyEvent) bool {
		if a.keyRec != nil {
			return false
		}
		if k.Mods == 0 && lv.ref.Focused() {
			return false
		}
		switch {
		case a.keyIs("editor.find", k.Mods, k.Key):
			f.open, f.focus, f.scroll = true, true, true
			a.markDirty()
			return true
		case f.open && a.keyIs("editor.findNext", k.Mods, k.Key):
			f.step(1)
			a.markDirty()
			return true
		case f.open && a.keyIs("editor.findPrevious", k.Mods, k.Key):
			f.step(-1)
			a.markDirty()
			return true
		}
		return false
	})
	type findShortcutKey struct {
		open      bool
		focusPane bool
	}
	ui.DynamicOn(func() findShortcutKey {
		a.sigs.track()
		return findShortcutKey{open: f.open, focusPane: isFocusedPane != nil && isFocusedPane()}
	}, func(fk findShortcutKey) {
		if !fk.focusPane {
			return
		}
		a.bindShortcut("editor.find", func() {
			if !a.focusInOtherPane() {
				f.open, f.focus, f.scroll = true, true, true
			}
		})
		if !fk.open {
			return
		}
		a.bindShortcut("editor.findNext", func() {
			if !a.focusInOtherPane() {
				f.step(1)
			}
		})
		a.bindShortcut("editor.findPrevious", func() {
			if !a.focusInOtherPane() {
				f.step(-1)
			}
		})
	})
	maxBody := 820 * mt.size / defaultEditorFontSize
	layoutMetrics := func(w float32) (padX, contentW float32) {
		if w > 0 {
			lv.boxW = w
		} else {
			w = lv.boxW
		}
		padX = mdMinPadX
		if w > 0 {
			padX = max(float32(math.Floor(float64((w-maxBody)/2))), mdMinPadX)
		}
		contentW = max(min(w-2*padX, maxBody), 240)
		if w <= 0 {
			contentW = maxBody
		}
		return padX, contentW
	}

	// 先构建 TextAreaBufferBase，拿到本帧焦点与选区，再叠加 TextRanges / TextGaps / TextBlocks。
	wrap.Children(func() {
		ta := ui.TextAreaBufferBase(d.liveBuf)
		lv.ta = ta
		linesReader := ta.TrackLines()
		ta.Element.Key("mdlive:"+d.path).
			Style(
				s.Width(s.Fill),
				s.Height(s.Fill),
				s.FontSize(mt.size),
				s.LineHeight(1.5),
				s.PaddingTop(20),
				s.PaddingBottom(32),
				s.PaddingX(func() float32 {
					padX, _ := layoutMetrics(wrapSize.Get().Width)
					return padX
				}),
			).
			TrackScroll(&d.mdScroll).
			Ref(&lv.ref).
			FocusRing(false)

		lv.lines = linesReader.Peek()
		// 元素首次构建或切回重建时若滚动位置仍在顶部，把光标置回文首，避免 TextAreaBuffer 默认落在文末把页面滚离顶部。
		// 必须用 PeekY 避免把外层 Dynamic 订阅到 ScrollState.place，否则任何滚动或折行高度变化都会触发整视图重建甚至死循环振荡。
		if !lv.lines.Ready() && d.mdScroll.PeekY() == 0 {
			ta.SetTextSelection(0, 0)
		}

		liveRev := ui.NewSignal(uint64(0))
		findStatusRev := ui.NewSignal(uint64(0))
		bump := func() {
			liveRev.Update(func(n uint64) uint64 { return n + 1 })
		}
		type findSnap struct {
			open   bool
			query  string
			cur    int
			scroll bool
		}
		lastFind := findSnap{open: f.open, query: f.query, cur: f.cur, scroll: f.scroll}
		lastFindN := f.n
		syncingFind := false
		lastLoadSeq := d.loadSeq
		lastImgs := d.mdImgs
		lastViewGen := a.viewGeneration.Load()
		if d.ed.Buffer != nil {
			// 分栏另一侧编辑共享源码缓冲区时，局部同步到实时编辑缓冲区而不触发整窗重建。
			syncSibling := func(_, _ uint64) {
				if d.ed.Buffer.Version() != d.liveSyncEdVer {
					d.syncLiveFromEditor()
					bump()
				}
			}
			firstEd := true
			ui.Watch(d.ed.Version, func(prev, next uint64) {
				if firstEd {
					firstEd = false
					return
				}
				syncSibling(prev, next)
			})
			firstBuf := true
			ui.Watch(d.bufRevSig().Get, func(prev, next uint64) {
				if firstBuf {
					firstBuf = false
					return
				}
				syncSibling(prev, next)
			})
		}

		type mdLiveFrame struct {
			doc    *mdLiveDoc
			ranges []ui.TextRange
			gaps   []ui.TextGap
			blocks []ui.TextBlock
			folds  []mdLiveFoldDraw
			cards  []mdLiveCardDraw
		}

		state := ui.NewMemo(func() *mdLiveFrame {
			liveRev.Get()
			d.liveBuf.Edits()
			padX, contentW := layoutMetrics(wrapSize.Get().Width)
			clampHang := func(w float32) float32 {
				return min(w, max(padX-4, 0))
			}
			if d.syncEditorFromLive() {
				doc = d.ensureLiveDoc()
			} else {
				doc = d.ensureLiveDoc()
			}
			curDoc := doc
			if curDoc == nil {
				return &mdLiveFrame{}
			}

			focused := ta.Element.Focused()
			selStart, selEnd := ta.TextSelection()
			// 鼠标按下期间沿用按下前的焦点/选区，避免语法标记突然展开把正文推偏造成误选或行宽失真。
			if lv.pressed {
				focused = lv.idleFocus
				selStart, selEnd = lv.idleSel[0], lv.idleSel[1]
			} else {
				lv.idleFocus = focused
				lv.idleSel = [2]int{selStart, selEnd}
			}
			selLineStart, selLineEnd := -1, -1
			if focused && len(curDoc.lines) > 0 {
				selLineStart = curDoc.lineAtRune(selStart)
				selLineEnd = curDoc.lineAtRune(selEnd)
			}

			// 查找栏匹配（⌘F）：只要查找栏打开且有当前命中，即使焦点停在查找输入框里也保持该命中所在折叠块/链接展开高亮。
			f.begin()
			if f.open && f.query != "" {
				lv.updateFindHits(d.liveBuf, f.query)
				f.total = len(lv.findHits)
			} else {
				lv.findQuery = ""
				lv.findHits = lv.findHits[:0]
			}
			f.end()

			findActive := false
			var findHit [2]int
			findLineStart, findLineEnd := -1, -1
			if f.open && f.query != "" && f.n > 0 && f.cur < len(lv.findHits) && len(curDoc.lines) > 0 {
				findHit = lv.findHits[f.cur]
				findActive = true
				findLineStart = curDoc.lineAtRune(findHit[0])
				findLineEnd = curDoc.lineAtRune(max(findHit[0], findHit[1]-1))
				if f.scroll {
					f.scroll = false
					ta.SetTextSelection(findHit[0], findHit[1])
					selStart, selEnd = findHit[0], findHit[1]
					selLineStart, selLineEnd = findLineStart, findLineEnd
				}
			}
			lastFind = findSnap{open: f.open, query: f.query, cur: f.cur, scroll: f.scroll}
			if f.open && f.n != lastFindN {
				lastFindN = f.n
				if !syncingFind {
					c.Post(func() {
						findStatusRev.Update(func(n uint64) uint64 { return n + 1 })
					})
				}
			} else if !f.open {
				lastFindN = f.n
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

			// 0. 块间空行折叠：未聚焦时把连续空行折成与预览一致的块间距（16em / 24em），文首文末空行折为 0；
			// 光标落入或查找命中时立即取消折叠，恢复正常可编辑空行。
			for li := 0; li < len(curDoc.lines); {
				if curDoc.info[li].kind != liveLineNormal || !curDoc.info[li].blank {
					li++
					continue
				}
				b0 := li
				for li+1 < len(curDoc.lines) && curDoc.info[li+1].kind == liveLineNormal && curDoc.info[li+1].blank {
					li++
				}
				b1 := li
				li++
				if b0 == 0 && b1 == len(curDoc.lines)-1 {
					continue
				}
				if blockActive(b0, b1) {
					continue
				}
				h := float32(0)
				if b0 > 0 && b1 < len(curDoc.lines)-1 {
					h = mdLiveBlockGap(mt, curDoc.info[b0-1].kind, curDoc.info[b1+1].kind)
				}
				blocks = append(blocks, ui.TextBlock{First: b0, Last: b1, Height: h})
			}

			// 1. YAML Frontmatter（折叠态对齐预览的无框属性列表；聚焦时展开为源码编辑卡）
			if curDoc.fmEndLine >= 0 {
				if !blockActive(0, curDoc.fmEndLine) {
					fm := layoutLiveFrontmatter(curDoc.fmFields, contentW, mt)
					blocks = append(blocks, ui.TextBlock{First: 0, Last: curDoc.fmEndLine, Height: fm.totalH})
					folds = append(folds, mdLiveFoldDraw{kind: foldFrontmatter, first: 0, last: curDoc.fmEndLine, height: fm.totalH, fm: fm})
				} else {
					cards = append(cards, mdLiveCardDraw{first: 0, last: curDoc.fmEndLine, isFront: true})
					for li := 0; li <= curDoc.fmEndLine; li++ {
						l := curDoc.lines[li]
						col := s.Palette.TextMuted
						if li == 0 || li == curDoc.fmEndLine {
							col = p.faint
						}
						if l.runeEnd > l.runeStart {
							ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Font: monoFont, Size: mt.monoSize, Color: col})
						}
						g := ui.TextGap{Line: li, Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45}
						if li == 0 {
							g.Before = mt.codePadY
						}
						if li == curDoc.fmEndLine {
							g.After = mt.codePadY
						}
						gaps = append(gaps, g)
					}
				}
			}

			// 2. 围栏代码块与 Mermaid 图表
			for fi := range curDoc.fences {
				fc := &curDoc.fences[fi]
				active := blockActive(fc.startLine, fc.endLine)
				topGap := liveTopGap(curDoc, fc.startLine, mt)
				if fc.isMermaid {
					diag := diagramOf(fc.code)
					if !active && diag != nil && diag.Err == "" {
						dw, dh := diag.Size()
						const padTop, padX, padBottom float32 = 8, 12, 12
						availW := max(contentW-2*padX, 120)
						scale := float32(1)
						if dw > availW && dw > 0 {
							scale = availW / dw
						}
						totalH := topGap + float32(math.Ceil(float64(dh*scale))) + padTop + padBottom
						blocks = append(blocks, ui.TextBlock{First: fc.startLine, Last: fc.endLine, Height: totalH})
						folds = append(folds, mdLiveFoldDraw{kind: foldMermaid, first: fc.startLine, last: fc.endLine, height: totalH, topGap: topGap, diag: diag})
						continue
					}
					errMsg := ""
					if diag != nil && diag.Err != "" {
						errMsg = m.MarkdownDiagramFailed(errtext.Message(diag.Err))
					}
					cards = append(cards, mdLiveCardDraw{first: fc.startLine, last: fc.endLine, topGap: topGap, isCode: true, errMsg: errMsg})
					appendCodeFenceStyle(curDoc, fc, true, errMsg != "", topGap, mt, t, p, edTheme, &ranges, &gaps, &blocks)
					continue
				}
				cards = append(cards, mdLiveCardDraw{first: fc.startLine, last: fc.endLine, topGap: topGap, isCode: true})
				appendCodeFenceStyle(curDoc, fc, active, false, topGap, mt, t, p, edTheme, &ranges, &gaps, &blocks)
			}

			// 3. GFM 表格（非焦点折叠为与预览一致的直角对齐表；焦点时同卡片切等宽源码，| 淡色、表头加粗）
			textGen := ui.TextGeneration()
			for ti := range curDoc.tables {
				tbl := &curDoc.tables[ti]
				topGap := liveTopGap(curDoc, tbl.startLine, mt)
				if !blockActive(tbl.startLine, tbl.endLine) {
					if tbl.cached == nil || tbl.cacheW != contentW || tbl.cacheSize != mt.size || tbl.cacheDark != t.Dark || tbl.cacheGen != textGen {
						tbl.cached = layoutLiveTable(t, &tbl.block, contentW, mt)
						tbl.cacheW, tbl.cacheSize, tbl.cacheDark, tbl.cacheGen = contentW, mt.size, t.Dark, textGen
					}
					tl := tbl.cached
					totalH := topGap + tl.totalH
					blocks = append(blocks, ui.TextBlock{First: tbl.startLine, Last: tbl.endLine, Height: totalH})
					folds = append(folds, mdLiveFoldDraw{kind: foldTable, first: tbl.startLine, last: tbl.endLine, height: totalH, topGap: topGap, table: tl, tableBk: &tbl.block, tableIdx: ti})
					continue
				}
				cards = append(cards, mdLiveCardDraw{first: tbl.startLine, last: tbl.endLine, topGap: topGap, isTable: true})
				for li := tbl.startLine; li <= tbl.endLine; li++ {
					l := curDoc.lines[li]
					g := ui.TextGap{Line: li, Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45}
					if li == tbl.startLine {
						g.Before = topGap + mt.codePadY
					}
					if li == tbl.endLine {
						g.After = mt.codePadY
					}
					gaps = append(gaps, g)
					if l.runeEnd <= l.runeStart {
						continue
					}
					base := ui.TextRange{Start: l.runeStart, End: l.runeEnd, Font: monoFont, Size: mt.monoSize}
					switch li {
					case tbl.startLine:
						base.Weight = s.Weight(fwBold)
					case tbl.startLine + 1:
						base.Color = p.faint
					}
					ranges = append(ranges, base)
					if li != tbl.startLine+1 {
						// 淡化竖线分隔符 |，保持表头与数据可读性
						off := l.runeStart
						for _, r := range l.text {
							if r == '|' {
								ranges = append(ranges, ui.TextRange{Start: off, End: off + 1, Color: p.faint, Weight: s.Weight(fwBody)})
							}
							off++
						}
					}
				}
			}

			// 4. 独立图片行（按需通过 docImages 获取最新缓存，避免远端重载或分栏作废旧 mdImgs 后卡死在占位态）
			if len(curDoc.images) > 0 {
				imgs := a.docImages(d, wsPathOf())
				lastImgs = d.mdImgs
				for ii := range curDoc.images {
					im := curDoc.images[ii]
					topGap := liveTopGap(curDoc, im.line, mt)
					entry := imgs.get(im.img.src)
					if !lineActive(im.line) && (entry.src != nil || !entry.done) {
						ih := topGap + liveImageHeight(entry, contentW, mt)
						blocks = append(blocks, ui.TextBlock{First: im.line, Last: im.line, Height: ih})
						folds = append(folds, mdLiveFoldDraw{kind: foldImage, first: im.line, last: im.line, height: ih, topGap: topGap, img: entry, imgAlt: im.img.alt})
						continue
					}
					if topGap > 0 {
						gaps = append(gaps, ui.TextGap{Line: im.line, Before: topGap})
					}
					l := curDoc.lines[im.line]
					if l.runeEnd > l.runeStart {
						ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Font: monoFont, Size: mt.monoSize, Color: s.Palette.TextMuted})
					}
				}
			}

			// 5. 逐行处理标题、分割线、引用/Callout、列表/任务列表与行内语法
			quoteStep := mt.em(4) + mt.gapEm(16)
			for li := range curDoc.lines {
				info := curDoc.info[li]
				l := curDoc.lines[li]
				switch info.kind {
				case liveLineFrontmatter, liveLineFenceOpen, liveLineFenceBody, liveLineFenceClose, liveLineTable, liveLineImage:
					continue
				case liveLineNormal:
					if !info.blank {
						if topGap := liveTopGap(curDoc, li, mt); topGap > 0 {
							gaps = append(gaps, ui.TextGap{Line: li, Before: topGap})
						}
					}
				case liveLineRule:
					topGap := liveTopGap(curDoc, li, mt)
					if !lineActive(li) {
						h := topGap + mt.em(4)
						blocks = append(blocks, ui.TextBlock{First: li, Last: li, Height: h})
						folds = append(folds, mdLiveFoldDraw{kind: foldRule, first: li, last: li, height: h, topGap: topGap})
					} else if l.runeEnd > l.runeStart {
						ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Color: p.faint})
						if topGap > 0 {
							gaps = append(gaps, ui.TextGap{Line: li, Before: topGap})
						}
					}
					continue
				case liveLineHeading:
					hSize := mt.headingSize(info.headingLevel)
					// TextArea 的 LineHeight 基于正文基础字号计算，按标题倍率换算以对齐预览里 hSize * 1.25 的行高。
					g := ui.TextGap{Line: li, Before: liveTopGap(curDoc, li, mt), LineHeight: 1.25 * hSize / mt.size}
					if info.headingLevel <= 2 {
						g.After = float32(math.Round(float64(hSize*0.3))) + hairline
					}
					if l.runeEnd > l.runeStart {
						r := ui.TextRange{Start: l.runeStart, End: l.runeEnd, Size: hSize, Weight: s.Weight(fwBold)}
						if info.headingLevel == 6 {
							r.Color = s.Palette.TextMuted
						}
						ranges = append(ranges, r)
					}
					if info.prefixRunes > 0 {
						pEnd := min(l.runeStart+info.prefixRunes, l.runeEnd)
						if !lineActive(li) {
							ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: pEnd, Hidden: true})
						} else {
							// Writer 风格：# 仅首行向左悬挂在版心左侧留白，折行正文保持左对齐且窄窗不越界
							ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: pEnd, Color: p.faint, Weight: s.Weight(fwBody), Size: hSize})
							hang, _ := measureSpans(0, ui.Span{Text: info.prefixText, Style: s.Of(s.FontSize(hSize), s.FontWeight(s.Weight(fwBody)))})
							g.FirstLineHang = clampHang(hang)
						}
					}
					gaps = append(gaps, g)
				case liveLineQuote:
					topGap := liveTopGap(curDoc, li, mt)
					var g ui.TextGap
					if info.quoteAlert != alertNone {
						g = ui.TextGap{Line: li, Left: mt.em(4) + mt.gapEm(12), Right: mt.gapEm(12)}
						if li == 0 || curDoc.info[li-1].kind != liveLineQuote || curDoc.info[li-1].quoteAlert != info.quoteAlert {
							g.Before = topGap + mt.gapEm(8)
						}
						if li+1 >= len(curDoc.lines) || curDoc.info[li+1].kind != liveLineQuote || curDoc.info[li+1].quoteAlert != info.quoteAlert {
							g.After = mt.gapEm(8)
						}
					} else {
						g = ui.TextGap{Line: li, Left: float32(info.quoteDepth) * quoteStep, Before: topGap}
					}
					if l.runeEnd > l.runeStart {
						col := s.Palette.TextMuted
						if info.quoteAlert != alertNone {
							col = s.Palette.Text
							if info.alertHeader {
								col = alertColor(t, info.quoteAlert)
								ranges = append(ranges, ui.TextRange{Start: l.runeStart, End: l.runeEnd, Color: col, Weight: s.Weight(fwBold)})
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
							hang, _ := measureSpans(0, ui.Span{Text: info.prefixText, Style: s.FontSize(mt.size)})
							g.FirstLineHang = clampHang(hang)
						}
					}
					gaps = append(gaps, g)
				case liveLineList:
					indentPx := float32(info.listDepth) * mt.listColW
					before := liveTopGap(curDoc, li, mt)
					if before == 0 && li > 0 && curDoc.info[li-1].kind == liveLineList {
						// 嵌套子列表紧接父项（与 mdView.item 对齐），同级或返回外层隔 4em。
						if curDoc.info[li-1].listDepth >= info.listDepth {
							before = mt.gapEm(4)
						}
					}
					g := ui.TextGap{Line: li, Left: indentPx, Before: before}
					mStart := l.runeStart
					mEnd := min(l.runeStart+info.listMarker, l.runeEnd)
					if info.taskCheck != 0 {
						// 只要光标没有直接落进 "- [ ] " 标记内部（且不在鼠标按下瞬间），就展示可点击的圆角复选框；
						// Left 退到正文起点、FirstLineHang 向左挂出标记栏，确保多行折行与预览一致悬挂对齐。
						caretInMarker := focused && !lv.pressed && selStart >= mStart && selStart < mEnd && selEnd <= mEnd
						if !caretInMarker && mEnd > mStart {
							g.Left = indentPx + mt.listColW
							g.FirstLineHang = mt.listColW
							ranges = append(ranges, ui.TextRange{
								Start:         mStart,
								End:           mStart + 1,
								ObjectWidth:   mt.listColW,
								ObjectHeight:  mt.size * 0.85,
								ObjectDescent: mt.size * 0.15,
							})
							if mEnd > mStart+1 {
								ranges = append(ranges, ui.TextRange{Start: mStart + 1, End: mEnd, Hidden: true})
							}
						} else if mEnd > mStart {
							ranges = append(ranges, ui.TextRange{Start: mStart, End: mEnd, Color: p.faint, Font: monoFont, Size: mt.monoSize})
						}
					} else if !info.listOrdered {
						if !lineActive(li) && mEnd > mStart {
							g.Left = indentPx + mt.listColW
							g.FirstLineHang = mt.listColW
							ranges = append(ranges, ui.TextRange{
								Start:         mStart,
								End:           mStart + 1,
								ObjectWidth:   mt.listColW,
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
						if !lineActive(li) {
							colW := orderedListColWidth(curDoc, li, mt)
							g.Left = indentPx + colW
							g.FirstLineHang = colW
							ranges = append(ranges, ui.TextRange{
								Start:         mStart,
								End:           mStart + 1,
								ObjectWidth:   colW,
								ObjectHeight:  mt.size * 0.85,
								ObjectDescent: mt.size * 0.15,
							})
							if mEnd > mStart+1 {
								ranges = append(ranges, ui.TextRange{Start: mStart + 1, End: mEnd, Hidden: true})
							}
						} else {
							numStart := min(l.runeStart+info.listIndent, mEnd)
							if numStart > mStart {
								ranges = append(ranges, ui.TextRange{Start: mStart, End: numStart, Hidden: true})
							}
							ranges = append(ranges, ui.TextRange{Start: numStart, End: mEnd, Color: s.Palette.TextMuted})
						}
					}
					gaps = append(gaps, g)
				}

				// 行内语法（Span 级精准展开，未命中的同行为渲染态）
				for _, in := range curDoc.inlines[li] {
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
							codeSize := mt.monoSize
							if info.kind == liveLineHeading {
								codeSize = mt.headingSize(info.headingLevel) * 0.85
							}
							pal := colors(t)
							r.Font, r.Size, r.Color, r.Background, r.Radius = monoFont, codeSize, pal.inlineCodeFg, pal.inlineCodeBg, rSmall
						case inlineBoldItalic:
							r.Weight, r.Italic = s.Weight(fwBold), true
						case inlineBold:
							r.Weight = s.Weight(fwBold)
						case inlineItalic:
							r.Italic = true
						case inlineStrike:
							r.Strikethrough = true
						case inlineLink, inlineWiki, inlineAutoLink:
							r.Color, r.Underline = s.Palette.Accent, true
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

			return &mdLiveFrame{
				doc:    curDoc,
				ranges: ranges,
				gaps:   gaps,
				blocks: blocks,
				folds:  folds,
				cards:  cards,
			}
		})

		ta.TextRanges(func() []ui.TextRange { return state.Get().ranges })
		ta.TextGaps(func() []ui.TextGap { return state.Get().gaps })
		ta.TextBlocks(func() []ui.TextBlock { return state.Get().blocks })

		// 稳定挂载在 DynamicOn 中时，局部感知查找栏状态、磁盘重载/图片缓存换代或外部缓冲区同步，不触发 TextArea 重建。
		ui.Watch(a.sigs.track, func(_, _ uint64) {
			dirty := false
			if d.ed.Buffer != nil && d.ed.Buffer.Version() != d.liveSyncEdVer {
				d.syncLiveFromEditor()
				dirty = true
			}
			if curGen := a.viewGeneration.Load(); d.loadSeq != lastLoadSeq || d.mdImgs != lastImgs || curGen != lastViewGen || (a.remoteHost() && d.mdImgs != nil && !d.mdImgs.request.current()) {
				lastLoadSeq, lastImgs, lastViewGen = d.loadSeq, d.mdImgs, curGen
				dirty = true
			}
			curFind := findSnap{open: f.open, query: f.query, cur: f.cur, scroll: f.scroll}
			findChanged := curFind != lastFind
			if findChanged {
				lastFind = curFind
				dirty = true
			}
			if dirty {
				syncingFind = findChanged
				bump()
				_ = state.Peek()
				syncingFind = false
			}
		})

		ta.OnChange(func() {
			wasMod := d.reportedMod
			if d.syncEditorFromLive() {
				d.notifyBufEdit()
				bump()
				nowMod := d.isModified()
				if nowMod != wasMod {
					d.reportedMod = nowMod
					a.markDirty()
				}
				if d.anyViewComposing() {
					d.cancelAutoSave()
				} else if nowMod {
					a.scheduleAutoSave(d)
				} else {
					d.cancelAutoSave()
				}
			} else {
				bump()
			}
		})
		ta.Element.OnFocus(func(focused bool) {
			// 未聚焦点击时引擎先 setFocus 再派发 PointerPress；获焦刷新延后到 Post，
			// 避免旧光标处折叠块在 ed.indexAt 计算点击落点前提前展开偏移全文坐标。
			if focused {
				c.Post(bump)
				return
			}
			bump()
		})
		// 文档状态或文本行布局变化时触发实时编辑器底层背景与前景覆盖层重绘，Draw 内部用 Peek 避免在绘制期订阅信号。
		ui.Effect(func() {
			state.Get()
			lv.lines = linesReader.Get()
			ta.Element.Repaint()
		})

		docOf := func() *mdLiveDoc { return state.Peek().doc }

		// 卸载时若指针仍处于按下态（如拖拽/按住途中被外部重建），重置 pressed 避免卡在抑制折叠态，并释放宽表格滚动条控制器。
		ui.OnCleanup(func() {
			docOf().detachTableBars()
			lv.hoverTableIdx = 0
			lv.pressed = false
			if lv.ta == ta {
				lv.ta = nil
			}
		})

		// 悬停宽表格底部滚动条热区时淡入横向滚动条，离开后淡出（走引擎共享 VSync 驱动）。
		setTableHover := func(nextIdx int) {
			if nextIdx == lv.hoverTableIdx {
				return
			}
			prevIdx := lv.hoverTableIdx
			lv.hoverTableIdx = nextIdx
			if curDoc := docOf(); curDoc != nil {
				if prevIdx > 0 && prevIdx-1 < len(curDoc.tables) {
					b := &curDoc.tables[prevIdx-1].barFade
					b.Attach(c, ta.Element.Repaint)
					b.Sync(true, false, false)
				}
				if nextIdx > 0 && nextIdx-1 < len(curDoc.tables) {
					b := &curDoc.tables[nextIdx-1].barFade
					b.Attach(c, ta.Element.Repaint)
					b.Sync(true, true, false)
				}
			}
			ta.Element.Repaint()
		}
		ta.Element.OnPointerMove(func(x, y float32) {
			hoverIdx := 0
			if len(lv.wideTables) > 0 {
				lv.lines = linesReader.Peek().Live()
				ox, oy, _ := lv.lines.ContentOrigin()
				cx := x - ox
				cy := y - oy + lv.lines.Scroll()
				for _, hit := range lv.wideTables {
					br := hit.barRect
					if br.W > 0 && br.H > 0 && cx >= br.X && cx <= br.X+br.W && cy >= br.Y && cy <= br.Y+br.H {
						hoverIdx = hit.tableIdx + 1
						break
					}
				}
			}
			setTableHover(hoverIdx)
		})
		ta.Element.OnHover(func(in bool) {
			if !in {
				setTableHover(0)
			}
		})

		// 点击交互：追踪按下态与指针位置；点击复选框原地翻转（走 ReplaceText 保留撤销栈），⌘+点击链接校验行宽后跳转。
		var lastPtrX, lastPtrY float32
		ta.Element.OnPointer(func(ev ui.PointerEvent) {
			lastPtrX, lastPtrY = ev.X, ev.Y
			if ev.Button == 1 && ev.Kind == ui.PointerPress {
				// 右键点击折叠块/隐藏标记移动光标后刷新展开态。
				c.Post(bump)
				return
			}
			if ev.Button != 0 {
				return
			}
			switch ev.Kind {
			case ui.PointerPress:
				lv.pressed = true
				bump()
			case ui.PointerRelease, ui.PointerCancel:
				lv.pressed = false
				c.Post(bump)
			}
		})
		ta.Element.OnClick(func() {
			curDoc := state.Peek().doc
			if curDoc == nil {
				return
			}
			lv.lines = linesReader.Peek().Live()
			ox, oy, _ := lv.lines.ContentOrigin()
			cx := lastPtrX - ox
			cy := lastPtrY - oy + lv.lines.Scroll()
			if handleLiveCheckboxClick(d, curDoc, lv, cx, cy, ta) {
				wasMod := d.reportedMod
				d.syncEditorFromLive()
				bump()
				nowMod := d.isModified()
				if nowMod != wasMod {
					d.reportedMod = nowMod
					a.markDirty()
				}
				if nowMod {
					a.scheduleAutoSave(d)
				} else {
					d.cancelAutoSave()
				}
			} else if ui.Current().Modifiers()&ui.Cmd != 0 {
				a.handleLiveLinkClick(m, w, d, curDoc, lv, cx, ta)
				a.markDirty()
			} else {
				bump()
			}
		})

		// 宽表格横向滚动（触控板水平滑动或 Shift+滚轮），其余输入放行给 TextArea 自身处理。
		ta.Element.OnScroll(func(ev ui.ScrollEvent) bool {
			if len(lv.wideTables) == 0 {
				return false
			}
			dx := ev.DX
			if dx == 0 && ev.Mods&ui.Shift != 0 {
				dx = ev.DY
			}
			if dx == 0 {
				return false
			}
			curDoc := state.Peek().doc
			if curDoc == nil {
				return false
			}
			lv.lines = linesReader.Peek().Live()
			ox, oy, _ := lv.lines.ContentOrigin()
			cx := ev.X - ox
			cy := ev.Y - oy + lv.lines.Scroll()
			for _, hit := range lv.wideTables {
				r := hit.rect
				if cx >= r.X && cx <= r.X+r.W && cy >= r.Y && cy <= r.Y+r.H && hit.tableIdx >= 0 && hit.tableIdx < len(curDoc.tables) {
					tbl := &curDoc.tables[hit.tableIdx]
					next := min(max(tbl.scrollX+dx, 0), hit.maxX)
					changed := next != tbl.scrollX
					tbl.scrollX = next
					if changed {
						tbl.barFade.Attach(c, ta.Element.Repaint)
						tbl.barFade.Flash()
						ta.Element.Repaint()
					}
					return changed || math.Abs(float64(ev.DX)) > math.Abs(float64(ev.DY))
				}
			}
			return false
		})

		// 智能回车（列表续行）与 Tab 缩进（基于回调当下最新文本，走 TextKey.Replace 支持 ⌘Z 撤销）
		inCodeOrFrontmatter := func(pos int) bool {
			curDoc := state.Peek().doc
			if curDoc == nil {
				return false
			}
			li := curDoc.lineAtRune(pos)
			if li < 0 || li >= len(curDoc.info) {
				return false
			}
			switch curDoc.info[li].kind {
			case liveLineFrontmatter, liveLineFenceOpen, liveLineFenceBody, liveLineFenceClose:
				return true
			}
			return false
		}
		ta.OnTextKey(func(k ui.TextKey) bool {
			if k.Mods == 0 && k.Key == ui.KeyEnter {
				s0, s1 := k.Selection()
				if s0 == s1 && !inCodeOrFrontmatter(s0) {
					if from, to, ins, ok := mdLiveContinueListAtText(k.Text(), s0); ok {
						k.Replace(from, to, ins)
						c.Post(bump)
						return true
					}
				}
			}
			if k.Key == ui.KeyTab && (k.Mods == 0 || k.Mods == ui.Shift) {
				s0, s1 := k.Selection()
				if s0 == s1 && !inCodeOrFrontmatter(s0) {
					if from, to, ins, nextPos, ok := mdLiveIndentListAtText(k.Text(), s0, k.Mods == ui.Shift); ok {
						k.Replace(from, to, ins)
						k.SetSelection(nextPos, nextPos)
						c.Post(bump)
						return true
					}
				}
			}
			// 方向键/选区移动等按键由 TextArea 消费后立即刷新当前行展开态
			c.Post(bump)
			return false
		})

		// 背景装饰层通过 DrawUnder 在 TextArea 完成当帧排版并解析可见行后、文字与选区绘制前同帧绘出，
		// 避免父容器 Draw 先于子 TextArea 排版导致首帧缺背景及缩窗/展开块时背景滞后一帧闪动。
		ta.DrawUnder(func(painter *ui.Painter, rect ui.Rect) {
			lv.lines = linesReader.Peek().Live()
			fr := state.Peek()
			if fr.doc == nil {
				return
			}
			painter.Clip(rect, 0, func() {
				drawLiveBackgrounds(painter, rect, fr.doc, lv, fr.cards, mt, t, p)
			})
		})

		// 前景覆盖层（在文字之后画：折叠的表格、Mermaid 图、图片、Frontmatter、分割线、复选框与列表圆点）
		ta.Element.DrawOver(func(painter *ui.Painter, rect ui.Rect) {
			lv.lines = linesReader.Peek().Live()
			fr := state.Peek()
			if fr.doc == nil {
				return
			}
			painter.Clip(rect, 0, func() {
				drawLiveOverlays(painter, rect, fr.doc, lv, fr.folds, mt, t, p)
			})
		})

		// 显式建独立 ui.Dynamic 以隔离局部 findStatusRev 订阅，避免查找计数刷新扩散到外层文档视图。
		ui.Dynamic(func() {
			a.sigs.track()
			if ui.InWindow() {
				wc := ui.Current()
				_ = currentTheme(wc)
				_ = reduceMotion(wc)
				_ = wc.Locale()
			}
			if f.open {
				findStatusRev.Get()
			}
			a.sigs.inBuild++
			defer func() { a.sigs.inBuild-- }()
			// 关闭查找栏直接把焦点还给实时编辑文本框，避免焦点落到外层 scope 后无法立刻继续编辑。
			f.bar(a, ta.Element)
		})
	})
}

func appendCodeFenceStyle(
	doc *mdLiveDoc,
	fc *mdLiveFence,
	active, showErrPad bool,
	topGap float32,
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
		*blocks = append(*blocks, ui.TextBlock{First: fc.startLine, Last: fc.startLine, Height: topGap + topPad})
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
		openGap := ui.TextGap{Line: fc.startLine, Before: topGap + max(topPad-mt.em(4), 0), Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45 * 0.85}
		if !hasClose && bodyEnd == fc.startLine {
			openGap.After = mt.codePadY
		}
		*gaps = append(*gaps, openGap)
		if hasClose {
			closeLine := doc.lines[fc.endLine]
			if closeLine.runeEnd > closeLine.runeStart {
				*ranges = append(*ranges, ui.TextRange{Start: closeLine.runeStart, End: closeLine.runeEnd, Font: monoFont, Size: mt.monoSize, Color: p.faint})
			}
			*gaps = append(*gaps, ui.TextGap{Line: fc.endLine, After: mt.codePadY, Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45 * 0.85})
		}
	}
	for li := fc.startLine + 1; li <= bodyEnd; li++ {
		l := doc.lines[li]
		// TextArea 的 LineHeight 基于正文基础字号计算，乘以 0.85 对齐预览里 monoSize * 1.45 的实际行高。
		g := ui.TextGap{Line: li, Left: mt.codePadX, Right: mt.codePadX, LineHeight: 1.45 * 0.85}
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

// orderedListColWidth 按同层连续有序列表中最长序号计算标记栏宽度，与 mdView.list 一致。
func orderedListColWidth(doc *mdLiveDoc, li int, mt mdLiveMetrics) float32 {
	depth := doc.info[li].listDepth
	start := li
	for start > 0 && doc.info[start-1].kind == liveLineList && doc.info[start-1].listOrdered && doc.info[start-1].listDepth == depth {
		start--
	}
	end := li
	for end+1 < len(doc.info) && doc.info[end+1].kind == liveLineList && doc.info[end+1].listOrdered && doc.info[end+1].listDepth == depth {
		end++
	}
	maxLen := 0
	for i := start; i <= end; i++ {
		maxLen = max(maxLen, len(doc.info[i].listOrdText))
	}
	return max(mt.listColW, float32(math.Ceil(float64(float32(maxLen)*mt.size*0.6)))+mt.gapEm(6))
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

func handleLiveCheckboxClick(d *fileDoc, doc *mdLiveDoc, lv *mdLiveView, cx, cy float32, el *ui.TextAreaElement) bool {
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

func (a *app) handleLiveLinkClick(m locales.Messages, w *workspace, d *fileDoc, doc *mdLiveDoc, lv *mdLiveView, cx float32, el *ui.TextAreaElement) {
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
		y0 := baseY + lv.lines.Top(card.first) + card.topGap
		y1 := baseY + lv.lines.Top(card.last+1)
		if y1 > y0 {
			box := ui.Rect{X: baseX, Y: y0, W: cw, H: y1 - y0}
			painter.Fill(box, codeBackground(t), rRow)
			if card.isTable {
				painter.Border(box, p.line, hairline, rRow)
			}
			if card.errMsg != "" {
				tl := ui.ShapeText(card.errMsg, withUIFont(s.FontSize(mt.smallSize)), max(cw-2*mt.codePadX, 80))
				painter.Text(tl, baseX+mt.codePadX, y0+mt.codePadY, t.Danger)
			}
		}
	}

	// 2. H1/H2 底部细线（位置与 mdView.headingBlock 的 round(size*0.3) 保持一致）
	for li := first; li <= last && li < len(doc.info); li++ {
		info := doc.info[li]
		if info.kind == liveLineHeading && info.headingLevel <= 2 {
			pr := lv.lines.ParaRect(li)
			ly := baseY + pr.Y + pr.H + float32(math.Round(float64(mt.headingSize(info.headingLevel)*0.3)))
			painter.Line(baseX, ly, baseX+cw, ly, hairline, p.line)
		}
	}

	// 3. 连续引用块合并绘制竖条和 Callout 淡底（向前找到完整块起点，避免滚动到中途出现假圆角）
	quoteStep := mt.em(4) + mt.gapEm(16)
	barW := mt.em(4)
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
		if alert != alertNone {
			y0 := baseY + lv.lines.Top(start) + liveTopGap(doc, start, mt)
			y1 := baseY + lv.lines.Top(end+1)
			if y1 > y0 {
				ac := alertColor(t, alert)
				cardRect := ui.Rect{X: baseX, Y: y0, W: cw, H: y1 - y0}
				painter.Clip(cardRect, rRow, func() {
					painter.Fill(cardRect, soft(t, ac), 0)
					painter.Fill(ui.Rect{X: baseX, Y: y0, W: barW, H: y1 - y0}, ac, 0)
				})
			}
		} else {
			for q := max(start, first); q <= min(end, last); q++ {
				qy0 := baseY + lv.lines.Top(q)
				if q == start {
					qy0 = baseY + lv.lines.ParaRect(q).Y
				}
				qy1 := baseY + lv.lines.Top(q+1)
				if q == end {
					pr := lv.lines.ParaRect(q)
					qy1 = baseY + pr.Y + pr.H
				}
				if qy1 > qy0 {
					for d := range doc.info[q].quoteDepth {
						bx := baseX + float32(d)*quoteStep
						painter.Fill(ui.Rect{X: bx, Y: qy0, W: barW, H: qy1 - qy0}, p.line, 0)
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
	prefs := painter.Preferences()
	ox, oy, cw := lv.lines.ContentOrigin()
	scroll := lv.lines.Scroll()
	baseX := rect.X + ox
	baseY := rect.Y + oy - scroll

	// 1. 折叠块绘制（Frontmatter、表格、Mermaid、图片、分割线）
	lv.wideTables = lv.wideTables[:0]
	for _, fd := range folds {
		if fd.last < first || fd.first > last {
			continue
		}
		y := baseY + lv.lines.Top(fd.first) + fd.topGap
		box := ui.Rect{X: baseX, Y: y, W: cw, H: fd.height - fd.topGap}
		switch fd.kind {
		case foldRule:
			painter.Fill(ui.Rect{X: baseX, Y: y, W: cw, H: mt.em(4)}, p.line, 0)
		case foldFrontmatter:
			if fd.fm != nil {
				drawLiveFrontmatter(painter, box, fd.fm, t)
			}
		case foldTable:
			if fd.table != nil && fd.tableBk != nil {
				var scrollX *float32
				var barAlpha float32
				if fd.tableIdx >= 0 && fd.tableIdx < len(doc.tables) {
					tbl := &doc.tables[fd.tableIdx]
					scrollX = &tbl.scrollX
					if prefs.AlwaysShowScrollbars {
						barAlpha = 1
					} else {
						barAlpha = tbl.barFade.Opacity()
					}
				}
				if maxX := drawLiveTable(painter, box, fd.table, fd.tableBk, scrollX, barAlpha, t, p); maxX > 0 && fd.tableIdx >= 0 {
					tableRect := ui.Rect{X: 0, Y: lv.lines.Top(fd.first) + fd.topGap, W: min(fd.table.totalW, cw), H: fd.table.totalH}
					var barRect ui.Rect
					if fd.table.scrollBarH > 0 {
						barRect = ui.Rect{X: tableRect.X, Y: tableRect.Y + tableRect.H - fd.table.scrollBarH, W: tableRect.W, H: fd.table.scrollBarH}
					}
					lv.wideTables = append(lv.wideTables, mdLiveWideTableHit{
						tableIdx: fd.tableIdx,
						rect:     tableRect,
						barRect:  barRect,
						maxX:     maxX,
					})
				}
			}
		case foldMermaid:
			if fd.diag != nil {
				drawLiveMermaid(painter, box, fd.diag, t)
			}
		case foldImage:
			drawLiveImage(painter, box, fd.img, fd.imgAlt, mt, t)
		}
	}

	// 2. 列表圆点、任务复选框与有序列表序号（对齐 mdView.list 的 32em 左栏与首行中线）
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
		pr := lv.lines.ParaRect(li)
		firstLineH := mt.size * 1.5
		wx := baseX + r.X
		if info.taskCheck != 0 {
			side := mt.size * 14 / 16
			gap := mt.size * 6 / 16
			cbContent := ui.Rect{
				X: r.X + r.W - gap - side,
				Y: pr.Y + (firstLineH-side)/2,
				W: side,
				H: side,
			}
			lv.checkboxes = append(lv.checkboxes, mdLiveCheckboxHit{line: li, rect: cbContent})
			cb := ui.Rect{X: baseX + cbContent.X, Y: baseY + cbContent.Y, W: side, H: side}
			drawTaskCheckBox(painter, cb, info.taskCheck == 2, t)
		} else if !info.listOrdered {
			d := mt.size * 0.3
			dot := ui.Rect{
				X: wx + r.W - mt.size*0.7 - d/2,
				Y: baseY + pr.Y + (firstLineH-d)/2,
				W: d,
				H: d,
			}
			switch min(info.listDepth, 2) {
			case 0:
				painter.Fill(dot, t.TextMuted, d/2)
			case 1:
				painter.Border(dot, t.TextMuted, 1.2, d/2)
			default:
				painter.Fill(dot, t.TextMuted, 1)
			}
		} else if info.listOrdText != "" {
			tl := ui.ShapeText(info.listOrdText, withUIFont(s.Of(s.FontSize(mt.size), s.LineHeight(1.5), s.FontFeatures("tnum"))), 0)
			painter.Text(tl, wx+r.W-mt.gapEm(6)-tl.Width, baseY+pr.Y, t.TextMuted)
		}
	}
}

func layoutLiveFrontmatter(fields []mdField, contentW float32, mt mdLiveMetrics) *mdLiveFMLayout {
	const rowGap float32 = 6
	const colGap float32 = 16
	keyW := mt.gapEm(146)
	valW := max(contentW-keyW-colGap, 40)
	attr := s.Of(s.FontSize(mt.smallSize), s.LineHeight(1.5))
	rows := make([]mdLiveFMRow, len(fields))
	var y float32
	for i, f := range fields {
		if i > 0 {
			y += rowGap
		}
		indent := float32(f.depth) * treeIndent
		kt := shapeMDLiveText(f.key, attr, max(keyW-indent, 24))
		kh := kt.h
		var vt *mdLiveText
		var vh float32
		if f.value != "" {
			vt = shapeMDLiveText(f.value, attr, valW)
			vh = vt.h
		}
		rh := max(max(kh, vh), mt.smallSize*1.5)
		rows[i] = mdLiveFMRow{indent: indent, y: y, key: kt, val: vt}
		y += rh
	}
	return &mdLiveFMLayout{keyW: keyW, colGap: colGap, rows: rows, totalH: y}
}

func drawLiveFrontmatter(painter *ui.Painter, box ui.Rect, fm *mdLiveFMLayout, t *ui.Theme) {
	for _, row := range fm.rows {
		if row.key != nil {
			row.key.paint(painter, box.X+row.indent, box.Y+row.y, t.TextMuted)
		}
		if row.val != nil {
			row.val.paint(painter, box.X+fm.keyW+fm.colGap, box.Y+row.y, t.Text)
		}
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
	padX := mt.gapEm(13)
	padY := mt.gapEm(6)
	cellPad := 2*padX + 1
	minW := make([]float32, cols)
	maxW := make([]float32, cols)
	baseAttr := withUIFont(s.Of(s.FontSize(mt.size), s.LineHeight(1.5)))
	cjk := map[uint16]float32{}
	for ri, row := range b.rows {
		header := ri == 0
		for ci := range cols {
			var cell []mdInline
			if ci < len(row) {
				cell = row[ci]
			}
			spans := liveCellSpans(t, cell, header, mt)
			l := ui.ShapeRichText(spans, baseAttr, 0)
			maxW[ci] = max(maxW[ci], l.Width+cellPad)
			for idx, in := range cell {
				sp := spans[idx]
				key := uint16(in.style)
				if header {
					key |= 1 << 15
				}
				for _, word := range strings.Fields(in.text) {
					var run []rune
					flush := func() {
						if len(run) > 0 {
							sp.Text = string(run)
							wl := ui.ShapeRichText([]ui.Span{sp}, baseAttr, 0)
							minW[ci] = max(minW[ci], wl.Width+cellPad)
							run = run[:0]
						}
					}
					for _, ch := range word {
						if !wideRune(ch) {
							run = append(run, ch)
							continue
						}
						flush()
						ww, ok := cjk[key]
						if !ok {
							sp.Text = string(rune(0x4E2D))
							wl := ui.ShapeRichText([]ui.Span{sp}, baseAttr, 0)
							ww = wl.Width
							cjk[key] = ww
						}
						minW[ci] = max(minW[ci], ww+cellPad)
					}
					flush()
				}
			}
			minW[ci] = max(minW[ci], cellPad)
		}
	}
	var sumMin, sumMax float32
	for ci := range cols {
		sumMin += minW[ci]
		sumMax += maxW[ci]
	}
	innerAvail := max(availW-2*hairline, 0)
	colW := make([]float32, cols)
	wide := false
	switch {
	case innerAvail > 0 && sumMax <= innerAvail && sumMax > 0:
		// 与 mdView.tableWith 保持一致：宽度富足时按自然宽等比铺满容器，末列吸收取整余差。
		var used float32
		for ci := range cols {
			if ci == cols-1 {
				colW[ci] = max(maxW[ci], innerAvail-used)
			} else {
				w := float32(math.Floor(float64(innerAvail * maxW[ci] / sumMax)))
				w = max(w, maxW[ci])
				colW[ci] = w
				used += w
			}
		}
	case innerAvail > 0 && sumMin <= innerAvail:
		var used float32
		span := max(sumMax-sumMin, 1)
		for ci := range cols {
			if ci == cols-1 {
				colW[ci] = max(minW[ci], innerAvail-used)
			} else {
				w := float32(math.Floor(float64(minW[ci] + (innerAvail-sumMin)*(maxW[ci]-minW[ci])/span)))
				w = max(w, minW[ci])
				colW[ci] = w
				used += w
			}
		}
	default:
		// 宽表格与 mdView.tableWith 保持同一列宽策略（每列保底 minW、封顶 360），绝不压碎单词，溢出部分横向滚动。
		wide = innerAvail > 0
		for ci := range cols {
			colW[ci] = max(minW[ci], min(maxW[ci], 360))
		}
	}
	totalW := float32(2 * hairline)
	for ci := range cols {
		totalW += colW[ci]
	}
	if availW > 0 && !wide {
		totalW = min(totalW, availW)
	}
	cells := make([][]*mdLiveText, len(b.rows))
	rowH := make([]float32, len(b.rows))
	totalH := float32(2 * hairline) // 上下外框边线，与 mdView.tableWith 的 wrap.BorderWidth(hairline) 一致
	for ri, row := range b.rows {
		cells[ri] = make([]*mdLiveText, cols)
		maxH := mt.size * 1.5
		for ci := range cols {
			var cell []mdInline
			if ci < len(row) {
				cell = row[ci]
			}
			spans := liveCellSpans(t, cell, ri == 0, mt)
			cellPadX := min(padX, colW[ci]/4)
			rightEdge := cellEdge(ci < cols-1)
			tl := shapeMDLiveRichText(spans, baseAttr, max(colW[ci]-2*cellPadX-rightEdge, 8))
			cells[ri][ci] = tl
			maxH = max(maxH, tl.h)
		}
		h := maxH + 2*padY
		if ri+1 < len(b.rows) {
			h += hairline
		}
		rowH[ri] = h
		totalH += h
	}
	scrollBarH := float32(0)
	if wide && availW > 0 && totalW > availW {
		scrollBarH = 12 // 与 mdView.table 的 ScrollHorizontal 底部滚动条留白一致
		totalH += scrollBarH
	}
	return &mdLiveTableLayout{
		cols:       cols,
		colW:       colW,
		rowH:       rowH,
		cells:      cells,
		totalW:     totalW,
		totalH:     totalH,
		padX:       padX,
		padY:       padY,
		wide:       wide,
		scrollBarH: scrollBarH,
	}
}

func liveCellSpans(t *ui.Theme, cell []mdInline, header bool, mt mdLiveMetrics) []ui.Span {
	if len(cell) == 0 {
		return []ui.Span{{Text: " ", Style: s.FontSize(mt.size)}}
	}
	out := make([]ui.Span, 0, len(cell))
	for _, in := range cell {
		attrs := []s.Attr{s.FontSize(mt.size), s.FontFeatures("tnum")}
		if header || in.style&mdBold != 0 {
			attrs = append(attrs, s.FontWeight(s.Weight(fwBold)))
		}
		if in.style&mdItalic != 0 {
			attrs = append(attrs, s.Italic(true))
		}
		if in.style&mdStrike != 0 {
			attrs = append(attrs, s.Strikethrough(true))
		}
		if in.style&(mdMono|mdKbd) != 0 {
			pal := colors(t)
			attrs = append(attrs, s.Font(monoFont), s.FontSize(mt.monoSize), s.TextColor(pal.inlineCodeFg), s.Background(pal.inlineCodeBg), s.Padding(2, 4), s.Margin(0, 2), s.Radius(rSmall))
		}
		if in.url != "" {
			attrs = append(attrs, s.TextColor(t.Accent), s.Underline(true))
		}
		out = append(out, ui.Span{Text: in.text, Style: s.Of(attrs...)})
	}
	return out
}

func drawLiveTable(painter *ui.Painter, box ui.Rect, tl *mdLiveTableLayout, b *mdBlock, scrollX *float32, barAlpha float32, t *ui.Theme, p palette) float32 {
	viewW := min(tl.totalW, box.W)
	maxScroll := max(tl.totalW-viewW, 0)
	sx := float32(0)
	if scrollX != nil {
		sx = min(max(*scrollX, 0), maxScroll)
		*scrollX = sx
	}
	// 外框与 mdView.tableWith 一致：包含底部横向滚动条留白（tl.scrollBarH）并带 rControl 圆角。
	viewRect := ui.Rect{X: box.X, Y: box.Y, W: viewW, H: tl.totalH}
	painter.Clip(viewRect, rControl, func() {
		y := viewRect.Y + hairline
		for ri := range tl.cells {
			h := tl.rowH[ri]
			contentH := h
			if ri+1 < len(tl.cells) {
				contentH -= hairline
			}
			// 与 mdView.cells 对齐：表头行铺独立柔和底色 p.tableHead，表体保持纯净无斑马纹。
			if ri == 0 {
				painter.Fill(ui.Rect{X: viewRect.X, Y: y, W: viewRect.W, H: contentH}, p.tableHead, 0)
			}
			x := viewRect.X + hairline - sx
			for ci := 0; ci < tl.cols; ci++ {
				w := tl.colW[ci]
				rightEdge := cellEdge(ci < tl.cols-1)
				innerW := w - rightEdge
				cellLayout := tl.cells[ri][ci]
				if cellLayout != nil {
					sw := cellLayout.w
					cellPad := min(tl.padX, w/4)
					tx := x + cellPad
					if ci < len(b.align) {
						switch b.align[ci] {
						case s.Center:
							tx = x + max((innerW-sw)/2, cellPad)
						case s.End:
							tx = x + max(innerW-cellPad-sw, cellPad)
						}
					}
					cellLayout.paint(painter, tx, y+tl.padY, t.Text)
				}
				if ci+1 < tl.cols {
					painter.Line(x+innerW, y, x+innerW, y+contentH, hairline, p.line)
				}
				x += w
			}
			if ri+1 < len(tl.cells) {
				painter.Line(viewRect.X, y+contentH, viewRect.X+viewRect.W, y+contentH, hairline, p.line)
			}
			y += h
		}
		if maxScroll > 0 && tl.scrollBarH > 0 && barAlpha > 0 {
			const barH float32 = 4
			barY := viewRect.Y + viewRect.H - hairline - tl.scrollBarH + (tl.scrollBarH-barH)/2
			thumbW := max(viewW*viewW/tl.totalW, 24)
			thumbX := viewRect.X + hairline + (viewW-2*hairline-thumbW)*(sx/maxScroll)
			painter.Fill(ui.Rect{X: thumbX, Y: barY, W: thumbW, H: barH}, tableScrollbarThumb(p, barAlpha), barH/2)
		}
	})
	painter.Border(viewRect, p.line, hairline, rControl)
	return maxScroll
}

func drawLiveMermaid(painter *ui.Painter, box ui.Rect, diag *diagram.Diagram, t *ui.Theme) {
	const padTop, padX, padBottom float32 = 8, 12, 12
	painter.Fill(box, codeBackground(t), rRow)
	dw, dh := diag.Size()
	availW := max(box.W-2*padX, 1)
	availH := max(box.H-padTop-padBottom, 1)
	scale := min(float32(1), min(availW/max(dw, 1), availH/max(dh, 1)))
	rw, rh := dw*scale, dh*scale
	dst := ui.Rect{X: box.X + (box.W-rw)/2, Y: box.Y + padTop + (availH-rh)/2, W: rw, H: rh}
	diag.Draw(painter, dst)
}

func liveImageHeight(entry mdImgEntry, availW float32, mt mdLiveMetrics) float32 {
	if entry.src == nil || entry.w <= 0 || entry.h <= 0 {
		return mt.smallSize*1.5 + 2*mt.gapEm(2)
	}
	w, h := entry.w, entry.h
	if w > availW && availW > 0 {
		h = h * availW / w
	}
	return max(h, 1)
}

func drawLiveImage(painter *ui.Painter, box ui.Rect, entry mdImgEntry, alt string, mt mdLiveMetrics, t *ui.Theme) {
	if entry.src == nil {
		label := alt
		if label == "" {
			label = "..."
		}
		tl := ui.ShapeText(label, withUIFont(s.FontSize(mt.smallSize)), max(box.W-2*mt.gapEm(8), 40))
		tw, th := tl.Width, tl.Height
		padX, padY := mt.gapEm(8), mt.gapEm(2)
		pill := ui.Rect{X: box.X, Y: box.Y, W: min(tw+2*padX, box.W), H: th + 2*padY}
		painter.Fill(pill, codeBackground(t), rSmall)
		painter.Text(tl, pill.X+padX, pill.Y+padY, t.TextMuted)
		return
	}
	availW := box.W
	availH := max(box.H, 1)
	w, h := entry.w, entry.h
	if w > availW && w > 0 {
		h = h * availW / w
		w = availW
	}
	if h > availH && h > 0 {
		w = w * availH / h
		h = availH
	}
	dst := ui.Rect{X: box.X, Y: box.Y, W: w, H: h}
	painter.Image(entry.src, dst, ui.Contain)
}

func alertColor(t *ui.Theme, kind mdLiveAlert) s.Color {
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
