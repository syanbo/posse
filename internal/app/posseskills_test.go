package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/rpc"
	"posse/internal/skills"
	"posse/locales"
)

func TestPosseSkillsBar(t *testing.T) {
	// 点「查看」会打开技能页、在后台扫技能：扫空的主目录，不去问真的 codex、grok，也不统计本机的会话
	setHome(t, t.TempDir())
	oldCodex, oldGrok := findCodex, findGrok
	findCodex = func(string) string { return "" }
	findGrok = func(string) string { return "" }
	t.Cleanup(func() { skillsWork.Wait(); findCodex, findGrok = oldCodex, oldGrok })
	a := previewApp(t)
	a.skills.page, a.state.SidebarHidden = 1, true
	tt := newPreviewTester(a, false)
	// 没读过安装情况（测试不开窗口）时不出提示
	if tt.HasText("安装 Posse 技能") {
		t.Fatal("notice before reading the install state")
	}
	a.posseSkills = posseSkillsView{read: true, st: skills.PosseState{Missing: skills.PosseNames()}}
	a.markDirty()
	tt.Frame()
	if !tt.HasText("安装 Posse 技能") || !tt.HasText("安装") {
		t.Fatal("no install notice for missing skills")
	}
	// 「查看」打开技能页
	if err := tt.Click("查看"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.selected != skillsBoardID || a.skills.page != 0 || a.state.SidebarHidden {
		t.Fatalf("selected %q, page %d, sidebar hidden %v", a.selected, a.skills.page, a.state.SidebarHidden)
	}
	settle(tt)
	// 扫描读回来的安装情况（空目录：都没装）交给界面之后再往下改状态，免得后到的结果盖掉
	for range 2 {
		skillsWork.Wait()
		a.runPending()
	}
	// 关掉后这一版不再提示
	if err := tt.Click("关闭提示"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.state.PosseSkillsPrompted != skills.PosseVersion() || tt.HasText("安装 Posse 技能") {
		t.Fatalf("dismissed: %q", a.state.PosseSkillsPrompted)
	}
	// 内容换了一版：装过的提示更新
	a.state.PosseSkillsPrompted = "older"
	a.posseSkills.st = skills.PosseState{Outdated: []string{skills.TasksSkill}, NPX: true, Claude: true}
	a.markDirty()
	tt.Frame()
	if !tt.HasText("更新 Posse 技能") {
		t.Fatal("no update notice for outdated skills")
	}
	// 都是这一版、或同名的被用户占着：不提示
	a.posseSkills.st = skills.PosseState{Taken: skills.PosseNames()}
	a.markDirty()
	tt.Frame()
	if tt.HasText("更新 Posse 技能") || tt.HasText("安装 Posse 技能") {
		t.Fatal("notice with nothing to install")
	}
}

func TestSkillsWorkspaceSkipsMissing(t *testing.T) {
	goneDir := filepath.Join(t.TempDir(), "gone")
	liveDir := t.TempDir()
	a := &app{
		c:      &client.Client{},
		lastWS: "w_missing",
		workspaces: []workspace{
			{ID: "w_missing", Path: liveDir, Missing: true},
			{ID: "w_gone_disk", Path: goneDir},
			{ID: "w_ok", Path: liveDir},
		},
	}
	// 上次工作区已标 Missing，且列表里紧接着的目录已在磁盘上消失：应跳到真正存在的 w_ok。
	if w := a.skillsWorkspace(); w == nil || w.ID != "w_ok" {
		t.Fatalf("skillsWorkspace() = %+v, want w_ok", w)
	}
	// 上次工作区未标 Missing 但磁盘目录已被删：本机现查磁盘应同样跳过。
	a.lastWS = "w_gone_disk"
	if w := a.skillsWorkspace(); w == nil || w.ID != "w_ok" {
		t.Fatalf("skillsWorkspace() = %+v, want w_ok", w)
	}
	// 所有工作区都不可用时返回 nil，让 Posse 技能更新自动退回直接复制。
	a.workspaces[2].Missing = true
	if w := a.skillsWorkspace(); w != nil {
		t.Fatalf("skillsWorkspace() = %+v, want nil", w)
	}
}

func TestSkillRunPosseOpenErrorCopyInstead(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	oldCodex, oldGrok := findCodex, findGrok
	findCodex = func(string) string { return "" }
	findGrok = func(string) string { return "" }
	t.Cleanup(func() { skillsWork.Wait(); findCodex, findGrok = oldCodex, oldGrok })

	a := previewApp(t)
	a.skillRun = skillRunView{
		open:        true,
		title:       "更新 Posse 技能",
		line:        "echo test",
		ws:          "w1",
		err:         "打不开终端：目录 /tmp/gone 已经不在了",
		posse:       true,
		posseNames:  []string{skills.TasksSkill},
		posseClaude: false,
	}
	tt := newTester(a.skillRunDialog, 800, 600)
	copyLabel := locales.In("zh-Hans").SkillsRunCopyInstead()
	if !tt.HasText(copyLabel) {
		t.Fatal("open-error posse dialog missing copy-instead fallback button")
	}
	if err := tt.Click(copyLabel); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.skillRun.open {
		t.Fatal("dialog stayed open after copy-instead")
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", skills.TasksSkill, "SKILL.md")); err != nil {
		t.Fatalf("skill not copied on fallback: %v", err)
	}
}

func TestSkillRunOutcomeUnknownBlocksCopyAndRetry(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	oldCodex, oldGrok := findCodex, findGrok
	findCodex = func(string) string { return "" }
	findGrok = func(string) string { return "" }
	t.Cleanup(func() { skillsWork.Wait(); findCodex, findGrok = oldCodex, oldGrok })

	a, f := requestTestApp(t, "local")
	takeRequestTestControl(t, a)
	var calls atomic.Int32
	f.mu.Lock()
	f.desktopCall = func(context.Context, rpc.DesktopCall) (any, error) {
		calls.Add(1)
		return nil, rpc.Errorf(rpc.CodeOutcomeUnknown, "desktop operation response was lost; inspect its status before trying again")
	}
	f.mu.Unlock()

	m := locales.In("zh-Hans")
	a.workspaces = []workspace{{ID: "w1", Path: t.TempDir()}}
	a.askSkillCommand(m, "更新 Posse 技能", "", "true", &a.workspaces[0], false)
	a.skillRun.anyWS = true
	a.skillRun.posse, a.skillRun.posseNames = true, []string{skills.TasksSkill}
	a.startSkillRun(m)
	awaitHostUpdate(t, a)

	if !a.skillRun.errUnknown || a.skillRun.err == "" {
		t.Fatalf("skillRun = %+v, want errUnknown with error text", a.skillRun)
	}
	if a.err != "" {
		t.Fatalf("global error bar polluted: %q", a.err)
	}
	tt := newTester(a.skillRunDialog, 800, 600)
	if tt.HasText(m.SkillsRunCopyInstead()) {
		t.Fatal("copy-instead shown on outcome_unknown")
	}
	// outcome_unknown 时不能通过 startSkillRun 或点击「运行」重复发起请求。
	a.startSkillRun(m)
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestSkillRunGlobalRetrySwitchesWorkspaceAndFallsBack(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	oldCodex, oldGrok := findCodex, findGrok
	findCodex = func(string) string { return "" }
	findGrok = func(string) string { return "" }
	t.Cleanup(func() { skillsWork.Wait(); findCodex, findGrok = oldCodex, oldGrok })

	a, f := requestTestApp(t, "local")
	takeRequestTestControl(t, a)
	dir1 := filepath.Join(t.TempDir(), "ws1")
	dir2 := t.TempDir()
	if err := os.Mkdir(dir1, 0o755); err != nil {
		t.Fatal(err)
	}
	a.workspaces = []workspace{
		{ID: "w1", Path: dir1},
		{ID: "w2", Path: dir2},
	}
	var gotWS []string
	f.mu.Lock()
	f.desktopCall = func(_ context.Context, p rpc.DesktopCall) (any, error) {
		var body struct {
			Workspace string `json:"workspace"`
		}
		_ = json.Unmarshal(p.Params, &body)
		gotWS = append(gotWS, body.Workspace)
		return nil, rpc.Errorf(rpc.CodeNotFound, "directory %s no longer exists", dir1)
	}
	f.mu.Unlock()

	m := locales.In("zh-Hans")
	a.askSkillCommand(m, "更新 Posse 技能", "", "true", &a.workspaces[0], false)
	a.skillRun.anyWS = true
	a.skillRun.posse, a.skillRun.posseNames = true, []string{skills.TasksSkill}
	a.startSkillRun(m)
	awaitHostUpdate(t, a)
	if len(gotWS) != 1 || gotWS[0] != "w1" {
		t.Fatalf("first create workspaces = %v, want [w1]", gotWS)
	}
	if a.err != "" {
		t.Fatalf("global error bar polluted: %q", a.err)
	}

	// 原工作区目录被删后重跑：全局技能应自动切到可用的 w2。
	if err := os.RemoveAll(dir1); err != nil {
		t.Fatal(err)
	}
	a.startSkillRun(m)
	awaitHostUpdate(t, a)
	if len(gotWS) != 2 || gotWS[1] != "w2" {
		t.Fatalf("retry create workspaces = %v, want [w1 w2]", gotWS)
	}

	// 所有工作区都失效后再点运行：Posse 技能应直接回退到本地复制，不再发 RPC。
	a.workspaces[1].Missing = true
	a.startSkillRun(m)
	if len(gotWS) != 2 {
		t.Fatalf("unexpected RPC when no workspace usable: %v", gotWS)
	}
	if a.skillRun.open {
		t.Fatal("dialog stayed open after direct copy fallback")
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", skills.TasksSkill, "SKILL.md")); err != nil {
		t.Fatalf("skill not copied when all workspaces missing: %v", err)
	}
}

func TestInstallPosseSkillsNoUsableWorkspaceCopiesDirectly(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	oldCodex, oldGrok := findCodex, findGrok
	findCodex = func(string) string { return "" }
	findGrok = func(string) string { return "" }
	t.Cleanup(func() { skillsWork.Wait(); findCodex, findGrok = oldCodex, oldGrok })

	a := &app{
		workspaces: []workspace{{ID: "w1", Path: filepath.Join(t.TempDir(), "gone"), Missing: true}},
		lastWS:     "w1",
	}
	a.installPosseSkills(locales.In("zh-Hans"))
	if a.skillRun.open {
		t.Fatal("opened skillRun dialog when no workspace is usable")
	}
	if a.err != "" {
		t.Fatalf("unexpected error: %q", a.err)
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", skills.TasksSkill, "SKILL.md")); err != nil {
		t.Fatalf("skill not copied directly: %v", err)
	}
}

func TestSkillRunDialogNoHorizontalOverflow(t *testing.T) {
	a := previewApp(t)
	longCmd := "DISABLE_TELEMETRY=1 npx -y skills@1.7.4 add '/Users/test/Library/Application Support/Posse/skills' -g -a codex -a claude-code -s posse-tasks -s posse-rename -s posse-cli -y"
	a.skillRun = skillRunView{
		open:  true,
		title: "更新 Posse 技能",
		about: "将 posse-tasks、posse-rename、posse-cli 安装到 ~/.agents/skills。",
		line:  longCmd,
		ws:    "w1",
	}
	tt := newTester(a.skillRunDialog, 900, 700)
	dlg, ok := tt.AccessByRole(ui.RoleDialog, "")
	if !ok {
		t.Fatal("dialog node not found")
	}
	cmdRect, ok := tt.Find(longCmd)
	if !ok {
		t.Fatal("command box not found")
	}
	runRect, ok := tt.Find(locales.In("zh-Hans").SkillsRunButton())
	if !ok {
		t.Fatal("run button not found")
	}
	dlgRight := dlg.Bounds.X + dlg.Bounds.W
	if cmdRect.X+cmdRect.W > dlgRight-19 {
		t.Fatalf("command box right %.1f overflows dialog inner right %.1f (dialog right %.1f)", cmdRect.X+cmdRect.W, dlgRight-20, dlgRight)
	}
	if runRect.X+runRect.W > dlgRight-19 {
		t.Fatalf("run button right %.1f overflows dialog inner right %.1f (dialog right %.1f)", runRect.X+runRect.W, dlgRight-20, dlgRight)
	}
}
