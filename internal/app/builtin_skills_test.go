package app

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"posse/internal/plugin"
	"posse/internal/skills"
	"posse/locales"
)

func TestPluginSettingsPlanCSkillsDisplay(t *testing.T) {
	a := previewApp(t)
	a.home = t.TempDir()
	a.plugins.loaded = true
	a.plugins.updatesChecked = true
	a.plugins.plugins = []plugin.Installed{
		{
			Manifest: plugin.Manifest{
				ID:      plugin.OfficialAndroid,
				Name:    "Android Device & Mirror",
				NameZh:  "Android 真机投屏与控制",
				Version: "0.2.3",
				Contributes: plugin.Contributes{
					Skills: []string{"skills/posse-android"},
					CLI:    []plugin.CLICommand{{Name: "android"}},
				},
			},
			State: plugin.EntryState{Enabled: true, Source: "official"},
		},
		{
			Manifest: plugin.Manifest{
				ID:      "community.db-doctor",
				Name:    "DB Doctor",
				NameZh:  "SQLite & Postgres 诊断助手",
				Version: "1.1.0",
				Contributes: plugin.Contributes{
					Skills: []string{"skills/db-inspect", "skills/sql-migrate", "skills/pg-explain"},
					CLI:    []plugin.CLICommand{{Name: "db"}},
				},
			},
			State: plugin.EntryState{Enabled: true, Source: "local"},
		},
		{
			Manifest: plugin.Manifest{
				ID:      "community.theme-paper",
				Name:    "Warm Paper",
				NameZh:  "Warm Paper 扩展主题包",
				Version: "0.4.2",
				Contributes: plugin.Contributes{
					Themes: []plugin.ThemeContribution{{ID: "paper-light", Name: "Paper Light"}, {ID: "paper-dark", Name: "Paper Dark"}},
				},
			},
			State: plugin.EntryState{Enabled: true, Source: "local"},
		},
	}
	a.plugins.statuses = map[string]plugin.RuntimeStatus{
		plugin.OfficialAndroid: {Running: true, MemoryKB: 9600},
	}
	a.openSettingsRoute(settingsRoutePlugins)

	m := locales.In("zh-Hans")
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 760)
	settle(tt)

	// 1. 官方徽标前置：官方徽标 X 应小于插件名 X
	offBadge, ok1 := tt.Find(m.PluginsOfficialBadge())
	andTitle, ok2 := tt.Find("Android 真机投屏与控制")
	if !ok1 || !ok2 {
		t.Fatalf("official badge or android title missing: %v", tt.Texts())
	}
	if offBadge.X >= andTitle.X {
		t.Fatalf("expected official badge before title: badge.X=%v title.X=%v", offBadge.X, andTitle.X)
	}
	// 2. 方案 C 贡献条：单 Skill、未装官方 Skill、多 Skill 聚合、CLI 与主题芯片均展示
	for _, want := range []string{
		m.PluginsSkillSingle("posse-android"),
		m.PluginsSkillSingleAvail("posse-ios"),
		m.PluginsSkillCount(3),
		"posse android",
		"posse db",
		m.PluginsThemesCount(2),
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in plugin settings, got %v", want, tt.Texts())
		}
	}
}

