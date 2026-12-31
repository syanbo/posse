package app

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/history"
	"posse/locales"
)

func encodeTestPNG(t *testing.T, w, h int, fill color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, fill)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestMarkdownTableToMarkdownAndFullWidth(t *testing.T) {
	src := "| 项目 | 使用情况 |\n| :--- | ---: |\n| 硬盘总容量 | 994.6 GB |\n| **硬盘剩余** | `1.8 GB` |\n"
	bs := parseMarkdown(src)
	if len(bs) != 1 || bs[0].kind != mdTable {
		t.Fatalf("expected single mdTable, got %+v", bs)
	}
	gotMD := tableToMarkdown(bs[0])
	if !strings.Contains(gotMD, "| 项目 | 使用情况 |") ||
		!strings.Contains(gotMD, "| --- | ---: |") ||
		!strings.Contains(gotMD, "| **硬盘剩余** | `1.8 GB` |") {
		t.Fatalf("unexpected tableToMarkdown output:\n%s", gotMD)
	}

	// 宽度富足（700pt）时，短表不再缩成 FitContent 窄盒子，而应铺满容器宽度。
	tt := newTester(func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
			mdView{size: 14}.page(bs)
		})
	}, 700, 400)
	tt.Frame()
	tt.Frame()

	rightCell, ok := tt.Find("994.6 GB")
	if !ok {
		t.Fatal("missing table cell 994.6 GB")
	}
	if rightCell.X+rightCell.W < 620 {
		t.Fatalf("short table should fill available width (~700pt), got right edge %.1f (rect=%+v)", rightCell.X+rightCell.W, rightCell)
	}
}

