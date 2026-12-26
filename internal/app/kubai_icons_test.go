package app

import (
	"go/parser"
	"go/token"
	"image/color"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/kubai087/kubai-icons/packages/mygo/kubai"
	"github.com/kubai087/kubai-icons/packages/mygo/line"
)

// TestKubaiEmptyIconRendersAndAutoPrunes 验证空状态分层图标正常绘制有效像素，且动画中途产生中间帧并在结束后自动清零。
func TestKubaiEmptyIconRendersAndAutoPrunes(t *testing.T) {
	ic := kubai.CalendarDaysCheck()
	ic.PruneTransient()
	bg := style.Hex("#FFFFFF")
	tt := newTester(func() {
		ui.Box().Style(style.Width(120), style.Height(120), style.Background(bg), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			kubaiEmptyIcon(ic, 48, style.Palette.Accent)
		})
	}, 120, 120)
	defer tt.Close()

	tt.SetScale(2)
	tt.Frame()
	img := tt.Image()
	drawn := false
	for y := 40; y < img.Bounds().Max.Y-40 && !drawn; y += 2 {
		for x := 40; x < img.Bounds().Max.X-40; x += 2 {
			if c := img.RGBAAt(x, y); c != (color.RGBA{255, 255, 255, 255}) && c.A > 0 {
				drawn = true
				break
			}
		}
	}
	if !drawn {
		t.Fatal("expected non-background icon pixels on resting frame")
	}

	// 悬停到图标中心推进至中途（~180ms），验证确实生成了中间动画帧。
	tt.MoveTo(ui.Point{X: 60, Y: 60})
	for range 4 {
		tt.Advance(45 * time.Millisecond)
	}
	if mid := ic.TransientCount(); mid == 0 {
		t.Fatal("expected intermediate animation bitmaps during hover motion")
	}

	// 推进超过 460ms 抵达终态，验证自动回收将中间帧清零（不受全局终态缓存顺序影响）。
	for range 12 {
		tt.Advance(45 * time.Millisecond)
	}
	if end := ic.TransientCount(); end != 0 {
		t.Fatalf("expected all transient bitmaps auto-pruned after motion, got %d", end)
	}
}

