package app

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/store"
)

func TestWikiLinks(t *testing.T) {
	bs := parseMarkdown("界面偏好见 [[feedback-posse-ui-taste]]，打包见 [[feedback-repackage|重新打包]]，`[[不算]]`。")
	want := []mdInline{
		{text: "界面偏好见 "}, {text: "feedback-posse-ui-taste", url: "wiki:feedback-posse-ui-taste"}, {text: "，打包见 "},
		{text: "重新打包", url: "wiki:feedback-repackage"}, {text: "，"}, {text: "[[不算]]", style: mdMono}, {text: "。"},
	}
	if !reflect.DeepEqual(bs[0].inlines, want) {
		t.Errorf("inlines = %+v", bs[0].inlines)
	}
}

func TestFrontMatter(t *testing.T) {
	src := "---\nname: project-posse-status\ndescription: \"重新打包\"指正式包\nmetadata:\n  type: project\ntags:\n  - a\n  - b\n---\n\n正文\n"
	bs := parseMarkdown(src)
	if len(bs) != 2 || bs[0].kind != mdMeta || bs[1].kind != mdPara {
		t.Fatalf("blocks = %+v", bs)
	}
	want := []mdField{{0, "name", "project-posse-status"}, {0, "description", "\"重新打包\"指正式包"}, {0, "metadata", ""}, {1, "type", "project"}, {0, "tags", "a, b"}}
	if !reflect.DeepEqual(bs[0].meta, want) {
		t.Errorf("meta = %+v", bs[0].meta)
	}
	// 没有收尾的 ---、或者中间不是键值的，照原文交给 goldmark
	for _, src := range []string{"---\nname: x\n\n正文", "---\n\n就是一条分割线\n---\n"} {
		if bs := parseMarkdown(src); len(bs) > 0 && bs[0].kind == mdMeta {
			t.Errorf("%q 不该当头部：%+v", src, bs)
		}
	}
}

func TestParseMarkdown(t *testing.T) {
	src := "## 结论\n\n可以**重写**，见 [文档](https://x.dev) 和 `posse daemon`\n第二行 ~~旧的~~\n\n" +
		"| 项目 | 数据 |\n|---|--:|\n| 内存 | 1.1 GB |\n\n" +
		"1. 终端\n2. 编排\n   - worktree\n\n- [x] 调研\n- [ ] 手机\n\n> 引用\n\n```go\nfunc main() {}\n```\n\n---\n\n<details>\nraw\n</details>"
	bs := parseMarkdown(src)
	kinds := []mdKind{}
	for _, b := range bs {
		kinds = append(kinds, b.kind)
	}
	if want := []mdKind{mdHeading, mdPara, mdTable, mdList, mdList, mdQuote, mdCode, mdRule, mdCode}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	if bs[0].level != 2 || bs[0].inlines[0].text != "结论" {
		t.Errorf("heading = %+v", bs[0])
	}
	want := []mdInline{
		{text: "可以"}, {text: "重写", style: mdBold}, {text: "，见 "}, {text: "文档", url: "https://x.dev"},
		{text: " 和 "}, {text: "posse daemon", style: mdMono}, {text: "\n第二行 "}, {text: "旧的", style: mdStrike},
	}
	if !reflect.DeepEqual(bs[1].inlines, want) {
		t.Errorf("inlines = %+v", bs[1].inlines)
	}
	if tb := bs[2]; len(tb.rows) != 2 || tb.rows[1][1][0].text != "1.1 GB" || tb.align[1] != mygostyle.End {
		t.Errorf("table = %+v", tb)
	}
	if l := bs[3]; !l.ordered || l.start != 1 || len(l.items) != 2 || l.items[1].blocks[1].kind != mdList {
		t.Errorf("ordered list = %+v", l)
	}
	if l := bs[4]; l.items[0].check != 2 || l.items[1].check != 1 || l.items[0].blocks[0].inlines[0].text != "调研" {
		t.Errorf("task list = %+v", l)
	}
	if bs[6].code != "func main() {}" || bs[8].code != "<details>\nraw\n</details>" {
		t.Errorf("code = %q, html = %q", bs[6].code, bs[8].code)
	}
}

