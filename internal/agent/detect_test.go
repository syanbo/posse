package agent

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeExe(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// 登录 shell 的 alias、函数和 PATH 里的程序都算装了；启动文件往 stdout 打的字不干扰结果；
// 转发脚本的目录不算。
func TestDetectInShell(t *testing.T) {
	dir := t.TempDir()
	bin, shim := filepath.Join(dir, "bin"), filepath.Join(dir, "shim")
	writeExe(t, filepath.Join(bin, "agy"))
	writeExe(t, filepath.Join(shim, "grok"))
	rc := "echo hello from rc\nexport PATH=" + bin + ":$PATH\nalias claude=/nowhere/claude\n"
	if err := os.WriteFile(filepath.Join(dir, ".zshrc"), []byte(rc), 0o644); err != nil {
		t.Fatal(err)
	}
	env := []string{"HOME=" + dir, "ZDOTDIR=" + dir, "PATH=/usr/bin:/bin", "TERM=dumb"}
	det, err := DetectInShell(context.Background(), "/bin/zsh", env)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(det.Found, []string{"claude", "antigravity"}) {
		t.Fatalf("found %v", det.Found)
	}
	if got := Installed(det.Found, det.Path+":"+shim, shim); !slices.Equal(got, []string{"claude", "antigravity"}) {
		t.Fatalf("installed %v", got)
	}
	// 之后新装进 PATH 的，只 stat 也认得出
	writeExe(t, filepath.Join(bin, "codex"))
	if got := Installed(det.Found, det.Path, shim); !slices.Equal(got, []string{"claude", "codex", "antigravity"}) {
		t.Fatalf("after install %v", got)
	}
}

func TestWithoutDir(t *testing.T) {
	if got := WithoutDir("/a:/b/:/c::/b", "/b"); got != "/a:/c" {
		t.Fatalf("got %q", got)
	}
}

func TestDetectThroughFish(t *testing.T) {
	dir := t.TempDir()
	writeExe(t, filepath.Join(dir, "codex"))
	// 模拟 fish 从配置加载 PATH、再按 argv 把 POSIX 探测交给 sh。
	fish := filepath.Join(dir, "fish")
	script := "#!/bin/sh\n[ \"$4\" = 'exec /bin/sh -c \"$argv[1]\"' ] || exit 1\nexport PATH=" + Quote(dir) + ":$PATH\nexec /bin/sh -c \"$5\"\n"
	if err := os.WriteFile(fish, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	det, err := DetectInShell(t.Context(), fish, []string{"PATH=/usr/bin:/bin"})
	if err != nil || !slices.Contains(det.Found, "codex") {
		t.Fatalf("fish detection = %v, %v", det, err)
	}
}
