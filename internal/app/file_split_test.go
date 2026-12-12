package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	"posse/internal/files"
	"posse/internal/gitx"
)

func TestFileTabSplitMenu(t *testing.T) {
	for _, tc := range []struct {
		label string
		move  string
		axis  string
	}{
		{"向右拆分", "拆分并右移", splitH},
		{"向下拆分", "拆分并下移", splitV},
	} {
		t.Run(tc.axis, func(t *testing.T) {
			a := previewApp(t)
			root := filesWorkspace(t, a)
			a.selected = "w2"
			a.state.SidebarHidden = true
			w := a.workspace("w2")
			a.openFile(w, filepath.Join(root, "README.md"), 0, [2]int{})
			tt := newPreviewTester(a, true)
			v := a.files[w.ID]
			original := v.cur
			until(t, tt, "README", func() bool { return original.kind == docText })
			if err := tt.RightClick("README.md"); err != nil {
				t.Fatal(err)
			}
			tt.Frame()
			for _, item := range []string{"向右拆分", "拆分并右移", "向下拆分", "拆分并下移"} {
				if !tt.HasText(item) {
					t.Fatalf("missing menu item %q", item)
				}
			}
			if tc.axis == splitH && os.Getenv("POSSE_PREVIEW_DIR") != "" {
				settle(tt)
				savePNG(t, tt, "file-split-menu.png")
			}
			chooseMenu(t, tt, tc.label)
			copyView := v.cur
			if len(a.cols) != 2 || a.tree.split != tc.axis || a.pane != 1 || copyView == original ||
				a.cols[0].active != docKey(original) || a.cols[1].active != docKey(copyView) ||
				copyView.ed.Buffer != original.ed.Buffer {
				t.Fatalf("split did not open a focused view of the same file: %+v", a.cols)
			}

			// 两边可以切换到不同模式，源码改动会立即同步到另一边预览与实时编辑缓冲区。
			copyView.preview = false
			a.markDirty()
			tt.Frame()
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Type("# Split draft")
			tt.Frame()
			if !original.mdPreview() || !original.mdReadOnly || copyView.mdPreview() ||
				!tt.HasText("Split draft") ||
				original.ed.Buffer.String() != "# Split draft" || !original.isModified() {
				t.Fatalf("split edit or preview state was lost: %q", original.ed.Buffer.String())
			}
			// 切到实时编辑态后，共享缓冲区的草稿同步到 liveBuf；撤销后两边同步恢复干净状态。
			original.mdReadOnly = false
			a.markDirty()
			tt.Frame()
			if original.liveBuf == nil || original.liveBuf.String() != "# Split draft" {
				t.Fatalf("split live edit buffer did not sync: %v", original.liveBuf)
			}
			tt.Key(ui.Cmd, ui.KeyZ)
			tt.Frame()
			if original.isModified() || original.liveBuf.String() == "# Split draft" {
				t.Fatal("undo left the shared document dirty")
			}

			// 用正常的快速打开入口在新格看另一个文件。
			tt.Key(ui.Cmd, ui.KeyP)
			tt.Type("main.go")
			until(t, tt, "second file in quick open", func() bool {
				return len(a.quick.matches) > 0 && a.quick.matches[0].Path == "main.go"
			})
			tt.Key(0, ui.KeyEnter)
			until(t, tt, "second file in the split", func() bool {
				return v.cur.path == filepath.Join(root, "main.go") && v.cur.kind == docText
			})
			if a.pane != 1 || a.cols[0].active != docKey(original) || a.cols[1].active != docKey(v.cur) {
				t.Fatalf("opened the second file in the wrong pane: %+v", a.cols)
			}
			if os.Getenv("POSSE_PREVIEW_DIR") != "" {
				savePNG(t, tt, "file-split-"+tc.axis+".png")
			}
			second := v.cur
			if err := tt.RightClick("main.go"); err != nil {
				t.Fatal(err)
			}
			chooseMenu(t, tt, tc.move)
			if len(a.cols) != 3 || len(v.docs) != 3 || a.pane != 2 || v.cur != second ||
				a.cols[1].active != docKey(copyView) {
				t.Fatalf("move should put the existing tab in a new pane: %+v", a.cols)
			}
		})
	}
}

