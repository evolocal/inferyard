package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func TestRegistryCacheInvalidatesOnDiskEngineAddAndSourceUpdate(t *testing.T) {
	ws := buildModelsPerfWorkspace(t)
	svc, cleanup := ws.newService(t)
	defer cleanup()
	waitModelsServiceSettled(svc)

	reg1 := svc.Registry()
	if len(reg1.Models) != ws.wantModels {
		t.Fatalf("initial models = %d, want %d", len(reg1.Models), ws.wantModels)
	}
	initEngines := len(reg1.Engines)

	// Add a brand-new engine folder on disk without calling any Service mutation API.
	newEngDir := filepath.Join(ws.enginesRoot, "llama-cpp-b9999")
	if err := os.MkdirAll(newEngDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newEngDir, "llama-server"), []byte("#!/bin/sh\necho b9999\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	reg2 := svc.Registry()
	if len(reg2.Engines) != initEngines+1 {
		t.Fatalf("expected registry cache invalidation on new engine dir: got %d engines, want %d", len(reg2.Engines), initEngines+1)
	}

	// Update a model's source.json sidecar on disk and confirm Registry picks up the new SourceURL.
	targetModelDir := filepath.Dir(reg2.Models[0].Path)
	if reg2.Models[0].Format == "directory" {
		targetModelDir = reg2.Models[0].Path
	}
	mustWritePerfJSON(t, filepath.Join(targetModelDir, "source.json"), map[string]any{
		"platform":   "huggingface",
		"repository": "acme/updated-repo",
	})
	reg3 := svc.Registry()
	var gotURL string
	for _, m := range reg3.Models {
		if m.Path == reg2.Models[0].Path {
			gotURL = m.SourceURL
			break
		}
	}
	if gotURL != "https://huggingface.co/acme/updated-repo" {
		t.Fatalf("expected updated source.json URL, got %q", gotURL)
	}
}

func TestRefreshDevicePublishesPreliminaryAndFinalSnapshots(t *testing.T) {
	ws := buildModelsPerfWorkspace(t)
	svc, cleanup := ws.newService(t)
	defer cleanup()

	waitModelsServiceFirstUsable(svc)
	dev1 := svc.Device()
	if len(dev1.Snapshot) == 0 {
		t.Fatal("expected preliminary or final device snapshot to be available")
	}
	var doc1 map[string]any
	if err := json.Unmarshal(dev1.Snapshot, &doc1); err != nil || doc1["hardware"] == nil {
		t.Fatalf("first usable device snapshot missing hardware: err=%v", err)
	}

	waitModelsServiceSettled(svc)
	dev2 := svc.Device()
	if dev2.Refreshing || len(dev2.Snapshot) == 0 {
		t.Fatalf("settled device state invalid: refreshing=%v len=%d", dev2.Refreshing, len(dev2.Snapshot))
	}
	var doc2 map[string]any
	if err := json.Unmarshal(dev2.Snapshot, &doc2); err != nil || doc2["process_interference"] == nil {
		t.Fatalf("settled device snapshot missing process_interference: err=%v", err)
	}
}

func TestCatalogLaunchCacheInvalidatesOnHotCatalogRefresh(t *testing.T) {
	cacheDir := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", cacheDir)

	doc, evMap := core.BundledCatalogData()
	if doc == nil {
		t.Fatal("missing bundled catalog")
	}
	// Build an updated bundle JSON bumping every non-nil SpeedTPS by +1.0.
	updatedEv := make(map[string][]catalog.RawEvidence, len(evMap))
	var targetArtID string
	var bumpedTPS float64
	for artID, list := range evMap {
		cp := make([]catalog.RawEvidence, len(list))
		for i, item := range list {
			cp[i] = item
			if item.SpeedTPS != nil && *item.SpeedTPS > 0 {
				v := *item.SpeedTPS + 1.0
				cp[i].SpeedTPS = &v
				if targetArtID == "" {
					targetArtID = artID
					bumpedTPS = v
				}
			}
		}
		updatedEv[artID] = cp
	}
	if targetArtID == "" {
		t.Fatal("no evidence with SpeedTPS found")
	}
	bundleBytes, err := json.Marshal(map[string]any{
		"schema_version": 1,
		"definition":     "catalog-bundle.v1",
		"generated_at":   time.Now().UTC().Format(time.RFC3339),
		"catalog":        doc,
		"evidence":       updatedEv,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"v2-bumped"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(bundleBytes)
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_CATALOG_URL", srv.URL)

	ws := buildModelsPerfWorkspace(t)
	s := ws.newViewState(context.Background(), nil, modelsTabRecommended, false)
	s.device.Snapshot = ws.deviceJSON
	s.modelCatalog.remoteRefreshStarted = true // control refresh deterministically

	snap1 := s.launchableSpotlight(s.modelCatalogSnapshotFor("local", ws.deviceJSON))
	var beforeSpeed float64
	var famFound inferyard.ModelCatalogFamily
	var varFound inferyard.ModelCatalogVariant
	for _, fam := range snap1.Families {
		for _, v := range fam.Variants {
			if v.ID == targetArtID && v.Evidence != nil && v.Evidence.SpeedTPS != nil {
				famFound, varFound = fam, v
				beforeSpeed = *v.Evidence.SpeedTPS
				bumpedTPS = beforeSpeed + 1.0
				break
			}
		}
	}
	if varFound.ID == "" {
		// Fall back to any variant with evidence in the active spotlight.
		for _, fam := range snap1.Families {
			for _, v := range fam.Variants {
				if v.Evidence != nil && v.Evidence.SpeedTPS != nil && *v.Evidence.SpeedTPS > 0 {
					famFound, varFound = fam, v
					beforeSpeed = *v.Evidence.SpeedTPS
					bumpedTPS = beforeSpeed + 1.0
					break
				}
			}
			if varFound.ID != "" {
				break
			}
		}
	}
	if varFound.ID == "" {
		t.Fatal("no variant with SpeedTPS in spotlight")
	}
	plan1 := s.catalogLaunchFor(famFound, varFound)
	if plan1.variant.Evidence == nil || plan1.variant.Evidence.SpeedTPS == nil || *plan1.variant.Evidence.SpeedTPS != beforeSpeed {
		t.Fatalf("initial plan speed mismatch: got %+v want %v", plan1.variant.Evidence, beforeSpeed)
	}

	// Trigger real remote refresh and mimic background refresh callback.
	res := core.RefreshModelCatalogRemote(context.Background())
	if res.Status != "updated" {
		t.Fatalf("RefreshModelCatalogRemote status = %q, want updated (err=%q)", res.Status, res.Error)
	}
	cur := s.ensureModelCatalogUI()
	clear(cur.snapshots)
	clear(cur.snapshotHashes)
	cur.fingerprintCheckedAt = time.Time{}
	s.bumpCatalogSnapshotVersion()

	snap2 := s.launchableSpotlight(s.modelCatalogSnapshotFor("local", ws.deviceJSON))
	var afterSpeed float64
	for _, fam := range snap2.Families {
		for _, v := range fam.Variants {
			if v.ID == varFound.ID && v.Evidence != nil && v.Evidence.SpeedTPS != nil {
				afterSpeed = *v.Evidence.SpeedTPS
			}
		}
	}
	if afterSpeed != bumpedTPS {
		t.Fatalf("hot catalog refresh returned stale speed %.1f, want %.1f", afterSpeed, bumpedTPS)
	}
}

func TestCatalogLaunchCacheInvalidatesOnSlowerLatestLocalEvidence(t *testing.T) {
	ws := buildModelsPerfWorkspace(t)
	s := ws.newViewState(context.Background(), nil, modelsTabRecommended, false)
	s.device.Snapshot = ws.deviceJSON

	snap := s.modelCatalogSnapshotFor("local", ws.deviceJSON)
	if len(snap.Families) == 0 || len(snap.Families[0].Variants) == 0 {
		t.Fatal("expected bundled catalog families")
	}
	fam := snap.Families[0]
	v := fam.Variants[0]
	modelName := v.Title.ForLocale("en")
	if modelName == "" {
		modelName = v.ID
	}
	modelPath := filepath.Join(ws.modelsRoot, v.ID+".gguf")
	eng := core.EngineAsset{
		Name: "llama-cpp-test", Family: v.Engine, Backend: string(v.Fit.Backend),
		Path: filepath.Join(ws.enginesRoot, "llama-cpp-b5200", "llama-server"), IsDefault: true,
	}
	s.registry = core.Registry{
		Models:  []core.ModelAsset{{Name: modelName, Format: "gguf", Path: modelPath, SourceURL: v.URL, Available: true}},
		Engines: []core.EngineAsset{eng},
	}
	s.checks = core.EngineCheckOverview{
		Supported: true,
		Engines:   map[string]core.EngineEligibility{eng.Name: {State: core.EngineCheckEligible}},
	}

	key := core.NormalizeModelEvidenceKey(modelPath)
	fastTPS, slowTPS := 120.0, 40.0
	ctxSize := v.RecommendedContext
	fastRec := core.EngineSpeedRecord{
		Engine: v.Engine, TokensPerSecond: fastTPS, ReportRef: "rep-1", CreatedAt: "2026-12-16T08:00:00Z",
		Measurement: &catalog.RawEvidence{Engine: v.Engine, Backends: []string{string(v.Fit.Backend)}, ContextSize: &ctxSize, SpeedTPS: &fastTPS},
	}
	slowRec := core.EngineSpeedRecord{
		Engine: v.Engine, TokensPerSecond: slowTPS, ReportRef: "rep-2", CreatedAt: "2026-12-16T09:00:00Z",
		Measurement: &catalog.RawEvidence{Engine: v.Engine, Backends: []string{string(v.Fit.Backend)}, ContextSize: &ctxSize, SpeedTPS: &slowTPS},
	}

	s.modelEvidence = map[string]core.ModelEvidenceSummary{
		key: {Model: modelName, Best: &fastRec, ByEngine: []core.EngineSpeedRecord{fastRec}},
	}
	h1 := s.hashCatalogProjectionState()

	// Add a slower-but-newer record while ByEngine still keeps the faster best record.
	// RecommendationFingerprint must detect the change in ByEngine/samples.
	s.modelEvidence = map[string]core.ModelEvidenceSummary{
		key: {Model: modelName, Best: &fastRec, ByEngine: []core.EngineSpeedRecord{fastRec, slowRec}},
	}
	h2 := s.hashCatalogProjectionState()
	if h1 == h2 {
		t.Fatal("expected projection hash to invalidate when slower latest local evidence is added")
	}
}

func TestModelsViewDerivedCachesInvalidateOnRemoteChanges(t *testing.T) {
	ws := buildModelsPerfWorkspace(t)
	s := ws.newViewState(context.Background(), nil, modelsTabRecommended, true)

	reg1 := s.activeRegistry()
	if len(reg1.Models) != 12 || reg1.Refreshing {
		t.Fatalf("initial remote registry = (models=%d, refreshing=%v)", len(reg1.Models), reg1.Refreshing)
	}
	// N3: Flipping node.Refreshing alone must immediately reflect in activeRegistry().
	s.nodes.snapshots[0].Refreshing = true
	if regRefresh := s.activeRegistry(); !regRefresh.Refreshing {
		t.Fatal("expected activeRegistry().Refreshing to reflect node.Refreshing immediately")
	}
	s.nodes.snapshots[0].Refreshing = false

	// Mutating remote node asset snapshot must invalidate cachedRemoteRegistry.
	updatedNode := ws.remoteNode
	smallerScan := *ws.remoteNode.AssetsSnapshot.Parsed
	smallerScan.Models = smallerScan.Models[:3]
	nowStr := time.Now().UTC().Add(time.Second).Format(time.RFC3339)
	updatedNode.AssetsSnapshot.Parsed = &smallerScan
	updatedNode.AssetsSnapshot.CapturedAt = &nowStr
	s.nodes.snapshots = []core.NodeSnapshot{updatedNode}

	reg2 := s.activeRegistry()
	if len(reg2.Models) != 3 {
		t.Fatalf("updated remote models = %d, want 3", len(reg2.Models))
	}

	// N2: Changing Windows remote GPU from RTX 4090 to RTX 5090 must invalidate engine inventory key.
	win4090 := json.RawMessage(`{"hardware":{"platform":"Windows","architecture":"amd64","gpu":{"devices":[{"vendor":"NVIDIA","name":"NVIDIA GeForce RTX 4090","compute_capability":"8.9"}]}}}`)
	win5090 := json.RawMessage(`{"hardware":{"platform":"Windows","architecture":"amd64","gpu":{"devices":[{"vendor":"NVIDIA","name":"NVIDIA GeForce RTX 5090","compute_capability":"12.0"}]}}}`)
	s.nodes.snapshots[0].Record.OS = "windows"
	s.nodes.snapshots[0].Record.Arch = "amd64"
	s.nodes.snapshots[0].Record.Platform = "windows/amd64"
	s.nodes.snapshots[0].DeviceSnapshot.Snapshot = win4090
	k1 := s.hashEngineInventoryKey(nil)
	s.nodes.snapshots[0].DeviceSnapshot.Snapshot = win5090
	k2 := s.hashEngineInventoryKey(nil)
	if k1 == k2 {
		t.Fatal("expected Windows engine inventory cache key to change when GPU changes from RTX 4090 to RTX 5090")
	}

	// Verify O(1) catalog lookup matches a real catalog model consistently.
	var sample core.CatalogEntry
	for _, entry := range core.Catalog() {
		if entry.Kind == core.CatalogModel && entry.URL != "" {
			sample = entry
			break
		}
	}
	if sample.ID == "" {
		t.Fatal("no model entry in catalog")
	}
	m := core.ModelAsset{Name: modelCatalogTitle(sample), Format: modelCatalogFormat(sample)}
	got, ok := s.matchCatalogEntryForModel(m)
	if !ok || got.ID != sample.ID {
		t.Fatalf("cached matchCatalogEntryForModel(%q) = (%q, %v), want %q", m.Name, got.ID, ok, sample.ID)
	}
}
