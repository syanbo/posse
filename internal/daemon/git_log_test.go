package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/gitx"
	"posse/internal/rpc"
)

func logTestParams(t *testing.T, c *gitReadTestClient, root string) rpc.GitLogParams {
	return rpc.GitLogParams{Path: root, Expected: gitFileTestParams(t, c, root).Expected, Limit: 300}
}

func TestDesktopGitLogAndCommitFiles(t *testing.T) {
	_, c := gitReadClient(t)
	root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
	first := readGit(t, root, "rev-parse", "HEAD")
	readGit(t, root, "switch", "-qc", "topic+quote'\"$;]雪")
	gitWriteFile(t, root, "side", "side\n")
	readGit(t, root, "add", "side")
	readGit(t, root, "commit", "-qm", "Topic needle", "--author=Alice Example <alice@example.invalid>")
	topic := readGit(t, root, "rev-parse", "HEAD")
	readGit(t, root, "switch", "-q", "main")
	readGit(t, root, "mv", "a.txt", "renamed tab\tline\n")
	readGit(t, root, "commit", "-qm", "rename")
	renamed := readGit(t, root, "rev-parse", "HEAD")
	gitCommitFile(t, root, "main", "deadbee message only")
	readGit(t, root, "merge", "--no-ff", "-qm", "merge topic", "topic+quote'\"$;]雪")
	merged := readGit(t, root, "rev-parse", "HEAD")
	p := logTestParams(t, c, root)
	if all, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", p); err != nil || len(all.Commits) != 5 || all.HasMore || all.NextSkip != 5 {
		t.Fatalf("all %+v %v", all, err)
	}
	p.Limit = 2
	seen := map[string]bool{}
	for {
		page, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", p)
		gitMust(t, err)
		for _, commit := range page.Commits {
			if seen[commit.Hash] {
				t.Fatal("duplicate page")
			}
			seen[commit.Hash] = true
		}
		if page.NextSkip != p.Skip+len(page.Commits) {
			t.Fatal("bad next skip")
		}
		if !page.HasMore {
			break
		}
		p.Skip, p.Baseline = page.NextSkip, page.Baseline
	}
	if len(seen) != 5 {
		t.Fatalf("omitted commits: %v", seen)
	}
	for _, tc := range []struct {
		filter gitx.LogFilter
		hash   string
		count  int
	}{
		{gitx.LogFilter{Branches: []string{"topic+quote'\"$;]雪"}}, topic, 2},
		{gitx.LogFilter{Branches: []string{"HEAD"}}, merged, 5},
		{gitx.LogFilter{Author: "alice"}, topic, 1},
		{gitx.LogFilter{Text: "NEEDLE"}, topic, 1},
		{gitx.LogFilter{Text: topic[:9]}, topic, 1},
		{gitx.LogFilter{Text: "deadbee"}, "", 1},
		{gitx.LogFilter{Path: "renamed tab\tline\n"}, renamed, 1},
	} {
		q := logTestParams(t, c, root)
		q.Filter = tc.filter
		page, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", q)
		if err != nil || len(page.Commits) != tc.count || tc.hash != "" && page.Commits[0].Hash != tc.hash {
			t.Fatalf("filter %+v => %+v %v", tc.filter, page, err)
		}
		if tc.filter.Text == topic[:9] {
			q.Skip, q.Baseline = 1, page.Baseline
			if next, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", q); err != nil || len(next.Commits) != 0 || next.HasMore || next.NextSkip != 1 {
				t.Fatalf("hash pagination %+v %v", next, err)
			}
		}
	}
	for _, tc := range []struct {
		hash       string
		status     byte
		path, orig string
		parents    int
	}{
		{first, 'A', "a.txt", "", 0}, {renamed, 'R', "renamed tab\tline\n", "a.txt", 1}, {merged, 'A', "side", "", 2},
	} {
		detail, err := gitReadRPC[rpc.GitCommitFilesResult](t, c, "git.commitFiles", rpc.GitCommitFilesParams{Path: root, Expected: p.Expected, Hash: tc.hash})
		if err != nil || detail.Commit.Hash != tc.hash || len(detail.Commit.Parents) != tc.parents || len(detail.Files) != 1 || detail.Files[0].Status != tc.status || detail.Files[0].Path != tc.path || detail.Files[0].Orig != tc.orig {
			t.Fatalf("details %+v %v", detail, err)
		}
	}
	// 相同查询引用变化后不继续旧页，即使选择分支的提交仍可读。
	q := logTestParams(t, c, root)
	q.Limit = 1
	page, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", q)
	gitMust(t, err)
	readGit(t, root, "tag", "new-tag")
	q.Skip, q.Baseline = page.NextSkip, page.Baseline
	_, err = gitReadRPC[rpc.GitLogResult](t, c, "git.log", q)
	desktopErrorCode(t, err, rpc.CodeConflict)

	unborn := readGitRepo(t, filepath.Join(t.TempDir(), "unborn"), false)
	up := logTestParams(t, c, unborn)
	for _, refs := range [][]string{nil, {"HEAD"}} {
		up.Filter.Branches = refs
		if r, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", up); err != nil || r.Commits == nil || len(r.Commits) != 0 || r.HasMore {
			t.Fatalf("unborn %+v %v", r, err)
		}
	}
	for _, change := range []func(*rpc.GitLogParams){
		func(p *rpc.GitLogParams) { p.Limit = 1001 }, func(p *rpc.GitLogParams) { p.Skip = 1 }, func(p *rpc.GitLogParams) { p.Skip = -1 },
		func(p *rpc.GitLogParams) { p.Filter.Branches = []string{"--all"} }, func(p *rpc.GitLogParams) { p.Filter.Branches = []string{"HEAD:a"} },
		func(p *rpc.GitLogParams) { p.Filter.Path = "../a" }, func(p *rpc.GitLogParams) { p.Filter.Text = "x\x00" },
	} {
		bad := up
		change(&bad)
		_, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", bad)
		desktopErrorCode(t, err, rpc.CodeBadRequest)
	}
	readGit(t, unborn, "commit", "-qm", "base")
	up.Filter.Branches = []string{"missing-branch"}
	if _, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", up); err == nil {
		t.Fatal("missing ref hidden")
	}
}

