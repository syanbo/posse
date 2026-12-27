package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/rpc"
	"posse/internal/snippets"
)

func TestSnippetsRPCAndEventSync(t *testing.T) {
	home := t.TempDir()
	d := &Daemon{cfg: Config{Home: home}}
	d.initSnippetsRev()

	sockDir, err := os.MkdirTemp("/tmp", "posse-sn-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "sn.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srvCtx, srvCancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		srvCancel()
		ln.Close()
	})
	srv := rpc.NewServer()
	srv.Handle("snippets.list", d.snippetsList)
	srv.Handle("snippets.save", d.snippetsSave)
	srv.Handle("snippets.delete", d.snippetsDelete)
	srv.Handle("snippets.reorder", d.snippetsReorder)
	srv.HandleStream("events.subscribe", d.eventsSubscribe)
	go srv.Serve(srvCtx, ln)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 订阅 snippets 主题确认 validEventTopics 已登记
	var ack struct {
		Seq uint64 `json:"seq"`
	}
	conn, br, err := rpc.Open(ctx, sock, "events.subscribe", map[string]any{
		"topics": []string{"snippets"},
	}, &ack)
	if err != nil {
		t.Fatalf("events.subscribe snippets: %v", err)
	}
	defer conn.Close()

	// 1. 初始列表返回默认项且 rev=0
	var listRes snippets.ListResult
	if err := rpc.Call(ctx, sock, "snippets.list", map[string]any{"locale": "zh-Hans"}, &listRes); err != nil {
		t.Fatalf("snippets.list: %v", err)
	}
	if !listRes.FromDefault || listRes.Rev != 0 || len(listRes.Items) != 3 {
		t.Fatalf("unexpected initial list: %+v", listRes)
	}

	// 2. 保存一条置顶片段
	var saveRes snippets.MutateResult
	if err := rpc.Call(ctx, sock, "snippets.save", map[string]any{
		"locale": "zh-Hans",
		"title":  "检查并发",
		"text":   "核对锁顺序与竞态条件",
		"pinned": true,
	}, &saveRes); err != nil {
		t.Fatalf("snippets.save: %v", err)
	}
	if saveRes.Rev != 1 || saveRes.Item == nil || !saveRes.Item.Pinned || len(saveRes.Items) != 4 || saveRes.Items[0].ID != saveRes.Item.ID {
		t.Fatalf("unexpected saveRes: %+v", saveRes)
	}
	if d.snippetsRevision() != 1 {
		t.Fatalf("snippetsRevision = %d, want 1", d.snippetsRevision())
	}

	// 收到 snippets 变更事件
	ev := readDaemonEvent(t, br)
	if ev.Topic != "snippets" || ev.Kind != "updated" || ev.Rev != 1 {
		t.Fatalf("unexpected event: %+v", ev)
	}

	// 3. 重排普通组顺序
	var reorderRes snippets.MutateResult
	if err := rpc.Call(ctx, sock, "snippets.reorder", map[string]any{
		"ids": []string{saveRes.Item.ID, "default_summary", "default_review", "default_restate"},
	}, &reorderRes); err != nil {
		t.Fatalf("snippets.reorder: %v", err)
	}
	if reorderRes.Rev != 2 || reorderRes.Items[1].ID != "default_summary" {
		t.Fatalf("unexpected reorderRes: %+v", reorderRes)
	}

	// 4. 删除刚新建的片段后再按该 ID 更新应报 not_found（不复活）
	var delRes snippets.MutateResult
	if err := rpc.Call(ctx, sock, "snippets.delete", map[string]any{"id": saveRes.Item.ID}, &delRes); err != nil {
		t.Fatalf("snippets.delete: %v", err)
	}
	if delRes.Rev != 3 || len(delRes.Items) != 3 {
		t.Fatalf("unexpected delRes: %+v", delRes)
	}
	if err := rpc.Call(ctx, sock, "snippets.save", map[string]any{
		"id":   saveRes.Item.ID,
		"text": "should not resurrect",
	}, &saveRes); err == nil {
		t.Fatal("expected not_found when saving deleted snippet id")
	}
}

func readDaemonEvent(t *testing.T, br *bufio.Reader) Event {
	t.Helper()
	line, err := br.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read event: %v", err)
	}
	var ev Event
	if err := json.Unmarshal(line, &ev); err != nil {
		t.Fatalf("unmarshal event %q: %v", string(line), err)
	}
	return ev
}
