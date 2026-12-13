package community

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestStudioReportMetricsPresentAndAbsent(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))

	full := filepath.Join(tmp, "run-full")
	writeTestSealedRun(t, full, testSealedRunOpts{
		complete: true,
		dashExtra: map[string]any{
			"throughput":                    map[string]any{"decode_tokens_per_second": 72.4, "output_tokens_per_second": 60.5},
			"latency":                       map[string]any{"p50": 812.5, "p95": 1500.25},
			"sampled_peak_gpu_memory_bytes": 6_442_450_944,
		},
		runExtra: map[string]any{"context_size": 8192},
	})
	res, err := SubmitRunDir(context.Background(), full, ProjectOptions{}, true, nil)
	if err != nil {
		t.Fatalf("SubmitRunDir full: %v", err)
	}
	sub := res.Submission
	if sub.SpeedMetric != "decode_tps" || *sub.SpeedTPS != 72.4 {
		t.Fatalf("speed changed: %s %v", sub.SpeedMetric, sub.SpeedTPS)
	}
	if *sub.PeakGPUMemBytes != 6_442_450_944 || *sub.DecodeTPS != 72.4 || *sub.OutputTPS != 60.5 ||
		*sub.LatencyP50Ms != 812.5 || *sub.LatencyP95Ms != 1500.25 || *sub.ContextSize != 8192 {
		t.Fatalf("unexpected metrics: %+v", sub)
	}

	bare := filepath.Join(tmp, "run-bare")
	writeTestSealedRun(t, bare, testSealedRunOpts{complete: true})
	res, err = SubmitRunDir(context.Background(), bare, ProjectOptions{}, true, nil)
	if err != nil {
		t.Fatalf("SubmitRunDir bare: %v", err)
	}
	raw, _ := json.Marshal(res.Submission)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	for _, key := range []string{"peak_gpu_mem_bytes", "output_tps", "latency_p50_ms", "latency_p95_ms", "context_size"} {
		v, ok := doc[key]
		if !ok || v != nil {
			t.Fatalf("%s = %v (present=%v), want null", key, v, ok)
		}
	}
	if doc["decode_tps"] != 72.4 {
		t.Fatalf("decode_tps = %v", doc["decode_tps"])
	}
}
