package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestUpdateDue(t *testing.T) {
	now := time.Now()
	cases := []struct {
		checked time.Time
		manual  bool
		want    bool
	}{
		{time.Time{}, false, true},
		{now.Add(-time.Hour), false, false},
		{now.Add(-time.Hour), true, true},
		{now.Add(-updateEvery), false, true},
	}
	for _, tc := range cases {
		u := selfUpdate{checkedAt: tc.checked}
		// TODO(mygo 1.0): due reads ui.Current() itself in 1.0, where this call gave it a context taken elsewhere: call it while that window's view, handlers or effects run, or keep the context in a parameter of another type
		if got := u.due(now); got != tc.want {
			t.Errorf("due(checked %v, manual %v) = %v, want %v", now.Sub(tc.checked), tc.manual, got, tc.want)
		}
	}
}

func TestInApplications(t *testing.T) {
	home, _ := os.UserHomeDir()
	for path, want := range map[string]bool{
		"/Applications/Posse.app":                        true,
		filepath.Join(home, "Applications", "Posse.app"): true,
		"/Applications Old/Posse.app":                    false,
		"/Users/x/posse/build/darwin-arm64/Posse.app":    false,
		"/Volumes/Posse/Posse.app":                       false,
	} {
		if got := inApplications(path); got != want {
			t.Errorf("inApplications(%q) = %v, want %v", path, got, want)
		}
	}
}

// 测试二进制不带更新地址，和 PosseDev、go build 的一样不显示更新。
func TestUpdateHiddenWithoutFeed(t *testing.T) {
	a := &app{exe: exeWatch{bundle: "/Applications/Posse.app"}}
	if reason, hidden := a.updateUnavailable(); !hidden || reason != "" {
		t.Fatalf("updateUnavailable() = %q, %v; want hidden", reason, hidden)
	}
}

// 从源码打的包是临时签名，读不出团队；发布证书签的包读得出 releaseTeam。
func TestSigningTeam(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got := signingTeam(exe); got != "" {
		t.Errorf("signingTeam(test binary) = %q, want empty (linker adhoc signature)", got)
	}
	if got := signingTeam("/nonexistent"); got != "" {
		t.Errorf("signingTeam(missing) = %q", got)
	}
	// 本机有发布证书签的包时顺便核对（只读）
	for _, p := range []string{"../../build/darwin-arm64/Posse.app/Contents/MacOS/Posse", "../../build/dev/PosseDev.app/Contents/MacOS/Posse"} {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if got := signingTeam(p); got != releaseTeam {
			t.Errorf("signingTeam(%s) = %q, want %q", p, got, releaseTeam)
		}
	}
}

// 更新说明按界面语言截取：中文去掉 English 小节，英文只取它，没写英文的旧版本整节照旧。
func TestLocalNotes(t *testing.T) {
	both := "- 分栏\n- 拖动\n\n### English\n\n- Split panes\n- Drag tabs"
	old := "- 分栏\n- 拖动"
	for _, c := range []struct{ notes, lang, want string }{
		{both, "zh-Hans", "- 分栏\n- 拖动"},
		{both, "zh", "- 分栏\n- 拖动"},
		{both, "en", "- Split panes\n- Drag tabs"},
		{both, "ja", "- Split panes\n- Drag tabs"},
		{old, "en", old},
		{old, "zh-Hans", old},
		// English 之后还有别的小节：中文里留着，英文不取
		{"- 甲\n### English\n- A\n### 已知问题\n- 乙", "zh-Hans", "- 甲\n### 已知问题\n- 乙"},
		{"- 甲\n### English\n- A\n### 已知问题\n- 乙", "en", "- A"},
		{"", "en", ""},
	} {
		if got := localNotes(c.notes, c.lang); got != c.want {
			t.Errorf("localNotes(%q, %s) = %q，要 %q", c.notes, c.lang, got, c.want)
		}
	}
}

