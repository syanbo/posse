package app

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// mdLiveCheckboxHit 记录上一帧前景层实际绘制的复选框点击区（内容坐标），避免本帧光标落入标记内后布局重排丢失命中区。
type mdLiveCheckboxHit struct {
	line int
	rect ui.Rect
}

// mdLiveWideTableHit 记录上一帧绘制的宽表格内容区、底部滚动条热区与索引，供水平滚轮/触控板滑动横向滚动与悬停淡入。
type mdLiveWideTableHit struct {
	tableIdx int
	rect     ui.Rect
	barRect  ui.Rect
	maxX     float32
}

// mdLiveView 保存单个文件标签页的 Markdown 实时编辑视图状态。
type mdLiveView struct {
	lines         ui.TextLines
	ref           ui.Element
	ta            *ui.TextAreaElement
	boxW          float32 // 缓存最近一次有效容器宽，切回标签首帧即对齐版心与滚动位置
	checkboxes    []mdLiveCheckboxHit
	wideTables    []mdLiveWideTableHit
	hoverTableIdx int // 0 表示未悬停在任何宽表格底部滚动条区，>0 为 tableIdx+1
	// 鼠标按下期间冻结展开状态，避免 PointerDown 瞬间展开语法把文字推偏、造成误选或丢失复选框命中区。
	pressed   bool
	idleFocus bool
	idleSel   [2]int
	// 查找命中（复用 docFind）：当前文档所有命中区间 [start, end)（rune 偏移）。
	findQuery string
	findVer   uint64
	findHits  [][2]int
}

// mdLiveLine 记录源码中一行的字节与 rune 位置（不含末尾换行符）。
type mdLiveLine struct {
	byteStart, byteEnd int
	runeStart, runeEnd int
	text               string
}

type mdLiveKind uint8

const (
	liveLineNormal mdLiveKind = iota
	liveLineFrontmatter
	liveLineHeading
	liveLineFenceOpen
	liveLineFenceBody
	liveLineFenceClose
	liveLineTable
	liveLineRule
	liveLineQuote
	liveLineList
	liveLineImage
)

type mdLiveAlert uint8

const (
	alertNone mdLiveAlert = iota
	alertNote
	alertTip
	alertImportant
	alertWarning
	alertCaution
)

type mdLiveToken struct {
	start, end int // 相对行首的 rune 偏移
	kind       editor.TokenKind
}

type mdLiveFence struct {
	startLine, endLine int
	lang               string
	code               string
	isMermaid          bool
	tokens             [][]mdLiveToken // 对应 startLine+1 .. endLine-1 每行的词法高亮
}

type mdLiveTable struct {
	startLine, endLine int
	block              mdBlock // 复用现有 Markdown 表格解析与列宽计算
	cached             *mdLiveTableLayout
	cacheW             float32
	cacheSize          float32
	cacheDark          bool
	cacheGen           uint64
	scrollX            float32             // 宽表格横向滚动偏移
	barFade            ui.OverlayScrollbar // 宽表格底部横向滚动条淡入淡出控制器（由引擎 VSync 托管）
}

type mdLiveImage struct {
	line int
	img  mdImg
}

type mdLiveInlineKind uint8

const (
	inlineCode mdLiveInlineKind = iota
	inlineBoldItalic
	inlineBold
	inlineItalic
	inlineStrike
	inlineLink
	inlineWiki
	inlineAutoLink
)

// mdLiveInline 描述一段可按光标位置单独展开/折叠标记的行内语法。
type mdLiveInline struct {
	kind       mdLiveInlineKind
	start, end int // 整段语法的全局 rune 区间 [start, end)
	openEnd    int // 开标记区间 [start, openEnd)
	closeStart int // 闭标记区间 [closeStart, end)
	url        string
	wikiTarget string
}

// mdLiveLineInfo 保存每一行的块级解析元数据。
type mdLiveLineInfo struct {
	kind         mdLiveKind
	headingLevel int         // 1..6
	prefixRunes  int         // 行首语法标记长度（如 "### "、"> "、"- "）
	prefixText   string      // 行首语法标记原文（用于量宽做悬挂偏移）
	quoteDepth   int         // 引用层数
	quoteAlert   mdLiveAlert // GitHub Callout 类型
	alertHeader  bool        // 是否是 > [!NOTE] 这一行
	listDepth    int         // 列表嵌套缩进层级
	listOrdered  bool        // 是否有序列表
	listOrdText  string      // 有序列表序号文本（如 "1."）
	listIndent   int         // 行首空白 rune 数
	listMarker   int         // 列表标记结束相对行首的 rune 偏移（含后面的空格）
	taskCheck    int8        // 0 非任务，1 未勾选，2 已勾选
	taskRune     int         // '[' 后面那一格（空格或 x/X）的全局 rune 偏移
	fenceIdx     int         // 所属围栏代码块在 fences 中的下标，-1 表示不在围栏中
	tableIdx     int         // 所属表格在 tables 中的下标，-1 表示不在表格中
	imageIdx     int         // 所属独立图片在 images 中的下标，-1 表示非独立图片行
	blank        bool
}

