package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"posse/internal/files"

	"posse/locales"

	"github.com/egoist/mygo/ui"
)

// updateFlowApp 是有一份没保存的文件、新版本已就绪的窗口，只画设置里的更新卡片和未保存对话框。
func updateFlowApp(t *testing.T) (*app, *ui.Tester, *int) {
	relaunches := new(int)
	old := relaunchNow
	relaunchNow = func(*app, locales.Messages) { *relaunches++ }
	t.Cleanup(func() { relaunchNow = old })
	a := previewApp(t)
	// 不建 git 仓库：文件视图在后台跑的 git 会和临时目录的清理撞上
	root := t.TempDir()
	path := filepath.Join(root, "README.md")
	if err := os.WriteFile(path, []byte("# Posse\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d := &fileDoc{fileDocument: &fileDocument{path: path, started: true}}
	c, err := files.ReadFile(path)
	a.applyContent(d, c, err)
	a.files = map[string]*filesView{"w1": {wsID: "w1", root: root, tree: files.NewTree(root), docs: []*fileDoc{d}, cur: d}}
	d.ed.Insert("<!-- draft -->\n")
	if !d.isModified() {
		t.Fatal("doc not modified")
	}
	a.upd.phase, a.upd.version = updateReady, "0.9.0"
	tt := newTester(func() {
		a.updateCard("", a.upd.view())
		a.unsavedDialog()
	}, 900, 700)
	tt.Frame()
	return a, tt, relaunches
}

func click(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatalf("click %s: %v", label, err)
	}
	tt.Frame()
	tt.Frame()
}

func TestUpdateNoticeStaysCompactWithoutSidebar(t *testing.T) {
	a := previewApp(t)
	a.state.SidebarHidden = true
	a.upd.phase, a.upd.version = updateReady, "0.1.42"
	tt := newPreviewTesterSize(a, false, 1900, minWindowHeight)
	checkNotice := func() {
		t.Helper()
		for _, label := range []string{"Posse 0.1.42 已就绪", "更新时终端不会断开。", "重启更新", "更新内容", "关闭提示"} {
			r, ok := tt.Find(label)
			if !ok || r.X < navigationWidth() || r.X+r.W > navigationWidth()+sidebarMax() || r.Y+r.H > minWindowHeight-footHeight {
				t.Fatalf("%q outside the notice area: %v", label, r)
			}
		}
	}
	checkNotice()
	click(t, tt, "更新内容")
	if !a.settingsOpen() || a.settingsRoute() != settingsRouteAbout {
		t.Fatal("release notes did not open About")
	}
	// 停在「设置 → Posse 服务（关于）」时不重复显示底部就绪卡片
	if tt.HasText("Posse 0.1.42 已就绪") {
		t.Fatal("update notice should be hidden on Settings > About")
	}
	// 切到其他设置分类时仍紧凑显示在提示区，关掉后不再出现
	a.navigateSettings(settingsRouteGeneral)
	tt.Frame()
	checkNotice()
	click(t, tt, "关闭提示")
	if a.state.UpdateDismissed != a.upd.version || tt.HasText("Posse 0.1.42 已就绪") {
		t.Fatal("update notice still shown after dismissal")
	}
}

func TestManualUpdateInAboutSuppressesNotice(t *testing.T) {
	t.Run("manual ready while viewing about suppresses notice after leaving", func(t *testing.T) {
		a := previewApp(t)
		a.openAbout()
		a.runUpdateCheck(true, func() (string, error) { return "0.1.57", nil })
		tt := newPreviewTester(a, false)
		if a.state.UpdateDismissed != "0.1.57" {
			t.Fatalf("UpdateDismissed = %q, want 0.1.57", a.state.UpdateDismissed)
		}
		if a.state.UpdateCheckedAt.IsZero() {
			t.Fatal("UpdateCheckedAt should be stamped")
		}
		if tt.HasText("Posse 0.1.57 已就绪") {
			t.Fatal("update notice should stay hidden on Settings > About")
		}
		// 关掉设置窗口后也不再弹出底部卡片
		a.closeSettingsWindow()
		tt.Frame()
		if tt.HasText("Posse 0.1.57 已就绪") {
			t.Fatal("update notice shown after manual update finished in About")
		}
	})

	t.Run("manual check joins in-flight auto download and suppresses when finished in about", func(t *testing.T) {
		a := previewApp(t)
		started := make(chan struct{})
		release := make(chan struct{})
		done := make(chan struct{})
		go func() {
			a.runUpdateCheck(false, func() (string, error) {
				close(started)
				<-release
				return "0.1.57", nil
			})
			close(done)
		}()
		<-started
		// 模拟菜单「检查更新…」：打开「关于」并向在途检查发起手动检查
		a.openAbout()
		a.runUpdateCheck(true, func() (string, error) {
			t.Error("manual check should join in-flight download instead of starting another")
			return "", nil
		})
		close(release)
		<-done

		tt := newPreviewTester(a, false)
		if a.state.UpdateDismissed != "0.1.57" {
			t.Fatalf("UpdateDismissed = %q, want 0.1.57", a.state.UpdateDismissed)
		}
		if tt.HasText("Posse 0.1.57 已就绪") {
			t.Fatal("update notice should stay hidden while viewing About")
		}
		a.closeSettingsWindow()
		tt.Frame()
		if tt.HasText("Posse 0.1.57 已就绪") {
			t.Fatal("update notice shown after leaving About when menu joined auto download")
		}
	})

	t.Run("manual check joining auto download still notifies if user leaves about mid-download", func(t *testing.T) {
		a := previewApp(t)
		started := make(chan struct{})
		release := make(chan struct{})
		done := make(chan struct{})
		go func() {
			a.runUpdateCheck(false, func() (string, error) {
				close(started)
				<-release
				return "0.1.57", nil
			})
			close(done)
		}()
		<-started
		a.openAbout()
		a.runUpdateCheck(true, func() (string, error) { return "", nil })
		// 下载途中关闭或离开关于页
		a.closeSettingsWindow()
		close(release)
		<-done

		tt := newPreviewTester(a, false)
		if a.state.UpdateDismissed != "" {
			t.Fatalf("UpdateDismissed = %q, want empty", a.state.UpdateDismissed)
		}
		if !tt.HasText("Posse 0.1.57 已就绪") {
			t.Fatal("update notice missing when user left About during download")
		}
	})

	t.Run("auto check ready while viewing about hides on about but keeps notice after leaving", func(t *testing.T) {
		a := previewApp(t)
		a.openAbout()
		a.runUpdateCheck(false, func() (string, error) { return "0.1.57", nil })
		tt := newPreviewTester(a, false)
		if a.state.UpdateDismissed != "" {
			t.Fatalf("UpdateDismissed = %q, want empty for auto check", a.state.UpdateDismissed)
		}
		if tt.HasText("Posse 0.1.57 已就绪") {
			t.Fatal("update notice should stay hidden while viewing About")
		}
		a.closeSettingsWindow()
		tt.Frame()
		if !tt.HasText("Posse 0.1.57 已就绪") {
			t.Fatal("update notice should appear after leaving About for auto check")
		}
	})

	t.Run("stale out-of-order finishUpdateCheck callback is ignored", func(t *testing.T) {
		a := previewApp(t)
		a.openAbout()
		older := time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC)
		newer := older.Add(time.Minute)
		// 新回调先到达界面线程，旧回调迟到
		a.finishUpdateCheck(2, true, newer, "0.1.58")
		a.finishUpdateCheck(1, true, older, "0.1.57")
		if !a.state.UpdateCheckedAt.Equal(newer) {
			t.Fatalf("UpdateCheckedAt = %v, want %v", a.state.UpdateCheckedAt, newer)
		}
		if a.state.UpdateDismissed != "0.1.58" {
			t.Fatalf("UpdateDismissed = %q, want 0.1.58", a.state.UpdateDismissed)
		}
	})
}

