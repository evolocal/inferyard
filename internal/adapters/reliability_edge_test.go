package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"inferyard/internal/evidence"
)

func newReadyLocalAdapterForEdgeTest(t *testing.T, chatHandler http.HandlerFunc) (*LocalEngineAdapter, func()) {
	t.Helper()
	cfg := sampleLocalConfig("llama-cpp", "edge-model", "/models/edge.gguf")
	binding := sampleLocalBinding(5151, 9101, 5152, 9102)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{map[string]any{"id": "edge-model"}}})
		case "/props":
			_ = json.NewEncoder(w).Encode(map[string]any{"build_info": "b11200-deadbeef"})
		case "/metrics":
			_, _ = io.WriteString(w, "llamacpp:requests_processing 0\nllamacpp:requests_deferred 0\n")
		case "/v1/chat/completions":
			chatHandler(w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	ticks := map[int]int64{5151: 9101, 5152: 9102}
	adapter, err := NewLocalEngineAdapter(srv.URL, Options{
		BindingVerifier: func(context.Context, map[string]any) (map[string]any, error) {
			return deepCopyMap(binding), nil
		},
		StartTicks: func(pid int) (int64, error) { return ticks[pid], nil },
	})
	if err != nil {
		srv.Close()
		t.Fatalf("NewLocalEngineAdapter: %v", err)
	}
	adapter.SeedVerifiedBinding(cfg, binding)
	if _, err := adapter.VerifyProperties(context.Background(), cfg); err != nil {
		_ = adapter.Close()
		srv.Close()
		t.Fatalf("VerifyProperties: %v", err)
	}
	ready, err := adapter.WaitReady(context.Background(), 2*time.Second, nil)
	if err != nil || !ready {
		_ = adapter.Close()
		srv.Close()
		t.Fatalf("WaitReady: (%v, %v)", ready, err)
	}
	return adapter, func() {
		_ = adapter.Close()
		srv.Close()
	}
}

func TestHTTPErrorCodesAndOOMPayloads(t *testing.T) {
	statusCases := []struct {
		name   string
		status int
		body   string
	}{
		{"bad_request_context_overflow", http.StatusBadRequest, `{"error":{"message":"exceeds the available context size","type":"exceed_context_size_error"}}`},
		{"too_many_requests", http.StatusTooManyRequests, `{"error":{"message":"rate limit exceeded"}}`},
		{"cuda_oom_500", http.StatusInternalServerError, `{"error":{"message":"CUDA out of memory. Tried to allocate 2.00 GiB","type":"out_of_memory_error"}}`},
		{"metal_oom_503", http.StatusServiceUnavailable, `{"error":{"message":"Metal command buffer failed: out of memory"}}`},
		{"insufficient_storage_507", http.StatusInsufficientStorage, `{"error":{"message":"KV cache out of memory"}}`},
	}

	for _, tc := range statusCases {
		for _, stream := range []bool{true, false} {
			mode := "ordinary"
			if stream {
				mode = "stream"
			}
			t.Run("prism_"+tc.name+"_"+mode, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				}))
				defer srv.Close()

				adapter, err := NewPrismAdapter(srv.URL, Options{})
				if err != nil {
					t.Fatalf("NewPrismAdapter: %v", err)
				}
				defer adapter.Close()
				adapter.SetCaptureArrivals(true)

				var gotHTTPStatus any
				body := map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": stream}
				term, err := adapter.Generate(context.Background(), body, 5*time.Second, func(kind string, data map[string]any, _ int64) error {
					if kind == "http_response" {
						gotHTTPStatus = data["status_code"]
					}
					return nil
				}, nil)
				if err != nil {
					t.Fatalf("Generate: %v", err)
				}
				if term["execution_state"] != "failed" || term["error_category"] != "http_error" || term["protocol_complete"] != false {
					t.Fatalf("unexpected terminal for HTTP %d: %+v", tc.status, term)
				}
				if gotHTTPStatus != tc.status {
					t.Fatalf("http_response status_code = %v, want %d", gotHTTPStatus, tc.status)
				}
			})
		}

		t.Run("local_"+tc.name, func(t *testing.T) {
			adapter, cleanup := newReadyLocalAdapterForEdgeTest(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			defer cleanup()

			var gotHTTPStatus any
			body := map[string]any{"model": "edge-model", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": true}
			term, err := adapter.Generate(context.Background(), body, 5*time.Second, func(kind string, data map[string]any, _ int64) error {
				if kind == "http_response" {
					gotHTTPStatus = data["status_code"]
				}
				return nil
			}, nil)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if term["execution_state"] != "failed" || term["error_category"] != "http_error" || term["protocol_complete"] != false {
				t.Fatalf("unexpected local terminal for HTTP %d: %+v", tc.status, term)
			}
			if gotHTTPStatus != tc.status {
				t.Fatalf("local http_response status_code = %v, want %d", gotHTTPStatus, tc.status)
			}
			if !adapter.NativeUncertain() {
				t.Fatal("expected LocalEngineAdapter to mark NativeUncertain after HTTP error")
			}
			_, err = adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
			var pf *evidence.PreflightError
			if !errors.As(err, &pf) || pf.Code != "local_engine_queue_admission_required" {
				t.Fatalf("expected fail-closed queue admission error after uncertain HTTP failure, got %v", err)
			}
		})
	}

	t.Run("prism_management_http_error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"loading model: out of memory"}`)
		}))
		defer srv.Close()
		adapter, err := NewPrismAdapter(srv.URL, Options{})
		if err != nil {
			t.Fatalf("NewPrismAdapter: %v", err)
		}
		defer adapter.Close()
		_, err = adapter.Management(context.Background(), "/slots", nil, 2*time.Second)
		var pf *evidence.PreflightError
		if !errors.As(err, &pf) || pf.Code != "management_http_error" {
			t.Fatalf("expected management_http_error, got %v", err)
		}
	})
}

