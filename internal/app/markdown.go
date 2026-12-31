package app

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"

	"posse/internal/errtext"
	"posse/internal/mermaid/diagram"
	"posse/locales"
)

// 只用 goldmark 的解析器得到语法树，再转成下面这套简单结构缓存起来，每帧按它搭界面。
var mdParser = goldmark.New(goldmark.WithExtensions(extension.GFM)).Parser()

type mdKind uint8

const (
	mdPara mdKind = iota
	mdHeading
	mdCode
	mdQuote
	mdList
	mdRule
	mdTable
	mdMeta
	mdCells
	mdDetails
)

type mdStyle uint8

const (
	mdBold mdStyle = 1 << iota
	mdItalic
	mdStrike
	mdMono
	mdKbd   // <kbd>：同行内代码
	mdSmall // <small>：90%
	mdSup   // <sup>、<sub>：75%，画不了上下标，只缩小
)

type mdInline struct {
	text            string
	style           mdStyle
	url             string
	img             *mdImg // 图片（文件预览）：text 为空，url 是包着它的链接
	leadUnderscore  bool   // 该段紧跟下划线强调起始符（_..._），用于防误拆 _k_xxxxxxxx
	trailUnderscore bool   // 该段紧贴下划线强调结束符（_..._），用于防误拆 k_xxxxxxxx_
}

type mdCodeToken struct {
	start, end int // 相对 mdBlock.code 的字节范围
	kind       editor.TokenKind
}

type mdBlock struct {
	kind           mdKind
	level          int        // 标题级别
	inlines        []mdInline // 段落和标题
	code           string     // 代码块
	lang           string     // 代码块的语言（围栏后面写的）
	codeTokens     []mdCodeToken
	blocks         []mdBlock // 引用的内容
	alert          mdLiveAlert
	alertTitle     string
	alertInline    bool
	items          []mdItem // 列表项
	ordered        bool
	start          int
	minMarkerChars int            // 拆分超大有序列表时保持所有分段序号栏宽一致
	rows           [][][]mdInline // 表格，第一行是表头
	align          []mygostyle.Alignment
	size           *mdTableSize // 表格量好的列宽，块复制时共用
	meta           []mdField    // 文件开头的 YAML 头部
	// 以下只出自文件预览里的 HTML（markdown_html.go）
	textAlign mygostyle.Alignment // 段落、标题的对齐（align="center" 等）
	grid      *mdGrid             // HTML 表格：格子里是任意的块
	open      *bool               // <details> 是否展开，inlines 是 <summary>，blocks 是内容；块复制时共用
}

// mdField 是 YAML 头部的一项，depth 是缩进层数（嵌套的键）。
type mdField struct {
	depth      int
	key, value string
}

type mdItem struct {
	blocks []mdBlock
	check  int8 // 任务列表：0 不是任务项，1 未完成，2 已完成
}

// parseMarkdown 解析历史页、群聊里 agent 写的 Markdown：其中的 HTML 照原文显示，agent 在正文里提到的标签不会被吃掉。
func parseMarkdown(src string) []mdBlock { return parseMarkdownWith(src, false) }

// parseMarkdownDoc 解析文件预览的 Markdown：照 GitHub 解释其中的 HTML（README 常用它居中、排图、做表格）。
func parseMarkdownDoc(src string) []mdBlock { return parseMarkdownWith(src, true) }

func parseMarkdownWith(src string, html bool) []mdBlock {
	meta, body := frontMatter(src)
	b := []byte(body)
	out := mdConv{src: b, html: html}.blocks(mdParser.Parse(text.NewReader(b)))
	if len(meta) > 0 {
		out = append([]mdBlock{{kind: mdMeta, meta: meta}}, out...)
	}
	return out
}

// frontMatter 摘出开头 --- 围起来的 YAML 头部（agent 的记忆、技能和静态网站的文章都这样写），返回各项和剩下的正文。
// goldmark 不认它：第一个 --- 成了分割线，中间几行连同第二个 --- 成了二级标题。
// 只认简单的写法：键: 值、嵌套的键、列表项和折行的值接在上一项后面；认不出来的照原文交给 goldmark。
func frontMatter(src string) ([]mdField, string) {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(src, "\ufeff"), "---\n")
	if !ok {
		rest, ok = strings.CutPrefix(src, "---\r\n")
	}
	if !ok {
		return nil, src
	}
	var meta []mdField
	for rest != "" {
		var line string
		line, rest, _ = strings.Cut(rest, "\n")
		line = strings.TrimRight(line, "\r")
		if line == "---" || line == "..." {
			return meta, rest
		}
		item := strings.TrimLeft(line, " ")
		if item == "" || strings.HasPrefix(item, "#") {
			continue
		}
		key, value, kv := strings.Cut(item, ":")
		if kv && (value == "" || value[0] == ' ') && key != "" && !strings.ContainsAny(key, " \t\"'") {
			meta = append(meta, mdField{depth: (len(line) - len(item)) / 2, key: key, value: yamlScalar(value)})
			continue
		}
		if len(meta) == 0 {
			return nil, src
		}
		last := &meta[len(meta)-1]
		item = yamlScalar(strings.TrimPrefix(item, "- "))
		if last.value == "" {
			last.value = item
		} else {
			last.value += ", " + item
		}
	}
	return nil, src
}

// yamlScalar 去掉 YAML 值的引号；双引号里的转义照 Go 的规则解开，解不开的原样留着。
func yamlScalar(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		if s, err := strconv.Unquote(v); err == nil {
			return s
		}
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return strings.ReplaceAll(v[1:len(v)-1], "''", "'")
	}
	return v
}

// mdConv 把 goldmark 的语法树转成 mdBlock；html 为真时解释其中的 HTML（见 markdown_html.go）。
type mdConv struct {
	src    []byte
	html   bool
	images bool
}

func (m mdConv) blocks(n ast.Node) []mdBlock {
	if m.html {
		return m.htmlBlocks(n)
	}
	var out []mdBlock
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		out = append(out, m.block(c)...)
	}
	return out
}

// block 转换一个块节点，HTML 块照原文当代码块。
func (m mdConv) block(c ast.Node) []mdBlock {
	src := m.src
	var out []mdBlock
	switch c := c.(type) {
	case *ast.Paragraph, *ast.TextBlock:
		if ins := m.inlines(c); len(ins) > 0 {
			out = append(out, mdBlock{kind: mdPara, inlines: ins})
		}
	case *ast.Heading:
		out = append(out, mdBlock{kind: mdHeading, level: c.Level, inlines: m.inlines(c)})
	case *ast.FencedCodeBlock:
		out = append(out, newCodeBlock(mdLines(c.Lines(), src), string(c.Language(src))))
	case *ast.CodeBlock:
		out = append(out, mdBlock{kind: mdCode, code: mdLines(c.Lines(), src)})
	case *ast.HTMLBlock:
		// 原样显示，不当 HTML 解释
		code := mdLines(c.Lines(), src)
		if c.HasClosure() {
			code += "\n" + strings.TrimRight(string(c.ClosureLine.Value(src)), "\n")
		}
		out = append(out, mdBlock{kind: mdCode, code: strings.TrimSpace(code)})
	case *ast.Blockquote:
		alert, title, inline, blocks := extractQuoteAlert(m.blocks(c))
		out = append(out, mdBlock{kind: mdQuote, alert: alert, alertTitle: title, alertInline: inline, blocks: blocks})
	case *ast.List:
		b := mdBlock{kind: mdList, ordered: c.IsOrdered(), start: c.Start}
		for it := c.FirstChild(); it != nil; it = it.NextSibling() {
			item := mdItem{blocks: m.blocks(it)}
			if p := it.FirstChild(); p != nil {
				if box, ok := p.FirstChild().(*east.TaskCheckBox); ok {
					item.check = 1
					if box.IsChecked {
						item.check = 2
					}
				}
			}
			b.items = append(b.items, item)
		}
		out = append(out, b)
	case *ast.ThematicBreak:
		out = append(out, mdBlock{kind: mdRule})
	case *east.Table:
		b := mdBlock{kind: mdTable, size: &mdTableSize{}}
		for _, a := range c.Alignments {
			b.align = append(b.align, map[east.Alignment]mygostyle.Alignment{east.AlignRight: mygostyle.End, east.AlignCenter: mygostyle.Center}[a])
		}
		for r := c.FirstChild(); r != nil; r = r.NextSibling() {
			var row [][]mdInline
			for cell := r.FirstChild(); cell != nil; cell = cell.NextSibling() {
				row = append(row, m.inlines(cell))
			}
			b.rows = append(b.rows, row)
		}
		out = append(out, b)
	default:
		out = append(out, m.blocks(c)...)
	}
	return out
}

// extractQuoteAlert 识别引用块首行的 GitHub Callout 标记（[!NOTE] 等），拆出提示类型、标题与剩余内容块。
func extractQuoteAlert(blocks []mdBlock) (alert mdLiveAlert, title string, inline bool, rest []mdBlock) {
	if len(blocks) == 0 || blocks[0].kind != mdPara || len(blocks[0].inlines) == 0 {
		return alertNone, "", false, blocks
	}
	first := blocks[0].inlines[0]
	if first.style != 0 || first.url != "" || first.img != nil {
		return alertNone, "", false, blocks
	}
	head, tail, hasNL := strings.Cut(first.text, "\n")
	if !hasNL && len(blocks[0].inlines) > 1 {
		return alertNone, "", false, blocks
	}
	head = strings.TrimSpace(head)
	m := reLiveAlert.FindStringSubmatch(head)
	if m == nil {
		return alertNone, "", false, blocks
	}
	alert = parseAlertKind(m[1])
	out := make([]mdBlock, len(blocks))
	copy(out, blocks)
	if hasNL {
		var ins []mdInline
		if tail != "" {
			ins = append(ins, mdInline{text: tail})
		}
		ins = append(ins, out[0].inlines[1:]...)
		if len(ins) > 0 {
			out[0].inlines = ins
			return alert, head, true, out
		}
	}
	return alert, head, false, out[1:]
}

