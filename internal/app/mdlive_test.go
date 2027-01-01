package app

import (
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/files"
	"posse/internal/skills"
	"posse/locales"
)

func TestParseMDLiveDoc(t *testing.T) {
	src := strings.Join([]string{
		"---",
		"title: 实时编辑文档",
		"tags: [posse, markdown]",
		"---",
		"",
		"# 一级标题",
		"",
		"正文含 **加粗**、*斜体*、~~删除~~、`code`、[链接](https://example.com)、[[架构|设计文档]] 和 foo_bar_baz。",
		"",
		"- 无序项",
		"- [ ] 待办事项",
		"- [x] 已完成",
		"1. 有序一项",
		"",
		"> [!NOTE]",
		"> 提示内容",
		"",
		"| 列一 | 列二 |",
		"| :--- | ---: |",
		"| 甲 | 乙 |",
		"",
		"```go",
		"func main() {}",
		"```",
		"",
		"```mermaid",
		"flowchart LR",
		"  A --> B",
		"```",
		"",
		"---",
		"",
		"![示意图](diagram.png)",
	}, "\n")

	doc := parseMDLiveDoc(src)
	if doc.fmEndLine != 3 || len(doc.fmFields) != 2 {
		t.Fatalf("frontmatter = end:%d fields:%+v, want end:3 len:2", doc.fmEndLine, doc.fmFields)
	}
	if h := doc.info[5]; h.kind != liveLineHeading || h.headingLevel != 1 || h.prefixRunes != 2 {
		t.Fatalf("heading info = %+v, want level=1 prefixRunes=2", h)
	}

	// 验证正文行内语法（含中文多字节 rune 偏移）
	inlines := doc.inlines[7]
	kinds := map[mdLiveInlineKind]int{}
	for _, in := range inlines {
		kinds[in.kind]++
	}
	for _, want := range []mdLiveInlineKind{inlineBold, inlineItalic, inlineStrike, inlineCode, inlineLink, inlineWiki} {
		if kinds[want] != 1 {
			t.Fatalf("line 7 inline kind %d count = %d, want 1 (all=%+v)", want, kinds[want], inlines)
		}
	}
	// 验证任务列表精确 taskRune 指向 [ ] / [x] 中间那格
	todoLine := doc.info[10]
	if todoLine.kind != liveLineList || todoLine.taskCheck != 1 {
		t.Fatalf("todo info = %+v, want taskCheck=1", todoLine)
	}
	runes := []rune(src)
	if runes[todoLine.taskRune] != ' ' {
		t.Fatalf("todo taskRune points to %q, want ' '", runes[todoLine.taskRune])
	}
	doneLine := doc.info[11]
	if doneLine.kind != liveLineList || doneLine.taskCheck != 2 || runes[doneLine.taskRune] != 'x' {
		t.Fatalf("done info = %+v rune=%q, want taskCheck=2 rune='x'", doneLine, runes[doneLine.taskRune])
	}
	// Callout
	if q := doc.info[14]; q.kind != liveLineQuote || q.quoteAlert != alertNote || !q.alertHeader {
		t.Fatalf("callout header = %+v", q)
	}
	if q := doc.info[15]; q.kind != liveLineQuote || q.quoteAlert != alertNote || q.alertHeader {
		t.Fatalf("callout body = %+v", q)
	}
	// 表格
	if len(doc.tables) != 1 || doc.tables[0].startLine != 17 || doc.tables[0].endLine != 19 {
		t.Fatalf("tables = %+v, want 1 table lines 17..19", doc.tables)
	}
	// 围栏代码块（Go 高亮 + Mermaid）
	if len(doc.fences) != 2 {
		t.Fatalf("fences = %d, want 2", len(doc.fences))
	}
	if doc.fences[0].isMermaid || doc.fences[0].lang != "go" || len(doc.fences[0].tokens) != 1 || len(doc.fences[0].tokens[0]) == 0 {
		t.Fatalf("go fence = %+v", doc.fences[0])
	}
	if !doc.fences[1].isMermaid {
		t.Fatalf("second fence should be mermaid: %+v", doc.fences[1])
	}
	// 分割线和独立图片
	if doc.info[30].kind != liveLineRule {
		t.Fatalf("line 30 kind = %d, want liveLineRule", doc.info[30].kind)
	}
	if len(doc.images) != 1 || doc.images[0].img.src != "diagram.png" {
		t.Fatalf("images = %+v", doc.images)
	}
}

func TestMinimalTextDiffAndBufferSync(t *testing.T) {
	orig := "# 标题\n\n原始正文内容。\n"
	d := newFileDoc("/tmp/sample.md")
	d.kind = docText
	d.ed = editor.State{Buffer: editor.NewBuffer(orig)}
	d.syncLiveFromEditor()

	if d.isModified() {
		t.Fatal("freshly synced doc should not be modified")
	}

	// 在实时编辑缓冲区插入中文并同步回 editor.Buffer（"# 标题\n\n" 共 6 个 rune）
	d.liveBuf.Replace(6, 6, "补充")
	if !d.syncEditorFromLive() {
		t.Fatal("syncEditorFromLive returned false after edit")
	}
	want := "# 标题\n\n补充原始正文内容。\n"
	if got := d.ed.Buffer.String(); got != want {
		t.Fatalf("editor.Buffer = %q, want %q", got, want)
	}
	if !d.isModified() {
		t.Fatal("doc should be modified after live edit")
	}

	// 改回原文后未保存标记自动清除
	d.liveBuf.Replace(6, 8, "")
	d.syncEditorFromLive()
	if d.isModified() {
		t.Fatal("doc should become clean after reverting to original text")
	}
}

func TestMDLiveContinueList(t *testing.T) {
	cases := []struct {
		name   string
		src    string
		caret  int
		wantIn string
		ok     bool
	}{
		{"unordered", "- first item", len([]rune("- first item")), "\n- ", true},
		{"ordered", "  2. second", len([]rune("  2. second")), "\n  3. ", true},
		{"task", "- [x] done", len([]rune("- [x] done")), "\n- [ ] ", true},
		{"empty-exit", "- ", 2, "", true},
		{"normal-line", "plain text", 5, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, ins, ok := mdLiveContinueListAtText(tc.src, tc.caret)
			if ok != tc.ok || ins != tc.wantIn {
				t.Fatalf("got (ins=%q, ok=%v), want (%q, %v)", ins, ok, tc.wantIn, tc.ok)
			}
		})
	}
}

func TestMDLiveThreeModesAndEditing(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "NOTE.md")
	initial := "# 标题\n\n这里有 **粗体** 和一段文字。\n\n- [ ] 待办任务\n"
	if err := os.WriteFile(mdPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(func() { a.build() }, 1100, 760)
	v := a.filesFor(w)
	until(t, tt, "md loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil
	})
	d := v.cur
	if !d.preview || !d.mdReadOnly {
		t.Fatalf("default mode: preview=%v mdReadOnly=%v, want preview (true, true)", d.preview, d.mdReadOnly)
	}

	// 顶栏三态按钮顺序：查看源码 -> 预览 -> 实时编辑（边预览边编辑放最后）
	m := locales.In("zh-Hans")
	srcR, okSrc := tt.Find(m.FilesViewSource())
	prevR, okPrev := tt.Find(m.CommonPreview())
	liveR, okLive := tt.Find(m.FilesLiveEdit())
	if !okSrc || !okPrev || !okLive {
		t.Fatalf("missing mode buttons: src=%v prev=%v live=%v", okSrc, okPrev, okLive)
	}
	if !(srcR.X < prevR.X && prevR.X < liveR.X) {
		t.Fatalf("unexpected mode button order: src.X=%v prev.X=%v live.X=%v", srcR.X, prevR.X, liveR.X)
	}

	// 切到实时编辑态，直接修改缓冲区并同步到 editor.Buffer
	if err := tt.Click(m.FilesLiveEdit()); err != nil {
		t.Fatalf("switch to live edit: %v", err)
	}
	tt.Frame()
	if !d.preview || d.mdReadOnly {
		t.Fatalf("after clicking live edit: preview=%v mdReadOnly=%v", d.preview, d.mdReadOnly)
	}
	d.liveBuf.Replace(0, 0, "")
	d.liveBuf.Replace(d.liveBuf.Len(), d.liveBuf.Len(), "\n追加一行")
	tt.Frame()
	if !strings.Contains(d.ed.Buffer.String(), "追加一行") || !d.isModified() {
		t.Fatalf("live edit did not sync to editor.Buffer: text=%q modified=%v", d.ed.Buffer.String(), d.isModified())
	}

	// 顶栏三态切换：切到纯预览 -> 切到源码 -> 切回实时编辑
	if err := tt.Click(m.CommonPreview()); err != nil {
		t.Fatalf("switch to preview: %v", err)
	}
	tt.Frame()
	if !d.preview || !d.mdReadOnly {
		t.Fatalf("after clicking preview: preview=%v mdReadOnly=%v", d.preview, d.mdReadOnly)
	}
	if err := tt.Click(m.FilesViewSource()); err != nil {
		t.Fatalf("switch to source: %v", err)
	}
	tt.Frame()
	if d.preview {
		t.Fatal("expected source mode after clicking View Source")
	}
	if err := tt.Click(m.FilesLiveEdit()); err != nil {
		t.Fatalf("switch back to live: %v", err)
	}
	tt.Frame()
	if !d.preview || d.mdReadOnly {
		t.Fatalf("after clicking live edit: preview=%v mdReadOnly=%v", d.preview, d.mdReadOnly)
	}
}

