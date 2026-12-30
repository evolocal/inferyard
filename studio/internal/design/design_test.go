package design

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func assertCleanReactive(t *testing.T, tt *ui.Tester, checkUntracked bool) {
	t.Helper()
	if checkUntracked {
		if u := tt.Untracked(); len(u) > 0 {
			t.Fatalf("untracked signal reads: %v", u)
		}
	}
	if e := tt.StaticEffects(); len(e) > 0 {
		t.Fatalf("static effects: %v", e)
	}
	if w := tt.OwnedWrites(); len(w) > 0 {
		t.Fatalf("owned writes: %v", w)
	}
}

func isMultipleOf4(v float64) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return false
	}
	rem := math.Mod(math.Abs(v), 4.0)
	return rem < 1e-6 || math.Abs(rem-4.0) < 1e-6
}

func relLuminance(c s.Color) float64 {
	lin := func(ch uint8) float64 {
		v := float64(ch) / 255.0
		if v <= 0.03928 {
			return v / 12.92
		}
		return math.Pow((v+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

func contrastRatio(a, b s.Color) float64 {
	la, lb := relLuminance(a), relLuminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

func TestGestaltSpaceTokensAnd4pxGuardrail(t *testing.T) {
	th := &ui.Theme{Spacing: 4, FontSize: 13}
	ApplyPalette(th, PaletteForAccent(AccentCobalt, false))
	var tok Tokens
	var m [3]TactileButtonMetrics
	tt := ui.NewTesterWith(func() {
		ui.Current().SetTheme(th)
		ui.Dynamic(func() {
			tok = TokensOf()
			m = [3]TactileButtonMetrics{TactileButtonMetricsFor(SizeSM), TactileButtonMetricsFor(SizeMD), TactileButtonMetricsFor(SizeLG)}
		})
	}, 320, 120, ui.TesterOptions{})
	tt.Frame()
	assertCleanReactive(t, tt, true)

	for _, tc := range []struct {
		name      string
		got, want float32
	}{
		{"Scale.S1", tok.Space.Scale.S1, 4}, {"Scale.S4", tok.Space.Scale.S4, 16}, {"Scale.S6", tok.Space.Scale.S6, 24}, {"Scale.S8", tok.Space.Scale.S8, 32}, {"Scale.S12", tok.Space.Scale.S12, 48},
		{"Rel.Atomic", tok.Space.Rel.Atomic, 4}, {"Rel.Tight", tok.Space.Rel.Tight, 8}, {"Rel.Group", tok.Space.Rel.Group, 12}, {"Rel.Section", tok.Space.Rel.Section, 16}, {"Rel.Chapter", tok.Space.Rel.Chapter, 24},
		{"Inset.Page", tok.Space.Inset.Page, 24}, {"Inset.Surface", tok.Space.Inset.Surface, 16}, {"Inset.NestedX", tok.Space.Inset.NestedX, 12}, {"Inset.NestedY", tok.Space.Inset.NestedY, 8},
		{"Inset.ControlLargeX", tok.Space.Inset.ControlLargeX, 16}, {"Inset.ControlX", tok.Space.Inset.ControlX, 12}, {"Inset.ControlCompact", tok.Space.Inset.ControlCompact, 8}, {"Inset.ControlY", tok.Space.Inset.ControlY, 4},
		{"Inset.MicroX", tok.Space.Inset.MicroX, 8}, {"Inset.MicroY", tok.Space.Inset.MicroY, 4}, {"Inset.Empty", tok.Space.Inset.Empty, 32},
		{"SM.PaddingX", m[0].PaddingX, 8}, {"MD.PaddingX", m[1].PaddingX, 12}, {"LG.PaddingX", m[2].PaddingX, 16}, {"LG.IconGap", m[2].IconGap, 8},
	} {
		if tc.got != tc.want || !isMultipleOf4(float64(tc.got)) {
			t.Errorf("%s = %v, want %v (4px grid)", tc.name, tc.got, tc.want)
		}
	}
	rel, in := tok.Space.Rel, tok.Space.Inset
	if !(rel.Atomic < rel.Tight && rel.Tight < rel.Group && rel.Group < rel.Section && rel.Section < rel.Chapter) {
		t.Fatalf("Gestalt proximity violated: %+v", rel)
	}
	if !(in.Page > in.Surface && in.Surface > in.NestedX && in.NestedX > in.NestedY && in.NestedY > in.ControlY && in.Surface >= rel.Group) {
		t.Fatalf("Gestalt common region violated: %+v", in)
	}

	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repoRoot := filepath.Join(filepath.Dir(thisFile), "..", "..", "..")
	var violations []string
	for _, relDir := range []string{"studio/internal/design", "studio/internal/pages"} {
		dirViolations, err := auditSpacingGuardrailDir(repoRoot, relDir, relDir == "studio/internal/design")
		if err != nil {
			t.Fatalf("audit %s: %v", relDir, err)
		}
		violations = append(violations, dirViolations...)
	}
	if len(violations) > 0 {
		t.Fatalf("4px spacing guardrail violations (%d):\n%s", len(violations), strings.Join(violations, "\n"))
	}
}

func shouldSkipDesignAuditDir(rootDir, path string, d fs.DirEntry) bool {
	if !d.IsDir() || path == rootDir {
		return false
	}
	name := d.Name()
	return strings.HasPrefix(name, ".") || name == "testdata" || name == "brand_icons" || name == "fonts"
}

func auditSpacingGuardrailDir(repoRoot, relDir string, strictParse bool) ([]string, error) {
	spacingMethods := map[string]bool{
		"Padding": true, "PaddingTop": true, "PaddingRight": true, "PaddingBottom": true, "PaddingLeft": true,
		"PaddingX": true, "PaddingY": true, "Pad": true, "PadXY": true, "PadX": true, "PadY": true,
		"Margin": true, "MarginTop": true, "MarginRight": true, "MarginBottom": true, "MarginLeft": true,
		"Gap": true, "GapX": true, "GapY": true, "RowGap": true, "ColumnGap": true, "AttachEdgeMargin": true,
	}
	spacingFields := map[string]bool{
		"Padding": true, "PaddingX": true, "PaddingY": true, "Margin": true, "Gap": true, "IconPaddingX": true, "IconGap": true, "ArrowGap": true,
	}
	var evalNum func(ast.Expr) (float64, bool)
	evalNum = func(expr ast.Expr) (float64, bool) {
		switch e := expr.(type) {
		case *ast.BasicLit:
			if e.Kind == token.INT || e.Kind == token.FLOAT {
				v, err := strconv.ParseFloat(e.Value, 64)
				return v, err == nil
			}
		case *ast.UnaryExpr:
			if e.Op == token.SUB || e.Op == token.ADD {
				if v, ok := evalNum(e.X); ok {
					return pick(e.Op == token.SUB, -v, v), true
				}
			}
		case *ast.CallExpr:
			if id, ok := e.Fun.(*ast.Ident); ok && (id.Name == "float32" || id.Name == "float64") && len(e.Args) == 1 {
				return evalNum(e.Args[0])
			}
		}
		return 0, false
	}
	baseDir := filepath.Join(repoRoot, relDir)
	var violations []string
	err := filepath.WalkDir(baseDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if shouldSkipDesignAuditDir(baseDir, path, d) {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		relPath, relErr := filepath.Rel(repoRoot, path)
		if relErr != nil {
			return relErr
		}
		rel := filepath.ToSlash(relPath)
		fset := token.NewFileSet()
		file, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			if strictParse {
				return fmt.Errorf("parse %s: %w", rel, parseErr)
			}
			return nil
		}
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
					violations = append(violations, fmt.Sprintf("%s:%d: forbidden .Density", rel, fset.Position(node.Pos()).Line))
				}
			case *ast.KeyValueExpr:
				if key, ok := node.Key.(*ast.Ident); ok && spacingFields[key.Name] {
					if v, ok := evalNum(node.Value); ok && !isMultipleOf4(v) {
						violations = append(violations, fmt.Sprintf("%s:%d: non-4px %v in %s", rel, fset.Position(node.Pos()).Line, v, key.Name))
					}
				}
			case *ast.CallExpr:
				sel, ok := node.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if sel.Sel.Name == "Space" && len(node.Args) == 1 {
					inRadius := rel == "studio/internal/design/tokens.go"
					if inRadius {
						inRadius = false
						for _, anc := range stack {
							if cl, ok := anc.(*ast.CompositeLit); ok {
								if id, ok := cl.Type.(*ast.Ident); ok && id.Name == "RadiusTokens" {
									inRadius = true
									break
								}
							}
						}
					}
					if !inRadius {
						if v, ok := evalNum(node.Args[0]); ok && math.Abs(v-math.Round(v)) > 1e-6 {
							violations = append(violations, fmt.Sprintf("%s:%d: fractional Space(%v)", rel, fset.Position(node.Pos()).Line, v))
						}
					}
				}
				if spacingMethods[sel.Sel.Name] {
					isBand := false
					ast.Inspect(sel.X, func(x ast.Node) bool {
						if id, ok := x.(*ast.Ident); ok && strings.Contains(strings.ToLower(id.Name), "band") {
							isBand = true
							return false
						}
						return true
					})
					if !isBand {
						for _, arg := range node.Args {
							if v, ok := evalNum(arg); ok && !isMultipleOf4(v) {
								violations = append(violations, fmt.Sprintf("%s:%d: non-4px %v in .%s()", rel, fset.Position(node.Pos()).Line, v, sel.Sel.Name))
								break
							}
						}
					}
				}
			}
			return true
		})
		return nil
	})
	return violations, err
}

