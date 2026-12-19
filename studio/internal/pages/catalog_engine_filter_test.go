package pages

import (
	"encoding/json"
	"slices"
	"strings"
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
	got, ok := catalogFamilyForEngineOnPlatform(fam, v.Engine, []core.EngineAsset{{Family: v.Engine, Backend: "cpu"}}, false)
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
				projected, found := catalogFamilyForEngineOnPlatform(engineTestFamily(fam.Title, fam.Architecture, v), eng.Family, []core.EngineAsset{eng}, false)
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

func TestCatalogEngineFilterStrataMatchesQwen4AndInstalledModels(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	s := readyState("engines")
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	strataEng := core.EngineAsset{Name: "Strata · v0.2.26", Family: inferyard.StrataFamily, Backend: "metal", Version: "v0.2.26", Path: "/engines/strata/installation.json", Managed: true}
	llamaEng := core.EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Version: "b12977", Distribution: "ggml-org", Path: "/engines/llama-server", Managed: true}
	qwen4GGUF := core.ModelAsset{Name: "Qwen4-35B-A3B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/models/Qwen4-35B-A3B-Q4_K_M.gguf", Available: true}
	qwen4REAP := core.ModelAsset{Name: "Qwen4-27B-A3B-Heretic-REAP-IQ4_XS.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/models/Qwen4-27B-A3B-Heretic-REAP-IQ4_XS.gguf", Available: true}
	qwen4MTP := core.ModelAsset{Name: "mtp-Qwen4-35B-A3B-Q8_0.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/models/mtp-Qwen4-35B-A3B-Q8_0.gguf", Available: true}
	strataPack := core.ModelAsset{Name: "qwen4-35b-a3b-balanced", Format: "strata_pack", PackFamily: inferyard.StrataFamily, Path: "/models/strata/balanced", Available: true}
	gemmaGGUF := core.ModelAsset{Name: "Gemma-4-26B.gguf", Format: "gguf", Architecture: "gemma4", Path: "/models/Gemma-4-26B.gguf", Available: true}
	s.registry = core.Registry{
		Engines: []core.EngineAsset{strataEng, llamaEng},
		Models:  []core.ModelAsset{strataPack, qwen4GGUF, qwen4REAP, qwen4MTP, gemmaGGUF},
	}

	if !compatibleBenchmarkEngine(qwen4GGUF, strataEng) || compatibleBenchmarkEngine(qwen4REAP, strataEng) || compatibleBenchmarkEngine(qwen4MTP, strataEng) {
		t.Fatal("benchmark engine compatibility for Strata Qwen4 GGUF mismatch")
	}

	snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
	if len(snap.Families) == 0 {
		t.Fatal("expected bundled model catalog")
	}

	// Strata now appears in catalogEngineFilterFamilies with Qwen4-35B-A3B families (excluding REAP 27B).
	famsAll := s.catalogEngineFilterFamilies("local", snap, "all")
	if !slices.Contains(famsAll, inferyard.StrataFamily) || !slices.Contains(famsAll, "llama-cpp") || !slices.Contains(famsAll, inferyard.PolystrataFamily) {
		t.Fatalf("engine filter options should include Strata, llama-cpp, and PolyStrata: %v", famsAll)
	}
	strataCatalogCount := s.cachedSupportedModelsCount("local", snap, inferyard.StrataFamily, "")
	if strataCatalogCount <= 0 {
		t.Fatalf("expected Strata bundled catalog matches > 0, got %d", strataCatalogCount)
	}
	var strataFamIDs []string
	for _, fam := range snap.Families {
		if _, ok := catalogFamilyForEngineOnPlatform(fam, inferyard.StrataFamily, []core.EngineAsset{strataEng}, s.activeTargetIsDarwin()); ok {
			strataFamIDs = append(strataFamIDs, fam.ID)
		}
	}
	if slices.Contains(strataFamIDs, "qwen4-27b-a3b-heretic-reap") {
		t.Fatalf("Strata catalog matches must exclude REAP 27B: %v", strataFamIDs)
	}
	t.Logf("Strata bundled catalog families (%d): %v", strataCatalogCount, strataFamIDs)

	if gotInst := s.cachedInstalledModelsCount("local", inferyard.StrataFamily, ""); gotInst != 2 {
		t.Fatalf("expected 2 local Strata-compatible models (pack + Qwen4-35B GGUF), got %d", gotInst)
	}

	// Engines page shows BOTH Installed (2) and Supported Models (M) buttons for Strata.
	tt := renderThemed(s.view, 1280, 1400)
	defer tt.Close()
	strataInstLabel := l10n.TRf("models.engine.action.installed_models_label", "name", "Strata")
	strataSupLabel := l10n.TRf("models.engine.action.supported_models_label", "name", "Strata")
	instBtn, ok := tt.AccessNamed(strataInstLabel)
	if !ok || instBtn.Disabled {
		t.Fatalf("expected enabled Strata installed-models button %q; ok=%v disabled=%v texts=%v", strataInstLabel, ok, instBtn.Disabled, tt.Texts())
	}
	supBtn, ok := tt.AccessNamed(strataSupLabel)
	if !ok || supBtn.Disabled {
		t.Fatalf("expected enabled Strata supported-models button %q; ok=%v disabled=%v texts=%v", strataSupLabel, ok, supBtn.Disabled, tt.Texts())
	}
	llamaSupLabel := l10n.TRf("models.engine.action.supported_models_label", "name", "llama.cpp")
	llamaSupBtn, ok := tt.AccessNamed(llamaSupLabel)
	if !ok || llamaSupBtn.Disabled {
		t.Fatalf("expected enabled llama.cpp supported-models button %q", llamaSupLabel)
	}
	assertCloseFloat(t, "Strata installed button height vs supported", instBtn.Bounds.H, supBtn.Bounds.H, 0.5)
	assertCloseFloat(t, "Strata installed button centerY vs supported", instBtn.Bounds.Y+instBtn.Bounds.H/2, supBtn.Bounds.Y+supBtn.Bounds.H/2, 0.5)
	assertCloseFloat(t, "Strata supported rightX vs llama.cpp supported", supBtn.Bounds.X+supBtn.Bounds.W, llamaSupBtn.Bounds.X+llamaSupBtn.Bounds.W, 0.5)

	// Clicking Installed (2) jumps to Models -> Installed filtered to Strata showing pack + Qwen4-35B GGUF only.
	click(t, tt, strataInstLabel)
	tt.Frame()
	if s.selected != "models" || s.modelsTab != modelsTabInstalled || s.modelLibrary.installedEngineFilter != inferyard.StrataFamily {
		t.Fatalf("expected Strata installed button to open Installed tab filtered to strata, got selected=%q tab=%d filter=%q", s.selected, s.modelsTab, s.modelLibrary.installedEngineFilter)
	}
	if !tt.HasText(strataPack.Name) || !tt.HasText(qwen4GGUF.Name) {
		t.Fatalf("expected Strata pack and Qwen4-35B GGUF visible on Installed tab; texts=%v", tt.Texts())
	}
	if tt.HasText(gemmaGGUF.Name) || tt.HasText(qwen4REAP.Name) {
		t.Fatalf("non-Strata models must be filtered out on Installed tab; texts=%v", tt.Texts())
	}

	// Navigating back to Engines and clicking Supported Models (M) jumps to Models -> Downloadable filtered to Strata.
	s.navigateTo("engines", "")
	s.notify()
	tt.Frame()
	click(t, tt, strataSupLabel)
	tt.Frame()
	if s.selected != "models" || s.modelsTab != modelsTabDownloadable || s.modelCatalog.engineFilter != inferyard.StrataFamily {
		t.Fatalf("expected Strata supported-models button to open Downloadable tab filtered to strata, got selected=%q tab=%d filter=%q", s.selected, s.modelsTab, s.modelCatalog.engineFilter)
	}
}