func TestParseMDLiveEdgeCases(t *testing.T) {
	// 无末尾换行符的 YAML frontmatter
	fmDoc := parseMDLiveDoc("---\ntitle: demo\n---")
	if fmDoc.fmEndLine != 2 || len(fmDoc.fmFields) != 1 || fmDoc.fmFields[0].value != "demo" {
		t.Fatalf("no-newline frontmatter: end=%d fields=%+v", fmDoc.fmEndLine, fmDoc.fmFields)
	}

	// 单列 GFM 表格且遇标题/分割线立即截断
	tblSrc := "| only |\n| --- |\n| cell |\n# Next\n---\n"
	tblDoc := parseMDLiveDoc(tblSrc)
	if len(tblDoc.tables) != 1 || tblDoc.tables[0].startLine != 0 || tblDoc.tables[0].endLine != 2 {
		t.Fatalf("single-column table: %+v", tblDoc.tables)
	}
	if tblDoc.info[3].kind != liveLineHeading || tblDoc.info[4].kind != liveLineRule {
		t.Fatalf("lines after table: line3=%+v line4=%+v", tblDoc.info[3], tblDoc.info[4])
	}

	// 链接前导空格、多字节转义 \中、以及斜体/粗斜体嵌套行内代码
	inlineSrc := "[go]( https://go.dev ) \\中 *斜体 `c` 尾* ***粗斜 `d` 尾***"
	inDoc := parseMDLiveDoc(inlineSrc)
	var gotURL string
	codeCount := 0
	for _, in := range inDoc.inlines[0] {
		if in.kind == inlineLink {
			gotURL = in.url
		}
		if in.kind == inlineCode {
			codeCount++
		}
	}
	if gotURL != "https://go.dev" {
		t.Fatalf("link with leading space url = %q, want https://go.dev", gotURL)
	}
	if codeCount != 2 {
		t.Fatalf("nested inline code count = %d, want 2 (all=%+v)", codeCount, inDoc.inlines[0])
	}

	// 多行列表的实时文本续行与缩进
	multi := "intro\n- item one"
	caret := len([]rune(multi))
	from, to, ins, ok := mdLiveContinueListAtText(multi, caret)
	if !ok || from != caret || to != caret || ins != "\n- " {
		t.Fatalf("mdLiveContinueListAtText = (%d,%d,%q,%v)", from, to, ins, ok)
	}
	if ifrom, ito, iins, icaret, iok := mdLiveIndentListAtText(multi, caret, false); !iok || ifrom != 6 || ito != 6 || iins != "  " || icaret != caret+2 {
		t.Fatalf("mdLiveIndentListAtText indent = (%d,%d,%q,%d,%v)", ifrom, ito, iins, icaret, iok)
	}

	// 标题锚点匹配（ASCII 与中文）
	anchorDoc := parseMDLiveDoc("# Hello World\n\n## 三、技术架构\n")
	if pos, ok := mdLiveHeadingAnchor(anchorDoc, "#hello-world"); !ok || pos != 2 {
		t.Fatalf("ascii anchor = (%d, %v), want (2, true)", pos, ok)
	}
	if pos, ok := mdLiveHeadingAnchor(anchorDoc, "#三、技术架构"); !ok || pos != len([]rune("# Hello World\n\n## ")) {
		t.Fatalf("zh anchor = (%d, %v)", pos, ok)
	}

	// 含 Unicode 大小写长度变化字符（İ U+0130）时查找 rune 偏移仍精确
	var lv mdLiveView
	buf := ui.NewTextBuffer("İfoo bar FOO")
	lv.updateFindHits(buf, "foo")
	if len(lv.findHits) != 2 || lv.findHits[0] != [2]int{1, 4} || lv.findHits[1] != [2]int{9, 12} {
		t.Fatalf("unicode find hits = %+v, want [[1 4] [9 12]]", lv.findHits)
	}
}

func TestMDLiveCheckboxClickAndUndo(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "TODO.md")
	initial := "# 清单\n\n- [ ] 第一项\n- [x] 第二项\n"
	if err := os.WriteFile(mdPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(a.build, 1100, 760)
	v := a.filesFor(w)
	v.cur.mdReadOnly = false
	a.markDirty()
	until(t, tt, "md loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil && len(v.cur.mdLive.checkboxes) == 2 && v.cur.mdLive.ref.Bounds().W > 0
	})
	d := v.cur
	elRect := d.mdLive.ref.Bounds()
	cb := d.mdLive.checkboxes[0]
	ox, oy, _ := d.mdLive.lines.ContentOrigin()
	clickX := elRect.X + ox + cb.rect.X + cb.rect.W/2
	clickY := elRect.Y + oy - d.mdLive.lines.Scroll() + cb.rect.Y + cb.rect.H/2

	tt.ClickAt(ui.Point{X: clickX, Y: clickY})
	settle(tt)
	if !strings.Contains(d.ed.Buffer.String(), "- [x] 第一项") {
		t.Fatalf("clicking checkbox did not toggle task: %q", d.ed.Buffer.String())
	}
	if len(d.mdLive.checkboxes) != 2 {
		t.Fatalf("clicking checkbox unfolded task marker instead of keeping rendered box: checkboxes=%d", len(d.mdLive.checkboxes))
	}

	// ⌘Z 撤销复选框切换
	tt.Key(ui.Cmd, ui.KeyZ)
	settle(tt)
	if !strings.Contains(d.ed.Buffer.String(), "- [ ] 第一项") {
		t.Fatalf("Cmd+Z did not undo checkbox toggle: %q", d.ed.Buffer.String())
	}
}

func TestTaskCheckBoxVectorStrokeBothModes(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "CHECK.md")
	content := "# 任务清单\n\n- [x] 已完成一\n- [x] 已完成二\n- [ ] 待完成三\n"
	if err := os.WriteFile(mdPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, readOnly := range []bool{false, true} {
		mode := "live"
		if readOnly {
			mode = "preview"
		}
		t.Run(mode, func(t *testing.T) {
			a := previewApp(t)
			a.state.SidebarHidden = true
			w := &a.workspaces[0]
			w.Path = root
			a.selected = w.ID
			a.openFile(w, mdPath, 0, [2]int{})
			tt := newTester(func() { a.build() }, 960, 520)
			tt.SetScale(2)
			tt.SetDark(false)
			v := a.filesFor(w)
			until(t, tt, "md loaded", func() bool {
				return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil
			})
			v.cur.mdReadOnly = readOnly
			a.markDirty()
			settle(tt)

			if tt.HasText("☐") || tt.HasText("☑") {
				t.Fatalf("%s mode still renders raw unicode checkbox characters", mode)
			}

			img := tt.Image()
			bounds := img.Bounds()
			rgbAt := func(x, y int) (uint8, uint8, uint8) {
				r, g, b, _ := img.At(x, y).RGBA()
				return uint8(r >> 8), uint8(g >> 8), uint8(b >> 8)
			}
			// 在主文档区域搜索第一枚勾选复选框的强调色包围盒（跳过左侧全局导航栏 x < 120 和顶部标题/文档栏 y < 140）。
			minX, minY, maxX, maxY := bounds.Max.X, bounds.Max.Y, -1, -1
			isAccent := func(x, y int) bool {
				r, g, b := rgbAt(x, y)
				return r > 170 && g > 70 && g < 145 && b < 100 && int(r)-int(b) > 80
			}
			for y := 140; y < bounds.Max.Y; y++ {
				for x := 120; x < bounds.Max.X/2; x++ {
					if isAccent(x, y) {
						if x < minX {
							minX = x
						}
						if y < minY {
							minY = y
						}
						if x > maxX && x-minX < 40 {
							maxX = x
						}
						if y > maxY && y-minY < 40 {
							maxY = y
						}
					}
				}
			}
			wPx, hPx := maxX-minX+1, maxY-minY+1
			if maxX < 0 || wPx < 20 || hPx < 20 {
				t.Fatalf("%s mode did not render accent-filled checkbox: rect=(%d,%d)-(%d,%d)", mode, minX, minY, maxX, maxY)
			}

			isWhite := func(fx, fy float64) bool {
				px := minX + int(float64(wPx)*fx)
				py := minY + int(float64(hPx)*fy)
				for dy := -1; dy <= 1; dy++ {
					for dx := -1; dx <= 1; dx++ {
						r, g, b := rgbAt(px+dx, py+dy)
						if r > 235 && g > 235 && b > 235 {
							return true
						}
					}
				}
				return false
			}
			// 对勾右斜段中点 (0.59, 0.51) 必须命中白色笔画；
			// 旧 Painter.Line bug 把斜线画成竖直条经过的上方 (0.43, 0.28) 不应有白色像素。
			if !isWhite(0.59, 0.51) {
				t.Fatalf("%s mode missing diagonal checkmark stroke inside (%d,%d %dx%d)", mode, minX, minY, wPx, hPx)
			}
			if isWhite(0.43, 0.26) {
				t.Fatalf("%s mode drew vertical artifact instead of diagonal checkmark", mode)
			}
		})
	}
}

