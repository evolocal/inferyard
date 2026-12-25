package pages

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/engines"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const t2SmallAppleSiliconSnapshot = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4","logical_cpus":10,"memory_total_bytes":17179869184,"memory_available_bytes":14000000000,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4","memory_total_bytes":17179869184}]}}}`

func t2WaitCall(t *testing.T, mu *sync.Mutex, calls *[][]string, pred func([]string) bool, desc string) []string {
	t.Helper()
	for dl := time.Now().Add(4 * time.Second); time.Now().Before(dl); time.Sleep(10 * time.Millisecond) {
		mu.Lock()
		i := slices.IndexFunc(*calls, pred)
		if i >= 0 {
			out := slices.Clone((*calls)[i])
			mu.Unlock()
			return out
		}
		mu.Unlock()
	}
	t.Fatalf("timed out waiting for %s", desc)
	return nil
}

func t2WaitDownloadDone(t *testing.T, svc *core.Service, kind string) {
	t.Helper()
	for dl := time.Now().Add(4 * time.Second); time.Now().Before(dl); time.Sleep(10 * time.Millisecond) {
		matched, pending := false, false
		for _, d := range svc.Downloads() {
			if d.Kind == kind {
				matched, pending = true, pending || d.State == "downloading" || d.State == "queued"
				t2Assert(t, pending || d.State == "done", "download %q ended %q err=%+v", kind, d.State, d.Error)
			}
		}
		if matched && !pending {
			return
		}
	}
	t.Fatalf("timed out waiting for download %q", kind)
}

func t2NewDownloadService(t *testing.T) (*core.Service, *sync.Mutex, *[][]string) {
	t.Helper()
	t2StubEligibleCheck(t, "polystrata")
	t.Cleanup(core.SetTestScanAssets(func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return &platforms.AssetScanExecution{ExitCode: 0, Status: "scanned", Completeness: "complete", Limitations: []string{}, Details: map[string]any{"definition": inferyard.AssetScanDefinition, "models": []any{}, "engines": []any{}, "model_requests_sent": 0}}, nil
	}))
	var mu sync.Mutex
	var calls [][]string
	rec := func(a ...string) { mu.Lock(); calls = append(calls, a); mu.Unlock() }
	svc, dir := newTestService(t, core.UserSettings{})
	modelsDir := filepath.Join(dir, "models")
	_, _ = os.MkdirAll(modelsDir, 0o700), os.MkdirAll(filepath.Join(dir, "engines"), 0o700)
	t.Cleanup(core.SetTestPreparePolystrata(func(_ context.Context, o provisioning.PolystrataPrepareOptions) (map[string]any, error) {
		rec(append([]string{"engine", "prepare-polystrata", "--out", o.OutDir, "--data-dir", o.DataDir}, pick(o.EngineOnly, []string{"--engine-only"}, nil)...)...)
		inst := filepath.Join(o.OutDir, "installation.json")
		writeTestFile(t, inst, []byte(`{"schema_version":3,"definition":"local-engine-installation.v1","family":"polystrata","working_directory":"`+filepath.ToSlash(o.OutDir)+`","data_dir":"`+filepath.ToSlash(o.DataDir)+`"}`))
		return map[string]any{"installation_path": inst, "engine_only": o.EngineOnly}, nil
	}))
	t.Cleanup(core.SetTestAcquirePolystrataModel(func(_ context.Context, o provisioning.PolystrataModelAcquireOptions) (map[string]any, error) {
		rec("model", "acquire-polystrata", "--installation", o.InstallationPath, "--family", o.Family, "--model", o.ModelSize)
		cfg := filepath.Join(modelsDir, "polystrata-qwen38-q2-0", "model.json")
		writeTestFile(t, cfg, []byte(`{"exe":"/bin/true","args":[]}`))
		return map[string]any{"installation_path": o.InstallationPath, "model_config_path": cfg}, nil
	}))
	t.Cleanup(core.SetTestResolveModelURL(func(_ context.Context, o provisioning.ModelResolveOptions) (provisioning.ModelResolve, error) {
		p, err := provisioning.ParseResolvableSource(o.URL, o.Kind)
		if err != nil {
			return provisioning.ModelResolve{}, err
		}
		const rev = "0123456789abcdef0123456789abcdef01234567"
		pinned := fmt.Sprintf("https://%s/%s/%s/%s", p.Host(), p.Repository, pick(p.Kind == "directory", "tree", "blob"), rev) + pick(p.Path != "", "/"+p.Path, "")
		return provisioning.ModelResolve{Definition: provisioning.ModelResolveDefinition, Kind: p.Kind, Platform: p.Platform, Repository: p.Repository, Revision: rev, Path: p.Path, PinnedURL: pinned, DownloadURL: pinned, Filename: path.Base(pick(p.Path != "", p.Path, p.Repository))}, nil
	}))
	t.Cleanup(core.SetTestAcquireModel(func(_ context.Context, o provisioning.ModelAcquireOptions) (map[string]any, error) {
		rec("model", "acquire", "--source", o.Source, "--out", o.OutDir)
		out := filepath.Join(o.OutDir, "Qwen3-0.6B-Q8_0.gguf")
		writeTestFile(t, out, []byte("gguf"))
		return map[string]any{"path": out, "bytes": int64(4), "sha256": t2TestSHA}, nil
	}))
	return svc, &mu, &calls
}

func t2CatalogFamily(title, arch string, variants ...inferyard.ModelCatalogVariant) inferyard.ModelCatalogFamily {
	return inferyard.ModelCatalogFamily{ID: title, Title: title, Architecture: arch, CurationTier: "verified", BestVariant: variants[0], Variants: variants}
}

func TestLibraryExtraRootsAndPolystrataHeadless(t *testing.T) {
	t.Run("extra_roots_ineligible_engine_and_updates", func(t *testing.T) {
		dir := t.TempDir()
		primary, extra, added := filepath.Join(dir, "models"), filepath.Join(dir, "extra-models"), filepath.Join(dir, "second-models")
		_, _, _ = os.MkdirAll(primary, 0o700), os.MkdirAll(extra, 0o700), os.MkdirAll(added, 0o700)
		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir, ExtraModelsRoots: []string{extra}})
		const llamaName, brokenName = "llama.cpp · llama-server", "vLLM · local"
		s := readyState("models")
		s.ctx, s.service, s.settings, s.modelsTab = t.Context(), svc, svc.Settings(), modelsTabInstalled
		s.registry = core.Registry{ModelRoots: []string{primary, extra}, Models: []core.ModelAsset{{Name: "DeepSeek-R1-Distill-32B-Q4_K_M.gguf", Format: "gguf", SizeBytes: ptr(int64(19 << 30)), Path: filepath.Join(extra, "DeepSeek-R1-Distill-32B-Q4_K_M.gguf")}}, Engines: []core.EngineAsset{{Name: llamaName, Family: "llama-cpp", Path: "/engines/llama-server", Version: "b10000"}, {Name: brokenName, Family: "vllm", Kind: "local_installation", Path: "/engines/vllm.json"}}}
		s.checks = core.EngineCheckOverview{Supported: true, Engines: map[string]core.EngineEligibility{llamaName: {State: core.EngineCheckEligible, Family: "llama-cpp", Version: "b10000"}, brokenName: {State: core.EngineCheckIneligible, Family: "vllm", VerificationScope: "installation", Reason: "local_engine_python_venv_required"}}}
		tt := renderThemed(s.view, 1280, 2200)
		requireTexts(t, tt, "DeepSeek-R1-Distill-32B-Q4_K_M.gguf", extra)
		s.addExtraModelsRoot(added)
		tt.Frame()
		t2Assert(t, slices.Contains(s.registry.ModelRoots, added) && slices.Contains(svc.Settings().Effective.ExtraModelsRoots, added), "added root persisted")
		click(t, tt, trf("models.roots.remove_label", "dir", extra))
		tt.Frame()
		t2Assert(t, !slices.Contains(s.registry.ModelRoots, extra) && !slices.Contains(svc.Settings().Effective.ExtraModelsRoots, extra), "extra root removed")

		updates, updated := t2BindRefresh(s, nil), ""
		s.engineUpdateCheckFn = func(context.Context) (core.EngineUpdatesStatus, *core.ApiError) {
			return core.EngineUpdatesStatus{State: core.EngineUpdateCheckReady, UpdatableCount: 1, Updates: map[string]core.EngineUpdateInfo{llamaName: {Engine: llamaName, Family: "llama-cpp", InstalledVersion: "b10000", LatestVersion: "b11146", DownloadURL: "https://github.com/ggml-org/llama.cpp/releases/download/b11146/llama-b11146-bin-macos-arm64.tar.gz", Action: core.EngineUpdateActionDownload, HasUpdate: true}}}, nil
		}
		s.engineUpdateRunFn = func(name string) (core.DownloadTask, *core.ApiError) {
			updated = name
			return core.DownloadTask{TaskId: "u1", Kind: "engine_update", OutName: name, State: "done"}, nil
		}
		overlayClickSettle(t, tt, tr("nav.engines"))
		requireTexts(t, tt, tr("common.unavailable"), human("local_engine_python_venv_required"))
		click(t, tt, tr("models.engine.action.check_updates"))
		drainNodeUpdates(t, updates, "updates", func() bool { return !s.busy && s.engineUpdates[llamaName].HasUpdate })
		tt.Frame()
		click(t, tt, trf("models.engine.action.update_label", "name", llamaName))
		drainNodeUpdates(t, updates, "update run", func() bool { return !s.busy && updated == llamaName })
	})

	t.Run("polystrata_drawer_strata_variant_direct_cta_and_retry", func(t *testing.T) {
		svc, mu, calls := t2NewDownloadService(t)
		s := readyState("engines")
		s.ctx, s.service, s.settings, s.device.Snapshot, s.ensureDownloadsUI().hostPlatform = t.Context(), svc, svc.Settings(), json.RawMessage(testAppleSiliconSnapshot), "darwin/arm64"
		updates, tt := t2BindRefresh(s, nil), renderThemed(s.view, 1280, 2200)
		overlayClickSettle(t, tt, trf("downloads.engines.versions_urls_label", "id", "polystrata"))
		t2Assert(t, s.ensureDownloadsUI().engineDrawerOpen && tt.HasText(tr("downloads.engine_drawer.install_version")), "PolyStrata drawer")
		click(t, tt, trf("downloads.engine_drawer.install_version_label", "id", "polystrata"))
		drainNodeUpdates(t, updates, "polystrata", func() bool { return !s.busy })
		t2Assert(t, slices.Contains(t2WaitCall(t, mu, calls, func(a []string) bool { return len(a) >= 2 && a[1] == "prepare-polystrata" }, "prepare-polystrata"), "--engine-only"), "--engine-only")
		t2WaitDownloadDone(t, svc, "polystrata")

		s.selected, s.modelsTab, s.modelLibrary.catalogQuery = "models", modelsTabDownloadable, "Qwen3.8-Flash-Next"
		settleFrames(tt)
		strata, ok := core.CatalogEntryByID("polystrata-qwen38-q2-0")
		t2Assert(t, ok, "missing polystrata-qwen38-q2-0")
		overlayClickSettle(t, tt, trf("models.catalog.variants_aria", "model", "Qwen3.8-Flash-Next", "count", 3))
		overlayClickSettle(t, tt, "Q2_0 strata")
		click(t, tt, trf("downloads.model_drawer.download_this_label", "id", strata.ID))
		drainNodeUpdates(t, updates, "strata", func() bool { return !s.busy })
		t2WaitCall(t, mu, calls, func(a []string) bool { return len(a) >= 2 && a[1] == "acquire-polystrata" }, "acquire-polystrata")
		t2WaitDownloadDone(t, svc, "polystrata_model")

		mu.Lock()
		*calls = nil
		mu.Unlock()
		s.downloads, s.registry.Engines, s.registry.Models, s.selected = nil, nil, nil, "engines"
		settleFrames(tt)
		click(t, tt, trf("downloads.engines.install_label", "id", "polystrata"))
		drainNodeUpdates(t, updates, "direct", func() bool { return !s.busy })
		t2Assert(t, !s.ensureDownloadsUI().engineDrawerOpen && slices.Contains(t2WaitCall(t, mu, calls, func(a []string) bool { return len(a) >= 2 && a[1] == "prepare-polystrata" }, "direct"), "--engine-only"), "direct CTA")
		t2WaitDownloadDone(t, svc, "polystrata")

		svc2, _ := newTestService(t, core.UserSettings{})
		rel := make(chan struct{}, 1)
		t.Cleanup(core.SetTestPreparePolystrata(func(context.Context, provisioning.PolystrataPrepareOptions) (map[string]any, error) {
			<-rel
			return nil, provisioning.NewPrepError("polystrata_setup_failed", 2, provisioning.FailureDetails("setup_engine", "network_timeout"))
		}))
		s.service, s.settings = svc2, svc2.Settings()
		task, err := svc2.CreatePolystrataSetup(core.PolystrataSetupRequest{EngineOnly: true, PrebuiltSource: "https://example.org/runtime.zip", PrebuiltSHA256: strings.Repeat("a", 64)})
		t2Assert(t, err == nil, "CreatePolystrataSetup: %+v", err)
		s.downloads = svc2.Downloads()
		tt2 := renderThemed(func() { s.renderActiveDownloadsCard(downloadsScopeAll) }, 1100, 700)
		checkRow := func() {
			s.syncPostEventCaches(false, true, false, false, "")
			settleFrames(tt2)
			tx := tt2.Texts()
			i := slices.Index(tx, tr("downloads.section.tasks"))
			t2Assert(t, i >= 0 && i+1 < len(tx) && tx[i+1] == "1" && slices.Contains(tx, task.DisplayName) && strings.Count(strings.Join(tx, "\n"), polystrataTaskKindLabel(task.Kind)) == 1, "single row")
		}
		for attempt := range 3 {
			checkRow()
			rel <- struct{}{}
			for dl := time.Now().Add(4 * time.Second); time.Now().Before(dl) && svc2.Downloads()[0].State != "failed"; time.Sleep(10 * time.Millisecond) {
			}
			checkRow()
			if attempt < 2 {
				prev := svc2.Downloads()[0].TaskId
				click(t, tt2, tr("downloads.polystrata.retry_install"))
				drainNodeUpdates(t, updates, "retry", func() bool { return !s.busy })
				t2Assert(t, svc2.Downloads()[0].TaskId != prev, "retry started new task")
			}
		}
	})
}

