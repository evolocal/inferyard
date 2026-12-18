package reporting

import (
	"testing"

	"inferyard/internal/analysis"
)

func gpuSample(phase string, value any) map[string]any {
	return map[string]any{
		"metric_name": "service_gpu_memory", "phase": phase, "clock_id": "c",
		"source": "nvidia-smi:query-compute-apps:used_memory", "unit": "bytes", "value": value,
	}
}

func TestDashboardSampledPeakGPUMemory(t *testing.T) {
	rss := map[string]any{"metric_name": "service_rss", "phase": "formal", "clock_id": "c", "source": "psutil", "value": int64(4 << 30)}
	dash := DashboardView(map[string]any{}, nil, []map[string]any{
		rss, gpuSample("formal", int64(5<<30)), gpuSample("formal", int64(6<<30)), gpuSample("formal", nil), gpuSample("residual", int64(9<<30)),
	})
	if dash["sampled_peak_gpu_memory_bytes"] != float64(6<<30) || dash["sampled_peak_gpu_memory_reason"] != nil {
		t.Fatalf("gpu peak = %v (%v)", dash["sampled_peak_gpu_memory_bytes"], dash["sampled_peak_gpu_memory_reason"])
	}
	if dash["sampled_peak_rss_bytes"] != float64(4<<30) {
		t.Fatalf("rss peak changed: %v", dash["sampled_peak_rss_bytes"])
	}

	dash = DashboardView(map[string]any{}, nil, []map[string]any{rss})
	if dash["sampled_peak_gpu_memory_bytes"] != nil || dash["sampled_peak_gpu_memory_reason"] != "resource_samples_missing" {
		t.Fatalf("no GPU samples: %v (%v)", dash["sampled_peak_gpu_memory_bytes"], dash["sampled_peak_gpu_memory_reason"])
	}
}

func TestValidateStudioGPUMemoryPair(t *testing.T) {
	base := func(extra map[string]any) map[string]any {
		dash := map[string]any{
			"quality":                         map[string]any{"numerator": int64(0), "denominator": int64(0), "excluded": int64(0), "complete": false, "reason": "x"},
			"latency":                         map[string]any{"sample_count": int64(0), "excluded": int64(0)},
			"sampled_peak_rss_bytes":          nil,
			"sampled_peak_rss_reason":         "resource_samples_missing",
			"sampled_minimum_available_bytes": nil,
			"minimum_available_reason":        "resource_samples_missing",
		}
		for k, v := range extra {
			dash[k] = v
		}
		return map[string]any{"dashboard": dash, "requests": []any{}}
	}
	cases := []struct {
		name  string
		extra map[string]any
		ok    bool
	}{
		{"legacy absent", nil, true},
		{"value", map[string]any{"sampled_peak_gpu_memory_bytes": float64(1), "sampled_peak_gpu_memory_reason": nil}, true},
		{"missing with reason", map[string]any{"sampled_peak_gpu_memory_bytes": nil, "sampled_peak_gpu_memory_reason": "resource_samples_missing"}, true},
		{"value without reason key", map[string]any{"sampled_peak_gpu_memory_bytes": float64(1)}, false},
		{"null without reason", map[string]any{"sampled_peak_gpu_memory_bytes": nil, "sampled_peak_gpu_memory_reason": nil}, false},
		{"value and reason", map[string]any{"sampled_peak_gpu_memory_bytes": float64(1), "sampled_peak_gpu_memory_reason": "x"}, false},
	}
	for _, tc := range cases {
		err := validateStudioRunSemantics(base(tc.extra), "runs[0]")
		if (err == nil) != tc.ok {
			t.Fatalf("%s: err=%v", tc.name, err)
		}
	}
}

