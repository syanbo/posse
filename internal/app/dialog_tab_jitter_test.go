package app

import (
	"math"
	"testing"

	"github.com/egoist/mygo/ui"

	"posse/internal/client"
	"posse/internal/files"
	"posse/internal/store"
	"posse/internal/winkfold"
	"posse/locales"
)

func assertRectClose(t *testing.T, step string, got, want ui.Rect, checkX, checkY, checkW, checkH bool) {
	t.Helper()
	if checkX && math.Abs(float64(got.X-want.X)) > 0.5 {
		t.Fatalf("%s: X drifted: got=%.2f want=%.2f (got=%+v want=%+v)", step, got.X, want.X, got, want)
	}
	if checkY && math.Abs(float64(got.Y-want.Y)) > 0.5 {
		t.Fatalf("%s: Y drifted: got=%.2f want=%.2f (got=%+v want=%+v)", step, got.Y, want.Y, got, want)
	}
	if checkW && math.Abs(float64(got.W-want.W)) > 0.5 {
		t.Fatalf("%s: W drifted: got=%.2f want=%.2f (got=%+v want=%+v)", step, got.W, want.W, got, want)
	}
	if checkH && math.Abs(float64(got.H-want.H)) > 0.5 {
		t.Fatalf("%s: H drifted: got=%.2f want=%.2f (got=%+v want=%+v)", step, got.H, want.H, got, want)
	}
}

