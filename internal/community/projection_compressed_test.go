package community

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

const testMiB = 1024 * 1024

func TestCompressedSealedRunVerifyAndFallbackProjection(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "compressed-fallback-run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}

	inputs := map[string]any{
		"schema_version":          3,
		"evidence_layout_version": 2,
		"run_id":                  "run-gz-01",
		"documents": map[string]any{
			"run": map[string]any{
				"payload": map[string]any{
					"run_id":     "run-gz-01",
					"trial_id":   "t-1",
					"kind":       "run",
					"relation":   "initial",
					"diagnostic": false,
				},
			},
			"plan": map[string]any{
				"payload": map[string]any{
					"trials": []any{map[string]any{"trial_id": "t-1", "workload_id": "w-1"}},
					"experiment": map[string]any{
						"workloads": []any{
							map[string]any{"workload_id": "w-1", "protocol": map[string]any{"kind": "fixed"}},
						},
					},
				},
			},
			"selection": map[string]any{
				"payload": map[string]any{"case_ids": []any{"c1"}},
			},
			"bundle": map[string]any{
				"payload": map[string]any{
					"bundle_id": "zh-smoke-v3",
					"version":   "3.1.0",
					"cases":     []any{map[string]any{"case_id": "c1", "category": "qa"}},
				},
			},
			"config": map[string]any{
				"payload": map[string]any{
					"model": map[string]any{
						"display_name": "SmolLM2 135M Instruct",
						"local_path":   "/models/SmolLM2-135M-Instruct-Q4_K_M.gguf",
					},
					"engine": map[string]any{
						"adapter": "llama_cpp_server_v1",
						"family":  "llama-cpp",
						"backend": "metal",
					},
					"generation": map[string]any{"reasoning_mode": "off"},
				},
			},
		},
	}
	inputsRaw, err := json.Marshal(inputs)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "inputs.json"), append(inputsRaw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	writeLines := func(name string, rows []map[string]any) {
		t.Helper()
		var sb strings.Builder
		for _, r := range rows {
			b, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			sb.Write(b)
			sb.WriteByte('\n')
		}
		if err := os.WriteFile(filepath.Join(runDir, name), []byte(sb.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeLines("events.jsonl", []map[string]any{
		{"event_type": "request_started", "phase": "formal", "request_id": "r1", "data": map[string]any{"plan_index": 0}},
		{
			"event_type": "engine_timings", "phase": "formal", "request_id": "r1",
			"data": map[string]any{
				"definition":   timing.ServerDefinition,
				"final":        true,
				"speculative":  false,
				"predicted_n":  51,
				"predicted_ms": 1000.0,
			},
		},
		{
			"event_type": "request_finished", "phase": "formal", "request_id": "r1",
			"data": map[string]any{
				"execution_state":   "completed",
				"t_send_ns":         int64(1_000_000_000),
				"t_terminal_ns":     int64(2_000_000_000),
				"completion_tokens": int64(51),
				"token_source":      "endpoint.usage",
				"token_scope":       "completion_tokens",
			},
		},
		{
			"event_type": "score", "phase": "formal", "request_id": "r1",
			"data": map[string]any{"quality_state": "pass", "scorer_version": "phase2.v3"},
		},
		{"event_type": "run_stopped", "phase": "formal", "data": map[string]any{"reason": "plan_finished"}},
	})
	writeLines("memory.jsonl", []map[string]any{
		{
			"clock_id": "c0", "metric_name": "service_rss", "source": "proc", "scope": "service",
			"unit": "bytes", "value": float64(512 * testMiB), "monotonic_ns": int64(1_500_000_000),
		},
		{
			"clock_id": "c0", "metric_name": "service_gpu_memory", "source": "metal", "scope": "service",
			"unit": "bytes", "value": float64(256 * testMiB), "monotonic_ns": int64(1_500_000_000),
		},
	})
	writeLines("observations.jsonl", []map[string]any{
		{
			"kind": "environment", "stage": "start",
			"payload": map[string]any{
				"cpu_model":          "Apple M4 Max",
				"memory_total_bytes": int64(64 * 1024 * testMiB),
				"gpu":                "Apple M4 Max GPU",
				"ram_label":          "64 GB",
			},
		},
	})
	writeLines("environment.jsonl", []map[string]any{
		{"cpu_model": "Apple M4 Max"},
	})

	if err := evidence.CompressTopLevelJSONL(runDir); err != nil {
		t.Fatalf("CompressTopLevelJSONL: %v", err)
	}
	for _, base := range []string{"events.jsonl", "memory.jsonl", "observations.jsonl", "environment.jsonl"} {
		if _, err := os.Lstat(filepath.Join(runDir, base)); !os.IsNotExist(err) {
			t.Fatalf("expected plain %s removed", base)
		}
	}

	entries, err := os.ReadDir(runDir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]any{}
	for _, ent := range entries {
		sha, sz, err := evidence.SHA256File(filepath.Join(runDir, ent.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[ent.Name()] = map[string]any{"sha256": sha, "bytes": sz, "derived": false}
	}
	manRaw, err := json.Marshal(map[string]any{
		"schema_version": 3,
		"sealed":         true,
		"files":          files,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), append(manRaw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := VerifyManifestAndHash(runDir); err != nil {
		t.Fatalf("VerifyManifestAndHash(compressed): %v", err)
	}

	payload, err := ProjectRunDir(runDir, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectRunDir(compressed): %v", err)
	}
	if payload.ScorerVersion != "phase2.v3" || payload.Suite != "zh-smoke" {
		t.Fatalf("unexpected scorer/suite from compressed run: %+v", payload)
	}
	if payload.Passed == nil || *payload.Passed != 1 || payload.Total == nil || *payload.Total != 1 {
		t.Fatalf("unexpected quality from compressed run: passed=%v total=%v", payload.Passed, payload.Total)
	}
	if payload.SpeedMetric != "decode_tps" || payload.SpeedTPS == nil || math.Abs(*payload.SpeedTPS-50.0) > 1e-9 {
		t.Fatalf("unexpected decode TPS from compressed run: metric=%q tps=%v", payload.SpeedMetric, payload.SpeedTPS)
	}
	if payload.PeakMemBytes == nil || *payload.PeakMemBytes != 512*testMiB {
		t.Fatalf("unexpected peak memory from compressed run: %v", payload.PeakMemBytes)
	}
	if !strings.Contains(payload.HardwareLabel, "Apple M4 Max") {
		t.Fatalf("expected hardware label from compressed observations, got %q", payload.HardwareLabel)
	}

	// Tampering compressed events.jsonl.gz must be caught by VerifyManifestAndHash.
	evGZ := filepath.Join(runDir, "events.jsonl.gz")
	rawGZ, err := os.ReadFile(evGZ)
	if err != nil {
		t.Fatal(err)
	}
	rawGZ[len(rawGZ)-1] ^= 0x01
	if err := os.WriteFile(evGZ, rawGZ, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyManifestAndHash(runDir); err == nil || !strings.Contains(err.Error(), "original_evidence_hash_mismatch") {
		t.Fatalf("expected original_evidence_hash_mismatch on tampered gz, got %v", err)
	}
}
