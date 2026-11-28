package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/files"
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

			// 两边预览可以切换到不同模式，源码改动会立即出现在另一边。
			copyView.preview = false
			tt.Frame()
			tt.Key(ui.Cmd, ui.KeyA)
			tt.Type("# Split draft")
			tt.Frame()
			if !original.mdPreview() || copyView.mdPreview() || !tt.HasText("Split draft") ||
				original.ed.Buffer.String() != "# Split draft" || !original.isModified() {
				t.Fatalf("split edit or preview state was lost: %q", original.ed.Buffer.String())
			}
			tt.Key(ui.Cmd, ui.KeyZ)
			tt.Frame()
			if original.isModified() {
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
