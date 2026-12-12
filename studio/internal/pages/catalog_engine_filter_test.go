package pages

import (
	"encoding/json"
	"testing"

	"github.com/egoist/mygo/ui"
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

func TestSupportedModelsOpensFilteredCatalogAndDrawer(t *testing.T) {
	for _, locale := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(locale, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(locale))
			checkSupportedModelsNavigation(t)
		})
	}
}

func TestSupportedModelsActionsAndVersionFilterLayout(t *testing.T) {
	for _, locale := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(locale, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(locale))
			setTestFontSize(t, core.FontSizeLarger)
			const name = "llama-cpp-b12973-macos-arm64-metal-long-installation-name"
			s := newRegistryState("engines", []core.EngineAsset{
				{Name: name, Family: "llama-cpp", Version: "b12973", Backend: "metal", Managed: true, Deletable: true, Path: "/engines/current"},
				{Name: "old", Family: "llama-cpp", Version: "b12893", Backend: "metal", Managed: true, Deletable: true, Path: "/engines/old"},
				{Name: "server", Family: "omlx", Version: "0.8.6", Backend: "metal", Managed: true, Deletable: true, Path: "/engines/server"},
			}, nil)
			st := s.ensureModelCatalogUI()
			st.snapshots["local"] = engineTestCatalog()
			tt := renderThemed(s.view, 1280, 900)
			action := func(target string) string {
				return l10n.TRf("models.engine.action.supported_models_label", "name", target)
			}
			for _, width := range []int{1280, 800} {
				tt.SetSize(width, 800)
				tt.Frame()
				assertNoVisibleControlOverflowsWidth(t, tt, float32(width))
				assertRectAlignedX(t, "engine navigation", requireFind(t, tt, action("llama.cpp")), requireFind(t, tt, action("oMLX")))
			}
			click(t, tt, l10n.TRf("models.engine.expand_versions_label", "name", "llama.cpp", "count", "2"))
			tt.Frame()
			assertRectAlignedX(t, "version navigation", requireFind(t, tt, action(name)), requireFind(t, tt, action("old")))
			click(t, tt, action(name))
			tt.Frame()
			assertNoVisibleControlOverflowsWidth(t, tt, 800)
			if countText(tt, "b12973") == 0 || countText(tt, name) != 0 {
				t.Fatal("version chip should display the short build number")
			}
			clear := l10n.TRf("models.catalog.engine.clear_version", "name", name)
			version := requireFind(t, tt, clear)
			engine := requireFind(t, tt, l10n.TR("models.catalog.engine.label"))
			if !almostEq(version.Y+version.H/2, engine.Y+engine.H/2, 1) || version.X < engine.X+engine.W {
				t.Fatalf("version must stay next to its engine: filter=%+v version=%+v", engine, version)
			}
			assertHoverTooltipState(t, tt, version, name, true)
			click(t, tt, clear)
			tt.Frame()
			if st.engineFilter != "llama-cpp" || st.engineName != "" {
				t.Fatal("clearing a specific version must keep the engine filter")
			}
		})
	}
}

func checkSupportedModelsNavigation(t *testing.T) {
	t.Helper()
	s := newRegistryState("engines", []core.EngineAsset{{Name: "local-server", Family: "omlx", Backend: "metal"}}, nil)
	st := s.ensureModelCatalogUI()
	st.snapshots["local"] = engineTestCatalog()
	st.engineFilter, st.curationFilter, st.intentFilter, st.onlyCompatible, st.batchPlanOpen = "ninfer", "pending", "coding", true, true
	s.modelLibrary.catalogQuery, s.modelLibrary.catalogPage = "unrelated", 9
	tt := renderThemed(s.view, 1024, 1600)
	click(t, tt, l10n.TRf("models.engine.action.supported_models_label", "name", "oMLX"))
	tt.Frame()
	if s.selected != "models" || s.modelsTab != modelsTabDownloadable || st.engineFilter != "omlx" ||
		st.curationFilter != "all" || st.intentFilter != "all" || st.onlyCompatible || st.batchPlanOpen ||
		s.modelLibrary.catalogQuery != "" || s.modelLibrary.catalogPage != 0 {
		t.Fatalf("wrong catalog destination or stale filters: %s/%d, %+v", s.selected, s.modelsTab, s.modelLibrary)
	}
	if got := requireRole(t, tt, ui.RolePopUpButton, l10n.TR("models.catalog.engine.label")).Value; got != "oMLX" {
		t.Fatalf("engine filter reads %q", got)
	}
	requireTexts(t, tt, "Mixed Formats")
	requireNoTexts(t, tt, "New Architecture", "Special Quantization", l10n.TRf("models.catalog.batch.action", "count", 1))
	click(t, tt, l10n.TRf("models.catalog.variants_aria", "model", "Mixed Formats", "count", 1))
	tt.Frame()
	if !st.drawerOpen || st.drawerVariantID != "small-mlx" || st.drawerNodeKey != "local" {
		t.Fatalf("wrong variant drawer: %q, %q", st.drawerNodeKey, st.drawerVariantID)
	}
	requireRole(t, tt, ui.RoleButton, "4-bit omlx")
	requireNoRole(t, tt, ui.RoleButton, "Q4_K_M llama-cpp")
	requireNoTexts(t, tt, "0K", "8K", l10n.TR("models.catalog.drawer.args_heading"))
	st.drawerOpen = false
	tt.Frame()
	click(t, tt, l10n.TR("models.catalog.engine.label"))
	tt.Frame()
	click(t, tt, l10n.TR("models.catalog.engine.all"))
	tt.Frame()
	requireTexts(t, tt, "New Architecture", "Special Quantization")
	requireRole(t, tt, ui.RoleButton, l10n.TRf("models.catalog.variants_aria", "model", "Mixed Formats", "count", 2))
}

