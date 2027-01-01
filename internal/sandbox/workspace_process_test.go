package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSupportsWorkspaceProcessAgent(t *testing.T) {
	for _, yes := range []string{"claude", "CLAUDE", "antigravity", "agy"} {
		if !SupportsWorkspaceProcessAgent(yes) {
			t.Errorf("SupportsWorkspaceProcessAgent(%q) = false, want true", yes)
		}
	}
	for _, no := range []string{"codex", "grok", "opencode", "", "bash"} {
		if SupportsWorkspaceProcessAgent(no) {
			t.Errorf("SupportsWorkspaceProcessAgent(%q) = true, want false", no)
		}
	}
}

func TestProfileSeatbeltWorkspaceProcessParameterizedAndStrict(t *testing.T) {
	root := t.TempDir()
	fakeHome := filepath.Join(root, "home")
	posseHome := filepath.Join(fakeHome, ".posse")
	// 故意含引号与括号，验证路径绝不拼接进 SBPL 源码
	ws := filepath.Join(root, `ws "quote" (paren)`)
	for _, d := range []string{fakeHome, posseHome, ws} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	for _, ag := range []string{"claude", "antigravity"} {
		profile, params, err := ProfileSeatbeltWorkspaceProcess(WorkspaceProcessSpec{
			Agent:        ag,
			Home:         fakeHome,
			PosseHome:    posseHome,
			WorkspaceDir: ws,
		})
		if err != nil {
			t.Fatalf("ProfileSeatbeltWorkspaceProcess(%s): %v", ag, err)
		}
		if strings.Contains(profile, `ws "quote"`) {
			t.Fatalf("raw workspace path leaked into SBPL source for %s", ag)
		}
		if !strings.Contains(profile, `(deny file-write*)`) ||
			!strings.Contains(profile, `"/\.git/hooks(/|$)"`) ||
			!strings.Contains(profile, `"/\.git/config(\.[^/]*)?$"`) ||
			!strings.Contains(profile, `"/\.git/worktrees/[^/]+/config(\.[^/]*)?$"`) {
			t.Fatalf("missing required deny rules in %s profile:\n%s", ag, profile)
		}
		if strings.Contains(profile, `"/private/tmp"`) || strings.Contains(profile, `"/private/var/folders"`) {
			t.Fatalf("workspace profile must not grant blanket /private/tmp or /private/var/folders:\n%s", profile)
		}
		realHome, _ := ResolveRealPath(fakeHome)
		realWS, _ := ResolveRealPath(ws)
		paramText := strings.Join(params, "\n")
		if !strings.Contains(paramText, "="+realWS) {
			t.Fatalf("missing WS param %s in %s params", realWS, ag)
		}
		// PosseHome 与持久化配置路径必须进入 DW 禁写参数
		for _, mustDeny := range []string{
			filepath.Join(realHome, ".posse"),
			filepath.Join(realHome, ".claude.json"),
			filepath.Join(realHome, ".claude", "settings.json"),
			filepath.Join(realHome, ".claude", "hooks"),
			filepath.Join(realHome, ".gemini", "antigravity-cli", "settings.json"),
			filepath.Join(realHome, ".gemini", "config"),
		} {
			if !strings.Contains(paramText, "="+mustDeny) {
				t.Errorf("%s params missing deny path %s", ag, mustDeny)
			}
		}
	}

	// 拒绝宽泛根目录、默认 ~/.posse / ~/.posse-dev 自身及其历史 worktrees 子目录作为工作区
	devPosseHome := filepath.Join(fakeHome, ".posse-dev")
	legacyDailyWT := filepath.Join(posseHome, "worktrees", "proj", "feat")
	legacyDevWT := filepath.Join(devPosseHome, "worktrees", "proj", "feat")
	for _, d := range []string{legacyDailyWT, legacyDevWT} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, badWS := range []string{
		"/", fakeHome, posseHome, filepath.Join(posseHome, "sub"), filepath.Join(posseHome, "worktrees"),
		legacyDailyWT, devPosseHome, legacyDevWT,
	} {
		if _, _, err := ProfileSeatbeltWorkspaceProcess(WorkspaceProcessSpec{
			Agent:        "claude",
			Home:         fakeHome,
			PosseHome:    posseHome,
			WorkspaceDir: badWS,
		}); err == nil {
			t.Errorf("expected error for broad/posse workspace %q", badWS)
		}
	}

	// 新受管根目录 ~/Posse/worktrees 与自定义非默认 POSSE_HOME/worktrees/<proj>/<wt> 正常放行，且默认 ~/.posse 仍严格禁写
	managedWT := filepath.Join(fakeHome, "Posse", "worktrees", "proj", "feat")
	customPosseHome := filepath.Join(root, "custom-posse")
	customWT := filepath.Join(customPosseHome, "worktrees", "proj", "feat")
	for _, d := range []string{managedWT, customWT} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	realHome, _ := ResolveRealPath(fakeHome)
	for _, tc := range []struct {
		posseHome string
		ws        string
	}{
		{posseHome, managedWT},
		{customPosseHome, customWT},
	} {
		_, params, err := ProfileSeatbeltWorkspaceProcess(WorkspaceProcessSpec{
			Agent:        "antigravity",
			Home:         fakeHome,
			PosseHome:    tc.posseHome,
			WorkspaceDir: tc.ws,
		})
		if err != nil {
			t.Fatalf("expected managed worktree %q (posseHome=%q) to succeed: %v", tc.ws, tc.posseHome, err)
		}
		paramText := strings.Join(params, "\n")
		for _, mustDeny := range []string{filepath.Join(realHome, ".posse"), filepath.Join(realHome, ".posse-dev")} {
			if !strings.Contains(paramText, "="+mustDeny) {
				t.Errorf("managed worktree %q missing default deny path %s", tc.ws, mustDeny)
			}
		}
	}
}