func TestMDLiveLinkClickAnchorWikiAndMargin(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "MAIN.md")
	otherPath := filepath.Join(root, "OTHER.md")
	if err := os.WriteFile(otherPath, []byte("# Other\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	initial := strings.Join([]string{
		"[TargetSection](#target-section)",
		"",
		"[[OTHER]]",
		"",
		"[TailLink](https://example.com)",
		"",
		"## Target Section",
		"",
		"正文内容",
	}, "\n")
	if err := os.WriteFile(mdPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(a.build, 1100, 760)
	v := a.filesFor(w)
	v.cur.mdReadOnly = false
	a.markDirty()
	until(t, tt, "md loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.mdLive.lines.Ready() && v.cur.mdLive.ref.Bounds().W > 0
	})
	d := v.cur
	elRect := d.mdLive.ref.Bounds()
	ox, oy, cw := d.mdLive.lines.ContentOrigin()

	// 1. ⌘+点击行尾链接右侧空白处不触发外部打开（即使仅超出可见链接文字 20pt）
	r4 := d.mdLive.lines.ParaRect(4)
	tt.HoldModifiers(ui.Cmd)
	tt.ClickAt(ui.Point{X: elRect.X + ox + r4.X + r4.W + 20, Y: elRect.Y + oy + r4.Y + r4.H/2})
	tt.HoldModifiers(0)
	settle(tt)
	if urls := tt.OpenedURLs(); len(urls) != 0 {
		t.Fatalf("⌘+Click in right margin unexpectedly opened URL: %v", urls)
	}
	_ = cw

	// 2. ⌘+点击 #target-section 应跳到标题而不是报 Wiki 找不到
	a.err = ""
	r0 := d.mdLive.lines.ParaRect(0)
	tt.HoldModifiers(ui.Cmd)
	tt.ClickAt(ui.Point{X: elRect.X + ox + 24, Y: elRect.Y + oy + r0.Y + r0.H/2})
	tt.HoldModifiers(0)
	settle(tt)
	if a.err != "" {
		t.Fatalf("#anchor ⌘+Click set error: %s", a.err)
	}
	if v.cur.path != mdPath {
		t.Fatalf("#anchor ⌘+Click switched file to %q", v.cur.path)
	}

	// 3. ⌘+点击 [[OTHER]] 打开 OTHER.md
	r2 := d.mdLive.lines.ParaRect(2)
	tt.HoldModifiers(ui.Cmd)
	tt.ClickAt(ui.Point{X: elRect.X + ox + 24, Y: elRect.Y + oy - d.mdLive.lines.Scroll() + r2.Y + r2.H/2})
	tt.HoldModifiers(0)
	until(t, tt, "wiki opened", func() bool {
		return v.cur != nil && v.cur.path == otherPath
	})
}

func TestMDLiveModeSwitchTopStaysAtTop(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "LONG.md")
	var b strings.Builder
	b.WriteString("# 顶部标题\n\n")
	for i := range 90 {
		b.WriteString("第 ")
		b.WriteString(strings.Repeat("正文", 4))
		b.WriteString(" 行 ")
		b.WriteRune(rune('A' + i%26))
		b.WriteString("\n\n")
	}
	if err := os.WriteFile(mdPath, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(func() { a.build() }, 1100, 640)
	v := a.filesFor(w)
	v.cur.mdReadOnly = false
	a.markDirty()
	until(t, tt, "long md loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.mdLive.lines.Ready()
	})
	d := v.cur
	settle(tt)
	if d.mdScroll.Y() != 0 {
		t.Fatalf("initial scrollY = %v, want 0", d.mdScroll.Y())
	}

	m := locales.In("zh-Hans")
	if err := tt.Click(m.FilesViewSource()); err != nil {
		t.Fatalf("to source: %v", err)
	}
	settle(tt)
	if err := tt.Click(m.FilesLiveEdit()); err != nil {
		t.Fatalf("back to live: %v", err)
	}
	settle(tt)
	if d.mdScroll.Y() != 0 {
		t.Fatalf("scrollY jumped after Live->Source->Live at top: got %v, want 0", d.mdScroll.Y())
	}
}

func TestMDLiveFindKeepsFoldedBlockExpanded(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "TABLE.md")
	initial := strings.Join([]string{
		"# 顶部",
		"",
		"| 名称 | 密钥 |",
		"| :--- | :--- |",
		"| 服务 | needleToken |",
		"",
		"结尾段落",
	}, "\n")
	if err := os.WriteFile(mdPath, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(func() { a.build() }, 1100, 760)
	v := a.filesFor(w)
	v.cur.mdReadOnly = false
	a.markDirty()
	until(t, tt, "table md loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.mdLive.lines.Ready()
	})
	d := v.cur
	settle(tt)
	// 初始未聚焦时，表格 2..4 行被折叠：第 3 行高度应为 0
	if h := d.mdLive.lines.LineHeight(3); h != 0 {
		t.Fatalf("initial folded table row 3 height = %v, want 0", h)
	}

	// 打开查找栏搜索表格单元格里的关键词（焦点留在查找栏输入，不聚焦正文）
	d.find.open = true
	d.find.query = "needleToken"
	d.find.scroll = true
	a.markDirty()
	tt.Frame()
	// 再跑两帧模拟用户继续停留在查找栏里，表格必须保持展开而不重新折叠
	tt.Frame()
	tt.Frame()
	if h := d.mdLive.lines.LineHeight(3); h <= 0 {
		t.Fatalf("table re-folded while find match remained active: row 3 height = %v", h)
	}
}

func TestMDLiveSyncModifiedReloadAndImages(t *testing.T) {
	d := newFileDoc("/tmp/sync.md")
	d.kind = docText
	d.ed = editor.State{Buffer: editor.NewBuffer("# Old\n")}
	d.syncLiveFromEditor()

	// 未渲染 markdownLiveView 直接调 isModified，必须立刻感知 liveBuf 改动
	d.liveBuf.Replace(d.liveBuf.Len(), d.liveBuf.Len(), "edited")
	if !d.isModified() {
		t.Fatal("isModified() returned false before markdownLiveView frame ran")
	}

	// 模拟磁盘重载 applyContent：liveBuf 必须同步重置为磁盘新内容，不能反向覆盖
	a := previewApp(t)
	a.applyContent(d, files.Content{Text: "# Disk Reloaded\n"}, nil)
	if got := d.liveBuf.String(); got != "# Disk Reloaded\n" {
		t.Fatalf("liveBuf after applyContent reload = %q, want %q", got, "# Disk Reloaded\n")
	}

	// 远端主机的实时编辑打字不应反复清空 d.mdImgs，只有 loadSeq 变化（重载）才重建
	ra, _, _, _ := remoteFileFixture(t, "target")
	imgs1 := ra.docImages(d, "/tmp")
	defer func() { d.mdImgs.close() }()
	d.liveBuf.Replace(d.liveBuf.Len(), d.liveBuf.Len(), "x")
	d.syncEditorFromLive()
	imgs2 := ra.docImages(d, "/tmp")
	if imgs1 != imgs2 {
		t.Fatal("docImages rebuilt image cache on live keystroke")
	}
	d.loadSeq++
	imgs3 := ra.docImages(d, "/tmp")
	if imgs3 == imgs1 {
		t.Fatal("docImages did not rebuild after loadSeq bump")
	}
}

// TestPreviewMDLive 生成 Markdown 实时编辑器的离屏预览图供视觉验收。
func TestPreviewMDLive(t *testing.T) {
	dir := os.Getenv("POSSE_PREVIEW_DIR")
	if dir == "" {
		t.Skip("set POSSE_PREVIEW_DIR to write preview PNGs")
	}
	root := t.TempDir()
	mdPath := filepath.Join(root, "LIVE.md")
	sample := strings.Join([]string{
		"---",
		"title: Posse Markdown 实时编辑",
		"status: draft",
		"---",
		"",
		"# Posse 实时预览编辑",
		"",
		"这是一段包含 **加粗文字**、*斜体*、~~删除线~~、`inline code`、[官网链接](https://example.com) 和 [[design|设计规范]] 的正文。",
		"",
		"## 任务与列表",
		"",
		"- 普通列表项一",
		"  - 嵌套子项",
		"- [ ] 待完成：表格单格内联编辑",
		"- [x] 已完成：标题悬挂与 Span 级展开",
		"",
		"> [!NOTE]",
		"> 光标进入任意元素时，原地展开源码标记，移出即回到渲染态。",
		"",
		"## 表格与代码",
		"",
		"| 能力 | 实时编辑 | 说明 |",
		"| :--- | :---: | ---: |",
		"| 标题悬挂 | 支持 | 零横向跳动 |",
		"| 表格卡片 | 支持 | 焦点切等宽源码 |",
		"",
		"```go",
		"func greet(name string) string {",
		`    return "hello " + name`,
		"}",
		"```",
		"",
		"---",
		"",
		"末尾段落。",
	}, "\n")
	if err := os.WriteFile(mdPath, []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}

	render := func(name string, dark, focusHeading, readOnly bool) {
		a := previewApp(t)
		w := &a.workspaces[0]
		w.Path = root
		a.selected = w.ID
		a.openFile(w, mdPath, 0, [2]int{})
		tt := newTester(func() { a.build() }, 1180, 860)
		tt.SetScale(2)
		tt.SetDark(dark)
		v := a.filesFor(w)
		until(t, tt, "loaded", func() bool { return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil })
		v.cur.mdReadOnly = readOnly
		a.markDirty()
		settle(tt)
		if focusHeading && !readOnly {
			d := v.cur
			// 点击标题行，展示聚焦悬挂 # 展开态
			ox, oy, _ := d.mdLive.lines.ContentOrigin()
			topH1 := d.mdLive.lines.Top(5)
			tt.ClickAt(ui.Point{X: 280 + ox + 40, Y: 70 + oy + topH1 + 16})
			settle(tt)
		}
		savePNG(t, tt, name+".png")
	}
	render("mdlive-dark", true, false, false)
	render("mdlive-dark-focus", true, true, false)
	render("mdlive-light", false, false, false)
	render("mdpreview-dark", true, false, true)
	render("mdpreview-light", false, false, true)
}

