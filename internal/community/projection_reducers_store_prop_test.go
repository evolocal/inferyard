package community

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/contracts/timing"
	"inferyard/internal/store"
	"pgregory.net/rapid"
)

// TestPropProjectionEventReducersRejectNonFiniteNegativeAndOverflow verifies INF-696-community-06:
// isPositiveFinite, computeL07Rate, fallbackRequestSpan, fallbackCompletedTokens,
// and reduceFallbackOutputTPS reject non-finite floats (including subnormal division
// overflow), negative timestamps, and int64 token-sum overflow.
func TestPropProjectionEventReducersRejectNonFiniteNegativeAndOverflow(t *testing.T) {
	extremeFloatGen := rapid.OneOf(
		rapid.SampledFrom([]float64{
			math.NaN(), math.Inf(1), math.Inf(-1), 0.0, -0.0, -1.0, -1e9, 1e-320, math.SmallestNonzeroFloat64, math.MaxFloat64,
		}),
		rapid.Float64Range(0.01, 5000.0),
	)

	rapid.Check(t, func(t *rapid.T) {
		// 1. isPositiveFinite exact predicate.
		fv := extremeFloatGen.Draw(t, "fv")
		wantPF := !math.IsNaN(fv) && !math.IsInf(fv, 0) && fv > 0
		if got := isPositiveFinite(fv); got != wantPF {
			t.Fatalf("isPositiveFinite(%v) = %v, want %v", fv, got, wantPF)
		}

		// 2. computeL07Rate only returns ok==true with a strictly positive finite rate.
		def := rapid.SampledFrom([]string{
			timing.StrataDefinition, timing.OMLXDefinition, timing.ServerDefinition, timing.Definition, "unknown",
		}).Draw(t, "def")
		buildVerified := rapid.Bool().Draw(t, "buildVerified")
		predN := rapid.SampledFrom([]int64{-5, 0, 1, 2, 100, 100000}).Draw(t, "predN")
		predMS := extremeFloatGen.Draw(t, "predMS")
		predPerSec := extremeFloatGen.Draw(t, "predPerSec")
		usePerSec := rapid.Bool().Draw(t, "usePerSec")

		rec := reducedTimingRecord{
			Definition:  def,
			Final:       true,
			PredictedN:  &predN,
			PredictedMS: &predMS,
		}
		if usePerSec {
			rec.PredictedPerSecond = &predPerSec
		}
		rate, ok := computeL07Rate(reducedRequest{
			ExecutionState: "completed",
			Timings:        []reducedTimingRecord{rec},
		}, buildVerified)
		if ok && !isPositiveFinite(rate) {
			t.Fatalf("computeL07Rate returned ok=true with non-positive/non-finite rate %v (def=%s predN=%d predMS=%v perSec=%v)", rate, def, predN, predMS, predPerSec)
		}

		// 3. fallbackRequestSpan, fallbackCompletedTokens, reduceFallbackOutputTPS over extreme requests.
		nReq := rapid.IntRange(1, 6).Draw(t, "nReq")
		reqs := make([]reducedRequest, nReq)
		hasNegTS := false
		exactTokens := new(big.Int)
		allCompletedValid := true
		completedCount := 0

		for i := range nReq {
			execState := rapid.SampledFrom([]string{"completed", "completed", "failed"}).Draw(t, "execState")
			sendNS := rapid.SampledFrom([]int64{-100, -1, 0, 1000, 5000, math.MaxInt64 - 10}).Draw(t, "sendNS")
			termNS := rapid.SampledFrom([]int64{-50, -1, 0, 2000, 10000, math.MaxInt64}).Draw(t, "termNS")
			tok := rapid.SampledFrom([]int64{-1, 0, 10, 500, math.MaxInt64/2 + 100, math.MaxInt64}).Draw(t, "tok")
			if sendNS < 0 || termNS < 0 {
				hasNegTS = true
			}
			if execState == "completed" {
				if tok < 0 {
					allCompletedValid = false
				} else {
					exactTokens.Add(exactTokens, big.NewInt(tok))
					completedCount++
				}
			}
			reqs[i] = reducedRequest{
				ExecutionState: execState,
				Terminal: &reducedTerminal{
					ExecutionState:   execState,
					TSendNS:          &sendNS,
					TTerminalNS:      &termNS,
					CompletionTokens: &tok,
					TokenSource:      "endpoint.usage",
					TokenScope:       "completion_tokens",
				},
			}
		}

		minSend, maxTerm, spanOK := fallbackRequestSpan(reqs)
		if hasNegTS && spanOK {
			t.Fatalf("fallbackRequestSpan accepted negative timestamp: min=%d max=%d", minSend, maxTerm)
		}
		if spanOK && (minSend < 0 || maxTerm <= minSend) {
			t.Fatalf("fallbackRequestSpan returned invalid span: min=%d max=%d", minSend, maxTerm)
		}

		gotTokens, gotCompleted, tokOK := fallbackCompletedTokens(reqs)
		maxI64 := big.NewInt(math.MaxInt64)
		overflows := exactTokens.Cmp(maxI64) > 0
		if !allCompletedValid || overflows {
			if tokOK {
				t.Fatalf("fallbackCompletedTokens accepted invalid/overflowing sum (exact=%s got=%d)", exactTokens.String(), gotTokens)
			}
		} else {
			if !tokOK || gotCompleted != completedCount || big.NewInt(gotTokens).Cmp(exactTokens) != 0 {
				t.Fatalf("fallbackCompletedTokens = (%d, %d, %v), want (%s, %d, true)", gotTokens, gotCompleted, tokOK, exactTokens.String(), completedCount)
			}
		}

		if outTPS := reduceFallbackOutputTPS(reqs); outTPS != nil {
			if math.IsNaN(*outTPS) || math.IsInf(*outTPS, 0) || *outTPS < 0 {
				t.Fatalf("reduceFallbackOutputTPS returned invalid rate %v", *outTPS)
			}
		}
	})
}

