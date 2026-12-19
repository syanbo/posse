package app

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/agent"
	"posse/internal/cheatsheet"
	"posse/internal/history"
	"posse/locales"
)

func TestOpenCodeDesktopUICoverage(t *testing.T) {
	// TC-23: 新建工作区弹窗含 5 家 agent（共 6 项分段控件）时在 MaxWidth(600) 内不向右溢出
	a := previewApp(t)
	a.daemon.Agents = []string{"antigravity", "claude", "codex", "grok", "opencode"}
	a.creating = true
	a.newProject = a.projects[0].Name
	ttNew := newTester(a.newWorkspaceDialog, 1000, 720)
	dlg, ok := ttNew.AccessByRole(ui.RoleDialog, "")
	if !ok {
		t.Fatal("TC-23: new workspace dialog not found")
	}
	dlgRight := dlg.Bounds.X + dlg.Bounds.W
	if r, ok := ttNew.Find(locales.In("zh-Hans").NewWorkspaceCreate()); !ok {
		t.Fatal("TC-23: create button not found")
	} else if r.X+r.W > dlgRight-19 {
		t.Fatalf("TC-23: create button right %.1f overflows dialog inner right %.1f", r.X+r.W, dlgRight-20)
	}

	// TC-22: OpenCode 未选模型且无默认模型时不展示兜底档位；选中带 variants 的模型后精确展示对应档位
	ocCatalog := agent.ModelList{
		Agent: "opencode",
		Models: []agent.ModelOption{
			{ID: "google-ai-plan/gemini-4-neon", Label: "Gemini 4 Neon (google-ai-plan)", Efforts: []string{"low", "medium", "high", "xhigh"}},
			{ID: "opencode/big-pickle", Label: "Big Pickle"},
		},
	}
	if _, _, efforts, canFast := effectiveLaunchCap("opencode", ocCatalog, agentLaunchPref{}); len(efforts) != 0 || canFast {
		t.Fatalf("TC-22: empty model should have no efforts/fast, got efforts=%v canFast=%v", efforts, canFast)
	}
	if _, _, efforts, canFast := effectiveLaunchCap("opencode", ocCatalog, agentLaunchPref{Model: "google-ai-plan/gemini-4-neon"}); len(efforts) != 4 || canFast {
		t.Fatalf("TC-22: gemini-4-neon efforts=%v canFast=%v", efforts, canFast)
	}

	// TC-24: OpenCode 数据库会话触发永久删除确认框，按钮为「删除」而非「移到废纸篓」
	a2, _ := requestTestApp(t, "local")
	takeRequestTestControl(t, a2)
	m := locales.In("zh-Hans")
	vpath := history.OpenCodeSessionPath(filepath.Join(t.TempDir(), "opencode.db"), "ses_qa12345678")
	a2.askTrashSession(m, &historyDetail{
		Session: history.Session{
			Agent: "opencode",
			ID:    "ses_qa12345678",
			Title: "1219｜调试｜OpenCode多轮实测",
			Path:  vpath,
		},
	})
	if !a2.confirming {
		t.Fatal("TC-24: expected confirm dialog open")
	}
	if !strings.Contains(a2.confirmTitle, "OpenCode") || !strings.Contains(a2.confirmBody, "OpenCode") {
		t.Fatalf("TC-24: unexpected confirm copy title=%q body=%q", a2.confirmTitle, a2.confirmBody)
	}
	if a2.confirmVerb != m.CommonDelete() {
		t.Fatalf("TC-24: confirmVerb=%q, want %q", a2.confirmVerb, m.CommonDelete())
	}

	// TC-25: 速查表包含 OpenCode 区块与条目
	sheet, ok := cheatsheet.For("opencode", "zh-Hans")
	if !ok || len(sheet.Sections) == 0 {
		t.Fatalf("TC-25: cheatsheet missing opencode section: ok=%v sections=%d", ok, len(sheet.Sections))
	}
}