// TestQuickDialogTabSwitchNoPositionDriftOrFocusLoss 验证全局快速检索（⌘K）在 5 个 Tab 间切换与输入时：
// 1. 顶部 Tab 条与搜索框的 (X, Y, W, H) 坐标漂移严格为 0（既不因结果条数变化上下跳动，也不因右侧芯片显隐挤压横向宽度）；
// 2. 点击 Tab、按 Tab 键或输入搜索词均不丢失搜索框焦点，也不刷脏全局 mainRev。
func TestQuickDialogTabSwitchNoPositionDriftOrFocusLoss(t *testing.T) {
	a := previewApp(t)
	dir := filesWorkspace(t, a)
	w := a.workspace(a.selected)
	v := a.filesFor(w)
	v.list = &files.List{
		Root: dir,
		Files: []string{
			"main.go",
			"README.md",
			"internal/server.go",
			"internal/handler.go",
			"internal/router.go",
			"internal/config.go",
			"docs/guide.md",
			"docs/arch.md",
		},
	}
	a.openQuick(w, quickAll)

	tt := newTester(a.build, 1200, 760)
	until(t, tt, "quick list settled", func() bool { return !v.listing })
	settle(tt)

	m := L()
	baseTabs, ok := tt.Find(m.QuickTitle())
	if !ok {
		t.Fatal("quick tab bar not found")
	}
	baseAllTab, ok := tt.Find(m.QuickTabAll())
	if !ok {
		t.Fatal("quick 'All' tab not found")
	}
	baseInput, ok := tt.Find(m.QuickPlaceholderAll())
	if !ok {
		t.Fatal("quick search input not found")
	}
	if !tt.Focused(m.QuickPlaceholderAll()) {
		t.Fatal("quick search input should be focused initially")
	}

	// 独立挂载 quickDialog 断言：切换 5 个 Tab、点击标题栏「更多」、输入搜索词期间 mainRev 严格为 0 变动，且搜索框焦点不断。
	t.Run("standalone-mainRev-isolated-and-more-keeps-focus", func(t *testing.T) {
		qa := previewApp(t)
		qw := qa.workspace(qa.selected)
		qv := qa.filesFor(qw)
		qv.list = &files.List{
			Root:  "/tmp/fake",
			Files: []string{"main.go", "README.md", "a.go", "b.go", "c.go", "d.go", "e.go", "f.go", "g.go"},
		}
		qa.openQuick(qw, quickAll)
		qt := newTester(func() { qa.quickDialog() }, 1200, 760)
		settle(qt)

		beforeMain := qa.sigs.ensure().Peek()
		for _, lbl := range []string{m.QuickTabFiles(), m.QuickTabSymbols(), m.QuickTabActions(), m.QuickTabText(), m.QuickTabAll()} {
			if err := qt.Click(lbl); err != nil {
				t.Fatalf("click quick tab %q: %v", lbl, err)
			}
			qt.Frame()
		}
		if _, ok := qt.Find(m.QuickMore()); !ok {
			t.Fatalf("quick 'More' button not found in %v", qt.Texts())
		}
		if err := qt.Click(m.QuickMore()); err != nil {
			t.Fatalf("click quick more: %v", err)
		}
		qt.Frame()
		if !qt.Focused(m.FilesQuickOpenPlaceholder()) {
			t.Fatal("clicking quick 'More' lost search input focus")
		}
		qt.Type("main")
		qt.Frame()
		if afterMain := qa.sigs.ensure().Peek(); afterMain != beforeMain {
			t.Fatalf("standalone quickDialog tab/more/type bumped mainRev: %d -> %d", beforeMain, afterMain)
		}
	})

	tabs := []struct {
		label       string
		placeholder string
	}{
		{m.QuickTabFiles(), m.FilesQuickOpenPlaceholder()},
		{m.QuickTabSymbols(), m.QuickPlaceholderSymbols()},
		{m.QuickTabActions(), m.QuickPlaceholderActions()},
		{m.QuickTabText(), m.FilesSearchPlaceholder()},
		{m.QuickTabAll(), m.QuickPlaceholderAll()},
	}
	for _, tc := range tabs {
		if err := tt.Click(tc.label); err != nil {
			t.Fatalf("click quick tab %q: %v", tc.label, err)
		}
		tt.Frame()
		curTabs, ok := tt.Find(m.QuickTitle())
		if !ok {
			t.Fatalf("quick tab bar missing after clicking %q", tc.label)
		}
		assertRectClose(t, "quick-tabs/"+tc.label, curTabs, baseTabs, true, true, true, true)

		curAll, ok := tt.Find(m.QuickTabAll())
		if !ok {
			t.Fatalf("quick 'All' tab missing after clicking %q", tc.label)
		}
		assertRectClose(t, "quick-all-seg/"+tc.label, curAll, baseAllTab, true, true, true, true)

		curIn, ok := tt.Find(tc.placeholder)
		if !ok {
			t.Fatalf("quick search input missing placeholder %q after clicking %q", tc.placeholder, tc.label)
		}
		assertRectClose(t, "quick-input/"+tc.label, curIn, baseInput, true, true, true, true)
		if !tt.Focused(tc.placeholder) {
			t.Fatalf("quick search input lost focus after clicking tab %q", tc.label)
		}
	}

	// 显式触发全局 markDirty（模拟后台轮询/git 刷新）：弹窗不得重挂、焦点不得丢失、坐标不得漂移
	a.markDirty()
	tt.Frame()
	curTabs, ok := tt.Find(m.QuickTitle())
	if !ok {
		t.Fatal("quick tab bar missing after global markDirty")
	}
	assertRectClose(t, "quick-tabs/after-markDirty", curTabs, baseTabs, true, true, true, true)
	if !tt.Focused(m.QuickPlaceholderAll()) {
		t.Fatal("quick search input lost focus after global markDirty")
	}

	// Tab 键切换 + 输入过滤同样不得抖动位置或丢焦点
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	tt.Type("main")
	tt.Frame()
	if a.quick.query != "main" {
		t.Fatalf("quick typing failed: got %q", a.quick.query)
	}
	curTabs, ok = tt.Find(m.QuickTitle())
	if !ok {
		t.Fatal("quick tab bar missing after typing")
	}
	assertRectClose(t, "quick-tabs/after-type", curTabs, baseTabs, true, true, true, true)
	if !tt.Focused(m.FilesQuickOpenPlaceholder()) {
		t.Fatal("quick search input lost focus after Tab + typing")
	}
}