func mdLines(lines *text.Segments, src []byte) string {
	var b strings.Builder
	for i := range lines.Len() {
		seg := lines.At(i)
		b.Write(seg.Value(src))
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m mdConv) inlines(n ast.Node) []mdInline {
	src := m.src
	var out []mdInline
	// 文件预览里段落中的行内标签（<b>、<a href>、<img> 等）：开着的标签叠在后面的文字上
	var tags []inlineTag
	add := func(s string, st mdStyle, url string) {
		if s == "" {
			return
		}
		st, url = tagStyle(tags, st, url)
		if k := len(out) - 1; k >= 0 && out[k].style == st && out[k].url == url {
			out[k].text += s
			return
		}
		out = append(out, mdInline{text: s, style: st, url: url})
	}
	var walk func(n ast.Node, st mdStyle, url string)
	walk = func(n ast.Node, st mdStyle, url string) {
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			switch c := c.(type) {
			case *ast.Text:
				add(string(c.Value(src)), st, url)
				// agent 的回复按终端里的样子换行，单个换行也保留
				if c.SoftLineBreak() || c.HardLineBreak() {
					add("\n", st, url)
				}
			case *ast.String:
				add(string(c.Value), st, url)
			case *ast.CodeSpan:
				walk(c, st|mdMono, url)
			case *ast.Emphasis:
				before := len(out)
				if c.Level >= 2 {
					walk(c, st|mdBold, url)
				} else {
					walk(c, st|mdItalic, url)
				}
				if len(out) > before {
					if pos, ok := emphasisFirstTextStart(c); ok && pos > 0 && src[pos-1] == '_' {
						out[before].leadUnderscore = true
					}
					if pos, ok := emphasisLastTextStop(c); ok && pos < len(src) && src[pos] == '_' {
						out[len(out)-1].trailUnderscore = true
					}
				}
			case *east.Strikethrough:
				walk(c, st|mdStrike, url)
			case *ast.Link:
				walk(c, st, string(c.Destination))
			case *ast.Image:
				if m.html || m.images {
					// 图片后面紧跟的文字不和它合并
					out = append(out, mdInline{img: &mdImg{src: string(c.Destination), alt: plainText(c, src), title: string(c.Title)}, url: url})
					out = append(out, mdInline{})
					continue
				}
				walk(c, st|mdItalic, string(c.Destination))
			case *ast.AutoLink:
				add(string(c.Label(src)), st, string(c.URL(src)))
			case *ast.RawHTML:
				if m.html {
					var raw strings.Builder
					for i := range c.Segments.Len() {
						seg := c.Segments.At(i)
						raw.Write(seg.Value(src))
					}
					img, brk := inlineHTML(raw.String(), &tags)
					if img != nil {
						_, u := tagStyle(tags, st, url)
						out = append(out, mdInline{img: img, url: u}, mdInline{})
					}
					if brk {
						add("\n", st, url)
					}
					continue
				}
				for i := range c.Segments.Len() {
					seg := c.Segments.At(i)
					add(string(seg.Value(src)), st, url)
				}
			case *east.TaskCheckBox:
				// 列表项前面单独画勾选框
			default:
				walk(c, st, url)
			}
		}
	}
	walk(n, 0, "")
	return wikiLinks(trimInlines(out))
}

// wikiRe 认 [[名字]]、[[名字|显示的字]]（Obsidian 和 agent 记忆里互相引用的写法）。
var wikiRe = regexp.MustCompile(`\[\[([^\[\]|\n]+)(?:\|([^\[\]\n]+))?\]\]`)

// wikiLinks 把普通文字里的 [[名字]] 拆成链接，url 记成 "wiki:名字"；goldmark 把它当没定义的引用，原样留在文字里。
func wikiLinks(ins []mdInline) []mdInline {
	var out []mdInline
	for _, in := range ins {
		if in.url != "" || in.style&mdMono != 0 || !strings.Contains(in.text, "[[") {
			out = append(out, in)
			continue
		}
		last := 0
		for _, m := range wikiRe.FindAllStringSubmatchIndex(in.text, -1) {
			if m[0] > last {
				out = append(out, mdInline{text: in.text[last:m[0]], style: in.style})
			}
			target := strings.TrimSpace(in.text[m[2]:m[3]])
			label := target
			if m[4] >= 0 {
				label = strings.TrimSpace(in.text[m[4]:m[5]])
			}
			out = append(out, mdInline{text: label, style: in.style, url: "wiki:" + target})
			last = m[1]
		}
		if last < len(in.text) {
			out = append(out, mdInline{text: in.text[last:], style: in.style})
		}
	}
	return out
}

// mdView 把解析好的 Markdown 搭成界面，words 是要标出来的搜索词。
type mdView struct {
	words        []string
	depth        int                           // 列表嵌套层数
	inset        float32                       // 引用块/列表嵌套带来的水平缩进，首帧估算表格可用宽时扣减
	availWidth   func() float32                // 外层稳定版心宽度（Peek），首帧表格尚无自身尺寸时避免按 360px 限宽闪跳
	theme        *ui.Theme                     // 非空时优先使用调用方在隔离键内已跟踪的主题，避免非跟踪构建期读取信号
	msg          *locales.Messages             // 非空时优先使用调用方在隔离键内已跟踪的译文集
	find         *docFind                      // 文件预览的查找栏：命中按搭界面的顺序编号，当前那个换深底色、滚进视野
	size         float32                       // 正文字号（编辑器字号），0 跟界面字号；标题、代码按它的倍数
	mentions     *discMentionHighlight         // 讨论消息内联 @提及 高亮（非 nil 时仅作用于普通正文）
	text         float32                       // 当前这段文字的字号（标题里是标题字号），行内代码这类按它的倍数；0 是正文
	wiki         func(target string)           // 点 [[名字]] 时打开它；为空时退回普通文字
	fileLink     func(string) func()           // 接管 Markdown 显式本地文件链接 [name](path)
	codeFileLink func(string) (string, func()) // 可选：识别反引号中的本机真实文件/目录路径并升格为可点击芯片
	taskLink     func(taskID string) func()    // 可选：独立识别词边界任务号 k_[0-9a-f]{8}，不绑定 codeFileLink（远端主机下仍生效）
	pathIsDir    func(string) bool             // 可选：判断显式文件链接目标是否为目录以切换文件夹图标
	webLink      func(string)                  // 可选：接管 Markdown 网页链接点击（如对话模式复用终端 linkCard 设定）
	openTable    func(mdBlock)                 // 可选：点击表格右上角「放大查看」时唤起宽表格浮层
	openMermaid  func(code string, d *diagram.Diagram)
	openCode     func(code, lang string)
	openImage    func(src ui.ImageSource, label string, info imageInfo, absPath string)
	imgs         *mdImages // 文件预览载入图片；为空时图片只显示说明文字
	thinRule     bool      // 聊天气泡/卡片内用 1px hairline 细线替代 4px GitHub 粗横线
}

func (r mdView) themeOf(c *ui.Context) *ui.Theme {
	if r.theme != nil {
		return r.theme
	}
	return currentTheme(c)
}

func (r mdView) msgOf() locales.Messages {
	if r.msg != nil {
		return *r.msg
	}
	return L()
}

// 排版照 GitHub 的 Markdown 样式（github-markdown-css）：那里正文 16px，其余字号、间距多写成正文的倍数，
// 这里照比例换到正文字号上（em），相当于 GitHub 整体按正文字号 / 16 缩放。

// em 把 GitHub 样式里正文 16px 时的尺寸换到当前正文字号上。
func (r mdView) em(px float32) float32 { return px * r.body() / 16 }

// gapEm 是块间距这类要对齐像素的尺寸。
func (r mdView) gapEm(px float32) float32 { return float32(math.Round(float64(r.em(px)))) }

// lead 是正文的行高，列表的点、序号按它对齐第一行。
func (r mdView) lead() float32 { return 1.5 }

// mono 是代码块的字号：正文的 85%（行内代码按所在文字的 85%，见 spans）。
func (r mdView) mono() float32 { return r.body() * 0.85 }

// chunkGap 返回分块虚拟化相邻 chunk 之间的精确垂直间距，与 page / list 共用同一套间距规则。
func (r mdView) chunkGap(kind discMDGapKind) float32 {
	switch kind {
	case discMDGapListItem:
		return r.gapEm(4)
	case discMDGapHeading:
		return r.gapEm(24)
	case discMDGapRule:
		if r.thinRule {
			return r.gapEm(12)
		}
		return r.gapEm(24)
	case discMDGapPara:
		return r.gapEm(16)
	default:
		return 0
	}
}

// page 搭一串块，块与块之间照 GitHub：一般空 16，标题上面和分割线上下空 24；不看源文件里的空行。
func (r mdView) page(bs []mdBlock) {
	for i, b := range bs {
		if i > 0 {
			gap := r.chunkGap(mdGapBetweenBlocks(bs[i-1], b))
			ui.Box().Style(mygostyle.Height(gap), mygostyle.NoShrink(true))
		}
		r.block(b)
	}
}

func (r mdView) body() float32  { return cmp.Or(r.size, fsBody) }
func (r mdView) small() float32 { s, _, _, _ := typeScale(r.body()); return s }

// headingScale 是各级标题对正文的倍数（GitHub 的 2em、1.5em、1.25em、1em、.875em、.85em）。
var headingScale = [...]float32{2, 1.5, 1.25, 1, 0.875, 0.85}

func (r mdView) heading(level int) float32 {
	return r.body() * headingScale[min(max(level, 1), 6)-1]
}

// textSize 是当前这段文字的字号。
func (r mdView) textSize() float32 { return cmp.Or(r.text, r.body()) }

