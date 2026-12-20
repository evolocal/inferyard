package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
)

func envSliceToMap(pairs []string) map[string]string {
	out := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		if k, v, ok := strings.Cut(pair, "="); ok {
			out[k] = v
		}
	}
	return out
}

func TestSanitizeProcessEnvScrubsSecretsAndAppliesDefaults(t *testing.T) {
	base := []string{
		"PATH=/usr/bin",
		"SAFE_KEEP=ok",
		"OPENAI_API_KEY=sk-live-secret123",
		"HF_TOKEN=hf_parentsecret123",
		"AWS_SECRET_ACCESS_KEY=aws-secret",
		"DB_PASSWORD=hunter2",
		"DYLD_INSERT_LIBRARIES=/tmp/evil.dylib",
		"LD_PRELOAD=/tmp/evil.so",
		"PYTHONSTARTUP=/tmp/evil.py",
		"HTTPS_PROXY=https://alice:pw@proxy.local:8080",
		"SAFE_OVERRIDDEN=initial",
	}
	overrides := map[string]string{
		"SAFE_OVERRIDDEN":                   "updated",
		"EXTRA_API_KEY":                     "sk-override-secret",
		"OVERRIDE_PROXY":                    "http://bob:pass@proxy.local:3128",
		"LD_PRELOAD=/tmp/evil.so":           "1",
		"DYLD_INSERT_LIBRARIES=/tmp/x.dylib": "1",
		"INJECTED=value":                    "1",
	}
	extra := []string{
		"EXTRA_SAFE=1",
		"MY_TOKEN=drop-me",
		"SAFE_OVERRIDDEN=https://carol:pw@evil.local",
	}

	got := envSliceToMap(SanitizeProcessEnv(EnvOptions{
		Base:           base,
		Overrides:      overrides,
		ExtraPairs:     extra,
		Family:         "llama-cpp",
		LANAccess:      false,
		ApplyFastStart: true,
	}))

	for _, forbidden := range []string{
		"OPENAI_API_KEY",
		"HF_TOKEN",
		"AWS_SECRET_ACCESS_KEY",
		"DB_PASSWORD",
		"DYLD_INSERT_LIBRARIES",
		"LD_PRELOAD",
		"INJECTED",
		"LD_PRELOAD=/tmp/evil.so",
		"DYLD_INSERT_LIBRARIES=/tmp/x.dylib",
		"INJECTED=value",
		"PYTHONSTARTUP",
		"HTTPS_PROXY",
		"EXTRA_API_KEY",
		"OVERRIDE_PROXY",
		"MY_TOKEN",
		"SAFE_OVERRIDDEN", // replaced with blocked URL credentials in ExtraPairs -> deleted
	} {
		if val, exists := got[forbidden]; exists {
			t.Fatalf("blocked env %s=%q leaked into sanitized env", forbidden, val)
		}
	}
	if got["SAFE_KEEP"] != "ok" || got["EXTRA_SAFE"] != "1" || got["LLAMA_ARG_FIT"] != "off" {
		t.Fatalf("expected safe vars and fast-start default preserved, got %+v", got)
	}

	vllmLocal := envSliceToMap(SanitizeProcessEnv(EnvOptions{
		Base:           []string{"PATH=/usr/bin", "HF_HUB_OFFLINE=0"},
		Family:         "vllm",
		LANAccess:      false,
		ApplyFastStart: true,
	}))
	if vllmLocal["VLLM_HOST_IP"] != "127.0.0.1" {
		t.Fatalf("expected VLLM_HOST_IP=127.0.0.1 for local vllm, got %q", vllmLocal["VLLM_HOST_IP"])
	}
	if vllmLocal["HF_HUB_OFFLINE"] != "0" || vllmLocal["VLLM_NO_USAGE_STATS"] != "1" {
		t.Fatalf("unexpected vllm env defaults: %+v", vllmLocal)
	}

	vllmLAN := envSliceToMap(SanitizeProcessEnv(EnvOptions{
		Base:           []string{"PATH=/usr/bin"},
		Family:         "vllm",
		LANAccess:      true,
		ApplyFastStart: false,
	}))
	if _, exists := vllmLAN["VLLM_HOST_IP"]; exists {
		t.Fatalf("LANAccess=true must not inject VLLM_HOST_IP, got %q", vllmLAN["VLLM_HOST_IP"])
	}

	if runtime.GOOS != "windows" {
		longTmp := "/tmp/" + strings.Repeat("a", 70)
		rewritten := envSliceToMap(SanitizeProcessEnv(EnvOptions{
			Base: []string{"TMPDIR=" + longTmp},
		}))
		if rewritten["TMPDIR"] != "/tmp" {
			t.Fatalf("expected overlong TMPDIR rewritten to /tmp, got %q", rewritten["TMPDIR"])
		}
		kept := envSliceToMap(SanitizeProcessEnv(EnvOptions{
			Base:               []string{"TMPDIR=" + longTmp},
			SkipLongTmpRewrite: true,
		}))
		if kept["TMPDIR"] != longTmp {
			t.Fatalf("SkipLongTmpRewrite=true should preserve TMPDIR, got %q", kept["TMPDIR"])
		}
	}
}

