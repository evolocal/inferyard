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

func TestRemoteBuildServiceProcessEnvScrubsSensitiveVars(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"OPENAI_API_KEY=sk-live-parent-secret",
		"HF_TOKEN=hf_parent_token_1234",
		"DYLD_INSERT_LIBRARIES=/tmp/inject.dylib",
		"LD_PRELOAD=/tmp/inject.so",
		"HTTPS_PROXY=https://user:pass@proxy.local:8080",
		"SAFE_KEEP=yes",
	}
	extra := map[string]string{
		"PLAN_SAFE":   "ok",
		"PLAN_SECRET": "must-be-dropped",
		"PLAN_PROXY":  "http://bob:pw@proxy.local:3128",
	}
	env := buildServiceProcessEnv(base, extra, "llama-cpp")
	got := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := cutEnvKV(kv); ok {
			got[k] = v
		}
	}
	for _, forbidden := range []string{
		"OPENAI_API_KEY", "HF_TOKEN", "DYLD_INSERT_LIBRARIES", "LD_PRELOAD",
		"HTTPS_PROXY", "PLAN_SECRET", "PLAN_PROXY",
	} {
		if val, exists := got[forbidden]; exists {
			t.Fatalf("sensitive env %s=%q leaked into remotenode child env", forbidden, val)
		}
	}
	if got["SAFE_KEEP"] != "yes" || got["PLAN_SAFE"] != "ok" || got["LLAMA_ARG_FIT"] != "off" {
		t.Fatalf("expected safe vars and fast-start defaults preserved, got %+v", got)
	}
}

func TestRemoteSanitizeDiagnosticLineUsesSharedRedaction(t *testing.T) {
	raw := "\x1b[31mERROR\x1b[0m --api-key supersecret https://alice:pw@host.local Authorization: Bearer tok123456 sk-live12345678 hf_abcdef123456 ghp_abcdef123456"
	got := sanitizeDiagnosticLine(raw, 512)
	for _, leaked := range []string{"\x1b[", "supersecret", "alice:pw", "tok123456", "sk-live12345678", "hf_abcdef123456", "ghp_abcdef123456"} {
		if containsSubstr(got, leaked) {
			t.Fatalf("sensitive fragment %q leaked in sanitized line: %q", leaked, got)
		}
	}
}

func cutEnvKV(s string) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == '=' {
			return s[:i], s[i+1:], true
		}
	}
	return "", "", false
}

func containsSubstr(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
