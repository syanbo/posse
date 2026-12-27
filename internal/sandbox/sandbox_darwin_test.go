//go:build darwin

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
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

func TestSeatbeltEgressProxyCurlAndPythonDarwin(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}

	// 启动目标 HTTP 测试服务器 + 模拟上游代理（验证沙箱内无法直连上游代理，只能走 Posse EgressProxy）
	originLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer originLn.Close()
	go func() {
		for {
			c, err := originLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				buf := make([]byte, 4096)
				_, _ = conn.Read(buf)
				_, _ = conn.Write([]byte("HTTP/1.1 200 OK\r\nContent-Length: 10\r\nConnection: close\r\n\r\nEGRESS_OK\n"))
			}(c)
		}
	}()
	originAddr := originLn.Addr().String()

	// 模拟上游 HTTP 代理：仅把 CONNECT allowed.cdn:80 转发给 originLn
	upLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer upLn.Close()
	upPort := upLn.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := upLn.Accept()
			if err != nil {
				return
			}
			go func(cc net.Conn) {
				defer cc.Close()
				buf := make([]byte, 2048)
				n, err := cc.Read(buf)
				if err != nil {
					return
				}
				line := strings.SplitN(string(buf[:n]), "\r\n", 2)[0]
				if !strings.HasPrefix(line, "CONNECT allowed.cdn:80 ") {
					_, _ = cc.Write([]byte("HTTP/1.1 403 Forbidden\r\n\r\n"))
					return
				}
				up, err := net.Dial("tcp", originAddr)
				if err != nil {
					_, _ = cc.Write([]byte("HTTP/1.1 502 Bad Gateway\r\n\r\n"))
					return
				}
				defer up.Close()
				_, _ = cc.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
				done := make(chan struct{})
				go func() {
					_, _ = io.Copy(up, cc)
					close(done)
				}()
				_, _ = io.Copy(cc, up)
				<-done
			}(c)
		}
	}()

	eg, err := StartEgressProxy(EgressConfig{
		AllowedHosts:  []string{"allowed.cdn"},
		UpstreamProxy: fmt.Sprintf("http://127.0.0.1:%d", upPort),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eg.Close()

	root, err := os.MkdirTemp("/tmp", "posse-sbxeg-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	fakeHome := filepath.Join(root, "h")
	scratch := filepath.Join(root, "sc")
	_ = os.MkdirAll(fakeHome, 0o700)
	_ = os.MkdirAll(scratch, 0o700)

	spec := Spec{
		Home:       fakeHome,
		ReadRoots:  []string{scratch},
		WriteRoots: []string{scratch},
		DenyRead:   DefaultSensitiveDenyPaths(fakeHome),
		Net:        NetEgress,
		EgressPort: eg.Port(),
		Env:        FilteredEnvWithEgress(os.Environ(), fakeHome, scratch, eg.Port()),
		Dir:        scratch,
		Timeout:    15 * time.Second,
	}

	script := fmt.Sprintf(`
import os, socket, subprocess, urllib.request, urllib.error

# 1. 禁止直连上游代理端口（模拟 Surge 6152 跳板被内核封死）
s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
try:
    s.settimeout(1.0)
    s.connect(("127.0.0.1", %d))
    raise SystemExit("FAIL: directly connected upstream proxy!")
except OSError:
    pass
finally:
    s.close()

# 2. python urllib 经 Posse EgressProxy 访问白名单域名成功
with urllib.request.urlopen("http://allowed.cdn/test", timeout=5) as r:
    assert r.status == 200
    assert r.read().strip() == b"EGRESS_OK"

# 3. python urllib 访问非白名单域名返回 403
try:
    urllib.request.urlopen("http://evil.example.com/steal", timeout=5)
    raise SystemExit("FAIL: evil host succeeded")
except urllib.error.HTTPError as e:
    assert e.code == 403, f"want 403 got {e.code}"

# 4. macOS /usr/bin/curl 经 Posse EgressProxy 访问白名单域名成功且访问非法域名返回 403
p_ok = subprocess.run(["/usr/bin/curl", "-sS", "--max-time", "5", "http://allowed.cdn/test"], capture_output=True, text=True)
assert p_ok.returncode == 0 and p_ok.stdout.strip() == "EGRESS_OK", f"curl ok failed: rc={p_ok.returncode} out={p_ok.stdout!r} err={p_ok.stderr!r}"

p_bad = subprocess.run(["/usr/bin/curl", "-sS", "-o", "/dev/null", "-w", "%%{http_code}", "--max-time", "5", "http://evil.example.com/steal"], capture_output=True, text=True)
assert p_bad.stdout.strip() == "403", f"curl bad want 403 got rc={p_bad.returncode} out={p_bad.stdout!r} err={p_bad.stderr!r}"

# 5. security list-keychains 在 NetEgress 下依然被拒
assert subprocess.run(["/usr/bin/security", "list-keychains"], capture_output=True).returncode != 0

print("EGRESS_CURL_AND_PYTHON_OK")
`, upPort)

	var out, errBuf bytes.Buffer
	code, err := Run(context.Background(), Default(), spec, []string{py, "-"}, strings.NewReader(script), &out, &errBuf)
	if err != nil || code != 0 || !strings.Contains(out.String(), "EGRESS_CURL_AND_PYTHON_OK") {
		t.Fatalf("egress sandbox test failed: code=%d err=%v stdout=%q stderr=%q", code, err, out.String(), errBuf.String())
	}
}
