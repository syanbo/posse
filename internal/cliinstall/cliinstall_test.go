package cliinstall

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func boolPtr(v bool) *bool { return &v }

func makeFakeAppExe(t *testing.T, root, appName string) string {
	t.Helper()
	exe := filepath.Join(root, appName, "Contents", "MacOS", "Posse")
	if err := os.MkdirAll(filepath.Dir(exe), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func TestInstallInspectUninstall(t *testing.T) {
	home := t.TempDir()
	exe := makeFakeAppExe(t, t.TempDir(), "Posse.app")
	opts := Options{
		UserHome: home,
		ExePath:  exe,
		PATH:     filepath.Join(home, ".local", "bin") + ":/usr/bin",
		Dev:      boolPtr(false),
	}

	info := Inspect(opts)
	if info.State != StateNotInstalled {
		t.Fatalf("expected StateNotInstalled, got %v", info.State)
	}
	if !info.DirInPATH {
		t.Fatal("expected DirInPATH=true")
	}
	if info.Command != "posse" || info.LinkPath != filepath.Join(home, ".local", "bin", "posse") {
		t.Fatalf("unexpected link info: %+v", info)
	}

	installed, err := Install(opts)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	if installed.State != StateInstalled {
		t.Fatalf("expected StateInstalled, got %+v", installed)
	}
	gotLink, err := os.Readlink(installed.LinkPath)
	if err != nil || !sameFilePath(gotLink, installed.TargetPath) {
		t.Fatalf("unexpected symlink target: %q err=%v want=%q", gotLink, err, installed.TargetPath)
	}

	// 换到新版 Posse.app 路径时识别为 StateOutdated 并支持原子覆盖。
	exe2 := makeFakeAppExe(t, t.TempDir(), "Posse.app")
	opts2 := opts
	opts2.ExePath = exe2
	outdated := Inspect(opts2)
	if outdated.State != StateOutdated {
		t.Fatalf("expected StateOutdated, got %v", outdated.State)
	}
	updated, err := Install(opts2)
	if err != nil || updated.State != StateInstalled {
		t.Fatalf("reinstall failed: info=%+v err=%v", updated, err)
	}

	// 卸载受管软链。
	if err := Uninstall(opts2); err != nil {
		t.Fatalf("Uninstall failed: %v", err)
	}
	if Inspect(opts2).State != StateNotInstalled {
		t.Fatal("expected StateNotInstalled after Uninstall")
	}
	// 幂等卸载。
	if err := Uninstall(opts2); err != nil {
		t.Fatalf("second Uninstall failed: %v", err)
	}
}

func TestInstallRejectsUnmanagedFiles(t *testing.T) {
	home := t.TempDir()
	exe := makeFakeAppExe(t, t.TempDir(), "Posse.app")
	linkDir := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(linkDir, "posse")

	// 1. 普通文件不能覆盖或卸载。
	if err := os.WriteFile(linkPath, []byte("custom script"), 0o755); err != nil {
		t.Fatal(err)
	}
	opts := Options{UserHome: home, ExePath: exe, Dev: boolPtr(false)}
	if Inspect(opts).State != StateConflict {
		t.Fatal("expected StateConflict for regular file")
	}
	if _, err := Install(opts); err == nil {
		t.Fatal("expected Install to reject regular file")
	}
	if err := Uninstall(opts); err == nil {
		t.Fatal("expected Uninstall to reject regular file")
	}

	// 2. 指向非 Posse 同名脚本的软链同样不能被认领或覆盖。
	_ = os.Remove(linkPath)
	other := filepath.Join(t.TempDir(), "posse")
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, linkPath); err != nil {
		t.Fatal(err)
	}
	if Inspect(opts).State != StateConflict {
		t.Fatal("expected StateConflict for unmanaged symlink")
	}
	if _, err := Install(opts); err == nil {
		t.Fatal("expected Install to reject unmanaged symlink")
	}
	if err := Uninstall(opts); err == nil {
		t.Fatal("expected Uninstall to reject unmanaged symlink")
	}
}

func TestDevBundleIsolatedInstall(t *testing.T) {
	home := t.TempDir()
	exe := makeFakeAppExe(t, t.TempDir(), "PosseDev.app")
	opts := Options{UserHome: home, ExePath: exe, Dev: boolPtr(true)}

	info, err := Install(opts)
	if err != nil {
		t.Fatalf("Install in dev mode failed: %v", err)
	}
	if !info.DevIsolated {
		t.Fatal("expected DevIsolated=true")
	}
	wantLink := filepath.Join(home, ".posse-dev", "bin", "posse-dev")
	if info.LinkPath != wantLink {
		t.Fatalf("got LinkPath=%q, want %q", info.LinkPath, wantLink)
	}
	// 确认真实 ~/.local/bin/posse 完全未被创建。
	if _, err := os.Lstat(filepath.Join(home, ".local", "bin", "posse")); !os.IsNotExist(err) {
		t.Fatalf("dev install must not touch ~/.local/bin/posse, err=%v", err)
	}
}

func TestResolveLaunchTargetThroughSymlink(t *testing.T) {
	root := t.TempDir()
	exe := makeFakeAppExe(t, root, "Posse.app")
	linkDir := t.TempDir()
	link := filepath.Join(linkDir, "posse")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	got := ResolveLaunchTarget(link, t.TempDir())
	wantBundle, _ := filepath.EvalSymlinks(filepath.Join(root, "Posse.app"))
	if !sameFilePath(got.Bundle, wantBundle) {
		t.Fatalf("got bundle %q, want %q", got.Bundle, wantBundle)
	}
}

func TestParseOpenURL(t *testing.T) {
	home := t.TempDir()
	colonFile := filepath.Join(home, "a:12.txt")
	if err := os.WriteFile(colonFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		raw     string
		want    []OpenItem
		wantErr string
	}{
		{
			name: "open single path with line",
			raw:  "posse://open?path=/tmp/demo/main.go&line=42&col=8",
			want: []OpenItem{{Path: "/tmp/demo/main.go", Line: 42, Col: 8}},
		},
		{
			name: "open multiple paths with inline locations",
			raw:  "posse://open?path=/tmp/a.go:10:2&path=/tmp/b.md",
			want: []OpenItem{{Path: "/tmp/a.go", Line: 10, Col: 2}, {Path: "/tmp/b.md"}},
		},
		{
			name: "file scheme single slash",
			raw:  "posse://file/Users/demo/app.go:99",
			want: []OpenItem{{Path: "/Users/demo/app.go", Line: 99}},
		},
		{
			name: "file scheme double slash",
			raw:  "posse-dev://file//Users/demo/app.go?line=7",
			want: []OpenItem{{Path: "/Users/demo/app.go", Line: 7}},
		},
		{
			name: "tilde expansion",
			raw:  "posse://open?path=~/projects/demo",
			want: []OpenItem{{Path: filepath.Join(home, "projects", "demo")}},
		},
		{
			name: "existing file containing colon",
			raw:  "posse://open?path=" + colonFile,
			want: []OpenItem{{Path: colonFile}},
		},
		{
			name:    "tilde escape blocked",
			raw:     "posse://open?path=~/../../etc/passwd",
			wantErr: "escapes home directory",
		},
		{
			name:    "relative path rejected",
			raw:     "posse://open?path=relative/dir",
			wantErr: "must be absolute",
		},
		{
			name:    "unsupported action",
			raw:     "posse://exec?cmd=rm",
			wantErr: "unsupported URL action",
		},
		{
			name:    "nul byte rejected",
			raw:     "posse://open?path=/tmp/a%00b",
			wantErr: "invalid path",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseOpenURL(tc.raw, home)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got err=%v, want substring %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("item[%d] = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}
