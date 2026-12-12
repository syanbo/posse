package app

import (
	"cmp"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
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
	text  string
	style mdStyle
	url   string
	img   *mdImg // 图片（文件预览）：text 为空，url 是包着它的链接
}

type mdCodeToken struct {
	start, end int // 相对 mdBlock.code 的字节范围
	kind       editor.TokenKind
}

type mdBlock struct {
	kind        mdKind
	level       int        // 标题级别
	inlines     []mdInline // 段落和标题
	code        string     // 代码块
	lang        string     // 代码块的语言（围栏后面写的）
	codeTokens  []mdCodeToken
	blocks      []mdBlock // 引用的内容
	alert       mdLiveAlert
	alertTitle  string
	alertInline bool
	items       []mdItem // 列表项
	ordered     bool
	start       int
	rows        [][][]mdInline // 表格，第一行是表头
	align       []mygostyle.Alignment
	size        *mdTableSize // 表格量好的列宽，块复制时共用
	meta        []mdField    // 文件开头的 YAML 头部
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
				if c.Level >= 2 {
					walk(c, st|mdBold, url)
				} else {
					walk(c, st|mdItalic, url)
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
	words    []string
	depth    int                 // 列表嵌套层数
	find     *docFind            // 文件预览的查找栏：命中按搭界面的顺序编号，当前那个换深底色、滚进视野
	size     float32             // 正文字号（编辑器字号），0 跟界面字号；标题、代码按它的倍数
	text     float32             // 当前这段文字的字号（标题里是标题字号），行内代码这类按它的倍数；0 是正文
	wiki     func(target string) // 点 [[名字]] 时打开它；为空时只上色、点不了
	fileLink func(string) func() // 文件阅读区可接管文档里的相对路径。
	imgs     *mdImages           // 文件预览载入图片；为空时图片只显示说明文字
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

// page 搭一串块，块与块之间照 GitHub：一般空 16，标题上面和分割线上下空 24；不看源文件里的空行。
func (r mdView) page(bs []mdBlock) {
	for i, b := range bs {
		if i > 0 {
			gap := r.gapEm(16)
			if b.kind == mdHeading || b.kind == mdRule || bs[i-1].kind == mdRule {
				gap = r.gapEm(24)
			}
			// TODO(mygo 1.0): .Height(gap) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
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
	t := c.Theme()
	switch b.kind {
	case mdPara:
		if hasImage([]mdBlock{b}) {
			r.media(b)
			return
		}
		// TODO(mygo 1.0): .FontSize(r.body()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .LineHeight(r.lead()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.LineHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		e := r.inline(b.inlines).Style(mygostyle.FontSize(r.body()), mygostyle.LineHeight(r.lead()))
		if b.textAlign != 0 {
			// TODO(mygo 1.0): .TextAlign is an attribute now: put s.TextAlign(…) in the element's Style, given a signal or a function of the state
			e.TextAlign(b.textAlign)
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
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if b.alert != alertNone {
			ac := alertColor(t, b.alert)
			// TODO(mygo 1.0): .Background(soft(t, ac)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().Style(mygostyle.Align(mygostyle.Stretch), mygostyle.Radius(rRow), mygostyle.Background(soft(t, ac)), mygostyle.Overflow(mygostyle.Clip)).Children(func() {
				// TODO(mygo 1.0): .Width(r.em(4)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Background(ac) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(mygostyle.Width(r.em(4)), mygostyle.NoShrink(true), mygostyle.Background(ac))
				// TODO(mygo 1.0): .Padding(r.gapEm(8)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.Padding(r.gapEm(8), r.gapEm(12), r.gapEm(8), r.gapEm(12)), mygostyle.TextColor(mygostyle.Palette.Text)).Children(func() {
					// TODO(mygo 1.0): .FontSize(r.body()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .LineHeight(r.lead()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.LineHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .TextColor(ac) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					r.inline([]mdInline{{text: b.alertTitle}}).Style(mygostyle.FontSize(r.body()), mygostyle.FontWeight(mygostyle.Weight(fwBold)), mygostyle.LineHeight(r.lead()), mygostyle.TextColor(ac))
					if len(b.blocks) > 0 {
						if !b.alertInline {
							// TODO(mygo 1.0): .Height(r.gapEm(16)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().Style(mygostyle.Height(r.gapEm(16)), mygostyle.NoShrink(true))
						}
						r.page(b.blocks)
					}
				})
			})
			return
		}
		// 左边一条 .25em 的竖线，内容隔 1em、用次要色
		// TODO(mygo 1.0): .Gap(r.gapEm(16)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Gap(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(mygostyle.Align(mygostyle.Stretch), mygostyle.Gap(r.gapEm(16))).Children(func() {
			// TODO(mygo 1.0): .Width(r.em(4)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): .Background(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Box().Style(mygostyle.Width(r.em(4)), mygostyle.NoShrink(true), mygostyle.Background(colors(t).line))
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.TextColor(mygostyle.Palette.TextMuted)).Children(func() { r.page(b.blocks) })
		})
	case mdList:
		r.list(b)
	case mdMeta:
		// 照 Writer 的属性面板：左边一列键用次要色，右边是值，都比正文小一号
		ui.Column().Style(mygostyle.Gap(6)).Children(func() {
			for _, f := range b.meta {
				ui.Row().Style(mygostyle.Gap(16), mygostyle.Align(mygostyle.Start)).Children(func() {
					// TODO(mygo 1.0): .FontSize(r.small()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .Width(r.gapEm(146)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): .Padding(float32(f.depth) * treeIndent) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					r.inline([]mdInline{{text: f.key}}).Style(mygostyle.FontSize(r.small()), mygostyle.LineHeight(1.5), mygostyle.TextColor(mygostyle.Palette.TextMuted), mygostyle.Width(r.gapEm(146)), mygostyle.NoShrink(true), mygostyle.Padding(0, 0, 0, float32(f.depth)*treeIndent))
					// TODO(mygo 1.0): .FontSize(r.small()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					r.inline([]mdInline{{text: f.value}}).Style(mygostyle.FontSize(r.small()), mygostyle.LineHeight(1.5), mygostyle.Grow(1), mygostyle.Shrink(1))
				})
			}
		})
	case mdRule:
		// GitHub 的分割线是一条 .25em 高的色带
		// TODO(mygo 1.0): .Height(r.em(4)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .Background(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Box().Style(mygostyle.Height(r.em(4)), mygostyle.NoShrink(true), mygostyle.Background(colors(t).line))
	case mdTable:
		r.table(b)
	}
}

