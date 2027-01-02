package community

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/reporting"
	"inferyard/internal/store"
)

func TestLaunchConfigMemoryOverrideIsZeroAndSanitize(t *testing.T) {
	if !(&LaunchConfig{}).IsZero() {
		t.Fatal("empty LaunchConfig must be IsZero")
	}
	if (&LaunchConfig{MemoryOverride: true}).IsZero() {
		t.Fatal("LaunchConfig{MemoryOverride: true} must not be IsZero")
	}
	san := SanitizeLaunchConfig(&LaunchConfig{MemoryOverride: true})
	if san == nil || !san.MemoryOverride {
		t.Fatalf("SanitizeLaunchConfig dropped MemoryOverride-only config: %+v", san)
	}
}

func TestMemoryOverrideEndToEndProjectionAndCommunitySubmitAllowed(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(tmp, "auth.json"))
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))

	runDir := filepath.Join(tmp, "run-mem-override")
	writeTestSealedRun(t, runDir, testSealedRunOpts{
		artifactID:  "SmolLM2 135M Instruct",
		bundleLabel: "zh-os-ops-v1 · 1.0.0",
		complete:    true,
		passed:      24,
		total:       30,
		inputsDoc: map[string]any{
			"documents": map[string]any{
				"config": map[string]any{
					"payload": map[string]any{
						"generation": map[string]any{"reasoning_mode": "on"},
						"model": map[string]any{
							"display_name": "SmolLM2 135M Instruct",
							"local_path":   filepath.Join(tmp, "SmolLM2-135M-Instruct-Q4_K_M.gguf"),
							"repo":         "local",
						},
					},
				},
			},
		},
	})

	manifestPath := filepath.Join(runDir, "manifest.json")
	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var mDoc map[string]any
	if err := json.Unmarshal(rawManifest, &mDoc); err != nil {
		t.Fatal(err)
	}
	mDoc["memory_override"] = true
	updatedManifest, err := json.Marshal(mDoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, updatedManifest, 0o600); err != nil {
		t.Fatal(err)
	}

	payload, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectRunDir: %v", err)
	}
	if payload.SecurityOverride {
		t.Fatal("memory_override must not set SecurityOverride")
	}
	if payload.LaunchConfig == nil || !payload.LaunchConfig.MemoryOverride {
		t.Fatalf("expected LaunchConfig.MemoryOverride=true from manifest even without engine args, got %+v", payload.LaunchConfig)
	}

	studioRun := reporting.StudioRun{
		Model:          "SmolLM2 135M Instruct",
		MemoryOverride: true,
		Facets:         reporting.StudioFacets{BundleLabel: "zh-os-ops-v1 · 1.0.0"},
		Profile: reporting.StudioProfile{
			Engine: reporting.StudioEngine{Adapter: "local_openai_v1", Backend: "metal"},
		},
		Dashboard: reporting.StudioDashboard{
			Quality: reporting.StudioQuality{Complete: true},
		},
	}
	inFromReport := StudioRunInputFromReportRun(studioRun)
	if !inFromReport.MemoryOverride {
		t.Fatal("StudioRunInputFromReportRun did not propagate MemoryOverride")
	}
	studioPayload, err := ProjectStudioRun(runDir, inFromReport, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStudioRun: %v", err)
	}
	if studioPayload.LaunchConfig == nil || !studioPayload.LaunchConfig.MemoryOverride {
		t.Fatalf("expected ProjectStudioRun LaunchConfig.MemoryOverride=true, got %+v", studioPayload.LaunchConfig)
	}

	if err := validateSubmissionSecurity(payload, runDir); err != nil {
		t.Fatalf("validateSubmissionSecurity must allow memory_override, got %v", err)
	}

	dryRes, err := SubmitRunDir(context.Background(), runDir, ProjectOptions{Visibility: "public"}, true, &http.Client{})
	if err != nil {
		t.Fatalf("dry-run SubmitRunDir must allow memory_override, got %v", err)
	}
	if dryRes.Submission.LaunchConfig == nil || !dryRes.Submission.LaunchConfig.MemoryOverride {
		t.Fatalf("dry-run submission missing LaunchConfig.MemoryOverride: %+v", dryRes.Submission)
	}

	var receivedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		raw, _ := json.Marshal(body)
		receivedBody = string(raw)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"outcome":"created","status":"verified","visibility":"public","submission_id":42}`))
	}))
	defer srv.Close()

	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_ANON_KEY", "test-anon")
	if err := writeCredsAtomic(filepath.Join(tmp, "auth.json"), Credentials{
		SchemaVersion: 1,
		SupabaseURL:   srv.URL,
		AccessToken:   "tok-test",
		RefreshToken:  "ref-test",
		UserID:        "11111111-1111-1111-1111-111111111111",
	}); err != nil {
		t.Fatal(err)
	}

	subRes, err := SubmitPayloadForUser(context.Background(), "", payload, srv.Client())
	if err != nil {
		t.Fatalf("SubmitPayloadForUser with memory_override failed: %v", err)
	}
	if subRes.Outcome != "created" || !strings.Contains(receivedBody, `"memory_override":true`) {
		t.Fatalf("expected created submission carrying memory_override=true, res=%+v body=%s", subRes, receivedBody)
	}
}

func TestProjectStoreRunPropagatesMemoryOverride(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))

	wdb, err := store.OpenWorkspaceDB(tmp, store.OpenOptions{RootDir: tmp})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	decTPS := 42.5
	rec := store.RunRecord{
		RunID:              "run-store-mo",
		RunPath:            "db://runs/run-store-mo",
		RunDigest:          strings.Repeat("a", 64),
		BundleID:           "zh-core",
		BundleVersion:      "3.0.0",
		ModelName:          "SmolLM2 135M Instruct",
		EngineName:         "local_openai_v1",
		EngineFamily:       "llama-cpp",
		Backend:            "metal",
		ContextSize:        8192,
		ReasoningMode:      "off",
		Kind:               "run",
		Completeness:       "complete",
		Status:             "complete",
		Sealed:             true,
		MemoryOverride:     true,
		PassedCases:        20,
		ValidCases:         25,
		TotalCases:         25,
		DecodeTPS:          &decTPS,
		ConfigSnapshotJSON: `{"memory_override":true,"conditions":{"context_size":8192}}`,
		EnvSnapshotJSON:    `{"cpu_model":"Apple M4","memory_total_bytes":34359738368}`,
	}
	if err := wdb.UpsertRun(ctx, rec); err != nil {
		t.Fatalf("UpsertRun: %v", err)
	}

	payload, err := ProjectStoreRun(ctx, wdb, "run-store-mo", ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	if payload.LaunchConfig == nil || !payload.LaunchConfig.MemoryOverride {
		t.Fatalf("expected ProjectStoreRun LaunchConfig.MemoryOverride=true, got %+v", payload.LaunchConfig)
	}
}
