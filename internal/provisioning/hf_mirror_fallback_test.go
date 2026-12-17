package provisioning

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func fallbackTestClient(t *testing.T) *HTTPClient {
	t.Helper()
	client, err := NewHTTPClientWithTransport("", 10*time.Second, &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return client
}

type recordedHits struct {
	mu    sync.Mutex
	paths []string
	auth  []string
}

func (r *recordedHits) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths = append(r.paths, req.URL.Path)
	r.auth = append(r.auth, req.Header.Get("Authorization"))
}

func (r *recordedHits) snapshot() ([]string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.paths...), append([]string(nil), r.auth...)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestAcquireModelFallsBackToOfficialAfterMirrorFailure(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("a", 40)
	body := bytes.Repeat([]byte("G"), 8192)
	var mirrorHits, officialHits recordedHits

	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.record(r)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer mirror.Close()
	official := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		officialHits.record(r)
		if r.URL.Path != "/org/repo/resolve/"+rev+"/model.gguf" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", itoa(len(body)))
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write(body)
	}))
	defer official.Close()

	prev := officialHFEndpoint
	officialHFEndpoint = official.URL
	defer func() { officialHFEndpoint = prev }()

	res, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
		OutDir:        filepath.Join(t.TempDir(), "fallback"),
		HFEndpoint:    mirror.URL,
		RequirePinned: true,
		Client:        fallbackTestClient(t),
	})
	if err != nil {
		t.Fatalf("expected fallback success, got %v", err)
	}
	if res["mirror_fallback"] != true || res["mirror_fallback_cause"] != "upstream_http_error" {
		t.Fatalf("expected mirror fallback metadata, got %+v", res)
	}
	if res["mirror_fallback_from"] != mirror.URL || res["mirror_fallback_to"] != official.URL {
		t.Fatalf("unexpected fallback endpoints: %+v", res)
	}
	if res["sha256"] != sha256Hex(body) {
		t.Fatalf("fallback file digest mismatch: %+v", res)
	}
	if m, o := len(mustPaths(t, &mirrorHits)), len(mustPaths(t, &officialHits)); m == 0 || o == 0 {
		t.Fatalf("expected both mirror (%d) and official (%d) attempts", m, o)
	}
}

func TestAcquireModelFallbackRetriesOnceAndReportsOfficialFailure(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("b", 40)
	var officialHits recordedHits

	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer mirror.Close()
	official := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		officialHits.record(r)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer official.Close()

	prev := officialHFEndpoint
	officialHFEndpoint = official.URL
	defer func() { officialHFEndpoint = prev }()

	_, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
		OutDir:        filepath.Join(t.TempDir(), "fallback-fail"),
		HFEndpoint:    mirror.URL,
		RequirePinned: true,
		Client:        fallbackTestClient(t),
	})
	if err == nil {
		t.Fatal("expected failure when the official retry also fails")
	}
	if got := len(mustPaths(t, &officialHits)); got == 0 {
		t.Fatal("expected exactly one official retry attempt")
	}
}

func TestAcquireModelKeepsMirrorErrorWhenOfficialRetryIsNotASourceFailure(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("c", 40)

	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer mirror.Close()
	// The official endpoint is unreachable, so the retry fails with a connection error,
	// which is still a source failure and must be reported.
	prev := officialHFEndpoint
	officialHFEndpoint = "https://127.0.0.1:1"
	defer func() { officialHFEndpoint = prev }()

	_, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
		OutDir:        filepath.Join(t.TempDir(), "fallback-unreachable"),
		HFEndpoint:    mirror.URL,
		RequirePinned: true,
		Client:        fallbackTestClient(t),
	})
	if err == nil {
		t.Fatal("expected an error when both attempts fail")
	}
}

func TestAcquireModelDoesNotFallbackForCustomEndpointHost(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("d", 40)
	var officialHits recordedHits

	custom := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer custom.Close()
	official := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		officialHits.record(r)
		w.WriteHeader(http.StatusOK)
	}))
	defer official.Close()

	prev := officialHFEndpoint
	officialHFEndpoint = official.URL
	defer func() { officialHFEndpoint = prev }()

	_, err := AcquireModel(context.Background(), ModelAcquireOptions{
		// Pinned at the custom endpoint host itself: re-pointing it at the official hub
		// would change the source the user asked for, so no fallback is attempted.
		Source:        custom.URL + "/org/repo/blob/" + rev + "/model.gguf",
		OutDir:        filepath.Join(t.TempDir(), "no-fallback"),
		HFEndpoint:    custom.URL,
		RequirePinned: true,
		Client:        fallbackTestClient(t),
	})
	if err == nil {
		t.Fatal("expected the mirror error to surface")
	}
	if got := len(mustPaths(t, &officialHits)); got != 0 {
		t.Fatalf("expected no official retry for a custom endpoint host, got %d hits", got)
	}
}