// TestPropSummaryFallbackNilCompleteAndManifestDerivedFailClosed verifies INF-696-community-07:
// extractFromSummaryFile sets Passed/Total/PassRate to nil whenever QualitySummary.Complete
// is nil or false; manifestHasFile returns true iff manifest.json is a safe regular file
// inside runDir with sealed==true containing the target logical file with Derived==false.
func TestPropSummaryFallbackNilCompleteAndManifestDerivedFailClosed(t *testing.T) {
	baseTmp := t.TempDir()
	iter := 0

	rapid.Check(t, func(t *rapid.T) {
		iter++
		runDir := filepath.Join(baseTmp, fmt.Sprintf("run-%d", iter))
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			t.Fatalf("mkdir runDir: %v", err)
		}

		// Part A: extractFromSummaryFile fail-closed on nil/false Complete.
		completeMode := rapid.SampledFrom([]string{"nil", "false", "true"}).Draw(t, "completeMode")
		total := rapid.Int64Range(1, 200).Draw(t, "total")
		passed := rapid.Int64Range(0, total).Draw(t, "passed")

		qs := map[string]any{
			"passed": passed,
			"total":  total,
		}
		switch completeMode {
		case "false":
			qs["complete"] = false
		case "true":
			qs["complete"] = true
		}
		sumDoc := map[string]any{
			"hardware_label": "Test Node",
			"selection": map[string]any{
				"bundle":         "zh-core",
				"bundle_version": "3.0.0",
				"scorer_version": "phase2.v3",
			},
			"quality_summary": qs,
		}
		rawSum, err := json.Marshal(sumDoc)
		if err != nil {
			t.Fatalf("marshal summary: %v", err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "summary.json"), rawSum, 0o644); err != nil {
			t.Fatalf("write summary.json: %v", err)
		}

		fields, err := extractFromSummaryFile(runDir)
		if err != nil {
			t.Fatalf("extractFromSummaryFile error: %v", err)
		}
		if completeMode != "true" {
			if fields.passed != nil || fields.total != nil || fields.passRate != nil {
				t.Fatalf("completeMode=%s failed open: passed=%v total=%v passRate=%v", completeMode, fields.passed, fields.total, fields.passRate)
			}
		} else {
			if fields.passed == nil || fields.total == nil || fields.passRate == nil ||
				*fields.passed != int(passed) || *fields.total != int(total) {
				t.Fatalf("completeMode=true mismatch: got (%v, %v, %v), want (%d, %d)", fields.passed, fields.total, fields.passRate, passed, total)
			}
		}

		// Part B: manifestHasFile fail-closed on Derived==true, unsealed, and escaping/broken symlinks.
		targetLogical := rapid.SampledFrom([]string{"observations.jsonl", "events.jsonl"}).Draw(t, "targetLogical")
		physName := targetLogical
		if rapid.Bool().Draw(t, "gzipped") {
			physName += ".gz"
		}
		derived := rapid.Bool().Draw(t, "derived")
		sealed := rapid.Bool().Draw(t, "sealed")
		present := rapid.Bool().Draw(t, "present")
		manifestMode := rapid.SampledFrom([]string{"regular", "symlink_escape", "symlink_broken"}).Draw(t, "manifestMode")

		filesMap := map[string]any{}
		if present {
			filesMap[physName] = map[string]any{
				"sha256":  "0000000000000000000000000000000000000000000000000000000000000000",
				"bytes":   10,
				"derived": derived,
			}
		}
		manDoc := map[string]any{
			"schema_version": 3,
			"sealed":         sealed,
			"files":          filesMap,
		}
		rawMan, err := json.Marshal(manDoc)
		if err != nil {
			t.Fatalf("marshal manifest: %v", err)
		}

		manPath := filepath.Join(runDir, "manifest.json")
		switch manifestMode {
		case "regular":
			if err := os.WriteFile(manPath, rawMan, 0o644); err != nil {
				t.Fatalf("write manifest.json: %v", err)
			}
		case "symlink_escape":
			outsidePath := filepath.Join(baseTmp, fmt.Sprintf("outside-%d.json", iter))
			if err := os.WriteFile(outsidePath, rawMan, 0o644); err != nil {
				t.Fatalf("write outside manifest: %v", err)
			}
			if err := os.Symlink(outsidePath, manPath); err != nil {
				t.Fatalf("symlink manifest: %v", err)
			}
		case "symlink_broken":
			if err := os.Symlink(filepath.Join(runDir, "nonexistent.json"), manPath); err != nil {
				t.Fatalf("broken symlink: %v", err)
			}
		}

		gotHas := manifestHasFile(runDir, targetLogical)
		wantHas := manifestMode == "regular" && sealed && present && !derived
		if gotHas != wantHas {
			t.Fatalf(
				"manifestHasFile(mode=%s, sealed=%v, present=%v, derived=%v, phys=%s) = %v, want %v",
				manifestMode, sealed, present, derived, physName, gotHas, wantHas,
			)
		}
	})
}