func TestUpdateProgressDotMatrix(t *testing.T) {
	// 填充边缘平滑：前沿左侧满亮，右侧熄灭，100% 时末列满亮
	if got := dotProgressFill(0, 40, 0.5); got != 1 {
		t.Fatalf("dotProgressFill(0, 40, 0.5) = %v, want 1", got)
	}
	if got := dotProgressFill(39, 40, 0.5); got != 0 {
		t.Fatalf("dotProgressFill(39, 40, 0.5) = %v, want 0", got)
	}
	if got := dotProgressFill(39, 40, 1.0); got != 1 {
		t.Fatalf("dotProgressFill(39, 40, 1.0) = %v, want 1", got)
	}
	// 减少动态效果时星点静默且不定长波峰居中
	if got := dotProgressSparkle(5, 0.3, true); got != 0 {
		t.Fatalf("ReduceMotion sparkle = %v, want 0", got)
	}
	if center, edge := dotProgressWave(20, 41, 0, true), dotProgressWave(0, 41, 0, true); center <= edge {
		t.Fatalf("ReduceMotion wave center=%v edge=%v, want center > edge", center, edge)
	}

	// 空闲、检查中、下载中、就绪与安装中：按钮位置与点阵条几何全程不抖动
	a := previewApp(t)
	var cur updateView
	tt := newTester(func() {
		c := ui.Current()
		c.SetTheme(posseTheme(true))
		ui.Column().Style(s.Grow(1), s.Padding(16), s.Gap(12)).Children(func() {
			a.updateCard("", cur)
			ui.Text("after-card-marker").Style(s.FontSize(fsSmall))
		})
	}, 640, 420)

	cur = updateView{phase: updateIdle}
	tt.Frame()
	btnIdle, ok := tt.Find("检查更新")
	if !ok {
		t.Fatalf("idle state missing check button")
	}
	afterIdle, ok := tt.Find("after-card-marker")
	if !ok {
		t.Fatalf("missing after-card marker")
	}

	cur = updateView{phase: updateChecking, busy: true}
	tt.Frame()
	if !tt.HasText("正在检查更新…") {
		t.Fatalf("checking state missing heading, texts=%v", tt.Texts())
	}
	if btnCheck, ok := tt.Find("检查更新"); !ok || btnCheck != btnIdle {
		t.Fatalf("check button shifted in checking: got %+v want %+v", btnCheck, btnIdle)
	}
	if afterCheck, _ := tt.Find("after-card-marker"); afterCheck != afterIdle {
		t.Fatalf("card height shifted in checking: got %+v want %+v", afterCheck, afterIdle)
	}

	cur = updateView{phase: updateDownloading, busy: true, version: "0.9.0", percent: 68, done: 29_500_000, total: 43_400_000}
	tt.Frame()
	for _, want := range []string{"正在下载 0.9.0", "68%", "更新时终端不会断开。"} {
		if !tt.HasText(want) {
			t.Fatalf("downloading state missing %q, texts=%v", want, tt.Texts())
		}
	}
	if btnDown, _ := tt.Find("检查更新"); btnDown != btnIdle {
		t.Fatalf("check button shifted in downloading: got %+v want %+v", btnDown, btnIdle)
	}
	if barDown, ok := tt.Find("正在下载 0.9.0…68%"); !ok || barDown.H != updateDotMatrixHeight() {
		t.Fatalf("downloading progress bar rect = %+v (ok=%v), want height %v", barDown, ok, updateDotMatrixHeight())
	}
	if afterDown, _ := tt.Find("after-card-marker"); afterDown != afterIdle {
		t.Fatalf("card height shifted in downloading: got %+v want %+v", afterDown, afterIdle)
	}

	cur = updateView{phase: updateReady, version: "0.9.0"}
	tt.Frame()
	if btnReady, _ := tt.Find("检查更新"); btnReady != btnIdle {
		t.Fatalf("check button shifted in ready: got %+v want %+v", btnReady, btnIdle)
	}
	if afterReady, _ := tt.Find("after-card-marker"); afterReady != afterIdle {
		t.Fatalf("card height shifted in ready (without notes): got %+v want %+v", afterReady, afterIdle)
	}
}

func TestPreviewUpdateProgress(t *testing.T) {
	dir := os.Getenv("POSSE_PREVIEW_DIR")
	if dir == "" {
		t.Skip("POSSE_PREVIEW_DIR not set")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := previewApp(t)
	for _, dark := range []bool{true, false} {
		suffix := "light"
		if dark {
			suffix = "dark"
		}
		tt := newTester(func() {
			c := ui.Current()
			c.SetTheme(posseTheme(dark))
			// TODO(mygo 1.0): .Background(colors(c.Theme()).canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Style(s.Grow(1), s.Background(colors(c.Theme()).canvas), s.Padding(20), s.Gap(16)).Children(func() {
				a.updateCard("", updateView{phase: updateIdle})
				a.updateCard("", updateView{phase: updateChecking, busy: true})
				a.updateCard("", updateView{phase: updateDownloading, busy: true, version: "0.9.0", percent: 78, done: 34_200_000, total: 43_800_000})
				a.updateCard("", updateView{phase: updateReady, version: "0.9.0"})
			})
		}, 640, 740)
		tt.SetScale(2)
		tt.Frame()
		saveTestPNG(t, filepath.Join(dir, "update-progress-"+suffix+".png"), tt)
	}
}
