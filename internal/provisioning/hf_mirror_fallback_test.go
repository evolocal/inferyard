package provisioning

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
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

func (r *recordedHits) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.paths, r.auth = nil, nil
}

func (r *recordedHits) snapshot() ([]string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.paths...), append([]string(nil), r.auth...)
}

// allowFallbackMirrorHost opts a test into the production rule that only the bundled
// hf-mirror endpoint may fall back, by pointing the allow-listed host at a local server.
func allowFallbackMirrorHost(t *testing.T, endpoint string) {
	t.Helper()
	prev := mirrorFallbackHost
	mirrorFallbackHost = endpointHostname(endpoint)
	t.Cleanup(func() { mirrorFallbackHost = prev })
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
	allowFallbackMirrorHost(t, mirror.URL)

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
	source := "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf"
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
	allowFallbackMirrorHost(t, mirror.URL)

	// Baseline: how many requests one single attempt against the official endpoint makes.
	_, _, _, _ = acquireModelOnce(context.Background(), ModelAcquireOptions{
		Source:        source,
		OutDir:        filepath.Join(t.TempDir(), "baseline"),
		HFEndpoint:    official.URL,
		RequirePinned: true,
		Client:        fallbackTestClient(t),
	})
	baseline := len(mustPaths(t, &officialHits))
	if baseline == 0 {
		t.Fatal("baseline attempt must reach the official endpoint")
	}
	officialHits.reset()

	_, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        source,
		OutDir:        filepath.Join(t.TempDir(), "fallback-fail"),
		HFEndpoint:    mirror.URL,
		RequirePinned: true,
		Client:        fallbackTestClient(t),
	})
	if err == nil {
		t.Fatal("expected failure when the official retry also fails")
	}
	if got := len(mustPaths(t, &officialHits)); got != baseline {
		t.Fatalf("expected exactly one official retry (%d requests), got %d", baseline, got)
	}
}

// A custom HF_ENDPOINT was chosen deliberately: a failure there must surface instead of
// being silently re-pointed at the official hub, even for a plain huggingface.co source.
func TestAcquireModelDoesNotFallbackForCustomHFEndpointEnv(t *testing.T) {
	rev := strings.Repeat("b", 40)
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

	t.Setenv("HF_ENDPOINT", custom.URL)
	prev := officialHFEndpoint
	officialHFEndpoint = official.URL
	defer func() { officialHFEndpoint = prev }()

	_, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
		OutDir:        filepath.Join(t.TempDir(), "custom-env"),
		RequirePinned: true,
		Client:        fallbackTestClient(t),
	})
	if err == nil {
		t.Fatal("expected the custom endpoint failure to surface")
	}
	if got := len(mustPaths(t, &officialHits)); got != 0 {
		t.Fatalf("a custom HF_ENDPOINT must never be re-pointed at the official hub, got %d hits", got)
	}
}

// A mirror that stalls mid-transfer must be classified as network_timeout and retried once
// against the official endpoint.
func TestAcquireModelFallsBackAfterMirrorNetworkTimeout(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("c", 40)
	body := bytes.Repeat([]byte("N"), 4096)
	var mirrorHits, officialHits recordedHits

	release := make(chan struct{})
	defer close(release)

	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.record(r)
		w.Header().Set("Content-Length", itoa(len(body)))
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body[:16])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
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
	allowFallbackMirrorHost(t, mirror.URL)

	shortClient, err := NewHTTPClientWithTransport("", 500*time.Millisecond, &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	})
	if err != nil {
		t.Fatalf("client: %v", err)
	}

	res, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
		OutDir:        filepath.Join(t.TempDir(), "timeout-fallback"),
		HFEndpoint:    mirror.URL,
		RequirePinned: true,
		Timeout:       500 * time.Millisecond,
		Client:        shortClient,
	})
	if err != nil {
		t.Fatalf("expected official retry after a mirror timeout, got %v", err)
	}
	if res["mirror_fallback"] != true || res["mirror_fallback_cause"] != "network_timeout" {
		t.Fatalf("expected network_timeout fallback metadata, got %+v", res)
	}
	if res["sha256"] != sha256Hex(body) {
		t.Fatalf("fallback file digest mismatch: %+v", res)
	}
	if m, o := len(mustPaths(t, &mirrorHits)), len(mustPaths(t, &officialHits)); m == 0 || o == 0 {
		t.Fatalf("expected both mirror (%d) and official (%d) attempts", m, o)
	}
}

