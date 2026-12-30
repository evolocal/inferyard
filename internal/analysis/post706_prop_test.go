package analysis

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/agentbench"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

func TestPropAgentStatusAndCompletenessTaskFailedExitCode(t *testing.T) {
	statusGen := rapid.OneOf(
		rapid.SampledFrom([]string{
			agentbench.CompletionStatusCompleted,
			agentbench.CompletionStatusTaskFailed,
			agentbench.CompletionStatusCancelled,
			agentbench.CompletionStatusTimeout,
		}),
		rapid.StringMatching(`[a-z_]{1,20}`),
	)
	exitCodeGen := rapid.OneOf(
		rapid.SampledFrom([]int{0, 1, 2, 124, 137, -1}),
		rapid.IntRange(-5, 255),
	)

	rapid.Check(t, func(rt *rapid.T) {
		compStatus := statusGen.Draw(rt, "completionStatus")
		hasExec := rapid.Bool().Draw(rt, "hasExec")
		exitCode := exitCodeGen.Draw(rt, "exitCode")
		total := rapid.IntRange(0, 10).Draw(rt, "total")
		passed := rapid.IntRange(0, total).Draw(rt, "passed")

		var execSummary *agentbench.ExecutionSummary
		if hasExec {
			execSummary = &agentbench.ExecutionSummary{DriverExitCode: exitCode}
		}
		res := &agentbench.Result{
			RunID: "agent-prop-run",
			Metrics: &agentbench.CommunityAgentMetrics{
				CompletionStatus: compStatus,
				ContextTier:      agentbench.Tier128K,
			},
			Verification: &agentbench.VerificationResult{
				Passed:      total > 0 && passed == total,
				PassedCount: passed,
				TotalCount:  total,
			},
			Execution: execSummary,
		}

		rec, sp := buildStoreRecordFromAgentResult(res, "", "batch-prop")
		if rec.Status != sp.Status || rec.Completeness != sp.Completeness {
			rt.Fatalf("record (%s,%s) != sealParams (%s,%s)", rec.Status, rec.Completeness, sp.Status, sp.Completeness)
		}

		wantStatus, wantComp := "failed", "partial"
		switch compStatus {
		case agentbench.CompletionStatusCompleted:
			wantStatus, wantComp = "completed", "complete"
		case agentbench.CompletionStatusTaskFailed:
			if !hasExec || exitCode == 0 {
				wantStatus, wantComp = "completed", "complete"
			}
		case agentbench.CompletionStatusCancelled:
			wantStatus, wantComp = "cancelled", "partial"
		}
		if rec.Status != wantStatus || rec.Completeness != wantComp {
			rt.Fatalf("status=%q hasExec=%v exit=%d => (%q,%q), want (%q,%q)",
				compStatus, hasExec, exitCode, rec.Status, rec.Completeness, wantStatus, wantComp)
		}
		if total > 0 && (rec.PassRate == nil || rec.PassedCases != int64(passed) || rec.TotalCases != int64(total)) {
			rt.Fatalf("pass rate lost for status=%q: passed=%d total=%d rate=%v", compStatus, rec.PassedCases, rec.TotalCases, rec.PassRate)
		}
	})
}

