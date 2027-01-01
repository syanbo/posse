package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/files"
	"posse/internal/skills"
)

func TestSkillReaderLinksImagesAndSource(t *testing.T) {
	dir := t.TempDir()
	notes := filepath.Join(dir, "notes")
	if err := os.MkdirAll(filepath.Join(notes, "drafts"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("notes/drafts", filepath.Join(dir, "shortcut")); err != nil {
		t.Fatal(err)
	}
	sk := skills.Skill{Dir: dir, File: filepath.Join(dir, "SKILL.md")}
	guide := filepath.Join(dir, "notes", "User Guide.md")
	body := "# Guide\n\n![demo](../icon.png)\n\n" + strings.Repeat("more text\n\n", 80)
	for path, b := range map[string][]byte{
		sk.File:                        []byte("---\nname: demo\n---\n\nFirst [browse notes](notes).\n\nThen [**`go to guide`**](shortcut/../User%20Guide.md#top)."),
		guide:                          []byte(body),
		filepath.Join(dir, "icon.png"): historyImagePNG(t, 3, 5),
	} {
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := previewApp(t)
	a.workspaces = nil
	a.selected = skillsBoardID
	r := &a.skills.reader
	t.Cleanup(r.close)
	a.readSkillDocument(sk, sk.File)
	var guideLabelWidth float32
	tt := newTester(func() {
		a.runPending()
		guideLabelWidth = ui.ShapeText("go to guide", s.Of(s.Font(monoFont), s.FontSize(a.mdSize()*0.85), s.FontWeight(s.Weight(fwBold))), 0).Width
		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			a.skillDocumentModeButton()
			a.skillDocumentView(sk)
		})
	}, 700, 350)
	until(t, tt, "skill entry", func() bool { return tt.HasText("go to guide") && tt.HasText("name") })
	if err := tt.Click("browse notes"); err != nil {
		t.Fatal(err)
	}
	folder := a.skills.tree.folder(sk.Dir)
	if r.path != sk.File || len(r.tabs[dir]) != 1 || !a.skills.tree.panel || folder.cursor != notes || !folder.Expanded(notes) {
		t.Fatal("directory link should reveal and expand its folder while keeping the document open")
	}
	tt.Key(ui.Cmd, ui.KeyF)
	tt.Type("guide")
	tt.Frame()
	if !r.doc.find.open || r.doc.find.n != 1 || !tt.HasText("1/1") {
		t.Fatalf("inline code link missing from find results: %+v", r.doc.find)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	bounds, ok := tt.Find("go to guide")
	// 文件链接以统一芯片渲染（左右 Padding 6+6 + 图标 0.95*mdSize + Gap 4 + 粗体行内代码文本）
	guideChipWidth := guideLabelWidth + 12 + 4 + a.mdSize()*0.95
	if !ok || bounds.W < guideChipWidth-1.5 || bounds.W > guideChipWidth+1.5 {
		t.Fatalf("file link bounds %+v, want file chip width %.1f (label %.1f)", bounds, guideChipWidth, guideLabelWidth)
	}
	tt.ClickAt(ui.Point{X: bounds.X + 4, Y: bounds.Y + bounds.H/2})
	until(t, tt, "linked guide", func() bool { return r.path == guide && tt.HasText("Guide") })
	if entry := waitHistoryImage(t, r.doc.mdImgs, "../icon.png"); entry.err != nil || entry.w != 3 || entry.h != 5 {
		t.Fatalf("nested image: %+v", entry)
	}
	tt.Frame()
	tt.Scroll(ui.Point{X: 300, Y: 200}, 0, 150)
	tt.Frame()
	y := r.doc.mdScroll.Y()
	if y <= 0 {
		t.Fatal("markdown reader did not scroll")
	}
	if err := tt.Click("查看源码"); err != nil {
		t.Fatal(err)
	}
	if r.doc.preview || !r.doc.ed.ReadOnly || r.doc.ed.Buffer.String() != body {
		t.Fatal("source should show the full read-only file")
	}
	if err := tt.Click("预览"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !r.doc.preview || r.doc.mdScroll.Y() != y || a.selected != skillsBoardID || len(a.files) != 0 {
		t.Fatalf("returning to preview: scroll=%v want %v, selected=%q, file workspaces=%d", r.doc.mdScroll.Y(), y, a.selected, len(a.files))
	}
}

func TestSkillTreeAndMarkdownShareSymlinkedDocument(t *testing.T) {
	root := t.TempDir()
	drafts := filepath.Join(root, "notes", "drafts")
	if err := os.MkdirAll(drafts, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("notes/drafts", filepath.Join(root, "shortcut")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "away")); err != nil {
		t.Fatal(err)
	}
	sk := skills.Skill{Name: "demo", Dir: root, File: filepath.Join(root, "SKILL.md")}
	draft := filepath.Join(drafts, "draft.md")
	imageLink := "shortcut/../../icon.png"
	for path, body := range map[string][]byte{
		draft:                           []byte("Follow [Back to entry](../../SKILL.md)."),
		sk.File:                         []byte("Follow [Read draft](shortcut/../../notes/drafts/draft.md).\n\nTry [Outside](away/../SKILL.md).\n\n![icon](" + imageLink + ")"),
		filepath.Join(root, "icon.png"): historyImagePNG(t, 4, 3),
	} {
		if err := os.WriteFile(path, body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := previewApp(t)
	r := &a.skills.reader
	t.Cleanup(r.close)
	tt := newTester(func() {
		a.runPending()
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Column().Style(s.Width(230), s.Height(s.Fill)).Children(func() { a.skillFilesList(sk, false) })
			ui.Column().Style(s.Grow(1), s.Height(s.Fill)).Children(func() { a.skillDocumentView(sk) })
		})
	}, 740, 500)
	until(t, tt, "skill tree", func() bool { return tt.HasText("shortcut") })
	if err := tt.Click("shortcut"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "link contents", func() bool { return tt.HasText("draft.md") })
	if err := tt.Click("draft.md"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "draft document", func() bool { return tt.HasText("Back to entry") })
	first := r.doc
	if r.path != draft || len(r.tabs[root]) != 1 {
		t.Fatalf("tree opened %q, want %q and one tab", r.path, draft)
	}
	if err := tt.Click("Back to entry"); err != nil {
		t.Fatal(err)
	}
	if r.path != sk.File {
		t.Fatalf("back link opened %q, want %q: %s", r.path, sk.File, a.err)
	}
	until(t, tt, "entry document", func() bool { return tt.HasText("Read draft") })
	entry := r.doc
	if image := waitHistoryImage(t, entry.mdImgs, imageLink); image.err != nil || image.w != 4 || image.h != 3 {
		t.Fatalf("image through nested symlink: %+v", image)
	}
	if err := tt.Click("Outside"); err != nil || r.doc != entry || a.err == "" {
		t.Fatalf("outside link: click=%v, path=%q, application error=%q", err, r.path, a.err)
	}
	if err := tt.Click("Read draft"); err != nil || r.doc != first || len(r.tabs[root]) != 2 {
		t.Fatalf("markdown did not reuse the tree tab: click=%v, tabs=%d", err, len(r.tabs[root]))
	}
}

func TestSkillDocumentZoomShortcuts(t *testing.T) {
	a := previewApp(t)
	previewSkillsBoard(a, "")
	previewSkillGuide(a)
	tt := newPreviewTester(a, true)
	termSize := a.fontSize
	for _, mode := range []string{"preview", "source"} {
		if mode == "source" {
			if err := tt.Click("查看源码"); err != nil {
				t.Fatal(err)
			}
		}
		for _, step := range []struct {
			key  ui.Key
			want float32
		}{{ui.KeyEqual, defaultEditorFontSize + 1}, {ui.KeyMinus, defaultEditorFontSize}, {ui.KeyMinus, defaultEditorFontSize - 1}, {ui.Key0, defaultEditorFontSize}} {
			tt.Key(ui.Cmd, step.key)
			tt.Frame()
			if a.editorSize != step.want || a.fontSize != termSize {
				t.Fatalf("%s key %v: editor=%v want %v, terminal=%v want %v", mode, step.key, a.editorSize, step.want, a.fontSize, termSize)
			}
		}
	}
}

func TestSkillReaderDiscardsLateResultsAndHandlesUnreadable(t *testing.T) {
	dir := t.TempDir()
	sk := skills.Skill{Dir: dir, File: filepath.Join(dir, "SKILL.md")}
	if err := os.WriteFile(sk.File, []byte("# Entry"), 0600); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "check.sh")
	if err := os.WriteFile(script, []byte("echo ok"), 0600); err != nil {
		t.Fatal(err)
	}
	a := previewApp(t)
	r := &a.skills.reader
	a.readSkillDocument(sk, sk.File)
	skillsWork.Wait()
	late := a.pending
	a.pending = nil
	a.readSkillDocument(sk, script)
	if r.doc.kind != docLoading || r.path != script {
		t.Fatalf("outdated result in second document: kind=%d path=%q", r.doc.kind, r.path)
	}
	skillsWork.Wait()
	a.runPending()
	for _, apply := range late {
		apply()
	}
	if r.doc.kind != docText || !r.doc.ed.ReadOnly || r.doc.ed.Buffer.String() != "echo ok" {
		t.Fatal("script should be shown as read-only source")
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	sk.File = filepath.Join(alias, "SKILL.md")
	a.readSkillDocument(sk, sk.File)
	skillsWork.Wait()
	a.runPending()
	if r.path != filepath.Join(dir, "SKILL.md") || r.doc.kind != docText {
		t.Fatal("the alias reported by the catalog did not open its entry in the real directory")
	}

	bin := filepath.Join(dir, "icon.bin")
	if err := os.WriteFile(bin, []byte{0, 1, 2}, 0600); err != nil {
		t.Fatal(err)
	}
	huge := filepath.Join(dir, "huge.txt")
	if err := os.WriteFile(huge, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(huge, files.MaxSize+1); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "other")
	if err := os.Symlink(filepath.Dir(dir), link); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]docKind{
		bin: docBinary, huge: docTooLarge, filepath.Join(dir, "missing"): docError, link: docError,
	} {
		a.readSkillDocument(sk, path)
		skillsWork.Wait()
		a.runPending()
		if r.path != path || r.doc.kind != want {
			t.Errorf("%q: kind %d want %d", path, r.doc.kind, want)
		}
	}
	a.readSkillDocument(sk, sk.File)
	skillsWork.Wait()
	r.close()
	a.runPending()
	if r.doc != nil || r.path != "" {
		t.Fatal("closed reader restored a pending file")
	}
}

func TestSkillFileTabsSelectionAndLifetime(t *testing.T) {
	base := t.TempDir()
	makeSkill := func(name string) skills.Skill {
		t.Helper()
		dir := filepath.Join(base, name)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for path, body := range map[string]string{"SKILL.md": "# " + name, "notes.md": "# Notes"} {
			if err := os.WriteFile(filepath.Join(dir, path), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return skills.Skill{Dir: dir, File: filepath.Join(dir, "SKILL.md"), Name: name}
	}
	alpha, beta := makeSkill("alpha"), makeSkill("beta")
	a := previewApp(t)
	r := &a.skills.reader
	t.Cleanup(r.close)
	a.selectSkillDetail(alpha)
	if r.doc != nil || r.path != "" || len(r.tabs) != 0 {
		t.Fatal("selecting a skill should open just its details")
	}
	a.selectSkillDocument(alpha, alpha.File)
	first := r.doc
	first.preview = false
	secondPath := filepath.Join(alpha.Dir, "notes.md")
	a.selectSkillDocument(alpha, secondPath)
	second := r.doc
	skillsWork.Wait()
	a.runPending()
	if first.kind != docText || second.kind != docText {
		t.Fatal("both documents should finish loading when selected in quick succession")
	}
	scrollTT := newTester(func() {
		ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).TrackScroll(&second.mdScroll).Children(func() {
			ui.Box().Style(s.Height(400))
		})
	}, 200, 100)
	second.mdScroll.ScrollTo(0, 85)
	scrollTT.Frame()
	scrollTT.Close()
	a.selectSkillDocument(alpha, secondPath)
	if r.doc != second || len(r.tabs[alpha.Dir]) != 2 || r.doc.mdScroll.Y() != 85 {
		t.Fatal("reopening a file should reuse its view and scroll position")
	}
	a.selectSkillDetail(beta)
	if r.doc != nil || len(r.tabs[beta.Dir]) != 0 {
		t.Fatal("a different skill should open on its own details")
	}
	a.selectSkillDocument(beta, beta.File)
	other := r.doc
	a.selectSkillDetail(alpha)
	tt := newTester(func() {
		a.runPending()
		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() { a.skillTabs(alpha) })
	}, 580, 50)
	tt.Frame()
	if r.path != "" || len(r.tabs[alpha.Dir]) != 2 || !tt.HasText(alpha.Name) || tt.HasText("详情") || !tt.HasText("notes.md") {
		t.Fatal("returning to a skill should show its name tab with its file tabs")
	}
	if err := tt.Click("SKILL.md"); err != nil || r.doc != first || first.preview {
		t.Fatalf("clicking an existing tab lost its source view: %v", err)
	}
	if err := tt.Click(alpha.Name); err != nil || r.doc != nil {
		t.Fatalf("could not return to pinned skill details: %v", err)
	}
	if err := tt.Click("notes.md"); err != nil || r.doc != second || r.doc.mdScroll.Y() != 85 {
		t.Fatalf("could not restore the second file: %v", err)
	}
	b, ok := tt.Find("notes.md")
	if !ok {
		t.Fatal("notes tab missing")
	}
	tt.MiddleClickAt(ui.Point{X: b.X + b.W/2, Y: b.Y + b.H/2})
	if r.doc != first || len(r.tabs[alpha.Dir]) != 1 {
		t.Fatal("closing the active file should select its neighbor")
	}
	if err := tt.Click("关闭文件"); err != nil || r.doc != nil || len(r.tabs[alpha.Dir]) != 0 {
		t.Fatalf("closing the final file should select details: %v", err)
	}
	a.selectSkillDocument(beta, beta.File)
	if r.doc != other {
		t.Fatal("closing files in another skill affected the open document")
	}
	skillsWork.Wait()
	a.rescanSkillDocuments([]skills.Skill{alpha})
	a.runPending()
	if r.doc != nil || len(r.tabs) > 0 {
		t.Fatal("removing a skill should discard even its pending file results")
	}
}
