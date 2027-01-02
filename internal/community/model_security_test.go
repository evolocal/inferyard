package community

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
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
}
