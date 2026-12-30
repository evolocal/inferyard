package community

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"inferyard/internal/store"
	"pgregory.net/rapid"
)

func TestPropProjectionEventReducersRejectNonFiniteNegativeAndOverflow(t *testing.T) {
	extremeFloatGen := rapid.OneOf(
		rapid.SampledFrom([]float64{
			math.NaN(), math.Inf(1), math.Inf(-1), 0.0, -0.0, -1.0, -1e9, 1e-320,
			math.SmallestNonzeroFloat64, float64(math.MaxInt64), math.MaxFloat64,
		}),
		rapid.Float64Range(0.01, 5000.0),
	)
	optExtremeFloat := func(rt *rapid.T, label string) *float64 {
		if rapid.Bool().Draw(rt, label+"_nil") {
			return nil
		}
		v := extremeFloatGen.Draw(rt, label+"_val")
		return &v
	}

	rapid.Check(t, func(rt *rapid.T) {
		fv := extremeFloatGen.Draw(rt, "fv")
		posOnly := rapid.Bool().Draw(rt, "posOnly")
		gotFF := finiteFloat(&fv, posOnly)
		wantValid := !math.IsNaN(fv) && !math.IsInf(fv, 0) && (fv > 0 || (!posOnly && fv >= 0))
		if wantValid {
			if gotFF == nil || *gotFF != fv {
				rt.Fatalf("finiteFloat(%v, %v) = %v, want %v", fv, posOnly, gotFF, fv)
			}
		} else if gotFF != nil {
			rt.Fatalf("finiteFloat(%v, %v) = %v, want nil", fv, posOnly, *gotFF)
		}

		gotBytes := nonNegativeBytes(&fv)
		wantBytesOK := !math.IsNaN(fv) && !math.IsInf(fv, 0) && fv >= 0 && fv < math.MaxInt64
		if wantBytesOK {
			if gotBytes == nil || *gotBytes < 0 || *gotBytes != int64(fv) {
				rt.Fatalf("nonNegativeBytes(%v) = %v, want %d", fv, gotBytes, int64(fv))
			}
		} else if gotBytes != nil {
			rt.Fatalf("nonNegativeBytes(%v) = %d, want nil", fv, *gotBytes)
		}

		dec := optExtremeFloat(rt, "decode")
		out := optExtremeFloat(rt, "output")
		metric, val := extractSpeed(dec, out)
		decOK := dec != nil && !math.IsNaN(*dec) && !math.IsInf(*dec, 0) && *dec > 0
		outOK := out != nil && !math.IsNaN(*out) && !math.IsInf(*out, 0) && *out > 0
		switch {
		case decOK:
			if metric != "decode_tps" || val == nil || *val != *dec {
				rt.Fatalf("extractSpeed(%v, %v) = (%q, %v), want decode_tps=%v", *dec, out, metric, val, *dec)
			}
		case outOK:
			if metric != "output_tps" || val == nil || *val != *out {
				rt.Fatalf("extractSpeed(%v, %v) = (%q, %v), want output_tps=%v", dec, *out, metric, val, *out)
			}
		default:
			if metric != "decode_tps" || val != nil {
				rt.Fatalf("extractSpeed(%v, %v) = (%q, %v), want (decode_tps, nil)", dec, out, metric, val)
			}
		}

		rss := optExtremeFloat(rt, "rss")
		gpuMem := optExtremeFloat(rt, "gpuMem")
		lat50 := optExtremeFloat(rt, "lat50")
		lat95 := optExtremeFloat(rt, "lat95")
		ctxVal := rapid.SampledFrom([]int64{-1024, 0, 1, 4096}).Draw(rt, "ctxVal")
		sub, err := buildSubmission(
			strings.Repeat("a", 64), "",
			StudioRunInput{
				Model:                 "Test-Model",
				BundleLabel:           "zh-smoke · 3.1.0",
				EngineFamily:          "llama-cpp",
				EngineBackend:         "metal",
				MachineCPU:            "Apple M4",
				DecodeTokensPerSecond: dec,
				OutputTokensPerSecond: out,
				SampledPeakRSSBytes:   rss,
				SampledPeakGPUBytes:   gpuMem,
				LatencyP50Ms:          lat50,
				LatencyP95Ms:          lat95,
				ContextSize:           &ctxVal,
			},
			nil, nil, nil, nil, "public", "", ProjectOptions{},
		)
		sDec, sOut := finiteFloat(dec, true), finiteFloat(out, true)
		_, sSpeed := extractSpeed(dec, out)
		sRSS, sGPU := nonNegativeBytes(rss), nonNegativeBytes(gpuMem)
		sLat50, sLat95 := finiteFloat(lat50, false), finiteFloat(lat95, false)
		if sLat50 != nil && sLat95 != nil && *sLat95 < *sLat50 {
			v := *sLat50
			sLat95 = &v
		}
		wantErr := !isValidSubmissionTPS(sSpeed) || !isValidSubmissionTPS(sDec) || !isValidSubmissionTPS(sOut) ||
			!isValidSubmissionBytes(sRSS) || !isValidSubmissionBytes(sGPU) ||
			!isValidSubmissionLatency(sLat50) || !isValidSubmissionLatency(sLat95)
		if wantErr {
			if err == nil {
				rt.Fatalf("buildSubmission accepted out-of-range payload: %+v", sub)
			}
			return
		}
		if err != nil {
			rt.Fatalf("buildSubmission failed for valid payload: %v", err)
		}
		for name, ptr := range map[string]*float64{
			"SpeedTPS": sub.SpeedTPS, "DecodeTPS": sub.DecodeTPS, "OutputTPS": sub.OutputTPS,
		} {
			if ptr != nil && (math.IsNaN(*ptr) || math.IsInf(*ptr, 0) || *ptr < submissionMinTPS || *ptr > submissionMaxTPS) {
				rt.Fatalf("%s leaked invalid float: %v", name, *ptr)
			}
		}
		for name, ptr := range map[string]*float64{"LatencyP50Ms": sub.LatencyP50Ms, "LatencyP95Ms": sub.LatencyP95Ms} {
			if ptr != nil && (math.IsNaN(*ptr) || math.IsInf(*ptr, 0) || *ptr < 0 || *ptr > submissionMaxLatencyMS) {
				rt.Fatalf("%s leaked invalid latency: %v", name, *ptr)
			}
		}
		if (sub.PeakMemBytes != nil && (*sub.PeakMemBytes < 0 || *sub.PeakMemBytes > submissionMaxSafeInt)) ||
			(sub.PeakGPUMemBytes != nil && (*sub.PeakGPUMemBytes < 0 || *sub.PeakGPUMemBytes > submissionMaxSafeInt)) {
			rt.Fatalf("out-of-range peak memory leaked: mem=%v gpu=%v", sub.PeakMemBytes, sub.PeakGPUMemBytes)
		}
		if ctxVal < 1 && sub.ContextSize != nil {
			rt.Fatalf("non-positive ContextSize leaked: %d", *sub.ContextSize)
		}
		if _, err := json.Marshal(sub); err != nil {
			rt.Fatalf("json.Marshal(sub) failed on sanitized submission: %v", err)
		}
	})
}

