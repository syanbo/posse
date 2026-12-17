package desk

import (
	"os"
	"path/filepath"
	"testing"
)

type fakeDragPasteboard struct {
	count int64
	paths []string
}

func (f *fakeDragPasteboard) ChangeCount() (int64, bool) { return f.count, true }
func (f *fakeDragPasteboard) ReadFilePaths() (DragSourceSnapshot, bool) {
	return DragSourceSnapshot{ChangeCount: f.count, Paths: append([]string(nil), f.paths...)}, true
}

func TestDragSourceWatcherAndOfferBuild(t *testing.T) {
	tmp := t.TempDir()
	f1 := filepath.Join(tmp, "report.pdf")
	if err := os.WriteFile(f1, []byte("%PDF-1.7 test"), 0o644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(tmp, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f2 := filepath.Join(subDir, "report.pdf")
	if err := os.WriteFile(f2, []byte("second"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tmp, "escape.txt")
	if err := os.Symlink(f1, link); err != nil {
		t.Fatal(err)
	}

	pb := &fakeDragPasteboard{count: 10, paths: []string{f1}}
	w := NewDragSourceWatcher(pb)
	w.SyncInitial()

	// 初始基线一致时不应触发
	if _, changed := w.Poll(); changed {
		t.Fatal("expected no change at initial baseline")
	}

	// 新拖拽产生：包含同名文件、目录与符号链接
	pb.count = 11
	pb.paths = []string{f1, f2, subDir, link, "relative/bad.txt"}
	snap, changed := w.Poll()
	if !changed || snap.ChangeCount != 11 {
		t.Fatalf("Poll = (%+v, %v), want changed count 11", snap, changed)
	}
	items, approved := BuildDragSourceOffer(snap.Paths)
	if len(items) != 3 || len(approved) != 3 {
		t.Fatalf("got %d items (%+v), want 3 (symlink and relative skipped)", len(items), items)
	}
	if items[0].Name != "report.pdf" || items[0].UTI != "com.adobe.pdf" || items[0].IsDir {
		t.Fatalf("items[0] = %+v", items[0])
	}
	if items[1].Name != "report (2).pdf" || items[1].Index != 1 {
		t.Fatalf("items[1] = %+v, want collision-deduped report (2).pdf", items[1])
	}
	if items[2].Name != "sub" || !items[2].IsDir || items[2].UTI != "public.folder" {
		t.Fatalf("items[2] = %+v, want folder sub", items[2])
	}
	// NH-DO-2：验证常见 macOS 包目录 UTI 推导
	if got := InferDragItemUTI("Demo.app", true); got != "com.apple.application-bundle" {
		t.Fatalf("InferDragItemUTI(.app) = %q", got)
	}
	if got := InferDragItemUTI("Notes.rtfd", true); got != "com.apple.rtfd" {
		t.Fatalf("InferDragItemUTI(.rtfd) = %q", got)
	}

	// 非文件拖拽（如拖选文本）：应回报 changed=true 但 paths 为空，供调用方清空旧报价
	pb.count = 12
	pb.paths = nil
	snap2, changed2 := w.Poll()
	if !changed2 || len(snap2.Paths) != 0 {
		t.Fatalf("non-file drag Poll = (%+v, %v)", snap2, changed2)
	}
}

func TestScanPullItemFileAndDirectorySkipsSymlinks(t *testing.T) {
	tmp := t.TempDir()
	single := filepath.Join(tmp, "note.txt")
	if err := os.WriteFile(single, []byte("hello pull"), 0o644); err != nil {
		t.Fatal(err)
	}
	topName, isDir, entries, srcMap, total, err := ScanPullItem(single)
	if err != nil {
		t.Fatalf("ScanPullItem single: %v", err)
	}
	if topName != "note.txt" || isDir || len(entries) != 1 || total != 10 || srcMap[""] != "note.txt" {
		t.Fatalf("single = (%q, %v, %+v, %+v, %d)", topName, isDir, entries, srcMap, total)
	}

	// 目录包含嵌套普通文件、含冒号文件名及符号链接
	bundle := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(filepath.Join(bundle, "nested"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "nested", "2026:12:17.log"), []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(single, filepath.Join(bundle, "secret-link.txt")); err != nil {
		t.Fatal(err)
	}
	topName, isDir, entries, srcMap, total, err = ScanPullItem(bundle)
	if err != nil {
		t.Fatalf("ScanPullItem dir: %v", err)
	}
	if topName != "bundle" || !isDir || total != 3 || len(entries) != 2 {
		t.Fatalf("dir = (%q, %v, %+v, total=%d)", topName, isDir, entries, total)
	}
	if srcMap["nested/2026_12_17.log"] != filepath.Join("nested", "2026:12:17.log") {
		t.Fatalf("srcMap = %+v, want sanitized key mapping to original colon filename", srcMap)
	}

	// 顶层符号链接必须直接拒绝
	topLink := filepath.Join(tmp, "top-link")
	if err := os.Symlink(single, topLink); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, _, err := ScanPullItem(topLink); err == nil {
		t.Fatal("expected ScanPullItem to reject top-level symlink")
	}
}