func TestModelsCatalogAndModalsHeadless(t *testing.T) {
	t.Run("tabs_source_search_filters_and_custom_url_resolve", func(t *testing.T) {
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
		svc, _, _ := t2NewDownloadService(t)
		s := newRegistryState("models", []core.EngineAsset{{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2"}}, []core.ModelAsset{{Name: "Installed-Demo-Q4.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4 << 30)), Path: "/models/Installed-Demo-Q4.gguf"}})
		s.ctx, s.service, s.settings, s.device.Snapshot = t.Context(), svc, svc.Settings(), json.RawMessage(t2SmallAppleSiliconSnapshot)
		s.ensureDownloadsUI().hostPlatform, s.ensureDownloadsUI().modelSource = "darwin/arm64", core.DownloadSourceModelScope
		updates, tt := t2BindRefresh(s, nil), renderThemed(s.view, 1280, 2600)
		defer tt.Close()

		t2Assert(t, s.modelsTab == modelsTabInstalled, "initial tab with installed models")
		requireTexts(t, tt, "Installed-Demo-Q4.gguf")
		for _, tc := range []struct {
			k, want string
			tab     int
		}{{"models.tab.recommended", tr("downloads.models.source_label"), modelsTabRecommended}, {"models.tab.installed", "Installed-Demo-Q4.gguf", modelsTabInstalled}, {"models.tab.downloadable", tr("library.section.catalog_models"), modelsTabDownloadable}} {
			overlayClickSettle(t, tt, tr(tc.k))
			t2Assert(t, s.modelsTab == tc.tab, "tab %s", tc.k)
			requireTexts(t, tt, tc.want)
		}
		clickMatchedRole(t, tt, ui.RoleRadio, "Hugging Face", true)
		t2Assert(t, s.ensureDownloadsUI().modelSource == core.DownloadSourceHuggingFace && s.ensureDownloadsUI().sourceCustomized, "HF radio")
		clickMatchedRole(t, tt, ui.RoleRadio, "ModelScope", true)
		t2Assert(t, s.ensureDownloadsUI().modelSource == core.DownloadSourceModelScope, "ModelScope radio")

		searchLbl := tr("models.search.catalog_placeholder")
		replaceTextBoxInput(t, tt, searchLbl, "Qwen3-0.6B", true)
		requireTexts(t, tt, "Qwen3-0.6B")
		overlayClickSettle(t, tt, tr("models.search.clear")+" · "+searchLbl)
		t2Assert(t, s.modelLibrary.catalogQuery == "", "query cleared")

		for _, c := range [][3]string{{"cur", "verified", "models.catalog.curation.verified"}, {"cur", "pending", "models.catalog.curation.pending"}, {"cur", "all", "models.catalog.curation.all"}, {"int", "coding", "models.catalog.intent.coding"}, {"int", "long_context", "models.catalog.intent.long_context"}, {"int", "all", "models.catalog.intent.all"}} {
			overlayClickSettle(t, tt, tr(c[2]))
			t2Assert(t, pick(c[0] == "cur", s.modelCatalog.curationFilter, s.modelCatalog.intentFilter) == c[1] && requireRole(t, tt, ui.RoleButton, tr(c[2])).Checked, "pill %s", c[1])
		}
		_, incompat := s.filterCatalogFamilies(s.modelCatalogSnapshotFor("local", s.device.Snapshot).Families, s.ensureModelCatalogUI(), "", l10n.CurrentLocale())
		unsupFold := trf("models.catalog.fold.unsupported", "count", len(incompat))
		t2Assert(t, len(incompat) > 0, "incompatible on 16GiB")
		overlayClickSettle(t, tt, tr("models.catalog.only_compatible"))
		requireTexts(t, tt, unsupFold)
		overlayClickSettle(t, tt, tr("models.catalog.only_compatible"))
		requireNoTexts(t, tt, unsupFold)

		engTrig := tr("models.catalog.engine.label")
		t2PickSelect(t, tt, engTrig, engineFamilyTitle("mlx-lm", "mlx-lm"))
		t2Assert(t, s.modelCatalog.engineFilter == "mlx-lm", "engine filter")
		t2PickSelect(t, tt, engTrig, tr("models.catalog.engine.all"))
		t2Assert(t, s.modelCatalog.engineFilter == "all", "engine reset")

		s.pageScroll().ScrollTo(0, 1e6, ui.Animation{})
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("downloads.models.custom_url_fold"))
		s.pageScroll().ScrollTo(0, 1e6, ui.Animation{})
		settleFrames(tt)
		urlLbl, resLbl, dlLbl := tr("downloads.models.custom_url_label"), tr("downloads.models.resolve_url"), tr("downloads.models.download_custom_label")
		for _, bad := range [][2]string{{"http://example.com/bad.gguf", "downloads.validation.https_url"}, {"https://example.com/not-a-model.txt", "downloads.validation.model_url"}} {
			replaceTextBoxInput(t, tt, urlLbl, bad[0], true)
			tt.Key(0, ui.KeyEnter)
			tt.Frame()
			requireTexts(t, tt, tr(bad[1]))
			t2Assert(t, requireRole(t, tt, ui.RoleButton, resLbl).Disabled && requireRole(t, tt, ui.RoleButton, dlLbl).Disabled, "disabled for %s", bad[0])
		}
		replaceTextBoxInput(t, tt, urlLbl, "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/main/Qwen3-0.6B-Q8_0.gguf", true)
		click(t, tt, resLbl)
		resSt := s.ensureDownloadsUI().customModelResolve
		drainNodeUpdates(t, updates, "resolve", func() bool { tt.Frame(); return !resSt.resolving && resSt.resolved != nil })
		settleFrames(tt)
		s.pageScroll().ScrollTo(0, 1e6, ui.Animation{})
		settleFrames(tt)
		requireTexts(t, tt, trf("downloads.models.resolved_revision", "revision", resSt.resolved.Revision))
		overlayClickSettle(t, tt, tr("downloads.models.copy_pinned_url"))
		t2Assert(t, tt.Clipboard() == resSt.resolved.PinnedURL, "pinned URL copied")
	})

	t.Run("compare_standalone_lifecycle_and_delete_modals", func(t *testing.T) {
		svc, _ := newTestService(t, core.UserSettings{})
		engs := []core.EngineAsset{{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/engines/mlx-lm/installation.json"}, {Name: "oMLX · 0.8.5", Family: "omlx", Backend: "metal", Version: "0.8.5", Path: "/engines/omlx/installation.json"}, {Name: "llama.cpp · b12973", Family: "llama-cpp", Backend: "metal", Version: "b12973", Path: "/engines/llama-a"}, {Name: "llama.cpp · b12232", Family: "llama-cpp", Backend: "metal", Version: "b12232", Path: "/engines/llama-b"}}
		models := []core.ModelAsset{{Name: "Qwen3-4B-MLX", Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(3 << 30)), Path: "/models/Qwen3-4B-MLX"}, {Name: "Model-A.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Model-A.gguf"}, {Name: "Model-B.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(2 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Model-B.gguf"}}
		s := newRegistryState("models", engs, models)
		s.ctx, s.service, s.settings, s.modelsTab, s.device.Snapshot, s.ensureDownloadsUI().hostPlatform = t.Context(), svc, svc.Settings(), modelsTabInstalled, json.RawMessage(testAppleSiliconSnapshot), "darwin/arm64"
		updates, tt := t2BindRefresh(s, nil), renderThemed(s.view, 1280, 2000)
		defer tt.Close()

		// 1. Engine Compare: override -> follow recommendation -> install vLLM drawer.
		cmpTrig, key := tr("models.card.compare")+" · "+models[0].Name, s.modelEngineKey(models[0])
		overlayClickSettle(t, tt, cmpTrig)
		requireTexts(t, tt, tr("models.card.chosen"), tr("models.card.choose"), tr("models.card.needs_install"))
		requireNoRole(t, tt, ui.RoleButton, tr("models.card.follow"))
		clickMatchedRole(t, tt, ui.RoleButton, trf("models.card.select_engine", "engine", modelEngineLabel(engs[1])), true)
		settleFrames(tt)
		t2Assert(t, !s.modelLibrary.compareOpen && s.modelLibrary.enginePicks[key] == engs[1].Name, "oMLX pick")
		requireTexts(t, tt, trf("models.card.selected_engine", "engine", modelEngineLabel(engs[1])))
		overlayClickSettle(t, tt, cmpTrig)
		overlayClickSettle(t, tt, tr("models.card.follow"))
		t2Assert(t, s.modelLibrary.enginePicks[key] == "", "override cleared")
		overlayClickSettle(t, tt, cmpTrig)
		clickMatchedRole(t, tt, ui.RoleButton, trf("models.card.install_engine", "engine", modelEngineLabel(core.EngineAsset{Family: "vllm"})), true)
		settleFrames(tt)
		t2Assert(t, s.ensureDownloadsUI().engineDrawerOpen && s.ensureDownloadsUI().engineDrawerFamilyID == "vllm", "vllm drawer")
		s.ensureDownloadsUI().engineDrawerOpen = false
		settleFrames(tt)

		// 2. Configure launch drawer, Switch Active Model, Benchmark Handoff (single cancel / multi confirm), Stop Standalone.
		overlayClickSettle(t, tt, tr("models.card.configure")+" · "+models[1].Name)
		t2Assert(t, s.serviceParams.open && s.serviceParams.model == models[1].Name, "service params drawer opened")
		t2PickSelect(t, tt, tr("common.engine"), engs[3].Name)
		t2PickSelect(t, tt, tr("common.context_length"), tr("common.custom"))
		customLbl, startBtn, ctxErr := tr("models.serve.drawer.context_custom_label"), tr("common.action.start_service"), trf("models.serve.drawer.context_invalid", "limit", "32768")
		replaceTextBoxInput(t, tt, customLbl, "999999", true)
		requireTexts(t, tt, ctxErr)
		t2Assert(t, requireRole(t, tt, ui.RoleButton, startBtn).Disabled, "invalid ctx")
		replaceTextBoxInput(t, tt, customLbl, "12288", true)
		requireNoTexts(t, tt, ctxErr)
		t2Assert(t, !requireRole(t, tt, ui.RoleButton, startBtn).Disabled && s.serviceParams.engine == engs[3].Name, "valid ctx")
		overlayClickSettle(t, tt, tr("common.cancel"))
		t2Assert(t, !s.serviceParams.open, "cancel drawer")

		switched, benchStarted := false, false
		s.standalone.switchConfirm, s.standalone.switchModel, s.standalone.switchAction = true, models[2].Name, func() { switched = true }
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("common.cancel"))
		t2Assert(t, !s.standalone.switchConfirm && !switched, "switch cancel")
		s.standalone.switchConfirm, s.standalone.switchModel, s.standalone.switchAction = true, models[2].Name, func() { switched = true }
		settleFrames(tt)
		click(t, tt, tr("models.serve.action.switch_confirm"))
		drainNodeUpdates(t, updates, "switch confirm", func() bool { return !s.stoppingForHandoff && switched })

		s.managedServices = []core.EngineState{runningStandaloneSvc("svc-a", models[1].Name, engs[2].Name, "llama-cpp", 8192, 48857)}
		t2Assert(t, !s.guardStandaloneForBenchmark(func() { benchStarted = true }) && s.standalone.benchmarkConfirm, "handoff")
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("common.cancel"))
		t2Assert(t, !benchStarted, "handoff cancel")
		s.managedServices = append(s.managedServices, runningStandaloneSvc("svc-b", models[2].Name, engs[3].Name, "llama-cpp", 8192, 48858))
		s.guardStandaloneForBenchmark(func() { benchStarted = true })
		settleFrames(tt)
		requireTexts(t, tt, tr("models.serve.handoff.multi_title"), trf("models.serve.handoff.multi_message", "count", "2"))
		click(t, tt, tr("models.serve.handoff.multi_confirm"))
		drainNodeUpdates(t, updates, "handoff confirm", func() bool { return !s.stoppingForHandoff && benchStarted })

		s.managedServices, s.engineState = nil, core.EngineState{State: "running", Origin: core.EngineOriginStandalone, Family: "llama-cpp", EngineName: engs[2].Name, ModelName: models[1].Name, Port: 48857}
		settleFrames(tt)
		stopBtn := tr("common.stop") + " · " + models[1].Name
		overlayClickSettle(t, tt, stopBtn)
		requireTexts(t, tt, trf("services.card.stop_confirm_prompt", "model", models[1].Name))
		overlayClickSettle(t, tt, tr("common.confirm.dismiss"))
		t2Assert(t, s.engineState.State == "running", "stop cancel")
		overlayClickSettle(t, tt, stopBtn)
		click(t, tt, tr("services.card.stop_confirm_action"))
		drainNodeUpdates(t, updates, "stop confirmed", func() bool { return !s.busy && s.engineState.State == "stopped" })
		tt.Frame()
		requireRole(t, tt, ui.RoleButton, tr("common.start")+" · "+models[1].Name)

		dir := t.TempDir()
		modelsDir, psDir := filepath.Join(dir, "models"), filepath.Join(dir, "engines", "polystrata-main")
		dataDir, ggufPath, dirModel, psInst := filepath.Join(modelsDir, "polystrata-data"), filepath.Join(modelsDir, "Demo-Tiny.gguf"), filepath.Join(modelsDir, "Demo-MLX-Dir"), filepath.Join(psDir, "installation.json")
		packDir, strataCfg := filepath.Join(dataDir, "packs", "demo-pack"), filepath.Join(dataDir, "models", "demo", "strata-demo.json")
		for p, b := range map[string][]byte{ggufPath: bytes.Repeat([]byte("g"), 2048), filepath.Join(dirModel, "config.json"): []byte(`{"model_type":"qwen3"}`), filepath.Join(dirModel, "tokenizer.json"): []byte(`{}`), filepath.Join(dirModel, "model.safetensors"): bytes.Repeat([]byte("w"), 2048), filepath.Join(psDir, "setup.py"): []byte("print('ok')\n"), filepath.Join(psDir, "serve", "server.py"): []byte("print('srv')\n"), filepath.Join(psDir, ".inferyard-runtime.json"): []byte(`{"schema_version":1,"definition":"polystrata-runtime.v1","source":"https://example.com/ps.tar.gz"}`), psInst: []byte(`{"schema_version":3,"definition":"local-engine-installation.v1","family":"polystrata","working_directory":"` + filepath.ToSlash(psDir) + `","data_dir":"` + filepath.ToSlash(dataDir) + `"}`), filepath.Join(packDir, "weights.bin"): bytes.Repeat([]byte("p"), 2048)} {
			writeTestFile(t, p, b)
		}
		t2WriteJSON(t, strataCfg, map[string]any{"exe": "/opt/ps/strata", "args": []string{"--pack", packDir}, "model_name": "Demo Strata Pack"})
		dSvc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir, EngineInstallations: []string{psInst}})
		var reg core.Registry
		for dl := time.Now().Add(3 * time.Second); time.Now().Before(dl) && (reg.Refreshing || len(reg.Models) < 3); time.Sleep(10 * time.Millisecond) {
			reg = dSvc.Registry()
		}
		byFmt := map[string]core.ModelAsset{}
		for _, m := range reg.Models {
			byFmt[m.Format] = m
		}
		ds := newRegistryState("models", reg.Engines, reg.Models)
		ds.ctx, ds.service, ds.settings, ds.modelsTab = t.Context(), dSvc, dSvc.Settings(), modelsTabInstalled
		dtt := renderThemed(ds.view, 1280, 2200)
		defer dtt.Close()
		foldCount := 0
		for _, m := range reg.Models {
			if !m.Available {
				foldCount++
			}
		}
		if foldCount > 0 {
			overlayClickSettle(t, dtt, trf("models.installed.fold.unavailable", "count", foldCount))
		}
		for _, tc := range []struct {
			m     core.ModelAsset
			scope string
			paths []string
		}{{byFmt["gguf"], "standard", []string{ggufPath}}, {byFmt["directory"], "standard", []string{dirModel}}, {byFmt["strata_pack"], "polystrata_model", []string{strataCfg, packDir}}} {
			info, err := dSvc.InspectDeleteAsset("model", tc.m.Name)
			t2Assert(t, tc.m.Deletable && err == nil && info.Scope == tc.scope, "inspect %s", tc.m.Name)
			delLbl, msg := trf("models.action.delete_label", "name", tc.m.Name), assetDeleteConfirmMessage(pendingAssetDelete{name: tc.m.Name, path: info.TargetPath, scope: info.Scope, reclaimableBytes: info.ReclaimableBytes})
			t2OpenOverflow(t, dtt, tr("common.more")+" · "+tc.m.Name, delLbl)
			requireTexts(t, dtt, tr("models.delete.dialog_title"), msg)
			overlayClickSettle(t, dtt, tr("common.cancel"))
			t2Assert(t, t2Exists(tc.paths[0]), "cancel keeps %s", tc.paths[0])
			t2OpenOverflow(t, dtt, tr("common.more")+" · "+tc.m.Name, delLbl)
			overlayClickSettle(t, dtt, tr("models.delete.confirm_button"))
			t2Assert(t, !slices.ContainsFunc(tc.paths, t2Exists) && !slices.ContainsFunc(ds.registry.Models, func(m core.ModelAsset) bool { return m.Name == tc.m.Name }), "%s deleted", tc.m.Name)
		}
	})
}