func TestCatalogEngineFilterZeroModelStrataFlow(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	s := readyState("engines")
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	strataEng := core.EngineAsset{Name: "Strata · v0.2.26", Family: inferyard.StrataFamily, Backend: "metal", Version: "v0.2.26", Path: "/engines/strata/installation.json", Managed: true}
	llamaEng := core.EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Version: "b12977", Distribution: "ggml-org", Path: "/engines/llama-server", Managed: true}
	strataPack := core.ModelAsset{Name: "qwen4-35b-a3b-balanced", Format: "strata_pack", PackFamily: inferyard.StrataFamily, Path: "/models/strata/balanced", Available: true}
	s.registry = core.Registry{
		Engines: []core.EngineAsset{strataEng, llamaEng},
		Models:  []core.ModelAsset{strataPack},
	}

	// Seed a non-matching catalog snapshot (only Qwen3 GGUF -> 0 catalog matches for Strata).
	nonStrataSnap := inferyard.ModelCatalogSnapshot{
		Families: []inferyard.ModelCatalogFamily{
			engineTestFamily("Qwen3-8B", "Qwen3", inferyard.ModelCatalogVariant{
				ID: "qwen3-8b-q4", Engine: "llama-cpp", Format: "gguf", Quantization: "Q4_K_M",
				URL: "https://example.com/qwen3-8b.gguf", Fit: inferyard.ModelCatalogFit{Level: "optimal", Backend: "metal"},
			}),
		},
	}
	st := s.ensureModelCatalogUI()
	st.snapshots["local"] = nonStrataSnap
	st.snapshotHashes["local"] = ""

	// (a) 0 catalog matches + 1 installed model -> single right-aligned button is ENABLED with Installed (1) and jumps to Installed tab.
	tt := renderThemed(s.view, 1280, 1400)
	defer tt.Close()
	strataBtnLabel := l10n.TRf("models.engine.action.supported_models_label", "name", "Strata")
	strataBtn, ok := tt.AccessNamed(strataBtnLabel)
	if !ok || strataBtn.Disabled {
		t.Fatalf("expected enabled installed-fallback button %q when catalog=0 and installed=1; ok=%v disabled=%v", strataBtnLabel, ok, strataBtn.Disabled)
	}
	if !tt.HasText(l10n.TRf("models.engine.action.installed_count", "count", 1)) {
		t.Fatalf("expected fallback button label Installed (1), got texts=%v", tt.Texts())
	}
	llamaBtn, ok := tt.AccessNamed(l10n.TRf("models.engine.action.supported_models_label", "name", "llama.cpp"))
	if !ok {
		t.Fatalf("missing llama.cpp supported models button")
	}
	assertCloseFloat(t, "Strata fallback rightX vs llama.cpp supported", strataBtn.Bounds.X+strataBtn.Bounds.W, llamaBtn.Bounds.X+llamaBtn.Bounds.W, 0.5)
	assertCloseFloat(t, "Strata fallback height vs llama.cpp supported", strataBtn.Bounds.H, llamaBtn.Bounds.H, 0.5)
	click(t, tt, strataBtnLabel)
	tt.Frame()
	if s.selected != "models" || s.modelsTab != modelsTabInstalled || s.modelLibrary.installedEngineFilter != inferyard.StrataFamily {
		t.Fatalf("expected fallback button to open Installed tab filtered to strata, got selected=%q tab=%d filter=%q", s.selected, s.modelsTab, s.modelLibrary.installedEngineFilter)
	}

	// (b) 0 catalog matches + 0 installed models -> engine filter omits Strata unless active, button disabled with empty tooltip, direct filter recovers via Browse All.
	s.registry.Models = nil
	s.navigateTo("engines", "")
	s.notify()
	tt.Frame()
	famsAll := s.catalogEngineFilterFamilies("local", nonStrataSnap, "all")
	if slices.Contains(famsAll, inferyard.StrataFamily) {
		t.Fatalf("engine filter options should omit zero-model Strata: %v", famsAll)
	}
	if famsActive := s.catalogEngineFilterFamilies("local", nonStrataSnap, inferyard.StrataFamily); !slices.Contains(famsActive, inferyard.StrataFamily) {
		t.Fatalf("engine filter options must retain active selection: %v", famsActive)
	}
	strataBtn, ok = tt.AccessNamed(strataBtnLabel)
	if !ok || !strataBtn.Disabled {
		t.Fatalf("expected Strata 0-catalog 0-installed button to be disabled; ok=%v disabled=%v", ok, strataBtn.Disabled)
	}
	if wantDesc := l10n.TR("models.catalog.engine.strata_empty_desc"); strataBtn.Description != wantDesc {
		t.Fatalf("unexpected Strata disabled guidance description: got %q, want %q", strataBtn.Description, wantDesc)
	}
	click(t, tt, strataBtnLabel)
	tt.Frame()
	if s.selected != "engines" {
		t.Fatalf("clicking disabled Strata supported-models button navigated to %q", s.selected)
	}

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

