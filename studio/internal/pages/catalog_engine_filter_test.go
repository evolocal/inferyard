package pages

import (
	"encoding/json"
	"slices"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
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

func TestCatalogEngineFilterZeroModelStrataFlow(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	s := readyState("engines")
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	s.registry = core.Registry{
		Engines: []core.EngineAsset{
			{Name: "Strata · v0.2.26", Family: inferyard.StrataFamily, Backend: "metal", Version: "v0.2.26", Path: "/engines/strata/installation.json", Managed: true},
			{Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Version: "b12977", Distribution: "ggml-org", Path: "/engines/llama-server", Managed: true},
		},
	}

	snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
	if len(snap.Families) == 0 {
		t.Fatal("expected bundled model catalog")
	}

	// Engine filter dropdown omits zero-match families like Strata unless already selected.
	famsAll := s.catalogEngineFilterFamilies("local", snap, "all")
	if slices.Contains(famsAll, inferyard.StrataFamily) {
		t.Fatalf("engine filter options should omit zero-model Strata: %v", famsAll)
	}
	if !slices.Contains(famsAll, "llama-cpp") || !slices.Contains(famsAll, inferyard.PolystrataFamily) {
		t.Fatalf("engine filter options should keep families with catalog models: %v", famsAll)
	}
	if famsActive := s.catalogEngineFilterFamilies("local", snap, inferyard.StrataFamily); !slices.Contains(famsActive, inferyard.StrataFamily) {
		t.Fatalf("engine filter options must retain active selection: %v", famsActive)
	}

	// Installed Engines row disables Supported Models (0) for Strata with guidance tooltip and keeps llama.cpp enabled.
	tt := renderThemed(s.view, 1280, 1400)
	strataBtnLabel := l10n.TRf("models.engine.action.supported_models_label", "name", "Strata")
	strataBtn, ok := tt.AccessNamed(strataBtnLabel)
	if !ok {
		t.Fatalf("missing Strata supported models button %q; texts=%v", strataBtnLabel, tt.Texts())
	}
	if !strataBtn.Disabled {
		t.Fatalf("expected Strata 0-model button to be disabled, got enabled")
	}
	if wantDesc := l10n.TR("models.catalog.engine.strata_empty_desc"); strataBtn.Description != wantDesc {
		t.Fatalf("unexpected Strata disabled guidance description: got %q, want %q", strataBtn.Description, wantDesc)
	}
	click(t, tt, strataBtnLabel)
	tt.Frame()
	if s.selected != "engines" {
		t.Fatalf("clicking disabled Strata supported-models button navigated to %q", s.selected)
	}

	llamaBtnLabel := l10n.TRf("models.engine.action.supported_models_label", "name", "llama.cpp")
	click(t, tt, llamaBtnLabel)
	tt.Frame()
	if s.selected != "models" || s.modelsTab != modelsTabDownloadable || s.modelCatalog.engineFilter != "llama-cpp" {
		t.Fatalf("expected llama.cpp supported-models button to open downloadable models filtered to llama-cpp, got selected=%q tab=%d filter=%q", s.selected, s.modelsTab, s.modelCatalog.engineFilter)
	}

	// Direct Strata filter renders Strata-specific empty guidance and recovers via Browse All Models.
	s.browseModels(inferyard.StrataFamily, "")
	s.notify()
	tt.Frame()
	if !tt.HasText(l10n.TR("models.catalog.engine.strata_empty_title")) || !tt.HasText(l10n.TR("models.catalog.engine.strata_empty_desc")) {
		t.Fatalf("expected Strata-specific empty state guidance, got texts=%v", tt.Texts())
	}
	click(t, tt, l10n.TR("models.catalog.browse_all"))
	tt.Frame()
	if s.modelCatalog.engineFilter != "all" {
		t.Fatalf("expected Browse All Models to clear Strata filter, got %q", s.modelCatalog.engineFilter)
	}
}
