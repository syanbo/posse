package mobile

import (
	"context"
	"encoding/json"
	"testing"

	"posse/internal/agent"
	"posse/internal/term"
)

type modelsFakeHost struct {
	*fakeHost
	modelsGate chan struct{}
	lastAgent  string
	lastModel  agent.Model
	lastPrompt string
}

func (h *modelsFakeHost) AgentModels(ctx context.Context, agentName string, refresh bool) agent.ModelList {
	if h.modelsGate != nil {
		select {
		case <-h.modelsGate:
		case <-ctx.Done():
			return agent.ModelList{Agent: agentName, Error: ctx.Err().Error()}
		}
	}
	return agent.ModelList{
		Agent:        agentName,
		Source:       "cli",
		DefaultModel: "claude-opus-5-5",
		SupportsFast: true,
		Models: []agent.ModelOption{
			{ID: "claude-opus-5-5", Label: "Opus 5.5", Efforts: []string{"low", "medium", "high"}, SupportsFast: true, Default: true},
		},
	}
}

func (h *modelsFakeHost) CreateTerminal(wid, agentName string, model agent.Model, prompt, command string) (string, error) {
	h.lastAgent = agentName
	h.lastModel = model
	h.lastPrompt = prompt
	return "t_new", nil
}

func TestModelsCapabilityAndCreateTerminalModel(t *testing.T) {
	gate := make(chan struct{})
	host := &modelsFakeHost{
		fakeHost:   &fakeHost{terms: map[string]*term.Terminal{}},
		modelsGate: gate,
	}
	srv, err := New(t.TempDir(), host, -1)
	if err != nil {
		t.Fatal(err)
	}
	srv.port = 0
	defer srv.Close()
	info, err := srv.Pair(false, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	p := dialPhone(t, srv, info)

	// 1. 未声明 posse.models.v1 时拒绝 agent.models
	if hidden := p.next(p.call("agent.models", map[string]any{"agent": "claude"})); hidden["ok"] != false {
		t.Fatalf("expected agent.models to require posse.models.v1: %v", hidden)
	}

	// 2. 声明 posse.models.v1 后异步执行不阻塞 runtime.ping
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.models.v1"},
	})))
	slow := p.call("agent.models", map[string]any{"agent": "claude"})
	ping := p.call("runtime.ping", map[string]any{})
	if got := p.next(ping); got["ok"] != true {
		t.Fatalf("runtime.ping blocked or failed while agent.models pending: %v", got)
	}
	close(gate)
	gotModels := result(t, p.next(slow))
	if gotModels["agent"] != "claude" || gotModels["defaultModel"] != "claude-opus-5-5" {
		t.Fatalf("unexpected agent.models result: %v", gotModels)
	}

	// 3. session.tabs.createTerminal 透传 model / effort / fast
	res := result(t, p.next(p.call("session.tabs.createTerminal", map[string]any{
		"worktree":    "p1::w1",
		"agent":       "claude",
		"model":       "claude-opus-5-5",
		"effort":      "high",
		"fast":        true,
		"agentPrompt": "hello",
	})))
	if res["tab"] == nil {
		t.Fatalf("missing tab: %v", res)
	}
	if host.lastAgent != "claude" || host.lastModel.Name != "claude-opus-5-5" || host.lastModel.Effort != "high" || host.lastModel.Fast == nil || !*host.lastModel.Fast || host.lastPrompt != "hello" {
		b, _ := json.Marshal(host.lastModel)
		t.Fatalf("createTerminal did not forward model: agent=%q model=%s prompt=%q", host.lastAgent, b, host.lastPrompt)
	}

	// 4. 未指定 agent 却带 model/effort/fast 应返回 invalid_params
	bad := p.next(p.call("session.tabs.createTerminal", map[string]any{
		"worktree": "p1::w1",
		"fast":     true,
	}))
	e, _ := bad["error"].(map[string]any)
	if bad["ok"] != false || e["code"] != "invalid_params" {
		t.Fatalf("expected invalid_params when agent empty with fast: %v", bad)
	}
}