// TestMDLiveMatchesPreviewLayout 校验预览模式与实时编辑模式渲染同一份典型 Markdown 文档时，
// 版心位置、块间距、Frontmatter、列表、Callout、表格、代码块和分割线的视觉一致性。
func TestMDLiveMatchesPreviewLayout(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "ALIGN.md")
	sample := strings.Join([]string{
		"---",
		"title: 模式一致性校验",
		"status: ready",
		"---",
		"",
		"# 一级标题与 `code`",
		"",
		"这是一段包含 **加粗**、*斜体*、`inline` 和 [链接](https://example.com) 的正文。",
		"",
		"## 列表与引用",
		"",
		"- 无序一",
		"  - 嵌套子项",
		"- [ ] 待办任务",
		"- [x] 已完成任务",
		"1. **技术路线只有一条可行**：所有主流商业产品（Multilogin Mimic、GoLogin Orbita、Kameleo Chroma、Octo、Dolphin、AdsPower SunBrowser）都是 Chromium 级魔改，需要验证多行折行后的悬挂缩进与预览模式完全一致。",
		"2. 有序二项",
		"",
		"> 普通引用内容",
		"",
		"> [!NOTE]",
		"> 提示卡片内容",
		"",
		"| 产品 | 国别 | 内核 | 起价（月付） | 免费额度 | 自动化 | 特色 |",
		"| :--- | :--- | :--- | :--- | :--- | :--- | :--- |",
		"| Multilogin | 爱沙尼亚 | Mimic(Chromium)+Stealthfox(Firefox，已停更) | $11/10 环境 | 5 | API、Selenium/Puppeteer/Playwright | 送代理流量+云手机分钟 |",
		"| GoLogin | 美/俄背景 | Orbita(Chromium) | $9/100 | 3 | REST API | Win/Mac/Linux/Android/Web 云版 |",
		"",
		"```go",
		"func main() {}",
		"```",
		"",
		"---",
		"",
		"末尾段落。",
	}, "\n")
	if err := os.WriteFile(mdPath, []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}

	capture := func(readOnly bool) [][3]uint8 {
		a := previewApp(t)
		a.state.SidebarHidden = true
		w := &a.workspaces[0]
		w.Path = root
		a.selected = w.ID
		a.openFile(w, mdPath, 0, [2]int{})
		tt := newTester(func() { a.build() }, 960, 860)
		tt.SetScale(2)
		tt.SetDark(true)
		v := a.filesFor(w)
		until(t, tt, "loaded", func() bool {
			return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil
		})
		v.cur.mdReadOnly = readOnly
		a.markDirty()
		settle(tt)
		img := tt.Image()
		b := img.Bounds()
		// 只取文档内容区（跳过左侧导航栏 x<120、顶部标签/路径栏 y<160、底部状态栏 y>b.Max.Y-80）
		var out [][3]uint8
		for y := 160; y < b.Max.Y-80; y++ {
			for x := 120; x < b.Max.X-20; x++ {
				cr, cg, cb, _ := img.At(x, y).RGBA()
				out = append(out, [3]uint8{uint8(cr >> 8), uint8(cg >> 8), uint8(cb >> 8)})
			}
		}
		return out
	}

	prevPx := capture(true)
	livePx := capture(false)
	if len(prevPx) != len(livePx) || len(prevPx) == 0 {
		t.Fatalf("captured pixel count mismatch: prev=%d live=%d", len(prevPx), len(livePx))
	}
	diff := 0
	for i := range prevPx {
		dr := int(prevPx[i][0]) - int(livePx[i][0])
		dg := int(prevPx[i][1]) - int(livePx[i][1])
		db := int(prevPx[i][2]) - int(livePx[i][2])
		if dr < 0 {
			dr = -dr
		}
		if dg < 0 {
			dg = -dg
		}
		if db < 0 {
			db = -db
		}
		if dr+dg+db > 15 {
			diff++
		}
	}
	ratio := float64(diff) / float64(len(prevPx))
	if ratio > 0.03 {
		t.Fatalf("preview vs live content pixel diff ratio = %.2f%% (%d/%d), want <= 3%%", ratio*100, diff, len(prevPx))
	}
}

func TestMDLiveNoScrollOrWrapOscillationRebuild(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "RULES.md")
	var b strings.Builder
	b.WriteString("# 全局约定\n\n")
	// 构造折叠态与展开态高度显著不同的代码块（点击展开后改变文档总高 maxY），用于验证不会触发 ScrollState 订阅死循环振荡。
	b.WriteString("```go\nfmt.Println(\"hello\")\n```\n\n")
	for i := range 50 {
		b.WriteString("- 列表项 ")
		b.WriteString(strings.Repeat("正文内容", 6))
		b.WriteRune(rune('A' + i%26))
		b.WriteString("\n")
	}
	if err := os.WriteFile(mdPath, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(func() { a.build() }, 1040, 620)
	v := a.filesFor(w)
	v.cur.mdReadOnly = false
	a.markDirty()
	until(t, tt, "md loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.mdLive.lines.Ready() && v.cur.mdLive.ref.Bounds().W > 0
	})
	d := v.cur
	settle(tt)

	origRef := d.mdLive.ref
	elRect := origRef.Bounds()

	// 1. 滚动文档不应重建 TextArea（此前 d.mdScroll.Y() 订阅了 place 导致每帧滚动都重建）。
	tt.Scroll(elRect.Center(), 0, 120)
	tt.Frame()
	tt.Frame()
	if d.mdLive.ref != origRef {
		t.Fatal("scrolling rebuilt markdownLiveView TextArea")
	}
	if d.mdLive.lines.Scroll() <= 0 {
		t.Fatalf("expected scrollY > 0 after scroll, got lines.Scroll=%v peekY=%v height=%v bounds=%+v", d.mdLive.lines.Scroll(), d.mdScroll.PeekY(), d.mdLive.lines.Height(), elRect)
	}

	// 滚回顶部后点击会改变折行高度的列表项（第 2 行），连续多帧不得发生重建或高度振荡。
	tt.Scroll(elRect.Center(), 0, -240)
	settle(tt)
	origRef = d.mdLive.ref
	foldedH := d.mdLive.lines.LineHeight(2)
	ox, oy, _ := d.mdLive.lines.ContentOrigin()
	pr := d.mdLive.lines.ParaRect(2)
	tt.ClickAt(ui.Point{X: elRect.X + ox + 40, Y: elRect.Y + oy - d.mdLive.lines.Scroll() + pr.Y + 8})
	tt.Frame()
	tt.Frame()
	if d.mdLive.ref != origRef {
		t.Fatal("clicking wrap-changing list line rebuilt markdownLiveView TextArea")
	}
	wantH := d.mdLive.lines.LineHeight(2)
	if wantH == foldedH {
		t.Fatalf("test fixture did not trigger folded vs unfolded wrap-height delta: foldedH=%v unfoldedH=%v", foldedH, wantH)
	}
	for i := range 8 {
		tt.Frame()
		if d.mdLive.ref != origRef {
			t.Fatalf("frame %d: markdownLiveView TextArea rebuilt while idle on focused line", i)
		}
		if gotH := d.mdLive.lines.LineHeight(2); gotH != wantH {
			t.Fatalf("frame %d: focused list line height oscillated: got %v, want %v", i, gotH, wantH)
		}
	}

	// 2. 无关全局 markDirty 不应重建稳定挂载的 markdownLiveView。
	a.markDirty()
	tt.Frame()
	if d.mdLive.ref != origRef {
		t.Fatal("unrelated markDirty rebuilt markdownLiveView TextArea")
	}
	if !d.mdLive.ref.Focused() {
		t.Fatal("markdownLiveView lost focus after unrelated markDirty")
	}
	// 3. 滚到底部（scrollY == maxY）时点击底部代码块展开/折叠也不应触发重建。
	tt.Scroll(elRect.Center(), 0, 4000)
	settle(tt)
	if d.mdLive.lines.Scroll() <= 0 {
		t.Fatalf("expected scrolled to bottom, got scroll=%v", d.mdLive.lines.Scroll())
	}
	bottomRef := d.mdLive.ref
	a.markDirty()
	tt.Frame()
	if d.mdLive.ref != bottomRef {
		t.Fatal("markdownLiveView rebuilt while scrolled at bottom")
	}
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "mdlive") || strings.Contains(loc, "scrollstate") || strings.Contains(loc, "filesview.go") {
			t.Fatalf("unexpected untracked read: %s", loc)
		}
	}
}

