package desk

import (
	"fmt"
	"os"
	"os/exec"

	"posse/internal/spawn"
)

// Proc 是桌面子进程。Frames 是它写来的帧，关掉 Control 它就退出。
type Proc struct {
	Frames  *os.File
	Control *os.File
	Pid     int

	proc *os.Process
	done chan struct{}
	err  error
}

// Spawn 拉起 desk helper。授权归属走 internal/spawn，子进程按自己的签名认。
// 当常驻进程运行在 runtime 副本中时，优先改用内容完全一致的原安装 .app 路径启动，
// 避免 macOS replayd 按版本副本 URL 记录 ScreenCaptureKit 审批导致每次升级重弹。
func Spawn(args []string) (*Proc, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	exe = spawn.OriginExecutable(exe)
	controlR, controlW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	frameR, frameW, err := os.Pipe()
	if err != nil {
		controlR.Close()
		controlW.Close()
		return nil, err
	}
	cmd := exec.Command(exe, append([]string{"desk", "helper"}, args...)...)
	cmd.Stdin = controlR
	cmd.Stdout = frameW
	cmd.Stderr = os.Stderr
	proc, err := spawn.Start(cmd)
	controlR.Close()
	frameW.Close()
	if err != nil {
		controlW.Close()
		frameR.Close()
		return nil, err
	}
	p := &Proc{Frames: frameR, Control: controlW, Pid: proc.Pid, proc: proc, done: make(chan struct{})}
	go func() {
		state, err := proc.Wait()
		if err == nil && state.ExitCode() != 0 {
			err = fmt.Errorf("desk: helper exited %d", state.ExitCode())
		}
		p.err = err
		close(p.done)
	}()
	return p, nil
}

// Kill 杀掉子进程，给卡住、关控制管道也不退出的时候用。
func (p *Proc) Kill() error { return p.proc.Kill() }

// Wait 等子进程结束。
func (p *Proc) Wait() error {
	<-p.done
	return p.err
}
