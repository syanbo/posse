package app

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"posse/locales"
)

func TestEditorSizeOf(t *testing.T) {
	for _, c := range []struct {
		s    uiState
		want float32
	}{
		{uiState{}, defaultEditorFontSize},
		{uiState{FontSize: 16}, 15},
		{uiState{FontSize: 9}, minFontSize},
		{uiState{FontSize: 16, EditorFontSize: 12}, 12},
	} {
		if got := editorSizeOf(c.s); got != c.want {
			t.Errorf("editorSizeOf(%+v) = %g, want %g", c.s, got, c.want)
		}
	}
}

func TestFontStack(t *testing.T) {
	a := &app{}
	if got := a.termFont().Family; !strings.HasPrefix(got, "Geist Mono, JetBrainsMono Nerd Font Mono, Menlo, PingFang SC, ") {
		t.Errorf("default terminal font stack = %q", got)
	}
	if got := a.editorFont().Family; !strings.HasPrefix(got, "Geist Mono, JetBrainsMono Nerd Font Mono, JetBrains Mono, ") {
		t.Errorf("default editor font stack = %q", got)
	}
	a.termFamily = "JetBrains Mono"
	if got := a.termFont().Family; got != "JetBrains Mono, "+termFontFamily {
		t.Errorf("custom terminal font stack = %q", got)
	}
}

func TestDefaultTerminalFontGrid(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("PingFang SC fallback check targets macOS")
	}
	registerBundledFonts()
	a := &app{fontSize: defaultFontSize}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	term, err := terminal.New(terminal.Options{Conn: nopConn{done}, Font: a.termFont()})
	if err != nil {
		t.Skip("terminal unavailable:", err)
	}
	t.Cleanup(func() { term.Close() })
	tt := newTester(func() { terminal.View(term).Style(style.Grow(1)) }, 500, 180)
	tt.SetScale(2)
	const text = "abc 中文，。 123"
	term.Feed([]byte(text))
	tt.Frame()
	// 苹方成为主字体时，这个宽度只容得下 34 列。
	if cols, _ := term.Size(); cols < 50 {
		t.Fatalf("default terminal fits %d columns, want at least 50", cols)
	}
	if got := term.Text(); !strings.Contains(got, text) {
		t.Fatalf("mixed terminal text = %q, want %q", got, text)
	}
}

func TestFontRows(t *testing.T) {
	all := []ui.FontFamily{{Name: "Helvetica"}, {Name: "Menlo", Monospaced: true}, {Name: "Monaco", Monospaced: true}, {Name: "PingFang SC"}}
	labels := map[string]string{"PingFang SC": "苹方-简"}
	m := locales.In("zh-Hans")
	defaultLabel := m.FontsDefault(defaultTermFontName)
	rows := fontRows(m, all, labels, "", defaultLabel)
	var got []string
	for _, r := range rows {
		got = append(got, r.header+r.label)
	}
	want := []string{"默认（Geist Mono）", "等宽字体", "Menlo", "Monaco", "其他字体", "Helvetica", "苹方-简"}
	if !slices.Equal(got, want) {
		t.Fatalf("fontRows = %q", got)
	}
	// 中文名和原名都能搜，搜索时不列默认
	for _, q := range []string{"苹方", "pingfang"} {
		rows = fontRows(m, all, labels, q, defaultLabel)
		if len(rows) != 2 || rows[1].family != "PingFang SC" {
			t.Fatalf("fontRows(%s) = %v", q, rows)
		}
	}
	if got := nextFont(rows, 0, 1); got != 1 {
		t.Errorf("nextFont = %d, want 1", got)
	}
	rows = fontRows(m, all, labels, "", defaultLabel)
	if got := nextFont(rows, 4, -1); got != 3 {
		t.Errorf("nextFont up over header = %d, want 3", got)
	}
}

