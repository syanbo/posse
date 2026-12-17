package iossim

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// LogEntry 表示单条模拟器实时系统日志。
type LogEntry struct {
	Seq     uint64 `json:"seq"`
	Time    string `json:"time,omitempty"`
	Process string `json:"process,omitempty"`
	Level   string `json:"level,omitempty"` // "debug" | "info" | "warn" | "error"
	Message string `json:"message"`
}

// LogStream 持有正在运行的 `simctl spawn <udid> log stream` 子进程与环形缓冲。
type LogStream struct {
	udid    string
	process string
	cancel  context.CancelFunc
	cmd     *exec.Cmd
	done    chan struct{}

	mu      sync.Mutex
	entries []LogEntry
	nextSeq uint64
	closed  bool
}

const maxLogBufferEntries = 500

// StartLogStream 启动模拟器实时日志流并在后台写入环形缓冲；调用 Close 可立即终止子进程。
func (tc Toolchain) StartLogStream(parent context.Context, udid, process string) (*LogStream, error) {
	ctx, cancel := context.WithCancel(parent)
	args := []string{"spawn", udid, "log", "stream", "--style", "compact"}
	proc := strings.TrimSpace(process)
	if proc != "" {
		escaped := strings.ReplaceAll(proc, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		args = append(args, "--predicate", fmt.Sprintf(`process CONTAINS[cd] "%s"`, escaped))
	}

	var cmd *exec.Cmd
	if tc.SimctlPath != "" {
		cmd = exec.CommandContext(ctx, tc.SimctlPath, args...)
	} else {
		cmd = exec.CommandContext(ctx, "xcrun", append([]string{"simctl"}, args...)...)
	}
	cmd.Env = tc.envWithDeveloperDir()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}

	ls := &LogStream{
		udid:    udid,
		process: proc,
		cancel:  cancel,
		cmd:     cmd,
		done:    make(chan struct{}),
	}
	go func() {
		defer close(ls.done)
		defer func() {
			_ = cmd.Wait()
			ls.mu.Lock()
			ls.closed = true
			ls.mu.Unlock()
		}()
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if line == "" || strings.HasPrefix(line, "Filtering the log data") || strings.HasPrefix(line, "Timestamp ") {
				continue
			}
			entry := parseCompactLogLine(line)
			ls.mu.Lock()
			ls.nextSeq++
			entry.Seq = ls.nextSeq
			ls.entries = append(ls.entries, entry)
			if len(ls.entries) > maxLogBufferEntries {
				ls.entries = ls.entries[len(ls.entries)-maxLogBufferEntries:]
			}
			ls.mu.Unlock()
		}
	}()
	return ls, nil
}

func (ls *LogStream) ProcessFilter() string { return ls.process }

// Poll 返回所有 Seq > afterSeq 的日志条目和最新序号。
func (ls *LogStream) Poll(afterSeq uint64) ([]LogEntry, uint64) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if len(ls.entries) == 0 {
		return nil, ls.nextSeq
	}
	out := make([]LogEntry, 0, len(ls.entries))
	for _, e := range ls.entries {
		if e.Seq > afterSeq {
			out = append(out, e)
		}
	}
	return out, ls.nextSeq
}

// Close 优雅停止底层 simctl spawn 子进程：先发 SIGINT 让 simctl 通知模拟器内 log stream 退出，超时再强杀。
func (ls *LogStream) Close() {
	if ls == nil {
		return
	}
	if ls.cmd != nil && ls.cmd.Process != nil {
		_ = ls.cmd.Process.Signal(os.Interrupt)
		select {
		case <-ls.done:
			ls.cancel()
			return
		case <-time.After(600 * time.Millisecond):
		}
	}
	ls.cancel()
	if ls.cmd != nil && ls.cmd.Process != nil {
		_ = ls.cmd.Process.Kill()
	}
	select {
	case <-ls.done:
	case <-time.After(300 * time.Millisecond):
	}
}

// parseCompactLogLine 解析 macOS/iOS `log stream --style compact` 单行输出。
// 典型格式: "2026-12-17 18:10:01.123 Df SpringBoard[1234:5678] [cat] message..."
func parseCompactLogLine(line string) LogEntry {
	fields := strings.Fields(line)
	if len(fields) < 4 {
		return LogEntry{Level: "info", Message: line}
	}
	ts := fields[1]
	if dot := strings.IndexByte(ts, '.'); dot > 0 && len(ts) > dot+4 {
		ts = ts[:dot+4]
	}
	level := "info"
	switch fields[2] {
	case "E", "Er", "F", "Ft":
		level = "error"
	case "W", "Wr":
		level = "warn"
	case "Db", "D":
		level = "debug"
	}
	procToken := fields[3]
	proc := procToken
	if idx := strings.IndexByte(proc, '['); idx > 0 {
		proc = proc[:idx]
	}
	msg := line
	if pos := strings.Index(line, procToken); pos >= 0 {
		msg = strings.TrimSpace(line[pos+len(procToken):])
	}
	return LogEntry{
		Time:    ts,
		Process: proc,
		Level:   level,
		Message: msg,
	}
}
