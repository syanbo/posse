package errtext

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// hanAllowed 是 internal/app 以外允许写中文字面量的地方：都不是界面文字。
// sub 为空时整个文件都允许，否则只允许含 sub 的字面量。
var hanAllowed = []struct{ file, sub, why string }{
	{"internal/errtext/zh.go", "", "中文译文表本身"},
	{"internal/namer/title.go", "", "会话标题的中文类型词：界面是中文时标题照它写，英文界面也认这些写法"},
	{"internal/agent/manual.go", "", "生成的 zsh 集成脚本里的注释，给读脚本的人看"},
	{"internal/skills/posse.go", "name: posse-rename", "posse-rename 技能的说明，写给 agent，里面是会话标题的格式"},
	{"internal/skills/posse.go", "posse task", "posse-tasks 技能的说明，写给 agent，含中文派单触发词"},
	{"internal/cli/cli.go", "MMDD｜类型｜摘要", "posse session title 的用法里的标题格式"},
	{"internal/cli/session.go", "MMDD｜类型｜摘要", "posse session title 的用法里的标题格式"},
	{"internal/history/history.go", "", "SQL 里的注释"},
	{"internal/deviceui/stability.go", "", "匹配中文系统与 App 界面加载中提示词，非 Posse 界面文字"},
	{"plugins/ios/cmd/posse-plugin-ios/fill_sim.go", "", "匹配中文系统下 iOS 原生编辑菜单与剪贴板授权按钮文案（粘贴 / 允许粘贴），非 Posse 界面文字"},
	{"plugins/ios/internal/iossim/alert_common.go", "", "匹配中文系统下 iOS 原生弹窗与权限按钮文案，非 Posse 界面文字"},
}

// 常驻进程、CLI 和各内部包不产出中文界面文字：报错和说明写英文源文本，界面一侧经本包或 locales 翻译。
// internal/app 由它自己的 TestNoChineseLiterals 管。
func TestNoChineseOutsideApp(t *testing.T) {
	fset := token.NewFileSet()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, top := range []string{"internal", "cmd", "plugins"} {
		topPath := filepath.Join(root, top)
		if _, err := os.Stat(topPath); err != nil {
			continue
		}
		filepath.WalkDir(topPath, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if rel == "internal/app" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil || !hasHan(s) || hanOK(rel, s) {
					return true
				}
				pos := fset.Position(lit.Pos())
				t.Errorf("%s:%d: Chinese text outside internal/app; write the English source and translate it in errtext or locales: %.60s", rel, pos.Line, s)
				return true
			})
			return nil
		})
	}
}

func hanOK(file, s string) bool {
	for _, a := range hanAllowed {
		if a.file == file && (a.sub == "" || strings.Contains(s, a.sub)) {
			return true
		}
	}
	return false
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestLangOf(t *testing.T) {
	for tag, want := range map[string]Lang{"": ZH, "zh-Hans": ZH, "zh-Hans-CN": ZH, "zh_CN": ZH, "zh": ZH, "en": EN, "en-US": EN, "ja": EN} {
		if got := LangOf(tag); got != want {
			t.Errorf("LangOf(%q) = %q, want %q", tag, got, want)
		}
	}
}

func TestParseLanguages(t *testing.T) {
	for in, want := range map[string]string{
		"(\n    \"zh-Hans-CN\",\n    en\n)\n": "zh-Hans-CN,en",
		"(\n    en\n)\n":                      "en",
		"(\n)\n":                              "",
	} {
		if got := strings.Join(parseLanguages(in), ","); got != want {
			t.Errorf("parseLanguages(%q) = %q, want %q", in, got, want)
		}
	}
}

// 和窗口一样取第一个有译文的语言：日语在前、中文在后时是中文。
func TestPickLang(t *testing.T) {
	for in, want := range map[string]Lang{"": ZH, "ja,zh-Hans": ZH, "ja,en-US,zh-Hans": EN, "ja,fr": EN, "en": EN, "zh-Hant-TW": ZH} {
		var tags []string
		if in != "" {
			tags = strings.Split(in, ",")
		}
		if got := pickLang(tags); got != want {
			t.Errorf("pickLang(%q) = %q, want %q", in, got, want)
		}
	}
}
