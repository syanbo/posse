package daemon

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/desk"
	"posse/internal/rpc"
)

func TestDeskWatchDropEndToEndAndGuards(t *testing.T) {
	dropRoot := t.TempDir()
	d := &Daemon{instanceID: "inst-drop"}
	d.desk.dropDir = dropRoot

	var gotReq desk.DropRequest
	d.desktop.mu.Lock()
	d.desktop.concurrent = map[string]*desktopSession{
		"cli-drop": {clientID: "cli-drop", label: "MacBook", epoch: 1, expires: time.Now().Add(time.Minute)},
	}
	d.desktop.mu.Unlock()
	d.desk.mu.Lock()
	d.desk.watch = &deskWatchActive{
		watchID:  "dw_test_drop",
		clientID: "cli-drop",
		ready: deskStartReady{
			DropFiles: func(_ context.Context, req desk.DropRequest) (desk.DropResult, error) {
				gotReq = req
				return desk.DropResult{DropID: req.DropID, Delivered: true, Operation: 1}, nil
			},
		},
	}
	d.desk.mu.Unlock()

	// 1. 跨客户端 watchId 冒用必须被拦截
	{
		c1, c2 := net.Pipe()
		defer c1.Close()
		defer c2.Close()
		badParams, _ := json.Marshal(deskWatchDropParams{
			Desktop: &rpc.DesktopIdentity{ClientID: "cli-other", InstanceID: "inst-drop", Epoch: 1},
			WatchID: "dw_test_drop",
			Files:   []desk.DropFileMeta{{RelPath: "a.txt", Size: 1, SHA256: "0000000000000000000000000000000000000000000000000000000000000000"}},
		})
		err := d.deskWatchDrop(context.Background(), badParams, c1, bufio.NewReader(c1))
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeReadOnly {
			t.Fatalf("wrong client err = %v, want read_only", err)
		}
	}

	// 2. 路径穿越清单必须被拒绝
	{
		c1, c2 := net.Pipe()
		defer c1.Close()
		defer c2.Close()
		badParams, _ := json.Marshal(deskWatchDropParams{
			Desktop: &rpc.DesktopIdentity{ClientID: "cli-drop", InstanceID: "inst-drop", Epoch: 1},
			WatchID: "dw_test_drop",
			Files:   []desk.DropFileMeta{{RelPath: "../escape.txt", Size: 1, SHA256: "0000000000000000000000000000000000000000000000000000000000000000"}},
		})
		err := d.deskWatchDrop(context.Background(), badParams, c1, bufio.NewReader(c1))
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != rpc.CodeBadRequest {
			t.Fatalf("traversal err = %v, want bad_request", err)
		}
	}

	// 3. 预置同名文件，验证冲突自动重命名 + SHA-256 校验 + 拥塞退让 + DropFiles 回调
	if err := os.WriteFile(filepath.Join(dropRoot, "hello.txt"), []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	payload1 := []byte("hello from remote Mac")
	sum1 := sha256.Sum256(payload1)
	payload2 := []byte("nested file body")
	sum2 := sha256.Sum256(payload2)

	srvConn, cliConn := net.Pipe()
	defer cliConn.Close()
	params, _ := json.Marshal(deskWatchDropParams{
		Desktop: &rpc.DesktopIdentity{ClientID: "cli-drop", InstanceID: "inst-drop", Epoch: 1},
		WatchID: "dw_test_drop",
		X:       32768,
		Y:       16384,
		Files: []desk.DropFileMeta{
			{RelPath: "hello.txt", Size: int64(len(payload1)), SHA256: hex.EncodeToString(sum1[:])},
			{RelPath: "bundle", IsDir: true},
			{RelPath: "bundle/sub.txt", Size: int64(len(payload2)), SHA256: hex.EncodeToString(sum2[:])},
		},
	})
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- d.deskWatchDrop(context.Background(), params, srvConn, bufio.NewReader(srvConn))
		_ = srvConn.Close()
	}()

	cr := bufio.NewReader(cliConn)
	readyLine, err := cr.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read ready: %v", err)
	}
	var readyResp struct {
		Result deskWatchDropReady `json:"result"`
	}
	if err := json.Unmarshal(readyLine, &readyResp); err != nil || readyResp.Result.DropID == "" {
		t.Fatalf("bad ready response: %s (%v)", string(readyLine), err)
	}

	// 并发写入文件载荷，同时读取 progress / done 事件
	go func() {
		_, _ = cliConn.Write(payload1)
		_, _ = cliConn.Write(payload2)
	}()

	var finalEv deskWatchDropEvent
	for {
		line, rerr := cr.ReadBytes('\n')
		if rerr != nil {
			t.Fatalf("read drop event: %v", rerr)
		}
		var ev deskWatchDropEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if ev.Type == "error" {
			t.Fatalf("unexpected drop error event: %+v", ev)
		}
		if ev.Type == "done" {
			finalEv = ev
			break
		}
	}
	if err := <-doneCh; err != nil {
		t.Fatalf("deskWatchDrop returned err: %v", err)
	}
	if !finalEv.Delivered || len(finalEv.SavedPaths) != 2 {
		t.Fatalf("unexpected final event: %+v", finalEv)
	}
	if gotReq.X != 32768 || gotReq.Y != 16384 || len(gotReq.Paths) != 2 {
		t.Fatalf("DropFiles received unexpected req: %+v", gotReq)
	}
	// 原文件未被覆盖，新文件自动重命名为 hello (2).txt
	orig, _ := os.ReadFile(filepath.Join(dropRoot, "hello.txt"))
	if string(orig) != "keep-me" {
		t.Fatalf("existing file overwritten: %q", string(orig))
	}
	renamed, err := os.ReadFile(filepath.Join(dropRoot, "hello (2).txt"))
	if err != nil || string(renamed) != string(payload1) {
		t.Fatalf("renamed file = (%q, %v), want %q", string(renamed), err, string(payload1))
	}
	nested, err := os.ReadFile(filepath.Join(dropRoot, "bundle", "sub.txt"))
	if err != nil || string(nested) != string(payload2) {
		t.Fatalf("nested file = (%q, %v), want %q", string(nested), err, string(payload2))
	}

	// 4. SHA-256 校验失败必须清理残留临时文件
	srv2, cli2 := net.Pipe()
	defer cli2.Close()
	badHashParams, _ := json.Marshal(deskWatchDropParams{
		Desktop: &rpc.DesktopIdentity{ClientID: "cli-drop", InstanceID: "inst-drop", Epoch: 1},
		WatchID: "dw_test_drop",
		Files: []desk.DropFileMeta{
			{RelPath: "corrupt.bin", Size: 4, SHA256: hex.EncodeToString(sum1[:])},
		},
	})
	done2 := make(chan error, 1)
	go func() {
		done2 <- d.deskWatchDrop(context.Background(), badHashParams, srv2, bufio.NewReader(srv2))
		_ = srv2.Close()
	}()
	cr2 := bufio.NewReader(cli2)
	if _, err := cr2.ReadBytes('\n'); err != nil {
		t.Fatalf("read ready2: %v", err)
	}
	go func() { _, _ = cli2.Write([]byte("XXXX")) }()
	evLine, err := cr2.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read error event: %v", err)
	}
	var errEv deskWatchDropEvent
	if err := json.Unmarshal(evLine, &errEv); err != nil || errEv.Type != "error" {
		t.Fatalf("expected checksum error event, got %s", string(evLine))
	}
	<-done2
	if _, err := os.Stat(filepath.Join(dropRoot, "corrupt.bin")); !os.IsNotExist(err) {
		t.Fatalf("corrupt.bin should not exist after checksum failure")
	}

	// 5. MF-3-1：同批次碰撞（hello.txt 与 hello (2).txt 同时到来，磁盘已有 hello.txt + hello (2).txt）
	// 必须分别落盘为独立不冲突文件，绝不静默互覆盖。
	batchA := []byte("batch-A")
	batchB := []byte("batch-B")
	sumA := sha256.Sum256(batchA)
	sumB := sha256.Sum256(batchB)
	srv3, cli3 := net.Pipe()
	defer cli3.Close()
	batchParams, _ := json.Marshal(deskWatchDropParams{
		Desktop: &rpc.DesktopIdentity{ClientID: "cli-drop", InstanceID: "inst-drop", Epoch: 1},
		WatchID: "dw_test_drop",
		Files: []desk.DropFileMeta{
			{RelPath: "hello.txt", Size: int64(len(batchA)), SHA256: hex.EncodeToString(sumA[:])},
			{RelPath: "hello (2).txt", Size: int64(len(batchB)), SHA256: hex.EncodeToString(sumB[:])},
		},
	})
	done3 := make(chan error, 1)
	go func() {
		done3 <- d.deskWatchDrop(context.Background(), batchParams, srv3, bufio.NewReader(srv3))
		_ = srv3.Close()
	}()
	cr3 := bufio.NewReader(cli3)
	if _, err := cr3.ReadBytes('\n'); err != nil {
		t.Fatalf("read ready3: %v", err)
	}
	go func() {
		_, _ = cli3.Write(batchA)
		_, _ = cli3.Write(batchB)
	}()
	var ev3 deskWatchDropEvent
	for {
		line, rerr := cr3.ReadBytes('\n')
		if rerr != nil {
			t.Fatalf("read batch event: %v", rerr)
		}
		if json.Unmarshal(line, &ev3) == nil && ev3.Type == "done" {
			break
		}
	}
	<-done3
	if len(ev3.SavedPaths) != 2 || ev3.SavedPaths[0] == ev3.SavedPaths[1] {
		t.Fatalf("same-batch collision produced duplicate paths: %+v", ev3.SavedPaths)
	}
	gotA, _ := os.ReadFile(ev3.SavedPaths[0])
	gotB, _ := os.ReadFile(ev3.SavedPaths[1])
	if string(gotA) != string(batchA) || string(gotB) != string(batchB) {
		t.Fatalf("same-batch files corrupted/overwritten: got (%q, %q)", string(gotA), string(gotB))
	}

	// 6. MF-3-1 + SF-3-3：传输期间外部进程并发创建同名顶层文件，随后因观看会话结束中止传输，
	// 严禁误删外部文件，且观看取消必须立刻中断在途传输。
	srv4, cli4 := net.Pipe()
	defer cli4.Close()
	cancelParams, _ := json.Marshal(deskWatchDropParams{
		Desktop: &rpc.DesktopIdentity{ClientID: "cli-drop", InstanceID: "inst-drop", Epoch: 1},
		WatchID: "dw_test_drop",
		Files: []desk.DropFileMeta{
			{RelPath: "external.txt", Size: 1024, SHA256: hex.EncodeToString(sumA[:])},
		},
	})
	done4 := make(chan error, 1)
	go func() {
		done4 <- d.deskWatchDrop(context.Background(), cancelParams, srv4, bufio.NewReader(srv4))
		_ = srv4.Close()
	}()
	cr4 := bufio.NewReader(cli4)
	if _, err := cr4.ReadBytes('\n'); err != nil {
		t.Fatalf("read ready4: %v", err)
	}
	// 传输阻塞期间外部进程抢先创建了 external.txt，随后模拟观看被抢占触发 cancelActiveDrop
	extPath := filepath.Join(dropRoot, "external.txt")
	if err := os.WriteFile(extPath, []byte("created-by-user"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.desk.mu.Lock()
	w := d.desk.watch
	d.desk.mu.Unlock()
	w.cancelActiveDrop()
	select {
	case <-done4:
	case <-time.After(2 * time.Second):
		t.Fatal("expected cancelActiveDrop to abort in-flight deskWatchDrop immediately")
	}
	extBody, err := os.ReadFile(extPath)
	if err != nil || string(extBody) != "created-by-user" {
		t.Fatalf("concurrent external file was damaged/removed by rollback: (%q, %v)", string(extBody), err)
	}
}

func TestDeskDirectAllowMethodIncludesWatchDrop(t *testing.T) {
	if !deskDirectAllowMethod("desk.watch.drop", true) {
		t.Fatal("expected desk.watch.drop stream to be allowed over direct QUIC")
	}
	if deskDirectAllowMethod("desk.watch.drop", false) {
		t.Fatal("desk.watch.drop must only be allowed as a stream RPC")
	}
	if write, allowed := rpc.DesktopMethod("desk.watch.revealDrop"); !write || !allowed {
		t.Fatalf("DesktopMethod(desk.watch.revealDrop) = (%v, %v), want (true, true)", write, allowed)
	}
}

func TestDeskWatchRevealDropGuardsAndArgs(t *testing.T) {
	dropRoot := t.TempDir()
	savedFile := filepath.Join(dropRoot, "picked.pdf")
	if err := os.WriteFile(savedFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	symFile := filepath.Join(dropRoot, "escape-link.pdf")
	if err := os.Symlink(savedFile, symFile); err != nil {
		t.Fatal(err)
	}

	var gotArgs []string
	d := &Daemon{instanceID: "inst-rev"}
	d.desk.dropDir = dropRoot
	d.desk.revealDropFn = func(args []string) error {
		gotArgs = append([]string(nil), args...)
		return nil
	}
	active := &deskWatchActive{watchID: "dw_rev", clientID: "cli-rev"}
	active.putDropSaved("drop_1", dropRoot, []string{savedFile, symFile})
	d.desk.watch = active

	// 1. 跨客户端调用必须拒绝
	otherCtx := context.WithValue(context.Background(), desktopCallContext{}, desktopRequestContext{
		identity: rpc.DesktopIdentity{ClientID: "cli-other", InstanceID: "inst-rev", Epoch: 1},
	})
	raw1, _ := json.Marshal(map[string]any{"watchId": "dw_rev", "dropId": "drop_1"})
	if _, err := d.deskWatchRevealDrop(otherCtx, raw1); err == nil {
		t.Fatal("expected cross-client revealDrop to be rejected")
	}

	// 2. 合法客户端按 dropId 打开：仅高亮非软链落盘文件
	okCtx := context.WithValue(context.Background(), desktopCallContext{}, desktopRequestContext{
		identity: rpc.DesktopIdentity{ClientID: "cli-rev", InstanceID: "inst-rev", Epoch: 1},
	})
	if _, err := d.deskWatchRevealDrop(okCtx, raw1); err != nil {
		t.Fatalf("deskWatchRevealDrop: %v", err)
	}
	if len(gotArgs) != 3 || gotArgs[0] != "-R" || gotArgs[1] != "--" || gotArgs[2] != savedFile {
		t.Fatalf("revealDrop args = %v, want [-R -- %s]", gotArgs, savedFile)
	}

	// 3. 未知 dropId 回退打开落盘目录
	gotArgs = nil
	raw2, _ := json.Marshal(map[string]any{"watchId": "dw_rev", "dropId": "drop_unknown"})
	if _, err := d.deskWatchRevealDrop(okCtx, raw2); err != nil {
		t.Fatalf("deskWatchRevealDrop fallback: %v", err)
	}
	if len(gotArgs) != 2 || gotArgs[0] != "--" || gotArgs[1] != dropRoot {
		t.Fatalf("fallback revealDrop args = %v, want [-- %s]", gotArgs, dropRoot)
	}
}