func TestPreviewBoardDocPaneIsolation(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "GLOBAL.md")
	content := "# 全局约定\n\n" + strings.Repeat("- 一条需要滚动查看的规则内容\n", 45)
	if err := os.WriteFile(mdPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.openPreviewFile(mdPath, 0, [2]int{})
	tt := newTester(func() { a.build() }, 1040, 620)
	until(t, tt, "preview md loaded", func() bool {
		return a.preview != nil && a.preview.cur != nil && a.preview.cur.kind == docText && a.preview.cur.ed.Buffer != nil
	})
	d := a.preview.cur
	d.mdReadOnly = false
	a.markDirty()
	until(t, tt, "preview mdlive ready", func() bool {
		return d.mdLive.lines.Ready() && d.mdLive.ref.Bounds().W > 0
	})
	settle(tt)

	origRef := d.mdLive.ref
	elRect := origRef.Bounds()
	tt.ClickAt(elRect.Center())
	tt.Frame()
	if !origRef.Focused() {
		t.Fatal("previewBoard markdownLiveView did not receive focus on click")
	}

	// 滚动与无关 markDirty 都不应重建 previewBoard 里的实时编辑器。
	tt.Scroll(elRect.Center(), 0, 120)
	tt.Frame()
	a.markDirty()
	tt.Frame()
	if d.mdLive.ref != origRef {
		t.Fatal("previewBoard rebuilt markdownLiveView on scroll or unrelated markDirty")
	}
	if !d.mdLive.ref.Focused() {
		t.Fatal("previewBoard markdownLiveView lost focus after unrelated markDirty")
	}

	// 验证 previewBoard 中纯代码文件的 OnDefinition 在 w == nil 时仍可正常打开相对路径文件。
	targetPath := filepath.Join(root, "target.go")
	if err := os.WriteFile(targetPath, []byte("package main\nfunc target() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goPath := filepath.Join(root, "link.go")
	if err := os.WriteFile(goPath, []byte("package main\n// ./target.go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.openPreviewFile(goPath, 0, [2]int{})
	a.markDirty()
	until(t, tt, "preview go loaded", func() bool {
		return a.preview != nil && a.preview.cur != nil && a.preview.cur.path == goPath && a.preview.cur.kind == docText && a.preview.cur.ed.OnDefinition != nil
	})
	settle(tt)
	goDoc := a.preview.cur
	pathOff := strings.Index(goDoc.ed.Buffer.String(), "./target.go")
	goDoc.ed.OnDefinition(pathOff + 2)
	settle(tt)
	if a.preview.cur == nil || a.preview.cur.path != targetPath {
		t.Fatalf("previewBoard code OnDefinition did not open relative file when w==nil: cur=%+v want=%q", a.preview.cur, targetPath)
	}
}

func TestDiffPaneIsolationAcrossMarkDirty(t *testing.T) {
	a := previewApp(t)
	a.state.SidebarHidden = true
	a.state.RightPanel = ""
	w := &a.workspaces[0]
	a.selected = w.ID
	v := a.filesFor(w)
	d := newFileDoc(filepath.Join(w.Path, "demo.go"))
	d.kind = docDiff
	d.diff = &diffDoc{
		loaded: true,
		state: editor.DiffState{
			Layout: editor.DiffSplit,
			Old:    editor.NewBuffer("package main\n\nfunc old() {}\n"),
			New:    editor.NewBuffer("package main\n\nfunc next() {}\n"),
		},
	}
	v.docs = append(v.docs, d)
	v.cur = d
	a.selectKey(w, docKey(d), true)

	tt := newTester(func() { a.build() }, 1040, 620)
	settle(tt)
	beforeShown := d.shown
	if beforeShown < 1 {
		t.Fatalf("expected diff mounted before markDirty, got shown=%d", beforeShown)
	}
	d.diff.state.SplitDragging = true
	a.markDirty()
	tt.Frame()
	a.markDirty()
	tt.Frame()
	if d.shown != beforeShown {
		t.Fatalf("unrelated markDirty rebuilt DiffView: shown=%d -> %d", beforeShown, d.shown)
	}
	if !d.diff.state.SplitDragging {
		t.Fatal("unrelated markDirty unmounted DiffView and cleared SplitDragging")
	}
	d.diff.state.SplitDragging = false

	// 真实指针拖拽 Diff 分隔条松手后应立即保存 a.state.DiffSplit，且切换到新 Diff 文件直接沿用该比例。
	a.state.DiffSplit = 0
	left := navigationWidth()
	gripX := left + (1040-left)/2
	dragY := float32(320)
	tt.Press(ui.Point{X: gripX, Y: dragY}, 0)
	tt.Frame()
	if !d.diff.state.SplitDragging {
		t.Fatalf("press at DiffView divider center (%.1f, %.1f) did not start SplitDragging", gripX, dragY)
	}
	tt.MoveTo(ui.Point{X: gripX + 120, Y: dragY})
	tt.Frame()
	tt.Release(ui.Point{X: gripX + 120, Y: dragY})
	tt.Frame()
	if a.state.DiffSplit <= 0.52 {
		t.Fatalf("expected DiffSplit > 0.52 saved immediately on pointer release, got %v (state.Split=%v)", a.state.DiffSplit, d.diff.state.Split)
	}
	savedSplit := a.state.DiffSplit
	d2 := newFileDoc(filepath.Join(w.Path, "demo2.go"))
	d2.kind = docDiff
	d2.diff = &diffDoc{
		loaded: true,
		state: editor.DiffState{
			Layout: editor.DiffSplit,
			Old:    editor.NewBuffer("package main\nfunc a() {}\n"),
			New:    editor.NewBuffer("package main\nfunc b() {}\n"),
		},
	}
	v.docs = append(v.docs, d2)
	v.cur = d2
	a.selectKey(w, docKey(d2), true)
	a.markDirty()
	settle(tt)
	if d2.diff.state.Split != savedSplit {
		t.Fatalf("next diff doc did not inherit persisted DiffSplit: got %v, want %v", d2.diff.state.Split, savedSplit)
	}
}

func TestDocFindShortcutNoScopeLeak(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "READ.md")
	if err := os.WriteFile(mdPath, []byte("# 标题\n\nfoo one\n\nfoo two\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(func() { a.build() }, 1040, 620)
	v := a.filesFor(w)
	until(t, tt, "md loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil
	})
	d := v.cur
	d.mdReadOnly = true
	a.markDirty()
	settle(tt)

	// 打开查找栏并经过多轮重建，再关闭查找栏：不得在持久 scope 上残留 editor.findNext 闭包拦截 ⌘G。
	d.find.open, d.find.query = true, "foo"
	for range 3 {
		a.markDirty()
		tt.Frame()
	}
	d.find.open = false
	d.find.cur = 0
	a.markDirty()
	tt.Frame()

	tt.Key(ui.Cmd, ui.KeyG)
	tt.Frame()
	if d.find.cur != 0 || d.find.scroll {
		t.Fatalf("closed find bar shortcut leaked onto persistent scope: cur=%d scroll=%v", d.find.cur, d.find.scroll)
	}
}

func TestRemoteLandingCardNoRebuildOnResize(t *testing.T) {
	a := previewApp(t)
	a.viewID = "remote-1"
	a.loaded = false
	builds := 0
	tt := newTester(func() {
		a.reactive(func() {
			builds++
			a.remoteLandingCard(&a.workspaces[0])
		})
	}, 960, 620)
	settle(tt)
	before := builds

	tt.Resize(820, 620)
	tt.Frame()
	tt.Resize(700, 620)
	tt.Frame()
	if builds != before {
		t.Fatalf("remoteLandingCard rebuilt on window resize: builds %d -> %d", before, builds)
	}
}

func TestDocFindEscapeFocusReturnAndNoDeadzone(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "NOTE.md")
	if err := os.WriteFile(mdPath, []byte("# 标题\n\nneedle one\n\nneedle two\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. 实时 Markdown 按 ⌘F 打开查找栏，按 Esc 关闭后焦点应直接回到实时编辑文本框 ta.Element。
	a := previewApp(t)
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})
	tt := newTester(func() { a.build() }, 1040, 620)
	v := a.filesFor(w)
	v.cur.mdReadOnly = false
	a.markDirty()
	until(t, tt, "mdlive ready", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.mdLive.lines.Ready() && v.cur.mdLive.ref.Bounds().W > 0
	})
	d := v.cur
	settle(tt)

	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !d.find.open {
		t.Fatal("Cmd+F did not open find bar in mdlive")
	}
	d.find.query = "needle"
	a.markDirty()
	settle(tt)
	if d.find.n != 2 || len(d.mdLive.findHits) != 2 {
		t.Fatalf("mdlive initial find hits = (n=%d, hits=%d), want 2", d.find.n, len(d.mdLive.findHits))
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)
	if d.find.open {
		t.Fatal("Escape did not close find bar in mdlive")
	}
	if !d.mdLive.ref.Focused() {
		t.Fatal("closing find bar in mdlive did not return focus to TextArea")
	}
	// 关闭查找栏并经过 f.open==false 求值后，再按 ⌘F 复用原搜索词必须重新命中而非误报无结果。
	tt.Key(ui.Cmd, ui.KeyF)
	settle(tt)
	if !d.find.open || d.find.n != 2 || len(d.mdLive.findHits) != 2 {
		t.Fatalf("reopening Cmd+F with retained query failed: open=%v n=%d hits=%d", d.find.open, d.find.n, len(d.mdLive.findHits))
	}
	tt.Key(0, ui.KeyEscape)
	settle(tt)

	// 2. 模拟外部作废 d.mdImgs 与重载 loadSeq++：稳定挂载的 mdlive 应切换到新图片缓存而不继续持有已关闭旧缓存。
	oldImgs := a.docImages(d, root)
	oldImgs.close()
	d.mdImgs = nil
	d.loadSeq++
	d.liveBuf.Replace(d.liveBuf.Len(), d.liveBuf.Len(), "\n![alt](missing.png)\n")
	a.markDirty()
	settle(tt)
	if d.mdImgs == nil || d.mdImgs == oldImgs {
		t.Fatalf("mdlive did not bind fresh mdImages after reload/invalidation: got %p old %p", d.mdImgs, oldImgs)
	}

	// 3. 只读 Markdown（模拟技能阅读器 a.docFocusPane == false 无窗口级兜底场景）：
	// 按 Esc 关闭查找栏后焦点回到内层 box，再次按 ⌘F 必须可重新打开（无死区）。
	d.mdReadOnly = true
	a.markDirty()
	settle(tt)
	// 先模拟焦点在只读 Markdown 内层容器上打开、关闭并再次打开查找栏
	tt.ClickAt(ui.Point{X: 520, Y: 300})
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !d.find.open {
		t.Fatal("Cmd+F did not open find bar in read-only markdown")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if d.find.open {
		t.Fatal("Escape did not close find bar in read-only markdown")
	}
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !d.find.open {
		t.Fatal("Cmd+F after Escape failed to reopen find bar in read-only markdown (focus deadzone)")
	}
}

func TestReadOnlyMarkdownPreviewNoRebuildAndNoTableBounce(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "QA.md")
	if err := os.WriteFile(filepath.Join(root, "dot.png"), historyImagePNG(t, 4, 4), 0o644); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("# iOS / App Store 合规能力融合 QA 验收报告\n\n")
	b.WriteString("## 验收矩阵总览\n\n")
	b.WriteString("| 验收项 | 结论 | 关键耗时 | 核心实测结果 |\n")
	b.WriteString("| --- | --- | --- | --- |\n")
	b.WriteString("| 1. Git 基线保护 | PASS | - | 验收前后 git status -sb 完全一致（31 项 M，7 项 ??） |\n")
	b.WriteString("| 2. 静态分析与竞态测试 | PASS | 0.286s + 56.829s | go vet 零告警；7 个测试包 -race 全通过，实包样本未跳过 |\n")
	b.WriteString("| 3. 无 CGO 构建与依赖核验 | PASS | 1.893s + 0.289s | 双二进制均仅链接 4 个系统库，无第三方动态库依赖 |\n")
	b.WriteString("| 4. CLI 端到端 | PASS | 4.8s / 18s / 8ms | 单双包/纯源码/脱敏/软链隔离/模板与防误覆盖全通过 |\n\n")
	b.WriteString("## 逐项实测证据\n\n")
	b.WriteString("![ok](dot.png)\n\n")
	for i := range 35 {
		b.WriteString("- 实测条目 ")
		b.WriteString(strings.Repeat("证据内容", 6))
		b.WriteRune(rune('A' + i%26))
		b.WriteString("\n")
	}
	if err := os.WriteFile(mdPath, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(func() { a.build() }, 1280, 720)
	v := a.filesFor(w)
	until(t, tt, "md preview loaded", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.mdReadOnly && v.cur.mdPreviewRef != (ui.Element{})
	})
	d := v.cur
	if entry := waitHistoryImage(t, d.mdImgs, "dot.png"); entry.err != nil || entry.w != 4 || entry.h != 4 {
		t.Fatalf("preview image load failed: %+v", entry)
	}
	settle(tt)

	origRef := d.mdPreviewRef
	// 滚到表格下方，使「逐项实测证据」位于视口内且表格在视口上方：若表格首帧退化为 360px 限宽折行，下方标题会立刻下跳一帧再弹回。
	tt.Scroll(origRef.Bounds().Center(), 0, 320)
	settle(tt)
	if d.mdScroll.PeekY() <= 0 {
		t.Fatalf("expected preview scrolled down, got y=%v", d.mdScroll.PeekY())
	}
	baseRect, ok := tt.Find("逐项实测证据")
	if !ok {
		t.Fatal("section heading not found after scroll")
	}

	// 1. 连续多轮无关全局 markDirty（模拟后台状态轮询）：不得重建 ScrollView，标题 Y 坐标不得跳动。
	for i := range 5 {
		a.markDirty()
		tt.Frame()
		if d.mdPreviewRef != origRef {
			t.Fatalf("tick %d: unrelated markDirty rebuilt read-only markdown ScrollView", i)
		}
		got, ok := tt.Find("逐项实测证据")
		if !ok || got.Y != baseRect.Y {
			t.Fatalf("tick %d: heading bounced on markDirty: got=%+v wantY=%v", i, got, baseRect.Y)
		}
	}

	// 2. 打开查找栏输入关键词并关闭：外层 ScrollView 保持稳定，且首帧/次帧表格宽度一致不引发下方标题跳动。
	d.find.open, d.find.query, d.find.scroll = true, "实测条目", false
	a.markDirty()
	tt.Frame()
	if d.mdPreviewRef != origRef {
		t.Fatal("opening find rebuilt read-only markdown ScrollView")
	}
	if d.find.n != 35 {
		t.Fatalf("read-only markdown find hits = %d, want 35", d.find.n)
	}
	frame1, ok := tt.Find("逐项实测证据")
	if !ok || frame1.Y != baseRect.Y {
		t.Fatalf("heading jumped on find frame 1: got=%+v wantY=%v", frame1, baseRect.Y)
	}
	tt.Frame()
	frame2, ok := tt.Find("逐项实测证据")
	if !ok || frame2.Y != baseRect.Y {
		t.Fatalf("heading jumped on find frame 2: got=%+v wantY=%v", frame2, baseRect.Y)
	}
	d.find.open = false
	a.markDirty()
	settle(tt)
	if d.mdPreviewRef != origRef {
		t.Fatal("closing find rebuilt read-only markdown ScrollView")
	}

	// 3. 模拟外部修改缓冲区重新解析文档（生成全新 mdTableSize）：借助版心宽度兜底，首帧与次帧标题 Y 坐标仍零跳动。
	endOff := d.ed.Buffer.Len()
	d.ed.Buffer.Edit(editor.Edit{Start: endOff, End: endOff, Text: "- 新增一行实测记录\n"})
	d.notifyBufEdit()
	tt.Frame()
	if d.mdVer != d.ed.Buffer.Version() {
		t.Fatalf("markdown preview did not reparse after buffer edit: mdVer=%d bufVer=%d", d.mdVer, d.ed.Buffer.Version())
	}
	reload1, ok := tt.Find("逐项实测证据")
	if !ok || reload1.Y != baseRect.Y {
		t.Fatalf("heading bounced on reload frame 1 (table width fallback failed): got=%+v wantY=%v", reload1, baseRect.Y)
	}
	tt.Frame()
	reload2, ok := tt.Find("逐项实测证据")
	if !ok || reload2.Y != baseRect.Y {
		t.Fatalf("heading bounced on reload frame 2: got=%+v wantY=%v", reload2, baseRect.Y)
	}

	// 4. 临时预览板只读 Markdown 同样不随无关 markDirty 重建。
	a.openPreviewFile(mdPath, 0, [2]int{})
	until(t, tt, "preview board md loaded", func() bool {
		return a.preview != nil && a.preview.cur != nil && a.preview.cur.kind == docText && a.preview.cur.mdReadOnly && a.preview.cur.mdPreviewRef != (ui.Element{})
	})
	settle(tt)
	pbRef := a.preview.cur.mdPreviewRef
	a.markDirty()
	tt.Frame()
	if a.preview.cur.mdPreviewRef != pbRef {
		t.Fatal("previewBoard rebuilt read-only markdown ScrollView on unrelated markDirty")
	}

	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "filesview.go") || strings.Contains(loc, "markdown.go") || strings.Contains(loc, "markdown_html.go") || strings.Contains(loc, "mdimage.go") {
			t.Fatalf("unexpected untracked read in read-only markdown preview: %s", loc)
		}
	}
}

