package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func setupFeedbackFixture(t *testing.T, page string) *viewState {
	t.Helper()
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", "http://127.0.0.1:1")
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")

	s := readyState(page)
	s.ctx = t.Context()
	cliVer := "0.9.5"
	s.ready.CLI = core.InferyardProbe{Status: "ready", Version: &cliVer}
	s.buildInfo = func() core.BuildInfo {
		return core.BuildInfo{Version: "0.9.5", GitCommit: "abc1234def", Dirty: false}
	}
	s.device.Snapshot = json.RawMessage(`{
		"hardware": {
			"os_version": "15.3.1",
			"cpu_model": "Apple M4 Max",
			"memory_total_bytes": 68719476736,
			"gpu": { "devices": [{ "name": "Apple M4 Max" }] }
		}
	}`)
	return s
}

func TestFeedbackDialogOpensFromErrorBannerWithRedactedDiagnostics(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := setupFeedbackFixture(t, "services")
	signInSharer(t, "dev_alice")

	s.engineState = core.EngineState{
		State:   "failed",
		LogPath: "/Users/alice/logs/engine.log",
		Error: &core.ApiError{
			Code:        "engine_start_failed",
			Message:     "Failed loading /Users/alice/models/qwen.gguf with --api-key=secret123",
			Limitations: []string{"context_budget_exceeded"},
			Details: map[string]any{
				"log_tail": "error: open /Users/alice/.inferyard/model.gguf failed Bearer sk-abcdefgh1234",
			},
		},
	}

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.action.report_issue"))
	settleFrames(tt)

	if !s.feedbackDialog.open {
		t.Fatal("expected feedback dialog to open from errorRecoveryBanner")
	}
	if s.feedbackDialog.category != community.FeedbackCategoryBug || s.feedbackDialog.errorCode != "engine_start_failed" {
		t.Fatalf("unexpected prefilled feedback state: cat=%q code=%q", s.feedbackDialog.category, s.feedbackDialog.errorCode)
	}
	if s.feedbackDialog.title == "" || strings.Contains(s.feedbackDialog.title, "alice") || strings.Contains(s.feedbackDialog.title, "secret123") {
		t.Fatalf("expected non-empty redacted title, got %q", s.feedbackDialog.title)
	}
	requireTexts(t, tt, l10n.TR("feedback.dialog.title"), "@dev_alice", l10n.TR("feedback.field.include_diagnostics"))

	// Expand diagnostics preview and verify redacted JSON is displayed without raw user path or token.
	click(t, tt, l10n.TR("feedback.preview.toggle"))
	settleFrames(tt)
	if !strings.Contains(s.feedbackDialog.diagnosticsJSON, `"error_code": "engine_start_failed"`) ||
		!strings.Contains(s.feedbackDialog.diagnosticsJSON, "~/") ||
		strings.Contains(s.feedbackDialog.diagnosticsJSON, "alice") ||
		strings.Contains(s.feedbackDialog.diagnosticsJSON, "sk-abcdefgh1234") {
		t.Fatalf("unexpected diagnostics preview JSON:\n%s", s.feedbackDialog.diagnosticsJSON)
	}
	requireFind(t, tt, s.feedbackDialog.diagnosticsJSON)
}

func TestFeedbackDialogEntriesAndSignedOutToSignedInFlow(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "settings")
	s.settingsTab = settingsTabAbout

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	// Open from Settings -> About while signed out.
	click(t, tt, l10n.TR("feedback.action.send"))
	settleFrames(tt)
	if !s.feedbackDialog.open || s.feedbackDialog.title != "" {
		t.Fatalf("expected clean dialog from Settings -> About: open=%v title=%q", s.feedbackDialog.open, s.feedbackDialog.title)
	}
	requireTexts(t, tt, l10n.TR("feedback.auth.prompt"), l10n.TR("settings.community.sign_in"))
	requireNoTexts(t, tt, l10n.TR("feedback.action.submit"))

	// Signing in externally transitions the open dialog to the signed-in form.
	signInSharer(t, "bob_local")
	settleFrames(tt)
	requireTexts(t, tt, "@bob_local", l10n.TR("feedback.action.submit"))

	// Close and verify Sidebar footer icon also opens the dialog.
	click(t, tt, l10n.TR("common.cancel"))
	settleFrames(tt)
	if s.feedbackDialog.open {
		t.Fatal("expected cancel to close feedback dialog")
	}
	click(t, tt, l10n.TR("feedback.action.sidebar"))
	settleFrames(tt)
	if !s.feedbackDialog.open {
		t.Fatal("expected sidebar feedback icon to open dialog")
	}

	// Verify narrow width + dark mode + larger text scale renders without clipping controls.
	tt.SetDark(true)
	tt.SetSize(800, 720)
	settleFrames(tt)
	assertNoVisibleControlOverflowsWidth(t, tt, 800)
}

