package design

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func assertNonNegativeMultipleOf4(t *testing.T, name string, val float32) {
	t.Helper()
	f := float64(val)
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		t.Errorf("%s = %v, want non-negative finite value", name, val)
		return
	}
	if !isMultipleOf4(f) {
		t.Errorf("%s = %v, want integer multiple of 4px", name, val)
	}
}

func isMultipleOf4(v float64) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return false
	}
	rem := math.Mod(math.Abs(v), 4.0)
	return rem < 1e-6 || math.Abs(rem-4.0) < 1e-6
}

func TestGestaltSpaceTokensStrict4pxAndHierarchy(t *testing.T) {
	th := &ui.Theme{Spacing: 4, FontSize: 13}
	ApplyPalette(th, PaletteForAccent(AccentCobalt, false))

	var tok Tokens
	var metricsBySize [3]TactileButtonMetrics
	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		c.SetTheme(th)
		tok = TokensOf()
		metricsBySize[0] = TactileButtonMetricsFor(SizeSM)
		metricsBySize[1] = TactileButtonMetricsFor(SizeMD)
		metricsBySize[2] = TactileButtonMetricsFor(SizeLG)
	}, 320, 120, ui.TesterOptions{})
	tt.Frame()

	scaleChecks := []struct {
		name string
		got  float32
		want float32
	}{
		{"Space.Scale.Zero", tok.Space.Scale.Zero, 0},
		{"Space.Scale.S1", tok.Space.Scale.S1, 4},
		{"Space.Scale.S2", tok.Space.Scale.S2, 8},
		{"Space.Scale.S3", tok.Space.Scale.S3, 12},
		{"Space.Scale.S4", tok.Space.Scale.S4, 16},
		{"Space.Scale.S5", tok.Space.Scale.S5, 20},
		{"Space.Scale.S6", tok.Space.Scale.S6, 24},
		{"Space.Scale.S7", tok.Space.Scale.S7, 28},
		{"Space.Scale.S8", tok.Space.Scale.S8, 32},
		{"Space.Scale.S9", tok.Space.Scale.S9, 36},
		{"Space.Scale.S10", tok.Space.Scale.S10, 40},
		{"Space.Scale.S12", tok.Space.Scale.S12, 48},
		{"Space.Rel.Atomic", tok.Space.Rel.Atomic, 4},
		{"Space.Rel.Tight", tok.Space.Rel.Tight, 8},
		{"Space.Rel.Group", tok.Space.Rel.Group, 12},
		{"Space.Rel.Section", tok.Space.Rel.Section, 16},
		{"Space.Rel.Chapter", tok.Space.Rel.Chapter, 24},
		{"Space.Inset.Page", tok.Space.Inset.Page, 24},
		{"Space.Inset.Surface", tok.Space.Inset.Surface, 16},
		{"Space.Inset.NestedX", tok.Space.Inset.NestedX, 12},
		{"Space.Inset.NestedY", tok.Space.Inset.NestedY, 8},
		{"Space.Inset.ControlLargeX", tok.Space.Inset.ControlLargeX, 16},
		{"Space.Inset.ControlX", tok.Space.Inset.ControlX, 12},
		{"Space.Inset.ControlCompact", tok.Space.Inset.ControlCompact, 8},
		{"Space.Inset.ControlY", tok.Space.Inset.ControlY, 4},
		{"Space.Inset.MicroX", tok.Space.Inset.MicroX, 8},
		{"Space.Inset.MicroY", tok.Space.Inset.MicroY, 4},
		{"Space.Inset.Empty", tok.Space.Inset.Empty, 32},
		{"Card.Padding", tok.Card.Padding, 16},
		{"Card.PaddingX", tok.Card.PaddingX, 16},
		{"Card.PaddingY", tok.Card.PaddingY, 16},
		{"Card.EmptyPadding", tok.Card.EmptyPadding, 32},
		{"Metric.PaddingX", tok.Metric.PaddingX, 16},
		{"Metric.PaddingY", tok.Metric.PaddingY, 12},
		{"Metric.Gap", tok.Metric.Gap, 4},
	}
	for _, tc := range scaleChecks {
		assertNonNegativeMultipleOf4(t, tc.name, tc.got)
		if tc.got != tc.want {
			t.Errorf("%s = %v, want %v", tc.name, tc.got, tc.want)
		}
	}

	// Gestalt Proximity: strictly monotonic spacing across relationship tiers.
	rel := tok.Space.Rel
	if !(rel.Atomic < rel.Tight && rel.Tight < rel.Group && rel.Group < rel.Section && rel.Section < rel.Chapter) {
		t.Fatalf("Gestalt Proximity violated: Atomic=%v Tight=%v Group=%v Section=%v Chapter=%v",
			rel.Atomic, rel.Tight, rel.Group, rel.Section, rel.Chapter)
	}

	// Gestalt Common Region: nesting insets strictly tighten with depth and never invert against inner group gaps.
	in := tok.Space.Inset
	if !(in.Page > in.Surface && in.Surface > in.NestedX && in.NestedX > in.NestedY && in.NestedY > in.ControlY) {
		t.Fatalf("Gestalt Common Region nesting violated: Page=%v Surface=%v NestedX=%v NestedY=%v ControlY=%v",
			in.Page, in.Surface, in.NestedX, in.NestedY, in.ControlY)
	}
	if in.Surface < rel.Group {
		t.Fatalf("Common Region inversion: Inset.Surface (%v) must be >= Rel.Group (%v)", in.Surface, rel.Group)
	}
	if !(in.ControlLargeX > in.ControlX && in.ControlX > in.ControlCompact && in.ControlCompact >= in.ControlY) {
		t.Fatalf("Control inset hierarchy violated: LargeX=%v X=%v Compact=%v Y=%v",
			in.ControlLargeX, in.ControlX, in.ControlCompact, in.ControlY)
	}
	if !(in.MicroX > in.MicroY) {
		t.Fatalf("Micro inset hierarchy violated: MicroX=%v must be > MicroY=%v", in.MicroX, in.MicroY)
	}

	// Tactile button spacing metrics for SM / MD / LG.
	btnExpected := []struct {
		label                             string
		got                               TactileButtonMetrics
		padX, iconPadX, iconGap, arrowGap float32
	}{
		{"SizeSM", metricsBySize[0], 8, 8, 4, 4},
		{"SizeMD", metricsBySize[1], 12, 8, 4, 4},
		{"SizeLG", metricsBySize[2], 16, 12, 8, 4},
	}
	for _, tc := range btnExpected {
		assertNonNegativeMultipleOf4(t, tc.label+".PaddingX", tc.got.PaddingX)
		assertNonNegativeMultipleOf4(t, tc.label+".IconPaddingX", tc.got.IconPaddingX)
		assertNonNegativeMultipleOf4(t, tc.label+".IconGap", tc.got.IconGap)
		assertNonNegativeMultipleOf4(t, tc.label+".ArrowGap", tc.got.ArrowGap)
		if tc.got.PaddingX != tc.padX || tc.got.IconPaddingX != tc.iconPadX || tc.got.IconGap != tc.iconGap || tc.got.ArrowGap != tc.arrowGap {
			t.Errorf("%s spacing = (padX=%v iconPadX=%v iconGap=%v arrowGap=%v), want (%v %v %v %v)",
				tc.label, tc.got.PaddingX, tc.got.IconPaddingX, tc.got.IconGap, tc.got.ArrowGap,
				tc.padX, tc.iconPadX, tc.iconGap, tc.arrowGap)
		}
	}
}

