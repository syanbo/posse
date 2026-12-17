package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"sync"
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
	subCtx, subCancel := context.WithCancel(rpc.WithPeerPID(context.Background(), os.Getpid()))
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

type fakeDaemonClipboard struct {
	mu    sync.Mutex
	count int64
	item  desk.ClipboardItem
	ok    bool
}

func (f *fakeDaemonClipboard) ChangeCount() (int64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.count, true
}

func (f *fakeDaemonClipboard) Read() (desk.ClipboardItem, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.ok {
		return desk.ClipboardItem{}, false
	}
	return f.item, true
}

func (f *fakeDaemonClipboard) Write(item desk.ClipboardItem) (int64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count++
	f.item = item
	f.ok = true
	return f.count, true
}

func (f *fakeDaemonClipboard) setUserCopy(mime string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count++
	f.item = desk.ClipboardItem{MIME: mime, Data: data, Hash: desk.ClipboardHash(mime, data)}
	f.ok = true
}

// TestDeskWatchBidirectionalClipboardSync 验证受鉴权 desk.watch.open 双向控制流的剪贴板同步（绕过 desktopOperation 缓存，不回环）。
func TestDeskWatchBidirectionalClipboardSync(t *testing.T) {
	if !deskHostSupported("darwin", Edition) {
		t.Skip("desk.v1 not advertised in this edition")
	}
	cb := &fakeDaemonClipboard{
		count: 5,
		item:  desk.ClipboardItem{MIME: desk.ClipboardMIMEText, Data: []byte("stale")},
		ok:    true,
	}
	d := &Daemon{instanceID: "inst-cb"}
	d.desk.clipboard = cb
	var spawnedArgs []string
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		spawnedArgs = append([]string(nil), args...)
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})
	d.desktop.mu.Lock()
	d.desktop.concurrent = map[string]*desktopSession{
		"client-cb": {clientID: "client-cb", label: "MacBook", epoch: 1, expires: time.Now().Add(time.Minute)},
	}
	d.desktop.mu.Unlock()

	srvConn, cliConn := net.Pipe()
	defer cliConn.Close()

	params, _ := json.Marshal(deskWatchOpenParams{
		Desktop:    &rpc.DesktopIdentity{ClientID: "client-cb", InstanceID: "inst-cb", Epoch: 1},
		Device:     "MacBook",
		Width:      1920,
		Height:     1080,
		HideCursor: true,
		Audio:      true,
		Clipboard:  true,
	})
	openDone := make(chan error, 1)
	go func() {
		openDone <- d.deskWatchOpen(context.Background(), params, srvConn, bufio.NewReader(srvConn))
		srvConn.Close()
	}()

	cliReader := bufio.NewReader(cliConn)
	line, err := cliReader.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read ready: %v", err)
	}
	var readyResp struct {
		Result deskWatchReadyEvent `json:"result"`
	}
	if err := json.Unmarshal(line, &readyResp); err != nil {
		t.Fatalf("unmarshal ready: %v", err)
	}
	if !readyResp.Result.Cursor || !readyResp.Result.Audio || !readyResp.Result.Clipboard {
		t.Fatalf("expected Wave 2B capabilities advertised, got %+v", readyResp.Result)
	}
	joined := strings.Join(spawnedArgs, " ")
	if !strings.Contains(joined, "--hide-cursor") || !strings.Contains(joined, "--audio") {
		t.Fatalf("expected helper args to include --hide-cursor and --audio, got %q", joined)
	}

	// 1. 远端主机用户复制文本 -> 观看端应从控制流收到 clipboard 事件
	cb.setUserCopy(desk.ClipboardMIMEText, []byte("copied-on-remote-mac"))
	var gotEv deskWatchClipboardMsg
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = cliConn.SetReadDeadline(deadline)
		l, rerr := cliReader.ReadBytes('\n')
		if rerr != nil {
			t.Fatalf("read stream event: %v", rerr)
		}
		var ev deskWatchClipboardMsg
		if json.Unmarshal(l, &ev) == nil && ev.Type == "clipboard" {
			gotEv = ev
			break
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(gotEv.DataB64)
	if err != nil || gotEv.MIME != desk.ClipboardMIMEText || !bytes.Equal(decoded, []byte("copied-on-remote-mac")) {
		t.Fatalf("got remote clipboard = (%+v, %q, %v)", gotEv, string(decoded), err)
	}

	// 2. 观看端通过同一双向控制流写入文本 -> 远端剪贴板同步更新
	msgBytes, _ := json.Marshal(deskWatchClipboardMsg{
		Type:    "clipboard",
		MIME:    desk.ClipboardMIMEText,
		DataB64: base64.StdEncoding.EncodeToString([]byte("copied-on-viewer-mac")),
		Hash:    desk.ClipboardHash(desk.ClipboardMIMEText, []byte("copied-on-viewer-mac")),
	})
	if _, err := cliConn.Write(append(msgBytes, '\n')); err != nil {
		t.Fatalf("write viewer clipboard: %v", err)
	}
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		item, ok := cb.Read()
		if ok && bytes.Equal(item.Data, []byte("copied-on-viewer-mac")) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if item, ok := cb.Read(); !ok || !bytes.Equal(item.Data, []byte("copied-on-viewer-mac")) {
		t.Fatalf("remote clipboard not updated, got (%+v, %v)", item, ok)
	}

	// 3. SF-3：观看端发送 clipboard_toggle(false) 暂停同步，暂停期间远端复制不得推送且不污染 lastHash；
	// 恢复 clipboard_toggle(true) 后再次复制新内容照常推送。
	off := false
	toggleOff, _ := json.Marshal(deskWatchClipboardMsg{Type: "clipboard_toggle", Enabled: &off})
	if _, err := cliConn.Write(append(toggleOff, '\n')); err != nil {
		t.Fatalf("write clipboard_toggle off: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	cb.setUserCopy(desk.ClipboardMIMEText, []byte("secret-while-paused"))
	_ = cliConn.SetReadDeadline(time.Now().Add(600 * time.Millisecond))
	if extraLine, rerr := cliReader.ReadBytes('\n'); rerr == nil && bytes.Contains(extraLine, []byte("secret-while-paused")) {
		t.Fatalf("paused clipboard leaked remote copy: %s", extraLine)
	}
	on := true
	toggleOn, _ := json.Marshal(deskWatchClipboardMsg{Type: "clipboard_toggle", Enabled: &on})
	if _, err := cliConn.Write(append(toggleOn, '\n')); err != nil {
		t.Fatalf("write clipboard_toggle on: %v", err)
	}
	time.Sleep(80 * time.Millisecond)
	// 恢复后再次复制相同内容或新内容均应能正常推送（验证暂停期未提前把该哈希锁死）
	cb.setUserCopy(desk.ClipboardMIMEText, []byte("resumed-copy"))
	var resumedEv deskWatchClipboardMsg
	deadline2 := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline2) {
		_ = cliConn.SetReadDeadline(deadline2)
		l, rerr := cliReader.ReadBytes('\n')
		if rerr != nil {
			t.Fatalf("read resumed clipboard event: %v", rerr)
		}
		var ev deskWatchClipboardMsg
		if json.Unmarshal(l, &ev) == nil && ev.Type == "clipboard" {
			resumedEv = ev
			break
		}
	}
	dec2, err := base64.StdEncoding.DecodeString(resumedEv.DataB64)
	if err != nil || !bytes.Equal(dec2, []byte("resumed-copy")) {
		t.Fatalf("resumed clipboard = (%+v, %q, %v), want resumed-copy", resumedEv, string(dec2), err)
	}

	cliConn.Close()
	select {
	case err := <-openDone:
		if err != nil {
			t.Fatalf("deskWatchOpen exit: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("deskWatchOpen did not exit")
	}
}
