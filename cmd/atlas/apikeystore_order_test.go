package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// #3245: main attaches the API key store, and loads persisted credentials,
// before it starts serving: a request served earlier would be refused a key
// the store holds. main is not callable from a test, so this checks the
// order of its source, not a running server.
func TestMainAttachesKeyStoreBeforeServing(t *testing.T) {
	t.Parallel()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatalf("parse main.go: %v", err)
	}
	var body *ast.BlockStmt
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == "main" {
			body = fn.Body
		}
	}
	if body == nil {
		t.Fatal("no func main in main.go")
	}
	calls := map[string][]token.Pos{}
	ast.Inspect(body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "srv" {
					calls[sel.Sel.Name] = append(calls[sel.Sel.Name], call.Pos())
				}
			}
		}
		return true
	})
	for _, attach := range []string{"AttachAPIKeyStore", "AttachCredstorePersistence"} {
		if len(calls[attach]) != 1 {
			t.Fatalf("main calls srv.%s %d times; want once", attach, len(calls[attach]))
		}
		for _, serve := range []string{"Run", "RunHTTP"} {
			if len(calls[serve]) == 0 {
				t.Fatalf("main never calls srv.%s", serve)
			}
			for _, pos := range calls[serve] {
				if calls[attach][0] >= pos {
					t.Errorf("srv.%s comes after srv.%s in main", attach, serve)
				}
			}
		}
	}
}
