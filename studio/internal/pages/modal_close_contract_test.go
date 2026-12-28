package pages

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOnClickOpenMutationNotifiesUI(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir pages: %v", err)
	}
	fset := token.NewFileSet()
	for _, de := range entries {
		name := de.Name()
		if de.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Clean(name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			checkFuncOnClickOpenMutations(t, fset, fn.Body)
		}
	}
}

func checkFuncOnClickOpenMutations(t *testing.T, fset *token.FileSet, body *ast.BlockStmt) {
	t.Helper()
	localClosures := map[string]*ast.FuncLit{}
	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			return true
		}
		for i, lhs := range assign.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok {
				continue
			}
			if fl, ok := assign.Rhs[i].(*ast.FuncLit); ok {
				localClosures[id.Name] = fl
			}
		}
		return true
	})

	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "OnClick" {
			return true
		}
		var handler *ast.FuncLit
		switch arg := call.Args[0].(type) {
		case *ast.FuncLit:
			handler = arg
		case *ast.Ident:
			handler = localClosures[arg.Name]
		}
		if handler == nil || handler.Body == nil {
			return true
		}
		if field, mutated := findOpenFieldMutation(handler.Body); mutated && !handlerNotifiesUI(handler.Body) {
			pos := fset.Position(call.Pos())
			t.Errorf("%s:%d: OnClick handler mutates %q without notifying UI (wrap with s.withNotify / s.flagClick or call openSig.Set)", pos.Filename, pos.Line, field)
		}
		return true
	})
}

func findOpenFieldMutation(body *ast.BlockStmt) (string, bool) {
	var found string
	ast.Inspect(body, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		assign, ok := n.(*ast.AssignStmt)
		if !ok {
			return true
		}
		for _, lhs := range assign.Lhs {
			sel, ok := lhs.(*ast.SelectorExpr)
			if !ok {
				continue
			}
			field := sel.Sel.Name
			if field == "open" || strings.HasSuffix(field, "Open") {
				found = field
				return false
			}
		}
		return true
	})
	return found, found != ""
}

func handlerNotifiesUI(body *ast.BlockStmt) bool {
	notifies := false
	ast.Inspect(body, func(n ast.Node) bool {
		if notifies {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			if fun.Name == "notifyActiveView" || fun.Name == "notifyClick" {
				notifies = true
				return false
			}
		case *ast.SelectorExpr:
			name := fun.Sel.Name
			if name == "notify" || name == "Set" || name == "bumpUIRev" || name == "withNotify" || name == "flagClick" || name == "navigateTo" {
				notifies = true
				return false
			}
		}
		return true
	})
	return notifies
}
