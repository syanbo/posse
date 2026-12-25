package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/files"
)

func TestExtractHTMLTitle(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{"plain", "<html><head><title>Posse Architecture</title></head></html>", "Posse Architecture"},
		{"caseAndAttrs", "<!doctype html><HEAD><TITLE lang=\"zh\">\n  架构 &amp; 设计\n</TITLE></HEAD>", "架构 & 设计"},
		{"skipTitleLikeTag", "<titlebar>nope</titlebar><title>Real Page</title>", "Real Page"},
		{"missing", "<html><body><h1>No Title</h1></body></html>", ""},
	}
	for _, tc := range cases {
		if got := extractHTMLTitle(tc.src); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func newWebHistoryTestApp(t *testing.T, home string) *app {
	t.Helper()
	t.Cleanup(flushUIStateSaves)
	return &app{
		home:         home,
		activeTerm:   map[string]string{},
		sectionsOpen: map[string]*bool{},
		lastStatus:   map[string]string{},
		fontSize:     defaultFontSize,
		editorSize:   defaultEditorFontSize,
	}
}

func TestWebHistoryPersistenceAndMerge(t *testing.T) {
	home := t.TempDir()
	htmlPath := filepath.Join(t.TempDir(), "report.html")
	if err := os.WriteFile(htmlPath, []byte("<html><head><title>架构复盘</title></head></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := newWebHistoryTestApp(t, home)
	a.projects = []project{{ID: "p1", Name: "Posse"}}
	w := &workspace{ID: "w1", ProjectID: "p1", Name: "main", Path: t.TempDir()}
	a.workspaces = []workspace{*w}
	a.indexWorkspaces()

	// 忽略临时协议
	a.recordWebHistoryVisit("about:blank", "", w)
	a.recordWebHistoryVisit("data:text/html,hi", "", w)
	a.recordWebHistoryVisit("blob:https://example.com/1", "", w)
	if len(a.webHistory().entries) != 0 {
		t.Fatalf("temporary URLs should be ignored: %+v", a.webHistory().entries)
	}

	// 记录网页并更新标题、星标
	a.recordWebHistoryVisit("http://localhost:3000/dashboard", "", w)
	a.updateWebHistoryTitle("http://localhost:3000/dashboard", "Local Console", w)
	if !a.toggleWebURLStar("http://localhost:3000/dashboard", "Local Console", w) {
		t.Fatal("expected localhost URL to be starred")
	}

	// 同一本地 HTML 先走 file:// 再走文件预览，应合并为同一条且保留星标
	a.recordWebHistoryVisit(fileURL(htmlPath), "Old Title", w)
	if !a.toggleLocalHTMLStar(htmlPath, "", w) {
		t.Fatal("expected local html to be starred")
	}
	a.recordLocalHTMLHistoryVisit(htmlPath, "架构复盘", w)

	flushUIStateSaves()

	// 重新加载验证落盘与合并结果
	a2 := newWebHistoryTestApp(t, home)
	entries := a2.webHistory().entries
	if len(entries) != 2 {
		t.Fatalf("loaded entries = %d, want 2: %+v", len(entries), entries)
	}
	var gotHTML, gotWeb *webHistoryEntry
	for i := range entries {
		switch entries[i].Kind {
		case webHistoryKindHTML:
			gotHTML = &entries[i]
		case webHistoryKindWeb:
			gotWeb = &entries[i]
		}
	}
	if gotHTML == nil || !gotHTML.Starred || gotHTML.OpenMode != webHistoryOpenPreview || gotHTML.Title != "架构复盘" || gotHTML.Visits != 2 {
		t.Fatalf("unexpected merged HTML entry: %+v", gotHTML)
	}
	if gotWeb == nil || !gotWeb.Starred || gotWeb.Title != "Local Console" || gotWeb.Project != "Posse" {
		t.Fatalf("unexpected web entry: %+v", gotWeb)
	}
}

func TestWebHistoryTrimAndClearKeepsStarred(t *testing.T) {
	a := newWebHistoryTestApp(t, t.TempDir())
	now := time.Now()
	st := a.webHistory()
	st.entries = append(st.entries, webHistoryEntry{
		Key:       "https://keep.example.com",
		Kind:      webHistoryKindWeb,
		OpenMode:  webHistoryOpenWeb,
		URL:       "https://keep.example.com",
		Title:     "Keep Me",
		Starred:   true,
		VisitedAt: now.Add(-100 * 24 * time.Hour),
		Visits:    1,
	})
	for i := 0; i < webHistoryMaxUnstarred+25; i++ {
		u := fmt.Sprintf("https://example.com/%d", i)
		st.entries = append(st.entries, webHistoryEntry{
			Key:       u,
			Kind:      webHistoryKindWeb,
			OpenMode:  webHistoryOpenWeb,
			URL:       u,
			Title:     fmt.Sprintf("Page %d", i),
			VisitedAt: now.Add(-time.Duration(i) * time.Minute),
			Visits:    1,
		})
	}
	sortAndTrimWebHistory(&st.entries)
	if len(st.entries) != webHistoryMaxUnstarred+1 {
		t.Fatalf("trimmed len = %d, want %d", len(st.entries), webHistoryMaxUnstarred+1)
	}
	if !a.isWebURLStarred("https://keep.example.com") {
		t.Fatal("starred entry must survive trimming")
	}

	a.clearUnstarredWebHistory()
	if len(st.entries) != 1 || !st.entries[0].Starred || st.entries[0].URL != "https://keep.example.com" {
		t.Fatalf("clear should keep starred entries only: %+v", st.entries)
	}
}

func TestWebHistoryOpenModesAndLocalHTMLCollection(t *testing.T) {
	wsDir := t.TempDir()
	extDir := t.TempDir()
	wsHTML := filepath.Join(wsDir, "demo.html")
	extHTML := filepath.Join(extDir, "explainer.html")
	missingHTML := filepath.Join(extDir, "gone.html")
	if err := os.WriteFile(wsHTML, []byte("<html><head><title>Workspace Demo</title></head><body>hi</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(extHTML, []byte("<html><head><title>Agent Explainer</title></head><body>hi</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := newWebHistoryTestApp(t, t.TempDir())
	a.projects = []project{{ID: "p1", Name: "Posse"}}
	a.workspaces = []workspace{{ID: "w1", ProjectID: "p1", Name: "main", Path: wsDir}}
	a.indexWorkspaces()
	w := a.workspace("w1")

	// 打开工作区 HTML 与外部临时预览 HTML，再经 applyContent 更新标题
	a.openFile(w, wsHTML, 0, [2]int{})
	fv := a.filesFor(w)
	a.applyContent(fv.cur, files.Content{Kind: files.Text, Text: "<html><head><title>Workspace Demo</title></head></html>"}, nil)
	a.openPreviewFile(extHTML, 0, [2]int{})
	a.applyContent(a.preview.cur, files.Content{Kind: files.Text, Text: "<html><head><title>Agent Explainer</title></head></html>"}, nil)
	// 关掉所有文件标签模拟几天后再找回来
	a.closeDocs(fv, append([]*fileDoc(nil), fv.docs...))
	a.closePreviewBoard()

	starred, recent := a.filterWebHistory("explainer", webFilterHTML)
	if len(starred) != 0 || len(recent) != 1 || recent[0].Title != "Agent Explainer" || recent[0].OpenMode != webHistoryOpenPreview {
		t.Fatalf("expected recorded preview html, got starred=%+v recent=%+v", starred, recent)
	}

	// 方案 A：在空白网页标签点开外部预览型 HTML，原地替换空白标签为临时文件预览标签
	a.openNewWeb(w)
	blankDoc := a.filesFor(w).cur
	if blankDoc == nil || blankDoc.web == nil {
		t.Fatal("expected blank web tab")
	}
	a.openWebHistoryEntry(w, blankDoc, recent[0], "")
	fv = a.filesFor(w)
	if len(fv.docs) != 1 || fv.cur == nil || fv.cur.web != nil || fv.cur.path != extHTML || !fv.cur.ephemeral {
		t.Fatalf("expected blank web tab replaced in place by ephemeral html preview: docs=%d cur=%+v", len(fv.docs), fv.cur)
	}

	// 方案 A 右键改用网页标签打开本地 HTML
	a.openNewWeb(w)
	blank2 := a.filesFor(w).cur
	a.openWebHistoryEntry(w, blank2, recent[0], webHistoryOpenWeb)
	if blank2.web.url != fileURL(extHTML) {
		t.Fatalf("expected web tab url %q, got %q", fileURL(extHTML), blank2.web.url)
	}

	// 已删除文件点开时报错提示且不替换空白页
	a.openNewWeb(w)
	blank3 := a.filesFor(w).cur
	a.openWebHistoryEntry(w, blank3, webHistoryEntry{
		Key:      "file:" + missingHTML,
		Kind:     webHistoryKindHTML,
		OpenMode: webHistoryOpenPreview,
		URL:      fileURL(missingHTML),
		Path:     missingHTML,
		Title:    "Gone Page",
	}, "")
	if a.err == "" || !strings.Contains(a.err, "gone.html") {
		t.Fatalf("expected missing file error, got %q", a.err)
	}
	if a.filesFor(w).cur != blank3 {
		t.Fatal("missing file should keep blank web tab open")
	}
}

func TestWebStartViewFilterAndKeyboard(t *testing.T) {
	a := newWebHistoryTestApp(t, t.TempDir())
	a.projects = []project{{ID: "p1", Name: "Posse"}}
	a.workspaces = []workspace{{ID: "w1", ProjectID: "p1", Name: "main", Path: t.TempDir()}}
	a.indexWorkspaces()
	w := a.workspace("w1")
	now := time.Now()
	st := a.webHistory()
	st.entries = []webHistoryEntry{
		{
			Key:       "https://docs.example.com/guide",
			Kind:      webHistoryKindWeb,
			OpenMode:  webHistoryOpenWeb,
			URL:       "https://docs.example.com/guide",
			Title:     "Design Guide",
			Project:   "Posse",
			Starred:   true,
			VisitedAt: now.Add(-2 * time.Hour),
			Visits:    3,
		},
		{
			Key:       "http://localhost:5173",
			Kind:      webHistoryKindWeb,
			OpenMode:  webHistoryOpenWeb,
			URL:       "http://localhost:5173",
			Title:     "Vite Dev Server",
			Project:   "Posse",
			VisitedAt: now.Add(-10 * time.Minute),
			Visits:    1,
		},
	}

	a.openNewWeb(w)
	d := a.filesFor(w).cur
	wd := d.web

	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { a.webView(w, d) })
		})
	}, 900, 640)
	tt.Frame()

	if !tt.HasText("已星标") || !tt.HasText("Design Guide") || !tt.HasText("Vite Dev Server") {
		t.Fatalf("expected starred and recent entries rendered, texts=%v", tt.Texts())
	}

	// 地址栏输入非网址关键词，实时过滤且默认高亮第一条，按回车直接加载
	wd.addr = "vite"
	a.markDirty()
	tt.Frame()
	if tt.HasText("Design Guide") || !tt.HasText("Vite Dev Server") {
		t.Fatalf("expected address bar query to filter history, texts=%v", tt.Texts())
	}
	tt.Key(0, ui.KeyEnter)
	if wd.url != "http://localhost:5173" {
		t.Fatalf("Return on non-URL filter should open first match, got url=%q", wd.url)
	}

	// 另开空白页测试 ↓ 选择星标项后按回车打开，以及 Esc 清除选中
	a.openNewWeb(w)
	d2 := a.filesFor(w).cur
	wd2 := d2.web
	tt2 := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { a.webView(w, d2) })
		})
	}, 900, 640)
	tt2.Frame()
	tt2.Key(0, ui.KeyDown)
	if wd2.homeSel != 1 {
		t.Fatalf("first Down should select index 1, got %d", wd2.homeSel)
	}
	tt2.Key(0, ui.KeyDown)
	if wd2.homeSel != 2 {
		t.Fatalf("second Down should select index 2, got %d", wd2.homeSel)
	}
	tt2.Key(0, ui.KeyEscape)
	if wd2.homeSel != 0 {
		t.Fatalf("Esc should clear selection, got %d", wd2.homeSel)
	}
	tt2.Key(0, ui.KeyDown)
	tt2.Key(0, ui.KeyEnter)
	if wd2.url != "https://docs.example.com/guide" {
		t.Fatalf("Down + Return should open starred entry first, got url=%q", wd2.url)
	}

	// 切换「本地 HTML」筛选时网页记录不再显示，提示当前分类为空
	a.openNewWeb(w)
	d3 := a.filesFor(w).cur
	tt3 := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { a.webView(w, d3) })
		})
	}, 900, 640)
	tt3.Frame()
	if err := tt3.Click("本地 HTML"); err != nil {
		t.Fatalf("click local html filter: %v", err)
	}
	tt3.Frame()
	if !tt3.HasText("当前分类下还没有页面") {
		t.Fatalf("expected empty category hint, texts=%v", tt3.Texts())
	}
}