func TestSupportedModelsGroupAndVersionUseInstalledBuilds(t *testing.T) {
	engines := []core.EngineAsset{
		{Name: "old", Version: "b12968", Family: "llama-cpp", Distribution: "ggml-org"},
		{Name: "recent", Family: "llama-cpp", Distribution: "ggml-org"},
		{Name: "fork", Family: "llama-cpp", Distribution: "PrismML", Version: "b12232"},
	}
	s := newRegistryState("engines", engines, nil)
	s.checks.Engines["recent"] = core.EngineEligibility{State: core.EngineCheckEligible, Release: "b12969"}
	s.checks.Engines["fork"] = core.EngineEligibility{State: core.EngineCheckIneligible}
	st := s.ensureModelCatalogUI()
	st.snapshots["local"] = engineTestCatalog()
	tt := renderThemed(s.view, 1280, 1600)
	click(t, tt, l10n.TRf("models.engine.expand_versions_label", "name", "llama.cpp", "count", "3"))
	tt.Frame()
	click(t, tt, l10n.TRf("models.engine.action.supported_models_label", "name", "old"))
	tt.Frame()
	requireTexts(t, tt, "Mixed Formats")
	requireNoTexts(t, tt, "New Architecture", "Special Quantization")
	click(t, tt, l10n.TRf("models.catalog.engine.clear_version", "name", "old"))
	tt.Frame()
	requireTexts(t, tt, "Mixed Formats", "New Architecture")
	requireNoTexts(t, tt, "Special Quantization")
	s.navigateTo("engines", "")
	s.checks = eligibleChecks(engines...)
	tt.Frame()
	click(t, tt, l10n.TRf("models.engine.action.supported_models_label", "name", "llama.cpp"))
	tt.Frame()
	requireTexts(t, tt, "Mixed Formats", "Special Quantization")
	requireNoTexts(t, tt, "New Architecture")
}

func TestSupportedModelsRemoteEngineUsesRemoteBackend(t *testing.T) {
	s := remoteFormTestState("engines", true)
	s.registry.Engines = []core.EngineAsset{{Name: "vllm", Family: "vllm", Backend: "metal"}}
	s.nodes.snapshots[0].AssetsSnapshot.Parsed = &inferyard.AssetScan{
		Engines: []inferyard.ScannedEngine{{Family: "vllm", Backend: "cuda", Path: "/engine/vllm"}},
	}
	s.nodes.snapshots[0].DeviceSnapshot.Snapshot = json.RawMessage(`{"hardware":{"platform":"Linux"}}`)
	st := s.ensureModelCatalogUI()
	st.snapshots["node-a"] = engineTestCatalog()
	tt := renderThemed(s.view, 1280, 1600)
	click(t, tt, l10n.TRf("models.engine.action.supported_models_label", "name", "vLLM"))
	tt.Frame()
	if s.nodes.activeID != "node-a" || st.engineFilter != "vllm" || s.modelsTab != modelsTabDownloadable {
		t.Fatalf("lost remote selection: %q, %q", s.nodes.activeID, st.engineFilter)
	}
	requireNoTexts(t, tt, "Mixed Formats", "New Architecture")
	requireTexts(t, tt, l10n.TRf("models.catalog.engine.no_matches", "name", "vLLM"))
	click(t, tt, l10n.TR("models.catalog.browse_all"))
	tt.Frame()
	requireTexts(t, tt, "Mixed Formats", "New Architecture")
	s.browseModels("vllm", "")
	s.nodes.snapshots[0].AssetsSnapshot.Parsed.Engines[0].Backend = "metal"
	tt.Frame()
	requireTexts(t, tt, "Mixed Formats")
	s.resetTargetTransientSelections()
	if st.engineFilter != "all" || st.engineName != "" {
		t.Fatal("engine scope leaked across machines")
	}
}

