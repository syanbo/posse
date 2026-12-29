package spawn

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestRunCapturesIOAndExitCode(t *testing.T) {
	ctx := context.Background()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "cat; echo err-line >&2")
	cmd.Stdin = strings.NewReader("hello-stdin\n")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := Run(ctx, cmd); err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if out.String() != "hello-stdin\n" {
		t.Fatalf("stdout mismatch: %q", out.String())
	}
	if errb.String() != "err-line\n" {
		t.Fatalf("stderr mismatch: %q", errb.String())
	}

	failCmd := exec.CommandContext(ctx, "/bin/sh", "-c", "echo bad >&2; exit 7")
	_, err := Output(ctx, failCmd)
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 7 {
		t.Fatalf("expected exit code 7, got err=%v", err)
	}
	if strings.TrimSpace(string(ee.Stderr)) != "bad" {
		t.Fatalf("expected stderr 'bad', got %q", string(ee.Stderr))
	}
}

func TestRunRespectsDirAndCancel(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.CommandContext(context.Background(), "/bin/pwd")
	cmd.Dir = dir
	out, err := Output(context.Background(), cmd)
	if err != nil {
		t.Fatalf("Output pwd failed: %v", err)
	}
	if !strings.HasSuffix(strings.TrimSpace(string(out)), dir) {
		t.Fatalf("expected pwd suffix %q, got %q", dir, string(out))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	sleepCmd := exec.CommandContext(ctx, "/bin/sleep", "30")
	sleepCmd.WaitDelay = 300 * time.Millisecond
	start := time.Now()
	err = Run(ctx, sleepCmd)
	if err == nil {
		t.Fatal("expected error when canceled")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("cancel took too long: %v", time.Since(start))
	}
}

func TestRunLargeStdoutAndDuplicateEnvLastWins(t *testing.T) {
	ctx := context.Background()
	// 输出 512 KiB（远超 64 KiB 管道缓冲），验证子进程端 stdout 处于阻塞模式不报 EAGAIN。
	bigCmd := exec.CommandContext(ctx, "/bin/sh", "-c", "dd if=/dev/zero bs=4096 count=128 2>/dev/null | tr '\\0' 'a'")
	out, err := Output(ctx, bigCmd)
	if err != nil {
		t.Fatalf("large stdout failed: %v", err)
	}
	if len(out) != 512*1024 {
		t.Fatalf("expected 524288 bytes, got %d", len(out))
	}

	// 同名环境变量后者覆盖前者，与 os/exec 一致。
	envCmd := exec.CommandContext(ctx, "/bin/sh", "-c", "printf '%s' \"$POSSE_TEST_DUP\"")
	envCmd.Env = append(envCmd.Environ(), "POSSE_TEST_DUP=first", "POSSE_TEST_DUP=second")
	out, err = Output(ctx, envCmd)
	if err != nil {
		t.Fatalf("dup env failed: %v", err)
	}
	if string(out) != "second" {
		t.Fatalf("expected last env value 'second', got %q", string(out))
	}
}
