package pages

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func thinkingSpeedRecord(engine string, speed float64) core.EngineSpeedRecord {
	return core.EngineSpeedRecord{Engine: engine, TokensPerSecond: speed, Measurement: &inferyard.ModelCatalogEvidence{
		ReasoningMode: "on", Suite: "zh-core", SpeedTPS: &speed, OutputTPS: &speed, Passed: ptr(90), Total: ptr(120),
	}}
}

func TestModelCardEngineOrderMatchesStartAndRespectsRetry(t *testing.T) {
	for _, locale := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(locale, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(locale))
			checkModelCardEngineOrder(t)
		})
	}
}

func TestModelCardPutsStartAndReasonBeforeSecondaryChoices(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := readyState("models")
	model := core.ModelAsset{Name: "Model", Available: true}
	choices := modelEngineChoices{
		ready:   []core.EngineAsset{{Name: "server", Family: "omlx"}, {Name: "mlx", Family: "mlx-lm"}},
		install: []core.EngineAsset{{Name: "metal", Family: "vllm"}},
	}
	const summary = "A longer description that can occupy more than one line on a model card."
	tt := renderThemed(func(c *ui.Context) {
		s.renderInstalledModelCard(c, installedModelCardOpts{
			key: "card", title: model.Name, model: model, engines: choices, summaryText: summary, footerActions: func() {},
		})
	}, 360, 400)
	tt.Frame()
	first := requireFind(t, tt, l10n.TRf("models.card.recommended_engine", "engine", "oMLX"))
	install := requireRole(t, tt, ui.RoleButton, l10n.TRf("models.card.install_engine_label", "engine", "vLLM", "model", model.Name)).Bounds
	start := requireRole(t, tt, ui.RoleButton, l10n.TR("common.start")+" · "+model.Name).Bounds
	if install.Y < first.Y+first.H || install.Y < start.Y+start.H {
		t.Fatalf("alternatives must follow the recommendation and action: first=%+v start=%+v install=%+v", first, start, install)
	}
	requireNoTexts(t, tt, summary)
	assertNoVisibleControlOverflowsWidth(t, tt, 360)
}

func checkModelCardEngineOrder(t *testing.T) {
	t.Helper()
	engines := []core.EngineAsset{
		{Name: "mlx", Family: "mlx-lm", Backend: "metal"},
		{Name: "latest", Family: "omlx", Version: "0.8.6"},
		{Name: "pinned", Family: "omlx", Version: "0.8.5", IsDefault: true},
		{Name: "cuda", Family: "vllm", Backend: "cuda"},
	}
	m := core.ModelAsset{Name: "Test MLX", Format: "directory", QuantFormat: "mlx", Available: true}
	s := newRegistryState("models", engines, []core.ModelAsset{m})
	s.modelsTab, s.engine = modelsTabInstalled, "mlx"
	s.ensureDownloadsUI().hostPlatform = "linux/amd64"
	s.modelEvidence = map[string]core.ModelEvidenceSummary{
		core.NormalizeModelEvidenceKey(m.Name): {Best: ptr(thinkingSpeedRecord("oMLX", 55))},
	}
	tt := renderThemed(s.view, 1180, 1060)
	rec := l10n.TRf("models.card.recommended_engine", "engine", "oMLX")
	requireTexts(t, tt, rec, "mlx-lm")
	requireNoTexts(t, tt, "vLLM")
	if _, ok := s.matchCatalogEntryForModel(m); ok {
		t.Fatal("empty paths must not match an unrelated catalog entry")
	}
	if slices.Contains(tt.Texts(), "oMLX") || slices.Index(tt.Texts(), rec) >= slices.Index(tt.Texts(), "mlx-lm") {
		t.Fatalf("recommended badge must appear first: %v", tt.Texts())
	}
	click(t, tt, l10n.TR("common.start")+" · "+m.Name)
	tt.Frame()
	if !s.standalone.drawerOpen || s.standalone.engineName != "pinned" || s.defaultServiceEngineForModel(m.Name) != "pinned" {
		t.Fatalf("first launch disagreed with the model card: %+v", s.standalone)
	}
	s.standalone.lastParams = map[string]standaloneAttempt{m.Name: {engine: "mlx", context: 4096}}
	s.openStandaloneDrawer(m, true)
	if s.standalone.engineName != "mlx" {
		t.Fatal("retry lost the manually selected compatible engine")
	}
	s.checks.Engines["mlx"] = core.EngineEligibility{State: core.EngineCheckIneligible}
	s.openStandaloneDrawer(m, true)
	if s.standalone.engineName != "pinned" {
		t.Fatal("retry selected an unusable installation")
	}
}