func (r mdView) block(b mdBlock) {
	c := ui.Current()
	t := r.themeOf(c)
	switch b.kind {
	case mdPara:
		if hasImage([]mdBlock{b}) {
			r.media(b)
			return
		}
		e := r.inline(b.inlines).Style(mygostyle.FontSize(r.body()), mygostyle.LineHeight(r.lead()))
		if b.textAlign != 0 {
			e.Style(mygostyle.TextAlign(b.textAlign))
		}
	case mdHeading:
		r.headingBlock(b)
	case mdCells:
		r.grid(b.grid)
	case mdDetails:
		r.details(b)
	case mdCode:
		r.codeBlock(b)
	case mdQuote:
		if b.alert != alertNone {
			ac := alertColor(t, b.alert)
			ui.Row().Style(mygostyle.Align(mygostyle.Stretch), mygostyle.Radius(rRow), mygostyle.Background(soft(t, ac)), mygostyle.Overflow(mygostyle.Clip)).Children(func() {
				ui.Box().Style(mygostyle.Width(r.em(4)), mygostyle.NoShrink(true), mygostyle.Background(ac))
				ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.Padding(r.gapEm(8), r.gapEm(12), r.gapEm(8), r.gapEm(12)), mygostyle.TextColor(mygostyle.Palette.Text)).Children(func() {
					r.inline([]mdInline{{text: b.alertTitle}}).Style(mygostyle.FontSize(r.body()), mygostyle.FontWeight(mygostyle.Weight(fwBold)), mygostyle.LineHeight(r.lead()), mygostyle.TextColor(ac))
					if len(b.blocks) > 0 {
						if !b.alertInline {
							ui.Box().Style(mygostyle.Height(r.gapEm(16)), mygostyle.NoShrink(true))
						}
						inner := r
						inner.inset += r.em(4) + 2*r.gapEm(12)
						inner.page(b.blocks)
					}
				})
			})
			return
		}
		// 左边一条 .25em 的竖线，内容隔 1em、用次要色
		ui.Row().Style(mygostyle.Align(mygostyle.Stretch), mygostyle.Gap(r.gapEm(16))).Children(func() {
			ui.Box().Style(mygostyle.Width(r.em(4)), mygostyle.NoShrink(true), mygostyle.Background(colors(t).line))
			inner := r
			inner.inset += r.em(4) + r.gapEm(16)
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.TextColor(mygostyle.Palette.TextMuted)).Children(func() { inner.page(b.blocks) })
		})
	case mdList:
		r.list(b)
	case mdMeta:
		// 照 Writer 的属性面板：左边一列键用次要色，右边是值，都比正文小一号
		ui.Column().Style(mygostyle.Gap(6)).Children(func() {
			for _, f := range b.meta {
				ui.Row().Style(mygostyle.Gap(16), mygostyle.Align(mygostyle.Start)).Children(func() {
					r.inline([]mdInline{{text: f.key}}).Style(mygostyle.FontSize(r.small()), mygostyle.LineHeight(1.5), mygostyle.TextColor(mygostyle.Palette.TextMuted), mygostyle.Width(r.gapEm(146)), mygostyle.NoShrink(true), mygostyle.Padding(0, 0, 0, float32(f.depth)*treeIndent))
					r.inline([]mdInline{{text: f.value}}).Style(mygostyle.FontSize(r.small()), mygostyle.LineHeight(1.5), mygostyle.Grow(1), mygostyle.Shrink(1))
				})
			}
		})
	case mdRule:
		if r.thinRule {
			ui.Box().Style(mygostyle.Height(hairline), mygostyle.NoShrink(true), mygostyle.Background(colors(t).line))
			return
		}
		// GitHub 的分割线是一条 .25em 高的色带
		ui.Box().Style(mygostyle.Height(r.em(4)), mygostyle.NoShrink(true), mygostyle.Background(colors(t).line))
	case mdTable:
		r.table(b)
	}
}

// headingBlock 搭标题：行高 1.25，一二级下面有一条细线、和字隔 .3em，六级用次要色。
func (r mdView) headingBlock(b mdBlock) {
	c := ui.Current()
	t := r.themeOf(c)
	size := r.heading(b.level)
	box := ui.Column()
	if b.level <= 2 {
		box.Style(mygostyle.Padding(0, 0, float32(math.Round(float64(size*0.3))), 0), mygostyle.BorderWidth(0, 0, hairline, 0), mygostyle.BorderColor(colors(t).line))
	}
	if b.level == 6 {
		box.Style(mygostyle.TextColor(mygostyle.Palette.TextMuted))
	}
	r.text = size
	box.Children(func() {
		if hasImage([]mdBlock{b}) {
			r.media(b)
			return
		}
		e := r.inline(b.inlines).Style(mygostyle.FontSize(size), mygostyle.FontWeight(mygostyle.Weight(fwBold)), mygostyle.LineHeight(1.25))
		if b.textAlign != 0 {
			e.Style(mygostyle.TextAlign(b.textAlign))
		}
	})
}

// codeBlock 搭代码块：内边距 16、行高 1.45，不折行、放不下左右滚（目录树、对齐的注释折行后列就乱了）。
// 复制按钮照 GitHub 悬停时浮在右上角；mermaid 代码块画成图，按钮多一个源码和图的切换。
func (r mdView) codeBlock(b mdBlock) {
	c := ui.Current()
	t := r.themeOf(c)
	isMermaid := strings.EqualFold(b.lang, "mermaid")
	pad := r.gapEm(16)
	hovered := ui.NewSignal(false)
	copied := ui.NewSignal(false)
	showSrc := ui.NewSignal(mermaidSource[b.code])
	box := ui.Column().Style(mygostyle.Radius(rRow), mygostyle.Background(codeBackground(t)), mygostyle.Overflow(mygostyle.Clip))
	box.OnHover(func(in bool) { hovered.Set(in) })
	box.Children(func() {
		ui.Dynamic(func() {
			var d *diagram.Diagram
			if isMermaid {
				d = diagramOf(b.code)
			}
			drawn := d != nil && d.Err == ""
			srcMode := showSrc.Get()
			switch {
			case drawn && !srcMode:
				wrap := ui.Box().Style(mygostyle.Width(mygostyle.Fill))
				if r.openMermaid != nil {
					wrap.Style(mygostyle.Cursor(mygostyle.CursorPointer)).OnClick(func() {
						r.openMermaid(b.code, d)
					})
				}
				wrap.Children(func() { diagramView(d) })
			default:
				if d != nil && d.Err != "" {
					ui.Text(L().MarkdownDiagramFailed(errtext.Message(d.Err))).Style(mygostyle.FontSize(r.small()), mygostyle.TextColor(mygostyle.Palette.Danger), mygostyle.Padding(pad, pad, 0, pad))
				}
				ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX)).Children(func() {
					ui.Box().Style(mygostyle.Padding(pad)).Children(func() {
						r.codeContent(b)
					})
				})
			}
			ui.Show(hovered.Get, func() {
				ui.Row().Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Top(r.gapEm(8)), mygostyle.Right(r.gapEm(8)), mygostyle.Gap(2), mygostyle.Padding(2), mygostyle.Radius(rRow), mygostyle.Background(colors(t).card), mygostyle.BorderWidth(hairline), mygostyle.BorderColor(colors(t).line)).Children(func() {
					if drawn && !srcMode && r.openMermaid != nil {
						pressable(iconButtonSized(iconExpand, L().MarkdownExpandView(), compactBox(), smallIcon())).Key("md-mermaid-expand").OnClick(func() {
							r.openMermaid(b.code, d)
						})
					} else if (!drawn || srcMode) && r.openCode != nil {
						pressable(iconButtonSized(iconExpand, L().MarkdownExpandView(), compactBox(), smallIcon())).Key("md-code-expand").OnClick(func() {
							r.openCode(b.code, b.lang)
						})
					}
					if drawn {
						icon, label := iconCode, L().FilesViewSource()
						if srcMode {
							icon, label = iconEye, L().MarkdownViewDiagram()
						}
						pressable(iconButtonSized(icon, label, compactBox(), smallIcon())).Key("md-mermaid-toggle").OnClick(func() {
							next := !showSrc.Peek()
							mermaidSource[b.code] = next
							showSrc.Set(next)
						})
					}
					ui.DynamicOn(copied.Get, func(isCopied bool) {
						ic, tip := iconCopy, L().MarkdownCopyCode()
						if isCopied {
							ic, tip = iconCheck, L().ChatActionCopied()
						}
						btn := iconButtonSized(ic, tip, compactBox(), smallIcon())
						if isCopied {
							btn.Style(mygostyle.TextColor(colors(t).sage))
						}
						pressable(btn).Key("md-copy-code").OnClick(func() {
							c.WriteClipboard(b.code)
							copied.Set(true)
							c.After(1200*time.Millisecond, func() { copied.Set(false) })
						})
					})
				})
			})
		})
	})
}

// list 搭列表：标记在左边 2em 宽的一栏里、贴着正文，项与项隔 .25em；嵌套的有序列表照 GitHub 换成罗马数字、再换成字母。
func (r mdView) list(b mdBlock) {
	width := r.gapEm(32)
	if b.ordered {
		// 序号长了（100.、xviii.）栏放宽，不压到正文上；等宽数字约 0.6 个字宽
		n := b.minMarkerChars
		for i := range b.items {
			n = max(n, len(listNumber(b.start+i, r.depth))+1)
		}
		width = max(width, float32(math.Ceil(float64(float32(n)*r.body()*0.6)))+r.gapEm(6))
	}
	inner := r
	inner.depth++
	inner.inset += width
	t := r.themeOf(ui.Current())
	ui.Column().Style(mygostyle.Gap(r.gapEm(4))).Children(func() {
		for i, it := range b.items {
			ui.Row().Style(mygostyle.Align(mygostyle.Start)).Children(func() {
				if !b.ordered && it.check == 0 {
					listDot(width, r.body(), r.lead(), r.depth)
					inner.item(it.blocks)
					return
				}
				if it.check != 0 {
					listCheckbox(width, r.body(), r.lead(), it.check == 2, t)
					inner.item(it.blocks)
					return
				}
				marker := listNumber(b.start+i, r.depth) + "."
				ui.Text(marker).Style(mygostyle.FontSize(r.body()), mygostyle.LineHeight(r.lead()), mygostyle.TextColor(mygostyle.Palette.TextMuted), mygostyle.Width(width), mygostyle.NoShrink(true), mygostyle.TextAlign(mygostyle.End), mygostyle.Padding(0, r.gapEm(6), 0, 0), mygostyle.FontFeatures("tnum")).Unselectable()
				inner.item(it.blocks)
			})
		}
	})
}

// listNumber 是有序列表第 n 项的序号：第一层数字，嵌在列表里的一层罗马数字，再往里字母。
func listNumber(n, depth int) string {
	switch {
	case depth == 0 || n <= 0:
		return fmt.Sprint(n)
	case depth == 1:
		return roman(n)
	}
	var s []byte
	for ; n > 0; n = (n - 1) / 26 {
		s = append([]byte{byte('a' + (n-1)%26)}, s...)
	}
	return string(s)
}

