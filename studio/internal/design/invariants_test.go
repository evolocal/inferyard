package design

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

var pagesHexLiteralRE = regexp.MustCompile(`#[0-9a-fA-F]{3}\b|#[0-9a-fA-F]{6}\b|#[0-9a-fA-F]{8}\b`)

func TestSpaceAndControlTokenInvariants(t *testing.T) {
	th := &ui.Theme{Spacing: 4, FontSize: 13}
	sp := SpaceTokensFor(th)

	scaleVals := map[string]float32{
		"Zero": sp.Scale.Zero, "S1": sp.Scale.S1, "S2": sp.Scale.S2, "S3": sp.Scale.S3,
		"S4": sp.Scale.S4, "S5": sp.Scale.S5, "S6": sp.Scale.S6, "S7": sp.Scale.S7,
		"S8": sp.Scale.S8, "S9": sp.Scale.S9, "S10": sp.Scale.S10, "S12": sp.Scale.S12,
	}
	for name, val := range scaleVals {
		if !isMultipleOf4(float64(val)) {
			t.Errorf("Space.Scale.%s = %v is not a multiple of 4px", name, val)
		}
	}

	relVals := map[string]float32{
		"Atomic": sp.Rel.Atomic, "Tight": sp.Rel.Tight, "Group": sp.Rel.Group,
		"Section": sp.Rel.Section, "Chapter": sp.Rel.Chapter,
	}
	for name, val := range relVals {
		if val <= 0 || !isMultipleOf4(float64(val)) {
			t.Errorf("Space.Rel.%s = %v must be positive multiple of 4px", name, val)
		}
	}
	if !(sp.Rel.Atomic < sp.Rel.Tight && sp.Rel.Tight < sp.Rel.Group && sp.Rel.Group < sp.Rel.Section && sp.Rel.Section < sp.Rel.Chapter) {
		t.Fatalf("Space.Rel not strictly monotonic: %+v", sp.Rel)
	}

	insetVals := map[string]float32{
		"Page": sp.Inset.Page, "Surface": sp.Inset.Surface, "NestedX": sp.Inset.NestedX, "NestedY": sp.Inset.NestedY,
		"ControlLargeX": sp.Inset.ControlLargeX, "ControlX": sp.Inset.ControlX, "ControlCompact": sp.Inset.ControlCompact, "ControlY": sp.Inset.ControlY,
		"MicroX": sp.Inset.MicroX, "MicroY": sp.Inset.MicroY, "Empty": sp.Inset.Empty,
	}
	for name, val := range insetVals {
		if val <= 0 || !isMultipleOf4(float64(val)) {
			t.Errorf("Space.Inset.%s = %v must be positive multiple of 4px", name, val)
		}
	}
	in := sp.Inset
	if !(in.Page >= in.Surface && in.Surface >= in.NestedX && in.NestedX >= in.NestedY && in.NestedY >= in.ControlY) {
		t.Errorf("Space.Inset container hierarchy violated: %+v", in)
	}
	if !(in.ControlLargeX >= in.ControlX && in.ControlX >= in.ControlCompact && in.ControlCompact >= in.ControlY) {
		t.Errorf("Space.Inset control hierarchy violated: %+v", in)
	}
	if !(in.MicroX >= in.MicroY) {
		t.Errorf("Space.Inset micro hierarchy violated: %+v", in)
	}

	ctrl := ControlTokensFor(th)
	for name, val := range map[string]float32{"XS": ctrl.XS, "SM": ctrl.SM, "MD": ctrl.MD, "LG": ctrl.LG} {
		if val <= 0 || !isMultipleOf4(float64(val)) {
			t.Errorf("Control.%s = %v must be positive multiple of 4px", name, val)
		}
	}
	if !(ctrl.XS < ctrl.SM && ctrl.SM < ctrl.MD && ctrl.MD < ctrl.LG) {
		t.Fatalf("Control heights not strictly monotonic: %+v", ctrl)
	}

	typ := TypeTokensFor(th)
	if !(typ.MetricLarge > typ.PageTitle && typ.PageTitle > typ.Metric && typ.Metric > typ.HeaderTitle) {
		t.Errorf("TypeTokens heading/metric hierarchy violated: %+v", typ)
	}
	if typ.HeaderTitle != typ.CardTitle || !(typ.CardTitle > typ.Body && typ.Body > typ.Caption && typ.Caption > typ.ShellLabel && typ.ShellLabel > typ.ShellDetail && typ.ShellDetail > 0) {
		t.Errorf("TypeTokens body/shell hierarchy violated: %+v", typ)
	}

	rad, _, _ := SurfaceTokensFor(th)
	if !(rad.Control < rad.Surface && rad.Surface < rad.Modal) {
		t.Errorf("Radius concentric scale violated: %+v", rad)
	}
	if rad.Inset < 4 {
		t.Errorf("Radius.Inset = %v, want >= 4", rad.Inset)
	}
}

