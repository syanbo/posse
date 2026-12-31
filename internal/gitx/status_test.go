package gitx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// newRepo 建一个有一次提交的仓库：a.txt、src/b.go、old.txt。
func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "config", "user.email", "t@example.com")
	gitIn(t, dir, "config", "user.name", "t")
	write(t, filepath.Join(dir, "a.txt"), "one\ntwo\nthree\n")
	write(t, filepath.Join(dir, "src", "b.go"), "package src\n")
	write(t, filepath.Join(dir, "old.txt"), "rename me\n")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "base")
	return dir
}

func entry(st *Status, path string) (Entry, bool) {
	i := slices.IndexFunc(st.Entries, func(e Entry) bool { return e.Path == path })
	if i < 0 {
		return Entry{}, false
	}
	return st.Entries[i], true
}

func TestReadStatus(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	write(t, filepath.Join(dir, "a.txt"), "one\nTWO\nthree\nfour\n")            // 未暂存的修改
	write(t, filepath.Join(dir, "src", "b.go"), "package src\n\nfunc B() {}\n") // 暂存后再改
	gitIn(t, dir, "add", "src/b.go")
	write(t, filepath.Join(dir, "src", "b.go"), "package src\n\nfunc B() {}\nfunc C() {}\n")
	gitIn(t, dir, "mv", "old.txt", "new name.txt")            // 重命名，路径带空格
	write(t, filepath.Join(dir, "docs", "new.md"), "# new\n") // 未跟踪，在新目录里
	st, err := ReadStatus(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Head != "main" || st.Commit == "" || st.Operation != "" {
		t.Fatalf("branch %+v", st)
	}
	a, _ := entry(st, "a.txt")
	if a.Staged() || !a.Unstaged() || a.Y != 'M' {
		t.Errorf("a.txt %+v", a)
	}
	b, _ := entry(st, "src/b.go")
	if !b.Staged() || !b.Unstaged() {
		t.Errorf("src/b.go %+v", b)
	}
	r, _ := entry(st, "new name.txt")
	if r.X != 'R' || r.Orig != "old.txt" {
		t.Errorf("rename %+v", r)
	}
	u, ok := entry(st, "docs/new.md")
	if !ok || !u.Untracked || u.Staged() || u.Unstaged() {
		t.Errorf("untracked %+v %v", u, ok)
	}
	stats, err := NumStat(ctx, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if s := stats["a.txt"]; s.Added != 2 || s.Deleted != 1 {
		t.Errorf("numstat a.txt %+v", s)
	}
	staged, _ := NumStat(ctx, dir, true)
	if _, ok := staged["new name.txt"]; !ok {
		t.Errorf("staged numstat lacks rename: %v", staged)
	}
}

func TestShowAndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	write(t, filepath.Join(dir, "a.txt"), "changed\n")
	gitIn(t, dir, "add", "a.txt")
	write(t, filepath.Join(dir, "a.txt"), "changed again\n")
	if b, err := Show(ctx, dir, "HEAD", "a.txt"); err != nil || string(b) != "one\ntwo\nthree\n" {
		t.Fatalf("HEAD %q %v", b, err)
	}
	if b, err := Show(ctx, dir, "", "a.txt"); err != nil || string(b) != "changed\n" {
		t.Fatalf("index %q %v", b, err)
	}
	if _, err := Show(ctx, dir, "HEAD", "nope.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file: %v", err)
	}
	if err := Rollback(ctx, dir, "a.txt"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "one\ntwo\nthree\n" {
		t.Fatalf("after rollback %q", b)
	}
	st, _ := ReadStatus(ctx, dir)
	if len(st.Entries) != 0 {
		t.Fatalf("still changed: %+v", st.Entries)
	}
	// 新文件：移出暂存区并删除
	write(t, filepath.Join(dir, "n.txt"), "new\n")
	gitIn(t, dir, "add", "n.txt")
	if err := RemoveNew(ctx, dir, "n.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "n.txt")); !os.IsNotExist(err) {
		t.Fatal("new file not deleted")
	}
	if st, _ := ReadStatus(ctx, dir); len(st.Entries) != 0 {
		t.Fatalf("index still has it: %+v", st.Entries)
	}
}

func TestStageCommitAmend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	write(t, filepath.Join(dir, "a.txt"), "x\n")
	write(t, filepath.Join(dir, "c.txt"), "untracked\n")
	if err := Stage(ctx, dir, "c.txt"); err != nil {
		t.Fatal(err)
	}
	// 只提交已暂存的：a.txt 的修改留在工作区
	if err := Commit(ctx, dir, "feat: 加 c\n\n正文", false, false); err != nil {
		t.Fatal(err)
	}
	if LastMessage(ctx, dir) != "feat: 加 c\n\n正文" {
		t.Fatalf("message %q", LastMessage(ctx, dir))
	}
	st, _ := ReadStatus(ctx, dir)
	if a, ok := entry(st, "a.txt"); !ok || !a.Unstaged() {
		t.Fatalf("a.txt should still be changed: %+v", st.Entries)
	}
	// 全部提交并修改上一次提交
	if err := Commit(ctx, dir, "feat: 加 c 并改 a", true, true); err != nil {
		t.Fatal(err)
	}
	if n := gitIn(t, dir, "rev-list", "--count", "HEAD"); n != "2" {
		t.Fatalf("amend made a new commit: %s commits", n)
	}
	if st, _ := ReadStatus(ctx, dir); len(st.Entries) != 0 {
		t.Fatalf("not clean: %+v", st.Entries)
	}
	if err := Unstage(ctx, dir, "a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := Commit(ctx, dir, "nothing", false, false); err == nil {
		t.Fatal("empty commit should fail")
	}
}

func TestStashRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	write(t, filepath.Join(dir, "a.txt"), "x\n")
	write(t, filepath.Join(dir, "u.txt"), "untracked\n")
	if err := StashPush(ctx, dir, "试一下"); err != nil {
		t.Fatal(err)
	}
	if st, _ := ReadStatus(ctx, dir); len(st.Entries) != 0 {
		t.Fatalf("stash left changes: %+v", st.Entries)
	}
	list, err := Stashes(ctx, dir)
	if err != nil || len(list) != 1 || list[0].Ref != "stash@{0}" || list[0].When.IsZero() {
		t.Fatalf("stashes %+v %v", list, err)
	}
	if err := StashPop(ctx, dir, list[0].Ref); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "u.txt")); string(b) != "untracked\n" {
		t.Fatal("untracked file not restored")
	}
	if list, _ := Stashes(ctx, dir); len(list) != 0 {
		t.Fatal("stash not dropped after pop")
	}
}

func TestStashFiles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	write(t, filepath.Join(dir, "del.txt"), "gone\n")
	gitIn(t, dir, "add", "del.txt")
	gitIn(t, dir, "commit", "-q", "-m", "add del")

	// 1) 混合储藏：修改、删除、已暂存新增、子目录未跟踪
	write(t, filepath.Join(dir, "a.txt"), "v2\n")
	if err := os.Remove(filepath.Join(dir, "del.txt")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "staged.txt"), "s1\n")
	gitIn(t, dir, "add", "staged.txt")
	write(t, filepath.Join(dir, "sub", "u.txt"), "u1\n")
	if err := StashPush(ctx, dir, "mix"); err != nil {
		t.Fatal(err)
	}

	// 2) 仅未跟踪文件
	write(t, filepath.Join(dir, "only_u.txt"), "only\n")
	if err := StashPush(ctx, dir, "only-u"); err != nil {
		t.Fatal(err)
	}

	// 3) 仅已跟踪改动（不带 -u，只有 2 个父提交）
	write(t, filepath.Join(dir, "a.txt"), "v3\n")
	gitIn(t, dir, "stash", "push", "-q", "-m", "only-t")

	list, err := Stashes(ctx, dir)
	if err != nil || len(list) != 3 {
		t.Fatalf("stashes = %+v, err = %v", list, err)
	}

	// stash@{0}: only-t
	d0, err := StashFiles(ctx, dir, list[0].Hash)
	if err != nil {
		t.Fatal(err)
	}
	if d0.Base == "" || d0.UntrackedRev != "" || len(d0.Tracked) != 1 || d0.Tracked[0].Path != "a.txt" || d0.Tracked[0].Status != 'M' || len(d0.Untracked) != 0 {
		t.Fatalf("only-t detail = %+v", d0)
	}

	// stash@{1}: only-u
	d1, err := StashFiles(ctx, dir, list[1].Hash)
	if err != nil {
		t.Fatal(err)
	}
	if d1.Base == "" || d1.UntrackedRev == "" || len(d1.Tracked) != 0 || len(d1.Untracked) != 1 || d1.Untracked[0].Path != "only_u.txt" || d1.Untracked[0].Status != 'A' {
		t.Fatalf("only-u detail = %+v", d1)
	}
	if b, err := Show(ctx, dir, d1.UntrackedRev, "only_u.txt"); err != nil || string(b) != "only\n" {
		t.Fatalf("show untracked = %q %v", b, err)
	}

	// stash@{2}: mix
	d2, err := StashFiles(ctx, dir, list[2].Hash)
	if err != nil {
		t.Fatal(err)
	}
	if d2.Base == "" || d2.UntrackedRev == "" || len(d2.Tracked) != 3 || len(d2.Untracked) != 1 || d2.Untracked[0].Path != "sub/u.txt" {
		t.Fatalf("mix detail = %+v", d2)
	}
	gotTracked := map[string]byte{}
	for _, f := range d2.Tracked {
		gotTracked[f.Path] = f.Status
	}
	if gotTracked["a.txt"] != 'M' || gotTracked["del.txt"] != 'D' || gotTracked["staged.txt"] != 'A' {
		t.Fatalf("mix tracked = %+v", gotTracked)
	}
	if b, err := Show(ctx, dir, d2.Base, "a.txt"); err != nil || string(b) != "one\ntwo\nthree\n" {
		t.Fatalf("show base = %q %v", b, err)
	}
	if b, err := Show(ctx, dir, list[2].Hash, "a.txt"); err != nil || string(b) != "v2\n" {
		t.Fatalf("show stash = %q %v", b, err)
	}
}

