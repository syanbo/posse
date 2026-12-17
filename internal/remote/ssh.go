package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"posse/internal/mquic"
	"posse/internal/rpc"
)

const probeMarker = "POSSE_REMOTE_V1:"

// Options 的 ctx 只限定建连；成功后的隧道由 Session.Close 关闭。
type Options struct {
	Prompt                PromptFunc
	Progress              func(Stage, float64)
	BeforeHandoff         func(context.Context) error
	Start                 bool
	AutoInstall           bool
	DisableAutoUpgrade    bool
	Env                   []string
	LocalHome             string
	ServerArchive         string
	ServerSearch          []string
	ServerBaseURL         string
	ServerPubKey          string
	DisableRemoteDownload bool
	InstallLaunchd        bool
	InstallSystemd        bool
	Required              []string
	DirectIdentity        *mquic.DesktopIdentity
	DirectTSListen        func(port int) (net.PacketConn, error)
	config                string
}

type Session struct {
	Host             Host
	Probe            rpc.RemoteProbe
	Info             rpc.RemoteInfo
	Socket           string
	dir, control     string
	pgid             int
	cancel           context.CancelFunc
	done             chan struct{}
	stderr           boundedOutput
	closeOnce        sync.Once
	mu               sync.Mutex // 保护 Info、lastUpgradeCheck 与 upgrading 互斥标记
	upgrading        bool
	lastUpgradeCheck time.Time
	stageOverride    func(context.Context, string, ServerPackage, func(Stage, float64)) (string, error)
	activateOverride func(context.Context, string, string, string) error
}

// CurrentInfo 并发安全地返回最近一次确认的远端节点信息深拷贝副本。
func (s *Session) CurrentInfo() rpc.RemoteInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := s.Info
	cp.Capabilities = slices.Clone(s.Info.Capabilities)
	cp.Features = slices.Clone(s.Info.Features)
	return cp
}

func (s *Session) setInfo(info rpc.RemoteInfo) {
	cp := info
	cp.Capabilities = slices.Clone(info.Capabilities)
	cp.Features = slices.Clone(info.Features)
	s.mu.Lock()
	s.Info = cp
	s.mu.Unlock()
}

func (s *Session) tryLockUpgrade() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.upgrading {
		return false
	}
	s.upgrading = true
	return true
}

func (s *Session) unlockUpgrade() {
	s.mu.Lock()
	s.upgrading = false
	s.mu.Unlock()
}

func (s *Session) Done() <-chan struct{} { return s.done }

// Close 只停止 Posse 自己的 ssh master；不发送 daemon.stop 或 terminal.close。
// 进程组回收统一由 openMaster 的退出等待协程在 cmd.Wait 返回瞬间执行，避免延迟关闭误伤复用的 PGID。
func (s *Session) Close() {
	s.closeOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
		}
		if s.done != nil {
			<-s.done
		}
		if s.dir != "" {
			os.RemoveAll(s.dir)
		}
	})
}

// NewTestSession 供跨包单元测试构造指向本地模拟 Unix socket 的假 SSH 会话。
func NewTestSession(h Host, socket string, info rpc.RemoteInfo, onClose func()) *Session {
	done := make(chan struct{})
	s := &Session{
		Host:   h,
		Socket: socket,
		Info:   info,
		done:   done,
	}
	s.cancel = func() {
		if onClose != nil {
			onClose()
		}
		close(done)
	}
	return s
}

