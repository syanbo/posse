package remote

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// DaemonSSHEnv 为常驻进程发起的 SSH 构造子进程环境：
// 1. 若继承的 SSH_AUTH_SOCK 缺失或已僵死，在 macOS 尝试通过 launchctl 取当前 Aqua 域存活的 SSH_AUTH_SOCK；
// 2. 向 PATH 尾部追加常见工具目录（/opt/homebrew/bin、/usr/local/bin），兼容 Finder 启动下 ProxyCommand 找工具。
func DaemonSSHEnv(ctx context.Context) []string {
	return buildDaemonSSHEnv(ctx, os.Environ(), unixSocketAlive, launchctlSSHAuthSock)
}

func buildDaemonSSHEnv(ctx context.Context, base []string, alive func(string) bool, fallbackSock func(context.Context) string) []string {
	env := make([]string, 0, len(base)+2)
	var curSock, curPath string
	pathIdx, sockIdx := -1, -1
	for _, kv := range base {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch k {
		case "SSH_AUTH_SOCK":
			curSock = v
			sockIdx = len(env)
		case "PATH":
			curPath = v
			pathIdx = len(env)
		}
		env = append(env, kv)
	}

	if (curSock == "" || !alive(curSock)) && fallbackSock != nil {
		if fresh := strings.TrimSpace(fallbackSock(ctx)); fresh != "" && alive(fresh) {
			if sockIdx >= 0 {
				env[sockIdx] = "SSH_AUTH_SOCK=" + fresh
			} else {
				env = append(env, "SSH_AUTH_SOCK="+fresh)
			}
		}
	}

	extra := []string{"/opt/homebrew/bin", "/usr/local/bin"}
	parts := filepath.SplitList(curPath)
	changed := false
	for _, dir := range extra {
		if !slices.Contains(parts, dir) {
			parts = append(parts, dir)
			changed = true
		}
	}
	if changed || pathIdx < 0 {
		joined := strings.Join(parts, string(os.PathListSeparator))
		if pathIdx >= 0 {
			env[pathIdx] = "PATH=" + joined
		} else {
			env = append(env, "PATH="+joined)
		}
	}
	return env
}

func unixSocketAlive(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return false
	}
	c, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func launchctlSSHAuthSock(ctx context.Context) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	qctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	out, err := exec.CommandContext(qctx, "/bin/launchctl", "getenv", "SSH_AUTH_SOCK").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