var guardrailSpacingMethods = map[string]bool{
	"Padding": true, "PaddingTop": true, "PaddingRight": true, "PaddingBottom": true, "PaddingLeft": true,
	"PaddingX": true, "PaddingY": true, "PaddingStart": true, "PaddingEnd": true,
	"Pad": true, "PadXY": true, "PadX": true, "PadY": true,
	"Margin": true, "MarginTop": true, "MarginRight": true, "MarginBottom": true, "MarginLeft": true,
	"MarginX": true, "MarginY": true, "MarginStart": true, "MarginEnd": true,
	"Gap": true, "GapX": true, "GapY": true, "RowGap": true, "ColumnGap": true, "AttachEdgeMargin": true,
}

var guardrailSpacingFields = map[string]bool{
	"Padding": true, "PaddingX": true, "PaddingY": true,
	"PaddingTop": true, "PaddingRight": true, "PaddingBottom": true, "PaddingLeft": true,
	"Margin": true, "MarginX": true, "MarginY": true,
	"Gap": true, "RowGap": true, "ColumnGap": true,
	"IconPaddingX": true, "IconGap": true, "ArrowGap": true,
}

var guardrailLayoutHelpers = map[string][]int{
	"vStack":                {1},
	"vGrow":                 {1},
	"hRow":                  {1},
	"hWrap":                 {1},
	"hCenter":               {1},
	"hShrink":               {1},
	"hWrapCenter":           {1},
	"sunkenColumn":          {1, 2, 3},
	"cardColumn":            {1},
	"staggerColumn":         {2},
	"compactCard":           {2},
	"collapseReveal":        {3},
	"CollapseReveal":        {3},
	"BeginStaggerListKeyed": {1},
	"beginStaggerList":      {1},
	"TabPanel":              {3},
	"flexTableHeader":       {1, 2},
}

