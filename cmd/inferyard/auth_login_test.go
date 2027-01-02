package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/agentbench"
	"inferyard/internal/evidence"
	"inferyard/internal/proxy"
)

func TestAuthLoginCLIFlagsNoBrowserAndBrowserFallback(t *testing.T) {
	for _, badPort := range []string{"-1", "70000", "65536"} {
		code, out, _ := captureStdio(t, func() int {
			return run([]string{"auth", "login", "--port", badPort, "--no-browser"})
		})
		doc := decodeJSONEnv(t, out)
		want(t, code == exitBlocked && doc["status"] == "blocked", "bad --port %s: code=%d doc=%+v", badPort, code, doc)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/v1/token":
			_, _ = w.Write([]byte(`{"access_token":"cli-tok","refresh_token":"cli-ref"}`))
		case "/auth/v1/user":
			_, _ = w.Write([]byte(`{"id":"22222222-2222-2222-2222-222222222222","identities":[{"provider":"github","identity_data":{"user_name":"cli-user"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-cli")
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	noErr(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	origOpen := authOpenBrowserFn
	origClient := authLoginHTTPClient
	t.Cleanup(func() {
		authOpenBrowserFn = origOpen
		authLoginHTTPClient = origClient
	})
	authLoginHTTPClient = srv.Client()

	openCalled := false
	authOpenBrowserFn = func(string) error {
		openCalled = true
		return errors.New("should not open browser")
	}

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		for range 50 {
			resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/auth/callback?code=cli-nobrowser", port))
			if err == nil {
				_ = resp.Body.Close()
				return
			}
		}
	}()

	code, stdout, stderr := captureStdio(t, func() int {
		return run([]string{"auth", "login", "--no-browser", "--port", fmt.Sprintf("%d", port), "--timeout-seconds", "5"})
	})
	<-doneCh
	want(t, !openCalled, "--no-browser must not invoke OpenBrowser")
	want(t, code == exitOK, "auth login --no-browser failed: code=%d out=%s err=%s", code, stdout, stderr)
	env := decodeJSONEnv(t, stdout)
	want(t, env["status"] == "authenticated" && env["details"].(M)["github_login"] == "cli-user", "stdout JSON contract: %+v", env)
	want(t, strings.Contains(stderr, "/auth/v1/authorize") && strings.Contains(stderr, fmt.Sprintf("127.0.0.1:%d", port)) && strings.Contains(stderr, fmt.Sprintf("ssh -L %d:127.0.0.1:%d", port, port)),
		"stderr missing auth URL / port / SSH hint:\n%s", stderr)

	ln2, err := net.Listen("tcp", "127.0.0.1:0")
	noErr(t, err)
	port2 := ln2.Addr().(*net.TCPAddr).Port
	_ = ln2.Close()

	browserErrFired := make(chan struct{}, 1)
	authOpenBrowserFn = func(string) error {
		select {
		case browserErrFired <- struct{}{}:
		default:
		}
		return errors.New("xdg-open not found")
	}

	doneCh2 := make(chan struct{})
	go func() {
		defer close(doneCh2)
		<-browserErrFired
		for range 50 {
			resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/auth/callback?code=cli-fallback", port2))
			if err == nil {
				_ = resp.Body.Close()
				return
			}
		}
	}()

	code, stdout, stderr = captureStdio(t, func() int {
		return run([]string{"auth", "login", "--port", fmt.Sprintf("%d", port2), "--timeout-seconds", "5"})
	})
	<-doneCh2
	want(t, code == exitOK, "auth login browser fallback failed: code=%d out=%s err=%s", code, stdout, stderr)
	env = decodeJSONEnv(t, stdout)
	want(t, env["status"] == "authenticated", "fallback stdout JSON: %+v", env)
	want(t, strings.Contains(stderr, "xdg-open not found") && strings.Contains(stderr, fmt.Sprintf("ssh -L %d:127.0.0.1:%d", port2, port2)),
		"fallback stderr missing error + SSH hint:\n%s", stderr)
}

func writeCLIAgentFixture(t *testing.T, runDir string, withHardware bool) {
	t.Helper()
	noErr(t, os.MkdirAll(runDir, 0o700))
	runDoc := map[string]any{
		"schema_version": agentbench.SchemaVersion,
		"run_id":         "agent-cli-submit-01",
		"suite":          agentbench.SuiteID,
		"profile":        agentbench.ProfileID,
		"started_at":     "2026-04-01T00:00:00Z",
		"finished_at":    "2026-04-01T00:02:00Z",
		"wall_time_s":    120.0,
		"model":          map[string]any{"display_name": "Qwen3-32B-Q4_K_M", "served_model": "qwen3-32b"},
		"engine":         map[string]any{"adapter": "llama-cpp", "release": "b5000", "base_url": "http://127.0.0.1:18080/v1"},
		"agent":          map[string]any{"id": "dima", "display_name": "Dima", "version": "0.1.0", "protocol_mode": "native_responses", "protocol_modes_observed": []string{"native_responses"}},
		"scenario": map[string]any{
			"id": agentbench.ScenarioIDRadixKVv2, "version": "2.0.0", "context_tier": agentbench.Tier200K,
			"target_start_tokens": 131072, "target_max_tokens": 196608, "sweet_spot_min_peak_tokens": 155648,
		},
		"calibration": map[string]any{
			"source": agentbench.CalibrationSourceTokenize, "sample_bytes": 4096, "sample_tokens": 1024,
			"bytes_per_token": 4.0, "driver_base_overhead_bytes": 1024, "seed_prompt_bytes": 524288,
		},
		"execution": map[string]any{"driver_exit_code": 0, "timed_out": false, "cancelled": false},
	}
	f64 := func(v float64) *float64 { return &v }
	i64 := func(v int64) *int64 { return &v }
	turns := []proxy.TurnRecord{
		{
			TurnIndex: 0, PrimaryIndex: 0, Role: proxy.TurnRolePrimary, APIEndpoint: "/v1/responses",
			ProtocolMode: proxy.ProtocolModeNativeResponses, HTTPStatus: 200, TTFTMS: f64(11000.0), TotalMS: f64(18000.0),
			PromptTokens: i64(136000), CompletionTokens: i64(300), ClientDecodeTPS: f64(42.5),
			EngineTimings:  &proxy.EngineTimings{PromptN: i64(136000), PromptMS: f64(10500.0), PromptPerSecond: f64(12952.4), PredictedN: i64(300), PredictedPerSecond: f64(42.5)},
			ToolCallsCount: 1, ToolCallsValidJSON: 1,
		},
		{
			TurnIndex: 1, PrimaryIndex: 1, Role: proxy.TurnRolePrimary, APIEndpoint: "/v1/responses",
			ProtocolMode: proxy.ProtocolModeNativeResponses, HTTPStatus: 200, TTFTMS: f64(210.0), TotalMS: f64(6100.0),
			PromptTokens: i64(160000), CachedTokens: i64(136000), CompletionTokens: i64(240), ClientDecodeTPS: f64(40.0),
			CommonPrefixRatio: f64(0.96), ToolCallsCount: 1, ToolCallsValidJSON: 1,
		},
	}
	verif := agentbench.VerificationResult{
		Passed: true, PassedCount: 4, TotalCount: 4, Score: 1.0,
		Assertions: []agentbench.AssertionResult{{ID: "a1", Passed: true, Message: "ok"}},
	}
	writeJSONFile(t, filepath.Join(runDir, "run.json"), runDoc)
	var tb bytes.Buffer
	for _, tr := range turns {
		line, _ := json.Marshal(tr)
		tb.Write(line)
		tb.WriteByte('\n')
	}
	writeTestFile(t, filepath.Join(runDir, "turns.jsonl"), tb.Bytes(), 0o600)
	writeJSONFile(t, filepath.Join(runDir, "verification.json"), verif)
	writeTestFile(t, filepath.Join(runDir, "telemetry.jsonl"), []byte(`{"metric_name":"service_rss","value":4294967296}`+"\n"), 0o600)
	files := map[string]map[string]any{}
	for _, name := range []string{"run.json", "turns.jsonl", "verification.json", "telemetry.jsonl"} {
		sha, sz, err := evidence.SHA256File(filepath.Join(runDir, name))
		noErr(t, err)
		files[name] = map[string]any{"sha256": sha, "bytes": sz}
	}
	writeJSONFile(t, filepath.Join(runDir, "manifest.json"), map[string]any{
		"schema_version": agentbench.SchemaVersion, "evidence_layout_version": 1,
		"kind": agentbench.ManifestKind, "run_id": "agent-cli-submit-01",
		"sealed": true, "sealed_at": "2026-04-01T00:02:01Z", "files": files,
	})
	if withHardware {
		writeJSONFile(t, filepath.Join(runDir, "hardware_snapshot.json"), map[string]any{
			"cpu_model":          "Apple M4 Max",
			"memory_total_bytes": int64(64) << 30,
			"gpu":                map[string]any{"devices": []map[string]any{{"name": "Apple M4 Max"}}},
		})
		writeJSONFile(t, filepath.Join(runDir, "agent_run.json"), map[string]any{"backend": "metal"})
	}
}

func TestHandleSubmitDryRunWarnsOnMissingHardwareOrBackend(t *testing.T) {
	bareDir := filepath.Join(t.TempDir(), "bare-agent")
	writeCLIAgentFixture(t, bareDir, false)

	code, stdout, stderr := captureStdio(t, func() int {
		return run([]string{"submit", "--run", bareDir, "--dry-run"})
	})
	want(t, code == exitOK, "submit dry-run bare failed: code=%d out=%s err=%s", code, stdout, stderr)
	env := decodeJSONEnv(t, stdout)
	sub := env["details"].(M)["submission"].(M)
	want(t, env["status"] == "previewed" && sub["hardware_class"] == "unknown-hardware" && sub["backend"] == "unknown",
		"unexpected bare preview: %+v", env)
	want(t, strings.Contains(strings.ToLower(stderr), "warning") && strings.Contains(stderr, "hardware") && strings.Contains(stderr, "backend"),
		"expected stderr warning for unknown hardware/backend, got: %q", stderr)

	richDir := filepath.Join(t.TempDir(), "rich-agent")
	writeCLIAgentFixture(t, richDir, true)
	code, stdout, stderr = captureStdio(t, func() int {
		return run([]string{"submit", "--run", richDir, "--dry-run"})
	})
	want(t, code == exitOK, "submit dry-run rich failed: code=%d out=%s err=%s", code, stdout, stderr)
	env = decodeJSONEnv(t, stdout)
	sub = env["details"].(M)["submission"].(M)
	want(t, sub["hardware_class"] != "unknown-hardware" && sub["backend"] == "metal", "expected enriched metadata: %+v", sub)
	want(t, !strings.Contains(strings.ToLower(stderr), "missing metadata"), "unexpected missing-metadata warning: %q", stderr)
}