func TestMarkRanges(t *testing.T) {
	got := markRanges("Posse 的 posse，posseX", []string{"posse", "os"})
	if want := [][2]int{{0, 5}, {10, 15}, {18, 23}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("markRanges = %v, want %v", got, want)
	}
}

// 表格比正文宽时：长句折行能放下的铺满正文宽，拆不开的代码放不下的按内容宽左右滚，别的列不被压扁
func TestMarkdownTableWidth(t *testing.T) {
	long := "这一格的句子很长很长，要折行才放得下，再多写几个字让它比窗口宽得多，还要再长一些才够"
	fit := parseMarkdown("| 项目 | 说明 |\n|---|---|\n| 内存 | " + long + " |\n")
	wide := parseMarkdown("| 入口 | 写法 |\n|---|---|\n| 私聊 拍照 | `openAlbum(this, multiple(9).compress(true).allowGif(true).cameraInAlbum(false), CHOOSE_REQUEST)` |\n")
	show := func(bs []mdBlock) *ui.Tester {
		tt := newTester(func() {
			ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() { mdView{}.page(bs) })
		}, 400, 400)
		tt.Frame()
		tt.Frame()
		return tt
	}
	tt := show(fit)
	if rl, ok := tt.Find(long); !ok || rl.X+rl.W > 400 || rl.H < 30 {
		t.Fatalf("long cell %+v should wrap inside the window", rl)
	}

	tt = show(wide)
	short, _ := tt.Find("私聊 拍照")
	if short.H > 25 {
		t.Fatalf("short cell squeezed: %+v", short)
	}
	code := "openAlbum(this, multiple(9).compress(true).allowGif(true).cameraInAlbum(false), CHOOSE_REQUEST)"
	before, _ := tt.Find(code)
	if before.H > 3*fsBody*1.5+1 { // 两个空格，最多三行
		t.Fatalf("code cell %+v should wrap only at spaces", before)
	}
	// 整张表比窗口宽，能往左滚
	tt.Scroll(ui.Point{X: 200, Y: 50}, 100, 0)
	tt.Frame()
	if after, _ := tt.Find(code); after.X >= before.X {
		t.Fatalf("table did not scroll: %+v -> %+v", before, after)
	}
}

// mermaid 代码块画好后换成图，可以切回源码；写错的照代码块显示，上面一行报错
func TestMermaidBlock(t *testing.T) {
	good := "flowchart LR\n  A[开始] --> B[结束]"
	bs := parseMarkdown("```mermaid\n" + good + "\n```\n\n```mermaid\nsequenceDiagram\n  A->>B hi\n```\n")
	defer delete(mermaidSource, good)
	tt := newTester(func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() { mdView{}.page(bs) })
	}, 800, 900)
	until(t, tt, "mermaid", func() bool { return !diagramsPending() })
	tt.Frame()
	shows := func(prefix string) bool {
		return slices.ContainsFunc(tt.Texts(), func(s string) bool { return strings.HasPrefix(s, prefix) })
	}
	if shows(good) {
		t.Error("画好的图还显示着源码")
	}
	pic, ok := tt.Find("Mermaid 图")
	if !ok {
		t.Error("没有图")
	}
	if !shows("画不出图：") {
		t.Error("写错的图没有报错")
	}
	// 切换按钮悬停在图上才出来
	tt.MoveTo(ui.Point{X: pic.X + 4, Y: pic.Y + 4})
	tt.Frame()
	if err := tt.Click("查看源码"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !shows(good) || !mermaidSource[good] {
		t.Error("切不到源码")
	}
}

// 一篇文档里的图比缓存上限多时，画完之后再搭界面全部命中，不会互相挤掉、每帧重画
func TestMermaidManyBlocks(t *testing.T) {
	var src strings.Builder
	for i := range diagramCacheMax + 6 {
		fmt.Fprintf(&src, "```mermaid\nflowchart LR\n  A%d --> B%d\n```\n\n", i, i)
	}
	bs := parseMarkdown(src.String())
	tt := newTester(func() {
		ui.ScrollView().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() { mdView{}.page(bs) })
	}, 800, 900)
	until(t, tt, "mermaid", func() bool { return !diagramsPending() })
	tt.Frame()
	if diagramsPending() {
		t.Fatal("画好的图又被重画")
	}
}

