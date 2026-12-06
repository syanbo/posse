package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStoreTransactionsAreSelfContained 静态校验 store 包事务边界：
// 1. Store 方法与入参结构不接受外部回调闭包（仅保留纯内存格式化的 ClaimInput.Render）；
// 2. s.withTx 与 s.db.Begin 事务块内禁止重入 s.db/s.readDB、禁止调 Store 自身查库方法、禁止执行 os/net/exec/syscall I/O。
func TestStoreTransactionsAreSelfContained(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		t.Fatal("no store source files parsed")
	}

	forbiddenIOPkgs := map[string]bool{
		"os":      true,
		"net":     true,
		"exec":    true,
		"syscall": true,
	}

	checkTxBlock := func(recvName string, body *ast.BlockStmt) {
		ast.Inspect(body, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			pos := fset.Position(sel.Pos())
			loc := filepath.Base(pos.Filename)
			if recvName != "" && id.Name == recvName {
				switch sel.Sel.Name {
				case "Self":
					// 纯原子指针读取，无锁无库依赖
				default:
					t.Errorf("%s:%d: store receiver access %s.%s inside transaction block risks single-connection self-deadlock",
						loc, pos.Line, recvName, sel.Sel.Name)
				}
			}
			if forbiddenIOPkgs[id.Name] {
				t.Errorf("%s:%d: blocking package call %s.%s inside transaction block", loc, pos.Line, id.Name, sel.Sel.Name)
			}
			return true
		})
	}

	for _, f := range files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.TYPE {
					continue
				}
				for _, spec := range d.Specs {
					ts, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					st, ok := ts.Type.(*ast.StructType)
					if !ok || st.Fields == nil {
						continue
					}
					for _, fld := range st.Fields.List {
						isFunc := false
						switch ft := fld.Type.(type) {
						case *ast.FuncType:
							isFunc = true
						case *ast.Ident:
							if ft.Name == "RenderContext" {
								isFunc = true
							}
						}
						if !isFunc {
							continue
						}
						for _, fn := range fld.Names {
							if ts.Name.Name == "ClaimInput" && fn.Name == "Render" {
								continue
							}
							pos := fset.Position(fn.Pos())
							t.Errorf("%s:%d: struct %s.%s holds callback function; pass precomputed value snapshot instead",
								filepath.Base(pos.Filename), pos.Line, ts.Name.Name, fn.Name)
						}
					}
				}
			case *ast.FuncDecl:
				recvName := storeRecvName(d)
				if recvName != "" && d.Name.IsExported() && d.Type.Params != nil {
					for _, p := range d.Type.Params.List {
						if _, ok := p.Type.(*ast.FuncType); ok {
							pos := fset.Position(p.Pos())
							t.Errorf("%s:%d: exported Store.%s accepts func callback; pass data snapshot instead",
								filepath.Base(pos.Filename), pos.Line, d.Name.Name)
						}
					}
				}
				if d.Body == nil {
					continue
				}
				// 检查 s.withTx(func(tx *sql.Tx) error { ... })
				ast.Inspect(d.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "withTx" || len(call.Args) != 1 {
						return true
					}
					if lit, ok := call.Args[0].(*ast.FuncLit); ok && lit.Body != nil {
						checkTxBlock(recvName, lit.Body)
					}
					return true
				})
				// 检查直接使用 s.db.Begin / BeginTx 的方法体后续语句
				if recvName != "" {
					for i, stmt := range d.Body.List {
						if containsBeginCall(stmt, recvName) {
							rest := &ast.BlockStmt{List: d.Body.List[i+1:]}
							checkTxBlock(recvName, rest)
							break
						}
					}
				}
			}
		}
	}
}

func storeRecvName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
	if !ok {
		return ""
	}
	id, ok := star.X.(*ast.Ident)
	if !ok || id.Name != "Store" || len(fn.Recv.List[0].Names) == 0 {
		return ""
	}
	return fn.Recv.List[0].Names[0].Name
}

func containsBeginCall(stmt ast.Stmt, recvName string) bool {
	found := false
	ast.Inspect(stmt, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Begin" && sel.Sel.Name != "BeginTx") {
			return true
		}
		dbSel, ok := sel.X.(*ast.SelectorExpr)
		if !ok || dbSel.Sel.Name != "db" {
			return true
		}
		if id, ok := dbSel.X.(*ast.Ident); ok && id.Name == recvName {
			found = true
			return false
		}
		return true
	})
	return found
}
