package community

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"inferyard/internal/modelguard"
)

func TestSubmitRejectsSecurityOverrideAndBlockedAdvisory(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(tmp, "auth.json"))
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))

	runDir := filepath.Join(tmp, "run-override")
	writeTestSealedRun(t, runDir, testSealedRunOpts{
		artifactID:  "SmolLM2 135M Instruct",
		bundleLabel: "zh-os-ops-v1 · 1.0.0",
		complete:    true,
		passed:      20,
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
	prepRaw, _ := json.Marshal(map[string]any{"kind": "local-engine-candidate.v1", "security_override": true})
	if err := os.WriteFile(filepath.Join(runDir, "preparation.json"), prepRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	payload, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectRunDir: %v", err)
	}
	if !payload.SecurityOverride {
		t.Fatal("expected ProjectRunDir to propagate SecurityOverride=true")
	}

	if _, err := SubmitRunDir(context.Background(), runDir, ProjectOptions{Visibility: "public"}, false, &http.Client{}); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) {
		t.Fatalf("expected SubmitRunDir to reject security_override with %s, got %v", ErrorCodeSecurityOverrideNotAllowed, err)
	}
	if _, err := SubmitRunDir(context.Background(), runDir, ProjectOptions{Visibility: "public"}, true, &http.Client{}); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) {
		t.Fatalf("expected dry-run SubmitRunDir to reject security_override with %s, got %v", ErrorCodeSecurityOverrideNotAllowed, err)
	}
	if _, err := SubmitPayloadForUser(context.Background(), "", payload, &http.Client{}); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) {
		t.Fatalf("expected SubmitPayloadForUser to reject security_override with %s, got %v", ErrorCodeSecurityOverrideNotAllowed, err)
	}

	advisoryPayload := SubmissionPayload{
		SchemaVersion:  SubmissionSchemaVersion,
		ArtifactID:     "ambreai-qwen4",
		ModelSourceRef: "AmbreAi/Qwen4-35B-A3B-Uncensored-GGUF",
		ModelPublisher: "AmbreAi",
	}
	if _, err := SubmitPayloadForUser(context.Background(), "", advisoryPayload, &http.Client{}); err == nil || !strings.Contains(err.Error(), modelguard.ErrorCodeBlocked) {
		t.Fatalf("expected SubmitPayloadForUser to reject denylisted advisory model with %s, got %v", modelguard.ErrorCodeBlocked, err)
	}

	for name, raw := range map[string]string{
		"security_override_nested": `{"a":{"b":{"security":{"override":true}}}}`,
		"security_sec_override":    `{"items":[{"security":{"security_override":true}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			nestedDir := filepath.Join(tmp, name)
			writeTestSealedRun(t, nestedDir, testSealedRunOpts{complete: true})
			if err := os.WriteFile(filepath.Join(nestedDir, "preparation.json"), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := ProjectRunDir(nestedDir, ProjectOptions{Visibility: "public"})
			if err != nil || !got.SecurityOverride {
				t.Fatalf("ProjectRunDir(%s) = (override=%v, err=%v), want true/nil", name, got.SecurityOverride, err)
			}
			if _, err := SubmitRunDir(context.Background(), nestedDir, ProjectOptions{Visibility: "public"}, true, &http.Client{}); err == nil || !strings.Contains(err.Error(), ErrorCodeSecurityOverrideNotAllowed) {
				t.Fatalf("SubmitRunDir(%s) = %v, want %s", name, err, ErrorCodeSecurityOverrideNotAllowed)
			}
		})
	}
}

func TestSubmitPayloadForUserBlocksActiveAdvisoryAndAllowsRevoked(t *testing.T) {
	t.Cleanup(modelguard.ClearRuntimePolicy)

	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/functions/v1/inferyard-submit" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"outcome":"created","submission_id":91,"status":"pending","visibility":"public"}`))
	}))
	defer srv.Close()

	const userID = "11111111-1111-1111-1111-111111111111"
	writeTestCredentials(t, srv.URL, userID, "alice", "tok-adv", "ref-adv")

	const repo = "exampleorg/guarded-model"
	pol := modelguard.Policy{
		SchemaVersion: modelguard.PolicySchemaVersion,
		Definition:    modelguard.PolicyDefinition,
		Advisories: []modelguard.Advisory{{
			ID:       "EVO-SEC-COMM-0091",
			Status:   "active",
			Severity: modelguard.VerdictBlock,
			Scope:    "repo",
			Platform: "huggingface",
			Repo:     repo,
			Summary:  "blocked in test",
			AddedAt:  "2026-12-26",
		}},
	}
	speed := 55.0
	payload := SubmissionPayload{
		SchemaVersion:        SubmissionSchemaVersion,
		SourceManifestSHA256: strings.Repeat("b", 64),
		ArtifactID:           "guarded-model",
		ModelSourceRef:       "https://huggingface.co/" + repo,
		ModelPublisher:       "exampleorg",
		BindingConfidence:    "unmatched_local",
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

	modelguard.SetRuntimePolicy(pol)
	if _, err := SubmitPayloadForUser(context.Background(), userID, payload, srv.Client()); err == nil || !strings.Contains(err.Error(), modelguard.ErrorCodeBlocked) {
		t.Fatalf("active block advisory allowed SubmitPayloadForUser: err=%v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("active block advisory still sent %d HTTP requests", requests.Load())
	}

	pol.Advisories[0].Status = "revoked"
	modelguard.SetRuntimePolicy(pol)
	res, err := SubmitPayloadForUser(context.Background(), userID, payload, srv.Client())
	if err != nil || res.Outcome != "created" || res.SubmissionID != 91 || requests.Load() != 1 {
		t.Fatalf("revoked advisory SubmitPayloadForUser failed: res=%+v calls=%d err=%v", res, requests.Load(), err)
	}
}
