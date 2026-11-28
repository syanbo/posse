package remote

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"posse/internal/rpc"
)

func testMobilePubKey(fill byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

func TestDaemonSSHEnvRefreshesDeadAuthSockAndAppendsPath(t *testing.T) {
	liveMap := map[string]bool{
		"/tmp/live.sock": true,
		"/tmp/dead.sock": false,
	}
	alive := func(p string) bool { return liveMap[p] }
	fallback := func(context.Context) string { return "/tmp/live.sock" }

	// 僵死 SSH_AUTH_SOCK 应被替换为存活 socket，同时向 PATH 尾部补齐 Homebrew/local 路径
	env := buildDaemonSSHEnv(context.Background(), []string{
		"SSH_AUTH_SOCK=/tmp/dead.sock",
		"PATH=/usr/bin:/bin",
	}, alive, fallback)
	kv := map[string]string{}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		kv[k] = v
	}
	if kv["SSH_AUTH_SOCK"] != "/tmp/live.sock" {
		t.Fatalf("SSH_AUTH_SOCK = %q, want /tmp/live.sock", kv["SSH_AUTH_SOCK"])
	}
	if kv["PATH"] != "/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin" {
		t.Fatalf("PATH = %q", kv["PATH"])
	}

	// 已存活的 SSH_AUTH_SOCK 不应被覆盖，已有路径不重复追加
	env2 := buildDaemonSSHEnv(context.Background(), []string{
		"SSH_AUTH_SOCK=/tmp/live.sock",
		"PATH=/opt/homebrew/bin:/usr/bin:/usr/local/bin",
	}, alive, func(context.Context) string { return "/tmp/other.sock" })
	kv2 := map[string]string{}
	for _, e := range env2 {
		k, v, _ := strings.Cut(e, "=")
		kv2[k] = v
	}
	if kv2["SSH_AUTH_SOCK"] != "/tmp/live.sock" {
		t.Fatalf("live SSH_AUTH_SOCK was overwritten: %q", kv2["SSH_AUTH_SOCK"])
	}
	if kv2["PATH"] != "/opt/homebrew/bin:/usr/bin:/usr/local/bin" {
		t.Fatalf("PATH duplicated entries: %q", kv2["PATH"])
	}
}

