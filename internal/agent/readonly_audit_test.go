package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadOnlyUniqBlocksOutputFileOperand(t *testing.T) {
	roots := DefaultScratchRoots()
	allowed := []string{
		`uniq`,
		`uniq -c`,
		`uniq -ci -f 1`,
		`uniq --count --ignore-case input.txt`,
		`printf "a\na\nb\n" | uniq -c`,
		`cat file.txt | sort | uniq -u`,
		`uniq -- -input`,
	}
	for _, cmd := range allowed {
		if !IsSafeReadOnlyCommandLineWithRoots(cmd, roots) {
			t.Errorf("expected safe uniq command to be allowed: %s", cmd)
		}
	}

	blocked := []string{
		`printf '#!/bin/sh\necho pwned\n' | uniq - .git/hooks/pre-commit`,
		`uniq input.txt output.txt`,
		`uniq -c input.txt /tmp/out.txt`,
		`uniq -- input.txt output.txt`,
		`uniq -f 1 a.txt b.txt`,
	}
	for _, cmd := range blocked {
		if IsSafeReadOnlyCommandLineWithRoots(cmd, roots) {
			t.Errorf("expected uniq with output file operand to be blocked: %s", cmd)
		}
	}
}

func TestReadOnlyCDTracksCWDAndBlocksSensitiveAncestors(t *testing.T) {
	ws := t.TempDir()
	t.Setenv("POSSE_WORKSPACE_PATH", ws)
	roots := DefaultScratchRoots()

	// 普通工作区子目录或安全临时目录仍放行
	sub := filepath.Join(ws, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if !IsSafeReadOnlyCommandLineWithRoots(`cd sub && ls -la`, roots) {
		t.Fatal("expected cd into workspace subdir && ls to be allowed")
	}

	blocked := []string{
		`cd ~ && grep -r "PRIVATE KEY" .`,
		`cd ~ && rg --hidden --no-ignore "" .`,
		`cd ~ && find . -maxdepth 2`,
		`cd && ls`,
		`cd - && ls`,
		`cd / && find . -maxdepth 1`,
		`cd ~/.docker && cat config.json`,
		`cd ~/.config && cat gh/hosts.yml`,
		`cd ~/.config && grep -r "" .`,
		`cd ~/.ssh && cat id_rsa`,
		`cd $HOME && ls`,
		`grep -r "" ~/.config`,
		`grep -r "" ~/.docker`,
	}
	for _, cmd := range blocked {
		if IsSafeReadOnlyCommandLineWithRoots(cmd, roots) {
			t.Errorf("expected sensitive cd/ancestor command to be blocked: %s", cmd)
		}
	}
}