// mdLiveDoc 是 Markdown 实时编辑器的增量解析结果，按文档版本缓存。
type mdLiveDoc struct {
	lines     []mdLiveLine
	info      []mdLiveLineInfo
	fmEndLine int // -1 表示没有 YAML frontmatter
	fmFields  []mdField
	fences    []mdLiveFence
	tables    []mdLiveTable
	images    []mdLiveImage
	inlines   [][]mdLiveInline // 每行的行内语法列表
}

// syncLiveFromEditor 把共享的 editor.Buffer 同步到实时编辑缓冲区 liveBuf。
func (d *fileDoc) syncLiveFromEditor() {
	if d.ed.Buffer == nil {
		return
	}
	edVer := d.ed.Buffer.Version()
	if d.liveBuf == nil {
		d.liveBuf = ui.NewTextBuffer(d.ed.Buffer.String())
		d.liveSyncEdVer = edVer
		d.liveSyncBufVer = d.liveBuf.Version()
		return
	}
	if edVer != d.liveSyncEdVer {
		d.liveBuf.Set(d.ed.Buffer.String())
		d.liveSyncEdVer = edVer
		d.liveSyncBufVer = d.liveBuf.Version()
	}
}

func (doc *mdLiveDoc) detachTableBars() {
	if doc == nil {
		return
	}
	for i := range doc.tables {
		doc.tables[i].barFade.Detach()
	}
}

// resetLiveFromEditor 在磁盘加载/重载重置 editor.Buffer 后强制对齐 liveBuf，
// 防止旧的未同步 liveBuf 版本反向覆盖磁盘新内容。
func (d *fileDoc) resetLiveFromEditor() {
	d.liveDoc.detachTableBars()
	if d.ed.Buffer == nil {
		d.liveBuf, d.liveDoc = nil, nil
		return
	}
	if d.liveBuf != nil {
		d.liveBuf.Set(d.ed.Buffer.String())
		d.liveSyncBufVer = d.liveBuf.Version()
	}
	d.liveSyncEdVer = d.ed.Buffer.Version()
	d.liveDoc = nil
}

// syncEditorFromLive 把 liveBuf 的改动用最小前后缀差异写回 editor.Buffer，
// 保留条件保存基线、未保存红点以及分栏多视图共享状态。
func (d *fileDoc) syncEditorFromLive() bool {
	if d.ed.Buffer == nil || d.liveBuf == nil {
		return false
	}
	bufVer := d.liveBuf.Version()
	if bufVer == d.liveSyncBufVer {
		return false
	}
	newText := d.liveBuf.String()
	oldText := d.ed.Buffer.String()
	if newText != oldText {
		start, oldEnd, insert := minimalTextDiff(oldText, newText)
		d.ed.Buffer.Edit(editor.Edit{Start: start, End: oldEnd, Text: insert})
		d.modStale = true
		d.transient = false
	}
	d.liveSyncEdVer = d.ed.Buffer.Version()
	d.liveSyncBufVer = bufVer
	return true
}

// minimalTextDiff 计算 oldText 到 newText 的最小字节替换范围（对齐 UTF-8 边界）。
func minimalTextDiff(oldText, newText string) (start, oldEnd int, insert string) {
	n := min(len(oldText), len(newText))
	prefix := 0
	for prefix < n && oldText[prefix] == newText[prefix] {
		prefix++
	}
	// 退回合法 UTF-8 字符起点，避免从多字节汉字中间切开
	for prefix > 0 && ((prefix < len(oldText) && !utf8.RuneStart(oldText[prefix])) ||
		(prefix < len(newText) && !utf8.RuneStart(newText[prefix]))) {
		prefix--
	}
	oldRem, newRem := len(oldText)-prefix, len(newText)-prefix
	m := min(oldRem, newRem)
	suffix := 0
	for suffix < m && oldText[len(oldText)-1-suffix] == newText[len(newText)-1-suffix] {
		suffix++
	}
	for suffix > 0 && (!utf8.RuneStart(oldText[len(oldText)-suffix]) || !utf8.RuneStart(newText[len(newText)-suffix])) {
		suffix--
	}
	return prefix, len(oldText) - suffix, newText[prefix : len(newText)-suffix]
}

func (d *fileDoc) ensureLiveDoc() *mdLiveDoc {
	if d.liveBuf == nil {
		d.syncLiveFromEditor()
	}
	if d.liveBuf == nil {
		return nil
	}
	ver := d.liveBuf.Version()
	if d.liveDoc != nil && d.liveDocVer == ver {
		return d.liveDoc
	}
	d.liveDoc.detachTableBars()
	d.liveDoc = parseMDLiveDoc(d.liveBuf.String())
	d.liveDocVer = ver
	return d.liveDoc
}

func (doc *mdLiveDoc) lineAtRune(r int) int {
	if len(doc.lines) == 0 {
		return 0
	}
	if r <= 0 {
		return 0
	}
	i, ok := slices.BinarySearchFunc(doc.lines, r, func(l mdLiveLine, target int) int {
		if l.runeEnd < target {
			return -1
		}
		if l.runeStart > target {
			return 1
		}
		return 0
	})
	if ok {
		return i
	}
	return min(max(i, 0), len(doc.lines)-1)
}