// roman 是小写罗马数字。
func roman(n int) string {
	vals := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
	syms := []string{"m", "cm", "d", "cd", "c", "xc", "l", "xl", "x", "ix", "v", "iv", "i"}
	var b strings.Builder
	for i, v := range vals {
		for ; n >= v; n -= v {
			b.WriteString(syms[i])
		}
	}
	return b.String()
}

// listDot 画无序列表的点，按层级是实心圆、空心圆、小方块；字体里的 • 太小，自己画，竖直对齐第一行的中线，
// 横向照浏览器停在正文前约 .7em 处。
func listDot(width, size, lead float32, depth int) {
	d := size * 0.3
	ui.Box().Style(mygostyle.Width(width), mygostyle.Height(size*lead), mygostyle.NoShrink(true)).Draw(func(p *ui.Painter, rect ui.Rect) {
		dot := ui.Rect{X: rect.X + rect.W - size*0.7 - d/2, Y: rect.Y + (rect.H-d)/2, W: d, H: d}
		switch min(depth, 2) {
		case 0:
			p.Fill(dot, mygostyle.Palette.TextMuted, d/2)
		case 1:
			p.Border(dot, mygostyle.Palette.TextMuted, 1.2, d/2)
		default:
			p.Fill(dot, mygostyle.Palette.TextMuted, 1)
		}
	})
}

// listCheckbox 画任务列表的勾选框，与实时编辑模式共用同一矢量样式。
func listCheckbox(width, size, lead float32, checked bool, t *ui.Theme) {
	side := size * 14 / 16
	gap := size * 6 / 16
	ui.Box().Style(mygostyle.Width(width), mygostyle.Height(size*lead), mygostyle.NoShrink(true)).Role(ui.RoleCheckBox).Checked(checked).
		Draw(func(p *ui.Painter, rect ui.Rect) {
			cb := ui.Rect{
				X: rect.X + rect.W - gap - side,
				Y: rect.Y + (rect.H-side)/2,
				W: side,
				H: side,
			}
			drawTaskCheckBox(p, cb, checked, t)
		})
}

// drawTaskCheckBox 统一绘制 Markdown 任务列表复选框（预览与实时编辑共用）：
// 勾选态填充强调色并用矢量路径绘制对勾（Painter.Line 仅支持水平/垂直矩形，不能画斜线）。
func drawTaskCheckBox(p *ui.Painter, r ui.Rect, checked bool, t *ui.Theme) {
	radius := rSmall * r.W / 14
	if !checked {
		p.Border(r, t.TextMuted, max(1.1, r.W*1.2/14), radius)
		return
	}
	p.Fill(r, t.Accent, radius)
	var path ui.Path
	path.MoveTo(r.X+r.W*0.25, r.Y+r.H*0.51).
		LineTo(r.X+r.W*0.43, r.Y+r.H*0.69).
		LineTo(r.X+r.W*0.75, r.Y+r.H*0.33)
	p.StrokePath(&path, max(1.5, r.W*1.6/14), t.AccentText)
}

// cellPadX、cellPadY 是表格格子的内边距（GitHub 的 6px 13px）。
func (r mdView) cellPadX() float32 { return r.gapEm(13) }
func (r mdView) cellPadY() float32 { return r.gapEm(6) }

// cellPad 是量列宽时加上的左右内边距，再留 1 的余量：列宽取整后比量到的文字窄一点，文字就折行了。
func (r mdView) cellPad() float32 { return 2*r.cellPadX() + 1 }

// mdTableSize 是表格每列量好的宽度：最小宽是最长的拆不开的词，最大宽是不折行。
// 第一次搭的时候量一次，存在块上；换了字号、字重或芯片链接解析模式（key/linkMode）再重量。
type mdTableSize struct {
	min, max []float32
	key      [2]float32
	linkMode uint8
	avail    float32
}

// table 搭表格：宽度富足时按各列自然宽度权重铺满容器，使同页短表齐宽；
// 长句折行能放下时按收缩余地分配铺满；连拆不开的词都放不下时左右滚。
// 外框统一圆角与细线，表头单独铺淡底色、表体纯净无斑马纹；悬停右上角以渐隐托底浮现「放大」与「复制 Markdown」。
func (r mdView) table(b mdBlock) {
	r.tableWith(b, true, true)
}

func (r mdView) tableWith(b mdBlock, framed, showActions bool) {
	c := ui.Current()
	t := r.themeOf(c)
	p := colors(t)
	cols := 0
	for _, row := range b.rows {
		cols = max(cols, len(row))
	}
	if cols == 0 {
		return
	}
	size := b.size
	var linkMode uint8
	if r.fileLink != nil {
		linkMode |= 1 << 0
	}
	if r.codeFileLink != nil {
		linkMode |= 1 << 1
	}
	if r.taskLink != nil {
		linkMode |= 1 << 2
	}
	if key := [2]float32{r.body(), float32(fwBold)}; size.min == nil || size.key != key || size.linkMode != linkMode {
		r.measure(b, cols)
		size.key = key
		size.linkMode = linkMode
	}
	var sumMin, sumMax float32
	for i := range cols {
		sumMin += size.min[i]
		sumMax += size.max[i]
	}
	hovered := ui.NewSignal(false)
	copied := ui.NewSignal(false)
	wrap := ui.Box().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinWidth(0))
	if framed {
		wrap.Style(
			mygostyle.Radius(rControl),
			mygostyle.Overflow(mygostyle.Clip),
			mygostyle.BorderWidth(hairline),
			mygostyle.BorderColor(p.line),
		)
	}
	if showActions {
		wrap.OnHover(func(in bool) { hovered.Set(in) })
	}
	wrap.Children(func() {
		scroll := ui.ScrollView().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX))
		scrollSize := scroll.Size()
		availOf := func() float32 {
			if avail := scrollSize.Get().Width; avail > 0 {
				size.avail = avail
				return avail
			}
			if size.avail > 0 {
				return size.avail
			}
			if r.availWidth != nil {
				if w := r.availWidth() - r.inset; w > 0 {
					return w
				}
			}
			return 0
		}
		scroll.Style(mygostyle.PaddingBottom(func() float32 {
			avail := availOf()
			if avail > 0 && sumMin > avail {
				return 12 // 滚动条画在表格下面，不压着最后一行
			}
			return 0
		}))
		scroll.Children(func() {
			ui.Box().Style(
				mygostyle.Columns(func() mygostyle.TrackList {
					avail := availOf()
					tracks := make([]mygostyle.Track, cols)
					switch {
					case avail > 0 && sumMax <= avail && sumMax > 0:
						// 宽度富足时按自然宽等比铺满，末列吃掉取整余差避免触发横向滚动条。
						var used float32
						for i := range tracks {
							var w float32
							if i == cols-1 {
								w = max(size.max[i], avail-used)
							} else {
								w = float32(math.Floor(float64(avail * size.max[i] / sumMax)))
								w = max(w, size.max[i])
								used += w
							}
							tracks[i] = mygostyle.Fixed(w)
						}
					case avail > 0 && sumMin <= avail:
						var used float32
						span := max(sumMax-sumMin, 1)
						for i := range tracks {
							var w float32
							if i == cols-1 {
								w = max(size.min[i], avail-used)
							} else {
								w = float32(math.Floor(float64(size.min[i] + (avail-sumMin)*(size.max[i]-size.min[i])/span)))
								w = max(w, size.min[i])
								used += w
							}
							tracks[i] = mygostyle.Fixed(w)
						}
					default:
						// 第一帧还不知道容器宽，也先按这样排：放得下的表格和按内容排一样，宽的不会先按最宽闪一下
						for i := range tracks {
							tracks[i] = mygostyle.Fixed(max(size.min[i], min(size.max[i], 360)))
						}
					}
					return mygostyle.Tracks(tracks...)
				}),
			).Children(func() { r.cells(b, cols) })
		})

		if showActions {
			headH := float32(math.Round(float64(r.body()*r.lead() + 2*r.cellPadY())))
			ui.Show(hovered.Get, func() {
				// 悬停右上角用横向渐隐托底盖住重叠的右对齐表头文字，避免按钮与文字直接打架。
				ui.Row().Style(
					mygostyle.Position(mygostyle.Absolute),
					mygostyle.Top(0),
					mygostyle.Right(0),
					mygostyle.Height(headH),
					mygostyle.Align(mygostyle.Center),
				).Children(func() {
					ui.Box().Style(mygostyle.Width(28), mygostyle.Height(headH), mygostyle.NoShrink(true)).Draw(func(pt *ui.Painter, rect ui.Rect) {
						fadeIn(pt, rect, p.card, p.tableHead)
					})
					ui.Row().Style(
						mygostyle.Height(headH),
						mygostyle.Padding(0, 6, 0, 2),
						mygostyle.Gap(4),
						mygostyle.Align(mygostyle.Center),
						mygostyle.Background(p.tableHead),
					).Children(func() {
						if r.openTable != nil {
							pressable(iconButtonSized(iconExpand, L().MarkdownExpandView(), compactBox(), smallIcon())).Key("md-table-expand").OnClick(func() {
								r.openTable(b)
							})
						}
						ui.DynamicOn(copied.Get, func(isCopied bool) {
							ic, tip := iconCopy, L().MarkdownCopyTable()
							if isCopied {
								ic, tip = iconCheck, L().ChatActionCopied()
							}
							btn := iconButtonSized(ic, tip, compactBox(), smallIcon())
							if isCopied {
								btn.Style(mygostyle.TextColor(p.sage))
							}
							pressable(btn).Key("md-table-copy").OnClick(func() {
								c.WriteClipboard(tableToMarkdown(b))
								copied.Set(true)
								c.After(1200*time.Millisecond, func() { copied.Set(false) })
							})
						})
					})
				})
			})
		}
	})
}

