package governance

import (
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func validateStudioE2EPortIsolation(files map[string][]byte) []string {
	var errs []string
	var defaultPortParallelTests []string

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, rel := range names {
		file, err := parseGoSource(rel, files[rel])
		if err != nil {
			errs = append(errs, fmt.Sprintf("parse %s: %v", rel, err))
			continue
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !strings.HasPrefix(fn.Name.Name, "Test") {
				continue
			}
			isParallel := false
			usesDefaultPortFlow := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if isParallelCall(call) {
					isParallel = true
				}
				return true
			})
			if !isParallel {
				continue
			}
			zeroIntVars := collectZeroIntVars(fn.Body)
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CompositeLit:
					if isStandaloneStartRequestType(node.Type) && !hasNonZeroPortField(node, zeroIntVars) {
						errs = append(errs, fmt.Sprintf("%s:%s runs in parallel and builds StandaloneStartRequest without explicit non-zero Port (races on default port 48857)", rel, fn.Name.Name))
					}
				case *ast.CallExpr:
					if isZeroPortStandaloneHelperCall(node, zeroIntVars) {
						errs = append(errs, fmt.Sprintf("%s:%s runs in parallel and calls startStandaloneOrFail with zero Port (races on default port 48857)", rel, fn.Name.Name))
					}
					if isDefaultPortEngineCall(node) {
						usesDefaultPortFlow = true
					}
				}
				return true
			})
			if usesDefaultPortFlow {
				defaultPortParallelTests = append(defaultPortParallelTests, fmt.Sprintf("%s:%s", rel, fn.Name.Name))
			}
		}
	}

	if len(defaultPortParallelTests) > 1 {
		errs = append(errs, fmt.Sprintf("multiple parallel studio/tests/e2e tests auto-allocate default port 48857 concurrently: %s", strings.Join(defaultPortParallelTests, ", ")))
	}
	return errs
}

func isParallelCall(call *ast.CallExpr) bool {
	if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "allowParallel" {
		return true
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Parallel" {
		return true
	}
	return false
}

func isStandaloneStartRequestType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name == "StandaloneStartRequest"
	case *ast.SelectorExpr:
		return t.Sel.Name == "StandaloneStartRequest"
	default:
		return false
	}
}

func collectZeroIntVars(body *ast.BlockStmt) map[string]bool {
	zeros := make(map[string]bool)
	ast.Inspect(body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Name == "_" {
					continue
				}
				if i < len(node.Rhs) && isZeroIntExpr(node.Rhs[i], zeros) {
					zeros[id.Name] = true
				} else {
					delete(zeros, id.Name)
				}
			}
		case *ast.ValueSpec:
			for i, id := range node.Names {
				if id.Name == "_" {
					continue
				}
				if len(node.Values) == 0 || (i < len(node.Values) && isZeroIntExpr(node.Values[i], zeros)) {
					zeros[id.Name] = true
				}
			}
		}
		return true
	})
	return zeros
}

func isZeroIntExpr(expr ast.Expr, zeroVars map[string]bool) bool {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return false
		}
		v, err := strconv.ParseInt(e.Value, 0, 64)
		return err == nil && v == 0
	case *ast.Ident:
		return zeroVars[e.Name]
	case *ast.ParenExpr:
		return isZeroIntExpr(e.X, zeroVars)
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok && (id.Name == "int" || id.Name == "int64") && len(e.Args) == 1 {
			return isZeroIntExpr(e.Args[0], zeroVars)
		}
		return false
	default:
		return false
	}
}

func hasNonZeroPortField(lit *ast.CompositeLit, zeroVars map[string]bool) bool {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Port" {
			return !isZeroIntExpr(kv.Value, zeroVars)
		}
	}
	return false
}

func isZeroPortStandaloneHelperCall(call *ast.CallExpr, zeroVars map[string]bool) bool {
	id, ok := call.Fun.(*ast.Ident)
	if !ok || id.Name != "startStandaloneOrFail" || len(call.Args) < 5 {
		return false
	}
	return isZeroIntExpr(call.Args[4], zeroVars)
}