func openMaster(ctx context.Context, h Host, opts Options) (_ *Session, err error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	// macOS 的 Unix socket 路径上限很短，默认 TMPDIR 往往已占大半。
	dir, err := os.MkdirTemp("/tmp", "posse-ssh-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	auth, err := newAskpass(ctx, dir, exe, opts.Prompt)
	if err != nil {
		return nil, err
	}
	defer auth.close()
	masterCtx, cancel := context.WithCancel(context.Background())
	s := &Session{Host: h, dir: dir, control: filepath.Join(dir, "c"), Socket: filepath.Join(dir, "s"), cancel: cancel, done: make(chan struct{})}
	args := baseArgs(h)
	if opts.config != "" {
		args = append(args, "-F", opts.config)
	}
	args = append(args, "-M", "-N", "-S", s.control, "-oControlMaster=yes", "-oControlPersist=no", "-oClearAllForwardings=yes", "-oForkAfterAuthentication=no", "-oRemoteCommand=none", "-oStreamLocalBindMask=0177")
	if opts.Prompt == nil {
		args = append(args, "-oBatchMode=yes")
	} else {
		args = append(args, "-oBatchMode=no")
	}
	args = append(args, "--", h.Target)
	cmd := exec.CommandContext(masterCtx, "/usr/bin/ssh", args...)
	// ProxyJump 的子进程也归本次连接所有，取消时一起回收。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	cmd.Env = authEnv(auth, opts.Env)
	cmd.Stderr = &s.stderr
	if err = cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	s.pgid = cmd.Process.Pid
	go func() {
		_ = cmd.Wait()
		// 即使 ssh 主进程自行提前退出，也强制回收整个进程组，防止 ProxyCommand / ProxyJump 遗留孤儿进程。
		if s.pgid > 0 {
			_ = syscall.Kill(-s.pgid, syscall.SIGKILL)
		}
		close(s.done)
	}()
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	opts.report(StageAuth, 0)
	if err = s.waitReady(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func Connect(ctx context.Context, h Host, opts Options) (_ *Session, err error) {
	if h.EffectiveTransport() == TransportDirect {
		return ConnectDirect(ctx, h, opts)
	}
	s, err := openMaster(ctx, h, opts)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	opts.report(StageProbe, 0)
	s.Probe, err = s.discover(ctx, false)
	if err != nil {
		var missing *RemoteNotInstalledError
		if errors.As(err, &missing) && opts.AutoInstall && h.Executable == "" {
			if err = validateRemoteHomeForInstall(missing.Home); err != nil {
				return nil, err
			}
			opts.report(StagePackage, 0)
			var pkg ServerPackage
			pkg, err = opts.resolveServer(ctx, missing.OS, missing.Arch)
			if err != nil {
				return nil, err
			}
			defer pkg.Close()
			opts.report(StageUpload, 0)
			var exePath string
			exePath, err = s.stageAndCommitServer(ctx, missing.Home, pkg, opts.Progress)
			if err != nil {
				return nil, err
			}
			if opts.Start {
				opts.report(StageStart, 0)
			}
			s.Probe, err = s.probeAt(ctx, exePath, missing.Home, opts.Start)
			if err != nil {
				return nil, err
			}
			if !opts.Start {
				// AutoInstall 但未允许 Start 时只提交并验证二进制，不拉起 daemon
				if err = s.activateServer(ctx, exePath, missing.Home, pkg.Tag); err != nil {
					return nil, err
				}
				return nil, errors.New("remote daemon is not running; start Posse on the remote Mac or connect with --start")
			}
			if !s.Probe.Running {
				return nil, errors.New("installed headless server did not start")
			}
			opts.report(StageHandshake, 0)
			if err = s.mux(ctx, "forward", "-L", s.Socket+":"+s.Probe.Socket); err != nil {
				return nil, fmt.Errorf("SSH socket forwarding failed: %w", err)
			}
			if err = rpc.Call(ctx, s.Socket, "daemon.info", nil, &s.Info); err != nil {
				return nil, fmt.Errorf("remote daemon handshake failed; check socket forwarding and update remote Posse if needed: %w", err)
			}
			if err = validateInfo(s.Probe, s.Info, opts.Required); err != nil {
				return nil, err
			}
			// 确认新 daemon 握手通过后再原子提交 server/current
			if err = s.activateServer(ctx, exePath, missing.Home, pkg.Tag); err != nil {
				return nil, err
			}
			return s, nil
		}
		return nil, err
	}
	// 先验证平台及协议，再决定是否启动，避免在不支持的目标上产生副作用。
	if !s.Probe.Running && opts.Start {
		opts.report(StageStart, 0)
		s.Probe, err = s.discover(ctx, true)
		if err != nil {
			return nil, err
		}
	}
	if !s.Probe.Running {
		return nil, errors.New("remote daemon is not running; start Posse on the remote Mac or connect with --start")
	}
	opts.report(StageHandshake, 0)
	if err = s.mux(ctx, "forward", "-L", s.Socket+":"+s.Probe.Socket); err != nil {
		return nil, fmt.Errorf("SSH socket forwarding failed: %w", err)
	}
	if err = rpc.Call(ctx, s.Socket, "daemon.info", nil, &s.Info); err != nil {
		return nil, fmt.Errorf("remote daemon handshake failed; check socket forwarding and update remote Posse if needed: %w", err)
	}
	if err = validateInfo(s.Probe, s.Info, opts.Required); err != nil {
		// 仅对托管的 headless 节点在缺少必需能力且未禁用自动升级时尝试热升级交接，绝不降级且保留真实错误
		var capErr *MissingCapabilityError
		if errors.As(err, &capErr) && opts.AutoInstall && !opts.DisableAutoUpgrade && h.Executable == "" && isManagedHeadless(s.Info) {
			opts.report(StagePackage, 0)
			pkg, rerr := opts.resolveServer(ctx, s.Info.Platform, s.Info.Arch)
			if rerr != nil {
				return nil, fmt.Errorf("%w (auto-upgrade resolve failed: %v)", err, rerr)
			}
			defer pkg.Close()
			if compareSemver(pkg.Version, s.Info.Version) < 0 {
				return nil, fmt.Errorf("%w (resolved bundle %s is older than remote %s)", err, pkg.Version, s.Info.Version)
			}
			newInfo, _, uerr := s.upgradeHeadless(ctx, opts, pkg)
			if uerr != nil {
				return nil, fmt.Errorf("%w (%v)", err, uerr)
			}
			s.Info = newInfo
			return s, nil
		}
		return nil, err
	}
	// 托管的 headless 节点若存在更新版本（或同版本新 commit），重连时自动无损热升级并保留终端；禁用自动升级时跳过
	if !opts.DisableAutoUpgrade {
		if err = s.maybeUpgradeHeadless(ctx, h, opts); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Session) discover(ctx context.Context, start bool) (rpc.RemoteProbe, error) {
	output, err := s.command(ctx, discoveryCommand(s.Host, start))
	if err != nil {
		return rpc.RemoteProbe{}, fmt.Errorf("remote discovery failed: %w", err)
	}
	return parseProbe(output)
}

func baseArgs(h Host) []string {
	args := []string{"-T", "-oForwardAgent=no", "-oForwardX11=no", "-oPermitLocalCommand=no", "-oStrictHostKeyChecking=ask", "-oUpdateHostKeys=no", "-oConnectTimeout=15", "-oConnectionAttempts=1", "-oServerAliveInterval=15", "-oServerAliveCountMax=3"}
	if h.User != "" {
		args = append(args, "-l", h.User)
	}
	if h.Port != 0 {
		args = append(args, "-p", strconv.Itoa(h.Port))
	}
	return args
}

func authEnv(a *askpass, base []string) []string {
	if len(base) == 0 {
		base = os.Environ()
	}
	var env []string
	for _, e := range base {
		key, _, _ := strings.Cut(e, "=")
		if strings.HasPrefix(key, "POSSE_ASKPASS_") || strings.HasPrefix(key, "SSH_ASKPASS") || key == "DISPLAY" {
			continue
		}
		env = append(env, e)
	}
	return append(env, "SSH_ASKPASS="+a.script, "SSH_ASKPASS_REQUIRE=force", "DISPLAY=posse:0", "POSSE_ASKPASS_SOCKET="+a.socket, "POSSE_ASKPASS_TOKEN="+a.token)
}

func (s *Session) waitReady(ctx context.Context) error {
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(s.control); err == nil {
			checkCtx, cancel := context.WithTimeout(ctx, time.Second)
			err = s.mux(checkCtx, "check")
			cancel()
			if err == nil {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.done:
			return fmt.Errorf("SSH connection failed: %s", s.stderr.String())
		case <-tick.C:
		}
	}
}

func (s *Session) mux(ctx context.Context, op string, extra ...string) error {
	// 只对自有 master 发控制命令；不加载 config 中额外的转发或本地命令。
	args := []string{"-F", "/dev/null", "-S", s.control, "-oControlMaster=no", "-oProxyCommand=false", "-O", op}
	args = append(args, extra...)
	args = append(args, "--", s.Host.Target)
	_, err := runSSH(ctx, args)
	return err
}

func (s *Session) command(ctx context.Context, command string) ([]byte, error) {
	args := []string{"-F", "/dev/null", "-T", "-S", s.control, "-oControlMaster=no", "-oBatchMode=yes", "-oProxyCommand=false", "-oClearAllForwardings=yes", "--", s.Host.Target, command}
	return runSSH(ctx, args)
}

func runSSH(ctx context.Context, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/ssh", args...)
	var stdout, stderr boundedOutput
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("%w: %s", err, stderr.String())
	}
	if stdout.truncated {
		return nil, errors.New("remote discovery output exceeds limit")
	}
	return []byte(stdout.String()), nil
}

func remotePath(p string) string {
	if strings.HasPrefix(p, "~/") {
		return `"$HOME"/` + shellQuote(strings.TrimPrefix(p, "~/"))
	}
	return shellQuote(p)
}

func discoveryCommand(h Host, start bool) string {
	home := `"$HOME/.posse"`
	if h.Home != "" {
		home = remotePath(h.Home)
	}
	script := "export POSSE_HOME=" + home + "\nunset POSSE_SOCKET\n"
	if h.Executable != "" {
		script += "exe=" + remotePath(h.Executable) + "\n"
	} else {
		script += `exe=""
for candidate in "$POSSE_HOME/server/current/posse" "$POSSE_HOME/bin/posse" /Applications/Posse.app/Contents/MacOS/Posse "$HOME/Applications/Posse.app/Contents/MacOS/Posse" /opt/homebrew/bin/posse /usr/local/bin/posse "$HOME/.local/bin/posse"; do
  if test -x "$candidate"; then exe="$candidate"; break; fi
done
if test -z "$exe"; then
  h_esc=$(printf '%s' "$POSSE_HOME" | sed 's/\\/\\\\/g; s/"/\\"/g')
  printf 'POSSE_REMOTE_MISSING:{"os":"%s","arch":"%s","home":"%s"}\n' "$(uname -s)" "$(uname -m)" "$h_esc"
  exit 0
fi
`
	}
	script += `exec "$exe" remote probe`
	if start {
		script += " --start"
	}
	return "/bin/sh -c " + shellQuote(script)
}

func parseProbe(data []byte) (rpc.RemoteProbe, error) {
	var p rpc.RemoteProbe
	var missing *RemoteNotInstalledError
	foundProbe, foundMissing := false, false
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if m, ok := parseMissing(line); ok {
			if foundMissing {
				return p, errors.New("ambiguous remote discovery response")
			}
			foundMissing = true
			missing = m
			continue
		}
		if !bytes.HasPrefix(line, []byte(probeMarker)) {
			continue
		}
		if foundProbe {
			return p, errors.New("ambiguous remote discovery response")
		}
		foundProbe = true
		if err := json.Unmarshal(line[len(probeMarker):], &p); err != nil {
			return p, fmt.Errorf("invalid remote discovery response: %w", err)
		}
	}
	if foundProbe && foundMissing {
		return p, errors.New("ambiguous remote discovery response")
	}
	if foundMissing {
		return p, missing
	}
	if !foundProbe {
		return p, errors.New("remote Posse discovery unavailable; update remote Posse")
	}
	if p.Protocol != rpc.RemoteProtocol || !supportedRemotePlatform(p.Platform) {
		return p, errors.New("incompatible remote Posse; a supported macOS or Linux version is required")
	}
	if !filepath.IsAbs(p.Home) || !filepath.IsAbs(p.Socket) || strings.ContainsAny(p.Socket, "\x00\r\n:[]%\\$") || len(p.Socket) > 100 {
		return p, errors.New("unsupported remote home or socket path")
	}
	return p, nil
}

func supportedRemotePlatform(platform string) bool {
	return platform == "darwin" || platform == "linux"
}

func validateInfo(p rpc.RemoteProbe, info rpc.RemoteInfo, required []string) error {
	if info.Protocol != rpc.RemoteProtocol || !supportedRemotePlatform(info.Platform) || (p.Platform != "" && info.Platform != p.Platform) || info.InstanceID == "" {
		return errors.New("incompatible remote daemon; update and restart remote Posse")
	}
	if filepath.Clean(info.Home) != filepath.Clean(p.Home) {
		return errors.New("remote daemon home does not match discovery")
	}
	for _, cap := range required {
		if !slices.Contains(info.Capabilities, cap) {
			return &MissingCapabilityError{Capability: cap}
		}
	}
	return nil
}

type boundedOutput struct {
	mu        sync.Mutex
	buf       []byte
	truncated bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(p)
	const limit = 64 << 10
	if len(b.buf)+n > limit {
		b.truncated = true
	}
	if n >= limit {
		b.buf = append(b.buf[:0], p[n-limit:]...)
	} else {
		if extra := len(b.buf) + n - limit; extra > 0 {
			b.buf = slices.Delete(b.buf, 0, extra)
		}
		b.buf = append(b.buf, p...)
	}
	return n, nil
}
func (b *boundedOutput) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.buf))
}
