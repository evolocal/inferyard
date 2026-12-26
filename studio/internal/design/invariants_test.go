package design

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

var pagesHexLiteralRE = regexp.MustCompile(`#[0-9a-fA-F]{6}\b`)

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

func TestPagesAvoidRawHexColorsAndHardcodedAnimationDurations(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	pagesDir := filepath.Join(filepath.Dir(thisFile), "..", "pages")
	entries, err := os.ReadDir(pagesDir)
	if err != nil {
		t.Fatalf("read pages dir: %v", err)
	}

	allowedHexFiles := map[string]bool{
		"report_detail.go":          true,
		"ui_codeblock_highlight.go": true,
		"ui_primitives.go":          true,
	}

	var violations []string
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
			continue
		}
		full := filepath.Join(pagesDir, ent.Name())
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, full, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", ent.Name(), err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.BasicLit:
				if node.Kind == token.STRING && !allowedHexFiles[ent.Name()] && pagesHexLiteralRE.MatchString(node.Value) {
					violations = append(violations, fmt.Sprintf("%s:%d: raw hex color literal %s", ent.Name(), fset.Position(node.Pos()).Line, node.Value))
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
						violations = append(violations, fmt.Sprintf("%s:%d: hardcoded ui.Animation.Duration literal", ent.Name(), fset.Position(kv.Pos()).Line))
					}
				}
			}
			return true
		})
	}
	if len(violations) > 0 {
		t.Fatalf("Studio page design token violations (%d):\n%s", len(violations), strings.Join(violations, "\n"))
	}
}
