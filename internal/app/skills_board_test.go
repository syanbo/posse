package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/files"
	"posse/internal/skills"
	"posse/locales"
)

func TestSkillBrowserNavigation(t *testing.T) {
	root := t.TempDir()
	guide := filepath.Join(root, "references", "guide.md")
	if err := os.Mkdir(filepath.Dir(guide), 0700); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(root, "SKILL.md")
	for path, content := range map[string]string{
		entry: "# 发布说明\n\n发布前先读检查清单。",
		guide: "# 检查清单\n\n" + strings.Repeat("确认构建完成，再核对版本号。\n\n", 90),
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := previewApp(t)
	a.selected, a.workspaces, a.lastWS = skillsBoardID, nil, ""
	sk := skills.Skill{Name: "release-guide", Description: "发布流程", File: entry, Dir: root, Scope: skills.ScopeUser,
		Source: "example/release-guide", SourceURL: "https://example.com/release-guide"}
	other := skills.Skill{Name: "second-skill", Dir: t.TempDir(), Scope: skills.ScopeUser}
	a.skills = skillsView{visible: true, loaded: true, cat: skills.Catalog{
		Skills: []skills.Skill{sk, other},
		Issues: []skills.Issue{{Kind: skills.BrokenLink, Name: "old-guide", Path: filepath.Join(root, "old")}},
	}, mcp: previewMCP(root)}
	tt := newPreviewTester(a, true)
	draw := func() {
		for range 3 {
			skillsWork.Wait()
			tt.Frame()
		}
	}
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		draw()
	}
	m := locales.In("zh-Hans")
	panelLabel := a.withKey(m.KeysFilesPanelLabel(), "filesPanel")
	s := &a.skills
	draw()
	if s.reader.doc != nil || len(s.reader.tabs) != 0 || s.tree.panel || !tt.HasText("各家状态") {
		t.Fatal("opening a skill must show details with a closed file panel and no file tabs")
	}
	r, ok := tt.Find("MCP")
	if !ok || r.X >= navigationWidth()+a.sidebarWidth() {
		t.Fatal("Skills / MCP switch must be in the left sidebar")
	}
	actions := []string{m.CommonRevealInFinder(), m.SkillsOpenSourcePage(), m.SkillsUpdate(), m.CommonDelete()}
	if tt.HasText("详情") {
		t.Fatal("skill detail tab should display the skill name instead of 详情")
	}
	mainLeft := navigationWidth() + a.sidebarWidth()
	panelRect, ok := tt.Find(panelLabel)
	if !ok {
		t.Fatal("missing file panel toggle button")
	}
	for _, label := range actions {
		r, found := tt.Find(label)
		if !found || r.X < mainLeft || r.Y < panelRect.Y+panelRect.H {
			t.Fatalf("skill action %q is missing from the detail body: %+v", label, r)
		}
	}
	// 详情正文顶部不再重复渲染技能名称，只在顶栏首个标签展示
	detailOnly := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.skillDetail(sk) })
	}, 640, 640)
	if _, dup := detailOnly.Find(sk.Name); dup {
		t.Fatalf("skill detail body still renders duplicate skill title %q", sk.Name)
	}
	if !detailOnly.HasText(scopeLabel(m, skills.ScopeUser)) || !detailOnly.HasText(sk.Description) {
		t.Fatal("skill detail body missing metadata or description")
	}
	click(panelLabel)
	settle(tt)
	draw()
	click("references")
	if s.reader.doc != nil || len(s.reader.tabs[sk.Dir]) != 0 {
		t.Fatal("expanding the file panel or a folder opened a file")
	}
	click("guide.md")
	d := s.reader.doc
	if s.reader.path != guide || !tt.HasText("检查清单") {
		t.Fatal("did not open the selected document")
	}
	for _, label := range actions {
		if _, found := tt.Find(label); found {
			t.Fatalf("file view shows skill action %q", label)
		}
	}
	tt.Scroll(ui.Point{X: 530, Y: 360}, 0, 270)
	settle(tt)
	top := d.mdScroll.Y()
	if top == 0 {
		t.Fatal("guide did not scroll")
	}
	click("SKILL.md")
	if len(s.reader.tabs[sk.Dir]) != 2 || !tt.HasText("发布说明") {
		t.Fatal("opening a second file must append a tab and show its content")
	}
	click("guide.md")
	click(panelLabel)
	settle(tt)
	if s.tree.panel || s.reader.doc != d || d.mdScroll.Y() != top {
		t.Fatal("closing the file panel lost the open document or reading position")
	}
	click("release-guide")
	if s.reader.doc != nil || len(s.reader.tabs[sk.Dir]) != 2 || !tt.HasText("各家状态") {
		t.Fatal("clicking the same skill must show details and keep its file tabs")
	}
	click("second-skill")
	if _, found := tt.Find("guide.md"); found || s.reader.doc != nil {
		t.Fatal("switching skills did not start with the new skill's details")
	}
	if _, found := tt.Find(m.CommonMoveToTrash()); !found {
		t.Fatal("local skill is missing the move-to-trash action")
	}
	for _, label := range []string{m.SkillsOpenSourcePage(), m.SkillsUpdate(), m.CommonDelete()} {
		if _, found := tt.Find(label); found {
			t.Fatalf("skill without a source shows %q", label)
		}
	}
	click("release-guide")
	click("guide.md")
	click("MCP")
	if s.page != 1 || !tt.HasText("codex-cu") {
		t.Fatal("MCP service list missing")
	}
	r, _ = tt.Find("MCP")
	tt.ClickAt(ui.Point{X: r.X - 12, Y: r.Y + r.H/2})
	draw()
	click("体检")
	click("后退")
	tt.Key(ui.Cmd, ui.KeyB)
	settle(tt)
	if a.sidebarSlot() || s.page != 0 || s.issues || s.reader.doc != d || d.mdScroll.Y() != top {
		t.Fatal("navigating through MCP, health or hiding the left sidebar lost the document")
	}
	tt.Key(ui.Cmd, ui.KeyL)
	settle(tt)
	if !s.tree.panel || a.sidebarSlot() {
		t.Fatal("the two sidebars must toggle independently")
	}
	tt.Key(ui.Cmd, ui.KeyW)
	draw()
	if a.selected != skillsBoardID || s.reader.path != entry {
		t.Fatal("closing a file tab must keep the skills board and select the adjacent tab")
	}
	tt.Key(ui.Cmd, ui.KeyW)
	draw()
	if a.selected != skillsBoardID || s.reader.doc != nil || !tt.HasText("各家状态") {
		t.Fatal("closing the last file tab must return to the details")
	}
}

