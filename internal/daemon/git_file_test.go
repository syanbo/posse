package daemon

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/files"
	"posse/internal/gitx"
	"posse/internal/rpc"
)

func gitBlobTestRead(t *testing.T, c *gitReadTestClient, p rpc.GitFileParams, v gitx.FileVersion) []byte {
	t.Helper()
	var data []byte
	for {
		r, err := gitReadRPC[rpc.GitBlobRangeResult](t, c, "git.blobRange", rpc.GitBlobRangeParams{Path: p.Path, Expected: p.Expected, OID: v.OID, Offset: int64(len(data)), Limit: files.RangeLimit})
		gitMust(t, err)
		if r.Identity != p.Expected || r.OID != v.OID || r.Offset != int64(len(data)) || r.Size != v.Size || len(r.Data) > files.RangeLimit {
			t.Fatalf("range: %+v", r)
		}
		data = append(data, r.Data...)
		if r.EOF {
			break
		}
		if len(r.Data) == 0 {
			t.Fatal("no progress")
		}
	}
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	if hex.EncodeToString(h.Sum(nil)) != v.OID {
		t.Fatal("cross-range hash mismatch")
	}
	return data
}

func TestDesktopGitFileVersionsAndErrors(t *testing.T) {
	_, c := gitReadClient(t)
	root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
	content := map[string][]byte{
		"empty": {}, "binary": {'x', 0, 255}, "-option": []byte("option"),
		":(glob)*": []byte("literal"), "space tab\tline\n": []byte("special"),
		"dir/file": []byte("nested"), "large": bytes.Repeat([]byte("abcdefgh"), (files.RangeLimit*2+32)/8),
	}
	for name, b := range content {
		gitWriteFile(t, root, name, string(b))
	}
	readGit(t, root, "add", "--all")
	readGit(t, root, "commit", "-qm", "files")
	p := gitFileTestParams(t, c, root)
	for _, source := range []gitx.FileSource{gitx.FileCommit, gitx.FileIndex} {
		p.Source, p.Revision = source, ""
		if source == gitx.FileCommit {
			p.Revision = "HEAD"
		}
		for name, want := range content {
			p.File = name
			r, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", p)
			if err != nil || r.File.Missing || r.File.Size != int64(len(want)) || r.File.Binary != files.IsBinary(want) {
				t.Fatalf("%s %q: %+v %v", source, name, r, err)
			}
			if got := gitBlobTestRead(t, c, p, r.File); !bytes.Equal(got, want) {
				t.Fatalf("%s %q bytes differ", source, name)
			}
		}
		p.File = "absent"
		if r, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", p); err != nil || !r.File.Missing || r.File.Unborn {
			t.Fatalf("missing %+v %v", r, err)
		}
		p.File = "dir"
		_, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", p)
		desktopErrorCode(t, err, rpc.CodeBadRequest)
	}
	// 解析完成后改动 HEAD 和 index，原 OID 的分段仍必须是原版本。
	p.File, p.Source, p.Revision = "a.txt", gitx.FileCommit, "HEAD"
	before, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", p)
	gitMust(t, err)
	gitCommitFile(t, root, "a.txt", "changed\n")
	if got := gitBlobTestRead(t, c, p, before.File); string(got) != "base\n" {
		t.Fatalf("mixed revision: %q", got)
	}
	p.Source, p.Revision = gitx.FileIndex, ""
	staged, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", p)
	gitMust(t, err)
	gitWriteFile(t, root, "a.txt", "again\n")
	readGit(t, root, "add", "a.txt")
	if got := gitBlobTestRead(t, c, p, staged.File); string(got) != "changed\n" {
		t.Fatalf("mixed index: %q", got)
	}

	unborn := readGitRepo(t, filepath.Join(t.TempDir(), "unborn"), false)
	up := gitFileTestParams(t, c, unborn)
	if r, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", up); err != nil || !r.File.Missing || !r.File.Unborn {
		t.Fatalf("unborn %+v %v", r, err)
	}
	up.Source, up.Revision = gitx.FileIndex, ""
	if r, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", up); err != nil || r.File.Missing {
		t.Fatalf("unborn index %+v %v", r, err)
	}
	readGit(t, unborn, "commit", "-qm", "base")
	up.Source, up.Revision = gitx.FileCommit, "HEAD"
	for _, rev := range []string{"--help", "HEAD:a.txt", "HEAD^{tree}", "HEAD@{0}", "HEAD..main", "HEAD\n", ""} {
		q := up
		q.Revision = rev
		_, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", q)
		desktopErrorCode(t, err, rpc.CodeBadRequest)
	}
	for _, name := range []string{"../a", "/a", "a/../b", "a\x00", ".", ""} {
		q := up
		q.File = name
		_, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", q)
		desktopErrorCode(t, err, rpc.CodeBadRequest)
	}
	up.Revision = "unknown-revision"
	if r, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", up); err == nil {
		t.Fatalf("invalid revision hidden: %+v", r)
	}
	readGit(t, unborn, "update-index", "--add", "--cacheinfo", "160000,"+readGit(t, unborn, "rev-parse", "HEAD")+",sub")
	up.Source, up.Revision, up.File = gitx.FileIndex, "", "sub"
	_, err = gitReadRPC[rpc.GitFileResult](t, c, "git.file", up)
	desktopErrorCode(t, err, rpc.CodeBadRequest)
	readGit(t, unborn, "commit", "-qm", "submodule")
	up.Source, up.Revision = gitx.FileCommit, "HEAD"
	_, err = gitReadRPC[rpc.GitFileResult](t, c, "git.file", up)
	desktopErrorCode(t, err, rpc.CodeBadRequest)
}

