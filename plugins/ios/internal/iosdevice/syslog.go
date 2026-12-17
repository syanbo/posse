package iosdevice

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"
)

// SyslogEntry 表示单条物理 iPhone 实时系统日志（与模拟器 LogEntry JSON 结构对齐）。
type SyslogEntry struct {
	Seq     uint64 `json:"seq"`
	Time    string `json:"time,omitempty"`
	Process string `json:"process,omitempty"`
	Level   string `json:"level,omitempty"` // "debug" | "info" | "warn" | "error"
	Message string `json:"message"`
}

const (
	maxSyslogBuffer       = 500
	maxSyslogPendingBytes = 256 * 1024
)

// SyslogStream 经 USB lockdownd com.apple.syslog_relay 接收真机实时日志流。
type SyslogStream struct {
	udid    string
	process string
	conn    net.Conn
	done    chan struct{}

	mu      sync.Mutex
	entries []SyslogEntry
	nextSeq uint64
	closed  bool
}

// StartSyslogStream 打开物理 iPhone 实时 syslog_relay 并在后台填充 500 条环形缓冲。
func StartSyslogStream(ctx context.Context, udid, process string) (*SyslogStream, error) {
	conn, err := StartLockdownService(ctx, udid, "com.apple.syslog_relay")
	if err != nil {
		return nil, err
	}
	proc := strings.TrimSpace(process)
	procLower := strings.ToLower(proc)
	ss := &SyslogStream{
		udid:    udid,
		process: proc,
		conn:    conn,
		done:    make(chan struct{}),
	}
	go func() {
		defer close(ss.done)
		defer func() {
			_ = conn.Close()
			ss.mu.Lock()
			ss.closed = true
			ss.mu.Unlock()
		}()
		buf := make([]byte, 32*1024)
		var pending string
		for {
			n, rerr := conn.Read(buf)
			if n > 0 {
				var lines []string
				lines, pending = splitSyslogChunk(pending, buf[:n])
				for _, raw := range lines {
					raw = strings.TrimSpace(raw)
					if raw == "" || strings.HasPrefix(raw, "==========") {
						continue
					}
					entry := parseSyslogLine(raw)
					if procLower != "" && !strings.Contains(strings.ToLower(entry.Process), procLower) {
						continue
					}
					ss.mu.Lock()
					ss.nextSeq++
					entry.Seq = ss.nextSeq
					ss.entries = append(ss.entries, entry)
					if len(ss.entries) > maxSyslogBuffer {
						ss.entries = ss.entries[len(ss.entries)-maxSyslogBuffer:]
					}
					ss.mu.Unlock()
				}
			}
			if rerr != nil {
				return
			}
		}
	}()
	return ss, nil
}

func (ss *SyslogStream) ProcessFilter() string { return ss.process }

// Poll 返回 Seq > afterSeq 的增量日志条目与最新序号。
func (ss *SyslogStream) Poll(afterSeq uint64) ([]SyslogEntry, uint64) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if len(ss.entries) == 0 {
		return nil, ss.nextSeq
	}
	out := make([]SyslogEntry, 0, len(ss.entries))
	for _, e := range ss.entries {
		if e.Seq > afterSeq {
			out = append(out, e)
		}
	}
	return out, ss.nextSeq
}

// Close 立即断开 syslog_relay 连接并等待读协程退出。
func (ss *SyslogStream) Close() {
	if ss == nil {
		return
	}
	if ss.conn != nil {
		_ = ss.conn.Close()
	}
	select {
	case <-ss.done:
	case <-time.After(500 * time.Millisecond):
	}
}

// ReadSyslogSnapshot 短暂抓取一段实时 syslog 供 CLI `posse ios logs` 使用。
func ReadSyslogSnapshot(ctx context.Context, udid, process string, dur time.Duration, maxLines int) ([]SyslogEntry, error) {
	if dur <= 0 {
		dur = 1500 * time.Millisecond
	}
	ss, err := StartSyslogStream(ctx, udid, process)
	if err != nil {
		return nil, err
	}
	defer ss.Close()
	timer := time.NewTimer(dur)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
	entries, _ := ss.Poll(0)
	if maxLines > 0 && len(entries) > maxLines {
		entries = entries[len(entries)-maxLines:]
	}
	return entries, nil
}

// splitSyslogChunk 同时按 \x00 与 \n 流式切分 syslog_relay 数据，并对未结束单行缓冲施加 256 KiB 上限。
func splitSyslogChunk(pending string, chunk []byte) ([]string, string) {
	data := pending + string(chunk)
	var lines []string
	start := 0
	for i := 0; i < len(data); i++ {
		if data[i] == 0 || data[i] == '\n' {
			seg := strings.TrimRight(data[start:i], "\r")
			if seg != "" {
				lines = append(lines, seg)
			}
			start = i + 1
		}
	}
	rem := data[start:]
	if len(rem) > maxSyslogPendingBytes {
		lines = append(lines, rem[:maxSyslogPendingBytes])
		rem = ""
	}
	return lines, rem
}

// skipLeadingFields 按空白游标跳过行首前 n 个字段，避免短主机名（如 "1"）在行首时间戳内被 strings.Index 误命中。
func skipLeadingFields(line string, n int) string {
	i := 0
	for range n {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		for i < len(line) && line[i] != ' ' && line[i] != '\t' {
			i++
		}
	}
	return strings.TrimSpace(line[i:])
}

// parseSyslogLine 解析 Apple syslog_relay 单行日志。
// 典型格式: "Dec 17 17:50:12 iPhone SpringBoard(UIKitCore)[62] <Notice>: message..."
func parseSyslogLine(line string) SyslogEntry {
	fields := strings.Fields(line)
	if len(fields) < 5 {
		return SyslogEntry{Level: "info", Message: line}
	}
	ts := fields[2]
	rest := skipLeadingFields(line, 4)
	var proc, level, msg string
	level = "info"
	if colon := strings.Index(rest, ": "); colon > 0 {
		hdr := strings.TrimSpace(rest[:colon])
		msg = strings.TrimSpace(rest[colon+2:])
		if lt := strings.LastIndexByte(hdr, '<'); lt >= 0 {
			if gt := strings.IndexByte(hdr[lt:], '>'); gt > 1 {
				lvl := strings.ToLower(hdr[lt+1 : lt+gt])
				switch lvl {
				case "error", "fault", "critical", "alert", "emergency":
					level = "error"
				case "warning", "warn":
					level = "warn"
				case "debug":
					level = "debug"
				}
			}
			hdr = strings.TrimSpace(hdr[:lt])
		}
		proc = hdr
		if p := strings.IndexAny(proc, "(["); p > 0 {
			proc = proc[:p]
		}
	} else {
		msg = rest
	}
	return SyslogEntry{
		Time:    ts,
		Process: proc,
		Level:   level,
		Message: msg,
	}
}
