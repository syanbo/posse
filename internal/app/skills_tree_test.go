package app

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/files"
	"posse/internal/skills"
)

func TestSkillTreeBrowseAndKeys(t *testing.T) {
	root := t.TempDir()
	refs := filepath.Join(root, "references")
	if err := os.Mkdir(refs, 0o755); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(root, "SKILL.md")
	file := filepath.Join(refs, "guide.md")
	for _, path := range []string{entry, file} {
		if err := os.WriteFile(path, []byte("# Sample"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sk := skills.Skill{Name: "demo", Dir: root, File: entry, Scope: skills.ScopeUser}
	a := previewApp(t)
	a.workspaces = nil
	a.skills.loaded = true
	var query string
	tt := newTester(func() {
		a.runPending()
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			fieldInput(&query, "filter").Label("filter")
			a.skillFilesList(sk, false)
		})
	}, 310, 420)
	draw := func() {
		for range 3 {
			tt.Frame()
			skillsWork.Wait()
		}
	}
	click := func(name string) {
		t.Helper()
		if err := tt.Click(name); err != nil {
			t.Fatal(err)
		}
		draw()
	}
	key := func(k ui.Key) {
		tt.Key(0, k)
		draw()
	}
	draw()
	f := a.skills.tree.roots[root]
	if f == nil || !f.Loaded(root) || f.Loaded(refs) || a.skills.reader.path != "" {
		t.Fatal("opening the file tree opened a document or read a nested directory")
	}
	click("收起 demo")
	if tt.HasText("SKILL.md") || a.skills.reader.path != "" {
		t.Fatal("collapsing the root opened a file or left files visible")
	}
	click("展开 demo")
	key(ui.KeyRight)
	if f.cursor != refs {
		t.Fatal("keyboard did not follow the root click")
	}
	click("filter")
	key(ui.KeyDown)
	if f.cursor != refs {
		t.Fatal("typing in the search field moved the tree cursor")
	}
	click("SKILL.md")
	if a.skills.reader.path != entry {
		t.Fatalf("file selection opened %q", a.skills.reader.path)
	}
	click("references")
	if _, ok := tt.Find("guide.md"); !ok {
		t.Fatal("expanded folder does not contain guide")
	}
	key(ui.KeyDown)
	if f.cursor != file || a.skills.reader.path != entry {
		t.Fatalf("down moved focus to %q, document to %q", f.cursor, a.skills.reader.path)
	}
	key(ui.KeyEnter)
	if a.skills.reader.path != file {
		t.Fatalf("enter opened %q", a.skills.reader.path)
	}
	key(ui.KeyLeft)
	key(ui.KeyLeft)
	if f.Expanded(refs) || a.skills.reader.path != file {
		t.Fatal("left should fold the directory and keep its document open")
	}
	click("收起 demo")
	if f.open || a.skills.reader.path != file {
		t.Fatal("root disclosure changed the current document")
	}
	a.revealSkillPath(sk, file)
	a.markDirty()
	draw()
	if _, ok := tt.Find("guide.md"); !ok || f.cursor != file {
		t.Fatal("link did not reveal nested document")
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	a.skills.tree.rescan([]skills.Skill{sk})
	a.markDirty()
	draw()
	updated := a.skills.tree.roots[root]
	if !updated.open || !updated.Expanded(refs) {
		t.Fatal("rescan lost the open directories")
	}
	if _, ok := tt.Find("guide.md"); ok {
		t.Fatal("rescan retained a missing file")
	}
}

func TestSkillTreeReopenScroll(t *testing.T) {
	a := previewApp(t)
	a.skills.loaded = true
	sk := skills.Skill{Name: "example", Dir: t.TempDir(), Scope: skills.ScopeUser}
	f := a.skills.tree.folder(sk.Dir)
	var entries []files.Entry
	for i := range 64 {
		entries = append(entries, files.Entry{Name: fmt.Sprintf("example-%02d.md", i)})
	}
	f.Set(sk.Dir, entries, files.Stamp{}, nil)
	visible := ui.NewSignal(true)
	tt := newTester(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Show(visible, func() {
				a.skillFilesList(sk, false)
			})
		})
	}, 300, 240)
	tt.Frame()
	tt.Frame()
	f.list.ScrollTo(40, style.Start)
	tt.Frame()
	tt.Frame()
	first, _ := f.list.Visible()
	if first < 30 {
		t.Fatalf("tree did not scroll: first row %d", first)
	}
	visible.Set(false)
	tt.Frame()
	tt.Frame()
	visible.Set(true)
	tt.Frame()
	tt.Frame()
	if got, _ := f.list.Visible(); got != first {
		t.Fatalf("first row after reopening = %d, want %d", got, first)
	}
}

func TestSkillFilePanelSlideResizeAndCompactSelection(t *testing.T) {
	const wide = 1000
	a := previewApp(t)
	a.home = t.TempDir()
	sk := skills.Skill{Name: "demo", Dir: t.TempDir()}
	sk.File = filepath.Join(sk.Dir, "SKILL.md")
	if err := os.WriteFile(sk.File, []byte("# Demo"), 0600); err != nil {
		t.Fatal(err)
	}
	tt := newTester(func() {
		a.runPending()
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			a.skillFilePanelButton()
			a.skillFileLayout(sk, func() { ui.Text("main") })
		})
	}, wide, 600)
	t.Cleanup(skillsWork.Wait)
	tt.Frame()
	tt.Frame()
	if a.skills.tree.roots[sk.Dir] != nil || tt.HasText("SKILL.md") {
		t.Fatal("closed panel read files")
	}
	label := a.withKey("开关文件栏", "filesPanel")
	click(t, tt, label)
	tt.Advance(65 * time.Millisecond)
	mid, ok := tt.Find("收起 demo")
	if !ok {
		t.Fatal("opening panel is missing the tree root")
	}
	tt.Advance(450 * time.Millisecond)
	root, ok := tt.Find("收起 demo")
	if !ok || root.X >= mid.X {
		t.Fatalf("panel did not slide in: mid %v, end %v", mid, root)
	}
	edge := float32(wide - filesPanelDefault)
	tt.MoveTo(ui.Point{X: edge, Y: 300})
	tt.Frame()
	if tt.Cursor() != style.CursorResizeEW {
		t.Fatal("missing resize cursor")
	}
	tt.Press(ui.Point{X: edge, Y: 300}, 0)
	tt.MoveTo(ui.Point{X: edge - 60, Y: 300})
	tt.Frame()
	tt.Release(ui.Point{X: edge - 60, Y: 300})
	tt.Frame()
	waitState(t, a.home, func(s uiState) bool { return s.SkillPanelWidth == filesPanelDefault+60 })
	tt.Resize(440, 600)
	settle(tt)
	skillsWork.Wait()
	tt.Frame()
	if err := tt.Click("SKILL.md"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if a.skills.tree.panel || a.skills.reader.path != sk.File || tt.HasText("收起 demo") {
		t.Fatal("narrow panel did not yield to the selected file")
	}
}
