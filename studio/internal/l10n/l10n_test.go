package l10n

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

var (
	loadedAtPackageInit = LoadedLanguages()
	placeholderPattern  = regexp.MustCompile(`\{([a-zA-Z0-9_]+)(?:,|\})`)
)

func TestCatalogInitIsLazyAndLoadsRequestedLocaleOnly(t *testing.T) {
	if len(loadedAtPackageInit) != 0 {
		t.Fatalf("expected 0 embedded catalogs parsed during package init, got %v", loadedAtPackageInit)
	}

	storeEn := newCatalogStore(localeFiles)
	if len(storeEn.loadedLanguages()) != 0 {
		t.Fatalf("fresh store must start unloaded, got %v", storeEn.loadedLanguages())
	}
	tmpl, lang, ok := storeEn.lookupTemplate(LanguageEn, "nav.overview")
	if !ok || lang != LanguageEn || strings.TrimSpace(tmpl) == "" {
		t.Fatalf("en lookup failed: tmpl=%q lang=%q ok=%v", tmpl, lang, ok)
	}
	if got := storeEn.loadedLanguages(); !reflect.DeepEqual(got, []string{LanguageEn}) {
		t.Fatalf("requesting en should not parse zh-Hans: loaded=%v", got)
	}

	storeZh := newCatalogStore(localeFiles)
	tmpl, lang, ok = storeZh.lookupTemplate(LanguageZhHans, "nav.overview")
	if !ok || lang != LanguageZhHans || strings.TrimSpace(tmpl) == "" {
		t.Fatalf("zh-Hans lookup failed: tmpl=%q lang=%q ok=%v", tmpl, lang, ok)
	}
	if got := storeZh.loadedLanguages(); !reflect.DeepEqual(got, []string{LanguageZhHans}) {
		t.Fatalf("requesting existing zh-Hans key should not parse en: loaded=%v", got)
	}
	// Missing key in zh-Hans falls back to en lazily.
	if _, _, found := storeZh.lookupTemplate(LanguageZhHans, "nonexistent.key.for.fallback"); found {
		t.Fatal("expected unknown key to return ok=false")
	}
	if got := storeZh.loadedLanguages(); !reflect.DeepEqual(got, []string{LanguageEn, LanguageZhHans}) {
		t.Fatalf("missing key in zh-Hans should lazily load en fallback: loaded=%v", got)
	}

	// Concurrent reads across locales must be race-free.
	storeRace := newCatalogStore(localeFiles)
	done := make(chan struct{}, 8)
	for i := 0; i < 8; i++ {
		go func(idx int) {
			loc := LanguageEn
			if idx%2 == 1 {
				loc = LanguageZhHans
			}
			for j := 0; j < 20; j++ {
				if _, _, ok := storeRace.lookupTemplate(loc, "nav.overview"); !ok {
					t.Errorf("concurrent lookup failed for %s", loc)
				}
			}
			done <- struct{}{}
		}(i)
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}

func extractPlaceholders(s string) []string {
	matches := placeholderPattern.FindAllStringSubmatch(s, -1)
	seen := map[string]bool{}
	out := make([]string, 0, len(matches))
	for _, m := range matches {
		if len(m) > 1 && !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	sort.Strings(out)
	return out
}

func containsCJKOrFullwidth(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) || (r >= 0x3000 && r <= 0x303F) || (r >= 0xFF00 && r <= 0xFFEF) {
			return true
		}
	}
	return false
}

func TestCatalogKeyAndPlaceholderParity(t *testing.T) {
	en := defaultCatalog.mustLoad(LanguageEn)
	zh := defaultCatalog.mustLoad(LanguageZhHans)
	if len(en) == 0 || len(zh) == 0 {
		t.Fatalf("expected non-empty catalogs: en=%d zh-Hans=%d", len(en), len(zh))
	}
	for k, enVal := range en {
		zhVal, ok := zh[k]
		if !ok {
			t.Errorf("missing zh-Hans translation for key %q", k)
			continue
		}
		if strings.TrimSpace(enVal) == "" {
			t.Errorf("empty en translation for key %q", k)
		}
		if strings.TrimSpace(zhVal) == "" {
			t.Errorf("empty zh-Hans translation for key %q", k)
		}
		if err := ValidateMessage(enVal); err != nil {
			t.Errorf("invalid ICU message in en for %q: %v", k, err)
		}
		if err := ValidateMessage(zhVal); err != nil {
			t.Errorf("invalid ICU message in zh-Hans for %q: %v", k, err)
		}
		enPH := extractPlaceholders(enVal)
		zhPH := extractPlaceholders(zhVal)
		if !reflect.DeepEqual(enPH, zhPH) {
			t.Errorf("placeholder mismatch for key %q: en=%v zh-Hans=%v", k, enPH, zhPH)
		}
	}
	for k := range zh {
		if _, ok := en[k]; !ok {
			t.Errorf("extra zh-Hans key %q not present in en", k)
		}
	}
}

