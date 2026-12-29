package app

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/locales"
)

func TestDiffBarCollapseAndEditSource(t *testing.T) {
	a := previewApp(t)
	root := gitWorkspace(t, a)
	// 写一个有大段未改动行的文件，确保默认折叠时存在分隔行。
	var orig, changed strings.Builder
	orig.WriteString("package main\n\nfunc first() {}\n")
	changed.WriteString("package main\n\nfunc first() { println(1) }\n")
	for i := range 24 {
		line := fmt.Sprintf("// unchanged line %02d\n", i)
		orig.WriteString(line)
		changed.WriteString(line)
	}
	orig.WriteString("func last() {}\n")
	changed.WriteString("func last() { println(2) }\n")
	longFile := filepath.Join(root, "long.go")
	if err := os.WriteFile(longFile, []byte(orig.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "long.go")
	gitRun(t, root, "commit", "-q", "-m", "add long.go")
	if err := os.WriteFile(longFile, []byte(changed.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	v := openChanges(t, a, tt)
	a.openDiff(&a.workspaces[0], diffSpec{rel: "long.go", oldRev: "HEAD"}, nil, true)
	until(t, tt, "long diff", func() bool { return v.cur != nil && v.cur.kind == docDiff && v.cur.diff.jumped })
	settle(tt)

	d := v.cur
	if d.diff.state.Expanded() || a.state.DiffExpandUnchanged {
		t.Fatalf("diff should start collapsed: expanded=%v pref=%v", d.diff.state.Expanded(), a.state.DiffExpandUnchanged)
	}
	if d.diff.state.Old == nil || d.diff.state.New == nil {
		t.Fatal("diff buffers should be populated")
	}

	// 验证工具栏按钮顺序：↑、↓、折叠未更改的片段、编辑源码，且不再有重复的“在编辑器中打开”。
	prevLabel := a.withKey("上一处改动", "prevChange")
	nextLabel := a.withKey("下一处改动", "nextChange")
	editLabel := a.withKey("编辑源码", "diffOpenFile")
	prevBtn, okPrev := tt.Find(prevLabel)
	nextBtn, okNext := tt.Find(nextLabel)
	collapseBtn, okCollapse := tt.Find("折叠未更改的片段")
	editBtn, okEdit := tt.Find(editLabel)
	if !okPrev || !okNext || !okCollapse || !okEdit {
		t.Fatalf("toolbar buttons missing: prev=%v next=%v collapse=%v edit=%v", okPrev, okNext, okCollapse, okEdit)
	}
	if !(prevBtn.X < nextBtn.X && nextBtn.X < collapseBtn.X && collapseBtn.X < editBtn.X) {
		t.Fatalf("unexpected button order X: prev=%v next=%v collapse=%v edit=%v", prevBtn.X, nextBtn.X, collapseBtn.X, editBtn.X)
	}
	if !tt.Checked("折叠未更改的片段") {
		t.Fatal("collapse button should be checked while unchanged fragments are collapsed")
	}
	if _, dup := tt.Find(a.withKey("在编辑器中打开", "diffOpenFile")); dup {
		t.Fatal("duplicate old open-in-editor button should be removed")
	}

	// 点折叠按钮：展开未更改片段并持久化偏好。
	if err := tt.Click("折叠未更改的片段"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if !d.diff.state.Expanded() || !a.state.DiffExpandUnchanged {
		t.Fatalf("after first click: expanded=%v pref=%v", d.diff.state.Expanded(), a.state.DiffExpandUnchanged)
	}
	if tt.Checked("折叠未更改的片段") {
		t.Fatal("collapse button should be unchecked when expanded")
	}

	// 验证偏好会跨窗口复制，且新打开的 diff 继承持久化状态。
	var copied uiState
	copyWindowPreferences(&copied, a.state)
	if !copied.DiffExpandUnchanged {
		t.Fatal("copyWindowPreferences should copy DiffExpandUnchanged")
	}
	a.openDiff(&a.workspaces[0], diffSpec{rel: "main.go", oldRev: "HEAD"}, nil, true)
	until(t, tt, "main diff", func() bool { return v.cur != nil && v.cur.kind == docDiff && v.cur.diff.rel == "main.go" })
	if !v.cur.diff.state.ExpandUnchanged {
		t.Fatal("newly opened diff should inherit DiffExpandUnchanged=true")
	}

	// 切回 long.go，再点折叠按钮：重新折叠并写回偏好。
	a.openDiff(&a.workspaces[0], diffSpec{rel: "long.go", oldRev: "HEAD"}, nil, true)
	until(t, tt, "back to long", func() bool { return v.cur != nil && v.cur.kind == docDiff && v.cur.diff.rel == "long.go" })
	settle(tt)
	if err := tt.Click("折叠未更改的片段"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if v.cur.diff.state.Expanded() || a.state.DiffExpandUnchanged {
		t.Fatalf("after second click: expanded=%v pref=%v", v.cur.diff.state.Expanded(), a.state.DiffExpandUnchanged)
	}

	// 在折叠模式下点行内分隔条展开后，工具栏按钮自动取消高亮；再点折叠按钮可一键折回。
	if err := tt.Click("全部展开"); err != nil {
		t.Fatalf("expand inline separator: %v", err)
	}
	settle(tt)
	if !v.cur.diff.state.Expanded() {
		t.Fatal("inline separator expand should mark diff expanded")
	}
	if tt.Checked("折叠未更改的片段") {
		t.Fatal("collapse button should uncheck after inline expand")
	}
	if err := tt.Click("折叠未更改的片段"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if v.cur.diff.state.Expanded() || a.state.DiffExpandUnchanged {
		t.Fatalf("collapse after inline expand failed: expanded=%v pref=%v", v.cur.diff.state.Expanded(), a.state.DiffExpandUnchanged)
	}

	// 跳到第二处改动后点编辑按钮：在编辑器中打开 long.go 并定位到该处行号。
	tt.Key(0, ui.KeyF7)
	tt.Frame()
	wantLine := v.cur.diff.state.Hunks()[v.cur.diff.hunk].NewStart
	if err := tt.Click(editLabel); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "open source", func() bool { return v.cur != nil && v.cur.kind == docText && v.cur.path == longFile })
	if got := v.cur.ed.CursorPos().Line; got != wantLine {
		t.Fatalf("edit source jumped to line %d, want %d", got, wantLine)
	}
}

func TestDiffToolbarCollapseAcrossViewsAndImageDiff(t *testing.T) {
	a := previewApp(t)
	root := branchWorkspace(t, a)
	w := &a.workspaces[0]

	// 准备图片 diff：图片 diff 不应显示折叠按钮。
	pngOf := func(width, height int) []byte {
		img := image.NewRGBA(image.Rect(0, 0, width, height))
		var b bytes.Buffer
		_ = png.Encode(&b, img)
		return b.Bytes()
	}
	if err := os.WriteFile(filepath.Join(root, "pic.png"), pngOf(16, 16), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "pic.png")
	gitRun(t, root, "commit", "-q", "-m", "add pic")
	if err := os.WriteFile(filepath.Join(root, "pic.png"), pngOf(32, 32), 0o644); err != nil {
		t.Fatal(err)
	}

	tt := newTester(a.build, 1200, 760)
	tt.Frame()
	v := openChanges(t, a, tt)

	// 1. 图片 diff 隐藏折叠按钮，保留编辑源码按钮。
	a.openDiff(w, diffSpec{rel: "pic.png", oldRev: "HEAD"}, nil, true)
	until(t, tt, "image diff", func() bool { return v.cur != nil && v.cur.kind == docImageDiff })
	settle(tt)
	if _, ok := tt.Find("折叠未更改的片段"); ok {
		t.Fatal("image diff should not show collapse unchanged button")
	}
	if _, ok := tt.Find(a.withKey("编辑源码", "diffOpenFile")); !ok {
		t.Fatal("image diff should keep edit source button")
	}

	// 2. 回滚弹窗 diff 工具栏包含折叠开关并同步偏好。
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc main() { println(99) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.refreshGit(v)
	until(t, tt, "changes refreshed", func() bool {
		if v.git.status == nil {
			return false
		}
		for _, e := range v.git.status.Entries {
			if e.Path == "main.go" {
				return true
			}
		}
		return false
	})
	a.openRollback(v)
	tt.Frame()
	if err := tt.Click("查看 main.go"); err != nil {
		t.Fatal(err)
	}
	until(t, tt, "rollback diff", func() bool { return a.rollback.detail != nil && a.rollback.detail.kind == docDiff })
	settle(tt)
	if err := tt.Click("折叠未更改的片段"); err != nil {
		t.Fatalf("rollback collapse toggle: %v", err)
	}
	settle(tt)
	if !a.rollback.detail.diff.state.Expanded() || !a.state.DiffExpandUnchanged {
		t.Fatalf("rollback toggle failed: expanded=%v pref=%v", a.rollback.detail.diff.state.Expanded(), a.state.DiffExpandUnchanged)
	}
	a.rollback.open = false
	a.rollback.detail = nil
	tt.Frame()

	// 3. 文件历史 diff 继承偏好并支持折叠开关。
	openLogWait(t, a, tt, w, "main.go")
	ld := v.logCur.log
	until(t, tt, "history diff", func() bool { return ld.hist != nil && ld.hist.diff != nil && ld.hist.diff.kind == docDiff })
	settle(tt)
	if !ld.hist.diff.diff.state.Expanded() {
		t.Fatal("file history diff should inherit DiffExpandUnchanged=true")
	}
	if err := tt.Click("折叠未更改的片段"); err != nil {
		t.Fatalf("file history collapse toggle: %v", err)
	}
	settle(tt)
	if ld.hist.diff.diff.state.Expanded() || a.state.DiffExpandUnchanged {
		t.Fatalf("file history toggle failed: expanded=%v pref=%v", ld.hist.diff.diff.state.Expanded(), a.state.DiffExpandUnchanged)
	}

	// 4. 推送对话框右侧 diff 工具栏包含折叠开关并同步偏好。
	a.openPush(locales.In("zh-Hans"), w)
	until(t, tt, "push commits", func() bool { return a.push != nil && a.push.loaded && len(a.push.plan.Commits) > 0 })
	ps := a.push
	// 选一个包含文本文件 main.go 的提交，避免刚好选中只改了 pic.png 的提交。
	commitIdx := 0
	for i, c := range ps.plan.Commits {
		if c.Subject != "add pic" {
			commitIdx = i
			break
		}
	}
	a.selectCommit(ps.root, &ps.commit, ps.plan.Commits[commitIdx])
	until(t, tt, "push files", func() bool { return ps.commit != nil && len(ps.commit.files) > 0 })
	a.pushShow(v, ps, 0, true)
	until(t, tt, "push detail", func() bool { return ps.detail != nil && ps.detail.kind == docDiff })
	settle(tt)
	if ps.detail.diff.state.Expanded() {
		t.Fatal("push diff should inherit DiffExpandUnchanged=false")
	}
	if err := tt.Click("折叠未更改的片段"); err != nil {
		t.Fatalf("push collapse toggle: %v", err)
	}
	settle(tt)
	if !ps.detail.diff.state.Expanded() || !a.state.DiffExpandUnchanged {
		t.Fatalf("push toggle failed: expanded=%v pref=%v", ps.detail.diff.state.Expanded(), a.state.DiffExpandUnchanged)
	}
}
