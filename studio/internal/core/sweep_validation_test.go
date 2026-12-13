package core

import (
	"context"
	"slices"
	"testing"
)

func TestSweepStartRejectsUnconfirmedRunningServices(t *testing.T) {
	env := newSweepStoreEnv(t, "", 1, 0)
	addTestRunningService(t, env.s, "svc-a", nil)
	addTestRunningService(t, env.s, "svc-b", nil)
	for _, confirmed := range [][]string{{"svc-a"}, {}, nil} {
		_, err := env.s.StartSweep(context.Background(), SweepStartRequest{
			Base:                StandaloneStartRequest{Model: "m", Engine: "e", ContextSize: 4096},
			Axes:                []SweepAxis{{Field: RunParamFlashAttn, Values: []string{"on"}}},
			StopRunningServices: true, ConfirmedStopServices: confirmed,
		})
		if err == nil || err.Code != "conflict" || err.Details["reason"] != "sweep_services_running" || !slices.Equal(err.Details["services"].([]string), []string{"svc-a", "svc-b"}) {
			t.Fatalf("confirmed=%v: expected sweep_services_running [svc-a svc-b], got %v", confirmed, err)
		}
	}
	assertServiceStillRunning(t, env.s, "svc-a", "svc-a stopped")
	assertServiceStillRunning(t, env.s, "svc-b", "svc-b stopped")
	if env.s.ActiveSweepID() != "" {
		t.Fatalf("lock leaked: active=%q", env.s.ActiveSweepID())
	}
}