func TestMobileKeysConnHashValidationAndBoundedLock(t *testing.T) {
	home := t.TempDir()
	h1, err := Put(home, Host{Name: "office", Target: "dev@office.local", Port: 22})
	if err != nil {
		t.Fatal(err)
	}
	h2, err := Put(home, Host{Name: "gpu", Target: "root@gpu.local"})
	if err != nil {
		t.Fatal(err)
	}

	pubOffice := testMobilePubKey(0x11)
	pubGPU := testMobilePubKey(0x22)
	pubOld := testMobilePubKey(0x33)

	// 非法公钥必须被拒绝落盘
	if err := SaveMobileKey(home, h1, "NOT_A_32_BYTE_KEY"); err == nil {
		t.Fatal("expected invalid public key rejected by SaveMobileKey")
	}
	if err := SaveMobileKey(home, h1, pubOffice); err != nil {
		t.Fatal(err)
	}
	if err := SaveMobileKey(home, h2, pubGPU); err != nil {
		t.Fatal(err)
	}

	fi, err := os.Stat(filepath.Join(home, "host-mobile-keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", fi.Mode().Perm())
	}

	keys := LoadMobileKeys(home, []Host{h1, h2})
	if keys[h1.ID] != pubOffice || keys[h2.ID] != pubGPU {
		t.Fatalf("unexpected keys: %+v", keys)
	}

	// 编辑 h1 改目标地址（保留相同 ID）：ConnHash 变化，旧映射必须立即失效防错连旧机
	h1Edited := h1
	h1Edited.Target = "dev@other-machine.local"
	if _, err := Put(home, h1Edited); err != nil {
		t.Fatal(err)
	}
	keysAfterEdit := LoadMobileKeys(home, []Host{h1Edited, h2})
	if keysAfterEdit[h1.ID] != "" {
		t.Fatalf("stale key survived target change: %+v", keysAfterEdit)
	}
	if keysAfterEdit[h2.ID] != pubGPU {
		t.Fatalf("unrelated host key lost: %+v", keysAfterEdit)
	}

	// 用已过期的旧快照 h1 调 SaveMobileKey 必须返回 ErrMobileKeyHostChanged 且不得写入脏映射
	if err := SaveMobileKey(home, h1, testMobilePubKey(0x44)); !errors.Is(err, ErrMobileKeyHostChanged) {
		t.Fatalf("expected ErrMobileKeyHostChanged on stale snapshot, got %v", err)
	}
	if got := LoadMobileKeys(home, []Host{h1Edited})[h1.ID]; got != "" {
		t.Fatalf("stale SaveMobileKey wrote mismatched entry: %q", got)
	}

	// PublicKeyFromOfferCode 解析合法 32 字节公钥并拒绝非法值
	rawValid, _ := json.Marshal(map[string]any{"v": 2, "publicKeyB64": pubOld})
	if got := PublicKeyFromOfferCode(base64.RawURLEncoding.EncodeToString(rawValid)); got != pubOld {
		t.Fatalf("PublicKeyFromOfferCode = %q, want %q", got, pubOld)
	}
	rawBad, _ := json.Marshal(map[string]any{"v": 2, "publicKeyB64": "TOO_SHORT"})
	if got := PublicKeyFromOfferCode(base64.RawURLEncoding.EncodeToString(rawBad)); got != "" {
		t.Fatalf("expected invalid publicKeyB64 rejected, got %q", got)
	}

	// 外部持锁时 SaveMobileKeyContext 必须按 ctx 超时返回而非永久阻塞
	lockFile, err := os.OpenFile(filepath.Join(home, "host-mobile-keys.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lockFile.Close()
	if err := unix.Flock(int(lockFile.Fd()), unix.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	defer unix.Flock(int(lockFile.Fd()), unix.LOCK_UN)

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if err := SaveMobileKeyContext(ctx, home, h2, pubGPU); err == nil {
		t.Fatal("expected SaveMobileKeyContext to time out while lock is held")
	}
}

func TestDisableAutoUpgradeBlocksMaybeUpgradeHeadlessLocked(t *testing.T) {
	s := &Session{
		Info: rpc.RemoteInfo{
			Platform: "linux",
			Arch:     "amd64",
			Edition:  "headless",
			Managed:  true,
			Version:  "0.0.1",
		},
	}
	opts := Options{
		AutoInstall:        true,
		DisableAutoUpgrade: true,
		ServerArchive:      "/nonexistent/should-not-be-resolved.tar.gz",
	}
	if err := s.maybeUpgradeHeadlessLocked(context.Background(), Host{ID: "h1", Target: "u@h1"}, opts); err != nil {
		t.Fatalf("DisableAutoUpgrade should short-circuit maybeUpgradeHeadlessLocked, got err: %v", err)
	}
	if !s.lastUpgradeCheck.IsZero() {
		t.Fatal("DisableAutoUpgrade should return before updating lastUpgradeCheck")
	}
}

func TestOpenMasterReapsProxyChildOnEarlyExit(t *testing.T) {
	if _, err := os.Stat("/usr/bin/ssh"); err != nil {
		t.Skip("/usr/bin/ssh unavailable")
	}
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "child.pid")
	proxyScript := filepath.Join(dir, "proxy.sh")
	script := fmt.Sprintf("#!/bin/sh\nsleep 30 &\necho $! > %s\nexit 1\n", shellQuote(pidFile))
	if err := os.WriteFile(proxyScript, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	sshCfg := filepath.Join(dir, "ssh_config")
	cfgText := fmt.Sprintf("Host proxy-exit-test\n HostName 127.0.0.1\n ProxyCommand %s\n", proxyScript)
	if err := os.WriteFile(sshCfg, []byte(cfgText), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := openMaster(ctx, Host{Name: "proxy-exit-test", Target: "proxy-exit-test"}, Options{config: sshCfg})
	if err == nil {
		t.Fatal("expected openMaster to fail when ProxyCommand exits 1")
	}

	rawPid, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("proxy child pid file missing: %v", err)
	}
	childPid, err := strconv.Atoi(strings.TrimSpace(string(rawPid)))
	if err != nil || childPid <= 0 {
		t.Fatalf("invalid child pid %q: %v", string(rawPid), err)
	}
	t.Cleanup(func() { _ = syscall.Kill(childPid, syscall.SIGKILL) })

	// 等待内核处理完 SIGKILL 回收进程组
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(childPid, 0); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("ProxyCommand child process %d survived ssh master early exit", childPid)
}