func isDefaultPortEngineCall(call *ast.CallExpr) bool {
	if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
		if sel.Sel.Name == "StartSweep" || sel.Sel.Name == "StartMatrix" {
			return true
		}
	}
	if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "runCLICmd" {
		hasEvalOrMatrix := false
		hasExplicitPort := false
		for _, arg := range call.Args {
			lit, ok := arg.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				continue
			}
			unq, err := strconv.Unquote(lit.Value)
			if err != nil {
				continue
			}
			if unq == "eval" || unq == "matrix" {
				hasEvalOrMatrix = true
			}
			if unq == "--port" {
				hasExplicitPort = true
			}
		}
		return hasEvalOrMatrix && !hasExplicitPort
	}
	return false
}

func TestStudioE2EPortIsolationContract(t *testing.T) {
	root := repoRoot(t)
	e2eDir := filepath.Join(root, "studio", "tests", "e2e")
	entries, err := os.ReadDir(e2eDir)
	if err != nil {
		t.Fatalf("read studio/tests/e2e: %v", err)
	}
	files := make(map[string][]byte)
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), "_test.go") {
			continue
		}
		rel := "studio/tests/e2e/" + ent.Name()
		raw, err := os.ReadFile(filepath.Join(e2eDir, ent.Name()))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		files[rel] = raw
	}
	if errs := validateStudioE2EPortIsolation(files); len(errs) > 0 {
		t.Fatalf("studio/tests/e2e parallel default-port contract violations:\n%s", strings.Join(errs, "\n"))
	}
}

func TestStudioE2EPortIsolationValidatorRejectsCollisions(t *testing.T) {
	badStandalone := map[string][]byte{
		"studio/tests/e2e/sample_test.go": []byte(`package e2e
import "testing"
func TestBadStandalone(t *testing.T) {
	allowParallel(t)
	_ = core.StandaloneStartRequest{Model: "m", Engine: "e", ContextSize: 2048}
}
`),
	}
	if errs := validateStudioE2EPortIsolation(badStandalone); len(errs) == 0 {
		t.Fatal("expected validator to reject parallel StandaloneStartRequest without Port")
	}

	badZeroPort := map[string][]byte{
		"studio/tests/e2e/zero_test.go": []byte(`package e2e
import "testing"
func TestBadZeroPort(t *testing.T) {
	allowParallel(t)
	port := 0
	_ = core.StandaloneStartRequest{Model: "m", Engine: "e", ContextSize: 2048, Port: port}
	_ = startStandaloneOrFail(t, svc, "m", "e", 0)
}
`),
	}
	if errs := validateStudioE2EPortIsolation(badZeroPort); len(errs) != 2 {
		t.Fatalf("expected validator to reject both zero-port struct field and helper call, got: %v", errs)
	}

	badDualDefault := map[string][]byte{
		"studio/tests/e2e/a_test.go": []byte(`package e2e
import "testing"
func TestEvalA(t *testing.T) {
	allowParallel(t)
	_, _, _, _ = runCLICmd(t, env, nil, "eval", "https://huggingface.co/o/m", "--yes")
}
func TestSweepB(t *testing.T) {
	allowParallel(t)
	_, _ = svc.StartSweep(ctx, req)
}
`),
	}
	if errs := validateStudioE2EPortIsolation(badDualDefault); len(errs) == 0 {
		t.Fatal("expected validator to reject multiple parallel default-port tests")
	}

	good := map[string][]byte{
		"studio/tests/e2e/good_test.go": []byte(`package e2e
import "testing"
func TestGoodStandalone(t *testing.T) {
	allowParallel(t)
	_ = core.StandaloneStartRequest{Model: "m", Engine: "e", ContextSize: 2048, Port: freePortInt(t)}
}
func TestGoodEvalSeq(t *testing.T) {
	_, _, _, _ = runCLICmd(t, env, nil, "eval", "https://huggingface.co/o/m", "--yes")
}
func TestGoodSweepParallel(t *testing.T) {
	allowParallel(t)
	_, _ = svc.StartSweep(ctx, req)
}
`),
	}
	if errs := validateStudioE2EPortIsolation(good); len(errs) != 0 {
		t.Fatalf("expected isolated E2E tests to pass, got: %v", errs)
	}
}