// 在列表里搜索后按回车选中第一个匹配的字体，按钮和终端用上它。
func TestFontPickerSearchEnter(t *testing.T) {
	a := previewApp(t)
	a.home = ""
	systemFonts.once.Do(func() {})
	systemFonts.mu.Lock()
	origList, origLabels, origDone := systemFonts.list, systemFonts.labels, systemFonts.done
	systemFonts.list, systemFonts.labels, systemFonts.done = []ui.FontFamily{{Name: "Helvetica"}, {Name: "Menlo", Monospaced: true}, {Name: "Monaco", Monospaced: true}}, nil, true
	systemFonts.mu.Unlock()
	t.Cleanup(func() {
		systemFonts.mu.Lock()
		systemFonts.list, systemFonts.labels, systemFonts.done = origList, origLabels, origDone
		systemFonts.mu.Unlock()
	})
	a.openSettingsRoute(settingsRouteTerminal)
	tt := newTester(a.settingsWindowView, settingsWindowWidth, settingsWindowHeight)
	tt.Frame()
	if err := tt.Click("终端字体"); err != nil {
		t.Fatal(err)
	}
	tt.Type("monaco")
	tt.Key(0, ui.KeyEnter)
	if a.termFamily != "Monaco" || a.state.TermFont != "Monaco" || a.termPick.open {
		t.Fatalf("termFamily = %q, open = %v", a.termFamily, a.termPick.open)
	}
	if err := tt.Click("终端字体"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("默认（Geist Mono）"); err != nil {
		t.Fatal(err)
	}
	if a.termFamily != "" || a.state.TermFont != "" || a.termPick.open {
		t.Fatalf("terminal font = %q, stored = %q, open = %v", a.termFamily, a.state.TermFont, a.termPick.open)
	}
}

func TestWeightsOf(t *testing.T) {
	for _, tc := range []struct {
		s          uiState
		weight, bd int
	}{
		{uiState{}, 400, 600},
		{uiState{TermWeight: 500}, 500, 700},
		{uiState{TermWeight: 700}, 700, 900},
		{uiState{TermWeight: 300}, 300, 600},
		{uiState{TermWeight: 500, TermBoldWeight: 600}, 500, 600},
	} {
		if w, b := weightsOf(tc.s.TermWeight, tc.s.TermBoldWeight); w != tc.weight || b != tc.bd {
			t.Errorf("weightsOf(%+v) = %d, %d; want %d, %d", tc.s, w, b, tc.weight, tc.bd)
		}
	}
}

func TestStepLineHeight(t *testing.T) {
	for _, tc := range []struct {
		h    float32
		d    int
		want float32
	}{
		{1, 1, 1.1}, {1.1, 1, 1.2}, {1, -1, 1}, {1.5, -1, 1.4}, {2, 1, 2}, {1.95, 1, 2},
	} {
		if got := stepLineHeight(tc.h, tc.d, 2); got != tc.want {
			t.Errorf("stepLineHeight(%g, %d) = %g, want %g", tc.h, tc.d, got, tc.want)
		}
	}
}

// 界面文字的字号、字重、图标的尺寸和圆角只用 style.go 里的那几档，写数字的会漏掉设置或对不上档。
// 视频上的播放键是单独的大图标，不算；Radius 中的 0 表示显式直角接缝，不算魔数。
func TestNoLiteralType(t *testing.T) {
	text := regexp.MustCompile(`FontSize\([0-9]|FontWeight\([0-9]|\b(Size|Weight)(: | = )[0-9]`)
	radiusNum := regexp.MustCompile(`^\d+(?:\.\d+)?$`)
	icon := regexp.MustCompile(`ui\.Icon\(.*FontSize\((sz\()?[0-9]|(iconButtonSized|quietIconButton)\(.*, [0-9]+, [0-9]+\)|` +
		`(agentTile|agentIcon|statusGlyph|posseLoader|hexSpinner)\([^)]*[ (][0-9]+[,)]`)
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob *.go: len=%d err=%v", len(files), err)
	}
	// 提取 .Radius(...) 的顶层逗号分隔实参，仅禁止非零纯数字字面量（允许 0、常量及 full(...)/size*0.26 等表达式）。
	hasLiteralRadius := func(line string) bool {
		for rest := line; ; {
			idx := strings.Index(rest, ".Radius(")
			if idx < 0 {
				return false
			}
			rest = rest[idx+len(".Radius("):]
			depth := 1
			argStart := 0
			for j := 0; j < len(rest) && depth > 0; j++ {
				switch rest[j] {
				case '(':
					depth++
				case ')':
					depth--
					if depth == 0 {
						arg := strings.TrimSpace(rest[argStart:j])
						if radiusNum.MatchString(arg) && arg != "0" {
							return true
						}
						rest = rest[j+1:]
					}
				case ',':
					if depth == 1 {
						arg := strings.TrimSpace(rest[argStart:j])
						if radiusNum.MatchString(arg) && arg != "0" {
							return true
						}
						argStart = j + 1
					}
				}
			}
			if depth > 0 {
				return false
			}
		}
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if (text.MatchString(line) && !strings.Contains(line, "ui.Icon(")) || hasLiteralRadius(line) || tupleType(line) ||
				(icon.MatchString(line) && !strings.Contains(line, "iconPlay")) {
				t.Errorf("%s:%d 写了数字的字号、字重、图标尺寸或圆角：%s", f, i+1, trimmed)
			}
		}
	}
}

