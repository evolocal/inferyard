package pages

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/engines"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func setTestExternalAssetsHooks(
	t *testing.T,
	sugFn func(context.Context, []string) []core.SuggestedModelDir,
	appsFn func(context.Context, []string, *inferyard.ServiceDiscovery) []core.ExternalAppStatus,
) {
	t.Helper()
	prevSug, prevApps, prevStub := suggestModelDirsWithCountsFn, detectExternalAppsFn, externalAssetsStubbed
	if sugFn != nil {
		suggestModelDirsWithCountsFn = sugFn
	}
	if appsFn != nil {
		detectExternalAppsFn = appsFn
	}
	externalAssetsStubbed = true
	t.Cleanup(func() {
		suggestModelDirsWithCountsFn, detectExternalAppsFn, externalAssetsStubbed = prevSug, prevApps, prevStub
	})
}

func TestModelsInstalledExternalSourcesFilterAndServiceBarHeadless(t *testing.T) {
	dir := t.TempDir()
	ollamaDir := filepath.Join(dir, "ollama-models")
	svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir})
	setTestExternalAssetsHooks(t,
		func(context.Context, []string) []core.SuggestedModelDir {
			return []core.SuggestedModelDir{
				{Label: "Ollama", Path: ollamaDir, Kind: core.ModelSourceOllama, ModelCount: 2, CountKnown: true},
			}
		},
		func(context.Context, []string, *inferyard.ServiceDiscovery) []core.ExternalAppStatus { return nil },
	)

	s := readyState("models")
	s.ctx, s.service, s.settings, s.modelsTab = t.Context(), svc, svc.Settings(), modelsTabInstalled
	s.registry = core.Registry{
		Models: []core.ModelAsset{
			{Name: "managed-qwen.gguf", Format: "gguf", Path: filepath.Join(dir, "models", "managed-qwen.gguf"), SourceKind: core.ModelSourceManaged, SourceLabel: "InferYard", Available: true, Deletable: true},
			{Name: "qwen3:8b", Format: "gguf", Path: filepath.Join(ollamaDir, "blobs", "sha256-aaa"), SourceKind: core.ModelSourceOllama, SourceLabel: "Ollama", Available: true, Deletable: false},
			{Name: "Qwen/Qwen3-4B", Format: "directory", Path: filepath.Join(dir, "hf", "models--Qwen--Qwen3-4B", "snapshots", "abc"), SourceKind: core.ModelSourceHuggingFace, SourceLabel: "Hugging Face", Available: true, Deletable: false},
		},
	}
	s.discoveryLoaded = true
	s.discovery = inferyard.ServiceDiscovery{
		Status: "complete",
		Services: []inferyard.DiscoveredService{
			{
				PID:         9100,
				ProcessName: "ollama",
				Endpoints:   []inferyard.DiscoveredEndpoint{{URL: "http://127.0.0.1:11434", Models: []string{"qwen3:8b", "llama3:8b"}}},
			},
		},
	}

	tt := renderThemed(s.view, 1280, 1600)
	defer tt.Close()

	// 1. Suggested directory button shows count preview "+ Ollama (2)".
	requireTexts(t, tt, "+ Ollama (2)")
	// 2. Model cards show external source names and read-only badge.
	requireTexts(t, tt, "qwen3:8b", "Qwen/Qwen3-4B", "Ollama", "Hugging Face", tr("models.source.readonly_badge"))
	// 3. Running external service bar is visible and navigates to Services.
	requireTexts(t, tt, tr("models.external_services.view"))

	// 4. Filter by Ollama source via UI select -> only Ollama model remains.
	t2PickSelect(t, tt, tr("models.source.label"), "Ollama")
	requireTexts(t, tt, "qwen3:8b")
	if tt.HasText("managed-qwen.gguf") || tt.HasText("Qwen/Qwen3-4B") {
		t.Fatalf("source filter ollama should exclude managed and huggingface models")
	}

	// Reset source filter and click "Open Services" link.
	t2PickSelect(t, tt, tr("models.source.label"), tr("models.source.all"))
	requireTexts(t, tt, "managed-qwen.gguf", "qwen3:8b", "Qwen/Qwen3-4B")
	click(t, tt, tr("models.external_services.view")+" →")
	tt.Frame()
	t2Assert(t, s.selected == "services", "expected navigation to services, got %q", s.selected)
}