func TestInBandOOMAndServiceErrorFrames(t *testing.T) {
	cases := []struct {
		name           string
		stream         bool
		contentType    string
		payload        string
		wantPrismCat   string
		wantLocalCat   string
		wantPartialTxt string
	}{
		{
			name:         "sse_immediate_oom_error_frame",
			stream:       true,
			contentType:  "text/event-stream",
			payload:      "data: {\"error\":{\"message\":\"CUDA out of memory\",\"code\":500}}\n\n",
			wantPrismCat: "service_error_event",
			wantLocalCat: "lab_generation_error_frame",
		},
		{
			name:           "sse_midstream_oom_error_frame_preserves_partial",
			stream:         true,
			contentType:    "text/event-stream",
			payload:        "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"partial\"}}]}\n\ndata: {\"error\":{\"message\":\"Metal OOM\"}}\n\n",
			wantPrismCat:   "service_error_event",
			wantLocalCat:   "lab_generation_error_frame",
			wantPartialTxt: "partial",
		},
		{
			name:         "ordinary_json_oom_error_envelope",
			stream:       false,
			contentType:  "application/json",
			payload:      `{"error":{"message":"out of memory while allocating KV cache"}}`,
			wantPrismCat: "service_error_event",
			wantLocalCat: "lab_generation_error_frame",
		},
	}

	for _, tc := range cases {
		t.Run("prism_"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = io.WriteString(w, tc.payload)
			}))
			defer srv.Close()

			adapter, err := NewPrismAdapter(srv.URL, Options{})
			if err != nil {
				t.Fatalf("NewPrismAdapter: %v", err)
			}
			defer adapter.Close()

			body := map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": tc.stream}
			term, err := adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if term["execution_state"] != "failed" || term["error_category"] != tc.wantPrismCat || term["protocol_complete"] != false {
				t.Fatalf("prism %s terminal = %+v, want failed/%s", tc.name, term, tc.wantPrismCat)
			}
			if tc.wantPartialTxt != "" && term["content"] != tc.wantPartialTxt {
				t.Fatalf("prism %s content = %q, want %q", tc.name, term["content"], tc.wantPartialTxt)
			}
		})

		t.Run("local_"+tc.name, func(t *testing.T) {
			adapter, cleanup := newReadyLocalAdapterForEdgeTest(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = io.WriteString(w, tc.payload)
			})
			defer cleanup()

			body := map[string]any{"model": "edge-model", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": tc.stream}
			term, err := adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if term["execution_state"] != "failed" || term["error_category"] != tc.wantLocalCat || term["protocol_complete"] != false {
				t.Fatalf("local %s terminal = %+v, want failed/%s", tc.name, term, tc.wantLocalCat)
			}
			if !adapter.NativeUncertain() {
				t.Fatalf("local %s must set NativeUncertain on error frame", tc.name)
			}
		})
	}
}

