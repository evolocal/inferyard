package pages

import (
	"testing"

	"inferyard/studio/internal/core"
)

func TestReusableStandaloneServiceSupportsBinaryLlamaServer(t *testing.T) {
	ggufModel := core.ModelAsset{Name: "Qwen3-8B.gguf", Path: "/models/Qwen3-8B.gguf", Format: "gguf", Available: true}
	binEng := core.EngineAsset{Name: "llama-prism · b9999", Path: "/ws/engines/llama-prism/llama-server"}
	s := newRegistryState("benchmarks", []core.EngineAsset{binEng}, []core.ModelAsset{ggufModel})
	s.checks.Engines[binEng.Name] = core.EngineEligibility{State: core.EngineCheckEligible, Family: "llama-cpp"}
	s.model, s.engine = ggufModel.Name, binEng.Name

	svc := runningStandaloneSvc("", ggufModel.Name, binEng.Name, "llama-cpp", 8192, 48861)
	svc.Executable, svc.Model, svc.Pid = "llama-server", ggufModel.Path, 5150
	s.managedServices = []core.EngineState{svc}
	if reused, ok := s.reusableStandaloneService(ggufModel.Name, binEng.Name); !ok || reused.Pid != 5150 || reused.Endpoint != "http://127.0.0.1:48861" {
		t.Fatalf("expected binary llama-server standalone service reused, got ok=%v reused=%+v", ok, reused)
	}

	s.managedServices[0].LANAccess = true
	if _, ok := s.reusableStandaloneService(ggufModel.Name, binEng.Name); ok {
		t.Fatal("expected LANAccess=true standalone service to require handoff")
	}
	s.managedServices[0].LANAccess, s.managedServices[0].ContextSize = false, 4096
	if _, ok := s.reusableStandaloneService(ggufModel.Name, binEng.Name); ok {
		t.Fatal("expected context < 8192 standalone service to require handoff")
	}
	s.managedServices[0].ContextSize = 8192

	other := runningStandaloneSvc("other-svc", "other.gguf", binEng.Name, "llama-cpp", 8192, 48862)
	other.Pid = 5151
	s.managedServices = append(s.managedServices, other)
	if _, ok := s.reusableStandaloneService(ggufModel.Name, binEng.Name); ok {
		t.Fatal("expected multi-service active state to trigger handoff")
	}
	if s.guardStandaloneForBenchmark(func() {}) || !s.standalone.benchmarkConfirm {
		t.Fatal("expected guardStandaloneForBenchmark to open confirmation")
	}
}
