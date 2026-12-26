package plugin

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoUIHexOrScannerInPlugin 插件颜色解析须用不 panic 的 ParseColor，RPC 读行禁 bufio.Scanner（64 KiB 上限）。
func TestNoUIHexOrScannerInPlugin(t *testing.T) {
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
			if !ok {
				return true
			}
			if id.Name == "ui" && sel.Sel.Name == "Hex" {
				t.Errorf("%s: use non-panicking ParseColor instead of ui.Hex in plugin package", fset.Position(sel.Pos()))
			}
			if f == "proto.go" && id.Name == "bufio" && sel.Sel.Name == "NewScanner" {
				t.Errorf("%s: avoid bufio.NewScanner in proto.go (64 KiB token limit); use readLineLimited", fset.Position(sel.Pos()))
			}
			return true
		})
	}
}
