package app

import (
	"testing"

	"posse/internal/skills"
)

func TestPosseSkillsBar(t *testing.T) {
	// 点「查看」会打开技能页、在后台扫技能：扫空的主目录，不去问真的 codex、grok，也不统计本机的会话
	setHome(t, t.TempDir())
	findCodex = func(string) string { return "" }
	findGrok = func(string) string { return "" }
	t.Cleanup(func() { skillsWork.Wait(); findCodex, findGrok = skills.FindCodex, skills.FindGrok })
	a := previewApp(t)
	a.skills.page, a.state.SidebarHidden = 1, true
	tt := newPreviewTester(a, false)
	// 没读过安装情况（测试不开窗口）时不出提示
	if tt.HasText("安装 Posse 技能") {
		t.Fatal("notice before reading the install state")
	}
	a.posseSkills = posseSkillsView{read: true, st: skills.PosseState{Missing: skills.PosseNames()}}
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
	tt.Frame()
	if !tt.HasText("更新 Posse 技能") {
		t.Fatal("no update notice for outdated skills")
	}
	// 都是这一版、或同名的被用户占着：不提示
	a.posseSkills.st = skills.PosseState{Taken: skills.PosseNames()}
	tt.Frame()
	if tt.HasText("更新 Posse 技能") || tt.HasText("安装 Posse 技能") {
		t.Fatal("notice with nothing to install")
	}
}