// 截图的目录和正文都放在内存里，避免读取机器上的同名技能或留下异步任务。
func previewSkillGuide(a *app) {
	sk := a.skills.cat.Skills[0]
	refs := filepath.Join(sk.Dir, "references")
	path := filepath.Join(refs, "guide.md")
	f := a.skills.tree.folder(sk.Dir)
	f.Set(sk.Dir, []files.Entry{{Name: "references", Dir: true}, {Name: "scripts", Dir: true}, {Name: "SKILL.md"}}, files.Stamp{}, nil)
	f.Set(refs, []files.Entry{{Name: "guide.md"}}, files.Stamp{}, nil)
	d := newFileDoc(path)
	a.applyContent(d, files.Content{ReadOnly: true, Text: "# Diagram guide\n\nChoose a diagram that answers your question.\n\n## Choose a diagram\n\n- Use a component diagram to show how services fit together.\n- Use a sequence diagram to follow a request.\n\n## Review the result\n\nCheck the labels and the direction of each connection."}, nil)
	a.skills.reader = skillReaderView{root: sk.Dir, path: path, doc: d, tabs: map[string][]*fileDoc{sk.Dir: {d}}}
	a.revealSkillPath(sk, path)
	a.skills.tree.panel = true
}

func TestSkillBrowserCompactToolbar(t *testing.T) {
	setUIType(maxUIFontSize, 0, 0)
	t.Cleanup(func() { setUIType(0, 0, 0) })
	a := previewApp(t)
	previewSkillsBoard(a, "")
	previewSkillGuide(a)
	a.state.SidebarWidth = sidebarMax()
	tt := newPreviewTesterSize(a, true, minWindowWidth, minWindowHeight)
	for _, label := range []string{"archify", "查看源码", a.withKey("开关文件栏", "filesPanel"), "关闭技能页"} {
		r, ok := tt.Find(label)
		if !ok || r.X+r.W > minWindowWidth || r.W <= 0 {
			t.Fatalf("%s does not fit: %+v", label, r)
		}
	}
	if _, ok := tt.Find("技能操作"); ok {
		t.Fatal("file toolbar still shows skill management actions")
	}
	if err := tt.Click("查看源码"); err != nil {
		t.Fatal(err)
	}
	if a.skills.reader.doc.preview {
		t.Fatal("compact toolbar did not switch the file to source")
	}
	// 超长技能名在窄工具栏里应被截断省略，不把右侧工具按钮顶出窗口
	longName := "plugin-namespace:very-long-skill-name-that-must-truncate-in-toolbar"
	a.skills.cat.Skills[0].Name = longName
	a.markDirty()
	tt.Frame()
	for _, label := range []string{"预览", a.withKey("开关文件栏", "filesPanel"), "关闭技能页"} {
		r, ok := tt.Find(label)
		if !ok || r.X+r.W > minWindowWidth || r.W <= 0 {
			t.Fatalf("%s pushed out by long skill name: %+v", label, r)
		}
	}
}

