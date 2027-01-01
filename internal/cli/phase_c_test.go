package cli

import (
	"encoding/json"
	"sync/atomic"
	"testing"

	"posse/internal/rpc"
	"posse/internal/store"
)

func TestPhaseCDiscussionWaitAndBotChatSend(t *testing.T) {
	var waitCalls atomic.Int32
	home, _ := startMockDaemon(t, map[string]func(json.RawMessage) (any, error){
		"bot.chat.open": func(raw json.RawMessage) (any, error) {
			return map[string]any{
				"discussion": store.Discussion{Key: "d_bot1", Title: "Architect"},
				"member":     store.Member{ID: "m_1"},
			}, nil
		},
		"discussion.post": func(raw json.RawMessage) (any, error) {
			return map[string]any{
				"message":    discMsg{ID: "msg_1", Seq: 4, Body: "hello"},
				"executions": []discExec{{ID: "x_1", Member: "m_1", State: "queued"}},
			}, nil
		},
		"discussion.wait": func(raw json.RawMessage) (any, error) {
			var p struct {
				Discussion string `json:"discussion"`
				Until      string `json:"until"`
			}
			_ = json.Unmarshal(raw, &p)
			if p.Discussion == "d_timeout" {
				return nil, &rpc.Error{Code: rpc.CodeTimeout, Message: "timed out", Data: json.RawMessage(`{"cursor":{"msgSeq":2}}`)}
			}
			// 第一次模拟 daemon 重启返回 CodeRestarting，验证 doWait / callWait 自动重发
			if waitCalls.Add(1) == 1 {
				return nil, rpc.Errorf(rpc.CodeRestarting, "daemon restarting")
			}
			return discWaitOut{
				Discussion: p.Discussion,
				Matched:    "settled",
				Messages:   []discMsg{{ID: "msg_2", Seq: 5, Kind: "reply", AuthorName: "Architect", Body: "done!"}},
				Executions: []discExec{{ID: "x_1", Member: "m_1", State: "done"}},
				Cursor:     discWaitCursorOut{MsgSeq: 5, Rev: 9},
			}, nil
		},
	})

	// 1. discussion wait 自动从 restarting 恢复并返回 JSON
	code, out, errOut := runCLI(t, home, "discussion", "wait", "d_bot1", "--exec", "x_1", "--after-seq", "4", "--until", "settled", "--json")
	if code != 0 {
		t.Fatalf("discussion wait failed (%d): out=%s err=%s", code, out, errOut)
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(out), &env); err != nil || env["ok"] != true {
		t.Fatalf("invalid json: %s", out)
	}
	if waitCalls.Load() < 2 {
		t.Fatalf("expected retry on CodeRestarting, calls=%d", waitCalls.Load())
	}

	// 2. discussion wait 超时在人类输出模式与 --json 模式下均以退出码 3 退出
	code, _, _ = runCLI(t, home, "discussion", "wait", "d_timeout", "--timeout", "1s")
	if code != 3 {
		t.Fatalf("expected timeout exit code 3, got %d", code)
	}
	code, out, _ = runCLI(t, home, "discussion", "wait", "d_timeout", "--timeout", "1s", "--json")
	if code != 3 {
		t.Fatalf("expected --json timeout exit code 3, got %d (out=%s)", code, out)
	}
	var timeoutEnv map[string]any
	if err := json.Unmarshal([]byte(out), &timeoutEnv); err != nil || timeoutEnv["ok"] != false {
		t.Fatalf("unexpected --json timeout envelope: %s", out)
	}
	if errObj, _ := timeoutEnv["error"].(map[string]any); errObj["code"] != rpc.CodeTimeout {
		t.Fatalf("unexpected --json timeout error object: %#v", errObj)
	}

	// 3. bot chat send --wait 串联 bot.chat.open -> discussion.post -> discussion.wait
	code, out, errOut = runCLI(t, home, "bot", "chat", "send", "Architect", "review", "this", "--wait", "--json")
	if code != 0 {
		t.Fatalf("bot chat send --wait failed (%d): out=%s err=%s", code, out, errOut)
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil || env["ok"] != true {
		t.Fatalf("invalid json: %s", out)
	}
	res := env["result"].(map[string]any)
	if res["wait"] == nil {
		t.Fatalf("expected wait result in bot chat send --wait: %s", out)
	}

	// 4. bot chat send 缺参数失败
	if code, _, _ := runCLI(t, home, "bot", "chat", "send", "Architect"); code == 0 {
		t.Fatal("expected bot chat send without message to fail")
	}
}
