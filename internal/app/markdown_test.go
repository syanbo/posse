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