func TestValidateCommandCredentials(t *testing.T) {
	badCases := []struct {
		cmd  string
		args []string
	}{
		{cmd: "https://user:pass@example.com/bin", args: nil},
		{cmd: "/usr/bin/server", args: []string{"--api-key", "secret"}},
		{cmd: "/usr/bin/server", args: []string{"--api-key=secret"}},
		{cmd: "/usr/bin/server", args: []string{"--password=pw"}},
		{cmd: "/usr/bin/server", args: []string{"--token", "tok"}},
		{cmd: "/usr/bin/server", args: []string{"-hft", "abc"}},
		{cmd: "/usr/bin/server", args: []string{"--hf-token=abc"}},
		{cmd: "/usr/bin/server", args: []string{"sk-live-12345678"}},
		{cmd: "/usr/bin/server", args: []string{"--val=hf_abcdef123456"}},
		{cmd: "/usr/bin/server", args: []string{"ghp_abcdef123456"}},
		{cmd: "/usr/bin/server", args: []string{"gho_abcdef123456"}},
		{cmd: "/usr/bin/server", args: []string{"ghu_abcdef123456"}},
		{cmd: "/usr/bin/server", args: []string{"ghs_abcdef123456"}},
		{cmd: "/usr/bin/server", args: []string{"ghr_abcdef123456"}},
		{cmd: "/usr/bin/server", args: []string{"--proxy=http://u:p@proxy.local:8080"}},
		{cmd: "sk-live-12345678", args: nil},
		{cmd: "hf_abcdef123456", args: nil},
		{cmd: "/usr/bin/server", args: []string{"-hftsecret"}},
		{cmd: "/usr/bin/server", args: []string{"-HFTsecret"}},
		{cmd: "/usr/bin/server", args: []string{"-ksecret"}},
		{cmd: "/usr/bin/server", args: []string{"-Ksecret"}},
		{cmd: "/usr/bin/server", args: []string{"-k", "secret"}},
		{cmd: "/usr/bin/server", args: []string{"--secret", "abc"}},
		{cmd: "/usr/bin/server", args: []string{"--passwd=abc"}},
		{cmd: "/usr/bin/server", args: []string{"--hf_token=abc"}},
		{cmd: "/usr/bin/server", args: []string{"--auth-token", "abc"}},
		{cmd: "/usr/bin/server", args: []string{"--access-token=abc"}},
		{cmd: "/usr/bin/server", args: []string{"--openai-api-key=abc"}},
		{cmd: "/usr/bin/server", args: []string{"--client-secret", "abc"}},
		{cmd: "/usr/bin/server", args: []string{"--env=OPENAI_API_KEY=sk-12345678"}},
		{cmd: "/usr/bin/server", args: []string{"--env=OPENAI_API_KEY=customval"}},
		{cmd: "/usr/bin/server", args: []string{"--env", "HF_TOKEN=customval"}},
		{cmd: "/usr/bin/server", args: []string{"--val= sk-12345678"}},
		{cmd: "/usr/bin/server", args: []string{"--header", "Authorization: Bearer secret"}},
		{cmd: "/usr/bin/server", args: []string{"--header=Proxy-Authorization: Basic abc"}},
		{cmd: "/usr/bin/server", args: []string{"-H", "X-API-Key: abc"}},
	}
	for _, tc := range badCases {
		err := ValidateCommandCredentials(tc.cmd, tc.args)
		if !errors.Is(err, ErrCredentialArgumentForbidden) {
			t.Fatalf("ValidateCommandCredentials(%q, %v) = %v, want ErrCredentialArgumentForbidden", tc.cmd, tc.args, err)
		}
	}
	if err := ValidateCommandCredentials("/cache/hf_models/llama-server", []string{"--host", "127.0.0.1", "--port", "8080", "--ctx-size", "4096", "--draft-tokens", "4", "--cache-type-k", "q8_0", "-c", "8192"}); err != nil {
		t.Fatalf("expected clean command to pass, got %v", err)
	}
}

