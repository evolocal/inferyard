package adapters

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

func TestPrismAdapterStreamingWhitespaceTTFTAndRedaction(t *testing.T) {
	secret := "secret-prism-token"
	var tick atomic.Int64
	tick.Store(1000)
	clock := func() int64 { return tick.Add(10) }

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`{"choices":[{"index":0,"delta":{"reasoning_content":" "},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":" "},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"<think>hi secret-pri"},"finish_reason":null}]}`,
			`{"choices":[{"index":0,"delta":{"content":"sm-token!</think>"},"finish_reason":"stop"}],"timings":{"cache_n":0,"prompt_n":12,"prompt_ms":50.0,"predicted_n":5,"predicted_ms":100.0}}`,
			`{"choices":[],"usage":{"prompt_tokens":12,"completion_tokens":5}}`,
		}
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	adapter, err := NewPrismAdapter(srv.URL, Options{Secret: secret, Clock: clock})
	if err != nil {
		t.Fatalf("new prism adapter: %v", err)
	}
	defer adapter.Close()
	adapter.SetCaptureArrivals(true)

	var events []string
	var capturedTiming map[string]any
	res, err := adapter.Generate(context.Background(), map[string]any{"stream": true}, 5*time.Second, func(kind string, data map[string]any, ts int64) error {
		events = append(events, kind)
		if kind == "engine_timings" {
			capturedTiming = data
		}
		return nil
	}, nil)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if res["execution_state"] != "completed" || res["protocol_complete"] != true {
		t.Fatalf("unexpected terminal: %#v", res)
	}
	if res["content"] != " <think>hi [REDACTED]!</think>" {
		t.Fatalf("content = %q, want redacted content with preserved <think>", res["content"])
	}
	if res["reasoning"] != " " {
		t.Fatalf("reasoning = %q, want single space", res["reasoning"])
	}
	if !adapter.LastState().Redacted {
		t.Fatal("expected LastState().Redacted == true")
	}
	if res["t_first_content_ns"] == nil || res["t_first_answer_ns"] == nil {
		t.Fatalf("expected non-nil TTFT timestamps on whitespace deltas: %#v", res)
	}
	if capturedTiming == nil || capturedTiming["definition"] != timing.Definition || capturedTiming["final"] != true {
		t.Fatalf("unexpected engine_timings: %#v", capturedTiming)
	}
}

func TestPrismTemplateSourceAndMatchesTemplateContract(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"{{ messages }}\n", "{{ messages }}"},
		{"a\r\nb\r\n", "a\nb"},
		{"a\rb\r", "a\nb\n"},
		{"a\n\n", "a\n"},
		{"a\r\n\r\n", "a\n"},
		{" \t{{ messages }} ", " \t{{ messages }} "},
	} {
		if got := prismTemplateSource(tc.in); got != tc.want {
			t.Fatalf("prismTemplateSource(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	raw := "{{ messages }}\r\n"
	norm := prismTemplateSource(raw)
	sha := evidence.SHA256Bytes([]byte(raw))
	model := map[string]any{"template_sha256": sha}
	validBind := map[string]any{"profile": PrismTemplateProfile, "source": raw}

	for _, tc := range []struct {
		name  string
		props map[string]any
		bind  map[string]any
		want  bool
	}{
		{"nil_binding_raw_sha_match", map[string]any{"chat_template": raw}, nil, true},
		{"nil_binding_norm_sha_mismatch", map[string]any{"chat_template": norm}, nil, false},
		{"prism_build_accepts_norm", map[string]any{"build_info": PrismBuild, "chat_template": norm}, validBind, true},
		{"prism_build_rejects_unnormalized_raw", map[string]any{"build_info": PrismBuild, "chat_template": raw}, validBind, false},
		{"other_build_accepts_raw", map[string]any{"build_info": "b11146-7fe450e19", "chat_template": raw}, validBind, true},
		{"empty_build_rejected", map[string]any{"build_info": "", "chat_template": norm}, validBind, false},
		{"extra_binding_key_rejected", map[string]any{"build_info": PrismBuild, "chat_template": norm}, map[string]any{"profile": PrismTemplateProfile, "source": raw, "x": 1}, false},
		{"wrong_profile_rejected", map[string]any{"build_info": PrismBuild, "chat_template": norm}, map[string]any{"profile": "other", "source": raw}, false},
		{"non_string_template_rejected", map[string]any{"build_info": PrismBuild, "chat_template": 123}, validBind, false},
	} {
		if got := MatchesTemplate(model, tc.props, tc.bind); got != tc.want {
			t.Fatalf("%s: MatchesTemplate=%v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCheckGPUOffloadBackends(t *testing.T) {
	ptrStr := func(s string) *string { return &s }
	assertCode := func(err error, want string) {
		t.Helper()
		var pf *evidence.PreflightError
		if !errors.As(err, &pf) || pf.Code != want {
			t.Fatalf("err = %v, want PreflightError(%q)", err, want)
		}
	}
	for _, backend := range []string{"cuda", "metal", "hip", "rocm"} {
		for _, valid := range []string{"auto", "all", "1", "99"} {
			if err := CheckGPUOffload(backend, ptrStr(valid)); err != nil {
				t.Fatalf("CheckGPUOffload(%s, %q) = %v, want nil", backend, valid, err)
			}
		}
		wantCode := backend + "_offload_not_requested"
		for _, invalid := range []*string{nil, ptrStr("0"), ptrStr("-1"), ptrStr("invalid")} {
			assertCode(CheckGPUOffload(backend, invalid), wantCode)
		}
	}
	if err := CheckGPUOffload("cpu", ptrStr("0")); err != nil {
		t.Fatalf("CheckGPUOffload(cpu, 0) = %v, want nil", err)
	}
	for _, invalid := range []*string{nil, ptrStr("99"), ptrStr("auto")} {
		assertCode(CheckGPUOffload("cpu", invalid), "required_startup_option_unverified")
	}
}