var (
	reLiveOrdered    = regexp.MustCompile(`^([ \t]*)(\d{1,9}[.)])([ \t]+)(.*)$`)
	reLiveUnordered  = regexp.MustCompile(`^([ \t]*)([-*+])([ \t]+)(.*)$`)
	reLiveTask       = regexp.MustCompile(`^\[([ xX])\]([ \t]+|$)`)
	reLiveTableSep   = regexp.MustCompile(`^[ \t]*\|[ \t]*:?-{1,}:?[ \t]*(?:\|[ \t]*:?-{1,}:?[ \t]*)*\|?[ \t]*$|^[ \t]*:?-{1,}:?[ \t]*(?:\|[ \t]*:?-{1,}:?[ \t]*)+\|?[ \t]*$`)
	reLiveAlert      = regexp.MustCompile(`^\[!(NOTE|TIP|IMPORTANT|WARNING|CAUTION)\][ \t]*$`)
	reLiveStandalone = regexp.MustCompile(`^[ \t]*!\[([^\]]*)\]\(([^)\s]+)(?:[ \t]+["'][^"']*["'])?\)[ \t]*$`)
	reLiveHTMLImg    = regexp.MustCompile(`(?i)^[ \t]*<img\b[^>]*\bsrc=["']([^"']+)["'][^>]*>[ \t]*$`)
	reLiveHTMLAlt    = regexp.MustCompile(`(?i)\balt=["']([^"']*)["']`)
	reLiveAutoURL    = regexp.MustCompile(`https?://[^\s<>()]+`)
)

func isHorizontalRule(line string) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) {
		return false
	}
	ch := line[i]
	if ch != '-' && ch != '*' && ch != '_' {
		return false
	}
	count := 0
	for ; i < len(line); i++ {
		switch line[i] {
		case ch:
			count++
		case ' ', '\t':
		default:
			return false
		}
	}
	return count >= 3
}

