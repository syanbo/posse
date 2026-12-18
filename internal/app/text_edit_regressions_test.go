package app

import (
	"os"
	"path/filepath"
	"testing"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"posse/internal/files"
)

// TestSaveThenEditMarksDirtyAndUpdatesDirtyCount 验证保存一次（⌘S）后再编辑，
// watchDocEditorVersion 仍能感知未保存态翻转并推进 dirtyCount（防止关窗防丢提醒失效）。
func TestSaveThenEditMarksDirtyAndUpdatesDirtyCount(t *testing.T) {
	a := previewApp(t)
	root := t.TempDir()
	path := filepath.Join(root, "note.txt")
	if err := os.WriteFile(path, []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.workspaces = []workspace{{ID: "w1", Name: "w1", Path: root}}
	a.selected = "w1"
	tt := newTester(a.build, 1000, 700)
	tt.Frame()

	a.openFile(&a.workspaces[0], path, 0, [2]int{})
	v := a.filesFor(&a.workspaces[0])
	d := v.cur
	until(t, tt, "doc loaded", func() bool { return d.kind == docText && d.ed.Buffer != nil })

	// 第一次编辑：应标记脏态并递增 dirtyCount。
	d.ed.Insert("first ")
	until(t, tt, "first edit dirty", func() bool { return d.isModified() && a.dirtyCount.Load() == 1 })

	// 模拟 ⌘S 保存成功（MarkSnapshotSaved 不递增 Buffer.version）。
	snap := d.ed.Buffer.Snapshot()
	if err := os.WriteFile(path, []byte(snap.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	d.savedSnapshot(&fileSave{buffer: d.ed.Buffer, snapshot: snap}, files.Version{Stamp: files.StatFile(path)})
	a.markDirty()
	until(t, tt, "clean after save", func() bool { return !d.isModified() && a.dirtyCount.Load() == 0 })

	// 第二次编辑：必须重新触发脏态刷新与 dirtyCount == 1。
	d.ed.Insert("second ")
	until(t, tt, "second edit dirty", func() bool { return d.isModified() && a.dirtyCount.Load() == 1 })
}

// TestAsyncSaveWithInFlightEditThenUndoClearsDirty 验证异步保存过程中继续编辑 B，
// 随后保存 A 完成、用户撤销回到 A 时，reportedMod 仍与当前缓冲一致，脏点与 dirtyCount 正确归零。
func TestAsyncSaveWithInFlightEditThenUndoClearsDirty(t *testing.T) {
	a := previewApp(t)
	root := t.TempDir()
	path := filepath.Join(root, "async.txt")
	if err := os.WriteFile(path, []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.workspaces = []workspace{{ID: "w1", Name: "w1", Path: root}}
	a.selected = "w1"
	tt := newTester(a.build, 1000, 700)
	tt.Frame()

	a.openFile(&a.workspaces[0], path, 0, [2]int{})
	v := a.filesFor(&a.workspaces[0])
	d := v.cur
	until(t, tt, "doc loaded", func() bool { return d.kind == docText && d.ed.Buffer != nil })

	// 编辑 A 并快照待保存。
	d.ed.Insert("A")
	until(t, tt, "edit A dirty", func() bool { return d.isModified() && a.dirtyCount.Load() == 1 })
	snapA := d.ed.Buffer.Snapshot()
	if err := os.WriteFile(path, []byte(snapA.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	// 保存 A 尚未返回期间，用户继续编辑 B（paste 独立成步）。
	d.ed.Insert("B")
	tt.Frame()

	// 保存 A 的异步响应到达：当前缓冲仍是 B（已修改），reportedMod 必须保持 true。
	d.savedSnapshot(&fileSave{buffer: d.ed.Buffer, snapshot: snapA}, files.Version{Stamp: files.StatFile(path)})
	if !d.isModified() || !d.reportedMod {
		t.Fatalf("after saving A while buffer is at B: isModified=%v reportedMod=%v, want true/true", d.isModified(), d.reportedMod)
	}
	a.markDirty()
	until(t, tt, "still dirty at B", func() bool { return a.dirtyCount.Load() == 1 })

	// 撤销 B 回到已保存的 A：脏态必须归零。
	d.ed.Run(editor.Undo)
	until(t, tt, "clean after undo to A", func() bool { return !d.isModified() && !d.reportedMod && a.dirtyCount.Load() == 0 })
}

// TestPtrSignalCarriesCaretAtZeroAndUndoAcrossReactiveRebuild 验证 fieldInput / fieldArea
// 经 ptrSignal 复用活跃 Signal 后，在 reactive 重建时保留 0 位光标、选区与撤销历史。
func TestPtrSignalCarriesCaretAtZeroAndUndoAcrossReactiveRebuild(t *testing.T) {
	a := previewApp(t)
	lineVal := "abc"
	areaVal := "first\nsecond"
	var lineIn *ui.TextInputElement
	var areaIn *ui.TextAreaElement
	tt := newTester(func() {
		a.reactive(func() {
			ui.Column().Children(func() {
				lineIn = fieldInput(&lineVal, "line").OnChange(func() { a.markDirty() })
				areaIn = fieldArea(&areaVal, "area", 64).OnChange(func() { a.markDirty() })
			})
		})
	}, 400, 260)
	tt.Frame()

	// 1. 单行框光标移到索引 1 按退格 -> 应停在索引 0，不得跳回文末。
	lineIn.Focus()
	lineIn.SetTextSelection(1, 1)
	tt.Frame()
	tt.Key(0, ui.KeyBackspace)
	tt.Frame()
	if lineVal != "bc" {
		t.Fatalf("after backspace: lineVal=%q want bc", lineVal)
	}
	if s0, s1 := lineIn.TextSelection(); s0 != 0 || s1 != 0 {
		t.Fatalf("caret at 0 jumped after rebuild: got (%d,%d), want (0,0)", s0, s1)
	}
	// Undo 必须保留并写回 *value。
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Frame()
	if lineVal != "abc" {
		t.Fatalf("undo did not restore lineVal: got %q want abc", lineVal)
	}

	// 2. 多行 fieldArea 中间编辑触发 reactive 重建 -> 光标停在编辑处且可撤销。
	areaIn.Focus()
	areaIn.SetTextSelection(5, 5)
	tt.Frame()
	tt.Type("X")
	tt.Frame()
	if areaVal != "firstX\nsecond" {
		t.Fatalf("areaVal=%q want firstX\\nsecond", areaVal)
	}
	if s0, s1 := areaIn.TextSelection(); s0 != 6 || s1 != 6 {
		t.Fatalf("fieldArea caret jumped after rebuild: got (%d,%d), want (6,6)", s0, s1)
	}
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Frame()
	if areaVal != "first\nsecond" {
		t.Fatalf("fieldArea undo lost across rebuild: got %q", areaVal)
	}
}

// TestJSONFormatShortcutInEditorFormatsInsteadOfTyping 验证代码编辑器聚焦 .json 文件时
// 按 ⌥⇧F（formatJSON）直接格式化而非交给输入法插入字符 Ï。
func TestJSONFormatShortcutInEditorFormatsInsteadOfTyping(t *testing.T) {
	a := previewApp(t)
	root := t.TempDir()
	path := filepath.Join(root, "data.json")
	if err := os.WriteFile(path, []byte(`{"a":1,"b":2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a.workspaces = []workspace{{ID: "w1", Name: "w1", Path: root}}
	a.selected = "w1"
	tt := newTester(a.build, 1000, 700)
	tt.Frame()

	a.openFile(&a.workspaces[0], path, 0, [2]int{})
	v := a.filesFor(&a.workspaces[0])
	d := v.cur
	until(t, tt, "json loaded", func() bool { return d.kind == docText && d.ed.Buffer != nil })
	d.edRef.Focus()
	tt.Frame()

	tt.Key(ui.Alt|ui.Shift, ui.KeyF)
	tt.Frame()
	want := "{\n  \"a\": 1,\n  \"b\": 2\n}"
	if got := d.ed.Buffer.String(); got != want {
		t.Fatalf("Alt+Shift+F on json got %q, want %q", got, want)
	}
}

// TestActiveFilesViewResolvesDiscussionDocSubTab 验证讨论页打开多个工作区文件子标签时，
// 切换子标签后 activeFilesView 始终返回当前激活子标签所属工作区的 filesView（使 ⌘S / ⌥⇧F / 缩放命中目标文档）。
func TestActiveFilesViewResolvesDiscussionDocSubTab(t *testing.T) {
	a := previewApp(t)
	root1 := t.TempDir()
	root2 := t.TempDir()
	path1 := filepath.Join(root1, "one.json")
	path2 := filepath.Join(root2, "two.json")
	if err := os.WriteFile(path1, []byte(`{"x":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path2, []byte(`{"y":2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	a.workspaces = []workspace{
		{ID: "w1", Name: "w1", Path: root1},
		{ID: "w2", Name: "w2", Path: root2},
	}
	v1 := a.filesFor(&a.workspaces[0])
	v2 := a.filesFor(&a.workspaces[1])
	a.openFile(&a.workspaces[0], path1, 0, [2]int{})
	a.openFile(&a.workspaces[1], path2, 0, [2]int{})
	doc1, doc2 := v1.cur, v2.cur

	roomKey := "d1"
	a.selected = discKeyPrefix + roomKey
	ts := &discTabState{
		tabs: []discSubTab{
			{key: docKey(doc1), wsID: "w1"},
			{key: docKey(doc2), wsID: "w2"},
		},
		active: docKey(doc1),
	}
	a.disc.tabStates = map[string]*discTabState{roomKey: ts}

	if got := a.activeFilesView(nil); got != v1 {
		t.Fatalf("activeFilesView on subtab 1 = %p, want %p", got, v1)
	}
	ts.active = docKey(doc2)
	if got := a.activeFilesView(nil); got != v2 {
		t.Fatalf("activeFilesView on subtab 2 = %p, want %p", got, v2)
	}
}

// TestApplyContentReloadAlignsUTF8RuneBoundary 验证外部磁盘重载干净文件时，
// 光标列夹紧后落在合法 UTF-8 字符起始边界。
func TestApplyContentReloadAlignsUTF8RuneBoundary(t *testing.T) {
	a := previewApp(t)
	d := newFileDoc("/tmp/utf8.txt")
	a.applyContent(d, files.Content{Kind: files.Text, Text: "abcdef\n"}, nil)
	// 光标放在字节列 4（位于新文本中文字符「中」[0..3) / 「文」[3..6) 的中间字节 4）。
	d.ed.Select(4, 4)

	a.applyContent(d, files.Content{Kind: files.Text, Text: "中文\n"}, nil)
	pos := d.ed.CursorPos()
	line := d.ed.Buffer.Snapshot().Line(pos.Line)
	if pos.Col < len(line) && !utf8.RuneStart(line[pos.Col]) {
		t.Fatalf("cursor col %d split UTF-8 rune in %q", pos.Col, line)
	}
}

// TestMDLiveCodeFenceEnterDoesNotContinueList 验证 Markdown 实时编辑中，
// 在围栏代码块与 YAML frontmatter 内按 Enter / Tab 不会误触 Markdown 列表自动续行或缩进改写。
func TestMDLiveCodeFenceEnterDoesNotContinueList(t *testing.T) {
	a := previewApp(t)
	root := t.TempDir()
	path := filepath.Join(root, "doc.md")
	src := "---\ntags:\n- tag1\n---\n\n```yaml\n- item\n```\n"
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	a.workspaces = []workspace{{ID: "w1", Name: "w1", Path: root}}
	a.selected = "w1"
	tt := newTester(a.build, 1000, 700)
	tt.Frame()

	a.openFile(&a.workspaces[0], path, 0, [2]int{})
	v := a.filesFor(&a.workspaces[0])
	d := v.cur
	d.mdReadOnly = false
	a.markDirty()
	until(t, tt, "mdlive ready", func() bool { return d.kind == docText && d.liveBuf != nil && d.mdLive.ref.Valid() })
	d.mdLive.ref.Focus()
	tt.Frame()

	// 1. YAML frontmatter 的 "- tag1" 行尾按 Enter 不应自动补 "- "。
	fmEnd := len("---\ntags:\n- tag1")
	for range fmEnd {
		tt.Key(0, ui.KeyRight)
	}
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	wantAfterFM := "---\ntags:\n- tag1\n\n---\n\n```yaml\n- item\n```\n"
	if got := d.liveBuf.String(); got != wantAfterFM {
		t.Fatalf("Enter inside frontmatter produced %q, want %q", got, wantAfterFM)
	}

	// 2. 移到围栏代码块内 "- item" 行尾按 Tab 不应被 Markdown 列表缩进改写为 "  - item"。
	fenceItemEnd := len("---\ntags:\n- tag1\n\n---\n\n```yaml\n- item")
	for range fenceItemEnd - (fmEnd + 1) {
		tt.Key(0, ui.KeyRight)
	}
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if got := d.liveBuf.String(); got != wantAfterFM {
		t.Fatalf("Tab inside code fence mutated buffer: got %q, want %q", got, wantAfterFM)
	}

	// 3. 重新聚焦后在围栏代码块内 "- item" 行尾按 Enter 不应自动补 "- "。
	d.mdLive.ref.Focus()
	tt.Frame()
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	wantAfterFence := "---\ntags:\n- tag1\n\n---\n\n```yaml\n- item\n\n```\n"
	if got := d.liveBuf.String(); got != wantAfterFence {
		t.Fatalf("Enter inside code fence produced %q, want %q", got, wantAfterFence)
	}
}
