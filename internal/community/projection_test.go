package community

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf16"
	"unicode/utf8"
)

func TestProjectRunNormalizesBundleBindsFrozenModelAndReadsScoreEvent(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "run-01")
	writeTestSealedRun(t, runDir, testSealedRunOpts{
		artifactID:  "SmolLM2 135M Instruct",
		mode:        "",
		bundleLabel: "zh-core-v3 · 3.1.0",
		complete:    true,
		inputsDoc: map[string]any{
			"documents": map[string]any{
				"run": map[string]any{"payload": map[string]any{"definition_versions": map[string]any{"scoring": "phase2.v2"}}},
				"config": map[string]any{
					"payload": map[string]any{
						"generation": map[string]any{"reasoning_mode": "on"},
						"model": map[string]any{
							"display_name": "SmolLM2 135M Instruct",
							"local_path":   "/Users/alice/.inferyard/models/SmolLM2-135M-Instruct-Q4_K_M.gguf",
							"repo":         "local",
						},
					},
				},
			},
		},
		eventsLines: []map[string]any{
			{"event_type": "score", "data": map[string]any{"scorer_version": "phase2.v1"}},
		},
	})
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(tmp, "auth.json"))

	payload, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "anonymous", Note: "AC power"})
	if err != nil {
		t.Fatalf("ProjectRunDir: %v", err)
	}
	if payload.SchemaVersion != SubmissionSchemaVersion || payload.ArtifactID != "model-smollm2-135m" || payload.BindingConfidence != "catalog_matched" {
		t.Fatalf("unexpected binding: %+v", payload)
	}
	if payload.ModelSourceRef != "SmolLM2-135M-Instruct-Q4_K_M.gguf" || strings.Contains(payload.ModelSourceRef, "/Users/") {
		t.Fatalf("unsafe model_source_ref: %q", payload.ModelSourceRef)
	}
	if payload.Suite != "zh-core" || payload.BundleVersion != "3.1.0" || payload.ScorerVersion != "phase2.v2" || payload.ReasoningMode != "on" {
		t.Fatalf("unexpected workload metadata: %+v", payload)
	}
	if payload.SpeedMetric != "decode_tps" || payload.SpeedTPS == nil || math.Abs(*payload.SpeedTPS-72.4) > 1e-9 {
		t.Fatalf("unexpected speed: %+v", payload)
	}
	if payload.Passed == nil || *payload.Passed != 108 || payload.Total == nil || *payload.Total != 120 {
		t.Fatalf("unexpected quality: %+v", payload)
	}
	if payload.Visibility != "anonymous" || payload.Note != "AC power" {
		t.Fatalf("unexpected vis/note: %+v", payload)
	}

	preview, err := SubmitRunDir(context.Background(), runDir, ProjectOptions{}, true, nil)
	if err != nil || preview.Status != "previewed" || preview.Submission.ArtifactID != "model-smollm2-135m" {
		t.Fatalf("unexpected dry-run preview: %+v err=%v", preview, err)
	}
}