func TestBuiltinSkillsSettingsPageAndHostedMerge(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	t.Cleanup(func() { skillsWork.Wait() })

	if err := skills.CopyPosse(home, skills.PosseNames(), true); err != nil {
		t.Fatal(err)
	}

	a := previewApp(t)
	a.home = t.TempDir()
	a.posseSkills = posseSkillsView{read: true, st: skills.ReadPosse(home)}
	a.plugins.loaded = true
	a.plugins.updatesChecked = true
	a.plugins.plugins = []plugin.Installed{
		{
			Manifest: plugin.Manifest{
				ID:          plugin.OfficialAndroid,
				NameZh:      "Android 真机投屏与控制",
				Contributes: plugin.Contributes{Skills: []string{"skills/posse-android"}},
			},
			State: plugin.EntryState{Enabled: true},
		},
		{
			Manifest: plugin.Manifest{
				ID:     "community.db-doctor",
				NameZh: "SQLite & Postgres 诊断助手",
				Contributes: plugin.Contributes{
					Skills: []string{"skills/db-inspect", "skills/sql-migrate", "skills/pg-explain"},
				},
			},
			State: plugin.EntryState{Enabled: true},
		},
	}
	a.openSettingsRoute(settingsRouteBuiltinSkills)

	m := locales.In("zh-Hans")
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 820)
	settle(tt)

	for _, want := range []string{
		m.BuiltinSkillsCoreTitle(),
		skills.TasksSkill,
		skills.RenameSkill,
		skills.LearnSkill,
		skills.CLISkill,
		m.BuiltinSkillsSyncTitle(),
		"~/.agents/skills",
		"Claude Code",
		"Antigravity",
		m.BuiltinSkillsPluginTitle(),
		"posse-android",
		"db-inspect",
		"sql-migrate",
		"pg-explain",
		"SQLite & Postgres 诊断助手",
	} {
		if !tt.HasText(want) {
			t.Fatalf("expected %q in built-in skills settings, got %v", want, tt.Texts())
		}
	}

	// 点击 posse-rename Switch：状态切为已关闭，且下方同步目标目录零垂直位移（无闪跳）
	syncBefore, ok := tt.Find(m.BuiltinSkillsSyncTitle())
	if !ok {
		t.Fatalf("sync section missing before toggle")
	}
	a.togglePosseCoreSkill(skills.RenameSkill, false)
	settle(tt)
	if !tt.HasText(m.BuiltinSkillsStatusDisabled()) {
		t.Fatalf("expected disabled badge after turning off posse-rename: %v", tt.Texts())
	}
	syncAfter, ok := tt.Find(m.BuiltinSkillsSyncTitle())
	if !ok || syncAfter.Y != syncBefore.Y {
		t.Fatalf("sync section shifted on switch toggle: before=%v after=%v", syncBefore.Y, syncAfter.Y)
	}

	// 关闭 posse-cli：删除磁盘文件并写入 DisabledPosseSkills，侧栏不再提示安装
	a.togglePosseCoreSkill(skills.CLISkill, false)
	if !a.posseSkillDisabled(skills.CLISkill) {
		t.Fatalf("expected posse-cli recorded in DisabledPosseSkills")
	}
	if skills.HasSkillForAgent(home, skills.CLISkill, "codex") {
		t.Fatalf("expected posse-cli removed from disk")
	}
	a.posseSkills = posseSkillsView{read: true, st: skills.ReadPosse(home)}
	if pend := a.pendingPosseSkills(); slices.Contains(pend, skills.CLISkill) {
		t.Fatalf("disabled skill should not appear in pendingPosseSkills: %v", pend)
	}
}

