package remotenode

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func testServerPort(t *testing.T, rawURL string) int {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse port: %v", err)
	}
	return port
}

func TestRemoteProbeRejectsHealth503AndUnloadedStrata(t *testing.T) {
	t.Run("health 503 with models 200 stays not ready", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data":[{"id":"qwen4"}]}`))
			case "/health":
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		ready, _, fatalErr := probeServiceDetailed(context.Background(), testServerPort(t, srv.URL), time.Second)
		if ready || fatalErr != "" {
			t.Fatalf("expected ready=false fatalErr=\"\" on /health 503, got ready=%v fatal=%q", ready, fatalErr)
		}
	})

	t.Run("strata health payload checks loaded flag", func(t *testing.T) {
		loaded := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/health":
				w.WriteHeader(http.StatusOK)
				if loaded {
					_, _ = w.Write([]byte(`{"service":"strata","loaded":true}`))
				} else {
					_, _ = w.Write([]byte(`{"service":"strata","loaded":false}`))
				}
			case "/v1/models":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"data":[{"id":"strata-model"}]}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		port := testServerPort(t, srv.URL)
		if ready, _, _ := probeServiceDetailed(context.Background(), port, time.Second); ready {
			t.Fatal("expected strata loaded=false to report ready=false")
		}
		loaded = true
		ready, served, fatalErr := probeServiceDetailed(context.Background(), port, time.Second)
		if !ready || served != "strata-model" || fatalErr != "" {
			t.Fatalf("expected strata loaded=true ready with served model, got ready=%v served=%q fatal=%q", ready, served, fatalErr)
		}
	})
}
