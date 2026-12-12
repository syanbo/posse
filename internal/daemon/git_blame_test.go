package daemon

import (
	"path/filepath"
	"testing"

	"posse/internal/rpc"
)

func TestDesktopGitBlame(t *testing.T) {
	_, c := gitReadClient(t)
	root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
	p := rpc.GitBlameParams{Path: root, Expected: gitFileTestParams(t, c, root).Expected, File: "a.txt"}
	out, err := gitReadRPC[rpc.GitBlameResult](t, c, "git.blame", p)
	if err != nil || len(out.Lines) == 0 || out.Identity != p.Expected || out.File != p.File {
		t.Fatalf("result %+v %v", out, err)
	}
	gitWriteFile(t, root, "a.txt", "a\x00")
	_, err = gitReadRPC[rpc.GitBlameResult](t, c, "git.blame", p)
	desktopErrorCode(t, err, rpc.CodeBadRequest)
}

func TestDesktopGitBlameInputsChanged(t *testing.T) {
	for kind, script := range map[string]string{
		"file":     `/bin/cp -p "$BLAME_ROOT/a.txt" "$BLAME_ROOT/stamp"; /usr/bin/printf 'edit\n' > "$BLAME_ROOT/a.txt"; /usr/bin/touch -r "$BLAME_ROOT/stamp" "$BLAME_ROOT/a.txt"`,
		"head":     `/usr/bin/git -C "$BLAME_ROOT" -c user.name=Test -c user.email=test@example.invalid commit --allow-empty -qm changed`,
		"index":    `/usr/bin/git -C "$BLAME_ROOT" update-index --force-remove a.txt`,
		"attrs":    `/usr/bin/printf '* -text\n' > "$BLAME_ROOT/.gitattributes"`,
		"identity": `/bin/mv "$BLAME_ROOT/.git" "$BLAME_ROOT/.git-old"; /bin/cp -R "$BLAME_ROOT/.git-old" "$BLAME_ROOT/.git"`,
	} {
		t.Run(kind, func(t *testing.T) {
			_, c := gitReadClient(t)
			root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
			t.Setenv("BLAME_ROOT", root)
			runGitWrapperConflict(t, c, "git.blame", rpc.GitBlameParams{Path: root, Expected: gitFileTestParams(t, c, root).Expected, File: "a.txt"}, "blame", script)
		})
	}
}