func TestDesktopGitLogReadFailuresAndBoundaries(t *testing.T) {
	d, c := gitReadClient(t)
	root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
	p := logTestParams(t, c, root)
	for _, tc := range []struct{ name, script, contains string }{
		{"permission", `case " $* " in *" log "*) printf 'permission denied in history\n' >&2; exit 128;; esac`, "permission denied"},
		{"warning", `case " $* " in *" for-each-ref "*) printf 'warning: ignoring broken ref\n' >&2; exit 0;; esac`, "broken ref"},
		{"malformed", `case " $* " in *" log "*) printf 'malformed'; exit 0;; esac`, gitx.ErrLogOutput.Error()},
		{"budget", `case " $* " in *" log "*) /bin/dd if=/dev/zero bs=1048576 count=5 2>/dev/null; exit 0;; esac`, gitx.ErrReadLimit.Error()},
		{"hash-error", `case " $* " in *" --disambiguate="*) printf 'object database is corrupt\n' >&2; exit 128;; esac`, "corrupt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitReadWrapper(t, tc.script)
			q := p
			if tc.name == "hash-error" {
				q.Filter.Text = "deadbee"
			}
			if _, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", q); err == nil || !strings.Contains(err.Error(), tc.contains) {
				t.Fatalf("failure hidden %v", err)
			}
		})
	}
	t.Run("references-change-during-read", func(t *testing.T) {
		t.Setenv("READ_ROOT", root)
		runGitWrapperConflict(t, c, "git.log", p, "log", `/usr/bin/git -C "$READ_ROOT" update-ref refs/heads/moved HEAD`)
	})
	t.Run("cancel", func(t *testing.T) {
		assertGitReadCancel(t, c, "log", "", p, d.gitLog)
	})
	hash := readGit(t, root, "rev-parse", "HEAD")
	t.Run("filters", func(t *testing.T) {
		marker := filepath.Join(t.TempDir(), "filter")
		for _, key := range []string{"filter.danger.clean", "filter.danger.smudge", "diff.danger.textconv", "diff.external", "core.fsmonitor"} {
			readGit(t, root, "config", key, "touch '"+marker+"'")
		}
		gitWriteFile(t, root, ".gitattributes", "* filter=danger diff=danger\n")
		gitReadWrapper(t, `test "$GIT_NO_LAZY_FETCH" = 1 || exit 91`)
		_, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", p)
		gitMust(t, err)
		_, err = gitReadRPC[rpc.GitCommitFilesResult](t, c, "git.commitFiles", rpc.GitCommitFilesParams{Path: root, Expected: p.Expected, Hash: hash})
		gitMust(t, err)
		assertFilterNotRun(t, marker)
	})
	t.Run("replacement", func(t *testing.T) {
		assertGitReadReplacement(t, c, root, "git.commitFiles", rpc.GitCommitFilesParams{Path: root, Expected: p.Expected, Hash: hash}, "diff-tree")
	})
	t.Run("shallow-encoding-and-orig-head", func(t *testing.T) {
		source := readGitRepo(t, filepath.Join(t.TempDir(), "source"), true)
		gitWriteFile(t, source, "next", "next\n")
		message := filepath.Join(t.TempDir(), "message")
		gitMust(t, os.WriteFile(message, []byte("caf\xe9\x1e\x1f end\n"), 0600))
		readGit(t, source, "config", "i18n.commitEncoding", "ISO-8859-1")
		readGit(t, source, "add", "next")
		readGit(t, source, "commit", "-q", "-F", message)
		clone := filepath.Join(t.TempDir(), "clone")
		readGit(t, source, "clone", "--depth=1", "file://"+source, clone)
		cp := logTestParams(t, c, clone)
		page, err := gitReadRPC[rpc.GitLogResult](t, c, "git.log", cp)
		if err != nil || len(page.Commits) != 1 || page.Commits[0].Subject != "café\x1e\x1f end" {
			t.Fatalf("RPC encoded log %+v %v", page, err)
		}
		q := rpc.GitCommitFilesParams{Path: clone, Expected: cp.Expected, Hash: page.Commits[0].Hash}
		if detail, err := gitReadRPC[rpc.GitCommitFilesResult](t, c, "git.commitFiles", q); err != nil || !detail.Shallow || detail.DiffBase != "" || len(detail.Commit.Parents) != 1 || len(detail.Files) != 2 || detail.Commit.Subject != "café\x1e\x1f end" {
			t.Fatalf("RPC shallow detail %+v %v", detail, err)
		}
		readGit(t, clone, "fetch", "--deepen=1", "origin")
		if detail, err := gitReadRPC[rpc.GitCommitFilesResult](t, c, "git.commitFiles", q); err != nil || detail.Shallow || detail.DiffBase != detail.Commit.Parents[0] || len(detail.Files) != 1 {
			t.Fatalf("RPC deepened detail %+v %v", detail, err)
		}
		cp.Skip, cp.Baseline = page.NextSkip, page.Baseline
		_, err = gitReadRPC[rpc.GitLogResult](t, c, "git.log", cp)
		desktopErrorCode(t, err, rpc.CodeConflict)
		rp := logTestParams(t, c, source)
		readGit(t, source, "update-ref", "ORIG_HEAD", "HEAD")
		rp.Filter = gitx.LogFilter{Branches: []string{"ORIG_HEAD"}}
		t.Setenv("READ_ROOT", source)
		runGitWrapperConflict(t, c, "git.log", rp, "log", `/usr/bin/git -C "$READ_ROOT" update-ref ORIG_HEAD HEAD~1`)
	})
}
