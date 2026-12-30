package community

import (
	"encoding/json"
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
		"bundle_version": "1.0.0",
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