func TestProfileViewMachineGPUAndSchemaValidation(t *testing.T) {
	makeData := func(gpu any) *analysis.TrialData {
		return &analysis.TrialData{
			Config: map[string]any{
				"model":  map[string]any{"display_name": "SmolLM2 135M"},
				"engine": map[string]any{"adapter": "llama_cpp_server_v1", "backend": "cuda", "family": "llama-cpp"},
			},
			EnvironmentStart: map[string]any{
				"cpu_model":          "Intel Core i9-14900K",
				"logical_cpus":       int64(32),
				"memory_total_bytes": int64(64) << 30,
				"gpu":                gpu,
			},
		}
	}

	cases := []struct {
		name    string
		gpu     any
		wantGPU string
		wantKey bool
	}{
		{
			name: "nvidia cuda single gpu",
			gpu: map[string]any{
				"backend": "cuda",
				"source":  "nvidia-smi",
				"devices": []any{map[string]any{"name": "NVIDIA GeForce RTX 4090"}},
			},
			wantGPU: "NVIDIA GeForce RTX 4090",
			wantKey: true,
		},
		{
			name: "nvidia cuda dual identical gpus",
			gpu: map[string]any{
				"backend": "cuda",
				"devices": []any{
					map[string]any{"name": "NVIDIA GeForce RTX 4090"},
					map[string]any{"name": "NVIDIA GeForce RTX 4090"},
				},
			},
			wantGPU: "2x NVIDIA GeForce RTX 4090",
			wantKey: true,
		},
		{
			name: "apple silicon metal",
			gpu: map[string]any{
				"backend": "metal",
				"status":  "observed",
				"devices": []any{map[string]any{"name": "Apple M4 Max"}},
			},
			wantGPU: "Apple M4 Max",
			wantKey: true,
		},
		{
			name:    "cpu only not_used omits gpu key",
			gpu:     map[string]any{"backend": "not_used", "reason": "cpu_only_scope"},
			wantKey: false,
		},
		{
			name:    "nil gpu omits gpu key",
			gpu:     nil,
			wantKey: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prof := ProfileView(makeData(tc.gpu))
			machine := asMap(prof["machine"])
			got, hasKey := machine["gpu"]
			if hasKey != tc.wantKey {
				t.Fatalf("machine gpu key present=%v, want %v (machine=%#v)", hasKey, tc.wantKey, machine)
			}
			if tc.wantKey && got != tc.wantGPU {
				t.Fatalf("machine[gpu] = %v, want %q", got, tc.wantGPU)
			}
		})
	}

	doc := map[string]any{
		"schema_version": analysis.SchemaVersion,
		"kind":           StudioReportKind,
		"runs": []any{
			map[string]any{
				"source":     map[string]any{"run_id": "gpu-run-1", "path": "/runs/gpu-run-1"},
				"model":      "SmolLM2 135M",
				"threads":    int64(8),
				"diagnostic": false,
				"facets":     map[string]any{"bundle_label": "zh-smoke · 3.1.0"},
				"profile": ProfileView(makeData(map[string]any{
					"backend": "cuda",
					"devices": []any{map[string]any{"name": "NVIDIA GeForce RTX 4090"}},
				})),
				"summary": map[string]any{
					"completion_rate": map[string]any{"numerator": int64(0), "denominator": int64(0), "excluded": int64(0)},
					"stop_reason":     "plan_finished",
				},
				"dashboard": map[string]any{
					"quality":                         map[string]any{"numerator": int64(0), "denominator": int64(0), "excluded": int64(0), "complete": true, "reason": nil},
					"categories":                      []any{},
					"latency":                         map[string]any{"sample_count": int64(0), "excluded": int64(0), "min": nil, "p50": nil, "p95": nil, "max": nil},
					"sampled_peak_rss_bytes":          nil,
					"sampled_peak_rss_reason":         "resource_samples_missing",
					"sampled_minimum_available_bytes": nil,
					"minimum_available_reason":        "resource_samples_missing",
				},
				"requests": []any{},
			},
		},
	}
	if err := validateStudioReportDoc(doc); err != nil {
		t.Fatalf("validateStudioReportDoc with profile.machine.gpu failed: %v", err)
	}
}