func TestPropStrictFiniteFloatAndPythonMedianRejectNonFinite(t *testing.T) {
	badValGen := rapid.SampledFrom([]any{
		math.NaN(),
		math.Inf(1),
		math.Inf(-1),
		float32(math.NaN()),
		float32(math.Inf(1)),
		float32(math.Inf(-1)),
		json.Number("NaN"),
		json.Number("Inf"),
		json.Number("-Inf"),
		json.Number("1e400"),
		json.Number("not-a-number"),
		"12.34",
		true,
		false,
		nil,
	})
	finiteFloatGen := rapid.OneOf(
		rapid.Float64Range(-1e6, 1e6),
		rapid.SampledFrom([]float64{0, -0.5, 0.5, 1e308, -1e308, 1e-300}),
	)

	rapid.Check(t, func(rt *rapid.T) {
		bad := badValGen.Draw(rt, "bad")
		if f, ok := strictFiniteFloat(bad); ok || f != 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			rt.Fatalf("strictFiniteFloat(%#v) = (%v, %v), want (0, false)", bad, f, ok)
		}
		if f := floatOf(bad); f != 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			rt.Fatalf("floatOf(%#v) = %v, want 0", bad, f)
		}

		goodF := finiteFloatGen.Draw(rt, "goodF")
		if got, ok := strictFiniteFloat(goodF); !ok || got != goodF {
			rt.Fatalf("strictFiniteFloat(%v) = (%v, %v), want (%v, true)", goodF, got, ok, goodF)
		}
		goodI := rapid.Int64Range(-1_000_000, 1_000_000).Draw(rt, "goodI")
		if got, ok := strictFiniteFloat(goodI); !ok || got != float64(goodI) {
			rt.Fatalf("strictFiniteFloat(int64 %d) = (%v, %v)", goodI, got, ok)
		}

		finites := rapid.SliceOfN(finiteFloatGen, 0, 15).Draw(rt, "finites")
		bads := rapid.SliceOfN(badValGen, 0, 8).Draw(rt, "bads")
		mixed := make([]any, 0, len(finites)+len(bads))
		for _, v := range finites {
			mixed = append(mixed, v)
		}
		mixed = append(mixed, bads...)
		perm := rapid.Permutation(mixed).Draw(rt, "mixedPerm")

		got := pythonMedian(perm)
		if len(finites) == 0 {
			if got != nil {
				rt.Fatalf("pythonMedian(all non-finite) = %#v, want nil", got)
			}
			return
		}
		gotF, ok := strictFiniteFloat(got)
		if !ok || math.IsNaN(gotF) || math.IsInf(gotF, 0) {
			rt.Fatalf("pythonMedian returned non-finite %#v for finite subset %v", got, finites)
		}
		sorted := slices.Clone(finites)
		sort.Float64s(sorted)
		mid := len(sorted) / 2
		var want float64
		if len(sorted)%2 == 1 {
			want = sorted[mid]
		} else {
			want = (sorted[mid-1] + sorted[mid]) / 2.0
			if math.IsInf(want, 0) {
				want = sorted[mid-1]/2.0 + sorted[mid]/2.0
			}
		}
		if gotF != want {
			rt.Fatalf("pythonMedian(%v) = %v, want %v", perm, gotF, want)
		}
	})
}