func TestSkillReaderMarkdownPreviewNoRebuildOnMarkDirty(t *testing.T) {
	dir := t.TempDir()
	sk := skills.Skill{Dir: dir, Name: "demo", File: filepath.Join(dir, "SKILL.md"), Scope: skills.ScopeUser}
	body := "# 技能说明\n\n| 列 | 说明 |\n| --- | --- |\n| 1 | 这是一段用于验证技能阅读器不随全局刷脏重建的长文本内容描述 |\n\n## 正文\n\n" + strings.Repeat("- 列表条目内容\n", 40)
	if err := os.WriteFile(sk.File, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	a := previewApp(t)
	a.state.SidebarHidden = true
	a.selected = skillsBoardID
	a.skills.visible = true
	a.skills.loaded = true
	a.skills.sel = sk.Dir
	a.skills.cat = skills.Catalog{Skills: []skills.Skill{sk}}
	r := &a.skills.reader
	r.root = sk.Dir
	t.Cleanup(r.close)
	a.readSkillDocument(sk, sk.File)

	// 经由真实主窗口 a.build() -> skillsBoard() -> skillFileLayout -> skillDocumentView 验证完整隔离链路。
	tt := newTester(func() { a.build() }, 1040, 620)
	until(t, tt, "skill md preview loaded", func() bool {
		return r.doc != nil && r.doc.kind == docText && r.doc.mdPreviewRef != (ui.Element{})
	})
	settle(tt)

	origRef := r.doc.mdPreviewRef
	a.markDirty()
	tt.Frame()
	a.markDirty()
	tt.Frame()
	if r.doc.mdPreviewRef != origRef {
		t.Fatal("skillsBoard/skillDocumentView rebuilt markdown preview ScrollView on unrelated markDirty")
	}

	// 在技能阅读器内打开查找栏并输入查询：外层 ScrollView 不重建、命中计数准确、且不得产生 findStatusRev 等未跟踪读取。
	r.doc.find.open, r.doc.find.query, r.doc.find.scroll = true, "列表条目", false
	a.markDirty()
	settle(tt)
	if r.doc.mdPreviewRef != origRef {
		t.Fatal("opening find in skill reader rebuilt markdown preview ScrollView")
	}
	if r.doc.find.n != 40 {
		t.Fatalf("skill reader find hits = %d, want 40", r.doc.find.n)
	}
	for _, loc := range tt.Untracked() {
		if strings.Contains(loc, "skills_") || strings.Contains(loc, "filesview.go") || strings.Contains(loc, "markdown.go") || strings.Contains(loc, "markdown_html.go") {
			t.Fatalf("unexpected untracked read in skill reader markdown preview: %s", loc)
		}
	}
}

// TestMDLiveFirstSwitchFromPreviewNoFlash 回归测试：
// 首次预览 Markdown 文档时点击「实时编辑」，第 1 帧即应以正确容器宽度排版并同步绘出背景层
// （代码块底色、H1/H2 底部细线、引用竖条、Callout 卡片），不得出现先贴边/缺背景再跳回居中的闪动。
func TestMDLiveFirstSwitchFromPreviewNoFlash(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "FIRST_SWITCH.md")
	sample := strings.Join([]string{
		"---",
		"title: 首次切换防闪动",
		"owner: posse",
		"---",
		"",
		"# 一级标题与下划线",
		"",
		"这是一段足够长以在窄窗口下产生折行的 Markdown 正文，包含 **加粗**、`inline` 与说明文字，用于验证首帧版心和折行宽度与稳态完全一致。",
		"",
		"> 普通引用内容，需要首帧直接绘制左侧竖条。",
		"",
		"> [!NOTE]",
		"> 提示卡片内容，需要首帧直接绘制圆角淡底与左侧色条。",
		"",
		"| 列一 | 列二 | 说明 |",
		"| --- | --- | --- |",
		"| alpha | beta | 表格单元格在首帧就应按真实容器宽度对齐排版，避免第二帧重排闪跳 |",
		"",
		"```go",
		"func main() {",
		"\tprintln(\"hello\")",
		"}",
		"```",
		"",
		"## 二级标题与更多内容",
		"",
		strings.Repeat("- 列表条目用于撑开滚动高度并验证滚动后首次切换实时编辑首帧无闪动。\n", 25),
	}, "\n")
	if err := os.WriteFile(mdPath, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}

	diffContent := func(aImg, bImg *image.RGBA, crop image.Rectangle) (diffPx, totalPx int) {
		for y := crop.Min.Y; y < crop.Max.Y; y++ {
			for x := crop.Min.X; x < crop.Max.X; x++ {
				totalPx++
				c1 := aImg.RGBAAt(x, y)
				c2 := bImg.RGBAAt(x, y)
				dr := int(c1.R) - int(c2.R)
				dg := int(c1.G) - int(c2.G)
				db := int(c1.B) - int(c2.B)
				if dr < 0 {
					dr = -dr
				}
				if dg < 0 {
					dg = -dg
				}
				if db < 0 {
					db = -db
				}
				if dr+dg+db > 15 {
					diffPx++
				}
			}
		}
		return diffPx, totalPx
	}

	cases := []struct {
		name         string
		winW         int
		scrollY      float32
		previewBoard bool
	}{
		{name: "wide-top-click", winW: 1280, scrollY: 0},
		{name: "narrow-top-click", winW: 640, scrollY: 0},
		{name: "wide-scrolled-click", winW: 1280, scrollY: 180},
		{name: "preview-board-wide-click", winW: 1280, scrollY: 0, previewBoard: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := previewApp(t)
			a.state.SidebarHidden = true
			w := &a.workspaces[0]
			w.Path = root
			if tc.previewBoard {
				a.openPreviewFile(mdPath, 0, [2]int{})
			} else {
				a.selected = w.ID
				a.openFile(w, mdPath, 0, [2]int{})
			}

			tt := newTester(func() { a.build() }, tc.winW, 860)
			tt.SetScale(1)
			tt.SetDark(true)
			curDoc := func() *fileDoc {
				if tc.previewBoard {
					if a.preview == nil {
						return nil
					}
					return a.preview.cur
				}
				return a.filesFor(w).cur
			}
			until(t, tt, "md preview loaded", func() bool {
				d := curDoc()
				return d != nil && d.kind == docText && d.mdReadOnly && d.mdPreviewRef != (ui.Element{})
			})
			settle(tt)

			d := curDoc()
			if tc.scrollY > 0 {
				d.mdScroll.ScrollTo(0, tc.scrollY)
				settle(tt)
				if d.mdScroll.PeekY() <= 0 {
					t.Fatalf("expected preview scrollY > 0, got %v", d.mdScroll.PeekY())
				}
			}

			if d.mdLive.boxW != 0 {
				t.Fatalf("expected fresh mdLive.boxW == 0 before first switch, got %v", d.mdLive.boxW)
			}

			// 点击顶栏「实时编辑」按钮（复现首次预览 -> 实时编辑的真实交互）
			// 注意 tt.Release 内部已执行切换后的第 1 帧，直接取图即为真正的第 1 帧。
			liveBtn, ok := tt.Find(L().FilesLiveEdit())
			if !ok {
				t.Fatalf("live edit button %q not found", L().FilesLiveEdit())
			}
			tt.Press(ui.Point{X: liveBtn.X + liveBtn.W/2, Y: liveBtn.Y + liveBtn.H/2}, 0)
			tt.Release(ui.Point{X: liveBtn.X + liveBtn.W/2, Y: liveBtn.Y + liveBtn.H/2})

			// 捕获切换后的真正第 1 帧、第 2 帧、第 3 帧与稳态帧
			frame1 := cloneRGBA(tt.Image())
			tt.Frame()
			frame2 := cloneRGBA(tt.Image())
			tt.Frame()
			frame3 := cloneRGBA(tt.Image())
			settle(tt)
			steady := cloneRGBA(tt.Image())

			// 完整文档内容区域（含右侧滚动条区域），验证首帧像素与稳态完全一致。
			rect := d.mdLive.ref.LayoutBounds()
			crop := image.Rect(int(rect.X), int(rect.Y), int(rect.X+rect.W), int(rect.Y+rect.H))
			crop = crop.Intersect(steady.Bounds())
			if crop.Empty() {
				t.Fatalf("empty live editor bounds: %+v", rect)
			}

			d1, total := diffContent(frame1, steady, crop)
			d2, _ := diffContent(frame2, steady, crop)
			d3, _ := diffContent(frame3, steady, crop)
			t.Logf("bounds=%+v frame1_diff=%d/%d (%.3f%%) frame2_diff=%d/%d (%.3f%%) frame3_diff=%d/%d (%.3f%%)",
				rect, d1, total, float64(d1)*100/float64(total), d2, total, float64(d2)*100/float64(total), d3, total, float64(d3)*100/float64(total))
			if d1 != 0 {
				t.Errorf("frame 1 flashed compared to steady frame: %d/%d pixels differ (%.3f%%)", d1, total, float64(d1)*100/float64(total))
			}
			if d2 != 0 {
				t.Errorf("frame 2 still unstable compared to steady frame: %d/%d pixels differ (%.3f%%)", d2, total, float64(d2)*100/float64(total))
			}
			if d3 != 0 {
				t.Errorf("frame 3 still unstable compared to steady frame: %d/%d pixels differ (%.3f%%)", d3, total, float64(d3)*100/float64(total))
			}
			for _, loc := range tt.Untracked() {
				if strings.Contains(loc, "mdlive") || strings.Contains(loc, "filesview.go") {
					t.Errorf("unexpected untracked read during first switch to live edit: %s", loc)
				}
			}
		})
	}
}