func TestIsFallbackMirrorEndpoint(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	for raw, want := range map[string]bool{
		"https://hf-mirror.com":         true,
		"https://HF-Mirror.com/":        true,
		"https://mirror.corp.example":   false,
		"https://huggingface.co":        false,
		"https://hf-mirror.com.evil.io": false,
		"":                              false,
	} {
		if got := isFallbackMirrorEndpoint(raw); got != want {
			t.Fatalf("isFallbackMirrorEndpoint(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestAcquireModelReportsOfficialFailureDirectly(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("c", 40)
	var officialHits recordedHits

	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer mirror.Close()
	official := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		officialHits.record(r)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("wrong-payload"))
	}))
	defer official.Close()
	prev := officialHFEndpoint
	officialHFEndpoint = official.URL
	defer func() { officialHFEndpoint = prev }()
	allowFallbackMirrorHost(t, mirror.URL)

	_, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:         "https://huggingface.co/org/repo/blob/" + rev + "/model.gguf",
		OutDir:         filepath.Join(t.TempDir(), "fallback-checksum"),
		HFEndpoint:     mirror.URL,
		RequirePinned:  true,
		ExpectedSHA256: strings.Repeat("0", 64),
		Client:         fallbackTestClient(t),
	})
	var prep *PreparationError
	if !errors.As(err, &prep) || prep.Reason != "checksum_mismatch" {
		t.Fatalf("official checksum failure must not be masked by the earlier mirror error, got %v", err)
	}
	if len(mustPaths(t, &officialHits)) == 0 {
		t.Fatal("expected the official endpoint to be attempted once")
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
	allowFallbackMirrorHost(t, mirror.URL)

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

func TestResolveModelURLFallsBackToOfficialForGatedMainURL(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	t.Setenv("HF_RESOLVE_TEST_TOKEN", "secret-token")
	rev := strings.Repeat("f", 40)
	var mirrorHits, officialHits recordedHits

	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.record(r)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer mirror.Close()
	official := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		officialHits.record(r)
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/models/org/gated/revision/main") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sha":"` + rev + `"}`))
			return
		}
		if r.Method == http.MethodHead && strings.HasPrefix(r.URL.Path, "/org/gated/resolve/"+rev+"/model.gguf") {
			w.Header().Set("Content-Length", "4096")
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer official.Close()

	prev := officialHFEndpoint
	officialHFEndpoint = official.URL
	defer func() { officialHFEndpoint = prev }()
	allowFallbackMirrorHost(t, mirror.URL)

	res, err := ResolveModelURL(context.Background(), ModelResolveOptions{
		URL:        "https://huggingface.co/org/gated/blob/main/model.gguf",
		TokenEnv:   "HF_RESOLVE_TEST_TOKEN",
		HFEndpoint: mirror.URL,
		Client:     fallbackTestClient(t),
	})
	if err != nil {
		t.Fatalf("expected gated main URL resolve to fall back to official, got %v", err)
	}
	if res["revision"] != rev || res["already_pinned"] != false {
		t.Fatalf("unexpected resolve result: %+v", res)
	}
	_, mirrorAuth := mirrorHits.snapshot()
	for _, got := range mirrorAuth {
		if got != "" {
			t.Fatalf("token must never reach mirror during resolve, got %q", got)
		}
	}
	officialPaths, officialAuth := officialHits.snapshot()
	if len(officialPaths) < 2 {
		t.Fatalf("expected GET revision + HEAD probe on official, got %v", officialPaths)
	}
	for _, got := range officialAuth {
		if got != "Bearer secret-token" {
			t.Fatalf("expected official resolve requests to carry Bearer token, got %v", officialAuth)
		}
	}

	// A custom HF_ENDPOINT must not fall back during resolve.
	var customOfficialHits recordedHits
	customOfficial := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		customOfficialHits.record(r)
		w.WriteHeader(http.StatusOK)
	}))
	defer customOfficial.Close()
	officialHFEndpoint = customOfficial.URL
	prevMirrorHost := mirrorFallbackHost
	mirrorFallbackHost = HFMirrorHost
	defer func() { mirrorFallbackHost = prevMirrorHost }()

	if _, err := ResolveModelURL(context.Background(), ModelResolveOptions{
		URL:        "https://huggingface.co/org/gated/blob/main/model.gguf",
		TokenEnv:   "HF_RESOLVE_TEST_TOKEN",
		HFEndpoint: mirror.URL,
		Client:     fallbackTestClient(t),
	}); err == nil {
		t.Fatal("expected custom HF_ENDPOINT resolve failure to not fall back")
	}
	if got := mustPaths(t, &customOfficialHits); len(got) != 0 {
		t.Fatalf("custom HF_ENDPOINT must never hit official endpoint during resolve, got %v", got)
	}
}

func TestPolystrataSetupEnvScrubsHFCredentialsForCLI(t *testing.T) {
	t.Setenv("HF_TOKEN", "cli-hf-secret")
	t.Setenv("HUGGING_FACE_HUB_TOKEN", "cli-hub-secret")
	t.Setenv("HF_HUB_TOKEN", "cli-hub-secret-2")
	t.Setenv("HF_TOKEN_PATH", "/tmp/cli-token-file")
	t.Setenv(HFImplicitTokenDisableKey, "")

	toMap := func(entries []string) map[string]string {
		m := make(map[string]string, len(entries))
		for _, e := range entries {
			if k, v, ok := strings.Cut(e, "="); ok {
				m[k] = v
			}
		}
		return m
	}

	for _, rawEndpoint := range []string{"https://hf-mirror.com", "http://127.0.0.1:8123"} {
		t.Setenv("HF_ENDPOINT", rawEndpoint)
		for _, mode := range []string{"jsonl", "text"} {
			mirrorEnvList, err := psPrepareSetupEnv(t.TempDir(), "", "", mode, nil)
			if err != nil {
				t.Fatalf("psPrepareSetupEnv(%s, %s) failed: %v", rawEndpoint, mode, err)
			}
			mirrorEnv := toMap(mirrorEnvList)
			for _, key := range []string{"HF_TOKEN", "HUGGING_FACE_HUB_TOKEN", "HF_HUB_TOKEN", "HF_TOKEN_PATH"} {
				if v, ok := mirrorEnv[key]; ok {
					t.Fatalf("CLI mirror PolyStrata env (%s, %s) must not carry %s, got %q", rawEndpoint, mode, key, v)
				}
			}
			if mirrorEnv[HFImplicitTokenDisableKey] != "1" {
				t.Fatalf("CLI mirror PolyStrata env (%s, %s) must disable implicit token, got %q", rawEndpoint, mode, mirrorEnv[HFImplicitTokenDisableKey])
			}
		}
	}

	t.Setenv("HF_ENDPOINT", "https://huggingface.co")
	officialEnvList, err := psPrepareSetupEnv(t.TempDir(), "", "", "jsonl", nil)
	if err != nil {
		t.Fatalf("psPrepareSetupEnv official failed: %v", err)
	}
	officialEnv := toMap(officialEnvList)
	if officialEnv["HF_TOKEN"] != "cli-hf-secret" || officialEnv["HF_TOKEN_PATH"] != "/tmp/cli-token-file" {
		t.Fatalf("CLI official PolyStrata env must preserve credentials, got token=%q path=%q", officialEnv["HF_TOKEN"], officialEnv["HF_TOKEN_PATH"])
	}
	if officialEnv[HFImplicitTokenDisableKey] == "1" {
		t.Fatalf("CLI official PolyStrata env must not disable implicit token, got %q", officialEnv[HFImplicitTokenDisableKey])
	}
}

func TestAcquireModelDoesNotFallbackOnNonMirrorCompanionFailure(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("a", 40)
	mainBody := bytes.Repeat([]byte("M"), 256)
	var mirrorHits, officialHits, msHits recordedHits

	mirror := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mirrorHits.record(r)
		w.Header().Set("Content-Length", itoa(len(mainBody)))
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		_, _ = w.Write(mainBody)
	}))
	defer mirror.Close()
	official := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		officialHits.record(r)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(mainBody)
	}))
	defer official.Close()
	msSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		msHits.record(r)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer msSrv.Close()

	prevOfficial := officialHFEndpoint
	officialHFEndpoint = official.URL
	defer func() { officialHFEndpoint = prevOfficial }()
	allowFallbackMirrorHost(t, mirror.URL)

	// Rewire the ModelScope companion origin via a transport redirecting modelscope.cn to msSrv.
	msHost := strings.TrimPrefix(msSrv.URL, "https://")
	client, err := NewHTTPClientWithTransport("", 10*time.Second, roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		if clone.URL.Hostname() == "modelscope.cn" {
			clone.URL.Scheme = "https"
			clone.URL.Host = msHost
			clone.Host = msHost
		}
		tr := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
		defer tr.CloseIdleConnections()
		return tr.RoundTrip(clone)
	}))
	if err != nil {
		t.Fatalf("client: %v", err)
	}

	_, err = AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        "https://huggingface.co/org/repo/blob/" + rev + "/main.gguf",
		OutDir:        filepath.Join(t.TempDir(), "mixed-ms-fail"),
		HFEndpoint:    mirror.URL,
		RequirePinned: true,
		Companions: []ModelCompanionSpec{{
			Role:      "ple",
			Filename:  "ple.gguf",
			SourceURL: "https://modelscope.cn/org/repo/blob/" + rev + "/ple.gguf",
		}},
		Client: client,
	})
	var prep *PreparationError
	if !errors.As(err, &prep) {
		t.Fatalf("expected *PreparationError from failing ModelScope companion, got %T: %v", err, err)
	}
	if _, isWrapped := err.(*downloadOriginError); isWrapped {
		t.Fatalf("AcquireModel must unwrap internal downloadOriginError, got %T", err)
	}
	if len(mustPaths(t, &msHits)) == 0 {
		t.Fatal("expected ModelScope companion to be attempted")
	}
	if got := len(mustPaths(t, &officialHits)); got != 0 {
		t.Fatalf("ModelScope companion failure must not trigger official HF fallback, got %d hits", got)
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
