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

	// 冲突重命名不覆盖既有文件
	if err := os.WriteFile(filepath.Join(dst, "note.txt"), []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := AllocateDropTopName(root, "note.txt")
	if err != nil || name != "note (2).txt" {
		t.Fatalf("AllocateDropTopName = (%q, %v), want (note (2).txt, nil)", name, err)
	}

	// 扫描文件、目录与同名顶层项，确认软链被跳过
	src := t.TempDir()
	dirA := filepath.Join(src, "a")
	dirB := filepath.Join(src, "b")
	subDir := filepath.Join(src, "pkg", "nested")
	if err := os.MkdirAll(dirA, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f1 := filepath.Join(dirA, "dup.txt")
	f2 := filepath.Join(dirB, "dup.txt")
	f3 := filepath.Join(subDir, "main.go")
	link := filepath.Join(src, "pkg", "escape.link")
	_ = os.WriteFile(f1, []byte("alpha"), 0o644)
	_ = os.WriteFile(f2, []byte("beta"), 0o644)
	_ = os.WriteFile(f3, []byte("package main"), 0o644)
	_ = os.Symlink("/etc/hosts", link)

	entries, byRel, total, skipped, err := ScanDropPaths([]string{f1, f2, filepath.Join(src, "pkg")})
	if err != nil {
		t.Fatalf("ScanDropPaths: %v", err)
	}
	if skipped != 1 {
		t.Fatalf("skipped symlinks = %d, want 1", skipped)
	}
	if total != int64(len("alpha")+len("beta")+len("package main")) {
		t.Fatalf("total bytes = %d, unexpected", total)
	}
	if _, ok := byRel["dup.txt"]; !ok {
		t.Fatalf("missing dup.txt in %v", byRel)
	}
	if _, ok := byRel["dup (2).txt"]; !ok {
		t.Fatalf("missing deduplicated dup (2).txt in %v", byRel)
	}
	if _, ok := byRel["pkg/nested/main.go"]; !ok {
		t.Fatalf("missing pkg/nested/main.go in %v", byRel)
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