// parseMDLiveDoc 将 Markdown 源码解析为实时编辑所需的行、块与行内语法元数据。
func parseMDLiveDoc(src string) *mdLiveDoc {
	lines := splitLiveLines(src)
	n := len(lines)
	doc := &mdLiveDoc{
		lines:     lines,
		info:      make([]mdLiveLineInfo, n),
		fmEndLine: -1,
		inlines:   make([][]mdLiveInline, n),
	}
	for i := range doc.info {
		doc.info[i].fenceIdx = -1
		doc.info[i].tableIdx = -1
		doc.info[i].imageIdx = -1
		doc.info[i].blank = strings.TrimSpace(lines[i].text) == ""
	}

	// 1. YAML Frontmatter（复用现有 frontMatter 规则；兼容无末尾换行的闭合 --- 行）
	startLine := 0
	if fields, rest := frontMatter(src); len(fields) > 0 {
		consumed := len(src) - len(rest)
		fmEnd := 0
		for i, l := range lines {
			if l.byteStart < consumed {
				fmEnd = i
			} else {
				break
			}
		}
		if fmEnd >= 1 {
			doc.fmEndLine = fmEnd
			doc.fmFields = fields
			for i := 0; i <= fmEnd; i++ {
				doc.info[i].kind = liveLineFrontmatter
			}
			startLine = fmEnd + 1
		}
	}

	// 2. 扫描围栏代码块（优先于其他块级语法，围栏内不解析 Markdown）
	for i := startLine; i < n; {
		ch, count, lang, ok := parseFenceOpen(lines[i].text)
		if !ok {
			i++
			continue
		}
		end := n - 1
		hasClose := false
		for j := i + 1; j < n; j++ {
			if isFenceClose(lines[j].text, ch, count) {
				end = j
				hasClose = true
				break
			}
		}
		var codeLines []string
		bodyEnd := end
		if hasClose {
			bodyEnd = end - 1
		}
		for j := i + 1; j <= bodyEnd; j++ {
			codeLines = append(codeLines, lines[j].text)
		}
		code := strings.Join(codeLines, "\n")
		fence := mdLiveFence{
			startLine: i,
			endLine:   end,
			lang:      lang,
			code:      code,
			isMermaid: strings.EqualFold(lang, "mermaid"),
		}
		if !fence.isMermaid && lang != "" {
			if language := codeLanguage(lang); language != nil && language.Tokenizer != nil {
				fence.tokens = tokenizeFence(language.Tokenizer, codeLines)
			}
		}
		fidx := len(doc.fences)
		doc.fences = append(doc.fences, fence)
		doc.info[i].kind = liveLineFenceOpen
		doc.info[i].fenceIdx = fidx
		for j := i + 1; j <= bodyEnd; j++ {
			doc.info[j].kind = liveLineFenceBody
			doc.info[j].fenceIdx = fidx
		}
		if hasClose {
			doc.info[end].kind = liveLineFenceClose
			doc.info[end].fenceIdx = fidx
		}
		i = end + 1
	}

	// 3. 扫描 GFM 表格（表头行 + 分隔行 + 数据行）
	for i := startLine; i+1 < n; {
		if doc.info[i].kind != liveLineNormal || doc.info[i+1].kind != liveLineNormal {
			i++
			continue
		}
		if !strings.Contains(lines[i].text, "|") || !reLiveTableSep.MatchString(lines[i+1].text) {
			i++
			continue
		}
		end := i + 1
		for end+1 < n && doc.info[end+1].kind == liveLineNormal && !doc.info[end+1].blank && strings.Contains(lines[end+1].text, "|") {
			nextText := lines[end+1].text
			if _, _, isHeading := parseATXHeading(nextText); isHeading || isHorizontalRule(nextText) {
				break
			}
			end++
		}
		raw := src[lines[i].byteStart:lines[end].byteEnd]
		blocks := parseMarkdown(raw)
		if len(blocks) == 1 && blocks[0].kind == mdTable {
			tidx := len(doc.tables)
			doc.tables = append(doc.tables, mdLiveTable{
				startLine: i,
				endLine:   end,
				block:     blocks[0],
			})
			for j := i; j <= end; j++ {
				doc.info[j].kind = liveLineTable
				doc.info[j].tableIdx = tidx
			}
			i = end + 1
			continue
		}
		i++
	}

	// 4. 逐行识别标题、分割线、引用/Callout、列表/任务、独立图片行与行内语法
	activeAlert := alertNone
	for i := startLine; i < n; i++ {
		if doc.info[i].kind != liveLineNormal {
			activeAlert = alertNone
			continue
		}
		text := lines[i].text
		if doc.info[i].blank {
			activeAlert = alertNone
			continue
		}

		// 水平分割线
		if isHorizontalRule(text) {
			doc.info[i].kind = liveLineRule
			activeAlert = alertNone
			continue
		}

		// ATX 标题
		if level, prefixBytes, ok := parseATXHeading(text); ok {
			activeAlert = alertNone
			prefix := text[:prefixBytes]
			doc.info[i].kind = liveLineHeading
			doc.info[i].headingLevel = level
			doc.info[i].prefixText = prefix
			doc.info[i].prefixRunes = utf8.RuneCountInString(prefix)
			doc.inlines[i] = scanLiveInlines(text, prefixBytes, lines[i].runeStart)
			continue
		}

		// 引用与 Callout
		if depth, prefixBytes, ok := parseQuotePrefix(text); ok {
			doc.info[i].kind = liveLineQuote
			doc.info[i].quoteDepth = depth
			doc.info[i].prefixText = text[:prefixBytes]
			doc.info[i].prefixRunes = utf8.RuneCountInString(text[:prefixBytes])
			rest := strings.TrimSpace(text[prefixBytes:])
			if depth == 1 && (i == 0 || doc.info[i-1].kind != liveLineQuote) {
				if m := reLiveAlert.FindStringSubmatch(rest); m != nil {
					activeAlert = parseAlertKind(m[1])
					doc.info[i].quoteAlert = activeAlert
					doc.info[i].alertHeader = true
					continue
				}
				activeAlert = alertNone
			}
			doc.info[i].quoteAlert = activeAlert
			doc.inlines[i] = scanLiveInlines(text, prefixBytes, lines[i].runeStart)
			continue
		}
		activeAlert = alertNone

		// 独立图片行
		if img, ok := parseStandaloneImage(text); ok {
			idx := len(doc.images)
			doc.images = append(doc.images, mdLiveImage{line: i, img: img})
			doc.info[i].kind = liveLineImage
			doc.info[i].imageIdx = idx
			continue
		}

		// 列表与任务列表
		if info, contentByte, ok := parseListLine(text, lines[i].runeStart); ok {
			doc.info[i].kind = liveLineList
			doc.info[i].listDepth = info.listDepth
			doc.info[i].listOrdered = info.listOrdered
			doc.info[i].listOrdText = info.listOrdText
			doc.info[i].listIndent = info.listIndent
			doc.info[i].listMarker = info.listMarker
			doc.info[i].prefixRunes = info.prefixRunes
			doc.info[i].prefixText = info.prefixText
			doc.info[i].taskCheck = info.taskCheck
			doc.info[i].taskRune = info.taskRune
			doc.inlines[i] = scanLiveInlines(text, contentByte, lines[i].runeStart)
			continue
		}

		// 普通段落行内语法
		doc.inlines[i] = scanLiveInlines(text, 0, lines[i].runeStart)
	}

	return doc
}

func splitLiveLines(src string) []mdLiveLine {
	var out []mdLiveLine
	bPos, rPos := 0, 0
	for {
		idx := strings.IndexByte(src[bPos:], '\n')
		if idx < 0 {
			seg := src[bPos:]
			rc := utf8.RuneCountInString(seg)
			out = append(out, mdLiveLine{
				byteStart: bPos,
				byteEnd:   len(src),
				runeStart: rPos,
				runeEnd:   rPos + rc,
				text:      seg,
			})
			break
		}
		seg := src[bPos : bPos+idx]
		rc := utf8.RuneCountInString(seg)
		out = append(out, mdLiveLine{
			byteStart: bPos,
			byteEnd:   bPos + idx,
			runeStart: rPos,
			runeEnd:   rPos + rc,
			text:      seg,
		})
		bPos += idx + 1
		rPos += rc + 1
	}
	return out
}

