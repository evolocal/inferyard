package core

import (
	"context"
	"testing"
)

func TestSweepLockBlocksOutsideStartsAndStops(t *testing.T) {
	env := newSweepStoreEnv(t, "", 1, 0)
	claim, apiErr := env.s.claimSweepOn("hold", LocalNodeID, false)
	mustAPI(t, apiErr)
	defer env.s.abortClaim(claim)
	ctx := context.Background()
	blocked := map[string]*ApiError{
		"StopActiveServicesAndWait": env.s.StopActiveServicesAndWait(ctx),
		"StopManagedServiceAndWait": env.s.StopManagedServiceAndWait(ctx, "svc"),
		"StopPrimaryEngineAndWait":  env.s.StopPrimaryEngineAndWait(ctx),
		"stopEngineForHandoff":      env.s.stopEngineForHandoff(ctx),
	}
	_, blocked["StopEngine"] = env.s.StopEngine()
	_, blocked["StopManagedService"] = env.s.StopManagedService("svc")
	_, blocked["startFromStartup"] = env.s.startFromStartup(Startup{}, EngineOriginBenchmark, "candidate")
	for name, err := range blocked {
		if err == nil || err.Details["reason"] != "sweep_active" {
			t.Errorf("%s during sweep: %v", name, err)
		}
	}
	mustAPI(t, env.s.stopActiveServicesAndWait(ctx, "hold"))
}

func TestStartSweepKeepsServicesWhenNothingFits(t *testing.T) {
	const gib = int64(1 << 30)
	s, _, engine := setupMultiServiceTestEnv(t, map[string]int64{"tiny.gguf": 4, "big.gguf": 20 * gib}, appleHWJSON(8, 7))
	svc, apiErr := s.StartStandalone(context.Background(), StandaloneStartRequest{Model: "tiny.gguf", Engine: engine, ContextSize: 4096})
	mustAPI(t, apiErr)
	waitManagedServiceState(t, s, svc.ServiceID, "running")
	if _, err := s.StartSweep(context.Background(), SweepStartRequest{
		Base: StandaloneStartRequest{Model: "big.gguf", Engine: engine, ContextSize: 4096},
		Axes: []SweepAxis{{Field: RunParamThreads, Values: []string{"4"}}}, StopRunningServices: true, ConfirmedStopServices: []string{svc.ServiceID},
	}); err == nil || err.Code != "sweep_nothing_to_run" {
		t.Fatalf("oversized sweep: %v", err)
	}
	if st, ok := s.ManagedService(svc.ServiceID); !ok || st.State != "running" {
		t.Fatalf("service stopped for sweep that could not run: %+v", st)
	}
}
