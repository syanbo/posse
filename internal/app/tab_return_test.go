package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"

	"posse/internal/history"
)

func TestFileTabCloseReturnsToPreviousSessionWithOpenFiles(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	readme := filepath.Join(root, "README.md")
	mainGo := filepath.Join(root, "main.go")
	utilGo := filepath.Join(root, "util.go")
	_ = os.WriteFile(readme, []byte("# readme"), 0o644)
	_ = os.WriteFile(mainGo, []byte("package main"), 0o644)
	_ = os.WriteFile(utilGo, []byte("package main"), 0o644)
	a.state.Files["w1"] = filesState{Open: []string{readme}, Current: readme}

	// 1. 已有 README.md 打开时，从终端 t2 点文件链接打开 main.go，关闭后应回到 t2 并恢复焦点。
	if !a.openLinkFile(&linkCard{ws: w, term: "t2", path: mainGo, line: 1}) {
		t.Fatal("openLinkFile returned false")
	}
	v := a.files[w.ID]
	if !a.filesActive(w) || v.cur == nil || v.cur.path != mainGo {
		t.Fatalf("openLinkFile did not open main.go: active=%q cur=%v", a.activeTerm[w.ID], v.cur)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("closing main.go with README.md open: active=%q focusTerm=%v, want t2/true", a.activeTerm[w.ID], a.focusTerm)
	}
	if len(v.docs) != 1 || v.docs[0].path != readme {
		t.Fatalf("expected README.md to stay open, got %+v", v.docs)
	}

	// 2. 栈式跳转：t2 -> main.go -> util.go，依次关闭应按 util.go -> main.go -> t2 退回。
	a.openFile(w, mainGo, 0, [2]int{})
	a.openFile(w, utilGo, 0, [2]int{})
	a.closeTab(appL())
	if !a.filesActive(w) || v.cur == nil || v.cur.path != mainGo {
		t.Fatalf("closing util.go should return to main.go: active=%q cur=%v", a.activeTerm[w.ID], v.cur)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("closing main.go should return to t2: active=%q focusTerm=%v", a.activeTerm[w.ID], a.focusTerm)
	}

	// 3. 混合链路不断链：t2 -> HTML/MD 文件 -> 网页，先关中间文件再关网页，仍应回到 t2。
	htmlPath := filepath.Join(root, "doc.html")
	_ = os.WriteFile(htmlPath, []byte("<a href='https://x.example'>x</a>"), 0o644)
	a.openFile(w, htmlPath, 0, [2]int{})
	dHTML := v.cur
	_, dWeb := a.openWebTabFrom(w, "https://x.example", docKey(dHTML), true)
	a.dropDoc(v, dHTML)
	if !a.filesActive(w) || v.cur != dWeb {
		t.Fatalf("closing inactive intermediate html switched away from web: active=%q cur=%v", a.activeTerm[w.ID], v.cur)
	}
	if dWeb.returnKey != "t2" {
		t.Fatalf("dWeb.returnKey = %q, want rewired t2", dWeb.returnKey)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("closing web after middle file removed: active=%q focusTerm=%v, want t2/true", a.activeTerm[w.ID], a.focusTerm)
	}
}

func TestFileTabTransientPreviewChainAndReplace(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	readme := filepath.Join(root, "README.md")
	fA := filepath.Join(root, "a.go")
	fB := filepath.Join(root, "b.go")
	fC := filepath.Join(root, "c.go")
	for _, p := range []string{readme, fA, fB, fC} {
		_ = os.WriteFile(p, []byte("package main"), 0o644)
	}
	a.state.Files["w1"] = filesState{Open: []string{readme}, Current: readme}

	// 1. 从 t2 连续单击文件树预览 a.go -> b.go -> c.go，原地替换应继承最初来源 t2。
	a.previewFile(w, fA)
	a.previewFile(w, fB)
	a.previewFile(w, fC)
	v := a.files[w.ID]
	if v.cur == nil || v.cur.path != fC || v.cur.returnKey != "t2" {
		t.Fatalf("chained preview replace lost source t2: cur=%v ret=%q", v.cur, v.cur.returnKey)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("closing replaced preview should return to t2: active=%q focusTerm=%v", a.activeTerm[w.ID], a.focusTerm)
	}

	// 2. 预览标签 a.go 在后台时，切到 t3 再单击预览 b.go 替换 a.go，来源应更新为 t3。
	a.previewFile(w, fA)
	a.selectKey(w, "t3", true)
	a.previewFile(w, fB)
	if v.cur == nil || v.cur.path != fB || v.cur.returnKey != "t3" {
		t.Fatalf("replacing background preview from t3: cur=%v ret=%q", v.cur, v.cur.returnKey)
	}
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t3" {
		t.Fatalf("closing preview replaced from t3: active=%q, want t3", a.activeTerm[w.ID])
	}
}