func TestCompareModelEnginesSelectAndFollow(t *testing.T) {
	engines := []core.EngineAsset{{Name: "mlx", Family: "mlx-lm", Backend: "metal"}, {Name: "server", Family: "omlx", Backend: "metal"}}
	m := core.ModelAsset{Name: "weights", Path: "/models/weights", Format: "directory", QuantFormat: "mlx", Available: true}
	s := newRegistryState("models", engines, []core.ModelAsset{m})
	s.modelsTab = modelsTabInstalled
	s.modelEvidence = map[string]core.ModelEvidenceSummary{m.Name: {ByEngine: []core.EngineSpeedRecord{thinkingSpeedRecord("omlx", 61), thinkingSpeedRecord("mlx-lm", 54)}}}
	tt := renderThemed(s.view, 1200, 1000)
	compare := l10n.TR("models.card.compare") + " · " + m.Name
	click(t, tt, compare)
	tt.Frame()
	fast := l10n.TRf("models.card.select_engine", "engine", "oMLX")
	other := l10n.TRf("models.card.select_engine", "engine", "mlx-lm")
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("models.card.follow"))
	if !requireRole(t, tt, ui.RoleButton, fast).Checked || requireRole(t, tt, ui.RoleButton, other).Checked {
		t.Fatal("expected only the recommended engine to be selected")
	}
	click(t, tt, fast)
	tt.Frame()
	if len(s.modelLibrary.enginePicks) != 0 {
		t.Fatal("clicking the current automatic choice must not pin an engine")
	}
	click(t, tt, compare)
	tt.Frame()
	click(t, tt, other)
	tt.Frame()
	requireTexts(t, tt, l10n.TRf("models.card.selected_engine", "engine", "mlx-lm"), l10n.TRf("models.card.launch", "engine", "mlx-lm"))
	click(t, tt, l10n.TR("common.start")+" · "+m.Name)
	tt.Frame()
	if !s.standalone.drawerOpen || s.standalone.engineName != "mlx" || s.defaultServiceEngineForModel(m.Name) != "mlx" {
		t.Fatal("manual choice did not reach launch defaults")
	}
	s.standalone.drawerOpen = false
	tt.Frame()
	click(t, tt, compare)
	tt.Frame()
	if !requireRole(t, tt, ui.RoleButton, other).Checked || requireRole(t, tt, ui.RoleButton, fast).Checked {
		t.Fatal("a manual selection should be distinct from the recommendation")
	}
	click(t, tt, l10n.TR("models.card.follow"))
	tt.Frame()
	if s.defaultServiceEngineForModel(m.Name) != "server" {
		t.Fatal("could not resume ranked selection")
	}
	setMap(&s.modelLibrary.enginePicks, s.modelEngineKey(m), "mlx")
	s.checks.Engines["mlx"] = core.EngineEligibility{State: core.EngineCheckIneligible}
	tt.Frame()
	if len(s.modelLibrary.enginePicks) != 0 || s.defaultServiceEngineForModel(m.Name) != "server" {
		t.Fatal("stale choice survived verification")
	}
}

func TestInstalledEngineWithCatalogBuildNameIsSelectable(t *testing.T) {
	s := newRegistryState("models", nil, nil)
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	m := core.ModelAsset{Name: "weights", Format: "directory", QuantFormat: "mlx", Available: true}
	ch := s.modelEngineChoices(m, s.modelEngineInventory(nil))
	if len(ch.install) < 2 {
		t.Fatal("expected multiple compatible installers")
	}
	// Start with a different selection so this is an explicit change of engine.
	e, other := ch.install[0], ch.install[1]
	s.registry = core.Registry{Engines: []core.EngineAsset{e, other}, Models: []core.ModelAsset{m}}
	s.checks = eligibleChecks(e, other)
	setMap(&s.modelLibrary.enginePicks, s.modelEngineKey(m), other.Name)
	s.modelsTab = modelsTabInstalled
	tt := renderThemed(s.view, 1180, 980)
	click(t, tt, l10n.TR("models.card.compare")+" · "+m.Name)
	tt.Frame()
	click(t, tt, l10n.TRf("models.card.select_engine", "engine", modelEngineLabel(e)))
	tt.Frame()
	if s.downloadsUI.engineDrawerOpen || s.modelLibrary.enginePicks[s.modelEngineKey(m)] != e.Name {
		t.Fatal("installed build offered as download")
	}
}