func TestPropSummaryFallbackNilCompleteAndManifestDerivedFailClosed(t *testing.T) {
	baseTmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(baseTmp, "empty-cache"))
	iter := 0

	rapid.Check(t, func(rt *rapid.T) {
		iter++
		runDir := filepath.Join(baseTmp, fmt.Sprintf("run-%d", iter))
		if err := os.MkdirAll(filepath.Join(runDir, "report"), 0o755); err != nil {
			rt.Fatalf("mkdir runDir: %v", err)
		}

		completeMode := rapid.SampledFrom([]string{"nil", "false", "true"}).Draw(rt, "completeMode")
		total := rapid.Int64Range(1, 200).Draw(rt, "total")
		passed := rapid.Int64Range(0, total).Draw(rt, "passed")

		qualityObj := map[string]any{
			"numerator":   passed,
			"denominator": total,
		}
		switch completeMode {
		case "false":
			qualityObj["complete"] = false
		case "true":
			qualityObj["complete"] = true
		}

		studioDoc := map[string]any{
			"runs": []any{
				map[string]any{
					"model":  "SmolLM2 135M Instruct",
					"facets": map[string]any{"bundle_label": "zh-smoke · 3.1.0"},
					"profile": map[string]any{
						"engine":  map[string]any{"family": "llama-cpp", "adapter": "llama-cpp", "backend": "metal"},
						"machine": map[string]any{"cpu": "Apple M4"},
					},
					"dashboard": map[string]any{
						"quality": qualityObj,
						"categories": []any{
							map[string]any{"id": "qa", "rate": map[string]any{"numerator": passed, "denominator": total}},
						},
					},
				},
			},
		}
		rawStudio, err := json.Marshal(studioDoc)
		if err != nil {
			rt.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "report", "studio.json"), rawStudio, 0o644); err != nil {
			rt.Fatal(err)
		}

		baseLog := []byte("{\"event_type\":\"run_stopped\"}\n")
		if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), baseLog, 0o644); err != nil {
			rt.Fatal(err)
		}
		validMan, _ := json.Marshal(map[string]any{
			"schema_version": 3, "sealed": true,
			"files": map[string]any{
				"events.jsonl": map[string]any{"sha256": hashBytesHex(baseLog), "bytes": len(baseLog), "derived": false},
			},
		})
		if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), validMan, 0o644); err != nil {
			rt.Fatal(err)
		}

		sub, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
		if err != nil {
			rt.Fatalf("ProjectRunDir failed: %v", err)
		}
		if completeMode != "true" {
			if sub.Passed != nil || sub.Total != nil || sub.PassRate != nil || len(sub.CategoryScores) != 0 {
				rt.Fatalf("completeMode=%s failed open: passed=%v total=%v passRate=%v cats=%+v", completeMode, sub.Passed, sub.Total, sub.PassRate, sub.CategoryScores)
			}
		} else {
			if sub.Passed == nil || sub.Total == nil || sub.PassRate == nil ||
				*sub.Passed != int(passed) || *sub.Total != int(total) || sub.CategoryScores["qa"].Total != int(total) {
				rt.Fatalf("completeMode=true mismatch: got (%v, %v, %v, %+v), want (%d, %d)", sub.Passed, sub.Total, sub.PassRate, sub.CategoryScores, passed, total)
			}
		}

		verifyDir := filepath.Join(baseTmp, fmt.Sprintf("verify-%d", iter))
		if err := os.MkdirAll(verifyDir, 0o755); err != nil {
			rt.Fatalf("mkdir verifyDir: %v", err)
		}
		targetLogical := rapid.SampledFrom([]string{"observations.jsonl", "events.jsonl"}).Draw(rt, "targetLogical")
		physName := targetLogical
		if rapid.Bool().Draw(rt, "gzipped") {
			physName += ".gz"
		}
		derived := rapid.Bool().Draw(rt, "derived")
		sealed := rapid.Bool().Draw(rt, "sealed")
		manifestMode := rapid.SampledFrom([]string{"regular", "symlink_escape", "symlink_broken"}).Draw(rt, "manifestMode")
		fileMode := rapid.SampledFrom([]string{"regular_match", "missing", "tampered", "symlink_escape", "symlink_broken"}).Draw(rt, "fileMode")
		if runtime.GOOS == "windows" {
			manifestMode = "regular"
			if fileMode == "symlink_escape" || fileMode == "symlink_broken" {
				fileMode = "missing"
			}
		}

		content := []byte("{\"seq\":1}\n")
		filePath := filepath.Join(verifyDir, physName)
		switch fileMode {
		case "regular_match":
			if err := os.WriteFile(filePath, content, 0o644); err != nil {
				rt.Fatal(err)
			}
		case "tampered":
			if err := os.WriteFile(filePath, []byte("{\"seq\":9}\n"), 0o644); err != nil {
				rt.Fatal(err)
			}
		case "symlink_escape":
			outsideFile := filepath.Join(baseTmp, fmt.Sprintf("out-file-%d.jsonl", iter))
			if err := os.WriteFile(outsideFile, content, 0o644); err != nil {
				rt.Fatal(err)
			}
			if err := os.Symlink(outsideFile, filePath); err != nil {
				rt.Fatal(err)
			}
		case "symlink_broken":
			if err := os.Symlink(filepath.Join(verifyDir, "missing-target.jsonl"), filePath); err != nil {
				rt.Fatal(err)
			}
		}

		rawMan, err := json.Marshal(map[string]any{
			"schema_version": 3, "sealed": sealed,
			"files": map[string]any{
				physName: map[string]any{"sha256": hashBytesHex(content), "bytes": len(content), "derived": derived},
			},
		})
		if err != nil {
			rt.Fatal(err)
		}
		manPath := filepath.Join(verifyDir, "manifest.json")
		switch manifestMode {
		case "regular":
			if err := os.WriteFile(manPath, rawMan, 0o644); err != nil {
				rt.Fatal(err)
			}
		case "symlink_escape":
			outsidePath := filepath.Join(baseTmp, fmt.Sprintf("outside-%d.json", iter))
			if err := os.WriteFile(outsidePath, rawMan, 0o644); err != nil {
				rt.Fatal(err)
			}
			if err := os.Symlink(outsidePath, manPath); err != nil {
				rt.Fatal(err)
			}
		case "symlink_broken":
			if err := os.Symlink(filepath.Join(verifyDir, "nonexistent.json"), manPath); err != nil {
				rt.Fatal(err)
			}
		}

		sha, vErr := VerifyManifestAndHash(verifyDir)
		fileOK := fileMode == "regular_match" || (derived && (fileMode == "missing" || fileMode == "tampered"))
		wantOK := manifestMode == "regular" && sealed && fileOK
		if wantOK {
			if vErr != nil || sha != hashBytesHex(rawMan) {
				rt.Fatalf("VerifyManifestAndHash(man=%s, sealed=%v, derived=%v, file=%s) failed: sha=%q err=%v", manifestMode, sealed, derived, fileMode, sha, vErr)
			}
		} else if vErr == nil {
			rt.Fatalf("VerifyManifestAndHash(man=%s, sealed=%v, derived=%v, file=%s) failed open with sha=%q", manifestMode, sealed, derived, fileMode, sha)
		}
	})
}

