package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/platforms"
	"sync/atomic"
	"testing"
	"time"
)

func TestPrepareSweepAvoidsRedundantPlanCalls(t *testing.T) {
	deviceOut, err := json.Marshal(map[string]any{
		"status":       "inspected",
		"completeness": "complete",
		"details": map[string]any{
			"kind": platforms.PreflightKind,
			"hardware": map[string]any{
				"apple_silicon":          true,
				"memory_total_bytes":     int64(64) << 30,
				"memory_available_bytes": int64(48) << 30,
			},
			"models":                []any{},
			"recommendation":        map[string]any{},
			"platform_capabilities": map[string]any{},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("recent_hardware_and_no_running_services_plans_once", func(t *testing.T) {
		env := newSweepStoreEnv(t, string(deviceOut), 0, 0)
		// Seed a recent hardware snapshot (< 10s old) so captureSweepHardwareRecentOn reuses it.
		fresh := time.Now().UTC().Format(time.RFC3339Nano)
		env.s.mu.Lock()
		env.s.device.CapturedAt = &fresh
		env.s.device.Snapshot = appleHWJSON(64, 48)
		env.s.device.Refreshing = false
		env.s.device.LastError = nil
		env.s.mu.Unlock()
		engines := env.s.registry().engines
		if len(engines) == 0 {
			t.Fatal("expected seeded engine in registry")
		}
		engineName := engines[0].engine.Name

		claim, apiErr := env.s.claimSweepOn("plan-once", LocalNodeID, false)
		mustAPI(t, apiErr)
		defer env.s.abortClaim(claim)

		var planCalls atomic.Int32
		prep := sweepPrep{
			engines: []string{engineName},
			plan: func() (string, []SweepItem, *ApiError) {
				planCalls.Add(1)
				return "llama-cpp", []SweepItem{
					{
						SweepPlanItem: SweepPlanItem{
							Index:   0,
							Status:  SweepItemPending,
							Request: StandaloneStartRequest{Model: "m", Engine: engineName, ContextSize: 4096},
						},
						Round: sweepParamRound,
					},
				}, nil
			},
		}
		rec := SweepRecord{
			ID: "plan-once", NodeID: LocalNodeID, State: SweepStateRunning, CreatedAt: now(),
			Base: StandaloneStartRequest{Model: "m", Engine: engineName, ContextSize: 4096},
		}
		if _, apiErr := env.s.prepareSweep(context.Background(), claim, &rec, prep, false, nil); apiErr != nil {
			t.Fatalf("prepareSweep: %v", apiErr)
		}
		if got := planCalls.Load(); got != 1 {
			t.Fatalf("prep.plan() calls = %d, want 1", got)
		}
	})

	t.Run("stale_hardware_refreshes_and_replans_once", func(t *testing.T) {
		env := newSweepStoreEnv(t, string(deviceOut), 0, 0)
		engines := env.s.registry().engines
		if len(engines) == 0 {
			t.Fatal("expected seeded engine in registry")
		}
		engineName := engines[0].engine.Name

		// Make the cached device snapshot stale (> 10s) so captureSweepHardwareRecentOn refreshes it.
		old := time.Now().Add(-30 * time.Second).UTC().Format(time.RFC3339Nano)
		env.s.mu.Lock()
		env.s.device.CapturedAt = &old
		env.s.device.Snapshot = appleHWJSON(64, 48)
		env.s.device.Refreshing = false
		env.s.device.LastError = nil
		env.s.mu.Unlock()

		claim, apiErr := env.s.claimSweepOn("plan-refresh", LocalNodeID, false)
		mustAPI(t, apiErr)
		defer env.s.abortClaim(claim)

		var planCalls atomic.Int32
		prep := sweepPrep{
			engines: []string{engineName},
			plan: func() (string, []SweepItem, *ApiError) {
				planCalls.Add(1)
				return "llama-cpp", []SweepItem{
					{
						SweepPlanItem: SweepPlanItem{
							Index:   0,
							Status:  SweepItemPending,
							Request: StandaloneStartRequest{Model: "m", Engine: engineName, ContextSize: 4096},
						},
						Round: sweepParamRound,
					},
				}, nil
			},
		}
		rec := SweepRecord{
			ID: "plan-refresh", NodeID: LocalNodeID, State: SweepStateRunning, CreatedAt: now(),
			Base: StandaloneStartRequest{Model: "m", Engine: engineName, ContextSize: 4096},
		}
		if _, apiErr := env.s.prepareSweep(context.Background(), claim, &rec, prep, false, nil); apiErr != nil {
			t.Fatalf("prepareSweep: %v", apiErr)
		}
		if got := planCalls.Load(); got != 2 {
			t.Fatalf("prep.plan() calls when hardware refreshed = %d, want 2 (not 3)", got)
		}
	})
}