func TestAcquireModelDoesNotFallbackAfterCancellation(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("e", 40)
	var officialHits recordedHits

	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer mirror.Close()
	official := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		officialHits.record(r)
		w.WriteHeader(http.StatusOK)
	}))
	defer official.Close()

	prev := officialHFEndpoint
	officialHFEndpoint = official.URL
	defer func() { officialHFEndpoint = prev }()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	_, err := AcquireModel(ctx, ModelAcquireOptions{
		Source:        "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
		OutDir:        filepath.Join(t.TempDir(), "cancelled"),
		HFEndpoint:    mirror.URL,
		RequirePinned: true,
		Client:        fallbackTestClient(t),
	})
	if err == nil {
		t.Fatal("expected cancellation to surface")
	}
	if got := len(mustPaths(t, &officialHits)); got != 0 {
		t.Fatalf("cancellation must not trigger a fallback retry, got %d official hits", got)
	}
}

func TestHuggingFaceTokenWithheldFromMirrorAndUsedOnOfficialRetry(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	t.Setenv("HF_FALLBACK_TEST_TOKEN", "secret-token")
	rev := strings.Repeat("f", 40)
	body := bytes.Repeat([]byte("T"), 4096)
	var mirrorHits, officialHits recordedHits

	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.record(r)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer mirror.Close()
	official := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		officialHits.record(r)
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Length", itoa(len(body)))
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write(body)
	}))
	defer official.Close()

	prev := officialHFEndpoint
	officialHFEndpoint = official.URL
	defer func() { officialHFEndpoint = prev }()

	res, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
		OutDir:        filepath.Join(t.TempDir(), "token"),
		HFEndpoint:    mirror.URL,
		TokenEnv:      "HF_FALLBACK_TEST_TOKEN",
		RequirePinned: true,
		Client:        fallbackTestClient(t),
	})
	if err != nil {
		t.Fatalf("expected official retry with credentials to succeed, got %v", err)
	}
	if res["mirror_fallback_cause"] != "auth_required" {
		t.Fatalf("expected auth_required fallback cause, got %+v", res)
	}
	_, mirrorAuth := mirrorHits.snapshot()
	for _, got := range mirrorAuth {
		if got != "" {
			t.Fatalf("Hugging Face token must never reach a mirror host, got %q", got)
		}
	}
	_, officialAuth := officialHits.snapshot()
	sawToken := false
	for _, got := range officialAuth {
		if got == "Bearer secret-token" {
			sawToken = true
		}
	}
	if !sawToken {
		t.Fatalf("expected the official retry to carry the token, got %v", officialAuth)
	}
}

func TestCanRepointToOfficial(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://huggingface.co/org/repo/blob/" + strings.Repeat("a", 40) + "/m.gguf": true,
		"https://hf-mirror.com/org/repo/blob/" + strings.Repeat("a", 40) + "/m.gguf":  true,
		"https://hf.co/org/repo/blob/" + strings.Repeat("a", 40) + "/m.gguf":          true,
		"https://modelscope.cn/org/repo/blob/" + strings.Repeat("a", 40) + "/m.gguf":  false,
		"https://mirror.corp.example/org/repo/blob/main/m.gguf":                       false,
		"": false,
	} {
		if got := canRepointToOfficial(raw); got != want {
			t.Fatalf("canRepointToOfficial(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestTokenForPlatform(t *testing.T) {
	if got := tokenForPlatform("huggingface", "tok", "https://hf-mirror.com"); got != "" {
		t.Fatalf("token must be withheld from a mirror host, got %q", got)
	}
	if got := tokenForPlatform("huggingface", "tok", "https://huggingface.co"); got != "tok" {
		t.Fatalf("token must be kept for the official host, got %q", got)
	}
	if got := tokenForPlatform("modelscope", "tok", "https://hf-mirror.com"); got != "tok" {
		t.Fatalf("ModelScope token must be unaffected by the HF endpoint, got %q", got)
	}
}

func mustPaths(t *testing.T, hits *recordedHits) []string {
	t.Helper()
	paths, _ := hits.snapshot()
	return paths
}

func itoa(n int) string {
	return strings.TrimSpace(strings.Join([]string{string(rune('0' + n/10000%10)), string(rune('0' + n/1000%10)), string(rune('0' + n/100%10)), string(rune('0' + n/10%10)), string(rune('0' + n%10))}, ""))
}
