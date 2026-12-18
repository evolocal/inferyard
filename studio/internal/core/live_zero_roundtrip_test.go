package core

import (
	"encoding/json"
	"inferyard/internal/evidence"
	"inferyard/studio/internal/inferyard"
	"testing"
)

func TestLiveRunMonitorZeroRoundtripAndLiveOnlyContentDeltas(t *testing.T) {
	inputs, err := json.Marshal(map[string]any{
		"documents": map[string]any{
			"config": map[string]any{
				"payload": map[string]any{
					"telemetry": map[string]any{"interval_ms": 1000},
				},
			},
			"bundle": map[string]any{
				"payload": map[string]any{
					"cases": []any{
						map[string]any{"case_id": "c1", "category": "qa", "prompt": "Q1", "reference_answer": "A1"},
					},
				},
			},
			"selection": map[string]any{
				"payload": map[string]any{
					"case_ids": []any{"c1"},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	inbox := newLiveEventInbox()
	emitter := newInboxLiveEmitter(inbox)
	agg := newAggregate(inputs)

	// Push request_started (seq=1), two live-only content deltas (seq=0), memory sample (int64 Go map), and request_finished (seq=2).
	emitter.Emit("trial_event", map[string]any{
		"run_id": "run-live-1",
		"row": map[string]any{
			"seq": int64(1), "phase": "formal", "request_id": "req-1",
			"utc": "2026-12-18T00:00:00Z", "event_type": "request_started",
			"data": map[string]any{"case_id": "c1", "plan_index": int64(0)},
		},
	})
	emitter.Emit("trial_event", map[string]any{
		"run_id": "run-live-1",
		"row": map[string]any{
			"seq": int64(0), "phase": "formal", "request_id": "req-1",
			"event_type": "content", "data": map[string]any{"text": "Hello "},
		},
	})
	emitter.Emit("trial_event", map[string]any{
		"run_id": "run-live-1",
		"row": map[string]any{
			"seq": int64(0), "phase": "formal", "request_id": "req-1",
			"event_type": "content", "data": map[string]any{"text": "world"},
		},
	})
	emitter.Emit("memory_sample", map[string]any{
		"run_id": "run-live-1",
		"row": map[string]any{
			"seq": int64(1), "phase": "formal", "request_id": "req-1",
			"metric_name": "service_rss", "collector": "test", "source": "proc",
			"clock_id": "clk-1", "unit": "bytes", "semantics": "instant",
			"utc": "2026-12-18T00:00:01Z",
			"read_started_ns": int64(1_000_000_000), "read_finished_ns": int64(1_001_000_000),
			"value": int64(104857600), "missing_reason": nil,
		},
	})

	evs := inbox.drain()
	if len(evs) != 4 {
		t.Fatalf("expected 4 inbox events, got %d", len(evs))
	}
	for i, ev := range evs {
		if ev.rowMap == nil || len(ev.Row) != 0 {
			t.Fatalf("event[%d] should pass map directly without JSON encoding: rowMap=%v len(Row)=%d", i, ev.rowMap != nil, len(ev.Row))
		}
	}

	mon := &liveRunMonitor{agg: agg, inbox: inbox}
	mon.handleTrialEvent(evs[0])
	mon.handleTrialEvent(evs[1])
	mon.handleTrialEvent(evs[2])
	if agg.Progress.LastSeq != 1 {
		t.Fatalf("live-only content deltas must not overwrite LastSeq: got %d, want 1", agg.Progress.LastSeq)
	}
	if str(agg.Progress.Cases[0].Response) != "Hello world" {
		t.Fatalf("live typewriter preview = %q, want %q", str(agg.Progress.Cases[0].Response), "Hello world")
	}

	pts := agg.resourceMap(1, evs[3].rowMap)
	if len(pts) != 1 || pts[0].Value == nil || *pts[0].Value != 104857600 || pts[0].ReadStartedNs != 1_000_000_000 {
		t.Fatalf("direct resourceMap parse failed: %+v", pts)
	}

	// Finish the request (seq=2) with int64 timestamps.
	emitter.Emit("trial_event", map[string]any{
		"run_id": "run-live-1",
		"row": map[string]any{
			"seq": int64(2), "phase": "formal", "request_id": "req-1",
			"utc": "2026-12-18T00:00:02Z", "event_type": "request_finished",
			"data": map[string]any{
				"execution_state": "completed",
				"content":         "Hello world!",
				"t_send_ns":       int64(1_000_000_000),
				"t_terminal_ns":   int64(1_250_000_000),
			},
		},
	})
	finEvs := inbox.drain()
	if len(finEvs) != 1 || finEvs[0].Kind != inferyard.LiveEventTrialEvent {
		t.Fatalf("unexpected finish inbox: %+v", finEvs)
	}
	mon.handleTrialEvent(finEvs[0])
	if agg.Progress.LastSeq != 2 || agg.Progress.Done != 1 || str(agg.Progress.Cases[0].Response) != "Hello world!" {
		t.Fatalf("unexpected final progress: %+v", agg.Progress)
	}
	if agg.Progress.Cases[0].DurationMs == nil || *agg.Progress.Cases[0].DurationMs != 250.0 {
		t.Fatalf("DurationMs = %v, want 250.0", agg.Progress.Cases[0].DurationMs)
	}
	_ = evidence.Record{}
}
