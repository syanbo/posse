//go:build darwin

package spawn

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Run 在 macOS 上通过 posix_spawn 运行 cmd 并等待结束。
// 使用 posix_spawn 而非 os/exec 的 fork+exec，避免父进程（如常驻内存较大的桌面窗口）
// 的 Go 堆页被 XNU 标记为 SM=COW，从而保证 Go 后台回收与 debug.FreeOSMemory() 的
// MADV_FREE_REUSABLE 能正常把空闲堆归还到系统 phys_footprint。
func Run(ctx context.Context, cmd *exec.Cmd) error {
	if cmd.Err != nil {
		return cmd.Err
	}
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}

	runCmd := *cmd
	var childClose []*os.File
	var parentClose []*os.File
	closeAll := func(fs []*os.File) {
		for _, f := range fs {
			if f != nil {
				_ = f.Close()
			}
		}
	}

	var stdinSrc io.Reader
	var stdinW *os.File
	if cmd.Stdin != nil {
		if f, ok := cmd.Stdin.(*os.File); ok {
			runCmd.Stdin = f
		} else {
			r, w, err := os.Pipe()
			if err != nil {
				return err
			}
			// 子进程端必须为阻塞模式（os.Pipe 默认 O_NONBLOCK），否则子进程输出超管道缓冲会触发 EAGAIN。
			_ = unix.SetNonblock(int(r.Fd()), false)
			runCmd.Stdin = r
			childClose = append(childClose, r)
			stdinSrc, stdinW = cmd.Stdin, w
			parentClose = append(parentClose, w)
		}
	}

	type pipeCopy struct {
		dst io.Writer
		r   *os.File
	}
	var outCopies []pipeCopy

	setupOut := func(dst io.Writer) (*os.File, error) {
		if dst == nil {
			return nil, nil
		}
		if f, ok := dst.(*os.File); ok {
			return f, nil
		}
		r, w, err := os.Pipe()
		if err != nil {
			return nil, err
		}
		_ = unix.SetNonblock(int(w.Fd()), false)
		childClose = append(childClose, w)
		parentClose = append(parentClose, r)
		outCopies = append(outCopies, pipeCopy{dst: dst, r: r})
		return w, nil
	}

	setFile := func(dst *io.Writer, f *os.File) {
		if f != nil {
			*dst = f
		} else {
			*dst = nil
		}
	}
	if cmd.Stdout != nil && cmd.Stdout == cmd.Stderr {
		f, err := setupOut(cmd.Stdout)
		if err != nil {
			closeAll(childClose)
			closeAll(parentClose)
			return err
		}
		setFile(&runCmd.Stdout, f)
		setFile(&runCmd.Stderr, f)
	} else {
		outF, err := setupOut(cmd.Stdout)
		if err != nil {
			closeAll(childClose)
			closeAll(parentClose)
			return err
		}
		errF, err := setupOut(cmd.Stderr)
		if err != nil {
			closeAll(childClose)
			closeAll(parentClose)
			return err
		}
		setFile(&runCmd.Stdout, outF)
		setFile(&runCmd.Stderr, errF)
	}

	// 与 os/exec 保持一致：环境变量同名键保留后者，避免子进程 getenv 命中旧值。
	if runCmd.Env != nil {
		runCmd.Env = dedupEnv(runCmd.Env)
	}
	// 启动子进程不剥离父进程 TCC 归属（Disclaim: false），保留对项目目录的访问权限。
	proc, err := StartWithOptions(&runCmd, Options{Disclaim: false})
	closeAll(childClose)
	if err != nil {
		closeAll(parentClose)
		return err
	}
	cmd.Process = proc

	var stdinOnce sync.Once
	closeStdin := func() {
		stdinOnce.Do(func() {
			if stdinW != nil {
				_ = stdinW.Close()
			}
		})
	}
	if stdinSrc != nil {
		go func() {
			_, _ = io.Copy(stdinW, stdinSrc)
			closeStdin()
		}()
	}

	var ioMu sync.Mutex
	var ioErr error
	var outWG sync.WaitGroup
	for _, cp := range outCopies {
		outWG.Add(1)
		go func(dst io.Writer, r *os.File) {
			defer outWG.Done()
			_, cerr := io.Copy(dst, r)
			_ = r.Close()
			if cerr != nil && !errors.Is(cerr, os.ErrClosed) {
				ioMu.Lock()
				if ioErr == nil {
					ioErr = cerr
				}
				ioMu.Unlock()
			}
		}(cp.dst, cp.r)
	}

	type waitResult struct {
		ps  *os.ProcessState
		err error
	}
	waitCh := make(chan waitResult, 1)
	go func() {
		ps, werr := proc.Wait()
		waitCh <- waitResult{ps: ps, err: werr}
	}()

	var res waitResult
	waitDelay := cmd.WaitDelay
	killDelay := waitDelay
	if killDelay <= 0 {
		killDelay = 2 * time.Second
	}
	if ctx != nil {
		select {
		case res = <-waitCh:
		case <-ctx.Done():
			if cmd.Cancel != nil {
				_ = cmd.Cancel()
			} else {
				_ = syscall.Kill(-proc.Pid, syscall.SIGTERM)
			}
			timer := time.NewTimer(killDelay)
			select {
			case res = <-waitCh:
				timer.Stop()
			case <-timer.C:
				_ = syscall.Kill(-proc.Pid, syscall.SIGKILL)
				res = <-waitCh
			}
		}
	} else {
		res = <-waitCh
	}
	cmd.ProcessState = res.ps
	closeStdin()

	ioDone := make(chan struct{})
	go func() {
		outWG.Wait()
		close(ioDone)
	}()

	waitDelayHit := false
	if waitDelay > 0 || (ctx != nil && ctx.Err() != nil) {
		timer := time.NewTimer(killDelay)
		select {
		case <-ioDone:
			timer.Stop()
		case <-timer.C:
			waitDelayHit = true
			_ = syscall.Kill(-proc.Pid, syscall.SIGKILL)
			for _, cp := range outCopies {
				_ = cp.r.Close()
			}
			<-ioDone
		}
	} else {
		<-ioDone
	}

	if res.err != nil {
		return res.err
	}
	if res.ps != nil && !res.ps.Success() {
		return &exec.ExitError{ProcessState: res.ps}
	}
	if ioErr != nil {
		return ioErr
	}
	if waitDelayHit {
		return exec.ErrWaitDelay
	}
	return nil
}

// dedupEnv 对环境变量按 key 去重并保留最后一个值，语义与 Go 标准库 os/exec 一致。
func dedupEnv(env []string) []string {
	out := make([]string, 0, len(env))
	saw := make(map[string]int, len(env))
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			out = append(out, kv)
			continue
		}
		if idx, exists := saw[k]; exists {
			out[idx] = kv
		} else {
			saw[k] = len(out)
			out = append(out, kv)
		}
	}
	return out
}

// Output 通过 Run 执行 cmd 并返回标准输出，与 (*exec.Cmd).Output 语义一致。
func Output(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	if cmd.Stderr == nil {
		cmd.Stderr = &errb
	}
	err := Run(ctx, cmd)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) == 0 {
			ee.Stderr = errb.Bytes()
		}
	}
	return out.Bytes(), err
}