func TestFileTabSplitPaneLinkSourceOwnPaneAndSplitView(t *testing.T) {
	a, w := columnsApp()
	root := t.TempDir()
	w.Path = root
	aFile := filepath.Join(root, "a.go")
	bFile := filepath.Join(root, "b.go")
	_ = os.WriteFile(aFile, []byte("package a"), 0o644)
	_ = os.WriteFile(bFile, []byte("package b"), 0o644)

	// 1. 分栏下左格聚焦 t1，点击右格 t2 里的文件链接：对齐到右格打开，关闭回右格 t2。
	a.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1"}, []string{"t2", "t3"}, 0),
	}
	a.activeTerm["w1"] = "t1"
	frame(a, w)
	if !a.openLinkFile(&linkCard{ws: w, term: "t2", path: aFile, line: 1}) {
		t.Fatal("openLinkFile returned false")
	}
	frame(a, w)
	v := a.files[w.ID]
	if a.pane != 1 || v.cur == nil || v.cur.path != aFile || v.cur.returnKey != "t2" {
		t.Fatalf("openLinkFile from unfocused pane t2: pane=%d cur=%v ret=%q", a.pane, v.cur, v.cur.returnKey)
	}
	a.focusTerm = false
	a.closeTab(appL())
	frame(a, w)
	if a.pane != 1 || a.activeTerm["w1"] != "t2" || !a.focusTerm {
		t.Fatalf("closing file opened from pane 1 t2: pane=%d active=%q focusTerm=%v", a.pane, a.activeTerm["w1"], a.focusTerm)
	}

	// 2. 从左格 t1 打开文件后单独拖出第三格，关闭后收起第三格并回到左格 t1。
	a.selectKey(w, "t1", true)
	frame(a, w)
	a.openFile(w, aFile, 0, [2]int{})
	frame(a, w)
	dA := v.cur
	a.moveTab(w, docKey(dA), 1, sideRight)
	frame(a, w)
	if a.pane != 2 {
		t.Fatalf("expected standalone file pane 2, got %d", a.pane)
	}
	a.focusTerm = false
	a.closeTab(appL())
	frame(a, w)
	if a.pane != 0 || a.activeTerm["w1"] != "t1" || !a.focusTerm {
		t.Fatalf("closing standalone file pane should return to pane 0 t1: pane=%d active=%q focusTerm=%v", a.pane, a.activeTerm["w1"], a.focusTerm)
	}

	// 3. 拆出同文件副视图到独立格，关闭副视图应回到原文件所在格。
	a.openFile(w, aFile, 0, [2]int{})
	frame(a, w)
	dA = v.cur
	a.splitFileTab(w, dA, 0, sideRight)
	frame(a, w)
	dA2 := v.cur
	if dA2 == dA || dA2.returnKey != docKey(dA) {
		t.Fatalf("splitFileTab should set returnKey to original doc: cur=%v ret=%q", dA2, dA2.returnKey)
	}
	a.closeTab(appL())
	frame(a, w)
	if a.pane != 0 || !a.filesActive(w) || v.cur != dA {
		t.Fatalf("closing split file view should return to original doc: pane=%d active=%q cur=%v", a.pane, a.activeTerm["w1"], v.cur)
	}

	// 4. 从左格打开文件后移入有其他标签的右格 [t2, t3]，关闭后留在右格，不跨格抢焦点。
	a.selectKey(w, "t1", true)
	frame(a, w)
	a.openFile(w, bFile, 0, [2]int{})
	frame(a, w)
	dB := v.cur
	a.moveTab(w, docKey(dB), 1, sideIn)
	frame(a, w)
	a.closeTab(appL())
	frame(a, w)
	if a.pane != 1 || (a.activeTerm["w1"] != "t2" && a.activeTerm["w1"] != "t3") {
		t.Fatalf("closing file moved into populated pane 1 should stay in pane 1: pane=%d active=%q", a.pane, a.activeTerm["w1"])
	}
}