func TestSetUIType(t *testing.T) {
	defer setUIType(0, 0, 0)
	setUIType(0, 0, 0)
	if fsSmall != 12 || fsBody != 14 || fsTitle != 16 || fsPage != 18 || fwBody != 400 || fwMedium != 500 || fwBold != 600 {
		t.Fatalf("默认 %v %v %v %v %d %d %d", fsSmall, fsBody, fsTitle, fsPage, fwBody, fwMedium, fwBold)
	}
	setUIType(30, 300, 700)
	if fsBody != maxUIFontSize || fwMedium != 500 {
		t.Fatalf("上限或中间字重不对：%v %d", fsBody, fwMedium)
	}
}

func TestBundledFontsRegistered(t *testing.T) {
	registerBundledFonts()
	totalBytes := len(geistRegularTTF) + len(geistMediumTTF) + len(geistSemiBoldTTF) +
		len(geistMonoRegularTTF) + len(geistMonoMediumTTF) + len(geistMonoSemiBoldTTF)
	if totalBytes == 0 || totalBytes > 1024*1024 {
		t.Fatalf("embedded font payload = %d bytes, want (0, 1 MiB]", totalBytes)
	}
	var foundGeist, foundMono bool
	var monoIsMonospaced bool
	for _, f := range ui.FontFamilies() {
		if f.Name == bundledUIFontName && f.Registered {
			foundGeist = true
		}
		if f.Name == bundledMonoFontName && f.Registered {
			foundMono = true
			monoIsMonospaced = f.Monospaced
		}
	}
	if !foundGeist {
		t.Fatalf("%q not found as registered font in ui.FontFamilies()", bundledUIFontName)
	}
	if !foundMono || !monoIsMonospaced {
		t.Fatalf("%q registered=%v monospaced=%v, want true/true", bundledMonoFontName, foundMono, monoIsMonospaced)
	}
}

func TestUIFontSwitch(t *testing.T) {
	defer setUIFont(uiFontChoiceGeist)
	setUIFont(uiFontChoiceGeist)
	lt, dt := posseThemePair()
	if lt.Font != defaultUIFontFamily || dt.Font != defaultUIFontFamily {
		t.Fatalf("default theme fonts = (%q, %q), want %q", lt.Font, dt.Font, defaultUIFontFamily)
	}
	setUIFont(uiFontChoiceSystem)
	lt, dt = posseThemePair()
	if lt.Font != "" || dt.Font != "" {
		t.Fatalf("system theme fonts = (%q, %q), want empty", lt.Font, dt.Font)
	}

	a := previewApp(t)
	a.home = ""
	a.openSettingsRoute(settingsRouteAppearance)
	tt := newTester(a.settingsWindowView, settingsWindowWidth, 1200)
	tt.Frame()
	if err := tt.Click("系统默认"); err != nil {
		t.Fatal(err)
	}
	if a.state.UIFont != uiFontChoiceSystem || uiFontFamily != "" {
		t.Fatalf("after clicking system: state=%q family=%q", a.state.UIFont, uiFontFamily)
	}
	if err := tt.Click("Geist（内置）"); err != nil {
		t.Fatal(err)
	}
	if a.state.UIFont != uiFontChoiceGeist || uiFontFamily != defaultUIFontFamily {
		t.Fatalf("after clicking Geist: state=%q family=%q", a.state.UIFont, uiFontFamily)
	}
}