func TestMarkdownFileLinkUnifiedOptionBAndIntactInlineCodeSearch(t *testing.T) {
	dir := t.TempDir()
	goPath := filepath.Join(dir, "sample.go")
	if err := os.WriteFile(goPath, []byte("package sample\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	th := posseTheme(true)
	v := mdView{
		words:        []string{"design"},
		size:         14,
		theme:        th,
		fileLink:     func(string) func() { return func() {} },
		codeFileLink: func(string) (string, func()) { return goPath, func() {} },
	}
	var explicitSpan, codeFileSpan ui.Span
	var inlineCodeSpans []ui.Span
	tt := newTester(func() {
		explicitSpan = v.inlineSpan(mdInline{text: "sample.go", url: goPath})
		codeFileSpan = v.inlineSpan(mdInline{text: "internal/app/sample.go", style: mdMono})
		inlineCodeSpans = v.spans(mdInline{text: "macos-design-guidelines", style: mdMono})
		bs := parseMarkdown("建议用 `impeccable`，`macos-design-guidelines` 核对 [sample.go](" + goPath + ") 与 `internal/app/sample.go`。")
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(16)).Children(func() {
			v.page(bs)
		})
	}, 760, 200)
	tt.SetDark(true)
	tt.Frame()
	tt.Frame()

	// 方案 B：显式文件链接与反引号真实路径统一为无底色等宽蓝字。
	p := colors(th)
	r1 := mygostyle.Resolve(explicitSpan.Style)
	r2 := mygostyle.Resolve(codeFileSpan.Style)
	if r1.Font() != monoFont || r2.Font() != monoFont {
		t.Fatalf("both file links should use monoFont, got explicit=%q codeFile=%q", r1.Font(), r2.Font())
	}
	if r1.TextColor() != p.sky || r2.TextColor() != p.sky {
		t.Fatalf("both file links should use p.sky, got explicit=%+v codeFile=%+v want=%+v", r1.TextColor(), r2.TextColor(), p.sky)
	}
	if r1.Background().IsSet() || r2.Background().IsSet() {
		t.Fatalf("option B file links must not paint background capsule: explicit=%+v codeFile=%+v", r1.Background(), r2.Background())
	}
	// 行内代码搜索高亮走 TextHighlight 叠画，不再把单个胶囊拆成 3 个带 Padding/Radius 的分片。
	if len(inlineCodeSpans) != 1 || inlineCodeSpans[0].Text != "macos-design-guidelines" {
		t.Fatalf("inline code span should stay intact without splitting: got %+v", inlineCodeSpans)
	}
}

func TestLightboxFullStageNoGlobalRevBumpAndMediaRouting(t *testing.T) {
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "wide.png")
	pngData := encodeTestPNG(t, 1768, 434, color.RGBA{R: 30, G: 36, B: 48, A: 255})
	if err := os.WriteFile(imgPath, pngData, 0o644); err != nil {
		t.Fatal(err)
	}
	goPath := filepath.Join(dir, "main.go")
	if err := os.WriteFile(goPath, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.workspaces[0].Path = dir
	a.indexWorkspaces()
	a.selected = a.workspaces[0].ID

	tt := newTester(func() {
		a.bindWindowCtx(ui.Current())
		a.runPending()
		a.build()
	}, 1200, 800)
	tt.SetDark(true)
	settle(tt)

	revBefore := a.sigs.rev.Peek()

	// 1. 点击本地图片链接默认进入近全屏媒体浮层，不新开文件标签页且不推进全局 rev（零闪烁）。
	a.openChangedChatFileFor("", nil, imgPath, 0)
	until(t, tt, "local image lightbox loaded", func() bool {
		return a.discView.open && a.discView.bm != nil && a.discView.info.bytes == int64(len(pngData))
	})
	settle(tt)

	if revAfterOpen := a.sigs.rev.Peek(); revAfterOpen != revBefore {
		t.Fatalf("opening/loading image lightbox bumped global rev (%d -> %d), which causes window flash", revBefore, revAfterOpen)
	}
	panelRect, ok := tt.Find(filepath.Base(imgPath))
	if !ok {
		t.Fatal("lightbox missing image label")
	}
	closeRect, ok := tt.Find(locales.In("zh-Hans").CommonClose())
	if !ok {
		t.Fatal("lightbox missing close button")
	}
	if closeRect.X+closeRect.W > 1200 || closeRect.X < 900 {
		t.Fatalf("near-fullscreen lightbox close button out of expected right toolbar bounds: panel=%+v close=%+v", panelRect, closeRect)
	}
	if !tt.HasText("1768 × 434") || !tt.HasText("PNG") {
		t.Fatalf("lightbox missing image pixel/format/size metadata: texts=%v", tt.Texts())
	}

	// 缩放与关闭同样不推进全局 rev。
	if err := tt.Click(locales.In("zh-Hans").ImagesZoomIn()); err != nil {
		t.Fatalf("click zoom in: %v", err)
	}
	settle(tt)
	if err := tt.Click(locales.In("zh-Hans").CommonClose()); err != nil {
		t.Fatalf("click close: %v", err)
	}
	settle(tt)
	if a.discView.open || a.discView.bm != nil {
		t.Fatalf("lightbox did not close cleanly: open=%v bm=%v", a.discView.open, a.discView.bm != nil)
	}
	if revAfterClose := a.sigs.rev.Peek(); revAfterClose != revBefore {
		t.Fatalf("zooming/closing lightbox bumped global rev (%d -> %d)", revBefore, revAfterClose)
	}

	// 2. 表格与代码块放大弹窗同样不推进全局 rev。
	tbl := parseMarkdown("| A | B |\n|---|---:|\n| foo | 123 |\n")[0]
	a.openMDTablePreview(tbl)
	settle(tt)
	if !a.mdPreview.open || !tt.HasText(locales.In("zh-Hans").MarkdownTableTitle()) {
		t.Fatalf("table preview modal did not open: open=%v texts=%v", a.mdPreview.open, tt.Texts())
	}
	a.closeMDPreview()
	settle(tt)

	a.openMDCodePreview("fmt.Println(\"hi\")", "go")
	settle(tt)
	if !a.mdPreview.open || !tt.HasText("go") {
		t.Fatalf("code preview modal did not open: open=%v texts=%v", a.mdPreview.open, tt.Texts())
	}
	a.closeMDPreview()
	settle(tt)

	if revAfterMD := a.sigs.rev.Peek(); revAfterMD != revBefore {
		t.Fatalf("table/code preview modals bumped global rev (%d -> %d)", revBefore, revAfterMD)
	}

	// 3. 普通代码文件仍走文件标签页，不误进媒体浮层。
	a.openChangedChatFileFor("", nil, goPath, 1)
	if a.discView.open {
		t.Fatal("code file link should open file tab, not media lightbox")
	}
}

func TestChatQueueLightboxSymmetricDockZeroJitter(t *testing.T) {
	dir := t.TempDir()
	names := []string{
		"a.png",
		"very-long-screenshot-filename-for-jitter-check.png",
		"z.png",
	}
	var atts []chatAttachment
	for i, name := range names {
		p := filepath.Join(dir, name)
		data := encodeTestPNG(t, 640+i*120, 360, color.RGBA{R: uint8(40 + i*40), G: 80, B: 120, A: 255})
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		atts = append(atts, chatAttachment{
			Path:    p,
			Name:    name,
			IsImage: true,
		})
	}

	a := previewApp(t)
	cv := &sessionCardView{compSig: ui.NewSignal(uint64(1))}
	cv.initLightbox()
	cv.comp.atts = atts
	if a.cardViews == nil {
		a.cardViews = map[string]*sessionCardView{}
	}
	a.cardViews["t1"] = cv

	tt := newTester(func() {
		a.bindWindowCtx(ui.Current())
		a.runPending()
		ui.Box().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill)).Children(func() {
			a.chatImageLightbox(ui.Current(), "t1", cv)
		})
	}, 1100, 720)
	tt.SetDark(true)

	a.openChatDraftLightbox("t1", cv, 0)
	until(t, tt, "first draft slide loaded", func() bool {
		return cv.lightbox.open && cv.lightbox.fullBitmap != nil && tt.HasText("640 × 360")
	})
	settle(tt)

	// 测量中间缩略图条（首尾缩略图按钮外包中点）在切图前后的水平中心。
	centerOf := func() float32 {
		r0, ok0 := tt.Find("#1 " + names[0])
		r2, ok2 := tt.Find("#3 " + names[2])
		if !ok0 || !ok2 {
			t.Fatalf("missing thumb buttons: ok0=%v ok2=%v texts=%v", ok0, ok2, tt.Texts())
		}
		return (r0.X + r2.X + r2.W) / 2
	}
	c0 := centerOf()

	a.selectChatLightboxIndex("t1", cv, 1)
	until(t, tt, "second draft slide loaded", func() bool {
		return cv.lightbox.index == 1 && cv.lightbox.fullPath == atts[1].Path && cv.lightbox.fullBitmap != nil
	})
	settle(tt)
	c1 := centerOf()

	a.selectChatLightboxIndex("t1", cv, 2)
	until(t, tt, "third draft slide loaded", func() bool {
		return cv.lightbox.index == 2 && cv.lightbox.fullPath == atts[2].Path && cv.lightbox.fullBitmap != nil
	})
	settle(tt)
	c2 := centerOf()

	if math.Abs(float64(c0-c1)) > 1 || math.Abs(float64(c1-c2)) > 1 {
		t.Fatalf("center thumbnail strip jittered across slides: c0=%.2f c1=%.2f c2=%.2f", c0, c1, c2)
	}
}