func TestPalettesContrastTypographyAndTheme(t *testing.T) {
	accents := AllAccentSpecs()
	if len(accents) != 5 {
		t.Fatalf("accent count = %d, want 5", len(accents))
	}
	for _, spec := range accents {
		if NormalizeAccent(strings.ToUpper(spec.ID)) != spec.ID {
			t.Errorf("NormalizeAccent(%q) failed", spec.ID)
		}
		for _, dark := range []bool{false, true} {
			p := PaletteForAccent(spec.ID, dark)
			if cr := contrastRatio(p.Text, p.Background); cr < 7.0 {
				t.Errorf("%s dark=%v Text/Background contrast = %.2f, want >= 7.0", spec.ID, dark, cr)
			}
			if cr := contrastRatio(p.Text, p.Surface); cr < 7.0 {
				t.Errorf("%s dark=%v Text/Surface contrast = %.2f, want >= 7.0", spec.ID, dark, cr)
			}
			if cr := contrastRatio(p.AccentText, p.Accent); cr < 3.0 {
				t.Errorf("%s dark=%v AccentText/Accent contrast = %.2f, want >= 3.0", spec.ID, dark, cr)
			}
			th := BasePalette(dark)
			ApplyPalette(th, p)
			if th.Accent != p.Accent || th.Background != p.Background {
				t.Errorf("%s dark=%v ApplyPalette did not apply accent/background", spec.ID, dark)
			}
		}
	}
	if NormalizeAccent("unknown") != AccentCobalt || NormalizeFontSize("unknown") != FontSizeDefault {
		t.Fatal("default normalization failed")
	}
	sizes := AllFontSizeSpecs()
	if len(sizes) != 5 {
		t.Fatalf("font size tiers = %d, want 5", len(sizes))
	}
	for i := 1; i < len(sizes); i++ {
		if sizes[i].Scale <= sizes[i-1].Scale {
			t.Fatalf("font size scale not monotonic: %+v", sizes)
		}
	}

	var t1, t2 Tokens
	var scaledFont float32
	tt := ui.NewTesterWith(func() {
		c := ui.Current()
		th := BasePalette(false)
		ApplyThemePreferences(th)
		scaledFont = th.FontSize
		c.SetTheme(th)
		t1 = TokensOf()
		c.SetTheme(BasePalette(true))
		t2 = TokensOf()
	}, 320, 120, ui.TesterOptions{Preferences: ui.Preferences{HighContrast: true, TextScale: 1.25}})
	tt.Frame()
	if scaledFont <= 13 {
		t.Fatalf("expected scaled FontSize > 13, got %v", scaledFont)
	}
	if t1.Color.Canvas == t2.Color.Canvas {
		t.Fatal("expected TokensOf cache to invalidate across light/dark theme change")
	}
}

