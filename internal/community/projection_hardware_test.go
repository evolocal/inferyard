package community

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/contracts/timing"
)

func writeJSONLFile(t *testing.T, path string, rows []map[string]any) []byte {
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
	raw := []byte(sb.String())
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return raw
}

func writeLayout2FallbackSealedRun(
	t *testing.T,
	runDir string,
	backend string,
	obsRows []map[string]any,
	envRows []map[string]any,
	studioDoc map[string]any,
) {
	t.Helper()
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]any{}
	addFile := func(name string, raw []byte, derived bool) {
		if err := os.WriteFile(filepath.Join(runDir, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		files[name] = map[string]any{
			"sha256":  hashBytesHex(raw),
			"bytes":   len(raw),
			"derived": derived,
		}
	}

	inputs := map[string]any{
		"schema_version":          3,
		"evidence_layout_version": 2,
		"run_id":                  filepath.Base(runDir),
		"documents": map[string]any{
			"run": map[string]any{
				"payload": map[string]any{
					"run_id":              filepath.Base(runDir),
					"trial_id":            "t-1",
					"kind":                "run",
					"relation":            "initial",
					"diagnostic":          false,
					"definition_versions": map[string]any{"scoring": "phase2.v3"},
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
			"selection": map[string]any{"payload": map[string]any{"case_ids": []any{"c1"}}},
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
						"backend": backend,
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
	addFile("inputs.json", append(inputsRaw, '\n'), false)

	eventsRaw := writeJSONLFile(t, filepath.Join(runDir, "events.jsonl"), []map[string]any{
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
	files["events.jsonl"] = map[string]any{"sha256": hashBytesHex(eventsRaw), "bytes": len(eventsRaw), "derived": false}

	if obsRows != nil {
		obsRaw := writeJSONLFile(t, filepath.Join(runDir, "observations.jsonl"), obsRows)
		files["observations.jsonl"] = map[string]any{"sha256": hashBytesHex(obsRaw), "bytes": len(obsRaw), "derived": false}
	}
	if envRows != nil {
		envRaw := writeJSONLFile(t, filepath.Join(runDir, "environment.jsonl"), envRows)
		files["environment.jsonl"] = map[string]any{"sha256": hashBytesHex(envRaw), "bytes": len(envRaw), "derived": false}
	}

	manifestRaw, err := json.Marshal(map[string]any{
		"schema_version": 3,
		"run_id":         filepath.Base(runDir),
		"sealed":         true,
		"files":          files,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), manifestRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	if studioDoc != nil {
		if err := os.MkdirAll(filepath.Join(runDir, "report"), 0o755); err != nil {
			t.Fatal(err)
		}
		sRaw, err := json.Marshal(studioDoc)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runDir, "report", "studio.json"), sRaw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFormatHardwareLabelDeduplicatesIntegratedChipAndPreservesDiscreteGPU(t *testing.T) {
	mem64 := int64(64) << 30
	cases := []struct {
		name string
		gpu  string
		cpu  string
		ram  string
		mem  *int64
		want string
	}{
		{
			name: "apple silicon identical cpu and gpu",
			gpu:  "Apple M4 Max",
			cpu:  "Apple M4 Max",
			mem:  &mem64,
			want: "Apple M4 Max · 64GB",
		},
		{
			name: "apple silicon gpu suffix deduped",
			gpu:  "Apple M4 Max GPU",
			cpu:  "Apple M4 Max",
			ram:  "64 GB",
			want: "Apple M4 Max · 64 GB",
		},
		{
			name: "apple silicon case insensitive dedup",
			gpu:  "apple m4 max",
			cpu:  "Apple M4 Max",
			mem:  &mem64,
			want: "Apple M4 Max · 64GB",
		},
		{
			name: "discrete nvidia gpu preserved with cpu",
			gpu:  "NVIDIA GeForce RTX 4090",
			cpu:  "Intel Core i9-14900K",
			mem:  &mem64,
			want: "NVIDIA GeForce RTX 4090 · Intel Core i9-14900K · 64GB",
		},
		{
			name: "discrete amd gpu preserved with amd cpu",
			gpu:  "AMD Radeon RX 7900 XTX",
			cpu:  "AMD Ryzen 9 7950X",
			mem:  &mem64,
			want: "AMD Radeon RX 7900 XTX · AMD Ryzen 9 7950X · 64GB",
		},
		{
			name: "cpu only omits gpu",
			gpu:  "",
			cpu:  "AMD EPYC 9654",
			mem:  &mem64,
			want: "AMD EPYC 9654 · 64GB",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatHardwareLabel(tc.gpu, tc.cpu, tc.ram, tc.mem, ""); got != tc.want {
				t.Fatalf("formatHardwareLabel(%q, %q, %q) = %q, want %q", tc.gpu, tc.cpu, tc.ram, got, tc.want)
			}
		})
	}
}

func TestReadFallbackObservationsHandlesStructuredGPUAndSnapshotEnvelope(t *testing.T) {
	t.Run("non-string gpu types never drop cpu or memory", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			gpuVal  any
			wantGPU string
		}{
			{
				name: "cuda object",
				gpuVal: map[string]any{
					"backend": "cuda",
					"source":  "nvidia-smi",
					"devices": []any{map[string]any{"name": "NVIDIA GeForce RTX 5090"}},
				},
				wantGPU: "NVIDIA GeForce RTX 5090",
			},
			{
				name: "not_used object",
				gpuVal: map[string]any{
					"backend": "not_used",
					"reason":  "cpu_only_scope",
				},
				wantGPU: "",
			},
			{
				name: "not_observed object",
				gpuVal: map[string]any{
					"backend": "not_observed",
					"reason":  "backend_requires_service_binding",
				},
				wantGPU: "",
			},
			{
				name:    "array gpu value",
				gpuVal:  []any{"unexpected"},
				wantGPU: "",
			},
			{
				name:    "null gpu value",
				gpuVal:  nil,
				wantGPU: "",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				writeJSONLFile(t, filepath.Join(dir, "observations.jsonl"), []map[string]any{
					{
						"kind":  "environment",
						"stage": "start",
						"payload": map[string]any{
							"cpu_model":          "Intel Core i9-14900K",
							"memory_total_bytes": int64(64) << 30,
							"gpu":                tc.gpuVal,
						},
					},
				})
				cpu, mem, gpu, _, _ := readFallbackObservations(dir, "", "")
				if cpu != "Intel Core i9-14900K" {
					t.Fatalf("cpu = %q, want Intel Core i9-14900K", cpu)
				}
				if mem == nil || *mem != int64(64)<<30 {
					t.Fatalf("mem = %v, want %d", mem, int64(64)<<30)
				}
				if gpu != tc.wantGPU {
					t.Fatalf("gpu = %q, want %q", gpu, tc.wantGPU)
				}
			})
		}
	})

	t.Run("environment.start.json supports structured gpu object", func(t *testing.T) {
		dir := t.TempDir()
		raw, err := json.Marshal(map[string]any{
			"cpu_model":          "AMD Ryzen 9 9950X",
			"memory_total_bytes": int64(128) << 30,
			"gpu": map[string]any{
				"backend": "cuda",
				"devices": []any{
					map[string]any{"name": "NVIDIA GeForce RTX 4090"},
					map[string]any{"name": "NVIDIA GeForce RTX 4090"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "environment.start.json"), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		cpu, mem, gpu, _, _ := readFallbackObservations(dir, "", "")
		if cpu != "AMD Ryzen 9 9950X" || mem == nil || *mem != int64(128)<<30 || gpu != "2x NVIDIA GeForce RTX 4090" {
			t.Fatalf("got cpu=%q mem=%v gpu=%q", cpu, mem, gpu)
		}
	})

	t.Run("environment.jsonl nested snapshot key fallback", func(t *testing.T) {
		dir := t.TempDir()
		writeJSONLFile(t, filepath.Join(dir, "environment.jsonl"), []map[string]any{
			{
				"monotonic_ns": int64(1000),
				"phase":        "formal",
				"snapshot": map[string]any{
					"cpu_model":          "AMD Ryzen 9 7950X",
					"memory_total_bytes": int64(64) << 30,
					"gpu": map[string]any{
						"backend": "hip",
						"source":  "sysfs_drm",
						"devices": []any{map[string]any{"name": "AMD Radeon RX 7900 XTX"}},
					},
				},
			},
		})
		cpu, mem, gpu, _, _ := readFallbackObservations(dir, "", "")
		if cpu != "AMD Ryzen 9 7950X" || mem == nil || *mem != int64(64)<<30 || gpu != "AMD Radeon RX 7900 XTX" {
			t.Fatalf("snapshot fallback got cpu=%q mem=%v gpu=%q", cpu, mem, gpu)
		}
	})
}

func TestProjectRunDirRealFormatSealedRunsHardware(t *testing.T) {
	cases := []struct {
		name      string
		backend   string
		obsRows   []map[string]any
		envRows   []map[string]any
		wantLabel string
		wantClass string
	}{
		{
			name:    "nvidia cuda discrete gpu in observations",
			backend: "cuda",
			obsRows: []map[string]any{
				{
					"kind":  "environment",
					"stage": "start",
					"payload": map[string]any{
						"cpu_model":          "Intel Core i9-14900K",
						"memory_total_bytes": int64(64) << 30,
						"gpu": map[string]any{
							"backend": "cuda",
							"source":  "nvidia-smi",
							"devices": []any{map[string]any{"index": 0, "vendor": "nvidia", "name": "NVIDIA GeForce RTX 4090"}},
						},
					},
				},
			},
			wantLabel: "NVIDIA GeForce RTX 4090 · Intel Core i9-14900K · 64GB",
			wantClass: "nvidia-geforce-rtx-4090-intel-core-i9-14900k-64gb",
		},
		{
			name:    "amd hip discrete gpu in observations",
			backend: "hip",
			obsRows: []map[string]any{
				{
					"kind":  "environment",
					"stage": "start",
					"payload": map[string]any{
						"cpu_model":          "AMD Ryzen 9 7950X",
						"memory_total_bytes": int64(64) << 30,
						"gpu": map[string]any{
							"backend": "hip",
							"source":  "sysfs_drm",
							"devices": []any{map[string]any{"index": 0, "vendor": "amd", "name": "AMD Radeon RX 7900 XTX"}},
						},
					},
				},
			},
			wantLabel: "AMD Radeon RX 7900 XTX · AMD Ryzen 9 7950X · 64GB",
			wantClass: "amd-radeon-rx-7900-xtx-amd-ryzen-9-7950x-64gb",
		},
		{
			name:    "apple silicon metal deduped with cpu",
			backend: "metal",
			obsRows: []map[string]any{
				{
					"kind":  "environment",
					"stage": "start",
					"payload": map[string]any{
						"cpu_model":          "Apple M4 Max",
						"memory_total_bytes": int64(64) << 30,
						"gpu": map[string]any{
							"backend": "metal",
							"status":  "observed",
							"source":  "iokit:IOAccelerator",
							"devices": []any{map[string]any{"vendor": "apple", "name": "Apple M4 Max", "metal_supported": true}},
						},
					},
				},
			},
			wantLabel: "Apple M4 Max · 64GB",
			wantClass: "apple-m4-max-64gb",
		},
		{
			name:    "linux cpu only not_used gpu still preserves cpu and ram",
			backend: "cpu",
			obsRows: []map[string]any{
				{
					"kind":  "environment",
					"stage": "start",
					"payload": map[string]any{
						"cpu_model":          "AMD EPYC 9654",
						"memory_total_bytes": int64(128) << 30,
						"gpu":                map[string]any{"backend": "not_used", "reason": "cpu_only_scope"},
					},
				},
			},
			wantLabel: "AMD EPYC 9654 · 128GB",
			wantClass: "amd-epyc-9654-128gb",
		},
		{
			name:    "environment.jsonl nested snapshot fallback without observations",
			backend: "cuda",
			envRows: []map[string]any{
				{
					"monotonic_ns": int64(5000),
					"phase":        "formal",
					"snapshot": map[string]any{
						"cpu_model":          "Intel Xeon w9-3495X",
						"memory_total_bytes": int64(256) << 30,
						"gpu": map[string]any{
							"backend": "cuda",
							"devices": []any{
								map[string]any{"name": "NVIDIA RTX 6000 Ada"},
								map[string]any{"name": "NVIDIA RTX 6000 Ada"},
							},
						},
					},
				},
			},
			wantLabel: "2x NVIDIA RTX 6000 Ada · Intel Xeon w9-3495X · 256GB",
			wantClass: "2x-nvidia-rtx-6000-ada-intel-xeon-w9-3495x-256gb",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runDir := filepath.Join(t.TempDir(), "sealed-hw-run")
			writeLayout2FallbackSealedRun(t, runDir, tc.backend, tc.obsRows, tc.envRows, nil)
			payload, err := ProjectRunDir(runDir, ProjectOptions{})
			if err != nil {
				t.Fatalf("ProjectRunDir: %v", err)
			}
			if payload.HardwareLabel != tc.wantLabel {
				t.Fatalf("HardwareLabel = %q, want %q", payload.HardwareLabel, tc.wantLabel)
			}
			if payload.HardwareClass != tc.wantClass {
				t.Fatalf("HardwareClass = %q, want %q", payload.HardwareClass, tc.wantClass)
			}
		})
	}
}

func TestProjectStudioRunMachineGPUAndLegacyBackfill(t *testing.T) {
	runDir := filepath.Join(t.TempDir(), "studio-gpu-run")
	mem64 := int64(64) << 30
	obsRows := []map[string]any{
		{
			"kind":  "environment",
			"stage": "start",
			"payload": map[string]any{
				"cpu_model":          "Intel Core i9-14900K",
				"memory_total_bytes": mem64,
				"gpu": map[string]any{
					"backend": "cuda",
					"source":  "nvidia-smi",
					"devices": []any{map[string]any{"name": "NVIDIA GeForce RTX 4090"}},
				},
			},
		},
	}
	legacyStudioDoc := map[string]any{
		"kind": "studio-report.v1",
		"runs": []any{
			map[string]any{
				"source": map[string]any{"run_id": "studio-gpu-run"},
				"model":  "SmolLM2 135M Instruct",
				"facets": map[string]any{"bundle_label": "zh-smoke-v3 · 3.1.0"},
				"profile": map[string]any{
					"engine":  map[string]any{"family": "llama-cpp", "backend": "cuda"},
					"machine": map[string]any{"cpu": "Intel Core i9-14900K", "memory_total_bytes": mem64},
				},
				"dashboard": map[string]any{
					"quality":    map[string]any{"numerator": 1, "denominator": 1, "excluded": 0, "complete": true},
					"throughput": map[string]any{"decode_tokens_per_second": 95.0},
				},
			},
		},
	}
	writeLayout2FallbackSealedRun(t, runDir, "cuda", obsRows, nil, legacyStudioDoc)

	// 1. ProjectRunDir reading legacy studio.json (without machine.gpu) backfills discrete GPU from observations.jsonl.
	fromDisk, err := ProjectRunDir(runDir, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectRunDir(legacy studio.json): %v", err)
	}
	wantLabel := "NVIDIA GeForce RTX 4090 · Intel Core i9-14900K · 64GB"
	if fromDisk.HardwareLabel != wantLabel {
		t.Fatalf("ProjectRunDir legacy backfill HardwareLabel = %q, want %q", fromDisk.HardwareLabel, wantLabel)
	}

	// 2. ProjectStudioRun with explicit MachineGPU uses it directly.
	num, den := int64(1), int64(1)
	tps := 95.0
	withGPU, err := ProjectStudioRun(runDir, StudioRunInput{
		Model:                   "SmolLM2 135M Instruct",
		BundleLabel:             "zh-smoke-v3 · 3.1.0",
		EngineFamily:            "llama-cpp",
		EngineBackend:           "cuda",
		MachineGPU:              "NVIDIA GeForce RTX 5090",
		MachineCPU:              "Intel Core i9-14900K",
		MachineMemoryTotalBytes: &mem64,
		DecodeTokensPerSecond:   &tps,
		QualityComplete:         true,
		QualityNumerator:        &num,
		QualityDenominator:      &den,
	}, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectStudioRun(with MachineGPU): %v", err)
	}
	if want := "NVIDIA GeForce RTX 5090 · Intel Core i9-14900K · 64GB"; withGPU.HardwareLabel != want {
		t.Fatalf("withGPU.HardwareLabel = %q, want %q", withGPU.HardwareLabel, want)
	}

	// 3. ProjectStudioRun without MachineGPU (or with all machine fields empty) backfills from observations.jsonl.
	withoutGPU, err := ProjectStudioRun(runDir, StudioRunInput{
		Model:                   "SmolLM2 135M Instruct",
		BundleLabel:             "zh-smoke-v3 · 3.1.0",
		EngineFamily:            "llama-cpp",
		EngineBackend:           "cuda",
		MachineCPU:              "Intel Core i9-14900K",
		MachineMemoryTotalBytes: &mem64,
		DecodeTokensPerSecond:   &tps,
		QualityComplete:         true,
		QualityNumerator:        &num,
		QualityDenominator:      &den,
	}, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectStudioRun(without MachineGPU): %v", err)
	}
	if withoutGPU.HardwareLabel != wantLabel {
		t.Fatalf("withoutGPU.HardwareLabel = %q, want %q", withoutGPU.HardwareLabel, wantLabel)
	}

	allEmpty, err := ProjectStudioRun(runDir, StudioRunInput{
		Model:                 "SmolLM2 135M Instruct",
		BundleLabel:           "zh-smoke-v3 · 3.1.0",
		EngineFamily:          "llama-cpp",
		EngineBackend:         "cuda",
		DecodeTokensPerSecond: &tps,
		QualityComplete:       true,
		QualityNumerator:      &num,
		QualityDenominator:    &den,
	}, ProjectOptions{})
	if err != nil {
		t.Fatalf("ProjectStudioRun(empty machine): %v", err)
	}
	if allEmpty.HardwareLabel != wantLabel {
		t.Fatalf("allEmpty.HardwareLabel = %q, want %q", allEmpty.HardwareLabel, wantLabel)
	}
}
