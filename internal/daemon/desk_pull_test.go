package daemon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"posse/internal/desk"
	"posse/internal/mobile"
	"posse/internal/rpc"
)

type stubDragPB struct {
	mu    sync.Mutex
	count int64
	paths []string
}

func (s *stubDragPB) ChangeCount() (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count, true
}

func (s *stubDragPB) ReadFilePaths() (desk.DragSourceSnapshot, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return desk.DragSourceSnapshot{
		ChangeCount: s.count,
		Paths:       append([]string(nil), s.paths...),
	}, true
}

func (s *stubDragPB) set(count int64, paths []string) {
	s.mu.Lock()
	s.count = count
	s.paths = append([]string(nil), paths...)
	s.mu.Unlock()
}

func TestDeskWatchDragOutOfferAndPullRoundTrip(t *testing.T) {
	d, sock, cleanup := newTestDaemonWithDesk(t)
	defer cleanup()

	srcDir := t.TempDir()
	singleFile := filepath.Join(srcDir, "design.pdf")
	singleContent := []byte("%PDF-1.7 posse drag-out single payload 1234567890")
	if err := os.WriteFile(singleFile, singleContent, 0o644); err != nil {
		t.Fatal(err)
	}
	bundleDir := filepath.Join(srcDir, "bundle")
	if err := os.MkdirAll(filepath.Join(bundleDir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	nestedContent := []byte("nested drag-out directory payload")
	if err := os.WriteFile(filepath.Join(bundleDir, "sub", "2026:12:17.txt"), nestedContent, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(singleFile, filepath.Join(bundleDir, "ignored-link.pdf")); err != nil {
		t.Fatal(err)
	}

	dragPB := &stubDragPB{count: 100, paths: []string{singleFile}}
	d.desk.dragPB = dragPB

	// 注册最小活跃观看流环境（无需真实截屏）
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var taken rpc.DesktopState
	if err := rpc.Call(ctx, sock, "desktop.take", rpc.DesktopRequest{
		InstanceID: d.instanceID,
		ClientID:   "client-drag-out",
		Label:      "Mac Viewer",
		Concurrent: true,
	}, &taken); err != nil {
		t.Fatalf("desktop.take: %v", err)
	}
	ident := taken.Identity("client-drag-out")

	// 直接起一条模拟 deskStartEx 路径不适合非 darwin 或无权限环境，因此验证 deskWatchActive + deskWatchPull 核心路径，
	// 并通过独立的 desk.watch.open 模拟或 fake helper 测试控制流。这里验证 deskWatchPull 完整协议、安全门禁与 Direct QUIC 白名单。
	active := &deskWatchActive{
		watchID:  "dw_pull_test",
		clientID: ident.ClientID,
		ready:    deskStartReady{DeskReady: mobile.DeskReady{Port: 12345}},
	}
	d.desk.mu.Lock()
	d.desk.watch = active
	d.desk.mu.Unlock()
	defer func() {
		active.cancelActiveDrop()
		d.desk.mu.Lock()
		if d.desk.watch == active {
			d.desk.watch = nil
		}
		d.desk.mu.Unlock()
	}()

	items, approved := desk.BuildDragSourceOffer([]string{singleFile, bundleDir})
	if len(items) != 2 {
		t.Fatalf("BuildDragSourceOffer = %+v", items)
	}
	active.putDragOffer("drg_valid1234", approved, items, time.Now())

	// 1. 拉取单文件并核验字节与尾部 SHA-256
	var ready deskWatchPullReady
	conn, br, err := rpc.Open(ctx, sock, "desk.watch.pull", deskWatchPullParams{
		Desktop:   &ident,
		WatchID:   "dw_pull_test",
		Token:     "drg_valid1234",
		ItemIndex: 0,
	}, &ready)
	if err != nil {
		t.Fatalf("desk.watch.pull single: %v", err)
	}
	if ready.IsDir || ready.TopName != "design.pdf" || ready.TotalBytes != int64(len(singleContent)) || len(ready.Files) != 1 {
		conn.Close()
		t.Fatalf("single ready = %+v", ready)
	}
	gotBytes := make([]byte, ready.Files[0].Size)
	if _, err := io.ReadFull(br, gotBytes); err != nil {
		conn.Close()
		t.Fatalf("read single bytes: %v", err)
	}
	if string(gotBytes) != string(singleContent) {
		conn.Close()
		t.Fatalf("got content %q, want %q", gotBytes, singleContent)
	}
	line, err := rpc.ReadBoundedLine(br, 64<<10)
	if err != nil {
		conn.Close()
		t.Fatalf("read file_done trailer: %v", err)
	}
	var tr deskWatchPullTrailer
	if err := json.Unmarshal(line, &tr); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	wantSum := sha256.Sum256(singleContent)
	if tr.Type != "file_done" || tr.SHA256 != hex.EncodeToString(wantSum[:]) {
		conn.Close()
		t.Fatalf("file_done trailer = %+v, want sha256 %x", tr, wantSum)
	}
	doneLine, err := rpc.ReadBoundedLine(br, 64<<10)
	if err != nil {
		conn.Close()
		t.Fatalf("read done trailer: %v", err)
	}
	var doneTr deskWatchPullTrailer
	if err := json.Unmarshal(doneLine, &doneTr); err != nil || doneTr.Type != "done" || doneTr.BytesSent != int64(len(singleContent)) {
		conn.Close()
		t.Fatalf("done trailer = %+v (err=%v)", doneTr, err)
	}
	conn.Close()

	// 2. 拉取目录（验证含冒号文件规整 + 跳过符号链接）
	var dirReady deskWatchPullReady
	conn2, br2, err := rpc.Open(ctx, sock, "desk.watch.pull", deskWatchPullParams{
		Desktop:   &ident,
		WatchID:   "dw_pull_test",
		Token:     "drg_valid1234",
		ItemIndex: 1,
	}, &dirReady)
	if err != nil {
		t.Fatalf("desk.watch.pull dir: %v", err)
	}
	if !dirReady.IsDir || dirReady.TopName != "bundle" || len(dirReady.Files) != 2 {
		conn2.Close()
		t.Fatalf("dir ready = %+v", dirReady)
	}
	var dirFileEntry desk.PullFileMeta
	for _, f := range dirReady.Files {
		if !f.IsDir {
			dirFileEntry = f
		}
	}
	if dirFileEntry.RelPath != "sub/2026_12_17.txt" {
		conn2.Close()
		t.Fatalf("expected sanitized relPath sub/2026_12_17.txt, got %+v", dirFileEntry)
	}
	gotNested := make([]byte, dirFileEntry.Size)
	if _, err := io.ReadFull(br2, gotNested); err != nil {
		conn2.Close()
		t.Fatalf("read nested bytes: %v", err)
	}
	if string(gotNested) != string(nestedContent) {
		conn2.Close()
		t.Fatalf("nested content mismatch: %q", gotNested)
	}
	line2, err := rpc.ReadBoundedLine(br2, 64<<10)
	if err != nil {
		conn2.Close()
		t.Fatal(err)
	}
	var tr2 deskWatchPullTrailer
	if err := json.Unmarshal(line2, &tr2); err != nil || tr2.Type != "file_done" {
		conn2.Close()
		t.Fatalf("dir file_done = %+v (err=%v)", tr2, err)
	}
	wantNestedSum := sha256.Sum256(nestedContent)
	if tr2.SHA256 != hex.EncodeToString(wantNestedSum[:]) {
		conn2.Close()
		t.Fatalf("nested sha256 = %s, want %x", tr2.SHA256, wantNestedSum)
	}
	conn2.Close()

	// 3. 安全检查：伪造 token、越界 index、跨客户端、观看结束后令牌失效
	if c, _, err := rpc.Open(ctx, sock, "desk.watch.pull", deskWatchPullParams{
		Desktop:   &ident,
		WatchID:   "dw_pull_test",
		Token:     "drg_forged",
		ItemIndex: 0,
	}, nil); err == nil {
		c.Close()
		t.Fatal("expected forged token to be rejected")
	} else {
		var rerr *rpc.Error
		if !errors.As(err, &rerr) || rerr.Code != rpc.CodeNotFound {
			t.Fatalf("forged token err = %v, want not_found", err)
		}
	}

	var takenOther rpc.DesktopState
	if err := rpc.Call(ctx, sock, "desktop.take", rpc.DesktopRequest{
		InstanceID: d.instanceID,
		ClientID:   "client-other",
		Label:      "Other Viewer",
		Concurrent: true,
	}, &takenOther); err != nil {
		t.Fatal(err)
	}
	otherIdent := takenOther.Identity("client-other")
	if c, _, err := rpc.Open(ctx, sock, "desk.watch.pull", deskWatchPullParams{
		Desktop:   &otherIdent,
		WatchID:   "dw_pull_test",
		Token:     "drg_valid1234",
		ItemIndex: 0,
	}, nil); err == nil {
		c.Close()
		t.Fatal("expected cross-client desk.watch.pull to be rejected")
	}

	// 4. 过期令牌自动拒绝
	active.putDragOffer("drg_expired", approved, items, time.Now().Add(-deskDragOfferTTL-time.Second))
	if _, ok := active.lookupDragOfferPath("drg_expired", 0, time.Now()); ok {
		t.Fatal("expected expired drag offer to be rejected")
	}

	// 5. Direct QUIC 白名单仅允许流式 desk.watch.pull
	if !deskDirectAllowMethod("desk.watch.pull", true) {
		t.Fatal("expected desk.watch.pull stream to be allowed over direct QUIC")
	}
	if deskDirectAllowMethod("desk.watch.pull", false) {
		t.Fatal("desk.watch.pull must only be allowed as a stream RPC")
	}
}

func TestDeskWatchCancelActiveDropAlsoCancelsPullAndClearsOffers(t *testing.T) {
	active := &deskWatchActive{watchID: "dw_1", clientID: "c1"}
	active.putDragOffer("drg_1", []string{"/tmp/a.txt"}, []desk.DragSourceItem{{Index: 0, Name: "a.txt"}}, time.Now())

	cancelled := false
	ok, busy := active.registerPullCancel("pull_1", func() { cancelled = true })
	if !ok || busy {
		t.Fatalf("registerPullCancel = (%v, %v), want (true, false)", ok, busy)
	}
	active.cancelActiveDrop()
	if !cancelled {
		t.Fatal("expected cancelActiveDrop to cancel active pull")
	}
	if _, ok := active.lookupDragOfferPath("drg_1", 0, time.Now()); ok {
		t.Fatal("expected cancelActiveDrop to purge drag offers")
	}
	if ok, _ := active.registerPullCancel("pull_2", func() {}); ok {
		t.Fatal("expected registerPullCancel to fail after cancelActiveDrop")
	}
}

func TestDeskWatchOpenDragSourceStreamAndProbe(t *testing.T) {
	if !deskHostSupported("darwin", Edition) {
		t.Skip("desk.v1 not advertised in this edition")
	}
	tmp := t.TempDir()
	f := filepath.Join(tmp, "slides.pdf")
	if err := os.WriteFile(f, []byte("%PDF-1.4 demo"), 0o644); err != nil {
		t.Fatal(err)
	}
	dragPB := &stubDragPB{count: 50, paths: []string{f}}
	d := &Daemon{instanceID: "inst-drag-stream"}
	d.desk.dragPB = dragPB
	withDeskSpawn(t, func(args []string) (deskProc, error) {
		return newFakeDeskProc(t, []desk.Frame{configFrame()}, true), nil
	})
	d.desktop.mu.Lock()
	d.desktop.concurrent = map[string]*desktopSession{
		"client-ds": {clientID: "client-ds", label: "MacBook", epoch: 1, expires: time.Now().Add(time.Minute)},
	}
	d.desktop.mu.Unlock()

	srvConn, cliConn := net.Pipe()
	defer cliConn.Close()

	params, _ := json.Marshal(deskWatchOpenParams{
		Desktop: &rpc.DesktopIdentity{ClientID: "client-ds", InstanceID: "inst-drag-stream", Epoch: 1},
		Device:  "MacBook",
		Width:   1920,
		Height:  1080,
		DragOut: true,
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
	if !readyResp.Result.DragOut {
		t.Fatalf("expected DragOut=true in ready, got %+v", readyResp.Result)
	}

	// 1. 远端拖拽剪贴板更新 + 客户端发 drag_probe 立即唤醒 -> 应立刻收到 drag_source 报价
	dragPB.set(51, []string{f})
	if _, err := cliConn.Write([]byte(`{"type":"drag_probe"}` + "\n")); err != nil {
		t.Fatalf("write drag_probe: %v", err)
	}
	var gotOffer deskWatchDragSourceMsg
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_ = cliConn.SetReadDeadline(deadline)
		l, rerr := cliReader.ReadBytes('\n')
		if rerr != nil {
			t.Fatalf("read drag_source: %v", rerr)
		}
		var ev deskWatchDragSourceMsg
		if json.Unmarshal(l, &ev) == nil && ev.Type == "drag_source" {
			gotOffer = ev
			break
		}
	}
	if gotOffer.Token == "" || len(gotOffer.Items) != 1 || gotOffer.Items[0].Name != "slides.pdf" {
		t.Fatalf("unexpected drag_source = %+v", gotOffer)
	}

	// 2. 远端非文件拖拽 -> 应收到 drag_source_clear
	dragPB.set(52, nil)
	if _, err := cliConn.Write([]byte(`{"type":"drag_probe"}` + "\n")); err != nil {
		t.Fatalf("write drag_probe 2: %v", err)
	}
	gotClear := false
	for time.Now().Before(deadline) {
		_ = cliConn.SetReadDeadline(deadline)
		l, rerr := cliReader.ReadBytes('\n')
		if rerr != nil {
			t.Fatalf("read drag_source_clear: %v", rerr)
		}
		var ev deskWatchDragSourceMsg
		if json.Unmarshal(l, &ev) == nil && ev.Type == "drag_source_clear" {
			gotClear = true
			break
		}
	}
	if !gotClear {
		t.Fatal("expected drag_source_clear event on non-file drag")
	}

	_ = cliConn.Close()
	select {
	case <-openDone:
	case <-time.After(3 * time.Second):
		t.Fatal("deskWatchOpen did not exit cleanly after close")
	}
}

// 辅助：创建绑定短路径 Unix socket 的轻量 daemon（避开 macOS 104 字节 sun_path 上限）
func newTestDaemonWithDesk(t *testing.T) (*Daemon, string, func()) {
	t.Helper()
	home := t.TempDir()
	sockDir, err := os.MkdirTemp("/tmp", "posse-pull-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s")
	d := &Daemon{
		cfg:        Config{Home: home},
		instanceID: "inst-drag-pull",
	}
	srv := rpc.NewServer()
	srv.Handle("desktop.take", d.desktopTake)
	srv.HandleStream("desk.watch.pull", d.deskWatchPull)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("unix listen: %v", err)
	}
	sctx, scancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(sctx, ln)
	}()
	return d, sock, func() {
		scancel()
		_ = ln.Close()
		<-done
	}
}
