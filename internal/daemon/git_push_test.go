package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"posse/internal/rpc"
)

func pushPreviewParams(t *testing.T, c *gitReadTestClient) rpc.GitPushPreviewParams {
	t.Helper()
	root := readGitRepo(t, filepath.Join(t.TempDir(), "repo"), true)
	base := readGit(t, root, "rev-parse", "HEAD")
	readGit(t, root, "remote", "add", "origin", "https://example.invalid/repo")
	readGit(t, root, "update-ref", "refs/remotes/origin/main", base)
	readGit(t, root, "config", "branch.main.remote", "origin")
	readGit(t, root, "config", "branch.main.merge", "refs/heads/main")
	readGit(t, root, "commit", "--allow-empty", "-qm", "ahead")
	return rpc.GitPushPreviewParams{Path: root, Expected: gitFileTestParams(t, c, root).Expected, Branch: "main", Limit: 500}
}

func TestDesktopGitPushPreview(t *testing.T) {
	_, c := gitReadClient(t)
	p := pushPreviewParams(t, c)
	if out, err := gitReadRPC[rpc.GitPushPreviewResult](t, c, "git.pushPreview", p); err != nil || out.Identity != p.Expected || out.Plan.Branch != p.Branch || len(out.Plan.Commits) != 1 || out.TrackingMissing {
		t.Fatalf("result %+v %v", out, err)
	}
}

func TestDesktopGitPushPreviewConfigErrors(t *testing.T) {
	checkNoLeak := func(t *testing.T, err error) {
		t.Helper()
		desktopErrorCode(t, err, rpc.CodeBadRequest)
		if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "token") {
			t.Fatal("configuration value leaked")
		}
	}
	for _, key := range []string{"push.default", "remote.origin.mirror", "remote.origin.push", "remote.origin.fetch"} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			_, c := gitReadClient(t)
			p := pushPreviewParams(t, c)
			readGit(t, p.Path, "config", key, "https://secret:token@example.invalid/repo")
			_, err := gitReadRPC[rpc.GitPushPreviewResult](t, c, "git.pushPreview", p)
			checkNoLeak(t, err)
		})
	}
	for _, phase := range []string{"log", "final-identity"} {
		t.Run(phase, func(t *testing.T) {
			_, c := gitReadClient(t)
			p := pushPreviewParams(t, c)
			t.Setenv("PUSH_ROOT", p.Path)
			t.Setenv("PUSH_IDENTITY_SEEN", filepath.Join(t.TempDir(), "seen"))
			change := `/usr/bin/git -C "$PUSH_ROOT" config push.default https://secret:token@example.invalid/repo`
			if phase == "log" {
				gitReadWrapper(t, `case " $* " in *" log "*) /usr/bin/git "$@" || exit $?; `+change+`; exit 0;; esac`)
			} else {
				gitReadWrapper(t, `case " $* " in *" rev-parse --path-format=absolute --show-toplevel "*) if test -f "$PUSH_IDENTITY_SEEN"; then `+change+`; else /usr/bin/touch "$PUSH_IDENTITY_SEEN"; fi;; esac`)
			}
			_, err := gitReadRPC[rpc.GitPushPreviewResult](t, c, "git.pushPreview", p)
			checkNoLeak(t, err)
		})
	}
}

func TestDesktopGitPushPreviewChangedAndFailures(t *testing.T) {
	for kind, script := range map[string]string{
		"branch":   `/usr/bin/git -C "$PUSH_ROOT" -c user.name=Test -c user.email=test@example.invalid commit --allow-empty -qm changed`,
		"tracking": `/usr/bin/git -C "$PUSH_ROOT" update-ref refs/remotes/origin/main "$PUSH_HEAD"`,
		"config":   `/usr/bin/git -C "$PUSH_ROOT" config remote.origin.url https://secret:token@example.invalid/changed`,
		"identity": `/bin/mv "$PUSH_ROOT/.git" "$PUSH_ROOT/.git-old"; /bin/cp -R "$PUSH_ROOT/.git-old" "$PUSH_ROOT/.git"`,
	} {
		t.Run(kind, func(t *testing.T) {
			_, c := gitReadClient(t)
			p := pushPreviewParams(t, c)
			t.Setenv("PUSH_ROOT", p.Path)
			t.Setenv("PUSH_HEAD", readGit(t, p.Path, "rev-parse", "HEAD"))
			gitReadWrapper(t, `case " $* " in *" log "*) /usr/bin/git "$@" || exit $?; `+script+`; exit 0;; esac`)
			_, err := gitReadRPC[rpc.GitPushPreviewResult](t, c, "git.pushPreview", p)
			desktopErrorCode(t, err, rpc.CodeConflict)
			if strings.Contains(err.Error(), "secret") || strings.Contains(err.Error(), "token") {
				t.Fatal("URL leaked")
			}
		})
	}
	t.Run("tracking-failure", func(t *testing.T) {
		_, c := gitReadClient(t)
		p := pushPreviewParams(t, c)
		gitReadWrapper(t, `case " $* " in *" show-ref "*) /usr/bin/printf 'tracking ref is not readable\n' >&2; exit 1;; esac`)
		if _, err := gitReadRPC[rpc.GitPushPreviewResult](t, c, "git.pushPreview", p); err == nil || !strings.Contains(err.Error(), "tracking ref is not readable") {
			t.Fatalf("tracking failure not preserved: %v", err)
		}
	})
	t.Run("malformed-no-replay", func(t *testing.T) {
		_, c := gitReadClient(t)
		p := pushPreviewParams(t, c)
		marker := filepath.Join(t.TempDir(), "calls")
		t.Setenv("PUSH_CALLS", marker)
		gitReadWrapper(t, `case " $* " in *" log "*) /usr/bin/printf x >> "$PUSH_CALLS"; /usr/bin/printf 'malformed\0'; exit 0;; esac`)
		if _, err := gitReadRPC[rpc.GitPushPreviewResult](t, c, "git.pushPreview", p); err == nil {
			t.Fatal("bad output accepted")
		}
		if calls, err := os.ReadFile(marker); err != nil || string(calls) != "x" {
			t.Fatalf("calls %q err=%v", calls, err)
		}
	})
}