// TestPluginAddDialogTabSwitchFixedGeometryAndNoSettingsRebuild 验证添加插件弹窗在 3 个 Tab 间切换与输入时：
// 标题、Tab 条与底部取消按钮 Y 坐标全程零漂移，且不触发 settingsSig 或 mainRev 刷脏重建。
func TestPluginAddDialogTabSwitchFixedGeometryAndNoSettingsRebuild(t *testing.T) {
	a := previewApp(t)
	a.settings.open = true
	a.settings.route = settingsRoutePlugins
	a.plugins.addDlg = &pluginAddDialog{tab: 0}

	tt := newTester(a.settingsWindowView, 960, 720)
	settle(tt)

	m := L()
	baseTabs, ok := tt.Find(m.PluginsAddTitle())
	if !ok {
		t.Fatal("plugin add tab bar not found")
	}
	baseLocal, ok := tt.Find(m.PluginsAddTabLocal())
	if !ok {
		t.Fatal("plugin add Local tab not found")
	}
	baseCancel, ok := tt.Find(m.CommonCancel())
	if !ok {
		t.Fatal("plugin add Cancel button not found")
	}

	beforeMain := a.sigs.ensure().Peek()
	beforeSettings := a.sigs.settingsSig().Peek()

	for _, tabLabel := range []string{m.PluginsAddTabURL(), m.PluginsAddTabTemplate(), m.PluginsAddTabLocal(), m.PluginsAddTabURL()} {
		if err := tt.Click(tabLabel); err != nil {
			t.Fatalf("click plugin add tab %q: %v", tabLabel, err)
		}
		tt.Frame()
		curTabs, ok := tt.Find(m.PluginsAddTitle())
		if !ok {
			t.Fatalf("plugin add tab bar missing on %q", tabLabel)
		}
		assertRectClose(t, "plugin-add-tabs/"+tabLabel, curTabs, baseTabs, true, true, true, true)

		curLocal, ok := tt.Find(m.PluginsAddTabLocal())
		if !ok {
			t.Fatalf("plugin add Local tab missing on %q", tabLabel)
		}
		assertRectClose(t, "plugin-add-local/"+tabLabel, curLocal, baseLocal, true, true, true, true)

		curCancel, ok := tt.Find(m.CommonCancel())
		if !ok {
			t.Fatalf("plugin add Cancel button missing on %q", tabLabel)
		}
		assertRectClose(t, "plugin-add-cancel/"+tabLabel, curCancel, baseCancel, false, true, false, false)
	}

	// 在 URL 输入框打字不刷脏 settingsSig / mainRev
	tt.Type("https://example.com/plugin.tgz")
	tt.Frame()
	if a.plugins.addDlg.url != "https://example.com/plugin.tgz" {
		t.Fatalf("plugin url typing failed: got %q", a.plugins.addDlg.url)
	}
	if afterMain := a.sigs.ensure().Peek(); afterMain != beforeMain {
		t.Fatalf("plugin add dialog tab switch/typing bumped mainRev: %d -> %d", beforeMain, afterMain)
	}
	if afterSettings := a.sigs.settingsSig().Peek(); afterSettings != beforeSettings {
		t.Fatalf("plugin add dialog tab switch/typing bumped settingsSig: %d -> %d", beforeSettings, afterSettings)
	}
}