func TestMalformedSSEParsingEdgeCases(t *testing.T) {
	cases := []struct {
		name         string
		wire         string
		wantPrismCat string
		wantLocalCat string
	}{
		{
			name:         "malformed_json_payload",
			wire:         "data: {not-json}\n\n",
			wantPrismCat: "invalid_sse_json",
			wantLocalCat: "lab_generation_json",
		},
		{
			name:         "premature_eof_missing_done",
			wire:         "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cut\"},\"finish_reason\":\"stop\"}]}\n\n",
			wantPrismCat: "missing_protocol_end",
			wantLocalCat: "lab_generation_done",
		},
		{
			name:         "done_without_finish_reason",
			wire:         "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"half\"}}]}\n\ndata: [DONE]\n\n",
			wantPrismCat: "missing_or_unexpected_finish_reason",
			wantLocalCat: "lab_generation_finish_reason",
		},
		{
			name:         "unexpected_finish_reason_error",
			wire:         "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"},\"finish_reason\":\"error\"}]}\n\ndata: [DONE]\n\n",
			wantPrismCat: "unexpected_finish_reason",
			wantLocalCat: "lab_generation_finish_reason",
		},
		{
			name:         "content_delta_after_finish_reason",
			wire:         "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"extra\"}}]}\n\ndata: [DONE]\n\n",
			wantPrismCat: "content_after_finish",
			wantLocalCat: "lab_generation_finish_reason",
		},
		{
			name:         "invalid_choices_non_array",
			wire:         "data: {\"choices\":\"bad\"}\n\n",
			wantPrismCat: "invalid_choices",
			wantLocalCat: "lab_generation_choices",
		},
		{
			name:         "invalid_utf8_in_sse_stream",
			wire:         "data: \xff\xfe\n\n",
			wantPrismCat: "protocol_error",
			wantLocalCat: "lab_generation_utf8",
		},
	}

	for _, tc := range cases {
		t.Run("prism_"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.wire)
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
			if term["execution_state"] != "failed" || term["error_category"] != tc.wantPrismCat || term["protocol_complete"] != false {
				t.Fatalf("prism %s = %+v, want failed/%s", tc.name, term, tc.wantPrismCat)
			}
		})

		t.Run("local_"+tc.name, func(t *testing.T) {
			adapter, cleanup := newReadyLocalAdapterForEdgeTest(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.wire)
			})
			defer cleanup()

			body := map[string]any{"model": "edge-model", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": true}
			term, err := adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if term["execution_state"] != "failed" || term["error_category"] != tc.wantLocalCat || term["protocol_complete"] != false {
				t.Fatalf("local %s = %+v, want failed/%s", tc.name, term, tc.wantLocalCat)
			}
			if !adapter.NativeUncertain() {
				t.Fatalf("local %s must mark NativeUncertain", tc.name)
			}
		})
	}

	t.Run("local_oversized_sse_frame", func(t *testing.T) {
		oversized := "data: " + strings.Repeat("a", MaxSSEFrameBytes+64) + "\n\n"
		adapter, cleanup := newReadyLocalAdapterForEdgeTest(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, oversized)
		})
		defer cleanup()

		body := map[string]any{"model": "edge-model", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": true}
		term, err := adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		if term["execution_state"] != "failed" || term["error_category"] != "lab_generation_size" || !adapter.NativeUncertain() {
			t.Fatalf("local oversized_sse_frame = %+v, uncertain=%v", term, adapter.NativeUncertain())
		}
	})

	t.Run("prism_oversized_sse_frame", func(t *testing.T) {
		chunk := strings.Repeat("a", 256*1024)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: ")
			for written := 0; written <= MaxResponseBytes; written += len(chunk) {
				if _, err := io.WriteString(w, chunk); err != nil {
					return
				}
			}
			_, _ = io.WriteString(w, "\n\n")
		}))
		defer srv.Close()

		adapter, err := NewPrismAdapter(srv.URL, Options{})
		if err != nil {
			t.Fatalf("NewPrismAdapter: %v", err)
		}
		defer adapter.Close()

		body := map[string]any{"model": "m", "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "stream": true}
		term, err := adapter.Generate(context.Background(), body, 15*time.Second, nil, nil)
		if err != nil {
			t.Fatalf("Generate: %v", err)
		}
		if term["execution_state"] != "failed" || term["error_category"] != "sse_event_too_large" || term["protocol_complete"] != false {
			t.Fatalf("prism oversized_sse_frame = %+v, want failed/sse_event_too_large", term)
		}
	})
}
