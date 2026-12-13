package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/community"
)

func captureRunOutput(t *testing.T, args []string) (int, string, string) {
	t.Helper()
	origOut, origErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = wOut, wErr
	defer func() {
		os.Stdout, os.Stderr = origOut, origErr
	}()

	code := run(args)
	_ = wOut.Close()
	_ = wErr.Close()
	var outBuf, errBuf bytes.Buffer
	_, _ = io.Copy(&outBuf, rOut)
	_, _ = io.Copy(&errBuf, rErr)
	_ = rOut.Close()
	_ = rErr.Close()
	return code, outBuf.String(), errBuf.String()
}

func TestFeedbackCLIHelpAndValidation(t *testing.T) {
	code, stdout, _ := captureRunOutput(t, []string{"--help"})
	if code != exitOK || !strings.Contains(stdout, "feedback") {
		t.Fatalf("root --help missing feedback: code=%d out=%q", code, stdout)
	}

	code, stdout, _ = captureRunOutput(t, []string{"feedback", "--help"})
	if code != exitOK || !strings.Contains(stdout, "-dry-run") || !strings.Contains(stdout, "-attach-env") {
		t.Fatalf("feedback --help mismatch: code=%d out=%q", code, stdout)
	}

	// Missing --title
	code, _, stderr := captureRunOutput(t, []string{"feedback", "--dry-run"})
	if code != exitBlocked || !strings.Contains(stderr, "--title is required") {
		t.Fatalf("expected missing title blocked: code=%d stderr=%q", code, stderr)
	}

	// Invalid --category
	code, _, stderr = captureRunOutput(t, []string{"feedback", "--category", "nope", "--title", "hi", "--dry-run"})
	if code != exitBlocked || !strings.Contains(stderr, "--category") {
		t.Fatalf("expected invalid category blocked: code=%d stderr=%q", code, stderr)
	}

	// Title too long (> 140 runes)
	code, _, stderr = captureRunOutput(t, []string{"feedback", "--title", strings.Repeat("x", 141), "--attach-env=false", "--dry-run"})
	if code != exitBlocked || !strings.Contains(stderr, "1..140") {
		t.Fatalf("expected long title blocked: code=%d stderr=%q", code, stderr)
	}

	// Unexpected positional args
	code, _, _ = captureRunOutput(t, []string{"feedback", "--title", "hi", "extra"})
	if code != exitBlocked {
		t.Fatalf("expected positional arg blocked, got %d", code)
	}
}

