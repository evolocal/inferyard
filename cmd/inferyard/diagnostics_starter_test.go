package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestFormatStarterFrontierLinesDistinguishesEstimatedSpeed(t *testing.T) {
	st := map[string]any{
		"status":        "recommended",
		"reason":        "pareto_frontier_hardware_fit",
		"quality_floor": 0.70,
		"frontier": []map[string]any{
			{
				"engine":                   "llama-cpp",
				"backend":                  "cpu",
				"model_title":              "Ternary-Bonsai-2.5-27B-PTQ1_0 (GGUF)",
				"estimated_ram_bytes":      int64(8 << 30),
				"estimated_download_bytes": int64(6 << 30),
				"roles":                    []string{"best_quality"},
				"benchmark": map[string]any{
					"passed":       113,
					"total":        120,
					"pass_rate":    113.0 / 120.0,
					"speed_tps":    4.5,
					"speed_metric": "estimated_tps",
				},
			},
		},
	}
	var lines []string
	formatStarterFrontierLines(st, func(format string, args ...any) {
		lines = append(lines, fmt.Sprintf(format, args...))
	})
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "估算 4.5 tok/s") || strings.Contains(joined, "输出 4.5 tok/s") {
		t.Fatalf("expected estimated_tps labeled as 估算 (not 输出), got:\n%s", joined)
	}
}
