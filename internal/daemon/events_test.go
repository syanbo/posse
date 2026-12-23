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
	"posse/internal/store"
)

func TestEventsSubscribeReplayFilterHeartbeatAndReadOnly(t *testing.T) {
	d, w := newTestDaemon(t)
	d.events.heartbeatPeriod = 40 * time.Millisecond

	sockDir, err := os.MkdirTemp("/tmp", "posse-ev-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "ev.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		ln.Close()
	})
	srv := rpc.NewServer()
	srv.HandleStream("events.subscribe", d.eventsSubscribe)
	go srv.Serve(ctx, ln)

	// 先发两条历史事件，用于验证 since 断点续传与过滤
	e1 := d.events.publish("discussion", "updated", "d_1", 10)
	_ = d.events.publish("terminal", "updated", "t_1", 0)
	e3 := d.events.publish("discussion", "updated", "d_2", 11)

	// 1. since=e1.Seq 且 topic=discussion -> 补发 e3，再接收实时事件 e4，再收到 heartbeat
	var ack struct {
		Subscribed bool   `json:"subscribed"`
		Seq        uint64 `json:"seq"`
		Resync     bool   `json:"resync"`
	}
	conn, br, err := rpc.Open(ctx, sock, "events.subscribe", map[string]any{
		"topics": []string{"discussion"},
		"since":  e1.Seq,
	}, &ack)
	if err != nil {
		t.Fatalf("events.subscribe: %v", err)
	}
	defer conn.Close()
	if !ack.Subscribed || ack.Resync || ack.Seq != e3.Seq {
		t.Fatalf("unexpected ack: %+v", ack)
	}

	readEv := func(r *bufio.Reader) Event {
		t.Helper()
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read event: %v", err)
		}
		var ev Event
		if err := json.Unmarshal(line, &ev); err != nil {
			t.Fatalf("unmarshal event %q: %v", string(line), err)
		}
		return ev
	}

	gotReplay := readEv(br)
	if gotReplay.Seq != e3.Seq || gotReplay.ResourceID != "d_2" {
		t.Fatalf("expected replay e3, got %+v", gotReplay)
	}

	// 发送一条实时事件与一条被过滤掉的 terminal 事件
	d.events.publish("terminal", "updated", "t_9", 0)
	eLive := d.events.publish("discussion", "updated", "d_3", 12)

	var sawLive, sawHeartbeat bool
	for i := 0; i < 6 && (!sawLive || !sawHeartbeat); i++ {
		ev := readEv(br)
		if ev.Seq == eLive.Seq && ev.ResourceID == "d_3" {
			sawLive = true
		}
		if ev.Topic == "system" && ev.Kind == "heartbeat" {
			sawHeartbeat = true
		}
	}
	if !sawLive || !sawHeartbeat {
		t.Fatalf("expected live event and heartbeat: live=%v hb=%v", sawLive, sawHeartbeat)
	}

	// 2. 超过环形缓冲的旧 since 触发 resync
	for i := 0; i < eventRingCap+10; i++ {
		d.events.publish("task", "updated", "", 0)
	}
	conn2, br2, err := rpc.Open(ctx, sock, "events.subscribe", map[string]any{"since": 1}, &ack)
	if err != nil {
		t.Fatalf("events.subscribe old since: %v", err)
	}
	defer conn2.Close()
	if !ack.Resync {
		t.Fatalf("expected ack.Resync=true for stale since, got %+v", ack)
	}
	_ = conn2.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := br2.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var resyncEv Event
	_ = json.Unmarshal(line, &resyncEv)
	if resyncEv.Kind != "resync" {
		t.Fatalf("expected resync frame, got %+v", resyncEv)
	}

	// 3. 只读会话禁止显式订阅 lark 主题
	roRes, err := d.roleSave(ctx, roleStage1JSON(t, roleSaveParams{
		Name:       "RO Event Guard",
		Agent:      "claude",
		Permission: store.BotPermReadOnly,
	}))
	if err != nil {
		t.Fatal(err)
	}
	roRole := roRes.(roleSaveResult).Bot
	d.handoff.startMu.RLock()
	s, err := d.launchTerminalLocked(w, []string{"/bin/cat"}, "claude", 100, 20, store.Terminal{BotID: roRole.ID})
	d.handoff.startMu.RUnlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.closeSessions([]*session{s}, time.Second) })

	_, _, err = rpc.Open(ctx, sock, "events.subscribe", map[string]any{
		"topics": []string{"lark"},
		"caller": s.ID,
	}, &ack)
	if err == nil {
		t.Fatal("expected read-only caller subscribing to lark topic to fail")
	}
}