func TestNoCJKOrFullwidthInEnglishCatalog(t *testing.T) {
	for k, v := range defaultCatalog.mustLoad(LanguageEn) {
		if k == "settings.language.zh_hans" && v == "简体中文" {
			continue
		}
		if containsCJKOrFullwidth(v) {
			t.Errorf("en catalog key %q contains CJK or fullwidth characters: %q", k, v)
		}
	}
}

func TestNoHardcodedCJKInStudioProdCode(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve current test file path")
	}
	studioRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	fset := token.NewFileSet()

	err := filepath.WalkDir(studioRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			rel, _ := filepath.Rel(studioRoot, p)
			relSlash := filepath.ToSlash(rel)
			if relSlash == "tests" || relSlash == "internal/l10n" || relSlash == "build" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(studioRoot, p)
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if containsCJKOrFullwidth(val) {
				pos := fset.Position(lit.Pos())
				t.Errorf("hardcoded CJK/fullwidth string in %s:%d: %q (move to studio/internal/l10n)", filepath.ToSlash(rel), pos.Line, val)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk studio sources: %v", err)
	}
}

func TestPreviewLocalesBuildIsolationAndDomainCoverage(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve current test file path")
	}
	localesRoot := filepath.Join(filepath.Dir(thisFile), "locales")
	dirs, err := os.ReadDir(localesRoot)
	if err != nil {
		t.Fatalf("read locales dir: %v", err)
	}
	embeddedDirs, err := fs.ReadDir(localeFiles, "locales")
	if err != nil {
		t.Fatalf("read embedded locales dir: %v", err)
	}
	embedded := make(map[string]bool, len(embeddedDirs))
	for _, d := range embeddedDirs {
		if d.IsDir() {
			embedded[d.Name()] = true
		}
	}
	if embedded["preview"] {
		t.Fatal("production localeFiles must not embed locales/preview")
	}
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		if d.Name() == "preview" {
			t.Fatal("locales/preview directory must not exist")
		}
		if !embedded[d.Name()] {
			t.Errorf("production locale domain %q missing //go:embed directive in l10n.go", d.Name())
		}
	}
	for k := range defaultCatalog.mustLoad(LanguageEn) {
		if strings.HasPrefix(k, "preview.") {
			t.Errorf("production catalog must not contain preview key %q", k)
		}
	}
}

func TestAllReferencedKeysExistInCatalog(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve current test file path")
	}
	studioRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
	en := defaultCatalog.mustLoad(LanguageEn)
	fset := token.NewFileSet()

	keyArgIndex := func(fun ast.Expr) (int, bool) {
		switch fn := fun.(type) {
		case *ast.Ident:
			if fn.Name == "tr" || fn.Name == "trf" {
				return 0, true
			}
		case *ast.SelectorExpr:
			pkg, ok := fn.X.(*ast.Ident)
			if !ok || pkg.Name != "l10n" {
				return 0, false
			}
			switch fn.Sel.Name {
			case "TR", "TRf":
				return 0, true
			case "T", "Tf":
				return 1, true
			}
		}
		return 0, false
	}

	err := filepath.WalkDir(studioRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			rel, _ := filepath.Rel(studioRoot, p)
			relSlash := filepath.ToSlash(rel)
			if relSlash == "internal/l10n" || relSlash == "build" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		file, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(studioRoot, p)
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			idx, matched := keyArgIndex(call.Fun)
			if !matched || len(call.Args) <= idx {
				return true
			}
			lit, ok := call.Args[idx].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			key, err := strconv.Unquote(lit.Value)
			if err != nil || key == "" {
				return true
			}
			if _, exists := en[key]; !exists {
				pos := fset.Position(lit.Pos())
				t.Errorf("missing l10n key %q referenced in %s:%d", key, filepath.ToSlash(rel), pos.Line)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk studio sources: %v", err)
	}
}
