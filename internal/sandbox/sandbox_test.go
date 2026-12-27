package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProfileSeatbeltParameterizedAndInjectionProof(t *testing.T) {
	base := t.TempDir()
	// 故意构造包含引号、括号、换行与 (param 字样的路径，验证 SBPL 源码本身保持参数化不受注入
	weirdWS := filepath.Join(base, `ws"(param "HOME"))`)
	scratch := filepath.Join(base, "scratch")
	home := filepath.Join(base, "home")
	if err := os.MkdirAll(weirdWS, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}

	profile, params, err := ProfileSeatbelt(Spec{
		Home:       home,
		ReadRoots:  []string{weirdWS},
		WriteRoots: []string{scratch},
		DenyRead:   DefaultSensitiveDenyPaths(home),
		Net:        NetNone,
	})
	if err != nil {
		t.Fatalf("ProfileSeatbelt failed: %v", err)
	}
	// SBPL 源码中不应出现任何原始特殊路径片段
	if strings.Contains(profile, weirdWS) || strings.Contains(profile, `ws"(param`) {
		t.Fatalf("raw path leaked into SBPL profile:\n%s", profile)
	}
	for _, mustContain := range []string{
		`(deny file-write*)`,
		`(deny file-read* (subpath (param "HOME")))`,
		`(deny network*)`,
		`(deny mach-lookup)`,
		`(deny appleevent-send)`,
		`(deny lsopen)`,
		`(regex #"/\.env(\.[^/]*)?$")`,
	} {
		if !strings.Contains(profile, mustContain) {
			t.Fatalf("SBPL profile missing %q:\n%s", mustContain, profile)
		}
	}
	// 确认特殊路径通过 -D READ0=... 参数安全传入
	foundWeird := false
	for _, p := range params {
		if strings.HasPrefix(p, "READ") && strings.Contains(p, `ws"(param "HOME"))`) {
			foundWeird = true
			break
		}
	}
	if !foundWeird {
		t.Fatalf("expected weird workspace path in -D params, got %v", params)
	}
}

func TestProfileSeatbeltValidationErrors(t *testing.T) {
	dir := t.TempDir()
	badSpecs := []Spec{
		{Home: "relative/home", WriteRoots: []string{dir}, Net: NetNone},
		{Home: dir, WriteRoots: nil, Net: NetNone},
		{Home: dir, WriteRoots: []string{dir}, Net: NetEgress, EgressPort: 0},
		{Home: dir, WriteRoots: []string{dir}, Net: Net("full")},
		{Home: dir + "\x00bad", WriteRoots: []string{dir}, Net: NetNone},
		{Home: string([]byte{0xff, 0xfe}), WriteRoots: []string{dir}, Net: NetNone},
	}
	for i, sp := range badSpecs {
		if _, _, err := ProfileSeatbelt(sp); err == nil {
			t.Errorf("case %d: expected ProfileSeatbelt error for %+v", i, sp)
		}
	}
}

func TestResolveRealPathSymlinkAndNonExistentChild(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	wantReal, err := filepath.EvalSymlinks(realDir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ResolveRealPath(filepath.Join(linkDir, "future", "child.txt"))
	if err != nil {
		t.Fatalf("ResolveRealPath failed: %v", err)
	}
	want := filepath.Join(wantReal, "future", "child.txt")
	if got != want {
		t.Fatalf("ResolveRealPath = %q, want %q", got, want)
	}
}

func TestAncestorDirsAndFilteredEnv(t *testing.T) {
	anc := AncestorDirs("/Users/alice", "/Users/alice/Desktop/AI/Works")
	wantAnc := []string{"/Users/alice", "/Users/alice/Desktop", "/Users/alice/Desktop/AI"}
	if !slices.Equal(anc, wantAnc) {
		t.Fatalf("AncestorDirs = %v, want %v", anc, wantAnc)
	}
	if got := AncestorDirs("/Users/alice", "/tmp/work"); len(got) != 0 {
		t.Fatalf("AncestorDirs outside root = %v, want empty", got)
	}

	env := FilteredEnv([]string{
		"PATH=/usr/bin:/bin",
		"LANG=en_US.UTF-8",
		"LC_ALL=en_US.UTF-8",
		"SENTRY_AUTH_TOKEN=secret",
		"POSSE_SOCKET=/tmp/possed.sock",
		"SSH_AUTH_SOCK=/tmp/ssh.sock",
		"HTTPS_PROXY=http://127.0.0.1:6152",
		"AWS_SECRET_ACCESS_KEY=bad",
	}, "/Users/alice", "/private/tmp/sbx")
	joined := strings.Join(env, "\n")
	for _, leaked := range []string{"SENTRY_AUTH_TOKEN", "POSSE_SOCKET", "SSH_AUTH_SOCK", "HTTPS_PROXY", "AWS_SECRET_ACCESS_KEY"} {
		if strings.Contains(joined, leaked) {
			t.Fatalf("FilteredEnv leaked %s: %v", leaked, env)
		}
	}
	for _, must := range []string{"TMPDIR=/private/tmp/sbx", "PYTHONDONTWRITEBYTECODE=1", "HOME=/Users/alice", "LC_ALL=en_US.UTF-8"} {
		if !slices.Contains(env, must) {
			t.Fatalf("FilteredEnv missing %q: %v", must, env)
		}
	}
}
