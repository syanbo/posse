package app

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNoNativeSidebarOrMenu 禁止使用 mygo 的原生 Sidebar/Menu/ContextMenu，统一用自绘控件。
func TestNoNativeSidebarOrMenu(t *testing.T) {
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
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok || id.Name != "ui" {
				return true
			}
			switch sel.Sel.Name {
			case "Sidebar", "Menu", "ContextMenu":
				t.Errorf("%s: use Posse navRowAt/menuButton/contextMenu instead of ui.%s", fset.Position(sel.Pos()), sel.Sel.Name)
			}
			return true
		})
	}
}

// TestNoHardcodedShortcuts 窗口级带 Cmd 修饰键的快捷键须经 keymap.go 登记和查询，界面字面量不写死 ⌘。
func TestNoHardcodedShortcuts(t *testing.T) {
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
			if f != "keymap.go" && f != "menu.go" {
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if s, err := strconv.Unquote(lit.Value); err == nil && strings.Contains(s, "⌘") {
						t.Errorf("%s: hardcoded shortcut glyph %s; format via keymap.go", fset.Position(lit.Pos()), lit.Value)
					}
				}
			}
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Shortcut" || len(call.Args) < 2 {
				return true
			}
			// 菜单项展示用的 m.Item(...).Shortcut(...) 不算窗口事件拦截
			if inner, ok := sel.X.(*ast.CallExpr); ok {
				if isel, ok := inner.Fun.(*ast.SelectorExpr); ok && (isel.Sel.Name == "Item" || isel.Sel.Name == "Icon" || isel.Sel.Name == "Disabled" || isel.Sel.Name == "Checked") {
					return true
				}
			}
			if exprMentionsIdent(call.Args[0], "Cmd") {
				t.Errorf("%s: hardcoded Cmd shortcut; register in keymap.go and check via pressed/pressedIn", fset.Position(call.Pos()))
			}
			return true
		})
	}
}

func exprMentionsIdent(e ast.Expr, name string) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == name {
			found = true
			return false
		}
		return true
	})
	return found
}

// TestNoClockFormatLiterals 界面钟点必须走 locales 的 ::jm / ::jms，不写死 24 小时制。
func TestNoClockFormatLiterals(t *testing.T) {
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
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Format" {
				return true
			}
			if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil && strings.Contains(s, "15:04") {
					t.Errorf("%s: hardcoded 24h clock format %s; use locales ::jm/::jms via L(c)", fset.Position(call.Pos()), lit.Value)
				}
			}
			return true
		})
	}
	for _, name := range []string{"en.json", "zh-Hans.json"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "locales", name))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		for k, raw := range m {
			if strings.HasPrefix(k, "@") {
				continue
			}
			var s string
			if json.Unmarshal(raw, &s) == nil && strings.Contains(s, "::Hm") {
				t.Errorf("locales/%s %s uses ::Hm; use ::jm or ::jms so 12/24h setting works", name, k)
			}
		}
	}
}

// TestNoFSNotify macOS 下 fsnotify 基于 kqueue 会按文件占满 fd，仓内不引入它。
func TestNoFSNotify(t *testing.T) {
	fset := token.NewFileSet()
	root := filepath.Join("..", "..", "internal")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		file, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			if strings.Contains(imp.Path.Value, "fsnotify") {
				t.Errorf("%s: fsnotify is forbidden (kqueue fd limit on macOS)", fset.Position(imp.Pos()))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestUseNewTester 界面测试一律用 newTester 固定中文与 24 小时制，避免受本机系统语言影响。
func TestUseNewTester(t *testing.T) {
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*_test.go")
	for _, f := range files {
		if f == "l10n_test.go" {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "ui" && sel.Sel.Name == "NewTester" {
				t.Errorf("%s: use newTester instead of ui.NewTester", fset.Position(sel.Pos()))
			}
			return true
		})
	}
}

// TestNoIconsInResourcesDir 图标素材放在 design/，不放进打包资源目录 resources/。
func TestNoIconsInResourcesDir(t *testing.T) {
	dir := filepath.Join("..", "..", "resources")
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return
	}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext == ".icns" || ext == ".icon" || strings.Contains(strings.ToLower(d.Name()), "icon") && ext == ".png" {
			t.Errorf("%s: app icon assets must live in design/, not resources/", p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestChangelogsHaveEnglishSection 双端更新日志最新版本节须同时包含中文条目和 ### English 小节。
func TestChangelogsHaveEnglishSection(t *testing.T) {
	for _, rel := range []string{"CHANGELOG.md", filepath.Join("mobile", "CHANGELOG.md")} {
		b, err := os.ReadFile(filepath.Join("..", "..", rel))
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		first := strings.Index(text, "\n## ")
		if first < 0 {
			t.Fatalf("%s: missing version section", rel)
		}
		sec := text[first+1:]
		if next := strings.Index(sec[4:], "\n## "); next >= 0 {
			sec = sec[:next+4]
		}
		if !strings.Contains(sec, "\n### English\n") {
			t.Errorf("%s: latest version section is missing '### English'", rel)
		}
	}
}
