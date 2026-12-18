package remotenode

import (
	"testing"
)

func TestLiveRunTailerLiveBatchPreservesTypewriterAndLastSeq(t *testing.T) {
	tailer := newLiveRunTailer(t.TempDir())
	changed, prog, pts := tailer.applyLiveBatch(
		[]map[string]any{
			{
				"seq": int64(1), "phase": "formal", "request_id": "req-1",
				"utc": "2026-12-18T00:00:00Z", "event_type": "request_started",
				"data": map[string]any{"case_id": "c1", "plan_index": int64(0)},
			},
			{
				"seq": int64(0), "phase": "formal", "request_id": "req-1",
				"event_type": "content", "data": map[string]any{"text": "stream-"},
			},
			{
				"seq": int64(0), "phase": "formal", "request_id": "req-1",
				"event_type": "content", "data": map[string]any{"text": "preview"},
			},
		},
		[]map[string]any{
			{
				"seq": int64(1), "phase": "formal", "request_id": "req-1",
				"metric_name": "service_rss", "collector": "test", "source": "proc",
				"clock_id": "clk-1", "unit": "bytes", "semantics": "instant",
				"utc": "2026-12-18T00:00:01Z",
				"read_started_ns": int64(1_000_000_000), "read_finished_ns": int64(1_001_000_000),
				"value": int64(67108864), "missing_reason": nil,
			},
		},
	)
	if !changed {
		t.Fatal("expected changed == true")
	}
	if prog["last_seq"] != 1 {
		t.Fatalf("last_seq = %#v, want 1 (live-only seq=0 deltas must not reset last_seq)", prog["last_seq"])
	}
	cases, _ := prog["cases"].([]map[string]any)
	if len(cases) != 1 || cases[0]["response"] != "stream-preview" {
		t.Fatalf("unexpected live cases: %#v", cases)
	}
	if len(pts) != 1 || pts[0]["value"] != float64(67108864) {
		t.Fatalf("unexpected resource points: %#v", pts)
	}
}
