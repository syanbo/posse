// Package sandbox 提供 Posse 内置的操作系统级只读沙箱执行器（Phase 1：macOS Seatbelt，非 darwin fail-closed）。
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"posse/internal/agent"
)

// Mode 描述沙箱文件写边界：ModeReadOnly（仅私有 scratch）或 ModeWorkspace（工作区可写但禁写 .git/hooks、.git/config 与敏感配置）。
// 注意：posse sandbox exec CLI 固定使用 ModeReadOnly，严禁向模型开放 --mode workspace 放宽参数。
type Mode string

const (
	ModeReadOnly  Mode = "readonly"
	ModeWorkspace Mode = "workspace"
)

// Net 控制沙箱网络策略。
type Net string

const (
	NetNone   Net = "none"
	NetEgress Net = "egress" // Phase 1b：仅允许连接 Posse 专属域名白名单出站代理回环端口

	DefaultTimeout = 10 * time.Minute
	MaxTimeout     = 30 * time.Minute
)

// ErrUnavailable 表示当前平台不支持内核沙箱或自检失败，调用方必须 fail-closed（CLI 返回退出码 126）。
var ErrUnavailable = errors.New("sandbox unavailable")

// Spec 描述一次只读沙箱执行的完整边界；所有路径会在策略生成前规范化为真实绝对路径。
type Spec struct {
	Mode       Mode          // 沙箱模式：ModeReadOnly（默认）或 ModeWorkspace（仅宿主/daemon 内部调用）
	ReadRoots  []string      // 允许读取的根目录（工作区、私有 scratch、受控笔记子目录）
	WriteRoots []string      // 允许写入的根目录（ModeReadOnly 仅 scratch/受控报告；ModeWorkspace 含工作区）
	DenyWrite  []string      // 写白名单内的二次覆盖拒绝路径（ModeWorkspace 下用于保护 hooks/skills/settings）
	DenyRead   []string      // 读白名单内的二次覆盖拒绝路径（SSOT 敏感目录与文件）
	Home       string        // 默认拒读的主目录根
	Net        Net           // 网络模式：NetNone（完全断网）或 NetEgress（仅连 EgressPort 本地白名单代理）
	EgressPort int           // 仅 NetEgress 生效：本次调用专属回环代理端口（1..65535）
	Env        []string      // 清洗后的白名单环境变量
	Dir        string        // 子进程工作目录
	Timeout    time.Duration // 单次执行超时（默认 10m，上限 30m）
}

// Backend 抽象不同操作系统的内核沙箱后端实现。
type Backend interface {
	Name() string
	SelfTest(ctx context.Context) error
	Command(ctx context.Context, s Spec, argv []string) (*exec.Cmd, error)
}

// SensitiveHomeSubdirs 复用 agent 包的敏感主目录子目录 SSOT。
func SensitiveHomeSubdirs() []string { return agent.SensitiveHomeSubdirs() }

// SensitiveHomeFiles 复用 agent 包的敏感主目录文件 SSOT。
func SensitiveHomeFiles() []string { return agent.SensitiveHomeFiles() }

// ResolveRealPath 将绝对路径解析为真实规范路径（沿首个已存在父目录展开软链，兼容 macOS /tmp -> /private/tmp）。
// 拒绝相对路径、空路径、NUL 字节或非法 UTF-8。
func ResolveRealPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("empty path")
	}
	if strings.ContainsRune(raw, '\x00') || !utf8.ValidString(raw) {
		return "", fmt.Errorf("invalid path bytes: %q", raw)
	}
	if !filepath.IsAbs(raw) {
		return "", fmt.Errorf("path must be absolute: %q", raw)
	}
	cleaned := filepath.Clean(raw)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved), nil
	}
	// 目标尚未创建时向上找到最近已存在的父目录展开软链，避免 ENOENT 跳过软链解析（复盘 018）。
	cur := cleaned
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, filepath.Clean(resolved))
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
	}
}

