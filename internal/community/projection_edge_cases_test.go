package community

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestProjectRunDirStudioOmittedCompleteAndManifestDerivedFailClosed(t *testing.T) {
	baseTmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(baseTmp, "empty-cache"))

	for _, tc := range []struct {
		name        string
		complete    *bool
		wantQuality bool
	}{
		{name: "omitted_complete", complete: nil, wantQuality: false},
		{name: "false_complete", complete: func() *bool { b := false; return &b }(), wantQuality: false},
		{name: "true_complete", complete: func() *bool { b := true; return &b }(), wantQuality: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runDir := filepath.Join(baseTmp, "studio-"+tc.name)
			if err := os.MkdirAll(filepath.Join(runDir, "report"), 0o755); err != nil {
				t.Fatalf("mkdir runDir: %v", err)
			}
			qualityObj := map[string]any{"numerator": int64(8), "denominator": int64(10)}
			if tc.complete != nil {
				qualityObj["complete"] = *tc.complete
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
								map[string]any{"id": "qa", "rate": map[string]any{"numerator": 8, "denominator": 10}},
							},
						},
					},
				},
			}
			rawStudio, err := json.Marshal(studioDoc)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(runDir, "report", "studio.json"), rawStudio, 0o644); err != nil {
				t.Fatal(err)
			}
			baseLog := []byte("{\"event_type\":\"run_stopped\"}\n")
			if err := os.WriteFile(filepath.Join(runDir, "events.jsonl"), baseLog, 0o644); err != nil {
				t.Fatal(err)
			}
			validMan, _ := json.Marshal(map[string]any{
				"schema_version": 3, "sealed": true,
				"files": map[string]any{
					"events.jsonl": map[string]any{"sha256": hashBytesHex(baseLog), "bytes": len(baseLog), "derived": false},
				},
			})
			if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), validMan, 0o644); err != nil {
				t.Fatal(err)
			}

			sub, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
			if err != nil {
				t.Fatalf("ProjectRunDir(%s): %v", tc.name, err)
			}
			if !tc.wantQuality {
				if sub.Passed != nil || sub.Total != nil || sub.PassRate != nil || len(sub.CategoryScores) != 0 {
					t.Fatalf("%s leaked quality: passed=%v total=%v passRate=%v cats=%+v", tc.name, sub.Passed, sub.Total, sub.PassRate, sub.CategoryScores)
				}
				return
			}
			if sub.Passed == nil || *sub.Passed != 8 || sub.Total == nil || *sub.Total != 10 || sub.PassRate == nil || *sub.PassRate != 0.8 || sub.CategoryScores["qa"].Total != 10 {
				t.Fatalf("%s quality mismatch: %+v", tc.name, sub)
			}
		})
	}

	manifestCases := []struct {
		name         string
		physName     string
		sealed       bool
		derived      bool
		manifestMode string
		fileMode     string
		wantOK       bool
		unixOnly     bool
	}{
		{name: "unsealed_rejected", physName: "events.jsonl", sealed: false, derived: false, manifestMode: "regular", fileMode: "regular_match", wantOK: false},
		{name: "derived_missing_allowed", physName: "observations.jsonl.gz", sealed: true, derived: true, manifestMode: "regular", fileMode: "missing", wantOK: true},
		{name: "derived_tampered_allowed", physName: "events.jsonl", sealed: true, derived: true, manifestMode: "regular", fileMode: "tampered", wantOK: true},
		{name: "derived_symlink_escape_rejected", physName: "observations.jsonl", sealed: true, derived: true, manifestMode: "regular", fileMode: "symlink_escape", wantOK: false, unixOnly: true},
		{name: "derived_symlink_broken_rejected", physName: "events.jsonl.gz", sealed: true, derived: true, manifestMode: "regular", fileMode: "symlink_broken", wantOK: false, unixOnly: true},
		{name: "non_derived_missing_rejected", physName: "events.jsonl", sealed: true, derived: false, manifestMode: "regular", fileMode: "missing", wantOK: false},
		{name: "non_derived_tampered_rejected", physName: "observations.jsonl.gz", sealed: true, derived: false, manifestMode: "regular", fileMode: "tampered", wantOK: false},
		{name: "non_derived_symlink_broken_rejected", physName: "events.jsonl", sealed: true, derived: false, manifestMode: "regular", fileMode: "symlink_broken", wantOK: false, unixOnly: true},
		{name: "manifest_symlink_escape_rejected", physName: "events.jsonl", sealed: true, derived: false, manifestMode: "symlink_escape", fileMode: "regular_match", wantOK: false, unixOnly: true},
		{name: "manifest_symlink_broken_rejected", physName: "events.jsonl", sealed: true, derived: false, manifestMode: "symlink_broken", fileMode: "regular_match", wantOK: false, unixOnly: true},
	}

	for i, tc := range manifestCases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unixOnly && runtime.GOOS == "windows" {
				t.Skip("symlink checks skipped on windows")
			}
			verifyDir := filepath.Join(baseTmp, fmt.Sprintf("verify-%d", i))
			if err := os.MkdirAll(verifyDir, 0o755); err != nil {
				t.Fatal(err)
			}
			content := []byte("{\"seq\":1}\n")
			filePath := filepath.Join(verifyDir, tc.physName)
			switch tc.fileMode {
			case "regular_match":
				if err := os.WriteFile(filePath, content, 0o644); err != nil {
					t.Fatal(err)
				}
			case "tampered":
				if err := os.WriteFile(filePath, []byte("{\"seq\":9}\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			case "symlink_escape":
				outsideFile := filepath.Join(baseTmp, fmt.Sprintf("outside-file-%d.jsonl", i))
				if err := os.WriteFile(outsideFile, content, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outsideFile, filePath); err != nil {
					t.Fatal(err)
				}
			case "symlink_broken":
				if err := os.Symlink(filepath.Join(verifyDir, "missing-target.jsonl"), filePath); err != nil {
					t.Fatal(err)
				}
			}

			rawMan, err := json.Marshal(map[string]any{
				"schema_version": 3, "sealed": tc.sealed,
				"files": map[string]any{
					tc.physName: map[string]any{"sha256": hashBytesHex(content), "bytes": len(content), "derived": tc.derived},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			manPath := filepath.Join(verifyDir, "manifest.json")
			switch tc.manifestMode {
			case "regular":
				if err := os.WriteFile(manPath, rawMan, 0o644); err != nil {
					t.Fatal(err)
				}
			case "symlink_escape":
				outsideMan := filepath.Join(baseTmp, fmt.Sprintf("outside-man-%d.json", i))
				if err := os.WriteFile(outsideMan, rawMan, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outsideMan, manPath); err != nil {
					t.Fatal(err)
				}
			case "symlink_broken":
				if err := os.Symlink(filepath.Join(verifyDir, "nonexistent.json"), manPath); err != nil {
					t.Fatal(err)
				}
			}

			sha, vErr := VerifyManifestAndHash(verifyDir)
			if tc.wantOK {
				if vErr != nil || sha != hashBytesHex(rawMan) {
					t.Fatalf("VerifyManifestAndHash(%s) = (%q, %v), want %q/nil", tc.name, sha, vErr, hashBytesHex(rawMan))
				}
				return
			}
			if vErr == nil {
				t.Fatalf("VerifyManifestAndHash(%s) succeeded with sha=%q, want error", tc.name, sha)
			}
		})
	}
}

func TestProjectStudioRunSanitizesMetricsHardwareLabelAndVisibility(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))
	runDir := filepath.Join(tmp, "run-edge")
	writeTestSealedRun(t, runDir, testSealedRunOpts{complete: true})

	longGPU := strings.Repeat("显卡🚀", 90)
	longCPU := strings.Repeat("处理器", 90)
	longProf := strings.Repeat("设备🚀", 90)
	subLongHW, err := ProjectStudioRun(runDir, StudioRunInput{
		Model:                "Test-Model",
		BundleLabel:          "zh-smoke · 3.1.0",
		EngineFamily:         "llama-cpp",
		EngineBackend:        "metal",
		MachineGPU:           longGPU,
		MachineCPU:           longCPU,
		ProfileHardwareLabel: longProf,
	}, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectStudioRun long UTF-8 hardware label: %v", err)
	}
	if !utf8.ValidString(subLongHW.HardwareLabel) {
		t.Fatalf("HardwareLabel invalid UTF-8: %q", subLongHW.HardwareLabel)
	}
	if rc := utf8.RuneCountInString(subLongHW.HardwareLabel); rc > 160 {
		t.Fatalf("HardwareLabel rune count = %d > 160: %q", rc, subLongHW.HardwareLabel)
	}

	mem64 := int64(64) << 30
	subDedup, err := ProjectStudioRun(runDir, StudioRunInput{
		Model:                   "Test-Model",
		BundleLabel:             "zh-smoke · 3.1.0",
		EngineFamily:            "llama-cpp",
		EngineBackend:           "metal",
		MachineGPU:              "apple m4 max",
		MachineCPU:              "Apple M4 Max",
		MachineMemoryTotalBytes: &mem64,
	}, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectStudioRun integrated dedup: %v", err)
	}
	if strings.Count(strings.ToLower(subDedup.HardwareLabel), "apple m4 max") != 1 {
		t.Fatalf("integrated chip duplicated in HardwareLabel: %q", subDedup.HardwareLabel)
	}

	nanV, posInf, negInf := math.NaN(), math.Inf(1), math.Inf(-1)
	negOne, negZero, zeroF := -1.0, math.Copysign(0, -1), 0.0
	overflowMem, maxF := float64(math.MaxInt64), math.MaxFloat64
	outTPS := 42.5
	negCtx, zeroCtx := int64(-1024), int64(0)
	minI64, maxI64 := int64(math.MinInt64), int64(math.MaxInt64)

	metricCases := []struct {
		name            string
		in              StudioRunInput
		wantSpeedMetric string
		wantSpeedTPS    *float64
	}{
		{
			name: "nan_and_neg_metrics_sanitized",
			in: StudioRunInput{
				Model:                 "Test-Model",
				BundleLabel:           "zh-smoke · 3.1.0",
				EngineFamily:          "llama-cpp",
				EngineBackend:         "metal",
				MachineCPU:            "Apple M4",
				DecodeTokensPerSecond: &nanV,
				OutputTokensPerSecond: &negOne,
				SampledPeakRSSBytes:   &nanV,
				SampledPeakGPUBytes:   &negOne,
				LatencyP50Ms:          &nanV,
				LatencyP95Ms:          &negOne,
				ContextSize:           &negCtx,
				QualityComplete:       true,
				QualityNumerator:      &minI64,
				QualityDenominator:    &maxI64,
			},
			wantSpeedMetric: "decode_tps",
		},
		{
			name: "inf_overflow_and_zero_ctx_sanitized_with_output_tps_fallback",
			in: StudioRunInput{
				Model:                 "Test-Model",
				BundleLabel:           "zh-smoke · 3.1.0",
				EngineFamily:          "llama-cpp",
				EngineBackend:         "metal",
				MachineCPU:            "Apple M4",
				DecodeTokensPerSecond: &posInf,
				OutputTokensPerSecond: &outTPS,
				SampledPeakRSSBytes:   &overflowMem,
				SampledPeakGPUBytes:   &maxF,
				LatencyP50Ms:          &posInf,
				LatencyP95Ms:          &negInf,
				ContextSize:           &zeroCtx,
			},
			wantSpeedMetric: "output_tps",
			wantSpeedTPS:    &outTPS,
		},
		{
			name: "neg_inf_and_zero_speeds_sanitized",
			in: StudioRunInput{
				Model:                 "Test-Model",
				BundleLabel:           "zh-smoke · 3.1.0",
				EngineFamily:          "llama-cpp",
				EngineBackend:         "metal",
				MachineCPU:            "Apple M4",
				DecodeTokensPerSecond: &negZero,
				OutputTokensPerSecond: &zeroF,
				SampledPeakRSSBytes:   &negInf,
				SampledPeakGPUBytes:   &posInf,
				LatencyP50Ms:          &negOne,
				LatencyP95Ms:          &nanV,
			},
			wantSpeedMetric: "decode_tps",
		},
	}

	for _, tc := range metricCases {
		t.Run(tc.name, func(t *testing.T) {
			sub, err := ProjectStudioRun(runDir, tc.in, ProjectOptions{})
			if err != nil {
				t.Fatalf("ProjectStudioRun(%s): %v", tc.name, err)
			}
			if sub.SpeedMetric != tc.wantSpeedMetric {
				t.Fatalf("SpeedMetric = %q, want %q", sub.SpeedMetric, tc.wantSpeedMetric)
			}
			if tc.wantSpeedTPS == nil {
				if sub.SpeedTPS != nil || sub.DecodeTPS != nil || sub.OutputTPS != nil {
					t.Fatalf("expected nil speed metrics, got speed=%v decode=%v output=%v", sub.SpeedTPS, sub.DecodeTPS, sub.OutputTPS)
				}
			} else if sub.SpeedTPS == nil || *sub.SpeedTPS != *tc.wantSpeedTPS || sub.DecodeTPS != nil || sub.OutputTPS == nil || *sub.OutputTPS != *tc.wantSpeedTPS {
				t.Fatalf("expected output_tps fallback %v, got speed=%v decode=%v output=%v", *tc.wantSpeedTPS, sub.SpeedTPS, sub.DecodeTPS, sub.OutputTPS)
			}
			if sub.PeakMemBytes != nil || sub.PeakGPUMemBytes != nil || sub.LatencyP50Ms != nil || sub.LatencyP95Ms != nil || sub.ContextSize != nil {
				t.Fatalf("expected sanitized nil metrics, got mem=%v gpu=%v p50=%v p95=%v ctx=%v", sub.PeakMemBytes, sub.PeakGPUMemBytes, sub.LatencyP50Ms, sub.LatencyP95Ms, sub.ContextSize)
			}
			if sub.Passed != nil || sub.Total != nil || sub.PassRate != nil {
				t.Fatalf("expected nil quality, got passed=%v total=%v rate=%v", sub.Passed, sub.Total, sub.PassRate)
			}
			if _, err := json.Marshal(sub); err != nil {
				t.Fatalf("json.Marshal(%s) failed: %v", tc.name, err)
			}
		})
	}

	for _, badVis := range []string{"PUBLIC", "ANONYMOUS", " public ", "hidden", "private"} {
		if _, err := ProjectStudioRun(runDir, StudioRunInput{
			Model: "Test-Model", BundleLabel: "zh-smoke · 3.1.0", EngineFamily: "llama-cpp", EngineBackend: "metal",
		}, ProjectOptions{Visibility: badVis, TruncateNote: true}); err == nil {
			t.Errorf("ProjectStudioRun accepted invalid visibility %q", badVis)
		}
	}
}
