package eval

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// #3369 — an evaluator that queries the pool itself runs without a tenant and
// records "no data". Outside the helper and the registry, the package's code
// neither imports pgxpool nor reaches into a pool field; it reads through
// tenantDB or through a store that sets the tenant.
func TestEvaluatorsDoNotTouchThePool(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "tenant.go" || file == "evaluator.go" {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range f.Imports {
			if path, _ := strconv.Unquote(imp.Path.Value); path == "github.com/jackc/pgx/v5/pgxpool" {
				t.Errorf("%s imports pgxpool: give the evaluator a tenantDB (tenant.go) instead", file)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "pool" {
				t.Errorf("%s: reaches into a pool field: query through tenantDB.scanRow instead", fset.Position(sel.Pos()))
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no evaluator files checked")
	}
}
