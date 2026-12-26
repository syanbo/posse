package mobile

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoGlobalErrtext 手机服务按每个连接上报的 locale 翻译报错，不得使用依赖全局语言的 errtext.Current/Text/Message。
func TestNoGlobalErrtext(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob *.go: len=%d err=%v", len(files), err)
	}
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
			if !ok || id.Name != "errtext" {
				return true
			}
			switch sel.Sel.Name {
			case "Current", "Text", "Message":
				t.Errorf("%s: use conn.fail / errtext.TextIn(locale, ...) instead of global errtext.%s", fset.Position(sel.Pos()), sel.Sel.Name)
			}
			return true
		})
	}
}
