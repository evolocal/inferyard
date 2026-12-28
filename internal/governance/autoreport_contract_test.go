package governance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

func astBoolIdentTrue(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == "true"
}

func astBlockCreatesReport(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			switch fn.Sel.Name {
			case "CreateReport", "createReportDetailed", "autoReportCandidateRuns":
				found = true
				return false
			}
		case *ast.Ident:
			if fn.Name == "runWizardCommand" {
				for _, arg := range call.Args {
					ast.Inspect(arg, func(inner ast.Node) bool {
						if lit, ok := inner.(*ast.BasicLit); ok && lit.Value == `"report"` {
							found = true
							return false
						}
						return !found
					})
				}
			}
		}
		return !found
	})
	return found
}

func astStartCandidateRunsOwnsAutoReport(t *testing.T, root string) bool {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join(root, "studio", "internal", "core", "runs.go"), nil, 0)
	if err != nil {
		t.Fatalf("parse runs.go: %v", err)
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "StartCandidateRuns" || fn.Body == nil {
			continue
		}
		return astBlockCreatesReport(fn.Body)
	}
	return false
}

func TestAutoReportContractInvariant(t *testing.T) {
	root := repoRoot(t)
	coreOwnsAutoReport := astStartCandidateRunsOwnsAutoReport(t, root)
	fset := token.NewFileSet()
	err := filepath.WalkDir(filepath.Join(root, "studio", "internal"), func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return walkErr
		}
		file, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			createsReport := astBlockCreatesReport(fn.Body)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				typeName := ""
				switch typ := lit.Type.(type) {
				case *ast.Ident:
					typeName = typ.Name
				case *ast.SelectorExpr:
					typeName = typ.Sel.Name
				}
				if typeName != "CandidateRunsRequest" {
					return true
				}
				autoRep, extAutoRep := false, false
				for _, elt := range lit.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, ok := kv.Key.(*ast.Ident)
					if !ok {
						continue
					}
					if key.Name == "AutoReport" && astBoolIdentTrue(kv.Value) {
						autoRep = true
					}
					if key.Name == "ExternalAutoReport" && astBoolIdentTrue(kv.Value) {
						extAutoRep = true
					}
				}
				pos := fset.Position(lit.Pos())
				if autoRep && extAutoRep {
					t.Errorf("%s:%d sets both AutoReport and ExternalAutoReport on CandidateRunsRequest", rel, pos.Line)
				}
				if autoRep && !coreOwnsAutoReport && !createsReport {
					t.Errorf("%s:%d sets AutoReport: true without core auto-report ownership or caller report creation (swallows completion notification and drops studio.json)", rel, pos.Line)
				}
				if extAutoRep && !createsReport {
					t.Errorf("%s:%d sets ExternalAutoReport: true in %s without calling CreateReport/WizardExecute(\"report\")", rel, pos.Line, fn.Name.Name)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk studio/internal: %v", err)
	}
}
