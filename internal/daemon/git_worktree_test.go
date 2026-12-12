package daemon

import (
	"path/filepath"
	"testing"

	"posse/internal/rpc"
)

func TestDesktopGitWorktreeCompare(t *testing.T) {
	_, c := gitReadClient(t)
	root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
	gitWriteFile(t, root, "a.txt", "modified\n")
	p := rpc.GitWorktreeCompareParams{Path: root, Expected: gitFileTestParams(t, c, root).Expected, Revision: "HEAD"}
	out, err := gitReadRPC[rpc.GitWorktreeCompareResult](t, c, "git.worktreeCompare", p)
	if err != nil || len(out.Files) != 1 || out.Files[0].Kind != "file" || out.Identity != p.Expected {
		t.Fatalf("result %+v %v", out, err)
	}
	p.Revision, p.Baseline = out.Commit, out.Baseline
	_, err = gitReadRPC[rpc.GitWorktreeCompareResult](t, c, "git.worktreeCompare", p)
	gitMust(t, err)
	gitWriteFile(t, root, "a.txt", "changed\n")
	_, err = gitReadRPC[rpc.GitWorktreeCompareResult](t, c, "git.worktreeCompare", p)
	desktopErrorCode(t, err, rpc.CodeConflict)
}

func TestDesktopGitWorktreeChanged(t *testing.T) {
	for kind, script := range map[string]string{
		"same-stamp": `/bin/cp -p "$COMPARE_ROOT/a.txt" "$COMPARE_ROOT/stamp"; /usr/bin/printf 'edit\n' > "$COMPARE_ROOT/a.txt"; /usr/bin/touch -r "$COMPARE_ROOT/stamp" "$COMPARE_ROOT/a.txt"`,
		"index":      `/usr/bin/git -C "$COMPARE_ROOT" update-index --force-remove a.txt`,
		"revision":   `/usr/bin/git -C "$COMPARE_ROOT" -c user.name=Test -c user.email=test@example.invalid commit --allow-empty -qm changed`,
		"identity":   `/bin/mv "$COMPARE_ROOT/.git" "$COMPARE_ROOT/.git-old"; /bin/cp -R "$COMPARE_ROOT/.git-old" "$COMPARE_ROOT/.git"`,
	} {
		t.Run(kind, func(t *testing.T) {
			_, c := gitReadClient(t)
			root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
			t.Setenv("COMPARE_ROOT", root)
			runGitWrapperConflict(t, c, "git.worktreeCompare", rpc.GitWorktreeCompareParams{Path: root, Expected: gitFileTestParams(t, c, root).Expected, Revision: "HEAD"}, "diff --no-ext-diff", script)
		})
	}
}
