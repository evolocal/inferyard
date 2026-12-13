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

var placeholderPattern = regexp.MustCompile(`\{([a-zA-Z0-9_]+)(?:,|\})`)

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
	en := mergedData[LanguageEn]
	zh := mergedData[LanguageZhHans]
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
	for k, v := range mergedData[LanguageEn] {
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

func TestNormalizationAndLookup(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", LanguageSystem},
		{"system", LanguageSystem},
		{"auto", LanguageSystem},
		{"en", LanguageEn},
		{"en-US", LanguageEn},
		{"zh", LanguageZhHans},
		{"zh-CN", LanguageZhHans},
		{"zh-Hans", LanguageZhHans},
		{"zh_CN.UTF-8", LanguageZhHans},
		{"fr-FR", LanguageSystem},
	}
	for _, tc := range cases {
		if got := NormalizeLanguage(tc.in); got != tc.want {
			t.Errorf("NormalizeLanguage(%q) = %q, want %q", tc.in, got, tc.want)
		}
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
	for k := range mergedData[LanguageEn] {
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
	en := mergedData[LanguageEn]
	fset := token.NewFileSet()

	keyArgIndex := func(fun ast.Expr) (int, bool) {
		switch fn := fun.(type) {
		case *ast.Ident:
			if fn.Name == "tr" || fn.Name == "trf" {
				return 1, true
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

func TestSplitGGUFIncompleteAndBuiltinCoreTranslations(t *testing.T) {
	if got := T(LanguageZhHans, "device.label.split_gguf_incomplete"); got != "分片 GGUF 文件不完整" {
		t.Fatalf("zh-Hans split_gguf_incomplete = %q", got)
	}
	if got := T(LanguageEn, "device.label.split_gguf_incomplete"); got != "Split GGUF shards are incomplete" {
		t.Fatalf("en split_gguf_incomplete = %q", got)
	}
	if got := Tf(LanguageZhHans, "common.builtin_core_version", "version", "0.0.52"); got != "内置核心 v0.0.52" {
		t.Fatalf("zh-Hans builtin_core_version = %q", got)
	}
	if got := Tf(LanguageEn, "common.builtin_core_version", "version", "0.0.52"); got != "Built-in v0.0.52" {
		t.Fatalf("en builtin_core_version = %q", got)
	}
	if !HasMessage(LanguageEn, "err.tiktoken_required") || !HasMessage(LanguageZhHans, "err.tiktoken_required") {
		t.Fatal("missing err.tiktoken_required translations")
	}
}
