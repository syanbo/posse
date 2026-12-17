package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"posse/internal/desk"
	"posse/internal/mobile"
	"posse/internal/rpc"
)

// TestDeskForceTakeoverPreservesScreenSaverContinuity 验证 Force:true 原子抢占（MF-3）：
// 旧手机收到 end(reason="taken_over")，本机 desk.subscribe 绝不收到空 Viewer:""，避免误触自动重锁或闪现桌面。
func TestDeskForceTakeoverPreservesScreenSaverContinuity(t *testing.T) {
	d := &Daemon{}
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})

	// 挂载本机 GUI desk.subscribe 监听所有 viewer 变更事件
	srvConn, cliConn := net.Pipe()
	defer srvConn.Close()
	defer cliConn.Close()
	subCtx, subCancel := context.WithCancel(context.Background())
	defer subCancel()
	go func() { _ = d.deskSubscribe(subCtx, nil, srvConn, bufio.NewReader(srvConn)) }()

	subReader := bufio.NewReader(cliConn)
	// 读订阅响应 + 初始 snapshot
	if _, err := subReader.ReadBytes('\n'); err != nil {
		t.Fatal(err)
	}
	if _, err := subReader.ReadBytes('\n'); err != nil {
		t.Fatal(err)
	}

	localEvents := make(chan deskLocalEvent, 16)
	go func() {
		for {
			line, err := subReader.ReadBytes('\n')
			if err != nil {
				return
			}
			var ev deskLocalEvent
			if json.Unmarshal(line, &ev) == nil {
				localEvents <- ev
			}
		}
	}()

	phoneEvents := make(chan mobile.DeskEvent, 8)
	phoneCtx, phoneCancel := context.WithCancel(context.Background())
	defer phoneCancel()
	phoneReq := deskRequest()
	phoneReq.Device = "iPhone"
	if _, err := d.deskStart(phoneCtx, phoneReq, func(e mobile.DeskEvent) { phoneEvents <- e }); err != nil {
		t.Fatalf("phone deskStart: %v", err)
	}
	ev1 := <-localEvents
	if ev1.Event != "viewer" || ev1.Viewer != "iPhone" {
		t.Fatalf("first local event = %+v, want viewer iPhone", ev1)
	}

	// 新 Mac 带 Force:true 接管
	macEvents := make(chan mobile.DeskEvent, 8)
	macCtx, macCancel := context.WithCancel(context.Background())
	defer macCancel()
	macReq := deskStartRequest{
		DeskRequest:      deskRequest(),
		MaxLongEdge:      5120,
		DirectMaxBitrate: desk.DesktopMaxBitrate,
		Force:            true,
	}
	macReq.Device = "MacBook Pro"
	if _, err := d.deskStartEx(macCtx, macReq, func(e mobile.DeskEvent) { macEvents <- e }); err != nil {
		t.Fatalf("mac Force deskStartEx: %v", err)
	}

	// 旧手机必须收到 taken_over
	gotTakenOver := false
	deadline := time.After(3 * time.Second)
	for !gotTakenOver {
		select {
		case e := <-phoneEvents:
			if e.Type == "end" {
				if e.Reason != "taken_over" {
					t.Fatalf("phone end reason = %q, want taken_over", e.Reason)
				}
				gotTakenOver = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for phone taken_over event")
		}
	}

	// 本机 GUI 收到的下一个 viewer 事件必须直接是 "MacBook Pro"，中间绝不能出现空 Viewer:""！
	select {
	case ev2 := <-localEvents:
		if ev2.Event != "viewer" || ev2.Viewer != "MacBook Pro" {
			t.Fatalf("takeover local event = %+v, want direct transition to MacBook Pro without empty viewer", ev2)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for new viewer local event")
	}

	// 验证 desk.status 诊断返回活跃观看者与脱敏指标（Serve 在独立 goroutine 注册 statsFn）
	var st DeskStatusInfo
	for range 20 {
		rawStatus, err := d.deskStatusRPC(context.Background(), nil)
		if err != nil {
			t.Fatalf("deskStatusRPC: %v", err)
		}
		st = rawStatus.(DeskStatusInfo)
		if st.Stats != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !st.Active || st.Viewer != "MacBook Pro" || st.Stats == nil {
		t.Fatalf("deskStatusRPC = %+v", st)
	}
}

// TestDeskWatchAuthAndCrossClientIsolation 验证 MF-4：
// desk.watch.open 拒无租约调用；跨 ClientID 调用 desk.watch.* 被拒绝；租约释放自动停采。
func TestDeskWatchAuthAndCrossClientIsolation(t *testing.T) {
	d := &Daemon{instanceID: "inst-1"}
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})

	// 1. 缺 DesktopIdentity 必须被拒绝
	c1, c2 := net.Pipe()
	err := d.deskWatchOpen(context.Background(), json.RawMessage(`{"width":1920,"height":1080}`), c1, bufio.NewReader(c1))
	c1.Close()
	c2.Close()
	if err == nil || !strings.Contains(err.Error(), "desktop identity") {
		t.Fatalf("expected desktop identity error, got %v", err)
	}

	// 2. 注册两个并发桌面租约 client-A 与 client-B
	d.desktop.mu.Lock()
	d.desktop.concurrent = map[string]*desktopSession{
		"client-A": {clientID: "client-A", label: "Mac A", epoch: 1, expires: time.Now().Add(time.Minute)},
		"client-B": {clientID: "client-B", label: "Mac B", epoch: 2, expires: time.Now().Add(time.Minute)},
	}
	d.desktop.mu.Unlock()

	srvConn, cliConn := net.Pipe()
	defer cliConn.Close()
	openDone := make(chan error, 1)
	go func() {
		params, _ := json.Marshal(deskWatchOpenParams{
			Desktop: &rpc.DesktopIdentity{ClientID: "client-A", InstanceID: "inst-1", Epoch: 1},
			Width:   2560,
			Height:  1440,
			Codecs:  []string{"hevc"},
		})
		openDone <- d.deskWatchOpen(context.Background(), params, srvConn, bufio.NewReader(srvConn))
		srvConn.Close()
	}()

	r := bufio.NewReader(cliConn)
	line, err := r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read ready line: %v", err)
	}
	var resp struct {
		Result deskWatchReadyEvent `json:"result"`
	}
	if err := json.Unmarshal(line, &resp); err != nil || resp.Result.WatchID == "" || resp.Result.SecretB64 == "" {
		t.Fatalf("unexpected ready response: %s (%v)", line, err)
	}

	// 2b. desk.openSettings 必须拒绝白名单外的任意 pane 参数
	if _, err := d.deskOpenSettingsRPC(context.Background(), json.RawMessage(`{"pane":"arbitrary"}`)); err == nil {
		t.Fatal("deskOpenSettingsRPC accepted non-whitelisted pane")
	}

	// 3. client-B 未传 Force 打开必须返回结构化 *rpc.Error{Code: rpc.CodeBusy}（防止被包成 internal）
	cb1, cb2 := net.Pipe()
	busyParams, _ := json.Marshal(deskWatchOpenParams{
		Desktop: &rpc.DesktopIdentity{ClientID: "client-B", InstanceID: "inst-1", Epoch: 2},
		Width:   1920,
		Height:  1080,
	})
	busyErr := d.deskWatchOpen(context.Background(), busyParams, cb1, bufio.NewReader(cb1))
	cb1.Close()
	cb2.Close()
	var rerr *rpc.Error
	if !errors.As(busyErr, &rerr) || rerr.Code != rpc.CodeBusy {
		t.Fatalf("expected *rpc.Error{Code: busy}, got %T (%v)", busyErr, busyErr)
	}

	// 4. client-B 尝试越权操控 client-A 的 watchID 必须被拒绝
	ctxB := context.WithValue(context.Background(), desktopCallContext{}, desktopRequestContext{
		identity: rpc.DesktopIdentity{ClientID: "client-B", InstanceID: "inst-1", Epoch: 2},
	})
	dispReq, _ := json.Marshal(map[string]any{"watchId": resp.Result.WatchID, "id": 1})
	if _, err := d.deskWatchDisplay(ctxB, dispReq); err == nil {
		t.Fatal("expected cross-client desk.watch.display to be rejected")
	}

	// 4. client-A 正常调用 desk.watch.fps 应成功
	ctxA := context.WithValue(context.Background(), desktopCallContext{}, desktopRequestContext{
		identity: rpc.DesktopIdentity{ClientID: "client-A", InstanceID: "inst-1", Epoch: 1},
	})
	fpsReq, _ := json.Marshal(map[string]any{"watchId": resp.Result.WatchID, "fps": 120})
	if _, err := d.deskWatchFPS(ctxA, fpsReq); err != nil {
		t.Fatalf("client-A desk.watch.fps failed: %v", err)
	}

	// 5. 关闭流应自动停止采集并清理 active watch
	cliConn.Close()
	select {
	case err := <-openDone:
		if err != nil {
			t.Fatalf("deskWatchOpen returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deskWatchOpen did not exit after client closed stream")
	}
}
