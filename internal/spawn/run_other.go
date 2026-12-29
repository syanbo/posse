//go:build !darwin

package spawn

import (
	"context"
	"os/exec"
)

// Run 在非 macOS 平台直接委托给 (*exec.Cmd).Run。
func Run(_ context.Context, cmd *exec.Cmd) error {
	return cmd.Run()
}

// Output 在非 macOS 平台直接委托给 (*exec.Cmd).Output。
func Output(_ context.Context, cmd *exec.Cmd) ([]byte, error) {
	return cmd.Output()
}
