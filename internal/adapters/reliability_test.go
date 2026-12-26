package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/redaction"
)

func TestPrismSSEUsagePreservesPreviouslyReportedCounters(t *testing.T) {
	t.Run("partial_null_and_empty_usage_chunks_preserve_prior_counters", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":128}}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{}}],\"usage\":{\"completion_tokens\":32}}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{}}],\"usage\":{\"prompt_tokens\":null,\"completion_tokens\":null}}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{}}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		adapter, err := NewPrismAdapter(srv.URL, Options{})
		if err != nil {
			t.Fatalf("NewPrismAdapter: %v", err)
		}
		defer adapter.Close()

		var usageEvents []map[string]any
		body := map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": true}
		term, err := adapter.Generate(context.Background(), body, 5*time.Second, func(kind string, data map[string]any, _ int64) error {
			if kind == "usage" {
				usageEvents = append(usageEvents, data)
			}
			return nil
		}, nil)
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		st := adapter.LastState()
		if term["execution_state"] != "completed" {
			t.Fatalf("expected completed, got %+v", term)
		}
		if st.PromptTokens == nil || *st.PromptTokens != 128 {
			t.Fatalf("expected PromptTokens=128 preserved, got %v", st.PromptTokens)
		}
		if st.CompletionTokens == nil || *st.CompletionTokens != 32 {
			t.Fatalf("expected CompletionTokens=32 preserved, got %v", st.CompletionTokens)
		}
		if term["completion_tokens"] != int64(32) {
			t.Fatalf("expected terminal completion_tokens=32, got %v", term["completion_tokens"])
		}
		if len(usageEvents) != 4 || usageEvents[3]["prompt_tokens"] != int64(128) || usageEvents[3]["completion_tokens"] != int64(32) {
			t.Fatalf("unexpected emitted usage events: %+v", usageEvents)
		}
	})

	t.Run("later_valid_counter_updates_and_invalid_counter_fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":10}}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"completion_tokens\":25,\"prompt_tokens\":-1}}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}))
		defer srv.Close()

		adapter, err := NewPrismAdapter(srv.URL, Options{})
		if err != nil {
			t.Fatalf("NewPrismAdapter: %v", err)
		}
		defer adapter.Close()

		body := map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": true}
		term, err := adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		if term["execution_state"] != "failed" || term["error_category"] != "invalid_usage" {
			t.Fatalf("expected invalid_usage failure, got %+v", term)
		}
		// Partial mutation must not have overwritten CompletionTokens to 25 when prompt_tokens was invalid.
		st := adapter.LastState()
		if st.CompletionTokens == nil || *st.CompletionTokens != 10 {
			t.Fatalf("expected prior CompletionTokens=10 untouched on invalid usage, got %v", st.CompletionTokens)
		}
	})
}