func exprContainsDurationLiteral(expr ast.Expr) bool {
	found := false
	ast.Inspect(expr, func(n ast.Node) bool {
		if found {
			return false
		}
		bin, ok := n.(*ast.BinaryExpr)
		if !ok || bin.Op != token.MUL {
			return true
		}
		isTimeUnit := func(e ast.Expr) bool {
			sel, ok := e.(*ast.SelectorExpr)
			if !ok {
				return false
			}
			pkg, ok := sel.X.(*ast.Ident)
			return ok && pkg.Name == "time" && (sel.Sel.Name == "Millisecond" || sel.Sel.Name == "Second")
		}
		if isTimeUnit(bin.X) || isTimeUnit(bin.Y) {
			found = true
			return false
		}
		return true
	})
	return found
}

func auditPagesDesignTokensDir(pagesDir string) ([]string, error) {
	allowedHexFiles := map[string]bool{
		"report_detail.go":          true,
		"ui_codeblock_highlight.go": true,
		"ui_primitives.go":          true,
	}

	var violations []string
	err := filepath.WalkDir(pagesDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if shouldSkipDesignAuditDir(pagesDir, path, d) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		relPath, relErr := filepath.Rel(pagesDir, path)
		if relErr != nil {
			return relErr
		}
		rel := filepath.ToSlash(relPath)
		fset := token.NewFileSet()
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", rel, parseErr)
		}
		var stack []ast.Node
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return false
			}
			stack = append(stack, n)
			switch node := n.(type) {
			case *ast.BasicLit:
				inSampleWidth := false
				if len(stack) >= 2 {
					if call, ok := stack[len(stack)-2].(*ast.CallExpr); ok {
						if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "tabularSampleWidth" {
							inSampleWidth = true
						}
					}
				}
				if node.Kind == token.STRING && !allowedHexFiles[rel] && !inSampleWidth && pagesHexLiteralRE.MatchString(node.Value) {
					violations = append(violations, fmt.Sprintf("%s:%d: raw hex color literal %s", rel, fset.Position(node.Pos()).Line, node.Value))
				}
			case *ast.CompositeLit:
				sel, ok := node.Type.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				pkg, ok := sel.X.(*ast.Ident)
				if !ok || pkg.Name != "ui" || sel.Sel.Name != "Animation" {
					return true
				}
				for _, elt := range node.Elts {
					kv, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "Duration" && exprContainsDurationLiteral(kv.Value) {
						violations = append(violations, fmt.Sprintf("%s:%d: hardcoded ui.Animation.Duration literal", rel, fset.Position(kv.Pos()).Line))
					}
				}
			}
			return true
		})
		return nil
	})
	return violations, err
}

func TestPagesAvoidRawHexColorsAndHardcodedAnimationDurations(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	pagesDir := filepath.Join(filepath.Dir(thisFile), "..", "pages")
	violations, err := auditPagesDesignTokensDir(pagesDir)
	if err != nil {
		t.Fatalf("audit pages dir: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("Studio page design token violations (%d):\n%s", len(violations), strings.Join(violations, "\n"))
	}
}

func TestDesignWalkDirAuditsCatchNestedSubdirViolations(t *testing.T) {
	writeFile := func(path, src string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("spacing_guardrail_catches_nested_subdir", func(t *testing.T) {
		root := t.TempDir()
		badSrc := "package subpkg\nfunc bad(s any) {\n\t_ = s.Gap(6)\n}\n"
		writeFile(filepath.Join(root, "pages", "subpkg", "bad.go"), badSrc)
		writeFile(filepath.Join(root, "pages", "testdata", "ignored.go"), badSrc)
		writeFile(filepath.Join(root, "pages", "brand_icons", "ignored.go"), badSrc)
		writeFile(filepath.Join(root, "pages", "fonts", "ignored.go"), badSrc)
		writeFile(filepath.Join(root, "pages", ".hidden", "ignored.go"), badSrc)

		violations, err := auditSpacingGuardrailDir(root, "pages", true)
		if err != nil {
			t.Fatalf("auditSpacingGuardrailDir: %v", err)
		}
		if len(violations) != 1 || !strings.Contains(violations[0], "pages/subpkg/bad.go") {
			t.Fatalf("expected single violation in pages/subpkg/bad.go, got: %v", violations)
		}
	})

	t.Run("pages_tokens_audit_catches_nested_subdir", func(t *testing.T) {
		root := t.TempDir()
		badSrc := "package subpkg\nimport \"time\"\nfunc bad() {\n\t_ = \"#f0a\"\n\t_ = \"#ff00aa\"\n\t_ = \"#ff00aa80\"\n\t_ = ui.Animation{Duration: 250 * time.Millisecond}\n}\n"
		writeFile(filepath.Join(root, "subpkg", "bad.go"), badSrc)
		writeFile(filepath.Join(root, "testdata", "ignored.go"), badSrc)
		writeFile(filepath.Join(root, "brand_icons", "ignored.go"), badSrc)
		writeFile(filepath.Join(root, "fonts", "ignored.go"), badSrc)
		writeFile(filepath.Join(root, ".hidden", "ignored.go"), badSrc)

		violations, err := auditPagesDesignTokensDir(root)
		if err != nil {
			t.Fatalf("auditPagesDesignTokensDir: %v", err)
		}
		if len(violations) != 4 || !strings.Contains(violations[0], "subpkg/bad.go") || !strings.Contains(violations[3], "subpkg/bad.go") {
			t.Fatalf("expected 4 violations in subpkg/bad.go, got: %v", violations)
		}
	})
}
