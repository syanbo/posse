package app

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/history"
	"posse/internal/skills"
	"posse/locales"
)

func TestSkillCatalogSummaryAndSidebarSwitch(t *testing.T) {
	a := previewApp(t)
	s, m := &a.skills, locales.In("zh-Hans")
	s.loaded = true
	s.mcp = previewMCP(t.TempDir())
	s.cat.Issues = []skills.Issue{{Kind: skills.BrokenLink, Name: "old-skill"}}
	for _, name := range []string{"alpha", "beta"} {
		dir := filepath.Join(t.TempDir(), name)
		s.cat.Skills = append(s.cat.Skills, skills.Skill{
			Name: name, Description: name + " description", Scope: skills.ScopeUser,
			Dir: dir, File: filepath.Join(dir, "SKILL.md"),
		})
	}
	s.stats = map[string]*history.SkillStat{"alpha": {Count: 5, Last: time.Now()}}
	width := int(sidebarMin())
	tt := newTester(func(c *ui.Context) {
		ui.Column(c).Fill().Children(func() { a.skillsSidebar(c) })
	}, width, 640)
	settle(tt)
	if s.sel != s.cat.Skills[0].Dir || s.reader.root != s.sel {
		t.Fatalf("sidebar default selection: %q, reader: %q", s.sel, s.reader.root)
	}
	sel, ok := tt.Find(m.SkillsPageLabel())
	search, found := tt.Find(m.SkillsSearchLabel())
	if !ok || !found || sel.Y+sel.H > search.Y {
		t.Fatal("module selector is missing above the search field")
	}
	for _, label := range []string{m.SkillsCount(2), scopeLabel(m, skills.ScopeUser), "alpha description"} {
		if r, found := tt.Find(label); !found || r.X != trafficLightX {
			t.Fatalf("sidebar text %q starts at %v, want %v (found=%t)", label, r.X, trafficLightX, found)
		}
	}
	for _, label := range []string{m.SkillsInstallEllipsis(), m.SkillsAgentFilter(), m.SkillsListActions()} {
		if r, found := tt.Find(label); !found || r.X < 0 || r.X+r.W > float32(width) || r.Y+r.H > search.Y || r.H != compactBox() {
			t.Fatalf("narrow sidebar clipped %q: %+v", label, r)
		}
	}
	for _, label := range []string{"alpha description", "beta description", m.SkillsUsedTimes(5), m.SkillsNeverUsed()} {
		if !tt.HasText(label) {
			t.Fatalf("missing skill summary %q", label)
		}
	}
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		settle(tt)
	}
	click("alpha")
	s.issues = true
	tt.Frame()
	tt.Key(0, ui.KeyUp)
	if !s.issues {
		t.Fatal("up exited skill health without a preceding row")
	}
	tt.Key(0, ui.KeyDown)
	if s.issues || s.sel != s.cat.Skills[0].Dir {
		t.Fatal("down from skill health did not select the first skill")
	}
	tt.Key(0, ui.KeyDown)
	settle(tt)
	if s.sel != s.cat.Skills[1].Dir {
		t.Fatal("keyboard navigation did not select the next skill")
	}
	click(m.SkillsSearchLabel())
	tt.Key(0, ui.KeyUp)
	if s.sel != s.cat.Skills[1].Dir {
		t.Fatal("arrow key in search moved the skill selection")
	}
	click("alpha")
	click(m.SkillsSearchLabel())
	tt.Type("beta description")
	tt.Frame()
	if s.sel != s.cat.Skills[1].Dir || s.reader.root != s.sel {
		t.Fatalf("filtered skill: %q, reader: %q", s.sel, s.reader.root)
	}
	click("MCP")
	if s.page != 1 || s.mcpSel != "codex-cu" || !tt.HasText("codex-cu") {
		t.Fatal("MCP list was missing after switching")
	}
	click(m.SkillsSearchLabel())
	tt.Type("iphone")
	tt.Frame()
	click(m.SkillsTitle())
	if s.page != 0 || s.query != "beta description" || !tt.HasText("beta description") || tt.HasText("alpha description") {
		t.Fatalf("skill search not restored: %q", s.query)
	}
	click("MCP")
	if s.mcpQuery != "iphone" || s.mcpSel != "iphone-use" || !tt.HasText("iphone-use") || tt.HasText("codex-cu") {
		t.Fatalf("MCP search not restored: %q", s.mcpQuery)
	}
}