func TestModelCardEngineInstallOpensCompatibleRelease(t *testing.T) {
	for _, tc := range []struct {
		model, engine, distribution string
		failed                      bool
	}{
		{"Qwen4-MoE.gguf", "llama.cpp", "ggml-org", false},
		{"Bonsai-PTQ1_0.gguf", "llama.cpp PrismML", "PrismML", false},
		{"Qwen3-8B-Q4_K_M.gguf", "llama.cpp", "ggml-org", true},
	} {
		t.Run(tc.model, func(t *testing.T) {
			eng := core.EngineAsset{Name: "old", Family: "llama-cpp", Version: "b11000", Distribution: "ggml-org"}
			m := core.ModelAsset{Name: tc.model, Format: "gguf", Available: true}
			s := newRegistryState("models", []core.EngineAsset{eng}, []core.ModelAsset{m})
			s.modelsTab = modelsTabInstalled
			if tc.failed {
				s.checks.Engines[eng.Name] = core.EngineEligibility{State: core.EngineCheckIneligible}
			}
			dl := s.ensureDownloadsUI()
			dl.hostPlatform, dl.drawerStableOnly = "darwin/arm64", true
			tt := renderThemed(s.view, 1200, 1260)
			requireTexts(t, tt, l10n.TRf("models.card.recommend_install", "engine", tc.engine))
			requireNoRole(t, tt, ui.RoleButton, l10n.TR("common.start")+" · "+m.Name)
			click(t, tt, l10n.TRf("models.card.install_engine_label", "engine", tc.engine, "model", m.Name))
			tt.Frame()
			if !dl.engineDrawerOpen || dl.engineDrawerFamilyID != "llama-cpp" || s.selected != "models" {
				t.Fatal("install action should open the engine drawer on this model page")
			}
			fam, _ := s.engineCatalogRegistry().FamilyByID(dl.engineDrawerFamilyID)
			rel := resolveEngineRelease(dl.selectedRelease[fam.ID], fam.ReleasesForPlatform(dl.hostPlatform, dl.drawerStableOnly))
			build := pickEngineBuildForPlatform(dl, fam.ID, rel, dl.hostPlatform)
			if rel.Version == eng.Version || rel.Distribution != tc.distribution || !core.CompatibleStandaloneEngine(m, engineForBuild(fam.ID, rel, build)) ||
				dl.selectedBuild[fam.ID] != build.ID || dl.selectedPlatform[fam.ID] != dl.hostPlatform {
				t.Fatalf("wrong release/build selected: %s / %s", rel.ID, build.ID)
			}
		})
	}
}

func TestModelCardEngineEligibilityAndBackendChanges(t *testing.T) {
	vllm := core.EngineAsset{Name: "vllm", Family: "vllm", Backend: "cpu"}
	m := core.ModelAsset{Name: "Test MLX", Format: "directory", QuantFormat: "mlx", Available: true}
	s := newRegistryState("models", []core.EngineAsset{vllm}, []core.ModelAsset{m})
	s.modelsTab = modelsTabInstalled
	s.ensureDownloadsUI().hostPlatform = "linux/amd64"
	tt := renderThemed(s.view, 1200, 900)
	requireTexts(t, tt, l10n.TR("models.card.no_compatible_engine"))
	s.checks.Engines[vllm.Name] = core.EngineEligibility{State: core.EngineCheckEligible, Mode: "metal"}
	tt.Frame()
	rec := l10n.TRf("models.card.recommended_engine", "engine", "vLLM")
	requireTexts(t, tt, rec)
	s.registry.Models[0].Available = false
	tt.Frame()
	requireNoTexts(t, tt, rec)
	if got := s.defaultServiceEngineForModel(m.Name); got != "" {
		t.Fatalf("unavailable model had a service default %q", got)
	}
}

func TestModelCardEngineRemoteIgnoresLocalEvidence(t *testing.T) {
	s := remoteFormTestState("models", true)
	s.modelsTab = modelsTabInstalled
	s.nodes.snapshots[0].Record.Platform = "darwin/arm64"
	s.nodes.snapshots[0].AssetsSnapshot.Parsed = &inferyard.AssetScan{
		Models: []inferyard.ScannedModel{{Name: "test", Path: "/models/test", Format: "directory", QuantFormat: "mlx", Available: true}},
		Engines: []inferyard.ScannedEngine{
			{Path: "/engines/omlx", Family: "omlx", Backend: "metal"},
			{Path: "/engines/mlx", Family: "mlx-lm", Backend: "metal"},
		},
	}
	s.modelEvidence = map[string]core.ModelEvidenceSummary{"test": {Best: ptr(thinkingSpeedRecord("oMLX", 90))}}
	tt := renderThemed(s.view, 1260, 1200)
	requireTexts(t, tt, l10n.TRf("models.card.recommended_engine", "engine", "mlx-lm"), "oMLX")
	click(t, tt, l10n.TR("nodes.lib.serve_on_node")+" · test")
	tt.Frame()
	if !s.serviceParams.open || s.serviceParams.engine != "mlx-lm" || s.serviceParams.model != "test" || s.selected != "services" {
		t.Fatalf("unexpected remote model/engine selection: %q / %q", s.serviceParams.model, s.serviceParams.engine)
	}
}