func TestCatalogEngineFilterBehavior(t *testing.T) {
	t.Run("projection_backend_isolation_and_bundled_matrix", func(t *testing.T) {
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
		gguf := inferyard.ModelCatalogVariant{ID: "small-gguf", Engine: "llama-cpp", Format: "gguf", Quantization: "Q4_K_M", URL: "https://example.com/small.gguf", Fit: inferyard.ModelCatalogFit{Level: "optimal", Backend: "metal"}}
		mlx := inferyard.ModelCatalogVariant{ID: "small-mlx", Engine: "mlx-lm", Format: "directory", Quantization: "4-bit", URL: "https://example.com/org/small/tree/revision", Fit: gguf.Fit, RecommendedContext: 8192, RecommendedArgs: []string{"--mlx-only"}, Evidence: &inferyard.ModelCatalogEvidence{ReasoningMode: "on", Engine: "mlx-lm", SpeedTPS: ptr(99.1), Passed: ptr(4), Total: ptr(5)}}
		next, prism := gguf, gguf
		next.ID, prism.ID, prism.Quantization = "next-gguf", "special-gguf", "PQ2_0"
		fams := []inferyard.ModelCatalogFamily{t2CatalogFamily("Mixed", "Qwen3", gguf, mlx), t2CatalogFamily("New", "Qwen4-MoE", next), t2CatalogFamily("Special", "Ternary-Bonsai", prism)}

		s, st := newRegistryState("models", nil, nil), &modelCatalogUIState{curationFilter: "all", intentFilter: "all", engineFilter: "omlx"}
		got, other := s.filterCatalogFamilies(fams, st, "", "en")
		t2Assert(t, len(got) == 1 && len(other) == 0 && len(got[0].Variants) == 1, "1 projected dir")
		v := got[0].BestVariant
		t2Assert(t, v.ID == "small-mlx" && v.Engine == "omlx" && v.Evidence == nil && len(v.RecommendedArgs) == 0 && v.RecommendedContext == 0 && fams[0].Variants[1].Evidence != nil && v.URL == fams[0].Variants[1].URL, "projection isolation")
		mNone, _ := s.filterCatalogFamilies(fams, st, "small-gguf", "en")
		st.engineFilter = "mlx-lm"
		mMLX, _ := s.filterCatalogFamilies(fams, st, "small-mlx", "en")
		t2Assert(t, len(mNone) == 0 && len(mMLX) == 1 && mMLX[0].BestVariant.Evidence == fams[0].Variants[1].Evidence, "search & evidence")

		gpuV := inferyard.ModelCatalogVariant{ID: "ord", Format: "gguf", Engine: "llama-cpp", Fit: inferyard.ModelCatalogFit{Backend: "cuda"}, Evidence: &inferyard.ModelCatalogEvidence{ReasoningMode: "on", Engine: "llama.cpp", Backends: []string{"cuda"}, SpeedTPS: ptr(50.0)}, RecommendedArgs: []string{"--gpu-only"}, RecommendedContext: 8192}
		cpuProj, ok := catalogFamilyForEngineOnPlatform(t2CatalogFamily("Test", "Qwen3", gpuV), gpuV.Engine, []core.EngineAsset{{Family: gpuV.Engine, Backend: "cpu"}}, false)
		t2Assert(t, ok && cpuProj.BestVariant.Evidence == nil && len(cpuProj.BestVariant.RecommendedArgs) == 0 && cpuProj.BestVariant.RecommendedContext == 0, "CPU inherited GPU data")

		snap, ok := core.EvaluateBundledModelCatalog(json.RawMessage(`{"hardware":{"platform":"Darwin","architecture":"arm64","memory_total_bytes":68719476736}}`))
		t2Assert(t, ok && len(snap.Families) > 0, "bundled catalog")
		engs := []core.EngineAsset{{Name: "upstream", Family: "llama-cpp", Version: "b12973", Distribution: "ggml-org"}, {Name: "fork", Family: "llama-cpp", Version: "b12232", Distribution: "PrismML"}, {Name: "mlx", Family: "mlx-lm", Backend: "metal"}, {Name: "server", Family: "omlx", Backend: "metal"}, {Name: "metal", Family: "vllm", Backend: "metal"}, {Name: "cuda", Family: "vllm", Backend: "cuda"}, {Name: "poly", Family: "polystrata"}, {Name: "strata", Family: "strata"}, {Name: "ninfer", Family: "ninfer"}, {Name: "splash", Family: "splash", Backend: "metal"}}
		sb, covered, total := newRegistryState("models", engs, nil), map[string]bool{}, 0
		for _, fam := range snap.Families {
			total += len(fam.Variants)
			for _, bv := range fam.Variants {
				opts := sb.standaloneEngineOptions(core.CatalogVariantModel(fam, bv))
				t2Assert(t, len(opts) > 0, "no engine for %s", bv.ID)
				for _, eng := range engs {
					proj, found := catalogFamilyForEngineOnPlatform(t2CatalogFamily(fam.Title, fam.Architecture, bv), eng.Family, []core.EngineAsset{eng}, false)
					t2Assert(t, found == hasSelectOption(opts, eng.Name), "%s/%s mismatch", bv.ID, eng.Name)
					if found && proj.BestVariant.Engine == core.CatalogVariantEngineFamily(bv) {
						covered[bv.ID+"@"+core.CatalogVariantEngineFamily(bv)] = true
					}
				}
			}
		}
		t2Assert(t, len(covered) == total, "covered %d/%d", len(covered), total)
	})

	t.Run("strata_qwen4_zero_model_installed_switch_and_gsq", func(t *testing.T) {
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
		strataEng := core.EngineAsset{Name: "Strata · v0.2.26", Family: inferyard.StrataFamily, Backend: "metal", Version: "v0.2.26", Path: "/engines/strata/installation.json", Managed: true}
		llamaOld := core.EngineAsset{Name: "llama.cpp · b12232", Family: "llama-cpp", Backend: "metal", Version: "b12232", Distribution: "ggml-org", Path: "/engines/llama-old"}
		llamaNew := core.EngineAsset{Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Version: "b12977", Distribution: "ggml-org", Path: "/engines/llama-new", Managed: true}
		qwen4, reap := core.ModelAsset{Name: "Qwen4-35B-A3B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/m/qwen4.gguf", Available: true}, core.ModelAsset{Name: "Qwen4-27B-A3B-Heretic-REAP-IQ4_XS.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/m/reap.gguf", Available: true}
		mtp, pack := core.ModelAsset{Name: "mtp-Qwen4-35B-A3B-Q8_0.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/m/mtp.gguf", Available: true}, core.ModelAsset{Name: "qwen4-35b-a3b-balanced", Format: "strata_pack", PackFamily: inferyard.StrataFamily, Path: "/m/strata/balanced", Available: true}
		gemma := core.ModelAsset{Name: "Gemma-4-26B.gguf", Format: "gguf", Architecture: "gemma4", Path: "/m/gemma4.gguf", Available: true}

		s := readyState("engines")
		s.device.Snapshot, s.registry = json.RawMessage(testAppleSiliconSnapshot), core.Registry{Engines: []core.EngineAsset{strataEng, llamaNew}, Models: []core.ModelAsset{pack, qwen4, reap, mtp, gemma}}
		t2Assert(t, compatibleBenchmarkEngine(qwen4, strataEng) && !compatibleBenchmarkEngine(reap, strataEng) && !compatibleBenchmarkEngine(mtp, strataEng), "Strata compat")
		snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
		t2Assert(t, slices.Contains(s.catalogEngineFilterFamilies("local", snap, "all"), inferyard.StrataFamily) && s.supportedModelsCount("local", snap, inferyard.StrataFamily, "") > 0 && s.installedModelsCount("local", inferyard.StrataFamily, "") == 2, "Strata counts")

		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()
		goEngines := func() { s.navigateTo("engines", ""); settleFrames(tt) }
		sInstLbl, sSupLbl := trf("models.engine.action.installed_models_label", "name", "Strata"), trf("models.engine.action.supported_models_label", "name", "Strata")
		instBtn, ok1 := tt.AccessNamed(sInstLbl)
		supBtn, ok2 := tt.AccessNamed(sSupLbl)
		t2Assert(t, ok1 && !instBtn.Disabled && ok2 && !supBtn.Disabled, "enabled Strata buttons")
		overlayClickSettle(t, tt, sInstLbl)
		t2Assert(t, s.selected == "models" && s.modelsTab == modelsTabInstalled && s.modelLibrary.installedEngineFilter == inferyard.StrataFamily, "installed jump")
		requireTexts(t, tt, pack.Name, qwen4.Name)
		requireNoTexts(t, tt, gemma.Name, reap.Name)
		goEngines()
		overlayClickSettle(t, tt, sSupLbl)
		t2Assert(t, s.modelsTab == modelsTabDownloadable && s.modelCatalog.engineFilter == inferyard.StrataFamily, "downloadable jump")

		// Zero-catalog Strata: 1 installed -> Installed(1) fallback; 0 installed -> disabled + Browse All recovery.
		nonStrata := inferyard.ModelCatalogSnapshot{Families: []inferyard.ModelCatalogFamily{t2CatalogFamily("Qwen3-8B", "Qwen3", inferyard.ModelCatalogVariant{ID: "q3", Engine: "llama-cpp", Format: "gguf", Quantization: "Q4_K_M", URL: "https://example.com/q3.gguf", Fit: inferyard.ModelCatalogFit{Level: "optimal", Backend: "metal"}})}}
		s.ensureModelCatalogUI().snapshots["local"], s.ensureModelCatalogUI().snapshotHashes["local"], s.registry.Models = nonStrata, "", []core.ModelAsset{pack}
		goEngines()
		fbBtn, ok := tt.AccessNamed(sSupLbl)
		t2Assert(t, ok && !fbBtn.Disabled && tt.HasText(trf("models.engine.action.installed_count", "count", 1)), "Installed(1) fallback")
		overlayClickSettle(t, tt, sSupLbl)
		t2Assert(t, s.modelsTab == modelsTabInstalled && s.modelLibrary.installedEngineFilter == inferyard.StrataFamily, "fallback jumps Installed")

		s.registry.Models = nil
		goEngines()
		t2Assert(t, !slices.Contains(s.catalogEngineFilterFamilies("local", nonStrata, "all"), inferyard.StrataFamily) && slices.Contains(s.catalogEngineFilterFamilies("local", nonStrata, inferyard.StrataFamily), inferyard.StrataFamily), "zero-model filter")
		disBtn, _ := tt.AccessNamed(sSupLbl)
		t2Assert(t, disBtn.Disabled && disBtn.Description == tr("models.catalog.engine.strata_empty_desc"), "disabled Strata")
		s.browseModels(inferyard.StrataFamily, "")
		settleFrames(tt)
		requireTexts(t, tt, tr("models.catalog.engine.strata_empty_title"), tr("models.catalog.engine.strata_empty_desc"))
		overlayClickSettle(t, tt, tr("models.catalog.browse_all"))
		t2Assert(t, s.modelCatalog.engineFilter == "all", "browse all clears")

		s.modelsTab, s.registry = modelsTabInstalled, core.Registry{Engines: []core.EngineAsset{llamaOld, llamaNew, strataEng}, Models: []core.ModelAsset{qwen4, gemma}}
		s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedQuery = "llama-cpp", llamaOld.Name, "Qwen4"
		settleFrames(tt)
		requireTexts(t, tt, trf("models.installed.engine.no_matches", "name", llamaOld.Name))
		overlayClickSettle(t, tt, trf("models.catalog.engine.version", "name", llamaNew.Name))
		t2Assert(t, s.modelLibrary.installedEngineName == llamaNew.Name && s.modelLibrary.installedQuery == "Qwen4" && tt.HasText(qwen4.Name) && !tt.HasText(gemma.Name), "version switch")
		overlayClickSettle(t, tt, trf("models.catalog.engine.clear_version", "name", llamaNew.Name))
		t2Assert(t, s.modelLibrary.installedEngineFilter == "llama-cpp" && s.modelLibrary.installedEngineName == "" && s.modelLibrary.installedQuery == "Qwen4", "clear version")
		s.modelLibrary.installedQuery, s.modelLibrary.installedEngineFilter = "", "mlx-lm"
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("models.installed.show_all"))
		t2Assert(t, s.modelLibrary.installedEngineFilter == "all" && tt.HasText(qwen4.Name) && tt.HasText(gemma.Name), "show all")
		s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName = inferyard.StrataFamily, strataEng.Name
		s.resetTargetTransientSelections()
		t2Assert(t, s.modelLibrary.installedEngineFilter == "all" && s.modelLibrary.installedEngineName == "", "reset transient")

		// Uninstalled Darwin excludes Metal-unsupported GSQ; Linux retains GSQ.
		gsq, ud, broken := core.ModelAsset{Name: "Qwen4-35B-A3B-GSQ-RCO-IQ3_XXS-Strata-00001-of-00002.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/m/gsq.gguf", Available: true}, core.ModelAsset{Name: "Qwen4-35B-A3B-UD-IQ4_XS-00001-of-00002.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/m/ud.gguf", Available: true}, core.ModelAsset{Name: "qwen4-broken", Format: "strata_pack", PackFamily: inferyard.StrataFamily, Path: "/m/b.json", Available: false, Reason: "polystrata_config_model_missing"}
		sMac, sLin, stF := readyState("models"), readyState("models"), &modelCatalogUIState{curationFilter: "all", intentFilter: "all", engineFilter: inferyard.StrataFamily}
		sMac.device.Snapshot, sMac.ensureDownloadsUI().hostPlatform, sMac.registry = json.RawMessage(testAppleSiliconSnapshot), "darwin/arm64", core.Registry{Models: []core.ModelAsset{gsq, ud, broken}}
		sLin.device.Snapshot, sLin.ensureDownloadsUI().hostPlatform, sLin.registry = json.RawMessage(`{"hardware":{"platform":"Linux","architecture":"x86_64","memory_total_bytes":68719476736,"gpus":[{"name":"NVIDIA RTX 4090","vendor":"nvidia","vram_bytes":25769803776}]}}`), "linux/amd64", core.Registry{Models: []core.ModelAsset{gsq, ud}}
		hasVariant := func(st *viewState, pred func(inferyard.ModelCatalogVariant) bool) bool {
			c, e := st.filterCatalogFamilies(st.modelCatalogSnapshotFor("local", st.device.Snapshot).Families, stF, "gsq", "en")
			return slices.ContainsFunc(append(c, e...), func(f inferyard.ModelCatalogFamily) bool { return slices.ContainsFunc(f.Variants, pred) })
		}
		t2Assert(t, !hasVariant(sMac, func(v inferyard.ModelCatalogVariant) bool {
			l := strings.ToLower(v.ID + " " + v.Quantization)
			return strings.Contains(l, "gsq") && (strings.Contains(l, "iq2") || strings.Contains(l, "iq3") || strings.Contains(l, "q2kxl") || strings.Contains(l, "q2_k_xl"))
		}), "Darwin excludes GSQ")
		macF := sMac.filterInstalledModelsWithEngine(sMac.registry.Models, "", inferyard.StrataFamily, "")
		t2Assert(t, len(macF) == 1 && macF[0].Name == ud.Name && sMac.installedModelsCount("local", inferyard.StrataFamily, "") == 1 && len(sMac.filterInstalledModelsWithEngine(sMac.registry.Models, "", "all", "")) == 3, "Darwin installed")
		t2Assert(t, len(sLin.filterInstalledModelsWithEngine(sLin.registry.Models, "", inferyard.StrataFamily, "")) == 2 && hasVariant(sLin, func(v inferyard.ModelCatalogVariant) bool {
			return strings.Contains(strings.ToLower(v.ID), "gsq-rco-iq3")
		}), "Linux keeps GSQ")
	})
}

