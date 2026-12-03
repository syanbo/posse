package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
)

func webReturnTestApp(t *testing.T) (*app, *workspace, string) {
	t.Helper()
	root := t.TempDir()
	w := workspace{
		ID:   "w1",
		Path: root,
		Terminals: []terminalInfo{
			{ID: "t1", Agent: "claude", Name: "Claude", Running: true},
			{ID: "t2", Agent: "codex", Name: "Codex", Running: true},
			{ID: "t3", Agent: "antigravity", Name: "Antigravity", Running: true},
		},
	}
	a := &app{
		selected:   "w1",
		workspaces: []workspace{w},
		activeTerm: map[string]string{"w1": "t2"},
		state:      uiState{Files: map[string]filesState{}},
	}
	a.indexWorkspaces()
	return a, &a.workspaces[0], root
}

func TestWebTabCloseReturnsToPreviousSessionWithOpenFiles(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	readme := filepath.Join(root, "README.md")
	// 模拟 ui.json 中已记录上次打开的文件：首次打开网页时 filesFor 会恢复它。
	a.state.Files["w1"] = filesState{Open: []string{readme}, Current: readme}

	_, d := a.openWebTab(w, "https://example.com", true)
	if !a.filesActive(w) || a.files[w.ID].cur != d {
		t.Fatalf("openWebTab did not activate web tab: active=%q cur=%v", a.activeTerm[w.ID], a.files[w.ID].cur)
	}
	if len(a.files[w.ID].docs) != 2 {
		t.Fatalf("expected restored file + web tab, got %d docs", len(a.files[w.ID].docs))
	}

	a.focusTerm = false
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("after closing web tab: activeTerm=%q focusTerm=%v, want t2/true", a.activeTerm[w.ID], a.focusTerm)
	}
	if len(a.files[w.ID].docs) != 1 || a.files[w.ID].docs[0].path != readme {
		t.Fatalf("expected README.md to remain open, got %+v", a.files[w.ID].docs)
	}
}

func TestWebTabCloseReturnsToDiscussionTabAndFocusesComposer(t *testing.T) {
	a := previewApp(t)
	offlineClient(t, a)
	previewDiscussion(a)
	w := a.workspace("w5")
	if w == nil {
		t.Fatal("previewApp missing w5")
	}
	a.selected = w.ID
	roomKey := "fp/d_1"
	discKey := discTabKey(roomKey)
	a.openDiscTabs = map[string][]string{w.ID: {roomKey}}
	a.selectKey(w, discKey, true)
	readme := filepath.Join(w.Path, "README.md")
	if a.state.Files == nil {
		a.state.Files = map[string]filesState{}
	}
	a.state.Files[w.ID] = filesState{Open: []string{readme}, Current: readme}

	// 从群聊打开网页后通过菜单 ⌘W 关闭：不仅回到群聊标签，输入框也能直接接收键盘字符。
	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	a.openWebTab(w, "https://example.com", true)
	tt.Frame()
	a.menuCloseTab = true
	tt.Frame()
	tt.Frame()
	if a.activeTerm[w.ID] != discKey {
		t.Fatalf("with other files: activeTerm=%q, want %q", a.activeTerm[w.ID], discKey)
	}
	tt.Type("hello disc")
	tt.Frame()
	if a.disc.text != "hello disc" {
		t.Fatalf("discussion composer did not receive keyboard input after closing web tab: got %q", a.disc.text)
	}

	// 即使没有其它文件（且工作区只有群聊、没有终端），关掉最后一个网页也要回到原群聊。
	w.Terminals = nil
	a.files[w.ID].docs = nil
	a.files[w.ID].cur = nil
	a.openWebTab(w, "https://example.com/2", true)
	a.closeTab(appL())
	if a.activeTerm[w.ID] != discKey {
		t.Fatalf("without terminals: activeTerm=%q, want %q", a.activeTerm[w.ID], discKey)
	}
}

