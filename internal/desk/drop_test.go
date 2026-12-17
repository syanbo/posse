package desk

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSanitizeDropRelPath(t *testing.T) {
	valid := []string{"report.pdf", "folder/sub/code.go", "截图 2026.png"}
	for _, v := range valid {
		got, err := SanitizeDropRelPath(v)
		if err != nil || got != v {
			t.Fatalf("SanitizeDropRelPath(%q) = (%q, %v), want (%q, nil)", v, got, err, v)
		}
	}
	bad := []string{
		"",
		"/",
		"/etc/passwd",
		"../secret",
		"a/../../b",
		"a/./b",
		"a//b",
		"a\\b",
		"foo\x00bar",
		"C:file.txt",
		strings.Repeat("a", 256),
	}
	for _, b := range bad {
		if _, err := SanitizeDropRelPath(b); err == nil {
			t.Fatalf("SanitizeDropRelPath(%q) unexpectedly succeeded", b)
		}
	}
}

func TestAllocateDropTopNameAndScanDropPaths(t *testing.T) {
	dst := t.TempDir()
	root, err := os.OpenRoot(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// 冲突重命名不覆盖既有文件，且同批次 reserved 集合防止静默互覆盖（MF-3-1）
	if err := os.WriteFile(filepath.Join(dst, "note.txt"), []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	reserved := map[string]bool{}
	name1, err := AllocateDropTopName(root, "note.txt", reserved)
	if err != nil || name1 != "note (2).txt" {
		t.Fatalf("AllocateDropTopName #1 = (%q, %v), want (note (2).txt, nil)", name1, err)
	}
	name2, err := AllocateDropTopName(root, "note (2).txt", reserved)
	if err != nil || name2 != "note (2) (2).txt" {
		t.Fatalf("AllocateDropTopName #2 = (%q, %v), want (note (2) (2).txt, nil)", name2, err)
	}

	// 扫描文件、目录、预冲突同名项（foo (2).txt + 双 foo.txt）与子目录冒号文件名（SF-3-3），确认软链被跳过
	src := t.TempDir()
	dirA := filepath.Join(src, "a")
	dirB := filepath.Join(src, "b")
	dirC := filepath.Join(src, "c")
	subDir := filepath.Join(src, "pkg", "nested")
	for _, dir := range []string{dirA, dirB, dirC, subDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f0 := filepath.Join(dirC, "dup (2).txt")
	f1 := filepath.Join(dirA, "dup.txt")
	f2 := filepath.Join(dirB, "dup.txt")
	f3 := filepath.Join(subDir, "main.go")
	fColon := filepath.Join(subDir, "2026:12:17.pdf")
	link := filepath.Join(src, "pkg", "escape.link")
	_ = os.WriteFile(f0, []byte("zero"), 0o644)
	_ = os.WriteFile(f1, []byte("alpha"), 0o644)
	_ = os.WriteFile(f2, []byte("beta"), 0o644)
	_ = os.WriteFile(f3, []byte("package main"), 0o644)
	_ = os.WriteFile(fColon, []byte("pdf"), 0o644)
	_ = os.Symlink("/etc/hosts", link)

	entries, byRel, total, skipped, err := ScanDropPaths([]string{f0, f1, f2, filepath.Join(src, "pkg")})
	if err != nil {
		t.Fatalf("ScanDropPaths: %v", err)
	}
	if skipped != 1 {
		t.Fatalf("skipped symlinks = %d, want 1", skipped)
	}
	if total != int64(len("zero")+len("alpha")+len("beta")+len("package main")+len("pdf")) {
		t.Fatalf("total bytes = %d, unexpected", total)
	}
	for _, want := range []string{"dup (2).txt", "dup.txt", "dup (3).txt", "pkg/nested/main.go", "pkg/nested/2026_12_17.pdf"} {
		if _, ok := byRel[want]; !ok {
			t.Fatalf("missing %q in %v", want, byRel)
		}
	}
	for _, e := range entries {
		if strings.Contains(e.RelPath, "escape") {
			t.Fatalf("symlink unexpectedly included: %+v", e)
		}
		if !e.IsDir && len(e.SHA256) != 64 {
			t.Fatalf("missing sha256 for %+v", e)
		}
	}
}
