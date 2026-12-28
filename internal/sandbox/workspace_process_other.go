//go:build !darwin

package sandbox

import (
	"context"
	"fmt"
	"runtime"
)

// WrapWorkspaceProcessArgv 在非 darwin 平台一律 fail-closed，避免静默退回宿主机裸跑。
func WrapWorkspaceProcessArgv(context.Context, Backend, WorkspaceProcessSpec, []string) ([]string, error) {
	return nil, fmt.Errorf("%w: workspace process sandbox is not implemented on %s", ErrUnavailable, runtime.GOOS)
}
