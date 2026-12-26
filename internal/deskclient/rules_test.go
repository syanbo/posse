//go:build darwin

package deskclient

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestAutoreleasePoolOnlyInWithPool 守卫（SF-3）：所有 poolPush/poolPop 必须在锁定 OS 线程的 withPool 内调用。
func TestAutoreleasePoolOnlyInWithPool(t *testing.T) {
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	sawWithPool := 0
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
			if !ok || fn.Body == nil {
				continue
			}
			if fn.Name.Name == "withPool" {
				sawWithPool++
				var hasLock, hasUnlock bool
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					sel, ok := n.(*ast.SelectorExpr)
					if !ok {
						return true
					}
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == "runtime" {
						if sel.Sel.Name == "LockOSThread" {
							hasLock = true
						}
						if sel.Sel.Name == "UnlockOSThread" {
							hasUnlock = true
						}
					}
					return true
				})
				if !hasLock || !hasUnlock {
					t.Errorf("%s: withPool must call runtime.LockOSThread and runtime.UnlockOSThread", fset.Position(fn.Pos()))
				}
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if ok && (sel.Sel.Name == "poolPush" || sel.Sel.Name == "poolPop") {
					t.Errorf("%s: call %s only via withPool", fset.Position(call.Pos()), sel.Sel.Name)
				}
				return true
			})
		}
	}
	if sawWithPool < 2 {
		t.Fatalf("expected withPool in decoder_darwin.go and view_darwin.go, got %d", sawWithPool)
	}
}
