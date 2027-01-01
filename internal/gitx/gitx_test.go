package gitx

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := run(context.Background(), dir, args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 未跟踪文件数和是否有已跟踪改动要与 ls-files --others 和 status --untracked-files=no 的结果一致。
func TestDiffSummaryMatchesSeparateCommands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "config", "user.email", "t@example.com")
	gitIn(t, dir, "config", "user.name", "t")
	write(t, filepath.Join(dir, "a.txt"), "a\n")
	write(t, filepath.Join(dir, ".gitignore"), "*.log\nbuild/\n")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "base")
	gitIn(t, dir, "checkout", "-q", "-b", "feat")
	write(t, filepath.Join(dir, "b.txt"), "b\n")
	gitIn(t, dir, "add", "b.txt")
	gitIn(t, dir, "commit", "-q", "-m", "feat")

	type state struct {
		untracked int
		dirty     bool
	}
	old := func() state {
		var s state
		if out := gitIn(t, dir, "ls-files", "--others", "--exclude-standard"); out != "" {
			s.untracked = strings.Count(out, "\n") + 1
		}
		s.dirty = gitIn(t, dir, "status", "--porcelain", "--untracked-files=no") != ""
		return s
	}
	steps := []func(){
		func() {},
		func() { write(t, filepath.Join(dir, "new.txt"), "n\n") },
		func() {
			write(t, filepath.Join(dir, "deep/x/y.txt"), "y\n")
			write(t, filepath.Join(dir, "deep/z.txt"), "z\n")
			write(t, filepath.Join(dir, "debug.log"), "ignored\n")
			write(t, filepath.Join(dir, "build/out.bin"), "ignored\n")
			write(t, filepath.Join(dir, "with space ü.txt"), "s\n")
		},
		func() { write(t, filepath.Join(dir, "a.txt"), "changed\n") },
		func() { gitIn(t, dir, "add", "-N", "new.txt") },
	}
	for i, step := range steps {
		step()
		c, err := DiffSummary(ctx, dir, "main")
		if err != nil {
			t.Fatal(err)
		}
		want := old()
		if c.Untracked != want.untracked || c.Dirty != want.dirty {
			t.Fatalf("step %d: untracked=%d dirty=%v, want %d %v", i, c.Untracked, c.Dirty, want.untracked, want.dirty)
		}
		if c.Commits != 1 {
			t.Fatalf("step %d: commits=%d", i, c.Commits)
		}
	}
}

func TestUnmergedCommits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "config", "user.email", "t@example.com")
	gitIn(t, dir, "config", "user.name", "t")
	write(t, filepath.Join(dir, "a.txt"), "a\n")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "base")

	gitIn(t, dir, "checkout", "-q", "-b", "feat")
	if n, err := UnmergedCommits(ctx, dir, "main", "HEAD"); err != nil || n != 0 {
		t.Fatalf("no commits yet: got (%d, %v), want (0, nil)", n, err)
	}
	write(t, filepath.Join(dir, "b.txt"), "b\n")
	gitIn(t, dir, "add", "b.txt")
	gitIn(t, dir, "commit", "-q", "-m", "feat 1")
	if n, err := UnmergedCommits(ctx, dir, "main", "HEAD"); err != nil || n != 1 {
		t.Fatalf("1 unmerged commit: got (%d, %v), want (1, nil)", n, err)
	}

	// 合入 main 后，未合入提交数归零
	gitIn(t, dir, "checkout", "-q", "main")
	gitIn(t, dir, "merge", "--no-ff", "--no-edit", "feat")
	if n, err := UnmergedCommits(ctx, dir, "main", "feat"); err != nil || n != 0 {
		t.Fatalf("after merge: got (%d, %v), want (0, nil)", n, err)
	}

	// 非法引用与选项注入前缀必须拒绝
	for _, tc := range [][2]string{{"", "HEAD"}, {"-main", "HEAD"}, {"main", "--all"}, {"nonexistent", "HEAD"}} {
		if _, err := UnmergedCommits(ctx, dir, tc[0], tc[1]); err == nil {
			t.Fatalf("expected error for base=%q target=%q", tc[0], tc[1])
		}
	}
}

func TestParseDirtyEntries(t *testing.T) {
	if got := parseDirtyEntries(nil); len(got) != 0 {
		t.Fatalf("empty input = %+v, want nil/empty", got)
	}
	raw := []byte("?? i\x00" +
		" M 子模块/a b.txt\x00" +
		"R  new \"name\"\nline2.txt\x00old name.txt\x00" +
		" C copied.txt\x00src.txt\x00" +
		" T sub \"quote\" repo\x00")
	got := parseDirtyEntries(raw)
	want := []DirtyEntry{
		{Code: "??", Path: "i"},
		{Code: " M", Path: "子模块/a b.txt"},
		{Code: "R ", Path: "new \"name\"\nline2.txt", OrigPath: "old name.txt"},
		{Code: " C", Path: "copied.txt", OrigPath: "src.txt"},
		{Code: " T", Path: "sub \"quote\" repo"},
	}
	if len(got) != len(want) {
		t.Fatalf("len = %d, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("entry[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	if f := got[2].Format(); f != "R  old name.txt -> new \"name\"\nline2.txt" {
		t.Fatalf("Format() = %q", f)
	}
}