func TestSupportedModelsRemoteDrawerUsesDownloadedModel(t *testing.T) {
	s := remoteFormTestState("models", true)
	s.nodes.snapshots[0].Record.Platform = "windows/amd64"
	s.nodes.snapshots[0].AssetsSnapshot.Parsed = &inferyard.AssetScan{
		Models:  []inferyard.ScannedModel{{Name: "weights", Path: `D:\models\small.gguf`, Format: "gguf", Available: true}},
		Engines: []inferyard.ScannedEngine{{Family: "llama-cpp", Backend: "cuda", Path: `D:\engine\llama-server.exe`}},
	}
	st := s.ensureModelCatalogUI()
	snap := engineTestCatalog()
	snap.Families = snap.Families[:1]
	st.snapshots["node-a"] = snap
	s.browseModels("llama-cpp", "")
	tt := renderThemed(s.view, 1200, 1100)
	requireTexts(t, tt, l10n.TR("models.catalog.spot.engine_badge"))
	open := l10n.TRf("models.catalog.variants_aria", "model", "Mixed Formats", "count", 1)
	click(t, tt, open)
	tt.Frame()
	download := l10n.TRf("downloads.model_drawer.download_this_label", "id", "small-gguf")
	requireNoRole(t, tt, ui.RoleButton, download)
	// A scanned file alone does not make a platform-specific preset usable.
	v := &snap.Families[0].Variants[0]
	v.Fit.Level = "incompatible"
	tt.Frame()
	requireNoRole(t, tt, ui.RoleButton, download)
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("overview.rec.action.run_now"))
	v.Fit.Level = "optimal"
	tt.Frame()
	click(t, tt, l10n.TR("overview.rec.action.configure_run"))
	tt.Frame()
	if st.drawerOpen || !s.serviceParams.open || s.serviceParams.model != "weights" || s.serviceParams.engine != "llama-cpp" || s.activeNodeID() != "node-a" {
		t.Fatalf("wrong remote preset: %q / %q on %q", s.serviceParams.model, s.serviceParams.engine, s.activeNodeID())
	}
}

func TestSupportedModelsConfigureUsesSelectedVersionAndScannedWeights(t *testing.T) {
	engines := []core.EngineAsset{
		{Name: "older server", Family: "omlx", Version: "0.8.4", Backend: "metal"},
		{Name: "default server", Family: "omlx", Version: "0.8.5", Backend: "metal", IsDefault: true},
	}
	m := core.ModelAsset{
		Name: "test-small", Format: "directory", QuantFormat: "mlx", Available: true,
		SourceURL: "https://example.com/org/small", Path: "/models/test-small",
	}
	s := newRegistryState("engines", engines, []core.ModelAsset{m})
	st := s.ensureModelCatalogUI()
	st.snapshots["local"] = engineTestCatalog()
	tt := renderThemed(s.view, 1180, 1300)
	click(t, tt, l10n.TRf("models.engine.expand_versions_label", "name", "oMLX", "count", "2"))
	tt.Frame()
	click(t, tt, l10n.TRf("models.engine.action.supported_models_label", "name", "older server"))
	tt.Frame()
	open := l10n.TRf("models.catalog.variants_aria", "model", "Mixed Formats", "count", 1)
	click(t, tt, open)
	tt.Frame()
	configure := l10n.TR("overview.rec.action.configure_run")
	requireRole(t, tt, ui.RoleButton, l10n.TR("overview.rec.action.run_now"))
	click(t, tt, configure)
	tt.Frame()
	if st.drawerOpen || !s.serviceParams.open || s.serviceParams.engine != "older server" ||
		s.serviceParams.model != m.Name || s.serviceParams.extraArgsText != "" {
		t.Fatalf("wrong model, version or copied arguments: %q, %q, %q", s.serviceParams.model, s.serviceParams.engine, s.serviceParams.extraArgsText)
	}
	s.serviceParams.open = false
	s.registry.Models[0].QuantFormat = "hf_quant"
	tt.Frame()
	click(t, tt, open)
	tt.Frame()
	requireNoRole(t, tt, ui.RoleButton, configure)
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("overview.rec.action.run_now"))
}