func TestMarkdownCodeHighlightAndSearchMerge(t *testing.T) {
	// 1. 常见围栏语言（含 ArkTS/ets、带文件名后缀 ts:app.ts、多行注释、HTML pre/code）都能生成词法高亮
	src := strings.Join([]string{
		"```ets",
		`} else if (call.method == "init") {`,
		`  let appkey = call.argument("appKey") as string`,
		`  /* multi`,
		`     line comment */`,
		`  // 中文注释`,
		"}",
		"```",
		"",
		"```ts:app.ts",
		"const n = 42",
		"```",
		"",
		"```",
		"plain untagged block",
		"```",
		"",
		`<pre><code class="language-go">func hi() string { return "ok" }</code></pre>`,
	}, "\n")
	bs := parseMarkdownDoc(src)
	if len(bs) != 4 {
		t.Fatalf("expected 4 code blocks, got %d: %+v", len(bs), bs)
	}
	etsBlock := bs[0]
	hasKind := func(toks []mdCodeToken, k editor.TokenKind) bool {
		return slices.ContainsFunc(toks, func(tok mdCodeToken) bool { return tok.kind == k })
	}
	for _, want := range []editor.TokenKind{editor.TokenKeyword, editor.TokenString, editor.TokenComment} {
		if !hasKind(etsBlock.codeTokens, want) {
			t.Fatalf("ets block missing token kind %v: %+v", want, etsBlock.codeTokens)
		}
	}
	// 多行注释第二行也必须保持 TokenComment
	line2Start := strings.Index(etsBlock.code, "line comment")
	if !slices.ContainsFunc(etsBlock.codeTokens, func(tok mdCodeToken) bool {
		return tok.kind == editor.TokenComment && tok.start <= line2Start && tok.end >= line2Start+len("line comment")
	}) {
		t.Fatalf("multi-line comment continuation not highlighted: %+v", etsBlock.codeTokens)
	}
	if !hasKind(bs[1].codeTokens, editor.TokenKeyword) || !hasKind(bs[1].codeTokens, editor.TokenNumber) {
		t.Fatalf("ts:app.ts suffix language not tokenized: %+v", bs[1].codeTokens)
	}
	if len(bs[2].codeTokens) != 0 {
		t.Fatalf("untagged block should stay plain, got %+v", bs[2].codeTokens)
	}
	if !hasKind(bs[3].codeTokens, editor.TokenKeyword) || !hasKind(bs[3].codeTokens, editor.TokenString) {
		t.Fatalf("HTML <pre><code class=\"language-go\"> not tokenized: %+v", bs[3].codeTokens)
	}

	// 2. 合并词法前景色与跨词法边界的搜索背景色：不丢字节，同时保留前景色与 mark/markOn 背景色
	lightTheme := posseTheme(false)
	edTheme := editor.DefaultTheme(lightTheme)
	p := colors(lightTheme)
	marks := markRanges(etsBlock.code, []string{"call.method", "appkey"})
	if len(marks) < 2 {
		t.Fatalf("expected >= 2 marks, got %+v", marks)
	}
	spans := buildCodeSpans(etsBlock.code, etsBlock.codeTokens, marks, 1, edTheme, p.mark, p.markOn)
	var rebuilt strings.Builder
	var sawSyntaxOnly, sawMark, sawMarkOn bool
	for _, sp := range spans {
		rebuilt.WriteString(sp.Text)
		res := mygostyle.Resolve(sp.Style)
		if res.TextColor().A > 0 && res.Background().A == 0 {
			sawSyntaxOnly = true
		}
		if res.Background() == p.mark {
			sawMark = true
		}
		if res.Background() == p.markOn {
			sawMarkOn = true
		}
	}
	if rebuilt.String() != etsBlock.code {
		t.Fatalf("rebuilt code mismatch:\ngot:  %q\nwant: %q", rebuilt.String(), etsBlock.code)
	}
	if !sawSyntaxOnly || !sawMark || !sawMarkOn {
		t.Fatalf("expected syntax + mark + markOn spans, got syntax=%v mark=%v markOn=%v", sawSyntaxOnly, sawMark, sawMarkOn)
	}

	// 3. 像素级校验：mdView 渲染的代码块在亮/暗主题下确实画出关键字的彩色像素（不再是纯黑白灰）
	for _, dark := range []bool{false, true} {
		tt := newTester(func() {
			ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Padding(16)).Children(func() {
				mdView{size: 16}.page([]mdBlock{etsBlock})
			})
		}, 760, 260)
		tt.SetScale(2)
		tt.SetDark(dark)
		tt.Frame()
		tt.Frame()
		img := tt.Image()
		b := img.Bounds()
		colored := 0
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				cr, cg, cb, _ := img.At(x, y).RGBA()
				r8, g8, b8 := int(cr>>8), int(cg>>8), int(cb>>8)
				// 饱和色像素（关键字红 / 字符串蓝），区别于黑白灰文字和卡片底色
				if max(r8, max(g8, b8))-min(r8, min(g8, b8)) > 55 {
					colored++
				}
			}
		}
		if colored < 40 {
			t.Fatalf("dark=%v rendered code block lacks syntax-colored pixels: colored=%d", dark, colored)
		}
		if os.Getenv("POSSE_PREVIEW_DIR") != "" {
			suffix := map[bool]string{true: "dark", false: "light"}[dark]
			savePNG(t, tt, "md-code-highlight-"+suffix+".png")
		}
	}
}