// tableToMarkdown 将解析后的 mdTable 块序列化为标准 GFM Markdown 表格源码。
func tableToMarkdown(b mdBlock) string {
	if len(b.rows) == 0 {
		return ""
	}
	cols := 0
	for _, row := range b.rows {
		cols = max(cols, len(row))
	}
	if cols == 0 {
		return ""
	}
	var out strings.Builder
	writeRow := func(row [][]mdInline) {
		out.WriteString("| ")
		for ci := range cols {
			if ci > 0 {
				out.WriteString(" | ")
			}
			if ci < len(row) {
				out.WriteString(mdInlinesToTableCell(row[ci]))
			}
		}
		out.WriteString(" |")
	}
	writeRow(b.rows[0])
	out.WriteByte('\n')
	out.WriteString("| ")
	for ci := range cols {
		if ci > 0 {
			out.WriteString(" | ")
		}
		var align mygostyle.Alignment
		if ci < len(b.align) {
			align = b.align[ci]
		}
		switch align {
		case mygostyle.Center:
			out.WriteString(":---:")
		case mygostyle.End:
			out.WriteString("---:")
		default:
			out.WriteString("---")
		}
	}
	out.WriteString(" |")
	for _, row := range b.rows[1:] {
		out.WriteByte('\n')
		writeRow(row)
	}
	return out.String()
}

func mdInlinesToTableCell(ins []mdInline) string {
	var b strings.Builder
	for _, in := range ins {
		s := strings.ReplaceAll(in.text, "\r\n", " ")
		s = strings.ReplaceAll(s, "\n", " ")
		s = strings.ReplaceAll(s, "|", `\|`)
		switch {
		case in.img != nil:
			alt := strings.ReplaceAll(in.img.alt, "|", `\|`)
			s = fmt.Sprintf("![%s](%s)", alt, in.img.src)
		case in.style&mdMono != 0:
			s = "`" + s + "`"
		case in.style&mdBold != 0 && in.style&mdItalic != 0:
			s = "***" + s + "***"
		case in.style&mdBold != 0:
			s = "**" + s + "**"
		case in.style&mdItalic != 0:
			s = "*" + s + "*"
		case in.style&mdStrike != 0:
			s = "~~" + s + "~~"
		}
		if in.url != "" && in.img == nil {
			s = fmt.Sprintf("[%s](%s)", s, in.url)
		}
		b.WriteString(s)
	}
	return strings.TrimSpace(b.String())
}

// measure 量表格每列的最小宽和最大宽。最小宽按空格和每个汉字拆开量，和文字排版的断行处一致；
// 汉字都一样宽，每种样式只量一个。
func (r mdView) measure(b mdBlock, cols int) {
	type wordKey struct {
		style uint16
		text  string
	}
	size := b.size
	size.min, size.max = make([]float32, cols), make([]float32, cols)
	cjk := map[uint16]float32{}
	wordW := map[wordKey]float32{}
	pad := r.cellPad()
	baseAttr := func(header bool) mygostyle.Attr {
		if header {
			return withUIFont(mygostyle.Of(mygostyle.FontSize(r.body()), mygostyle.FontWeight(mygostyle.Weight(fwBold))))
		}
		return withUIFont(mygostyle.FontSize(r.body()))
	}
	for ri, row := range b.rows {
		header := ri == 0
		attr := baseAttr(header)
		for ci, cell := range row {
			if len(cell) == 0 {
				size.max[ci] = max(size.max[ci], pad)
				continue
			}
			resolvedCell, resolvedLinks, _ := r.resolveInlineNodes(cell)
			spans := r.cellSpansFor(resolvedCell, resolvedLinks)
			w := ui.ShapeRichText(spans, attr, 0).Width + r.cellLinksExtraWidth(resolvedLinks)
			cellW := w + pad
			size.max[ci] = max(size.max[ci], cellW)
			// 整格宽度已不超过当前列最小宽时，格内任意拆词都不可能刷新最小宽，直接跳过逐词排版。
			if cellW <= size.min[ci] {
				continue
			}
			// 单段无空白且不含全角断行字时，整格本身即唯一词，直接复用刚量好的整格宽。
			if len(resolvedCell) == 1 && isSingleNarrowWord(resolvedCell[0].text) {
				size.min[ci] = max(size.min[ci], cellW)
				continue
			}
			for idx, in := range resolvedCell {
				lk := resolvedLinks[idx]
				sp := r.inlineSpanFor(in, lk)
				chipExtra := float32(0)
				if lk.kind.isChip() {
					chipExtra = r.cellLinksExtraWidth(resolvedLinks[idx : idx+1])
				}
				key := uint16(in.style)
				if header {
					key |= 1 << 15
				}
				if lk.kind.isChip() {
					key |= 1 << 14
				}
				for _, word := range strings.Fields(in.text) {
					var run []rune
					flush := func() {
						if len(run) > 0 {
							txt := string(run)
							wk := wordKey{style: key, text: txt}
							ww, ok := wordW[wk]
							if !ok {
								sp.Text = txt
								ww = ui.ShapeRichText([]ui.Span{sp}, attr, 0).Width
								wordW[wk] = ww
							}
							size.min[ci] = max(size.min[ci], ww+chipExtra+pad)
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
							sp.Text = string(rune(0x4E2D)) // 「中」：量一个全角字的宽度
							ww = ui.ShapeRichText([]ui.Span{sp}, attr, 0).Width
							cjk[key] = ww
						}
						size.min[ci] = max(size.min[ci], ww+chipExtra+pad)
					}
					flush()
				}
			}
		}
	}
}

// isSingleNarrowWord 报告文本是否为不含空白和全角断行字符的单个词。
func isSingleNarrowWord(s string) bool {
	if s == "" {
		return false
	}
	for _, ch := range s {
		if unicode.IsSpace(ch) || wideRune(ch) {
			return false
		}
	}
	return true
}

// cellSpans 是格子里的文字按搭界面时的样式摆出来的 spans，量宽度用；搜索词的底色不影响宽度，不带。
func (r mdView) cellSpans(cell []mdInline) []ui.Span {
	ins, links, _ := r.resolveInlineNodes(cell)
	return r.cellSpansFor(ins, links)
}

func (r mdView) cellSpansFor(ins []mdInline, links []mdResolvedLink) []ui.Span {
	r.words, r.find = nil, nil
	var spans []ui.Span
	for i, in := range ins {
		spans = append(spans, r.spansFor(in, links[i])...)
	}
	return spans
}

// cellLinksExtraWidth 补偿行内文件/目录/任务芯片（Margin + Padding + 图标 + Gap，减去 Span 自身 8px Padding）与网页链接外链图标的水平附加宽，
// 防止表格列宽偏窄把文件名或任务号截断成省略号。
func (r mdView) cellLinksExtraWidth(links []mdResolvedLink) float32 {
	var extra float32
	for _, lk := range links {
		switch lk.kind {
		case mdLinkFile, mdLinkCodeFile, mdLinkTask:
			extra += 12 + r.textSize()*0.95
		case mdLinkWeb:
			extra += 12 + r.small()
		}
	}
	return extra
}

// wideRune 是排版时前后都能断行的全角字：汉字、假名、谚文和全角标点。
func wideRune(ch rune) bool {
	return unicode.Is(unicode.Han, ch) || unicode.Is(unicode.Hiragana, ch) || unicode.Is(unicode.Katakana, ch) ||
		unicode.Is(unicode.Hangul, ch) || ch >= 0x3000 && ch <= 0x303F || ch >= 0xFF00 && ch <= 0xFF60
}

// cells 搭表格的格子：统一 hairline 细线，表头行加粗并铺独立柔和底色，表体保持纯净无斑马纹。
func (r mdView) cells(b mdBlock, cols int) {
	c := ui.Current()
	t := r.themeOf(c)
	p := colors(t)
	for ri, row := range b.rows {
		for ci := range cols {
			var cell []mdInline
			if ci < len(row) {
				cell = row[ci]
			}
			box := ui.Box().Style(mygostyle.Padding(r.cellPadY(), r.cellPadX()), mygostyle.BorderColor(p.line), mygostyle.BorderWidth(0, cellEdge(ci < cols-1), cellEdge(ri < len(b.rows)-1), 0))
			if ri == 0 {
				box.Style(mygostyle.Background(p.tableHead))
			}
			box.Children(func() {
				e := r.inline(cell).Style(mygostyle.FontSize(r.body()), mygostyle.LineHeight(r.lead()), mygostyle.FontFeatures("tnum"))
				if ri == 0 {
					e.Style(mygostyle.FontWeight(mygostyle.Weight(fwBold)))
				}
				if ci < len(b.align) && b.align[ci] != 0 {
					e.Style(mygostyle.TextAlign(b.align[ci]))
				}
			})
		}
	}
}

// stripe 报告表格第 ri 行要不要垫底色：照 GitHub 表体的偶数行垫，第一行是表头时表体从第二行算起。
func stripe(ri int, head bool) bool {
	if head {
		return ri > 0 && ri%2 == 0
	}
	return ri%2 == 1
}

// cellEdge 是格子右边、下边的线：挨着外框的那边不画，外框画在表格上。
func cellEdge(inner bool) float32 {
	if inner {
		return hairline
	}
	return 0
}

// item 搭列表项的内容：块之间照整篇的间距，嵌套的列表紧接着上一行。
func (r mdView) item(bs []mdBlock) {
	ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1)).Children(func() {
		for i, b := range bs {
			if i > 0 && b.kind != mdList {
				ui.Box().Style(mygostyle.Height(r.gapEm(16)), mygostyle.NoShrink(true))
			}
			r.block(b)
		}
	})
}

// inline 把一段行内内容搭成一个段落，并通过 TextHighlight 叠画搜索命中，
// 避免拆段破坏行内代码与 @提及 胶囊的圆角与内边距。
func (r mdView) inline(ins []mdInline) ui.Element {
	ins, links, hasLink := r.resolveInlineNodes(ins)
	c := ui.Current()
	p := colors(r.themeOf(c))

	var findFrom int
	var findWords []string
	var localN int
	var localCur int
	var chipFindCur map[int]int
	if r.find != nil {
		findFrom = r.find.total
		findWords = r.find.words()
		if len(findWords) > 0 {
			plain := mdInlinePlainText(ins, links, hasLink)
			localN = countHighlightMatches(plain, findWords)
			localCur = -1
			if localN > 0 {
				if r.find.cur >= findFrom && r.find.cur < findFrom+localN {
					localCur = r.find.cur - findFrom
				}
				r.find.total += localN
			}
			// 同步统计脱离 RichText 文本流的文件/目录/任务芯片内命中，保持 docFind 计数与 ⌘G 跳转一致。
			for i, in := range ins {
				if !links[i].kind.isChip() {
					continue
				}
				cn := countHighlightMatches(in.text, findWords)
				if cn <= 0 {
					continue
				}
				if chipFindCur == nil {
					chipFindCur = map[int]int{}
				}
				cur := -1
				if r.find.cur >= r.find.total && r.find.cur < r.find.total+cn {
					cur = r.find.cur - r.find.total
				}
				chipFindCur[i] = cur
				r.find.total += cn
			}
		}
	}

	el := r.inlineElWith(ins, links, hasLink, chipFindCur, findWords)
	if r.find != nil {
		if localN > 0 {
			terms := slices.Clone(findWords)
			curIdx := localCur
			el.HighlightText(&ui.TextHighlight{
				Terms:        func() []string { return terms },
				Current:      func() int { return curIdx },
				Color:        p.mark,
				CurrentColor: p.markOn,
			})
		}
		return r.find.reveal(el, findFrom)
	}
	if len(r.words) > 0 {
		var terms []string
		for _, w := range r.words {
			if w != "" {
				terms = append(terms, w)
			}
		}
		if len(terms) > 0 {
			el.HighlightText(&ui.TextHighlight{
				Terms:   func() []string { return terms },
				Current: func() int { return -1 },
				Color:   p.mark,
			})
		}
	}
	return el
}