// headingBlock 搭标题：行高 1.25，一二级下面有一条细线、和字隔 .3em，六级用次要色。
func (r mdView) headingBlock(b mdBlock) {
	c := ui.Current()
	t := c.Theme()
	size := r.heading(b.level)
	box := ui.Column()
	if b.level <= 2 {
		// TODO(mygo 1.0): .BorderColor is an attribute now: put s.BorderColor(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .BorderWidth is an attribute now: put s.BorderWidth(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
		box.Padding(0, 0, float32(math.Round(float64(size*0.3))), 0).BorderWidth(0, 0, hairline, 0).BorderColor(colors(t).line)
	}
	if b.level == 6 {
		// TODO(mygo 1.0): .TextColor is an attribute now: put s.TextColor(…) in the element's Style, given a signal or a function of the state
		box.TextColor(mygostyle.Palette.TextMuted)
	}
	r.text = size
	box.Children(func() {
		if hasImage([]mdBlock{b}) {
			r.media(b)
			return
		}
		// TODO(mygo 1.0): .FontSize(size) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		e := r.inline(b.inlines).Style(mygostyle.FontSize(size), mygostyle.FontWeight(mygostyle.Weight(fwBold)), mygostyle.LineHeight(1.25))
		if b.textAlign != 0 {
			// TODO(mygo 1.0): .TextAlign is an attribute now: put s.TextAlign(…) in the element's Style, given a signal or a function of the state
			e.TextAlign(b.textAlign)
		}
	})
}