func TestFeedbackCLIDryRunWithAndWithoutEnv(t *testing.T) {
	origProbe := feedbackHardwareSnapshotFn
	defer func() { feedbackHardwareSnapshotFn = origProbe }()

	feedbackHardwareSnapshotFn = func(context.Context, string) (map[string]any, error) {
		return map[string]any{
			"os_version":         "15.3.1",
			"cpu_model":          "Apple M4 Max",
			"memory_total_bytes": int64(64) << 30,
			"gpu": map[string]any{
				"devices": []map[string]any{{"name": "Apple M4 Max"}},
			},
		}, nil
	}

	code, stdout, stderr := captureRunOutput(t, []string{
		"feedback",
		"--category", "feature",
		"--title", "Add batch export",
		"--body", "Export multiple runs at once",
		"--error-code", "export_limit",
		"--dry-run",
	})
	if code != exitOK {
		t.Fatalf("dry-run failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	var env struct {
		Command string                    `json:"command"`
		Status  string                    `json:"status"`
		Details community.FeedbackPayload `json:"details"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("decode dry-run JSON: %v\nraw=%s", err, stdout)
	}
	if env.Command != "feedback" || env.Status != "previewed" {
		t.Fatalf("unexpected envelope: %+v", env)
	}
	p := env.Details
	if p.SchemaVersion != community.FeedbackSchemaVersion || p.Source != community.FeedbackSourceCLI ||
		p.Category != community.FeedbackCategoryFeature || p.Title != "Add batch export" ||
		p.ErrorCode != "export_limit" || p.HardwareLabel != "Apple M4 Max · 64GB" ||
		p.HardwareClass != "apple-m4-max-64gb" || p.Diagnostics == nil ||
		len(p.Diagnostics.GPUs) != 1 || p.Diagnostics.GPUs[0] != "Apple M4 Max" {
		t.Fatalf("unexpected dry-run payload: %+v", p)
	}

	// Best-effort probe failure must not block dry-run.
	feedbackHardwareSnapshotFn = func(context.Context, string) (map[string]any, error) {
		return nil, errors.New("probe failed")
	}
	code, stdout, _ = captureRunOutput(t, []string{"feedback", "--title", "Probe error test", "--dry-run"})
	if code != exitOK {
		t.Fatalf("probe failure should still succeed dry-run: code=%d out=%q", code, stdout)
	}

	// --attach-env=false omits diagnostics completely.
	code, stdout, _ = captureRunOutput(t, []string{"feedback", "--title", "No env", "--attach-env=false", "--dry-run"})
	if code != exitOK {
		t.Fatalf("dry-run --attach-env=false failed: code=%d", code)
	}
	var noEnv struct {
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal([]byte(stdout), &noEnv); err != nil {
		t.Fatal(err)
	}
	if _, hasDiag := noEnv.Details["diagnostics"]; hasDiag {
		t.Fatalf("expected diagnostics omitted with --attach-env=false, got %+v", noEnv.Details)
	}
}

func TestFeedbackCLISubmitMockServer(t *testing.T) {
	origProbe := feedbackHardwareSnapshotFn
	defer func() { feedbackHardwareSnapshotFn = origProbe }()
	feedbackHardwareSnapshotFn = func(context.Context, string) (map[string]any, error) {
		return map[string]any{
			"os_version":         "24.04",
			"cpu_model":          "AMD Ryzen 9 7950X",
			"memory_total_bytes": int64(64) << 30,
			"gpu": map[string]any{
				"devices": []map[string]any{{"name": "NVIDIA RTX 4090"}},
			},
		}, nil
	}

	var gotAuth, gotUA string
	var gotPayload community.FeedbackPayload
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/functions/v1/inferyard-feedback" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		if err := json.NewDecoder(r.Body).Decode(&gotPayload); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":108,"status":"open","workspace_url":"https://local-ai.guoxudong.io/me#feedback-108"}`))
	}))
	defer srv.Close()

	authPath := filepath.Join(t.TempDir(), "auth.json")
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	t.Setenv("INFERYARD_AUTH_PATH", authPath)

	// Unauthenticated submit is blocked.
	code, _, stderr := captureRunOutput(t, []string{"feedback", "--title", "Needs auth", "--attach-env=false"})
	if code != exitBlocked || !strings.Contains(stderr, "not_authenticated") {
		t.Fatalf("expected unauthenticated blocked: code=%d stderr=%q", code, stderr)
	}

	// Write credentials and submit.
	credsRaw, _ := json.Marshal(community.Credentials{
		SchemaVersion: 1,
		SupabaseURL:   srv.URL,
		AccessToken:   "cli-tok-123",
		RefreshToken:  "cli-ref-123",
		UserID:        "user-cli",
		GitHubLogin:   "cli_user",
	})
	if err := os.WriteFile(authPath, credsRaw, 0o600); err != nil {
		t.Fatal(err)
	}

	code, stdout, stderr := captureRunOutput(t, []string{
		"feedback",
		"--category", "model_request",
		"--title", "Add Qwen3.5 35B",
		"--body", "Please include Q4_K_M quantization",
	})
	if code != exitOK {
		t.Fatalf("submit failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	var resEnv struct {
		Command string                         `json:"command"`
		Status  string                         `json:"status"`
		Details community.FeedbackSubmitResult `json:"details"`
	}
	if err := json.Unmarshal([]byte(stdout), &resEnv); err != nil {
		t.Fatalf("decode submit JSON: %v\nraw=%s", err, stdout)
	}
	if resEnv.Command != "feedback" || resEnv.Status != "created" || resEnv.Details.TicketID != 108 {
		t.Fatalf("unexpected submit response: %+v", resEnv)
	}
	if gotAuth != "Bearer cli-tok-123" || gotUA != "InferYard-CLI/1" {
		t.Fatalf("unexpected headers: auth=%q ua=%q", gotAuth, gotUA)
	}
	if gotPayload.Category != community.FeedbackCategoryModelRequest || gotPayload.Diagnostics == nil ||
		len(gotPayload.Diagnostics.GPUs) != 1 || gotPayload.Diagnostics.GPUs[0] != "NVIDIA RTX 4090" ||
		gotPayload.HardwareLabel != "NVIDIA RTX 4090 · AMD Ryzen 9 7950X · 64GB" || gotPayload.HardwareClass == "" {
		t.Fatalf("unexpected submitted payload: %+v", gotPayload)
	}
}