func TestTokenBudgetRejectsFloat64ExceedOverflowAndInvalidValues(t *testing.T) {
	t.Run("verifyContextTokenBudget_edges", func(t *testing.T) {
		if err := verifyContextTokenBudget(int64(4096), int64(0), int64(4096)); err != nil {
			t.Fatalf("exact fit with max=0 failed: %v", err)
		}
		if err := verifyContextTokenBudget(int64(10), float64(4086), float64(4096)); err != nil {
			t.Fatalf("exact integral float64 fit failed: %v", err)
		}
		for _, tc := range []struct {
			name       string
			in, mx, cx any
			wantCode   string
		}{
			{"float64_exceeds", int64(10), float64(10000), int64(4096), "context_budget_exceeded"},
			{"max_int64_overflow", int64(10), int64(math.MaxInt64), int64(4096), "context_budget_exceeded"},
			{"all_max_int64_overflow", int64(math.MaxInt64), int64(math.MaxInt64), int64(math.MaxInt64), "context_budget_exceeded"},
			{"in_exceeds_ctx", int64(4097), int64(0), int64(4096), "context_budget_exceeded"},
			{"fractional_float", int64(10), float64(12.5), int64(4096), "context_budget_invalid"},
			{"negative_max", int64(10), int64(-100), int64(4096), "context_budget_invalid"},
			{"string_max", int64(10), "100", int64(4096), "context_budget_invalid"},
			{"nan_max", int64(10), math.NaN(), int64(4096), "context_budget_invalid"},
			{"inf_max", int64(10), math.Inf(1), int64(4096), "context_budget_invalid"},
			{"huge_float_over_int64", int64(10), float64(1e20), int64(4096), "context_budget_invalid"},
			{"nil_max", int64(10), nil, int64(4096), "context_budget_invalid"},
			{"zero_ctx", int64(0), int64(0), int64(0), "context_budget_invalid"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := verifyContextTokenBudget(tc.in, tc.mx, tc.cx)
				var pf *evidence.PreflightError
				if !errors.As(err, &pf) || pf.Code != tc.wantCode {
					t.Fatalf("got err=%v, want PreflightError(%q)", err, tc.wantCode)
				}
			})
		}
	})

	t.Run("prism_adapter_token_budget", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/apply-template":
				_, _ = io.WriteString(w, `{"prompt":"hello"}`)
			case "/tokenize":
				_, _ = io.WriteString(w, `{"tokens":[1,2,3,4,5,6,7,8,9,10]}`)
			}
		}))
		defer srv.Close()

		adapter, err := NewPrismAdapter(srv.URL, Options{})
		if err != nil {
			t.Fatalf("NewPrismAdapter: %v", err)
		}
		defer adapter.Close()

		for _, tc := range []struct {
			name     string
			maxTok   any
			wantCode string
		}{
			{"float64_over_budget", float64(10000), "context_budget_exceeded"},
			{"max_int64_overflow", int64(math.MaxInt64), "context_budget_exceeded"},
			{"invalid_fractional_float", float64(12.5), "context_budget_invalid"},
			{"ok_integral_float", float64(100), ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := map[string]any{
					"model":      map[string]any{"display_name": "m"},
					"generation": map[string]any{"max_tokens": tc.maxTok, "reasoning_mode": "off"},
					"conditions": map[string]any{"context_size": int64(4096), "cache_policy": "disabled"},
				}
				rec, err := adapter.TokenBudget(context.Background(), cfg, "hello")
				if tc.wantCode == "" {
					if err != nil || rec["input_tokens"] != int64(10) {
						t.Fatalf("expected success, got rec=%v err=%v", rec, err)
					}
					return
				}
				var pf *evidence.PreflightError
				if !errors.As(err, &pf) || pf.Code != tc.wantCode {
					t.Fatalf("expected PreflightError(%q), got rec=%v err=%v", tc.wantCode, rec, err)
				}
			})
		}
	})

	t.Run("lab_adapter_token_budget", func(t *testing.T) {
		instanceID := strings.Repeat("2", 32)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/lab/v1/identity":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"protocol":           evidence.LabProtocolVersion,
					"server_instance_id": instanceID,
					"engine":             KVMemAdapterID,
					"build_id":           "lab-v1.2.3",
					"model":              map[string]any{"kind": "gguf", "sha256": strings.Repeat("a", 64), "bytes": 1024},
					"template_sha256":    strings.Repeat("b", 64),
					"capabilities": map[string]any{
						"lifecycle": true, "request_cancel": true, "request_id": true,
						"token_budget": true, "effective_parameters": true,
					},
				})
			case "/lab/v1/lifecycle":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"protocol": evidence.LabProtocolVersion, "server_instance_id": instanceID,
					"snapshot_seq": 1, "poisoned": false, "active_total": 0,
					"stages": map[string]any{
						"accepted_waiting": 0, "preparing": 0, "prefilling": 0,
						"decoding": 0, "output_draining": 0, "releasing": 0,
					},
					"requests": []any{},
				})
			case "/lab/v1/token-budget":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"protocol":               evidence.LabProtocolVersion,
					"server_instance_id":     instanceID,
					"input_tokens":           15,
					"context_size":           4096,
					"template_sha256":        strings.Repeat("b", 64),
					"template_prompt_sha256": strings.Repeat("c", 64),
				})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		adapter, err := NewLabAdapter(KVMemAdapterID, srv.URL, Options{})
		if err != nil {
			t.Fatalf("NewLabAdapter: %v", err)
		}
		defer adapter.Close()

		for _, tc := range []struct {
			name     string
			maxTok   any
			wantCode string
		}{
			{"float64_over_budget", float64(10000), "context_budget_exceeded"},
			{"max_int64_overflow", int64(math.MaxInt64), "context_budget_exceeded"},
			{"invalid_fractional_float", float64(12.5), "context_budget_invalid"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := sampleLabConfig(KVMemAdapterID)
				cfg["generation"].(map[string]any)["max_tokens"] = tc.maxTok
				_, err := adapter.TokenBudget(context.Background(), cfg, "hello")
				var pf *evidence.PreflightError
				if !errors.As(err, &pf) || pf.Code != tc.wantCode {
					t.Fatalf("expected PreflightError(%q), got err=%v", tc.wantCode, err)
				}
			})
		}
	})
}

type scriptedChunkReader struct {
	chunks []struct {
		data []byte
		err  error
	}
	idx int
}

