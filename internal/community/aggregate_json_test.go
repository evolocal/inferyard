package community

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestAggregateEntryUnmarshalFractionalMemoryBytes(t *testing.T) {
	raw := `{
		"artifact_id": "qwen3-8b-q4",
		"hardware_class": "apple-m4-max-64gb",
		"engine": "llama-cpp",
		"backend": "metal",
		"suite": "agent-interaction",
		"bundle_version": "2.0.0",
		"scorer_version": "phase2.v3",
		"reasoning_mode": "off",
		"speed_metric": "decode_tps",
		"median_tps": 44.5,
		"sample_count": 2,
		"contributor_count": 2,
		"updated_at": "2026-12-30T00:00:00Z",
		"median_peak_mem_bytes": 1610612735.5,
		"median_peak_gpu_mem_bytes": 1001.5,
		"agent_id": "dima",
		"context_tier": 204800
	}`

	var entry AggregateEntry
	if err := json.Unmarshal([]byte(raw), &entry); err != nil {
		t.Fatalf("unmarshal fractional aggregate: %v", err)
	}
	if entry.MedianPeakMemBytes == nil || *entry.MedianPeakMemBytes != 1610612736 {
		t.Fatalf("MedianPeakMemBytes=%v want 1610612736", entry.MedianPeakMemBytes)
	}
	if entry.MedianPeakGPUMemBytes == nil || *entry.MedianPeakGPUMemBytes != 1002 {
		t.Fatalf("MedianPeakGPUMemBytes=%v want 1002", entry.MedianPeakGPUMemBytes)
	}
	if entry.AgentID != "dima" || entry.ContextTier != 204800 {
		t.Fatalf("agent_id=%q context_tier=%d", entry.AgentID, entry.ContextTier)
	}

	out, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("marshal aggregate: %v", err)
	}
	if !strings.Contains(string(out), `"median_peak_mem_bytes":1610612736`) ||
		!strings.Contains(string(out), `"median_peak_gpu_mem_bytes":1002`) {
		t.Fatalf("expected integer serialization, got %s", string(out))
	}
}

func TestAggregateEntryUnmarshalMemoryEdgeCases(t *testing.T) {
	t.Run("integers_exponent_null_and_omitted", func(t *testing.T) {
		cases := []struct {
			name    string
			payload string
			wantMem *int64
			wantGPU *int64
		}{
			{
				name:    "exact_large_int64",
				payload: `{"artifact_id":"a","median_peak_mem_bytes":9007199254740993,"median_peak_gpu_mem_bytes":0}`,
				wantMem: i64p(9007199254740993),
				wantGPU: i64p(0),
			},
			{
				name:    "scientific_and_neg_zero",
				payload: `{"artifact_id":"a","median_peak_mem_bytes":1.5e3,"median_peak_gpu_mem_bytes":-0.0}`,
				wantMem: i64p(1500),
				wantGPU: i64p(0),
			},
			{
				name:    "explicit_nulls",
				payload: `{"artifact_id":"a","median_peak_mem_bytes":null,"median_peak_gpu_mem_bytes":null}`,
				wantMem: nil,
				wantGPU: nil,
			},
			{
				name:    "omitted",
				payload: `{"artifact_id":"a"}`,
				wantMem: nil,
				wantGPU: nil,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var got AggregateEntry
				if err := json.Unmarshal([]byte(tc.payload), &got); err != nil {
					t.Fatalf("unmarshal failed: %v", err)
				}
				if (got.MedianPeakMemBytes == nil) != (tc.wantMem == nil) ||
					(got.MedianPeakMemBytes != nil && *got.MedianPeakMemBytes != *tc.wantMem) {
					t.Fatalf("mem=%v want %v", got.MedianPeakMemBytes, tc.wantMem)
				}
				if (got.MedianPeakGPUMemBytes == nil) != (tc.wantGPU == nil) ||
					(got.MedianPeakGPUMemBytes != nil && *got.MedianPeakGPUMemBytes != *tc.wantGPU) {
					t.Fatalf("gpu=%v want %v", got.MedianPeakGPUMemBytes, tc.wantGPU)
				}
			})
		}
	})

	t.Run("rejects_invalid_and_negative_values", func(t *testing.T) {
		badPayloads := []string{
			`{"artifact_id":"a","median_peak_mem_bytes":-1}`,
			`{"artifact_id":"a","median_peak_mem_bytes":-0.5}`,
			`{"artifact_id":"a","median_peak_gpu_mem_bytes":-100.5}`,
			`{"artifact_id":"a","median_peak_mem_bytes":"1001.5"}`,
			`{"artifact_id":"a","median_peak_mem_bytes":true}`,
			`{"artifact_id":"a","median_peak_mem_bytes":[]}`,
			`{"artifact_id":"a","median_peak_mem_bytes":1e30}`,
			`{"artifact_id":"a","median_peak_mem_bytes":9223372036854775808.0}`,
		}
		for _, raw := range badPayloads {
			var got AggregateEntry
			if err := json.Unmarshal([]byte(raw), &got); err == nil {
				t.Fatalf("expected error for %s, got %+v", raw, got)
			}
		}
	})
}

