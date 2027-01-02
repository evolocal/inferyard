package proxy

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type compactionTurnSpec struct {
	promptTokens int64
	withTools    bool
	withToolCall bool
	payload      string
	wantRole     TurnRole
	wantPrimary  int
}

func runCompactionSequence(t *testing.T, targetFloor int64, specs []compactionTurnSpec) []TurnRecord {
	t.Helper()
	var mu sync.Mutex
	idx := 0

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		spec := specs[idx]
		idx++
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if spec.withToolCall {
			_, _ = fmt.Fprintf(w, `{
				"id":"c",
				"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[
					{"id":"tc_%d","type":"function","function":{"name":"bash","arguments":"{\"cmd\":\"ls\"}"}}
				]},"finish_reason":"tool_calls"}],
				"usage":{"prompt_tokens":%d,"completion_tokens":16}
			}`, idx, spec.promptTokens)
			return
		}
		_, _ = fmt.Fprintf(w, `{
			"id":"c",
			"choices":[{"index":0,"message":{"role":"assistant","content":"summary"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":%d,"completion_tokens":20}
		}`, spec.promptTokens)
	}))
	defer upstream.Close()

	srv, err := Start(context.Background(), Config{
		UpstreamBaseURL:   upstream.URL,
		ServedModel:       "model-compaction-test",
		TargetFloorTokens: targetFloor,
		ExpectTools:       true,
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Close(context.Background())

	client := &http.Client{Timeout: 5 * time.Second}
	for i, spec := range specs {
		req, err := http.NewRequest(http.MethodPost, srv.BaseURL()+"/chat/completions", bytes.NewBufferString(spec.payload))
		if err != nil {
			t.Fatalf("turn %d build request: %v", i+1, err)
		}
		req.Header.Set("Authorization", "Bearer "+srv.AuthToken())
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("turn %d request failed: %v", i+1, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("turn %d status=%d, want 200", i+1, resp.StatusCode)
		}
	}

	turns := srv.Turns()
	if len(turns) != len(specs) {
		t.Fatalf("recorded %d turns, want %d", len(turns), len(specs))
	}
	for i, spec := range specs {
		got := turns[i]
		if got.Role != spec.wantRole || got.PrimaryIndex != spec.wantPrimary {
			t.Fatalf("turn %d (prompt=%d tools=%v): got role=%s primaryIndex=%d, want role=%s primaryIndex=%d",
				i+1, spec.promptTokens, spec.withTools, got.Role, got.PrimaryIndex, spec.wantRole, spec.wantPrimary)
		}
	}
	return turns
}

func makeCompactionPayload(withTools bool, msgsJSON string) string {
	toolsJSON := `[]`
	if withTools {
		toolsJSON = `[{"type":"function","function":{"name":"bash","parameters":{"type":"object"}}}]`
	}
	return fmt.Sprintf(`{"model":"m","tools":%s,"messages":[%s]}`, toolsJSON, msgsJSON)
}

func countRole(turns []TurnRecord, role TurnRole) int {
	n := 0
	for _, tr := range turns {
		if tr.Role == role {
			n++
		}
	}
	return n
}

func TestDimaCompactionSequenceCountsOnceAndResumesPrimary(t *testing.T) {
	preSys := strings.Repeat("pre-compaction-context ", 1200)
	postSys := strings.Repeat("compacted-summary-window ", 700)

	m1 := fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"step 1"}`, preSys)
	m2 := fmt.Sprintf(`{"role":"system","content":"summarize conversation"},{"role":"user","content":"%s"}`, preSys)
	m3 := fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"resume 1"}`, postSys)
	m4 := m3 + `,{"role":"assistant","content":"ok 1"},{"role":"user","content":"resume 2"}`
	m5 := m4 + `,{"role":"assistant","content":"ok 2"},{"role":"user","content":"resume 3"}`

	specs := []compactionTurnSpec{
		{promptTokens: 165000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m1), wantRole: TurnRolePrimary, wantPrimary: 1},
		{promptTokens: 130000, withTools: false, withToolCall: false, payload: makeCompactionPayload(false, m2), wantRole: TurnRoleCompaction, wantPrimary: 0},
		{promptTokens: 91000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m3), wantRole: TurnRolePrimary, wantPrimary: 2},
		{promptTokens: 95000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m4), wantRole: TurnRolePrimary, wantPrimary: 3},
		{promptTokens: 102000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m5), wantRole: TurnRolePrimary, wantPrimary: 4},
	}

	turns := runCompactionSequence(t, 131072, specs)
	if got := countRole(turns, TurnRoleCompaction); got != 1 {
		t.Fatalf("dima compaction_count = %d, want 1", got)
	}
	if got := countRole(turns, TurnRolePrimary); got != 4 {
		t.Fatalf("dima primary_turns = %d, want 4", got)
	}
	for _, idx := range []int{3, 4} {
		if turns[idx].CommonPrefixRatio == nil || *turns[idx].CommonPrefixRatio < 0.90 {
			t.Fatalf("turn %d CommonPrefixRatio = %v, want >= 0.90", idx+1, turns[idx].CommonPrefixRatio)
		}
	}
	for _, idx := range []int{2, 3, 4} {
		if turns[idx].ToolCallsCount != 1 || turns[idx].ToolCallsValidJSON != 1 {
			t.Fatalf("turn %d lost tool call metrics: count=%d valid=%d", idx+1, turns[idx].ToolCallsCount, turns[idx].ToolCallsValidJSON)
		}
	}
}