func TestWebTabNestedMiddleCloseAndParentChildFlip(t *testing.T) {
	a, w, _ := webReturnTestApp(t)

	// 1. 顺序关闭：t2 -> web1 -> web2；依次关闭得 web1 -> t2。
	_, d1 := a.openWebTab(w, "https://a.example", true)
	_, d2 := a.openWebTab(w, "https://b.example", true)
	if d2.web.returnKey != docKey(d1) {
		t.Fatalf("d2.returnKey = %q, want %q", d2.web.returnKey, docKey(d1))
	}

	a.closeTab(appL())
	if !a.filesActive(w) || a.files[w.ID].cur != d1 {
		t.Fatalf("closing child web tab should return to d1: active=%q cur=%v", a.activeTerm[w.ID], a.files[w.ID].cur)
	}
	if d1.web.returnKey != "t2" {
		t.Fatalf("d1.returnKey was clobbered to %q, want t2", d1.web.returnKey)
	}

	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("closing parent web tab should return to t2: active=%q focusTerm=%v", a.activeTerm[w.ID], a.focusTerm)
	}

	// 2. 父子倒切：t2 -> webA -> webB，手动切回 webA 后连续关闭，应依次回到 webB -> t2。
	_, dA := a.openWebTab(w, "https://a2.example", true)
	_, dB := a.openWebTab(w, "https://b2.example", true)
	prev := a.currentKey(w)
	a.selectKey(w, docKey(dA), true)
	a.rememberWebReturn(w, dA, prev)
	if dA.web.returnKey != docKey(dB) || dB.web.returnKey != "t2" {
		t.Fatalf("after flip back to parent: dA.ret=%q dB.ret=%q, want %q / t2", dA.web.returnKey, dB.web.returnKey, docKey(dB))
	}
	a.closeTab(appL())
	if !a.filesActive(w) || a.files[w.ID].cur != dB {
		t.Fatalf("closing flipped parent dA should return to dB: active=%q cur=%v", a.activeTerm[w.ID], a.files[w.ID].cur)
	}
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" {
		t.Fatalf("closing remaining dB should return to t2: active=%q", a.activeTerm[w.ID])
	}

	// 3. 在 web2 激活时先关掉非激活的 web1，不应切走焦点；随后关 web2 仍应回到 t2。
	_, d3 := a.openWebTab(w, "https://c.example", true)
	_, d4 := a.openWebTab(w, "https://d.example", true)
	a.dropDoc(a.files[w.ID], d3)
	if !a.filesActive(w) || a.files[w.ID].cur != d4 {
		t.Fatalf("closing inactive d3 switched away from d4: active=%q cur=%v", a.activeTerm[w.ID], a.files[w.ID].cur)
	}
	if d4.web.returnKey != "t2" {
		t.Fatalf("d4.returnKey = %q, want inherited t2", d4.web.returnKey)
	}
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t2" {
		t.Fatalf("closing d4 after d3 removed: active=%q, want t2", a.activeTerm[w.ID])
	}
}

func TestWebTabBatchCloseDoesNotActivateBackgroundWeb(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	kPath := filepath.Join(root, "k.txt")
	fPath := filepath.Join(root, "f.txt")
	_ = os.WriteFile(kPath, []byte("k"), 0o644)
	_ = os.WriteFile(fPath, []byte("f"), 0o644)

	// 文档顺序 [K, F, W]，其中 W 是从终端 t2 打开的网页；用户当前停在 F 上，对 K 执行「关闭其他 / 关闭右侧」([F, W])。
	v := a.showFiles(w)
	dK := newFileDoc(kPath)
	dF := newFileDoc(fPath)
	v.docs = []*fileDoc{dK, dF}
	v.cur = dF
	a.selectKey(w, "t2", true)
	_, dW := a.openWebTab(w, "https://example.com", true)
	// 把 W 放到末尾，模拟文档顺序为 [K, F, W]，并切回 F。
	v.docs = []*fileDoc{dK, dF, dW}
	a.selectKey(w, docKey(dF), true)

	a.closeDocs(v, []*fileDoc{dF, dW})
	if !a.filesActive(w) || v.cur != dK {
		t.Fatalf("batch closing [F, W] while on F should land on K, not jump via background W: active=%q cur=%v", a.activeTerm[w.ID], v.cur)
	}

	// 反过来：t2 -> web1 -> web2，在 web2 上执行「关闭全部」应沿链回到 t2。
	a.selectKey(w, "t2", true)
	_, w1 := a.openWebTab(w, "https://1.example", true)
	_, w2 := a.openWebTab(w, "https://2.example", true)
	a.closeDocs(v, []*fileDoc{dK, w1, w2})
	if a.activeTerm[w.ID] != "t2" || !a.focusTerm {
		t.Fatalf("batch closing all while on nested web2 should return to t2: active=%q focusTerm=%v", a.activeTerm[w.ID], a.focusTerm)
	}
}

