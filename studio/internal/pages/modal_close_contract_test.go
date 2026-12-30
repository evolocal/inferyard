package pages

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func shouldSkipPagesAuditDir(rootDir, path string, d fs.DirEntry) bool {
	if !d.IsDir() || path == rootDir {
		return false
	}
	name := d.Name()
	return strings.HasPrefix(name, ".") || name == "testdata" || name == "brand_icons" || name == "fonts"
}

func auditOnClickOpenMutationsDir(rootDir string) ([]string, error) {
	fset := token.NewFileSet()
	var violations []string
	err := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if shouldSkipPagesAuditDir(rootDir, path, d) {
			return filepath.SkipDir
		}
		name := d.Name()
		if d.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		relPath, relErr := filepath.Rel(rootDir, path)
		if relErr != nil {
			return relErr
		}
		rel := filepath.ToSlash(relPath)
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", rel, parseErr)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			violations = append(violations, checkFuncOnClickOpenMutations(rel, fset, fn.Body)...)
		}
		return nil
	})
	return violations, err
}

func TestOnClickOpenMutationNotifiesUI(t *testing.T) {
	violations, err := auditOnClickOpenMutationsDir(".")
	if err != nil {
		t.Fatalf("audit pages: %v", err)
	}
	for _, v := range violations {
		t.Error(v)
	}
}

func TestOnClickOpenMutationAuditCatchesNestedSubdir(t *testing.T) {
	root := t.TempDir()
	badSrc := `package subpkg
func broken(btn any, st *struct{ modalOpen bool }) {
	btn.OnClick(func() {
		st.modalOpen = false
	})
}
`
	for _, rel := range []string{
		filepath.Join("subpkg", "bad.go"),
		filepath.Join("testdata", "ignored.go"),
		filepath.Join("brand_icons", "ignored.go"),
		filepath.Join("fonts", "ignored.go"),
		filepath.Join(".hidden", "ignored.go"),
	} {
		dst := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte(badSrc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	violations, err := auditOnClickOpenMutationsDir(root)
	if err != nil {
		t.Fatalf("auditOnClickOpenMutationsDir: %v", err)
	}
	if len(violations) != 1 || !strings.Contains(violations[0], "subpkg/bad.go") {
		t.Fatalf("expected single violation in subpkg/bad.go, got: %v", violations)
	}
}

func checkFuncOnClickOpenMutations(rel string, fset *token.FileSet, body *ast.BlockStmt) []string {
	var violations []string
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
			violations = append(violations, fmt.Sprintf("%s:%d: OnClick handler mutates %q without notifying UI (wrap with s.withNotify / s.flagClick or call openSig.Set)", rel, pos.Line, field))
		}
		return true
	})
	return violations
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
