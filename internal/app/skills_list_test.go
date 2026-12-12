package app

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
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
	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.skillsSidebar() })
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
	for _, label := range []string{m.SkillsCount(2), "alpha description"} {
		if r, found := tt.Find(label); !found || r.X != trafficLightX {
			t.Fatalf("sidebar text %q starts at %v, want %v (found=%t)", label, r.X, trafficLightX, found)
		}
	}
	if r, found := tt.Find(scopeLabel(m, skills.ScopeUser)); !found || r.X != trafficLightX-navPad {
		t.Fatalf("group header %q starts at %v, want %v (found=%t)", scopeLabel(m, skills.ScopeUser), r.X, trafficLightX-navPad, found)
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
	a.markDirty()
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

func TestSkillGroupCollapseAndKeyboard(t *testing.T) {
	a := previewApp(t)
	s, m := &a.skills, locales.In("zh-Hans")
	s.loaded = true
	mk := func(name string, scope skills.Scope, posse bool) skills.Skill {
		dir := filepath.Join(t.TempDir(), name)
		sk := skills.Skill{Name: name, Description: name + " desc", Scope: scope, Dir: dir, File: filepath.Join(dir, "SKILL.md")}
		sk.Meta.Posse = posse
		if name == "posse-rename" {
			sk.Source, sk.LockHash = "posse/rename", "v1"
		}
		return sk
	}
	s.cat.Skills = []skills.Skill{
		mk("posse-rename", skills.ScopeUser, true),
		mk("posse-tasks", skills.ScopeUser, true),
		mk("archify", skills.ScopeUser, false),
		mk("spreadsheets", skills.ScopePlugin, false),
	}
	s.updates = &skills.Updates{Latest: map[string]string{"posse-rename": "v2"}}
	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.skillsSidebar() })
	}, int(sidebarDefault()), 640)
	settle(tt)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		settle(tt)
	}
	// 默认全部展开
	for _, name := range []string{"posse-rename", "posse-tasks", "archify", "spreadsheets"} {
		if !tt.HasText(name) {
			t.Fatalf("missing skill %q before collapse", name)
		}
	}
	posseDir := s.cat.Skills[0].Dir
	if s.sel != posseDir {
		t.Fatalf("initial sel = %q, want %q", s.sel, posseDir)
	}

	// 收起 Posse 自带组：隐藏组内技能，保留标题和当前已选中技能，其他组不受影响
	posseLabel := scopeLabel(m, scopePosse)
	userLabel := scopeLabel(m, skills.ScopeUser)
	pluginLabel := scopeLabel(m, skills.ScopePlugin)
	click(posseLabel)
	if !tt.HasText(posseLabel) || tt.HasText("posse-rename") || tt.HasText("posse-tasks") {
		t.Fatal("collapsing Posse group did not hide its skills while keeping the header")
	}
	if !tt.HasText("archify") || !tt.HasText("spreadsheets") {
		t.Fatal("collapsing Posse group affected other groups")
	}
	if s.sel != posseDir {
		t.Fatalf("collapsing selected skill's group changed sel to %q", s.sel)
	}

	// 键盘向下导航跳过已收起的组，直接选中可见的 archify，再向下选中 spreadsheets
	click("archify")
	tt.Key(0, ui.KeyUp)
	settle(tt)
	if s.sel != s.cat.Skills[2].Dir {
		t.Fatalf("key up jumped into collapsed group: sel=%q", s.sel)
	}
	tt.Key(0, ui.KeyDown)
	settle(tt)
	if s.sel != s.cat.Skills[3].Dir {
		t.Fatalf("key down did not move to next visible skill: sel=%q", s.sel)
	}

	// 搜索时自动展开被收起分组里的命中项，搜索期间点标题可临时收起，清空后恢复原先收起状态
	click(m.SkillsSearchLabel())
	tt.Type("posse-rename")
	settle(tt)
	if !tt.HasText("posse-rename") {
		t.Fatal("search did not reveal matching skill inside collapsed group")
	}
	click(posseLabel)
	if tt.HasText("posse-rename") {
		t.Fatal("clicking group header during search did not collapse it temporarily")
	}
	s.query = ""
	a.markDirty()
	settle(tt)
	if tt.HasText("posse-rename") || !s.groupCollapsed[scopePosse] {
		t.Fatal("clearing search did not restore previous collapsed state")
	}

	// 只看有更新时同样自动展开命中分组，关闭后恢复收起
	s.onlyUpdates = true
	a.markDirty()
	settle(tt)
	if !tt.HasText("posse-rename") {
		t.Fatal("onlyUpdates filter did not reveal skill inside collapsed group")
	}
	s.onlyUpdates = false
	a.markDirty()
	settle(tt)
	if tt.HasText("posse-rename") {
		t.Fatal("clearing onlyUpdates did not restore collapsed state")
	}

	// 全部收起时上下键不越界
	click(userLabel)
	click(pluginLabel)
	if tt.HasText("archify") || tt.HasText("spreadsheets") {
		t.Fatal("collapsing remaining groups left skills visible")
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyUp)
	settle(tt)

	// 再次点击展开 Posse 组
	click(posseLabel)
	if !tt.HasText("posse-rename") || !tt.HasText("posse-tasks") {
		t.Fatal("clicking collapsed header did not expand group")
	}

	// releaseSkills 保留分组收起状态
	a.releaseSkills()
	if !a.skills.groupCollapsed[skills.ScopeUser] || !a.skills.groupCollapsed[skills.ScopePlugin] || a.skills.groupCollapsed[scopePosse] {
		t.Fatalf("releaseSkills did not preserve groupCollapsed: %+v", a.skills.groupCollapsed)
	}
}