// 换完包、重开前问未保存文件时点了取消：再点「重启更新」、存好文件后要接着重开，不能没反应。
func TestRestartAfterInstallCancelled(t *testing.T) {
	a, tt, relaunches := updateFlowApp(t)
	a.upd.installed = true // takeStaged 取走、installUpdate 换好包之后的状态
	// TODO(mygo 1.0): L reads ui.Current() itself in 1.0, where this call gave it a context taken elsewhere: call it while that window's view, handlers or effects run, or keep the context in a parameter of another type
	a.relaunch(L())
	tt.Frame()
	click(t, tt, "取消")
	if a.unsaved != nil || *relaunches != 0 {
		t.Fatal("cancel should stay")
	}
	click(t, tt, "重启更新")
	click(t, tt, "保存")
	pumpSaves(t, []*app{a}, func() bool { return *relaunches == 1 })
	if *relaunches != 1 {
		t.Fatalf("restart after the install relaunched %d times", *relaunches)
	}
}

// 未保存对话框里选「不保存」就往下走，不再问一遍。
func TestRestartDontSaveGoesOn(t *testing.T) {
	a, tt, _ := updateFlowApp(t)
	click(t, tt, "重启更新")
	if a.unsaved == nil {
		t.Fatal("no unsaved dialog")
	}
	click(t, tt, "不保存")
	if a.unsaved != nil {
		t.Fatal("asked again after choosing not to save")
	}
}
