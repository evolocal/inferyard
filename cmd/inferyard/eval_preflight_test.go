package main

import (
	"context"
	"path/filepath"
	"testing"

	"inferyard/internal/matrix"
	"inferyard/internal/provisioning"
)

func TestEvalMemoryOverridePropagatesToPlanAndOutput(t *testing.T) {
	ins := evalTestInspect()
	ins.Variants = []provisioning.ModelInspectVariant{evalTestVariant("q4", "wont_fit", true)}
	ins.RecommendedVariant = "q4"

	out := filepath.Join(t.TempDir(), "out")
	var capturedOpts matrix.ExecuteOptions
	var capturedPlan map[string]any
	code, doc, _, _ := runEvalTest(t, []string{"https://huggingface.co/org/repo", "--out", out, "--yes"}, ins, func(d *evalDeps) {
		d.matrixRunFn = func(_ context.Context, o matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error) {
			capturedOpts = o
			plan, err := matrix.LoadPlan(o.PlanPath)
			noErr(t, err)
			capturedPlan = plan
			dir := o.OutDir
			return exitOK, matrix.CommandEnvelope{
				Command: "matrix run", Status: "complete", Completeness: "complete", EvidenceDir: &dir,
				Details: map[string]any{"studio_report": filepath.Join(dir, "report", "studio.json")},
			}, nil
		}
	})
	det := evalDetails(t, doc)
	want(t, code == exitOK && doc["status"] == "completed", "eval yes wont_fit: code=%d doc=%+v", code, doc)
	want(t, det["memory_override"] == true, "expected details.memory_override=true, got %+v", det)
	want(t, capturedOpts.MemoryOverride, "expected matrix ExecuteOptions.MemoryOverride=true")
	want(t, capturedPlan["memory_override"] == true, "expected matrix plan memory_override=true, got %+v", capturedPlan)
}

func TestEvalShortCircuitsRemainingSuitesOnStartupFailure(t *testing.T) {
	for _, failCode := range []string{"engine_oom", "model_preload_failed", "startup_timeout", "engine_start_failed"} {
		t.Run(failCode, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "out")
			var ranSuites []string
			code, doc, _, _ := runEvalTest(
				t,
				[]string{"https://huggingface.co/org/repo", "--out", out, "--yes", "--suite", "zh-core", "--suite", "zh-smoke", "--suite", "zh-os-ops"},
				evalTestInspect(),
				func(d *evalDeps) {
					d.matrixRunFn = func(_ context.Context, o matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error) {
						plan, err := matrix.LoadPlan(o.PlanPath)
						noErr(t, err)
						ranSuites = append(ranSuites, plan["suite"].(string))
						dir := o.OutDir
						return exitIncomplete, matrix.CommandEnvelope{
							Command:      "matrix run",
							Status:       "partial",
							Completeness: "incomplete",
							EvidenceDir:  &dir,
							Limitations:  []string{failCode},
							Details:      map[string]any{"failure_reason": failCode + ": simulated failure"},
						}, nil
					}
				},
			)
			det := evalDetails(t, doc)
			summary := det["summary"].(M)
			suitesMap := summary["suites"].(M)
			want(t, code == exitIncomplete && doc["status"] == "partial", "status: code=%d doc=%+v", code, doc)
			want(t, len(ranSuites) == 1 && ranSuites[0] == "zh-core", "expected only first suite to run, ran=%v", ranSuites)
			want(t, summary["short_circuited"] == true && int(summary["suites_skipped"].(float64)) == 2, "short-circuit summary: %+v", summary)
			want(t, suitesMap["zh-smoke"].(M)["status"] == "skipped" && suitesMap["zh-os-ops"].(M)["status"] == "skipped", "remaining suites should be marked skipped: %+v", suitesMap)
			want(t, len(evalLims(doc)) > 0 && evalLims(doc)[0] == failCode, "expected failure code %s in limitations, got %v", failCode, evalLims(doc))
		})
	}
}

func TestEvalStartupFailureDoesNotSkipSmallerContextSuite(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	var ranSuites []string
	var ranContexts []int
	code, doc, _, _ := runEvalTest(
		t,
		[]string{"https://huggingface.co/org/repo", "--out", out, "--yes", "--suite", "zh-os-ops", "--suite", "zh-smoke", "--suite", "zh-svg-pelican"},
		evalTestInspect(),
		func(d *evalDeps) {
			okFn := d.matrixRunFn
			d.matrixRunFn = func(c context.Context, o matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error) {
				plan, err := matrix.LoadPlan(o.PlanPath)
				noErr(t, err)
				trials, err := matrix.Expand(plan)
				noErr(t, err)
				suiteID := plan["suite"].(string)
				ctxSize := trials[0].ContextSize
				ranSuites = append(ranSuites, suiteID)
				ranContexts = append(ranContexts, ctxSize)
				if ctxSize >= 32768 {
					dir := o.OutDir
					return exitIncomplete, matrix.CommandEnvelope{
						Command: "matrix run", Status: "partial", Completeness: "incomplete",
						EvidenceDir: &dir, Limitations: []string{"engine_oom"},
						Details: map[string]any{"failure_reason": "engine_oom: simulated 32K OOM"},
					}, nil
				}
				return okFn(c, o)
			}
		},
	)
	det := evalDetails(t, doc)
	summary := det["summary"].(M)
	suitesMap := summary["suites"].(M)
	want(t, code == exitIncomplete && doc["status"] == "partial", "status: code=%d doc=%+v", code, doc)
	want(t, len(ranSuites) == 2 && ranSuites[0] == "zh-os-ops" && ranSuites[1] == "zh-smoke", "expected zh-os-ops and zh-smoke to run while zh-svg-pelican (32K) is skipped: suites=%v ctx=%v", ranSuites, ranContexts)
	want(t, suitesMap["zh-smoke"].(M)["status"] == "complete", "zh-smoke (8K) should complete after 32K OOM: %+v", suitesMap["zh-smoke"])
	want(t, suitesMap["zh-svg-pelican"].(M)["status"] == "skipped", "zh-svg-pelican (32K) should be skipped after 32K OOM: %+v", suitesMap["zh-svg-pelican"])
	want(t, summary["short_circuited"] == true && int(summary["suites_skipped"].(float64)) == 1, "short-circuit summary: %+v", summary)
}

func TestRunFlagAcceptsAllowMemoryOverride(t *testing.T) {
	code, stdout, _ := captureStdio(t, func() int {
		return run([]string{"run", "--allow-memory-override"})
	})
	doc := decodeJSONEnv(t, stdout)
	want(t, code == exitBlocked && doc["status"] == "blocked", "missing config should fail with argument error, not unknown flag: code=%d doc=%+v", code, doc)
	det := evalDetails(t, doc)
	want(t, det["reason"] == "one of the arguments --config --rerun-from --plan is required", "unexpected error for --allow-memory-override: %+v", det)
}