func TestWebAndHTMLToolbarStarButtons(t *testing.T) {
	wsDir := t.TempDir()
	htmlPath := filepath.Join(wsDir, "note.html")
	if err := os.WriteFile(htmlPath, []byte("<html><head><title>本地笔记</title></head></html>"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := newWebHistoryTestApp(t, t.TempDir())
	a.projects = []project{{ID: "p1", Name: "Posse"}}
	a.workspaces = []workspace{{ID: "w1", ProjectID: "p1", Name: "main", Path: wsDir}}
	a.indexWorkspaces()
	w := a.workspace("w1")

	// 网页工具栏星标按钮切换
	a.openNewWeb(w)
	webDocTab := a.filesFor(w).cur
	webDocTab.web.url = "https://example.com/article"
	webDocTab.web.title = "Example Article"
	ttWeb := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { a.webView(w, webDocTab) })
		})
	}, 900, 500)
	ttWeb.Frame()
	if err := ttWeb.Click("星标"); err != nil {
		t.Fatalf("click web toolbar star: %v", err)
	}
	ttWeb.Frame()
	if !a.isWebURLStarred("https://example.com/article") {
		t.Fatal("expected web toolbar star button to star current URL")
	}
	if err := ttWeb.Click("取消星标"); err != nil {
		t.Fatalf("click web toolbar unstar: %v", err)
	}
	if a.isWebURLStarred("https://example.com/article") {
		t.Fatal("expected web toolbar unstar button to remove star")
	}

	// 本地 HTML 预览顶栏星标按钮切换
	a.openFile(w, htmlPath, 0, [2]int{})
	fv := a.filesFor(w)
	htmlTab := fv.cur
	a.applyContent(htmlTab, files.Content{Kind: files.Text, Text: "<html><head><title>本地笔记</title></head></html>"}, nil)
	ttHTML := newTester(func() {
		a.reactive(func() {
			ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { a.docBar(w, fv, htmlTab) })
		})
	}, 900, 120)
	ttHTML.Frame()
	if err := ttHTML.Click("星标"); err != nil {
		t.Fatalf("click html docBar star: %v", err)
	}
	ttHTML.Frame()
	if !a.isLocalHTMLStarred(htmlPath) {
		t.Fatal("expected html docBar star button to star local HTML")
	}

	// HTML 预览顶栏应提供刷新按钮，点击时重载预览页；切到源码视图后隐藏刷新按钮
	htmlTab.page = &htmlPage{view: &mygo.WebView{}}
	var reloaded int
	prevDestroyed := htmlViewDestroyed
	htmlViewDestroyed = func(wv *mygo.WebView) bool { return wv == nil }
	prevReload := reloadHTMLPage
	reloadHTMLPage = func(wv *mygo.WebView, hard bool) {
		if wv != htmlTab.page.view || hard {
			t.Fatalf("unexpected reloadHTMLPage call: sameView=%v hard=%v", wv == htmlTab.page.view, hard)
		}
		reloaded++
	}
	t.Cleanup(func() {
		htmlViewDestroyed = prevDestroyed
		reloadHTMLPage = prevReload
	})
	refreshLabel := a.withKey(L().CommonRefresh(), "webReload")
	refreshRect, ok := ttHTML.Find(refreshLabel)
	if !ok {
		t.Fatalf("missing html docBar refresh button %q", refreshLabel)
	}
	if starRect, ok := ttHTML.Find("取消星标"); ok && refreshRect.X >= starRect.X {
		t.Fatalf("expected refresh button on left before path/star: refresh.X=%v star.X=%v", refreshRect.X, starRect.X)
	}
	if err := ttHTML.Click(refreshLabel); err != nil {
		t.Fatalf("click html docBar refresh (%q): %v", refreshLabel, err)
	}
	ttHTML.Frame()
	if reloaded != 1 {
		t.Fatalf("html refresh clicks = %d, want 1", reloaded)
	}
	if err := ttHTML.Click("查看源码"); err != nil {
		t.Fatalf("switch html to source: %v", err)
	}
	ttHTML.Frame()
	if _, ok := ttHTML.Find(refreshLabel); ok {
		t.Fatal("expected html refresh button hidden in source view")
	}
}

