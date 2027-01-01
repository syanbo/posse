package agent

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestChatFolder(t *testing.T) {
	root := filepath.Join(t.TempDir(), "chat")
	now := time.Date(2026, 11, 1, 15, 30, 0, 0, time.Local)
	a, err := NewChatFolder(root, now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewChatFolder(root, now)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(a) != "1101-1530" || filepath.Base(b) != "1101-1530-2" {
		t.Fatalf("names: %s %s", a, b)
	}
	if !IsChatFolder(root, a) || !IsChatFolder(root, b) {
		t.Fatal("not recognized as chat folders")
	}
	own := filepath.Join(root, "notes")
	os.Mkdir(own, 0o755)
	if IsChatFolder(root, own) || IsChatFolder(root, root) || IsChatFolder(filepath.Dir(root), a) {
		t.Fatal("recognized a folder that is not a chat folder")
	}
}

func TestChatDirSetting(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	posseHome := filepath.Join(fakeHome, ".posse")
	if err := os.MkdirAll(posseHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if got, want := DefaultChatDir(), filepath.Join(fakeHome, "Posse", "drafts"); got != want {
		t.Fatalf("DefaultChatDir() = %q, want %q", got, want)
	}
	if ChatDir(posseHome) != DefaultChatDir() {
		t.Fatalf("default: %s", ChatDir(posseHome))
	}
	customChat := filepath.Join(fakeHome, "my-drafts")
	if err := SetChatDir(posseHome, customChat); err != nil {
		t.Fatal(err)
	}
	if ChatDir(posseHome) != customChat {
		t.Fatalf("custom: %s", ChatDir(posseHome))
	}
	// 选回默认目录等于恢复默认，不记死路径
	if err := SetChatDir(posseHome, DefaultChatDir()); err != nil {
		t.Fatal(err)
	}
	if loadSettings(posseHome).ChatDir != "" {
		t.Fatal("default dir stored explicitly")
	}

	// WorktreeDir 默认值与自定义/重置
	devHome := filepath.Join(fakeHome, ".posse-dev")
	customHome := filepath.Join(fakeHome, "custom-home")
	if got, want := DefaultWorktreeDir(posseHome), filepath.Join(fakeHome, "Posse", "worktrees"); got != want {
		t.Fatalf("daily DefaultWorktreeDir = %q, want %q", got, want)
	}
	if got, want := DefaultWorktreeDir(devHome), filepath.Join(fakeHome, "Posse", "worktrees-dev"); got != want {
		t.Fatalf("dev DefaultWorktreeDir = %q, want %q", got, want)
	}
	if got, want := DefaultWorktreeDir(customHome), filepath.Join(customHome, "worktrees"); got != want {
		t.Fatalf("custom DefaultWorktreeDir = %q, want %q", got, want)
	}
	customWT := filepath.Join(fakeHome, "my-worktrees")
	if err := SetWorktreeDir(posseHome, customWT); err != nil {
		t.Fatal(err)
	}
	if WorktreeDir(posseHome) != customWT || !HasCustomWorktreeDir(posseHome) {
		t.Fatalf("WorktreeDir = %q (custom=%v), want %q", WorktreeDir(posseHome), HasCustomWorktreeDir(posseHome), customWT)
	}
	if err := SetWorktreeDir(posseHome, ""); err != nil {
		t.Fatal(err)
	}
	if loadSettings(posseHome).WorktreeDir != "" {
		t.Fatal("reset WorktreeDir should clear stored value")
	}

	// 拒绝根目录、HOME、~/.posse*、相对路径，以及草稿目录与 Worktree 目录父子重叠
	for _, bad := range []string{
		"/",
		fakeHome,
		"relative/dir",
		posseHome,
		filepath.Join(posseHome, "worktrees"),
		devHome,
		filepath.Join(devHome, "worktrees"),
		filepath.Join(fakeHome, "Posse"), // 包含默认 ~/Posse/worktrees 与 ~/Posse/drafts
		filepath.Join(fakeHome, "Posse", "drafts"), // 与当前草稿目录相同
		filepath.Join(fakeHome, "Posse", "drafts", "sub"),
	} {
		if err := SetWorktreeDir(posseHome, bad); err == nil {
			t.Errorf("SetWorktreeDir(%q) expected error, got nil", bad)
		}
	}
	for _, badChat := range []string{
		"/",
		fakeHome,
		posseHome,
		filepath.Join(fakeHome, "Posse"), // 包含默认 ~/Posse/worktrees
		filepath.Join(fakeHome, "Posse", "worktrees"), // 与默认 worktree 目录相同
	} {
		if err := SetChatDir(posseHome, badChat); err == nil {
			t.Errorf("SetChatDir(%q) expected error, got nil", badChat)
		}
	}
}
