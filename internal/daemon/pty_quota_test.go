package daemon

import (
	"context"
	"encoding/json"
	"runtime"
	"testing"
	"time"
)

func TestSystemPTYLimitDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("darwin-only sysctl kern.tty.ptmx_max check")
	}
	limit, ok := systemPTYLimit()
	if !ok || limit <= 0 {
		t.Fatalf("systemPTYLimit() = (%d, %v), want (>0, true)", limit, ok)
	}
}

func TestDaemonStatusReportsPTYUsageAndLimit(t *testing.T) {
	d, w := newTestDaemon(t)

	// 1. 无运行中终端时 active=0，并正确带出系统 PTY 上限
	orig := systemPTYLimitFn
	t.Cleanup(func() { systemPTYLimitFn = orig })
	systemPTYLimitFn = func() (int, bool) { return 511, true }

	resAny, err := d.status(context.Background(), nil)
	if err != nil {
		t.Fatalf("d.status(empty): %v", err)
	}
	st, ok := resAny.(statusResult)
	if !ok {
		t.Fatalf("unexpected status result type %T", resAny)
	}
	if st.PTY == nil || st.PTY.Active != 0 || st.PTY.Limit != 511 {
		t.Fatalf("status.PTY (empty) = %+v, want {Active:0 Limit:511}", st.PTY)
	}

	// 2. 启动 1 个活跃 PTY 终端后 active=1；关闭后回到 0
	s, err := d.startTerminal(w, []string{"/bin/sh", "-c", "exec sleep 30"}, "", 80, 24)
	if err != nil {
		t.Fatalf("startTerminal: %v", err)
	}
	resAny, err = d.status(context.Background(), nil)
	if err != nil {
		t.Fatalf("d.status(running): %v", err)
	}
	st = resAny.(statusResult)
	if st.PTY == nil || st.PTY.Active != 1 || st.PTY.Limit != 511 {
		t.Fatalf("status.PTY (running) = %+v, want {Active:1 Limit:511}", st.PTY)
	}

	// 验证 JSON 序列化字段名为 pty.active / pty.limit
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal statusResult: %v", err)
	}
	var decoded struct {
		PTY *struct {
			Active int `json:"active"`
			Limit  int `json:"limit"`
		} `json:"pty"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal statusResult: %v", err)
	}
	if decoded.PTY == nil || decoded.PTY.Active != 1 || decoded.PTY.Limit != 511 {
		t.Fatalf("decoded JSON pty = %+v, want {Active:1 Limit:511}", decoded.PTY)
	}

	// 关闭终端并从活跃表移除后 active 归零
	s.Close(time.Second)
	d.mu.Lock()
	delete(d.terms, s.ID)
	d.mu.Unlock()

	// 当系统上限读取失败时仅暴露 active，limit 省略（0）
	systemPTYLimitFn = func() (int, bool) { return 0, false }
	resAny, err = d.status(context.Background(), nil)
	if err != nil {
		t.Fatalf("d.status(after close): %v", err)
	}
	st = resAny.(statusResult)
	if st.PTY == nil || st.PTY.Active != 0 || st.PTY.Limit != 0 {
		t.Fatalf("status.PTY (after close) = %+v, want {Active:0 Limit:0}", st.PTY)
	}
}