func TestModelDownloadConfirmLocalAndRemote(t *testing.T) {
	t.Run("local_missing_satisfied_strata_and_manual_platforms", func(t *testing.T) {
		svc, mu, calls := t2NewDownloadService(t)
		t.Cleanup(core.SetTestPrepareEngine(func(_ context.Context, o provisioning.EnginePrepareOptions) (map[string]any, error) {
			mu.Lock()
			*calls = append(*calls, []string{"engine", "prepare", "--source", o.Source})
			mu.Unlock()
			exe := filepath.Join(o.OutDir, "llama-server")
			writeTestFile(t, exe, []byte("#!/bin/sh\n"))
			return map[string]any{"engine": exe, "bytes": int64(8), "sha256": t2TestSHA}, nil
		}))
		s := readyState("models")
		s.ctx, s.service, s.settings, s.modelsTab, s.device.Snapshot, s.modelLibrary.catalogQuery = t.Context(), svc, svc.Settings(), modelsTabDownloadable, json.RawMessage(testAppleSiliconSnapshot), "Qwen3-0.6B"
		s.ensureDownloadsUI().hostPlatform, s.ensureDownloadsUI().modelSource = "darwin/arm64", core.DownloadSourceHuggingFace
		updates, tt := t2BindRefresh(s, nil), renderThemed(s.view, 1280, 2200)
		qwen06, _ := core.CatalogEntryByID("model-qwen3-0.6b-q8")
		openConfirm := func() {
			overlayClickSettle(t, tt, trf("models.catalog.variants_aria", "model", "Qwen3-0.6B", "count", 2))
			overlayClickSettle(t, tt, "Q8_0 llama-cpp")
			overlayClickSettle(t, tt, trf("downloads.model_drawer.download_this_label", "id", qwen06.ID))
			t2Assert(t, s.pendingModelDownload != nil && s.pendingModelDownload.plan.Kind == modelDownloadInstallEngine, "install-engine confirm")
		}
		openConfirm()
		requireTexts(t, tt, tr("downloads.confirm.title.install_engine"), tr("downloads.confirm.action.model_only"), tr("downloads.confirm.action.install_and_download"))
		overlayClickSettle(t, tt, tr("common.cancel"))
		t2Assert(t, s.pendingModelDownload == nil && len(svc.Downloads()) == 0, "cancel clears")
		openConfirm()
		click(t, tt, tr("downloads.confirm.action.model_only"))
		drainNodeUpdates(t, updates, "model only", func() bool { return !s.busy })
		t2WaitCall(t, mu, calls, func(a []string) bool { return len(a) >= 2 && a[0] == "model" && a[1] == "acquire" }, "model-only")
		t2WaitDownloadDone(t, svc, "model")
		mu.Lock()
		t2Assert(t, !slices.ContainsFunc(*calls, func(c []string) bool { return len(c) > 0 && c[0] == "engine" }), "model-only no engine")
		*calls = nil
		mu.Unlock()

		s.ensureDownloadsUI().customModelURL = "https://huggingface.co/unsloth/Qwen3-4B-GGUF/resolve/main/Qwen3-4B-Q4_K_M.gguf"
		settleFrames(tt)
		overlayClickSettle(t, tt, tr("downloads.models.custom_url_fold"))
		overlayClickSettle(t, tt, tr("downloads.models.download_custom_label"))
		click(t, tt, tr("downloads.confirm.action.install_and_download"))
		drainNodeUpdates(t, updates, "both", func() bool { return !s.busy })
		t2WaitCall(t, mu, calls, func(a []string) bool { return len(a) >= 2 && a[0] == "engine" && a[1] == "prepare" }, "engine prepare")
		t2WaitCall(t, mu, calls, func(a []string) bool { return len(a) >= 2 && a[0] == "model" && a[1] == "acquire" }, "model acquire")
		t2WaitDownloadDone(t, svc, "engine")
		t2WaitDownloadDone(t, svc, "model")

		// Ready/pending/in-flight skip dialog; local strata_pack 2-button; Windows manual-only; Darwin Strata-preferred.
		s2, mCalls, pCalls, eCalls := readyState("models"), 0, 0, 0
		s2.ensureDownloadsUI().hostPlatform = "darwin/arm64"
		up2 := t2BindRefresh(s2, nil)
		mkTaskFn := func(cnt *int, id, kind string) (core.DownloadTask, *core.ApiError) {
			*cnt++
			return core.DownloadTask{TaskId: id, Kind: kind, State: "downloading"}, nil
		}
		s2.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
			createModelDownload: func(context.Context, core.CreateDownloadRequest, string) (core.DownloadTask, *core.ApiError) {
				return mkTaskFn(&mCalls, "m", "model")
			},
			createPolystrataModel: func(core.PolystrataModelRequest) (core.DownloadTask, *core.ApiError) {
				return mkTaskFn(&pCalls, "p", "polystrata_model")
			},
			createEngineDownload: func(string, string) (core.DownloadTask, *core.ApiError) { return mkTaskFn(&eCalls, "e", "engine") },
		}
		ggufIntent, eng := localCustomModelDownloadIntent("https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/resolve/main/Qwen3-0.6B-Q8_0.gguf", "", nil), []core.EngineAsset{{Name: "llama-cpp · b12973", Family: "llama-cpp", Version: "b12973"}}
		for _, tc := range []struct {
			e []core.EngineAsset
			c core.EngineCheckOverview
			d []core.DownloadTask
		}{
			{eng, eligibleChecks(eng...), nil},
			{eng, core.EngineCheckOverview{Supported: true, Engines: map[string]core.EngineEligibility{eng[0].Name: {State: core.EngineCheckChecking, Family: "llama-cpp"}}}, nil},
			{nil, core.EngineCheckOverview{Supported: true}, []core.DownloadTask{{TaskId: "e1", Kind: "engine", DisplayName: "llama.cpp · b12973", SourceUrl: "https://github.com/ggml-org/llama.cpp/releases/download/b12973/llama-b12973-bin-macos-arm64.tar.gz", State: "downloading"}}},
		} {
			s2.registry.Engines, s2.checks, s2.downloads = tc.e, tc.c, tc.d
			s2.requestModelDownload(ggufIntent)
			t2Assert(t, s2.pendingModelDownload == nil, "should skip dialog")
			drainNodeUpdates(t, up2, "skip", func() bool { return !s2.busy })
		}
		t2Assert(t, mCalls == 3, "3 direct downloads")

		s2.downloads = nil
		strata, _ := core.CatalogEntryByID("polystrata-qwen38-q2-0")
		s2.requestModelDownload(localCatalogEntryDownloadIntent(strata, core.DownloadSourceHuggingFace, ""))
		t2Assert(t, s2.pendingModelDownload != nil && s2.pendingModelDownload.plan.Kind == modelDownloadInstallEngine && !s2.pendingModelDownload.plan.AllowModelOnly, "strata_pack 2-btn")
		tt2 := renderThemed(s2.view, 1280, 1200)
		requireTexts(t, tt2, tr("downloads.confirm.title.install_engine"), tr("downloads.confirm.action.install_and_download"))
		requireNoRole(t, tt2, ui.RoleButton, tr("downloads.confirm.action.model_only"))
		click(t, tt2, tr("downloads.confirm.action.install_and_download"))
		drainNodeUpdates(t, up2, "strata", func() bool { return !s2.busy })
		t2Assert(t, pCalls == 1, "1 polystrata call")

		s2.ensureDownloadsUI().hostPlatform = "windows/amd64"
		qwen4, _ := core.CatalogEntryByID("model-qwen4-35b-a3b-q4km")
		s2.requestModelDownload(localCatalogEntryDownloadIntent(qwen4, core.DownloadSourceHuggingFace, qwen4.URL))
		t2Assert(t, s2.pendingModelDownload != nil && s2.pendingModelDownload.plan.Kind == modelDownloadManualEngine, "Windows manual")
		settleFrames(tt2)
		requireTexts(t, tt2, tr("downloads.confirm.title.manual_engine"), tr("downloads.confirm.action.download_anyway"))
		requireNoRole(t, tt2, ui.RoleButton, tr("downloads.confirm.action.install_and_download"))
		click(t, tt2, tr("downloads.confirm.action.download_anyway"))
		drainNodeUpdates(t, up2, "manual", func() bool { return !s2.busy })
		t2Assert(t, mCalls == 4 && eCalls == 0 && s2.resolveModelDownloadPlan(localCustomModelDownloadIntent("https://huggingface.co/mlx-community/Qwen4-35B-A3B-4bit/tree/main", "", nil)).Kind == modelDownloadManualEngine, "Windows manual dir")

		s2.ensureDownloadsUI().hostPlatform = "darwin/arm64"
		si := localCatalogEntryDownloadIntent(qwen4, core.DownloadSourceHuggingFace, qwen4.URL)
		si.PreferredEngine = "strata"
		t2Assert(t, s2.resolveModelDownloadPlan(si).Kind == modelDownloadInstallEngine && s2.resolveModelDownloadPlan(si).Family.ID == "strata", "Strata auto-install")
		s2.registry.Engines = []core.EngineAsset{{Name: "Strata · v0.2.26", Family: "strata", Backend: "metal", Version: "v0.2.26"}}
		s2.checks = eligibleChecks(s2.registry.Engines...)
		t2Assert(t, s2.resolveModelDownloadPlan(localCatalogEntryDownloadIntent(qwen4, core.DownloadSourceHuggingFace, qwen4.URL)).Kind == modelDownloadProceedDirect, "installed Strata direct")
	})

	t.Run("local_mlx_vlm_repair_and_remote_confirm_flows", func(t *testing.T) {
		dir := t.TempDir()
		t2SetupMLXVenv(t, filepath.Join(dir, "engines", "mlx-lm-0.32.2"), "0.32.2", "", false)
		t2WriteJSON(t, filepath.Join(dir, "settings.json"), core.UserSettings{WorkspaceRoot: &dir})
		repairCh, modelCh := make(chan []string, 1), make(chan string, 1)
		t.Cleanup(core.SetTestAcquireModel(func(_ context.Context, o provisioning.ModelAcquireOptions) (map[string]any, error) {
			modelCh <- o.Source
			return map[string]any{"path": o.OutDir, "bytes": int64(8), "sha256": t2TestSHA}, nil
		}))
		svc, err := core.New(t.Context(), core.Options{SettingsPath: filepath.Join(dir, "settings.json"), EngineUpdate: core.EngineUpdateOptions{Platform: "darwin/arm64", ExecUpgrade: func(_ context.Context, _ string, args ...string) (core.CommandOutput, error) {
			repairCh <- slices.Clone(args)
			return core.CommandOutput{ExitCode: 0}, nil
		}}})
		t2Assert(t, err == nil, "core.New: %v", err)
		t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })

		reg := svc.Registry()
		t2Assert(t, len(reg.Engines) == 1 && core.EngineNeedsMLXVLMRepair(reg.Engines[0]), "mlx-lm needs repair")
		s := readyState("models")
		s.ctx, s.service, s.settings, s.registry, s.checks, s.ensureDownloadsUI().hostPlatform = t.Context(), svc, svc.Settings(), reg, eligibleChecks(reg.Engines...), "darwin/arm64"
		updates := t2BindRefresh(s, nil)
		qwen4MLX, _ := core.CatalogEntryByID("model-qwen4-35b-a3b-mlx-4bit")
		s.requestModelDownload(localCatalogEntryDownloadIntent(qwen4MLX, core.DownloadSourceHuggingFace, qwen4MLX.URL))
		t2Assert(t, s.pendingModelDownload != nil && s.pendingModelDownload.plan.Kind == modelDownloadRepairMLXVLM, "repair confirm")
		tt := renderThemed(s.view, 1280, 1200)
		requireTexts(t, tt, tr("downloads.confirm.title.repair_mlx_vlm"), engines.MinMLXVLMVersion, tr("downloads.confirm.action.repair_and_download"))
		click(t, tt, tr("downloads.confirm.action.repair_and_download"))
		drainNodeUpdates(t, updates, "repair", func() bool { return !s.busy })
		gotArgs := <-repairCh
		t2WaitDownloadDone(t, svc, "engine_update")
		t2WaitDownloadDone(t, svc, "model")
		t2Assert(t, slices.Contains(gotArgs, provisioning.MLXVLMWheelURL) && slices.Contains(gotArgs, "tiktoken") && strings.Contains(<-modelCh, "Qwen4-35B-A3B-MLX-4bit"), "repair args")
		s.registry.Engines[0].MLXVLMVersion = "0.8.4"
		t2Assert(t, s.resolveModelDownloadPlan(localCatalogEntryDownloadIntent(qwen4MLX, core.DownloadSourceHuggingFace, qwen4MLX.URL)).Kind == modelDownloadProceedDirect, "0.8.4 direct")
		s.registry.Engines = []core.EngineAsset{{Name: "mlx-lm-brew", Family: "mlx-lm", Path: "/opt/homebrew/bin/mlx_lm.server", InstallMode: "binary"}}
		s.checks, s.downloads = eligibleChecks(s.registry.Engines...), nil
		brew := s.resolveModelDownloadPlan(localCatalogEntryDownloadIntent(qwen4MLX, core.DownloadSourceHuggingFace, qwen4MLX.URL))
		t2Assert(t, brew.Kind == modelDownloadInstallEngine && brew.Family.ID == "mlx-lm", "brew fallback")

		// Remote Linux GPU catalog + custom URL confirm; remote macOS mlx-vlm repair (no host FS read) + no-replace + manual PolyStrata + node switch clear.
		rs := remoteFormTestState("models", true)
		node, rUp := &rs.nodes.snapshots[0], t2BindRefresh(rs, nil)
		node.DeviceSnapshot.Snapshot, node.AssetsSnapshot.Parsed = testNodeDeviceJSON("linux", "amd64", "Ryzen", 64, "NVIDIA GeForce RTX 4090", 24, 1), &inferyard.AssetScan{}
		var started []core.NodeDownloadStartRequest
		rs.nodes.startDownloadFn = func(_ context.Context, _ string, r core.NodeDownloadStartRequest) (core.RemoteDownloadTask, *core.ApiError) {
			started = append(started, r)
			return core.RemoteDownloadTask{TaskID: "r-" + r.Kind, Kind: r.Kind, Title: r.Title, State: "queued"}, nil
		}
		q06, _ := core.CatalogEntryByID("model-qwen3-0.6b-q8")
		rs.requestModelDownload(remoteCatalogEntryDownloadIntent(*node, q06, core.DownloadSourceHuggingFace))
		rtt := renderThemed(rs.view, 1280, 1400)
		confirmRemote := func(btnKey string) {
			click(t, rtt, tr(btnKey))
			drainNodeUpdates(t, rUp, btnKey, func() bool { return !rs.busy })
		}
		requireTexts(t, rtt, tr("downloads.confirm.title.install_engine"), "Linux GPU")
		confirmRemote("downloads.confirm.action.install_and_download")
		t2Assert(t, len(started) == 2 && started[0].Family == "llama-cpp" && started[1].Kind == "model", "remote catalog")

		started, rs.modelsTab, rs.nodes.remoteCustomURL = nil, modelsTabDownloadable, "https://huggingface.co/unsloth/Qwen3-4B-GGUF/resolve/main/Qwen3-4B-Q4_K_M.gguf"
		settleFrames(rtt)
		rs.pageScroll().ScrollTo(0, 1e6, ui.Animation{})
		settleFrames(rtt)
		overlayClickSettle(t, rtt, trf("nodes.lib.custom_url_fold", "node", "Linux GPU"))
		rs.pageScroll().ScrollTo(0, 1e6, ui.Animation{})
		settleFrames(rtt)
		overlayClickSettle(t, rtt, trf("nodes.lib.custom_url_submit", "node", "Linux GPU"))
		confirmRemote("downloads.confirm.action.install_and_download")
		t2Assert(t, len(started) == 2 && rs.nodes.remoteCustomURL == "", "remote custom")

		localInst := t2SetupMLXVenv(t, filepath.Join(t.TempDir(), "mlx-lm-managed"), "0.32.2", "0.8.4", false)
		node.Record.Platform, node.Record.DisplayName = "darwin/arm64", "Mac Studio"
		node.AssetsSnapshot.Parsed = &inferyard.AssetScan{Engines: []inferyard.ScannedEngine{{Path: localInst, Family: "mlx-lm", Version: "0.32.2", InstallMode: "managed_venv", Managed: ptr(true), Deletable: ptr(true), Packages: map[string]string{"mlx-lm": "0.32.2"}}, {Path: "/Users/mac/engines/llama-cpp-b8000/llama-server", Family: "llama-cpp", Version: "b8000", InstallMode: "binary", Managed: ptr(true), Deletable: ptr(true)}}}
		t2Assert(t, core.EngineMLXVLMVersion(core.ProjectNodeRegistry(*node).Engines[0]) == "", "never read host FS")
		started = nil
		rs.requestModelDownload(remoteCatalogEntryDownloadIntent(*node, qwen4MLX, core.DownloadSourceHuggingFace))
		settleFrames(rtt)
		requireTexts(t, rtt, tr("downloads.confirm.title.repair_mlx_vlm"), "Mac Studio")
		confirmRemote("downloads.confirm.action.repair_and_download")
		t2Assert(t, len(started) == 2 && started[0].Upgrade && started[0].ReplacePath == localInst && slices.Equal(started[0].WheelURLs, provisioning.MLXVLMRepairWheelURLs()) && slices.Equal(started[0].Packages, provisioning.MLXVLMRepairPackages()), "remote repair")

		started, rs.nodes.engineUpdateTargets, rs.nodes.remoteCustomURL = nil, nil, "https://huggingface.co/unsloth/Qwen4-35B-A3B-GGUF/resolve/main/Qwen4-35B-A3B-Q4_K_M.gguf"
		settleFrames(rtt)
		rs.pageScroll().ScrollTo(0, 1e6, ui.Animation{})
		settleFrames(rtt)
		overlayClickSettle(t, rtt, trf("nodes.lib.custom_url_submit", "node", "Mac Studio"))
		confirmRemote("downloads.confirm.action.install_and_download")
		t2Assert(t, len(started) == 2 && !started[0].Upgrade && started[0].ReplacePath == "" && len(rs.nodes.engineUpdateTargets[node.Record.NodeID]) == 0, "no replace older engine")

		rs.requestModelDownload(remoteCatalogEntryDownloadIntent(*node, core.CatalogEntry{ID: "polystrata-lfm25", Kind: core.CatalogModel, Format: "gguf", Family: "polystrata", PolystrataFamily: "lfm25", PolystrataModel: "UD-Q4_K_XL"}, core.DownloadSourceHuggingFace))
		t2Assert(t, rs.pendingModelDownload != nil && rs.pendingModelDownload.plan.Kind == modelDownloadManualEngine, "remote polystrata manual")
		rs.nodes.setActiveNodeFn = func(string) *core.ApiError { return nil }
		rs.selectViewNode(core.LocalNodeID)
		t2Assert(t, rs.pendingModelDownload == nil, "node switch clears pending")
	})
}

