package core

import (
	"encoding/json"
	"testing"

	"inferyard/internal/catalog"
)

func testMac64Snapshot(freeGiB float64) json.RawMessage {
	freeBytes := int64(freeGiB * float64(catalog.GiB))
	raw, _ := json.Marshal(map[string]any{
		"hardware": map[string]any{
			"platform":               "Darwin",
			"os_version":             "15.4",
			"apple_silicon":          true,
			"memory_total_bytes":     int64(64 * catalog.GiB),
			"memory_available_bytes": freeBytes,
			"gpu": map[string]any{
				"devices": []map[string]any{{"vendor": "Apple", "name": "Apple M4 Max", "metal_supported": true}},
			},
		},
	})
	return raw
}

func TestDualLayerMemorySemanticsSeparation(t *testing.T) {
	capAt := "2026-12-26T04:00:00Z"
	startedBefore := "2026-12-26T03:55:00Z"

	small := ModelAsset{Name: "small-8b.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 * catalog.GiB))}
	medium := ModelAsset{Name: "medium-32b.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(22 * catalog.GiB))}
	huge := ModelAsset{Name: "huge-120b.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(50 * catalog.GiB))}

	t.Run("runnable_now on healthy host", func(t *testing.T) {
		snap := testMac64Snapshot(40)
		a := AssessDualLayerMemory(snap, &capAt, nil, small, "llama-cpp", 8192, nil, nil, "")
		if !a.Hardware.Known || !a.Hardware.Fits || a.Hardware.Status != HardwareFitOptimal || a.Hardware.Pool != "unified" {
			t.Fatalf("unexpected hardware fit: %+v", a.Hardware)
		}
		if !a.Live.Known || !a.Live.RunnableNow || !a.Live.RunnableAfterStop || a.Live.Status != LiveLaunchRunnableNow {
			t.Fatalf("unexpected live launchability: %+v", a.Live)
		}
		if a.Live.ReclaimableBytes != 0 || a.Live.ShortfallNowGB != 0 || !a.Budget.Enough {
			t.Fatalf("unexpected budget/reclaimable: live=%+v budget=%+v", a.Live, a.Budget)
		}
	})

	t.Run("runnable_after_stop reports reclaimable bytes and services", func(t *testing.T) {
		// 64 GiB Mac (48 GiB cap). Live OS free is 10 GiB while a 24 GiB managed service is running.
		// Stopping that service brings available headroom to min(48, 10+24) = 34 GiB, enough for medium (~27 GiB).
		snap := testMac64Snapshot(10)
		running := []EngineState{{
			ServiceID:         "svc-existing",
			State:             "running",
			ModelName:         "other.gguf",
			EngineName:        "llama-cpp",
			StartedAt:         startedBefore,
			EstimatedMemoryGB: 24.0,
		}}
		a := AssessDualLayerMemory(snap, &capAt, running, medium, "llama-cpp", 8192, nil, nil, "")
		if !a.Hardware.Fits || a.Hardware.Status != HardwareFitOptimal {
			t.Fatalf("medium model should statically fit 64 GiB Mac, got %+v", a.Hardware)
		}
		if a.Live.Status != LiveLaunchRunnableAfterStop || a.Live.RunnableNow || !a.Live.RunnableAfterStop {
			t.Fatalf("expected runnable_after_stop, got %+v", a.Live)
		}
		if a.Live.ReclaimableGB != 24.0 || a.Live.ReclaimableBytes != int64(24*catalog.GiB) {
			t.Fatalf("expected 24 GiB reclaimable, got gb=%.2f bytes=%d", a.Live.ReclaimableGB, a.Live.ReclaimableBytes)
		}
		if len(a.Live.ReclaimableServiceIDs) != 1 || a.Live.ReclaimableServiceIDs[0] != "svc-existing" {
			t.Fatalf("expected reclaimable service svc-existing, got %v", a.Live.ReclaimableServiceIDs)
		}
		if a.Live.ShortfallNowGB <= 0 || a.Live.ShortfallAfterStopGB != 0 {
			t.Fatalf("expected positive now shortfall and zero after-stop shortfall, got %+v", a.Live)
		}
	})

	t.Run("exceeds_live_free keeps hardware fit honest", func(t *testing.T) {
		// 64 GiB Mac (48 GiB cap), but non-Studio apps leave only 12 GiB free and no Studio service is running.
		snap := testMac64Snapshot(12)
		a := AssessDualLayerMemory(snap, &capAt, nil, medium, "llama-cpp", 8192, nil, nil, "")
		if !a.Hardware.Fits || a.Hardware.Status != HardwareFitOptimal {
			t.Fatalf("medium model still fits static hardware cap, got %+v", a.Hardware)
		}
		if a.Live.Status != LiveLaunchExceedsLiveFree || a.Live.RunnableNow || a.Live.RunnableAfterStop {
			t.Fatalf("expected exceeds_live_free, got %+v", a.Live)
		}
		if a.Live.ShortfallAfterStopGB <= 0 {
			t.Fatalf("expected positive shortfall after stop, got %+v", a.Live)
		}
	})

	t.Run("exceeds_hardware_budget reports both hardware and live exceedance", func(t *testing.T) {
		snap := testMac64Snapshot(55)
		a := AssessDualLayerMemory(snap, &capAt, nil, huge, "llama-cpp", 8192, nil, nil, "")
		if a.Hardware.Fits || a.Hardware.Status != HardwareFitExceeds || a.Hardware.UsageRatio <= 1.0 {
			t.Fatalf("expected exceeds_hardware_budget, got %+v", a.Hardware)
		}
		if a.Live.Status != LiveLaunchExceedsHardwareBudget || a.Live.RunnableNow || a.Live.RunnableAfterStop {
			t.Fatalf("expected live exceeds_hardware_budget, got %+v", a.Live)
		}
	})

	t.Run("unknown snapshot returns unknown cleanly", func(t *testing.T) {
		a := AssessDualLayerMemory(nil, nil, nil, small, "llama-cpp", 8192, nil, nil, "")
		if a.Hardware.Known || a.Hardware.Status != HardwareFitUnknown || a.Live.Known || a.Live.Status != LiveLaunchUnknown {
			t.Fatalf("expected unknown assessment, got %+v", a)
		}
	})

	t.Run("service AssessServiceMemory agrees with CheckServiceMemoryBudgetForRequest", func(t *testing.T) {
		svc := &Service{}
		svc.device.Snapshot = testMac64Snapshot(10)
		svc.device.CapturedAt = &capAt
		svc.services = map[string]*engineEntry{
			"svc-other": {state: EngineState{
				ServiceID: "svc-other", State: "running", ModelName: "other.gguf",
				EngineName: "llama-cpp", StartedAt: startedBefore, EstimatedMemoryGB: 24.0,
			}},
		}
		reg := registryData{
			engines: []registryEntry{{engine: EngineAsset{Name: "llama-cpp", Family: "llama-cpp"}, family: "llama-cpp"}},
			models:  []registryEntry{{path: "/models/" + medium.Name, model: medium}},
		}
		oldBudget := svc.checkServiceMemoryBudgetWithArgsLocked(medium.Name, "llama-cpp", 8192, nil, nil, reg)
		dual := svc.assessModelAssetLocked(medium, true, medium.Name, "llama-cpp", 8192, nil, nil, reg)
		if dual.Budget != oldBudget {
			t.Fatalf("dual.Budget %+v != checkServiceMemoryBudget %+v", dual.Budget, oldBudget)
		}
		if dual.Live.Status != LiveLaunchRunnableAfterStop || dual.Live.ReclaimableGB != 24.0 {
			t.Fatalf("expected runnable_after_stop with 24 GiB reclaimable, got %+v", dual.Live)
		}
	})
}

func TestSelectDefaultRunnableModelPriority(t *testing.T) {
	capAt := "2026-12-26T04:00:00Z"
	startedBefore := "2026-12-26T03:55:00Z"
	llama := EngineAsset{Name: "llama-cpp", Family: "llama-cpp", IsDefault: true}
	mlx := EngineAsset{Name: "mlx-lm", Family: "mlx-lm"}

	hugeGGUF := ModelAsset{Name: "01-huge-120b.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(50 * catalog.GiB))}
	medGGUF := ModelAsset{Name: "02-med-24b.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(18 * catalog.GiB))}
	smallGGUF := ModelAsset{Name: "03-small-7b.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4 * catalog.GiB))}
	hugeMLX := ModelAsset{Name: "00-huge-mlx", Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(52 * catalog.GiB))}

	t.Run("prefers runnable_now even when huge model appears first or is preferred", func(t *testing.T) {
		snap := testMac64Snapshot(10)
		running := []EngineState{{
			ServiceID: "svc-bg", State: "running", ModelName: "bg.gguf", EngineName: "llama-cpp",
			StartedAt: startedBefore, EstimatedMemoryGB: 20.0,
		}}
		sel := SelectDefaultModelForEngine([]ModelAsset{hugeGGUF, medGGUF, smallGGUF}, llama, DefaultModelSelectOptions{
			PreferredModel: hugeGGUF.Name,
			Snapshot:       snap,
			CapturedAt:     &capAt,
			ActiveServices: running,
		})
		if !sel.Found || sel.Model.Name != smallGGUF.Name || sel.Reason != DefaultModelReasonRunnableNow {
			t.Fatalf("expected small runnable_now model, got %+v", sel)
		}
	})

	t.Run("prefers runnable_after_stop over exceeds_live_free and exceeds_hardware", func(t *testing.T) {
		snap := testMac64Snapshot(10)
		running := []EngineState{{
			ServiceID: "svc-bg", State: "running", ModelName: "bg.gguf", EngineName: "llama-cpp",
			StartedAt: startedBefore, EstimatedMemoryGB: 20.0,
		}}
		sel := SelectDefaultModelForEngine([]ModelAsset{hugeGGUF, medGGUF}, llama, DefaultModelSelectOptions{
			Snapshot:       snap,
			CapturedAt:     &capAt,
			ActiveServices: running,
		})
		if !sel.Found || sel.Model.Name != medGGUF.Name || sel.Reason != DefaultModelReasonRunnableAfterStop {
			t.Fatalf("expected medium runnable_after_stop model, got %+v", sel)
		}
	})

	t.Run("falls back to smallest model when all exceed hardware", func(t *testing.T) {
		snap := testMac64Snapshot(40)
		bigger := ModelAsset{Name: "01-bigger.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(60 * catalog.GiB))}
		smaller := ModelAsset{Name: "02-smaller.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(46 * catalog.GiB))}
		sel := SelectDefaultModelForEngine([]ModelAsset{bigger, smaller}, llama, DefaultModelSelectOptions{
			Snapshot: snap, CapturedAt: &capAt,
		})
		if !sel.Found || sel.Model.Name != smaller.Name || sel.Reason != DefaultModelReasonFallback {
			t.Fatalf("expected smallest fallback model, got %+v", sel)
		}
	})

	t.Run("cross-engine selection picks engine with runnable model", func(t *testing.T) {
		snap := testMac64Snapshot(20)
		sel := SelectDefaultRunnableModel([]ModelAsset{hugeMLX, smallGGUF}, []EngineAsset{mlx, llama}, DefaultModelSelectOptions{
			PreferredEngine: mlx.Name,
			Snapshot:        snap,
			CapturedAt:      &capAt,
		})
		if !sel.Found || sel.Engine.Name != llama.Name || sel.Model.Name != smallGGUF.Name || sel.Reason != DefaultModelReasonRunnableNow {
			t.Fatalf("expected llama+small runnable pair over preferred mlx+huge, got %+v", sel)
		}
	})
}
