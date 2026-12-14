package pages

import (
	"encoding/json"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func engineTestFamily(title, arch string, variants ...inferyard.ModelCatalogVariant) inferyard.ModelCatalogFamily {
	return inferyard.ModelCatalogFamily{
		ID: title, Title: title, Architecture: arch, CurationTier: "verified",
		BestVariant: variants[0], Variants: variants,
	}
}

func engineTestCatalog() inferyard.ModelCatalogSnapshot {
	gguf := inferyard.ModelCatalogVariant{
		ID: "small-gguf", Engine: "llama-cpp", Format: "gguf", Quantization: "Q4_K_M",
		URL: "https://example.com/small.gguf", Fit: inferyard.ModelCatalogFit{Level: "optimal", Backend: "metal"},
	}
	mlx := inferyard.ModelCatalogVariant{
		ID: "small-mlx", Engine: "mlx-lm", Format: "directory", Quantization: "4-bit",
		URL: "https://example.com/org/small/tree/revision", Fit: gguf.Fit,
		RecommendedContext: 8192, RecommendedArgs: []string{"--mlx-only"},
		Evidence: &inferyard.ModelCatalogEvidence{ReasoningMode: "on", Engine: "mlx-lm", SpeedTPS: ptr(99.1), Passed: ptr(4), Total: ptr(5)},
	}
	next, prism := gguf, gguf
	next.ID, prism.ID, prism.Quantization = "next-gguf", "special-gguf", "PQ2_0"
	return inferyard.ModelCatalogSnapshot{
		Families: []inferyard.ModelCatalogFamily{
			engineTestFamily("Mixed Formats", "Qwen3", gguf, mlx),
			engineTestFamily("New Architecture", "Qwen4-MoE", next),
			engineTestFamily("Special Quantization", "Ternary-Bonsai", prism),
		},
		PendingForHardware: []inferyard.ModelCatalogPendingItem{{ArtifactID: next.ID}},
	}
}

func TestCatalogEngineFilterProjectsVariantsWithoutChangingEvidence(t *testing.T) {
	snap := engineTestCatalog()
	s := newRegistryState("models", nil, nil)
	st := &modelCatalogUIState{curationFilter: "all", intentFilter: "all", engineFilter: "omlx"}
	got, other := s.filterCatalogFamilies(snap.Families, st, "", "en")
	if len(got) != 1 || len(other) != 0 || len(got[0].Variants) != 1 {
		t.Fatalf("expected only one compatible directory, got %+v, %+v", got, other)
	}
	v := got[0].BestVariant
	if v.ID != "small-mlx" || v.Engine != "omlx" || v.Evidence != nil || len(v.RecommendedArgs) != 0 || v.RecommendedContext != 0 {
		t.Fatalf("unexpected projected variant or borrowed MLX data: %+v", v)
	}
	original := snap.Families[0].Variants[1]
	if original.Engine != "mlx-lm" || original.Evidence == nil || len(original.RecommendedArgs) == 0 || v.URL != original.URL {
		t.Fatal("engine projection must preserve the original catalog and download source")
	}
	if matches, _ := s.filterCatalogFamilies(snap.Families, st, "small-gguf", "en"); len(matches) != 0 {
		t.Fatal("excluded variants must not satisfy a search")
	}
	st.engineFilter = "mlx-lm"
	matches, _ := s.filterCatalogFamilies(snap.Families, st, "small-mlx", "en")
	if len(matches) != 1 || matches[0].BestVariant.Evidence != original.Evidence {
		t.Fatal("matching engine lost its own evidence")
	}
}

func TestCatalogEngineFilterDoesNotReuseDifferentBackend(t *testing.T) {
	v := inferyard.ModelCatalogVariant{
		ID: "ordinary", Format: "gguf", Engine: "llama-cpp", Fit: inferyard.ModelCatalogFit{Backend: "cuda"},
		Evidence:        &inferyard.ModelCatalogEvidence{ReasoningMode: "on", Engine: "llama.cpp", Backends: []string{"cuda"}, SpeedTPS: ptr(50.0)},
		RecommendedArgs: []string{"--gpu-only"}, RecommendedContext: 8192,
	}
	fam := engineTestFamily("Test", "Qwen3", v)
	got, ok := catalogFamilyForEngine(fam, v.Engine, []core.EngineAsset{{Family: v.Engine, Backend: "cpu"}})
	if !ok || got.BestVariant.Evidence != nil || len(got.BestVariant.RecommendedArgs) > 0 || got.BestVariant.RecommendedContext != 0 {
		t.Fatalf("CPU build inherited GPU-specific data: %+v", got.BestVariant)
	}
}

func TestCatalogEngineFilterBundledVariantsMatchInstalledEngines(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	hw := json.RawMessage(`{"hardware":{"platform":"Darwin","architecture":"arm64","memory_total_bytes":68719476736}}`)
	snap, ok := core.EvaluateBundledModelCatalog(hw)
	if !ok || len(snap.Families) == 0 {
		t.Fatal("expected bundled catalog")
	}
	engines := []core.EngineAsset{
		{Name: "upstream", Family: "llama-cpp", Version: "b12973", Distribution: "ggml-org"},
		{Name: "fork", Family: "llama-cpp", Version: "b12232", Distribution: "PrismML"},
		{Name: "mlx", Family: "mlx-lm", Backend: "metal"}, {Name: "server", Family: "omlx", Backend: "metal"},
		{Name: "metal", Family: "vllm", Backend: "metal"}, {Name: "cuda", Family: "vllm", Backend: "cuda"},
		{Name: "poly", Family: "polystrata"}, {Name: "strata", Family: "strata"}, {Name: "ninfer", Family: "ninfer"},
	}
	s := newRegistryState("models", engines, nil)
	covered := map[string]bool{}
	var total int
	for _, fam := range snap.Families {
		total += len(fam.Variants)
		for _, v := range fam.Variants {
			model := core.CatalogVariantModel(fam, v)
			options := s.standaloneEngineOptions(model)
			if len(options) == 0 {
				t.Errorf("no engine supports %s (%s)", v.ID, v.Format)
			}
			for _, eng := range engines {
				projected, found := catalogFamilyForEngine(engineTestFamily(fam.Title, fam.Architecture, v), eng.Family, []core.EngineAsset{eng})
				if found != hasSelectOption(options, eng.Name) {
					t.Errorf("%s, %s: filter=%v, launch options=%v", v.ID, eng.Name, found, options)
				}
				if found && projected.BestVariant.Engine == core.CatalogVariantEngineFamily(v) {
					covered[v.ID] = true
				}
			}
		}
	}
	if len(covered) != total {
		t.Fatalf("only %d/%d variants matched their catalog engines", len(covered), total)
	}
	t.Logf("verified %d catalog variants across %d engine builds", total, len(engines))
}