func TestDiffCompareHistoryTabReturnAndBackgroundReopen(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	readme := filepath.Join(root, "README.md")
	_ = os.WriteFile(readme, []byte("# readme"), 0o644)
	a.state.Files["w1"] = filesState{Open: []string{readme}, Current: readme}

	// 1. 从 t2 打开 Diff，在 Diff 内部换另一个文件后关闭，仍应回到最初的 t2。
	s1 := diffSpec{root: root, rel: "a.go", oldRev: "HEAD"}
	s2 := diffSpec{root: root, rel: "b.go", oldRev: "HEAD"}
	a.openDiff(w, s1, []diffSpec{s1, s2}, false)
	v := a.files[w.ID]
	if v.cur == nil || v.cur.diff == nil || v.cur.returnKey != "t2" {
		t.Fatalf("openDiff did not record returnKey=t2: cur=%v", v.cur)
	}
	// 在 Diff 标签内部切换到 s2，原 returnKey=t2 应保留。
	a.openDiff(w, s2, []diffSpec{s1, s2}, false)
	if v.cur == nil || v.cur.diff == nil || v.cur.returnKey != "t2" {
		t.Fatalf("switching file inside diff clobbered returnKey: ret=%q", v.cur.returnKey)
	}
	// 切到 t1 后后台 reopenDiff 刷新 s1，不得抢走 t1、不得改写 diff 原 returnKey、不得清休眠预览。
	a.selectKey(w, "t1", true)
	w.Terminals = append(w.Terminals, terminalInfo{ID: "t_parked", Agent: "codex", Pinned: true, Parked: true})
	a.parkedPreview = parkedPreviewView{wsID: w.ID, termID: "t_parked"}
	a.reopenDiff(w, v, s1, []diffSpec{s1, s2}, false)
	if a.activeTerm[w.ID] != "t1" || a.parkedPreview.termID != "t_parked" {
		t.Fatalf("background reopenDiff disturbed active tab or preview: active=%q preview=%q", a.activeTerm[w.ID], a.parkedPreview.termID)
	}
	var diffDoc *fileDoc
	for _, d := range v.docs {
		if d.diff != nil {
			diffDoc = d
		}
	}
	if diffDoc == nil || diffDoc.returnKey != "t2" {
		t.Fatalf("background reopenDiff clobbered returnKey: %+v", diffDoc)
	}
	// 切回 t2 再重新激活 diff 后关闭，应回到 t2。
	a.parkedPreview = parkedPreviewView{}
	a.selectKey(w, "t2", true)
	a.openDiff(w, s1, []diffSpec{s1, s2}, false)
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("closing diff should return to t2: active=%q focusTerm=%v", a.activeTerm[w.ID], a.focusTerm)
	}

	// 2. 从 t2 打开分支比较，关闭后回到 t2。
	a.openCompare(w, "main", "HEAD", false)
	if v.cur == nil || v.cur.comp == nil || v.cur.returnKey != "t2" {
		t.Fatalf("openCompare did not record returnKey=t2: cur=%v", v.cur)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("closing compare should return to t2: active=%q focusTerm=%v", a.activeTerm[w.ID], a.focusTerm)
	}

	// 3. 从 t2 打开历史会话标签并连续预览替换，关闭后回到 t2。
	a.openHistoryTab(w, history.Session{ID: "h1", Agent: "claude", Title: "one"}, nil, "", true)
	a.openHistoryTab(w, history.Session{ID: "h2", Agent: "codex", Title: "two"}, nil, "", true)
	if v.cur == nil || v.cur.hist == nil || v.cur.returnKey != "t2" {
		t.Fatalf("chained history preview lost returnKey=t2: cur=%v ret=%q", v.cur, v.cur.returnKey)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("closing history tab should return to t2: active=%q focusTerm=%v", a.activeTerm[w.ID], a.focusTerm)
	}
}

func TestOpenFileDiffCompareClearsParkedPreviewInTargetPane(t *testing.T) {
	a, w := columnsApp()
	root := t.TempDir()
	w.Path = root
	f := filepath.Join(root, "a.go")
	_ = os.WriteFile(f, []byte("package a"), 0o644)
	w.Terminals = append(w.Terminals, terminalInfo{ID: "t_parked", Agent: "codex", Pinned: true, Parked: true})
	a.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1"}, []string{"t2", "t3"}, 0),
	}
	a.activeTerm["w1"] = "t1"
	frame(a, w)

	// 1. 右格有休眠预览，左格打开普通文件不得误清右格预览。
	a.parkedPreview = parkedPreviewView{wsID: "w1", termID: "t_parked", paneID: "p2"}
	frame(a, w)
	a.openFile(w, f, 0, [2]int{})
	if a.parkedPreview.termID != "t_parked" {
		t.Fatalf("opening file in pane 0 cleared parked preview in pane 1")
	}

	// 2. 左格有休眠预览，在左格打开文件、Diff、分支比较均应清掉左格休眠预览。
	a.parkedPreview = parkedPreviewView{wsID: "w1", termID: "t_parked", paneID: "p1"}
	frame(a, w)
	a.openFile(w, f, 0, [2]int{})
	if a.parkedPreview.termID != "" {
		t.Fatalf("openFile in parked pane did not clear preview: %q", a.parkedPreview.termID)
	}

	a.parkedPreview = parkedPreviewView{wsID: "w1", termID: "t_parked", paneID: "p1"}
	frame(a, w)
	a.openDiff(w, diffSpec{root: root, rel: "a.go", oldRev: "HEAD"}, nil, false)
	if a.parkedPreview.termID != "" {
		t.Fatalf("openDiff in parked pane did not clear preview: %q", a.parkedPreview.termID)
	}

	a.parkedPreview = parkedPreviewView{wsID: "w1", termID: "t_parked", paneID: "p1"}
	frame(a, w)
	a.openCompare(w, "main", "HEAD", false)
	if a.parkedPreview.termID != "" {
		t.Fatalf("openCompare in parked pane did not clear preview: %q", a.parkedPreview.termID)
	}
}

