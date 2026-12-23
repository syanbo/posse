package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"posse/internal/instructions"
	"posse/internal/memory"
	"posse/internal/skills"
)

func TestContextPanelInstructionsAndMemory(t *testing.T) {
	home := t.TempDir()
	wsDir := filepath.Join(t.TempDir(), "posse")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	if err := os.MkdirAll(filepath.Join(wsDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), []byte("# Workspace Rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	globalAgents := filepath.Join(home, ".agents", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(globalAgents), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globalAgents, []byte("# Global Rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(globalAgents, filepath.Join(home, ".claude", "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}

	claudeMem := filepath.Join(home, ".claude", "projects", memory.EncodeClaudePath(wsDir), "memory")
	if err := os.MkdirAll(claudeMem, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeMem, "MEMORY.md"), []byte("- [UI Taste](feedback-ui.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeMem, "feedback-ui.md"), []byte("---\nname: UI Taste\ndescription: Keep layout clean\ntype: feedback\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Grok 全局只读索引文件，用于验证点击只读文件型记忆走预览而非打开可写编辑器
	grokGlobal := filepath.Join(home, ".grok", "memory-v2", "global")
	if err := os.MkdirAll(grokGlobal, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(grokGlobal, "MEMORY.md"), []byte("# Generated Grok Index\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	oldHome := homeDir
	homeDir = home
	t.Cleanup(func() {
		skillsWork.Wait()
		homeDir = oldHome
	})

	a := &app{
		projects:   []project{{ID: "p1", Name: "posse", Path: wsDir}},
		workspaces: []workspace{{ID: "w1", ProjectID: "p1", Name: "main", Path: wsDir}},
		selected:   "w1",
		activeTerm: map[string]string{},
		files:      map[string]*filesView{},
	}
	a.state.FilesPanels = map[string]bool{"p1": true}
	a.state.FilesPanelTab = tabSkills
	a.state.SkillsPanelSub = contextSubInstructions
	a.indexWorkspaces()

	tt := newTester(a.build, 1200, 760)
	until(t, tt, "instructions scanned", func() bool { return !a.instTab.poll.at.IsZero() && !a.memTab.poll.at.IsZero() })
	tt.Frame()

	// 验证周期轮询已挂接有效定时器（dueCallback 而非 DynamicOn 内失效的 due）
	if a.instTab.poll.cancel == nil || a.memTab.poll.cancel == nil {
		t.Fatalf("expected periodic poll timers to be scheduled: inst=%v mem=%v", a.instTab.poll.cancel != nil, a.memTab.poll.cancel != nil)
	}

	// 指令子页签应同时渲染工作区与全局分组及 AGENTS.md
	if !tt.HasText("工作区") || !tt.HasText("全局") || !tt.HasText("AGENTS.md") {
		t.Fatalf("instructions tab missing expected texts: %v", tt.Texts())
	}

	// 切到记忆子页签并验证 Claude 记忆展示、真实键入与 ⌘Z 撤销保留（不重建 Signal）
	a.state.SkillsPanelSub = contextSubMemory
	a.markFilesDirty()
	tt.Frame()
	if !tt.HasText("MEMORY.md") || !tt.HasText("UI Taste") || !tt.HasText("Keep layout clean") {
		t.Fatalf("memory tab missing expected texts: %v", tt.Texts())
	}

	if err := tt.Click("筛选记忆"); err != nil {
		t.Fatalf("focus memory filter: %v", err)
	}
	tt.Type("Taste")
	tt.Frame()
	if a.memTab.query != "Taste" || !tt.HasText("UI Taste") {
		t.Fatalf("memory filter query=%q texts=%v", a.memTab.query, tt.Texts())
	}
	tt.Key(ui.Cmd, ui.KeyZ)
	tt.Frame()
	if a.memTab.query == "Taste" {
		t.Fatalf("expected Cmd+Z undo to work in memory filter, still %q", a.memTab.query)
	}
	a.memTab.query = ""
	ptrSignal(&a.memTab.query, nil).Set("")
	a.markFilesDirty()
	tt.Frame()

	// 点击 Grok 只读 MEMORY.md 应打开只读预览弹窗而非可写文件标签
	var grokIndex memory.Entry
	for _, e := range a.memTab.cat.Entries {
		if e.Agent == skills.Grok && e.IsIndex && e.ReadOnly {
			grokIndex = e
			break
		}
	}
	if grokIndex.Path == "" {
		t.Fatalf("missing grok readonly index in %+v", a.memTab.cat.Entries)
	}
	a.openMemoryPreview(grokIndex)
	until(t, tt, "readonly memory preview loaded", func() bool {
		return strings.Contains(a.memPreview.content, "Generated Grok Index")
	})
	if a.files["w1"] != nil && len(a.files["w1"].docs) > 0 {
		t.Fatalf("readonly memory should not open writable editor doc: %+v", a.files["w1"].docs)
	}
}

func TestInstructionAndMemoryNewDialogsAndFocusStability(t *testing.T) {
	home := t.TempDir()
	wsDir := filepath.Join(t.TempDir(), "repo")
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeMem := filepath.Join(home, ".claude", "projects", memory.EncodeClaudePath(wsDir), "memory")
	grokTopics := filepath.Join(home, ".grok", "memory-v2", "global", "topics")

	oldHome := homeDir
	homeDir = home
	t.Cleanup(func() {
		skillsWork.Wait()
		homeDir = oldHome
	})

	a := &app{
		projects:   []project{{ID: "p1", Name: "repo", Path: wsDir}},
		workspaces: []workspace{{ID: "w1", ProjectID: "p1", Name: "main", Path: wsDir}},
		selected:   "w1",
		activeTerm: map[string]string{},
		files:      map[string]*filesView{},
	}
	a.indexWorkspaces()

	// 1. 新建指令弹窗（规则文件模板）
	a.instNew = instructionNewView{open: true, ws: "w1", kind: instructions.KindClaudeRule, name: "style-guide"}
	instDlg := newTester(a.instructionNewDialog, 800, 600)
	instDlg.Frame()
	if !instDlg.HasText("新建指令") || !instDlg.HasText(".claude/rules/") {
		t.Fatalf("instructionNewDialog missing expected texts: %v", instDlg.Texts())
	}
	if err := instDlg.Click("新建"); err != nil {
		t.Fatalf("click create instruction: %v", err)
	}
	instDlg.Frame()
	createdRule := filepath.Join(wsDir, ".claude", "rules", "style-guide.md")
	if _, err := os.Stat(createdRule); err != nil {
		t.Fatalf("expected created instruction file %s: %v (err=%q)", createdRule, err, a.err)
	}

	// 2. 新建记忆弹窗：实测聚焦摘要框后连续输入多个字符，焦点不得跳回文件名框（回归 P0-1）
	a.memTab = memoryPanelView{
		key: wsDir,
		cat: memory.Catalog{
			Targets: []memory.Target{
				{Agent: skills.Claude, Scope: memory.ScopeProject, Dir: claudeMem},
				{Agent: skills.Grok, Scope: memory.ScopeGlobal, Dir: grokTopics},
			},
		},
		poll: panelPoll{at: time.Now()},
	}
	a.memNew = memoryNewView{open: true, ws: "w1", target: 0, memType: 0}
	memDlg := newTester(a.memoryNewDialog, 800, 600)
	memDlg.Frame()
	memDlg.Type("build-check")
	memDlg.Frame()
	if err := memDlg.Click("一句话摘要（可选）"); err != nil {
		t.Fatalf("focus description input: %v", err)
	}
	memDlg.Type("Always run go vet")
	memDlg.Frame()
	if a.memNew.name != "build-check" || a.memNew.desc != "Always run go vet" {
		t.Fatalf("focus jumped while typing desc: name=%q desc=%q", a.memNew.name, a.memNew.desc)
	}
	if err := memDlg.Click("新建"); err != nil {
		t.Fatalf("click create memory: %v", err)
	}
	memDlg.Frame()
	createdMem := filepath.Join(claudeMem, "feedback-build-check.md")
	if _, err := os.Stat(createdMem); err != nil {
		t.Fatalf("expected created claude memory %s: %v (err=%q)", createdMem, err, a.err)
	}
	idx, err := os.ReadFile(filepath.Join(claudeMem, "MEMORY.md"))
	if err != nil || !strings.Contains(string(idx), "(feedback-build-check.md)") {
		t.Fatalf("MEMORY.md not updated: %q err=%v", string(idx), err)
	}

	// 3. 移入废纸篓异步执行：移除文件、清理 MEMORY.md 索引并自动关闭对应已打开标签（回归 P1-5）
	oldTrash := trashFileItem
	trashFileItem = func(p string) error { return os.Remove(p) }
	t.Cleanup(func() { trashFileItem = oldTrash })

	v := a.files["w1"]
	if v == nil || len(v.docs) == 0 {
		t.Fatalf("expected opened doc for newly created memory")
	}
	e := memory.Entry{
		ID:    createdMem,
		Agent: skills.Claude,
		Scope: memory.ScopeProject,
		Title: "build-check",
		Path:  createdMem,
	}
	a.askTrashMemory(appL(), &a.workspaces[0], e)
	if !a.confirming || a.confirmDo == nil {
		t.Fatal("expected confirm dialog for trashing memory")
	}
	a.confirmDo()
	skillsWork.Wait()
	a.runPending()
	if _, err := os.Stat(createdMem); !os.IsNotExist(err) {
		t.Fatalf("memory file should have been removed: %v", err)
	}
	idx, _ = os.ReadFile(filepath.Join(claudeMem, "MEMORY.md"))
	if strings.Contains(string(idx), "feedback-build-check.md") {
		t.Fatalf("MEMORY.md link should have been removed: %q", string(idx))
	}
	for _, d := range v.docs {
		if d.path == createdMem {
			t.Fatalf("trashed memory tab should have been closed automatically")
		}
	}
}
