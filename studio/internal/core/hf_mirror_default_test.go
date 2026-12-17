package core

import (
	"strings"
	"testing"
)

func TestDownloadResultMirrorFallbackPropagation(t *testing.T) {
	sha := strings.Repeat("a", 64)
	res, ok := parseModelDownloadResult(map[string]any{
		"bytes":                 int64(4096),
		"sha256":                sha,
		"mirror_fallback":       true,
		"mirror_fallback_cause": "network_timeout",
		"mirror_fallback_from":  HFMirrorEndpoint,
	}, t.TempDir())
	if !ok {
		t.Fatal("parseModelDownloadResult failed")
	}
	if !res.MirrorFallback || res.MirrorFallbackCause != "network_timeout" || res.MirrorFallbackFrom != HFMirrorEndpoint {
		t.Fatalf("unexpected fallback propagation: %+v", res)
	}
}

func TestModelScopeOnlyCatalogEntryStaysDownloadable(t *testing.T) {
	rev := strings.Repeat("b", 40)
	entry := CatalogEntry{
		Kind: CatalogModel, Format: "gguf", ID: "model-ms-only",
		MirrorURL: "https://modelscope.cn/org/repo/blob/" + rev + "/model.gguf",
	}
	if !entry.ModelScopeOnly() {
		t.Fatal("expected a ModelScope-only entry")
	}
	if !entry.Downloadable() {
		t.Fatal("a ModelScope-only entry must stay downloadable")
	}

	withHF := entry
	withHF.URL = "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf"
	if withHF.ModelScopeOnly() {
		t.Fatal("an entry with a Hugging Face source is not ModelScope-only")
	}

	polystrata := CatalogEntry{Kind: CatalogModel, Format: "strata_pack", MirrorURL: entry.MirrorURL}
	if polystrata.ModelScopeOnly() {
		t.Fatal("strata packs are never treated as ModelScope-only models")
	}
}