func TestPosseRenameContextMenuStrategy1AndFallback(t *testing.T) {
	home := t.TempDir()
	setHome(t, home)
	t.Cleanup(func() { skillsWork.Wait() })

	if err := skills.CopyPosse(home, skills.PosseNames(), true); err != nil {
		t.Fatal(err)
	}

	m := locales.In("zh-Hans")
	term := terminalInfo{ID: "t1", WorkspaceID: "w1", Agent: "claude", Running: true}
	menuHasSkillRename := func(a *app) bool {
		pm := newPopMenu(new(int), -1)
		a.sessionMenu(m, pm, term, nil)
		for _, it := range pm.items {
			if strings.Contains(it.label, skills.RenameSkill) {
				return true
			}
		}
		return false
	}

	a := &app{
		workspaces:  []workspace{{ID: "w1", Terminals: []terminalInfo{term}}},
		posseSkills: posseSkillsView{read: true, st: skills.ReadPosse(home)},
	}
	a.indexWorkspaces()

	// 1. 启用时显示右键项
	if !menuHasSkillRename(a) {
		t.Fatalf("expected posse-rename shown when installed and enabled")
	}

	// 2. 用户关闭 posse-rename（策略 1）：右键项动态隐藏
	a.togglePosseCoreSkill(skills.RenameSkill, false)
	a.posseSkills = posseSkillsView{read: true, st: skills.ReadPosse(home)}
	if menuHasSkillRename(a) {
		t.Fatalf("expected posse-rename hidden in context menu when disabled")
	}

	// 3. 重新启用但外部手工删除磁盘文件：触发 renameWithSkill 时被发送前兜底拦截并提示错误
	a.togglePosseCoreSkill(skills.RenameSkill, true)
	a.posseSkills = posseSkillsView{read: true, st: skills.ReadPosse(home)}
	_ = os.RemoveAll(filepath.Join(home, ".agents", "skills", skills.RenameSkill))
	_ = os.Remove(filepath.Join(home, ".claude", "skills", skills.RenameSkill))
	a.renameWithSkill(m, term)
	if a.err != m.TabRenameSkillMissing() {
		t.Fatalf("expected TabRenameSkillMissing error, got %q", a.err)
	}

	// 4. 用户自定义同名版本（Taken）：即使 DisabledPosseSkills 包含 rename，右键菜单仍可用
	userDir := filepath.Join(home, ".agents", "skills", skills.RenameSkill)
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "SKILL.md"), []byte("---\nname: posse-rename\ndescription: mine\n---\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.setPosseSkillDisabled(skills.RenameSkill, true)
	a.posseSkills = posseSkillsView{read: true, st: skills.ReadPosse(home)}
	if !menuHasSkillRename(a) {
		t.Fatalf("expected user-managed posse-rename (Taken) to remain available in context menu")
	}
}

func TestSkillsDetailProtectionForPluginAndCore(t *testing.T) {
	setHome(t, t.TempDir())
	t.Cleanup(func() { skillsWork.Wait() })
	a := previewApp(t)
	a.selected = skillsBoardID
	a.skills.visible = true
	a.skills.loaded = true
	a.plugins.loaded = true
	a.plugins.plugins = []plugin.Installed{{
		Manifest: plugin.Manifest{ID: plugin.OfficialAndroid, NameZh: "Android 真机投屏与控制"},
		State:    plugin.EntryState{Enabled: true},
	}}
	pluginSkill := skills.Skill{
		Name:  "posse-android",
		Dir:   "/tmp/posse-android",
		File:  "/tmp/posse-android/SKILL.md",
		Scope: skills.ScopeUser,
		Meta:  skills.Meta{PluginID: plugin.OfficialAndroid},
	}
	coreSkill := skills.Skill{
		Name:  skills.RenameSkill,
		Dir:   "/tmp/posse-rename",
		File:  "/tmp/posse-rename/SKILL.md",
		Scope: skills.ScopeUser,
		Meta:  skills.Meta{Posse: true},
	}
	a.skills.cat = skills.Catalog{Skills: []skills.Skill{pluginSkill, coreSkill}}
	m := locales.In("zh-Hans")

	// 1. 插件托管技能：显示前往插件设置与提示，禁止直接删/移到废纸篓
	a.selectSkillDetail(pluginSkill)
	tt1 := newTester(func() { a.skillDetail(pluginSkill) }, 760, 560)
	settle(tt1)
	if !tt1.HasText(m.SkillsManageInPlugins()) || !tt1.HasText(m.SkillsPluginManagedNote("Android 真机投屏与控制")) {
		t.Fatalf("expected plugin-managed guidance in skill detail, got %v", tt1.Texts())
	}
	if tt1.HasText(m.CommonMoveToTrash()) || tt1.HasText(m.CommonDelete()) {
		t.Fatalf("plugin-managed skill should not expose standalone trash/delete: %v", tt1.Texts())
	}

	// 2. Posse 核心内置技能：提供「在设置中管理」与「关闭并移除」
	a.selectSkillDetail(coreSkill)
	tt2 := newTester(func() { a.skillDetail(coreSkill) }, 760, 560)
	settle(tt2)
	if !tt2.HasText(m.SkillsManageInBuiltin()) || !tt2.HasText(m.SkillsDisableAndRemove()) {
		t.Fatalf("expected core skill actions in skill detail, got %v", tt2.Texts())
	}
}