// TestSettingsNavKubaiRowHoverDrivesIcon 验证设置侧栏导航整行悬停（指针落在文字上）可驱动左侧 LineDuo 图标重绘，点击触发单次动效。
func TestSettingsNavKubaiRowHoverDrivesIcon(t *testing.T) {
	a := &app{}
	var hoveredSeen bool
	tr := &line.Trigger{}
	tt := newTester(func() {
		ui.Column().Style(style.Width(220), style.Padding(8)).Children(func() {
			var rowHover bool
			var iconEl ui.Element
			icon := func() {
				iconEl = kubaiLineNavIcon(line.Settings(), iconSize, false, func() bool {
					if rowHover {
						hoveredSeen = true
					}
					return rowHover
				}, tr)
			}
			row := a.navRowAt("settings-nav:general", false, icon, "通用", "", "", nil)
			row.OnHover(func(in bool) {
				rowHover = in
				iconEl.Repaint()
			}).OnPress(func(down bool) {
				if down {
					tr.Fire()
					iconEl.Repaint()
				}
			})
		})
	}, 240, 80)
	defer tt.Close()

	tt.Frame()
	r, ok := tt.Find("通用")
	if !ok {
		t.Fatal("settings nav label not found")
	}
	// 鼠标落到文字区域，验证悬停通知送达图标（静默提亮）。
	tt.MoveTo(ui.Point{X: r.X + 4, Y: r.Y + r.H/2})
	tt.Advance(40 * time.Millisecond)
	if !hoveredSeen {
		t.Fatal("expected row hover on label to drive kubaiLineNavIcon repaint")
	}
	// 点击该行应触发单次动效。
	tt.Advance(240 * time.Millisecond)
	hoverPix := append([]byte(nil), tt.Image().Pix...)
	if err := tt.Click("通用"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(80 * time.Millisecond)
	if string(tt.Image().Pix) == string(hoverPix) {
		t.Fatal("expected clicking settings nav row to animate kubaiLineNavIcon")
	}
}

// TestWorkspaceKubaiIconMapping 验证空工作区按草稿/worktree/主目录映射对应的 Kubai 图标。
func TestWorkspaceKubaiIconMapping(t *testing.T) {
	a := &app{}
	if got := a.wsKubaiIcon(&workspace{ID: chatVirtualID}); got != kubai.NotebookPen() {
		t.Fatalf("chat workspace got %v, want NotebookPen", got)
	}
	if got := a.wsKubaiIcon(&workspace{ID: "w_wt", Kind: "worktree"}); got != kubai.GitBranch() {
		t.Fatalf("worktree workspace got %v, want GitBranch", got)
	}
	if got := a.wsKubaiIcon(&workspace{ID: "w_main", Kind: "main"}); got != kubai.FolderOpen() {
		t.Fatalf("main workspace got %v, want FolderOpen", got)
	}
}

// TestNavigationRailKubaiIconsAndHover 验证左侧窄导航轨 7 项入口均映射 LineDuo 图标，悬停安静提亮，点击触发单次动效。
func TestNavigationRailKubaiIconsAndHover(t *testing.T) {
	keys := []string{
		workspacesBoardID,
		historyBoardID,
		taskBoardID,
		skillsBoardID,
		rolesBoardID,
		"navigation-new",
		settingsBoardID,
	}
	for _, k := range keys {
		if navigationRailLineIcon(k) == nil {
			t.Fatalf("expected LineDuo icon for navigation rail key %q", k)
		}
		if railNavTrigger(k) == nil {
			t.Fatalf("expected click trigger for navigation rail key %q", k)
		}
	}
	if navigationRailLineIcon(workspacesBoardID) != line.Laptop() {
		t.Fatal("expected workspaces rail icon to be line.Laptop")
	}
	if navigationRailIconSize("navigation-new") != iconSize || navigationRailIconSize(settingsBoardID) != iconSize {
		t.Fatalf("expected bottom rail icons to use iconSize (%v)", iconSize)
	}
	if navigationRailIconSize(historyBoardID) != navigationIcon() {
		t.Fatalf("expected primary rail icons to use navigationIcon (%v)", navigationIcon())
	}
	if navigationRailLineIcon("unknown-custom-tile") != nil {
		t.Fatal("expected nil fallback for unknown navigation tile")
	}

	tt := newTester(func() {
		ui.Box().Style(style.Width(80), style.Height(80), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
			navigationButton(settingsBoardID, iconSettings, "设置", false, nil)
		})
	}, 80, 80)
	defer tt.Close()

	tt.SetScale(2)
	tt.Frame()
	before := append([]byte(nil), tt.Image().Pix...)

	// 悬停应提亮颜色（像素变化）；待按钮自身 hoverColorTransition 完成后，图标保持静止不播动画。
	tt.MoveTo(ui.Point{X: 40, Y: 40})
	tt.Advance(240 * time.Millisecond)
	hover0 := append([]byte(nil), tt.Image().Pix...)
	if string(before) == string(hover0) {
		t.Fatal("expected navigation rail tile hover to brighten icon")
	}
	tt.Advance(140 * time.Millisecond)
	if string(hover0) != string(tt.Image().Pix) {
		t.Fatal("expected navigation rail hover not to play motion before click")
	}

	// 点击触发单次动效。
	if err := tt.Click("设置"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(80 * time.Millisecond)
	clicked := tt.Image().Pix
	if string(clicked) == string(hover0) {
		t.Fatal("expected clicking navigation rail tile to animate icon")
	}
}

// TestHistoryAndScheduleEmptyCardUniformRect 验证会话历史与定时任务空状态卡片宽高和位置一致，切换无抖动。
func TestHistoryAndScheduleEmptyCardUniformRect(t *testing.T) {
	measure := func(build func()) (cardRect, titleRect ui.Rect) {
		tt := newTester(func() {
			ui.Column().Style(style.Width(600), style.Height(400), style.Padding(pageGap), style.Align(style.Center), style.Justify(style.Center)).Children(build)
		}, 600, 400)
		defer tt.Close()
		tt.Frame()
		var ok bool
		cardRect, ok = tt.Find("empty-card-probe")
		if !ok {
			t.Fatal("empty card not found")
		}
		titleRect, ok = tt.Find("empty-title-probe")
		if !ok {
			t.Fatal("empty card title not found")
		}
		return cardRect, titleRect
	}

	histCard, histTitle := measure(func() {
		emptyCard().Label("empty-card-probe").Children(func() {
			kubaiEmptyIcon(kubai.History(), 48, style.Palette.Accent)
			titleText("会话历史", fsPage).Label("empty-title-probe")
			mutedText("已索引 1,039 个会话", style.FontFeatures("tnum"))
		})
	})
	schedCard, schedTitle := measure(func() {
		emptyCard().Label("empty-card-probe").Children(func() {
			kubaiEmptyIcon(kubai.CalendarDaysCheck(), 48, style.Palette.Accent)
			ui.Column().Style(style.Gap(6)).Children(func() {
				titleText("还没有定时任务", fsPage).Label("empty-title-probe")
			})
			pressable(accentButton("新建定时任务…"))
		})
	})

	if histCard != schedCard {
		t.Fatalf("empty cards differ in rect: history=%+v schedule=%+v", histCard, schedCard)
	}
	if histTitle.X != schedTitle.X || histTitle.Y != schedTitle.Y {
		t.Fatalf("empty card title anchor shifted: history=%+v schedule=%+v", histTitle, schedTitle)
	}
}

// TestNoKubaiAllPackageImport 禁止引入 kubai-icons/packages/mygo/all（全量表会使二进制增大 ~4 MB），并确认 vendored 目录未包含 all/。
func TestNoKubaiAllPackageImport(t *testing.T) {
	if _, err := os.Stat(filepath.Join("..", "..", "third_party", "kubai-icons", "all")); !os.IsNotExist(err) {
		t.Fatalf("third_party/kubai-icons/all must remain stripped to prevent ~4MB binary bloat (err=%v)", err)
	}
	fset := token.NewFileSet()
	for _, rel := range []string{"internal", "cmd", "plugins"} {
		root := filepath.Join("..", "..", rel)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
				return err
			}
			file, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range file.Imports {
				if strings.Contains(imp.Path.Value, "kubai-icons/packages/mygo/all") {
					t.Errorf("%s: importing kubai-icons all package is forbidden (~4MB binary bloat)", fset.Position(imp.Pos()))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