func TestDesktopGitFileFiltersFailuresSizeAndCancel(t *testing.T) {
	d, c := gitReadClient(t)
	root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
	p := gitFileTestParams(t, c, root)
	marker := filepath.Join(t.TempDir(), "executed")
	for _, key := range []string{"filter.danger.clean", "filter.danger.smudge", "diff.danger.textconv"} {
		readGit(t, root, "config", key, "touch '"+marker+"'; cat")
	}
	gitWriteFile(t, root, ".gitattributes", "* filter=danger diff=danger\n")
	for _, source := range []gitx.FileSource{gitx.FileCommit, gitx.FileIndex} {
		p.Source, p.Revision = source, ""
		if source == gitx.FileCommit {
			p.Revision = "HEAD"
		}
		r, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", p)
		gitMust(t, err)
		gitBlobTestRead(t, c, p, r.File)
	}
	assertFilterNotRun(t, marker)
	for _, size := range []int64{files.MaxSize, files.MaxSize + 1} {
		name := filepath.Join(root, "boundary")
		f, err := os.Create(name)
		gitMust(t, err)
		gitMust(t, f.Truncate(size))
		f.Close()
		oid := readGit(t, root, "hash-object", "-w", "--no-filters", name)
		r, err := gitReadRPC[rpc.GitBlobRangeResult](t, c, "git.blobRange", rpc.GitBlobRangeParams{Path: root, Expected: p.Expected, OID: oid, Offset: size - 8, Limit: 16})
		if size == files.MaxSize {
			if err != nil || !r.EOF || len(r.Data) != 8 {
				t.Fatalf("boundary: %+v %v", r, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "maximum size") {
			t.Fatalf("oversize accepted: %v", err)
		}
	}
	r, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", p)
	gitMust(t, err)
	t.Run("git-error", func(t *testing.T) {
		gitReadWrapper(t, `case " $* " in *" ls-files "*) printf 'permission denied in query\n' >&2; exit 128;; esac`)
		if _, err := gitReadRPC[rpc.GitFileResult](t, c, "git.file", p); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("error hidden: %v", err)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		assertGitReadCancel(t, c, "cat-file blob", `test "$GIT_NO_LAZY_FETCH" = 1 || exit 99; `, rpc.GitBlobRangeParams{Path: root, Expected: p.Expected, OID: r.File.OID, Limit: 1}, d.gitBlobRange)
	})
	t.Run("replace", func(t *testing.T) {
		assertGitReadReplacement(t, c, root, "git.file", p, "cat-file blob")
	})
}
