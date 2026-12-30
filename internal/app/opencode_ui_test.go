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
	// 中英文新建工作区弹窗含 5 家 agent（共 6 项分段控件）时均不超出面板内边距
	for _, lang := range []string{"zh-Hans", "en"} {
		a := previewApp(t)
		a.daemon.Agents = []string{"antigravity", "claude", "codex", "grok", "opencode"}
		a.creating = true
		a.newProject = a.projects[0].Name
		ttNew := newTester(a.newWorkspaceDialog, 1000, 720)
		ttNew.SetLocale(lang)
		dlg, ok := ttNew.AccessByRole(ui.RoleDialog, "")
		if !ok {
			t.Fatalf("%s: new workspace dialog not found", lang)
		}
		dlgRight := dlg.Bounds.X + dlg.Bounds.W
		if r, ok := ttNew.Find(locales.In(lang).NewWorkspaceCreate()); !ok {
			t.Fatalf("%s: create button not found", lang)
		} else if r.X+r.W > dlgRight-19 {
			ttNew.Close()
			t.Fatalf("%s: create button right %.1f overflows dialog inner right %.1f", lang, r.X+r.W, dlgRight-20)
		}
		ttNew.Close()
	}

	// OpenCode 未选模型且无默认模型时不展示兜底档位；选中带 variants 的模型后精确展示对应档位
	ocCatalog := agent.ModelList{
		Agent: "opencode",
		Models: []agent.ModelOption{
			{ID: "google-ai-plan/gemini-4-neon", Label: "Gemini 4 Neon (google-ai-plan)", Efforts: []string{"low", "medium", "high", "xhigh"}},
			{ID: "opencode/big-pickle", Label: "Big Pickle"},
		},
	}
	if _, _, efforts, canFast := effectiveLaunchCap("opencode", ocCatalog, agentLaunchPref{}); len(efforts) != 0 || canFast {
		t.Fatalf("empty model should have no efforts/fast, got efforts=%v canFast=%v", efforts, canFast)
	}
	if _, _, efforts, canFast := effectiveLaunchCap("opencode", ocCatalog, agentLaunchPref{Model: "google-ai-plan/gemini-4-neon"}); len(efforts) != 4 || canFast {
		t.Fatalf("gemini-4-neon efforts=%v canFast=%v", efforts, canFast)
	}

	// OpenCode 数据库会话在历史详情页顶栏显示「删除」而非「移到废纸篓」，点击后弹永久删除确认框
	a2, _ := requestTestApp(t, "local")
	takeRequestTestControl(t, a2)
	m := locales.In("zh-Hans")
	vpath := history.OpenCodeSessionPath(filepath.Join(t.TempDir(), "opencode.db"), "ses_qa12345678")
	detail := &historyDetail{
		Session: history.Session{
			Agent: "opencode",
			ID:    "ses_qa12345678",
			Title: "1219｜调试｜OpenCode多轮实测",
			Path:  vpath,
		},
	}
	var placed, infoOpen bool
	scroll := ui.NewScrollState()
	ttHist := newTester(func() { a2.renderSessionDetail(detail, scroll, &placed, -1, "", 0, &infoOpen, nil, nil) }, 900, 600)
	if err := ttHist.Click(m.HistoryMoreActions()); err != nil {
		t.Fatalf("open history overflow menu for OpenCode session: %v", err)
	}
	ttHist.Frame()
	if !ttHist.HasText(m.CommonDelete()) {
		t.Fatalf("history overflow menu missing %q for OpenCode session, texts=%v", m.CommonDelete(), ttHist.Texts())
	}
	if ttHist.HasText(m.CommonMoveToTrash()) {
		t.Fatalf("history overflow menu showed %q for OpenCode session", m.CommonMoveToTrash())
	}
	a2.askTrashSession(m, detail)
	if !a2.confirming {
		t.Fatal("expected confirm dialog open")
	}
	if !strings.Contains(a2.confirmTitle, "OpenCode") || !strings.Contains(a2.confirmBody, "OpenCode") {
		t.Fatalf("unexpected confirm copy title=%q body=%q", a2.confirmTitle, a2.confirmBody)
	}
	if a2.confirmVerb != m.CommonDelete() {
		t.Fatalf("confirmVerb=%q, want %q", a2.confirmVerb, m.CommonDelete())
	}

	// 速查表包含 OpenCode 区块与条目
	sheet, ok := cheatsheet.For("opencode", "zh-Hans")
	if !ok || len(sheet.Sections) == 0 {
		t.Fatalf("cheatsheet missing opencode section: ok=%v sections=%d", ok, len(sheet.Sections))
	}
}
