package gitx

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

// TestForcePushRequiresLeaseAndIncludes 强制推送只允许 --force-with-lease 搭配 --force-if-includes，禁裸 --force/-f。
func TestForcePushRequiresLeaseAndIncludes(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "push.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var hasLease, hasIncludes bool
	ast.Inspect(file, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		s, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		switch s {
		case "--force", "-f":
			t.Errorf("%s: bare %s forbidden in push.go; use --force-with-lease --force-if-includes", fset.Position(lit.Pos()), s)
		case "--force-with-lease":
			hasLease = true
		case "--force-if-includes":
			hasIncludes = true
		}
		return true
	})
	if !hasLease || !hasIncludes {
		t.Errorf("push.go must pair --force-with-lease (got %v) with --force-if-includes (got %v)", hasLease, hasIncludes)
	}
}
