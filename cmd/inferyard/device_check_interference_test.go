package main

import (
	"strings"
	"testing"
)

func TestFormatDeviceHumanProcessInterference(t *testing.T) {
	baseHW := map[string]any{
		"platform":               "Darwin",
		"architecture":           "arm64",
		"cpu_model":              "Apple M4",
		"logical_cpus":           10,
		"memory_total_bytes":     int64(16 << 30),
		"memory_available_bytes": int64(4 << 30),
		"disk_free_bytes":        int64(100 << 30),
		"disk_path":              "/tmp",
		"gpu": map[string]any{
			"devices": []map[string]any{{
				"name":            "Apple M4",
				"memory_kind":     "shared_host",
				"metal_supported": true,
			}},
		},
	}

	withInterference := commandResult{
		Command:      "device-check",
		Status:       "inspected",
		Completeness: "complete",
		Details: map[string]any{
			"hardware": baseHW,
			"models":   []map[string]any{},
			"recommendation": map[string]any{
				"status": "blocked",
				"reason": "no_local_model",
			},
			"platform_capabilities": map[string]any{"live_single_run": true, "live_experiments": true},
			"process_interference": map[string]any{
				"status":        "ok",
				"total_matched": 5,
				"truncated":     true,
				"processes": []map[string]any{
					{
						"name":             "Ollama",
						"reasons":          []string{"ai_runtime", "gpu_memory"},
						"gpu_memory_bytes": int64(6 << 30),
						"rss_bytes":        int64(2 << 30),
						"cpu_percent":      2.0, // below 5% and not high_cpu -> omitted
					},
					{
						"name":        "Google Chrome",
						"reasons":     []string{"high_memory", "high_cpu"},
						"rss_bytes":   int64(3 << 30),
						"cpu_percent": 32.4,
					},
				},
			},
		},
	}

	out := formatDeviceHuman(withInterference)
	for _, want := range []string{
		"干扰提示：发现 5 个可能影响测评的本地进程（以下显示前 2 项）",
		"Ollama（其他 AI/推理服务，占用显存，显存 6.00 GiB，进程内存 2.00 GiB）",
		"Google Chrome（高内存占用，高 CPU 占用，进程内存 3.00 GiB，CPU 32%）",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("expected human output to contain %q\ngot:\n%s", want, out)
		}
	}
	if strings.Contains(out, "CPU 2%") {
		t.Fatalf("did not expect low non-high_cpu percentage in output:\n%s", out)
	}

	clean := commandResult{
		Command:      "device-check",
		Status:       "inspected",
		Completeness: "complete",
		Details: map[string]any{
			"hardware":              baseHW,
			"models":                []map[string]any{},
			"recommendation":        map[string]any{"status": "blocked", "reason": "no_local_model"},
			"platform_capabilities": map[string]any{"live_single_run": true, "live_experiments": true},
			"process_interference": map[string]any{
				"status":        "ok",
				"total_matched": 0,
				"truncated":     false,
				"processes":     []map[string]any{},
			},
		},
	}
	if strings.Contains(formatDeviceHuman(clean), "干扰提示") {
		t.Fatalf("did not expect interference notice when clean:\n%s", formatDeviceHuman(clean))
	}
}
