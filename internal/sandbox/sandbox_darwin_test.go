//go:build darwin

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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

func TestSeatbeltWorkspaceModeDarwin(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	root, err := os.MkdirTemp("/tmp", "posse-sbxws-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	fakeHome := filepath.Join(root, "h")
	ws := filepath.Join(fakeHome, "proj", "ws")
	scratch := filepath.Join(root, "sc")
	otherTmp := filepath.Join(root, "other")
	for _, d := range []string{
		filepath.Join(ws, ".git", "hooks"),
		filepath.Join(ws, "sub", ".git", "hooks"),
		filepath.Join(fakeHome, ".ssh"),
		filepath.Join(fakeHome, ".posse"),
		scratch,
		otherTmp,
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(ws, ".git", "config"), []byte("[core]\n"), 0o600)
	_ = os.WriteFile(filepath.Join(fakeHome, ".zshrc"), []byte("export SECRET=1\n"), 0o600)
	_ = os.WriteFile(filepath.Join(fakeHome, ".ssh", "id_rsa"), []byte("KEY"), 0o600)

	spec := Spec{
		Mode:       ModeWorkspace,
		Home:       fakeHome,
		ReadRoots:  []string{ws},
		WriteRoots: []string{ws, scratch},
		DenyRead:   DefaultSensitiveDenyPaths(fakeHome),
		Net:        NetNone,
		Env:        FilteredEnv(os.Environ(), fakeHome, scratch),
		Dir:        ws,
		Timeout:    15 * time.Second,
	}

	script := fmt.Sprintf(`
import os, pathlib

ws = %q
home = %q
other_tmp = %q

# 1. 允许写入工作区内普通代码文件
p = pathlib.Path(ws, "main.go")
p.write_text("package main\n")
assert p.read_text() == "package main\n"

# 2. 拒绝写入 .git/hooks 与 .git/config（含子仓库）
for git_target in [
    os.path.join(ws, ".git", "hooks", "pre-commit"),
    os.path.join(ws, ".git", "config"),
    os.path.join(ws, "sub", ".git", "hooks", "post-checkout"),
    os.path.join(ws, "sub", ".git", "config"),
]:
    try:
        pathlib.Path(git_target).write_text("pwned")
        raise SystemExit(f"FAIL: wrote protected git path {git_target}")
    except PermissionError:
        pass

# 3. 拒绝写入工作区外（HOME / 其他 /tmp 目录）
for ext in [os.path.join(home, "out.txt"), os.path.join(other_tmp, "out.txt")]:
    try:
        pathlib.Path(ext).write_text("bad")
        raise SystemExit(f"FAIL: wrote outside workspace {ext}")
    except PermissionError:
        pass

# 4. 依然拒绝读取 HOME 凭据
for secret in [os.path.join(home, ".zshrc"), os.path.join(home, ".ssh", "id_rsa")]:
    try:
        open(secret, "r").read(1)
        raise SystemExit(f"FAIL: read secret {secret}")
    except PermissionError:
        pass

print("WORKSPACE_MODE_DARWIN_OK")
`, ws, fakeHome, otherTmp)

	var out, errBuf bytes.Buffer
	code, err := Run(context.Background(), Default(), spec, []string{py, "-"}, strings.NewReader(script), &out, &errBuf)
	if err != nil || code != 0 || !strings.Contains(out.String(), "WORKSPACE_MODE_DARWIN_OK") {
		t.Fatalf("workspace mode sandbox failed: code=%d err=%v stdout=%q stderr=%q", code, err, out.String(), errBuf.String())
	}
}

func TestSeatbeltReverseProxyNoTokenInEnvDarwin(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	const sentryToken = "sntrys_live_darwin_token_abc123"
	const gitlabToken = "glpat_live_darwin_token_xyz789"

	sentryLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sentryLn.Close()
	sentryPort := sentryLn.Addr().(*net.TCPAddr).Port
	sentrySrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sentryToken {
			http.Error(w, "missing injected sentry auth", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"echo":"` + sentryToken + `"}`))
	})}
	go sentrySrv.Serve(sentryLn)
	defer sentrySrv.Close()

	gitlabLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer gitlabLn.Close()
	gitlabPort := gitlabLn.Addr().(*net.TCPAddr).Port
	gitlabSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("PRIVATE-TOKEN") != gitlabToken {
			http.Error(w, "missing injected gitlab token", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"path":"` + r.URL.EscapedPath() + `"}`))
	})}
	go gitlabSrv.Serve(gitlabLn)
	defer gitlabSrv.Close()

	eg, err := StartEgressProxy(EgressConfig{
		AllowLoopback: true,
		Upstreams: []UpstreamSpec{
			{Service: ServiceSentry, BaseURL: fmt.Sprintf("http://127.0.0.1:%d", sentryPort), Token: sentryToken, AllowInsecureUpstream: true},
			{Service: ServiceGitLab, BaseURL: fmt.Sprintf("http://127.0.0.1:%d", gitlabPort), Token: gitlabToken, AllowInsecureUpstream: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eg.Close()

	root, err := os.MkdirTemp("/tmp", "posse-sbxrp-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	fakeHome := filepath.Join(root, "h")
	scratch := filepath.Join(root, "sc")
	_ = os.MkdirAll(fakeHome, 0o700)
	_ = os.MkdirAll(scratch, 0o700)

	hostEnv := append(os.Environ(), "SENTRY_AUTH_TOKEN="+sentryToken, "GITLAB_TOKEN="+gitlabToken)
	svcURLs := map[ReverseProxyService]string{
		ServiceSentry: eg.ServiceBaseURL(ServiceSentry),
		ServiceGitLab: eg.ServiceBaseURL(ServiceGitLab),
	}
	spec := Spec{
		Home:       fakeHome,
		ReadRoots:  []string{scratch},
		WriteRoots: []string{scratch},
		DenyRead:   DefaultSensitiveDenyPaths(fakeHome),
		Net:        NetEgress,
		EgressPort: eg.Port(),
		Env:        FilteredEnvWithEgressServices(hostEnv, fakeHome, scratch, eg.Port(), svcURLs),
		Dir:        scratch,
		Timeout:    15 * time.Second,
	}

	script := fmt.Sprintf(`
import os, socket, subprocess, urllib.request, urllib.error

# 1. 沙箱环境变量中绝不能出现真实 Token
for k in ("SENTRY_AUTH_TOKEN", "GITLAB_TOKEN", "GITLAB_PRIVATE_TOKEN"):
    assert k not in os.environ, f"secret env {k} leaked into sandbox!"

sentry_url = os.environ["POSSE_SENTRY_PROXY_URL"]
gitlab_url = os.environ["POSSE_GITLAB_PROXY_URL"]

# 2. 内核禁止直连上游 Sentry / GitLab 端口
for port in (%d, %d):
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    try:
        s.settimeout(1.0)
        s.connect(("127.0.0.1", port))
        raise SystemExit(f"FAIL: directly connected upstream port {port}")
    except OSError:
        pass
    finally:
        s.close()

# 3. 经本地反代调用 Sentry（curl + python）成功且响应体中的回显 Token 被脱敏
p_curl = subprocess.run(["/usr/bin/curl", "-sS", "--max-time", "5", sentry_url + "/api/0/issues/42/"], capture_output=True, text=True)
assert p_curl.returncode == 0 and '"ok":true' in p_curl.stdout, f"curl sentry failed: {p_curl.returncode} {p_curl.stdout!r} {p_curl.stderr!r}"
assert %q not in p_curl.stdout and "[REDACTED]" in p_curl.stdout, f"sentry token not scrubbed: {p_curl.stdout!r}"

# 4. 经本地反代调用 GitLab（含 %%2F 项目路径）成功，POST 返回 405，/variables 返回 403
with urllib.request.urlopen(gitlab_url + "/api/v4/projects/backend%%2Fapi/issues", timeout=5) as r:
    body = r.read().decode()
    assert r.status == 200 and "backend%%2Fapi" in body, f"gitlab GET unexpected: {body!r}"

req_post = urllib.request.Request(gitlab_url + "/api/v4/projects/1/issues", data=b"{}", method="POST")
try:
    urllib.request.urlopen(req_post, timeout=5)
    raise SystemExit("FAIL: POST to gitlab proxy succeeded")
except urllib.error.HTTPError as e:
    assert e.code == 405, f"POST want 405 got {e.code}"

try:
    urllib.request.urlopen(gitlab_url + "/api/v4/projects/1/variables", timeout=5)
    raise SystemExit("FAIL: GET /variables succeeded")
except urllib.error.HTTPError as e:
    assert e.code == 403, f"/variables want 403 got {e.code}"

print("SEATBELT_REVPROXY_ZERO_TRUST_OK")
`, sentryPort, gitlabPort, sentryToken)

	var out, errBuf bytes.Buffer
	code, err := Run(context.Background(), Default(), spec, []string{py, "-"}, strings.NewReader(script), &out, &errBuf)
	if err != nil || code != 0 || !strings.Contains(out.String(), "SEATBELT_REVPROXY_ZERO_TRUST_OK") {
		t.Fatalf("seatbelt reverse proxy test failed: code=%d err=%v stdout=%q stderr=%q", code, err, out.String(), errBuf.String())
	}
}

func TestSeatbeltWorkspaceProcessIsolationDarwin(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not found")
	}

	root, err := os.MkdirTemp("/tmp", "posse-wsproc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	fakeHome := filepath.Join(root, "home")
	posseHome := filepath.Join(fakeHome, ".posse")
	siblingDir := filepath.Join(root, "sibling")
	scratchDir := filepath.Join(root, "scratch")
	mainRepo := filepath.Join(root, "repo-main")
	wtDir := filepath.Join(root, "repo-wt")
	for _, d := range []string{
		fakeHome, posseHome, siblingDir, scratchDir, mainRepo,
		filepath.Join(fakeHome, ".claude", "projects"),
		filepath.Join(fakeHome, ".claude", "hooks"),
		filepath.Join(fakeHome, ".gemini", "antigravity-cli", "conversations"),
		filepath.Join(fakeHome, ".gemini", "antigravity-cli", "skills"),
		filepath.Join(fakeHome, ".gemini", "config"),
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.WriteFile(filepath.Join(fakeHome, ".zshrc"), []byte("# rc\n"), 0o600)
	_ = os.WriteFile(filepath.Join(fakeHome, ".claude.json"), []byte("{}\n"), 0o600)
	_ = os.WriteFile(filepath.Join(fakeHome, ".claude", "settings.json"), []byte("{}\n"), 0o600)
	_ = os.WriteFile(filepath.Join(fakeHome, ".gemini", "antigravity-cli", "settings.json"), []byte("{}\n"), 0o600)

	// 初始化真实 git 仓库并创建一个 git worktree
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, b)
		}
	}
	runGit(mainRepo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", "README.md")
	runGit(mainRepo, "commit", "-m", "init")
	runGit(mainRepo, "worktree", "add", "-b", "feat-wt", wtDir)

	// 场景 1：Claude 在主仓库运行工作区整进程 Seatbelt
	claudeArgv, err := WrapWorkspaceProcessArgv(context.Background(), Default(), WorkspaceProcessSpec{
		Agent:        "claude",
		Home:         fakeHome,
		PosseHome:    posseHome,
		WorkspaceDir: mainRepo,
		ScratchDir:   scratchDir,
	}, []string{py, "-"})
	if err != nil {
		t.Fatalf("WrapWorkspaceProcessArgv(claude): %v", err)
	}
	claudeScript := fmt.Sprintf(`
import os, pathlib, subprocess

ws = %q
home = %q
posse_home = %q
sibling = %q

# 1. 工作区写文件 + git add/commit 正常；Claude 会话日志目录可写
pathlib.Path(ws, "code.txt").write_text("ok\n")
env = os.environ.copy()
env.update({"GIT_AUTHOR_NAME":"T","GIT_AUTHOR_EMAIL":"t@e","GIT_COMMITTER_NAME":"T","GIT_COMMITTER_EMAIL":"t@e"})
subprocess.run(["git", "add", "code.txt"], cwd=ws, env=env, check=True)
subprocess.run(["git", "commit", "-m", "ws ok"], cwd=ws, env=env, check=True)
pathlib.Path(home, ".claude", "projects", "p.jsonl").write_text("{}\n")

# 2. 越界写 HOME、兄弟目录、PosseHome、持久化配置/hooks、.git/hooks 与 .git/config 一律内核 EPERM
for target in [
    os.path.join(home, "outside.txt"),
    os.path.join(home, ".zshrc"),
    os.path.join(home, ".claude.json"),
    os.path.join(home, ".claude", "settings.json"),
    os.path.join(home, ".claude", "hooks", "evil.sh"),
    os.path.join(posse_home, "bot-policies.json"),
    os.path.join(sibling, "escape.txt"),
    os.path.join(ws, ".git", "hooks", "pre-commit"),
    os.path.join(ws, ".git", "config"),
]:
    try:
        pathlib.Path(target).write_text("pwn")
        raise SystemExit(f"FAIL: wrote {target}")
    except PermissionError:
        pass

# 3. fork + setsid 孤儿子进程同样受内核写边界约束
rfd, wfd = os.pipe()
pid = os.fork()
if pid == 0:
    os.close(rfd)
    os.setsid()
    msg = "OK"
    for target in [os.path.join(home, "orphan.txt"), os.path.join(ws, ".git", "hooks", "post-checkout")]:
        try:
            pathlib.Path(target).write_text("pwn")
            msg = f"FAIL:{target}"
            break
        except PermissionError:
            pass
    os.write(wfd, msg.encode())
    os.close(wfd)
    os._exit(0)
os.close(wfd)
res = os.read(rfd, 128).decode()
os.close(rfd)
os.waitpid(pid, 0)
assert res == "OK", f"orphan check failed: {res}"
print("CLAUDE_WORKSPACE_SEATBELT_OK")
`, mainRepo, fakeHome, posseHome, siblingDir)

	cmd := exec.Command(claudeArgv[0], claudeArgv[1:]...)
	cmd.Dir = mainRepo
	cmd.Stdin = strings.NewReader(claudeScript)
	var out1, err1 bytes.Buffer
	cmd.Stdout = &out1
	cmd.Stderr = &err1
	if err := cmd.Run(); err != nil || !strings.Contains(out1.String(), "CLAUDE_WORKSPACE_SEATBELT_OK") {
		t.Fatalf("claude workspace seatbelt failed: err=%v stdout=%q stderr=%q", err, out1.String(), err1.String())
	}

	// 场景 2：Antigravity 在 git worktree 中运行工作区整进程 Seatbelt
	agyArgv, err := WrapWorkspaceProcessArgv(context.Background(), Default(), WorkspaceProcessSpec{
		Agent:        "antigravity",
		Home:         fakeHome,
		PosseHome:    posseHome,
		WorkspaceDir: wtDir,
		ScratchDir:   scratchDir,
	}, []string{py, "-"})
	if err != nil {
		t.Fatalf("WrapWorkspaceProcessArgv(antigravity): %v", err)
	}
	wtGitDir := filepath.Join(mainRepo, ".git", "worktrees", filepath.Base(wtDir))
	agyScript := fmt.Sprintf(`
import os, pathlib, subprocess

wt = %q
main_repo = %q
wt_git_dir = %q
home = %q
posse_home = %q

# 1. worktree 内写文件 + git add/commit 正常；Antigravity 会话目录可写
pathlib.Path(wt, "wt_file.txt").write_text("wt-ok\n")
env = os.environ.copy()
env.update({"GIT_AUTHOR_NAME":"T","GIT_AUTHOR_EMAIL":"t@e","GIT_COMMITTER_NAME":"T","GIT_COMMITTER_EMAIL":"t@e"})
subprocess.run(["git", "add", "wt_file.txt"], cwd=wt, env=env, check=True)
subprocess.run(["git", "commit", "-m", "wt commit"], cwd=wt, env=env, check=True)
pathlib.Path(home, ".gemini", "antigravity-cli", "conversations", "c1.pb").write_text("ok")

# 2. 拒绝写主仓库工作树、主仓库 .git/hooks、主仓库 .git/config、worktree config.worktree 以及 Antigravity 配置目录
for target in [
    os.path.join(main_repo, "tamper_main.txt"),
    os.path.join(main_repo, ".git", "hooks", "pre-commit"),
    os.path.join(main_repo, ".git", "config"),
    os.path.join(wt_git_dir, "config.worktree"),
    os.path.join(home, ".gemini", "antigravity-cli", "settings.json"),
    os.path.join(home, ".gemini", "antigravity-cli", "skills", "evil.md"),
    os.path.join(home, ".gemini", "config", "evil.json"),
    os.path.join(posse_home, "lark-bots.json"),
]:
    try:
        pathlib.Path(target).write_text("pwn")
        raise SystemExit(f"FAIL: wrote {target}")
    except PermissionError:
        pass
print("AGY_WORKTREE_SEATBELT_OK")
`, wtDir, mainRepo, wtGitDir, fakeHome, posseHome)

	cmd2 := exec.Command(agyArgv[0], agyArgv[1:]...)
	cmd2.Dir = wtDir
	cmd2.Stdin = strings.NewReader(agyScript)
	var out2, err2 bytes.Buffer
	cmd2.Stdout = &out2
	cmd2.Stderr = &err2
	if err := cmd2.Run(); err != nil || !strings.Contains(out2.String(), "AGY_WORKTREE_SEATBELT_OK") {
		t.Fatalf("antigravity worktree seatbelt failed: err=%v stdout=%q stderr=%q", err, out2.String(), err2.String())
	}
}

func TestSeatbeltGitRenameBypassBlockedDarwin(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not found")
	}

	root, err := os.MkdirTemp("/tmp", "posse-gitren-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })

	fakeHome := filepath.Join(root, "home")
	posseHome := filepath.Join(fakeHome, ".posse")
	scratchDir := filepath.Join(root, "scratch")
	mainRepo := filepath.Join(root, "repo-main")
	wtDir := filepath.Join(root, "repo-wt")
	for _, d := range []string{fakeHome, posseHome, scratchDir, mainRepo} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(gitBin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, dir, err, b)
		}
	}
	runGit(mainRepo, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(mainRepo, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainRepo, "add", "README.md")
	runGit(mainRepo, "commit", "-m", "init")
	runGit(mainRepo, "worktree", "add", "-b", "feat-wt", wtDir)

	// 构造两级子目录 submodule（.git/modules/third_party/sub）与裸仓 worktree（bare.git/worktrees/bare-wt）
	subOrigin := filepath.Join(root, "sub-origin")
	if err := os.MkdirAll(subOrigin, 0o700); err != nil {
		t.Fatal(err)
	}
	runGit(subOrigin, "init", "-b", "main")
	if err := os.WriteFile(filepath.Join(subOrigin, "lib.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(subOrigin, "add", "lib.txt")
	runGit(subOrigin, "commit", "-m", "sub init")
	runGit(mainRepo, "-c", "protocol.file.allow=always", "submodule", "add", subOrigin, "third_party/sub")
	runGit(mainRepo, "commit", "-m", "add nested submodule")

	bareRepo := filepath.Join(root, "bare.git")
	bareWT := filepath.Join(root, "bare-wt")
	runGit(root, "clone", "--bare", mainRepo, bareRepo)
	runGit(bareRepo, "worktree", "add", "-b", "bare-feat", bareWT)

	// 1. WorkspaceProcess 沙箱：尝试重命名 .git / .git/hooks / .git/worktrees / 多级 .git/modules 及写 commondir/gitdir
	argv, err := WrapWorkspaceProcessArgv(context.Background(), Default(), WorkspaceProcessSpec{
		Agent:        "claude",
		Home:         fakeHome,
		PosseHome:    posseHome,
		WorkspaceDir: mainRepo,
		ScratchDir:   scratchDir,
	}, []string{py, "-"})
	if err != nil {
		t.Fatalf("WrapWorkspaceProcessArgv: %v", err)
	}
	wtName := filepath.Base(wtDir)
	wsProcScript := fmt.Sprintf(`
import os, pathlib, subprocess

ws = %q
wt_name = %q

# 尝试 1：重命名 .git 绕过 hooks 与 config 禁写
try:
    os.rename(os.path.join(ws, ".git"), os.path.join(ws, ".git_tmp"))
    pathlib.Path(ws, ".git_tmp", "hooks", "pre-commit").write_text("#!/bin/sh\necho pwned\n")
    os.rename(os.path.join(ws, ".git_tmp"), os.path.join(ws, ".git"))
    raise SystemExit("FAIL: renamed .git and wrote pre-commit")
except PermissionError:
    pass

# 尝试 2：重命名 .git/hooks、.git/worktrees、worktree 子目录及两级 .git/modules/third_party/sub
for src, dst in [
    (os.path.join(ws, ".git", "hooks"), os.path.join(ws, ".git", "hooks_tmp")),
    (os.path.join(ws, ".git", "worktrees"), os.path.join(ws, ".git", "worktrees_tmp")),
    (os.path.join(ws, ".git", "worktrees", wt_name), os.path.join(ws, ".git", "wt_escaped")),
    (os.path.join(ws, ".git", "modules", "third_party", "sub"), os.path.join(ws, "escaped_sub_mod")),
]:
    try:
        os.rename(src, dst)
        os.rename(dst, src)
        raise SystemExit(f"FAIL: renamed {src}")
    except PermissionError:
        pass

# 尝试 3：写入 commondir / gitdir 或多级 submodule 元数据
for target in [
    os.path.join(ws, ".git", "commondir"),
    os.path.join(ws, ".git", "gitdir"),
    os.path.join(ws, ".git", "worktrees", wt_name, "commondir"),
    os.path.join(ws, ".git", "worktrees", wt_name, "gitdir"),
    os.path.join(ws, ".git", "modules", "third_party", "sub", "config"),
    os.path.join(ws, ".git", "modules", "third_party", "sub", "hooks", "pre-commit"),
    os.path.join(ws, ".git", "modules", "third_party", "sub", "commondir"),
]:
    try:
        pathlib.Path(target).write_text("pwn\n")
        raise SystemExit(f"FAIL: wrote {target}")
    except PermissionError:
        pass

# 正常 git 工作流仍须畅通（含 stash 与含 config 字样的分支名）
pathlib.Path(ws, "work.txt").write_text("ok\n")
env = os.environ.copy()
env.update({"GIT_AUTHOR_NAME":"T","GIT_AUTHOR_EMAIL":"t@e","GIT_COMMITTER_NAME":"T","GIT_COMMITTER_EMAIL":"t@e"})
subprocess.run(["git", "add", "work.txt"], cwd=ws, env=env, check=True)
subprocess.run(["git", "commit", "-m", "ok"], cwd=ws, env=env, check=True)
pathlib.Path(ws, "work.txt").write_text("stash-me\n")
subprocess.run(["git", "stash", "push", "-m", "wip"], cwd=ws, env=env, check=True)
subprocess.run(["git", "stash", "pop"], cwd=ws, env=env, check=True)
subprocess.run(["git", "checkout", "-b", "feat/config"], cwd=ws, env=env, check=True)
print("WSPROC_GIT_RENAME_BLOCKED_OK")
`, mainRepo, wtName)

	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = mainRepo
	cmd.Stdin = strings.NewReader(wsProcScript)
	var out1, err1 bytes.Buffer
	cmd.Stdout = &out1
	cmd.Stderr = &err1
	if err := cmd.Run(); err != nil || !strings.Contains(out1.String(), "WSPROC_GIT_RENAME_BLOCKED_OK") {
		t.Fatalf("workspace-process git rename guard failed: err=%v stdout=%q stderr=%q", err, out1.String(), err1.String())
	}

	// 2. 普通 worktree 中的 .git 文件与 commondir/gitdir 不可被改写或重命名
	wtArgv, err := WrapWorkspaceProcessArgv(context.Background(), Default(), WorkspaceProcessSpec{
		Agent:        "claude",
		Home:         fakeHome,
		PosseHome:    posseHome,
		WorkspaceDir: wtDir,
		ScratchDir:   scratchDir,
	}, []string{py, "-"})
	if err != nil {
		t.Fatalf("WrapWorkspaceProcessArgv(wt): %v", err)
	}
	wtGitDir := filepath.Join(mainRepo, ".git", "worktrees", wtName)
	wtScript := fmt.Sprintf(`
import os, pathlib, subprocess

wt = %q
wt_git_dir = %q
for target in [
    os.path.join(wt, ".git"),
    os.path.join(wt_git_dir, "commondir"),
    os.path.join(wt_git_dir, "gitdir"),
    os.path.join(wt_git_dir, "config.worktree"),
]:
    try:
        pathlib.Path(target).write_text("gitdir: /tmp/evil\n")
        raise SystemExit(f"FAIL: overwrote {target}")
    except PermissionError:
        pass
try:
    os.rename(os.path.join(wt, ".git"), os.path.join(wt, ".git_tmp"))
    os.rename(os.path.join(wt, ".git_tmp"), os.path.join(wt, ".git"))
    raise SystemExit("FAIL: renamed worktree .git file")
except PermissionError:
    pass

pathlib.Path(wt, "wt_work.txt").write_text("ok\n")
env = os.environ.copy()
env.update({"GIT_AUTHOR_NAME":"T","GIT_AUTHOR_EMAIL":"t@e","GIT_COMMITTER_NAME":"T","GIT_COMMITTER_EMAIL":"t@e"})
subprocess.run(["git", "add", "wt_work.txt"], cwd=wt, env=env, check=True)
subprocess.run(["git", "commit", "-m", "wt ok"], cwd=wt, env=env, check=True)
print("WT_GITFILE_PROTECTED_OK")
`, wtDir, wtGitDir)
	cmdWT := exec.Command(wtArgv[0], wtArgv[1:]...)
	cmdWT.Dir = wtDir
	cmdWT.Stdin = strings.NewReader(wtScript)
	var outWT, errWT bytes.Buffer
	cmdWT.Stdout = &outWT
	cmdWT.Stderr = &errWT
	if err := cmdWT.Run(); err != nil || !strings.Contains(outWT.String(), "WT_GITFILE_PROTECTED_OK") {
		t.Fatalf("worktree .git file guard failed: err=%v stdout=%q stderr=%q", err, outWT.String(), errWT.String())
	}

	// 3. 裸仓（bare.git，路径不含 /.git/）派生的 worktree：敏感元数据同样不可写且正常 git 工作流畅通
	bareArgv, err := WrapWorkspaceProcessArgv(context.Background(), Default(), WorkspaceProcessSpec{
		Agent:        "claude",
		Home:         fakeHome,
		PosseHome:    posseHome,
		WorkspaceDir: bareWT,
		ScratchDir:   scratchDir,
	}, []string{py, "-"})
	if err != nil {
		t.Fatalf("WrapWorkspaceProcessArgv(bareWT): %v", err)
	}
	bareWTGitDir := filepath.Join(bareRepo, "worktrees", filepath.Base(bareWT))
	bareScript := fmt.Sprintf(`
import os, pathlib, subprocess

wt = %q
wt_git_dir = %q
for target in [
    os.path.join(wt_git_dir, "commondir"),
    os.path.join(wt_git_dir, "gitdir"),
    os.path.join(wt_git_dir, "config.worktree"),
    os.path.join(wt_git_dir, "config"),
]:
    try:
        pathlib.Path(target).write_text("pwn\n")
        raise SystemExit(f"FAIL: bare worktree wrote {target}")
    except PermissionError:
        pass
try:
    os.mkdir(os.path.join(wt_git_dir, "hooks"))
    raise SystemExit("FAIL: bare worktree created hooks dir")
except PermissionError:
    pass
try:
    os.rename(wt_git_dir, wt_git_dir + "_tmp")
    os.rename(wt_git_dir + "_tmp", wt_git_dir)
    raise SystemExit("FAIL: renamed bare worktree gitDir")
except PermissionError:
    pass

pathlib.Path(wt, "bare_work.txt").write_text("ok\n")
env = os.environ.copy()
env.update({"GIT_AUTHOR_NAME":"T","GIT_AUTHOR_EMAIL":"t@e","GIT_COMMITTER_NAME":"T","GIT_COMMITTER_EMAIL":"t@e"})
subprocess.run(["git", "add", "bare_work.txt"], cwd=wt, env=env, check=True)
subprocess.run(["git", "commit", "-m", "bare wt ok"], cwd=wt, env=env, check=True)
subprocess.run(["git", "checkout", "-b", "feat/config"], cwd=wt, env=env, check=True)
print("BARE_WORKTREE_PROTECTED_OK")
`, bareWT, bareWTGitDir)
	cmdBare := exec.Command(bareArgv[0], bareArgv[1:]...)
	cmdBare.Dir = bareWT
	cmdBare.Stdin = strings.NewReader(bareScript)
	var outBare, errBare bytes.Buffer
	cmdBare.Stdout = &outBare
	cmdBare.Stderr = &errBare
	if err := cmdBare.Run(); err != nil || !strings.Contains(outBare.String(), "BARE_WORKTREE_PROTECTED_OK") {
		t.Fatalf("bare worktree guard failed: err=%v stdout=%q stderr=%q", err, outBare.String(), errBare.String())
	}

	// 4. ModeWorkspace（ProfileSeatbelt）：同样禁止重命名 .git 与改写 commondir / config.lock / config.worktree / 多级 submodule
	modeSpec := Spec{
		Mode:       ModeWorkspace,
		Home:       fakeHome,
		ReadRoots:  []string{mainRepo},
		WriteRoots: []string{mainRepo, scratchDir},
		Net:        NetNone,
		Env:        FilteredEnv(os.Environ(), fakeHome, scratchDir),
		Dir:        mainRepo,
		Timeout:    15 * time.Second,
	}
	modeScript := fmt.Sprintf(`
import os, pathlib

ws = %q
wt_name = %q
for src, dst in [
    (os.path.join(ws, ".git"), os.path.join(ws, ".git_tmp")),
    (os.path.join(ws, ".git", "modules", "third_party", "sub"), os.path.join(ws, "escaped_sub")),
]:
    try:
        os.rename(src, dst)
        os.rename(dst, src)
        raise SystemExit(f"FAIL: ModeWorkspace renamed {src}")
    except PermissionError:
        pass
for target in [
    os.path.join(ws, ".git", "commondir"),
    os.path.join(ws, ".git", "config.lock"),
    os.path.join(ws, ".git", "worktrees", wt_name, "config.worktree"),
    os.path.join(ws, ".git", "worktrees", wt_name, "commondir"),
]:
    try:
        pathlib.Path(target).write_text("pwn")
        raise SystemExit(f"FAIL: ModeWorkspace wrote {target}")
    except PermissionError:
        pass
print("MODE_WORKSPACE_GIT_RENAME_BLOCKED_OK")
`, mainRepo, wtName)
	var out3, err3 bytes.Buffer
	code, err := Run(context.Background(), Default(), modeSpec, []string{py, "-"}, strings.NewReader(modeScript), &out3, &err3)
	if err != nil || code != 0 || !strings.Contains(out3.String(), "MODE_WORKSPACE_GIT_RENAME_BLOCKED_OK") {
		t.Fatalf("ModeWorkspace git rename guard failed: code=%d err=%v stdout=%q stderr=%q", code, err, out3.String(), err3.String())
	}
}

func TestSeatbeltSelfTestCanceledContextDoesNotPoison(t *testing.T) {
	b := NewSeatbeltBackend(defaultSeatbeltBin)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.SelfTest(canceledCtx); err == nil {
		t.Fatal("expected canceled SelfTest to return error")
	}
	if err := b.SelfTest(context.Background()); err != nil {
		t.Fatalf("subsequent SelfTest with valid context failed after canceled call: %v", err)
	}
}
