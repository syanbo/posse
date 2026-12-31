package app

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/egoist/mygo/ui"
)

// newTester 是测试用的 Tester，界面固定中文：Tester 默认没有语言（取英文），也不随跑测试那台机器的系统语言变。
func newTester(view func(), width, height int) *ui.Tester {
	tt := ui.NewTester(view, float32(width), float32(height))
	tt.SetLocale("zh-Hans")
	return tt
}

// catalogKeys 读一张译文表里 Posse 自己的键（去掉 @ 开头的元数据和 mygo. 开头的覆盖）。
func catalogKeys(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "locales", name))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var keys []string
	for k := range m {
		if !strings.HasPrefix(k, "@") && !strings.HasPrefix(k, "mygo.") {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

// 中文表和英文表的键完全一致：mygo i18n check 缺译只给警告，运行时缺了的键退回英文。
func TestCatalogsSameKeys(t *testing.T) {
	en, zh := catalogKeys(t, "en.json"), catalogKeys(t, "zh-Hans.json")
	for _, k := range en {
		if _, ok := slices.BinarySearch(zh, k); !ok {
			t.Errorf("zh-Hans.json 缺 %s", k)
		}
	}
	for _, k := range zh {
		if _, ok := slices.BinarySearch(en, k); !ok {
			t.Errorf("zh-Hans.json 多了 %s（en.json 里没有）", k)
		}
	}
}

// goSources 是仓库里除生成文件、第三方代码以外的 Go 源文件（含测试）。
func goSources(t *testing.T) map[string][]byte {
	t.Helper()
	root := filepath.Join("..", "..")
	out := map[string][]byte{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "third_party", "mobile", "build", "node_modules", ".git", ".posse", ".mygo":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".go") && d.Name() != "catalog_gen.go" {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			out[p] = b
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// en.json 里没有代码用不到的键（用到的键不存在由编译保证）。common 开头的通用词先备好、各界面直接用，不查。
func TestCatalogKeysUsed(t *testing.T) {
	// 单趟扫描源码收集所有 `.Ident` 后紧跟 `(`/`,`/`}`/`\n` 的引用，避免对几千个键重复线性扫描整仓源码。
	used := make(map[string]struct{}, 4096)
	for _, b := range goSources(t) {
		for i := 0; i < len(b)-2; i++ {
			if b[i] != '.' {
				continue
			}
			c := b[i+1]
			if c < 'A' || c > 'Z' {
				continue
			}
			j := i + 2
			for j < len(b) && (b[j] >= 'a' && b[j] <= 'z' || b[j] >= 'A' && b[j] <= 'Z' || b[j] >= '0' && b[j] <= '9' || b[j] == '_') {
				j++
			}
			if j < len(b) && (b[j] == '(' || b[j] == ',' || b[j] == '}' || b[j] == '\n') {
				used[string(b[i:j])] = struct{}{}
			}
			i = j - 1
		}
	}
	for _, k := range catalogKeys(t, "en.json") {
		if strings.HasPrefix(k, "common") {
			continue
		}
		name := "." + strings.ToUpper(k[:1]) + k[1:]
		if _, ok := used[name]; !ok {
			t.Errorf("en.json 的 %s 没有代码用到", k)
		}
	}
}

// locales/catalog_gen.go 和两张表对得上：改了 JSON 要跑 go tool mygo generate（go build 不经 mygo）。
// 在临时目录里从头生成一份比较，不动仓库里的文件。
func TestCatalogGenerated(t *testing.T) {
	if testing.Short() {
		t.Skip("要调 go tool mygo")
	}
	root, _ := filepath.Abs(filepath.Join("..", ".."))
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "locales"), 0o755); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(root, "locales", "*.json"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "locales", filepath.Base(f)), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfg := `{"name": "Posse", "identifier": "com.dengbo.posse", "i18n": {"dir": "locales", "source": "en"}}`
	if err := os.WriteFile(filepath.Join(dir, "mygo.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module posse\n\ngo 1.27.4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "tool", "mygo", "generate", dir)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go tool mygo generate: %v\n%s", err, out)
	}
	want, err := os.ReadFile(filepath.Join(dir, "locales", "catalog_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "locales", "catalog_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Error("locales/catalog_gen.go 不是最新的：跑 go tool mygo generate")
	}
}

// 界面文字一律经 locales 的键，不许写中文字面量（注释和测试不算）。
// 全角标点也算：拿它拼的句子没有汉字，英文界面上照样露出中文标点（如 "HEAD（" + 分支 + "）"）。
func TestNoChineseLiterals(t *testing.T) {
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil && (hasHan(s) || hasFullwidthPunct(s)) {
					t.Errorf("界面文字要经 locales 的键：%s %s", fset.Position(lit.Pos()), lit.Value)
				}
			}
			return true
		})
	}
}

// hasFullwidthPunct 认中文句子里才用的全角标点；… 和弯引号英文也用，不算。
func hasFullwidthPunct(s string) bool {
	return strings.ContainsAny(s, "（）：，、「」。；！？《》【】　")
}

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// flatMessageFuncs 是可以调生成的平面函数（locales.SettingsTitle()，按 App 全局的语言）的函数：没有 Context 的菜单。
// 视图里一律用 L(c)，见 L 的注释。
var flatMessageFuncs = []string{"installMenu"}

func TestNoFlatMessages(t *testing.T) {
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			allowed := ok && slices.Contains(flatMessageFuncs, fn.Name.Name)
			ast.Inspect(decl, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "locales" && !allowed {
					switch sel.Sel.Name {
					case "In", "Messages", "Catalog":
					default:
						t.Errorf("%s: locales.%s 按 App 全局的语言取文字，视图里用 L(c).%s", fset.Position(sel.Pos()), sel.Sel.Name, sel.Sel.Name)
					}
				}
				return true
			})
		}
	}
}

// TestCatalogDescriptions 英文源表的每个 Posse 键都必须带 @<key>.description，供翻译和上下文核对。
func TestCatalogDescriptions(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "locales", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range catalogKeys(t, "en.json") {
		raw, ok := m["@"+k]
		if !ok {
			t.Errorf("locales/en.json missing @%s metadata", k)
			continue
		}
		var meta struct {
			Description string `json:"description"`
		}
		if err := json.Unmarshal(raw, &meta); err != nil || strings.TrimSpace(meta.Description) == "" {
			t.Errorf("locales/en.json @%s missing non-empty description", k)
		}
	}
}

// TestCatalogCurlyApostrophes 英文译文统一使用弯撇号 ’，不写直撇号 '。
func TestCatalogCurlyApostrophes(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "locales", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range catalogKeys(t, "en.json") {
		var s string
		if json.Unmarshal(m[k], &s) == nil && strings.Contains(s, "'") {
			t.Errorf("locales/en.json %s contains straight apostrophe '; use curly ’: %q", k, s)
		}
	}
}
