package core

import (
	"testing"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/inferyard"
)

func TestCatalogFingerprintThrottleAndMemoryPoolCache(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	_ = CatalogCacheFingerprint()
	statBefore := CatalogFingerprintStatCount()
	for range 200 {
		repo, _ := BundledCatalogData()
		if repo == nil {
			t.Fatal("expected bundled catalog data")
		}
		_ = CatalogCacheFingerprint()
	}
	if delta := CatalogFingerprintStatCount() - statBefore; delta != 0 {
		t.Fatalf("expected 0 extra os.Stat calls inside throttle window, got %d", delta)
	}

	snap := testMac64Snapshot(24)
	capAt := "2026-12-27T02:00:00Z"
	m := ModelAsset{Name: "cache-test-8b.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 * catalog.GiB))}
	_ = AssessDualLayerMemory(snap, &capAt, nil, m, "llama-cpp", 8192, nil, nil, "")
	parseBefore := MemoryPoolParseCount()
	for range 200 {
		a := AssessDualLayerMemory(snap, &capAt, nil, m, "llama-cpp", 8192, nil, nil, "")
		if !a.Live.Known || !a.Live.RunnableNow {
			t.Fatalf("unexpected cached assessment: %+v", a)
		}
	}
	if delta := MemoryPoolParseCount() - parseBefore; delta != 0 {
		t.Fatalf("expected 0 extra LaunchMemoryPools parses for unchanged snapshot, got %d", delta)
	}

	snap2 := testMac64Snapshot(1.5)
	a2 := AssessDualLayerMemory(snap2, &capAt, nil, m, "llama-cpp", 8192, nil, nil, "")
	if !a2.Live.Known || a2.Live.RunnableNow || a2.Live.Status != LiveLaunchExceedsLiveFree {
		t.Fatalf("expected cache miss on updated snapshot to return exceeds_live_free, got %+v", a2.Live)
	}
}

func TestLiveAwareContextSizingAndPresetStepDown(t *testing.T) {
	snap64LowFree := testMac64Snapshot(12.2)
	model14B := ModelAsset{
		Name:          "Qwen3-14B-Q4_K_M.gguf",
		Format:        "gguf",
		Available:     true,
		SizeBytes:     ptr(int64(10 * catalog.GiB)),
		ContextLength: ptr(int64(131072)),
	}
	hwCtx := RecommendStandaloneContext(snap64LowFree, model14B, "llama-cpp", nil, nil)
	if hwCtx < 32768 {
		t.Fatalf("hardware-only recommendation expected >= 32768 on 64G Mac, got %d", hwCtx)
	}
	liveCtx := RecommendStandaloneContextForBudget(snap64LowFree, 12.2, true, model14B, "llama-cpp", nil, nil)
	if liveCtx >= hwCtx {
		t.Fatalf("live-aware recommendation (%d) should step down below hardware-only (%d)", liveCtx, hwCtx)
	}
	_, _, liveEst, ok := EstimateModelAssetMemory(model14B, "llama-cpp", liveCtx, 1.0)
	if !ok || liveEst > 12.2+1e-6 {
		t.Fatalf("live-aware context %d estimate %.2f GiB exceeds 12.2 GiB live budget", liveCtx, liveEst)
	}

	tightLive := 11.75
	tinyCtx := RecommendStandaloneContextForBudget(testMac64Snapshot(tightLive), tightLive, true, model14B, "llama-cpp", nil, nil)
	if tinyCtx > 4096 || tinyCtx < 1024 {
		t.Fatalf("expected step-down into 1K..4K for 11.75 GiB live free, got %d", tinyCtx)
	}
	_, _, tinyEst, _ := EstimateModelAssetMemory(model14B, "llama-cpp", tinyCtx, 1.0)
	if tinyEst > tightLive+1e-6 {
		t.Fatalf("step-down context %d estimate %.2f GiB exceeds %.2f GiB", tinyCtx, tinyEst, tightLive)
	}

	impossibleFree := 4.0
	fallbackCtx := RecommendStandaloneContextForBudget(testMac64Snapshot(impossibleFree), impossibleFree, true, model14B, "llama-cpp", nil, nil)
	if fallbackCtx != hwCtx {
		t.Fatalf("when weights exceed live free, expected hardware fallback %d, got %d", hwCtx, fallbackCtx)
	}

	stepped, changed := StepDownContextToLiveBudget(131072, 65536, tightLive, func(ctx int64) (float64, bool) {
		_, _, tot, ok := EstimateModelAssetMemory(model14B, "llama-cpp", ctx, 1.0)
		return tot, ok
	})
	if !changed || stepped >= 65536 || stepped < 1024 {
		t.Fatalf("expected preset 65536 to step down cleanly, got (%d, %v)", stepped, changed)
	}
	_, _, steppedEst, _ := EstimateModelAssetMemory(model14B, "llama-cpp", stepped, 1.0)
	if steppedEst > tightLive+1e-6 {
		t.Fatalf("stepped preset %d estimate %.2f exceeds %.2f GiB", stepped, steppedEst, tightLive)
	}

	if same, ch := StepDownContextToLiveBudget(131072, 4096, 40.0, func(ctx int64) (float64, bool) {
		_, _, tot, ok := EstimateModelAssetMemory(model14B, "llama-cpp", ctx, 1.0)
		return tot, ok
	}); ch || same != 4096 {
		t.Fatalf("already-fitting preset must not step down, got (%d, %v)", same, ch)
	}

	capAt := "2026-12-27T02:00:00Z"
	llama := EngineAsset{Name: "llama-cpp", Family: "llama-cpp", IsDefault: true}
	sel := SelectDefaultModelForEngine([]ModelAsset{model14B}, llama, DefaultModelSelectOptions{
		Snapshot:   testMac64Snapshot(tightLive),
		CapturedAt: &capAt,
	})
	if !sel.Found || !sel.Assessment.Live.RunnableNow || sel.Reason != DefaultModelReasonRunnableNow {
		t.Fatalf("SelectDefaultModelForEngine should mark borderline model runnable_now via live context sizing, got %+v", sel)
	}
}

func TestSplashMemoryEstimationParityBetweenCatalogAndAsset(t *testing.T) {
	sz := int64(20 * catalog.GiB)
	m := ModelAsset{
		Name:          "Custom-Splash-35B-Q4.gguf",
		Format:        "gguf",
		Available:     true,
		SizeBytes:     &sz,
		ContextLength: ptr(int64(131072)),
	}
	v := inferyard.ModelCatalogVariant{
		ID:                 "custom-splash-35b-q4",
		Engine:             "splash",
		Format:             "gguf",
		DownloadBytes:      sz,
		RecommendedContext: 131072,
	}
	kvFactor := ExtraArgsKVFactor("splash", nil)
	_, kvSplash, totSplash, ok := EstimateModelAssetMemory(m, "splash", 131072, kvFactor)
	if !ok {
		t.Fatal("expected splash memory estimate")
	}
	if kvSplash > splashHotKVCacheCapGB+1e-6 {
		t.Fatalf("splash KV expected capped at %.1f GiB, got %.2f GiB", splashHotKVCacheCapGB, kvSplash)
	}
	_, kvLlama, totLlama, _ := EstimateModelAssetMemory(m, "llama-cpp", 131072, 1.0)
	if totSplash >= totLlama || kvLlama <= splashHotKVCacheCapGB {
		t.Fatalf("expected splash (%.2f GiB, kv=%.2f) below uncapped llama-cpp (%.2f GiB, kv=%.2f)", totSplash, kvSplash, totLlama, kvLlama)
	}
	catGB := EstimateCatalogVariantLaunchGB(ModelAsset{Format: "gguf"}, v, "splash", 131072, kvFactor)
	if catGB != totSplash {
		t.Fatalf("catalog splash launch estimate %.2f GiB != EstimateModelAssetMemory %.2f GiB", catGB, totSplash)
	}
}