// AncestorDirs 返回位于 root（含）与 target 父目录（含）之间的全部祖先目录列表，
// 供 Seatbelt 精确授予 file-read-metadata 以允许 chdir/stat 穿越而不暴露兄弟目录列举。
func AncestorDirs(root, target string) []string {
	root = filepath.Clean(root)
	target = filepath.Clean(target)
	if root == "" || target == "" || root == target {
		return nil
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	if !strings.HasPrefix(target, prefix) {
		return nil
	}
	var out []string
	cur := filepath.Dir(target)
	for {
		out = append(out, cur)
		if cur == root {
			break
		}
		next := filepath.Dir(cur)
		if next == cur {
			break
		}
		cur = next
	}
	slices.Reverse(out)
	return out
}

// FilteredEnv 按白名单过滤环境变量，仅保留运行常规 CLI/解释器所需的基础无凭据变量，
// 并显式将 TMPDIR 指向本次调用的私有 scratch 目录、关闭 Python 字节码写盘。
func FilteredEnv(base []string, home, scratchDir string) []string {
	allowedExact := map[string]bool{
		"PATH":                true,
		"LANG":                true,
		"TERM":                true,
		"USER":                true,
		"LOGNAME":             true,
		"SHELL":               true,
		"TZ":                  true,
		"COLORTERM":           true,
		"NO_COLOR":            true,
		"FORCE_COLOR":         true,
		"CLICOLOR":            true,
		"CLICOLOR_FORCE":      true,
		"SSL_CERT_FILE":       true,
		"SSL_CERT_DIR":        true,
		"REQUESTS_CA_BUNDLE":  true,
		"NODE_EXTRA_CA_CERTS": true,
	}
	out := make([]string, 0, 24)
	seen := map[string]bool{}
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if allowedExact[k] || strings.HasPrefix(k, "LC_") {
			if !seen[k] {
				seen[k] = true
				out = append(out, kv)
			}
		}
	}
	if !seen["PATH"] {
		out = append(out, "PATH=/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin")
	}
	if home != "" {
		out = append(out, "HOME="+home)
	}
	if scratchDir != "" {
		out = append(out, "TMPDIR="+scratchDir)
	}
	out = append(out, "PYTHONDONTWRITEBYTECODE=1")
	return out
}

// FilteredEnvWithEgress 在白名单清洗基础上为 NetEgress 注入专属本地回环代理环境变量，
// 并显式清空 NO_PROXY 防止沙箱内客户端绕过代理尝试直连。
func FilteredEnvWithEgress(base []string, home, scratchDir string, egressPort int) []string {
	out := FilteredEnv(base, home, scratchDir)
	if egressPort > 0 && egressPort <= 65535 {
		proxyURL := fmt.Sprintf("http://127.0.0.1:%d", egressPort)
		out = append(out,
			"HTTP_PROXY="+proxyURL,
			"HTTPS_PROXY="+proxyURL,
			"ALL_PROXY="+proxyURL,
			"http_proxy="+proxyURL,
			"https_proxy="+proxyURL,
			"all_proxy="+proxyURL,
			"NO_PROXY=",
			"no_proxy=",
		)
	}
	return out
}

// DefaultSensitiveDenyPaths 生成基于 home 的 SSOT 敏感路径绝对列表。
func DefaultSensitiveDenyPaths(home string) []string {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	subdirs := SensitiveHomeSubdirs()
	files := SensitiveHomeFiles()
	out := make([]string, 0, len(subdirs)+len(files)+1)
	for _, rel := range subdirs {
		out = append(out, filepath.Join(home, filepath.FromSlash(rel)))
	}
	for _, rel := range files {
		out = append(out, filepath.Join(home, filepath.FromSlash(rel)))
	}
	out = append(out, filepath.Join(home, "Library", "Keychains"))
	return out
}

// Run 执行沙箱子进程，处理超时与上下文取消时的整个进程组清理，并透传退出码。
func Run(ctx context.Context, b Backend, s Spec, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if b == nil {
		b = Default()
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	if timeout > MaxTimeout {
		return 2, fmt.Errorf("sandbox timeout %s exceeds maximum %s", timeout, MaxTimeout)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd, err := b.Command(runCtx, s, argv)
	if err != nil {
		if errors.Is(err, ErrUnavailable) {
			return 126, err
		}
		return 1, err
	}
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		if os.IsNotExist(err) {
			return 126, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		return 1, err
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err == nil {
			return 0, nil
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode(), nil
		}
		return 1, err
	case <-runCtx.Done():
		killProcessGroup(cmd)
		<-done
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return 124, fmt.Errorf("sandbox command timed out after %s", timeout)
		}
		return 130, runCtx.Err()
	}
}
