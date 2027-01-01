package governance

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStrataPolystrataSharedErrorCopyNeutrality(t *testing.T) {
	root := repoRoot(t)
	sharedKeys := []string{
		"err.local.data_dir_polystrata_only",
		"err.polystrata.backend_unsupported",
		"err.polystrata.config_invalid",
		"err.polystrata.config_missing",
		"err.polystrata.config_model_missing",
		"err.polystrata.context_mismatch",
		"err.polystrata.model_not_loaded",
		"err.polystrata.model_unsupported",
		"err.polystrata.platform_unsupported",
		"err.polystrata.runtime_invalid",
		"err.polystrata.service_unverified",
		"err.polystrata.status_invalid",
	}
	for _, locale := range []string{"en.json", "zh-Hans.json"} {
		p := filepath.Join(root, "studio", "internal", "l10n", "locales", "errors_engines", locale)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", locale, err)
		}
		var msgs map[string]string
		if err := json.Unmarshal(raw, &msgs); err != nil {
			t.Fatalf("parse %s: %v", locale, err)
		}
		for _, key := range sharedKeys {
			text, ok := msgs[key]
			if !ok {
				t.Errorf("%s missing shared error key %q", locale, key)
				continue
			}
			low := strings.ToLower(text)
			if strings.Contains(low, "polystrata") && !strings.Contains(strings.ReplaceAll(low, "polystrata", ""), "strata") {
				t.Errorf("%s %q blames PolyStrata alone for a shared Strata/PolyStrata error: %q", locale, key, text)
			}
		}
	}
}

func TestStrataPackPresentationIsFamilyAware(t *testing.T) {
	root := repoRoot(t)
	pagesDir := filepath.Join(root, "studio", "internal", "pages")
	entries, err := os.ReadDir(pagesDir)
	if err != nil {
		t.Fatalf("read pages dir: %v", err)
	}
	fset := token.NewFileSet()
	sawModelLabel := false
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
			continue
		}
		full := filepath.Join(pagesDir, ent.Name())
		file, parseErr := parser.ParseFile(fset, full, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", ent.Name(), parseErr)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ModelFormatLabel" && len(call.Args) == 1 {
					if argSel, ok := call.Args[0].(*ast.SelectorExpr); ok && argSel.Sel.Name == "Format" {
						pos := fset.Position(call.Pos())
						t.Errorf("%s:%d calls ModelFormatLabel(%s.Format); use family-aware core.ModelAssetFormatLabel so Strata packs are not mislabeled as PolyStrata", ent.Name(), pos.Line, exprName(argSel.X))
					}
				}
			}
			if fn, ok := n.(*ast.FuncDecl); ok && fn.Name.Name == "modelLabel" {
				sawModelLabel = true
				hasPackFamily := false
				ast.Inspect(fn.Body, func(sub ast.Node) bool {
					if sel, ok := sub.(*ast.SelectorExpr); ok && sel.Sel.Name == "PackFamily" {
						hasPackFamily = true
					}
					return true
				})
				if !hasPackFamily {
					t.Errorf("%s: modelLabel must inspect ModelAsset.PackFamily instead of labeling all strata_pack models as PolyStrata", ent.Name())
				}
			}
			return true
		})
	}
	if !sawModelLabel {
		t.Fatal("modelLabel function not found in studio/internal/pages")
	}
}

