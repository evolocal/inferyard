package mygol10n

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	mygoi18n "github.com/egoist/mygo/i18n"

	"inferyard/studio/internal/l10n"
)

// Captured immediately after mygol10n.init() finishes and before any Test* runs.
var loadedLocalesAfterBridgeInit = l10n.LoadedLanguages()

func TestMyGoL10nBridgeInitIsLazyAndRegistersSupportedLanguages(t *testing.T) {
	if len(loadedLocalesAfterBridgeInit) != 0 {
		t.Fatalf("mygol10n init must not parse embedded l10n catalogs eagerly, loaded=%v", loadedLocalesAfterBridgeInit)
	}
	wantLangs := []string{l10n.LanguageEn, l10n.LanguageZhHans}
	if got := mygoi18n.Languages(); !slices.Equal(got, wantLangs) {
		t.Fatalf("mygoi18n.Languages() = %v, want %v", got, wantLangs)
	}
	if cat := Catalog(); cat == nil || !slices.Equal(cat.Languages(), wantLangs) {
		t.Fatalf("Catalog().Languages() = %v, want %v", cat.Languages(), wantLangs)
	}
}

func TestCatalogMessagesValidInMyGoI18nAndMatchPureGoFormatter(t *testing.T) {
	files, err := l10n.BuildLocaleJSONMap()
	if err != nil {
		t.Fatalf("BuildLocaleJSONMap: %v", err)
	}
	cat := Catalog()
	if cat == nil {
		t.Fatal("expected non-nil registered mygo catalog")
	}
	sampleArgs := map[string]any{
		"count": 1, "runs": 1, "downloads": 2, "threads": 1, "cores": 4,
		"bytes": 1024, "samples": 3, "page": 1, "totalPages": 5,
		"engine": "llama.cpp", "backend": "Metal", "cpu": "Apple M4",
		"memory": "64GB", "model": "Qwen", "app": "Studio",
		"bundle": "zh-core", "engines": "llama.cpp",
	}
	kv := make([]any, 0, len(sampleArgs)*2)
	for k, v := range sampleArgs {
		kv = append(kv, k, v)
	}
	for filename, raw := range files {
		lang := strings.TrimSuffix(filename, ".json")
		var doc map[string]string
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("unmarshal %s: %v", filename, err)
		}
		for key, val := range doc {
			if strings.HasPrefix(key, "@") {
				continue
			}
			if _, err := mygoi18n.ParseMessage(val); err != nil {
				t.Errorf("%s %q invalid in mygoi18n: %v", lang, key, err)
				continue
			}
			want := cat.Format(lang, key, sampleArgs)
			got := l10n.Tf(lang, key, kv...)
			if got != want {
				t.Errorf("%s %q mismatch:\n  got:  %q\n  want: %q", lang, key, got, want)
			}
		}
	}
}
