package pages

import (
	"encoding/json"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestSpotlightUsesLaunchBudgetAndKeepsCatalogIntact(t *testing.T) {
	s := newRegistryState("models", nil, nil)
	s.device.Snapshot = json.RawMessage(`{"hardware":{"apple_silicon":true,"memory_total_bytes":68719476736,"memory_available_bytes":51539607552}}`)
	v := engineTestCatalog().Families[0].Variants[1]
	v.DownloadBytes = 35463074939
	v.Fit.MemUsedBytes = 18 << 30
	fam := engineTestFamily("large", "Qwen", v)
	p := s.catalogLaunchFor(fam, v)
	if p.installed || p.ready || p.fit.MemCapBytes != 48<<30 || p.fit.MemUsedBytes < 40<<30 || p.fit.MemUsedBytes >= 41<<30 {
		t.Fatalf("unexpected pre-download budget %+v", p.fit)
	}
	eng := core.EngineAsset{Name: "local-mlx", Family: "mlx-lm", Backend: "metal"}
	m := core.ModelAsset{Name: "weights", Available: true, Format: "directory", QuantFormat: "mlx", Path: "/weights", SourceURL: v.URL, SizeBytes: &v.DownloadBytes, ResidentBytes: ptr(int64(20 << 30))}
	s.registry.Models = []core.ModelAsset{m}
	s.registry.Engines = []core.EngineAsset{eng}
	s.checks = eligibleChecks(eng)
	p = s.catalogLaunchFor(fam, v)
	budget := s.estimateLocalMemoryBudget(m.Name, eng.Name, p.opt.RecommendedContext, nil)
	if !p.ready || !p.installed || p.engine.Name != eng.Name || p.fit.MemUsedBytes != int64(budget.EstimatedGB*uiBytesPerGiB) {
		t.Fatalf("scanned launch budget %+v disagrees with card %+v", budget, p.fit)
	}
	s.device.Snapshot = json.RawMessage(`{"hardware":{"apple_silicon":true,"memory_total_bytes":68719476736,"memory_available_bytes":10737418240}}`)
	small := engineTestCatalog().Families[0].BestVariant
	small.DownloadBytes = 3 << 30
	other := engineTestFamily("small", "Qwen", small)
	snap := inferyard.ModelCatalogSnapshot{Families: []inferyard.ModelCatalogFamily{fam, other}, Spotlight: inferyard.ModelCatalogSpotlight{Primary: &inferyard.ModelCatalogSpotlightPick{FamilyID: fam.ID}, SidePicks: []inferyard.ModelCatalogSpotlightPick{{FamilyID: other.ID, Role: "fast"}}}}
	got := s.launchableSpotlight(snap)
	if got.Spotlight.Primary == nil || got.Spotlight.Primary.FamilyID != other.ID || len(got.Spotlight.SidePicks) != 0 || snap.Spotlight.Primary.FamilyID != fam.ID || snap.Spotlight.SidePicks[0].Role != "fast" || snap.Families[0].BestVariant.Fit.MemUsedBytes != 18<<30 {
		t.Fatal("unsafe primary or mutated the cached catalog")
	}
}

func testHybridFamily() inferyard.ModelCatalogFamily {
	return engineTestFamily("Qwen", "Qwen", inferyard.ModelCatalogVariant{
		ID: "qwen-pack", Engine: "polystrata", Format: "strata_pack", Quantization: "IQ3_S",
		PolystrataFamily: "qwen", PolystrataModel: "IQ3_S", DownloadBytes: 84 << 30,
		Fit: inferyard.ModelCatalogFit{Level: "hybrid", Backend: "metal", MemCapBytes: 128 << 30, MemUsedBytes: 58 << 30},
	})
}

func TestFilteredSpotlightHybridUsesAvailableHostMemory(t *testing.T) {
	eng := core.EngineAsset{Name: "polystrata", Family: "polystrata", Backend: "metal"}
	s := newRegistryState("models", []core.EngineAsset{eng}, nil)
	s.browseModels(eng.Family, "")
	fam := testHybridFamily()
	s.modelCatalog.snapshots["local"] = inferyard.ModelCatalogSnapshot{Families: []inferyard.ModelCatalogFamily{fam}}
	s.device.Snapshot = json.RawMessage(`{"hardware":{"apple_silicon":true,"memory_total_bytes":137438953472,"memory_available_bytes":17179869184}}`)
	tt := renderThemed(s.view, 1200, 1100)
	badge := l10n.TR("models.catalog.spot.engine_badge")
	requireNoTexts(t, tt, badge)
	fit := s.catalogLaunchFor(fam, fam.BestVariant).fit
	if fit.ReasonCode != "launch_memory" || fit.MemCapBytes != 16<<30 || fit.MemUsedBytes != 58<<30 {
		t.Fatalf("wrong hybrid budget: %+v", fit)
	}
	// The pack fits in host RAM even though neither its archive nor its resident estimate fits in VRAM.
	s.device.Snapshot = json.RawMessage(`{"hardware":{"memory_total_bytes":137438953472,"memory_available_bytes":68719476736,"gpu":{"devices":[{"memory_total_bytes":17179869184}]}}}`)
	tt.Frame()
	requireTexts(t, tt, badge)
}

func TestSupportedModelsRemotePolystrataUsesScannableGGUF(t *testing.T) {
	s := remoteFormTestState("engines", true)
	node := &s.nodes.snapshots[0]
	node.Record.Platform = "darwin/arm64"
	node.DeviceSnapshot.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","architecture":"arm64","apple_silicon":true,"memory_total_bytes":137438953472,"memory_available_bytes":103079215104,"gpu":{"devices":[{"vendor":"apple","name":"Apple M4 Max","metal_supported":true}]}}}`)
	const filename = "Qwen3.6-35B-A3B-UD-Q4_K_M.gguf"
	node.AssetsSnapshot.Snapshot = testNodeAssetsJSON("/models",
		[]inferyard.ScannedModel{
			{Name: "weights", Path: "/models/Qwen3.6-35B-A3B-UD-Q3_K_M.gguf", Format: "gguf", Architecture: ptr("qwen35moe"), Available: true},
			{Name: "weights", Path: "/models/" + filename, Format: "gguf", Architecture: ptr("qwen35moe"), Available: true},
		},
		[]inferyard.ScannedEngine{{Family: "polystrata", Path: "/engine/polystrata", Backend: "metal"}})
	local := s.modelCatalogSnapshotFor("local", node.DeviceSnapshot.Snapshot)
	pack, ok := findCatalogFamily(local.Families, "qwen3.8-flash-next")
	if !ok || pack.BestVariant.Format != "strata_pack" {
		t.Fatal("local catalog lost managed packs")
	}
	entry := core.CatalogEntryFromVariant(pack, pack.BestVariant, "en")
	if req := remoteCatalogModelRequest(entry, core.DownloadSourceModelScope); req.SourceURL != "" {
		t.Fatalf("sent project homepage as a download: %q", req.SourceURL)
	}
	tt := renderThemed(s.view, 1200, 1300)
	click(t, tt, l10n.TRf("models.engine.action.supported_models_label", "name", "PolyStrata"))
	tt.Frame()
	s.modelLibrary.catalogQuery = pack.Title
	tt.Frame()
	requireTexts(t, tt, l10n.TRf("models.catalog.engine.no_matches", "name", "PolyStrata"))
	requireNoTexts(t, tt, l10n.TR("models.catalog.spot.engine_badge"))
	s.modelLibrary.catalogQuery = "Qwen3.6-35B-A3B"
	tt.Frame()
	requireTexts(t, tt, l10n.TR("models.catalog.spot.engine_badge"))
	click(t, tt, l10n.TRf("models.card.launch", "engine", "PolyStrata"))
	tt.Frame()
	selected, found := s.findModelAsset(s.serviceParams.model)
	if !s.serviceParams.open || !found || selected.Path != "/models/"+filename || s.activeNodeID() != "node-a" {
		t.Fatalf("expected confirmation for Q4 on the active node, got %q", selected.Path)
	}
	req, reason := s.parseServiceParamsRequest(selected, found)
	if reason != "" || req.Model != selected.Name || req.Engine != "polystrata" {
		t.Fatalf("unexpected remote preset: %q / %q (%s)", req.Model, req.Engine, reason)
	}
}

func TestSpotlightDownloadInstallThenConfirm(t *testing.T) {
	s := newRegistryState("models", nil, nil)
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	v := engineTestCatalog().Families[0].Variants[1]
	v.RecommendedArgs = nil
	fam := engineTestFamily("Qwen", "Qwen", v)
	st := s.ensureModelCatalogUI()
	st.snapshots["local"] = inferyard.ModelCatalogSnapshot{Families: []inferyard.ModelCatalogFamily{fam}, Spotlight: inferyard.ModelCatalogSpotlight{Primary: &inferyard.ModelCatalogSpotlightPick{FamilyID: fam.ID, ArtifactID: v.ID}}}
	tt := renderThemed(s.view, 1200, 900)
	download := l10n.TRf("downloads.model_drawer.download_this_label", "id", v.ID)
	requireRole(t, tt, ui.RoleButton, download)
	m := core.ModelAsset{Name: "weights", Path: "/models/qwen", Available: true, SourceURL: v.URL, Format: "directory", QuantFormat: "mlx"}
	s.registry.Models = []core.ModelAsset{m}
	tt.Frame()
	requireNoRole(t, tt, ui.RoleButton, download)
	click(t, tt, l10n.TRf("models.card.install_engine_label", "model", m.Name, "engine", "mlx-lm"))
	tt.Frame()
	if !s.downloadsUI.engineDrawerOpen || s.downloadsUI.engineDrawerFamilyID != "mlx-lm" {
		t.Fatal("wrong install target")
	}
	s.downloadsUI.engineDrawerOpen = false
	engines := []core.EngineAsset{{Name: "mlx", Family: "mlx-lm", Backend: "metal"}, {Name: "omlx", Family: "omlx", Backend: "metal"}}
	s.registry.Engines = engines
	s.checks = eligibleChecks(engines...)
	tt.Frame()
	click(t, tt, l10n.TRf("models.card.launch", "engine", "mlx-lm"))
	tt.Frame()
	requireTexts(t, tt, l10n.TR("services.params.title.preset"))
	if !s.serviceParams.open || s.serviceParams.model != m.Name || s.serviceParams.engine != "mlx" || s.standalone.isPreparing(m.Name) {
		t.Fatal("start must open a confirmation with the recommended pair")
	}
	s.serviceParams.open = false
	setMap(&s.modelLibrary.enginePicks, s.modelEngineKey(m), "omlx")
	tt.Frame()
	click(t, tt, l10n.TRf("models.card.launch", "engine", "oMLX"))
	tt.Frame()
	if s.serviceParams.engine != "omlx" {
		t.Fatal("spotlight lost explicit choice")
	}
}

func TestFilteredSpotlightVersionSwitchRespectsSearch(t *testing.T) {
	engines := []core.EngineAsset{{Name: "new", Family: "llama-cpp", Version: "b12973", Distribution: "ggml-org"}, {Name: "old", Family: "llama-cpp", Version: "b12893", Distribution: "ggml-org"}}
	s := newRegistryState("models", engines, nil)
	s.modelsTab = modelsTabDownloadable
	st := s.ensureModelCatalogUI()
	st.snapshots["local"] = engineTestCatalog()
	st.engineFilter, st.engineName = "llama-cpp", "new"
	s.modelLibrary.catalogQuery = "New Architecture"
	tt := renderThemed(s.view, 1190, 980)
	badge := l10n.TR("models.catalog.spot.engine_badge")
	requireTexts(t, tt, badge, "New Architecture")
	click(t, tt, l10n.TRf("models.catalog.engine.version", "name", "old"))
	tt.Frame()
	requireNoTexts(t, tt, badge)
	if st.engineName != "old" || s.modelLibrary.catalogQuery != "New Architecture" {
		t.Fatal("switching versions lost the search")
	}
	click(t, tt, l10n.TRf("models.catalog.engine.version", "name", "new"))
	tt.Frame()
	requireTexts(t, tt, badge)
	if countText(tt, badge) != 1 {
		t.Fatal("expected a single recommendation")
	}
}

func TestSpotlightSpeedSourceTracksSelectedEngine(t *testing.T) {
	v := engineTestCatalog().Families[0].Variants[1]
	fam := engineTestFamily("Sample", "Qwen", v)
	m := core.ModelAsset{Name: "weights", Available: true, Format: "directory", QuantFormat: "mlx", SourceURL: v.URL, Path: "/weights"}
	engines := []core.EngineAsset{{Name: "mlx", Family: "mlx-lm", Backend: "metal"}, {Name: "other", Family: "omlx", Backend: "metal"}}
	s := newRegistryState("models", engines, []core.ModelAsset{m})
	tt := renderThemed(func(c *ui.Context) { s.renderCatalogSpotlightPrimary(c, fam, unifiedCatalogOpts{nodeKey: "local"}) }, 600, 500)
	requireTexts(t, tt, "99.1 tok/s", l10n.TR("models.catalog.metric.speed"))
	s.modelEvidence = map[string]core.ModelEvidenceSummary{m.Name: {Best: ptr(thinkingSpeedRecord("mlx-lm", 48.6))}}
	tt.Frame()
	requireTexts(t, tt, "48.6 tok/s", l10n.TR("models.catalog.metric.local_speed"))
	requireNoTexts(t, tt, "99.1 tok/s")
	setMap(&s.modelLibrary.enginePicks, s.modelEngineKey(m), "other")
	tt.Frame()
	requireNoTexts(t, tt, "99.1 tok/s", "48.6 tok/s", l10n.TR("models.catalog.metric.local_speed"))
	if *v.Evidence.SpeedTPS != 99.1 {
		t.Fatal("display overwrote catalog evidence")
	}
}

func TestSpotlightNarrowActionsStayAligned(t *testing.T) {
	for _, lang := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(lang, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(lang))
			s := newRegistryState("models", nil, nil)
			s.fontSizeMode = core.FontSizeLarger
			v := engineTestCatalog().Families[0].Variants[1]
			v.DownloadBytes = 35463074939
			fam := engineTestFamily("Sample", "Qwen", v)
			// Minimum window width after the default sidebar and page insets.
			const width = 800 - 232 - 48
			tt := testUI(func(c *ui.Context) {
				ui.Themed(c, s.themeFor(c)).Fill().Children(func() { s.renderCatalogSpotlightPrimary(c, fam, unifiedCatalogOpts{nodeKey: "local"}) })
			}, width, 500)
			tt.Frame()
			variants := requireRole(t, tt, ui.RoleButton, l10n.TRf("models.catalog.variants_aria", "model", fam.Title, "count", 1)).Bounds
			badge := requireFind(t, tt, l10n.TR("models.catalog.spot.primary_badge"))
			assertClose(t, "variant picker belongs to the header", badge.Y+badge.H/2, variants.Y+variants.H/2, 2)
			action := requireRole(t, tt, ui.RoleButton, l10n.TRf("downloads.model_drawer.download_this_label", "id", v.ID)).Bounds
			confirm := requireFind(t, tt, l10n.TR("models.catalog.spot.confirm"))
			if action.X < confirm.X+confirm.W || action.X+action.W < width-32 {
				t.Fatalf("expected right-aligned action after steps, got confirm=%v download=%v", confirm, action)
			}
			assertClose(t, "launch steps align with download", confirm.Y+confirm.H/2, action.Y+action.H/2, 2)
			assertNoVisibleControlOverflowsWidth(t, tt, width)
		})
	}
}
