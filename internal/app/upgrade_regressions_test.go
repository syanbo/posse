package app

import (
	"fmt"
	"image/color"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/internal/files"
	"posse/internal/gitx"
	"posse/internal/skills"
	"posse/internal/store"
	"posse/locales"
)

// 守卫分栏模式下焦点格选中标签底部的强调色短线（tabMark）不被拖拽落点 DrawOver 覆盖。
func TestRegressionSplitTabFocusMarkNotOverwrittenByDrag(t *testing.T) {
	a := previewApp(t)
	a.selected = "w1"
	a.state.SidebarHidden = true
	w := a.workspace("w1")
	w.Terminals = []terminalInfo{
		{ID: "t1", Agent: "claude", Name: "LeftTab", Running: true},
		{ID: "t2", Agent: "codex", Name: "RightTab", Running: true},
	}
	a.state.Panes = map[string]layoutState{w.ID: twoCols([]string{"t1"}, []string{"t2"}, 0)}
	a.activeTerm[w.ID] = "t1"
	a.pane = 0

	tt := newPreviewTesterSize(a, true, 1200, 760)
	tt.Frame()

	leftRect, ok := tt.Find("LeftTab")
	if !ok {
		t.Fatal("LeftTab not found")
	}
	rightRect, ok := tt.Find("RightTab")
	if !ok {
		t.Fatal("RightTab not found")
	}
	// tabMark 在标签底缘画 2px 高强调色短线；tt.Find 可能返回文字框或整行标签框，扫描底缘附近至顶栏底缘的 2x 像素。
	img := tt.Image()
	accent := posseTheme(true).Accent
	hasAccentNearBottom := func(r ui.Rect) bool {
		x := int((r.X + r.W/2) * 2)
		for y := int((r.Y + r.H - 3) * 2); y <= int(42*2) && y < img.Bounds().Max.Y; y++ {
			if y < 0 {
				continue
			}
			c := img.RGBAAt(x, y)
			if colorClose(c, accent, 35) {
				return true
			}
		}
		return false
	}
	if !hasAccentNearBottom(leftRect) {
		t.Fatalf("focused split term tab missing tabMark accent underline (leftRect=%+v, rightRect=%+v)", leftRect, rightRect)
	}
	if hasAccentNearBottom(rightRect) {
		t.Fatalf("unfocused split term tab unexpectedly shows accent underline (rightRect=%+v)", rightRect)
	}

	// 同理验证文件标签（docTab）在分栏焦点格也绘制 tabMark。
	root := filesWorkspace(t, a)
	a.selected = "w2"
	w2 := a.workspace("w2")
	a.openFile(w2, filepath.Join(root, "main.go"), 0, [2]int{})
	fv := a.files[w2.ID]
	goDoc := fv.cur
	a.openFile(w2, filepath.Join(root, "README.md"), 0, [2]int{})
	mdDoc := fv.cur
	a.state.Panes = map[string]layoutState{w2.ID: twoCols([]string{docKey(goDoc)}, []string{docKey(mdDoc)}, 0)}
	fv.cur = goDoc
	a.pane = 0
	a.markDirty()
	tt.Frame()
	img = tt.Image()
	goRect, ok := tt.Find("main.go")
	if !ok {
		t.Fatal("main.go docTab not found")
	}
	if !hasAccentNearBottom(goRect) {
		t.Fatalf("focused split docTab missing tabMark accent underline (goRect=%+v)", goRect)
	}
}

func colorClose(a color.RGBA, b style.Color, tol int) bool {
	dr := int(a.R) - int(b.R)
	dg := int(a.G) - int(b.G)
	db := int(a.B) - int(b.B)
	if dr < 0 {
		dr = -dr
	}
	if dg < 0 {
		dg = -dg
	}
	if db < 0 {
		db = -db
	}
	return dr <= tol && dg <= tol && db <= tol
}

