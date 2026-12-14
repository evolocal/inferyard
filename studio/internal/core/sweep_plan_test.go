package core

import "testing"

func TestPlanSweepExcludesOverBudgetCombos(t *testing.T) {
	const gib = int64(1 << 30)
	s, _, engine := setupMultiServiceTestEnv(t, map[string]int64{"big.gguf": 10 * gib}, appleHWJSON(16, 15))
	plan, apiErr := s.PlanSweep(SweepPlanRequest{
		Base: StandaloneStartRequest{Model: "big.gguf", Engine: engine, ContextSize: 4096},
		Axes: []SweepAxis{{Field: SweepAxisContextSize, Values: []string{"4096", "32768"}}},
	})
	if apiErr != nil || plan.Family != "llama-cpp" || len(plan.Items) != 2 {
		t.Fatalf("plan %+v err %v", plan, apiErr)
	}
	if small := plan.Items[0]; small.Status != SweepItemPending || small.EstimatedGB == nil || *small.EstimatedGB > *small.AvailableGB {
		t.Fatalf("small %+v", small)
	}
	if large := plan.Items[1]; large.Status != SweepItemExcluded || large.Reason != SweepExcludeMemoryExceeded || *large.EstimatedGB <= *large.AvailableGB {
		t.Fatalf("large %+v", large)
	}
	if _, err := s.PlanSweep(SweepPlanRequest{Base: StandaloneStartRequest{Model: "missing", Engine: engine, ContextSize: 4096}}); err == nil || err.Code != "not_found" {
		t.Fatalf("missing model: %v", err)
	}
}
