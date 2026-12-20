package pages

import (
	"bytes"
	"encoding/json"
	"inferyard/studio/internal/design"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const testSmallAppleSiliconSnapshot = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4","logical_cpus":10,"memory_total_bytes":17179869184,"memory_available_bytes":14000000000,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4","memory_total_bytes":17179869184}]}}}`

func meClick(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	click(t, tt, label)
	tt.Frame()
}

func meClickSettle(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	click(t, tt, label)
	tt.Frame()
	settleMotion(tt)
}

func meNotifySettle(s *viewState, tt *ui.Tester) {
	s.notify()
	tt.Frame()
	settleMotion(tt)
}

func meClickRole(t *testing.T, tt *ui.Tester, role ui.AccessRole, name string) ui.AccessInfo {
	t.Helper()
	var matches []ui.AccessInfo
	for _, info := range tt.AccessAll() {
		if info.Role == role && info.Name == name && info.Bounds.W > 0 && info.Bounds.H > 0 {
			matches = append(matches, info)
		}
	}
	if len(matches) == 0 {
		t.Fatalf("missing visible %v %q", role, name)
	}
	chosen := matches[len(matches)-1]
	tt.ClickAt(chosen.Bounds.Center())
	tt.Frame()
	return chosen
}

func meSetField(t *testing.T, tt *ui.Tester, label, value string) {
	t.Helper()
	meClickRole(t, tt, ui.RoleTextField, label)
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	if value != "" {
		tt.Type(value)
	}
	tt.Frame()
}

func mePickSelect(t *testing.T, tt *ui.Tester, triggerLabel, optionLabel string) {
	t.Helper()
	meClickRole(t, tt, ui.RolePopUpButton, triggerLabel)
	settleMotion(tt)
	meClickRole(t, tt, ui.RoleListItem, optionLabel)
	settleMotion(tt)
	tt.Frame()
}

func meOpenOverflow(t *testing.T, tt *ui.Tester, triggerTooltip, itemLabel string) {
	t.Helper()
	meClickSettle(t, tt, triggerTooltip)
	meClickRole(t, tt, ui.RoleMenuItem, itemLabel)
	settleMotion(tt)
	tt.Frame()
}

func meWaitRegistryModels(t *testing.T, svc *core.Service, wantCount int) core.Registry {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if reg := svc.Registry(); !reg.Refreshing && len(reg.Models) >= wantCount {
			return reg
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d models; got %+v", wantCount, svc.Registry())
	return core.Registry{}
}

func TestModelsCatalogHeadless(t *testing.T) {
	t.Run("tabs_source_search_and_filters", func(t *testing.T) {
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
		s := newRegistryState("models",
			[]core.EngineAsset{{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2"}},
			[]core.ModelAsset{{Name: "Installed-Demo-Q4.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4 << 30)), Path: "/models/Installed-Demo-Q4.gguf"}},
		)
		s.device.Snapshot = json.RawMessage(testSmallAppleSiliconSnapshot)
		s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
		s.ensureDownloadsUI().modelSource = core.DownloadSourceModelScope

		tt := renderThemed(s.view, 1280, 2400)
		defer tt.Close()

		// Switch Recommended -> Installed -> Recommended -> Downloadable tabs.
		if s.modelsTab != modelsTabRecommended {
			t.Fatalf("expected initial models tab recommended, got %d", s.modelsTab)
		}
		for _, tc := range []struct {
			label, wantText string
			wantTab         int
		}{
			{l10n.TR("models.tab.installed"), "Installed-Demo-Q4.gguf", modelsTabInstalled},
			{l10n.TR("models.tab.recommended"), l10n.TR("downloads.models.source_label"), modelsTabRecommended},
			{l10n.TR("models.tab.downloadable"), l10n.TR("library.section.catalog_models"), modelsTabDownloadable},
		} {
			meClick(t, tt, tc.label)
			if s.modelsTab != tc.wantTab {
				t.Fatalf("tab %q: got modelsTab=%d, want %d", tc.label, s.modelsTab, tc.wantTab)
			}
			requireTexts(t, tt, tc.wantText)
		}

		// Source switch: ModelScope <-> Hugging Face.
		meClickRole(t, tt, ui.RoleRadio, "Hugging Face")
		if got := s.ensureDownloadsUI().modelSource; got != core.DownloadSourceHuggingFace || !s.ensureDownloadsUI().sourceCustomized {
			t.Fatalf("expected Hugging Face selected, got source=%q customized=%v", got, s.ensureDownloadsUI().sourceCustomized)
		}
		meClickRole(t, tt, ui.RoleRadio, "ModelScope")
		if got := s.ensureDownloadsUI().modelSource; got != core.DownloadSourceModelScope {
			t.Fatalf("expected ModelScope selected, got %q", got)
		}

		// Catalog search query & clear control.
		searchLabel := l10n.TR("models.search.catalog_placeholder")
		meSetField(t, tt, searchLabel, "Qwen3-0.6B")
		if s.modelLibrary.catalogQuery != "Qwen3-0.6B" {
			t.Fatalf("expected catalogQuery Qwen3-0.6B, got %q", s.modelLibrary.catalogQuery)
		}
		requireTexts(t, tt, "Qwen3-0.6B")
		meClick(t, tt, l10n.TR("models.search.clear")+" · "+searchLabel)
		if s.modelLibrary.catalogQuery != "" {
			t.Fatalf("expected catalogQuery cleared, got %q", s.modelLibrary.catalogQuery)
		}

		// Curation tier pills & intent chips.
		for _, step := range []struct{ id, key string }{
			{"verified", "models.catalog.curation.verified"}, {"pending", "models.catalog.curation.pending"}, {"all", "models.catalog.curation.all"},
		} {
			meClick(t, tt, l10n.TR(step.key))
			if s.modelCatalog.curationFilter != step.id || !requireRole(t, tt, ui.RoleButton, l10n.TR(step.key)).Checked {
				t.Fatalf("curation pill %q failed: filter=%q", step.id, s.modelCatalog.curationFilter)
			}
		}
		for _, step := range []struct{ id, key string }{
			{"coding", "models.catalog.intent.coding"}, {"long_context", "models.catalog.intent.long_context"}, {"all", "models.catalog.intent.all"},
		} {
			meClick(t, tt, l10n.TR(step.key))
			if s.modelCatalog.intentFilter != step.id || !requireRole(t, tt, ui.RoleButton, l10n.TR(step.key)).Checked {
				t.Fatalf("intent chip %q failed: filter=%q", step.id, s.modelCatalog.intentFilter)
			}
		}

		// Only Compatible toggle moves incompatible large models into unsupported fold.
		snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
		_, incompat := s.filterCatalogFamilies(snap.Families, s.ensureModelCatalogUI(), "", design.ContextLocale())
		if len(incompat) == 0 {
			t.Fatal("expected incompatible families on 16 GiB snapshot")
		}
		unsupportedFold := l10n.TRf("models.catalog.fold.unsupported", "count", len(incompat))
		meClickSettle(t, tt, l10n.TR("models.catalog.only_compatible"))
		if !s.modelCatalog.onlyCompatible {
			t.Fatal("expected onlyCompatible enabled")
		}
		requireTexts(t, tt, unsupportedFold)
		meClickSettle(t, tt, l10n.TR("models.catalog.only_compatible"))
		if s.modelCatalog.onlyCompatible {
			t.Fatal("expected onlyCompatible disabled")
		}
		requireNoTexts(t, tt, unsupportedFold)

		// Engine filter dropdown: mlx-lm -> all.
		engineTrigger := l10n.TR("models.catalog.engine.label")
		mePickSelect(t, tt, engineTrigger, engineFamilyTitle("mlx-lm", "mlx-lm"))
		if s.modelCatalog.engineFilter != "mlx-lm" {
			t.Fatalf("expected engineFilter=mlx-lm, got %q", s.modelCatalog.engineFilter)
		}
		mePickSelect(t, tt, engineTrigger, l10n.TR("models.catalog.engine.all"))
		if s.modelCatalog.engineFilter != "all" {
			t.Fatalf("expected engineFilter reset to all, got %q", s.modelCatalog.engineFilter)
		}
	})

	t.Run("custom_url_fold_validation_and_resolve", func(t *testing.T) {
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
		svc, _, _, _ := newLibraryDownloadService(t)
		s := readyState("models")
		s.ctx, s.service, s.settings, s.modelsTab = t.Context(), svc, svc.Settings(), modelsTabDownloadable
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
		s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
		updates := makeUpdatesChan(s)

		tt := renderThemed(s.view, 1280, 2600)
		defer tt.Close()

		meClickSettle(t, tt, l10n.TR("downloads.models.custom_url_fold"))
		urlLabel := l10n.TR("downloads.models.custom_url_label")
		resolveLabel, dlLabel := l10n.TR("downloads.models.resolve_url"), l10n.TR("downloads.models.download_custom_label")

		for _, bad := range []struct{ raw, errKey string }{
			{"http://example.com/bad.gguf", "downloads.validation.https_url"},
			{"https://example.com/not-a-model.txt", "downloads.validation.model_url"},
		} {
			meSetField(t, tt, urlLabel, bad.raw)
			tt.Key(0, ui.KeyEnter)
			tt.Frame()
			requireTexts(t, tt, l10n.TR(bad.errKey))
			if !requireRole(t, tt, ui.RoleButton, resolveLabel).Disabled || !requireRole(t, tt, ui.RoleButton, dlLabel).Disabled {
				t.Fatalf("expected resolve & download disabled for %q", bad.raw)
			}
		}

		meSetField(t, tt, urlLabel, "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/main/Qwen3-0.6B-Q8_0.gguf")
		meNotifySettle(s, tt)
		if requireRole(t, tt, ui.RoleButton, resolveLabel).Disabled || requireRole(t, tt, ui.RoleButton, dlLabel).Disabled {
			t.Fatal("expected resolve & download enabled for valid HF GGUF URL")
		}
		click(t, tt, resolveLabel)
		resState := s.ensureDownloadsUI().customModelResolve
		drainNodeUpdates(t, updates, "custom model resolve", func() bool { tt.Frame(); return !resState.resolving && resState.resolved != nil })
		settleMotion(tt)
		tt.Frame()
		requireTexts(t, tt, l10n.TRf("downloads.models.resolved_revision", "revision", resState.resolved.Revision))
		meClick(t, tt, l10n.TR("downloads.models.copy_pinned_url"))
		if tt.Clipboard() != resState.resolved.PinnedURL {
			t.Fatalf("expected pinned URL %q copied, got %q", resState.resolved.PinnedURL, tt.Clipboard())
		}
	})
}

func TestModelsModalsHeadless(t *testing.T) {
	t.Run("engine_compare_dialog_override_reset_and_install", func(t *testing.T) {
		const modelName = "Qwen3-4B-MLX"
		engMLX := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/engines/mlx-lm/installation.json"}
		engOMLX := core.EngineAsset{Name: "oMLX · 0.8.5", Family: "omlx", Backend: "metal", Version: "0.8.5", Path: "/engines/omlx/installation.json"}
		model := core.ModelAsset{Name: modelName, Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(3 << 30)), Path: "/models/" + modelName}

		s := newRegistryState("models", []core.EngineAsset{engMLX, engOMLX}, []core.ModelAsset{model})
		s.modelsTab, s.device.Snapshot = modelsTabInstalled, json.RawMessage(testAppleSiliconSnapshot)
		s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()

		compareTrigger := l10n.TR("models.card.compare") + " · " + modelName
		meClickSettle(t, tt, compareTrigger)
		if !s.modelLibrary.compareOpen {
			t.Fatal("expected Engine Compare dialog open")
		}
		requireTexts(t, tt, l10n.TR("models.card.chosen"), l10n.TR("models.card.choose"), l10n.TR("models.card.needs_install"))
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("models.card.follow"))

		// Manual override to oMLX applies and updates card; Follow Recommendation resets it.
		omlxLabel := modelEngineLabel(engOMLX)
		meClickRole(t, tt, ui.RoleButton, l10n.TRf("models.card.select_engine", "engine", omlxLabel))
		settleMotion(tt)
		tt.Frame()
		key := s.modelEngineKey(model)
		if s.modelLibrary.compareOpen || s.modelLibrary.enginePicks[key] != engOMLX.Name {
			t.Fatalf("expected manual pick %q, got open=%v pick=%q", engOMLX.Name, s.modelLibrary.compareOpen, s.modelLibrary.enginePicks[key])
		}
		requireTexts(t, tt, l10n.TRf("models.card.selected_engine", "engine", omlxLabel))

		meClickSettle(t, tt, compareTrigger)
		meClickSettle(t, tt, l10n.TR("models.card.follow"))
		if s.modelLibrary.compareOpen || s.modelLibrary.enginePicks[key] != "" {
			t.Fatalf("expected override cleared, got open=%v pick=%q", s.modelLibrary.compareOpen, s.modelLibrary.enginePicks[key])
		}
		requireTexts(t, tt, l10n.TRf("models.card.recommended_engine", "engine", modelEngineLabel(engMLX)))

		// Clicking installable vLLM row opens engine install drawer for vllm.
		meClickSettle(t, tt, compareTrigger)
		meClickRole(t, tt, ui.RoleButton, l10n.TRf("models.card.install_engine", "engine", modelEngineLabel(core.EngineAsset{Family: "vllm"})))
		settleMotion(tt)
		tt.Frame()
		if s.modelLibrary.compareOpen || !s.ensureDownloadsUI().engineDrawerOpen || s.ensureDownloadsUI().engineDrawerFamilyID != "vllm" {
			t.Fatalf("expected vllm install drawer open, got compare=%v drawer=%v fam=%q",
				s.modelLibrary.compareOpen, s.ensureDownloadsUI().engineDrawerOpen, s.ensureDownloadsUI().engineDrawerFamilyID)
		}
	})

	t.Run("standalone_drawer_and_lifecycle_modals", func(t *testing.T) {
		svc, _ := newTestService(t, core.UserSettings{})
		engA := core.EngineAsset{Name: "llama.cpp · b12973", Family: "llama-cpp", Backend: "metal", Version: "b12973", Path: "/engines/llama-a"}
		engB := core.EngineAsset{Name: "llama.cpp · b12232", Family: "llama-cpp", Backend: "metal", Version: "b12232", Path: "/engines/llama-b"}
		modelA := core.ModelAsset{Name: "Model-A.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Model-A.gguf"}
		modelB := core.ModelAsset{Name: "Model-B.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Model-B.gguf"}

		s := newRegistryState("models", []core.EngineAsset{engA, engB}, []core.ModelAsset{modelA, modelB})
		s.ctx, s.service, s.settings, s.modelsTab = t.Context(), svc, svc.Settings(), modelsTabInstalled
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
		updates := makeUpdatesChan(s)
		tt := renderThemed(s.view, 1280, 1800)
		defer tt.Close()

		// 1. Standalone quick-start drawer: engine select + custom context validation.
		meClickSettle(t, tt, l10n.TR("common.start")+" · "+modelA.Name)
		if !s.standalone.drawerOpen || s.standalone.modelName != modelA.Name {
			t.Fatalf("expected standalone drawer open for %s", modelA.Name)
		}
		mePickSelect(t, tt, l10n.TR("common.engine"), computeBackendChoiceLabel(engB.Name, s.engineComputeBackend(engB)))
		if s.standalone.engineName != engB.Name {
			t.Fatalf("expected standalone engine %q, got %q", engB.Name, s.standalone.engineName)
		}
		mePickSelect(t, tt, l10n.TR("common.context_length"), l10n.TR("common.custom"))
		customLabel, startBtn := l10n.TR("models.serve.drawer.context_custom_label"), l10n.TR("common.action.start_model")
		ctxErrMsg := l10n.TRf("models.serve.drawer.context_invalid", "limit", "32768")

		meSetField(t, tt, customLabel, "999999")
		requireTexts(t, tt, ctxErrMsg)
		if !requireRole(t, tt, ui.RoleButton, startBtn).Disabled {
			t.Fatal("expected Start Model disabled for out-of-range custom context")
		}
		meSetField(t, tt, customLabel, "12288")
		requireNoTexts(t, tt, ctxErrMsg)
		if requireRole(t, tt, ui.RoleButton, startBtn).Disabled {
			t.Fatal("expected Start Model enabled for valid custom context 12288")
		}
		meClick(t, tt, l10n.TR("common.cancel"))
		if s.standalone.drawerOpen {
			t.Fatal("expected Cancel to close standalone drawer")
		}

		// 2. Switch Active Model confirm modal: cancel then confirm.
		switched := false
		openSwitch := func() {
			s.standalone.switchConfirm, s.standalone.switchModel, s.standalone.switchAction = true, modelB.Name, func() { switched = true }
			meNotifySettle(s, tt)
		}
		openSwitch()
		requireTexts(t, tt, l10n.TR("models.serve.switch.title"), l10n.TRf("models.serve.switch.message", "model", modelB.Name))
		meClick(t, tt, l10n.TR("common.cancel"))
		if s.standalone.switchConfirm || switched {
			t.Fatalf("expected switch modal cancelled: open=%v switched=%v", s.standalone.switchConfirm, switched)
		}
		openSwitch()
		click(t, tt, l10n.TR("models.serve.action.switch_confirm"))
		drainNodeUpdates(t, updates, "switch confirm handoff", func() bool { return !s.stoppingForHandoff && switched })

		// 3. Benchmark Handoff stop-service confirm modal: single cancel + multi confirm.
		benchStarted := false
		s.managedServices = []core.EngineState{runningStandaloneSvc("svc-a", modelA.Name, engA.Name, "llama-cpp", 8192, 48857)}
		if s.guardStandaloneForBenchmark(func() { benchStarted = true }) || !s.standalone.benchmarkConfirm {
			t.Fatal("expected guardStandaloneForBenchmark to open handoff confirm")
		}
		meNotifySettle(s, tt)
		requireTexts(t, tt, l10n.TR("models.serve.handoff.title"), l10n.TR("models.serve.handoff.message"))
		meClick(t, tt, l10n.TR("common.cancel"))
		if s.standalone.benchmarkConfirm || benchStarted {
			t.Fatalf("expected handoff cancel to abort: open=%v started=%v", s.standalone.benchmarkConfirm, benchStarted)
		}
		s.managedServices = append(s.managedServices, runningStandaloneSvc("svc-b", modelB.Name, engB.Name, "llama-cpp", 8192, 48858))
		s.guardStandaloneForBenchmark(func() { benchStarted = true })
		meNotifySettle(s, tt)
		requireTexts(t, tt, l10n.TR("models.serve.handoff.multi_title"), l10n.TRf("models.serve.handoff.multi_message", "count", "2"))
		click(t, tt, l10n.TR("models.serve.handoff.multi_confirm"))
		drainNodeUpdates(t, updates, "benchmark handoff confirm", func() bool { return !s.stoppingForHandoff && benchStarted })

		// 4. Stop Standalone Service modal: cancel then confirm stops service.
		s.managedServices = nil
		s.engineState = core.EngineState{State: "running", Origin: core.EngineOriginStandalone, Family: "llama-cpp", EngineName: engA.Name, ModelName: modelA.Name, Port: 48857}
		meNotifySettle(s, tt)
		stopBtn := l10n.TR("common.stop") + " · " + modelA.Name
		meClickSettle(t, tt, stopBtn)
		if destructiveKind(s.pendingDestructive.kind) != destructiveStopStandalone {
			t.Fatalf("expected stop standalone confirm pending, got %+v", s.pendingDestructive)
		}
		requireTexts(t, tt, l10n.TRf("services.card.stop_confirm_prompt", "model", modelA.Name))
		meClick(t, tt, l10n.TR("common.confirm.dismiss"))
		if s.pendingDestructive.kind != "" || s.engineState.State != "running" {
			t.Fatalf("expected cancel to keep service running: pending=%+v state=%q", s.pendingDestructive, s.engineState.State)
		}
		meClickSettle(t, tt, stopBtn)
		click(t, tt, l10n.TR("services.card.stop_confirm_action"))
		drainNodeUpdates(t, updates, "standalone stop confirmed", func() bool { return !s.busy && s.engineState.State == "stopped" })
		tt.Frame()
		requireRole(t, tt, ui.RoleButton, l10n.TR("common.start")+" · "+modelA.Name)
	})

	t.Run("delete_model_confirm_gguf_dir_and_polystrata", func(t *testing.T) {
		dir := t.TempDir()
		modelsDir, psDir := filepath.Join(dir, "models"), filepath.Join(dir, "engines", "polystrata-main")
		dataDir, ggufPath, dirModel := filepath.Join(modelsDir, "polystrata-data"), filepath.Join(modelsDir, "Demo-Tiny.gguf"), filepath.Join(modelsDir, "Demo-MLX-Dir")
		writeTestFile(t, ggufPath, bytes.Repeat([]byte("g"), 2048))
		writeTestFile(t, filepath.Join(dirModel, "config.json"), []byte(`{"model_type":"qwen3"}`))
		writeTestFile(t, filepath.Join(dirModel, "tokenizer.json"), []byte(`{}`))
		writeTestFile(t, filepath.Join(dirModel, "model.safetensors"), bytes.Repeat([]byte("w"), 2048))
		writeTestFile(t, filepath.Join(psDir, "setup.py"), []byte("print('ok')\n"))
		writeTestFile(t, filepath.Join(psDir, "serve", "server.py"), []byte("print('srv')\n"))
		writeTestFile(t, filepath.Join(psDir, ".inferyard-runtime.json"), []byte(`{"schema_version":1,"definition":"polystrata-runtime.v1","source":"https://example.com/ps.tar.gz"}`))
		psInst := filepath.Join(psDir, "installation.json")
		writeTestFile(t, psInst, []byte(`{"schema_version":3,"definition":"local-engine-installation.v1","family":"polystrata","working_directory":"`+filepath.ToSlash(psDir)+`","data_dir":"`+filepath.ToSlash(dataDir)+`"}`))
		packDir := filepath.Join(dataDir, "packs", "demo-pack")
		writeTestFile(t, filepath.Join(packDir, "weights.bin"), bytes.Repeat([]byte("p"), 2048))
		strataCfg := filepath.Join(dataDir, "models", "demo", "strata-demo.json")
		cfgRaw, _ := json.Marshal(map[string]any{"exe": "/opt/ps/strata", "args": []string{"--pack", packDir}, "model_name": "Demo Strata Pack"})
		writeTestFile(t, strataCfg, cfgRaw)

		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir, EngineInstallations: []string{psInst}})
		reg := meWaitRegistryModels(t, svc, 3)
		byFmt := map[string]core.ModelAsset{}
		for _, m := range reg.Models {
			byFmt[m.Format] = m
		}
		ggufModel, mlxModel, strataModel := byFmt["gguf"], byFmt["directory"], byFmt["strata_pack"]
		if !ggufModel.Deletable || !mlxModel.Deletable || !strataModel.Deletable {
			t.Fatalf("expected all 3 models deletable: %+v", byFmt)
		}

		s := newRegistryState("models", reg.Engines, reg.Models)
		s.ctx, s.service, s.settings, s.modelsTab = t.Context(), svc, svc.Settings(), modelsTabInstalled
		tt := renderThemed(s.view, 1280, 2200)
		defer tt.Close()

		openDelete := func(m core.ModelAsset, wantScope string) {
			t.Helper()
			info, apiErr := svc.InspectDeleteAsset("model", m.Name)
			if apiErr != nil || info.Scope != wantScope {
				t.Fatalf("expected scope %q for %s, got %+v err=%+v", wantScope, m.Name, info, apiErr)
			}
			meOpenOverflow(t, tt, l10n.TR("common.more")+" · "+m.Name, l10n.TRf("models.action.delete_label", "name", m.Name))
			requireTexts(t, tt, l10n.TR("models.delete.dialog_title"), assetDeleteConfirmMessage(pendingAssetDelete{
				name: m.Name, path: info.TargetPath, scope: info.Scope, reclaimableBytes: info.ReclaimableBytes,
			}))
		}

		// GGUF, directory, and PolyStrata: verify scope, cancel preserves on disk, confirm deletes.
		for _, tc := range []struct {
			model      core.ModelAsset
			scope      string
			checkPaths []string
		}{
			{ggufModel, "standard", []string{ggufPath}},
			{mlxModel, "standard", []string{dirModel}},
			{strataModel, "polystrata_model", []string{strataCfg, packDir}},
		} {
			openDelete(tc.model, tc.scope)
			meClick(t, tt, l10n.TR("common.cancel"))
			if _, err := os.Stat(tc.checkPaths[0]); err != nil {
				t.Fatalf("cancel must preserve %s: %v", tc.checkPaths[0], err)
			}
			openDelete(tc.model, tc.scope)
			meClick(t, tt, l10n.TR("models.delete.confirm_button"))
			for _, p := range tc.checkPaths {
				if _, err := os.Stat(p); !os.IsNotExist(err) {
					t.Fatalf("expected %s deleted after confirm, stat=%v", p, err)
				}
			}
			if slices.ContainsFunc(s.registry.Models, func(m core.ModelAsset) bool { return m.Name == tc.model.Name }) {
				t.Fatalf("expected %s removed from view registry: %+v", tc.model.Name, s.registry.Models)
			}
		}
	})
}
