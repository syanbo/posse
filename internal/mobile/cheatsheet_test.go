package mobile

import (
	"context"
	"testing"

	"posse/internal/cheatsheet"
	"posse/internal/term"
)

type fakeCheatsheetHost struct {
	*fakeHost
	skills []cheatsheet.Skill
}

func (h *fakeCheatsheetHost) TerminalCheatsheet(_ context.Context, terminalID, agentName string) (cheatsheet.TerminalInfo, error) {
	return cheatsheet.TerminalInfo{
		Version: "2.1.316",
		Skills:  h.skills,
	}, nil
}

func TestTerminalCheatsheet(t *testing.T) {
	host := &fakeCheatsheetHost{
		fakeHost: &fakeHost{terms: map[string]*term.Terminal{}},
		skills: []cheatsheet.Skill{
			// 字典序靠前的系统内置技能应排在工作区技能之后。
			{Name: "aaa-builtin", Description: "系统内置技能", Builtin: true},
			{Name: "posse-review", Description: "审查当前改动"},
			// 与 Claude 内置技能重名，应去重只保留一条。
			{Name: "code-review", Description: "workspace override"},
		},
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

	// 未声明 posse.cheatsheet.v1 的连接不可见。
	if hidden := p.next(p.call("terminal.cheatsheet", map[string]any{"terminal": "t_1", "agent": "claude"})); hidden["ok"] != false {
		t.Fatalf("expected capability check failure, got: %v", hidden)
	}

	// 英文 locale + 声明能力。
	result(t, p.next(p.call("runtime.clientCapabilities.update", map[string]any{
		"client": "posse-flutter", "version": 1, "capabilities": []string{"posse.cheatsheet.v1"}, "locale": "en",
	})))
	got := result(t, p.next(p.call("terminal.cheatsheet", map[string]any{"terminal": "t_1", "agent": "claude"})))
	if got["agent"] != "claude" || got["skillPrefix"] != "/" {
		t.Fatalf("unexpected header: %v", got)
	}
	cmds, _ := got["commands"].([]any)
	foundExit, foundCompact := false, false
	for _, raw := range cmds {
		m := raw.(map[string]any)
		switch m["name"] {
		case "/exit":
			foundExit = true
			if m["insert"] != "/exit" {
				t.Fatalf("unexpected /exit insert: %v", m)
			}
		case "/compact":
			foundCompact = true
			if m["insert"] != "/compact " {
				t.Fatalf("expected trailing space for /compact: %v", m)
			}
		}
	}
	if !foundExit || !foundCompact {
		t.Fatalf("missing /exit (%v) or /compact (%v)", foundExit, foundCompact)
	}

	skillsList, _ := got["skills"].([]any)
	if len(skillsList) == 0 {
		t.Fatal("expected skills list")
	}
	firstSkill := skillsList[0].(map[string]any)
	if firstSkill["name"] != "/posse-review" || firstSkill["insert"] != "/posse-review " {
		t.Fatalf("expected workspace skill first, got: %v", firstSkill)
	}
	codeReviewCount := 0
	for _, raw := range skillsList {
		if raw.(map[string]any)["name"] == "/code-review" {
			codeReviewCount++
		}
	}
	if codeReviewCount != 1 {
		t.Fatalf("expected /code-review deduplicated to 1, got %d", codeReviewCount)
	}

	// Codex 技能前缀为 $。
	codexGot := result(t, p.next(p.call("terminal.cheatsheet", map[string]any{"terminal": "t_1", "agent": "codex"})))
	if codexGot["skillPrefix"] != "$" {
		t.Fatalf("expected codex skillPrefix $, got: %v", codexGot["skillPrefix"])
	}
	codexSkills, _ := codexGot["skills"].([]any)
	if len(codexSkills) < 3 {
		t.Fatalf("expected at least 3 codex skills, got: %v", codexSkills)
	}
	if codexSkills[0].(map[string]any)["name"] != "$posse-review" ||
		codexSkills[2].(map[string]any)["name"] != "$aaa-builtin" {
		t.Fatalf("expected workspace skills before builtin skill, got: %v", codexSkills)
	}

	// 未知 agent 返回错误。
	if bad := p.next(p.call("terminal.cheatsheet", map[string]any{"terminal": "t_1", "agent": "unknown"})); bad["ok"] != false {
		t.Fatalf("expected error for unknown agent, got: %v", bad)
	}
}
