package mobile

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"posse/internal/rpc"
)

type discTestHost struct {
	fakeHost
	mu      sync.Mutex
	methods []string
	reply   func(method string) (any, error)
}

func (h *discTestHost) Discussions(ctx context.Context, device, method string, p json.RawMessage) (any, error) {
	h.mu.Lock()
	h.methods = append(h.methods, method)
	reply := h.reply
	h.mu.Unlock()
	if reply != nil {
		return reply(method)
	}
	return nil, &rpc.Error{Code: "conflict", Message: "unknown result", Data: json.RawMessage(`{"unknown":true,"clientId":"retry-id"}`)}
}

func TestPhoneDiscussionCapabilityAndErrorData(t *testing.T) {
	_, p := newHostPhone(t, &discTestHost{})
	id := p.call("discussion.list", map[string]any{})
	res := p.next(id)
	if res["error"].(map[string]any)["code"] != "method_not_found" {
		t.Fatal(res)
	}
	id = p.call("runtime.clientCapabilities.update", map[string]any{"capabilities": []string{"posse.discussions.v1"}})
	p.next(id)
	id = p.call("discussion.member.update", map[string]any{})
	res = p.next(id)
	e := res["error"].(map[string]any)
	data := e["data"].(map[string]any)
	if e["code"] != "conflict" || data["unknown"] != true || data["clientId"] != "retry-id" {
		t.Fatal(res)
	}
	id = p.call("discussion.read", map[string]any{})
	res = p.next(id)
	if res["ok"] == true {
		t.Fatal("worker method exposed")
	}
}

func TestPhoneDiscussionWhitelistRoutesAllMethods(t *testing.T) {
	seen := make(map[string]bool, len(DiscussionMethods))
	for _, method := range DiscussionMethods {
		if seen[method] {
			t.Fatalf("duplicate method in DiscussionMethods: %s", method)
		}
		seen[method] = true
		if !IsDiscussionMethod(method) {
			t.Fatalf("IsDiscussionMethod(%q) = false", method)
		}
	}

	required := []string{
		"discussion.interrupt_prev",
		"discussion.permission.decide",
		"discussion.queue.reorder",
		"discussion.queue.enqueue",
		"discussion.queue.recall",
		"discussion.queue.remove",
		"discussion.queue.sendNow",
		"discussion.queue.resume",
		"discussion.execution.trace",
		"bot.memory.get",
		"bot.memory.set",
		"bot.soul.get",
		"bot.soul.set",
		"lark.chat.sync.set",
		"bot.chat.config",
	}
	for _, method := range required {
		if !IsDiscussionMethod(method) {
			t.Fatalf("required method missing from mobile whitelist: %s", method)
		}
	}

	host := &discTestHost{
		reply: func(method string) (any, error) {
			return map[string]any{"routed": method}, nil
		},
	}
	_, p := newHostPhone(t, host)
	id := p.call("runtime.clientCapabilities.update", map[string]any{"capabilities": []string{"posse.discussions.v1"}})
	p.next(id)

	for _, method := range DiscussionMethods {
		reqID := p.call(method, map[string]any{})
		res := p.next(reqID)
		if res["ok"] != true {
			t.Fatalf("method %s failed to route through mobile protocol: %+v", method, res)
		}
		if got := res["result"].(map[string]any)["routed"]; got != method {
			t.Fatalf("method %s routed to %v", method, got)
		}
	}

	for _, forbidden := range []string{
		"discussion.read", "discussion.ack", "discussion.pending", "discussion.attachments",
		"discussion.create", "discussion.member.add", "discussion.member.remove", "discussion.mention",
	} {
		if IsDiscussionMethod(forbidden) {
			t.Fatalf("worker-only method must not be in mobile whitelist: %s", forbidden)
		}
		reqID := p.call(forbidden, map[string]any{})
		res := p.next(reqID)
		if res["ok"] == true {
			t.Fatalf("worker-only method routed unexpectedly: %s", forbidden)
		}
		if code := res["error"].(map[string]any)["code"]; code != "method_not_found" {
			t.Fatalf("worker-only method %s returned %v, want method_not_found", forbidden, code)
		}
	}
}