// 守卫新建工作区弹窗在焦点切到初始提示词框后，markDirty 不会让名称框抢回焦点。
func TestRegressionNewWorkspacePromptKeepsFocusOnMarkDirty(t *testing.T) {
	a := previewApp(t)
	a.creating = true
	a.newProject = a.projects[0].Name
	a.newAgent = 1
	tt := newPreviewTester(a, true)
	tt.Frame()

	m := locales.In("zh-Hans")
	if err := tt.Click(m.NewWorkspacePromptPlaceholder()); err != nil {
		t.Fatalf("click prompt field: %v", err)
	}
	tt.Frame()
	tt.Type("hello")
	tt.Frame()
	a.markDirty()
	tt.Frame()
	tt.Type(" world")
	tt.Frame()

	if a.newPrompt != "hello world" {
		t.Fatalf("newPrompt = %q, want %q (newName = %q)", a.newPrompt, "hello world", a.newName)
	}
	if a.newName != "" {
		t.Fatalf("newName unexpectedly stole input: %q", a.newName)
	}
}

// 守卫新建/编辑讨论与添加成员弹窗在 markDirty 刷新时保住次要输入框焦点。
func TestRegressionDiscussionDialogsKeepFocusOnMarkDirty(t *testing.T) {
	m := locales.In("zh-Hans")

	t.Run("newDiscussion", func(t *testing.T) {
		a := previewApp(t)
		a.openNewDiscussion()
		tt := newPreviewTester(a, true)
		tt.Frame()
		if err := tt.Click(m.DiscDescPlaceholder()); err != nil {
			t.Fatalf("click newDesc: %v", err)
		}
		tt.Frame()
		tt.Type("alpha")
		tt.Frame()
		a.markDirty()
		tt.Frame()
		tt.Type("beta")
		tt.Frame()
		if a.disc.newDesc != "alphabeta" || a.disc.newTitle != "" {
			t.Fatalf("newDiscussion focus stolen: desc=%q title=%q", a.disc.newDesc, a.disc.newTitle)
		}
	})

	t.Run("editDiscussion", func(t *testing.T) {
		a := previewApp(t)
		previewDiscussion(a)
		a.disc.edit = discEditForm{open: true, title: "OldTitle", desc: ""}
		tt := newPreviewTester(a, true)
		tt.Frame()
		if err := tt.Click(m.DiscDescPlaceholder()); err != nil {
			t.Fatalf("click edit desc: %v", err)
		}
		tt.Frame()
		tt.Type("alpha")
		tt.Frame()
		a.markDirty()
		tt.Frame()
		tt.Type("beta")
		tt.Frame()
		if a.disc.edit.desc != "alphabeta" || a.disc.edit.title != "OldTitle" {
			t.Fatalf("editDiscussion focus stolen: desc=%q title=%q", a.disc.edit.desc, a.disc.edit.title)
		}
	})

	t.Run("memberDialog", func(t *testing.T) {
		a := previewApp(t)
		previewDiscussion(a)
		a.openMemberForm(a.disc.d, "")
		origName := a.disc.form.name
		tt := newPreviewTester(a, true)
		tt.Frame()
		if err := tt.Click(m.DiscRolePlaceholder()); err != nil {
			t.Fatalf("click member role: %v", err)
		}
		tt.Frame()
		tt.Type("alpha")
		tt.Frame()
		a.markDirty()
		tt.Frame()
		tt.Type("beta")
		tt.Frame()
		if a.disc.form.role != "alphabeta" || a.disc.form.name != origName {
			t.Fatalf("memberDialog focus stolen: role=%q name=%q (orig=%q)", a.disc.form.role, a.disc.form.name, origName)
		}
	})
}

