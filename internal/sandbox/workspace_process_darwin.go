//go:build darwin

package sandbox

import (
	"context"
	"errors"
	"fmt"
)

// WrapWorkspaceProcessArgv 在 macOS 上把工作区档 Claude / Antigravity 的启动 argv 包裹进内核 Seatbelt 写隔离。
// 启动前先运行后端 canary 自检，任一环失效即 fail-closed 返回错误，绝不静默退回宿主机裸跑。
func WrapWorkspaceProcessArgv(ctx context.Context, b Backend, s WorkspaceProcessSpec, argv []string) ([]string, error) {
	if len(argv) == 0 {
		return nil, errors.New("workspace sandbox requires non-empty argv")
	}
	if b == nil {
		b = Default()
	}
	if err := b.SelfTest(ctx); err != nil {
		return nil, err
	}
	profile, params, err := ProfileSeatbeltWorkspaceProcess(s)
	if err != nil {
		return nil, err
	}
	bin := defaultSeatbeltBin
	if sb, ok := b.(*seatbeltBackend); ok && sb.bin != "" {
		bin = sb.bin
	}
	out := make([]string, 0, 1+len(params)+3+len(argv))
	out = append(out, bin)
	out = append(out, params...)
	out = append(out, "-p", profile, "--")
	out = append(out, argv...)
	return out, nil
}

// WorkspaceProcessCanary 验证工作区整进程 Seatbelt 策略生成器与可执行性（供单测与诊断使用）。
func WorkspaceProcessCanary(ctx context.Context, b Backend) error {
	if b == nil {
		b = Default()
	}
	if err := b.SelfTest(ctx); err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return nil
}