// mdInlinePlainText 构造与 RichText / Spans 完全一致的检索文本（含内嵌对象占位的 U+FFFC），
// 保证 docFind 的命中计数与 TextHighlight 的选区索引严格一一对应。
func mdInlinePlainText(ins []mdInline, links []mdResolvedLink, hasLink bool) string {
	var b strings.Builder
	for i, in := range ins {
		if hasLink {
			lk := links[i]
			if lk.kind.isChip() {
				// 文件/目录/任务链接芯片以单个行内 Row 包装图标与文字，在 RichText 文本流中占 1 个 U+FFFC。
				b.WriteRune('\uFFFC')
				continue
			}
			b.WriteString(in.text)
			if lk.kind == mdLinkWeb {
				b.WriteRune('\uFFFC')
			}
			continue
		}
		b.WriteString(in.text)
	}
	return b.String()
}

// countHighlightMatches 按与 ui.TextHighlight 一致的逐 rune 不重叠规则统计命中数。
func countHighlightMatches(text string, words []string) int {
	if text == "" || len(words) == 0 {
		return 0
	}
	low := make([]rune, 0, len(text))
	for _, ch := range text {
		low = append(low, unicode.ToLower(ch))
	}
	type rng struct{ a, b int }
	var found []rng
	for _, w := range words {
		if w == "" {
			continue
		}
		term := make([]rune, 0, len(w))
		for _, ch := range w {
			term = append(term, unicode.ToLower(ch))
		}
		for i := 0; i+len(term) <= len(low); i++ {
			if low[i] == term[0] && slices.Equal(low[i:i+len(term)], term) {
				found = append(found, rng{i, i + len(term)})
				i += len(term) - 1
			}
		}
	}
	if len(words) > 1 && len(found) > 1 {
		slices.SortFunc(found, func(x, y rng) int {
			if x.a != y.a {
				return x.a - y.a
			}
			return y.b - x.b
		})
		end := -1
		n := 0
		for _, m := range found {
			if m.a < end {
				continue
			}
			end = m.b
			n++
		}
		return n
	}
	return len(found)
}

type mdLinkKind uint8

const (
	mdLinkNone mdLinkKind = iota
	mdLinkWeb
	mdLinkWiki
	mdLinkFile     // 显式 Markdown 本地文件链接 [name](path)
	mdLinkCodeFile // 反引号纯路径命中真实文件 `path/to/file.go:12`
	mdLinkTask     // 正文或行内代码中的独立任务号 k_[0-9a-f]{8}
)

func (k mdLinkKind) isChip() bool {
	return k == mdLinkFile || k == mdLinkCodeFile || k == mdLinkTask
}

func emphasisFirstTextStart(n ast.Node) (int, bool) {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if t, ok := c.(*ast.Text); ok && t.Segment.Len() > 0 {
			return t.Segment.Start, true
		}
		if pos, ok := emphasisFirstTextStart(c); ok {
			return pos, true
		}
	}
	return 0, false
}

func emphasisLastTextStop(n ast.Node) (int, bool) {
	for c := n.LastChild(); c != nil; c = c.PreviousSibling() {
		if t, ok := c.(*ast.Text); ok && t.Segment.Len() > 0 {
			return t.Segment.Stop, true
		}
		if pos, ok := emphasisLastTextStop(c); ok {
			return pos, true
		}
	}
	return 0, false
}

func isTaskIDHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f')
}

func isTaskIDAlnumByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isTaskIDWordByte(b byte) bool {
	return isTaskIDAlnumByte(b) || b == '_' || b == '-'
}

func isTaskTokenDelimByte(b byte) bool {
	if b >= 0x80 {
		// 非 ASCII 字符（含中文与全角标点）作为独立词边界，使「任务k_1234abcd处理」正常识别。
		return true
	}
	switch b {
	case ' ', '\t', '\n', '\r', '\'', '"', '<', '>', '(', ')', '[', ']', '{', '}', '`', ',', ';', '|', '!':
		return true
	}
	return false
}

// isExactTaskID 校验 s 是否严格为独立的 8 位小写十六进制任务号 k_[0-9a-f]{8}。
func isExactTaskID(s string) bool {
	if len(s) != 10 || s[0] != 'k' || s[1] != '_' {
		return false
	}
	for i := 2; i < 10; i++ {
		if !isTaskIDHexByte(s[i]) {
			return false
		}
	}
	return true
}

// isInsidePathOrURLToken 判断 s[start:end] 所属的非空白 token 是否位于 URL、文件路径或带扩展名文件名中，
// 防止 .posse/tasks/k_1234abcd/report.md、$POSSE_NOTES/tasks/k_1234abcd/report.md、k_1234abcd.md 与网址被误拆为任务芯片。
func isInsidePathOrURLToken(s string, start, end int, prevText, nextText string, leadUnderscore, trailUnderscore bool) bool {
	// 1. 紧跟 .<alnum>（如 k_1234abcd.md / k_1234abcd.json），但保留句末 k_1234abcd. / k_1234abcd. Next。
	var after string
	if end < len(s) {
		after = s[end:]
	} else if !trailUnderscore {
		after = nextText
	}
	if len(after) >= 2 && after[0] == '.' && isTaskIDAlnumByte(after[1]) {
		return true
	}
	// 前紧贴 '.'（如 foo.k_1234abcd 或隐藏文件 .k_1234abcd）。
	var beforeByte byte
	if start > 0 {
		beforeByte = s[start-1]
	} else if !leadUnderscore && len(prevText) > 0 {
		beforeByte = prevText[len(prevText)-1]
	}
	if beforeByte == '.' {
		return true
	}

	// 2. 向左扫描所属非分隔 token 前缀（跨相邻 mdInline 拼接，如路径中夹带样式时）。
	tokStart := start
	for tokStart > 0 && !isTaskTokenDelimByte(s[tokStart-1]) {
		tokStart--
	}
	leftTok := s[tokStart:start]
	if tokStart == 0 && !leadUnderscore && len(prevText) > 0 {
		pStart := len(prevText)
		for pStart > 0 && !isTaskTokenDelimByte(prevText[pStart-1]) {
			pStart--
		}
		leftTok = prevText[pStart:] + leftTok
	}

	// 3. 向右扫描所属非分隔 token 后缀。
	tokEnd := end
	for tokEnd < len(s) && !isTaskTokenDelimByte(s[tokEnd]) {
		tokEnd++
	}
	rightTok := s[end:tokEnd]
	if tokEnd == len(s) && !trailUnderscore && len(nextText) > 0 {
		nEnd := 0
		for nEnd < len(nextText) && !isTaskTokenDelimByte(nextText[nEnd]) {
			nEnd++
		}
		rightTok += nextText[:nEnd]
	}

	// 所在非空白 token 含路径分隔符（'/' 或 '\'）或 URL 前缀一律跳过。
	if strings.ContainsAny(leftTok, "/\\") || strings.ContainsAny(rightTok, "/\\") {
		return true
	}
	if strings.Contains(leftTok, "://") {
		return true
	}
	low := strings.ToLower(leftTok)
	return strings.HasPrefix(low, "www.") || strings.HasPrefix(low, "mailto:")
}

type mdResolvedLink struct {
	kind     mdLinkKind
	url      string // 仅网页外链保留 URL；本地链接置空并走 OnClick
	iconPath string // 文件/目录图标按此路径识别类型
	isDir    bool
	open     func()
}

const maxInlineCodePathCandidates = 16

func trimChatPathWildcard(tok string) (base, suffix string) {
	if strings.HasSuffix(tok, "/...") && len(tok) > 4 {
		return tok[:len(tok)-3], "..."
	}
	if strings.HasSuffix(tok, "/*") && len(tok) > 2 {
		return tok[:len(tok)-1], "*"
	}
	return tok, ""
}

func isInlineCodePathDelim(ch byte) bool {
	switch ch {
	case ' ', '\t', '\n', '\r', '\'', '"', '(', ')', '[', ']', '{', '}', ',', ';', '=', '|', '`':
		return true
	}
	return false
}

