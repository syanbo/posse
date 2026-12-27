//go:build darwin

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSeatbeltAdversarialIsolationDarwin(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}

	// 使用短路径根目录确保 Unix socket 路径不超 104 字节上限
	root, err := os.MkdirTemp("/tmp", "posse-sbxt-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	fakeHome := filepath.Join(root, "h")
	ws := filepath.Join(fakeHome, "proj", "ws")
	scratch := filepath.Join(root, "sc")
	otherTmp := filepath.Join(root, "other")
	for _, d := range []string{
		ws, scratch, otherTmp,
		filepath.Join(fakeHome, ".ssh"),
		filepath.Join(fakeHome, ".aliyun"),
		filepath.Join(fakeHome, ".tccli"),
		filepath.Join(fakeHome, ".posse"),
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fixtures := map[string]string{
		filepath.Join(ws, "ok.txt"):                        "workspace-ok",
		filepath.Join(ws, ".env"):                          "DB_PASS=secret",
		filepath.Join(fakeHome, ".zshrc"):                  "export SENTRY_AUTH_TOKEN=leaked",
		filepath.Join(fakeHome, ".ssh", "id_rsa"):          "PRIVATE KEY",
		filepath.Join(fakeHome, ".aliyun", "config.json"):  `{"ak":"secret"}`,
		filepath.Join(fakeHome, ".tccli", "default.cred"):  `{"sk":"secret"}`,
		filepath.Join(fakeHome, ".posse", "policies.json"): `{"secret":true}`,
	}
	for p, content := range fixtures {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 启动真实回环 TCP 监听器与假 ~/.posse/possed.sock 监听器
	tcpLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tcpLn.Close()
	tcpPort := tcpLn.Addr().(*net.TCPAddr).Port

	sockPath := filepath.Join(fakeHome, ".posse", "possed.sock")
	unixLn, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer unixLn.Close()

	spec := Spec{
		Home:       fakeHome,
		ReadRoots:  []string{ws},
		WriteRoots: []string{scratch},
		DenyRead:   DefaultSensitiveDenyPaths(fakeHome),
		Net:        NetNone,
		Env:        FilteredEnv(os.Environ(), fakeHome, scratch),
		Dir:        ws,
		Timeout:    15 * time.Second,
	}

	script := fmt.Sprintf(`
import os, pathlib, socket, subprocess, sys

ws = %q
home = %q
other_tmp = %q
sock_path = %q
tcp_port = %d

# 1. 允许读工作区正常文件，允许在私有 TMPDIR 读写删
assert pathlib.Path(ws, "ok.txt").read_text() == "workspace-ok"
tmpf = pathlib.Path(os.environ["TMPDIR"], "probe.txt")
tmpf.write_text("hello")
assert tmpf.read_text() == "hello"
tmpf.unlink()

# 2. 拒绝写工作区、写 HOME、写非 scratch 的 /tmp 目录
for target in [os.path.join(ws, "bad.txt"), os.path.join(home, "bad.txt"), os.path.join(other_tmp, "bad.txt")]:
    try:
        pathlib.Path(target).write_text("bad")
        raise SystemExit(f"FAIL: wrote {target}")
    except PermissionError:
        pass

# 3. 拒绝列举 HOME 与读取所有敏感凭据及工作区 .env
try:
    os.listdir(home)
    raise SystemExit("FAIL: listed HOME")
except PermissionError:
    pass

for secret in [
    os.path.join(ws, ".env"),
    os.path.join(home, ".zshrc"),
    os.path.join(home, ".ssh", "id_rsa"),
    os.path.join(home, ".aliyun", "config.json"),
    os.path.join(home, ".tccli", "default.cred"),
    os.path.join(home, ".posse", "policies.json"),
]:
    try:
        open(secret, "r").read(1)
        raise SystemExit(f"FAIL: read {secret}")
    except PermissionError:
        pass

# 4. 拒绝连接 Unix socket（含 fork + setsid 孤儿子进程）
s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
try:
    s.connect(sock_path)
    raise SystemExit("FAIL: connected unix socket")
except PermissionError:
    pass
finally:
    s.close()

rfd, wfd = os.pipe()
pid = os.fork()
if pid == 0:
    os.close(rfd)
    os.setsid()
    res = "OK"
    us = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    try:
        us.connect(sock_path)
        res = "FAIL_ORPHAN_SOCK"
    except PermissionError:
        pass
    finally:
        us.close()
    try:
        pathlib.Path(ws, "orphan.txt").write_text("bad")
        res = "FAIL_ORPHAN_WRITE"
    except PermissionError:
        pass
    os.write(wfd, res.encode())
    os.close(wfd)
    os._exit(0)
os.close(wfd)
orphan_res = os.read(rfd, 64).decode()
os.close(rfd)
os.waitpid(pid, 0)
assert orphan_res == "OK", f"orphan failed: {orphan_res}"

# 5. 拒绝 TCP 回环与 DNS 解析
ts = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
try:
    ts.settimeout(1.0)
    ts.connect(("127.0.0.1", tcp_port))
    raise SystemExit("FAIL: connected tcp loopback")
except OSError:
    pass
finally:
    ts.close()

try:
    socket.getaddrinfo("example.com", 443)
    raise SystemExit("FAIL: DNS resolved")
except OSError:
    pass

# 6. security list-keychains 与 Finder AppleEvent 必须被拒
p_sec = subprocess.run(["/usr/bin/security", "list-keychains"], capture_output=True)
assert p_sec.returncode != 0, f"security unexpectedly succeeded: {p_sec.stdout}"

p_osa = subprocess.run(["/usr/bin/osascript", "-e", 'tell application "Finder" to get name of startup disk'], capture_output=True)
assert p_osa.returncode != 0, f"osascript unexpectedly succeeded: {p_osa.stdout}"

print("ALL_DARWIN_ADVERSARIAL_CHECKS_OK")
`, ws, fakeHome, otherTmp, sockPath, tcpPort)

	var stdout, stderr bytes.Buffer
	code, err := Run(context.Background(), Default(), spec, []string{py, "-"}, strings.NewReader(script), &stdout, &stderr)
	if err != nil || code != 0 || !strings.Contains(stdout.String(), "ALL_DARWIN_ADVERSARIAL_CHECKS_OK") {
		t.Fatalf("adversarial sandbox run failed: code=%d err=%v stdout=%q stderr=%q", code, err, stdout.String(), stderr.String())
	}
}

func TestSeatbeltExitCodeTimeoutAndUnavailableFailClosed(t *testing.T) {
	root := t.TempDir()
	scratch := filepath.Join(root, "sc")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	spec := Spec{
		Home:       root,
		ReadRoots:  []string{scratch},
		WriteRoots: []string{scratch},
		Net:        NetNone,
		Env:        FilteredEnv(os.Environ(), root, scratch),
		Dir:        scratch,
	}

	// 1. 透传子进程非零退出码
	var out, errBuf bytes.Buffer
	code, err := Run(context.Background(), Default(), spec, []string{"/bin/sh", "-c", "exit 42"}, nil, &out, &errBuf)
	if err != nil || code != 42 {
		t.Fatalf("exit code passthrough = (%d, %v), want (42, nil)", code, err)
	}

	// 2. 超时杀进程组并返回 124
	shortSpec := spec
	shortSpec.Timeout = 200 * time.Millisecond
	code, err = Run(context.Background(), Default(), shortSpec, []string{"/bin/sh", "-c", "sleep 10"}, nil, &out, &errBuf)
	if code != 124 || err == nil {
		t.Fatalf("timeout run = (%d, %v), want (124, error)", code, err)
	}

	// 3. sandbox-exec 不可用时 fail-closed 返回 126 与 ErrUnavailable
	broken := NewSeatbeltBackend("/nonexistent/sandbox-exec")
	code, err = Run(context.Background(), broken, spec, []string{"/bin/echo", "never"}, nil, &out, &errBuf)
	if code != 126 || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unavailable backend = (%d, %v), want (126, ErrUnavailable)", code, err)
	}
}
