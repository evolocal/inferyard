package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeSweepQualityReport(t *testing.T, dir, runID string, complete bool) {
	t.Helper()
	writeMutatedStudioReport(t, dir, func(_, run map[string]any) {
		run["source"].(map[string]any)["run_id"] = runID
		q := run["dashboard"].(map[string]any)["quality"].(map[string]any)
		q["complete"] = complete
		if complete {
			q["reason"] = nil
		}
	})
}

func assertServiceStillRunning(t *testing.T, s *Service, id, msg string) {
	t.Helper()
	s.mu.Lock()
	ok := s.services[id] != nil && s.services[id].state.State == "running"
	s.mu.Unlock()
	if !ok {
		t.Fatal(msg)
	}
}

func TestSweepContinuePreflightPresetSafetyAndLegacyQualityBackfill(t *testing.T) {
	env := newSweepStoreEnv(t, "", 1, 0)
	env.s.sweepTarget = &localSweepTarget{s: env.s}
	intRec := sweepRunnerRecord("preflight-miss", 4096)
	intRec.State, intRec.Items[0].Status = SweepStateInterrupted, SweepItemPending
	mustAPI(t, env.s.saveSweep(&intRec))
	addTestRunningService(t, env.s, "live-svc", nil)
	if _, err := env.s.ContinueSweep(context.Background(), "preflight-miss", true, "live-svc"); err == nil {
		t.Fatal("ContinueSweep succeeded when model/engine was missing")
	}
	assertServiceStillRunning(t, env.s, "live-svc", "ContinueSweep stopped live-svc despite preflight failure")

	presetPath := filepath.Join(env.ws, "service-presets.json")
	const corruptBody = "{corrupt-json"
	mustWriteFile(t, presetPath, []byte(corruptBody), 0o600)
	preset := ServicePreset{NodeID: LocalNodeID, PresetName: "best-1", Model: "m", Engine: "llama.cpp", ContextSize: 4096}
	if env.s.SaveNodeServicePresetChecked(LocalNodeID, preset, false) == nil {
		t.Fatal("corrupt presets file was overwritten instead of failing")
	}
	if raw, err := os.ReadFile(presetPath); err != nil || string(raw) != corruptBody {
		t.Fatalf("corrupt presets file modified: err=%v body=%q", err, string(raw))
	}
	must(t, os.Remove(presetPath))
	must(t, env.s.SaveNodeServicePresetChecked(LocalNodeID, preset, false))
	var dupErr *ApiError
	if err := env.s.SaveNodeServicePresetChecked(LocalNodeID, preset, false); !errors.As(err, &dupErr) || dupErr.Code != "conflict" || dupErr.Details["reason"] != "preset_exists" {
		t.Fatalf("duplicate without overwrite expected preset_exists conflict, got %v", err)
	}
	must(t, env.s.SaveNodeServicePresetChecked(LocalNodeID, preset, true))

	repCompleteDir, repPartialDir := filepath.Join(env.ws, "reports", "rep-complete"), filepath.Join(env.ws, "reports", "rep-partial")
	writeSweepQualityReport(t, repCompleteDir, "r1", true)
	writeSweepQualityReport(t, repPartialDir, "r2", false)
	legacy := sweepRunnerRecord("legacy-quality", 4096)
	legacy.State = SweepStateCompleted
	legacy.Items = []SweepItem{
		{SweepPlanItem: SweepPlanItem{Index: 0, Request: legacy.Items[0].Request, Status: SweepItemDone}, RunID: "r1", ReportPath: repCompleteDir, Metrics: &ReportCompareMetrics{Passed: ptr(int64(9)), Valid: ptr(int64(10)), Rate: ptr(0.9)}},
		{SweepPlanItem: SweepPlanItem{Index: 1, Values: map[RunParamField]string{RunParamFlashAttn: "off"}, Request: legacy.Items[0].Request, Status: SweepItemDone}, RunID: "r2", ReportPath: repPartialDir, Metrics: &ReportCompareMetrics{Passed: ptr(int64(4)), Valid: ptr(int64(6)), Rate: ptr(0.66)}},
	}
	mustAPI(t, env.s.saveSweep(&legacy))
	loaded, apiErr := env.s.LoadSweep("legacy-quality")
	mustAPI(t, apiErr)
	if loaded.Items[0].Metrics.QualityComplete == nil || !*loaded.Items[0].Metrics.QualityComplete || loaded.Items[0].Metrics.Rate == nil {
		t.Fatalf("complete legacy item not backfilled: %+v", loaded.Items[0].Metrics)
	}
	if loaded.Items[1].Metrics.QualityComplete == nil || *loaded.Items[1].Metrics.QualityComplete || loaded.Items[1].Metrics.Rate != nil {
		t.Fatalf("partial legacy item not downgraded: %+v", loaded.Items[1].Metrics)
	}
}