// 守卫机器人多选弹窗在搜索输入与勾选后保住搜索框焦点及列表滚动位置。
func TestRegressionRoleMultiPickerSearchFocusAndScroll(t *testing.T) {
	a := previewApp(t)
	a.roles.loaded = true
	a.roles.list = nil
	for i := range 16 {
		a.roles.list = append(a.roles.list, store.Bot{
			ID:          fmt.Sprintf("r_%02d", i),
			Name:        fmt.Sprintf("BotRole %02d", i),
			Description: "test role",
			Agent:       "claude",
		})
	}
	a.roles.multiPicker = roleMultiPickerState{
		open:        true,
		focusSearch: true,
	}
	tt := newPreviewTester(a, true)
	tt.Frame()

	// 1. 连续输入两个字符，首字符触发 OnChange(markDirty) 后不应丢焦点
	tt.Type("b")
	tt.Frame()
	tt.Type("o")
	tt.Frame()
	if a.roles.multiPicker.search != "bo" {
		t.Fatalf("roleMultiPicker lost search focus after 1st char: search=%q want %q", a.roles.multiPicker.search, "bo")
	}

	// 2. 清空搜索、向下滚动列表后点击一项，列表滚动位置不应跳回顶部
	a.roles.multiPicker.search = ""
	a.markDirty()
	tt.Frame()
	first, ok := tt.Find("BotRole 00")
	if !ok {
		t.Fatal("BotRole 00 not found")
	}
	tt.Scroll(ui.Point{X: first.X + 40, Y: first.Y + 40}, 0, 260)
	tt.Frame()
	before, ok := tt.Find("BotRole 10")
	if !ok {
		t.Fatal("BotRole 10 not visible after scroll")
	}
	if err := tt.Click("BotRole 10"); err != nil {
		t.Fatalf("click BotRole 10: %v", err)
	}
	tt.Frame()
	after, ok := tt.Find("BotRole 10")
	if !ok {
		t.Fatal("BotRole 10 missing after click")
	}
	if after.Y-before.Y > 40 || before.Y-after.Y > 40 {
		t.Fatalf("rmp-list scroll jumped after selecting role: before=%+v after=%+v", before, after)
	}
}

// 守卫通用提示弹窗在后台 markDirty 刷新时保住输入焦点。
func TestRegressionPromptDialogKeepsFocusOnBackgroundMarkDirty(t *testing.T) {
	a := previewApp(t)
	a.promptDlg = &promptState{
		promptReq: promptReq{
			title:       "新建标签",
			placeholder: "输入说明",
			verb:        "确定",
			multiline:   true,
			check:       "同时推送",
			do:          func(string, bool) {},
		},
	}
	tt := newPreviewTester(a, true)
	tt.Frame()
	tt.Type("line1")
	tt.Frame()
	a.markDirty()
	tt.Frame()
	tt.Type("line2")
	tt.Frame()
	if a.promptDlg.value != "line1line2" {
		t.Fatalf("promptDialog lost text across background markDirty: value=%q", a.promptDlg.value)
	}
}

// 守卫技能变更预览与诊断日志弹窗在 markDirty 刷新后保住滚动位置。
func TestRegressionSkillChangeAndTracesPreserveScrollOnMarkDirty(t *testing.T) {
	t.Run("skillChangeDialog", func(t *testing.T) {
		a := previewApp(t)
		var lines string
		for i := range 40 {
			lines += fmt.Sprintf("line-%02d: old value\n", i)
		}
		a.skillChange.open = true
		a.skillChange.ch = skills.Change{
			Agent:  skills.Claude,
			Skill:  "demo",
			Enable: true,
			File:   "/tmp/demo.json",
			Before: "",
			After:  lines,
		}
		tt := newPreviewTester(a, true)
		tt.Frame()
		first, ok := tt.Find("+ line-00: old value")
		if !ok {
			t.Fatal("diff first line not found")
		}
		tt.Scroll(ui.Point{X: first.X + 40, Y: first.Y + 40}, 0, 220)
		tt.Frame()
		before, ok := tt.Find("+ line-12: old value")
		if !ok {
			t.Fatal("line-12 not visible after scroll")
		}
		a.markDirty()
		tt.Frame()
		after, ok := tt.Find("+ line-12: old value")
		if !ok {
			t.Fatal("line-12 missing after markDirty")
		}
		if after.Y-before.Y > 20 || before.Y-after.Y > 20 {
			t.Fatalf("skillChangeDialog scroll jumped to top on markDirty: before=%+v after=%+v", before, after)
		}
	})

	t.Run("tracesDialog", func(t *testing.T) {
		a := previewApp(t)
		a.traces.open = true
		a.traces.title = "诊断日志"
		a.traces.body = "检查结果"
		for i := range 20 {
			a.traces.rows = append(a.traces.rows, traceRow{
				traceItem: traceItem{
					Agent: "claude",
					Path:  fmt.Sprintf("/tmp/trace-%02d.log", i),
				},
			})
		}
		tt := newPreviewTester(a, true)
		tt.Frame()
		first, ok := tt.Find("/tmp/trace-00.log")
		if !ok {
			t.Fatal("trace-00 not found")
		}
		tt.Scroll(ui.Point{X: first.X + 40, Y: first.Y + 40}, 0, 260)
		tt.Frame()
		before, ok := tt.Find("/tmp/trace-10.log")
		if !ok {
			t.Fatal("trace-10 not visible after scroll")
		}
		a.markDirty()
		tt.Frame()
		after, ok := tt.Find("/tmp/trace-10.log")
		if !ok {
			t.Fatal("trace-10 missing after markDirty")
		}
		if after.Y-before.Y > 20 || before.Y-after.Y > 20 {
			t.Fatalf("tracesDialog scroll jumped to top on markDirty: before=%+v after=%+v", before, after)
		}
	})
}