func TestStashFilesEdgeCases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	write(t, filepath.Join(dir, "x"), "old file\n")
	write(t, filepath.Join(dir, "old.txt"), "rename body line 1\nrename body line 2\n")
	write(t, filepath.Join(dir, "same.txt"), "tracked v1\n")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "setup edge cases")

	// 文件变目录（D x + A x/y）、重命名（old.txt -> renamed.txt）、暂存删除后重建同名未跟踪文件（same.txt）
	gitIn(t, dir, "rm", "-q", "x")
	write(t, filepath.Join(dir, "x", "y"), "inside dir\n")
	gitIn(t, dir, "add", "x/y")
	gitIn(t, dir, "mv", "old.txt", "renamed.txt")
	gitIn(t, dir, "rm", "--cached", "-q", "same.txt")
	write(t, filepath.Join(dir, "same.txt"), "untracked v2\n")
	if err := StashPush(ctx, dir, "edge"); err != nil {
		t.Fatal(err)
	}
	list, err := Stashes(ctx, dir)
	if err != nil || len(list) != 1 {
		t.Fatalf("stashes = %+v, err = %v", list, err)
	}
	d, err := StashFiles(ctx, dir, list[0].Hash)
	if err != nil {
		t.Fatal(err)
	}
	tracked := map[string]FileChange{}
	for _, f := range d.Tracked {
		tracked[f.Path] = f
	}
	if tracked["x"].Status != 'D' || tracked["x/y"].Status != 'A' {
		t.Fatalf("file-to-dir tracked = %+v", tracked)
	}
	if tracked["renamed.txt"].Status != 'R' || tracked["renamed.txt"].Orig != "old.txt" {
		t.Fatalf("rename tracked = %+v", tracked)
	}
	if tracked["same.txt"].Status != 'M' && tracked["same.txt"].Status != 'D' {
		t.Fatalf("staged-delete tracked = %+v", tracked)
	}
	if len(d.Untracked) != 1 || d.Untracked[0].Path != "same.txt" || d.Untracked[0].Status != 'A' {
		t.Fatalf("recreated untracked = %+v", d.Untracked)
	}
}

func TestInProgressMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	gitIn(t, dir, "switch", "-q", "-c", "side")
	write(t, filepath.Join(dir, "a.txt"), "side\n")
	gitIn(t, dir, "commit", "-q", "-am", "side")
	gitIn(t, dir, "switch", "-q", "main")
	write(t, filepath.Join(dir, "a.txt"), "main\n")
	gitIn(t, dir, "commit", "-q", "-am", "main")
	runRaw(ctx, dir, nil, nil, "merge", "side")
	st, err := ReadStatus(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := entry(st, "a.txt")
	if st.Operation != "merge" || !a.Conflict {
		t.Fatalf("op %q a %+v", st.Operation, a)
	}
}

// 勾选提交：只提交选中的文件（含新文件和删除），暂存区里没选的留着；只改提交信息也行。
func TestCommitPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	write(t, filepath.Join(dir, "a.txt"), "changed\n")
	gitIn(t, dir, "add", "a.txt") // 暂存了但这次不勾
	write(t, filepath.Join(dir, "src", "b.go"), "package src // changed\n")
	os.Remove(filepath.Join(dir, "old.txt"))
	write(t, filepath.Join(dir, "new.txt"), "new\n")
	if err := CommitPaths(ctx, dir, "pick", []string{"src/b.go", "old.txt", "new.txt"}, []string{"new.txt"}, false); err != nil {
		t.Fatal(err)
	}
	files := gitIn(t, dir, "show", "--name-status", "--format=", "HEAD")
	for _, want := range []string{"M\tsrc/b.go", "D\told.txt", "A\tnew.txt"} {
		if !strings.Contains(files, want) {
			t.Fatalf("commit lacks %q:\n%s", want, files)
		}
	}
	if strings.Contains(files, "a.txt") {
		t.Fatalf("unpicked a.txt committed:\n%s", files)
	}
	if st := gitIn(t, dir, "status", "--porcelain"); !strings.Contains(st, "M  a.txt") {
		t.Fatalf("a.txt should stay staged: %q", st)
	}
	// 只改提交信息
	if err := CommitPaths(ctx, dir, "pick 2", nil, nil, true); err != nil {
		t.Fatal(err)
	}
	if msg := gitIn(t, dir, "log", "-1", "--format=%s"); msg != "pick 2" {
		t.Fatalf("amend message %q", msg)
	}
	if st := gitIn(t, dir, "status", "--porcelain"); !strings.Contains(st, "M  a.txt") {
		t.Fatalf("amend should leave a.txt staged: %q", st)
	}
	// 相对 HEAD 的行数：a.txt 改了一行
	if s, _ := NumStatHEAD(ctx, dir); s["a.txt"].Added != 1 || s["a.txt"].Deleted != 3 {
		t.Fatalf("numstat HEAD %+v", s["a.txt"])
	}
}

// 路径里的 [ ] * 按字面处理：回滚、提交 app/[id]/page.tsx 不能连带 app/i/page.tsx。
func TestLiteralPathspecs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	for _, p := range []string{"app/[id]/page.tsx", "app/i/page.tsx", "app/d/page.tsx", "x*.txt", "xy.txt"} {
		write(t, filepath.Join(dir, p), "base\n")
	}
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "routes")
	for _, p := range []string{"app/[id]/page.tsx", "app/i/page.tsx", "app/d/page.tsx", "x*.txt", "xy.txt"} {
		write(t, filepath.Join(dir, p), "changed\n")
	}
	if err := Rollback(ctx, dir, "app/[id]/page.tsx"); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]string{"app/[id]/page.tsx": "base\n", "app/i/page.tsx": "changed\n", "app/d/page.tsx": "changed\n"} {
		if b, _ := os.ReadFile(filepath.Join(dir, p)); string(b) != want {
			t.Errorf("%s = %q, want %q", p, b, want)
		}
	}
	if err := CommitPaths(ctx, dir, "only star", []string{"x*.txt"}, nil, false); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, dir, "show", "--name-only", "--format=", "HEAD"); got != "x*.txt" {
		t.Errorf("committed %q", got)
	}
}