func TestInstalledModelsEngineFilterVersionSwitchingAndEmptyRecovery(t *testing.T) {
	s := readyState("models")
	s.modelsTab = modelsTabInstalled
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	llamaOld := core.EngineAsset{Name: "llama.cpp · b12232", Family: "llama-cpp", Backend: "metal", Version: "b12232", Distribution: "ggml-org", Path: "/engines/llama-old"}
	llamaNew := core.EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Version: "b12977", Distribution: "ggml-org", Path: "/engines/llama-new"}
	strataEng := core.EngineAsset{Name: "Strata · v0.2.26", Family: inferyard.StrataFamily, Backend: "metal", Version: "v0.2.26", Path: "/engines/strata/installation.json"}
	qwen4 := core.ModelAsset{Name: "Qwen4-35B-A3B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/models/qwen4.gguf", Available: true}
	gemma := core.ModelAsset{Name: "Gemma-4-26B.gguf", Format: "gguf", Architecture: "gemma4", Path: "/models/gemma4.gguf", Available: true}
	s.registry = core.Registry{
		Engines: []core.EngineAsset{llamaOld, llamaNew, strataEng},
		Models:  []core.ModelAsset{qwen4, gemma},
	}

	// Pinning to old llama.cpp b12232 with a search query hides Qwen4 and preserves the query on version switch.
	s.modelLibrary.installedEngineFilter = "llama-cpp"
	s.modelLibrary.installedEngineName = llamaOld.Name
	s.modelLibrary.installedQuery = "Qwen4"

	tt := renderThemed(s.view, 1280, 1400)
	defer tt.Close()
	if !tt.HasText(l10n.TRf("models.installed.engine.no_matches", "name", llamaOld.Name)) {
		t.Fatalf("expected empty installed state for b12232 + Qwen4 query; texts=%v", tt.Texts())
	}

	// Switch to llama.cpp b12977 -> preserves installedQuery="Qwen4" and now matches Qwen4-35B-A3B.
	click(t, tt, l10n.TRf("models.catalog.engine.version", "name", llamaNew.Name))
	tt.Frame()
	if s.modelLibrary.installedEngineName != llamaNew.Name || s.modelLibrary.installedQuery != "Qwen4" {
		t.Fatalf("switching installed engine version must preserve query: name=%q query=%q", s.modelLibrary.installedEngineName, s.modelLibrary.installedQuery)
	}
	if !tt.HasText(qwen4.Name) || tt.HasText(gemma.Name) {
		t.Fatalf("expected only Qwen4 visible under b12977 + Qwen4 query; texts=%v", tt.Texts())
	}

	// Clearing version pill preserves installedEngineFilter="llama-cpp" and installedQuery="Qwen4".
	click(t, tt, l10n.TRf("models.catalog.engine.clear_version", "name", llamaNew.Name))
	tt.Frame()
	if s.modelLibrary.installedEngineFilter != "llama-cpp" || s.modelLibrary.installedEngineName != "" || s.modelLibrary.installedQuery != "Qwen4" {
		t.Fatalf("clearing version pill must preserve family & query: filter=%q name=%q query=%q", s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedQuery)
	}

	// Empty state with engine filter only (no query) recovers via Show All Installed.
	s.modelLibrary.installedQuery = ""
	s.modelLibrary.installedEngineFilter = "mlx-lm"
	s.notify()
	tt.Frame()
	if !tt.HasText(l10n.TRf("models.installed.engine.no_matches", "name", engineFamilyTitle("mlx-lm", "mlx-lm"))) {
		t.Fatalf("expected mlx-lm empty installed state; texts=%v", tt.Texts())
	}
	click(t, tt, l10n.TR("models.installed.show_all"))
	tt.Frame()
	if s.modelLibrary.installedEngineFilter != "all" || !tt.HasText(qwen4.Name) || !tt.HasText(gemma.Name) {
		t.Fatalf("Show All Installed must clear filter and restore all models: filter=%q", s.modelLibrary.installedEngineFilter)
	}

	// Switching target node resets installed engine filter state.
	s.modelLibrary.installedEngineFilter = inferyard.StrataFamily
	s.modelLibrary.installedEngineName = strataEng.Name
	s.modelLibrary.installedPage = 2
	s.resetTargetTransientSelections()
	if s.modelLibrary.installedEngineFilter != "all" || s.modelLibrary.installedEngineName != "" || s.modelLibrary.installedPage != 0 {
		t.Fatalf("resetTargetTransientSelections did not reset installed filter state: %+v", s.modelLibrary)
	}
}