// TestHostDialogEditTabsStableGeometryAndDirtyWidth 验证远程主机编辑弹窗直接从手机页签打开、
// 切换概览/手机/设置、以及修改设置出现「连接设置 *」脏标记前后，Tab 条和每段按钮的几何位置严格不动。
func TestHostDialogEditTabsStableGeometryAndDirtyWidth(t *testing.T) {
	_, a, b := hostViewsFixture(t)
	h := remoteTestHost("remote")
	h.Name = "bwh"
	h.Target = "surgeadmin@bwh.example"
	writeHostMenuConfig(t, a, h)
	a.loadHostMenu()
	a.views.activate(h.ID)
	b.host.current = hostSnapshot{HostID: h.ID, Connected: true, Controlled: true, Client: &client.Client{Remote: true, Platform: "linux"}}

	// 故意从手机页签直接进入（过去 overviewH==0 时会出现跳高）
	a.openHostDialogTab(h, hostTabMobile)
	a.hostDlg.detail.liveKey = detailLiveKey(h.ID, b)
	a.hostDlg.detail.memUnsupported = true
	a.hostDlg.mobile.liveKey = hostMobileLiveKey(h.ID, b)
	a.hostDlg.mobile.unsupported = true

	m := locales.In("zh-Hans")
	tt := newTester(func() { a.hostDialog() }, 760, 900)
	settle(tt)

	baseOverview, ok := tt.Find(m.HostTabOverview())
	if !ok {
		t.Fatal("host overview tab not found")
	}
	baseMobile, ok := tt.Find(m.HostTabMobile())
	if !ok {
		t.Fatal("host mobile tab not found")
	}
	baseSettings, ok := tt.Find(m.HostTabSettings())
	if !ok {
		t.Fatal("host settings tab not found")
	}
	baseRemove, ok := tt.Find(m.HostRemove())
	if !ok {
		t.Fatal("host remove button not found")
	}

	for _, tab := range []string{m.HostTabOverview(), m.HostTabSettings(), m.HostTabMobile(), m.HostTabSettings()} {
		if err := tt.Click(tab); err != nil {
			t.Fatalf("click host tab %q: %v", tab, err)
		}
		settle(tt)
		gotOv, _ := tt.Find(m.HostTabOverview())
		gotMob, _ := tt.Find(m.HostTabMobile())
		gotSet, _ := tt.Find(m.HostTabSettings())
		gotRm, _ := tt.Find(m.HostRemove())
		assertRectClose(t, "host-ov/"+tab, gotOv, baseOverview, true, true, true, true)
		assertRectClose(t, "host-mob/"+tab, gotMob, baseMobile, true, true, true, true)
		assertRectClose(t, "host-set/"+tab, gotSet, baseSettings, true, true, true, true)
		assertRectClose(t, "host-rm/"+tab, gotRm, baseRemove, false, true, false, false)
	}

	// 真实点击名称输入框并打字，不手动调 markDirty：
	// 1. 「连接设置 *」脏标必须通过局部 formRev 立即出现；
	// 2. 输入框焦点不断，且 Tab 段宽与位置严格不动。
	nameLbl, ok := tt.Find(m.HostFieldName())
	if !ok {
		t.Fatal("host name section label not found")
	}
	tt.ClickAt(ui.Point{X: nameLbl.X + 40, Y: nameLbl.Y + nameLbl.H + 16})
	tt.Frame()
	tt.Type("-dirty")
	tt.Frame()
	dirtyLabel := m.HostTabSettings() + " *"
	if !tt.HasText(dirtyLabel) {
		t.Fatalf("expected live dirty tab label %q after typing without markDirty (name=%q)", dirtyLabel, a.hostDlg.name)
	}
	if a.hostDlg.name != "bwh-dirty" {
		t.Fatalf("expected hostDlg.name to be updated by typing, got %q", a.hostDlg.name)
	}
	gotOv, _ := tt.Find(m.HostTabOverview())
	gotMob, _ := tt.Find(m.HostTabMobile())
	gotSet, _ := tt.Find(dirtyLabel)
	assertRectClose(t, "host-ov/dirty", gotOv, baseOverview, true, true, true, true)
	assertRectClose(t, "host-mob/dirty", gotMob, baseMobile, true, true, true, true)
	assertRectClose(t, "host-set/dirty", gotSet, baseSettings, true, true, true, true)
}