func TestCodexCompactionSequenceCountsOnceAndHandlesMultiCycle(t *testing.T) {
	preSys := strings.Repeat("codex-session-history ", 1000)
	postSys1 := strings.Repeat("codex-compacted-window-1 ", 500)
	postSys2 := strings.Repeat("codex-compacted-window-2 ", 500)
	postSys3 := strings.Repeat("codex-compacted-window-3 ", 500)

	m1 := fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"t1"}`, preSys)
	sum1 := fmt.Sprintf(`{"role":"system","content":"compact session"},{"role":"user","content":"%s"}`, preSys)
	w1t1 := fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"w1-1"}`, postSys1)
	w1t2 := w1t1 + `,{"role":"assistant","content":"a1"},{"role":"user","content":"w1-2"}`
	w1t3 := w1t2 + `,{"role":"assistant","content":"a2"},{"role":"user","content":"w1-3"}`
	aux := `{"role":"system","content":"title"},{"role":"user","content":"short"}`

	specs := []compactionTurnSpec{
		{promptTokens: 118000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m1), wantRole: TurnRolePrimary, wantPrimary: 1},
		{promptTokens: 118000, withTools: false, withToolCall: false, payload: makeCompactionPayload(false, sum1), wantRole: TurnRoleCompaction, wantPrimary: 0},
		{promptTokens: 200, withTools: false, withToolCall: false, payload: makeCompactionPayload(false, aux), wantRole: TurnRoleAuxiliary, wantPrimary: 0},
		{promptTokens: 41000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, w1t1), wantRole: TurnRolePrimary, wantPrimary: 2},
		{promptTokens: 46000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, w1t2), wantRole: TurnRolePrimary, wantPrimary: 3},
		{promptTokens: 52000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, w1t3), wantRole: TurnRolePrimary, wantPrimary: 4},
		{promptTokens: 119000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, w1t3+`,{"role":"user","content":"grown"}`), wantRole: TurnRolePrimary, wantPrimary: 5},
		{promptTokens: 119000, withTools: false, withToolCall: false, payload: makeCompactionPayload(false, sum1), wantRole: TurnRoleCompaction, wantPrimary: 0},
		{promptTokens: 42000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"w2-1"}`, postSys2)), wantRole: TurnRolePrimary, wantPrimary: 6},
		{promptTokens: 48000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"w2-1"},{"role":"assistant","content":"ok"},{"role":"user","content":"w2-2"}`, postSys2)), wantRole: TurnRolePrimary, wantPrimary: 7},
		{promptTokens: 121000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"w2-peak"}`, postSys2)), wantRole: TurnRolePrimary, wantPrimary: 8},
		{promptTokens: 121000, withTools: false, withToolCall: false, payload: makeCompactionPayload(false, sum1), wantRole: TurnRoleCompaction, wantPrimary: 0},
		{promptTokens: 43000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"w3-1"}`, postSys3)), wantRole: TurnRolePrimary, wantPrimary: 9},
		{promptTokens: 49000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"w3-1"},{"role":"assistant","content":"ok"},{"role":"user","content":"w3-2"}`, postSys3)), wantRole: TurnRolePrimary, wantPrimary: 10},
	}

	turns := runCompactionSequence(t, 131072, specs)
	if got := countRole(turns, TurnRoleCompaction); got != 3 {
		t.Fatalf("codex compaction_count = %d, want 3", got)
	}
	if got := countRole(turns, TurnRoleAuxiliary); got != 1 {
		t.Fatalf("codex auxiliary_turns = %d, want 1", got)
	}
	if got := countRole(turns, TurnRolePrimary); got != 10 {
		t.Fatalf("codex primary_turns = %d, want 10", got)
	}
	if turns[4].CommonPrefixRatio == nil || *turns[4].CommonPrefixRatio < 0.90 {
		t.Fatalf("turn 5 (46K after 41K) CommonPrefixRatio = %v, want >= 0.90", turns[4].CommonPrefixRatio)
	}
	if turns[5].CommonPrefixRatio == nil || *turns[5].CommonPrefixRatio < 0.90 {
		t.Fatalf("turn 6 (52K after 46K) CommonPrefixRatio = %v, want >= 0.90", turns[5].CommonPrefixRatio)
	}
}

func TestDirectWindowDropCompactionResetsBaselineForNextTurns(t *testing.T) {
	preSys := strings.Repeat("window-pre ", 1200)
	postSys := strings.Repeat("window-post ", 700)

	m1 := fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"t1"}`, preSys)
	m2 := m1 + `,{"role":"assistant","content":"r1"},{"role":"user","content":"t2"}`
	m3 := fmt.Sprintf(`{"role":"system","content":"%s"},{"role":"user","content":"dropped"}`, postSys)
	m4 := m3 + `,{"role":"assistant","content":"r3"},{"role":"user","content":"t4"}`
	m5 := m4 + `,{"role":"assistant","content":"r4"},{"role":"user","content":"t5"}`

	specs := []compactionTurnSpec{
		{promptTokens: 128000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m1), wantRole: TurnRolePrimary, wantPrimary: 1},
		{promptTokens: 134000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m2), wantRole: TurnRolePrimary, wantPrimary: 2},
		{promptTokens: 90000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m3), wantRole: TurnRoleCompaction, wantPrimary: 0},
		{promptTokens: 95000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m4), wantRole: TurnRolePrimary, wantPrimary: 3},
		{promptTokens: 102000, withTools: true, withToolCall: true, payload: makeCompactionPayload(true, m5), wantRole: TurnRolePrimary, wantPrimary: 4},
	}

	turns := runCompactionSequence(t, 128000, specs)
	if got := countRole(turns, TurnRoleCompaction); got != 1 {
		t.Fatalf("direct window-drop compaction_count = %d, want 1", got)
	}
	if turns[3].CommonPrefixRatio == nil || *turns[3].CommonPrefixRatio < 0.90 {
		t.Fatalf("turn 4 (95K after 90K drop) CommonPrefixRatio = %v, want >= 0.90", turns[3].CommonPrefixRatio)
	}
	if turns[4].CommonPrefixRatio == nil || *turns[4].CommonPrefixRatio < 0.90 {
		t.Fatalf("turn 5 (102K after 95K) CommonPrefixRatio = %v, want >= 0.90", turns[4].CommonPrefixRatio)
	}
}
