package daemon

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDevBundleHome(t *testing.T) {
	if !isDevBundle("/x/build/dev/PosseDev.app/Contents/MacOS/Posse") {
		t.Fatal("dev bundle not recognized")
	}
	for _, exe := range []string{"/x/build/darwin-arm64/Posse.app/Contents/MacOS/Posse", "/x/bin/posse", "/x/PosseDev.app.new/Contents/MacOS/Posse"} {
		if isDevBundle(exe) {
			t.Fatalf("%s taken for the dev bundle", exe)
		}
	}
	for _, c := range []struct {
		env  string
		dev  bool
		want string
	}{
		{"", false, "/Users/a/.posse"},
		{"/tmp/e2e", false, "/tmp/e2e"},
		{"", true, "/Users/a/.posse-dev"},
		// 在 Posse 的终端里运行开发包，继承来的日常目录不算
		{"/Users/a/.posse/", true, "/Users/a/.posse-dev"},
		{"/tmp/e2e", true, "/tmp/e2e"},
	} {
		if got := resolveHome(c.env, "/Users/a", c.dev); got != c.want {
			t.Errorf("resolveHome(%q, dev=%v) = %s, want %s", c.env, c.dev, got, c.want)
		}
	}
	// 软链指向日常目录也应被开发包重定向到 .posse-dev
	base := t.TempDir()
	daily := filepath.Join(base, ".posse")
	if err := os.MkdirAll(daily, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "daily-link")
	if err := os.Symlink(daily, alias); err != nil {
		t.Fatal(err)
	}
	if got, want := resolveHome(alias, base, true), filepath.Join(base, ".posse-dev"); got != want {
		t.Errorf("resolveHome(symlink) = %s, want %s", got, want)
	}
}

func TestCheckDailyHomeGuard(t *testing.T) {
	base := t.TempDir()
	daily := filepath.Join(base, ".posse")
	if err := os.MkdirAll(daily, 0o700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(base, "daily-alias")
	if err := os.Symlink(daily, alias); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		goos    string
		edition string
		exe     string
		user    string
		target  string
		allow   bool
		wantErr bool
	}{
		{"unbundled darwin full daily blocked", "darwin", "full", "/repo/bin/posse", base, daily, false, true},
		{"unbundled darwin full daily trailing slash blocked", "darwin", "full", "/repo/bin/posse", base, daily + "/", false, true},
		{"unbundled darwin full symlink alias blocked", "darwin", "full", "/repo/bin/posse", base, alias, false, true},
		{"dev bundle targeting daily blocked", "darwin", "full", "/repo/build/dev/PosseDev.app/Contents/MacOS/Posse", base, daily, false, true},
		{"unbundled darwin full temp home allowed", "darwin", "full", "/repo/bin/posse", base, filepath.Join(base, "e2e"), false, false},
		{"unbundled darwin full dev home allowed", "darwin", "full", "/repo/bin/posse", base, filepath.Join(base, ".posse-dev"), false, false},
		{"unbundled darwin full allow env", "darwin", "full", "/repo/bin/posse", base, daily, true, false},
		{"bundled daily app allowed", "darwin", "full", "/Applications/Posse.app/Contents/MacOS/Posse", base, daily, false, false},
		{"bundled runtime copy allowed", "darwin", "full", "/Users/a/Library/Application Support/Posse/runtime/com.dengbo.posse/0.1.57-x/Posse.app/Contents/MacOS/Posse", base, daily, false, false},
		{"headless darwin allowed", "darwin", "headless", "/Users/a/.posse/server/versions/0.1.57/posse", base, daily, false, false},
		{"linux allowed", "linux", "headless", "/usr/local/bin/posse", base, daily, false, false},
	}
	for _, tc := range cases {
		err := checkDailyHomeGuard(tc.goos, tc.edition, tc.exe, tc.user, tc.target, "daemon stop", tc.allow)
		if (err != nil) != tc.wantErr {
			t.Errorf("%s: err=%v, wantErr=%v", tc.name, err, tc.wantErr)
		}
	}
	if runtime.GOOS == "darwin" {
		upper := filepath.Join(base, ".POSSE")
		if err := checkDailyHomeGuard("darwin", "full", "/repo/bin/posse", base, upper, "daemon stop", false); err == nil {
			t.Errorf("case alias %s was not blocked on darwin", upper)
		}
	}
}
