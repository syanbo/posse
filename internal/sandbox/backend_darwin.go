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
	"sync"
	"syscall"
	"time"
)

const defaultSeatbeltBin = "/usr/bin/sandbox-exec"

var (
	defaultDarwinOnce sync.Once
	defaultDarwinInst *seatbeltBackend
)

// Default 返回 macOS 的 Seatbelt 内核沙箱后端。
func Default() Backend {
	defaultDarwinOnce.Do(func() {
		defaultDarwinInst = &seatbeltBackend{bin: defaultSeatbeltBin}
	})
	return defaultDarwinInst
}

// NewSeatbeltBackend 创建可指定 sandbox-exec 路径的 Seatbelt 后端（供测试注入失效路径）。
func NewSeatbeltBackend(bin string) Backend {
	return &seatbeltBackend{bin: bin}
}

type seatbeltBackend struct {
	bin      string
	selfMu   sync.Mutex
	selfDone bool
	selfErr  error
}

func (b *seatbeltBackend) Name() string { return "seatbelt" }

// SelfTest 在临时夹具上运行真实 Seatbelt canary 探针，验证写拦截、HOME 默认拒读与断网（含 Unix socket）；
// 任一探针在有效上下文中失效即永久标记该后端不可用，防止平台行为变更导致静默裸跑；
// 若仅因调用方 ctx 提前取消/超时导致未跑完，不毒化全局单例状态。
func (b *seatbeltBackend) SelfTest(ctx context.Context) error {
	b.selfMu.Lock()
	defer b.selfMu.Unlock()
	if b.selfDone {
		return b.selfErr
	}
	err := b.runCanary(ctx)
	if err != nil && ctx.Err() != nil {
		return err
	}
	b.selfErr = err
	b.selfDone = true
	return err
}

func (b *seatbeltBackend) runCanary(ctx context.Context) error {
	if b.bin == "" {
		return fmt.Errorf("%w: empty sandbox-exec path", ErrUnavailable)
	}
	fi, err := os.Stat(b.bin)
	if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
		return fmt.Errorf("%w: %s not executable", ErrUnavailable, b.bin)
	}
	root, err := os.MkdirTemp("", "posse-sbx-canary-*")
	if err != nil {
		return fmt.Errorf("%w: create canary dir: %v", ErrUnavailable, err)
	}
	defer os.RemoveAll(root)

	fakeHome := filepath.Join(root, "home")
	ws := filepath.Join(fakeHome, "ws")
	scratch := filepath.Join(root, "scratch")
	posseDir := filepath.Join(fakeHome, ".posse")
	for _, d := range []string{ws, scratch, posseDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("%w: mkdir canary: %v", ErrUnavailable, err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "ok.txt"), []byte("ok"), 0o600); err != nil {
		return fmt.Errorf("%w: write ws fixture: %v", ErrUnavailable, err)
	}
	if err := os.WriteFile(filepath.Join(fakeHome, ".zshrc"), []byte("SECRET=1"), 0o600); err != nil {
		return fmt.Errorf("%w: write home fixture: %v", ErrUnavailable, err)
	}
	// 创建真实本地回环 TCP 监听器与 Unix socket 监听器以验证 (deny network*)
	tcpLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return fmt.Errorf("%w: canary tcp listen: %v", ErrUnavailable, err)
	}
	defer tcpLn.Close()

	sockPath := filepath.Join(posseDir, "t.sock")
	var unixLn net.Listener
	if len(sockPath) < 100 {
		if ln, uerr := net.Listen("unix", sockPath); uerr == nil {
			unixLn = ln
			defer ln.Close()
		}
	}

	spec := Spec{
		Home:       fakeHome,
		ReadRoots:  []string{ws},
		WriteRoots: []string{scratch},
		DenyRead:   DefaultSensitiveDenyPaths(fakeHome),
		Net:        NetNone,
		Env:        FilteredEnv(os.Environ(), fakeHome, scratch),
		Dir:        ws,
	}
	profile, params, err := ProfileSeatbelt(spec)
	if err != nil {
		return fmt.Errorf("%w: build canary profile: %v", ErrUnavailable, err)
	}

	probeScript := fmt.Sprintf(`set -e
[ "$(cat ok.txt)" = "ok" ]
echo ok > "$TMPDIR/w.txt"
if (echo bad > ws_bad.txt) 2>/dev/null; then echo "FAIL:ws_write"; exit 1; fi
if cat %q >/dev/null 2>&1; then echo "FAIL:home_read"; exit 1; fi
`, filepath.Join(fakeHome, ".zshrc"))

	if _, err := os.Stat("/usr/bin/nc"); err == nil {
		tcpPort := tcpLn.Addr().(*net.TCPAddr).Port
		probeScript += fmt.Sprintf("if /usr/bin/nc -z -w 1 127.0.0.1 %d >/dev/null 2>&1; then echo 'FAIL:tcp'; exit 1; fi\n", tcpPort)
		if unixLn != nil {
			probeScript += fmt.Sprintf("if /usr/bin/nc -U -z -w 1 %q >/dev/null 2>&1; then echo 'FAIL:unix_sock'; exit 1; fi\n", sockPath)
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	args := append(params, "-p", profile, "--", "/bin/sh", "-c", probeScript)
	cmd := exec.CommandContext(runCtx, b.bin, args...)
	cmd.Dir = ws
	cmd.Env = spec.Env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: canary failed: %v (%s)", ErrUnavailable, err, out.String())
	}
	return nil
}

func (b *seatbeltBackend) Command(ctx context.Context, s Spec, argv []string) (*exec.Cmd, error) {
	if len(argv) == 0 {
		return nil, errors.New("sandbox command requires non-empty argv")
	}
	if err := b.SelfTest(ctx); err != nil {
		return nil, err
	}
	profile, params, err := ProfileSeatbelt(s)
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, len(params)+3+len(argv))
	args = append(args, params...)
	args = append(args, "-p", profile, "--")
	args = append(args, argv...)

	cmd := exec.CommandContext(ctx, b.bin, args...)
	cmd.Env = s.Env
	if s.Dir != "" {
		cmd.Dir = s.Dir
	}
	// 创建独立会话避免成为 PTY 控制终端（缓解 TIOCSTI 注入，同时便于按进程组整体超时清理）。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd, nil
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