func TestGroupChatTabCloseReturnsToSourceSingleAndSplit(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	readme := filepath.Join(root, "README.md")
	_ = os.WriteFile(readme, []byte("# readme"), 0o644)
	a.state.Files["w1"] = filesState{Open: []string{readme}, Current: readme}
	// 预先加载文件列表，使 README.md 在 tabKeys 末尾。
	a.filesFor(w)
	room1 := "local/r1"
	a.disc.list = []discSummary{{Key: room1, WorkspaceID: w.ID, Title: "讨论 1"}}

	// 1. 独立群聊视图：从 w1 的 t1 打开群聊后按 ⌘W 关闭，应回到 w1 的 t1 且聚焦终端。
	a.selectKey(w, "t1", true)
	a.openDiscTab(room1)
	if a.selected != discTabKey(room1) || a.disc.focusInput != room1 {
		t.Fatalf("openDiscTab failed: selected=%q focusInput=%q", a.selected, a.disc.focusInput)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.selected != w.ID || a.activeTerm[w.ID] != "t1" || !a.focusTerm {
		t.Fatalf("closing group chat view should return to w1/t1: selected=%q active=%q focusTerm=%v", a.selected, a.activeTerm[w.ID], a.focusTerm)
	}

	// 2. 遗留工作区群聊 Tab 退回链仍兼容：t1 -> 群聊 room1 -> 文件 note.md；先关后台 room1，再关 note.md 仍回到 t1。
	note := filepath.Join(root, "note.md")
	_ = os.WriteFile(note, []byte("# note"), 0o644)
	a.openDiscTabs = map[string][]string{w.ID: {room1}}
	a.activeTerm[w.ID] = discTabKey(room1)
	a.rememberTabReturn(w, discTabKey(room1), "t1")
	a.openFile(w, note, 0, [2]int{})
	dNote := a.files[w.ID].cur
	if dNote.returnKey != discTabKey(room1) {
		t.Fatalf("note.returnKey = %q, want %q", dNote.returnKey, discTabKey(room1))
	}
	a.closeDiscTab(w, room1)
	if !a.filesActive(w) || a.files[w.ID].cur != dNote || dNote.returnKey != "t1" {
		t.Fatalf("closing background disc tab should rewire note to t1: active=%q cur=%v ret=%q", a.activeTerm[w.ID], a.files[w.ID].cur, dNote.returnKey)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t1" || !a.focusTerm {
		t.Fatalf("closing note after background disc closed: active=%q focusTerm=%v, want t1/true", a.activeTerm[w.ID], a.focusTerm)
	}

	// 3. 遗留分栏群聊格关闭仍可回到原格。
	a2, w2 := columnsApp()
	a2.disc.list = []discSummary{{Key: room1, WorkspaceID: w2.ID, Title: "讨论 1"}}
	a2.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1", "t2"}, []string{"t3"}, 0),
	}
	a2.activeTerm["w1"] = "t1"
	frame(a2, w2)
	a2.openDiscTabs = map[string][]string{w2.ID: {room1}}
	a2.activeTerm[w2.ID] = discTabKey(room1)
	a2.rememberTabReturn(w2, discTabKey(room1), "t1")
	frame(a2, w2)
	a2.moveTab(w2, discTabKey(room1), 1, sideRight)
	frame(a2, w2)
	if a2.pane != 2 {
		t.Fatalf("expected standalone disc pane 2, got %d", a2.pane)
	}
	a2.focusTerm = false
	a2.closeTab(appL())
	frame(a2, w2)
	if a2.pane != 0 || a2.activeTerm["w1"] != "t1" || !a2.focusTerm {
		t.Fatalf("closing standalone disc pane should return to pane 0 t1: pane=%d active=%q focusTerm=%v", a2.pane, a2.activeTerm["w1"], a2.focusTerm)
	}

	// 4. 虚拟聊天工作区迁入真实草稿工作区时，同步迁移 discReturn。
	chatDir := t.TempDir()
	a3 := &app{
		selected:     chatVirtualID,
		chatDir:      chatDir,
		workspaces:   []workspace{{ID: "chat1", Kind: "main", Path: chatDir}},
		activeTerm:   map[string]string{chatVirtualID: discTabKey(room1)},
		openDiscTabs: map[string][]string{chatVirtualID: {room1}},
		discReturn:   map[string]map[string]string{chatVirtualID: {room1: "t_prev"}},
	}
	a3.indexWorkspaces()
	a3.migrateVirtualDiscTabs()
	if got := a3.discReturn["chat1"][room1]; got != "t_prev" {
		t.Fatalf("migrateVirtualDiscTabs lost discReturn: got %q, want t_prev", got)
	}
	if _, ok := a3.discReturn[chatVirtualID]; ok {
		t.Fatal("migrateVirtualDiscTabs did not clean chatVirtualID discReturn")
	}
}

func TestHTMLPreviewBlurGuard(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	htmlPath := filepath.Join(root, "page.html")
	_ = os.WriteFile(htmlPath, []byte("<h1>hi</h1>"), 0o644)
	a.openFile(w, htmlPath, 0, [2]int{})
	// 无原生窗口时 page/view 为 nil，currentHTMLPage 与 blurVisibleWebView 应安全返回不 panic。
	if pg := a.currentHTMLPage(); pg != nil {
		t.Fatalf("expected nil currentHTMLPage without window, got %+v", pg)
	}
	a.blurVisibleWebView(w, "t1")
}