// 轮询读状态不重写 index，不和终端里的 git 命令抢 index.lock。
func TestReadStatusNoIndexWrite(t *testing.T) {
	t.Parallel()
	dir := newRepo(t)
	index := filepath.Join(dir, ".git", "index")
	// 让 index 里的 stat 信息过时，git status 默认会顺手刷新写回
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(dir, "a.txt"), old, old)
	before, _ := os.Stat(index)
	time.Sleep(10 * time.Millisecond)
	if _, err := ReadStatus(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(index)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("ReadStatus rewrote .git/index")
	}
}

// 只提交一处改动：提交里只有这一处，工作区不动，剩下的改动仍是未暂存的；暂存区有这个文件的改动时拒绝。
func TestCommitChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	write(t, filepath.Join(dir, "a.txt"), "ONE\ntwo\nTHREE\n")
	write(t, filepath.Join(dir, "src", "b.go"), "package src // staged\n")
	gitIn(t, dir, "add", "src/b.go")
	if err := CommitChange(ctx, dir, "a.txt", []byte("ONE\ntwo\nthree\n"), "只改第一行"); err != nil {
		t.Fatal(err)
	}
	if got := gitIn(t, dir, "show", "HEAD:a.txt"); got != "ONE\ntwo\nthree" {
		t.Fatalf("committed %q", got)
	}
	if got := gitIn(t, dir, "show", "--name-only", "--format=%s", "HEAD"); got != "只改第一行\n\na.txt" {
		t.Fatalf("commit %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.txt")); string(b) != "ONE\ntwo\nTHREE\n" {
		t.Fatalf("worktree changed: %q", b)
	}
	st, _ := ReadStatus(ctx, dir)
	if a, _ := entry(st, "a.txt"); a.Staged() || !a.Unstaged() {
		t.Errorf("a.txt %+v", a)
	}
	if b, _ := entry(st, "src/b.go"); !b.Staged() {
		t.Errorf("other staged file lost: %+v", b)
	}
	if err := CommitChange(ctx, dir, "src/b.go", []byte("x\n"), "x"); !errors.Is(err, ErrStagedChange) {
		t.Fatalf("staged file: %v", err)
	}
}

func TestWithoutHints(t *testing.T) {
	t.Parallel()
	msg := "error: failed to push some refs to 'x'\nhint: Updates were rejected because the tip of your current branch is behind\nhint: its remote counterpart.\n"
	if got := withoutHints(msg); got != "error: failed to push some refs to 'x'" {
		t.Fatalf("%q", got)
	}
}

// 子模块（sub 字段 S 开头）和嵌套仓库（带斜杠的未跟踪路径）都认成目录。
func TestParseStatusDirs(t *testing.T) {
	t.Parallel()
	out := "1 .M S.M. 160000 160000 160000 b7f7 b7f7 sm\x00? nested/\x001 .M N... 100644 100644 100644 aa aa a.txt\x00"
	st := parseStatus([]byte(out))
	if len(st.Entries) != 3 {
		t.Fatalf("entries = %+v", st.Entries)
	}
	for i, want := range []bool{true, true, false} {
		if e := st.Entries[i]; e.IsDir() != want {
			t.Errorf("%s IsDir = %v, want %v", e.Path, e.IsDir(), want)
		}
	}
	if !st.Entries[0].Submodule {
		t.Error("sm 应该是子模块")
	}
}

