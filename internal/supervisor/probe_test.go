package supervisor

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProbeHealthDiagnostics(t *testing.T) {
	t.Run("empty endpoint", func(t *testing.T) {
		res := ProbeHealth(context.Background(), nil, HealthProbeOptions{})
		if res.Ready || res.FailureReason != "invalid_endpoint" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("connection refused transport_error", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()

		res := ProbeHealth(context.Background(), nil, HealthProbeOptions{Endpoint: "http://" + addr})
		if res.Ready || res.FailureReason != "transport_error" || !strings.HasSuffix(res.ProbeURL, "/health") || res.Detail == "" {
			t.Fatalf("expected transport_error diagnostics, got %+v", res)
		}
	})

	t.Run("HTTP 503 with secret redacted in detail", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("loading model with Bearer secret-token-999"))
		}))
		defer srv.Close()

		res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{Endpoint: srv.URL})
		if res.Ready || res.FailureReason != "http_status" || res.HTTPStatus != http.StatusServiceUnavailable {
			t.Fatalf("expected http_status 503, got %+v", res)
		}
		if strings.Contains(res.Detail, "secret-token-999") || !strings.Contains(res.Detail, "HTTP 503") {
			t.Fatalf("unexpected detail: %q", res.Detail)
		}
	})

	t.Run("MLX-VLM invalid JSON", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("{bad-json"))
		}))
		defer srv.Close()

		res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{
			Endpoint:      srv.URL,
			RequireMLXVLM: true,
		})
		if res.Ready || res.FailureReason != "invalid_json" || res.HTTPStatus != http.StatusOK || res.Detail == "" {
			t.Fatalf("expected invalid_json diagnostics, got %+v", res)
		}
	})

	t.Run("strict JSON mismatch not_ready and invalid_json", func(t *testing.T) {
		body := `{"service":"strata","loaded":false}`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(body))
		}))
		defer srv.Close()

		res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{
			Endpoint:      srv.URL,
			RequireStrata: true,
		})
		if res.Ready || res.FailureReason != "not_ready" || res.HTTPStatus != http.StatusOK || !strings.Contains(res.Detail, "loaded") {
			t.Fatalf("expected not_ready diagnostics for strata, got %+v", res)
		}

		body = "not-json"
		res = ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{
			Endpoint:      srv.URL,
			RequireStrata: true,
		})
		if res.Ready || res.FailureReason != "invalid_json" || res.HTTPStatus != http.StatusOK {
			t.Fatalf("expected invalid_json diagnostics for strata, got %+v", res)
		}
	})

	t.Run("truncated JSON health body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"` + strings.Repeat("a", maxProbeBodyBytes+128) + `"}`))
		}))
		defer srv.Close()

		res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{Endpoint: srv.URL})
		if res.Ready || res.FailureReason != "body_truncated" || res.HTTPStatus != http.StatusOK {
			t.Fatalf("expected body_truncated diagnostics, got %+v", res)
		}
	})

	t.Run("models fallback captures 503 diagnostics", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/health" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("models warming up"))
		}))
		defer srv.Close()

		res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{
			Endpoint:            srv.URL,
			AllowModelsFallback: true,
		})
		if res.Ready || !res.UseModelsFallback || res.FailureReason != "http_status" || res.HTTPStatus != http.StatusServiceUnavailable || !strings.HasSuffix(res.ProbeURL, "/v1/models") {
			t.Fatalf("expected /v1/models http_status diagnostics, got %+v", res)
		}
	})
}