func TestPropReadTrialRejectsCorruptRequestBodies(t *testing.T) {
	fixture := filepath.Join("..", "reporting", "testdata", "sealed_run")
	entries, err := os.ReadDir(fixture)
	if err != nil {
		t.Fatalf("ReadDir fixture: %v", err)
	}
	baseFiles := make(map[string][]byte, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		raw, rErr := os.ReadFile(filepath.Join(fixture, e.Name()))
		if rErr != nil {
			t.Fatalf("ReadFile %s: %v", e.Name(), rErr)
		}
		baseFiles[e.Name()] = raw
	}
	baseRoot := t.TempDir()
	var seq atomic.Int64

	rapid.Check(t, func(rt *rapid.T) {
		dir := filepath.Join(baseRoot, fmt.Sprintf("case-%d", seq.Add(1)))
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			rt.Fatalf("mkdir: %v", mkErr)
		}
		defer func() { _ = os.RemoveAll(dir) }()

		for name, raw := range baseFiles {
			if wErr := os.WriteFile(filepath.Join(dir, name), raw, 0o600); wErr != nil {
				rt.Fatalf("write %s: %v", name, wErr)
			}
		}
		man, rErr := evidence.ReadJSONObject(filepath.Join(dir, "manifest.json"))
		if rErr != nil {
			rt.Fatalf("ReadJSONObject manifest: %v", rErr)
		}
		files := asMap(man["files"])
		writeLog := func(logical string, payload []byte) {
			phys, ok := evidence.HasManifestFile(files, logical)
			if !ok {
				rt.Fatalf("manifest missing %s", logical)
			}
			out := payload
			if strings.HasSuffix(phys, ".gz") {
				var b strings.Builder
				gz := gzip.NewWriter(&b)
				if _, wErr := gz.Write(payload); wErr != nil {
					rt.Fatalf("gzip write: %v", wErr)
				}
				if cErr := gz.Close(); cErr != nil {
					rt.Fatalf("gzip close: %v", cErr)
				}
				out = []byte(b.String())
			}
			if wErr := os.WriteFile(filepath.Join(dir, phys), out, 0o600); wErr != nil {
				rt.Fatalf("write %s: %v", phys, wErr)
			}
			files[phys] = map[string]any{
				"sha256":  evidence.SHA256Bytes(out),
				"bytes":   int64(len(out)),
				"derived": false,
			}
		}

		blanks := strings.Repeat("\n", rapid.IntRange(0, 3).Draw(rt, "blanks"))
		corruptKind := rapid.IntRange(0, 2).Draw(rt, "corruptKind")
		var payload []byte
		switch corruptKind {
		case 0:
			junk := rapid.StringMatching(`[A-Za-z0-9_!@#]{1,24}`).Draw(rt, "junk")
			payload = []byte(blanks + "{" + junk + "\n")
		case 1:
			key := rapid.StringMatching(`[a-z]{2,10}`).Draw(rt, "badKey")
			val := rapid.StringMatching(`[a-z0-9]{1,12}`).Draw(rt, "badVal")
			payload = []byte(blanks + fmt.Sprintf(`{"%s":"%s"}`+"\n", key, val))
		default:
			payload = []byte(blanks + "[]\n")
		}

		writeLog("events.jsonl", nil)
		writeLog("memory.jsonl", nil)
		writeLog("request-bodies.jsonl", payload)
		manRaw, mErr := canonicaljson.MarshalCompact(man)
		if mErr != nil {
			rt.Fatalf("marshal manifest: %v", mErr)
		}
		if wErr := os.WriteFile(filepath.Join(dir, "manifest.json"), manRaw, 0o600); wErr != nil {
			rt.Fatalf("write manifest: %v", wErr)
		}

		if _, err := ReadTrial(dir, ReadTrialOptions{}); !evidence.IsEvidenceCode(err, "invalid_prepared_request") {
			rt.Fatalf("ReadTrial(payload=%q) = %v, want invalid_prepared_request", string(payload), err)
		}
		if res, err := VerifyRun(dir); !evidence.IsEvidenceCode(err, "invalid_prepared_request") || res.Status == "verified" {
			rt.Fatalf("VerifyRun(payload=%q) = (%+v, %v), want invalid_prepared_request", string(payload), res, err)
		}
	})
}