// 守卫远程主机弹窗在 markDirty 刷新时保住当前输入框焦点与添加模式滚动位置。
func TestRegressionHostDialogFocusAndAddScrollPreservedOnMarkDirty(t *testing.T) {
	m := locales.In("zh-Hans")

	t.Run("focusStolen", func(t *testing.T) {
		a := previewApp(t)
		a.hostDlg.open = true
		tt := newPreviewTester(a, true)
		tt.Frame()

		if err := tt.Click(m.HostFieldName()); err != nil {
			t.Fatalf("click host name field: %v", err)
		}
		tt.Frame()
		tt.Type("prod")
		tt.Frame()
		a.markDirty()
		tt.Frame()
		tt.Type("-box")
		tt.Frame()

		if a.hostDlg.name != "prod-box" {
			t.Fatalf("hostDlg.name = %q, want %q (target=%q)", a.hostDlg.name, "prod-box", a.hostDlg.target)
		}
		if a.hostDlg.target != "" {
			t.Fatalf("hostDlg.target unexpectedly stole input: %q", a.hostDlg.target)
		}
	})

	t.Run("addModeScrollReset", func(t *testing.T) {
		a := previewApp(t)
		a.hostDlg.open = true
		a.hostDlg.advanced = true
		tt := newPreviewTesterSize(a, true, 1200, 480)
		tt.Frame()

		initAdv, ok := tt.Find(m.HostAdvanced())
		if !ok {
			t.Fatal("advanced toggle not found")
		}
		top, ok := tt.Find(m.HostFieldTarget())
		if !ok {
			t.Fatal("target field not found")
		}
		tt.Scroll(ui.Point{X: top.X + 40, Y: top.Y + 40}, 0, 260)
		tt.Frame()
		before, ok := tt.Find(m.HostAdvanced())
		if !ok {
			t.Fatal("advanced toggle not found after scroll")
		}
		if initAdv.Y-before.Y < 40 {
			t.Fatalf("did not scroll enough to test reset: init=%+v before=%+v", initAdv, before)
		}
		a.markDirty()
		tt.Frame()
		after, ok := tt.Find(m.HostAdvanced())
		if !ok {
			t.Fatal("advanced toggle missing after markDirty")
		}
		if after.Y-before.Y > 20 || before.Y-after.Y > 20 {
			t.Fatalf("hostDialog add-mode scroll jumped on markDirty: before=%+v after=%+v", before, after)
		}
	})
}