func evalNumericLiteral(expr ast.Expr) (float64, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind == token.INT || e.Kind == token.FLOAT {
			v, err := strconv.ParseFloat(e.Value, 64)
			return v, err == nil
		}
	case *ast.UnaryExpr:
		if e.Op == token.SUB || e.Op == token.ADD {
			v, ok := evalNumericLiteral(e.X)
			if !ok {
				return 0, false
			}
			if e.Op == token.SUB {
				return -v, true
			}
			return v, true
		}
	case *ast.CallExpr:
		if id, ok := e.Fun.(*ast.Ident); ok && (id.Name == "float32" || id.Name == "float64") && len(e.Args) == 1 {
			return evalNumericLiteral(e.Args[0])
		}
	}
	return 0, false
}

func isChartBandPaddingCall(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Padding" {
		return false
	}
	found := false
	ast.Inspect(sel.X, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && (id.Name == "NewBand" || strings.Contains(id.Name, "Band") || strings.Contains(id.Name, "band")) {
			found = true
			return false
		}
		return true
	})
	return found
}

func isRadiusTokenDefinition(rel string, stack []ast.Node) bool {
	if filepath.ToSlash(rel) != "studio/internal/design/tokens.go" {
		return false
	}
	for _, n := range stack {
		if comp, ok := n.(*ast.CompositeLit); ok {
			if id, ok := comp.Type.(*ast.Ident); ok && id.Name == "RadiusTokens" {
				return true
			}
		}
		if assign, ok := n.(*ast.AssignStmt); ok {
			for _, lhs := range assign.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && strings.Contains(id.Name, "Radius") {
					return true
				}
			}
		}
	}
	return false
}

func scanGoFileSpacing(root, full string) ([]string, error) {
	rel, err := filepath.Rel(root, full)
	if err != nil {
		return nil, err
	}
	src, err := os.ReadFile(full)
	if err != nil {
		return nil, err
	}
	return scanGoSourceSpacing(rel, src)
}

func scanGoSourceSpacing(rel string, src []byte) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, rel, src, 0)
	if err != nil {
		return nil, err
	}
	var violations []string
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		stack = append(stack, n)

		switch node := n.(type) {
		case *ast.SelectorExpr:
			if node.Sel.Name == "Density" {
				pos := fset.Position(node.Pos())
				violations = append(violations, fmt.Sprintf("%s:%d: forbidden legacy .Density reference", rel, pos.Line))
			}
		case *ast.KeyValueExpr:
			if key, ok := node.Key.(*ast.Ident); ok && guardrailSpacingFields[key.Name] {
				if v, ok := evalNumericLiteral(node.Value); ok && !isMultipleOf4(v) {
					pos := fset.Position(node.Pos())
					violations = append(violations, fmt.Sprintf("%s:%d: non-4px literal %v in field %s", rel, pos.Line, v, key.Name))
				}
			}
		case *ast.CallExpr:
			if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
				name := sel.Sel.Name
				if name == "Space" && len(node.Args) == 1 && !isRadiusTokenDefinition(rel, stack) {
					if v, ok := evalNumericLiteral(node.Args[0]); ok && math.Abs(v-math.Round(v)) > 1e-6 {
						pos := fset.Position(node.Pos())
						violations = append(violations, fmt.Sprintf("%s:%d: fractional Space(%v) in spacing context", rel, pos.Line, v))
					}
				}
				if guardrailSpacingMethods[name] && !isChartBandPaddingCall(node) {
					for _, arg := range node.Args {
						if v, ok := evalNumericLiteral(arg); ok && !isMultipleOf4(v) {
							pos := fset.Position(node.Pos())
							violations = append(violations, fmt.Sprintf("%s:%d: non-4px literal %v in .%s()", rel, pos.Line, v, name))
							break
						}
					}
				}
				if idxs, ok := guardrailLayoutHelpers[name]; ok {
					for _, idx := range idxs {
						if idx < len(node.Args) {
							if v, ok := evalNumericLiteral(node.Args[idx]); ok && !isMultipleOf4(v) {
								pos := fset.Position(node.Pos())
								violations = append(violations, fmt.Sprintf("%s:%d: non-4px literal %v in .%s()", rel, pos.Line, v, name))
								break
							}
						}
					}
				}
			} else if id, ok := node.Fun.(*ast.Ident); ok {
				if idxs, ok := guardrailLayoutHelpers[id.Name]; ok {
					for _, idx := range idxs {
						if idx < len(node.Args) {
							if v, ok := evalNumericLiteral(node.Args[idx]); ok && !isMultipleOf4(v) {
								pos := fset.Position(node.Pos())
								violations = append(violations, fmt.Sprintf("%s:%d: non-4px literal %v in %s()", rel, pos.Line, v, id.Name))
								break
							}
						}
					}
				}
			}
		}
		return true
	})
	return violations, nil
}

