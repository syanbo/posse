package app

import (
	"os"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/skills"
	"posse/locales"
)

func TestMCPHealthReturnKeepsServiceAndScroll(t *testing.T) {
	a := previewApp(t)
	previewSkillsBoard(a, "")
	s := &a.skills
	s.page, s.mcpSel = 1, "iphone-use"
	tt := newPreviewTesterSize(a, true, 840, 520)
	m := locales.In("zh-Hans")
	tt.Scroll(ui.Point{X: 680, Y: 360}, 0, 170)
	tt.Frame()
	y := s.mcpBrowse.detailScroll.Y()
	if y <= 0 {
		t.Fatalf("MCP detail did not scroll: %+v", s.mcpBrowse.detailScroll)
	}
	if err := tt.Click(m.McpIssuesLabel()); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !s.mcpBrowse.issues || !tt.HasText(m.McpIssuesNote()) {
		t.Fatal("health check did not open")
	}
	if err := tt.Click(m.SkillsIssuesFound(len(s.mcp.Issues))); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.mcpBrowse.issues || s.mcpSel != "iphone-use" || s.mcpBrowse.detailScroll.Y() != y {
		t.Fatalf("health return lost reading position: %q, scroll %v (want %v)", s.mcpSel, s.mcpBrowse.detailScroll.Y(), y)
	}
	tt.Key(ui.Cmd, ui.KeyB)
	settle(tt)
	if _, ok := tt.Find(m.McpListLabel()); ok || s.mcpSel != "iphone-use" {
		t.Fatal("collapsing the sidebar did not keep the MCP detail open")
	}
	tt.Key(ui.Cmd, ui.KeyB)
	settle(tt)
	if _, ok := tt.Find(m.McpListLabel()); !ok {
		t.Fatal("MCP list did not return with the project sidebar")
	}
}

func TestMCPHeadingWithFilteredAndReservedNames(t *testing.T) {
	s := skillsView{mcp: skills.MCPCatalog{
		Servers: []skills.MCPServer{{Name: "example"}, {Name: "issues"}},
		Issues:  []skills.MCPIssue{{Kind: skills.MCPMismatch, Name: "example"}},
	}, mcpSel: "issues", query: "skill-only"}
	m := locales.In("zh-Hans")
	if got := s.mcpHeading(m); got != "issues" {
		t.Fatalf("real server named issues lost: %q", got)
	}
	s.mcpBrowse.issues = true
	if got := s.mcpHeading(m); got != m.McpIssuesLabel() {
		t.Fatalf("health header: %q", got)
	}
	s.mcp.Issues = nil
	s.mcpQuery = "example"
	if got := s.mcpHeading(m); got != "example" || s.mcpBrowse.issues {
		t.Fatalf("selection after rescan and filter: %q, health=%t", got, s.mcpBrowse.issues)
	}
}

func TestMCPHealthKeyboardAndRescan(t *testing.T) {
	a := previewApp(t)
	previewSkillsBoard(a, "")
	s, m := &a.skills, locales.In("zh-Hans")
	s.page, s.mcpBrowse.issues = 1, true
	s.mcpSel = s.mcp.Servers[0].Name
	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.skillsSidebar() })
	}, int(sidebarMin()), 640)
	focusList := func() {
		t.Helper()
		r, ok := tt.Find(m.McpListLabel())
		if !ok {
			t.Fatal("MCP list not found")
		}
		tt.ClickAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H - 4})
	}
	focusList()
	tt.Key(0, ui.KeyUp)
	if !s.mcpBrowse.issues {
		t.Fatal("up from health exited without a preceding row")
	}
	tt.Key(0, ui.KeyDown)
	if s.mcpBrowse.issues || s.mcpSel != s.mcp.Servers[0].Name {
		t.Fatalf("down from health landed on %q, health=%t", s.mcpSel, s.mcpBrowse.issues)
	}
	tt.Key(0, ui.KeyDown)
	if s.mcpSel != s.mcp.Servers[1].Name {
		t.Fatalf("down from first service landed on %q", s.mcpSel)
	}
	s.mcpBrowse.issues, s.mcpQuery = true, "missing service"
	a.markDirty()
	tt.Frame()
	focusList()
	for _, key := range []ui.Key{ui.KeyDown, ui.KeyUp} {
		tt.Key(0, key)
		if !s.mcpBrowse.issues {
			t.Fatal("an arrow key exited health with no matching services")
		}
	}
	s.mcp.Issues = nil
	s.mcpQuery = "iphone"
	a.markDirty()
	tt.Frame()
	if s.mcpBrowse.issues || s.mcpSel != "iphone-use" {
		t.Fatalf("rescan selection: %q, health=%t", s.mcpSel, s.mcpBrowse.issues)
	}
}

func TestMCPNarrowSidebarHeader(t *testing.T) {
	a := previewApp(t)
	previewSkillsBoard(a, "")
	s, m := &a.skills, locales.In("zh-Hans")
	s.page = 1
	width := sidebarMin()
	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.skillsSidebar() })
	}, int(width), 640)
	filter, filterOK := tt.Find(m.SkillsAgentFilter())
	refresh, refreshOK := tt.Find(m.SkillsRescan())
	if !filterOK || !refreshOK || filter.W != compactBox() || refresh.W != filter.W || refresh.H != filter.H || refresh.Y != filter.Y {
		t.Fatalf("mismatched sidebar buttons: filter=%v refresh=%v", filter, refresh)
	}
	count, countOK := tt.Find(m.McpCount(len(s.mcp.Servers)))
	sort, sortOK := tt.Find(m.SkillsSortLabel())
	if !countOK || !sortOK || count.X != trafficLightX || count.X+count.W > sort.X || sort.X+sort.W != width-iconBarPad() || count.Y < sort.Y || count.Y+count.H > sort.Y+sort.H {
		t.Fatalf("MCP count and sort do not fit: count=%v sort=%v width=%v", count, sort, width)
	}
}

func TestPreviewMCPSidebar(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, size := range []struct {
		name  string
		width int
		dark  bool
	}{{"wide-dark", 1200, true}, {"narrow-light", 720, false}} {
		a := previewApp(t)
		previewSkillsBoard(a, "")
		a.skills.page, a.skills.mcpSel = 1, "iphone-use"
		tt := newPreviewTesterSize(a, size.dark, size.width, 720)
		savePNG(t, tt, "mcp-sidebar-"+size.name+".png")
	}
}
