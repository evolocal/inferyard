package core

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"inferyard/studio/internal/inferyard"
)

func evalTestInputsJSON(t *testing.T) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"documents": map[string]any{
			"bundle": map[string]any{
				"payload": map[string]any{
					"cases": []any{
						map[string]any{"case_id": "zh-math-01", "category": "math", "prompt": "9 * 15 = ?", "reference_answer": "135"},
					},
				},
			},
			"selection": map[string]any{
				"payload": map[string]any{
					"case_ids": []any{"zh-math-01"},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal inputs: %v", err)
	}
	return raw
}

func TestEvalAggregateReasoningStreamingAndLightweightProgress(t *testing.T) {
	agg := newAggregate(evalTestInputsJSON(t))
	started := time.Now().UTC().Format(time.RFC3339Nano)

	agg.eventMap(1, "formal", "request_started", object{
		"utc":        started,
		"request_id": "req-1",
		"data":       map[string]any{"case_id": "zh-math-01", "plan_index": int64(0)},
	})
	agg.eventMap(0, "formal", "reasoning", object{
		"utc":        started,
		"request_id": "req-1",
		"data":       map[string]any{"text": "先算 9 乘以 10 等于 90，"},
	})
	agg.eventMap(0, "formal", "reasoning", object{
		"utc":        started,
		"request_id": "req-1",
		"data":       map[string]any{"reasoning": "再加 45 等于 135。"},
	})

	c := agg.Progress.Cases[0]
	wantThink := "先算 9 乘以 10 等于 90，再加 45 等于 135。"
	if str(c.ReasoningResponse) != wantThink {
		t.Fatalf("ReasoningResponse = %q, want %q", str(c.ReasoningResponse), wantThink)
	}
	if c.ReasoningChars != utf8.RuneCountInString(wantThink) {
		t.Fatalf("ReasoningChars = %d, want %d", c.ReasoningChars, utf8.RuneCountInString(wantThink))
	}
	if c.Response != nil {
		t.Fatalf("expected nil Response while only reasoning arrived, got %q", *c.Response)
	}

	light := lightweightRunProgress(&agg.Progress)
	if len(light.Cases) != 1 {
		t.Fatalf("lightweight cases len = %d, want 1", len(light.Cases))
	}
	if light.Cases[0].ReasoningResponse != nil || light.Cases[0].Prompt != nil || light.Cases[0].ReferenceAnswer != nil || light.Cases[0].Response != nil {
		t.Fatalf("lightweightRunProgress leaked heavy text fields: %+v", light.Cases[0])
	}
	if light.Cases[0].ReasoningChars != utf8.RuneCountInString(wantThink) {
		t.Fatalf("lightweightRunProgress dropped ReasoningChars: got %d, want %d", light.Cases[0].ReasoningChars, utf8.RuneCountInString(wantThink))
	}

	agg.eventMap(0, "formal", "content", object{
		"utc":        started,
		"request_id": "req-1",
		"data":       map[string]any{"text": "答案是 135"},
	})
	c = agg.Progress.Cases[0]
	if str(c.Response) != "答案是 135" || str(c.ReasoningResponse) != wantThink {
		t.Fatalf("after content delta: response=%q reasoning=%q", str(c.Response), str(c.ReasoningResponse))
	}

	agg.eventMap(2, "formal", "request_finished", object{
		"utc":        started,
		"request_id": "req-1",
		"data": map[string]any{
			"execution_state": "completed",
			"content":         "答案是 135。",
			"t_send_ns":       float64(1e9),
			"t_terminal_ns":   float64(4e9),
		},
	})
	c = agg.Progress.Cases[0]
	if c.State != "completed" || str(c.Response) != "答案是 135。" || str(c.ReasoningResponse) != wantThink {
		t.Fatalf("after request_finished fallback: state=%q resp=%q reasoning=%q", c.State, str(c.Response), str(c.ReasoningResponse))
	}
	if c.ReasoningChars != utf8.RuneCountInString(wantThink) {
		t.Fatalf("after request_finished ReasoningChars = %d, want %d", c.ReasoningChars, utf8.RuneCountInString(wantThink))
	}

	agg.eventMap(3, "formal", "request_started", object{
		"utc":        started,
		"request_id": "req-2",
		"data":       map[string]any{"case_id": "zh-math-01", "plan_index": int64(0)},
	})
	if agg.Progress.Cases[0].ReasoningResponse != nil || agg.Progress.Cases[0].ReasoningChars != 0 || agg.Progress.Cases[0].Response != nil {
		t.Fatalf("retry request_started did not reset stream state: %+v", agg.Progress.Cases[0])
	}
	agg.eventMap(4, "formal", "request_finished", object{
		"utc":        started,
		"request_id": "req-2",
		"data": map[string]any{
			"execution_state": "completed",
			"content":         "135",
			"reasoning":       "final explicit reasoning",
		},
	})
	if str(agg.Progress.Cases[0].ReasoningResponse) != "final explicit reasoning" || agg.Progress.Cases[0].ReasoningChars != len("final explicit reasoning") {
		t.Fatalf("explicit finished reasoning mismatch: %+v", agg.Progress.Cases[0])
	}
}

func TestEvalLiveRunMonitorStreamsReasoningToRunDetailAndBus(t *testing.T) {
	ws := initTestWorkspace(t)
	svc := newTestService(t, ws)
	_, cursor := svc.Bus.Recent(0)

	started := time.Now().UTC().Format(time.RFC3339Nano)
	entry := &runEntry{
		Task: RunTask{TaskId: "task-reason-live", Kind: "run", State: "running", StartedAt: &started},
	}
	svc.withLock(func() { svc.runs = append(svc.runs, entry) })

	inbox := newLiveEventInbox()
	mon := &liveRunMonitor{
		s:           svc,
		t:           entry,
		inbox:       inbox,
		beforeNames: map[string]bool{},
		curInterval: fallbackDiscoveryInterval,
		ticker:      time.NewTicker(fallbackDiscoveryInterval),
	}
	defer mon.ticker.Stop()
	mon.bindRun("/tmp/run-reason-live", "run-reason-live", evalTestInputsJSON(t))

	enqueueLiveInboxEvent(inbox, inferyard.LiveEventTrialEvent, map[string]any{
		"row": map[string]any{
			"seq":        int64(1),
			"phase":      "formal",
			"event_type": "request_started",
			"request_id": "r1",
			"utc":        started,
			"data":       map[string]any{"case_id": "zh-math-01", "plan_index": int64(0)},
		},
	})
	enqueueLiveInboxEvent(inbox, inferyard.LiveEventTrialEvent, map[string]any{
		"row": map[string]any{
			"seq":        int64(0),
			"phase":      "formal",
			"event_type": "reasoning",
			"request_id": "r1",
			"utc":        started,
			"data":       map[string]any{"text": strings.Repeat("思考", 12)},
		},
	})
	mon.processLive(true)

	detail, apiErr := svc.RunDetail("task-reason-live")
	if apiErr != nil || detail.Progress == nil || len(detail.Progress.Cases) != 1 {
		t.Fatalf("RunDetail failed: detail=%+v err=%+v", detail, apiErr)
	}
	gotCase := detail.Progress.Cases[0]
	wantReasoning := strings.Repeat("思考", 12)
	if str(gotCase.ReasoningResponse) != wantReasoning || gotCase.ReasoningChars != 24 {
		t.Fatalf("RunDetail reasoning mismatch: text=%q chars=%d", str(gotCase.ReasoningResponse), gotCase.ReasoningChars)
	}

	events, _, _ := svc.Bus.After(cursor)
	var sawProgress bool
	for _, ev := range events {
		if ev.Type != "run.progress" {
			continue
		}
		sawProgress = true
		var payload struct {
			Progress RunProgress `json:"progress"`
		}
		if err := json.Unmarshal(ev.Data, &payload); err != nil {
			t.Fatalf("decode run.progress payload: %v", err)
		}
		if len(payload.Progress.Cases) != 1 {
			t.Fatalf("bus progress cases len = %d", len(payload.Progress.Cases))
		}
		if payload.Progress.Cases[0].ReasoningResponse != nil {
			t.Fatalf("bus run.progress must strip ReasoningResponse, got %q", *payload.Progress.Cases[0].ReasoningResponse)
		}
		if payload.Progress.Cases[0].ReasoningChars != 24 {
			t.Fatalf("bus run.progress ReasoningChars = %d, want 24", payload.Progress.Cases[0].ReasoningChars)
		}
	}
	if !sawProgress {
		t.Fatalf("expected run.progress event on bus, got %d events", len(events))
	}
}