// 守卫 historyResumeDialog / defDialog / pushDialog 在 markDirty 刷新后保住列表滚动位置。
func TestRegressionLegacyDialogScrollPreservedOnMarkDirty(t *testing.T) {
	t.Run("historyResumeDialog", func(t *testing.T) {
		a := previewApp(t)
		for i := range 20 {
			a.workspaces = append(a.workspaces, workspace{
				ID:        fmt.Sprintf("w-extra-%02d", i),
				ProjectID: "p1",
				Name:      fmt.Sprintf("ws-item-%02d", i),
				Path:      fmt.Sprintf("/tmp/ws-%02d", i),
			})
		}
		r := a.request()
		r.snapshot.Controlled = true
		a.history.resumePicker = &historyResumePicker{
			request: r,
		}
		tt := newPreviewTester(a, true)
		tt.Frame()

		init8, ok := tt.Find("/tmp/ws-08")
		if !ok {
			t.Fatal("ws-08 not found initially")
		}
		tt.Scroll(ui.Point{X: 600, Y: 380}, 0, 260)
		tt.Frame()
		before, ok := tt.Find("/tmp/ws-08")
		if !ok {
			t.Fatal("ws-08 not found after scroll")
		}
		if init8.Y-before.Y < 40 {
			t.Fatalf("historyResumeDialog did not scroll enough: init=%+v before=%+v", init8, before)
		}
		a.markDirty()
		tt.Frame()
		after, ok := tt.Find("/tmp/ws-08")
		if !ok {
			t.Fatal("ws-08 missing after markDirty")
		}
		if after.Y-before.Y > 20 || before.Y-after.Y > 20 {
			t.Fatalf("historyResumeDialog scroll jumped on markDirty: before=%+v after=%+v", before, after)
		}
	})

	t.Run("defDialog", func(t *testing.T) {
		a := previewApp(t)
		a.defPick.open = true
		a.defPick.ws = "w1"
		a.defPick.word = "Render"
		for i := range 20 {
			a.defPick.defs = append(a.defPick.defs, files.Definition{
				Path: fmt.Sprintf("pkg/file_%02d.go", i),
				Line: i + 10,
				Text: fmt.Sprintf("func Render%02d() {}", i),
			})
		}
		tt := newPreviewTester(a, true)
		tt.Frame()

		first, ok := tt.Find("pkg/file_00.go:10")
		if !ok {
			t.Fatalf("file_00 not found: %v", tt.Texts())
		}
		tt.Scroll(ui.Point{X: first.X + 40, Y: first.Y + 40}, 0, 260)
		tt.Frame()
		before, ok := tt.Find("pkg/file_08.go:18")
		if !ok {
			t.Fatal("file_08 not found after scroll")
		}
		a.markDirty()
		tt.Frame()
		after, ok := tt.Find("pkg/file_08.go:18")
		if !ok {
			t.Fatal("file_08 missing after markDirty")
		}
		if after.Y-before.Y > 20 || before.Y-after.Y > 20 {
			t.Fatalf("defDialog scroll jumped on markDirty: before=%+v after=%+v", before, after)
		}
	})

	t.Run("pushDialog", func(t *testing.T) {
		a := previewApp(t)
		commits := make([]gitx.CommitInfo, 20)
		for i := range commits {
			commits[i] = gitx.CommitInfo{
				Hash:    fmt.Sprintf("deadbeef%032d", i),
				Subject: fmt.Sprintf("commit-subject-%02d", i),
				Author:  "dev",
			}
		}
		a.push = &pushState{
			ws:     "w1",
			root:   "/tmp/repo",
			loaded: true,
			plan: gitx.PushPlan{
				Branch:       "main",
				Remote:       "origin",
				RemoteBranch: "main",
				Commits:      commits,
			},
		}
		tt := newPreviewTester(a, true)
		tt.Frame()

		first, ok := tt.Find("commit-subject-00")
		if !ok {
			t.Fatal("commit-subject-00 not found")
		}
		tt.Scroll(ui.Point{X: first.X + 40, Y: first.Y + 40}, 0, 260)
		tt.Frame()
		before, ok := tt.Find("commit-subject-08")
		if !ok {
			t.Fatal("commit-subject-08 not found after scroll")
		}
		a.markDirty()
		tt.Frame()
		after, ok := tt.Find("commit-subject-08")
		if !ok {
			t.Fatal("commit-subject-08 missing after markDirty")
		}
		if after.Y-before.Y > 20 || before.Y-after.Y > 20 {
			t.Fatalf("pushDialog commit list scroll jumped on markDirty: before=%+v after=%+v", before, after)
		}
	})
}