func TestFileSplitCloseAndSave(t *testing.T) {
	a := previewApp(t)
	root := filesWorkspace(t, a)
	a.selected = "w2"
	w := a.workspace("w2")
	path := filepath.Join(root, "main.go")
	a.openFile(w, path, 0, [2]int{})
	tt := newTester(a.build, 1200, 760)
	v := a.files[w.ID]
	original := v.cur
	until(t, tt, "file", func() bool { return original.kind == docText })
	a.splitFileTab(w, original, 0, sideRight)
	tt.Frame()
	copyView := v.cur
	original.ed.Select(0, 0)
	copyView.ed.Select(copyView.ed.Buffer.Len(), copyView.ed.Buffer.Len())
	copyView.ed.Insert("\n// draft")
	if original.ed.Cursor() != 0 || len(a.dirtyDocs()) != 1 {
		t.Fatal("views must keep their own cursors and share one dirty document")
	}
	a.closeDoc(v, original)
	tt.Frame()
	if a.unsaved != nil || !slices.Equal(v.docs, []*fileDoc{copyView}) || a.splitShown() || !copyView.isModified() {
		t.Fatal("closing the first view should keep the draft in the second")
	}
	tt.Key(ui.Cmd, ui.KeyS)
	until(t, tt, "shared draft saved", func() bool { return !copyView.needsSave() })
	onDisk, err := os.ReadFile(path)
	if err != nil || !strings.HasSuffix(string(onDisk), "// draft") {
		t.Fatalf("disk content = %q, err = %v", onDisk, err)
	}
	copyView.ed.Insert(" again")
	a.closeDoc(v, copyView)
	if a.unsaved == nil || !slices.Equal(a.unsaved.docs, []*fileDoc{copyView}) {
		t.Fatal("closing the last dirty view should prompt once")
	}
}

func TestFileSplitRestoreAndMerge(t *testing.T) {
	a, w := columnsApp()
	w.Terminals = nil
	v, docs := docsApp(t, a, w, "README.md", "main.go")
	a.selectKey(w, docKey(docs[0]), true)
	frame(a, w)
	a.splitFileTab(w, docs[0], 0, sideRight)
	frame(a, w)
	a.splitFileTab(w, v.cur, 1, sideBottom)
	frame(a, w)
	key := a.currentKey(w)
	data, err := json.Marshal(a.state)
	if err != nil {
		t.Fatal(err)
	}
	b, restored := columnsApp()
	*restored = *w
	if err := json.Unmarshal(data, &b.state); err != nil {
		t.Fatal(err)
	}
	frame(b, restored)
	if len(b.cols) != 3 || b.pane != 2 || b.currentKey(restored) != key {
		t.Fatalf("lost layout or focus on restore: %+v", b.cols)
	}
	bv := b.files[w.ID]
	active := bv.cur
	if len(active.documentViews()) != 3 {
		t.Fatal("restored views do not share a document")
	}
	b.applyContent(active, files.Content{Text: "draft base"}, nil)
	active.ed.Insert("draft ")
	b.moveTab(restored, key, 1, sideIn)
	frame(b, restored)
	if len(b.cols) != 2 || len(bv.docs) != 3 || !bv.cur.isModified() {
		t.Fatal("moving onto an existing view should reuse it")
	}
	remaining := bv.cur
	b.mergeColumns(restored)
	frame(b, restored)
	if b.splitShown() || len(bv.docs) != 2 || bv.cur != remaining || !remaining.isModified() || b.unsaved != nil {
		t.Fatal("merging should retain the selected view and its draft")
	}
}

func interactivePreviewShell(t *testing.T, a *app, v *termView) *terminal.Terminal {
	t.Helper()
	light, dark := terminalThemes()
	term, err := terminal.New(terminal.Options{
		Conn:      nopConn{make(chan struct{})},
		Font:      terminal.Font{Family: termFontFamily, Size: defaultFontSize},
		Theme:     light,
		DarkTheme: dark,
		OnKey:     func(mods ui.Modifiers, key ui.Key) bool { return a.termKey(v, v.id, mods, key) },
		OnText:    func(text string) bool { return a.termFindText(v, text) },
	})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { term.Close() })
	term.Feed([]byte("hello from left terminal\r\nsecond line hello\r\n"))
	return term
}