func TestStatusIndexID(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runTestGit := func(args ...string) string {
		t.Helper()
		out, err := runRaw(context.Background(), dir, nil, nil, args...)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	runTestGit("init", "-q")
	st, err := ReadStatus(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Commit != "" || st.IndexID != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("unborn status %+v", st)
	}
	if err := os.WriteFile(filepath.Join(dir, "[x]*"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	runTestGit("add", "--", ":(literal)[x]*")
	st, err = ReadStatus(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	checked, err := ReadStatusChecked(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	raw := runTestGit("ls-files", "-s", "-z")
	sum := sha256.Sum256([]byte(raw))
	if st.IndexID != hex.EncodeToString(sum[:]) || st.IndexID != checked.IndexID {
		t.Fatal("index digest is not raw ls-files output")
	}
}

func TestReadStatusLight(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := newRepo(t)
	write(t, filepath.Join(dir, "a.txt"), "one\nTWO\nthree\n")
	write(t, filepath.Join(dir, "new.txt"), "untracked\n")

	st, err := ReadStatusLight(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Head != "main" || st.Commit == "" || st.Operation != "" {
		t.Fatalf("light status header = %+v", st)
	}
	if st.IndexID != "" {
		t.Fatalf("ReadStatusLight should skip IndexID, got %q", st.IndexID)
	}
	if len(st.Entries) != 2 {
		t.Fatalf("light status entries = %+v", st.Entries)
	}

	// worktree 的 .git 是 gitdir 指针文件，inProgressFast 应直接命中其中的操作标记
	wt := filepath.Join(t.TempDir(), "wt")
	gitIn(t, dir, "worktree", "add", "-q", "-b", "feat", wt)
	gdir := fastGitDir(ctx, wt)
	if gdir == "" {
		t.Fatal("fastGitDir returned empty for worktree")
	}
	write(t, filepath.Join(gdir, "MERGE_HEAD"), st.Commit+"\n")
	wst, err := ReadStatusLight(ctx, wt)
	if err != nil {
		t.Fatal(err)
	}
	if wst.Operation != "merge" {
		t.Fatalf("worktree light status operation = %q, want merge", wst.Operation)
	}

	// gitdir 指针带真实尾部空格、以及软链后接 ".." 路径时，也必须与 Git 一致识别操作标记。
	spaceParent := t.TempDir()
	spaceGitDir := filepath.Join(spaceParent, "real-git-dir ")
	spaceWork := filepath.Join(spaceParent, "work-space")
	if err := os.MkdirAll(spaceWork, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, spaceWork, "init", "-q", "-b", "main", "--separate-git-dir", spaceGitDir)
	gitIn(t, spaceWork, "config", "user.email", "t@example.com")
	gitIn(t, spaceWork, "config", "user.name", "t")
	write(t, filepath.Join(spaceWork, "f.txt"), "hi\n")
	gitIn(t, spaceWork, "add", ".")
	gitIn(t, spaceWork, "commit", "-q", "-m", "init")
	head := strings.TrimSpace(gitIn(t, spaceWork, "rev-parse", "HEAD"))
	write(t, filepath.Join(spaceGitDir, "MERGE_HEAD"), head+"\n")
	if sst, err := ReadStatusLight(ctx, spaceWork); err != nil || sst.Operation != "merge" {
		t.Fatalf("trailing-space gitdir light status = (%+v, %v), want operation=merge", sst, err)
	}

	// 软链 + ".." 路径指针
	symBase := t.TempDir()
	realNested := filepath.Join(symBase, "real", "nested")
	if err := os.MkdirAll(realNested, 0o755); err != nil {
		t.Fatal(err)
	}
	symGitDir := filepath.Join(symBase, "real", "target.git")
	symWork := filepath.Join(symBase, "work")
	if err := os.MkdirAll(symWork, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, symWork, "init", "-q", "-b", "main", "--separate-git-dir", symGitDir)
	gitIn(t, symWork, "config", "user.email", "t@example.com")
	gitIn(t, symWork, "config", "user.name", "t")
	write(t, filepath.Join(symWork, "f.txt"), "hi\n")
	gitIn(t, symWork, "add", ".")
	gitIn(t, symWork, "commit", "-q", "-m", "init")
	linkDir := filepath.Join(symWork, "link")
	if err := os.Symlink(realNested, linkDir); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(symWork, ".git"), "gitdir: link/../target.git\n")
	symHead := strings.TrimSpace(gitIn(t, symWork, "rev-parse", "HEAD"))
	write(t, filepath.Join(symGitDir, "MERGE_HEAD"), symHead+"\n")
	if lst, err := ReadStatusLight(ctx, symWork); err != nil || lst.Operation != "merge" {
		t.Fatalf("symlink+dotdot gitdir light status = (%+v, %v), want operation=merge", lst, err)
	}
}

// 测试里按暂存区、工作区两边看一项的状态：界面直接看 X、Y。
func (e Entry) Staged() bool { return !e.Untracked && !e.Conflict && e.X != '.' }

func (e Entry) Unstaged() bool { return !e.Untracked && !e.Conflict && e.Y != '.' }
