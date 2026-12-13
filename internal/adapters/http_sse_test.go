package adapters

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func TestLoopbackClientSecurityAndTransport(t *testing.T) {
	// Reject non-loopback origin.
	if _, err := NewLoopbackClient("http://example.com:8080", LoopbackClientOptions{}); err == nil {
		t.Fatal("expected error for non-loopback origin")
	}

	// Reject DNS rebinding where localhost resolves outside loopback.
	_, err := NewLoopbackClient("http://localhost:8080", LoopbackClientOptions{
		LookupHost: func(context.Context, string) ([]string, error) {
			return []string{"127.0.0.1", "192.0.2.1"}, nil
		},
	})
	var pf *evidence.PreflightError
	if !errors.As(err, &pf) || pf.Code != "localhost_resolved_outside_loopback" {
		t.Fatalf("expected localhost_resolved_outside_loopback, got %v", err)
	}

	// Verify localhost pins to 127.0.0.1 when both ::1 and 127.0.0.1 are returned.
	cPin, err := NewLoopbackClient("http://localhost:8080", LoopbackClientOptions{
		LookupHost: func(context.Context, string) ([]string, error) {
			return []string{"::1", "127.0.0.1"}, nil
		},
	})
	if err != nil {
		t.Fatalf("pin localhost: %v", err)
	}
	if cPin.Origin != "http://127.0.0.1:8080" {
		t.Fatalf("pinned origin = %q, want http://127.0.0.1:8080", cPin.Origin)
	}

	// Verify env proxy is ignored, redirects are NOT followed, and Bearer secret is attached.
	t.Setenv("HTTP_PROXY", "http://198.51.100.1:9999")
	t.Setenv("HTTPS_PROXY", "http://198.51.100.1:9999")
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if r.URL.Path == "/redir" {
			w.Header().Set("Location", "/final")
			w.WriteHeader(http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	lc, err := NewLoopbackClient(srv.URL, LoopbackClientOptions{Secret: "top-secret-42"})
	if err != nil {
		t.Fatalf("new loopback client: %v", err)
	}
	defer lc.Close()

	req, err := lc.NewRequest(context.Background(), http.MethodGet, "/redir", nil, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := lc.Do(req)
	if err != nil {
		t.Fatalf("do /redir (must ignore HTTP_PROXY): %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302 (redirects must be disabled)", resp.StatusCode)
	}
	if gotAuth != "Bearer top-secret-42" {
		t.Fatalf("Authorization = %q, want Bearer top-secret-42", gotAuth)
	}
}

func TestSSEDecoderFramingUTF8AndCaps(t *testing.T) {
	dec := NewSSEDecoder(SSEDecoderOptions{})
	// Split a 3-byte UTF-8 rune ("中" = E4 B8 AD) and CRLF blank line across chunks.
	part1 := []byte("data: hello \xe4")
	part2 := []byte("\xb8\xad\r\ndata:  spaced\r\n:comment ignored\r\n\r\n")
	ev1, err := dec.Feed(part1)
	if err != nil || len(ev1) != 0 {
		t.Fatalf("part1 = (%v, %v)", ev1, err)
	}
	ev2, err := dec.Feed(part2)
	if err != nil {
		t.Fatalf("part2 err: %v", err)
	}
	if len(ev2) != 1 || ev2[0] != "hello 中\n spaced" {
		t.Fatalf("events = %q, want [%q]", ev2, "hello 中\n spaced")
	}
	if err := dec.Finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}

	// Trailing incomplete frame rejected on Finish.
	inc := NewSSEDecoder(SSEDecoderOptions{})
	if _, err := inc.Feed([]byte("data: partial\n")); err != nil {
		t.Fatalf("feed partial: %v", err)
	}
	var pe *ProtocolError
	if err := inc.Finish(); !errors.As(err, &pe) || pe.Reason != "incomplete_sse_event" {
		t.Fatalf("expected incomplete_sse_event, got %v", err)
	}

	// Trailing incomplete UTF-8 rejected on Finish.
	truncUTF8 := NewSSEDecoder(SSEDecoderOptions{})
	if _, err := truncUTF8.Feed([]byte("data: \xe4\xb8")); err != nil {
		t.Fatalf("feed trunc utf8: %v", err)
	}
	if err := truncUTF8.Finish(); !errors.Is(err, ErrInvalidUTF8) {
		t.Fatalf("expected ErrInvalidUTF8, got %v", err)
	}

	// Buffer cap enforced.
	capped := NewSSEDecoder(SSEDecoderOptions{MaxBufferBytes: 16})
	if _, err := capped.Feed([]byte(strings.Repeat("a", 17))); !errors.As(err, &pe) || pe.Reason != "sse_event_too_large" {
		t.Fatalf("expected sse_event_too_large, got %v", err)
	}

	// Optional invalid field check + custom UTF8 reason.
	strict := NewSSEDecoder(SSEDecoderOptions{
		ErrorFactory:       func(r string) error { return &FitTransportError{Reason: r} },
		InvalidFieldReason: "invalid_sse_field",
		AllowedPrefixes:    []string{":", "event:"},
		UTF8Reason:         "invalid_utf8",
	})
	var fe *FitTransportError
	if _, err := strict.Feed([]byte("unknown: x\n\n")); !errors.As(err, &fe) || fe.Reason != "invalid_sse_field" {
		t.Fatalf("expected invalid_sse_field, got %v", err)
	}
	if _, err := strict.Feed([]byte{0xff}); !errors.As(err, &fe) || fe.Reason != "invalid_utf8" {
		t.Fatalf("expected invalid_utf8, got %v", err)
	}
}