func TestPropDistributionTimingThroughputAndWindowsExtremeInputs(t *testing.T) {
	run := map[string]any{
		"run_id": "run-prop", "trial_id": "t-prop",
		"definition_versions": map[string]any{"measurement": "phase2.v1", "scoring": "phase2.v1", "comparison": "phase2.v1"},
	}
	baseReqs := []map[string]any{{
		"case_id": "m1", "request_id": "r1", "category": "math",
		"execution_state": "completed", "quality_state": "pass",
		"t_send_ns": int64(0), "t_terminal_ns": int64(50_000_000),
		"completion_tokens": int64(20), "token_source": "endpoint.usage", "token_scope": "completion_tokens",
	}}
	nonFiniteGen := rapid.SampledFrom([]float64{math.NaN(), math.Inf(1), math.Inf(-1)})
	badThreshGen := rapid.OneOf(
		rapid.SampledFrom([]any{math.NaN(), math.Inf(1), math.Inf(-1), 0.0, "5000", false}),
		rapid.Float64Range(-1e6, -0.001).AsAny(),
	)

	rapid.Check(t, func(rt *rapid.T) {
		finites := rapid.SliceOfN(rapid.Float64Range(-1e5, 1e5), 0, 25).Draw(rt, "finites")
		bads := rapid.SliceOfN(nonFiniteGen, 1, 6).Draw(rt, "bads")
		baseExcl := rapid.IntRange(0, 5).Draw(rt, "baseExcl")
		combined := append(slices.Clone(finites), bads...)
		perm := rapid.Permutation(combined).Draw(rt, "distPerm")

		dist := Distribution(perm, baseExcl)
		if dist["sample_count"] != len(finites) {
			rt.Fatalf("Distribution sample_count = %v, want %d", dist["sample_count"], len(finites))
		}
		if dist["excluded"] != baseExcl+len(bads) {
			rt.Fatalf("Distribution excluded = %v, want %d", dist["excluded"], baseExcl+len(bads))
		}
		if _, err := canonicaljson.MarshalCompact(dist); err != nil {
			rt.Fatalf("Distribution produced non-JSON-safe output %#v: %v", dist, err)
		}
		if len(finites) == 0 {
			if dist["min"] != nil || dist["p50"] != nil || dist["p95"] != nil || dist["max"] != nil {
				rt.Fatalf("Distribution(all non-finite) must have nil stats: %#v", dist)
			}
		} else {
			minV, okMin := strictFiniteFloat(dist["min"])
			p50V, okP50 := strictFiniteFloat(dist["p50"])
			maxV, okMax := strictFiniteFloat(dist["max"])
			if !okMin || !okP50 || !okMax || minV > p50V || p50V > maxV {
				rt.Fatalf("Distribution ordering/finiteness broken: %#v", dist)
			}
		}

		badBI := map[string]any{"count": rapid.Int64Range(1, 30).Draw(rt, "biCount")}
		switch rapid.IntRange(0, 3).Draw(rt, "biFault") {
		case 0:
			badBI["min_ms"], badBI["p50_ms"], badBI["max_ms"] = math.NaN(), 1.0, 2.0
		case 1:
			badBI["min_ms"], badBI["p50_ms"], badBI["max_ms"] = -1.0, 1.0, 2.0
		case 2:
			badBI["min_ms"], badBI["p50_ms"], badBI["max_ms"] = 10.0, 5.0, 20.0
		default:
			badBI["count"] = int64(25)
			badBI["min_ms"], badBI["p50_ms"], badBI["p95_ms"], badBI["max_ms"] = 1.0, 5.0, 100.0, 20.0
		}
		tm := RequestTiming(map[string]any{
			"t_send_ns": int64(0), "t_terminal_ns": int64(100_000_000),
			"arrival_capture": map[string]any{"streaming": true},
			"block_intervals": badBI,
		})
		l05 := asMap(tm["L05"])
		if l05["reason"] != "invalid_timing" || asMap(l05["distribution"])["sample_count"] != 0 {
			rt.Fatalf("corrupt block_intervals %#v must yield invalid_timing: %#v", badBI, l05)
		}

		t1 := rapid.Int64Range(10, 100_000_000).Draw(rt, "t1")
		t2 := rapid.Int64Range(0, t1-1).Draw(rt, "t2")
		tmArr := RequestTiming(map[string]any{
			"t_send_ns": int64(0), "t_terminal_ns": int64(200_000_000),
			"arrival_capture": map[string]any{"streaming": true},
			"block_arrivals":  []map[string]any{{"monotonic_ns": t1}, {"monotonic_ns": t2}},
		})
		l05Arr := asMap(tmArr["L05"])
		if l05Arr["reason"] != "invalid_timing" || asMap(l05Arr["distribution"])["sample_count"] != 0 {
			rt.Fatalf("non-monotonic block_arrivals (%d -> %d) must yield invalid_timing: %#v", t1, t2, l05Arr)
		}

		badThresh := badThreshGen.Draw(rt, "badThresh")
		items, err := ThroughputObservations(ThroughputInput{
			Run: run, WorkloadID: "w1", Complete: true,
			Thresholds: map[string]any{"e2e_latency_ms_max": badThresh},
		}, baseReqs)
		if err != nil {
			rt.Fatalf("ThroughputObservations unexpected err: %v", err)
		}
		if items[2]["metric_id"] != "N02" || items[2]["value"] != nil || items[2]["missing_reason"] != "invalid_goodput_threshold" {
			rt.Fatalf("ThroughputObservations(thresh=%#v) N02 = %#v, want invalid_goodput_threshold", badThresh, items[2])
		}

		winCase := rapid.IntRange(0, 2).Draw(rt, "winCase")
		var proto map[string]any
		var startNS int64
		switch winCase {
		case 0:
			startNS = rapid.Int64Range(-1_000_000, -1).Draw(rt, "negStart")
			proto = map[string]any{"window_seconds": 1.0, "duration_seconds": 2.0}
		case 1:
			startNS = math.MaxInt64 - rapid.Int64Range(1, 500_000_000).Draw(rt, "nearMax")
			proto = map[string]any{"window_seconds": 1.0, "duration_seconds": 5.0}
		default:
			startNS = rapid.Int64Range(1, 10_000).Draw(rt, "posStart")
			dur := rapid.SampledFrom([]float64{1e12, 1e18, math.Inf(1)}).Draw(rt, "hugeDur")
			proto = map[string]any{"window_seconds": 10.0, "duration_seconds": dur}
		}
		if _, wErr := SummarizeWindows(proto, []string{"c1"}, startNS, nil); !evidence.IsEvidenceCode(wErr, "invalid_duration_window") {
			rt.Fatalf("SummarizeWindows(proto=%#v, start=%d) = %v, want invalid_duration_window", proto, startNS, wErr)
		}
	})
}