func TestStrataAndPolystrataDownloadGuardsDoNotCrossBlock(t *testing.T) {
	root := repoRoot(t)
	checkFunc := func(relPath, funcName string, inspectFn func(fn *ast.FuncDecl, fset *token.FileSet)) {
		t.Helper()
		fset := token.NewFileSet()
		full := filepath.Join(root, filepath.FromSlash(relPath))
		file, err := parser.ParseFile(fset, full, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", relPath, err)
		}
		found := false
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == funcName {
				found = true
				inspectFn(fn, fset)
			}
		}
		if !found {
			t.Fatalf("%s missing function %s", relPath, funcName)
		}
	}

	checkFunc("studio/internal/pages/downloads.go", "isEngineFamilyDownloading", func(fn *ast.FuncDecl, _ *token.FileSet) {
		hasStrataKind := false
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && (sel.Sel.Name == "ManagedStrataInstallMode" || sel.Sel.Name == "StrataFamily") {
				hasStrataKind = true
			}
			if lit, ok := n.(*ast.BasicLit); ok && lit.Value == `"strata"` {
				hasStrataKind = true
			}
			return true
		})
		if !hasStrataKind {
			t.Error("isEngineFamilyDownloading checks polystrata tasks but omits strata managed setup tasks")
		}
	})

	assertNoCrossFamilyOr := func(relPath, funcName string) {
		checkFunc(relPath, funcName, func(fn *ast.FuncDecl, fset *token.FileSet) {
			strataAliases := map[string]bool{"ManagedStrataInstallMode": true, `"strata"`: true}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				asgn, ok := n.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for i, rhs := range asgn.Rhs {
					if i < len(asgn.Lhs) && (exprMentionsToken(rhs, "ManagedStrataInstallMode") || exprMentionsToken(rhs, `"strata"`)) {
						if id, ok := asgn.Lhs[i].(*ast.Ident); ok {
							strataAliases[id.Name] = true
						}
					}
				}
				return true
			})
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				bin, ok := n.(*ast.BinaryExpr)
				if !ok || bin.Op != token.LOR {
					return true
				}
				hasPoly := exprMentionsToken(bin, `"polystrata"`)
				hasStrata := false
				for tok := range strataAliases {
					if exprMentionsToken(bin, tok) {
						hasStrata = true
						break
					}
				}
				if hasPoly && hasStrata {
					pos := fset.Position(bin.Pos())
					t.Errorf("%s:%d in %s couples polystrata and strata in the same || predicate, causing cross-family install blocking", relPath, pos.Line, funcName)
					return false
				}
				return true
			})
		})
	}
	assertNoCrossFamilyOr("studio/internal/pages/downloads.go", "startLocalEngineDownload")
	assertNoCrossFamilyOr("studio/internal/pages/models.go", "downloadRetryActive")
}

func TestStrataExternalInstallationUsesReadableDisplayName(t *testing.T) {
	root := repoRoot(t)
	fset := token.NewFileSet()
	full := filepath.Join(root, "studio", "internal", "core", "registry.go")
	file, err := parser.ParseFile(fset, full, nil, 0)
	if err != nil {
		t.Fatalf("parse registry.go: %v", err)
	}
	checked := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "installationEntries" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			ifStmt, ok := n.(*ast.IfStmt)
			if !ok || !exprMentionsToken(ifStmt.Cond, `"polystrata"`) {
				return true
			}
			checked = true
			if !exprMentionsToken(ifStmt.Cond, `"strata"`) && !exprMentionsToken(ifStmt.Cond, "StrataFamily") && !exprMentionsToken(ifStmt.Cond, "SupportsRuntimeConfig") {
				pos := fset.Position(ifStmt.Pos())
				t.Errorf("studio/internal/core/registry.go:%d formats display names for polystrata but omits strata external installations (falling back to raw filename like strata-python.json)", pos.Line)
			}
			return true
		})
	}
	if !checked {
		t.Fatal("installationEntries polystrata display-name guard not found in registry.go")
	}
}

func exprName(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return "model"
}

func exprMentionsToken(root ast.Node, want string) bool {
	found := false
	ast.Inspect(root, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.BasicLit:
			if v.Value == want {
				found = true
			}
		case *ast.Ident:
			if v.Name == want {
				found = true
			}
		case *ast.SelectorExpr:
			if v.Sel.Name == want {
				found = true
			}
		}
		return !found
	})
	return found
}