func TestFetchPublicBenchmarksFallbackPreservesContextTierAndLegacyFallback(t *testing.T) {
	t.Run("edge_404_fallback_preserves_context_tier_order_and_cache", func(t *testing.T) {
		resetPublicBenchmarksEdgeCache()
		var gotSelect, gotOrder string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/functions/v1/public-benchmarks":
				w.WriteHeader(http.StatusNotFound)
			case "/rest/v1/public_community_aggregates":
				gotSelect = r.URL.Query().Get("select")
				gotOrder = r.URL.Query().Get("order")
				cols := strings.Split(gotSelect, ",")
				row := map[string]any{
					"artifact_id":           "qwen3-coder-30b-q4",
					"hardware_class":        "apple-m4-max-64gb",
					"engine":                "llama-cpp",
					"backend":               "metal",
					"suite":                 "agent-interaction",
					"bundle_version":        "2.0.0",
					"scorer_version":        "phase2.v3",
					"reasoning_mode":        "off",
					"speed_metric":          "decode_tps",
					"median_tps":            44.5,
					"sample_count":          2,
					"contributor_count":     2,
					"updated_at":            "2026-12-30T00:00:00Z",
					"median_peak_mem_bytes": 1610612735.5,
					"agent_id":              "dima",
					"context_tier":          204800,
				}
				filtered := make(map[string]any, len(cols))
				for _, col := range cols {
					if val, ok := row[col]; ok {
						filtered[col] = val
					}
				}
				raw, _ := json.Marshal([]map[string]any{filtered})
				w.Header().Set("Content-Range", "0-0/1")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(raw)
			case "/rest/v1/public_benchmark_submissions":
				w.Header().Set("Content-Range", "*/0")
				_, _ = w.Write([]byte("[]"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
		t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "test-pub-key")
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())

		res, err := FetchPublicBenchmarks(context.Background(), srv.Client())
		if err != nil {
			t.Fatalf("FetchPublicBenchmarks: %v", err)
		}
		if !slices.Contains(strings.Split(gotSelect, ","), "context_tier") {
			t.Fatalf("fallback select missing context_tier: %q", gotSelect)
		}
		if !strings.Contains(gotOrder, ",context_tier.asc") {
			t.Fatalf("fallback order missing context_tier.asc: %q", gotOrder)
		}
		if len(res.Aggregates) != 1 || res.Aggregates[0].ContextTier != 204800 || res.Aggregates[0].AgentID != "dima" {
			t.Fatalf("unexpected fallback aggregates: %+v", res.Aggregates)
		}
		if res.Aggregates[0].MedianPeakMemBytes == nil || *res.Aggregates[0].MedianPeakMemBytes != 1610612736 {
			t.Fatalf("unexpected rounded median memory: %v", res.Aggregates[0].MedianPeakMemBytes)
		}
		cached := LoadCachedPublicBenchmarksAggregates()
		if len(cached) != 1 || cached[0].ContextTier != 204800 || cached[0].AgentID != "dima" {
			t.Fatalf("cached aggregates lost context_tier: %+v", cached)
		}
	})

	t.Run("legacy_view_missing_context_tier_falls_back_cleanly", func(t *testing.T) {
		resetPublicBenchmarksEdgeCache()
		var orders []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/functions/v1/public-benchmarks":
				w.WriteHeader(http.StatusNotFound)
			case "/rest/v1/public_community_aggregates":
				sel := r.URL.Query().Get("select")
				ord := r.URL.Query().Get("order")
				orders = append(orders, ord)
				if strings.Contains(sel, "context_tier") || strings.Contains(ord, "context_tier") {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"code":"42703","message":"column context_tier does not exist"}`))
					return
				}
				w.Header().Set("Content-Range", "0-0/1")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte(`[{"artifact_id":"qwen3-coder-30b-q4","hardware_class":"apple-m4-max-64gb","engine":"llama-cpp","backend":"metal","suite":"agent-interaction","bundle_version":"2.0.0","scorer_version":"phase2.v3","reasoning_mode":"off","speed_metric":"decode_tps","median_tps":44.5,"sample_count":2,"contributor_count":2,"updated_at":"2026-12-30T00:00:00Z","median_peak_mem_bytes":1001.5,"agent_id":"dima"}]`))
			case "/rest/v1/public_benchmark_submissions":
				w.Header().Set("Content-Range", "*/0")
				_, _ = w.Write([]byte("[]"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
		t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "test-pub-key")
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())

		res, err := FetchPublicBenchmarks(context.Background(), srv.Client())
		if err != nil {
			t.Fatalf("FetchPublicBenchmarks legacy fallback: %v", err)
		}
		if len(orders) < 2 || !strings.Contains(orders[0], "context_tier.asc") || strings.Contains(orders[len(orders)-1], "context_tier") {
			t.Fatalf("unexpected fallback order sequence: %v", orders)
		}
		if len(res.Aggregates) != 1 || res.Aggregates[0].AgentID != "dima" || res.Aggregates[0].MedianPeakMemBytes == nil || *res.Aggregates[0].MedianPeakMemBytes != 1002 {
			t.Fatalf("unexpected legacy fallback result: %+v", res.Aggregates)
		}
	})
}
