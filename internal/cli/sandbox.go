package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"posse/internal/agent"
	"posse/internal/sandbox"
)

// sandboxBackendOverride 供单测注入模拟失效后端，生产环境恒为 nil（走 sandbox.Default()）。
var sandboxBackendOverride sandbox.Backend

type exitCodeError struct {
	code   int
	err    error
	silent bool
}

func (e *exitCodeError) Error() string {
	if e.err != nil {
		return e.err.Error()
	}
	return fmt.Sprintf("exit status %d", e.code)
}

func (e *exitCodeError) Unwrap() error { return e.err }

func cmdSandboxExec(e *env, args []string) error {
	netMode := sandbox.NetNone
	timeout := sandbox.DefaultTimeout
	var argv []string

	// 严格只解析内层命令之前的前置收紧选项（--net=none / --timeout=<dur>），
	// 绝不提供 --mode 或 --allow-write 等放宽参数。
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			argv = args[i+1:]
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			argv = args[i:]
			break
		}
		switch {
		case a == "--net":
			if i+1 >= len(args) {
				return &exitCodeError{code: 2, err: errors.New("flag --net needs a value")}
			}
			i++
			netMode = sandbox.Net(strings.ToLower(strings.TrimSpace(args[i])))
		case strings.HasPrefix(a, "--net="):
			netMode = sandbox.Net(strings.ToLower(strings.TrimSpace(strings.TrimPrefix(a, "--net="))))
		case a == "--timeout":
			if i+1 >= len(args) {
				return &exitCodeError{code: 2, err: errors.New("flag --timeout needs a value")}
			}
			i++
			d, err := time.ParseDuration(strings.TrimSpace(args[i]))
			if err != nil {
				return &exitCodeError{code: 2, err: fmt.Errorf("invalid --timeout %q: %w", args[i], err)}
			}
			timeout = d
		case strings.HasPrefix(a, "--timeout="):
			raw := strings.TrimSpace(strings.TrimPrefix(a, "--timeout="))
			d, err := time.ParseDuration(raw)
			if err != nil {
				return &exitCodeError{code: 2, err: fmt.Errorf("invalid --timeout %q: %w", raw, err)}
			}
			timeout = d
		default:
			return &exitCodeError{code: 2, err: fmt.Errorf("unknown sandbox exec flag %q", a)}
		}
	}

	if netMode != sandbox.NetNone && netMode != sandbox.NetEgress {
		return &exitCodeError{code: 2, err: fmt.Errorf("unsupported --net %q (allowed: %q, %q)", netMode, sandbox.NetNone, sandbox.NetEgress)}
	}
	if timeout <= 0 || timeout > sandbox.MaxTimeout {
		return &exitCodeError{code: 2, err: fmt.Errorf("--timeout must be between 1ms and %s", sandbox.MaxTimeout)}
	}
	if len(argv) == 0 {
		return &exitCodeError{code: 2, err: errors.New("usage: posse sandbox exec [--net=none|egress] [--timeout=10m] [--] <command> [args...]")}
	}

	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return &exitCodeError{code: 126, err: fmt.Errorf("%w: resolve user home directory", sandbox.ErrUnavailable)}
	}
	realHome, err := sandbox.ResolveRealPath(home)
	if err != nil {
		return &exitCodeError{code: 126, err: fmt.Errorf("%w: %v", sandbox.ErrUnavailable, err)}
	}

	scratch, cleanup, err := createSandboxScratch(os.Getenv("POSSE_TERMINAL_ID"))
	if err != nil {
		return &exitCodeError{code: 126, err: fmt.Errorf("%w: create scratch dir: %v", sandbox.ErrUnavailable, err)}
	}
	defer cleanup()

	readRoots := []string{scratch}
	writeRoots := []string{scratch}

	// 受控工作区：优先取 POSSE_WORKSPACE_PATH，回退当前目录；落在敏感路径或 HOME 祖先目录时不放行读根。
	workDir := scratch
	wsCandidate := strings.TrimSpace(os.Getenv("POSSE_WORKSPACE_PATH"))
	if wsCandidate == "" {
		wsCandidate, _ = os.Getwd()
	}
	if wsCandidate != "" {
		if realWS, rerr := sandbox.ResolveRealPath(wsCandidate); rerr == nil {
			emptyRoots := agent.ScratchRoots{TmpDir: "/tmp"}
			if !agent.IsSensitiveReadPath(realWS, emptyRoots) && !agent.IsSensitiveAncestorPath(realWS, emptyRoots) {
				readRoots = append(readRoots, realWS)
				workDir = realWS
			}
		}
	}

	// 若当前属于任务或定时任务上下文，仅放行其受控报告子目录（绝不放行整个 ~/.posse）。
	if notesDir := strings.TrimSpace(os.Getenv("POSSE_NOTES")); notesDir != "" && filepath.IsAbs(notesDir) {
		if realNotes, rerr := sandbox.ResolveRealPath(notesDir); rerr == nil && realNotes != realHome && realNotes != "/" {
			discDir := filepath.Join(realNotes, "discussions")
			if fi, serr := os.Stat(discDir); serr == nil && fi.IsDir() {
				readRoots = append(readRoots, discDir)
			}
			if taskID := strings.TrimSpace(os.Getenv("POSSE_TASK_ID")); isSafeSandboxID(taskID) {
				taskDir := filepath.Join(realNotes, "tasks", taskID)
				if fi, serr := os.Stat(taskDir); serr == nil && fi.IsDir() {
					readRoots = append(readRoots, taskDir)
					writeRoots = append(writeRoots, taskDir)
				}
			}
			if schedID := strings.TrimSpace(os.Getenv("POSSE_SCHEDULE_ID")); isSafeSandboxID(schedID) {
				schedDir := filepath.Join(realNotes, "schedules", schedID)
				if fi, serr := os.Stat(schedDir); serr == nil && fi.IsDir() {
					readRoots = append(readRoots, schedDir)
					writeRoots = append(writeRoots, schedDir)
				}
			}
		}
	}

	var egressProxy *sandbox.EgressProxy
	egressPort := 0
	var serviceURLs map[sandbox.ReverseProxyService]string
	if netMode == sandbox.NetEgress {
		roots := currentReadOnlyScratchRoots(e.socket)
		if len(roots.ReadOnlyHosts) == 0 {
			return &exitCodeError{code: 2, err: errors.New("--net=egress requires non-empty readOnlyHosts on the current bot policy")}
		}
		upstreams := sandbox.ResolveHostUpstreams(e.home, os.Environ(), roots.ReadOnlyHosts)
		var perr error
		egressProxy, perr = sandbox.StartEgressProxy(sandbox.EgressConfig{
			AllowedHosts:  roots.ReadOnlyHosts,
			Upstreams:     upstreams,
			UpstreamProxy: sandbox.DetectHostUpstreamProxy(os.Environ()),
		})
		if perr != nil {
			return &exitCodeError{code: 126, err: fmt.Errorf("%w: start egress proxy: %v", sandbox.ErrUnavailable, perr)}
		}
		defer egressProxy.Close()
		egressPort = egressProxy.Port()
		if active := egressProxy.ActiveServices(); len(active) > 0 {
			serviceURLs = make(map[sandbox.ReverseProxyService]string, len(active))
			for _, svc := range active {
				serviceURLs[svc] = egressProxy.ServiceBaseURL(svc)
			}
		}
	}

	spec := sandbox.Spec{
		ReadRoots:  readRoots,
		WriteRoots: writeRoots,
		DenyRead:   sandbox.DefaultSensitiveDenyPaths(realHome),
		Home:       realHome,
		Net:        netMode,
		EgressPort: egressPort,
		Env:        sandbox.FilteredEnvWithEgressServices(os.Environ(), realHome, scratch, egressPort, serviceURLs),
		Dir:        workDir,
		Timeout:    timeout,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	backend := sandboxBackendOverride
	if backend == nil {
		backend = sandbox.Default()
	}
	code, err := sandbox.Run(ctx, backend, spec, argv, os.Stdin, e.out, e.errOut)
	if err != nil {
		return &exitCodeError{code: code, err: err}
	}
	if code != 0 {
		return &exitCodeError{code: code, silent: true}
	}
	return nil
}

func createSandboxScratch(terminalID string) (string, func(), error) {
	bucket := sanitizeSandboxBucket(terminalID)
	tmpRoot, err := sandbox.ResolveRealPath("/tmp")
	if err != nil {
		tmpRoot = "/tmp"
	}
	parent := filepath.Join(tmpRoot, "posse-sbx", bucket)
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", nil, err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", nil, err
	}
	dir := filepath.Join(parent, hex.EncodeToString(nonce[:]))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", nil, err
	}
	realDir, err := sandbox.ResolveRealPath(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	return realDir, func() { _ = os.RemoveAll(realDir) }, nil
}

func sanitizeSandboxBucket(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "local"
	}
	var b strings.Builder
	for i := 0; i < len(raw) && b.Len() < 48; i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "local"
	}
	return b.String()
}

func isSafeSandboxID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}