func TestFeedbackDialogSubmitToggleDiagnosticsAndReceipt(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "overview")

	var gotUA, gotAuth, gotAPIKey string
	requests := make(chan community.FeedbackPayload, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/functions/v1/inferyard-feedback" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		gotUA = r.Header.Get("User-Agent")
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("apikey")
		var body community.FeedbackPayload
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		requests <- body
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":42,"status":"open","workspace_url":"https://local-ai.guoxudong.io/me#feedback-42"}`))
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	signInSharer(t, "alex-lab")

	pending := shareUpdates(s)
	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	// Open general feedback dialog and verify toggle off omits diagnostics on buildPayload.
	s.openFeedbackDialogGeneral()
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.category.feature"))
	settleFrames(tt)
	if s.feedbackDialog.category != community.FeedbackCategoryFeature {
		t.Fatalf("expected category feature, got %q", s.feedbackDialog.category)
	}

	// Uncheck diagnostics and confirm buildPayload omits diagnostics.
	click(t, tt, l10n.TR("feedback.field.include_diagnostics"))
	settleFrames(tt)
	if s.feedbackDialog.includeDiagnostics {
		t.Fatal("expected checkbox toggle to disable diagnostics")
	}
	if pNoDiag := s.feedbackDialog.buildPayload(); pNoDiag.Diagnostics != nil {
		t.Fatalf("expected nil diagnostics when unchecked, got %+v", pNoDiag.Diagnostics)
	}

	// Re-enable diagnostics, fill title/description, and submit.
	click(t, tt, l10n.TR("feedback.field.include_diagnostics"))
	settleFrames(tt)
	s.feedbackDialog.title = "Support Qwen3.6 preset"
	s.feedbackDialog.description = "Add default 32K context preset for Apple Silicon"
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.action.submit"))
	waitShareUpdate(t, pending)
	settleFrames(tt)

	requireTexts(t, tt, l10n.TR("feedback.receipt.title"), "#42", l10n.TR("feedback.receipt.open_website"))
	if len(requests) != 1 {
		t.Fatalf("expected 1 request, got %d", len(requests))
	}
	p := <-requests
	if p.SchemaVersion != community.FeedbackSchemaVersion || p.Source != community.FeedbackSourceStudio ||
		p.Category != community.FeedbackCategoryFeature || p.Title != "Support Qwen3.6 preset" ||
		p.HardwareLabel != "Apple M4 Max · 64GB" || p.HardwareClass != "apple-m4-max-64gb" ||
		p.Diagnostics == nil || p.Diagnostics.StudioVersion != "0.9.5" || p.Diagnostics.CLIVersion != "0.9.5" {
		t.Fatalf("unexpected feedback payload sent to server: %+v", p)
	}
	if gotUA != "InferYard-Studio/1" || gotAuth != "Bearer test-alex-lab" || gotAPIKey != "pk-test" {
		t.Fatalf("unexpected headers: ua=%q auth=%q apikey=%q", gotUA, gotAuth, gotAPIKey)
	}
}

func TestFeedbackDialogHandlesRateLimitAndAuthExpiredErrors(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "overview")

	statusToReturn := http.StatusTooManyRequests
	bodyToReturn := `{"error":"rate_limit_exceeded"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(statusToReturn)
		_, _ = w.Write([]byte(bodyToReturn))
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	signInSharer(t, "alex-lab")

	pending := shareUpdates(s)
	tt := renderThemed(s.view, 1120, 820)
	s.openFeedbackDialogGeneral()
	s.feedbackDialog.title = "Rate limit test"
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.action.submit"))
	waitShareUpdate(t, pending)
	settleFrames(tt)
	requireFind(t, tt, l10n.TR("feedback.error.rate_limit"))
	requireNoTexts(t, tt, "rate_limit_exceeded")

	// Auth expired shows inline Re-sign-in action.
	statusToReturn = http.StatusUnauthorized
	bodyToReturn = `{"error":"invalid_or_expired_token"}`
	click(t, tt, l10n.TR("feedback.action.submit"))
	waitShareUpdate(t, pending)
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("feedback.error.auth"), l10n.TR("feedback.action.sign_in_again"))

	// Refreshing credentials externally clears stale auth error banner.
	raw, _ := json.Marshal(community.Credentials{
		SchemaVersion: 1, SupabaseURL: srv.URL, UserID: "id-alex-lab",
		GitHubLogin: "alex-lab", AccessToken: "fresh-token-2",
	})
	if err := os.WriteFile(community.AuthCredentialsPath(), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	settleFrames(tt)
	requireNoTexts(t, tt, l10n.TR("feedback.error.auth"))
}
