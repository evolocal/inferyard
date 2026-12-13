package community

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	mode        string
	bundleLabel string
	complete    bool
	passed      int
	total       int
	inputsDoc   map[string]any
	eventsLines []map[string]any
	omitStudio  bool
	summaryDoc  map[string]any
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
		files[name] = map[string]any{
			"sha256":  hashBytesHex(content),
			"bytes":   len(content),
			"derived": derived,
		}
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
	sumDoc := opts.summaryDoc
	if sumDoc == nil {
		sumDoc = map[string]any{"selection": map[string]any{"bundle": "zh-core", "bundle_version": "3.1.0"}}
	}
	sumRaw, _ := json.Marshal(sumDoc)
	addFile("summary.json", sumRaw, true)
	if len(files) == 1 {
		addFile("events.jsonl", []byte(""), false)
	}

	manifest := map[string]any{
		"schema_version": 3,
		"run_id":         filepath.Base(runDir),
		"sealed":         true,
		"files":          files,
	}
	mRaw, _ := json.Marshal(manifest)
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
				"facets": map[string]any{
					"bundle_label":   opts.bundleLabel,
					"reasoning_mode": opts.mode,
				},
				"profile": map[string]any{
					"engine":  map[string]any{"family": "llama-cpp", "backend": "metal"},
					"machine": map[string]any{"gpu": "Apple M4 Max", "ram_label": "64GB"},
				},
				"dashboard": map[string]any{
					"quality": map[string]any{
						"numerator":   passed,
						"denominator": total,
						"excluded":    excluded,
						"complete":    opts.complete,
					},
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
	cacheDir := filepath.Join(tmp, "cache")
	t.Setenv("INFERYARD_AUTH_PATH", credsPath)
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", cacheDir)

	var seenAuth, seenUA []string
	refreshUserID := "11111111-1111-1111-1111-111111111111"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/v1/token":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"access_token":"fresh-token","refresh_token":"refresh-2"}`))
		case "/auth/v1/user":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"` + refreshUserID + `","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`))
		case "/functions/v1/inferyard-submit":
			seenAuth = append(seenAuth, r.Header.Get("Authorization"))
			seenUA = append(seenUA, r.Header.Get("User-Agent"))
			w.Header().Set("Content-Type", "application/json")
			if r.Header.Get("Authorization") == "Bearer expired-token" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_or_expired_token"}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"outcome":"created","submission_id":7,"status":"pending","visibility":"public"}`))
		case "/rest/v1/public_community_aggregates":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"artifact_id":"model-a","hardware_class":"apple-m4-max","engine":"llama-cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"off","speed_metric":"decode_tps","median_tps":70.5,"sample_count":4,"contributor_count":3}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")

	initial := Credentials{
		SchemaVersion: 1,
		SupabaseURL:   srv.URL,
		AccessToken:   "expired-token",
		RefreshToken:  "refresh-1",
		UserID:        "11111111-1111-1111-1111-111111111111",
		GitHubLogin:   "alice",
	}
	if err := writeCredsAtomic(credsPath, initial); err != nil {
		t.Fatal(err)
	}
	status := CurrentStatus()
	if !status.Authenticated || status.GitHubLogin != "alice" {
		t.Fatalf("expected authenticated alice, got %+v", status)
	}

	speed := 70.5
	payload := SubmissionPayload{
		SchemaVersion:        SubmissionSchemaVersion,
		SourceManifestSHA256: strings.Repeat("a", 64),
		ArtifactID:           "model-a",
		BindingConfidence:    "catalog_matched",
		Engine:               "llama-cpp",
		Backend:              "metal",
		Suite:                "zh-core",
		BundleVersion:        "3.1.0",
		ScorerVersion:        "phase2.v3",
		ReasoningMode:        "off",
		SpeedMetric:          "decode_tps",
		SpeedTPS:             &speed,
		HardwareLabel:        "Apple M4 Max",
		HardwareClass:        "apple-m4-max",
		Visibility:           "public",
	}
	if _, err := SubmitPayloadForUser(context.Background(), "22222222-2222-2222-2222-222222222222", payload, srv.Client()); err == nil || !strings.Contains(err.Error(), "account_changed_reconfirm") {
		t.Fatalf("expected pre-submit account_changed_reconfirm, got err=%v", err)
	}
	refreshUserID = "99999999-9999-9999-9999-999999999999"
	if _, err := SubmitPayloadForUser(context.Background(), initial.UserID, payload, srv.Client()); err == nil || !strings.Contains(err.Error(), "account_changed_reconfirm") {
		t.Fatalf("expected post-401 account_changed_reconfirm, got err=%v", err)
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
	if len(seenAuth) != 2 || seenAuth[0] != "Bearer expired-token" || seenAuth[1] != "Bearer fresh-token" {
		t.Fatalf("expected 401 refresh retry, got %v", seenAuth)
	}
	if seenUA[0] != "InferYard-Studio/1" || seenUA[1] != "InferYard-Studio/1" {
		t.Fatalf("expected Studio User-Agent, got %v", seenUA)
	}

	aggs, err := FetchAggregates(context.Background(), srv.Client())
	if err != nil || len(aggs) != 1 || aggs[0].ContributorCount != 3 {
		t.Fatalf("FetchAggregates failed: aggs=%+v err=%v", aggs, err)
	}
	cached := LoadCachedAggregates()
	if len(cached) != 1 || cached[0].ArtifactID != "model-a" {
		t.Fatalf("expected cached aggregates offline, got %+v", cached)
	}

	runDir := filepath.Join(tmp, "run-1")
	_ = os.MkdirAll(runDir, 0o755)
	if _, err := ManifestSHA256(runDir); err == nil {
		t.Fatalf("expected missing manifest error")
	}
	mBytes, _ := json.Marshal(map[string]any{"schema_version": 3, "sealed": true, "files": map[string]any{}})
	_ = os.WriteFile(filepath.Join(runDir, "manifest.json"), mBytes, 0o644)
	if sha, err := ManifestSHA256(runDir); err != nil || len(sha) != 64 {
		t.Fatalf("expected valid manifest sha, got %q err=%v", sha, err)
	}

	t.Setenv("INFERYARD_SUPABASE_URL", "https://other-project.supabase.co")
	if CurrentStatus().Authenticated {
		t.Fatalf("expected unauthenticated after switching supabase project")
	}
	if _, err := RefreshToken(context.Background(), srv.Client()); err == nil {
		t.Fatalf("expected refresh to fail on mismatched supabase project")
	}
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	if err := Logout(); err != nil {
		t.Fatal(err)
	}
	if CurrentStatus().Authenticated {
		t.Fatalf("expected logged out status")
	}
}
