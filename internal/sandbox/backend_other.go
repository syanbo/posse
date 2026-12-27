//go:build !darwin

package sandbox

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
)

type unsupportedBackend struct{}

// Default 在非 darwin 平台返回 fail-closed 的未实现后端（Phase 1 仅开放 macOS Seatbelt）。
func Default() Backend { return unsupportedBackend{} }

func (unsupportedBackend) Name() string { return "unsupported" }

func (unsupportedBackend) SelfTest(context.Context) error {
	return fmt.Errorf("%w: sandbox backend is not implemented on %s", ErrUnavailable, runtime.GOOS)
}

func (unsupportedBackend) Command(context.Context, Spec, []string) (*exec.Cmd, error) {
	return nil, fmt.Errorf("%w: sandbox backend is not implemented on %s", ErrUnavailable, runtime.GOOS)
}

func killProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
