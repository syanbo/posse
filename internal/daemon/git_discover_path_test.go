package daemon

import (
	"os"
	"path/filepath"
	"testing"

	"posse/internal/rpc"
)

func TestDesktopGitDiscoverRealPath(t *testing.T) {
	_, c := gitReadClient(t)
	base := t.TempDir()
	root := readGitRepo(t, filepath.Join(base, "repo"), true)
	sub, link, plain := filepath.Join(root, "sub"), filepath.Join(base, "linked-sub"), filepath.Join(base, "plain")
	gitMust(t, os.Mkdir(sub, 0700))
	gitMust(t, os.Symlink(sub, link))
	gitMust(t, os.Mkdir(plain, 0700))
	for _, tc := range []struct {
		name, path, real string
		repos            int
	}{
		{"subdirectory-link", link, sub, 1},
		{"parent-after-link", link + "/..", root, 1},
		{"nonrepository", plain, plain, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := c.GitDiscover(t.Context(), rpc.GitDiscoverParams{Path: tc.path, SingleRepo: true})
			gitMust(t, err)
			real, err := filepath.EvalSymlinks(tc.real)
			gitMust(t, err)
			if out.RealPath != real || len(out.Repos) != tc.repos {
				t.Fatalf("discovery: %+v, want path %q and %d repos", out, real, tc.repos)
			}
			if tc.name == "subdirectory-link" && out.RealPath == out.Repos[0].Real {
				t.Fatal("workspace subdirectory replaced by repository root")
			}
		})
	}
}