func cloneRGBA(src image.Image) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			dst.Set(x-b.Min.X, y-b.Min.Y, src.At(x, y))
		}
	}
	return dst
}

// TestMarkdownPreviewFirstOpenTableNoFlash 回归测试：
// 首次打开包含宽/中等表格的只读 Markdown 文件时（d.mdColW == 0），
// 表格列宽在首帧绘制前即完成收敛，第 1 帧表格与下方正文坐标和稳态完全一致，无折行跳动。
func TestMarkdownPreviewFirstOpenTableNoFlash(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "FIRST_TABLE.md")
	sample := strings.Join([]string{
		"# 首次打开表格防闪跳",
		"",
		"| 模块 | 负责人 | 详细说明（长度超过 360px 门槛但整体能在版心内按比例折行排开） |",
		"| --- | --- | --- |",
		"| markdown | posse | 首次打开时如果首帧 scrollSize 为 0 会先走 360px 猜宽，第二帧再重算比例把下方标题整块上下顶跳 |",
		"| editor | posse | 通过引擎层 settleSizes 在首帧绘制前收敛 Element.Size，首帧即呈现稳态列宽与行高 |",
		"",
		"## 表格下方锚点标题",
		"",
		"确认表格下方的标题与正文在首次打开第 1 帧就落在最终位置。",
	}, "\n")
	if err := os.WriteFile(mdPath, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})
	tt := newTester(func() { a.build() }, 1040, 760)
	tt.SetScale(1)
	tt.SetDark(true)
	v := a.filesFor(w)
	// 等待文件加载完成后的第一个渲染帧（不做额外 settle，直接抓首帧图）
	until(t, tt, "first md table preview frame", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.mdReadOnly && v.cur.mdPreviewRef != (ui.Element{})
	})
	firstRect, ok := tt.Find("表格下方锚点标题")
	if !ok {
		t.Fatal("anchor heading missing on first preview frame")
	}
	frame1 := cloneRGBA(tt.Image())
	settle(tt)
	steadyRect, ok := tt.Find("表格下方锚点标题")
	if !ok {
		t.Fatal("anchor heading missing on steady frame")
	}
	steady := cloneRGBA(tt.Image())
	if firstRect != steadyRect {
		t.Fatalf("heading jumped after first open frame: first=%+v steady=%+v", firstRect, steadyRect)
	}
	bounds := v.cur.mdPreviewRef.LayoutBounds()
	crop := image.Rect(int(bounds.X), int(bounds.Y), int(bounds.X+bounds.W), int(bounds.Y+bounds.H)).Intersect(steady.Bounds())
	diffPx := 0
	for y := crop.Min.Y; y < crop.Max.Y; y++ {
		for x := crop.Min.X; x < crop.Max.X; x++ {
			c1, c2 := frame1.RGBAAt(x, y), steady.RGBAAt(x, y)
			if absDiffU8(c1.R, c2.R)+absDiffU8(c1.G, c2.G)+absDiffU8(c1.B, c2.B) > 15 {
				diffPx++
			}
		}
	}
	if diffPx != 0 {
		t.Fatalf("first preview open frame differed from steady frame: %d pixels differ", diffPx)
	}
}

