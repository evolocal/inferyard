package pages

import (
	"encoding/json"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func TestEnginesDerivedCacheInvalidatesOnRemoteAndDeviceMutations(t *testing.T) {
	s := seedHeadlessNodesState("engines", false)

	// 1. Remote activeRegistry cache hits and invalidates immediately when node assets change.
	reg1 := s.activeRegistry()
	if len(reg1.Engines) == 0 {
		t.Fatalf("expected seeded remote engines, got 0")
	}
	reg1Again := s.activeRegistry()
	if len(reg1Again.Engines) != len(reg1.Engines) {
		t.Fatalf("cached remote registry count mismatch: %d vs %d", len(reg1Again.Engines), len(reg1.Engines))
	}

	nextSnap := testNodeAssetsJSON(`D:\InferYard\workspace\models`,
		[]inferyard.ScannedModel{{Name: "Qwen3-14B-Q4_K_M", Format: "gguf", Available: true, SizeBytes: ptr(int64(9 << 30)), Path: `D:\InferYard\workspace\models\Qwen3-14B-Q4_K_M.gguf`}},
		[]inferyard.ScannedEngine{
			{Path: `D:\InferYard\workspace\engines\llama-cpp-b9000\llama-server.exe`, Family: "llama-cpp", Version: "b9000", Distribution: "b9000-cuda", InstallMode: "binary", Managed: ptr(true), Deletable: ptr(true)},
			{Path: `D:\InferYard\workspace\engines\vllm-0.8.5\installation.json`, Family: "vllm", Version: "0.8.5", Backend: "cuda", InstallMode: "managed_venv", Managed: ptr(true), Deletable: ptr(true)},
		},
	)
	s.nodes.snapshots[1].AssetsSnapshot.Snapshot = nextSnap
	reg2 := s.activeRegistry()
	if len(reg2.Engines) != 2 {
		t.Fatalf("remote registry cache did not invalidate on snapshot update: got %d want 2", len(reg2.Engines))
	}

	// 2. localPrefersCUDA cache flips immediately when device snapshot changes.
	s.nodes.activeID = core.LocalNodeID
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	if s.localPrefersCUDA() {
		t.Fatalf("Apple Silicon snapshot should not prefer CUDA")
	}
	s.device.Snapshot = json.RawMessage(`{"hardware":{"os":"linux","arch":"amd64","gpu":{"vendor":"nvidia","backend":"cuda","devices":[{"name":"RTX 5090","memory_total_bytes":34359738368}]}}}`)
	if !s.localPrefersCUDA() {
		t.Fatalf("NVIDIA CUDA snapshot should prefer CUDA after cache invalidation")
	}
}

func TestEnginesDerivedCacheSupportedModelsAndRecommendationsInvalidate(t *testing.T) {
	s := readyState("engines")
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	s.registry = core.Registry{
		Engines: []core.EngineAsset{
			{Name: "llama.cpp · b8600", Family: "llama-cpp", Backend: "metal", Version: "b8600", Path: "/engines/llama-server"},
		},
	}
	snap := s.modelCatalogSnapshotFor("local", s.device.Snapshot)
	if len(snap.Families) == 0 {
		t.Fatalf("expected bundled model catalog families")
	}
	c1 := s.cachedSupportedModelsCount("local", snap, "llama-cpp", "llama.cpp · b8600")
	c1Again := s.cachedSupportedModelsCount("local", snap, "llama-cpp", "llama.cpp · b8600")
	if c1 <= 0 || c1 != c1Again {
		t.Fatalf("cached supported models count mismatch: %d vs %d", c1, c1Again)
	}
	rec1 := s.recommendedEngineFamilies()
	if len(rec1) == 0 {
		t.Fatalf("expected non-empty recommended engine families for Apple Silicon")
	}

	// Add an mlx-lm engine and verify supported models cache handles new family cleanly.
	s.registry.Engines = append(s.registry.Engines, core.EngineAsset{
		Name: "mlx-lm · 0.31.1", Family: "mlx-lm", Backend: "metal", Version: "0.31.1", Path: "/engines/mlx-lm/installation.json",
	})
	cMLX := s.cachedSupportedModelsCount("local", snap, "mlx-lm", "mlx-lm · 0.31.1")
	if cMLX <= 0 {
		t.Fatalf("expected mlx-lm supported models > 0 after registry mutation, got %d", cMLX)
	}

	// I3: Non-first catalog family mutation + bumpCatalogSnapshotVersion() must invalidate cachedSupportedModelsCount.
	if len(snap.Families) >= 2 {
		mutSnap := snap
		mutSnap.Families = append([]inferyard.ModelCatalogFamily(nil), snap.Families...)
		// Drop all variants from the last family that matched llama-cpp (keeping len & first family identical).
		changed := false
		for i := len(mutSnap.Families) - 1; i >= 1; i-- {
			if _, ok := catalogFamilyForEngineOnPlatform(mutSnap.Families[i], "llama-cpp", s.registry.Engines, s.activeTargetIsDarwin()); ok {
				mutSnap.Families[i].Variants = nil
				mutSnap.Families[i].BestVariant = inferyard.ModelCatalogVariant{}
				changed = true
				break
			}
		}
		if changed {
			s.bumpCatalogSnapshotVersion()
			cAfter := s.cachedSupportedModelsCount("local", mutSnap, "llama-cpp", "llama.cpp · b8600")
			if cAfter != c1-1 {
				t.Fatalf("supported models count did not invalidate after catalogVersion bump: got %d want %d", cAfter, c1-1)
			}
		}
	}

	// B2: Starting a memory-consuming service must update recommendedEngineFamilies() immediately.
	s.applyServiceStateSnapshot(serviceStateSnapshot{
		seq: 1,
		managed: []core.EngineState{{
			ServiceID:         "svc-heavy",
			State:             "running",
			Model:             "Heavy-Model",
			EstimatedMemoryGB: 35.9,
		}},
		summary: core.ServiceMemoryBudget{
			Known: true, TotalGB: 48, AvailableGB: 36, UsedGB: 35.9, RemainingGB: 0.1, Enough: true,
		},
	})
	recAfterSvc := s.recommendedEngineFamilies()
	if len(recAfterSvc) != 0 {
		t.Fatalf("recommendedEngineFamilies remained stale after heavy service consumed memory budget: %+v", recAfterSvc)
	}
}

func TestSelectPageNowThrottlesRedundantVerifyEngines(t *testing.T) {
	ws := buildEnginesPerfWorkspace(t)
	svc, cleanup := ws.newService(t)
	defer cleanup()
	waitWarmServiceSettled(svc)

	s := ws.newViewState(t.Context(), svc, "overview")
	s.bootstrap()
	s.checks = core.EngineCheckOverview{
		Supported: true,
		Engines:   map[string]core.EngineEligibility{},
	}
	var localInstName string
	for _, eng := range s.registry.Engines {
		s.checks.Engines[eng.Name] = core.EngineEligibility{State: core.EngineCheckEligible, Family: eng.Family, Version: eng.Version}
		if localInstName == "" && eng.Kind == "local_installation" {
			localInstName = eng.Name
		}
	}
	if localInstName == "" {
		t.Fatalf("expected at least one local_installation engine in perf workspace")
	}
	// Seed stamp inside the 5s cooldown window with margin for coarse system timers (e.g. Windows).
	stamp := time.Now().Add(-1 * time.Second)
	s.lastEngineVerification = stamp

	// Already verified within 5s window: selectPageNow should not bump lastEngineVerification.
	s.selectPageNow("engines")
	if !s.lastEngineVerification.Equal(stamp) {
		t.Fatalf("selectPageNow unexpectedly re-triggered VerifyEngines within cooldown")
	}

	// Unverified local_installation engine present: selectPageNow must trigger verification immediately.
	delete(s.checks.Engines, localInstName)
	s.selectPageNow("engines")
	if !s.lastEngineVerification.After(stamp) {
		t.Fatalf("selectPageNow did not trigger VerifyEngines when an engine was unverified")
	}
	waitEngineChecksIdle(t, svc)
}

func TestEnginesDerivedCacheInstalledModelsCountInvalidation(t *testing.T) {
	s := readyState("engines")
	s.registry = core.Registry{
		Engines: []core.EngineAsset{
			{Name: "Strata · v0.2.26", Family: inferyard.StrataFamily, Backend: "metal", Version: "v0.2.26", Path: "/engines/strata/installation.json"},
			{Name: "llama.cpp · b12232", Family: "llama-cpp", Backend: "metal", Version: "b12232", Distribution: "ggml-org", Path: "/engines/llama-old"},
		},
		Models: []core.ModelAsset{
			{Name: "Qwen4-35B-A3B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/models/qwen4.gguf", Available: true},
			{Name: "qwen4-35b-a3b-balanced", Format: "strata_pack", PackFamily: inferyard.StrataFamily, Path: "/models/pack", Available: true},
			{Name: "Qwen4-27B-A3B-Heretic-REAP-IQ4_XS.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/models/reap.gguf", Available: true},
			{Name: "Unavailable-Qwen4-35B.gguf", Format: "gguf", Architecture: "qwen4exp", Path: "/models/missing.gguf", Available: false},
		},
	}

	if got := s.cachedInstalledModelsCount("local", inferyard.StrataFamily, ""); got != 2 {
		t.Fatalf("expected 2 available Strata-compatible models, got %d", got)
	}
	// Cache hit should return identical count.
	if got := s.cachedInstalledModelsCount("local", inferyard.StrataFamily, ""); got != 2 {
		t.Fatalf("cached Strata installed count mismatch: got %d want 2", got)
	}
	// Old llama.cpp b12232 rejects all Qwen4 GGUFs.
	if got := s.cachedInstalledModelsCount("local", "llama-cpp", ""); got != 0 {
		t.Fatalf("expected 0 available models for old llama.cpp b12232, got %d", got)
	}

	// Mutating reg.Models invalidates the cache immediately.
	s.registry.Models[3].Available = true
	if got := s.cachedInstalledModelsCount("local", inferyard.StrataFamily, ""); got != 3 {
		t.Fatalf("installed models count did not invalidate on model availability change: got %d want 3", got)
	}

	// Mutating reg.Engines (adding llama.cpp b12977) invalidates the cache immediately.
	s.registry.Engines = append(s.registry.Engines, core.EngineAsset{
		Name: "llama.cpp · b12977", Family: "llama-cpp", Backend: "metal", Version: "b12977", Distribution: "ggml-org", Path: "/engines/llama-new",
	})
	if got := s.cachedInstalledModelsCount("local", "llama-cpp", ""); got != 3 {
		t.Fatalf("installed models count did not invalidate on engine addition: got %d want 3", got)
	}
	if got := s.cachedInstalledModelsCount("local", "llama-cpp", "llama.cpp · b12232"); got != 0 {
		t.Fatalf("pinned old llama.cpp version should still match 0 Qwen4 models, got %d", got)
	}
	if got := s.cachedInstalledModelsCount("local", "llama-cpp", "llama.cpp · b12977"); got != 3 {
		t.Fatalf("pinned b12977 version should match 3 Qwen4 GGUFs, got %d", got)
	}
}