func TestIncompleteQualityUTF16LimitAndPassRateRounding(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "run-incomplete")
	writeTestSealedRun(t, runDir, testSealedRunOpts{
		bundleLabel: "zh-smoke-v3 · 3.0.0",
		complete:    false,
		eventsLines: []map[string]any{
			{"event_type": "score", "data": map[string]any{"scorer_version": "phase2.v1"}},
		},
	})
	payload, err := ProjectRunDir(runDir, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectRunDir incomplete: %v", err)
	}
	if payload.Suite != "zh-smoke" || payload.ScorerVersion != "phase2.v1" || payload.Passed != nil || payload.Total != nil || payload.PassRate != nil {
		t.Fatalf("unexpected incomplete projection: %+v", payload)
	}
	if _, err := ProjectRunDir(runDir, ProjectOptions{Note: strings.Repeat("😀", 141)}); err == nil || !strings.Contains(err.Error(), "280 UTF-16") {
		t.Fatalf("expected 280 UTF-16 error, got %v", err)
	}
	truncated, err := ProjectRunDir(runDir, ProjectOptions{Note: strings.Repeat("😀", 145), TruncateNote: true})
	if err != nil || !utf8.ValidString(truncated.Note) || len(utf16.Encode([]rune(truncated.Note))) != 280 {
		t.Fatalf("expected safe 280 UTF-16 truncation, got len=%d valid=%v err=%v", len(utf16.Encode([]rune(truncated.Note))), utf8.ValidString(truncated.Note), err)
	}

	roundDir := filepath.Join(tmp, "run-round")
	writeTestSealedRun(t, roundDir, testSealedRunOpts{complete: true, passed: 7, total: 13})
	rp, err := ProjectRunDir(roundDir, ProjectOptions{})
	if err != nil || rp.PassRate == nil || *rp.PassRate != 0.538462 {
		t.Fatalf("expected 7/13 pass_rate 0.538462, got %+v err=%v", rp.PassRate, err)
	}
	num, den := int64(7), int64(13)
	sp, err := ProjectStudioRun(roundDir, StudioRunInput{
		Model:              "model-qwen3-0.6b-q8",
		BundleLabel:        "zh-core-v3 · 3.1.0",
		EngineFamily:       "llama-cpp",
		EngineBackend:      "metal",
		QualityComplete:    true,
		QualityNumerator:   &num,
		QualityDenominator: &den,
	}, ProjectOptions{TruncateNote: true})
	if err != nil || sp.PassRate == nil || *sp.PassRate != 0.538462 {
		t.Fatalf("ProjectStudioRun 7/13 pass_rate = %v (want 0.538462), err=%v", sp.PassRate, err)
	}
	if _, err := ProjectStudioRun(roundDir, StudioRunInput{Diagnostic: true}, ProjectOptions{TruncateNote: true}); err == nil || !strings.Contains(err.Error(), "diagnostic_run_not_eligible") {
		t.Fatalf("expected diagnostic_run_not_eligible, got %v", err)
	}
}

func TestWindowsPathsLeadingDotStemAndManifestSecurity(t *testing.T) {
	tmp := t.TempDir()
	matchedDir := filepath.Join(tmp, "win-matched")
	writeTestSealedRun(t, matchedDir, testSealedRunOpts{
		artifactID: "SmolLM2 135M Instruct",
		complete:   true,
		inputsDoc: map[string]any{
			"documents": map[string]any{
				"config": map[string]any{
					"payload": map[string]any{
						"model": map[string]any{
							"display_name": "SmolLM2 135M Instruct",
							"local_path":   `C:\Users\alice\Models\SmolLM2-135M-Instruct-Q4_K_M.gguf`,
							"repo":         "local",
						},
					},
				},
			},
		},
	})
	matched, err := ProjectRunDir(matchedDir, ProjectOptions{})
	if err != nil || matched.ArtifactID != "model-smollm2-135m" || matched.BindingConfidence != "catalog_matched" || matched.ModelSourceRef != "SmolLM2-135M-Instruct-Q4_K_M.gguf" {
		t.Fatalf("unexpected windows matched binding: %+v err=%v", matched, err)
	}

	customDir := filepath.Join(tmp, "win-custom")
	writeTestSealedRun(t, customDir, testSealedRunOpts{
		artifactID: "Custom Local",
		complete:   true,
		inputsDoc: map[string]any{
			"documents": map[string]any{
				"config": map[string]any{
					"payload": map[string]any{
						"model": map[string]any{
							"display_name": "Custom Local",
							"local_path":   `C:\Users\alice\Models\custom-local.gguf`,
							"repo":         "local",
						},
					},
				},
			},
		},
	})
	custom, err := ProjectRunDir(customDir, ProjectOptions{})
	if err != nil || custom.ArtifactID != "custom-local" || custom.BindingConfidence != "unmatched_local" || custom.ModelSourceRef != "custom-local.gguf" {
		t.Fatalf("unexpected windows custom binding: %+v err=%v", custom, err)
	}
	if got := portableStem("/tmp/.hidden.gguf"); got != ".hidden.gguf" {
		t.Fatalf("portableStem leading-dot = %q, want .hidden.gguf", got)
	}

	unsealed := filepath.Join(tmp, "unsealed")
	_ = os.MkdirAll(unsealed, 0o755)
	if _, err := ProjectRunDir(unsealed, ProjectOptions{}); err == nil || !strings.Contains(err.Error(), "run_not_sealed_missing_manifest") {
		t.Fatalf("expected run_not_sealed_missing_manifest, got %v", err)
	}

	badSchema := filepath.Join(tmp, "bad-schema")
	_ = os.MkdirAll(badSchema, 0o755)
	_ = os.WriteFile(filepath.Join(badSchema, "events.jsonl"), []byte("\n"), 0o644)
	badMan, _ := json.Marshal(map[string]any{
		"schema_version": 2,
		"sealed":         true,
		"files":          map[string]any{"events.jsonl": map[string]any{"sha256": hashBytesHex([]byte("\n")), "bytes": 1, "derived": false}},
	})
	_ = os.WriteFile(filepath.Join(badSchema, "manifest.json"), badMan, 0o644)
	if _, err := VerifyManifestAndHash(badSchema); err == nil {
		t.Fatalf("expected schema_version != 3 rejection")
	}

	reqDir := filepath.Join(tmp, "legacy-req")
	_ = os.MkdirAll(reqDir, 0o755)
	_ = os.WriteFile(filepath.Join(reqDir, "requests.jsonl"), []byte("\n"), 0o644)
	reqMan, _ := json.Marshal(map[string]any{
		"schema_version": 3,
		"sealed":         true,
		"files":          map[string]any{"requests.jsonl": map[string]any{"sha256": hashBytesHex([]byte("\n")), "bytes": 1, "derived": true}},
	})
	_ = os.WriteFile(filepath.Join(reqDir, "manifest.json"), reqMan, 0o644)
	if _, err := VerifyManifestAndHash(reqDir); err == nil || !strings.Contains(err.Error(), "requests.jsonl") {
		t.Fatalf("expected requests.jsonl rejection, got %v", err)
	}

	travDir := filepath.Join(tmp, "traversal")
	_ = os.MkdirAll(travDir, 0o755)
	travMan, _ := json.Marshal(map[string]any{
		"schema_version": 3,
		"sealed":         true,
		"files":          map[string]any{"../outside.txt": map[string]any{"sha256": strings.Repeat("0", 64), "bytes": 0, "derived": false}},
	})
	_ = os.WriteFile(filepath.Join(travDir, "manifest.json"), travMan, 0o644)
	if _, err := VerifyManifestAndHash(travDir); err == nil {
		t.Fatalf("expected path traversal rejection")
	}

	if runtime.GOOS != "windows" {
		outside := filepath.Join(tmp, "secret.txt")
		_ = os.WriteFile(outside, []byte("secret"), 0o644)
		symDir := filepath.Join(tmp, "symlink-escape")
		_ = os.MkdirAll(symDir, 0o755)
		_ = os.Symlink(outside, filepath.Join(symDir, "events.jsonl"))
		symMan, _ := json.Marshal(map[string]any{
			"schema_version": 3,
			"sealed":         true,
			"files":          map[string]any{"events.jsonl": map[string]any{"sha256": hashBytesHex([]byte("secret")), "bytes": 6, "derived": false}},
		})
		_ = os.WriteFile(filepath.Join(symDir, "manifest.json"), symMan, 0o644)
		if _, err := VerifyManifestAndHash(symDir); err == nil || !strings.Contains(err.Error(), "unsafe_evidence_symlink") {
			t.Fatalf("expected unsafe_evidence_symlink, got %v", err)
		}
	}
}

