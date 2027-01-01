//go:build unix

package iossim

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// configureCommandGroup 让子进程独立成组，并在 ctx 取消时强杀整组进程，防止 simctl/devicectl 及其孙子进程残留泄漏。
func configureCommandGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = 2 * time.Second
}
