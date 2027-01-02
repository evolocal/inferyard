package community

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hashBytesHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

type testSealedRunOpts struct {
	artifactID  string
	bundleLabel string
	complete    bool
	passed      int
	total       int
	inputsDoc   map[string]any
	eventsLines []map[string]any
	omitStudio  bool
	dashExtra   map[string]any
	runExtra    map[string]any
}

func writeTestSealedRun(t *testing.T, runDir string, opts testSealedRunOpts) {
	t.Helper()
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if opts.artifactID == "" {
		opts.artifactID = "model-qwen3-0.6b-q8"
	}
	if opts.bundleLabel == "" {
		opts.bundleLabel = "zh-core-v3 · 3.1.0"
	}
	files := map[string]any{}
	addFile := func(name string, content []byte, derived bool) {
		if err := os.WriteFile(filepath.Join(runDir, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
		files[name] = map[string]any{"sha256": hashBytesHex(content), "bytes": len(content), "derived": derived}
	}
	if opts.inputsDoc != nil {
		raw, _ := json.Marshal(opts.inputsDoc)
		addFile("inputs.json", raw, false)
	}
	if opts.eventsLines != nil {
		var sb strings.Builder
		for _, row := range opts.eventsLines {
			b, _ := json.Marshal(row)
			sb.Write(b)
			sb.WriteByte('\n')
		}
		addFile("events.jsonl", []byte(sb.String()), false)
	}
	if len(files) == 0 {
		addFile("events.jsonl", []byte(""), false)
	}
	mRaw, _ := json.Marshal(map[string]any{
		"schema_version": 3, "run_id": filepath.Base(runDir), "sealed": true, "files": files,
	})
	if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), mRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	if opts.omitStudio {
		return
	}
	passed, total, excluded := 108, 120, 0
	if !opts.complete {
		passed, total, excluded = 3, 3, 117
	}
	if opts.total > 0 {
		passed, total, excluded = opts.passed, opts.total, 0
	}
	if err := os.MkdirAll(filepath.Join(runDir, "report"), 0o755); err != nil {
		t.Fatal(err)
	}
	studio := map[string]any{
		"kind": "studio-report.v1",
		"runs": []any{
			map[string]any{
				"source": map[string]any{"run_id": filepath.Base(runDir)},
				"model":  opts.artifactID,
				"facets": map[string]any{"bundle_label": opts.bundleLabel},
				"profile": map[string]any{
					"engine":  map[string]any{"family": "llama-cpp", "backend": "metal"},
					"machine": map[string]any{"gpu": "Apple M4 Max", "memory_total_bytes": int64(64) << 30},
				},
				"dashboard": map[string]any{
					"quality":                map[string]any{"numerator": passed, "denominator": total, "excluded": excluded, "complete": opts.complete},
					"throughput":             map[string]any{"decode_tokens_per_second": 72.4},
					"sampled_peak_rss_bytes": 4_200_000_000,
				},
			},
		},
	}
	run := studio["runs"].([]any)[0].(map[string]any)
	for k, v := range opts.dashExtra {
		run["dashboard"].(map[string]any)[k] = v
	}
	for k, v := range opts.runExtra {
		run[k] = v
	}
	sRaw, _ := json.MarshalIndent(studio, "", "  ")
	if err := os.WriteFile(filepath.Join(runDir, "report", "studio.json"), sRaw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSubmitAutoRefreshesOn401AndCachesAggregates(t *testing.T) {
	tmp := t.TempDir()
	credsPath := filepath.Join(tmp, "auth.json")
	t.Setenv("INFERYARD_AUTH_PATH", credsPath)
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "cache"))

	var seenAuth, seenUA []string
	refreshUserID := "11111111-1111-1111-1111-111111111111"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/v1/token":
			_, _ = w.Write([]byte(`{"access_token":"fresh-token","refresh_token":"refresh-2"}`))
		case "/auth/v1/user":
			_, _ = w.Write([]byte(`{"id":"` + refreshUserID + `","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`))
		case "/functions/v1/inferyard-submit":
			seenAuth = append(seenAuth, r.Header.Get("Authorization"))
			seenUA = append(seenUA, r.Header.Get("User-Agent"))
			if r.Header.Get("Authorization") == "Bearer expired-token" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_or_expired_token"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"outcome":"created","submission_id":7,"status":"pending","visibility":"public"}`))
		case "/rest/v1/public_community_aggregates":
			if strings.Contains(r.URL.RawQuery, "suite=neq."+SVGSuite) {
				w.Header().Set("Content-Range", "0-0/1")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write([]byte(`[{"artifact_id":"lb-model","hardware_class":"apple-m4-max","engine":"llama-cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":65.0,"sample_count":10,"contributor_count":5}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"artifact_id":"svg-model","hardware_class":"apple-m4-max","engine":"llama-cpp","backend":"metal","suite":"zh-svg-pelican","bundle_version":"1.0.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":40.0,"sample_count":3,"contributor_count":3},{"artifact_id":"model-a","hardware_class":"apple-m4-max","engine":"llama-cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"off","speed_metric":"decode_tps","median_tps":70.5,"sample_count":4,"contributor_count":3}]`))
		case "/rest/v1/public_benchmark_submissions":
			w.Header().Set("Content-Range", "0-0/0")
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")

	initial := Credentials{
		SchemaVersion: 1, SupabaseURL: srv.URL, AccessToken: "expired-token", RefreshToken: "refresh-1",
		UserID: "11111111-1111-1111-1111-111111111111", GitHubLogin: "alice",
	}
	if err := writeCredsAtomic(credsPath, initial); err != nil {
		t.Fatal(err)
	}
	if st := CurrentStatus(); !st.Authenticated || st.GitHubLogin != "alice" {
		t.Fatalf("expected authenticated alice, got %+v", st)
	}

	speed := 70.5
	payload := SubmissionPayload{
		SchemaVersion: SubmissionSchemaVersion, SourceManifestSHA256: strings.Repeat("a", 64),
		ArtifactID: "model-a", BindingConfidence: "catalog_matched", Engine: "llama-cpp", Backend: "metal",
		Suite: "zh-core", BundleVersion: "3.1.0", ScorerVersion: "phase2.v3", ReasoningMode: "off",
		SpeedMetric: "decode_tps", SpeedTPS: &speed, HardwareLabel: "Apple M4 Max", HardwareClass: "apple-m4-max", Visibility: "public",
	}
	if _, err := SubmitPayloadForUser(context.Background(), "22222222-2222-2222-2222-222222222222", payload, srv.Client()); err == nil || !strings.Contains(err.Error(), "account_changed_reconfirm") {
		t.Fatalf("expected pre-submit account_changed_reconfirm, got %v", err)
	}
	refreshUserID = "99999999-9999-9999-9999-999999999999"
	if _, err := SubmitPayloadForUser(context.Background(), initial.UserID, payload, srv.Client()); err == nil || !strings.Contains(err.Error(), "account_changed_reconfirm") {
		t.Fatalf("expected post-401 account_changed_reconfirm, got %v", err)
	}

	seenAuth, seenUA = nil, nil
	refreshUserID = initial.UserID
	if err := writeCredsAtomic(credsPath, initial); err != nil {
		t.Fatal(err)
	}
	res, err := SubmitPayloadForUser(context.Background(), initial.UserID, payload, srv.Client())
	if err != nil || res.Outcome != "created" || res.SubmissionID != 7 {
		t.Fatalf("SubmitPayloadForUser failed: res=%+v err=%v", res, err)
	}
	if len(seenAuth) != 2 || seenAuth[0] != "Bearer expired-token" || seenAuth[1] != "Bearer fresh-token" || seenUA[0] != studioUserAgent {
		t.Fatalf("unexpected retry headers: auth=%v ua=%v", seenAuth, seenUA)
	}

	if aggs, err := FetchAggregates(context.Background(), nil); err != nil || len(aggs) != 2 {
		t.Fatalf("FetchAggregates: len=%d err=%v", len(aggs), err)
	}
	if lb := LoadCachedPublicBenchmarksAggregates(); len(lb) != 1 || lb[0].ArtifactID != "model-a" {
		t.Fatalf("expected non-SVG fallback cache, got %+v", lb)
	}
	if lbRes, err := FetchPublicBenchmarks(context.Background(), nil); err != nil || len(lbRes.Aggregates) != 1 {
		t.Fatalf("FetchPublicBenchmarks: %+v err=%v", lbRes, err)
	}
	if len(LoadCachedAggregates()) != 2 || LoadCachedPublicBenchmarksAggregates()[0].ArtifactID != "lb-model" {
		t.Fatalf("caches clobbered each other")
	}
	if resolveCommunityHTTPClient(nil, defaultCommunityHTTPClient) != defaultCommunityHTTPClient ||
		defaultCommunityHTTPClient.Transport != sharedHTTPTransport || defaultStorageHTTPClient.Transport != sharedHTTPTransport || defaultFeedbackHTTPClient.Transport != sharedHTTPTransport {
		t.Fatal("shared HTTP clients must reuse sharedHTTPTransport")
	}

	t.Setenv("INFERYARD_SUPABASE_URL", "https://other-project.supabase.co")
	if CurrentStatus().Authenticated {
		t.Fatal("expected unauthenticated on mismatched supabase project")
	}
	if _, err := RefreshToken(context.Background(), srv.Client()); err == nil {
		t.Fatal("expected refresh failure on mismatched project")
	}
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	if err := Logout(); err != nil || CurrentStatus().Authenticated {
		t.Fatalf("expected logged out, err=%v", err)
	}
}

func TestValidateBrowserURLAndWindowsNoCmdInjection(t *testing.T) {
	if got, err := validateBrowserURL("  https://example.com/auth?a=1&b=2  "); err != nil || got != "https://example.com/auth?a=1&b=2" {
		t.Fatalf("valid URL failed: got=%q err=%v", got, err)
	}
	for _, bad := range []string{"", "javascript:alert(1)", "file:///etc/passwd", "https:///missing-host", "https://example.com/a\nb", "https://example.com/a\x00b"} {
		if _, err := validateBrowserURL(bad); err == nil {
			t.Errorf("validateBrowserURL(%q) expected error", bad)
		}
	}
	evilURL := `https://example.com/cb?a=1&b=$(whoami)|calc"'%PATH%`
	cmds := buildBrowserCommands("windows", evilURL)
	psBase := ""
	if len(cmds) >= 2 {
		psBase = strings.ToLower(filepath.Base(cmds[1].Path))
	}
	if len(cmds) != 2 || cmds[0].Args[0] != "rundll32" || (psBase != "powershell" && psBase != "powershell.exe") {
		t.Fatalf("unexpected Windows commands: %+v", cmds)
	}
	for _, cmd := range cmds {
		if base := strings.ToLower(filepath.Base(cmd.Path)); base == "cmd" || base == "cmd.exe" {
			t.Fatalf("forbidden cmd.exe: %v", cmd.Args)
		}
	}
	for _, arg := range cmds[1].Args {
		if strings.Contains(arg, evilURL) || strings.Contains(arg, "whoami") {
			t.Fatalf("URL interpolated in PowerShell args: %v", cmds[1].Args)
		}
	}
	foundEnv := false
	for _, kv := range cmds[1].Env {
		if kv == "INFERYARD_OPEN_URL="+evilURL {
			foundEnv = true
		}
	}
	if !foundEnv {
		t.Fatal("missing INFERYARD_OPEN_URL env var in PowerShell command")
	}
}

func TestSubmitRunDirValidatesResponseBody(t *testing.T) {
	setupCreds := func(t *testing.T, supabaseURL string) {
		t.Helper()
		tmp := t.TempDir()
		credsPath := filepath.Join(tmp, "auth.json")
		t.Setenv("INFERYARD_AUTH_PATH", credsPath)
		t.Setenv("INFERYARD_SUPABASE_URL", supabaseURL)
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "cache"))
		if err := writeCredsAtomic(credsPath, Credentials{
			SchemaVersion: 1,
			SupabaseURL:   supabaseURL,
			AccessToken:   "tok-1",
			RefreshToken:  "ref-1",
			UserID:        "11111111-1111-1111-1111-111111111111",
			GitHubLogin:   "alice",
		}); err != nil {
			t.Fatal(err)
		}
	}

	invalidCases := []struct {
		name   string
		status int
		ct     string
		body   string
	}{
		{"html_error_page_200", http.StatusOK, "text/html", `<html><body>502 Bad Gateway</body></html>`},
		{"truncated_json_200", http.StatusOK, "application/json", `{"outcome":"crea`},
		{"empty_body_200", http.StatusOK, "application/json", ``},
		{"json_null_200", http.StatusOK, "application/json", `null`},
		{"in_band_error_200", http.StatusOK, "application/json", `{"error":"rate_limit_exceeded"}`},
		{"created_with_in_band_error_201", http.StatusCreated, "application/json", `{"outcome":"created","error":"partial_failure"}`},
		{"unknown_outcome_200", http.StatusOK, "application/json", `{"outcome":"accepted","submission_id":9}`},
		{"invalid_submission_id_type_200", http.StatusOK, "application/json", `{"outcome":"created","submission_id":"bad"}`},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.ct)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			setupCreds(t, srv.URL)
			runDir := filepath.Join(t.TempDir(), "run-invalid")
			writeTestSealedRun(t, runDir, testSealedRunOpts{complete: true})

			_, err := SubmitRunDir(context.Background(), runDir, ProjectOptions{}, false, srv.Client())
			if !errors.Is(err, ErrInvalidSubmissionResponse) {
				t.Fatalf("expected ErrInvalidSubmissionResponse for %s, got %v", tc.name, err)
			}
		})
	}

	validCases := []struct {
		name    string
		status  int
		body    string
		outcome string
		subID   int64
	}{
		{"created_201", http.StatusCreated, `{"outcome":"created","submission_id":42,"status":"pending","visibility":"public","extra_tag":"ok"}`, "created", 42},
		{"duplicate_200", http.StatusOK, `{"outcome":"duplicate","submission_id":7,"status":"approved","visibility":"public"}`, "duplicate", 7},
	}

	for _, tc := range validCases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()

			setupCreds(t, srv.URL)
			runDir := filepath.Join(t.TempDir(), "run-valid")
			writeTestSealedRun(t, runDir, testSealedRunOpts{complete: true})

			res, err := SubmitRunDir(context.Background(), runDir, ProjectOptions{}, false, srv.Client())
			if err != nil {
				t.Fatalf("SubmitRunDir(%s) unexpected error: %v", tc.name, err)
			}
			if res.Outcome != tc.outcome || res.SubmissionID == nil || *res.SubmissionID != tc.subID {
				t.Fatalf("SubmitRunDir(%s) got outcome=%q subID=%v", tc.name, res.Outcome, res.SubmissionID)
			}
			if tc.name == "created_201" {
				encoded, err := json.Marshal(res)
				if err != nil || !strings.Contains(string(encoded), `"extra_tag":"ok"`) {
					t.Fatalf("SubmitRunDir(%s) did not preserve extra_tag: %s err=%v", tc.name, string(encoded), err)
				}
			}
		})
	}
}