func TestTactileButtonsAndBasicControls(t *testing.T) {
	txt := ui.NewSignal("hello")
	chk := ui.NewSignal(false)
	sel := ui.NewSignal("a")
	tt := ui.NewTesterWith(func() {
		ui.Dynamic(func() {
			for _, dark := range []bool{false, true} {
				for _, v := range []ButtonVariant{ButtonPrimary, ButtonSecondary, ButtonOutline, ButtonGhost, ButtonLink} {
					tok := TactileButtonTokensFor(v, dark)
					if v == ButtonPrimary && (tok.Rest.Inset[0].Color.A != 0 || tok.Rest.Drop[0].Color.A != 0 || tok.Rest.Edge.A == 0 || tok.Pressed.PressY != 1) {
						t.Errorf("dark=%v primary button expected flat solid surface with edge & press offset", dark)
					}
					hc := HighContrastVariantTokens(tok)
					if v == ButtonLink && (hc.Rest.Label != TokensOf().Color.FgPrimary || hc.Underline != TokensOf().Color.FgPrimary) {
						t.Errorf("dark=%v link button high contrast did not boost label/underline to FgPrimary", dark)
					}
					if hc.Rest.Edge.A == 0 && v != ButtonLink && v != ButtonGhost {
						t.Errorf("dark=%v variant=%d high contrast missing edge color", dark, v)
					}
				}
				solid := TactileSolidVariantTokens(s.RGB(30, 90, 200), s.RGB(40, 100, 210), s.RGB(20, 70, 180), s.RGB(255, 255, 255), dark)
				if solid.Rest.Inset[0].Color.A != 0 || solid.Rest.Drop[0].Color.A != 0 || solid.Rest.Edge.A == 0 {
					t.Errorf("dark=%v solid variant expected flat shadow-free surface with edge", dark)
				}
				SetWindowAccent(AccentCobalt)
				cobSec := TactileSecondaryTokens(dark)
				SetWindowAccent(AccentTerracotta)
				terSec := TactileSecondaryTokens(dark)
				SetWindowAccent(AccentCobalt)
				if cobSec.Rest.FaceFrom == terSec.Rest.FaceFrom || cobSec.Rest.Edge == terSec.Rest.Edge {
					t.Errorf("dark=%v secondary button tokens did not follow active palette", dark)
				}
				tinted := TactileLightTintedTokens(s.RGB(230, 240, 255), s.RGB(220, 235, 255), s.RGB(210, 225, 255), s.RGB(180, 200, 240), s.RGB(150, 180, 230), s.RGB(130, 160, 220), s.RGB(20, 60, 140), dark)
				if tinted.Rest.Label.A == 0 {
					t.Error("tinted button missing label color")
				}
			}
			ui.Column().Style(s.Gap(8)).Children(func() {
				b := Button("Run", ButtonPrimary)
				ApplyTactileButtonMaterial(b, TactilePrimaryTokens(false), TactileButtonMetricsFor(SizeMD))
				Button("Cancel", ButtonSecondary)
				Button("Docs", ButtonLink)
				TextBox(txt, TextBoxOptions{Placeholder: "Search", LeadingText: "cmd:"})
				Checkbox(chk, "Enable")
				sp := Select(sel)
				sp.Popup(func(ui.Element) { sp.Item("a").Label("A") })
				Skeleton(SkeletonOptions{Lines: 2, Avatar: true})
			})
		})
	}, 480, 320, ui.TesterOptions{})
	tt.Frame()
	if err := tt.Click("Enable"); err != nil {
		t.Fatalf("click checkbox: %v", err)
	}
	tt.Frame()
	if !chk.Peek() {
		t.Fatal("checkbox did not toggle")
	}
	assertCleanReactive(t, tt, true)
}