func (r *scriptedChunkReader) Read(p []byte) (int, error) {
	if r.idx >= len(r.chunks) {
		return 0, io.EOF
	}
	ch := r.chunks[r.idx]
	r.idx++
	n := copy(p, ch.data)
	return n, ch.err
}

func TestPrismConsumeSSEChecksReadErrAndDecoderFinishOnDone(t *testing.T) {
	newRunner := func() (*chatStreamRunner, *ResponseState, *bool) {
		state := &ResponseState{TSendNS: 100}
		sawProtocolEnd := false
		runner := newChatStreamRunner(chatStreamConfig{
			mode:      chatModePrism,
			state:     state,
			redactor:  redaction.NewRedactor(""),
			streaming: true,
			clock:     func() int64 { return 200 },
			emit: func(kind string, _ map[string]any, _ int64) error {
				if kind == "protocol_end" {
					sawProtocolEnd = true
				}
				return nil
			},
		})
		return runner, state, &sawProtocolEnd
	}

	t.Run("non_eof_read_error_in_same_read_as_done", func(t *testing.T) {
		runner, state, sawEnd := newRunner()
		tcpReset := errors.New("tcp connection reset by peer")
		wire := append([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\ndata: {\"trailing_truncated"), 0xe4, 0xb8)
		r := &scriptedChunkReader{chunks: []struct {
			data []byte
			err  error
		}{{data: wire, err: tcpReset}}}

		ts, err := runner.consumeSSE(context.Background(), r)
		if !errors.Is(err, tcpReset) {
			t.Fatalf("expected tcp reset error, got ts=%d err=%v", ts, err)
		}
		if state.Done || *sawEnd {
			t.Fatalf("expected state.Done=false and no protocol_end on readErr, got Done=%v sawEnd=%v", state.Done, *sawEnd)
		}
	})

	t.Run("trailing_incomplete_frame_after_done_rejected", func(t *testing.T) {
		runner, state, sawEnd := newRunner()
		wire := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\ndata: {\"trailing_partial")
		r := &scriptedChunkReader{chunks: []struct {
			data []byte
			err  error
		}{{data: wire, err: io.EOF}}}

		_, err := runner.consumeSSE(context.Background(), r)
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Reason != "incomplete_sse_event" {
			t.Fatalf("expected ProtocolError(incomplete_sse_event), got %v", err)
		}
		if state.Done || *sawEnd {
			t.Fatalf("expected state.Done=false and no protocol_end, got Done=%v sawEnd=%v", state.Done, *sawEnd)
		}
	})

	t.Run("trailing_truncated_utf8_after_done_rejected", func(t *testing.T) {
		runner, state, sawEnd := newRunner()
		wire := append([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"), 0xe4, 0xb8)
		r := &scriptedChunkReader{chunks: []struct {
			data []byte
			err  error
		}{{data: wire, err: nil}}}

		_, err := runner.consumeSSE(context.Background(), r)
		if !errors.Is(err, ErrInvalidUTF8) {
			t.Fatalf("expected ErrInvalidUTF8, got %v", err)
		}
		if state.Done || *sawEnd {
			t.Fatalf("expected state.Done=false and no protocol_end, got Done=%v sawEnd=%v", state.Done, *sawEnd)
		}
	})

	t.Run("event_after_done_in_same_read_leaves_state_not_done", func(t *testing.T) {
		runner, state, sawEnd := newRunner()
		wire := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\ndata: {\"extra\":1}\n\n")
		r := &scriptedChunkReader{chunks: []struct {
			data []byte
			err  error
		}{{data: wire, err: io.EOF}}}

		_, err := runner.consumeSSE(context.Background(), r)
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Reason != "event_after_done" {
			t.Fatalf("expected ProtocolError(event_after_done), got %v", err)
		}
		if state.Done || *sawEnd {
			t.Fatalf("expected state.Done=false and no protocol_end, got Done=%v sawEnd=%v", state.Done, *sawEnd)
		}
	})

	t.Run("clean_done_without_eof_still_returns_promptly", func(t *testing.T) {
		runner, state, sawEnd := newRunner()
		wire := []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		// Second Read would return an error if invoked; clean [DONE] must return after Read 1.
		r := &scriptedChunkReader{chunks: []struct {
			data []byte
			err  error
		}{
			{data: wire, err: nil},
			{data: nil, err: errors.New("should not read past clean DONE")},
		}}

		ts, err := runner.consumeSSE(context.Background(), r)
		if err != nil || ts != 200 || !state.Done || !*sawEnd {
			t.Fatalf("expected clean completion on [DONE], got ts=%d err=%v Done=%v sawEnd=%v", ts, err, state.Done, *sawEnd)
		}
	})
}
