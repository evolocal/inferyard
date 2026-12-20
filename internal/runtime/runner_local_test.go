package runtime

import (
	"context"
	"sync/atomic"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

func TestRunnerLocalEngineLlamaCppParityAndSingleInitialGuard(t *testing.T) {
	var prepareStarted atomic.Bool
	var prePrepareGuards atomic.Int32

	env := setupLocalLlamaTestEnv(t, localLlamaOpts{
		onRequest: func() { prepareStarted.Store(true) },
	})
	opts := env.runOpts()
	opts.GuardFn = func(context.Context, map[string]any, []config.FileIdentity) error {
		if !prepareStarted.Load() {
			prePrepareGuards.Add(1)
		}
		return nil
	}

	res := ExecuteSingleRun(context.Background(), opts)
	if res.ExitCode != 0 || res.Status != "finished" || res.Completeness != "complete" {
		t.Fatalf("local_openai_v1 run failed: %+v", res)
	}
	if got := prePrepareGuards.Load(); got != 1 {
		t.Fatalf("guard calls before PrepareService = %d, want 1", got)
	}

	ev, err := evidence.LoadTrialEvidence(*res.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range [][2]string{
		{"engine_capabilities", "pre_idle"},
		{"safety_policy", "prepare"},
		{"block_intervals_summary", "finalizing"},
	} {
		if obs, err := ev.Observation(spec[0], spec[1], ""); err != nil || obs == nil {
			t.Fatalf("%s(%s) missing: err=%v", spec[0], spec[1], err)
		}
	}
	events, _, err := ev.Events()
	if err != nil {
		t.Fatalf("ev.Events: %v", err)
	}
	for _, e := range events {
		switch e["event_type"] {
		case "native_wire", "lab_wire", "block_arrived", "content", "reasoning":
			t.Fatalf("local_openai_v1 cold events.jsonl must not contain %v", e["event_type"])
		}
	}
	verifyRunDir(t, *res.EvidenceDir, true)
}

func TestLocalLlamaSkipsBackToBackSamePhaseIdlePoll(t *testing.T) {
	var metricsPolls atomic.Int32
	cases := []any{
		map[string]any{"case_id": "math-01", "category": "math", "prompt": "计算1+1米", "reference_answer": "2米", "rules": map[string]any{"expected": 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0}},
		map[string]any{"case_id": "math-02", "category": "math", "prompt": "计算2+0米", "reference_answer": "2米", "rules": map[string]any{"expected": 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0}},
		map[string]any{"case_id": "math-03", "category": "math", "prompt": "计算0+2米", "reference_answer": "2米", "rules": map[string]any{"expected": 2, "unit": "米", "absolute_tolerance": 0, "relative_tolerance": 0}},
	}
	env := setupLocalLlamaTestEnv(t, localLlamaOpts{
		bundleID:    "local-idle-skip-v3",
		cases:       cases,
		warmupCount: 2,
		onMetrics:   func() { metricsPolls.Add(1) },
	})

	res := ExecuteSingleRun(context.Background(), env.runOpts())
	if res.ExitCode != 0 || res.EvidenceDir == nil {
		t.Fatalf("ExecuteSingleRun failed: %+v", res)
	}
	trialEv, err := evidence.LoadTrialEvidence(*res.EvidenceDir, evidence.LoadOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("LoadTrialEvidence: %v", err)
	}
	events, _, err := trialEv.Events()
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	if _, err := evidence.VerifyLocalQueueEvents(trialEv, env.cfgDoc, events); err != nil {
		t.Fatalf("VerifyLocalQueueEvents failed after idle poll reuse: %v", err)
	}
	verifyRunDir(t, *res.EvidenceDir, true)

	var preObs, postObs int
	for _, ev := range events {
		if asString(ev["event_type"]) == "native_observed" {
			if ev["request_id"] == nil {
				preObs++
			} else {
				postObs++
			}
		}
	}
	// 1 PrepareService + 1 warmup phase entry + 1 formal phase entry = 3 pre; 2 warmup + 3 formal = 5 post.
	if preObs != 3 || postObs != 5 {
		t.Fatalf("native_observed counts: pre=%d post=%d (metricsPolls=%d), want pre=3 post=5", preObs, postObs, metricsPolls.Load())
	}
}