func TestSubmitPayloadForUserAndRunDirErrorSentinelParity(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		ct        string
		body      string
		wantSent  error
		wantCode  string
		wantInErr string
	}{
		{"403_json_blocked", http.StatusForbidden, "application/json", `{"error":"account_blocked"}`, ErrAccountBlocked, "account_blocked", "account_blocked"},
		{"403_non_json", http.StatusForbidden, "text/html", `<html>403 Forbidden</html>`, ErrAccountBlocked, "", "<html>403 Forbidden</html>"},
		{"413_json_too_large", http.StatusRequestEntityTooLarge, "application/json", `{"error":"payload_too_large"}`, ErrPayloadTooLarge, "payload_too_large", "payload_too_large"},
		{"413_non_json", http.StatusRequestEntityTooLarge, "text/plain", `Request Entity Too Large`, ErrPayloadTooLarge, "", "Request Entity Too Large"},
		{"429_json_rate_limited", http.StatusTooManyRequests, "application/json", `{"error":"rate_limit_exceeded"}`, ErrRateLimited, "rate_limit_exceeded", "rate_limit_exceeded"},
		{"429_non_json", http.StatusTooManyRequests, "text/plain", `Too Many Requests`, ErrRateLimited, "", "Too Many Requests"},
		{"401_json_after_refresh", http.StatusUnauthorized, "application/json", `{"error":"invalid_or_expired_token"}`, ErrAuthExpired, "invalid_or_expired_token", "invalid_or_expired_token"},
		{"401_non_json_after_refresh", http.StatusUnauthorized, "text/plain", `Unauthorized`, ErrAuthExpired, "", "Unauthorized"},
		{"502_non_json_preserves_raw", http.StatusBadGateway, "text/plain", `Bad Gateway`, nil, "", "Bad Gateway"},
	}

	speed := 55.0
	basePayload := SubmissionPayload{
		SchemaVersion: SubmissionSchemaVersion, SourceManifestSHA256: strings.Repeat("b", 64),
		ArtifactID: "model-a", BindingConfidence: "catalog_matched", Engine: "llama-cpp", Backend: "metal",
		Suite: "zh-core", BundleVersion: "3.1.0", ScorerVersion: "phase2.v3", ReasoningMode: "off",
		SpeedMetric: "decode_tps", SpeedTPS: &speed, HardwareLabel: "Apple M4 Max", HardwareClass: "apple-m4-max", Visibility: "public",
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/auth/v1/token":
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"access_token":"fresh-tok","refresh_token":"fresh-ref"}`)
				case "/auth/v1/user":
					w.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(w, `{"id":"uid-err","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`)
				case "/functions/v1/inferyard-submit":
					w.Header().Set("Content-Type", tc.ct)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			writeTestCredentials(t, srv.URL, "uid-err", "alice", "tok-1", "ref-1")
			t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(t.TempDir(), "cache"))

			res, payloadErr := SubmitPayloadForUser(context.Background(), "uid-err", basePayload, srv.Client())
			if payloadErr == nil {
				t.Fatalf("SubmitPayloadForUser(%s) expected error, got res=%+v", tc.name, res)
			}
			if res.Error != tc.wantCode {
				t.Fatalf("SubmitPayloadForUser(%s) res.Error=%q, want %q", tc.name, res.Error, tc.wantCode)
			}

			runDir := filepath.Join(t.TempDir(), "run-err")
			writeTestSealedRun(t, runDir, testSealedRunOpts{complete: true})
			_, dirErr := SubmitRunDir(context.Background(), runDir, ProjectOptions{}, false, srv.Client())
			if dirErr == nil {
				t.Fatalf("SubmitRunDir(%s) expected error", tc.name)
			}

			for label, err := range map[string]error{"SubmitPayloadForUser": payloadErr, "SubmitRunDir": dirErr} {
				if tc.wantSent != nil && !errors.Is(err, tc.wantSent) {
					t.Errorf("%s(%s): err=%v does not wrap %v", label, tc.name, err, tc.wantSent)
				}
				if tc.wantSent == nil {
					for _, s := range []error{ErrAccountBlocked, ErrPayloadTooLarge, ErrRateLimited, ErrAuthExpired} {
						if errors.Is(err, s) {
							t.Errorf("%s(%s): err=%v unexpectedly wrapped %v", label, tc.name, err, s)
						}
					}
				}
				if !strings.Contains(err.Error(), tc.wantInErr) {
					t.Errorf("%s(%s): err=%q missing %q", label, tc.name, err.Error(), tc.wantInErr)
				}
			}
		})
	}

	t.Run("200_invalid_submission_id_type", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"outcome":"created","submission_id":"bad"}`)
		}))
		defer srv.Close()
		writeTestCredentials(t, srv.URL, "uid-err", "alice", "tok-1", "ref-1")
		if _, err := SubmitPayloadForUser(context.Background(), "uid-err", basePayload, srv.Client()); !errors.Is(err, ErrInvalidSubmissionResponse) {
			t.Fatalf("expected ErrInvalidSubmissionResponse, got %v", err)
		}
	})
}

func TestRunOverrideInputsSingleReadAndDepth(t *testing.T) {
	depth5Dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(depth5Dir, "inputs.json"), []byte(`{"documents":{"config":{"payload":{"d1":{"d2":{"d3":{"d4":{"d5":{"security_override":true}}}}}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !detectRunSecurityOverride(depth5Dir, "") {
		t.Fatal("expected depth-5 security_override inside documents.config.payload to be detected")
	}
	depth6Dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(depth6Dir, "inputs.json"), []byte(`{"documents":{"config":{"payload":{"d1":{"d2":{"d3":{"d4":{"d5":{"d6":{"security_override":true}}}}}}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if detectRunSecurityOverride(depth6Dir, "") {
		t.Fatal("depth-6 security_override inside documents.config.payload must not trigger past depth 5")
	}
	for name, body := range map[string]string{
		"documents_config_direct": `{"documents":{"config":{"memory_override":true}}}`,
		"config_payload":          `{"config":{"payload":{"memory_override":true}}}`,
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "inputs.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if !detectRunMemoryOverride(dir, "") {
			t.Errorf("detectRunMemoryOverride(%s) = false, want true", name)
		}
	}
}