func TestStrataUninstalledDarwinExcludesGSQAndInstalledFilterMatchesAvailability(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	gsq := core.ModelAsset{
		Name: "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-Strata-00001-of-00002.gguf", Format: "gguf",
		Architecture: "qwen4exp", Path: "/models/gsq/Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-Strata-00001-of-00002.gguf", Available: true,
	}
	ud := core.ModelAsset{
		Name: "Qwen4-35B-A3B-UD-IQ4_XS-00001-of-00002.gguf", Format: "gguf",
		Architecture: "qwen4exp", Path: "/models/ud/Qwen4-35B-A3B-UD-IQ4_XS-00001-of-00002.gguf", Available: true,
	}
	missingPack := core.ModelAsset{
		Name: "qwen4-35b-a3b-broken", Format: "strata_pack", PackFamily: inferyard.StrataFamily,
		Path: "/models/strata/broken.json", Available: false, Reason: "polystrata_config_model_missing",
	}

	// B2: Apple Silicon with NO Strata engine installed must still exclude Metal-unsupported GSQ variants
	// in both catalog search and installed-model filtering.
	sMac := readyState("models")
	sMac.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	sMac.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	sMac.registry = core.Registry{Models: []core.ModelAsset{gsq, ud, missingPack}}

	macSnap := sMac.modelCatalogSnapshotFor("local", sMac.device.Snapshot)
	st := &modelCatalogUIState{curationFilter: "all", intentFilter: "all", engineFilter: inferyard.StrataFamily}
	compat, excluded := sMac.filterCatalogFamilies(macSnap.Families, st, "gsq", "en")
	for _, fam := range append(compat, excluded...) {
		for _, v := range fam.Variants {
			low := strings.ToLower(v.ID + " " + v.Quantization)
			if strings.Contains(low, "gsq") && (strings.Contains(low, "iq2") || strings.Contains(low, "iq3") || strings.Contains(low, "q2kxl") || strings.Contains(low, "q2_k_xl")) {
				t.Fatalf("uninstalled Darwin Strata catalog filter must exclude Metal-unsupported GSQ variant %s", v.ID)
			}
		}
	}
	macFiltered := sMac.filterInstalledModelsWithEngine(sMac.registry.Models, "", inferyard.StrataFamily, "")
	if len(macFiltered) != 1 || macFiltered[0].Name != ud.Name {
		t.Fatalf("uninstalled Darwin Strata installed filter should match only available UD GGUF (excluding GSQ and unavailable pack), got %+v", macFiltered)
	}
	if got := sMac.cachedInstalledModelsCount("local", inferyard.StrataFamily, ""); got != len(macFiltered) {
		t.Fatalf("Engines installed count (%d) must match Installed tab filtered count (%d)", got, len(macFiltered))
	}
	// Clearing engine filter keeps unavailable assets visible for management.
	if allInstalled := sMac.filterInstalledModelsWithEngine(sMac.registry.Models, "", "all", ""); len(allInstalled) != 3 {
		t.Fatalf("unfiltered installed list must retain unavailable models, got %d", len(allInstalled))
	}

	// B2 contrast: non-Darwin (Linux CUDA) without Strata installed retains GSQ variants.
	sLinux := readyState("models")
	sLinux.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Linux","architecture":"x86_64","memory_total_bytes":68719476736,"gpus":[{"name":"NVIDIA RTX 4090","vendor":"nvidia","vram_bytes":25769803776}]}}`)
	sLinux.ensureDownloadsUI().hostPlatform = "linux/amd64"
	sLinux.registry = core.Registry{Models: []core.ModelAsset{gsq, ud}}
	linuxFiltered := sLinux.filterInstalledModelsWithEngine(sLinux.registry.Models, "", inferyard.StrataFamily, "")
	if len(linuxFiltered) != 2 {
		t.Fatalf("uninstalled Linux Strata installed filter must keep GSQ and UD variants, got %+v", linuxFiltered)
	}
	linuxSnap := sLinux.modelCatalogSnapshotFor("local", sLinux.device.Snapshot)
	lCompat, lExcluded := sLinux.filterCatalogFamilies(linuxSnap.Families, st, "gsq", "en")
	foundLinuxGSQ := false
	for _, fam := range append(lCompat, lExcluded...) {
		for _, v := range fam.Variants {
			if strings.Contains(strings.ToLower(v.ID), "gsq-rco-iq3") {
				foundLinuxGSQ = true
			}
		}
	}
	if !foundLinuxGSQ {
		t.Fatal("uninstalled Linux Strata catalog filter should retain GSQ-RCO IQ3 variants")
	}
}
