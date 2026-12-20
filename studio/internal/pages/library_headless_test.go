package pages

import (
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

	"inferyard/internal/engines"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const testAppleSiliconSnapshot = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4 Pro","logical_cpus":14,"memory_total_bytes":51539607552,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M4 Pro","memory_total_bytes":51539607552}]}}}`

func waitRecordedCall(t *testing.T, mu *sync.Mutex, calls *[][]string, pred func([]string) bool, desc string) []string {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, c := range *calls {
			if pred(c) {
				out := slices.Clone(c)
				mu.Unlock()
				return out
			}
		}
		mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	t.Fatalf("timed out waiting for %s; calls=%v", desc, *calls)
	return nil
}

func newLibraryDownloadService(t *testing.T) (*core.Service, string, *sync.Mutex, *[][]string) {
	t.Helper()
	dir := t.TempDir()
	modelsDir, enginesDir := filepath.Join(dir, "models"), filepath.Join(dir, "engines")
	for _, d := range []string{modelsDir, enginesDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	settings := core.UserSettings{WorkspaceRoot: &dir}
	raw, err := json.Marshal(settings)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "settings.json"), raw)

	t.Cleanup(core.SetTestCheckEngine(func(_ context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
		return &engines.CheckExecution{
			ExitCode: 0, Status: "checked", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"definition": "local-engine-check.v2", "eligible": true, "reason": nil, "family": "polystrata",
				"declaration_sha256":  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				"verification_scope":  "installation_runtime_closure_only",
				"model_requests_sent": 0, "ready_to_run": false,
			},
		}, nil
	}))
	t.Cleanup(core.SetTestScanAssets(func(_ context.Context, _ platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return &platforms.AssetScanExecution{
			ExitCode: 0, Status: "scanned", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"definition": inferyard.AssetScanDefinition, "models": []any{}, "engines": []any{}, "model_requests_sent": 0,
			},
		}, nil
	}))
	var mu sync.Mutex
	var calls [][]string
	recordCall := func(args ...string) {
		mu.Lock()
		calls = append(calls, args)
		mu.Unlock()
	}
	t.Cleanup(core.SetTestPreparePolystrata(func(_ context.Context, opts provisioning.PolystrataPrepareOptions) (map[string]any, error) {
		rec := []string{"engine", "prepare-polystrata", "--out", opts.OutDir, "--data-dir", opts.DataDir}
		if opts.EngineOnly {
			rec = append(rec, "--engine-only")
		}
		recordCall(rec...)
		instPath := filepath.Join(opts.OutDir, "installation.json")
		writeTestFile(t, instPath, []byte(`{"schema_version":3,"definition":"local-engine-installation.v1","family":"polystrata","working_directory":"`+filepath.ToSlash(opts.OutDir)+`","data_dir":"`+filepath.ToSlash(opts.DataDir)+`"}`))
		return map[string]any{"installation_path": instPath, "engine_only": opts.EngineOnly}, nil
	}))
	t.Cleanup(core.SetTestAcquirePolystrataModel(func(_ context.Context, opts provisioning.PolystrataModelAcquireOptions) (map[string]any, error) {
		recordCall("model", "acquire-polystrata", "--installation", opts.InstallationPath, "--family", opts.Family, "--model", opts.ModelSize)
		outDir := filepath.Join(modelsDir, "polystrata-qwen38-q2-0")
		cfgPath := filepath.Join(outDir, "model.json")
		writeTestFile(t, cfgPath, []byte(`{"exe":"/bin/true","args":[]}`))
		return map[string]any{"installation_path": opts.InstallationPath, "model_config_path": cfgPath}, nil
	}))
	t.Cleanup(core.SetTestResolveModelURL(func(_ context.Context, opts provisioning.ModelResolveOptions) (provisioning.ModelResolve, error) {
		parsed, err := provisioning.ParseResolvableSource(opts.URL, opts.Kind)
		if err != nil {
			return provisioning.ModelResolve{}, err
		}
		const rev = "0123456789abcdef0123456789abcdef01234567"
		mode := "blob"
		if parsed.Kind == "directory" {
			mode = "tree"
		}
		pinnedURL := fmt.Sprintf("https://%s/%s/%s/%s", parsed.Host(), parsed.Repository, mode, rev)
		if parsed.Path != "" {
			pinnedURL += "/" + parsed.Path
		}
		filename := path.Base(parsed.Path)
		if parsed.Path == "" {
			filename = path.Base(parsed.Repository)
		}
		return provisioning.ModelResolve{
			Definition: provisioning.ModelResolveDefinition, Kind: parsed.Kind,
			Platform: parsed.Platform, Repository: parsed.Repository, Revision: rev, Path: parsed.Path,
			PinnedURL: pinnedURL, DownloadURL: pinnedURL, Filename: filename,
		}, nil
	}))
	t.Cleanup(core.SetTestAcquireModel(func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		recordCall("model", "acquire", "--source", opts.Source, "--out", opts.OutDir)
		outFile := filepath.Join(opts.OutDir, "Qwen3-0.6B-Q8_0.gguf")
		writeTestFile(t, outFile, []byte("gguf"))
		return map[string]any{
			"path": outFile, "bytes": int64(4),
			"sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		}, nil
	}))
	svc, err := core.New(t.Context(), core.Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })
	return svc, dir, &mu, &calls
}

func TestLibraryHeadlessExtraRootsIneligibleEngineAndUpdates(t *testing.T) {
	dir := t.TempDir()
	primaryRoot := filepath.Join(dir, "models")
	extraRoot := filepath.Join(dir, "extra-models")
	addedRoot := filepath.Join(dir, "second-models")
	for _, d := range []string{primaryRoot, extraRoot, addedRoot} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	svc, _ := newTestService(t, core.UserSettings{
		WorkspaceRoot:    &dir,
		ExtraModelsRoots: []string{extraRoot},
	})

	const llamaName, brokenName = "llama.cpp · llama-server", "vLLM · local"
	s := readyState("models")
	s.ctx, s.service = t.Context(), svc
	s.settings = svc.Settings()
	s.registry = core.Registry{
		ModelRoots: []string{primaryRoot, extraRoot},
		Models: []core.ModelAsset{{
			Name: "DeepSeek-R1-Distill-32B-Q4_K_M.gguf", Format: "gguf", Available: false,
			SizeBytes: ptr(int64(19 << 30)), Path: filepath.Join(extraRoot, "DeepSeek-R1-Distill-32B-Q4_K_M.gguf"),
		}},
		Engines: []core.EngineAsset{
			{Name: llamaName, Family: "llama-cpp", Path: "/engines/llama-server", Version: "b10000"},
			{Name: brokenName, Family: "vllm", Kind: "local_installation", Path: "/engines/vllm.json"},
		},
	}
	s.checks = core.EngineCheckOverview{
		Supported: true,
		Engines: map[string]core.EngineEligibility{
			llamaName:  {State: core.EngineCheckEligible, Family: "llama-cpp", Version: "b10000"},
			brokenName: {State: core.EngineCheckIneligible, Family: "vllm", VerificationScope: "installation", Reason: "local_engine_python_venv_required"},
		},
	}

	s.modelsTab = modelsTabInstalled
	tt := renderThemed(s.view, 1280, 2200)
	requireTexts(t, tt, "DeepSeek-R1-Distill-32B-Q4_K_M.gguf", extraRoot)

	// Add an extra root via real core.Service and verify persistence.
	s.addExtraModelsRoot(addedRoot)
	tt.Frame()
	if !slices.Contains(s.registry.ModelRoots, addedRoot) || !slices.Contains(svc.Settings().Effective.ExtraModelsRoots, addedRoot) {
		t.Fatalf("expected %q persisted in extra roots: reg=%v settings=%v", addedRoot, s.registry.ModelRoots, svc.Settings().Effective.ExtraModelsRoots)
	}

	// Remove the seeded extra root via UI button.
	click(t, tt, l10n.TRf("models.roots.remove_label", "dir", extraRoot))
	tt.Frame()
	if slices.Contains(s.registry.ModelRoots, extraRoot) || slices.Contains(svc.Settings().Effective.ExtraModelsRoots, extraRoot) {
		t.Fatalf("expected %q removed from extra roots: reg=%v settings=%v", extraRoot, s.registry.ModelRoots, svc.Settings().Effective.ExtraModelsRoots)
	}

	// Switch to Engines page: verify ineligible badge/reason, check updates, and trigger update CTA.
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }
	drainUntil := func(desc string, pred func() bool) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for !pred() {
			select {
			case upd := <-updates:
				upd()
			case <-deadline:
				t.Fatalf("timed out waiting for %s", desc)
			}
		}
	}
	var updatedName string
	s.engineUpdateCheckFn = func(context.Context) (core.EngineUpdatesStatus, *core.ApiError) {
		return core.EngineUpdatesStatus{
			State: core.EngineUpdateCheckReady, UpdatableCount: 1,
			Updates: map[string]core.EngineUpdateInfo{
				llamaName: {
					Engine: llamaName, Family: "llama-cpp", InstalledVersion: "b10000", LatestVersion: "b11146",
					DownloadURL: "https://github.com/ggml-org/llama.cpp/releases/download/b11146/llama-b11146-bin-macos-arm64.tar.gz",
					Action:      core.EngineUpdateActionDownload, HasUpdate: true,
				},
			},
		}, nil
	}
	s.engineUpdateRunFn = func(name string) (core.DownloadTask, *core.ApiError) {
		updatedName = name
		return core.DownloadTask{TaskId: "upd-1", Kind: "engine_update", OutName: name, State: "done"}, nil
	}
	click(t, tt, l10n.TR("nav.engines"))
	tt.Frame()
	requireTexts(t, tt, l10n.TR("common.unavailable"), human("local_engine_python_venv_required"))

	click(t, tt, l10n.TR("models.engine.action.check_updates"))
	drainUntil("engine updates ready", func() bool { return !s.busy && s.engineUpdates[llamaName].HasUpdate })
	tt.Frame()
	click(t, tt, l10n.TRf("models.engine.action.update_label", "name", llamaName))
	drainUntil("engine update run", func() bool { return !s.busy && updatedName == llamaName })
}

func waitCoreDownloadDone(t *testing.T, svc *core.Service, kind string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		matched := false
		pending := false
		for _, d := range svc.Downloads() {
			if d.Kind != kind {
				continue
			}
			matched = true
			if d.State == "downloading" || d.State == "queued" {
				pending = true
				continue
			}
			if d.State != "done" {
				t.Fatalf("download kind=%q ended in state=%q err=%+v", kind, d.State, d.Error)
			}
		}
		if matched && !pending {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for download kind=%q done; downloads=%+v", kind, svc.Downloads())
}

func TestLibraryHeadlessPolystrataAndVariantDrawers(t *testing.T) {
	svc, _, mu, calls := newLibraryDownloadService(t)
	s := readyState("engines")
	s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }
	drainBusy := func() {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for s.busy {
			select {
			case upd := <-updates:
				upd()
			case <-deadline:
				t.Fatal("timed out waiting for busy action to finish")
			}
		}
	}

	tt := renderThemed(s.view, 1280, 2200)
	// Open PolyStrata engine drawer and install pure engine (--engine-only).
	click(t, tt, l10n.TRf("downloads.engines.versions_urls_label", "id", "polystrata"))
	tt.Frame()
	settleMotion(tt)
	if !s.ensureDownloadsUI().engineDrawerOpen || !tt.HasText(l10n.TR("downloads.engine_drawer.install_version")) {
		t.Fatalf("expected PolyStrata engine drawer with install CTA: %v", tt.Texts())
	}
	click(t, tt, l10n.TRf("downloads.engine_drawer.install_version_label", "id", "polystrata"))
	drainBusy()
	engArgs := waitRecordedCall(t, mu, calls, func(a []string) bool {
		return len(a) >= 2 && a[0] == "engine" && a[1] == "prepare-polystrata"
	}, "prepare-polystrata")
	if !slices.Contains(engArgs, "--engine-only") {
		t.Fatalf("expected --engine-only pure engine install, got %v", engArgs)
	}
	waitCoreDownloadDone(t, svc, "polystrata")

	// Strata Pack variant drawer (Q2_0 strata) triggers model acquire-polystrata.
	s.selected, s.modelsTab, s.modelLibrary.catalogQuery = "models", modelsTabDownloadable, "Qwen3.8-Flash-Next"
	s.notify()
	tt.Frame()
	strataEntry, ok := core.CatalogEntryByID("polystrata-qwen38-q2-0")
	if !ok {
		t.Fatal("missing catalog entry polystrata-qwen38-q2-0")
	}
	click(t, tt, l10n.TRf("models.catalog.variants_aria", "model", "Qwen3.8-Flash-Next", "count", 3))
	tt.Frame()
	settleMotion(tt)
	click(t, tt, "Q2_0 strata")
	tt.Frame()
	click(t, tt, l10n.TRf("downloads.model_drawer.download_this_label", "id", strataEntry.ID))
	drainBusy()
	waitRecordedCall(t, mu, calls, func(a []string) bool {
		return len(a) >= 2 && a[0] == "model" && a[1] == "acquire-polystrata"
	}, "acquire-polystrata")
	waitCoreDownloadDone(t, svc, "polystrata_model")

	// GGUF variant drawer (Q8_0 llama-cpp) triggers model acquire.
	s.modelLibrary.catalogQuery = "Qwen3-0.6B"
	s.ensureDownloadsUI().modelSource = core.DownloadSourceHuggingFace
	s.notify()
	tt.Frame()
	qwen06, ok := core.CatalogEntryByID("model-qwen3-0.6b-q8")
	if !ok {
		t.Fatal("missing catalog entry model-qwen3-0.6b-q8")
	}
	click(t, tt, l10n.TRf("models.catalog.variants_aria", "model", "Qwen3-0.6B", "count", 2))
	tt.Frame()
	settleMotion(tt)
	click(t, tt, "Q8_0 llama-cpp")
	tt.Frame()
	click(t, tt, l10n.TRf("downloads.model_drawer.download_this_label", "id", qwen06.ID))
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("downloads.confirm.title.install_engine"))
	click(t, tt, l10n.TR("downloads.confirm.action.model_only"))
	drainBusy()
	ggufArgs := waitRecordedCall(t, mu, calls, func(a []string) bool {
		return len(a) >= 2 && a[0] == "model" && a[1] == "acquire"
	}, "model acquire")
	if !strings.Contains(strings.Join(ggufArgs, " "), "Qwen3-0.6B") {
		t.Fatalf("expected Qwen3-0.6B source in acquire args, got %v", ggufArgs)
	}
	waitCoreDownloadDone(t, svc, "model")

	// Direct PolyStrata install CTA from Engines page does not open drawer and queues pure-engine setup.
	mu.Lock()
	*calls = nil
	mu.Unlock()
	s.downloads, s.registry.Engines, s.registry.Models, s.selected = nil, nil, nil, "engines"
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TRf("downloads.engines.install_label", "id", "polystrata"))
	drainBusy()
	if s.ensureDownloadsUI().engineDrawerOpen {
		t.Fatal("direct PolyStrata install CTA must not open engine drawer")
	}
	directArgs := waitRecordedCall(t, mu, calls, func(a []string) bool {
		return len(a) >= 2 && a[0] == "engine" && a[1] == "prepare-polystrata"
	}, "direct prepare-polystrata")
	if !slices.Contains(directArgs, "--engine-only") {
		t.Fatalf("direct PolyStrata CTA must request --engine-only, got %v", directArgs)
	}
	waitCoreDownloadDone(t, svc, "polystrata")
}

func TestLibraryHeadlessPolystrataRetry(t *testing.T) {
	svc, _, _, _ := newLibraryDownloadService(t)
	release := make(chan struct{}, 1)
	t.Cleanup(core.SetTestPreparePolystrata(func(ctx context.Context, _ provisioning.PolystrataPrepareOptions) (map[string]any, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return nil, provisioning.NewPrepError("polystrata_setup_failed", 2, provisioning.FailureDetails("setup_engine", "network_timeout"))
	}))
	s := readyState("engines")
	s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }
	task, err := svc.CreatePolystrataSetup(core.PolystrataSetupRequest{EngineOnly: true, PrebuiltSource: "https://example.org/runtime.zip", PrebuiltSHA256: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	s.downloads = svc.Downloads()
	tt := renderThemed(func() { s.renderActiveDownloadsCard(downloadsScopeAll) }, 1100, 700)
	check := func() {
		t.Helper()
		s.syncPostEventCaches(false, true, false, false, "")
		bumpTestTester(tt)
		tt.Frame()
		texts := tt.Texts()
		i := slices.Index(texts, l10n.TR("downloads.section.tasks"))
		if i < 0 || i+1 >= len(texts) || texts[i+1] != "1" || !slices.Contains(texts, task.DisplayName) || strings.Count(strings.Join(texts, "\n"), polystrataTaskKindLabel(task.Kind)) != 1 {
			t.Fatalf("expected one task badge and one PolyStrata row: %q", texts)
		}
	}
	for attempt := 0; attempt <= 2; attempt++ {
		check()
		release <- struct{}{}
		deadline := time.Now().Add(4 * time.Second)
		for svc.Downloads()[0].State != "failed" {
			if time.Now().After(deadline) {
				t.Fatalf("expected failure: %+v", svc.Downloads())
			}
			time.Sleep(10 * time.Millisecond)
		}
		check()
		if attempt == 2 {
			break
		}
		prev := svc.Downloads()[0].TaskId
		click(t, tt, l10n.TR("downloads.polystrata.retry_install"))
		timeout := time.After(4 * time.Second)
		for s.busy {
			select {
			case update := <-updates:
				update()
			case <-timeout:
				t.Fatal("retry did not finish")
			}
		}
		if svc.Downloads()[0].TaskId == prev {
			t.Fatal("retry did not start a new task")
		}
	}
}