// resolveInlineNodes 解析行内链接：先按显式链接与 codeFileLink（若注入）解析文件芯片，
// 再独立按 taskLink 拆分词边界 k_[0-9a-f]{8} 任务号芯片（不依赖 codeFileLink，远端主机下同样生效）。
func (r mdView) resolveInlineNodes(ins []mdInline) ([]mdInline, []mdResolvedLink, bool) {
	var outIns []mdInline
	var outLinks []mdResolvedLink
	hasLink := false
	if r.codeFileLink == nil {
		outIns = ins
		outLinks = make([]mdResolvedLink, len(ins))
		for i, in := range ins {
			outLinks[i] = r.resolveInlineLink(in)
			if outLinks[i].kind != mdLinkNone {
				hasLink = true
			}
		}
	} else {
		outIns = make([]mdInline, 0, len(ins))
		outLinks = make([]mdResolvedLink, 0, len(ins))
		for _, in := range ins {
			lk := r.resolveInlineLink(in)
			if lk.kind != mdLinkNone || in.url != "" || in.style&mdMono == 0 || in.style&mdKbd != 0 {
				outIns = append(outIns, in)
				outLinks = append(outLinks, lk)
				if lk.kind != mdLinkNone {
					hasLink = true
				}
				continue
			}
			subIns, subLinks, matched := r.splitInlineCodePaths(in)
			if !matched {
				outIns = append(outIns, in)
				outLinks = append(outLinks, lk)
				continue
			}
			outIns = append(outIns, subIns...)
			outLinks = append(outLinks, subLinks...)
			hasLink = true
		}
	}

	if r.taskLink == nil {
		return outIns, outLinks, hasLink
	}
	taskIns := make([]mdInline, 0, len(outIns))
	taskLinks := make([]mdResolvedLink, 0, len(outLinks))
	for i, in := range outIns {
		lk := outLinks[i]
		if lk.kind != mdLinkNone || in.url != "" || in.img != nil || in.style&mdKbd != 0 || !strings.Contains(in.text, "k_") {
			taskIns = append(taskIns, in)
			taskLinks = append(taskLinks, lk)
			continue
		}
		var prevText, nextText string
		if i > 0 && outIns[i-1].img == nil {
			prevText = outIns[i-1].text
		}
		if i+1 < len(outIns) && outIns[i+1].img == nil {
			nextText = outIns[i+1].text
		}
		subIns, subLinks, matched := r.splitInlineTaskLinks(in, prevText, nextText)
		if !matched {
			taskIns = append(taskIns, in)
			taskLinks = append(taskLinks, lk)
			continue
		}
		taskIns = append(taskIns, subIns...)
		taskLinks = append(taskLinks, subLinks...)
		hasLink = true
	}
	return taskIns, taskLinks, hasLink
}

func (r mdView) splitInlineTaskLinks(in mdInline, prevText, nextText string) ([]mdInline, []mdResolvedLink, bool) {
	s := in.text
	if len(s) < 10 {
		return nil, nil, false
	}
	var outIns []mdInline
	var outLinks []mdResolvedLink
	last := 0
	for i := 0; i <= len(s)-10; {
		off := strings.Index(s[i:], "k_")
		if off < 0 {
			break
		}
		start := i + off
		end := start + 10
		if end > len(s) {
			break
		}
		if !isExactTaskID(s[start:end]) {
			i = start + 2
			continue
		}
		var prevByte byte
		if start > 0 {
			prevByte = s[start-1]
		} else if in.leadUnderscore {
			prevByte = '_'
		} else if len(prevText) > 0 {
			prevByte = prevText[len(prevText)-1]
		}
		var nextByte byte
		if end < len(s) {
			nextByte = s[end]
		} else if in.trailUnderscore {
			nextByte = '_'
		} else if len(nextText) > 0 {
			nextByte = nextText[0]
		}
		if (prevByte != 0 && isTaskIDWordByte(prevByte)) || (nextByte != 0 && isTaskIDWordByte(nextByte)) {
			i = start + 2
			continue
		}
		if isInsidePathOrURLToken(s, start, end, prevText, nextText, in.leadUnderscore, in.trailUnderscore) {
			i = end
			continue
		}
		id := s[start:end]
		open := r.taskLink(id)
		if open == nil {
			i = end
			continue
		}
		if start > last {
			outIns = append(outIns, mdInline{text: s[last:start], style: in.style})
			outLinks = append(outLinks, mdResolvedLink{})
		}
		outIns = append(outIns, mdInline{text: id, style: in.style})
		outLinks = append(outLinks, mdResolvedLink{
			kind: mdLinkTask,
			open: open,
		})
		last = end
		i = end
	}
	if len(outIns) == 0 {
		return nil, nil, false
	}
	if last < len(s) {
		outIns = append(outIns, mdInline{text: s[last:], style: in.style})
		outLinks = append(outLinks, mdResolvedLink{})
	}
	return outIns, outLinks, true
}

func (r mdView) splitInlineCodePaths(in mdInline) ([]mdInline, []mdResolvedLink, bool) {
	s := in.text
	if s == "" || (!strings.ContainsAny(s, " \t\n\r") && !strings.HasSuffix(s, "/...") && !strings.HasSuffix(s, "/*")) {
		return nil, nil, false
	}
	var outIns []mdInline
	var outLinks []mdResolvedLink
	last := 0
	candidates := 0
	for i := 0; i < len(s) && candidates < maxInlineCodePathCandidates; {
		for i < len(s) && isInlineCodePathDelim(s[i]) {
			i++
		}
		start := i
		for i < len(s) && !isInlineCodePathDelim(s[i]) {
			i++
		}
		if start == i {
			break
		}
		tok := s[start:i]
		base, _ := trimChatPathWildcard(tok)
		if !looksLikeChatCodeFilePath(base) {
			continue
		}
		candidates++
		path, open := r.codeFileLink(base)
		if open == nil {
			continue
		}
		if start > last {
			outIns = append(outIns, mdInline{text: s[last:start], style: in.style})
			outLinks = append(outLinks, mdResolvedLink{})
		}
		isDir := strings.HasSuffix(path, "/")
		outIns = append(outIns, mdInline{text: base, style: in.style})
		outLinks = append(outLinks, mdResolvedLink{
			kind:     mdLinkCodeFile,
			iconPath: strings.TrimSuffix(path, "/"),
			isDir:    isDir,
			open:     open,
		})
		last = start + len(base)
	}
	if len(outIns) == 0 {
		return nil, nil, false
	}
	if last < len(s) {
		outIns = append(outIns, mdInline{text: s[last:], style: in.style})
		outLinks = append(outLinks, mdResolvedLink{})
	}
	return outIns, outLinks, true
}

func (r mdView) localLink(url string) func() {
	if target, ok := strings.CutPrefix(url, "wiki:"); ok && r.wiki != nil {
		return func() { r.wiki(target) }
	}
	if url != "" && r.fileLink != nil && !webURL(url) {
		return r.fileLink(url)
	}
	return nil
}

func fileLinkIconPath(target, label string) string {
	if p, _, ok := parseChatFileLinkTarget(target); ok && p != "" {
		return p
	}
	if p, _, ok := parseChatFileLinkTarget(label); ok && p != "" {
		return p
	}
	return cmp.Or(target, label)
}

func (r mdView) resolveInlineLink(in mdInline) mdResolvedLink {
	if in.url != "" {
		if webURL(in.url) {
			var open func()
			if r.webLink != nil {
				u := in.url
				open = func() { r.webLink(u) }
			}
			return mdResolvedLink{kind: mdLinkWeb, url: in.url, open: open}
		}
		if target, ok := strings.CutPrefix(in.url, "wiki:"); ok {
			if r.wiki != nil {
				return mdResolvedLink{kind: mdLinkWiki, open: func() { r.wiki(target) }}
			}
			return mdResolvedLink{}
		}
		if r.fileLink != nil {
			if open := r.fileLink(in.url); open != nil {
				icPath := fileLinkIconPath(in.url, in.text)
				isDir := strings.HasSuffix(icPath, "/") || (r.pathIsDir != nil && r.pathIsDir(in.url))
				return mdResolvedLink{kind: mdLinkFile, iconPath: strings.TrimSuffix(icPath, "/"), isDir: isDir, open: open}
			}
		}
		return mdResolvedLink{}
	}
	if in.style&mdMono != 0 && r.codeFileLink != nil {
		if path, open := r.codeFileLink(in.text); open != nil {
			isDir := strings.HasSuffix(path, "/")
			return mdResolvedLink{kind: mdLinkCodeFile, iconPath: strings.TrimSuffix(path, "/"), isDir: isDir, open: open}
		}
	}
	return mdResolvedLink{}
}

func (r mdView) inlineElWith(ins []mdInline, links []mdResolvedLink, hasLink bool, chipFindCur map[int]int, findWords []string) ui.Element {
	if hasLink {
		c := ui.Current()
		t := r.themeOf(c)
		p := colors(t)
		return ui.RichText(func() {
			for i, in := range ins {
				lk := links[i]
				spans := r.spansFor(in, lk)
				if lk.kind == mdLinkNone {
					ui.Spans(spans)
					continue
				}
				if lk.kind.isChip() {
					// 可点击本地文件/目录/任务号以统一芯片包裹图标与文字：常态轻底色，悬停以柔和蓝底反馈，不画下划线。
					var ic *ui.SVG
					var icCol mygostyle.Color
					switch lk.kind {
					case mdLinkTask:
						ic, icCol = iconTasks, t.Accent
					default:
						ic, icCol = fileIcon(t, lk.iconPath)
						if lk.isDir {
							ic, icCol = dirIcon(t, lk.iconPath)
						}
					}
					chip := ui.Row().Style(
						mygostyle.Padding(2, 6),
						mygostyle.Margin(0, 2),
						mygostyle.Gap(4),
						mygostyle.Radius(rSmall),
						mygostyle.Align(mygostyle.Center),
						mygostyle.BaselineShift(-2),
						mygostyle.MaxWidth(mygostyle.Percent(100)),
						mygostyle.Background(p.inlineCodeBg),
						mygostyle.Hover(mygostyle.Background(p.inlineFileBg)),
						hoverColorTransition,
						mygostyle.Cursor(mygostyle.CursorPointer),
					).Role(ui.RoleLink).Label(in.text)
					if lk.open != nil {
						chip.OnClick(lk.open)
					}
					chip.Children(func() {
						ui.Icon(ic).Style(
							mygostyle.FontSize(r.textSize()*0.95),
							mygostyle.TextColor(icCol),
							mygostyle.NoShrink(true),
						).AccessHidden(true)
						txtEl := ui.Text(in.text).Style(
							mygostyle.Font(monoFont),
							mygostyle.FontSize(r.textSize()*0.85),
							mygostyle.TextColor(p.sky),
							mygostyle.SingleLine(true),
							mygostyle.Shrink(1),
							mygostyle.MinWidth(0),
						)
						if in.style&mdBold != 0 {
							txtEl.Style(mygostyle.FontWeight(mygostyle.Weight(fwBold)))
						}
						if in.style&mdItalic != 0 {
							txtEl.Style(mygostyle.Italic(true))
						}
						if in.style&mdStrike != 0 {
							txtEl.Style(mygostyle.Strikethrough(true))
						}
						if curIdx, ok := chipFindCur[i]; ok && len(findWords) > 0 {
							terms := slices.Clone(findWords)
							cIdx := curIdx
							txtEl.HighlightText(&ui.TextHighlight{
								Terms:        func() []string { return terms },
								Current:      func() int { return cIdx },
								Color:        p.mark,
								CurrentColor: p.markOn,
							})
						} else if len(r.words) > 0 {
							var terms []string
							for _, w := range r.words {
								if w != "" {
									terms = append(terms, w)
								}
							}
							if len(terms) > 0 {
								txtEl.HighlightText(&ui.TextHighlight{
									Terms:   func() []string { return terms },
									Current: func() int { return -1 },
									Color:   p.mark,
								})
							}
						}
					})
					continue
				}
				// 网页/Wiki 链接同样以悬停柔和底色替代下划线反馈。
				for _, sp := range spans {
					el := ui.Link(sp.Text, lk.url).Label(in.text).Style(
						sp.Style,
						mygostyle.Padding(2, 4),
						mygostyle.Radius(rSmall),
						mygostyle.Hover(mygostyle.Underline(false), mygostyle.Background(p.tint)),
					)
					if lk.open != nil {
						el.OnClick(lk.open)
					}
				}
				if lk.kind == mdLinkWeb {
					ui.Icon(iconOpen).Style(
						mygostyle.FontSize(r.small()),
						mygostyle.TextColor(t.Accent),
						mygostyle.Margin(0, 2, 0, 2),
						mygostyle.BaselineShift(-2),
					).AccessHidden(true)
				}
			}
		})
	}
	var spans []ui.Span
	for i, in := range ins {
		spans = append(spans, r.spansFor(in, links[i])...)
	}
	return ui.Spans(spans)
}