func TestSkillFilePanelRemount(t *testing.T) {
	a := previewApp(t)
	previewSkillsBoard(a, "")
	previewSkillGuide(a)
	s := &a.skills
	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() { a.skillsBoard() })
	}, 960, 600)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tree := locales.In("zh-Hans").KeysFileTreeLabel()
	for _, away := range []string{"MCP", "health", "no match"} {
		switch away {
		case "MCP":
			s.page = 1
		case "health":
			s.issues = true
		case "no match":
			s.query = "unmatched-skill"
		}
		a.markDirty()
		tt.Frame()
		if _, ok := tt.Find(tree); ok {
			t.Fatalf("%s kept file tree mounted", away)
		}
		s.page, s.issues, s.query = 0, false, ""
		a.markDirty()
		tt.Frame()
		if r, ok := tt.Find(tree); !ok || r.W <= 0 || r.H <= 0 {
			t.Fatalf("tree did not reappear after %s without another input: %+v", away, r)
		}
	}
}

func TestSkillLastUpdateKeepsFileWithSidebarClosed(t *testing.T) {
	a := previewApp(t)
	previewSkillsBoard(a, "")
	s := &a.skills
	sk := s.cat.Skills[3]
	s.updates.Latest = map[string]string{sk.Name: "new"}
	s.onlyUpdates = true
	d := newFileDoc(sk.File)
	s.sel, s.reader = sk.Dir, skillReaderView{root: sk.Dir, path: sk.File, doc: d}
	a.state.SidebarHidden = true
	tt := newPreviewTester(a, true)
	if a.sidebarSlot() || !s.onlyUpdates || s.reader.doc != d {
		t.Fatal("file must be open while filtering available updates with the sidebar closed")
	}
	delete(s.updates.Latest, sk.Name)
	a.markDirty()
	tt.Frame()
	if s.onlyUpdates || s.sel != sk.Dir || s.reader.doc != d {
		t.Fatalf("after updating the last skill: filter=%t selected=%q doc=%p", s.onlyUpdates, s.sel, s.reader.doc)
	}
}

func TestPreviewSkillsBrowser(t *testing.T) {
	if os.Getenv("POSSE_PREVIEW_DIR") == "" {
		t.Skip("set POSSE_PREVIEW_DIR to render previews")
	}
	for _, tc := range []struct {
		name  string
		dark  bool
		width int
		files bool
	}{{"details-dark", true, 1200, false}, {"files-dark", true, 1200, true}, {"files-narrow-light", false, minWindowWidth, true}} {
		a := previewApp(t)
		previewSkillsBoard(a, "")
		if tc.files {
			previewSkillGuide(a)
		}
		tt := newPreviewTesterSize(a, tc.dark, tc.width, 720)
		settle(tt)
		savePNG(t, tt, "skills-"+tc.name+".png")
	}
}

func TestSkillBrowserTabOverflow(t *testing.T) {
	a := previewApp(t)
	previewSkillsBoard(a, "")
	sk := a.skills.cat.Skills[0]
	a.selectSkillDetail(sk)
	r := &a.skills.reader
	r.tabs = make(map[string][]*fileDoc)
	for _, name := range []string{"architecture.md", "authoring.md", "repository.md", "migration.md", "references.md", "examples.md", "layouts.md", "releases.md"} {
		d := newFileDoc(filepath.Join(sk.Dir, name))
		r.tabs[sk.Dir] = append(r.tabs[sk.Dir], d)
	}
	tt := newPreviewTesterSize(a, true, minWindowWidth, minWindowHeight)
	checkVisible := func(name string) {
		t.Helper()
		a.selectSkillDocument(sk, filepath.Join(sk.Dir, name))
		settle(tt)
		tab, ok := tt.Find(name)
		detail, _ := tt.Find(sk.Name)
		panel, _ := tt.Find(a.withKey("开关文件栏", "filesPanel"))
		if !ok || tab.X+tab.W/2 <= detail.X+detail.W || tab.X+tab.W/2 >= panel.X {
			t.Fatalf("selected tab %s is outside the scrollable strip: tab=%v detail=%v panel=%v", name, tab, detail, panel)
		}
	}
	checkVisible("releases.md")
	checkVisible("architecture.md")
}