func TestMarkdownCalloutParsingAndRender(t *testing.T) {
	src := strings.Join([]string{
		"> [!NOTE]",
		"> 紧跟提示正文",
		"",
		"> [!WARNING]",
		">",
		"> 隔行警告正文",
		"",
		"> 普通引用内容",
	}, "\n")
	bs := parseMarkdownDoc(src)
	if len(bs) != 3 {
		t.Fatalf("blocks = %d, want 3", len(bs))
	}
	if bs[0].kind != mdQuote || bs[0].alert != alertNote || bs[0].alertTitle != "[!NOTE]" || !bs[0].alertInline || len(bs[0].blocks) != 1 {
		t.Fatalf("first block = %+v", bs[0])
	}
	if bs[1].kind != mdQuote || bs[1].alert != alertWarning || bs[1].alertTitle != "[!WARNING]" || bs[1].alertInline || len(bs[1].blocks) != 1 {
		t.Fatalf("second block = %+v", bs[1])
	}
	if bs[2].kind != mdQuote || bs[2].alert != alertNone {
		t.Fatalf("third block should remain plain quote: %+v", bs[2])
	}

	// 渲染预览并校验 Callout 卡片带彩色竖条与淡底像素
	tt := newTester(func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Padding(16)).Children(func() {
			mdView{size: 13}.page(bs[:1])
		})
	}, 640, 140)
	tt.SetScale(2)
	tt.SetDark(true)
	tt.Frame()
	tt.Frame()
	img := tt.Image()
	b := img.Bounds()
	blueAccent := 0
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			cr, cg, cb, _ := img.At(x, y).RGBA()
			r8, g8, b8 := int(cr>>8), int(cg>>8), int(cb>>8)
			if b8 > r8+30 && b8 > g8+10 {
				blueAccent++
			}
		}
	}
	if blueAccent < 200 {
		t.Fatalf("preview callout missing blue accent bar/tint pixels: got %d", blueAccent)
	}
}