func TestMotionTokensAndRebuildStability(t *testing.T) {
	for k := range MotionKindCount {
		tk := k.Tokens()
		if tk.Duration <= 0 && tk.Stiffness <= 0 {
			t.Errorf("MotionKind(%d) missing Duration or Stiffness: %+v", k, tk)
		}
	}

	tab, rev := ui.NewSignal(0), ui.NewSignal(0)
	var instantDur time.Duration
	tt := ui.NewTesterWith(func() {
		SetMotionInstant(true)
		instantDur = MotionDuration(200 * time.Millisecond)
		SetMotionInstant(false)
		ApplyRecede(ui.Current().Root())
		ui.DynamicOn(rev.Get, func(_ int) {
			ui.Column().Style(s.Gap(8)).Children(func() {
				cur := tab.Get()
				TabPanel("tabs", cur, 8, func() { ui.Text(fmt.Sprintf("Tab:%d", cur)) })
				st := BeginStaggerListKeyed("list", 4)
				st.Item("i1", func() { ui.Text("Item 1") })
				st.End()
				FoldKeyed("fold", "Details", func() { ui.Text("Fold Body") })
			})
		})
	}, 480, 320, ui.TesterOptions{})
	tt.Frame()
	if instantDur != time.Millisecond {
		t.Fatalf("SetMotionInstant(true) MotionDuration = %v, want 1ms", instantDur)
	}
	if !tt.HasText("Tab:0") {
		t.Fatal("initial tab content missing")
	}
	if err := tt.Click("Details"); err != nil {
		t.Fatalf("click fold trigger: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Fold Body") {
		t.Fatal("Fold Body did not open after click")
	}
	tab.Set(1)
	rev.Set(1)
	tt.Frame()
	if !tt.HasText("Tab:1") || tt.HasText("Tab:0") || !tt.HasText("Fold Body") {
		t.Fatal("TabPanel switch or Fold rebuild state failed")
	}
	tt.SetReduceMotion(true)
	tt.Frame()
	assertCleanReactive(t, tt, false)
}

func TestHoverTooltipAndLayoutHelpers(t *testing.T) {
	tipSig := ui.NewSignal("First tip")
	var coord *HoverCoordinator
	var el ui.Element
	tt := ui.NewTesterWith(func() {
		coord = SyncHoverCoordinator()
		ui.Dynamic(func() {
			ui.Column().Style(s.Gap(8)).Children(func() {
				el = Button("Hover target", ButtonSecondary)
				TooltipDynamic(el, tipSig.Get)
				DelayedVisible(el, "load-key", true)
			})
		})
	}, 400, 200, ui.TesterOptions{})
	tt.Frame()
	if err := tt.Hover("Hover target"); err != nil {
		t.Fatalf("hover: %v", err)
	}
	tt.Advance(600 * time.Millisecond)
	tipSig.Set("")
	tt.Frame()
	tipSig.Set("Second tip")
	tt.Frame()
	assertCleanReactive(t, tt, true)

	now := time.Now()
	coord.recordPointer(0, 0, true, now)
	coord.recordPointer(40, 0, true, now.Add(16*time.Millisecond))
	if !coord.IsFast(now.Add(30 * time.Millisecond)) {
		t.Fatal("expected fast pointer window after rapid move")
	}
	if coord.IsFast(now.Add(200 * time.Millisecond)) {
		t.Fatal("expected fast pointer window to expire")
	}

	if got := CompactNumber(1_500_000); got != "1.5M" {
		t.Fatalf("CompactNumber = %q, want 1.5M", got)
	}
	if got := TruncateCodeGroups("aa-bb-cc-dd-ee", 1, 1); got != "aa…ee" {
		t.Fatalf("TruncateCodeGroups = %q, want aa…ee", got)
	}
	if cols := GridColumnsForWidth(700, 300, 12, 3); cols != 2 {
		t.Fatalf("GridColumnsForWidth = %d, want 2", cols)
	}
	fit, w := FitCanvasSingleLine(nil, ui.Span{Text: "🚀 Hello 世界 long model identifier"}, 80, true)
	if !strings.Contains(fit.Text, "…") || w > 80.5 {
		t.Fatalf("FitCanvasSingleLine = (%q, %v), want ellipsized <= 80", fit.Text, w)
	}
}