// TestThemePickerModeSwitchKeepsFocusAndGeometry 验证主题选择器切换「跟随系统/浅色/深色」及键盘预览时：
// 弹窗位置不动、搜索框焦点不断、已输入搜索词不丢失，且窗口 c.Theme() 实时同步生效。
func TestThemePickerModeSwitchKeepsFocusAndGeometry(t *testing.T) {
	t.Cleanup(func() { applyPluginThemeSet(nil, nil) })
	a := previewApp(t)
	a.openThemePicker(themePickerHostMain)

	var winCtx *ui.Context
	tt := newTester(func() {
		winCtx = ui.Current()
		a.build()
	}, 1200, 760)
	settle(tt)

	m := L()
	baseTitle, ok := tt.Find(m.ThemePickerTitle())
	if !ok {
		t.Fatal("theme picker title not found")
	}
	baseSearch, ok := tt.Find(m.ThemePickerPlaceholder())
	if !ok {
		t.Fatal("theme picker search not found")
	}
	if !tt.Focused(m.ThemePickerPlaceholder()) {
		t.Fatal("theme picker search should be focused initially")
	}

	tt.Type("posse")
	tt.Frame()
	if a.themePick.query != "posse" {
		t.Fatalf("theme picker typing failed: got %q", a.themePick.query)
	}
	// 清空按钮出现后记录搜索框稳态尺寸，切换深浅色期间 (X, Y, W, H) 不得有任何漂移
	baseSearch, ok = tt.Find(m.ThemePickerPlaceholder())
	if !ok {
		t.Fatal("theme picker search not found after typing")
	}

	modes := []struct {
		label string
		want  string
		dark  bool
	}{
		{m.SettingsThemeDark(), "dark", true},
		{m.SettingsThemeLight(), "light", false},
		{m.SettingsThemeSystem(), "", false},
	}
	for _, tc := range modes {
		if err := tt.Click(tc.label); err != nil {
			t.Fatalf("click theme mode %q: %v", tc.label, err)
		}
		// 离屏 Tester 无 macOS 外观事件回调，需配合 SetDark 模拟系统外观切换
		tt.SetDark(tc.dark)
		tt.Frame()
		if a.themePick.previewTheme != tc.want {
			t.Fatalf("clicking %q did not update previewTheme: got=%q want=%q", tc.label, a.themePick.previewTheme, tc.want)
		}
		curTitle, ok := tt.Find(m.ThemePickerTitle())
		if !ok {
			t.Fatalf("theme picker title missing after clicking %q", tc.label)
		}
		curSearch, ok := tt.Find(m.ThemePickerPlaceholder())
		if !ok {
			t.Fatalf("theme picker search missing after clicking %q", tc.label)
		}
		assertRectClose(t, "tp-title/"+tc.label, curTitle, baseTitle, true, true, false, false)
		assertRectClose(t, "tp-search/"+tc.label, curSearch, baseSearch, true, true, true, true)
		if !tt.Focused(m.ThemePickerPlaceholder()) {
			t.Fatalf("theme picker search lost focus after clicking mode %q", tc.label)
		}
	}

	// 切回深色并清空搜索词，输入 "tokyo" 触发实时预览：窗口 c.Theme() 必须立即切换且输入框保持焦点
	if err := tt.Click(m.SettingsThemeDark()); err != nil {
		t.Fatalf("switch back to dark: %v", err)
	}
	tt.SetDark(true)
	a.themePick.query = ""
	a.markDirty()
	tt.Frame()
	beforeBg := winCtx.Theme().Background
	tt.Type("tokyo")
	tt.Frame()
	if winCtx.Theme().Background == beforeBg {
		t.Fatalf("live theme preview did not update window theme when filtering to tokyo: bg stayed %+v", beforeBg)
	}
	if !tt.Focused(m.ThemePickerPlaceholder()) {
		t.Fatal("theme picker search lost focus after live preview")
	}
}

// TestScheduleDialogShellToggleTopAnchoredNoJump 验证定时任务弹窗切换「纯脚本」与 Agent 增删大量表单行时，
// 顶部标题与名称输入框 Y 坐标保持不动。
func TestScheduleDialogShellToggleTopAnchoredNoJump(t *testing.T) {
	a := previewApp(t)
	a.selected = taskBoardID
	a.openScheduleDialog(nil)
	a.sched.fAgent = "antigravity"

	tt := newTester(a.build, 1200, 820)
	settle(tt)

	m := L()
	baseTitle, ok := tt.Find(m.SchedNewTitle())
	if !ok {
		t.Fatal("schedule dialog title not found")
	}
	baseName, ok := tt.Find(m.SchedFieldName())
	if !ok {
		t.Fatal("schedule dialog name input not found")
	}

	if err := tt.Click(m.SchedAgentShell()); err != nil {
		t.Fatalf("click shell agent tab: %v", err)
	}
	tt.Frame()
	if a.sched.fAgent != store.ScheduleAgentShell {
		t.Fatalf("expected shell agent, got %q", a.sched.fAgent)
	}
	curTitle, _ := tt.Find(m.SchedNewTitle())
	curName, _ := tt.Find(m.SchedFieldName())
	assertRectClose(t, "sched-title/shell", curTitle, baseTitle, true, true, false, false)
	assertRectClose(t, "sched-name/shell", curName, baseName, true, true, true, true)
}