func TestWebTabInactiveCloseAndReuseAndFallback(t *testing.T) {
	a, w, root := webReturnTestApp(t)
	readme := filepath.Join(root, "README.md")
	a.state.Files["w1"] = filesState{Open: []string{readme}, Current: readme}

	// 从 t2 打开网页，切去 t3 后关闭非激活的网页标签，应继续留在 t3。
	_, d := a.openWebTab(w, "https://example.com", true)
	a.selectKey(w, "t3", true)
	a.dropDoc(a.files[w.ID], d)
	if a.activeTerm[w.ID] != "t3" {
		t.Fatalf("closing inactive web tab switched away from t3: %q", a.activeTerm[w.ID])
	}

	// 从 t3 打开网页，切去 t1 再切回网页，关闭应回到 t1。
	_, d2 := a.openWebTab(w, "https://example.com/2", true)
	a.selectKey(w, "t1", true)
	prev := a.currentKey(w)
	a.selectKey(w, docKey(d2), true)
	a.rememberWebReturn(w, d2, prev)
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t1" {
		t.Fatalf("after re-entering from t1 and closing: active=%q, want t1", a.activeTerm[w.ID])
	}

	// 复用已有网页标签（从 t3 跳入）：关闭后回到 t3。
	_, d3 := a.openWebTab(w, "https://example.com/3", true)
	a.selectKey(w, "t3", true)
	a.reuseWebTab(w, d3, "https://example.com/4", true)
	a.closeTab(appL())
	if a.activeTerm[w.ID] != "t3" {
		t.Fatalf("after reuseWebTab from t3 and closing: active=%q, want t3", a.activeTerm[w.ID])
	}

	// 来源终端已关闭时，平滑回退到其余打开标签而不是卡在空文件页。
	a.openWebTab(w, "https://example.com/5", true)
	w.Terminals = w.Terminals[:2] // 移掉 t3
	a.closeTab(appL())
	if !a.filesActive(w) || a.files[w.ID].cur == nil || a.files[w.ID].cur.path != readme {
		t.Fatalf("fallback when returnKey gone should pick neighbor doc: active=%q cur=%v", a.activeTerm[w.ID], a.files[w.ID].cur)
	}
}

func TestWebTabBackgroundWorkspaceReuseUsesTargetLayout(t *testing.T) {
	a, w1 := columnsApp()
	w2 := workspace{
		ID:   "w2",
		Path: t.TempDir(),
		Terminals: []terminalInfo{
			{ID: "b1", Agent: "claude", Name: "Claude", Running: true},
			{ID: "b2", Agent: "codex", Name: "Codex", Running: true},
			{ID: "b3", Agent: "antigravity", Name: "Antigravity", Running: true},
		},
	}
	a.workspaces = append(a.workspaces, w2)
	a.indexWorkspaces()
	bw := a.workspace("w2")

	// 工作区 B（w2）分两栏：左格 [b1]，右格 [b2, b3, W]，W 原来源为同格 b2。
	a.activeTerm["w2"] = "b2"
	_, wd := a.openWebTab(bw, "https://b.example", true)
	a.state.Panes = map[string]layoutState{
		"w2": twoCols([]string{"b1"}, []string{"b2", "b3", docKey(wd)}, 0),
	}
	a.activeTerm["w2"] = "b1" // 离开 w2 前停在左格 b1
	// 前台切到单栏工作区 w1。
	a.selected = w1.ID
	a.activeTerm[w1.ID] = "t1"
	frame(a, w1)

	// CLI 在后台复用 w2 的 W：必须按 w2 自己的分栏判断，不能把同格来源 b2 覆盖成左格 b1。
	a.reuseWebTab(bw, wd, "https://b.example/2", false)
	if wd.web.returnKey != "b2" {
		t.Fatalf("background workspace reuse overwrote same-pane returnKey: got %q, want b2", wd.web.returnKey)
	}
}

