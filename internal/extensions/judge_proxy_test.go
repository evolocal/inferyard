package extensions

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestJudgeProxyForwardAndKeyInjection(t *testing.T) {
	for _, suffix := range []string{"", "/v1"} {
		name := "root_upstream"
		if suffix != "" {
			name = "v1_upstream"
		}
		t.Run(name, func(t *testing.T) {
			var gotPath, gotAuth string
			var gotBody string
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				b, _ := io.ReadAll(r.Body)
				gotBody = string(b)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"message":{"content":"ok"}}]}`))
			}))
			defer upstream.Close()

			const upstreamSecret = "sk-upstream-secret-never-leak"
			proxy, err := StartJudgeProxy(context.Background(), JudgeProxyConfig{
				UpstreamURL: upstream.URL + suffix,
				APIKey:      upstreamSecret,
			})
			if err != nil {
				t.Fatalf("StartJudgeProxy failed: %v", err)
			}
			defer func() { _ = proxy.Close() }()

			if !strings.HasPrefix(proxy.BaseURL(), "http://127.0.0.1:") || !strings.HasSuffix(proxy.BaseURL(), "/v1") {
				t.Fatalf("unexpected BaseURL: %q", proxy.BaseURL())
			}
			if len(proxy.Token()) != 64 {
				t.Fatalf("expected 64-char hex token, got len=%d (%q)", len(proxy.Token()), proxy.Token())
			}
			if raw, err := hex.DecodeString(proxy.Token()); err != nil || len(raw) != 32 {
				t.Fatalf("token is not valid 32-byte hex: err=%v len=%d", err, len(raw))
			}
			if strings.Contains(proxy.Token(), upstreamSecret) {
				t.Fatal("proxy token must never contain upstream secret")
			}

			reqBody := `{"model":"gpt-test","messages":[{"role":"user","content":"score this"}]}`
			req, err := http.NewRequest(http.MethodPost, proxy.BaseURL()+"/chat/completions", strings.NewReader(reqBody))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+proxy.Token())
			req.Header.Set("Content-Type", "application/json")

			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("proxy request failed: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()
			respBody, _ := io.ReadAll(resp.Body)

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("expected 200, got %d: %s", resp.StatusCode, string(respBody))
			}
			if gotPath != "/v1/chat/completions" {
				t.Fatalf("upstream got path %q, want /v1/chat/completions", gotPath)
			}
			if gotAuth != "Bearer "+upstreamSecret {
				t.Fatalf("upstream got Authorization %q, want injected APIKey", gotAuth)
			}
			if gotBody != reqBody {
				t.Fatalf("upstream body mismatch: got %q want %q", gotBody, reqBody)
			}
			if strings.Contains(string(respBody), upstreamSecret) {
				t.Fatal("upstream secret leaked in response body")
			}
			for k, vals := range resp.Header {
				for _, v := range vals {
					if strings.Contains(v, upstreamSecret) {
						t.Fatalf("upstream secret leaked in response header %s", k)
					}
				}
			}
		})
	}

	t.Run("no_api_key_strips_proxy_auth", func(t *testing.T) {
		var gotAuth string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotAuth = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		defer upstream.Close()

		proxy, err := StartJudgeProxy(context.Background(), JudgeProxyConfig{
			UpstreamURL: upstream.URL,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = proxy.Close() }()

		req, _ := http.NewRequest(http.MethodPost, proxy.BaseURL()+"/chat/completions", strings.NewReader(`{"model":"m"}`))
		req.Header.Set("Authorization", "Bearer "+proxy.Token())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		if gotAuth != "" {
			t.Fatalf("expected empty upstream Authorization when APIKey unset, got %q", gotAuth)
		}
	})
}

func TestJudgeProxyAuthAndRouting(t *testing.T) {
	upstreamCalled := false
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamCalled = true
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	proxy, err := StartJudgeProxy(context.Background(), JudgeProxyConfig{
		UpstreamURL: upstream.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proxy.Close() }()

	rootURL := strings.TrimSuffix(proxy.BaseURL(), "/v1")

	cases := []struct {
		name       string
		method     string
		url        string
		auth       string
		body       string
		wantStatus int
	}{
		{
			name:       "missing_auth",
			method:     http.MethodPost,
			url:        proxy.BaseURL() + "/chat/completions",
			body:       `{}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "wrong_token",
			method:     http.MethodPost,
			url:        proxy.BaseURL() + "/chat/completions",
			auth:       "Bearer " + strings.Repeat("0", 64),
			body:       `{}`,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "wrong_path_models",
			method:     http.MethodPost,
			url:        proxy.BaseURL() + "/models",
			auth:       "Bearer " + proxy.Token(),
			body:       `{}`,
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "wrong_path_root",
			method:     http.MethodGet,
			url:        rootURL + "/health",
			auth:       "Bearer " + proxy.Token(),
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "non_post_get",
			method:     http.MethodGet,
			url:        proxy.BaseURL() + "/chat/completions",
			auth:       "Bearer " + proxy.Token(),
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "non_post_put",
			method:     http.MethodPut,
			url:        proxy.BaseURL() + "/chat/completions",
			auth:       "Bearer " + proxy.Token(),
			body:       `{}`,
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "body_too_large",
			method:     http.MethodPost,
			url:        proxy.BaseURL() + "/chat/completions",
			auth:       "Bearer " + proxy.Token(),
			body:       strings.Repeat("a", judgeMaxBodyBytes+1024),
			wantStatus: http.StatusRequestEntityTooLarge,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("request failed: %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d, want %d", resp.StatusCode, tc.wantStatus)
			}
		})
	}
	if upstreamCalled {
		t.Fatal("upstream must not be called for rejected requests")
	}
}