// TestCodeEditorGotoLineFirstFrameNoFlash 回归测试：
// 打开代码文件并指定跳行（如搜索结果/定义跳转/CLI 传行号）时，
// 第 1 帧渲染前即完成跳行定位，不会先闪一帧第 1 行再跳到目标行。
func TestCodeEditorGotoLineFirstFrameNoFlash(t *testing.T) {
	root := t.TempDir()
	codePath := filepath.Join(root, "main.go")
	var b strings.Builder
	b.WriteString("package main\n\n")
	for i := 1; i <= 220; i++ {
		b.WriteString("func line_")
		b.WriteString(strings.Repeat("x", 12))
		b.WriteString("() {}\n")
	}
	if err := os.WriteFile(codePath, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, codePath, 160, [2]int{5, 17})
	tt := newTester(func() { a.build() }, 1040, 640)
	tt.SetScale(1)
	tt.SetDark(true)
	v := a.filesFor(w)
	until(t, tt, "first code editor frame", func() bool {
		return v.cur != nil && v.cur.kind == docText && v.cur.edRef != (ui.Element{})
	})
	// 首帧即已消费 gotoLine 且滚动到目标行附近，而非停在文件顶部 scrollY == 0
	if v.cur.gotoLine != 0 {
		t.Fatalf("gotoLine not consumed on first frame: remaining=%d", v.cur.gotoLine)
	}
	firstScroll := v.cur.ed.ScrollY()
	if firstScroll <= 0 {
		t.Fatalf("code editor rendered top of file on first frame: scrollY=%v, want > 0", firstScroll)
	}
	settle(tt)
	steadyScroll := v.cur.ed.ScrollY()
	if firstScroll != steadyScroll {
		t.Fatalf("code editor scroll jumped after first frame: first=%v steady=%v", firstScroll, steadyScroll)
	}
}

// TestDiffViewFirstJumpNoFlash 回归测试：
// 首次打开改动位于较后行号的 Diff 视图时，第 1 帧绘制前即跳至首个改动块，不先闪第 1 行。
func TestDiffViewFirstJumpNoFlash(t *testing.T) {
	a := previewApp(t)
	a.state.SidebarHidden = true
	w := &a.workspaces[0]
	w.Path = t.TempDir()
	a.selected = w.ID

	var oldB, newB strings.Builder
	for i := 1; i <= 200; i++ {
		if i == 150 {
			oldB.WriteString("old value on line 150\n")
			newB.WriteString("new value on line 150\n")
		} else {
			oldB.WriteString("unchanged context line\n")
			newB.WriteString("unchanged context line\n")
		}
	}
	d := newFileDoc("diff:test.go")
	d.kind = docDiff
	d.diff = &diffDoc{
		first:  true,
		loaded: true,
		state: editor.DiffState{
			ExpandUnchanged: true,
			Old:             editor.NewBuffer(oldB.String()),
			New:             editor.NewBuffer(newB.String()),
		},
	}
	v := a.filesFor(w)
	v.docs = append(v.docs, d)
	v.cur = d
	a.selectKey(w, docKey(d), true)

	tt := newTester(func() { a.build() }, 1100, 640)
	tt.SetScale(1)
	tt.SetDark(true)
	if !d.diff.jumped {
		t.Fatal("diff did not jump to first hunk on first frame")
	}
	firstScroll := d.diff.state.ScrollY()
	if firstScroll <= 0 {
		t.Fatalf("diff rendered top of file on first frame: scrollY=%v, want > 0", firstScroll)
	}
	settle(tt)
	steadyScroll := d.diff.state.ScrollY()
	if firstScroll != steadyScroll {
		t.Fatalf("diff scroll jumped after first frame: first=%v steady=%v", firstScroll, steadyScroll)
	}

	// 直接覆盖 gitpanel.go:diffView 路径（文件历史 Diff / diffContentBody 调用）：首帧同样完成跳块，不依赖 16ms 定时器和 d.shown < 2。
	d2 := newFileDoc("diff:history-test.go")
	d2.kind = docDiff
	d2.diff = &diffDoc{
		first:  true,
		loaded: true,
		state: editor.DiffState{
			ExpandUnchanged: true,
			Old:             editor.NewBuffer(oldB.String()),
			New:             editor.NewBuffer(newB.String()),
		},
	}
	tt2 := newTester(func() {
		a.reactive(func() {
			a.diffView(v, d2)
		})
	}, 1100, 640)
	if !d2.diff.jumped {
		t.Fatal("diffView did not jump to first hunk on first frame")
	}
	first2 := d2.diff.state.ScrollY()
	if first2 <= 0 {
		t.Fatalf("diffView rendered top of file on first frame: scrollY=%v, want > 0", first2)
	}
	settle(tt2)
	if steady2 := d2.diff.state.ScrollY(); first2 != steady2 {
		t.Fatalf("diffView scroll jumped after first frame: first=%v steady=%v", first2, steady2)
	}
}

func absDiffU8(a, b uint8) int {
	d := int(a) - int(b)
	if d < 0 {
		return -d
	}
	return d
}

func TestMDLiveWideTableScrollbarFade(t *testing.T) {
	root := t.TempDir()
	mdPath := filepath.Join(root, "WIDE.md")
	header := "| Col1 | Col2 | Col3 | Col4 | Col5 | Col6 | Col7 | Col8 | Col9 | Col10 |\n"
	sep := "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n"
	row := "| alpha-wide-cell | beta-wide-cell | gamma-wide-cell | delta-wide-cell | epsilon-wide-cell | zeta-wide-cell | eta-wide-cell | theta-wide-cell | iota-wide-cell | kappa-wide-cell |\n"
	if err := os.WriteFile(mdPath, []byte("# 宽表格\n\n顶部正文行。\n\n"+header+sep+strings.Repeat(row, 3)), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.openFile(w, mdPath, 0, [2]int{})

	tt := newTester(func() { a.build() }, 960, 720)
	v := a.filesFor(w)
	until(t, tt, "md loaded", func() bool { return v.cur != nil && v.cur.kind == docText && v.cur.ed.Buffer != nil })
	d := v.cur
	d.preview, d.mdReadOnly = true, false
	a.markDirty()
	until(t, tt, "wide table laid out", func() bool { return len(d.mdLive.wideTables) > 0 && d.mdLive.ref.Bounds().W > 0 })

	lv := &d.mdLive
	hit := lv.wideTables[0]
	tbl := &d.ensureLiveDoc().tables[hit.tableIdx]
	taRect := lv.ref.Bounds()
	ox, oy, _ := lv.lines.ContentOrigin()
	toScreen := func(cx, cy float32) ui.Point {
		return ui.Point{X: taRect.X + ox + cx, Y: taRect.Y + oy - lv.lines.Scroll() + cy}
	}
	tableCenter := toScreen(hit.rect.X+hit.rect.W/2, hit.rect.Y+16)
	barCenter := toScreen(hit.barRect.X+hit.barRect.W/2, hit.barRect.Y+hit.barRect.H/2)

	// 1. 悬停表格内部隐藏；悬停底部滚动条热区淡入、离开淡出并注销引擎动画。
	tt.MoveTo(tableCenter)
	tt.Frame()
	if tbl.barFade.Opacity() != 0 || lv.hoverTableIdx != 0 {
		t.Fatalf("interior hover: idx=%d opacity=%v", lv.hoverTableIdx, tbl.barFade.Opacity())
	}
	tt.MoveTo(barCenter)
	tt.Advance(40 * time.Millisecond)
	if a := tbl.barFade.Opacity(); a <= 0 || a >= 1 {
		t.Fatalf("bar hover fade-in: opacity=%v", a)
	}
	tt.MoveTo(tableCenter)
	tt.Advance(ui.ScrollbarHoverFadeOut + 40*time.Millisecond)
	if tbl.barFade.Opacity() != 0 || tbl.barFade.Active() {
		t.Fatalf("bar leave settled: opacity=%v active=%v", tbl.barFade.Opacity(), tbl.barFade.Active())
	}

	// 2. 横向滚轮淡入停留淡出；ReduceMotion 单帧瞬切；卸载注销引擎且零 Untracked 读取。
	tt.Wheel(tableCenter, 80, 0, false, 0)
	tt.Advance(40 * time.Millisecond)
	if tbl.scrollX <= 0 || tbl.barFade.Opacity() <= 0 {
		t.Fatalf("horizontal wheel: scrollX=%v opacity=%v", tbl.scrollX, tbl.barFade.Opacity())
	}
	tt.Advance(ui.ScrollbarFadeIn + ui.ScrollbarFlashHold + ui.ScrollbarFlashFadeOut + 50*time.Millisecond)
	if tbl.barFade.Opacity() != 0 || tbl.barFade.Active() {
		t.Fatalf("wheel fade-out: opacity=%v active=%v", tbl.barFade.Opacity(), tbl.barFade.Active())
	}
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()
	tt.MoveTo(barCenter)
	tt.Frame()
	if tbl.barFade.Opacity() != 1 || tbl.barFade.Active() {
		t.Fatalf("ReduceMotion bar hover: opacity=%v active=%v", tbl.barFade.Opacity(), tbl.barFade.Active())
	}
	tt.SetPreferences(ui.Preferences{})
	tt.MoveTo(tableCenter)
	tt.Frame()
	tt.MoveTo(barCenter)
	tt.Frame()
	d.mdReadOnly = true
	a.markDirty()
	tt.Frame()
	if tbl.barFade.Active() || lv.hoverTableIdx != 0 {
		t.Fatalf("unmount cleanup: active=%v hoverIdx=%d", tbl.barFade.Active(), lv.hoverTableIdx)
	}
	for _, loc := range tt.Untracked() {
		base := filepath.Base(loc)
		if strings.Contains(base, "mdlive") || strings.Contains(base, "scrollbar") {
			t.Fatalf("unexpected untracked read: %s", loc)
		}
	}
}