func TestWebTabExplicitSourceAndDirectoryMoveAndInactiveSplitFocus(t *testing.T) {
	// 1. 分栏下点击非焦点格里的本地 HTML 链接或带显式来源的网页链接：应把焦点格切到来源格并记录该终端。
	a, w := columnsApp()
	a.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1"}, []string{"t2", "t3"}, 0),
	}
	a.activeTerm["w1"] = "t1"
	frame(a, w)
	htmlPath := filepath.Join(t.TempDir(), "report.html")
	_ = os.WriteFile(htmlPath, []byte("<h1>ok</h1>"), 0o644)
	if !a.openLinkWeb(&linkCard{ws: w, term: "t2", path: htmlPath}) {
		t.Fatal("openLinkWeb returned false")
	}
	frame(a, w)
	if a.pane != 1 || a.files[w.ID].cur.web.returnKey != "t2" {
		t.Fatalf("openLinkWeb from unfocused pane t2: pane=%d ret=%q, want 1/t2", a.pane, a.files[w.ID].cur.web.returnKey)
	}
	a.closeTab(appL())
	frame(a, w)
	if a.pane != 1 || a.activeTerm["w1"] != "t2" {
		t.Fatalf("closing report.html should return to t2 in pane 1: pane=%d active=%q", a.pane, a.activeTerm["w1"])
	}

	// 2. 同一焦点格内关闭后台网页标签，不得抢走当前活动标签的控件焦点（如地址栏编辑态）。
	_, wAct := a.openWebTab(w, "https://active.example", true)
	_, wBg := a.openWebTab(w, "https://bg.example", true)
	frame(a, w)
	a.selectKey(w, docKey(wAct), false)
	wAct.focus = false
	frame(a, w)
	a.dropDoc(a.files[w.ID], wBg)
	if wAct.focus {
		t.Fatal("closing inactive web tab in same pane stole focus from active web tab")
	}

	// 3. 工作区目录搬迁后（carryDocs），网页标签记住的来源文件键同步重映射，关闭网页仍能回到原文件。
	a2, w2, oldRoot := webReturnTestApp(t)
	newRoot := t.TempDir()
	fOld := filepath.Join(oldRoot, "note.md")
	gOld := filepath.Join(oldRoot, "other.md")
	_ = os.WriteFile(fOld, []byte("note"), 0o644)
	_ = os.WriteFile(gOld, []byte("other"), 0o644)
	vOld := a2.showFiles(w2)
	dF := newFileDoc(fOld)
	dG := newFileDoc(gOld)
	vOld.docs = []*fileDoc{dF, dG}
	vOld.cur = dF
	_, dWeb := a2.openWebTab(w2, "https://moved.example", true)
	if dWeb.web.returnKey != docKey(dF) {
		t.Fatalf("dWeb.returnKey = %q, want %q", dWeb.web.returnKey, docKey(dF))
	}
	w2.Path = newRoot
	vNew := a2.filesFor(w2)
	a2.closeTab(appL())
	wantPath := filepath.Join(newRoot, "note.md")
	if !a2.filesActive(w2) || vNew.cur == nil || vNew.cur.path != wantPath {
		t.Fatalf("after workspace move and web close: cur=%v, want %q", vNew.cur, wantPath)
	}
}

func TestWebTabBlankReturnFocusesAddressBarAndReuseClearsParkedPreview(t *testing.T) {
	a, w, _ := webReturnTestApp(t)
	// 1. 空白网页标签收到 d.focus 时应聚焦地址栏而不是隐藏的 WebView。
	a.openNewWeb(w)
	blankDoc := a.files[w.ID].cur
	blankDoc.web.addrFocus = false
	blankDoc.focus = true
	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() {
			a.webView(c, w, blankDoc)
		})
	}, 960, 640)
	tt.Frame()
	if blankDoc.focus || !blankDoc.web.editing {
		t.Fatalf("returning to blank web tab should focus address bar: focus=%v editing=%v", blankDoc.focus, blankDoc.web.editing)
	}

	// 2. 分栏中休眠预览覆盖右格已有网页，左格聚焦时复用右格网页应清掉右格的休眠预览。
	a2, w2 := columnsApp()
	w2.Terminals = append(w2.Terminals, terminalInfo{ID: "t_parked", Agent: "codex", Pinned: true, Parked: true})
	a2.activeTerm["w1"] = "t2"
	_, wd := a2.openWebTab(w2, "https://right.example", true)
	a2.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1"}, []string{"t2", docKey(wd)}, 0),
	}
	a2.activeTerm["w1"] = "t1"
	a2.parkedPreview = parkedPreviewView{wsID: "w1", termID: "t_parked", paneID: "p2"}
	frame(a2, w2)
	if a2.parkedPreviewCol(w2) != 1 {
		t.Fatalf("setup parkedPreviewCol = %d, want 1", a2.parkedPreviewCol(w2))
	}
	a2.reuseWebTab(w2, wd, "https://right.example/2", true)
	if a2.parkedPreview.termID != "" {
		t.Fatalf("reusing web tab covered by parked preview did not clear preview: %q", a2.parkedPreview.termID)
	}
}

