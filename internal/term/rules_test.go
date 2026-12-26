package term

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestPTYNoBlockingFdOrSetsize PTY 主端交给 Go 轮询器管理，严禁调 .Fd() 或 pty.Setsize 把它切回阻塞模式。
func TestPTYNoBlockingFdOrSetsize(t *testing.T) {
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
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if sel.Sel.Name == "Fd" && len(call.Args) == 0 {
				t.Errorf("%s: calling .Fd() switches PTY master back to blocking mode; use SyscallConn", fset.Position(call.Pos()))
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "pty" && sel.Sel.Name == "Setsize" {
				t.Errorf("%s: pty.Setsize calls Fd() and breaks non-blocking PTY; use setPTYSize", fset.Position(call.Pos()))
			}
			return true
		})
	}
}

// TestEnvironStripsAgentAndToolVars 新终端必须剥离外层 agent、非交互工具和 Antigravity 环境变量。
func TestEnvironStripsAgentAndToolVars(t *testing.T) {
	dirty := map[string]string{
		"ORCA_SESSION":        "1",
		"CLAUDE_CODE_SESSION": "1",
		"CLAUDECODE":          "1",
		"ANTIGRAVITY_FOO":     "1",
		"AGY_CLI_BAR":         "1",
		"GROK_SESSION":        "1",
		"NO_COLOR":            "1",
		"FORCE_COLOR":         "0",
		"PAGER":               "cat",
		"GIT_EDITOR":          "true",
	}
	for k, v := range dirty {
		t.Setenv(k, v)
	}
	got := map[string]string{}
	for _, kv := range Environ(nil) {
		k, v, _ := strings.Cut(kv, "=")
		got[k] = v
	}
	for k := range dirty {
		if _, ok := got[k]; ok {
			t.Errorf("Environ did not strip %s", k)
		}
	}
	if got["FORCE_HYPERLINK"] != "1" || got["TERM_PROGRAM"] != "posse" {
		t.Errorf("Environ missing required terminal vars: FORCE_HYPERLINK=%q TERM_PROGRAM=%q", got["FORCE_HYPERLINK"], got["TERM_PROGRAM"])
	}
}
