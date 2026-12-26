package adapters

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLocalAdapterStreamingAndNonStreamingToolCalls(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		stream, _ := body["stream"].(bool)
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			chunks := []string{
				`data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"run_command","arguments":"{\"cmd\":"}}]},"finish_reason":null}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"ps aux\"}"}}]},"finish_reason":null}]}`,
				`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":20,"completion_tokens":12,"total_tokens":32}}`,
				`data: [DONE]`,
			}
			for _, c := range chunks {
				_, _ = w.Write([]byte(c + "\n\n"))
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_2","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"/etc/hosts\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":15,"completion_tokens":9,"total_tokens":24}}`))
	}))
	defer srv.Close()

	adapter, err := NewLocalEngineAdapter(srv.URL, Options{})
	if err != nil {
		t.Fatalf("NewLocalEngineAdapter: %v", err)
	}
	defer adapter.Close()
	adapter.SetQueueReady(true)

	cfg := map[string]any{
		"engine":     map[string]any{"family": "llama-cpp", "served_model": "demo-model"},
		"generation": map[string]any{"temperature": 0.0, "max_tokens": 256},
	}
	tools := []map[string]any{
		{"type": "function", "function": map[string]any{"name": "run_command", "parameters": map[string]any{"type": "object"}}},
	}
	msgs := []any{map[string]any{"role": "user", "content": "check processes"}}

	// 1. Streaming tool_calls assembly.
	streamBody := BuildToolRequestBody(adapter, cfg, msgs, tools, true)
	term, err := adapter.Generate(context.Background(), streamBody, 5*time.Second, nil, nil)
	if err != nil {
		t.Fatalf("streaming Generate: %v", err)
	}
	if term["execution_state"] != "completed" || term["raw_finish_reason"] != "tool_calls" {
		t.Fatalf("unexpected streaming terminal: %+v", term)
	}
	calls := ParseToolCallMaps(term["tool_calls"])
	if len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Name != "run_command" || calls[0].Arguments != `{"cmd":"ps aux"}` {
		t.Fatalf("unexpected streamed tool_calls: %+v", calls)
	}

	// 2. Non-streaming tool_calls with content=null.
	adapter.SetQueueReady(true)
	nonStreamBody := BuildToolRequestBody(adapter, cfg, msgs, tools, false)
	term2, err := adapter.Generate(context.Background(), nonStreamBody, 5*time.Second, nil, nil)
	if err != nil {
		t.Fatalf("non-streaming Generate: %v", err)
	}
	calls2 := ParseToolCallMaps(term2["tool_calls"])
	if len(calls2) != 1 || calls2[0].ID != "call_2" || calls2[0].Name != "read_file" {
		t.Fatalf("unexpected non-streamed tool_calls: %+v", calls2)
	}

	// 3. Without tools in request body, finish_reason="tool_calls" must remain rejected.
	adapter.SetQueueReady(true)
	plainBody := adapter.RequestBody(cfg, "hello", true)
	termPlain, err := adapter.Generate(context.Background(), plainBody, 5*time.Second, nil, nil)
	if err != nil {
		t.Fatalf("plain Generate returned unexpected error: %v", err)
	}
	if termPlain["execution_state"] != "failed" {
		t.Fatalf("expected failure when tool_calls arrives without tools requested, got %+v", termPlain)
	}
}

func TestPrismAdapterToolCallsStreamingAndNonStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			lines := []string{
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"p_1","type":"function","function":{"name":"list_dir","arguments":"{\"path\":"}}]},"finish_reason":null}]}`,
				`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"/tmp\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`,
				`data: [DONE]`,
			}
			_, _ = w.Write([]byte(strings.Join(lines, "\n\n") + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"p_2","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":4}}`))
	}))
	defer srv.Close()

	adapter, err := NewPrismAdapter(srv.URL, Options{})
	if err != nil {
		t.Fatalf("NewPrismAdapter: %v", err)
	}
	defer adapter.Close()

	cfg := map[string]any{
		"engine":     map[string]any{"served_model": "demo"},
		"generation": map[string]any{"temperature": 0.0, "max_tokens": 128},
	}
	tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "list_dir"}}}
	msgs := []any{map[string]any{"role": "user", "content": "list /tmp"}}

	for _, stream := range []bool{true, false} {
		body := BuildToolRequestBody(adapter, cfg, msgs, tools, stream)
		term, err := adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
		if err != nil {
			t.Fatalf("Prism Generate(stream=%v): %v", stream, err)
		}
		if term["execution_state"] != "completed" || term["raw_finish_reason"] != "tool_calls" {
			t.Fatalf("Prism stream=%v unexpected terminal: %+v", stream, term)
		}
		calls := ParseToolCallMaps(term["tool_calls"])
		if len(calls) != 1 || calls[0].Name == "" {
			t.Fatalf("Prism stream=%v missing parsed tool_calls: %+v", stream, calls)
		}
	}
}

func TestToolCallValidationRejectsNonStringFieldsEmptyObjectsAndTruncatedMaps(t *testing.T) {
	t.Run("rejects_non_string_fields_in_prism_and_accumulator", func(t *testing.T) {
		badPayloads := []struct {
			name string
			json string
		}{
			{
				name: "object_arguments",
				json: `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":{"path":"/etc/hosts"}}}]},"finish_reason":"tool_calls"}]}`,
			},
			{
				name: "int_name",
				json: `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":42,"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
			},
			{
				name: "int_id",
				json: `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":99,"type":"function","function":{"name":"read_file","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
			},
			{
				name: "bool_type",
				json: `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":true,"function":{"name":"read_file","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
			},
		}

		for _, tc := range badPayloads {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, tc.json)
				}))
				defer srv.Close()

				adapter, err := NewPrismAdapter(srv.URL, Options{})
				if err != nil {
					t.Fatalf("NewPrismAdapter: %v", err)
				}
				defer adapter.Close()

				body := map[string]any{
					"model":    "m",
					"messages": []any{map[string]any{"role": "user", "content": "read"}},
					"tools":    []any{map[string]any{"type": "function", "function": map[string]any{"name": "read_file"}}},
					"stream":   false,
				}
				term, err := adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
				if err != nil {
					t.Fatalf("Generate: %v", err)
				}
				if term["execution_state"] != "failed" || term["error_category"] != "invalid_delta" {
					t.Fatalf("expected failed/invalid_delta for %s, got %+v", tc.name, term)
				}
			})
		}
	})

	t.Run("rejects_empty_and_nameless_tool_calls", func(t *testing.T) {
		cases := []struct {
			name    string
			payload string
			wantCat string
		}{
			{
				name:    "empty_object_array",
				payload: `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{}]},"finish_reason":"tool_calls"}]}`,
				wantCat: "invalid_delta",
			},
			{
				name:    "empty_function_object",
				payload: `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"index":0,"function":{}}]},"finish_reason":"tool_calls"}]}`,
				wantCat: "invalid_delta",
			},
			{
				name:    "blank_name_only",
				payload: `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"  ","arguments":""}}]},"finish_reason":"tool_calls"}]}`,
				wantCat: "empty_tool_calls",
			},
			{
				name:    "mixed_valid_and_nameless",
				payload: `{"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"read_file","arguments":"{}"}},{"id":"call_2","type":"function","function":{"name":"","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
				wantCat: "invalid_delta",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, tc.payload)
				}))
				defer srv.Close()

				adapter, err := NewPrismAdapter(srv.URL, Options{})
				if err != nil {
					t.Fatalf("NewPrismAdapter: %v", err)
				}
				defer adapter.Close()

				body := map[string]any{
					"model":    "m",
					"messages": []any{map[string]any{"role": "user", "content": "read"}},
					"tools":    []any{map[string]any{"type": "function", "function": map[string]any{"name": "read_file"}}},
					"stream":   false,
				}
				term, err := adapter.Generate(context.Background(), body, 5*time.Second, nil, nil)
				if err != nil {
					t.Fatalf("Generate: %v", err)
				}
				if term["execution_state"] != "failed" || term["error_category"] != tc.wantCat {
					t.Fatalf("expected failed/%s, got %+v", tc.wantCat, term)
				}
			})
		}
	})

	t.Run("streaming_tool_call_with_null_followup_fields_succeeds", func(t *testing.T) {
		var acc ToolCallAccumulator
		if err := acc.AcceptDelta([]any{
			map[string]any{"index": 0, "id": "call_1", "type": "function", "function": map[string]any{"name": "", "arguments": ""}},
		}); err != nil {
			t.Fatalf("chunk 1: %v", err)
		}
		if err := acc.AcceptDelta([]any{
			map[string]any{"index": 0, "id": nil, "type": nil, "function": map[string]any{"name": "read_file", "arguments": nil}},
		}); err != nil {
			t.Fatalf("chunk 2: %v", err)
		}
		if err := acc.AcceptDelta([]any{
			map[string]any{"index": 0, "function": map[string]any{"name": nil, "arguments": `{"path":"a"}`}},
		}); err != nil {
			t.Fatalf("chunk 3: %v", err)
		}
		calls, err := acc.CallsStrict()
		if err != nil || len(calls) != 1 || calls[0].ID != "call_1" || calls[0].Name != "read_file" || calls[0].Arguments != `{"path":"a"}` {
			t.Fatalf("unexpected calls=(%+v, %v)", calls, err)
		}
	})

	t.Run("ParseToolCallMaps_and_Strict_do_not_truncate_on_error", func(t *testing.T) {
		raw := []any{
			map[string]any{"index": 0, "id": "call_ok", "function": map[string]any{"name": "a", "arguments": "{}"}},
			"NOT_AN_OBJECT",
			map[string]any{"index": 2, "id": "call_lost", "function": map[string]any{"name": "b", "arguments": "{}"}},
		}
		if _, err := ParseToolCallMapsStrict(raw); err == nil {
			t.Fatal("expected ParseToolCallMapsStrict to reject malformed element")
		}
		if got := ParseToolCallMaps(raw); got != nil {
			t.Fatalf("expected ParseToolCallMaps to return nil on malformed input rather than truncated list, got %#v", got)
		}
		if _, err := ParseToolCallMapsStrict([]any{map[string]any{}}); err == nil {
			t.Fatal("expected ParseToolCallMapsStrict to reject [{}]")
		}
		if got := ParseToolCallMaps([]any{map[string]any{}}); got != nil {
			t.Fatalf("expected ParseToolCallMaps([{}]) == nil, got %#v", got)
		}

		// Atomic AcceptDelta: failing element 1 must not leave element 0 in slots.
		var acc ToolCallAccumulator
		if err := acc.AcceptDelta(raw); err == nil {
			t.Fatal("expected AcceptDelta error")
		}
		if got := acc.Calls(); got != nil {
			t.Fatalf("expected atomic AcceptDelta to leave slots empty on error, got %#v", got)
		}
	})
}
