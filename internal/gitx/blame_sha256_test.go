package gitx

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestBlameSHA256RepositoryDoesNotPanic(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Alice",
			"GIT_AUTHOR_EMAIL=alice@example.com",
			"GIT_COMMITTER_NAME=Alice",
			"GIT_COMMITTER_EMAIL=alice@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "--object-format=sha256", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("line1\nline2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "hello.txt")
	run("commit", "-m", "initial sha256 commit")

	lines, err := Blame(context.Background(), dir, "hello.txt")
	if err != nil {
		t.Fatalf("Blame on sha256 repo failed: %v", err)
	}
	if len(lines) != 2 {
		t.Fatalf("len(lines) = %d, want 2", len(lines))
	}
	for i, bl := range lines {
		if len(bl.Hash) != 64 {
			t.Fatalf("line %d hash len = %d (%q), want 64", i, len(bl.Hash), bl.Hash)
		}
		if bl.Author != "Alice" || bl.Summary != "initial sha256 commit" {
			t.Fatalf("line %d metadata mismatch: %+v", i, bl)
		}
	}
}