func TestWebTabCloseInSplitPaneReturnsToSourceSession(t *testing.T) {
	a, w := columnsApp()
	v, docs := docsApp(t, a, w, "README.md")
	// Pane 0 有 [t1, t2, README.md]，当前在 t1；Pane 1 有 [t3]。
	a.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1", "t2", docKey(docs[0])}, []string{"t3"}, 0),
	}
	a.activeTerm["w1"] = "t1"
	frame(a, w)

	// 在 t1 打开网页标签，syncColumns 把它放进焦点格 Pane 0 末尾。
	_, wd := a.openWebTab(w, "https://example.com", true)
	frame(a, w)
	if a.pane != 0 || !a.filesActive(w) || v.cur != wd {
		t.Fatalf("setup split web tab: pane=%d active=%q cur=%v", a.pane, a.activeTerm["w1"], v.cur)
	}

	// 关闭网页标签：应切回来源会话 t1，而不是同格末尾的 README.md 或 t2。
	a.focusTerm = false
	a.closeTab(appL())
	frame(a, w)
	if a.pane != 0 || a.activeTerm["w1"] != "t1" || !a.focusTerm {
		t.Fatalf("split same-pane close: pane=%d active=%q focusTerm=%v, want 0/t1/true", a.pane, a.activeTerm["w1"], a.focusTerm)
	}
}

func TestWebTabCloseInOwnSplitPaneReturnsToSourceSession(t *testing.T) {
	a, w := columnsApp()
	a.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1", "t2"}, []string{"t3"}, 0),
	}
	a.activeTerm["w1"] = "t1"
	frame(a, w)

	// 在 t1 打开网页后，把网页单独拖出为第三格，然后关闭网页：第三格收起，焦点回到 t1。
	_, wd := a.openWebTab(w, "https://example.com", true)
	frame(a, w)
	a.moveTab(w, docKey(wd), 1, sideRight)
	frame(a, w)
	if a.pane != 2 || a.currentKey(w) != docKey(wd) {
		t.Fatalf("expected web tab alone in pane 2, got pane=%d key=%q", a.pane, a.currentKey(w))
	}

	a.focusTerm = false
	a.closeTab(appL())
	frame(a, w)
	if a.pane != 0 || a.activeTerm["w1"] != "t1" || !a.focusTerm {
		t.Fatalf("split own-pane close: pane=%d active=%q focusTerm=%v, want 0/t1/true", a.pane, a.activeTerm["w1"], a.focusTerm)
	}
}

func TestWebTabCloseInOtherPopulatedSplitPaneStaysInPane(t *testing.T) {
	a, w := columnsApp()
	a.state.Panes = map[string]layoutState{
		"w1": twoCols([]string{"t1", "t2"}, []string{"t3"}, 0),
	}
	a.activeTerm["w1"] = "t1"
	frame(a, w)

	// 从 Pane 0 (t1) 打开网页后移入 Pane 1（与 t3 同格），关闭网页时应留在 Pane 1 的 t3，不跨格抢焦点。
	_, wd := a.openWebTab(w, "https://example.com", true)
	frame(a, w)
	a.moveTab(w, docKey(wd), 1, sideIn)
	frame(a, w)
	if a.pane != 1 || a.currentKey(w) != docKey(wd) {
		t.Fatalf("expected web tab in pane 1, got pane=%d key=%q", a.pane, a.currentKey(w))
	}

	a.closeTab(appL())
	frame(a, w)
	if a.pane != 1 || a.activeTerm["w1"] != "t3" {
		t.Fatalf("split other-pane close: pane=%d active=%q, want 1/t3", a.pane, a.activeTerm["w1"])
	}
}
