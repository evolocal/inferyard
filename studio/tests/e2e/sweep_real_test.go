package e2e

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
)

func setupLocalNodeFakeWorkspace(t *testing.T, modelFiles []string) (*Env, *core.Service, string, []string) {
	t.Helper()
	cli := ResolveCLI(t)
	env := NewEnv(t, cli)
	// Fake-engine Sweep E2E runs 120 zero-latency zh-core requests in ~3s in-process; on
	// shared low-core CI VMs without power/cpufreq policy (e.g. 3-vCPU macos-15), the test
	// harness itself plus VM daemons can cross 50% host CPU and pause every item. Strip only
	// host external-CPU load while keeping real external-cpu sealing, port interference,
	// swap, thermal, and environment assessment active.
	env.Options.SweepNoiseAssessor = func(sig tuning.NoiseSignals) tuning.NoiseAssessment {
		sig.ExternalCPUMaxPct = nil
		return tuning.AssessNoise(sig)
	}
	ctx := context.Background()

	if out, err := env.Command(cli, "init", "--out", env.Workspace).CombinedOutput(); err != nil {
		t.Fatalf("inferyard init failed: %v\n%s", err, string(out))
	}
	if err := os.MkdirAll(env.Models, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, fname := range modelFiles {
		name := strings.TrimSuffix(fname, filepath.Ext(fname))
		if err := os.WriteFile(filepath.Join(env.Models, fname), fakeGGUFNamed(name, 65536), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	engBin := filepath.Join(env.Workspace, "engines", "fake-llama", llamaServerBinaryName())
	stageFakeEngineBinary(t, engBin, "node")

	svc := newTestService(t, env, 20*time.Second, true)
	updateSettings(t, svc, map[string]any{"workspace_root": env.Workspace})
	if _, apiErr := svc.InitAndRegisterLocalEngine(ctx, core.InitLocalEngineRequest{
		Family: "llama-cpp", Executable: engBin,
	}); apiErr != nil {
		t.Fatalf("InitAndRegisterLocalEngine: %+v", apiErr)
	}
	_ = svc.RefreshAssets()

	var engineName string
	discovered := make([]string, len(modelFiles))
	waitUntil(t, 30*time.Second, 100*time.Millisecond, "assets not discovered in time", func() bool {
		reg := svc.Registry()
		if reg.Refreshing {
			return false
		}
		for _, eng := range reg.Engines {
			if eng.Kind == "local_installation" {
				engineName = eng.Name
				break
			}
		}
		if engineName == "" && len(reg.Engines) > 0 {
			engineName = reg.Engines[0].Name
		}
		matched := 0
		for i, fname := range modelFiles {
			for _, m := range reg.Models {
				if m.Available && (m.Name == fname || filepath.Base(m.Path) == fname) {
					discovered[i] = m.Name
					matched++
					break
				}
			}
		}
		if engineName == "" || matched != len(modelFiles) {
			return false
		}
		for i, eng := range reg.Engines {
			if eng.Kind != "local_installation" {
				continue
			}
			for j := 0; j < i; j++ {
				if reg.Engines[j].Kind == "legacy_binary" {
					t.Fatalf("bare binary %q sorted ahead of local_installation %q: %+v", reg.Engines[j].Name, eng.Name, reg.Engines)
				}
			}
		}
		return true
	})
	return env, svc, engineName, discovered
}

func waitSweepTerminal(t *testing.T, svc *core.Service, sweepID string, timeout time.Duration) core.SweepRecord {
	t.Helper()
	var rec core.SweepRecord
	waitUntil(t, timeout, 150*time.Millisecond, "sweep "+sweepID+" terminal", func() bool {
		var apiErr *core.ApiError
		rec, apiErr = svc.LoadSweep(sweepID)
		if apiErr != nil {
			t.Fatalf("LoadSweep(%s): %+v", sweepID, apiErr)
		}
		return rec.State != core.SweepStateRunning
	})
	return rec
}

func TestSweepRealLifecycleComboAndCrashResume(t *testing.T) {
	// Keep local-node Sweep E2E and its subtests serial: local Sweep ranking runs
	// real host external_cpu noise gating, and concurrent real-CLI E2E tests on
	// Linux cloud VMs without cpufreq (unstable environment) can spike external
	// CPU >= 50% and classify every completed item as NoisePaused/unranked.
	t.Run("GridAndCrashResume", func(t *testing.T) {
		runSweepGridAndCrashResume(t)
	})
	t.Run("ComboFunnel", func(t *testing.T) {
		runSweepComboFunnel(t, core.ReasoningModeOn)
	})
	t.Run("ComboWithoutThinking", func(t *testing.T) {
		runSweepComboFunnel(t, core.ReasoningModeOff)
	})
}

func runSweepGridAndCrashResume(t *testing.T) {
	env, svc, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Fake-Alpha.gguf"})
	ctx := context.Background()

	gridReq := core.SweepStartRequest{
		Base: core.StandaloneStartRequest{Model: models[0], Engine: engineName, ContextSize: 4096},
		Axes: []core.SweepAxis{
			{Field: core.RunParamFlashAttn, Values: []string{"on", "off"}},
			{Field: core.RunParamKVCacheType, Values: []string{"f16", "q8_0"}},
		},
		ReasoningMode: core.ReasoningModeOn,
		SpeedFloorTPS: 10,
	}
	plan, apiErr := svc.PlanSweep(core.SweepPlanRequest{Base: gridReq.Base, Axes: gridReq.Axes})
	if apiErr != nil || len(plan.Items) != 4 {
		t.Fatalf("PlanSweep: items=%d err=%+v", len(plan.Items), apiErr)
	}
	started, apiErr := svc.StartSweep(ctx, gridReq)
	if apiErr != nil {
		t.Fatalf("StartSweep grid: %+v", apiErr)
	}
	final := waitSweepTerminal(t, svc, started.ID, 3*time.Minute)
	if final.State != core.SweepStateCompleted {
		t.Fatalf("grid sweep state = %s, want completed; items=%+v", final.State, final.Items)
	}
	doneCount, excludedInvalid := 0, 0
	for _, it := range final.Items {
		if it.Values[core.RunParamFlashAttn] == "off" && it.Values[core.RunParamKVCacheType] == "q8_0" {
			if it.Status != core.SweepItemExcluded || it.Reason != core.SweepExcludeInvalidCombo {
				t.Fatalf("expected off+q8_0 excluded as invalid_combo, got %+v", it)
			}
			excludedInvalid++
			continue
		}
		if it.Status != core.SweepItemDone || it.RunID == "" || it.ReportPath == "" || it.Metrics == nil {
			t.Fatalf("expected runnable item done with metrics & report, got %+v err=%#v", it, it.Error)
		}
		if _, err := os.Stat(filepath.Join(it.ReportPath, "studio.json")); err != nil {
			t.Fatalf("missing studio.json for item %d: %v", it.Index, err)
		}
		doneCount++
	}
	if doneCount != 3 || excludedInvalid != 1 {
		t.Fatalf("grid counts: done=%d excludedInvalid=%d", doneCount, excludedInvalid)
	}
	if final.Recommendation == nil || final.Recommendation.Index == nil {
		t.Fatalf("expected sweep recommendation, got %+v (items=%+v)", final.Recommendation, final.Items)
	}

	winner := final.Items[*final.Recommendation.Index]
	preset := core.ServicePreset{
		PresetName: "sweep-winner", Model: winner.Request.Model, Engine: winner.Request.Engine,
		ContextSize: winner.Request.ContextSize, ExtraArgs: winner.Request.ExtraArgs,
	}
	if err := svc.SaveNodeServicePresetChecked(core.LocalNodeID, preset, false); err != nil {
		t.Fatalf("SaveNodeServicePresetChecked initial: %v", err)
	}
	if err := svc.SaveNodeServicePresetChecked(core.LocalNodeID, preset, false); err == nil {
		t.Fatal("expected duplicate preset save without allowOverwrite to fail")
	}

	resumed := final
	resumed.ID, resumed.State, resumed.Recommendation = "sweep-crash-resume-e2e", core.SweepStateInterrupted, nil
	origItem0RunID := resumed.Items[0].RunID
	resumed.Items[1] = core.SweepItem{
		Index: resumed.Items[1].Index, Values: resumed.Items[1].Values,
		Request: resumed.Items[1].Request, Status: core.SweepItemPending,
	}
	resumeDir := filepath.Join(env.Workspace, "sweeps", resumed.ID)
	if err := os.MkdirAll(resumeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, filepath.Join(resumeDir, "sweep.json"), resumed)

	shut1, cancel1 := context.WithTimeout(ctx, 15*time.Second)
	_ = svc.Shutdown(shut1)
	cancel1()

	svc2 := newTestService(t, env, 20*time.Second, true)
	_ = svc2.RefreshAssets()
	waitUntil(t, 20*time.Second, 100*time.Millisecond, "registry did not populate", func() bool {
		reg := svc2.Registry()
		return !reg.Refreshing && len(reg.Engines) > 0 && len(reg.Models) > 0
	})

	if _, apiErr := svc2.ContinueSweep(ctx, resumed.ID, false); apiErr != nil {
		t.Fatalf("ContinueSweep: %+v", apiErr)
	}
	afterResume := waitSweepTerminal(t, svc2, resumed.ID, 3*time.Minute)
	if afterResume.State != core.SweepStateCompleted {
		t.Fatalf("resumed sweep state = %s, want completed; items=%+v", afterResume.State, afterResume.Items)
	}
	if afterResume.Items[0].RunID != origItem0RunID {
		t.Fatalf("ContinueSweep re-ran already-done item 0: got %q, want %q", afterResume.Items[0].RunID, origItem0RunID)
	}
	if afterResume.Items[1].Status != core.SweepItemDone || afterResume.Items[1].RunID == "" {
		t.Fatalf("ContinueSweep did not complete pending item 1: %+v", afterResume.Items[1])
	}
}

func runSweepComboFunnel(t *testing.T, mode string) {
	_, svc, engineName, models := setupLocalNodeFakeWorkspace(t, []string{"Fake-Alpha.gguf", "Fake-Beta.gguf"})
	ctx := context.Background()

	comboStart, apiErr := svc.StartSweep(ctx, core.SweepStartRequest{
		Combo: &core.SweepComboRequest{
			Engines: []string{engineName}, Models: models, ContextSize: 4096, PromoteK: 1,
			Round2Axes: []core.SweepFamilyAxes{{
				Family: "llama-cpp",
				Axes:   []core.SweepAxis{{Field: core.RunParamFlashAttn, Values: []string{"on", "off"}}},
			}},
		},
		ReasoningMode: mode,
		SpeedFloorTPS: 10,
	})
	if apiErr != nil {
		t.Fatalf("StartSweep combo: %+v", apiErr)
	}
	comboFinal := waitSweepTerminal(t, svc, comboStart.ID, 6*time.Minute)
	if comboFinal.State != core.SweepStateCompleted || comboFinal.Combo == nil || comboFinal.ReasoningMode != mode {
		t.Fatalf("unexpected combo sweep result: state=%s combo=%+v items=%+v", comboFinal.State, comboFinal.Combo, comboFinal.Items)
	}
	r1Done, r2Done := 0, 0
	for _, it := range comboFinal.Items {
		if it.Status != core.SweepItemDone || it.Metrics == nil || it.ReportPath == "" {
			t.Fatalf("expected a completed combo item with a report, got %+v", it)
		}
		if it.Round == 1 {
			r1Done++
		} else if it.Round == 2 && it.Parent != nil {
			r2Done++
		}
	}
	if mode == core.ReasoningModeOff {
		if r1Done != 2 || r2Done != 0 || len(comboFinal.Combo.Promoted) != 0 || comboFinal.Recommendation != nil {
			t.Fatalf("thinking off should only measure the two selected pairs: %+v", comboFinal)
		}
		return
	}
	if r1Done != 2 || r2Done != 2 || len(comboFinal.Combo.Promoted) != 1 {
		t.Fatalf("unexpected combo rounds: r1=%d r2=%d promoted=%v (items=%+v)", r1Done, r2Done, comboFinal.Combo.Promoted, comboFinal.Items)
	}
	if comboFinal.Recommendation == nil || comboFinal.Recommendation.Index == nil {
		t.Fatalf("expected combo recommendation, got %+v (items=%+v)", comboFinal.Recommendation, comboFinal.Items)
	}
}

func TestRemoteNodeSweepLifecycle(t *testing.T) {
	allowParallel(t)
	ctx := context.Background()
	re := startPairedLoopbackNode(t, "Unified-UX-Node")
	svc, nodeID, agentOut := re.svc, re.nodeID, re.agentOut

	stageRemoteFakeModel(t, re.stateDir, "Remote-Sweep.gguf", DisplayName, 65536)
	stageRemoteFakeEngine(t, re.stateDir, "llama-cpp-b9000", "b9000",
		"https://github.com/ggml-org/llama.cpp/releases/download/b9000/llama.tar.gz")
	if _, apiErr := svc.RefreshNodeAssets(ctx, nodeID); apiErr != nil {
		t.Fatalf("RefreshNodeAssets: %+v\nagent:\n%s", apiErr, agentOut.String())
	}

	started, apiErr := svc.StartSweep(ctx, core.SweepStartRequest{
		NodeID:        nodeID,
		Base:          core.StandaloneStartRequest{Model: DisplayName, Engine: "llama-cpp · b9000", ContextSize: 4096},
		Axes:          []core.SweepAxis{{Field: core.RunParamFlashAttn, Values: []string{"on"}}},
		ReasoningMode: core.ReasoningModeOn,
		SpeedFloorTPS: 10,
	})
	if apiErr != nil {
		t.Fatalf("StartSweep remote: %+v\nagent:\n%s", apiErr, agentOut.String())
	}
	final := waitSweepTerminal(t, svc, started.ID, 3*time.Minute)
	if final.State != core.SweepStateCompleted || len(final.Items) != 1 || final.Items[0].Status != core.SweepItemDone {
		t.Fatalf("remote sweep unexpected result: state=%s items=%+v\nagent:\n%s", final.State, final.Items, agentOut.String())
	}
	if final.Recommendation == nil || final.Recommendation.Index == nil {
		t.Fatalf("expected remote sweep recommendation, got %+v", final.Recommendation)
	}
	synced := waitAutoSyncedRemoteReport(t, svc, nodeID, agentOut)
	if !synced.IsRemote || !synced.VerifiedFromRaw {
		t.Fatalf("expected VerifiedFromRaw remote report after remote sweep, got %+v", synced)
	}
}
