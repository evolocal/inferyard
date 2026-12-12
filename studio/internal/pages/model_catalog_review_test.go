package pages

import (
	"context"
	"encoding/json"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"testing"
)

func TestModelCatalogEngineFilterUsesMatchedVariant(t *testing.T) {
	llamaVar := inferyard.ModelCatalogVariant{
		ID: "model-qwen36-llama", Engine: "llama-cpp", Format: "gguf", Quantization: "UD-Q4_K_M",
		Fit: inferyard.ModelCatalogFit{Level: "optimal", Backend: "cuda"},
	}
	mlxVar := inferyard.ModelCatalogVariant{
		ID: "model-qwen36-mlx", Engine: "mlx-lm", Format: "directory", Quantization: "4-bit",
		Fit: inferyard.ModelCatalogFit{Level: "incompatible", Backend: "cuda", ReasonCode: "platform_unsupported"},
	}
	fam := inferyard.ModelCatalogFamily{
		ID: "qwen3.6-35b-a3b", Title: "Qwen3.6-35B-A3B", CurationTier: "verified",
		BestVariant: llamaVar,
		Variants:    []inferyard.ModelCatalogVariant{llamaVar, mlxVar},
	}

	s := newRegistryState("models", nil, nil)
	st := &modelCatalogUIState{curationFilter: "all", intentFilter: "all", engineFilter: "mlx-lm", onlyCompatible: true}
	compat, incompat := s.filterCatalogFamilies([]inferyard.ModelCatalogFamily{fam}, st, "", "en")
	if len(compat) != 0 {
		t.Fatalf("expected incompatible mlx-lm variant excluded from compat, got %+v", compat)
	}
	if len(incompat) != 1 || incompat[0].BestVariant.ID != "model-qwen36-mlx" || incompat[0].BestVariant.Engine != "mlx-lm" {
		t.Fatalf("expected projected mlx-lm variant in incompat, got %+v", incompat)
	}
}

func TestModelCatalogRemoteEmptySnapshotDoesNotCacheLocalHost(t *testing.T) {
	s := readyState("overview")
	// Empty remote snapshot must not return synthetic or local-host recommendations.
	if got := s.modelCatalogSnapshotFor("node-win-5090", nil); len(got.Families) != 0 {
		t.Fatalf("expected empty snapshot for remote node without device JSON, got %d families", len(got.Families))
	}
	// Once real remote hardware snapshot arrives, evaluation runs for that hardware.
	winHW := json.RawMessage(`{"hardware":{"platform":"Windows","architecture":"amd64","memory_total_bytes":68719476736,"gpu":{"devices":[{"vendor":"NVIDIA","name":"RTX 5090","memory_total_bytes":34359738368}]}}}`)
	got := s.modelCatalogSnapshotFor("node-win-5090", winHW)
	if len(got.Families) == 0 || got.Hardware.Platform != "Windows" || got.Hardware.Backend != "cuda" {
		t.Fatalf("expected Windows CUDA snapshot after real device JSON arrived, got platform=%q backend=%q families=%d",
			got.Hardware.Platform, got.Hardware.Backend, len(got.Families))
	}
}

func TestPolystrataCatalogEntryInstalledAndDownloadRouting(t *testing.T) {
	s := newRegistryState("models", nil, []core.ModelAsset{
		{Name: "Qwen3.6 IQ3_S", Format: "strata_pack", PackFamily: "qwen", Path: "/models/qwen-iq3-s", Available: true},
	})
	otherQuant := core.CatalogEntry{
		ID: "polystrata-qwen36-iq3-xxs", Format: "strata_pack",
		PolystrataFamily: "qwen", PolystrataModel: "IQ3_XXS",
	}
	if s.isCatalogModelInstalled(otherQuant) {
		t.Fatal("installing one PolyStrata quantization must not mark another quantization in the same family as installed")
	}
	psGGUF := core.CatalogEntry{
		ID: "polystrata-lfm25-ud-q4-k-xl", Format: "gguf",
		PolystrataFamily: "lfm25", PolystrataModel: "UD-Q4_K_XL",
		SHA256: "a235d23638cc5549cb1ff61da7522c8a7e97f056f27093462a1e56f35aba91d8",
	}
	if !isPolystrataCatalogEntry(psGGUF) {
		t.Fatal("expected PolyStrata GGUF entry to route through PolyStrata acquisition")
	}
	remoteReq := remoteCatalogModelRequest(psGGUF, core.DownloadSourceHuggingFace)
	if remoteReq.SourceURL == "" || remoteReq.ExpectedSHA256 != psGGUF.SHA256 {
		t.Fatalf("expected non-empty remote download URL and SHA256 for PolyStrata GGUF, got %+v", remoteReq)
	}
}

