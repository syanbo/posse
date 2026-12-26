package mobile

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/term"
)

func TestSessionToolsIncludesWebAndSearches(t *testing.T) {
	transcript := filepath.Join(t.TempDir(), "web-only.jsonl")
	lines := `{"type":"assistant","timestamp":"2026-12-26T08:00:00.000Z","message":{"content":[{"type":"tool_use","name":"WebSearch","input":{"query":"posse remote"}}]}` + "}\n" +
		`{"type":"assistant","timestamp":"2026-12-26T08:00:02.000Z","message":{"content":[{"type":"tool_use","name":"WebFetch","input":{"url":"https://docs.example.com/guide"}}]}` + "}\n"
	if err := os.WriteFile(transcript, []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}

	_, p := newDirPhone(t, "")
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.tools.v1"},
	})))
	args := map[string]any{"agent": "claude", "sessionId": "posse-tools-web-test", "transcriptPath": transcript}
	got := result(t, p.next(p.call("session.tools", args)))

	if got["found"] != true {
		t.Fatalf("found = %v, want true", got["found"])
	}
	if got["searches"] != float64(1) {
		t.Fatalf("searches = %v, want 1 (full=%v)", got["searches"], got)
	}
	web, _ := got["web"].([]any)
	if len(web) != 1 {
		t.Fatalf("web = %v, want 1 host entry", got["web"])
	}
	entry := web[0].(map[string]any)
	if entry["host"] != "docs.example.com" || entry["count"] != float64(1) {
		t.Fatalf("web[0] = %v", entry)
	}
}

func TestHoldPermissionRegistersBeforeSlowBroadcast(t *testing.T) {
	tm, _, srv, p1 := newShellPhone(t)
	tm.SetAgent(term.AgentState{Status: "waiting", SessionID: "sid"})
	subscribePerm := func(p *phone) string {
		t.Helper()
		result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
			"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.permission.v1"},
		})))
		sub := p.call("nativeChat.subscribe", map[string]any{
			"agent": "claude", "sessionId": "sid", "subscriptionId": "agent:sid:live", "limit": 5,
			"capabilities": map[string]any{"transcriptPending": 1},
		})
		if result(t, p.next(sub))["type"] != "snapshot" {
			t.Fatal("missing snapshot")
		}
		return sub
	}
	sub1 := subscribePerm(p1)

	// 取出 p1 对应的服务端 conn，再配对第二台设备 p2
	srv.mu.Lock()
	var c1 *conn
	for c := range srv.conns {
		c1 = c
	}
	srv.mu.Unlock()
	if c1 == nil {
		t.Fatal("missing server conn for p1")
	}

	p2 := pairTestPhone(t, srv)
	sub2 := subscribePerm(p2)
	srv.mu.Lock()
	var c2 *conn
	for c := range srv.conns {
		if c != c1 {
			c2 = c
		}
	}
	srv.mu.Unlock()
	if c2 == nil {
		t.Fatal("missing server conn for p2")
	}

	// s.conns 遍历顺序随机：重试直至本轮先写 p1、再阻塞在 c2.wmu 上，
	// 确保 p1 发起 agent.permission.decide 时 HoldPermission 仍停留在广播循环内部。
	verified := false
	for range 32 {
		c2.wmu.Lock()
		holdCtx, cancelHold := context.WithCancel(context.Background())
		got := make(chan string, 1)
		go func() {
			got <- srv.HoldPermission(holdCtx, "t_1", json.RawMessage(`{"tool_name":"Bash","tool_input":{"command":"ls"}}`), tm.LastInput)
		}()

		p1FrameCh := make(chan map[string]any, 1)
		go func() {
			p1FrameCh <- result(t, p1.next(sub1))
		}()

		select {
		case frame := <-p1FrameCh:
			// 此时 c2.wmu 仍被锁住，HoldPermission 确定尚未退出广播循环！
			reqID, _ := frame["requestId"].(string)
			decResp := p1.next(p1.call("agent.permission.decide", map[string]any{"requestId": reqID, "behavior": "allow"}))
			c2.wmu.Unlock()
			_ = p2.next(sub2)
			cancelHold()
			if decResp["ok"] != true {
				t.Fatalf("fast device decide failed while slow device still writing: %v", decResp)
			}
			select {
			case behavior := <-got:
				if behavior != "allow" {
					t.Fatalf("HoldPermission = %q, want allow", behavior)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("HoldPermission did not return")
			}
			verified = true
		case <-time.After(40 * time.Millisecond):
			// 本轮 map 顺序恰好先写 c2：解锁并清理本轮后重试
			c2.wmu.Unlock()
			frame := <-p1FrameCh
			_ = p2.next(sub2)
			reqID, _ := frame["requestId"].(string)
			_ = p1.next(p1.call("agent.permission.decide", map[string]any{"requestId": reqID, "behavior": "deny"}))
			cancelHold()
			<-got
		}
		if verified {
			break
		}
	}
	if !verified {
		t.Fatal("did not hit fast-before-slow broadcast order within 32 attempts")
	}
}