func TestVisibleWebViewBlurOnSplitFileHistoryDiffAndTerminal(t *testing.T) {
	origBlur := blurWebView
	var blurred []*mygo.WebView
	blurWebView = func(wv *mygo.WebView) {
		blurred = append(blurred, wv)
	}
	t.Cleanup(func() { blurWebView = origBlur })

	a, w := columnsApp()
	root := t.TempDir()
	w.Path = root
	htmlPath := filepath.Join(root, "preview.html")
	goPath := filepath.Join(root, "new.go")
	_ = os.WriteFile(htmlPath, []byte("<h1>preview</h1>"), 0o644)
	_ = os.WriteFile(goPath, []byte("package main"), 0o644)

	// 准备网页标签、带 view+pending 的 HTML 预览与一个已有 Diff 标签。
	_, dWeb := a.openWebTab(w, "https://left.example", true)
	webWV := new(mygo.WebView)
	dWeb.web.view = webWV
	a.openFile(w, htmlPath, 0, [2]int{})
	dHTML := a.files[w.ID].cur
	htmlWV, htmlPendingWV := new(mygo.WebView), new(mygo.WebView)
	dHTML.page = &htmlPage{view: htmlWV, pending: htmlPendingWV}
	a.openDiff(w, diffSpec{root: root, rel: "a.go", oldRev: "HEAD"}, nil, false)
	dDiff := a.files[w.ID].cur

	a.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{docKey(dWeb), docKey(dHTML)}, []string{"t2", docKey(dDiff)}, 0),
	}
	a.selectKey(w, docKey(dWeb), true)
	frame(a, w)

	// 1. 分栏下点击右格 t2 的未打开文件链接（resolveDocSource 跨格 + openDocFrom 新建）：左格 WebView 必须失焦。
	blurred = nil
	if !a.openLinkFile(&linkCard{ws: w, term: "t2", path: goPath, line: 1}) {
		t.Fatal("openLinkFile returned false")
	}
	if !slices.Contains(blurred, webWV) || !slices.Contains(blurred, htmlWV) || !slices.Contains(blurred, htmlPendingWV) {
		t.Fatalf("openLinkFile did not blur visible webviews: got %d blurred", len(blurred))
	}

	// 2. 新建历史会话标签：必须失焦可见网页与 HTML 预览（含 pending）。
	blurred = nil
	a.openHistoryTab(w, history.Session{ID: "h_blur", Agent: "claude", Title: "h"}, nil, "", false)
	if !slices.Contains(blurred, webWV) || !slices.Contains(blurred, htmlWV) || !slices.Contains(blurred, htmlPendingWV) {
		t.Fatalf("openHistoryTab did not blur visible webviews: got %d blurred", len(blurred))
	}

	// 3. 复用已有 Diff 标签换文件：必须失焦可见网页与 HTML 预览。
	blurred = nil
	a.openDiff(w, diffSpec{root: root, rel: "b.go", oldRev: "HEAD"}, nil, false)
	if !slices.Contains(blurred, webWV) || !slices.Contains(blurred, htmlWV) || !slices.Contains(blurred, htmlPendingWV) {
		t.Fatalf("openDiff reuse did not blur visible webviews: got %d blurred", len(blurred))
	}

	// 4. openTerminal 切往终端：必须失焦可见 WebView 且设置 focusTerm。
	blurred = nil
	a.focusTerm = false
	a.openTerminal(w.ID, "t2")
	if !a.focusTerm || !slices.Contains(blurred, webWV) || !slices.Contains(blurred, htmlWV) {
		t.Fatalf("openTerminal did not blur webviews or focus terminal: focusTerm=%v blurred=%d", a.focusTerm, len(blurred))
	}

	// 5. 切回网页标签自身时不得误失焦该网页自身，但仍会失焦其余 HTML 预览。
	blurred = nil
	a.selectKey(w, docKey(dWeb), true)
	if slices.Contains(blurred, webWV) {
		t.Fatal("selecting web tab should not blur itself")
	}
	if !slices.Contains(blurred, htmlWV) {
		t.Fatal("selecting web tab should still blur other HTML preview webview")
	}
}

func TestCloseOthersAndCloseRightKeepAnchorDocument(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	kPath := filepath.Join(root, "k.go")
	fPath := filepath.Join(root, "f.go")
	_ = os.WriteFile(kPath, []byte("package k"), 0o644)
	_ = os.WriteFile(fPath, []byte("package f"), 0o644)

	// 1. 单栏：从 t2 真实打开 K，切回 t2 再打开 F（F.returnKey = t2）并打开 W；在 K 上执行「关闭其他」。
	a.openFile(w, kPath, 0, [2]int{})
	v := a.files[w.ID]
	dK := v.cur
	a.selectKey(w, "t2", true)
	a.openFile(w, fPath, 0, [2]int{})
	dF := v.cur
	_, dW := a.openWebTab(w, "https://close-others.example", true)
	// 模拟用户停在 F 上（经 rememberTabReturn，F.returnKey 指向 W -> t2）。
	prev := a.currentKey(w)
	a.selectKey(w, docKey(dF), true)
	a.rememberTabReturn(w, docKey(dF), prev)

	a.closeDocsKeeping(v, []*fileDoc{dF, dW}, dK)
	if !a.filesActive(w) || v.cur != dK {
		t.Fatalf("close others on K should keep K active instead of returning to t2: active=%q cur=%v", a.activeTerm[w.ID], v.cur)
	}

	// 2. 单栏「关闭右侧」同理：保留锚点 dK。
	a.selectKey(w, "t2", true)
	a.openFile(w, fPath, 0, [2]int{})
	dF2 := v.cur
	a.closeDocsKeeping(v, []*fileDoc{dF2}, dK)
	if !a.filesActive(w) || v.cur != dK {
		t.Fatalf("close right on K should keep K active: active=%q cur=%v", a.activeTerm[w.ID], v.cur)
	}

	// 3. 分栏同格下对 K 执行「关闭其他」，应停留在 K 而非回到 t2。
	a2, w2 := columnsApp()
	root2 := t.TempDir()
	w2.Path = root2
	k2 := filepath.Join(root2, "k.go")
	f2 := filepath.Join(root2, "f.go")
	_ = os.WriteFile(k2, []byte("package k"), 0o644)
	_ = os.WriteFile(f2, []byte("package f"), 0o644)
	a2.activeTerm["w1"] = "t1"
	a2.openFile(w2, k2, 0, [2]int{})
	v2 := a2.files[w2.ID]
	dK2 := v2.cur
	a2.selectKey(w2, "t2", true)
	a2.openFile(w2, f2, 0, [2]int{})
	dF2Split := v2.cur
	a2.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1"}, []string{"t2", docKey(dK2), docKey(dF2Split)}, 1),
	}
	frame(a2, w2)
	a2.closeDocsKeeping(v2, []*fileDoc{dF2Split}, dK2)
	frame(a2, w2)
	if a2.pane != 1 || !a2.filesActive(w2) || v2.cur != dK2 {
		t.Fatalf("split close others on K should keep K active: pane=%d active=%q cur=%v", a2.pane, a2.activeTerm["w1"], v2.cur)
	}
}