func TestModelCatalogSnapshotForCachesPureGoWithoutAsyncSpawn(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	s := readyState("models")
	macHW := json.RawMessage(`{"platform":"Darwin","architecture":"arm64","apple_silicon":true,"memory_total_bytes":68719476736,"models_disk_free_bytes":549755813888,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M3 Max","metal_supported":true}]}}`)
	snap := s.modelCatalogSnapshotFor("remote-mac-e1", macHW)
	if len(snap.Families) == 0 || snap.Hardware.Backend != "metal" {
		t.Fatalf("expected populated Metal snapshot, got backend=%q families=%d", snap.Hardware.Backend, len(snap.Families))
	}
	st := s.ensureModelCatalogUI()
	if _, cached := st.snapshots["remote-mac-e1"]; !cached {
		t.Fatal("expected bundled Go snapshot to be cached synchronously")
	}
	if len(st.loadingHashes) != 0 {
		t.Fatalf("expected no async CLI request queued for bundled catalog evaluation, got loading=%v", st.loadingHashes)
	}
}

func TestModelCatalogPageCacheInvalidatesAfterCatalogRefresh(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", cacheDir)

	dir := t.TempDir()
	settingsPath := filepath.Join(dir, "settings.json")
	rawSettings, err := json.Marshal(core.UserSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settingsPath, rawSettings, 0o600); err != nil {
		t.Fatal(err)
	}

	svc, err := core.New(t.Context(), core.Options{SettingsPath: settingsPath})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Shutdown(context.Background())

	s := &viewState{ctx: t.Context(), service: svc}
	s.updateWindow = func(fn func()) { fn() }

	macHW := json.RawMessage(`{"platform":"Darwin","architecture":"arm64","apple_silicon":true,"memory_total_bytes":68719476736,"models_disk_free_bytes":549755813888,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M3 Max","metal_supported":true}]}}`)

	// 1. Before catalog refresh: bundled Go snapshot is served and cached.
	first := s.modelCatalogSnapshotFor("remote-mac", macHW)
	if first.SourceKind != "bundled" || len(first.Families) == 0 {
		t.Fatalf("before refresh: source=%q families=%d", first.SourceKind, len(first.Families))
	}
	// Repeat open with unchanged hardware and no refreshed cache keeps bundled snapshot.
	s.ready.CLI.Status = "ok"
	again := s.modelCatalogSnapshotFor("remote-mac", macHW)
	if again.SourceKind != "bundled" {
		t.Fatalf("unchanged cache repeat: source=%q", again.SourceKind)
	}

	// 2. Simulate `inferyard catalog refresh` writing a valid updated catalog.bundle.json,
	// then reopen with identical hardware: pure Go picks up the new cache immediately with 0 CLI calls.
	repoDir := catalog.FindRepoModelsDir()
	if repoDir == "" {
		t.Skip("repo models/ directory not found")
	}
	catDoc, evMap, err := catalog.LoadFromDir(repoDir)
	if err != nil {
		t.Fatal(err)
	}
	// Use a family visible on this node. The first raw family may contain only local packs.
	var refreshedFam catalog.RawModel
	for _, fam := range catDoc.Models {
		if fam.ID == first.Families[0].ID {
			refreshedFam = fam
			break
		}
	}
	if refreshedFam.ID == "" {
		t.Fatal("bundled family missing from repository catalog")
	}
	refreshedFam.ID = "refreshed-family"
	catDoc.Models = []catalog.RawModel{refreshedFam}
	refreshedEv := map[string][]catalog.RawEvidence{}
	for _, art := range refreshedFam.Artifacts {
		if entries, ok := evMap[art.ID]; ok {
			refreshedEv[art.ID] = entries
		}
	}
	bundleBytes, err := json.Marshal(map[string]any{"catalog": catDoc, "evidence": refreshedEv})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "catalog.bundle.json"), bundleBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	refreshed := s.modelCatalogSnapshotFor("remote-mac", macHW)
	if refreshed.SourceKind != "cache" || len(refreshed.Families) != 1 || refreshed.Families[0].ID != "refreshed-family" {
		t.Fatalf("after refresh: expected cache/1 refreshed-family, got source=%q families=%d", refreshed.SourceKind, len(refreshed.Families))
	}

	// 3. Corrupted cache bundle falls back cleanly to bundled catalog.
	if err := os.WriteFile(filepath.Join(cacheDir, "catalog.bundle.json"), []byte(`{"catalog":{"models":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fallback := s.modelCatalogSnapshotFor("remote-mac", macHW)
	if fallback.SourceKind != "bundled" || len(fallback.Families) == 0 {
		t.Fatalf("corrupted cache fallback: expected bundled, got source=%q families=%d", fallback.SourceKind, len(fallback.Families))
	}
}