func TestJudgeProxyModelOverride(t *testing.T) {
	var upstreamPayload map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(b, &upstreamPayload); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	proxy, err := StartJudgeProxy(context.Background(), JudgeProxyConfig{
		UpstreamURL: upstream.URL + "/v1",
		Model:       "forced-judge-model",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proxy.Close() }()

	req, _ := http.NewRequest(
		http.MethodPost,
		proxy.BaseURL()+"/chat/completions",
		strings.NewReader(`{"model":"client-requested-model","temperature":0.25,"messages":[{"role":"user","content":"hi"}]}`),
	)
	req.Header.Set("Authorization", "Bearer "+proxy.Token())
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if upstreamPayload["model"] != "forced-judge-model" {
		t.Fatalf("expected forced model override, got %v", upstreamPayload["model"])
	}
	if upstreamPayload["temperature"] != 0.25 {
		t.Fatalf("expected other JSON fields preserved, got temperature=%v", upstreamPayload["temperature"])
	}

	// Non-JSON body must be rejected when model override is active.
	badReq, _ := http.NewRequest(http.MethodPost, proxy.BaseURL()+"/chat/completions", strings.NewReader("not-json"))
	badReq.Header.Set("Authorization", "Bearer "+proxy.Token())
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid JSON body, got %d", badResp.StatusCode)
	}
}

func TestJudgeProxyRunCtxCancelsSlowUpstream(t *testing.T) {
	upstreamEntered := make(chan struct{})
	upstreamCanceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(upstreamEntered)
		select {
		case <-r.Context().Done():
			close(upstreamCanceled)
		case <-time.After(10 * time.Second):
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer upstream.Close()

	runCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	proxy, err := StartJudgeProxy(runCtx, JudgeProxyConfig{
		UpstreamURL: upstream.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proxy.Close() }()

	done := make(chan error, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodPost, proxy.BaseURL()+"/chat/completions", strings.NewReader(`{"model":"slow"}`))
		req.Header.Set("Authorization", "Bearer "+proxy.Token())
		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			_ = resp.Body.Close()
		}
		done <- err
	}()

	select {
	case <-upstreamEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for slow upstream to receive request")
	}

	start := time.Now()
	cancel()

	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("in-flight proxy request was not aborted within 500ms of runCtx cancel")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("proxy abort took %v, want <= 500ms", elapsed)
	}

	select {
	case <-upstreamCanceled:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("upstream request context was not canceled within 500ms")
	}

	// Verify Close is idempotent.
	if err := proxy.Close(); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := proxy.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
}

type judgeTestRoundTripper func(*http.Request) (*http.Response, error)

func (f judgeTestRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestJudgeProxyCustomTransportAndValidation(t *testing.T) {
	for _, badURL := range []string{"", "ftp://127.0.0.1:8080", "http://", "not a url"} {
		if p, err := StartJudgeProxy(context.Background(), JudgeProxyConfig{UpstreamURL: badURL}); err == nil {
			_ = p.Close()
			t.Fatalf("expected invalid UpstreamURL %q to fail", badURL)
		}
	}

	var seenURL, seenAuth string
	proxy, err := StartJudgeProxy(context.Background(), JudgeProxyConfig{
		UpstreamURL: "https://judge.example.invalid/custom/v1",
		APIKey:      "sk-custom-transport-key",
		Transport: judgeTestRoundTripper(func(r *http.Request) (*http.Response, error) {
			seenURL = r.URL.String()
			seenAuth = r.Header.Get("Authorization")
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
				Request:    r,
			}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = proxy.Close() }()

	req, _ := http.NewRequest(http.MethodPost, proxy.BaseURL()+"/chat/completions", strings.NewReader(`{"model":"x"}`))
	req.Header.Set("Authorization", "Bearer "+proxy.Token())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	if seenURL != "https://judge.example.invalid/custom/v1/chat/completions" {
		t.Fatalf("unexpected upstream URL: %q", seenURL)
	}
	if seenAuth != "Bearer sk-custom-transport-key" {
		t.Fatalf("unexpected upstream auth: %q", seenAuth)
	}
}