func TestParkedPreviewCrossPaneWithEmptyPreviewAndOpenDisc(t *testing.T) {
	a, w := columnsApp()
	root := t.TempDir()
	w.Path = root
	readme := filepath.Join(root, "README.md")
	_ = os.WriteFile(readme, []byte("# readme"), 0o644)
	w.Terminals = append(w.Terminals, terminalInfo{ID: "t_parked", Agent: "codex", Pinned: true, Parked: true})
	room1 := "local/r_parked"
	a.disc.list = []discSummary{{Key: room1, WorkspaceID: w.ID, Title: "讨论"}}

	// 1. 左格 p1 有休眠预览、右格 p2 为焦点格时，打开历史标签与群聊标签不得误清左格休眠预览。
	a.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1"}, []string{"t2", "t3"}, 1),
	}
	a.activeTerm["w1"] = "t2"
	a.parkedPreview = parkedPreviewView{wsID: "w1", termID: "t_parked", paneID: "p1"}
	frame(a, w)
	a.openHistoryTab(w, history.Session{ID: "h1", Agent: "claude", Title: "hist"}, nil, "", false)
	if a.parkedPreview.termID != "t_parked" {
		t.Fatalf("openHistoryTab in right pane cleared left parkedPreview")
	}
	a.openDiscTab(room1)
	if a.parkedPreview.termID != "t_parked" {
		t.Fatalf("openDiscTab in same workspace right pane cleared left parkedPreview")
	}

	// 2. 左格 p1 为空底层标签的休眠预览焦点格，右格 p2 有已打开的文件/Diff/比较/历史与 t2；
	// 显式跨格打开这些已有文档时必须切到右格并激活目标文档，不被空预览格挡住。
	a2, w2 := columnsApp()
	w2.Path = root
	w2.Terminals = append(w2.Terminals, terminalInfo{ID: "t_parked", Agent: "codex", Pinned: true, Parked: true})
	a2.openFile(w2, readme, 0, [2]int{})
	v2 := a2.files[w2.ID]
	dReadme := v2.cur
	a2.openDiff(w2, diffSpec{root: root, rel: "README.md", oldRev: "HEAD"}, nil, false)
	dDiff := v2.cur
	a2.openCompare(w2, "main", "HEAD", false)
	dComp := v2.cur
	a2.openHistoryTab(w2, history.Session{ID: "h2", Agent: "codex", Title: "h2"}, nil, "", false)
	dHist := v2.cur

	resetEmptyPreview := func() {
		a2.state.Panes = map[string]layoutState{
			"w1": {
				Root: paneNode{
					Split: splitH,
					Kids: []paneNode{
						{ID: "p1"},
						leaf("p2", "t2", docKey(dReadme), docKey(dDiff), docKey(dComp), docKey(dHist)),
					},
				},
				Focus: "p1",
			},
		}
		a2.activeTerm["w1"] = "t2"
		a2.parkedPreview = parkedPreviewView{wsID: "w1", termID: "t_parked", paneID: "p1"}
		frame(a2, w2)
	}

	resetEmptyPreview()
	a2.openFile(w2, readme, 0, [2]int{})
	frame(a2, w2)
	if a2.pane != 1 || a2.cols[1].active != docKey(dReadme) || a2.parkedPreview.termID != "t_parked" {
		t.Fatalf("openFile across empty preview pane failed: pane=%d col1=%q preview=%q", a2.pane, a2.cols[1].active, a2.parkedPreview.termID)
	}

	resetEmptyPreview()
	a2.openDiff(w2, diffSpec{root: root, rel: "README.md", oldRev: "HEAD"}, nil, false)
	frame(a2, w2)
	if a2.pane != 1 || a2.cols[1].active != docKey(dDiff) {
		t.Fatalf("openDiff across empty preview pane failed: pane=%d col1=%q", a2.pane, a2.cols[1].active)
	}

	resetEmptyPreview()
	a2.openCompare(w2, "main", "HEAD", false)
	frame(a2, w2)
	if a2.pane != 1 || a2.cols[1].active != docKey(dComp) {
		t.Fatalf("openCompare across empty preview pane failed: pane=%d col1=%q", a2.pane, a2.cols[1].active)
	}

	resetEmptyPreview()
	a2.openHistoryTab(w2, history.Session{ID: "h2", Agent: "codex", Title: "h2"}, nil, "", false)
	frame(a2, w2)
	if a2.pane != 1 || a2.cols[1].active != docKey(dHist) {
		t.Fatalf("openHistoryTab across empty preview pane failed: pane=%d col1=%q", a2.pane, a2.cols[1].active)
	}
}

