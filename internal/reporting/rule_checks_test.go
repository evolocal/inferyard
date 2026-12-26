package reporting

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/schemas"
	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
	"inferyard/internal/osenv"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

func TestStudioReportRuleChecksAllCategoriesAndSchema(t *testing.T) {
	rawSmoke, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-smoke.json")
	if err != nil {
		t.Fatal(err)
	}
	smokeCtx := scoring.NewContext()
	smokeDoc, err := smokeCtx.PrepareBundleBytes(rawSmoke)
	if err != nil {
		t.Fatal(err)
	}
	policy := asMap(smokeDoc["answer_policy"])
	smokeCases := map[string]map[string]any{}
	for _, c := range asMapSlice(smokeDoc["cases"]) {
		smokeCases[asString(c["case_id"])] = c
	}

	rawOS, err := fs.ReadFile(embedded.BenchmarksFS(), "benchmarks/bundles/zh-os-ops.json")
	if err != nil {
		t.Fatal(err)
	}
	osCtx := scoring.NewContext()
	osDoc, err := osCtx.PrepareBundleBytes(rawOS)
	if err != nil {
		t.Fatal(err)
	}
	win01 := asMapSlice(osDoc["cases"])[0]
	rawInit, _ := json.Marshal(asMap(win01["rules"])["initial_state"])
	var initState osenv.State
	if err := json.Unmarshal(rawInit, &initState); err != nil {
		t.Fatal(err)
	}
	snapBytes, _ := json.Marshal(osenv.EpisodeSnapshot{
		Kind:       osenv.EpisodeSnapshotKind,
		StopReason: "stop",
		Session:    &osenv.SessionFile{CaseID: "win-01", OS: initState.OS, State: &initState, InitialHashes: map[string]string{}},
	})

	scoreInst, err := smokeCtx.Score("smoke-instruction-01", "太短", policy, scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	scoreExt, err := smokeCtx.Score("smoke-extraction-01", `{"room":"305","capacity":"wrong"}`, policy, scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	scoreStruct, err := smokeCtx.Score("smoke-structured-01", `{"name":"周屿","dept":"运维部","seat":null}`, policy, scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	scoreMath, err := smokeCtx.Score("smoke-math-01", "130箱", policy, scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	scoreClass, err := smokeCtx.Score("smoke-classification-01", "账号问题", policy, scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	scoreQA, err := smokeCtx.Score("smoke-qa-01", "三层", policy, scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	scoreOS, err := osCtx.Score("win-01", string(snapBytes), nil, scoring.ScorerVersion, "stop")
	if err != nil {
		t.Fatal(err)
	}
	scoreSVG, err := smokeCtx.Missing("svg", "svg_task_without_quality_score", scoring.ScorerVersion)
	if err != nil {
		t.Fatal(err)
	}
	scoreExtEval := map[string]any{
		"category":       "instruction",
		"scorer_id":      "ext:echo-demo@1.0.0",
		"scorer_version": "ext:echo-demo@1.0.0",
		"quality_state":  "fail",
		"score":          0.0,
		"explanation":    "exact_mismatch",
		"reason":         "Expected 'INFERYARD_OK', got 'WRONG'.",
		"rule_results":   []any{map[string]any{"rule": "exact_match", "required": true, "passed": false}},
	}

	td := &analysis.TrialData{
		SourceRef: map[string]any{"run_id": "rule-checks-run", "path": "/synthetic/rule-checks-run"},
		Run:       map[string]any{"diagnostic": false},
		Config: map[string]any{
			"model":      map[string]any{"display_name": "Test-Model"},
			"conditions": map[string]any{"threads": int64(4), "context_size": int64(4096)},
			"engine":     map[string]any{"adapter": "prism_llama_server_v1", "backend": "cpu", "binary_path": "/bin/llama-server"},
		},
		EnvironmentStart: map[string]any{"cpu_model": "Test CPU", "logical_cpus": int64(8), "memory_total_bytes": int64(16 << 30)},
		Bundle: map[string]any{
			"bundle_id": "multi-cat-test",
			"version":   "1.0.0",
			"cases": []any{
				smokeCases["smoke-instruction-01"],
				smokeCases["smoke-extraction-01"],
				smokeCases["smoke-structured-01"],
				smokeCases["smoke-math-01"],
				smokeCases["smoke-classification-01"],
				smokeCases["smoke-qa-01"],
				win01,
				map[string]any{"case_id": "svg-01", "category": "svg", "prompt": "draw a circle"},
				map[string]any{"case_id": "ext-echo-01", "category": "instruction", "prompt": "say INFERYARD_OK", "reference_answer": "INFERYARD_OK"},
				map[string]any{"case_id": "failed-req-01", "category": "qa", "prompt": "q"},
			},
		},
		Summary: map[string]any{
			"completion_rate": map[string]any{"numerator": int64(9), "denominator": int64(10), "excluded": int64(0)},
			"stop_reason":     "plan_finished",
			"quality":         map[string]any{"Q01": map[string]any{}},
		},
		Requests: []map[string]any{
			{"case_id": "smoke-instruction-01", "category": "instruction", "execution_state": "completed", "content": "太短", "score": scoreInst, "t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000)},
			{"case_id": "smoke-extraction-01", "category": "extraction", "execution_state": "completed", "content": `{"room":"305","capacity":"wrong"}`, "score": scoreExt, "t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000)},
			{"case_id": "smoke-structured-01", "category": "structured", "execution_state": "completed", "content": `{"name":"周屿","dept":"运维部","seat":null}`, "score": scoreStruct, "t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000)},
			{"case_id": "smoke-math-01", "category": "math", "execution_state": "completed", "content": "130箱", "score": scoreMath, "t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000)},
			{"case_id": "smoke-classification-01", "category": "classification", "execution_state": "completed", "content": "账号问题", "score": scoreClass, "t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000)},
			{"case_id": "smoke-qa-01", "category": "qa", "execution_state": "completed", "content": "三层", "score": scoreQA, "t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000)},
			{"case_id": "win-01", "category": "os_windows", "execution_state": "completed", "content": string(snapBytes), "score": scoreOS, "t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000)},
			{"case_id": "svg-01", "category": "svg", "execution_state": "completed", "content": "<svg/>", "score": scoreSVG, "t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000)},
			{"case_id": "ext-echo-01", "category": "instruction", "execution_state": "completed", "content": "WRONG", "score": scoreExtEval, "t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000)},
			{"case_id": "failed-req-01", "category": "qa", "execution_state": "failed", "content": "", "score": nil},
		},
	}

	rep := &StudioReport{SchemaVersion: StudioReportSchemaVersion, Kind: StudioReportKind, Runs: []StudioRun{buildStudioRun(td)}}
	res, raw, err := finalizeStudioReport(context.Background(), rep, nil, nil, "")
	if err != nil {
		t.Fatalf("finalizeStudioReport: %v", err)
	}
	validateStudioSchema(t, raw)

	parsed, err := StudioReportFromMap(res.Document)
	if err != nil {
		t.Fatalf("StudioReportFromMap: %v", err)
	}
	byID := map[string]StudioRequest{}
	for _, r := range parsed.Runs[0].Requests {
		byID[r.CaseID] = r
	}

	for _, cid := range []string{"smoke-instruction-01", "smoke-extraction-01", "smoke-structured-01", "smoke-math-01", "smoke-classification-01", "smoke-qa-01", "win-01", "ext-echo-01"} {
		if len(byID[cid].RuleChecks) == 0 {
			t.Errorf("case %s expected non-empty rule_checks", cid)
		}
	}
	if len(byID["svg-01"].RuleChecks) != 0 {
		t.Errorf("svg not_applicable case must omit rule_checks, got %+v", byID["svg-01"].RuleChecks)
	}
	if len(byID["failed-req-01"].RuleChecks) != 0 {
		t.Errorf("failed unscored case must omit rule_checks, got %+v", byID["failed-req-01"].RuleChecks)
	}
	if got := byID["ext-echo-01"].RuleChecks[0]; got.Passed || !strings.Contains(got.Message, "INFERYARD_OK") {
		t.Errorf("unexpected ext-echo-01 rule check: %+v", got)
	}
	if got := byID["smoke-math-01"].RuleChecks[0]; got.Rule != "numeric_with_unit" || got.Expected != "135箱" || got.Actual != "130" || got.Passed {
		t.Errorf("unexpected smoke-math-01 rule check: %+v", got)
	}
}

func TestStudioReportRuleChecksStoreParityAndSchemaRejectsInvalid(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	runCopy := filepath.Join(tmp, "sealed_copy")
	copyDir(t, filepath.Join("testdata", "sealed_run"), runCopy)

	diskDoc, err := BuildStudioReportContext(ctx, []string{runCopy})
	if err != nil {
		t.Fatalf("BuildStudioReportContext: %v", err)
	}
	diskRep, err := StudioReportFromMap(diskDoc)
	if err != nil {
		t.Fatalf("StudioReportFromMap(disk): %v", err)
	}
	if len(diskRep.Runs[0].Requests[0].RuleChecks) != 1 || diskRep.Runs[0].Requests[0].RuleChecks[0].Rule != "numeric_with_unit" || !diskRep.Runs[0].Requests[0].RuleChecks[0].Passed {
		t.Fatalf("unexpected sealed_run disk rule_checks: %+v", diskRep.Runs[0].Requests[0].RuleChecks)
	}

	td, err := analysis.ReadTrial(runCopy, analysis.ReadTrialOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wdb, err := store.OpenWorkspaceDB(tmp, store.OpenOptions{RootDir: tmp})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wdb.Close() }()
	if _, err := analysis.BackfillTrialToStore(ctx, wdb, td, runCopy, ""); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(runCopy); err != nil {
		t.Fatal(err)
	}
	storeDoc, _, err := BuildStudioReportFromStore(ctx, wdb, []string{runCopy})
	if err != nil {
		t.Fatalf("BuildStudioReportFromStore: %v", err)
	}
	if !evidence.ValuesEqual(asMapSlice(diskDoc["runs"])[0]["requests"], asMapSlice(storeDoc["runs"])[0]["requests"]) {
		t.Fatalf("disk vs store requests (including rule_checks) mismatch:\ndisk:  %#v\nstore: %#v",
			asMapSlice(diskDoc["runs"])[0]["requests"], asMapSlice(storeDoc["runs"])[0]["requests"])
	}

	// Verify schema rejects malformed rule_checks while accepting reports without rule_checks.
	sch, err := schemas.Compile("studio_report")
	if err != nil {
		t.Fatal(err)
	}
	rawDisk, _ := canonicaljson.MarshalCompact(diskDoc)
	for _, tc := range []struct {
		name  string
		patch func(req map[string]any)
	}{
		{"null rule_checks", func(req map[string]any) { req["rule_checks"] = nil }},
		{"empty rule name", func(req map[string]any) { req["rule_checks"] = []any{map[string]any{"rule": "", "label": "L", "passed": true}} }},
		{"missing label", func(req map[string]any) { req["rule_checks"] = []any{map[string]any{"rule": "max_chars", "passed": false}} }},
		{"extra field", func(req map[string]any) { req["rule_checks"] = []any{map[string]any{"rule": "max_chars", "label": "Max", "passed": false, "extra": 1}} }},
	} {
		var doc map[string]any
		_ = json.Unmarshal(rawDisk, &doc)
		req0 := doc["runs"].([]any)[0].(map[string]any)["requests"].([]any)[0].(map[string]any)
		tc.patch(req0)
		if err := sch.Validate(doc); err == nil {
			t.Errorf("schema unexpectedly accepted %s", tc.name)
		}
	}
}