func TestChatPolishOffscreenVisualVerify(t *testing.T) {
	outDir := os.Getenv("POSSE_POLISH_VERIFY_DIR")
	if outDir == "" {
		return
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	goPath := filepath.Join(dir, "markdown_test.go")
	_ = os.WriteFile(goPath, []byte("package app\n"), 0o644)
	widePNG := encodeTestPNG(t, 1768, 434, color.RGBA{R: 26, G: 32, B: 42, A: 255})
	imgPath := filepath.Join(dir, "wide-demo.png")
	_ = os.WriteFile(imgPath, widePNG, 0o644)

	a := previewApp(t)
	a.workspaces[0].Path = dir
	a.indexWorkspaces()
	cv := &sessionCardView{
		historyHitRowID: "g1",
		opened:          map[string]bool{"g1": true},
		findOpen:        true,
		findQuery:       "design",
	}
	grp := &chatStepGroup{
		ID: "g1",
		Items: []chatStepItem{
			{ID: "t1", Kind: "tool", ToolName: "Shell", Summary: `mdfind -onlyin /Users/dengbo 'frontend-rails' | head`, Done: true},
			{ID: "t2", Kind: "tool", ToolName: "Shell", Summary: `npx --yes skills add ehmo/platform-design-skills --skill macos-design-guidelines`, Done: true},
		},
	}
	md := parseMarkdown(
		"建议用 `impeccable` 做主设计，`macos-design-guidelines` 核对桌面交互，同时对齐 [markdown_test.go](" + goPath + ") 与 `markdown_test.go`。\n\n" +
			"### 当前状态\n\n" +
			"| 项目 | 使用情况 |\n| :--- | ---: |\n| 硬盘总容量 | 994.6 GB |\n| 硬盘剩余 | **1.8 GB** |\n| 物理内存 | 24 GB |\n\n" +
			"### 硬盘占用大户\n\n" +
			"| 项目 | 占用 |\n| :--- | ---: |\n| **Go 编译缓存** | **256 GiB** |\n| 桌面（含开发项目） | 194 GiB |\n",
	)

	for _, tc := range []struct {
		name string
		dark bool
	}{{"dark", true}, {"light", false}} {
		tt := newTester(func() {
			a.bindWindowCtx(ui.Current())
			ui.DynamicOn(func() *ui.Theme {
				return currentTheme(ui.Current())
			}, func(th *ui.Theme) {
				ui.Column().Style(
					mygostyle.Width(mygostyle.Fill),
					mygostyle.Height(mygostyle.Fill),
					mygostyle.Background(colors(th).card),
					mygostyle.Padding(24),
					mygostyle.Gap(12),
				).Children(func() {
					a.renderChatStepGroup("", cv, grp, false, true)
					a.transcriptColumn(func() {
						a.withMDPreviewHooks(mdView{
							words:    []string{"design"},
							size:     14,
							thinRule: true,
							theme:    th,
							fileLink: func(string) func() { return func() {} },
							codeFileLink: func(raw string) (string, func()) {
								if raw == "markdown_test.go" {
									return goPath, func() {}
								}
								return "", nil
							},
						}, "", cv).page(md)
					})
				})
			})
		}, 920, 760)
		tt.SetDark(tc.dark)
		tt.Frame()
		tt.Frame()
		var buf bytes.Buffer
		if err := png.Encode(&buf, tt.Image()); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(outDir, "chat-polish-"+tc.name+".png"), buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// 另存一张 92%×90% 近全屏大图浮层核验图
	a.openAsyncImageMeta("wide-demo.png", a.request(), func(ctx context.Context) (ui.ImageSource, imageInfo, error) {
		bm, _, _, err := decodeMDImageLimit(widePNG, "wide-demo.png", chatImageLightboxMaxPixels)
		if err != nil {
			return nil, imageInfo{}, err
		}
		return bm, imageBytesMeta(widePNG, "wide-demo.png", 1768, 434), nil
	})
	ttLB := newTester(func() {
		a.bindWindowCtx(ui.Current())
		a.runPending()
		a.build()
	}, 1100, 720)
	ttLB.SetDark(true)
	until(t, ttLB, "lightbox visual snapshot ready", func() bool {
		return a.discView.open && a.discView.bm != nil
	})
	settle(ttLB)
	var lbBuf bytes.Buffer
	if err := png.Encode(&lbBuf, ttLB.Image()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "lightbox-dark.png"), lbBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = history.Session{}
}