// TestPropStoreProjectionValidatesCachedMetricsAndFailsClosedOnCases verifies INF-696-community-08:
// parseIndexedCategoryScores only accepts valid sanitizable JSON; extractStoreCategoryScores
// fails closed on !complete or any scored case that is non-terminal or unscorable;
// ProjectStoreRun never skips loading run_cases when cached LatencyP50MS is invalid
// or CategoryScoresJSON fails parseIndexedCategoryScores.
func TestPropStoreProjectionValidatesCachedMetricsAndFailsClosedOnCases(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	t.Run("ParseAndExtractStoreCategoryScoresFailClosed", func(t *testing.T) {
		rapid.Check(t, func(t *rapid.T) {
			// parseIndexedCategoryScores validation.
			jsonMode := rapid.SampledFrom([]string{"empty", "empty_obj", "malformed", "unsanitizable", "valid"}).Draw(t, "jsonMode")
			var rawJSON string
			switch jsonMode {
			case "empty":
				rawJSON = ""
			case "empty_obj":
				rawJSON = "{}"
			case "malformed":
				rawJSON = `{"qa": {broken`
			case "unsanitizable":
				rawJSON = `{"qa":{"passed":10,"total":5,"pass_rate":2.0},"BAD KEY!":{"passed":1,"total":1,"pass_rate":1.0}}`
			case "valid":
				tot := rapid.IntRange(1, 50).Draw(t, "tot")
				pass := rapid.IntRange(0, tot).Draw(t, "pass")
				rawJSON = fmt.Sprintf(`{"qa":{"passed":%d,"total":%d,"pass_rate":%.4f}}`, pass, tot, roundCategoryPassRate(pass, tot))
			}
			parsed := parseIndexedCategoryScores(rawJSON)
			if jsonMode == "valid" {
				if len(parsed) != 1 {
					t.Fatalf("parseIndexedCategoryScores(%s) = %#v, want 1 entry", rawJSON, parsed)
				}
			} else if len(parsed) != 0 {
				t.Fatalf("parseIndexedCategoryScores(%s) unexpectedly accepted invalid input: %#v", rawJSON, parsed)
			}

			// extractStoreCategoryScores fail-closed over arbitrary case execution/quality states.
			complete := rapid.Bool().Draw(t, "complete")
			nCases := rapid.IntRange(1, 8).Draw(t, "nCases")
			cases := make([]store.RunCaseRecord, nCases)
			hasScoredCase := false
			hasBadScoredCase := false
			for i := range nCases {
				cat := rapid.SampledFrom([]string{"qa", "math", "instruction", "svg", ""}).Draw(t, "cat")
				execSt := rapid.SampledFrom([]string{"completed", "failed", "cancelled", "running", "invalid"}).Draw(t, "execSt")
				qualSt := rapid.SampledFrom([]string{"pass", "fail", "unscorable", "", "unknown"}).Draw(t, "qualSt")
				cases[i] = store.RunCaseRecord{
					CaseID:         fmt.Sprintf("c-%d", i),
					Category:       cat,
					ExecutionState: execSt,
					QualityState:   qualSt,
				}
				if scoredCategories[cat] {
					hasScoredCase = true
					if execSt != "completed" && execSt != "failed" {
						hasBadScoredCase = true
					} else if execSt == "completed" && qualSt != "pass" && qualSt != "fail" {
						hasBadScoredCase = true
					}
				}
			}

			got := extractStoreCategoryScores(store.RunRecord{CategoryScoresJSON: "{}"}, cases, complete)
			if !complete || !hasScoredCase || hasBadScoredCase {
				if got != nil {
					t.Fatalf("extractStoreCategoryScores(complete=%v, bad=%v) failed open: %#v (cases=%+v)", complete, hasBadScoredCase, got, cases)
				}
			} else if len(got) == 0 {
				t.Fatalf("extractStoreCategoryScores returned nil for valid complete scored cases: %+v", cases)
			}
		})
	})

	t.Run("ProjectStoreRunLoadsCasesWhenCachedMetricsInvalid", func(t *testing.T) {
		iter := 0
		rapid.Check(t, func(t *rapid.T) {
			iter++
			runID := fmt.Sprintf("prop-store-%d", iter)
			badLatMode := rapid.SampledFrom([]string{"negative", "nil", "valid"}).Draw(t, "badLatMode")
			badCatMode := rapid.SampledFrom([]string{"malformed", "unsanitizable", "empty", "valid"}).Draw(t, "badCatMode")
			// Ensure at least one cached field is invalid so case loading must occur (or test valid too).
			caseDurMS := rapid.Float64Range(10.0, 500.0).Draw(t, "caseDurMS")
			casePass := rapid.Bool().Draw(t, "casePass")
			qualState := "fail"
			var passedCases int64 = 0
			if casePass {
				qualState = "pass"
				passedCases = 1
			}

			cfgJSON := `{"model":{"display_name":"Test-Model"},"engine":{"adapter":"llama-cpp","family":"llama-cpp","backend":"metal"},"conditions":{"context_size":4096},"generation":{"reasoning_mode":"off"}}`
			envJSON := `{"cpu_model":"Apple M4","memory_total_bytes":34359738368}`

			if err := wdb.BeginRun(ctx, store.RunRecord{
				RunID:              runID,
				RunPath:            "db://runs/" + runID,
				BundleID:           "zh-core",
				BundleVersion:      "3.0.0",
				ModelName:          "Test-Model",
				EngineName:         "llama-cpp",
				EngineFamily:       "llama-cpp",
				Backend:            "metal",
				ContextSize:        4096,
				TotalCases:         1,
				StartedAt:          "2026-04-01T12:00:00Z",
				ConfigSnapshotJSON: cfgJSON,
				EnvSnapshotJSON:    envJSON,
			}); err != nil {
				t.Fatalf("BeginRun: %v", err)
			}

			if err := wdb.UpsertRunCaseWithTelemetry(ctx, store.RunCaseRecord{
				RunID:           runID,
				Ord:             0,
				CaseID:          "qa-01",
				RequestID:       "req-1",
				Category:        "qa",
				ExecutionState:  "completed",
				QualityState:    qualState,
				RawFinishReason: "stop",
				DurationMS:      &caseDurMS,
			}, nil); err != nil {
				t.Fatalf("UpsertRunCaseWithTelemetry: %v", err)
			}

			var cachedLat *float64
			switch badLatMode {
			case "negative":
				v := -rapid.Float64Range(0.1, 100.0).Draw(t, "negLat")
				cachedLat = &v
			case "valid":
				v := rapid.Float64Range(1.0, 999.0).Draw(t, "okLat")
				cachedLat = &v
			}
			var cachedCats string
			switch badCatMode {
			case "malformed":
				cachedCats = "{bad json"
			case "unsanitizable":
				cachedCats = `{"qa":{"passed":9,"total":2,"pass_rate":4.5}}`
			case "empty":
				cachedCats = "{}"
			case "valid":
				cachedCats = fmt.Sprintf(`{"qa":{"passed":%d,"total":1,"pass_rate":%.1f}}`, passedCases, float64(passedCases))
			}

			decodeTPS := 42.0
			if _, err := wdb.SealRun(ctx, store.RunSealParams{
				RunID:              runID,
				Status:             "complete",
				Completeness:       "complete",
				StopReason:         "plan_finished",
				FinishedAt:         "2026-04-01T12:00:10Z",
				ScorerVersion:      "phase2.v3",
				BundleVersion:      "3.0.0",
				PassedCases:        passedCases,
				ValidCases:         1,
				TotalCases:         1,
				DecodeTPS:          &decodeTPS,
				LatencyP50MS:       cachedLat,
				CategoryScoresJSON: cachedCats,
				EnvSnapshotJSON:    envJSON,
				ConfigSnapshotJSON: cfgJSON,
			}); err != nil {
				t.Fatalf("SealRun: %v", err)
			}

			sub, err := ProjectStoreRun(ctx, wdb, runID, ProjectOptions{Visibility: "public"})
			if err != nil {
				t.Fatalf("ProjectStoreRun failed: %v", err)
			}
			if sub.LatencyP50Ms == nil || *sub.LatencyP50Ms < 0 {
				t.Fatalf("ProjectStoreRun failed to recover valid LatencyP50Ms (badLatMode=%s): got %v", badLatMode, sub.LatencyP50Ms)
			}
			if badLatMode != "valid" && math.Abs(*sub.LatencyP50Ms-caseDurMS) > 1e-6 {
				t.Fatalf("ProjectStoreRun skipped cases when cached LatencyP50MS=%s: got %v want %v", badLatMode, *sub.LatencyP50Ms, caseDurMS)
			}
			qaScore, hasQA := sub.CategoryScores["qa"]
			if !hasQA || qaScore.Total != 1 || qaScore.Passed != int(passedCases) {
				t.Fatalf("ProjectStoreRun failed to recover qa category score (badCatMode=%s): got %#v", badCatMode, sub.CategoryScores)
			}

			// Also verify NaN cached LatencyP50MS in extractStoreRunFields falls back to cases.
			nanVal := math.NaN()
			fields := extractStoreRunFields(
				store.RunRecord{
					Completeness:       "complete",
					Kind:               "run",
					ValidCases:         1,
					PassedCases:        passedCases,
					LatencyP50MS:       &nanVal,
					CategoryScoresJSON: "{bad",
				},
				[]store.RunCaseRecord{{
					CaseID:         "qa-01",
					Category:       "qa",
					ExecutionState: "completed",
					QualityState:   qualState,
					DurationMS:     &caseDurMS,
				}},
				"3.0.0",
				"zh-core",
			)
			if fields.metrics.latencyP50Ms == nil || math.IsNaN(*fields.metrics.latencyP50Ms) || math.Abs(*fields.metrics.latencyP50Ms-caseDurMS) > 1e-6 {
				t.Fatalf("extractStoreRunFields did not recover from NaN LatencyP50MS: %v", fields.metrics.latencyP50Ms)
			}
		})
	})
}
