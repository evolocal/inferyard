package core

import "testing"

func TestCurrentServiceMemorySummaryIncludesNonStandalonePrimaryEngine(t *testing.T) {
	capAt, startedAfter := "2026-12-27T04:00:00Z", "2026-12-27T04:05:00Z"
	for _, origin := range []string{EngineOriginBenchmark, EngineOriginAgentBench} {
		svc := &Service{}
		st := EngineState{
			ServiceID: "svc-" + origin, State: "running", Origin: origin,
			ModelName: "Bench-Model-Q4_K_M.gguf", EngineName: "llama-cpp",
			StartedAt: startedAfter, EstimatedMemoryGB: 1.6,
		}
		svc.withLock(func() {
			svc.device.Snapshot, svc.device.CapturedAt = testMac64Snapshot(36.9), &capAt
			svc.services = map[string]*engineEntry{primaryEngineServiceKey: {state: st}}
		})
		if managed := svc.ManagedServices(); len(managed) != 0 {
			t.Fatalf("%s: managedServicesLocked must keep excluding non-standalone primary engine, got %+v", origin, managed)
		}
		sum := svc.CurrentServiceMemorySummary()
		if !sum.Known || sum.UsedGB != 1.6 || sum.AvailableGB != 36.9 || sum.RemainingGB != 35.3 {
			t.Fatalf("%s: expected used=1.6 available=36.9 remaining=35.3, got %+v", origin, sum)
		}
		assess := AssessDualLayerMemory(svc.device.Snapshot, &capAt, []EngineState{st}, ModelAsset{}, "", 0, nil, nil, "")
		if sum.UsedGB != assess.Live.ManagedUsedGB || sum.RemainingGB != assess.Live.LiveFreeGB || sum.AvailableGB != assess.Live.AvailableAfterStopGB {
			t.Fatalf("%s: summary %+v diverges from live assessment %+v", origin, sum, assess.Live)
		}
	}
}