// 分栏后左侧终端、右侧 Markdown 预览：⌘F 按当前焦点格生效，右侧预览不再抢走左侧终端的 ⌘F。
func TestSplitTermAndMarkdownFind(t *testing.T) {
	a := previewApp(t)
	root := filesWorkspace(t, a)
	a.selected = "w2"
	a.state.SidebarHidden = true
	w := a.workspace("w2")
	w.Terminals = []terminalInfo{{ID: "t_left", Agent: "claude", Running: true, Title: "Chat"}}
	a.activeTerm[w.ID] = "t_left"
	vLeft := &termView{id: "t_left"}
	vLeft.term = interactivePreviewShell(t, a, vLeft)
	a.panes = [maxColumns]*termView{vLeft}

	readmePath := filepath.Join(root, "README.md")
	a.openFile(w, readmePath, 0, [2]int{})
	fv := a.files[w.ID]
	mdDoc := fv.cur
	a.state.Panes = map[string]layoutState{w.ID: twoCols([]string{"t_left"}, []string{docKey(mdDoc)}, 0)}
	a.activeTerm[w.ID] = "t_left"
	a.focusTerm = true

	tt := newTester(a.build, 1200, 760)
	until(t, tt, "README loaded", func() bool { return mdDoc.kind == docText && mdDoc.mdPreview() })
	tt.Frame()

	// 焦点在左侧终端，按 ⌘F 应打开左侧终端查找栏，而不是右侧 Markdown 查找栏
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !vLeft.find.open || mdDoc.find.open {
		t.Fatalf("left term Cmd+F: termFind=%v docFind=%v pane=%d", vLeft.find.open, mdDoc.find.open, a.pane)
	}
	// Esc 关闭左侧终端查找栏
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if vLeft.find.open {
		t.Fatal("Escape should close left terminal find bar")
	}

	// 点击右侧 Markdown 预览区域，按 ⌘F 应打开右侧 Markdown 查找栏
	tt.ClickAt(ui.Point{X: 950, Y: 360})
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !mdDoc.find.open || vLeft.find.open || a.pane != 1 {
		t.Fatalf("right md Cmd+F: termFind=%v docFind=%v pane=%d", vLeft.find.open, mdDoc.find.open, a.pane)
	}

	// 右侧查找栏仍开着时点回左侧终端，再按 ⌘F 应打开左侧终端查找栏
	tt.ClickAt(ui.Point{X: 300, Y: 360})
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !vLeft.find.open || a.pane != 0 {
		t.Fatalf("back to left term Cmd+F: termFind=%v docFind=%v pane=%d", vLeft.find.open, mdDoc.find.open, a.pane)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if vLeft.find.open {
		t.Fatal("Escape should close left terminal find bar again")
	}

	// 拖完中间分隔线后不重新点回左格，直接按 ⌘F 仍应命中左侧终端（KeepFocus 保持焦点）
	left := navigationWidth()
	inner := 1200 - left - hairline
	gx := left + a.tree.weight[0]*inner
	tt.Press(ui.Point{X: gx, Y: 400}, 0)
	tt.Frame()
	tt.MoveTo(ui.Point{X: gx - 40, Y: 400})
	tt.Frame()
	tt.Release(ui.Point{X: gx - 40, Y: 400})
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !vLeft.find.open || a.pane != 0 {
		t.Fatalf("Cmd+F after dragging divider: termFind=%v pane=%d", vLeft.find.open, a.pane)
	}
}

// 分栏后左侧终端、右侧 Annotate（blameView）：右侧也不应抢走左侧终端的 ⌘F。
func TestSplitTermAndBlameFind(t *testing.T) {
	a := previewApp(t)
	root := filesWorkspace(t, a)
	a.selected = "w2"
	a.state.SidebarHidden = true
	w := a.workspace("w2")
	w.Terminals = []terminalInfo{{ID: "t_left", Agent: "claude", Running: true, Title: "Chat"}}
	vLeft := &termView{id: "t_left"}
	vLeft.term = interactivePreviewShell(t, a, vLeft)
	a.panes = [maxColumns]*termView{vLeft}

	goPath := filepath.Join(root, "main.go")
	a.openFile(w, goPath, 0, [2]int{})
	fv := a.files[w.ID]
	doc := fv.cur
	doc.blame = &blameDoc{
		root:   root,
		loaded: true,
		lines:  []gitx.BlameLine{{Hash: "1234567890abcdef", Author: "dev", Summary: "init", Text: "package main"}},
	}
	a.state.Panes = map[string]layoutState{w.ID: twoCols([]string{"t_left"}, []string{docKey(doc)}, 0)}
	a.activeTerm[w.ID] = "t_left"
	a.focusTerm = true

	tt := newTester(a.build, 1200, 760)
	until(t, tt, "main.go loaded", func() bool { return doc.kind == docText })
	tt.Frame()

	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !vLeft.find.open || doc.find.open {
		t.Fatalf("left term Cmd+F with right blame: termFind=%v docFind=%v", vLeft.find.open, doc.find.open)
	}
}

// 两侧都是 Markdown 预览分栏：⌘F 只打开当前焦点格的查找栏。
func TestSplitTwoMarkdownFind(t *testing.T) {
	a := previewApp(t)
	root := filesWorkspace(t, a)
	a.selected = "w2"
	a.state.SidebarHidden = true
	w := a.workspace("w2")
	readmePath := filepath.Join(root, "README.md")
	a.openFile(w, readmePath, 0, [2]int{})
	fv := a.files[w.ID]
	leftDoc := fv.cur
	tt := newTester(a.build, 1200, 760)
	until(t, tt, "README loaded", func() bool { return leftDoc.kind == docText && leftDoc.mdPreview() })

	a.splitFileTab(w, leftDoc, 0, sideRight)
	tt.Frame()
	rightDoc := fv.cur
	if rightDoc == leftDoc || !rightDoc.mdPreview() || a.pane != 1 {
		t.Fatalf("split setup failed: pane=%d same=%v preview=%v", a.pane, rightDoc == leftDoc, rightDoc.mdPreview())
	}

	// 焦点在右格，按 ⌘F 只开右格查找栏
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !rightDoc.find.open || leftDoc.find.open {
		t.Fatalf("right md Cmd+F: left=%v right=%v", leftDoc.find.open, rightDoc.find.open)
	}

	// 点进左格，按 ⌘F 打开左格查找栏
	tt.ClickAt(ui.Point{X: 300, Y: 360})
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !leftDoc.find.open || a.pane != 0 {
		t.Fatalf("left md Cmd+F: left=%v right=%v pane=%d", leftDoc.find.open, rightDoc.find.open, a.pane)
	}
}

// 左侧代码编辑器 + 右侧 Markdown 预览：
// 1. 焦点在左侧编辑器按 ⌘F 正向打开编辑器查找，不被右侧预览抢走；
// 2. 左侧编辑器查找栏保持打开时，切到右侧 Markdown 打开查找栏，⌘G / ⇧⌘G 仍命中右侧预览，不被左侧编辑器抢走；
// 3. 右侧预览按 Esc 关闭查找栏后归还焦点给自身容器。
func TestSplitEditorAndMarkdownFind(t *testing.T) {
	a := previewApp(t)
	root := filesWorkspace(t, a)
	a.selected = "w2"
	a.state.SidebarHidden = true
	w := a.workspace("w2")
	a.openFile(w, filepath.Join(root, "main.go"), 0, [2]int{})
	fv := a.files[w.ID]
	goDoc := fv.cur
	a.openFile(w, filepath.Join(root, "README.md"), 0, [2]int{})
	mdDoc := fv.cur
	a.state.Panes = map[string]layoutState{w.ID: twoCols([]string{docKey(goDoc)}, []string{docKey(mdDoc)}, 0)}
	fv.cur = goDoc

	tt := newTester(a.build, 1200, 760)
	until(t, tt, "both loaded", func() bool {
		return goDoc.kind == docText && mdDoc.kind == docText && mdDoc.mdPreview() &&
			fv.repos.scanned && !fv.repos.scanning && (fv.git == nil || !fv.git.poll.busy)
	})
	// 点进已加载完成的左格代码编辑器，按 ⌘F 并输入搜索词，正向验证编辑器查找栏打开且有命中
	tt.ClickAt(ui.Point{X: 300, Y: 360})
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	tt.Type("main")
	tt.Frame()
	edMatches, _ := goDoc.ed.FindMatches()
	if edMatches == 0 || mdDoc.find.open {
		t.Fatalf("left editor Cmd+F: edMatches=%d mdFind=%v", edMatches, mdDoc.find.open)
	}

	// 左格编辑器查找栏仍开着时点进右格 Markdown 预览，按 ⌘F 搜多次出现的词，再测 ⌘G / ⇧⌘G
	tt.ClickAt(ui.Point{X: 950, Y: 360})
	tt.Frame()
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	tt.Type("true")
	tt.Frame()
	tt.Frame()
	if !mdDoc.find.open || mdDoc.find.n < 2 || mdDoc.find.cur != 0 {
		t.Fatalf("right md find: open=%v n=%d cur=%d", mdDoc.find.open, mdDoc.find.n, mdDoc.find.cur)
	}
	tt.Key(ui.Cmd, ui.KeyG)
	tt.Frame()
	if mdDoc.find.cur != 1 {
		t.Fatalf("right md Cmd+G stolen or ignored: cur=%d, want 1", mdDoc.find.cur)
	}
	tt.Key(ui.Shift|ui.Cmd, ui.KeyG)
	tt.Frame()
	if mdDoc.find.cur != 0 || a.filesPanelOpen() {
		t.Fatalf("right md Shift+Cmd+G: cur=%d filesPanelOpen=%v", mdDoc.find.cur, a.filesPanelOpen())
	}
	// Esc 关闭右格查找栏，焦点归还给右格文档容器
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if mdDoc.find.open {
		t.Fatal("Escape should close right md find bar")
	}
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !mdDoc.find.open {
		t.Fatal("Cmd+F after closing md find bar should reopen it")
	}
}

// 键盘焦点在非焦点格（如 Tab 跨格）时：⌘F、⌘G、⇧⌘G 均归实际持焦点的分栏格，⇧⌘G 不误开右侧改动页。
func TestSplitTabFocusFindAndNext(t *testing.T) {
	a := previewApp(t)
	root := filesWorkspace(t, a)
	a.selected = "w2"
	a.state.SidebarHidden = true
	w := a.workspace("w2")
	w.Terminals = []terminalInfo{{ID: "t_left", Agent: "claude", Running: true, Title: "Chat"}}
	vLeft := &termView{id: "t_left"}
	vLeft.term = interactivePreviewShell(t, a, vLeft)
	a.panes = [maxColumns]*termView{vLeft}

	a.openFile(w, filepath.Join(root, "README.md"), 0, [2]int{})
	fv := a.files[w.ID]
	mdDoc := fv.cur
	// 初始点击左格终端拿到键盘焦点，再把逻辑焦点格设为右格 Markdown 预览，模拟键盘焦点留在非焦点格（同 Tab 跨格）
	a.state.Panes = map[string]layoutState{w.ID: twoCols([]string{"t_left"}, []string{docKey(mdDoc)}, 0)}
	a.activeTerm[w.ID] = "t_left"
	a.focusTerm = true
	tt := newTester(a.build, 1200, 760)
	until(t, tt, "README loaded", func() bool { return mdDoc.kind == docText && mdDoc.mdPreview() })
	tt.Frame()

	// 切换逻辑焦点格到右格但不抢走左格键盘焦点（等同 Tab 跨格后的状态：a.pane==1 但焦点在 paneRef[0] 内的左终端）
	mdDoc.focus = false
	a.focusColumn(w, 1, false)
	tt.Frame()
	if a.pane != 1 || !a.filesActive(w) {
		t.Fatalf("setup: pane=%d filesActive=%v", a.pane, a.filesActive(w))
	}

	// 按 ⌘F 打开左格终端查找栏，输入 "hello"
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Frame()
	if !vLeft.find.open || mdDoc.find.open {
		t.Fatalf("cross-pane Cmd+F: termFind=%v mdFind=%v", vLeft.find.open, mdDoc.find.open)
	}
	tt.Type("hello")
	tt.Frame()
	until(t, tt, "terminal matches", func() bool { return vLeft.term.SearchStatus().Total >= 2 })

	// ⌘G 和 ⇧⌘G 归左格终端查找，不误开右侧改动页
	tt.Key(ui.Cmd, ui.KeyG)
	tt.Frame()
	selAfterNext := vLeft.term.SearchStatus().Selected
	tt.Key(ui.Shift|ui.Cmd, ui.KeyG)
	tt.Frame()
	if a.filesPanelOpen() {
		t.Fatal("Shift+Cmd+G in cross-pane terminal find should not open git changes panel")
	}
	if selAfterNext == 0 {
		t.Fatalf("Cmd+G in cross-pane terminal find did not select a match: %+v", vLeft.term.SearchStatus())
	}
}