func TestDownloadSourceGuidanceAndHFMirror(t *testing.T) {
	var hfOnlyURL, hasMirrorURL string
	for _, e := range core.Catalog() {
		if e.Kind == core.CatalogModel && e.Format != "strata_pack" && isHuggingFaceURL(e.URL) {
			if strings.TrimSpace(e.MirrorURL) == "" {
				hfOnlyURL = pick(hfOnlyURL != "", hfOnlyURL, e.URL)
			} else {
				hasMirrorURL = pick(hasMirrorURL != "", hasMirrorURL, e.URL)
			}
		}
	}
	t2Assert(t, hfOnlyURL != "" && hasMirrorURL != "", "missing HF samples")
	hfOnlyMir, hasMirMir := strings.Replace(hfOnlyURL, "https://huggingface.co/", "https://hf-mirror.com/", 1), strings.Replace(hasMirrorURL, "https://huggingface.co/", "https://hf-mirror.com/", 1)
	genHF, genHFMir := "https://huggingface.co/custom/repo/blob/main/demo.gguf", "https://hf-mirror.com/custom/repo/blob/main/demo.gguf"
	hfCfg := func(mirror bool, p, ep string) core.SettingsResponse {
		return core.SettingsResponse{Settings: core.UserSettings{UseHFMirror: pick(mirror, ptr(true), nil), DownloadProxy: pick(p != "", ptr(p), nil)}, Effective: core.EffectiveSettings{UseHFMirror: mirror, EffectiveHFEndpoint: pick(mirror, core.HFMirrorEndpoint, ep), HFEndpointSource: pick(mirror, core.HFEndpointSourceMirrorSetting, core.HFEndpointSourceEnv)}}
	}
	defCfg := core.SettingsResponse{Settings: core.UserSettings{UseHFMirror: ptr(false)}, Effective: core.EffectiveSettings{HFEndpointSource: core.HFEndpointSourceOfficialSetting, EffectiveHFEndpoint: "https://huggingface.co"}}
	connErr := func(c string) *core.ApiError {
		return &core.ApiError{Code: c, Message: pick(c == "model_download_failed", c, ""), Details: map[string]any{"failure_stage": "download_open", "failure_cause": "connection_error"}}
	}
	mkTask := func(id, u string, e *core.ApiError) core.DownloadTask {
		return core.DownloadTask{TaskId: id, Kind: "model", State: "failed", DisplayName: "Demo HF", SourceUrl: u, Error: pick(e != nil, e, &core.ApiError{Code: "cli_error", Details: map[string]any{"failure_cause": "network_timeout"}})}
	}

	t.Setenv("HF_ENDPOINT", "")
	t2Assert(t, isHuggingFaceURL(genHF) && isHuggingFaceURL(genHFMir) && !isHuggingFaceURL("https://modelscope.cn/models/o/r/blob/master/d.gguf"), "isHuggingFaceURL")
	t2Assert(t, !isHFMirrorURL(genHF) && !isHFMirrorURL("https://hf.co/o/r/blob/main/d.gguf") && !isHFMirrorURL("https://modelscope.cn/m/d.gguf") && isHFMirrorURL(genHFMir), "isHFMirrorURL")
	t.Setenv("HF_ENDPOINT", "https://mirror.corp.example:8443")
	t2Assert(t, isHuggingFaceURL("https://mirror.corp.example:8443/o/r/blob/main/d.gguf") && isHFMirrorURL("https://mirror.corp.example:8443/o/r/blob/main/d.gguf"), "custom HF_ENDPOINT")
	t.Setenv("HF_ENDPOINT", "https://huggingface.co")
	t2Assert(t, !isHFMirrorURL(genHF), "origin HF_ENDPOINT")
	for _, tc := range []struct {
		cfg  core.SettingsResponse
		want hfMirrorMode
	}{{defCfg, hfMirrorOff}, {core.SettingsResponse{Settings: core.UserSettings{UseHFMirror: ptr(true)}}, hfMirrorBySetting}, {core.SettingsResponse{Effective: core.EffectiveSettings{UseHFMirror: true}}, hfMirrorBySetting}, {core.SettingsResponse{Effective: core.EffectiveSettings{HFEndpointSource: core.HFEndpointSourceMirrorSetting}}, hfMirrorBySetting}, {hfCfg(false, "", "https://mirror.corp.example/hf"), hfMirrorByEnv}, {hfCfg(false, "", "https://hf-mirror.com"), hfMirrorByEnv}, {hfCfg(false, "", "https://hf.co"), hfMirrorOff}, {hfCfg(false, "", "https://cdn.huggingface.co."), hfMirrorOff}} {
		t2Assert(t, effectiveHFMirrorMode(tc.cfg) == tc.want, "mirror mode mismatch")
	}

	for _, locale := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		t.Run("hints_and_ui_"+locale, func(t *testing.T) {
			t.Setenv("HF_ENDPOINT", "")
			t.Cleanup(l10n.SetTestLocale(locale))
			for _, tc := range []struct {
				u     string
				proxy bool
				mode  hfMirrorMode
				key   string
			}{{hfOnlyURL, false, hfMirrorBySetting, "downloads.model.hf_only_mirror_active_hint"}, {hfOnlyMir, true, hfMirrorBySetting, "downloads.model.hf_only_mirror_active_hint"}, {hasMirrorURL, false, hfMirrorBySetting, "downloads.model.hf_mirror_active_ms_hint"}, {hasMirMir, true, hfMirrorBySetting, "downloads.model.hf_mirror_active_ms_hint"}, {genHF, false, hfMirrorBySetting, "downloads.model.hf_mirror_active_hint"}, {genHFMir, true, hfMirrorBySetting, "downloads.model.hf_mirror_active_hint"}, {hfOnlyURL, true, hfMirrorByEnv, "downloads.model.hf_only_mirror_env_hint"}, {hasMirrorURL, false, hfMirrorByEnv, "downloads.model.hf_mirror_env_ms_hint"}, {genHF, true, hfMirrorByEnv, "downloads.model.hf_mirror_env_hint"}, {hfOnlyURL, true, hfMirrorOff, "downloads.model.hf_only_proxy_hint.configured"}, {hfOnlyURL, false, hfMirrorOff, "downloads.model.hf_only_proxy_hint.unconfigured"}, {hasMirrorURL, false, hfMirrorOff, "downloads.model.hf_mirror_hint"}, {genHFMir, true, hfMirrorOff, "downloads.model.hf_proxy_hint.configured"}, {genHF, false, hfMirrorOff, "downloads.model.hf_proxy_hint.unconfigured"}} {
				t2Assert(t, modelDownloadSourceHint(mkTask("t", tc.u, nil), tc.proxy, tc.mode) == tr(tc.key), "hint %s", tc.key)
			}
			t2Assert(t, modelDownloadSourceHint(mkTask("ms", "https://modelscope.cn/models/o/r/blob/master/d.gguf", nil), false, hfMirrorBySetting) == "" && modelDownloadSourceHint(mkTask("chk", genHF, &core.ApiError{Code: "cli_error", Details: map[string]any{"failure_cause": "checksum_mismatch"}}), false, hfMirrorBySetting) == "", "empty hints")

			checkRender := func(name string, cfg core.SettingsResponse, draw func(*viewState), want, unwant []string) {
				s := readyState("models")
				s.settings = cfg
				tt := renderThemed(func() { draw(s) }, 760, 420)
				settleFrames(tt)
				joined := strings.Join(tt.Texts(), "\n")
				for _, k := range want {
					t2Assert(t, strings.Contains(joined, tr(k)), "%s missing %s", name, k)
				}
				for _, k := range unwant {
					t2Assert(t, !strings.Contains(joined, tr(k)), "%s unexpected %s", name, k)
				}
			}
			for _, tc := range []struct {
				name, u      string
				cfg          core.SettingsResponse
				err          *core.ApiError
				want, unwant []string
			}{{"setting_cause", hfOnlyURL, hfCfg(true, "http://127.0.0.1:7890", ""), connErr("cli_error"), []string{"downloads.failure_stage.download_open", "downloads.error.connection_error_direct", "downloads.model.hf_only_mirror_active_hint"}, []string{"err.connection_error", "downloads.model.hf_only_proxy_hint.configured"}}, {"setting_code", hasMirrorURL, hfCfg(true, "http://127.0.0.1:7890", ""), &core.ApiError{Code: "connection_error", Details: map[string]any{"failure_stage": "download_open"}}, []string{"downloads.failure_stage.download_open", "downloads.error.connection_error_direct", "downloads.model.hf_mirror_active_ms_hint"}, []string{"err.connection_error", "downloads.model.hf_mirror_hint"}}, {"setting_lim", hfOnlyURL, hfCfg(true, "http://127.0.0.1:7890", ""), &core.ApiError{Code: "cli_blocked", Limitations: []string{"connection_error"}, Details: map[string]any{"failure_stage": "download_open"}}, []string{"downloads.error.connection_error_direct", "downloads.model.hf_only_mirror_active_hint"}, []string{"err.connection_error"}}, {"env_active", hfOnlyURL, hfCfg(false, "http://127.0.0.1:7890", "https://mirror.corp.example/hf"), connErr("cli_error"), []string{"downloads.failure_stage.download_open", "downloads.error.connection_error_direct", "downloads.model.hf_only_mirror_env_hint"}, []string{"err.connection_error", "downloads.model.hf_only_mirror_active_hint"}}, {"mirror_off", hfOnlyURL, defCfg, connErr("cli_error"), []string{"err.connection_error", "downloads.model.hf_only_proxy_hint.unconfigured"}, []string{"downloads.error.connection_error_direct"}}} {
				checkRender(tc.name, tc.cfg, func(s *viewState) { s.downloadTaskCard(mkTask("c-"+tc.name, tc.u, tc.err)) }, tc.want, tc.unwant)
			}
			node, dirKeys, proxyKeys := core.NodeSnapshot{Record: core.NodeRecord{NodeID: "node-remote-1", DisplayName: "Remote GPU"}, Online: true}, []string{"downloads.error.connection_error_direct", "downloads.model.hf_only_remote_mirror_hint"}, []string{"err.connection_error", "downloads.model.hf_only_remote_hint"}
			for _, tc := range []struct {
				name, u      string
				cfg          core.SettingsResponse
				err          *core.ApiError
				expectDirect bool
			}{{"mir_on", hfOnlyMir, hfCfg(true, "", ""), connErr("model_download_failed"), true}, {"canon_on", hfOnlyURL, hfCfg(true, "", ""), &core.ApiError{Code: "connection_error"}, true}, {"lim_on", hfOnlyURL, hfCfg(true, "", ""), &core.ApiError{Code: "cli_blocked", Limitations: []string{"connection_error"}, Details: map[string]any{"failure_cause": "connection_error"}}, true}, {"canon_off", hfOnlyURL, defCfg, connErr("model_download_failed"), false}, {"env_off", hfOnlyURL, hfCfg(false, "", "https://hf-mirror.com"), connErr("model_download_failed"), false}, {"mir_off", hfOnlyMir, defCfg, connErr("model_download_failed"), false}} {
				checkRender(tc.name, tc.cfg, func(s *viewState) {
					s.renderRemoteDownloadRow(node, core.RemoteDownloadTask{TaskID: "rm-" + tc.name, Kind: "model", Title: "HF Only", Source: core.DownloadSourceHuggingFace, SourceURL: tc.u, State: "failed", Error: tc.err})
				}, pick(tc.expectDirect, dirKeys, proxyKeys), pick(tc.expectDirect, proxyKeys, dirKeys))
			}
		})
	}
}