func TestMarkdownTableMeasureExactParity(t *testing.T) {
	src := strings.Join([]string{
		"| 指标 | 场景 | 中位 | 峰值 | 状态 | 备注 |",
		"| --- | --- | ---: | ---: | --- | --- |",
		"| phys_footprint | S1 前台空闲 | 246.2 MB | 246.2 MB | OK | trimAfter 2s 震荡 |",
		"| phys_footprint | S2 最小化遮挡 | 129.0 MB | 134.9 MB | OK | DrawWhenOccluded=false |",
		"| unmapped_gpu | S3 长讨论静置 | 82.7 MB | 82.7 MB | WARN | 反复释放与重建 |",
		"| latency_p95 | S4 流式输出 | 1.00 ms | 4.50 ms | OK | |",
		"| allocs_frame | S3 翻页慢帧 | 71604 | 121230 | WARN | `ShapeRichText` 同步排版 |",
		"| my-long-service-name | ***粗斜体*** [docs](https://example.com/a/b) `err_42` | 120\u00A0MB | 👩‍💻 | <kbd>⌘K</kbd> | x<sup>2</sup> |",
	}, "\n")
	bs := parseMarkdownDoc(src)
	if len(bs) != 1 || bs[0].kind != mdTable {
		t.Fatalf("expected single mdTable block, got %+v", bs)
	}
	tbl := bs[0]
	cols := 6

	// 用朴素逐词排版作为基准，验证优化后的 mdView.measure 计算出的 min/max 列宽逐位一致，
	// 并校验字号切换后 mdTableSize.key 失效重算。
	var gotMin, gotMax []float32
	var wantMin, wantMax []float32
	var largerMax []float32
	var keySmall, keyLarge [2]float32
	tt := newTester(func() {
		v := mdView{size: 14}
		v.table(tbl)
		keySmall = tbl.size.key
		gotMin = slices.Clone(tbl.size.min)
		gotMax = slices.Clone(tbl.size.max)

		wantMin, wantMax = make([]float32, cols), make([]float32, cols)
		pad := v.cellPad()
		for ri, row := range tbl.rows {
			header := ri == 0
			attr := withUIFont(mygostyle.FontSize(v.body()))
			if header {
				attr = withUIFont(mygostyle.Of(mygostyle.FontSize(v.body()), mygostyle.FontWeight(mygostyle.Weight(fwBold))))
			}
			for ci, cell := range row {
				if len(cell) == 0 {
					wantMax[ci] = max(wantMax[ci], pad)
					continue
				}
				resolvedCell, resolvedLinks, _ := v.resolveInlineNodes(cell)
				w := ui.ShapeRichText(v.cellSpansFor(resolvedCell, resolvedLinks), attr, 0).Width + v.cellLinksExtraWidth(resolvedLinks)
				wantMax[ci] = max(wantMax[ci], w+pad)
				for _, in := range resolvedCell {
					sp := v.inlineSpan(in)
					for _, word := range strings.Fields(in.text) {
						var run []rune
						flush := func() {
							if len(run) > 0 {
								sp.Text = string(run)
								ww := ui.ShapeRichText([]ui.Span{sp}, attr, 0).Width
								wantMin[ci] = max(wantMin[ci], ww+pad)
								run = run[:0]
							}
						}
						for _, ch := range word {
							if !wideRune(ch) {
								run = append(run, ch)
								continue
							}
							flush()
							sp.Text = string(rune(0x4E2D))
							ww := ui.ShapeRichText([]ui.Span{sp}, attr, 0).Width
							wantMin[ci] = max(wantMin[ci], ww+pad)
						}
						flush()
					}
				}
			}
		}

		vLarge := mdView{size: 20}
		vLarge.table(tbl)
		keyLarge = tbl.size.key
		largerMax = slices.Clone(tbl.size.max)
	}, 800, 400)
	tt.Frame()

	if !reflect.DeepEqual(gotMin, wantMin) {
		t.Fatalf("table min widths mismatch:\ngot:  %v\nwant: %v", gotMin, wantMin)
	}
	if !reflect.DeepEqual(gotMax, wantMax) {
		t.Fatalf("table max widths mismatch:\ngot:  %v\nwant: %v", gotMax, wantMax)
	}
	if keySmall == keyLarge {
		t.Fatalf("expected mdTableSize.key to change across font sizes: %v == %v", keySmall, keyLarge)
	}
	for ci := range cols {
		if largerMax[ci] <= gotMax[ci] {
			t.Fatalf("col %d max width did not grow after font size 14->20: %v -> %v", ci, gotMax[ci], largerMax[ci])
		}
	}
}