func parseFenceOpen(line string) (ch byte, count int, lang string, ok bool) {
	s := line
	spaces := 0
	for spaces < len(s) && spaces < 3 && s[spaces] == ' ' {
		spaces++
	}
	s = s[spaces:]
	if len(s) < 3 || (s[0] != '`' && s[0] != '~') {
		return 0, 0, "", false
	}
	ch = s[0]
	for count < len(s) && s[count] == ch {
		count++
	}
	if count < 3 {
		return 0, 0, "", false
	}
	info := strings.TrimSpace(s[count:])
	if ch == '`' && strings.ContainsRune(info, '`') {
		return 0, 0, "", false
	}
	if sp := strings.IndexAny(info, " \t"); sp >= 0 {
		info = info[:sp]
	}
	return ch, count, info, true
}

func isFenceClose(line string, ch byte, minCount int) bool {
	s := line
	spaces := 0
	for spaces < len(s) && spaces < 3 && s[spaces] == ' ' {
		spaces++
	}
	s = s[spaces:]
	n := 0
	for n < len(s) && s[n] == ch {
		n++
	}
	return n >= minCount && strings.TrimSpace(s[n:]) == ""
}

func tokenizeFence(tok editor.Tokenizer, lines []string) [][]mdLiveToken {
	out := make([][]mdLiveToken, len(lines))
	var state uint64
	var scratch []editor.Token
	for i, line := range lines {
		scratch, state = tok.Tokenize(line, state, scratch[:0])
		if len(scratch) == 0 {
			continue
		}
		row := make([]mdLiveToken, 0, len(scratch))
		prevByte, prevRune := 0, 0
		for _, t := range scratch {
			endByte := min(max(t.End, prevByte), len(line))
			endRune := prevRune + utf8.RuneCountInString(line[prevByte:endByte])
			if t.Kind != editor.TokenText && endRune > prevRune {
				row = append(row, mdLiveToken{start: prevRune, end: endRune, kind: t.Kind})
			}
			prevByte, prevRune = endByte, endRune
		}
		out[i] = row
	}
	return out
}

