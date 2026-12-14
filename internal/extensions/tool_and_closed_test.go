package extensions

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestRunToolCaseSafetyAndScoring(t *testing.T) {
	spec := map[string]any{
		"schema_version":  int64(3),
		"definition":      "native_tools.v1",
		"timeout_seconds": 2.0,
		"max_calls":       int64(1),
		"max_rounds":      int64(2),
		"track":           "capability_diagnostic",
		"cases": []map[string]any{{
			"case_id":            "add-1",
			"prompt":             "7+3",
			"expected_tool":      "add",
			"expected_arguments": map[string]any{"a": int64(7), "b": int64(3)},
			"expected_final":     "10",
		}},
	}
	caseDoc := spec["cases"].([]map[string]any)[0]

	makeReply := func(name, args string, final *string) map[string]any {
		msg := map[string]any{"role": "assistant", "content": nil}
		fin := "tool_calls"
		if final != nil {
			msg["content"] = *final
			fin = "stop"
		} else {
			msg["tool_calls"] = []any{map[string]any{
				"id": "call-1", "type": "function",
				"function": map[string]any{"name": name, "arguments": args},
			}}
		}
		return map[string]any{"choices": []any{map[string]any{"index": int64(0), "finish_reason": fin, "message": msg}}}
	}

	badInputs := [][2]string{
		{"exec_shell_command", "{}"},
		{"add", `{"a":true,"b":3}`},
		{"add", `{"a":7,"a":8,"b":3}`},
		{"add", `{"a":1000001,"b":3}`},
		{"add", `{"a":7,"b":3,"path":"/tmp/forbidden"}`},
		{"add", "[]"},
		{"add", "not-json"},
	}
	for _, tc := range badInputs {
		replies := []map[string]any{makeReply(tc[0], tc[1], nil)}
		row, err := RunToolCase(context.Background(), spec, caseDoc, func(_ context.Context, _ []any, _ []map[string]any) (map[string]any, error) {
			r := replies[0]
			replies = replies[1:]
			return r, nil
		}, nil)
		if err != nil {
			t.Fatalf("RunToolCase(%v) returned err: %v", tc, err)
		}
		if row["state"] != "failed" || len(row["executions"].([]map[string]any)) != 0 || asBool(asMap(row["checks"])["all_pass"]) {
			t.Fatalf("malformed tool (%v) must fail without execution: %+v", tc, row)
		}
	}

	// Correct final answer without tool call cannot pass selection/all_pass.
	ans := "10"
	row, err := RunToolCase(context.Background(), spec, caseDoc, func(_ context.Context, _ []any, _ []map[string]any) (map[string]any, error) {
		return makeReply("", "", &ans), nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	chk := asMap(row["checks"])
	if !asBool(chk["final_answer"]) || asBool(chk["selection"]) || asBool(chk["all_pass"]) {
		t.Fatalf("unexpected checks without tool call: %+v", chk)
	}
}

type fakeClosedAdapter struct {
	nSlots       int
	delay        time.Duration
	idleDelay    time.Duration
	mu           sync.Mutex
	startedCases []string
	waitIdleCnt  int
}

func (a *fakeClosedAdapter) Slots(_ context.Context) ([]map[string]any, error) {
	rows := make([]map[string]any, a.nSlots)
	for i := 0; i < a.nSlots; i++ {
		rows[i] = map[string]any{"id": int64(i), "is_processing": false}
	}
	return rows, nil
}

func (a *fakeClosedAdapter) Infer(ctx context.Context, caseID string, _ int) (map[string]any, error) {
	a.mu.Lock()
	a.startedCases = append(a.startedCases, caseID)
	a.mu.Unlock()
	if err := sleepWithContext(ctx, a.delay); err != nil {
		return nil, err
	}
	return map[string]any{"state": "completed", "protocol_complete": true, "quality_pass": true, "error": nil}, nil
}

func (a *fakeClosedAdapter) WaitIdle(_ context.Context, _ int, _ time.Duration) (bool, error) {
	if a.idleDelay > 0 {
		time.Sleep(a.idleDelay)
	}
	a.mu.Lock()
	a.waitIdleCnt++
	a.mu.Unlock()
	return true, nil
}

func TestRunClosedWallBudgetAndEmitError(t *testing.T) {
	baseSpec := map[string]any{
		"schema_version": int64(3), "definition": "closed_concurrency.v1",
		"concurrency": int64(1), "server_slots": int64(1), "case_ids": []string{"c1", "c2"},
		"timeout_seconds": 1.0, "drain_timeout_seconds": 1.0, "max_wall_seconds": 0.03,
		"latency_limit_ms": 1000.0, "require_quality": false,
		"max_dispatch_delay_ns": int64(1_000_000_000), "max_client_cpu_fraction": 0.5,
	}
	ad := &fakeClosedAdapter{nSlots: 1, delay: 10 * time.Millisecond, idleDelay: 60 * time.Millisecond}
	rows, err := RunClosed(context.Background(), baseSpec, ad, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunClosed wall budget failed: %v", err)
	}
	if ad.waitIdleCnt != 1 || rows[0]["state"] != "completed" || rows[0]["idle_confirmed"] != true || rows[1]["state"] != "not_executed" {
		t.Fatalf("unexpected wall-budget rows: waitIdle=%d rows=%+v", ad.waitIdleCnt, rows)
	}

	// Emit error aborts remaining slots and propagates error cleanly.
	spec2 := deepCopyMap(baseSpec)
	spec2["concurrency"] = int64(2)
	spec2["server_slots"] = int64(2)
	spec2["case_ids"] = []string{"c1", "c2", "c3", "c4"}
	spec2["timeout_seconds"] = 5.0
	spec2["max_wall_seconds"] = 5.0
	slow := &fakeClosedAdapter{nSlots: 2, delay: 2 * time.Second}
	diskFull := errors.New("disk full")
	_, err = RunClosed(context.Background(), spec2, slow, func(kind string, row map[string]any) error {
		if kind == "request_started" && row["slot_id"] == int64(0) {
			return diskFull
		}
		return nil
	}, nil, nil, nil)
	if !errors.Is(err, diskFull) {
		t.Fatalf("expected disk full error, got %v", err)
	}
	if len(slow.startedCases) > 1 || slow.waitIdleCnt != len(slow.startedCases) {
		t.Fatalf("expected <=1 started and all drained, started=%d waitIdle=%d", len(slow.startedCases), slow.waitIdleCnt)
	}
}
