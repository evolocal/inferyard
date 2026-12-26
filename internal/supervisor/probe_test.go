package supervisor

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

	t.Run("HTTP 503 omits raw response body from detail", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":"loading","api_key":"secret-token-999"}`))
		}))
		defer srv.Close()

		res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{Endpoint: srv.URL})
		if res.Ready || res.FailureReason != "http_status" || res.HTTPStatus != http.StatusServiceUnavailable {
			t.Fatalf("expected http_status 503, got %+v", res)
		}
		if res.Detail != "HTTP 503" || strings.Contains(res.Detail, "secret-token-999") {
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

func TestProbeHealthModelsFallbackAndMalformedJSONFailClosed(t *testing.T) {
	badModels := []struct {
		name       string
		body       string
		wantReason string
	}{
		{"malformed_json", `{"data":[{"id":"m1"`, "invalid_json"},
		{"html_error_page_200", `<html><body>502 Bad Gateway</body></html>`, "invalid_json"},
		{"empty_200", ``, "invalid_json"},
		{"null_json", `null`, "invalid_json"},
		{"array_json", `[]`, "invalid_json"},
		{"missing_data", `{}`, "invalid_json"},
		{"null_data", `{"data":null}`, "invalid_json"},
		{"string_data", `{"data":"oops"}`, "invalid_json"},
		{"truncated_over_64kb", `{"data":[{"id":"` + strings.Repeat("x", maxProbeBodyBytes+1024) + `"}]}`, "body_truncated"},
	}
	for _, tc := range badModels {
		t.Run("models_"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/health" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{
				Endpoint:            srv.URL,
				AllowModelsFallback: true,
				Timeout:             time.Second,
			})
			if res.Ready || !res.UseModelsFallback || res.FailureReason != tc.wantReason || res.HTTPStatus != http.StatusOK {
				t.Fatalf("ProbeHealth(/v1/models=%s) = %+v, want Ready=false FailureReason=%q", tc.name, res, tc.wantReason)
			}
			if tc.wantReason == "body_truncated" {
				if got := ProbeServedModel(context.Background(), srv.Client(), srv.URL, time.Second); got != "" {
					t.Fatalf("ProbeServedModel(truncated) = %q, want empty", got)
				}
			}
		})
	}

	for _, tc := range []struct {
		name      string
		body      string
		wantModel string
	}{
		{"empty_data_array", `{"object":"list","data":[]}`, ""},
		{"valid_models_list", `{"object":"list","data":[{"id":"qwen-test"}]}`, "qwen-test"},
	} {
		t.Run("models_valid_"+tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/health" {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{
				Endpoint:            srv.URL,
				AllowModelsFallback: true,
				Timeout:             time.Second,
			})
			if !res.Ready || !res.UseModelsFallback || res.ServedModel != tc.wantModel {
				t.Fatalf("ProbeHealth(valid %s) = %+v, want Ready=true ServedModel=%q", tc.name, res, tc.wantModel)
			}
		})
	}

	for _, body := range []string{`{"broken_json": `, `[1, 2`, `{"status":"ok"} trailing`} {
		t.Run("health_malformed_json", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{
				Endpoint: srv.URL,
				Timeout:  time.Second,
			})
			if res.Ready || res.FailureReason != "invalid_json" {
				t.Fatalf("ProbeHealth(/health=%q) = %+v, want Ready=false FailureReason=invalid_json", body, res)
			}
		})
	}

	for _, body := range []string{`ok`, ``, `{"status":"ok"}`} {
		t.Run("health_valid_generic", func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			res := ProbeHealth(context.Background(), srv.Client(), HealthProbeOptions{
				Endpoint: srv.URL,
				Timeout:  time.Second,
			})
			if !res.Ready {
				t.Fatalf("ProbeHealth(/health=%q) = %+v, want Ready=true", body, res)
			}
		})
	}

	t.Run("strict_modes_reject_truncated_body", func(t *testing.T) {
		pad := strings.Repeat(" ", maxProbeBodyBytes+128)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"service":"strata","loaded":true,"model_ready":true}` + pad))
		}))
		defer srv.Close()

		for _, opts := range []HealthProbeOptions{
			{Endpoint: srv.URL, RequireMLXVLM: true, Timeout: time.Second},
			{Endpoint: srv.URL, RequireStrata: true, Timeout: time.Second},
		} {
			res := ProbeHealth(context.Background(), srv.Client(), opts)
			if res.Ready || res.FailureReason != "body_truncated" {
				t.Fatalf("strict ProbeHealth(%+v) = %+v, want body_truncated", opts, res)
			}
		}
	})
}