func TestMixedDocAndDiscReturnChainFlipAndBoardVirtualDisc(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	htmlPath := filepath.Join(root, "doc.html")
	goPath := filepath.Join(root, "note.go")
	_ = os.WriteFile(htmlPath, []byte("<h1>doc</h1>"), 0o644)
	_ = os.WriteFile(goPath, []byte("package note"), 0o644)
	room1 := "local/r_mix"
	a.disc.list = []discSummary{{Key: room1, WorkspaceID: w.ID, Title: "混合链"}}

	// 1. 四级链（显式构造遗留工作区群聊标签）：t1 -> 群聊 room1 -> 本地 HTML -> note.go；手动切回 room1 触发去环倒切，然后连按 ⌘W 全部关闭回到 t1。
	a.selectKey(w, "t1", true)
	a.openDiscTabs = map[string][]string{w.ID: {room1}}
	a.selectKey(w, discTabKey(room1), true)
	a.rememberTabReturn(w, discTabKey(room1), "t1")
	a.openFile(w, htmlPath, 0, [2]int{})
	dHTML := a.files[w.ID].cur
	a.openFile(w, goPath, 0, [2]int{})
	dGo := a.files[w.ID].cur

	prev := a.currentKey(w)
	a.selectKey(w, discTabKey(room1), true)
	a.rememberTabReturn(w, discTabKey(room1), prev)
	// 倒切后应不构成环：room1 -> note.go -> html -> t1。
	if a.tabReturnKey(w, discTabKey(room1)) != docKey(dGo) || dGo.returnKey != docKey(dHTML) || dHTML.returnKey != "t1" {
		t.Fatalf("mixed flip chain wrong: disc=%q go=%q html=%q", a.tabReturnKey(w, discTabKey(room1)), dGo.returnKey, dHTML.returnKey)
	}
	a.closeTab(appL())
	if !a.filesActive(w) || a.files[w.ID].cur != dGo {
		t.Fatalf("step 1 close disc should go to note.go: active=%q cur=%v", a.activeTerm[w.ID], a.files[w.ID].cur)
	}
	a.closeTab(appL())
	if !a.filesActive(w) || a.files[w.ID].cur != dHTML {
		t.Fatalf("step 2 close note.go should go to doc.html: active=%q cur=%v", a.activeTerm[w.ID], a.files[w.ID].cur)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t1" || !a.focusTerm {
		t.Fatalf("step 3 close doc.html should return to t1: active=%q focusTerm=%v", a.activeTerm[w.ID], a.focusTerm)
	}

	// 2. 从非工作区看板（skillsBoardID）打开群聊进入独立单顶栏视图，⌘W 返回保存的最近工作区。
	roomB := "local/v2"
	a2 := &app{
		selected:   skillsBoardID,
		state:      uiState{LastWorkspace: "w2"},
		workspaces: []workspace{{ID: "w1"}, {ID: "w2"}},
		activeTerm: map[string]string{},
	}
	a2.indexWorkspaces()
	a2.openDiscTab(roomB)
	if a2.selected != discTabKey(roomB) {
		t.Fatalf("openDiscTab from skillsBoard selected=%q, want %q", a2.selected, discTabKey(roomB))
	}
	a2.closeTab(appL())
	if a2.selected != "w2" || !a2.focusTerm {
		t.Fatalf("closeTab from skillsBoard->disc selected=%q focusTerm=%v, want w2/true", a2.selected, a2.focusTerm)
	}
}

