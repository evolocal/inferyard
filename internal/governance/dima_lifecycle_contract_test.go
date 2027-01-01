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

const dimahomeImportPath = "inferyard/internal/dimahome"

func validateDimaLifecycleFile(rel string, src []byte) []string {
	if strings.HasPrefix(rel, "internal/dimahome/") || rel == "internal/governance/dima_lifecycle_contract_test.go" {
		return nil
	}
	file, err := parseGoSource(rel, src)
	if err != nil {
		return []string{fmt.Sprintf("parse %s: %v", rel, err)}
	}
	imports := collectImports(file)
	usesDimahome := slices.Contains(imports, dimahomeImportPath)
	var errs []string

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.BasicLit:
			if node.Kind == token.STRING {
				if unq, err := strconv.Unquote(node.Value); err == nil && unq == "DIMCODE_HOME" {
					errs = append(errs, fmt.Sprintf("%s references DIMCODE_HOME directly; manage isolated dima homes exclusively via %s", rel, dimahomeImportPath))
				}
			}
		case *ast.CallExpr:
			if isExecCommandCall(node) && hasLiteralArgs(node, "daemon", "stop") {
				errs = append(errs, fmt.Sprintf("%s invokes `daemon stop` directly via os/exec; route isolated dima teardown through %s so surviving daemons are reaped before home removal", rel, dimahomeImportPath))
			}
		}
		return true
	})

	if (rel == "internal/agentbench/driver_dima.go" || rel == "internal/clientconnect/live_clients_test.go") && !usesDimahome {
		errs = append(errs, fmt.Sprintf("%s must import and use %s for isolated dima home lifecycle and orphan reaping", rel, dimahomeImportPath))
	}
	return errs
}

func isExecCommandCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Name != "exec" {
		return false
	}
	return sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext"
}

func hasLiteralArgs(call *ast.CallExpr, required ...string) bool {
	found := make(map[string]bool, len(required))
	for _, arg := range call.Args {
		lit, ok := arg.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			continue
		}
		if unq, err := strconv.Unquote(lit.Value); err == nil {
			found[unq] = true
		}
	}
	for _, req := range required {
		if !found[req] {
			return false
		}
	}
	return true
}

func TestDimaLifecycleSingleOwnerContract(t *testing.T) {
	root := repoRoot(t)
	files := collectRepoGoFiles(t, root)
	var allErrs []string
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		allErrs = append(allErrs, validateDimaLifecycleFile(rel, raw)...)
	}
	if len(allErrs) > 0 {
		t.Fatalf("dima isolated-home lifecycle contract violations:\n%s", strings.Join(allErrs, "\n"))
	}
}

func TestDimaLifecycleContractValidatorRejectsViolations(t *testing.T) {
	badEnvSrc := []byte(`package sample
import "os"
func setup() { _ = os.Setenv("DIMCODE_HOME", "/tmp/x") }
`)
	if errs := validateDimaLifecycleFile("internal/sample/bad_env.go", badEnvSrc); len(errs) == 0 {
		t.Fatal("expected validator to reject direct DIMCODE_HOME outside internal/dimahome")
	}

	badStopSrc := []byte(`package sample
import (
	"context"
	"os/exec"
)
func teardown(ctx context.Context, bin, home string) {
	_ = exec.CommandContext(ctx, bin, "--home", home, "daemon", "stop").Run()
}
`)
	if errs := validateDimaLifecycleFile("internal/sample/bad_stop.go", badStopSrc); len(errs) == 0 {
		t.Fatal("expected validator to reject open-coded exec.CommandContext(..., daemon, stop) outside internal/dimahome")
	}

	goodSrc := []byte(`package sample
import "inferyard/internal/dimahome"
func use() error {
	h, err := dimahome.Open("iy-d-")
	if err != nil {
		return err
	}
	return h.Close("dima", nil)
}
`)
	if errs := validateDimaLifecycleFile("internal/agentbench/driver_dima.go", goodSrc); len(errs) != 0 {
		t.Fatalf("expected clean dimahome caller to pass, got: %v", errs)
	}
}