// codeBlock 搭代码块：内边距 16、行高 1.45，不折行、放不下左右滚（目录树、对齐的注释折行后列就乱了）。
// 复制按钮照 GitHub 悬停时浮在右上角；mermaid 代码块画成图，按钮多一个源码和图的切换。
func (r mdView) codeBlock(b mdBlock) {
	c := ui.Current()
	t := c.Theme()
	var d *diagram.Diagram
	if strings.EqualFold(b.lang, "mermaid") {
		d = diagramOf(b.code)
	}
	drawn := d != nil && d.Err == ""
	pad := r.gapEm(16)
	// TODO(mygo 1.0): .Background(codeBackground(t)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	box := ui.Column().Style(mygostyle.Radius(rRow), mygostyle.Background(codeBackground(t)), mygostyle.Overflow(mygostyle.Clip))
	box.Children(func() {
		// TODO(mygo 1.0): this switch runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		switch {
		case drawn && !mermaidSource[b.code]:
			diagramView(d)
		default:
			if d != nil && d.Err != "" {
				// TODO(mygo 1.0): .FontSize(r.small()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Padding(pad) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Text(L().MarkdownDiagramFailed(errtext.Message(d.Err))).Style(mygostyle.FontSize(r.small()), mygostyle.TextColor(mygostyle.Palette.Danger), mygostyle.Padding(pad, pad, 0, pad))
			}
			ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX)).Children(func() {
				// TODO(mygo 1.0): .Padding(pad) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(mygostyle.Padding(pad)).Children(func() {
					r.codeContent(b)
				})
			})
		}
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if !box.Hovered() {
			return
		}
		// TODO(mygo 1.0): .Top(r.gapEm(8)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Top(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .Right(r.gapEm(8)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Right(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .Background(colors(t).card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Top(r.gapEm(8)), mygostyle.Right(r.gapEm(8)), mygostyle.Gap(2), mygostyle.Padding(2), mygostyle.Radius(rRow), mygostyle.Background(colors(t).card), mygostyle.BorderWidth(hairline), mygostyle.BorderColor(colors(t).line)).Children(func() {
			if drawn {
				icon, label := iconCode, L().FilesViewSource()
				if mermaidSource[b.code] {
					icon, label = iconEye, L().MarkdownViewDiagram()
				}
				// TODO(mygo 1.0): this handler changes mermaidSource[b.code], which the view now reads once: keep it in a signal (ui.NewSignal) and give the elements showing it the signal or a function
				// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
				pressable(iconButtonSized(icon, label, compactBox(), smallIcon())).OnClick(func() {
					mermaidSource[b.code] = !mermaidSource[b.code]
				})
			}
			// TODO(mygo 1.0): iconButtonSized no longer takes a context: give the key to the element it makes with .Key
			pressable(iconButtonSized(iconCopy, L().MarkdownCopyCode(), compactBox(), smallIcon())).OnClick(func() {
				c.WriteClipboard(b.code)
			})
		})
	})
}