func TestStudioNoNon4pxSpacingGuardrail(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to resolve caller path")
	}
	repoRoot := filepath.Join(filepath.Dir(thisFile), "..", "..", "..")

	goDirs := []string{
		"studio/internal/design",
		"studio/internal/pages",
		"studio/cmd/design-tokens",
	}
	var violations []string
	scannedGo := 0
	for _, relDir := range goDirs {
		absDir := filepath.Join(repoRoot, relDir)
		entries, err := os.ReadDir(absDir)
		if err != nil {
			t.Fatalf("read dir %s: %v", relDir, err)
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
				continue
			}
			scannedGo++
			fileViolations, err := scanGoFileSpacing(repoRoot, filepath.Join(absDir, ent.Name()))
			if err != nil {
				t.Fatalf("parse %s: %v", ent.Name(), err)
			}
			violations = append(violations, fileViolations...)
		}
	}
	if scannedGo == 0 {
		t.Fatal("expected to scan Studio Go source files, scanned 0")
	}

	cssFiles := []string{
		"internal/community/callback_page.go",
		"studio/cmd/design-tokens/utility_css.go",
		"studio/cmd/design-tokens/demo.go",
	}
	for _, relPath := range cssFiles {
		src, err := os.ReadFile(filepath.Join(repoRoot, relPath))
		if err != nil {
			t.Fatalf("read %s: %v", relPath, err)
		}
		violations = append(violations, scanCSSSpacing(relPath, string(src))...)
	}

	if len(violations) > 0 {
		t.Fatalf("found %d non-4px spacing guardrail violation(s):\n%s", len(violations), strings.Join(violations, "\n"))
	}
}

var (
	cssSpacingDeclRe = regexp.MustCompile(`(?i)(?:^|[;\s{"])((?:padding|padding-top|padding-right|padding-bottom|padding-left|margin|margin-top|margin-right|margin-bottom|margin-left|gap|row-gap|column-gap|--space-[a-z0-9-]+|--card-padding[a-z-]*|--metric-(?:padding-[xy]|gap)|--btn-[a-z-]+-(?:padding-x|icon-padding-x|gap|arrow-gap)))\s*:\s*([^;}\n]+)`)
	cssSpacingPxRe   = regexp.MustCompile(`(-?\d+(?:\.\d+)?)px`)
)

func scanCSSSpacing(relPath, src string) []string {
	var violations []string
	for lineIdx, line := range strings.Split(src, "\n") {
		for _, m := range cssSpacingDeclRe.FindAllStringSubmatch(line, -1) {
			for _, pm := range cssSpacingPxRe.FindAllStringSubmatch(m[2], -1) {
				v, err := strconv.ParseFloat(pm[1], 64)
				if err == nil && !isMultipleOf4(v) {
					violations = append(violations, fmt.Sprintf("%s:%d: non-4px CSS spacing %q", relPath, lineIdx+1, strings.TrimSpace(m[1])+": "+strings.TrimSpace(m[2])))
				}
			}
		}
	}
	return violations
}

func TestSpacingGuardrailsRejectViolations(t *testing.T) {
	goSample := []byte(`package sample
type S struct { PaddingX, PaddingY float32 }
func f(x any) {
	_ = S{PaddingX: 4, PaddingY: 1}
	_ = x.(interface{ Padding(float32) }).Padding(6)
	_ = x.(interface{ Pad(float32) }).Pad(5)
	_ = x.(interface{ GapX(float32) }).GapX(7)
	_ = x.(interface{ GapY(float32) }).GapY(3)
}
`)
	goHits, err := scanGoSourceSpacing("sample.go", goSample)
	if err != nil {
		t.Fatalf("scanGoSourceSpacing failed: %v", err)
	}
	if len(goHits) != 5 {
		t.Fatalf("expected 5 Go spacing violations, got %d: %v", len(goHits), goHits)
	}

	cssSample := `:root {
  --space-rel-tight: 7px;
  --metric-padding-y: 13px;
  --btn-md-padding-x: 13px;
  --btn-md-icon-padding-x: 9px;
}
.card { padding: 10px 16px; }
`
	cssHits := scanCSSSpacing("sample.css", cssSample)
	if len(cssHits) != 5 {
		t.Fatalf("expected 5 CSS spacing violations, got %d: %v", len(cssHits), cssHits)
	}
}