func TestCompactIconsOpticalStroke(t *testing.T) {
	for name, ic := range map[string]*ui.SVG{
		"iconTerminal": iconTerminal,
		"iconBranch":   iconBranch,
		"iconGlobe":    iconGlobe,
		"iconSearch":   iconSearch,
		"iconFilter":   iconFilter,
		"iconPlus":     iconPlus,
	} {
		src := svgSource[ic]
		if !strings.Contains(src, `stroke-width="1.7"`) {
			t.Errorf("%s should use compact 1.7 stroke, got %s", name, src)
		}
	}
	for name, ic := range map[string]*ui.SVG{
		"iconFolder":   iconFolder,
		"iconFile":     iconFile,
		"iconFileCode": iconFileCode,
		"iconFileGit":  iconFileGit,
	} {
		src := svgSource[ic]
		if !strings.Contains(src, `stroke-width="1.5"`) {
			t.Errorf("%s should keep 1.5 stroke, got %s", name, src)
		}
	}
	if src := svgSource[iconFilterFilled]; !strings.Contains(src, `fill="currentColor"`) || !strings.Contains(src, `stroke-width="1.35"`) {
		t.Errorf("iconFilterFilled = %s", src)
	}
}

// 间距只用 spaceScale 里的几档；对齐算出来的值写成常量或表达式（treeIndent、groupTextIndent），不写数字。
func TestSpacingScale(t *testing.T) {
	call := regexp.MustCompile(`\.(Gap|Padding|Margin)\(([^()]*(?:\([^()]*\)[^()]*)*)\)`)
	num := regexp.MustCompile(`(?:^|[^\w.*])(\d+(?:\.\d+)?)\b`)
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob *.go: len=%d err=%v", len(files), err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			for _, m := range call.FindAllStringSubmatch(line, -1) {
				for _, n := range num.FindAllStringSubmatch(m[2], -1) {
					v, _ := strconv.ParseFloat(n[1], 32)
					if !slices.Contains(spaceScale, float32(v)) {
						t.Errorf("%s:%d 间距 %s 不在阶梯上：%s", f, i+1, n[1], m[0])
					}
				}
			}
		}
	}
}

// tupleType 认出 a.Font, a.Size = x, 12 这种一次给几个字段赋值、把数字赋给字号或字重的写法（常量声明不算）。
func tupleType(line string) bool {
	lhs, rhs, ok := strings.Cut(line, " = ")
	if !ok || !strings.Contains(lhs, ",") {
		return false
	}
	names, values := strings.Split(lhs, ","), strings.Split(rhs, ",")
	for i, n := range names {
		n = strings.TrimSpace(n)
		if i < len(values) && strings.Contains(n, ".") && (strings.HasSuffix(n, "Size") || strings.HasSuffix(n, "Weight")) {
			if v := strings.TrimSpace(values[i]); v != "" && v[0] >= '0' && v[0] <= '9' {
				return true
			}
		}
	}
	return false
}

// 颜色只在 style.go 里定义（主题、调色板、agent 品牌色），别处用名字；透明度变体只给动画调暗传进来的颜色用。
// 设备投屏物理机身渲染与项目图标对比度探测允许使用硬件/纯黑白 RGB 字面量。
func TestColorsInPalette(t *testing.T) {
	literal := regexp.MustCompile(`\b(?:ui|style|s)\.(Hex|RGBA|RGB)\(`)
	alpha := regexp.MustCompile(`\.Alpha\(`)
	rgbAllowed := map[string]bool{
		"plugin_surface.go":      true, // 投屏黑屏底色
		"plugin_surface_bar.go":  true, // 折叠屏舞台底色与发光层
		"plugin_surface_fold.go": true, // 折叠机硬件边框与转轴材质色
		"projicon.go":            true, // 纯黑白背景对比度探测
	}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob *.go: len=%d err=%v", len(files), err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "style.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//") {
				continue
			}
			if (literal.MatchString(line) && !rgbAllowed[f]) || (alpha.MatchString(line) && !strings.Contains(line, "color.Alpha(")) {
				t.Errorf("%s:%d 颜色要用 style.go 里的名字：%s", f, i+1, trimmed)
			}
		}
	}
}

// 投影、描边只经 style.go 的 elevCard、elevFloat、elevSheet，分隔线用 hline、vline，线宽是 hairline，
// 线的颜色是 line（主题的 Border 比它重，只给 mygo 自己的控件）。
func TestElevationAndLines(t *testing.T) {
	bad := regexp.MustCompile(`\b(Shadow|InsetShadow)\(|\b(Height|Width)\(1\)|\bBorder(Width)?\((1|[^)]*, 1)[,)]|\bt\.Border\b`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "style.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if bad.MatchString(line) {
				t.Errorf("%s:%d 投影、描边和分隔线要用 style.go 里的函数：%s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