func TestModelCardEngineVerifyingDoesNotSuggestReinstallation(t *testing.T) {
	mlx := core.EngineAsset{Name: "mlx", Family: "mlx-lm", Backend: "metal"}
	m := core.ModelAsset{Name: "MLX weights", Format: "directory", QuantFormat: "mlx", Available: true}
	other := core.ModelAsset{Name: "other.ninfer", Format: "ninfer", Available: true}
	s := newRegistryState("models", []core.EngineAsset{mlx}, []core.ModelAsset{m, other})
	s.modelsTab = modelsTabInstalled
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	s.checks.Engines[mlx.Name] = core.EngineEligibility{State: core.EngineCheckChecking}
	s.checks.Checking = 1
	tt := renderThemed(s.view, 1000, 1000)
	requireTexts(t, tt, l10n.TR("engine.badge.checking"))
	if requireRole(t, tt, ui.RoleButton, l10n.TR("common.start")+" · "+m.Name).Disabled {
		t.Fatal("a compatible engine being checked should still allow configuration")
	}
	if !requireRole(t, tt, ui.RoleButton, l10n.TR("common.start")+" · "+other.Name).Disabled {
		t.Fatal("an unrelated engine check should not enable the start action")
	}
	install := func(engine string) string {
		return l10n.TRf("models.card.install_engine_label", "engine", engine, "model", m.Name)
	}
	requireNoRole(t, tt, ui.RoleButton, install("mlx-lm"))
	requireNoRole(t, tt, ui.RoleButton, install("oMLX"))
	s.checks = eligibleChecks(mlx)
	tt.Frame()
	requireTexts(t, tt, l10n.TRf("models.card.recommended_engine", "engine", "mlx-lm"))
	requireNoRole(t, tt, ui.RoleButton, install("mlx-lm"))
	requireRole(t, tt, ui.RoleButton, install("oMLX"))
}

func TestModelCardEngineInstallUsesRemoteGPU(t *testing.T) {
	s := remoteFormTestState("models", true)
	s.modelsTab = modelsTabInstalled
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	node := &s.nodes.snapshots[0]
	node.Record.Platform, node.Record.HardwareSummary = "windows/amd64", "NVIDIA RTX 5090"
	node.DeviceSnapshot.Snapshot = json.RawMessage(`{"starter_recommendation":{"definition":"starter-recommendation.v1","status":"recommended","engine":"ninfer","model_id":"test","gpu":{"name":"RTX 5090"}}}`)
	node.AssetsSnapshot.Parsed = &inferyard.AssetScan{
		Models: []inferyard.ScannedModel{{Name: "test", Format: "ninfer", Path: "test.ninfer", Available: true}},
	}
	tt := renderThemed(s.view, 1240, 1200)
	label := l10n.TRf("models.card.install_engine_label", "engine", "NInfer", "model", "test")
	click(t, tt, label)
	tt.Frame()
	if s.nodes.remoteEngineDetails != "ninfer" || s.downloadsUI.engineDrawerOpen ||
		s.remoteEngineUI().selectedBuild["ninfer"] != "engine-ninfer-win-cuda-rtx50-x64" {
		t.Fatalf("wrong target machine or GPU build: %q / %q", s.nodes.remoteEngineDetails, s.remoteEngineUI().selectedBuild["ninfer"])
	}
	s.nodes.remoteEngineDetails = ""
	node.Online = false
	tt.Frame()
	if !requireRole(t, tt, ui.RoleButton, label).Disabled {
		t.Fatal("offline machines must not offer an active install action")
	}
}

func TestModelCardEngineNinferBuildRequiresKnownGPU(t *testing.T) {
	s := readyState("models")
	s.ensureDownloadsUI().hostPlatform = "windows/amd64"
	m := core.ModelAsset{Name: "test.ninfer", Format: "ninfer", Available: true}
	s.device.Snapshot = json.RawMessage(`{"hardware":{"gpu":{"devices":[{"vendor":"NVIDIA","compute_capability":"8.6"}]}}}`)
	opts := s.modelEngineChoices(m, s.modelEngineInventory(nil))
	if len(opts.install) != 1 || opts.install[0].Name != "engine-ninfer-win-cuda-rtx30-x64" {
		t.Fatalf("expected the RTX 30 build, got %+v", opts.install)
	}
	s.device.Snapshot = json.RawMessage(`{"hardware":{"gpu":{"devices":[{"vendor":"NVIDIA","name":"Unrecognized GPU"}]}}}`)
	if got := s.modelEngineChoices(m, s.modelEngineInventory(nil)); len(got.install) != 0 {
		t.Fatalf("unknown GPU should not default to the first architecture: %+v", got.install)
	}
}
