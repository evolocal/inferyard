package pages

import (
	"encoding/json"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const benchPrimaryMemorySnap = `{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M5 Pro","logical_cpus":14,"memory_total_bytes":68719476736,"memory_available_bytes":38654705664,"apple_silicon":true,"unified_memory":true,"gpu":{"vendor":"apple","backend":"metal","devices":[{"name":"Apple M5 Pro","memory_total_bytes":68719476736}]}}}`

func TestServicesBenchmarkPrimaryMemorySummaryParityHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	mod := core.ModelAsset{Name: "Bench-Model-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Bench-Model-Q4_K_M.gguf"}
	s := newLOCA24TestState("services", []core.EngineAsset{eng}, []core.ModelAsset{mod}, benchPrimaryMemorySnap)
	svc := core.EngineState{
		ServiceID: "svc-bench", State: "running", Origin: core.EngineOriginBenchmark,
		Family: "llama-cpp", EngineName: eng.Name, ModelName: mod.Name,
		ContextSize: 8192, Port: 8081, StartedAt: "2026-12-27T04:05:00Z", EstimatedMemoryGB: 1.6,
	}
	s.managedServices, s.engineState = nil, svc
	s.memorySummary = core.ServiceMemoryBudget{Known: true, TotalGB: 64, AvailableGB: 36, UsedGB: 1.6, RemainingGB: 34.4, Enough: true}

	assess := s.servicesLiveMemoryAssessment()
	if assess.Live.ManagedUsedGB != s.memorySummary.UsedGB || assess.Live.LiveFreeGB != s.memorySummary.RemainingGB || assess.Live.AvailableAfterStopGB != s.memorySummary.AvailableGB {
		t.Fatalf("live memory card %+v diverges from top KPI summary %+v", assess.Live, s.memorySummary)
	}

	tt := renderThemed(s.view, 1280, 1400)
	defer tt.Close()
	requireTexts(t, tt,
		tr("services.kpi.memory_used"), tr("services.kpi.memory_available"),
		"1.6", "34.4",
		trf("common.memory_status.bar_live_free_summary", "free", "34.4"),
		trf("common.memory_status.bar_managed_services", "gb", "1.6"),
	)
}

func TestServicesMemorySummaryRefreshesOnEngineStateEvent(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := readyState("services")
	s.device = core.DeviceResponse{Snapshot: json.RawMessage(benchPrimaryMemorySnap)}
	s.engineState = core.EngineState{ServiceID: "svc-bench", State: "running", Origin: core.EngineOriginBenchmark, StartedAt: "2026-12-27T04:05:00Z", EstimatedMemoryGB: 1.6}
	s.memorySummary = core.ServiceMemoryBudget{Known: true, TotalGB: 64, AvailableGB: 36, UsedGB: 0, RemainingGB: 36, Enough: true}
	s.ingestCoreEvent(core.Event{Type: "engine.state", Data: json.RawMessage(`{"engine":{"service_id":"","state":"running","origin":"benchmark"}}`)})
	if s.memorySummary.UsedGB != 1.6 || s.memorySummary.RemainingGB != 34.4 {
		t.Fatalf("engine.state must refresh memorySummary, got %+v", s.memorySummary)
	}
}
