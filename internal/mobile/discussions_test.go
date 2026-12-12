package mobile

import (
	"context"
	"encoding/json"
	"testing"

	"posse/internal/rpc"
)

type discTestHost struct{ fakeHost }

func (h *discTestHost) Discussions(ctx context.Context, device, method string, p json.RawMessage) (any, error) {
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
	id = p.call("discussion.member.add", map[string]any{})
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