func TestValidateVisibilityAndNoteWithTruncateNote(t *testing.T) {
	longNote := strings.Repeat("😀", 145)
	for _, tc := range []struct {
		vis     string
		wantVis string
		wantErr bool
	}{
		{vis: "", wantVis: "public"},
		{vis: "public", wantVis: "public"},
		{vis: "anonymous", wantVis: "anonymous"},
		{vis: "anonymus", wantErr: true},
		{vis: "private", wantErr: true},
	} {
		gotVis, gotNote, err := validateVisibilityAndNote(ProjectOptions{
			Visibility:   tc.vis,
			Note:         longNote,
			TruncateNote: true,
		})
		if tc.wantErr {
			if err == nil || !strings.Contains(err.Error(), "visibility must be 'public' or 'anonymous'") {
				t.Fatalf("visibility=%q with TruncateNote=true: expected visibility error, got vis=%q note=%q err=%v", tc.vis, gotVis, gotNote, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("visibility=%q with TruncateNote=true: unexpected error: %v", tc.vis, err)
		}
		if gotVis != tc.wantVis {
			t.Fatalf("visibility=%q: got %q, want %q", tc.vis, gotVis, tc.wantVis)
		}
		if !utf8.ValidString(gotNote) || len(utf16.Encode([]rune(gotNote))) != MaxNoteUnits {
			t.Fatalf("visibility=%q: expected truncated note length %d, got %d valid=%v", tc.vis, MaxNoteUnits, len(utf16.Encode([]rune(gotNote))), utf8.ValidString(gotNote))
		}
	}
}