// TestNewWorkspaceDialogAgentSwitchTopAnchoredNoJump 验证新建工作区弹窗在「只建工作区」与各 Agent 之间切换时，
// 顶部标题与 Agent 分段条 Y 坐标保持不动。
func TestNewWorkspaceDialogAgentSwitchTopAnchoredNoJump(t *testing.T) {
	a := previewApp(t)
	a.creating = true
	a.newProject = a.projects[0].Name
	a.newAgent = 0

	tt := newTester(a.build, 1200, 760)
	settle(tt)

	m := L()
	baseTitle, ok := tt.Find(m.NewWorkspaceTitle())
	if !ok {
		t.Fatal("new workspace dialog title not found")
	}
	baseSeg, ok := tt.Find(m.NewWorkspaceStartWith())
	if !ok {
		t.Fatal("new workspace agent segmented bar not found")
	}

	choices := a.newAgentChoices()
	if len(choices) < 2 {
		t.Skip("no agent choices installed in previewApp")
	}
	targetAgent := agentTitle(choices[1])
	if err := tt.Click(targetAgent); err != nil {
		t.Fatalf("click agent %q: %v", targetAgent, err)
	}
	tt.Frame()
	curTitle, _ := tt.Find(m.NewWorkspaceTitle())
	curSeg, _ := tt.Find(m.NewWorkspaceStartWith())
	assertRectClose(t, "newws-title/agent", curTitle, baseTitle, true, true, false, false)
	assertRectClose(t, "newws-seg/agent", curSeg, baseSeg, true, true, true, true)

	if err := tt.Click(m.NewWorkspaceOnly()); err != nil {
		t.Fatalf("click workspace-only: %v", err)
	}
	tt.Frame()
	curTitle, _ = tt.Find(m.NewWorkspaceTitle())
	curSeg, _ = tt.Find(m.NewWorkspaceStartWith())
	assertRectClose(t, "newws-title/only", curTitle, baseTitle, true, true, false, false)
	assertRectClose(t, "newws-seg/only", curSeg, baseSeg, true, true, true, true)
}

// TestWinkfoldPickerPanelPackSwitchFixedHeight 验证项目图标弹窗展开内置 Winkfold 头像面板后，
// 切换全部 6 套风格时标题、分类条与底部完成按钮的 Y 坐标严格不变。
func TestWinkfoldPickerPanelPackSwitchFixedHeight(t *testing.T) {
	a := previewApp(t)
	a.iconEdit = iconEditor{
		open:    true,
		project: a.projects[0],
	}
	a.iconEdit.picker.open = true
	a.iconEdit.picker.pack = winkfold.DefaultPackProject

	tt := newTester(a.build, 1200, 760)
	settle(tt)

	m := L()
	baseTitle, ok := tt.Find(m.ProjectIconTitle())
	if !ok {
		t.Fatal("project icon title not found")
	}
	baseDone, ok := tt.Find(m.ProjectIconDone())
	if !ok {
		t.Fatal("project icon done button not found")
	}

	for _, pk := range winkfold.Packs {
		lbl := winkfoldPackLabel(m, pk)
		if err := tt.Click(lbl); err != nil {
			t.Fatalf("click winkfold pack %q: %v", lbl, err)
		}
		tt.Frame()
		curTitle, _ := tt.Find(m.ProjectIconTitle())
		curDone, _ := tt.Find(m.ProjectIconDone())
		assertRectClose(t, "wf-title/"+string(pk), curTitle, baseTitle, true, true, false, false)
		assertRectClose(t, "wf-done/"+string(pk), curDone, baseDone, false, true, false, false)
	}
}

// TestSegmentedSigKeyboardArrowNavigation 验证非 keepFocus 的 segmentedSig 支持键盘焦点与方向键切换。
func TestSegmentedSigKeyboardArrowNavigation(t *testing.T) {
	sig := ui.NewSignal(0)
	changed := 0
	tt := newTester(func() {
		segmentedSig(sig, "Mode", "Alpha", "Beta", "Gamma").OnChange(func() {
			changed++
		})
	}, 480, 200)
	settle(tt)

	if err := tt.Click("Alpha"); err != nil {
		t.Fatalf("click Alpha: %v", err)
	}
	tt.Frame()
	tt.Key(0, ui.KeyRight)
	tt.Frame()
	if sig.Peek() != 1 {
		t.Fatalf("KeyRight on segmentedSig: got tab=%d, want 1", sig.Peek())
	}
	tt.Key(0, ui.KeyEnd)
	tt.Frame()
	if sig.Peek() != 2 {
		t.Fatalf("KeyEnd on segmentedSig: got tab=%d, want 2", sig.Peek())
	}
	tt.Key(0, ui.KeyLeft)
	tt.Frame()
	if sig.Peek() != 1 {
		t.Fatalf("KeyLeft on segmentedSig: got tab=%d, want 1", sig.Peek())
	}
	tt.Key(0, ui.KeyHome)
	tt.Frame()
	if sig.Peek() != 0 {
		t.Fatalf("KeyHome on segmentedSig: got tab=%d, want 0", sig.Peek())
	}
	if changed != 4 {
		t.Fatalf("expected 4 OnChange callbacks, got %d", changed)
	}
}