func TestInstalledModelCardsRouteBHeadless(t *testing.T) {
	eng := core.EngineAsset{Name: "llama.cpp · b12973", Family: "llama-cpp", Backend: "metal", Version: "b12973", Path: "/engines/llama"}
	mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Version: "0.32.2", Path: "/opt/mlx-lm", InstallMode: "managed_venv", Managed: true}
	mkModel := func(name string) core.ModelAsset {
		return core.ModelAsset{Name: name, Format: "gguf", Path: "/models/" + name, Available: true, SizeBytes: ptr(int64(2 << 30))}
	}
	newInstalled := func(engines []core.EngineAsset, models []core.ModelAsset) *viewState {
		s := newLOCA24TestState("models", engines, models, testAppleSiliconSnapshot)
		s.modelsTab = modelsTabInstalled
		return s
	}
	cardHeight := func(t *testing.T, s *viewState, title string) float32 {
		t.Helper()
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()
		info := requireRole(t, tt, ui.RoleGroup, title)
		t2Assert(t, info.Bounds.H > 0, "card %q has no rendered height: %+v", title, info.Bounds)
		return info.Bounds.H
	}

	t.Run("flat_tiling_without_pagination", func(t *testing.T) {
		var ms []core.ModelAsset
		for i := 0; i < 8; i++ {
			ms = append(ms, mkModel(fmt.Sprintf("Tile-%d-Q4_K_M.gguf", i)))
		}
		s := newInstalled([]core.EngineAsset{eng}, ms)
		tt := renderThemed(s.view, 1280, 3000)
		defer tt.Close()
		for _, m := range ms {
			requireTexts(t, tt, m.Name)
			requireRole(t, tt, ui.RoleGroup, m.Name)
		}
	})

	t.Run("unavailable_folded_then_search_flattens", func(t *testing.T) {
		avail := mkModel("Qwen3-8B-Q4_K_M.gguf")
		aux := core.ModelAsset{Name: "Qwen3-8B-MTP-BF16.gguf", Format: "gguf", Path: "/models/Qwen3-8B-MTP-BF16.gguf", Available: false, Reason: "auxiliary_gguf_not_standalone", SizeBytes: ptr(int64(1 << 30))}
		s := newInstalled([]core.EngineAsset{eng}, []core.ModelAsset{avail, aux})
		tt := renderThemed(s.view, 1280, 2200)
		defer tt.Close()
		foldLbl, reasonLbl := trf("models.installed.fold.unavailable", "count", 1), tr("device.label.auxiliary_gguf_not_standalone")
		requireTexts(t, tt, avail.Name, foldLbl)
		requireNoTexts(t, tt, aux.Name)
		overlayClickSettle(t, tt, foldLbl)
		requireTexts(t, tt, aux.Name, reasonLbl)
		availCard := requireRole(t, tt, ui.RoleGroup, avail.Name)
		auxCard := requireRole(t, tt, ui.RoleGroup, aux.Name)
		if dx := availCard.Bounds.X - auxCard.Bounds.X; dx < -1 || dx > 1 {
			t.Fatalf("unfolded unavailable card must align horizontally with main grid: mainX=%.1f foldX=%.1f", availCard.Bounds.X, auxCard.Bounds.X)
		}
		replaceTextBoxInput(t, tt, tr("models.search.installed_placeholder"), "mtp", false)
		requireTexts(t, tt, aux.Name, reasonLbl)
		requireNoTexts(t, tt, avail.Name, foldLbl)
	})

	t.Run("failed_card_footer_actions_and_dismiss", func(t *testing.T) {
		m := mkModel("Mlx-Fail-4B-Q4_K_M.gguf")
		s := newInstalled([]core.EngineAsset{eng, mlxEng}, []core.ModelAsset{m})
		apiErr := &core.ApiError{Code: "mlx_vlm_required", Message: "mlx-vlm components missing"}
		s.standalone.lastErrors = map[string]*core.ApiError{m.Name: apiErr}
		s.standalone.lastErrorTargets = map[string]standaloneRepairTarget{m.Name: {nodeID: core.LocalNodeID, model: m.Name, engine: mlxEng.Name}}
		tt := renderThemed(s.view, 1280, 1400)
		defer tt.Close()
		sum := apiErrorSummary(apiErr)
		t2Assert(t, sum != "", "expected non-empty error summary")
		requireTexts(t, tt, sum)
		requireRole(t, tt, ui.RoleButton, tr("models.engine.action.repair_mlx")+" · "+mlxEng.Name)
		requireRole(t, tt, ui.RoleButton, tr("common.retry")+" · "+m.Name)
		requireRole(t, tt, ui.RoleButton, tr("common.more")+" · "+m.Name)
		if _, ok := tt.AccessNamed(tr("models.action.benchmark_with_model") + " · " + m.Name); ok {
			t.Fatalf("failed card must hide benchmark utility icon")
		}
		chosen, _ := s.cardEngine(m, s.modelEngineChoices(m, s.modelEngineInventory(s.activeRegistry().Engines)))
		overlayClickSettle(t, tt, tr("models.serve.action.dismiss_error")+" · "+m.Name)
		t2Assert(t, s.standalone.lastErrors[m.Name] == nil, "dismiss must clear last error")
		requireNoTexts(t, tt, sum)
		requireTexts(t, tt, modelEngineLabel(chosen))

		// Generic (non-MLX-repair) failure shows labeled Retry CTA and dismiss without benchmark icon.
		sGen := newInstalled([]core.EngineAsset{eng}, []core.ModelAsset{m})
		sGen.standalone.lastErrors = map[string]*core.ApiError{m.Name: {Code: "custom_failure", Message: "out of unified memory"}}
		ttGen := renderThemed(sGen.view, 1280, 1400)
		defer ttGen.Close()
		requireRole(t, ttGen, ui.RoleButton, tr("common.retry")+" · "+m.Name)
		requireRole(t, ttGen, ui.RoleButton, tr("models.serve.action.dismiss_error")+" · "+m.Name)
		if _, ok := ttGen.AccessNamed(tr("models.action.benchmark_with_model") + " · " + m.Name); ok {
			t.Fatalf("generic failed card must hide benchmark utility icon")
		}
	})

	t.Run("equal_card_heights_across_states", func(t *testing.T) {
		normal, failed := mkModel("Normal-4B-Q4_K_M.gguf"), mkModel("Failed-4B-Q4_K_M.gguf")
		unavail := core.ModelAsset{Name: "Aux-Weight.gguf", Format: "gguf", Path: "/models/Aux-Weight.gguf", Available: false, Reason: "auxiliary_gguf_not_standalone", SizeBytes: ptr(int64(1 << 30))}
		hNormal := cardHeight(t, newInstalled([]core.EngineAsset{eng}, []core.ModelAsset{normal}), normal.Name)
		sFailed := newInstalled([]core.EngineAsset{eng}, []core.ModelAsset{failed})
		sFailed.standalone.lastErrors = map[string]*core.ApiError{failed.Name: {Code: "custom_failure", Message: "mixed precision boot failed"}}
		hFailed := cardHeight(t, sFailed, failed.Name)
		hUnavail := cardHeight(t, newInstalled([]core.EngineAsset{eng}, []core.ModelAsset{unavail}), unavail.Name)
		abs := func(v float32) float32 {
			return pick(v < 0, -v, v)
		}
		t2Assert(t, abs(hNormal-hFailed) <= 1 && abs(hNormal-hUnavail) <= 1, "card heights must match within 1px: normal=%.1f failed=%.1f unavailable=%.1f", hNormal, hFailed, hUnavail)
	})

	t.Run("catalog_and_recommended_unified_cards_and_flat_scroll", func(t *testing.T) {
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
		abs := func(v float32) float32 { return pick(v < 0, -v, v) }
		mkVar := func(id, quant string, bytes int64, fit inferyard.ModelCatalogFit, ev *inferyard.ModelCatalogEvidence, mirror string) inferyard.ModelCatalogVariant {
			return inferyard.ModelCatalogVariant{
				ID: id, Engine: "llama-cpp", Format: "gguf", Quantization: quant,
				URL: "https://huggingface.co/example/" + id + "/resolve/main/" + id + ".gguf", MirrorURL: mirror,
				DownloadBytes: bytes, Fit: fit, Evidence: ev,
			}
		}
		mkFam := func(id, title, tier, summary string, v inferyard.ModelCatalogVariant) inferyard.ModelCatalogFamily {
			v.CurationTier = tier
			return inferyard.ModelCatalogFamily{
				ID: id, Title: title, Publisher: "DemoOrg", Params: "7B", Architecture: "Qwen3",
				CurationTier: tier, Summary: catalog.LocalizedText{En: summary, ZhHans: summary},
				BestVariant: v, Variants: []inferyard.ModelCatalogVariant{v},
			}
		}
		fitMem := inferyard.ModelCatalogFit{Level: "optimal", Backend: "metal", MemUsedBytes: 5 << 30, MemCapBytes: 12 << 30, MemRatio: 0.42}
		fitNoMem := inferyard.ModelCatalogFit{Level: "fits", Backend: "metal"}
		evScoreSpeed := &inferyard.ModelCatalogEvidence{ReasoningMode: "on", Engine: "llama-cpp", Passed: ptr(112), Total: ptr(120), SpeedTPS: ptr(48.5)}
		evScoreOnly := &inferyard.ModelCatalogEvidence{ReasoningMode: "on", Engine: "llama-cpp", Passed: ptr(96), Total: ptr(120)}
		fams := []inferyard.ModelCatalogFamily{
			mkFam("fam-scored-speed", "Scored-Speed-7B", "verified", "Hidden summary alpha for hover tooltip only", mkVar("v-ss", "Q4_K_M", 4<<30, fitMem, evScoreSpeed, "https://modelscope.cn/models/example/v-ss/resolve/master/v-ss.gguf")),
			mkFam("fam-scored-only", "Scored-Only-7B", "verified", "Hidden summary beta for hover tooltip only", mkVar("v-so", "Q4_K_M", 4<<30, fitMem, evScoreOnly, "")),
			mkFam("fam-unmeasured", "Unmeasured-7B", "verified", "Hidden summary gamma for hover tooltip only", mkVar("v-un", "Q8_0", 6<<30, fitNoMem, nil, "https://modelscope.cn/models/example/v-un/resolve/master/v-un.gguf")),
			mkFam("fam-pending", "Pending-L1-7B", "pending", "Hidden summary delta for hover tooltip only", mkVar("v-pe", "Q4_K_M", 4<<30, fitMem, nil, "")),
		}
		for i := 0; i < 10; i++ {
			id := fmt.Sprintf("fam-extra-%d", i)
			fams = append(fams, mkFam(id, fmt.Sprintf("Extra-Tile-%d", i), "verified", "Extra summary", mkVar("v-"+id, "Q4_K_M", 4<<30, fitMem, evScoreSpeed, "https://modelscope.cn/models/example/"+id+"/resolve/master/"+id+".gguf")))
		}
		installedDemo := mkModel("v-ss.gguf")
		installedDemo.SourceURL = fams[0].BestVariant.URL
		s := newInstalled([]core.EngineAsset{eng}, []core.ModelAsset{installedDemo})
		s.ensureDownloadsUI().modelSource = core.DownloadSourceModelScope
		snap := inferyard.ModelCatalogSnapshot{
			Families: fams,
			Spotlight: catalog.Spotlight{
				Primary: &inferyard.ModelCatalogSpotlightPick{FamilyID: fams[0].ID, Role: "primary"},
			},
		}
		s.ensureModelCatalogUI().snapshots["local"] = snap
		s.ensureModelCatalogUI().snapshotHashes["local"] = ""

		// Capture installed CTA height on Installed tab first for visual parity check.
		ttInst := renderThemed(s.view, 1280, 1400)
		instStartBtn := requireRole(t, ttInst, ui.RoleButton, tr("common.start")+" · "+installedDemo.Name)
		ttInst.Close()

		// 1. Downloadable tab tiles all 10 families without pagination, hides inline summary body, and keeps equal card & CTA heights.
		s.markModelsTabManual(modelsTabDownloadable)
		tt := renderThemed(s.view, 1280, 3600)
		defer tt.Close()
		var heights []float32
		for _, fam := range fams {
			aria := trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants))
			card := requireRole(t, tt, ui.RoleGroup, aria)
			t2Assert(t, card.Bounds.H > 0, "downloadable card %q missing height", fam.Title)
			heights = append(heights, card.Bounds.H)
		}
		for i := 1; i < len(heights); i++ {
			t2Assert(t, abs(heights[i]-heights[0]) <= 1, "downloadable card heights must match within 1px: card[0]=%.1f card[%d]=%.1f", heights[0], i, heights[i])
		}
		requireNoTexts(t, tt, "Hidden summary alpha for hover tooltip only", "Hidden summary beta for hover tooltip only")
		catStartBtn := requireRole(t, tt, ui.RoleButton, tr("common.start")+" · "+fams[0].Title)
		catDlBtn := requireRole(t, tt, ui.RoleButton, trf("downloads.model_drawer.download_this_label", "id", fams[1].BestVariant.ID))
		t2Assert(t, abs(catStartBtn.Bounds.H-instStartBtn.Bounds.H) <= 1 && abs(catDlBtn.Bounds.H-instStartBtn.Bounds.H) <= 1, "catalog CTA heights must match installed CTA: inst=%.1f catStart=%.1f catDownload=%.1f", instStartBtn.Bounds.H, catStartBtn.Bounds.H, catDlBtn.Bounds.H)

		// 2. Recommended tab "more" section tiles all remaining verified families (>6, past old 2/3-col page sizes) without pagination and keeps equal card heights.
		s.markModelsTabManual(modelsTabRecommended)
		live := s.launchableSpotlight(snap)
		used := map[string]bool{}
		if live.Spotlight.Primary != nil {
			used[live.Spotlight.Primary.FamilyID] = true
		}
		for _, sp := range live.Spotlight.SidePicks {
			used[sp.FamilyID] = true
		}
		var moreFams []inferyard.ModelCatalogFamily
		for _, fam := range live.Families {
			if !used[fam.ID] && fam.BestVariant.Fit.Level != "incompatible" && fam.CurationTier == "verified" {
				moreFams = append(moreFams, fam)
			}
		}
		t2Assert(t, len(moreFams) >= 7, "expected >=7 recommended more families tiled without pagination, got %d", len(moreFams))
		ttRec := renderThemed(s.view, 1280, 4800)
		defer ttRec.Close()
		var recHeights []float32
		for _, fam := range moreFams {
			card := requireRole(t, ttRec, ui.RoleGroup, trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants)))
			t2Assert(t, card.Bounds.H > 0, "recommended more card %q missing height", fam.Title)
			recHeights = append(recHeights, card.Bounds.H)
		}
		for i := 1; i < len(recHeights); i++ {
			t2Assert(t, abs(recHeights[i]-recHeights[0]) <= 1, "recommended more card heights must match within 1px: card[0]=%.1f card[%d]=%.1f", recHeights[0], i, recHeights[i])
		}
	})
}