func parseATXHeading(line string) (level, prefixBytes int, ok bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	start := i
	for i < len(line) && line[i] == '#' {
		i++
	}
	level = i - start
	if level < 1 || level > 6 {
		return 0, 0, false
	}
	if i == len(line) {
		return level, i, true
	}
	if line[i] != ' ' && line[i] != '\t' {
		return 0, 0, false
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return level, i, true
}

func parseQuotePrefix(line string) (depth, prefixBytes int, ok bool) {
	i := 0
	for {
		sp := 0
		for i+sp < len(line) && sp < 3 && line[i+sp] == ' ' {
			sp++
		}
		if i+sp >= len(line) || line[i+sp] != '>' {
			break
		}
		depth++
		i += sp + 1
		if i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
	}
	if depth == 0 {
		return 0, 0, false
	}
	return depth, i, true
}

func parseAlertKind(name string) mdLiveAlert {
	switch name {
	case "NOTE":
		return alertNote
	case "TIP":
		return alertTip
	case "IMPORTANT":
		return alertImportant
	case "WARNING":
		return alertWarning
	case "CAUTION":
		return alertCaution
	}
	return alertNone
}

func parseStandaloneImage(line string) (mdImg, bool) {
	if m := reLiveStandalone.FindStringSubmatch(line); m != nil {
		return mdImg{alt: m[1], src: m[2]}, true
	}
	if m := reLiveHTMLImg.FindStringSubmatch(line); m != nil {
		alt := ""
		if am := reLiveHTMLAlt.FindStringSubmatch(line); am != nil {
			alt = am[1]
		}
		return mdImg{alt: alt, src: m[1]}, true
	}
	return mdImg{}, false
}

func parseListLine(line string, lineRuneStart int) (info mdLiveLineInfo, contentByte int, ok bool) {
	var indentStr, markerStr, spaceStr, rest string
	if m := reLiveUnordered.FindStringSubmatch(line); m != nil {
		indentStr, markerStr, spaceStr, rest = m[1], m[2], m[3], m[4]
		info.listOrdered = false
	} else if m := reLiveOrdered.FindStringSubmatch(line); m != nil {
		indentStr, markerStr, spaceStr, rest = m[1], m[2], m[3], m[4]
		info.listOrdered = true
		info.listOrdText = markerStr
	} else {
		return mdLiveLineInfo{}, 0, false
	}
	cols := 0
	for _, r := range indentStr {
		if r == '\t' {
			cols += 2
		} else {
			cols++
		}
	}
	info.listDepth = cols / 2
	info.listIndent = utf8.RuneCountInString(indentStr)
	prefixBytes := len(indentStr) + len(markerStr) + len(spaceStr)
	info.prefixText = line[:prefixBytes]
	info.prefixRunes = utf8.RuneCountInString(info.prefixText)
	info.listMarker = info.prefixRunes
	contentByte = prefixBytes

	if !info.listOrdered {
		if tm := reLiveTask.FindStringSubmatch(rest); tm != nil {
			if tm[1] == " " {
				info.taskCheck = 1
			} else {
				info.taskCheck = 2
			}
			// '[' 在 prefixRunes，空格或 x 在 prefixRunes+1
			info.taskRune = lineRuneStart + info.prefixRunes + 1
			taskBytes := len(tm[0])
			contentByte = prefixBytes + taskBytes
			info.prefixText = line[:contentByte]
			info.prefixRunes = utf8.RuneCountInString(info.prefixText)
			info.listMarker = info.prefixRunes
		}
	}
	return info, contentByte, true
}

func skipEscaped(s string, i int) int {
	if i+1 >= len(s) {
		return len(s)
	}
	_, sz := utf8.DecodeRuneInString(s[i+1:])
	return i + 1 + max(sz, 1)
}

// scanLiveInlines 在单行文本从 fromByte 起扫描行内 Markdown 语法，返回按全局 rune 偏移定位的区间。
func scanLiveInlines(line string, fromByte, lineRuneStart int) []mdLiveInline {
	var out []mdLiveInline
	rAt := func(byteIdx int) int {
		return lineRuneStart + utf8.RuneCountInString(line[:byteIdx])
	}
	i := fromByte
	n := len(line)
	for i < n {
		// 反斜杠转义跳过（按 rune 宽度步进，支持多字节字符）
		if line[i] == '\\' && i+1 < n {
			i = skipEscaped(line, i)
			continue
		}
		// 1. 行内代码 `code` 或 ``code``
		if line[i] == '`' {
			ticks := 0
			for i+ticks < n && line[i+ticks] == '`' {
				ticks++
			}
			delim := line[i : i+ticks]
			if rel := strings.Index(line[i+ticks:], delim); rel >= 0 {
				closePos := i + ticks + rel
				// 确保闭界不是更长的一串反引号
				if closePos+ticks == n || line[closePos+ticks] != '`' {
					out = append(out, mdLiveInline{
						kind:       inlineCode,
						start:      rAt(i),
						openEnd:    rAt(i + ticks),
						closeStart: rAt(closePos),
						end:        rAt(closePos + ticks),
					})
					i = closePos + ticks
					continue
				}
			}
			i += ticks
			continue
		}

		// 2. Wiki 链接 [[target]] 或 [[target|label]]
		if i+3 < n && line[i] == '[' && line[i+1] == '[' {
			if rel := strings.Index(line[i+2:], "]]"); rel > 0 {
				inner := line[i+2 : i+2+rel]
				if !strings.ContainsAny(inner, "\n[]") {
					target, openEndByte := inner, i+2
					if bar := strings.IndexByte(inner, '|'); bar >= 0 {
						target = inner[:bar]
						openEndByte = i + 2 + bar + 1
					}
					closePos := i + 2 + rel
					out = append(out, mdLiveInline{
						kind:       inlineWiki,
						start:      rAt(i),
						openEnd:    rAt(openEndByte),
						closeStart: rAt(closePos),
						end:        rAt(closePos + 2),
						wikiTarget: strings.TrimSpace(target),
					})
					i = closePos + 2
					continue
				}
			}
		}

		// 3. Markdown 链接 [text](url)（不含图片 ![]()）
		if line[i] == '[' && (i == fromByte || line[i-1] != '!') {
			if closeBracket, urlStart, urlEnd, closeParen, ok := matchMDLink(line, i); ok {
				out = append(out, mdLiveInline{
					kind:       inlineLink,
					start:      rAt(i),
					openEnd:    rAt(i + 1),
					closeStart: rAt(closeBracket),
					end:        rAt(closeParen + 1),
					url:        strings.TrimSpace(line[urlStart:urlEnd]),
				})
				// 链接文字内部也允许嵌套加粗/斜体/代码
				out = append(out, scanLiveInlines(line[:closeBracket], i+1, lineRuneStart)...)
				i = closeParen + 1
				continue
			}
		}

		// 4. 删除线 ~~text~~
		if i+3 < n && line[i] == '~' && line[i+1] == '~' {
			if closePos := findClosingDelim(line, i+2, "~~", false); closePos > i+2 {
				out = append(out, mdLiveInline{
					kind:       inlineStrike,
					start:      rAt(i),
					openEnd:    rAt(i + 2),
					closeStart: rAt(closePos),
					end:        rAt(closePos + 2),
				})
				out = append(out, scanLiveInlines(line[:closePos], i+2, lineRuneStart)...)
				i = closePos + 2
				continue
			}
		}

		// 5. 粗斜体 ***text***
		if i+5 < n && line[i] == '*' && line[i+1] == '*' && line[i+2] == '*' {
			if closePos := findClosingDelim(line, i+3, "***", false); closePos > i+3 {
				out = append(out, mdLiveInline{
					kind:       inlineBoldItalic,
					start:      rAt(i),
					openEnd:    rAt(i + 3),
					closeStart: rAt(closePos),
					end:        rAt(closePos + 3),
				})
				out = append(out, scanLiveInlines(line[:closePos], i+3, lineRuneStart)...)
				i = closePos + 3
				continue
			}
		}

		// 6. 粗体 **text** 或 __text__
		if i+3 < n && ((line[i] == '*' && line[i+1] == '*') || (line[i] == '_' && line[i+1] == '_' && isWordBoundaryBefore(line, i))) {
			delim := line[i : i+2]
			needWord := line[i] == '_'
			if closePos := findClosingDelim(line, i+2, delim, needWord); closePos > i+2 {
				out = append(out, mdLiveInline{
					kind:       inlineBold,
					start:      rAt(i),
					openEnd:    rAt(i + 2),
					closeStart: rAt(closePos),
					end:        rAt(closePos + 2),
				})
				out = append(out, scanLiveInlines(line[:closePos], i+2, lineRuneStart)...)
				i = closePos + 2
				continue
			}
		}

		// 7. 斜体 *text* 或 _text_
		if i+2 < n && (line[i] == '*' || (line[i] == '_' && isWordBoundaryBefore(line, i))) && line[i+1] != line[i] && line[i+1] != ' ' {
			delim := line[i : i+1]
			needWord := line[i] == '_'
			if closePos := findClosingDelim(line, i+1, delim, needWord); closePos > i+1 && line[closePos-1] != ' ' {
				out = append(out, mdLiveInline{
					kind:       inlineItalic,
					start:      rAt(i),
					openEnd:    rAt(i + 1),
					closeStart: rAt(closePos),
					end:        rAt(closePos + 1),
				})
				out = append(out, scanLiveInlines(line[:closePos], i+1, lineRuneStart)...)
				i = closePos + 1
				continue
			}
		}

		// 8. 尖括号自动链接 <https://...>
		if line[i] == '<' {
			if rel := strings.IndexByte(line[i+1:], '>'); rel > 0 {
				cand := line[i+1 : i+1+rel]
				if webURL(cand) && !strings.ContainsAny(cand, " \t") {
					out = append(out, mdLiveInline{
						kind:       inlineAutoLink,
						start:      rAt(i),
						openEnd:    rAt(i + 1),
						closeStart: rAt(i + 1 + rel),
						end:        rAt(i + 2 + rel),
						url:        cand,
					})
					i = i + 2 + rel
					continue
				}
			}
		}

		// 9. 裸 URL https://...
		if (line[i] == 'h') && (strings.HasPrefix(line[i:], "https://") || strings.HasPrefix(line[i:], "http://")) {
			if loc := reLiveAutoURL.FindStringIndex(line[i:]); loc != nil && loc[0] == 0 {
				urlStr := strings.TrimRight(line[i:i+loc[1]], ".,;:!?)")
				if len(urlStr) > len("https://") {
					endB := i + len(urlStr)
					out = append(out, mdLiveInline{
						kind:       inlineAutoLink,
						start:      rAt(i),
						openEnd:    rAt(i),
						closeStart: rAt(endB),
						end:        rAt(endB),
						url:        urlStr,
					})
					i = endB
					continue
				}
			}
		}

		_, size := utf8.DecodeRuneInString(line[i:])
		i += max(size, 1)
	}
	return out
}

func isWordBoundaryBefore(s string, i int) bool {
	if i <= 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func isWordBoundaryAfter(s string, i int) bool {
	if i >= len(s) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func findClosingDelim(s string, from int, delim string, wordBoundary bool) int {
	dl := len(delim)
	for i := from; i+dl <= len(s); {
		if s[i] == '\\' {
			i = skipEscaped(s, i)
			continue
		}
		if s[i] == '`' {
			// 跳过行内代码内部的标记
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			if rel := strings.Index(s[i+ticks:], s[i:i+ticks]); rel >= 0 {
				i += ticks + rel + ticks
				continue
			}
		}
		if s[i:i+dl] == delim {
			// 单星号不能匹配双星号
			if dl == 1 && (i+1 < len(s) && s[i+1] == delim[0] || i > from && s[i-1] == delim[0]) {
				i++
				continue
			}
			if wordBoundary && !isWordBoundaryAfter(s, i+dl) {
				i++
				continue
			}
			return i
		}
		_, sz := utf8.DecodeRuneInString(s[i:])
		i += max(sz, 1)
	}
	return -1
}

func matchMDLink(s string, openBracket int) (closeBracket, urlStart, urlEnd, closeParen int, ok bool) {
	depth := 1
	i := openBracket + 1
	for i < len(s) && depth > 0 {
		switch s[i] {
		case '\\':
			i = skipEscaped(s, i)
			continue
		case '[':
			depth++
			i++
		case ']':
			depth--
			if depth == 0 {
				closeBracket = i
			}
			i++
		default:
			_, sz := utf8.DecodeRuneInString(s[i:])
			i += max(sz, 1)
		}
	}
	if depth != 0 || closeBracket+1 >= len(s) || s[closeBracket+1] != '(' {
		return 0, 0, 0, 0, false
	}
	pDepth := 1
	j := closeBracket + 2
	urlStart = j
	for j < len(s) && pDepth > 0 {
		switch s[j] {
		case '\\':
			j = skipEscaped(s, j)
			continue
		case '(':
			pDepth++
			j++
		case ')':
			pDepth--
			if pDepth == 0 {
				closeParen = j
			}
			j++
		default:
			_, sz := utf8.DecodeRuneInString(s[j:])
			j += max(sz, 1)
		}
	}
	if pDepth != 0 {
		return 0, 0, 0, 0, false
	}
	for urlStart < closeParen && (s[urlStart] == ' ' || s[urlStart] == '\t') {
		urlStart++
	}
	rawDest := strings.TrimSpace(s[urlStart:closeParen])
	if sp := strings.IndexAny(rawDest, " \t"); sp >= 0 {
		rawDest = rawDest[:sp]
	}
	urlEnd = urlStart + len(rawDest)
	if rawDest == "" {
		return 0, 0, 0, 0, false
	}
	return closeBracket, urlStart, urlEnd, closeParen, true
}

// lineBoundsAtRune 返回实时文本 src 中包含第 caret 个 rune 的单行内容与起止 rune 偏移。
func lineBoundsAtRune(src string, caret int) (lineText string, lineRuneStart, lineRuneEnd int) {
	runes := []rune(src)
	n := len(runes)
	caret = min(max(caret, 0), n)
	start := caret
	for start > 0 && runes[start-1] != '\n' {
		start--
	}
	end := caret
	for end < n && runes[end] != '\n' {
		end++
	}
	return string(runes[start:end]), start, end
}

// mdLiveContinueListAtText 基于最新实时文本判断 Enter 续行或退出空列表项，避免 OnTextKey 读到过期解析快照。
func mdLiveContinueListAtText(src string, caret int) (from, to int, insert string, handled bool) {
	lineText, lineStart, lineEnd := lineBoundsAtRune(src, caret)
	info, _, ok := parseListLine(lineText, lineStart)
	if !ok || caret < lineStart+info.prefixRunes {
		return 0, 0, "", false
	}
	lineRunes := []rune(lineText)
	content := strings.TrimSpace(string(lineRunes[min(info.prefixRunes, len(lineRunes)):]))
	if content == "" {
		return lineStart, lineEnd, "", true
	}
	indent := string(lineRunes[:info.listIndent])
	if info.taskCheck != 0 {
		return caret, caret, "\n" + indent + "- [ ] ", true
	}
	if info.listOrdered {
		rest := strings.TrimLeft(lineText, " \t")
		numEnd := 0
		for numEnd < len(rest) && rest[numEnd] >= '0' && rest[numEnd] <= '9' {
			numEnd++
		}
		sep := "."
		if numEnd < len(rest) {
			sep = rest[numEnd : numEnd+1]
		}
		n, _ := strconv.Atoi(rest[:numEnd])
		return caret, caret, "\n" + indent + strconv.Itoa(n+1) + sep + " ", true
	}
	marker := "-"
	if rest := strings.TrimLeft(lineText, " \t"); len(rest) > 0 {
		marker = rest[:1]
	}
	return caret, caret, "\n" + indent + marker + " ", true
}

// mdLiveIndentListAtText 基于最新实时文本处理列表行的 Tab / Shift+Tab 缩进。
func mdLiveIndentListAtText(src string, caret int, outdent bool) (from, to int, insert string, newCaret int, handled bool) {
	lineText, lineStart, _ := lineBoundsAtRune(src, caret)
	if _, _, ok := parseListLine(lineText, lineStart); !ok {
		return 0, 0, "", 0, false
	}
	if !outdent {
		return lineStart, lineStart, "  ", caret + 2, true
	}
	drop := 0
	if strings.HasPrefix(lineText, "  ") {
		drop = 2
	} else if strings.HasPrefix(lineText, "\t") || strings.HasPrefix(lineText, " ") {
		drop = 1
	}
	if drop == 0 {
		return 0, 0, "", 0, false
	}
	return lineStart, lineStart + drop, "", max(lineStart, caret-drop), true
}

// mdLiveHeadingSlug 生成类似 GitHub 风格的标题锚点 slug，用于 #anchor 页内跳转。
func mdLiveHeadingSlug(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			b.WriteRune(r)
		case unicode.IsSpace(r):
			b.WriteByte('-')
		}
	}
	return b.String()
}

// mdLiveHeadingAnchor 在当前实时文档中查找与 #anchor 匹配的标题，返回标题正文起点的 rune 偏移。
func mdLiveHeadingAnchor(doc *mdLiveDoc, anchor string) (int, bool) {
	if doc == nil {
		return 0, false
	}
	want := strings.TrimPrefix(strings.TrimSpace(anchor), "#")
	if want == "" {
		return 0, false
	}
	wantLower := strings.ToLower(want)
	wantSlug := mdLiveHeadingSlug(want)
	for li, info := range doc.info {
		if info.kind != liveLineHeading {
			continue
		}
		l := doc.lines[li]
		runes := []rune(l.text)
		body := strings.TrimSpace(string(runes[min(info.prefixRunes, len(runes)):]))
		if strings.ToLower(body) == wantLower || (wantSlug != "" && mdLiveHeadingSlug(body) == wantSlug) {
			return min(l.runeStart+info.prefixRunes, l.runeEnd), true
		}
	}
	return 0, false
}
