package pages

import (
	"testing"

	"inferyard/studio/internal/core"
)

func TestLocalStandaloneServicesUsesBoundLocalRuntimeSlice(t *testing.T) {
	s := readyState("services")
	s.managedServices = []core.EngineState{{
		ServiceID: "svc-fallback",
		Origin:    core.EngineOriginStandalone,
		State:     "running",
	}}
	if got := s.localStandaloneServices(); len(got) != 1 || got[0].ServiceID != "svc-fallback" {
		t.Fatalf("unbound localStandaloneServices mismatch: %+v", got)
	}

	svc, _ := newTestService(t, core.UserSettings{})
	s.bindNodeReadAPI(svc)
	s.managedServices = nil
	gen := s.runtimeRead.guard.Switch(core.LocalNodeID)
	s.runtimeRead.guard.CommitSnapshot(core.LocalNodeID, gen, core.NodeRuntimeSlice{
		NodeID: core.LocalNodeID,
		Online: true,
		Services: []core.EngineState{
			{ServiceID: "svc-daemon", Origin: core.EngineOriginStandalone, State: "running"},
			{ServiceID: "svc-bench", Origin: core.EngineOriginBenchmark, State: "running"},
		},
	}, 1)

	got := s.localStandaloneServices()
	if len(got) != 1 || got[0].ServiceID != "svc-daemon" {
		t.Fatalf("bound localStandaloneServices missed daemon standalone service: %+v", got)
	}
}