func TestEnginesPageDiscoveredLocalEnginesAndExternalAppsHeadless(t *testing.T) {
	dir := t.TempDir()
	regExe := filepath.Join(dir, "llama-reg")
	newExe := filepath.Join(dir, "llama-homebrew")
	ollamaDir := filepath.Join(dir, "ollama-models")
	if err := os.MkdirAll(ollamaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, regExe, []byte("bin"))
	writeTestFile(t, newExe, []byte("bin"))

	t.Cleanup(core.SetTestDetectLocalEngines(func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
		return &engines.DetectExecution{
			ExitCode: 0, Status: "detected", Completeness: "complete",
			Result: &engines.EngineDetectResult{
				Candidates: []engines.DetectedEngine{
					{Family: "llama-cpp", Executable: regExe, WorkingDirectory: dir, Label: "registered-llama"},
					{Family: "llama-cpp", Executable: newExe, WorkingDirectory: dir, Label: "homebrew-llama"},
				},
			},
		}, nil
	}))
	initCalled := false
	t.Cleanup(core.SetTestInitEngineInstallation(func(_ context.Context, o engines.InitInstallationOptions) (*engines.InitInstallationExecution, error) {
		initCalled = o.Executable == newExe && o.Family == "llama-cpp"
		t2WriteJSON(t, o.OutPath, map[string]any{"schema_version": 3, "definition": "local-engine-installation.v1", "family": o.Family, "executable": o.Executable, "working_directory": o.WorkingDirectory, "environment": map[string]string{}})
		return &engines.InitInstallationExecution{
			ExitCode: 0, Status: "prepared", Completeness: "complete",
			Result: &engines.InitInstallationResult{Definition: "local-engine-init.v1", Out: o.OutPath, Family: o.Family, Verified: true},
		}, nil
	}))
	setTestExternalAssetsHooks(t, nil, func(_ context.Context, roots []string, _ *inferyard.ServiceDiscovery) []core.ExternalAppStatus {
		mounted := slices.ContainsFunc(roots, func(r string) bool { return sameModelRoot(r, ollamaDir) })
		return []core.ExternalAppStatus{
			{
				ID:              "ollama",
				Name:            "Ollama",
				Installed:       true,
				Running:         true,
				Endpoint:        "http://127.0.0.1:11434",
				RunningModels:   []string{"qwen3:8b", "gemma3:4b"},
				ModelDir:        ollamaDir,
				ModelDirMounted: mounted,
				ModelDirCount:   2,
			},
		}
	})

	svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir})
	s := readyState("engines")
	s.ctx, s.service, s.settings, s.ensureDownloadsUI().hostPlatform = t.Context(), svc, svc.Settings(), "darwin/arm64"
	s.registry = core.Registry{
		Engines: []core.EngineAsset{
			{Name: "llama.cpp · existing", Family: "llama-cpp", Kind: "legacy_binary", Path: regExe},
		},
	}

	updates, tt := t2BindRefresh(s, svc), renderThemed(s.view, 1280, 2000)
	defer tt.Close()

	// 1. Wait for async auto-detection of unregistered local engines and external apps.
	drainNodeUpdates(t, updates, "auto detect engines and apps", func() bool {
		tt.Frame()
		return tt.HasText(newExe) && tt.HasText(tr("engines.external_apps.heading"))
	})
	requireTexts(t, tt, tr("engines.discovered.heading"), newExe)
	if tt.HasText(regExe) {
		t.Fatalf("already-registered engine %q must not appear in detected candidates", regExe)
	}

	// 2. External apps section shows Ollama running + mount models (2) + view service.
	mountBtn := trf("engines.external_apps.mount_dir_count", "count", 2) + " · Ollama"
	viewSvcBtn := tr("engines.external_apps.view_service") + " · Ollama"
	requireTexts(t, tt, tr("engines.external_apps.heading"), "Ollama", tr("engines.external_apps.running"))

	// 3. One-click link registers the detected local engine.
	linkBtn := trf("engines.discovered.link_label", "label", engineFamilyTitle("llama-cpp", "llama-cpp")+" · "+newExe)
	click(t, tt, linkBtn)
	drainNodeUpdates(t, updates, "one-click link engine", func() bool {
		tt.Frame()
		return !s.busy && initCalled
	})

	// 4. Mount Ollama model directory from Engines page updates ExtraModelsRoots.
	click(t, tt, mountBtn)
	drainNodeUpdates(t, updates, "mount ollama dir", func() bool {
		tt.Frame()
		return !s.busy && slices.ContainsFunc(s.registry.ModelRoots, func(r string) bool { return sameModelRoot(r, ollamaDir) })
	})
	t2Assert(t, slices.ContainsFunc(svc.Settings().Effective.ExtraModelsRoots, func(r string) bool { return sameModelRoot(r, ollamaDir) }),
		"expected Ollama dir persisted in ExtraModelsRoots=%v", svc.Settings().Effective.ExtraModelsRoots)

	// 5. Mounted external app "View Models" overrides manual Recommended tab and filters to Ollama.
	viewModelsBtn := tr("engines.external_apps.view_models") + " · Ollama"
	drainNodeUpdates(t, updates, "external apps refreshed after mount", func() bool {
		tt.Frame()
		return tt.HasText(tr("engines.external_apps.view_models"))
	})
	s.markModelsTabManual(modelsTabRecommended)
	s.registry.Models = []core.ModelAsset{
		{Name: "qwen3:8b", Format: "gguf", Path: filepath.Join(ollamaDir, "blobs", "sha256-aaa"), SourceKind: core.ModelSourceOllama, SourceLabel: "Ollama", Available: true, Deletable: false},
		{Name: "managed.gguf", Format: "gguf", Path: filepath.Join(dir, "models", "managed.gguf"), SourceKind: core.ModelSourceManaged, SourceLabel: "InferYard", Available: true, Deletable: true},
	}
	click(t, tt, viewModelsBtn)
	tt.Frame()
	t2Assert(t, s.selected == "models" && s.modelsTab == modelsTabInstalled && s.modelLibrary.installedSourceFilter == "ollama",
		"expected models installed tab filtered to ollama, got page=%q tab=%d source=%q", s.selected, s.modelsTab, s.modelLibrary.installedSourceFilter)
	requireTexts(t, tt, "qwen3:8b")
	if tt.HasText("managed.gguf") {
		t.Fatalf("View Models for Ollama should filter out managed models")
	}

	// 6. Navigate back to Engines and click View Service -> Services page.
	s.navigateTo("engines", "")
	s.notify()
	tt.Frame()
	click(t, tt, viewSvcBtn)
	tt.Frame()
	t2Assert(t, s.selected == "services", "expected navigation to services, got %q", s.selected)
}