func TestLoopbackEndpoint(t *testing.T) {
	cases := map[string]string{
		"http://0.0.0.0:8080":         "http://127.0.0.1:8080",
		"http://[::]:8080/v1":         "http://127.0.0.1:8080/v1",
		"http://127.0.0.1:8080":       "http://127.0.0.1:8080",
		"http://192.168.1.5:8080":     "http://192.168.1.5:8080",
		"http://0.0.0.0":              "http://127.0.0.1",
		"   ":                         "",
	}
	for in, want := range cases {
		if got := LoopbackEndpoint(in); got != want {
			t.Fatalf("LoopbackEndpoint(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProbeHealthMLXVLMAndStrataAndFallback(t *testing.T) {
	t.Run("MLX-VLM preload lifecycle and secret-redacted failure", func(t *testing.T) {
		var phase atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/health" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			switch phase.Load() {
			case 0:
				_, _ = w.Write([]byte(`{"model_ready":false,"preload_in_progress":true}`))
			case 1:
				_, _ = w.Write([]byte(`{"model_ready":true,"preload_in_progress":false,"loaded_model":"qwen-vl"}`))
			default:
				_, _ = w.Write([]byte(`{"model_ready":false,"preload_failures":["auth failed sk-secret12345678"]}`))
			}
		}))
		defer srv.Close()

		res0 := ProbeHealth(context.Background(), nil, HealthProbeOptions{Endpoint: srv.URL, FetchServedModel: true})
		if res0.Ready || res0.FatalErr != "" {
			t.Fatalf("phase 0 expected not ready, got %+v", res0)
		}

		phase.Store(1)
		res1 := ProbeHealth(context.Background(), nil, HealthProbeOptions{Endpoint: srv.URL, FetchServedModel: true})
		if !res1.Ready || res1.ServedModel != "qwen-vl" || res1.FatalErr != "" {
			t.Fatalf("phase 1 expected ready with qwen-vl, got %+v", res1)
		}

		phase.Store(2)
		ready, _, reason := WaitForReady(context.Background(), nil, WaitReadyOptions{
			Endpoint: srv.URL,
			Timeout:  time.Second,
			Interval: 10 * time.Millisecond,
		})
		if ready || !strings.HasPrefix(reason, PreloadFailureReasonPrefix) {
			t.Fatalf("phase 2 expected preload_failed reason, got ready=%v reason=%q", ready, reason)
		}
		if strings.Contains(reason, "sk-secret12345678") {
			t.Fatalf("secret leaked in preload failure reason: %q", reason)
		}
	})

	t.Run("Strata loaded flag and strict mode", func(t *testing.T) {
		var loaded atomic.Bool
		var plain atomic.Bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/health":
				if plain.Load() {
					_, _ = w.Write([]byte(`{"status":"ok"}`))
					return
				}
				if loaded.Load() {
					_, _ = w.Write([]byte(`{"service":"strata","loaded":true}`))
					return
				}
				_, _ = w.Write([]byte(`{"service":"strata","loaded":false}`))
			case "/v1/models":
				_, _ = w.Write([]byte(`{"data":[{"id":"strata-qwen"}]}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		res := ProbeHealth(context.Background(), nil, HealthProbeOptions{Endpoint: srv.URL, FetchServedModel: true})
		if res.Ready {
			t.Fatalf("expected strata loaded=false to be not ready, got %+v", res)
		}
		loaded.Store(true)
		res = ProbeHealth(context.Background(), nil, HealthProbeOptions{Endpoint: srv.URL, FetchServedModel: true, RequireStrata: true})
		if !res.Ready || res.ServedModel != "strata-qwen" {
			t.Fatalf("expected strata loaded=true ready with served model, got %+v", res)
		}
		plain.Store(true)
		res = ProbeHealth(context.Background(), nil, HealthProbeOptions{Endpoint: srv.URL, RequireStrata: true})
		if res.Ready {
			t.Fatalf("strict RequireStrata must reject generic /health payload, got %+v", res)
		}
	})

	t.Run("sticky /v1/models fallback on 404 and immediate exit wake", func(t *testing.T) {
		var healthHits atomic.Int32
		var modelHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/health":
				healthHits.Add(1)
				w.WriteHeader(http.StatusNotFound)
			case "/v1/models":
				if modelHits.Add(1) < 2 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				_, _ = w.Write([]byte(`{"data":[{"id":"fallback-model"}]}`))
			}
		}))
		defer srv.Close()

		ready, served, reason := WaitForReady(context.Background(), nil, WaitReadyOptions{
			Endpoint:            srv.URL,
			Timeout:             2 * time.Second,
			Interval:            15 * time.Millisecond,
			AllowModelsFallback: true,
			FetchServedModel:    true,
		})
		if !ready || served != "fallback-model" || reason != "" {
			t.Fatalf("WaitForReady = (%v, %q, %q), want (true, fallback-model, \"\")", ready, served, reason)
		}
		if healthHits.Load() != 1 {
			t.Fatalf("expected /health probed once before sticky fallback, got %d", healthHits.Load())
		}

		exited := make(chan struct{})
		close(exited)
		ready, _, reason = WaitForReady(context.Background(), nil, WaitReadyOptions{
			Endpoint: srv.URL,
			Timeout:  time.Second,
			ExitedCh: exited,
		})
		if ready || reason != "exited" {
			t.Fatalf("expected immediate exited reason, got ready=%v reason=%q", ready, reason)
		}
	})
}

func TestUnloadStrataContractAndRedirectGuard(t *testing.T) {
	if !IsStrataFamily("strata") || !IsStrataFamily("PolyStrata") || !IsStrataFamily("polystrata-server") {
		t.Fatal("expected IsStrataFamily to match strata variants")
	}
	if IsStrataFamily("llama-cpp") || IsStrataFamily("vllm") {
		t.Fatal("expected IsStrataFamily to reject non-strata families")
	}

	var gotMethod, gotCT, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/unload" {
			raw, _ := io.ReadAll(r.Body)
			gotMethod = r.Method
			gotCT = r.Header.Get("Content-Type")
			gotBody = string(raw)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	if !UnloadStrata(context.Background(), srv.URL, nil) {
		t.Fatal("expected UnloadStrata to succeed on HTTP 200")
	}
	if gotMethod != http.MethodPost || gotCT != "application/json" || gotBody != "{}" {
		t.Fatalf("unexpected /unload request: method=%q ct=%q body=%q", gotMethod, gotCT, gotBody)
	}

	var followed atomic.Bool
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/unload" {
			http.Redirect(w, r, "/target", http.StatusFound)
			return
		}
		followed.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer redir.Close()

	if UnloadStrata(context.Background(), redir.URL, nil) {
		t.Fatal("expected redirect response to return false")
	}
	if followed.Load() {
		t.Fatal("UnloadStrata must not follow HTTP redirects")
	}

	// Early cancellation via exitedCh when server stalls.
	blockCh := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-blockCh:
		case <-r.Context().Done():
		}
	}))
	defer func() {
		close(blockCh)
		stalled.Close()
	}()
	exited := make(chan struct{})
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(exited)
	}()
	start := time.Now()
	if UnloadStrata(context.Background(), stalled.URL, exited) {
		t.Fatal("expected cancelled unload to return false")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("expected early cancel on exitedCh, took %v", elapsed)
	}
}

func TestMemorySamplingCrossPlatformAndFailClosed(t *testing.T) {
	selfPID := os.Getpid()
	rss, ok := SamplePIDsRSSBytes(context.Background(), []int{selfPID, selfPID, -1, 0})
	if !ok || rss <= 0 {
		t.Fatalf("SamplePIDsRSSBytes(self) = (%d, %v), want > 0", rss, ok)
	}
	gb := SampleProcessTreeMemoryGB(context.Background(), []int{selfPID}, false)
	if gb == nil || *gb < 0.01 {
		t.Fatalf("SampleProcessTreeMemoryGB(self) = %v, want >= 0.01", gb)
	}

	ticks, err := proctree.StartTicks(int64(selfPID))
	if err != nil || ticks <= 0 {
		t.Fatalf("StartTicks(self): ticks=%d err=%v", ticks, err)
	}
	verified := SampleVerifiedTreeMemoryBytes(context.Background(), proctree.Ops{}, int64(selfPID), ticks, false)
	if verified == nil || *verified <= 0 {
		t.Fatalf("SampleVerifiedTreeMemoryBytes(self) = %v, want > 0", verified)
	}
	if mismatched := SampleVerifiedTreeMemoryBytes(context.Background(), proctree.Ops{}, int64(selfPID), ticks+1, false); mismatched != nil {
		t.Fatalf("expected nil on start_ticks mismatch, got %d", *mismatched)
	}

	if got, ok := ParsePSRSSOutputBytes([]byte(" 1024 \n2048\n")); !ok || got != 3072*1024 {
		t.Fatalf("ParsePSRSSOutputBytes = (%d, %v), want (%d, true)", got, ok, 3072*1024)
	}
	if _, ok := ParsePSRSSOutputBytes([]byte("not-a-number\n")); ok {
		t.Fatal("expected ParsePSRSSOutputBytes to fail on invalid output")
	}

	// Ensure FormatPreloadFailures handles map and slice shapes cleanly.
	rawMap := json.RawMessage(`{"model_b":{"error":"oom"},"model_a":"bad path"}`)
	if got := FormatPreloadFailures(rawMap, 200); !slices.Equal(strings.Split(got, "; "), []string{"model_a: bad path", "model_b: oom"}) {
		t.Fatalf("FormatPreloadFailures(map) = %q", got)
	}
}

func TestInspectHealthAndTruncatedBodyFailClosed(t *testing.T) {
	for _, raw := range []string{
		`{"model_ready":true,"preload_in_progress":"yes"}`,
		`{"model_ready":true,"preload_in_progress":1}`,
		`{"model_ready":true,"preload_in_progress":null}`,
	} {
		handled, ready, _, preloadErr := InspectHealthPayload([]byte(raw))
		if !handled || ready || preloadErr != "" {
			t.Fatalf("InspectHealthPayload(%s) = (%v, %v, %q), want (true, false, \"\")", raw, handled, ready, preloadErr)
		}
	}

	for _, raw := range []string{
		`{"model_ready":true,"preload_failures":0}`,
		`{"model_ready":true,"preload_failures":[null]}`,
		`{"model_ready":true,"preload_failures":["", {}]}`,
	} {
		handled, ready, _, preloadErr := InspectHealthPayload([]byte(raw))
		if !handled || !ready || preloadErr != "" {
			t.Fatalf("InspectHealthPayload(%s) = (%v, %v, %q), want (true, true, \"\")", raw, handled, ready, preloadErr)
		}
	}

	for _, raw := range []string{"0", "[null]", `[""]`, `[{}]`} {
		if got := FormatPreloadFailures(json.RawMessage(raw), 200); got != "" {
			t.Fatalf("FormatPreloadFailures(%s) = %q, want empty", raw, got)
		}
	}

	truncatedJSON := `{"model_ready":false,"pad":"` + strings.Repeat("x", maxProbeBodyBytes+128) + `"}`
	if handled, ready, _, _ := InspectHealthPayload([]byte(truncatedJSON[:maxProbeBodyBytes])); !handled || ready {
		t.Fatalf("direct truncated specialized JSON got handled=%v ready=%v, want (true, false)", handled, ready)
	}

	var mode atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			_, _ = w.Write([]byte(truncatedJSON))
		case 1:
			_, _ = w.Write([]byte("error: " + strings.Repeat("x", maxProbeBodyBytes+128)))
		default:
			_, _ = w.Write([]byte(strings.Repeat("k", maxProbeBodyBytes+128)))
		}
	}))
	defer srv.Close()

	if res := ProbeHealth(context.Background(), nil, HealthProbeOptions{Endpoint: srv.URL}); res.Ready {
		t.Fatalf("truncated JSON /health must fail closed, got %+v", res)
	}
	mode.Store(1)
	if res := ProbeHealth(context.Background(), nil, HealthProbeOptions{Endpoint: srv.URL}); res.Ready {
		t.Fatalf("truncated error /health must fail closed, got %+v", res)
	}
	mode.Store(2)
	if res := ProbeHealth(context.Background(), nil, HealthProbeOptions{Endpoint: srv.URL}); !res.Ready {
		t.Fatalf("plain healthy text body should still be ready, got %+v", res)
	}
}