func TestResolveGitWorktreeWritePathsRejectsSpoofedDotGit(t *testing.T) {
	root := t.TempDir()
	fakeHome := filepath.Join(root, "home")
	sshDir := filepath.Join(fakeHome, ".ssh")
	ws := filepath.Join(root, "ws")
	for _, d := range []string{sshDir, ws} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// 即使攻击者在 ~/.ssh 里放了假 HEAD 与 commondir，也必须被敏感根拦截拒绝
	_ = os.WriteFile(filepath.Join(sshDir, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
	_ = os.WriteFile(filepath.Join(sshDir, "commondir"), []byte(".\n"), 0o600)
	_ = os.WriteFile(filepath.Join(ws, ".git"), []byte("gitdir: "+sshDir+"\n"), 0o600)

	subs, lits := ResolveGitWorktreeWritePaths(ws, fakeHome)
	if len(subs) != 0 || len(lits) != 0 {
		t.Fatalf("spoofed .git pointing to .ssh must be ignored, got subs=%v lits=%v", subs, lits)
	}

	// 合法但缺少 worktrees/<name> 层级的目录也必须被拒绝
	fakeGit := filepath.Join(root, "not-a-worktree")
	_ = os.MkdirAll(filepath.Join(fakeGit, "objects"), 0o700)
	_ = os.WriteFile(filepath.Join(fakeGit, "HEAD"), []byte("ref: refs/heads/main\n"), 0o600)
	_ = os.WriteFile(filepath.Join(fakeGit, "commondir"), []byte(".\n"), 0o600)
	_ = os.WriteFile(filepath.Join(ws, ".git"), []byte("gitdir: "+fakeGit+"\n"), 0o600)
	subs, lits = ResolveGitWorktreeWritePaths(ws, fakeHome)
	if len(subs) != 0 || len(lits) != 0 {
		t.Fatalf("non-worktree .git pointer must be ignored, got subs=%v lits=%v", subs, lits)
	}

	// 确认 ExtraWriteRoots 里混入 PosseHome 时会被过滤，不出现在 WSUB 参数中
	profile, params, err := ProfileSeatbeltWorkspaceProcess(WorkspaceProcessSpec{
		Agent:           "claude",
		Home:            fakeHome,
		PosseHome:       filepath.Join(fakeHome, ".posse"),
		WorkspaceDir:    ws,
		ExtraWriteRoots: []string{filepath.Join(fakeHome, ".posse")},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	realPosse, _ := ResolveRealPath(filepath.Join(fakeHome, ".posse"))
	if slices.ContainsFunc(params, func(p string) bool {
		return strings.HasPrefix(p, "WSUB") && strings.HasSuffix(p, "="+realPosse)
	}) {
		t.Fatalf("PosseHome leaked into WSUB allowlist:\n%s\n%v", profile, params)
	}
}