// list 搭列表：标记在左边 2em 宽的一栏里、贴着正文，项与项隔 .25em；嵌套的有序列表照 GitHub 换成罗马数字、再换成字母。
func (r mdView) list(b mdBlock) {
	width := r.gapEm(32)
	if b.ordered {
		// 序号长了（100.、xviii.）栏放宽，不压到正文上；等宽数字约 0.6 个字宽
		n := 0
		for i := range b.items {
			n = max(n, len(listNumber(b.start+i, r.depth))+1)
		}
		width = max(width, float32(math.Ceil(float64(float32(n)*r.body()*0.6)))+r.gapEm(6))
	}
	inner := r
	inner.depth++
	// TODO(mygo 1.0): .Gap(r.gapEm(4)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Gap(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Style(mygostyle.Gap(r.gapEm(4))).Children(func() {
		for i, it := range b.items {
			ui.Row().Style(mygostyle.Align(mygostyle.Start)).Children(func() {
				if !b.ordered && it.check == 0 {
					listDot(width, r.body(), r.lead(), r.depth)
					inner.item(it.blocks)
					return
				}
				if it.check != 0 {
					listCheckbox(width, r.body(), r.lead(), it.check == 2)
					inner.item(it.blocks)
					return
				}
				marker := listNumber(b.start+i, r.depth) + "."
				// TODO(mygo 1.0): .FontSize(r.body()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .LineHeight(r.lead()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.LineHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Width(width) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Width(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Padding(r.gapEm(6)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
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
func listCheckbox(width, size, lead float32, checked bool) {
	c := ui.Current()
	t := c.Theme()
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
// 第一次搭的时候量一次，存在块上；换了字号、字重（key）再重量。
type mdTableSize struct {
	min, max []float32
	key      [2]float32
}

// table 搭表格。横向滚动容器给内容的宽度没有上限，表格会按最宽排、长句不再折行，
// 所以列宽自己定：量出每列不折行的宽度和最长的拆不开的词，拿上一帧量到的容器宽度当基准，
// 放得下就按内容宽排；长句折行能放下的，按各列能收缩的余地分掉差额，刚好铺满；
// 连拆不开的词都放不下的，长句的列最宽 360、短的按内容，整张左右滚。
func (r mdView) table(b mdBlock) {
	c := ui.Current()
	cols := 0
	for _, row := range b.rows {
		cols = max(cols, len(row))
	}
	size := b.size
	if key := [2]float32{r.body(), float32(fwBold)}; size.min == nil || size.key != key {
		r.measure(b, cols)
		size.key = key
	}
	var sumMin, sumMax float32 = 2, 2 // 外框
	for i := range cols {
		sumMin += size.min[i]
		sumMax += size.max[i]
	}
	scroll := ui.ScrollView().Style(mygostyle.Direction(mygostyle.Horizontal), mygostyle.Overflow(mygostyle.ScrollX))
	avail := scroll.LayoutBounds().W
	tracks := make([]mygostyle.Track, cols)
	wide := false
	switch {
	case avail > 0 && sumMax <= avail:
		for i := range tracks {
			tracks[i] = mygostyle.FitContent()
		}
	case avail > 0 && sumMin <= avail:
		for i := range tracks {
			w := size.min[i] + (avail-sumMin)*(size.max[i]-size.min[i])/(sumMax-sumMin)
			tracks[i] = mygostyle.Fixed(w)
		}
	default:
		// 第一帧还不知道容器宽，也先按这样排：放得下的表格和按内容排一样，宽的不会先按最宽闪一下
		wide = avail > 0
		for i := range tracks {
			tracks[i] = mygostyle.Fixed(max(size.min[i], min(size.max[i], 360)))
		}
	}
	if wide {
		// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
		scroll.Padding(0, 0, 12, 0) // 滚动条画在表格下面，不压着最后一行
	}
	scroll.Children(func() {
		// TODO(mygo 1.0): .BorderColor(colors(c.Theme()).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		// TODO(mygo 1.0): .ColumnTracks is an attribute now: put s.Columns(…) in the element's Style, given a signal or a function of the state
		ui.Box().ColumnTracks(tracks...).Style(mygostyle.BorderWidth(hairline), mygostyle.BorderColor(colors(c.Theme()).line)).
			Children(func() { r.cells(b, cols) })
	})
}

// measure 量表格每列的最小宽和最大宽。最小宽按空格和每个汉字拆开量，和文字排版的断行处一致；
// 汉字都一样宽，每种样式只量一个。
func (r mdView) measure(b mdBlock, cols int) {
	c := ui.Current()
	size := b.size
	size.min, size.max = make([]float32, cols), make([]float32, cols)
	cjk := map[ui.Span]float32{}
	for ri, row := range b.rows {
		for ci, cell := range row {
			spans := r.cellSpans(cell, ri == 0)
			// TODO(mygo 1.0): c.MeasureText is gone: lay the text out with ui.ShapeText, or its spans with ui.ShapeRichText, and read its Width and Height
			w, _ := c.MeasureText(0, spans...)
			size.max[ci] = max(size.max[ci], w+r.cellPad())
			for _, sp := range spans {
				for _, word := range strings.Fields(sp.Text) {
					var run []rune
					flush := func() {
						if len(run) > 0 {
							sp.Text = string(run)
							w, _ := c.MeasureText(0, sp)
							size.min[ci] = max(size.min[ci], w+r.cellPad())
							run = run[:0]
						}
					}
					for _, ch := range word {
						if !wideRune(ch) {
							run = append(run, ch)
							continue
						}
						flush()
						key := sp
						key.Text = ""
						w, ok := cjk[key]
						if !ok {
							sp.Text = string(rune(0x4E2D)) // 「中」：量一个全角字的宽度
							w, _ = c.MeasureText(0, sp)
							cjk[key] = w
						}
						size.min[ci] = max(size.min[ci], w+r.cellPad())
					}
					flush()
				}
			}
		}
	}
}

// cellSpans 是格子里的文字按搭界面时的字号和字重摆出来的 spans，量宽度用；搜索词的底色不影响宽度，不带。
func (r mdView) cellSpans(cell []mdInline, header bool) []ui.Span {
	r.words, r.find = nil, nil
	var spans []ui.Span
	for _, in := range cell {
		for _, sp := range r.spans(in) {
			if sp.Size == 0 {
				sp.Size = r.body()
			}
			if header && sp.Weight == 0 {
				sp.Weight = fwBold
			}
			spans = append(spans, sp)
		}
	}
	return spans
}

// wideRune 是排版时前后都能断行的全角字：汉字、假名、谚文和全角标点。
func wideRune(ch rune) bool {
	return unicode.Is(unicode.Han, ch) || unicode.Is(unicode.Hiragana, ch) || unicode.Is(unicode.Katakana, ch) ||
		unicode.Is(unicode.Hangul, ch) || ch >= 0x3000 && ch <= 0x303F || ch >= 0xFF00 && ch <= 0xFF60
}

// cells 搭表格的格子：照 GitHub 每格四边都有线，表头加粗，表体的偶数行垫底色。
func (r mdView) cells(b mdBlock, cols int) {
	c := ui.Current()
	t := c.Theme()
	for ri, row := range b.rows {
		for ci := range cols {
			var cell []mdInline
			if ci < len(row) {
				cell = row[ci]
			}
			// TODO(mygo 1.0): .Padding(r.cellPadY()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): .BorderColor(colors(t).line) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): .BorderWidth(cellEdge(ci < cols-1)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderWidth(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			box := ui.Box().Style(mygostyle.Padding(r.cellPadY(), r.cellPadX()), mygostyle.BorderColor(colors(t).line), mygostyle.BorderWidth(0, cellEdge(ci < cols-1), cellEdge(ri < len(b.rows)-1), 0))
			if stripe(ri, true) {
				// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
				box.Background(codeBackground(t))
			}
			box.Children(func() {
				// TODO(mygo 1.0): .FontSize(r.body()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.FontSize(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .LineHeight(r.lead()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.LineHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				e := r.inline(cell).Style(mygostyle.FontSize(r.body()), mygostyle.LineHeight(r.lead()))
				if ri == 0 {
					// TODO(mygo 1.0): .FontWeight is an attribute now: put s.FontWeight(…) in the element's Style, given a signal or a function of the state
					e.FontWeight(fwBold)
				}
				if ci < len(b.align) && b.align[ci] != 0 {
					// TODO(mygo 1.0): .TextAlign is an attribute now: put s.TextAlign(…) in the element's Style, given a signal or a function of the state
					e.TextAlign(b.align[ci])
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
				// TODO(mygo 1.0): .Height(r.gapEm(16)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(mygostyle.Height(r.gapEm(16)), mygostyle.NoShrink(true))
			}
			r.block(b)
		}
	})
}

// inline 把一段行内内容搭成一个段落。
func (r mdView) inline(ins []mdInline) ui.Element {
	if r.find != nil {
		from := r.find.total
		return r.find.reveal(r.inlineEl(ins), from)
	}
	return r.inlineEl(ins)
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

func (r mdView) inlineEl(ins []mdInline) ui.Element {
	for _, in := range ins {
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if webURL(in.url) || r.localLink(in.url) != nil {
			return ui.RichText(func() {
				for _, in := range ins {
					spans := r.spans(in)
					open := r.localLink(in.url)
					if open == nil && !webURL(in.url) {
						ui.Spans(spans)
						continue
					}
					url := in.url
					if open != nil {
						url = "" // 本地链接交给当前阅读器处理。
					}
					link := ui.Link("", url).Label(in.text).Style(mygostyle.Underline(true))
					link.Children(func() { ui.Spans(spans) })
					// TODO(mygo 1.0): Clicked() is gone: run the code in .OnClick(func() { … })
					if open != nil && link.Clicked() {
						open()
					}
				}
			})
		}
	}
	var spans []ui.Span
	for _, in := range ins {
		spans = append(spans, r.spans(in)...)
	}
	return ui.Spans(spans)
}

func (r mdView) spans(in mdInline) []ui.Span {
	c := ui.Current()
	t := c.Theme()
	base := ui.Span{}
	if in.style&mdBold != 0 {
		base.Weight = fwBold
	}
	if in.style&mdItalic != 0 {
		base.Italic = true
	}
	if in.style&mdStrike != 0 {
		base.Strikethrough = true
	}
	switch {
	case in.style&mdMono != 0, in.style&mdKbd != 0:
		// <kbd> 在 GitHub 是 11px 带边框的键帽，span 画不了边框，按行内代码画，不然太小认不出
		// 圆角让底色只包住字、比字略宽，不铺满行高：几段代码挨着时不连成竖条
		base.Font, base.Size, base.Background, base.Radius = monoFont, r.textSize()*0.85, codeBackground(t), rRow
	case in.style&mdSup != 0:
		base.Size = r.textSize() * 0.75
	case in.style&mdSmall != 0:
		base.Size = r.textSize() * 0.9
	}
	// 下划线由可点击的 Link 绘制。
	if in.url != "" {
		base.Color = mygostyle.Palette.Accent
	}
	return r.marked(in.text, base)
}

// marked 把 text 里的命中铺上底色；有查找栏时顺带给命中编号，当前那个用深一点的底。
func (r mdView) marked(text string, base ui.Span) []ui.Span {
	c := ui.Current()
	p := colors(c.Theme())
	if r.find == nil {
		return markSpans(text, markRanges(text, r.words), base, p.mark)
	}
	marks := markRanges(text, r.find.words())
	out := markSpans(text, marks, base, p.mark)
	for i := range marks {
		// markSpans 的结果里命中的段在奇数位置
		if r.find.total == r.find.cur {
			out[2*i+1].Background = p.markOn
		}
		r.find.total++
	}
	return out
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
	t := c.Theme()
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
	// TODO(mygo 1.0): .NoWrap is an attribute now: put s.NoWrap(true) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): .LineHeight is an attribute now: put s.LineHeight(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): .FontSize is an attribute now: put s.FontSize(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): .Font is an attribute now: put s.Font(…) in the element's Style, given a signal or a function of the state
	el.Font(monoFont).FontSize(r.mono()).LineHeight(1.45).NoWrap()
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
		if k := len(spans) - 1; k >= 0 && spans[k].Color == fg && spans[k].Background == bg {
			spans[k].Text = code[lastStart:next]
		} else {
			lastStart = pos
			spans = append(spans, ui.Span{Text: code[pos:next], Style: mygostyle.Of(mygostyle.TextColor(fg), mygostyle.Background(bg))})
		}
		pos = next
	}
	return spans
}