func TestDiscExternalCardMarkdownCacheAndTrim(t *testing.T) {
	a := previewApp(t)
	previewDiscussion(a)
	d := a.disc.d
	msg := discMessage{
		ID:   "m_ext_card_cache",
		Seq:  999,
		Kind: "card",
		Card: &store.ExternalCard{
			Title: "报障卡片",
			Body:  "| 服务 | 耗时 | 状态 |\n| --- | ---: | --- |\n| api | 42 ms | OK |\n| worker | 18 ms | OK |",
		},
	}
	d.msgs = append(d.msgs, msg)

	tt := newTester(func() {
		a.discExternalCard(d, msg, msg.Card)
	}, 720, 320)
	tt.Frame()

	first, ok := d.md[msg.ID]
	if !ok || len(first) == 0 || d.mdBody[msg.ID] == "" {
		t.Fatalf("expected external card markdown cached in d.md/d.mdBody, got ok=%v len=%d", ok, len(first))
	}
	origSizePtr := first[0].size
	if origSizePtr == nil || len(origSizePtr.min) == 0 {
		t.Fatalf("expected cached table size measured on first render, got %+v", origSizePtr)
	}

	// 再次渲染复用同一 mdBlock 切片与 mdTableSize 指针，不重复 parseMarkdown 与表格 measure。
	second := d.cachedMarkdown(msg.ID, msg.Card.Body)
	if len(second) != len(first) || second[0].size != origSizePtr {
		t.Fatal("cachedMarkdown did not reuse existing parsed blocks and table size pointer")
	}

	// 窗口裁剪移出该消息后，d.md 与 d.mdBody 同步清理，不残留正文字符串。
	d.msgs = d.msgs[:len(d.msgs)-1]
	d.trim(true)
	if _, exists := d.md[msg.ID]; exists {
		t.Fatal("d.trim did not evict external card from d.md")
	}
	if _, exists := d.mdBody[msg.ID]; exists {
		t.Fatal("d.trim did not evict external card from d.mdBody")
	}
}