func TestPropStoreProjectionValidatesCachedMetricsAndFailsClosedOnCases(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(ws, "empty-cache"))
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	t.Run("SanitizeCategoryScoresFailClosed", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			complete := rapid.Bool().Draw(rt, "complete")
			nEntries := rapid.IntRange(0, 24).Draw(rt, "nEntries")
			in := make(map[string]CategoryScore, nEntries)
			validCount := 0
			for i := range nEntries {
				validKey := rapid.Bool().Draw(rt, fmt.Sprintf("vk_%d", i))
				var key string
				if validKey {
					key = fmt.Sprintf("cat_%02d", i)
				} else {
					key = rapid.SampledFrom([]string{"", "BAD-KEY", "1invalid", "has space", strings.Repeat("a", 40)}).Draw(rt, fmt.Sprintf("ik_%d", i))
				}
				tot := rapid.SampledFrom([]int{-5, 0, 1, 20, 100000, 100001}).Draw(rt, fmt.Sprintf("tot_%d", i))
				pass := rapid.SampledFrom([]int{-1, 0, 1, 15, 25, 100001}).Draw(rt, fmt.Sprintf("pass_%d", i))
				in[key] = CategoryScore{Passed: pass, Total: tot, PassRate: 9.99}
				if validKey && pass >= 0 && tot >= 1 && tot <= 100000 && pass <= tot {
					validCount++
				}
			}

			got := sanitizeCategoryScores(in, complete)
			if !complete || validCount == 0 {
				if got != nil {
					rt.Fatalf("sanitizeCategoryScores(complete=%v, valid=%d) = %#v, want nil", complete, validCount, got)
				}
				return
			}
			wantLen := min(validCount, 16)
			if len(got) != wantLen {
				rt.Fatalf("sanitizeCategoryScores len = %d, want %d (got=%#v)", len(got), wantLen, got)
			}
			for k, sc := range got {
				if !categoryScoreKeyRE.MatchString(k) || sc.Passed < 0 || sc.Total < 1 || sc.Total > 100000 || sc.Passed > sc.Total {
					rt.Fatalf("invalid sanitized entry %q: %+v", k, sc)
				}
				wantRate := roundCategoryPassRate(sc.Passed, sc.Total)
				if sc.PassRate != wantRate {
					rt.Fatalf("entry %q PassRate = %v, want %v", k, sc.PassRate, wantRate)
				}
			}
		})
	})

	t.Run("ProjectStoreRunSanitizesCachedMetricsAndCompleteness", func(t *testing.T) {
		iter := 0
		rapid.Check(t, func(rt *rapid.T) {
			iter++
			runID := fmt.Sprintf("prop-store-%d", iter)
			completeness := rapid.SampledFrom([]string{"complete", "incomplete", "partial", ""}).Draw(rt, "completeness")
			latMode := rapid.SampledFrom([]string{"negative", "nil", "valid"}).Draw(rt, "latMode")
			catMode := rapid.SampledFrom([]string{"malformed", "unsanitizable", "empty", "valid"}).Draw(rt, "catMode")
			memMode := rapid.SampledFrom([]string{"negative", "nil", "valid"}).Draw(rt, "memMode")
			passedCases := rapid.Int64Range(0, 10).Draw(rt, "passedCases")
			validCases := int64(10)

			cfgJSON := `{"model":{"display_name":"Test-Model"},"engine":{"adapter":"llama-cpp","family":"llama-cpp","backend":"metal"},"conditions":{"context_size":4096},"generation":{"reasoning_mode":"off"}}`
			envJSON := `{"cpu_model":"Apple M4","memory_total_bytes":34359738368}`

			if err := wdb.BeginRun(ctx, store.RunRecord{
				RunID: runID, RunPath: "db://runs/" + runID, BundleID: "zh-core", BundleVersion: "3.0.0",
				ModelName: "Test-Model", EngineName: "llama-cpp", EngineFamily: "llama-cpp", Backend: "metal",
				ContextSize: 4096, TotalCases: validCases, StartedAt: "2026-04-01T12:00:00Z",
				ConfigSnapshotJSON: cfgJSON, EnvSnapshotJSON: envJSON,
			}); err != nil {
				rt.Fatalf("BeginRun: %v", err)
			}

			var cachedLat *float64
			switch latMode {
			case "negative":
				v := -rapid.Float64Range(0.1, 100.0).Draw(rt, "negLat")
				cachedLat = &v
			case "valid":
				v := rapid.Float64Range(1.0, 999.0).Draw(rt, "okLat")
				cachedLat = &v
			}
			var cachedCats string
			switch catMode {
			case "malformed":
				cachedCats = "{bad json"
			case "unsanitizable":
				cachedCats = `{"qa":{"passed":9,"total":2,"pass_rate":4.5},"BAD-KEY":{"passed":1,"total":1,"pass_rate":1.0}}`
			case "empty":
				cachedCats = "{}"
			case "valid":
				cachedCats = fmt.Sprintf(`{"qa":{"passed":%d,"total":%d,"pass_rate":%.4f}}`, passedCases, validCases, roundCategoryPassRate(int(passedCases), int(validCases)))
			}
			var peakMem *int64
			switch memMode {
			case "negative":
				v := -rapid.Int64Range(1, 1<<20).Draw(rt, "negMem")
				peakMem = &v
			case "valid":
				v := rapid.Int64Range(1<<20, 1<<32).Draw(rt, "okMem")
				peakMem = &v
			}

			decodeTPS := 42.0
			if _, err := wdb.SealRun(ctx, store.RunSealParams{
				RunID: runID, Status: completeness, Completeness: completeness, StopReason: "plan_finished",
				FinishedAt: "2026-04-01T12:00:10Z", ScorerVersion: "phase2.v3", BundleVersion: "3.0.0",
				PassedCases: passedCases, ValidCases: validCases, TotalCases: validCases,
				DecodeTPS: &decodeTPS, LatencyP50MS: cachedLat, PeakMemoryBytes: peakMem,
				CategoryScoresJSON: cachedCats, EnvSnapshotJSON: envJSON, ConfigSnapshotJSON: cfgJSON,
			}); err != nil {
				rt.Fatalf("SealRun: %v", err)
			}

			sub, err := ProjectStoreRun(ctx, wdb, runID, ProjectOptions{Visibility: "public"})
			if err != nil {
				rt.Fatalf("ProjectStoreRun failed: %v", err)
			}
			if latMode == "valid" {
				if sub.LatencyP50Ms == nil || math.Abs(*sub.LatencyP50Ms-*cachedLat) > 1e-6 {
					rt.Fatalf("valid LatencyP50Ms mismatch: got %v want %v", sub.LatencyP50Ms, *cachedLat)
				}
			} else if sub.LatencyP50Ms != nil {
				rt.Fatalf("invalid LatencyP50Ms (%s) leaked: %v", latMode, *sub.LatencyP50Ms)
			}

			if memMode == "valid" {
				if sub.PeakMemBytes == nil || *sub.PeakMemBytes != *peakMem {
					rt.Fatalf("valid PeakMemBytes mismatch: got %v want %v", sub.PeakMemBytes, *peakMem)
				}
			} else if sub.PeakMemBytes != nil {
				rt.Fatalf("invalid PeakMemBytes (%s) leaked: %v", memMode, *sub.PeakMemBytes)
			}

			if completeness != "complete" {
				if sub.Passed != nil || sub.Total != nil || sub.PassRate != nil || len(sub.CategoryScores) != 0 {
					rt.Fatalf("incomplete run (%q) leaked quality: passed=%v total=%v cats=%+v", completeness, sub.Passed, sub.Total, sub.CategoryScores)
				}
			} else {
				if sub.Passed == nil || sub.Total == nil || *sub.Passed != int(passedCases) || *sub.Total != int(validCases) {
					rt.Fatalf("complete run quality mismatch: passed=%v total=%v", sub.Passed, sub.Total)
				}
				if catMode == "valid" {
					qa, ok := sub.CategoryScores["qa"]
					if !ok || qa.Passed != int(passedCases) || qa.Total != int(validCases) {
						rt.Fatalf("valid category_scores mismatch: %+v", sub.CategoryScores)
					}
				} else if len(sub.CategoryScores) != 0 {
					rt.Fatalf("invalid category_scores (%s) leaked: %+v", catMode, sub.CategoryScores)
				}
			}
			if _, err := json.Marshal(sub); err != nil {
				rt.Fatalf("json.Marshal(sub) failed: %v", err)
			}
		})
	})
}