// TestAnchoredDialogsSmallWindowAndMaxFontFooterInViewport 验证在最小窗口高度（560px）叠加 18pt 最大字号时，
// 各顶锚定弹窗都能正常收缩滚动区，底部操作栏不会溢出裁切到视口之外。
func TestAnchoredDialogsSmallWindowAndMaxFontFooterInViewport(t *testing.T) {
	setUIType(maxUIFontSize, 0, 0)
	t.Cleanup(func() { setUIType(0, 0, 0) })

	const viewW, viewH = 900, 560
	assertInViewport := func(t *testing.T, name string, r ui.Rect) {
		t.Helper()
		if r.Y < 0 || r.Y+r.H > viewH+0.5 {
			t.Fatalf("%s out of %dpx viewport: rect=%+v", name, viewH, r)
		}
	}

	t.Run("plugin-add-en-with-error", func(t *testing.T) {
		a := previewApp(t)
		a.plugins.addDlg = &pluginAddDialog{
			tab: 2,
			err: "install failed: manifest validation error on line 42",
		}
		en := locales.In("en")
		tt := newTester(func() {
			a.pluginSettingsDialogs()
		}, viewW, viewH)
		tt.SetLocale("en")
		settle(tt)
		cancelRect, ok := tt.Find(en.CommonCancel())
		if !ok {
			t.Fatal("plugin add Cancel button not found")
		}
		assertInViewport(t, "plugin-add/Cancel", cancelRect)
	})

	t.Run("host-dialog-edit", func(t *testing.T) {
		_, a, b := hostViewsFixture(t)
		h := remoteTestHost("remote")
		h.Name = "bwh"
		h.Target = "surgeadmin@bwh.example"
		writeHostMenuConfig(t, a, h)
		a.loadHostMenu()
		a.views.activate(h.ID)
		b.host.current = hostSnapshot{HostID: h.ID, Connected: true, Controlled: true, Client: &client.Client{Remote: true, Platform: "linux"}}
		a.openHostDialogTab(h, hostTabSettings)

		m := locales.In("zh-Hans")
		tt := newTester(func() { a.hostDialog() }, viewW, viewH)
		settle(tt)
		cancelRect, ok := tt.Find(m.CommonCancel())
		if !ok {
			t.Fatalf("host dialog Cancel button not found in %v", tt.Texts())
		}
		assertInViewport(t, "host-dialog/Cancel", cancelRect)
	})

	t.Run("schedule-dialog", func(t *testing.T) {
		a := previewApp(t)
		a.openScheduleDialog(nil)
		a.sched.fAgent = "antigravity"
		m := locales.In("zh-Hans")
		tt := newTester(func() { a.scheduleDialog() }, viewW, viewH)
		settle(tt)
		cancelRect, ok := tt.Find(m.CommonCancel())
		if !ok {
			t.Fatalf("schedule dialog Cancel button not found in %v", tt.Texts())
		}
		assertInViewport(t, "schedule-dialog/Cancel", cancelRect)
	})

	t.Run("new-workspace-dialog", func(t *testing.T) {
		a := previewApp(t)
		a.creating = true
		a.newProject = a.projects[0].Name
		if len(a.newAgentChoices()) > 1 {
			a.newAgent = 1
		}
		m := locales.In("zh-Hans")
		tt := newTester(func() { a.newWorkspaceDialog() }, viewW, viewH)
		settle(tt)
		cancelRect, ok := tt.Find(m.CommonCancel())
		if !ok {
			t.Fatalf("new workspace dialog Cancel button not found in %v", tt.Texts())
		}
		assertInViewport(t, "new-workspace/Cancel", cancelRect)
	})

	t.Run("theme-picker", func(t *testing.T) {
		t.Cleanup(func() { applyPluginThemeSet(nil, nil) })
		a := previewApp(t)
		a.openThemePicker(themePickerHostMain)
		m := locales.In("zh-Hans")
		tt := newTester(func() { a.themePickerDialog(themePickerHostMain) }, viewW, viewH)
		settle(tt)
		searchRect, ok := tt.Find(m.ThemePickerPlaceholder())
		if !ok {
			t.Fatalf("theme picker search not found in %v", tt.Texts())
		}
		assertInViewport(t, "theme-picker/search", searchRect)
	})
}