func TestPropBackfillTrialToStoreRejectsNonFinitePayloads(t *testing.T) {
	ctx := context.Background()
	wdb, err := store.OpenWorkspaceDB(t.TempDir(), store.OpenOptions{AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	rootDir := t.TempDir()
	var seq atomic.Int64
	poisonGen := rapid.SampledFrom([]any{math.NaN(), math.Inf(1), math.Inf(-1)})
	siteGen := rapid.SampledFrom([]string{
		"bundle", "plan", "config", "env_start", "summary",
		"case_score", "case_timings", "case_block_intervals", "telemetry",
	})

	rapid.Check(t, func(rt *rapid.T) {
		n := seq.Add(1)
		runID := fmt.Sprintf("run-prop-%d", n)
		runPath := filepath.Join(rootDir, runID)
		poison := poisonGen.Draw(rt, "poison")
		site := siteGen.Draw(rt, "site")

		td := &TrialData{
			Root:             runPath,
			ManifestSealed:   true,
			Run:              map[string]any{"run_id": runID, "trial_id": fmt.Sprintf("t-%d", n), "kind": "run"},
			Plan:             map[string]any{},
			Selection:        map[string]any{"case_ids": []string{"c0"}},
			Config:           map[string]any{"engine": map[string]any{"adapter": "e"}, "model": map[string]any{"display_name": "m"}},
			Bundle:           map[string]any{"bundle_id": "b1", "cases": []map[string]any{}},
			EnvironmentStart: map[string]any{"cpu_model": "test"},
			Summary:          map[string]any{"completeness": "complete", "stop_reason": "plan_finished"},
			Requests: []map[string]any{{
				"case_id": "c0", "request_id": "r0", "category": "qa",
				"execution_state": "completed", "quality_state": "pass",
			}},
		}
		switch site {
		case "bundle":
			td.Bundle["bad"] = poison
		case "plan":
			td.Plan["bad"] = poison
		case "config":
			td.Config["bad"] = poison
		case "env_start":
			td.EnvironmentStart["bad"] = poison
		case "summary":
			td.Summary["bad"] = poison
		case "case_score":
			td.Requests[0]["score"] = map[string]any{"bad": poison}
		case "case_timings":
			td.Requests[0]["engine_timings"] = []map[string]any{{"prompt_ms": poison}}
		case "case_block_intervals":
			td.Requests[0]["block_intervals"] = map[string]any{"min_ms": poison}
		case "telemetry":
			td.Samples = []map[string]any{{"metric_name": "cpu_pct", "value": poison}}
		}

		rec, bfErr := BackfillTrialToStore(ctx, wdb, td, runPath, "")
		if bfErr == nil || rec.Sealed {
			rt.Fatalf("BackfillTrialToStore(site=%s, poison=%v) = (sealed=%v, err=%v), want error and unsealed", site, poison, rec.Sealed, bfErr)
		}
		if _, found, gErr := wdb.GetRun(ctx, runID); gErr != nil || found {
			rt.Fatalf("failed backfill(site=%s) persisted run row: found=%v err=%v", site, found, gErr)
		}
	})
}