func TestCarryDocsRewiresDroppedVirtualGitDocsAndPruneDiscOrphans(t *testing.T) {
	a, w, oldRoot := webReturnTestApp(t)
	newRoot := t.TempDir()
	mainOld := filepath.Join(oldRoot, "main.go")
	_ = os.WriteFile(mainOld, []byte("package main"), 0o644)

	// 1. t2 -> Compare -> Diff -> main.go，目录搬迁丢弃 Compare 与 Diff 后，main.go 仍接续回到 t2。
	a.openCompare(w, "main", "HEAD", false)
	a.openDiff(w, diffSpec{root: oldRoot, rel: "main.go", oldRev: "HEAD"}, nil, false)
	a.openFile(w, mainOld, 0, [2]int{})
	w.Path = newRoot
	vNew := a.filesFor(w)
	if vNew.cur == nil || vNew.cur.returnKey != "t2" {
		t.Fatalf("carryDocs did not rewire across dropped virtual git docs: cur=%v", vNew.cur)
	}
	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("closing main.go after carryDocs: active=%q focusTerm=%v, want t2/true", a.activeTerm[w.ID], a.focusTerm)
	}

	// 2. pruneFiles 清理已移除工作区的 openDiscTabs 与 discReturn，但保留 chatVirtualID。
	a.openDiscTabs = map[string][]string{
		"gone_ws":     {"r_gone"},
		w.ID:          {"r_live"},
		chatVirtualID: {"r_virtual"},
	}
	a.discReturn = map[string]map[string]string{
		"gone_ws":     {"r_gone": "t_gone"},
		w.ID:          {"r_live": "t2"},
		chatVirtualID: {"r_virtual": "disc:r0"},
	}
	a.pruneFiles()
	if _, ok := a.openDiscTabs["gone_ws"]; ok {
		t.Fatal("pruneFiles did not remove gone_ws from openDiscTabs")
	}
	if _, ok := a.discReturn["gone_ws"]; ok {
		t.Fatal("pruneFiles did not remove gone_ws from discReturn")
	}
	if len(a.openDiscTabs[chatVirtualID]) != 1 || a.discReturn[chatVirtualID]["r_virtual"] != "disc:r0" {
		t.Fatal("pruneFiles should keep chatVirtualID disc state")
	}

	// 3. closeDiscTabsForRoom 关闭所有工作区里对应 roomKey 的群聊标签并回收返回链。
	a.activeTerm[w.ID] = discTabKey("r_live")
	a.closeDiscTabsForRoom("r_live")
	if len(a.openDiscTabs[w.ID]) != 0 || a.discReturn[w.ID]["r_live"] != "" || a.activeTerm[w.ID] != "t2" {
		t.Fatalf("closeDiscTabsForRoom failed: tabs=%v ret=%v active=%q", a.openDiscTabs[w.ID], a.discReturn[w.ID], a.activeTerm[w.ID])
	}
}

func TestTabReturnUIMiddleCloseFocusAndContextMenuKeepAnchor(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	root := t.TempDir()
	w := &a.workspaces[0]
	w.Path = root
	a.selected = w.ID
	a.state.SidebarHidden = true
	a.state.FilesPanelShared = true
	a.state.FilesPanelOn = true

	readme := filepath.Join(root, "README.md")
	aGo := filepath.Join(root, "a.go")
	bGo := filepath.Join(root, "b.go")
	_ = os.WriteFile(readme, []byte("# readme"), 0o644)
	_ = os.WriteFile(aGo, []byte("package a"), 0o644)
	_ = os.WriteFile(bGo, []byte("package b"), 0o644)

	// 1. 复现三级链中键关闭中间标签后再 ⌘W 关闭末尾标签，检查终端是否直接拿到键盘焦点。
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	conn := &captureTermConn{done: done, wrote: make(chan struct{}, 8)}
	light, dark := terminalThemes()
	tm, err := terminal.New(terminal.Options{Conn: conn, Font: terminal.Font{Family: termFontFamily, Size: defaultFontSize}, Theme: light, DarkTheme: dark})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { tm.Close() })

	t1 := w.Terminals[0]
	a.openFile(w, readme, 0, [2]int{})
	a.selectKey(w, t1.ID, true)

	tt := newTester(a.build, 1200, 760)
	tt.Frame()

	// 从 t1 依次打开 a.go -> b.go（常驻）。
	a.openFile(w, aGo, 0, [2]int{})
	tt.Frame()
	a.openFile(w, bGo, 0, [2]int{})
	tt.Frame()
	v := a.files[w.ID]
	dA := a.docByKey(w, docKeyPrefix+aGo)
	if dA == nil {
		t.Fatal("missing a.go doc")
	}

	// 通过真实中键点击关闭中间非激活的 a.go，再经菜单 ⌘W 关闭激活的 b.go。
	rA, ok := tt.Find("a.go")
	if !ok {
		t.Fatal("tab a.go not found")
	}
	tt.MiddleClickAt(rA.X+rA.W/2, rA.Y+rA.H/2)
	tt.Frame()
	if a.docByKey(w, docKeyPrefix+aGo) != nil {
		t.Fatal("middle click did not close a.go")
	}
	a.menuCloseTab = true
	tt.Frame()
	// 单栏从文件切回终端时，模拟 ensurePanes 重新接入该终端的视图。
	a.panes = [maxColumns]*termView{{id: t1.ID, term: tm, attached: time.Now()}}
	tt.Frame()
	if a.activeTerm[w.ID] != t1.ID {
		t.Fatalf("after closing b.go: activeTerm=%q, want %q", a.activeTerm[w.ID], t1.ID)
	}
	tt.Type("AFTER3")
	tt.Frame()
	select {
	case <-conn.wrote:
	case <-time.After(time.Second):
		t.Fatal("terminal did not receive AFTER3 after closing middle and end files")
	}
	if !strings.Contains(conn.String(), "AFTER3") {
		t.Fatalf("terminal received %q, want AFTER3", conn.String())
	}

	// 2. 通过真实右键菜单在非激活标签 README.md 上点击「关闭其他文件」，确认保留锚点 README.md 不跳回终端。
	a.openFile(w, bGo, 0, [2]int{})
	tt.Frame()
	if err := tt.RightClick("README.md"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	chooseMenu(t, tt, "关闭其他文件")
	tt.Frame()
	if !a.filesActive(w) || v.cur == nil || v.cur.path != readme {
		t.Fatalf("context menu close others on README.md should keep README.md active: active=%q cur=%v", a.activeTerm[w.ID], v.cur)
	}
}
