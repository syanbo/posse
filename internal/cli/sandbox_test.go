package cli

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"posse/internal/sandbox"
)

type failingSandboxBackend struct{}

func (failingSandboxBackend) Name() string                   { return "failing" }
func (failingSandboxBackend) SelfTest(context.Context) error { return sandbox.ErrUnavailable }
func (failingSandboxBackend) Command(context.Context, sandbox.Spec, []string) (*exec.Cmd, error) {
	return nil, sandbox.ErrUnavailable
}

func TestSandboxExecCLIValidationAndFailClosed(t *testing.T) {
	// 1. 严禁放宽参数（--mode、--allow-write、--net=egress、空命令）均返回退出码 2
	badCalls := [][]string{
		{"sandbox", "exec"},
		{"sandbox", "exec", "--"},
		{"sandbox", "exec", "--mode", "workspace", "--", "echo", "hi"},
		{"sandbox", "exec", "--allow-write", "/tmp", "--", "echo", "hi"},
		{"sandbox", "exec", "--net=full", "--", "echo", "hi"},
		{"sandbox", "exec", "--net=egress", "--", "echo", "hi"}, // 未配置角色 readOnlyHosts 时 fail-closed
		{"sandbox", "exec", "--timeout=45m", "--", "echo", "hi"},
		{"sandbox", "exec", "--timeout=0s", "--", "echo", "hi"},
	}
	for _, argv := range badCalls {
		var out, errOut bytes.Buffer
		e := &env{out: &out, errOut: &errOut}
		err := cmdSandboxExec(e, argv[2:])
		var ec *exitCodeError
		if !errors.As(err, &ec) || ec.code != 2 {
			t.Errorf("argv=%v: err=%v, want exitCodeError(2)", argv, err)
		}
	}

	// 2. 沙箱不可用时必须 fail-closed 返回退出码 126
	old := sandboxBackendOverride
	sandboxBackendOverride = failingSandboxBackend{}
	t.Cleanup(func() { sandboxBackendOverride = old })

	var out, errOut bytes.Buffer
	e := &env{out: &out, errOut: &errOut}
	err := cmdSandboxExec(e, []string{"--", "echo", "should-not-run"})
	var ec *exitCodeError
	if !errors.As(err, &ec) || ec.code != 126 {
		t.Fatalf("unavailable backend err=%v, want exitCodeError(126)", err)
	}
	if out.Len() != 0 {
		t.Fatalf("unavailable backend must not execute command, got stdout=%q", out.String())
	}
}

func TestSandboxExecCLIDarwinRun(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin-only live sandbox test")
	}
	old := sandboxBackendOverride
	sandboxBackendOverride = nil
	t.Cleanup(func() { sandboxBackendOverride = old })

	var out, errOut bytes.Buffer
	e := &env{out: &out, errOut: &errOut}
	if err := cmdSandboxExec(e, []string{"--net=none", "--timeout=10s", "--", "/bin/sh", "-c", "printf hello-sbx"}); err != nil {
		t.Fatalf("cmdSandboxExec failed: %v stderr=%q", err, errOut.String())
	}
	if got := strings.TrimSpace(out.String()); got != "hello-sbx" {
		t.Fatalf("stdout = %q, want hello-sbx", got)
	}

	// 透传子进程非零退出码
	out.Reset()
	errOut.Reset()
	err := cmdSandboxExec(e, []string{"--", "/bin/sh", "-c", "exit 7"})
	var ec *exitCodeError
	if !errors.As(err, &ec) || ec.code != 7 {
		t.Fatalf("child exit 7 err=%v, want exitCodeError(7)", err)
	}
}