func TestPreviewWebHistory(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("POSSE_PREVIEW_DIR not set")
	}
	dir := t.TempDir()
	htmlA := filepath.Join(dir, "arch-explainer.html")
	htmlB := filepath.Join(dir, "perf-report.html")
	_ = os.WriteFile(htmlA, []byte("<html><head><title>Posse 插件架构图解</title></head></html>"), 0o600)
	_ = os.WriteFile(htmlB, []byte("<html><head><title>历史页首屏性能分析</title></head></html>"), 0o600)

	now := time.Now()
	for _, dark := range []bool{false, true} {
		a := previewApp(t)
		a.home = t.TempDir()
		w := a.workspace("w1")
		a.selected = w.ID
		a.openNewWeb(w)
		d := a.filesFor(w).cur
		st := a.webHistory()
		st.entries = []webHistoryEntry{
			{
				Key:       "file:" + htmlA,
				Kind:      webHistoryKindHTML,
				OpenMode:  webHistoryOpenPreview,
				URL:       fileURL(htmlA),
				Path:      htmlA,
				Title:     "Posse 插件架构图解",
				Project:   "Apps",
				Starred:   true,
				VisitedAt: now.Add(-35 * time.Minute),
				Visits:    4,
			},
			{
				Key:       "http://localhost:3000/docs",
				Kind:      webHistoryKindWeb,
				OpenMode:  webHistoryOpenWeb,
				URL:       "http://localhost:3000/docs",
				Title:     "Local API Docs",
				Project:   "Server",
				Starred:   true,
				VisitedAt: now.Add(-2 * time.Hour),
				Visits:    9,
			},
			{
				Key:       "file:" + htmlB,
				Kind:      webHistoryKindHTML,
				OpenMode:  webHistoryOpenPreview,
				URL:       fileURL(htmlB),
				Path:      htmlB,
				Title:     "历史页首屏性能分析",
				Project:   "Apps",
				VisitedAt: now.Add(-20 * time.Minute),
				Visits:    2,
			},
			{
				Key:       "https://github.com/egoist/mygo",
				Kind:      webHistoryKindWeb,
				OpenMode:  webHistoryOpenWeb,
				URL:       "https://github.com/egoist/mygo",
				Title:     "egoist/mygo: Native Go GUI framework",
				Project:   "Apps",
				VisitedAt: now.Add(-28 * time.Hour),
				Visits:    5,
			},
			{
				Key:       "file:/tmp/deleted-demo.html",
				Kind:      webHistoryKindHTML,
				OpenMode:  webHistoryOpenPreview,
				URL:       "file:///tmp/deleted-demo.html",
				Path:      "/tmp/deleted-demo.html",
				Title:     "已删除的演示页",
				Project:   "Works",
				VisitedAt: now.Add(-5 * 24 * time.Hour),
				Visits:    1,
			},
		}
		d.web.homeSel = 1
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		savePNG(t, newPreviewTester(a, dark), "web-home-"+suffix+".png")
	}
}