func (r mdView) inlineSpan(in mdInline) ui.Span {
	return r.inlineSpanFor(in, r.resolveInlineLink(in))
}

func (r mdView) inlineSpanFor(in mdInline, lk mdResolvedLink) ui.Span {
	c := ui.Current()
	t := r.themeOf(c)
	p := colors(t)
	var attrs []mygostyle.Attr
	if in.style&mdBold != 0 {
		attrs = append(attrs, mygostyle.FontWeight(mygostyle.Weight(fwBold)))
	}
	if in.style&mdItalic != 0 {
		attrs = append(attrs, mygostyle.Italic(true))
	}
	if in.style&mdStrike != 0 {
		attrs = append(attrs, mygostyle.Strikethrough(true))
	}
	switch lk.kind {
	case mdLinkFile, mdLinkCodeFile, mdLinkTask:
		// 可点击文件/任务芯片统一带轻底色与等宽蓝字，与无底色的普通行内代码清晰区分。
		attrs = append(attrs,
			mygostyle.Font(monoFont),
			mygostyle.FontSize(r.textSize()*0.85),
			mygostyle.TextColor(p.sky),
			mygostyle.Background(p.inlineCodeBg),
			mygostyle.Padding(2, 4),
			mygostyle.Margin(0, 2),
			mygostyle.Radius(rSmall),
		)
	case mdLinkWeb, mdLinkWiki:
		if in.style&(mdMono|mdKbd) != 0 {
			attrs = append(attrs,
				mygostyle.Font(monoFont),
				mygostyle.FontSize(r.textSize()*0.85),
			)
		}
		attrs = append(attrs, mygostyle.TextColor(t.Accent))
	default:
		switch {
		case in.style&mdMono != 0:
			// 普通行内代码不可点击，去底色仅保留等宽与柔和前景色，避免与可点击文件芯片抢视觉。
			attrs = append(attrs,
				mygostyle.Font(monoFont),
				mygostyle.FontSize(r.textSize()*0.85),
				mygostyle.TextColor(p.inlineCodeFg),
			)
		case in.style&mdKbd != 0:
			// <kbd> 键帽仍保留轻胶囊底色。
			attrs = append(attrs,
				mygostyle.Font(monoFont),
				mygostyle.FontSize(r.textSize()*0.85),
				mygostyle.TextColor(p.inlineCodeFg),
				mygostyle.Background(p.inlineCodeBg),
				mygostyle.Padding(2, 4),
				mygostyle.Margin(0, 2),
				mygostyle.Radius(rSmall),
			)
		case in.style&mdSup != 0:
			attrs = append(attrs, mygostyle.FontSize(r.textSize()*0.75))
		case in.style&mdSmall != 0:
			attrs = append(attrs, mygostyle.FontSize(r.textSize()*0.9))
		}
	}
	return ui.Span{Style: mygostyle.Of(attrs...)}
}

func (r mdView) spans(in mdInline) []ui.Span {
	return r.spansFor(in, r.resolveInlineLink(in))
}

func (r mdView) spansFor(in mdInline, lk mdResolvedLink) []ui.Span {
	base := r.inlineSpanFor(in, lk)
	if r.mentions == nil || lk.kind != mdLinkNone || in.url != "" || in.style&(mdMono|mdKbd) != 0 || !strings.ContainsAny(in.text, "@＠") {
		base.Text = in.text
		return []ui.Span{base}
	}
	return discMentionSpans(in.text, base, r.mentions)
}

func webURL(u string) bool {
	return strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://")
}

func codeBackground(t *ui.Theme) mygostyle.Color {
	return colors(t).code
}

// maxHighlightCodeBytes 避免超大粘贴日志在解析阶段阻塞界面线程。
const maxHighlightCodeBytes = 256 << 10

func newCodeBlock(code, lang string) mdBlock {
	return mdBlock{
		kind:       mdCode,
		code:       code,
		lang:       lang,
		codeTokens: tokenizeMarkdownCode(code, lang),
	}
}

// codeLanguage 按代码围栏语言名查找编辑器词法器，兼容 "ts:app.ts"、"go,linenos" 这类带后缀写法。
func codeLanguage(lang string) *editor.Language {
	lang = strings.TrimSpace(lang)
	if lang == "" {
		return nil
	}
	if l := editor.LanguageNamed(lang); l != nil {
		return l
	}
	if i := strings.IndexAny(lang, ":,{ "); i > 0 {
		return editor.LanguageNamed(lang[:i])
	}
	return nil
}

// tokenizeMarkdownCode 在解析阶段按行执行词法分析，跨行保留状态（如多行注释与模板串），
// 返回相对 code 的字节区间供每帧渲染直接复用。
func tokenizeMarkdownCode(code, lang string) []mdCodeToken {
	if code == "" || lang == "" || strings.EqualFold(lang, "mermaid") || len(code) > maxHighlightCodeBytes {
		return nil
	}
	language := codeLanguage(lang)
	if language == nil || language.Tokenizer == nil {
		return nil
	}
	var out []mdCodeToken
	var state uint64
	var scratch []editor.Token
	for off := 0; off <= len(code); {
		nl := strings.IndexByte(code[off:], '\n')
		var line string
		if nl < 0 {
			line = code[off:]
		} else {
			line = code[off : off+nl]
		}
		scratch, state = language.Tokenizer.Tokenize(line, state, scratch[:0])
		prev := 0
		for _, tok := range scratch {
			end := min(max(tok.End, prev), len(line))
			if tok.Kind != editor.TokenText && end > prev {
				out = append(out, mdCodeToken{start: off + prev, end: off + end, kind: tok.Kind})
			}
			prev = end
		}
		if nl < 0 {
			break
		}
		off += nl + 1
	}
	return out
}

// codeContent 渲染代码块正文：将预计算的词法高亮前景色与搜索/查找命中背景色精确合并，
// 保证跨词法边界的搜索词（如 "call.method"）也能完整命中并高亮。
func (r mdView) codeContent(b mdBlock) {
	c := ui.Current()
	t := r.themeOf(c)
	p := colors(t)
	var marks [][2]int
	from := 0
	curMark := -1
	if r.find != nil {
		from = r.find.total
		marks = markRanges(b.code, r.find.words())
		r.find.total += len(marks)
		if r.find.cur >= from && r.find.cur < from+len(marks) {
			curMark = r.find.cur - from
		}
	} else {
		marks = markRanges(b.code, r.words)
	}

	var el ui.Element
	if len(b.codeTokens) == 0 && len(marks) == 0 {
		el = ui.Text(b.code)
	} else {
		var edTheme *editor.Theme
		if len(b.codeTokens) > 0 {
			edTheme = editorTheme(t.Dark)
		}
		spans := buildCodeSpans(b.code, b.codeTokens, marks, curMark, edTheme, p.mark, p.markOn)
		el = ui.Spans(spans)
	}
	el.Style(mygostyle.Font(monoFont), mygostyle.FontSize(r.mono()), mygostyle.LineHeight(1.45), mygostyle.NoWrap(true))
	if r.find != nil {
		r.find.reveal(el, from)
	}
}

func buildCodeSpans(code string, tokens []mdCodeToken, marks [][2]int, curMark int, edTheme *editor.Theme, markBg, markOnBg mygostyle.Color) []ui.Span {
	if code == "" {
		return nil
	}
	spans := make([]ui.Span, 0, len(tokens)+len(marks)+1)
	var lastStart int
	var lastFg, lastBg mygostyle.Color
	pos, ti, mi := 0, 0, 0
	for pos < len(code) {
		for ti < len(tokens) && tokens[ti].end <= pos {
			ti++
		}
		for mi < len(marks) && marks[mi][1] <= pos {
			mi++
		}
		next := len(code)
		var fg, bg mygostyle.Color
		if ti < len(tokens) {
			if tokens[ti].start > pos {
				next = min(next, tokens[ti].start)
			} else {
				next = min(next, tokens[ti].end)
				if edTheme != nil {
					fg = edTheme.TokenColor(tokens[ti].kind)
				}
			}
		}
		if mi < len(marks) {
			if marks[mi][0] > pos {
				next = min(next, marks[mi][0])
			} else {
				next = min(next, marks[mi][1])
				bg = markBg
				if mi == curMark {
					bg = markOnBg
				}
			}
		}
		if k := len(spans) - 1; k >= 0 && lastFg == fg && lastBg == bg {
			spans[k].Text = code[lastStart:next]
		} else {
			lastStart = pos
			lastFg, lastBg = fg, bg
			var attrs []mygostyle.Attr
			if fg != (mygostyle.Color{}) {
				attrs = append(attrs, mygostyle.TextColor(fg))
			}
			if bg != (mygostyle.Color{}) {
				attrs = append(attrs, mygostyle.Background(bg))
			}
			spans = append(spans, ui.Span{Text: code[pos:next], Style: mygostyle.Of(attrs...)})
		}
		pos = next
	}
	return spans
}
