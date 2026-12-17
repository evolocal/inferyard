package matrix

import (
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func writeStartupParamsObs(t *testing.T, runDir string, compressed bool, payload map[string]any) {
	t.Helper()
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", runDir, err)
	}
	row := map[string]any{
		"kind":    "startup_parameters",
		"stage":   "pre_idle",
		"payload": payload,
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal obs row: %v", err)
	}
	raw = append(raw, '\n')
	if !compressed {
		if err := os.WriteFile(filepath.Join(runDir, "observations.jsonl"), raw, 0o644); err != nil {
			t.Fatalf("write observations.jsonl: %v", err)
		}
		return
	}
	f, err := os.Create(filepath.Join(runDir, "observations.jsonl.gz"))
	if err != nil {
		t.Fatalf("create observations.jsonl.gz: %v", err)
	}
	gz := gzip.NewWriter(f)
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		_ = f.Close()
		t.Fatalf("gzip write: %v", err)
	}
	if err := gz.Close(); err != nil {
		_ = f.Close()
		t.Fatalf("gzip close: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("file close: %v", err)
	}
}

func TestCollectTrialTuningEvidenceStartupParamsLossyAndReadTrial(t *testing.T) {
	t.Run("observed kv quant in gzipped observations triggers lossy and verified status", func(t *testing.T) {
		runDir := filepath.Join(t.TempDir(), "run-gz")
		writeStartupParamsObs(t, runDir, true, map[string]any{
			"definition": "startup-parameters.v1",
			"family":     "llama-cpp",
			"parameters": map[string]any{
				"kv_cache_type_v": map[string]any{"requested": "q4_0", "observed": "q4_0", "status": "verified"},
			},
			"summary": map[string]any{
				"verified_count": 1, "observed_count": 0, "mismatch_count": 0, "unverified_count": 0,
			},
		})
		ev := collectTrialTuningEvidence("llama-cpp", nil, runDir, nil)
		if ev.Lossy == nil || !*ev.Lossy {
			t.Fatalf("expected lossy=true from observed kv_cache_type_v, got %+v", ev)
		}
		if !slices.Equal(ev.LossyReasons, []string{"kv_cache_quantized:v=q4_0"}) {
			t.Fatalf("unexpected lossy_reasons: %v", ev.LossyReasons)
		}
		if ev.StartupParamsStatus == nil || *ev.StartupParamsStatus != "verified" {
			t.Fatalf("expected startup_params_status=verified, got %v", ev.StartupParamsStatus)
		}
		if ev.StartupParamsMismatchCount == nil || *ev.StartupParamsMismatchCount != 0 {
			t.Fatalf("expected mismatch_count=0, got %v", ev.StartupParamsMismatchCount)
		}
		if ev.NoiseStatus != nil {
			t.Fatalf("expected nil noise_status on mock dir without sealed run, got %v", *ev.NoiseStatus)
		}
	})

	t.Run("unverified and mismatch status priority and nil on absent obs", func(t *testing.T) {
		unvDir := filepath.Join(t.TempDir(), "run-unv")
		writeStartupParamsObs(t, unvDir, false, map[string]any{
			"family": "llama-cpp",
			"parameters": map[string]any{
				"flash_attention": map[string]any{"requested": "on", "observed": nil, "status": "unverified"},
				"context_size":    map[string]any{"requested": "4096", "observed": "4096", "status": "verified"},
			},
			"summary": map[string]any{
				"verified_count": 1, "observed_count": 0, "mismatch_count": 0, "unverified_count": 1,
			},
		})
		evUnv := collectTrialTuningEvidence("llama-cpp", []string{"-fa", "on"}, unvDir, nil)
		if evUnv.Lossy == nil || *evUnv.Lossy {
			t.Fatalf("expected lossless -fa on, got %+v", evUnv)
		}
		if evUnv.StartupParamsStatus == nil || *evUnv.StartupParamsStatus != "unverified" ||
			evUnv.StartupParamsMismatchCount == nil || *evUnv.StartupParamsMismatchCount != 0 {
			t.Fatalf("unexpected unverified summary: %+v", evUnv)
		}

		noObs := collectTrialTuningEvidence("llama-cpp", []string{"-ctk", "q8_0"}, filepath.Join(t.TempDir(), "missing"), nil)
		if noObs.Lossy == nil || !*noObs.Lossy || !slices.Equal(noObs.LossyReasons, []string{"kv_cache_quantized:k=q8_0"}) {
			t.Fatalf("expected ClassifyArgs fallback for missing dir, got %+v", noObs)
		}
		if noObs.StartupParamsStatus != nil || noObs.StartupParamsMismatchCount != nil || noObs.NoiseStatus != nil {
			t.Fatalf("expected nil startup/noise on missing dir, got %+v", noObs)
		}
	})

	t.Run("real sealed trial directory populates noise_status via analysis.ReadTrial", func(t *testing.T) {
		sealedFixture := filepath.Join("..", "reporting", "testdata", "sealed_run_b")
		if _, err := os.Stat(sealedFixture); err != nil {
			t.Skipf("sealed fixture unavailable: %v", err)
		}
		ev := collectTrialTuningEvidence("llama-cpp", nil, sealedFixture, nil)
		if ev.NoiseStatus == nil || *ev.NoiseStatus == "" {
			t.Fatalf("expected real ReadTrial measurement_context to produce noise_status, got %+v", ev)
		}
	})
}