func TestMarkdownInlineHighlightAndFileLinks(t *testing.T) {
	// 默认深色主文字已提亮至 #F8F8F6，且行内代码前景色/底色均从当前主题动态派生。
	lt, dt := posseThemePair()
	if got := dt.Text; got != mygostyle.Hex("#F8F8F6") {
		t.Fatalf("default dark text = %+v, want #F8F8F6", got)
	}
	lp, dp := colors(lt), colors(dt)
	if dp.inlineCodeFg == (mygostyle.Color{}) || dp.inlineCodeBg == (mygostyle.Color{}) || dp.inlineFileBg == (mygostyle.Color{}) {
		t.Fatalf("dark inline code palette not derived: %+v", dp)
	}
	if lp.inlineCodeFg == (mygostyle.Color{}) || lp.inlineCodeBg == (mygostyle.Color{}) || lp.inlineFileBg == (mygostyle.Color{}) {
		t.Fatalf("light inline code palette not derived: %+v", lp)
	}
	if dp.inlineCodeFg == dt.Text || dp.inlineCodeBg == dp.code {
		t.Fatalf("dark inline code should differ from body text and block code bg: fg=%+v bg=%+v code=%+v", dp.inlineCodeFg, dp.inlineCodeBg, dp.code)
	}

	var opened []string
	bs := parseMarkdown(strings.Join([]string{
		"任务 `k_d895feba` 改动见 [parked.go](internal/app/parked.go:18)、[`markdown.go`](internal/app/markdown.go:1085)、`internal/media/media.go`、[已删文件](missing.go)、[[未接入]] 与 [PR #412](https://example.com/pr/412)。",
	}, "\n"))

	v := mdView{
		theme: dt,
		size:  14,
		fileLink: func(target string) func() {
			if strings.Contains(target, "missing.go") {
				return nil
			}
			return func() { opened = append(opened, "link:"+target) }
		},
		codeFileLink: func(raw string) (string, func()) {
			if raw == "internal/media/media.go" {
				return "/repo/internal/media/media.go", func() { opened = append(opened, "code:"+raw) }
			}
			return "", nil
		},
	}

	// 验证 resolveInlineLink 精确区分五类行内语义（普通代码 / 显式文件 / 反引号真文件 / 网页外链 / 不可达退化）
	var kinds []mdLinkKind
	for _, in := range bs[0].inlines {
		lk := v.resolveInlineLink(in)
		if lk.kind != mdLinkNone {
			kinds = append(kinds, lk.kind)
		}
		if in.text == "已删文件" || in.text == "未接入" {
			if lk.kind != mdLinkNone {
				t.Fatalf("unresolved link %q should degrade to mdLinkNone, got %v", in.text, lk.kind)
			}
		}
	}
	wantKinds := []mdLinkKind{mdLinkFile, mdLinkFile, mdLinkCodeFile, mdLinkWeb}
	if !slices.Equal(kinds, wantKinds) {
		t.Fatalf("resolved link kinds = %v, want %v", kinds, wantKinds)
	}

	// 离屏渲染并点击显式文件链接、套反引号的文件链接及反引号真路径，校验均可触发回调
	tt := newTester(func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Background(dt.Background), mygostyle.TextColor(dt.Text), mygostyle.Padding(16)).Children(func() {
			v.page(bs)
		})
	}, 720, 220)
	tt.SetScale(2)
	tt.SetDark(true)
	tt.Frame()

	if os.Getenv("POSSE_PREVIEW_DIR") != "" {
		demo := parseMarkdown(strings.Join([]string{
			"已将本次「对话视图后台任务（/tasks）展示」改动派发给 **agy Carbon high** 做只读代码审查：",
			"",
			"- 任务：`k_d895feba`（终端 `t_8c702d90`，模型 `antigravity:gemini-4-carbon/high`）",
			"- 审查范围：桌面 `chatTasksBar` UI 与双语目录，详见 [PR #412 审查清单](https://github.com/egoist/posse/pull/412)",
			"- 彻底还原（3 个）：`internal/media/media.go`、`internal/app/app.go`、`internal/app/chat_store.go`",
			"- 压回极简接入：[parked.go](internal/app/parked.go:18)（`41 → 1`）、[`markdown.go:1085`](internal/app/markdown.go:1085)（`16 → 3`）、[markdown_view.dart](mobile/lib/chat/markdown_view.dart:236)（`2 → 1`）",
			"- 已删旧文件 [old_removed.go](missing.go) 与 [[未接入]] 不再误染强调色。",
		}, "\n"))
		for _, dark := range []bool{true, false} {
			th := lt
			if dark {
				th = dt
			}
			dv := v
			dv.theme = th
			dv.codeFileLink = func(raw string) (string, func()) {
				if strings.HasPrefix(raw, "internal/") {
					return "/repo/" + raw, func() {}
				}
				return "", nil
			}
			pt := newTester(func() {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Background(th.Background), mygostyle.TextColor(th.Text), mygostyle.Padding(20)).Children(func() {
					dv.page(demo)
				})
			}, 760, 320)
			pt.SetScale(2)
			pt.SetDark(dark)
			pt.Frame()
			suffix := map[bool]string{true: "dark", false: "light"}[dark]
			savePNG(t, pt, "chat-highlight-"+suffix+".png")
		}
	}

	for _, target := range []string{"parked.go", "markdown.go", "internal/media/media.go"} {
		if err := tt.Click(target); err != nil {
			t.Fatalf("click %q failed: %v", target, err)
		}
	}
	wantOpened := []string{
		"link:internal/app/parked.go:18",
		"link:internal/app/markdown.go:1085",
		"code:internal/media/media.go",
	}
	if !slices.Equal(opened, wantOpened) {
		t.Fatalf("opened = %v, want %v", opened, wantOpened)
	}
}

func BenchmarkMarkdownTableMeasure(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("| 指标 | 服务 | 中位 | 峰值 | 状态 | 备注 |\n")
	sb.WriteString("| --- | --- | ---: | ---: | --- | --- |\n")
	for i := range 20 {
		fmt.Fprintf(&sb, "| metric_%02d | service-%d | %.1f MB | %.1f MB | OK | steady response %d ms |\n", i, i%4, 120.0+float64(i), 150.0+float64(i), 10+i)
	}
	bs := parseMarkdown(sb.String())
	tbl := bs[0]
	var view mdView
	tt := newTester(func() {
		view = mdView{size: 14}
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			tbl.size = &mdTableSize{}
			view.measure(tbl, 6)
		}
		b.StopTimer()
	}, 900, 400)
	tt.Frame()
}
